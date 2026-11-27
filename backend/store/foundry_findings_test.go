package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A load becoming current owes a full run, due 2 minutes on and 15 minutes
// after the ontology was made; a claim leases it, with a run on its load.
func TestFoundryFindingRunClaim(t *testing.T) {
	ctx := context.Background()

	t.Run("a load becoming current owes a full run, not due yet", func(t *testing.T) {
		f := newFindingsFixture(t, "FR1")
		due, reason, held, leased, err := owedOf(ctx, f.db, f.ontology.ID)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFindingsFull, reason)
		assert.False(t, held)
		assert.False(t, leased)
		assert.True(t, due.After(f.ontology.CreatedAt.Add(14*time.Minute)), "no sooner than 15 minutes after the ontology was made: %s", due)
		claim, err := f.db.ClaimFoundryFindingRun(ctx, "w1", id26("R-FR1"), time.Minute)
		require.NoError(t, err)
		assert.Nil(t, claim, "nothing is due")
	})

	t.Run("a claim leases the ontology and starts a run on its current load", func(t *testing.T) {
		f := newFindingsFixture(t, "FR2")
		claim := f.claim(t, "w1", "R-FR2")
		assert.Equal(t, f.loadID, claim.Run.LoadID)
		assert.Equal(t, f.versionID, claim.Run.VersionID)
		assert.Equal(t, model.FoundryFindingsRunning, claim.Run.Status)
		assert.Equal(t, model.FoundryFindingsFull, claim.Reason)
		assert.NotZero(t, claim.Run.LoadRev, "the rev is when the load's job ended")
		state, err := f.db.FoundryLoadState(ctx, f.ontology.ID)
		require.NoError(t, err)
		assert.Equal(t, claim.Run.LoadRev, state.Rev)
		assert.False(t, state.Writing)

		_, reason, _, leased, err := owedOf(ctx, f.db, f.ontology.ID)
		require.NoError(t, err)
		assert.True(t, leased)
		assert.Equal(t, model.FoundryFindingsFull, reason, "what the run was for, until it ends")
		again, err := f.db.ClaimFoundryFindingRun(ctx, "w2", id26("R-FR2b"), time.Minute)
		require.NoError(t, err)
		assert.Nil(t, again, "a leased ontology is not claimed again")
		latest, err := f.db.GetLatestFoundryFindingRun(ctx, f.ontology.ID)
		require.NoError(t, err)
		assert.Equal(t, claim.Run.ID, latest.ID)
	})

	t.Run("two replicas claiming one ontology: one wins", func(t *testing.T) {
		f := newFindingsFixture(t, "FR3")
		f.due(t)
		var wg sync.WaitGroup
		wins := make(chan string, 8)
		for i := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				replica := store.NewMySQL(testDB, hostWorkspaces{})
				claim, err := replica.ClaimFoundryFindingRun(ctx, id26("w")+string(rune('a'+i)), id26("R-FR3-")[:25]+string(rune('a'+i)), time.Minute)
				assert.NoError(t, err)
				if claim != nil {
					wins <- claim.Run.ID
				}
			}()
		}
		wg.Wait()
		close(wins)
		assert.Len(t, wins, 1)
		assert.Equal(t, 1, count(t, `SELECT COUNT(*) FROM foundry_finding_runs WHERE ontology_id=? AND status='running'`, f.ontology.ID))
	})

	t.Run("a workspace runs one at a time", func(t *testing.T) {
		a := newFindingsFixture(t, "FR4a")
		b := a.another(t, "FR4b")
		a.due(t)
		b.due(t)
		first, err := a.db.ClaimFoundryFindingRun(ctx, "w1", id26("R-FR4a"), time.Minute)
		require.NoError(t, err)
		require.NotNil(t, first)
		second, err := a.db.ClaimFoundryFindingRun(ctx, "w2", id26("R-FR4b"), time.Minute)
		require.NoError(t, err)
		assert.Nil(t, second, "the other ontology of the workspace waits")
		other := newFindingsFixture(t, "FR4c")
		other.due(t)
		third, err := a.db.ClaimFoundryFindingRun(ctx, "w3", id26("R-FR4c"), time.Minute)
		require.NoError(t, err)
		require.NotNil(t, third, "another workspace's ontology runs beside it")
		assert.Equal(t, other.ontology.ID, third.Run.OntologyID)
	})

	t.Run("a lapsed lease is taken over: its run ends stale", func(t *testing.T) {
		f := newFindingsFixture(t, "FR5")
		first := f.claim(t, "w1", "R-FR5a")
		_, err := testDB.Exec(`UPDATE foundry_finding_runs SET lease_until=NOW(6) - INTERVAL 1 SECOND WHERE id=?`, first.Run.ID)
		require.NoError(t, err)
		_, err = testDB.Exec(`UPDATE foundry_finding_owed SET lease_until=NOW(6) - INTERVAL 1 SECOND, due_at=NOW(6) - INTERVAL 1 SECOND WHERE ontology_id=?`, f.ontology.ID)
		require.NoError(t, err)
		second, err := f.db.ClaimFoundryFindingRun(ctx, "w2", id26("R-FR5b"), time.Minute)
		require.NoError(t, err)
		require.NotNil(t, second)
		old, err := f.db.GetFoundryFindingRun(ctx, f.ontology.ID, first.Run.ID)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFindingsStale, old.Status)
		assert.ErrorIs(t, f.db.RenewFoundryFindingRun(ctx, "w1", first.Run.ID, time.Minute, 0), store.ErrStale, "the first worker lost it")
		_, err = f.db.FinishFoundryFindingRun(ctx, "w1", first.Run.ID, model.FoundryFindingsRunEnd{Status: model.FoundryFindingsPublished})
		assert.ErrorIs(t, err, store.ErrStale)
	})

	t.Run("nothing is claimed that cannot run", func(t *testing.T) {
		f := newFindingsFixture(t, "FR6")
		// Held by a purge.
		_, err := testDB.Exec(`UPDATE foundry_finding_owed SET held='enrichment_purge' WHERE ontology_id=?`, f.ontology.ID)
		require.NoError(t, err)
		f.due(t)
		claim, err := f.db.ClaimFoundryFindingRun(ctx, "w1", id26("R-FR6"), time.Minute)
		require.NoError(t, err)
		assert.Nil(t, claim, "a held ontology")
		_, err = testDB.Exec(`UPDATE foundry_finding_owed SET held=NULL WHERE ontology_id=?`, f.ontology.ID)
		require.NoError(t, err)

		// Switched off: a day.
		require.NoError(t, f.db.SetFoundryFindingsSettings(ctx, &model.FoundryFindingsSettings{WorkspaceID: f.ontology.WorkspaceID, Enabled: false}))
		f.due(t)
		claim, err = f.db.ClaimFoundryFindingRun(ctx, "w1", id26("R-FR6"), time.Minute)
		require.NoError(t, err)
		assert.Nil(t, claim, "findings off")
		due, _, _, _, err := owedOf(ctx, f.db, f.ontology.ID)
		require.NoError(t, err)
		assert.True(t, due.After(time.Now().Add(23*time.Hour)))
		require.NoError(t, f.db.SetFoundryFindingsSettings(ctx, &model.FoundryFindingsSettings{WorkspaceID: f.ontology.WorkspaceID, Enabled: true}))

		// A graph job live: 15 minutes.
		f.due(t)
		uploaded := f.uploaded(t, "FR6-doc")
		require.NotEmpty(t, uploaded)
		require.NotNil(t, f.liveJob(t), "the upload queued an extract")
		claim, err = f.db.ClaimFoundryFindingRun(ctx, "w1", id26("R-FR6"), time.Minute)
		require.NoError(t, err)
		assert.Nil(t, claim, "a live graph job")
		due, _, _, _, err = owedOf(ctx, f.db, f.ontology.ID)
		require.NoError(t, err)
		assert.True(t, due.After(time.Now().Add(13*time.Minute)) && due.Before(time.Now().Add(16*time.Minute)), "%s", due)
		state, err := f.db.FoundryLoadState(ctx, f.ontology.ID)
		require.NoError(t, err)
		assert.True(t, state.Writing, "an extract is live on the current load")
	})

	t.Run("no servable load waits an hour, a deleted ontology or workspace loses its row", func(t *testing.T) {
		db := store.NewMySQL(testDB, hostWorkspaces{})
		f := foundryFixture{db: db, ontology: sampleOntology(t, db, id26("FWS-FR7"), "FR7")}
		require.NoError(t, f.db.ViewFoundryFindings(ctx, f.ontology.WorkspaceID, f.ontology.ID))
		_, err := testDB.Exec(`UPDATE foundry_finding_owed SET due_at=NOW(6) - INTERVAL 1 SECOND WHERE ontology_id=?`, f.ontology.ID)
		require.NoError(t, err)
		claim, err := f.db.ClaimFoundryFindingRun(ctx, "w1", id26("R-FR7"), time.Minute)
		require.NoError(t, err)
		assert.Nil(t, claim, "no current load")
		due, _, _, _, err := owedOf(ctx, f.db, f.ontology.ID)
		require.NoError(t, err)
		assert.True(t, due.After(time.Now().Add(59*time.Minute)))
		_, err = f.db.FoundryLoadState(ctx, f.ontology.ID)
		assert.ErrorIs(t, err, store.ErrNotFound)

		g := newFindingsFixture(t, "FR8")
		g.due(t)
		deleteWorkspace(t, g.ontology.WorkspaceID)
		claim, err = g.db.ClaimFoundryFindingRun(ctx, "w1", id26("R-FR8"), time.Minute)
		require.NoError(t, err)
		assert.Nil(t, claim)
		_, _, _, _, err = owedOf(ctx, g.db, g.ontology.ID)
		assert.ErrorIs(t, err, store.ErrNotFound, "a deleted workspace owes nothing")
	})
}

