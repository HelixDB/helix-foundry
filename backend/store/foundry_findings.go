package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Decision discovery (migration 20261228000000, backend/findings): the
// findings worker measures an ontology's current load in the background and
// publishes insights, changes, decisions, leads and emerging patterns.
//
// An ontology is owed a run (foundry_finding_owed, one row an ontology) as a
// load becomes current (makeFoundryLoadCurrent), after an in-place Extract,
// Apply or Resend (FinishFoundryGraphJob), when a run ends, and when a hunt
// goal is made or edited. A claim takes one due row SKIP LOCKED and leases it
// to a worker: due_at then is the lease's end, so an owe during the run, which
// lowers due_at, is told from one before it, and the run's end keeps what was
// owed. At most one run is running an ontology and a workspace. A run's writes
// (measures, series, hypotheses, candidates, the publish) each lock the run's
// row and refuse with ErrStale once the run is no longer running under its
// worker: an enrichment purge takes the lease over and deletes what the run
// measured, so a run in flight can never write it back.
//
// Locks are taken in one order, ontology, then owed row, then run row, then
// the rest, so the purge, a claim, a finish and a publish never wait on each
// other in a circle.

const (
	// foundryFindingFullEvery is how often an active ontology is measured.
	foundryFindingFullEvery = 24 * time.Hour
	// foundryFindingFirstDelay is how long after a load becomes current its
	// run is due, at least 15 minutes after the ontology was made.
	foundryFindingFirstDelay = 2 * time.Minute
	foundryFindingFirstAge   = 15 * time.Minute
	// foundryFindingRecheckDelay debounces an in-place write's recheck.
	foundryFindingRecheckDelay = 30 * time.Minute
	// foundryFindingDeferred is how long a run waits behind a boost or a graph job.
	foundryFindingDeferred = 15 * time.Minute
	// foundryFindingPaused and foundryFindingOff are how long an ontology with
	// nothing servable, or whose workspace switched findings off, waits.
	foundryFindingPaused = time.Hour
	foundryFindingOff    = 24 * time.Hour
	// foundryFindingViewedFor is how long a person's look keeps an ontology active.
	foundryFindingViewedFor = 14 * 24 * time.Hour
	// foundryFindingViewedEvery is how often a look is recorded.
	foundryFindingViewedEvery = time.Hour
	// foundryFindingClaimRows is how many due rows one claim reads.
	foundryFindingClaimRows = 10
	// FoundryFindingRunsKept is how many runs an ontology keeps.
	FoundryFindingRunsKept = 50
)

// foundryFindingWindowed are the families whose reads move with the date even
// when the load does not: windows, spans and series.
const foundryFindingWindowed = `'trend', 'segment_trend', 'cycle_time', 'long_trend', 'cohort'`

