-- +goose Up
-- What a customer's Helix Gateway pushes to a SharePoint Server connection
-- (connector kind sharepoint_server; plans/SHAREPOINT_SERVER_PUSH.md). Every
-- write takes the connection's connectors row lock first (FOR UPDATE), so a
-- seq taken under it is commit order. The sync worker's sweep drops the text
-- a sync has published, the tombstones it has applied, the writes past their
-- 7 days, and everything of a deleted connection.

-- Per connection: seq is the last seq any write took, counting from 1, and
-- audiences the last complete audience snapshot (gateway.Snapshot as JSON,
-- with its generation and when it completed), NULL until one is.
CREATE TABLE foundry_gateway_sources (
  connector_id        CHAR(26)    NOT NULL PRIMARY KEY,
  workspace_id        CHAR(26)    NOT NULL,
  seq                 BIGINT      NOT NULL DEFAULT 0,
  audience_generation BIGINT      NULL,
  audiences           MEDIUMBLOB  NULL,
  audiences_at        DATETIME(6) NULL,
  created_at          DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6)
);

-- The parts of a snapshot still arriving, each its body as the gateway sent
-- it: the last missing part assembles them into foundry_gateway_sources and
-- deletes them, and a part of a newer generation deletes an older one's.
CREATE TABLE foundry_gateway_audience_parts (
  connector_id CHAR(26)    NOT NULL,
  generation   BIGINT      NOT NULL,
  part         SMALLINT    NOT NULL,
  parts        SMALLINT    NOT NULL,
  body         MEDIUMBLOB  NOT NULL,
  created_at   DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (connector_id, generation, part)
);

-- Each external id's latest write: a live document's metadata, the item (the
-- permission scope) it belongs to and the SHA-256 of its text, which stays
-- in text until a sync has published it; or, with deleted_at, a tombstone
-- until a sync has applied it. seq is the write's, unique per connection.
-- ascii_bin: SharePoint's ids are case-sensitive.
CREATE TABLE foundry_gateway_documents (
  connector_id CHAR(26)      NOT NULL,
  external_id  VARCHAR(255)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  seq          BIGINT        NOT NULL,
  version      VARCHAR(128)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  library      VARCHAR(255)  NOT NULL,
  title        VARCHAR(255)  NOT NULL,
  url          VARCHAR(2048) NULL,
  modified_at  DATETIME(6)   NOT NULL,
  item         VARCHAR(255)  CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  sha256       CHAR(64)      CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  text         MEDIUMBLOB    NULL,
  deleted_at   DATETIME(6)   NULL,
  PRIMARY KEY (connector_id, external_id),
  UNIQUE KEY foundry_gateway_documents_seq_uq (connector_id, seq)
);

-- One write's client token for 7 days: the hash of its body and its answer,
-- which a retry with the same token and body is answered again.
CREATE TABLE foundry_gateway_writes (
  connector_id   CHAR(26)    NOT NULL,
  client_token   VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  kind           VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  request_sha256 CHAR(64)    CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  answer         JSON        NOT NULL,
  created_at     DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (connector_id, client_token),
  INDEX foundry_gateway_writes_age_idx (created_at)
);

-- +goose Down
DROP TABLE foundry_gateway_writes;
DROP TABLE foundry_gateway_documents;
DROP TABLE foundry_gateway_audience_parts;
DROP TABLE foundry_gateway_sources;