// A run ends owing what its ontology's activity says.
func TestFoundryFindingRunFinish(t *testing.T) {
	ctx := context.Background()

	t.Run("an idle ontology owes nothing, an active one a full run in a day", func(t *testing.T) {
		f := newFindingsFixture(t, "FF1")
		f.claim(t, "w1", "R-FF1")
		assert.False(t, f.finishRun(t, "w1", "R-FF1"), "no open findings, no measures, not viewed")
		_, _, _, _, err := owedOf(ctx, f.db, f.ontology.ID)
		assert.ErrorIs(t, err, store.ErrNotFound, "idle: nothing owed")

		// Viewed: a row, a run, and active again.
		require.NoError(t, f.db.ViewFoundryFindings(ctx, f.ontology.WorkspaceID, f.ontology.ID))
		f.claim(t, "w1", "R-FF1b")
		assert.True(t, f.finishRun(t, "w1", "R-FF1b"), "viewed within 14 days")
		due, reason, _, leased, err := owedOf(ctx, f.db, f.ontology.ID)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFindingsFull, reason)
		assert.False(t, leased)
		assert.True(t, due.After(time.Now().Add(23*time.Hour)) && due.Before(time.Now().Add(25*time.Hour)), "%s", due)
	})

	t.Run("open findings keep an ontology active", func(t *testing.T) {
		f := newFindingsFixture(t, "FF2")
		f.claim(t, "w1", "R-FF2")
		f.publish(t, "w1", "R-FF2", insight(t, "ff2"))
		assert.True(t, f.finishRun(t, "w1", "R-FF2"))
		_, _, _, _, err := owedOf(ctx, f.db, f.ontology.ID)
		require.NoError(t, err)
	})

	t.Run("what was owed during the run is owed after it, whatever its delay", func(t *testing.T) {
		f := newFindingsFixture(t, "FF3")
		f.claim(t, "w1", "R-FF3")
		// An extract finishing during the run owes a recheck in 30 minutes, past the lease's end.
		doc := f.uploaded(t, "FF3-doc")
		f.finish(t, "w1", "ff3x", model.FoundryGraphJobSucceeded, doc)
		o, err := f.db.FoundryFindingsOwed(ctx, f.ontology.ID)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFindingsFull, o.Reason, "the run's own is left as it is")
		require.NotNil(t, o.NextReason)
		assert.Equal(t, model.FoundryFindingsRecheck, *o.NextReason)
		require.NotNil(t, o.NextDue)
		assert.True(t, o.NextDue.After(time.Now().Add(28*time.Minute)) && o.NextDue.Before(time.Now().Add(31*time.Minute)), "%s", o.NextDue)
		f.finishRun(t, "w1", "R-FF3")
		o, err = f.db.FoundryFindingsOwed(ctx, f.ontology.ID)
		require.NoError(t, err, "still owed: the run's end keeps it")
		assert.False(t, o.Leased)
		assert.Nil(t, o.NextReason)
		assert.True(t, o.Due.After(time.Now().Add(28*time.Minute)) && o.Due.Before(time.Now().Add(31*time.Minute)), "%s", o.Due)
		assert.Equal(t, model.FoundryFindingsRecheck, o.Reason)

		// A wider reason owed during a run wins, and the earlier due.
		f.due(t)
		f.claim(t, "w1", "R-FF3b")
		goal := &model.FoundryGoal{ID: id26("G-FF3"), WorkspaceID: f.ontology.WorkspaceID, OntologyID: f.ontology.ID, Text: "find", Kind: model.GoalHunt{CriteriaJSON: []byte(`{"c":1}`)}}
		require.NoError(t, f.db.CreateFoundryGoal(ctx, goal))
		o, err = f.db.FoundryFindingsOwed(ctx, f.ontology.ID)
		require.NoError(t, err)
		require.NotNil(t, o.NextReason)
		assert.Equal(t, model.FoundryFindingsHunt, *o.NextReason)
		assert.True(t, o.NextDue.Before(time.Now().Add(3*time.Minute)))
		f.finishRun(t, "w1", "R-FF3b")
		o, err = f.db.FoundryFindingsOwed(ctx, f.ontology.ID)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFindingsHunt, o.Reason)
		assert.True(t, o.Due.Before(time.Now().Add(3*time.Minute)), "%s", o.Due)
	})

	t.Run("an incomplete run resumes from its cursor, a deferred one waits", func(t *testing.T) {
		f := newFindingsFixture(t, "FF4")
		claim := f.claim(t, "w1", "R-FF4")
		_, err := f.db.FinishFoundryFindingRun(ctx, "w1", claim.Run.ID, model.FoundryFindingsRunEnd{Status: model.FoundryFindingsIncomplete, Cursor: "k:12", Retry: time.Minute,
			Counts: []byte(`{"measured": 3}`)})
		require.NoError(t, err)
		due, reason, _, leased, err := owedOf(ctx, f.db, f.ontology.ID)
		require.NoError(t, err)
		assert.False(t, leased)
		assert.Equal(t, model.FoundryFindingsFull, reason, "the run's own reason, owed again")
		assert.True(t, due.After(time.Now().Add(50*time.Second)) && due.Before(time.Now().Add(70*time.Second)), "%s", due)
		f.due(t)
		again := f.claim(t, "w2", "R-FF4b")
		assert.Equal(t, "k:12", again.Cursor)
		ended, err := f.db.GetFoundryFindingRun(ctx, f.ontology.ID, claim.Run.ID)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFindingsIncomplete, ended.Status)
		assert.JSONEq(t, `{"measured": 3}`, string(ended.Counts))

		_, err = f.db.FinishFoundryFindingRun(ctx, "w2", again.Run.ID, model.FoundryFindingsRunEnd{Status: model.FoundryFindingsDeferred, Retry: 15 * time.Minute})
		require.NoError(t, err)
		due, _, _, _, err = owedOf(ctx, f.db, f.ontology.ID)
		require.NoError(t, err)
		assert.True(t, due.After(time.Now().Add(14*time.Minute)))
		f.due(t)
		third := f.claim(t, "w3", "R-FF4c")
		assert.Empty(t, third.Cursor, "a deferred run starts over")
	})

	t.Run("a run whose lease was taken ends nothing", func(t *testing.T) {
		f := newFindingsFixture(t, "FF5")
		claim := f.claim(t, "w1", "R-FF5")
		takeOver(t, "R-FF5")
		_, err := f.db.FinishFoundryFindingRun(ctx, "w1", claim.Run.ID, model.FoundryFindingsRunEnd{Status: model.FoundryFindingsPublished})
		assert.ErrorIs(t, err, store.ErrStale)
		_, err = f.db.FinishFoundryFindingRun(ctx, "w1", claim.Run.ID, model.FoundryFindingsRunEnd{Status: model.FoundryFindingsRunning})
		assert.Error(t, err, "a run does not end running")
	})

	t.Run("a run ends on the day it asked as of", func(t *testing.T) {
		f := newFindingsFixture(t, "FF5b")
		claim := f.claim(t, "w1", "R-FF5b")
		anchor := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
		_, err := f.db.FinishFoundryFindingRun(ctx, "w1", claim.Run.ID, model.FoundryFindingsRunEnd{Status: model.FoundryFindingsPublished, AskedOn: anchor})
		require.NoError(t, err)
		got, err := f.db.GetFoundryFindingRun(ctx, claim.Run.OntologyID, claim.Run.ID)
		require.NoError(t, err)
		assert.True(t, got.AskedOn.Equal(anchor), "the day it asked, not the day it started: %s", got.AskedOn)
	})

	t.Run("a renewal moves the lease and the claim with it", func(t *testing.T) {
		f := newFindingsFixture(t, "FF6")
		claim := f.claim(t, "w1", "R-FF6")
		require.NoError(t, f.db.RenewFoundryFindingRun(ctx, "w1", claim.Run.ID, time.Hour, 0))
		var lease, owedLease time.Time
		require.NoError(t, testDB.QueryRow(`SELECT r.lease_until, o.lease_until FROM foundry_finding_runs r JOIN foundry_finding_owed o ON o.ontology_id=r.ontology_id WHERE r.id=?`,
			claim.Run.ID).Scan(&lease, &owedLease))
		assert.True(t, lease.After(time.Now().Add(59*time.Minute)))
		assert.True(t, owedLease.After(time.Now().Add(59*time.Minute)))
		assert.ErrorIs(t, f.db.RenewFoundryFindingRun(ctx, "someone else", claim.Run.ID, time.Minute, 0), store.ErrStale)
		assert.ErrorIs(t, f.db.RenewFoundryFindingRun(ctx, "w1", id26("R-none"), time.Minute, 0), store.ErrStale)
	})

	t.Run("only the newest 50 runs are kept", func(t *testing.T) {
		f := newFindingsFixture(t, "FF7")
		require.NoError(t, f.db.ViewFoundryFindings(ctx, f.ontology.WorkspaceID, f.ontology.ID), "viewed: active, so a run's end leaves a row")
		for i := range 55 {
			run := "R-FF7-" + string(rune('A'+i/26)) + string(rune('a'+i%26))
			f.claim(t, "w1", run)
			f.finishRun(t, "w1", run)
			_, err := testDB.Exec(`UPDATE foundry_finding_runs SET started_at=NOW(6) - INTERVAL ? SECOND WHERE id=?`, 3*86400+1000-i, id26(run))
			require.NoError(t, err)
		}
		assert.LessOrEqual(t, count(t, `SELECT COUNT(*) FROM foundry_finding_runs WHERE ontology_id=?`, f.ontology.ID), 51, "kept to 50, plus the newest")
	})
}

