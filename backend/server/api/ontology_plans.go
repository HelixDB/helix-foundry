package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/onboarding/companyresearch/calls"
	"github.com/helixdb/helix-foundry/backend/ontology/draftplan"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// Subgraph plans (build spec L4, B4): an ordered list of subgraphs drafted
// one at a time as scoped generations, each step's version the next one's
// base. A plan is made over the ontology's newest finished version
// (planBase). The agent proposes a plan for an ontology with none
// (ProposeOntologyPlan); a person writes one over a split one (Add or
// Redraft a subgraph, CreateOntologyPlan), edits it while proposed, then
// confirms, continues, pauses or cancels it (RunOntologyPlan). The run
// sweep (foundry-ontology-worker) moves a running plan along between
// steps; Confirm and Continue queue the step they start themselves, built
// by package draftplan as the sweep builds it. Every RPC here is
// refused while the deployment doesn't split (FOUNDRY_SUBGRAPH_SPLIT_OFF).

// The reasons a plan's refusals carry (google.rpc.ErrorInfo, domain
// foundryDomain), which the site reads.
const (
	reasonSplitOff    = "FOUNDRY_SUBGRAPH_SPLIT_OFF"
	reasonPlanLive    = "FOUNDRY_SUBGRAPH_PLAN_LIVE"
	reasonBaseUnsplit = "FOUNDRY_SUBGRAPH_BASE_UNSPLIT"
	reasonBaseSplit   = "FOUNDRY_SUBGRAPH_BASE_SPLIT"
	reasonPlanStale   = "FOUNDRY_SUBGRAPH_PLAN_STALE"
	planLiveMessage   = "a subgraph plan is running on this ontology: pause or cancel it first"
	planStaleMessage  = "this plan changed since you read it: reload it and try again"
	draftLiveMessage  = "a draft is running on this ontology: wait for it to end or cancel it"
	planNotProposed   = "only a proposed plan can be edited or confirmed"
)

// splitOff refuses a subgraph RPC while the deployment doesn't split.
func (s *Service) splitOff(workspaceID string) error {
	if s.deps.Cfg.Foundry.Ontology.SplitSubgraphs {
		return nil
	}
	return foundryPrecondition(workspaceID, reasonSplitOff, "splitting an ontology into subgraphs is off in this deployment")
}

// planLive is a write refused while a plan of the ontology runs or holds.
func planLive(workspaceID string) error {
	return foundryPrecondition(workspaceID, reasonPlanLive, planLiveMessage)
}

// planWriterOf is the person writing a plan of workspaceID, as themselves
// (personCallerOf): a plan's steps are drafted as its driver, so a grantee
// or a service key is PERMISSION_DENIED. A host that reads roles refuses
// anyone but an owner or admin running a plan (manager), since the run
// sweep holds a plan whose driver isn't one.
func (s *Service) planWriterOf(ctx context.Context, workspaceID string, manager bool) (string, error) {
	c, err := s.personCallerOf(ctx, workspaceID)
	switch {
	case status.Code(err) == codes.PermissionDenied:
		return "", status.Error(codes.PermissionDenied, "subgraph plans are people's: sign in to Foundry as yourself")
	case err != nil:
		return "", err
	case manager && s.deps.People != nil && !c.manager:
		return "", status.Error(codes.PermissionDenied, "only the workspace's owners and admins run subgraph plans")
	}
	return c.userID, nil
}

// planDeps are what building a plan's step reads.
func (s *Service) planDeps() draftplan.Deps {
	return draftplan.Deps{
		Store: s.deps.DB, AI: &ai.Resolver{DB: s.deps.DB, Deployment: s.deps.AI, Plans: s.deps.AIPlans},
		MaxTables: s.deps.Cfg.Foundry.Ontology.MaxTables, MaxDocumentSets: s.deps.Cfg.Foundry.Ontology.MaxDocumentSets,
	}
}

// planBase is the version a plan of the ontology is made over, with its
// definition: its newest finished one, since no step can build on a draft
// that stopped early; nil when it has none.
func (s *Service) planBase(ctx context.Context, ontologyID string) (*foundrymodel.OntologyVersion, error) {
	id, err := s.deps.DB.NewestFinishedOntologyVersion(ctx, ontologyID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "find the ontology's newest finished version: %v", err)
	}
	if id == "" {
		return nil, nil
	}
	return s.loadOntologyVersion(ctx, ontologyID, id)
}

// refuseRunningPlan is PLAN_LIVE while the ontology's plan runs or holds.
func (s *Service) refuseRunningPlan(ctx context.Context, o *foundrymodel.FoundryOntology) error {
	switch p, err := s.deps.DB.LiveOntologyPlan(ctx, o.ID); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil
	case err != nil:
		return status.Errorf(codes.Internal, "get the ontology's plan: %v", err)
	case p.State.Running():
		return planLive(o.WorkspaceID)
	}
	return nil
}

// enqueueRefusal answers a refusal of EnqueueOntologyGeneration.
func (s *Service) enqueueRefusal(ws string, err error) error {
	perHour := s.deps.Cfg.Foundry.Ontology.PerHour
	switch {
	case errors.Is(err, foundrystore.ErrPlanLive):
		return planLive(ws)
	case errors.Is(err, foundrystore.ErrConflict):
		return status.Error(codes.AlreadyExists, generationLive)
	case errors.Is(err, foundrystore.ErrLimitExceeded):
		return status.Errorf(codes.ResourceExhausted, "a workspace may start %d ontology generations an hour; try again later", perHour)
	case errors.Is(err, foundrystore.ErrNotFound):
		return status.Error(codes.NotFound, "ontology not found")
	}
	return status.Errorf(codes.Internal, "queue ontology generation: %v", err)
}

// ProposeOntologyPlan queues the agent's proposal of a plan for an ontology
// with no finished version yet (every draft of it stopped early, if it has
// any), from Generate's sources (resolved as GenerateOntology
// resolves them) and goal: a counted generation (Input.Propose, kind draft)
// that rides the draft lane and stores a proposed plan, not a version. An
// ontology with a finished version is refused: an unsplit one is split first
// (FOUNDRY_SUBGRAPH_BASE_UNSPLIT), a split one gets subgraphs added or
// redrafted by hand (FOUNDRY_SUBGRAPH_BASE_SPLIT). load_when_done needs the
// write scope GenerateOntology's load_when_ready needs.
func (s *Service) ProposeOntologyPlan(ctx context.Context, req *foundryv1.ProposeOntologyPlanRequest) (*foundryv1.OntologyGenerationResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	ws := o.WorkspaceID
	if err := s.splitOff(ws); err != nil {
		return nil, err
	}
	userID, err := s.planWriterOf(ctx, ws, false)
	if err != nil {
		return nil, err
	}
	if err := s.requireAI(ctx, ws); err != nil {
		return nil, err
	}
	if err := s.requireAllowance(ctx, ws); err != nil {
		return nil, err
	}
	if utf8.RuneCountInString(req.GetGoal()) > maxOntologyGoalChars {
		return nil, status.Errorf(codes.InvalidArgument, "goal is longer than %d characters", maxOntologyGoalChars)
	}
	if req.GetNoConnectors() && len(req.GetConnectorIds()) > 0 {
		return nil, status.Error(codes.InvalidArgument, "connector_ids must be empty with no_connectors")
	}
	switch v, err := s.planBase(ctx, o.ID); {
	case err != nil:
		return nil, err
	case v != nil && len(v.Subgraphs) == 0:
		return nil, foundryPrecondition(ws, reasonBaseUnsplit, "split this version into subgraphs first")
	case v != nil:
		return nil, foundryPrecondition(ws, reasonBaseSplit, "this ontology is split: add or redraft a subgraph")
	}
	if err := s.refuseRunningPlan(ctx, o); err != nil {
		return nil, err
	}
	if req.GetLoadWhenDone() {
		if _, write := actor(ctx).Scope(ws); !write.Allows(o.ProjectID) {
			return nil, status.Error(codes.PermissionDenied,
				"loading the plan's last version writes this ontology's database, which you can't write: propose without load_when_done, or ask a workspace admin for access")
		}
	}
	input, err := s.draftSources(ctx, ws, draftSelection{
		connectorIDs: req.GetConnectorIds(), setIDs: req.GetDocumentSetIds(), noConnectors: req.GetNoConnectors(), eventSources: req.GetEventSources(),
	})
	if err != nil {
		return nil, err
	}
	if err := s.checkDraftSize(ctx, ws, input); err != nil {
		return nil, err
	}
	input.Propose = &foundrymodel.OntologyPropose{Kind: foundrymodel.ProposeDraft, LoadWhenDone: req.GetLoadWhenDone()}
	title := "Plan subgraphs"
	gen := &foundrymodel.OntologyGeneration{ID: id.New(), WorkspaceID: ws, OntologyID: o.ID, Title: &title, RequestedByUserID: &userID, Input: input}
	if goal := req.GetGoal(); goal != "" {
		gen.Goal = &goal
	}
	if err := s.deps.DB.EnqueueOntologyGeneration(ctx, gen, s.deps.Cfg.Foundry.Ontology.PerHour); err != nil {
		return nil, s.enqueueRefusal(ws, err)
	}
	return s.ontologyGenerationResponse(ctx, o.ID, gen.ID, false)
}

