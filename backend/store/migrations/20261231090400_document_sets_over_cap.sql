-- +goose Up
-- A full read knows how many document offers it refused at the stream
-- limit. Existing sets have no count to report until their next full read.
-- Deploy before readers. A binary rollback can leave the column in place.
ALTER TABLE foundry_document_sets ADD COLUMN over_cap BIGINT NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE foundry_document_sets DROP COLUMN over_cap;
