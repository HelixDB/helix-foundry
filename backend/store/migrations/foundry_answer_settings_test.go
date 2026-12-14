package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryAnswerSettings adds a workspace's answer settings.
const foundryAnswerSettings = 20270201000100

// The answer settings migration adds an empty table, whose defaults are how
// answers always read, takes a row of every column's widest value (300
// characters of four bytes each), and goes down and up again cleanly.
func TestFoundryAnswerSettingsMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryAnswerSettings-1); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryAnswerSettings); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO foundry_answer_settings (workspace_id, updated_by_user_id) VALUES ('WS1', 'u1')`); err != nil {
		t.Fatal(err)
	}
	var language, length, instruction string
	var compact bool
	if err := db.QueryRow(`SELECT language, answer_length, instruction, compact_widgets FROM foundry_answer_settings WHERE workspace_id = 'WS1'`).
		Scan(&language, &length, &instruction, &compact); err != nil {
		t.Fatal(err)
	}
	if language != "" || length != "standard" || instruction != "" || compact {
		t.Fatalf("defaults %q %q %q %v, want how answers always read", language, length, instruction, compact)
	}
	wide := ""
	for range 300 {
		wide += "😀"
	}
	if _, err := db.Exec(`INSERT INTO foundry_answer_settings (workspace_id, language, answer_length, instruction, compact_widgets, updated_by_user_id)
VALUES ('WS2', 'zh-Hant-TW-u-co-pinyin', 'detailed', ?, TRUE, 'u1')`, wide); err != nil {
		t.Fatalf("300 characters of 4 bytes: %v", err)
	}
	var stored string
	if err := db.QueryRow(`SELECT instruction FROM foundry_answer_settings WHERE workspace_id = 'WS2'`).Scan(&stored); err != nil || stored != wide {
		t.Fatalf("kept %d bytes of %d (%v)", len(stored), len(wide), err)
	}
	if err := goose.DownTo(db, ".", foundryAnswerSettings-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	var tables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'foundry_answer_settings'`).
		Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatal("down left foundry_answer_settings")
	}
	if err := goose.UpTo(db, ".", foundryAnswerSettings); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
