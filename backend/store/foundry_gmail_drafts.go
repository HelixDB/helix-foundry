package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// The emails Founder drafts for a person (migrations/20270211100000_foundry_
// gmail_drafts.sql). Founder's turn writes one, its person's message or Send
// changes it, and a Send holds it while Google is asked: every write names the
// status it moves from, and what an email says is sealed by its caller, from
// the row as it stands under its lock.

var (
	// ErrGmailDraftsOpen is a chat with model.GmailDraftsOpen drafts open.
	ErrGmailDraftsOpen = errors.New("store: the chat has as many open drafts as it may")
	// ErrGmailDraftClosed is a draft Founder may not change: not its chat's,
	// being sent, sent or done.
	ErrGmailDraftClosed = errors.New("store: no open draft of the chat")
	// ErrGmailDraftWritten is a draft the turn wrote already.
	ErrGmailDraftWritten = errors.New("store: the turn wrote this draft already")
	// ErrGmailOtherAccount is a sign-in to another Google account than the
	// live one the person has.
	ErrGmailOtherAccount = errors.New("store: another Google account is connected")
)

const foundryGmailDraftColumns = `id, workspace_id, thread_id, turn_id, user_id, gmail_account_id, status, revision, sealed, key_id, gmail_draft_id,
  question_sealed, question_key_id, question_until, refusal, sending_at, updated_at`

// openGmailDraft is a draft its person or Founder may still change, and
// unsettledGmailDraft one that isn't final.
const (
	openGmailDraft      = `status IN ('open', 'asking')`
	unsettledGmailDraft = `status IN ('open', 'asking', 'sending')`
)

// noGmailQuestion is what every move out of asking sets.
const noGmailQuestion = `question_sealed=NULL, question_key_id=NULL, question_until=NULL`

func scanFoundryGmailDraft(scanner rowScanner) (*model.GmailDraft, error) {
	var d model.GmailDraft
	var status string
	var googleID, questionKey, refusal sql.NullString
	var question []byte
	var until, sending sql.NullTime
	err := scanner.Scan(&d.ID, &d.WorkspaceID, &d.ThreadID, &d.TurnID, &d.UserID, &d.AccountID, &status, &d.Revision, &d.Email.Sealed, &d.Email.KeyID, &googleID,
		&question, &questionKey, &until, &refusal, &sending, &d.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	d.Status, d.GoogleID, d.Refusal, d.SendingAt = model.GmailDraftStatus(status), googleID.String, model.GmailRefusal(refusal.String), timePtr(sending)
	if question != nil {
		d.Question = &model.GmailDraftQuestion{GmailSealed: model.GmailSealed{Sealed: question, KeyID: questionKey.String}, Until: until.Time}
	}
	if (d.Question != nil) != (d.Status == model.GmailDraftAsking) || sending.Valid != (d.Status == model.GmailDraftSending) {
		return nil, fmt.Errorf("read Gmail draft %s: only one that asks has a question, and only one being sent a time", d.ID)
	}
	return &d, nil
}

// GetFoundryGmailDraft returns the person's draft in the workspace;
// ErrNotFound for anyone else's.
func (s *mysqlDB) GetFoundryGmailDraft(ctx context.Context, workspaceID, userID, id string) (*model.GmailDraft, error) {
	return scanFoundryGmailDraft(s.db.QueryRowContext(ctx, `SELECT `+foundryGmailDraftColumns+`
FROM foundry_gmail_drafts WHERE id=? AND workspace_id=? AND user_id=?`, id, workspaceID, userID))
}

// ListFoundryGmailDrafts returns every draft of the chat, oldest first.
func (s *mysqlDB) ListFoundryGmailDrafts(ctx context.Context, threadID string) ([]*model.GmailDraft, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+foundryGmailDraftColumns+` FROM foundry_gmail_drafts WHERE thread_id=? ORDER BY id`, threadID)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundryGmailDraft)
}

// lockFoundryGmailDraft reads the draft and locks it until the caller's
// transaction ends.
func (s *mysqlDB) lockFoundryGmailDraft(ctx context.Context, id string) (*model.GmailDraft, error) {
	return scanFoundryGmailDraft(s.db.QueryRowContext(ctx, `SELECT `+foundryGmailDraftColumns+` FROM foundry_gmail_drafts WHERE id=? FOR UPDATE`, id))
}

