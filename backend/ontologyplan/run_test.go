package ontologyplan

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/ports"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// runStore is fakeStore with a plan's steps, their results and versions.
type runStore struct {
	*fakeStore
	steps    []*model.OntologyGeneration
	results  []model.PlanStepResult
	versions map[string]*model.OntologyVersion
	// versionReads counts GetOntologyVersion's calls.
	versionReads int
}

func (r *runStore) ListPlanSteps(context.Context, string) ([]*model.OntologyGeneration, error) {
	return r.steps, r.fail["ListPlanSteps"]
}

func (r *runStore) ListPlanStepResults(context.Context, string) ([]model.PlanStepResult, error) {
	return r.results, r.fail["ListPlanStepResults"]
}

func (r *runStore) GetOntologyVersion(_ context.Context, _, versionID string) (*model.OntologyVersion, error) {
	r.versionReads++
	v, ok := r.versions[versionID]
	if !ok {
		return nil, store.ErrNotFound
	}
	return v, nil
}

// planStep is a step of plan_1 at entry, ended as status.
func planStep(genID string, entry int, mode model.PlanStepMode, status model.OntologyGenerationStatus, spent int64) *model.OntologyGeneration {
	return &model.OntologyGeneration{ID: genID, Status: status, SpentUSDMicros: spent,
		Input: model.OntologyGenerationInput{Plan: &model.OntologyPlanStep{PlanID: "plan_1", Entry: entry, Mode: mode}}}
}

func newRun() (*fixture, *runStore) {
	fx := newFixture()
	base := "ver_2"
	fx.plan.BaseVersionID = &base
	rs := &runStore{fakeStore: fx.store, versions: map[string]*model.OntologyVersion{"ver_2": fx.head}}
	fx.deps.Store = rs
	return fx, rs
}

func TestParseWanted(t *testing.T) {
	for name, raw := range map[string]string{"empty": "", "null": "null", "nothing": `{"exports": [], "uses": []}`} {
		if w, err := ParseWanted(json.RawMessage(raw)); w != nil || err != nil {
			t.Errorf("%s: (%+v, %v), want none", name, w, err)
		}
	}
	w, err := ParseWanted(json.RawMessage(`{"exports": [{"subgraph": "core", "type": "Customer"}], "uses": ["core"]}`))
	if err != nil || !reflect.DeepEqual(w, &Wanted{Exports: []WantedExport{{Subgraph: "core", Type: "Customer"}}, Uses: []string{"core"}}) {
		t.Fatalf("ParseWanted = (%+v, %v)", w, err)
	}
	if _, err := ParseWanted(json.RawMessage(`{"exports": "core"}`)); err == nil {
		t.Fatal("a wanted that doesn't read is an error")
	}
}

