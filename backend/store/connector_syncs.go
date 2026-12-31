package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"slices"
	"strings"
	"time"
)

const connectorSyncColumns = `id, connector_id, workspace_id, status, lease_owner, lease_until, attempts,
       next_attempt_at, error, rows_synced, requested_by_user_id, created_at, started_at, finished_at, last_progress_at, running_state, origin, mode,
       window_start, window_end`

// EnqueueConnectorSync queues a sync. ErrConflict means the connector already
// has a live one; GetActiveConnectorSync returns it.
func (s *mysqlDB) EnqueueConnectorSync(ctx context.Context, sync *model.ConnectorSync) error {
	origin, mode := sync.Origin, sync.Mode
	if origin == "" {
		origin = model.ConnectorSyncManual
	}
	if mode == "" {
		mode = model.ConnectorSyncChanges
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO connector_syncs (id, connector_id, workspace_id, status, active_key, requested_by_user_id, origin, mode, window_start, window_end)
VALUES (?, ?, ?, 'queued', 1, ?, ?, ?, ?, ?)`, sync.ID, sync.ConnectorID, sync.WorkspaceID, sync.RequestedByUserID, string(origin), string(mode),
		nullString(sync.WindowStart), nullString(sync.WindowEnd))
	if isDuplicateKey(err) {
		return ErrConflict
	}
	return err
}

// EnqueueConnectorFollowUp answers the one sync of sync.ConnectorID that
// reads the source no earlier than this call, and never ErrConflict:
//   - none live: sync, queued as EnqueueConnectorSync queues it;
//   - the live sync (active_key 1), while it is queued and has never started
//     (started_at NULL): it will take its snapshot after this call;
//   - else, once it has started reading (running, or queued again for a
//     retry or by a stopping worker, which keeps what its earlier attempts
//     wrote), the connector's follow-up: a queued row with active_key 2,
//     sync made one if there is none. The unique (connector_id, active_key)
//     key holds one follow-up at most, so every caller shares it. No worker
//     claims it (ClaimConnectorSync) until the live sync ends and
//     FinishConnectorSync makes it the live one.
//
// A row answered and not made here is read in full from now on when sync
// asks for full (Mode); its origin and requester stay. ErrNotFound is no live
// connector of that id in the workspace.
//
// One transaction locks the connector, which queues concurrent requests for
// it behind each other (and the scheduler and a claim, which skip a locked
// connector, behind them), then the follow-up row FOR UPDATE. It reads the
// live row without locking it: a worker holds its running sync's row while
// it records a table or finishes, and then waits for the connector, so
// waiting for that row here would deadlock. The read, the transaction's
// first consistent one, comes after the connector lock, so it sees every
// claim that committed before; a claim after it starts reading after this
// call, as asked. Read in full, an unstarted live sync is changed only while
// it is still unstarted (a claim may have started it since the read), else
// the request runs again and gets a follow-up. FinishConnectorSync locks
// the connector before it touches the follow-up, so both take the connector
// first. A deadlock or a duplicate key (another inserter that doesn't lock
// the connector) runs it again from the start.
//
// Invariant: a follow-up exists only beside a live sync, queued, never
// started. A follow-up is only ever made beside a live sync, and every write
// that ends a live sync ends its follow-up too or promotes it: FinishConnectorSync
// promotes it, and breakAccounts fails every queued sync of a connector.
func (s *mysqlDB) EnqueueConnectorFollowUp(ctx context.Context, sync *model.ConnectorSync) (*model.ConnectorSync, error) {
	mode := sync.Mode
	if mode == "" {
		mode = model.ConnectorSyncChanges
	}
	origin := sync.Origin
	if origin == "" {
		origin = model.ConnectorSyncManual
	}
	var answered *model.ConnectorSync
	attempt := func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		var locked string
		err := tx.db.QueryRowContext(ctx, `SELECT id FROM connectors WHERE id=? AND workspace_id=? AND deleted_at IS NULL FOR UPDATE`,
			sync.ConnectorID, sync.WorkspaceID).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock connector %s: %w", sync.ConnectorID, err)
		}
		read := func(key int, locking string) (*model.ConnectorSync, error) {
			row, err := scanConnectorSync(tx.db.QueryRowContext(ctx, "SELECT "+connectorSyncColumns+`
FROM connector_syncs WHERE connector_id=? AND active_key=? AND workspace_id=?`+locking, sync.ConnectorID, key, sync.WorkspaceID))
			if errors.Is(err, ErrNotFound) {
				return nil, nil
			}
			return row, err
		}
		live, err := read(1, "")
		if err != nil {
			return fmt.Errorf("read the live sync of connector %s: %w", sync.ConnectorID, err)
		}
		followUp, err := read(2, " FOR UPDATE")
		if err != nil {
			return fmt.Errorf("lock the follow-up of connector %s: %w", sync.ConnectorID, err)
		}
		switch {
		case live == nil && followUp != nil:
			return fmt.Errorf("connector %s has follow-up sync %s and no live sync", sync.ConnectorID, followUp.ID)
		// A windowed sync reads only some days, so it answers no request here.
		case live != nil && live.StartedAt == nil && live.WindowStart == "":
			answered = live
		case followUp != nil:
			answered = followUp
		default:
			key := 1
			if live != nil {
				key = 2
			}
			if _, err := tx.db.ExecContext(ctx, `
INSERT INTO connector_syncs (id, connector_id, workspace_id, status, active_key, requested_by_user_id, origin, mode)
VALUES (?, ?, ?, 'queued', ?, ?, ?, ?)`, sync.ID, sync.ConnectorID, sync.WorkspaceID, key, sync.RequestedByUserID,
				string(origin), string(mode)); err != nil {
				return err
			}
			answered, err = tx.GetConnectorSync(ctx, sync.WorkspaceID, sync.ID)
			return err
		}
		if mode != model.ConnectorSyncFull || answered.Mode == model.ConnectorSyncFull {
			return nil
		}
		// The live sync only while no claim has started it since the read.
		res, err := tx.db.ExecContext(ctx, `UPDATE connector_syncs SET mode='full'
WHERE id=? AND (active_key=2 OR started_at IS NULL)`, answered.ID)
		if err != nil {
			return fmt.Errorf("read sync %s in full: %w", answered.ID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("read sync %s in full: %w", answered.ID, err)
		}
		if n == 0 {
			return errSyncStarted
		}
		answered.Mode = model.ConnectorSyncFull
		return nil
	}
	// Another caller's insert, or the scheduler's, can come first, and a claim
	// can start the live sync; the next try reads it.
	var err error
	for range 3 {
		if err = s.WithTx(ctx, attempt); !isDuplicateKey(err) && !isDeadlock(err) && !errors.Is(err, errSyncStarted) {
			break
		}
	}
	if errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("request a sync of connector %s: %w", sync.ConnectorID, err)
	}
	return answered, nil
}

// errSyncStarted is a live sync a claim started under EnqueueConnectorFollowUp,
// which then runs again.
var errSyncStarted = errors.New("the live sync started reading")

func (s *mysqlDB) GetActiveConnectorSync(ctx context.Context, workspaceID, connectorID string) (*model.ConnectorSync, error) {
	return scanConnectorSync(s.db.QueryRowContext(ctx, "SELECT "+connectorSyncColumns+`
FROM connector_syncs WHERE connector_id=? AND workspace_id=? AND active_key=1`, connectorID, workspaceID))
}

func (s *mysqlDB) GetConnectorSync(ctx context.Context, workspaceID, id string) (*model.ConnectorSync, error) {
	return scanConnectorSync(s.db.QueryRowContext(ctx, "SELECT "+connectorSyncColumns+`
FROM connector_syncs WHERE id=? AND workspace_id=?`, id, workspaceID))
}

// ListLatestConnectorSyncs returns, by connector, the newest sync of each of
// the workspace's connectors named that has one; naming none reads nothing.
// Each newest is one entry of connector_syncs_history_idx, however many
// syncs the connector has had.
func (s *mysqlDB) ListLatestConnectorSyncs(ctx context.Context, workspaceID string, connectorIDs []string) (map[string]*model.ConnectorSync, error) {
	if len(connectorIDs) == 0 {
		return map[string]*model.ConnectorSync{}, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+connectorSyncColumns+`
FROM (SELECT (SELECT n.id FROM connector_syncs n WHERE n.connector_id = c.id ORDER BY n.created_at DESC, n.id DESC LIMIT 1) AS latest_id
      FROM connectors c WHERE c.workspace_id=? AND c.id IN (`+idPlaceholders(len(connectorIDs))+`)) latest
JOIN connector_syncs ON connector_syncs.id = latest.latest_id`, append([]any{workspaceID}, toAnySlice(connectorIDs)...)...)
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(row rowScanner) (string, *model.ConnectorSync, error) {
		sync, err := scanConnectorSync(row)
		if err != nil {
			return "", nil, err
		}
		return sync.ConnectorID, sync, nil
	})
}

// ListConnectorSyncs returns a connector's syncs, newest first.
func (s *mysqlDB) ListConnectorSyncs(ctx context.Context, workspaceID, connectorID string, limit int) ([]*model.ConnectorSync, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+connectorSyncColumns+`
FROM connector_syncs WHERE connector_id=? AND workspace_id=? ORDER BY created_at DESC, id DESC LIMIT ?`,
		connectorID, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanConnectorSync)
}

// connectorSyncDue is a sync c a worker may claim: a queued one whose retry
// time has come, or a running one whose lease expired, of a workspace whose
// syncs of its class running under a live lease are fewer than the
// statement's next argument. The classes are event sources' syncs (origin
// events) and the rest: an event source's sync takes seconds, and must not
// wait hours behind a database's, nor hold one back. A follow-up (active_key
// 2) is never due.
const connectorSyncDue = `((c.status='queued' AND c.next_attempt_at <= NOW(6)) OR (c.status='running' AND c.lease_until < NOW(6)))
  AND c.active_key = 1
  AND (SELECT COUNT(*) FROM connector_syncs r
    WHERE r.workspace_id=c.workspace_id AND r.status='running' AND r.lease_until >= NOW(6) AND r.id<>c.id
      AND (r.origin='events') = (c.origin='events')) < ?`

// ClaimConnectorSync leases the oldest due sync to workerID: a queued one whose
// retry time has come, or a running one whose lease expired, while its
// workspace runs fewer than maxRunning syncs of its class, so a workspace
// with many connectors can't hold every worker. Nil means none is due.
//
// Claims in one workspace take turns: each locks the workspace's row first,
// before its transaction reads anything, so its count reads what every
// claim before it committed, and maxRunning holds however many workers claim
// at once. The workspace comes from a read before the transaction, without
// a lock: claims at once read the same one, and each that finds it filled
// (or its due syncs taken) by the time it holds the lock reads again past
// the workspaces it tried, so workers claiming together still each get a
// sync while any workspace has one due. A workspace that is gone has no row
// to lock: its syncs, which end at once (the syncer fails them), are claimed
// without taking turns.
//
// A follow-up (active_key 2, EnqueueConnectorFollowUp) is never due: it waits
// for the live sync to end.
func (s *mysqlDB) ClaimConnectorSync(ctx context.Context, workerID string, lease time.Duration, maxRunning int) (*model.ConnectorSync, error) {
	var tried []any
	for {
		var workspaceID string
		pick := `SELECT c.workspace_id FROM connector_syncs c WHERE ` + connectorSyncDue
		if len(tried) > 0 {
			pick += ` AND c.workspace_id NOT IN (?` + strings.Repeat(`,?`, len(tried)-1) + `)`
		}
		switch err := s.db.QueryRowContext(ctx, pick+`
ORDER BY c.next_attempt_at, c.id LIMIT 1`, append([]any{maxRunning}, tried...)...).Scan(&workspaceID); {
		case errors.Is(err, sql.ErrNoRows):
			return nil, nil
		case err != nil:
			return nil, fmt.Errorf("select connector sync claim: %w", err)
		}
		sync, err := s.claimConnectorSync(ctx, workerID, lease, maxRunning, workspaceID)
		if sync != nil || err != nil {
			return sync, err
		}
		tried = append(tried, workspaceID)
	}
}

// claimCandidates is how many of a workspace's due syncs, oldest first, a
// claim tries to lock before it moves on to the next workspace.
const claimCandidates = 4

// claimConnectorSync is ClaimConnectorSync in workspaceID, under its row's
// lock: nil when the workspace has no sync due by the time it holds it, or
// another transaction holds each of its oldest.
//
// The candidates come from a read that locks nothing, and each is then
// locked by its id alone. connector_syncs has no index on workspace_id, so a
// locking read of one workspace's due syncs would scan, and lock, every
// workspace's (InnoDB locks the rows a locking read scans, not only those
// it returns), and claims in other workspaces would skip their own syncs.
// That read is the transaction's first plain one, made once the workspace's
// lock is held, so it, and the counts the locking reads make (a locking
// clause locks only the outer query's rows; Vitess cannot parse FOR UPDATE
// OF), see every claim the workspace's earlier turns committed.
func (s *mysqlDB) claimConnectorSync(ctx context.Context, workerID string, lease time.Duration, maxRunning int, workspaceID string) (*model.ConnectorSync, error) {
	return claimLease(ctx, s.root, "connector sync", "connector_syncs", workerID, lease, func(tx *sql.Tx) (*model.ConnectorSync, string, error) {
		if err := s.workspaces.Lock(ctx, tx, workspaceID); err != nil && !errors.Is(err, ErrNotFound) {
			return nil, "", fmt.Errorf("lock workspace %s: %w", workspaceID, err)
		}
		rows, err := tx.QueryContext(ctx, `SELECT c.id FROM connector_syncs c WHERE c.workspace_id=? AND `+connectorSyncDue+`
ORDER BY c.next_attempt_at, c.id LIMIT `+fmt.Sprint(claimCandidates), workspaceID, maxRunning)
		if err != nil {
			return nil, "", err
		}
		ids, err := scanAll(rows, func(r rowScanner) (syncID string, err error) { return syncID, r.Scan(&syncID) })
		if err != nil {
			return nil, "", err
		}
		for _, syncID := range ids {
			sync, err := scanConnectorSync(tx.QueryRowContext(ctx, "SELECT "+connectorSyncColumns+`
FROM connector_syncs c WHERE c.id=? AND `+connectorSyncDue+` FOR UPDATE SKIP LOCKED`, syncID, maxRunning))
			switch {
			case errors.Is(err, ErrNotFound):
				continue // held by another transaction, or no longer due
			case err != nil:
				return nil, "", err
			}
			return sync, sync.ID, nil
		}
		return nil, "", ErrNotFound
	}, func(tx *sql.Tx, sync *model.ConnectorSync, now, leaseUntil time.Time) error {
		// A new attempt has read nothing yet, whatever the one before it did.
		if _, err := tx.ExecContext(ctx, `UPDATE connector_syncs SET last_progress_at=NULL, running_state=NULL WHERE id=?`, sync.ID); err != nil {
			return fmt.Errorf("claim connector sync %s: %w", sync.ID, err)
		}
		sync.LastProgressAt, sync.State = nil, model.ConnectorSyncState{}
		sync.Error = retryErrorCleared(sync.Status == model.ConnectorSyncQueued, sync.Error)
		sync.Status, sync.LeaseOwner, sync.LeaseUntil = model.ConnectorSyncRunning, &workerID, &leaseUntil
		sync.Attempts++
		sync.Reclaimed = sync.StartedAt != nil
		if sync.StartedAt == nil {
			sync.StartedAt = &now
		}
		return nil
	})
}

// RenewConnectorSyncLease extends the lease; ErrNotFound means workerID lost it.
func (s *mysqlDB) RenewConnectorSyncLease(ctx context.Context, id, workerID string, lease time.Duration) error {
	return execOrNotFound(ctx, s.db, `UPDATE connector_syncs SET lease_until=?
WHERE id=? AND status='running' AND lease_owner=?`, time.Now().UTC().Add(lease), id, workerID)
}

// MarkConnectorSyncProgress records how far workerID's running attempt is,
// and with read that it read rows from the source just now. The syncer calls
// it at table changes and report waits, and with read at most every
// syncer.progressEvery. ErrNotFound means workerID no longer holds the sync.
func (s *mysqlDB) MarkConnectorSyncProgress(ctx context.Context, id, workerID string, state model.ConnectorSyncState, read bool) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return execOrNotFound(ctx, s.db, `UPDATE connector_syncs SET running_state=?, last_progress_at=IF(?, NOW(6), last_progress_at)
WHERE id=? AND status='running' AND lease_owner=?`, string(raw), read, id, workerID)
}

// RequeueConnectorSync gives back workerID's attempt of a sync it stopped
// before the attempt ended, because the worker is stopping: queued again,
// due when it was, and its attempt not counted, so a deploy never brings a
// sync nearer its last attempt. ErrNotFound means workerID no longer holds
// it.
func (s *mysqlDB) RequeueConnectorSync(ctx context.Context, id, workerID string) error {
	return execOrNotFound(ctx, s.db, `UPDATE connector_syncs
SET status='queued', attempts=GREATEST(attempts - 1, 0), lease_owner=NULL, lease_until=NULL, last_progress_at=NULL
WHERE id=? AND status='running' AND lease_owner=?`, id, workerID)
}

// FinishConnectorSync ends workerID's attempt: requeued for RetryAt, or terminal
// and no longer live, writing the connector's next schedule with it. ErrNotFound
// means the lease was lost. A terminal outcome, failed as well as succeeded,
// makes the connector's follow-up (EnqueueConnectorFollowUp), if it has one,
// its live sync, due at once: it was asked for after this sync began reading,
// whatever this one read. A retry leaves it waiting.
//
// A pushed schedule writes no interval and is not guarded by one: an event
// source has none. It sets the pause, and the next sync as its PushedNext
// says, so a sync a send scheduled during this one moves only by PushedAt.
//
// A connector whose account needs signing in again keeps its schedule as the
// break left it, none: a sync that ends after the break, even one that
// succeeded, never schedules it again. One signed in again since the sync
// read it (its account generation moved past Schedule.Generation) isn't
// this outcome's to schedule: it keeps its pause as signing in left it, and
// is due now, so a sync with its new account runs at once.
func (s *mysqlDB) FinishConnectorSync(ctx context.Context, id, workerID string, outcome model.ConnectorSyncOutcome) error {
	if outcome.RetryAt != nil {
		return execOrNotFound(ctx, s.db, `UPDATE connector_syncs
SET status='queued', next_attempt_at=?, error=NULLIF(?, ''), lease_owner=NULL, lease_until=NULL, last_progress_at=NULL
WHERE id=? AND status='running' AND lease_owner=?`, outcome.RetryAt.UTC(), outcome.Error, id, workerID)
	}
	if outcome.Status != model.ConnectorSyncSucceeded && outcome.Status != model.ConnectorSyncFailed {
		return fmt.Errorf("connector sync outcome %q is not terminal", outcome.Status)
	}
	var schedule, resigned string
	var scheduleArgs, resignedArgs []any
	switch next := outcome.Schedule; {
	case next == nil:
	case next.Pushed == (model.ScheduleRestore{}):
		schedule = `UPDATE connectors c JOIN connector_syncs s ON s.connector_id = c.id
SET c.next_sync_at = COALESCE(c.next_sync_at, NOW(6))
WHERE s.id=? AND c.deleted_at IS NULL AND c.account_broken IS NULL AND c.schedule_paused IS NULL
AND NOT (c.sync_every_seconds <=> 0)`
		scheduleArgs = []any{id}
	case next.Pushed == nil:
		// An owner who changed the interval during the sync already scheduled
		// the next one by it; the outcome, worked out from the old one, gives way.
		schedule = `UPDATE connectors c JOIN connector_syncs s ON s.connector_id = c.id
SET c.next_sync_at = ?, c.schedule_paused = NULLIF(?, '')
WHERE s.id=? AND c.deleted_at IS NULL AND c.sync_every_seconds <=> ? AND c.account_broken IS NULL`
		scheduleArgs = []any{utcPtr(next.NextSyncAt), next.Paused, id, next.Every}
		if next.Generation != nil {
			schedule += ` AND c.account_generation = ?`
			scheduleArgs = append(scheduleArgs, *next.Generation)
			resigned = `UPDATE connectors c JOIN connector_syncs s ON s.connector_id = c.id SET c.next_sync_at = NOW(6)
WHERE s.id=? AND c.deleted_at IS NULL AND c.account_broken IS NULL AND c.account_generation <> ?`
			resignedArgs = []any{id, *next.Generation}
		}
	default:
		if next.NextSyncAt != nil || next.Every != nil {
			return fmt.Errorf("connector sync %s: a pushed schedule has no next sync time or interval of its own", id)
		}
		var at string
		switch p := next.Pushed.(type) {
		case model.PushedKeep:
			at = "c.next_sync_at"
		case model.PushedNotBefore:
			at, scheduleArgs = "GREATEST(COALESCE(c.next_sync_at, ?), ?)", []any{p.At.UTC(), p.At.UTC()}
		case model.PushedAt:
			at, scheduleArgs = "?", []any{p.At.UTC()}
		default:
			return fmt.Errorf("connector sync %s: pushed schedule %T is none of Keep, NotBefore and At", id, p)
		}
		schedule = `UPDATE connectors c JOIN connector_syncs s ON s.connector_id = c.id
SET c.next_sync_at = ` + at + `, c.schedule_paused = NULLIF(?, '')
WHERE s.id=? AND c.deleted_at IS NULL`
		scheduleArgs = append(scheduleArgs, next.Paused, id)
	}
	return s.withConnectorSyncLease(ctx, id, workerID, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE connector_syncs
SET status=?, error=NULLIF(?, ''), rows_synced=?, active_key=NULL, lease_owner=NULL, lease_until=NULL,
    finished_at=NOW(6), mode=COALESCE(NULLIF(?, ''), mode)
WHERE id=?`, string(outcome.Status), outcome.Error, outcome.RowsSynced, string(outcome.Mode), id); err != nil {
			return fmt.Errorf("finish connector sync %s: %w", id, err)
		}
		var connectorID string
		if err := tx.QueryRowContext(ctx, `SELECT connector_id FROM connector_syncs WHERE id=?`, id).Scan(&connectorID); err != nil {
			return fmt.Errorf("read connector sync %s: %w", id, err)
		}
		// The connector before the follow-up, as EnqueueConnectorFollowUp
		// takes them; a connector already deleted has no row to lock.
		var locked string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM connectors WHERE id=? FOR UPDATE`, connectorID).Scan(&locked); err != nil &&
			!errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("lock connector %s: %w", connectorID, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE connector_syncs SET active_key=1, next_attempt_at=NOW(6)
WHERE connector_id=? AND active_key=2`, connectorID); err != nil {
			return fmt.Errorf("queue the follow-up of connector sync %s: %w", id, err)
		}
		for _, table := range outcome.Settled {
			if _, err := tx.ExecContext(ctx, `UPDATE connector_tables SET reconciled_at=synced_at
WHERE connector_id=? AND table_name=? AND sync_id=? AND reconciled_at IS NULL`, connectorID, table, id); err != nil {
				return fmt.Errorf("settle connector table %s after sync %s: %w", table, id, err)
			}
		}
		if schedule == "" {
			return nil
		}
		if _, err := tx.ExecContext(ctx, schedule, scheduleArgs...); err != nil {
			return fmt.Errorf("schedule connector after sync %s: %w", id, err)
		}
		if resigned == "" {
			return nil
		}
		if _, err := tx.ExecContext(ctx, resigned, resignedArgs...); err != nil {
			return fmt.Errorf("schedule connector signed in again during sync %s: %w", id, err)
		}
		return nil
	})
}

