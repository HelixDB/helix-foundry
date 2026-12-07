package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryAgentHeldTurns lets a message wait in its thread as a held turn.
const foundryAgentHeldTurns = 20261230000000

// On a host that names checks as Vitess does (the first 38 characters and a
// hash) and on one that keeps their names, the migration leaves exactly the
// wide status and finished checks: a held message without finished_at is
// stored, a held turn that isn't a message, a held turn that finished and an
// unknown status are refused; a turn from before was sent when it was
// created. Down cancels the held turns and narrows the checks again.
func TestFoundryAgentHeldTurnsMigration(t *testing.T) {
	for _, vitess := range []bool{true, false} {
		t.Run(map[bool]string{true: "vitess names", false: "mysql names"}[vitess], func(t *testing.T) {
			db := isolatedTestDB(t)
			if err := setup(db); err != nil {
				t.Fatal(err)
			}
			if err := goose.UpTo(db, ".", foundryAgentHeldTurns-1); err != nil {
				t.Fatal(err)
			}
			exec := func(query string, args ...any) error {
				_, err := db.Exec(query, args...)
				return err
			}
			if vitess {
				if err := exec(`ALTER TABLE foundry_agent_turns
  DROP CHECK foundry_agent_turns_status_chk,
  DROP CHECK foundry_agent_turns_finished_chk,
  ADD CONSTRAINT foundry_agent_turns_status_chk_4k2j9x1m0q8w7e6r5t4y3u2i1 CHECK (status IN ('queued', 'running', 'done', 'failed', 'cancelled')),
  ADD CONSTRAINT foundry_agent_turns_finished_chk_8z7x6c5v4b3n2m1a0s9d8f7g6 CHECK ((status IN ('queued', 'running')) = (finished_at IS NULL))`); err != nil {
					t.Fatal(err)
				}
			}
			insert := func(id, kind, status, finished string) error {
				return exec(`INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros, finished_at)
VALUES (?, 'ws1', 'th1', 'user-ada', 'api', ?, 'hi', ?, 1, `+finished+`)`, id, kind, status)
			}
			if err := insert("early", "message", "held", "NULL"); err == nil {
				t.Fatal("a held turn was stored before the migration")
			}
			if err := exec(`INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros, finished_at, created_at)
VALUES ('before', 'ws1', 'th1', 'user-ada', 'api', 'message', 'hi', 'done', 1, NOW(6), NOW(6) - INTERVAL 2 HOUR)`); err != nil {
				t.Fatal(err)
			}
			if err := goose.UpTo(db, ".", foundryAgentHeldTurns); err != nil {
				t.Fatal(err)
			}
			checks := func() map[string]bool {
				rows, err := db.Query(`SELECT constraint_name FROM information_schema.table_constraints
WHERE constraint_schema = DATABASE() AND table_name = 'foundry_agent_turns' AND constraint_type = 'CHECK'
  AND (constraint_name LIKE 'foundry_agent_turns_status_ch%' OR constraint_name LIKE 'foundry_agent_turns_finished_ch%')`)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				out := map[string]bool{}
				for rows.Next() {
					var n string
					if err := rows.Scan(&n); err != nil {
						t.Fatal(err)
					}
					out[n] = true
				}
				return out
			}
			if got := checks(); len(got) != 2 || !got["foundry_agent_turns_status_chk"] || !got["foundry_agent_turns_finished_chk"] {
				t.Fatalf("checks %v, want only the wide status and finished checks", got)
			}
			var sentAsCreated bool
			if err := db.QueryRow(`SELECT sent_at = created_at FROM foundry_agent_turns WHERE id='before'`).Scan(&sentAsCreated); err != nil {
				t.Fatal(err)
			}
			if !sentAsCreated {
				t.Fatal("a turn from before the migration wasn't sent when it was created")
			}
			if err := insert("held", "message", "held", "NULL"); err != nil {
				t.Fatalf("a held message: %v", err)
			}
			for _, bad := range []struct{ id, kind, status, finished string }{
				{"held-result", "action_result", "held", "NULL"},
				{"held-finished", "message", "held", "NOW(6)"},
				{"paused", "message", "paused", "NULL"},
				{"done-open", "message", "done", "NULL"},
			} {
				if err := insert(bad.id, bad.kind, bad.status, bad.finished); err == nil {
					t.Fatalf("a check let %+v through", bad)
				}
			}
			if err := exec(`UPDATE foundry_agent_turns SET status='queued' WHERE id='held'`); err != nil {
				t.Fatalf("a held turn can't be queued: %v", err)
			}
			if err := exec(`UPDATE foundry_agent_turns SET status='held' WHERE id='held'`); err != nil {
				t.Fatal(err)
			}
			if err := goose.DownTo(db, ".", foundryAgentHeldTurns-1); err != nil {
				t.Fatalf("down: %v", err)
			}
			var status string
			var finished bool
			if err := db.QueryRow(`SELECT status, finished_at IS NOT NULL FROM foundry_agent_turns WHERE id='held'`).Scan(&status, &finished); err != nil {
				t.Fatal(err)
			}
			if status != "cancelled" || !finished {
				t.Fatalf("down left the held turn %s (finished %v), want cancelled", status, finished)
			}
			if got := checks(); len(got) != 2 {
				t.Fatalf("down left checks %v", got)
			}
			if err := insert("again", "message", "held", "NULL"); err == nil {
				t.Fatal("a held turn was stored after down")
			}
			if err := goose.UpTo(db, ".", foundryAgentHeldTurns); err != nil {
				t.Fatalf("up again: %v", err)
			}
		})
	}
}
