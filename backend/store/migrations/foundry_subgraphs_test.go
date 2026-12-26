package migrations

import (
	"database/sql"
	"testing"

	"github.com/pressly/goose/v3"
)

// foundrySubgraphs adds a version's subgraphs and a load's move between
// versions, after foundryAgentHeldTurns.
const foundrySubgraphs = 20270110000000

// The migration goes onto versions that already exist: each keeps what it
// held and declares no subgraph (NULL), with nothing backfilled, and no load
// has moved. After it a version stores its list and a load at most one move.
// The Down drops both and leaves the versions as they were, and it goes up
// again.
func TestFoundrySubgraphsMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryAgentHeldTurns); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) error {
		_, err := db.Exec(query, args...)
		return err
	}
	const version = `INSERT INTO foundry_ontology_versions (id, workspace_id, ontology_id, version, format, definition, source, document_set_ids)
VALUES (?, 'ws1', 'o1', ?, 'agent_bundle', '{"format":"agent_bundle"}', 'generated', '["set1"]')`
	if err := exec(version, "v1", 1); err != nil {
		t.Fatal(err)
	}
	const move = `INSERT INTO foundry_load_moves (load_id, workspace_id, ontology_id, marker_version_id, moved_by_user_id) VALUES (?, 'ws1', 'o1', ?, ?)`
	if err := exec(move, "l1", "v1", nil); err == nil {
		t.Fatal("a load's move was stored before the migration")
	}
	if err := goose.UpTo(db, ".", foundrySubgraphs); err != nil {
		t.Fatalf("up: %v", err)
	}
	kept := func() {
		t.Helper()
		var definition, scope string
		if err := db.QueryRow(`SELECT definition, document_set_ids FROM foundry_ontology_versions WHERE id='v1'`).Scan(&definition, &scope); err != nil {
			t.Fatal(err)
		}
		if definition != `{"format": "agent_bundle"}` || scope != `["set1"]` {
			t.Fatalf("the version holds %s, %s", definition, scope)
		}
	}
	kept()
	var subgraphs sql.NullString
	if err := db.QueryRow(`SELECT subgraphs FROM foundry_ontology_versions WHERE id='v1'`).Scan(&subgraphs); err != nil || subgraphs.Valid {
		t.Fatalf("a version from before declares %v (%v), want NULL", subgraphs, err)
	}
	if err := exec(`INSERT INTO foundry_ontology_versions (id, workspace_id, ontology_id, version, format, definition, source, document_set_ids, subgraphs)
VALUES ('v2', 'ws1', 'o1', 2, 'agent_bundle', '{}', 'manual', '[]', CAST(? AS JSON))`, `[{"name":"core","description":"All.","types":2}]`); err != nil {
		t.Fatalf("a version with subgraphs: %v", err)
	}
	var name string
	if err := db.QueryRow(`SELECT JSON_UNQUOTE(JSON_EXTRACT(subgraphs, '$[0].name')) FROM foundry_ontology_versions WHERE id='v2'`).Scan(&name); err != nil || name != "core" {
		t.Fatalf("the stored list names %q (%v)", name, err)
	}
	if err := exec(move, "l1", "v1", "user-ada"); err != nil {
		t.Fatalf("a load's move: %v", err)
	}
	// No one moved it: a move the backend made for no person.
	if err := exec(move, "l2", "v1", nil); err != nil {
		t.Fatalf("a move by no one: %v", err)
	}
	if err := exec(move, "l1", "v2", "user-bob"); err == nil {
		t.Fatal("a load has two moves")
	}
	if err := exec(`INSERT INTO foundry_load_moves (load_id, workspace_id, ontology_id, marker_version_id) VALUES ('l3', 'ws1', 'o1', NULL)`); err == nil {
		t.Fatal("a move without the version the graph records was stored")
	}
	var timed bool
	if err := db.QueryRow(`SELECT moved_at > NOW(6) - INTERVAL 1 MINUTE FROM foundry_load_moves WHERE load_id='l1'`).Scan(&timed); err != nil || !timed {
		t.Fatalf("a move doesn't say when (%v)", err)
	}

	if err := goose.DownTo(db, ".", foundryAgentHeldTurns); err != nil {
		t.Fatalf("down: %v", err)
	}
	kept()
	if err := exec(move, "l4", "v1", nil); err == nil {
		t.Fatal("down left foundry_load_moves")
	}
	if err := db.QueryRow(`SELECT subgraphs FROM foundry_ontology_versions WHERE id='v1'`).Scan(&subgraphs); err == nil {
		t.Fatal("down left the subgraphs column")
	}
	if err := goose.UpTo(db, ".", foundrySubgraphs); err != nil {
		t.Fatalf("up again: %v", err)
	}
	kept()
}
