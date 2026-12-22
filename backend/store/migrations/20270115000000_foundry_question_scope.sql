-- +goose Up
-- The scope a question was asked with, as sent: {"auto":{}},
-- {"pick":["billing","core"]} or {"all":{}}. NULL: none was sent, so the
-- worker inherited the thread's. What the Analyst read is the result's
-- scope, not this.
--
-- No CHECK: the Go type (model.QuestionScope) writes and reads it strictly.
-- No index: a thread's scopes are read through foundry_questions_thread_idx.
-- Nothing older reads it, and nothing is backfilled: a question from before
-- sent none. Rollback: a deploy request carries schema only, so the column
-- stays; an older binary ignores it. The Down is for a local database.
ALTER TABLE foundry_questions ADD COLUMN scope JSON NULL AFTER as_of;

-- +goose Down
-- Drops what each question was asked with; results keep what they read.
ALTER TABLE foundry_questions DROP COLUMN scope;
