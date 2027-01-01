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

// Automations (migrations/20261202000000_foundry_automations.sql): a person's
// automations, which only their owner edits, approves, resumes and runs, and
// owners and admins pause, delete and cancel too; the foundry-automation-
// worker's fires (a schedule due, work an event trigger found), and its
// leased walk of each run a step at a time.
//
// Every write to an automation, and every fire, locks its row first, so one
// automation's runs are queued one at a time: a trigger key is unique per
// automation (no run twice for one fire) and a live run is unique per
// automation (no two at once).

// ErrThreadBusy means an automation's Assistant step can't queue its turn
// yet: its run's thread has a live turn, one its owner's click on a card the
// run left waiting started. The step waits for it.
var ErrThreadBusy = errors.New("store: the thread has a live turn")

const foundryAutomationColumns = `id, workspace_id, owner_user_id, name, description, spec, revision, spec_revision, approved_spec_revision,
       approved_at, trigger_kind, trigger_target, status, paused_reason, paused_by_user_id, paused_at, failures, backoff_until,
       next_fire_at, cursor_at, cursor_id, checked_at, notice_id, client_token, created_at, updated_at`

const foundryAutomationRunColumns = `id, automation_id, workspace_id, owner_user_id, spec_revision, trigger_key, trigger_event, status, error,
       thread_id, lease_owner, lease_until, attempts, next_attempt_at, usd_micros, created_at, started_at, finished_at`

const foundryAutomationNodeColumns = `run_id, node_id, status, output, error, turn_id, notification_id, job_id, usd_micros, started_at, finished_at`

// foundryAutomationEventKinds are the triggers that find ended work.
const foundryAutomationEventKinds = `('sync_finished', 'load_ready', 'document_arrived', 'generation_finished', 'reviews_waiting')`

// foundryAutomationLookBack bounds how long before an event trigger's cursor
// the work it looks for was created: no sync, load or generation runs longer,
// and an upload completes within minutes of its document's creation.
const foundryAutomationLookBack = 3 * 24 * time.Hour

// dueFoundryAutomationRun is a run a claim may take: queued and due, or
// running under a lease that ran out.
const dueFoundryAutomationRun = `((status='queued' AND next_attempt_at <= NOW(6)) OR (status='running' AND lease_until < NOW(6)))`

// ownedFoundryAutomationRun is the run while workerID holds its lease.
const ownedFoundryAutomationRun = ` WHERE id=? AND status='running' AND lease_owner=?`

// CreateFoundryAutomation stores a, waiting for its owner's approval, under
// its workspace's lock: past max automations is a FoundryAutomationLimit
// refusal, and the owner's client token used before is ErrConflict.
func (s *mysqlDB) CreateFoundryAutomation(ctx context.Context, a *model.FoundryAutomation, max model.Cap) error {
	if a.ID == "" || a.WorkspaceID == "" || a.OwnerUserID == "" || len(a.Spec) == 0 || a.TriggerKind == "" {
		return fmt.Errorf("foundry automation is incomplete")
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.workspaces.Lock(ctx, tx.db, a.WorkspaceID); err != nil {
			return err
		}
		var count int64
		if err := tx.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_automations WHERE workspace_id=?`, a.WorkspaceID).Scan(&count); err != nil {
			return err
		}
		if !max.Allows(count + 1) {
			return model.FoundryAutomationRefusal{Reason: model.FoundryAutomationLimit,
				Detail: fmt.Sprintf("the workspace has %d agents, as many as it may; delete one first", count)}
		}
		_, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_automations
  (id, workspace_id, owner_user_id, name, description, spec, trigger_kind, trigger_target, status, client_token)
VALUES (?, ?, ?, ?, ?, CAST(? AS JSON), ?, ?, 'needs_approval', ?)`,
			a.ID, a.WorkspaceID, a.OwnerUserID, a.Name, a.Description, string(a.Spec), a.TriggerKind, a.TriggerTarget, a.ClientToken)
		if isDuplicateKey(err) {
			return ErrConflict
		}
		return err
	})
}

