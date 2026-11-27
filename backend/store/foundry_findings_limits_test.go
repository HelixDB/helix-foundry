package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The last published run is the newest that published: a run still going, or one that ended another way, is not.
func TestGetLastPublishedFoundryFindingRun(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "LP1")
	_, err := f.db.GetLastPublishedFoundryFindingRun(ctx, f.ontology.ID)
	assert.ErrorIs(t, err, store.ErrNotFound, "no run")

	require.NoError(t, f.db.ViewFoundryFindings(ctx, f.ontology.WorkspaceID, f.ontology.ID))
	f.claim(t, "w1", "R-LP1")
	_, err = f.db.GetLastPublishedFoundryFindingRun(ctx, f.ontology.ID)
	assert.ErrorIs(t, err, store.ErrNotFound, "a running run")
	f.finishRun(t, "w1", "R-LP1")
	got, err := f.db.GetLastPublishedFoundryFindingRun(ctx, f.ontology.ID)
	require.NoError(t, err)
	assert.Equal(t, id26("R-LP1"), got.ID)

	f.due(t)
	f.claim(t, "w1", "R-LP2")
	latest, err := f.db.GetLatestFoundryFindingRun(ctx, f.ontology.ID)
	require.NoError(t, err)
	assert.Equal(t, id26("R-LP2"), latest.ID, "the newest of any status is the live run")
	got, err = f.db.GetLastPublishedFoundryFindingRun(ctx, f.ontology.ID)
	require.NoError(t, err)
	assert.Equal(t, id26("R-LP1"), got.ID, "while the last published stays the earlier one")

	_, err = f.db.FinishFoundryFindingRun(ctx, "w1", id26("R-LP2"), model.FoundryFindingsRunEnd{Status: model.FoundryFindingsIncomplete, Retry: time.Minute})
	require.NoError(t, err)
	got, err = f.db.GetLastPublishedFoundryFindingRun(ctx, f.ontology.ID)
	require.NoError(t, err)
	assert.Equal(t, id26("R-LP1"), got.ID, "an incomplete run is not published")
}

// A workspace's day of Helix requests is the sum of its runs', a running run's as of its last renewal, across its ontologies.
func TestFoundryFindingHelixRequestsSince(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "HR1")
	other := f.another(t, "HR2")
	midnight := time.Now().UTC().Truncate(24 * time.Hour)
	sum := func(ws string, since time.Time) uint64 {
		n, err := f.db.FoundryFindingHelixRequestsSince(ctx, ws, since)
		require.NoError(t, err)
		return n
	}
	assert.Zero(t, sum(f.ontology.WorkspaceID, midnight), "no run")

	claim := f.claim(t, "w1", "R-HR1")
	require.NoError(t, f.db.RenewFoundryFindingRun(ctx, "w1", claim.Run.ID, time.Minute, 120))
	assert.EqualValues(t, 120, sum(f.ontology.WorkspaceID, midnight), "a running run counts what it renewed")
	require.NoError(t, f.db.RenewFoundryFindingRun(ctx, "w1", claim.Run.ID, time.Minute, 90))
	assert.EqualValues(t, 120, sum(f.ontology.WorkspaceID, midnight), "a renewal never lowers it")

	_, err := f.db.FinishFoundryFindingRun(ctx, "w1", claim.Run.ID, model.FoundryFindingsRunEnd{Status: model.FoundryFindingsPublished, HelixRequests: 300})
	require.NoError(t, err)
	assert.EqualValues(t, 300, sum(f.ontology.WorkspaceID, midnight), "the end's count is the run's")

	other.claim(t, "w2", "R-HR2")
	_, err = other.db.FinishFoundryFindingRun(ctx, "w2", id26("R-HR2"), model.FoundryFindingsRunEnd{Status: model.FoundryFindingsFailed, HelixRequests: 50, Retry: time.Hour})
	require.NoError(t, err)
	assert.EqualValues(t, 350, sum(f.ontology.WorkspaceID, midnight), "a workspace's other ontology counts too, whatever the run's end")

	assert.Zero(t, sum(id26("FWS-nobody"), midnight), "another workspace's runs do not")
	_, err = testDB.Exec(`UPDATE foundry_finding_runs SET started_at=NOW(6) - INTERVAL 2 DAY WHERE id=?`, id26("R-HR1"))
	require.NoError(t, err)
	assert.EqualValues(t, 50, sum(f.ontology.WorkspaceID, midnight), "a run of an earlier day is not today's")
}

