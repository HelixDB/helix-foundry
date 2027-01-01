package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"slices"
	"time"
)

const foundryOntologyColumns = `id, workspace_id, name, project_id, tenant_id, current_version_id, current_load_id, extract_owed,
       client_token, created_by_user_id, created_at, deleted_at, auto_refresh, refresh_due_at`

// CreateFoundryOntology writes a live ontology. It has no document sets of
// its own: sets are the workspace's, and its versions read those they pick.
// ErrConflict means the workspace already used the client token, or another
// ontology holds the tenant (a live one, or a deleted one whose loads are
// still being deleted); GetFoundryOntologyByClientToken and
// GetFoundryOntologyByTenant tell which.
func (s *mysqlDB) CreateFoundryOntology(ctx context.Context, o *model.FoundryOntology) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO foundry_ontologies (id, workspace_id, name, project_id, tenant_id, client_token, created_by_user_id, live_key)
VALUES (?, ?, ?, ?, ?, ?, ?, 1)`, o.ID, o.WorkspaceID, o.Name, o.ProjectID, o.TenantID, o.ClientToken, o.CreatedByUserID)
	if isDuplicateKey(err) {
		return ErrConflict
	}
	return err
}

// GetFoundryOntology returns a workspace's ontology, deleted or not.
func (s *mysqlDB) GetFoundryOntology(ctx context.Context, workspaceID, id string) (*model.FoundryOntology, error) {
	return scanFoundryOntology(s.db.QueryRowContext(ctx, "SELECT "+foundryOntologyColumns+`
FROM foundry_ontologies WHERE id=? AND workspace_id=?`, id, workspaceID))
}

func (s *mysqlDB) GetFoundryOntologyByClientToken(ctx context.Context, workspaceID, clientToken string) (*model.FoundryOntology, error) {
	return scanFoundryOntology(s.db.QueryRowContext(ctx, "SELECT "+foundryOntologyColumns+`
FROM foundry_ontologies WHERE workspace_id=? AND client_token=?`, workspaceID, clientToken))
}

// GetFoundryOntologyByTenant returns the ontology holding a tenant: its live
// ontology, or a deleted one whose loads are still being deleted from it.
func (s *mysqlDB) GetFoundryOntologyByTenant(ctx context.Context, tenantID string) (*model.FoundryOntology, error) {
	return scanFoundryOntology(s.db.QueryRowContext(ctx, "SELECT "+foundryOntologyColumns+`
