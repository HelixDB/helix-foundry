package ontologyplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/BurntSushi/toml"

	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/ports"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// RunStore is what reading and deciding a plan's run reads: the sources'
// store, the plan's steps and what their versions made, and versions.
type RunStore interface {
	Store
	ListPlanSteps(ctx context.Context, planID string) ([]*model.OntologyGeneration, error)
	ListPlanStepResults(ctx context.Context, planID string) ([]model.PlanStepResult, error)
	GetOntologyVersion(ctx context.Context, ontologyID, id string) (*model.OntologyVersion, error)
}

// Run is a plan's run as read now: its steps, oldest first, each viewed as
// Next reads it, and the head, the version the next step builds on.
type Run struct {
	Steps []*model.OntologyGeneration
	Views []StepView
	// HeadID is the version the newest step that stored a finished one
	// made (a stopped-early version is skipped, as the store's finish
	// check and a scoped step's base skip it), else the plan's base; ""
	// for a plan over an ontology with no version.
	HeadID string
	// Wanted is each step's wanted, by generation id (absent for nothing).
	Wanted map[string]*Wanted

	db         RunStore
	ontologyID string
	head       *model.OntologyVersion
}

// Head is the version HeadID names, read once on first use, since only a
// move that builds a step needs its definition (a poll needs its id
// alone); nil with no head.
func (r *Run) Head(ctx context.Context) (*model.OntologyVersion, error) {
	if r.HeadID == "" || r.head != nil {
		return r.head, nil
	}
	head, err := r.db.GetOntologyVersion(ctx, r.ontologyID, r.HeadID)
	if err != nil {
		return nil, fmt.Errorf("get the plan's head %s: %w", r.HeadID, err)
	}
	r.head = head
	return head, nil
}

// Spent is what the run's steps have spent.
func (r *Run) Spent() int64 {
	var spent int64
	for _, s := range r.Views {
		spent += s.SpentUSDMicros
	}
	return spent
}

// Last is the run's newest step, nil before its first.
func (r *Run) Last() *model.OntologyGeneration {
	if len(r.Steps) == 0 {
		return nil
	}
	return r.Steps[len(r.Steps)-1]
}

// ParseWanted reads a step's `scoped.wanted` as its version's definition
// stores it (the engine's JSON); empty or null JSON wants nothing (nil).
//
//	w, _ := ParseWanted(json.RawMessage(`{"exports": [{"subgraph": "core", "type": "Customer"}]}`))
//	// w.Exports: [{Subgraph: "core", Type: "Customer"}]
func ParseWanted(raw json.RawMessage) (*Wanted, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var w Wanted
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, fmt.Errorf("read a step's wanted: %w", err)
	}
	if w.empty() {
		return nil, nil
	}
	return &w, nil
}

// ReadRun reads plan's run: its steps, what each step's version made
// (finished, wanted) and the head's id (Run.Head reads the version). A
// step's wanted that doesn't read is an error: the engine wrote it, so only
// a broken store gives one.
func ReadRun(ctx context.Context, db RunStore, plan *model.OntologyPlan) (*Run, error) {
	steps, err := db.ListPlanSteps(ctx, plan.ID)
	if err != nil {
		return nil, fmt.Errorf("list plan steps: %w", err)
	}
	results, err := db.ListPlanStepResults(ctx, plan.ID)
	if err != nil {
		return nil, fmt.Errorf("list plan step results: %w", err)
	}
	run := &Run{Steps: steps, Wanted: map[string]*Wanted{}, db: db, ontologyID: plan.OntologyID}
	byGen := map[string]model.PlanStepResult{}
	for _, r := range results {
		byGen[r.GenerationID] = r
		if r.Finished {
			run.HeadID = r.VersionID // oldest first: the last is the newest
		}
		if run.Wanted[r.GenerationID], err = ParseWanted(r.Wanted); err != nil {
			return nil, err
		}
	}
	for _, s := range steps {
		r := byGen[s.ID]
		view, err := NewStepView(s, r.Finished, run.Wanted[s.ID], plan.Acknowledged)
		if err != nil {
			return nil, err
		}
		run.Views = append(run.Views, view)
	}
	if run.HeadID == "" && plan.BaseVersionID != nil {
		run.HeadID = *plan.BaseVersionID
	}
	return run, nil
}

