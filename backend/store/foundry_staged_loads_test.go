package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/ontology/reviewcards"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// stagedJob is loadJob, staged: written beside the current load.
func stagedJob(o *model.FoundryOntology, tag string) *model.FoundryGraphJob {
	job := loadJob(o, tag)
	job.Origin = model.FoundryLoadStaged
	return job
}

// staged writes version FV-<tag> and queues a staged load of it, returning
// the load's id.
func (f foundryFixture) staged(t *testing.T, tag string) string {
	t.Helper()
	f.version(t, tag)
	require.NoError(t, f.db.CreateFoundryLoad(context.Background(), stagedJob(f.ontology, tag)))
	return id26("FJ-" + tag)
}

// origin reads a load's origin.
func (f foundryFixture) origin(t *testing.T, loadID string) model.FoundryLoadOrigin {
	t.Helper()
	l, err := f.db.GetFoundryLoad(context.Background(), f.ontology.ID, loadID)
	require.NoError(t, err)
	return l.Origin
}

func TestFoundryStagedLoadCreate(t *testing.T) {
	// A staged load keeps a current load serving, so it needs one.
	t.Run("refuses a staged load without a current load", func(t *testing.T) {
		f := newFoundryFixture(t, "SC1")
		f.version(t, "S1")
		err := f.db.CreateFoundryLoad(context.Background(), stagedJob(f.ontology, "S1"))
		assert.ErrorIs(t, err, store.FoundryLoadStagedNoCurrent)
		assert.Nil(t, f.liveJob(t), "nothing is queued")

		// A load being written that isn't current yet is no current load either.
		f.load(t, "L1")
		f.version(t, "S2")
		err = f.db.CreateFoundryLoad(context.Background(), stagedJob(f.ontology, "S2"))
		assert.ErrorIs(t, err, store.FoundryLoadStagedNoCurrent)
	})

	// One staged load at a time: another is refused while it is written or
	// waits, ready or partial, and allowed once it failed, was made current
	// or was discarded.
	t.Run("refuses a second staged load while one is pending", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "SC2")
		ws, o := f.ontology.WorkspaceID, f.ontology.ID
		f.load(t, "L1")
		f.loaded(t, "w1")

		writing := f.staged(t, "S1")
		assert.Equal(t, model.FoundryLoadStaged, f.origin(t, writing))
		f.version(t, "S2")
		assert.ErrorIs(t, f.db.CreateFoundryLoad(ctx, stagedJob(f.ontology, "S2")), store.FoundryLoadStagedPending, "one being written")
		f.finish(t, "w1", "s1", model.FoundryGraphJobBudgetExhausted)
		require.Equal(t, model.FoundryLoadPartial, f.loadStatus(t, writing))
		assert.ErrorIs(t, f.db.CreateFoundryLoad(ctx, stagedJob(f.ontology, "S2")), store.FoundryLoadStagedPending, "a partial one")

		// Discarded, it no longer holds the slot.
		require.NoError(t, f.db.DeleteFoundryLoad(ctx, ws, o, writing, id26("FN-D-SC2")))
		f.ended(t, "w1", f.claimed(t, "w1", id26("FN-D-SC2")).ID, model.FoundryGraphJobSucceeded, next("sc2-d"))
		require.Equal(t, model.FoundryLoadDeleted, f.loadStatus(t, writing))
		assert.Equal(t, model.FoundryLoadStaged, f.origin(t, writing), "a discarded staged load keeps its origin")
		require.NoError(t, f.db.CreateFoundryLoad(ctx, stagedJob(f.ontology, "S2")))

		// Failed, nor does it.
		f.finish(t, "w1", "s2", model.FoundryGraphJobFailed)
		require.Equal(t, model.FoundryLoadFailed, f.loadStatus(t, id26("FJ-S2")))
		ready := f.staged(t, "S3")
		f.finish(t, "w1", "s3", model.FoundryGraphJobSucceeded)
		require.Equal(t, model.FoundryLoadReady, f.loadStatus(t, ready))
		f.version(t, "S4")
		assert.ErrorIs(t, f.db.CreateFoundryLoad(ctx, stagedJob(f.ontology, "S4")), store.FoundryLoadStagedPending, "a ready one")

		// Made current, the slot is free again.
		_, err := f.db.SetCurrentFoundryLoad(ctx, ws, o, ready, extractJob("sc2"), resendJob("sc2"), noBudget)
		require.NoError(t, err)
		require.NoError(t, f.db.CreateFoundryLoad(ctx, stagedJob(f.ontology, "S4")))
	})

	// A staged load is a person's load: a live delete gives way to it as to
	// any load, and a live load or extract is still a conflict.
	t.Run("gives way as a person's load does", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "SC3")
		ws, o := f.ontology.WorkspaceID, f.ontology.ID
		old := f.load(t, "L1")
		f.loaded(t, "w1")
		f.load(t, "L2")
		f.loaded(t, "w1")
		require.NoError(t, f.db.DeleteFoundryLoad(ctx, ws, o, old, id26("FN-D-SC3")))
		require.Equal(t, model.FoundryGraphJobDelete, f.liveJob(t).Kind)
		staged := f.staged(t, "S1")
		require.Equal(t, staged, f.liveJob(t).LoadID, "the delete gave way")
		f.version(t, "L3")
		assert.ErrorIs(t, f.db.CreateFoundryLoad(ctx, loadJob(f.ontology, "L3")), store.ErrConflict, "a staged load being written holds the ontology")
	})
}

