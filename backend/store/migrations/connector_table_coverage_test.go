package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// connectorTableCoverage adds what is known of the days a snapshot covers to
// connector_tables and foundry_load_sources.
const connectorTableCoverage = 20270210000000

// Rows written before the migration, and those an older binary writes after
// it, are of unknown coverage: NULL. The Down takes the columns out, and up
// again adds them back.
func TestConnectorTableCoverageMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	hostWorkspaces(t, db)
	if err := goose.UpTo(db, ".", connectorTableCoverage-1); err != nil {
		t.Fatal(err)
	}
	write := func(id string) {
		t.Helper()
		for _, stmt := range []string{
			`INSERT INTO connector_tables (id, connector_id, workspace_id, table_name, columns, primary_key, foreign_keys, s3_key, row_count, sync_id, synced_at)
VALUES ('` + id + `', 'c', 'w', '` + id + `', '[]', '[]', '[]', 'k', 1, 's', NOW(6))`,
			`INSERT INTO foundry_load_sources (load_id, connector_id, table_name, s3_key, sync_id, change_seq)
VALUES ('l', 'c', '` + id + `', 'k', 's', 1)`,
		} {
			if _, err := db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
	}
	write("before")
	if err := goose.UpTo(db, ".", connectorTableCoverage); err != nil {
		t.Fatal(err)
	}
	write("after")
	for _, table := range []string{"connector_tables", "foundry_load_sources"} {
		var rows, unknown int
		if err := db.QueryRow(`SELECT COUNT(*), SUM(coverage IS NULL) FROM `+table).Scan(&rows, &unknown); err != nil {
			t.Fatal(err)
		}
		if rows != 2 || unknown != 2 {
			t.Fatalf("%s: %d rows, %d of unknown coverage; want 2, 2", table, rows, unknown)
		}
	}
	if err := goose.DownTo(db, ".", connectorTableCoverage-1); err != nil {
		t.Fatal(err)
	}
	var columns int
	if err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.columns
WHERE table_schema = DATABASE() AND column_name = 'coverage'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 0 {
		t.Fatalf("%d coverage columns left after the Down", columns)
	}
	if err := goose.UpTo(db, ".", connectorTableCoverage); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
