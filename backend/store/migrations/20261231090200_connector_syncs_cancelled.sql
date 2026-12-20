-- +goose Up
-- A connector sync someone stopped (CancelConnectorSync) ends 'cancelled',
-- beside 'succeeded' and 'failed'. Nothing here changes a row.
--
-- A Vitess-based MySQL host (PlanetScale) names a CHECK by its first 38
-- characters and a hash, and renames one when its table is altered online,
-- so the status check is dropped by the prefix it keeps, whatever the host
-- named it, and added again.
SET @drop_connector_sync_status_chks = (
  SELECT COALESCE(
    CONCAT(
      'ALTER TABLE connector_syncs ',
      GROUP_CONCAT(CONCAT('DROP CHECK `', REPLACE(constraint_name, '`', '``'), '`') SEPARATOR ', ')
    ),
    'SELECT 1'
  )
  FROM information_schema.table_constraints
  WHERE constraint_schema = DATABASE()
    AND table_name = 'connector_syncs'
    AND constraint_type = 'CHECK'
    AND constraint_name LIKE 'connector_syncs_status_ch%'
);
PREPARE drop_connector_sync_status_chks FROM @drop_connector_sync_status_chks;
EXECUTE drop_connector_sync_status_chks;
DEALLOCATE PREPARE drop_connector_sync_status_chks;

ALTER TABLE connector_syncs
  ADD CONSTRAINT connector_syncs_status_chk
    CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'cancelled'));

-- +goose Down
-- A cancelled sync reads as one that failed: the narrow check refuses it.
UPDATE connector_syncs SET status='failed', error='The sync was cancelled.' WHERE status='cancelled';

SET @drop_connector_sync_status_chks = (
  SELECT COALESCE(
    CONCAT(
      'ALTER TABLE connector_syncs ',
      GROUP_CONCAT(CONCAT('DROP CHECK `', REPLACE(constraint_name, '`', '``'), '`') SEPARATOR ', ')
    ),
    'SELECT 1'
  )
  FROM information_schema.table_constraints
  WHERE constraint_schema = DATABASE()
    AND table_name = 'connector_syncs'
    AND constraint_type = 'CHECK'
    AND constraint_name LIKE 'connector_syncs_status_ch%'
);
PREPARE drop_connector_sync_status_chks FROM @drop_connector_sync_status_chks;
EXECUTE drop_connector_sync_status_chks;
DEALLOCATE PREPARE drop_connector_sync_status_chks;

ALTER TABLE connector_syncs
  ADD CONSTRAINT connector_syncs_status_chk CHECK (status IN ('queued', 'running', 'succeeded', 'failed'));