func (s *mysqlDB) GetFoundryAutomation(ctx context.Context, workspaceID, id string) (*model.FoundryAutomation, error) {
	a, err := scanFoundryAutomation(s.db.QueryRowContext(ctx, "SELECT "+foundryAutomationColumns+`
FROM foundry_automations WHERE id=? AND workspace_id=?`, id, workspaceID))
	if err != nil {
		return nil, err
	}
	return a, s.withLastRun(ctx, a)
}

func (s *mysqlDB) GetFoundryAutomationByClientToken(ctx context.Context, workspaceID, ownerUserID, clientToken string) (*model.FoundryAutomation, error) {
	a, err := scanFoundryAutomation(s.db.QueryRowContext(ctx, "SELECT "+foundryAutomationColumns+`
FROM foundry_automations WHERE workspace_id=? AND owner_user_id=? AND client_token=?`, workspaceID, ownerUserID, clientToken))
	if err != nil {
		return nil, err
	}
	return a, s.withLastRun(ctx, a)
}

// ListFoundryAutomations returns the workspace's automations, most recently
// changed first, each with its newest run and when it last failed: all of
// them, as a workspace keeps at most foundry.automations.max_per_workspace.
// Their runs are read in three statements, whatever their number: the
// newest run's time and the newest failure's, each one index dive per
// automation (the history and outcome indexes), then those runs.
func (s *mysqlDB) ListFoundryAutomations(ctx context.Context, workspaceID string) ([]*model.FoundryAutomation, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryAutomationColumns+`
FROM foundry_automations WHERE workspace_id=? ORDER BY updated_at DESC, id DESC`, workspaceID)
	if err != nil {
		return nil, err
	}
	out, err := scanAll(rows, scanFoundryAutomation)
	if err != nil || len(out) == 0 {
		return out, err
	}
	byID := make(map[string]*model.FoundryAutomation, len(out))
	ids := make([]any, len(out))
	for i, a := range out {
		byID[a.ID], ids[i] = a, a.ID
	}
	in := idPlaceholders(len(ids))
	newest := func(failed bool) (map[string]time.Time, error) {
		where := ""
		if failed {
			where = " AND status='failed'"
		}
		rows, err := s.db.QueryContext(ctx, `SELECT automation_id, MAX(created_at) FROM foundry_automation_runs
WHERE automation_id IN (`+in+`)`+where+` GROUP BY automation_id`, ids...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		at := map[string]time.Time{}
		for rows.Next() {
			var id string
			var t time.Time
			if err := rows.Scan(&id, &t); err != nil {
				return nil, err
			}
			at[id] = t
		}
		return at, rows.Err()
	}
	failed, err := newest(true)
	if err != nil {
		return nil, err
	}
	for id, t := range failed {
		byID[id].LastFailedAt = &t
	}
	last, err := newest(false)
	if err != nil || len(last) == 0 {
		return out, err
	}
	conds, args := make([]string, 0, len(last)), make([]any, 0, 2*len(last))
	for id, t := range last {
		conds, args = append(conds, "(automation_id=? AND created_at=?)"), append(args, id, t)
	}
	runs, err := s.db.QueryContext(ctx, "SELECT "+foundryAutomationRunColumns+`
FROM foundry_automation_runs WHERE `+strings.Join(conds, " OR "), args...)
	if err != nil {
		return nil, err
	}
	found, err := scanAll(runs, func(r rowScanner) (*model.FoundryAutomationRun, error) { return scanFoundryAutomationRun(r, false) })
	if err != nil {
		return nil, err
	}
	// Two runs made in the same microsecond: the newest is the greater id,
	// as withLastRun orders them.
	for _, r := range found {
		a := byID[r.AutomationID]
		if a.LastRun == nil || r.ID > a.LastRun.ID {
			a.LastRun = r
		}
	}
	return out, nil
}

