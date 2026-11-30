package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func (f findingsFixture) goal(tag string, kind model.FindingGoalKind) *model.FoundryGoal {
	return &model.FoundryGoal{ID: id26("G-" + tag), WorkspaceID: f.ontology.WorkspaceID, OntologyID: f.ontology.ID, Text: "goal " + tag, Kind: kind, CreatedBy: id26("U1")}
}

func hunt(criteria string) model.GoalHunt { return model.GoalHunt{CriteriaJSON: []byte(criteria)} }

func TestFoundryGoals(t *testing.T) {
	ctx := context.Background()

	t.Run("goals of the three kinds", func(t *testing.T) {
		f := newFindingsFixture(t, "GL1")
		by := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("a", model.GoalUnmeasured{})))
		time.Sleep(2 * time.Millisecond)
		require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("b", model.GoalMetric{Query: []byte(`{"q": 1}`), Pointer: "/count", Target: &model.GoalTarget{Value: "12.5", Direction: model.GoalIncrease, By: &by}})))
		time.Sleep(2 * time.Millisecond)
		require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("c", hunt(`{"subject": "Company"}`))))
		goals, err := f.db.ListFoundryGoals(ctx, f.ontology.ID, false)
		require.NoError(t, err)
		require.Len(t, goals, 3)
		assert.IsType(t, model.GoalUnmeasured{}, goals[0].Kind)
		m := goals[1].Kind.(model.GoalMetric)
		assert.Equal(t, "/count", m.Pointer)
		assert.Equal(t, model.GoalIncrease, m.Target.Direction)
		assert.Equal(t, "12.500000", m.Target.Value)
		assert.True(t, by.Equal(*m.Target.By))
		h := goals[2].Kind.(model.GoalHunt)
		assert.JSONEq(t, `{"subject": "Company"}`, string(h.CriteriaJSON))
		assert.Equal(t, uint32(1), h.Rev, "a hunt starts at revision 1")
		require.NotNil(t, goals[2].HuntDueAt)
		assert.WithinDuration(t, time.Now().Add(2*time.Minute), *goals[2].HuntDueAt, 20*time.Second)
		assert.Nil(t, goals[0].HuntDueAt)
		_, reason, _, _, err := owedOf(ctx, f.db, f.ontology.ID)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFindingsFull, reason, "the load's full run is wider than the hunt")
		got, err := f.db.GetFoundryGoal(ctx, f.ontology.ID, goals[1].ID)
		require.NoError(t, err)
		assert.Equal(t, goals[1].Text, got.Text)
		_, err = f.db.GetFoundryGoal(ctx, f.ontology.ID, id26("G-none"))
		assert.ErrorIs(t, err, store.ErrNotFound)

		// Bad goals: a metric with no query, a hunt with no criteria, an ontology that is not live.
		assert.Error(t, f.db.CreateFoundryGoal(ctx, f.goal("x", model.GoalMetric{Pointer: "/count"})))
		assert.Error(t, f.db.CreateFoundryGoal(ctx, f.goal("x", model.GoalMetric{Query: []byte(`{}`)})))
		assert.Error(t, f.db.CreateFoundryGoal(ctx, f.goal("x", model.GoalHunt{})))
		other := f.goal("y", model.GoalUnmeasured{})
		other.OntologyID = id26("FO-nobody")
		assert.ErrorIs(t, f.db.CreateFoundryGoal(ctx, other), store.ErrNotFound)
		blank := f.goal("z", model.GoalUnmeasured{})
		blank.Text = "  "
		assert.Error(t, f.db.CreateFoundryGoal(ctx, blank), "the CHECK refuses a blank text")
	})

	t.Run("ten active goals an ontology, three hunts a workspace", func(t *testing.T) {
		a := newFindingsFixture(t, "GL2a")
		for i := range 10 {
			require.NoError(t, a.db.CreateFoundryGoal(ctx, a.goal(fmt.Sprintf("m%d", i), model.GoalUnmeasured{})))
		}
		assert.ErrorIs(t, a.db.CreateFoundryGoal(ctx, a.goal("x", model.GoalUnmeasured{})), store.ErrLimitExceeded)
		// An archived goal makes room.
		require.NoError(t, a.db.ArchiveFoundryGoal(ctx, a.ontology.WorkspaceID, a.ontology.ID, id26("G-m0")))
		require.NoError(t, a.db.CreateFoundryGoal(ctx, a.goal("x", model.GoalUnmeasured{})))

		b := a.another(t, "GL2b")
		require.NoError(t, b.db.CreateFoundryGoal(ctx, b.goal("h1", hunt(`{"c":1}`))))
		require.NoError(t, b.db.CreateFoundryGoal(ctx, b.goal("h2", hunt(`{"c":2}`))))
		c := a.another(t, "GL2c")
		require.NoError(t, c.db.CreateFoundryGoal(ctx, c.goal("h3", hunt(`{"c":3}`))))
		assert.ErrorIs(t, c.db.CreateFoundryGoal(ctx, c.goal("h4", hunt(`{"c":4}`))), store.ErrLimitExceeded, "three hunts in the workspace, across its ontologies")
		require.NoError(t, c.db.CreateFoundryGoal(ctx, c.goal("mm", model.GoalMetric{Query: []byte(`{}`), Pointer: "/count"})), "a metric is no hunt")
		// An archived hunt makes room for another workspace-wide.
		require.NoError(t, b.db.ArchiveFoundryGoal(ctx, b.ontology.WorkspaceID, b.ontology.ID, id26("G-h1")))
		require.NoError(t, c.db.CreateFoundryGoal(ctx, c.goal("h4", hunt(`{"c":4}`))))
		// Another workspace is not counted.
		other := newFindingsFixture(t, "GL2d")
		require.NoError(t, other.db.CreateFoundryGoal(ctx, other.goal("o1", hunt(`{"c":1}`))))
	})

	t.Run("two replicas creating the last hunt: one wins", func(t *testing.T) {
		a := newFindingsFixture(t, "GL3a")
		b := a.another(t, "GL3b")
		require.NoError(t, a.db.CreateFoundryGoal(ctx, a.goal("h1", hunt(`{"c":1}`))))
		require.NoError(t, a.db.CreateFoundryGoal(ctx, a.goal("h2", hunt(`{"c":2}`))))
		errs := make(chan error, 4)
		for i := range 4 {
			go func() {
				db := store.NewMySQL(testDB, hostWorkspaces{})
				g := b.goal(fmt.Sprintf("r%d", i), hunt(`{"c":9}`))
				errs <- db.CreateFoundryGoal(ctx, g)
			}()
		}
		var ok, full int
		for range 4 {
			switch err := <-errs; {
			case err == nil:
				ok++
			case assert.ErrorIs(t, err, store.ErrLimitExceeded):
				full++
			}
		}
		assert.Equal(t, 1, ok)
		assert.Equal(t, 3, full)
	})

	t.Run("updates: criteria bump the revision and the hunt is due soon", func(t *testing.T) {
		f := newFindingsFixture(t, "GL4")
		require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("h", hunt(`{"c": 1}`))))
		require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("m", model.GoalMetric{Query: []byte(`{}`), Pointer: "/count"})))
		require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("u", model.GoalUnmeasured{})))
		ws, ont := f.ontology.WorkspaceID, f.ontology.ID
		_, err := testDB.Exec(`UPDATE foundry_goals SET hunt_due_at=NOW(6) + INTERVAL 5 DAY, hunt_cursor='{"k":1}' WHERE id=?`, id26("G-h"))
		require.NoError(t, err)

		text := "new words"
		g, err := f.db.UpdateFoundryGoal(ctx, ws, ont, id26("G-h"), model.FoundryGoalUpdate{Text: &text})
		require.NoError(t, err)
		assert.Equal(t, text, g.Text)
		assert.Equal(t, uint32(1), g.Kind.(model.GoalHunt).Rev, "words alone change no criteria")
		assert.Greater(t, time.Until(*g.HuntDueAt), 4*24*time.Hour)

		// The same criteria written differently are the same criteria.
		g, err = f.db.UpdateFoundryGoal(ctx, ws, ont, id26("G-h"), model.FoundryGoalUpdate{Kind: hunt(`{"c":1}`)})
		require.NoError(t, err)
		assert.Equal(t, uint32(1), g.Kind.(model.GoalHunt).Rev)

		one := uint32(1)
		g, err = f.db.UpdateFoundryGoal(ctx, ws, ont, id26("G-h"), model.FoundryGoalUpdate{Kind: hunt(`{"c":2}`), ExpectRev: &one})
		require.NoError(t, err)
		assert.Equal(t, uint32(2), g.Kind.(model.GoalHunt).Rev)
		assert.Less(t, time.Until(*g.HuntDueAt), 3*time.Minute)
		assert.NotNil(t, g.H1DueAt)
		assert.Empty(t, g.HuntCursor, "a new revision starts the pass over")
		_, err = f.db.UpdateFoundryGoal(ctx, ws, ont, id26("G-h"), model.FoundryGoalUpdate{Kind: hunt(`{"c":3}`), ExpectRev: &one})
		assert.ErrorIs(t, err, store.ErrConflict, "the criteria moved since the dry run")

		// Variants, with the criteria they were made for.
		v := []byte(`{"pending":[]}`)
		vv := json.RawMessage(v)
		g, err = f.db.UpdateFoundryGoal(ctx, ws, ont, id26("G-h"), model.FoundryGoalUpdate{Variants: &vv})
		require.NoError(t, err)
		assert.JSONEq(t, string(v), string(g.Variants))

		// A goal's kind never changes, except from none.
		_, err = f.db.UpdateFoundryGoal(ctx, ws, ont, id26("G-h"), model.FoundryGoalUpdate{Kind: model.GoalMetric{Query: []byte(`{}`), Pointer: "/count"}})
		assert.Error(t, err)
		_, err = f.db.UpdateFoundryGoal(ctx, ws, ont, id26("G-m"), model.FoundryGoalUpdate{Kind: hunt(`{"c":1}`)})
		assert.Error(t, err)
		_, err = f.db.UpdateFoundryGoal(ctx, ws, ont, id26("G-m"), model.FoundryGoalUpdate{Kind: model.GoalUnmeasured{}})
		assert.Error(t, err)
		g, err = f.db.UpdateFoundryGoal(ctx, ws, ont, id26("G-u"), model.FoundryGoalUpdate{Kind: hunt(`{"c":5}`)})
		require.NoError(t, err)
		assert.Equal(t, uint32(1), g.Kind.(model.GoalHunt).Rev, "an unmeasured goal becomes a hunt")
		assert.NotNil(t, g.HuntDueAt)
		g, err = f.db.UpdateFoundryGoal(ctx, ws, ont, id26("G-m"), model.FoundryGoalUpdate{Kind: model.GoalMetric{Query: []byte(`{"q":2}`), Pointer: "/value"}})
		require.NoError(t, err)
		assert.Equal(t, "/value", g.Kind.(model.GoalMetric).Pointer)

		// Not yours, and not there.
		_, err = f.db.UpdateFoundryGoal(ctx, id26("other-ws"), ont, id26("G-h"), model.FoundryGoalUpdate{Text: &text})
		assert.ErrorIs(t, err, store.ErrNotFound)
		_, err = f.db.UpdateFoundryGoal(ctx, ws, ont, id26("G-none"), model.FoundryGoalUpdate{Text: &text})
		assert.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("a hunt that becomes a goal past the cap is refused", func(t *testing.T) {
		a := newFindingsFixture(t, "GL5")
		for i := range 3 {
			require.NoError(t, a.db.CreateFoundryGoal(ctx, a.goal(fmt.Sprintf("h%d", i), hunt(fmt.Sprintf(`{"c":%d}`, i)))))
		}
		require.NoError(t, a.db.CreateFoundryGoal(ctx, a.goal("u", model.GoalUnmeasured{})))
		_, err := a.db.UpdateFoundryGoal(ctx, a.ontology.WorkspaceID, a.ontology.ID, id26("G-u"), model.FoundryGoalUpdate{Kind: hunt(`{"c":9}`)})
		assert.ErrorIs(t, err, store.ErrLimitExceeded)
	})
}

