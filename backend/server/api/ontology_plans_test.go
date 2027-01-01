package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/onboarding/companyresearch"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

// The plan RPCs run on the test MySQL server (HELIX_TEST_ROOT_DSN), in the
// audit tests' schema, each test in a workspace of its own: plans, steps,
// versions and the research ledger are the store's. The workspace's
// document sets are this file's (planStore), each holding text.

// planStore is the store with the workspace's sets and their text documents
// counted in memory (the sets are the store's too, so versions keep them);
// it has no connectors or table files.
type planStore struct {
	foundrystore.Store
	sets []*foundrymodel.FoundryDocumentSet
}

func (s *planStore) ListConnectors(context.Context, string) ([]*foundrymodel.Connector, error) {
	return nil, nil
}

func (s *planStore) ListFoundryDocumentSets(context.Context, string) ([]*foundrymodel.FoundryDocumentSet, error) {
	return s.sets, nil
}

func (s *planStore) ListReadFoundryTableDocuments(context.Context, string, []string) ([]*foundrymodel.FoundryDocument, error) {
	return nil, nil
}

func (s *planStore) ListFoundryDocumentsByID(context.Context, string, []string) (map[string]*foundrymodel.FoundryDocument, error) {
	return map[string]*foundrymodel.FoundryDocument{}, nil
}

func (s *planStore) CountReadableFoundryTextDocuments(_ context.Context, _ string, setIDs []string) (int, error) {
	n := 0
	for _, set := range s.sets {
		if slices.Contains(setIDs, set.ID) {
			n += set.Documents
		}
	}
	return n, nil
}

// planPeople are the workspace's people: Ada an admin, Olga the owner, Alan
// a member.
var planPeople = dashboardPeople{"user-ada": ports.RoleAdmin, "user-olga": ports.RoleOwner, "user-alan": ports.RoleMember}

// planHarness is one workspace's ontology, served with subgraphs on.
type planHarness struct {
	t     *testing.T
	s     *Service
	db    *sql.DB
	store *planStore
	ws    string
	o     *foundrymodel.FoundryOntology
	model *researchModelFake
	// ledger is the workspace's AI spend.
	ledger *allowancetest.Ledger
}

func newPlanHarness(t *testing.T, answers ...researchAnswer) *planHarness {
	t.Helper()
	db, base := auditTxStore(t)
	ws := id.New()
	_, err := db.Exec(`INSERT INTO workspaces (id) VALUES (?)`, ws)
	require.NoError(t, err)
	cfg := config.Defaults()
	cfg.Foundry.Ontology.SplitSubgraphs = true
	cfg.Foundry.Ontology.PerHour = 10
	store := &planStore{Store: base, sets: []*foundrymodel.FoundryDocumentSet{
		{ID: id.New(), WorkspaceID: ws, Name: "Customer notes", Documents: 2},
		{ID: id.New(), WorkspaceID: ws, Name: "Order notes", Documents: 1},
		{ID: id.New(), WorkspaceID: ws, Name: "Invoices", Documents: 1},
	}}
	for _, set := range store.sets {
		documents := set.Documents
		require.NoError(t, base.CreateFoundryDocumentSet(context.Background(), set, 20))
		set.Documents = documents
	}
	if len(answers) == 0 {
		answers = []researchAnswer{{tool: companyresearch.AdviceTool, input: `{"suggest": "plan", "reason": "Sales and billing are apart."}`}}
	}
	model := &researchModelFake{answers: answers}
	ledger := &allowancetest.Ledger{}
	s := &Service{deps: &runtimeDeps{Cfg: &cfg, DB: store, AI: hostedAI(t), Allowance: ledger.Meter(), People: planPeople,
		Sites: &fakeSites{sites: map[string]companyresearch.Site{}},
		ResearchModels: func(ai.Resolved, *ai.Catalog, ai.Role) (llm.Binding, error) {
			return llm.Binding{Model: model, Pricer: llm.Pricer{Input: 1000, Output: 2000}}, nil
		},
	}}
	o := &foundrymodel.FoundryOntology{ID: id.New(), WorkspaceID: ws, Name: "Sales", ProjectID: id.New(), TenantID: id.New(), ClientToken: id.New()}
	require.NoError(t, base.CreateFoundryOntology(context.Background(), o))
	return &planHarness{t: t, s: s, db: db, store: store, ws: ws, o: o, model: model, ledger: ledger}
}

// as is a person of the workspace calling from the site, who may write
// every project's databases.
func (h *planHarness) as(userID string) context.Context {
	return asActor(ports.Actor{Source: ports.SourceUser, UserID: userID, WorkspaceID: h.ws, QueryRead: ports.AllProjects(), QueryWrite: ports.AllProjects()})
}

// set is the id of the workspace's set at i.
func (h *planHarness) set(i int) string { return h.store.sets[i].ID }

// splitDefinition is an agent draft, done, declaring subgraphs (name →
// uses, each exporting what exports lists), a type homed in each, and the
// draft's digest and sources of each.
func splitDefinition(t *testing.T, subgraphs map[string][]string, exports map[string][]string, digests map[string]string, wanted string) json.RawMessage {
	t.Helper()
	ontologyTOML := "version = \"draft\"\n"
	items := map[string]any{}
	var reported []map[string]any
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range subgraphs {
			if !yield(name) {
				return
			}
		}
	}) {
		uses, _ := json.Marshal(subgraphs[name])
		exported, _ := json.Marshal(exports[name])
		if exports[name] == nil {
			exported = []byte("[]")
		}
		typ := "T" + name
		ontologyTOML += fmt.Sprintf("\n[subgraphs.%s]\ndescription = %q\nuses = %s\nexports = %s\n\n[types.%s]\nsubgraph = %q\n",
			name, "The "+name+".", uses, exported, typ, name)
		items["type."+typ] = map[string]any{"toml": fmt.Sprintf("[types.%s]\nsubgraph = %q", typ, name), "status": "approved"}
		if d, ok := digests[name]; ok {
			reported = append(reported, map[string]any{"name": name, "digest": d, "sources": []string{}})
		}
	}
	def := map[string]any{"format": "agent_bundle", "status": "done", "ontology_toml": ontologyTOML, "mappings_toml": "version = \"draft\"\nontology = \"draft\"\n",
		"draft": map[string]any{"draft": map[string]any{"items": items, "left_out": []any{}}, "subgraphs": reported}}
	if wanted != "" {
		def["scoped"] = map[string]any{"wanted": json.RawMessage(wanted)}
	}
	raw, err := json.Marshal(def)
	require.NoError(t, err)
	return raw
}

// version stores an agent version of the ontology drafted by a succeeded
// generation of its own, and returns it as read.
func (h *planHarness) version(def json.RawMessage) *foundrymodel.OntologyVersion {
	h.t.Helper()
	ctx := context.Background()
	gen := &foundrymodel.OntologyGeneration{ID: id.New(), WorkspaceID: h.ws, OntologyID: h.o.ID,
		Input: foundrymodel.OntologyGenerationInput{DocumentSetIDs: []string{h.set(0)}}}
	require.NoError(h.t, h.store.EnqueueOntologyGeneration(ctx, gen, 100))
	v := &foundrymodel.OntologyVersion{ID: id.New(), WorkspaceID: h.ws, OntologyID: h.o.ID, Format: foundrymodel.OntologyFormatAgentBundle,
		Source: foundrymodel.OntologySourceGenerated, GenerationID: &gen.ID, Definition: def, DocumentSetIDs: &[]string{h.set(0)}}
	h.finish(gen.ID, foundrymodel.OntologyGenerationOutcome{Status: foundrymodel.OntologyGenerationSucceeded, Result: v})
	stored, err := h.store.GetOntologyVersion(ctx, h.o.ID, v.ID)
	require.NoError(h.t, err)
	return stored
}

