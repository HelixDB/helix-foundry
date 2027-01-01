package api

import (
	"context"
	"errors"
	"slices"
	"time"

	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// CreateFoundryLoad queues a new load of the ontology's database: the
// foundry-graph-worker ingests the version's tables through its mappings
// into a load of its own, beside the loads already there, then extracts the
// ontology's documents into it. Authz has checked the caller may write the
// database.
//  1. The same client token returns the load it queued, for the version it
//     named or one that differs from it only in its subgraphs: set-current
//     moves a load's live job with it between such versions
//     (SameFoundrySplitRoot), so the job of a replayed create may be at
//     another than it was queued at.
//  2. The version must be one engine.LoadRefusal accepts: one of the
//     ontology's agent drafts, finished (done) and drafted by a generation,
//     whose tables the load reads.
//  3. The workspace's month must have budget left, and, for a version that
//     reads documents, its plan's AI (FOUNDRY_AI_ALLOWANCE_USED).
//  4. A live delete gives way to it; a live load or extract is
//     FailedPrecondition.
//  5. A staged load (req.staged) is written beside the current load and
//     never made current by its end: it needs a current load, and no other
//     staged load writing, ready or partial (FailedPrecondition both).
func (s *Service) CreateFoundryLoad(ctx context.Context, req *foundryv1.CreateFoundryLoadRequest) (*foundryv1.FoundryLoadResponse, error) {
	if !clientTokenTaken(req.GetClientToken()) {
		return nil, errClientToken
	}
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	existing, err := s.deps.DB.GetFoundryGraphJobByClientToken(ctx, o.ID, req.GetClientToken())
	switch {
	case err == nil:
		return s.replayedFoundryLoad(ctx, o, existing, req)
	case !errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Errorf(codes.Internal, "look up load: %v", err)
	}
	v, err := s.loadOntologyVersion(ctx, o.ID, req.GetVersionId())
	if err != nil {
		return nil, err
	}
	refusal, err := engine.LoadRefusal(v)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read ontology version %s: %v", v.ID, err)
	}
	if refusal != "" {
		return nil, status.Error(codes.FailedPrecondition, refusal)
	}
	if err := s.loadBudgetLeft(ctx, o.WorkspaceID); err != nil {
		return nil, err
	}
	if err := s.requireLoadAllowance(ctx, v); err != nil {
		return nil, err
	}
	token := req.GetClientToken()
	loadID := id.New()
	job := &foundrymodel.FoundryGraphJob{
		ID: loadID, WorkspaceID: o.WorkspaceID, OntologyID: o.ID, VersionID: v.ID, LoadID: loadID, Kind: foundrymodel.FoundryGraphJobLoad,
		Phase: foundrymodel.FoundryGraphJobProvisioning, ClientToken: &token,
	}
	if req.GetStaged() {
		job.Origin = foundrymodel.FoundryLoadStaged
	}
	if userID := actor(ctx).UserID; userID != "" {
		job.RequestedByUserID = &userID
	}
	err = s.deps.DB.CreateFoundryLoad(ctx, job)
	if errors.Is(err, foundrystore.ErrConflict) || errors.Is(err, foundrystore.FoundryLoadStagedPending) {
		// The same click again may have won the race: its load is live, or,
		// staged, waits beside the current load.
		if raced, lookupErr := s.deps.DB.GetFoundryGraphJobByClientToken(ctx, o.ID, token); lookupErr == nil {
			return s.replayedFoundryLoad(ctx, o, raced, req)
		}
	}
	switch {
	case errors.Is(err, foundrystore.ErrConflict):
		return nil, status.Error(codes.FailedPrecondition, "a load or extract of this ontology is already queued or running")
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "ontology not found")
	case errors.As(err, new(foundrystore.FoundryLoadRefusal)):
		return nil, foundryLoadError("queue load", err)
	case err != nil:
		return nil, status.Errorf(codes.Internal, "queue load: %v", err)
	}
	return s.foundryLoadResponse(ctx, o, loadID)
}

// graphBudget is what loads may cost a workspace this month, which is no cap
// once the AI its plan includes decides (config.Config.FoundryAt).
func (s *Service) graphBudget() foundrymodel.FoundryGraphBudget {
	now := time.Now()
	return s.deps.Cfg.FoundryAt(now).Graph.MonthBudget(now)
}

