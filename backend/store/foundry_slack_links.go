package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// GetFoundrySlackLink returns the Slack user's link in the install.
func (s *mysqlDB) GetFoundrySlackLink(ctx context.Context, installID, slackUserID string) (*model.SlackLink, error) {
	return scanFoundrySlackLink(s.db.QueryRowContext(ctx, `SELECT install_id, slack_user_id, user_id, access, created_at
FROM foundry_slack_links WHERE install_id=? AND slack_user_id=?`, installID, slackUserID))
}

// ListFoundrySlackLinks returns the install's links, oldest first.
func (s *mysqlDB) ListFoundrySlackLinks(ctx context.Context, installID string) ([]*model.SlackLink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT install_id, slack_user_id, user_id, access, created_at
FROM foundry_slack_links WHERE install_id=? ORDER BY created_at, slack_user_id`, installID)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundrySlackLink)
}

// DeleteFoundrySlackLink unlinks the Slack user, deleting their user token
// with the link it was kept under and staging the call's audit event with
// them; ErrNotFound when they weren't linked.
func (s *mysqlDB) DeleteFoundrySlackLink(ctx context.Context, installID, slackUserID string) error {
	return s.inTx(ctx, func(tx *mysqlDB) error {
		if err := execOrNotFound(ctx, tx.db, `DELETE FROM foundry_slack_links WHERE install_id=? AND slack_user_id=?`, installID, slackUserID); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_slack_user_tokens WHERE install_id=? AND slack_user_id=?`, installID, slackUserID); err != nil {
			return err
		}
		return tx.stageAudit(ctx, audit.Ref{})
	})
}

