-- +goose Up
-- The Syncs permission (package access): a service credential on source
-- grants may start a sync of a connector its grants hold in full, and read
-- that connector's syncs, once an owner or admin turned it on. A row turns
-- it on; it is off for every other principal. Only a service credential
-- has it: a member syncs as their role allows, never through grants.
CREATE TABLE foundry_access_syncs_on (
  workspace_id       CHAR(26)    NOT NULL,
  principal_kind     VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  principal_id       CHAR(26)    NOT NULL,
  created_by_user_id CHAR(26)    NULL,
  created_at         DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (workspace_id, principal_kind, principal_id),
  CONSTRAINT foundry_access_syncs_on_principal_chk CHECK (principal_kind = 'service_credential' AND principal_id <> '')
);

-- +goose Down
DROP TABLE foundry_access_syncs_on;
