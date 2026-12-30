-- +goose Up
-- coverage is what is known of the days a table's snapshot covers, and of the
-- rows its source counts beyond it (model.TableCoverage), with the s3_key of
-- the snapshot it is of; NULL when nothing is known, as for every row written
-- before it.
--
-- Rollback: an older binary never reads the columns. A snapshot it writes
-- leaves the last one's coverage in the row, which a newer one ignores, as
-- its s3_key is another. The Down is for a local database.
ALTER TABLE connector_tables ADD COLUMN coverage JSON NULL;
ALTER TABLE foundry_load_sources ADD COLUMN coverage JSON NULL;

-- +goose Down
ALTER TABLE foundry_load_sources DROP COLUMN coverage;
ALTER TABLE connector_tables DROP COLUMN coverage;
