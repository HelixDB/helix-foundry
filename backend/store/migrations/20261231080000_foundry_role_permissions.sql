-- +goose Up
-- What a workspace's admins and members may do in each area of Foundry, as
-- its owners set it in Settings › Roles (access.RolePermissions): hidden,
-- view or edit. A row is a level away from its role's default in that area;
-- no row is the default, today's behaviour, so a workspace no owner changed
-- holds none and nothing changes for it. Owners have no rows: they may do
-- everything. The store replaces a workspace's rows in one transaction under
-- its row lock. A new table: a binary from before never reads it.
CREATE TABLE foundry_role_permissions (
  workspace_id       CHAR(26)    NOT NULL,
  role               VARCHAR(8)  NOT NULL,
  area               VARCHAR(16) NOT NULL,
  level              VARCHAR(8)  NOT NULL,
  updated_by_user_id VARCHAR(64) NOT NULL,
  updated_at         DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (workspace_id, role, area),
  CONSTRAINT foundry_role_perm_role_chk CHECK (role IN ('admin', 'member')),
  CONSTRAINT foundry_role_perm_area_chk CHECK (area IN ('analyst', 'founder', 'dashboards', 'agents', 'ontologies',
    'connectors', 'usage', 'settings')),
  CONSTRAINT foundry_role_perm_level_chk CHECK (level IN ('hidden', 'view', 'edit'))
);

-- +goose Down
DROP TABLE foundry_role_permissions;
