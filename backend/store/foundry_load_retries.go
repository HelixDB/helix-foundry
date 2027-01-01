package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// RetryFoundryLoad queues job to continue the load it names, under the
// ontology's lock: job holds its own ID, WorkspaceID, OntologyID, LoadID,
// ClientToken and requester, and the rest is filled in from the load. What
// the load wrote stays: the engine skips the chunks and documents it stored,
// as it does for a later attempt of one job. The new job has attempts and a
// spending cap of its own, and counts to the month as any.
//
// A failed load is written on by a load job (model.FoundryGraphJob.Continues)
// at the load's own version, scope and decisions, reading the snapshots the
// job that failed pinned, from its documents when its tables were in. Its
// last job must have failed for a reason that may pass (Continuable), and no
// load may have taken its place since (FoundryLoadSuperseded). It becomes
// current as any load of its origin does; one that then puts older tables in
// place of the newest leaves a refresh owed. A refresh, apply or delete gives
// way to it as to a new load (clearFoundryLoadWay).
//
// A partial load's tables are in, so an extract job reads the documents its
// budget left (FoundryLoadAllRead with none), the load serving meanwhile. It
// turns ready with them, and is made current only by a person. One that isn't
// current and that the workspace's AI allowance stopped goes on as a load job
// instead, as it would on its own once there is more
// (QueueFoundryAllowanceWake), unless another load took its place.
//
// A FoundryLoadRefusal says why a load can't be continued. ErrConflict means
// another job is live or the ontology already used the job's client token;
// ErrNotFound that the ontology is not live or has no such load not yet
// deleted.
func (s *mysqlDB) RetryFoundryLoad(ctx context.Context, job *model.FoundryGraphJob) error {
	if job.ID == "" || job.ID == job.LoadID || job.ClientToken == nil {
		return errors.New("a job that continues a load needs an id of its own and a client token")
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		o, err := tx.lockLiveFoundryOntology(ctx, job.WorkspaceID, job.OntologyID)
		if err != nil {
			return err
		}
		switch _, err := tx.GetFoundryGraphJobByClientToken(ctx, o.ID, *job.ClientToken); {
		case err == nil:
			return ErrConflict
		case !errors.Is(err, ErrNotFound):
			return err
		}
		load, err := tx.GetFoundryLoad(ctx, o.ID, job.LoadID)
		switch {
		case err != nil:
			return err
		case load.Status == model.FoundryLoadDeleted:
			return ErrNotFound
		case load.Status == model.FoundryLoadDeleting:
			return FoundryLoadDeleting
		case load.Status != model.FoundryLoadFailed && load.Status != model.FoundryLoadPartial:
			return FoundryLoadNotContinuable
		}
		purged, err := tx.foundryLoadPurged(ctx, load.ID)
		if err != nil {
			return err
		}
		if purged {
			return FoundryLoadPurged
		}
		job.VersionID, job.Origin, job.RefreshesLoadID = load.VersionID, load.Origin, load.RefreshesLoadID
		if load.Status == model.FoundryLoadFailed {
			return tx.writeOnFoundryLoad(ctx, o, load, job)
		}
		// A person goes on with it now, so nothing waits to do so on its own.
		waited, err := tx.clearFoundryAllowanceWait(ctx, o.ID, load.ID)
		if err != nil {
			return err
		}
		if waited && (o.CurrentLoadID == nil || *o.CurrentLoadID != load.ID) {
			if err := tx.writeOnFoundryLoad(ctx, o, load, job); !errors.Is(err, FoundryLoadSuperseded) {
				return err
			}
		}
		return tx.continuePartialFoundryLoad(ctx, o, job)
	})
}

// continuePartialFoundryLoad queues job as an extract of the documents its
// partial load waits for. The caller holds the ontology's lock.
func (s *mysqlDB) continuePartialFoundryLoad(ctx context.Context, o *model.FoundryOntology, job *model.FoundryGraphJob) error {
	if err := s.clearFoundryLoadWay(ctx, o.ID, false, true); err != nil {
		return err
	}
	if err := s.snapshotFoundryLoadDocuments(ctx, job.LoadID); err != nil {
		return err
	}
	waiting, err := s.countWaitingFoundryDocuments(ctx, job.LoadID)
	if err != nil {
		return err
	}
	if waiting == 0 {
		return FoundryLoadAllRead
	}
	job.Kind, job.Phase = model.FoundryGraphJobExtract, model.FoundryGraphJobDocuments
	return s.insertFoundryGraphJob(ctx, job)
}

