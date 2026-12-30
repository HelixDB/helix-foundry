package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// retryJob is what a person's Continue of load loadID queues: job FC-<tag>.
func retryJob(o *model.FoundryOntology, tag, loadID string) *model.FoundryGraphJob {
	return &model.FoundryGraphJob{
		ID: id26("FC-" + tag), WorkspaceID: o.WorkspaceID, OntologyID: o.ID, LoadID: loadID,
		ClientToken: new("continue-" + tag), RequestedByUserID: new(id26("user-ada")),
	}
}

// retried continues load loadID with job FC-<tag>.
func (f foundryFixture) retried(t *testing.T, tag, loadID string) error {
	t.Helper()
	return f.db.RetryFoundryLoad(context.Background(), retryJob(f.ontology, tag, loadID))
}

// failed ends a claimed job failed, for a reason a later job may get past.
func (f foundryFixture) failed(t *testing.T, worker, jobID, tag string) {
	t.Helper()
	f.failedAs(t, worker, jobID, model.FoundryGraphJobOutcome{
		Status: model.FoundryGraphJobFailed, Continuable: true, Error: "the database refused a write (gave up after 5 attempts)", Next: next(tag),
	})
}

func (f foundryFixture) failedAs(t *testing.T, worker, jobID string, outcome model.FoundryGraphJobOutcome) {
	t.Helper()
	finish, err := f.db.FinishFoundryGraphJob(context.Background(), jobID, worker, outcome)
	require.NoError(t, err)
	require.Equal(t, model.FoundryGraphJobEnded, finish)
}

// job re-reads a job of the fixture's ontology.
func (f foundryFixture) job(t *testing.T, id string) *model.FoundryGraphJob {
	t.Helper()
	job, err := f.db.GetFoundryGraphJob(context.Background(), f.ontology.ID, id)
	require.NoError(t, err)
	return job
}

// spent records what a claimed job has spent.
func spent(t *testing.T, jobID string, micros int64) {
	t.Helper()
	_, err := testDB.Exec(`UPDATE foundry_load_jobs SET usd_micros=? WHERE id=?`, micros, jobID)
	require.NoError(t, err)
}

// pausedLoad fails load FJ-<tag> of a reloadFixture's version, with its
// tables pinned at the newest snapshots, and returns its id.
func (f reloadFixture) pausedLoad(t *testing.T, tag string) string {
	t.Helper()
	ctx := context.Background()
	job := loadJob(f.ontology, tag)
	job.VersionID = f.versionID
	require.NoError(t, f.db.CreateFoundryLoad(ctx, job))
	f.claimed(t, f.worker, job.ID)
	require.NoError(t, f.db.SetFoundryGraphJobSources(ctx, job.ID, f.worker, f.newest(t)))
	f.failed(t, f.worker, job.ID, tag)
	return job.LoadID
}