// finish ends a queued generation with outcome, as a worker that claimed it.
func (h *planHarness) finish(genID string, outcome foundrymodel.OntologyGenerationOutcome) {
	h.t.Helper()
	_, err := h.db.Exec(`UPDATE foundry_ontology_generations SET status='running', lease_owner='plan-test', lease_until=NOW(6) + INTERVAL 1 HOUR,
  attempts=attempts+1, started_at=NOW(6) WHERE id=? AND status='queued'`, genID)
	require.NoError(h.t, err)
	require.NoError(h.t, h.store.FinishOntologyGeneration(context.Background(), genID, "plan-test", outcome))
}

// core is a version split into core alone, its digest sha256:core1.
func (h *planHarness) core() *foundrymodel.OntologyVersion {
	return h.version(splitDefinition(h.t, map[string][]string{"core": {}}, map[string][]string{"core": {"Tcore"}}, map[string]string{"core": "sha256:core1"}, ""))
}

// addSales is a plan adding sales over core, and billing too with more.
func (h *planHarness) addSales(more bool) *foundryv1.OntologyPlanDraft {
	entries := []*foundryv1.OntologyPlanEntry{{Name: "sales", Description: "The sales.", Uses: []string{"core"}, Mode: "draft",
		Sources: []*foundryv1.OntologyPlanSource{{Source: &foundryv1.OntologyPlanSource_Set{Set: h.set(1)}}}}}
	if more {
		entries = append(entries, &foundryv1.OntologyPlanEntry{Name: "billing", Description: "The billing.", Uses: []string{"core"}, Mode: "draft",
			Sources: []*foundryv1.OntologyPlanSource{{Source: &foundryv1.OntologyPlanSource_Set{Set: h.set(2)}}}})
	}
	return &foundryv1.OntologyPlanDraft{Goal: "Orders and invoices over customers.", Entries: entries}
}

func (h *planHarness) create(ctx context.Context, plan *foundryv1.OntologyPlanDraft) (*foundryv1.OntologyPlan, error) {
	out, err := h.s.CreateOntologyPlan(ctx, &foundryv1.CreateOntologyPlanRequest{WorkspaceId: h.ws, OntologyId: h.o.ID, Plan: plan})
	return out.GetPlan(), err
}

func (h *planHarness) get(planID string) *foundryv1.OntologyPlan {
	h.t.Helper()
	out, err := h.s.GetOntologyPlan(h.as("user-alan"), &foundryv1.GetOntologyPlanRequest{WorkspaceId: h.ws, OntologyId: h.o.ID, PlanId: planID})
	require.NoError(h.t, err)
	return out.GetPlan()
}

func (h *planHarness) run(ctx context.Context, p *foundryv1.OntologyPlan, action any) (*foundryv1.OntologyPlan, error) {
	req := &foundryv1.RunOntologyPlanRequest{WorkspaceId: h.ws, OntologyId: h.o.ID, PlanId: p.GetId(), Revision: p.GetRevision()}
	switch a := action.(type) {
	case *foundryv1.OntologyPlanConfirm:
		req.Action = &foundryv1.RunOntologyPlanRequest_Confirm{Confirm: a}
	case *foundryv1.OntologyPlanContinue:
		req.Action = &foundryv1.RunOntologyPlanRequest_Continue{Continue: a}
	case *foundryv1.OntologyPlanPause:
		req.Action = &foundryv1.RunOntologyPlanRequest_Pause{Pause: a}
	case *foundryv1.OntologyPlanCancel:
		req.Action = &foundryv1.RunOntologyPlanRequest_Cancel{Cancel: a}
	}
	out, err := h.s.RunOntologyPlan(ctx, req)
	return out.GetPlan(), err
}

// hold writes a hold on the plan, as the run sweep does.
func (h *planHarness) hold(planID string, hold foundrymodel.PlanHold) *foundryv1.OntologyPlan {
	h.t.Helper()
	p, err := h.store.GetOntologyPlan(context.Background(), h.o.ID, planID)
	require.NoError(h.t, err)
	_, err = h.store.AdvanceOntologyPlan(context.Background(), foundrymodel.AdvanceArgs{PlanID: planID, From: []foundrymodel.PlanState{p.State},
		Revision: p.Revision, Update: foundrymodel.PlanUpdate{State: foundrymodel.PlanHolding, Hold: &hold}})
	require.NoError(h.t, err)
	return h.get(planID)
}

// stepVersion ends the plan's newest step with a version of def.
func (h *planHarness) stepVersion(p *foundryv1.OntologyPlan, def json.RawMessage, spent int64) *foundryv1.OntologyPlanStep {
	h.t.Helper()
	step := p.GetSteps()[len(p.GetSteps())-1]
	v := &foundrymodel.OntologyVersion{ID: id.New(), WorkspaceID: h.ws, OntologyID: h.o.ID, Format: foundrymodel.OntologyFormatAgentBundle,
		Source: foundrymodel.OntologySourceGenerated, GenerationID: &step.GenerationId, Definition: def, DocumentSetIDs: &[]string{h.set(0)}}
	h.finish(step.GetGenerationId(), foundrymodel.OntologyGenerationOutcome{Status: foundrymodel.OntologyGenerationSucceeded, Result: v, SpentUSDMicros: spent})
	return step
}

func codeOf(err error) codes.Code { return status.Code(err) }

// With the flag off, every plan RPC but reading a plan, pausing and
// cancelling one is refused with its reason.
func TestPlanRPCsFlagOff(t *testing.T) {
	h := newPlanHarness(t)
	h.s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = false
	ctx := h.as("user-ada")
	ws, o := h.ws, h.o.ID
	calls := map[string]func() error{
		"propose": func() error {
			_, err := h.s.ProposeOntologyPlan(ctx, &foundryv1.ProposeOntologyPlanRequest{WorkspaceId: ws, OntologyId: o})
			return err
		},
		"propose subgraphs": func() error {
			_, err := h.s.ProposeOntologySubgraphs(ctx, &foundryv1.ProposeOntologySubgraphsRequest{WorkspaceId: ws, OntologyId: o, VersionId: "v"})
			return err
		},
		"create": func() error { _, err := h.create(ctx, h.addSales(false)); return err },
		"update": func() error {
			_, err := h.s.UpdateOntologyPlan(ctx, &foundryv1.UpdateOntologyPlanRequest{WorkspaceId: ws, OntologyId: o, PlanId: "p"})
			return err
		},
		"confirm": func() error {
			_, err := h.run(ctx, &foundryv1.OntologyPlan{Id: "p"}, &foundryv1.OntologyPlanConfirm{})
			return err
		},
		"continue": func() error {
			_, err := h.run(ctx, &foundryv1.OntologyPlan{Id: "p"}, &foundryv1.OntologyPlanContinue{})
			return err
		},
		"verify": func() error {
			_, err := h.s.VerifyOntologySubgraph(ctx, &foundryv1.VerifyOntologySubgraphRequest{WorkspaceId: ws, OntologyId: o, VersionId: "v", Name: "core"})
			return err
		},
		"advise": func() error {
			_, err := h.s.AdviseOntologyPlan(ctx, &foundryv1.AdviseOntologyPlanRequest{WorkspaceId: ws, Goal: "g"})
			return err
		},
	}
	for name, call := range calls {
		err := call()
		assert.Equal(t, codes.FailedPrecondition, codeOf(err), name)
		assert.Equal(t, reasonSplitOff, reason(err), name)
	}
	// The ontology says so too.
	list, err := h.s.ListFoundryOntologies(ctx, &foundryv1.ListFoundryOntologiesRequest{WorkspaceId: ws})
	require.NoError(t, err)
	assert.False(t, list.GetSubgraphPlans())
}

