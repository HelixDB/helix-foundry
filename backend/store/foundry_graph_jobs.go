package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

const foundryGraphJobColumns = `id, workspace_id, ontology_id, version_id, load_id, kind, status, phase, client_token, lease_owner,
       lease_until, attempts, next_attempt_at, error, report, chunks_done, documents_done, documents_total, usd_micros,
       input_tokens, output_tokens, requested_by_user_id, created_at, started_at, finished_at, sources,
       indexes_pending_since, subgraphs, remap_from_version_id, graph_touched_at, last_progress_at, awaits_allowance,
       COALESCE(JSON_EXTRACT(report, '$.continuable') = CAST('true' AS JSON), FALSE)`

// insertFoundryGraphJob inserts job as queued. The caller holds the
// ontology's lock and has checked no job of it is live. ErrConflict means
// the ontology has a live job, or one with the same client token.
//
// A reload (Kind FoundryGraphJobReload, with its Reload) is inserted with
// the snapshots it reads (Sources), pinned as it is queued; no other kind
// may carry a Reload. A load job that continues a load (Continues) is
// inserted with the snapshots and the report of the job it goes on from. No
// other job is inserted with either.
func (s *mysqlDB) insertFoundryGraphJob(ctx context.Context, job *model.FoundryGraphJob) error {
	if (job.Kind == model.FoundryGraphJobReload) != (job.Reload != nil) {
		return fmt.Errorf("foundry graph job %s is a %s with reload=%t", job.ID, job.Kind, job.Reload != nil)
	}
	var sources, report, subgraphs, remapFrom any
	if (job.Reload != nil || job.Continues()) && len(job.Sources) > 0 {
		pins, err := json.Marshal(job.Sources)
		if err != nil {
			return err
		}
		sources = string(pins)
	}
	if job.Continues() {
		report = nullJSON(job.Report)
	}
	if job.Reload != nil {
		names, err := json.Marshal(job.Reload.Subgraphs())
		if err != nil {
			return err
		}
		subgraphs = string(names)
		if from, ok := job.Reload.RemapFrom(); ok {
			remapFrom = from
		}
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_load_jobs
  (id, workspace_id, ontology_id, version_id, load_id, kind, status, phase, active_key, client_token, requested_by_user_id,
   sources, report, subgraphs, remap_from_version_id)
VALUES (?, ?, ?, ?, ?, ?, 'queued', ?, 1, ?, ?, CAST(? AS JSON), CAST(? AS JSON), CAST(? AS JSON), ?)`,
		job.ID, job.WorkspaceID, job.OntologyID, job.VersionID, job.LoadID, string(job.Kind), string(job.Phase), job.ClientToken,
		job.RequestedByUserID, sources, report, subgraphs, remapFrom)
	if isDuplicateKey(err) {
		return ErrConflict
	}
	return err
}

// liveFoundryGraphJob returns the ontology's queued or running job, locked,
// or nil when none is. The caller holds the ontology's lock.
func (s *mysqlDB) liveFoundryGraphJob(ctx context.Context, ontologyID string) (*model.FoundryGraphJob, error) {
	job, err := scanFoundryGraphJob(s.db.QueryRowContext(ctx, "SELECT "+foundryGraphJobColumns+`
FROM foundry_load_jobs WHERE ontology_id=? AND active_key=1 FOR UPDATE`, ontologyID))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return job, err
}

// cancelLiveFoundryGraphJob ends the ontology's live job, if it has one, as
// cancelled, saying why. A worker running it loses its lease: its next
// renewal stops the attempt, which then records nothing. Until then the
// attempt, and the engine until its next commit, may still write: a running
// job keeps its lease end, and counts as in flight until it passes
// (foundryInFlight). lease_until is assigned first, as MySQL assigns left to
// right. An attempt of it (running, or queued again after one started)
// sends the load's documents still waiting (waitingFoundryDocumentWhere)
// with each one's release copies, and its words are lost for good: any of
// those copies may have been written with no word recorded, a copy made
// with the load that no job reported on included. Each not recorded written
// is marked unconfirmed (job_failed, carried unless it was pending), as
// after a resend that failed (failFoundryResends), so removing one takes it
// back (foundryMayHaveWritten) and the next job that reads its document
// says what became of it. A cancelled resend (only ever with its ontology)
// leaves its load with nothing to answer to. The job's row is locked before
// any decision's, as a worker recording a decision's outcome locks them.
// The caller holds the ontology's lock.
func (s *mysqlDB) cancelLiveFoundryGraphJob(ctx context.Context, ontologyID, why string) error {
	var loadID string
	var sent bool
	switch err := s.db.QueryRowContext(ctx, `SELECT load_id, kind<>'delete' AND (status='running' OR started_at IS NOT NULL)
FROM foundry_load_jobs WHERE ontology_id=? AND active_key=1 FOR UPDATE`, ontologyID).Scan(&loadID, &sent); {
	case err == sql.ErrNoRows:
		return nil
	case err != nil:
		return err
	}
	if sent {
		// applied_status first: MySQL assigns left to right.
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_decisions
SET applied_status=IF(applied_status <=> 'pending', 'pending', 'carried'), applied_reason=?, applied_at=NULL
WHERE load_id=? AND kind='release' AND NOT (applied_status <=> 'written')
  AND doc_id IN (SELECT d.id`+foundryLoadDocuments+waitingFoundryDocumentWhere+`)`,
			model.FoundryReleaseJobFailed, loadID, loadID); err != nil {
			return err
		}
	}
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_load_jobs
SET lease_until=IF(status='running', lease_until, NULL), status='cancelled', active_key=NULL, lease_owner=NULL, error=?, finished_at=NOW(6)
WHERE ontology_id=? AND active_key=1`, why, ontologyID)
	return err
}

func (s *mysqlDB) GetActiveFoundryGraphJob(ctx context.Context, ontologyID string) (*model.FoundryGraphJob, error) {
	return scanFoundryGraphJob(s.db.QueryRowContext(ctx, "SELECT "+foundryGraphJobColumns+`
FROM foundry_load_jobs WHERE ontology_id=? AND active_key=1`, ontologyID))
}

// ListActiveFoundryGraphJobs returns, by ontology, the live job of each of
// ontologyIDs that has one; naming none reads nothing.
func (s *mysqlDB) ListActiveFoundryGraphJobs(ctx context.Context, ontologyIDs []string) (map[string]*model.FoundryGraphJob, error) {
	if len(ontologyIDs) == 0 {
		return map[string]*model.FoundryGraphJob{}, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryGraphJobColumns+`
FROM foundry_load_jobs WHERE ontology_id IN (`+idPlaceholders(len(ontologyIDs))+`) AND active_key=1`, toAnySlice(ontologyIDs)...)
	if err != nil {
		return nil, err
	}
	return mapRows(rows, graphJobByOntology)
}

// ListLatestFoundryGraphJobs returns, by ontology, the newest job of a kind
// of each of ontologyIDs that has one; naming none reads nothing. Each
// newest is one entry of foundry_load_jobs_history_idx, however many jobs
// the ontology has had.
func (s *mysqlDB) ListLatestFoundryGraphJobs(ctx context.Context, ontologyIDs []string, kind model.FoundryGraphJobKind) (
	map[string]*model.FoundryGraphJob, error) {
	if len(ontologyIDs) == 0 {
		return map[string]*model.FoundryGraphJob{}, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryGraphJobColumns+`
FROM (SELECT (SELECT n.id FROM foundry_load_jobs n WHERE n.ontology_id = o.id AND n.kind=? ORDER BY n.created_at DESC, n.id DESC LIMIT 1) AS latest_id
      FROM foundry_ontologies o WHERE o.id IN (`+idPlaceholders(len(ontologyIDs))+`)) latest
JOIN foundry_load_jobs ON foundry_load_jobs.id = latest.latest_id`, append([]any{string(kind)}, toAnySlice(ontologyIDs)...)...)
	if err != nil {
		return nil, err
	}
	return mapRows(rows, graphJobByOntology)
}

func graphJobByOntology(row rowScanner) (string, *model.FoundryGraphJob, error) {
	job, err := scanFoundryGraphJob(row)
	if err != nil {
		return "", nil, err
	}
	return job.OntologyID, job, nil
}

func (s *mysqlDB) GetFoundryGraphJob(ctx context.Context, ontologyID, id string) (*model.FoundryGraphJob, error) {
	return scanFoundryGraphJob(s.db.QueryRowContext(ctx, "SELECT "+foundryGraphJobColumns+`
