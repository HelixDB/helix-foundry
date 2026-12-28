package model

import (
	"time"

	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// FoundryRolePermissions are what a workspace's owners set its admins and
// members may do in each area (access.RolePermissions). Levels holds only
// the cells that differ from their defaults, as the store keeps them: empty
// is every role at today's behaviour.
type FoundryRolePermissions struct {
	WorkspaceID string
	Levels      access.RolePermissions
	// UpdatedByUserID and UpdatedAt are who last set a level away from its
	// default, and when; empty while every level is at its default.
	UpdatedByUserID string
	UpdatedAt       *time.Time
}
