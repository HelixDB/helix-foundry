package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// ListFoundryAllowanceWaits pages the live ontologies holding a load the
// workspace's AI allowance stopped (model.FoundryGraphJob.AwaitsAllowance)
// while no job of the ontology is live: those QueueFoundryAllowanceWake may
// go on with. None of a workspace that may start no work
// (Workspaces.Stopped). Ordered by id, after afterID.
func (s *mysqlDB) ListFoundryAllowanceWaits(ctx context.Context, afterID string, limit int) ([]*model.FoundryOntology, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryOntologyColumns+` FROM foundry_ontologies
WHERE deleted_at IS NULL AND id > ? AND NOT `+s.workspaces.Stopped("foundry_ontologies.workspace_id")+`
  AND id IN (SELECT w.ontology_id FROM foundry_load_jobs w WHERE w.awaits_allowance=TRUE)
  AND NOT EXISTS (SELECT 1 FROM foundry_load_jobs j WHERE j.ontology_id=foundry_ontologies.id AND j.active_key IS NOT NULL)
ORDER BY id LIMIT ?`, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("list ontologies waiting for the AI allowance: %w", err)
	}
	return scanAll(rows, scanFoundryOntology)
}

// QueueFoundryAllowanceWake goes on with the newest load of the ontology the
// workspace's AI allowance stopped that still has something to do, and
// reports whether it did. The caller has checked there is AI to spend again.
// Under the ontology's lock, with no job live, it queues a job, with jobID,
// for whoever the stopped one was for:
//   - an extract of the current load's documents that wait, a stopped
//     apply's or subgraph reload's among them;
//   - for a partial load that isn't current, a load job that writes on
//     (writeOnFoundryLoad), so a load someone started while another serves
//     becomes current at its end, as it would have.
//
// A load another took the place of, one deleted or being deleted, and one
// holding People enrichment the workspace has withdrawn wait no more, and
// nothing is queued for them.
func (s *mysqlDB) QueueFoundryAllowanceWake(ctx context.Context, workspaceID, ontologyID, jobID string, budget model.FoundryGraphBudget) (bool, error) {
	queued := false
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		o, err := tx.lockLiveFoundryOntology(ctx, workspaceID, ontologyID)
		if err != nil {
			return err
		}
		live, err := tx.liveFoundryGraphJob(ctx, o.ID)
		if err != nil || live != nil {
			return err
		}
		for !queued {
			stopped, err := scanFoundryGraphJob(tx.db.QueryRowContext(ctx, "SELECT "+foundryGraphJobColumns+`
FROM foundry_load_jobs WHERE awaits_allowance=TRUE AND ontology_id=? ORDER BY created_at DESC, id DESC LIMIT 1`, o.ID))
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if _, err := tx.clearFoundryAllowanceWait(ctx, o.ID, stopped.LoadID); err != nil {
				return err
			}
			if queued, err = tx.goOnFromFoundryAllowance(ctx, o, stopped, jobID, budget); err != nil {
				return err
			}
		}
		return nil
	})
	return queued && err == nil, err
}

// goOnFromFoundryAllowance queues what goes on with the load stopped was
// writing, as QueueFoundryAllowanceWake says; false when nothing does.
func (s *mysqlDB) goOnFromFoundryAllowance(ctx context.Context, o *model.FoundryOntology, stopped *model.FoundryGraphJob, jobID string,
	budget model.FoundryGraphBudget) (bool, error) {
	token := model.FoundryAllowanceToken + stopped.ID
	job := &model.FoundryGraphJob{ID: jobID, WorkspaceID: o.WorkspaceID, OntologyID: o.ID, LoadID: stopped.LoadID, ClientToken: &token,
		RequestedByUserID: stopped.RequestedByUserID}
	if o.CurrentLoadID != nil && *o.CurrentLoadID == stopped.LoadID {
		if err := s.snapshotFoundryLoadDocuments(ctx, stopped.LoadID); err != nil {
			return false, err
		}
		return s.queueFoundryExtract(ctx, o, job, budget)
	}
	load, err := s.GetFoundryLoad(ctx, o.ID, stopped.LoadID)
	if err != nil || load.Status != model.FoundryLoadPartial {
		return false, err
	}
	purged, err := s.foundryLoadPurged(ctx, load.ID)
	if err != nil || purged {
		return false, err
	}
	job.VersionID, job.Origin, job.RefreshesLoadID = load.VersionID, load.Origin, load.RefreshesLoadID
	if err := s.writeOnFoundryLoad(ctx, o, load, job); err != nil {
		if errors.Is(err, FoundryLoadSuperseded) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// clearFoundryAllowanceWait has nothing of a load wait for the workspace's AI
// allowance any more, and reports whether something did. The caller holds the
// ontology's lock.
func (s *mysqlDB) clearFoundryAllowanceWait(ctx context.Context, ontologyID, loadID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE foundry_load_jobs SET awaits_allowance=FALSE WHERE awaits_allowance=TRUE AND ontology_id=? AND load_id=?`,
		ontologyID, loadID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