FROM foundry_load_jobs WHERE id=? AND ontology_id=?`, id, ontologyID))
}

// GetFoundryLoadJob returns the newest load job of a load of the ontology:
// the one that created it, or the last to continue it (RetryFoundryLoad).
func (s *mysqlDB) GetFoundryLoadJob(ctx context.Context, ontologyID, loadID string) (*model.FoundryGraphJob, error) {
	return scanFoundryGraphJob(s.db.QueryRowContext(ctx, "SELECT "+foundryGraphJobColumns+`
FROM foundry_load_jobs WHERE load_id=? AND kind='load' AND ontology_id=? ORDER BY created_at DESC, id DESC LIMIT 1`, loadID, ontologyID))
}

func (s *mysqlDB) GetFoundryGraphJobByClientToken(ctx context.Context, ontologyID, clientToken string) (*model.FoundryGraphJob, error) {
	return scanFoundryGraphJob(s.db.QueryRowContext(ctx, "SELECT "+foundryGraphJobColumns+`
FROM foundry_load_jobs WHERE ontology_id=? AND client_token=?`, ontologyID, clientToken))
}

// SumFoundryGraphJobSpend adds up what the workspace's jobs, across its
// ontologies, created since since spent, including what live attempts
// recorded so far.
func (s *mysqlDB) SumFoundryGraphJobSpend(ctx context.Context, workspaceID string, since time.Time) (int64, error) {
	var micros int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(usd_micros), 0) FROM foundry_load_jobs
WHERE workspace_id=? AND created_at >= ?`, workspaceID, since.UTC()).Scan(&micros)
	return micros, err
}

// foundryRefreshAging is how long a refresh's job (an apply, or the load job
// of a load a refresh started) or a delete gives way to users' jobs. A
// refresh's is counted from created_at: every retry moves next_attempt_at.
const foundryRefreshAging = 15 * time.Minute

// foundryRefreshOverdue is how long past its rank (foundryGraphJobRank) a
// refresh's job or a delete goes by age alone, whatever its workspace runs.
const foundryRefreshOverdue = time.Hour

// foundryRefreshLoad is whether a job writes a load a refresh started.
const foundryRefreshLoad = `(foundry_load_jobs.kind = 'load' AND EXISTS (SELECT 1 FROM foundry_loads l WHERE l.id = foundry_load_jobs.load_id AND l.origin = 'refresh'))`

// foundryGraphJobRank is when the claim takes a job to be due: when it became
// due (next_attempt_at), so a retried or merged job goes behind those due
// before it, except that
//   - a refresh's job is due no sooner than foundryRefreshAging after it was
//     queued, so it yields to every job users queue meanwhile, and after that
//     waits its workspace's turn (foundryGraphJobTurns). Extracts and
//     resends into a refresh's load are users' work, as is anything else;
//   - a delete is due foundryRefreshAging late, so one that gave its slot to
//     a waiting job (FoundryGraphJobWaiting) goes behind it, however few jobs
//     the delete's own workspace runs.
//
// One whose rank is still ahead is claimed all the same while nothing else is
// due.
var foundryGraphJobRank = fmt.Sprintf(`CASE
    WHEN foundry_load_jobs.kind = 'delete' THEN foundry_load_jobs.next_attempt_at + INTERVAL %[1]d MICROSECOND
    WHEN foundry_load_jobs.kind = 'apply' OR `+foundryRefreshLoad+` THEN GREATEST(foundry_load_jobs.next_attempt_at, foundry_load_jobs.created_at + INTERVAL %[1]d MICROSECOND)
    ELSE foundry_load_jobs.next_attempt_at END`, foundryRefreshAging.Microseconds())

// foundryGraphJobsRunning is how many jobs a job's workspace runs under a
// live lease. A delete isn't counted: it gives its slot up to a job that
// waits (FoundryGraphJobWaiting).
const foundryGraphJobsRunning = `(SELECT COUNT(*) FROM foundry_load_jobs r
    WHERE r.workspace_id=foundry_load_jobs.workspace_id AND r.status='running' AND r.lease_until >= NOW(6) AND r.kind <> 'delete')`

// foundryGraphJobRoom is whether a job's workspace has room for it, given how
// many it may run at once: a delete always does.
const foundryGraphJobRoom = `(foundry_load_jobs.kind = 'delete' OR ` + foundryGraphJobsRunning + ` < ?)`

// foundryGraphJobMayStart is whether a job's workspace may start it: any job
// while the workspace may start work (Workspaces.Stopped), and after that a
// delete, or whatever takes the profiles of a withdrawn consent out of the
// graph (foundry_enrichment_purges), since what someone removes goes whatever
// the plan. Any other job waits until the workspace may start work again.
func foundryGraphJobMayStart(workspaces Workspaces) string {
	return `(foundry_load_jobs.kind = 'delete'
    OR EXISTS (SELECT 1 FROM foundry_enrichment_purges u WHERE u.ontology_id = foundry_load_jobs.ontology_id AND u.done_at IS NULL)
    OR NOT ` + workspaces.Stopped("foundry_load_jobs.workspace_id") + `)`
}

// foundryGraphJobTurns claims graph jobs: a refresh or a delete that still
// gives way (foundryGraphJobRank) goes after every other job, whatever its
// workspace runs. One an hour overdue (foundryRefreshOverdue) goes first, by
// age: else a workspace always running a load could have its deletes and
// refreshes held back for good by others' jobs, each of a workspace running
// fewer. Then the workspace running fewest goes first, then the job due
// longest. One its workspace may not start (foundryGraphJobMayStart) is never
// due.
func foundryGraphJobTurns(workspaces Workspaces) claimTurns[model.FoundryGraphJob] {
	return claimTurns[model.FoundryGraphJob]{
		what: "foundry graph job", table: "foundry_load_jobs", columns: foundryGraphJobColumns, scan: scanFoundryGraphJob,
		due: `(status='queued' AND next_attempt_at <= NOW(6) OR status='running' AND lease_until < NOW(6))
  AND ` + foundryGraphJobRoom + ` AND ` + foundryGraphJobMayStart(workspaces),
		first: `(` + foundryGraphJobRank + `) > NOW(6),
  (foundry_load_jobs.kind IN ('delete', 'apply') OR ` + foundryRefreshLoad + `) AND (` + foundryGraphJobRank + fmt.Sprintf(`) <= NOW(6) - INTERVAL %d MICROSECOND DESC, `, foundryRefreshOverdue.Microseconds()) +
			foundryGraphJobsRunning + `, ` + foundryGraphJobRank + `, id`,
		order: foundryGraphJobRank + `, id`,
	}
}

// FoundryGraphJobWaiting reports whether a queued job other than a delete has
// been due, in the claim's order (foundryGraphJobRank), for at least waited
// and is still unclaimed though its workspace runs fewer than maxRunning:
// every worker's slots were taken meanwhile, so a running delete gives its
// slot to it. One its workspace's limit holds back, or that its workspace may
// not start (foundryGraphJobMayStart), waits for no slot. The
// claim's index reads only the queued jobs already due.
func (s *mysqlDB) FoundryGraphJobWaiting(ctx context.Context, waited time.Duration, maxRunning int) (bool, error) {
	var waiting bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_load_jobs
WHERE status='queued' AND next_attempt_at <= NOW(6) - INTERVAL ? MICROSECOND AND kind <> 'delete'
  AND (`+foundryGraphJobRank+`) <= NOW(6) - INTERVAL ? MICROSECOND AND `+foundryGraphJobRoom+`
  AND `+foundryGraphJobMayStart(s.workspaces)+`)`,
		waited.Microseconds(), waited.Microseconds(), maxRunning).Scan(&waiting)
	return waiting, err
}

// ClaimFoundryGraphJob leases a due job to workerID, workspaces taking turns
// (claimTurns, foundryGraphJobTurns), while its workspace runs fewer than
// maxRunning, deletes aside: a queued one whose retry time has come, or a
// running one whose lease ran out. Nil means none is due. An ontology has one
// live job (foundry_graph_jobs_active_uq), so workers running several jobs at
// once never run two of one ontology; a job cancelled while its attempt ran
// may still write its load until that lease ends (foundryInFlight), beside
// the job that preempted it, as across replicas.
func (s *mysqlDB) ClaimFoundryGraphJob(ctx context.Context, workerID string, lease time.Duration, maxRunning int) (*model.FoundryGraphJob, error) {
	return foundryGraphJobTurns(s.workspaces).claim(ctx, s, workerID, lease, maxRunning, func(tx *sql.Tx, job *model.FoundryGraphJob, now, leaseUntil time.Time) error {
		var origin, refreshes sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT origin, refreshes_load_id FROM foundry_loads WHERE id=?`, job.LoadID).
			Scan(&origin, &refreshes); err != nil && err != sql.ErrNoRows {
			return fmt.Errorf("read foundry load %s origin: %w", job.LoadID, err)
		}
		job.Origin = model.FoundryLoadOrigin(origin.String)
		if refreshes.Valid {
			job.RefreshesLoadID = &refreshes.String
		}
		job.Error = retryErrorCleared(job.Status == model.FoundryGraphJobQueued, job.Error)
		job.Status, job.LeaseOwner, job.LeaseUntil = model.FoundryGraphJobRunning, &workerID, &leaseUntil
		job.Attempts++
		if job.StartedAt == nil {
			job.StartedAt = &now
		}
		return nil
	})
}

