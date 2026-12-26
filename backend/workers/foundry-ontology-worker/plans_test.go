package foundryontologyworker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/ontologygen"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// noPlans is a store with no plans, whose workspace has drafted nothing to
// measure rates by (or samples) and has no versions: the run sweep finds
// nothing to move.
type noPlans struct {
	store.Unimplemented
	samples, steps []model.OntologyRateSample
}

func (noPlans) ListRunningPlans(context.Context, int) ([]*model.OntologyPlan, error) { return nil, nil }
func (noPlans) ExpireOntologyPlans(context.Context, time.Time) (int, error)          { return 0, nil }
func (p noPlans) ListOntologyRateSamples(context.Context, string, int) ([]model.OntologyRateSample, error) {
	return p.samples, nil
}
func (p noPlans) ListOntologyStepRateSamples(context.Context, string, int) ([]model.OntologyRateSample, error) {
	return p.steps, nil
}
func (noPlans) GetOntologyVersion(context.Context, string, string) (*model.OntologyVersion, error) {
	return nil, store.ErrNotFound
}

type plannerFunc func(ctx context.Context, gen *model.OntologyGeneration) (ontologygen.Result, error)

func (f plannerFunc) Propose(ctx context.Context, gen *model.OntologyGeneration, _ int, report ontologyagent.Report) (ontologygen.Result, error) {
	report(ctx, model.OntologyGenerationProgress{Phase: model.GenerationPreparing})
	return f(ctx, gen)
}

// capPlanner is a plannerFunc that records the unit cap it was asked to
// plan within.
type capPlanner struct {
	plannerFunc
	unitCap int
}

func (p *capPlanner) Propose(ctx context.Context, gen *model.OntologyGeneration, unitCap int, report ontologyagent.Report) (ontologygen.Result, error) {
	p.unitCap = unitCap
	return p.plannerFunc.Propose(ctx, gen, unitCap, report)
}

// proposed is the agent's Plan result for a draft proposal: core, then
// sales using it, over a set each.
func proposed() *model.DraftPlan {
	return &model.DraftPlan{Goal: "Sales over customers", LeftOut: []model.PlanLeftOut{}, Entries: []model.PlanEntry{
		{Name: "core", Description: "Customers.", Uses: []string{}, Mode: model.PlanEntryDraft, Sources: []model.PlanSourceRef{{Source: model.PlanSet{SetID: "set-1"}}}},
		{Name: "sales", Description: "Orders.", Uses: []string{"core"}, Mode: model.PlanEntryDraft, Sources: []model.PlanSourceRef{{Source: model.PlanSet{SetID: "set-2"}}}},
	}}
}