func TestReadRun(t *testing.T) {
	ctx := context.Background()
	// Before a step, the head is the plan's base, or none for a plan over
	// an ontology with no version.
	t.Run("the base before any step", func(t *testing.T) {
		fx, rs := newRun()
		run, err := ReadRun(ctx, rs, fx.plan)
		if err != nil || run.HeadID != "ver_2" || len(run.Steps) != 0 || run.Last() != nil || run.Spent() != 0 {
			t.Fatalf("ReadRun = (%+v, %v)", run, err)
		}
		if head, err := run.Head(ctx); err != nil || head != fx.head {
			t.Fatalf("Head = (%+v, %v)", head, err)
		}
		fx.plan.BaseVersionID = nil
		if run, err = ReadRun(ctx, rs, fx.plan); err != nil || run.HeadID != "" {
			t.Fatalf("no base: (%+v, %v)", run, err)
		}
		if head, err := run.Head(ctx); err != nil || head != nil {
			t.Fatalf("no base: Head = (%+v, %v)", head, err)
		}
	})

	// Steps are viewed with what their versions made, the acknowledged
	// ones marked; the head is the newest step's finished version: a
	// stopped-early one is skipped, as the store's finish check and a
	// scoped step's base skip it.
	t.Run("steps, their results and the head", func(t *testing.T) {
		fx, rs := newRun()
		fx.plan.Acknowledged = []string{"gen_0"}
		rs.steps = []*model.OntologyGeneration{
			planStep("gen_0", 0, model.PlanStepRedraft, model.OntologyGenerationSucceeded, 400),
			planStep("gen_1", 1, model.PlanStepDraft, model.OntologyGenerationSucceeded, 600),
			planStep("gen_2", 2, model.PlanStepDraft, model.OntologyGenerationFailed, 50),
		}
		rs.results = []model.PlanStepResult{
			{GenerationID: "gen_0", VersionID: "ver_3", Finished: true, Wanted: json.RawMessage(`{"uses": ["core"]}`)},
			{GenerationID: "gen_1", VersionID: "ver_4"},
		}
		rs.versions["ver_3"] = &model.OntologyVersion{ID: "ver_3"}
		rs.versions["ver_4"] = &model.OntologyVersion{ID: "ver_4"}
		run, err := ReadRun(ctx, rs, fx.plan)
		if err != nil {
			t.Fatal(err)
		}
		if run.HeadID != "ver_3" || run.Spent() != 1050 || run.Last().ID != "gen_2" {
			t.Fatalf("run = %+v", run)
		}
		want := []StepView{
			{GenerationID: "gen_0", Entry: 0, Mode: model.PlanStepRedraft, Status: model.OntologyGenerationSucceeded, Finished: true,
				Wanted: &Wanted{Uses: []string{"core"}}, Acknowledged: true, SpentUSDMicros: 400},
			{GenerationID: "gen_1", Entry: 1, Mode: model.PlanStepDraft, Status: model.OntologyGenerationSucceeded, SpentUSDMicros: 600},
			{GenerationID: "gen_2", Entry: 2, Mode: model.PlanStepDraft, Status: model.OntologyGenerationFailed, SpentUSDMicros: 50},
		}
		if !reflect.DeepEqual(run.Views, want) {
			t.Fatalf("views = %+v", run.Views)
		}
		// Reading the run reads no version; the head is read once, when used.
		if rs.versionReads != 0 {
			t.Fatalf("ReadRun read %d versions", rs.versionReads)
		}
		for range 2 {
			if head, err := run.Head(ctx); err != nil || head.ID != "ver_3" {
				t.Fatalf("Head = (%+v, %v)", head, err)
			}
		}
		if rs.versionReads != 1 {
			t.Fatalf("Head read %d versions, want 1", rs.versionReads)
		}
	})

	// Only stopped-early versions: the head stays the plan's base.
	t.Run("a stopped-early version is never the head", func(t *testing.T) {
		fx, rs := newRun()
		rs.steps = []*model.OntologyGeneration{planStep("gen_0", 0, model.PlanStepRedraft, model.OntologyGenerationSucceeded, 400)}
		rs.results = []model.PlanStepResult{{GenerationID: "gen_0", VersionID: "ver_3"}}
		run, err := ReadRun(ctx, rs, fx.plan)
		if err != nil || run.HeadID != "ver_2" {
			t.Fatalf("ReadRun = (%+v, %v)", run, err)
		}
	})

	t.Run("errors", func(t *testing.T) {
		for name, set := range map[string]func(*runStore){
			"steps":   func(rs *runStore) { rs.fail["ListPlanSteps"] = errors.New("down") },
			"results": func(rs *runStore) { rs.fail["ListPlanStepResults"] = errors.New("down") },
			"wanted": func(rs *runStore) {
				rs.results = []model.PlanStepResult{{GenerationID: "g", VersionID: "ver_2", Wanted: json.RawMessage(`[`)}}
			},
			"no plan": func(rs *runStore) { rs.steps = []*model.OntologyGeneration{{ID: "loose"}} },
		} {
			fx, rs := newRun()
			set(rs)
			if _, err := ReadRun(ctx, rs, fx.plan); err == nil {
				t.Errorf("%s: no error", name)
			}
		}
		for name, set := range map[string]func(*runStore){
			"head gone": func(rs *runStore) { delete(rs.versions, "ver_2") },
			"result gone": func(rs *runStore) {
				rs.results = []model.PlanStepResult{{GenerationID: "g", VersionID: "ver_gone", Finished: true}}
			},
		} {
			fx, rs := newRun()
			set(rs)
			run, err := ReadRun(ctx, rs, fx.plan)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if _, err := run.Head(ctx); err == nil {
				t.Errorf("%s: no error", name)
			}
		}
	})
}