const ownedFoundryGraphJob = ` WHERE id=? AND status='running' AND lease_owner=?`

// SetFoundryGraphJobSources pins the snapshots a load job reads, while
// workerID holds its lease; ErrNotFound means it lost it.
func (s *mysqlDB) SetFoundryGraphJobSources(ctx context.Context, id, workerID string, sources []model.FoundryLoadSource) error {
	raw, err := json.Marshal(sources)
	if err != nil {
		return err
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_load_jobs SET sources=CAST(? AS JSON)`+ownedFoundryGraphJob, string(raw), id, workerID)
}

// MarkFoundryGraphJobTouched records that an attempt of the job is about to
// send the engine an Ingest, while workerID holds its lease; ErrNotFound
// means it lost it. The first such attempt's time stays: a job once touched
// may have written its load, so its failure queues a full refresh
// (FoundryGraphJobOutcome.GraphUntouched).
func (s *mysqlDB) MarkFoundryGraphJobTouched(ctx context.Context, id, workerID string) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_load_jobs SET graph_touched_at=COALESCE(graph_touched_at, NOW(6))`+
		ownedFoundryGraphJob, id, workerID)
}

// RenewFoundryGraphJobLease extends the lease; ErrNotFound means workerID lost it.
func (s *mysqlDB) RenewFoundryGraphJobLease(ctx context.Context, id, workerID string, lease time.Duration) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_load_jobs SET lease_until=?`+ownedFoundryGraphJob,
		time.Now().UTC().Add(lease), id, workerID)
}

// UpdateFoundryGraphJob records a running attempt's phase and progress and,
// with IngestViolations, its load's ingest count in the same statement; a
// Report goes first, so that no job is past Ingest without its result;
// ErrNotFound means workerID lost the lease, and nothing was written.
func (s *mysqlDB) UpdateFoundryGraphJob(ctx context.Context, id, workerID string, update model.FoundryGraphJobUpdate) error {
	p := update.Progress
	// Its own statement, before the counts change: MySQL orders no SET of a
	// joined UPDATE. A lost lease matches nothing here and fails below.
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_jobs SET last_progress_at=?`+ownedFoundryGraphJob+
		` AND (chunks_done<>? OR documents_done<>?)`, time.Now().UTC(), id, workerID, p.ChunksDone, p.DocumentsDone); err != nil {
		return fmt.Errorf("record graph job progress time: %w", err)
	}
	if update.Report != nil {
		if err := execOrNotFound(ctx, s.db, `UPDATE foundry_load_jobs SET report=CAST(? AS JSON)`+ownedFoundryGraphJob,
			string(update.Report), id, workerID); err != nil {
			return fmt.Errorf("record graph job report: %w", err)
		}
	}
	if update.IngestViolations == nil {
		return execOrNotFound(ctx, s.db, `UPDATE foundry_load_jobs
SET phase=?, chunks_done=?, documents_done=?, documents_total=?`+ownedFoundryGraphJob,
			string(update.Phase), p.ChunksDone, p.DocumentsDone, p.DocumentsTotal, id, workerID)
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_load_jobs j JOIN foundry_loads l ON l.id = j.load_id
SET j.phase=?, j.chunks_done=?, j.documents_done=?, j.documents_total=?, l.ingest_violations=?
WHERE j.id=? AND j.status='running' AND j.lease_owner=?`,
		string(update.Phase), p.ChunksDone, p.DocumentsDone, p.DocumentsTotal, *update.IngestViolations, id, workerID)
}

// extractionCounts are the columns of what a document put in the graph, and
// extractionSpend those of what it spent.
var (
	extractionCounts = []string{"sections", "entities", "mentions", "facts", "reviews", "unresolved", "rejected", "attributes",
		"attribute_reviews", "prop_conflicts", "created", "identifiers_unverified", "attributes_over_entries", "resolved_user",
		"resolved_adjudicated", "resolved_identifier", "resolved_name", "resolved_alias", "resolved_created", "resolved_carried"}
	extractionSpend = []string{"usd_micros", "input_tokens", "output_tokens"}
)

// extractionUpsert replaces a document's row. A failure over a failed row
// lowers nothing it counted, as a later attempt that stopped counts nothing of
// a commit the first reported, and adds what it spent. Assignments run in
// order, so status comes after what reads it.
var extractionUpsert = func() string {
	const failedAgain = "status='failed' AND VALUES(status)='failed'"
	var set []string
	for _, c := range extractionCounts {
		set = append(set, fmt.Sprintf("%[1]s=IF(%[2]s, GREATEST(%[1]s, VALUES(%[1]s)), VALUES(%[1]s))", c, failedAgain))
	}
	for _, c := range extractionSpend {
		set = append(set, fmt.Sprintf("%[1]s=IF(%[2]s, %[1]s+VALUES(%[1]s), VALUES(%[1]s))", c, failedAgain))
	}
	return " ON DUPLICATE KEY UPDATE " + strings.Join(set, ", ") + `, job_id=VALUES(job_id), status=VALUES(status),
  duplicate_of=VALUES(duplicate_of), error_code=VALUES(error_code), error_retryable=VALUES(error_retryable), model_failure=VALUES(model_failure),
  artifact_key=COALESCE(VALUES(artifact_key), artifact_key), names=VALUES(names), finished_at=VALUES(finished_at)`
}()

// mergeFoundryDocumentNames adds names, a later event's of a document load
// loadID holds already, to its row's (model.MergeFoundryDocumentNames). No
// row, nothing to add.
func (s *mysqlDB) mergeFoundryDocumentNames(ctx context.Context, loadID, docID string, names []model.FoundryDocumentName) error {
	if len(names) == 0 {
		return nil
	}
	var held []byte
	switch err := s.db.QueryRowContext(ctx, `SELECT names FROM foundry_load_extractions WHERE load_id=? AND document_id=? FOR UPDATE`,
		loadID, docID).Scan(&held); {
	case err == sql.ErrNoRows:
		return nil
	case err != nil:
		return err
	}
	raw, err := foundryDocumentNamesJSON(model.MergeFoundryDocumentNames(scanFoundryDocumentNames(held), names))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE foundry_load_extractions SET names=CAST(? AS JSON) WHERE load_id=? AND document_id=?`, raw, loadID, docID)
	return err
}

// foundryDocumentNamesJSON is names as the names column keeps them: NULL for none.
func foundryDocumentNamesJSON(names []model.FoundryDocumentName) (any, error) {
	if len(names) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(names)
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}

// scanFoundryDocumentNames reads the names column. One it can't read, which
// only a later binary could write, reads as none rather than fail the
// document's every read.
func scanFoundryDocumentNames(raw []byte) []model.FoundryDocumentName {
	var names []model.FoundryDocumentName
	if len(raw) > 0 && json.Unmarshal(raw, &names) != nil {
		return nil
	}
	return names
}

