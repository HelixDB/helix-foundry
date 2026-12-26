package migrations

import (
	"database/sql"
	"testing"

	"github.com/pressly/goose/v3"
)

// foundrySubgraphReloads adds reload jobs, their selection, the version a
// remap moves from and when an attempt first sent the engine an Ingest,
// after foundrySubgraphDrafting.
const foundrySubgraphReloads = 20270125000000

// Every kind of job from before keeps its row and reads no selection. After
// the migration a reload names 1 to 16 subgraphs as a JSON array, and no
// other kind names any or a version to remap from; the job and source
// indexes exist. The Down takes reload jobs with it and puts the old kind
// CHECK back, where Vitess renamed the CHECKs too, and it goes up again.
func TestFoundrySubgraphReloadsMigration(t *testing.T) {
	for _, vitess := range []bool{true, false} {
		t.Run(map[bool]string{true: "vitess names", false: "mysql names"}[vitess], func(t *testing.T) {
			db := isolatedTestDB(t)
			if err := setup(db); err != nil {
				t.Fatal(err)
			}
			if err := goose.UpTo(db, ".", foundrySubgraphReloads-1); err != nil {
				t.Fatal(err)
			}
			job := func(id, kind string, subgraphs, from any) error {
				_, err := db.Exec(`INSERT INTO foundry_load_jobs (id, workspace_id, ontology_id, version_id, load_id, kind, status, phase,
  subgraphs, remap_from_version_id) VALUES (?, 'w', ?, 'v', ?, ?, 'succeeded', ?, ?, ?)`, id, id, id, kind,
					map[bool]string{true: "deleting", false: "documents"}[kind == "delete"], subgraphs, from)
				return err
			}
			before := func(id, kind string) {
				t.Helper()
				if _, err := db.Exec(`INSERT INTO foundry_load_jobs (id, workspace_id, ontology_id, version_id, load_id, kind, status, phase)
VALUES (?, 'w', ?, 'v', ?, ?, 'succeeded', ?)`, id, id, id, kind, map[bool]string{true: "deleting", false: "documents"}[kind == "delete"]); err != nil {
					t.Fatalf("a %s job before the migration: %v", kind, err)
				}
			}
			kinds := []string{"load", "extract", "delete", "apply", "resend"}
			for _, kind := range kinds {
				before("before-"+kind, kind)
			}
			if _, err := db.Exec(`INSERT INTO foundry_load_jobs (id, workspace_id, ontology_id, version_id, load_id, kind, status, phase)
VALUES ('early', 'w', 'early', 'v', 'early', 'reload', 'succeeded', 'documents')`); err == nil {
				t.Fatal("a reload job before the migration")
			}
			if vitess {
				vitessChecks(t, db, "foundry_load_jobs")
			}
			if err := goose.UpTo(db, ".", foundrySubgraphReloads); err != nil {
				t.Fatalf("up: %v", err)
			}

			var rows, selected int
			if err := db.QueryRow(`SELECT COUNT(*), COUNT(subgraphs) + COUNT(remap_from_version_id) + COUNT(graph_touched_at)
FROM foundry_load_jobs`).Scan(&rows, &selected); err != nil {
				t.Fatal(err)
			}
			if rows != len(kinds) || selected != 0 {
				t.Fatalf("after up: %d jobs (want %d), %d with a selection, remap or touch", rows, len(kinds), selected)
			}
			if err := job("reload", "reload", `["billing"]`, nil); err != nil {
				t.Fatalf("a reload: %v", err)
			}
			if err := job("remap", "reload", `["billing", "usage"]`, "v0"); err != nil {
				t.Fatalf("a remap: %v", err)
			}
			if _, err := db.Exec(`UPDATE foundry_load_jobs SET graph_touched_at=NOW(6) WHERE id='reload'`); err != nil {
				t.Fatalf("a touched reload: %v", err)
			}
			sixteen := `["a","b","c","d","e","f","g","h","i","j","k","l","m","n","o","p"]`
			if err := job("sixteen", "reload", sixteen, nil); err != nil {
				t.Fatalf("a reload of sixteen subgraphs: %v", err)
			}
			for name, bad := range map[string][3]any{
				"a reload with no selection":           {"reload", nil, nil},
				"a reload of no subgraph":              {"reload", `[]`, nil},
				"a reload of seventeen subgraphs":      {"reload", `["a","b","c","d","e","f","g","h","i","j","k","l","m","n","o","p","q"]`, nil},
				"a reload whose selection is no array": {"reload", `{"billing": true}`, nil},
				"an apply with a selection":            {"apply", `["billing"]`, nil},
				"an apply that remaps":                 {"apply", nil, "v0"},
				"a load that remaps":                   {"load", nil, "v0"},
				"a job of a kind no worker runs":       {"backfill", nil, nil},
			} {
				if err := job("bad", bad[0].(string), bad[1], bad[2]); err == nil {
					t.Fatalf("a CHECK let through %s", name)
				}
			}
			for _, index := range [][2]string{{"foundry_load_jobs", "foundry_load_jobs_load_kind_idx"},
				{"foundry_load_sources", "foundry_load_sources_connector_idx"}} {
				if n := indexes(t, db, index[0], index[1]); n != 1 {
					t.Fatalf("%s.%s: %d indexes", index[0], index[1], n)
				}
			}

			if vitess {
				vitessChecks(t, db, "foundry_load_jobs")
			}
			if err := goose.DownTo(db, ".", foundrySubgraphReloads-1); err != nil {
				t.Fatalf("down: %v", err)
			}
			var reloads, columns int
			if err := db.QueryRow(`SELECT
  (SELECT COUNT(*) FROM foundry_load_jobs WHERE kind='reload'),
  (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='foundry_load_jobs'
     AND column_name IN ('subgraphs', 'remap_from_version_id', 'graph_touched_at'))`).Scan(&reloads, &columns); err != nil {
				t.Fatal(err)
			}
			if reloads != 0 || columns != 0 {
				t.Fatalf("after down: %d reload jobs, %d columns", reloads, columns)
			}
			for _, index := range [][2]string{{"foundry_load_jobs", "foundry_load_jobs_load_kind_idx"},
				{"foundry_load_sources", "foundry_load_sources_connector_idx"}} {
				if n := indexes(t, db, index[0], index[1]); n != 0 {
					t.Fatalf("after down, %s.%s is still there", index[0], index[1])
				}
			}
			if _, err := db.Exec(`INSERT INTO foundry_load_jobs (id, workspace_id, ontology_id, version_id, load_id, kind, status, phase)
VALUES ('late', 'w', 'late', 'v', 'late', 'reload', 'succeeded', 'documents')`); err == nil {
				t.Fatal("reload is still a kind after down")
			}
			before("after-down", "resend")
			if err := goose.UpTo(db, ".", foundrySubgraphReloads); err != nil {
				t.Fatalf("up again: %v", err)
			}
		})
	}
}

// indexes counts the index name of table (one row per index, whatever its columns).
func indexes(t *testing.T, db *sql.DB, table, name string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(DISTINCT index_name) FROM information_schema.statistics
WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ?`, table, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