func TestFoundryStagedLoadEnd(t *testing.T) {
	// Its end never makes it current: ready, partial (even one the model
	// left documents of unread) or failed, the current load stays, and
	// nothing it carries or deletes moves.
	for _, tc := range []struct {
		name   string
		status model.FoundryGraphJobStatus
		want   model.FoundryLoadStatus
	}{
		{"ready", model.FoundryGraphJobSucceeded, model.FoundryLoadReady},
		{"partial", model.FoundryGraphJobBudgetExhausted, model.FoundryLoadPartial},
		{"failed", model.FoundryGraphJobFailed, model.FoundryLoadFailed},
	} {
		t.Run("leaves the current load serving when "+tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newFoundryFixture(t, "SE-"+tc.name)
			current := f.load(t, "L1")
			f.loaded(t, "w1")
			staged := f.staged(t, "S1")
			job := f.claimed(t, "w1", staged)
			_, err := f.db.FinishFoundryGraphJob(ctx, job.ID, "w1", model.FoundryGraphJobOutcome{
				Status: tc.status, IngestDone: true, ModelUnread: tc.status == model.FoundryGraphJobBudgetExhausted, Next: next("se"),
			})
			require.NoError(t, err)
			assert.Equal(t, tc.want, f.loadStatus(t, staged))
			assert.Equal(t, current, *f.ontologyNow(t).CurrentLoadID)
			assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, current))
			assert.Equal(t, model.FoundryLoadStaged, f.origin(t, staged))
			var owed int
			require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_review_loads WHERE load_id=? AND full_owed_at IS NOT NULL`, staged).
				Scan(&owed))
			if tc.want == model.FoundryLoadFailed {
				assert.Zero(t, owed, "a failed load has nothing to review")
			} else {
				assert.Equal(t, 1, owed, "its review cards are indexed for a person to read")
			}
		})
	}

	// A refresh or apply it stops stays owed: the current load still needs
	// the new data, and it is queued again once the staged load ends.
	t.Run("keeps a refresh it stops owed", func(t *testing.T) {
		for _, kind := range []model.FoundryGraphJobKind{model.FoundryGraphJobLoad, model.FoundryGraphJobApply} {
			t.Run(string(kind), func(t *testing.T) {
				ctx := context.Background()
				f, connectorID, current := refreshFixture(t, "SR-"+string(kind))
				ws, o := f.ontology.WorkspaceID, f.ontology.ID
				require.NoError(t, f.db.SetFoundryOntologyAutoRefresh(ctx, ws, o, true))
				require.NoError(t, f.db.OweFoundryRefreshes(ctx, ws, connectorID, "", []string{"customers"}, time.Millisecond))
				job := refreshJob("SR-" + string(kind))
				if kind == model.FoundryGraphJobApply {
					job = applyJob("SR")
				}
				queued, err := f.db.QueueFoundryRefresh(ctx, ws, o, job)
				require.NoError(t, err)
				require.True(t, queued)
				refresh := f.liveJob(t)
				require.Equal(t, kind, refresh.Kind)
				require.Nil(t, f.ontologyNow(t).RefreshDueAt)
				if kind == model.FoundryGraphJobLoad {
					// The automation run whose sync owed it, as QueueFoundryRefresh stamps it.
					_, err = testDB.Exec(`UPDATE foundry_loads SET started_by_automation_run_id='RUN-SR', automation_chain_depth=2 WHERE id=?`,
						refresh.LoadID)
					require.NoError(t, err)
				}

				staged := f.staged(t, "S1")
				assert.Equal(t, staged, f.liveJob(t).ID, "the refresh gave way")
				stopped, err := f.db.GetFoundryGraphJob(ctx, o, refresh.ID)
				require.NoError(t, err)
				assert.Equal(t, model.FoundryGraphJobCancelled, stopped.Status)
				if kind == model.FoundryGraphJobLoad {
					assert.Equal(t, model.FoundryLoadDeleting, f.loadStatus(t, refresh.LoadID))
				}
				assert.NotNil(t, f.ontologyNow(t).RefreshDueAt, "the refresh is owed again")

				f.finish(t, "w1", "sr", model.FoundryGraphJobSucceeded)
				assert.Equal(t, current, *f.ontologyNow(t).CurrentLoadID)
				queued, err = f.db.QueueFoundryRefresh(ctx, ws, o, refreshJob("SR2-"+string(kind)))
				require.NoError(t, err)
				if kind == model.FoundryGraphJobLoad {
					// The cancelled refresh's delete goes first.
					require.False(t, queued)
					del := f.liveJob(t)
					require.Equal(t, model.FoundryGraphJobDelete, del.Kind)
					f.ended(t, "w1", f.claimed(t, "w1", del.ID).ID, model.FoundryGraphJobSucceeded, next("sr-d"))
					queued, err = f.db.QueueFoundryRefresh(ctx, ws, o, refreshJob("SR2-"+string(kind)))
					require.NoError(t, err)
				}
				require.True(t, queued, "the owed refresh runs once the staged load ended")
				refreshing, err := f.db.GetFoundryLoad(ctx, o, f.liveJob(t).LoadID)
				require.NoError(t, err)
				assert.Equal(t, model.FoundryLoadByRefresh, refreshing.Origin)
				require.NotNil(t, refreshing.RefreshesLoadID)
				assert.Equal(t, current, *refreshing.RefreshesLoadID, "of the current load, never the staged one")
				if kind == model.FoundryGraphJobLoad {
					var run *string
					var depth *int
					require.NoError(t, testDB.QueryRow(`SELECT started_by_automation_run_id, automation_chain_depth FROM foundry_loads WHERE id=?`,
						refreshing.ID).Scan(&run, &depth))
					require.NotNil(t, run)
					require.NotNil(t, depth)
					assert.Equal(t, "RUN-SR", *run, "the refresh owed again keeps its cause")
					assert.Equal(t, 2, *depth)
				}
			})
		}
	})
}

func TestFoundryStagedLoadRetention(t *testing.T) {
	// A staged load waiting to be made current is kept outside retain_loads,
	// even at one, while a failed one counts as any failed load.
	t.Run("keeps the current and the staged load at one", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "SRT1")
		keep1 := func(tag string) model.FoundryGraphNext {
			n := next(tag)
			n.RetainLoads = 1
			return n
		}
		current := f.load(t, "L1")
		f.ended(t, "w1", f.claimed(t, "w1", current).ID, model.FoundryGraphJobSucceeded, keep1("a"))
		staged := f.staged(t, "S1")
		f.ended(t, "w1", f.claimed(t, "w1", staged).ID, model.FoundryGraphJobSucceeded, keep1("b"))
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, current))
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, staged), "its own job's end keeps it")
		assert.Nil(t, f.liveJob(t), "nothing to delete")

		// A failed staged load is not pinned: the next end drops it.
		require.NoError(t, f.db.DeleteFoundryLoad(ctx, f.ontology.WorkspaceID, f.ontology.ID, staged, id26("FN-D-SRT1")))
		f.ended(t, "w1", f.claimed(t, "w1", id26("FN-D-SRT1")).ID, model.FoundryGraphJobSucceeded, keep1("c"))
		failed := f.staged(t, "S2")
		f.ended(t, "w1", f.claimed(t, "w1", failed).ID, model.FoundryGraphJobFailed, keep1("d"))
		assert.Equal(t, model.FoundryLoadDeleting, f.loadStatus(t, failed), "a failed staged load counts toward the loads kept")
	})

	// Made current, it is a user's load, and the one it replaced is the load
	// to roll back to.
	t.Run("treats a promoted load as any other", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "SRT2")
		ws, o := f.ontology.WorkspaceID, f.ontology.ID
		first := f.load(t, "L1")
		f.loaded(t, "w1")
		staged := f.staged(t, "S1")
		f.finish(t, "w1", "s1", model.FoundryGraphJobSucceeded)
		_, err := f.db.SetCurrentFoundryLoad(ctx, ws, o, staged, extractJob("srt2"), resendJob("srt2"), noBudget)
		require.NoError(t, err)
		assert.Equal(t, staged, *f.ontologyNow(t).CurrentLoadID)
		assert.Equal(t, model.FoundryLoadByUser, f.origin(t, staged), "made current, it is a user's load")
		// No longer pending: another staged load may be written, and a load's
		// end with two kept drops neither the current nor its rollback.
		next2 := next("srt2")
		next2.RetainLoads = 2
		third := f.staged(t, "S2")
		f.ended(t, "w1", f.claimed(t, "w1", third).ID, model.FoundryGraphJobSucceeded, next2)
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, first), "the replaced load is the rollback")
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, staged))
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, third))
		// Once promoted it counts: the new staged load's own promotion leaves
		// three loads for two kept.
		_, err = f.db.SetCurrentFoundryLoad(ctx, ws, o, third, extractJob("srt2-b"), resendJob("srt2-b"), noBudget)
		require.NoError(t, err)
		f.load(t, "L4")
		f.ended(t, "w1", f.claimed(t, "w1", id26("FJ-L4")).ID, model.FoundryGraphJobFailed, next2)
		assert.Equal(t, model.FoundryLoadDeleting, f.loadStatus(t, first), "past the loads kept")
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, staged), "the rollback")
	})
}

func TestFoundryStagedLoadReviews(t *testing.T) {
	// Its review index is live while it waits, and cleared once discarded.
	t.Run("keeps a staged load's index until it is discarded", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "SV1")
		f.load(t, "L1")
		f.loaded(t, "w1")
		staged := f.staged(t, "S1")
		f.finish(t, "w1", "s1", model.FoundryGraphJobSucceeded)
		rows := func() int {
			t.Helper()
			var n int
			require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_review_loads WHERE load_id=?`, staged).Scan(&n))
			return n
		}
		require.Equal(t, 1, rows())
		_, err := f.db.ClearFoundryReviewLoads(ctx, 100)
		require.NoError(t, err)
		assert.Equal(t, 1, rows(), "a staged load waiting is live")

		require.NoError(t, f.db.DeleteFoundryLoad(ctx, f.ontology.WorkspaceID, f.ontology.ID, staged, id26("FN-D-SV1")))
		_, err = f.db.ClearFoundryReviewLoads(ctx, 100)
		require.NoError(t, err)
		assert.Zero(t, rows(), "discarded, it is cleared")
	})

	// The summary lists a staged load apart from the current loads, which the
	// badge and nudge read: indexing while written, its open count once whole.
	t.Run("summarises a staged load apart", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "SV2")
		current := f.load(t, "L1")
		f.loaded(t, "w1")
		summary := func() model.FoundryReviewSummaries {
			t.Helper()
			s, err := f.db.ListFoundryReviewSummaries(ctx, f.ontology.WorkspaceID)
			require.NoError(t, err)
			require.Len(t, s.Ontologies, 1)
			require.Equal(t, current, s.Ontologies[0].LoadID, "the current load's stays")
			return s
		}
		assert.Empty(t, summary().Staged)

		staged := f.staged(t, "S1")
		// Even an index whole from an earlier pass reads as indexing while written.
		_, err := testDB.Exec(`INSERT INTO foundry_review_loads (load_id, ontology_id, version, counted_at, open_cards) VALUES (?, ?, ?, NOW(6), 3)`,
			staged, f.ontology.ID, reviewcards.Version)
		require.NoError(t, err)
		assert.Equal(t, []model.FoundryReviewSummary{{OntologyID: f.ontology.ID, LoadID: staged, Open: 3, Indexing: true}}, summary().Staged)

		f.finish(t, "w1", "s1", model.FoundryGraphJobSucceeded)
		assert.Equal(t, []model.FoundryReviewSummary{{OntologyID: f.ontology.ID, LoadID: staged, Open: 3}}, summary().Staged,
			"its index stays whole while the pass it asked for runs")

		require.NoError(t, f.db.DeleteFoundryLoad(ctx, f.ontology.WorkspaceID, f.ontology.ID, staged, id26("FN-D-SV2")))
		assert.Empty(t, summary().Staged, "discarded, it is gone")
	})
}

