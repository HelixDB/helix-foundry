package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// Helix Foundry for Slack (migrations/20261213000000_foundry_slack.sql):
// installs, their sealed tokens and the OAuth states that start them; linked
// Slack users and their one-time link tokens; the Founder thread each Slack
// thread continues; intake, what Slack sent, claimed one conversation row at
// a time under a fenced lease; and replies, the turns a worker follows into
// Slack under a lease it keeps for the whole follow.
//
// Leases are fenced: a claim writes a fresh random lease_owner, which every
// write of the claim names, so a worker whose lease was reclaimed changes
// nothing (ErrNotFound). Times are the database's (NOW(6)), so replicas'
// clocks never disagree about a lease.

const foundrySlackInstallColumns = `id, workspace_id, team_id, enterprise_id, team_name, app_id, bot_user_id, scopes, installed_by_user_id,
       installed_by_slack_user_id, created_at, updated_at, revoked_at, uninstalled_at, bot_id, installer_admin, events_limited_at, bot_credential_id,
       bot_scope, relay_link_id, relay_workspace_id, feed_on, follow_on`

const foundrySlackThreadColumns = `s.id, s.install_id, s.channel_id, s.thread_ts, s.slack_user_id, s.agent_thread_id, s.created_at, s.last_at,
       s.bot_at, s.others_at`

const foundrySlackIntakeColumns = `id, install_id, dedupe_key, kind, conversation, slack_user_id, payload,
       JSON_UNQUOTE(JSON_EXTRACT(payload, '$.input')), status, attempts, failures, next_attempt_at, lease_owner, lease_until, waits_on_turn,
       error, created_at, finished_at`

const foundrySlackReplyColumns = `turn_id, install_id, channel_id, thread_ts, slack_user_id, message_ts, after_seq, posted, status, lease_owner,
       lease_until, next_poll_at, next_update_at, created_at, finished_at`

// goneFoundrySlackThread is a Slack thread mapping s whose Founder thread
// was deleted, or is gone.
const goneFoundrySlackThread = `NOT EXISTS (SELECT 1 FROM foundry_agent_threads t WHERE t.id=s.agent_thread_id AND t.deleted_at IS NULL)`

// dueFoundrySlackThread is a Slack thread mapping s whose Founder thread's
// Slack-born text is due for the purge: idle since before its argument (a
// duration in microseconds), its install revoked or gone, or its Founder
// thread deleted or gone. It reads the install and the Founder thread in
// subqueries, so a locking read of s locks s alone: Vitess cannot parse
// FOR UPDATE OF.
const dueFoundrySlackThread = `(s.last_at < NOW(6) - INTERVAL ? MICROSECOND
  OR NOT EXISTS (SELECT 1 FROM foundry_slack_installs i WHERE i.id=s.install_id AND i.revoked_at IS NULL)
  OR ` + goneFoundrySlackThread + `)`

// --- Installs ---

// GetFoundrySlackInstall returns the workspace's own live install (not one
// serving a local install through its link); ErrNotFound when it has none.
func (s *mysqlDB) GetFoundrySlackInstall(ctx context.Context, workspaceID string) (*model.SlackInstall, error) {
	return scanFoundrySlackInstall(s.db.QueryRowContext(ctx, "SELECT "+foundrySlackInstallColumns+`
FROM foundry_slack_installs WHERE live_destination=?`, model.SlackDestinationKey(workspaceID, model.SlackServesWorkspace{})))
}

// GetFoundrySlackInstallByTeam returns the Slack team's live install, which
// Slack's requests are resolved to; ErrNotFound when it has none.
func (s *mysqlDB) GetFoundrySlackInstallByTeam(ctx context.Context, teamID string) (*model.SlackInstall, error) {
	return scanFoundrySlackInstall(s.db.QueryRowContext(ctx, "SELECT "+foundrySlackInstallColumns+`
FROM foundry_slack_installs WHERE live_team=?`, teamID))
}

// GetFoundrySlackInstallByID returns an install, live or revoked.
func (s *mysqlDB) GetFoundrySlackInstallByID(ctx context.Context, id string) (*model.SlackInstall, error) {
	return scanFoundrySlackInstall(s.db.QueryRowContext(ctx, "SELECT "+foundrySlackInstallColumns+`
FROM foundry_slack_installs WHERE id=?`, id))
}

