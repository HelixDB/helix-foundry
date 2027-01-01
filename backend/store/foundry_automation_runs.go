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
)

// foundryAutomationRunsBatch is how many runs one write deletes.
const foundryAutomationRunsBatch = 500

// deleteFoundryAutomationRuns deletes up to foundryAutomationRunsBatch of the
// runs pick selects (with arg, then the batch's size: ended ones only), their
// steps, and their Assistant threads, in one write, skipping a run another
// write holds; it returns how many it deleted.
func (s *mysqlDB) deleteFoundryAutomationRuns(ctx context.Context, pick string, arg any) (int, error) {
	var deleted int
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		rows, err := tx.db.QueryContext(ctx, pick+` FOR UPDATE SKIP LOCKED`, arg, foundryAutomationRunsBatch)
		if err != nil {
			return err
		}
		ids, err := scanAll(rows, func(r rowScanner) (any, error) {
			var id string
			if err := r.Scan(&id); err != nil {
				return nil, err
			}
			return id, nil
		})
		if err != nil || len(ids) == 0 {
			return err
		}
		// By primary key whatever the plan would cost: MySQL may rather scan a
		// small table, locking other workspaces' runs.
		in := "(" + strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", ") + ")"
		for _, q := range []string{
			`UPDATE foundry_agent_threads SET deleted_at=COALESCE(deleted_at, NOW(6))
WHERE id IN (SELECT thread_id FROM foundry_automation_runs FORCE INDEX (PRIMARY) WHERE id IN ` + in + `)`,
			`DELETE /*+ INDEX(foundry_automation_run_nodes PRIMARY) */ FROM foundry_automation_run_nodes WHERE run_id IN ` + in,
			`DELETE /*+ INDEX(foundry_automation_runs PRIMARY) */ FROM foundry_automation_runs WHERE id IN ` + in,
		} {
			if _, err := tx.db.ExecContext(ctx, q, ids...); err != nil {
				return err
			}
		}
		deleted = len(ids)
		return nil
	})
	return deleted, err
}

// PruneFoundryAutomationRuns deletes up to a batch of the runs that ended
// before before, with their steps and Assistant threads, oldest first, and
// returns how many it deleted: a workspace's run history is what ended within
// the worker's retention.
func (s *mysqlDB) PruneFoundryAutomationRuns(ctx context.Context, before time.Time) (int, error) {
	return s.deleteFoundryAutomationRuns(ctx, `SELECT id FROM foundry_automation_runs WHERE finished_at < ? ORDER BY finished_at LIMIT ?`, before.UTC())
}

// lockLiveFoundryAutomationRuns locks the live runs of automations, which the
// caller holds, so none of them starts or ends a run meanwhile, and returns
// their ids, in order.
func (s *mysqlDB) lockLiveFoundryAutomationRuns(ctx context.Context, automations []string) ([]string, error) {
	if len(automations) == 0 {
		return nil, nil
	}
	return s.lockByID(ctx, "foundry_automation_runs", `live_automation IN (`+idPlaceholders(len(automations))+`)`, toAnySlice(automations)...)
}

// foundryAutomationRunsCancel is why live runs are cancelled, in the words of
// each thing a run leaves: itself, the steps it was running, the turns they
// waited on and its workflow runs' answer.
type foundryAutomationRunsCancel struct{ Run, Step, Turn, Answer string }

