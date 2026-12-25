-- +goose Up
-- The days a windowed connector sync reads (SyncConnectorRequest.window_start
-- and window_end, YYYY-MM-DD); NULL for every other sync.
--
-- Rollback: an older binary never reads the columns and runs a queued windowed
-- sync as an ordinary one. The Down is for a local database.
ALTER TABLE connector_syncs
  ADD COLUMN window_start CHAR(10) NULL,
  ADD COLUMN window_end CHAR(10) NULL;

-- +goose Down
ALTER TABLE connector_syncs
  DROP COLUMN window_start,
  DROP COLUMN window_end;
