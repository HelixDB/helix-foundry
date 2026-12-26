-- +goose Up
-- Scoped drafting of a split ontology (subgraphs, layer 4).
--
-- foundry_ontology_plans is a subgraph plan: an ordered list of subgraphs,
-- each with its sources (model.DraftPlan, the plan column), proposed by a
-- planning generation or written by a person, then confirmed and run one
-- plan step (a scoped generation) at a time. state is proposed, running,
-- holding, done, cancelled or expired, and hold_reason review, failed,
-- capped, exports_wanted, ceiling, driver_gone, refused, too_large or paused:
-- both are Go enums (model.PlanState, model.HoldReason), so neither has a
-- CHECK a later state would have to rename. live_key is the ontology's id
-- while the plan is proposed, running or holding and NULL after, so an
-- ontology has at most one live plan. revision is the compare-and-set every
-- write of the plan checks.
--
-- foundry_ontology_generations gains plan_id (a plan step's plan; NULL for
-- every other generation, a plan's proposal included), proposal (a planning
-- generation's Plan result, read by GetOntologyGeneration only) and
-- spent_usd_micros (what every attempt of the generation spent, added at
-- each attempt's end; 0 for a generation from before it).
--
-- foundry_ontology_subgraph_reviews is a person's verification of a subgraph,
-- by the digest of what it holds (the engine's DraftView subgraphs digest,
-- which leaves the name out, so a rename keeps it): one row per ontology and
-- digest, name_at the name it had then.
--
-- foundry_company_research.kind gains 'plan_advice', whose domain is ''. A
-- Vitess-based MySQL host (PlanetScale) names a CHECK by its first 38
-- characters and a hash, so the kind CHECK is dropped by its own prefix
-- only ('foundry_company_research_kind%': the table's other CHECKs share the
-- shorter prefix), then added back with the new kind.
--
-- Nothing older reads the tables or the columns, and nothing is backfilled.
-- Rollback: a deploy request carries schema only, so the tables and columns
-- stay; before going back to an older binary, end what it would run as a
-- whole redraft:
--
--   UPDATE foundry_ontology_plans SET state='cancelled', live_key=NULL WHERE live_key IS NOT NULL;
--   UPDATE foundry_ontology_generations SET status='failed', active_key=NULL, error='rolled back'
--    WHERE status IN ('queued','running','needs_input')
--      AND (plan_id IS NOT NULL OR JSON_EXTRACT(input,'$.propose') IS NOT NULL);
--
-- An older binary's research and goal checks count plan_advice rows too,
-- which only makes them stricter. The Down is for a local database.
CREATE TABLE foundry_ontology_plans (
  id                        CHAR(26)      NOT NULL PRIMARY KEY,
  workspace_id              CHAR(26)      NOT NULL,
  ontology_id               CHAR(26)      NOT NULL,
  state                     VARCHAR(16)   NOT NULL,
  live_key                  CHAR(26)      NULL,
  revision                  INT           NOT NULL DEFAULT 0,
  plan                      JSON          NOT NULL,
  base_version_id           CHAR(26)      NULL,
  proposed_by_generation_id CHAR(26)      NULL,
  review_after_first        BOOLEAN       NOT NULL DEFAULT TRUE,
  acknowledged              JSON          NULL,
  pause_requested           BOOLEAN       NOT NULL DEFAULT FALSE,
  max_usd_micros            BIGINT        NULL,
  load_when_done            BOOLEAN       NOT NULL DEFAULT FALSE,
  hold_reason               VARCHAR(24)   NULL,
  hold_entry                INT           NULL,
  hold_detail               VARCHAR(1024) NULL,
  estimate                  JSON          NULL,
  driver_user_id            CHAR(26)      NULL,
  created_by_user_id        CHAR(26)      NOT NULL,
  confirmed_at              DATETIME(6)   NULL,
  expires_at                DATETIME(6)   NULL,
  created_at                DATETIME(6)   NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  updated_at                DATETIME(6)   NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
  UNIQUE KEY foundry_ontology_plans_live (live_key),
  KEY foundry_ontology_plans_ontology (ontology_id, created_at),
  KEY foundry_ontology_plans_state (state, updated_at),
  KEY foundry_ontology_plans_proposal (proposed_by_generation_id)
);

ALTER TABLE foundry_ontology_generations
  ADD COLUMN plan_id CHAR(26) NULL,
  ADD COLUMN proposal JSON NULL,
  ADD COLUMN spent_usd_micros BIGINT NOT NULL DEFAULT 0,
  ADD KEY foundry_ontology_generations_plan (plan_id, created_at);

CREATE TABLE foundry_ontology_subgraph_reviews (
  ontology_id         CHAR(26)    NOT NULL,
  digest              VARCHAR(80) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  workspace_id        CHAR(26)    NOT NULL,
  name_at             VARCHAR(64) NOT NULL,
  version_id          CHAR(26)    NOT NULL,
  verified_by_user_id CHAR(26)    NOT NULL,
  verified_at         DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (ontology_id, digest),
  KEY foundry_ontology_subgraph_reviews_name (ontology_id, name_at, verified_at)
);

SET @drop_company_research_kind_chk = (
  SELECT COALESCE(
    CONCAT(
      'ALTER TABLE foundry_company_research ',
      GROUP_CONCAT(CONCAT('DROP CHECK `', REPLACE(constraint_name, '`', '``'), '`') SEPARATOR ', ')
    ),
    'SELECT 1'
  )
  FROM information_schema.table_constraints
  WHERE constraint_schema = DATABASE()
    AND table_name = 'foundry_company_research'
    AND constraint_type = 'CHECK'
    AND constraint_name LIKE 'foundry_company_research_kind%'
);
PREPARE drop_company_research_kind_chk FROM @drop_company_research_kind_chk;
EXECUTE drop_company_research_kind_chk;
DEALLOCATE PREPARE drop_company_research_kind_chk;
ALTER TABLE foundry_company_research
  ADD CONSTRAINT foundry_company_research_kind_chk CHECK (kind IN ('research', 'goal', 'plan_advice'));

-- +goose Down
-- Development only: advice's rows go, so the old CHECK holds again.
DELETE FROM foundry_company_research WHERE kind = 'plan_advice';
SET @drop_company_research_kind_chk = (
  SELECT COALESCE(
    CONCAT(
      'ALTER TABLE foundry_company_research ',
      GROUP_CONCAT(CONCAT('DROP CHECK `', REPLACE(constraint_name, '`', '``'), '`') SEPARATOR ', ')
    ),
    'SELECT 1'
  )
  FROM information_schema.table_constraints
  WHERE constraint_schema = DATABASE()
    AND table_name = 'foundry_company_research'
    AND constraint_type = 'CHECK'
    AND constraint_name LIKE 'foundry_company_research_kind%'
);
PREPARE drop_company_research_kind_chk FROM @drop_company_research_kind_chk;
EXECUTE drop_company_research_kind_chk;
DEALLOCATE PREPARE drop_company_research_kind_chk;
ALTER TABLE foundry_company_research
  ADD CONSTRAINT foundry_company_research_kind_chk CHECK (kind IN ('research', 'goal'));
DROP TABLE foundry_ontology_subgraph_reviews;
ALTER TABLE foundry_ontology_generations
  DROP KEY foundry_ontology_generations_plan,
  DROP COLUMN spent_usd_micros,
  DROP COLUMN proposal,
  DROP COLUMN plan_id;
DROP TABLE foundry_ontology_plans;