func TestRunStateOf(t *testing.T) {
	ceiling := int64(900)
	got := RunStateOf(&model.OntologyPlan{PauseRequested: true, ReviewAfterFirst: true, MaxUSDMicros: &ceiling})
	if got != (RunState{PauseRequested: true, ReviewAfterFirst: true, CeilingUSDMicros: 900}) {
		t.Fatalf("RunStateOf = %+v", got)
	}
	if got := RunStateOf(&model.OntologyPlan{}); got != (RunState{}) {
		t.Fatalf("no ceiling: %+v", got)
	}
}

func TestDecide(t *testing.T) {
	ctx := context.Background()
	allow := func(context.Context, string, string) (bool, error) { return true, nil }
	ceiling := int64(10_000_000)

	// The run's first step: the driver may drive, so entry 0's redraft is
	// built over the head and the plan runs.
	t.Run("enqueues the next step", func(t *testing.T) {
		fx, rs := newRun()
		fx.plan.MaxUSDMicros = &ceiling
		var asked string
		check := func(_ context.Context, ws, user string) (bool, error) { asked = ws + "/" + user; return true, nil }
		run, _ := ReadRun(ctx, rs, fx.plan)
		d, err := Decide(ctx, fx.deps, check, fx.plan, run)
		if err != nil || d.Gen == nil || d.Update.State != model.PlanRunning || d.Update.Hold != nil || d.Wait || d.Done {
			t.Fatalf("Decide = (%+v, %v)", d, err)
		}
		if step := d.Gen.Input.Plan; step.Entry != 0 || step.Mode != model.PlanStepRedraft || !step.Counted || d.Gen.Input.BaseVersionID != "ver_2" {
			t.Fatalf("step = %+v", d.Gen.Input)
		}
		if asked != "ws_1/user_driver" {
			t.Fatalf("checked %q", asked)
		}
		// With no driver, the plan's creator is checked; a nil check checks no one.
		fx.plan.DriverUserID = nil
		if _, err := Decide(ctx, fx.deps, check, fx.plan, run); err != nil || asked != "ws_1/user_maker" {
			t.Fatalf("creator: %q, %v", asked, err)
		}
		if d, err := Decide(ctx, fx.deps, nil, fx.plan, run); err != nil || d.Gen == nil {
			t.Fatalf("nil check: (%+v, %v)", d, err)
		}
	})

	t.Run("waits, holds and is done", func(t *testing.T) {
		fx, rs := newRun()
		rs.steps = []*model.OntologyGeneration{planStep("gen_0", 0, model.PlanStepRedraft, model.OntologyGenerationRunning, 0)}
		run, _ := ReadRun(ctx, rs, fx.plan)
		if d, err := Decide(ctx, fx.deps, allow, fx.plan, run); err != nil || !d.Wait || d.Gen != nil {
			t.Fatalf("live step: (%+v, %v)", d, err)
		}
		rs.steps[0].Status = model.OntologyGenerationFailed
		rs.steps[0].Error = new(string)
		*rs.steps[0].Error = "the agent stopped"
		run, _ = ReadRun(ctx, rs, fx.plan)
		d, err := Decide(ctx, fx.deps, allow, fx.plan, run)
		if err != nil || d.Update.State != model.PlanHolding || *d.Update.Hold != (model.PlanHold{Reason: model.HoldFailed, Entry: 0, Detail: "the agent stopped"}) {
			t.Fatalf("failed step: (%+v, %v)", d, err)
		}
		if err := d.Update.Check(); err != nil {
			t.Fatalf("the hold doesn't store: %v", err)
		}
		fx.plan.Plan.Entries = fx.plan.Plan.Entries[:1]
		rs.steps[0].Status = model.OntologyGenerationSucceeded
		rs.results = []model.PlanStepResult{{GenerationID: "gen_0", VersionID: "ver_2", Finished: true}}
		run, _ = ReadRun(ctx, rs, fx.plan)
		if d, err := Decide(ctx, fx.deps, allow, fx.plan, run); err != nil || !d.Done {
			t.Fatalf("every entry drafted: (%+v, %v)", d, err)
		}
	})

	// A driver who is no longer an owner or admin holds the plan before any
	// step is built; a step that can't be built holds with its refusal.
	t.Run("holds driver_gone and refused", func(t *testing.T) {
		fx, rs := newRun()
		run, _ := ReadRun(ctx, rs, fx.plan)
		deny := func(context.Context, string, string) (bool, error) { return false, nil }
		d, err := Decide(ctx, fx.deps, deny, fx.plan, run)
		if err != nil || d.Gen != nil || d.Update.Hold == nil || d.Update.Hold.Reason != model.HoldDriverGone || d.Update.Hold.Detail != driverGone {
			t.Fatalf("driver gone: (%+v, %v)", d, err)
		}
		fx.plan.Plan.Entries[0].Description = " "
		d, err = Decide(ctx, fx.deps, allow, fx.plan, run)
		if err != nil || d.Update.Hold == nil || d.Update.Hold.Reason != model.HoldRefused || !strings.Contains(d.Update.Hold.Detail, "no description") {
			t.Fatalf("refused: (%+v, %v)", d, err)
		}
	})

	t.Run("errors", func(t *testing.T) {
		fx, rs := newRun()
		run, _ := ReadRun(ctx, rs, fx.plan)
		broken := func(context.Context, string, string) (bool, error) { return false, errors.New("people down") }
		if _, err := Decide(ctx, fx.deps, broken, fx.plan, run); err == nil || !strings.Contains(err.Error(), "people down") {
			t.Fatalf("role read: %v", err)
		}
		rs.fail["ListConnectors"] = errors.New("store down")
		if _, err := Decide(ctx, fx.deps, allow, fx.plan, run); err == nil {
			t.Fatal("a step's read failing is an error")
		}
	})
}

