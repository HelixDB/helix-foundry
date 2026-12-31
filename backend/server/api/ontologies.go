package api

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// errClientToken refuses a request whose client_token clientTokenTaken
// doesn't take.
var errClientToken = status.Errorf(codes.InvalidArgument, "client_token is required, at most %d characters", maxClientTokenLength)

// clientTokenTaken reports whether token may name a create for its retries:
// set, and at most maxClientTokenLength bytes.
func clientTokenTaken(token string) bool {
	return token != "" && len(token) <= maxClientTokenLength
}

const (
	maxFoundryOntologyNameChars = 120
	foundryPageSize             = 50
	maxClientTokenLength        = 64
	deletedOntologyToken        = "the ontology this client_token created was deleted; create a new one with a new client_token"
)

// CreateFoundryOntology binds a new ontology to one of the workspace's
// databases. The website lists them, or creates one, with the tenant routes;
// authz has checked the caller may write it.
//  1. Check the name and the client token; the same token returns the
//     ontology it made, provided it names the same database and is not
//     deleted (a deleted one's token is FailedPrecondition: tokens are never
//     reused, so a retry can't be told from a new create).
//  2. The tenant must be live, of a live project of this workspace.
//  3. Write the row. It has no document sets of its own: they are the
//     workspace's, and its versions read the ones a generation picks. A
//     database another live ontology names is AlreadyExists;
//     one a deleted ontology still holds while its loads are deleted from it
//     is FailedPrecondition, until they are. Asking for it again is how the
//     user retries those deletes that failed for good: they are queued again
//     (ResumeFoundryOntologyDrain), so the database is not held forever.
func (s *Service) CreateFoundryOntology(ctx context.Context, req *foundryv1.CreateFoundryOntologyRequest) (*foundryv1.FoundryOntologyResponse, error) {
	ws, name := req.GetWorkspaceId(), strings.TrimSpace(req.GetName())
	switch {
	case ws == "" || req.GetTenantId() == "":
		return nil, status.Error(codes.InvalidArgument, "workspace_id and tenant_id are required")
	case name == "" || utf8.RuneCountInString(name) > maxFoundryOntologyNameChars:
		return nil, status.Errorf(codes.InvalidArgument, "name must be 1 to %d characters", maxFoundryOntologyNameChars)
	case !clientTokenTaken(req.GetClientToken()):
		return nil, errClientToken
	}
	existing, err := s.deps.DB.GetFoundryOntologyByClientToken(ctx, ws, req.GetClientToken())
	switch {
	case err == nil && existing.DeletedAt != nil:
		return nil, status.Error(codes.FailedPrecondition, deletedOntologyToken)
	case err == nil && existing.TenantID != req.GetTenantId():
		return nil, status.Error(codes.InvalidArgument, "client_token was already used for another database")
	case err == nil:
		return s.foundryOntologyResponse(ctx, existing)
	case !errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Errorf(codes.Internal, "look up ontology: %v", err)
	}
	if s.deps.Databases == nil {
		return nil, status.Error(codes.Unavailable, "databases are not available here")
	}
	// The database must be the workspace's before anything else of it is
	// told: whether its project can take new work (Live) is its owner's to know.
	switch database, err := s.deps.Databases.Get(ctx, req.GetTenantId()); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "tenant not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "get tenant: %v", err)
	case database.Deleted || database.Retired:
		return nil, status.Errorf(codes.FailedPrecondition, "tenant %s is deleted", database.TenantID)
	case database.WorkspaceID != ws:
		return nil, status.Error(codes.NotFound, "tenant not found")
	}
	tenant, err := s.deps.Databases.Live(ctx, req.GetTenantId())
	if err != nil {
		return nil, err
	}
	o := &foundrymodel.FoundryOntology{
		ID: id.New(), WorkspaceID: ws, Name: name, ProjectID: tenant.ProjectID, TenantID: tenant.TenantID, ClientToken: req.GetClientToken(),
	}
	if userID := actor(ctx).UserID; userID != "" {
		o.CreatedByUserID = &userID
	}
	err = s.deps.DB.CreateFoundryOntology(ctx, o)
	if errors.Is(err, foundrystore.ErrConflict) {
		// A retry of the same click won the race, or the database already has an ontology.
		raced, lookupErr := s.deps.DB.GetFoundryOntologyByClientToken(ctx, ws, req.GetClientToken())
		switch {
		case lookupErr == nil && raced.DeletedAt != nil:
			return nil, status.Error(codes.FailedPrecondition, deletedOntologyToken)
		case lookupErr == nil && raced.TenantID == tenant.TenantID:
			return s.foundryOntologyResponse(ctx, raced)
		}
		holder, holderErr := s.deps.DB.GetFoundryOntologyByTenant(ctx, tenant.TenantID)
		if holderErr == nil && holder.DeletedAt != nil {
			resumeErr := s.deps.DB.ResumeFoundryOntologyDrain(ctx, holder.WorkspaceID, holder.ID, id.New())
			if resumeErr != nil && !errors.Is(resumeErr, foundrystore.ErrNotFound) {
				return nil, status.Errorf(codes.Internal, "resume removing the previous ontology's loads: %v", resumeErr)
			}
			return nil, status.Error(codes.FailedPrecondition, "the previous ontology's loads are still being removed from this database; try again once they are")
		}
		return nil, status.Error(codes.AlreadyExists, "another ontology already uses this database; choose or create another")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "create ontology: %v", err)
	}
	created, err := s.liveFoundryOntology(ctx, ws, o.ID)
	if err != nil {
		return nil, err
	}
	return s.foundryOntologyResponse(ctx, created)
}

