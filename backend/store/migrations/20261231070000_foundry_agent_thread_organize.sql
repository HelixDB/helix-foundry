-- +goose Up
-- How a person keeps their Founder threads: pinned, in groups of their own,
-- and settled, by hand or once a thread has sat idle for the time they chose.
-- Whether a thread reads settled is the site's to work out from its mark,
-- its updated_at and the setting: the store keeps only the marks. None of it
-- is activity, so updated_at never moves with it. The columns are NULL-able
-- and the tables new: a binary from before never reads them.
--
-- pinned_at: when its person pinned it; NULL is not pinned. group_id: the
-- person's foundry_agent_thread_groups row it is in; NULL is none, and
-- deleting the group sets it back to NULL in the same transaction.
-- settle_marked_at: when settle_mark was set.
ALTER TABLE foundry_agent_threads
  ADD COLUMN pinned_at        DATETIME(6) NULL,
  ADD COLUMN group_id         CHAR(26)    NULL,
  -- 'settled' or 'kept' (unsettled by hand); NULL is none.
  ADD COLUMN settle_mark      VARCHAR(8)  NULL,
  ADD COLUMN settle_marked_at DATETIME(6) NULL,
  ADD CONSTRAINT foundry_thread_settle_chk CHECK (settle_mark IN ('settled', 'kept'));

-- A person's named group of their threads in one workspace, listed in the
-- order made. Names are unique per person and workspace whatever their case,
-- and a person has at most 50: the store checks both under the workspace's
-- lock. A create's client token derives its id, so a retry finds its row.
CREATE TABLE foundry_agent_thread_groups (
  id           CHAR(26)    NOT NULL PRIMARY KEY,
  workspace_id CHAR(26)    NOT NULL,
  user_id      VARCHAR(64) NOT NULL,
  name         VARCHAR(80) NOT NULL,
  created_at   DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  INDEX foundry_agent_thread_groups_idx (workspace_id, user_id, created_at, id)
);

-- How long a person's thread that isn't working stays unchanged before it
-- reads settled, per person and workspace.
-- No row is the default: one day.
CREATE TABLE foundry_agent_thread_settings (
  workspace_id CHAR(26)    NOT NULL,
  user_id      VARCHAR(64) NOT NULL,
  auto_settle  VARCHAR(12) NOT NULL,
  updated_at   DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (workspace_id, user_id),
  CONSTRAINT foundry_thread_autosettle_chk CHECK (auto_settle IN ('off', 'hour', 'day', 'three_days', 'week'))
);

-- +goose Down
DROP TABLE foundry_agent_thread_settings;
DROP TABLE foundry_agent_thread_groups;
ALTER TABLE foundry_agent_threads
  DROP CHECK foundry_thread_settle_chk,
  DROP COLUMN settle_marked_at,
  DROP COLUMN settle_mark,
  DROP COLUMN group_id,
  DROP COLUMN pinned_at;