// A plan made while the flag was on keeps other writers out until it ends,
// so with the flag off it is still shown, read, paused and cancelled: never
// stranded.
func TestPlanFlagOffEndsLivePlans(t *testing.T) {
	h := newPlanHarness(t)
	h.core()
	p, err := h.create(h.as("user-ada"), h.addSales(true))
	require.NoError(t, err)
	p, err = h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanConfirm{})
	require.NoError(t, err)
	h.s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = false

	// Running: shown, read and paused.
	one, err := h.s.GetFoundryOntology(h.as("user-alan"), &foundryv1.GetFoundryOntologyRequest{WorkspaceId: h.ws, OntologyId: h.o.ID})
	require.NoError(t, err)
	assert.Equal(t, p.GetId(), one.GetOntology().GetLivePlan().GetId())
	p = h.get(p.GetId())
	p, err = h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanPause{})
	require.NoError(t, err)
	assert.True(t, p.GetPauseRequested())

	// Holding: shown, keeps Generate out, cancelled.
	h.stepVersion(p, splitDefinition(t, map[string][]string{"core": {}, "sales": {"core"}}, map[string][]string{"core": {"Tcore"}}, nil, ""), 10)
	p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldPaused, Entry: 1})
	list, err := h.s.ListFoundryOntologies(h.as("user-alan"), &foundryv1.ListFoundryOntologiesRequest{WorkspaceId: h.ws})
	require.NoError(t, err)
	require.Len(t, list.GetOntologies(), 1)
	assert.Equal(t, "paused", list.GetOntologies()[0].GetLivePlan().GetHoldReason())
	_, err = h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{})
	assert.Equal(t, reasonSplitOff, reason(err), "driving it on needs the flag")
	cancelled, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanCancel{})
	require.NoError(t, err)
	assert.Equal(t, "cancelled", cancelled.GetState())
	one, err = h.s.GetFoundryOntology(h.as("user-alan"), &foundryv1.GetFoundryOntologyRequest{WorkspaceId: h.ws, OntologyId: h.o.ID})
	require.NoError(t, err)
	assert.Nil(t, one.GetOntology().GetLivePlan(), "the ontology is free again")
}

func TestProposeOntologyPlan(t *testing.T) {
	h := newPlanHarness(t)
	propose := func(ctx context.Context, loadWhenDone bool) (*foundryv1.OntologyGeneration, error) {
		out, err := h.s.ProposeOntologyPlan(ctx, &foundryv1.ProposeOntologyPlanRequest{WorkspaceId: h.ws, OntologyId: h.o.ID,
			Goal: "Orders over customers.", NoConnectors: true, DocumentSetIds: []string{h.set(0), h.set(1)}, LoadWhenDone: loadWhenDone})
		return out.GetGeneration(), err
	}
	// Only people as themselves propose.
	_, err := propose(asActor(ports.Actor{Source: ports.SourceUser, WorkspaceID: h.ws, ServiceCredentialID: "key-1"}), false)
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	reader := asActor(ports.Actor{Source: ports.SourceUser, UserID: "user-ada", WorkspaceID: h.ws})
	_, err = propose(reader, true)
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "load_when_done writes the database")

	// An ontology with no version: a counted proposal, not a version.
	gen, err := propose(h.as("user-ada"), true)
	require.NoError(t, err)
	assert.Equal(t, "Plan subgraphs", gen.GetTitle())
	assert.Equal(t, "draft", gen.GetPropose().GetKind())
	assert.Equal(t, "user-ada", gen.GetRequestedByUserId())
	assert.ElementsMatch(t, []string{h.set(0), h.set(1)}, gen.GetDocumentSetIds())
	stored, err := h.store.GetOntologyGeneration(context.Background(), h.o.ID, gen.GetId())
	require.NoError(t, err)
	assert.True(t, stored.Input.Propose.LoadWhenDone)
	_, err = propose(h.as("user-ada"), false)
	assert.Equal(t, codes.AlreadyExists, codeOf(err), "one live generation an ontology")
	h.finish(gen.GetId(), foundrymodel.OntologyGenerationOutcome{Status: foundrymodel.OntologyGenerationFailed, Error: "the agent stopped"})

	// A version: unsplit, split it first; split, add or redraft by hand.
	h.version(splitDefinition(t, nil, nil, nil, ""))
	_, err = propose(h.as("user-ada"), false)
	assert.Equal(t, reasonBaseUnsplit, reason(err))
	h.core()
	_, err = propose(h.as("user-ada"), false)
	assert.Equal(t, reasonBaseSplit, reason(err))
}

func TestProposeOntologySubgraphs(t *testing.T) {
	h := newPlanHarness(t)
	v := h.version(splitDefinition(t, nil, nil, nil, ""))
	out, err := h.s.ProposeOntologySubgraphs(h.as("user-olga"), &foundryv1.ProposeOntologySubgraphsRequest{WorkspaceId: h.ws, OntologyId: h.o.ID, VersionId: v.ID})
	require.NoError(t, err)
	gen := out.GetGeneration()
	assert.Equal(t, "Propose subgraphs", gen.GetTitle())
	assert.Equal(t, "split", gen.GetPropose().GetKind())
	assert.Equal(t, v.ID, gen.GetPropose().GetVersionId())
	assert.Equal(t, []string{h.set(0)}, gen.GetDocumentSetIds(), "the version's scope")

	_, err = h.s.ProposeOntologySubgraphs(h.as("user-olga"), &foundryv1.ProposeOntologySubgraphsRequest{WorkspaceId: h.ws, OntologyId: h.o.ID, VersionId: "nope"})
	assert.Equal(t, codes.NotFound, codeOf(err))
	manual := &foundrymodel.OntologyVersion{ID: id.New(), WorkspaceID: h.ws, OntologyID: h.o.ID, Format: foundrymodel.OntologyFormatFoundryV1,
		Source: foundrymodel.OntologySourceManual, Definition: json.RawMessage(`{"entities":[]}`), DocumentSetIDs: &[]string{}}
	require.NoError(t, h.store.CreateOntologyVersion(context.Background(), manual))
	_, err = h.s.ProposeOntologySubgraphs(h.as("user-olga"), &foundryv1.ProposeOntologySubgraphsRequest{WorkspaceId: h.ws, OntologyId: h.o.ID, VersionId: manual.ID})
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "only a version Revise takes")
}