// ProposeOntologySubgraphs queues the agent's proposal of a partition of a
// version into subgraphs (L2's split editor's Propose with the agent): a
// generation (Input.Propose, kind split) reading the version's generation's
// inputs and scope, as a revision reads them, whose result is a proposal
// (on GetOntologyGeneration), never a version. Only a version Revise takes.
func (s *Service) ProposeOntologySubgraphs(ctx context.Context, req *foundryv1.ProposeOntologySubgraphsRequest) (*foundryv1.OntologyGenerationResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	ws := o.WorkspaceID
	if err := s.splitOff(ws); err != nil {
		return nil, err
	}
	userID, err := s.planWriterOf(ctx, ws, false)
	if err != nil {
		return nil, err
	}
	if err := s.requireAI(ctx, ws); err != nil {
		return nil, err
	}
	if err := s.requireAllowance(ctx, ws); err != nil {
		return nil, err
	}
	v, err := s.loadOntologyVersion(ctx, o.ID, req.GetVersionId())
	if err != nil {
		return nil, err
	}
	if err := revisable(v); err != nil {
		return nil, err
	}
	inputs, err := s.deps.DB.GetOntologyGeneration(ctx, o.ID, *v.GenerationID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.FailedPrecondition, "the version's generation is unavailable")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "get the version's generation: %v", err)
	}
	scope, err := s.ontologyVersionScope(ctx, v)
	if err != nil {
		return nil, err
	}
	title := "Propose subgraphs"
	gen := &foundrymodel.OntologyGeneration{ID: id.New(), WorkspaceID: ws, OntologyID: o.ID, Goal: inputs.Goal, Title: &title, RequestedByUserID: &userID,
		Input: foundrymodel.OntologyGenerationInput{Tables: inputs.Input.Tables, Documents: inputs.Input.Documents, DocumentSetIDs: scope,
			Propose: &foundrymodel.OntologyPropose{Kind: foundrymodel.ProposeSplit, VersionID: v.ID}}}
	if err := s.deps.DB.EnqueueOntologyGeneration(ctx, gen, s.deps.Cfg.Foundry.Ontology.PerHour); err != nil {
		return nil, s.enqueueRefusal(ws, err)
	}
	return s.ontologyGenerationResponse(ctx, o.ID, gen.ID, false)
}

// CreateOntologyPlan stores a person's plan (Add or Redraft a subgraph)
// over the ontology's newest finished version, which must be split: expanded with
// its dependents when it asks (draftplan.Expand), validated
// (draftplan.Validate, INVALID_ARGUMENT in its words) and estimated at
// the workspace's measured rates. It replaces a proposed plan, and is
// refused while one runs or holds.
func (s *Service) CreateOntologyPlan(ctx context.Context, req *foundryv1.CreateOntologyPlanRequest) (*foundryv1.OntologyPlanResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	ws := o.WorkspaceID
	if err := s.splitOff(ws); err != nil {
		return nil, err
	}
	userID, err := s.planWriterOf(ctx, ws, false)
	if err != nil {
		return nil, err
	}
	draft, err := draftPlanOf(req.GetPlan())
	if err != nil {
		return nil, err
	}
	v, err := s.planBase(ctx, o.ID)
	switch {
	case err != nil:
		return nil, err
	case v == nil:
		return nil, status.Error(codes.FailedPrecondition, "this ontology has no finished version yet: have the agent propose a plan, or draft it whole")
	case len(v.Subgraphs) == 0:
		return nil, foundryPrecondition(ws, reasonBaseUnsplit, "split this version into subgraphs first")
	}
	base, refusal, err := draftplan.BaseOf(ctx, s.deps.DB, v)
	switch {
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read the plan's base: %v", err)
	case refusal != nil:
		return nil, status.Error(codes.FailedPrecondition, refusal.Message)
	}
	draft, estimate, err := s.checkedPlan(ctx, ws, draft, base)
	if err != nil {
		return nil, err
	}
	plan := &foundrymodel.OntologyPlan{ID: id.New(), WorkspaceID: ws, OntologyID: o.ID, Plan: draft, BaseVersionID: &v.ID, ReviewAfterFirst: true,
		Estimate: &estimate, CreatedByUserID: userID}
	switch err := s.deps.DB.CreateOntologyPlan(ctx, plan); {
	case errors.Is(err, foundrystore.ErrConflict):
		return nil, planLive(ws)
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "ontology not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "create plan: %v", err)
	}
	return s.planResponse(ctx, o.ID, plan.ID)
}

// checkedPlan is draft expanded, validated over base and estimated.
func (s *Service) checkedPlan(ctx context.Context, ws string, draft foundrymodel.DraftPlan, base *draftplan.Base) (foundrymodel.DraftPlan, foundrymodel.PlanEstimate, error) {
	// A plan step's rates, from the workspace's newest plan steps, else its
	// whole drafts scaled.
	rates, err := draftplan.ReadRates(ctx, s.deps.DB, ws)
	if err != nil {
		return foundrymodel.DraftPlan{}, foundrymodel.PlanEstimate{}, status.Errorf(codes.Internal, "%v", err)
	}
	draft = draftplan.Expand(draft, base)
	if err := draftplan.Validate(draft, base, draftplan.Caps{UnitCap: s.unitCap(rates.PlanRates), MaxTables: s.deps.Cfg.Foundry.Ontology.MaxTables}); err != nil {
		return foundrymodel.DraftPlan{}, foundrymodel.PlanEstimate{}, status.Error(codes.InvalidArgument, err.Error())
	}
	return draft, draftplan.Estimate(draft, rates), nil
}

// unitCap is the most own sources one entry drafts at rates, under the
// ontology agent's turn caps.
func (s *Service) unitCap(rates foundrymodel.PlanRates) int {
	limits := s.deps.Cfg.Foundry.Ontology.Agent.Limits
	return draftplan.UnitCap(draftplan.Limits{MaxUSDMicros: int64(math.Round(limits.MaxUSD * 1e6)), MaxWallSecs: int64(limits.MaxWallSecs)}, rates)
}

// ontologyPlan reads one of an ontology's plans, its failure a status.
func (s *Service) ontologyPlan(ctx context.Context, ontologyID, planID string) (*foundrymodel.OntologyPlan, error) {
	if planID == "" {
		return nil, status.Error(codes.InvalidArgument, "plan_id is required")
	}
	p, err := s.deps.DB.GetOntologyPlan(ctx, ontologyID, planID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "plan not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "get plan: %v", err)
	}
	return p, nil
}

