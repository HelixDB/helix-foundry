-- +goose Up
-- Founder's queued messages: a person's message sent on Foundry's site while
-- its thread has a live turn, or an action running, is kept as a 'held' turn
-- instead of refused, and the oldest becomes queued once the thread is free.
-- A held turn has no finished_at, and isn't live: live_thread, and so the
-- one-live-turn key, stays as it was. Only a message waits held.
--
-- A held turn takes its place in the thread (created_at) when it is queued,
-- so the hour's message limit counts sent_at, when it was sent, which
-- nothing changes: every turn's is its created_at here.
--
-- A Vitess-based MySQL host (PlanetScale) names a CHECK by its first 38
-- characters and a hash, and renames one when its table is altered online,
-- so the two checks this widens are dropped by the prefixes they keep,
-- whatever the host named them, and added again.
SET @drop_agent_turn_status_chks = (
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
    AND (constraint_name LIKE 'foundry_agent_turns_status_ch%' OR constraint_name LIKE 'foundry_agent_turns_finished_ch%')
);
PREPARE drop_agent_turn_status_chks FROM @drop_agent_turn_status_chks;
EXECUTE drop_agent_turn_status_chks;
DEALLOCATE PREPARE drop_agent_turn_status_chks;

ALTER TABLE foundry_agent_turns
  ADD COLUMN sent_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  ADD INDEX foundry_agent_turns_sent_idx (workspace_id, user_id, sent_at),
  DROP INDEX foundry_agent_turns_hour_idx,
  ADD CONSTRAINT foundry_agent_turns_status_chk
    CHECK (status IN ('held', 'queued', 'running', 'done', 'failed', 'cancelled') AND (status <> 'held' OR kind = 'message')),
  ADD CONSTRAINT foundry_agent_turns_finished_chk
    CHECK ((status IN ('held', 'queued', 'running')) = (finished_at IS NULL));

UPDATE foundry_agent_turns SET sent_at=created_at;

-- +goose Down
-- A held turn is cancelled first: the narrow checks refuse it.
UPDATE foundry_agent_turns SET status='cancelled', finished_at=NOW(6) WHERE status='held';

SET @drop_agent_turn_status_chks = (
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
    AND (constraint_name LIKE 'foundry_agent_turns_status_ch%' OR constraint_name LIKE 'foundry_agent_turns_finished_ch%')
);
PREPARE drop_agent_turn_status_chks FROM @drop_agent_turn_status_chks;
EXECUTE drop_agent_turn_status_chks;
DEALLOCATE PREPARE drop_agent_turn_status_chks;

ALTER TABLE foundry_agent_turns
  ADD INDEX foundry_agent_turns_hour_idx (workspace_id, user_id, created_at),
  DROP INDEX foundry_agent_turns_sent_idx,
  DROP COLUMN sent_at,
  ADD CONSTRAINT foundry_agent_turns_status_chk CHECK (status IN ('queued', 'running', 'done', 'failed', 'cancelled')),
  ADD CONSTRAINT foundry_agent_turns_finished_chk CHECK ((status IN ('queued', 'running')) = (finished_at IS NULL));