func TestCreateAndUpdateOntologyPlan(t *testing.T) {
	h := newPlanHarness(t)
	ctx := h.as("user-ada")
	_, err := h.create(ctx, h.addSales(false))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "no version yet")
	h.version(splitDefinition(t, nil, nil, nil, ""))
	_, err = h.create(ctx, h.addSales(false))
	assert.Equal(t, reasonBaseUnsplit, reason(err))
	core := h.core()

	bad := h.addSales(false)
	bad.Entries[0].Uses = []string{"hr"}
	_, err = h.create(ctx, bad)
	assert.Equal(t, codes.InvalidArgument, codeOf(err), "Validate's refusal")
	bad.Entries[0].Mode = "rewrite"
	_, err = h.create(ctx, bad)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
	_, err = h.create(ctx, nil)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))

	first, err := h.create(ctx, h.addSales(false))
	require.NoError(t, err)
	assert.Equal(t, "proposed", first.GetState())
	assert.Equal(t, core.ID, first.GetBaseVersionId())
	assert.Equal(t, core.ID, first.GetHeadVersionId())
	assert.True(t, first.GetReviewAfterFirst())
	assert.Equal(t, "user-ada", first.GetCreatedByUserId())
	require.Len(t, first.GetEstimate().GetEntries(), 1)
	assert.EqualValues(t, 1, first.GetEstimate().GetEntries()[0].GetUnits())
	assert.Positive(t, first.GetEstimate().GetCeilingUsdMicros())
	assert.Positive(t, first.GetUnitCap())
	assert.Equal(t, h.set(1), first.GetPlan().GetEntries()[0].GetSources()[0].GetSet())

	// A second replaces the first while proposed.
	second, err := h.create(ctx, h.addSales(true))
	require.NoError(t, err)
	assert.Equal(t, "cancelled", h.get(first.GetId()).GetState())

	// Edits: at the revision read, and only while proposed.
	update := func(p *foundryv1.OntologyPlan, revision int32, plan *foundryv1.OntologyPlanDraft) (*foundryv1.OntologyPlan, error) {
		out, err := h.s.UpdateOntologyPlan(ctx, &foundryv1.UpdateOntologyPlanRequest{WorkspaceId: h.ws, OntologyId: h.o.ID, PlanId: p.GetId(),
			Revision: revision, Plan: plan})
		return out.GetPlan(), err
	}
	edited, err := update(second, second.GetRevision(), h.addSales(false))
	require.NoError(t, err)
	assert.Len(t, edited.GetPlan().GetEntries(), 1)
	assert.Equal(t, second.GetRevision()+1, edited.GetRevision())
	_, err = update(second, second.GetRevision(), h.addSales(true))
	assert.Equal(t, reasonPlanStale, reason(err), "a stale revision")
	_, err = update(edited, edited.GetRevision(), bad)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
	_, err = update(first, first.GetRevision()+1, h.addSales(false))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "a cancelled plan isn't edited")
	_, err = h.s.UpdateOntologyPlan(ctx, &foundryv1.UpdateOntologyPlanRequest{WorkspaceId: h.ws, OntologyId: h.o.ID, PlanId: "nope", Plan: h.addSales(false)})
	assert.Equal(t, codes.NotFound, codeOf(err))
	_, err = h.s.GetOntologyPlan(ctx, &foundryv1.GetOntologyPlanRequest{WorkspaceId: h.ws, OntologyId: h.o.ID})
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
}

func TestRunOntologyPlanConfirm(t *testing.T) {
	h := newPlanHarness(t)
	core := h.core()
	p, err := h.create(h.as("user-ada"), h.addSales(true))
	require.NoError(t, err)

	// A member doesn't run plans; a stale revision is refused.
	_, err = h.run(h.as("user-alan"), p, &foundryv1.OntologyPlanConfirm{})
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	stale := &foundryv1.OntologyPlan{Id: p.GetId(), Revision: p.GetRevision() + 1}
	_, err = h.run(h.as("user-ada"), stale, &foundryv1.OntologyPlanConfirm{})
	assert.Equal(t, reasonPlanStale, reason(err))

	// A live generation of the ontology refuses it, the plan still proposed.
	live := &foundrymodel.OntologyGeneration{ID: id.New(), WorkspaceID: h.ws, OntologyID: h.o.ID, Input: foundrymodel.OntologyGenerationInput{
		DocumentSetIDs: []string{h.set(0)}}}
	require.NoError(t, h.store.EnqueueOntologyGeneration(context.Background(), live, 100))
	_, err = h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanConfirm{})
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Equal(t, draftLiveMessage, status.Convert(err).Message())
	assert.Equal(t, "proposed", h.get(p.GetId()).GetState())
	require.NoError(t, h.store.CancelOntologyGeneration(context.Background(), h.o.ID, live.ID))

	// A full hour is Generate's refusal, the plan still proposed.
	h.s.deps.Cfg.Foundry.Ontology.PerHour = 2 // the hour holds the core's generation and the cancelled one
	_, err = h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanConfirm{})
	assert.Equal(t, codes.ResourceExhausted, codeOf(err))
	assert.Equal(t, "proposed", h.get(p.GetId()).GetState())
	h.s.deps.Cfg.Foundry.Ontology.PerHour = 10

	// A step that can't be built is refused in its words.
	_, err = h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanConfirm{MaxUsdMicros: new(int64)})
	assert.Equal(t, codes.InvalidArgument, codeOf(err))

	// Confirmed: Ada drives it, its first step queued over the base.
	running, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanConfirm{LoadWhenDone: true})
	require.NoError(t, err)
	assert.Equal(t, "running", running.GetState())
	assert.Equal(t, "user-ada", running.GetDriverUserId())
	assert.Equal(t, p.GetEstimate().GetCeilingUsdMicros(), running.GetMaxUsdMicros(), "the estimate's ceiling by default")
	assert.True(t, running.GetReviewAfterFirst())
	assert.True(t, running.GetLoadWhenDone())
	assert.NotNil(t, running.GetConfirmedAt())
	assert.Nil(t, running.GetExpiresAt())
	require.Len(t, running.GetSteps(), 1)
	step := running.GetSteps()[0]
	assert.Equal(t, "draft", step.GetMode())
	assert.Equal(t, foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_QUEUED, step.GetStatus())
	gen, err := h.s.GetOntologyGeneration(h.as("user-alan"), &foundryv1.GetOntologyGenerationRequest{WorkspaceId: h.ws, OntologyId: h.o.ID, Id: step.GetGenerationId()})
	require.NoError(t, err)
	assert.Equal(t, "Draft sales", gen.GetGeneration().GetTitle())
	assert.Equal(t, core.ID, gen.GetGeneration().GetBaseVersionId())
	assert.Equal(t, &foundryv1.OntologyGenerationPlanStep{PlanId: p.GetId(), Entry: 0, Mode: "draft", Subgraph: "sales"},
		gen.GetGeneration().GetPlanStep())

	// The ontology names its live plan, and its step's entry.
	o, err := h.s.GetFoundryOntology(h.as("user-alan"), &foundryv1.GetFoundryOntologyRequest{WorkspaceId: h.ws, OntologyId: h.o.ID})
	require.NoError(t, err)
	assert.Equal(t, &foundryv1.FoundryOntologyLivePlan{Id: p.GetId(), State: "running", EntryName: "sales"}, o.GetOntology().GetLivePlan())
	list, err := h.s.ListFoundryOntologies(h.as("user-alan"), &foundryv1.ListFoundryOntologiesRequest{WorkspaceId: h.ws})
	require.NoError(t, err)
	assert.True(t, list.GetSubgraphPlans())

	// Two people: while Ada's plan runs, Olga's other writes are refused
	// with the reason, and she may pause it.
	_, err = h.s.GenerateOntology(h.as("user-olga"), &foundryv1.GenerateOntologyRequest{WorkspaceId: h.ws, OntologyId: h.o.ID,
		NoConnectors: true, DocumentSetIds: []string{h.set(0)}})
	assert.Equal(t, reasonPlanLive, reason(err), "Generate")
	_, err = h.s.ReviseOntologyVersion(h.as("user-olga"), &foundryv1.ReviseOntologyVersionRequest{WorkspaceId: h.ws, OntologyId: h.o.ID,
		VersionId: core.ID, Edits: []*foundryv1.OntologyEdit{{Edit: &foundryv1.OntologyEdit_Remove{Remove: &foundryv1.OntologyRemove{ItemId: "type.Tcore"}}}}})
	assert.Equal(t, reasonPlanLive, reason(err), "Revise")
	_, err = h.s.ProposeOntologyPlan(h.as("user-olga"), &foundryv1.ProposeOntologyPlanRequest{WorkspaceId: h.ws, OntologyId: h.o.ID})
	assert.Equal(t, reasonBaseSplit, reason(err), "a split ontology proposes nothing")
	_, err = h.create(h.as("user-olga"), h.addSales(false))
	assert.Equal(t, reasonPlanLive, reason(err), "another plan")
	_, err = h.run(h.as("user-olga"), running, &foundryv1.OntologyPlanConfirm{})
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "confirmed already")
	paused, err := h.run(h.as("user-olga"), running, &foundryv1.OntologyPlanPause{})
	require.NoError(t, err)
	assert.True(t, paused.GetPauseRequested())
	assert.Equal(t, "running", paused.GetState())

	// Cancel ends the plan, then its live step.
	cancelled, err := h.run(h.as("user-olga"), paused, &foundryv1.OntologyPlanCancel{})
	require.NoError(t, err)
	assert.Equal(t, "cancelled", cancelled.GetState())
	assert.Equal(t, foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_CANCELLED, cancelled.GetSteps()[0].GetStatus())
	_, err = h.run(h.as("user-olga"), cancelled, &foundryv1.OntologyPlanCancel{})
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	_, err = h.run(h.as("user-olga"), cancelled, &foundryv1.OntologyPlanPause{})
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	o, err = h.s.GetFoundryOntology(h.as("user-alan"), &foundryv1.GetFoundryOntologyRequest{WorkspaceId: h.ws, OntologyId: h.o.ID})
	require.NoError(t, err)
	assert.Nil(t, o.GetOntology().GetLivePlan())
}

