package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func (s *mysqlDB) GetFoundryAgentTurn(ctx context.Context, workspaceID, id string) (*model.FoundryAgentTurn, error) {
	return scanFoundryAgentTurn(s.db.QueryRowContext(ctx, "SELECT "+foundryAgentTurnColumns+`
FROM foundry_agent_turns WHERE id=? AND workspace_id=?`, id, workspaceID))
}

// GetFoundryAgentTurnByClientToken returns the principal's turn sent with
// clientToken.
func (s *mysqlDB) GetFoundryAgentTurnByClientToken(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal,
	clientToken string) (*model.FoundryAgentTurn, error) {
	p, err := foundryAgentPrincipalColumns(principal)
	if err != nil {
		return nil, err
	}
	return scanFoundryAgentTurn(s.db.QueryRowContext(ctx, "SELECT "+foundryAgentTurnColumns+`
FROM foundry_agent_turns WHERE workspace_id=? AND user_id=? AND principal_kind=? AND client_token=?`, workspaceID, p.ID, p.Kind.String(), clientToken))
}

// ListFoundryAgentTurns returns the thread's newest limit turns, oldest first.
func (s *mysqlDB) ListFoundryAgentTurns(ctx context.Context, threadID string, limit int) ([]*model.FoundryAgentTurn, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryAgentTurnColumns+`
FROM foundry_agent_turns WHERE thread_id=? ORDER BY created_at DESC, id DESC LIMIT ?`, threadID, limit)
	if err != nil {
		return nil, err
	}
	out, err := scanAll(rows, scanFoundryAgentTurn)
	slices.Reverse(out)
	return out, err
}

// CancelFoundryAgentTurn ends the principal's held, queued or running turn as
// cancelled, charged what its attempts reported (closeFoundryAgentTurn). A live turn's end queues the thread's oldest held turn
// (endedFoundryAgentThread); a held turn's leaves the live one as it is.
// Cancelling a cancelled turn returns it; ErrConflict means it ended
// otherwise.
func (s *mysqlDB) CancelFoundryAgentTurn(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal, id string) (
	*model.FoundryAgentTurn, error) {
	return s.changeFoundryAgentTurn(ctx, workspaceID, principal, id, func(tx *mysqlDB, t *model.FoundryAgentTurn) (bool, error) {
		switch {
		case t.Status == model.FoundryAgentTurnCancelled:
			return false, nil
		case !t.Status.Live() && t.Status != model.FoundryAgentTurnHeld:
			return false, ErrConflict
		}
		if err := tx.closeFoundryAgentTurn(ctx, id, model.FoundryAgentTurnCancelled, ""); err != nil {
			return false, err
		}
		return true, tx.endedFoundryAgentThread(ctx, t.ThreadID)
	})
}

