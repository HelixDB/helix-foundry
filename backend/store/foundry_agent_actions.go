package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// RecordFoundryAgentAction stores a, prepared by the turn workerID holds, and
// the event card makes of it, together. The same payload prepared again in
// the turn (a replayed attempt) returns the action already stored, and no
// event. A thread waits on at most maxPending live cards
// (FoundryAgentTooManyCards). An automation's turn records an action its
// owner approved for the step as executing, decided by them (DecidedBy):
// it runs at once, waiting on no one, and FinishFoundryAgentAction ends it.
// a's principal is its turn's, and its approval the one that principal
// takes (ValidateApproval): a bot's action is a proposal, prepared with no
// confirmation, which only an owner or admin runs
// (ClaimFoundryAgentProposal). ErrNotFound means the lease was lost.
func (s *mysqlDB) RecordFoundryAgentAction(ctx context.Context, workerID string, a *model.FoundryAgentAction, maxPending int,
	card func(*model.FoundryAgentAction) (json.RawMessage, error)) (*model.FoundryAgentAction, error) {
	approved := a.Status == model.FoundryAgentActionExecuting
	if err := a.ValidateApproval(); err != nil {
		return nil, err
	}
	_, bot := a.Principal.(model.AgentBot)
	if a.ID == "" || a.TurnID == "" || !approved && a.Status != model.FoundryAgentActionPrepared || len(a.PayloadHash) != 64 ||
		approved && (a.DecidedBy == nil || bot) {
		return nil, fmt.Errorf("foundry agent action is incomplete, or a bot's approved by no one")
	}
	p := a.Principal.Access()
	var confirmationID, keyID any
	var sealed []byte
	if c, ok := a.Approval.(model.PersonApproval); ok {
		confirmationID, sealed, keyID = c.ConfirmationID, c.TokenSealed, c.KeyID
	}
	var out *model.FoundryAgentAction
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.ownFoundryAgentTurn(ctx, a.TurnID, workerID); err != nil {
			return err
		}
		var kind, owner string
		if err := tx.db.QueryRowContext(ctx, `SELECT principal_kind, user_id FROM foundry_agent_turns WHERE id=?`, a.TurnID).Scan(&kind, &owner); err != nil {
			return err
		}
		if kind != p.Kind.String() || owner != p.ID {
			return fmt.Errorf("foundry agent action %s is not its turn's principal's", a.ID)
		}
		existing, err := scanFoundryAgentAction(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+`
FROM foundry_agent_actions WHERE turn_id=? AND payload_hash=?`, a.TurnID, a.PayloadHash))
		switch {
		case err == nil:
			out = existing
			return nil
		case !errors.Is(err, ErrNotFound):
			return err
		}
		var pending int
		if err := tx.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_agent_actions
WHERE thread_id=? AND status='prepared' AND expires_at > NOW(6)`, a.ThreadID).Scan(&pending); err != nil {
			return err
		}
		if pending >= maxPending && !approved {
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentTooManyCards,
				Detail: fmt.Sprintf("%d actions already wait for the person; let them run or dismiss those first", pending)}
		}
		if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_agent_actions
  (id, turn_id, thread_id, workspace_id, principal_kind, user_id, operation, target, payload, payload_hash, display, target_named_by_user,
   confirmation_id, confirmation_token_sealed, confirmation_key_id, status, expires_at, decided_by, decided_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, IF(?, NOW(6), NULL))`,
			a.ID, a.TurnID, a.ThreadID, a.WorkspaceID, p.Kind.String(), p.ID, a.Operation, a.Target, string(a.Payload), a.PayloadHash, string(a.Display),
			a.TargetNamedByUser, confirmationID, sealed, keyID, string(a.Status), a.ExpiresAt.UTC(), a.DecidedBy, approved); err != nil {
			return err
		}
		if out, err = scanFoundryAgentAction(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+`
FROM foundry_agent_actions WHERE id=?`, a.ID)); err != nil {
			return err
		}
		event, err := card(out)
		if err != nil {
			return err
		}
		return tx.appendFoundryAgentEvents(ctx, a.TurnID, []json.RawMessage{event})
	})
	return out, err
}