// people are a workspace's members by user id; a user missing is no
// member, and err fails every read.
type people struct {
	roles map[string]ports.Role
	err   error
}

func (p people) MayManageAI(context.Context, string, string) bool    { return false }
func (p people) DisplayName(context.Context, string) (string, error) { return "", store.ErrNotFound }
func (p people) Member(_ context.Context, _, userID string) (ports.Member, error) {
	return ports.Member{Role: p.roles[userID]}, p.err
}

// Owners and admins drive plans; members and people who left don't; a host
// that reads no roles lets anyone; a failed read is an error.
func TestManagers(t *testing.T) {
	ctx := context.Background()
	team := people{roles: map[string]ports.Role{"olga": ports.RoleOwner, "ada": ports.RoleAdmin, "alan": ports.RoleMember}}
	for user, want := range map[string]bool{"olga": true, "ada": true, "alan": false, "gone": false} {
		if ok, err := Managers(team)(ctx, "ws", user); err != nil || ok != want {
			t.Errorf("%s: %v, %v, want %v", user, ok, err, want)
		}
	}
	if ok, err := Managers(nil)(ctx, "ws", "anyone"); err != nil || !ok {
		t.Errorf("no roles: %v, %v", ok, err)
	}
	if _, err := Managers(people{err: errors.New("directory down")})(ctx, "ws", "olga"); err == nil {
		t.Error("a failed read is no answer")
	}
}