// CancelConnectorSync stops a queued or running sync of the workspace: it
// ends cancelled, no longer live, with its lease dropped, so its worker's
// next write, renewal or finish is ErrNotFound and the worker stops (its
// lease's renewal cancels the attempt). What the sync wrote before then
// stays, as a failed sync's does: each table it finished keeps the snapshot
// it wrote, since a later sync and the graph's loads read tables one by one,
// and the change cursor moves only in the write after every table is in, so
// a sync cancelled before it keeps the last sync's, and one cancelled after
// it keeps its own. Nothing is rolled back. A table the sync
// changed (a change batch of it) owes the ontologies that read it a refresh
// at once, with refreshEvery the plan's spacing (OweFoundryRefreshes): the
// sync would have owed them at its end, and the next sync, comparing with
// the snapshot it wrote, finds nothing new. A deleted connector's owe none.
// A sync already cancelled is returned as it is; one that succeeded or
// failed is ErrConflict, and ErrNotFound is no sync of that id in the
// workspace.
//
// Cancelling the live sync makes the connector's follow-up, if it has one,
// the live sync, due at once, as FinishConnectorSync does; with none, next,
// when set, is the connector's next scheduled sync, written only while the
// connector has none (the scheduler cleared it when it queued this sync),
// isn't paused or broken and is live. Cancelling a follow-up leaves the live
// sync as it is.
//
// The sync's row is locked before the connector, the order FinishConnectorSync
// takes them in; a deadlock with another writer runs it again.
func (s *mysqlDB) CancelConnectorSync(ctx context.Context, workspaceID, id string, next *time.Time, refreshEvery time.Duration) (
	*model.ConnectorSync, error) {
	var out *model.ConnectorSync
	attempt := func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		sync, err := scanConnectorSync(tx.db.QueryRowContext(ctx, "SELECT "+connectorSyncColumns+`
FROM connector_syncs WHERE id=? AND workspace_id=? FOR UPDATE`, id, workspaceID))
		if err != nil {
			return err
		}
		switch sync.Status {
		case model.ConnectorSyncCancelled:
			out = sync
			return nil
		case model.ConnectorSyncQueued, model.ConnectorSyncRunning:
		default:
			return ErrConflict
		}
		var activeKey sql.NullInt64
		if err := tx.db.QueryRowContext(ctx, `SELECT active_key FROM connector_syncs WHERE id=?`, id).Scan(&activeKey); err != nil {
			return fmt.Errorf("read connector sync %s: %w", id, err)
		}
		var connectorLive bool
		if err := tx.db.QueryRowContext(ctx, `SELECT deleted_at IS NULL FROM connectors WHERE id=? FOR UPDATE`, sync.ConnectorID).
			Scan(&connectorLive); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("lock connector %s: %w", sync.ConnectorID, err)
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE connector_syncs
SET status='cancelled', active_key=NULL, lease_owner=NULL, lease_until=NULL, finished_at=NOW(6)
WHERE id=?`, id); err != nil {
			return fmt.Errorf("cancel connector sync %s: %w", id, err)
		}
		if activeKey.Valid && activeKey.Int64 == 1 {
			res, err := tx.db.ExecContext(ctx, `UPDATE connector_syncs SET active_key=1, next_attempt_at=NOW(6)
WHERE connector_id=? AND active_key=2`, sync.ConnectorID)
			if err != nil {
				return fmt.Errorf("queue the follow-up of connector sync %s: %w", id, err)
			}
			promoted, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("queue the follow-up of connector sync %s: %w", id, err)
			}
			if promoted == 0 && next != nil {
				at := next.UTC()
				// A windowed sync is beside the schedule: the run it kept
				// the scheduler from queueing is due now.
				if sync.WindowStart != "" {
					at = time.Now().UTC()
				}
				if _, err := tx.db.ExecContext(ctx, `UPDATE connectors SET next_sync_at=?
WHERE id=? AND next_sync_at IS NULL AND schedule_paused IS NULL AND account_broken IS NULL AND deleted_at IS NULL`,
					at, sync.ConnectorID); err != nil {
					return fmt.Errorf("schedule connector after cancelled sync %s: %w", id, err)
				}
			}
		}
		if connectorLive {
			changed, err := syncChangedTables(ctx, tx.db, workspaceID, id)
			if err != nil {
				return err
			}
			if len(changed) > 0 {
				if err := tx.OweFoundryRefreshes(ctx, workspaceID, sync.ConnectorID, id, changed, refreshEvery); err != nil {
					return fmt.Errorf("owe the refreshes of cancelled sync %s: %w", id, err)
				}
			}
		}
		out, err = tx.GetConnectorSync(ctx, workspaceID, id)
		return err
	}
	var err error
	for range 3 {
		if err = s.WithTx(ctx, attempt); !isDeadlock(err) {
			break
		}
	}
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrConflict):
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("cancel connector sync %s: %w", id, err)
	}
	return out, nil
}

// syncChangedTables are the tables a sync changed: those it wrote a change
// batch of, but for dropping one, whose ontologies its loads no longer read.
func syncChangedTables(ctx context.Context, q Executor, workspaceID, syncID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT table_name FROM connector_change_batches
WHERE workspace_id=? AND sync_id=? AND kind<>'drop' ORDER BY table_name`, workspaceID, syncID)
	if err != nil {
		return nil, fmt.Errorf("list the tables sync %s changed: %w", syncID, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return nil, fmt.Errorf("scan a table sync %s changed: %w", syncID, err)
		}
		out = append(out, table)
	}
	return out, rows.Err()
}