func TestFoundryStagedLoadDeletions(t *testing.T) {
	day := time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC)

	// A document that left its source's window takes a staged load holding
	// it with it: deletion outranks staging.
	t.Run("expiry deletes a staged load", func(t *testing.T) {
		ctx := context.Background()
		c := newConnectorSync(t, newFoundryFixture(t, "SXP"), "SXP")
		c.published(t, c.publish("SXP-a", []*model.FoundryDocument{c.note("x1", "day_1", "1|a", day)}, nil))
		note := id26("FD-x1")
		current := c.loadReading(t, "SXP-L1", c.setID)
		c.loaded(t, "sxp1", note)
		require.NoError(t, c.db.SetFoundryOntologyAutoRefresh(ctx, c.ontology.WorkspaceID, c.ontology.ID, false))
		c.versionReading(t, "SXP-S1", c.setID)
		staged := id26("FJ-SXP-S1")
		require.NoError(t, c.db.CreateFoundryLoad(ctx, stagedJob(c.ontology, "SXP-S1")))
		c.finish(t, "sxp2", "sxp2", model.FoundryGraphJobSucceeded, note)
		require.Equal(t, current, *c.ontologyNow(t).CurrentLoadID)

		p := c.publish("SXP-b", nil, nil)
		p.Expire = []string{note}
		c.published(t, p)
		assert.Equal(t, model.FoundryLoadDeleting, c.loadStatus(t, staged))
		assert.Equal(t, model.FoundryLoadReady, c.loadStatus(t, current), "the current load has it taken out")
	})

	// Withdrawn People enrichment consent deletes a staged load that applied
	// profiles, once the current load is clean.
	t.Run("a consent purge deletes a staged load", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "SPU")
		ws := f.ontology.WorkspaceID
		f.load(t, "L1")
		f.loaded(t, "w1")
		f.version(t, "S1")
		require.NoError(t, f.db.CreateFoundryLoad(ctx, stagedJob(f.ontology, "S1")))
		job := f.claimed(t, "graph", id26("FJ-S1"))
		_, err := f.db.StartFoundryLoadEnrichment(ctx, "graph", job)
		require.NoError(t, err)
		require.NoError(t, f.db.EndPreparedFoundryLoadEnrichment(ctx, job.LoadID, "graph", model.FoundryEnrichmentPrepared{
			End: model.EndFoundryEnrichment(model.FoundryEnrichmentDone), CarriedKey: "c", ResultsKey: "r",
			Applied: model.FoundryEnrichmentApplied{Key: "c", SHA256: "cc"},
		}))
		_, err = f.db.FinishFoundryGraphJob(ctx, job.ID, "graph", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobSucceeded, IngestDone: true, Next: next("SPU"),
		})
		require.NoError(t, err)
		require.Equal(t, model.FoundryLoadReady, f.loadStatus(t, job.LoadID))
		require.NoError(t, f.db.SetFoundryEnrichmentConsent(ctx, consent(ws, "off", false, 0)))

		step, err := f.db.AdvanceFoundryEnrichmentPurge(ctx, f.ontology.ID, &model.FoundryGraphJob{ID: id26("FJ-SPU-clean")}, id26("FN-SPU"),
			24*time.Hour, 3)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryEnrichmentPurgeDone, step, "the current load is clean")
		assert.Equal(t, model.FoundryLoadDeleting, f.loadStatus(t, job.LoadID))
		_, err = f.db.SetCurrentFoundryLoad(ctx, ws, f.ontology.ID, job.LoadID, extractJob("spu"), resendJob("spu"), noBudget)
		assert.ErrorIs(t, err, store.FoundryLoadNotServable)
	})
}

