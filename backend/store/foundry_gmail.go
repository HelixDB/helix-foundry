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
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// Each person's own Gmail sign-in (migrations/20270210400000_foundry_gmail
// .sql), the Founder threads that read mail through one, and what Google asks
// their person before a read, sealed (20270210500000_foundry_gmail_approvals
// .sql). The emails Founder drafts are in foundry_gmail_drafts.go. Nothing
// else here holds mail: a thread's answers may, so a marked thread is erased,
// never only hidden, once its sign-in is gone or model.GmailThreadKept after it
// first read (SweepFoundryGmail).

const foundryGmailAccountColumns = `id, workspace_id, user_id, google_sub, address, sends, token_sealed, key_id, connected_at, ended_at`

// CreateFoundryGmailState records a sign-in st.UserID started, live for ttl;
// ErrConflict when its hash is taken.
func (s *mysqlDB) CreateFoundryGmailState(ctx context.Context, st *model.GmailState, ttl time.Duration) error {
	if st.WorkspaceID == "" || st.UserID == "" || !model.ValidSHA256Hex(st.StateHash) || st.Verifier == "" || len(st.Verifier) > 128 || ttl <= 0 {
		return fmt.Errorf("a Gmail sign-in state names its workspace and person, a SHA-256, a PKCE verifier and a lifetime")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_gmail_states (state_hash, workspace_id, user_id, pkce_verifier, expires_at)
VALUES (?, ?, ?, ?, NOW(6) + INTERVAL ? MICROSECOND)`, st.StateHash, st.WorkspaceID, st.UserID, st.Verifier, ttl.Microseconds())
	if isDuplicateKey(err) {
		return ErrConflict
	}
	return err
}

// SpendFoundryGmailState spends the state, once: ErrNotFound when it is
// absent, expired, spent, another person's or another workspace's (which
// leaves it unspent).
func (s *mysqlDB) SpendFoundryGmailState(ctx context.Context, workspaceID, userID, stateHash string) (*model.GmailState, error) {
	out := model.GmailState{StateHash: stateHash, WorkspaceID: workspaceID, UserID: userID}
	err := s.inTx(ctx, func(tx *mysqlDB) error {
		if err := execOrNotFound(ctx, tx.db, `UPDATE foundry_gmail_states SET used_at=NOW(6)
WHERE state_hash=? AND workspace_id=? AND user_id=? AND used_at IS NULL AND expires_at > NOW(6)`, stateHash, workspaceID, userID); err != nil {
			return err
		}
		return tx.db.QueryRowContext(ctx, `SELECT pkce_verifier FROM foundry_gmail_states WHERE state_hash=?`, stateHash).Scan(&out.Verifier)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// ConnectFoundryGmail keeps a sign-in Google confirmed as c.UserID's own in
// the workspace, its token sealed by seal for the row's id. The Google
// account they had keeps its row's id, so the threads that read through it
// stay. Another one is ErrGmailOtherAccount while theirs is live, and nothing
// changes: they disconnect it first. Once Google ended theirs, it replaces the
// row under c.NewID, and the old one's threads are hidden
// (deleteFoundryGmailAccount), then erased by the sweep: replaced is that old
// sign-in; nil otherwise. The call's audit event is staged with it, naming the
// row and never the address.
func (s *mysqlDB) ConnectFoundryGmail(ctx context.Context, c model.GmailConnection, seal func(id string) (model.GmailLive, error)) (
	stored, replaced *model.GmailAccount, err error) {
	if err := c.Validate(); err != nil {
		return nil, nil, err
	}
	err = s.inTx(ctx, func(tx *mysqlDB) error {
		stored, replaced = nil, nil
		id := c.NewID
		held, err := tx.lockFoundryGmailAccount(ctx, c.WorkspaceID, c.UserID)
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return err
		case held.GoogleSub == c.GoogleSub:
			id = held.ID
		default:
			if _, live := held.Status.(model.GmailLive); live {
				return ErrGmailOtherAccount
			}
			replaced = held
			if err := tx.deleteFoundryGmailAccount(ctx, held); err != nil {
				return err
			}
		}
		live, err := seal(id)
		if err != nil {
			return fmt.Errorf("seal the Gmail token: %w", err)
		}
		if err := live.Validate(); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_gmail_accounts (id, workspace_id, user_id, google_sub, address, sends, token_sealed, key_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE address=VALUES(address), sends=VALUES(sends), token_sealed=VALUES(token_sealed), key_id=VALUES(key_id), connected_at=NOW(6), ended_at=NULL`,
			id, c.WorkspaceID, c.UserID, c.GoogleSub, c.Address, c.Sends, live.Sealed, live.KeyID); err != nil {
			return err
		}
		if err := tx.stageAudit(ctx, audit.Ref{ID: id}); err != nil {
			return err
		}
		if stored, err = tx.GetFoundryGmailAccount(ctx, c.WorkspaceID, c.UserID); err != nil {
			return err
		}
		if stored.ID != id {
			return ErrConflict // another sign-in of theirs, finished meanwhile, holds the row
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return stored, replaced, nil
}

// GetFoundryGmailAccount returns the person's sign-in in the workspace, live
// or ended; ErrNotFound without one.
func (s *mysqlDB) GetFoundryGmailAccount(ctx context.Context, workspaceID, userID string) (*model.GmailAccount, error) {
	return scanFoundryGmailAccount(s.db.QueryRowContext(ctx, `SELECT `+foundryGmailAccountColumns+`
FROM foundry_gmail_accounts WHERE workspace_id=? AND user_id=?`, workspaceID, userID))
}

func scanFoundryGmailAccount(scanner rowScanner) (*model.GmailAccount, error) {
	var a model.GmailAccount
	var sealed []byte
	var keyID sql.NullString
	var ended sql.NullTime
	err := scanner.Scan(&a.ID, &a.WorkspaceID, &a.UserID, &a.GoogleSub, &a.Address, &a.Sends, &sealed, &keyID, &a.ConnectedAt, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	live := model.GmailLive{Sealed: sealed, KeyID: keyID.String}
	switch {
	case ended.Valid && sealed == nil && !keyID.Valid:
		a.Status = model.GmailEnded{At: ended.Time}
	case !ended.Valid && live.Validate() == nil:
		a.Status = live
	default:
		return nil, fmt.Errorf("read Gmail sign-in %s: it is live with a token, or ended without one", a.ID)
	}
	return &a, nil
}

// CountFoundryGmailSub counts the live sign-ins to the Google account
// googleSub in every workspace: revoking a token at Google ends them all, so
// a sign-in that is gone has its token revoked only when none is left.
func (s *mysqlDB) CountFoundryGmailSub(ctx context.Context, googleSub string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_gmail_accounts WHERE google_sub=? AND ended_at IS NULL`, googleSub).Scan(&n)
	return n, err
}

// EndFoundryGmailAccount records that Google refused a's token: it is
// cleared, and the row waits model.GmailEndedKept for its person to sign in
// again. ErrNotFound when a is gone, or holds another token than was read (a
// new sign-in's seal never repeats one).
func (s *mysqlDB) EndFoundryGmailAccount(ctx context.Context, a *model.GmailAccount) error {
	live, ok := a.Status.(model.GmailLive)
	if !ok {
		return fmt.Errorf("Gmail sign-in %s has ended already", a.ID)
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_gmail_accounts SET token_sealed=NULL, key_id=NULL, ended_at=NOW(6)
WHERE id=? AND key_id=? AND token_sealed=?`, a.ID, live.KeyID, live.Sealed)
}

// EndFoundryGmailSending records that a's token may only read, whatever its
// row said: a binary before foundry_gmail_accounts.sends signs a person in
// again to read alone and leaves it. ErrNotFound as EndFoundryGmailAccount's.
func (s *mysqlDB) EndFoundryGmailSending(ctx context.Context, a *model.GmailAccount) error {
	live, ok := a.Status.(model.GmailLive)
	if !ok {
		return fmt.Errorf("Gmail sign-in %s has ended already", a.ID)
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_gmail_accounts SET sends=FALSE WHERE id=? AND key_id=? AND token_sealed=?`, a.ID, live.KeyID, live.Sealed)
}

// RemoveFoundryGmailAccount deletes the sign-in the person has in the
// workspace as it commits, live or ended, whichever was read before, and
// hides the threads that read mail through it (deleteFoundryGmailAccount),
// which the sweep then erases. It returns what it deleted, whose token the
// caller revokes; ErrNotFound without one. The call's audit event, if it has
// one (a person disconnecting), is staged with it, naming the row.
func (s *mysqlDB) RemoveFoundryGmailAccount(ctx context.Context, workspaceID, userID string) (removed *model.GmailAccount, err error) {
	err = s.inTx(ctx, func(tx *mysqlDB) error {
		if removed, err = tx.removeFoundryGmailAccount(ctx, workspaceID, userID); err != nil {
			return err
		}
		return tx.stageAudit(ctx, audit.Ref{ID: removed.ID})
	})
	if err != nil {
		return nil, err
	}
	return removed, nil
}

// removeFoundryGmailAccount is RemoveFoundryGmailAccount in the caller's
// transaction, staging nothing.
func (s *mysqlDB) removeFoundryGmailAccount(ctx context.Context, workspaceID, userID string) (*model.GmailAccount, error) {
	a, err := s.lockFoundryGmailAccount(ctx, workspaceID, userID)
	if err != nil {
		return nil, err
	}
	return a, s.deleteFoundryGmailAccount(ctx, a)
}

// lockFoundryGmailAccount reads the person's sign-in in the workspace and
// locks it, or, without one (ErrNotFound), the place one would take, until
// the caller's transaction ends.
func (s *mysqlDB) lockFoundryGmailAccount(ctx context.Context, workspaceID, userID string) (*model.GmailAccount, error) {
	return scanFoundryGmailAccount(s.db.QueryRowContext(ctx, `SELECT `+foundryGmailAccountColumns+`
FROM foundry_gmail_accounts WHERE workspace_id=? AND user_id=? FOR UPDATE`, workspaceID, userID))
}

// deleteFoundryGmailAccount deletes the row of a, whose lock the caller
// holds, and every email drafted through it, once the threads that read through it are out of sight and still:
// their live and held turns cancelled, each locked before its turns as
// DeleteFoundryAgentThread locks them.
func (s *mysqlDB) deleteFoundryGmailAccount(ctx context.Context, a *model.GmailAccount) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM foundry_agent_threads WHERE gmail_account_id=? ORDER BY id FOR UPDATE`, a.ID)
	if err != nil {
		return err
	}
	if _, err := scanStrings(rows); err != nil {
		return err
	}
	for _, stmt := range []string{
		`UPDATE foundry_agent_turns u JOIN foundry_agent_threads t ON t.id=u.thread_id SET u.status='cancelled', u.lease_owner=NULL, u.lease_until=NULL,
  u.usd_micros=u.usd_micros+u.reserved_micros, u.reserved_micros=0, u.finished_at=NOW(6)
WHERE t.gmail_account_id=? AND u.status IN ('held', 'queued', 'running')`,
		`UPDATE foundry_agent_threads SET deleted_at=COALESCE(deleted_at, NOW(6)) WHERE gmail_account_id=?`,
		`DELETE FROM foundry_gmail_drafts WHERE gmail_account_id=?`,
		`DELETE FROM foundry_gmail_accounts WHERE id=?`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt, a.ID); err != nil {
			return err
		}
	}
	return nil
}