func TestRetryFoundryLoad(t *testing.T) {
	ctx := context.Background()

	// The new job writes the same load, from the snapshots, the version and
	// the documents it had, with attempts and a cap of its own.
	t.Run("goes on with the same load", func(t *testing.T) {
		f := newReloadFixture(t, "CA")
		loadID := f.pausedLoad(t, "CA-2")
		before, err := f.db.GetFoundryLoad(ctx, f.ontology.ID, loadID)
		require.NoError(t, err)
		require.Equal(t, model.FoundryLoadFailed, before.Status)
		first := f.job(t, loadID)
		assert.True(t, first.Continuable)
		assert.False(t, first.Continues())
		pins := first.Sources
		require.NotEmpty(t, pins)
		// A sync since the failure doesn't move what the load reads.
		f.synced(t, f.stripe, "customers", "CA-cus2")

		require.NoError(t, f.retried(t, "CA", loadID))
		job := f.liveJob(t)
		require.NotNil(t, job)
		assert.Equal(t, id26("FC-CA"), job.ID)
		assert.True(t, job.Continues())
		assert.Equal(t, model.FoundryGraphJobLoad, job.Kind)
		assert.Equal(t, model.FoundryGraphJobQueued, job.Status)
		assert.Equal(t, model.FoundryGraphJobProvisioning, job.Phase)
		assert.Equal(t, loadID, job.LoadID)
		assert.Equal(t, before.VersionID, job.VersionID)
		assert.Equal(t, pins, job.Sources)
		assert.Zero(t, job.Attempts)
		assert.Zero(t, job.Spend.USDMicros)
		assert.False(t, job.Continuable)
		assert.Equal(t, id26("user-ada"), *job.RequestedByUserID)

		load, err := f.db.GetFoundryLoad(ctx, f.ontology.ID, loadID)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryLoadWriting, load.Status)
		assert.Nil(t, load.FinishedAt)
		assert.Equal(t, before.CreatedAt, load.CreatedAt)
		assert.Equal(t, before.Origin, load.Origin)
		newest, err := f.db.GetFoundryLoadJob(ctx, f.ontology.ID, loadID)
		require.NoError(t, err)
		assert.Equal(t, job.ID, newest.ID)

		// The failed job stays as it ended.
		assert.Equal(t, model.FoundryGraphJobFailed, f.job(t, loadID).Status)
		assert.Equal(t, f.loadID, *f.ontologyNow(t).CurrentLoadID, "the load it had serves until this one is ready")

		claimed := f.claimed(t, "w-CA-2", job.ID)
		assert.Equal(t, 1, claimed.Attempts)
		assert.Equal(t, pins, claimed.Sources)
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, "w-CA-2", extracted(f.doc), false))
		finish, err := f.db.FinishFoundryGraphJob(ctx, job.ID, "w-CA-2", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobSucceeded, IngestDone: true, Next: next("CA-3"),
		})
		require.NoError(t, err)
		assert.Equal(t, model.FoundryGraphJobEnded, finish)
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, loadID))
		assert.Equal(t, loadID, *f.ontologyNow(t).CurrentLoadID)
		assert.NotNil(t, f.ontologyNow(t).RefreshDueAt, "a table it read has a newer sync, so a refresh follows")
	})

	// An ontology's first load has no current one to refresh while it is
	// written: the refresh waits for it.
	t.Run("the refresh of a first load waits for it", func(t *testing.T) {
		f := newReloadFixture(t, "CF")
		_, err := testDB.Exec(`UPDATE foundry_ontologies SET current_load_id=NULL WHERE id=?`, f.ontology.ID)
		require.NoError(t, err)
		loadID := f.pausedLoad(t, "CF-2")
		f.synced(t, f.stripe, "customers", "CF-cus2")
		require.NoError(t, f.retried(t, "CF", loadID))
		refresh := func(tag string) bool {
			t.Helper()
			queued, err := f.db.QueueFoundryRefresh(ctx, f.ontology.WorkspaceID, f.ontology.ID,
				&model.FoundryGraphJob{ID: id26("FR-" + tag), Kind: model.FoundryGraphJobApply})
			require.NoError(t, err)
			return queued
		}
		assert.False(t, refresh("CF-1"))
		require.NotNil(t, f.ontologyNow(t).RefreshDueAt, "still owed while the load is written")

		f.claimed(t, "w-CF-2", id26("FC-CF"))
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, id26("FC-CF"), "w-CF-2", extracted(f.doc), false))
		f.ended(t, "w-CF-2", id26("FC-CF"), model.FoundryGraphJobSucceeded, next("CF-3"))
		require.Equal(t, loadID, *f.ontologyNow(t).CurrentLoadID)
		require.Nil(t, f.liveJob(t))
		assert.True(t, refresh("CF-2"))
		assert.Equal(t, loadID, f.liveJob(t).LoadID)
	})

	t.Run("a first load that fails again owes no refresh", func(t *testing.T) {
		f := newReloadFixture(t, "CG")
		_, err := testDB.Exec(`UPDATE foundry_ontologies SET current_load_id=NULL WHERE id=?`, f.ontology.ID)
		require.NoError(t, err)
		loadID := f.pausedLoad(t, "CG-2")
		f.synced(t, f.stripe, "customers", "CG-cus2")
		require.NoError(t, f.retried(t, "CG", loadID))
		f.claimed(t, f.worker, id26("FC-CG"))
		f.failed(t, f.worker, id26("FC-CG"), "CG-3")
		queued, err := f.db.QueueFoundryRefresh(ctx, f.ontology.WorkspaceID, f.ontology.ID,
			&model.FoundryGraphJob{ID: id26("FR-CG"), Kind: model.FoundryGraphJobApply})
		require.NoError(t, err)
		assert.False(t, queued)
		assert.Nil(t, f.ontologyNow(t).RefreshDueAt)
	})

	t.Run("owes no refresh while its tables are the newest", func(t *testing.T) {
		f := newReloadFixture(t, "CN")
		loadID := f.pausedLoad(t, "CN-2")
		require.NoError(t, f.retried(t, "CN", loadID))
		assert.Nil(t, f.ontologyNow(t).RefreshDueAt)
	})

	t.Run("owes no refresh where the person turned refreshes off", func(t *testing.T) {
		f := newReloadFixture(t, "CO")
		loadID := f.pausedLoad(t, "CO-2")
		f.synced(t, f.stripe, "customers", "CO-cus2")
		require.NoError(t, f.db.SetFoundryOntologyAutoRefresh(ctx, f.ontology.WorkspaceID, f.ontology.ID, false))
		require.NoError(t, f.retried(t, "CO", loadID))
		assert.Nil(t, f.ontologyNow(t).RefreshDueAt)
	})

	// One whose tables were in goes on at its documents, with what its
	// ingest reported.
	t.Run("goes on at the documents once the tables are in", func(t *testing.T) {
		f := newFoundryFixture(t, "CD")
		read, waits := f.uploaded(t, "CD-a"), f.uploaded(t, "CD-b")
		loadID := f.load(t, "CD")
		f.claimed(t, "w-CD", loadID)
		require.NoError(t, f.db.UpdateFoundryGraphJob(ctx, loadID, "w-CD", model.FoundryGraphJobUpdate{Phase: model.FoundryGraphJobFinishing}))
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, loadID, "w-CD", extracted(read), false))
		f.failedAs(t, "w-CD", loadID, model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobFailed, Continuable: true, IngestDone: true, Error: "stopped",
			Report: json.RawMessage(`{"ingest":{"settled":{"unsettled":2}},"extract":{"status":"failed"}}`), Next: next("CD"),
		})
		later := f.uploaded(t, "CD-c")

		require.NoError(t, f.retried(t, "CD", loadID))
		job := f.claimed(t, "w-CD", id26("FC-CD"))
		assert.Equal(t, model.FoundryGraphJobDocuments, job.Phase)
		assert.JSONEq(t, `{"ingest":{"settled":{"unsettled":2}}}`, string(job.Report))
		pending, err := f.db.ListPendingFoundryDocuments(ctx, loadID)
		require.NoError(t, err)
		ids := make([]string, 0, len(pending))
		for _, d := range pending {
			ids = append(ids, d.ID)
		}
		assert.ElementsMatch(t, []string{waits, later}, ids, "the document it read isn't read again; one uploaded since joins")
	})

	// A continued load can fail again, and be continued again.
	t.Run("as often as it fails", func(t *testing.T) {
		f := newFoundryFixture(t, "CT")
		loadID := f.load(t, "CT")
		f.claimed(t, "w-CT", loadID)
		f.failed(t, "w-CT", loadID, "CT-1")
		require.NoError(t, f.retried(t, "CT-1", loadID))
		f.claimed(t, "w-CT", id26("FC-CT-1"))
		f.failed(t, "w-CT", id26("FC-CT-1"), "CT-2")
		assert.Equal(t, model.FoundryLoadFailed, f.loadStatus(t, loadID))
		require.NoError(t, f.retried(t, "CT-2", loadID))
		// The last job says whether it may go on: refused for good, it may not.
		f.claimed(t, "w-CT", id26("FC-CT-2"))
		f.failedAs(t, "w-CT", id26("FC-CT-2"), model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobFailed, Error: "the mapping customers reads a column the table lacks", Next: next("CT-3"),
		})
		err := f.retried(t, "CT-3", loadID)
		var refusal store.FoundryLoadRefusal
		require.ErrorAs(t, err, &refusal)
		assert.Contains(t, refusal.Error(), "the mapping customers reads a column the table lacks")
		assert.Contains(t, refusal.Error(), "start a new load")
	})

	t.Run("a double click queues one job", func(t *testing.T) {
		f := newFoundryFixture(t, "CC")
		loadID := f.load(t, "CC")
		f.claimed(t, "w-CC", loadID)
		f.failed(t, "w-CC", loadID, "CC")
		require.NoError(t, f.retried(t, "CC", loadID))
		again := retryJob(f.ontology, "CC", loadID)
		again.ID = id26("FC-CC-again")
		assert.ErrorIs(t, f.db.RetryFoundryLoad(ctx, again), store.ErrConflict, "the caller finds the job by its token")
		assert.Equal(t, id26("FC-CC"), f.liveJob(t).ID)
		// Another click, once it runs, is refused too.
		assert.ErrorIs(t, f.retried(t, "CC-2", loadID), store.FoundryLoadNotContinuable)
	})

	// The month counts every job; the cap is each job's own.
	t.Run("counts to the month beside what it had spent", func(t *testing.T) {
		f := newFoundryFixture(t, "CM")
		loadID := f.load(t, "CM")
		f.claimed(t, "w-CM", loadID)
		spent(t, loadID, 700)
		f.failed(t, "w-CM", loadID, "CM")
		require.NoError(t, f.retried(t, "CM", loadID))
		spent(t, id26("FC-CM"), 300)
		total, err := f.db.SumFoundryGraphJobSpend(ctx, f.ontology.WorkspaceID, time.Now().Add(-time.Hour))
		require.NoError(t, err)
		assert.Equal(t, int64(1000), total)
	})

	t.Run("a delete gives way and runs after it", func(t *testing.T) {
		f := newFoundryFixture(t, "CX")
		old := f.load(t, "CX-old")
		f.claimed(t, "w-CX", old)
		f.failed(t, "w-CX", old, "CX-old")
		loadID := f.load(t, "CX")
		f.claimed(t, "w-CX", loadID)
		f.failed(t, "w-CX", loadID, "CX")
		require.NoError(t, f.db.DeleteFoundryLoad(ctx, f.ontology.WorkspaceID, f.ontology.ID, old, id26("FDEL-CX")))
		require.Equal(t, model.FoundryGraphJobDelete, f.liveJob(t).Kind)

		require.NoError(t, f.retried(t, "CX", loadID))
		assert.Equal(t, model.FoundryLoadDeleting, f.loadStatus(t, old))
		f.claimed(t, "w-CX", id26("FC-CX"))
		f.ended(t, "w-CX", id26("FC-CX"), model.FoundryGraphJobSucceeded, next("CX-2"))
		live := f.liveJob(t)
		require.NotNil(t, live)
		assert.Equal(t, model.FoundryGraphJobDelete, live.Kind)
		assert.Equal(t, old, live.LoadID)
	})

	t.Run("a refresh gives way and stays owed", func(t *testing.T) {
		f := newReloadFixture(t, "CR")
		loadID := f.pausedLoad(t, "CR-2")
		_, err := testDB.Exec(`UPDATE foundry_ontologies SET refresh_due_at=NOW(6) WHERE id=?`, f.ontology.ID)
		require.NoError(t, err)
		queued, err := f.db.QueueFoundryRefresh(ctx, f.ontology.WorkspaceID, f.ontology.ID,
			&model.FoundryGraphJob{ID: id26("FR-CR"), Kind: model.FoundryGraphJobApply})
		require.NoError(t, err)
		require.True(t, queued)
		require.NoError(t, f.retried(t, "CR", loadID))
		assert.Equal(t, id26("FC-CR"), f.liveJob(t).ID)
		assert.Equal(t, model.FoundryGraphJobCancelled, f.job(t, id26("FR-CR")).Status)
		assert.NotNil(t, f.ontologyNow(t).RefreshDueAt)
	})

	// Cancelling a continued load removes it, as cancelling any load does.
	t.Run("can be cancelled", func(t *testing.T) {
		f := newFoundryFixture(t, "CK")
		loadID := f.load(t, "CK")
		f.claimed(t, "w-CK", loadID)
		f.failed(t, "w-CK", loadID, "CK")
		require.NoError(t, f.retried(t, "CK", loadID))
		cancel := func(tag string) error {
			return f.db.CancelFoundryLoad(ctx, f.ontology.WorkspaceID, f.ontology.ID, loadID, id26("FDEL-"+tag))
		}
		require.NoError(t, cancel("CK"))
		assert.Equal(t, model.FoundryLoadDeleting, f.loadStatus(t, loadID))
		assert.Equal(t, model.FoundryGraphJobCancelled, f.job(t, id26("FC-CK")).Status)
		require.NoError(t, cancel("CK-2"), "a second cancel changes nothing")
		assert.ErrorIs(t, f.retried(t, "CK-2", loadID), store.FoundryLoadDeleting)
	})
}