// GetOntologyPlan answers a plan with its steps, what they spent, its head
// and caps, and what its last step wanted while it holds for that.
func (s *Service) GetOntologyPlan(ctx context.Context, req *foundryv1.GetOntologyPlanRequest) (*foundryv1.OntologyPlanResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	// Read whatever foundry.ontology.split_subgraphs says: a plan made while
	// it was on keeps other writers out until it ends, so it can always be
	// seen, paused and cancelled.
	return s.planResponse(ctx, o.ID, req.GetPlanId())
}

// UpdateOntologyPlan replaces a proposed plan's subgraphs, checked over the
// version it was made over as CreateOntologyPlan checks them, if its
// revision is still the one sent (FOUNDRY_SUBGRAPH_PLAN_STALE otherwise).
func (s *Service) UpdateOntologyPlan(ctx context.Context, req *foundryv1.UpdateOntologyPlanRequest) (*foundryv1.OntologyPlanResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	ws := o.WorkspaceID
	if err := s.splitOff(ws); err != nil {
		return nil, err
	}
	if _, err := s.planWriterOf(ctx, ws, false); err != nil {
		return nil, err
	}
	draft, err := draftPlanOf(req.GetPlan())
	if err != nil {
		return nil, err
	}
	plan, err := s.ontologyPlan(ctx, o.ID, req.GetPlanId())
	if err != nil {
		return nil, err
	}
	if plan.State != foundrymodel.PlanProposed {
		return nil, status.Error(codes.FailedPrecondition, planNotProposed)
	}
	var base *draftplan.Base
	if plan.BaseVersionID != nil {
		v, err := s.loadOntologyVersion(ctx, o.ID, *plan.BaseVersionID)
		if err != nil {
			return nil, err
		}
		var refusal *draftplan.Refusal
		switch base, refusal, err = draftplan.BaseOf(ctx, s.deps.DB, v); {
		case err != nil:
			return nil, status.Errorf(codes.Internal, "read the plan's base: %v", err)
		case refusal != nil:
			return nil, status.Error(codes.FailedPrecondition, refusal.Message)
		}
	}
	draft, estimate, err := s.checkedPlan(ctx, ws, draft, base)
	if err != nil {
		return nil, err
	}
	switch _, err := s.deps.DB.UpdateOntologyPlan(ctx, foundrymodel.OntologyPlanEdit{
		OntologyID: o.ID, PlanID: plan.ID, Revision: int(req.GetRevision()), Plan: draft, Estimate: &estimate,
	}); {
	case errors.Is(err, foundrystore.ErrConflict):
		return nil, foundryPrecondition(ws, reasonPlanStale, planStaleMessage)
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "plan not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "update plan: %v", err)
	}
	return s.planResponse(ctx, o.ID, plan.ID)
}

// RunOntologyPlan confirms, continues, pauses or cancels a plan at the
// revision sent (FOUNDRY_SUBGRAPH_PLAN_STALE when it moved on):
//   - confirm (proposed → running), an owner or admin's: refused while a
//     generation of the ontology is live, or once the plan's base is no
//     longer the newest finished version; the caller drives it, its ceiling defaults to the
//     estimate's, and it reviews after its first entry unless told not to.
//     Its first step is built (draftplan.Decide) and queued with it,
//     counted: a full hour is RESOURCE_EXHAUSTED with Generate's words, a
//     step that can't be built FAILED_PRECONDITION in its words, and either
//     way the plan stays proposed;
//   - continue (holding → running), an owner or admin's, who drives it from
//     then on, by its hold: review and exports SKIP acknowledge the step;
//     exports APPLY queues a partition revision of the head adding what the
//     step wanted, and the entry's uses with it; failed queues the entry
//     again; capped continues the stopped step's draft; ceiling needs
//     max_usd_micros above what the run spent, or, once the AI the
//     workspace's plan includes decides, goes up by half without one; the
//     rest build the next step again. Continue is the resume: it clears a pause asked for. A
//     move that leads to another hold (a review past the ceiling, say)
//     writes that hold with what the continue settled; the same hold again,
//     or a step that still can't be built, is FAILED_PRECONDITION and
//     nothing is written; nothing left to draft leaves the plan running for
//     the run sweep to end;
//   - pause (running): the run holds once its live step ends;
//   - cancel (proposed, running or holding): the plan ends cancelled, and
//     its live step is cancelled after.
//
// Confirm and continue need foundry.ontology.split_subgraphs, and the AI the
// workspace's plan includes not used up (FOUNDRY_AI_ALLOWANCE_USED); pause
// and cancel don't, so a plan made while it was on can always be ended.
func (s *Service) RunOntologyPlan(ctx context.Context, req *foundryv1.RunOntologyPlanRequest) (*foundryv1.OntologyPlanResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	ws := o.WorkspaceID
	_, drives := req.GetAction().(*foundryv1.RunOntologyPlanRequest_Confirm)
	if _, continues := req.GetAction().(*foundryv1.RunOntologyPlanRequest_Continue); continues {
		drives = true
	}
	if drives {
		// Pause and cancel end what a plan made while the flag was on
		// holds, whatever it says now; only driving one on needs it.
		if err := s.splitOff(ws); err != nil {
			return nil, err
		}
	}
	userID, err := s.planWriterOf(ctx, ws, drives)
	if err != nil {
		return nil, err
	}
	plan, err := s.ontologyPlan(ctx, o.ID, req.GetPlanId())
	if err != nil {
		return nil, err
	}
	if int(req.GetRevision()) != plan.Revision {
		return nil, foundryPrecondition(ws, reasonPlanStale, planStaleMessage)
	}
	if drives {
		if err := s.requireAllowance(ctx, ws); err != nil {
			return nil, err
		}
	}
	switch action := req.GetAction().(type) {
	case *foundryv1.RunOntologyPlanRequest_Confirm:
		err = s.confirmPlan(ctx, o, plan, userID, action.Confirm)
	case *foundryv1.RunOntologyPlanRequest_Continue:
		err = s.continuePlan(ctx, o, plan, userID, action.Continue)
	case *foundryv1.RunOntologyPlanRequest_Pause:
		if plan.State != foundrymodel.PlanRunning {
			return nil, status.Error(codes.FailedPrecondition, "only a running plan can be paused")
		}
		pause := true
		err = s.advancePlan(ctx, o, plan, foundrymodel.AdvanceArgs{From: []foundrymodel.PlanState{foundrymodel.PlanRunning},
			Update: foundrymodel.PlanUpdate{State: foundrymodel.PlanRunning, PauseRequested: &pause}})
	case *foundryv1.RunOntologyPlanRequest_Cancel:
		err = s.cancelPlan(ctx, o, plan)
	default:
		return nil, status.Error(codes.InvalidArgument, "choose confirm, continue, pause or cancel")
	}
	if err != nil {
		return nil, err
	}
	return s.planResponse(ctx, o.ID, plan.ID)
}

// advancePlan moves plan along from its revision (args.PlanID and
// args.Revision are plan's), answering the store's refusals: a plan that
// moved on is FOUNDRY_SUBGRAPH_PLAN_STALE, a step that found a generation
// live is FAILED_PRECONDITION, a full hour RESOURCE_EXHAUSTED.
func (s *Service) advancePlan(ctx context.Context, o *foundrymodel.FoundryOntology, plan *foundrymodel.OntologyPlan, args foundrymodel.AdvanceArgs) error {
	args.PlanID, args.Revision, args.PerHour = plan.ID, plan.Revision, s.deps.Cfg.Foundry.Ontology.PerHour
	_, err := s.deps.DB.AdvanceOntologyPlan(ctx, args)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, foundrystore.ErrNotContinuable):
		// continuePlan drafts the entry again.
		return err
	case errors.Is(err, foundrystore.ErrPlanBaseMoved):
		return status.Error(codes.FailedPrecondition, planBaseMovedMessage)
	case errors.Is(err, foundrystore.ErrConflict):
		// The plan moved on, or a generation of the ontology is live.
		if now, readErr := s.ontologyPlan(ctx, o.ID, plan.ID); readErr == nil && now.Revision == plan.Revision {
			return status.Error(codes.FailedPrecondition, draftLiveMessage)
		}
		return foundryPrecondition(o.WorkspaceID, reasonPlanStale, planStaleMessage)
	case errors.Is(err, foundrystore.ErrLimitExceeded):
		return status.Errorf(codes.ResourceExhausted, "a workspace may start %d ontology generations an hour; try again later", s.deps.Cfg.Foundry.Ontology.PerHour)
	case errors.Is(err, foundrystore.ErrNotFound):
		return status.Error(codes.NotFound, "plan not found")
	}
	return status.Errorf(codes.Internal, "advance plan: %v", err)
}