// loadBudgetLeft refuses a load once the workspace has spent its month's
// budget of them.
func (s *Service) loadBudgetLeft(ctx context.Context, workspaceID string) error {
	budget := s.graphBudget()
	spent, err := s.deps.DB.SumFoundryGraphJobSpend(ctx, workspaceID, budget.Since)
	if err != nil {
		return status.Errorf(codes.Internal, "sum graph spend: %v", err)
	}
	if budget.CapMicros.Left(spent) <= 0 {
		return status.Errorf(codes.FailedPrecondition, "the workspace has spent this month's $%.2f of loads", float64(budget.CapMicros)/1e6)
	}
	return nil
}

// requireLoadAllowance refuses, as requireAllowance, a load of v that would
// read documents with a model. One that only writes tables costs no AI, so it
// is never refused.
func (s *Service) requireLoadAllowance(ctx context.Context, v *foundrymodel.OntologyVersion) error {
	refused := s.requireAllowance(ctx, v.WorkspaceID)
	if refused == nil {
		return nil
	}
	scope, err := s.ontologyVersionScope(ctx, v)
	if err != nil {
		return err
	}
	routes, err := s.documentRoutes(ctx, v.OntologyID, v.ID)
	if err != nil {
		return status.Errorf(codes.Internal, "read ontology version %s: %v", v.ID, err)
	}
	read := slices.DeleteFunc(slices.Clone(scope), func(set string) bool { return !routes.Routes(set) })
	documents, err := s.deps.DB.CountReadableFoundryTextDocuments(ctx, v.WorkspaceID, read)
	if err != nil {
		return status.Errorf(codes.Internal, "count the documents a load reads: %v", err)
	}
	if documents == 0 {
		return nil
	}
	return refused
}

// replayedFoundryLoad answers a create whose client token already queued
// job: its load, unless the request differs from what queued it, which is
// InvalidArgument. A job that created no load, one that continues a load,
// always differs. Another version always differs, except one that differs
// from the job's only in its subgraphs, which the job may have moved to;
// staged differs only while the load still shows how it was asked for: a
// staged load replayed without staged, or a user's load being written or
// failed replayed with it (a staged load that failed stays staged). A staged
// load made current is a user's, ready or partial, so its replay with staged
// returns it.
func (s *Service) replayedFoundryLoad(ctx context.Context, o *foundrymodel.FoundryOntology, job *foundrymodel.FoundryGraphJob,
	req *foundryv1.CreateFoundryLoadRequest) (*foundryv1.FoundryLoadResponse, error) {
	if job.ID != job.LoadID {
		return nil, status.Error(codes.InvalidArgument, "client_token was already used for another request")
	}
	// The job may have moved with its load since it was queued: a version
	// that differs from it only in its subgraphs is the same version.
	same, err := s.deps.DB.SameFoundrySplitRoot(ctx, o.ID, job.VersionID, req.GetVersionId())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "compare the load's version: %v", err)
	}
	if !same {
		return nil, status.Error(codes.InvalidArgument, "client_token was already used for another version")
	}
	load, err := s.deps.DB.GetFoundryLoad(ctx, o.ID, job.LoadID)
	if err != nil && !errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Errorf(codes.Internal, "get load: %v", err)
	}
	if err == nil && (load.Origin == foundrymodel.FoundryLoadStaged && !req.GetStaged() ||
		load.Origin == foundrymodel.FoundryLoadByUser && req.GetStaged() &&
			(load.Status == foundrymodel.FoundryLoadWriting || load.Status == foundrymodel.FoundryLoadFailed)) {
		return nil, status.Error(codes.InvalidArgument, "client_token was already used for a load staged differently")
	}
	return s.foundryLoadResponse(ctx, o, job.LoadID)
}

// foundryLoadJobsShown is how many of a load's newest jobs it shows; its job
// count and spend cover them all.
const foundryLoadJobsShown = 20

