package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// stopped claims the due job as worker, records the documents as extracted
// and ends it stopped by the workspace's AI allowance.
func (f foundryFixture) stopped(t *testing.T, worker, tag string, documents ...string) *model.FoundryGraphJob {
	t.Helper()
	ctx := context.Background()
	job, err := f.db.ClaimFoundryGraphJob(ctx, worker, time.Minute, 100)
	require.NoError(t, err)
	require.NotNil(t, job, "a job is due")
	if job.Kind == model.FoundryGraphJobLoad {
		require.NoError(t, f.db.UpdateFoundryGraphJob(ctx, job.ID, worker, model.FoundryGraphJobUpdate{Phase: model.FoundryGraphJobDocuments}))
	}
	for _, doc := range documents {
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, worker, extracted(doc), false))
	}
	finish, err := f.db.FinishFoundryGraphJob(ctx, job.ID, worker, model.FoundryGraphJobOutcome{
		Status: model.FoundryGraphJobBudgetExhausted, IngestDone: true, AwaitsAllowance: true, Error: "This workspace has used its AI.", Next: next(tag),
	})
	require.NoError(t, err)
	require.Equal(t, model.FoundryGraphJobEnded, finish)
	require.True(t, f.job(t, job.ID).AwaitsAllowance)
	return job
}

// waits are the ontologies with a load that waits for its workspace's AI.
func (f foundryFixture) waits(t *testing.T) []string {
	t.Helper()
	listed, err := f.db.ListFoundryAllowanceWaits(context.Background(), "", 10)
	require.NoError(t, err)
	ids := []string{}
	for _, o := range listed {
		ids = append(ids, o.ID)
	}
	return ids
}

// woken goes on with what waits, as job FW-<tag>.
func (f foundryFixture) woken(t *testing.T, tag string) bool {
	t.Helper()
	queued, err := f.db.QueueFoundryAllowanceWake(context.Background(), f.ontology.WorkspaceID, f.ontology.ID, id26("FW-"+tag), noBudget)
	require.NoError(t, err)
	return queued
}

