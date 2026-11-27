package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// dropFoundryReviewReads drops the review indexer's per-database read slots.
const dropFoundryReviewReads = 20261228000002

// The table goes with its slots, and down brings back an empty one of the
// same shape, which takes slots again.
func TestDropFoundryReviewReadsMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	hostWorkspaces(t, db)
	if err := goose.UpTo(db, ".", dropFoundryReviewReads-1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO foundry_review_reads (tenant_id, next_at) VALUES ('tenant-1', NOW(6))`); err != nil {
		t.Fatal(err)
	}
	exists := func() int {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'foundry_review_reads'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if err := goose.UpTo(db, ".", dropFoundryReviewReads); err != nil {
		t.Fatal(err)
	}
	if exists() != 0 {
		t.Fatal("foundry_review_reads outlived the up")
	}

	if err := goose.Down(db, "."); err != nil {
		t.Fatalf("down: %v", err)
	}
	var rows int
	if exists() != 1 {
		t.Fatal("foundry_review_reads is not back after the down")
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM foundry_review_reads`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the table came back with %d rows (%v), want it empty", rows, err)
	}
	if _, err := db.Exec(`INSERT INTO foundry_review_reads (tenant_id, next_at) VALUES ('tenant-1', NOW(6))`); err != nil {
		t.Fatalf("a slot into the recreated table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO foundry_review_reads (tenant_id, next_at) VALUES ('tenant-1', NOW(6))`); err == nil {
		t.Fatal("a database has two slots rows: tenant_id is the key")
	}

	if err := goose.UpTo(db, ".", dropFoundryReviewReads); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if exists() != 0 {
		t.Fatal("foundry_review_reads outlived the second up")
	}
}
