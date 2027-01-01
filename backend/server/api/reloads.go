package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// ReloadFoundryLoad queues a subgraph reload of the ontology's current load
// (foundrymodel.FoundryGraphJobReload): the foundry-graph-worker brings the
// tables the selected subgraphs' mappings read up to their newest
// snapshots in place, every other table as the load holds it, then reads
// the documents the load waits for. With version_id, the ontology's current
// version, the reload also moves the load in place to it (a remap). Authz
// has checked the caller may write the database. In order:
//  1. client_token and the selection (1 to 16 distinct valid names) are
//     checked, then the ontology, then foundry.ontology.split_subgraphs, and
//     that a person asks (a reload's budget is its requester's share).
//  2. The load must exist; the same client token returns the load a reload
//     it queued writes, when it asked the same (the load, the selection,
//     whether it remaps, and the version), and is refused otherwise.
//  3. The load must be the current one, ready or partial.
//  4. A remap needs foundry.graph.remap_in_place, the ontology's current
//     version as version_id, and that version loadable
//     (engine.LoadRefusal). A version_id that is the load's own is
//     a reload at the load's version.
//  5. The workspace's month must have budget left.
//  6. engine.PlanReload works out what it reads; the store checks the
//     rest under the ontology's lock and queues it (store.QueueFoundryReload).
func (s *Service) ReloadFoundryLoad(ctx context.Context, req *foundryv1.ReloadFoundryLoadRequest) (*foundryv1.FoundryLoadResponse, error) {
	token := req.GetClientToken()
	if !clientTokenTaken(token) {
		return nil, errClientToken
	}
	if _, err := foundrymodel.NewFoundryReload(req.GetSubgraphs(), nil); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if !s.deps.Cfg.Foundry.Ontology.SplitSubgraphs {
		return nil, status.Error(codes.FailedPrecondition, "reloading a subgraph is off on this deployment")
	}
	userID := actor(ctx).UserID
	if userID == "" {
		return nil, status.Error(codes.Unauthenticated, "a user is required to reload a subgraph")
	}
	load, err := s.deps.DB.GetFoundryLoad(ctx, o.ID, req.GetId())
	if errors.Is(err, foundrystore.ErrNotFound) || err == nil && load.Status == foundrymodel.FoundryLoadDeleted {
		return nil, status.Error(codes.NotFound, "load not found")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get load: %v", err)
	}
	switch held, err := s.deps.DB.GetFoundryGraphJobByClientToken(ctx, o.ID, token); {
	case err == nil:
		return s.replayedFoundryReload(ctx, o, load, held, req)
	case !errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Errorf(codes.Internal, "look up reload: %v", err)
	}
	remap := req.VersionId != nil && req.GetVersionId() != load.VersionID
	switch {
	case o.CurrentLoadID == nil || *o.CurrentLoadID != load.ID:
		return nil, status.Error(codes.FailedPrecondition, foundrymodel.FoundryReloadNotCurrent.Message)
	case !load.Status.Servable():
		return nil, status.Error(codes.FailedPrecondition, foundrymodel.FoundryReloadNotServable(load.Status).Message)
	}
	from, err := s.loadOntologyVersion(ctx, o.ID, load.VersionID)
	if err != nil {
		return nil, err
	}
	target, remapFrom := from, (*string)(nil)
	if remap {
		if target, err = s.remapTarget(ctx, o, req.GetVersionId()); err != nil {
			return nil, err
		}
		remapFrom = &from.ID
	}
	sel, err := foundrymodel.NewFoundryReload(req.GetSubgraphs(), remapFrom)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	budget := s.deps.Cfg.Foundry.Graph.MonthBudget(time.Now())
	spent, err := s.deps.DB.SumFoundryGraphJobSpend(ctx, o.WorkspaceID, budget.Since)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "sum graph spend: %v", err)
	}
	if budget.CapMicros.Left(spent) <= 0 {
		return nil, status.Errorf(codes.FailedPrecondition, "the workspace has spent this month's $%.2f of loads", float64(budget.CapMicros)/1e6)
	}
	gen, gone, err := s.reloadSources(ctx, target)
	if err != nil {
		return nil, err
	}
	in := engine.ReloadInput{Reload: sel, Target: target, Generation: gen, Gone: gone}
	if remap {
		in.From = from
	}
	plan, err := engine.PlanReload(in)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "plan the reload: %v", err)
	}
	job := &foundrymodel.FoundryGraphJob{ID: id.New(), ClientToken: &token, RequestedByUserID: &userID}
	queued, err := s.deps.DB.QueueFoundryReload(ctx, o.WorkspaceID, o.ID, load.ID, plan, job)
	var refusal *foundrymodel.FoundryReloadRefusal
	switch {
	case err == nil:
		return s.foundryLoadResponse(ctx, o, queued.LoadID)
	case errors.As(err, &refusal) && refusal.Invalid:
		return nil, status.Error(codes.InvalidArgument, refusal.Message)
	case errors.As(err, &refusal):
		return nil, status.Error(codes.FailedPrecondition, refusal.Message)
	case errors.Is(err, foundrystore.ErrConflict):
		return nil, status.Error(codes.FailedPrecondition, "a load or job of this ontology is queued or running; reload once it ends")
	case errors.Is(err, foundrystore.ErrFoundryReloadStale):
		return nil, status.Error(codes.Aborted, "the load moved to another version while the reload was planned; try again")
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "load not found")
	}
	return nil, status.Errorf(codes.Internal, "queue reload: %v", err)
}

