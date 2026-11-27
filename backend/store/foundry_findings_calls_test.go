package store_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func (f findingsFixture) call(kind model.FoundryFindingsCallKind, user, subject string) error {
	return f.db.ReserveFoundryFindingCall(context.Background(), model.FoundryFindingsCall{Kind: kind, WorkspaceID: f.ontology.WorkspaceID, OntologyID: f.ontology.ID, UserID: user, Subject: subject})
}

func TestReserveFoundryFindingCall(t *testing.T) {
	ctx := context.Background()

	t.Run("a hunt draft: 5 an hour per person, 20 a day per workspace", func(t *testing.T) {
		f := newFindingsFixture(t, "CL1")
		for range 5 {
			require.NoError(t, f.call(model.FoundryFindingsCallDraft, "U1", ""))
		}
		err := f.call(model.FoundryFindingsCallDraft, "U1", "")
		assert.ErrorIs(t, err, store.ErrLimitExceeded)
		var limited *store.FoundryFindingCallLimited
		require.True(t, errors.As(err, &limited))
		assert.Equal(t, model.FoundryFindingsCallDraft, limited.Kind)
		assert.Greater(t, limited.Retry, 59*time.Minute)
		assert.LessOrEqual(t, limited.Retry, time.Hour)
		require.NoError(t, f.call(model.FoundryFindingsCallDraft, "U2", ""), "another person has their own")

		// The hour passes for U1: their oldest calls age out, one at a time.
		_, err = testDB.Exec(`UPDATE foundry_finding_calls SET at=NOW(6) - INTERVAL 61 MINUTE WHERE workspace_id=? AND user_id='U1' ORDER BY id LIMIT 2`, f.ontology.WorkspaceID)
		require.NoError(t, err)
		require.NoError(t, f.call(model.FoundryFindingsCallDraft, "U1", ""))
		require.NoError(t, f.call(model.FoundryFindingsCallDraft, "U1", ""))
		assert.ErrorIs(t, f.call(model.FoundryFindingsCallDraft, "U1", ""), store.ErrLimitExceeded)

		// 20 a day across people: 14 so far in this workspace (5 + 1 + 2 + the aged ones are counted by day).
		for i := range 20 {
			user := "V" + string(rune('a'+i))
			if err := f.call(model.FoundryFindingsCallDraft, user, ""); err != nil {
				assert.ErrorIs(t, err, store.ErrLimitExceeded)
				break
			}
		}
		assert.Equal(t, 20, count(t, `SELECT COUNT(*) FROM foundry_finding_calls WHERE workspace_id=? AND kind='draft'`, f.ontology.WorkspaceID), "never more than 20 a day")
		other := newFindingsFixture(t, "CL1b")
		require.NoError(t, other.call(model.FoundryFindingsCallDraft, "U1", ""), "another workspace has its own")
	})

	t.Run("a check: one in 5 minutes per finding, 12 an hour per ontology", func(t *testing.T) {
		f := newFindingsFixture(t, "CL2")
		require.NoError(t, f.call(model.FoundryFindingsCallCheck, "U1", fingerprint("a")))
		assert.ErrorIs(t, f.call(model.FoundryFindingsCallCheck, "U2", fingerprint("a")), store.ErrLimitExceeded, "whoever asks, the finding was just checked")
		for i := range 11 {
			require.NoError(t, f.call(model.FoundryFindingsCallCheck, "U1", fingerprint(string(rune('b'+i)))))
		}
		assert.ErrorIs(t, f.call(model.FoundryFindingsCallCheck, "U1", fingerprint("z")), store.ErrLimitExceeded, "12 this hour")
		// The same finding after 5 minutes: only the ontology's hour binds.
		_, err := testDB.Exec(`UPDATE foundry_finding_calls SET at=NOW(6) - INTERVAL 6 MINUTE WHERE ontology_id=? AND subject=?`, f.ontology.ID, fingerprint("a"))
		require.NoError(t, err)
		assert.ErrorIs(t, f.call(model.FoundryFindingsCallCheck, "U1", fingerprint("a")), store.ErrLimitExceeded)
		_, err = testDB.Exec(`UPDATE foundry_finding_calls SET at=NOW(6) - INTERVAL 61 MINUTE WHERE ontology_id=? AND subject=?`, f.ontology.ID, fingerprint("b"))
		require.NoError(t, err)
		require.NoError(t, f.call(model.FoundryFindingsCallCheck, "U1", fingerprint("a")))
	})

	t.Run("a call must be whole", func(t *testing.T) {
		f := newFindingsFixture(t, "CL3")
		assert.Error(t, f.call("vote", "U1", ""))
		assert.Error(t, f.call(model.FoundryFindingsCallDraft, "", ""))
		assert.Error(t, f.call(model.FoundryFindingsCallDraft, "U1", "x"), "a draft has no subject")
		assert.Error(t, f.call(model.FoundryFindingsCallCheck, "U1", ""), "a check needs its finding")
		assert.Error(t, f.call(model.FoundryFindingsCallDiscover, "U1", ""), "Hunt now needs its goal")
		assert.Equal(t, 0, count(t, `SELECT COUNT(*) FROM foundry_finding_calls WHERE ontology_id=?`, f.ontology.ID))
	})

	t.Run("two replicas never pass the limit", func(t *testing.T) {
		f := newFindingsFixture(t, "CL4")
		var ok atomic.Int64
		var wg sync.WaitGroup
		for range 12 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				replica := store.NewMySQL(testDB, hostWorkspaces{})
				err := replica.ReserveFoundryFindingCall(ctx, model.FoundryFindingsCall{Kind: model.FoundryFindingsCallDraft, WorkspaceID: f.ontology.WorkspaceID, OntologyID: f.ontology.ID, UserID: "U1"})
				if err == nil {
					ok.Add(1)
				} else {
					assert.ErrorIs(t, err, store.ErrLimitExceeded)
				}
			}()
		}
		wg.Wait()
		assert.Equal(t, int64(5), ok.Load())
	})

	t.Run("old calls are forgotten", func(t *testing.T) {
		f := newFindingsFixture(t, "CL5")
		require.NoError(t, f.call(model.FoundryFindingsCallDraft, "U1", ""))
		_, err := testDB.Exec(`UPDATE foundry_finding_calls SET at=NOW(6) - INTERVAL 3 DAY WHERE ontology_id=?`, f.ontology.ID)
		require.NoError(t, err)
		require.NoError(t, f.call(model.FoundryFindingsCallDraft, "U1", ""))
		assert.Equal(t, 1, count(t, `SELECT COUNT(*) FROM foundry_finding_calls WHERE ontology_id=?`, f.ontology.ID))
	})
}

