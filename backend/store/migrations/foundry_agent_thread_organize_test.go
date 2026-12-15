package migrations

import (
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryAgentThreadOrganize adds how a person keeps their Founder threads.
const foundryAgentThreadOrganize = 20261231060000

// The migration leaves a thread from before unpinned, in no group and
// unmarked, takes only the marks and settings Foundry knows, takes a group
// name of 80 characters of four bytes each, and goes down and up again
// cleanly.
func TestFoundryAgentThreadOrganizeMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryAgentThreadOrganize-1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO foundry_agent_threads (id, workspace_id, user_id, title) VALUES ('TH1', 'WS1', 'u1', 'Before')`); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryAgentThreadOrganize); err != nil {
		t.Fatal(err)
	}
	var unset bool
	if err := db.QueryRow(`SELECT pinned_at IS NULL AND group_id IS NULL AND settle_mark IS NULL AND settle_marked_at IS NULL
FROM foundry_agent_threads WHERE id = 'TH1'`).Scan(&unset); err != nil || !unset {
		t.Fatalf("a thread from before: unset %v (%v)", unset, err)
	}
	for stmt, ok := range map[string]bool{
		`UPDATE foundry_agent_threads SET settle_mark = 'settled', settle_marked_at = NOW(6) WHERE id = 'TH1'`:              true,
		`UPDATE foundry_agent_threads SET settle_mark = 'kept' WHERE id = 'TH1'`:                                            true,
		`UPDATE foundry_agent_threads SET settle_mark = 'done' WHERE id = 'TH1'`:                                            false,
		`INSERT INTO foundry_agent_thread_settings (workspace_id, user_id, auto_settle) VALUES ('WS1', 'u1', 'three_days')`: true,
		`INSERT INTO foundry_agent_thread_settings (workspace_id, user_id, auto_settle) VALUES ('WS1', 'u2', 'month')`:      false,
	} {
		if _, err := db.Exec(stmt); (err == nil) != ok {
			t.Fatalf("%s: %v, want ok %v", stmt, err, ok)
		}
	}
	wide := strings.Repeat("😀", 80)
	if _, err := db.Exec(`INSERT INTO foundry_agent_thread_groups (id, workspace_id, user_id, name) VALUES ('G1', 'WS1', 'u1', ?)`, wide); err != nil {
		t.Fatalf("80 characters of 4 bytes: %v", err)
	}
	if err := goose.DownTo(db, ".", foundryAgentThreadOrganize-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	var left int
	if err := db.QueryRow(`SELECT
  (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE()
     AND table_name IN ('foundry_agent_thread_groups', 'foundry_agent_thread_settings')) +
  (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'foundry_agent_threads'
     AND column_name IN ('pinned_at', 'group_id', 'settle_mark', 'settle_marked_at'))`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("down left %d tables or columns", left)
	}
	if err := goose.UpTo(db, ".", foundryAgentThreadOrganize); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
