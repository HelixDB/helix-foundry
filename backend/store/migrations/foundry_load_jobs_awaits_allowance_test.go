package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryLoadJobsAwaitsAllowance marks the jobs the AI allowance stopped.
const foundryLoadJobsAwaitsAllowance = 20270210900100

// A job from before waits for nothing, one written after may, and the
// migration goes down and up again cleanly.
func TestFoundryLoadJobsAwaitsAllowanceMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryLoadJobsAwaitsAllowance-1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO foundry_load_jobs (id, workspace_id, ontology_id, version_id, load_id, kind, status, phase)
VALUES ('1', 'w', 'o', 'v', '1', 'load', 'budget_exhausted', 'documents')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := goose.UpTo(db, ".", foundryLoadJobsAwaitsAllowance); err != nil {
			t.Fatal(err)
		}
		var waits bool
		if err := db.QueryRow(`SELECT awaits_allowance FROM foundry_load_jobs WHERE id='1'`).Scan(&waits); err != nil || waits {
			t.Fatalf("a job from before waits: %v, %v", waits, err)
		}
		if _, err := db.Exec(`UPDATE foundry_load_jobs SET awaits_allowance=TRUE WHERE id='1'`); err != nil {
			t.Fatal(err)
		}
		if err := goose.DownTo(db, ".", foundryLoadJobsAwaitsAllowance-1); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema=DATABASE() AND table_name='foundry_load_jobs' AND column_name='awaits_allowance')
+ (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema=DATABASE() AND table_name='foundry_load_jobs' AND index_name='foundry_load_jobs_allowance_idx')`).Scan(&left); err != nil || left != 0 {
			t.Fatalf("down left %d columns and index parts: %v", left, err)
		}
	}
}
