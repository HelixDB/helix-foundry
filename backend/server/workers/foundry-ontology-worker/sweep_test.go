package foundryontologyworker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"github.com/pressly/goose/v3"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/ontology/drafting"
	"github.com/helixdb/helix-foundry/backend/ontology/draftplan"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/migrations"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

// The run sweep's tests run a plan end to end on the test MySQL server
// (HELIX_TEST_ROOT_DSN), in a schema of their own that each test empties
// first: the store is Foundry's, the steps are claimed, drafted by a fake
// generator (sweepGenerator) or revised by a fake agent (sweepReviser), and
// stored as the worker stores them, and the sweep moves the plan between
// them. A person's confirm and continue are written as the API writes them.

const sweepSchema = "foundry_ontology_worker_sweep_test"

var sweepDB struct {
	once sync.Once
	db   *sql.DB
	err  error
}

// sweepWorkspaces is the tests' host table of workspaces.
type sweepWorkspaces struct{}

func (sweepWorkspaces) Table() string { return "workspaces" }

func (sweepWorkspaces) Lock(ctx context.Context, q store.Executor, id string) error {
	var locked string
	err := q.QueryRowContext(ctx, `SELECT id FROM workspaces WHERE id=? AND deleted_at IS NULL FOR UPDATE`, id).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	return err
}

