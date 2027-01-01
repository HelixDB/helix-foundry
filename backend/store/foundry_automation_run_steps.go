package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// ClaimFoundryAutomationRun leases the run due first to workerID, with its
// spec: queued and due, or running under a lease that ran out. nil means none
// is due.
//
// A run due in a workspace that may start no work (Workspaces.Stopped) is
// cancelled instead, with the reason, before any is claimed: its next step
// would act on what a person saw weeks before.
func (s *mysqlDB) ClaimFoundryAutomationRun(ctx context.Context, workerID string, lease time.Duration) (*model.FoundryAutomationRun, error) {
	stopped := dueFoundryAutomationRun + ` AND ` + s.workspaces.Stopped("foundry_automation_runs.workspace_id")
	var ending bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_automation_runs WHERE `+stopped+`)`).Scan(&ending); err != nil {
		return nil, fmt.Errorf("find the runs of workspaces whose plan ended: %w", err)
	}
	if ending {
		if err := s.withTx(ctx, func(tx *mysqlDB) error {
			runs, err := tx.lockByID(ctx, "foundry_automation_runs", stopped)
			if err != nil {
				return err
			}
			return tx.cancelFoundryAutomationRuns(ctx, runs, foundryAutomationRunsCancel{Run: "The workspace's Foundry plan ended.",
				Step: "The workspace's Foundry plan ended.", Turn: planEnded, Answer: "The workspace's Foundry plan ended before the run finished."})
		}); err != nil {
			return nil, fmt.Errorf("cancel the runs of workspaces whose plan ended: %w", err)
		}
	}
	return claimLease(ctx, s.root, "foundry automation run", "foundry_automation_runs", workerID, lease,
		func(tx *sql.Tx) (*model.FoundryAutomationRun, string, error) {
			r, err := scanFoundryAutomationRun(tx.QueryRowContext(ctx, "SELECT spec, "+foundryAutomationRunColumns+`
FROM foundry_automation_runs WHERE `+dueFoundryAutomationRun+`
  AND NOT `+s.workspaces.Stopped("foundry_automation_runs.workspace_id")+` ORDER BY next_attempt_at, id LIMIT 1 FOR UPDATE SKIP LOCKED`), true)
			if err != nil {
				return nil, "", err
			}
			return r, r.ID, nil
		},
		func(_ *sql.Tx, r *model.FoundryAutomationRun, now, leaseUntil time.Time) error {
			r.Error = retryErrorCleared(r.Status == model.FoundryAutomationRunQueued, r.Error)
			r.Status, r.LeaseOwner, r.LeaseUntil, r.Attempts = model.FoundryAutomationRunRunning, &workerID, &leaseUntil, r.Attempts+1
			if r.StartedAt == nil {
				r.StartedAt = &now
			}
			return nil
		})
}

// ownFoundryAutomationRun locks the run while workerID holds its lease;
// ErrNotFound means it lost it, to a cancel, a deletion or another worker.
func (s *mysqlDB) ownFoundryAutomationRun(ctx context.Context, id, workerID string) error {
	var held string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM foundry_automation_runs`+ownedFoundryAutomationRun+` FOR UPDATE`, id, workerID).Scan(&held)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// RenewFoundryAutomationRunLease extends the lease; ErrNotFound means
// workerID lost it.
func (s *mysqlDB) RenewFoundryAutomationRunLease(ctx context.Context, id, workerID string, lease time.Duration) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_automation_runs SET lease_until=?`+ownedFoundryAutomationRun,
		time.Now().UTC().Add(lease), id, workerID)
}

// StartFoundryAutomationNode records a step of the run workerID holds as
// started: running, or executing (an action, whose call follows). A step
// that started before is ErrConflict.
func (s *mysqlDB) StartFoundryAutomationNode(ctx context.Context, runID, workerID, nodeID string, status model.FoundryAutomationNodeStatus) error {
	if status != model.FoundryAutomationNodeRunning && status != model.FoundryAutomationNodeExecuting {
		return fmt.Errorf("a step starts running or executing, not %q", status)
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.ownFoundryAutomationRun(ctx, runID, workerID); err != nil {
			return err
		}
		_, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_automation_run_nodes (run_id, node_id, status) VALUES (?, ?, ?)`, runID, nodeID, string(status))
		if isDuplicateKey(err) {
			return ErrConflict
		}
		return err
	})
}

