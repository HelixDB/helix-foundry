package migrations

import (
	"fmt"
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryAccessSubgraphGrants adds the subgraph grants' table, after
// foundrySubgraphReloads.
const foundryAccessSubgraphGrants = 20270131000000

// The table stores a principal's subgraph of an ontology once, for a user,
// a team or a service credential, and refuses an unknown kind, a principal
// without an id and an empty subgraph name; its names are case-sensitive.
// The ontology index exists. Down drops the table, and up makes it again.
func TestFoundryAccessSubgraphGrantsMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryAccessSubgraphGrants-1); err != nil {
		t.Fatal(err)
	}
	n := 0
	grant := func(kind, principal, ontology, subgraph string) error {
		n++
		_, err := db.Exec(`INSERT INTO foundry_access_subgraph_grants (id, workspace_id, principal_kind, principal_id, ontology_id, subgraph)
VALUES (?, 'ws1', ?, ?, ?, ?)`, fmt.Sprintf("g%d", n), kind, principal, ontology, subgraph)
		return err
	}
	if err := grant("user", "u1", "o1", "billing"); err == nil {
		t.Fatal("stored before the migration")
	}
	if err := goose.UpTo(db, ".", foundryAccessSubgraphGrants); err != nil {
		t.Fatal(err)
	}
	for _, ok := range [][4]string{{"user", "u1", "o1", "billing"}, {"team", "t1", "o1", "billing"}, {"service_credential", "k1", "o1", "billing"},
		{"user", "u1", "o1", "core"}, {"user", "u1", "o2", "billing"}, {"user", "u1", "o1", "Billing"}} {
		if err := grant(ok[0], ok[1], ok[2], ok[3]); err != nil {
			t.Fatalf("%q: %v", ok, err)
		}
	}
	if err := grant("user", "u1", "o1", "billing"); err == nil {
		t.Fatal("a principal's subgraph stored twice")
	}
	for _, bad := range [][4]string{{"agent", "a1", "o1", "billing"}, {"User", "u2", "o1", "billing"}, {"user", "", "o1", "billing"},
		{"user", "u2", "o1", ""}} {
		if err := grant(bad[0], bad[1], bad[2], bad[3]); err == nil {
			t.Fatalf("%q stored", bad)
		}
	}
	var stamped int
	if err := db.QueryRow(`SELECT COUNT(*) FROM foundry_access_subgraph_grants WHERE created_at IS NOT NULL AND created_by_user_id IS NULL`).
		Scan(&stamped); err != nil {
		t.Fatal(err)
	}
	if stamped != 6 {
		t.Fatalf("%d rows stamped with their creation, want 6", stamped)
	}
	if got := indexes(t, db, "foundry_access_subgraph_grants", "foundry_access_subgraph_grants_ontology_idx"); got != 1 {
		t.Fatalf("the ontology index: %d", got)
	}
	if err := goose.DownTo(db, ".", foundryAccessSubgraphGrants-1); err != nil {
		t.Fatal(err)
	}
	if err := grant("user", "u3", "o1", "billing"); err == nil {
		t.Fatal("the table outlived down")
	}
	if err := goose.UpTo(db, ".", foundryAccessSubgraphGrants); err != nil {
		t.Fatal(err)
	}
}