// oweFoundryFindings owes the ontology a run of reason, due delay from now
// (never before notBefore, zero for any time), in the caller's transaction:
// the widest reason owed and the earliest due win. While a worker holds the
// ontology's lease what is owed waits in next_reason and next_due_at, which
// the run's end makes the owed run, so an owe during a run is never lost
// whatever its delay.
func (s *mysqlDB) oweFoundryFindings(ctx context.Context, workspaceID, ontologyID string, reason model.FoundryFindingsReason, delay time.Duration, notBefore time.Time) error {
	if notBefore.IsZero() {
		notBefore = time.Unix(0, 0).UTC()
	}
	const widest = `IF(%[1]s IS NULL OR FIELD(VALUES(reason), 'recheck', 'hunt', 'manual', 'full') > FIELD(%[1]s, 'recheck', 'hunt', 'manual', 'full'), VALUES(reason), %[1]s)`
	// Assigned left to right: the lease is read as it was, and reason and
	// due_at keep their values while it holds.
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_finding_owed (ontology_id, workspace_id, reason, due_at)
VALUES (?, ?, ?, GREATEST(NOW(6) + INTERVAL ? MICROSECOND, ?))
ON DUPLICATE KEY UPDATE
  next_reason=IF(lease_until > NOW(6), `+fmt.Sprintf(widest, "next_reason")+`, next_reason),
  next_due_at=IF(lease_until > NOW(6), LEAST(COALESCE(next_due_at, VALUES(due_at)), VALUES(due_at)), next_due_at),
  reason=IF(lease_until > NOW(6), reason, `+fmt.Sprintf(widest, "reason")+`),
  due_at=IF(lease_until > NOW(6), due_at, LEAST(due_at, VALUES(due_at)))`,
		ontologyID, workspaceID, string(reason), delay.Microseconds(), notBefore.UTC())
	if err != nil {
		return fmt.Errorf("owe findings: %w", err)
	}
	return nil
}

// oweFoundryFindingsLoad is the run a load becoming current owes: due 2
// minutes on and 15 minutes after the ontology was made, and the criteria pass
// of the hunts whose last pass is over a day old.
func (s *mysqlDB) oweFoundryFindingsLoad(ctx context.Context, o *model.FoundryOntology) error {
	if err := s.oweFoundryFindings(ctx, o.WorkspaceID, o.ID, model.FoundryFindingsFull, foundryFindingFirstDelay, o.CreatedAt.Add(foundryFindingFirstAge)); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_goals g LEFT JOIN foundry_finding_runs r ON r.id=g.last_hunt_run_id
SET g.h1_due_at=NOW(6)
WHERE g.ontology_id=? AND g.status='active' AND g.kind='hunt' AND (g.h1_due_at IS NULL OR g.h1_due_at > NOW(6))
  AND (r.finished_at IS NULL OR r.finished_at < NOW(6) - INTERVAL 24 HOUR)`, o.ID)
	return err
}