// PutBackFoundryAutomationNode takes back the start of an executing step of
// the run workerID holds, whose call was refused before it did anything, so
// the run starts it again later. ErrNotFound means workerID lost the run, and
// ErrConflict that the step isn't executing.
func (s *mysqlDB) PutBackFoundryAutomationNode(ctx context.Context, runID, workerID, nodeID string) error {
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.ownFoundryAutomationRun(ctx, runID, workerID); err != nil {
			return err
		}
		err := execOrNotFound(ctx, tx.db, `DELETE FROM foundry_automation_run_nodes WHERE run_id=? AND node_id=? AND status='executing'`, runID, nodeID)
		if errors.Is(err, ErrNotFound) {
			return ErrConflict
		}
		return err
	})
}

// StartFoundryAutomationAssistant starts an Assistant step of the run
// workerID holds: turn, queued in the run's thread (thread, new, when the run
// has none yet), and the step running, waiting on it. A step that started
// before is ErrConflict; a thread with a live turn already (its owner ran a
// card the run left waiting) is ErrThreadBusy, and nothing is written.
func (s *mysqlDB) StartFoundryAutomationAssistant(ctx context.Context, runID, workerID, nodeID string, thread *model.FoundryAgentThread,
	turn *model.FoundryAgentTurn) error {
	switch {
	case turn.Kind != model.FoundryAgentTurnAutomation || turn.AutomationRunID == nil || *turn.AutomationRunID != runID ||
		turn.AutomationNodeID == nil || *turn.AutomationNodeID != nodeID || turn.MaxUSDMicros <= 0:
		return fmt.Errorf("foundry automation %s: the turn is not its step's", runID)
	case thread != nil && (thread.ID != turn.ThreadID || thread.Kind != model.FoundryAgentThreadAutomation || thread.Principal != turn.Principal):
		return fmt.Errorf("foundry automation %s: the thread is not its turn's", runID)
	}
	// An automation runs as its owner, a person.
	owner, ok := turn.Principal.(model.AgentPerson)
	if !ok || owner.UserID == "" {
		return fmt.Errorf("foundry automation %s: its turn is its owner's", runID)
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.ownFoundryAutomationRun(ctx, runID, workerID); err != nil {
			return err
		}
		if thread != nil {
			if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_agent_threads (id, workspace_id, user_id, kind, title, runtime)
VALUES (?, ?, ?, 'automation', ?, 'api')`, thread.ID, thread.WorkspaceID, owner.UserID, thread.Title); err != nil {
				return err
			}
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_automation_runs SET thread_id=? WHERE id=?`, thread.ID, runID); err != nil {
				return err
			}
		}
		_, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_automation_run_nodes (run_id, node_id, status, turn_id) VALUES (?, ?, 'running', ?)`,
			runID, nodeID, turn.ID)
		if isDuplicateKey(err) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		_, err = tx.db.ExecContext(ctx, `INSERT INTO foundry_agent_turns
  (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros, automation_run_id, automation_node_id)
VALUES (?, ?, ?, ?, 'api', 'automation', ?, 'queued', ?, ?, ?)`, turn.ID, turn.WorkspaceID, turn.ThreadID, owner.UserID, turn.Input, turn.MaxUSDMicros,
			runID, nodeID)
		if isDuplicateKey(err) {
			// The turn's id is new: only the thread's one live turn clashes.
			return ErrThreadBusy
		}
		if err != nil {
			return err
		}
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_agent_threads SET updated_at=NOW(6) WHERE id=?`, turn.ThreadID)
		return err
	})
}

// EndFoundryAutomationNode ends a step of the run workerID holds: one that
// started, or one that ends as it starts (a condition, a notify step, a step
// skipped or blocked), adding its spend to the run's and queueing its email,
// once: a step that already ended is ErrConflict.
func (s *mysqlDB) EndFoundryAutomationNode(ctx context.Context, runID, workerID, nodeID string, end model.FoundryAutomationNodeEnd) error {
	if err := end.Validate(); err != nil {
		return fmt.Errorf("end foundry automation step %s/%s: %w", runID, nodeID, err)
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.ownFoundryAutomationRun(ctx, runID, workerID); err != nil {
			return err
		}
		var started string
		switch err := tx.db.QueryRowContext(ctx, `SELECT status FROM foundry_automation_run_nodes WHERE run_id=? AND node_id=? FOR UPDATE`,
			runID, nodeID).Scan(&started); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		case model.FoundryAutomationNodeStatus(started).Ended():
			return ErrConflict
		}
		var notificationID any
		if n := end.Notification; n != nil {
			notificationID = n.SubjectID
			if _, err := tx.insertFoundryNotification(ctx, n); err != nil {
				return err
			}
		}
		args := []any{string(end.Status), nullJSON(end.Output), end.Error, notificationID, end.USDMicros, runID, nodeID}
		if started == "" {
			if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_automation_run_nodes
  (status, output, error, notification_id, usd_micros, run_id, node_id, finished_at)
VALUES (?, ?, NULLIF(?, ''), ?, ?, ?, ?, NOW(6))`, args...); err != nil {
				return err
			}
		} else if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_automation_run_nodes
SET status=?, output=?, error=NULLIF(?, ''), notification_id=?, usd_micros=?, finished_at=NOW(6) WHERE run_id=? AND node_id=?`, args...); err != nil {
			return err
		}
		_, err := tx.db.ExecContext(ctx, `UPDATE foundry_automation_runs SET usd_micros=usd_micros+? WHERE id=?`, end.USDMicros, runID)
		return err
	})
}

