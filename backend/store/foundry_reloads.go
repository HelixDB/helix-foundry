package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A subgraph reload (model.FoundryGraphJobReload) brings subgraphs of an
// ontology's current load up to date in place: what the selection's mappings
// read at the newest snapshots, everything else at the snapshots the load
// holds, pinned as the job is queued, so nothing outside the selection moves.
// What it reads is worked out from the version's files by the caller
// (ontologyagent.PlanReload), as the store reads no definition; the store
// checks the load, the ontology's live work and the snapshots under the
// ontology's lock.

// ErrFoundryReloadStale is a reload plan made for a version that is no longer
// the one to reload into: the load moved since the caller read it. Plan again
// from the load as it is now.
var ErrFoundryReloadStale = errors.New("the load moved to another version; read it again")

// QueueFoundryReload queues job, a reload of load loadID as plan says, and
// returns it, under the ontology's lock. job carries its id, its client
// token and the person who asked (a reload is always a person's). A client
// token a job holds already returns that job when it is the same reload (its
// load, version and selection, and the version it remaps from), and is
// refused (model.FoundryReloadTokenReused) otherwise.
//
// Refusals come as a *model.FoundryReloadRefusal, in this order: the load is
// not the current load, or neither ready nor partial; then a live job of the
// ontology, which is ErrConflict (a staged load being written is one; a
// ready staged load is not); a suggested link being added to the load (a
// heal fill moving, or given up after its fold was sent, from the load's
// version); the plan's own refusal (plan.Refused); a load that records no
// table snapshots; the plan's sources (plan.SourcesRefused); then the pins.
// A table the selection reads is pinned at its newest snapshot, which it
// must have, on a live connector; one only mappings outside it read, at the
// load's snapshot, which it must hold, of a live connector; one no mapping
// reads keeps the load's snapshot when it has one of a live connector, and
// is left out otherwise. ErrNotFound means the ontology is not live or has
// no such load; ErrFoundryReloadStale, that plan is for another version than
// the load's (or, for a remap, than the ontology's current one, which is
// refused in words, model.FoundryReloadNotCurrentVersion).
func (s *mysqlDB) QueueFoundryReload(ctx context.Context, workspaceID, ontologyID, loadID string, plan *model.FoundryReloadPlan,
	job *model.FoundryGraphJob) (*model.FoundryGraphJob, error) {
	if job.ID == "" || job.RequestedByUserID == nil {
		return nil, fmt.Errorf("a reload needs its job's id and the person who asked")
	}
	if len(plan.Reload.Subgraphs()) == 0 {
		return nil, fmt.Errorf("a reload needs a selection")
	}
	var queued *model.FoundryGraphJob
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		o, err := tx.lockLiveFoundryOntology(ctx, workspaceID, ontologyID)
		if err != nil {
			return err
		}
		if job.ClientToken != nil {
			switch held, err := tx.GetFoundryGraphJobByClientToken(ctx, o.ID, *job.ClientToken); {
			case errors.Is(err, ErrNotFound):
			case err != nil:
				return err
			case held.Kind == model.FoundryGraphJobReload && held.LoadID == loadID && held.VersionID == plan.VersionID &&
				held.Reload.Equal(plan.Reload):
				queued = held
				return nil
			default:
				return model.FoundryReloadTokenReused
			}
		}
		load, err := tx.GetFoundryLoad(ctx, o.ID, loadID)
		switch {
		case err != nil:
			return err
		case load.Status == model.FoundryLoadDeleted:
			return ErrNotFound
		case o.CurrentLoadID == nil || *o.CurrentLoadID != load.ID:
			return model.FoundryReloadNotCurrent
		case !load.Status.Servable():
			return model.FoundryReloadNotServable(load.Status)
		}
		switch live, err := tx.liveFoundryGraphJob(ctx, o.ID); {
		case err != nil:
			return err
		case live != nil:
			return ErrConflict
		}
		var healing bool
		if err := tx.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_heal_fills
WHERE load_id=? AND (state='moving' OR state='needs_load' AND failures>0 AND from_version_id=?))`, load.ID, load.VersionID).
			Scan(&healing); err != nil {
			return err
		}
		if healing {
			return model.FoundryReloadHealing
		}
		if err := tx.checkFoundryReloadVersion(ctx, o, load, plan); err != nil {
			return err
		}
		if plan.Refused != nil {
			return plan.Refused
		}
		held, err := tx.ListFoundryLoadSources(ctx, []string{load.ID})
		if err != nil {
			return err
		}
		if len(held[load.ID]) == 0 {
			return model.FoundryReloadNoPositions
		}
		if plan.SourcesRefused != nil {
			return plan.SourcesRefused
		}
		pins, err := tx.pinFoundryReload(ctx, o.WorkspaceID, plan.Tables, held[load.ID])
		if err != nil {
			return err
		}
		reload := plan.Reload
		job.WorkspaceID, job.OntologyID, job.VersionID, job.LoadID = o.WorkspaceID, o.ID, plan.VersionID, load.ID
		job.Kind, job.Phase, job.Sources, job.Reload = model.FoundryGraphJobReload, model.FoundryGraphJobProvisioning, pins, &reload
		if err := tx.insertFoundryGraphJob(ctx, job); err != nil {
			return err
		}
		queued, err = tx.GetFoundryGraphJob(ctx, o.ID, job.ID)
		return err
	})
	return queued, err
}

// checkFoundryReloadVersion checks plan is for the version a reload of load
// writes: the load's own, or for a remap from it, the ontology's current
// version. The caller holds the ontology's lock.
func (s *mysqlDB) checkFoundryReloadVersion(ctx context.Context, o *model.FoundryOntology, load *model.FoundryLoad,
	plan *model.FoundryReloadPlan) error {
	from, remap := plan.Reload.RemapFrom()
	switch {
	case !remap && plan.VersionID != load.VersionID, remap && from != load.VersionID:
		return ErrFoundryReloadStale
	case !remap || o.CurrentVersionID != nil && *o.CurrentVersionID == plan.VersionID:
		return nil
	case o.CurrentVersionID == nil:
		return ErrFoundryReloadStale
	}
	var current int
	if err := s.db.QueryRowContext(ctx, `SELECT version FROM foundry_ontology_versions WHERE id=?`, *o.CurrentVersionID).
		Scan(&current); err != nil {
		return err
	}
	return model.FoundryReloadNotCurrentVersion(current)
}

// pinFoundryReload pins each of tables as a reload reads it, given held, the
// snapshots the load holds, in tables' order; a table that can't be pinned
// is refused in words. The caller holds the ontology's lock.
func (s *mysqlDB) pinFoundryReload(ctx context.Context, workspaceID string, tables []model.FoundryReloadTable,
	held []model.FoundryLoadSource) ([]model.FoundryLoadSource, error) {
	if len(tables) == 0 {
		return nil, nil
	}
	connectors := map[string]struct{}{}
	for _, t := range tables {
		connectors[t.ConnectorID] = struct{}{}
	}
	ids := make([]string, 0, len(connectors))
	for id := range connectors {
		ids = append(ids, id)
	}
	type connector struct {
		name string
		live bool
	}
	known := map[string]connector{}
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, deleted_at IS NULL FROM connectors WHERE workspace_id=? AND id IN (`+
		idPlaceholders(len(ids))+`)`, append([]any{workspaceID}, toAnySlice(ids)...)...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var c connector
		if err := rows.Scan(&id, &c.name, &c.live); err != nil {
			rows.Close()
			return nil, err
		}
		known[id] = c
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	newest, err := s.newestFoundryTableSnapshots(ctx, workspaceID, ids)
	if err != nil {
		return nil, err
	}
	pinned := map[model.FoundryTableRef]model.FoundryLoadSource{}
	for _, p := range held {
		pinned[model.FoundryTableRef{ConnectorID: p.ConnectorID, Table: p.Table}] = p
	}
	var pins []model.FoundryLoadSource
	for _, t := range tables {
		c := known[t.ConnectorID]
		words := model.ConnectorPartName(c.name, t.Table)
		switch t.Read {
		case model.FoundryReloadFresh:
			pin, synced := newest[t.FoundryTableRef]
			switch {
			case !c.live:
				return nil, model.FoundryReloadPinMissing(words, t.By)
			case !synced:
				return nil, model.FoundryReloadNeverSynced(words, t.By)
			}
			pins = append(pins, pin)
		case model.FoundryReloadHeld:
			pin, ok := pinned[t.FoundryTableRef]
			if !ok || !c.live {
				return nil, model.FoundryReloadPinMissing(words, t.By)
			}
			pins = append(pins, pin)
		case model.FoundryReloadCarried:
			if pin, ok := pinned[t.FoundryTableRef]; ok && c.live {
				pins = append(pins, pin)
			}
		default:
			return nil, fmt.Errorf("reload plan reads %s / %s as %d", t.ConnectorID, t.Table, t.Read)
		}
	}
	return pins, nil
}