func (s *mysqlDB) GetFoundryAgentAction(ctx context.Context, workspaceID, id string) (*model.FoundryAgentAction, error) {
	return scanFoundryAgentAction(s.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+`
FROM foundry_agent_actions WHERE id=? AND workspace_id=?`, id, workspaceID))
}

// GetFoundryAgentActionByPayload returns the action a turn prepared for the
// payload payloadHash names: a turn prepares each payload once.
func (s *mysqlDB) GetFoundryAgentActionByPayload(ctx context.Context, turnID, payloadHash string) (*model.FoundryAgentAction, error) {
	return scanFoundryAgentAction(s.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+`
FROM foundry_agent_actions WHERE turn_id=? AND payload_hash=?`, turnID, payloadHash))
}

// ListFoundryAgentActions returns the thread's actions, oldest first.
func (s *mysqlDB) ListFoundryAgentActions(ctx context.Context, threadID string) ([]*model.FoundryAgentAction, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryAgentActionColumns+`
FROM foundry_agent_actions WHERE thread_id=? ORDER BY created_at, id`, threadID)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundryAgentAction)
}

// foundryAgentActionThread is the thread and principal of an action of the
// workspace: a person's own (principal names them), or any bot's (principal
// names the kind alone: a proposal is the workspace's to decide). It is read
// outside the transaction that then locks it: an action never changes
// thread or principal, and a read inside would fix the transaction's
// snapshot before the thread's lock (busyFoundryAgentThread).
func (s *mysqlDB) foundryAgentActionThread(ctx context.Context, workspaceID string, principal access.Principal, id string) (
	string, access.Principal, error) {
	var threadID, owner string
	err := s.db.QueryRowContext(ctx, `SELECT thread_id, user_id FROM foundry_agent_actions
WHERE id=? AND workspace_id=? AND principal_kind=? AND (principal_kind='service_credential' OR user_id=?)`,
		id, workspaceID, principal.Kind.String(), principal.ID).Scan(&threadID, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", principal, ErrNotFound
	}
	return threadID, access.Principal{Kind: principal.Kind, ID: owner}, err
}

// lockFoundryAgentAction locks the principal's live thread, then their
// action of it: ErrNotFound when either isn't theirs. It reads nothing
// before the thread's lock.
func (s *mysqlDB) lockFoundryAgentAction(ctx context.Context, workspaceID string, principal access.Principal, threadID, id string) (
	*model.FoundryAgentAction, error) {
	if err := s.lockFoundryAgentThread(ctx, workspaceID, principal, threadID); err != nil {
		return nil, err
	}
	return scanFoundryAgentAction(s.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+`
FROM foundry_agent_actions WHERE id=? AND thread_id=? AND user_id=? AND principal_kind=? FOR UPDATE`,
		id, threadID, principal.ID, principal.Kind.String()))
}

// ClaimFoundryAgentAction starts the user's click on their own action: from
// prepared to executing, once, for the payload they saw (payloadHash), while
// its confirmation lives and its thread is idle. Refusals are a
// model.FoundryAgentRefusal; an action that expired is marked so.
// ErrNotFound means the action isn't theirs: a bot's proposal never is
// (ClaimFoundryAgentProposal runs it).
func (s *mysqlDB) ClaimFoundryAgentAction(ctx context.Context, workspaceID, userID, id, payloadHash string) (*model.FoundryAgentAction, error) {
	return s.claimFoundryAgentAction(ctx, workspaceID, model.AgentPerson{UserID: userID}.Access(), userID, id, payloadHash)
}

// ClaimFoundryAgentProposal starts an owner's or admin's run of a bot's
// proposal, as ClaimFoundryAgentAction starts a person's click: from
// prepared to executing, once, for the payload they reviewed (payloadHash),
// while it hasn't expired and its thread is idle, decided by approverID,
// whom the caller checked is an owner or admin. Two approvers racing run it
// once: the second is refused (FoundryAgentNotPrepared), and DecidedBy says
// who ran it. ErrNotFound means the workspace has no such proposal: a
// person's action is no proposal.
func (s *mysqlDB) ClaimFoundryAgentProposal(ctx context.Context, workspaceID, id, payloadHash, approverID string) (*model.FoundryAgentAction, error) {
	if approverID == "" {
		return nil, fmt.Errorf("a proposal is run by someone")
	}
	return s.claimFoundryAgentAction(ctx, workspaceID, model.AgentBot{}.Access(), approverID, id, payloadHash)
}