// MarkFoundryAgentThreadMailRead records, before Founder first asks Google
// for mail in the thread, that it reads its person's Gmail through the
// sign-in accountID; marking it again keeps the first time. ErrNotFound,
// and nothing may be read, when the thread is gone, an automation run's or
// read through another sign-in, or the sign-in isn't a live one of the
// thread's person.
func (s *mysqlDB) MarkFoundryAgentThreadMailRead(ctx context.Context, workspaceID, id, accountID string) error {
	return s.inTx(ctx, func(tx *mysqlDB) error {
		var locked string
		err := tx.db.QueryRowContext(ctx, `SELECT t.id FROM foundry_agent_threads t
JOIN foundry_gmail_accounts a ON a.id=? AND a.workspace_id=t.workspace_id AND a.user_id=t.user_id AND a.ended_at IS NULL
WHERE t.id=? AND t.workspace_id=? AND t.principal_kind=? AND t.kind=? AND t.deleted_at IS NULL
  AND (t.gmail_account_id IS NULL OR t.gmail_account_id=a.id)
FOR UPDATE`, accountID, id, workspaceID, access.PrincipalUser.String(), string(model.FoundryAgentThreadChat)).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_agent_threads SET gmail_account_id=?, gmail_read_at=COALESCE(gmail_read_at, NOW(6)) WHERE id=?`,
			accountID, id)
		return err
	})
}

// AskFoundryGmail ends a reply of turnID that Google asks its person about,
// while workerID holds its lease (ErrNotFound otherwise): in one transaction
// it keeps what Google asks (approval, for model.GmailQuestionKept), records
// that the turn asked (model.GmailAsked), and adds messages, the results of
// the reply's calls, as AppendFoundryAgentMessages does. ErrConflict when the
// turn already asked.
func (s *mysqlDB) AskFoundryGmail(ctx context.Context, workerID string, approval model.GmailApproval, messages []model.FoundryAgentMessage, keep int) error {
	if err := approval.Validate(); err != nil {
		return err
	}
	if len(messages) == 0 {
		return fmt.Errorf("foundry agent turn %s: Google asks about calls, whose results come with its questions", approval.TurnID)
	}
	asked, err := json.Marshal(model.GmailAsked())
	if err != nil {
		return err
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.ownFoundryAgentTurn(ctx, approval.TurnID, workerID); err != nil {
			return err
		}
		err := execOrNotFound(ctx, tx.db, `UPDATE foundry_agent_turns SET asked=CAST(? AS JSON) WHERE id=? AND asked IS NULL AND kind<>?`,
			string(asked), approval.TurnID, string(model.FoundryAgentTurnAutomation))
		if errors.Is(err, ErrNotFound) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_gmail_approvals (turn_id, sealed, key_id, expires_at)
VALUES (?, ?, ?, NOW(6) + INTERVAL ? MICROSECOND)`, approval.TurnID, approval.Sealed, approval.KeyID, model.GmailQuestionKept.Microseconds()); err != nil {
			return err
		}
		return tx.appendFoundryAgentMessages(ctx, approval.TurnID, messages, keep)
	})
}