// RecordFoundryDocumentExtraction stores how a document ended in the job's
// load and adds what it spent to the job, in one transaction, while workerID
// holds the lease: an attempt that lost its lease writes nothing. Writing the
// same document into the same load again replaces its row, though a failure
// over a failed row lowers nothing it counted and adds what it spent; with keepExisting
// (the load already held the document) a row already there stays, and a failed
// one ends its failure and keeps its counts; what this run released of the
// document moves from its reviews to its facts. Either way what it spent counts, and what the engine said of the
// release decisions sent with it (e.Releases) is recorded on the load's
// decisions (recordFoundryReleaseOutcomes). Its names (e.Names) replace the
// row's, but those of an event of a document the load held, or a failure
// over a failed row, join them (model.MergeFoundryDocumentNames): what an
// earlier run wrote of a name stays said. A job no person requested
// adds the spend, in the same transaction, to the month's row of the set
// the document joined the load with (foundry_document_set_spend): the UTC
// month the spend is recorded in, the first day of which is
// config.FoundryGraphConfig.MonthBudget's Since. Progress is the attempt's
// to record, with UpdateFoundryGraphJob.
func (s *mysqlDB) RecordFoundryDocumentExtraction(ctx context.Context, jobID, workerID string, e *model.FoundryDocumentExtraction, keepExisting bool) error {
	switch {
	case (e.Status == model.FoundryExtractionDuplicate) != (e.DuplicateOf != nil),
		(e.Status == model.FoundryExtractionFailed) != (e.Error != nil):
		return fmt.Errorf("foundry document extraction %s has status %s with duplicate_of=%t error=%t",
			e.DocumentID, e.Status, e.DuplicateOf != nil, e.Error != nil)
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		var ontologyID, workspaceID, loadID, kind string
		var requestedBy sql.NullString
		if err := tx.db.QueryRowContext(ctx, `SELECT ontology_id, workspace_id, load_id, kind, requested_by_user_id FROM foundry_load_jobs`+
			ownedFoundryGraphJob+` FOR UPDATE`, jobID, workerID).Scan(&ontologyID, &workspaceID, &loadID, &kind, &requestedBy); err != nil {
			if err == sql.ErrNoRows {
				return ErrNotFound
			}
			return err
		}
		if kind == string(model.FoundryGraphJobDelete) {
			return fmt.Errorf("foundry graph job %s deletes a load; it extracts no documents", jobID)
		}
		// A job writes only the documents of its load (foundryLoadDocuments).
		holds, err := tx.FoundryLoadHoldsDocument(ctx, loadID, e.DocumentID)
		if err != nil {
			return err
		}
		if !holds {
			return fmt.Errorf("foundry graph job %s writes load %s, which document %s did not join", jobID, loadID, e.DocumentID)
		}
		var code, retryable, modelFailure any
		if e.Error != nil {
			code, retryable = string(e.Error.Code), e.Error.Retryable
			if e.Error.ModelFailure != "" {
				modelFailure = e.Error.ModelFailure
			}
		}
		c := e.Counts
		names, err := foundryDocumentNamesJSON(e.Names)
		if err != nil {
			return err
		}
		reviewed, err := tx.foundryDocumentReviewed(ctx, loadID, e.DocumentID)
		if err != nil {
			return err
		}
		verb, onDuplicate := "INSERT", extractionUpsert
		if !keepExisting && e.Status == model.FoundryExtractionFailed {
			var status string
			var held []byte
			switch err := tx.db.QueryRowContext(ctx, `SELECT status, names FROM foundry_load_extractions WHERE load_id=? AND document_id=? FOR UPDATE`,
				loadID, e.DocumentID).Scan(&status, &held); {
			case err == sql.ErrNoRows:
			case err != nil:
				return err
			case status == string(model.FoundryExtractionFailed):
				if names, err = foundryDocumentNamesJSON(model.MergeFoundryDocumentNames(scanFoundryDocumentNames(held), e.Names)); err != nil {
					return err
				}
			}
		}
		if keepExisting {
			// A failed row of a document the load holds after all ends the failure
			// and keeps what it counted: a run that stopped before a release left
			// what the commit wrote there, and its retry's facts are what it
			// released (recordDocument): the reviews that held them
			// (e.Released) leave the row's reviews, and they may be more than
			// the facts, as several reviews can hold one claim. A commit that
			// landed and failed to say so counted nothing.
			ended, err := tx.db.ExecContext(ctx, `UPDATE foundry_load_extractions
 SET job_id=?, status=?, error_code=NULL, error_retryable=NULL, model_failure=NULL, sections=GREATEST(sections, ?), facts=facts+?,
  reviews=GREATEST(reviews-?, 0), resolved_carried=resolved_carried+?, usd_micros=usd_micros+?, input_tokens=input_tokens+?,
  output_tokens=output_tokens+?, artifact_key=COALESCE(?, artifact_key), finished_at=NOW(6)
 WHERE load_id=? AND document_id=? AND status='failed'`,
				jobID, string(e.Status), c.Sections, c.Facts, e.Released, c.ResolvedCarried, e.USDMicros, e.InputTokens, e.OutputTokens,
				e.ArtifactKey, loadID, e.DocumentID)
			if err != nil {
				return err
			}
			wasFailed, err := ended.RowsAffected()
			if err != nil {
				return err
			}
			// A row that isn't failed stays, and counts what this run released
			// of the document: an approval settled after its commit moves a
			// review to the facts (a resend's, mostly); one taken back moves
			// it back as its outcome is recorded (recordFoundryReleaseOutcomes).
			// A release sent again writes and counts nothing, so a retry adds
			// nothing twice; nor does an alias that linked a name before.
			if wasFailed == 0 && (c.Facts > 0 || e.Released > 0 || c.ResolvedCarried > 0 || e.USDMicros > 0 || e.InputTokens > 0 || e.OutputTokens > 0) {
				if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_load_extractions
 SET facts=facts+?, reviews=GREATEST(reviews-?, 0), resolved_carried=resolved_carried+?, usd_micros=usd_micros+?, input_tokens=input_tokens+?,
  output_tokens=output_tokens+?
 WHERE load_id=? AND document_id=?`,
					c.Facts, e.Released, c.ResolvedCarried, e.USDMicros, e.InputTokens, e.OutputTokens, loadID, e.DocumentID); err != nil {
					return err
				}
			}
			// What its settling wrote of the document's names joins what the
			// row says of them.
			if err := tx.mergeFoundryDocumentNames(ctx, loadID, e.DocumentID, e.Names); err != nil {
				return err
			}
			verb, onDuplicate = "INSERT IGNORE", ""
		}
		if _, err := tx.db.ExecContext(ctx, verb+` INTO foundry_load_extractions
  (load_id, document_id, ontology_id, workspace_id, job_id, status, duplicate_of, error_code, error_retryable, model_failure, sections, entities,
   mentions, facts, reviews, unresolved, rejected, usd_micros, input_tokens, output_tokens, artifact_key, attributes, attribute_reviews, prop_conflicts, created, identifiers_unverified, attributes_over_entries, resolved_user, resolved_adjudicated, resolved_identifier, resolved_name, resolved_alias, resolved_created, resolved_carried, names, finished_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CAST(? AS JSON), NOW(6))`+onDuplicate,
			loadID, e.DocumentID, ontologyID, workspaceID, jobID, string(e.Status), e.DuplicateOf, code, retryable, modelFailure, c.Sections,
			c.Entities, c.Mentions, c.Facts, c.Reviews, c.Unresolved, c.Rejected, e.USDMicros, e.InputTokens, e.OutputTokens,
			e.ArtifactKey, c.Attributes, c.AttributeReviews, c.PropConflicts, c.Created, c.IdentifiersUnverified, c.AttributesOverEntries, c.ResolvedUser, c.ResolvedAdjudicated, c.ResolvedIdentifier, c.ResolvedName, c.ResolvedAlias, c.ResolvedCreated, c.ResolvedCarried, names,
		); err != nil {
			return fmt.Errorf("record foundry document extraction: %w", err)
		}
		if err := tx.recordFoundryReleaseOutcomes(ctx, loadID, e.DocumentID, e.Releases, keepExisting); err != nil {
			return err
		}
		if err := tx.rewindFoundryFillCollectsBehind(ctx, loadID, e.DocumentID, reviewed); err != nil {
			return err
		}
		// What the load holds of the document changed: its review cards are
		// owed a rebuild.
		if err := tx.oweFoundryReviewDocument(ctx, ontologyID, loadID, e.DocumentID); err != nil {
			return err
		}
		if e.SettlesNames {
			if err := tx.recordFoundryNameOutcomes(ctx, loadID, e.DocumentID, e.Names); err != nil {
				return err
			}
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_load_jobs
SET usd_micros=usd_micros+?, input_tokens=input_tokens+?, output_tokens=output_tokens+? WHERE id=?`,
			e.USDMicros, e.InputTokens, e.OutputTokens, jobID); err != nil {
			return err
		}
		if requestedBy.Valid || e.USDMicros <= 0 {
			return nil
		}
		// The membership holds the set (FoundryLoadHoldsDocument checked it).
		_, err = tx.db.ExecContext(ctx, `INSERT INTO foundry_document_set_spend (set_id, month, workspace_id, usd_micros)
SELECT m.set_id, ?, ?, ? FROM foundry_load_documents m WHERE m.load_id=? AND m.document_id=?
ON DUPLICATE KEY UPDATE usd_micros=usd_micros+VALUES(usd_micros)`, utcMonth(time.Now()), workspaceID, e.USDMicros, loadID, e.DocumentID)
		return err
	})
}