// Archiving a goal is one transaction: its open leads go stale, its dismissed
// leads are deleted, its hypotheses are dropped and its hunt stops.
func TestFoundryGoalArchive(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "GA1")
	goal, other := id26("G-GA1"), id26("G-GA1-other")
	require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("GA1", hunt(`{"c":1}`))))
	require.NoError(t, f.db.CreateFoundryGoal(ctx, &model.FoundryGoal{ID: other, WorkspaceID: f.ontology.WorkspaceID, OntologyID: f.ontology.ID, Text: "keep", Kind: model.GoalUnmeasured{}}))
	f.claim(t, "w1", "R-GA1")
	f.publish(t, "w1", "R-GA1", lead(t, "l1", goal, "a.com", 0.8), lead(t, "l2", goal, "b.com", 0.7), lead(t, "l3", goal, "c.com", 0.6),
		lead(t, "k1", other, "k.com", 0.5), insight(t, "i1", func(w *store.FoundryFindingWrite) { w.GoalID = goal }))
	notFit := model.DismissNotAFit
	_, err := f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("l3"), id26("U1"), findings.Dismiss{Reason: &notFit})
	require.NoError(t, err)
	_, err = f.db.DecideFoundryFinding(ctx, f.ontology.ID, fingerprint("l2"), id26("U1"), findings.Acknowledge{})
	require.NoError(t, err)
	sid := fmt.Sprintf("%064d", 7)
	h1 := hypothesis(f, "h1", sid, model.HypWatching{})
	h2 := hypothesis(f, "h2", sid, model.HypDismissed{At: time.Now().UTC(), MagnitudeAt: 0.1})
	h3 := hypothesis(f, "h3", sid, model.HypWatching{})
	for _, h := range []*model.FoundryFindingsHypothesis{&h1, &h2} {
		h.GoalID = &goal
	}
	require.NoError(t, f.db.SaveFoundryFindingHypotheses(ctx, "w1", id26("R-GA1"), []model.FoundryFindingsHypothesis{h1, h2, h3}))
	_, err = testDB.Exec(`UPDATE foundry_goals SET hunt_cursor='{"k":1}', variants_json='{}' WHERE id=?`, goal)
	require.NoError(t, err)

	require.NoError(t, f.db.ArchiveFoundryGoal(ctx, f.ontology.WorkspaceID, f.ontology.ID, goal))

	g, err := f.db.GetFoundryGoal(ctx, f.ontology.ID, goal)
	require.NoError(t, err)
	assert.True(t, g.Archived)
	assert.Nil(t, g.HuntDueAt)
	assert.Nil(t, g.H1DueAt)
	assert.Empty(t, g.HuntCursor)
	assert.Empty(t, g.Variants)
	for _, tag := range []string{"l1", "l2"} {
		st, ok := f.finding(t, tag).Status.(model.FindingStale)
		require.True(t, ok, tag)
		assert.Equal(t, "goal_archived", st.Reason.Code())
	}
	assert.Equal(t, "acknowledged", f.finding(t, "l2").Status.(model.FindingStale).Was.Name())
	_, err = f.db.GetFoundryFinding(ctx, f.ontology.ID, fingerprint("l3"))
	assert.ErrorIs(t, err, store.ErrNotFound, "its dismissed lead is deleted")
	assert.Equal(t, "new", f.finding(t, "k1").Status.Name(), "another goal's lead stays")
	assert.Equal(t, "stale", f.finding(t, "i1").Status.Name(), "what it ranked goes with it")
	hyps, err := f.db.ListFoundryFindingHypotheses(ctx, f.ontology.ID)
	require.NoError(t, err)
	states := map[string]string{}
	for _, h := range hyps {
		states[h.Fingerprint] = h.State.Name()
	}
	assert.Equal(t, map[string]string{fingerprint("h1"): "dropped", fingerprint("h3"): "watching"}, states, "its dismissed one is deleted, another goal's stays")
	assert.Equal(t, model.HypDropped{Reason: model.DropGoalArchived, At: hyps[0].State.(model.HypDropped).At}, hyps[0].State)
	assert.ErrorIs(t, f.db.ArchiveFoundryGoal(ctx, f.ontology.WorkspaceID, f.ontology.ID, goal), store.ErrNotFound, "archived once")
	assert.ErrorIs(t, f.db.ArchiveFoundryGoal(ctx, f.ontology.WorkspaceID, f.ontology.ID, id26("G-none")), store.ErrNotFound)
	_, err = f.db.UpdateFoundryGoal(ctx, f.ontology.WorkspaceID, f.ontology.ID, goal, model.FoundryGoalUpdate{})
	assert.ErrorIs(t, err, store.ErrNotFound)
	active, _ := f.db.ListFoundryGoals(ctx, f.ontology.ID, false)
	all, _ := f.db.ListFoundryGoals(ctx, f.ontology.ID, true)
	assert.Len(t, active, 1)
	assert.Len(t, all, 2)
}

