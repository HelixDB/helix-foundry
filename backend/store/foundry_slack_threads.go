package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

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
	return s.withTx(ctx, func(tx *mysqlDB) error {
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