func TestFoundryStagedLoadCancel(t *testing.T) {
	// Discarding a staged load being written cancels it as any load: its job
	// stops, it is marked deleting with its People enrichment step cancelled,
	// and deletes are queued, oldest first. The refresh it stopped stays owed
	// for the current load, and runs once the deletes end.
	ctx := context.Background()
	f, connectorID, current := refreshFixture(t, "SCN")
	ws, o := f.ontology.WorkspaceID, f.ontology.ID
	require.NoError(t, f.db.SetFoundryOntologyAutoRefresh(ctx, ws, o, true))
	require.NoError(t, f.db.OweFoundryRefreshes(ctx, ws, connectorID, "", []string{"customers"}, time.Millisecond))
	queued, err := f.db.QueueFoundryRefresh(ctx, ws, o, refreshJob("SCN"))
	require.NoError(t, err)
	require.True(t, queued)
	refresh := f.liveJob(t)
	staged := f.staged(t, "S1")
	f.claimed(t, "w1", staged)
	_, err = testDB.Exec(`INSERT INTO foundry_load_enrichments (load_id, workspace_id, ontology_id, job_id, status) VALUES (?, ?, ?, ?, 'preparing')`,
		staged, ws, o, staged)
	require.NoError(t, err)

	require.NoError(t, f.db.CancelFoundryLoad(ctx, ws, o, staged, id26("FN-D-SCN")))
	job, err := f.db.GetFoundryGraphJob(ctx, o, staged)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryGraphJobCancelled, job.Status)
	assert.Equal(t, model.FoundryLoadDeleting, f.loadStatus(t, staged))
	assert.Equal(t, model.FoundryLoadStaged, f.origin(t, staged), "a discarded staged load keeps its origin")
	var step string
	require.NoError(t, testDB.QueryRow(`SELECT status FROM foundry_load_enrichments WHERE load_id=?`, staged).Scan(&step))
	assert.Equal(t, "cancelled", step)
	now := f.ontologyNow(t)
	assert.Equal(t, current, *now.CurrentLoadID, "the current load keeps serving")
	assert.NotNil(t, now.RefreshDueAt, "the refresh it stopped is still owed")
	del := f.liveJob(t)
	require.NotNil(t, del)
	assert.Equal(t, model.FoundryGraphJobDelete, del.Kind)
	assert.Equal(t, refresh.LoadID, del.LoadID, "the stopped refresh's load, older, is deleted first")

	for i, loadID := range []string{refresh.LoadID, staged} {
		del := f.liveJob(t)
		require.NotNil(t, del)
		require.Equal(t, loadID, del.LoadID)
		_, err = testDB.Exec(`UPDATE foundry_load_jobs SET next_attempt_at=NOW(6) WHERE id=?`, del.ID)
		require.NoError(t, err)
		f.ended(t, "w2", f.claimed(t, "w2", del.ID).ID, model.FoundryGraphJobSucceeded, next("scn-"+string(rune('a'+i))))
		assert.Equal(t, model.FoundryLoadDeleted, f.loadStatus(t, loadID))
	}
	assert.Nil(t, f.liveJob(t))
	queued, err = f.db.QueueFoundryRefresh(ctx, ws, o, refreshJob("SCN2"))
	require.NoError(t, err)
	require.True(t, queued, "the owed refresh runs")
	refreshing, err := f.db.GetFoundryLoad(ctx, o, f.liveJob(t).LoadID)
	require.NoError(t, err)
	require.NotNil(t, refreshing.RefreshesLoadID)
	assert.Equal(t, current, *refreshing.RefreshesLoadID)
}

