package store_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// backdate moves a job's column (created_at or next_attempt_at) to ago
// before now.
func backdate(t *testing.T, column, jobID string, ago time.Duration) {
	t.Helper()
	res, err := testDB.Exec(`UPDATE foundry_load_jobs SET `+column+` = NOW(6) - INTERVAL ? MICROSECOND WHERE id=?`, ago.Microseconds(), jobID)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
}

// claimedBy claims the due job as worker and checks it is a job of kind in
// f's ontology.
func (f foundryFixture) claimedBy(t *testing.T, worker string, kind model.FoundryGraphJobKind) *model.FoundryGraphJob {
	t.Helper()
	job, err := f.db.ClaimFoundryGraphJob(context.Background(), worker, time.Minute, 100)
	require.NoError(t, err)
	require.NotNil(t, job, "a job is due")
	require.Equal(t, f.ontology.ID, job.OntologyID)
	require.Equal(t, kind, job.Kind)
	return job
}

// A refresh gives way to users' jobs only for store.FoundryRefreshAging: a
// chain of user jobs, each queued as the last ends, would otherwise hold it
// back for good.
func TestFoundryRefreshAging(t *testing.T) {
	old := store.FoundryRefreshAging + time.Minute

	// refreshQueued is ontology A's refresh, queued as job (an apply or a
	// refresh load), and ontology B, loaded by its user, whose set A's
	// refresh doesn't read.
	refreshQueued := func(t *testing.T, tag string, job *model.FoundryGraphJob) (foundryFixture, foundryFixture) {
		t.Helper()
		ctx := context.Background()
		a, connectorID, _ := refreshFixture(t, tag)
		require.NoError(t, a.db.OweFoundryRefreshes(ctx, a.ontology.WorkspaceID, connectorID, "", []string{"customers"}, time.Millisecond))
		queued, err := a.db.QueueFoundryRefresh(ctx, a.ontology.WorkspaceID, a.ontology.ID, job)
		require.NoError(t, err)
		require.True(t, queued)
		b := foundryFixture{db: a.db, ontology: sampleOntology(t, a.db, id26("FWS-"+tag+"B"), tag+"B")}
		b.load(t, "L"+tag)
		b.loaded(t, "w")
		return a, b
	}

	// finishMerged ends b's claimed extract succeeded with doc recorded, after
	// an upload that came while it ran: it is queued again at once.
	finishMerged := func(t *testing.T, b foundryFixture, extract *model.FoundryGraphJob, doc, tag string) {
		t.Helper()
		ctx := context.Background()
		b.uploaded(t, tag)
		require.NoError(t, b.db.RecordFoundryDocumentExtraction(ctx, extract.ID, "w", extracted(doc), false))
		finish, err := b.db.FinishFoundryGraphJob(ctx, extract.ID, "w", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobSucceeded, Next: next(tag),
		})
		require.NoError(t, err)
		require.Equal(t, model.FoundryGraphJobMerged, finish)
	}

	for _, refresh := range []struct {
		name, tag string
		job       func(tag string) *model.FoundryGraphJob
	}{
		{"an apply", "GLA", applyJob},
		{"a refresh load", "GLR", refreshJob},
	} {
		// Each extract of B is queued as the one before ends, so a user's job
		// is always due: only age lets the refresh in.
		t.Run(refresh.name+" queued long ago goes before a chain of user extracts", func(t *testing.T) {
			job := refresh.job("c1")
			_, b := refreshQueued(t, refresh.tag, job)
			for i := range 3 {
				doc := b.uploaded(t, fmt.Sprint("d", i))
				extract, finish := b.finish(t, "w", fmt.Sprint("c", i), model.FoundryGraphJobSucceeded, doc)
				assert.Equal(t, model.FoundryGraphJobExtract, extract.Kind, "a fresh refresh waits behind the user's extract %d", i)
				assert.Equal(t, b.ontology.ID, extract.OntologyID)
				assert.Equal(t, model.FoundryGraphJobEnded, finish)
			}

			backdate(t, "created_at", job.ID, old)
			doc := b.uploaded(t, "d3")
			claimed, err := b.db.ClaimFoundryGraphJob(context.Background(), "w", time.Minute, 100)
			require.NoError(t, err)
			require.NotNil(t, claimed)
			assert.Equal(t, job.ID, claimed.ID, "the old refresh goes before the user's newer extract")
			extract, _ := b.finish(t, "w", "c3", model.FoundryGraphJobSucceeded, doc)
			assert.Equal(t, model.FoundryGraphJobExtract, extract.Kind, "then the user's extract")
		})
	}

	// An extract that merges uploads that came while it ran is queued again on
	// the same row, keeping its created_at: it is due again only from then.
	t.Run("an old apply goes before an extract that keeps merging", func(t *testing.T) {
		job := applyJob("m1")
		a, b := refreshQueued(t, "GM", job)
		doc := b.uploaded(t, "m0")
		extract := b.claimedBy(t, "w", model.FoundryGraphJobExtract)
		// The extract was queued before the apply.
		backdate(t, "created_at", extract.ID, old+time.Minute)
		finishMerged(t, b, extract, doc, "m1")
		again := b.claimedBy(t, "w", model.FoundryGraphJobExtract)
		require.Equal(t, extract.ID, again.ID, "a fresh apply waits behind the merged extract")

		backdate(t, "created_at", job.ID, old)
		finishMerged(t, b, again, id26("FD-m1"), "m2")
		a.claimed(t, "w", job.ID)
		b.claimed(t, "w", extract.ID)
	})

	// Users' jobs go in the order they became due: a merged one goes behind a
	// job queued while it ran.
	t.Run("a merged extract goes behind a user job queued while it ran", func(t *testing.T) {
		b := newFoundryFixture(t, "GU")
		b.load(t, "L")
		b.loaded(t, "w")
		c := foundryFixture{db: b.db, ontology: sampleOntology(t, b.db, id26("FWS-GUC"), "GUC")}
		doc := b.uploaded(t, "u0")
		extract := b.claimedBy(t, "w", model.FoundryGraphJobExtract)
		backdate(t, "created_at", extract.ID, time.Hour)
		load := c.load(t, "U")
		finishMerged(t, b, extract, doc, "u1")
		c.claimed(t, "w", load)
		b.claimed(t, "w", extract.ID)
	})

	// A full refresh's load becomes current; what users queue into it after
	// is theirs.
	t.Run("an extract into a refresh's load ranks as a user's", func(t *testing.T) {
		ctx := context.Background()
		job := refreshJob("x1")
		a, b := refreshQueued(t, "GX", job)
		a.claimed(t, "w", job.ID)
		finish, err := a.db.FinishFoundryGraphJob(ctx, job.ID, "w", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobSucceeded, IngestDone: true, Next: next("x1"),
		})
		require.NoError(t, err)
		require.Equal(t, model.FoundryGraphJobEnded, finish)
		require.NotNil(t, a.ontologyNow(t).CurrentLoadID)
		require.Equal(t, job.LoadID, *a.ontologyNow(t).CurrentLoadID, "the refresh's load is current")

		a.uploaded(t, "x0")
		user := b.load(t, "U")
		a.claimedBy(t, "w", model.FoundryGraphJobExtract)
		b.claimed(t, "w", user)
	})

	// A retry moves next_attempt_at: once past its wait, a refresh is due from
	// its retry time, as anyone's retry is, and goes before jobs queued after.
	t.Run("a retried refresh past its wait goes from its retry time", func(t *testing.T) {
		ctx := context.Background()
		job := applyJob("r1")
		a, b := refreshQueued(t, "GR", job)
		first := a.claimed(t, "w", job.ID)
		// A second back, so MySQL's clock has passed it.
		retryAt := time.Now().Add(-time.Second)
		_, err := a.db.FinishFoundryGraphJob(ctx, first.ID, "w", model.FoundryGraphJobOutcome{
			RetryAt: &retryAt, Error: "Helix answered 503", Next: next("r1"),
		})
		require.NoError(t, err)
		backdate(t, "created_at", job.ID, old)
		var nextAttempt, created time.Time
		require.NoError(t, testDB.QueryRow(`SELECT next_attempt_at, created_at FROM foundry_load_jobs WHERE id=?`, job.ID).
			Scan(&nextAttempt, &created))
		require.Greater(t, nextAttempt.Sub(created), store.FoundryRefreshAging, "the retry reset next_attempt_at")

		user := b.load(t, "U")
		again := a.claimed(t, "w", job.ID)
		assert.Equal(t, 2, again.Attempts)
		b.claimed(t, "w", user)
	})

	// A fresh refresh's retry still gives way until its wait is over.
	t.Run("a retried fresh refresh still waits", func(t *testing.T) {
		ctx := context.Background()
		job := applyJob("q1")
		a, b := refreshQueued(t, "GQ", job)
		first := a.claimed(t, "w", job.ID)
		retryAt := time.Now().Add(-time.Second)
		_, err := a.db.FinishFoundryGraphJob(ctx, first.ID, "w", model.FoundryGraphJobOutcome{
			RetryAt: &retryAt, Error: "Helix answered 503", Next: next("q1"),
		})
		require.NoError(t, err)
		user := b.load(t, "U")
		b.claimed(t, "w", user)
		a.claimed(t, "w", job.ID)
	})

	// Past its wait a refresh takes its turn among users' jobs: one due before
	// it still goes first.
	t.Run("an old refresh goes after a user job due before it", func(t *testing.T) {
		job := applyJob("o1")
		a, b := refreshQueued(t, "GO", job)
		user := b.load(t, "U")
		backdate(t, "created_at", job.ID, old)
		backdate(t, "next_attempt_at", job.ID, old)
		backdate(t, "next_attempt_at", user, old+time.Minute)
		b.claimed(t, "w", user)
		a.claimed(t, "w", job.ID)
	})

	// A fresh refresh still gives way to a user's job queued after it.
	t.Run("a fresh refresh waits behind a newer user job", func(t *testing.T) {
		job := applyJob("f1")
		a, b := refreshQueued(t, "GF", job)
		backdate(t, "created_at", job.ID, store.FoundryRefreshAging-time.Minute)
		user := b.load(t, "U")
		b.claimed(t, "w", user)
		a.claimed(t, "w", job.ID)
	})

	// The claim runs on every poll of every worker: it reads the due jobs
	// through the claim index, never the table's history.
	t.Run("reads due jobs through the claim index", func(t *testing.T) {
		newTestStore(t)
		// Finished jobs pile up as history; the queue holds one job an
		// ontology at most.
		var rows []string
		var args []any
		for i := range 2000 {
			id := id26(fmt.Sprintf("GX-%05d", i))
			row := "(?, ?, ?, ?, ?, 'load', 'succeeded', 'finishing', NULL, NOW(6) - INTERVAL ? MINUTE, NOW(6))"
			if i < 20 {
				row = "(?, ?, ?, ?, ?, 'load', 'queued', 'provisioning', 1, NOW(6) - INTERVAL ? MINUTE, NULL)"
			}
			rows = append(rows, row)
			args = append(args, id, id26("GX-WS"), id26(fmt.Sprintf("GX-O%03d", i%200)), id26("GX-V"), id, i)
		}
		_, err := testDB.Exec(`INSERT INTO foundry_load_jobs (id, workspace_id, ontology_id, version_id, load_id, kind, status, phase,
  active_key, created_at, finished_at) VALUES `+strings.Join(rows, ", "), args...)
		require.NoError(t, err)
		_, err = testDB.Exec(`ANALYZE TABLE foundry_load_jobs`)
		require.NoError(t, err)
		assert.Equal(t, "foundry_load_jobs_claim_idx", explainedKey(t, store.FoundryGraphJobTurn(hostWorkspaces{}), 3))
	})
}

