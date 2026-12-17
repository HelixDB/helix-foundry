package foundryontologyworker

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/ontologygen"
	"github.com/helixdb/helix-foundry/backend/ontologyplan"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The run sweep: each tick ends the plans left waiting past their expiry,
// then moves every running plan whose steps have all ended one move along
// (ontologyplan.Decide): a hold, its next step queued, or its end. The
// moves are compare-and-sets on the plan's revision, so workers sweeping at
// once queue a step once: the one that loses reads the plan again next
// tick. The sweep runs whatever foundry.ontology.split_subgraphs says: a
// plan made while it was on still ends, so its ontology is freed.

// planStore is what the run sweep and a proposal's plan read and write: the
// plans, their steps and what those made, and the sources a step reads
// (ontologyplan.RunStore), the workspace's drafts that measure its rates,
// and the plans' moves.
type planStore interface {
	ontologyplan.RunStore
	ListRunningPlans(ctx context.Context, limit int) ([]*model.OntologyPlan, error)
	ExpireOntologyPlans(ctx context.Context, now time.Time) (int, error)
	AdvanceOntologyPlan(ctx context.Context, args model.AdvanceArgs) (*model.OntologyPlan, error)
	ListOntologyRateSamples(ctx context.Context, workspaceID string, limit int) ([]model.OntologyRateSample, error)
}

// planner runs planning generations (Input.Propose): the agent's Plan call.
type planner interface {
	// Propose runs gen's Plan call; unitCap is the most own sources a
	// draft plan's step drafts.
	Propose(ctx context.Context, gen *model.OntologyGeneration, unitCap int, report ontologyagent.Report) (ontologygen.Result, error)
}

// planBatch is how many running plans one tick moves along; the next tick
// moves more. Plans waiting for a step are never listed, so they never
// crowd out the rest.
const planBatch = 50

// expirePlans ends the plans left proposed or holding past their expiry as
// expired, which frees their ontologies.
func (t *Task) expirePlans(ctx context.Context) {
	n, err := t.plans.ExpireOntologyPlans(ctx, t.now())
	switch {
	case err != nil:
		log.From(ctx).Error("expire subgraph plans failed", "err", err)
	case n > 0:
		plansMoved.WithLabelValues("expired").Add(float64(n))
		log.From(ctx).Info("expired subgraph plans left waiting", "plans", n)
	}
}

// advancePlans moves each running plan whose steps have all ended one move
// along (advancePlan).
func (t *Task) advancePlans(ctx context.Context) {
	plans, err := t.plans.ListRunningPlans(ctx, planBatch)
	if err != nil {
		log.From(ctx).Error("list running subgraph plans failed", "err", err)
		return
	}
	for _, plan := range plans {
		if ctx.Err() != nil {
			return
		}
		t.advancePlan(ctx, plan)
	}
}

// advancePlan reads plan's run and makes its next move (ontologyplan.Decide,
// which checks the driver and builds the step): a hold, which waits for a
// person (expiring after model.HoldingPlanTTL); the next step queued, as
// its driver; or done, which frees the ontology and, with load_when_done,
// makes the head current and loads it (planLoad). A move refused because
// the plan moved on meanwhile (a person paused, continued or cancelled it,
// or another worker moved it first) or its ontology went is no error: the
// next tick reads it again. A failed read is logged and retried next tick.
func (t *Task) advancePlan(ctx context.Context, plan *model.OntologyPlan) {
	logger := log.From(ctx).With("plan", plan.ID, "ontology", plan.OntologyID, "workspace", plan.WorkspaceID)
	run, err := ontologyplan.ReadRun(ctx, t.plans, plan)
	if err != nil {
		logger.Error("read a subgraph plan's run failed", "err", err)
		return
	}
	d, err := ontologyplan.Decide(ctx, t.planDeps, t.driver, plan, run)
	if err != nil {
		logger.Warn("decide a subgraph plan's next step failed; the next sweep tries again", "err", err)
		return
	}
	if d.Wait {
		return
	}
	args := model.AdvanceArgs{PlanID: plan.ID, From: []model.PlanState{model.PlanRunning}, Revision: plan.Revision, Update: d.Update, Gen: d.Gen,
		PerHour: t.cfg.PerHour}
	if d.Done {
		args.Update = model.PlanUpdate{State: model.PlanDone}
		head, err := run.Head(ctx)
		if err != nil {
			logger.Warn("read a subgraph plan's head failed; the next sweep tries again", "err", err)
			return
		}
		if plan.LoadWhenDone && head != nil {
			args.Load = t.planLoad(ctx, plan, head)
		}
	}
	moved, err := t.plans.AdvanceOntologyPlan(ctx, args)
	switch {
	case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrNotFound):
		logger.Info("a subgraph plan moved on before the sweep's move; the next sweep reads it again", "err", err)
		return
	case err != nil:
		logger.Error("move a subgraph plan failed", "err", err)
		return
	}
	outcome := string(moved.State)
	switch {
	case moved.Hold != nil:
		outcome = string(moved.Hold.Reason)
		logger.Info("subgraph plan holds", "reason", moved.Hold.Reason, "entry", moved.Hold.Entry)
	case d.Gen != nil:
		outcome = "queued"
		logger.Info("subgraph plan queued its next step", "generation", d.Gen.ID, "entry", d.Gen.Input.Plan.Entry, "mode", d.Gen.Input.Plan.Mode)
	default:
		logger.Info("subgraph plan done", "loading", args.Load != nil)
	}
	plansMoved.WithLabelValues(outcome).Inc()
}