// GetFoundrySlackInstallToken returns an install's sealed bot token, kept
// until Slack is told of its uninstall (ErrNotFound after).
func (s *mysqlDB) GetFoundrySlackInstallToken(ctx context.Context, installID string) (model.SlackSealedToken, error) {
	var t model.SlackSealedToken
	err := s.db.QueryRowContext(ctx, `SELECT token_sealed, key_id FROM foundry_slack_install_tokens WHERE install_id=?`, installID).
		Scan(&t.Sealed, &t.KeyID)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// ListFoundrySlackUninstalls returns up to limit revoked installs Slack
// hasn't been told of yet, longest revoked first, for the sweep to call
// apps.uninstall with their tokens and then MarkFoundrySlackUninstalled.
func (s *mysqlDB) ListFoundrySlackUninstalls(ctx context.Context, limit int) ([]*model.SlackInstall, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundrySlackInstallColumns+`
FROM foundry_slack_installs WHERE revoked_at IS NOT NULL AND uninstalled_at IS NULL ORDER BY revoked_at, id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundrySlackInstall)
}

// InstallFoundrySlack records an OAuth install of in.TeamID for
// in.WorkspaceID, serving in.Destination (nil is the workspace's own;
// model.SlackServesRelay a local install through its link, which must be
// the workspace's and live: ErrNotFound otherwise), with the bot token seal
// makes for the install's id, in one transaction holding the workspace's
// lock (ErrNotFound when it is deleted):
//   - a revoked install of the team that Slack hasn't been told of refuses it
//     (model.SlackDisconnecting): the sweep's apps.uninstall must never reach
//     a newer install;
//   - a live install of the team for another destination refuses it
//     (model.SlackTeamTaken);
//   - a live install of another team for the destination refuses it
//     (model.SlackInstalled);
//   - a live install of the team for the destination is a reinstall: it
//     keeps its id, links and threads, and takes in's names, scopes,
//     installers and a new token (reinstalled true);
//   - but a relayed one through another link is replaced: revoked and
//     uninstalled here (Slack keeps the app, which this install holds now),
//     cleared as a disconnect clears one, and in inserted with its own id,
//     so the new link's local install mirrors it afresh, whatever the old
//     link's local install revoked of the old one;
//   - else in is inserted with its token.
//
// Either way the install has its Tier-1 slots (foundry_slack_slots). A new
// install of a team the workspace's feeds read (one whose install was
// removed) takes them over (repointFoundrySlackFeeds); a relayed install's
// feeds are its local install's.
//
// It returns the install as stored, and stages the call's audit event in
// in's workspace. Two workspaces installing one team at once may deadlock
// on the team's gap lock: the loser runs again, and is refused.
func (s *mysqlDB) InstallFoundrySlack(ctx context.Context, in *model.SlackInstall,
	seal func(installID string) (model.SlackSealedToken, error)) (*model.SlackInstall, bool, error) {
	if err := in.Validate(); err != nil {
		return nil, false, err
	}
	var relayLink, localWorkspace sql.NullString
	switch d := in.Destination.(type) {
	case nil, model.SlackServesWorkspace:
	case model.SlackServesRelay:
		if d.LinkID == "" || d.LocalWorkspaceID == "" {
			return nil, false, fmt.Errorf("a relayed Slack install names its link and local workspace")
		}
		relayLink, localWorkspace = sql.NullString{String: d.LinkID, Valid: true}, sql.NullString{String: d.LocalWorkspaceID, Valid: true}
	default:
		return nil, false, fmt.Errorf("unknown Slack destination %T", in.Destination)
	}
	destination := model.SlackDestinationKey(in.WorkspaceID, in.Destination)
	var out *model.SlackInstall
	reinstalled := false
	install := func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		out, reinstalled = nil, false
		if err := tx.workspaces.Lock(ctx, tx.db, in.WorkspaceID); err != nil {
			return err
		}
		if relayLink.Valid {
			var locked string
			err := tx.db.QueryRowContext(ctx, `SELECT id FROM foundry_relay_links WHERE id=? AND workspace_id=? AND revoked_at IS NULL FOR UPDATE`,
				relayLink.String, in.WorkspaceID).Scan(&locked)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
		}
		rows, err := tx.db.QueryContext(ctx, "SELECT "+foundrySlackInstallColumns+`
FROM foundry_slack_installs WHERE (team_id=? AND uninstalled_at IS NULL) OR live_destination=? ORDER BY revoked_at IS NULL FOR UPDATE`,
			in.TeamID, destination)
		if err != nil {
			return err
		}
		held, err := scanAll(rows, scanFoundrySlackInstall)
		if err != nil {
			return err
		}
		id := in.ID
		var replaced []string
		for _, h := range held {
			if old, ok := h.Destination.(model.SlackServesRelay); ok && relayLink.Valid && h.TeamID == in.TeamID && h.RevokedAt == nil &&
				model.SlackDestinationKey(h.WorkspaceID, h.Destination) == destination && old.LinkID != relayLink.String {
				replaced = append(replaced, h.ID)
				continue
			}
			switch {
			case h.TeamID == in.TeamID && h.RevokedAt != nil:
				return model.SlackRefusal{Reason: model.SlackDisconnecting,
					Detail: "Helix is still disconnecting this Slack workspace; try again in a minute"}
			case h.TeamID == in.TeamID && model.SlackDestinationKey(h.WorkspaceID, h.Destination) != destination:
				return model.SlackRefusal{Reason: model.SlackTeamTaken,
					Detail: "this Slack workspace is connected to another Foundry workspace"}
			case h.TeamID != in.TeamID:
				return model.SlackRefusal{Reason: model.SlackInstalled,
					Detail: "this Foundry workspace is connected to another Slack workspace; disconnect it first"}
			}
			id, reinstalled = h.ID, true
		}
		if len(replaced) > 0 {
			ids, args := idPlaceholders(len(replaced)), toAnySlice(replaced)
			if err := tx.revokeFoundrySlackMirror(ctx, `SELECT id FROM foundry_slack_installs WHERE id IN (`+ids+`)`, args...); err != nil {
				return err
			}
			if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_slack_install_tokens WHERE install_id IN (`+ids+`)`, args...); err != nil {
				return err
			}
		}
		token, err := seal(id)
		if err != nil {
			return fmt.Errorf("seal the Slack install's token: %w", err)
		}
		if len(token.Sealed) == 0 || token.KeyID == "" {
			return fmt.Errorf("a Slack install's token is sealed under a key")
		}
		scopes := strings.Join(in.Scopes, ",")
		if reinstalled {
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_slack_installs
SET enterprise_id=?, team_name=?, app_id=?, bot_user_id=?, scopes=?, installed_by_user_id=?, installed_by_slack_user_id=?, relay_link_id=?,
  updated_at=NOW(6)
WHERE id=?`, in.EnterpriseID, in.TeamName, in.AppID, in.BotUserID, scopes, in.InstalledByUserID, in.InstalledBySlackUserID, relayLink, id); err != nil {
				return err
			}
		} else {
			_, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_slack_installs
  (id, workspace_id, relay_link_id, relay_workspace_id, team_id, enterprise_id, team_name, app_id, bot_user_id, scopes, installed_by_user_id,
   installed_by_slack_user_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, in.WorkspaceID, relayLink, localWorkspace, in.TeamID, in.EnterpriseID, in.TeamName, in.AppID,
				in.BotUserID, scopes, in.InstalledByUserID, in.InstalledBySlackUserID)
			var me *mysql.MySQLError
			switch {
			case errors.As(err, &me) && me.Number == 1062 && strings.Contains(me.Message, "foundry_slack_installs_team_uq"):
				// Another workspace's install of the team committed first.
				return model.SlackRefusal{Reason: model.SlackTeamTaken,
					Detail: "this Slack workspace is connected to another Foundry workspace"}
			case isDuplicateKey(err):
				return ErrConflict
			case err != nil:
				return err
			}
		}
		if _, err := tx.db.ExecContext(ctx, `REPLACE INTO foundry_slack_install_tokens (install_id, token_sealed, key_id) VALUES (?, ?, ?)`,
			id, token.Sealed, token.KeyID); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `INSERT IGNORE INTO foundry_slack_slots (install_id, method) VALUES (?, ?), (?, ?)`,
			id, model.SlackSlotHistory, id, model.SlackSlotReplies); err != nil {
			return err
		}
		if !reinstalled && !relayLink.Valid {
			if err := tx.repointFoundrySlackFeeds(ctx, in.WorkspaceID, in.TeamID, id); err != nil {
				return err
			}
		}
		// The call's event is the workspace's, whose install it is.
		if err := tx.stageAudit(ctx, audit.Ref{WorkspaceID: in.WorkspaceID, ID: in.WorkspaceID}); err != nil {
			return err
		}
		out, err = scanFoundrySlackInstall(tx.db.QueryRowContext(ctx, "SELECT "+foundrySlackInstallColumns+` FROM foundry_slack_installs WHERE id=?`, id))
		return err
	}
	err := s.WithTx(ctx, install)
	for tries := 1; isDeadlock(err) && tries < 3; tries++ {
		err = s.WithTx(ctx, install)
	}
	if err != nil {
		return nil, false, err
	}
	return out, reinstalled, nil
}

// RevokeFoundrySlackInstall disconnects the workspace's live install
// installID (ErrNotFound when it isn't one): it is revoked, and, when
// uninstalled (apps.uninstall succeeded), uninstalled with its token
// deleted; else the token stays for the sweep (ListFoundrySlackUninstalls).
// Its links, link tokens, open intake and replies are deleted; its threads'
// Slack-born text is due for PurgeFoundrySlackThreads at once. The call's
// audit event is staged with it.
func (s *mysqlDB) RevokeFoundrySlackInstall(ctx context.Context, workspaceID, installID string, uninstalled bool) error {
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := execOrNotFound(ctx, tx.db, `UPDATE foundry_slack_installs SET revoked_at=NOW(6), uninstalled_at=IF(?, NOW(6), NULL)
WHERE id=? AND workspace_id=? AND revoked_at IS NULL`, uninstalled, installID, workspaceID); err != nil {
			return err
		}
		if uninstalled {
			if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_slack_install_tokens WHERE install_id=?`, installID); err != nil {
				return err
			}
		}
		if err := tx.clearFoundrySlackInstall(ctx, `SELECT ?`, false, installID); err != nil {
			return err
		}
		return tx.stageAudit(ctx, audit.Ref{})
	})
}