func TestPartitionOf(t *testing.T) {
	p, err := PartitionOf(`
[subgraphs.core]
description = "Accounts."
exports = ["Account", 7]
[subgraphs.sales]
description = 3
uses = ["core"]
[subgraphs.odd]
[subgraphs]
broken = "not a table"
[types.Account]
subgraph = "core"
[types.Order]
subgraph = "sales"
[types.Loose]
[relations.owns]
subgraph = "core"
[rules.late]
subgraph = "sales"
[constraints.one]
subgraph = "core"
[links.places]
from = "Account"
`)
	if err != nil {
		t.Fatal(err)
	}
	want := model.OntologyPartition{
		Subgraphs: map[string]model.OntologySubgraphPlan{
			"core": {Description: "Accounts.", Exports: []string{"Account"}}, "sales": {Uses: []string{"core"}}, "odd": {},
		},
		Homes: model.OntologyHomes{Types: map[string]string{"Account": "core", "Order": "sales"}, Relations: map[string]string{"owns": "core"},
			Rules: map[string]string{"late": "sales"}, Constraints: map[string]string{"one": "core"}},
	}
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("PartitionOf = %+v", p)
	}
	// An unsplit file declares no subgraph and homes nothing; one that isn't
	// TOML is an error.
	if p, err := PartitionOf("[types.A]\n"); err != nil || len(p.Subgraphs) != 0 || len(p.Homes.Types) != 0 || p.Homes.Relations != nil {
		t.Fatalf("unsplit: (%+v, %v)", p, err)
	}
	if _, err := PartitionOf("[types"); err == nil {
		t.Fatal("not TOML")
	}
}