// replayedFoundryReload answers a reload whose client token a job already
// holds: the load that job writes when it is a reload of the same load and
// selection that asked the same of the version, and InvalidArgument for
// anything else. What was asked is read from the held job, never from the
// load's version now, which the job itself (a remap's move) or a set-current
// may have moved since:
//   - a remap matches version_id naming its target, before its move or after;
//   - a reload at the load's version matches no version_id, or one naming the
//     version it was made at or the load's version now, while the two differ
//     only in subgraphs (a set-current moved the load between splits).
func (s *Service) replayedFoundryReload(ctx context.Context, o *foundrymodel.FoundryOntology, load *foundrymodel.FoundryLoad,
	held *foundrymodel.FoundryGraphJob, req *foundryv1.ReloadFoundryLoadRequest) (*foundryv1.FoundryLoadResponse, error) {
	reused := status.Error(codes.InvalidArgument, foundrymodel.FoundryReloadTokenReused.Message)
	if held.Kind != foundrymodel.FoundryGraphJobReload || held.Reload == nil || held.LoadID != load.ID {
		return nil, reused
	}
	asked, err := foundrymodel.NewFoundryReload(req.GetSubgraphs(), nil)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if !slices.Equal(asked.Subgraphs(), held.Reload.Subgraphs()) {
		return nil, reused
	}
	if _, remap := held.Reload.RemapFrom(); remap {
		if req.VersionId == nil || req.GetVersionId() != held.VersionID {
			return nil, reused
		}
		return s.foundryLoadResponse(ctx, o, held.LoadID)
	}
	if req.VersionId != nil && req.GetVersionId() != held.VersionID && req.GetVersionId() != load.VersionID {
		return nil, reused
	}
	same, err := s.deps.DB.SameFoundrySplitRoot(ctx, o.ID, held.VersionID, load.VersionID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "compare the reload's version: %v", err)
	}
	if !same {
		return nil, reused
	}
	return s.foundryLoadResponse(ctx, o, held.LoadID)
}

// remapTarget is the version a remap of o's current load moves it to,
// versionID: refused while moving a load in place is off, unless it is the
// ontology's current version, and unless engine.LoadRefusal takes it.
func (s *Service) remapTarget(ctx context.Context, o *foundrymodel.FoundryOntology, versionID string) (*foundrymodel.OntologyVersion, error) {
	target, err := s.loadOntologyVersion(ctx, o.ID, versionID)
	if err != nil {
		return nil, err
	}
	if !s.deps.Cfg.Foundry.Graph.RemapInPlace {
		return nil, status.Errorf(codes.FailedPrecondition,
			"moving the load to another version in place is off on this deployment; load v%d in full", target.Version)
	}
	if o.CurrentVersionID == nil {
		return nil, status.Error(codes.FailedPrecondition, "the ontology has no current version to reload into its current load")
	}
	if *o.CurrentVersionID != target.ID {
		current, err := s.loadOntologyVersion(ctx, o.ID, *o.CurrentVersionID)
		if err != nil {
			return nil, err
		}
		return nil, status.Error(codes.FailedPrecondition, foundrymodel.FoundryReloadNotCurrentVersion(current.Version).Message)
	}
	refusal, err := engine.LoadRefusal(target)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read ontology version %s: %v", target.ID, err)
	}
	if refusal != "" {
		return nil, status.Error(codes.FailedPrecondition, refusal)
	}
	return target, nil
}

// reloadSources are what a reload of version reads besides its files: the
// generation that drafted it (nil when none did) and the table files that
// generation recorded that can't be read any more.
func (s *Service) reloadSources(ctx context.Context, version *foundrymodel.OntologyVersion) (*foundrymodel.OntologyGeneration,
	[]engine.GoneDocumentTable, error) {
	if version.GenerationID == nil {
		return nil, nil, nil
	}
	gen, err := s.deps.DB.GetOntologyGeneration(ctx, version.OntologyID, *version.GenerationID)
	if err != nil {
		return nil, nil, status.Errorf(codes.Internal, "get the version's generation: %v", err)
	}
	if len(gen.Input.Documents) == 0 {
		return gen, nil, nil
	}
	scope, err := s.ontologyVersionScope(ctx, version)
	if err != nil {
		return nil, nil, err
	}
	_, gone, err := engine.ResolveDocumentTables(ctx, s.deps.DB, version.WorkspaceID, gen.Input.Documents, scope)
	if err != nil {
		return nil, nil, status.Errorf(codes.Internal, "read the version's table files: %v", err)
	}
	return gen, gone, nil
}