// FoundryAutomationRunStats counts the workspace's runs created since
// since: by automation and status, with what they spent; by quarter hour
// and status; and the actions their Assistant steps prepared that still
// wait. Each statement reads the runs of that time by the day index, which
// the workspace's runs a day (foundry.automations.runs_per_day) bound, each
// joined to its automation by primary key, so runs a deletion has yet to
// reach (DeleteFoundryAutomation takes them a batch at a time after the
// automation) count nowhere; and a waiting action by its turn
// (foundry_agent_actions' payload key).
func (s *mysqlDB) FoundryAutomationRunStats(ctx context.Context, workspaceID string, since time.Time) (*model.FoundryAutomationRunStats, error) {
	out := &model.FoundryAutomationRunStats{ByAutomation: map[string]model.FoundryAutomationRunCounts{}}
	since = since.UTC()
	rows, err := s.db.QueryContext(ctx, `SELECT r.automation_id, r.status, COUNT(*), SUM(r.usd_micros) FROM foundry_automation_runs r
JOIN foundry_automations a ON a.id=r.automation_id
WHERE r.workspace_id=? AND r.created_at>=? GROUP BY r.automation_id, r.status`, workspaceID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, status string
		var n int
		var usd int64
		if err := rows.Scan(&id, &status, &n, &usd); err != nil {
			return nil, err
		}
		c := out.ByAutomation[id]
		c.Runs, c.USDMicros = c.Runs+n, c.USDMicros+usd
		switch model.FoundryAutomationRunStatus(status) {
		case model.FoundryAutomationRunSucceeded:
			c.Succeeded += n
		case model.FoundryAutomationRunFailed:
			c.Failed += n
		}
		out.ByAutomation[id] = c
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slots, err := s.db.QueryContext(ctx, `SELECT DATE_FORMAT(r.created_at, '%Y-%m-%d %H') AS hour, FLOOR(MINUTE(r.created_at) / 15) AS quarter,
       r.status, COUNT(*)
FROM foundry_automation_runs r JOIN foundry_automations a ON a.id=r.automation_id
WHERE r.workspace_id=? AND r.created_at>=? GROUP BY hour, quarter, r.status`, workspaceID, since)
	if err != nil {
		return nil, err
	}
	defer slots.Close()
	for slots.Next() {
		var hour, status string
		var quarter, n int
		if err := slots.Scan(&hour, &quarter, &status, &n); err != nil {
			return nil, err
		}
		at, err := time.ParseInLocation("2006-01-02 15", hour, time.UTC)
		if err != nil {
			return nil, fmt.Errorf("read a run's hour %q: %w", hour, err)
		}
		out.Slots = append(out.Slots, model.FoundryAutomationRunSlot{At: at.Add(time.Duration(quarter) * 15 * time.Minute),
			Status: model.FoundryAutomationRunStatus(status), Runs: n})
	}
	if err := slots.Err(); err != nil {
		return nil, err
	}
	waiting, err := s.db.QueryContext(ctx, `SELECT r.automation_id, COUNT(*) FROM foundry_automation_runs r
JOIN foundry_automations a ON a.id=r.automation_id
JOIN foundry_automation_run_nodes n ON n.run_id=r.id
JOIN foundry_agent_actions x ON x.turn_id=n.turn_id AND x.workspace_id=r.workspace_id
WHERE r.workspace_id=? AND r.created_at>=? AND n.turn_id IS NOT NULL AND x.status='prepared'
GROUP BY r.automation_id`, workspaceID, since)
	if err != nil {
		return nil, err
	}
	defer waiting.Close()
	for waiting.Next() {
		var id string
		var n int
		if err := waiting.Scan(&id, &n); err != nil {
			return nil, err
		}
		c := out.ByAutomation[id]
		c.Waiting = n
		out.ByAutomation[id] = c
	}
	return out, waiting.Err()
}

// withLastRun reads a's newest run, without its spec.
func (s *mysqlDB) withLastRun(ctx context.Context, a *model.FoundryAutomation) error {
	r, err := scanFoundryAutomationRun(s.db.QueryRowContext(ctx, "SELECT "+foundryAutomationRunColumns+`
FROM foundry_automation_runs WHERE automation_id=? ORDER BY created_at DESC, id DESC LIMIT 1`, a.ID), false)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil
	case err != nil:
		return err
	}
	a.LastRun = r
	return nil
}