// A planning generation goes to the planner, never the generator, and
// succeeds with its proposal and no version or load: a draft proposal's
// with the plan it makes, validated and estimated at a plan step's rates
// (the workspace's plan steps', else its whole drafts' scaled), a split's
// with none. A proposal ending for good keeps its result; a retry stores
// none. Every outcome carries what the attempt spent.
func TestProposals(t *testing.T) {
	raw := json.RawMessage(`{"status":"planned","plan":{}}`)
	for _, tc := range []struct {
		name    string
		kind    model.ProposeKind
		base    string
		samples []model.OntologyRateSample
		steps   []model.OntologyRateSample
		answer  func() (ontologygen.Result, error)
		// status and error are the outcome's; plan is a plan made, and
		// proposal the result stored.
		status    model.OntologyGenerationStatus
		retry     bool
		error     string
		plan      bool
		proposal  bool
		perUnit   int64
		estimated int64
		measured  bool
		// unitCap is what the planner was asked to plan within.
		unitCap int
	}{
		{name: "a draft proposal makes its plan", kind: model.ProposeDraft,
			answer: func() (ontologygen.Result, error) {
				return ontologygen.Result{Proposal: raw, Plan: proposed(), SpentUSDMicros: 30_000}, nil
			},
			status: model.OntologyGenerationSucceeded, plan: true, proposal: true, perUnit: 250_000, estimated: 500_000, unitCap: 16},
		{name: "estimated at the workspace's drafts' rates, scaled for a step", kind: model.ProposeDraft,
			samples: []model.OntologyRateSample{{SpentUSDMicros: 400_000, Secs: 60, Units: 1}, {ProgressUSD: 0.4, Secs: 60, Units: 1}, {SpentUSDMicros: 800_000, Secs: 120, Units: 2}},
			answer: func() (ontologygen.Result, error) {
				return ontologygen.Result{Proposal: raw, Plan: proposed(), SpentUSDMicros: 30_000}, nil
			},
			status: model.OntologyGenerationSucceeded, plan: true, proposal: true, perUnit: 760_000, estimated: 1_520_000, unitCap: 5},
		{name: "estimated at the workspace's plan steps' rates", kind: model.ProposeDraft,
			samples: []model.OntologyRateSample{{SpentUSDMicros: 400_000, Secs: 60, Units: 1}, {ProgressUSD: 0.4, Secs: 60, Units: 1}, {SpentUSDMicros: 800_000, Secs: 120, Units: 2}},
			steps:   []model.OntologyRateSample{{SpentUSDMicros: 500_000, Secs: 60, Units: 1}, {SpentUSDMicros: 1_000_000, Secs: 120, Units: 2}, {ProgressUSD: 1.5, Secs: 180, Units: 3}},
			answer: func() (ontologygen.Result, error) {
				return ontologygen.Result{Proposal: raw, Plan: proposed(), SpentUSDMicros: 30_000}, nil
			},
			status: model.OntologyGenerationSucceeded, plan: true, proposal: true, perUnit: 500_000, estimated: 1_000_000, measured: true, unitCap: 8},
		{name: "a split's proposal makes none", kind: model.ProposeSplit,
			answer: func() (ontologygen.Result, error) {
				return ontologygen.Result{Proposal: raw, SpentUSDMicros: 30_000}, nil
			},
			status: model.OntologyGenerationSucceeded, proposal: true},
		{name: "a draft proposal with no plan fails", kind: model.ProposeDraft,
			answer: func() (ontologygen.Result, error) {
				return ontologygen.Result{Proposal: raw, SpentUSDMicros: 30_000}, nil
			},
			status: model.OntologyGenerationFailed, error: "the ontology agent proposed no plan", proposal: true},
		{name: "a plan Helix can't run fails", kind: model.ProposeDraft,
			answer: func() (ontologygen.Result, error) {
				p := proposed()
				p.Entries[1].Name = "core"
				return ontologygen.Result{Proposal: raw, Plan: p, SpentUSDMicros: 30_000}, nil
			},
			status: model.OntologyGenerationFailed, error: "the ontology agent proposed a plan Helix can't run: ", proposal: true},
		{name: "a base gone since fails", kind: model.ProposeDraft, base: "v-gone",
			answer: func() (ontologygen.Result, error) {
				return ontologygen.Result{Proposal: raw, Plan: proposed(), SpentUSDMicros: 30_000}, nil
			},
			status: model.OntologyGenerationFailed, error: "the version the plan was proposed over was deleted", proposal: true},
		{name: "a failure for good keeps the result", kind: model.ProposeSplit,
			answer: func() (ontologygen.Result, error) {
				return ontologygen.Result{Proposal: raw, SpentUSDMicros: 30_000}, &ontologygen.Failure{Message: "the plan didn't fit", Permanent: true}
			},
			status: model.OntologyGenerationFailed, error: "the plan didn't fit", proposal: true},
		{name: "a retry stores none", kind: model.ProposeDraft,
			answer: func() (ontologygen.Result, error) {
				return ontologygen.Result{Proposal: raw, SpentUSDMicros: 30_000}, errors.New("agent unavailable")
			},
			retry: true, error: "the generation failed; Helix will retry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gen := &model.OntologyGeneration{ID: "g1", WorkspaceID: "ws-1", OntologyID: "ont-1", Attempts: 1,
				Input: model.OntologyGenerationInput{Propose: &model.OntologyPropose{Kind: tc.kind, BaseVersionID: tc.base, LoadWhenDone: true}}}
			q := newQueue(gen)
			task := newTask(q, func(context.Context, *model.OntologyGeneration) (ontologygen.Result, error) {
				t.Fatal("a proposal never drafts")
				return ontologygen.Result{}, nil
			})
			task.cfg.MaxTables, task.cfg.Agent.Limits = 50, config.AgentLimits{MaxUSD: 5, MaxSteps: 200, MaxWallSecs: 1200}
			task.plans = noPlans{samples: tc.samples, steps: tc.steps}
			var asked *model.OntologyGeneration
			planner := &capPlanner{plannerFunc: func(_ context.Context, g *model.OntologyGeneration) (ontologygen.Result, error) {
				asked = g
				return tc.answer()
			}}
			task.planner = planner
			task.settle(context.Background())
			got := q.outcomes["g1"]
			if asked != gen {
				t.Fatalf("the planner was asked %+v", asked)
			}
			if got.Status != tc.status || (got.RetryAt != nil) != tc.retry || !strings.HasPrefix(got.Error, tc.error) || (tc.error == "") != (got.Error == "") {
				t.Fatalf("outcome %+v", got)
			}
			if got.Result != nil || got.Load != nil || got.SpentUSDMicros != 30_000 {
				t.Fatalf("a proposal stored a version, a load or the wrong spend: %+v", got)
			}
			if (len(got.Proposal) > 0) != tc.proposal || tc.proposal && string(got.Proposal) != string(raw) {
				t.Fatalf("proposal %s", got.Proposal)
			}
			if tc.unitCap != 0 && planner.unitCap != tc.unitCap {
				t.Fatalf("planned within %d sources a step, want %d", planner.unitCap, tc.unitCap)
			}
			if (got.ProposedPlan != nil) != tc.plan {
				t.Fatalf("proposed plan %+v", got.ProposedPlan)
			}
			if tc.plan {
				p := got.ProposedPlan
				if p.ID == "" || len(p.Plan.Entries) != 2 || p.Estimate == nil || p.Estimate.Rates.USDMicrosPerUnit != tc.perUnit ||
					p.Estimate.USDMicros != tc.estimated || p.Estimate.CeilingUSDMicros != tc.estimated*3/2 || p.Estimate.Measured != tc.measured {
					t.Fatalf("plan %+v, estimate %+v", p, p.Estimate)
				}
			}
			if len(q.progress["g1"]) == 0 {
				t.Fatal("the proposal reported no progress")
			}
		})
	}
}