// EditFoundryAgentTurn gives the principal's held turn text in place of its
// message; a turn no longer held is refused (FoundryAgentTurnNotHeld). The
// caller checks text as a send's.
func (s *mysqlDB) EditFoundryAgentTurn(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal, id, text string) (
	*model.FoundryAgentTurn, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("foundry agent turn %s: an edit has text", id)
	}
	return s.changeFoundryAgentTurn(ctx, workspaceID, principal, id, func(tx *mysqlDB, t *model.FoundryAgentTurn) (bool, error) {
		if t.Status != model.FoundryAgentTurnHeld {
			return false, model.FoundryAgentRefusal{Reason: model.FoundryAgentTurnNotHeld,
				Detail: fmt.Sprintf("the message is %s, no longer waiting: it can't be edited", t.Status)}
		}
		_, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_turns SET input=? WHERE id=?`, text, id)
		return true, err
	})
}

// changeFoundryAgentTurn runs change on the principal's turn, holding its
// thread's lock, then its own, and returns the turn as change left it:
// read again when change reports it changed it. ErrNotFound when the turn
// isn't the principal's.
func (s *mysqlDB) changeFoundryAgentTurn(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal, id string,
	change func(tx *mysqlDB, t *model.FoundryAgentTurn) (bool, error)) (*model.FoundryAgentTurn, error) {
	p, err := foundryAgentPrincipalColumns(principal)
	if err != nil {
		return nil, err
	}
	threadID, err := s.foundryAgentTurnThread(ctx, id, &p, workspaceID)
	if err != nil {
		return nil, err
	}
	var out *model.FoundryAgentTurn
	err = s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.lockFoundryAgentThreadByID(ctx, threadID); err != nil {
			return err
		}
		t, err := scanFoundryAgentTurn(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentTurnColumns+`
FROM foundry_agent_turns WHERE id=? FOR UPDATE`, id))
		if err != nil {
			return err
		}
		changed, err := change(tx, t)
		switch {
		case err != nil:
			return err
		case !changed:
			out = t
			return nil
		}
		out, err = scanFoundryAgentTurn(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentTurnColumns+` FROM foundry_agent_turns WHERE id=?`, id))
		return err
	})
	return out, err
}

// ClaimFoundryAgentTurn leases the oldest due turn of claim.Runtime to workerID, deciding it
// under its workspace's lock as ClaimFoundryQuestion decides a question: a
// month that can't fit it fails it; a workspace running claim.Limits.Running
// turns, or whose reservations leave too little, defers it; otherwise it
// runs, reserving its cap. A turn of a deleted thread is cancelled, and one of
// a workspace that may start no work (Workspaces.Stopped) fails. Nil means
// none is due, or none of the first few could run. An attempt whose lease ran
// out is charged what it last reported (foundry_ai_spend).
func (s *mysqlDB) ClaimFoundryAgentTurn(ctx context.Context, workerID string, claim model.FoundryAgentClaim) (*model.FoundryAgentTurn, error) {
	if workerID == "" || claim.Runtime == "" || claim.Lease <= 0 || claim.Defer <= 0 || claim.Limits.Running < 1 ||
		claim.Runtime == model.FoundryAgentRuntimeAPI && claim.Automations.Running < 1 {
		return nil, fmt.Errorf("invalid foundry agent turn claim")
	}
	for range claimFoundryAgentTurnTries {
		var candidate, workspaceID, threadID string
		err := s.db.QueryRowContext(ctx, `SELECT id, workspace_id, thread_id FROM foundry_agent_turns WHERE runtime=? AND `+dueFoundryAgentTurn+`
ORDER BY next_attempt_at, id LIMIT 1`, string(claim.Runtime)).Scan(&candidate, &workspaceID, &threadID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("find a due foundry agent turn: %w", err)
		}
		var claimed *model.FoundryAgentTurn
		err = s.withTx(ctx, func(tx *mysqlDB) error {
			claimed = nil
			gone := tx.workspaces.Lock(ctx, tx.db, workspaceID)
			if gone != nil && !errors.Is(gone, ErrNotFound) {
				return gone
			}
			// The thread's lock before the turn's, as a send takes them: an
			// end queues the thread's oldest held turn.
			if err := tx.lockFoundryAgentThreadByID(ctx, threadID); err != nil {
				return err
			}
			t, err := scanFoundryAgentTurn(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentTurnColumns+`
FROM foundry_agent_turns WHERE id=? AND `+dueFoundryAgentTurn+` FOR UPDATE`, candidate))
			switch {
			case errors.Is(err, ErrNotFound):
				return nil
			case err != nil:
				return err
			case gone != nil:
				return tx.endFoundryAgentTurn(ctx, t, model.FoundryAgentTurnFailed, "the workspace was deleted")
			}
			var deleted bool
			if err := tx.db.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM foundry_agent_threads WHERE id=?`,
				t.ThreadID).Scan(&deleted); err != nil {
				return err
			}
			if deleted {
				return tx.endFoundryAgentTurn(ctx, t, model.FoundryAgentTurnCancelled, "the thread was deleted")
			}
			if stopped, err := tx.workStopped(ctx, t.WorkspaceID); err != nil {
				return err
			} else if stopped {
				return tx.endFoundryAgentTurn(ctx, t, model.FoundryAgentTurnFailed, planEnded)
			}
			// A turn is reserved against its own pool: people's or automations'.
			l, pool := claim.Limits, "Founder"
			automation := t.AutomationRunID != nil
			if automation {
				l, pool = claim.Automations, "agents"
			}
			var running int
			var settled, reserved int64
			if err := tx.db.QueryRowContext(ctx, `SELECT
  COUNT(CASE WHEN status='running' AND lease_until >= NOW(6) THEN 1 END),
  COALESCE(SUM(CASE WHEN charged_at >= ? THEN usd_micros END), 0),
  COALESCE(SUM(CASE WHEN charged_at >= ? THEN reserved_micros END), 0)
FROM foundry_agent_turns WHERE workspace_id=? AND id<>? AND (status='running' OR charged_at >= ?) AND (automation_run_id IS NOT NULL) = ?`,
				l.Since.UTC(), l.Since.UTC(), t.WorkspaceID, t.ID, l.Since.UTC(), automation).Scan(&running, &settled, &reserved); err != nil {
				return err
			}
			if !automation {
				// People's pool also pays for automation suggestions.
				var suggestions int64
				if err := tx.db.QueryRowContext(ctx, `SELECT `+foundryAutomationSuggestionsSpent, t.WorkspaceID, l.Since.UTC()).Scan(&suggestions); err != nil {
					return err
				}
				settled += suggestions
			}
			spent, err := tx.closeFoundryAISpendOf(ctx, t.ID)
			if err != nil {
				return err
			}
			spent = max(spent, t.Spend.USDMicros)
			own := spent + t.MaxUSDMicros
			switch {
			case !l.CapMicros.Allows(settled + own):
				return tx.endFoundryAgentTurn(ctx, t, model.FoundryAgentTurnFailed,
					fmt.Sprintf("the workspace has spent this month's $%.2f of %s", float64(l.CapMicros)/1e6, pool))
			case running >= l.Running || !l.CapMicros.Allows(settled+reserved+own):
				_, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_turns
SET status='queued', lease_owner=NULL, lease_until=NULL, usd_micros=?, reserved_micros=0,
    next_attempt_at=NOW(6) + INTERVAL ? MICROSECOND
WHERE id=?`, spent, claim.Defer.Microseconds(), t.ID)
				return err
			}
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_turns
SET status='running', attempts=attempts+1, lease_owner=?, lease_until=?, usd_micros=?,
    reserved_micros=max_usd_micros, charged_at=NOW(6), started_at=COALESCE(started_at, NOW(6))
WHERE id=?`, workerID, time.Now().UTC().Add(claim.Lease), spent, t.ID); err != nil {
				return err
			}
			claimed, err = scanFoundryAgentTurn(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentTurnColumns+` FROM foundry_agent_turns WHERE id=?`, t.ID))
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("claim foundry agent turn: %w", err)
		}
		if claimed != nil {
			return claimed, nil
		}
	}
	return nil, nil
}