// cancelFoundryAutomationRuns ends runs, live ones the caller holds,
// cancelled, with the steps they were running and the Assistant turns those
// waited on, and finishes the workflow runs they started, unassessed.
func (s *mysqlDB) cancelFoundryAutomationRuns(ctx context.Context, runs []string, why foundryAutomationRunsCancel) error {
	if len(runs) == 0 {
		return nil
	}
	// The runs before their steps, as a run's start writes them.
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_automation_runs
SET status='cancelled', error=?, lease_owner=NULL, lease_until=NULL, finished_at=NOW(6) WHERE id IN (`+idPlaceholders(len(runs))+`)`,
		append([]any{why.Run}, toAnySlice(runs)...)...); err != nil {
		return err
	}
	if err := s.stopFoundryAutomationSteps(ctx, runs, why.Turn, why.Step); err != nil {
		return err
	}
	return s.finishFoundryAutomationWorkflowRuns(ctx, runs, why.Answer, false)
}

// stopFoundryAutomationSteps ends what runs, which the caller holds and is
// ending short, were waiting on: their live Assistant turns, cancelled for
// turnWhy and charged what they reserved, and their steps that hadn't ended,
// failed for stepWhy, but an action whose call was in flight, which says it
// may have taken effect. It finds the turns by the runs' steps, as nothing
// indexes a turn's run, and locks the steps to read what the write that
// started one last wrote, not what this transaction saw first.
func (s *mysqlDB) stopFoundryAutomationSteps(ctx context.Context, runs []string, turnWhy, stepWhy string) error {
	in, ids := idPlaceholders(len(runs)), toAnySlice(runs)
	rows, err := s.db.QueryContext(ctx, `SELECT turn_id FROM foundry_automation_run_nodes
WHERE run_id IN (`+in+`) AND turn_id IS NOT NULL ORDER BY turn_id FOR UPDATE`, ids...)
	if err != nil {
		return err
	}
	turns, err := scanStrings(rows)
	if err != nil {
		return err
	}
	if len(turns) > 0 {
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_agent_turns SET status='cancelled', error=?, `+endedFoundryAgentTurn+`
WHERE id IN (`+idPlaceholders(len(turns))+`) AND status IN ('queued', 'running')`, append([]any{turnWhy}, toAnySlice(turns)...)...); err != nil {
			return err
		}
	}
	// MySQL assigns left to right, each reading the ones before: status last.
	_, err = s.db.ExecContext(ctx, `UPDATE foundry_automation_run_nodes
SET error=IF(status='executing', ?, ?), finished_at=NOW(6), status='failed' WHERE run_id IN (`+in+`) AND status IN ('running', 'executing')`,
		append([]any{model.FoundryAutomationActionUnknown, stepWhy}, ids...)...)
	return err
}

// RunFoundryAutomationNow queues run, its owner's run by hand of the
// automation's approved spec (active or paused), with its trigger's output
// (triggerNodeID's, the trigger of the spec at run.SpecRevision, which the
// caller read); the same trigger key (the owner's client token) returns the
// run it queued. Refusals are a FoundryAutomationRefusal: another's
// (FoundryAutomationNotOwner), one waiting for approval
// (FoundryAutomationUnapproved), a spec changed since the caller read it
// (FoundryAutomationChanged), a live run (FoundryAutomationBusy), the day's
// runs spent (FoundryAutomationRunsPerDay).
func (s *mysqlDB) RunFoundryAutomationNow(ctx context.Context, run *model.FoundryAutomationRun, triggerNodeID string, triggerOutput json.RawMessage,
	limits model.FoundryAutomationLimits) (*model.FoundryAutomationRun, error) {
	if run.ID == "" || run.TriggerKey == "" || len(run.TriggerEvent) == 0 || triggerNodeID == "" {
		return nil, fmt.Errorf("foundry automation run is incomplete")
	}
	var out *model.FoundryAutomationRun
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		// The workspace's lock first, so its runs of the day are counted one
		// fire at a time.
		if err := tx.workspaces.Lock(ctx, tx.db, run.WorkspaceID); err != nil {
			return err
		}
		a, err := tx.lockFoundryAutomation(ctx, run.WorkspaceID, run.AutomationID)
		if err != nil {
			return err
		}
		if existing, err := scanFoundryAutomationRun(tx.db.QueryRowContext(ctx, "SELECT "+foundryAutomationRunColumns+`
FROM foundry_automation_runs WHERE automation_id=? AND trigger_key=?`, a.ID, run.TriggerKey), false); err == nil {
			out = existing
			return nil
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		switch {
		case a.OwnerUserID != run.OwnerUserID:
			return model.FoundryAutomationRefusal{Reason: model.FoundryAutomationNotOwner, Detail: "only its owner runs an agent: it runs as them"}
		case a.Status == model.FoundryAutomationNeedsApproval:
			return model.FoundryAutomationRefusal{Reason: model.FoundryAutomationUnapproved, Detail: "the agent's changes wait for its owner's approval"}
		case a.SpecRevision != run.SpecRevision:
			return model.FoundryAutomationRefusal{Reason: model.FoundryAutomationChanged, Detail: "the agent's steps changed meanwhile: run it again"}
		}
		refusal, err := tx.foundryAutomationRoom(ctx, a, limits)
		switch {
		case err != nil:
			return err
		case refusal != nil:
			return *refusal
		}
		if err := tx.insertFoundryAutomationRun(ctx, run, "queued", "", triggerNodeID, triggerOutput); err != nil {
			return err
		}
		out, err = scanFoundryAutomationRun(tx.db.QueryRowContext(ctx, "SELECT "+foundryAutomationRunColumns+` FROM foundry_automation_runs WHERE id=?`, run.ID), false)
		return err
	})
	return out, err
}

