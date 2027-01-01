package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// ListFoundryAllowanceWaits pages the live ontologies holding a load, or a
// fill of one, the workspace's AI allowance stopped
// (model.FoundryGraphJob.AwaitsAllowance)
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
//   - a resend of the documents a stopped fill of the current load owes, its
//     pause lifted;
//   - for a partial load that isn't current, a load job that writes on
//     (writeOnFoundryLoad), so a load someone started while another serves
//     becomes current at its end, as it would have.
//
// A load another took the place of, one deleted or being deleted, and one
// holding People enrichment the workspace has withdrawn wait no more, and
// nothing is queued for them. A current load whose documents budget has
// nothing for waits on, for a later call: a month's budget decides again once
// billing.autumn.foundry.allowance_from is cleared.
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
			queued, err = tx.goOnFromFoundryAllowance(ctx, o, stopped, jobID, budget)
			if errors.Is(err, errFoundryMonthSpent) {
				return nil
			}
			if err != nil {
				return err
			}
			if _, err := tx.clearFoundryAllowanceWait(ctx, o.ID, stopped.LoadID); err != nil {
				return err
			}
		}
		return nil
	})
	return queued && err == nil, err
}

// errFoundryMonthSpent is a current load with documents to read and a month
// with nothing left for them.
var errFoundryMonthSpent = errors.New("store: the month's budget for loads is spent")

// goOnFromFoundryAllowance queues what goes on with the load stopped was
// writing, as QueueFoundryAllowanceWake says; false when nothing does, and
// errFoundryMonthSpent when budget has nothing for it.
func (s *mysqlDB) goOnFromFoundryAllowance(ctx context.Context, o *model.FoundryOntology, stopped *model.FoundryGraphJob, jobID string,
	budget model.FoundryGraphBudget) (bool, error) {
	token := model.FoundryAllowanceToken + stopped.ID
	job := &model.FoundryGraphJob{ID: jobID, WorkspaceID: o.WorkspaceID, OntologyID: o.ID, LoadID: stopped.LoadID, ClientToken: &token,
		RequestedByUserID: stopped.RequestedByUserID}
	resend := stopped.Kind == model.FoundryGraphJobResend
	if o.CurrentLoadID != nil && *o.CurrentLoadID == stopped.LoadID {
		if resend {
			if _, err := s.db.ExecContext(ctx, `UPDATE foundry_heal_fills SET paused_until=NULL WHERE load_id=? AND state='applying'`, stopped.LoadID); err != nil {
				return false, err
			}
		}
		if err := s.snapshotFoundryLoadDocuments(ctx, stopped.LoadID); err != nil {
			return false, err
		}
		if queued, err := s.queueFoundryExtract(ctx, o, job, budget); queued || err != nil {
			return queued, err
		}
		if resend {
			return s.queueFoundryResend(ctx, o, &model.FoundryGraphJob{ID: jobID}, 0, true)
		}
		waiting, err := s.countWaitingFoundryDocuments(ctx, stopped.LoadID)
		if err != nil {
			return false, err
		}
		remap, err := s.countFoundryRemapOwed(ctx, stopped.LoadID)
		if err != nil {
			return false, err
		}
		if waiting+remap > 0 {
			return false, errFoundryMonthSpent
		}
		return false, nil
	}
	if resend {
		return false, nil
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
