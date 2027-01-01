package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// DueFoundryAutomationSchedules returns up to limit active schedules whose
// time came, outside a backoff, earliest first. None of a workspace that may
// start no work (Workspaces.Stopped): one whose time came meanwhile fires
// once when it may again.
func (s *mysqlDB) DueFoundryAutomationSchedules(ctx context.Context, limit int) ([]*model.FoundryAutomation, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryAutomationColumns+`
FROM foundry_automations WHERE status='active' AND next_fire_at <= NOW(6) AND (backoff_until IS NULL OR backoff_until <= NOW(6))
  AND NOT `+s.workspaces.Stopped("foundry_automations.workspace_id")+`
ORDER BY next_fire_at, id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundryAutomation)
}

// WatchedFoundryAutomations returns up to limit active event triggers that
// haven't looked for ended work in every, outside a backoff, those that
// looked longest ago first. None of a workspace that may start no work
// (Workspaces.Stopped).
func (s *mysqlDB) WatchedFoundryAutomations(ctx context.Context, every time.Duration, limit int) ([]*model.FoundryAutomation, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryAutomationColumns+`
FROM foundry_automations WHERE status='active' AND trigger_kind IN `+foundryAutomationEventKinds+`
  AND (checked_at IS NULL OR checked_at <= NOW(6) - INTERVAL ? MICROSECOND) AND (backoff_until IS NULL OR backoff_until <= NOW(6))
  AND NOT `+s.workspaces.Stopped("foundry_automations.workspace_id")+`
ORDER BY checked_at IS NOT NULL, checked_at, id LIMIT ?`, every.Microseconds(), limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundryAutomation)
}

// FindFoundryAutomationEnded returns up to limit rows of the work a's event
// trigger listens to that ended after its cursor and at least settle ago, in
// cursor order, each with how it ended: syncs of its connector, loads and
// drafts (not revisions) of its ontology, documents that arrived in its set.
// Each is read through its target's own index, bounded to what was created
// within foundryAutomationLookBack of the cursor.
//
// Waiting settle before a row counts lets every transaction that set an end
// time before it commit first: the cursor then never passes a row that
// becomes visible later with an earlier end time. Rows a fire passes without
// a run (another outcome, a load that failed) move the cursor all the same.
//
// A sync or a load an automation's run started, or a document a sync it
// started wrote, comes with that run (FoundryAutomationEnded.Cause), read by
// its primary key, so the trigger can tell work its own automation set off.
//
// reviews_waiting reads state, not ended work: zero rows, or one, the
// ontology's current load with its open review cards (Rows), once its review
// index is whole and its count fresh (counted_at = dirty_at), at the later of
// its dirty_at and the cursor, so the cursor never moves back. It ignores
// settle and limit, and returns the row whatever the cursor names: the worker
// decides whether it fires.
func (s *mysqlDB) FindFoundryAutomationEnded(ctx context.Context, a *model.FoundryAutomation, settle time.Duration, limit int) ([]model.FoundryAutomationEnded, error) {
	if a.Status != model.FoundryAutomationActive || a.Cursor == nil || a.TriggerTarget == nil {
		return nil, fmt.Errorf("foundry automation %s watches nothing", a.ID)
	}
	// Work no automation starts has no cause.
	const caused = `w.started_by_automation_run_id, w.automation_chain_depth, r.automation_id,
  JSON_EXTRACT(r.trigger_event, '$.caused_by_automations')`
	const causeless = `NULL, NULL, NULL, NULL`
	const byRun = ` LEFT JOIN foundry_automation_runs r ON r.id = w.started_by_automation_run_id`
	scan := func(r rowScanner) (model.FoundryAutomationEnded, error) {
		var e model.FoundryAutomationEnded
		var rowsSynced, depth sql.NullInt64
		var runID, automationID, chain sql.NullString
		if err := r.Scan(&e.Cursor.At, &e.Cursor.ID, &e.Outcome, &rowsSynced, &runID, &depth, &automationID, &chain); err != nil {
			return e, err
		}
		if rowsSynced.Valid {
			e.Rows = &rowsSynced.Int64
		}
		if !runID.Valid {
			return e, nil
		}
		// A run deleted since (pruned, or its automation's) leaves the depth.
		e.Cause = &model.FoundryAutomationCause{RunID: runID.String, AutomationID: automationID.String, Depth: int(depth.Int64)}
		if chain.Valid {
			if err := json.Unmarshal([]byte(chain.String), &e.Cause.Chain); err != nil {
				return e, fmt.Errorf("foundry automation run %s: its chain: %w", runID.String, err)
			}
		}
		return e, nil
	}
	var q string
	switch a.TriggerKind {
	case "reviews_waiting":
		// The review row is rl: byRun's r is the automation run.
		rows, err := s.db.QueryContext(ctx, `SELECT GREATEST(rl.dirty_at, CAST(? AS DATETIME(6))), rl.load_id, '', rl.open_cards, `+caused+`
FROM foundry_ontologies o
JOIN foundry_review_loads rl ON rl.load_id = o.current_load_id
JOIN foundry_loads w ON w.id = rl.load_id`+byRun+`
WHERE o.id=? AND o.workspace_id=? AND o.deleted_at IS NULL AND `+foundryReviewIndexed("rl")+` AND rl.counted_at = rl.dirty_at`,
			a.Cursor.At.UTC(), *a.TriggerTarget, a.WorkspaceID)
		if err != nil {
			return nil, err
		}
		return scanAll(rows, scan)
	case "sync_finished":
		q = `SELECT w.finished_at, w.id, w.status, w.rows_synced, ` + caused + ` FROM connector_syncs w` + byRun + `
WHERE w.connector_id=? AND w.workspace_id=? AND w.created_at >= ? AND w.status IN ('succeeded', 'failed')`
	case "load_ready":
		q = `SELECT w.finished_at, w.id, w.status, NULL, ` + caused + ` FROM foundry_loads w` + byRun + `
WHERE w.ontology_id=? AND w.workspace_id=? AND w.created_at >= ? AND w.finished_at IS NOT NULL`
	case "generation_finished":
		// A draft's: neither a revision nor a proposal, which drafts no version.
		q = `SELECT w.finished_at, w.id, w.status, NULL, ` + causeless + ` FROM foundry_ontology_generations w
WHERE w.ontology_id=? AND w.workspace_id=? AND w.created_at >= ? AND w.status IN ('succeeded', 'failed')
  AND JSON_EXTRACT(w.input, '$.revise') IS NULL AND JSON_EXTRACT(w.input, '$.propose') IS NULL`
	case "document_arrived":
		q = `SELECT w.uploaded_at AS finished_at, w.id, w.status, NULL, ` + caused + ` FROM foundry_documents w` + byRun + `
WHERE w.set_id=? AND w.workspace_id=? AND w.created_at >= ? AND w.status='uploaded' AND w.uploaded_at IS NOT NULL`
	default:
		return nil, fmt.Errorf("foundry automation %s: no ended work of trigger %q", a.ID, a.TriggerKind)
	}
	end := "w.finished_at"
	if a.TriggerKind == "document_arrived" {
		end = "w.uploaded_at"
	}
	q += ` AND ` + end + ` <= NOW(6) - INTERVAL ? MICROSECOND AND (` + end + ` > ? OR (` + end + ` = ? AND w.id > ?))
ORDER BY ` + end + `, w.id LIMIT ?`
	rows, err := s.db.QueryContext(ctx, q, *a.TriggerTarget, a.WorkspaceID, a.Cursor.At.Add(-foundryAutomationLookBack), settle.Microseconds(),
		a.Cursor.At, a.Cursor.At, a.Cursor.ID, limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scan)
}

// TouchFoundryAutomation records that the automation looked for ended work.
func (s *mysqlDB) TouchFoundryAutomation(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_automations SET checked_at=NOW(6) WHERE id=?`, id)
	return err
}

