-- +goose Up
-- window_start and window_end are the days a windowed connector sync reads
-- (SyncConnectorRequest.window_start and window_end, YYYY-MM-DD); NULL for
-- every other sync. source_scope fingerprints the settings a table's rows
-- were read in full under, for kinds that merge days into it; '' for every
-- other table.
--
-- Rollback: an older binary never reads the columns and runs a queued windowed
-- sync as an ordinary one. The Down is for a local database.
ALTER TABLE connector_syncs
  ADD COLUMN window_start CHAR(10) NULL,
  ADD COLUMN window_end CHAR(10) NULL;
ALTER TABLE connector_tables ADD COLUMN source_scope VARCHAR(64) NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE connector_tables DROP COLUMN source_scope;
ALTER TABLE connector_syncs
  DROP COLUMN window_start,
  DROP COLUMN window_end;