// foundryAutomationRoom is why the locked automation can't start a run now:
// one is live, or its workspace's runs of the last 24 hours reached the
// cap; nil when it can. Its caller holds the workspace's lock, taken before
// the automation's, so two automations of one workspace never both take the
// last run of the day.
func (s *mysqlDB) foundryAutomationRoom(ctx context.Context, a *model.FoundryAutomation, limits model.FoundryAutomationLimits) (*model.FoundryAutomationRefusal, error) {
	var live, today int64
	if err := s.db.QueryRowContext(ctx, `SELECT
  (SELECT COUNT(*) FROM foundry_automation_runs WHERE live_automation=?),
  (SELECT COUNT(*) FROM foundry_automation_runs WHERE workspace_id=? AND created_at >= NOW(6) - INTERVAL 1 DAY AND status <> 'skipped')`,
		a.ID, a.WorkspaceID).Scan(&live, &today); err != nil {
		return nil, err
	}
	switch {
	case live > 0:
		return &model.FoundryAutomationRefusal{Reason: model.FoundryAutomationBusy, Detail: "a run of the agent is still going"}, nil
	case !limits.RunsPerDay.Allows(today + 1):
		return &model.FoundryAutomationRefusal{Reason: model.FoundryAutomationRunsPerDay,
			Detail: fmt.Sprintf("the workspace's agents ran %d times in the last 24 hours, as many as they may", today)}, nil
	}
	return nil, nil
}

// insertFoundryAutomationRun stores run, of the locked automation's spec as
// it is, with status (and why, for a skipped one), and its trigger's step,
// succeeded with its output. A skipped run runs nothing, so it keeps no spec.
func (s *mysqlDB) insertFoundryAutomationRun(ctx context.Context, run *model.FoundryAutomationRun, status, why, triggerNodeID string,
	triggerOutput json.RawMessage) error {
	finished := "NULL"
	if status == string(model.FoundryAutomationRunSkipped) {
		finished = "NOW(6)"
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_automation_runs
  (id, automation_id, workspace_id, owner_user_id, spec, spec_revision, trigger_key, trigger_event, status, error, finished_at)
SELECT ?, id, workspace_id, owner_user_id, IF(? = 'skipped', NULL, spec), spec_revision, ?, CAST(? AS JSON), ?, NULLIF(?, ''), `+finished+`
FROM foundry_automations WHERE id=?`, run.ID, status, run.TriggerKey, string(run.TriggerEvent), status, why, run.AutomationID); err != nil {
		return err
	}
	if status == string(model.FoundryAutomationRunSkipped) {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_automation_run_nodes (run_id, node_id, status, output, finished_at)
VALUES (?, ?, 'succeeded', ?, NOW(6))`, run.ID, triggerNodeID, nullJSON(triggerOutput))
	return err
}

func (s *mysqlDB) GetFoundryAutomationRun(ctx context.Context, workspaceID, id string) (*model.FoundryAutomationRun, error) {
	return scanFoundryAutomationRun(s.db.QueryRowContext(ctx, "SELECT spec, "+foundryAutomationRunColumns+`
FROM foundry_automation_runs WHERE id=? AND workspace_id=?`, id, workspaceID), true)
}

// ListFoundryAutomationRuns returns the automation's runs, newest first,
// without their specs, a page of limit at a time.
func (s *mysqlDB) ListFoundryAutomationRuns(ctx context.Context, automationID, pageToken string, limit int) ([]*model.FoundryAutomationRun, string, error) {
	conds, args := []string{"automation_id=?"}, []any{automationID}
	if pageToken != "" {
		cursor, err := decodeTimeIDCursor(pageToken)
		if err != nil {
			return nil, "", err
		}
		conds = append(conds, "(created_at < ? OR (created_at = ? AND id < ?))")
		args = append(args, cursor.CreatedAt, cursor.CreatedAt, cursor.ID)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryAutomationRunColumns+" FROM foundry_automation_runs"+whereClause(conds)+
		fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT %d", limit+1), args...)
	if err != nil {
		return nil, "", err
	}
	out, err := scanAll(rows, func(r rowScanner) (*model.FoundryAutomationRun, error) { return scanFoundryAutomationRun(r, false) })
	if err != nil || len(out) <= limit {
		return out, "", err
	}
	next, err := encodeTimeIDCursor(out[limit-1].CreatedAt, out[limit-1].ID)
	return out[:limit], next, err
}

// ListFoundryAutomationRunNodes returns the run's steps that started, in the
// order they did.
func (s *mysqlDB) ListFoundryAutomationRunNodes(ctx context.Context, runID string) ([]*model.FoundryAutomationRunNode, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryAutomationNodeColumns+`
FROM foundry_automation_run_nodes WHERE run_id=? ORDER BY started_at, node_id`, runID)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundryAutomationRunNode)
}

