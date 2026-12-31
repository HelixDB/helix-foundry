-- +goose Up
-- Continuing a failed load.
--
-- A load that failed for a reason that may pass can be continued
-- (RetryFoundryLoad): a new load job writes the same load, reading the
-- snapshots the job that failed pinned, so a load may have several load jobs
-- and only its first carries its id. The CHECK that every load job's id is its
-- load's goes; nothing takes its place, as a CHECK can't read the load's
-- other jobs. Whether a failed job may be continued is a key of its report
-- (continuable), so no column is added.
--
-- A Vitess-based MySQL host may rename CHECK constraints, so it is dropped by
-- its prefix.
--
-- Rollback: an older binary reads a continued load as any and doesn't miss the
-- CHECK. Let live continuing jobs end, or cancel their loads, before going
-- back (backend/README.md, Continuing a load). The Down is for a local
-- database.
SET @drop_load_jobs_load_chk = (
  SELECT COALESCE(
    CONCAT(
      'ALTER TABLE foundry_load_jobs ',
      GROUP_CONCAT(CONCAT('DROP CHECK `', REPLACE(constraint_name, '`', '``'), '`') SEPARATOR ', ')
    ),
    'SELECT 1'
  )
  FROM information_schema.table_constraints
  WHERE constraint_schema = DATABASE()
    AND table_name = 'foundry_load_jobs'
    AND constraint_type = 'CHECK'
    AND constraint_name LIKE 'foundry_load_jobs_load_chk%'
);
PREPARE drop_load_jobs_load_chk FROM @drop_load_jobs_load_chk;
EXECUTE drop_load_jobs_load_chk;
DEALLOCATE PREPARE drop_load_jobs_load_chk;

-- +goose Down
DELETE FROM foundry_load_jobs WHERE kind = 'load' AND load_id <> id;

ALTER TABLE foundry_load_jobs
  ADD CONSTRAINT foundry_load_jobs_load_chk CHECK (kind <> 'load' OR load_id = id);
