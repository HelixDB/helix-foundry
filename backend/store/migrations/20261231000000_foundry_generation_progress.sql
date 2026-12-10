-- +goose Up
-- A generation's progress, and the session state of a turn that stopped
-- short (model.OntologyGenerationProgress):
--   progress    JSON the worker rewrites every few seconds while a turn runs
--               and once more at each attempt's end: the turn's phase, its
--               steps and spend against the generation's caps, its time
--               against the turn's, the tables it read, how many times the
--               generation continued. It stays once the generation ends.
--               $.resume is set exactly while turn_state holds a turn that
--               stopped short: the draft revision to continue from and what
--               the turns before spent.
--   turn_state  now also held by a generation queued to continue a turn
--               that stopped at its time or step cap, ran out of context or
--               met a passing model failure, and by a succeeded generation
--               whose draft stopped early (budget_exhausted), so a later
--               generation can continue it. The latter is dropped when the
--               ontology queues another draft or is deleted.
--
-- One nullable column, and the asked check widened so a state may come
-- with $.resume in place of questions: nothing here changes or deletes a
-- row.
--
-- Deploy. A worker that writes a state without questions needs this
-- migration first; an older API ignores the column.
--
-- Rollback. A rollback restores the binary, not the schema. An older binary
-- would claim a generation queued to continue (queued, turn_state, no
-- questions) and start it afresh, and never drops the state a stopped-early
-- draft keeps. Before rolling back, drop both:
--   UPDATE foundry_ontology_generations SET turn_state=NULL WHERE questions IS NULL AND turn_state IS NOT NULL;
-- The Down does that.
ALTER TABLE foundry_ontology_generations ADD COLUMN progress JSON NULL;

-- A Vitess-based MySQL host names a CHECK by its first 38 characters and a
-- hash, so the old one is dropped by that prefix.
SET @drop_generation_asked_chk = (
  SELECT COALESCE(
    CONCAT(
      'ALTER TABLE foundry_ontology_generations ',
      GROUP_CONCAT(CONCAT('DROP CHECK `', REPLACE(constraint_name, '`', '``'), '`') SEPARATOR ', ')
    ),
    'SELECT 1'
  )
  FROM information_schema.table_constraints
  WHERE constraint_schema = DATABASE()
    AND table_name = 'foundry_ontology_generations'
    AND constraint_type = 'CHECK'
    AND constraint_name LIKE 'foundry_ontology_generations_asked_ch%'
);
PREPARE drop_generation_asked_chk FROM @drop_generation_asked_chk;
EXECUTE drop_generation_asked_chk;
DEALLOCATE PREPARE drop_generation_asked_chk;

-- A state comes with questions (needs_input, or answered) or with
-- $.resume (a turn to continue). The rest is 20261130100000's check.
ALTER TABLE foundry_ontology_generations
  ADD CONSTRAINT foundry_ontology_generations_asked_chk CHECK (
    (draft_rev IS NULL) = (questions IS NULL) AND (questions IS NULL) = (asked_at IS NULL)
    AND (turn_state IS NULL OR questions IS NOT NULL OR JSON_EXTRACT(progress, '$.resume') IS NOT NULL)
    AND (answers IS NULL OR questions IS NOT NULL)
    AND (status <> 'needs_input' OR (turn_state IS NOT NULL AND answers IS NULL))
    AND (status NOT IN ('queued', 'running') OR answers IS NULL OR turn_state IS NOT NULL)
    AND (rounds > 0) = (questions IS NOT NULL)
  );

-- +goose Down
UPDATE foundry_ontology_generations SET turn_state=NULL WHERE questions IS NULL AND turn_state IS NOT NULL;

SET @drop_generation_asked_chk = (
  SELECT COALESCE(
    CONCAT(
      'ALTER TABLE foundry_ontology_generations ',
      GROUP_CONCAT(CONCAT('DROP CHECK `', REPLACE(constraint_name, '`', '``'), '`') SEPARATOR ', ')
    ),
    'SELECT 1'
  )
  FROM information_schema.table_constraints
  WHERE constraint_schema = DATABASE()
    AND table_name = 'foundry_ontology_generations'
    AND constraint_type = 'CHECK'
    AND constraint_name LIKE 'foundry_ontology_generations_asked_ch%'
);
PREPARE drop_generation_asked_chk FROM @drop_generation_asked_chk;
EXECUTE drop_generation_asked_chk;
DEALLOCATE PREPARE drop_generation_asked_chk;

ALTER TABLE foundry_ontology_generations
  ADD CONSTRAINT foundry_ontology_generations_asked_chk CHECK (
    (draft_rev IS NULL) = (questions IS NULL) AND (questions IS NULL) = (asked_at IS NULL)
    AND (turn_state IS NULL OR questions IS NOT NULL)
    AND (answers IS NULL OR questions IS NOT NULL)
    AND (status <> 'needs_input' OR (turn_state IS NOT NULL AND answers IS NULL))
    AND (status NOT IN ('queued', 'running') OR answers IS NULL OR turn_state IS NOT NULL)
    AND (rounds > 0) = (questions IS NOT NULL)
  ),
  DROP COLUMN progress;