// ListFoundryAutomationRunNodeTurns returns what the turns of the run's
// Assistant steps recorded, in the order the steps started: one query for
// the run, each turn's events read by their primary key. A step without a
// turn, or whose turn is gone, has none.
func (s *mysqlDB) ListFoundryAutomationRunNodeTurns(ctx context.Context, runID string) ([]*model.FoundryAutomationRunNodeTurn, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT n.node_id, t.id, t.input_tokens, t.output_tokens,
  COALESCE((SELECT JSON_UNQUOTE(JSON_EXTRACT(e.event, '$.model')) FROM foundry_agent_events e
    WHERE e.turn_id=t.id AND JSON_UNQUOTE(JSON_EXTRACT(e.event, '$.type'))='started' ORDER BY e.seq LIMIT 1), ''),
  (SELECT COUNT(*) FROM foundry_agent_events e WHERE e.turn_id=t.id AND JSON_UNQUOTE(JSON_EXTRACT(e.event, '$.type'))='tool_call')
FROM foundry_automation_run_nodes n JOIN foundry_agent_turns t ON t.id=n.turn_id
WHERE n.run_id=? ORDER BY n.started_at, n.node_id`, runID)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, func(r rowScanner) (*model.FoundryAutomationRunNodeTurn, error) {
		var n model.FoundryAutomationRunNodeTurn
		if err := r.Scan(&n.NodeID, &n.TurnID, &n.InputTokens, &n.OutputTokens, &n.Model, &n.Calls); err != nil {
			return nil, err
		}
		return &n, nil
	})
}

// CancelFoundryAutomationRun ends the live run cancelled, as by (its
// automation's owner, or an owner or admin), with the steps it was running
// and the Assistant turn it waited on, and finishes the workflow runs it
// started, unassessed. Cancelling it again returns it; one that ended
// otherwise is FoundryAutomationRunEnded.
func (s *mysqlDB) CancelFoundryAutomationRun(ctx context.Context, workspaceID, id string, by model.FoundryAutomationActor) (*model.FoundryAutomationRun, error) {
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		var automationID string
		if err := tx.db.QueryRowContext(ctx, `SELECT automation_id FROM foundry_automation_runs WHERE id=? AND workspace_id=?`, id, workspaceID).
			Scan(&automationID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		a, err := tx.lockFoundryAutomation(ctx, workspaceID, automationID)
		if err != nil {
			return err
		}
		if a.OwnerUserID != by.UserID && !by.Manager {
			return model.FoundryAutomationRefusal{Reason: model.FoundryAutomationNotAllowed, Detail: "only its owner, or an owner or admin, cancels an agent's run"}
		}
		var status string
		if err := tx.db.QueryRowContext(ctx, `SELECT status FROM foundry_automation_runs WHERE id=? FOR UPDATE`, id).Scan(&status); err != nil {
			return err
		}
		switch model.FoundryAutomationRunStatus(status) {
		case model.FoundryAutomationRunCancelled:
			return nil
		case model.FoundryAutomationRunQueued, model.FoundryAutomationRunRunning:
		default:
			return model.FoundryAutomationRefusal{Reason: model.FoundryAutomationRunEnded, Detail: "the run already ended: it " + status}
		}
		return tx.cancelFoundryAutomationRuns(ctx, []string{id}, foundryAutomationRunsCancel{Run: "Cancelled by a person.",
			Step: "The run was cancelled.", Turn: "the run was cancelled", Answer: "A person cancelled the agent's run before it finished."})
	})
	if err != nil {
		return nil, err
	}
	return s.GetFoundryAutomationRun(ctx, workspaceID, id)
}
