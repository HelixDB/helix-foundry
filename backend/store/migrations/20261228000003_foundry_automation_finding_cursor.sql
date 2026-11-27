-- +goose Up
-- The finding_opened trigger's cursor is (first_seen_at, fingerprint) of the
-- findings of its ontology: a fingerprint is 64 characters, and a cursor's id
-- held 26 (a ULID). The widening rewrites the table once; it is small (a
-- workspace has a few dozen workflows) and changes no value.
ALTER TABLE foundry_automations MODIFY cursor_id VARCHAR(64) NOT NULL DEFAULT '';

-- +goose Down
-- A finding_opened trigger's cursor names a fingerprint, which no longer fits:
-- it starts again from its time, and its next look re-finds what came after.
UPDATE foundry_automations SET cursor_id = '' WHERE CHAR_LENGTH(cursor_id) > 26;
ALTER TABLE foundry_automations MODIFY cursor_id VARCHAR(26) NOT NULL DEFAULT '';