func TestFoundryHunts(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "HU1")
	require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("a", hunt(`{"c":1}`))))
	require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("b", hunt(`{"c":2}`))))
	require.NoError(t, f.db.CreateFoundryGoal(ctx, f.goal("m", model.GoalUnmeasured{})))
	due, err := f.db.DueFoundryHunts(ctx, f.ontology.ID, 10)
	require.NoError(t, err)
	assert.Empty(t, due, "not due for two minutes")
	_, err = testDB.Exec(`UPDATE foundry_goals SET hunt_due_at=NOW(6) - INTERVAL 2 HOUR WHERE id=?`, id26("G-a"))
	require.NoError(t, err)
	_, err = testDB.Exec(`UPDATE foundry_goals SET h1_due_at=NOW(6) - INTERVAL 1 HOUR WHERE id=?`, id26("G-b"))
	require.NoError(t, err)
	due, err = f.db.DueFoundryHunts(ctx, f.ontology.ID, 10)
	require.NoError(t, err)
	require.Len(t, due, 2)
	assert.Equal(t, id26("G-a"), due[0].Goal.ID, "the most overdue first")
	assert.True(t, due[0].Weekly, "its weekly slot has come: the hunter's turn")
	assert.False(t, due[1].Weekly, "only its criteria pass is due")
	due, _ = f.db.DueFoundryHunts(ctx, f.ontology.ID, 1)
	assert.Len(t, due, 1)

	f.claim(t, "w1", "R-HU1")
	mark, cursor := json.RawMessage(`{"rev":1}`), json.RawMessage(`{"after":"2026-01-01"}`)
	variants := json.RawMessage(`{"pending":[1]}`)
	replaced, err := f.db.FinishFoundryHunt(ctx, "w1", id26("R-HU1"), model.FoundryHuntFinish{GoalID: id26("G-a"), Last: []byte(`{"outcome":"ran"}`), Mark: &mark, Cursor: &cursor, Weekly: true,
		Variants: &variants, VariantsWas: nil})
	require.NoError(t, err)
	assert.True(t, replaced)
	g, err := f.db.GetFoundryGoal(ctx, f.ontology.ID, id26("G-a"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"outcome":"ran"}`, string(g.LastHunt))
	assert.JSONEq(t, `{"rev":1}`, string(g.HuntMark))
	assert.JSONEq(t, `{"after":"2026-01-01"}`, string(g.HuntCursor))
	assert.Equal(t, id26("R-HU1"), g.LastHuntRunID)
	assert.Nil(t, g.H1DueAt)
	assert.Greater(t, time.Until(*g.HuntDueAt), 23*time.Hour, "the next weekly slot")
	assert.Less(t, time.Until(*g.HuntDueAt), 8*24*time.Hour)
	assert.Equal(t, g.HuntDueAt.UTC().Weekday(), store.FoundryHuntSlot(g.ID, time.Now().Add(24*time.Hour)).Weekday())

	// A pass that could not run says so and stays due.
	_, err = f.db.FinishFoundryHunt(ctx, "w1", id26("R-HU1"), model.FoundryHuntFinish{GoalID: id26("G-b"), Last: []byte(`{"outcome":"paused"}`), StillDue: true})
	require.NoError(t, err)
	g, err = f.db.GetFoundryGoal(ctx, f.ontology.ID, id26("G-b"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"outcome":"paused"}`, string(g.LastHunt))
	assert.NotNil(t, g.H1DueAt, "its criteria pass is still owed")

	// A person confirmed a variant meanwhile: theirs stays.
	_, err = testDB.Exec(`UPDATE foundry_goals SET variants_json='{"pending":[]}' WHERE id=?`, id26("G-a"))
	require.NoError(t, err)
	newer := json.RawMessage(`{"pending":[1,2]}`)
	replaced, err = f.db.FinishFoundryHunt(ctx, "w1", id26("R-HU1"), model.FoundryHuntFinish{GoalID: id26("G-a"), Last: []byte(`{}`), Variants: &newer, VariantsWas: variants})
	require.NoError(t, err)
	assert.False(t, replaced)
	g, _ = f.db.GetFoundryGoal(ctx, f.ontology.ID, id26("G-a"))
	assert.JSONEq(t, `{"pending":[]}`, string(g.Variants))

	// A pass of a goal that is no hunt of this ontology, or of a run that is no longer ours.
	_, err = f.db.FinishFoundryHunt(ctx, "w1", id26("R-HU1"), model.FoundryHuntFinish{GoalID: id26("G-m"), Last: []byte(`{}`)})
	assert.ErrorIs(t, err, store.ErrNotFound)
	_, err = f.db.FinishFoundryHunt(ctx, "w2", id26("R-HU1"), model.FoundryHuntFinish{GoalID: id26("G-a"), Last: []byte(`{}`)})
	assert.ErrorIs(t, err, store.ErrStale)

	// The slots spread goals over the week, deterministically.
	slots := map[time.Duration]bool{}
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	for i := range 40 {
		id := id26(fmt.Sprintf("G-slot-%d", i))
		s := store.FoundryHuntSlot(id, now)
		assert.True(t, s.After(now))
		assert.LessOrEqual(t, s.Sub(now), 7*24*time.Hour)
		assert.Equal(t, s, store.FoundryHuntSlot(id, now))
		slots[s.Sub(now)] = true
	}
	assert.Greater(t, len(slots), 30)
}