// ConnectorTableTwins returns each of names that connector_tables can't hold
// beside an earlier one, spelled otherwise, with that earlier one. Its
// unique key takes names that differ by case or accents alone as one, and
// some that differ by more, depending on the collation the database was
// made with (ß and ss, or under utf8mb4_unicode_ci any two emoji), so MySQL
// says which: in the union, names take table_name's collation. They go in as
// one VALUES list, as a union of a SELECT each nests as deep as it has names:
// several thousand overrun Vitess's stack. It gives back the twins alone,
// since Vitess also caps the rows of an answer.
func (s *mysqlDB) ConnectorTableTwins(ctx context.Context, names []string) (map[string]string, error) {
	twins := map[string]string{}
	if len(names) < 2 {
		return twins, nil
	}
	places := make([]string, len(names))
	for i := range names {
		places[i] = fmt.Sprintf("ROW(%d, ?)", i)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT place, first FROM (
  SELECT place, MIN(place) OVER (PARTITION BY name) AS first FROM (
    SELECT 0 AS place, table_name AS name FROM connector_tables WHERE FALSE
    UNION ALL VALUES `+strings.Join(places, ", ")+`) n) t
WHERE place <> first`, toAnySlice(names)...)
	if err != nil {
		return nil, fmt.Errorf("compare connector table names: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var place, first int
		if err := rows.Scan(&place, &first); err != nil {
			return nil, fmt.Errorf("scan connector table names: %w", err)
		}
		if names[place] != names[first] {
			twins[names[place]] = names[first]
		}
	}
	return twins, rows.Err()
}

// UpsertConnectorTable points the table at its newest snapshot, only while
// workerID still holds t.SyncID's lease and the connector is live;
// ErrNotFound means it lost the lease or the connector is deleted. It holds
// the connector FOR SHARE, so a DeleteConnector that commits first leaves no
// table behind it. In the same transaction it records the snapshot it
// replaced for the sweep and, with a batch, the table's next change batch,
// setting batch.Seq and t.ChangeSeq.
//
// A table under another spelling of its name (Tickets renamed tickets) meets
// the old name's row, as the two are one to the unique key
// (ConnectorTableTwins). Every other reader goes by the exact name, which loads
// also hash into the table's source id, so it is a rename as any other: the
// old name is dropped as PruneConnectorTables drops it, in the same write
// since both rows can't be held at once, and the new one starts afresh, its
// batches numbered on from the old one's drop.
func (s *mysqlDB) UpsertConnectorTable(ctx context.Context, t *model.ConnectorTable, batch *model.ConnectorChangeBatch, workerID string) error {
	return s.withConnectorSyncLease(ctx, t.SyncID, workerID, func(tx *sql.Tx) error {
		if err := shareLiveConnector(ctx, tx, t.WorkspaceID, t.ConnectorID); err != nil {
			return err
		}
		var previousKey sql.NullString
		var stored string
		var seq int64
		err := tx.QueryRowContext(ctx, `SELECT table_name, s3_key, change_seq FROM connector_tables
WHERE connector_id=? AND table_name=? FOR UPDATE`, t.ConnectorID, t.TableName).Scan(&stored, &previousKey, &seq)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			// A table dropped and chosen again keeps its batches until they
			// expire, so its numbering goes on from them.
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM connector_change_batches
WHERE connector_id=? AND table_name=?`, t.ConnectorID, t.TableName).Scan(&seq); err != nil {
				return fmt.Errorf("read connector table %s batches: %w", t.TableName, err)
			}
		case err != nil:
			return fmt.Errorf("lock connector table %s: %w", t.TableName, err)
		case stored != t.TableName:
			if _, err := dropConnectorTables(ctx, tx, t.WorkspaceID, t.ConnectorID, t.SyncID, func(table string) bool { return table == stored }); err != nil {
				return err
			}
			previousKey, seq = sql.NullString{}, seq+1
		}
		t.ChangeSeq = seq
		if batch != nil {
			batch.Seq = seq + 1
			if err := insertChangeBatch(ctx, tx, batch); err != nil {
				return err
			}
			t.ChangeSeq = batch.Seq
		}
		if previousKey.Valid && previousKey.String != t.S3Key {
			if err := recordReplacedSnapshot(ctx, tx, t.WorkspaceID, t.ConnectorID, previousKey.String); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO connector_tables
  (id, connector_id, workspace_id, table_name, columns, primary_key, foreign_keys, s3_key, row_count, sync_id, synced_at,
   content_digest, change_seq, reconciled_at, source_scope, coverage)
VALUES (?, ?, ?, ?, CAST(? AS JSON), CAST(? AS JSON), CAST(? AS JSON), ?, ?, ?, ?, ?, ?, ?, ?, CAST(? AS JSON))
ON DUPLICATE KEY UPDATE columns=VALUES(columns), primary_key=VALUES(primary_key), foreign_keys=VALUES(foreign_keys),
  s3_key=VALUES(s3_key), row_count=VALUES(row_count), sync_id=VALUES(sync_id), synced_at=VALUES(synced_at),
  content_digest=VALUES(content_digest), change_seq=VALUES(change_seq),
  reconciled_at=VALUES(reconciled_at), source_scope=VALUES(source_scope), coverage=VALUES(coverage)`,
			t.ID, t.ConnectorID, t.WorkspaceID, t.TableName, string(t.Columns), string(t.PrimaryKey), string(t.ForeignKeys),
			t.S3Key, t.RowCount, t.SyncID, t.SyncedAt.UTC(), t.ContentDigest, t.ChangeSeq, utcPtr(t.ReconciledAt), t.SourceScope,
			coverageJSON(t.S3Key, t.Coverage))
		if err != nil {
			return fmt.Errorf("upsert connector table %s: %w", t.TableName, err)
		}
		return nil
	})
}

// TouchConnectorTable records that syncID read the table and found it
// unchanged: its snapshot stays, and reconciled marks a full read.
func (s *mysqlDB) TouchConnectorTable(ctx context.Context, connectorID, table, syncID string, reconciled bool, workerID string) error {
	return s.withConnectorSyncLease(ctx, syncID, workerID, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE connector_tables
SET sync_id=?, synced_at=NOW(6), reconciled_at=IF(?, NOW(6), reconciled_at)
WHERE connector_id=? AND table_name=?`, syncID, reconciled, connectorID, table)
		if err != nil {
			return fmt.Errorf("touch connector table %s: %w", table, err)
		}
		return nil
	})
}