// RunStateOf is what Next reads of plan besides its steps.
func RunStateOf(plan *model.OntologyPlan) RunState {
	run := RunState{PauseRequested: plan.PauseRequested, ReviewAfterFirst: plan.ReviewAfterFirst}
	if plan.MaxUSDMicros != nil {
		run.CeilingUSDMicros = *plan.MaxUSDMicros
	}
	return run
}

// DriverCheck reports whether userID may still drive workspaceID's plans:
// an owner or admin. A host that reads no roles answers true.
type DriverCheck func(ctx context.Context, workspaceID, userID string) (bool, error)

// Managers is the DriverCheck over people: an owner or admin of the
// workspace, so one who left it or lost the role is not. Nil people, a host
// that reads no roles, answers true for anyone.
//
//	ok, _ := Managers(people)(ctx, "ws", "user-ada") // true for an owner or admin
func Managers(people ports.People) DriverCheck {
	return func(ctx context.Context, workspaceID, userID string) (bool, error) {
		if people == nil {
			return true, nil
		}
		m, err := people.Member(ctx, workspaceID, userID)
		if err != nil {
			return false, err
		}
		return m.Role == ports.RoleOwner || m.Role == ports.RoleAdmin, nil
	}
}

// Decision is what a running plan's next move writes, from Decide: Wait
// writes nothing; Done is every entry drafted (the run sweep finishes the
// plan); otherwise Update, with Gen the step to queue alongside (nil for
// a hold).
type Decision struct {
	Wait   bool
	Done   bool
	Update model.PlanUpdate
	Gen    *model.OntologyGeneration
}

// driverGone is the hold's detail when the plan's driver may no longer
// drive it.
const driverGone = "the person driving this plan is no longer an owner or admin of the workspace: continue it to take it over"

// Decide is what plan, running as run, does next (Next): Wait and Done as
// they are; a Hold as the update holding it; an Enqueue checked first
// against the driver (plan.DriverUserID, else its creator: Hold
// driver_gone when check says no), then built by StepInput over run's
// head (a Refusal holds with it), as the update running it with the step
// to queue. Errors are reads a retry may clear.
//
//	d, _ := Decide(ctx, deps, check, plan, run)
//	// d.Gen: entry 0's draft, d.Update.State: running
func Decide(ctx context.Context, deps Deps, check DriverCheck, plan *model.OntologyPlan, run *Run) (Decision, error) {
	switch a := Next(plan.Plan, run.Views, RunStateOf(plan)).(type) {
	case Wait:
		return Decision{Wait: true}, nil
	case Done:
		return Decision{Done: true}, nil
	case Hold:
		hold := model.PlanHold(a)
		return Decision{Update: model.PlanUpdate{State: model.PlanHolding, Hold: &hold}}, nil
	case Enqueue:
		driver := plan.CreatedByUserID
		if plan.DriverUserID != nil {
			driver = *plan.DriverUserID
		}
		if check != nil {
			switch ok, err := check(ctx, plan.WorkspaceID, driver); {
			case err != nil:
				return Decision{}, fmt.Errorf("read the driver's role: %w", err)
			case !ok:
				hold := model.PlanHold{Reason: model.HoldDriverGone, Entry: a.Entry, Detail: driverGone}
				return Decision{Update: model.PlanUpdate{State: model.PlanHolding, Hold: &hold}}, nil
			}
		}
		head, err := run.Head(ctx)
		if err != nil {
			return Decision{}, err
		}
		gen, refusal, err := StepInput(ctx, deps, plan, a, head)
		switch {
		case err != nil:
			return Decision{}, err
		case refusal != nil:
			hold := refusal.Hold(a.Entry)
			return Decision{Update: model.PlanUpdate{State: model.PlanHolding, Hold: &hold}}, nil
		}
		return Decision{Update: model.PlanUpdate{State: model.PlanRunning}, Gen: gen}, nil
	default:
		return Decision{}, fmt.Errorf("unknown plan action %T", a)
	}
}