// ListFoundryLoads returns the ontology's loads not yet deleted, newest
// first, each with its newest jobs, and the current one with its subgraphs
// (foundryLoadSubgraphs). Retention keeps the list short.
func (s *Service) ListFoundryLoads(ctx context.Context, req *foundryv1.ListFoundryLoadsRequest) (*foundryv1.ListFoundryLoadsResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if granted, ok := granteeLoad(ctx); ok {
		load, err := s.granteeFoundryLoad(ctx, o, granted.LoadID)
		if err != nil {
			return nil, err
		}
		return &foundryv1.ListFoundryLoadsResponse{Loads: []*foundryv1.FoundryLoad{load}}, nil
	}
	loads, err := s.deps.DB.ListFoundryLoads(ctx, o.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list loads: %v", err)
	}
	ids := make([]string, 0, len(loads))
	for _, l := range loads {
		ids = append(ids, l.ID)
	}
	jobs, err := s.deps.DB.ListFoundryLoadJobs(ctx, ids, foundryLoadJobsShown)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list load jobs: %v", err)
	}
	steps, err := s.deps.DB.ListFoundryLoadEnrichments(ctx, ids)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list load enrichments: %v", err)
	}
	sources, err := s.deps.DB.ListFoundryLoadSources(ctx, ids)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list load sources: %v", err)
	}
	unread, err := s.deps.DB.ListFoundryLoadUnread(ctx, ids)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "count loads' unread documents: %v", err)
	}
	rereads, err := s.foundryRereads(ctx, o, unread)
	if err != nil {
		return nil, err
	}
	var current *foundrymodel.FoundryLoad
	for _, l := range loads {
		if o.CurrentLoadID != nil && l.ID == *o.CurrentLoadID {
			current = l
		}
	}
	resp := &foundryv1.ListFoundryLoadsResponse{}
	for _, l := range loads {
		out := foundryLoadToProto(l, o, jobs[l.ID], steps[l.ID], sources[l.ID], unread[l.ID], rereads)
		out.Continuable = l.Continuable(jobs[l.ID], current)
		if err := s.foundryLoadSubgraphs(ctx, o, l, out); err != nil {
			return nil, err
		}
		resp.Loads = append(resp.Loads, out)
	}
	return resp, nil
}

// GetFoundryLoad returns one load with its newest jobs; a deleted load is NotFound.
func (s *Service) GetFoundryLoad(ctx context.Context, req *foundryv1.GetFoundryLoadRequest) (*foundryv1.FoundryLoadResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	if granted, ok := granteeLoad(ctx); ok {
		if req.GetId() != granted.LoadID {
			return nil, status.Error(codes.NotFound, "load not found")
		}
		load, err := s.granteeFoundryLoad(ctx, o, granted.LoadID)
		if err != nil {
			return nil, err
		}
		// Of the connectors its sources name: those of the tables it reads.
		if load.Connectors, err = s.foundryLoadConnectors(ctx, o.WorkspaceID, load.GetSources()); err != nil {
			return nil, err
		}
		return &foundryv1.FoundryLoadResponse{Load: load}, nil
	}
	resp, err := s.foundryLoadResponse(ctx, o, req.GetId())
	if err != nil {
		return nil, err
	}
	// Only here: counting reads every document of the load, and the calls
	// that change a load answer with it after the change is made.
	if resp.Load.DocumentSets, err = s.foundryLoadDocumentSets(ctx, o.ID, resp.Load); err != nil {
		return nil, err
	}
	if resp.Load.Connectors, err = s.foundryLoadConnectors(ctx, o.WorkspaceID, resp.Load.GetSources()); err != nil {
		return nil, err
	}
	// A load's ingest report is its newest load job's: one that continues the
	// load carries on the report of the job it goes on from. Its reasons quote
	// rows, which only a caller who may query the load reads.
	switch job, err := s.deps.DB.GetFoundryLoadJob(ctx, o.ID, resp.Load.GetId()); {
	case errors.Is(err, foundrystore.ErrNotFound):
	case err != nil:
		return nil, status.Errorf(codes.Internal, "get load job: %v", err)
	default:
		resp.Load.RowsLeftOut = foundryRowsLeftOutToProto(engine.LoadRowsLeftOut(job.Report), loadEvidence(ctx, o))
	}
	return resp, nil
}

