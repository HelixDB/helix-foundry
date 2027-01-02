package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryGmailDrafts keeps the emails Founder drafts.
const foundryGmailDrafts = 20270211100000

// A sign-in made before it doesn't send, a new draft has no draft of Google's
// and no question; and the migration goes down and up again cleanly.
func TestFoundryGmailDraftsMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryGmailDrafts-1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO foundry_gmail_accounts (id, workspace_id, user_id, google_sub, address) VALUES ('acc1', 'ws1', 'u1', 'sub', 'ada@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryGmailDrafts); err != nil {
		t.Fatal(err)
	}
	var sends bool
	if err := db.QueryRow(`SELECT sends FROM foundry_gmail_accounts WHERE id='acc1'`).Scan(&sends); err != nil || sends {
		t.Fatalf("a sign-in made to read sends: %v, %v", sends, err)
	}
	if _, err := db.Exec(`INSERT INTO foundry_gmail_drafts (id, workspace_id, thread_id, turn_id, user_id, gmail_account_id, status, revision, sealed, key_id, updated_at)
VALUES ('d1', 'ws1', 'th1', 'turn1', 'u1', 'acc1', 'open', 1, 'sealed', 'k1', NOW(6))`); err != nil {
		t.Fatal(err)
	}
	var bare bool
	if err := db.QueryRow(`SELECT gmail_draft_id IS NULL AND question_sealed IS NULL AND question_until IS NULL AND refusal IS NULL AND sending_at IS NULL
FROM foundry_gmail_drafts WHERE id='d1'`).Scan(&bare); err != nil || !bare {
		t.Fatalf("a new draft holds more than its email: %v, %v", bare, err)
	}
	if err := goose.DownTo(db, ".", foundryGmailDrafts-1); err != nil {
		t.Fatal(err)
	}
	var drafts, others, columns int
	if err := db.QueryRow(`SELECT SUM(table_name='foundry_gmail_drafts'), SUM(table_name<>'foundry_gmail_drafts')
FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name LIKE 'foundry_gmail%'`).Scan(&drafts, &others); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.columns
WHERE table_schema=DATABASE() AND table_name='foundry_gmail_accounts' AND column_name='sends'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if drafts != 0 || others != 3 || columns != 0 {
		t.Fatalf("after down: %d of its table, %d of the others, %d of its column (want 0, 3 and 0)", drafts, others, columns)
	}
	if err := goose.UpTo(db, ".", foundryGmailDrafts); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