// FinishFoundryGraphJob ends workerID's attempt. ErrNotFound means it lost the
// lease (or the job was cancelled) and nothing was written. Under the
// ontology's lock, which every write that queues a job takes, it either:
//   - requeues the job for RetryAt (FoundryGraphJobRetried), at documents once
//     a load job's tables are in; an uncounted attempt is given back;
//   - or ends it, recording what the job did to its load: a load job's
//     load leaves writing as ready (succeeded, and it becomes current
//     unless it is staged: a staged load never becomes current here, and
//     has its review cards indexed for a person to read before they make
//     it current),
//     partial (budget_exhausted, current when the ontology has none, or
//     when it refreshes the current load and holds what that load held:
//     of the sets with an allowance its budget stop left unfinished,
//     outcome.HeldSets, every document that load recorded, deleted since
//     or not, else it is deleted) or failed; a load that becomes current
//     gets the resolves saved since it was created (makeFoundryLoadCurrent);
//     a delete job's load becomes
//     deleted, its extraction rows removed, or delete_failed, never
//     requeued by itself. Then:
//   - a succeeded load or extract whose load is current, with uploads it has
//     not recorded, is requeued at once at documents, keeping its kind
//     (FoundryGraphJobMerged): the next attempt extracts them. A document it
//     recorded as a retryable failure waits for a later job, so a failing
//     document can't requeue it forever;
//   - otherwise it ends (FoundryGraphJobEnded) and queues what comes next
//     (outcome.Next): the ontology keeps Next.RetainLoads loads (the
//     current one, one to roll back to and the newest others);
//     an owed extract is queued into the current load, once the uploaded
//     documents of its scope have joined it, while documents wait for it
//     and the month has budget for work no one started (and is owed no
//     more either way);
//     failing that, a resend into the current load of the documents it owes
//     one (queueFoundryResend), the approvals it hasn't read carried over
//     first; a resend job that ended without succeeding ends what its load
//     owed but the carried aliases it never read, and none follows it for
//     those alone; the value decisions and withdrawals a
//     resend that failed earlier left unsent are owed again by any job's
//     end after it, as nothing else would send a withdrawal;
//     failing that, a delete of the oldest load being deleted. A deleted
//     ontology's job only queues the next delete, and with none left the
//     ontology lets go of its database, unless a load whose delete failed
//     is still in it.
func (s *mysqlDB) FinishFoundryGraphJob(ctx context.Context, jobID, workerID string, outcome model.FoundryGraphJobOutcome) (model.FoundryGraphJobFinish, error) {
	switch {
	case len(outcome.HeldSets) > 0 && (outcome.RetryAt != nil || outcome.Status != model.FoundryGraphJobBudgetExhausted):
		return "", fmt.Errorf("foundry graph job outcome %q holds sets back, which only a budget stop does", outcome.Status)
	case outcome.GraphUntouched && (outcome.RetryAt != nil || outcome.IngestDone || outcome.Status != model.FoundryGraphJobFailed):
		return "", fmt.Errorf("foundry graph job outcome %q is untouched, which only a failure before Ingest is", outcome.Status)
	case outcome.AwaitsAllowance && (outcome.RetryAt != nil || outcome.Status == model.FoundryGraphJobFailed):
		return "", fmt.Errorf("foundry graph job outcome %q awaits the allowance, which neither a retry nor a failure does", outcome.Status)
	case outcome.Continuable && (outcome.RetryAt != nil || outcome.Status != model.FoundryGraphJobFailed):
		return "", fmt.Errorf("foundry graph job outcome %q is continuable, which only a failure is", outcome.Status)
	case outcome.RetryAt != nil:
	case outcome.Uncounted:
		return "", fmt.Errorf("foundry graph job outcome %q is uncounted but not a retry", outcome.Status)
	case outcome.Status != model.FoundryGraphJobSucceeded && outcome.Status != model.FoundryGraphJobBudgetExhausted &&
		outcome.Status != model.FoundryGraphJobFailed:
		return "", fmt.Errorf("foundry graph job outcome %q is neither a retry nor terminal", outcome.Status)
	case outcome.Next.ExtractID == "" || outcome.Next.DeleteID == "" || outcome.Next.RetainLoads < 1:
		return "", fmt.Errorf("an ended foundry graph job needs the next jobs' ids and how many loads to keep")
	}
	if s.root == nil {
		return "", fmt.Errorf("foundry graph job finish requires a root database connection")
	}
	var workspaceID, ontologyID string
	if err := s.db.QueryRowContext(ctx, `SELECT workspace_id, ontology_id FROM foundry_load_jobs WHERE id=?`, jobID).
		Scan(&workspaceID, &ontologyID); err != nil {
		if err == sql.ErrNoRows {
			return "", ErrNotFound
		}
		return "", err
	}
	var finish model.FoundryGraphJobFinish
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		o, err := tx.lockFoundryOntology(ctx, workspaceID, ontologyID)
		if err != nil {
			return err
		}
		job, err := scanFoundryGraphJob(tx.db.QueryRowContext(ctx, "SELECT "+foundryGraphJobColumns+
			" FROM foundry_load_jobs"+ownedFoundryGraphJob+" FOR UPDATE", jobID, workerID))
		if err != nil {
			return err
		}
		if job.Kind == model.FoundryGraphJobDelete && outcome.Status == model.FoundryGraphJobBudgetExhausted {
			return fmt.Errorf("foundry graph job %s deletes a load; it spends no budget", jobID)
		}
		if outcome.GraphUntouched && job.Kind != model.FoundryGraphJobReload {
			return fmt.Errorf("foundry graph job %s is a %s; only a reload ends untouched", jobID, job.Kind)
		}
		// An Extract (its sweep, its value decisions) or an apply's diff may
		// have changed reviews past the documents it recorded: the load's
		// review cards are owed a full pass.
		if outcome.ReindexReviews && job.Kind != model.FoundryGraphJobDelete {
			if err := tx.requestFoundryReviewPass(ctx, o.ID, job.LoadID); err != nil {
				return err
			}
		}
		p := outcome.Progress
		attempt := `error=NULLIF(?, ''), report=COALESCE(CAST(? AS JSON), report), chunks_done=?, documents_done=?,
  documents_total=?, indexes_pending_since=?, lease_owner=NULL, lease_until=NULL`
		var indexesPendingSince any
		if outcome.IndexesPendingSince != nil {
			indexesPendingSince = outcome.IndexesPendingSince.UTC()
		}
		attemptArgs := []any{outcome.Error, nullJSON(outcome.Report), p.ChunksDone, p.DocumentsDone, p.DocumentsTotal,
			indexesPendingSince}
		if outcome.RetryAt != nil {
			finish = model.FoundryGraphJobRetried
			// A retry resumes where the tables are.
			phase := job.Phase
			if outcome.IngestDone && (job.Kind == model.FoundryGraphJobLoad || job.Kind == model.FoundryGraphJobApply ||
				job.Kind == model.FoundryGraphJobReload) {
				phase = model.FoundryGraphJobDocuments
			}
			givenBack := 0
			if outcome.Uncounted {
				givenBack = 1
			}
			_, err := tx.db.ExecContext(ctx, `UPDATE foundry_load_jobs SET status='queued', next_attempt_at=?, phase=?,
  attempts=GREATEST(attempts-?, 0), `+attempt+` WHERE id=?`,
				append(append([]any{outcome.RetryAt.UTC(), string(phase), givenBack}, attemptArgs...), jobID)...)
			return err
		}
		// A value decision, or one taken back, or a withdraw, that an
		// earlier resend failed to send the current load waits again from
		// here, so what this job's end queues sends the load its list
		// (carryFoundryValues) and the withdraw's document
		// (carryFoundryReleases). Before this job's own end is recorded: a
		// resend that failed just now marks them afresh, and so is never
		// followed by another.
		if o.CurrentLoadID != nil {
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_load_decisions SET applied_reason=NULL
WHERE load_id=? AND (kind='prop' AND applied_status IN ('pending', 'carried', 'removed') OR kind='withdraw' AND applied_status='pending')
  AND applied_reason=?`,
				*o.CurrentLoadID, model.FoundryReleaseJobFailed); err != nil {
				return err
			}
		}
		// What this attempt ended with, which the job's row read before it lacks.
		if outcome.Error != "" {
			job.Error = &outcome.Error
		}
		replacedID, err := tx.endFoundryLoadWork(ctx, o, job, outcome)
		if err != nil {
			return err
		}
		// A resend sends only what its load holds: uploads that came during
		// it are the owed extract's, queued below.
		if outcome.Status == model.FoundryGraphJobSucceeded && job.Kind != model.FoundryGraphJobDelete &&
			job.Kind != model.FoundryGraphJobResend && o.CurrentLoadID != nil && *o.CurrentLoadID == job.LoadID {
			unrecorded, err := tx.countUnrecordedFoundryDocuments(ctx, job.LoadID)
			if err != nil {
				return err
			}
			if unrecorded > 0 {
				// Not a failure: the next attempt starts afresh on the documents.
				finish = model.FoundryGraphJobMerged
				_, err := tx.db.ExecContext(ctx, `UPDATE foundry_load_jobs SET status='queued', next_attempt_at=NOW(6), attempts=0,
  phase='documents', `+attempt+` WHERE id=?`, append(attemptArgs, jobID)...)
				return err
			}
		}
		finish = model.FoundryGraphJobEnded
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_load_jobs SET status=?, awaits_allowance=?, active_key=NULL, finished_at=NOW(6), `+
			attempt+` WHERE id=?`, append(append([]any{string(outcome.Status), outcome.AwaitsAllowance}, attemptArgs...), jobID)...); err != nil {
			return err
		}
		if outcome.Continuable && job.Kind == model.FoundryGraphJobLoad {
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_load_jobs
SET report=JSON_SET(COALESCE(report, JSON_OBJECT()), '$.continuable', CAST('true' AS JSON)) WHERE id=?`, jobID); err != nil {
				return err
			}
		}
		// An apply that left the load's tables behind hands the refresh to a full
		// load, while the load it was for is still current; that load's own end
		// then queues what follows. Not while the version maps a table no longer
		// synced: the full load would fail for good as the apply did, naming
		// it, and the current load serves on with the apply's error saying why.
		if job.Kind == model.FoundryGraphJobApply && outcome.Status == model.FoundryGraphJobFailed && !outcome.IngestDone &&
			o.DeletedAt == nil && o.CurrentLoadID != nil && *o.CurrentLoadID == job.LoadID {
			if outcome.Next.RefreshID == "" {
				return fmt.Errorf("an apply that ends failed needs the full refresh's id")
			}
			missing, err := tx.missingFoundryMappedTables(ctx, o.ID)
			if err != nil {
				return err
			}
			if len(missing) == 0 {
				return tx.queueFullFoundryRefresh(ctx, o, job.VersionID, &model.FoundryGraphJob{ID: outcome.Next.RefreshID})
			}
		}
		// So does a reload that may have written part of its selection: one
		// that sent the engine an Ingest, whatever the auto-refresh setting
		// (the load may be half new). One that ended untouched left the load
		// as it was. The refresh's client token names the reload, so the
		// subgraph's status finds it (FoundryReloadRefreshToken).
		if job.Kind == model.FoundryGraphJobReload && outcome.Status == model.FoundryGraphJobFailed && !outcome.IngestDone &&
			!outcome.GraphUntouched && o.DeletedAt == nil && o.CurrentLoadID != nil && *o.CurrentLoadID == job.LoadID {
			if outcome.Next.RefreshID == "" {
				return fmt.Errorf("a reload that ends failed needs the full refresh's id")
			}
			token := model.FoundryReloadRefreshToken(job.ID)
			return tx.queueFullFoundryRefresh(ctx, o, job.VersionID, &model.FoundryGraphJob{ID: outcome.Next.RefreshID, ClientToken: &token})
		}
		if job.Kind == model.FoundryGraphJobApply && outcome.Status == model.FoundryGraphJobSucceeded && outcome.IngestDone &&
			o.DeletedAt == nil && o.CurrentLoadID != nil && *o.CurrentLoadID == job.LoadID && !outcome.Next.RebuildBefore.IsZero() {
			rebuilt, err := tx.queueFoundryRebuild(ctx, o, job, outcome.Next)
			if err != nil || rebuilt {
				return err
			}
		}
		// A resend that failed leaves its load owing only the aliases it
		// never read (failFoundryResends): queued for them alone, a failure
		// would follow itself.
		unread := job.Kind != model.FoundryGraphJobResend || outcome.Status == model.FoundryGraphJobSucceeded ||
			o.CurrentLoadID == nil || *o.CurrentLoadID != job.LoadID
		return tx.queueAfterFoundryGraphJob(ctx, o, outcome.Next, unread, replacedID)
	})
	return finish, err
}

// endFoundryLoadWork records on its load what an ended job did, as outcome
// says, keeps o in step, and returns the current load it replaced, if any (a
// staged load replaces none: it waits, ready or partial, for a person). A
// load job's load leaves writing once, at its first end: a later end of the
// same job, merged meanwhile, changes nothing; its People enrichment step, if
// still preparing or queued, ends with it. That end is recorded in the audit
// log (load_ended, for whoever started the load) when the load isn't ready
// or is a refresh's. The caller holds the ontology's lock.
func (s *mysqlDB) endFoundryLoadWork(ctx context.Context, o *model.FoundryOntology, job *model.FoundryGraphJob,
	outcome model.FoundryGraphJobOutcome) (string, error) {
	// held are the sets with an allowance the job's budget stop left
	// unfinished; modelUnread says the model, not a budget, left documents
	// unread.
	status, ingestDone, held, modelUnread := outcome.Status, outcome.IngestDone, outcome.HeldSets, outcome.ModelUnread
	switch job.Kind {
	case model.FoundryGraphJobExtract:
		return "", s.completeFoundryLoad(ctx, job.LoadID, status)
	case model.FoundryGraphJobApply, model.FoundryGraphJobReload:
		// What the apply or reload brought the load's tables up to is what
		// it pinned. A reload writes no new load: no load_ready, no
		// notification, as an apply.
		if !ingestDone {
			return "", nil
		}
		if err := s.recordFoundryLoadSources(ctx, job.LoadID, job.Sources); err != nil {
			return "", err
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_loads SET applied_at=NOW(6) WHERE id=?`, job.LoadID); err != nil {
			return "", err
		}
		return "", s.completeFoundryLoad(ctx, job.LoadID, status)
	case model.FoundryGraphJobLoad:
		// No attempt comes back to a step its job left preparing or queued:
		// it ends with the job (cancelled if consent was withdrawn), so the
		// sweep deletes what an attempt wrote of it.
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_enrichments
SET status=IF(cancel_requested, 'cancelled', 'failed'), ended_at=NOW(6) WHERE load_id=? AND status IN ('preparing', 'queued')`,
			job.LoadID); err != nil {
			return "", err
		}
		load := map[model.FoundryGraphJobStatus]model.FoundryLoadStatus{
			model.FoundryGraphJobSucceeded:       model.FoundryLoadReady,
			model.FoundryGraphJobBudgetExhausted: model.FoundryLoadPartial,
			model.FoundryGraphJobFailed:          model.FoundryLoadFailed,
		}[status]
		res, err := s.db.ExecContext(ctx, `UPDATE foundry_loads SET status=?, finished_at=NOW(6) WHERE id=? AND status='writing'`,
			string(load), job.LoadID)
		if err != nil {
			return "", err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return "", err
		}
		var origin string
		var refreshes sql.NullString
		if err := s.db.QueryRowContext(ctx, `SELECT origin, refreshes_load_id FROM foundry_loads WHERE id=?`, job.LoadID).
			Scan(&origin, &refreshes); err != nil {
			return "", err
		}
		// The audit log records a load that didn't end ready, and every
		// refresh's end, which no person started.
		if load != model.FoundryLoadReady || origin == string(model.FoundryLoadByRefresh) {
			var requester string
			if job.RequestedByUserID != nil {
				requester = *job.RequestedByUserID
			}
			if err := appendSystemAudit(ctx, s.db, audit.Event{
				WorkspaceID: o.WorkspaceID, Action: audit.ActionLoadEnded,
				Actor:    audit.System{Worker: audit.WorkerGraph, OnBehalfOf: requester},
				Resource: audit.Resource{Type: audit.ResourceTypeLoad, ID: job.LoadID}, OntologyID: o.ID,
				Details: audit.Details{Fields: map[string]string{"status": string(load), "origin": origin}},
			}); err != nil {
				return "", err
			}
		}
		if o.DeletedAt != nil || load == model.FoundryLoadFailed {
			return "", nil
		}
		if err := s.recordFoundryLoadSources(ctx, job.LoadID, job.Sources); err != nil {
			return "", err
		}
		if origin == string(model.FoundryLoadStaged) {
			// A staged load waits beside the current load for a person to make
			// it current (SetCurrentFoundryLoad) or discard it. Its review cards
			// are read before then, so it is indexed now: the periodic pass asks
			// only for current loads, and one that extracted no document has no
			// row yet.
			return "", s.requestFoundryReviewPass(ctx, o.ID, job.LoadID)
		}
		replaced := o.CurrentLoadID
		refresh := origin == string(model.FoundryLoadByRefresh)
		// A refresh replaces only the load it refreshed.
		refreshesCurrent := refresh && replaced != nil && refreshes.Valid && *replaced == refreshes.String
		// A load a person started that the model left documents unread of
		// (modelUnread) is the version they asked for: it replaces the
		// current load as a ready one would, and, current, has those
		// documents read again on its own (QueueFoundryReread). One a spent
		// budget stopped waits for a person, as before.
		becomesCurrent := load == model.FoundryLoadReady || replaced == nil || load == model.FoundryLoadPartial && modelUnread && !refresh
		if load == model.FoundryLoadPartial && refreshesCurrent {
			// A partial refresh (one whose budget ran out) replaces the load it
			// refreshed once it holds what that load held: it recorded every
			// document that load recorded and that is still uploaded and of
			// its own membership. One that lost a document's replay waits for
			// a run with budget; an empty one never replaces a full one.
			var missing bool
			if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_load_extractions p
  JOIN foundry_load_documents m ON m.load_id=? AND m.document_id=p.document_id
  JOIN foundry_documents d ON d.id=p.document_id AND d.status='uploaded'
  WHERE p.load_id=? AND p.status IN ('extracted', 'duplicate', 'out_of_scope')
    AND NOT EXISTS (SELECT 1 FROM foundry_load_extractions e WHERE e.load_id=? AND e.document_id=p.document_id
                    AND e.status IN ('extracted', 'duplicate', 'out_of_scope')))`,
				job.LoadID, refreshes.String, job.LoadID).Scan(&missing); err != nil {
				return "", err
			}
			becomesCurrent = !missing
			if becomesCurrent && len(held) > 0 {
				// Nor does one drop what that load extracted of a set with an
				// allowance that it left unfinished: those documents'
				// entities, a window's trimmed pieces among them, stay until
				// a run with budget extracts what replaced them. Such a
				// refresh never becomes current, so it is deleted rather
				// than kept among the loads.
				var dropped bool
				if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_load_extractions p
  JOIN foundry_documents d ON d.id=p.document_id AND d.set_id IN (`+idPlaceholders(len(held))+`)
  WHERE p.load_id=? AND p.status IN ('extracted', 'duplicate', 'out_of_scope')
    AND NOT EXISTS (SELECT 1 FROM foundry_load_extractions e WHERE e.load_id=? AND e.document_id=p.document_id
                    AND e.status IN ('extracted', 'duplicate', 'out_of_scope')))`,
					append(toAnySlice(held), refreshes.String, job.LoadID)...).Scan(&dropped); err != nil {
					return "", err
				}
				if dropped {
					_, err := s.db.ExecContext(ctx, `UPDATE foundry_loads SET status='deleting' WHERE id=?`, job.LoadID)
					return "", err
				}
			}
		}
		if !becomesCurrent {
			return "", nil
		}
		if refresh && !refreshesCurrent {
			// Someone moved the current load meanwhile.
			_, err := s.db.ExecContext(ctx, `UPDATE foundry_loads SET status='deleting' WHERE id=?`, job.LoadID)
			return "", err
		}
		was := o.CurrentLoadID
		if err := s.makeFoundryLoadCurrent(ctx, o, job.LoadID); err != nil {
			return "", err
		}
		var replacedID string
		// A move in place the load it replaces made, or had under way, from
		// this load's version follows it (a rebuild queued before the move).
		if was != nil && *was != job.LoadID {
			if err := s.carryFoundryHealFills(ctx, o.ID, *was, job.LoadID); err != nil {
				return "", err
			}
			replacedID = *was
		}
		// A refresh that replaced a refresh deletes it now, so refreshes never crowd out a customer's loads.
		if refresh && replaced != nil {
			if _, err := s.db.ExecContext(ctx, `UPDATE foundry_loads SET status='deleting'