// MarkFoundrySlackUninstalled records that Slack was told of a revoked
// install's uninstall, deleting its token; ErrNotFound when it isn't revoked
// or Slack knew already.
func (s *mysqlDB) MarkFoundrySlackUninstalled(ctx context.Context, installID string) error {
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := execOrNotFound(ctx, tx.db, `UPDATE foundry_slack_installs SET uninstalled_at=NOW(6)
WHERE id=? AND revoked_at IS NOT NULL AND uninstalled_at IS NULL`, installID); err != nil {
			return err
		}
		_, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_slack_install_tokens WHERE install_id=?`, installID)
		return err
	})
}

// UninstallFoundrySlackTeam takes Slack's app_uninstalled or (bot)
// tokens_revoked event for teamID, sent at eventTime, in one transaction:
// a team with no live install is model.SlackUninstallUnknownTeam, and
// nothing is recorded; else the event is recorded in intake, done, as
// intakeID under dedupeKey (model.SlackUninstallDuplicate when it was
// already). An event sent before the live install's last install or
// reinstall (Slack's event_time is whole seconds, so to the second) is
// model.SlackUninstallStale and changes nothing more; else the install is
// revoked and uninstalled, and its token, links, link tokens, open intake
// and replies are deleted (model.SlackUninstallDone), and the install's
// workspace records it in its audit log, as the Slack worker's
// (slack_uninstalled). No Slack call is made.
func (s *mysqlDB) UninstallFoundrySlackTeam(ctx context.Context, teamID, intakeID, dedupeKey string, eventTime time.Time) (
	model.SlackUninstallOutcome, error) {
	if intakeID == "" || !model.ValidSlackDedupe(dedupeKey) {
		return "", fmt.Errorf("a Slack uninstall is recorded under an intake id and an event's dedupe key")
	}
	var outcome model.SlackUninstallOutcome
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		live, err := scanFoundrySlackInstall(tx.db.QueryRowContext(ctx, "SELECT "+foundrySlackInstallColumns+`
FROM foundry_slack_installs WHERE live_team=? FOR UPDATE`, teamID))
		if errors.Is(err, ErrNotFound) {
			outcome = model.SlackUninstallUnknownTeam
			return nil
		}
		if err != nil {
			return err
		}
		_, err = tx.db.ExecContext(ctx, `INSERT INTO foundry_slack_intake (id, install_id, dedupe_key, kind, status, finished_at)
VALUES (?, ?, ?, 'event', 'done', NOW(6))`, intakeID, live.ID, dedupeKey)
		if isDuplicateKey(err) {
			outcome = model.SlackUninstallDuplicate
			return nil
		}
		if err != nil {
			return err
		}
		if eventTime.Before(live.UpdatedAt.Truncate(time.Second)) {
			outcome = model.SlackUninstallStale
			return nil
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_slack_installs SET revoked_at=NOW(6), uninstalled_at=NOW(6) WHERE id=?`,
			live.ID); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_slack_install_tokens WHERE install_id=?`, live.ID); err != nil {
			return err
		}
		outcome = model.SlackUninstallDone
		if err := tx.clearFoundrySlackInstall(ctx, `SELECT ?`, false, live.ID); err != nil {
			return err
		}
		return appendSystemAudit(ctx, tx.db, audit.Event{WorkspaceID: live.WorkspaceID, Action: audit.ActionSlackUninstalled,
			Actor: audit.System{Worker: audit.WorkerSlack}, Resource: audit.Resource{Type: audit.ResourceTypeSlackInstall, ID: live.WorkspaceID}})
	})
	if err != nil {
		return "", err
	}
	return outcome, nil
}

// PurgeFoundrySlack ends a deleted workspace's Slack: its live installs,
// relayed ones too, are revoked (the sweep tells Slack), and its relay links;
// its OAuth states and relay codes, and every install's links, link tokens,
// intake, replies and relay rows, are deleted; its threads'
// Slack-born text is due for PurgeFoundrySlackThreads at once. It runs plain
// statements, so its host may run it in the transaction that deletes the
// workspace (InTx); running it again changes nothing.
func (s *mysqlDB) PurgeFoundrySlack(ctx context.Context, workspaceID string) error {
	for _, stmt := range []string{
		`UPDATE foundry_slack_installs SET revoked_at=NOW(6) WHERE workspace_id=? AND revoked_at IS NULL`,
		`DELETE FROM foundry_slack_install_states WHERE workspace_id=?`,
		`UPDATE foundry_relay_links SET revoked_at=NOW(6) WHERE workspace_id=? AND revoked_at IS NULL`,
		`DELETE FROM foundry_relay_codes WHERE workspace_id=?`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt, workspaceID); err != nil {
			return err
		}
	}
	return s.clearFoundrySlackInstall(ctx, `SELECT id FROM foundry_slack_installs WHERE workspace_id=?`, true, workspaceID)
}

// clearFoundrySlackInstall deletes the links, people's user tokens, link
// tokens, access requests, replies and open intake (every intake row when all) of the installs
// installs selects with args; and, of a relayed one, expires its open
// deliveries, unnoticed, and deletes its feed and what its calls may name.
// Done and failed intake rows, and acked and expired deliveries, hold no
// payload, and keep deduping Slack's retries until they are pruned.
func (s *mysqlDB) clearFoundrySlackInstall(ctx context.Context, installs string, all bool, args ...any) error {
	intake := `DELETE FROM foundry_slack_intake WHERE install_id IN (` + installs + `) AND status IN ('queued', 'running')`
	if all {
		intake = `DELETE FROM foundry_slack_intake WHERE install_id IN (` + installs + `)`
	}
	for _, stmt := range []string{
		`DELETE FROM foundry_slack_links WHERE install_id IN (` + installs + `)`,
		`DELETE FROM foundry_slack_user_tokens WHERE install_id IN (` + installs + `)`,
		`DELETE FROM foundry_slack_link_tokens WHERE install_id IN (` + installs + `)`,
		`DELETE FROM foundry_slack_access_requests WHERE install_id IN (` + installs + `)`,
		`DELETE FROM foundry_slack_replies WHERE install_id IN (` + installs + `)`,
		intake,
		`UPDATE foundry_relay_deliveries SET status='expired', payload=NULL, lease_until=NULL, finished_at=NOW(6)
WHERE install_id IN (` + installs + `) AND status IN ('queued', 'leased')`,
		`DELETE FROM foundry_relay_feed WHERE install_id IN (` + installs + `)`,
		`DELETE FROM foundry_relay_channels WHERE install_id IN (` + installs + `)`,
		`DELETE FROM foundry_relay_users WHERE install_id IN (` + installs + `)`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt, args...); err != nil {
			return err
		}
	}
	return nil
}

// --- Install states ---

// CreateFoundrySlackInstallState records an install the member userID
// started for workspaceID: its state's SHA-256 (hex), live for ttl, and
// where the site goes once Slack hands it back ("" for Connectors › Slack;
// the caller checks it against its allowlist). ErrConflict when the hash is
// taken.
func (s *mysqlDB) CreateFoundrySlackInstallState(ctx context.Context, workspaceID, userID, stateHash, returnPath string, ttl time.Duration) error {
	if workspaceID == "" || userID == "" || !model.ValidSHA256Hex(stateHash) || ttl <= 0 || len(returnPath) > 255 {
		return fmt.Errorf("a Slack install state names its workspace and member, a SHA-256, a lifetime, and a return path of at most 255 bytes")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_slack_install_states (state_hash, workspace_id, user_id, return_path, expires_at)
VALUES (?, ?, ?, ?, NOW(6) + INTERVAL ? MICROSECOND)`, stateHash, workspaceID, userID, nullString(returnPath), ttl.Microseconds())
	if isDuplicateKey(err) {
		return ErrConflict
	}
	return err
}

