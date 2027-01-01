package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// planFixture is a workspace's ontology that plans are made on.
type planFixture struct {
	db    store.Store
	ws    string
	o     *model.FoundryOntology
	other *model.FoundryOntology
}

const planUser = "user-ada-00000000000000000"

func newPlanFixture(t *testing.T, tag string) *planFixture {
	t.Helper()
	db := newTestStore(t)
	ws := id26("PL-WS-" + tag)
	return &planFixture{db: db, ws: ws, o: sampleOntology(t, db, ws, "PL-"+tag), other: sampleOntology(t, db, ws, "PL-OTHER-"+tag)}
}

// twoEntries is core, then sales using it.
func twoEntries() model.DraftPlan {
	return model.DraftPlan{
		Goal: "Sales over customers",
		Entries: []model.PlanEntry{
			{Name: "core", Description: "Customers.", Uses: []string{}, Mode: model.PlanEntryDraft,
				Sources: []model.PlanSourceRef{{Source: model.PlanTable{ConnectorID: id26("PL-CONN"), Table: "public.customers"}}}},
			{Name: "sales", Description: "Orders.", Uses: []string{"core"}, Mode: model.PlanEntryDraft,
				Sources: []model.PlanSourceRef{{Source: model.PlanTable{ConnectorID: id26("PL-CONN"), Table: "public.orders"}}}},
		},
		LeftOut: []model.PlanLeftOut{},
	}
}

func (f *planFixture) newPlan(tag string) *model.OntologyPlan {
	return &model.OntologyPlan{
		ID: id26("PLAN-" + tag), WorkspaceID: f.ws, OntologyID: f.o.ID, Plan: twoEntries(), ReviewAfterFirst: true, CreatedByUserID: planUser,
		Estimate: &model.PlanEstimate{USDMicros: 500_000, CeilingUSDMicros: 750_000, Rates: model.PlanRates{USDMicrosPerUnit: 250_000, SecsPerUnit: 45}},
	}
}

// step is a draft step of plan at entry, over base ("" for none).
func (f *planFixture) step(tag, planID string, entry int, mode model.PlanStepMode, counted bool, base string) *model.OntologyGeneration {
	goal := "Draft " + tag
	return &model.OntologyGeneration{
		ID: id26("PSTEP-" + tag), WorkspaceID: f.ws, OntologyID: f.o.ID, Goal: &goal, RequestedByUserID: ptr(planUser),
		Input: model.OntologyGenerationInput{
			Tables:        []model.OntologyGenerationTable{{ConnectorID: id26("PL-CONN"), Table: "public.customers", SyncID: id26("PL-SYNC")}},
			BaseVersionID: base,
			Plan:          &model.OntologyPlanStep{PlanID: planID, Entry: entry, Mode: mode, Counted: counted},
			Scope:         &model.OntologyScope{Subgraph: "core", Description: "Customers.", Uses: []string{}, Sources: []string{"src_a"}},
		},
	}
}

// draft is a generation of the ontology o with no plan, in the fixture's
// workspace.
func (f *planFixture) draft(tag string, o *model.FoundryOntology) *model.OntologyGeneration {
	return &model.OntologyGeneration{
		ID: id26("PGEN-" + tag), WorkspaceID: f.ws, OntologyID: o.ID, RequestedByUserID: ptr(planUser),
		Input: model.OntologyGenerationInput{Tables: []model.OntologyGenerationTable{{ConnectorID: id26("PL-CONN"), Table: "t", SyncID: id26("PL-SYNC")}}},
	}
}

// proposal is a planning generation of the ontology.
func (f *planFixture) proposal(tag string, kind model.ProposeKind) *model.OntologyGeneration {
	gen := f.draft(tag, f.o)
	gen.Input.Propose = &model.OntologyPropose{Kind: kind, LoadWhenDone: true}
	return gen
}

// version is a step's agent draft whose definition ended as status.
func (f *planFixture) version(genID, tag, status string) *model.OntologyVersion {
	return &model.OntologyVersion{
		ID: id26("PVER-" + tag), WorkspaceID: f.ws, OntologyID: f.o.ID, Format: model.OntologyFormatAgentBundle, Source: model.OntologySourceGenerated,
		GenerationID: &genID, Definition: json.RawMessage(fmt.Sprintf(`{"format":"agent_bundle","status":%q}`, status)), DocumentSetIDs: &[]string{},
	}
}

// claim leases the generation id, which must be the only one due.
func (f *planFixture) claim(t *testing.T, id string) {
	t.Helper()
	claimed, err := f.db.ClaimOntologyGeneration(context.Background(), "worker-1", time.Minute, model.OntologyAnyLane, 100)
	require.NoError(t, err)
	require.NotNil(t, claimed)
	require.Equal(t, id, claimed.ID)
}

// confirm advances a proposed plan to running, queuing gen.
func (f *planFixture) confirm(t *testing.T, p *model.OntologyPlan, gen *model.OntologyGeneration) *model.OntologyPlan {
	t.Helper()
	out, err := f.db.AdvanceOntologyPlan(context.Background(), model.AdvanceArgs{
		PlanID: p.ID, From: []model.PlanState{model.PlanProposed}, Revision: p.Revision, Gen: gen, PerHour: 10,
		Update: model.PlanUpdate{State: model.PlanRunning, Confirm: true, DriverUserID: ptr(planUser), MaxUSDMicros: ptr(int64(750_000))},
	})
	require.NoError(t, err)
	return out
}