func TestWithWanted(t *testing.T) {
	base := func() model.OntologyPartition {
		return model.OntologyPartition{Subgraphs: map[string]model.OntologySubgraphPlan{
			"core": {Description: "Accounts.", Exports: []string{"Account"}}, "sales": {Description: "Orders.", Uses: []string{"core"}}, "billing": {},
		}, Homes: model.OntologyHomes{Types: map[string]string{"Account": "core"}}}
	}
	p := base()
	got, err := WithWanted(p, "sales", &Wanted{Exports: []WantedExport{{Subgraph: "core", Type: "Contact"}, {Subgraph: "core", Type: "Account"}},
		Uses: []string{"billing", "core", "sales"}})
	if err != nil {
		t.Fatal(err)
	}
	if e := got.Subgraphs["core"].Exports; !reflect.DeepEqual(e, []string{"Account", "Contact"}) {
		t.Errorf("exports = %v", e)
	}
	if u := got.Subgraphs["sales"].Uses; !reflect.DeepEqual(u, []string{"core", "billing"}) {
		t.Errorf("uses = %v", u)
	}
	if !reflect.DeepEqual(p, base()) {
		t.Error("WithWanted changed its argument")
	}
	if same, err := WithWanted(p, "sales", nil); err != nil || !reflect.DeepEqual(same, base()) {
		t.Errorf("nothing wanted: (%+v, %v)", same, err)
	}
	for name, c := range map[string]struct {
		subgraph string
		wanted   *Wanted
		says     string
	}{
		"its own subgraph":  {"support", nil, "doesn't declare support"},
		"an export's owner": {"sales", &Wanted{Exports: []WantedExport{{Subgraph: "hr", Type: "Person"}}}, "hr, which this version"},
		"a use's subgraph":  {"sales", &Wanted{Uses: []string{"hr"}}, "use hr"},
	} {
		if _, err := WithWanted(p, c.subgraph, c.wanted); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSourceRefs(t *testing.T) {
	fx := newFixture()
	in := model.OntologyGenerationInput{
		Tables:         []model.OntologyGenerationTable{{ConnectorID: "conn_shop", Table: "orders"}, {ConnectorID: "conn_events", Table: "events"}},
		Documents:      []model.OntologyGenerationDocument{{ID: "doc_old", SetID: "set_files"}},
		DocumentSetIDs: []string{"set_general", "set_pieces", "set_gone"},
	}
	got := SourceRefs(in, fx.store.connectors, fx.store.sets)
	want := map[string]model.PlanSourceRef{
		ontologyagent.TableSourceID("conn_shop", "orders"):   {Source: model.PlanTable{ConnectorID: "conn_shop", Table: "orders"}},
		ontologyagent.TableSourceID("conn_events", "events"): {Source: model.PlanEventSource{ConnectorID: "conn_events", Mode: model.PlanEventStructured}},
		"doc_old":     {Source: model.PlanFile{DocumentID: "doc_old"}},
		"set_general": {Source: model.PlanSet{SetID: "set_general"}},
		"set_pieces":  {Source: model.PlanEventSource{ConnectorID: "conn_events", Mode: model.PlanEventExtraction}},
		"set_gone":    {Source: model.PlanSet{SetID: "set_gone"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SourceRefs = %+v", got)
	}
}

func TestVersionSourcesAndBaseOf(t *testing.T) {
	ctx := context.Background()
	accounts, orders := src("conn_shop", "accounts"), src("conn_shop", "orders")
	fx := newFixture()
	fx.head.OntologyID, fx.head.WorkspaceID = "ont_1", "ws_1"
	fx.head.Subgraphs = []model.OntologyVersionSubgraph{
		{Name: "core", Sources: []string{accounts, "src_unknown"}}, {Name: "sales", Sources: []string{orders, "doc_old", "set_general"}},
	}
	got, err := VersionSources(ctx, fx.store, fx.head)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]model.PlanSourceRef{
		"core": {{Source: model.PlanTable{ConnectorID: "conn_shop", Table: "accounts"}}},
		"sales": {{Source: model.PlanTable{ConnectorID: "conn_shop", Table: "orders"}}, {Source: model.PlanFile{DocumentID: "doc_old"}},
			{Source: model.PlanSet{SetID: "set_general"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("VersionSources = %+v", got)
	}
	base, refusal, err := BaseOf(ctx, fx.store, fx.head)
	if err != nil || refusal != nil {
		t.Fatalf("BaseOf = (%v, %v)", refusal, err)
	}
	if len(base.Subgraphs) != 2 || !reflect.DeepEqual(base.Subgraphs[0].Sources, want["core"]) || !reflect.DeepEqual(base.Subgraphs[1].Sources, want["sales"]) {
		t.Fatalf("base = %+v", base)
	}

	// No sources reported, no generation, or a generation gone: none.
	for name, v := range map[string]*model.OntologyVersion{
		"none reported": {Subgraphs: []model.OntologyVersionSubgraph{{Name: "core"}}, GenerationID: fx.head.GenerationID},
		"no generation": {Subgraphs: fx.head.Subgraphs},
		"gone":          {Subgraphs: fx.head.Subgraphs, GenerationID: new(string)},
	} {
		if got, err := VersionSources(ctx, fx.store, v); err != nil || got != nil {
			t.Errorf("%s: (%+v, %v)", name, got, err)
		}
	}
	for _, method := range []string{"GetOntologyGeneration", "ListConnectors", "ListFoundryDocumentSets"} {
		fx.store.fail[method] = errors.New("down")
		if _, err := VersionSources(ctx, fx.store, fx.head); err == nil {
			t.Errorf("%s failing: no error", method)
		}
		if _, _, err := BaseOf(ctx, fx.store, fx.head); err == nil {
			t.Errorf("%s failing: BaseOf answered", method)
		}
		delete(fx.store.fail, method)
	}

	// No version is no base; one no step builds on is a refusal.
	if base, refusal, err := BaseOf(ctx, fx.store, nil); base != nil || refusal != nil || err != nil {
		t.Fatalf("no version: (%v, %v, %v)", base, refusal, err)
	}
	unsplit := &model.OntologyVersion{Version: 1, Format: model.OntologyFormatAgentBundle, Definition: headDefinition("[types.A]\n", "")}
	if _, refusal, err := BaseOf(ctx, fx.store, unsplit); err != nil || refusal == nil || refusal.Reason != model.HoldRefused {
		t.Fatalf("unsplit: (%v, %v)", refusal, err)
	}
}