// CreateFoundrySlackRelayInstallState records an install a local install
// started through its live link linkID (ErrNotFound otherwise) for its
// workspace localWorkspaceID: its state's SHA-256 (hex), live for ttl, as
// the link's creator, whose answer goes back to the link's own Settings ›
// Slack (RelayLink.ReturnTo). ErrConflict when the hash is taken.
func (s *mysqlDB) CreateFoundrySlackRelayInstallState(ctx context.Context, linkID, localWorkspaceID, stateHash string, ttl time.Duration) error {
	if linkID == "" || localWorkspaceID == "" || !model.ValidSHA256Hex(stateHash) || ttl <= 0 {
		return fmt.Errorf("a relayed Slack install state names its link and local workspace, a SHA-256 and a lifetime")
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO foundry_slack_install_states
  (state_hash, workspace_id, user_id, relay_link_id, relay_workspace_id, return_to, expires_at)
SELECT ?, workspace_id, created_by_user_id, id, ?, CONCAT(redirect_origin, ?), NOW(6) + INTERVAL ? MICROSECOND
FROM foundry_relay_links WHERE id=? AND revoked_at IS NULL`, stateHash, localWorkspaceID, model.RelaySettingsPath, ttl.Microseconds(), linkID)
	if isDuplicateKey(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return cmp.Or(err, ErrNotFound)
	}
	return nil
}

// CreateFoundrySlackConnectState records a sign-in the member userID started
// to workspaceID's install (model.SlackStateConnect): its state's SHA-256
// (hex), live for ttl. ErrConflict when the hash is taken.
func (s *mysqlDB) CreateFoundrySlackConnectState(ctx context.Context, workspaceID, userID, stateHash string, ttl time.Duration) error {
	if workspaceID == "" || userID == "" || !model.ValidSHA256Hex(stateHash) || ttl <= 0 {
		return fmt.Errorf("a Slack sign-in state names its workspace and member, a SHA-256 and a lifetime")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_slack_install_states (state_hash, workspace_id, user_id, purpose, expires_at)
VALUES (?, ?, ?, ?, NOW(6) + INTERVAL ? MICROSECOND)`, stateHash, workspaceID, userID, string(model.SlackStateConnect), ttl.Microseconds())
	if isDuplicateKey(err) {
		return ErrConflict
	}
	return err
}

// SpendFoundrySlackInstallState spends the state, once, for the member who
// started it and the flow it started (purpose): ErrNotFound when it is
// absent, expired, spent, another's or another flow's (which leaves it
// unspent).
func (s *mysqlDB) SpendFoundrySlackInstallState(ctx context.Context, stateHash, userID string, purpose model.SlackStatePurpose) (
	*model.SlackInstallState, error) {
	if _, err := model.ParseSlackStatePurpose(string(purpose)); err != nil {
		return nil, err
	}
	var out model.SlackInstallState
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		var returnPath, relayLink, localWorkspace, returnTo sql.NullString
		var stored string
		err := tx.db.QueryRowContext(ctx, `SELECT state_hash, workspace_id, user_id, purpose, return_path, relay_link_id, relay_workspace_id, return_to,
  expires_at FROM foundry_slack_install_states
WHERE state_hash=? AND user_id=? AND purpose=? AND used_at IS NULL AND expires_at > NOW(6) FOR UPDATE`, stateHash, userID, string(purpose)).
			Scan(&out.StateHash, &out.WorkspaceID, &out.UserID, &stored, &returnPath, &relayLink, &localWorkspace, &returnTo, &out.ExpiresAt)
		out.Purpose = model.SlackStatePurpose(stored)
		out.ReturnPath, out.ReturnTo, out.Destination = returnPath.String, returnTo.String, model.SlackServesWorkspace{}
		if relayLink.Valid {
			out.Destination = model.SlackServesRelay{LinkID: relayLink.String, LocalWorkspaceID: localWorkspace.String}
		}
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_slack_install_states SET used_at=NOW(6) WHERE state_hash=?`, stateHash)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// --- Links and link tokens ---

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
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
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
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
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
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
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

// --- People's user tokens ---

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
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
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

// --- Threads ---

// GetFoundrySlackThread returns the Founder thread the Slack thread
// continues for slackUserID ("" in bot mode); ErrNotFound when it has none,
// or its Founder thread was deleted (which counts as none).
func (s *mysqlDB) GetFoundrySlackThread(ctx context.Context, installID, channelID, threadTS, slackUserID string) (*model.SlackThread, error) {
	return scanFoundrySlackThread(s.db.QueryRowContext(ctx, "SELECT "+foundrySlackThreadColumns+`
FROM foundry_slack_threads s JOIN foundry_agent_threads t ON t.id=s.agent_thread_id AND t.deleted_at IS NULL
WHERE s.install_id=? AND s.channel_id=? AND s.thread_ts=? AND s.slack_user_id=?`, installID, channelID, threadTS, slackUserID))
}

// CreateFoundrySlackThread records the Founder thread a Slack thread now
// continues. A mapping is never overwritten while its Founder thread lives
// (ErrConflict, the existing one kept); one whose Founder thread was deleted
// is purged (PurgeFoundrySlackThreads) and replaced, in one transaction.
func (s *mysqlDB) CreateFoundrySlackThread(ctx context.Context, m *model.SlackThread) error {
	switch {
	case m.ID == "" || m.InstallID == "" || m.AgentThreadID == "":
		return fmt.Errorf("a Slack thread names itself, its install and its Founder thread")
	case !model.ValidSlackID(m.ChannelID) || !model.ValidSlackTS(m.ThreadTS) || m.SlackUserID != "" && !model.ValidSlackID(m.SlackUserID):
		return fmt.Errorf("a Slack thread names its channel, thread and Slack user")
	}
	insert := func(tx *mysqlDB) error {
		_, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_slack_threads (id, install_id, channel_id, thread_ts, slack_user_id, agent_thread_id)
VALUES (?, ?, ?, ?, ?, ?)`, m.ID, m.InstallID, m.ChannelID, m.ThreadTS, m.SlackUserID, m.AgentThreadID)
		return err
	}
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		err := insert(tx)
		if !isDuplicateKey(err) {
			return err
		}
		var oldID string
		err = tx.db.QueryRowContext(ctx, `SELECT id FROM foundry_slack_threads WHERE install_id=? AND channel_id=? AND thread_ts=? AND slack_user_id=?`,
			m.InstallID, m.ChannelID, m.ThreadTS, m.SlackUserID).Scan(&oldID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict // the id was taken
		}
		if err != nil {
			return err
		}
		switch err := tx.purgeDueFoundrySlackThread(ctx, oldID, goneFoundrySlackThread); {
		case errors.Is(err, ErrNotFound):
			// The Slack thread already continues a live Founder thread: one
			// Slack thread never makes two.
			return ErrConflict
		case err != nil:
			return err
		}
		return insert(tx)
	})
}