// foundryLoadRev is the rev of a load: when its newest graph job that wrote
// it ended, in microseconds since the epoch (0 if none).
func (s *mysqlDB) foundryLoadRev(ctx context.Context, loadID string) (uint64, error) {
	var rev sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT TIMESTAMPDIFF(MICROSECOND, '1970-01-01', MAX(finished_at)) FROM foundry_load_jobs
WHERE load_id=? AND kind<>'delete' AND status IN ('succeeded', 'budget_exhausted')`, loadID).Scan(&rev); err != nil {
		return 0, fmt.Errorf("read the rev of load %s: %w", loadID, err)
	}
	if !rev.Valid || rev.Int64 < 0 {
		return 0, nil
	}
	return uint64(rev.Int64), nil
}

// FoundryLoadState is where the live ontology's current load stands: its id,
// version, rev, and whether a graph job or an enrichment write is live on it.
// ErrNotFound when there is no current load. The worker reads it before and
// after each call: a changed rev or a write live at either makes the call's
// measures Overlapped.
func (s *mysqlDB) FoundryLoadState(ctx context.Context, ontologyID string) (model.FoundryFindingsLoadState, error) {
	var st model.FoundryFindingsLoadState
	err := s.db.QueryRowContext(ctx, `SELECT l.id, l.version_id,
  EXISTS (SELECT 1 FROM foundry_load_jobs j WHERE j.ontology_id=o.id AND j.active_key IS NOT NULL AND j.load_id=l.id AND j.kind<>'delete')
  OR EXISTS (SELECT 1 FROM foundry_load_enrichments e WHERE e.load_id=l.id AND e.status='running')
FROM foundry_ontologies o JOIN foundry_loads l ON l.id=o.current_load_id AND l.ontology_id=o.id
WHERE o.id=? AND o.deleted_at IS NULL`, ontologyID).Scan(&st.LoadID, &st.VersionID, &st.Writing)
	if errors.Is(err, sql.ErrNoRows) {
		return st, ErrNotFound
	}
	if err != nil {
		return st, fmt.Errorf("read the current load state: %w", err)
	}
	st.Rev, err = s.foundryLoadRev(ctx, st.LoadID)
	return st, err
}

// FoundryDatabaseBoosted reports whether work of people holds the ontology's
// database: a graph job, a question or a revision running under a lease, each
// of which takes a rate-limit boost. Findings never take one, and defer while
// another does.
func (s *mysqlDB) FoundryDatabaseBoosted(ctx context.Context, ontologyID string) (bool, error) {
	var boosted bool
	err := s.db.QueryRowContext(ctx, `SELECT
  EXISTS (SELECT 1 FROM foundry_load_jobs WHERE ontology_id=? AND status='running' AND lease_until > NOW(6))
  OR EXISTS (SELECT 1 FROM foundry_questions WHERE ontology_id=? AND status='running' AND lease_until > NOW(6))
  OR EXISTS (SELECT 1 FROM foundry_ontology_generations WHERE ontology_id=? AND status='running' AND lease_until > NOW(6)
    AND JSON_EXTRACT(input, '$.revise') IS NOT NULL)`, ontologyID, ontologyID, ontologyID).Scan(&boosted)
	if err != nil {
		return false, fmt.Errorf("read whether the database is boosted: %w", err)
	}
	return boosted, nil
}

// ClaimFoundryFindingRun claims one ontology owed a run for workerID, for
// lease, starting run runID on its current load: the earliest due of
// foundryFindingClaimRows rows no one holds (SKIP LOCKED, never one held by an
// enrichment purge), checked with plain reads. A deleted workspace or ontology
// loses its row; an ontology with no servable load waits an hour, one whose
// workspace switched findings off a day, and one with a graph job live or work
// of people holding its database 15 minutes, none of them a run. A run whose
// lease had lapsed on the ontology is failed first. A row whose ontology or
// workspace already has a run running is left for later. The claim narrows the
// row's reason to recheck and sets its due time to the lease's end, so what is
// owed during the run is what remains owed after it. Nil when none is due.
func (s *mysqlDB) ClaimFoundryFindingRun(ctx context.Context, workerID, runID string, lease time.Duration) (*model.FoundryFindingsClaim, error) {
	if s.root == nil {
		return nil, fmt.Errorf("findings claim requires a root database connection")
	}
	var claim *model.FoundryFindingsClaim
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		rows, err := tx.db.QueryContext(ctx, `SELECT ontology_id, workspace_id, reason, next_reason, `+"`cursor`"+`, viewed_at FROM foundry_finding_owed
WHERE due_at <= NOW(6) AND held IS NULL AND (lease_until IS NULL OR lease_until <= NOW(6))
ORDER BY due_at LIMIT ? FOR UPDATE SKIP LOCKED`, foundryFindingClaimRows)
		if err != nil {
			return err
		}
		type due struct {
			ontologyID, workspaceID string
			reason                  model.FoundryFindingsReason
			nextReason              sql.NullString
			cursor                  sql.NullString
			viewedAt                sql.NullTime
		}
		owed, err := scanAll(rows, func(r rowScanner) (due, error) {
			var d due
			return d, r.Scan(&d.ontologyID, &d.workspaceID, &d.reason, &d.nextReason, &d.cursor, &d.viewedAt)
		})
		if err != nil {
			return err
		}
		wait := func(d due, delay time.Duration) error {
			_, err := tx.db.ExecContext(ctx, `UPDATE foundry_finding_owed SET due_at=NOW(6) + INTERVAL ? MICROSECOND WHERE ontology_id=?`, delay.Microseconds(), d.ontologyID)
			return err
		}
		for _, d := range owed {
			deleting, err := tx.workspaces.Deleting(ctx, tx.db, d.workspaceID)
			if deleting || errors.Is(err, ErrNotFound) {
				if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_finding_owed WHERE ontology_id=?`, d.ontologyID); err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return err
			}
			var loadID, versionID, status sql.NullString
			err = tx.db.QueryRowContext(ctx, `SELECT o.current_load_id, l.version_id, l.status FROM foundry_ontologies o
LEFT JOIN foundry_loads l ON l.id=o.current_load_id WHERE o.id=? AND o.deleted_at IS NULL`, d.ontologyID).Scan(&loadID, &versionID, &status)
			if errors.Is(err, sql.ErrNoRows) {
				if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_finding_owed WHERE ontology_id=?`, d.ontologyID); err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return err
			}
			if !loadID.Valid || (status.String != "ready" && status.String != "partial") {
				if err := wait(d, foundryFindingPaused); err != nil {
					return err
				}
				continue
			}
			var off bool
			if err := tx.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_findings_settings WHERE workspace_id=? AND NOT enabled)`, d.workspaceID).Scan(&off); err != nil {
				return err
			}
			if off {
				if err := wait(d, foundryFindingOff); err != nil {
					return err
				}
				continue
			}
			var busy bool
			if err := tx.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_load_jobs WHERE ontology_id=? AND active_key IS NOT NULL)`, d.ontologyID).Scan(&busy); err != nil {
				return err
			}
			if !busy {
				if busy, err = tx.FoundryDatabaseBoosted(ctx, d.ontologyID); err != nil {
					return err
				}
			}
			if busy {
				if err := wait(d, foundryFindingDeferred); err != nil {
					return err
				}
				continue
			}
			rev, err := tx.foundryLoadRev(ctx, loadID.String)
			if err != nil {
				return err
			}
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_finding_runs SET status='stale', active_key=NULL, lease_owner=NULL, lease_until=NULL, finished_at=NOW(6),
  error='the run lapsed'
WHERE ontology_id=? AND active_key IS NOT NULL AND lease_until <= NOW(6)`, d.ontologyID); err != nil {
				return fmt.Errorf("end a lapsed findings run: %w", err)
			}
			_, err = tx.db.ExecContext(ctx, `INSERT INTO foundry_finding_runs (id, workspace_id, ontology_id, load_id, load_rev, version_id, asked_on, reason,
  status, active_key, lease_owner, lease_until)
VALUES (?, ?, ?, ?, ?, ?, UTC_DATE(), ?, 'running', 1, ?, NOW(6) + INTERVAL ? MICROSECOND)`,
				runID, d.workspaceID, d.ontologyID, loadID.String, rev, versionID.String, string(d.reason), workerID, lease.Microseconds())
			if isDuplicateKey(err) {
				continue
			}
			if err != nil {
				return fmt.Errorf("start findings run: %w", err)
			}
			// What a lapsed run's successors were owed joins this run's reason.
			if d.nextReason.Valid && model.FoundryFindingsReason(d.nextReason.String).Width() > d.reason.Width() {
				d.reason = model.FoundryFindingsReason(d.nextReason.String)
			}
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_finding_owed SET lease_owner=?, lease_until=NOW(6) + INTERVAL ? MICROSECOND,
  reason=?, next_reason=NULL, next_due_at=NULL, `+"`cursor`"+`=NULL WHERE ontology_id=?`,
				workerID, lease.Microseconds(), string(d.reason), d.ontologyID); err != nil {
				return err
			}
			run, err := scanFoundryFindingRun(tx.db.QueryRowContext(ctx, `SELECT `+foundryFindingRunColumns+` FROM foundry_finding_runs WHERE id=?`, runID))
			if err != nil {
				return err
			}
			claim = &model.FoundryFindingsClaim{Run: *run, Reason: d.reason, Cursor: d.cursor.String, ViewedAt: timePtr(d.viewedAt)}
			return nil
		}
		return nil
	})
	return claim, err
}

const foundryFindingRunColumns = `id, workspace_id, ontology_id, load_id, load_rev, version_id, asked_on, reason, status, agent, agent_reason,
  counts, coverage, helix_requests, usd_micros, error, started_at, finished_at`

func scanFoundryFindingRun(row rowScanner) (*model.FoundryFindingsRun, error) {
	var r model.FoundryFindingsRun
	var agent, agentReason, errText sql.NullString
	var counts, coverage []byte
	var finished sql.NullTime
	if err := row.Scan(&r.ID, &r.WorkspaceID, &r.OntologyID, &r.LoadID, &r.LoadRev, &r.VersionID, &r.AskedOn, &r.Reason, &r.Status, &agent, &agentReason,
		&counts, &coverage, &r.HelixRequests, &r.USDMicros, &errText, &r.StartedAt, &finished); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if agent.Valid {
		a := model.FoundryFindingsAgent(agent.String)
		r.Agent = &a
	}
	r.AgentReason, r.Error, r.Counts, r.Coverage, r.FinishedAt = agentReason.String, errText.String, counts, coverage, timePtr(finished)
	return &r, nil
}

// GetFoundryFindingRun is a run by id: ErrNotFound for none.
func (s *mysqlDB) GetFoundryFindingRun(ctx context.Context, ontologyID, runID string) (*model.FoundryFindingsRun, error) {
	return scanFoundryFindingRun(s.db.QueryRowContext(ctx, `SELECT `+foundryFindingRunColumns+` FROM foundry_finding_runs WHERE ontology_id=? AND id=?`, ontologyID, runID))
}

// GetLatestFoundryFindingRun is an ontology's newest run, of any status:
// ErrNotFound for none.
func (s *mysqlDB) GetLatestFoundryFindingRun(ctx context.Context, ontologyID string) (*model.FoundryFindingsRun, error) {
	return scanFoundryFindingRun(s.db.QueryRowContext(ctx, `SELECT `+foundryFindingRunColumns+` FROM foundry_finding_runs