// A running delete gives its slot to a job only once one has waited for a
// slot: a job other than a delete, due in the claim's order for at least
// the wait and still queued. A refresh is due in that order only once it
// has aged (store.FoundryRefreshAging).
func TestFoundryGraphJobWaiting(t *testing.T) {
	ctx := context.Background()
	const wait = 30 * time.Second
	waiting := func(t *testing.T, db store.Store) bool {
		t.Helper()
		w, err := db.FoundryGraphJobWaiting(ctx, wait, 1)
		require.NoError(t, err)
		return w
	}

	t.Run("a user's job due long enough waits", func(t *testing.T) {
		f := newFoundryFixture(t, "WT")
		assert.False(t, waiting(t, f.db), "no job is queued")
		job := f.load(t, "WT1")
		assert.False(t, waiting(t, f.db), "a job just due may yet be claimed")
		backdate(t, "next_attempt_at", job, time.Minute)
		assert.True(t, waiting(t, f.db))
		claimed := f.claimedBy(t, "w", model.FoundryGraphJobLoad)
		assert.False(t, waiting(t, f.db), "a claimed job waits for no slot")
		backdate(t, "next_attempt_at", claimed.ID, time.Minute)
		assert.False(t, waiting(t, f.db), "nor does a running one")
	})

	t.Run("a delete never waits", func(t *testing.T) {
		f := newFoundryFixture(t, "WD")
		job := f.load(t, "WD1")
		_, err := testDB.Exec(`UPDATE foundry_load_jobs SET kind='delete', phase='deleting' WHERE id=?`, job)
		require.NoError(t, err)
		backdate(t, "next_attempt_at", job, time.Minute)
		assert.False(t, waiting(t, f.db))
	})

	// A running delete that gave its slot to a job its own workspace's limit
	// holds back would be claimed again at once, and give it up again.
	t.Run("a job its workspace's limit holds back waits for no slot", func(t *testing.T) {
		f := newFoundryFixture(t, "WL")
		running := f.load(t, "WL1")
		f.claimed(t, "w", running)
		o := foundryFixture{db: f.db, ontology: sampleOntology(t, f.db, f.ontology.WorkspaceID, "WL2")}
		backdate(t, "next_attempt_at", o.load(t, "WL2"), time.Minute)
		assert.False(t, waiting(t, f.db), "its workspace runs as many as it may")
		_, err := testDB.Exec(`UPDATE foundry_load_jobs SET lease_until=NOW(6) - INTERVAL 1 SECOND WHERE id=?`, running)
		require.NoError(t, err)
		assert.True(t, waiting(t, f.db), "a lapsed lease leaves room")
	})

	t.Run("a refresh waits only once it has aged", func(t *testing.T) {
		a, connectorID, _ := refreshFixture(t, "WR")
		require.NoError(t, a.db.OweFoundryRefreshes(ctx, a.ontology.WorkspaceID, connectorID, "", []string{"customers"}, time.Millisecond))
		job := refreshJob("w1")
		queued, err := a.db.QueueFoundryRefresh(ctx, a.ontology.WorkspaceID, a.ontology.ID, job)
		require.NoError(t, err)
		require.True(t, queued)
		backdate(t, "next_attempt_at", job.ID, time.Minute)
		assert.False(t, waiting(t, a.db), "a fresh refresh gives way, so it waits for no one's slot")
		backdate(t, "created_at", job.ID, store.FoundryRefreshAging+time.Minute)
		assert.True(t, waiting(t, a.db))
	})
}
