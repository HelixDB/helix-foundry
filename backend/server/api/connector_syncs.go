package api

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
)

const (
	defaultSyncListLimit = 20
	maxSyncListLimit     = 100
)

// SyncConnector queues a sync for the foundry-sync-worker. A connector has at
// most one live sync; a second request is AlreadyExists. An event source
// syncs when pieces arrive, so one asked of it resumes a paused source or
// reads it in full; it is refused while the source holds no batch, and like
// every sync of an event source it has origin events. A signed-in connector
// whose account needs signing in again is refused (ACCOUNT_NEEDS_SIGN_IN):
// signing it in again syncs it.
//
// With follow_up it is never AlreadyExists: it answers the one sync that reads
// the source no earlier than the request (store's EnqueueConnectorFollowUp):
// a new one, the live one while it has never started, or else the follow-up
// that runs once the live one ends, which every such request shares. A
// publisher calls it once its write committed and polls the sync answered.
// An event source refuses it (FailedPrecondition).
func (s *Service) SyncConnector(ctx context.Context, req *foundryv1.SyncConnectorRequest) (*foundryv1.ConnectorSyncResponse, error) {
	catalog, _, err := s.connectors(req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	c, err := s.loadConnector(ctx, req.GetWorkspaceId(), req.GetId())
	if err != nil {
		return nil, err
	}
	kind, err := catalog.KindFor(c.Kind, c.Config)
	if err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "connector kind %q is no longer supported", c.Kind)
	}
	if err := s.requireKind(ctx, c.WorkspaceID, kind); err != nil {
		return nil, err
	}
	if c.Account != nil && c.Account.Broken != nil {
		return nil, accountError(c, kind, &ports.AccountBroken{Reason: *c.Account.Broken})
	}
	mode := foundrymodel.ConnectorSyncChanges
	if req.GetFull() {
		mode = foundrymodel.ConnectorSyncFull
	}
	origin := foundrymodel.ConnectorSyncManual
	from, to := req.GetWindowStart(), req.GetWindowEnd()
	if from != "" || to != "" {
		first, ferr := time.Parse(time.DateOnly, from)
		last, lerr := time.Parse(time.DateOnly, to)
		switch {
		case ferr != nil || lerr != nil || last.Before(first):
			return nil, status.Error(codes.InvalidArgument, "window_start and window_end are both YYYY-MM-DD, the first no later than the second")
		case req.GetFull() || req.GetFollowUp():
			return nil, status.Error(codes.InvalidArgument, "a sync of a window of days is neither full nor a follow-up")
		}
		if _, ok := kind.(connector.WindowReader); !ok {
			return nil, status.Error(codes.FailedPrecondition, "this source can't sync a window of days")
		}
	}
	if req.GetFollowUp() {
		if foundrymodel.TakesPieces(c.Kind) {
			return nil, status.Error(codes.FailedPrecondition, "this source syncs when pieces arrive; it takes no follow-up sync")
		}
		sync := &foundrymodel.ConnectorSync{ID: id.New(), ConnectorID: c.ID, WorkspaceID: c.WorkspaceID, Origin: origin, Mode: mode}
		if userID := actor(ctx).UserID; userID != "" {
			sync.RequestedByUserID = &userID
		}
		stored, err := s.deps.DB.EnqueueConnectorFollowUp(ctx, sync)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return nil, status.Error(codes.NotFound, "connector not found")
		}
		if err != nil {
			return nil, status.Errorf(codes.Internal, "queue connector sync: %v", err)
		}
		return &foundryv1.ConnectorSyncResponse{Sync: syncToProto(stored)}, nil
	}
	if foundrymodel.TakesPieces(c.Kind) {
		list, err := s.deps.DB.ListFoundryEventBatches(ctx, c.WorkspaceID, c.ID, 1)
		if err != nil {
			return nil, eventSourceError("list the API source's batches", c.ID, err)
		}
		if len(list.Batches) == 0 {
			return nil, status.Error(codes.FailedPrecondition, "this source syncs when pieces arrive; send some first")
		}
		origin = foundrymodel.ConnectorSyncEvents
	}
	stored, err := s.queueConnectorSync(ctx, c, origin, mode, from, to)
	if err != nil {
		return nil, err
	}
	return &foundryv1.ConnectorSyncResponse{Sync: syncToProto(stored)}, nil
}