// endFoundryAgentTurn ends a live turn of the locked thread for good
// (closeFoundryAgentTurn), and queues the thread's oldest held turn.
func (s *mysqlDB) endFoundryAgentTurn(ctx context.Context, t *model.FoundryAgentTurn, status model.FoundryAgentTurnStatus, why string) error {
	if err := s.closeFoundryAgentTurn(ctx, t.ID, status, why); err != nil {
		return err
	}
	return s.endedFoundryAgentThread(ctx, t.ThreadID)
}

// closeFoundryAgentTurn ends the turn id, whose lock the caller holds, with
// status and, when it is given, why. It is charged what its attempts
// reported, a running one's last report included: that attempt loses its
// lease, stops, and records nothing more of the turn.
func (s *mysqlDB) closeFoundryAgentTurn(ctx context.Context, id string, status model.FoundryAgentTurnStatus, why string) error {
	spent, err := s.closeFoundryAISpendOf(ctx, id)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE foundry_agent_turns
SET status=?, error=COALESCE(?, error), lease_owner=NULL, lease_until=NULL, usd_micros=GREATEST(usd_micros, ?), reserved_micros=0,
    finished_at=NOW(6)
WHERE id=?`, string(status), nullString(why), spent, id)
	return err
}

// cancelFoundryAgentTurns cancels the held, queued and running turns that
// match, a condition on args, for why, when it is given: each as
// closeFoundryAgentTurn ends one.
func (s *mysqlDB) cancelFoundryAgentTurns(ctx context.Context, why, match string, args ...any) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM foundry_agent_turns
WHERE `+match+` AND status IN ('held', 'queued', 'running') ORDER BY id FOR UPDATE`, args...)
	if err != nil {
		return err
	}
	turns, err := scanStrings(rows)
	if err != nil {
		return err
	}
	for _, id := range turns {
		if err := s.closeFoundryAgentTurn(ctx, id, model.FoundryAgentTurnCancelled, why); err != nil {
			return err
		}
	}
	return nil
}