// planLoad is the load of head, the last version of a plan just done with
// load_when_done, that ending it queues once it has made head current
// (AdvanceArgs.Load), credited to its driver under the token
// model.PlanDoneLoadTokenPrefix and the plan's id. The person who confirmed
// the plan chose this, so no warning about unverified subgraphs stands in
// its way. It is nil, and the plan ends with head left for review, when a
// load would refuse head or the month's loads are spent (versionLoad).
func (t *Task) planLoad(ctx context.Context, plan *model.OntologyPlan, head *model.OntologyVersion) *model.FoundryGraphJob {
	driver := plan.CreatedByUserID
	if plan.DriverUserID != nil {
		driver = *plan.DriverUserID
	}
	return t.versionLoad(ctx, head, &driver, model.PlanDoneLoadTokenPrefix+plan.ID)
}

// planRates are the workspace's measured draft rates and the unit cap they
// give under a turn's caps: the most own sources one plan step drafts. A
// read that fails is an error a retry may clear.
func (t *Task) planRates(ctx context.Context, workspaceID string) (model.PlanRates, int, error) {
	stored, err := t.plans.ListOntologyRateSamples(ctx, workspaceID, ontologyplan.MaxRateSamples)
	if err != nil {
		return model.PlanRates{}, 0, fmt.Errorf("read the workspace's drafts: %w", err)
	}
	samples := make([]ontologyplan.RateSample, 0, len(stored))
	for _, r := range stored {
		samples = append(samples, ontologyplan.SampleOf(r))
	}
	rates := ontologyplan.MeasureRates(samples)
	limits := t.cfg.Agent.Limits
	return rates, ontologyplan.UnitCap(ontologyplan.Limits{MaxUSDMicros: int64(math.Round(limits.MaxUSD * 1e6)), MaxWallSecs: int64(limits.MaxWallSecs)}, rates), nil
}

// proposedPlan is the plan a draft proposal that succeeded makes, from the
// plan the agent proposed (result.Plan): expanded and validated over the
// proposal's base (none for an ontology with no version, the only kind a
// draft proposal is asked for) under the caps a person's plan is held to,
// and estimated at the workspace's rates (planRates). A plan that fails
// them is a failure for good in their words: Confirm would run it as it is.
// Reads that fail are an error a retry may clear.
func (t *Task) proposedPlan(ctx context.Context, gen *model.OntologyGeneration, result ontologygen.Result, rates model.PlanRates,
	unitCap int) (*model.ProposedPlan, error) {
	if result.Plan == nil {
		return nil, &ontologygen.Failure{Message: "the ontology agent proposed no plan", Permanent: true}
	}
	var base *ontologyplan.Base
	if baseID := gen.Input.Propose.BaseVersionID; baseID != "" {
		v, err := t.plans.GetOntologyVersion(ctx, gen.OntologyID, baseID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, &ontologygen.Failure{Message: "the version the plan was proposed over was deleted", Permanent: true, Err: err}
		}
		if err != nil {
			return nil, fmt.Errorf("get the proposal's base: %w", err)
		}
		b, refusal, err := ontologyplan.BaseOf(ctx, t.plans, v)
		switch {
		case err != nil:
			return nil, fmt.Errorf("read the proposal's base: %w", err)
		case refusal != nil:
			return nil, &ontologygen.Failure{Message: refusal.Message, Permanent: true}
		}
		base = b
	}
	plan := ontologyplan.Expand(*result.Plan, base)
	if err := ontologyplan.Validate(plan, base, ontologyplan.Caps{UnitCap: unitCap, MaxTables: t.cfg.MaxTables}); err != nil {
		return nil, &ontologygen.Failure{Message: "the ontology agent proposed a plan Helix can't run: " + err.Error(), Permanent: true, Err: err}
	}
	estimate := ontologyplan.Estimate(plan, rates)
	return &model.ProposedPlan{ID: id.New(), Plan: plan, Estimate: &estimate}, nil
}