// A partial load goes on reading the documents its budget left, as an
// extract of the person's: it serves meanwhile, and keeps its place.
func TestRetryFoundryLoadPartial(t *testing.T) {
	ctx := context.Background()
	t.Run("the current load turns ready", func(t *testing.T) {
		f := newFoundryFixture(t, "PA")
		read, waits := f.uploaded(t, "PA-a"), f.uploaded(t, "PA-b")
		loadID := f.load(t, "PA")
		f.finish(t, "w-PA", "PA", model.FoundryGraphJobBudgetExhausted, read)
		require.Equal(t, model.FoundryLoadPartial, f.loadStatus(t, loadID))

		require.NoError(t, f.retried(t, "PA", loadID))
		job := f.claimed(t, "w-PA", id26("FC-PA"))
		assert.Equal(t, model.FoundryGraphJobExtract, job.Kind)
		assert.Equal(t, model.FoundryGraphJobDocuments, job.Phase)
		assert.Equal(t, id26("user-ada"), *job.RequestedByUserID)
		assert.Equal(t, model.FoundryLoadPartial, f.loadStatus(t, loadID), "it serves meanwhile")
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, "w-PA", extracted(waits), false))
		f.ended(t, "w-PA", job.ID, model.FoundryGraphJobSucceeded, next("PA-2"))
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, loadID))
	})
	t.Run("one beside the current load stays beside it", func(t *testing.T) {
		f := newFoundryFixture(t, "PB")
		doc := f.uploaded(t, "PB-a")
		current := f.load(t, "PB-1")
		f.loaded(t, "w-PB", doc)
		loadID := f.load(t, "PB-2")
		f.finish(t, "w-PB", "PB", model.FoundryGraphJobBudgetExhausted)
		require.Equal(t, current, *f.ontologyNow(t).CurrentLoadID)
		require.NoError(t, f.retried(t, "PB", loadID))
		job := f.claimed(t, "w-PB", id26("FC-PB"))
		assert.Equal(t, loadID, job.LoadID)
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, "w-PB", extracted(doc), false))
		f.ended(t, "w-PB", job.ID, model.FoundryGraphJobSucceeded, next("PB-2"))
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, loadID))
		assert.Equal(t, current, *f.ontologyNow(t).CurrentLoadID, "only a person makes it current")
	})
	t.Run("one with every document read has nothing to go on with", func(t *testing.T) {
		f := newFoundryFixture(t, "PC")
		doc := f.uploaded(t, "PC-a")
		loadID := f.load(t, "PC")
		f.finish(t, "w-PC", "PC", model.FoundryGraphJobBudgetExhausted, doc)
		assert.ErrorIs(t, f.retried(t, "PC", loadID), store.FoundryLoadAllRead)
		assert.Nil(t, f.liveJob(t))
	})
	t.Run("another live job goes first", func(t *testing.T) {
		f := newReloadFixture(t, "PD")
		f.uploaded(t, "PD-b")
		_, err := testDB.Exec(`UPDATE foundry_loads SET status='partial' WHERE id=?`, f.loadID)
		require.NoError(t, err)
		require.NotNil(t, f.liveJob(t), "the upload's extract")
		assert.ErrorIs(t, f.retried(t, "PD", f.loadID), store.ErrConflict)
	})
}