// RenewFoundryAgentTurnLease extends the lease; ErrNotFound means workerID
// lost it, to another worker, a cancel or the thread's deletion.
func (s *mysqlDB) RenewFoundryAgentTurnLease(ctx context.Context, id, workerID string, lease time.Duration) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_agent_turns SET lease_until=?`+ownedFoundryAgentTurn,
		time.Now().UTC().Add(lease), id, workerID)
}

// AppendFoundryAgentEvents stores events after the turn's newest while
// workerID holds its lease; ErrNotFound means it lost it, and nothing was
// stored.
func (s *mysqlDB) AppendFoundryAgentEvents(ctx context.Context, id, workerID string, events []json.RawMessage) error {
	if len(events) == 0 {
		return nil
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.ownFoundryAgentTurn(ctx, id, workerID); err != nil {
			return err
		}
		return tx.appendFoundryAgentEvents(ctx, id, events)
	})
}

// FinishFoundryAgentText stores events, the text a model call of the turn
// ended with, after the turn's newest, and deletes the call's text_delta
// events, which they supersede: one transaction, while workerID holds the
// lease, so a reader sees the deltas or the text, never neither. A poller
// past some of the deltas reads on from the text. ErrNotFound means the
// lease was lost, and nothing changed.
func (s *mysqlDB) FinishFoundryAgentText(ctx context.Context, id, workerID string, step int, events []json.RawMessage) error {
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.ownFoundryAgentTurn(ctx, id, workerID); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_agent_events
WHERE turn_id=? AND JSON_UNQUOTE(JSON_EXTRACT(event, '$.type'))='text_delta' AND JSON_EXTRACT(event, '$.step')=?`, id, step); err != nil {
			return err
		}
		if len(events) == 0 {
			return nil
		}
		return tx.appendFoundryAgentEvents(ctx, id, events)
	})
}

// ownFoundryAgentTurn locks the turn while workerID holds its lease. A
// transaction that also locks the turn's thread locks the thread first
// (lockFoundryAgentThreadByID), as sends, cancels, claims and ends do, or the
// two orders deadlock.
func (s *mysqlDB) ownFoundryAgentTurn(ctx context.Context, id, workerID string) error {
	var held string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM foundry_agent_turns`+ownedFoundryAgentTurn+` FOR UPDATE`, id, workerID).Scan(&held)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// appendFoundryAgentEvents stores events after the locked turn's newest.
func (s *mysqlDB) appendFoundryAgentEvents(ctx context.Context, id string, events []json.RawMessage) error {
	var last int
	if err := s.db.QueryRowContext(ctx, `SELECT last_seq FROM foundry_agent_turns WHERE id=? FOR UPDATE`, id).Scan(&last); err != nil {
		return err
	}
	args := make([]any, 0, 3*len(events))
	for i, e := range events {
		args = append(args, id, last+1+i, string(e))
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_agent_events (turn_id, seq, event) VALUES `+
		strings.TrimSuffix(strings.Repeat("(?, ?, ?), ", len(events)), ", "), args...); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_agent_turns SET last_seq=? WHERE id=?`, last+len(events), id)
	return err
}

// ListFoundryAgentEvents returns up to limit of the turn's events after
// afterSeq, in order.
func (s *mysqlDB) ListFoundryAgentEvents(ctx context.Context, turnID string, afterSeq, limit int) ([]model.FoundryAgentEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, event, created_at FROM foundry_agent_events
WHERE turn_id=? AND seq > ? ORDER BY seq LIMIT ?`, turnID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.FoundryAgentEvent
	for rows.Next() {
		var e model.FoundryAgentEvent
		var event string
		if err := rows.Scan(&e.Seq, &event, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.Event = json.RawMessage(event)
		out = append(out, e)
	}
	return out, rows.Err()
}