// claimFoundryAgentAction claims, for decider, the action
// foundryAgentActionThread finds for principal.
func (s *mysqlDB) claimFoundryAgentAction(ctx context.Context, workspaceID string, principal access.Principal, decider, id, payloadHash string) (
	*model.FoundryAgentAction, error) {
	threadID, principal, err := s.foundryAgentActionThread(ctx, workspaceID, principal, id)
	if err != nil {
		return nil, err
	}
	var out *model.FoundryAgentAction
	expired := false
	err = s.withTx(ctx, func(tx *mysqlDB) error {
		out, expired = nil, false
		a, err := tx.lockFoundryAgentAction(ctx, workspaceID, principal, threadID, id)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		switch {
		case a.Status != model.FoundryAgentActionPrepared:
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentNotPrepared, Detail: "the action is " + string(a.Shown(now))}
		case a.PayloadHash != payloadHash:
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentChanged, Detail: "the action shown is not the one prepared; reload it"}
		case !now.Before(a.ExpiresAt):
			// The expiry commits; the caller is refused after it.
			expired = true
			_, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_actions SET status='expired', decided_at=NOW(6) WHERE id=?`, id)
			return err
		}
		if err := tx.busyFoundryAgentThread(ctx, a.ThreadID); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_actions SET status='executing', decided_by=?, decided_at=NOW(6) WHERE id=?`,
			decider, id); err != nil {
			return err
		}
		out, err = scanFoundryAgentAction(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+` FROM foundry_agent_actions WHERE id=?`, id))
		return err
	})
	if err == nil && expired {
		return nil, model.FoundryAgentRefusal{Reason: model.FoundryAgentExpired, Detail: "the action's confirmation expired; refresh it"}
	}
	return out, err
}

