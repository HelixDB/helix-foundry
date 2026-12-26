-- +goose Up
-- source_scope fingerprints the settings a table's rows were read in full
-- under, for kinds that merge days into it; '' for every other table.
ALTER TABLE connector_tables ADD COLUMN source_scope VARCHAR(64) NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE connector_tables DROP COLUMN source_scope;