func foundryRowsLeftOutToProto(left *engine.RowsLeftOut, reasons bool) *foundryv1.FoundryLoadRowsLeftOut {
	if left == nil {
		return nil
	}
	out := &foundryv1.FoundryLoadRowsLeftOut{Count: left.Count}
	for _, m := range left.Mappings {
		pm := &foundryv1.FoundryMappingRowsLeftOut{Mapping: m.Mapping, Count: m.Count}
		if reasons {
			pm.Examples = m.Examples
		}
		out.Mappings = append(out.Mappings, pm)
	}
	return out
}

// granteeFoundryLoad is the load a grantee reads, as it may see it: which
// version it holds, when it was written and the snapshots it holds of the
// tables the grantee reads (Grants.ReadsTable), without its jobs, their
// spend, its other tables (what a shortfall counted on one of them included)
// or its People enrichment step.
func (s *Service) granteeFoundryLoad(ctx context.Context, o *foundrymodel.FoundryOntology, loadID string) (*foundryv1.FoundryLoad, error) {
	load, err := s.deps.DB.GetFoundryLoad(ctx, o.ID, loadID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "load not found")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get load: %v", err)
	}
	out := &foundryv1.FoundryLoad{
		Id: load.ID, VersionId: load.VersionID, Version: load.VersionLabel(), Status: string(load.Status), Current: true,
		CreatedAt: timestamppb.New(load.CreatedAt), Origin: string(load.Origin),
	}
	if load.FinishedAt != nil {
		out.FinishedAt = timestamppb.New(*load.FinishedAt)
	}
	if load.AppliedAt != nil {
		out.AppliedAt = timestamppb.New(*load.AppliedAt)
	}
	g, ok := access.GranteeFrom(ctx)
	if !ok {
		return out, nil
	}
	grants, err := s.grantsOf(ctx, g)
	if err != nil {
		return nil, err
	}
	sources, err := s.deps.DB.ListFoundryLoadSources(ctx, []string{load.ID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list load sources: %v", err)
	}
	for _, src := range sources[load.ID] {
		reads := func(table string) bool {
			return grants.ReadsTable(access.TableRef{ConnectorID: src.ConnectorID, Table: table})
		}
		if !reads(src.Table) {
			continue
		}
		source := foundryLoadSourceToProto(src)
		for i, short := range source.Short {
			if !reads(short.CountedTable) {
				source.Short[i] = &foundryv1.FoundryLoadShortfall{Period: short.Period}
			}
		}
		out.Sources = append(out.Sources, source)
	}
	return out, nil
}

// foundryLoadConnectors is how fresh each connector the load's sources name
// is, in the order they first name it (FoundryLoadConnector): what it is
// called, when the tables they name were last synced, its newest sync and
// its schedule. It reads nothing else of a connector, so a grantee, whose
// sources name only the tables it reads, learns nothing of the rest. A
// connector deleted since the load was written has none.
func (s *Service) foundryLoadConnectors(ctx context.Context, workspaceID string, sources []*foundryv1.FoundryLoadSource) (
	[]*foundryv1.FoundryLoadConnector, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	var order []string
	tables := map[string][]string{}
	for _, src := range sources {
		if _, seen := tables[src.GetConnectorId()]; !seen {
			order = append(order, src.GetConnectorId())
		}
		tables[src.GetConnectorId()] = append(tables[src.GetConnectorId()], src.GetTable())
	}
	list, err := s.deps.DB.ListConnectors(ctx, workspaceID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list connectors: %v", err)
	}
	live := map[string]*foundrymodel.Connector{}
	for _, c := range list {
		live[c.ID] = c
	}
	plan := s.planOrFree(ctx, workspaceID)
	out := []*foundryv1.FoundryLoadConnector{}
	for _, id := range order {
		c, ok := live[id]
		if !ok {
			continue
		}
		fresh := &foundryv1.FoundryLoadConnector{ConnectorId: c.ID, Name: c.Name, Kind: c.Kind}
		schedule, pushed := s.connectorSchedule(c, plan)
		fresh.Pushed, fresh.NextSyncAt = pushed || c.Pushed, schedule.GetNextSyncAt()
		if !fresh.Pushed {
			fresh.SyncEverySeconds = schedule.GetEffectiveEverySeconds()
		}
		synced, err := s.deps.DB.ListConnectorTables(ctx, workspaceID, c.ID)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "list connector %s tables: %v", c.ID, err)
		}
		var oldest time.Time
		for _, t := range synced {
			if slices.Contains(tables[c.ID], t.TableName) && (oldest.IsZero() || t.SyncedAt.Before(oldest)) {
				oldest = t.SyncedAt
			}
		}
		if !oldest.IsZero() {
			fresh.SyncedAt = timestamppb.New(oldest)
		}
		syncs, err := s.deps.DB.ListConnectorSyncs(ctx, workspaceID, c.ID, 1)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "list connector %s syncs: %v", c.ID, err)
		}
		var newest *foundrymodel.ConnectorSync
		if len(syncs) > 0 {
			newest = syncs[0]
			fresh.LastSyncId, fresh.LastSyncStatus = newest.ID, syncStatusToProto[newest.Status]
			if newest.FinishedAt != nil {
				fresh.LastSyncFinishedAt = timestamppb.New(*newest.FinishedAt)
			}
		}
		fresh.Problem = connectorProblem(c, newest)
		out = append(out, fresh)
	}
	return out, nil
}