// TouchFoundrySlackThread records a Slack message the thread took now, which
// keeps its text from the purge for model.SlackThreadIdle.
func (s *mysqlDB) TouchFoundrySlackThread(ctx context.Context, id string) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_threads SET last_at=NOW(6) WHERE id=?`, id)
}

// PurgeFoundrySlackThreads purges up to limit Slack-born Founder threads
// whose text is due: of a revoked install, or idle for idle
// (model.SlackThreadIdle) since their last Slack message. (A Founder thread
// deleted on the site is purged as it is deleted: DeleteFoundryAgentThread.)
// Each in a transaction of its own: its live turn is cancelled (charging
// what it reserved); its messages, events and actions are deleted; its turns
// are kept for the spend sums that read them, with their text (a message's
// input, answers, what they asked, page context) blanked; the thread is
// deleted, its title blanked; and its mapping is deleted. It returns how
// many it purged.
//
// Its candidates are read by index: a revoked install's mappings through the
// installs' revoked_at and the mappings' install_id, the idle ones through
// last_at; each is checked again under its locks.
func (s *mysqlDB) PurgeFoundrySlackThreads(ctx context.Context, idle time.Duration, limit int) (int, error) {
	if idle <= 0 || limit < 1 {
		return 0, fmt.Errorf("a Slack thread purge has an idle time and a limit")
	}
	var ids []string
	for _, q := range []struct {
		query string
		args  []any
	}{
		{foundrySlackRevokedThreads, nil},
		{foundrySlackIdleThreads, []any{idle.Microseconds()}},
	} {
		rows, err := s.db.QueryContext(ctx, q.query, append(q.args, limit-len(ids))...)
		if err != nil {
			return 0, err
		}
		more, err := scanAll(rows, func(r rowScanner) (string, error) {
			var id string
			return id, r.Scan(&id)
		})
		if err != nil {
			return 0, err
		}
		ids = append(ids, more...)
		if len(ids) >= limit {
			break
		}
	}
	purged := 0
	for _, id := range ids {
		err := s.WithTx(ctx, func(txDB Store) error {
			// Due again under the locks: a message since the read keeps it.
			return txDB.(*mysqlDB).purgeDueFoundrySlackThread(ctx, id, dueFoundrySlackThread, idle.Microseconds())
		})
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return purged, err
		default:
			purged++
		}
	}
	return purged, nil
}

// foundrySlackRevokedThreads selects up to a limit of the mappings of
// revoked installs (foundry_slack_installs_sweep_idx, then the mappings'
// unique key's install_id). An install is never deleted, so none is gone.
const foundrySlackRevokedThreads = `SELECT s.id FROM foundry_slack_installs i JOIN foundry_slack_threads s ON s.install_id=i.id
WHERE i.revoked_at IS NOT NULL LIMIT ?`

// foundrySlackIdleThreads selects up to a limit of the mappings idle since
// before its first argument (microseconds), longest idle first
// (foundry_slack_threads_last_idx).
const foundrySlackIdleThreads = `SELECT id FROM foundry_slack_threads WHERE last_at < NOW(6) - INTERVAL ? MICROSECOND ORDER BY last_at, id LIMIT ?`

// purgeDueFoundrySlackThread purges the mapping mappingID
// (purgeFoundrySlackThread) when due, a condition on the mapping s with
// args, holds under its locks; ErrNotFound when it doesn't, or the mapping
// is gone. It locks the Founder thread first, then the mapping: the order
// DeleteFoundryAgentThread takes them in.
func (s *mysqlDB) purgeDueFoundrySlackThread(ctx context.Context, mappingID, due string, args ...any) error {
	var agentThread string
	err := s.db.QueryRowContext(ctx, `SELECT agent_thread_id FROM foundry_slack_threads WHERE id=?`, mappingID).Scan(&agentThread)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var locked string
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM foundry_agent_threads WHERE id=? FOR UPDATE`, agentThread).Scan(&locked); err != nil &&
		!errors.Is(err, sql.ErrNoRows) {
		return err
	}
	err = s.db.QueryRowContext(ctx, `SELECT s.id FROM foundry_slack_threads s WHERE s.id=? AND s.agent_thread_id=? AND `+due+` FOR UPDATE`,
		append([]any{mappingID, agentThread}, args...)...).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return s.purgeFoundrySlackThread(ctx, mappingID, agentThread)
}

// purgeFoundrySlackThreadsOf purges the Slack-born text of agentThreadID,
// whose lock the caller holds, and deletes its mappings
// (DeleteFoundryAgentThread).
func (s *mysqlDB) purgeFoundrySlackThreadsOf(ctx context.Context, agentThreadID string) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM foundry_slack_threads WHERE agent_thread_id=? FOR UPDATE`, agentThreadID)
	if err != nil {
		return err
	}
	mappings, err := scanAll(rows, func(r rowScanner) (string, error) {
		var id string
		return id, r.Scan(&id)
	})
	if err != nil {
		return err
	}
	for _, id := range mappings {
		if err := s.purgeFoundrySlackThread(ctx, id, agentThreadID); err != nil {
			return err
		}
	}
	return nil
}

// purgeFoundrySlackThread purges the Founder thread's Slack-born text and
// deletes the mapping, with who spoke in it (PurgeFoundrySlackThreads); the
// caller holds the Founder thread's lock and the mapping's.
func (s *mysqlDB) purgeFoundrySlackThread(ctx context.Context, mappingID, agentThreadID string) error {
	for _, stmt := range []string{
		`UPDATE foundry_agent_turns SET status='cancelled', ` + endedFoundryAgentTurn + `
WHERE thread_id=? AND status IN ('held', 'queued', 'running')`,
		`DELETE e FROM foundry_agent_events e JOIN foundry_agent_turns t ON t.id=e.turn_id WHERE t.thread_id=?`,
		`DELETE FROM foundry_agent_messages WHERE thread_id=?`,
		`DELETE FROM foundry_agent_actions WHERE thread_id=?`,
		// An answers turn's input is the asking turn's id, an action
		// result's the action's: only a message's is text.
		`UPDATE foundry_agent_turns SET input=IF(kind='message', '', input), answers=IF(answers IS NULL, NULL, JSON_ARRAY()), asked=NULL,
  page_context=NULL WHERE thread_id=?`,
		`UPDATE foundry_agent_threads SET title='', deleted_at=COALESCE(deleted_at, NOW(6)) WHERE id=?`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt, agentThreadID); err != nil {
			return err
		}
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM foundry_slack_thread_people WHERE thread_id=?`, mappingID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM foundry_slack_threads WHERE id=?`, mappingID)
	return err
}

// --- Intake ---

// QueueFoundrySlackIntake queues what Slack sent; ErrConflict when its
// dedupe key was queued already (a retry, which Slack is answered 200).
func (s *mysqlDB) QueueFoundrySlackIntake(ctx context.Context, in *model.SlackIntake) error {
	if err := in.Validate(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_slack_intake (id, install_id, dedupe_key, kind, conversation, slack_user_id, payload)
VALUES (?, ?, ?, ?, ?, ?, ?)`, in.ID, in.InstallID, in.DedupeKey, string(in.Kind), in.Conversation, in.SlackUserID, string(in.Payload))
	if isDuplicateKey(err) {
		return ErrConflict
	}
	return err
}