// A proposal the store keeps refusing ends failed with its result and what
// it spent, as a draft that can't be stored does.
func TestProposalStoreRefused(t *testing.T) {
	raw := json.RawMessage(`{"status":"planned"}`)
	gen := &model.OntologyGeneration{ID: "g1", WorkspaceID: "ws-1", OntologyID: "ont-1", Attempts: 1,
		Input: model.OntologyGenerationInput{Propose: &model.OntologyPropose{Kind: model.ProposeSplit}}}
	q := newQueue(gen)
	refused := errors.New("store down")
	q.finishErrs = []error{refused, refused, refused}
	task := newTask(q, nil)
	task.finishPause = time.Millisecond
	task.planner = plannerFunc(func(context.Context, *model.OntologyGeneration) (ontologygen.Result, error) {
		return ontologygen.Result{Proposal: raw, SpentUSDMicros: 12_000}, nil
	})
	task.settle(context.Background())
	got := q.outcomes["g1"]
	if got.RetryAt == nil || got.Error != "Helix could not store the ontology agent's proposal; Helix will retry" || got.SpentUSDMicros != 12_000 ||
		len(got.Proposal) > 0 {
		t.Fatalf("outcome %+v", got)
	}
}

// A plan step drafts as any draft does, its scope reaching the generator,
// and its version is stored with what it spent; an exports step is a
// partition revision, which keeps its parent's rule counts, every rule
// evaluated, so the version loads.
func TestPlanStepDispatch(t *testing.T) {
	t.Run("a draft step", func(t *testing.T) {
		scope := &model.OntologyScope{Subgraph: "sales", Description: "Orders.", Uses: []string{"core"}, Sources: []string{"set-2"}}
		gen := &model.OntologyGeneration{ID: "g1", WorkspaceID: "ws-1", OntologyID: "ont-1", Attempts: 1, Input: model.OntologyGenerationInput{
			BaseVersionID: "v1", Plan: &model.OntologyPlanStep{PlanID: "p1", Entry: 1, Mode: model.PlanStepDraft}, Scope: scope}}
		q := newQueue(gen)
		var drafted *model.OntologyGeneration
		task := newTask(q, func(_ context.Context, g *model.OntologyGeneration) (ontologygen.Result, error) {
			drafted = g
			return ontologygen.Result{Format: model.OntologyFormatAgentBundle, Definition: json.RawMessage(`{"status":"done"}`), SpentUSDMicros: 90_000}, nil
		})
		task.planner = plannerFunc(func(context.Context, *model.OntologyGeneration) (ontologygen.Result, error) {
			t.Fatal("a step proposes nothing")
			return ontologygen.Result{}, nil
		})
		task.settle(context.Background())
		got := q.outcomes["g1"]
		if drafted == nil || drafted.Input.Scope != scope || got.Status != model.OntologyGenerationSucceeded || got.Result == nil ||
			got.Result.Source != model.OntologySourceGenerated || got.SpentUSDMicros != 90_000 || got.Load != nil || got.ProposedPlan != nil {
			t.Fatalf("outcome %+v, drafted %+v", got, drafted)
		}
	})

	t.Run("an exports step", func(t *testing.T) {
		f, task, q := newSplitFixture(t)
		parent, _ := json.Marshal(ontologyagent.Definition{Format: "agent_bundle", Status: ontologyagent.StatusDone, Rules: &ontologyagent.RuleCounts{Count: 6, Evaluated: 6},
			OntologyTOML: splitParent, MappingsTOML: splitMappings, Draft: json.RawMessage(`{"items":{}}`), Questions: json.RawMessage(`[]`)})
		f.parent.Definition = parent
		reply := ontologyagent.ReviseResult{}
		if err := json.Unmarshal(splitReply(t, splitDone, splitMappings), &reply); err != nil {
			t.Fatal(err)
		}
		reply.Rules = &ontologyagent.RuleCounts{Count: 6, Evaluated: 6}
		f.reply, _ = json.Marshal(reply)
		gen := q.pending[0]
		gen.Input.Plan = &model.OntologyPlanStep{PlanID: "p1", Entry: 1, Mode: model.PlanStepExports}
		task.generator = generatorFunc(func(context.Context, *model.OntologyGeneration) (ontologygen.Result, error) {
			t.Fatal("an exports step is a revision")
			return ontologygen.Result{}, nil
		})
		task.process(context.Background(), gen)
		got := q.outcomes[gen.ID]
		if got.Status != model.OntologyGenerationSucceeded || got.Result == nil || got.Result.Source != model.OntologySourceManual {
			t.Fatalf("outcome %+v", got)
		}
		got.Result.GenerationID = &gen.ID
		if why, err := ontologyagent.LoadRefusal(got.Result); err != nil || why != "" {
			t.Fatalf("the exports version doesn't load: %q, %v", why, err)
		}
	})
}