// planBaseMovedMessage refuses a confirm over a base that is no longer the
// ontology's newest finished version: a newer one finished, or (a plan from
// before bases had to be finished) the base's own draft stopped early.
const planBaseMovedMessage = "this plan isn't over the newest finished version: start a new plan on that one"

// confirmPlan is RunOntologyPlan's confirm.
func (s *Service) confirmPlan(ctx context.Context, o *foundrymodel.FoundryOntology, plan *foundrymodel.OntologyPlan, userID string,
	confirm *foundryv1.OntologyPlanConfirm) error {
	ws := o.WorkspaceID
	if plan.State != foundrymodel.PlanProposed {
		return status.Error(codes.FailedPrecondition, planNotProposed)
	}
	if confirm.MaxUsdMicros != nil && confirm.GetMaxUsdMicros() <= 0 {
		return status.Error(codes.InvalidArgument, "max_usd_micros must be positive")
	}
	if confirm.GetLoadWhenDone() {
		if _, write := actor(ctx).Scope(ws); !write.Allows(o.ProjectID) {
			return status.Error(codes.PermissionDenied,
				"loading the plan's last version writes this ontology's database, which you can't write: confirm without load_when_done, or ask a workspace admin for access")
		}
	}
	switch _, err := s.deps.DB.GetActiveOntologyGeneration(ctx, o.ID); {
	case err == nil:
		return status.Error(codes.FailedPrecondition, draftLiveMessage)
	case !errors.Is(err, foundrystore.ErrNotFound):
		return status.Errorf(codes.Internal, "get live ontology generation: %v", err)
	}
	newest, err := s.deps.DB.NewestFinishedOntologyVersion(ctx, o.ID)
	if err != nil {
		return status.Errorf(codes.Internal, "find the ontology's newest finished version: %v", err)
	}
	if !plan.BasedOn(newest) {
		return status.Error(codes.FailedPrecondition, planBaseMovedMessage)
	}
	review := true
	if confirm.ReviewAfterFirst != nil {
		review = confirm.GetReviewAfterFirst()
	}
	var ceiling int64
	switch {
	case confirm.MaxUsdMicros != nil:
		ceiling = confirm.GetMaxUsdMicros()
	case plan.Estimate != nil:
		ceiling = plan.Estimate.CeilingUSDMicros
	}
	load := confirm.GetLoadWhenDone()
	working := *plan
	working.DriverUserID, working.ReviewAfterFirst, working.MaxUSDMicros, working.LoadWhenDone = &userID, review, &ceiling, load
	d, err := s.decidePlan(ctx, &working)
	if err != nil {
		return err
	}
	if d.Gen == nil {
		return refusedStep(d)
	}
	return s.advancePlan(ctx, o, plan, foundrymodel.AdvanceArgs{From: []foundrymodel.PlanState{foundrymodel.PlanProposed}, Gen: d.Gen,
		Update: foundrymodel.PlanUpdate{State: foundrymodel.PlanRunning, Confirm: true, DriverUserID: &userID, ReviewAfterFirst: &review,
			MaxUSDMicros: &ceiling, LoadWhenDone: &load}})
}

// decidePlan reads plan's run and decides its next move.
func (s *Service) decidePlan(ctx context.Context, plan *foundrymodel.OntologyPlan) (draftplan.Decision, error) {
	run, err := draftplan.ReadRun(ctx, s.deps.DB, plan)
	if err != nil {
		return draftplan.Decision{}, status.Errorf(codes.Internal, "read the plan's run: %v", err)
	}
	d, err := draftplan.Decide(ctx, s.planDeps(), draftplan.Managers(s.deps.People), plan, run)
	if err != nil {
		return draftplan.Decision{}, status.Errorf(codes.Unavailable, "build the plan's next step: %v", err)
	}
	return d, nil
}

// refusedStep is a confirm or continue whose step can't be queued: a hold
// in its words, or nothing to draft.
func refusedStep(d draftplan.Decision) error {
	if hold := d.Update.Hold; hold != nil {
		detail := hold.Detail
		if detail == "" {
			detail = fmt.Sprintf("the plan would hold (%s) on entry %d", hold.Reason, hold.Entry+1)
		}
		return status.Error(codes.FailedPrecondition, detail)
	}
	return status.Error(codes.FailedPrecondition, "this plan has nothing left to draft")
}

// continuePlan is RunOntologyPlan's continue.
func (s *Service) continuePlan(ctx context.Context, o *foundrymodel.FoundryOntology, plan *foundrymodel.OntologyPlan, userID string,
	cont *foundryv1.OntologyPlanContinue) error {
	if plan.State != foundrymodel.PlanHolding || plan.Hold == nil {
		return status.Error(codes.FailedPrecondition, "only a plan that holds can be continued")
	}
	hold := *plan.Hold
	exports := cont.GetExports()
	if exports != foundryv1.OntologyPlanExports_ONTOLOGY_PLAN_EXPORTS_UNSPECIFIED && hold.Reason != foundrymodel.HoldExportsWanted {
		return status.Error(codes.InvalidArgument, "exports is for a plan that holds for what its step wanted")
	}
	run, err := draftplan.ReadRun(ctx, s.deps.DB, plan)
	if err != nil {
		return status.Errorf(codes.Internal, "read the plan's run: %v", err)
	}
	// Continue is the resume: a pause asked for while a step ran, which the
	// plan then held for something else, is cleared with it.
	resume := false
	update := foundrymodel.PlanUpdate{State: foundrymodel.PlanRunning, DriverUserID: &userID, PauseRequested: &resume}
	working := *plan
	working.DriverUserID, working.PauseRequested = &userID, false
	if cont.MaxUsdMicros != nil {
		if cont.GetMaxUsdMicros() <= run.Spent() {
			return status.Error(codes.InvalidArgument, "max_usd_micros must exceed what the plan has spent")
		}
		ceiling := cont.GetMaxUsdMicros()
		update.MaxUSDMicros, working.MaxUSDMicros = &ceiling, &ceiling
	}
	last := run.Last()
	acknowledge := func() {
		if last != nil {
			update.Acknowledge = []string{last.ID}
			working.Acknowledged = append(slices.Clone(plan.Acknowledged), last.ID)
		}
	}
	var gen *foundrymodel.OntologyGeneration
	switch hold.Reason {
	case foundrymodel.HoldReview:
		acknowledge()
	case foundrymodel.HoldExportsWanted:
		switch exports {
		case foundryv1.OntologyPlanExports_ONTOLOGY_PLAN_EXPORTS_SKIP:
			acknowledge()
		case foundryv1.OntologyPlanExports_ONTOLOGY_PLAN_EXPORTS_APPLY:
			var entries *foundrymodel.DraftPlan
			if gen, entries, err = s.exportsStep(ctx, plan, run, hold.Entry, userID); err != nil {
				return err
			}
			update.Plan = entries
		default:
			return status.Error(codes.InvalidArgument, "choose whether to add what this step wanted: exports APPLY or SKIP")
		}
	case foundrymodel.HoldCeiling:
		if cont.MaxUsdMicros == nil {
			if !s.deps.Cfg.Billing.AllowanceDecides(time.Now()) {
				return status.Error(codes.InvalidArgument, "raise max_usd_micros above what the plan has spent to continue")
			}
			// Nobody is told what it spent (costless): half as much again.
			ceiling := run.Spent()
			if plan.MaxUSDMicros != nil {
				ceiling = max(ceiling, *plan.MaxUSDMicros)
			}
			ceiling += ceiling/2 + 1
			update.MaxUSDMicros, working.MaxUSDMicros = &ceiling, &ceiling
		}
	case foundrymodel.HoldFailed:
		if gen, err = s.retryStep(ctx, &working, run, hold.Entry, last); err != nil {
			return err
		}
	case foundrymodel.HoldCapped:
		if gen, err = s.continueStep(ctx, &working, run, hold.Entry, last); err != nil {
			return err
		}
	}
	if gen == nil {
		d, err := s.decidePlan(ctx, &working)
		switch {
		case err != nil:
			return err
		case d.Update.Hold != nil && *d.Update.Hold == hold:
			// The same hold again: nothing this continue chose moves it.
			return refusedStep(d)
		case d.Update.Hold != nil:
			// What this continue settled lets the plan go on to another
			// hold (a review past its ceiling, say): written with the
			// acknowledgement and the rest, so the plan shows that hold and
			// its action rather than refusing every continue.
			update.State, update.Hold = foundrymodel.PlanHolding, d.Update.Hold
		}
		// Done queues nothing: the plan runs, and the run sweep ends it.
		gen = d.Gen
	}
	err = s.advancePlan(ctx, o, plan, foundrymodel.AdvanceArgs{From: []foundrymodel.PlanState{foundrymodel.PlanHolding}, Gen: gen, Update: update})
	if errors.Is(err, foundrystore.ErrNotContinuable) {
		// Its draft was taken since it was read: draft the entry again.
		if gen, err = s.retryStep(ctx, &working, run, hold.Entry, nil); err != nil {
			return err
		}
		err = s.advancePlan(ctx, o, plan, foundrymodel.AdvanceArgs{From: []foundrymodel.PlanState{foundrymodel.PlanHolding}, Gen: gen, Update: update})
	}
	return err
}