func (s *Service) queueConnectorSync(ctx context.Context, c *foundrymodel.Connector,
	origin foundrymodel.ConnectorSyncOrigin, mode foundrymodel.ConnectorSyncMode, window ...string) (*foundrymodel.ConnectorSync, error) {
	sync := &foundrymodel.ConnectorSync{ID: id.New(), ConnectorID: c.ID, WorkspaceID: c.WorkspaceID, Origin: origin, Mode: mode}
	if len(window) == 2 {
		sync.WindowStart, sync.WindowEnd = window[0], window[1]
	}
	if userID := actor(ctx).UserID; userID != "" {
		sync.RequestedByUserID = &userID
	}
	err := s.deps.DB.EnqueueConnectorSync(ctx, sync)
	if errors.Is(err, foundrystore.ErrConflict) {
		return nil, status.Error(codes.AlreadyExists, "a sync of this connector is already queued or running")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "queue connector sync: %v", err)
	}
	stored, err := s.deps.DB.GetConnectorSync(ctx, c.WorkspaceID, sync.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read queued sync: %v", err)
	}
	return stored, nil
}

func (s *Service) GetConnectorSync(ctx context.Context, req *foundryv1.GetConnectorSyncRequest) (*foundryv1.ConnectorSyncResponse, error) {
	if req.GetWorkspaceId() == "" || req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id and id are required")
	}
	sync, err := s.deps.DB.GetConnectorSync(ctx, req.GetWorkspaceId(), req.GetId())
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "sync not found")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get connector sync: %v", err)
	}
	out, err := s.syncWithChanges(ctx, sync)
	if err != nil {
		return nil, err
	}
	return &foundryv1.ConnectorSyncResponse{Sync: out}, nil
}

// CancelConnectorSync stops a queued or running sync (store's
// CancelConnectorSync): it ends cancelled at once, and a running one's worker
// stops at its next lease renewal, writing nothing more. The tables it
// finished before then keep what it wrote, as a failed sync's do, and owe
// the ontologies that read them a refresh by the plan's spacing. A
// follow-up waiting behind it runs next; else a scheduled connector's next
// sync is one interval from now, as after a sync that ended. A second cancel
// returns the sync; one that ended otherwise is FailedPrecondition, and so
// is a pushed connector's (an API source, a SharePoint Server connection, a
// Slack connection read through Helix's app), which syncs as its data
// arrives.
func (s *Service) CancelConnectorSync(ctx context.Context, req *foundryv1.CancelConnectorSyncRequest) (*foundryv1.ConnectorSyncResponse, error) {
	if req.GetWorkspaceId() == "" || req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id and id are required")
	}
	sync, err := s.deps.DB.GetConnectorSync(ctx, req.GetWorkspaceId(), req.GetId())
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "sync not found")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get connector sync: %v", err)
	}
	var next *time.Time
	var refreshEvery time.Duration
	c, err := s.deps.DB.GetConnector(ctx, sync.WorkspaceID, sync.ConnectorID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		// A deleted connector's sync ends with nothing to schedule.
	case err != nil:
		return nil, status.Errorf(codes.Internal, "get connector: %v", err)
	case c.Pushed:
		// An API source's syncs merge the pieces sent, a SharePoint Server
		// connection's the documents its gateway pushed, and a Slack
		// connection read through Helix's app reads its backlog sync after
		// sync: none waits on a schedule that would bring it back.
		return nil, status.Error(codes.FailedPrecondition, "this connection syncs as its data arrives; its syncs can't be cancelled")
	default:
		plan := s.planOrFree(ctx, c.WorkspaceID)
		next, refreshEvery = s.nextScheduledSync(ctx, c, plan), plan.Sync.RefreshEvery
	}
	cancelled, err := s.deps.DB.CancelConnectorSync(ctx, sync.WorkspaceID, sync.ID, next, refreshEvery)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "sync not found")
	case errors.Is(err, foundrystore.ErrConflict):
		return nil, status.Error(codes.FailedPrecondition, "the sync has already ended")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "cancel connector sync: %v", err)
	}
	out, err := s.syncWithChanges(ctx, cancelled)
	if err != nil {
		return nil, err
	}
	return &foundryv1.ConnectorSyncResponse{Sync: out}, nil
}