// lockFoundryAutomation locks the workspace's automation: ErrNotFound when
// there is none.
func (s *mysqlDB) lockFoundryAutomation(ctx context.Context, workspaceID, id string) (*model.FoundryAutomation, error) {
	return scanFoundryAutomation(s.db.QueryRowContext(ctx, "SELECT "+foundryAutomationColumns+`
FROM foundry_automations WHERE id=? AND workspace_id=? FOR UPDATE`, id, workspaceID))
}

// UpdateFoundryAutomation edits the owner's automation at expected: a spec
// that changes (as JSON values, not bytes) waits for its owner's approval
// again, stopping it, unless it only lays the same steps out anew
// (LayoutOnly, which the caller decided against the spec at expected); a name
// or description alone changes nothing else, but for its workflows' names.
// Refusals are a FoundryAutomationRefusal: another's automation
// (FoundryAutomationNotOwner), another revision (FoundryAutomationChanged).
func (s *mysqlDB) UpdateFoundryAutomation(ctx context.Context, workspaceID, id, ownerUserID string, expected int64,
	u model.FoundryAutomationUpdate) (*model.FoundryAutomation, error) {
	if u.Name == nil && u.Description == nil && u.Spec == nil {
		return nil, fmt.Errorf("foundry automation update changes nothing")
	}
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		a, err := tx.lockFoundryAutomation(ctx, workspaceID, id)
		if err != nil {
			return err
		}
		if err := ownsFoundryAutomation(a, ownerUserID, expected); err != nil {
			return err
		}
		sets, args := []string{"revision=revision+1", "updated_at=NOW(6)"}, []any{}
		if u.Name != nil {
			sets, args = append(sets, "name=?"), append(args, *u.Name)
		}
		if u.Description != nil {
			sets, args = append(sets, "description=?"), append(args, *u.Description)
		}
		if u.Spec != nil {
			var same bool
			if err := tx.db.QueryRowContext(ctx, `SELECT spec = CAST(? AS JSON) FROM foundry_automations WHERE id=?`,
				string(u.Spec.JSON), id).Scan(&same); err != nil {
				return err
			}
			switch {
			case same:
			case u.Spec.LayoutOnly:
				// The same steps, laid out anew: what was approved runs as it was.
				sets, args = append(sets, "spec=CAST(? AS JSON)"), append(args, string(u.Spec.JSON))
			default:
				sets = append(sets, "spec=CAST(? AS JSON)", "spec_revision=spec_revision+1", "trigger_kind=?", "trigger_target=?",
					"status='needs_approval'", "paused_reason=NULL", "paused_by_user_id=NULL", "paused_at=NULL", "next_fire_at=NULL",
					"cursor_at=NULL", "cursor_id=''", "backoff_until=NULL", "failures=0")
				args = append(args, string(u.Spec.JSON), u.Spec.TriggerKind, u.Spec.TriggerTarget)
			}
		}
		if _, err = tx.db.ExecContext(ctx, "UPDATE foundry_automations SET "+strings.Join(sets, ", ")+" WHERE id=?", append(args, id)...); err != nil {
			return err
		}
		if u.Name == nil {
			return nil
		}
		// Its workflows are named after it.
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_workflows SET name=? WHERE automation_id=?`, model.FoundryAutomationWorkflowName(*u.Name), id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetFoundryAutomation(ctx, workspaceID, id)
}

// ownsFoundryAutomation refuses another's automation, and a revision a has not.
func ownsFoundryAutomation(a *model.FoundryAutomation, ownerUserID string, expected int64) error {
	switch {
	case a.OwnerUserID != ownerUserID:
		return model.FoundryAutomationRefusal{Reason: model.FoundryAutomationNotOwner, Detail: "only its owner changes an agent"}
	case a.Revision != expected:
		return model.FoundryAutomationRefusal{Reason: model.FoundryAutomationChanged,
			Detail: fmt.Sprintf("the agent is at revision %d, not %d: read it again", a.Revision, expected)}
	}
	return nil
}

// activateFoundryAutomation is the SET of an automation becoming active,
// approved as it is (approved_at now, for a first parameter of true): no
// pause, no failures, its schedule's first time (the second parameter; nil
// for an event trigger, whose cursor starts now, so work that ended before
// fires nothing).
const activateFoundryAutomation = `status='active', paused_reason=NULL, paused_by_user_id=NULL, paused_at=NULL, failures=0, backoff_until=NULL,
    approved_spec_revision=spec_revision, approved_at=IF(?, NOW(6), approved_at), next_fire_at=?,
    cursor_at=IF(trigger_kind IN ` + foundryAutomationEventKinds + `, NOW(6), NULL), cursor_id='', checked_at=NULL, updated_at=NOW(6)`

// ApproveFoundryAutomation is its owner's click on the spec they read at
// expected: it becomes active, its schedule firing first at next (nil for
// any other trigger). Approving the approved spec again changes nothing.
// Refusals are those of UpdateFoundryAutomation.
func (s *mysqlDB) ApproveFoundryAutomation(ctx context.Context, workspaceID, id, ownerUserID string, expected int64, next *time.Time) (
	*model.FoundryAutomation, error) {
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		a, err := tx.lockFoundryAutomation(ctx, workspaceID, id)
		if err != nil {
			return err
		}
		if err := ownsFoundryAutomation(a, ownerUserID, expected); err != nil {
			return err
		}
		if a.Status != model.FoundryAutomationNeedsApproval {
			return nil
		}
		if (next != nil) != (a.TriggerKind == "schedule") {
			return fmt.Errorf("approve foundry automation %s: a schedule, and only a schedule, has its first time", id)
		}
		_, err = tx.db.ExecContext(ctx, "UPDATE foundry_automations SET "+activateFoundryAutomation+" WHERE id=?", true, utcOrNil(next), id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetFoundryAutomation(ctx, workspaceID, id)
}

// PauseFoundryAutomation stops the active automation's runs, as by: its
// owner, or an owner or admin of the workspace (FoundryAutomationNotAllowed
// otherwise). A paused one is returned as it is; one that waits for approval
// isn't running (FoundryAutomationNotActive). A live run goes on.
func (s *mysqlDB) PauseFoundryAutomation(ctx context.Context, workspaceID, id string, by model.FoundryAutomationActor) (*model.FoundryAutomation, error) {
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		a, err := tx.lockFoundryAutomation(ctx, workspaceID, id)
		switch {
		case err != nil:
			return err
		case a.OwnerUserID != by.UserID && !by.Manager:
			return model.FoundryAutomationRefusal{Reason: model.FoundryAutomationNotAllowed, Detail: "only its owner, or an owner or admin, pauses an agent"}
		case a.Status == model.FoundryAutomationPaused:
			return nil
		case a.Status != model.FoundryAutomationActive:
			return model.FoundryAutomationRefusal{Reason: model.FoundryAutomationNotActive, Detail: "the agent waits for its owner's approval, so it isn't running"}
		}
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_automations
SET status='paused', paused_reason='person', paused_by_user_id=?, paused_at=NOW(6), next_fire_at=NULL, cursor_at=NULL, cursor_id='', updated_at=NOW(6)
WHERE id=?`, by.UserID, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetFoundryAutomation(ctx, workspaceID, id)
}

