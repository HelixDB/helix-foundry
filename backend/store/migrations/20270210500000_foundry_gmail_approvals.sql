-- +goose Up
-- The questions Google asks a person before it lets one of their messages be
-- read, while they wait for an answer. They may name a sender or a subject, so
-- each is sealed under the connectors' keyring, context
-- "gmail-approval:<turn_id>" (model.GmailApprovalContext), and goes as soon as
-- it is answered, passed by or expired.
--
-- turn_id is the turn that asked. choices are the person's, [{id, value}],
-- from Send until the worker takes the row; expires_at is a day after Google
-- asked, or minutes after Send.
--
-- Rollback. A rollback restores the binary, not the schema, so this stays. A
-- binary before this one refuses to answer a turn that asked this way, and
-- never sweeps these rows: delete them first. The Down is for a local database.
CREATE TABLE foundry_gmail_approvals (
  turn_id    CHAR(26)    NOT NULL PRIMARY KEY,
  sealed     MEDIUMBLOB  NOT NULL,
  key_id     VARCHAR(64) NOT NULL,
  choices    JSON        NULL,
  expires_at DATETIME(6) NOT NULL,
  KEY foundry_gmail_approvals_expiry_idx (expires_at)
);

-- +goose Down
DROP TABLE foundry_gmail_approvals;