// AppendFoundryAgentMessages adds messages to the end of the turn's thread's
// transcript while workerID holds the turn's lease, numbering them; it keeps
// the thread's newest keep messages. ErrNotFound means the lease was lost.
func (s *mysqlDB) AppendFoundryAgentMessages(ctx context.Context, turnID, workerID string, messages []model.FoundryAgentMessage, keep int) error {
	if len(messages) == 0 {
		return nil
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.ownFoundryAgentTurn(ctx, turnID, workerID); err != nil {
			return err
		}
		return tx.appendFoundryAgentMessages(ctx, turnID, messages, keep)
	})
}

// appendFoundryAgentMessages is AppendFoundryAgentMessages for the locked
// turn.
func (s *mysqlDB) appendFoundryAgentMessages(ctx context.Context, turnID string, messages []model.FoundryAgentMessage, keep int) error {
	var threadID string
	var last int
	if err := s.db.QueryRowContext(ctx, `SELECT t.thread_id, COALESCE((SELECT MAX(seq) FROM foundry_agent_messages m WHERE m.thread_id = t.thread_id), 0)
FROM foundry_agent_turns t WHERE t.id=?`, turnID).Scan(&threadID, &last); err != nil {
		return err
	}
	args := make([]any, 0, 6*len(messages))
	for i, m := range messages {
		args = append(args, threadID, last+1+i, turnID, string(m.Role), string(m.Content), m.EstTokens)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_agent_messages (thread_id, seq, turn_id, role, content, est_tokens) VALUES `+
		strings.TrimSuffix(strings.Repeat("(?, ?, ?, ?, ?, ?), ", len(messages)), ", "), args...); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM foundry_agent_messages WHERE thread_id=? AND seq <= ?`, threadID, last+len(messages)-keep)
	return err
}