WHERE ontology_id=? ORDER BY started_at DESC, id DESC LIMIT 1`, ontologyID))
}

// lockFoundryFindingRun locks run runID while workerID holds it running and
// returns its ontology; ErrStale once it does not (it ended, its lease was
// taken, or it was deleted with its ontology).
func (s *mysqlDB) lockFoundryFindingRun(ctx context.Context, workerID, runID string) (ontologyID string, err error) {
	var status string
	var owner sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT ontology_id, status, lease_owner FROM foundry_finding_runs WHERE id=? FOR UPDATE`, runID).Scan(&ontologyID, &status, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrStale
	}
	if err != nil {
		return "", fmt.Errorf("lock findings run: %w", err)
	}
	if status != string(model.FoundryFindingsRunning) || owner.String != workerID {
		return "", ErrStale
	}
	return ontologyID, nil
}

// withFoundryFindingRun runs fn in a transaction that holds run runID while
// workerID has it running: ErrStale otherwise. With current, the run's load
// must still be the live ontology's current one (ErrStale otherwise); the
// ontology's row is then read FOR SHARE first, so a load being made current
// is seen whole.
func (s *mysqlDB) withFoundryFindingRun(ctx context.Context, workerID, runID string, current bool, fn func(tx *mysqlDB, run *model.FoundryFindingsRun) error) error {
	run, err := scanFoundryFindingRun(s.db.QueryRowContext(ctx, `SELECT `+foundryFindingRunColumns+` FROM foundry_finding_runs WHERE id=?`, runID))
	if errors.Is(err, ErrNotFound) {
		return ErrStale
	}
	if err != nil {
		return err
	}
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if current {
			var loadID sql.NullString
			err := tx.db.QueryRowContext(ctx, `SELECT current_load_id FROM foundry_ontologies WHERE id=? AND deleted_at IS NULL FOR SHARE`, run.OntologyID).Scan(&loadID)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && loadID.String != run.LoadID) {
				return ErrStale
			}
			if err != nil {
				return err
			}
		}
		if _, err := tx.lockFoundryFindingRun(ctx, workerID, runID); err != nil {
			return err
		}
		return fn(tx, run)
	})
}

