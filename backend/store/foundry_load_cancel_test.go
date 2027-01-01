package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFoundryLoadCancel(t *testing.T) {
	// A load being written stops: its job is cancelled and a worker running it
	// loses its lease; its People enrichment step ends; and a delete job,
	// due once that lease ends, removes what it wrote. The current load and
	// version stay, and a second cancel changes nothing.
	t.Run("cancels a load mid-write and deletes what it wrote", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "CL1")
		ws, o := f.ontology.WorkspaceID, f.ontology.ID
		current := f.load(t, "L1")
		f.loaded(t, "w1")
		before := f.ontologyNow(t)
		writing := f.load(t, "L2")
		f.claimed(t, "w1", writing)
		_, err := testDB.Exec(`INSERT INTO foundry_load_enrichments (load_id, workspace_id, ontology_id, job_id, status) VALUES (?, ?, ?, ?, 'preparing')`,
			writing, ws, o, writing)
		require.NoError(t, err)

		require.NoError(t, f.db.CancelFoundryLoad(ctx, ws, o, writing, id26("FN-D-cancel")))
		job, err := f.db.GetFoundryGraphJob(ctx, o, writing)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryGraphJobCancelled, job.Status)
		assert.Equal(t, "the load was cancelled", *job.Error)
		require.NotNil(t, job.LeaseUntil, "a running attempt keeps its lease end")
		assert.Equal(t, model.FoundryLoadDeleting, f.loadStatus(t, writing))
		now := f.ontologyNow(t)
		require.NotNil(t, now.CurrentLoadID)
		assert.Equal(t, current, *now.CurrentLoadID, "the current load keeps serving")
		assert.Equal(t, before.CurrentVersionID, now.CurrentVersionID, "the current version stays")
		var step string
		var purged bool
		require.NoError(t, testDB.QueryRow(`SELECT status, purged_at IS NOT NULL FROM foundry_load_enrichments WHERE load_id=?`, writing).
			Scan(&step, &purged))
		assert.Equal(t, "cancelled", step)
		assert.True(t, purged, "nothing of the step is carried forward")

		del := f.liveJob(t)
		require.NotNil(t, del)
		assert.Equal(t, id26("FN-D-cancel"), del.ID)
		assert.Equal(t, model.FoundryGraphJobDelete, del.Kind)
		assert.Equal(t, writing, del.LoadID)
		assert.False(t, del.NextAttemptAt.Before(*job.LeaseUntil), "the delete waits for the cancelled attempt's lease")
		due, err := f.db.ClaimFoundryGraphJob(ctx, "w2", time.Minute, 100)
		require.NoError(t, err)
		assert.Nil(t, due, "nothing is due while the attempt may still write")

		// The worker writing finds its lease gone and records nothing.
		assert.ErrorIs(t, f.db.RenewFoundryGraphJobLease(ctx, writing, "w1", time.Minute), store.ErrNotFound)
		_, err = f.db.FinishFoundryGraphJob(ctx, writing, "w1", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobSucceeded, IngestDone: true, Next: next("late"),
		})
		assert.ErrorIs(t, err, store.ErrNotFound)
		assert.Equal(t, model.FoundryLoadDeleting, f.loadStatus(t, writing), "a cancelled load never becomes current")
		assert.Equal(t, current, *f.ontologyNow(t).CurrentLoadID)

		require.NoError(t, f.db.CancelFoundryLoad(ctx, ws, o, writing, id26("FN-D-again")), "a second cancel changes nothing")
		var deletes int
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_load_jobs WHERE ontology_id=? AND kind='delete'`, o).Scan(&deletes))
		assert.Equal(t, 1, deletes)

		_, err = testDB.Exec(`UPDATE foundry_load_jobs SET next_attempt_at=NOW(6) WHERE id=?`, del.ID)
		require.NoError(t, err)
		f.ended(t, "w2", f.claimed(t, "w2", del.ID).ID, model.FoundryGraphJobSucceeded, next("a"))
		assert.Equal(t, model.FoundryLoadDeleted, f.loadStatus(t, writing))
		assert.Equal(t, current, *f.ontologyNow(t).CurrentLoadID)
		assert.Nil(t, f.liveJob(t))
		assert.ErrorIs(t, f.db.CancelFoundryLoad(ctx, ws, o, writing, id26("FN-D-gone")), store.ErrNotFound, "a deleted load is gone")
	})

	// Deletes run oldest load first: with an older load already deleting, the
	// first delete (the older load's) waits for the cancelled attempt's lease,
	// and its end queues the cancelled load's.
	t.Run("deletes an older deleting load first, after the lease", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "CL5")
		ws, o := f.ontology.WorkspaceID, f.ontology.ID
		older := f.load(t, "L1")
		f.loaded(t, "w1")
		current := f.load(t, "L2")
		f.loaded(t, "w1")
		require.NoError(t, f.db.DeleteFoundryLoad(ctx, ws, o, older, id26("FN-D-older")))
		require.Equal(t, model.FoundryGraphJobDelete, f.liveJob(t).Kind)
		writing := f.load(t, "L3") // a new load goes before the delete
		assert.Equal(t, model.FoundryLoadDeleting, f.loadStatus(t, older))
		f.claimed(t, "w1", writing)

		require.NoError(t, f.db.CancelFoundryLoad(ctx, ws, o, writing, id26("FN-D-cancel")))
		job, err := f.db.GetFoundryGraphJob(ctx, o, writing)
		require.NoError(t, err)
		del := f.liveJob(t)
		require.NotNil(t, del)
		assert.Equal(t, id26("FN-D-cancel"), del.ID)
		assert.Equal(t, older, del.LoadID, "the oldest load being deleted goes first")
		require.NotNil(t, job.LeaseUntil)
		assert.False(t, del.NextAttemptAt.Before(*job.LeaseUntil), "it waits for the cancelled attempt's lease")
		due, err := f.db.ClaimFoundryGraphJob(ctx, "w2", time.Minute, 100)
		require.NoError(t, err)
		assert.Nil(t, due, "nothing is due while the attempt may still write")

		_, err = testDB.Exec(`UPDATE foundry_load_jobs SET next_attempt_at=NOW(6) WHERE id=?`, del.ID)
		require.NoError(t, err)
		f.ended(t, "w2", f.claimed(t, "w2", del.ID).ID, model.FoundryGraphJobSucceeded, next("a"))
		assert.Equal(t, model.FoundryLoadDeleted, f.loadStatus(t, older))
		assert.Equal(t, model.FoundryLoadDeleting, f.loadStatus(t, writing))
		second := f.liveJob(t)
		require.NotNil(t, second, "the first delete's end queues the cancelled load's")
		assert.Equal(t, model.FoundryGraphJobDelete, second.Kind)
		assert.Equal(t, writing, second.LoadID)

		f.ended(t, "w2", f.claimed(t, "w2", second.ID).ID, model.FoundryGraphJobSucceeded, next("b"))
		assert.Equal(t, model.FoundryLoadDeleted, f.loadStatus(t, writing))
		assert.Equal(t, current, *f.ontologyNow(t).CurrentLoadID)
		assert.Nil(t, f.liveJob(t))
	})

	// A load still queued wrote nothing: its delete is due at once.
	t.Run("cancels a queued load", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "CL2")
		ws, o := f.ontology.WorkspaceID, f.ontology.ID
		queued := f.load(t, "L1")

		require.NoError(t, f.db.CancelFoundryLoad(ctx, ws, o, queued, id26("FN-D-cancel")))
		job, err := f.db.GetFoundryGraphJob(ctx, o, queued)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryGraphJobCancelled, job.Status)
		assert.Nil(t, job.LeaseUntil)
		assert.Equal(t, model.FoundryLoadDeleting, f.loadStatus(t, queued))
		assert.Nil(t, f.ontologyNow(t).CurrentLoadID, "nothing was current, and nothing is")

		f.ended(t, "w1", f.claimed(t, "w1", id26("FN-D-cancel")).ID, model.FoundryGraphJobSucceeded, next("a"))
		assert.Equal(t, model.FoundryLoadDeleted, f.loadStatus(t, queued))
		loads, err := f.db.ListFoundryLoads(ctx, o)
		require.NoError(t, err)
		assert.Empty(t, loads)

		// The ontology loads again as before.
		f.load(t, "L2")
		f.loaded(t, "w1")
		assert.NotNil(t, f.ontologyNow(t).CurrentLoadID)
	})

	// An attempt that failed and waits to run again keeps no lease: the
	// delete is due at once, after the uploads the job owed.
	t.Run("cancels a load waiting to retry, after the extract it owes", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "CL3")
		ws, o := f.ontology.WorkspaceID, f.ontology.ID
		current := f.load(t, "L1")
		f.loaded(t, "w1")
		retrying := f.load(t, "L2")
		f.claimed(t, "w1", retrying)
		retryAt := time.Now().Add(time.Hour)
		_, err := f.db.FinishFoundryGraphJob(ctx, retrying, "w1", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobFailed, RetryAt: &retryAt, Next: next("retry"),
		})
		require.NoError(t, err)
		doc := f.uploaded(t, "a")
		require.True(t, f.ontologyNow(t).ExtractOwed, "the upload waits for the live job")

		require.NoError(t, f.db.CancelFoundryLoad(ctx, ws, o, retrying, id26("FN-D-cancel")))
		f.ended(t, "w2", f.claimed(t, "w2", id26("FN-D-cancel")).ID, model.FoundryGraphJobSucceeded, next("a"))
		assert.Equal(t, model.FoundryLoadDeleted, f.loadStatus(t, retrying))
		extract := f.liveJob(t)
		require.NotNil(t, extract, "the delete's end queues the extract the cancelled job owed")
		assert.Equal(t, model.FoundryGraphJobExtract, extract.Kind)
		assert.Equal(t, current, extract.LoadID)
		f.finish(t, "w2", "b", model.FoundryGraphJobSucceeded, doc)
	})

	// Only a load a load job writes can be cancelled.
	t.Run("refuses the current load, a finished load and one being deleted", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "CL4")
		ws, o := f.ontology.WorkspaceID, f.ontology.ID
		first := f.load(t, "L1")
		f.loaded(t, "w1")
		assert.ErrorIs(t, f.db.CancelFoundryLoad(ctx, ws, o, first, id26("FN-D-1")), store.FoundryLoadCurrentNotCancellable)
		second := f.load(t, "L2")
		f.loaded(t, "w1")
		assert.ErrorIs(t, f.db.CancelFoundryLoad(ctx, ws, o, first, id26("FN-D-2")), store.FoundryLoadNotWriting, "a ready load")
		failed := f.load(t, "L3")
		f.finish(t, "w1", "a", model.FoundryGraphJobFailed)
		assert.ErrorIs(t, f.db.CancelFoundryLoad(ctx, ws, o, failed, id26("FN-D-3")), store.FoundryLoadNotWriting, "a failed load")

		// An extract into the current load is no load of its own.
		f.uploaded(t, "a")
		require.Equal(t, model.FoundryGraphJobExtract, f.liveJob(t).Kind)
		assert.ErrorIs(t, f.db.CancelFoundryLoad(ctx, ws, o, second, id26("FN-D-4")), store.FoundryLoadCurrentNotCancellable)
		assert.Equal(t, model.FoundryGraphJobExtract, f.liveJob(t).Kind, "the extract runs on")

		require.NoError(t, f.db.DeleteFoundryLoad(ctx, ws, o, first, id26("FN-D-5")))
		assert.ErrorIs(t, f.db.CancelFoundryLoad(ctx, ws, o, first, id26("FN-D-6")), store.FoundryLoadDeleting, "deleted after its job ended")

		assert.ErrorIs(t, f.db.CancelFoundryLoad(ctx, ws, o, id26("FJ-none"), id26("FN-D-7")), store.ErrNotFound)
		assert.ErrorIs(t, f.db.CancelFoundryLoad(ctx, ws, id26("FO-other"), second, id26("FN-D-8")), store.ErrNotFound)
		assert.ErrorIs(t, f.db.CancelFoundryLoad(ctx, id26("FWS-other"), o, second, id26("FN-D-9")), store.ErrNotFound)
	})
}