FROM foundry_ontologies WHERE tenant_id=? AND live_key=1`, tenantID))
}

// ListFoundryOntologies returns a workspace's live ontologies, newest first, a
// page at a time.
func (s *mysqlDB) ListFoundryOntologies(ctx context.Context, workspaceID, pageToken string, limit int) ([]*model.FoundryOntology, string, error) {
	conds := []string{"workspace_id=?", "deleted_at IS NULL"}
	args := []any{workspaceID}
	if pageToken != "" {
		cursor, err := decodeTimeIDCursor(pageToken)
		if err != nil {
			return nil, "", err
		}
		conds = append(conds, "(created_at < ? OR (created_at = ? AND id < ?))")
		args = append(args, cursor.CreatedAt, cursor.CreatedAt, cursor.ID)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryOntologyColumns+" FROM foundry_ontologies"+whereClause(conds)+
		fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT %d", limit+1), args...)
	if err != nil {
		return nil, "", err
	}
	out, err := scanAll(rows, scanFoundryOntology)
	if err != nil {
		return nil, "", err
	}
	if len(out) <= limit {
		return out, "", nil
	}
	next, err := encodeTimeIDCursor(out[limit-1].CreatedAt, out[limit-1].ID)
	return out[:limit], next, err
}

// DeleteFoundryOntology soft-deletes a live ontology and deletes its loads
// from its database, in one transaction under its lock:
//   - its live job is cancelled: a worker running it loses its lease and stops;
//   - it has no current load any more, and owes no extract;
//   - every load not yet deleted is marked deleting, and a delete job
//     (deleteJobID) is queued for the oldest. Each delete's end queues the
//     next;
//   - the document sets and documents that still name it as their owner
//     (from before they belonged to the workspace) stay the workspace's,
//     and name it no more.
//
// The ontology holds its database (another can't be bound to it) until the
// last of its loads is deleted, or at once when it has none; a load whose
// delete fails for good holds it until ResumeFoundryOntologyDrain deletes
// it. The rest of the database is left as it is. ErrNotFound means no live
// ontology has this id.
func (s *mysqlDB) DeleteFoundryOntology(ctx context.Context, workspaceID, id, deleteJobID string) error {
	// Its workflows' runs may hold a long history: their accesses go first,
	// a batch at a time, and the transaction deletes what is left.
	if err := s.purgeFoundryWorkflowAccesses(ctx, "ontology_id", id, "workspace_id", workspaceID); err != nil {
		return err
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		o, err := tx.lockFoundryOntology(ctx, workspaceID, id)
		if err != nil {
			return err
		}
		if o.DeletedAt != nil {
			return ErrNotFound
		}
		if err := tx.cancelLiveFoundryGraphJob(ctx, id, "the ontology was deleted"); err != nil {
			return err
		}
		if err := tx.cancelFoundryLoadEnrichments(ctx, id, true); err != nil {
			return err
		}
		// Its generation can't store a draft any more. Ending it means no
		// worker claims it, and pays for its turn, again; one running it
		// loses its lease at its next renewal, charged what it had spent.
		// One waiting for answers drops its session state, as does a
		// stopped-early draft that kept one.
		live, err := tx.lockByID(ctx, "foundry_ontology_generations", `ontology_id=? AND active_key=1`, id)
		if err != nil {
			return err
		}
		for _, generationID := range live {
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_ontology_generations
SET status='failed', error='the ontology was deleted', active_key=NULL, turn_state=NULL, progress=JSON_REMOVE(progress, '$.resume'),
    lease_owner=NULL, lease_until=NULL, finished_at=NOW(6)
WHERE id=?`, generationID); err != nil {
				return err
			}
			if err := tx.chargeOntologyGeneration(ctx, generationID); err != nil {
				return err
			}
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_ontology_generations SET turn_state=NULL, progress=JSON_REMOVE(progress, '$.resume')
WHERE ontology_id=? AND turn_state IS NOT NULL`, id); err != nil {
			return err
		}
		// Its self-healing findings quote its documents: they go with it,
		// and its runs. A run in flight loses its lease at its next renewal.
		// So do its automation suggestions: a write in flight finds its row
		// gone and records only what it spent. Their ledger stays, so the
		// month's spend and the hour's queues still count them. Its subgraph
		// plans and reviews go too: its live step was ended above, and the
		// generations keep what they spent. So do the subgraph grants that
		// name it: none can give anything any more.
		for _, table := range []string{"foundry_heal_findings", "foundry_heal_runs", "foundry_automation_suggestions", "foundry_ontology_plans",
			"foundry_ontology_subgraph_reviews", "foundry_access_subgraph_grants"} {
			if _, err := tx.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE ontology_id=?`, id); err != nil {
				return fmt.Errorf("delete the ontology's %s: %w", table, err)
			}
		}
		// Its workflows' runs hold what was read of its loads: they go with
		// it.
		if err := tx.deleteFoundryWorkflowRows(ctx, "ontology_id", id); err != nil {
			return err
		}
		// So do the public snapshots of dashboards that read it.
		if err := tx.deleteFoundryOntologyShares(ctx, workspaceID, id); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_loads SET status='deleting', finished_at=COALESCE(finished_at, NOW(6))
WHERE ontology_id=? AND status NOT IN ('deleting', 'deleted')`, id); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_ontologies SET deleted_at=NOW(6), current_load_id=NULL, extract_owed=FALSE
WHERE id=?`, id); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_document_sets SET ontology_id=NULL WHERE ontology_id=?`, id); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_documents SET ontology_id=NULL WHERE ontology_id=?`, id); err != nil {
			return err
		}
		deleted := time.Now().UTC()
		o.DeletedAt, o.CurrentLoadID, o.ExtractOwed = &deleted, nil, false
		return tx.queueNextFoundryDelete(ctx, o, deleteJobID)
	})
}