// An ontology's recheck allowance counts its recheck runs' requests only.
func TestFoundryFindingRecheckRequestsSince(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "RR1")
	midnight := time.Now().UTC().Truncate(24 * time.Hour)
	require.NoError(t, f.db.ViewFoundryFindings(ctx, f.ontology.WorkspaceID, f.ontology.ID), "viewed: active, so a run's end leaves a row")
	f.claim(t, "w1", "R-RR1")
	_, err := f.db.FinishFoundryFindingRun(ctx, "w1", id26("R-RR1"), model.FoundryFindingsRunEnd{Status: model.FoundryFindingsPublished, HelixRequests: 400})
	require.NoError(t, err)
	n, err := f.db.FoundryFindingRecheckRequestsSince(ctx, f.ontology.ID, midnight)
	require.NoError(t, err)
	assert.Zero(t, n, "a full run is no recheck")

	_, err = testDB.Exec(`UPDATE foundry_finding_owed SET reason='recheck', due_at=NOW(6) - INTERVAL 1 SECOND WHERE ontology_id=?`, f.ontology.ID)
	require.NoError(t, err)
	claim, err := f.db.ClaimFoundryFindingRun(ctx, "w1", id26("R-RR2"), time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim)
	require.Equal(t, model.FoundryFindingsRecheck, claim.Run.Reason)
	require.NoError(t, f.db.RenewFoundryFindingRun(ctx, "w1", claim.Run.ID, time.Minute, 70))
	n, err = f.db.FoundryFindingRecheckRequestsSince(ctx, f.ontology.ID, midnight)
	require.NoError(t, err)
	assert.EqualValues(t, 70, n)
	n, err = f.db.FoundryFindingRecheckRequestsSince(ctx, f.another(t, "RR3").ontology.ID, midnight)
	require.NoError(t, err)
	assert.Zero(t, n, "another ontology's allowance is its own")
}

// The swarm runs at most once a day an ontology, whichever replica ran it.
func TestFoundryFindingAgentRanSince(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "AR1")
	midnight := time.Now().UTC().Truncate(24 * time.Hour)
	ran := func() bool {
		ok, err := f.db.FoundryFindingAgentRanSince(ctx, f.ontology.ID, midnight)
		require.NoError(t, err)
		return ok
	}
	assert.False(t, ran())
	require.NoError(t, f.db.ViewFoundryFindings(ctx, f.ontology.WorkspaceID, f.ontology.ID), "viewed: active, so a run's end leaves a row")
	f.claim(t, "w1", "R-AR1")
	skipped := model.FoundryFindingsAgentSkipped
	_, err := f.db.FinishFoundryFindingRun(ctx, "w1", id26("R-AR1"), model.FoundryFindingsRunEnd{Status: model.FoundryFindingsPublished, Agent: &skipped, AgentReason: "no_new_signals"})
	require.NoError(t, err)
	assert.False(t, ran(), "a skipped swarm did not run")

	f.due(t)
	f.claim(t, "w2", "R-AR2")
	did := model.FoundryFindingsAgentRan
	_, err = f.db.FinishFoundryFindingRun(ctx, "w2", id26("R-AR2"), model.FoundryFindingsRunEnd{Status: model.FoundryFindingsFailed, Agent: &did, Retry: time.Hour})
	require.NoError(t, err)
	assert.True(t, ran(), "a run that failed after the swarm ran still spent the day's")
	_, err = testDB.Exec(`UPDATE foundry_finding_runs SET started_at=NOW(6) - INTERVAL 2 DAY WHERE id=?`, id26("R-AR2"))
	require.NoError(t, err)
	assert.False(t, ran(), "yesterday's does not")
}

