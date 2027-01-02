package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
	"strings"
	"time"
)

// utcPtr passes a time to MySQL in UTC, keeping nil as NULL.
func utcPtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC()
}

const connectorColumns = `id, workspace_id, kind, name, config, secret_ciphertext, secret_key_id,
       secret_hint, created_by_user_id, created_at, updated_at, sync_every_seconds, next_sync_at, schedule_paused, change_cursor,
       account_id, account_user_id, account_label, account_generation, account_broken, account_broken_at, account_checked_at,
       account_connected_at, account_identity, pushed, excluded_tables`

// CreateConnector stores a new connector. One with an Account is a signed-in
// connector's first sign-in: generation 1, connected and vended for now. An
// event source is pushed whatever c.Pushed says. The call's audit event is
// staged with the connector, naming it.
func (s *mysqlDB) CreateConnector(ctx context.Context, c *model.Connector) error {
	var accountID, accountUser, accountLabel, accountIdentity any
	generation, connected := 0, "NULL"
	if a := c.Account; a != nil {
		accountID, accountUser, accountLabel, accountIdentity, generation, connected = a.ID, a.UserID, a.Label, nullString(a.Identity), 1,
			"NOW(6)"
	}
	return s.inTx(ctx, func(tx *mysqlDB) error {
		if _, err := tx.db.ExecContext(ctx, `
INSERT INTO connectors
  (id, workspace_id, kind, name, config, secret_ciphertext, secret_key_id, secret_hint, created_by_user_id,
   sync_every_seconds, next_sync_at, account_id, account_user_id, account_label, account_identity, account_generation,
   account_checked_at, account_connected_at, pushed, excluded_tables)
VALUES (?, ?, ?, ?, CAST(? AS JSON), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, `+connected+`, `+connected+`, ?, CAST(? AS JSON))`,
			c.ID, c.WorkspaceID, c.Kind, c.Name, string(c.Config), c.SecretCiphertext, c.SecretKeyID,
			c.SecretHint, c.CreatedByUserID, c.SyncEverySeconds, utcPtr(c.NextSyncAt), accountID, accountUser, accountLabel, accountIdentity,
			generation, c.Pushed || model.TakesPieces(c.Kind), excludedTablesJSON(c.ExcludedTables),
		); err != nil {
			return err
		}
		return tx.stageAudit(ctx, audit.Ref{ID: c.ID, Name: c.Name})
	})
}

func (s *mysqlDB) GetConnector(ctx context.Context, workspaceID, id string) (*model.Connector, error) {
	return scanConnector(s.db.QueryRowContext(ctx, "SELECT "+connectorColumns+`
FROM connectors WHERE id=? AND workspace_id=? AND deleted_at IS NULL`, id, workspaceID))
}

// GetConnectorName returns the name of the workspace's connector, deleted
// or not: a deleted connector keeps its row (deleteConnector sets its
// deleted_at), so what read a source of it names it. ErrNotFound when the
// workspace has no such connector.
func (s *mysqlDB) GetConnectorName(ctx context.Context, workspaceID, id string) (string, error) {
	var name string
	err := s.db.QueryRowContext(ctx, `SELECT name FROM connectors WHERE id=? AND workspace_id=?`, id, workspaceID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return name, err
}

func (s *mysqlDB) ListConnectors(ctx context.Context, workspaceID string) ([]*model.Connector, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+connectorColumns+`
FROM connectors WHERE workspace_id=? AND deleted_at IS NULL ORDER BY created_at, id`, workspaceID)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanConnector)
}

func (s *mysqlDB) UpdateConnector(ctx context.Context, workspaceID, id string, update model.ConnectorUpdate) error {
	return s.updateConnector(ctx, workspaceID, id, update, true, nil)
}