// Each refusal, in its words, queues nothing and leaves the load as it was.
func TestRetryFoundryLoadRefusals(t *testing.T) {
	ctx := context.Background()
	refused := func(t *testing.T, f foundryFixture, tag, loadID string, want error) {
		t.Helper()
		live := f.liveJob(t)
		assert.ErrorIs(t, f.retried(t, tag, loadID), want)
		assert.Equal(t, live, f.liveJob(t))
	}
	paused := func(t *testing.T, f foundryFixture, tag string) string {
		t.Helper()
		loadID := f.load(t, tag)
		f.claimed(t, "w-"+tag, loadID)
		f.failed(t, "w-"+tag, loadID, tag)
		return loadID
	}

	t.Run("a load of another ontology or workspace, or none", func(t *testing.T) {
		f := newFoundryFixture(t, "RA")
		other := foundryFixture{db: f.db, ontology: sampleOntology(t, f.db, id26("FWS-RA2"), "RA2")}
		loadID := paused(t, f, "RA")
		refused(t, f, "RA", id26("FJ-nope"), store.ErrNotFound)
		refused(t, other, "RA", loadID, store.ErrNotFound)
		job := retryJob(f.ontology, "RA", loadID)
		job.WorkspaceID = other.ontology.WorkspaceID
		assert.ErrorIs(t, f.db.RetryFoundryLoad(ctx, job), store.ErrNotFound)
		_, err := testDB.Exec(`UPDATE foundry_loads SET status='deleted', deleted_at=NOW(6) WHERE id=?`, loadID)
		require.NoError(t, err)
		refused(t, f, "RA", loadID, store.ErrNotFound)
	})
	t.Run("a job without its own id or a token", func(t *testing.T) {
		f := newFoundryFixture(t, "RB")
		loadID := paused(t, f, "RB")
		for _, broken := range []func(*model.FoundryGraphJob){
			func(j *model.FoundryGraphJob) { j.ID = "" },
			func(j *model.FoundryGraphJob) { j.ID = loadID },
			func(j *model.FoundryGraphJob) { j.ClientToken = nil },
		} {
			job := retryJob(f.ontology, "RB", loadID)
			broken(job)
			assert.Error(t, f.db.RetryFoundryLoad(ctx, job))
		}
		assert.Nil(t, f.liveJob(t))
		assert.Equal(t, model.FoundryLoadFailed, f.loadStatus(t, loadID))
	})
	t.Run("a load being written or ready", func(t *testing.T) {
		f := newFoundryFixture(t, "RC")
		loadID := f.load(t, "RC")
		refused(t, f, "RC", loadID, store.FoundryLoadNotContinuable)
		f.loaded(t, "w-RC")
		refused(t, f, "RC", loadID, store.FoundryLoadNotContinuable)
	})
	t.Run("a load being deleted, or whose delete failed", func(t *testing.T) {
		f := newFoundryFixture(t, "RD")
		loadID := paused(t, f, "RD")
		require.NoError(t, f.db.DeleteFoundryLoad(ctx, f.ontology.WorkspaceID, f.ontology.ID, loadID, id26("FDEL-RD")))
		refused(t, f, "RD", loadID, store.FoundryLoadDeleting)
		_, err := testDB.Exec(`UPDATE foundry_loads SET status='delete_failed' WHERE id=?`, loadID)
		require.NoError(t, err)
		refused(t, f, "RD", loadID, store.FoundryLoadNotContinuable)
	})
	t.Run("a load that failed for good, or before Foundry said which", func(t *testing.T) {
		f := newFoundryFixture(t, "RE")
		loadID := f.load(t, "RE")
		f.claimed(t, "w-RE", loadID)
		f.ended(t, "w-RE", loadID, model.FoundryGraphJobFailed, next("RE"))
		var refusal store.FoundryLoadRefusal
		require.ErrorAs(t, f.retried(t, "RE", loadID), &refusal)
		assert.Equal(t, "this load can't be continued; start a new load", refusal.Error())
		assert.Equal(t, model.FoundryLoadFailed, f.loadStatus(t, loadID))
	})
	t.Run("a load another took the place of", func(t *testing.T) {
		f := newFoundryFixture(t, "RF")
		loadID := paused(t, f, "RF-1")
		f.load(t, "RF-2")
		f.loaded(t, "w-RF")
		refused(t, f, "RF", loadID, store.FoundryLoadSuperseded)
	})
	t.Run("a refresh of a load no longer current", func(t *testing.T) {
		f := newFoundryFixture(t, "RG")
		was := f.load(t, "RG-1")
		f.loaded(t, "w-RG")
		loadID := paused(t, f, "RG-2")
		_, err := testDB.Exec(`UPDATE foundry_loads SET origin='refresh', refreshes_load_id=? WHERE id=?`, was, loadID)
		require.NoError(t, err)
		_, err = testDB.Exec(`UPDATE foundry_ontologies SET current_load_id=NULL WHERE id=?`, f.ontology.ID)
		require.NoError(t, err)
		refused(t, f, "RG", loadID, store.FoundryLoadSuperseded)
		_, err = testDB.Exec(`UPDATE foundry_ontologies SET current_load_id=? WHERE id=?`, was, f.ontology.ID)
		require.NoError(t, err)
		assert.NoError(t, f.retried(t, "RG", loadID))
	})
	t.Run("another load or extract is live", func(t *testing.T) {
		f := newFoundryFixture(t, "RH")
		loadID := paused(t, f, "RH-1")
		f.load(t, "RH-2")
		refused(t, f, "RH", loadID, store.ErrConflict)
		assert.Equal(t, model.FoundryLoadFailed, f.loadStatus(t, loadID))
	})
	t.Run("a staged load beside another that waits", func(t *testing.T) {
		f := newFoundryFixture(t, "RI")
		f.load(t, "RI-1")
		f.loaded(t, "w-RI")
		loadID := f.staged(t, "RI-2")
		f.claimed(t, "w-RI", loadID)
		f.failed(t, "w-RI", loadID, "RI-2")
		f.staged(t, "RI-3")
		f.finish(t, "w-RI", "RI-3", model.FoundryGraphJobSucceeded)
		refused(t, f, "RI", loadID, store.FoundryLoadStagedPending)
	})
	t.Run("a staged load goes on beside the current one", func(t *testing.T) {
		f := newFoundryFixture(t, "RJ")
		current := f.load(t, "RJ-1")
		f.loaded(t, "w-RJ")
		loadID := f.staged(t, "RJ-2")
		f.claimed(t, "w-RJ", loadID)
		f.failed(t, "w-RJ", loadID, "RJ-2")
		require.NoError(t, f.retried(t, "RJ", loadID))
		f.finish(t, "w-RJ", "RJ-3", model.FoundryGraphJobSucceeded)
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, loadID))
		assert.Equal(t, model.FoundryLoadStaged, f.origin(t, loadID))
		assert.Equal(t, current, *f.ontologyNow(t).CurrentLoadID)
	})
	t.Run("a load whose synced tables are gone", func(t *testing.T) {
		f := newReloadFixture(t, "RK")
		loadID := f.pausedLoad(t, "RK-2")
		f.synced(t, f.stripe, "customers", "RK-cus2")
		_, err := testDB.Exec(`DELETE FROM connector_replaced_snapshots WHERE workspace_id=?`, f.ontology.WorkspaceID)
		require.NoError(t, err)
		refused(t, f.foundryFixture, "RK", loadID, store.FoundryLoadSourcesGone)
	})
	t.Run("a load whose connector is deleted", func(t *testing.T) {
		f := newReloadFixture(t, "RL")
		loadID := f.pausedLoad(t, "RL-2")
		_, err := testDB.Exec(`UPDATE connectors SET deleted_at=NOW(6) WHERE id=?`, f.segment)
		require.NoError(t, err)
		refused(t, f.foundryFixture, "RL", loadID, store.FoundryLoadSourcesGone)
	})
	t.Run("a load holding profiles the workspace withdrew", func(t *testing.T) {
		f := newFoundryFixture(t, "RM")
		loadID := paused(t, f, "RM")
		_, err := testDB.Exec(`INSERT INTO foundry_load_enrichments (load_id, workspace_id, ontology_id, job_id, status, applied_key, content_sha256, purged_at, ended_at)
VALUES (?, ?, ?, ?, 'done', 'profiles', REPEAT('a', 64), NOW(6), NOW(6))`, loadID, f.ontology.WorkspaceID, f.ontology.ID, loadID)
		require.NoError(t, err)
		refused(t, f, "RM", loadID, store.FoundryLoadPurged)
	})
}