// ListFoundryAgentMessages returns the thread's transcript, oldest first.
func (s *mysqlDB) ListFoundryAgentMessages(ctx context.Context, threadID string) ([]model.FoundryAgentMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, turn_id, role, content, est_tokens FROM foundry_agent_messages
WHERE thread_id=? ORDER BY seq`, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.FoundryAgentMessage
	for rows.Next() {
		var m model.FoundryAgentMessage
		var role, content string
		if err := rows.Scan(&m.Seq, &m.TurnID, &role, &content, &m.EstTokens); err != nil {
			return nil, err
		}
		m.Role, m.Content = model.FoundryAgentRole(role), json.RawMessage(content)
		out = append(out, m)
	}
	return out, rows.Err()
}

// SettleFoundryAgentTurn ends workerID's attempt with o, releasing its
// reservation and adding what it spent; ErrNotFound means it lost the lease.
// A turn that ends for good (not a retry) is its thread's last activity, and
// queues the thread's oldest held turn once the thread is free, in the same
// transaction (endedFoundryAgentThread).
func (s *mysqlDB) SettleFoundryAgentTurn(ctx context.Context, id, workerID string, o model.FoundryAgentTurnOutcome) error {
	if err := o.Validate(); err != nil {
		return fmt.Errorf("settle foundry agent turn %s: %w", id, err)
	}
	if o.RetryAt != nil {
		given := 0
		if o.Uncounted {
			given = 1
		}
		return execOrNotFound(ctx, s.db, `UPDATE foundry_agent_turns
SET status='queued', lease_owner=NULL, lease_until=NULL, next_attempt_at=?, attempts=attempts-?, error=?, reserved_micros=0,
    usd_micros=usd_micros+?, input_tokens=input_tokens+?, output_tokens=output_tokens+?, steps=steps+?`+ownedFoundryAgentTurn,
			o.RetryAt.UTC(), given, nullString(o.Error), o.Spend.USDMicros, o.Spend.InputTokens, o.Spend.OutputTokens, o.Steps, id, workerID)
	}
	threadID, err := s.foundryAgentTurnThread(ctx, id, nil, "")
	if err != nil {
		return err
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.lockFoundryAgentThreadByID(ctx, threadID); err != nil {
			return err
		}
		if err := execOrNotFound(ctx, tx.db, `UPDATE foundry_agent_turns
SET status=?, error=?, lease_owner=NULL, lease_until=NULL, reserved_micros=0, finished_at=NOW(6),
    usd_micros=usd_micros+?, input_tokens=input_tokens+?, output_tokens=output_tokens+?, steps=steps+?`+ownedFoundryAgentTurn,
			string(o.Status), nullString(o.Error), o.Spend.USDMicros, o.Spend.InputTokens, o.Spend.OutputTokens, o.Steps, id, workerID); err != nil {
			return err
		}
		return tx.endedFoundryAgentThread(ctx, threadID)
	})
}

// SetFoundryAgentThreadSession keeps, as the turn's thread's, the session of
// its helper's CLI that the thread's next turn resumes, while workerID holds
// the turn's lease; empty forgets it. ErrNotFound means the lease was lost.
func (s *mysqlDB) SetFoundryAgentThreadSession(ctx context.Context, turnID, workerID, sessionID string) error {
	if len(sessionID) > 128 {
		return fmt.Errorf("foundry agent session id is longer than 128 bytes")
	}
	threadID, err := s.foundryAgentTurnThread(ctx, turnID, nil, "")
	if err != nil {
		return err
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		// The thread's lock before the turn's, as every path takes them.
		if err := tx.lockFoundryAgentThreadByID(ctx, threadID); err != nil {
			return err
		}
		if err := tx.ownFoundryAgentTurn(ctx, turnID, workerID); err != nil {
			return err
		}
		_, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_threads SET runtime_session_id=? WHERE id=?`, nullString(sessionID), threadID)
		return err
	})
}

// EndUnclaimedFoundryAgentTurns fails runtime's turns that waited for a
// claim since before, with why: queued and due since then, or running under
// a lease that ran out then. Only a helper's runtime: Foundry's worker
// claims its own. Each end queues its thread's oldest
// held turn, which then waits for a claim in turn. It returns how many it
// ended.
func (s *mysqlDB) EndUnclaimedFoundryAgentTurns(ctx context.Context, runtime model.FoundryAgentRuntime, before time.Time, why string) (int64, error) {
	if !runtime.Subscription() || why == "" {
		return 0, fmt.Errorf("end unclaimed foundry agent turns: a helper's runtime, and why")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, thread_id FROM foundry_agent_turns WHERE runtime=? AND `+unclaimedFoundryAgentTurn,
		string(runtime), before.UTC(), before.UTC())
	if err != nil {
		return 0, err
	}
	type unclaimed struct{ id, threadID string }
	var turns []unclaimed
	for rows.Next() {
		var u unclaimed
		if err := rows.Scan(&u.id, &u.threadID); err != nil {
			rows.Close()
			return 0, err
		}
		turns = append(turns, u)
	}
	if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	var ended int64
	for _, u := range turns {
		err := s.withTx(ctx, func(tx *mysqlDB) error {
			if err := tx.lockFoundryAgentThreadByID(ctx, u.threadID); err != nil {
				return err
			}
			// Claimed since it was read: it stays.
			t, err := scanFoundryAgentTurn(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentTurnColumns+`
FROM foundry_agent_turns WHERE id=? AND `+unclaimedFoundryAgentTurn+` FOR UPDATE`, u.id, before.UTC(), before.UTC()))
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			ended++
			return tx.endFoundryAgentTurn(ctx, t, model.FoundryAgentTurnFailed, why)
		})
		if err != nil {
			return ended, err
		}
	}
	return ended, nil
}