// ClaimFoundrySlackIntake leases one due intake row for lease, under a fresh
// LeaseOwner: queued and due, or running under a lease that ran out; and,
// in a conversation, its oldest open (queued or running) row while no other
// row of it holds a live lease, so a conversation's messages run one at a
// time, in the order they came. (Rows can commit out of the order of their
// created_at: an older one that commits while a newer one runs waits for it.)
// Nil when none is due.
func (s *mysqlDB) ClaimFoundrySlackIntake(ctx context.Context, lease time.Duration) (*model.SlackIntake, error) {
	if lease <= 0 {
		return nil, fmt.Errorf("a Slack intake claim has a lease")
	}
	return claimFoundrySlack(ctx, s, `SELECT i.id FROM foundry_slack_intake i
WHERE ((i.status='queued' AND i.next_attempt_at <= NOW(6)) OR (i.status='running' AND i.lease_until < NOW(6)))
  AND (i.conversation='' OR NOT EXISTS (SELECT 1 FROM foundry_slack_intake o
    WHERE o.conversation=i.conversation AND o.status IN ('queued', 'running') AND o.id<>i.id
      AND ((o.status='running' AND o.lease_until >= NOW(6))
        OR o.created_at < i.created_at OR (o.created_at = i.created_at AND o.id < i.id))))
ORDER BY i.next_attempt_at, i.id LIMIT 1 FOR UPDATE SKIP LOCKED`,
		`UPDATE foundry_slack_intake SET status='running', attempts=attempts+1, lease_owner=?, lease_until=NOW(6) + INTERVAL ? MICROSECOND WHERE id=?`,
		lease, func(tx *mysqlDB, id string) (*model.SlackIntake, error) {
			return scanFoundrySlackIntake(tx.db.QueryRowContext(ctx, "SELECT "+foundrySlackIntakeColumns+` FROM foundry_slack_intake WHERE id=?`, id))
		})
}

// claimFoundrySlack leases the row pick selects (FOR UPDATE SKIP LOCKED) to
// a fresh random owner with lease, which set writes (owner, lease in
// microseconds, id), and reads it back with read, in one transaction. Nil
// when pick finds none.
func claimFoundrySlack[T any](ctx context.Context, s *mysqlDB, pick, set string, lease time.Duration,
	read func(tx *mysqlDB, id string) (*T, error)) (*T, error) {
	var out *T
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		out = nil
		var id string
		err := tx.db.QueryRowContext(ctx, pick).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		owner := make([]byte, 16)
		if _, err := rand.Read(owner); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, set, hex.EncodeToString(owner), lease.Microseconds(), id); err != nil {
			return err
		}
		out, err = read(tx, id)
		return err
	})
	return out, err
}

// SetFoundrySlackIntakeInput keeps the turn input the claim's first attempt
// rendered in the row's payload, for every retry to send again. ErrNotFound
// when the lease was lost, or the row has its input already.
func (s *mysqlDB) SetFoundrySlackIntakeInput(ctx context.Context, id, owner, input string) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_intake SET payload=JSON_SET(payload, '$.input', ?)
WHERE id=? AND status='running' AND lease_owner=? AND JSON_CONTAINS_PATH(payload, 'one', '$.input')=0`, input, id, owner)
}

// EndFoundrySlackIntake ends the claim owner holds of the row with outcome;
// ErrNotFound when the lease was lost, and nothing changed:
//   - model.SlackIntakeEnded ends it done, model.SlackIntakeGaveUp failed with
//     why; either drops its payload;
//   - model.SlackIntakeRetry queues it again after a while, saying why, and
//     counts a failure; model.SlackIntakeDeferred does without counting one;
//   - model.SlackIntakeWait queues it behind a busy thread's live turn for at
//     most a while, until WakeFoundrySlackIntake; a turn that already ended
//     wakes it at once.
func (s *mysqlDB) EndFoundrySlackIntake(ctx context.Context, id, owner string, outcome model.SlackIntakeOutcome) error {
	const owned = ` WHERE id=? AND status='running' AND lease_owner=?`
	const released = `lease_owner=NULL, lease_until=NULL`
	switch o := outcome.(type) {
	case model.SlackIntakeEnded:
		return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_intake
SET status='done', payload=NULL, error=NULL, waits_on_turn=NULL, finished_at=NOW(6), `+released+owned, id, owner)
	case model.SlackIntakeGaveUp:
		if o.Error == "" {
			return fmt.Errorf("a failed Slack intake row says why")
		}
		return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_intake
SET status='failed', payload=NULL, error=?, waits_on_turn=NULL, finished_at=NOW(6), `+released+owned, o.Error, id, owner)
	case model.SlackIntakeRetry:
		if o.After < 0 || o.Error == "" {
			return fmt.Errorf("a retried Slack intake row waits a while and says why")
		}
		return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_intake
SET status='queued', failures=failures+1, next_attempt_at=NOW(6) + INTERVAL ? MICROSECOND, error=?, waits_on_turn=NULL, `+released+owned,
			o.After.Microseconds(), o.Error, id, owner)
	case model.SlackIntakeDeferred:
		if o.After < 0 || o.Error == "" {
			return fmt.Errorf("a deferred Slack intake row waits a while and says why")
		}
		return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_intake
SET status='queued', next_attempt_at=NOW(6) + INTERVAL ? MICROSECOND, error=?, waits_on_turn=NULL, `+released+owned,
			o.After.Microseconds(), o.Error, id, owner)
	case model.SlackIntakeWait:
		if o.TurnID == "" || o.For <= 0 {
			return fmt.Errorf("a waiting Slack intake row names its turn and waits a while")
		}
		// Assignments run left to right: next_attempt_at reads the wait set.
		return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_intake
SET status='queued',
  waits_on_turn=IF(EXISTS (SELECT 1 FROM foundry_agent_turns WHERE id=? AND status IN ('queued', 'running')), ?, NULL),
  next_attempt_at=IF(waits_on_turn IS NULL, NOW(6), NOW(6) + INTERVAL ? MICROSECOND), error=NULL, `+released+owned,
			o.TurnID, o.TurnID, o.For.Microseconds(), id, owner)
	}
	return fmt.Errorf("unknown Slack intake outcome %T", outcome)
}

// WakeFoundrySlackIntake wakes the rows waiting on turnID, which ended: they
// are due at once, their wait cleared. It returns how many.
func (s *mysqlDB) WakeFoundrySlackIntake(ctx context.Context, turnID string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE foundry_slack_intake SET next_attempt_at=NOW(6), waits_on_turn=NULL
WHERE waits_on_turn=? AND status='queued'`, turnID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- Replies ---

// GetFoundrySlackReply returns the turn's reply.
func (s *mysqlDB) GetFoundrySlackReply(ctx context.Context, turnID string) (*model.SlackReply, error) {
	return scanFoundrySlackReply(s.db.QueryRowContext(ctx, "SELECT "+foundrySlackReplyColumns+` FROM foundry_slack_replies WHERE turn_id=?`, turnID))
}

// ListFoundrySlackFollows returns the replies still followed in a Slack
// thread, oldest first: what a stop in it stops.
func (s *mysqlDB) ListFoundrySlackFollows(ctx context.Context, installID, channelID, threadTS string) ([]*model.SlackReply, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundrySlackReplyColumns+` FROM foundry_slack_replies
WHERE install_id=? AND channel_id=? AND thread_ts=? AND status='following' ORDER BY created_at, turn_id`, installID, channelID, threadTS)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundrySlackReply)
}

// CountFoundrySlackFollows counts the install's replies still followed,
// which space its message updates.
func (s *mysqlDB) CountFoundrySlackFollows(ctx context.Context, installID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_slack_replies WHERE install_id=? AND status='following'`, installID).Scan(&n)
	return n, err
}

