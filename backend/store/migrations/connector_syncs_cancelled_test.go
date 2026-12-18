package migrations

import (
	"database/sql"
	"testing"

	"github.com/pressly/goose/v3"
)

// connectorSyncsCancelled lets a connector sync end cancelled.
const connectorSyncsCancelled = 20261231090200

// connectorSyncStatusChecks returns the status checks connector_syncs holds.
func connectorSyncStatusChecks(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT constraint_name FROM information_schema.table_constraints
WHERE constraint_schema = DATABASE() AND table_name = 'connector_syncs'
  AND constraint_type = 'CHECK' AND constraint_name LIKE 'connector_syncs_status_ch%'
ORDER BY constraint_name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	return names
}

// Before it, a sync can't be stored cancelled; after it, on any host, exactly
// the wide check holds, which still refuses an unknown status; down turns a
// cancelled sync into a failed one and narrows the check again.
func TestConnectorSyncsCancelledMigration(t *testing.T) {
	for _, vitess := range []bool{true, false} {
		t.Run(map[bool]string{true: "vitess names", false: "mysql names"}[vitess], func(t *testing.T) {
			db := isolatedTestDB(t)
			if err := setup(db); err != nil {
				t.Fatal(err)
			}
			if err := goose.UpTo(db, ".", connectorSyncsCancelled-1); err != nil {
				t.Fatal(err)
			}
			exec := func(query string, args ...any) error {
				_, err := db.Exec(query, args...)
				return err
			}
			if vitess {
				if err := exec(`ALTER TABLE connector_syncs
  DROP CHECK connector_syncs_status_chk,
  ADD CONSTRAINT connector_syncs_status_ch_1uj2fris1di3lsi2unz9apmom
    CHECK (status IN ('queued', 'running', 'succeeded', 'failed'))`); err != nil {
					t.Fatal(err)
				}
			}
			if err := exec(`INSERT INTO connector_syncs (id, connector_id, workspace_id, status, active_key)
VALUES ('s1', 'c1', 'w1', 'running', 1)`); err != nil {
				t.Fatal(err)
			}
			cancel := func() error {
				return exec(`UPDATE connector_syncs SET status='cancelled', active_key=NULL, finished_at=NOW(6) WHERE id='s1'`)
			}
			if err := cancel(); err == nil {
				t.Fatalf("vitess=%v: a sync was cancelled before the migration", vitess)
			}
			if err := goose.UpTo(db, ".", connectorSyncsCancelled); err != nil {
				t.Fatal(err)
			}
			if got := connectorSyncStatusChecks(t, db); len(got) != 1 || got[0] != "connector_syncs_status_chk" {
				t.Fatalf("vitess=%v: status checks %v, want only the wide one", vitess, got)
			}
			if err := cancel(); err != nil {
				t.Fatalf("vitess=%v: a sync can't be cancelled: %v", vitess, err)
			}
			if err := exec(`UPDATE connector_syncs SET status='paused' WHERE id='s1'`); err == nil {
				t.Fatalf("vitess=%v: an unknown status was stored", vitess)
			}
			if err := goose.DownTo(db, ".", connectorSyncsCancelled-1); err != nil {
				t.Fatal(err)
			}
			var status, why string
			if err := db.QueryRow(`SELECT status, error FROM connector_syncs WHERE id='s1'`).Scan(&status, &why); err != nil {
				t.Fatal(err)
			}
			if status != "failed" || why != "The sync was cancelled." {
				t.Fatalf("vitess=%v: down left the sync %s (%q), want failed", vitess, status, why)
			}
			if got := connectorSyncStatusChecks(t, db); len(got) != 1 {
				t.Fatalf("vitess=%v: down left status checks %v", vitess, got)
			}
			if err := cancel(); err == nil {
				t.Fatalf("vitess=%v: down still takes a cancelled sync", vitess)
			}
			if err := goose.UpTo(db, ".", connectorSyncsCancelled); err != nil {
				t.Fatal(err)
			}
		})
	}
}