// AwaitFoundryAutomationJob records that the action step of the run
// workerID holds, executing, started job and now waits for it: running, with
// job's id and output (what the step shows while it waits), and job marked
// as started by the run (MarkFoundryAutomationCause), in one write. A step
// that isn't executing is ErrConflict.
func (s *mysqlDB) AwaitFoundryAutomationJob(ctx context.Context, runID, workerID, nodeID string, job model.FoundryAutomationJob, output json.RawMessage) error {
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.ownFoundryAutomationRun(ctx, runID, workerID); err != nil {
			return err
		}
		res, err := tx.db.ExecContext(ctx, `UPDATE foundry_automation_run_nodes SET status='running', job_id=?, output=?
WHERE run_id=? AND node_id=? AND status='executing'`, job.ID, nullJSON(output), runID, nodeID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			if err != nil {
				return err
			}
			return ErrConflict
		}
		return tx.MarkFoundryAutomationCause(ctx, runID, job)
	})
}

// MarkFoundryAutomationCause marks job, a sync or a load in the run's
// workspace, as started by the automation run: the run, and a chain depth
// one more than the run's (its trigger event's chain_depth, 0 when it has
// none). Work already marked, or of another workspace, is left as it is.
func (s *mysqlDB) MarkFoundryAutomationCause(ctx context.Context, runID string, job model.FoundryAutomationJob) error {
	var table string
	switch job.Kind {
	case model.FoundryAutomationJobSync:
		table = "connector_syncs"
	case model.FoundryAutomationJobLoad:
		table = "foundry_loads"
	default:
		return fmt.Errorf("mark foundry automation cause: no work of kind %q", job.Kind)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE `+table+` w JOIN foundry_automation_runs r ON r.id=? AND r.workspace_id=w.workspace_id
SET w.started_by_automation_run_id=r.id,
    w.automation_chain_depth=COALESCE(CAST(JSON_UNQUOTE(JSON_EXTRACT(r.trigger_event, '$.chain_depth')) AS SIGNED), 0) + 1
WHERE w.id=? AND w.started_by_automation_run_id IS NULL`, runID, job.ID)
	return err
}

// YieldFoundryAutomationRun hands the run workerID holds back to the queue
// until at, its attempts counted from none again: it got as far as waiting on
// a step, so those that failed before it were passing. why, unless empty, is
// what the step waits for other than its own work.
func (s *mysqlDB) YieldFoundryAutomationRun(ctx context.Context, id, workerID string, at time.Time, why string) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_automation_runs
SET status='queued', error=NULLIF(?, ''), attempts=0, lease_owner=NULL, lease_until=NULL, next_attempt_at=?`+ownedFoundryAutomationRun,
		why, at.UTC(), id, workerID)
}