// writeOnFoundryLoad queues job as the load job that writes on load, which
// failed or is partial, and sets it writing: its end is then the load's, which
// becomes current, waits staged or replaces what it refreshes as at any load's
// end. FoundryLoadSuperseded, with nothing written, means another load took
// its place. The caller holds the ontology's lock.
func (s *mysqlDB) writeOnFoundryLoad(ctx context.Context, o *model.FoundryOntology, load *model.FoundryLoad, job *model.FoundryGraphJob) error {
	last, err := s.GetFoundryLoadJob(ctx, o.ID, load.ID)
	if err != nil {
		return err
	}
	failed := load.Status == model.FoundryLoadFailed
	if failed && !last.Continuable {
		refusal := "this load can't be continued; start a new load"
		if last.Error != nil {
			refusal += ". It failed with: " + *last.Error
		}
		return FoundryLoadRefusal(refusal)
	}
	var current *model.FoundryLoad
	if o.CurrentLoadID != nil {
		if current, err = s.GetFoundryLoad(ctx, o.ID, *o.CurrentLoadID); err != nil {
			return err
		}
	}
	if load.Superseded(current) {
		return FoundryLoadSuperseded
	}
	// A partial staged load is the one waiting already.
	if failed && load.Origin == model.FoundryLoadStaged {
		if err := s.stagedFoundryLoadAllowed(ctx, o.ID); err != nil {
			return err
		}
	}
	stale, err := s.foundryPinsStale(ctx, o.WorkspaceID, last)
	if err != nil {
		return err
	}
	if err := s.clearFoundryLoadWay(ctx, o.ID, load.Origin != model.FoundryLoadByRefresh, true); err != nil {
		return err
	}
	job.Kind, job.Phase, job.Sources = model.FoundryGraphJobLoad, model.FoundryGraphJobProvisioning, last.Sources
	if !last.Phase.RunsIngest() {
		// Its attempts carry the ingest's result on, as a retry's do.
		job.Phase = model.FoundryGraphJobDocuments
		var report map[string]json.RawMessage
		if json.Unmarshal(last.Report, &report) == nil && report["ingest"] != nil {
			if job.Report, err = json.Marshal(map[string]json.RawMessage{"ingest": report["ingest"]}); err != nil {
				return err
			}
		}
	}
	if err := s.insertFoundryGraphJob(ctx, job); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_loads SET status='writing', finished_at=NULL WHERE id=?`, load.ID); err != nil {
		return err
	}
	// The load's People enrichment step is the new job's. One its job left
	// before any lookup starts again.
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_enrichments SET job_id=? WHERE load_id=?`, job.ID, load.ID); err != nil {
		return err
	}
	if job.Phase.RunsIngest() {
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_enrichments
SET status='preparing', ended_at=NULL, calls_deleted_at=NULL, claim_by=NULL, counts=NULL, plan_key=NULL, carried_key=NULL
WHERE load_id=? AND status='failed' AND claimed_at IS NULL AND applied_key IS NULL AND purged_at IS NULL AND NOT cancel_requested`,
			load.ID); err != nil {
			return err
		}
	}
	if err := s.snapshotFoundryLoadDocuments(ctx, load.ID); err != nil {
		return err
	}
	if stale && load.Origin != model.FoundryLoadStaged && o.AutoRefresh {
		_, err = s.db.ExecContext(ctx, `UPDATE foundry_ontologies SET refresh_due_at=COALESCE(refresh_due_at, NOW(6)) WHERE id=?`, o.ID)
	}
	return err
}

// foundryPinsStale reports whether a table job pinned was synced again since.
// While its tables aren't in, every snapshot it pinned must still be there to
// read: the newest of its table, or a replaced one the sweep has yet to
// delete (loadPinnedSnapshots), of a connector not deleted. Else it is
// FoundryLoadSourcesGone.
func (s *mysqlDB) foundryPinsStale(ctx context.Context, workspaceID string, job *model.FoundryGraphJob) (bool, error) {
	connectors := make([]string, len(job.Sources))
	for i, pin := range job.Sources {
		connectors[i] = pin.ConnectorID
	}
	newest, err := s.newestFoundryTableSnapshots(ctx, workspaceID, connectors)
	if err != nil {
		return false, fmt.Errorf("list the newest snapshots: %w", err)
	}
	live, err := s.liveConnectors(ctx, connectors)
	if err != nil {
		return false, err
	}
	// replaced are the pins no longer their table's newest snapshot.
	var replaced []string
	for _, pin := range job.Sources {
		if !live[pin.ConnectorID] && job.Phase.RunsIngest() {
			return false, FoundryLoadSourcesGone
		}
		if newest[model.FoundryTableRef{ConnectorID: pin.ConnectorID, Table: pin.Table}].S3Key != pin.S3Key {
			replaced = append(replaced, pin.S3Key)
		}
	}
	if len(replaced) == 0 || !job.Phase.RunsIngest() {
		return len(replaced) > 0, nil
	}
	var kept int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT s3_key) FROM connector_replaced_snapshots
WHERE workspace_id=? AND s3_key IN (`+idPlaceholders(len(replaced))+`)`, append([]any{workspaceID}, toAnySlice(replaced)...)...).Scan(&kept); err != nil {
		return false, fmt.Errorf("list replaced snapshots: %w", err)
	}
	if kept < len(replaced) {
		return false, FoundryLoadSourcesGone
	}
	return true, nil
}

// foundryLoadPurged reports a load that applied People enrichment profiles
// the workspace has since withdrawn consent for.
func (s *mysqlDB) foundryLoadPurged(ctx context.Context, loadID string) (purged bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(applied_key, '') <> '' AND purged_at IS NOT NULL
FROM foundry_load_enrichments WHERE load_id=?`, loadID).Scan(&purged)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return purged, err
}