// A plan confirmed over a version a newer one replaced is refused.
func TestRunOntologyPlanConfirmStaleBase(t *testing.T) {
	h := newPlanHarness(t)
	h.core()
	p, err := h.create(h.as("user-ada"), h.addSales(false))
	require.NoError(t, err)
	h.core()
	_, err = h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanConfirm{})
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Equal(t, planBaseMovedMessage, status.Convert(err).Message())
}

// stoppedEarly is def as a draft that ran out of its budget stores it.
func stoppedEarly(def json.RawMessage) json.RawMessage {
	return json.RawMessage(strings.Replace(string(def), `"status":"done"`, `"status":"budget_exhausted"`, 1))
}

// A plan is made over the newest finished version: a draft that stopped
// early after it is passed over, since every step over it would fail, and
// one that finished after it is never drafted over.
func TestOntologyPlanOverUnfinishedNewest(t *testing.T) {
	sales := func() json.RawMessage {
		return splitDefinition(t, map[string][]string{"core": {}, "sales": {"core"}}, map[string][]string{"core": {"Tcore"}}, nil, "")
	}
	t.Run("starts, and drafts, over the finished one before it", func(t *testing.T) {
		h := newPlanHarness(t)
		core := h.core()
		stopped := h.version(stoppedEarly(sales()))
		p, err := h.create(h.as("user-ada"), h.addSales(true))
		require.NoError(t, err)
		assert.Equal(t, core.ID, p.GetBaseVersionId(), "not version %d, which stopped early", stopped.Version)
		_, err = h.s.UpdateOntologyPlan(h.as("user-ada"), &foundryv1.UpdateOntologyPlanRequest{WorkspaceId: h.ws, OntologyId: h.o.ID, PlanId: p.GetId(),
			Revision: p.GetRevision(), Plan: h.addSales(false)})
		require.NoError(t, err)
		// Another that stopped early since moves nothing.
		h.version(stoppedEarly(sales()))
		running, err := h.run(h.as("user-olga"), h.get(p.GetId()), &foundryv1.OntologyPlanConfirm{})
		require.NoError(t, err)
		step, err := h.store.GetOntologyGeneration(context.Background(), h.o.ID, running.GetSteps()[0].GetGenerationId())
		require.NoError(t, err)
		assert.Equal(t, core.ID, step.Input.BaseVersionID)
	})

	t.Run("never drafts over a newer finished one", func(t *testing.T) {
		h := newPlanHarness(t)
		h.core()
		p, err := h.create(h.as("user-ada"), h.addSales(false))
		require.NoError(t, err)
		h.version(sales())
		h.version(stoppedEarly(sales()))
		_, err = h.run(h.as("user-olga"), p, &foundryv1.OntologyPlanConfirm{})
		assert.Equal(t, codes.FailedPrecondition, codeOf(err))
		assert.Equal(t, planBaseMovedMessage, status.Convert(err).Message())
	})

	// With no finished version there is nothing to add to or redraft: the
	// agent proposes a plan, and it runs from the start.
	t.Run("proposes a plan while none finished", func(t *testing.T) {
		h := newPlanHarness(t)
		h.version(stoppedEarly(sales()))
		_, err := h.create(h.as("user-ada"), h.addSales(false))
		assert.Equal(t, codes.FailedPrecondition, codeOf(err))
		assert.Contains(t, status.Convert(err).Message(), "no finished version yet: have the agent propose a plan")
		out, err := h.s.ProposeOntologyPlan(h.as("user-ada"), &foundryv1.ProposeOntologyPlanRequest{WorkspaceId: h.ws, OntologyId: h.o.ID,
			Goal: "Orders over customers.", NoConnectors: true, DocumentSetIds: []string{h.set(0)}})
		require.NoError(t, err)
		draft := foundrymodel.DraftPlan{Goal: "Orders over customers.", Entries: []foundrymodel.PlanEntry{{Name: "core", Description: "The core.", Uses: []string{},
			Mode: foundrymodel.PlanEntryDraft, Sources: []foundrymodel.PlanSourceRef{{Source: foundrymodel.PlanSet{SetID: h.set(0)}}}}}}
		planID := id.New()
		h.finish(out.GetGeneration().GetId(), foundrymodel.OntologyGenerationOutcome{Status: foundrymodel.OntologyGenerationSucceeded,
			Proposal: json.RawMessage(`{"status":"done"}`), ProposedPlan: &foundrymodel.ProposedPlan{ID: planID, Plan: draft}})
		running, err := h.run(h.as("user-olga"), h.get(planID), &foundryv1.OntologyPlanConfirm{MaxUsdMicros: ptrTo[int64](5_000_000)})
		require.NoError(t, err)
		assert.Empty(t, running.GetBaseVersionId())
		assert.Len(t, running.GetSteps(), 1)
	})

	// A plan stored over a version that stopped early, from before a base
	// had to be finished, starts nothing.
	t.Run("starts no plan stored over a stopped one", func(t *testing.T) {
		h := newPlanHarness(t)
		h.core()
		p, err := h.create(h.as("user-ada"), h.addSales(false))
		require.NoError(t, err)
		stopped := h.version(stoppedEarly(sales()))
		_, err = h.db.Exec(`UPDATE foundry_ontology_plans SET base_version_id=? WHERE id=?`, stopped.ID, p.GetId())
		require.NoError(t, err)
		_, err = h.run(h.as("user-olga"), p, &foundryv1.OntologyPlanConfirm{})
		assert.Equal(t, codes.FailedPrecondition, codeOf(err))
		_, err = h.s.UpdateOntologyPlan(h.as("user-ada"), &foundryv1.UpdateOntologyPlanRequest{WorkspaceId: h.ws, OntologyId: h.o.ID, PlanId: p.GetId(),
			Revision: p.GetRevision(), Plan: h.addSales(false)})
		assert.Contains(t, status.Convert(err).Message(), "stopped before it finished")
	})
}

