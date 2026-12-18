-- +goose Up
-- When a sync's attempt last read rows from its source (syncer.progress),
-- so a long sync that is reading can be told from one that is stuck:
-- NULL until the attempt reads a row, written at most every 30 seconds
-- while it reads, and NULL again whenever an attempt is claimed or given
-- back to the queue. It holds a time only: no row, cursor or address.
--
-- One nullable column: nothing here changes a row's other columns, and an
-- older binary neither reads nor writes it (its sync queries name their
-- columns), so a sync it claims keeps the value until a newer claim.
--
-- Rollback. A deploy request carries schema only and a rollback restores the
-- binary, not the schema, so the column stays. The Down is for a local
-- database.
ALTER TABLE connector_syncs
  ADD COLUMN last_progress_at DATETIME(6) NULL AFTER finished_at;

-- +goose Down
ALTER TABLE connector_syncs
  DROP COLUMN last_progress_at;