func TestOntologyPlans(t *testing.T) {
	ctx := context.Background()

	// A plan is created proposed and editable at its revision; a second
	// proposal replaces it; one running or holding refuses another.
	t.Run("creates, edits and replaces proposed plans", func(t *testing.T) {
		f := newPlanFixture(t, "CREATE")
		first := f.newPlan("A")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, first))
		assert.Equal(t, model.PlanProposed, first.State)
		require.NotNil(t, first.ExpiresAt)
		assert.WithinDuration(t, time.Now().Add(model.ProposedPlanTTL), *first.ExpiresAt, time.Minute)

		got, err := f.db.GetOntologyPlan(ctx, f.o.ID, first.ID)
		require.NoError(t, err)
		assert.Equal(t, twoEntries(), got.Plan)
		assert.Equal(t, first.Estimate, got.Estimate)
		assert.True(t, got.ReviewAfterFirst)
		assert.Nil(t, got.Hold)
		assert.Nil(t, got.BaseVersionID)
		assert.Equal(t, planUser, got.CreatedByUserID)
		live, err := f.db.LiveOntologyPlan(ctx, f.o.ID)
		require.NoError(t, err)
		assert.Equal(t, first.ID, live.ID)
		_, err = f.db.GetOntologyPlan(ctx, f.other.ID, first.ID)
		assert.ErrorIs(t, err, store.ErrNotFound, "a plan is read through its own ontology")
		_, err = f.db.LiveOntologyPlan(ctx, f.other.ID)
		assert.ErrorIs(t, err, store.ErrNotFound)

		edited := twoEntries()
		edited.Entries[1].Sources = append(edited.Entries[1].Sources, model.PlanSourceRef{Source: model.PlanSet{SetID: id26("PL-SET")}})
		after, err := f.db.UpdateOntologyPlan(ctx, model.OntologyPlanEdit{OntologyID: f.o.ID, PlanID: first.ID, Revision: 0, Plan: edited})
		require.NoError(t, err)
		assert.Equal(t, 1, after.Revision)
		assert.Equal(t, edited, after.Plan)
		assert.Nil(t, after.Estimate, "an edit's estimate replaces the plan's")
		_, err = f.db.UpdateOntologyPlan(ctx, model.OntologyPlanEdit{OntologyID: f.o.ID, PlanID: first.ID, Revision: 0, Plan: twoEntries()})
		assert.ErrorIs(t, err, store.ErrConflict, "a stale revision")
		_, err = f.db.UpdateOntologyPlan(ctx, model.OntologyPlanEdit{OntologyID: f.o.ID, PlanID: id26("PLAN-NONE"), Plan: twoEntries()})
		assert.ErrorIs(t, err, store.ErrNotFound)

		second := f.newPlan("B")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, second))
		replaced, err := f.db.GetOntologyPlan(ctx, f.o.ID, first.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PlanCancelled, replaced.State, "a newer proposal cancels the older")
		assert.Nil(t, replaced.ExpiresAt)
		assert.Equal(t, 2, replaced.Revision)
		_, err = f.db.UpdateOntologyPlan(ctx, model.OntologyPlanEdit{OntologyID: f.o.ID, PlanID: first.ID, Revision: 2, Plan: twoEntries()})
		assert.ErrorIs(t, err, store.ErrConflict, "only a proposed plan is edited")

		f.confirm(t, second, nil)
		assert.ErrorIs(t, f.db.CreateOntologyPlan(ctx, f.newPlan("C")), store.ErrConflict, "a running plan refuses another")

		gone := f.newPlan("D")
		gone.OntologyID = id26("PL-NO-ONTOLOGY")
		assert.ErrorIs(t, f.db.CreateOntologyPlan(ctx, gone), store.ErrNotFound)
		bad := f.newPlan("E")
		bad.State = model.PlanRunning
		assert.Error(t, f.db.CreateOntologyPlan(ctx, bad), "a plan is created proposed")
		bad = f.newPlan("F")
		bad.CreatedByUserID = ""
		assert.Error(t, f.db.CreateOntologyPlan(ctx, bad), "a plan is a person's")
	})

	// Two people proposing at once: each create holds the ontology's lock,
	// so they take turns, and one plan is live after.
	t.Run("keeps one live plan under concurrent creates", func(t *testing.T) {
		f := newPlanFixture(t, "RACE")
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = f.db.CreateOntologyPlan(ctx, f.newPlan(fmt.Sprintf("R%d", i)))
			}()
		}
		wg.Wait()
		for _, err := range errs {
			require.NoError(t, err)
		}
		var live, cancelled int
		require.NoError(t, testDB.QueryRow(`SELECT SUM(live_key IS NOT NULL), SUM(state='cancelled') FROM foundry_ontology_plans WHERE ontology_id=?`,
			f.o.ID).Scan(&live, &cancelled))
		assert.Equal(t, 1, live)
		assert.Equal(t, 7, cancelled)
	})

	// Confirm queues the first step with the plan's id under the cap; a CAS
	// miss or a full slot writes nothing at all.
	t.Run("advances under its revision and the live slot", func(t *testing.T) {
		f := newPlanFixture(t, "ADV")
		p := f.newPlan("A")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, p))

		_, err := f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanProposed}, Revision: 5,
			Gen: f.step("A0", p.ID, 0, model.PlanStepDraft, true, ""), PerHour: 10, Update: model.PlanUpdate{State: model.PlanRunning}})
		assert.ErrorIs(t, err, store.ErrConflict, "a stale revision")
		_, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanHolding}, Revision: 0,
			Gen: f.step("A0", p.ID, 0, model.PlanStepDraft, true, ""), PerHour: 10, Update: model.PlanUpdate{State: model.PlanRunning}})
		assert.ErrorIs(t, err, store.ErrConflict, "a state the plan isn't in")
		_, err = f.db.GetOntologyGeneration(ctx, f.o.ID, id26("PSTEP-A0"))
		assert.ErrorIs(t, err, store.ErrNotFound, "a refused advance queues nothing")

		live := f.draft("LIVE", f.o)
		require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, live, 10), "a proposed plan leaves Generate alone")
		_, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanProposed}, Revision: 0,
			Gen: f.step("A0", p.ID, 0, model.PlanStepDraft, true, ""), PerHour: 10, Update: model.PlanUpdate{State: model.PlanRunning}})
		assert.ErrorIs(t, err, store.ErrConflict, "a live generation holds the slot")
		still, err := f.db.GetOntologyPlan(ctx, f.o.ID, p.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PlanProposed, still.State, "the plan stays proposed")
		assert.Equal(t, 0, still.Revision)
		require.NoError(t, f.db.CancelOntologyGeneration(ctx, f.o.ID, live.ID))

		running := f.confirm(t, p, f.step("A0", p.ID, 0, model.PlanStepDraft, true, ""))
		assert.Equal(t, model.PlanRunning, running.State)
		assert.Equal(t, 1, running.Revision)
		assert.Nil(t, running.ExpiresAt, "a running plan doesn't expire")
		require.NotNil(t, running.ConfirmedAt)
		assert.Equal(t, planUser, *running.DriverUserID)
		assert.EqualValues(t, 750_000, *running.MaxUSDMicros)
		step, err := f.db.GetOntologyGeneration(ctx, f.o.ID, id26("PSTEP-A0"))
		require.NoError(t, err)
		require.NotNil(t, step.PlanID)
		assert.Equal(t, p.ID, *step.PlanID)
		assert.Equal(t, *f.step("A0", p.ID, 0, model.PlanStepDraft, true, "").Input.Plan, *step.Input.Plan)
		assert.Equal(t, "core", step.Input.Scope.Subgraph)

		// The hold: its reason, entry and detail, and its expiry.
		held, err := f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanRunning}, Revision: 1,
			Update: model.PlanUpdate{State: model.PlanHolding, Hold: &model.PlanHold{Reason: model.HoldReview, Entry: 0, Detail: "core is drafted"}}})
		require.NoError(t, err)
		assert.Equal(t, &model.PlanHold{Reason: model.HoldReview, Entry: 0, Detail: "core is drafted"}, held.Hold)
		require.NotNil(t, held.ExpiresAt)
		assert.WithinDuration(t, time.Now().Add(model.HoldingPlanTTL), *held.ExpiresAt, time.Minute)
		_, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanHolding}, Revision: 2,
			Update: model.PlanUpdate{State: model.PlanHolding}})
		assert.Error(t, err, "holding without a hold")

		// Continue: acknowledged steps add up, without repeats.
		cont, err := f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanHolding}, Revision: 2,
			Update: model.PlanUpdate{State: model.PlanRunning, Acknowledge: []string{"g1"}, PauseRequested: ptr(true), ReviewAfterFirst: ptr(false),
				LoadWhenDone: ptr(true)}})
		require.NoError(t, err)
		assert.Nil(t, cont.Hold)
		assert.Nil(t, cont.ExpiresAt)
		assert.Equal(t, []string{"g1"}, cont.Acknowledged)
		assert.True(t, cont.PauseRequested)
		assert.False(t, cont.ReviewAfterFirst)
		assert.True(t, cont.LoadWhenDone)
		edited := twoEntries()
		edited.Entries[1].Uses = []string{"core", "people"}
		cont, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanRunning}, Revision: 3,
			Update: model.PlanUpdate{State: model.PlanRunning, Acknowledge: []string{"g1", "g2"}, Plan: &edited}})
		require.NoError(t, err)
		assert.Equal(t, []string{"g1", "g2"}, cont.Acknowledged)
		assert.Equal(t, edited, cont.Plan)

		done, err := f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanRunning}, Revision: 4,
			Update: model.PlanUpdate{State: model.PlanDone}})
		require.NoError(t, err)
		assert.Equal(t, model.PlanDone, done.State)
		_, err = f.db.LiveOntologyPlan(ctx, f.o.ID)
		assert.ErrorIs(t, err, store.ErrNotFound, "a done plan frees its ontology")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, f.newPlan("NEXT")), "and another may be made")

		_, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: id26("PLAN-NONE"), From: []model.PlanState{model.PlanRunning},
			Update: model.PlanUpdate{State: model.PlanDone}})
		assert.ErrorIs(t, err, store.ErrNotFound)
	})

	// The caller's mistakes are refused before anything is read.
	t.Run("refuses an advance that doesn't hold together", func(t *testing.T) {
		f := newPlanFixture(t, "BAD")
		p := f.newPlan("A")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, p))
		running := model.PlanUpdate{State: model.PlanRunning}
		from := []model.PlanState{model.PlanProposed}
		exports := f.step("X", p.ID, 0, model.PlanStepExports, false, "")
		otherPlan := f.step("O", id26("PLAN-OTHER"), 0, model.PlanStepDraft, true, "")
		noStep := f.draft("N", f.o)
		for name, args := range map[string]model.AdvanceArgs{
			"no from":                {PlanID: p.ID, Update: running},
			"bad update":             {PlanID: p.ID, From: from, Update: model.PlanUpdate{State: "paused"}},
			"a step of another plan": {PlanID: p.ID, From: from, Update: running, Gen: otherPlan, PerHour: 10},
			"no step at all":         {PlanID: p.ID, From: from, Update: running, Gen: noStep, PerHour: 10},
			"counted with no cap":    {PlanID: p.ID, From: from, Update: running, Gen: f.step("C", p.ID, 0, model.PlanStepDraft, true, "")},
			"exports not a revision": {PlanID: p.ID, From: from, Update: running, Gen: exports, PerHour: 10},
		} {
			_, err := f.db.AdvanceOntologyPlan(ctx, args)
			assert.Error(t, err, name)
			assert.NotErrorIs(t, err, store.ErrConflict, name)
		}
		elsewhere := f.step("E", p.ID, 0, model.PlanStepDraft, true, "")
		elsewhere.OntologyID = f.other.ID
		_, err := f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: from, Update: running, Gen: elsewhere, PerHour: 10})
		assert.Error(t, err, "a step of another ontology")
		assert.Error(t, f.db.EnqueueOntologyGeneration(ctx, f.step("Q", p.ID, 0, model.PlanStepDraft, true, ""), 10),
			"a plan step is queued only by AdvanceOntologyPlan")
	})

	// A run counts once against the hour: its first step, as a proposal
	// does, finished or not; later steps, continues and exports revisions
	// count nothing and pass a full hour.
	t.Run("counts a proposal and a run's first step against the hour", func(t *testing.T) {
		f := newPlanFixture(t, "CAP")
		const perHour = 3
		proposal := f.proposal("P", model.ProposeDraft)
		require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, proposal, perHour))
		f.claim(t, proposal.ID)
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, proposal.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationSucceeded, Proposal: json.RawMessage(`{"status":"done"}`),
			ProposedPlan: &model.ProposedPlan{ID: id26("PLAN-CAP"), Plan: twoEntries()},
		}))
		p, err := f.db.LiveOntologyPlan(ctx, f.o.ID)
		require.NoError(t, err)
		step0 := f.step("S0", p.ID, 0, model.PlanStepDraft, true, "")
		p = f.confirm(t, p, step0)
		f.claim(t, step0.ID)
		v0 := f.version(step0.ID, "S0", "done")
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, step0.ID, "worker-1", model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded, Result: v0}))

		// The hour now holds 2 of 3: a third counted generation fills it.
		require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, f.draft("THIRD", f.other), perHour))
		require.NoError(t, f.db.CancelOntologyGeneration(ctx, f.other.ID, id26("PGEN-THIRD")))
		assert.ErrorIs(t, f.db.EnqueueOntologyGeneration(ctx, f.draft("FOURTH", f.other), perHour), store.ErrLimitExceeded)

		step1 := f.step("S1", p.ID, 1, model.PlanStepDraft, false, v0.ID)
		p, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanRunning}, Revision: p.Revision,
			Gen: step1, PerHour: perHour, Update: model.PlanUpdate{State: model.PlanRunning}})
		require.NoError(t, err, "an uncounted step passes a full hour")
		require.NoError(t, f.db.CancelOntologyGeneration(ctx, f.o.ID, step1.ID))
		exports := f.step("S1X", p.ID, 1, model.PlanStepExports, false, "")
		exports.Input.Revise = &model.OntologyRevision{ParentVersionID: v0.ID, Change: model.OntologyPartition{
			Subgraphs: map[string]model.OntologySubgraphPlan{"core": {Description: "Customers.", Exports: []string{"Customer"}}},
			Homes:     model.OntologyHomes{Types: map[string]string{"Customer": "core"}}}}
		p, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanRunning}, Revision: p.Revision,
			Gen: exports, PerHour: perHour, Update: model.PlanUpdate{State: model.PlanRunning}})
		require.NoError(t, err, "an exports revision passes a full hour")
		require.NoError(t, f.db.CancelOntologyGeneration(ctx, f.o.ID, exports.ID))
		_, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanRunning}, Revision: p.Revision,
			Gen: f.step("S1C", p.ID, 1, model.PlanStepDraft, true, v0.ID), PerHour: perHour, Update: model.PlanUpdate{State: model.PlanRunning}})
		assert.ErrorIs(t, err, store.ErrLimitExceeded, "a counted step is refused on a full hour")
		var counted int
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_ontology_generations WHERE workspace_id=? AND
JSON_EXTRACT(input, '$.revise') IS NULL AND (JSON_EXTRACT(input, '$.plan') IS NULL OR JSON_EXTRACT(input, '$.plan.counted') = true)`, f.ws).Scan(&counted))
		assert.Equal(t, 3, counted, "the proposal, step 0 and the third draft")
	})

	// While a plan runs or holds, nothing but its own steps writes a version
	// beside it: Generate, Revise, a proposal and a person's version are
	// refused; a proposed plan refuses nothing.
	t.Run("keeps other writers out while a plan runs or holds", func(t *testing.T) {
		f := newPlanFixture(t, "LIVE")
		p := f.newPlan("A")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, p))
		person := func(tag string) *model.OntologyVersion {
			v := f.version("", tag, "done")
			v.GenerationID, v.Source = nil, model.OntologySourceManual
			return v
		}
		require.NoError(t, f.db.CreateOntologyVersion(ctx, person("P0")), "a proposed plan leaves a person's version alone")
		revise := func(tag string) *model.OntologyGeneration {
			gen := f.draft(tag, f.o)
			gen.Input.Revise = &model.OntologyRevision{ParentVersionID: id26("PVER-P0"), DryRun: true,
				Change: model.OntologyEdits{model.OntologyRemove{ItemID: "rule.x"}}}
			return gen
		}
		// The person's version is newer than the plan's base (none): a
		// confirm is refused under the ontology's lock, never drafted over it.
		_, err := f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanProposed}, Revision: p.Revision,
			Update: model.PlanUpdate{State: model.PlanRunning, Confirm: true}})
		require.ErrorIs(t, err, store.ErrPlanBaseMoved)
		still, err := f.db.GetOntologyPlan(ctx, f.o.ID, p.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PlanProposed, still.State, "nothing written")
		_, err = testDB.Exec(`UPDATE foundry_ontology_plans SET base_version_id=? WHERE id=?`, id26("PVER-P0"), p.ID)
		require.NoError(t, err)
		require.NoError(t, f.db.CreateOntologyVersion(ctx, person("P1")))
		_, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanProposed}, Revision: p.Revision,
			Update: model.PlanUpdate{State: model.PlanRunning, Confirm: true}})
		require.ErrorIs(t, err, store.ErrPlanBaseMoved, "a base that is not the newest")
		_, err = testDB.Exec(`UPDATE foundry_ontology_plans SET base_version_id=? WHERE id=?`, id26("PVER-P1"), p.ID)
		require.NoError(t, err)
		// A draft that stopped early since is no base: it moves nothing.
		stopped := person("P2")
		stopped.Definition = f.version("", "P2", "budget_exhausted").Definition
		require.NoError(t, f.db.CreateOntologyVersion(ctx, stopped))
		newest, err := f.db.NewestFinishedOntologyVersion(ctx, f.o.ID)
		require.NoError(t, err)
		assert.Equal(t, id26("PVER-P1"), newest)
		none, err := f.db.NewestFinishedOntologyVersion(ctx, f.other.ID)
		require.NoError(t, err)
		assert.Empty(t, none)
		p = f.confirm(t, p, nil)
		check := func(when string) {
			t.Helper()
			assert.ErrorIs(t, f.db.EnqueueOntologyGeneration(ctx, f.draft("G-"+when, f.o), 10), store.ErrPlanLive, "Generate "+when)
			assert.ErrorIs(t, f.db.EnqueueOntologyGeneration(ctx, revise("R-"+when), 10), store.ErrPlanLive, "Revise "+when)
			assert.ErrorIs(t, f.db.EnqueueOntologyGeneration(ctx, f.proposal("P-"+when, model.ProposeSplit), 10), store.ErrPlanLive, "a proposal "+when)
			assert.ErrorIs(t, f.db.CreateOntologyVersion(ctx, person("V-"+when)), store.ErrPlanLive, "a person's version "+when)
			require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, f.draft("O-"+when, f.other), 10), "another ontology drafts on its own "+when)
			require.NoError(t, f.db.CancelOntologyGeneration(ctx, f.other.ID, id26("PGEN-O-"+when)))
		}
		check("running")
		p, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanRunning}, Revision: p.Revision,
			Update: model.PlanUpdate{State: model.PlanHolding, Hold: &model.PlanHold{Reason: model.HoldPaused}}})
		require.NoError(t, err)
		check("holding")
		_, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanHolding}, Revision: p.Revision,
			Update: model.PlanUpdate{State: model.PlanCancelled}})
		require.NoError(t, err)
		require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, f.draft("AFTER", f.o), 10), "a cancelled plan lets Generate go")
	})

	// What commits while a confirm waits for its locks is what it checks: a
	// newer finished version moves its base on, and the hour's last counted
	// generation refuses its first step.
	t.Run("a confirm sees what committed while it waited", func(t *testing.T) {
		for tag, tc := range map[string]struct {
			write string
			args  func(f *planFixture) []any
			gen   func(f *planFixture, p *model.OntologyPlan) *model.OntologyGeneration
			want  error
		}{
			"BASE": {
				write: `INSERT INTO foundry_ontology_versions (id, workspace_id, ontology_id, version, format, definition, source)