func (sweepWorkspaces) Deleting(ctx context.Context, q store.Executor, id string) (bool, error) {
	var deleting bool
	err := q.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL OR status IN ('deleting', 'deleted') FROM workspaces WHERE id=?`, id).Scan(&deleting)
	if errors.Is(err, sql.ErrNoRows) {
		return false, store.ErrNotFound
	}
	return deleting, err
}

func (sweepWorkspaces) Stopped(string) string { return "FALSE" }

func openSweepSchema() (*sql.DB, error) {
	rootDSN := os.Getenv("HELIX_TEST_ROOT_DSN")
	if rootDSN == "" {
		rootDSN = "root:helix@tcp(127.0.0.1:3307)/"
	}
	root, err := sql.Open("mysql", rootDSN)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	for _, stmt := range []string{"DROP DATABASE IF EXISTS " + sweepSchema, "CREATE DATABASE " + sweepSchema} {
		if _, err := root.Exec(stmt); err != nil {
			return nil, fmt.Errorf("%s: %w", stmt, err)
		}
	}
	mc, err := gomysql.ParseDSN(rootDSN + sweepSchema)
	if err != nil {
		return nil, err
	}
	mc.ParseTime, mc.ClientFoundRows = true, true // as the app opens it
	db, err := sql.Open("mysql", mc.FormatDSN())
	if err != nil {
		return nil, err
	}
	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("mysql"); err != nil {
		return nil, err
	}
	goose.SetLogger(goose.NopLogger())
	if err := goose.Up(db, "."); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	_, err = db.Exec(`CREATE TABLE workspaces (id CHAR(26) NOT NULL PRIMARY KEY, status VARCHAR(16) NOT NULL DEFAULT 'active', deleted_at DATETIME(6) NULL)`)
	return db, err
}

// sweepStore is the store with the workspace's sets and their text
// documents counted in memory (the sets are the store's too, so versions
// keep them); it has no connectors or table files.
type sweepStore struct {
	store.Store
	sets []*model.FoundryDocumentSet
}

func (s *sweepStore) ListConnectors(context.Context, string) ([]*model.Connector, error) {
	return nil, nil
}

func (s *sweepStore) ListFoundryDocumentSets(context.Context, string) ([]*model.FoundryDocumentSet, error) {
	return s.sets, nil
}

func (s *sweepStore) ListReadFoundryTableDocuments(context.Context, string, []string) ([]*model.FoundryDocument, error) {
	return nil, nil
}

func (s *sweepStore) ListFoundryDocumentsByID(context.Context, string, []string) (map[string]*model.FoundryDocument, error) {
	return map[string]*model.FoundryDocument{}, nil
}

func (s *sweepStore) CountReadableFoundryTextDocuments(_ context.Context, _ string, setIDs []string) (int, error) {
	n := 0
	for _, set := range s.sets {
		if slices.Contains(setIDs, set.ID) {
			n += set.Documents
		}
	}
	return n, nil
}

// team are the workspace's people by user id, whose roles a test changes.
type team struct {
	mu    sync.Mutex
	roles map[string]ports.Role
}

func (p *team) set(user string, role ports.Role) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.roles[user] = role
}

func (p *team) MayManageAI(context.Context, string, string) bool    { return false }
func (p *team) DisplayName(context.Context, string) (string, error) { return "", store.ErrNotFound }
func (p *team) Member(_ context.Context, _, userID string) (ports.Member, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return ports.Member{Role: p.roles[userID]}, nil
}

// switchAI is the workspace's AI setting, usable until err is set.
type switchAI struct {
	mu  sync.Mutex
	err error
}

func (a *switchAI) Usable(context.Context, string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.err
}

// renderOntology is an ontology.toml declaring subgraphs, with a type T<name>
// homed in each.
func renderOntology(subgraphs map[string]model.OntologySubgraphPlan) string {
	list := func(items []string) string {
		raw, _ := json.Marshal(append([]string{}, items...))
		return string(raw)
	}
	out := "version = \"draft\"\n"
	names := slices.Sorted(maps.Keys(subgraphs))
	for _, name := range names {
		sg := subgraphs[name]
		out += fmt.Sprintf("\n[subgraphs.%s]\ndescription = %q\nuses = %s\nexports = %s\n", name, sg.Description, list(sg.Uses), list(sg.Exports))
	}
	for _, name := range names {
		out += fmt.Sprintf("\n[types.T%s]\nsubgraph = %q\n", name, name)
	}
	return out
}

const sweepMappings = "version = \"draft\"\nontology = \"draft\"\n"

// stepDefinition is an agent draft that ended as status declaring
// subgraphs, every rule evaluated, wanting wanted ("" for nothing).
func stepDefinition(subgraphs map[string]model.OntologySubgraphPlan, status, wanted string) json.RawMessage {
	items := map[string]any{}
	for name := range subgraphs {
		items["type.T"+name] = map[string]any{"toml": fmt.Sprintf("[types.T%s]\nsubgraph = %q", name, name), "status": "approved"}
	}
	def := map[string]any{"format": "agent_bundle", "status": status, "ontology_toml": renderOntology(subgraphs), "mappings_toml": sweepMappings,
		"draft": map[string]any{"draft": map[string]any{"items": items, "left_out": []any{}}}, "questions": []any{}, "summary": nil,
		"rules": map[string]any{"count": 2, "evaluated": 2}, "usage": map[string]any{}}
	if wanted != "" {
		def["scoped"] = map[string]any{"wanted": json.RawMessage(wanted)}
	}
	raw, _ := json.Marshal(def)
	return raw
}

// sweepGenerator drafts each plan step as a scoped turn would, in shape
// only: the subgraphs of the plan, as stored now, up to the step's entry,
// done, spending spend. answer, when it returns a result or an error,
// answers the step instead (the call is the step's nth, from 1).
type sweepGenerator struct {
	db     store.Store
	spend  int64
	mu     sync.Mutex
	calls  map[string]int
	answer func(gen *model.OntologyGeneration, call int, subgraphs map[string]model.OntologySubgraphPlan) (*drafting.Result, error)
}

func (g *sweepGenerator) Run(ctx context.Context, gen *model.OntologyGeneration, report engine.Report) (drafting.Result, error) {
	report(ctx, model.OntologyGenerationProgress{Phase: model.GenerationPreparing})
	g.mu.Lock()
	g.calls[gen.ID]++
	call := g.calls[gen.ID]
	g.mu.Unlock()
	step := gen.Input.Plan
	if step == nil || gen.Input.Scope == nil && step.Mode != model.PlanStepContinue {
		return drafting.Result{}, &drafting.Failure{Message: "the test drafts plan steps only", Permanent: true}
	}
	plan, err := g.db.GetOntologyPlan(ctx, gen.OntologyID, step.PlanID)
	if err != nil {
		return drafting.Result{}, err
	}
	subgraphs := map[string]model.OntologySubgraphPlan{}
	for _, e := range plan.Plan.Entries[:step.Entry+1] {
		subgraphs[e.Name] = model.OntologySubgraphPlan{Description: e.Description, Uses: e.Uses}
	}
	if g.answer != nil {
		if result, err := g.answer(gen, call, subgraphs); result != nil || err != nil {
			if result == nil {
				result = &drafting.Result{}
			}
			return *result, err
		}
	}
	return drafting.Result{Format: model.OntologyFormatAgentBundle, Definition: stepDefinition(subgraphs, "done", ""), Model: "claude-opus-5-5",
		SpentUSDMicros: g.spend}, nil
}

// sweepReviser is the agent's partition revision, in shape only: the
// parent's ontology.toml with the partition's subgraphs, every rule
// evaluated as the parent's were.
type sweepReviser struct{ requests int }

func (r *sweepReviser) Info(context.Context) (*agentv1.GetInfoResponse, error) {
	return &agentv1.GetInfoResponse{ContractVersion: engine.ContractVersion}, nil
}

func (r *sweepReviser) Revise(_ context.Context, body []byte) (json.RawMessage, error) {
	r.requests++
	var req engine.ReviseRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	partition, ok := req.Change.(model.OntologyPartition)
	if !ok {
		return nil, errors.New("the test revises partitions only")
	}
	revised := req.Definition
	revised.OntologyTOML = renderOntology(partition.Subgraphs)
	return json.Marshal(engine.ReviseResult{Status: engine.ReviseRevised, Definition: &revised,
		Rules: &engine.RuleCounts{Count: 2, Evaluated: 2}, Findings: []engine.ReviseFinding{}, Cards: []engine.ReviseCard{}})
}

// sweepHarness is one workspace's ontology on which plans run.
type sweepHarness struct {
	t       *testing.T
	ctx     context.Context
	raw     *sql.DB
	db      *sweepStore
	ws      string
	o       *model.FoundryOntology
	task    *Task
	gen     *sweepGenerator
	reviser *sweepReviser
	team    *team
	ai      *switchAI
}

const (
	ada  = "user-ada-00000000000000000"
	olga = "user-olga-0000000000000000"
)

func newSweepHarness(t *testing.T) *sweepHarness {
	t.Helper()
	sweepDB.once.Do(func() { sweepDB.db, sweepDB.err = openSweepSchema() })
	if sweepDB.err != nil {
		t.Fatalf("run sweep tests: %v. Run `docker compose -f compose.test.yaml up -d --wait` first.", sweepDB.err)
	}
	raw := sweepDB.db
	rows, err := raw.Query(`SELECT table_name FROM information_schema.tables
WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE' AND table_name <> 'goose_db_version'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	_ = rows.Close()
	for _, table := range tables {
		if _, err := raw.Exec("TRUNCATE TABLE " + table); err != nil {
			t.Fatalf("truncate %s: %v", table, err)
		}
	}
	ctx := context.Background()
	ws := id.New()
	if _, err := raw.Exec(`INSERT INTO workspaces (id) VALUES (?)`, ws); err != nil {
		t.Fatal(err)
	}
	base := store.NewMySQL(raw, sweepWorkspaces{})
	db := &sweepStore{Store: base}
	for _, name := range []string{"Customer notes", "Order notes", "Invoices"} {
		set := &model.FoundryDocumentSet{ID: id.New(), WorkspaceID: ws, Name: name}
		if err := base.CreateFoundryDocumentSet(ctx, set, 20); err != nil {
			t.Fatal(err)
		}
		set.Documents = 2
		db.sets = append(db.sets, set)
	}
	o := &model.FoundryOntology{ID: id.New(), WorkspaceID: ws, Name: "Sales", ProjectID: id.New(), TenantID: id.New(), ClientToken: id.New()}
	if err := base.CreateFoundryOntology(ctx, o); err != nil {
		t.Fatal(err)
	}
	h := &sweepHarness{t: t, ctx: ctx, raw: raw, db: db, ws: ws, o: o, reviser: &sweepReviser{},
		team: &team{roles: map[string]ports.Role{ada: ports.RoleAdmin, olga: ports.RoleOwner}}, ai: &switchAI{}}
	h.gen = &sweepGenerator{db: db, spend: 100_000, calls: map[string]int{}}
	cfg := config.OntologyConfig{Lease: time.Minute, Timeout: time.Minute, MaxAttempts: 3, AnswerDays: 7, MaxQuestionRounds: 3, Concurrency: 1, MaxRunningPerWorkspace: 1,
		PerHour: 10, MaxTables: 50, MaxDocumentSets: 20, Agent: config.AgentConfig{Limits: config.AgentLimits{MaxUSD: 5, MaxSteps: 200, MaxWallSecs: 1200}}}
	h.task = h.newTask(cfg)
	return h
}

