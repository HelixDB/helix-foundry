package local

import (
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// With no levels set (Settings › Roles), each role's defaults are today's
// behaviour, by the permissions table, which mirrors hosted Helix's: they
// refuse nothing of Foundry's a role's permissions allow, and a role's
// default in an area is Edit exactly when today it makes some change there,
// so View takes away every write it has and Edit gives it none it lacks.
func TestRoleDefaultsAreToday(t *testing.T) {
	roles := map[access.Role]directory.Role{access.RoleAdmin: directory.RoleAdmin, access.RoleMember: directory.RoleMember}
	var none access.RolePermissions
	edits := map[access.RoleArea]bool{}
	for method, ps := range permissions {
		if !strings.HasPrefix(method, "/helix.foundry.v1.") || teamRefused[method] {
			continue
		}
		use := access.UseOf(method)
		for role, dirRole := range roles {
			if !mayAll(dirRole, ps, true) {
				continue
			}
			if !none.Admits(role, use) {
				t.Errorf("%s: %ss may call it today, and their defaults refuse it", method, role.Key())
			}
			if use.Edits() {
				for _, area := range use.Areas() {
					edits[access.RoleArea{Role: role, Area: area}] = true
				}
			}
		}
	}
	for _, role := range access.Roles() {
		for _, area := range access.Areas() {
			if got, want := access.Default(role, area) == access.LevelEdit, edits[access.RoleArea{Role: role, Area: area}]; got != want {
				t.Errorf("%ss' default in %s is %s, but today they change something there: %v", role.Key(), area.Key(),
					access.Default(role, area).Key(), want)
			}
		}
	}
	// Only an owner sets them.
	set := foundry("SetFoundryRolePermissions")
	if !mayAll(directory.RoleOwner, permissions[set], true) || mayAll(directory.RoleAdmin, permissions[set], true) {
		t.Fatal("someone other than an owner sets roles' levels")
	}
}