// A person's re-check ends an open finding at once, through Next, and leaves the rest alone.
func TestStaleFoundryFinding(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "SF1")
	f.claim(t, "w1", "R-SF1")
	f.publish(t, "w1", "R-SF1", insight(t, "i1"), insight(t, "i2"))
	f.finishRun(t, "w1", "R-SF1")
	_, err := f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("i2"), id26("U1"), findings.Acknowledge{})
	require.NoError(t, err)

	got, err := f.db.StaleFoundryFinding(ctx, f.ontology.ID, fingerprint("i1"), model.StaleDataChanged{Claim: "c1", Before: "10", After: "3"})
	require.NoError(t, err)
	require.NotNil(t, got.Proof, "the proof stays with a stale finding")
	stale, ok := got.Status.(model.FindingStale)
	require.True(t, ok, "%T", got.Status)
	assert.Equal(t, "new", stale.Was.Name())
	assert.Equal(t, "data_changed", stale.Reason.Code())
	assert.JSONEq(t, `{"claim":"c1","before":"10","after":"3"}`, string(stale.Reason.Detail()))

	got, err = f.db.StaleFoundryFinding(ctx, f.ontology.ID, fingerprint("i2"), model.StaleFlipped{Flip: "margin of c1"})
	require.NoError(t, err)
	assert.Equal(t, "stale", got.Status.Name())
	assert.Equal(t, "acknowledged", got.Status.(model.FindingStale).Was.Name(), "an acknowledged finding is restored to acknowledged")

	again, err := f.db.StaleFoundryFinding(ctx, f.ontology.ID, fingerprint("i1"), model.StaleTimePassed{})
	require.NoError(t, err)
	assert.Equal(t, "data_changed", again.Status.(model.FindingStale).Reason.Code(), "a stale finding keeps its first reason")

	_, err = f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("i1"), id26("U1"), findings.Dismiss{Magnitude: 0.5})
	require.NoError(t, err)
	dismissed, err := f.db.StaleFoundryFinding(ctx, f.ontology.ID, fingerprint("i1"), model.StaleTimePassed{})
	require.NoError(t, err)
	assert.Equal(t, "dismissed", dismissed.Status.Name(), "a dismissed finding stays dismissed")

	_, err = f.db.StaleFoundryFinding(ctx, f.ontology.ID, fingerprint("nothing"), model.StaleTimePassed{})
	assert.ErrorIs(t, err, store.ErrNotFound)
}

// A lead is found by its subject's entity id even when its hash is of an identity (a domain), while it is open.
func TestListFoundryFindingsBySubjectEntityID(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "SB1")
	goal := id26("G-SB1")
	f.claim(t, "w1", "R-SB1")
	f.publish(t, "w1", "R-SB1",
		lead(t, "l1", goal, "company-1", 0.9, func(w *store.FoundryFindingWrite) {
			w.Subject.Hash = store.FoundrySubjectHash("Company", "acme.example")
		}),
		lead(t, "l2", goal, "company-2", 0.8))
	f.finishRun(t, "w1", "R-SB1")
	find := func(ty, id string) []string {
		page, _, err := f.db.ListFoundryFindings(ctx, model.FoundryFindingsFilter{OntologyID: f.ontology.ID, SubjectType: ty, SubjectID: id})
		require.NoError(t, err)
		return fingerprints(page)
	}
	assert.Equal(t, []string{fingerprint("l1")}, find("Company", "company-1"), "by the entity id")
	assert.Equal(t, []string{fingerprint("l1")}, find("Company", "acme.example"), "by the identity")
	assert.Equal(t, []string{fingerprint("l2")}, find("Company", "company-2"), "the identity is the id when the criteria name none")
	assert.Empty(t, find("Person", "company-1"), "the type matters")
	assert.Empty(t, find("Company", "company-3"))

	notFit := model.DismissNotAFit
	_, err := f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("l1"), id26("U1"), findings.Dismiss{Reason: &notFit})
	require.NoError(t, err)
	assert.Empty(t, find("Company", "company-1"), "a dismissed lead keeps no entity id")
	assert.Equal(t, []string{fingerprint("l1")}, find("Company", "acme.example"), "only its hash")
}

// A detector finding keeps the identities of the signals it rests on, and they come back with its state.
func TestFoundryFindingIdentities(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "ID1")
	f.claim(t, "w1", "R-ID1")
	f.publish(t, "w1", "R-ID1",
		insight(t, "d1", func(w *store.FoundryFindingWrite) { w.Identities = []byte(`["count|Deal","breaks|Deal|c"]`) }),
		insight(t, "d2"))
	f.finishRun(t, "w1", "R-ID1")
	states, err := f.db.ListFoundryFindingStates(ctx, f.ontology.ID)
	require.NoError(t, err)
	got := map[string][]string{}
	for _, s := range states {
		got[s.Fingerprint] = s.Identities
	}
	assert.Equal(t, []string{"count|Deal", "breaks|Deal|c"}, got[fingerprint("d1")])
	assert.Empty(t, got[fingerprint("d2")])
	assert.Equal(t, []string{"count|Deal", "breaks|Deal|c"}, f.finding(t, "d1").Identities)
}
