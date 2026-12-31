-- +goose Up
-- Founder's live reading of each person's own Gmail (foundry.gmail). Nothing
-- here holds mail: only the sign-in, what started it, and which threads read.
--
-- Rollback. A rollback restores the binary, not the schema, so these stay. A
-- binary before this one does not know the mark: it would offer a marked
-- thread every tool. Before rolling back past it, delete the marked threads
-- (runbook). The Down is for a local database.

-- A person's Google sign-in in a workspace. token_sealed is the refresh token
-- under the connectors' keyring, context "gmail-user:<id>"
-- (model.GmailTokenContext). ended_at is when Google refused it: the token is
-- cleared then, and the row goes 7 days later unless they sign in again.
CREATE TABLE foundry_gmail_accounts (
  id           CHAR(26)        NOT NULL PRIMARY KEY,
  workspace_id CHAR(26)        NOT NULL,
  user_id      VARCHAR(64)     NOT NULL,
  google_sub   VARCHAR(255)    CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  address      VARCHAR(320)    NOT NULL,
  token_sealed VARBINARY(1024) NULL,
  key_id       VARCHAR(64)     NULL,
  connected_at DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  ended_at     DATETIME(6)     NULL,
  UNIQUE KEY foundry_gmail_accounts_user_uq (workspace_id, user_id),
  KEY foundry_gmail_accounts_sub_idx (google_sub),
  KEY foundry_gmail_accounts_ended_idx (ended_at)
);

CREATE TABLE foundry_gmail_states (
  state_hash    CHAR(64)     CHARACTER SET ascii COLLATE ascii_bin NOT NULL PRIMARY KEY,
  workspace_id  CHAR(26)     NOT NULL,
  user_id       VARCHAR(64)  NOT NULL,
  pkce_verifier VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  expires_at    DATETIME(6)  NOT NULL,
  used_at       DATETIME(6)  NULL,
  KEY foundry_gmail_states_expiry_idx (expires_at),
  KEY foundry_gmail_states_workspace_idx (workspace_id)
);

-- The sign-in a thread read mail through, and when it first did. Set, it
-- closes the thread to every other tool. Purging its text clears both.
ALTER TABLE foundry_agent_threads
  ADD COLUMN gmail_account_id CHAR(26) NULL,
  ADD COLUMN gmail_read_at DATETIME(6) NULL,
  ADD KEY foundry_agent_threads_gmail_idx (gmail_account_id);

-- +goose Down
ALTER TABLE foundry_agent_threads
  DROP KEY foundry_agent_threads_gmail_idx, DROP COLUMN gmail_read_at, DROP COLUMN gmail_account_id;
DROP TABLE foundry_gmail_states;
DROP TABLE foundry_gmail_accounts;
