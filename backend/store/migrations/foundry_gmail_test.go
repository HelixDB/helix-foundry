package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryGmail stores each person's own Gmail sign-in and which Founder
// threads read mail through one.
const foundryGmail = 20270210400000

// A thread from before read no mail; a person has one sign-in a workspace;
// and the migration goes down and up again cleanly.
func TestFoundryGmailMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryGmail-1); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) error {
		_, err := db.Exec(query, args...)
		return err
	}
	if err := exec(`INSERT INTO foundry_agent_threads (id, workspace_id, user_id, title) VALUES ('th-before', 'ws1', 'user-ada', 'Hi')`); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryGmail); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := db.QueryRow(`SELECT gmail_account_id IS NULL AND gmail_read_at IS NULL FROM foundry_agent_threads WHERE id='th-before'`).Scan(&ok); err != nil || !ok {
		t.Fatalf("a thread from before read mail: %v, %v", ok, err)
	}
	account := func(id, workspace, user string) error {
		return exec(`INSERT INTO foundry_gmail_accounts (id, workspace_id, user_id, google_sub, address, token_sealed, key_id)
VALUES (?, ?, ?, '1234', 'ada@example.com', 'sealed', 'k1')`, id, workspace, user)
	}
	if err := account("gm1", "ws1", "user-ada"); err != nil {
		t.Fatal(err)
	}
	if err := account("gm2", "ws1", "user-ada"); err == nil {
		t.Fatal("a second sign-in of one person in one workspace was stored")
	}
	if err := account("gm3", "ws2", "user-ada"); err != nil {
		t.Fatalf("the same Google account in another workspace: %v", err)
	}
	for _, stmt := range []string{
		`INSERT INTO foundry_gmail_states (state_hash, workspace_id, user_id, pkce_verifier, expires_at) VALUES ('s1', 'ws1', 'user-ada', 'v', NOW(6))`,
		`UPDATE foundry_agent_threads SET gmail_account_id='gm1', gmail_read_at=NOW(6) WHERE id='th-before'`,
	} {
		if err := exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	if err := goose.DownTo(db, ".", foundryGmail-1); err != nil {
		t.Fatal(err)
	}
	var tables, columns, threads int
	if err := db.QueryRow(`SELECT
  (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name LIKE 'foundry_gmail%'),
  (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='foundry_agent_threads' AND column_name LIKE 'gmail%'),
  (SELECT COUNT(*) FROM foundry_agent_threads)`).Scan(&tables, &columns, &threads); err != nil {
		t.Fatal(err)
	}
	if tables != 0 || columns != 0 || threads != 1 {
		t.Fatalf("after down: %d tables, %d columns, %d threads (want the one)", tables, columns, threads)
	}
	if err := goose.UpTo(db, ".", foundryGmail); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