// nextScheduledSync is when a connector's schedule syncs it next, counted
// from now, by the interval the sync worker schedules by
// (foundryplan.SyncRules.Interval): the owner's, never below the plan's
// shortest or the kind's own floor, else the plan's; nil for a connector
// that syncs only when asked. A plan that can't be read counts as Free,
// whose interval is the longest. It isn't stretched as the worker's is: a
// cancel is one person's, at one time, so nothing lines up with it.
func (s *Service) nextScheduledSync(ctx context.Context, c *foundrymodel.Connector, plan *foundryplan.Plan) *time.Time {
	var floor time.Duration
	if catalog := s.deps.ConnectorCatalog; catalog != nil {
		if kind, err := catalog.KindFor(c.Kind, c.Config); err == nil {
			if f, ok := kind.(connector.IntervalFloor); ok {
				floor = f.MinInterval(connector.Source{Settings: c.Config, WorkspaceID: c.WorkspaceID, ConnectorID: c.ID})
			}
		}
	}
	every, ok := plan.Sync.Interval(c.SyncEverySeconds, floor)
	if !ok {
		return nil
	}
	next := time.Now().Add(every)
	return &next
}

func (s *Service) ListConnectorSyncs(ctx context.Context, req *foundryv1.ListConnectorSyncsRequest) (*foundryv1.ListConnectorSyncsResponse, error) {
	if _, err := s.loadConnector(ctx, req.GetWorkspaceId(), req.GetConnectorId()); err != nil {
		return nil, err
	}
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = defaultSyncListLimit
	}
	limit = min(limit, maxSyncListLimit)
	syncs, err := s.deps.DB.ListConnectorSyncs(ctx, req.GetWorkspaceId(), req.GetConnectorId(), limit)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list connector syncs: %v", err)
	}
	out, err := s.syncsWithChanges(ctx, req.GetWorkspaceId(), syncs)
	if err != nil {
		return nil, err
	}
	return &foundryv1.ListConnectorSyncsResponse{Syncs: out}, nil
}

// syncWithChanges is the sync with what it changed in each table, as ctx's
// caller reads it (unattributed).
func (s *Service) syncWithChanges(ctx context.Context, sync *foundrymodel.ConnectorSync) (*foundryv1.ConnectorSync, error) {
	out, err := s.syncsWithChanges(ctx, sync.WorkspaceID, []*foundrymodel.ConnectorSync{sync})
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// syncsWithChanges is the workspace's syncs, in order, each with what it
// changed in each table, read once for them all, as ctx's caller reads them
// (unattributed).
func (s *Service) syncsWithChanges(ctx context.Context, workspaceID string, syncs []*foundrymodel.ConnectorSync) ([]*foundryv1.ConnectorSync, error) {
	ids := make([]string, len(syncs))
	for i, sync := range syncs {
		ids[i] = sync.ID
	}
	batches, err := s.deps.DB.ListChangeBatchesOfSyncs(ctx, workspaceID, ids)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list the syncs' changes: %v", err)
	}
	out := make([]*foundryv1.ConnectorSync, len(syncs))
	for i, sync := range syncs {
		out[i] = syncToProto(sync)
		if unattributed(ctx) {
			out[i].Origin = ""
		}
		// A retried sync can record several batches for a table; they add up to one change.
		byTable := map[string]*foundryv1.ConnectorTableChange{}
		for _, b := range batches[sync.ID] {
			change, ok := byTable[b.TableName]
			if !ok {
				change = &foundryv1.ConnectorTableChange{Table: b.TableName, Kind: string(b.Kind)}
				byTable[b.TableName] = change
				out[i].Tables = append(out[i].Tables, change)
			}
			change.Inserts += b.Inserts
			change.Updates += b.Updates
			change.Deletes += b.Deletes
		}
	}
	return out, nil
}

