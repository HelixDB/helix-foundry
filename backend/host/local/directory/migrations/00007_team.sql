-- A team install (local.team.enabled): the people who sign in with the
-- customer's identity provider, their sessions, and roles given to an email
-- before its person first signs in. A standalone install's owner row keeps
-- issuer and subject NULL and is never read as a team member.
-- +goose Up
ALTER TABLE users
  ADD COLUMN issuer     VARCHAR(512) NULL,
  ADD COLUMN subject    VARCHAR(255) NULL,
  ADD COLUMN role       VARCHAR(16)  NOT NULL DEFAULT 'member',
  ADD COLUMN removed_at DATETIME(6)  NULL,
  ADD UNIQUE KEY uq_users_identity (issuer, subject);

-- A session is its token's SHA-256; the token is handed out once, at sign-in.
CREATE TABLE foundry_local_sessions (
  token_hash   CHAR(64)    NOT NULL PRIMARY KEY,
  user_id      CHAR(26)    NOT NULL,
  created_at   DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  last_seen_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  expires_at   DATETIME(6) NOT NULL,
  KEY foundry_local_sessions_user (user_id)
);

-- A role given to an email; its person gets it at their first sign-in, and
-- the row goes. One per email: inviting again changes its role.
CREATE TABLE foundry_local_invitations (
  id         CHAR(26)     NOT NULL PRIMARY KEY,
  email      VARCHAR(320) NOT NULL,
  role       VARCHAR(16)  NOT NULL,
  created_by CHAR(26)     NOT NULL,
  created_at DATETIME(6)  NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  updated_at DATETIME(6)  NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
  UNIQUE KEY uq_foundry_local_invitations_email (email)
);

-- +goose Down
DROP TABLE foundry_local_invitations;
DROP TABLE foundry_local_sessions;
ALTER TABLE users
  DROP KEY uq_users_identity,
  DROP COLUMN removed_at,
  DROP COLUMN role,
  DROP COLUMN subject,
  DROP COLUMN issuer;