// CreateFoundrySlackLinkToken records a link token sent to the Slack user of
// the live install (ErrNotFound when it isn't live): its SHA-256 (hex),
// live for ttl. The user's earlier unspent tokens are deleted, so one at
// most is live.
func (s *mysqlDB) CreateFoundrySlackLinkToken(ctx context.Context, installID, slackUserID, tokenHash string, ttl time.Duration) error {
	if installID == "" || !model.ValidSlackID(slackUserID) || !model.ValidSHA256Hex(tokenHash) || ttl <= 0 {
		return fmt.Errorf("a Slack link token names its install and Slack user, a SHA-256 and a lifetime")
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		var id string
		err := tx.db.QueryRowContext(ctx, `SELECT id FROM foundry_slack_installs WHERE id=? AND revoked_at IS NULL FOR UPDATE`, installID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_slack_link_tokens WHERE install_id=? AND slack_user_id=? AND used_at IS NULL`,
			installID, slackUserID); err != nil {
			return err
		}
		_, err = tx.db.ExecContext(ctx, `INSERT INTO foundry_slack_link_tokens (token_hash, install_id, slack_user_id, expires_at)
VALUES (?, ?, ?, NOW(6) + INTERVAL ? MICROSECOND)`, tokenHash, installID, slackUserID, ttl.Microseconds())
		if isDuplicateKey(err) {
			return ErrConflict
		}
		return err
	})
}

// GetFoundrySlackLinkToken returns a live link token (unspent, unexpired, of
// a live install); ErrNotFound otherwise.
func (s *mysqlDB) GetFoundrySlackLinkToken(ctx context.Context, tokenHash string) (*model.SlackLinkToken, error) {
	var t model.SlackLinkToken
	err := s.db.QueryRowContext(ctx, `SELECT k.token_hash, k.install_id, k.slack_user_id, k.expires_at
FROM foundry_slack_link_tokens k JOIN foundry_slack_installs i ON i.id=k.install_id AND i.revoked_at IS NULL
WHERE k.token_hash=? AND k.used_at IS NULL AND k.expires_at > NOW(6)`, tokenHash).Scan(&t.TokenHash, &t.InstallID, &t.SlackUserID, &t.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// LinkFoundrySlackUser spends a live link token of workspaceID's live
// install (ErrNotFound otherwise, and nothing is spent) and links its Slack
// user to userID in full (model.SlackFullAccess), replacing any link of that
// Slack user, or userID's full link, in the install: one Slack user acts as
// one Foundry user, and one Foundry user has one Slack user of their own an
// install (a local owner's read-only people act as them too). A user token
// kept under a link it replaces is deleted with it. The call's audit event is
// staged naming the Slack user. The caller checks who userID is first.
func (s *mysqlDB) LinkFoundrySlackUser(ctx context.Context, workspaceID, tokenHash, userID string) (*model.SlackLink, error) {
	if userID == "" {
		return nil, fmt.Errorf("a Slack link names its Foundry user")
	}
	var out *model.SlackLink
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		var installID, slackUserID string
		err := tx.db.QueryRowContext(ctx, `SELECT k.install_id, k.slack_user_id
FROM foundry_slack_link_tokens k JOIN foundry_slack_installs i ON i.id=k.install_id AND i.revoked_at IS NULL AND i.workspace_id=?
WHERE k.token_hash=? AND k.used_at IS NULL AND k.expires_at > NOW(6) FOR UPDATE`, workspaceID, tokenHash).Scan(&installID, &slackUserID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		for _, stmt := range []struct {
			q    string
			args []any
		}{
			{`UPDATE foundry_slack_link_tokens SET used_at=NOW(6) WHERE token_hash=?`, []any{tokenHash}},
			{`DELETE FROM foundry_slack_links WHERE install_id=? AND (slack_user_id=? OR (user_id=? AND access='full'))`,
				[]any{installID, slackUserID, userID}},
			{`DELETE FROM foundry_slack_user_tokens WHERE install_id=? AND (slack_user_id=? OR user_id=?) AND NOT (slack_user_id=? AND user_id=?)`,
				[]any{installID, slackUserID, userID, slackUserID, userID}},
			{`DELETE FROM foundry_slack_access_requests WHERE install_id=? AND slack_user_id=?`, []any{installID, slackUserID}},
			{`INSERT INTO foundry_slack_links (install_id, slack_user_id, user_id) VALUES (?, ?, ?)`, []any{installID, slackUserID, userID}},
		} {
			if _, err := tx.db.ExecContext(ctx, stmt.q, stmt.args...); err != nil {
				return err
			}
		}
		if err := tx.stageAudit(ctx, audit.Ref{ID: slackUserID}); err != nil {
			return err
		}
		out, err = tx.GetFoundrySlackLink(ctx, installID, slackUserID)
		return err
	})
	return out, err
}

// AllowFoundrySlackUser links the Slack user of the live install installID
// (ErrNotFound otherwise) to userID, the local install's owner, read-only
// (model.SlackReadAccess), and drops their access request, in one
// transaction with the call's audit event. A read link is replaced; a full
// link (the owner's own) is never made read-only (ErrConflict).
func (s *mysqlDB) AllowFoundrySlackUser(ctx context.Context, installID, slackUserID, userID string) (*model.SlackLink, error) {
	if installID == "" || !model.ValidSlackID(slackUserID) || userID == "" {
		return nil, fmt.Errorf("an allowed Slack user names the install, the Slack user and the owner")
	}
	var out *model.SlackLink
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		var id string
		err := tx.db.QueryRowContext(ctx, `SELECT id FROM foundry_slack_installs WHERE id=? AND revoked_at IS NULL FOR UPDATE`, installID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		switch held, err := tx.GetFoundrySlackLink(ctx, installID, slackUserID); {
		case err == nil && held.Access == model.SlackFullAccess{}:
			return ErrConflict
		case err != nil && !errors.Is(err, ErrNotFound):
			return err
		}
		for _, stmt := range []struct {
			q    string
			args []any
		}{
			{`DELETE FROM foundry_slack_links WHERE install_id=? AND slack_user_id=?`, []any{installID, slackUserID}},
			{`INSERT INTO foundry_slack_links (install_id, slack_user_id, user_id, access) VALUES (?, ?, ?, 'read')`, []any{installID, slackUserID, userID}},
			{`DELETE FROM foundry_slack_access_requests WHERE install_id=? AND slack_user_id=?`, []any{installID, slackUserID}},
		} {
			if _, err := tx.db.ExecContext(ctx, stmt.q, stmt.args...); err != nil {
				return err
			}
		}
		if err := tx.stageAudit(ctx, audit.Ref{}); err != nil {
			return err
		}
		out, err = tx.GetFoundrySlackLink(ctx, installID, slackUserID)
		return err
	})
	return out, err
}

// ConnectFoundrySlackUser stores t, the user token Slack gave the member
// t.UserID for t.SlackUserID when they signed in to workspaceID's live
// install t.InstallID (ErrNotFound otherwise), in one transaction holding
// the install's row. The sign-in proves who they are in Slack, so:
//   - a Slack user linked to another Foundry user, or linked read-only, is
//     refused (model.SlackUserTaken);
//   - a Foundry user whose full link is to another Slack user is refused
//     (model.SlackLinkedElsewhere);
//   - a Slack user with no link is linked to t.UserID in full, and their
//     access request dropped.
//
// The token replaces the member's earlier one. The call's audit event is
// staged with it, naming the Slack user. It returns the token as stored.
func (s *mysqlDB) ConnectFoundrySlackUser(ctx context.Context, workspaceID string, t *model.SlackUserToken) (*model.SlackUserToken, error) {
	if err := t.Validate(); err != nil {
		return nil, err
	}
	var out *model.SlackUserToken
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		var id string
		err := tx.db.QueryRowContext(ctx, `SELECT id FROM foundry_slack_installs WHERE id=? AND workspace_id=? AND revoked_at IS NULL FOR UPDATE`,
			t.InstallID, workspaceID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		held, err := tx.GetFoundrySlackLink(ctx, t.InstallID, t.SlackUserID)
		switch {
		case err == nil && (held.UserID != t.UserID || held.Access != model.SlackFullAccess{}):
			return model.SlackRefusal{Reason: model.SlackUserTaken, Detail: "this Slack account is linked to another Foundry account"}
		case err != nil && !errors.Is(err, ErrNotFound):
			return err
		}
		var other string
		err = tx.db.QueryRowContext(ctx, `SELECT slack_user_id FROM foundry_slack_links
WHERE install_id=? AND user_id=? AND access='full' AND slack_user_id<>? LIMIT 1`, t.InstallID, t.UserID, t.SlackUserID).Scan(&other)
		switch {
		case err == nil:
			return model.SlackRefusal{Reason: model.SlackLinkedElsewhere, Detail: "your Foundry account is linked to another Slack account"}
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		stmts := []struct {
			q    string
			args []any
		}{
			{`DELETE FROM foundry_slack_user_tokens WHERE install_id=? AND (slack_user_id=? OR user_id=?)`, []any{t.InstallID, t.SlackUserID, t.UserID}},
			{`INSERT INTO foundry_slack_user_tokens (install_id, slack_user_id, user_id, slack_name, token_sealed, key_id, scopes)
VALUES (?, ?, ?, ?, ?, ?, ?)`, []any{t.InstallID, t.SlackUserID, t.UserID, t.SlackName, t.Token.Sealed, t.Token.KeyID, strings.Join(t.Scopes, ",")}},
		}
		if held == nil {
			stmts = append(stmts, []struct {
				q    string
				args []any
			}{
				{`INSERT INTO foundry_slack_links (install_id, slack_user_id, user_id) VALUES (?, ?, ?)`, []any{t.InstallID, t.SlackUserID, t.UserID}},
				{`DELETE FROM foundry_slack_access_requests WHERE install_id=? AND slack_user_id=?`, []any{t.InstallID, t.SlackUserID}},
			}...)
		}
		for _, stmt := range stmts {
			if _, err := tx.db.ExecContext(ctx, stmt.q, stmt.args...); err != nil {
				return err
			}
		}
		if err := tx.stageAudit(ctx, audit.Ref{ID: t.SlackUserID}); err != nil {
			return err
		}
		out, err = tx.GetFoundrySlackUserToken(ctx, t.InstallID, t.UserID)
		return err
	})
	return out, err
}

// GetFoundrySlackUserToken returns the member userID's user token for the
// install, while their Slack user's full link names them; ErrNotFound
// otherwise.
func (s *mysqlDB) GetFoundrySlackUserToken(ctx context.Context, installID, userID string) (*model.SlackUserToken, error) {
	return scanFoundrySlackUserToken(s.db.QueryRowContext(ctx, `SELECT `+foundrySlackUserTokenColumns+`
FROM foundry_slack_user_tokens k
JOIN foundry_slack_links l ON l.install_id=k.install_id AND l.slack_user_id=k.slack_user_id AND l.user_id=k.user_id AND l.access='full'
WHERE k.install_id=? AND k.user_id=?`, installID, userID))
}

// GetFoundrySlackUserTokenBySlackUser returns the user token kept for the
// install's Slack user slackUserID, whoever's it is and whatever their link
// says now; ErrNotFound when none is. It answers whether a token Slack gave
// is one Foundry keeps, never for a search.
func (s *mysqlDB) GetFoundrySlackUserTokenBySlackUser(ctx context.Context, installID, slackUserID string) (*model.SlackUserToken, error) {
	return scanFoundrySlackUserToken(s.db.QueryRowContext(ctx, `SELECT `+foundrySlackUserTokenColumns+`
FROM foundry_slack_user_tokens k WHERE k.install_id=? AND k.slack_user_id=?`, installID, slackUserID))
}

const foundrySlackUserTokenColumns = `k.install_id, k.slack_user_id, k.user_id, k.slack_name, k.token_sealed, k.key_id, k.scopes, k.created_at, k.updated_at`

func scanFoundrySlackUserToken(scanner rowScanner) (*model.SlackUserToken, error) {
	var t model.SlackUserToken
	var scopes string
	err := scanner.Scan(&t.InstallID, &t.SlackUserID, &t.UserID, &t.SlackName, &t.Token.Sealed, &t.Token.KeyID, &scopes, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.Scopes = strings.Split(scopes, ",")
	return &t, nil
}

// DeleteFoundrySlackUserToken deletes t, a user token read from the store,
// keeping its link: only while the row still holds that very token (its
// install, Foundry user, Slack user, key and sealed bytes, which a new
// sign-in's seal never repeats), so a sign-in that replaced it meanwhile
// stays. ErrNotFound when it is gone or was replaced. The call's audit
// event, if it has one (a person disconnecting their Slack search), is
// staged with the delete, naming the Slack user.
func (s *mysqlDB) DeleteFoundrySlackUserToken(ctx context.Context, t *model.SlackUserToken) error {
	return s.inTx(ctx, func(tx *mysqlDB) error {
		if err := execOrNotFound(ctx, tx.db, `DELETE FROM foundry_slack_user_tokens
WHERE install_id=? AND user_id=? AND slack_user_id=? AND key_id=? AND token_sealed=?`, t.InstallID, t.UserID, t.SlackUserID, t.Token.KeyID, t.Token.Sealed); err != nil {
			return err
		}
		return tx.stageAudit(ctx, audit.Ref{ID: t.SlackUserID})
	})
}

// DeleteFoundrySlackUserTokens deletes the user tokens of the install's
// Slack users slackUserIDs that Slack revoked at revokedAt (its event's
// time, in whole seconds), keeping their links, and returns how many it
// deleted. A token kept in a later second (a sign-in since, which Slack gave
// a new token) stays; one kept in the same second goes, as an uninstall
// event of that second ends the install (UninstallFoundrySlackTeam).
func (s *mysqlDB) DeleteFoundrySlackUserTokens(ctx context.Context, installID string, slackUserIDs []string, revokedAt time.Time) (int64, error) {
	if len(slackUserIDs) == 0 {
		return 0, nil
	}
	args := []any{installID, revokedAt.UTC().Truncate(time.Second).Add(time.Second)}
	for _, id := range slackUserIDs {
		args = append(args, id)
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM foundry_slack_user_tokens WHERE install_id=? AND updated_at < ? AND slack_user_id IN (?`+
		strings.Repeat(", ?", len(slackUserIDs)-1)+`)`, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RequestFoundrySlackAccess records that the Slack user asked to use the
// live install r.InstallID (ErrNotFound otherwise), once: requested is false
// when they had asked already (their first name stays) or are linked, so
// the bot tells them once.
func (s *mysqlDB) RequestFoundrySlackAccess(ctx context.Context, r *model.SlackAccessRequest) (requested bool, err error) {
	if err := r.Validate(); err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT IGNORE INTO foundry_slack_access_requests (install_id, slack_user_id, slack_name)
SELECT id, ?, ? FROM foundry_slack_installs i WHERE id=? AND revoked_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM foundry_slack_links l WHERE l.install_id=i.id AND l.slack_user_id=?)`,
		r.SlackUserID, r.SlackName, r.InstallID, r.SlackUserID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 1 {
		return n == 1, err
	}
	var live bool
	err = s.db.QueryRowContext(ctx, `SELECT revoked_at IS NULL FROM foundry_slack_installs WHERE id=?`, r.InstallID).Scan(&live)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !live {
		return false, ErrNotFound
	}
	return false, err
}

// ListFoundrySlackAccessRequests returns the install's access requests,
// oldest first.
func (s *mysqlDB) ListFoundrySlackAccessRequests(ctx context.Context, installID string) ([]*model.SlackAccessRequest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT install_id, slack_user_id, slack_name, created_at FROM foundry_slack_access_requests
WHERE install_id=? ORDER BY created_at, slack_user_id`, installID)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, func(r rowScanner) (*model.SlackAccessRequest, error) {
		var a model.SlackAccessRequest
		return &a, r.Scan(&a.InstallID, &a.SlackUserID, &a.SlackName, &a.CreatedAt)
	})
}

// DeleteFoundrySlackAccessRequest drops the Slack user's request, unanswered,
// staging the call's audit event with it (an owner declining it); ErrNotFound
// when there was none.
func (s *mysqlDB) DeleteFoundrySlackAccessRequest(ctx context.Context, installID, slackUserID string) error {
	return s.inTx(ctx, func(tx *mysqlDB) error {
		if err := execOrNotFound(ctx, tx.db, `DELETE FROM foundry_slack_access_requests WHERE install_id=? AND slack_user_id=?`,
			installID, slackUserID); err != nil {
			return err
		}
		return tx.stageAudit(ctx, audit.Ref{})
	})
}
