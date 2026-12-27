-- Local agent credentials are independent of the site's owner token. Keep
-- only their hashes; the token is returned once by the API that creates it.
-- +goose Up
CREATE TABLE foundry_local_service_credentials (
  id            CHAR(26)     NOT NULL PRIMARY KEY,
  workspace_id  CHAR(26)     NOT NULL,
  name          VARCHAR(64)  NOT NULL,
  token_hash    CHAR(64)     NOT NULL,
  token_prefix  VARCHAR(12)  NOT NULL,
  created_by    CHAR(26)     NOT NULL,
  expires_at    DATETIME(6)  NULL,
  created_at    DATETIME(6)  NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  updated_at    DATETIME(6)  NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
  revoked_at    DATETIME(6)  NULL,
  UNIQUE KEY foundry_local_service_credentials_token_uq (token_hash),
  KEY foundry_local_service_credentials_workspace (workspace_id, created_at, id)
);

-- +goose Down
DROP TABLE foundry_local_service_credentials;