// newestFoundryTableSnapshots is the newest synced snapshot of every table of
// the workspace's connectors ids, by connector and table.
func (s *mysqlDB) newestFoundryTableSnapshots(ctx context.Context, workspaceID string,
	ids []string) (map[model.FoundryTableRef]model.FoundryLoadSource, error) {
	out := map[model.FoundryTableRef]model.FoundryLoadSource{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT connector_id, table_name, s3_key, sync_id, synced_at, change_seq FROM connector_tables
WHERE workspace_id=? AND connector_id IN (`+idPlaceholders(len(ids))+`)`, append([]any{workspaceID}, toAnySlice(ids)...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p model.FoundryLoadSource
		if err := rows.Scan(&p.ConnectorID, &p.Table, &p.S3Key, &p.SyncID, &p.SyncedAt, &p.ChangeSeq); err != nil {
			return nil, err
		}
		p.SyncedAt = p.SyncedAt.UTC()
		out[model.FoundryTableRef{ConnectorID: p.ConnectorID, Table: p.Table}] = p
	}
	return out, rows.Err()
}

// ListFoundryLoadSubgraphs says where each subgraph of load, the current
// load of o, stands (model.SubgraphStatuses), from reads, what each subgraph
// of the load's version reads (ontologyagent.SubgraphReads). A version that
// declares none has no rows. It reads, each bounded: the load's newest ended
// load or apply job, its reload jobs since (newest first, until each
// subgraph's newest ended one is read), the ontology's live job, the load's
// snapshots and the newest ones of the tables they read, its waiting
// documents and owed re-reads by set, and the full loads failed reloads
// queued.
func (s *mysqlDB) ListFoundryLoadSubgraphs(ctx context.Context, o *model.FoundryOntology, load *model.FoundryLoad,
	reads model.FoundryReloadReads) ([]model.FoundryLoadSubgraph, error) {
	if len(reads.Subgraphs) == 0 {
		return nil, nil
	}
	if reads.VersionID != load.VersionID {
		return nil, fmt.Errorf("subgraph reads of version %s for load %s at %s", reads.VersionID, load.ID, load.VersionID)
	}
	facts := model.FoundryLoadSubgraphFacts{Load: load}
	whole, err := scanFoundryGraphJob(s.db.QueryRowContext(ctx, "SELECT "+foundryGraphJobColumns+` FROM foundry_load_jobs
WHERE load_id=? AND kind IN ('load', 'apply') AND status IN ('succeeded', 'budget_exhausted', 'failed')
ORDER BY created_at DESC, id DESC LIMIT 1`, load.ID))
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return nil, err
	default:
		facts.Whole = whole
	}
	if facts.Reloads, err = s.foundryReloadsSince(ctx, load.ID, facts.Whole, reads.Subgraphs); err != nil {
		return nil, err
	}
	if facts.Live, err = s.liveFoundryGraphJobUnlocked(ctx, o.ID); err != nil {
		return nil, err
	}
	held, err := s.ListFoundryLoadSources(ctx, []string{load.ID})
	if err != nil {
		return nil, err
	}
	facts.Positions = len(held[load.ID]) > 0
	facts.Pins = map[model.FoundryTableRef]model.FoundryLoadSource{}
	for _, p := range held[load.ID] {
		facts.Pins[model.FoundryTableRef{ConnectorID: p.ConnectorID, Table: p.Table}] = p
	}
	var connectors []string
	for _, sub := range reads.Subgraphs {
		for _, t := range sub.Tables {
			if !slices.Contains(connectors, t.ConnectorID) {
				connectors = append(connectors, t.ConnectorID)
			}
		}
	}
	if facts.Newest, err = s.newestFoundryTableSnapshots(ctx, o.WorkspaceID, connectors); err != nil {
		return nil, err
	}
	if facts.Waiting, err = s.foundryWaitingBySet(ctx, load.ID); err != nil {
		return nil, err
	}
	if facts.Refreshes, err = s.foundryReloadRefreshes(ctx, o.ID, facts.Reloads); err != nil {
		return nil, err
	}
	return model.SubgraphStatuses(reads, facts), nil
}

// liveFoundryGraphJobUnlocked is the ontology's queued or running job, nil
// when none is, read without a lock.
func (s *mysqlDB) liveFoundryGraphJobUnlocked(ctx context.Context, ontologyID string) (*model.FoundryGraphJob, error) {
	job, err := s.GetActiveFoundryGraphJob(ctx, ontologyID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return job, err
}

// foundryReloadsSince reads load loadID's reload jobs created after whole
// (all of them when nil), newest first, until every one of subgraphs has
// met its newest ended reload: the rows past that can't change a status.
func (s *mysqlDB) foundryReloadsSince(ctx context.Context, loadID string, whole *model.FoundryGraphJob,
	subgraphs []model.FoundrySubgraphReads) ([]*model.FoundryGraphJob, error) {
	q := "SELECT " + foundryGraphJobColumns + ` FROM foundry_load_jobs WHERE load_id=? AND kind='reload'`
	args := []any{loadID}
	if whole != nil {
		q += ` AND (created_at, id) > (?, ?)`
		args = append(args, whole.CreatedAt, whole.ID)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY created_at DESC, id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	open := map[string]bool{}
	for _, sub := range subgraphs {
		open[sub.Name] = true
	}
	var out []*model.FoundryGraphJob
	for len(open) > 0 && rows.Next() {
		job, err := scanFoundryGraphJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
		if job.Status.Live() || job.Status == model.FoundryGraphJobCancelled {
			continue
		}
		for name := range open {
			if job.Reload.Covers(name) {
				delete(open, name)
			}
		}
	}
	return out, rows.Err()
}

// foundryWaitingBySet counts, by the set each joined load loadID with, the
// documents the load waits for (waitingFoundryDocumentWhere) and those a
// remap owes a read again (model.FoundryResendExtracted).
func (s *mysqlDB) foundryWaitingBySet(ctx context.Context, loadID string) (map[string]int, error) {
	out := map[string]int{}
	for _, q := range []string{
		`SELECT m.set_id, COUNT(*)` + foundryLoadDocuments + waitingFoundryDocumentWhere + ` GROUP BY m.set_id`,
		`SELECT m.set_id, COUNT(*) FROM foundry_load_resends w
JOIN foundry_load_documents m ON m.load_id=w.load_id AND m.document_id=w.document_id
WHERE w.load_id=? AND w.status='owed' AND ` + foundryResendIn("w.reason", model.FoundryResendExtracted) + ` GROUP BY m.set_id`,
	} {
		rows, err := s.db.QueryContext(ctx, q, loadID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var set string
			var n int
			if err := rows.Scan(&set, &n); err != nil {
				rows.Close()
				return nil, err
			}
			out[set] += n
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// foundryReloadRefreshes finds the full loads the failed reloads among
// reloads queued (by model.FoundryReloadRefreshToken), by reload job id.
func (s *mysqlDB) foundryReloadRefreshes(ctx context.Context, ontologyID string, reloads []*model.FoundryGraphJob) (map[string]string, error) {
	out := map[string]string{}
	var tokens []string
	for _, r := range reloads {
		if r.Status == model.FoundryGraphJobFailed {
			tokens = append(tokens, model.FoundryReloadRefreshToken(r.ID))
		}
	}
	if len(tokens) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT load_id, client_token FROM foundry_load_jobs WHERE ontology_id=? AND client_token IN (`+
		idPlaceholders(len(tokens))+`)`, append([]any{ontologyID}, toAnySlice(tokens)...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var load, token string
		if err := rows.Scan(&load, &token); err != nil {
			return nil, err
		}
		if reload, ok := model.FoundryReloadOfRefresh(token); ok {
			out[reload] = load
		}
	}
	return out, rows.Err()
}