// FinishFoundryAgentAction ends a click that is executing with end and, when
// continuation is set, queues the action-result turn the agent goes on from
// with its first event, in the same transaction. A bot's proposal keeps only
// whether it ran: its result is {operation, status, decided_by}, and its
// error a fixed sentence (model.FoundryAgentProposalFailed, …Unknown), so
// its thread, which everyone in the Slack thread reads, never learns what
// only its approver may. The continuation takes the surface, read-only and
// principal of the action's turn, wherever the click came from, and
// continuation.Surface, .ReadOnly and .Principal are set to them once queued. continuation.MaxUSDMicros
// is an 'api' turn's cap: on a helper's thread it is stored as 0. The thread is idle (the
// claim checked, and sends are held while the click runs), so the turn is live alone;
// should one be live after all, the click still ends, with no continuation.
// A click that ends with no continuation frees the thread: its oldest held
// turn is queued (wakeFoundryAgentThread); one with a continuation leaves
// the held turns to wait for it. ErrNotFound means the action isn't
// executing.
func (s *mysqlDB) FinishFoundryAgentAction(ctx context.Context, id string, end model.FoundryAgentActionEnd, continuation *model.FoundryAgentTurn,
	firstEvent json.RawMessage) error {
	if err := end.Validate(); err != nil {
		return fmt.Errorf("finish foundry agent action %s: %w", id, err)
	}
	// The thread's lock first, as a send and a click take it, then the
	// action's: the other order deadlocks against them.
	var threadID string
	err := s.db.QueryRowContext(ctx, `SELECT thread_id FROM foundry_agent_actions WHERE id=?`, id).Scan(&threadID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if continuation != nil && (continuation.Kind != model.FoundryAgentTurnActionResult || continuation.Input != id ||
		continuation.ThreadID != threadID || continuation.MaxUSDMicros <= 0) {
		return fmt.Errorf("finish foundry agent action %s: the continuation is not its result's turn", id)
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.db.QueryRowContext(ctx, `SELECT id FROM foundry_agent_threads WHERE id=? FOR UPDATE`, threadID).Scan(&threadID); err != nil {
			return err
		}
		var botError any
		switch end.Status {
		case model.FoundryAgentActionFailed:
			botError = model.FoundryAgentProposalFailed
		case model.FoundryAgentActionUnknown:
			botError = model.FoundryAgentProposalUnknown
		}
		if err := execOrNotFound(ctx, tx.db, `UPDATE foundry_agent_actions
SET status=?,
    result=IF(principal_kind='user', CAST(? AS JSON), JSON_OBJECT('operation', operation, 'status', ?, 'decided_by', decided_by)),
    error=IF(principal_kind='user', ?, ?)
WHERE id=? AND status='executing'`,
			string(end.Status), nullJSON(end.Result), string(end.Status), nullString(end.Error), botError, id); err != nil {
			return err
		}
		if continuation == nil {
			_, err := tx.wakeFoundryAgentThread(ctx, threadID)
			return err
		}
		t := continuation
		// A helper's thread runs on its owner's subscription: its turns' cap is
		// 0, unless the thread leaves its helper with this turn. It goes on in
		// the model, and at the effort, its turn picked; one that leaves its
		// helper drops the helper's pick, which Foundry's worker doesn't offer.
		_, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_agent_turns
  (id, workspace_id, thread_id, principal_kind, user_id, runtime, kind, surface, read_only, slack_user_id, slack_private, input, model, effort, status,
   max_usd_micros)
SELECT ?, ?, ?, src.principal_kind, src.user_id, IF(?, 'api', th.runtime), ?, src.surface, src.read_only, src.slack_user_id, src.slack_private, ?,
  IF(?, NULL, src.model), IF(?, NULL, src.effort), 'queued', IF(? OR th.runtime='api', ?, 0)
FROM foundry_agent_threads th
JOIN foundry_agent_actions a ON a.id=? AND a.thread_id=th.id
JOIN foundry_agent_turns src ON src.id=a.turn_id
WHERE th.id=?`,
			t.ID, t.WorkspaceID, t.ThreadID, t.LeavesHelper, string(t.Kind), t.Input, t.LeavesHelper, t.LeavesHelper, t.LeavesHelper, t.MaxUSDMicros, id,
			t.ThreadID)
		if isDuplicateKey(err) {
			// A turn went live after all: the click's end stands, and the
			// agent reads the action's result with the thread's actions;
			// the held turns wait for that turn.
			return nil
		}
		if err != nil {
			return err
		}
		// Queued, the turn moves its thread when it leaves its helper: a click
		// whose turn another one beat to the thread (above) moves nothing.
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_threads
SET updated_at=NOW(6), runtime=IF(?, 'api', runtime), runtime_session_id=IF(?, NULL, runtime_session_id) WHERE id=?`,
			t.LeavesHelper, t.LeavesHelper, t.ThreadID); err != nil {
			return err
		}
		var surface, kind, owner string
		var picked, effort, slackUser sql.NullString
		var slackPrivate bool
		if err := tx.db.QueryRowContext(ctx, `SELECT surface, read_only, slack_user_id, slack_private, principal_kind, user_id, model, effort
FROM foundry_agent_turns WHERE id=?`, t.ID).Scan(&surface, &t.ReadOnly, &slackUser, &slackPrivate, &kind, &owner, &picked, &effort); err != nil {
			return err
		}
		if t.Surface, err = model.ParseFoundryAgentSurface(surface); err != nil {
			return err
		}
		if t.Effort, err = model.ParseFoundryAgentEffort(effort.String); err != nil {
			return err
		}
		t.Model = picked.String
		t.Slack = nil
		if slackUser.Valid {
			t.Slack = &model.FoundryAgentTurnSlack{UserID: slackUser.String, Private: slackPrivate}
		}
		if t.Principal, err = model.ParseFoundryAgentPrincipal(kind, owner); err != nil {
			return err
		}
		return tx.appendFoundryAgentEvents(ctx, t.ID, []json.RawMessage{firstEvent})
	})
}

// DismissFoundryAgentAction records the user's no to their prepared (or
// expired) action; dismissing it twice returns it. Refusals are a
// model.FoundryAgentRefusal; ErrNotFound means it isn't theirs.
func (s *mysqlDB) DismissFoundryAgentAction(ctx context.Context, workspaceID, userID, id string) (*model.FoundryAgentAction, error) {
	return s.dismissFoundryAgentAction(ctx, workspaceID, model.AgentPerson{UserID: userID}.Access(), userID, id)
}

