-- +goose Up
-- Subgraph grants (access by subgraph, layer 6): an owner or admin gives a
-- principal (a user, a team, or a service credential: an agent's key) one
-- named subgraph of an ontology. Nothing is stored as source grants: read
-- time expands a row into the table and document set targets the subgraph's
-- writers read in the version of the ontology's current load, so it follows
-- the ontology. A row whose ontology has no current load, or whose current
-- load's version has no such subgraph, gives nothing. The name rule
-- (model.ValidSubgraphName) is checked in Go: no REGEXP CHECK on PlanetScale.
--
-- Rollback: an older binary never reads the table, so a principal holding
-- only subgraph grants reads nothing there (it stays restricted, holding no
-- source grant): access narrows, never widens. The table stays; the Down is
-- for a local database.
CREATE TABLE foundry_access_subgraph_grants (
  id                 CHAR(26)    NOT NULL PRIMARY KEY,
  workspace_id       CHAR(26)    NOT NULL,
  principal_kind     VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  principal_id       CHAR(26)    NOT NULL,
  ontology_id        CHAR(26)    NOT NULL,
  subgraph           VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  created_by_user_id CHAR(26)    NULL,
  created_at         DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  UNIQUE KEY foundry_access_subgraph_grants_uq (workspace_id, principal_kind, principal_id, ontology_id, subgraph),
  KEY foundry_access_subgraph_grants_ontology_idx (ontology_id),
  CONSTRAINT foundry_access_subgraph_grants_principal_chk CHECK (principal_kind IN ('user', 'service_credential', 'team') AND principal_id <> ''),
  CONSTRAINT foundry_access_subgraph_grants_subgraph_chk CHECK (subgraph <> '')
);

-- +goose Down
DROP TABLE foundry_access_subgraph_grants;
