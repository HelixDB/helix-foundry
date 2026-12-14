-- +goose Up
-- The workspace audit log: one row per change made through Foundry's API (or
-- a local install's directory), and per change a worker made on its own.
-- Append-only: only the retention sweep and a deleted workspace's purge
-- delete rows. id is a ULID minted when the row is first written; its time
-- is the event's, and pages are keyed on (workspace_id, id), so a
-- workspace's rows are one range of the primary key, newest last. Rows keep
-- ids, names, allowlisted scalar values and the names of changed fields:
-- never request bodies or secrets. People are stored by id and named when
-- read. action, area and resource_type have no CHECK: their sets grow with
-- the API, and the binary checks them on write and reads a key it doesn't
-- know as unknown. Which actor kind may come with which source is pinned.
--
-- A new table only: nothing here changes or reads another, and an older
-- binary never names it. The Down is for a local database.
CREATE TABLE foundry_audit_events (
  workspace_id         CHAR(26)     NOT NULL,
  id                   CHAR(26)     CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  action               VARCHAR(48)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  area                 VARCHAR(16)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  actor_kind           VARCHAR(12)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  -- A user, agent key or automation id, or a system worker's key.
  actor_id             VARCHAR(64)  NOT NULL,
  source               VARCHAR(12)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  -- An automation's owner, or the person who asked for a system job.
  on_behalf_of_user_id VARCHAR(64)  NULL,
  automation_run_id    CHAR(26)     NULL,
  resource_type        VARCHAR(32)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  -- A workspace-wide setting's is the workspace's id.
  resource_id          VARCHAR(128) NOT NULL,
  -- The default collation, so a search ignores case and accents.
  resource_name        VARCHAR(255) NULL,
  -- The ontology the resource belongs to, for links to its pages.
  ontology_id          CHAR(26)     NULL,
  -- {"fields":{..},"changed":[..],"count":n,"ids":[..]}, at most 2 KiB.
  details              JSON         NULL,
  PRIMARY KEY (workspace_id, id),
  KEY foundry_audit_events_actor_idx    (workspace_id, actor_kind, actor_id, id),
  KEY foundry_audit_events_resource_idx (workspace_id, resource_type, resource_id, id),
  KEY foundry_audit_events_action_idx   (workspace_id, action, id),
  KEY foundry_audit_events_area_idx     (workspace_id, area, id),
  CONSTRAINT foundry_audit_events_actor_chk CHECK (
       (actor_kind = 'user'       AND source IN ('app', 'mcp', 'founder', 'slack')
        AND on_behalf_of_user_id IS NULL AND automation_run_id IS NULL)
    OR (actor_kind = 'agent_key'  AND source IN ('mcp', 'api', 'founder', 'slack')
        AND on_behalf_of_user_id IS NULL AND automation_run_id IS NULL)
    OR (actor_kind = 'automation' AND source = 'automation' AND on_behalf_of_user_id IS NOT NULL AND automation_run_id IS NOT NULL)
    OR (actor_kind = 'system'     AND source = 'worker' AND automation_run_id IS NULL)),
  CONSTRAINT foundry_audit_events_ids_chk CHECK (actor_id <> '' AND resource_id <> '')
);

-- +goose Down
DROP TABLE foundry_audit_events;
