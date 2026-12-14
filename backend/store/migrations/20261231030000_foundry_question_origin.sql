-- +goose Up
-- Where each Analyst question was asked (model.FoundryQuestionOrigin), so
-- questions asked on the site can be told from those of an agent on the MCP,
-- Founder's and an automation's:
--   web         a person on Foundry's site (ports.SourceUser);
--   mcp         an agent through the Helix MCP or its HTTP API
--               (ports.SourceMCP);
--   grantee     a caller Foundry admitted by its source grants
--               (ports.SourceGrantee), on whichever of those;
--   founder     a Founder turn a person started, on the site or in Slack;
--   automation  an automation's Founder step;
--   unknown     a question asked before this column, or by no known caller.
-- The API stores the caller's (the first three); Founder's worker marks its
-- own turns' questions as soon as the API has stored them. A local install's
-- owner calls its MCP with the site's token, so reads 'web' there.
--
-- One column with a default and its check: nothing here changes a row's
-- other columns, every question asked before reads 'unknown' (nothing is
-- backfilled), and an older binary neither reads nor writes it (its
-- question queries name their columns, and its inserts take the default).
--
-- Rollback. A deploy request carries schema only and a rollback restores the
-- binary, not the schema, so the column stays, and questions asked meanwhile
-- read 'unknown'. The Down is for a local database.
ALTER TABLE foundry_questions
  ADD COLUMN origin VARCHAR(16) NOT NULL DEFAULT 'unknown' AFTER asked_by_user_id,
  ADD CONSTRAINT foundry_questions_origin_chk
    CHECK (origin IN ('unknown', 'web', 'mcp', 'grantee', 'founder', 'automation'));

-- +goose Down
ALTER TABLE foundry_questions
  DROP CHECK foundry_questions_origin_chk,
  DROP COLUMN origin;
