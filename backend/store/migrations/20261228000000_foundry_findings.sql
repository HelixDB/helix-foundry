-- +goose Up
-- Decision discovery (backend/findings, store/foundry_findings*.go): what the
-- findings worker measures of an ontology's current load in the background and
-- the insights, changes, decisions, leads and emerging patterns it publishes
-- from it, ranked against the ontology's goals. Every table is per ontology and
-- is deleted with it, and by the enrichment purge (measures, findings,
-- candidates, series and hypotheses).
--
-- foundry_finding_owed is one row per ontology owing a run: due_at, the reason
-- (full > manual > hunt > recheck, the widest owed), a lease while a worker has
-- claimed it, the cursor an incomplete run resumes from, and `held` while an
-- enrichment purge blocks claiming. foundry_finding_runs is each run (the
-- newest 50 kept): at most one running per ontology and per workspace
-- (active_key), its load,
-- the load's rev (the newest graph job that wrote it), counts, coverage and
-- spend. foundry_finding_measures keeps each measure key's current answer and
-- the previous one, on another load state, for the change detectors' baseline
-- (answers at most 8 KiB). foundry_findings is one row per finding by its
-- fingerprint, with the status columns pinned by CHECKs to its lifecycle
-- (findings.Next); its proof is apart (foundry_finding_proofs), none once it is
-- dismissed, and a dismissed lead keeps only subject_hash, not its subject key.
-- foundry_finding_candidates are a run's candidates and why they were
-- rejected, deleted with the run. foundry_goals are a person's metric and hunt
-- goals. foundry_finding_series is a measure's history, packed (16-byte
-- points, 278 at most). foundry_finding_hypotheses is the notebook.
-- foundry_findings_settings are a workspace's switches and monthly cap;
-- foundry_finding_spend the month's spend by component, reserved before each
-- model call and settled after; foundry_finding_visibility a partial grantee's
-- open counts, valid while run_id is the ontology's last published run.
-- foundry_finding_calls is a short ledger of the calls a person makes that are
-- limited by their rate (a hunt draft, a re-check, Hunt now, a run asked for),
-- counted in a window under the workspace's settings row and pruned after two
-- days.
--
-- foundry_load_jobs gains unchecked_types: the types the engine reported it
-- could not check (a job's result, created.unchecked.by_type).
--
-- foundry_automations' trigger and cursor checks widen to the finding_opened
-- trigger. A Vitess-based MySQL host (PlanetScale) names a CHECK by its first
-- 38 characters and a hash, so each check is dropped by its prefix, whatever
-- the host named it, in one prepared ALTER, and added again wide. That step
-- changes no row and can be run again.
SET @drop_automation_kind_chks = (
  SELECT COALESCE(
    CONCAT(
      'ALTER TABLE foundry_automations ',
      GROUP_CONCAT(CONCAT('DROP CHECK `', REPLACE(constraint_name, '`', '``'), '`') SEPARATOR ', ')
    ),
    'SELECT 1'
  )
  FROM information_schema.table_constraints
  WHERE constraint_schema = DATABASE()
    AND table_name = 'foundry_automations'
    AND constraint_type = 'CHECK'
    AND (constraint_name LIKE 'foundry_automations_trigger_ch%' OR constraint_name LIKE 'foundry_automations_cursor_ch%')
);
PREPARE drop_automation_kind_chks FROM @drop_automation_kind_chks;
EXECUTE drop_automation_kind_chks;
DEALLOCATE PREPARE drop_automation_kind_chks;

ALTER TABLE foundry_automations
  ADD CONSTRAINT foundry_automations_trigger_chk CHECK (
    trigger_kind IN ('schedule', 'sync_finished', 'load_ready', 'document_arrived', 'generation_finished', 'reviews_waiting', 'finding_opened', 'manual') AND
    (trigger_target IS NULL) = (trigger_kind IN ('schedule', 'manual'))
  ),
  ADD CONSTRAINT foundry_automations_cursor_chk CHECK (
    (cursor_at IS NOT NULL) = (status = 'active' AND trigger_kind IN ('sync_finished', 'load_ready', 'document_arrived', 'generation_finished', 'reviews_waiting', 'finding_opened'))
  );

ALTER TABLE foundry_load_jobs
  ADD COLUMN unchecked_types JSON NULL,
  ADD CONSTRAINT foundry_load_jobs_unchecked_chk CHECK (unchecked_types IS NULL OR JSON_TYPE(unchecked_types) = 'ARRAY');

CREATE TABLE foundry_finding_owed (
  ontology_id  CHAR(26)    NOT NULL PRIMARY KEY,
  workspace_id CHAR(26)    NOT NULL,
  reason       VARCHAR(8)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  due_at       DATETIME(6) NOT NULL,
  held         VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NULL,
  lease_owner  VARCHAR(64) NULL,
  lease_until  DATETIME(6) NULL,
  `cursor`     VARCHAR(255) NULL,
  -- What was owed while a worker held the lease: the owed run once it ends.
  next_reason  VARCHAR(8)  CHARACTER SET ascii COLLATE ascii_bin NULL,
  next_due_at  DATETIME(6) NULL,
  viewed_at    DATETIME(6) NULL,
  INDEX foundry_finding_owed_due_idx (due_at),
  INDEX foundry_finding_owed_workspace_idx (workspace_id, lease_until),
  CONSTRAINT foundry_finding_owed_chk CHECK (
    reason IN ('full', 'recheck', 'manual', 'hunt') AND
    (held IS NULL OR held = 'enrichment_purge') AND
    (lease_owner IS NULL) = (lease_until IS NULL) AND
    (next_reason IS NULL) = (next_due_at IS NULL) AND
    (next_reason IS NULL OR next_reason IN ('full', 'recheck', 'manual', 'hunt'))
  )
);

CREATE TABLE foundry_finding_runs (
  id             CHAR(26)     NOT NULL PRIMARY KEY,
  workspace_id   CHAR(26)     NOT NULL,
  ontology_id    CHAR(26)     NOT NULL,
  load_id        CHAR(26)     NOT NULL,
  load_rev       BIGINT UNSIGNED NOT NULL,
  version_id     CHAR(26)     NOT NULL,
  asked_on       DATE         NOT NULL,
  reason         VARCHAR(8)   CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  status         VARCHAR(10)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  agent          VARCHAR(8)   CHARACTER SET ascii COLLATE ascii_bin NULL,
  agent_reason   VARCHAR(64)  NULL,
  -- 1 while running, NULL after.
  active_key     TINYINT      NULL,
  lease_owner    VARCHAR(64)  NULL,
  lease_until    DATETIME(6)  NULL,
  counts         JSON         NULL,
  coverage       JSON         NULL,
  helix_requests INT UNSIGNED NOT NULL DEFAULT 0,
  usd_micros     BIGINT       NOT NULL DEFAULT 0,
  error          VARCHAR(512) NULL,
  started_at     DATETIME(6)  NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  finished_at    DATETIME(6)  NULL,
  UNIQUE KEY foundry_finding_runs_active_uq (ontology_id, active_key),
  INDEX foundry_finding_runs_ontology_idx (ontology_id, started_at, id),
  UNIQUE KEY foundry_finding_runs_workspace_uq (workspace_id, active_key),
  CONSTRAINT foundry_finding_runs_chk CHECK (
    reason IN ('full', 'recheck', 'manual', 'hunt') AND
    status IN ('running', 'published', 'incomplete', 'paused', 'deferred', 'failed', 'stale') AND
    (agent IS NULL OR agent IN ('ran', 'skipped', 'paused')) AND
    (agent_reason IS NULL OR agent IS NOT NULL) AND
    (status = 'running') = (active_key IS NOT NULL) AND
    (status = 'running') = (lease_owner IS NOT NULL) AND
    (lease_owner IS NULL) = (lease_until IS NULL) AND
    (status = 'running') = (finished_at IS NULL)
  )
);

CREATE TABLE foundry_finding_measures (
  ontology_id     CHAR(26)     NOT NULL,
  measure_key     CHAR(64)     CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  key_text        VARCHAR(255) NOT NULL,
  identity        VARCHAR(255) NOT NULL,
  family          VARCHAR(16)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  read_json       JSON         NOT NULL,
  answer_json     JSON         NULL,
  answer_hash     CHAR(64)     CHARACTER SET ascii COLLATE ascii_bin NULL,
  failure         VARCHAR(32)  CHARACTER SET ascii COLLATE ascii_bin NULL,
  unfilled        BOOL         NOT NULL DEFAULT FALSE,
  time_dependent  BOOL         NOT NULL DEFAULT FALSE,
  requests        INT UNSIGNED NOT NULL DEFAULT 0,
  basis           CHAR(64)     CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  load_id         CHAR(26)     NOT NULL,
  load_rev        BIGINT UNSIGNED NOT NULL,
  version_id      CHAR(26)     NOT NULL,
  asked_on        DATE         NOT NULL,
  measured_at     DATETIME(6)  NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  prev_read_json      JSON        NULL,
  prev_answer_json    JSON        NULL,
  prev_answer_hash    CHAR(64)    CHARACTER SET ascii COLLATE ascii_bin NULL,
  prev_unfilled       BOOL        NULL,
  prev_time_dependent BOOL        NULL,
  prev_basis          CHAR(64)    CHARACTER SET ascii COLLATE ascii_bin NULL,
  prev_load_id        CHAR(26)    NULL,
  prev_load_rev       BIGINT UNSIGNED NULL,
  prev_version_id     CHAR(26)    NULL,
  prev_asked_on       DATE        NULL,
  prev_measured_at    DATETIME(6) NULL,
  PRIMARY KEY (ontology_id, measure_key),
  CONSTRAINT foundry_finding_measures_chk CHECK (
    (answer_json IS NULL) <> (failure IS NULL) AND
    (answer_json IS NULL) = (answer_hash IS NULL) AND
    (failure IS NULL OR (failure <> '' AND NOT unfilled)) AND
    (answer_json IS NULL OR LENGTH(answer_json) <= 8192) AND
    LENGTH(read_json) <= 16384
  ),
  CONSTRAINT foundry_finding_measures_prev_chk CHECK (
    (prev_read_json IS NULL) = (prev_load_id IS NULL) AND
    (prev_answer_json IS NULL) = (prev_load_id IS NULL) AND
    (prev_answer_hash IS NULL) = (prev_load_id IS NULL) AND
    (prev_unfilled IS NULL) = (prev_load_id IS NULL) AND
    (prev_time_dependent IS NULL) = (prev_load_id IS NULL) AND
    (prev_basis IS NULL) = (prev_load_id IS NULL) AND
    (prev_load_rev IS NULL) = (prev_load_id IS NULL) AND
    (prev_version_id IS NULL) = (prev_load_id IS NULL) AND
    (prev_asked_on IS NULL) = (prev_load_id IS NULL) AND
    (prev_measured_at IS NULL) = (prev_load_id IS NULL) AND
    (prev_answer_json IS NULL OR LENGTH(prev_answer_json) <= 8192) AND
    (prev_read_json IS NULL OR LENGTH(prev_read_json) <= 16384)
  )
);

CREATE TABLE foundry_findings (
  ontology_id             CHAR(26)    NOT NULL,
  fingerprint             CHAR(64)    CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  workspace_id            CHAR(26)    NOT NULL,
  kind                    VARCHAR(8)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  family                  VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  tab                     VARCHAR(10) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  origin                  VARCHAR(8)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  challenge               VARCHAR(12) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  status                  VARCHAR(12) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  was_status              VARCHAR(12) CHARACTER SET ascii COLLATE ascii_bin NULL,
  stale_reason            VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NULL,
  stale_detail            JSON        NULL,
  stale_at                DATETIME(6) NULL,
  decided_by              CHAR(26)    NULL,
  decided_at              DATETIME(6) NULL,
  accepted_option         VARCHAR(32) NULL,
  accepted_proof_hash     CHAR(64)    CHARACTER SET ascii COLLATE ascii_bin NULL,
  magnitude_at_dismissal  DOUBLE      NULL,
  targets_at_dismissal    JSON        NULL,
  score                   DOUBLE      NOT NULL,
  relevance               DOUBLE      NOT NULL,
  magnitude               DOUBLE      NOT NULL,
  confidence              DOUBLE      NOT NULL,
  novelty                 DOUBLE      NOT NULL,
  template                VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  text_json               JSON        NOT NULL,
  body_json               JSON        NOT NULL,
  targets_json            JSON        NOT NULL,
  context_json            JSON        NOT NULL,
  read_keys               JSON        NOT NULL,
  quoted_docs             JSON        NOT NULL,
  goal_id                 CHAR(26)    NULL,
  subject_hash            BINARY(32)  NULL,
  subject_type            VARCHAR(255) NULL,
  subject_id              VARCHAR(512) NULL,
  -- The identities of the signals a detector finding rests on, so its
  -- hysteresis (Opens/Keeps) and re-check find it without fingerprinting the
  -- whole catalogue.
  identities              JSON        NULL,
  criteria_rev            INT UNSIGNED NULL,
  rank_value              DOUBLE      NULL,
  dismiss_reason          VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NULL,
  success_on_at_dismissal DATE        NULL,
  first_run_id            CHAR(26)    NOT NULL,
  last_run_id             CHAR(26)    NOT NULL,
  last_load_id            CHAR(26)    NOT NULL,
  first_seen_at           DATETIME(6) NOT NULL,
  last_seen_at            DATETIME(6) NOT NULL,
  last_measured_at        DATETIME(6) NOT NULL,
  last_checked_at         DATETIME(6) NOT NULL,
  check_failures          TINYINT UNSIGNED NOT NULL DEFAULT 0,
  PRIMARY KEY (ontology_id, fingerprint),
  INDEX foundry_findings_list_idx (ontology_id, status, score DESC, fingerprint),
  INDEX foundry_findings_goal_idx (ontology_id, goal_id, status, score DESC, fingerprint),
  INDEX foundry_findings_subject_idx (ontology_id, subject_hash),
  -- An open lead is found by its subject's entity id as well as by subject_hash.
  INDEX foundry_findings_subject_id_idx (ontology_id, subject_type(64), subject_id(190)),
  INDEX foundry_findings_first_seen_idx (ontology_id, first_seen_at, fingerprint),
  INDEX foundry_findings_stale_idx (status, stale_at),
  CONSTRAINT foundry_findings_enum_chk CHECK (
    kind IN ('insight', 'change', 'decision', 'lead', 'emerging') AND
    family IN ('volume', 'breaks', 'mix', 'trend', 'freshness', 'coverage', 'flags', 'concentration', 'outlier', 'cycle_time',
               'segment_trend', 'hub', 'source_gap', 'goal_progress', 'long_trend', 'cohort', 'hunt') AND
    tab IN ('decisions', 'health', 'leads') AND
    origin IN ('detector', 'agent', 'seeded') AND
    challenge IN ('none', 'survived', 'unchallenged', 'challenged') AND
    status IN ('new', 'acknowledged', 'accepted', 'dismissed', 'stale')
  ),
  CONSTRAINT foundry_findings_status_chk CHECK (
    (status = 'accepted') <= (kind = 'decision') AND
    (status = 'stale') = (was_status IS NOT NULL) AND
    (status = 'stale') = (stale_reason IS NOT NULL) AND
    (status = 'stale') = (stale_at IS NOT NULL) AND
    (stale_detail IS NULL OR status = 'stale') AND
    (was_status IS NULL OR was_status IN ('new', 'acknowledged', 'accepted')) AND
    (decided_by IS NULL) = (decided_at IS NULL) AND
    (decided_by IS NOT NULL) = (COALESCE(was_status, status) IN ('acknowledged', 'accepted', 'dismissed')) AND
    (accepted_option IS NOT NULL) = (COALESCE(was_status, status) = 'accepted') AND
    (accepted_option IS NULL) = (accepted_proof_hash IS NULL) AND
    (magnitude_at_dismissal IS NULL) = (targets_at_dismissal IS NULL) AND
    (magnitude_at_dismissal IS NULL OR (status = 'dismissed' AND kind <> 'lead'))
  ),
  CONSTRAINT foundry_findings_lead_chk CHECK (
    (kind = 'lead') = (subject_hash IS NOT NULL) AND
    (kind = 'lead') = (subject_type IS NOT NULL) AND
    (kind = 'lead') = (criteria_rev IS NOT NULL) AND
    (kind = 'lead') <= (goal_id IS NOT NULL) AND
    (rank_value IS NULL OR kind = 'lead') AND
    (subject_id IS NOT NULL) = (kind = 'lead' AND status <> 'dismissed') AND
    (dismiss_reason IS NOT NULL) = (kind = 'lead' AND status = 'dismissed') AND
    (dismiss_reason IS NULL OR dismiss_reason IN ('not_a_fit', 'already_handled', 'wrong_match')) AND
    (success_on_at_dismissal IS NULL OR (kind = 'lead' AND status = 'dismissed'))
  ),
  CONSTRAINT foundry_findings_size_chk CHECK (
    LENGTH(text_json) <= 4096 AND LENGTH(body_json) <= 16384 AND LENGTH(context_json) <= 65536
  )
);

CREATE TABLE foundry_finding_proofs (
  ontology_id CHAR(26)  NOT NULL,
  fingerprint CHAR(64)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  proof_json  MEDIUMTEXT NOT NULL,
  proof_hash  CHAR(64)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  asked_on    DATE      NOT NULL,
  -- When the answers were stripped (30 days after its finding went stale).
  expired_at  DATETIME(6) NULL,
  PRIMARY KEY (ontology_id, fingerprint),
  CONSTRAINT foundry_finding_proofs_chk CHECK (LENGTH(proof_json) <= 262144)
);

CREATE TABLE foundry_finding_candidates (
  run_id         CHAR(26)     NOT NULL,
  seq            INT UNSIGNED NOT NULL,
  ontology_id    CHAR(26)     NOT NULL,
  lens           VARCHAR(64)  NOT NULL,
  verdict        VARCHAR(8)   CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  reason         VARCHAR(32)  NULL,
  candidate_json JSON         NOT NULL,
  usd_micros     BIGINT       NOT NULL DEFAULT 0,
  prompt_version VARCHAR(32)  NULL,
  model          VARCHAR(64)  NULL,
  PRIMARY KEY (run_id, seq),
  INDEX foundry_finding_candidates_ontology_idx (ontology_id),
  CONSTRAINT foundry_finding_candidates_chk CHECK (
    verdict IN ('verified', 'rejected', 'refuted', 'excluded') AND LENGTH(candidate_json) <= 16384
  )
);

CREATE TABLE foundry_goals (
  id               CHAR(26)      NOT NULL PRIMARY KEY,
  workspace_id     CHAR(26)      NOT NULL,
  ontology_id      CHAR(26)      NOT NULL,
  text             VARCHAR(1000) NOT NULL,
  -- NULL: unmeasured, a goal of words alone.
  kind             VARCHAR(6)    CHARACTER SET ascii COLLATE ascii_bin NULL,
  metric_json      JSON          NULL,
  metric_pointer   VARCHAR(256)  NULL,
  target_value     DECIMAL(20,6) NULL,
  target_direction VARCHAR(8)    CHARACTER SET ascii COLLATE ascii_bin NULL,
  target_by        DATE          NULL,
  criteria_json    JSON          NULL,
  criteria_rev     INT UNSIGNED  NOT NULL DEFAULT 0,
  hunt_due_at      DATETIME(6)   NULL,
  h1_due_at        DATETIME(6)   NULL,
  hunt_mark        JSON          NULL,
  hunt_cursor      JSON          NULL,
  last_hunt_run_id CHAR(26)      NULL,
  last_hunt        JSON          NULL,
  variants_json    JSON          NULL,
  dismiss_seq      BIGINT UNSIGNED NOT NULL DEFAULT 0,
  status           VARCHAR(8)    CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'active',
  created_by       CHAR(26)      NULL,
  created_at       DATETIME(6)   NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  updated_at       DATETIME(6)   NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
  INDEX foundry_goals_hunt_idx (ontology_id, hunt_due_at),
  INDEX foundry_goals_workspace_idx (workspace_id, status, kind),
  CONSTRAINT foundry_goals_chk CHECK (
    (kind IS NULL OR kind IN ('metric', 'hunt')) AND
    status IN ('active', 'archived') AND
    CHAR_LENGTH(TRIM(text)) > 0 AND
    (kind <=> 'metric') = (metric_json IS NOT NULL) AND
    (kind <=> 'metric') = (metric_pointer IS NOT NULL) AND
    (kind <=> 'hunt') = (criteria_json IS NOT NULL) AND
    (kind <=> 'hunt') = (criteria_rev > 0) AND
    (target_value IS NULL) = (target_direction IS NULL) AND
    (target_value IS NOT NULL OR target_by IS NULL) AND
    (target_value IS NULL OR kind <=> 'metric') AND
    (target_direction IS NULL OR target_direction IN ('increase', 'decrease', 'hold')) AND
    (kind <=> 'hunt' OR (hunt_due_at IS NULL AND h1_due_at IS NULL AND hunt_mark IS NULL AND hunt_cursor IS NULL AND
      last_hunt_run_id IS NULL AND last_hunt IS NULL AND variants_json IS NULL AND dismiss_seq = 0)) AND
    (status = 'active' OR (hunt_due_at IS NULL AND h1_due_at IS NULL)) AND
    (criteria_json IS NULL OR LENGTH(criteria_json) <= 32768) AND
    (variants_json IS NULL OR LENGTH(variants_json) <= 32768)
  )
);

CREATE TABLE foundry_finding_series (
  ontology_id    CHAR(26)     NOT NULL,
  series_id      CHAR(64)     CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  workspace_id   CHAR(26)     NOT NULL,
  identity       VARCHAR(255) NOT NULL,
  point          VARCHAR(64)  NOT NULL,
  family         VARCHAR(16)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  unit           VARCHAR(16)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  basis          CHAR(64)     CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  points         VARBINARY(4449) NOT NULL,
  last_load_id   CHAR(26)     NOT NULL,
  last_load_rev  BIGINT UNSIGNED NOT NULL,
  last_point_on  DATE         NOT NULL,
  reset_at       DATE         NULL,
  unplanned_since DATE        NULL,
  -- Which series an ontology at its cap keeps first: 0 a goal metric, 1 a key
  -- behind an open finding, 2 a hunt series, 3 breaks, flags and coverage, 4 the rest.
  keep_rank      TINYINT UNSIGNED NOT NULL DEFAULT 4,
  PRIMARY KEY (ontology_id, series_id),
  INDEX foundry_finding_series_unplanned_idx (ontology_id, unplanned_since),
  CONSTRAINT foundry_finding_series_chk CHECK (LENGTH(points) % 16 = 1 AND LENGTH(points) <= 4449 AND keep_rank <= 4)
);

CREATE TABLE foundry_finding_hypotheses (
  ontology_id         CHAR(26)    NOT NULL,
  fingerprint         CHAR(64)    CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  workspace_id        CHAR(26)    NOT NULL,
  goal_id             CHAR(26)    NULL,
  origin              VARCHAR(8)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  lens                VARCHAR(32) NULL,
  test_kind           VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  test_json           JSON        NOT NULL,
  series_id           CHAR(64)    CHARACTER SET ascii COLLATE ascii_bin NULL,
  state               VARCHAR(10) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  drop_reason         VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NULL,
  registered_at       DATETIME(6) NOT NULL,
  registered_point    DATE        NOT NULL,
  registered_load_id  CHAR(26)    NOT NULL,
  registered_load_rev BIGINT UNSIGNED NOT NULL,
  quoted_docs         JSON        NOT NULL,
  evals               JSON        NOT NULL,
  score               DOUBLE      NOT NULL DEFAULT 0,
  last_eval_at        DATETIME(6) NULL,
  promoted_at         DATETIME(6) NULL,
  dismissed_magnitude DOUBLE      NULL,
  -- When it was dropped or dismissed.
  ended_at            DATETIME(6) NULL,
  PRIMARY KEY (ontology_id, fingerprint),
  INDEX foundry_finding_hypotheses_state_idx (ontology_id, state, last_eval_at),
  CONSTRAINT foundry_finding_hypotheses_chk CHECK (
    origin IN ('detector', 'lens', 'hunter') AND
    (origin = 'lens') = (lens IS NOT NULL) AND
    (origin <> 'hunter' OR goal_id IS NOT NULL) AND
    test_kind IN ('series_trend', 'series_shift', 'watch') AND
    (test_kind = 'watch') = (series_id IS NULL) AND
    state IN ('watching', 'emerging', 'dropped', 'dismissed') AND
    (state = 'dropped') = (drop_reason IS NOT NULL) AND
    (drop_reason IS NULL OR drop_reason IN ('failed', 'futile', 'expired', 'faded', 'series_reset', 'schema_gone', 'source_gone',
      'unreadable', 'goal_archived', 'crowded_out', 'rejected')) AND
    (state <> 'watching' OR promoted_at IS NULL) AND
    (state NOT IN ('emerging', 'dismissed') OR promoted_at IS NOT NULL) AND
    (state = 'dismissed') = (dismissed_magnitude IS NOT NULL) AND
    (state IN ('dropped', 'dismissed')) = (ended_at IS NOT NULL) AND
    LENGTH(test_json) <= 16384 AND LENGTH(evals) <= 32768
  )
);

CREATE TABLE foundry_findings_settings (
  workspace_id       CHAR(26)    NOT NULL PRIMARY KEY,
  enabled            BOOL        NOT NULL DEFAULT TRUE,
  agent_enabled      BOOL        NOT NULL DEFAULT FALSE,
  -- NULL: the host's default (hosted $20, local $10).
  monthly_usd_micros BIGINT      NULL,
  muted_families     JSON        NULL,
  updated_by         CHAR(26)    NULL,
  updated_at         DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
  CONSTRAINT foundry_findings_settings_chk CHECK (
    (monthly_usd_micros IS NULL OR monthly_usd_micros >= 0) AND
    (muted_families IS NULL OR JSON_TYPE(muted_families) = 'ARRAY')
  )
);

CREATE TABLE foundry_finding_spend (
  workspace_id        CHAR(26)    NOT NULL,
  month               CHAR(7)     CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  ontology_id         CHAR(26)    NOT NULL,
  component           VARCHAR(5)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  settled_usd_micros  BIGINT      NOT NULL DEFAULT 0,
  reserved_usd_micros BIGINT      NOT NULL DEFAULT 0,
  PRIMARY KEY (workspace_id, month, ontology_id, component),
  CONSTRAINT foundry_finding_spend_chk CHECK (
    component IN ('swarm', 'hunt', 'draft') AND settled_usd_micros >= 0 AND reserved_usd_micros >= 0 AND
    month REGEXP '^[0-9]{4}-(0[1-9]|1[0-2])$'
  )
);

CREATE TABLE foundry_finding_visibility (
  ontology_id     CHAR(26)    NOT NULL,
  visibility_hash CHAR(64)    CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  workspace_id    CHAR(26)    NOT NULL,
  run_id          CHAR(26)    NOT NULL,
  counts          JSON        NOT NULL,
  created_at      DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (ontology_id, visibility_hash),
  INDEX foundry_finding_visibility_age_idx (ontology_id, created_at)
);

CREATE TABLE foundry_finding_calls (
  id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  workspace_id CHAR(26)    NOT NULL,
  ontology_id  CHAR(26)    NOT NULL,
  kind         VARCHAR(8)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  user_id      CHAR(26)    NOT NULL,
  -- What the limit counts per: a finding's fingerprint for a check, a goal's
  -- id for Hunt now, empty otherwise.
  subject      CHAR(64)    CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  at           DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  INDEX foundry_finding_calls_window_idx (workspace_id, at),
  INDEX foundry_finding_calls_ontology_idx (ontology_id),
  CONSTRAINT foundry_finding_calls_chk CHECK (
    kind IN ('draft', 'check', 'discover', 'run') AND user_id <> '' AND
    (kind = 'check' OR kind = 'discover') = (subject <> '')
  )
);

-- +goose Down
-- The wide automation checks are harmless to an older binary, which never
-- writes the kind, and Up's drop by prefix can be run again, so they stay.
DROP TABLE foundry_finding_calls;
DROP TABLE foundry_finding_visibility;
DROP TABLE foundry_finding_spend;
DROP TABLE foundry_findings_settings;
DROP TABLE foundry_finding_hypotheses;
DROP TABLE foundry_finding_series;
DROP TABLE foundry_goals;
DROP TABLE foundry_finding_candidates;
DROP TABLE foundry_finding_proofs;
DROP TABLE foundry_findings;
DROP TABLE foundry_finding_measures;
DROP TABLE foundry_finding_runs;
DROP TABLE foundry_finding_owed;

-- A Vitess-based MySQL host (PlanetScale) names a CHECK by its first 38
-- characters and a hash, so the column's is dropped by its prefix.
SET @drop_load_jobs_unchecked_chk = (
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
    AND constraint_name LIKE 'foundry_load_jobs_unchecked%'
);
PREPARE drop_load_jobs_unchecked_chk FROM @drop_load_jobs_unchecked_chk;
EXECUTE drop_load_jobs_unchecked_chk;
DEALLOCATE PREPARE drop_load_jobs_unchecked_chk;
ALTER TABLE foundry_load_jobs DROP COLUMN unchecked_types;