func TestRequestFoundryFindingsRun(t *testing.T) {
	ctx := context.Background()

	t.Run("a run asked for is manual, due now, once an hour", func(t *testing.T) {
		f := newFindingsFixture(t, "RQ1")
		got, err := f.db.RequestFoundryFindingsRun(ctx, f.ontology.WorkspaceID, f.ontology.ID, "U1", "")
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFindingsFull, owedReason(t, f), "the load's full run is wider, and earlier now")
		assert.Equal(t, model.FoundryFindingsManual, got.Reason)
		assert.WithinDuration(t, time.Now(), got.Due, 10*time.Second)
		var viewed time.Time
		require.NoError(t, testDB.QueryRow(`SELECT viewed_at FROM foundry_finding_owed WHERE ontology_id=?`, f.ontology.ID).Scan(&viewed))
		assert.WithinDuration(t, time.Now(), viewed, 10*time.Second, "asking for a run is a look at the ontology: its hunter may run")
		_, err = f.db.RequestFoundryFindingsRun(ctx, f.ontology.WorkspaceID, f.ontology.ID, "U2", "")
		assert.ErrorIs(t, err, store.ErrLimitExceeded)
		claim := f.claimDue(t, "w1", "R-RQ1")
		assert.Equal(t, model.FoundryFindingsFull, claim.Reason)

		_, err = f.db.RequestFoundryFindingsRun(ctx, f.ontology.WorkspaceID, id26("FO-nobody"), "U1", "")
		assert.ErrorIs(t, err, store.ErrNotFound)
		_, err = f.db.RequestFoundryFindingsRun(ctx, id26("other-ws"), f.ontology.ID, "U1", "")
		assert.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("Hunt now makes the goal's pass and hunter due, once a day per goal", func(t *testing.T) {
		f := newFindingsFixture(t, "RQ2")
		require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("h", hunt(`{"c":1}`))))
		require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("i", hunt(`{"c":2}`))))
		require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("m", model.GoalMetric{Query: []byte(`{}`), Pointer: "/count"})))
		_, err := f.db.RequestFoundryFindingsRun(ctx, f.ontology.WorkspaceID, f.ontology.ID, "U1", id26("G-m"))
		assert.ErrorIs(t, err, store.ErrNotFound, "a metric is no hunt")
		_, err = f.db.RequestFoundryFindingsRun(ctx, f.ontology.WorkspaceID, f.ontology.ID, "U1", id26("G-none"))
		assert.ErrorIs(t, err, store.ErrNotFound)
		assert.Equal(t, 0, count(t, `SELECT COUNT(*) FROM foundry_finding_calls WHERE ontology_id=?`, f.ontology.ID), "a refused request counts nothing")

		got, err := f.db.RequestFoundryFindingsRun(ctx, f.ontology.WorkspaceID, f.ontology.ID, "U1", id26("G-h"))
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFindingsHunt, got.Reason)
		due, err := f.db.DueFoundryHunts(ctx, f.ontology.ID, 10)
		require.NoError(t, err)
		require.Len(t, due, 1)
		assert.Equal(t, id26("G-h"), due[0].Goal.ID)
		assert.True(t, due[0].Weekly, "the hunter's turn too")
		_, err = f.db.RequestFoundryFindingsRun(ctx, f.ontology.WorkspaceID, f.ontology.ID, "U2", id26("G-h"))
		assert.ErrorIs(t, err, store.ErrLimitExceeded)
		_, err = f.db.RequestFoundryFindingsRun(ctx, f.ontology.WorkspaceID, f.ontology.ID, "U2", id26("G-i"))
		assert.NoError(t, err, "another goal has its own day")

		// Archived: no longer a hunt to ask for.
		require.NoError(t, f.db.ArchiveFoundryGoal(ctx, f.ontology.WorkspaceID, f.ontology.ID, id26("G-i")))
		_, err = f.db.RequestFoundryFindingsRun(ctx, f.ontology.WorkspaceID, f.ontology.ID, "U2", id26("G-i"))
		assert.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("a run asked for while held waits for the purge", func(t *testing.T) {
		f := newFindingsFixture(t, "RQ3")
		_, err := testDB.Exec(`UPDATE foundry_finding_owed SET held='enrichment_purge' WHERE ontology_id=?`, f.ontology.ID)
		require.NoError(t, err)
		_, err = f.db.RequestFoundryFindingsRun(ctx, f.ontology.WorkspaceID, f.ontology.ID, "U1", "")
		require.NoError(t, err)
		o, err := f.db.FoundryFindingsOwed(ctx, f.ontology.ID)
		require.NoError(t, err)
		assert.True(t, o.Held)
		none, err := f.db.ClaimFoundryFindingRun(ctx, "w1", id26("R-RQ3"), time.Minute)
		require.NoError(t, err)
		assert.Nil(t, none)
	})
}

func owedReason(t *testing.T, f findingsFixture) model.FoundryFindingsReason {
	t.Helper()
	o, err := f.db.FoundryFindingsOwed(context.Background(), f.ontology.ID)
	require.NoError(t, err)
	return o.Reason
}

// claimDue claims the ontology's run, due as it is.
func (f findingsFixture) claimDue(t *testing.T, worker, run string) *model.FoundryFindingsClaim {
	t.Helper()
	_, err := testDB.Exec(`UPDATE foundry_finding_owed SET due_at=LEAST(due_at, NOW(6)) WHERE ontology_id=?`, f.ontology.ID)
	require.NoError(t, err)
	return f.claim(t, worker, run)
}