// SetConnectorTablesReconciled records tables' last full read, of all or of
// none, without writing their snapshots, only while workerID still holds
// syncID's lease (ErrNotFound otherwise); each snapshot and the sync that
// wrote it stay as they are. A nil at owes the table a reconcile: a sync kept its snapshot
// while the connector's change cursor moved on, or wrote one the source
// counts more rows than, so the next sync reads it in full. A time is a
// full read that stopped at a limit then: its next is a reconcile interval
// away, and reconciled_at after synced_at says the table's last full read
// stopped at a limit until a sync writes it again. The Unix epoch owes the
// reconcile too, for a table this sync did read whole.
func (s *mysqlDB) SetConnectorTablesReconciled(ctx context.Context, connectorID string, tables []string, syncID string, at *time.Time, workerID string) error {
	return s.withConnectorSyncLease(ctx, syncID, workerID, func(tx *sql.Tx) error {
		for _, table := range tables {
			if _, err := tx.ExecContext(ctx, `UPDATE connector_tables SET reconciled_at=?
WHERE connector_id=? AND table_name=?`, utcPtr(at), connectorID, table); err != nil {
				return fmt.Errorf("set connector table %s reconciled: %w", table, err)
			}
		}
		return nil
	})
}

// SetConnectorTableCoverage records what is known of the days t's snapshot
// covers (t.Coverage) without writing the snapshot, only while workerID still
// holds syncID's lease (ErrNotFound otherwise). A table whose snapshot is no
// longer t's stays as it is.
func (s *mysqlDB) SetConnectorTableCoverage(ctx context.Context, t *model.ConnectorTable, syncID, workerID string) error {
	return s.withConnectorSyncLease(ctx, syncID, workerID, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE connector_tables SET coverage=CAST(? AS JSON)
WHERE connector_id=? AND table_name=? AND s3_key=?`, coverageJSON(t.S3Key, t.Coverage), t.ConnectorID, t.TableName, t.S3Key); err != nil {
			return fmt.Errorf("set connector table %s coverage: %w", t.TableName, err)
		}
		return nil
	})
}

// storedCoverage is a snapshot's coverage as a coverage column holds it. It
// names the snapshot, since a binary from before the column replaces the row's
// snapshot and leaves the coverage behind.
type storedCoverage struct {
	S3Key string `json:"s3_key"`
	model.TableCoverage
}

// coverageJSON is the coverage column of the snapshot at key; NULL when
// nothing is known of it.
func coverageJSON(key string, c model.TableCoverage) any {
	if c.Days == nil && len(c.Short) == 0 {
		return nil
	}
	raw, err := json.Marshal(storedCoverage{key, c})
	if err != nil {
		panic(err) // strings and numbers always encode
	}
	return string(raw)
}

// coverageOf reads a coverage column for the snapshot at key: unknown when it
// is another snapshot's, or can't be read.
func coverageOf(raw sql.NullString, key string) model.TableCoverage {
	var c storedCoverage
	if json.Unmarshal([]byte(raw.String), &c) != nil || c.S3Key != key {
		return model.TableCoverage{}
	}
	return c.TableCoverage
}

func insertChangeBatch(ctx context.Context, tx *sql.Tx, b *model.ConnectorChangeBatch) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO connector_change_batches
  (id, workspace_id, connector_id, table_name, seq, sync_id, kind, s3_key, inserts, updates, deletes)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, b.ID, b.WorkspaceID, b.ConnectorID, b.TableName, b.Seq, b.SyncID, string(b.Kind),
		b.S3Key, b.Inserts, b.Updates, b.Deletes)
	if isDuplicateKey(err) {
		return ErrConflict
	}
	if err != nil {
		return fmt.Errorf("insert change batch for %s: %w", b.TableName, err)
	}
	return nil
}

func recordReplacedSnapshot(ctx context.Context, tx Executor, workspaceID, connectorID, key string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO connector_replaced_snapshots (id, workspace_id, connector_id, s3_key)
VALUES (?, ?, ?, ?)`, id.New(), workspaceID, connectorID, key); err != nil {
		return fmt.Errorf("record replaced snapshot: %w", err)
	}
	return nil
}