func TestFoundryAllowanceWake(t *testing.T) {
	ctx := context.Background()

	// The load a person started while another serves stops partway; once there
	// is AI again it goes on, ends ready and becomes the one that serves, with
	// nobody pressing anything.
	t.Run("a new load beside the one that serves ends ready and current", func(t *testing.T) {
		f := newFoundryFixture(t, "WA")
		read, left := f.uploaded(t, "WA-a"), f.uploaded(t, "WA-b")
		current := f.load(t, "WA-1")
		f.loaded(t, "w-WA", read, left)
		loadID := f.load(t, "WA-2")
		first := f.stopped(t, "w-WA", "WA-2", read)
		require.Equal(t, model.FoundryLoadPartial, f.loadStatus(t, loadID))
		require.Equal(t, current, *f.ontologyNow(t).CurrentLoadID)
		require.Equal(t, []string{f.ontology.ID}, f.waits(t))

		require.True(t, f.woken(t, "WA"))
		assert.Empty(t, f.waits(t), "it is no longer waiting")
		assert.Equal(t, model.FoundryLoadWriting, f.loadStatus(t, loadID))
		job := f.claimed(t, "w-WA", id26("FW-WA"))
		assert.Equal(t, model.FoundryGraphJobLoad, job.Kind)
		assert.Equal(t, model.FoundryGraphJobDocuments, job.Phase, "its tables are in")
		assert.Equal(t, loadID, job.LoadID)
		assert.Equal(t, model.FoundryAllowanceToken+first.ID, *job.ClientToken)
		assert.False(t, job.AwaitsAllowance)
		pending, err := f.db.ListPendingFoundryDocuments(ctx, loadID)
		require.NoError(t, err)
		require.Len(t, pending, 1, "what it read stays read")
		assert.Equal(t, left, pending[0].ID)
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, "w-WA", extracted(left), false))
		f.ended(t, "w-WA", job.ID, model.FoundryGraphJobSucceeded, next("WA-3"))
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, loadID))
		assert.Equal(t, loadID, *f.ontologyNow(t).CurrentLoadID)
		assert.Empty(t, f.waits(t))
	})

	// The load that serves reads on as an extract, for whoever it was for, and
	// may stop again.
	t.Run("the load that serves reads on", func(t *testing.T) {
		f := newFoundryFixture(t, "WB")
		read, left := f.uploaded(t, "WB-a"), f.uploaded(t, "WB-b")
		f.version(t, "WB")
		asked := loadJob(f.ontology, "WB")
		asked.RequestedByUserID = new(id26("user-ada"))
		require.NoError(t, f.db.CreateFoundryLoad(ctx, asked))
		f.stopped(t, "w-WB", "WB", read)
		require.Equal(t, asked.LoadID, *f.ontologyNow(t).CurrentLoadID, "a partial load serves when none does")

		require.True(t, f.woken(t, "WB"))
		job := f.claimed(t, "w-WB", id26("FW-WB"))
		assert.Equal(t, model.FoundryGraphJobExtract, job.Kind)
		assert.Equal(t, id26("user-ada"), *job.RequestedByUserID)
		_, err := testDB.Exec(`UPDATE foundry_load_jobs SET lease_owner=NULL, lease_until=NULL, status='queued' WHERE id=?`, job.ID)
		require.NoError(t, err)
		again := f.stopped(t, "w-WB", "WB-2")
		require.Equal(t, job.ID, again.ID)
		require.Equal(t, []string{f.ontology.ID}, f.waits(t))
		queued, err := f.db.QueueFoundryAllowanceWake(ctx, f.ontology.WorkspaceID, f.ontology.ID, id26("FW-WB-2"), noBudget)
		require.NoError(t, err)
		require.True(t, queued)
		job = f.claimed(t, "w-WB", id26("FW-WB-2"))
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, "w-WB", extracted(left), false))
		f.ended(t, "w-WB", job.ID, model.FoundryGraphJobSucceeded, next("WB-3"))
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, asked.LoadID))
	})

	// With billing.autumn.foundry.allowance_from cleared, the month's budget
	// decides again. A load that stopped while it has nothing left waits for
	// a month that does, rather than for a person.
	t.Run("a spent month keeps it waiting", func(t *testing.T) {
		f := newFoundryFixture(t, "WL")
		read, left := f.uploaded(t, "WL-a"), f.uploaded(t, "WL-b")
		f.load(t, "WL")
		f.stopped(t, "w-WL", "WL", read)
		queued, err := f.db.QueueFoundryAllowanceWake(ctx, f.ontology.WorkspaceID, f.ontology.ID, id26("FW-WL"), model.FoundryGraphBudget{})
		require.NoError(t, err)
		assert.False(t, queued)
		assert.Nil(t, f.liveJob(t))
		require.Equal(t, []string{f.ontology.ID}, f.waits(t))

		require.True(t, f.woken(t, "WL"))
		assert.Empty(t, f.waits(t))
		pending, err := f.db.ListPendingFoundryDocuments(ctx, *f.ontologyNow(t).CurrentLoadID)
		require.NoError(t, err)
		require.Len(t, pending, 1)
		assert.Equal(t, left, pending[0].ID)
	})

	// Only the allowance's stops go on: one at a cap of its own waits for a
	// person, as it always has.
	t.Run("a load stopped by its own cap waits for a person", func(t *testing.T) {
		f := newFoundryFixture(t, "WC")
		f.uploaded(t, "WC-a")
		loadID := f.load(t, "WC")
		f.finish(t, "w-WC", "WC", model.FoundryGraphJobBudgetExhausted)
		assert.Empty(t, f.waits(t))
		assert.False(t, f.woken(t, "WC"))
		assert.Equal(t, model.FoundryLoadPartial, f.loadStatus(t, loadID))
		assert.Nil(t, f.liveJob(t))
	})

	// What has nothing left to go on with waits no more, and queues nothing.
	for name, c := range map[string]struct {
		tag  string
		gone func(t *testing.T, f foundryFixture, loadID string)
	}{
		"a newer load took its place": {"WD", func(t *testing.T, f foundryFixture, _ string) {
			f.load(t, "WD-3")
			f.loaded(t, "w-WD-3", id26("FD-WD-a"))
			require.Equal(t, id26("FJ-WD-3"), *f.ontologyNow(t).CurrentLoadID)
		}},
		"it is being deleted": {"WE", func(t *testing.T, _ foundryFixture, loadID string) {
			_, err := testDB.Exec(`UPDATE foundry_loads SET status='deleting' WHERE id=?`, loadID)
			require.NoError(t, err)
		}},
		"its People enrichment was withdrawn": {"WF", func(t *testing.T, f foundryFixture, loadID string) {
			_, err := testDB.Exec(`INSERT INTO foundry_load_enrichments (load_id, ontology_id, workspace_id, job_id, status, ended_at, applied_key, content_sha256, purged_at)
VALUES (?, ?, ?, ?, 'done', NOW(6), 'profiles.jsonl', REPEAT('a', 64), NOW(6))`, loadID, f.ontology.ID, f.ontology.WorkspaceID, loadID)
			require.NoError(t, err)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFoundryFixture(t, c.tag)
			doc := f.uploaded(t, c.tag+"-a")
			f.load(t, c.tag+"-1")
			f.loaded(t, "w-"+c.tag, doc)
			loadID := f.load(t, c.tag+"-2")
			f.stopped(t, "w-"+c.tag, c.tag+"-2")
			c.gone(t, f, loadID)
			before := f.loadStatus(t, loadID)
			require.Equal(t, []string{f.ontology.ID}, f.waits(t))
			assert.False(t, f.woken(t, c.tag))
			assert.Nil(t, f.liveJob(t))
			assert.Equal(t, before, f.loadStatus(t, loadID))
			assert.Empty(t, f.waits(t))
		})
	}

	// One job writes an ontology's database at a time.
	t.Run("a live job goes first", func(t *testing.T) {
		f := newFoundryFixture(t, "WG")
		f.uploaded(t, "WG-a")
		f.load(t, "WG")
		stopped := f.stopped(t, "w-WG", "WG")
		f.uploaded(t, "WG-b")
		live := f.liveJob(t)
		require.NotNil(t, live, "the upload's extract")
		assert.Empty(t, f.waits(t))
		assert.False(t, f.woken(t, "WG"))
		assert.Equal(t, live.ID, f.liveJob(t).ID)
		assert.True(t, f.job(t, stopped.ID).AwaitsAllowance, "it waits for the job's end")
	})

	// A person who continues it first has nothing left to go on by itself, and
	// it ends as it would have.
	t.Run("a person goes on with it first", func(t *testing.T) {
		f := newFoundryFixture(t, "WH")
		doc := f.uploaded(t, "WH-a")
		f.load(t, "WH-1")
		f.loaded(t, "w-WH", doc)
		loadID := f.load(t, "WH-2")
		stopped := f.stopped(t, "w-WH", "WH-2")
		require.NoError(t, f.retried(t, "WH", loadID))
		assert.False(t, f.job(t, stopped.ID).AwaitsAllowance)
		job := f.claimed(t, "w-WH", id26("FC-WH"))
		assert.Equal(t, model.FoundryGraphJobLoad, job.Kind)
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, "w-WH", extracted(doc), false))
		f.ended(t, "w-WH", job.ID, model.FoundryGraphJobSucceeded, next("WH-3"))
		assert.Equal(t, loadID, *f.ontologyNow(t).CurrentLoadID)
	})

	// A staged load goes on beside the one that serves, and waits for a person
	// to make it current as any staged load does.
	t.Run("a staged load stays staged", func(t *testing.T) {
		f := newFoundryFixture(t, "WI")
		doc := f.uploaded(t, "WI-a")
		current := f.load(t, "WI-1")
		f.loaded(t, "w-WI", doc)
		loadID := f.staged(t, "WI-2")
		f.stopped(t, "w-WI", "WI-2")
		require.True(t, f.woken(t, "WI"))
		job := f.claimed(t, "w-WI", id26("FW-WI"))
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, "w-WI", extracted(doc), false))
		f.ended(t, "w-WI", job.ID, model.FoundryGraphJobSucceeded, next("WI-3"))
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, loadID))
		assert.Equal(t, model.FoundryLoadStaged, f.origin(t, loadID))
		assert.Equal(t, current, *f.ontologyNow(t).CurrentLoadID)
	})

	// A deleted ontology's loads wait for nothing.
	t.Run("the ontology is gone", func(t *testing.T) {
		f := newFoundryFixture(t, "WJ")
		f.uploaded(t, "WJ-a")
		f.load(t, "WJ")
		f.stopped(t, "w-WJ", "WJ")
		require.NoError(t, f.db.DeleteFoundryOntology(ctx, f.ontology.WorkspaceID, f.ontology.ID, id26("FN-D-WJ-2")))
		assert.Empty(t, f.waits(t))
		_, err := f.db.QueueFoundryAllowanceWake(ctx, f.ontology.WorkspaceID, f.ontology.ID, id26("FW-WJ"), noBudget)
		assert.ErrorIs(t, err, store.ErrNotFound)
	})

	// The list pages by id, past a page.
	t.Run("pages", func(t *testing.T) {
		f := newFoundryFixture(t, "WK")
		f.uploaded(t, "WK-a")
		f.load(t, "WK")
		f.stopped(t, "w-WK", "WK")
		after, err := f.db.ListFoundryAllowanceWaits(ctx, f.ontology.ID, 10)
		require.NoError(t, err)
		assert.Empty(t, after)
	})
}