// HoldFoundrySlackReply records the turn's reply, if it has none, held for
// model.SlackReplyHeld: no follower takes it until the intake worker posts
// its first message (StartFoundrySlackReply), or, should that worker die,
// the hold runs out. It returns the reply as stored, whose MessageTS says
// whether the first message was posted.
func (s *mysqlDB) HoldFoundrySlackReply(ctx context.Context, r *model.SlackReply) (*model.SlackReply, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_slack_replies (turn_id, install_id, channel_id, thread_ts, slack_user_id, next_poll_at)
VALUES (?, ?, ?, ?, ?, NOW(6) + INTERVAL ? MICROSECOND) ON DUPLICATE KEY UPDATE turn_id=turn_id`,
		r.TurnID, r.InstallID, r.ChannelID, r.ThreadTS, r.SlackUserID, model.SlackReplyHeld.Microseconds()); err != nil {
		return nil, err
	}
	return s.GetFoundrySlackReply(ctx, r.TurnID)
}

// MoveFoundrySlackHold moves the turn's held reply, its first message not
// posted, to channelID's thread threadTS, while the intake claim (intakeID,
// owned by intakeOwner) that holds it holds its lease: where a shortcut's
// answer goes once Slack refused the bot's post where it was held.
// ErrNotFound when the claim lost its lease, or the reply isn't held
// unposted.
func (s *mysqlDB) MoveFoundrySlackHold(ctx context.Context, turnID, channelID, threadTS, intakeID, intakeOwner string) error {
	if !model.ValidSlackID(channelID) || !model.ValidSlackTS(threadTS) {
		return fmt.Errorf("a Slack reply is held in a channel's thread")
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_replies SET channel_id=?, thread_ts=?
WHERE turn_id=? AND status='following' AND message_ts IS NULL AND lease_owner IS NULL
  AND EXISTS (SELECT 1 FROM foundry_slack_intake WHERE id=? AND status='running' AND lease_owner=?)`, channelID, threadTS, turnID, intakeID, intakeOwner)
}

// ReleaseFoundrySlackHold makes the turn's held reply due for a follower
// now, while its first message isn't posted and no follower holds it: an
// intake claim that held it gave up before posting, and the follower posts
// it, not the hold's end. Nothing happens to any other reply.
func (s *mysqlDB) ReleaseFoundrySlackHold(ctx context.Context, turnID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_slack_replies SET next_poll_at=NOW(6)
WHERE turn_id=? AND status='following' AND message_ts IS NULL AND lease_owner IS NULL AND next_poll_at > NOW(6)`, turnID)
	return err
}

// StartFoundrySlackReply records the reply's first message, messageTS, and
// makes it due for a follower now, while the intake claim (intakeID, owned
// by intakeOwner) that posted it holds its lease: ErrNotFound when it lost
// it, or the reply has its message already.
func (s *mysqlDB) StartFoundrySlackReply(ctx context.Context, turnID, messageTS, intakeID, intakeOwner string) error {
	if !model.ValidSlackTS(messageTS) {
		return fmt.Errorf("%q is not a Slack message ts", messageTS)
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_replies SET message_ts=?, next_poll_at=NOW(6)
WHERE turn_id=? AND status='following' AND message_ts IS NULL
  AND EXISTS (SELECT 1 FROM foundry_slack_intake WHERE id=? AND status='running' AND lease_owner=?)`, messageTS, turnID, intakeID, intakeOwner)
}

// ClaimFoundrySlackReply leases one due reply for lease, under a fresh
// LeaseOwner: following, due to be polled, and unleased or leased by a
// follower whose lease ran out. Nil when none is due.
func (s *mysqlDB) ClaimFoundrySlackReply(ctx context.Context, lease time.Duration) (*model.SlackReply, error) {
	if lease <= 0 {
		return nil, fmt.Errorf("a Slack reply claim has a lease")
	}
	return claimFoundrySlack(ctx, s, `SELECT turn_id FROM foundry_slack_replies
WHERE status='following' AND next_poll_at <= NOW(6) AND (lease_until IS NULL OR lease_until < NOW(6))
ORDER BY next_poll_at, turn_id LIMIT 1 FOR UPDATE SKIP LOCKED`,
		`UPDATE foundry_slack_replies SET lease_owner=?, lease_until=NOW(6) + INTERVAL ? MICROSECOND WHERE turn_id=?`,
		lease, func(tx *mysqlDB, id string) (*model.SlackReply, error) { return tx.GetFoundrySlackReply(ctx, id) })
}

// UpdateFoundrySlackReply writes a follower's progress and renews its lease,
// while owner holds it: ErrNotFound when it lost it, and nothing changed.
func (s *mysqlDB) UpdateFoundrySlackReply(ctx context.Context, turnID, owner string, u model.SlackReplyUpdate) error {
	if err := u.Validate(); err != nil {
		return err
	}
	sets := []string{"lease_until=NOW(6) + INTERVAL ? MICROSECOND"}
	args := []any{u.Lease.Microseconds()}
	if u.AfterSeq != nil {
		sets, args = append(sets, "after_seq=?"), append(args, *u.AfterSeq)
	}
	if u.MessageTS != nil {
		sets, args = append(sets, "message_ts=?"), append(args, *u.MessageTS)
	}
	if len(u.Posted) > 0 {
		posted, err := json.Marshal(u.Posted)
		if err != nil {
			return err
		}
		sets, args = append(sets, "posted=JSON_MERGE_PATCH(COALESCE(posted, JSON_OBJECT()), CAST(? AS JSON))"), append(args, string(posted))
	}
	if u.UpdateAfter != nil {
		sets, args = append(sets, "next_update_at=NOW(6) + INTERVAL ? MICROSECOND"), append(args, u.UpdateAfter.Microseconds())
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_replies SET `+joinComma(sets)+`
WHERE turn_id=? AND status='following' AND lease_owner=?`, append(args, turnID, owner)...)
}

// ReleaseFoundrySlackReply gives the follow up, due again after a while (a
// Slack rate limit's Retry-After, or a worker stopping), while owner holds
// its lease: ErrNotFound when it lost it.
func (s *mysqlDB) ReleaseFoundrySlackReply(ctx context.Context, turnID, owner string, after time.Duration) error {
	if after < 0 {
		return fmt.Errorf("a Slack reply is released for a while")
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_replies
SET next_poll_at=NOW(6) + INTERVAL ? MICROSECOND, lease_owner=NULL, lease_until=NULL
WHERE turn_id=? AND status='following' AND lease_owner=?`, after.Microseconds(), turnID, owner)
}

