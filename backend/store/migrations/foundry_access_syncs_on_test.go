package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryAccessSyncsOn adds the Syncs permission's table.
const foundryAccessSyncsOn = 20270201000000

// The table stores a service credential's permission once, and refuses a
// user's, a team's, an unknown kind and a credential without an id. Down
// drops it, and up makes it again.
func TestFoundryAccessSyncsOnMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryAccessSyncsOn-1); err != nil {
		t.Fatal(err)
	}
	on := func(kind, id string) error {
		_, err := db.Exec(`INSERT INTO foundry_access_syncs_on (workspace_id, principal_kind, principal_id) VALUES ('ws1', ?, ?)`, kind, id)
		return err
	}
	if err := on("service_credential", "key-1"); err == nil {
		t.Fatal("stored before the migration")
	}
	if err := goose.UpTo(db, ".", foundryAccessSyncsOn); err != nil {
		t.Fatal(err)
	}
	if err := on("service_credential", "key-1"); err != nil {
		t.Fatalf("a credential's: %v", err)
	}
	if err := on("service_credential", "key-1"); err == nil {
		t.Fatal("stored twice")
	}
	for _, bad := range [][2]string{{"user", "u1"}, {"team", "t1"}, {"agent", "a1"}, {"Service_Credential", "key-2"}, {"service_credential", ""}} {
		if err := on(bad[0], bad[1]); err == nil {
			t.Fatalf("%q stored", bad)
		}
	}
	if err := goose.Down(db, "."); err != nil {
		t.Fatal(err)
	}
	if err := on("service_credential", "key-1"); err == nil {
		t.Fatal("the table outlived down")
	}
	if err := goose.UpTo(db, ".", foundryAccessSyncsOn); err != nil {
		t.Fatal(err)
	}
}