// The People enrichment step goes on with the load: one its job left
// unfinished starts again under the new job, one whose profiles the load
// holds keeps them.
func TestRetryFoundryLoadEnrichment(t *testing.T) {
	ctx := context.Background()
	t.Run("a step never looked up starts again", func(t *testing.T) {
		f := newFoundryFixture(t, "EA")
		job := f.claimedLoad(t, "EA")
		_, err := f.db.StartFoundryLoadEnrichment(ctx, "graph", job)
		require.NoError(t, err)
		f.failed(t, "graph", job.ID, "EA")
		require.Equal(t, model.FoundryEnrichmentFailed, f.step(t, job.LoadID).Status)
		require.NoError(t, f.retried(t, "EA", job.LoadID))
		step := f.step(t, job.LoadID)
		assert.Equal(t, model.FoundryEnrichmentPreparing, step.Status)
		assert.Nil(t, step.EndedAt)
		next := f.claimed(t, "graph", id26("FC-EA"))
		started, err := f.db.StartFoundryLoadEnrichment(ctx, "graph", next)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryEnrichmentPreparing, started.Status)
		_, err = f.db.QueueFoundryLoadEnrichment(ctx, job.LoadID, "graph", model.FoundryEnrichmentQueue{
			PlanKey: "plan", CarriedKey: "carried", ClaimBy: time.Now().Add(time.Hour),
		})
		assert.NoError(t, err, "the new job holds the step")
	})
	t.Run("a step cancelled with its consent stays cancelled", func(t *testing.T) {
		f := newFoundryFixture(t, "EB")
		job := f.claimedLoad(t, "EB")
		_, err := f.db.StartFoundryLoadEnrichment(ctx, "graph", job)
		require.NoError(t, err)
		_, err = testDB.Exec(`UPDATE foundry_load_enrichments SET cancel_requested=TRUE WHERE load_id=?`, job.LoadID)
		require.NoError(t, err)
		f.failed(t, "graph", job.ID, "EB")
		require.NoError(t, f.retried(t, "EB", job.LoadID))
		assert.Equal(t, model.FoundryEnrichmentCancelled, f.step(t, job.LoadID).Status)
	})
}

// The sweep keeps what a failed load read while it can be continued.
func TestListReplacedSnapshotsKeepsContinuable(t *testing.T) {
	f := newReloadFixture(t, "SK")
	_, err := testDB.Exec(`UPDATE foundry_ontology_versions SET subgraphs=NULL WHERE id=?`, f.versionID)
	require.NoError(t, err)
	loadID := f.pausedLoad(t, "SK-2")
	f.synced(t, f.segment, "events", "SK-eve2")
	assert.Empty(t, replacedKeys(t, f.db), "a failed load that can be continued")

	require.NoError(t, f.retried(t, "SK", loadID))
	assert.Empty(t, replacedKeys(t, f.db), "while it is written again")
	f.claimed(t, f.worker, id26("FC-SK"))
	f.failed(t, f.worker, id26("FC-SK"), "SK-3")
	assert.Empty(t, replacedKeys(t, f.db))

	newer := loadJob(f.ontology, "SK-4")
	newer.VersionID = f.versionID
	require.NoError(t, f.db.CreateFoundryLoad(context.Background(), newer))
	f.loaded(t, "w-SK-4", f.doc)
	assert.Equal(t, []string{"SK-eve1"}, replacedKeys(t, f.db), "once a newer load is current")
}