// connectorProblem is what keeps c from syncing as it should, given its
// newest sync (nil before its first), in FoundryLoadConnector.problem's
// closed set: never a sync's or a pause's own words.
func connectorProblem(c *foundrymodel.Connector, newest *foundrymodel.ConnectorSync) string {
	switch {
	case c.Account != nil && c.Account.Broken != nil:
		return "needs_sign_in"
	case c.SchedulePaused != nil:
		return "paused"
	case newest == nil:
		return ""
	case newest.Status == foundrymodel.ConnectorSyncFailed:
		return "failed"
	case newest.Status == foundrymodel.ConnectorSyncQueued && newest.Attempts > 0 && newest.Error != nil:
		return "retrying"
	}
	return ""
}

// SetCurrentFoundryLoad points the ontology's reads and uploads at a ready or
// partial load, but not one that applied People enrichment profiles consent
// was since withdrawn for (FailedPrecondition). A document it lacks
// (uploaded since it was written, or that failed in it retryably) is
// extracted into it: at once within the month's budget, or by the live
// job's end. Authz has checked the caller may write the database.
func (s *Service) SetCurrentFoundryLoad(ctx context.Context, req *foundryv1.SetCurrentFoundryLoadRequest) (*foundryv1.FoundryLoadResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	// What may follow: an extract of the documents the load waits for, or a
	// resend of those whose approvals it hasn't read.
	extract, resend := &foundrymodel.FoundryGraphJob{ID: id.New()}, &foundrymodel.FoundryGraphJob{ID: id.New()}
	if userID := actor(ctx).UserID; userID != "" {
		extract.RequestedByUserID, resend.RequestedByUserID = &userID, &userID
	}
	if _, err := s.deps.DB.SetCurrentFoundryLoad(ctx, o.WorkspaceID, o.ID, req.GetId(), extract, resend,
		s.graphBudget()); err != nil {
		return nil, foundryLoadError("set the current load", err)
	}
	o, err = s.liveFoundryOntology(ctx, o.WorkspaceID, o.ID)
	if err != nil {
		return nil, err
	}
	return s.foundryLoadResponse(ctx, o, req.GetId())
}

// DeleteFoundryLoad marks a load deleting; a delete job removes it from the
// database, its nodes taking every edge attached to them, then the load is
// gone from the list. The current load, and one a job writes, can't be
// deleted. Authz has checked the caller may write the database.
func (s *Service) DeleteFoundryLoad(ctx context.Context, req *foundryv1.DeleteFoundryLoadRequest) (*foundryv1.FoundryLoadResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	if err := s.deps.DB.DeleteFoundryLoad(ctx, o.WorkspaceID, o.ID, req.GetId(), id.New()); err != nil {
		return nil, foundryLoadError("delete the load", err)
	}
	return s.foundryLoadResponse(ctx, o, req.GetId())
}