WHERE id=? AND origin='refresh' AND status IN ('ready', 'partial')`, *replaced); err != nil {
				return "", err
			}
		}
		return replacedID, nil
	case model.FoundryGraphJobResend:
		// One that didn't succeed leaves no approval waiting for it.
		if status != model.FoundryGraphJobSucceeded {
			return "", s.failFoundryResends(ctx, job, outcome.MoveSent)
		}
	case model.FoundryGraphJobDelete:
		if status == model.FoundryGraphJobFailed {
			_, err := s.db.ExecContext(ctx, `UPDATE foundry_loads SET status='delete_failed' WHERE id=? AND status='deleting'`, job.LoadID)
			return "", err
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_loads SET status='deleted', deleted_at=NOW(6) WHERE id=? AND status='deleting'`,
			job.LoadID); err != nil {
			return "", err
		}
		return "", s.dropFoundryLoadRows(ctx, job.LoadID)
	}
	return "", nil
}

// dropFoundryLoadRows removes what Foundry keeps of a deleted load beside
// its row: the decisions, documents, sources, access mark, resends,
// extractions and heal fills it was written with, and its move between
// versions.
func (s *mysqlDB) dropFoundryLoadRows(ctx context.Context, loadID string) error {
	for _, table := range []string{"foundry_load_decisions", "foundry_load_documents", "foundry_load_sources", "foundry_load_access",
		"foundry_load_resends", "foundry_load_extractions", "foundry_heal_fills", "foundry_load_moves"} {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE load_id=?`, loadID); err != nil {
			return err
		}
	}
	return nil
}

// queueAfterFoundryGraphJob queues what follows a job that ended, as
// FinishFoundryGraphJob says; unread is queueFoundryResend's, and replacedID
// is the current load the job just replaced. The caller holds the ontology's
// lock and no job of it is live.
func (s *mysqlDB) queueAfterFoundryGraphJob(ctx context.Context, o *model.FoundryOntology, next model.FoundryGraphNext,
	unread bool, replacedID string) error {
	if o.DeletedAt != nil {
		return s.queueNextFoundryDelete(ctx, o, next.DeleteID)
	}
	if err := s.retainFoundryLoads(ctx, o, next.RetainLoads, replacedID); err != nil {
		return err
	}
	if first, err := s.queueFoundryDeleteFirst(ctx, o, nil, next.DeleteID); err != nil || first {
		return err
	}
	if o.ExtractOwed {
		// What the current load should send joins it once a job ends, not as each document comes.
		if o.CurrentLoadID != nil {
			if err := s.snapshotFoundryLoadDocuments(ctx, *o.CurrentLoadID); err != nil {
				return err
			}
		}
		queued, err := s.queueFoundryExtract(ctx, o, &model.FoundryGraphJob{ID: next.ExtractID}, next.Budget)
		if err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_ontologies SET extract_owed=FALSE WHERE id=?`, o.ID); err != nil {
			return err
		}
		if queued {
			return nil
		}
	}
	// What the current load owes the engine again: approvals saved since it
	// copied its decisions, those a job that just ended kept waiting included.
	if queued, err := s.queueFoundryResend(ctx, o, &model.FoundryGraphJob{ID: next.ResendID}, 0, unread); err != nil || queued {
		return err
	}
	return s.queueNextFoundryDelete(ctx, o, next.DeleteID)
}