VALUES (?, ?, ?, 1, 'agent_bundle', '{"format":"agent_bundle","status":"done"}', 'manual')`,
				args: func(f *planFixture) []any { return []any{id26("PVER-WAITED"), f.ws, f.o.ID} },
				gen:  func(*planFixture, *model.OntologyPlan) *model.OntologyGeneration { return nil },
				want: store.ErrPlanBaseMoved,
			},
			"HOUR": {
				write: `INSERT INTO foundry_ontology_generations (id, workspace_id, ontology_id, status, input) VALUES (?, ?, ?, 'cancelled', '{}')`,
				args:  func(f *planFixture) []any { return []any{id26("PGEN-WAITED"), f.ws, f.o.ID} },
				gen: func(f *planFixture, p *model.OntologyPlan) *model.OntologyGeneration {
					return f.step("WAITED", p.ID, 0, model.PlanStepDraft, true, "")
				},
				want: store.ErrLimitExceeded,
			},
		} {
			t.Run(tag, func(t *testing.T) {
				f := newPlanFixture(t, "WAITED-"+tag)
				p := f.newPlan("W-" + tag)
				require.NoError(t, f.db.CreateOntologyPlan(ctx, p))
				tx, err := testDB.BeginTx(ctx, nil)
				require.NoError(t, err)
				t.Cleanup(func() { _ = tx.Rollback() })
				var locked string
				require.NoError(t, tx.QueryRow(`SELECT id FROM foundry_ontologies WHERE id=? FOR UPDATE`, f.o.ID).Scan(&locked))
				done := make(chan error, 1)
				go func() {
					_, err := f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanProposed},
						Revision: p.Revision, Gen: tc.gen(f, p), PerHour: 1, Update: model.PlanUpdate{State: model.PlanRunning, Confirm: true}})
					done <- err
				}()
				require.Eventually(t, func() bool {
					var waiting int
					_ = testDB.QueryRow(`SELECT COUNT(*) FROM information_schema.innodb_trx