func TestRunOntologyPlanContinue(t *testing.T) {
	coreSales := func(t *testing.T, wanted string) json.RawMessage {
		return splitDefinition(t, map[string][]string{"core": {}, "sales": {"core"}}, map[string][]string{"core": {"Tcore"}},
			map[string]string{"core": "sha256:core1", "sales": "sha256:sales1"}, wanted)
	}
	// confirmed is a running plan of sales then billing whose first step
	// drafted sales, with what it wanted.
	confirmed := func(t *testing.T, wanted string) (*planHarness, *foundryv1.OntologyPlan) {
		h := newPlanHarness(t)
		h.core()
		p, err := h.create(h.as("user-ada"), h.addSales(true))
		require.NoError(t, err)
		p, err = h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanConfirm{})
		require.NoError(t, err)
		h.stepVersion(p, coreSales(t, wanted), 400_000)
		return h, h.get(p.GetId())
	}

	t.Run("review acknowledges the step and drafts the next entry", func(t *testing.T) {
		h, p := confirmed(t, "")
		_, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{})
		assert.Equal(t, codes.FailedPrecondition, codeOf(err), "a running plan doesn't continue")
		p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldReview, Entry: 0})
		assert.Equal(t, "review", p.GetHoldReason())
		_, err = h.run(h.as("user-alan"), p, &foundryv1.OntologyPlanContinue{})
		assert.Equal(t, codes.PermissionDenied, codeOf(err))
		_, err = h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{Exports: foundryv1.OntologyPlanExports_ONTOLOGY_PLAN_EXPORTS_APPLY})
		assert.Equal(t, codes.InvalidArgument, codeOf(err), "exports only for a plan holding for them")
		// Olga continues: she drives it from now on.
		got, err := h.run(h.as("user-olga"), p, &foundryv1.OntologyPlanContinue{})
		require.NoError(t, err)
		assert.Equal(t, "running", got.GetState())
		assert.Equal(t, "user-olga", got.GetDriverUserId())
		assert.EqualValues(t, 400_000, got.GetSpentUsdMicros())
		require.Len(t, got.GetSteps(), 2)
		assert.True(t, got.GetSteps()[0].GetFinished())
		assert.Equal(t, got.GetSteps()[0].GetResultVersionId(), got.GetHeadVersionId(), "the step's version is the head")
		next, err := h.store.GetOntologyGeneration(context.Background(), h.o.ID, got.GetSteps()[1].GetGenerationId())
		require.NoError(t, err)
		assert.Equal(t, 1, next.Input.Plan.Entry)
		assert.Equal(t, "billing", next.Input.Scope.Subgraph)
		assert.Equal(t, "user-olga", *next.RequestedByUserID)
		assert.Equal(t, got.GetHeadVersionId(), next.Input.BaseVersionID)
		stored, err := h.store.GetOntologyPlan(context.Background(), h.o.ID, p.GetId())
		require.NoError(t, err)
		assert.Equal(t, []string{got.GetSteps()[0].GetGenerationId()}, stored.Acknowledged)
	})

	t.Run("exports apply revises the head, skip acknowledges", func(t *testing.T) {
		wanted := `{"exports": [{"subgraph": "core", "type": "Contact"}], "uses": ["core"]}`
		h, p := confirmed(t, wanted)
		p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldExportsWanted, Entry: 0})
		require.NotNil(t, p.GetWanted())
		assert.Equal(t, []*foundryv1.OntologyPlanWantedExport{{Subgraph: "core", Type: "Contact"}}, p.GetWanted().GetExports())
		_, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{})
		assert.Equal(t, codes.InvalidArgument, codeOf(err), "apply or skip")
		got, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{Exports: foundryv1.OntologyPlanExports_ONTOLOGY_PLAN_EXPORTS_APPLY})
		require.NoError(t, err)
		require.Len(t, got.GetSteps(), 2)
		assert.Equal(t, "exports", got.GetSteps()[1].GetMode())
		revision, err := h.store.GetOntologyGeneration(context.Background(), h.o.ID, got.GetSteps()[1].GetGenerationId())
		require.NoError(t, err)
		assert.Equal(t, "Add exports to sales", *revision.Title)
		assert.False(t, revision.Input.Plan.Counted)
		require.NotNil(t, revision.Input.Revise)
		assert.Equal(t, got.GetHeadVersionId(), revision.Input.Revise.ParentVersionID)
		partition, ok := revision.Input.Revise.Change.(foundrymodel.OntologyPartition)
		require.True(t, ok)
		assert.Equal(t, []string{"Tcore", "Contact"}, partition.Subgraphs["core"].Exports)
		assert.Equal(t, []string{"core"}, partition.Subgraphs["sales"].Uses)
		assert.Equal(t, "sales", partition.Homes.Types["Tsales"])
		assert.Equal(t, []string{h.set(0)}, revision.Input.DocumentSetIDs, "the head's scope")

		h2, p2 := confirmed(t, wanted)
		p2 = h2.hold(p2.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldExportsWanted, Entry: 0})
		skipped, err := h2.run(h2.as("user-ada"), p2, &foundryv1.OntologyPlanContinue{Exports: foundryv1.OntologyPlanExports_ONTOLOGY_PLAN_EXPORTS_SKIP})
		require.NoError(t, err)
		require.Len(t, skipped.GetSteps(), 2)
		assert.Equal(t, "draft", skipped.GetSteps()[1].GetMode(), "skipped: the next entry")
	})

	// Once the AI the plan includes decides, nobody is told what the run cost,
	// so nobody can name the next ceiling: Continue raises it by half.
	t.Run("a ceiling goes up by half without one once the allowance decides", func(t *testing.T) {
		h, p := confirmed(t, "")
		p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldCeiling, Entry: 1})
		cfg := *h.s.deps.Cfg
		cfg.Billing = allowancetest.Billing()
		h.s.deps.Cfg = &cfg
		raised, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{})
		require.NoError(t, err)
		assert.Equal(t, p.GetMaxUsdMicros()+p.GetMaxUsdMicros()/2+1, raised.GetMaxUsdMicros())
		low := int64(1)
		_, err = h.run(h.as("user-ada"), raised, &foundryv1.OntologyPlanContinue{MaxUsdMicros: &low})
		assert.Equal(t, "max_usd_micros must exceed what the plan has spent", status.Convert(err).Message(), "and no amount is said")
	})

	t.Run("ceiling, paused, failed and capped", func(t *testing.T) {
		h, p := confirmed(t, "")
		p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldCeiling, Entry: 1})
		_, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{})
		assert.Equal(t, codes.InvalidArgument, codeOf(err), "a ceiling needs a new one")
		low := int64(400_000)
		_, err = h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{MaxUsdMicros: &low})
		assert.Equal(t, codes.InvalidArgument, codeOf(err), "above what it spent")
		// The ceiling raised, the review after the first entry still holds
		// it: the plan holds for that review, the new ceiling kept.
		high := int64(5_000_000)
		reviewing, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{MaxUsdMicros: &high})
		require.NoError(t, err)
		assert.Equal(t, "holding", reviewing.GetState())
		assert.Equal(t, "review", reviewing.GetHoldReason())
		assert.EqualValues(t, 0, reviewing.GetHoldEntry())
		assert.EqualValues(t, high, reviewing.GetMaxUsdMicros())
		assert.Len(t, reviewing.GetSteps(), 1, "nothing queued")
		_, err = h.run(h.as("user-ada"), reviewing, &foundryv1.OntologyPlanContinue{MaxUsdMicros: &high})
		require.NoError(t, err, "the review continues")
		p = h.get(p.GetId())
		require.NoError(t, h.store.CancelOntologyGeneration(context.Background(), h.o.ID, p.GetSteps()[1].GetGenerationId()))

		p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldFailed, Entry: 1, Detail: "this step was cancelled"})
		failedAgain, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{})
		require.NoError(t, err, "a failed entry is drafted again")
		require.Len(t, failedAgain.GetSteps(), 3)
		assert.Equal(t, "draft", failedAgain.GetSteps()[2].GetMode())

		// Its draft stopped early but kept no state: drafted again.
		h.stepVersion(failedAgain, splitDefinition(t, map[string][]string{"core": {}, "sales": {"core"}, "billing": {"core"}}, nil, nil, ""), 10)
		p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldCapped, Entry: 1})
		capped, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{})
		require.NoError(t, err)
		require.Len(t, capped.GetSteps(), 4)
		assert.Equal(t, "redraft", capped.GetSteps()[3].GetMode(), "billing is in the head now")

		// Paused: continue clears it.
		require.NoError(t, h.store.CancelOntologyGeneration(context.Background(), h.o.ID, capped.GetSteps()[3].GetGenerationId()))
		p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldPaused, Entry: 1})
		stored, err := h.store.GetOntologyPlan(context.Background(), h.o.ID, p.GetId())
		require.NoError(t, err)
		_, err = h.store.AdvanceOntologyPlan(context.Background(), foundrymodel.AdvanceArgs{PlanID: p.GetId(), From: []foundrymodel.PlanState{foundrymodel.PlanHolding},
			Revision: stored.Revision, Update: foundrymodel.PlanUpdate{State: foundrymodel.PlanHolding, Hold: stored.Hold, PauseRequested: ptrTo(true)}})
		require.NoError(t, err)
		p = h.get(p.GetId())
		assert.True(t, p.GetPauseRequested())
		failed, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{})
		require.NoError(t, err)
		assert.Equal(t, "failed", failed.GetHoldReason(), "the last step was cancelled: the plan holds failed")
		assert.False(t, failed.GetPauseRequested(), "continuing resumes")
	})

	// A pause asked for while a step ran, which the plan then held for a
	// review: continuing the review resumes it rather than holding paused
	// (which every continue would refuse).
	t.Run("a pause asked for during a step is cleared by the next continue", func(t *testing.T) {
		h, p := confirmed(t, "")
		p, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanPause{})
		require.NoError(t, err)
		assert.True(t, p.GetPauseRequested())
		p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldReview, Entry: 0})
		got, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{})
		require.NoError(t, err)
		assert.Equal(t, "running", got.GetState())
		assert.False(t, got.GetPauseRequested())
		require.Len(t, got.GetSteps(), 2, "the next entry is queued")
	})

	// A review past the ceiling: continuing the review holds the plan at
	// the ceiling, whose Raise then goes on.
	t.Run("a review past the ceiling continues to the ceiling's hold", func(t *testing.T) {
		h := newPlanHarness(t)
		h.core()
		p, err := h.create(h.as("user-ada"), h.addSales(true))
		require.NoError(t, err)
		low := int64(100_000)
		p, err = h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanConfirm{MaxUsdMicros: &low})
		require.NoError(t, err)
		h.stepVersion(p, coreSales(t, ""), 400_000)
		p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldReview, Entry: 0})
		ceiling, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{})
		require.NoError(t, err)
		assert.Equal(t, "holding", ceiling.GetState())
		assert.Equal(t, "ceiling", ceiling.GetHoldReason())
		assert.EqualValues(t, 1, ceiling.GetHoldEntry())
		stored, err := h.store.GetOntologyPlan(context.Background(), h.o.ID, p.GetId())
		require.NoError(t, err)
		assert.Equal(t, []string{p.GetSteps()[0].GetGenerationId()}, stored.Acknowledged, "the review was acknowledged")
		high := int64(5_000_000)
		raised, err := h.run(h.as("user-ada"), ceiling, &foundryv1.OntologyPlanContinue{MaxUsdMicros: &high})
		require.NoError(t, err)
		assert.Equal(t, "running", raised.GetState())
		require.Len(t, raised.GetSteps(), 2)
	})

	// Skipping what the last entry's step wanted leaves nothing to draft:
	// the plan runs, for the run sweep to end it.
	t.Run("skipping on the last entry leaves the plan to end", func(t *testing.T) {
		h := newPlanHarness(t)
		h.core()
		p, err := h.create(h.as("user-ada"), h.addSales(false))
		require.NoError(t, err)
		p, err = h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanConfirm{})
		require.NoError(t, err)
		h.stepVersion(p, coreSales(t, `{"exports": [{"subgraph": "core", "type": "Contact"}]}`), 400_000)
		p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldExportsWanted, Entry: 0})
		got, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{Exports: foundryv1.OntologyPlanExports_ONTOLOGY_PLAN_EXPORTS_SKIP})
		require.NoError(t, err)
		assert.Equal(t, "running", got.GetState())
		assert.Len(t, got.GetSteps(), 1)
	})

	// A capped step's continue that then failed is tried again over the
	// newest finished version: the stopped-early one is never the head.
	t.Run("a retry after a capped step builds on the finished head", func(t *testing.T) {
		h, p := confirmed(t, "")
		head := h.get(p.GetId()).GetHeadVersionId()
		p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldReview, Entry: 0})
		p, err := h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{})
		require.NoError(t, err)
		stopped := map[string]any{}
		require.NoError(t, json.Unmarshal(splitDefinition(t, map[string][]string{"core": {}, "sales": {"core"}, "billing": {"core"}}, nil, nil, ""), &stopped))
		stopped["status"] = "budget_exhausted"
		def, err := json.Marshal(stopped)
		require.NoError(t, err)
		h.stepVersion(p, def, 100_000)
		p = h.get(p.GetId())
		assert.Equal(t, head, p.GetHeadVersionId(), "a stopped-early version is not the head")
		assert.False(t, p.GetSteps()[1].GetFinished())
		p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldCapped, Entry: 1})
		for range 2 {
			p, err = h.run(h.as("user-ada"), p, &foundryv1.OntologyPlanContinue{})
			require.NoError(t, err)
			last := p.GetSteps()[len(p.GetSteps())-1]
			assert.Equal(t, "draft", last.GetMode(), "billing is not in the finished head")
			next, err := h.store.GetOntologyGeneration(context.Background(), h.o.ID, last.GetGenerationId())
			require.NoError(t, err)
			assert.Equal(t, head, next.Input.BaseVersionID)
			// The step fails: Try again builds on the same head.
			h.finish(last.GetGenerationId(), foundrymodel.OntologyGenerationOutcome{Status: foundrymodel.OntologyGenerationFailed, Error: "the provider failed"})
			p = h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldFailed, Entry: 1, Detail: "the provider failed"})
		}
	})
}

