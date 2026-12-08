package api

import (
	"context"
	"errors"
	"time"

	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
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
//  2. The version must be one ontologyagent.LoadRefusal accepts: one of the
//     ontology's agent drafts, finished (done) and drafted by a generation,
//     whose tables the load reads.
//  3. The workspace's month must have budget left.
//  4. A live delete gives way to it; a live load or extract is
//     FailedPrecondition.
//  5. A staged load (req.staged) is written beside the current load and
//     never made current by its end: it needs a current load, and no other
//     staged load writing, ready or partial (FailedPrecondition both).
func (s *Service) CreateFoundryLoad(ctx context.Context, req *foundryv1.CreateFoundryLoadRequest) (*foundryv1.FoundryLoadResponse, error) {
	if req.GetClientToken() == "" || len(req.GetClientToken()) > maxClientTokenLength {
		return nil, status.Errorf(codes.InvalidArgument, "client_token is required, at most %d characters", maxClientTokenLength)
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
	refusal, err := ontologyagent.LoadRefusal(v)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read ontology version %s: %v", v.ID, err)
	}
	if refusal != "" {
		return nil, status.Error(codes.FailedPrecondition, refusal)
	}
	budget := s.deps.Cfg.Foundry.Graph.MonthBudget(time.Now())
	spent, err := s.deps.DB.SumFoundryGraphJobSpend(ctx, o.WorkspaceID, budget.Since)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "sum graph spend: %v", err)
	}
	if spent >= budget.CapMicros {
		return nil, status.Errorf(codes.FailedPrecondition, "the workspace has spent this month's $%.2f of loads", float64(budget.CapMicros)/1e6)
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

// replayedFoundryLoad answers a create whose client token already queued
// job: its load, unless the request differs from what queued it, which is
// InvalidArgument. Another version always differs, except one that differs
// from the job's only in its subgraphs, which the job may have moved to;
// staged differs only while the load still shows how it was asked for: a
// staged load replayed without staged, or a user's load being written or
// failed replayed with it (a staged load that failed stays staged). A staged
// load made current is a user's, ready or partial, so its replay with staged
// returns it.
func (s *Service) replayedFoundryLoad(ctx context.Context, o *foundrymodel.FoundryOntology, job *foundrymodel.FoundryGraphJob,
	req *foundryv1.CreateFoundryLoadRequest) (*foundryv1.FoundryLoadResponse, error) {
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
// first, each with its newest jobs. Retention keeps the list short.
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
	resp := &foundryv1.ListFoundryLoadsResponse{}
	for _, l := range loads {
		resp.Loads = append(resp.Loads, foundryLoadToProto(l, o, jobs[l.ID], steps[l.ID], sources[l.ID], unread[l.ID], rereads))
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
	return resp, nil
}

// granteeFoundryLoad is the load a grantee reads, as it may see it: which
// version it holds and when it was written, without its jobs, their spend,
// its tables' syncs or its People enrichment step.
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
	return out, nil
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
		s.deps.Cfg.Foundry.Graph.MonthBudget(time.Now())); err != nil {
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

// foundryLoadResponse is one of o's loads with its newest jobs; a deleted load is NotFound.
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
	return &foundryv1.FoundryLoadResponse{Load: foundryLoadToProto(load, o, jobs[load.ID], steps[load.ID], sources[load.ID], unread[load.ID],
		rereads)}, nil
}

// foundryRereads reports whether Helix may queue a re-read of o's current
// load now, as the sync worker's QueueFoundryReread would: no job of the
// ontology is live, and the month has budget for work no one started. Read
// only when the current load, among unread, has documents the model failed.
func (s *Service) foundryRereads(ctx context.Context, o *foundrymodel.FoundryOntology, unread map[string]foundrymodel.FoundryLoadUnread) (bool, error) {
	if o.CurrentLoadID == nil || unread[*o.CurrentLoadID].Failures() == 0 {
		return false, nil
	}
	budget := s.deps.Cfg.Foundry.Graph.MonthBudget(time.Now())
	spent, err := s.deps.DB.SumFoundryGraphJobSpend(ctx, o.WorkspaceID, budget.Since)
	if err != nil {
		return false, status.Errorf(codes.Internal, "sum graph spend: %v", err)
	}
	if spent >= budget.CapFor(nil) {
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
// (nil otherwise).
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
		s := &foundryv1.FoundryLoadSource{ConnectorId: src.ConnectorID, Table: src.Table, SyncId: src.SyncID}
		if !src.SyncedAt.IsZero() {
			s.SyncedAt = timestamppb.New(src.SyncedAt)
		}
		out.Sources = append(out.Sources, s)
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
		passes = passes || ai.Rereads(ontologyagent.ModelFailure(class))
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
	if job.FinishedAt != nil {
		out.FinishedAt = timestamppb.New(*job.FinishedAt)
	}
	return out
}

func foundryProgressToProto(p foundrymodel.FoundryGraphJobProgress) *foundryv1.FoundryGraphJobProgress {
	return &foundryv1.FoundryGraphJobProgress{
		ChunksDone: int32(p.ChunksDone), DocumentsDone: int32(p.DocumentsDone), DocumentsTotal: int32(p.DocumentsTotal),
	}
}
