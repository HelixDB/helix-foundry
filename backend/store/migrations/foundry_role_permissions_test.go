package migrations

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// foundryRolePermissions adds what a workspace's roles may do in each area.
const foundryRolePermissions = 20261231080000

// The migration adds an empty table, keeps one level per workspace, role and
// area, takes only the roles, areas and levels Foundry knows, and goes down
// and up again cleanly.
func TestFoundryRolePermissionsMigration(t *testing.T) {
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryRolePermissions-1); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", foundryRolePermissions); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM foundry_role_permissions`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rows %d (%v), want none: every role at its default", rows, err)
	}
	const insert = `INSERT INTO foundry_role_permissions (workspace_id, role, area, level, updated_by_user_id) VALUES `
	// In order: the second WS1 member dashboards row is the first's cell.
	for _, c := range []struct {
		values string
		ok     bool
	}{
		{`('WS1', 'member', 'dashboards', 'view', 'u1')`, true},
		{`('WS1', 'admin', 'connectors', 'hidden', 'u1')`, true},
		{`('WS2', 'member', 'dashboards', 'hidden', 'u1')`, true},
		{`('WS1', 'admin', 'settings', 'view', 'user-ada')`, true},
		{`('WS1', 'member', 'dashboards', 'hidden', 'u1')`, false},
		{`('WS1', 'owner', 'dashboards', 'view', 'u1')`, false},
		{`('WS1', 'member', 'billing', 'view', 'u1')`, false},
		{`('WS1', 'member', 'analyst', 'everything', 'u1')`, false},
		{`('WS1', 'member', 'usage', 'view', NULL)`, false},
	} {
		if _, err := db.Exec(insert + c.values); (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok %v", c.values, err, c.ok)
		}
	}
	var updated bool
	if err := db.QueryRow(`SELECT updated_at IS NOT NULL FROM foundry_role_permissions WHERE workspace_id = 'WS1' AND role = 'member'`).
		Scan(&updated); err != nil || !updated {
		t.Fatalf("updated_at %v (%v)", updated, err)
	}
	if err := goose.DownTo(db, ".", foundryRolePermissions-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	var tables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'foundry_role_permissions'`).
		Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatal("down left foundry_role_permissions")
	}
	if err := goose.UpTo(db, ".", foundryRolePermissions); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