func ptrTo[T any](v T) *T { return &v }

func TestVerifyOntologySubgraph(t *testing.T) {
	h := newPlanHarness(t)
	old := h.version(splitDefinition(t, map[string][]string{"core": {}}, nil, nil, ""))
	core := h.core()
	verify := func(ctx context.Context, v *foundrymodel.OntologyVersion, name, digest string) (*foundryv1.OntologyVersionSubgraph, error) {
		out, err := h.s.VerifyOntologySubgraph(ctx, &foundryv1.VerifyOntologySubgraphRequest{WorkspaceId: h.ws, OntologyId: h.o.ID, VersionId: v.ID,
			Name: name, Digest: digest})
		return out.GetSubgraph(), err
	}
	_, err := verify(h.as("user-ada"), core, "sales", "sha256:core1")
	assert.Equal(t, codes.NotFound, codeOf(err))
	_, err = verify(h.as("user-ada"), old, "core", "")
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Equal(t, "Create a new version to verify its subgraphs", status.Convert(err).Message())
	_, err = verify(h.as("user-ada"), core, "core", "sha256:other")
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "only what was seen")
	got, err := verify(h.as("user-ada"), core, "core", "sha256:core1")
	require.NoError(t, err)
	assert.Equal(t, "sha256:core1", got.GetDigest())
	assert.Equal(t, foundryv1.OntologySubgraphReviewState_ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED, got.GetReview().GetState())
	assert.NotNil(t, got.GetReview().GetAt())

	// Versions say it: verified where the digest is, changed since where the
	// name's newest review has another; a version from before digests none.
	changed := h.version(splitDefinition(t, map[string][]string{"core": {}}, nil, map[string]string{"core": "sha256:core2"}, ""))
	list, err := h.s.ListOntologyVersions(h.as("user-alan"), &foundryv1.ListOntologyVersionsRequest{WorkspaceId: h.ws, OntologyId: h.o.ID})
	require.NoError(t, err)
	states := map[string]foundryv1.OntologySubgraphReviewState{}
	for _, v := range list.GetVersions() {
		for _, sg := range v.GetSubgraphs() {
			states[v.GetId()] = sg.GetReview().GetState()
		}
	}
	assert.Equal(t, map[string]foundryv1.OntologySubgraphReviewState{
		changed.ID: foundryv1.OntologySubgraphReviewState_ONTOLOGY_SUBGRAPH_REVIEW_STATE_CHANGED,
		core.ID:    foundryv1.OntologySubgraphReviewState_ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED,
		old.ID:     foundryv1.OntologySubgraphReviewState_ONTOLOGY_SUBGRAPH_REVIEW_STATE_CHANGED,
	}, states)
	one, err := h.s.GetOntologyVersion(h.as("user-alan"), &foundryv1.GetOntologyVersionRequest{WorkspaceId: h.ws, OntologyId: h.o.ID, Id: core.ID})
	require.NoError(t, err)
	assert.Equal(t, "sha256:core1", one.GetVersion().GetSubgraphs()[0].GetDigest())

	// A grantee's answer omits digests, sources and reviews.
	out := []*foundryv1.OntologyVersion{ontologyVersionToProto(core, false, nil)}
	grantee := access.WithCaller(h.as("user-alan"), access.Grantee{WorkspaceID: h.ws})
	require.NoError(t, h.s.withSubgraphReviews(grantee, h.o.ID, []*foundrymodel.OntologyVersion{core}, out, true))
	assert.Empty(t, out[0].GetSubgraphs()[0].GetDigest())
	assert.Nil(t, out[0].GetSubgraphs()[0].GetReview())
	assert.Empty(t, out[0].GetSubgraphs()[0].GetSources())
}