// ResumeFoundryOntologyDrain retries, under its lock, the deletes that
// failed for good of a deleted ontology still holding its database: its
// delete_failed loads become deleting and, with no job live, a delete job
// (deleteJobID) is queued for the oldest, each delete's end queueing the
// next as before. A drain still running is left as it is, and one with
// nothing left lets go of the database. Nothing calls it by itself, so a
// load that can't be deleted never loops: binding the database to a new
// ontology does, which is how the user retries. ErrNotFound means the
// workspace has no deleted ontology with this id.
func (s *mysqlDB) ResumeFoundryOntologyDrain(ctx context.Context, workspaceID, id, deleteJobID string) error {
	return s.withTx(ctx, func(tx *mysqlDB) error {
		o, err := tx.lockFoundryOntology(ctx, workspaceID, id)
		if err != nil {
			return err
		}
		if o.DeletedAt == nil {
			return ErrNotFound
		}
		live, err := tx.liveFoundryGraphJob(ctx, id)
		if err != nil || live != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_loads SET status='deleting' WHERE ontology_id=? AND status='delete_failed'`,
			id); err != nil {
			return err
		}
		return tx.queueNextFoundryDelete(ctx, o, deleteJobID)
	})
}

// lockFoundryOntology locks an ontology's row, deleted or not, until the
// transaction ends, and returns it. Every write that queues a job or changes
// a load takes it first (completing an upload, creating, setting current and
// deleting a load, finishing a job, deleting the ontology), so they see each
// other's writes whole and one live job per ontology holds. ErrNotFound means
// the workspace has no such ontology.
func (s *mysqlDB) lockFoundryOntology(ctx context.Context, workspaceID, id string) (*model.FoundryOntology, error) {
	return scanFoundryOntology(s.db.QueryRowContext(ctx, "SELECT "+foundryOntologyColumns+`
FROM foundry_ontologies WHERE id=? AND workspace_id=? FOR UPDATE`, id, workspaceID))
}

// lockLiveFoundryOntology is lockFoundryOntology for a live ontology:
// ErrNotFound also means it is deleted.
func (s *mysqlDB) lockLiveFoundryOntology(ctx context.Context, workspaceID, id string) (*model.FoundryOntology, error) {
	o, err := s.lockFoundryOntology(ctx, workspaceID, id)
	if err != nil {
		return nil, err
	}
	if o.DeletedAt != nil {
		return nil, ErrNotFound
	}
	return o, nil
}

func scanFoundryOntology(scanner rowScanner) (*model.FoundryOntology, error) {
	var o model.FoundryOntology
	var current, currentLoad, createdBy sql.NullString
	var deletedAt, refreshDue sql.NullTime
	if err := scanner.Scan(&o.ID, &o.WorkspaceID, &o.Name, &o.ProjectID, &o.TenantID, &current, &currentLoad, &o.ExtractOwed,
		&o.ClientToken, &createdBy, &o.CreatedAt, &deletedAt, &o.AutoRefresh, &refreshDue); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	for _, f := range []struct {
		src sql.NullString
		dst **string
	}{{current, &o.CurrentVersionID}, {currentLoad, &o.CurrentLoadID}, {createdBy, &o.CreatedByUserID}} {
		if f.src.Valid {
			*f.dst = &f.src.String
		}
	}
	if deletedAt.Valid {
		t := deletedAt.Time
		o.DeletedAt = &t
	}
	if refreshDue.Valid {
		t := refreshDue.Time
		o.RefreshDueAt = &t
	}
	return &o, nil
}

// SetFoundryOntologyAutoRefresh turns refresh on or off; off forgets an owed refresh.
func (s *mysqlDB) SetFoundryOntologyAutoRefresh(ctx context.Context, workspaceID, id string, on bool) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_ontologies
SET auto_refresh=?, refresh_due_at=IF(?, refresh_due_at, NULL)
WHERE id=? AND workspace_id=? AND deleted_at IS NULL`, on, on, id, workspaceID)
}

// OweFoundryRefreshes marks every live ontology of the workspace with refresh
// on whose current load reads one of the connector's tables: its refresh is
// due at the later of now and its last refresh's start plus refreshEvery, or
// earlier if one was already due. syncID is the sync that changed them (""
// for none, as a deleted connector's): the automation run that started it,
// if one did, is the refresh's cause while every sync that owes it shares
// it, and the refresh load queued for it carries it (QueueFoundryRefresh).
// An ontology whose version maps a table no longer synced
// (missingFoundryMappedTables) owes one only when tables are those that just
// went (a table left out, a connector deleted): that refresh fails for good,
// naming them, and the current load serves on. A sync of its other tables
// owes none, so it doesn't fail again every refresh interval; once the
// table syncs again its sync owes one, and a load a person starts on a
// revised version reads afresh.
func (s *mysqlDB) OweFoundryRefreshes(ctx context.Context, workspaceID, connectorID, syncID string, tables []string, refreshEvery time.Duration) error {
	rows, err := s.db.QueryContext(ctx, `SELECT o.id, g.input
FROM foundry_ontologies o
JOIN foundry_loads l ON l.id = o.current_load_id
JOIN foundry_ontology_versions v ON v.id = l.version_id
JOIN foundry_ontology_generations g ON g.id = v.generation_id
WHERE o.workspace_id=? AND o.deleted_at IS NULL AND o.auto_refresh`, workspaceID)
	if err != nil {
		return fmt.Errorf("list ontologies to refresh: %w", err)
	}
	var marks []string
	for rows.Next() {
		var id, input string
		if err := rows.Scan(&id, &input); err != nil {
			rows.Close()
			return fmt.Errorf("scan ontology to refresh: %w", err)
		}
		var in model.OntologyGenerationInput
		if err := json.Unmarshal([]byte(input), &in); err != nil {
			rows.Close()
			return fmt.Errorf("decode generation input of ontology %s: %w", id, err)
		}
		if !slices.ContainsFunc(in.Tables, func(t model.OntologyGenerationTable) bool {
			return t.ConnectorID == connectorID && slices.Contains(tables, t.Table)
		}) {
			continue
		}
		marks = append(marks, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list ontologies to refresh: %w", err)
	}
	var cause foundryRefreshCause
	if syncID != "" && len(marks) > 0 {
		if err := s.db.QueryRowContext(ctx, `SELECT started_by_automation_run_id, automation_chain_depth FROM connector_syncs WHERE id=? AND workspace_id=?`,
			syncID, workspaceID).Scan(&cause.runID, &cause.depth); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read what started sync %s: %w", syncID, err)
		}
	}
	for _, id := range marks {
		missing, err := s.missingFoundryMappedTables(ctx, id)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(missing, func(t model.OntologyGenerationTable) bool {
			return t.ConnectorID != connectorID || !slices.Contains(tables, t.Table)
		}) {
			continue
		}
		last, err := s.lastFoundryRefresh(ctx, id)
		if err != nil {
			return err
		}
		if err := s.oweFoundryRefresh(ctx, id, last, refreshEvery, cause); err != nil {
			return err
		}
	}
	return nil
}

// missingFoundryMappedTables are the tables the version of the ontology's
// current load maps (model.MappedSources over its generation's tables) that
// no live connector holds synced: a load or refresh of that version fails
// for good naming them (engine.SnapshotCache.Pinned), until the
// version is revised or they sync again. None without a current load, for
// a version with no generation or mappings (Definition v1), and for mappings
// that don't read, whose load fails for that instead.
func (s *mysqlDB) missingFoundryMappedTables(ctx context.Context, ontologyID string) ([]model.OntologyGenerationTable, error) {
	var format string
	var raw, input sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT v.format, JSON_EXTRACT(v.definition, '$.mappings_toml'), g.input
FROM foundry_ontologies o
JOIN foundry_loads l ON l.id = o.current_load_id
JOIN foundry_ontology_versions v ON v.id = l.version_id
LEFT JOIN foundry_ontology_generations g ON g.id = v.generation_id
WHERE o.id=?`, ontologyID).Scan(&format, &raw, &input)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the mappings of ontology %s: %w", ontologyID, err)
	}
	if model.OntologyFormat(format) != model.OntologyFormatAgentBundle || !raw.Valid || !input.Valid {
		return nil, nil
	}
	var mappings string
	var in model.OntologyGenerationInput
	if json.Unmarshal([]byte(raw.String), &mappings) != nil || json.Unmarshal([]byte(input.String), &in) != nil {
		return nil, nil
	}
	mapped, err := model.MappedSources(mappings)
	if err != nil {
		return nil, nil
	}
	var missing []model.OntologyGenerationTable
	for _, t := range in.Tables {
		if !slices.Contains(mapped, model.TableSourceID(t.ConnectorID, t.Table)) {
			continue
		}
		// By the exact name, as the source id has it: MySQL alone would take
		// Tickets for tickets.
		var synced bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM connector_tables t
JOIN connectors c ON c.id = t.connector_id AND c.deleted_at IS NULL
WHERE t.connector_id=? AND t.table_name=? AND CAST(t.table_name AS BINARY)=CAST(? AS BINARY))`, t.ConnectorID, t.Table, t.Table).Scan(&synced); err != nil {
			return nil, fmt.Errorf("read whether table %s of connector %s is synced: %w", t.Table, t.ConnectorID, err)
		}
		if !synced {
			missing = append(missing, t)
		}
	}
	return missing, nil
}