// CancelFoundryLoad stops a load a job is writing, queued or running: the
// job is cancelled, and a delete job removes what it wrote, as a user's load
// stops a refresh. The current load and version stay as they are, and the
// load never becomes current. A second cancel returns the load being
// deleted. Authz has checked the caller may write the database.
func (s *Service) CancelFoundryLoad(ctx context.Context, req *foundryv1.CancelFoundryLoadRequest) (*foundryv1.FoundryLoadResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	if err := s.deps.DB.CancelFoundryLoad(ctx, o.WorkspaceID, o.ID, req.GetId(), id.New()); err != nil {
		return nil, foundryLoadError("cancel the load", err)
	}
	return s.foundryLoadResponse(ctx, o, req.GetId())
}

// RetryFoundryLoad continues a load that failed or stopped at its budget, in
// the same load (store.RetryFoundryLoad): a new job, with a budget of its
// own, that writes what is left of it. The same client token returns the
// load. Authz has checked the caller may write the database.
func (s *Service) RetryFoundryLoad(ctx context.Context, req *foundryv1.RetryFoundryLoadRequest) (*foundryv1.FoundryLoadResponse, error) {
	if !clientTokenTaken(req.GetClientToken()) {
		return nil, errClientToken
	}
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	token := req.GetClientToken()
	// replayed answers a token that queued a job already: the load it continued.
	replayed := func(job *foundrymodel.FoundryGraphJob) (*foundryv1.FoundryLoadResponse, error) {
		if job.LoadID != req.GetId() || job.ID == job.LoadID ||
			job.Kind != foundrymodel.FoundryGraphJobLoad && job.Kind != foundrymodel.FoundryGraphJobExtract {
			return nil, status.Error(codes.InvalidArgument, "client_token was already used for another request")
		}
		return s.foundryLoadResponse(ctx, o, job.LoadID)
	}
	switch existing, err := s.deps.DB.GetFoundryGraphJobByClientToken(ctx, o.ID, token); {
	case err == nil:
		return replayed(existing)
	case !errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Errorf(codes.Internal, "look up load: %v", err)
	}
	load, err := s.deps.DB.GetFoundryLoad(ctx, o.ID, req.GetId())
	if err != nil {
		return nil, foundryLoadError("get load", err)
	}
	v, err := s.loadOntologyVersion(ctx, o.ID, load.VersionID)
	if err != nil {
		return nil, err
	}
	refusal, err := engine.LoadRefusal(v)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read ontology version %s: %v", v.ID, err)
	}
	if refusal != "" {
		return nil, status.Error(codes.FailedPrecondition, refusal)
	}
	if err := s.loadBudgetLeft(ctx, o.WorkspaceID); err != nil {
		return nil, err
	}
	if err := s.requireLoadAllowance(ctx, v); err != nil {
		return nil, err
	}
	job := &foundrymodel.FoundryGraphJob{ID: id.New(), WorkspaceID: o.WorkspaceID, OntologyID: o.ID, LoadID: load.ID, ClientToken: &token}
	if userID := actor(ctx).UserID; userID != "" {
		job.RequestedByUserID = &userID
	}
	err = s.deps.DB.RetryFoundryLoad(ctx, job)
	if errors.Is(err, foundrystore.ErrConflict) {
		// The same click again may have won the race.
		if raced, lookupErr := s.deps.DB.GetFoundryGraphJobByClientToken(ctx, o.ID, token); lookupErr == nil {
			return replayed(raced)
		}
		return nil, status.Error(codes.FailedPrecondition, "a load or extract of this ontology is already queued or running")
	}
	if err != nil {
		return nil, foundryLoadError("continue the load", err)
	}
	return s.foundryLoadResponse(ctx, o, load.ID)
}

// foundryLoadError maps a refused change of a load to its status.
func foundryLoadError(what string, err error) error {
	var refusal foundrystore.FoundryLoadRefusal
	switch {
	case errors.As(err, &refusal):
		return status.Error(codes.FailedPrecondition, refusal.Error())
	case errors.Is(err, foundrystore.ErrNotFound):
		return status.Error(codes.NotFound, "load not found")
	}
	return status.Errorf(codes.Internal, "%s: %v", what, err)
}