// PruneConnectorTables removes the connector's tables not named in keep,
// only while workerID still holds syncID's lease and the connector is live
// (ErrNotFound otherwise), and returns their names. Each gets a drop batch,
// and its snapshot waits for the sweep.
func (s *mysqlDB) PruneConnectorTables(ctx context.Context, workspaceID, connectorID string, keep []string, syncID, workerID string) ([]string, error) {
	var removed []string
	err := s.withConnectorSyncLease(ctx, syncID, workerID, func(tx *sql.Tx) (err error) {
		removed, err = dropConnectorTables(ctx, tx, workspaceID, connectorID, syncID, func(table string) bool { return !slices.Contains(keep, table) })
		return err
	})
	if err != nil {
		return nil, err
	}
	return removed, nil
}

// DropExcludedConnectorTables removes the connector's tables named in
// excluded, the tables it leaves out (model.Connector.ExcludedTables), as
// PruneConnectorTables removes a table no longer kept, and returns their
// names. In the same transaction each live ontology with refresh on whose
// current load reads one owes a refresh due now (OweFoundryRefreshes), as a
// deleted connector's do: the refresh no longer reads the tables, which
// takes their rows out of its graph when its version doesn't map them; while
// it maps one, the refresh fails for good naming it, and the current load
// serves on until the version is revised or the table is synced again. An
// ontology with refresh off keeps them until its next load. Like every
// write of what loads read, it locks the workspace's live ontologies before
// the connector.
func (s *mysqlDB) DropExcludedConnectorTables(ctx context.Context, workspaceID, connectorID string, excluded []string, syncID, workerID string) ([]string, error) {
	var removed []string
	err := s.withConnectorSyncLease(ctx, syncID, workerID, func(sqlTx *sql.Tx) (err error) {
		tx := &mysqlDB{db: sqlTx, workspaces: s.workspaces}
		if _, err := tx.lockLiveFoundryOntologies(ctx, workspaceID); err != nil {
			return err
		}
		removed, err = dropConnectorTables(ctx, sqlTx, workspaceID, connectorID, syncID, func(table string) bool { return slices.Contains(excluded, table) })
		if err != nil || len(removed) == 0 {
			return err
		}
		return tx.OweFoundryRefreshes(ctx, workspaceID, connectorID, "", removed, 0)
	})
	if err != nil {
		return nil, err
	}
	return removed, nil
}

