package store

import (
	"cmp"
	"context"
	"database/sql"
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
	return s.withTx(ctx, func(tx *mysqlDB) error {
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
	return s.withTx(ctx, func(tx *mysqlDB) error {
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
	err := s.withTx(ctx, func(tx *mysqlDB) error {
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
	err := s.withTx(ctx, func(tx *mysqlDB) error {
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