WHERE trx_state='LOCK WAIT' AND trx_query LIKE '%foundry_ontologies%'`).Scan(&waiting)
					return waiting > 0
				}, 10*time.Second, 200*time.Millisecond, "the confirm waits for the ontology")
				_, err = tx.Exec(tc.write, tc.args(f)...)
				require.NoError(t, err)
				require.NoError(t, tx.Commit())
				require.ErrorIs(t, <-done, tc.want)
				still, err := f.db.GetOntologyPlan(ctx, f.o.ID, p.ID)
				require.NoError(t, err)
				assert.Equal(t, model.PlanProposed, still.State, "nothing written")
			})
		}
	})

	// A plan's advance and a Generate take the same locks in the same order:
	// many rounds of both at once never deadlock.
	t.Run("never deadlocks against Generate", func(t *testing.T) {
		f := newPlanFixture(t, "LOCK")
		p := f.newPlan("A")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, p))
		f.confirm(t, p, nil)
		const rounds = 100
		var wg sync.WaitGroup
		errs := make(chan error, 4*rounds)
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := range rounds {
				current, err := f.db.GetOntologyPlan(ctx, f.o.ID, p.ID)
				if err != nil {
					errs <- err
					return
				}
				gen := f.step(fmt.Sprintf("L%03d-", i), p.ID, 1, model.PlanStepDraft, false, "")
				_, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanRunning},
					Revision: current.Revision, Gen: gen, PerHour: 10_000, Update: model.PlanUpdate{State: model.PlanRunning}})
				if err != nil {
					errs <- fmt.Errorf("advance %d: %w", i, err)
					continue
				}
				if err := f.db.CancelOntologyGeneration(ctx, f.o.ID, gen.ID); err != nil {
					errs <- err
				}
			}
		}()
		go func() {
			defer wg.Done()
			for i := range rounds {
				if err := f.db.EnqueueOntologyGeneration(ctx, f.draft(fmt.Sprintf("D%03d-", i), f.o), 10_000); !errors.Is(err, store.ErrPlanLive) {
					errs <- fmt.Errorf("generate on the plan's ontology %d: %v", i, err)
				}
				gen := f.draft(fmt.Sprintf("E%03d-", i), f.other)
				if err := f.db.EnqueueOntologyGeneration(ctx, gen, 10_000); err != nil {
					errs <- fmt.Errorf("generate %d: %w", i, err)
					continue
				}
				if err := f.db.CancelOntologyGeneration(ctx, f.other.ID, gen.ID); err != nil {
					errs <- err
				}
			}
		}()
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
	})

	// A step stores its version over the plan's head only: a stopped-early
	// version is no head, so a continue over the same base passes; an
	// exports revision checks its parent; a step behind the head fails for
	// good, its attempts as they were and no version stored.
	t.Run("stores a step's version over the plan's head only", func(t *testing.T) {
		f := newPlanFixture(t, "HEAD")
		p := f.newPlan("A")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, p))
		advance := func(gen *model.OntologyGeneration) {
			t.Helper()
			current, err := f.db.GetOntologyPlan(ctx, f.o.ID, p.ID)
			require.NoError(t, err)
			_, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanProposed, model.PlanRunning},
				Revision: current.Revision, Gen: gen, PerHour: 10, Update: model.PlanUpdate{State: model.PlanRunning}})
			require.NoError(t, err)
			f.claim(t, gen.ID)
		}
		succeed := func(gen *model.OntologyGeneration, v *model.OntologyVersion) {
			t.Helper()
			require.NoError(t, f.db.FinishOntologyGeneration(ctx, gen.ID, "worker-1",
				model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded, Result: v, SpentUSDMicros: 1000}))
		}

		step0 := f.step("H0", p.ID, 0, model.PlanStepDraft, true, "")
		advance(step0)
		v0 := f.version(step0.ID, "H0", "done")
		succeed(step0, v0)

		// Step 1 stops at its caps: its version is stored, and is no head.
		step1 := f.step("H1", p.ID, 1, model.PlanStepDraft, false, v0.ID)
		advance(step1)
		capped := f.version(step1.ID, "H1", "budget_exhausted")
		succeed(step1, capped)
		cont := f.step("H1C", p.ID, 1, model.PlanStepContinue, false, v0.ID)
		advance(cont)
		// A later step's scope is the union of the steps' sets (the step
		// input's), which its version keeps.
		second := &model.FoundryDocumentSet{ID: id26("PL-SET-SALES"), WorkspaceID: f.ws, Name: "Sales notes"}
		require.NoError(t, f.db.CreateFoundryDocumentSet(ctx, second, 1000))
		v1 := f.version(cont.ID, "H1C", "done")
		v1.DocumentSetIDs = &[]string{generalSetID(f.o.ID), second.ID}
		succeed(cont, v1)
		stored, err := f.db.GetOntologyVersionScope(ctx, f.o.ID, v1.ID)
		require.NoError(t, err)
		assert.Equal(t, []string{generalSetID(f.o.ID), second.ID}, stored)

		// An exports revision of the head, then a stale redraft.
		exports := f.step("H1X", p.ID, 1, model.PlanStepExports, false, "")
		exports.Input.Revise = &model.OntologyRevision{ParentVersionID: v1.ID, Change: model.OntologyPartition{
			Subgraphs: map[string]model.OntologySubgraphPlan{"core": {Description: "Customers."}}, Homes: model.OntologyHomes{Types: map[string]string{}}}}
		advance(exports)
		vx := f.version(exports.ID, "H1X", "done")
		succeed(exports, vx)

		stale := f.step("H1S", p.ID, 1, model.PlanStepRedraft, false, v1.ID)
		advance(stale)
		err = f.db.FinishOntologyGeneration(ctx, stale.ID, "worker-1",
			model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded, Result: f.version(stale.ID, "H1S", "done"), SpentUSDMicros: 700})
		require.NoError(t, err, "a head miss is an outcome stored")
		got, err := f.db.GetOntologyGeneration(ctx, f.o.ID, stale.ID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationFailed, got.Status)
		assert.Equal(t, "the plan moved on before this step finished", *got.Error)
		assert.Nil(t, got.ResultVersionID)
		assert.Equal(t, 1, got.Attempts, "a head miss keeps its attempts")
		assert.EqualValues(t, 700, got.SpentUSDMicros, "and what it spent")
		_, err = f.db.GetOntologyVersion(ctx, f.o.ID, id26("PVER-H1S"))
		assert.ErrorIs(t, err, store.ErrNotFound, "a head miss stores no version")
		var active any
		require.NoError(t, testDB.QueryRow(`SELECT active_key FROM foundry_ontology_generations WHERE id=?`, stale.ID).Scan(&active))
		assert.Nil(t, active, "the step is no longer live")
		var audited int
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_audit_events WHERE resource_id=?`, stale.ID).Scan(&audited))
		assert.Equal(t, 1, audited, "its failure is in the audit log")

		redraft := f.step("H1R", p.ID, 1, model.PlanStepRedraft, false, vx.ID)
		advance(redraft)
		succeed(redraft, f.version(redraft.ID, "H1R", "done"))

		steps, err := f.db.ListPlanSteps(ctx, p.ID)
		require.NoError(t, err)
		var ids []string
		for _, s := range steps {
			ids = append(ids, s.ID)
			assert.Equal(t, p.ID, *s.PlanID)
		}
		assert.Equal(t, []string{step0.ID, step1.ID, cont.ID, exports.ID, stale.ID, redraft.ID}, ids)
	})

	// A plan's first step over no base expects no head; one naming a base
	// over a plan without one misses.
	t.Run("checks a no-base step NULL-safely", func(t *testing.T) {
		f := newPlanFixture(t, "NULL")
		p := f.newPlan("A")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, p))
		wrong := f.step("N0", p.ID, 0, model.PlanStepDraft, true, id26("PVER-NONE"))
		f.confirm(t, p, wrong)
		f.claim(t, wrong.ID)
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, wrong.ID, "worker-1",
			model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded, Result: f.version(wrong.ID, "N0", "done")}))
		got, err := f.db.GetOntologyGeneration(ctx, f.o.ID, wrong.ID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationFailed, got.Status)
	})

	// A draft proposal's success makes its plan, proposed over its base, in
	// its transaction; a running plan fails it for good; a split's proposal
	// makes none. A list leaves the proposal out.
	t.Run("ends a proposal with its plan", func(t *testing.T) {
		f := newPlanFixture(t, "PROP")
		older := f.newPlan("OLD")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, older))
		proposal := f.proposal("P", model.ProposeDraft)
		proposal.Input.Propose.BaseVersionID = id26("PVER-BASE")
		require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, proposal, 10))
		f.claim(t, proposal.ID)
		result := json.RawMessage(`{"status": "done", "draft": {"suggest": "plan"}}`)
		estimate := &model.PlanEstimate{USDMicros: 9}
		for name, bad := range map[string]model.OntologyGenerationOutcome{
			"a plan without its proposal's success":       {Status: model.OntologyGenerationFailed, ProposedPlan: &model.ProposedPlan{ID: id26("PLAN-X")}},
			"a draft proposal's success without its plan": {Status: model.OntologyGenerationSucceeded, Proposal: result},
			"a proposal with a retry":                     {Status: model.OntologyGenerationFailed, Proposal: result, RetryAt: ptr(time.Now())},
			"a negative spend":                            {Status: model.OntologyGenerationFailed, SpentUSDMicros: -1},
		} {
			assert.ErrorIs(t, f.db.FinishOntologyGeneration(ctx, proposal.ID, "worker-1", bad), store.ErrInvalidOutcome, name)
		}
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, proposal.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationSucceeded, Proposal: result, SpentUSDMicros: 40_000, InputTokens: 10, OutputTokens: 5,
			ProposedPlan: &model.ProposedPlan{ID: id26("PLAN-PROP"), Plan: twoEntries(), Estimate: estimate},
		}))
		gen, err := f.db.GetOntologyGeneration(ctx, f.o.ID, proposal.ID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationSucceeded, gen.Status)
		assert.Nil(t, gen.ResultVersionID)
		assert.Nil(t, gen.PlanID, "a proposal is no plan's step")
		assert.JSONEq(t, string(result), string(gen.Proposal))
		require.NotNil(t, gen.ProposedPlanID)
		assert.Equal(t, id26("PLAN-PROP"), *gen.ProposedPlanID)
		assert.EqualValues(t, 40_000, gen.SpentUSDMicros)
		listed, err := f.db.ListOntologyGenerations(ctx, f.o.ID, 10)
		require.NoError(t, err)
		require.Len(t, listed, 1)
		assert.Nil(t, listed[0].Proposal, "lists leave the proposal out")
		assert.EqualValues(t, 40_000, listed[0].SpentUSDMicros)

		plan, err := f.db.LiveOntologyPlan(ctx, f.o.ID)
		require.NoError(t, err)
		assert.Equal(t, id26("PLAN-PROP"), plan.ID)
		assert.Equal(t, model.PlanProposed, plan.State)
		assert.Equal(t, id26("PVER-BASE"), *plan.BaseVersionID)
		assert.Equal(t, proposal.ID, *plan.ProposedByGenerationID)
		assert.True(t, plan.LoadWhenDone)
		assert.True(t, plan.ReviewAfterFirst)
		assert.Equal(t, planUser, plan.CreatedByUserID)
		assert.Equal(t, estimate, plan.Estimate)
		require.NotNil(t, plan.ExpiresAt)
		old, err := f.db.GetOntologyPlan(ctx, f.o.ID, older.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PlanCancelled, old.State, "the proposal replaces the older proposed plan")

		// A second proposal finishes while the plan runs: it fails for good.
		base := f.version("", "BASE", "done")
		base.GenerationID, base.Source = nil, model.OntologySourceManual
		require.NoError(t, f.db.CreateOntologyVersion(ctx, base), "the plan's base, so it confirms")
		late := f.proposal("LATE", model.ProposeDraft)
		require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, late, 10))
		_, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: plan.ID, From: []model.PlanState{model.PlanProposed}, Revision: plan.Revision,
			Update: model.PlanUpdate{State: model.PlanRunning, Confirm: true}})
		require.NoError(t, err)
		f.claim(t, late.ID)
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, late.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationSucceeded, Proposal: result, SpentUSDMicros: 10,
			ProposedPlan: &model.ProposedPlan{ID: id26("PLAN-LATE"), Plan: twoEntries()},
		}))
		gen, err = f.db.GetOntologyGeneration(ctx, f.o.ID, late.ID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationFailed, gen.Status)
		assert.Equal(t, "a subgraph plan is already running on this ontology", *gen.Error)
		assert.JSONEq(t, string(result), string(gen.Proposal), "it keeps what it proposed")
		assert.Nil(t, gen.ProposedPlanID)
		_, err = f.db.GetOntologyPlan(ctx, f.o.ID, id26("PLAN-LATE"))
		assert.ErrorIs(t, err, store.ErrNotFound)
		running, err := f.db.LiveOntologyPlan(ctx, f.o.ID)
		require.NoError(t, err)
		assert.Equal(t, plan.ID, running.ID, "the running plan stays")
	})

	// A split's proposal succeeds with its proposal alone, and may fail with
	// one; a generation that proposes nothing stores none.
	t.Run("ends a split's proposal without a plan", func(t *testing.T) {
		f := newPlanFixture(t, "SPLIT")
		split := f.proposal("S", model.ProposeSplit)
		split.Input.Propose.VersionID = id26("PVER-V1")
		require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, split, 10))
		f.claim(t, split.ID)
		result := json.RawMessage(`{"status": "done", "partition": {"subgraphs": {}}}`)
		assert.ErrorIs(t, f.db.FinishOntologyGeneration(ctx, split.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationSucceeded, Proposal: result, ProposedPlan: &model.ProposedPlan{ID: id26("PLAN-S")}}),
			store.ErrInvalidOutcome, "a split makes no plan")
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, split.ID, "worker-1",
			model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded, Proposal: result}))
		gen, err := f.db.GetOntologyGeneration(ctx, f.o.ID, split.ID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationSucceeded, gen.Status)
		assert.JSONEq(t, string(result), string(gen.Proposal))
		assert.Nil(t, gen.ProposedPlanID)
		_, err = f.db.LiveOntologyPlan(ctx, f.o.ID)
		assert.ErrorIs(t, err, store.ErrNotFound)

		failing := f.proposal("F", model.ProposeSplit)
		require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, failing, 10))
		f.claim(t, failing.ID)
		failed := json.RawMessage(`{"status": "failed", "error": "the partition does not apply"}`)
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, failing.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationFailed, Error: "the partition does not apply", Proposal: failed}))
		gen, err = f.db.GetOntologyGeneration(ctx, f.o.ID, failing.ID)
		require.NoError(t, err)
		assert.JSONEq(t, string(failed), string(gen.Proposal), "a failure keeps the result that says why")

		plain := f.draft("PLAIN", f.o)
		require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, plain, 10))
		f.claim(t, plain.ID)
		assert.ErrorIs(t, f.db.FinishOntologyGeneration(ctx, plain.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationFailed, Proposal: failed}), store.ErrInvalidOutcome, "only a planning generation stores a proposal")
		assert.ErrorIs(t, f.db.FinishOntologyGeneration(ctx, plain.ID, "worker-1",
			model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded}), store.ErrNotFound, "a draft succeeds only with a version")
	})

	// Every attempt's spend adds to the generation's: a retry's, then its
	// end's.
	t.Run("adds up what every attempt spent", func(t *testing.T) {
		f := newPlanFixture(t, "SPEND")
		gen := f.draft("G", f.o)
		require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, gen, 10))
		f.claim(t, gen.ID)
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", model.OntologyGenerationOutcome{
			Error: "the model was busy", RetryAt: ptr(time.Now().Add(-time.Second)), SpentUSDMicros: 1200}))
		f.claim(t, gen.ID)
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationSucceeded, Result: f.version(gen.ID, "G", "done"), SpentUSDMicros: 3400}))
		got, err := f.db.GetOntologyGeneration(ctx, f.o.ID, gen.ID)
		require.NoError(t, err)
		assert.EqualValues(t, 4600, got.SpentUSDMicros)
		assert.Nil(t, got.PlanID)
		assert.Nil(t, got.Proposal)
	})

	// A plan that holds for the workspace's AI waits for the allowance to
	// start over, longer than one that waits for a person, and is listed for
	// the sweep to go on with; any other hold isn't.
	t.Run("lists the plans that wait for the workspace's AI", func(t *testing.T) {
		f := newPlanFixture(t, "AIHOLD")
		hold := func(p *model.OntologyPlan, reason model.HoldReason) *model.OntologyPlan {
			require.NoError(t, f.db.CreateOntologyPlan(ctx, p))
			held, err := f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanProposed},
				Update: model.PlanUpdate{State: model.PlanHolding, Hold: &model.PlanHold{Reason: reason, Entry: 1}}})
			require.NoError(t, err)
			return held
		}
		first := hold(f.newPlan("A"), model.HoldAllowance)
		second := hold(&model.OntologyPlan{ID: id26("PLAN-AIHOLD-B"), WorkspaceID: f.ws, OntologyID: f.other.ID, Plan: twoEntries(), CreatedByUserID: planUser}, model.HoldAllowance)
		assert.WithinDuration(t, time.Now().Add(model.AllowanceHoldTTL), *first.ExpiresAt, time.Minute)
		ids := func(after string, limit int) (out []string) {
			list, err := f.db.ListAllowanceHeldPlans(ctx, after, limit)
			require.NoError(t, err)
			for _, p := range list {
				if p.WorkspaceID == f.ws {
					out = append(out, p.ID)
				}
			}
			return out
		}
		both := []string{first.ID, second.ID}
		slices.Sort(both)
		assert.Equal(t, both, ids("", 100))
		assert.Equal(t, both[1:], ids(both[0], 100), "a page goes on after the last")
		assert.Len(t, ids(both[0], 1), 1)
		_, err := f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: first.ID, From: []model.PlanState{model.PlanHolding}, Revision: first.Revision,
			Update: model.PlanUpdate{State: model.PlanHolding, Hold: &model.PlanHold{Reason: model.HoldReview, Entry: 1}}})
		require.NoError(t, err)
		assert.Equal(t, []string{second.ID}, ids("", 100))
	})

	// Proposed and holding plans expire past their time; nothing else does.
	t.Run("expires plans left waiting", func(t *testing.T) {
		f := newPlanFixture(t, "EXP")
		proposed := f.newPlan("P")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, proposed))
		other := &model.OntologyPlan{ID: id26("PLAN-EXP-H"), WorkspaceID: f.ws, OntologyID: f.other.ID, Plan: twoEntries(), CreatedByUserID: planUser}
		require.NoError(t, f.db.CreateOntologyPlan(ctx, other))
		held, err := f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: other.ID, From: []model.PlanState{model.PlanProposed},
			Update: model.PlanUpdate{State: model.PlanHolding, Hold: &model.PlanHold{Reason: model.HoldCeiling, Entry: 1}}})
		require.NoError(t, err)

		n, err := f.db.ExpireOntologyPlans(ctx, time.Now())
		require.NoError(t, err)
		assert.Zero(t, n, "nothing is due yet")
		n, err = f.db.ExpireOntologyPlans(ctx, time.Now().Add(model.ProposedPlanTTL+time.Hour))
		require.NoError(t, err)
		assert.Equal(t, 1, n, "the proposed plan is due first")
		n, err = f.db.ExpireOntologyPlans(ctx, held.ExpiresAt.Add(time.Second))
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		for _, p := range []*model.OntologyPlan{proposed, other} {
			got, err := f.db.GetOntologyPlan(ctx, p.OntologyID, p.ID)
			require.NoError(t, err)
			assert.Equal(t, model.PlanExpired, got.State)
			assert.Nil(t, got.Hold)
			assert.Nil(t, got.ExpiresAt)
		}
		require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, f.draft("AFTER", f.other), 10), "an expired plan lets Generate go")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, f.newPlan("NEW")))

		running := f.newPlan("NEW")
		f.confirm(t, &model.OntologyPlan{ID: running.ID, Revision: 0}, nil)
		n, err = f.db.ExpireOntologyPlans(ctx, time.Now().Add(365*24*time.Hour))
		require.NoError(t, err)
		assert.Zero(t, n, "a running plan never expires")
		list, err := f.db.ListRunningPlans(ctx, 10)
		require.NoError(t, err)
		require.Len(t, list, 1)
		assert.Equal(t, running.ID, list[0].ID)
	})

	// The sweep ends what is due while a person's change holds another
	// waiting plan's row: it takes no lock on a plan it doesn't end.
	t.Run("expires past a plan someone is changing", func(t *testing.T) {
		f := newPlanFixture(t, "EXPL")
		due := f.newPlan("DUE")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, due))
		waiting := &model.OntologyPlan{ID: id26("PLAN-EXPL-W"), WorkspaceID: f.ws, OntologyID: f.other.ID, Plan: twoEntries(), CreatedByUserID: planUser}
		require.NoError(t, f.db.CreateOntologyPlan(ctx, waiting))
		_, err := testDB.Exec(`UPDATE foundry_ontology_plans SET expires_at=NOW(6) - INTERVAL 1 HOUR WHERE id=?`, due.ID)
		require.NoError(t, err)
		tx, err := testDB.Begin()
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		var locked string
		require.NoError(t, tx.QueryRow(`SELECT id FROM foundry_ontology_plans WHERE id=? FOR UPDATE`, waiting.ID).Scan(&locked))

		sweep, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		n, err := f.db.ExpireOntologyPlans(sweep, time.Now())
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		got, err := f.db.GetOntologyPlan(ctx, due.OntologyID, due.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PlanExpired, got.State)
	})

	// The sweep lists a running plan only once its steps have all ended. A
	// run done with load_when_done makes its head current and queues its
	// load in that transaction, over any version current; a live load
	// leaves the head current with none; a load comes only with done and
	// under the plan's own token.
	t.Run("lists plans that can move and ends one done, loading its head", func(t *testing.T) {
		f := newPlanFixture(t, "DONE")
		p := f.newPlan("A")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, p))
		step := f.step("D0", p.ID, 0, model.PlanStepDraft, true, "")
		f.confirm(t, p, step)
		listed := func() []string {
			t.Helper()
			plans, err := f.db.ListRunningPlans(ctx, 10)
			require.NoError(t, err)
			var ids []string
			for _, plan := range plans {
				ids = append(ids, plan.ID)
			}
			return ids
		}
		assert.Empty(t, listed(), "a plan whose step is queued waits")
		f.claim(t, step.ID)
		assert.Empty(t, listed(), "and while it runs")
		v := f.version(step.ID, "D0", "done")
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, step.ID, "worker-1",
			model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded, Result: v}))
		assert.Equal(t, []string{p.ID}, listed(), "its step ended: the sweep moves it")

		older := f.draft("OLD", f.o)
		require.NoError(t, testDB.QueryRow(`SELECT revision FROM foundry_ontology_plans WHERE id=?`, p.ID).Scan(&p.Revision))
		token := func(planID string) *string { return ptr(model.PlanDoneLoadTokenPrefix + planID) }
		load := func(tag, planID, versionID string) *model.FoundryGraphJob {
			return &model.FoundryGraphJob{ID: id26("PLOAD-" + tag), LoadID: id26("PLOAD-" + tag), WorkspaceID: f.ws, OntologyID: f.o.ID,
				VersionID: versionID, Kind: model.FoundryGraphJobLoad, Phase: model.FoundryGraphJobProvisioning,
				ClientToken: token(planID), RequestedByUserID: ptr(planUser)}
		}
		from := []model.PlanState{model.PlanRunning}
		done := model.PlanUpdate{State: model.PlanDone}
		for name, args := range map[string]model.AdvanceArgs{
			"a load without done":      {PlanID: p.ID, From: from, Revision: p.Revision, Update: model.PlanUpdate{State: model.PlanRunning}, Load: load("X", p.ID, v.ID)},
			"another plan's token":     {PlanID: p.ID, From: from, Revision: p.Revision, Update: done, Load: load("X", id26("PLAN-OTHER"), v.ID)},
			"a load beside a step":     {PlanID: p.ID, From: from, Revision: p.Revision, Update: done, Load: load("X", p.ID, v.ID), Gen: older},
			"a load naming no version": {PlanID: p.ID, From: from, Revision: p.Revision, Update: done, Load: load("X", p.ID, "")},
		} {
			_, err := f.db.AdvanceOntologyPlan(ctx, args)
			assert.Error(t, err, name)
			assert.NotErrorIs(t, err, store.ErrConflict, name)
		}
		_, err := f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: from, Revision: p.Revision, Update: done,
			Load: load("X", p.ID, id26("PVER-NONE"))})
		assert.Error(t, err, "a version the ontology doesn't have")
		still, err := f.db.GetOntologyPlan(ctx, f.o.ID, p.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PlanRunning, still.State, "a refused end writes nothing")

		ended, err := f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: from, Revision: p.Revision, Update: done, Load: load("A", p.ID, v.ID)})
		require.NoError(t, err)
		assert.Equal(t, model.PlanDone, ended.State)
		assert.Nil(t, ended.ExpiresAt)
		_, err = f.db.LiveOntologyPlan(ctx, f.o.ID)
		assert.ErrorIs(t, err, store.ErrNotFound, "a done plan frees its ontology")
		o, err := f.db.GetFoundryOntology(ctx, f.ws, f.o.ID)
		require.NoError(t, err)
		require.NotNil(t, o.CurrentVersionID)
		assert.Equal(t, v.ID, *o.CurrentVersionID)
		job, err := f.db.GetFoundryGraphJobByClientToken(ctx, f.o.ID, *token(p.ID))
		require.NoError(t, err)
		assert.Equal(t, v.ID, job.VersionID)
		assert.Equal(t, planUser, *job.RequestedByUserID)
		assert.Empty(t, listed())

		// A second plan done while the first's load is live: its head is
		// made current again, and no load is queued.
		second := f.newPlan("B")
		second.BaseVersionID = &v.ID
		require.NoError(t, f.db.CreateOntologyPlan(ctx, second))
		running := f.confirm(t, second, nil)
		_, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: second.ID, From: from, Revision: running.Revision, Update: done,
			Load: load("B", second.ID, v.ID)})
		require.NoError(t, err)
		_, err = f.db.GetFoundryGraphJobByClientToken(ctx, f.o.ID, *token(second.ID))
		assert.ErrorIs(t, err, store.ErrNotFound, "a live load leaves the head current, unloaded")
	})

	// A plan's hold, detail and states read back strictly.
	t.Run("refuses a stored plan that doesn't hold together", func(t *testing.T) {
		f := newPlanFixture(t, "READ")
		p := f.newPlan("A")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, p))
		for _, q := range []string{
			`UPDATE foundry_ontology_plans SET state='paused' WHERE id=?`,
			`UPDATE foundry_ontology_plans SET state='holding' WHERE id=?`,
			`UPDATE foundry_ontology_plans SET state='running', hold_reason='review' WHERE id=?`,
			`UPDATE foundry_ontology_plans SET state='holding', hold_reason='stuck', hold_entry=0 WHERE id=?`,
		} {
			_, err := testDB.Exec(q, p.ID)
			require.NoError(t, err)
			_, err = f.db.GetOntologyPlan(ctx, f.o.ID, p.ID)
			assert.Error(t, err, q)
			_, err = testDB.Exec(`UPDATE foundry_ontology_plans SET state='proposed', hold_reason=NULL, hold_entry=NULL WHERE id=?`, p.ID)
			require.NoError(t, err)
		}
	})

	// Deleting the ontology takes its plans and reviews; deleting the
	// workspace cancels its live plans.
	t.Run("goes with its ontology and its workspace", func(t *testing.T) {
		f := newPlanFixture(t, "DEL")
		p := f.newPlan("A")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, p))
		other := &model.OntologyPlan{ID: id26("PLAN-DEL-O"), WorkspaceID: f.ws, OntologyID: f.other.ID, Plan: twoEntries(), CreatedByUserID: planUser}
		require.NoError(t, f.db.CreateOntologyPlan(ctx, other))
		_, err := f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: other.ID, From: []model.PlanState{model.PlanProposed},
			Update: model.PlanUpdate{State: model.PlanRunning}})
		require.NoError(t, err)
		_, err = testDB.Exec(`INSERT INTO foundry_ontology_subgraph_reviews (ontology_id, digest, workspace_id, name_at, version_id, verified_by_user_id)
VALUES (?, 'sha256:aa', ?, 'core', 'v1', ?)`, f.o.ID, f.ws, planUser)
		require.NoError(t, err)

		require.NoError(t, f.db.DeleteFoundryOntology(ctx, f.ws, f.o.ID, id26("PL-DEL-JOB")))
		var plans, reviews int
		require.NoError(t, testDB.QueryRow(`SELECT (SELECT COUNT(*) FROM foundry_ontology_plans WHERE ontology_id=?),
  (SELECT COUNT(*) FROM foundry_ontology_subgraph_reviews WHERE ontology_id=?)`, f.o.ID, f.o.ID).Scan(&plans, &reviews))
		assert.Zero(t, plans)
		assert.Zero(t, reviews)

		require.NoError(t, f.db.WithTx(ctx, func(tx store.Store) error { return tx.CancelWorkspaceFoundryWork(ctx, f.ws) }))
		got, err := f.db.GetOntologyPlan(ctx, f.other.ID, other.ID)
		require.NoError(t, err)
		assert.Equal(t, model.PlanCancelled, got.State)
		_, err = f.db.LiveOntologyPlan(ctx, f.other.ID)
		assert.ErrorIs(t, err, store.ErrNotFound)
	})
}