func (s *Service) ListFoundryOntologies(ctx context.Context, req *foundryv1.ListFoundryOntologiesRequest) (*foundryv1.ListFoundryOntologiesResponse, error) {
	if req.GetWorkspaceId() == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	if g, ok := access.GranteeFrom(ctx); ok {
		return s.granteeFoundryOntologies(ctx, g)
	}
	ontologies, next, err := s.deps.DB.ListFoundryOntologies(ctx, req.GetWorkspaceId(), req.GetPageToken(), foundryPageSize)
	switch {
	case errors.Is(err, foundrystore.ErrInvalidPageToken):
		return nil, status.Error(codes.InvalidArgument, "page_token is not one this list returned")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "list ontologies: %v", err)
	}
	out, err := s.foundryOntologiesToProto(ctx, req.GetWorkspaceId(), ontologies)
	if err != nil {
		return nil, err
	}
	return &foundryv1.ListFoundryOntologiesResponse{
		Ontologies: out, NextPageToken: next, SubgraphPlans: s.deps.Cfg.Foundry.Ontology.SplitSubgraphs,
	}, nil
}

func (s *Service) GetFoundryOntology(ctx context.Context, req *foundryv1.GetFoundryOntologyRequest) (*foundryv1.FoundryOntologyResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if granted, ok := granteeLoad(ctx); ok {
		out, err := s.granteeOntologiesToProto(ctx, []*foundrymodel.FoundryOntology{o}, map[string]foundrymodel.FoundryLoadInputs{o.ID: granted})
		if err != nil {
			return nil, err
		}
		return &foundryv1.FoundryOntologyResponse{Ontology: out[0]}, nil
	}
	return s.foundryOntologyResponse(ctx, o)
}

// granteeFoundryOntologies lists the ontologies whose current loads the
// grantee's grants hold anything of, newest first, all on one page.
func (s *Service) granteeFoundryOntologies(ctx context.Context, g access.Grantee) (*foundryv1.ListFoundryOntologiesResponse, error) {
	loads, err := s.granteeLoads(ctx, g, nil)
	if err != nil {
		return nil, err
	}
	resp := &foundryv1.ListFoundryOntologiesResponse{}
	for pageToken := ""; len(loads) > 0; {
		ontologies, next, err := s.deps.DB.ListFoundryOntologies(ctx, g.WorkspaceID, pageToken, foundryPageSize)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "list ontologies: %v", err)
		}
		out, err := s.granteeOntologiesToProto(ctx, slices.DeleteFunc(ontologies, func(o *foundrymodel.FoundryOntology) bool {
			_, ok := loads[o.ID]
			return !ok
		}), loads)
		if err != nil {
			return nil, err
		}
		resp.Ontologies = append(resp.Ontologies, out...)
		if next == "" {
			break
		}
		pageToken = next
	}
	return resp, nil
}

