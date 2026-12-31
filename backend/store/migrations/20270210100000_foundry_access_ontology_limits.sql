-- +goose Up
-- foundry_access_ontology_limits limits a principal on source grants
-- (package access) to some ontologies: of those its grants give, it reads the
-- ontologies ontology_ids names alone. No row limits nothing. An ontology
-- deleted since stays in ontology_ids, so a limit whose ontologies are all
-- gone, or that names none, gives none. A team has none: its members are
-- limited each as themselves. narrowed_at is when the limit last took an
-- ontology away: a Founder conversation begun before it may hold what the
-- limit now leaves out, so it is the principal's no more.
--
-- foundry_access_sync_status_on is the Sync status permission: a row lets a
-- service credential list the connectors its grants hold in full and read
-- their syncs, and change nothing. It is off for every other principal.
--
-- Rollback: an older binary reads neither table, so a limited principal
-- reads every ontology its grants give again: revoke the keys and take the
-- grants away first. The Down is for a local database.
CREATE TABLE foundry_access_ontology_limits (
  workspace_id       CHAR(26)    NOT NULL,
  principal_kind     VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  principal_id       CHAR(26)    NOT NULL,
  ontology_ids       JSON        NOT NULL,
  narrowed_at        DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  created_by_user_id CHAR(26)    NULL,
  created_at         DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (workspace_id, principal_kind, principal_id),
  CONSTRAINT foundry_access_ontology_limits_principal_chk CHECK (principal_kind IN ('user', 'service_credential') AND principal_id <> '')
);
CREATE TABLE foundry_access_sync_status_on (
  workspace_id       CHAR(26)    NOT NULL,
  principal_kind     VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  principal_id       CHAR(26)    NOT NULL,
  created_by_user_id CHAR(26)    NULL,
  created_at         DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (workspace_id, principal_kind, principal_id),
  CONSTRAINT foundry_access_sync_status_on_principal_chk CHECK (principal_kind = 'service_credential' AND principal_id <> '')
);

-- +goose Down
DROP TABLE foundry_access_sync_status_on;
DROP TABLE foundry_access_ontology_limits;