var syncStatusToProto = map[foundrymodel.ConnectorSyncStatus]foundryv1.ConnectorSyncStatus{
	foundrymodel.ConnectorSyncQueued:    foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_QUEUED,
	foundrymodel.ConnectorSyncRunning:   foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_RUNNING,
	foundrymodel.ConnectorSyncSucceeded: foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_SUCCEEDED,
	foundrymodel.ConnectorSyncFailed:    foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_FAILED,
	foundrymodel.ConnectorSyncCancelled: foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_CANCELLED,
}

func syncToProto(sync *foundrymodel.ConnectorSync) *foundryv1.ConnectorSync {
	out := &foundryv1.ConnectorSync{
		Id: sync.ID, ConnectorId: sync.ConnectorID, Status: syncStatusToProto[sync.Status], Attempts: int32(sync.Attempts),
		CreatedAt: timestamppb.New(sync.CreatedAt), Origin: string(sync.Origin), Mode: string(sync.Mode),
	}
	// A running attempt's due time is past and says nothing of the attempt.
	if sync.Status != foundrymodel.ConnectorSyncRunning {
		out.NextAttemptAt = timestamppb.New(sync.NextAttemptAt)
	}
	// The state is of the running attempt only.
	if sync.Status == foundrymodel.ConnectorSyncRunning {
		st := sync.State
		out.TablesTotal, out.TablesDone = int32(st.TablesTotal), int32(st.TablesDone)
		out.CurrentTable, out.RowsRead, out.WaitingOnReport = st.CurrentTable, st.RowsRead, st.WaitingOnReport
	}
	if sync.LastProgressAt != nil {
		out.LastProgressAt = timestamppb.New(*sync.LastProgressAt)
	}
	if sync.Error != nil {
		out.Error = *sync.Error
	}
	if sync.RowsSynced != nil {
		out.RowsSynced = *sync.RowsSynced
	}
	if sync.StartedAt != nil {
		out.StartedAt = timestamppb.New(*sync.StartedAt)
	}
	if sync.FinishedAt != nil {
		out.FinishedAt = timestamppb.New(*sync.FinishedAt)
	}
	return out
}

func syncedTableToProto(t *foundrymodel.ConnectorTable) (*foundryv1.SyncedTable, error) {
	var columns []connector.Column
	var primaryKey []string
	var foreignKeys []connector.ForeignKey
	for _, field := range []struct {
		raw json.RawMessage
		dst any
	}{{t.Columns, &columns}, {t.PrimaryKey, &primaryKey}, {t.ForeignKeys, &foreignKeys}} {
		if err := json.Unmarshal(field.raw, field.dst); err != nil {
			return nil, err
		}
	}
	d := discoveryToProto(connector.Discovery{Tables: []connector.Table{{
		Name: t.TableName, Columns: columns, PrimaryKey: primaryKey, ForeignKeys: foreignKeys,
	}}}, 0).GetTables()[0]
	out := &foundryv1.SyncedTable{
		Name: t.TableName, RowCount: t.RowCount, SyncedAt: timestamppb.New(t.SyncedAt), SyncId: t.SyncID,
		Columns: d.GetColumns(), PrimaryKey: d.GetPrimaryKey(), ForeignKeys: d.GetForeignKeys(),
	}
	// A table that owes a full read has none, or the Unix epoch (syncer failTable).
	if t.ReconciledAt != nil && t.ReconciledAt.Unix() > 0 {
		out.ReconciledAt = timestamppb.New(*t.ReconciledAt)
	}
	return out, nil
}
