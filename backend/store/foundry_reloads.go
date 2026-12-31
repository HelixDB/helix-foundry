package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A subgraph reload (model.FoundryGraphJobReload) brings subgraphs of an
// ontology's current load up to date in place: what the selection's mappings
// read at the newest snapshots, everything else at the snapshots the load
// holds, pinned as the job is queued, so nothing outside the selection moves.
// What it reads is worked out from the version's files by the caller
// (engine.PlanReload), as the store reads no definition; the store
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
	err := s.withTx(ctx, func(tx *mysqlDB) error {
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
	rows, err := s.db.QueryContext(ctx, `SELECT connector_id, table_name, s3_key, sync_id, synced_at, change_seq, coverage FROM connector_tables
WHERE workspace_id=? AND connector_id IN (`+idPlaceholders(len(ids))+`)`, append([]any{workspaceID}, toAnySlice(ids)...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p model.FoundryLoadSource
		var coverage sql.NullString
		if err := rows.Scan(&p.ConnectorID, &p.Table, &p.S3Key, &p.SyncID, &p.SyncedAt, &p.ChangeSeq, &coverage); err != nil {
			return nil, err
		}
		p.SyncedAt, p.Coverage = p.SyncedAt.UTC(), coverageOf(coverage, p.S3Key)
		out[model.FoundryTableRef{ConnectorID: p.ConnectorID, Table: p.Table}] = p
	}
	return out, rows.Err()
}

// ListFoundryLoadSubgraphs says where each subgraph of load, the current
// load of o, stands (model.SubgraphStatuses), from reads, what each subgraph
// of the load's version reads (engine.SubgraphReads). A version that
// declares none has no rows. It reads a bounded number of rows, whatever the
// load's history, and of each job only what a status says
// (foundrySubgraphJobColumns): the load's newest ended load and apply job,
// each subgraph's newest ended reload since (at most model.MaxSubgraphs),
// the ontology's live job, the load's snapshots and the newest ones of the
// tables they read, its waiting documents and owed re-reads by set, and the
// full loads failed reloads queued.
func (s *mysqlDB) ListFoundryLoadSubgraphs(ctx context.Context, o *model.FoundryOntology, load *model.FoundryLoad,
	reads model.FoundryReloadReads) ([]model.FoundryLoadSubgraph, error) {
	if len(reads.Subgraphs) == 0 {
		return nil, nil
	}
	if reads.VersionID != load.VersionID {
		return nil, fmt.Errorf("subgraph reads of version %s for load %s at %s", reads.VersionID, load.ID, load.VersionID)
	}
	facts := model.FoundryLoadSubgraphFacts{Load: load, Unsettled: map[string]uint64{}}
	// The newest of each kind, by foundry_load_jobs_load_kind_idx: a kind IN
	// with the status filter would walk every apply an hourly refresh made.
	for _, kind := range []model.FoundryGraphJobKind{model.FoundryGraphJobLoad, model.FoundryGraphJobApply} {
		job, unsettled, err := scanFoundrySubgraphJob(s.db.QueryRowContext(ctx, "SELECT "+foundrySubgraphJobColumns+` FROM foundry_load_jobs
WHERE load_id=? AND kind=? AND status IN `+foundryEndedJob+`
ORDER BY created_at DESC, id DESC LIMIT 1`, load.ID, string(kind)))
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return nil, err
		case facts.Whole == nil || newerFoundryJob(job, facts.Whole):
			facts.Whole = job
			facts.Unsettled[job.ID] = unsettled
		}
	}
	if err := s.foundryReloadsSince(ctx, load.ID, reads.Subgraphs, &facts); err != nil {
		return nil, err
	}
	var err error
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

// foundryEndedJob is the statuses of a job that ended and wrote: a
// cancelled one covers nothing.
const foundryEndedJob = `('succeeded', 'budget_exhausted', 'failed')`

// foundrySubgraphJobColumns are what a subgraph's status reads of a job, and
// how many rows its Ingest left unsettled: never its report or pins whole.
const foundrySubgraphJobColumns = `id, kind, status, subgraphs, remap_from_version_id, created_at, finished_at, error,
       JSON_EXTRACT(report, '$.ingest.settled.unsettled')`

// scanFoundrySubgraphJob reads a row of foundrySubgraphJobColumns: the job,
// and its unsettled rows (0 when its report says none, or not as a count).
func scanFoundrySubgraphJob(scanner rowScanner) (*model.FoundryGraphJob, uint64, error) {
	var job model.FoundryGraphJob
	var kind, status string
	var subgraphs, remapFrom, errText, unsettled sql.NullString
	var finishedAt sql.NullTime
	if err := scanner.Scan(&job.ID, &kind, &status, &subgraphs, &remapFrom, &job.CreatedAt, &finishedAt, &errText, &unsettled); err != nil {
		if err == sql.ErrNoRows {
			return nil, 0, ErrNotFound
		}
		return nil, 0, err
	}
	job.Kind, job.Status = model.FoundryGraphJobKind(kind), model.FoundryGraphJobStatus(status)
	if finishedAt.Valid {
		job.FinishedAt = &finishedAt.Time
	}
	if errText.Valid {
		job.Error = &errText.String
	}
	if subgraphs.Valid {
		var names []string
		if err := json.Unmarshal([]byte(subgraphs.String), &names); err != nil {
			return nil, 0, fmt.Errorf("decode reload job %s subgraphs: %w", job.ID, err)
		}
		var from *string
		if remapFrom.Valid {
			from = &remapFrom.String
		}
		reload, err := model.NewFoundryReload(names, from)
		if err != nil {
			return nil, 0, fmt.Errorf("reload job %s: %w", job.ID, err)
		}
		job.Reload = &reload
	}
	n, _ := strconv.ParseUint(unsettled.String, 10, 64) // not a count: none
	return &job, n, nil
}

// newerFoundryJob reports whether a was created after b, by the jobs' order.
func newerFoundryJob(a, b *model.FoundryGraphJob) bool {
	return a.CreatedAt.After(b.CreatedAt) || a.CreatedAt.Equal(b.CreatedAt) && a.ID > b.ID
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

// foundryReloadsSince puts in facts, for each of subgraphs, load loadID's
// newest ended reload selecting it created after facts.Whole (any, when
// nil), each job once, newest first: one row a subgraph, however many
// reloads of others came since.
func (s *mysqlDB) foundryReloadsSince(ctx context.Context, loadID string, subgraphs []model.FoundrySubgraphReads,
	facts *model.FoundryLoadSubgraphFacts) error {
	q := "SELECT " + foundrySubgraphJobColumns + ` FROM foundry_load_jobs
WHERE load_id=? AND kind='reload' AND status IN ` + foundryEndedJob + ` AND JSON_CONTAINS(subgraphs, JSON_QUOTE(?))`
	var after []any
	if facts.Whole != nil {
		q += ` AND (created_at, id) > (?, ?)`
		after = []any{facts.Whole.CreatedAt, facts.Whole.ID}
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT 1`
	facts.Reloads = nil
	for _, sub := range subgraphs {
		job, unsettled, err := scanFoundrySubgraphJob(s.db.QueryRowContext(ctx, q, append([]any{loadID, sub.Name}, after...)...))
		switch {
		case errors.Is(err, ErrNotFound):
			continue
		case err != nil:
			return err
		case slices.ContainsFunc(facts.Reloads, func(j *model.FoundryGraphJob) bool { return j.ID == job.ID }):
			continue
		}
		facts.Reloads = append(facts.Reloads, job)
		facts.Unsettled[job.ID] = unsettled
	}
	slices.SortFunc(facts.Reloads, func(a, b *model.FoundryGraphJob) int {
		if newerFoundryJob(a, b) {
			return -1
		}
		return 1
	})
	return nil
}

// foundryWaitingBySet counts, by the set each joined load loadID with, the
// documents the load waits for (waitingFoundryDocumentWhere) and those a
// remap owes a read again (foundryRemapOwed), each once.
func (s *mysqlDB) foundryWaitingBySet(ctx context.Context, loadID string) (map[string]int, error) {
	out := map[string]int{}
	for _, q := range []string{
		`SELECT m.set_id, COUNT(*)` + foundryLoadDocuments + waitingFoundryDocumentWhere + ` GROUP BY m.set_id`,
		`SELECT m.set_id, COUNT(*)` + foundryRemapOwed + ` GROUP BY m.set_id`,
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

// A remap (a reload with model.FoundryReload.RemapFrom) moves the load's
// marker to the version it reloads into before it writes anything else, and
// the engine says so in its marker_moved event (contract 4.50.0), naming the
// routes whose documents the load must read again. The worker records it as
// it comes (RecordFoundryReloadRemap): the load's row follows the marker, and
// the documents those routes read in either version are owed a read again,
// as model.FoundryResendRemap rows, which only an extracting job of the load
// sends (ListFoundryRemapResends), as replacements, under its budget.

// foundryRemapOwed is the FROM and WHERE of a load's (the placeholder)
// documents a remap owes a read again that an extracting job can send now:
// uploaded, of the load's membership, a PDF's read ended, and not waiting
// for the load anyway (waitingFoundryDocumentWhere), which reads it as any
// pending document; that one's row ends with its event. A document deleted,
// or no longer of the load, is ended by the next extracting job
// (ListFoundryRemapResends) and never counted, nor one whose PDF is still
// being read: its read's end wakes the load.
var foundryRemapOwed = foundryLoadDocuments + `
JOIN foundry_load_resends w ON w.load_id=m.load_id AND w.document_id=d.id AND w.status='owed' AND ` +
	foundryResendIn("w.reason", model.FoundryResendExtracted) + `
WHERE d.status='uploaded' AND` + pdfReadEnded + `
  AND EXISTS (SELECT 1 FROM foundry_load_extractions e WHERE e.load_id=m.load_id AND e.document_id=d.id
              AND (e.status<>'failed' OR e.error_retryable=FALSE))`

// countFoundryRemapOwed counts the documents load loadID owes a read again
// that an extracting job can send now (foundryRemapOwed).
func (s *mysqlDB) countFoundryRemapOwed(ctx context.Context, loadID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*)`+foundryRemapOwed, loadID).Scan(&n)
	return n, err
}

// ErrFoundryRemapElsewhere is a remap's move the store can't record: the
// load's row is at neither the version the remap moves it from nor the one
// it moves it to, so something else moved it since the job was queued.
var ErrFoundryRemapElsewhere = errors.New("the load is at neither version of its remap")

// RecordFoundryReloadRemap records that job jobID, a remap workerID holds the
// lease of, moved its load's marker to version toVersionID (the job's own),
// in one transaction under the ontology's lock: the load's row, and its
// queued or running jobs, move from the version the remap moves from; the
// load's foundry_load_moves row goes (the marker now records the row's
// version); the documents of the sets only toVersionID's scope reads join
// the load (snapshotFoundryLoadDocuments), which the job's extract reads as
// it reads any; and every document of the load reread names is owed a read
// again (model.FoundryResendRemap). A load already at toVersionID is a
// retry's (the engine's already) or one ReconcileFoundryLoadMarker moved:
// the move is not made again, and the reads are owed again, but for the
// documents this job read again already (their rows ended with its id), so
// a retry reads none twice; an owed row takes it once. ErrNotFound means the lease
// was lost and nothing was written; ErrFoundryRemapElsewhere, that the
// load's row is at neither version.
func (s *mysqlDB) RecordFoundryReloadRemap(ctx context.Context, jobID, workerID, toVersionID string, reread model.FoundryRemapReread) error {
	var workspaceID, ontologyID string
	if err := s.db.QueryRowContext(ctx, `SELECT workspace_id, ontology_id FROM foundry_load_jobs WHERE id=?`, jobID).
		Scan(&workspaceID, &ontologyID); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		return err
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if _, err := tx.lockFoundryOntology(ctx, workspaceID, ontologyID); err != nil {
			return err
		}
		job, err := scanFoundryGraphJob(tx.db.QueryRowContext(ctx, "SELECT "+foundryGraphJobColumns+
			" FROM foundry_load_jobs"+ownedFoundryGraphJob+" FOR UPDATE", jobID, workerID))
		if err != nil {
			return err
		}
		var from string
		remap := false
		if job.Reload != nil {
			from, remap = job.Reload.RemapFrom()
		}
		switch {
		case job.Kind != model.FoundryGraphJobReload || !remap:
			return fmt.Errorf("foundry graph job %s is a %s, not a remap", jobID, job.Kind)
		case toVersionID != job.VersionID:
			return fmt.Errorf("foundry graph job %s remaps into version %s, not %s", jobID, job.VersionID, toVersionID)
		}
		moved, err := tx.moveFoundryLoadVersion(ctx, job.LoadID, from, toVersionID)
		if err != nil {
			return err
		}
		if !moved {
			var at string
			if err := tx.db.QueryRowContext(ctx, `SELECT version_id FROM foundry_loads WHERE id=?`, job.LoadID).Scan(&at); err != nil {
				return err
			}
			if at != toVersionID {
				return fmt.Errorf("%w: load %s records version %s", ErrFoundryRemapElsewhere, job.LoadID, at)
			}
		}
		if err := tx.dropFoundryLoadMove(ctx, job.LoadID); err != nil {
			return err
		}
		if err := tx.snapshotFoundryLoadDocuments(ctx, job.LoadID); err != nil {
			return err
		}
		if reread.None() {
			return nil
		}
		// A document this job read again already (a retry's record, told
		// the move again) is not owed again: its row ended with the job's id.
		query, args := `SELECT m.document_id FROM foundry_load_documents m WHERE m.load_id=?
  AND NOT EXISTS (SELECT 1 FROM foundry_load_resends w WHERE w.load_id=m.load_id AND w.document_id=m.document_id
                  AND w.reason=? AND w.status='done' AND w.job_id=?)`, []any{job.LoadID, string(model.FoundryResendRemap), jobID}
		if sets := reread.Sets(); !reread.All() {
			query += ` AND m.set_id IN (` + idPlaceholders(len(sets)) + `)`
			args = append(args, toAnySlice(sets)...)
		}
		rows, err := tx.db.QueryContext(ctx, query+` ORDER BY m.document_id`, args...)
		if err != nil {
			return err
		}
		var docs []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			docs = append(docs, id)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		return tx.oweFoundryResends(ctx, job.LoadID, model.FoundryResendRemap, docs)
	})
}

// ListFoundryRemapResends returns the documents job jobID's load owes a read
// again (model.FoundryResendRemap), while workerID holds the job's lease, as
// the load sends them (ListPendingFoundryDocuments' order), each with the
// set it joined the load with and the request the job reads
// (EndFoundryLoadResend ends that one only). A row whose document is no
// longer uploaded, or no longer of the load, is ended, by the job: nothing
// sends it. One whose PDF is still being read stays owed, and is not listed.
// ErrNotFound means the lease was lost.
func (s *mysqlDB) ListFoundryRemapResends(ctx context.Context, jobID, workerID string) ([]*model.FoundryLoadResend, error) {
	var loadID string
	if err := s.db.QueryRowContext(ctx, `SELECT load_id FROM foundry_load_jobs`+ownedFoundryGraphJob, jobID, workerID).Scan(&loadID); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_resends w SET w.status='done', w.ended_at=NOW(6), w.job_id=?
WHERE w.load_id=? AND w.status='owed' AND `+foundryResendIn("w.reason", model.FoundryResendExtracted)+`
  AND NOT EXISTS (SELECT 1 FROM foundry_load_documents m JOIN foundry_documents d ON d.id=m.document_id
                  WHERE m.load_id=w.load_id AND m.document_id=w.document_id AND d.status='uploaded')`, jobID, loadID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+strings.Replace(foundryDocumentColumns, "d.set_id", "m.set_id", 1)+`, w.reason, w.requests`+
		foundryLoadDocuments+`
JOIN foundry_load_resends w ON w.load_id=m.load_id AND w.document_id=d.id AND w.status='owed' AND `+
		foundryResendIn("w.reason", model.FoundryResendExtracted)+`
WHERE d.status='uploaded' AND`+pdfReadEnded+`
ORDER BY d.external_id IS NOT NULL, d.source_at DESC, d.created_at, d.id`, loadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.FoundryLoadResend
	for rows.Next() {
		var reason string
		owed := &model.FoundryLoadResend{LoadID: loadID}
		doc, err := scanFoundryDocument(appendScan{row: rows, more: []any{&reason, &owed.Requests}})
		if err != nil {
			return nil, err
		}
		owed.DocumentID, owed.Reason, owed.Document = doc.ID, model.FoundryResendReason(reason), doc
		out = append(out, owed)
	}
	return out, rows.Err()
}

// appendScan scans a row whose columns go on past what a scanner of its
// first columns reads: the rest into more.
type appendScan struct {
	row  rowScanner
	more []any
}

func (a appendScan) Scan(dest ...any) error { return a.row.Scan(append(dest, a.more...)...) }