// granteeOntologiesToProto is the ontologies, in order, as a grantee sees
// them: each its name and the load its grants cover (granted, by ontology),
// without its database, versions, jobs or counts. One who holds the whole
// load also gets the subgraphs of the version it is read at; one who holds
// part of it gets only those its subgraph grants give anything of
// (granteeVersionSubgraphs), since a subgraph's name and description may be
// of what is withheld: none with source grants alone. Its database's query
// limit is left out with the database: a grantee's reads never go to the
// gateway but through foundry-read, and the rate says what plan is paid for.
func (s *Service) granteeOntologiesToProto(ctx context.Context, ontologies []*foundrymodel.FoundryOntology,
	granted map[string]foundrymodel.FoundryLoadInputs) ([]*foundryv1.FoundryOntology, error) {
	loadIDs := make([]string, len(ontologies))
	for i, o := range ontologies {
		loadIDs[i] = granted[o.ID].LoadID
	}
	loads, err := s.deps.DB.ListFoundryLoadsByID(ctx, loadIDs)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get current loads: %v", err)
	}
	versionIDs := make([]string, 0, len(loads))
	for _, load := range loads {
		versionIDs = append(versionIDs, load.VersionID)
	}
	versions, err := s.deps.DB.ListOntologyVersionSources(ctx, versionIDs)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list ontology versions: %v", err)
	}
	out := make([]*foundryv1.FoundryOntology, len(ontologies))
	for i, o := range ontologies {
		load := loads[loadIDs[i]]
		if load == nil || load.OntologyID != o.ID || versions[load.VersionID] == nil {
			return nil, status.Errorf(codes.Internal, "get current load of ontology %s: %v", o.ID, foundrystore.ErrNotFound)
		}
		subgraphs := versions[load.VersionID].Subgraphs
		if granted[o.ID].Partial {
			if subgraphs, err = s.granteeVersionSubgraphs(ctx, o.ID, subgraphs); err != nil {
				return nil, err
			}
		}
		// No live plan: every plan route refuses a grantee, and its entry's
		// name may be of what is withheld.
		out[i] = &foundryv1.FoundryOntology{
			Id: o.ID, Name: o.Name, CreatedAt: timestamppb.New(o.CreatedAt), PartialAccess: granted[o.ID].Partial,
			SubgraphScopes: s.deps.Cfg.Foundry.Ontology.SplitSubgraphs, CurrentLoad: currentLoadToProto(load),
			Subgraphs: ontologySubgraphsToProto(subgraphs),
		}
	}
	return out, nil
}

// DeleteFoundryOntology deletes the ontology: its live job is cancelled, and
// delete jobs remove its loads from its database one by one, after which the
// database is free for another ontology. Deleting a load's nodes deletes
// the edges anyone attached to them too; the rest of the database, the
// user's own data included, is left as it is. Authz has checked the caller
// may write the database.
func (s *Service) DeleteFoundryOntology(ctx context.Context, req *foundryv1.DeleteFoundryOntologyRequest) (*foundryv1.FoundryOntologyResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	switch err := s.deps.DB.DeleteFoundryOntology(ctx, o.WorkspaceID, o.ID, id.New()); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "ontology not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "delete ontology: %v", err)
	}
	deleted, err := s.deps.DB.GetFoundryOntology(ctx, o.WorkspaceID, o.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get ontology: %v", err)
	}
	return s.foundryOntologyResponse(ctx, deleted)
}

// UpdateFoundryOntology turns refresh on or off; off forgets an owed refresh.
// Authz has checked the caller may write the database, which a refresh does.
func (s *Service) UpdateFoundryOntology(ctx context.Context, req *foundryv1.UpdateFoundryOntologyRequest) (*foundryv1.FoundryOntologyResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if req.AutoRefresh == nil {
		return nil, status.Error(codes.InvalidArgument, "set auto_refresh to update")
	}
	switch err := s.deps.DB.SetFoundryOntologyAutoRefresh(ctx, o.WorkspaceID, o.ID, req.GetAutoRefresh()); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "ontology not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "update ontology: %v", err)
	}
	updated, err := s.liveFoundryOntology(ctx, o.WorkspaceID, o.ID)
	if err != nil {
		return nil, err
	}
	return s.foundryOntologyResponse(ctx, updated)
}