func TestAdviseOntologyPlan(t *testing.T) {
	h := newPlanHarness(t,
		researchAnswer{tool: companyresearch.AdviceTool, input: `{"suggest": "plan", "reason": "Sales and billing are apart."}`},
		researchAnswer{tool: companyresearch.ResearchTool, input: acmeResearch})
	advise := func(ctx context.Context, goal string) (*foundryv1.AdviseOntologyPlanResponse, error) {
		return h.s.AdviseOntologyPlan(ctx, &foundryv1.AdviseOntologyPlanRequest{WorkspaceId: h.ws, Goal: goal, DocumentSetIds: []string{h.set(1)}})
	}
	_, err := advise(h.as("user-ada"), " ")
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
	_, err = advise(h.as("user-alan"), "Orders.")
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	h.s.deps.Cfg.Foundry.Ontology.PlanAdvice.PerUserPerHour = 1
	got, err := advise(h.as("user-ada"), "Orders and invoices.")
	require.NoError(t, err)
	assert.Equal(t, foundryv1.OntologyPlanSuggestion_ONTOLOGY_PLAN_SUGGESTION_PLAN, got.GetSuggest())
	assert.Equal(t, "Sales and billing are apart.", got.GetReason())
	require.Len(t, h.model.requests, 1)
	assert.Contains(t, h.model.requests[0].Messages[0].Content[0].(llm.Text).Text, "Document set Order notes: 1 documents")

	runs := h.ledger.Runs()
	require.Len(t, runs, 1)
	assert.Equal(t, foundrymodel.AIWorkPlanAdvice, runs[0].Work)
	assert.EqualValues(t, 2000, runs[0].Spent())
	assert.True(t, runs[0].Closed)

	// The advice's hour is spent: one draft, no model called.
	got, err = advise(h.as("user-ada"), "Orders and invoices.")
	require.NoError(t, err)
	assert.Equal(t, foundryv1.OntologyPlanSuggestion_ONTOLOGY_PLAN_SUGGESTION_ONE_DRAFT, got.GetSuggest())
	assert.Empty(t, got.GetReason())
	assert.Len(t, h.model.requests, 1)

	// Research and goals keep their own caps.
	h.s.deps.Cfg.Foundry.Onboarding.Research.PerUserPerHour = 1
	research, err := h.s.ResearchFoundryCompany(h.as("user-ada"), &foundryv1.ResearchFoundryCompanyRequest{WorkspaceId: h.ws, Domain: "acme.com"})
	require.NoError(t, err, "advice never spends research's hour")
	assert.Equal(t, "Acme", research.GetResearch().GetCompanyName())

	// A model that doesn't answer is one draft too.
	h2 := newPlanHarness(t, researchAnswer{tool: companyresearch.AdviceTool, input: `{"suggest": "maybe"}`})
	got, err = h2.s.AdviseOntologyPlan(h2.as("user-ada"), &foundryv1.AdviseOntologyPlanRequest{WorkspaceId: h2.ws, Goal: "Orders."})
	require.NoError(t, err)
	assert.Equal(t, foundryv1.OntologyPlanSuggestion_ONTOLOGY_PLAN_SUGGESTION_ONE_DRAFT, got.GetSuggest())

	// So is a workspace whose AI is used up, and no model is called.
	called := len(h2.model.requests)
	h2.ledger.Refuse(foundrystore.ErrAIUsedUp)
	got, err = h2.s.AdviseOntologyPlan(h2.as("user-ada"), &foundryv1.AdviseOntologyPlanRequest{WorkspaceId: h2.ws, Goal: "Orders."})
	require.NoError(t, err)
	assert.Equal(t, foundryv1.OntologyPlanSuggestion_ONTOLOGY_PLAN_SUGGESTION_ONE_DRAFT, got.GetSuggest())
	assert.Len(t, h2.model.requests, called)
}
