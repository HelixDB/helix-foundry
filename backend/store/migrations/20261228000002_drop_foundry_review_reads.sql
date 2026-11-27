-- +goose Up
-- foundry_review_reads (migration 20261218000000) held each database's next
-- read slot for the review indexer and its advice, so replicas read a database
-- at most once a gap. Their reads are background work now: hosted, the
-- gateway's background class paces them; locally, the process's pacer does.
-- Nothing reads the table, and it holds only slots that lapse within seconds.
DROP TABLE foundry_review_reads;

-- +goose Down
CREATE TABLE foundry_review_reads (
  tenant_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL PRIMARY KEY,
  next_at   DATETIME(6) NOT NULL
);