// A graph job that writes the current load in place owes a recheck, and the
// load state's rev moves with it.
func TestFoundryFindingGraphJobHooks(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "FG1")
	before, err := f.db.FoundryLoadState(ctx, f.ontology.ID)
	require.NoError(t, err)
	_, err = testDB.Exec(`DELETE FROM foundry_finding_owed WHERE ontology_id=?`, f.ontology.ID)
	require.NoError(t, err)

	doc := f.uploaded(t, "FG1-doc")
	time.Sleep(20 * time.Millisecond)
	job, err := f.db.ClaimFoundryGraphJob(ctx, "w1", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, job)
	require.Equal(t, model.FoundryGraphJobExtract, job.Kind)
	require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, "w1", extracted(doc), false))
	_, err = f.db.FinishFoundryGraphJob(ctx, job.ID, "w1", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, Next: next("FG1"),
		UncheckedTypes: []string{"Invoice", "Ticket"}})
	require.NoError(t, err)

	due, reason, _, _, err := owedOf(ctx, f.db, f.ontology.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryFindingsRecheck, reason)
	assert.True(t, due.After(time.Now().Add(28*time.Minute)) && due.Before(time.Now().Add(31*time.Minute)), "debounced 30 minutes: %s", due)
	after, err := f.db.FoundryLoadState(ctx, f.ontology.ID)
	require.NoError(t, err)
	assert.Equal(t, before.LoadID, after.LoadID)
	assert.Greater(t, after.Rev, before.Rev, "an in-place write is a new load state")
	unchecked, err := f.db.FoundryLoadUnchecked(ctx, f.loadID)
	require.NoError(t, err)
	assert.Equal(t, []string{"Invoice", "Ticket"}, unchecked)

	// A second recheck does not push the first out.
	require.NoError(t, f.db.ViewFoundryFindings(ctx, f.ontology.WorkspaceID, f.ontology.ID))
	doc2 := f.uploaded(t, "FG1-doc2")
	job, err = f.db.ClaimFoundryGraphJob(ctx, "w1", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, job)
	require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, "w1", extracted(doc2), false))
	_, err = f.db.FinishFoundryGraphJob(ctx, job.ID, "w1", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, Next: next("FG1b")})
	require.NoError(t, err)
	again, _, _, _, err := owedOf(ctx, f.db, f.ontology.ID)
	require.NoError(t, err)
	assert.WithinDuration(t, due, again, time.Minute, "the earlier due stays")
}