// newTask is a worker over the harness's store, generator and agent.
func (h *sweepHarness) newTask(cfg config.OntologyConfig) *Task {
	return &Task{cfg: cfg, lanes: lanes(cfg), graphBudget: config.GraphConfig{MonthlyUSD: 100, MaxJobUSD: 20}.MonthBudget, allowance: unlimited, queue: h.db, generator: h.gen,
		reviser: &reviser{db: h.db, agent: h.reviser}, plans: h.db, planDeps: draftplan.Deps{Store: h.db, AI: h.ai, MaxTables: cfg.MaxTables, MaxDocumentSets: cfg.MaxDocumentSets},
		driver: draftplan.Managers(h.team), workerID: "worker-" + id.New(), now: time.Now, finishPause: time.Millisecond}
}

// plan creates a proposed plan of entries, each reading the set at its
// index, the first a new subgraph and each later one using it.
func (h *sweepHarness) plan(names ...string) *model.OntologyPlan {
	h.t.Helper()
	draft := model.DraftPlan{Goal: "Orders and invoices over customers.", LeftOut: []model.PlanLeftOut{}}
	for i, name := range names {
		uses := []string{}
		if i > 0 {
			uses = []string{names[0]}
		}
		draft.Entries = append(draft.Entries, model.PlanEntry{Name: name, Description: "The " + name + ".", Uses: uses, Mode: model.PlanEntryDraft,
			Sources: []model.PlanSourceRef{{Source: model.PlanSet{SetID: h.db.sets[i].ID}}}})
	}
	estimate := draftplan.Estimate(draft, draftplan.StepRates(nil, nil))
	p := &model.OntologyPlan{ID: id.New(), WorkspaceID: h.ws, OntologyID: h.o.ID, Plan: draft, ReviewAfterFirst: true, Estimate: &estimate, CreatedByUserID: ada}
	if err := h.db.CreateOntologyPlan(h.ctx, p); err != nil {
		h.t.Fatal(err)
	}
	return h.read(p.ID)
}