// liveFoundryOntology is the workspace's ontology unless it is missing or deleted.
func (s *Service) liveFoundryOntology(ctx context.Context, workspaceID, ontologyID string) (*foundrymodel.FoundryOntology, error) {
	if workspaceID == "" || ontologyID == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id and ontology_id are required")
	}
	o, err := s.deps.DB.GetFoundryOntology(ctx, workspaceID, ontologyID)
	if errors.Is(err, foundrystore.ErrNotFound) || err == nil && o.DeletedAt != nil {
		return nil, status.Error(codes.NotFound, "ontology not found")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get ontology: %v", err)
	}
	return o, nil
}

func (s *Service) foundryOntologyResponse(ctx context.Context, o *foundrymodel.FoundryOntology) (*foundryv1.FoundryOntologyResponse, error) {
	out, err := s.foundryOntologiesToProto(ctx, o.WorkspaceID, []*foundrymodel.FoundryOntology{o})
	if err != nil {
		return nil, err
	}
	return &foundryv1.FoundryOntologyResponse{Ontology: out[0]}, nil
}

// foundryOntologiesToProto is the workspace's ontologies given, in order,
// each with its database's name and query limit, the newest load job, the
// current load, the live job, the document count: the uploaded documents
// its reading version (readingVersion) has in scope, its current version's
// subgraphs, and its live subgraph plan (livePlans). A database deleted
// since has no name and no limit. Each of these is read once for all the
// ontologies, so a page costs the same few reads as one ontology.
func (s *Service) foundryOntologiesToProto(ctx context.Context, workspaceID string, ontologies []*foundrymodel.FoundryOntology) (
	[]*foundryv1.FoundryOntology, error) {
	if len(ontologies) == 0 {
		return nil, nil
	}
	ids, tenantIDs := make([]string, len(ontologies)), make([]string, len(ontologies))
	for i, o := range ontologies {
		ids[i], tenantIDs[i] = o.ID, o.TenantID
	}
	var databases map[string]ports.Database
	var err error
	if s.deps.Databases != nil {
		if databases, err = s.deps.Databases.List(ctx, tenantIDs); err != nil {
			return nil, status.Errorf(codes.Internal, "list tenants: %v", err)
		}
	}
	latest, err := s.deps.DB.ListLatestFoundryGraphJobs(ctx, ids, foundrymodel.FoundryGraphJobLoad)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list latest loads: %v", err)
	}
	active, err := s.deps.DB.ListActiveFoundryGraphJobs(ctx, ids)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list active jobs: %v", err)
	}
	loads, err := s.currentLoads(ctx, ontologies)
	if err != nil {
		return nil, err
	}
	versions, err := s.ontologyVersions(ctx, ontologies, loads)
	if err != nil {
		return nil, err
	}
	var scoped []string
	for _, o := range ontologies {
		if v := versions[readingVersion(o, loads[o.ID])]; v != nil {
			scoped = append(scoped, v.DocumentSetIDs...)
		}
	}
	documents, err := s.deps.DB.CountFoundryDocumentsBySet(ctx, workspaceID, slices.Compact(slices.Sorted(slices.Values(scoped))))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "count documents: %v", err)
	}
	plans, err := s.livePlans(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]*foundryv1.FoundryOntology, len(ontologies))
	for i, o := range ontologies {
		p := &foundryv1.FoundryOntology{
			Id: o.ID, Name: o.Name, ProjectId: o.ProjectID, TenantId: o.TenantID, CurrentVersionId: o.CurrentVersionID,
			CreatedAt: timestamppb.New(o.CreatedAt), AutoRefresh: o.AutoRefresh, SubgraphScopes: s.deps.Cfg.Foundry.Ontology.SplitSubgraphs,
			CurrentLoad: currentLoadToProto(loads[o.ID]), LivePlan: plans[o.ID], Counts: &foundryv1.FoundryOntologyCounts{},
		}
		if o.RefreshDueAt != nil {
			p.RefreshDueAt = timestamppb.New(*o.RefreshDueAt)
		}
		if database, ok := databases[o.TenantID]; ok && !database.Deleted {
			p.DatabaseName = database.Name
			if limit := database.QueryLimit; limit != nil {
				p.QueryLimit = &foundryv1.FoundryOntologyQueryLimit{RequestsPerSecond: int32(limit.RequestsPerSecond), Burst: int32(limit.Burst)}
			}
		}
		if job := latest[o.ID]; job != nil {
			// The load's id, which a job that continues it doesn't have: the
			// site and agents open the load by it.
			p.LastLoad = &foundryv1.FoundryOntologyLastLoad{JobId: job.LoadID, Status: string(job.Status)}
			if job.FinishedAt != nil {
				p.LastLoad.FinishedAt = timestamppb.New(*job.FinishedAt)
			}
		}
		if job := active[o.ID]; job != nil {
			p.ActiveJob = &foundryv1.FoundryOntologyActiveJob{
				Kind: string(job.Kind), LoadId: job.LoadID, Phase: string(job.Phase), Progress: foundryProgressToProto(job.Progress),
			}
			// A due refresh waits only for the live job: a spent month holds none back.
			if o.RefreshDueAt != nil && !o.RefreshDueAt.After(time.Now()) {
				p.RefreshWaiting = "busy"
			}
		}
		if v := versions[readingVersion(o, loads[o.ID])]; v != nil {
			for _, setID := range slices.Compact(slices.Sorted(slices.Values(v.DocumentSetIDs))) {
				p.Counts.Documents += int32(documents[setID])
			}
		}
		if o.CurrentVersionID != nil {
			p.Subgraphs = ontologySubgraphsToProto(versions[*o.CurrentVersionID].Subgraphs)
		}
		out[i] = p
	}
	return out, nil
}