// RenewFoundryFindingRun extends workerID's lease of run runID to lease from
// now, and its ontology's claim with it, and records the Helix requests the run
// has made so far (what the workspace's day counts even if the run never ends);
// ErrStale once the run is no longer running under workerID.
func (s *mysqlDB) RenewFoundryFindingRun(ctx context.Context, workerID, runID string, lease time.Duration, helixRequests uint32) error {
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		var ontologyID string
		if err := tx.db.QueryRowContext(ctx, `SELECT ontology_id FROM foundry_finding_runs WHERE id=?`, runID).Scan(&ontologyID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrStale
			}
			return err
		}
		// The owed row first, then the run's.
		if _, err := tx.db.ExecContext(ctx, `SELECT 1 FROM foundry_finding_owed WHERE ontology_id=? FOR UPDATE`, ontologyID); err != nil {
			return err
		}
		if _, err := tx.lockFoundryFindingRun(ctx, workerID, runID); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_finding_runs SET lease_until=NOW(6) + INTERVAL ? MICROSECOND, helix_requests=GREATEST(helix_requests, ?) WHERE id=?`,
			lease.Microseconds(), helixRequests, runID); err != nil {
			return err
		}
		_, err := tx.db.ExecContext(ctx, `UPDATE foundry_finding_owed SET lease_until=NOW(6) + INTERVAL ? MICROSECOND WHERE ontology_id=? AND lease_owner=?`,
			lease.Microseconds(), ontologyID, workerID)
		return err
	})
}

// FinishFoundryFindingRun ends run runID under workerID with end, and says
// whether the ontology is active (its load changed during the run, it has
// open findings or time-dependent or windowed measures, or a person looked at
// its findings within 14 days).
//
// A published run owes the ontology a full run in a day if it is active, and
// the hunt goals' next pass at the earliest of their hunt_due_at; with
// neither the row is deleted (idle). Anything owed during the run stays owed
// (the earlier due, the wider reason). Any other end owes the run's reason
// again after end.Retry, resuming from end.Cursor. The ontology's runs past
// the newest FoundryFindingRunsKept, and what retention keeps no longer, are
// deleted. ErrStale once the run is no longer running under workerID.
func (s *mysqlDB) FinishFoundryFindingRun(ctx context.Context, workerID, runID string, end model.FoundryFindingsRunEnd) (bool, error) {
	switch end.Status {
	case model.FoundryFindingsPublished, model.FoundryFindingsIncomplete, model.FoundryFindingsPaused, model.FoundryFindingsDeferred, model.FoundryFindingsFailed:
	default:
		return false, fmt.Errorf("a findings run ends published, incomplete, paused, deferred or failed here, not %q", end.Status)
	}
	var active bool
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		var ontologyID, workspaceID string
		if err := tx.db.QueryRowContext(ctx, `SELECT ontology_id, workspace_id FROM foundry_finding_runs WHERE id=?`, runID).Scan(&ontologyID, &workspaceID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrStale
			}
			return err
		}
		var owedReason, nextReason sql.NullString
		var nextDue, viewed sql.NullTime
		err := tx.db.QueryRowContext(ctx, `SELECT reason, next_reason, next_due_at, viewed_at FROM foundry_finding_owed WHERE ontology_id=? FOR UPDATE`, ontologyID).
			Scan(&owedReason, &nextReason, &nextDue, &viewed)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.lockFoundryFindingRun(ctx, workerID, runID); err != nil {
			return err
		}
		agent, agentReason := any(nil), any(nil)
		if end.Agent != nil {
			agent = string(*end.Agent)
			agentReason = nullString(end.AgentReason)
		}
		var askedOn any
		if !end.AskedOn.IsZero() {
			askedOn = end.AskedOn.UTC().Format(time.DateOnly)
		}
		var runReason string
		if err := tx.db.QueryRowContext(ctx, `SELECT reason FROM foundry_finding_runs WHERE id=?`, runID).Scan(&runReason); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_finding_runs SET status=?, active_key=NULL, lease_owner=NULL, lease_until=NULL, finished_at=NOW(6),
  agent=?, agent_reason=?, counts=?, coverage=?, helix_requests=?, usd_micros=?, error=?, asked_on=COALESCE(?, asked_on) WHERE id=?`,
			string(end.Status), agent, agentReason, nullJSON(end.Counts), nullJSON(end.Coverage), end.HelixRequests, end.USDMicros, nullString(end.Error),
			askedOn, runID); err != nil {
			return fmt.Errorf("end findings run: %w", err)
		}
		var load struct {
			id  sql.NullString
			rev uint64
		}
		if err := tx.db.QueryRowContext(ctx, `SELECT current_load_id FROM foundry_ontologies WHERE id=? AND deleted_at IS NULL`, ontologyID).Scan(&load.id); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var runLoad string
		var runRev uint64
		if err := tx.db.QueryRowContext(ctx, `SELECT load_id, load_rev FROM foundry_finding_runs WHERE id=?`, runID).Scan(&runLoad, &runRev); err != nil {
			return err
		}
		changed := load.id.String != runLoad
		if !changed && load.id.Valid {
			if load.rev, err = tx.foundryLoadRev(ctx, load.id.String); err != nil {
				return err
			}
			changed = load.rev != runRev
		}
		var open, dated bool
		if err := tx.db.QueryRowContext(ctx, `SELECT
  EXISTS (SELECT 1 FROM foundry_findings WHERE ontology_id=? AND status IN ('new', 'acknowledged', 'accepted')),
  EXISTS (SELECT 1 FROM foundry_finding_measures WHERE ontology_id=? AND (time_dependent OR family IN (`+foundryFindingWindowed+`)))`,
			ontologyID, ontologyID).Scan(&open, &dated); err != nil {
			return err
		}
		active = changed || open || dated || (viewed.Valid && time.Since(viewed.Time) < foundryFindingViewedFor)
		again := nextDue.Valid
		if end.Status == model.FoundryFindingsPublished {
			var hunt sql.NullTime
			if err := tx.db.QueryRowContext(ctx, `SELECT MIN(hunt_due_at) FROM foundry_goals WHERE ontology_id=? AND status='active' AND kind='hunt'`, ontologyID).Scan(&hunt); err != nil {
				return err
			}
			switch {
			case !owedReason.Valid:
			case again:
				_, err = tx.db.ExecContext(ctx, `UPDATE foundry_finding_owed SET lease_owner=NULL, lease_until=NULL, `+"`cursor`"+`=NULL, reason=next_reason, due_at=next_due_at,
  next_reason=NULL, next_due_at=NULL WHERE ontology_id=?`, ontologyID)
			case active:
				// The hunt's pass comes first if it is due within the day.
				_, err = tx.db.ExecContext(ctx, `UPDATE foundry_finding_owed SET lease_owner=NULL, lease_until=NULL, `+"`cursor`"+`=NULL, next_reason=NULL, next_due_at=NULL,
  reason=IF(? IS NOT NULL AND ? < NOW(6) + INTERVAL ? MICROSECOND, 'hunt', 'full'),
  due_at=LEAST(NOW(6) + INTERVAL ? MICROSECOND, COALESCE(?, NOW(6) + INTERVAL ? MICROSECOND)) WHERE ontology_id=?`,
					nullTime(hunt), nullTime(hunt), foundryFindingFullEvery.Microseconds(), foundryFindingFullEvery.Microseconds(), nullTime(hunt), foundryFindingFullEvery.Microseconds(), ontologyID)
			case hunt.Valid:
				_, err = tx.db.ExecContext(ctx, `UPDATE foundry_finding_owed SET lease_owner=NULL, lease_until=NULL, `+"`cursor`"+`=NULL, next_reason=NULL, next_due_at=NULL, reason='hunt', due_at=? WHERE ontology_id=?`, hunt.Time.UTC(), ontologyID)
			default:
				_, err = tx.db.ExecContext(ctx, `DELETE FROM foundry_finding_owed WHERE ontology_id=?`, ontologyID)
			}
			if err != nil {
				return err
			}
		} else if owedReason.Valid {
			retry := max(end.Retry, time.Second)
			reason := model.FoundryFindingsReason(runReason)
			if again && model.FoundryFindingsReason(nextReason.String).Width() > reason.Width() {
				reason = model.FoundryFindingsReason(nextReason.String)
			}
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_finding_owed SET lease_owner=NULL, lease_until=NULL, `+"`cursor`"+`=?, reason=?,
  due_at=IF(next_due_at IS NOT NULL, LEAST(next_due_at, NOW(6) + INTERVAL ? MICROSECOND), NOW(6) + INTERVAL ? MICROSECOND),
  next_reason=NULL, next_due_at=NULL WHERE ontology_id=?`,
				nullString(end.Cursor), string(reason), retry.Microseconds(), retry.Microseconds(), ontologyID); err != nil {
				return err
			}
		}
		return tx.pruneFoundryFindingsOntology(ctx, ontologyID)
	})
	return active, err
}

// ViewFoundryFindings records that a person looked at an ontology's findings
// (its List or Get, a Decisions page or an MCP read, never the summary), at
// most once an hour. It keeps the ontology active for 14 days: one with no
// row owes a run (now if never measured, else in a day). ErrNotFound for an ontology that is not live.
func (s *mysqlDB) ViewFoundryFindings(ctx context.Context, workspaceID, ontologyID string) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO foundry_finding_owed (ontology_id, workspace_id, reason, due_at, viewed_at)
SELECT o.id, o.workspace_id, 'full',
  IF(EXISTS (SELECT 1 FROM foundry_finding_runs r WHERE r.ontology_id=o.id), NOW(6) + INTERVAL ? MICROSECOND, NOW(6)), NOW(6)
FROM foundry_ontologies o WHERE o.id=? AND o.workspace_id=? AND o.deleted_at IS NULL
ON DUPLICATE KEY UPDATE viewed_at=IF(viewed_at IS NULL OR viewed_at < NOW(6) - INTERVAL ? MICROSECOND, NOW(6), viewed_at)`,
		foundryFindingFullEvery.Microseconds(), ontologyID, workspaceID, foundryFindingViewedEvery.Microseconds())
	if err != nil {
		return fmt.Errorf("record a look at findings: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		var live bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_ontologies WHERE id=? AND workspace_id=? AND deleted_at IS NULL)`, ontologyID, workspaceID).Scan(&live); err != nil {
			return err
		}
		if !live {
			return ErrNotFound
		}
	}
	return nil
}

