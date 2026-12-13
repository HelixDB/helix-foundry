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

// queuedAgo moves a job's created_at back by ago, as if queued then; its
// next_attempt_at stays.
func queuedAgo(t *testing.T, jobID string, ago time.Duration) {
	t.Helper()
	res, err := testDB.Exec(`UPDATE foundry_load_jobs SET created_at = NOW(6) - INTERVAL ? MICROSECOND WHERE id=?`, ago.Microseconds(), jobID)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
}

// A refresh waits behind users' jobs only for store.FoundryRefreshAging: a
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
			ctx := context.Background()
			job := refresh.job("c1")
			_, b := refreshQueued(t, refresh.tag, job)
			for i := range 3 {
				doc := b.uploaded(t, fmt.Sprint("d", i))
				extract, finish := b.finish(t, "w", fmt.Sprint("c", i), model.FoundryGraphJobSucceeded, doc)
				assert.Equal(t, model.FoundryGraphJobExtract, extract.Kind, "a fresh refresh waits behind the user's extract %d", i)
				assert.Equal(t, b.ontology.ID, extract.OntologyID)
				assert.Equal(t, model.FoundryGraphJobEnded, finish)
			}

			queuedAgo(t, job.ID, old)
			doc := b.uploaded(t, "d3")
			claimed, err := b.db.ClaimFoundryGraphJob(ctx, "w", time.Minute)
			require.NoError(t, err)
			require.NotNil(t, claimed)
			assert.Equal(t, job.ID, claimed.ID, "the old refresh goes before the user's newer extract")
			assert.Equal(t, model.FoundryLoadByRefresh, claimed.Origin)
			extract, _ := b.finish(t, "w", "c3", model.FoundryGraphJobSucceeded, doc)
			assert.Equal(t, model.FoundryGraphJobExtract, extract.Kind, "then the user's extract")
		})
	}

	// Every retry moves next_attempt_at to its retry time, so the refresh ages
	// on when it was queued.
	t.Run("a retried apply ages on when it was queued", func(t *testing.T) {
		ctx := context.Background()
		job := applyJob("r1")
		a, b := refreshQueued(t, "GR", job)
		first := a.claimed(t, "w", job.ID)
		retryAt := time.Now()
		_, err := a.db.FinishFoundryGraphJob(ctx, first.ID, "w", model.FoundryGraphJobOutcome{
			RetryAt: &retryAt, Error: "Helix answered 503", Next: next("r1"),
		})
		require.NoError(t, err)
		queuedAgo(t, job.ID, old)
		var nextAttempt, created time.Time
		require.NoError(t, testDB.QueryRow(`SELECT next_attempt_at, created_at FROM foundry_load_jobs WHERE id=?`, job.ID).
			Scan(&nextAttempt, &created))
		require.Greater(t, nextAttempt.Sub(created), store.FoundryRefreshAging, "the retry reset next_attempt_at")

		user := b.load(t, "U")
		again := a.claimed(t, "w", job.ID)
		assert.Equal(t, 2, again.Attempts)
		b.claimed(t, "w", user)
	})

	// Past its wait a refresh ranks with users' jobs, in the order they were
	// all queued: a user's job queued before it still goes first.
	t.Run("an old refresh takes its turn in created order", func(t *testing.T) {
		job := applyJob("o1")
		a, b := refreshQueued(t, "GO", job)
		user := b.load(t, "U")
		queuedAgo(t, job.ID, old)
		queuedAgo(t, user, old+time.Minute)
		b.claimed(t, "w", user)
		a.claimed(t, "w", job.ID)
	})

	// A fresh refresh still gives way to a user's job queued after it.
	t.Run("a fresh refresh waits behind a newer user job", func(t *testing.T) {
		job := applyJob("f1")
		a, b := refreshQueued(t, "GF", job)
		queuedAgo(t, job.ID, store.FoundryRefreshAging-time.Minute)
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
		assert.Equal(t, "foundry_load_jobs_claim_idx", explainedKey(t, store.FoundryGraphJobClaim, store.FoundryRefreshAging.Microseconds()))
	})
}