// updateConnector applies update to a live connector of the workspace
// (ErrNotFound otherwise), staging the call's audit event with it. New
// settings null the change cursor when nullCursor says so, but for those
// that only add tables to the stored ones (ConnectorUpdate.AddsTablesTo);
// pushed, when set, is stored too.
func (s *mysqlDB) updateConnector(ctx context.Context, workspaceID, id string, update model.ConnectorUpdate, nullCursor bool,
	pushed *bool) error {
	var assignments []string
	var args []any
	if update.Name != nil {
		assignments = append(assignments, "name=?")
		args = append(args, *update.Name)
	}
	if update.Config != nil {
		if was := update.AddsTablesTo; nullCursor && was != nil {
			// Ahead of config and excluded_tables, whose stored values it
			// compares: MySQL sets columns in the order written.
			assignments = append(assignments, "change_cursor=IF(config=CAST(? AS JSON) AND excluded_tables <=> CAST(? AS JSON), change_cursor, NULL)")
			args = append(args, string(was.Config), excludedTablesJSON(was.ExcludedTables))
		} else if nullCursor {
			// New settings may point elsewhere, so the change cursor no longer applies.
			assignments = append(assignments, "change_cursor=NULL")
		}
		assignments = append(assignments, "config=CAST(? AS JSON)", "secret_ciphertext=?", "secret_key_id=?", "secret_hint=?")
		args = append(args, string(update.Config), update.SecretCiphertext, update.SecretKeyID, update.SecretHint)
	}
	if update.ExcludedTables != nil {
		assignments = append(assignments, "excluded_tables=CAST(? AS JSON)")
		args = append(args, excludedTablesJSON(*update.ExcludedTables))
	}
	if pushed != nil {
		assignments = append(assignments, "pushed=?")
		args = append(args, *pushed)
	}
	if update.Schedule != nil {
		assignments = append(assignments, "sync_every_seconds=?", "next_sync_at=?", "schedule_paused=NULL")
		args = append(args, update.Schedule.SyncEverySeconds, utcPtr(update.Schedule.NextSyncAt))
	}
	if len(assignments) == 0 {
		return fmt.Errorf("connector update is empty")
	}
	assignments = append(assignments, "updated_at=NOW(6)")
	args = append(args, id, workspaceID)
	return s.inTx(ctx, func(tx *mysqlDB) error {
		if err := execOrNotFound(ctx, tx.db, `UPDATE connectors SET `+strings.Join(assignments, ", ")+`
WHERE id=? AND workspace_id=? AND deleted_at IS NULL`, args...); err != nil {
			return err
		}
		return tx.stageAudit(ctx, audit.Ref{})
	})
}