func TestOntologySubgraphReviews(t *testing.T) {
	ctx := context.Background()
	f := newPlanFixture(t, "REV")
	v := f.version("", "SPLIT", "done")
	v.GenerationID = nil
	v.Definition = json.RawMessage(`{"format": "agent_bundle", "status": "done",
  "ontology_toml": "[subgraphs.core]\ndescription = \"Customers.\"\n[subgraphs.sales]\ndescription = \"Orders.\"\n[types.Customer]\nsubgraph = \"core\"\n",
  "draft": {"subgraphs": [{"name": "core", "digest": "sha256:c0", "sources": ["src_a", "src_b"]}, {"name": "sales", "digest": "sha256:s0"}]}}`)
	require.NoError(t, f.db.CreateOntologyVersion(ctx, v))
	assert.Equal(t, []model.OntologyVersionSubgraph{
		{Name: "core", Description: "Customers.", Types: 1, Digest: "sha256:c0", Sources: []string{"src_a", "src_b"}},
		{Name: "sales", Description: "Orders.", Digest: "sha256:s0"},
	}, v.Subgraphs, "the version stores each subgraph's digest and sources")
	stored, err := f.db.GetOntologyVersionSubgraphs(ctx, f.o.ID, v.ID)
	require.NoError(t, err)
	assert.Equal(t, v.Subgraphs, stored)

	review := func(name, digest string) *model.OntologySubgraphReview {
		return &model.OntologySubgraphReview{WorkspaceID: f.ws, OntologyID: f.o.ID, VersionID: v.ID, NameAt: name, Digest: digest, VerifiedByUserID: planUser}
	}
	core := review("core", "sha256:c0")
	require.NoError(t, f.db.VerifySubgraph(ctx, core))
	assert.WithinDuration(t, time.Now(), core.VerifiedAt, time.Minute)
	for name, bad := range map[string]*model.OntologySubgraphReview{
		"a digest the subgraph doesn't have": review("core", "sha256:s0"),
		"a name the version doesn't declare": review("people", "sha256:c0"),
		"another workspace's version":        {WorkspaceID: id26("PL-WS-ELSE"), OntologyID: f.o.ID, VersionID: v.ID, NameAt: "core", Digest: "sha256:c0", VerifiedByUserID: planUser},
		"another ontology":                   {WorkspaceID: f.ws, OntologyID: f.other.ID, VersionID: v.ID, NameAt: "core", Digest: "sha256:c0", VerifiedByUserID: planUser},
	} {
		assert.ErrorIs(t, f.db.VerifySubgraph(ctx, bad), store.ErrNotFound, name)
	}
	assert.Error(t, f.db.VerifySubgraph(ctx, &model.OntologySubgraphReview{OntologyID: f.o.ID}), "a review names what it verifies")

	time.Sleep(10 * time.Millisecond)
	again := review("core", "sha256:c0")
	again.VerifiedByUserID = "user-grace-000000000000000"
	require.NoError(t, f.db.VerifySubgraph(ctx, again))
	require.NoError(t, f.db.VerifySubgraph(ctx, review("sales", "sha256:s0")))
	reviews, err := f.db.ListSubgraphReviews(ctx, f.o.ID)
	require.NoError(t, err)
	require.Len(t, reviews, 2, "a digest verified again replaces its review")
	assert.Equal(t, "core", reviews[0].NameAt)
	assert.Equal(t, "user-grace-000000000000000", reviews[0].VerifiedByUserID)
	assert.True(t, reviews[0].VerifiedAt.After(core.VerifiedAt))
	assert.Equal(t, "sales", reviews[1].NameAt)
	assert.Equal(t, f.ws, reviews[1].WorkspaceID)
	none, err := f.db.ListSubgraphReviews(ctx, f.other.ID)
	require.NoError(t, err)
	assert.Empty(t, none)
}