// dropConnectorTables removes the live connector's tables drop names, in tx,
// and returns their names: each gets a drop batch, and its snapshot waits
// for the sweep.
func dropConnectorTables(ctx context.Context, tx *sql.Tx, workspaceID, connectorID, syncID string, drop func(table string) bool) ([]string, error) {
	if err := shareLiveConnector(ctx, tx, workspaceID, connectorID); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, table_name, s3_key, change_seq FROM connector_tables
WHERE connector_id=? AND workspace_id=? FOR UPDATE`, connectorID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list connector tables: %w", err)
	}
	type dropped struct {
		id, table, key string
		seq            int64
	}
	var drops []dropped
	for rows.Next() {
		var d dropped
		if err := rows.Scan(&d.id, &d.table, &d.key, &d.seq); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan connector table: %w", err)
		}
		if drop(d.table) {
			drops = append(drops, d)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list connector tables: %w", err)
	}
	var removed []string
	for _, d := range drops {
		batch := &model.ConnectorChangeBatch{ID: id.New(), WorkspaceID: workspaceID, ConnectorID: connectorID, TableName: d.table,
			Seq: d.seq + 1, SyncID: syncID, Kind: model.ConnectorDropBatch}
		if err := insertChangeBatch(ctx, tx, batch); err != nil {
			return nil, err
		}
		if err := recordReplacedSnapshot(ctx, tx, workspaceID, connectorID, d.key); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM connector_tables WHERE id=?`, d.id); err != nil {
			return nil, fmt.Errorf("delete connector table %s: %w", d.table, err)
		}
		removed = append(removed, d.table)
	}
	return removed, nil
}

// ListReplacedSnapshots looks at the next limit replaced snapshots recorded
// before before, oldest first, from just after after, and returns those the
// sweep may delete: all but those a reload or a continued load still reads
// (loadPinnedSnapshots). next is where the pass stands, for the next call's
// after, and the zero cursor once it reached the end, so the next pass starts
// over. The cursor passes over a kept snapshot as over any other, so however
// many are kept, a call costs one page and none holds back those behind it.
func (s *mysqlDB) ListReplacedSnapshots(ctx context.Context, before time.Time, after model.ReplacedSnapshotCursor, limit int) (
	sweepable []*model.ReplacedSnapshot, next model.ReplacedSnapshotCursor, err error) {
	// The index on replaced_at holds the id after it, so it gives the page in
	// order; left to choose, MySQL may read and sort the whole table instead.
	q, args := `SELECT id, workspace_id, connector_id, s3_key, replaced_at
FROM connector_replaced_snapshots FORCE INDEX (connector_replaced_snapshots_age_idx) WHERE replaced_at < ?`, []any{before.UTC()}
	if after.ID != "" {
		q += ` AND replaced_at >= ? AND (replaced_at > ? OR id > ?)`
		args = append(args, after.ReplacedAt.UTC(), after.ReplacedAt.UTC(), after.ID)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY replaced_at, id LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, model.ReplacedSnapshotCursor{}, fmt.Errorf("list replaced snapshots: %w", err)
	}
	page, err := scanAll(rows, func(row rowScanner) (*model.ReplacedSnapshot, error) {
		r := &model.ReplacedSnapshot{}
		return r, row.Scan(&r.ID, &r.WorkspaceID, &r.ConnectorID, &r.S3Key, &r.ReplacedAt)
	})
	if err != nil {
		return nil, model.ReplacedSnapshotCursor{}, fmt.Errorf("read replaced snapshots: %w", err)
	}
	if len(page) == 0 {
		return nil, model.ReplacedSnapshotCursor{}, nil
	}
	pinned, err := s.loadPinnedSnapshots(ctx, page)
	if err != nil {
		return nil, model.ReplacedSnapshotCursor{}, err
	}
	for _, r := range page {
		if !pinned[snapshotPin{r.ConnectorID, r.S3Key}] {
			sweepable = append(sweepable, r)
		}
	}
	if len(page) == limit {
		last := page[len(page)-1]
		next = model.ReplacedSnapshotCursor{ReplacedAt: last.ReplacedAt, ID: last.ID}
	}
	return sweepable, next, nil
}