func (h *sweepHarness) read(planID string) *model.OntologyPlan {
	h.t.Helper()
	p, err := h.db.GetOntologyPlan(h.ctx, h.o.ID, planID)
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

// confirm runs a proposed plan as Ada, as the API's confirm does: its first
// step built (draftplan.Decide) and queued with it, counted.
func (h *sweepHarness) confirm(p *model.OntologyPlan, review bool, ceiling int64, load bool) *model.OntologyPlan {
	h.t.Helper()
	working := *p
	driver := ada
	working.DriverUserID, working.ReviewAfterFirst, working.MaxUSDMicros, working.LoadWhenDone = &driver, review, &ceiling, load
	run, err := draftplan.ReadRun(h.ctx, h.db, &working)
	if err != nil {
		h.t.Fatal(err)
	}
	d, err := draftplan.Decide(h.ctx, h.task.planDeps, h.task.driver, &working, run)
	if err != nil || d.Gen == nil || !d.Gen.Input.Plan.Counted {
		h.t.Fatalf("confirm decided %+v, %v", d, err)
	}
	out, err := h.db.AdvanceOntologyPlan(h.ctx, model.AdvanceArgs{PlanID: p.ID, From: []model.PlanState{model.PlanProposed}, Revision: p.Revision,
		Gen: d.Gen, PerHour: 10, Update: model.PlanUpdate{State: model.PlanRunning, Confirm: true, DriverUserID: &driver, ReviewAfterFirst: &review,
			MaxUSDMicros: &ceiling, LoadWhenDone: &load}})
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

// advance writes update over the plan from its state now, queuing gen, as
// a person's continue, pause or the API's exports apply does.
func (h *sweepHarness) advance(planID string, update model.PlanUpdate, gen *model.OntologyGeneration) *model.OntologyPlan {
	h.t.Helper()
	p := h.read(planID)
	out, err := h.db.AdvanceOntologyPlan(h.ctx, model.AdvanceArgs{PlanID: planID, From: []model.PlanState{p.State}, Revision: p.Revision, Gen: gen,
		PerHour: 10, Update: update})
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

// settle sweeps and runs steps until nothing is left to claim.
func (h *sweepHarness) settle() {
	h.t.Helper()
	h.task.settle(h.ctx)
}

func (h *sweepHarness) steps(planID string) []*model.OntologyGeneration {
	h.t.Helper()
	steps, err := h.db.ListPlanSteps(h.ctx, planID)
	if err != nil {
		h.t.Fatal(err)
	}
	return steps
}

// step is the plan's step's generation read whole.
func (h *sweepHarness) step(gen *model.OntologyGeneration) *model.OntologyGeneration {
	h.t.Helper()
	full, err := h.db.GetOntologyGeneration(h.ctx, h.o.ID, gen.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return full
}

// holds checks the plan holds for reason on entry, and returns it.
func (h *sweepHarness) holds(planID string, reason model.HoldReason, entry int) *model.OntologyPlan {
	h.t.Helper()
	p := h.read(planID)
	if p.State != model.PlanHolding || p.Hold == nil || p.Hold.Reason != reason || p.Hold.Entry != entry || p.ExpiresAt == nil {
		h.t.Fatalf("plan %s %+v, want holding %s on entry %d", p.State, p.Hold, reason, entry)
	}
	return p
}

// done checks the plan is done, with steps steps each succeeded, and its
// ontology free for another writer.
func (h *sweepHarness) done(planID string, steps int) []*model.OntologyGeneration {
	h.t.Helper()
	p := h.read(planID)
	if p.State != model.PlanDone || p.Hold != nil || p.ExpiresAt != nil {
		h.t.Fatalf("plan %s %+v, want done", p.State, p.Hold)
	}
	if _, err := h.db.LiveOntologyPlan(h.ctx, h.o.ID); !errors.Is(err, store.ErrNotFound) {
		h.t.Fatalf("a done plan still holds its ontology: %v", err)
	}
	got := h.steps(planID)
	if len(got) != steps {
		h.t.Fatalf("%d steps, want %d", len(got), steps)
	}
	for _, s := range got {
		if s.Status != model.OntologyGenerationSucceeded {
			h.t.Fatalf("step %s %s: %v", s.ID, s.Status, s.Error)
		}
	}
	return got
}

// acknowledge continues a plan holding on its last step's review, as the
// API's continue does.
func (h *sweepHarness) acknowledge(planID string) {
	h.t.Helper()
	steps := h.steps(planID)
	driver := ada
	h.advance(planID, model.PlanUpdate{State: model.PlanRunning, Acknowledge: []string{steps[len(steps)-1].ID}, DriverUserID: &driver}, nil)
}

func TestRunSweep(t *testing.T) {
	// The first entry holds for review; continued, each later step drafts
	// over the one before, uncounted, as the plan's driver, and the plan is
	// done with its ontology freed and nothing loaded.
	t.Run("runs a plan to done after its review", func(t *testing.T) {
		h := newSweepHarness(t)
		p := h.confirm(h.plan("core", "sales", "billing"), true, 5_000_000, false)
		h.settle()
		h.holds(p.ID, model.HoldReview, 0)
		h.acknowledge(p.ID)
		h.settle()
		steps := h.done(p.ID, 3)
		head := ""
		for i, s := range steps {
			full := h.step(s)
			if full.Input.Plan.Entry != i || full.Input.Plan.Counted != (i == 0) || full.Input.Plan.Mode != model.PlanStepDraft ||
				full.Input.BaseVersionID != head || full.Input.Scope == nil || full.Input.Scope.Subgraph != p.Plan.Entries[i].Name ||
				*full.RequestedByUserID != ada || full.SpentUSDMicros != 100_000 || full.ResultVersionID == nil {
				t.Fatalf("step %d: %+v, input %+v", i, full, full.Input)
			}
			head = *full.ResultVersionID
		}
		// Each step's sets are the union of the steps' before it.
		last, err := h.db.GetOntologyVersionScope(h.ctx, h.o.ID, head)
		if err != nil {
			t.Fatal(err)
		}
		if len(last) != 3 {
			t.Fatalf("the last version reads %v", last)
		}
		o, err := h.db.GetFoundryOntology(h.ctx, h.ws, h.o.ID)
		if err != nil || o.CurrentVersionID != nil {
			t.Fatalf("a plan without load_when_done made a version current: %+v, %v", o, err)
		}
		gen := &model.OntologyGeneration{ID: id.New(), WorkspaceID: h.ws, OntologyID: h.o.ID, Input: model.OntologyGenerationInput{DocumentSetIDs: []string{h.db.sets[0].ID}}}
		if err := h.db.EnqueueOntologyGeneration(h.ctx, gen, 10); err != nil {
			t.Fatalf("Generate is refused after the plan: %v", err)
		}
	})

	// load_when_done: the last version is made current and loaded as the
	// driver; one a load would refuse is left for review, the plan done.
	t.Run("makes the head current and loads it when done", func(t *testing.T) {
		h := newSweepHarness(t)
		p := h.confirm(h.plan("core", "sales"), false, 5_000_000, true)
		h.settle()
		steps := h.done(p.ID, 2)
		head := *h.step(steps[1]).ResultVersionID
		o, err := h.db.GetFoundryOntology(h.ctx, h.ws, h.o.ID)
		if err != nil || o.CurrentVersionID == nil || *o.CurrentVersionID != head {
			t.Fatalf("ontology %+v, %v; head %s", o, err, head)
		}
		job, err := h.db.GetFoundryGraphJobByClientToken(h.ctx, h.o.ID, model.PlanDoneLoadTokenPrefix+p.ID)
		if err != nil || job.VersionID != head || job.Kind != model.FoundryGraphJobLoad || *job.RequestedByUserID != ada {
			t.Fatalf("load %+v, %v", job, err)
		}

		h = newSweepHarness(t)
		h.gen.answer = func(gen *model.OntologyGeneration, _ int, subgraphs map[string]model.OntologySubgraphPlan) (*drafting.Result, error) {
			if gen.Input.Plan.Entry < 1 {
				return nil, nil
			}
			def := strings.Replace(string(stepDefinition(subgraphs, "done", "")), `"evaluated":2`, `"evaluated":1`, 1)
			return &drafting.Result{Format: model.OntologyFormatAgentBundle, Definition: json.RawMessage(def)}, nil
		}
		p = h.confirm(h.plan("core", "sales"), false, 5_000_000, true)
		h.settle()
		h.done(p.ID, 2)
		if _, err := h.db.GetFoundryGraphJobByClientToken(h.ctx, h.o.ID, model.PlanDoneLoadTokenPrefix+p.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a version a load refuses was loaded: %v", err)
		}
		o, err = h.db.GetFoundryOntology(h.ctx, h.ws, h.o.ID)
		if err != nil || o.CurrentVersionID != nil {
			t.Fatalf("a version a load refuses was made current: %+v, %v", o, err)
		}
	})

	// A failed step holds the plan with its error; continued, the entry is
	// drafted again.
	t.Run("holds on a failed step", func(t *testing.T) {
		h := newSweepHarness(t)
		h.gen.answer = func(gen *model.OntologyGeneration, _ int, _ map[string]model.OntologySubgraphPlan) (*drafting.Result, error) {
			if gen.Input.Plan.Entry == 1 {
				return nil, &drafting.Failure{Message: "the ontology agent refused the scope", Permanent: true}
			}
			return nil, nil
		}
		p := h.confirm(h.plan("core", "sales"), false, 5_000_000, false)
		h.settle()
		held := h.holds(p.ID, model.HoldFailed, 1)
		if held.Hold.Detail != "the ontology agent refused the scope" {
			t.Fatalf("detail %q", held.Hold.Detail)
		}
		if got := h.steps(p.ID); len(got) != 2 {
			t.Fatalf("%d steps", len(got))
		}
	})

	// A step that stops at its caps holds capped; a continue of its draft
	// goes on from it over the same head, which skips the stopped version.
	t.Run("holds a capped step and continues it", func(t *testing.T) {
		h := newSweepHarness(t)
		h.gen.answer = func(gen *model.OntologyGeneration, _ int, subgraphs map[string]model.OntologySubgraphPlan) (*drafting.Result, error) {
			if gen.Input.Plan.Entry != 1 || gen.Input.Plan.Mode == model.PlanStepContinue {
				return nil, nil
			}
			state := json.RawMessage(`{"draft":{"rev":3}}`)
			return &drafting.Result{Format: model.OntologyFormatAgentBundle, Definition: stepDefinition(subgraphs, "budget_exhausted", ""), State: state,
				Progress:       &model.OntologyGenerationProgress{Phase: model.GenerationFinishing, Resume: &model.OntologyGenerationResume{DraftRev: 3, Read: []string{}}},
				SpentUSDMicros: 400_000}, nil
		}
		p := h.confirm(h.plan("core", "sales"), false, 5_000_000, false)
		h.settle()
		h.holds(p.ID, model.HoldCapped, 1)
		steps := h.steps(p.ID)
		capped := h.step(steps[1])
		cont := &model.OntologyGeneration{ID: id.New(), WorkspaceID: h.ws, OntologyID: h.o.ID, Goal: capped.Goal, Title: capped.Title,
			RequestedByUserID: capped.RequestedByUserID, Input: capped.Input}
		cont.Input.ContinueFrom = capped.ID
		cont.Input.Plan = &model.OntologyPlanStep{PlanID: p.ID, Entry: 1, Mode: model.PlanStepContinue}
		h.advance(p.ID, model.PlanUpdate{State: model.PlanRunning}, cont)
		h.settle()
		steps = h.done(p.ID, 3)
		if full := h.step(steps[2]); full.Input.BaseVersionID != *h.step(steps[0]).ResultVersionID || full.ResultVersionID == nil {
			t.Fatalf("the continue %+v", full)
		}
	})

	// A step waiting for answers keeps the plan waiting; answered, it
	// finishes and the plan goes on.
	t.Run("waits for a step's answers, then goes on", func(t *testing.T) {
		h := newSweepHarness(t)
		h.gen.answer = func(gen *model.OntologyGeneration, call int, _ map[string]model.OntologySubgraphPlan) (*drafting.Result, error) {
			if gen.Input.Plan.Entry != 1 || call > 1 {
				return nil, nil
			}
			return &drafting.Result{Asked: &model.OntologyGenerationAsked{State: []byte(`{"draft":{"rev":2}}`), DraftRev: 2,
				Questions: []model.OntologyQuestion{{Question: agentquestion.Question{ID: "q1", Text: "Is an order a sale?", Blocking: true}}}}}, nil
		}
		p := h.confirm(h.plan("core", "sales"), false, 5_000_000, false)
		h.settle()
		if got := h.read(p.ID); got.State != model.PlanRunning {
			t.Fatalf("plan %s %+v", got.State, got.Hold)
		}
		steps := h.steps(p.ID)
		if len(steps) != 2 || steps[1].Status != model.OntologyGenerationNeedsInput {
			t.Fatalf("steps %+v", steps)
		}
		h.task.advancePlans(h.ctx)
		if got := h.steps(p.ID); len(got) != 2 {
			t.Fatal("the sweep moved a plan whose step waits for answers")
		}
		if err := h.db.AnswerOntologyGeneration(h.ctx, h.o.ID, steps[1].ID, 2, []agentquestion.Answer{}); err != nil {
			t.Fatal(err)
		}
		h.settle()
		h.done(p.ID, 2)
	})

	// The ceiling holds the run once its steps' spend reaches it; a model
	// that costs nothing never does.
	t.Run("holds at its ceiling", func(t *testing.T) {
		h := newSweepHarness(t)
		h.gen.spend = 600_000
		p := h.confirm(h.plan("core", "sales"), false, 500_000, false)
		h.settle()
		h.holds(p.ID, model.HoldCeiling, 1)

		h = newSweepHarness(t)
		h.gen.spend = 0
		p = h.confirm(h.plan("core", "sales"), false, 1, false)
		h.settle()
		h.done(p.ID, 2)
	})

	// With the workspace's AI used up no step is queued: the plan holds and
	// waits for no one, longer than for a person. The sweep looks again every
	// ten minutes and goes on by itself once there is more.
	t.Run("holds while the workspace's AI is used up, and goes on by itself", func(t *testing.T) {
		h := newSweepHarness(t)
		p := h.confirm(h.plan("core", "sales"), false, 5_000_000, false)
		ledger := &allowancetest.Ledger{}
		ledger.Use(allowancetest.Allowance)
		meter, reads, key, clock := ledger.Meter(), 0, ai.SourceHelix, time.Now()
		h.task.now = func() time.Time { return clock }
		h.task.allowance = func(ctx context.Context, ws string) (*allowance.Status, error) {
			reads++
			return meter.NewWork(ctx, allowancetest.Key(key), ws)
		}
		h.settle()
		held := h.holds(p.ID, model.HoldAllowance, 1)
		if !strings.Contains(held.Hold.Detail, "used its AI") || time.Until(*held.ExpiresAt) < model.HoldingPlanTTL+24*time.Hour {
			t.Fatalf("hold %+v until %s", held.Hold, held.ExpiresAt)
		}
		if got := h.steps(p.ID); len(got) != 1 {
			t.Fatalf("%d steps, want the one it had", len(got))
		}

		// Still used up ten minutes on, it stays as it is.
		clock = clock.Add(allowanceRetry)
		h.settle()
		if again := h.holds(p.ID, model.HoldAllowance, 1); again.Revision != held.Revision {
			t.Fatal("a plan that waits was written again")
		}
		key = ai.SourceWorkspace
		before := reads
		h.settle()
		if h.holds(p.ID, model.HoldAllowance, 1); reads != before {
			t.Fatal("it was looked at again within ten minutes")
		}
		clock = clock.Add(allowanceRetry)
		h.settle()
		h.done(p.ID, 2)
	})

	// Where the workspace stands can't be read: the plan stays as it is, and
	// the next sweep reads again.
	t.Run("waits while the workspace's AI can't be read", func(t *testing.T) {
		h := newSweepHarness(t)
		p := h.confirm(h.plan("core", "sales"), false, 5_000_000, false)
		h.task.allowance = func(context.Context, string) (*allowance.Status, error) { return nil, errors.New("away") }
		h.settle()
		if got := h.read(p.ID); got.State != model.PlanRunning || len(h.steps(p.ID)) != 1 {
			t.Fatalf("plan %s %+v", got.State, got.Hold)
		}
		h.task.allowance = unlimited
		h.settle()
		h.done(p.ID, 2)
	})

	// A pause asked while a step runs holds the plan once it ends; a
	// continue clears it.
	t.Run("holds once paused", func(t *testing.T) {
		h := newSweepHarness(t)
		p := h.confirm(h.plan("core", "sales"), false, 5_000_000, false)
		pause := true
		h.advance(p.ID, model.PlanUpdate{State: model.PlanRunning, PauseRequested: &pause}, nil)
		h.settle()
		h.holds(p.ID, model.HoldPaused, 1)
		resume := false
		h.advance(p.ID, model.PlanUpdate{State: model.PlanRunning, PauseRequested: &resume}, nil)
		h.settle()
		h.done(p.ID, 2)
	})

	// A driver who is no longer an owner or admin holds the plan before its
	// next step; another admin's continue takes it over, and the next step
	// is theirs.
	t.Run("holds when its driver is gone, until someone takes over", func(t *testing.T) {
		h := newSweepHarness(t)
		p := h.confirm(h.plan("core", "sales"), false, 5_000_000, false)
		h.team.set(ada, ports.RoleMember)
		h.settle()
		held := h.holds(p.ID, model.HoldDriverGone, 1)
		if !strings.Contains(held.Hold.Detail, "no longer an owner or admin") {
			t.Fatalf("detail %q", held.Hold.Detail)
		}
		if got := h.steps(p.ID); len(got) != 1 {
			t.Fatalf("a step was queued for a driver who's gone: %d steps", len(got))
		}
		driver := olga
		h.advance(p.ID, model.PlanUpdate{State: model.PlanRunning, DriverUserID: &driver}, nil)
		h.settle()
		steps := h.done(p.ID, 2)
		if *h.step(steps[1]).RequestedByUserID != olga {
			t.Fatal("the next step isn't the new driver's")
		}
	})

	// A step whose input is refused (the AI setting gone) holds refused in
	// the setting's words, queuing nothing.
	t.Run("holds when its next step is refused", func(t *testing.T) {
		h := newSweepHarness(t)
		p := h.confirm(h.plan("core", "sales"), false, 5_000_000, false)
		h.ai.mu.Lock()
		h.ai.err = ai.ErrNotConfigured
		h.ai.mu.Unlock()
		h.settle()
		held := h.holds(p.ID, model.HoldRefused, 1)
		if held.Hold.Detail != ai.ResolveFailure(ai.ErrNotConfigured).Message {
			t.Fatalf("detail %q", held.Hold.Detail)
		}
		if got := h.steps(p.ID); len(got) != 1 {
			t.Fatalf("%d steps", len(got))
		}
	})

	// A step that wanted another subgraph's export holds; applied, a
	// partition revision of the head adds it, its rules all evaluated as
	// the head's were, then the entry is redrafted over it, uncounted, and
	// the plan goes on to done.
	t.Run("applies what a step wanted, then redrafts it", func(t *testing.T) {
		h := newSweepHarness(t)
		wanted := `{"exports":[{"subgraph":"core","type":"Tcore"}],"uses":["core"]}`
		h.gen.answer = func(gen *model.OntologyGeneration, _ int, subgraphs map[string]model.OntologySubgraphPlan) (*drafting.Result, error) {
			if gen.Input.Plan.Entry != 1 || gen.Input.Plan.Mode != model.PlanStepDraft {
				return nil, nil
			}
			return &drafting.Result{Format: model.OntologyFormatAgentBundle, Definition: stepDefinition(subgraphs, "done", wanted), SpentUSDMicros: 100_000}, nil
		}
		p := h.confirm(h.plan("core", "sales"), false, 5_000_000, false)
		h.settle()
		p = h.holds(p.ID, model.HoldExportsWanted, 1)

		run, err := draftplan.ReadRun(h.ctx, h.db, p)
		if err != nil {
			t.Fatal(err)
		}
		head, err := run.Head(h.ctx)
		if err != nil {
			t.Fatal(err)
		}
		var def engine.Definition
		if err := json.Unmarshal(head.Definition, &def); err != nil {
			t.Fatal(err)
		}
		partition, err := draftplan.PartitionOf(def.OntologyTOML)
		if err != nil {
			t.Fatal(err)
		}
		if partition, err = draftplan.WithWanted(partition, "sales", run.Wanted[run.Last().ID]); err != nil {
			t.Fatal(err)
		}
		scope, err := h.db.GetOntologyVersionScope(h.ctx, h.o.ID, head.ID)
		if err != nil {
			t.Fatal(err)
		}
		driver := ada
		exports := &model.OntologyGeneration{ID: id.New(), WorkspaceID: h.ws, OntologyID: h.o.ID, RequestedByUserID: &driver,
			Input: model.OntologyGenerationInput{DocumentSetIDs: scope, Revise: &model.OntologyRevision{ParentVersionID: head.ID, Change: partition},
				Plan: &model.OntologyPlanStep{PlanID: p.ID, Entry: 1, Mode: model.PlanStepExports}}}
		h.advance(p.ID, model.PlanUpdate{State: model.PlanRunning, DriverUserID: &driver}, exports)
		h.settle()
		steps := h.done(p.ID, 4)
		if h.reviser.requests != 1 {
			t.Fatalf("%d revisions", h.reviser.requests)
		}
		revised, err := h.db.GetOntologyVersion(h.ctx, h.o.ID, *h.step(steps[2]).ResultVersionID)
		if err != nil {
			t.Fatal(err)
		}
		var revisedDef engine.Definition
		if err := json.Unmarshal(revised.Definition, &revisedDef); err != nil {
			t.Fatal(err)
		}
		if revisedDef.Rules == nil || revisedDef.Rules.Evaluated != revisedDef.Rules.Count || revised.Source != model.OntologySourceManual ||
			!strings.Contains(revisedDef.OntologyTOML, `exports = ["Tcore"]`) {
			t.Fatalf("the exports version %+v: %s", revisedDef.Rules, revisedDef.OntologyTOML)
		}
		if why, err := engine.LoadRefusal(revised); err != nil || why != "" {
			t.Fatalf("the exports version doesn't load: %q, %v", why, err)
		}
		redraft := h.step(steps[3])
		if redraft.Input.Plan.Mode != model.PlanStepRedraft || redraft.Input.Plan.Entry != 1 || redraft.Input.Plan.Counted ||
			redraft.Input.BaseVersionID != revised.ID {
			t.Fatalf("the redraft %+v, base %s", redraft.Input.Plan, redraft.Input.BaseVersionID)
		}
	})

	// Plans left proposed or holding past their expiry end expired, which
	// frees the ontology; a running one never expires.
	t.Run("expires plans left waiting", func(t *testing.T) {
		h := newSweepHarness(t)
		p := h.confirm(h.plan("core", "sales"), true, 5_000_000, false)
		h.settle()
		h.holds(p.ID, model.HoldReview, 0)
		if _, err := h.raw.Exec(`UPDATE foundry_ontology_plans SET expires_at = NOW(6) - INTERVAL 1 SECOND WHERE id=?`, p.ID); err != nil {
			t.Fatal(err)
		}
		h.settle()
		if got := h.read(p.ID); got.State != model.PlanExpired {
			t.Fatalf("plan %s", got.State)
		}
		proposed := h.plan("core", "sales")
		if _, err := h.raw.Exec(`UPDATE foundry_ontology_plans SET expires_at = NOW(6) - INTERVAL 1 SECOND WHERE id=?`, proposed.ID); err != nil {
			t.Fatal(err)
		}
		h.settle()
		if got := h.read(proposed.ID); got.State != model.PlanExpired {
			t.Fatalf("proposed plan %s", got.State)
		}
		gen := &model.OntologyGeneration{ID: id.New(), WorkspaceID: h.ws, OntologyID: h.o.ID, Input: model.OntologyGenerationInput{DocumentSetIDs: []string{h.db.sets[0].ID}}}
		if err := h.db.EnqueueOntologyGeneration(h.ctx, gen, 10); err != nil {
			t.Fatalf("Generate is refused after the plans expired: %v", err)
		}
	})

	// Workers sweeping at once queue the next step once: the move is a
	// compare-and-set on the plan's revision.
	t.Run("queues a step once under concurrent sweeps", func(t *testing.T) {
		h := newSweepHarness(t)
		p := h.confirm(h.plan("core", "sales", "billing"), false, 5_000_000, false)
		// Run step 0 alone, then sweep from several workers at once.
		claimed, err := h.db.ClaimOntologyGeneration(h.ctx, h.task.workerID, time.Minute, model.OntologyAnyLane, 100)
		if err != nil || claimed == nil {
			t.Fatalf("claim %v", err)
		}
		h.task.process(h.ctx, claimed)
		var wg sync.WaitGroup
		for range 6 {
			worker := h.newTask(h.task.cfg)
			wg.Go(func() { worker.advancePlans(h.ctx) })
		}
		wg.Wait()
		if got := h.steps(p.ID); len(got) != 2 {
			t.Fatalf("%d steps after concurrent sweeps, want 2", len(got))
		}
	})
}