func TestFoundryFindingsSettings(t *testing.T) {
	ctx := context.Background()
	f := newFindingsFixture(t, "ST1")
	ws := f.ontology.WorkspaceID
	got, err := f.db.GetFoundryFindingsSettings(ctx, ws)
	require.NoError(t, err)
	assert.True(t, got.Enabled, "on by default")
	assert.False(t, got.AgentEnabled)
	assert.Nil(t, got.MonthlyUSDMicros)
	capMicros := int64(5_000_000)
	require.NoError(t, f.db.SetFoundryFindingsSettings(ctx, &model.FoundryFindingsSettings{WorkspaceID: ws, Enabled: true, AgentEnabled: true, MonthlyUSDMicros: &capMicros,
		MutedFamilies: []model.FindingFamily{model.FamilyMix, model.FamilyHub}, UpdatedBy: id26("U1")}))
	got, err = f.db.GetFoundryFindingsSettings(ctx, ws)
	require.NoError(t, err)
	assert.True(t, got.AgentEnabled)
	assert.Equal(t, capMicros, *got.MonthlyUSDMicros)
	assert.Equal(t, []model.FindingFamily{model.FamilyMix, model.FamilyHub}, got.MutedFamilies)
	assert.Equal(t, id26("U1"), got.UpdatedBy)
	require.NoError(t, f.db.SetFoundryFindingsSettings(ctx, &model.FoundryFindingsSettings{WorkspaceID: ws, Enabled: false}))
	got, _ = f.db.GetFoundryFindingsSettings(ctx, ws)
	assert.False(t, got.Enabled)
	assert.Nil(t, got.MonthlyUSDMicros)
	assert.Empty(t, got.MutedFamilies)
	negative := int64(-1)
	assert.Error(t, f.db.SetFoundryFindingsSettings(ctx, &model.FoundryFindingsSettings{WorkspaceID: ws, MonthlyUSDMicros: &negative}))
}
