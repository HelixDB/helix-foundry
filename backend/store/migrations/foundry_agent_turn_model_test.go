package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryAgentTurnModel stores the model and effort a person picked for a turn.
const foundryAgentTurnModel = 20261231000000

// A turn from before has no pick; after it, a turn stores a model and one of
// the three efforts, or neither, and any other effort is refused. Down drops
// the columns and the check, whatever the host renamed it to, and up runs
// again.
func TestFoundryAgentTurnModelMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryAgentTurnModel-1); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) error {
		_, err := db.Exec(query, args...)
		return err
	}
	if err := exec(`INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros, finished_at)
VALUES ('before', 'ws1', 'th1', 'user-ada', 'api', 'message', 'hi', 'done', 1, NOW(6))`); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryAgentTurnModel); err != nil {
		t.Fatal(err)
	}
	var picked bool
	if err := db.QueryRow(`SELECT model IS NOT NULL OR effort IS NOT NULL FROM foundry_agent_turns WHERE id='before'`).Scan(&picked); err != nil {
		t.Fatal(err)
	}
	if picked {
		t.Fatal("a turn from before the migration has a pick")
	}
	insert := func(id string, model, effort any) error {
		return exec(`INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros, finished_at, model, effort)
VALUES (?, 'ws1', 'th1', 'user-ada', 'api', 'message', 'hi', 'done', 1, NOW(6), ?, ?)`, id, model, effort)
	}
	for _, ok := range []struct {
		id            string
		model, effort any
	}{{"none", nil, nil}, {"model", "claude-opus-5-5", nil}, {"low", "gpt-6.1-sol", "low"}, {"medium", nil, "medium"}, {"high", "claude-opus-5-5", "high"}} {
		if err := insert(ok.id, ok.model, ok.effort); err != nil {
			t.Fatalf("%s: %v", ok.id, err)
		}
	}
	for _, bad := range []string{"xhigh", "", "LOW", "none"} {
		if err := insert("bad-"+bad, "claude-opus-5-5", bad); err == nil {
			t.Fatalf("effort %q was stored", bad)
		}
	}
	// A host that renames the check on an online alter (Vitess) keeps its prefix.
	if err := exec(`ALTER TABLE foundry_agent_turns DROP CHECK foundry_agent_turns_effort_chk,
  ADD CONSTRAINT foundry_agent_turns_effort_chk_7q6w5e4r3t2y1u0i9o8p7a6s5 CHECK (effort IN ('low', 'medium', 'high'))`); err != nil {
		t.Fatal(err)
	}
	if err := goose.DownTo(db, ".", foundryAgentTurnModel-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	var left int
	if err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.table_constraints WHERE constraint_schema = DATABASE()
  AND table_name = 'foundry_agent_turns' AND constraint_type = 'CHECK' AND constraint_name LIKE 'foundry_agent_turns_effort_ch%'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("down left %d effort checks", left)
	}
	if err := exec(`SELECT model FROM foundry_agent_turns LIMIT 1`); err == nil {
		t.Fatal("down kept the model column")
	}
	if err := goose.UpTo(db, ".", foundryAgentTurnModel); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
