package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// GetFoundryRolePermissions returns the levels the workspace's owners set
// away from their defaults: none until one does. A row a later release
// stored (its migration widening the table's checks) never fails the read,
// which every call of the workspace makes, its owners' too: a role or area
// this release doesn't know governs nothing it serves and is left out, and
// a level it doesn't know is read as Hidden, never as a default, so it
// fails closed until an owner sets it again.
func (s *mysqlDB) GetFoundryRolePermissions(ctx context.Context, workspaceID string) (model.FoundryRolePermissions, error) {
	out := model.FoundryRolePermissions{WorkspaceID: workspaceID, Levels: access.RolePermissions{}}
	rows, err := s.db.QueryContext(ctx, `SELECT role, area, level, updated_by_user_id, updated_at
FROM foundry_role_permissions WHERE workspace_id=?`, workspaceID)
	if err != nil {
		return model.FoundryRolePermissions{}, fmt.Errorf("read role permissions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var role, area, level, by string
		var at time.Time
		if err := rows.Scan(&role, &area, &level, &by, &at); err != nil {
			return model.FoundryRolePermissions{}, err
		}
		r, errRole := access.ParseRole(role)
		a, errArea := access.ParseArea(area)
		if errRole == nil && errArea == nil {
			l, err := access.ParseLevel(level)
			if err != nil {
				l = access.LevelHidden
			}
			out.Levels[access.RoleArea{Role: r, Area: a}] = l
		}
		if out.UpdatedAt == nil || at.After(*out.UpdatedAt) {
			out.UpdatedAt, out.UpdatedByUserID = &at, by
		}
	}
	return out, rows.Err()
}

// SetFoundryRolePermissions replaces the workspace's levels with levels, as
// byUserID set them now, in one transaction: it keeps only the cells that
// differ from their defaults, so every default stores nothing. levels must
// pass access.RolePermissions.Check. It holds the workspace's row lock, so
// two owners' saves land one after the other: ErrNotFound for a workspace
// that is gone or being deleted.
func (s *mysqlDB) SetFoundryRolePermissions(ctx context.Context, workspaceID string, levels access.RolePermissions, byUserID string) error {
	if workspaceID == "" || byUserID == "" {
		return fmt.Errorf("role permissions need a workspace and the person who sets them")
	}
	if err := levels.Check(); err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *mysqlDB) error {
		var deleting bool
		err := tx.db.QueryRowContext(ctx, `SELECT status IN ('deleting', 'deleted') FROM `+tx.workspaces.Table()+`
WHERE id=? AND deleted_at IS NULL FOR UPDATE`, workspaceID).Scan(&deleting)
		switch {
		case errors.Is(err, sql.ErrNoRows) || err == nil && deleting:
			return ErrNotFound
		case err != nil:
			return fmt.Errorf("lock the workspace: %w", err)
		}
		if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_role_permissions WHERE workspace_id=?`, workspaceID); err != nil {
			return fmt.Errorf("clear role permissions: %w", err)
		}
		for cell, l := range levels.Changed() {
			if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_role_permissions (workspace_id, role, area, level, updated_by_user_id, updated_at)
VALUES (?, ?, ?, ?, ?, NOW(6))`, workspaceID, cell.Role.Key(), cell.Area.Key(), l.Key(), byUserID); err != nil {
				return fmt.Errorf("set %s's %s: %w", cell.Role.Key(), cell.Area.Key(), err)
			}
		}
		return nil
	})
}