// ResumeFoundryAutomation makes the owner's paused automation active again,
// as ApproveFoundryAutomation does, from now: what ended while it was paused
// fires nothing. An active one is returned as it is; one waiting for
// approval is FoundryAutomationUnapproved.
func (s *mysqlDB) ResumeFoundryAutomation(ctx context.Context, workspaceID, id, ownerUserID string, next *time.Time) (*model.FoundryAutomation, error) {
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		a, err := tx.lockFoundryAutomation(ctx, workspaceID, id)
		switch {
		case err != nil:
			return err
		case a.OwnerUserID != ownerUserID:
			return model.FoundryAutomationRefusal{Reason: model.FoundryAutomationNotOwner, Detail: "only its owner resumes an agent: it runs as them"}
		case a.Status == model.FoundryAutomationActive:
			return nil
		case a.Status == model.FoundryAutomationNeedsApproval:
			return model.FoundryAutomationRefusal{Reason: model.FoundryAutomationUnapproved, Detail: "the agent's changes wait for your approval: approve them to run it"}
		case (next != nil) != (a.TriggerKind == "schedule"):
			return fmt.Errorf("resume foundry automation %s: a schedule, and only a schedule, has its first time", id)
		}
		_, err = tx.db.ExecContext(ctx, "UPDATE foundry_automations SET "+activateFoundryAutomation+" WHERE id=?", false, utcOrNil(next), id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetFoundryAutomation(ctx, workspaceID, id)
}

// DeleteFoundryAutomation deletes the automation, as by (its owner, or an
// owner or admin), ending its live run, with the steps it was running and the
// Assistant turn it waits on, in the same write, finishing the workflow runs that run started,
// unassessed; then its runs and their steps, a batch at a time, so no one
// transaction holds a long history. Runs a crash leaves behind ended, and
// PruneFoundryAutomationRuns deletes them in time. Its workflows stay, with
// their runs, as history.
func (s *mysqlDB) DeleteFoundryAutomation(ctx context.Context, workspaceID, id string, by model.FoundryAutomationActor) error {
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		a, err := tx.lockFoundryAutomation(ctx, workspaceID, id)
		switch {
		case err != nil:
			return err
		case a.OwnerUserID != by.UserID && !by.Manager:
			return model.FoundryAutomationRefusal{Reason: model.FoundryAutomationNotAllowed, Detail: "only its owner, or an owner or admin, deletes an agent"}
		}
		live, err := tx.lockLiveFoundryAutomationRuns(ctx, []string{id})
		if err != nil {
			return err
		}
		if err := tx.cancelFoundryAutomationRuns(ctx, live, foundryAutomationRunsCancel{Run: "The automation was deleted.",
			Step: "The agent was deleted.", Turn: "the agent was deleted", Answer: "The agent was deleted before its run finished."}); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_automation_untracked WHERE automation_id=?`, id); err != nil {
			return err
		}
		_, err = tx.db.ExecContext(ctx, `DELETE FROM foundry_automations WHERE id=?`, id)
		return err
	})
	if err != nil {
		return err
	}
	for {
		deleted, err := s.deleteFoundryAutomationRuns(ctx, `SELECT id FROM foundry_automation_runs WHERE automation_id=? AND finished_at IS NOT NULL LIMIT ?`, id)
		if err != nil || deleted < foundryAutomationRunsBatch {
			return err
		}
	}
}

// PauseFoundryAutomationsOf pauses every active automation userID owns in
// the workspace, as one whose owner lost access: its host calls it in the
// transaction that removes the member (InTx); otherwise it runs in one of
// its own. The worker pauses one itself when it finds its owner can't act,
// but this stops them at once. One audit event records how many it paused,
// if any.
func (s *mysqlDB) PauseFoundryAutomationsOf(ctx context.Context, workspaceID, userID string) error {
	return s.inTx(ctx, func(tx *mysqlDB) error {
		res, err := tx.db.ExecContext(ctx, `UPDATE foundry_automations
SET status='paused', paused_reason='owner_lost_access', paused_by_user_id=NULL, paused_at=NOW(6), next_fire_at=NULL, cursor_at=NULL, cursor_id='',
    updated_at=NOW(6)
WHERE workspace_id=? AND owner_user_id=? AND status='active'`, workspaceID, userID)
		if err != nil {
			return err
		}
		paused, err := res.RowsAffected()
		if err != nil || paused == 0 {
			return err
		}
		return appendSystemAudit(ctx, tx.db, audit.Event{
			WorkspaceID: workspaceID, Action: audit.ActionAutomationsPausedOwnerLeft, Actor: audit.System{Worker: audit.WorkerAutomations},
			Resource: audit.Resource{Type: audit.ResourceTypeMember, ID: userID},
			Details:  audit.Details{Count: int(paused)},
		})
	})
}

func utcOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC()
}

func scanFoundryAutomation(scanner rowScanner) (*model.FoundryAutomation, error) {
	var a model.FoundryAutomation
	var spec, status string
	var approved sql.NullInt64
	var target, pausedReason, pausedBy, notice, clientToken sql.NullString
	var approvedAt, pausedAt, backoff, nextFire, cursorAt, checked sql.NullTime
	var cursorID string
	if err := scanner.Scan(&a.ID, &a.WorkspaceID, &a.OwnerUserID, &a.Name, &a.Description, &spec, &a.Revision, &a.SpecRevision, &approved,
		&approvedAt, &a.TriggerKind, &target, &status, &pausedReason, &pausedBy, &pausedAt, &a.Failures, &backoff,
		&nextFire, &cursorAt, &cursorID, &checked, &notice, &clientToken, &a.CreatedAt, &a.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	a.Spec, a.Status = json.RawMessage(spec), model.FoundryAutomationStatus(status)
	if approved.Valid {
		a.ApprovedSpecRevision = &approved.Int64
	}
	if pausedReason.Valid {
		reason := model.FoundryAutomationPause(pausedReason.String)
		a.PausedReason = &reason
	}
	if cursorAt.Valid {
		a.Cursor = &model.FoundryAutomationCursor{At: cursorAt.Time, ID: cursorID}
	}
	for _, f := range []struct {
		src sql.NullString
		dst **string
	}{{target, &a.TriggerTarget}, {pausedBy, &a.PausedByUserID}, {notice, &a.NoticeID}, {clientToken, &a.ClientToken}} {
		if f.src.Valid {
			*f.dst = &f.src.String
		}
	}
	for _, f := range []struct {
		src sql.NullTime
		dst **time.Time
	}{{approvedAt, &a.ApprovedAt}, {pausedAt, &a.PausedAt}, {backoff, &a.BackoffUntil}, {nextFire, &a.NextFireAt}, {checked, &a.CheckedAt}} {
		if f.src.Valid {
			*f.dst = &f.src.Time
		}
	}
	return &a, nil
}

// scanFoundryAutomationRun scans a run's columns, after its spec when
// withSpec.
func scanFoundryAutomationRun(scanner rowScanner, withSpec bool) (*model.FoundryAutomationRun, error) {
	var r model.FoundryAutomationRun
	var event, status string
	var spec, errText, thread, leaseOwner sql.NullString
	var leaseUntil, startedAt, finishedAt sql.NullTime
	dest := []any{&r.ID, &r.AutomationID, &r.WorkspaceID, &r.OwnerUserID, &r.SpecRevision, &r.TriggerKey, &event, &status, &errText,
		&thread, &leaseOwner, &leaseUntil, &r.Attempts, &r.NextAttemptAt, &r.USDMicros, &r.CreatedAt, &startedAt, &finishedAt}
	if withSpec {
		dest = append([]any{&spec}, dest...)
	}
	if err := scanner.Scan(dest...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r.TriggerEvent, r.Status = json.RawMessage(event), model.FoundryAutomationRunStatus(status)
	if spec.Valid {
		r.Spec = json.RawMessage(spec.String)
	}
	for _, f := range []struct {
		src sql.NullString
		dst **string
	}{{errText, &r.Error}, {thread, &r.ThreadID}, {leaseOwner, &r.LeaseOwner}} {
		if f.src.Valid {
			*f.dst = &f.src.String
		}
	}
	for _, f := range []struct {
		src sql.NullTime
		dst **time.Time
	}{{leaseUntil, &r.LeaseUntil}, {startedAt, &r.StartedAt}, {finishedAt, &r.FinishedAt}} {
		if f.src.Valid {
			*f.dst = &f.src.Time
		}
	}
	return &r, nil
}

func scanFoundryAutomationRunNode(scanner rowScanner) (*model.FoundryAutomationRunNode, error) {
	var n model.FoundryAutomationRunNode
	var status string
	var output, errText, turn, notification, job sql.NullString
	var finishedAt sql.NullTime
	if err := scanner.Scan(&n.RunID, &n.NodeID, &status, &output, &errText, &turn, &notification, &job, &n.USDMicros, &n.StartedAt, &finishedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	n.Status = model.FoundryAutomationNodeStatus(status)
	if output.Valid {
		n.Output = json.RawMessage(output.String)
	}
	for _, f := range []struct {
		src sql.NullString
		dst **string
	}{{errText, &n.Error}, {turn, &n.TurnID}, {notification, &n.NotificationID}, {job, &n.JobID}} {
		if f.src.Valid {
			*f.dst = &f.src.String
		}
	}
	if finishedAt.Valid {
		n.FinishedAt = &finishedAt.Time
	}
	return &n, nil
}
