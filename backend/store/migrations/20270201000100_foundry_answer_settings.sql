-- +goose Up
-- How a workspace's answers read, as its owners and admins set it: the
-- language and length the ontology agent writes answers in, a one-line note
-- of the workspace's own on their style, and whether agents' answer cards
-- draw compactly. No row is the default: answers read as they always have,
-- and the ask worker sends the agent no style. A new table: nothing
-- existing changes, and a binary from before never reads it.
CREATE TABLE foundry_answer_settings (
  workspace_id       CHAR(26)     NOT NULL PRIMARY KEY,
  -- A BCP 47 tag, canonical; '' writes in the question's own language.
  language           VARCHAR(35)  NOT NULL DEFAULT '',
  -- short, standard or detailed.
  answer_length      VARCHAR(16)  NOT NULL DEFAULT 'standard',
  -- One trimmed line of at most 300 characters; '' is none.
  instruction        VARCHAR(300) NOT NULL DEFAULT '',
  compact_widgets    BOOLEAN      NOT NULL DEFAULT FALSE,
  updated_by_user_id VARCHAR(64)  NOT NULL,
  updated_at         DATETIME(6)  NOT NULL DEFAULT CURRENT_TIMESTAMP(6)
);

-- +goose Down
DROP TABLE foundry_answer_settings;
