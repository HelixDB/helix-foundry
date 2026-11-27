-- +goose Up
-- A detector finding keeps the identities of the signals it rests on, so its
-- hysteresis (Opens/Keeps) and re-check find it without fingerprinting the
-- whole catalogue; and an open lead is found by its subject's entity id, whose
-- hash (subject_hash) is of its identity when its goal's criteria name one.
ALTER TABLE foundry_findings
  ADD COLUMN identities JSON NULL,
  ADD INDEX foundry_findings_subject_id_idx (ontology_id, subject_type(64), subject_id(190));

-- +goose Down
ALTER TABLE foundry_findings
  DROP INDEX foundry_findings_subject_id_idx,
  DROP COLUMN identities;
