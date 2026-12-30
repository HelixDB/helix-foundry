package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryLoadRetries lets a load have load jobs after its first.
const foundryLoadRetries = 20270210300000

// Every job keeps its row. Before the migration a load job's id is its
// load's; after it a second one of the same load is taken, and the other
// CHECKs of the table still hold. The Down takes the continuing jobs with
// it, leaves the first ones and refuses new ones, where Vitess renamed the
// CHECKs too, and it goes up again.
func TestFoundryLoadRetriesMigration(t *testing.T) {
	for _, vitess := range []bool{true, false} {
		t.Run(map[bool]string{true: "vitess names", false: "mysql names"}[vitess], func(t *testing.T) {
			db := isolatedTestDB(t)
			if err := setup(db); err != nil {
				t.Fatal(err)
			}
			if err := goose.UpTo(db, ".", foundryLoadRetries-1); err != nil {
				t.Fatal(err)
			}
			job := func(id, loadID, kind string) error {
				_, err := db.Exec(`INSERT INTO foundry_load_jobs (id, workspace_id, ontology_id, version_id, load_id, kind, status, phase)
VALUES (?, 'w', 'o', 'v', ?, ?, 'failed', 'documents')`, id, loadID, kind)
				return err
			}
			count := func() (n int) {
				t.Helper()
				if err := db.QueryRow(`SELECT COUNT(*) FROM foundry_load_jobs`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			for id, kind := range map[string]string{"l1": "load", "x1": "extract"} {
				if err := job(id, "l1", kind); err != nil {
					t.Fatalf("a %s job before the migration: %v", kind, err)
				}
			}
			if err := job("early", "l1", "load"); err == nil {
				t.Fatal("a second load job before the migration")
			}
			if vitess {
				vitessChecks(t, db, "foundry_load_jobs")
			}
			for range 2 {
				if err := goose.UpTo(db, ".", foundryLoadRetries); err != nil {
					t.Fatalf("up: %v", err)
				}
				if n := count(); n != 2 {
					t.Fatalf("after up: %d jobs, want 2", n)
				}
				if err := job("l2", "l1", "load"); err != nil {
					t.Fatalf("a load job that continues a load: %v", err)
				}
				if err := job("bad", "l1", "backfill"); err == nil {
					t.Fatal("the kind CHECK went with it")
				}
				if err := goose.DownTo(db, ".", foundryLoadRetries-1); err != nil {
					t.Fatalf("down: %v", err)
				}
				if n := count(); n != 2 {
					t.Fatalf("after down: %d jobs, want 2", n)
				}
				if err := job("l2", "l1", "load"); err == nil {
					t.Fatal("a second load job after the Down")
				}
			}
		})
	}
}