// foundryRefreshCause is the automation run that started the sync owing a
// refresh, and its chain depth; invalid for a sync a person or Foundry
// started.
type foundryRefreshCause struct {
	runID sql.NullString
	depth sql.NullInt64
}

// lastFoundryRefresh is when the ontology last started a refresh, a refresh
// load or an apply job; invalid when it has had neither.
func (s *mysqlDB) lastFoundryRefresh(ctx context.Context, ontologyID string) (sql.NullTime, error) {
	var last sql.NullTime
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(started) FROM (
  SELECT MAX(created_at) AS started FROM foundry_loads WHERE ontology_id=? AND origin='refresh'
  UNION ALL
  SELECT MAX(created_at) FROM foundry_load_jobs WHERE ontology_id=? AND kind='apply') refreshes`, ontologyID, ontologyID).Scan(&last); err != nil {
		return last, fmt.Errorf("read last refresh of ontology %s: %w", ontologyID, err)
	}
	return last, nil
}

// oweFoundryRefresh makes a live ontology with refresh on owe a refresh, due
// at the later of now and its last refresh's start (last, if it had one)
// plus refreshEvery, or earlier if one was already due. A refresh owed anew
// takes cause; one owed already keeps its cause only if cause is the same
// run, and has none once syncs of different causes owe it.
func (s *mysqlDB) oweFoundryRefresh(ctx context.Context, ontologyID string, last sql.NullTime, refreshEvery time.Duration, cause foundryRefreshCause) error {
	due := time.Now().UTC()
	if last.Valid && last.Time.Add(refreshEvery).After(due) {
		due = last.Time.Add(refreshEvery).UTC()
	}
	// MySQL assigns left to right, each reading the ones before: the cause
	// reads refresh_due_at as it was, so it goes first.
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_ontologies
SET refresh_cause_depth = IF(refresh_due_at IS NULL, ?, IF(refresh_cause_run_id <=> ?, refresh_cause_depth, NULL)),
    refresh_cause_run_id = IF(refresh_due_at IS NULL, ?, IF(refresh_cause_run_id <=> ?, refresh_cause_run_id, NULL)),
    refresh_due_at = IF(refresh_due_at IS NULL OR refresh_due_at > ?, ?, refresh_due_at)
WHERE id=? AND auto_refresh AND deleted_at IS NULL`, cause.depth, cause.runID, cause.runID, cause.runID, due, due, ontologyID); err != nil {
		return fmt.Errorf("owe refresh of ontology %s: %w", ontologyID, err)
	}
	return nil
}

// ListDueFoundryRefreshes returns up to limit live ontologies whose refresh is
// due, longest owed first, after the one due at afterDue with afterID (a zero
// afterDue starts at the first). Those that can't be queued yet stay due, so
// a tick pages past them, as do those of a workspace that may start no work
// (Workspaces.Stopped), left out until it may.
func (s *mysqlDB) ListDueFoundryRefreshes(ctx context.Context, afterDue time.Time, afterID string, limit int) ([]*model.FoundryOntology, error) {
	after, args := "", []any{}
	if !afterDue.IsZero() {
		after = " AND (refresh_due_at > ? OR refresh_due_at = ? AND id > ?)"
		args = append(args, afterDue.UTC(), afterDue.UTC(), afterID)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryOntologyColumns+` FROM foundry_ontologies
WHERE refresh_due_at <= NOW(6) AND deleted_at IS NULL AND NOT `+s.workspaces.Stopped("foundry_ontologies.workspace_id")+after+` ORDER BY refresh_due_at, id LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundryOntology)
}