// foundryLoadResponse is one of o's loads with its newest jobs, and, the
// current load, its subgraphs (foundryLoadSubgraphs); a deleted load is
// NotFound.
func (s *Service) foundryLoadResponse(ctx context.Context, o *foundrymodel.FoundryOntology, loadID string) (*foundryv1.FoundryLoadResponse, error) {
	load, err := s.deps.DB.GetFoundryLoad(ctx, o.ID, loadID)
	if errors.Is(err, foundrystore.ErrNotFound) || err == nil && load.Status == foundrymodel.FoundryLoadDeleted {
		return nil, status.Error(codes.NotFound, "load not found")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get load: %v", err)
	}
	jobs, err := s.deps.DB.ListFoundryLoadJobs(ctx, []string{load.ID}, foundryLoadJobsShown)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list load jobs: %v", err)
	}
	steps, err := s.deps.DB.ListFoundryLoadEnrichments(ctx, []string{load.ID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list load enrichments: %v", err)
	}
	sources, err := s.deps.DB.ListFoundryLoadSources(ctx, []string{load.ID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list load sources: %v", err)
	}
	unread, err := s.deps.DB.ListFoundryLoadUnread(ctx, []string{load.ID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "count the load's unread documents: %v", err)
	}
	rereads, err := s.foundryRereads(ctx, o, unread)
	if err != nil {
		return nil, err
	}
	out := foundryLoadToProto(load, o, jobs[load.ID], steps[load.ID], sources[load.ID], unread[load.ID], rereads)
	// Only a failed load is compared with the current one.
	var current *foundrymodel.FoundryLoad
	if load.Status == foundrymodel.FoundryLoadFailed && o.CurrentLoadID != nil {
		if current, err = s.deps.DB.GetFoundryLoad(ctx, o.ID, *o.CurrentLoadID); err != nil {
			return nil, status.Errorf(codes.Internal, "get the current load: %v", err)
		}
	}
	out.Continuable = load.Continuable(jobs[load.ID], current)
	if err := s.foundryLoadSubgraphs(ctx, o, load, out); err != nil {
		return nil, err
	}
	return &foundryv1.FoundryLoadResponse{Load: out}, nil
}

// foundryRereads reports whether Helix may queue a re-read of o's current
// load now, as the sync worker's QueueFoundryReread would: no job of the
// ontology is live, and the month has budget for work no one started. Read
// only when the current load, among unread, has documents the model failed.
func (s *Service) foundryRereads(ctx context.Context, o *foundrymodel.FoundryOntology, unread map[string]foundrymodel.FoundryLoadUnread) (bool, error) {
	if o.CurrentLoadID == nil || unread[*o.CurrentLoadID].Failures() == 0 {
		return false, nil
	}
	budget := s.graphBudget()
	spent, err := s.deps.DB.SumFoundryGraphJobSpend(ctx, o.WorkspaceID, budget.Since)
	if err != nil {
		return false, status.Errorf(codes.Internal, "sum graph spend: %v", err)
	}
	if budget.CapFor(nil).Left(spent) <= 0 {
		return false, nil
	}
	_, err = s.deps.DB.GetActiveFoundryGraphJob(ctx, o.ID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return true, nil
	case err != nil:
		return false, status.Errorf(codes.Internal, "get live job: %v", err)
	}
	return false, nil
}

// foundryLoadToProto is a load with its newest jobs, the snapshots it holds,
// its documents the model left unread (rereads: whether Helix may re-read
// them now, foundryRereads) and, when its version enriches people, its step
// (nil otherwise). Its callers add whether it can be continued.
func foundryLoadToProto(l *foundrymodel.FoundryLoad, o *foundrymodel.FoundryOntology, jobs foundrymodel.FoundryLoadJobs, step *foundrymodel.FoundryLoadEnrichment,
	sources []foundrymodel.FoundryLoadSource, unread foundrymodel.FoundryLoadUnread, rereads bool) *foundryv1.FoundryLoad {
	out := &foundryv1.FoundryLoad{
		Id: l.ID, VersionId: l.VersionID, Version: l.VersionLabel(), Status: string(l.Status),
		Current: o.CurrentLoadID != nil && *o.CurrentLoadID == l.ID, CreatedAt: timestamppb.New(l.CreatedAt),
		JobCount: int32(jobs.Count), UsdMicros: jobs.USDMicros, IngestViolations: l.IngestViolations, Origin: string(l.Origin),
	}
	if l.FinishedAt != nil {
		out.FinishedAt = timestamppb.New(*l.FinishedAt)
	}
	if l.AppliedAt != nil {
		out.AppliedAt = timestamppb.New(*l.AppliedAt)
	}
	for _, src := range sources {
		out.Sources = append(out.Sources, foundryLoadSourceToProto(src))
	}
	for _, job := range jobs.Newest {
		out.Jobs = append(out.Jobs, foundryJobToProto(job))
	}
	if step != nil {
		out.Enrichment = foundryLoadEnrichmentToProto(step)
	}
	out.Unread = foundryLoadUnreadToProto(l, out.Current && rereads, unread)
	return out
}

// foundryLoadSourceToProto is the snapshot of one table a load holds, with
// the days it covers and what it is short of as the load pinned them.
func foundryLoadSourceToProto(src foundrymodel.FoundryLoadSource) *foundryv1.FoundryLoadSource {
	out := &foundryv1.FoundryLoadSource{ConnectorId: src.ConnectorID, Table: src.Table, SyncId: src.SyncID}
	if !src.SyncedAt.IsZero() {
		out.SyncedAt = timestamppb.New(src.SyncedAt)
	}
	if days := src.Coverage.Days; days != nil {
		out.CoveredFrom, out.CoveredThrough = days.From, days.Through
	}
	for _, short := range src.Coverage.Short {
		out.Short = append(out.Short, &foundryv1.FoundryLoadShortfall{
			Period: short.Period, CountedTable: short.Of, SourceCount: &short.Counted, ReadCount: &short.Read,
		})
	}
	return out
}

// foundryLoadUnreadToProto is what the model left unread of load l, nil when
// it failed none, with when Helix reads them again on its own: only when it
// may (rereads: the current load, no job live, budget left), ready or
// partial, while one of them failed for a reason that passes (ai.Rereads),
// as store.QueueFoundryReread decides.
func foundryLoadUnreadToProto(l *foundrymodel.FoundryLoad, rereads bool, u foundrymodel.FoundryLoadUnread) *foundryv1.FoundryLoadUnread {
	n := u.Documents()
	if n == 0 {
		return nil
	}
	f := ai.UnreadFailure(u.Failed)
	out := &foundryv1.FoundryLoadUnread{Documents: int32(n), ModelFailure: string(f), Reason: ai.UnreadReason(f)}
	passes := false
	for class := range u.Failed {
		passes = passes || ai.Rereads(engine.ModelFailure(class))
	}
	if at, ok := u.RereadAt(); ok && passes && rereads && l.Status.Servable() {
		out.RereadAt = timestamppb.New(at)
	}
	return out
}

func foundryJobToProto(job *foundrymodel.FoundryGraphJob) *foundryv1.FoundryGraphJob {
	out := &foundryv1.FoundryGraphJob{
		Id: job.ID, VersionId: job.VersionID, LoadId: job.LoadID, Status: string(job.Status), Phase: string(job.Phase),
		Kind: string(job.Kind), Progress: foundryProgressToProto(job.Progress), UsdMicros: job.Spend.USDMicros, Error: job.Error,
		CreatedAt: timestamppb.New(job.CreatedAt),
	}
	if job.StartedAt != nil {
		out.StartedAt = timestamppb.New(*job.StartedAt)
	}
	if job.LastProgressAt != nil {
		out.LastProgressAt = timestamppb.New(*job.LastProgressAt)
	}
	if job.FinishedAt != nil {
		out.FinishedAt = timestamppb.New(*job.FinishedAt)
	}
	if job.Reload != nil {
		out.Subgraphs = job.Reload.Subgraphs()
	}
	return out
}

func foundryProgressToProto(p foundrymodel.FoundryGraphJobProgress) *foundryv1.FoundryGraphJobProgress {
	return &foundryv1.FoundryGraphJobProgress{
		ChunksDone: int32(p.ChunksDone), DocumentsDone: int32(p.DocumentsDone), DocumentsTotal: int32(p.DocumentsTotal),
	}
}
