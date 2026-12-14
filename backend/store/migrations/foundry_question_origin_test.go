package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryQuestionOrigin keeps where each Analyst question was asked.
const foundryQuestionOrigin = 20261231030000

// A question from before reads unknown, nothing else of it changes, the
// column takes each origin of the set and refuses any other (an insert naming
// none, as an older binary's, takes unknown), and the migration goes down and
// up again cleanly.
func TestFoundryQuestionOriginMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryQuestionOrigin-1); err != nil {
		t.Fatal(err)
	}
	insert := func(id string) error {
		_, err := db.Exec(`INSERT INTO foundry_questions (id, workspace_id, ontology_id, load_id, version_id, thread_id, question, status, max_usd_micros)
VALUES (?, 'ws1', 'ont1', 'load1', 'ver1', ?, 'Who?', 'queued', 1)`, id, id)
		return err
	}
	if err := insert("q-before"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryQuestionOrigin); err != nil {
		t.Fatal(err)
	}
	var origin, question string
	if err := db.QueryRow(`SELECT origin, question FROM foundry_questions WHERE id='q-before'`).Scan(&origin, &question); err != nil {
		t.Fatal(err)
	}
	if origin != "unknown" || question != "Who?" {
		t.Fatalf("the question from before: origin %q, question %q", origin, question)
	}
	if err := insert("q-older-binary"); err != nil {
		t.Fatalf("an insert naming no origin: %v", err)
	}
	for _, o := range []string{"unknown", "web", "mcp", "grantee", "founder", "automation"} {
		if _, err := db.Exec(`UPDATE foundry_questions SET origin=? WHERE id='q-before'`, o); err != nil {
			t.Fatalf("origin %q: %v", o, err)
		}
	}
	for _, o := range []string{"", "slack", "api"} {
		if _, err := db.Exec(`UPDATE foundry_questions SET origin=? WHERE id='q-before'`, o); err == nil {
			t.Fatalf("origin %q was stored", o)
		}
	}

	if err := goose.DownTo(db, ".", foundryQuestionOrigin-1); err != nil {
		t.Fatal(err)
	}
	var questions, columns int
	if err := db.QueryRow(`SELECT
  (SELECT COUNT(*) FROM foundry_questions),
  (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='foundry_questions' AND column_name='origin')`).
		Scan(&questions, &columns); err != nil {
		t.Fatal(err)
	}
	if questions != 2 || columns != 0 {
		t.Fatalf("after down: %d questions (want 2), %d origin columns", questions, columns)
	}
	if err := goose.UpTo(db, ".", foundryQuestionOrigin); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
