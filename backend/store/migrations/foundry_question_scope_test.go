package migrations

import (
	"database/sql"
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryQuestionScope keeps the scope each Analyst question was sent, after
// foundrySubgraphs.
const foundryQuestionScope = 20270115000000

// A question from before sent no scope (NULL) and keeps everything else; the
// column takes each scope as JSON, refuses what isn't JSON, and an insert
// naming none, as an older binary's, sends none. The Down drops the column
// and keeps the questions, and it goes up again.
func TestFoundryQuestionScopeMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryQuestionScope-1); err != nil {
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
	if err := goose.UpTo(db, ".", foundryQuestionScope); err != nil {
		t.Fatalf("up: %v", err)
	}
	scope := func(id string) sql.NullString {
		t.Helper()
		var question string
		var s sql.NullString
		if err := db.QueryRow(`SELECT question, scope FROM foundry_questions WHERE id=?`, id).Scan(&question, &s); err != nil {
			t.Fatal(err)
		}
		if question != "Who?" {
			t.Fatalf("%s asks %q", id, question)
		}
		return s
	}
	if s := scope("q-before"); s.Valid {
		t.Fatalf("a question from before was sent %q, want NULL", s.String)
	}
	if err := insert("q-older-binary"); err != nil {
		t.Fatalf("an insert naming no scope: %v", err)
	}
	if s := scope("q-older-binary"); s.Valid {
		t.Fatalf("an insert naming no scope stored %q", s.String)
	}
	for _, s := range []string{`{"auto":{}}`, `{"pick":["billing","core"]}`, `{"all":{}}`} {
		if _, err := db.Exec(`UPDATE foundry_questions SET scope=? WHERE id='q-before'`, s); err != nil {
			t.Fatalf("scope %s: %v", s, err)
		}
	}
	if s := scope("q-before"); s.String != `{"all": {}}` {
		t.Fatalf("the column holds %q", s.String)
	}
	if _, err := db.Exec(`UPDATE foundry_questions SET scope='{"all":' WHERE id='q-before'`); err == nil {
		t.Fatal("the column took what isn't JSON")
	}
	var after string
	if err := db.QueryRow(`SELECT column_name FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='foundry_questions'
AND ordinal_position = (SELECT ordinal_position + 1 FROM information_schema.columns WHERE table_schema=DATABASE()
  AND table_name='foundry_questions' AND column_name='as_of')`).Scan(&after); err != nil || after != "scope" {
		t.Fatalf("the column after as_of is %q (%v), want scope", after, err)
	}

	if err := goose.DownTo(db, ".", foundryQuestionScope-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	var questions, columns int
	if err := db.QueryRow(`SELECT
  (SELECT COUNT(*) FROM foundry_questions),
  (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='foundry_questions' AND column_name='scope')`).
		Scan(&questions, &columns); err != nil {
		t.Fatal(err)
	}
	if questions != 2 || columns != 0 {
		t.Fatalf("after down: %d questions (want 2), %d scope columns", questions, columns)
	}
	if err := goose.UpTo(db, ".", foundryQuestionScope); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