// PartitionOf is the partition a split ontology.toml declares: each
// subgraph's description, uses and exports, and the home of each type,
// relation, rule and constraint that names one (links have none). Read
// leniently, as NewBase reads: what isn't a table is left out, and only a
// file that isn't TOML is an error.
//
//	p, _ := PartitionOf("[subgraphs.core]\ndescription = \"People.\"\nexports = [\"Person\"]\n[types.Person]\nsubgraph = \"core\"\n")
//	// p.Subgraphs["core"].Exports: ["Person"], p.Homes.Types["Person"]: "core"
func PartitionOf(ontologyTOML string) (model.OntologyPartition, error) {
	var file map[string]any
	if _, err := toml.Decode(ontologyTOML, &file); err != nil {
		return model.OntologyPartition{}, err
	}
	strs := func(v any) []string {
		items, _ := v.([]any)
		var out []string
		for _, item := range items {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	p := model.OntologyPartition{Subgraphs: map[string]model.OntologySubgraphPlan{}, Homes: model.OntologyHomes{Types: map[string]string{}}}
	declared, _ := file["subgraphs"].(map[string]any)
	for name, raw := range declared {
		table, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		description, _ := table["description"].(string)
		p.Subgraphs[name] = model.OntologySubgraphPlan{Description: description, Uses: strs(table["uses"]), Exports: strs(table["exports"])}
	}
	homes := func(key string) map[string]string {
		items, _ := file[key].(map[string]any)
		out := map[string]string{}
		for name, raw := range items {
			table, _ := raw.(map[string]any)
			if home, ok := table["subgraph"].(string); ok {
				out[name] = home
			}
		}
		return out
	}
	p.Homes.Types = homes("types")
	if m := homes("relations"); len(m) > 0 {
		p.Homes.Relations = m
	}
	if m := homes("rules"); len(m) > 0 {
		p.Homes.Rules = m
	}
	if m := homes("constraints"); len(m) > 0 {
		p.Homes.Constraints = m
	}
	return p, nil
}

// WithWanted is p with what a step of subgraph wanted applied: each wanted
// export added to its subgraph's exports, each wanted use to subgraph's
// uses, neither twice. A wanted export of a subgraph p doesn't declare, or
// a subgraph p doesn't declare, is an error in the words to show.
//
//	WithWanted(p, "sales", &Wanted{Exports: []WantedExport{{Subgraph: "core", Type: "Customer"}}, Uses: []string{"core"}})
//	// core exports Customer; sales uses core
func WithWanted(p model.OntologyPartition, subgraph string, w *Wanted) (model.OntologyPartition, error) {
	out := model.OntologyPartition{Subgraphs: map[string]model.OntologySubgraphPlan{}, Homes: p.Homes}
	for name, sg := range p.Subgraphs {
		out.Subgraphs[name] = model.OntologySubgraphPlan{Description: sg.Description, Uses: slices.Clone(sg.Uses), Exports: slices.Clone(sg.Exports)}
	}
	own, ok := out.Subgraphs[subgraph]
	if !ok {
		return model.OntologyPartition{}, fmt.Errorf("this version doesn't declare %s", subgraph)
	}
	if w == nil {
		return out, nil
	}
	for _, e := range w.Exports {
		sg, ok := out.Subgraphs[e.Subgraph]
		if !ok {
			return model.OntologyPartition{}, fmt.Errorf("%s wanted %s exported by %s, which this version doesn't declare", subgraph, e.Type, e.Subgraph)
		}
		if !slices.Contains(sg.Exports, e.Type) {
			sg.Exports = append(sg.Exports, e.Type)
		}
		out.Subgraphs[e.Subgraph] = sg
	}
	own = out.Subgraphs[subgraph]
	for _, u := range w.Uses {
		if _, ok := out.Subgraphs[u]; !ok {
			return model.OntologyPartition{}, fmt.Errorf("%s wanted to use %s, which this version doesn't declare", subgraph, u)
		}
		if u != subgraph && !slices.Contains(own.Uses, u) {
			own.Uses = append(own.Uses, u)
		}
	}
	out.Subgraphs[subgraph] = own
	return out, nil
}

// SourceRefs are the sources a generation's input reads, by the source id
// the agent knows each by: a connector table by ontologyagent.TableSourceID
// (an API source's events table read structured), a table file by its
// document id, a set by its id (an API source's set of pieces read by
// extraction). connectors and sets tell an API source's table and set.
//
//	SourceRefs(gen.Input, connectors, sets)
//	// {"src_…": {PlanTable{ConnectorID: "c1", Table: "orders"}}, "doc_1": {PlanFile{…}}, "set_1": {PlanSet{…}}}
func SourceRefs(in model.OntologyGenerationInput, connectors []*model.Connector, sets []*model.FoundryDocumentSet) map[string]model.PlanSourceRef {
	events := map[string]bool{}
	for _, c := range connectors {
		events[c.ID] = c.Kind == model.ConnectorKindEvents
	}
	out := map[string]model.PlanSourceRef{}
	for _, t := range in.Tables {
		ref := model.PlanSourceRef{Source: model.PlanTable{ConnectorID: t.ConnectorID, Table: t.Table}}
		if events[t.ConnectorID] {
			ref.Source = model.PlanEventSource{ConnectorID: t.ConnectorID, Mode: model.PlanEventStructured}
		}
		out[ontologyagent.TableSourceID(t.ConnectorID, t.Table)] = ref
	}
	for _, d := range in.Documents {
		out[d.ID] = model.PlanSourceRef{Source: model.PlanFile{DocumentID: d.ID}}
	}
	for _, id := range in.DocumentSetIDs {
		ref := model.PlanSourceRef{Source: model.PlanSet{SetID: id}}
		if i := slices.IndexFunc(sets, func(s *model.FoundryDocumentSet) bool { return s.ID == id }); i >= 0 {
			if owner := sets[i].Owner; owner != nil && events[owner.ConnectorID] {
				ref.Source = model.PlanEventSource{ConnectorID: owner.ConnectorID, Mode: model.PlanEventExtraction}
			}
		}
		out[id] = ref
	}
	return out
}

// VersionSources are the sources each of version v's subgraphs reads, by
// name, resolved from the source ids its draft reported
// (OntologyVersionSubgraph.Sources) through the inputs of the generation
// that drafted it (SourceRefs). An id the inputs don't name is left out; a
// version with no generation, or whose generation is gone, has none.
func VersionSources(ctx context.Context, db Store, v *model.OntologyVersion) (map[string][]model.PlanSourceRef, error) {
	if v.GenerationID == nil || !slices.ContainsFunc(v.Subgraphs, func(s model.OntologyVersionSubgraph) bool { return len(s.Sources) > 0 }) {
		return nil, nil
	}
	gen, err := db.GetOntologyGeneration(ctx, v.OntologyID, *v.GenerationID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get the version's generation: %w", err)
	}
	connectors, err := db.ListConnectors(ctx, v.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("list connectors: %w", err)
	}
	sets, err := db.ListFoundryDocumentSets(ctx, v.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("list document sets: %w", err)
	}
	refs := SourceRefs(gen.Input, connectors, sets)
	out := map[string][]model.PlanSourceRef{}
	for _, sg := range v.Subgraphs {
		for _, id := range sg.Sources {
			if ref, ok := refs[id]; ok {
				out[sg.Name] = append(out[sg.Name], ref)
			}
		}
	}
	return out, nil
}

// BaseOf is the Base a plan over v is made over: the subgraphs its
// ontology.toml declares (NewBase), each with the sources VersionSources
// resolves for it. A nil v is an ontology with no version (a nil Base). A
// version no step can build on (it doesn't read as an agent draft, isn't
// split, or is too large) is a Refusal, as StepInput refuses it.
func BaseOf(ctx context.Context, db Store, v *model.OntologyVersion) (*Base, *Refusal, error) {
	if v == nil {
		return nil, nil, nil
	}
	files, refusal := readHead(v)
	if refusal != nil {
		return nil, refusal, nil
	}
	sources, err := VersionSources(ctx, db, v)
	if err != nil {
		return nil, nil, err
	}
	for i, sg := range files.base.Subgraphs {
		files.base.Subgraphs[i].Sources = sources[sg.Name]
	}
	return files.base, nil, nil
}
