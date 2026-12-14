-- +goose Up
-- Founder's model picks: the model a person picked for a turn, by its name
-- as the workspace's setting (or the thread's helper) offered it, and the
-- reasoning effort they picked. NULL is no pick: the setting's ask model, or
-- the helper's default, at the provider's default effort. A continuation (an
-- action's result) copies its action's turn's; an automation's turn picks
-- nothing. The effort is binary, so its check holds its case.
--
-- A Vitess-based MySQL host (PlanetScale) names a CHECK by its first 38
-- characters and a hash, so the check's name is one no other check of the
-- table starts with, and Down drops it by that prefix.
ALTER TABLE foundry_agent_turns
  ADD COLUMN model VARCHAR(128) NULL,
  ADD COLUMN effort VARCHAR(8) CHARACTER SET ascii COLLATE ascii_bin NULL,
  ADD CONSTRAINT foundry_agent_turns_effort_chk CHECK (effort IN ('low', 'medium', 'high'));

-- +goose Down
SET @drop_agent_turn_effort_chk = (
  SELECT COALESCE(
    CONCAT(
      'ALTER TABLE foundry_agent_turns ',
      GROUP_CONCAT(CONCAT('DROP CHECK `', REPLACE(constraint_name, '`', '``'), '`') SEPARATOR ', ')
    ),
    'SELECT 1'
  )
  FROM information_schema.table_constraints
  WHERE constraint_schema = DATABASE()
    AND table_name = 'foundry_agent_turns'
    AND constraint_type = 'CHECK'
    AND constraint_name LIKE 'foundry_agent_turns_effort_ch%'
);
PREPARE drop_agent_turn_effort_chk FROM @drop_agent_turn_effort_chk;
EXECUTE drop_agent_turn_effort_chk;
DEALLOCATE PREPARE drop_agent_turn_effort_chk;

ALTER TABLE foundry_agent_turns
  DROP COLUMN effort,
  DROP COLUMN model;