// snapshotPin is a snapshot as a load records it (foundry_load_sources).
type snapshotPin struct{ connectorID, s3Key string }

// loadPinnedSnapshots says which of page a load of a live ontology may still
// read, where the snapshot's connector is live:
//   - its current load holds it, and that load's version declares subgraphs: a
//     subgraph reload reads the tables outside its selection at the snapshots
//     the load holds;
//   - a load created since the current one pinned it, and failed for a
//     reason that may pass: it can be continued (RetryFoundryLoad), or is
//     being. Its pins are kept, even once a later job of it fails for good,
//     until it ends ready or partial, a newer load is current or it is
//     deleted. Retention keeps such loads few (retainFoundryLoads).
//
// For each it reads each ontology of the page's workspaces once, whatever the
// page holds, then its load, version, sources and connectors by primary key, and
// an unsplit ontology's sources not at all. No index leads from a snapshot to
// the ontology whose current load holds it, so asking snapshot by snapshot
// scans every ontology for each. STRAIGHT_JOIN keeps MySQL to this order
// whatever its statistics say.
func (s *mysqlDB) loadPinnedSnapshots(ctx context.Context, page []*model.ReplacedSnapshot) (map[snapshotPin]bool, error) {
	workspaces, keys := make([]string, len(page)), make([]string, len(page))
	for i, r := range page {
		workspaces[i], keys[i] = r.WorkspaceID, r.S3Key
	}
	slices.Sort(workspaces)
	workspaces = slices.Compact(workspaces)
	rows, err := s.db.QueryContext(ctx, `SELECT STRAIGHT_JOIN s.connector_id, s.s3_key
FROM foundry_ontologies o
JOIN foundry_loads l ON l.id = o.current_load_id
JOIN foundry_ontology_versions v ON v.id = l.version_id AND v.subgraphs IS NOT NULL
JOIN foundry_load_sources s ON s.load_id = l.id AND s.s3_key IN (`+idPlaceholders(len(keys))+`)
JOIN connectors c ON c.id = s.connector_id AND c.deleted_at IS NULL
WHERE o.workspace_id IN (`+idPlaceholders(len(workspaces))+`) AND o.deleted_at IS NULL`,
		append(toAnySlice(keys), toAnySlice(workspaces)...)...)
	if err != nil {
		return nil, fmt.Errorf("list snapshots current loads hold: %w", err)
	}
	defer rows.Close()
	pinned := map[snapshotPin]bool{}
	for rows.Next() {
		var p snapshotPin
		if err := rows.Scan(&p.connectorID, &p.s3Key); err != nil {
			return nil, fmt.Errorf("read snapshots current loads hold: %w", err)
		}
		pinned[p] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list snapshots current loads hold: %w", err)
	}
	// The loads created since the current one by foundry_loads_list_idx, each
	// one's jobs by foundry_load_jobs_load_kind_idx, their pins read here.
	continued, err := s.db.QueryContext(ctx, `SELECT STRAIGHT_JOIN j.sources
FROM foundry_ontologies o
LEFT JOIN foundry_loads c ON c.id = o.current_load_id
JOIN foundry_loads l ON l.ontology_id = o.id AND l.created_at >= COALESCE(c.created_at, '1970-01-01') AND l.status IN ('failed', 'writing')
JOIN foundry_load_jobs j ON j.load_id = l.id AND j.kind = 'load' AND j.sources IS NOT NULL
  AND JSON_EXTRACT(j.report, '$.continuable') = CAST('true' AS JSON)
WHERE o.workspace_id IN (`+idPlaceholders(len(workspaces))+`) AND o.deleted_at IS NULL`, toAnySlice(workspaces)...)
	if err != nil {
		return nil, fmt.Errorf("list snapshots continued loads read: %w", err)
	}
	held, err := scanAll(continued, func(row rowScanner) (pins []model.FoundryLoadSource, err error) {
		var raw []byte
		if err := row.Scan(&raw); err != nil {
			return nil, err
		}
		return pins, json.Unmarshal(raw, &pins)
	})
	if err != nil {
		return nil, fmt.Errorf("read snapshots continued loads read: %w", err)
	}
	var connectors []string
	read := map[snapshotPin]bool{}
	for _, pin := range slices.Concat(held...) {
		if slices.Contains(keys, pin.S3Key) {
			read[snapshotPin{pin.ConnectorID, pin.S3Key}] = true
			connectors = append(connectors, pin.ConnectorID)
		}
	}
	if len(read) == 0 {
		return pinned, nil
	}
	live, err := s.liveConnectors(ctx, connectors)
	if err != nil {
		return nil, err
	}
	for pin := range read {
		if live[pin.connectorID] {
			pinned[pin] = true
		}
	}
	return pinned, nil
}

// liveConnectors says which of the connectors ids are not deleted.
func (s *mysqlDB) liveConnectors(ctx context.Context, ids []string) (map[string]bool, error) {
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM connectors WHERE id IN (`+idPlaceholders(len(ids))+`) AND deleted_at IS NULL`,
		toAnySlice(ids)...)
	if err != nil {
		return nil, fmt.Errorf("list live connectors: %w", err)
	}
	found, err := scanStrings(rows)
	if err != nil {
		return nil, fmt.Errorf("list live connectors: %w", err)
	}
	live := make(map[string]bool, len(found))
	for _, id := range found {
		live[id] = true
	}
	return live, nil
}

func (s *mysqlDB) DeleteReplacedSnapshot(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM connector_replaced_snapshots WHERE id=?`, id)
	return err
}

// ListPinnedSnapshotKeys returns every snapshot key a queued or running load
// job reads; the sweep keeps them.
func (s *mysqlDB) ListPinnedSnapshotKeys(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sources FROM foundry_load_jobs
WHERE status IN ('queued', 'running') AND sources IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var sources []model.FoundryLoadSource
		if err := json.Unmarshal([]byte(raw), &sources); err != nil {
			return nil, fmt.Errorf("decode load job sources: %w", err)
		}
		for _, src := range sources {
			keys = append(keys, src.S3Key)
		}
	}
	return keys, rows.Err()
}

// changeBatchColumns are a batch's columns, of connector_change_batches b.
const changeBatchColumns = `b.id, b.workspace_id, b.connector_id, b.table_name, b.seq, b.sync_id, b.kind, b.s3_key,
  b.inserts, b.updates, b.deletes, b.created_at`

// ListConnectorChangeBatches returns the batches syncID recorded, by table.
func (s *mysqlDB) ListConnectorChangeBatches(ctx context.Context, workspaceID, syncID string) ([]*model.ConnectorChangeBatch, error) {
	return s.queryChangeBatches(ctx, "SELECT "+changeBatchColumns+` FROM connector_change_batches b
WHERE b.workspace_id=? AND b.sync_id=? ORDER BY b.table_name`, workspaceID, syncID)
}

// ListChangeBatchesOfSyncs returns, by sync, the batches each of the
// workspace's syncs named recorded, by table; naming none reads nothing.
func (s *mysqlDB) ListChangeBatchesOfSyncs(ctx context.Context, workspaceID string, syncIDs []string) (map[string][]*model.ConnectorChangeBatch, error) {
	out := map[string][]*model.ConnectorChangeBatch{}
	if len(syncIDs) == 0 {
		return out, nil
	}
	batches, err := s.queryChangeBatches(ctx, "SELECT "+changeBatchColumns+` FROM connector_change_batches b
WHERE b.workspace_id=? AND b.sync_id IN (`+idPlaceholders(len(syncIDs))+`) ORDER BY b.table_name`, append([]any{workspaceID}, toAnySlice(syncIDs)...)...)
	if err != nil {
		return nil, err
	}
	for _, b := range batches {
		out[b.SyncID] = append(out[b.SyncID], b)
	}
	return out, nil
}

