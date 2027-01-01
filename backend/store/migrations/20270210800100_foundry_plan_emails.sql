-- +goose Up
-- The emails about a workspace's trial: trial_launch, that it will have one;
-- trial_ending, days before it ends; and trial_ended. The host queues each for
-- the workspace's owner with a subject_id new for each trial it tells of, so
-- it goes once a trial. Only the kind CHECK of foundry_notifications is
-- widened: no row changes, and none is written here.
--
-- A Vitess-based MySQL host may rename CHECK constraints, so the old one is
-- dropped by its prefix.
--
-- Rollback. A rollback restores the binary, not the schema: an older binary's
-- notify worker skips an email of a kind it doesn't know, saying so. The Down
-- is for a local database.
SET @drop_notifications_kind_chk = (
  SELECT COALESCE(
    CONCAT(
      'ALTER TABLE foundry_notifications ',
      GROUP_CONCAT(CONCAT('DROP CHECK `', REPLACE(constraint_name, '`', '``'), '`') SEPARATOR ', ')
    ),
    'SELECT 1'
  )
  FROM information_schema.table_constraints
  WHERE constraint_schema = DATABASE()
    AND table_name = 'foundry_notifications'
    AND constraint_type = 'CHECK'
    AND constraint_name LIKE 'foundry_notifications_kind_chk%'
);
PREPARE drop_notifications_kind_chk FROM @drop_notifications_kind_chk;
EXECUTE drop_notifications_kind_chk;
DEALLOCATE PREPARE drop_notifications_kind_chk;

ALTER TABLE foundry_notifications
  ADD CONSTRAINT foundry_notifications_kind_chk CHECK (
    kind IN ('ontology_ready', 'sample_follow_up', 'ontology_questions', 'automation_run', 'automation_paused',
             'trial_launch', 'trial_ending', 'trial_ended')
  );

-- +goose Down
DELETE FROM foundry_notifications WHERE kind IN ('trial_launch', 'trial_ending', 'trial_ended');

SET @drop_notifications_kind_chk = (
  SELECT COALESCE(
    CONCAT(
      'ALTER TABLE foundry_notifications ',
      GROUP_CONCAT(CONCAT('DROP CHECK `', REPLACE(constraint_name, '`', '``'), '`') SEPARATOR ', ')
    ),
    'SELECT 1'
  )
  FROM information_schema.table_constraints
  WHERE constraint_schema = DATABASE()
    AND table_name = 'foundry_notifications'
    AND constraint_type = 'CHECK'
    AND constraint_name LIKE 'foundry_notifications_kind_chk%'
);
PREPARE drop_notifications_kind_chk FROM @drop_notifications_kind_chk;
EXECUTE drop_notifications_kind_chk;
DEALLOCATE PREPARE drop_notifications_kind_chk;

ALTER TABLE foundry_notifications
  ADD CONSTRAINT foundry_notifications_kind_chk CHECK (
    kind IN ('ontology_ready', 'sample_follow_up', 'ontology_questions', 'automation_run', 'automation_paused')
  );
