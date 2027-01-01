-- +goose Up
-- The emails Founder drafts for a person, who alone sends them
-- (foundry.gmail.send), while they are drafts. The email is sealed under the
-- connectors' keyring, context "gmail-draft:<id>" (model.GmailDraftContext):
-- its text goes once it is sent, and the row with its chat, its Gmail sign-in,
-- or 30 days after its last change (updated_at).
--
-- turn_id is the turn that last drafted it. revision goes up by one at every
-- change of the email, and when Gmail turns out to add text to it or the draft
-- there is gone, which its person reads before they send. gmail_draft_id is
-- Google's draft of this revision, stored before it is sent, which it can be
-- only once. The question is what Google asks the person before it lets the
-- draft be saved or sent, sealed too, until question_until. refusal is why the
-- last Send sent nothing.
--
-- Rollback. A rollback restores the binary, not the schema, so these stay. A
-- binary before this one never erases these rows, with a chat, a sign-in or
-- time: delete them first. This one's sweep erases those whose chat or sign-in
-- went meanwhile. The Down is for a local database.
CREATE TABLE foundry_gmail_drafts (
  id               CHAR(26)     NOT NULL PRIMARY KEY,
  workspace_id     CHAR(26)     NOT NULL,
  thread_id        CHAR(26)     NOT NULL,
  turn_id          CHAR(26)     NOT NULL,
  user_id          VARCHAR(64)  NOT NULL,
  gmail_account_id CHAR(26)     NOT NULL,
  status           VARCHAR(16)  NOT NULL,
  revision         INT UNSIGNED NOT NULL,
  sealed           MEDIUMBLOB   NOT NULL,
  key_id           VARCHAR(64)  NOT NULL,
  gmail_draft_id   VARCHAR(64)  CHARACTER SET ascii COLLATE ascii_bin NULL,
  question_sealed  MEDIUMBLOB   NULL,
  question_key_id  VARCHAR(64)  NULL,
  question_until   DATETIME(6)  NULL,
  refusal          VARCHAR(32)  NULL,
  sending_at       DATETIME(6)  NULL,
  updated_at       DATETIME(6)  NOT NULL,
  KEY foundry_gmail_drafts_thread_idx (thread_id),
  KEY foundry_gmail_drafts_account_idx (gmail_account_id),
  KEY foundry_gmail_drafts_workspace_idx (workspace_id),
  KEY foundry_gmail_drafts_updated_idx (updated_at)
);

-- Whether Google let Foundry save drafts and send as the person: a sign-in
-- made to read alone doesn't. A binary before this one signs a person in again
-- to read alone and leaves it as it was; a Send asks Google what the token may
-- do and puts it right.
ALTER TABLE foundry_gmail_accounts ADD COLUMN sends BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE foundry_gmail_accounts DROP COLUMN sends;
DROP TABLE foundry_gmail_drafts;