// DismissFoundryAgentProposal records an owner's or admin's no (deciderID,
// whom the caller checked) to a bot's prepared or expired proposal, as
// DismissFoundryAgentAction records a person's. ErrNotFound means the
// workspace has no such proposal.
func (s *mysqlDB) DismissFoundryAgentProposal(ctx context.Context, workspaceID, id, deciderID string) (*model.FoundryAgentAction, error) {
	if deciderID == "" {
		return nil, fmt.Errorf("a proposal is dismissed by someone")
	}
	return s.dismissFoundryAgentAction(ctx, workspaceID, model.AgentBot{}.Access(), deciderID, id)
}

// dismissFoundryAgentAction dismisses, for decider, the action
// foundryAgentActionThread finds for principal.
func (s *mysqlDB) dismissFoundryAgentAction(ctx context.Context, workspaceID string, principal access.Principal, decider, id string) (
	*model.FoundryAgentAction, error) {
	threadID, principal, err := s.foundryAgentActionThread(ctx, workspaceID, principal, id)
	if err != nil {
		return nil, err
	}
	var out *model.FoundryAgentAction
	err = s.withTx(ctx, func(tx *mysqlDB) error {
		a, err := tx.lockFoundryAgentAction(ctx, workspaceID, principal, threadID, id)
		switch {
		case err != nil:
			return err
		case a.Status == model.FoundryAgentActionDismissed:
			out = a
			return nil
		case a.Status != model.FoundryAgentActionPrepared && a.Status != model.FoundryAgentActionExpired:
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentNotPrepared, Detail: "the action is " + string(a.Shown(time.Now()))}
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_actions SET status='dismissed', decided_by=?, decided_at=NOW(6) WHERE id=?`,
			decider, id); err != nil {
			return err
		}
		out, err = scanFoundryAgentAction(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+` FROM foundry_agent_actions WHERE id=?`, id))
		return err
	})
	return out, err
}

// RefreshFoundryAgentAction gives the user's prepared or expired action the
// new confirmation prepared for the same payload, and its card as drawn
// again with it (display), waiting for them again. Refusals are a
// model.FoundryAgentRefusal; ErrNotFound means it isn't theirs (a bot's
// proposal has no confirmation to refresh).
func (s *mysqlDB) RefreshFoundryAgentAction(ctx context.Context, workspaceID, userID, id, payloadHash string, display json.RawMessage, confirmationID string,
	sealed []byte, keyID string, expiresAt time.Time) (*model.FoundryAgentAction, error) {
	if !json.Valid(display) {
		return nil, fmt.Errorf("refresh foundry agent action %s: its display isn't JSON", id)
	}
	if confirmationID == "" || len(sealed) == 0 || keyID == "" {
		return nil, fmt.Errorf("refresh foundry agent action %s: its confirmation is incomplete", id)
	}
	threadID, principal, err := s.foundryAgentActionThread(ctx, workspaceID, model.AgentPerson{UserID: userID}.Access(), id)
	if err != nil {
		return nil, err
	}
	var out *model.FoundryAgentAction
	err = s.withTx(ctx, func(tx *mysqlDB) error {
		a, err := tx.lockFoundryAgentAction(ctx, workspaceID, principal, threadID, id)
		switch {
		case err != nil:
			return err
		case a.Status != model.FoundryAgentActionPrepared && a.Status != model.FoundryAgentActionExpired:
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentNotPrepared, Detail: "the action is " + string(a.Shown(time.Now()))}
		case a.PayloadHash != payloadHash:
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentChanged, Detail: "the refreshed action is not the one prepared"}
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_actions
SET status='prepared', decided_by=NULL, decided_at=NULL, display=?, confirmation_id=?, confirmation_token_sealed=?, confirmation_key_id=?, expires_at=?
WHERE id=?`, string(display), confirmationID, sealed, keyID, expiresAt.UTC(), id); err != nil {
			return err
		}
		out, err = scanFoundryAgentAction(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+` FROM foundry_agent_actions WHERE id=?`, id))
		return err
	})
	return out, err
}