func scanFoundryGraphJob(scanner rowScanner) (*model.FoundryGraphJob, error) {
	var job model.FoundryGraphJob
	var kind, status, phase string
	var clientToken, leaseOwner, errText, report, requestedBy, sources, subgraphs, remapFrom sql.NullString
	var leaseUntil, startedAt, finishedAt, indexesPendingSince, graphTouchedAt, lastProgressAt sql.NullTime
	p, spend := &job.Progress, &job.Spend
	if err := scanner.Scan(&job.ID, &job.WorkspaceID, &job.OntologyID, &job.VersionID, &job.LoadID, &kind, &status, &phase, &clientToken,
		&leaseOwner, &leaseUntil, &job.Attempts, &job.NextAttemptAt, &errText, &report, &p.ChunksDone, &p.DocumentsDone,
		&p.DocumentsTotal, &spend.USDMicros, &spend.InputTokens, &spend.OutputTokens, &requestedBy, &job.CreatedAt, &startedAt,
		&finishedAt, &sources, &indexesPendingSince, &subgraphs, &remapFrom, &graphTouchedAt, &lastProgressAt,
		&job.AwaitsAllowance, &job.Continuable,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if lastProgressAt.Valid {
		job.LastProgressAt = &lastProgressAt.Time
	}
	job.Kind, job.Status, job.Phase = model.FoundryGraphJobKind(kind), model.FoundryGraphJobStatus(status), model.FoundryGraphJobPhase(phase)
	if report.Valid {
		job.Report = json.RawMessage(report.String)
	}
	if sources.Valid {
		if err := json.Unmarshal([]byte(sources.String), &job.Sources); err != nil {
			return nil, fmt.Errorf("decode load job %s sources: %w", job.ID, err)
		}
	}
	if (job.Kind == model.FoundryGraphJobReload) != subgraphs.Valid {
		return nil, fmt.Errorf("foundry graph job %s is a %s with subgraphs=%t", job.ID, kind, subgraphs.Valid)
	}
	if subgraphs.Valid {
		var names []string
		if err := json.Unmarshal([]byte(subgraphs.String), &names); err != nil {
			return nil, fmt.Errorf("decode reload job %s subgraphs: %w", job.ID, err)
		}
		var from *string
		if remapFrom.Valid {
			from = &remapFrom.String
		}
		reload, err := model.NewFoundryReload(names, from)
		if err != nil {
			return nil, fmt.Errorf("reload job %s: %w", job.ID, err)
		}
		job.Reload = &reload
	}
	for _, f := range []struct {
		src sql.NullString
		dst **string
	}{{clientToken, &job.ClientToken}, {leaseOwner, &job.LeaseOwner}, {errText, &job.Error}, {requestedBy, &job.RequestedByUserID}} {
		if f.src.Valid {
			*f.dst = &f.src.String
		}
	}
	for _, f := range []struct {
		src sql.NullTime
		dst **time.Time
	}{{leaseUntil, &job.LeaseUntil}, {startedAt, &job.StartedAt}, {finishedAt, &job.FinishedAt},
		{indexesPendingSince, &job.IndexesPendingSince}, {graphTouchedAt, &job.GraphTouchedAt}} {
		if f.src.Valid {
			*f.dst = &f.src.Time
		}
	}
	return &job, nil
}

// queueFoundryRebuild queues a full refresh load (next.RefreshID) of the
// load an apply just brought up to date, when that load was built before
// next.RebuildBefore. The rebuild reads the snapshots the apply pinned, so
// what it holds unlike the applied load is drift, not newer data. It reports
// whether it queued one. The caller holds the ontology's lock.
func (s *mysqlDB) queueFoundryRebuild(ctx context.Context, o *model.FoundryOntology, apply *model.FoundryGraphJob,
	next model.FoundryGraphNext) (bool, error) {
	var finished sql.NullTime
	if err := s.db.QueryRowContext(ctx, `SELECT finished_at FROM foundry_loads WHERE id=?`, apply.LoadID).Scan(&finished); err != nil {
		return false, err
	}
	if !finished.Valid || !finished.Time.Before(next.RebuildBefore) {
		return false, nil
	}
	if next.RefreshID == "" {
		return false, fmt.Errorf("a rebuild needs the full refresh's id")
	}
	if err := s.queueFullFoundryRefresh(ctx, o, apply.VersionID, &model.FoundryGraphJob{ID: next.RefreshID}); err != nil {
		return false, err
	}
	if len(apply.Sources) == 0 {
		return true, nil
	}
	pins, err := json.Marshal(apply.Sources)
	if err != nil {
		return false, err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE foundry_load_jobs SET sources=CAST(? AS JSON) WHERE id=?`, string(pins), next.RefreshID)
	return true, err
}

// recordFoundryLoadSources sets the snapshot of each table the load holds to
// those of sources, the snapshots a job of it pinned; a table not among them
// is no longer the load's. A job that pinned nothing (one before pins, or a
// load of documents only) leaves them as they are.
func (s *mysqlDB) recordFoundryLoadSources(ctx context.Context, loadID string, sources []model.FoundryLoadSource) error {
	if len(sources) == 0 {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM foundry_load_sources WHERE load_id=?`, loadID); err != nil {
		return err
	}
	rows := make([]string, 0, len(sources))
	args := make([]any, 0, 8*len(sources))
	for _, src := range sources {
		var syncedAt sql.NullTime
		if !src.SyncedAt.IsZero() {
			syncedAt = sql.NullTime{Time: src.SyncedAt.UTC(), Valid: true}
		}
		rows = append(rows, "(?, ?, ?, ?, ?, ?, ?, CAST(? AS JSON))")
		args = append(args, loadID, src.ConnectorID, src.Table, src.S3Key, src.SyncID, src.ChangeSeq, syncedAt, coverageJSON(src.S3Key, src.Coverage))
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_load_sources (load_id, connector_id, table_name, s3_key, sync_id, change_seq, synced_at, coverage)
VALUES `+strings.Join(rows, ", "), args...)
	return err
}

// ListFoundryLoadSources returns the snapshot of each table the loads hold,
// by load, each load's by connector and table.
func (s *mysqlDB) ListFoundryLoadSources(ctx context.Context, loadIDs []string) (map[string][]model.FoundryLoadSource, error) {
	out := make(map[string][]model.FoundryLoadSource, len(loadIDs))
	if len(loadIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT load_id, connector_id, table_name, s3_key, sync_id, change_seq, synced_at, coverage
FROM foundry_load_sources WHERE load_id IN (`+idPlaceholders(len(loadIDs))+`) ORDER BY load_id, connector_id, table_name`,
		toAnySlice(loadIDs)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var loadID string
		var src model.FoundryLoadSource
		var syncedAt sql.NullTime
		var coverage sql.NullString
		if err := rows.Scan(&loadID, &src.ConnectorID, &src.Table, &src.S3Key, &src.SyncID, &src.ChangeSeq, &syncedAt, &coverage); err != nil {
			return nil, err
		}
		src.SyncedAt, src.Coverage = syncedAt.Time, coverageOf(coverage, src.S3Key)
		out[loadID] = append(out[loadID], src)
	}
	return out, rows.Err()
}

// wakeFoundryGraphJob makes a job parked on its enrichment step due now. A
// job that is not parked (running, or past provisioning) is left alone: an
// attempt running it parks after reading the step whole. The caller holds
// the ontology's lock.
func (s *mysqlDB) wakeFoundryGraphJob(ctx context.Context, jobID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_load_jobs SET next_attempt_at=NOW(6)
WHERE id=? AND status='queued' AND phase='provisioning'`, jobID)
	return err
}

// ParkFoundryGraphJob ends workerID's attempt of a load job waiting for its
// enrichment step as an uncounted retry at until, at provisioning. A park is
// no failure, so an earlier attempt's error goes with it. Under the
// ontology's lock, which the step's end takes to wake the job, it reads the
// step: one that ended meanwhile makes the job due now (due), so no wake is
// lost. ErrNotFound means the attempt lost its lease.
func (s *mysqlDB) ParkFoundryGraphJob(ctx context.Context, jobID, workerID string, until time.Time) (due bool, err error) {
	var workspaceID, ontologyID string
	if err := s.db.QueryRowContext(ctx, `SELECT workspace_id, ontology_id FROM foundry_load_jobs WHERE id=?`, jobID).
		Scan(&workspaceID, &ontologyID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrNotFound
		}
		return false, err
	}
	err = s.withTx(ctx, func(tx *mysqlDB) error {
		if _, err := tx.lockFoundryOntology(ctx, workspaceID, ontologyID); err != nil {
			return err
		}
		job, err := scanFoundryGraphJob(tx.db.QueryRowContext(ctx, "SELECT "+foundryGraphJobColumns+
			" FROM foundry_load_jobs"+ownedFoundryGraphJob+" FOR UPDATE", jobID, workerID))
		if err != nil {
			return err
		}
		if job.Kind != model.FoundryGraphJobLoad || job.Phase != model.FoundryGraphJobProvisioning {
			return fmt.Errorf("foundry graph job %s is a %s at %s; only a load at provisioning parks", jobID, job.Kind, job.Phase)
		}
		var status string
		if err := tx.db.QueryRowContext(ctx, `SELECT status FROM foundry_load_enrichments WHERE load_id=? FOR UPDATE`, job.LoadID).
			Scan(&status); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("foundry graph job %s has no enrichment step to wait for", jobID)
			}
			return err
		}
		due = model.FoundryEnrichmentStatus(status).Ended()
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_load_jobs
SET status='queued', next_attempt_at=IF(?, NOW(6), ?), attempts=GREATEST(attempts-1, 0), error=NULL, lease_owner=NULL,
  lease_until=NULL
WHERE id=?`, due, until.UTC(), jobID)
		return err
	})
	return due, err
}