// retryStep queues entry again after its step failed: an exports revision
// as it was (its input copied), else a draft or redraft of the entry by
// whether the head declares it, built as the sweep builds steps.
func (s *Service) retryStep(ctx context.Context, plan *foundrymodel.OntologyPlan, run *draftplan.Run, entry int,
	last *foundrymodel.OntologyGeneration) (*foundrymodel.OntologyGeneration, error) {
	if last != nil && last.Input.Plan != nil && last.Input.Plan.Mode == foundrymodel.PlanStepExports {
		// A list leaves a revision's partition out: read the step whole.
		full, err := s.deps.DB.GetOntologyGeneration(ctx, plan.OntologyID, last.ID)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "get the failed step: %v", err)
		}
		gen := &foundrymodel.OntologyGeneration{ID: id.New(), WorkspaceID: plan.WorkspaceID, OntologyID: plan.OntologyID, Goal: full.Goal,
			Title: full.Title, RequestedByUserID: plan.DriverUserID, Input: full.Input}
		step := *full.Input.Plan
		step.Counted = false
		gen.Input.Plan = &step
		return gen, nil
	}
	if entry < 0 || entry >= len(plan.Plan.Entries) {
		return nil, status.Error(codes.FailedPrecondition, draftplan.ErrStepEntry.Error())
	}
	head, err := run.Head(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the plan's head: %v", err)
	}
	mode := foundrymodel.PlanStepDraft
	if head != nil && slices.ContainsFunc(head.Subgraphs, func(sg foundrymodel.OntologyVersionSubgraph) bool {
		return sg.Name == plan.Plan.Entries[entry].Name
	}) {
		mode = foundrymodel.PlanStepRedraft
	}
	gen, refusal, err := draftplan.StepInput(ctx, s.planDeps(), plan, draftplan.Enqueue{Entry: entry, Mode: mode}, head)
	switch {
	case err != nil:
		return nil, status.Errorf(codes.Unavailable, "build the plan's next step: %v", err)
	case refusal != nil:
		return nil, status.Error(codes.FailedPrecondition, refusal.Message)
	}
	return gen, nil
}

// continueStep goes on from last's stopped-early draft (Input.ContinueFrom,
// mode continue, uncounted), or drafts entry again when last holds none.
func (s *Service) continueStep(ctx context.Context, plan *foundrymodel.OntologyPlan, run *draftplan.Run, entry int,
	last *foundrymodel.OntologyGeneration) (*foundrymodel.OntologyGeneration, error) {
	if last == nil || !last.Continuable || last.Input.Plan == nil || last.Input.Plan.Mode == foundrymodel.PlanStepExports {
		return s.retryStep(ctx, plan, run, entry, nil)
	}
	gen := &foundrymodel.OntologyGeneration{ID: id.New(), WorkspaceID: plan.WorkspaceID, OntologyID: plan.OntologyID, Goal: last.Goal,
		Title: last.Title, RequestedByUserID: plan.DriverUserID, Input: last.Input}
	gen.Input.ContinueFrom = last.ID
	gen.Input.Plan = &foundrymodel.OntologyPlanStep{PlanID: plan.ID, Entry: last.Input.Plan.Entry, Mode: foundrymodel.PlanStepContinue}
	return gen, nil
}