func TestFoundryStagedLoadUploads(t *testing.T) {
	// An upload while a staged load is written joins it, as it joins any load
	// being written, and is owed an extract. The staged job's end is not
	// merged for it (the load isn't current): the extract goes into the
	// current load. Made current, the staged load gets the uploads it lacks
	// and an extract of what it never recorded.
	ctx := context.Background()
	f := newFoundryFixture(t, "SUP")
	ws, o := f.ontology.WorkspaceID, f.ontology.ID
	current := f.load(t, "L1")
	f.loaded(t, "w1")
	staged := f.staged(t, "S1")
	member := func(loadID, doc string) bool {
		t.Helper()
		var n int
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_load_documents WHERE load_id=? AND document_id=?`, loadID, doc).Scan(&n))
		return n == 1
	}

	during := f.uploaded(t, "d1")
	assert.True(t, member(staged, during), "it joins the load being written")
	assert.False(t, member(current, during))
	assert.True(t, f.ontologyNow(t).ExtractOwed)

	job, finish := f.finish(t, "w1", "sup", model.FoundryGraphJobSucceeded)
	require.Equal(t, staged, job.ID)
	assert.Equal(t, model.FoundryGraphJobEnded, finish, "not merged: the staged load isn't current")
	assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, staged))
	now := f.ontologyNow(t)
	assert.Equal(t, current, *now.CurrentLoadID)
	assert.False(t, now.ExtractOwed)
	extract := f.liveJob(t)
	require.NotNil(t, extract)
	assert.Equal(t, model.FoundryGraphJobExtract, extract.Kind)
	assert.Equal(t, current, extract.LoadID, "the owed extract goes into the current load, never the staged one")
	assert.True(t, member(current, during))
	f.finish(t, "w1", "sup-x", model.FoundryGraphJobSucceeded, during)

	// One after its end joins the current load alone.
	after := f.uploaded(t, "d2")
	assert.False(t, member(staged, after))
	require.Equal(t, current, f.liveJob(t).LoadID)
	f.finish(t, "w1", "sup-y", model.FoundryGraphJobSucceeded, after)
	require.Nil(t, f.liveJob(t))

	queued, err := f.db.SetCurrentFoundryLoad(ctx, ws, o, staged, extractJob("sup"), resendJob("sup"), noBudget)
	require.NoError(t, err)
	assert.True(t, queued)
	assert.True(t, member(staged, after), "the uploads since join it")
	promoted := f.liveJob(t)
	require.NotNil(t, promoted)
	assert.Equal(t, id26("FX-sup"), promoted.ID)
	assert.Equal(t, model.FoundryGraphJobExtract, promoted.Kind)
	assert.Equal(t, staged, promoted.LoadID, "it extracts what it never recorded")
}

func TestFoundryStagedLoadPromotion(t *testing.T) {
	// Made current, a staged load takes what a load job's end gives a load
	// that becomes current: a move the load it replaces made from its
	// version follows it, owed there and resent.
	t.Run("carries a move from its version", func(t *testing.T) {
		ctx := context.Background()
		f := newResendFixture(t, "SPM")
		from, _ := f.loadVersion(t)
		f.generated(t, from, "customers")
		to := f.draftVersion(t, "SPM-2", customerTOML)
		f.generated(t, to.ID, "customers")
		fill, err := f.press(t, "1", to.ID, f.ontologyNow(t).CurrentVersionID, fingerprint("SPM"))
		require.NoError(t, err)
		job := f.claim(t)
		require.NoError(t, f.db.RecordFoundryLoadMove(ctx, job.ID, f.worker, fill,
			model.FoundryFoldOutcome{State: model.FoundryFillMoved, LinksAdded: []string{"ceo_of"}}))
		f.end(t, job, "moved", model.FoundryGraphJobSucceeded)
		staged := stagedJob(f.ontology, "SPM-S")
		staged.VersionID = from
		require.NoError(t, f.db.CreateFoundryLoad(ctx, staged))
		f.finish(t, f.worker, "spm-s", model.FoundryGraphJobSucceeded, f.a, f.b)
		require.Equal(t, f.load, *f.ontologyNow(t).CurrentLoadID)
		fills, err := f.db.ListFoundryHealFills(ctx, staged.LoadID)
		require.NoError(t, err)
		assert.Empty(t, fills, "nothing moves while it waits")
		require.Nil(t, f.liveJob(t))

		_, err = f.db.SetCurrentFoundryLoad(ctx, f.ontology.WorkspaceID, f.ontology.ID, staged.LoadID, extractJob("spm"), resendJob("spm"), noBudget)
		require.NoError(t, err)
		fills, err = f.db.ListFoundryHealFills(ctx, staged.LoadID)
		require.NoError(t, err)
		carried := fills[fingerprint("SPM")]
		require.NotNil(t, carried)
		assert.Equal(t, model.FoundryFillMoving, carried.State)
		assert.Equal(t, to.ID, carried.ToVersionID)
		owed, err := f.db.FoundryLoadMoveOwed(ctx, staged.LoadID)
		require.NoError(t, err)
		assert.NotNil(t, owed)
		resend := f.liveJob(t)
		require.NotNil(t, resend, "a resend is queued to move it")
		assert.Equal(t, model.FoundryGraphJobResend, resend.Kind)
		assert.Equal(t, staged.LoadID, resend.LoadID)
	})

	// A value chosen while it waited is not in the list it copied when it was
	// created: made current, it is carried there and resent.
	t.Run("carries the decisions saved since it was created", func(t *testing.T) {
		ctx := context.Background()
		f := newResendFixture(t, "SPV")
		f.draftVersion(t, "SPV-S", customerTOML)
		require.NoError(t, f.db.CreateFoundryLoad(ctx, stagedJob(f.ontology, "SPV-S")))
		f.finish(t, f.worker, "spv-s", model.FoundryGraphJobSucceeded, f.a, f.b)
		staged := id26("FJ-SPV-S")
		v := f.value("1", "acme", "gold")
		require.True(t, f.decide(t, "1", v), "decided against the current load")
		job := f.claim(t)
		f.carry(t, job, 1)
		f.end(t, job, "spv", model.FoundryGraphJobSucceeded)
		require.Nil(t, f.liveJob(t))
		assert.Empty(t, f.values(t, staged), "it holds the decisions saved when it was created")

		queued, err := f.db.SetCurrentFoundryLoad(ctx, f.ontology.WorkspaceID, f.ontology.ID, staged, extractJob("SPV"),
			&model.FoundryGraphJob{ID: id26("FR-SPV"), RequestedByUserID: ptr(id26("user"))}, noBudget)
		require.NoError(t, err)
		assert.False(t, queued, "no document waits for an extract")
		assert.Equal(t, map[string]string{"acme": "gold"}, f.values(t, staged))
		assert.Equal(t, 1, f.requests(t, staged))
		resend := f.liveJob(t)
		require.NotNil(t, resend)
		assert.Equal(t, id26("FR-SPV"), resend.ID)
		assert.Equal(t, model.FoundryGraphJobResend, resend.Kind)
		assert.Equal(t, staged, resend.LoadID)
	})
}
