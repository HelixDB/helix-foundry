-- +goose Up
-- Founder's live Slack search as each person (foundry.slack.user_search): a
-- workspace member signs in to the install's Slack app with user scopes only,
-- and Founder searches Slack with that person's own user token in their own
-- threads. Slack's terms forbid keeping what the search returns, so nothing
-- here holds a result: only the token, what started a turn, and which threads
-- searched.
--
-- Rollback. A deploy request carries schema only and a rollback restores the
-- binary, not the schema, so the table and the columns stay. The rollback
-- floor never reads them: it offers no search, and its install states are
-- all installs, which the default says. The Down is for a local database.

-- A person's Slack user token for an install, sealed with the connectors'
-- keyring under "slack-user:<install>:<Slack user>"
-- (model.SlackUserTokenContext), never the bare install id the bot token's
-- seal uses. One per Slack user and one per Foundry user of an install; the
-- store keeps it only while that Slack user's full link names that Foundry
-- user. slack_name is the Slack user's name as users.info said it at the
-- sign-in, which Foundry shows them. scopes are the user scopes Slack
-- granted, comma-separated as oauth.v2.access names them: a person may
-- decline some.
CREATE TABLE foundry_slack_user_tokens (
  install_id    CHAR(26)       NOT NULL,
  slack_user_id VARCHAR(32)    CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  user_id       VARCHAR(64)    NOT NULL,
  slack_name    VARCHAR(255)   NOT NULL,
  token_sealed  VARBINARY(512) NOT NULL,
  key_id        VARCHAR(64)    NOT NULL,
  scopes        VARCHAR(1024)  NOT NULL,
  created_at    DATETIME(6)    NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  updated_at    DATETIME(6)    NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (install_id, slack_user_id),
  UNIQUE KEY foundry_slack_user_tokens_user_uq (install_id, user_id)
);

-- What an OAuth state starts: 'install' (the app's install, every state from
-- before) or 'connect' (a person's own sign-in for search). Each flow's
-- finish spends only its own. No CHECK: the store parses it and refuses any
-- other value.
ALTER TABLE foundry_slack_install_states
  ADD COLUMN purpose VARCHAR(8) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'install';

-- Who in Slack started a turn, and whether only they read it (a direct
-- message with the bot, or its agent view; never a channel thread, where its
-- answer posts to the channel): written when the turn is created and copied
-- to its continuations, so a tool reads them from the turn alone. NULL for a
-- turn not started in Slack.
ALTER TABLE foundry_agent_turns
  ADD COLUMN slack_user_id VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NULL AFTER read_only,
  ADD COLUMN slack_private BOOL NOT NULL DEFAULT FALSE AFTER slack_user_id;

-- A thread a turn of which searched Slack as its person: what reads other
-- people's threads leaves it out.
ALTER TABLE foundry_agent_threads ADD COLUMN slack_searched BOOL NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE foundry_agent_threads DROP COLUMN slack_searched;
ALTER TABLE foundry_agent_turns DROP COLUMN slack_private, DROP COLUMN slack_user_id;
-- A connect state can't be read as an install's: it is deleted first.
DELETE FROM foundry_slack_install_states WHERE purpose <> 'install';
ALTER TABLE foundry_slack_install_states DROP COLUMN purpose;
DROP TABLE foundry_slack_user_tokens;