// CreateFoundryGmailDraft writes a new draft of the chat of w.TurnID, while
// workerID holds that turn's lease (ErrNotFound otherwise, and when
// w.AccountID isn't its person's live sign-in). ErrGmailDraftsOpen past
// model.GmailDraftsOpen, and ErrGmailDraftWritten when w.ID is taken: ids are
// Foundry's own, so by this turn.
func (s *mysqlDB) CreateFoundryGmailDraft(ctx context.Context, workerID string, w model.GmailDraftWrite) (*model.GmailDraft, error) {
	return s.writeFoundryGmailDraft(ctx, workerID, w, func(tx *mysqlDB, turn model.GmailDraft) error {
		var open int
		if err := tx.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_gmail_drafts WHERE thread_id=? AND `+unsettledGmailDraft, turn.ThreadID).Scan(&open); err != nil {
			return err
		}
		if open >= model.GmailDraftsOpen {
			return ErrGmailDraftsOpen
		}
		email, err := w.Email(nil)
		if err != nil {
			return err
		}
		if err := email.Validate(); err != nil {
			return err
		}
		_, err = tx.db.ExecContext(ctx, `INSERT INTO foundry_gmail_drafts
  (id, workspace_id, thread_id, turn_id, user_id, gmail_account_id, status, revision, sealed, key_id, updated_at)
VALUES (?, ?, ?, ?, ?, ?, 'open', 1, ?, ?, NOW(6))`, w.ID, turn.WorkspaceID, turn.ThreadID, w.TurnID, turn.UserID, w.AccountID, email.Sealed, email.KeyID)
		if isDuplicateKey(err) {
			return ErrGmailDraftWritten
		}
		return err
	})
}

// RedraftFoundryGmailDraft changes the open draft w.ID of the chat of
// w.TurnID, under CreateFoundryGmailDraft's lease and sign-in: a revision of
// its own, open again, with neither a draft in their Gmail nor a question.
// ErrGmailDraftClosed for one Founder may not change, and
// ErrGmailDraftWritten for one the turn wrote.
func (s *mysqlDB) RedraftFoundryGmailDraft(ctx context.Context, workerID string, w model.GmailDraftWrite) (*model.GmailDraft, error) {
	return s.writeFoundryGmailDraft(ctx, workerID, w, func(tx *mysqlDB, turn model.GmailDraft) error {
		held, err := tx.lockFoundryGmailDraft(ctx, w.ID)
		switch {
		case errors.Is(err, ErrNotFound):
			return ErrGmailDraftClosed
		case err != nil:
			return err
		case held.ThreadID != turn.ThreadID || held.AccountID != w.AccountID || held.Status != model.GmailDraftOpen && held.Status != model.GmailDraftAsking:
			return ErrGmailDraftClosed
		case held.TurnID == w.TurnID:
			return ErrGmailDraftWritten
		}
		email, err := w.Email(held)
		if err != nil {
			return err
		}
		if err := email.Validate(); err != nil {
			return err
		}
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_gmail_drafts SET turn_id=?, status='open', revision=revision+1, sealed=?, key_id=?, gmail_draft_id=NULL,
  `+noGmailQuestion+`, refusal=NULL, updated_at=NOW(6) WHERE id=? AND `+openGmailDraft, w.TurnID, email.Sealed, email.KeyID, w.ID)
		return err
	})
}