// RenewConnectorSecret replaces a live connector's credential, sealed as
// was, with the one its provider renewed, and says whether it did: one a
// person entered since stays. Its hint, schedule and updated_at stay too, and
// it records no audit event, as no one changed the connector.
func (s *mysqlDB) RenewConnectorSecret(ctx context.Context, workspaceID, connectorID string, was, sealed []byte, keyID string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE connectors SET secret_ciphertext=?, secret_key_id=?, updated_at=updated_at
WHERE id=? AND workspace_id=? AND deleted_at IS NULL AND secret_ciphertext=?`, sealed, keyID, connectorID, workspaceID, was)
	if err != nil {
		return false, fmt.Errorf("renew connector %s credential: %w", connectorID, err)
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// DeleteConnector deletes a live connector of the workspace with what its
// syncs wrote (deleteConnector), in one transaction that locks as every
// writer of documents does: the workspace's live ontologies, then the
// connector, FOR UPDATE, then its sets and documents. Each ontology with
// refresh on whose current load reads one of its tables owes a refresh due
// now (OweFoundryRefreshes), which leaves out a table its version doesn't
// map, and fails for good, naming it, while the version maps one, the
// current load serving on until the version is revised; one whose live or
// current load holds one of its documents takes them out of the graph with
// an extract (oweFoundryRemovals). A connector read through Helix's Slack
// app (one with a feed) keeps nothing past its delete: its documents leave
// every load, refresh on or off, and the other loads holding them are
// deleted (expireFoundryLoads), as the app's days leaving the window do.
// ErrNotFound means the workspace has no such live connector.
func (s *mysqlDB) DeleteConnector(ctx context.Context, workspaceID, id string) error {
	return s.withTx(ctx, func(tx *mysqlDB) error {
		ontologies, err := tx.lockLiveFoundryOntologies(ctx, workspaceID)
		if err != nil {
			return err
		}
		var locked string
		err = tx.db.QueryRowContext(ctx, `SELECT id FROM connectors WHERE id=? AND workspace_id=? AND deleted_at IS NULL FOR UPDATE`,
			id, workspaceID).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock connector %s: %w", id, err)
		}
		var fed bool
		if err := tx.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_slack_feeds WHERE live_connector=?)`, id).Scan(&fed); err != nil {
			return fmt.Errorf("read connector %s Slack feed: %w", id, err)
		}
		tables, sets, err := tx.deleteConnector(ctx, workspaceID, id)
		if err != nil {
			return err
		}
		if err := tx.stageAudit(ctx, audit.Ref{}); err != nil {
			return err
		}
		if len(tables) > 0 {
			if err := tx.OweFoundryRefreshes(ctx, workspaceID, id, "", tables, 0); err != nil {
				return err
			}
		}
		switch {
		case len(sets) == 0:
			return nil
		case !fed:
			return tx.oweFoundryRemovals(ctx, ontologies, true)
		}
		rows, err := tx.db.QueryContext(ctx, `SELECT set_id, MAX(source_at) FROM foundry_documents
WHERE set_id IN (`+idPlaceholders(len(sets))+`) AND status='deleted' AND source_at IS NOT NULL GROUP BY set_id`, toAnySlice(sets)...)
		if err != nil {
			return fmt.Errorf("read connector %s deleted documents: %w", id, err)
		}
		expired := map[string]time.Time{}
		for rows.Next() {
			var set string
			var newest time.Time
			if err := rows.Scan(&set, &newest); err != nil {
				_ = rows.Close()
				return err
			}
			expired[set] = newest
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		return tx.expireFoundryLoads(ctx, ontologies, expired)
	})
}