// currentLoads returns, by ontology, the current load of each of the
// ontologies that has one, in one read.
func (s *Service) currentLoads(ctx context.Context, ontologies []*foundrymodel.FoundryOntology) (map[string]*foundrymodel.FoundryLoad, error) {
	var ids []string
	for _, o := range ontologies {
		if o.CurrentLoadID != nil {
			ids = append(ids, *o.CurrentLoadID)
		}
	}
	loads, err := s.deps.DB.ListFoundryLoadsByID(ctx, ids)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get current loads: %v", err)
	}
	out := make(map[string]*foundrymodel.FoundryLoad, len(loads))
	for _, o := range ontologies {
		if o.CurrentLoadID == nil {
			continue
		}
		load := loads[*o.CurrentLoadID]
		if load == nil || load.OntologyID != o.ID {
			return nil, status.Errorf(codes.Internal, "get current load of ontology %s: %v", o.ID, foundrystore.ErrNotFound)
		}
		out[o.ID] = load
	}
	return out, nil
}

// ontologyVersions returns, by id, the reading version (readingVersion) and
// the current version of each of the ontologies, whose current loads are
// loads, without their definitions.
func (s *Service) ontologyVersions(ctx context.Context, ontologies []*foundrymodel.FoundryOntology, loads map[string]*foundrymodel.FoundryLoad) (
	map[string]*foundrymodel.OntologyVersionSources, error) {
	owners := map[string]string{}
	for _, o := range ontologies {
		if versionID := readingVersion(o, loads[o.ID]); versionID != "" {
			owners[versionID] = o.ID
		}
		if o.CurrentVersionID != nil {
			owners[*o.CurrentVersionID] = o.ID
		}
	}
	versions, err := s.deps.DB.ListOntologyVersionSources(ctx, slices.Collect(maps.Keys(owners)))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list ontology versions: %v", err)
	}
	for versionID, ontologyID := range owners {
		if v := versions[versionID]; v == nil || v.OntologyID != ontologyID {
			return nil, status.Errorf(codes.Internal, "get version %s of ontology %s: %v", versionID, ontologyID, foundrystore.ErrNotFound)
		}
	}
	return versions, nil
}

func currentLoadToProto(load *foundrymodel.FoundryLoad) *foundryv1.FoundryOntologyCurrentLoad {
	if load == nil {
		return nil
	}
	out := &foundryv1.FoundryOntologyCurrentLoad{Id: load.ID, Version: load.VersionLabel(), VersionId: load.VersionID}
	if load.FinishedAt != nil {
		out.FinishedAt = timestamppb.New(*load.FinishedAt)
	}
	return out
}