// foundryLoadSubgraphs fills out, a load of o, with where each of its
// subgraphs stands and the version a remap would move it to, only while the
// deployment splits ontologies and only on the current load whose version
// declares subgraphs: every other load, and a grantee's
// (granteeFoundryLoad never calls this), carries none.
func (s *Service) foundryLoadSubgraphs(ctx context.Context, o *foundrymodel.FoundryOntology, l *foundrymodel.FoundryLoad,
	out *foundryv1.FoundryLoad) error {
	if !s.deps.Cfg.Foundry.Ontology.SplitSubgraphs || !out.GetCurrent() {
		return nil
	}
	// Most versions declare none: their definitions, of up to megabytes, are
	// never read here.
	declared, err := s.versionSubgraphs(ctx, o.ID, l.VersionID)
	if err != nil || len(declared) == 0 {
		return err
	}
	version, err := s.loadOntologyVersion(ctx, o.ID, l.VersionID)
	if err != nil {
		return err
	}
	gen, gone, err := s.reloadSources(ctx, version)
	if err != nil {
		return err
	}
	reads, err := engine.SubgraphReads(version, gen, gone)
	if err != nil {
		return status.Errorf(codes.Internal, "read the version's subgraphs: %v", err)
	}
	rows, err := s.deps.DB.ListFoundryLoadSubgraphs(ctx, o, l, reads)
	if err != nil {
		return status.Errorf(codes.Internal, "list the load's subgraphs: %v", err)
	}
	for _, row := range rows {
		out.Subgraphs = append(out.Subgraphs, foundryLoadSubgraphToProto(row))
	}
	if !s.deps.Cfg.Foundry.Graph.RemapInPlace || o.CurrentVersionID == nil || *o.CurrentVersionID == l.VersionID {
		return nil
	}
	if declared, err = s.versionSubgraphs(ctx, o.ID, *o.CurrentVersionID); err != nil {
		return err
	}
	if len(declared) > 0 {
		out.RemapVersionId = o.CurrentVersionID
	}
	return nil
}

// versionSubgraphs are the subgraphs a version of the ontology declares,
// read without its definition.
func (s *Service) versionSubgraphs(ctx context.Context, ontologyID, versionID string) ([]foundrymodel.OntologyVersionSubgraph, error) {
	declared, err := s.deps.DB.GetOntologyVersionSubgraphs(ctx, ontologyID, versionID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "ontology version not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "get the version's subgraphs: %v", err)
	}
	return declared, nil
}

// foundryLoadSubgraphToProto is one subgraph's row, its status the proto's
// enum: each arm of the sum type maps to one value.
func foundryLoadSubgraphToProto(row foundrymodel.FoundryLoadSubgraph) *foundryv1.FoundryLoadSubgraph {
	out := &foundryv1.FoundryLoadSubgraph{
		Name: row.Name, Tables: int32(row.Tables), TablesBehind: int32(row.TablesBehind), DocumentsWaiting: int32(row.DocumentsWaiting),
		SharedWith: row.SharedWith, Blocked: row.Blocked, Unsettled: row.Unsettled,
	}
	switch st := row.Status.(type) {
	case foundrymodel.SubgraphReady:
		out.Status, out.JobId, out.JobKind = foundryv1.FoundryLoadSubgraphStatus_FOUNDRY_LOAD_SUBGRAPH_STATUS_READY, st.JobID, string(st.Kind)
		out.LoadedAt = protoTime(st.LoadedAt)
	case foundrymodel.SubgraphPartial:
		out.Status, out.JobId, out.JobKind = foundryv1.FoundryLoadSubgraphStatus_FOUNDRY_LOAD_SUBGRAPH_STATUS_PARTIAL, st.JobID, string(st.Kind)
		out.LoadedAt = protoTime(st.LoadedAt)
	case foundrymodel.SubgraphFailed:
		out.Status, out.JobId, out.JobKind = foundryv1.FoundryLoadSubgraphStatus_FOUNDRY_LOAD_SUBGRAPH_STATUS_FAILED, st.JobID, string(st.Kind)
		out.Error, out.RefreshLoadId = &st.Error, st.RefreshLoadID
	case foundrymodel.SubgraphReloading:
		out.Status, out.JobId, out.JobKind = foundryv1.FoundryLoadSubgraphStatus_FOUNDRY_LOAD_SUBGRAPH_STATUS_RELOADING, st.JobID, string(st.Kind)
	default:
		panic(fmt.Sprintf("subgraph %s has no status", row.Name))
	}
	return out
}

// protoTime is t, nil when it is zero (a load written before Foundry
// recorded when it ended).
func protoTime(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}