// DeleteWorkspaceConnectors deletes every live connector of a workspace
// being deleted, with what its syncs wrote, as DeleteConnector does but
// owing no refresh: the workspace's ontologies go with it. ErrConflict means
// a sync of one of the workspace's connectors is still live, or waits to
// follow one (EnqueueConnectorFollowUp); the caller
// retries once it ends. None starts reading again: a sync of a workspace
// being deleted fails at its start (syncer.Run).
func (s *mysqlDB) DeleteWorkspaceConnectors(ctx context.Context, workspaceID string) error {
	return s.withTx(ctx, func(tx *mysqlDB) error {
		var live bool
		if err := tx.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM connectors c
  JOIN connector_syncs s ON s.connector_id = c.id AND s.active_key IS NOT NULL WHERE c.workspace_id=?)`, workspaceID).Scan(&live); err != nil {
			return fmt.Errorf("find live syncs: %w", err)
		}
		if live {
			return ErrConflict
		}
		if _, err := tx.lockLiveFoundryOntologies(ctx, workspaceID); err != nil {
			return err
		}
		rows, err := tx.db.QueryContext(ctx, `SELECT id FROM connectors WHERE workspace_id=? AND deleted_at IS NULL ORDER BY id FOR UPDATE`,
			workspaceID)
		if err != nil {
			return fmt.Errorf("lock connectors: %w", err)
		}
		ids, err := scanStrings(rows)
		if err != nil {
			return fmt.Errorf("lock connectors: %w", err)
		}
		for _, id := range ids {
			if _, _, err := tx.deleteConnector(ctx, workspaceID, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// deleteConnector deletes a connector of the workspace and what its syncs
// wrote, and returns the names of the tables and the ids of the sets it had.
// The caller holds the workspace's live ontologies, then the connector, FOR
// UPDATE; this locks its sets, documents and tables after them:
//   - its sets are deleted, and so is each of their live documents, whose
//     prefix waits for the sweep (a purge row each, ListFoundryDocumentPurges),
//     with its read, if any;
//   - each table's snapshot waits for the sweep as a replaced one does
//     (ListReplacedSnapshots), sparing it while a live load job pins it,
//     and the table goes;
//   - its change batches go at the sweep's next tick (ListExpiredChangeBatches);
//   - an event source's live send tokens are revoked, so none outlives it,
//     and its batches wait for the sync worker's purge of deleted sources
//     (ListFoundryEventBatchPurges). No other kind has either;
//   - its source's audiences go (foundry_source_*);
//   - a signed-in connector's account waits for the sync worker's purge,
//     which deletes it from the broker (ListConnectorAccountPurges), unless
//     another live connector reads with it;
//   - a Slack connector's feed is unbound (unbindFoundrySlackFeed): what it
//     holds goes at the Slack sweep's next tick.
func (s *mysqlDB) deleteConnector(ctx context.Context, workspaceID, id string) (tables, sets []string, err error) {
	var kind string
	var accountID, accountUser sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT kind, account_id, account_user_id FROM connectors WHERE id=?`, id).Scan(
		&kind, &accountID, &accountUser); err != nil {
		return nil, nil, fmt.Errorf("read connector %s account: %w", id, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE connectors SET deleted_at=NOW(6), updated_at=NOW(6), next_sync_at=NULL WHERE id=?`,
		id); err != nil {
		return nil, nil, fmt.Errorf("delete connector %s: %w", id, err)
	}
	if accountID.Valid {
		if err := s.purgeUnusedAccount(ctx, workspaceID, kind, accountID.String, accountUser.String); err != nil {
			return nil, nil, err
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_event_source_tokens SET revoked_at=NOW(6)
WHERE connector_id=? AND workspace_id=? AND revoked_at IS NULL`, id, workspaceID); err != nil {
		return nil, nil, fmt.Errorf("revoke connector %s send tokens: %w", id, err)
	}
	if err := s.unbindFoundrySlackFeed(ctx, id); err != nil {
		return nil, nil, err
	}
	// What its source shares with whom goes with it.
	for _, table := range []string{"foundry_source_item_members", "foundry_source_items", "foundry_source_people", "foundry_source_audiences"} {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE connector_id=?`, id); err != nil {
			return nil, nil, fmt.Errorf("delete connector %s %s: %w", id, table, err)
		}
	}
	// Its grants, and its tables', go with it; its sets' go below.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM foundry_access_grants WHERE workspace_id=? AND connector_id=?`, workspaceID, id); err != nil {
		return nil, nil, fmt.Errorf("delete connector %s grants: %w", id, err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM foundry_document_sets
WHERE connector_id=? AND workspace_id=? AND live_key=1 ORDER BY id FOR UPDATE`, id, workspaceID)
	if err != nil {
		return nil, nil, fmt.Errorf("lock connector %s sets: %w", id, err)
	}
	if sets, err = scanStrings(rows); err != nil {
		return nil, nil, fmt.Errorf("lock connector %s sets: %w", id, err)
	}
	if len(sets) > 0 {
		in := idPlaceholders(len(sets))
		if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_document_purges (document_id, workspace_id)
SELECT id, workspace_id FROM foundry_documents WHERE set_id IN (`+in+`) AND status='uploaded'`, toAnySlice(sets)...); err != nil {
			return nil, nil, fmt.Errorf("purge connector %s documents: %w", id, err)
		}
		if _, err := s.db.ExecContext(ctx, `DELETE r FROM foundry_document_reads r JOIN foundry_documents d ON d.id=r.document_id
WHERE d.set_id IN (`+in+`) AND d.status='uploaded'`, toAnySlice(sets)...); err != nil {
			return nil, nil, fmt.Errorf("delete connector %s documents' reads: %w", id, err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_documents SET status='deleted', deleted_at=NOW(6)
WHERE set_id IN (`+in+`) AND status='uploaded'`, toAnySlice(sets)...); err != nil {
			return nil, nil, fmt.Errorf("delete connector %s documents: %w", id, err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_document_sets SET deleted_at=NOW(6), live_key=NULL WHERE id IN (`+in+`)`,
			toAnySlice(sets)...); err != nil {
			return nil, nil, fmt.Errorf("delete connector %s sets: %w", id, err)
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM foundry_access_grants WHERE workspace_id=? AND document_set_id IN (`+in+`)`,
			append([]any{workspaceID}, toAnySlice(sets)...)...); err != nil {
			return nil, nil, fmt.Errorf("delete connector %s sets' grants: %w", id, err)
		}
	}
	rows, err = s.db.QueryContext(ctx, `SELECT table_name, s3_key FROM connector_tables
WHERE connector_id=? AND workspace_id=? ORDER BY table_name FOR UPDATE`, id, workspaceID)
	if err != nil {
		return nil, nil, fmt.Errorf("lock connector %s tables: %w", id, err)
	}
	var keys []string
	for rows.Next() {
		var table, key string
		if err := rows.Scan(&table, &key); err != nil {
			_ = rows.Close()
			return nil, nil, fmt.Errorf("scan connector %s table: %w", id, err)
		}
		tables, keys = append(tables, table), append(keys, key)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("lock connector %s tables: %w", id, err)
	}
	for _, key := range keys {
		if err := recordReplacedSnapshot(ctx, s.db, workspaceID, id, key); err != nil {
			return nil, nil, err
		}
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM connector_tables WHERE connector_id=? AND workspace_id=?`, id, workspaceID); err != nil {
		return nil, nil, fmt.Errorf("delete connector %s tables: %w", id, err)
	}
	return tables, sets, nil
}

// QueueDueConnectorSyncs queues a schedule sync for each connector whose
// next_sync_at has come, at most limit, and returns how many it queued. The
// rows are locked SKIP LOCKED, so two schedulers ticking at once share them;
// a connector with a live sync keeps it and is unscheduled until it ends. A
// connector whose account needs signing in again is never due: signing it in
// again schedules it.
//
// An event source's sync is queued with origin events, another pushed
// connector's with origin pushed. A pushed connector with a live sync is due
// again eventsAfter from now instead: what made it due may have come after
// that sync read what waits (connector.Pushed), and nothing else would
// schedule it, since an arrival schedules a sync only when none is.
//
// A connector of a workspace that may start no work (Workspaces.Stopped)
// stays due, so it syncs as soon as the workspace may again.
//
// Each workspace whose schedule queued syncs gets one audit event of the
// scheduler's in the same transaction, counting them and naming up to
// audit.MaxIDs of their connectors; the syncs arrivals queue (origins events
// and pushed) are not recorded.
func (s *mysqlDB) QueueDueConnectorSyncs(ctx context.Context, limit int, eventsAfter time.Duration) (_ int, err error) {
	if s.root == nil {
		return 0, fmt.Errorf("queue connector syncs requires a root database connection")
	}
	tx, err := s.root.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin queue connector syncs: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	rows, err := tx.QueryContext(ctx, `SELECT id, workspace_id, kind, pushed FROM connectors
WHERE next_sync_at <= NOW(6) AND deleted_at IS NULL AND account_broken IS NULL
  AND NOT `+s.workspaces.Stopped("connectors.workspace_id")+`
ORDER BY next_sync_at, id LIMIT ? FOR UPDATE SKIP LOCKED`, limit)
	if err != nil {
		return 0, fmt.Errorf("select due connectors: %w", err)
	}
	type due struct {
		id, workspaceID, kind string
		pushed                bool
	}
	var connectors []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.workspaceID, &d.kind, &d.pushed); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan due connector: %w", err)
		}
		connectors = append(connectors, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("select due connectors: %w", err)
	}
	queued := 0
	// scheduled are the connectors whose schedule queued a sync, by
	// workspace, in the order they were due.
	scheduled := map[string][]string{}
	var workspaces []string
	for _, c := range connectors {
		origin := model.ConnectorSyncSchedule
		switch {
		case model.TakesPieces(c.kind):
			origin = model.ConnectorSyncEvents
		case c.pushed:
			origin = model.ConnectorSyncPushed
		}
		res, err := tx.ExecContext(ctx, `
INSERT IGNORE INTO connector_syncs (id, connector_id, workspace_id, status, active_key, origin, mode)
VALUES (?, ?, ?, 'queued', 1, ?, 'changes')`, id.New(), c.id, c.workspaceID, string(origin))
		if err != nil {
			return 0, fmt.Errorf("queue sync of connector %s: %w", c.id, err)
		}
		n, _ := res.RowsAffected()
		if n == 1 {
			queued++
			if origin == model.ConnectorSyncSchedule {
				if _, ok := scheduled[c.workspaceID]; !ok {
					workspaces = append(workspaces, c.workspaceID)
				}
				scheduled[c.workspaceID] = append(scheduled[c.workspaceID], c.id)
			}
		}
		next, args := "NULL", []any{c.id}
		if n == 0 && c.pushed {
			next, args = "NOW(6) + INTERVAL ? MICROSECOND", []any{eventsAfter.Microseconds(), c.id}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE connectors SET next_sync_at=`+next+` WHERE id=?`, args...); err != nil {
			return 0, fmt.Errorf("unschedule connector %s: %w", c.id, err)
		}
	}
	for _, ws := range workspaces {
		ids := scheduled[ws]
		if err := appendSystemAudit(ctx, tx, audit.Event{WorkspaceID: ws, Action: audit.ActionConnectorSyncsScheduled,
			Actor:    audit.System{Worker: audit.WorkerScheduler},
			Resource: audit.Resource{Type: audit.ResourceTypeWorkspace, ID: ws},
			Details:  audit.Details{Count: len(ids), IDs: ids[:min(len(ids), audit.MaxIDs)]},
		}); err != nil {
			return 0, fmt.Errorf("record scheduled syncs of workspace %s: %w", ws, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit queue connector syncs: %w", err)
	}
	return queued, nil
}

// UpdateConnectorCursor stores where the connector's next change read starts,
// only while workerID still holds syncID's lease. A sync that read with an
// account generation (0 for a key) the connector has since moved past, by
// being signed in again, stores nothing: its cursor is the old account's,
// and signing in again left the cursor the new one needs (none, read in
// full, when the identity changed).
func (s *mysqlDB) UpdateConnectorCursor(ctx context.Context, connectorID string, generation int, cursor json.RawMessage, syncID, workerID string) error {
	return s.withConnectorSyncLease(ctx, syncID, workerID, func(tx *sql.Tx) error {
		return updateConnectorCursor(ctx, tx, connectorID, generation, cursor)
	})
}

// KeepConnectorReadPart stores cursor as UpdateConnectorCursor does, one that
// names the object at s3Key, what a failed read of a table left for the
// sync's next attempt (connector.FullReadPart), and records the object for
// the sweep to delete once the grace has passed, whatever becomes of the sync.
func (s *mysqlDB) KeepConnectorReadPart(ctx context.Context, workspaceID, connectorID string, generation int, cursor json.RawMessage,
	s3Key, syncID, workerID string) error {
	return s.withConnectorSyncLease(ctx, syncID, workerID, func(tx *sql.Tx) error {
		if err := updateConnectorCursor(ctx, tx, connectorID, generation, cursor); err != nil {
			return err
		}
		return recordReplacedSnapshot(ctx, tx, workspaceID, connectorID, s3Key)
	})
}

func updateConnectorCursor(ctx context.Context, tx *sql.Tx, connectorID string, generation int, cursor json.RawMessage) error {
	var value any
	if cursor != nil {
		value = string(cursor)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE connectors SET change_cursor=CAST(? AS JSON) WHERE id=? AND account_generation=?`,
		value, connectorID, generation); err != nil {
		return fmt.Errorf("update connector %s cursor: %w", connectorID, err)
	}
	return nil
}

// connectorSyncComing is whether a live sync will read connector, a column of
// its id, before long: one running under its lease, or one queued while the
// workspace in its column workspace may start work. One held in a workspace
// that may start none (Workspaces.Stopped) may never run.
func connectorSyncComing(workspaces Workspaces, connector, workspace string) string {
	return `EXISTS (SELECT 1 FROM connector_syncs s WHERE s.connector_id = ` + connector + ` AND s.active_key = 1
    AND (s.status = 'running' AND s.lease_until >= NOW(6) OR NOT ` + workspaces.Stopped(workspace) + `))`
}

// ListStrandedConnectorCursors lists connectors of kinds whose change cursor
// holds something on the source, such as a replication slot, that no sync
// will read before long: deleted in the last 30 days, in a deleted workspace
// or one that may start no work (Workspaces.Stopped), or with a paused
// schedule. A connector with a sync coming (connectorSyncComing) is left to
// that sync. One given back reads in full at its next sync.
func (s *mysqlDB) ListStrandedConnectorCursors(ctx context.Context, kinds []string, limit int) ([]*model.Connector, error) {
	if len(kinds) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(kinds)+1)
	for _, k := range kinds {
		args = append(args, k)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+connectorColumns+`
FROM connectors c
WHERE c.change_cursor IS NOT NULL AND c.kind IN (`+idPlaceholders(len(kinds))+`)
  AND (c.deleted_at > NOW(6) - INTERVAL 30 DAY
       OR c.deleted_at IS NULL AND (c.schedule_paused IS NOT NULL OR `+s.workspaces.Stopped("c.workspace_id")+` OR c.workspace_id IN (
         SELECT w.id FROM `+s.workspaces.Table()+` w WHERE w.deleted_at IS NOT NULL OR w.status IN ('deleting', 'deleted'))))
  AND NOT `+connectorSyncComing(s.workspaces, "c.id", "c.workspace_id")+`
ORDER BY c.id LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("list stranded connector cursors: %w", err)
	}
	defer rows.Close()
	var out []*model.Connector
	for rows.Next() {
		c, err := scanConnector(rows)
		if err != nil {
			return nil, fmt.Errorf("scan stranded connector: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListCancelledFirstReads lists connectors of kinds with no change cursor
// that had a sync cancelled in the last within after one of its attempts
// began (attempts > 0), or that have one held since no longer than within,
// as their workspace may start no work (Workspaces.Stopped), and have no
// sync coming (connectorSyncComing). Such a sync was a first read
// that may have taken something on the source, such as a replication slot,
// and stored no cursor to say so, so ListStrandedConnectorCursors never
// finds it: one cancelled while it waited for a retry has no worker left to
// give it back. A connector with a sync coming is left to that sync, whose
// own first read takes the slot up again. Driven by the cancelled and the
// live syncs (connector_syncs_claim_idx's status), which are few.
func (s *mysqlDB) ListCancelledFirstReads(ctx context.Context, kinds []string, within time.Duration, limit int) ([]*model.Connector, error) {
	if len(kinds) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(kinds)+2)
	for _, k := range kinds {
		args = append(args, k)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+connectorColumns+`
FROM connectors c
WHERE c.change_cursor IS NULL AND c.kind IN (`+idPlaceholders(len(kinds))+`)
  AND (c.id IN (SELECT s.connector_id FROM connector_syncs s
      WHERE s.status = 'cancelled' AND s.attempts > 0 AND s.finished_at > NOW(6) - INTERVAL ? MICROSECOND)
    OR `+s.workspaces.Stopped("c.workspace_id")+` AND c.id IN (SELECT s.connector_id FROM connector_syncs s
      WHERE s.status IN ('queued', 'running') AND s.attempts > 0
        AND COALESCE(s.lease_until, s.next_attempt_at) > NOW(6) - INTERVAL ? MICROSECOND))
  AND NOT `+connectorSyncComing(s.workspaces, "c.id", "c.workspace_id")+`
ORDER BY c.id LIMIT ?`, append(args, within.Microseconds(), within.Microseconds(), limit)...)
	if err != nil {
		return nil, fmt.Errorf("list cancelled first reads: %w", err)
	}
	defer rows.Close()
	var out []*model.Connector
	for rows.Next() {
		c, err := scanConnector(rows)
		if err != nil {
			return nil, fmt.Errorf("scan cancelled first read: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ClearConnectorCursor forgets cursor once what it held on the source is
// released. A cursor a sync has since replaced, or one a sync coming
// (connectorSyncComing) reads, stays.
func (s *mysqlDB) ClearConnectorCursor(ctx context.Context, connectorID string, cursor json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `UPDATE connectors SET change_cursor=NULL
WHERE id=? AND change_cursor = CAST(? AS JSON)
  AND NOT `+connectorSyncComing(s.workspaces, "connectors.id", "connectors.workspace_id"),
		connectorID, string(cursor))
	if err != nil {
		return fmt.Errorf("clear connector %s cursor: %w", connectorID, err)
	}
	return nil
}

func scanConnector(scanner rowScanner) (*model.Connector, error) {
	var c model.Connector
	var config string
	var createdBy, paused, cursor, excluded sql.NullString
	var every sql.NullInt64
	var next sql.NullTime
	var accountID, accountUser, accountLabel, accountIdentity, broken sql.NullString
	var generation int
	var brokenAt, checkedAt, connectedAt sql.NullTime
	if err := scanner.Scan(
		&c.ID, &c.WorkspaceID, &c.Kind, &c.Name, &config, &c.SecretCiphertext, &c.SecretKeyID,
		&c.SecretHint, &createdBy, &c.CreatedAt, &c.UpdatedAt, &every, &next, &paused, &cursor,
		&accountID, &accountUser, &accountLabel, &generation, &broken, &brokenAt, &checkedAt, &connectedAt, &accountIdentity,
		&c.Pushed, &excluded,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	c.Config = []byte(config)
	if excluded.Valid {
		if err := json.Unmarshal([]byte(excluded.String), &c.ExcludedTables); err != nil {
			return nil, fmt.Errorf("read connector %s excluded tables: %w", c.ID, err)
		}
	}
	if createdBy.Valid {
		c.CreatedByUserID = &createdBy.String
	}
	if every.Valid {
		seconds := int(every.Int64)
		c.SyncEverySeconds = &seconds
	}
	if next.Valid {
		c.NextSyncAt = &next.Time
	}
	if paused.Valid {
		c.SchedulePaused = &paused.String
	}
	if cursor.Valid {
		c.ChangeCursor = json.RawMessage(cursor.String)
	}
	if accountID.Valid {
		c.Account = &model.ConnectorAccount{ID: accountID.String, UserID: accountUser.String, Label: accountLabel.String,
			Identity:   accountIdentity.String,
			Generation: generation, Broken: stringPtr(broken), BrokenAt: timePtr(brokenAt), CheckedAt: timePtr(checkedAt),
			ConnectedAt: timePtr(connectedAt)}
	}
	return &c, nil
}

// excludedTablesJSON is tables as stored: a JSON array, NULL for none.
func excludedTablesJSON(tables []string) any {
	if len(tables) == 0 {
		return nil
	}
	b, _ := json.Marshal(tables) // strings always encode
	return string(b)
}
