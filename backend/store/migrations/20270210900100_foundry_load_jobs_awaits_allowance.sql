-- +goose Up
-- awaits_allowance is a graph job the workspace's AI allowance stopped, not a
-- cap of its own: its load goes on by itself once there is more. Queueing what
-- goes on from it clears it, and so does finding nothing of it left to do.
--
-- The index finds the few jobs that wait. A binary before this one never
-- reads either, and a rollback restores the binary, not the schema.
ALTER TABLE foundry_load_jobs
  ADD COLUMN awaits_allowance BOOLEAN NOT NULL DEFAULT FALSE,
  ADD INDEX foundry_load_jobs_allowance_idx (awaits_allowance, ontology_id);

-- +goose Down
ALTER TABLE foundry_load_jobs
  DROP INDEX foundry_load_jobs_allowance_idx,
  DROP COLUMN awaits_allowance;