// RetryFoundryAutomationRun hands the run workerID holds back to the queue
// until at, saying why its attempt failed.
func (s *mysqlDB) RetryFoundryAutomationRun(ctx context.Context, id, workerID string, at time.Time, why string) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_automation_runs
SET status='queued', error=?, lease_owner=NULL, lease_until=NULL, next_attempt_at=?`+ownedFoundryAutomationRun, why, at.UTC(), id, workerID)
}

// FinishFoundryAutomationRun ends the run workerID holds as end says, and
// counts it toward its automation's failures in a row: a success clears
// them; a failure holds the automation's next run back by end.Backoff,
// doubling with each one in a row up to a day, and pauses it once they reach
// end.PauseAfter, queueing end.Notice for its owner. end.LostAccess pauses it
// at once, unnoticed: its owner can't act in the workspace. A failed run
// leaves nothing of its own going: the steps it was running fail with it, and
// the Assistant turn it waited on is cancelled. The workflow runs it started
// finish with end.Answer, assessed with end.Assess.
func (s *mysqlDB) FinishFoundryAutomationRun(ctx context.Context, id, workerID string, end model.FoundryAutomationRunEnd) error {
	if err := end.Validate(); err != nil {
		return fmt.Errorf("finish foundry automation run %s: %w", id, err)
	}
	var automationID, workspaceID string
	if err := s.db.QueryRowContext(ctx, `SELECT automation_id, workspace_id FROM foundry_automation_runs WHERE id=?`, id).
		Scan(&automationID, &workspaceID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		// The automation's lock first, as every write to it takes, then the run's.
		a, err := tx.lockFoundryAutomation(ctx, workspaceID, automationID)
		if err != nil {
			return err
		}
		if err := tx.ownFoundryAutomationRun(ctx, id, workerID); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_automation_runs
SET status=?, error=NULLIF(?, ''), lease_owner=NULL, lease_until=NULL, finished_at=NOW(6) WHERE id=?`, string(end.Status), end.Error, id); err != nil {
			return err
		}
		if end.Status == model.FoundryAutomationRunFailed {
			if err := tx.stopFoundryAutomationSteps(ctx, []string{id}, "the run failed", "The run ended before this step did."); err != nil {
				return err
			}
		}
		if err := tx.finishFoundryAutomationWorkflowRuns(ctx, []string{id}, end.Answer, end.Assess); err != nil {
			return err
		}
		switch {
		case end.Status == model.FoundryAutomationRunSucceeded:
			_, err = tx.db.ExecContext(ctx, `UPDATE foundry_automations SET failures=0, backoff_until=NULL WHERE id=?`, a.ID)
			return err
		case end.LostAccess:
			// MySQL assigns left to right, each reading the ones before: status last.
			_, err = tx.db.ExecContext(ctx, `UPDATE foundry_automations
SET paused_reason=IF(status='active', 'owner_lost_access', paused_reason), paused_at=IF(status='active', NOW(6), paused_at),
    status=IF(status='active', 'paused', status), next_fire_at=NULL, cursor_at=NULL, cursor_id='', failures=failures+1, updated_at=NOW(6)
WHERE id=?`, a.ID)
			return err
		}
		failures := a.Failures + 1
		backoff := min(end.Backoff<<min(failures-1, 16), 24*time.Hour)
		if failures < end.PauseAfter || a.Status != model.FoundryAutomationActive {
			_, err = tx.db.ExecContext(ctx, `UPDATE foundry_automations SET failures=?, backoff_until=NOW(6) + INTERVAL ? MICROSECOND WHERE id=?`,
				failures, backoff.Microseconds(), a.ID)
			return err
		}
		var notice any
		if end.Notice != nil {
			notice = end.Notice.SubjectID
			if _, err := tx.insertFoundryNotification(ctx, end.Notice); err != nil {
				return err
			}
		}
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_automations
SET status='paused', paused_reason='failures', paused_at=NOW(6), next_fire_at=NULL, cursor_at=NULL, cursor_id='', failures=?, backoff_until=NULL,
    notice_id=COALESCE(?, notice_id), updated_at=NOW(6)
WHERE id=?`, failures, notice, a.ID)
		return err
	})
}

// GetFoundryAutomationNotice reads what an automation's email tells: its
// notify step's run, step and the steps before (automation_run), or the
// automation that paused itself (automation_paused). ErrNotFound when the
// automation, run or step is gone.
func (s *mysqlDB) GetFoundryAutomationNotice(ctx context.Context, n *model.FoundryNotification) (*model.FoundryAutomationNotice, error) {
	switch n.Kind {
	case model.FoundryNotifyAutomationPaused:
		a, err := scanFoundryAutomation(s.db.QueryRowContext(ctx, "SELECT "+foundryAutomationColumns+`
FROM foundry_automations WHERE notice_id=? AND workspace_id=?`, n.SubjectID, n.WorkspaceID))
		if err != nil {
			return nil, err
		}
		return &model.FoundryAutomationNotice{Automation: a}, nil
	case model.FoundryNotifyAutomationRun:
		node, err := scanFoundryAutomationRunNode(s.db.QueryRowContext(ctx, "SELECT "+foundryAutomationNodeColumns+`
FROM foundry_automation_run_nodes WHERE notification_id=?`, n.SubjectID))
		if err != nil {
			return nil, err
		}
		run, err := s.GetFoundryAutomationRun(ctx, n.WorkspaceID, node.RunID)
		if err != nil {
			return nil, err
		}
		a, err := s.GetFoundryAutomation(ctx, n.WorkspaceID, run.AutomationID)
		if err != nil {
			return nil, err
		}
		nodes, err := s.ListFoundryAutomationRunNodes(ctx, run.ID)
		if err != nil {
			return nil, err
		}
		out := &model.FoundryAutomationNotice{Automation: a, Run: run, Node: node}
		for _, other := range nodes {
			if other.NodeID != node.NodeID && other.Status.Ended() {
				out.Earlier = append(out.Earlier, other)
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("an email of kind %q is no automation's", n.Kind)
}
