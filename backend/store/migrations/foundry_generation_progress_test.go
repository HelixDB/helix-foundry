package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

const (
	// foundryHeldTurnsMigration is the migration before generation progress.
	foundryHeldTurnsMigration = 20261230000000
	// foundryGenerationProgress adds progress and lets a turn's state come
	// with $.resume in place of questions.
	foundryGenerationProgress = 20261231000000
)

// 20261231000000 adds progress and lets a generation hold a state with
// $.resume and no questions, on a host that names checks as Vitess does or
// as MySQL does; its Down drops such states, narrows the check again and
// drops the column.
func TestFoundryGenerationProgressMigration(t *testing.T) {
	for _, vitess := range []bool{true, false} {
		t.Run(map[bool]string{true: "vitess names", false: "mysql names"}[vitess], func(t *testing.T) {
			db := isolatedTestDB(t)
			if err := setup(db); err != nil {
				t.Fatal(err)
			}
			if err := goose.UpTo(db, ".", foundryHeldTurnsMigration); err != nil {
				t.Fatal(err)
			}
			exec := func(query string, args ...any) error {
				_, err := db.Exec(query, args...)
				return err
			}
			if vitess {
				if err := exec(`ALTER TABLE foundry_ontology_generations
  DROP CHECK foundry_ontology_generations_asked_chk,
  ADD CONSTRAINT foundry_ontology_generations_asked_ch_1uj2fris1di3lsi2unz9apmom CHECK (
    (draft_rev IS NULL) = (questions IS NULL) AND (questions IS NULL) = (asked_at IS NULL)
    AND (turn_state IS NULL OR questions IS NOT NULL)
    AND (answers IS NULL OR questions IS NOT NULL)
    AND (status <> 'needs_input' OR (turn_state IS NOT NULL AND answers IS NULL))
    AND (status NOT IN ('queued', 'running') OR answers IS NULL OR turn_state IS NOT NULL)
    AND (rounds > 0) = (questions IS NOT NULL)
  )`); err != nil {
					t.Fatal(err)
				}
			}
			if err := exec(`INSERT INTO foundry_ontology_generations (id, workspace_id, ontology_id, status, input)
VALUES ('g1', 'w1', 'o1', 'running', '{}')`); err != nil {
				t.Fatal(err)
			}
			if err := goose.UpTo(db, ".", foundryGenerationProgress); err != nil {
				t.Fatal(err)
			}
			if err := exec(`UPDATE foundry_ontology_generations SET turn_state='s', progress='{"phase":"reading"}' WHERE id='g1'`); err == nil {
				t.Fatalf("vitess=%v: a state was stored without questions or where to resume it", vitess)
			}
			if err := exec(`UPDATE foundry_ontology_generations SET status='queued', turn_state='s',
  progress='{"phase":"reading","resume":{"draft_rev":3,"steps":1,"usd":0.5,"read":[]}}' WHERE id='g1'`); err != nil {
				t.Fatalf("vitess=%v: a turn to continue can't be held: %v", vitess, err)
			}
			if err := exec(`UPDATE foundry_ontology_generations SET status='needs_input', answers='[]' WHERE id='g1'`); err == nil {
				t.Fatalf("vitess=%v: answers without questions were stored", vitess)
			}
			if err := goose.DownTo(db, ".", foundryHeldTurnsMigration); err != nil {
				t.Fatal(err)
			}
			var held int
			if err := db.QueryRow(`SELECT COUNT(*) FROM foundry_ontology_generations WHERE turn_state IS NOT NULL`).Scan(&held); err != nil || held != 0 {
				t.Fatalf("vitess=%v: down left %d states (%v)", vitess, held, err)
			}
			if err := exec(`UPDATE foundry_ontology_generations SET turn_state='s' WHERE id='g1'`); err == nil {
				t.Fatalf("vitess=%v: down left the wide check", vitess)
			}
		})
	}
}
