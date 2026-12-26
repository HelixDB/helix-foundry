-- +goose Up
-- Reloading one subgraph of a split ontology (subgraphs, layer 5).
--
-- A reload job (kind 'reload') brings subgraphs of an ontology's current load
-- up to date in place: the tables their mappings read at their newest
-- snapshots, every other mapped table at the snapshot the load holds
-- (foundry_load_sources). subgraphs is its selection, a JSON array of 1 to 16
-- names, NULL on every other kind. remap_from_version_id is the load's version
-- when the reload also moves it in place to version_id (engine contract
-- 4.50.0's remap). graph_touched_at is when an attempt of the job first sent
-- the engine an Ingest: a failed reload with it set may have written, so a
-- full refresh follows. Status per subgraph is derived; nothing else is
-- stored. foundry_load_resends gains reason 'remap' (reason has no CHECK).
-- foundry_load_jobs_load_kind_idx finds a load's jobs of a kind, newest last;
-- foundry_load_sources_connector_idx serves the snapshot sweep's exclusion of
-- current loads' pins.
--
-- A Vitess-based MySQL host may rename CHECK constraints, so the old kind
-- CHECK is dropped by its prefix.
--
-- Rollback: an older binary doesn't know kind 'reload'. Before going back,
-- cancel live reloads:
--   UPDATE foundry_load_jobs SET status='cancelled', active_key=NULL, finished_at=NOW(6)
--   WHERE kind='reload' AND status IN ('queued','running');
-- The columns, indexes and CHECKs stay. The Down is for a local database.
SET @drop_load_jobs_kind_chk = (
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
    AND constraint_name LIKE 'foundry_load_jobs_kind_chk%'
);
PREPARE drop_load_jobs_kind_chk FROM @drop_load_jobs_kind_chk;
EXECUTE drop_load_jobs_kind_chk;
DEALLOCATE PREPARE drop_load_jobs_kind_chk;

ALTER TABLE foundry_load_jobs
  ADD CONSTRAINT foundry_load_jobs_kind_chk CHECK (kind IN ('load', 'extract', 'delete', 'apply', 'resend', 'reload')),
  ADD COLUMN subgraphs JSON NULL,
  ADD COLUMN remap_from_version_id CHAR(26) NULL,
  ADD COLUMN graph_touched_at DATETIME(6) NULL,
  ADD CONSTRAINT foundry_load_jobs_reload_chk CHECK (
    (kind = 'reload') = (subgraphs IS NOT NULL)
    AND (subgraphs IS NULL OR (JSON_TYPE(subgraphs) = 'ARRAY' AND JSON_LENGTH(subgraphs) BETWEEN 1 AND 16))
    AND (remap_from_version_id IS NULL OR kind = 'reload'));

CREATE INDEX foundry_load_jobs_load_kind_idx ON foundry_load_jobs (load_id, kind, created_at, id);

CREATE INDEX foundry_load_sources_connector_idx ON foundry_load_sources (connector_id);

-- +goose Down
DELETE FROM foundry_load_jobs WHERE kind = 'reload';

DROP INDEX foundry_load_sources_connector_idx ON foundry_load_sources;

DROP INDEX foundry_load_jobs_load_kind_idx ON foundry_load_jobs;

SET @drop_load_jobs_reload_chks = (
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
    AND (constraint_name LIKE 'foundry_load_jobs_kind_chk%' OR constraint_name LIKE 'foundry_load_jobs_reload_chk%')
);
PREPARE drop_load_jobs_reload_chks FROM @drop_load_jobs_reload_chks;
EXECUTE drop_load_jobs_reload_chks;
DEALLOCATE PREPARE drop_load_jobs_reload_chks;

ALTER TABLE foundry_load_jobs
  DROP COLUMN graph_touched_at,
  DROP COLUMN remap_from_version_id,
  DROP COLUMN subgraphs,
  ADD CONSTRAINT foundry_load_jobs_kind_chk CHECK (kind IN ('load', 'extract', 'delete', 'apply', 'resend'));
