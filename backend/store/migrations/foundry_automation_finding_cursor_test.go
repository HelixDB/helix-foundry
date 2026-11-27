package migrations

import (
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryAutomationFindingCursor widens an automation's cursor id to hold a
// finding's fingerprint.
const foundryAutomationFindingCursor = 20261228000003

// The cursor of a finding_opened automation holds a 64 character fingerprint
// after the up and was a 26 character id before; the down shortens the column
// and resets the cursors that no longer fit, leaving the others.
func TestFoundryAutomationFindingCursorMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	hostWorkspaces(t, db)
	if err := goose.UpTo(db, ".", foundryAutomationFindingCursor-1); err != nil {
		t.Fatal(err)
	}
	fingerprint := strings.Repeat("ab", 32)
	insert := func(id, kind, cursorID string) error {
		_, err := db.Exec(`INSERT INTO foundry_automations (id, workspace_id, owner_user_id, name, description, spec, revision, spec_revision,
  approved_spec_revision, approved_at, trigger_kind, trigger_target, status, cursor_at, cursor_id, client_token)
VALUES (?, 'WS1', 'U1', 'Findings', '', '{}', 1, 1, 1, NOW(6), ?, 'ONT1', 'active', NOW(6), ?, ?)`, id, kind, cursorID, id)
		return err
	}
	if err := insert("A0", "finding_opened", fingerprint); err == nil {
		t.Fatal("a fingerprint fit a cursor id before the migration")
	}
	if err := insert("A1", "load_ready", "01JZZZZZZZZZZZZZZZZZZZZZZZ"); err != nil {
		t.Fatalf("an earlier cursor: %v", err)
	}

	if err := goose.UpTo(db, ".", foundryAutomationFindingCursor); err != nil {
		t.Fatalf("up: %v", err)
	}
	if err := insert("A2", "finding_opened", fingerprint); err != nil {
		t.Fatalf("a fingerprint as a cursor id: %v", err)
	}
	if err := insert("A3", "finding_opened", fingerprint+"x"); err == nil {
		t.Fatal("a cursor id of 65 characters was stored")
	}
	var kept string
	if err := db.QueryRow(`SELECT cursor_id FROM foundry_automations WHERE id = 'A1'`).Scan(&kept); err != nil || kept != "01JZZZZZZZZZZZZZZZZZZZZZZZ" {
		t.Fatalf("the earlier cursor id is %q (%v), want it kept", kept, err)
	}

	if err := goose.Down(db, "."); err != nil {
		t.Fatalf("down: %v", err)
	}
	var reset, held string
	if err := db.QueryRow(`SELECT cursor_id FROM foundry_automations WHERE id = 'A2'`).Scan(&reset); err != nil || reset != "" {
		t.Fatalf("a fingerprint cursor is %q (%v) after the down, want it reset", reset, err)
	}
	if err := db.QueryRow(`SELECT cursor_id FROM foundry_automations WHERE id = 'A1'`).Scan(&held); err != nil || held != "01JZZZZZZZZZZZZZZZZZZZZZZZ" {
		t.Fatalf("the earlier cursor id is %q (%v) after the down, want it kept", held, err)
	}
	if err := insert("A4", "finding_opened", fingerprint); err == nil {
		t.Fatal("a fingerprint fit a cursor id after the down")
	}

	if err := goose.UpTo(db, ".", foundryAutomationFindingCursor); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if err := insert("A5", "finding_opened", fingerprint); err != nil {
		t.Fatalf("a fingerprint after up again: %v", err)
	}
}