// writeFoundryGmailDraft runs write in a transaction that holds w's turn,
// whose workspace, chat and person turn names, and returns the draft written.
func (s *mysqlDB) writeFoundryGmailDraft(ctx context.Context, workerID string, w model.GmailDraftWrite, write func(tx *mysqlDB, turn model.GmailDraft) error) (
	out *model.GmailDraft, err error) {
	err = s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.ownFoundryAgentTurn(ctx, w.TurnID, workerID); err != nil {
			return err
		}
		var turn model.GmailDraft
		err := tx.db.QueryRowContext(ctx, `SELECT t.workspace_id, t.thread_id, t.user_id FROM foundry_agent_turns t
JOIN foundry_gmail_accounts a ON a.id=? AND a.workspace_id=t.workspace_id AND a.user_id=t.user_id AND a.ended_at IS NULL
WHERE t.id=? AND t.principal_kind=? AND t.surface=? AND t.kind<>?`, w.AccountID, w.TurnID, access.PrincipalUser.String(),
			model.FoundryAgentSurfaceSite.String(), string(model.FoundryAgentTurnAutomation)).Scan(&turn.WorkspaceID, &turn.ThreadID, &turn.UserID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := write(tx, turn); err != nil {
			return err
		}
		out, err = tx.lockFoundryGmailDraft(ctx, w.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// saveFoundryGmailDraftEdits folds what a message of the locked thread brings
// of its open drafts into them. One of another chat or person is ErrNotFound,
// and one Founder changed since is refused (FoundryAgentDraftChanged). One
// Google asks about is open again once its email changed; one that is being
// sent, or over, keeps what it says.
func (s *mysqlDB) saveFoundryGmailDraftEdits(ctx context.Context, t *model.FoundryAgentTurn) error {
	edits := slices.Clone(t.GmailDrafts)
	// In one order, so two messages never wait on each other's.
	slices.SortFunc(edits, func(a, b model.GmailDraftEdit) int { return strings.Compare(a.ID, b.ID) })
	for _, edit := range edits {
		held, err := s.lockFoundryGmailDraft(ctx, edit.ID)
		switch {
		case err != nil:
			return err
		case held.ThreadID != t.ThreadID || held.UserID != t.Principal.Access().ID:
			return ErrNotFound
		case held.Status != model.GmailDraftOpen && held.Status != model.GmailDraftAsking:
			continue
		case held.Revision != edit.Revision:
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentDraftChanged, Detail: "the email changed since you read it: read it again, then send your message"}
		}
		email, changed, err := edit.Email(held)
		if err != nil {
			return err
		}
		if err := s.setFoundryGmailDraftEmail(ctx, held, email, changed); err != nil {
			return err
		}
	}
	return nil
}

// setFoundryGmailDraftEmail keeps the person's version of the locked draft
// held, open or asking. When the email itself changed it is another revision,
// open, which no draft in their Gmail holds, no question is about and no Send
// was refused.
func (s *mysqlDB) setFoundryGmailDraftEmail(ctx context.Context, held *model.GmailDraft, email model.GmailSealed, changed bool) error {
	if err := email.Validate(); err != nil {
		return err
	}
	query := `UPDATE foundry_gmail_drafts SET sealed=?, key_id=? WHERE id=?`
	if changed {
		query = `UPDATE foundry_gmail_drafts SET sealed=?, key_id=?, status='open', revision=revision+1, gmail_draft_id=NULL, refusal=NULL, ` + noGmailQuestion + `,
  updated_at=NOW(6) WHERE id=?`
	}
	_, err := s.db.ExecContext(ctx, query, email.Sealed, email.KeyID, held.ID)
	return err
}

// StartFoundryGmailSend moves the person's draft from open or asking to
// sending, once: a second press, or an answer given twice, finds it moved
// (ErrConflict). email is asked under the lock what the draft is to say, from
// held, the draft as it was, and refuses the Send with its own error; the
// question goes, held keeping it for an answer. The call's audit event is
// staged with it, naming the sign-in.
func (s *mysqlDB) StartFoundryGmailSend(ctx context.Context, workspaceID, userID, id string,
	email func(held *model.GmailDraft) (sealed model.GmailSealed, changed bool, err error)) (held, sending *model.GmailDraft, err error) {
	err = s.withTx(ctx, func(tx *mysqlDB) error {
		if held, err = tx.lockFoundryGmailDraftOf(ctx, workspaceID, userID, id); err != nil {
			return err
		}
		says, changed, err := email(held)
		if err != nil {
			return err
		}
		if err := tx.setFoundryGmailDraftEmail(ctx, held, says, changed); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_gmail_drafts SET status='sending', sending_at=NOW(6), refusal=NULL, `+noGmailQuestion+`
WHERE id=? AND `+openGmailDraft, id); err != nil {
			return err
		}
		if err := tx.stageAudit(ctx, audit.Ref{ID: held.AccountID}); err != nil {
			return err
		}
		sending, err = tx.lockFoundryGmailDraft(ctx, id)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return held, sending, nil
}

// lockFoundryGmailDraftOf locks the person's draft while it may change:
// ErrNotFound for anyone else's, ErrConflict once it may not.
func (s *mysqlDB) lockFoundryGmailDraftOf(ctx context.Context, workspaceID, userID, id string) (*model.GmailDraft, error) {
	d, err := s.lockFoundryGmailDraft(ctx, id)
	switch {
	case err != nil:
		return nil, err
	case d.WorkspaceID != workspaceID || d.UserID != userID:
		return nil, ErrNotFound
	case d.Status != model.GmailDraftOpen && d.Status != model.GmailDraftAsking:
		return nil, ErrConflict
	}
	return d, nil
}

// KeepFoundryGmailDraftID records the draft googleID that the Send started at
// started made in the person's Gmail, before anything else is asked of
// Google: a stop after it is settled by that draft. ErrNotFound once that
// Send doesn't hold the draft: nothing more may be sent.
func (s *mysqlDB) KeepFoundryGmailDraftID(ctx context.Context, id string, started time.Time, googleID string) error {
	if !model.ValidGoogleDraftID(googleID) {
		return fmt.Errorf("Gmail draft %s: Google's id of it isn't one", id)
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_gmail_drafts SET gmail_draft_id=?
WHERE id=? AND status='sending' AND sending_at=? AND gmail_draft_id IS NULL`, googleID, id, started.UTC())
}

// EndFoundryGmailSend ends the Send started at started with end, once:
// ErrNotFound when that Send doesn't hold the draft any more. An end that
// changes what its person is to know before another Send (model.GmailRefusal's
// NeedsReading) is another revision, so no page still showing the draft as it
// was sends it.
func (s *mysqlDB) EndFoundryGmailSend(ctx context.Context, id string, started time.Time, end model.GmailSendEnd) error {
	email := model.GmailSendEmail(end)
	if err := email.Validate(); err != nil {
		return err
	}
	set, args := "", []any{email.Sealed, email.KeyID}
	switch end := end.(type) {
	case model.GmailSendDone:
		set = `status='sent', updated_at=NOW(6)`
	case model.GmailSendAsks:
		if err := end.Question.Validate(); err != nil {
			return err
		}
		set = `status='asking', question_sealed=?, question_key_id=?, question_until=NOW(6) + INTERVAL ? MICROSECOND`
		args = append(args, end.Question.Sealed, end.Question.KeyID, model.GmailQuestionKept.Microseconds())
	case model.GmailSendNothing:
		if !slices.Contains(model.GmailRefusals, end.Refusal) {
			return fmt.Errorf("Gmail draft %s: nothing was sent for no reason", id)
		}
		set = `status='open', refusal=?`
		args = append(args, string(end.Refusal))
		if end.Forget {
			set += `, gmail_draft_id=NULL`
		}
		if end.Refusal.NeedsReading() {
			set += `, revision=revision+1`
		}
		if end.Refusal == model.GmailRefusalBelow {
			set += `, updated_at=NOW(6)`
		}
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_gmail_drafts SET sealed=?, key_id=?, `+set+`, sending_at=NULL
WHERE id=? AND status='sending' AND sending_at=?`, append(args, id, started.UTC())...)
}

// CloseFoundryGmailDraft ends the person's draft for good, unsent, keeping
// what email says of it: ErrNotFound for anyone else's, ErrConflict once it
// is being sent or over.
func (s *mysqlDB) CloseFoundryGmailDraft(ctx context.Context, workspaceID, userID, id string,
	email func(held *model.GmailDraft) (model.GmailSealed, error)) (out *model.GmailDraft, err error) {
	err = s.withTx(ctx, func(tx *mysqlDB) error {
		held, err := tx.lockFoundryGmailDraftOf(ctx, workspaceID, userID, id)
		if err != nil {
			return err
		}
		says, err := email(held)
		if err != nil {
			return err
		}
		if err := says.Validate(); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_gmail_drafts SET status='done', sealed=?, key_id=?, refusal=NULL, `+noGmailQuestion+`, updated_at=NOW(6)
WHERE id=? AND `+openGmailDraft, says.Sealed, says.KeyID, id); err != nil {
			return err
		}
		out, err = tx.lockFoundryGmailDraft(ctx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// sweepFoundryGmailDrafts opens again what no request will: a Send that
// stopped before it had a draft in Gmail, so nothing was sent, and a question
// no one answered in time. It then deletes the drafts model.GmailDraftKept
// after their last change, but for one a Send still holds, and those whose
// sign-in or chat is gone, which a binary before them deletes alone. A Send
// that stopped with a draft in Gmail waits for its person: only Google knows.
func (s *mysqlDB) sweepFoundryGmailDrafts(ctx context.Context) error {
	for _, sweep := range []struct {
		stmt string
		args []any
	}{
		{`UPDATE foundry_gmail_drafts SET status='open', sending_at=NULL, refusal=?
WHERE status='sending' AND gmail_draft_id IS NULL AND sending_at < NOW(6) - INTERVAL ? MICROSECOND`,
			[]any{string(model.GmailRefusalAwayCopied), model.GmailSendLost.Microseconds()}},
		{`UPDATE foundry_gmail_drafts SET status='open', refusal=?, ` + noGmailQuestion + ` WHERE status='asking' AND question_until < NOW(6)`,
			[]any{string(model.GmailRefusalApproval)}},
		{`DELETE FROM foundry_gmail_drafts WHERE updated_at < NOW(6) - INTERVAL ? MICROSECOND
AND (sending_at IS NULL OR sending_at < NOW(6) - INTERVAL ? MICROSECOND)`, []any{model.GmailDraftKept.Microseconds(), model.GmailSendLost.Microseconds()}},
		{`DELETE FROM foundry_gmail_drafts WHERE NOT EXISTS (SELECT 1 FROM foundry_gmail_accounts a WHERE a.id=foundry_gmail_drafts.gmail_account_id)`, nil},
		{`DELETE FROM foundry_gmail_drafts WHERE NOT EXISTS (SELECT 1 FROM foundry_agent_threads t WHERE t.id=foundry_gmail_drafts.thread_id AND t.deleted_at IS NULL)`, nil},
	} {
		if _, err := s.db.ExecContext(ctx, sweep.stmt, sweep.args...); err != nil {
			return err
		}
	}
	return nil
}

// ListFoundryAgentPersonWords returns what the chat's person wrote in it, in
// their own words: every message, and the words of every answer, never an
// option they picked, which Founder wrote. The transcript drops old messages;
// their turns stay.
func (s *mysqlDB) ListFoundryAgentPersonWords(ctx context.Context, threadID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, input, answers FROM foundry_agent_turns
WHERE thread_id=? AND kind IN ('message', 'answers') AND status<>'held' ORDER BY created_at, id`, threadID)
	if err != nil {
		return nil, err
	}
	turns, err := scanAll(rows, func(row rowScanner) ([]string, error) {
		var kind, input string
		var given sql.NullString
		if err := row.Scan(&kind, &input, &given); err != nil {
			return nil, err
		}
		if kind == string(model.FoundryAgentTurnMessage) {
			return []string{input}, nil
		}
		// An answers turn's input is the asking turn's id.
		var answers []agentquestion.Answer
		if given.Valid {
			if err := json.Unmarshal([]byte(given.String), &answers); err != nil {
				return nil, fmt.Errorf("read a chat's answers: %w", err)
			}
		}
		var words []string
		for _, a := range answers {
			if a.Text != "" {
				words = append(words, a.Text)
			}
		}
		return words, nil
	})
	return slices.Concat(turns...), err
}

// ListFoundryAgentToolCalls returns every call the chat's turns made that may
// have returned something, once a tool and email thread: one whose only
// result is an error, or that never ran, isn't among them.
func (s *mysqlDB) ListFoundryAgentToolCalls(ctx context.Context, threadID string) ([]model.FoundryAgentToolCall, error) {
	type event struct {
		TurnID    string
		Type      string `json:"type"`
		ToolUseID string `json:"tool_use_id"`
		Name      string `json:"name"`
		IsError   bool   `json:"is_error"`
		Input     struct {
			ThreadID string `json:"thread_id"`
		} `json:"input"`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT e.turn_id, JSON_OBJECT('type', JSON_EXTRACT(e.event, '$.type'), 'tool_use_id', JSON_EXTRACT(e.event, '$.tool_use_id'),
  'name', JSON_EXTRACT(e.event, '$.name'), 'is_error', JSON_EXTRACT(e.event, '$.is_error'),
  'input', JSON_OBJECT('thread_id', IF(JSON_TYPE(JSON_EXTRACT(e.event, '$.input.thread_id'))='STRING', JSON_UNQUOTE(JSON_EXTRACT(e.event, '$.input.thread_id')), '')))
FROM foundry_agent_events e JOIN foundry_agent_turns t ON t.id=e.turn_id
WHERE t.thread_id=? AND JSON_UNQUOTE(JSON_EXTRACT(e.event, '$.type')) IN ('tool_call', 'tool_result')`, threadID)
	if err != nil {
		return nil, err
	}
	events, err := scanAll(rows, func(row rowScanner) (e event, err error) {
		var raw []byte
		if err := row.Scan(&e.TurnID, &raw); err != nil {
			return e, err
		}
		if err := json.Unmarshal(raw, &e); err != nil {
			return e, fmt.Errorf("read a chat's tool calls: %w", err)
		}
		return e, nil
	})
	if err != nil {
		return nil, err
	}
	// A call run again after its worker stopped, or its person answered, has
	// a result of each.
	returned, failed := map[[2]string]bool{}, map[[2]string]bool{}
	for _, e := range events {
		if e.Type == "tool_result" {
			call := [2]string{e.TurnID, e.ToolUseID}
			returned[call], failed[call] = returned[call] || !e.IsError, failed[call] || e.IsError
		}
	}
	var out []model.FoundryAgentToolCall
	for _, e := range events {
		at, call := [2]string{e.TurnID, e.ToolUseID}, model.FoundryAgentToolCall{Name: e.Name, MailThreadID: e.Input.ThreadID}
		if e.Type == "tool_call" && (returned[at] || !failed[at]) && !slices.Contains(out, call) {
			out = append(out, call)
		}
	}
	return out, nil
}