// GetFoundryGmailApproval returns what Google asked in the turn, while it
// waits for an answer; ErrNotFound once it doesn't.
func (s *mysqlDB) GetFoundryGmailApproval(ctx context.Context, turnID string) (*model.GmailApproval, error) {
	out := model.GmailApproval{TurnID: turnID}
	err := s.db.QueryRowContext(ctx, `SELECT sealed, key_id FROM foundry_gmail_approvals WHERE turn_id=? AND choices IS NULL AND expires_at > NOW(6)`,
		turnID).Scan(&out.Sealed, &out.KeyID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// TakeFoundryGmailApproval takes, once, what Google asked and the person's
// choices for the answers turn turnID, while workerID holds its lease
// (ErrNotFound otherwise): the row is deleted before anyone reads it, so no
// answer reaches Google twice. ErrConflict when there is none to take: it was
// taken, or model.GmailAnswerKept passed.
func (s *mysqlDB) TakeFoundryGmailApproval(ctx context.Context, turnID, workerID string) (*model.GmailApproval, error) {
	var out model.GmailApproval
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		out = model.GmailApproval{}
		if err := tx.ownFoundryAgentTurn(ctx, turnID, workerID); err != nil {
			return err
		}
		var kind, choices string
		if err := tx.db.QueryRowContext(ctx, `SELECT kind, input FROM foundry_agent_turns WHERE id=?`, turnID).Scan(&kind, &out.TurnID); err != nil {
			return err
		}
		if kind != string(model.FoundryAgentTurnAnswers) {
			return fmt.Errorf("foundry agent turn %s answers nothing", turnID)
		}
		err := tx.db.QueryRowContext(ctx, `SELECT sealed, key_id, choices FROM foundry_gmail_approvals
WHERE turn_id=? AND choices IS NOT NULL AND expires_at > NOW(6) FOR UPDATE`, out.TurnID).Scan(&out.Sealed, &out.KeyID, &choices)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(choices), &out.Choices); err != nil {
			return fmt.Errorf("read the answers to what Google asked in turn %s: %w", out.TurnID, err)
		}
		_, err = tx.db.ExecContext(ctx, `DELETE FROM foundry_gmail_approvals WHERE turn_id=?`, out.TurnID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// sweepFoundryGmailApprovals deletes what Google asked that expired, and what
// no one answered in a thread that went on: it can't be answered any more
// (openFoundryAgentQuestions). It reads first and holds no turn's lock, which
// a Send takes before the row's.
func (s *mysqlDB) sweepFoundryGmailApprovals(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM foundry_gmail_approvals WHERE expires_at < NOW(6)`); err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT a.turn_id FROM foundry_gmail_approvals a JOIN foundry_agent_turns t ON t.id=a.turn_id
WHERE a.choices IS NULL AND EXISTS (SELECT 1 FROM foundry_agent_turns n
  WHERE n.thread_id=t.thread_id AND `+wentOnFoundryAgentTurn+` AND (n.created_at > t.created_at OR n.created_at=t.created_at AND n.id > t.id))`)
	if err != nil {
		return err
	}
	passed, err := scanStrings(rows)
	if err != nil {
		return err
	}
	for _, id := range passed {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM foundry_gmail_approvals WHERE turn_id=? AND choices IS NULL`, id); err != nil {
			return err
		}
	}
	return nil
}

// dueFoundryMailThread is a marked thread t to erase: its sign-in is gone,
// or it first read mail longer ago than its argument (microseconds). It
// reads marked threads only (foundry_agent_threads_gmail_idx).
const dueFoundryMailThread = `t.gmail_account_id IS NOT NULL AND (t.gmail_read_at < NOW(6) - INTERVAL ? MICROSECOND
  OR NOT EXISTS (SELECT 1 FROM foundry_gmail_accounts a WHERE a.id=t.gmail_account_id))`

// SweepFoundryGmail deletes the sign-ins Google ended model.GmailEndedKept
// ago, the expired states, and Google's questions that can't be answered any
// more (sweepFoundryGmailApprovals), settles and deletes drafts
// (sweepFoundryGmailDrafts), then erases up to limit marked threads whose
// sign-in is gone or that first read mail model.GmailThreadKept ago, hidden
// ones too (purgeFoundryAgentThreadText), each in a transaction of its own,
// and returns how many. One that fails doesn't stop the rest.
func (s *mysqlDB) SweepFoundryGmail(ctx context.Context, limit int) (int, error) {
	if limit < 1 {
		return 0, fmt.Errorf("a Gmail sweep has a limit")
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM foundry_gmail_accounts WHERE ended_at < NOW(6) - INTERVAL ? MICROSECOND`,
		model.GmailEndedKept.Microseconds()); err != nil {
		return 0, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM foundry_gmail_states WHERE expires_at < NOW(6)`); err != nil {
		return 0, err
	}
	if err := s.sweepFoundryGmailApprovals(ctx); err != nil {
		return 0, err
	}
	if err := s.sweepFoundryGmailDrafts(ctx); err != nil {
		return 0, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT t.id FROM foundry_agent_threads t WHERE `+dueFoundryMailThread+` LIMIT ?`,
		model.GmailThreadKept.Microseconds(), limit)
	if err != nil {
		return 0, err
	}
	ids, err := scanStrings(rows)
	if err != nil {
		return 0, err
	}
	purged := 0
	var failed error
	for _, id := range ids {
		err := s.inTx(ctx, func(tx *mysqlDB) error {
			// Due again under the lock: another worker may have erased it.
			var locked string
			err := tx.db.QueryRowContext(ctx, `SELECT t.id FROM foundry_agent_threads t WHERE t.id=? AND `+dueFoundryMailThread+` FOR UPDATE`,
				id, model.GmailThreadKept.Microseconds()).Scan(&locked)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			return tx.purgeFoundryAgentThreadText(ctx, id)
		})
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			failed = errors.Join(failed, fmt.Errorf("erase Founder thread %s: %w", id, err))
		default:
			purged++
		}
	}
	return purged, failed
}

// PurgeFoundryGmail deletes a deleted workspace's drafts, Gmail sign-ins and
// states;
// the sweep then erases the threads that read through them. It runs plain
// statements, so its host may run it in the transaction that deletes the
// workspace (InTx); running it again changes nothing. It never calls
// Google: each person's Google account still lists the app.
func (s *mysqlDB) PurgeFoundryGmail(ctx context.Context, workspaceID string) error {
	for _, stmt := range []string{
		`DELETE FROM foundry_gmail_drafts WHERE workspace_id=?`,
		`DELETE FROM foundry_gmail_states WHERE workspace_id=?`,
		`DELETE FROM foundry_gmail_accounts WHERE workspace_id=?`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt, workspaceID); err != nil {
			return err
		}
	}
	return nil
}
