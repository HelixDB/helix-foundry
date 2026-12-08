-- +goose Up
-- An ontology version may declare subgraphs: `[subgraphs.<name>]` tables in
-- its ontology.toml, and a `subgraph` key on each type, relation, rule and
-- constraint (engine contract 4.40.0). A version that only gives a version's
-- items their subgraphs (a split) differs from it in membership alone, so the
-- current load is read at it without being written again.
--
-- foundry_load_moves is one row per load that is read at another version than
-- the one the graph records it under. Making a split current, or its parent
-- current again, moves foundry_loads.version_id (and the version_id of the
-- load's queued and running foundry_load_jobs) in one transaction and writes
-- nothing to the graph: the graph's load marker keeps the label of the version
-- the load was written at, marker_version_id, which is what every engine call
-- for the load sends. At most one row a load, and a row exists exactly while
-- the load's version is not its marker's: it is deleted when the load moves
-- back to the marker's version, when the engine moves the marker (a heal
-- move in place) and when the load is deleted.
--
-- foundry_ontology_versions.subgraphs is the list a version declares, written
-- once with the version and never updated: NULL when it declares none, else
-- a JSON array in name order, [{"name": "billing", "description": "…",
-- "types": 3}], so a version's answer and its lists say its subgraphs without
-- reading its definition. No stored version declares one, so nothing is
-- backfilled.
--
-- No older binary reads either. Rollback. A deploy request carries schema
-- only and a rollback restores the binary, not the schema, so the table and
-- the column stay. An older binary sends the wrong label for a moved load,
-- and an older engine cannot parse a split file, so going back below this
-- migration's binary is safe only while this returns no row:
--
--   SELECT l.id FROM foundry_loads l JOIN foundry_ontology_versions v ON v.id = l.version_id
--   WHERE v.subgraphs IS NOT NULL AND l.status <> 'deleted'
--   UNION ALL SELECT load_id FROM foundry_load_moves;
--
-- To clear it, for each ontology: make the unsplit version current (the load
-- moves back and its row goes), or delete the load. The Down is for a local
-- database.
CREATE TABLE foundry_load_moves (
  load_id            CHAR(26)    NOT NULL,
  workspace_id       CHAR(26)    NOT NULL,
  ontology_id        CHAR(26)    NOT NULL,
  marker_version_id  CHAR(26)    NOT NULL,
  moved_by_user_id   CHAR(26)    NULL,
  moved_at           DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (load_id),
  INDEX foundry_load_moves_ontology_idx (ontology_id)
);

ALTER TABLE foundry_ontology_versions ADD COLUMN subgraphs JSON NULL;

-- +goose Down
ALTER TABLE foundry_ontology_versions DROP COLUMN subgraphs;
DROP TABLE foundry_load_moves;
