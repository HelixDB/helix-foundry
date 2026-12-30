-- +goose Up
-- How far a running sync's attempt is (syncer.progress): NULL until it says,
-- and again whenever an attempt is claimed. It holds counts and a table name
-- only. Older binaries name their columns, so they ignore it.
--
-- Rollback. The column stays, as last_progress_at does.
ALTER TABLE connector_syncs
  ADD COLUMN running_state JSON NULL AFTER last_progress_at;

-- +goose Down
ALTER TABLE connector_syncs
  DROP COLUMN running_state;
