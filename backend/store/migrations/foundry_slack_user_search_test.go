package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundrySlackUserSearch stores each person's Slack user token for Founder's
// live Slack search.
const foundrySlackUserSearch = 20261231000000

// Rows from before keep their meaning (an install's state, a turn from no
// Slack user, seen only by its person, a thread that never searched); a
// token is one per Slack user and one per Foundry user of an install; and
// the migration goes down, dropping connect states, and up again cleanly.
func TestFoundrySlackUserSearchMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundrySlackUserSearch-1); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) error {
		_, err := db.Exec(query, args...)
		return err
	}
	for _, stmt := range []string{
		`INSERT INTO foundry_agent_threads (id, workspace_id, user_id, title) VALUES ('th-before', 'ws1', 'user-ada', 'Hi')`,
		`INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros)
VALUES ('turn-before', 'ws1', 'th-before', 'user-ada', 'api', 'message', 'hi', 'queued', 1)`,
		`INSERT INTO foundry_slack_install_states (state_hash, workspace_id, user_id, expires_at)
VALUES ('state-before', 'ws1', 'user-ada', NOW(6) + INTERVAL 1 MINUTE)`,
	} {
		if err := exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := goose.UpTo(db, ".", foundrySlackUserSearch); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := db.QueryRow(`SELECT
  (SELECT purpose='install' FROM foundry_slack_install_states WHERE state_hash='state-before')
  AND (SELECT slack_user_id IS NULL AND NOT slack_private FROM foundry_agent_turns WHERE id='turn-before')
  AND (SELECT NOT slack_searched FROM foundry_agent_threads WHERE id='th-before')`).Scan(&ok); err != nil || !ok {
		t.Fatalf("rows from before keep their meaning: %v, %v", ok, err)
	}

	token := func(install, slackUser, user string) error {
		return exec(`INSERT INTO foundry_slack_user_tokens (install_id, slack_user_id, user_id, slack_name, token_sealed, key_id, scopes)
VALUES (?, ?, ?, 'Ada', 'sealed', 'k1', 'search:read.public')`, install, slackUser, user)
	}
	if err := token("i1", "UADA", "user-ada"); err != nil {
		t.Fatal(err)
	}
	if err := exec(`INSERT INTO foundry_slack_user_tokens (install_id, slack_user_id, user_id, token_sealed, key_id, scopes)
VALUES ('i3', 'UBEA', 'user-bea', 'sealed', 'k1', 'search:read.public')`); err == nil {
		t.Fatal("a token was stored without its Slack name")
	}
	for name, args := range map[string][3]string{
		"a second token of the Slack user":   {"i1", "UADA", "user-grace"},
		"a second token of the Foundry user": {"i1", "UGRACE", "user-ada"},
	} {
		if err := token(args[0], args[1], args[2]); err == nil {
			t.Fatalf("%s was stored", name)
		}
	}
	if err := token("i2", "UADA", "user-ada"); err != nil {
		t.Fatalf("another install's token: %v", err)
	}
	for _, stmt := range []string{
		`INSERT INTO foundry_slack_install_states (state_hash, workspace_id, user_id, expires_at, purpose)
VALUES ('state-connect', 'ws1', 'user-ada', NOW(6) + INTERVAL 1 MINUTE, 'connect')`,
		`UPDATE foundry_agent_turns SET slack_user_id='UADA', slack_private=TRUE WHERE id='turn-before'`,
		`UPDATE foundry_agent_threads SET slack_searched=TRUE WHERE id='th-before'`,
	} {
		if err := exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	if err := goose.DownTo(db, ".", foundrySlackUserSearch-1); err != nil {
		t.Fatal(err)
	}
	var states, tables, columns int
	if err := db.QueryRow(`SELECT
  (SELECT COUNT(*) FROM foundry_slack_install_states),
  (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='foundry_slack_user_tokens'),
  (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE()
     AND column_name IN ('purpose', 'slack_user_id', 'slack_private', 'slack_searched')
     AND table_name IN ('foundry_slack_install_states', 'foundry_agent_turns', 'foundry_agent_threads'))`).
		Scan(&states, &tables, &columns); err != nil {
		t.Fatal(err)
	}
	if states != 1 || tables != 0 || columns != 0 {
		t.Fatalf("after down: %d states (want the install's), %d token tables, %d new columns", states, tables, columns)
	}
	if err := goose.UpTo(db, ".", foundrySlackUserSearch); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