// exportsStep is the partition revision of run's head that adds what the
// entry's last step wanted (draftplan.WithWanted): the head's partition
// with the wanted exports and uses, reading the head's generation's inputs
// and scope as a revision does, uncounted; and the plan with the entry's
// uses added, which the same transaction stores.
func (s *Service) exportsStep(ctx context.Context, plan *foundrymodel.OntologyPlan, run *draftplan.Run, entry int,
	userID string) (*foundrymodel.OntologyGeneration, *foundrymodel.DraftPlan, error) {
	head, err := run.Head(ctx)
	if err != nil {
		return nil, nil, status.Errorf(codes.Internal, "read the plan's head: %v", err)
	}
	last := run.Last()
	if last == nil || head == nil || head.GenerationID == nil || entry < 0 || entry >= len(plan.Plan.Entries) {
		return nil, nil, status.Error(codes.FailedPrecondition, "this plan has no step whose version can take the exports it wanted")
	}
	wanted := run.Wanted[last.ID]
	name := plan.Plan.Entries[entry].Name
	var def engine.Definition
	if err := json.Unmarshal(head.Definition, &def); err != nil {
		return nil, nil, status.Errorf(codes.Internal, "read the plan's head: %v", err)
	}
	partition, err := draftplan.PartitionOf(def.OntologyTOML)
	if err != nil {
		return nil, nil, status.Errorf(codes.Internal, "read the plan's head: %v", err)
	}
	if partition, err = draftplan.WithWanted(partition, name, wanted); err != nil {
		return nil, nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	inputs, err := s.deps.DB.GetOntologyGeneration(ctx, plan.OntologyID, *head.GenerationID)
	if err != nil {
		return nil, nil, status.Errorf(codes.Internal, "get the head's generation: %v", err)
	}
	scope, err := s.ontologyVersionScope(ctx, head)
	if err != nil {
		return nil, nil, err
	}
	title := "Add exports to " + name
	gen := &foundrymodel.OntologyGeneration{ID: id.New(), WorkspaceID: plan.WorkspaceID, OntologyID: plan.OntologyID, Goal: inputs.Goal, Title: &title,
		RequestedByUserID: &userID, Input: foundrymodel.OntologyGenerationInput{Tables: inputs.Input.Tables, Documents: inputs.Input.Documents,
			DocumentSetIDs: scope, Revise: &foundrymodel.OntologyRevision{ParentVersionID: head.ID, Change: partition},
			Plan: &foundrymodel.OntologyPlanStep{PlanID: plan.ID, Entry: entry, Mode: foundrymodel.PlanStepExports}}}
	entries := plan.Plan
	entries.Entries = slices.Clone(plan.Plan.Entries)
	uses := slices.Clone(entries.Entries[entry].Uses)
	if wanted != nil {
		for _, u := range wanted.Uses {
			if u != name && !slices.Contains(uses, u) {
				uses = append(uses, u)
			}
		}
	}
	entries.Entries[entry].Uses = uses
	return gen, &entries, nil
}

// cancelPlan is RunOntologyPlan's cancel: the plan first, so no sweep
// queues another step, then its live step.
func (s *Service) cancelPlan(ctx context.Context, o *foundrymodel.FoundryOntology, plan *foundrymodel.OntologyPlan) error {
	if !plan.State.Live() {
		return status.Error(codes.FailedPrecondition, "this plan already ended")
	}
	if err := s.advancePlan(ctx, o, plan, foundrymodel.AdvanceArgs{
		From:   []foundrymodel.PlanState{foundrymodel.PlanProposed, foundrymodel.PlanRunning, foundrymodel.PlanHolding},
		Update: foundrymodel.PlanUpdate{State: foundrymodel.PlanCancelled},
	}); err != nil {
		return err
	}
	steps, err := s.deps.DB.ListPlanSteps(ctx, plan.ID)
	if err != nil {
		return status.Errorf(codes.Internal, "list plan steps: %v", err)
	}
	for _, step := range steps {
		if step.Status == foundrymodel.OntologyGenerationQueued || step.Status == foundrymodel.OntologyGenerationRunning ||
			step.Status == foundrymodel.OntologyGenerationNeedsInput {
			if err := s.deps.DB.CancelOntologyGeneration(ctx, o.ID, step.ID); err != nil && !errors.Is(err, foundrystore.ErrNotFound) {
				return status.Errorf(codes.Internal, "cancel the plan's live step: %v", err)
			}
		}
	}
	return nil
}

// VerifyOntologySubgraph records that the caller verified a version's
// subgraph as it is: the digest sent must be the subgraph's, so a person
// verifies only what they saw. A version from before digests can't be
// verified.
func (s *Service) VerifyOntologySubgraph(ctx context.Context, req *foundryv1.VerifyOntologySubgraphRequest) (*foundryv1.OntologyVersionSubgraphResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	ws := o.WorkspaceID
	if err := s.splitOff(ws); err != nil {
		return nil, err
	}
	userID, err := s.planWriterOf(ctx, ws, false)
	if err != nil {
		return nil, err
	}
	v, err := s.loadOntologyVersion(ctx, o.ID, req.GetVersionId())
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(v.Subgraphs, func(sg foundrymodel.OntologyVersionSubgraph) bool { return sg.Name == req.GetName() })
	switch {
	case i < 0:
		return nil, status.Errorf(codes.NotFound, "this version has no subgraph called %q", req.GetName())
	case v.Subgraphs[i].Digest == "":
		return nil, status.Error(codes.FailedPrecondition, "Create a new version to verify its subgraphs")
	case req.GetDigest() != v.Subgraphs[i].Digest:
		return nil, status.Error(codes.FailedPrecondition, "this subgraph isn't what you verified: reload the version and check it again")
	}
	review := &foundrymodel.OntologySubgraphReview{OntologyID: o.ID, WorkspaceID: ws, Digest: v.Subgraphs[i].Digest, NameAt: v.Subgraphs[i].Name,
		VersionID: v.ID, VerifiedByUserID: userID}
	switch err := s.deps.DB.VerifySubgraph(ctx, review); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "ontology version not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "verify subgraph: %v", err)
	}
	out := ontologySubgraphsToProto(v.Subgraphs[i : i+1])[0]
	out.Digest = review.Digest
	out.Review = &foundryv1.OntologySubgraphReview{State: foundryv1.OntologySubgraphReviewState_ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED,
		ByName: s.displayName(ctx, userID), At: timestamppb.New(review.VerifiedAt)}
	return &foundryv1.OntologyVersionSubgraphResponse{Subgraph: out}, nil
}

// displayName is the name Foundry shows for userID; "" when the host has
// none to give.
func (s *Service) displayName(ctx context.Context, userID string) string {
	if s.deps.People == nil {
		return ""
	}
	name, err := s.deps.People.DisplayName(ctx, userID)
	if err != nil {
		return ""
	}
	return name
}

// AdviseOntologyPlan suggests planning subgraphs or one draft from a goal
// and the chosen data (companyresearch.AdvicePrompt): an owner or admin's,
// on the workspace's extraction model, recorded in the research ledger as
// plan_advice under its own caps (foundry.ontology.plan_advice), which
// never count against research and goals. After the caller and the goal
// are checked, any failure (no model, a cap, the budget, the workspace's AI
// used up, the model's answer) suggests one draft with no reason: advice never stands in the
// way of a draft.
func (s *Service) AdviseOntologyPlan(ctx context.Context, req *foundryv1.AdviseOntologyPlanRequest) (*foundryv1.AdviseOntologyPlanResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, researchDeadline)
	defer cancel()
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	if err := s.splitOff(ws); err != nil {
		return nil, err
	}
	userID, err := s.researchCallerOf(ctx, ws)
	if err != nil {
		return nil, err
	}
	goal := strings.TrimSpace(req.GetGoal())
	switch {
	case goal == "":
		return nil, status.Error(codes.InvalidArgument, "goal is required")
	case utf8.RuneCountInString(goal) > maxOntologyGoalChars:
		return nil, status.Errorf(codes.InvalidArgument, "goal is longer than %d characters", maxOntologyGoalChars)
	}
	oneDraft := &foundryv1.AdviseOntologyPlanResponse{Suggest: foundryv1.OntologyPlanSuggestion_ONTOLOGY_PLAN_SUGGESTION_ONE_DRAFT}
	logger := log.From(ctx)
	inventory, err := s.adviceInventory(ctx, ws, req)
	if err != nil {
		logger.Warn("plan advice: read the data", "err", err)
		return oneDraft, nil
	}
	m, err := s.researchModelOf(ctx, ws)
	if err != nil {
		return oneDraft, nil
	}
	call := calls.Advice(m.binding, goal, inventory)
	row := &foundrymodel.FoundryCompanyResearch{ID: id.New(), WorkspaceID: ws, UserID: userID, Kind: foundrymodel.FoundryCompanyResearchPlanAdvice}
	spend, err := s.startResearch(ctx, row, m, call.Worst(), s.deps.Cfg.FoundryAt(time.Now()).Ontology.PlanAdvice)
	if err != nil {
		return oneDraft, nil
	}
	advice, cost, failure := call.Run(ctx)
	_ = s.finishResearch(ctx, row, spend, nil, cost, failure)
	if failure != "" {
		logger.Info("plan advice failed", "failure", failure)
		return oneDraft, nil
	}
	if !advice.Plan {
		return &foundryv1.AdviseOntologyPlanResponse{Suggest: oneDraft.Suggest, Reason: advice.Reason}, nil
	}
	return &foundryv1.AdviseOntologyPlanResponse{Suggest: foundryv1.OntologyPlanSuggestion_ONTOLOGY_PLAN_SUGGESTION_PLAN, Reason: advice.Reason}, nil
}

// adviceMaxTables bounds the tables an advice names of one connection.
const adviceMaxTables = 30

