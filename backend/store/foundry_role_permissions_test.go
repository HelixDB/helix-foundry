package store_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

func TestFoundryRolePermissions(t *testing.T) {
	ctx := context.Background()
	workspaceID, other := id26("ROLE"), id26("ROLE-other")
	memberDashboards := access.RoleArea{Role: access.RoleMember, Area: access.AreaDashboards}
	adminConnectors := access.RoleArea{Role: access.RoleAdmin, Area: access.AreaConnectors}

	t.Run("reads every default until an owner sets one", func(t *testing.T) {
		db := newTestStore(t)
		got, err := db.GetFoundryRolePermissions(ctx, workspaceID)
		require.NoError(t, err)
		assert.Equal(t, workspaceID, got.WorkspaceID)
		assert.Empty(t, got.Levels)
		assert.Nil(t, got.UpdatedAt)
		assert.Equal(t, access.LevelEdit, got.Levels.Level(access.RoleMember, access.AreaDashboards))
	})

	t.Run("keeps only what differs from the defaults, each workspace its own", func(t *testing.T) {
		db := newTestStore(t)
		createWorkspace(t, workspaceID)
		require.NoError(t, db.SetFoundryRolePermissions(ctx, workspaceID, access.RolePermissions{
			memberDashboards: access.LevelView,
			adminConnectors:  access.LevelHidden,
			// At its default: not kept.
			{Role: access.RoleMember, Area: access.AreaOntologies}: access.LevelView,
		}, "user-ada"))
		got, err := db.GetFoundryRolePermissions(ctx, workspaceID)
		require.NoError(t, err)
		assert.Equal(t, access.RolePermissions{memberDashboards: access.LevelView, adminConnectors: access.LevelHidden}, got.Levels)
		assert.Equal(t, "user-ada", got.UpdatedByUserID)
		require.NotNil(t, got.UpdatedAt)

		untouched, err := db.GetFoundryRolePermissions(ctx, other)
		require.NoError(t, err)
		assert.Empty(t, untouched.Levels, "another workspace keeps the defaults")

		// The next set replaces the whole: what it leaves out is back at its
		// default.
		require.NoError(t, db.SetFoundryRolePermissions(ctx, workspaceID, access.RolePermissions{memberDashboards: access.LevelHidden}, "user-grace"))
		got, err = db.GetFoundryRolePermissions(ctx, workspaceID)
		require.NoError(t, err)
		assert.Equal(t, access.RolePermissions{memberDashboards: access.LevelHidden}, got.Levels)
		assert.Equal(t, "user-grace", got.UpdatedByUserID)

		// Every default stores nothing: a reset.
		require.NoError(t, db.SetFoundryRolePermissions(ctx, workspaceID, nil, "user-grace"))
		got, err = db.GetFoundryRolePermissions(ctx, workspaceID)
		require.NoError(t, err)
		assert.Empty(t, got.Levels)
		assert.Nil(t, got.UpdatedAt)
	})

	t.Run("refuses a level above its default, or a write without its workspace or author", func(t *testing.T) {
		db := newTestStore(t)
		createWorkspace(t, workspaceID)
		require.NoError(t, db.SetFoundryRolePermissions(ctx, workspaceID, access.RolePermissions{memberDashboards: access.LevelView}, "user-ada"))
		assert.Error(t, db.SetFoundryRolePermissions(ctx, workspaceID,
			access.RolePermissions{{Role: access.RoleMember, Area: access.AreaConnectors}: access.LevelEdit}, "user-ada"))
		assert.Error(t, db.SetFoundryRolePermissions(ctx, workspaceID, access.RolePermissions{{Role: 7, Area: access.AreaUsage}: access.LevelView}, "user-ada"))
		assert.Error(t, db.SetFoundryRolePermissions(ctx, "", nil, "user-ada"))
		assert.Error(t, db.SetFoundryRolePermissions(ctx, workspaceID, nil, ""))
		got, err := db.GetFoundryRolePermissions(ctx, workspaceID)
		require.NoError(t, err)
		assert.Equal(t, access.RolePermissions{memberDashboards: access.LevelView}, got.Levels, "a refused write changes nothing")
	})

	t.Run("refuses a workspace that is gone or being deleted", func(t *testing.T) {
		db := newTestStore(t)
		assert.ErrorIs(t, db.SetFoundryRolePermissions(ctx, workspaceID, nil, "user-ada"), store.ErrNotFound)
		createWorkspace(t, workspaceID)
		setWorkspaceStatus(t, workspaceID, "deleting")
		assert.ErrorIs(t, db.SetFoundryRolePermissions(ctx, workspaceID, access.RolePermissions{memberDashboards: access.LevelView}, "user-ada"),
			store.ErrNotFound)
	})

	t.Run("leaves out a stored role or area it doesn't know, and reads a level it doesn't know as Hidden", func(t *testing.T) {
		// The table's checks hold for these: stop enforcing them to store
		// what a later release might.
		checks := []string{"foundry_role_perm_role_chk", "foundry_role_perm_area_chk", "foundry_role_perm_level_chk"}
		for _, chk := range checks {
			_, err := testDB.Exec(`ALTER TABLE foundry_role_permissions ALTER CHECK ` + chk + ` NOT ENFORCED`)
			require.NoError(t, err)
		}
		t.Cleanup(func() {
			_, _ = testDB.Exec(`DELETE FROM foundry_role_permissions`)
			for _, chk := range checks {
				_, err := testDB.Exec(`ALTER TABLE foundry_role_permissions ALTER CHECK ` + chk + ` ENFORCED`)
				require.NoError(t, err)
			}
		})
		for _, c := range []struct {
			row  [3]string
			want access.RolePermissions
		}{
			{[3]string{"owner", "dashboards", "view"}, access.RolePermissions{}},
			{[3]string{"member", "billing", "view"}, access.RolePermissions{}},
			{[3]string{"member", "dashboards", "all"}, access.RolePermissions{memberDashboards: access.LevelHidden}},
		} {
			db := newTestStore(t)
			_, err := testDB.Exec(`INSERT INTO foundry_role_permissions (workspace_id, role, area, level, updated_by_user_id) VALUES (?, ?, ?, ?, 'u1')`,
				workspaceID, c.row[0], c.row[1], c.row[2])
			require.NoError(t, err)
			got, err := db.GetFoundryRolePermissions(ctx, workspaceID)
			require.NoError(t, err, "%v", c.row)
			assert.Equal(t, c.want, got.Levels, "%v", c.row)
		}
	})
}