// The run's reads: what each step's version made, read from two fields of
// its definition, and the workspace's drafts that measure a plan's rates.
func TestOntologyPlanRunReads(t *testing.T) {
	ctx := context.Background()

	// Only steps that stored a version are listed, oldest first: finished is
	// a done draft's, and wanted the definition's scoped.wanted as stored
	// (null and absent read as none).
	t.Run("lists what each step's version made", func(t *testing.T) {
		f := newPlanFixture(t, "RESULTS")
		p := f.newPlan("A")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, p))
		run := func(gen *model.OntologyGeneration, outcome model.OntologyGenerationOutcome) {
			t.Helper()
			current, err := f.db.GetOntologyPlan(ctx, f.o.ID, p.ID)
			require.NoError(t, err)
			_, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanProposed, model.PlanRunning},
				Revision: current.Revision, Gen: gen, PerHour: 10, Update: model.PlanUpdate{State: model.PlanRunning}})
			require.NoError(t, err)
			f.claim(t, gen.ID)
			require.NoError(t, f.db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", outcome))
		}
		none, err := f.db.ListPlanStepResults(ctx, p.ID)
		require.NoError(t, err)
		assert.Empty(t, none, "a plan with no step has no results")

		step0 := f.step("R0", p.ID, 0, model.PlanStepDraft, true, "")
		v0 := f.version(step0.ID, "R0", "done")
		v0.Definition = json.RawMessage(`{"format":"agent_bundle","status":"done","scoped":{"wanted":{"exports":[{"subgraph":"core","type":"Customer"}]}}}`)
		run(step0, model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded, Result: v0})

		step1 := f.step("R1", p.ID, 1, model.PlanStepDraft, false, v0.ID)
		run(step1, model.OntologyGenerationOutcome{Status: model.OntologyGenerationFailed, Error: "the agent stopped"})

		step2 := f.step("R2", p.ID, 1, model.PlanStepDraft, false, v0.ID)
		v2 := f.version(step2.ID, "R2", "budget_exhausted")
		v2.Definition = json.RawMessage(`{"format":"agent_bundle","status":"budget_exhausted","scoped":{"wanted":null}}`)
		run(step2, model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded, Result: v2})

		results, err := f.db.ListPlanStepResults(ctx, p.ID)
		require.NoError(t, err)
		require.Len(t, results, 2, "a failed step stored no version")
		assert.Equal(t, step0.ID, results[0].GenerationID)
		assert.Equal(t, v0.ID, results[0].VersionID)
		assert.True(t, results[0].Finished)
		assert.JSONEq(t, `{"exports":[{"subgraph":"core","type":"Customer"}]}`, string(results[0].Wanted))
		assert.Equal(t, step2.ID, results[1].GenerationID)
		assert.False(t, results[1].Finished, "a draft stopped at its caps isn't finished")
		assert.Nil(t, results[1].Wanted, "a null wanted wants nothing")

		// A version's definition is read once: a plan's polls read no
		// definition again (versions are never written again, so a test
		// rewriting one shows it wasn't read).
		_, err = testDB.Exec(`UPDATE foundry_ontology_versions SET definition=? WHERE id=?`,
			`{"format":"agent_bundle","status":"budget_exhausted","scoped":{"wanted":null}}`, v0.ID)
		require.NoError(t, err)
		again, err := f.db.ListPlanStepResults(ctx, p.ID)
		require.NoError(t, err)
		assert.Equal(t, results, again, "what a step's version made is read once")
	})

	// Rates read the workspace's succeeded drafts from the brief, newest
	// first: no revision, step, proposal, sample or continue, nothing that
	// failed and nothing of another workspace. Time is the progress's
	// elapsed seconds, else the wall clock; units its tables, files and sets.
	t.Run("lists the drafts that measure rates", func(t *testing.T) {
		f := newPlanFixture(t, "RATES")
		other := id26("PL-WS-RATES-OTHER")
		otherOntology := sampleOntology(t, f.db, other, "PL-RATES-OTHER")
		finish := func(gen *model.OntologyGeneration, status model.OntologyGenerationStatus, spent int64, progress string) {
			t.Helper()
			if gen.Input.Plan != nil {
				t.Fatal("finish queues drafts only")
			}
			require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, gen, 100))
			f.claim(t, gen.ID)
			outcome := model.OntologyGenerationOutcome{Status: status, SpentUSDMicros: spent}
			switch {
			case status == model.OntologyGenerationFailed:
				outcome.Error = "failed"
			case gen.Input.Propose == nil && (gen.Input.Revise == nil || !gen.Input.Revise.DryRun):
				// A draft succeeds with its version; a preview or a split's
				// proposal without one.
				outcome.Result = &model.OntologyVersion{ID: id26("PVER-" + gen.ID), WorkspaceID: gen.WorkspaceID, OntologyID: gen.OntologyID,
					Format: model.OntologyFormatAgentBundle, Source: model.OntologySourceGenerated, GenerationID: &gen.ID,
					Definition: json.RawMessage(`{"format":"agent_bundle","status":"done"}`), DocumentSetIDs: &[]string{}}
			}
			require.NoError(t, f.db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", outcome))
			_, err := testDB.Exec(`UPDATE foundry_ontology_generations SET progress=CAST(? AS JSON),
  started_at=finished_at - INTERVAL 90 SECOND WHERE id=?`, nullable(progress), gen.ID)
			require.NoError(t, err)
		}
		old := f.draft("OLD", f.o)
		old.Input.Documents = []model.OntologyGenerationDocument{{ID: id26("PL-DOC"), SetID: generalSetID(f.o.ID)}}
		old.Input.DocumentSetIDs = []string{generalSetID(f.o.ID)}
		finish(old, model.OntologyGenerationSucceeded, 0, `{"usd": 0.42}`)
		newer := f.draft("NEW", f.o)
		finish(newer, model.OntologyGenerationSucceeded, 300_000, `{"usd": 0.3, "elapsed_secs": 120}`)
		finish(f.draft("FAILED", f.o), model.OntologyGenerationFailed, 50, "")
		sample := f.draft("SAMPLE", f.o)
		sample.Input.Sample = "acme"
		finish(sample, model.OntologyGenerationSucceeded, 0, "")
		continued := f.draft("CONT", f.o)
		continued.Input.ContinueFrom = old.ID
		require.Error(t, f.db.EnqueueOntologyGeneration(ctx, continued, 100), "the old draft holds no state to continue")
		revision := f.draft("REVISE", f.o)
		revision.Input.Revise = &model.OntologyRevision{ParentVersionID: id26("PVER-NONE"), DryRun: true, Change: model.OntologyEdits{model.OntologyRemove{ItemID: "x"}}}
		finish(revision, model.OntologyGenerationSucceeded, 9, "")
		proposal := f.draft("PROPOSE", f.o)
		proposal.Input.Propose = &model.OntologyPropose{Kind: model.ProposeSplit, VersionID: id26("PVER-NONE")}
		finish(proposal, model.OntologyGenerationSucceeded, 9, "")
		elsewhere := f.draft("ELSEWHERE", otherOntology)
		elsewhere.WorkspaceID = other
		finish(elsewhere, model.OntologyGenerationSucceeded, 7, "")
		_, err := testDB.Exec(`UPDATE foundry_ontology_generations SET created_at = created_at - INTERVAL 1 HOUR WHERE id=?`, old.ID)
		require.NoError(t, err)

		samples, err := f.db.ListOntologyRateSamples(ctx, f.ws, 10)
		require.NoError(t, err)
		require.Len(t, samples, 2)
		assert.Equal(t, model.OntologyRateSample{SpentUSDMicros: 300_000, ProgressUSD: 0.3, Secs: 120, Units: 1}, samples[0], "newest first, timed by its progress")
		assert.Equal(t, model.OntologyRateSample{ProgressUSD: 0.42, Secs: 90, Units: 3}, samples[1], "an old draft by its progress's USD and its wall clock")
		limited, err := f.db.ListOntologyRateSamples(ctx, f.ws, 1)
		require.NoError(t, err)
		assert.Len(t, limited, 1)
	})

	// A plan step's rates read the workspace's succeeded steps that draft or
	// redraft a subgraph, newest first, by their own sources: no exports
	// revision, nothing that failed, no whole draft and nothing of another
	// workspace. A whole draft's rates read no step.
	t.Run("lists the plan steps that measure rates", func(t *testing.T) {
		f := newPlanFixture(t, "STEPRATES")
		p := f.newPlan("A")
		require.NoError(t, f.db.CreateOntologyPlan(ctx, p))
		run := func(gen *model.OntologyGeneration, outcome model.OntologyGenerationOutcome, progress string) {
			t.Helper()
			current, err := f.db.GetOntologyPlan(ctx, f.o.ID, p.ID)
			require.NoError(t, err)
			_, err = f.db.AdvanceOntologyPlan(ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanProposed, model.PlanRunning},
				Revision: current.Revision, Gen: gen, PerHour: 10, Update: model.PlanUpdate{State: model.PlanRunning}})
			require.NoError(t, err)
			f.claim(t, gen.ID)
			require.NoError(t, f.db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", outcome))
			_, err = testDB.Exec(`UPDATE foundry_ontology_generations SET progress=CAST(? AS JSON),
  started_at=finished_at - INTERVAL 90 SECOND WHERE id=?`, nullable(progress), gen.ID)
			require.NoError(t, err)
		}
		step0 := f.step("SR0", p.ID, 0, model.PlanStepDraft, true, "")
		v0 := f.version(step0.ID, "SR0", "done")
		run(step0, model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded, Result: v0, SpentUSDMicros: 200_000},
			`{"usd": 0.2, "elapsed_secs": 40}`)
		failed := f.step("SR1", p.ID, 1, model.PlanStepDraft, false, v0.ID)
		run(failed, model.OntologyGenerationOutcome{Status: model.OntologyGenerationFailed, Error: "the agent stopped", SpentUSDMicros: 9}, "")
		step1 := f.step("SR2", p.ID, 1, model.PlanStepRedraft, false, v0.ID)
		step1.Input.Scope.Sources = []string{"src_b", "src_c", "src_d"}
		v1 := f.version(step1.ID, "SR2", "done")
		run(step1, model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded, Result: v1}, `{"usd": 0.6}`)
		exports := f.step("SR3", p.ID, 1, model.PlanStepExports, false, "")
		exports.Input.Revise = &model.OntologyRevision{ParentVersionID: v1.ID, Change: model.OntologyPartition{
			Subgraphs: map[string]model.OntologySubgraphPlan{"core": {Description: "Customers."}}, Homes: model.OntologyHomes{Types: map[string]string{}}}}
		run(exports, model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded, Result: f.version(exports.ID, "SR3", "done"),
			SpentUSDMicros: 7}, "")
		_, err := testDB.Exec(`UPDATE foundry_ontology_generations SET created_at = created_at - INTERVAL 1 HOUR WHERE id=?`, step0.ID)
		require.NoError(t, err)
		whole := f.draft("SRWHOLE", f.other)
		require.NoError(t, f.db.EnqueueOntologyGeneration(ctx, whole, 100))
		f.claim(t, whole.ID)
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, whole.ID, "worker-1", model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded,
			SpentUSDMicros: 5, Result: &model.OntologyVersion{ID: id26("PVER-SRWHOLE"), WorkspaceID: f.ws, OntologyID: f.other.ID,
				Format: model.OntologyFormatAgentBundle, Source: model.OntologySourceGenerated, GenerationID: &whole.ID,
				Definition: json.RawMessage(`{"format":"agent_bundle","status":"done"}`), DocumentSetIDs: &[]string{}}}))

		samples, err := f.db.ListOntologyStepRateSamples(ctx, f.ws, 10)
		require.NoError(t, err)
		require.Len(t, samples, 2)
		assert.Equal(t, model.OntologyRateSample{ProgressUSD: 0.6, Secs: 90, Units: 3}, samples[0], "newest first, by its own sources and wall clock")
		assert.Equal(t, model.OntologyRateSample{SpentUSDMicros: 200_000, ProgressUSD: 0.2, Secs: 40, Units: 1}, samples[1])
		limited, err := f.db.ListOntologyStepRateSamples(ctx, f.ws, 1)
		require.NoError(t, err)
		assert.Len(t, limited, 1)
		elsewhere, err := f.db.ListOntologyStepRateSamples(ctx, id26("PL-WS-STEPRATES-OTHER"), 10)
		require.NoError(t, err)
		assert.Empty(t, elsewhere, "another workspace's steps are its own")
		drafts, err := f.db.ListOntologyRateSamples(ctx, f.ws, 10)
		require.NoError(t, err)
		require.Len(t, drafts, 1, "a whole draft's rates read no step")
		assert.EqualValues(t, 5, drafts[0].SpentUSDMicros)
	})
}

// nullable is s, or SQL NULL for "".
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
