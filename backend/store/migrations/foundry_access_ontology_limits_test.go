package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryAccessOntologyLimits adds the ontology limits' and the Sync status
// permission's tables.
const foundryAccessOntologyLimits = 20270210100000

// The limits' table stores a user's and a service credential's limit once,
// and refuses a team's, an unknown kind, a principal without an id and ids
// that are no JSON; the permission's stores a service credential's alone.
// What principals hold already is untouched. Down drops both, and up makes
// them again.
func TestFoundryAccessOntologyLimitsMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryAccessOntologyLimits-1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO foundry_access_syncs_on (workspace_id, principal_kind, principal_id) VALUES ('ws1', 'service_credential', 'key-1')`); err != nil {
		t.Fatal(err)
	}
	limit := func(kind, id, ids string) error {
		_, err := db.Exec(`INSERT INTO foundry_access_ontology_limits (workspace_id, principal_kind, principal_id, ontology_ids) VALUES ('ws1', ?, ?, ?)`, kind, id, ids)
		return err
	}
	on := func(kind, id string) error {
		_, err := db.Exec(`INSERT INTO foundry_access_sync_status_on (workspace_id, principal_kind, principal_id) VALUES ('ws1', ?, ?)`, kind, id)
		return err
	}
	if limit("user", "u1", "[]") == nil || on("service_credential", "key-1") == nil {
		t.Fatal("stored before the migration")
	}
	if err := goose.UpTo(db, ".", foundryAccessOntologyLimits); err != nil {
		t.Fatal(err)
	}
	for _, ok := range [][3]string{{"user", "u1", `["o1", "o2"]`}, {"service_credential", "key-1", `[]`}, {"service_credential", "u1", `["o1"]`}} {
		if err := limit(ok[0], ok[1], ok[2]); err != nil {
			t.Fatalf("%q: %v", ok, err)
		}
	}
	for _, bad := range [][3]string{{"user", "u1", `[]`}, {"team", "t1", `[]`}, {"agent", "a1", `[]`}, {"User", "u2", `[]`}, {"user", "", `[]`}, {"user", "u2", `o1`}} {
		if err := limit(bad[0], bad[1], bad[2]); err == nil {
			t.Fatalf("%q stored", bad)
		}
	}
	if err := on("service_credential", "key-1"); err != nil {
		t.Fatalf("a credential's: %v", err)
	}
	for _, bad := range [][2]string{{"service_credential", "key-1"}, {"user", "u1"}, {"team", "t1"}, {"agent", "a1"}, {"Service_Credential", "key-2"}, {"service_credential", ""}} {
		if err := on(bad[0], bad[1]); err == nil {
			t.Fatalf("%q stored", bad)
		}
	}
	if err := goose.DownTo(db, ".", foundryAccessOntologyLimits-1); err != nil {
		t.Fatal(err)
	}
	if limit("user", "u3", "[]") == nil || on("service_credential", "key-3") == nil {
		t.Fatal("a table outlived down")
	}
	var syncs int
	if err := db.QueryRow(`SELECT COUNT(*) FROM foundry_access_syncs_on`).Scan(&syncs); err != nil || syncs != 1 {
		t.Fatalf("%d keys with Syncs, %v: the migration changed them", syncs, err)
	}
	if err := goose.UpTo(db, ".", foundryAccessOntologyLimits); err != nil {
		t.Fatal(err)
	}
}