// A fill the allowance stopped is paused, its documents still owed. Once there
// is AI again it goes on at once, rather than when its pause ends.
func TestFoundryAllowanceWakeGoesOnWithAFill(t *testing.T) {
	ctx := context.Background()
	stopped := func(t *testing.T, tag string) resendFixture {
		f := newResendFixture(t, tag)
		fill := f.moved(t, tag)
		f.collecting(t, fill)
		_, err := f.db.OweFoundryFillDocuments(ctx, fill, f.ontology.WorkspaceID, []string{f.a, f.b}, pageAt(fill, []string{f.a, f.b}))
		require.NoError(t, err)
		require.NoError(t, f.db.StartFoundryFill(ctx, fill, f.ontology.WorkspaceID, fill.ToVersionID, 2, 0, &model.FoundryGraphJob{ID: id26("RS-" + tag)}))
		job := f.claim(t)
		require.NoError(t, f.db.PauseFoundryFill(ctx, job.ID, f.worker, f.load, fill.ID, time.Now().Add(24*time.Hour)))
		_, err = f.db.FinishFoundryGraphJob(ctx, job.ID, f.worker, model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobSucceeded, AwaitsAllowance: true, Next: next(tag)})
		require.NoError(t, err)
		require.Nil(t, f.liveJob(t), "a paused fill queues nothing")
		require.Equal(t, []string{f.ontology.ID}, f.waits(t))
		return f
	}

	t.Run("of the load that serves", func(t *testing.T) {
		f := stopped(t, "WM")
		require.True(t, f.woken(t, "WM"))
		assert.Empty(t, f.waits(t))
		job := f.claim(t)
		assert.Equal(t, model.FoundryGraphJobResend, job.Kind)
		listed, err := f.db.ListFoundryLinkResends(ctx, f.load, 10)
		require.NoError(t, err)
		assert.Len(t, listed, 2)
	})

	t.Run("of a load another took the place of", func(t *testing.T) {
		f := stopped(t, "WN")
		f.foundryFixture.load(t, "WN-2")
		f.loaded(t, "w-WN", f.a, f.b)
		require.NotEqual(t, f.load, *f.ontologyNow(t).CurrentLoadID)
		assert.False(t, f.woken(t, "WN"))
		assert.Empty(t, f.waits(t))
	})
}

// Work that is over, for good or for now, doesn't wait for the allowance.
func TestFoundryGraphJobAwaitsNoRetryOrFailure(t *testing.T) {
	f := newFoundryFixture(t, "WZ")
	f.load(t, "WZ")
	job := f.claimed(t, "w-WZ", id26("FJ-WZ"))
	for _, outcome := range []model.FoundryGraphJobOutcome{
		{Status: model.FoundryGraphJobFailed, AwaitsAllowance: true, Next: next("WZ")},
		{Status: model.FoundryGraphJobBudgetExhausted, AwaitsAllowance: true, RetryAt: new(job.CreatedAt), Next: next("WZ")},
	} {
		_, err := f.db.FinishFoundryGraphJob(context.Background(), job.ID, "w-WZ", outcome)
		assert.ErrorContains(t, err, "awaits the allowance")
	}
}
