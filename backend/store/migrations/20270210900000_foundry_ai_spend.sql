-- +goose Up
-- What workspaces' AI work costs: a row for each attempt that calls a model,
-- saying which workspace it was for, what kind of work (work: model.AIWork),
-- the question, turn, job or generation it paid for (subject_id) and whose
-- model key paid (payer: model.AIPayer).
--
-- usd_micros is what the attempt has spent, as it last reported, and only
-- grows. hold_micros is what it counts for at least while it runs, until
-- hold_until, which each report moves on: an attempt whose process died stops
-- counting by itself. It is 0 once the attempt is over, and always for a key
-- that isn't Helix's, which nothing counts.
--
-- open_subject makes an attempt that holds something the only one of its
-- subject and kind of work. Rows outlive what they paid for.
--
-- work and payer have no CHECK, so a later kind of work needs no migration.
--
-- Rollback. A rollback restores the binary, not the schema, so this stays: a
-- binary before this one never reads it. The Down is for a local database.
CREATE TABLE foundry_ai_spend (
  id           CHAR(26)     NOT NULL PRIMARY KEY,
  workspace_id CHAR(26)     NOT NULL,
  work         VARCHAR(24)  NOT NULL,
  subject_id   CHAR(26)     NOT NULL,
  payer        VARCHAR(16)  NOT NULL,
  hold_micros  BIGINT       NOT NULL,
  hold_until   DATETIME(6)  NOT NULL,
  usd_micros   BIGINT       NOT NULL DEFAULT 0,
  started_at   DATETIME(6)  NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  open_subject CHAR(26) AS (IF(hold_micros > 0, subject_id, NULL)) STORED,
  UNIQUE KEY foundry_ai_spend_open_uq (open_subject, work),
  INDEX foundry_ai_spend_period_idx (workspace_id, payer, started_at, work, hold_until, hold_micros, usd_micros),
  INDEX foundry_ai_spend_subject_idx (subject_id),
  CONSTRAINT foundry_ai_spend_micros_chk CHECK (hold_micros >= 0 AND usd_micros >= 0)
);

-- +goose Down
DROP TABLE foundry_ai_spend;
