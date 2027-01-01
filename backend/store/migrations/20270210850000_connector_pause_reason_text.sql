-- +goose Up
-- Why a connector's automatic syncs stopped is its failed sync's error, which
-- connector_syncs keeps as TEXT: a sync whose reason ran past 255 characters
-- could not end, and the connector paused for another reason in its place.
ALTER TABLE connectors MODIFY COLUMN schedule_paused TEXT NULL;

-- +goose Down
UPDATE connectors SET schedule_paused=LEFT(schedule_paused, 255) WHERE CHAR_LENGTH(schedule_paused) > 255;
ALTER TABLE connectors MODIFY COLUMN schedule_paused VARCHAR(255) NULL;