// FinishFoundrySlackReply ends the follow, done, while owner holds its
// lease: ErrNotFound when it lost it.
func (s *mysqlDB) FinishFoundrySlackReply(ctx context.Context, turnID, owner string) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_replies
SET status='done', finished_at=NOW(6), lease_owner=NULL, lease_until=NULL
WHERE turn_id=? AND status='following' AND lease_owner=?`, turnID, owner)
}

// --- Retention ---

// PruneFoundrySlack deletes, up to limit rows of each, what Slack's
// retention lets go: intake rows older than intake
// (foundry.slack.retention.intake), replies done for replies
// (foundry.slack.retention.replies), link tokens, install states and relay
// codes expired for model.SlackSecretsKept, relay deliveries acked or
// expired for model.RelayFinishedKept, and the channels and users a
// relayed install was sent nothing from for model.RelayChannelSeen. It
// returns how many rows it deleted.
func (s *mysqlDB) PruneFoundrySlack(ctx context.Context, intake, replies time.Duration, limit int) (int64, error) {
	if intake <= 0 || replies <= 0 || limit < 1 {
		return 0, fmt.Errorf("a Slack prune keeps intake and replies a while, and has a limit")
	}
	var deleted int64
	for _, p := range []struct {
		q    string
		kept time.Duration
	}{
		{`DELETE FROM foundry_slack_intake WHERE created_at < NOW(6) - INTERVAL ? MICROSECOND ORDER BY created_at LIMIT ?`, intake},
		{`DELETE FROM foundry_slack_replies WHERE status='done' AND finished_at < NOW(6) - INTERVAL ? MICROSECOND ORDER BY finished_at LIMIT ?`,
			replies},
		{`DELETE FROM foundry_slack_link_tokens WHERE expires_at < NOW(6) - INTERVAL ? MICROSECOND ORDER BY expires_at LIMIT ?`, model.SlackSecretsKept},
		{`DELETE FROM foundry_slack_install_states WHERE expires_at < NOW(6) - INTERVAL ? MICROSECOND ORDER BY expires_at LIMIT ?`,
			model.SlackSecretsKept},
		{`DELETE FROM foundry_relay_codes WHERE expires_at < NOW(6) - INTERVAL ? MICROSECOND ORDER BY expires_at LIMIT ?`, model.SlackSecretsKept},
		{`DELETE FROM foundry_relay_deliveries WHERE finished_at < NOW(6) - INTERVAL ? MICROSECOND ORDER BY finished_at LIMIT ?`,
			model.RelayFinishedKept},
		{`DELETE FROM foundry_relay_channels WHERE last_at < NOW(6) - INTERVAL ? MICROSECOND ORDER BY last_at LIMIT ?`, model.RelayChannelSeen},
		{`DELETE FROM foundry_relay_users WHERE last_at < NOW(6) - INTERVAL ? MICROSECOND ORDER BY last_at LIMIT ?`, model.RelayChannelSeen},
	} {
		res, err := s.db.ExecContext(ctx, p.q, p.kept.Microseconds(), limit)
		if err != nil {
			return deleted, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return deleted, err
		}
		deleted += n
	}
	return deleted, nil
}

// --- Scans ---

func scanFoundrySlackInstall(scanner rowScanner) (*model.SlackInstall, error) {
	var i model.SlackInstall
	var scopes string
	var revoked, uninstalled, limited sql.NullTime
	var bot, relayLink, localWorkspace sql.NullString
	var botScope string
	if err := scanner.Scan(&i.ID, &i.WorkspaceID, &i.TeamID, &i.EnterpriseID, &i.TeamName, &i.AppID, &i.BotUserID, &scopes, &i.InstalledByUserID,
		&i.InstalledBySlackUserID, &i.CreatedAt, &i.UpdatedAt, &revoked, &uninstalled, &i.BotID, &i.InstallerAdmin, &limited, &bot,
		&botScope, &relayLink, &localWorkspace, &i.FeedOn, &i.FollowOn); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	// The mode is derived: a bot credential is bot mode (L2), none per person.
	i.Scopes, i.Mode = strings.Split(scopes, ","), model.SlackPerPerson{}
	if bot.Valid {
		scope, err := model.ParseSlackBotScope(botScope)
		if err != nil {
			return nil, fmt.Errorf("read Slack install %s: %w", i.ID, err)
		}
		i.Mode = model.SlackSharedBot{CredentialID: bot.String, Scope: scope}
	}
	// So is whom it serves: a link and a local workspace, both or neither.
	switch {
	case relayLink.Valid && localWorkspace.Valid:
		i.Destination = model.SlackServesRelay{LinkID: relayLink.String, LocalWorkspaceID: localWorkspace.String}
	case relayLink.Valid || localWorkspace.Valid:
		return nil, fmt.Errorf("read Slack install %s: a relayed install names its link and local workspace", i.ID)
	default:
		i.Destination = model.SlackServesWorkspace{}
	}
	if revoked.Valid {
		i.RevokedAt = &revoked.Time
	}
	if uninstalled.Valid {
		i.UninstalledAt = &uninstalled.Time
	}
	i.EventsLimitedAt = timePtr(limited)
	return &i, nil
}

func scanFoundrySlackLink(scanner rowScanner) (*model.SlackLink, error) {
	var l model.SlackLink
	var access string
	if err := scanner.Scan(&l.InstallID, &l.SlackUserID, &l.UserID, &access, &l.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var err error
	if l.Access, err = model.ParseSlackLinkAccess(access); err != nil {
		return nil, fmt.Errorf("read Slack link %s/%s: %w", l.InstallID, l.SlackUserID, err)
	}
	return &l, nil
}

func scanFoundrySlackThread(scanner rowScanner) (*model.SlackThread, error) {
	var t model.SlackThread
	var botAt, othersAt sql.NullTime
	if err := scanner.Scan(&t.ID, &t.InstallID, &t.ChannelID, &t.ThreadTS, &t.SlackUserID, &t.AgentThreadID, &t.CreatedAt, &t.LastAt,
		&botAt, &othersAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	t.BotAt, t.OthersAt = timePtr(botAt), timePtr(othersAt)
	return &t, nil
}

func scanFoundrySlackIntake(scanner rowScanner) (*model.SlackIntake, error) {
	var in model.SlackIntake
	var kind, status string
	var payload, input, leaseOwner, waits, errText sql.NullString
	var leaseUntil, finished sql.NullTime
	if err := scanner.Scan(&in.ID, &in.InstallID, &in.DedupeKey, &kind, &in.Conversation, &in.SlackUserID, &payload, &input, &status, &in.Attempts,
		&in.Failures, &in.NextAttemptAt, &leaseOwner, &leaseUntil, &waits, &errText, &in.CreatedAt, &finished); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var err error
	if in.Kind, err = model.ParseSlackIntakeKind(kind); err != nil {
		return nil, err
	}
	if in.Status, err = model.ParseSlackIntakeStatus(status); err != nil {
		return nil, err
	}
	if payload.Valid {
		in.Payload = json.RawMessage(payload.String)
	}
	for _, f := range []struct {
		src sql.NullString
		dst **string
	}{{input, &in.Input}, {leaseOwner, &in.LeaseOwner}, {waits, &in.WaitsOnTurn}, {errText, &in.Error}} {
		if f.src.Valid {
			*f.dst = &f.src.String
		}
	}
	if leaseUntil.Valid {
		in.LeaseUntil = &leaseUntil.Time
	}
	if finished.Valid {
		in.FinishedAt = &finished.Time
	}
	return &in, nil
}

func scanFoundrySlackReply(scanner rowScanner) (*model.SlackReply, error) {
	var r model.SlackReply
	var status string
	var messageTS, posted, leaseOwner sql.NullString
	var leaseUntil, finished sql.NullTime
	if err := scanner.Scan(&r.TurnID, &r.InstallID, &r.ChannelID, &r.ThreadTS, &r.SlackUserID, &messageTS, &r.AfterSeq, &posted, &status, &leaseOwner,
		&leaseUntil, &r.NextPollAt, &r.NextUpdateAt, &r.CreatedAt, &finished); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var err error
	if r.Status, err = model.ParseSlackReplyStatus(status); err != nil {
		return nil, err
	}
	if posted.Valid {
		if err := json.Unmarshal([]byte(posted.String), &r.Posted); err != nil {
			return nil, fmt.Errorf("read Slack reply %s's posts: %w", r.TurnID, err)
		}
	}
	if messageTS.Valid {
		r.MessageTS = &messageTS.String
	}
	if leaseOwner.Valid {
		r.LeaseOwner = &leaseOwner.String
	}
	if leaseUntil.Valid {
		r.LeaseUntil = &leaseUntil.Time
	}
	if finished.Valid {
		r.FinishedAt = &finished.Time
	}
	return &r, nil
}