// FoundryFindingsOwed is what an ontology owes: ErrNotFound when it owes none.
func (s *mysqlDB) FoundryFindingsOwed(ctx context.Context, ontologyID string) (model.FoundryFindingsOwed, error) {
	var o model.FoundryFindingsOwed
	var held, next sql.NullString
	var lease, nextDue sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT due_at, reason, held, lease_until, next_reason, next_due_at FROM foundry_finding_owed WHERE ontology_id=?`, ontologyID).
		Scan(&o.Due, &o.Reason, &held, &lease, &next, &nextDue)
	if errors.Is(err, sql.ErrNoRows) {
		return o, ErrNotFound
	}
	o.Held, o.Leased = held.Valid, lease.Valid && lease.Time.After(time.Now())
	if next.Valid {
		r := model.FoundryFindingsReason(next.String)
		o.NextReason, o.NextDue = &r, timePtr(nextDue)
	}
	return o, err
}

func nullTime(t sql.NullTime) any {
	if !t.Valid {
		return nil
	}
	return t.Time.UTC()
}

// FoundryLoadUnchecked is the types the engine reported it could not check
// on the load, over its graph jobs (a job's created.unchecked.by_type): what
// a breaks measure says "may not have been checked" for.
func (s *mysqlDB) FoundryLoadUnchecked(ctx context.Context, loadID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT unchecked_types FROM foundry_load_jobs WHERE load_id=? AND unchecked_types IS NOT NULL`, loadID)
	if err != nil {
		return nil, fmt.Errorf("read a load's unchecked types: %w", err)
	}
	lists, err := scanAll(rows, func(r rowScanner) ([]string, error) {
		var raw []byte
		if err := r.Scan(&raw); err != nil {
			return nil, err
		}
		var types []string
		return types, json.Unmarshal(raw, &types)
	})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range lists {
		out = append(out, l...)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