// adviceInventory is the chosen data, by name only: each connection with
// its kind and tables (every one that isn't an API source when none is
// chosen, as a draft reads them), each chosen set with its documents, and
// each API source with how it is read. An id the workspace doesn't have is
// left out: advice only suggests.
func (s *Service) adviceInventory(ctx context.Context, ws string, req *foundryv1.AdviseOntologyPlanRequest) (string, error) {
	connectors, err := s.deps.DB.ListConnectors(ctx, ws)
	if err != nil {
		return "", err
	}
	var lines []string
	for _, c := range connectors {
		if foundrymodel.TakesPieces(c.Kind) || len(req.GetConnectorIds()) > 0 && !slices.Contains(req.GetConnectorIds(), c.ID) {
			continue
		}
		tables, err := s.deps.DB.ListConnectorTables(ctx, ws, c.ID)
		if err != nil {
			return "", err
		}
		names := make([]string, 0, min(len(tables), adviceMaxTables))
		for _, t := range tables[:min(len(tables), adviceMaxTables)] {
			names = append(names, t.TableName)
		}
		line := fmt.Sprintf("Connection %s (%s): %s", c.Name, c.Kind, strings.Join(names, ", "))
		if more := len(tables) - len(names); more > 0 {
			line += fmt.Sprintf(" and %d more", more)
		}
		lines = append(lines, line)
	}
	byID := map[string]*foundrymodel.Connector{}
	for _, c := range connectors {
		byID[c.ID] = c
	}
	for _, pick := range req.GetEventSources() {
		if c, ok := byID[pick.GetConnectorId()]; ok && foundrymodel.TakesPieces(c.Kind) {
			how := "its pieces as records"
			if pick.GetMode() == foundryv1.FoundryEventSourceMode_FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION {
				how = "its pieces as documents"
			}
			lines = append(lines, fmt.Sprintf("API source %s: %s", c.Name, how))
		}
	}
	if len(req.GetDocumentSetIds()) > 0 {
		sets, err := s.deps.DB.ListFoundryDocumentSets(ctx, ws)
		if err != nil {
			return "", err
		}
		for _, set := range sets {
			if slices.Contains(req.GetDocumentSetIds(), set.ID) {
				lines = append(lines, fmt.Sprintf("Document set %s: %d documents", set.Name, set.Documents))
			}
		}
	}
	return strings.Join(lines, "\n"), nil
}

// planResponse answers a plan as GetOntologyPlan does.
func (s *Service) planResponse(ctx context.Context, ontologyID, planID string) (*foundryv1.OntologyPlanResponse, error) {
	plan, err := s.ontologyPlan(ctx, ontologyID, planID)
	if err != nil {
		return nil, err
	}
	run, err := draftplan.ReadRun(ctx, s.deps.DB, plan)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the plan's run: %v", err)
	}
	out := &foundryv1.OntologyPlan{
		Id: plan.ID, OntologyId: plan.OntologyID, State: string(plan.State), Revision: int32(plan.Revision), Plan: draftPlanToProto(plan.Plan),
		ReviewAfterFirst: plan.ReviewAfterFirst, PauseRequested: plan.PauseRequested, MaxUsdMicros: plan.MaxUSDMicros, LoadWhenDone: plan.LoadWhenDone,
		CreatedByUserId: plan.CreatedByUserID, CreatedAt: timestamppb.New(plan.CreatedAt), UpdatedAt: timestamppb.New(plan.UpdatedAt),
		SpentUsdMicros: run.Spent(), MaxTables: int32(max(s.deps.Cfg.Foundry.Ontology.MaxTables, 0)),
	}
	for _, f := range []struct{ src, dst *string }{{plan.BaseVersionID, &out.BaseVersionId}, {plan.ProposedByGenerationID, &out.ProposedByGenerationId},
		{plan.DriverUserID, &out.DriverUserId}} {
		if f.src != nil {
			*f.dst = *f.src
		}
	}
	if plan.ConfirmedAt != nil {
		out.ConfirmedAt = timestamppb.New(*plan.ConfirmedAt)
	}
	if plan.ExpiresAt != nil {
		out.ExpiresAt = timestamppb.New(*plan.ExpiresAt)
	}
	out.HeadVersionId = run.HeadID
	rates := foundrymodel.PlanRates{}
	if e := plan.Estimate; e != nil {
		rates = e.Rates
		out.Estimate = &foundryv1.OntologyPlanEstimate{UsdMicros: e.USDMicros, Secs: e.Secs, CeilingUsdMicros: e.CeilingUSDMicros,
			UsdMicrosPerUnit: e.Rates.USDMicrosPerUnit, SecsPerUnit: e.Rates.SecsPerUnit, Samples: int32(e.Rates.Samples), Measured: e.Measured}
		for _, entry := range e.Entries {
			out.Estimate.Entries = append(out.Estimate.Entries, &foundryv1.OntologyPlanEntryEstimate{Units: int32(entry.Units), UsdMicros: entry.USDMicros, Secs: entry.Secs})
		}
	}
	out.UnitCap = int32(s.unitCap(rates))
	if h := plan.Hold; h != nil {
		out.HoldReason, out.HoldEntry, out.HoldDetail = string(h.Reason), int32(h.Entry), h.Detail
		if last := run.Last(); h.Reason == foundrymodel.HoldExportsWanted && last != nil {
			if w := run.Wanted[last.ID]; w != nil {
				out.Wanted = &foundryv1.OntologyPlanWanted{Uses: w.Uses}
				for _, e := range w.Exports {
					out.Wanted.Exports = append(out.Wanted.Exports, &foundryv1.OntologyPlanWantedExport{Subgraph: e.Subgraph, Type: e.Type})
				}
			}
		}
	}
	answerWait := s.deps.Cfg.Foundry.Ontology.AnswerWait()
	for i, step := range run.Steps {
		shown := ontologyGenerationToProto(step, false, answerWait)
		out.Steps = append(out.Steps, &foundryv1.OntologyPlanStep{
			GenerationId: step.ID, Entry: int32(step.Input.Plan.Entry), Mode: string(step.Input.Plan.Mode),
			Status: shown.GetStatus(), Progress: shown.GetProgress(), SpentUsdMicros: step.SpentUSDMicros, ResultVersionId: shown.GetResultVersionId(),
			Error: shown.GetError(), CreatedAt: shown.GetCreatedAt(), FinishedAt: shown.GetFinishedAt(), AnswersDueAt: shown.GetAnswersDueAt(),
			Finished: run.Views[i].Finished,
		})
	}
	return &foundryv1.OntologyPlanResponse{Plan: out}, nil
}

// draftPlanOf is a plan as a request writes it: its shape only, which
// draftplan.Validate judges.
func draftPlanOf(in *foundryv1.OntologyPlanDraft) (foundrymodel.DraftPlan, error) {
	if in == nil {
		return foundrymodel.DraftPlan{}, status.Error(codes.InvalidArgument, "plan is required")
	}
	out := foundrymodel.DraftPlan{Goal: in.GetGoal(), IncludeDependents: in.GetIncludeDependents(), Entries: []foundrymodel.PlanEntry{},
		LeftOut: []foundrymodel.PlanLeftOut{}}
	for i, e := range in.GetEntries() {
		mode := foundrymodel.PlanEntryMode(e.GetMode())
		if mode != foundrymodel.PlanEntryDraft && mode != foundrymodel.PlanEntryRedraft {
			return foundrymodel.DraftPlan{}, status.Errorf(codes.InvalidArgument, "entry %d's mode is draft or redraft, not %q", i+1, e.GetMode())
		}
		entry := foundrymodel.PlanEntry{Name: e.GetName(), Description: e.GetDescription(), Uses: append([]string{}, e.GetUses()...), Mode: mode,
			Sources: []foundrymodel.PlanSourceRef{}}
		for _, src := range e.GetSources() {
			ref, err := planSourceOf(src)
			if err != nil {
				return foundrymodel.DraftPlan{}, status.Errorf(codes.InvalidArgument, "entry %d: %v", i+1, err)
			}
			entry.Sources = append(entry.Sources, ref)
		}
		out.Entries = append(out.Entries, entry)
	}
	for _, l := range in.GetLeftOut() {
		ref, err := planSourceOf(l.GetSource())
		if err != nil {
			return foundrymodel.DraftPlan{}, status.Errorf(codes.InvalidArgument, "left out: %v", err)
		}
		out.LeftOut = append(out.LeftOut, foundrymodel.PlanLeftOut{Source: ref, Reason: l.GetReason()})
	}
	return out, nil
}