// Work of people holds the database; findings defer to it.
func TestFoundryDatabaseBoosted(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "FB1")
	boosted, err := f.db.FoundryDatabaseBoosted(ctx, f.ontology.ID)
	require.NoError(t, err)
	assert.False(t, boosted)
	f.uploaded(t, "FB1-doc")
	job, err := f.db.ClaimFoundryGraphJob(ctx, "w1", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, job)
	boosted, err = f.db.FoundryDatabaseBoosted(ctx, f.ontology.ID)
	require.NoError(t, err)
	assert.True(t, boosted, "a graph job running under its lease")
	_, err = testDB.Exec(`UPDATE foundry_load_jobs SET lease_until=NOW(6) - INTERVAL 1 SECOND WHERE id=?`, job.ID)
	require.NoError(t, err)
	boosted, err = f.db.FoundryDatabaseBoosted(ctx, f.ontology.ID)
	require.NoError(t, err)
	assert.False(t, boosted, "its lease lapsed")
}

// A person's look keeps an ontology active, at most once an hour.
func TestViewFoundryFindings(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "FV1")
	_, err := testDB.Exec(`DELETE FROM foundry_finding_owed WHERE ontology_id=?`, f.ontology.ID)
	require.NoError(t, err)
	require.NoError(t, f.db.ViewFoundryFindings(ctx, f.ontology.WorkspaceID, f.ontology.ID))
	var viewed time.Time
	require.NoError(t, testDB.QueryRow(`SELECT viewed_at FROM foundry_finding_owed WHERE ontology_id=?`, f.ontology.ID).Scan(&viewed))
	_, err = testDB.Exec(`UPDATE foundry_finding_owed SET viewed_at=viewed_at - INTERVAL 10 MINUTE WHERE ontology_id=?`, f.ontology.ID)
	require.NoError(t, err)
	require.NoError(t, f.db.ViewFoundryFindings(ctx, f.ontology.WorkspaceID, f.ontology.ID))
	var again time.Time
	require.NoError(t, testDB.QueryRow(`SELECT viewed_at FROM foundry_finding_owed WHERE ontology_id=?`, f.ontology.ID).Scan(&again))
	assert.Less(t, again.Sub(viewed), -9*time.Minute, "a second look within the hour records nothing")
	assert.ErrorIs(t, f.db.ViewFoundryFindings(ctx, f.ontology.WorkspaceID, id26("nobody")), store.ErrNotFound)
	assert.ErrorIs(t, f.db.ViewFoundryFindings(ctx, id26("other-ws"), f.ontology.ID), store.ErrNotFound)
}