// FireFoundryAutomation moves the automation on as f says and queues f.Run,
// in one write under the automation's lock, unless it is no longer active
// or another fire moved it first (FoundryAutomationFiredLost). A schedule
// that fires while a run is live, or past its workspace's runs of the day,
// records its run as skipped; work an event trigger found waits while a run
// is live (FoundryAutomationFiredWaiting), and past the runs of the day
// records it skipped. A trigger key already used moves it on with no run:
// the fire was delivered before. Each run it stores, queued or skipped, is
// recorded in the audit log (automation_run_triggered), for the
// automation's owner.
func (s *mysqlDB) FireFoundryAutomation(ctx context.Context, f model.FoundryAutomationFire, limits model.FoundryAutomationLimits) (
	model.FoundryAutomationFired, error) {
	if f.Run != nil && (f.Run.ID == "" || f.Run.TriggerKey == "" || len(f.Run.TriggerEvent) == 0 || f.TriggerNodeID == "") {
		return "", fmt.Errorf("foundry automation run is incomplete")
	}
	if f.Skip != "" && f.Run == nil {
		return "", fmt.Errorf("foundry automation fire skips no run")
	}
	var fired model.FoundryAutomationFired
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		// A fire that may queue a run takes the workspace's lock first, as
		// foundryAutomationRoom's count needs.
		if f.Run != nil {
			if err := tx.workspaces.Lock(ctx, tx.db, f.WorkspaceID); err != nil {
				return err
			}
		}
		a, err := tx.lockFoundryAutomation(ctx, f.WorkspaceID, f.AutomationID)
		if errors.Is(err, ErrNotFound) {
			fired = model.FoundryAutomationFiredLost
			return nil
		}
		if err != nil {
			return err
		}
		var move string
		var moveArgs []any
		switch adv := f.Advance.(type) {
		case model.FoundryScheduleAdvance:
			if a.Status != model.FoundryAutomationActive || a.NextFireAt == nil || !a.NextFireAt.Equal(adv.Due) {
				fired = model.FoundryAutomationFiredLost
				return nil
			}
			move, moveArgs = "next_fire_at=?", []any{adv.Next.UTC()}
		case model.FoundryCursorAdvance:
			if a.Status != model.FoundryAutomationActive || a.Cursor == nil || *a.Cursor != adv.From {
				fired = model.FoundryAutomationFiredLost
				return nil
			}
			move, moveArgs = "cursor_at=?, cursor_id=?", []any{adv.To.At.UTC(), adv.To.ID}
		default:
			return fmt.Errorf("fire foundry automation %s: no advance", f.AutomationID)
		}
		moveOn := func() error {
			_, err := tx.db.ExecContext(ctx, "UPDATE foundry_automations SET "+move+", checked_at=NOW(6) WHERE id=?", append(moveArgs, a.ID)...)
			return err
		}
		// record stores f.Run with status (and why, for a skipped one) and
		// records it in the audit log, for the automation's owner, then moves
		// the automation on.
		record := func(status model.FoundryAutomationRunStatus, why, triggerNodeID string, triggerOutput json.RawMessage) error {
			if err := tx.insertFoundryAutomationRun(ctx, f.Run, string(status), why, triggerNodeID, triggerOutput); err != nil {
				return err
			}
			if err := appendSystemAudit(ctx, tx.db, audit.Event{
				WorkspaceID: a.WorkspaceID, Action: audit.ActionAutomationRunTriggered,
				Actor:    audit.System{Worker: audit.WorkerAutomations, OnBehalfOf: a.OwnerUserID},
				Resource: audit.Resource{Type: audit.ResourceTypeAutomation, ID: a.ID, Name: a.Name},
				Details:  audit.Details{Fields: map[string]string{"trigger_kind": a.TriggerKind, "status": string(status), "run_id": f.Run.ID}},
			}); err != nil {
				return err
			}
			return moveOn()
		}
		if f.Run == nil {
			fired = model.FoundryAutomationFiredMoved
			return moveOn()
		}
		var used int
		if err := tx.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_automation_runs WHERE automation_id=? AND trigger_key=?`,
			a.ID, f.Run.TriggerKey).Scan(&used); err != nil {
			return err
		}
		if used > 0 {
			fired = model.FoundryAutomationFiredMoved
			return moveOn()
		}
		if f.Skip != "" {
			// Work that would loop is recorded skipped at once: it never
			// waits for a live run, nor counts toward the day's.
			fired = model.FoundryAutomationFiredSkipped
			return record(model.FoundryAutomationRunSkipped, f.Skip, "", nil)
		}
		refusal, err := tx.foundryAutomationRoom(ctx, a, limits)
		if err != nil {
			return err
		}
		_, schedule := f.Advance.(model.FoundryScheduleAdvance)
		switch {
		case refusal != nil && refusal.Reason == model.FoundryAutomationBusy && !schedule:
			fired = model.FoundryAutomationFiredWaiting
			_, err := tx.db.ExecContext(ctx, `UPDATE foundry_automations SET checked_at=NOW(6) WHERE id=?`, a.ID)
			return err
		case refusal != nil:
			fired = model.FoundryAutomationFiredSkipped
			why := "Skipped: the run before it was still going."
			if refusal.Reason == model.FoundryAutomationRunsPerDay {
				why = "Skipped: the workspace's agents ran as many times as they may in 24 hours."
			}
			return record(model.FoundryAutomationRunSkipped, why, "", nil)
		}
		fired = model.FoundryAutomationFiredQueued
		return record(model.FoundryAutomationRunQueued, "", f.TriggerNodeID, f.TriggerOutput)
	})
	return fired, err
}