// planSourceOf is one source of a plan as a request writes it.
func planSourceOf(in *foundryv1.OntologyPlanSource) (foundrymodel.PlanSourceRef, error) {
	switch src := in.GetSource().(type) {
	case *foundryv1.OntologyPlanSource_Table:
		return foundrymodel.PlanSourceRef{Source: foundrymodel.PlanTable{ConnectorID: src.Table.GetConnectorId(), Table: src.Table.GetTable()}}, nil
	case *foundryv1.OntologyPlanSource_File:
		return foundrymodel.PlanSourceRef{Source: foundrymodel.PlanFile{DocumentID: src.File}}, nil
	case *foundryv1.OntologyPlanSource_Set:
		return foundrymodel.PlanSourceRef{Source: foundrymodel.PlanSet{SetID: src.Set}}, nil
	case *foundryv1.OntologyPlanSource_EventSource:
		mode, ok := map[foundryv1.FoundryEventSourceMode]foundrymodel.PlanEventMode{
			foundryv1.FoundryEventSourceMode_FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED: foundrymodel.PlanEventStructured,
			foundryv1.FoundryEventSourceMode_FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION: foundrymodel.PlanEventExtraction,
		}[src.EventSource.GetMode()]
		if !ok {
			return foundrymodel.PlanSourceRef{}, errors.New("choose how the plan reads each API source: structured or extraction")
		}
		return foundrymodel.PlanSourceRef{Source: foundrymodel.PlanEventSource{ConnectorID: src.EventSource.GetConnectorId(), Mode: mode}}, nil
	}
	return foundrymodel.PlanSourceRef{}, errors.New("each source is a table, a file, a set or an API source")
}

// draftPlanToProto is a stored plan as answers show it.
func draftPlanToProto(p foundrymodel.DraftPlan) *foundryv1.OntologyPlanDraft {
	out := &foundryv1.OntologyPlanDraft{Goal: p.Goal, IncludeDependents: p.IncludeDependents}
	for _, e := range p.Entries {
		entry := &foundryv1.OntologyPlanEntry{Name: e.Name, Description: e.Description, Uses: e.Uses, Mode: string(e.Mode)}
		for _, src := range e.Sources {
			entry.Sources = append(entry.Sources, planSourceToProto(src))
		}
		out.Entries = append(out.Entries, entry)
	}
	for _, l := range p.LeftOut {
		out.LeftOut = append(out.LeftOut, &foundryv1.OntologyPlanLeftOut{Source: planSourceToProto(l.Source), Reason: l.Reason})
	}
	return out
}

// planSourceToProto is one source of a plan as answers show it.
func planSourceToProto(ref foundrymodel.PlanSourceRef) *foundryv1.OntologyPlanSource {
	switch src := ref.Source.(type) {
	case foundrymodel.PlanTable:
		return &foundryv1.OntologyPlanSource{Source: &foundryv1.OntologyPlanSource_Table{
			Table: &foundryv1.OntologyGenerationTable{ConnectorId: src.ConnectorID, Table: src.Table}}}
	case foundrymodel.PlanFile:
		return &foundryv1.OntologyPlanSource{Source: &foundryv1.OntologyPlanSource_File{File: src.DocumentID}}
	case foundrymodel.PlanSet:
		return &foundryv1.OntologyPlanSource{Source: &foundryv1.OntologyPlanSource_Set{Set: src.SetID}}
	case foundrymodel.PlanEventSource:
		mode := foundryv1.FoundryEventSourceMode_FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED
		if src.Mode == foundrymodel.PlanEventExtraction {
			mode = foundryv1.FoundryEventSourceMode_FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION
		}
		return &foundryv1.OntologyPlanSource{Source: &foundryv1.OntologyPlanSource_EventSource{
			EventSource: &foundryv1.FoundryEventSourcePick{ConnectorId: src.ConnectorID, Mode: mode}}}
	}
	return &foundryv1.OntologyPlanSource{}
}

// withSubgraphReviews adds to versions' answers (outs, in the same order,
// each one's subgraphs as ontologySubgraphsToProto lists them) each
// subgraph's digest and review and, with sources, the sources it reads
// (draftplan.VersionSources). Only while the deployment splits, and
// never for a grantee, whose answer omits them.
//
// A subgraph is verified when a review of the ontology has its digest, and
// changed since when the newest review of its name has another.
func (s *Service) withSubgraphReviews(ctx context.Context, ontologyID string, versions []*foundrymodel.OntologyVersion,
	outs []*foundryv1.OntologyVersion, sources bool) error {
	if !s.deps.Cfg.Foundry.Ontology.SplitSubgraphs || !slices.ContainsFunc(versions, func(v *foundrymodel.OntologyVersion) bool { return len(v.Subgraphs) > 0 }) {
		return nil
	}
	if _, grantee := access.GranteeFrom(ctx); grantee {
		return nil
	}
	reviews, err := s.deps.DB.ListSubgraphReviews(ctx, ontologyID)
	if err != nil {
		return status.Errorf(codes.Internal, "list subgraph reviews: %v", err)
	}
	names := map[string]string{}
	nameOf := func(userID string) string {
		if name, ok := names[userID]; ok {
			return name
		}
		names[userID] = s.displayName(ctx, userID)
		return names[userID]
	}
	for k, v := range versions {
		var bySubgraph map[string][]foundrymodel.PlanSourceRef
		if sources {
			if bySubgraph, err = draftplan.VersionSources(ctx, s.deps.DB, v); err != nil {
				return status.Errorf(codes.Internal, "read the version's sources: %v", err)
			}
		}
		for i, sg := range v.Subgraphs {
			if i >= len(outs[k].GetSubgraphs()) {
				break
			}
			out := outs[k].Subgraphs[i]
			out.Digest = sg.Digest
			for _, ref := range bySubgraph[sg.Name] {
				out.Sources = append(out.Sources, planSourceToProto(ref))
			}
			verified := slices.IndexFunc(reviews, func(r foundrymodel.OntologySubgraphReview) bool { return sg.Digest != "" && r.Digest == sg.Digest })
			newest := slices.IndexFunc(reviews, func(r foundrymodel.OntologySubgraphReview) bool { return r.NameAt == sg.Name })
			switch {
			case verified >= 0:
				r := reviews[verified]
				out.Review = &foundryv1.OntologySubgraphReview{State: foundryv1.OntologySubgraphReviewState_ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED,
					ByName: nameOf(r.VerifiedByUserID), At: timestamppb.New(r.VerifiedAt)}
			case newest >= 0:
				r := reviews[newest]
				out.Review = &foundryv1.OntologySubgraphReview{State: foundryv1.OntologySubgraphReviewState_ONTOLOGY_SUBGRAPH_REVIEW_STATE_CHANGED,
					ByName: nameOf(r.VerifiedByUserID), At: timestamppb.New(r.VerifiedAt)}
			}
		}
	}
	return nil
}

// livePlans returns, by ontology, the live plan of each of the ontologies
// that has one, as its answer shows it: its state, its hold's reason and the
// entry it is about (a running plan's, its newest step's). It shows whatever
// foundry.ontology.split_subgraphs says, since a live plan keeps other
// writers out until someone ends it.
func (s *Service) livePlans(ctx context.Context, ontologyIDs []string) (map[string]*foundryv1.FoundryOntologyLivePlan, error) {
	plans, err := s.deps.DB.ListLiveOntologyPlans(ctx, ontologyIDs)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list the ontologies' plans: %v", err)
	}
	var running []string
	for _, p := range plans {
		if p.Hold == nil && p.State == foundrymodel.PlanRunning {
			running = append(running, p.ID)
		}
	}
	drafting, err := s.deps.DB.ListPlanStepEntries(ctx, running)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list the plans' newest steps: %v", err)
	}
	out := make(map[string]*foundryv1.FoundryOntologyLivePlan, len(plans))
	for ontologyID, p := range plans {
		live := &foundryv1.FoundryOntologyLivePlan{Id: p.ID, State: string(p.State)}
		entry, ok := drafting[p.ID]
		if p.Hold != nil {
			live.HoldReason, entry, ok = string(p.Hold.Reason), p.Hold.Entry, true
		}
		if ok && entry >= 0 && entry < len(p.Plan.Entries) {
			live.EntryName = p.Plan.Entries[entry].Name
		}
		out[ontologyID] = live
	}
	return out, nil
}
