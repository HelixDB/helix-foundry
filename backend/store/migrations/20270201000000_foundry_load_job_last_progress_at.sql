-- +goose Up
-- last_progress_at is when a job's chunk or document count last changed, so a
-- slow load can be told from a stalled one.
ALTER TABLE foundry_load_jobs ADD COLUMN last_progress_at DATETIME(6) NULL;

-- +goose Down
ALTER TABLE foundry_load_jobs DROP COLUMN last_progress_at;
