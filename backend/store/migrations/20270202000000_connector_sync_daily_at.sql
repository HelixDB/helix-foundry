-- +goose Up
-- sync_daily_at is the owner's daily sync time, "HH:MM Area/City"; NULL when
-- the connector syncs on an interval or by hand.
ALTER TABLE connectors ADD COLUMN sync_daily_at VARCHAR(80) NULL;

-- +goose Down
ALTER TABLE connectors DROP COLUMN sync_daily_at;