// ListConnectorChangeBatchesAfter returns the table's batches numbered after
// afterSeq up to toSeq, by seq, through the table's unique seq key.
func (s *mysqlDB) ListConnectorChangeBatchesAfter(ctx context.Context, workspaceID, connectorID, table string, afterSeq, toSeq int64) (
	[]*model.ConnectorChangeBatch, error) {
	return s.queryChangeBatches(ctx, "SELECT "+changeBatchColumns+` FROM connector_change_batches b
WHERE b.connector_id=? AND b.table_name=? AND b.seq > ? AND b.seq <= ? AND b.workspace_id=? ORDER BY b.seq`,
		connectorID, table, afterSeq, toSeq, workspaceID)
}

// ListExpiredChangeBatches returns up to limit batches nothing reads again,
// oldest first: those created before before, and those of a deleted
// connector, whatever their age. Each half reads an index: the batches' age,
// or their connector's.
func (s *mysqlDB) ListExpiredChangeBatches(ctx context.Context, before time.Time, limit int) ([]*model.ConnectorChangeBatch, error) {
	return s.queryChangeBatches(ctx, `(SELECT `+changeBatchColumns+` FROM connector_change_batches b
 WHERE b.created_at < ? ORDER BY b.created_at, b.id LIMIT ?)
UNION ALL
(SELECT `+changeBatchColumns+` FROM connectors c JOIN connector_change_batches b ON b.connector_id = c.id
 WHERE c.deleted_at IS NOT NULL AND b.created_at >= ? ORDER BY b.created_at, b.id LIMIT ?)
ORDER BY created_at, id LIMIT ?`, before.UTC(), limit, before.UTC(), limit, limit)
}

func (s *mysqlDB) DeleteConnectorChangeBatch(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM connector_change_batches WHERE id=?`, id)
	return err
}

func (s *mysqlDB) queryChangeBatches(ctx context.Context, query string, args ...any) ([]*model.ConnectorChangeBatch, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.ConnectorChangeBatch
	for rows.Next() {
		var b model.ConnectorChangeBatch
		var kind string
		var key sql.NullString
		if err := rows.Scan(&b.ID, &b.WorkspaceID, &b.ConnectorID, &b.TableName, &b.Seq, &b.SyncID, &kind, &key,
			&b.Inserts, &b.Updates, &b.Deletes, &b.CreatedAt); err != nil {
			return nil, err
		}
		b.Kind = model.ConnectorChangeKind(kind)
		if key.Valid {
			b.S3Key = &key.String
		}
		out = append(out, &b)
	}
	return out, rows.Err()
}

// withConnectorSyncLease runs fn in a transaction that holds the sync row
// locked, so a lease takeover cannot interleave with fn's writes.
func (s *mysqlDB) withConnectorSyncLease(ctx context.Context, syncID, workerID string, fn func(*sql.Tx) error) (err error) {
	if s.root == nil {
		return fmt.Errorf("connector table write requires a root database connection")
	}
	tx, err := s.root.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin connector table write: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	var owned string
	err = tx.QueryRowContext(ctx, `SELECT id FROM connector_syncs
WHERE id=? AND status='running' AND lease_owner=? FOR UPDATE`, syncID, workerID).Scan(&owned)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock connector sync %s: %w", syncID, err)
	}
	if err = fn(tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit connector table write: %w", err)
	}
	return nil
}

// ListConnectorTables returns a connector's synced tables, by name.
func (s *mysqlDB) ListConnectorTables(ctx context.Context, workspaceID, connectorID string) ([]*model.ConnectorTable, error) {
	tables, err := s.ListTablesOfConnectors(ctx, workspaceID, []string{connectorID})
	return tables[connectorID], err
}

// ListTablesOfConnectors returns, by connector, the synced tables of each of
// the workspace's connectors named, by name; naming none reads nothing.
func (s *mysqlDB) ListTablesOfConnectors(ctx context.Context, workspaceID string, connectorIDs []string) (map[string][]*model.ConnectorTable, error) {
	out := map[string][]*model.ConnectorTable{}
	if len(connectorIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, connector_id, workspace_id, table_name, columns, primary_key, foreign_keys, s3_key, row_count, sync_id, synced_at,
  content_digest, change_seq, reconciled_at, source_scope, coverage
FROM connector_tables WHERE connector_id IN (`+idPlaceholders(len(connectorIDs))+`) AND workspace_id=? ORDER BY table_name`,
		append(toAnySlice(connectorIDs), workspaceID)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t model.ConnectorTable
		var columns, primaryKey, foreignKeys string
		var reconciled sql.NullTime
		var coverage sql.NullString
		if err := rows.Scan(&t.ID, &t.ConnectorID, &t.WorkspaceID, &t.TableName, &columns, &primaryKey, &foreignKeys,
			&t.S3Key, &t.RowCount, &t.SyncID, &t.SyncedAt, &t.ContentDigest, &t.ChangeSeq, &reconciled, &t.SourceScope, &coverage); err != nil {
			return nil, err
		}
		t.Columns, t.PrimaryKey, t.ForeignKeys = []byte(columns), []byte(primaryKey), []byte(foreignKeys)
		if reconciled.Valid {
			t.ReconciledAt = &reconciled.Time
		}
		t.Coverage = coverageOf(coverage, t.S3Key)
		out[t.ConnectorID] = append(out[t.ConnectorID], &t)
	}
	return out, rows.Err()
}

func scanConnectorSync(scanner rowScanner) (*model.ConnectorSync, error) {
	var sync model.ConnectorSync
	var status string
	var leaseOwner, errText, requestedBy sql.NullString
	var leaseUntil, startedAt, finishedAt, lastProgress sql.NullTime
	var rowsSynced sql.NullInt64
	var state []byte
	var origin, mode string
	var windowStart, windowEnd sql.NullString
	if err := scanner.Scan(&sync.ID, &sync.ConnectorID, &sync.WorkspaceID, &status, &leaseOwner, &leaseUntil,
		&sync.Attempts, &sync.NextAttemptAt, &errText, &rowsSynced, &requestedBy, &sync.CreatedAt, &startedAt, &finishedAt,
		&lastProgress, &state, &origin, &mode, &windowStart, &windowEnd,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	sync.Status = model.ConnectorSyncStatus(status)
	sync.WindowStart, sync.WindowEnd = windowStart.String, windowEnd.String
	if state != nil {
		if err := json.Unmarshal(state, &sync.State); err != nil {
			return nil, fmt.Errorf("connector sync %s running state: %w", sync.ID, err)
		}
	}
	sync.Origin, sync.Mode = model.ConnectorSyncOrigin(origin), model.ConnectorSyncMode(mode)
	if leaseOwner.Valid {
		sync.LeaseOwner = &leaseOwner.String
	}
	if leaseUntil.Valid {
		sync.LeaseUntil = &leaseUntil.Time
	}
	if errText.Valid {
		sync.Error = &errText.String
	}
	if rowsSynced.Valid {
		sync.RowsSynced = &rowsSynced.Int64
	}
	if requestedBy.Valid {
		sync.RequestedByUserID = &requestedBy.String
	}
	if startedAt.Valid {
		sync.StartedAt = &startedAt.Time
	}
	if finishedAt.Valid {
		sync.FinishedAt = &finishedAt.Time
	}
	if lastProgress.Valid {
		sync.LastProgressAt = &lastProgress.Time
	}
	return &sync, nil
}
