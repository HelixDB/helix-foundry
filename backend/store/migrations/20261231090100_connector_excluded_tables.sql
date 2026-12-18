-- +goose Up
-- The tables a connector leaves out (model.Connector.ExcludedTables): a JSON
-- array of their names, sorted and distinct, for a kind whose settings don't
-- choose tables. No sync reads or stores them, and each sync first drops
-- what one held. NULL is none, so every existing connector reads as before.
--
-- One nullable column: nothing here changes or deletes a row, and a binary
-- from before names its columns and never reads it.
--
-- Rollback. A rollback restores the binary, not the schema: an older binary
-- syncs every table again, a left-out one included, so before rolling back
-- tell the owners who left tables out, or turn those connectors' syncs off.
-- The Down drops the column.
ALTER TABLE connectors ADD COLUMN excluded_tables JSON NULL;

-- +goose Down
ALTER TABLE connectors DROP COLUMN excluded_tables;
