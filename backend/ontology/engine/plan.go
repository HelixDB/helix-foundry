package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/ontology/drafting"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// plan.go is the agent's Plan (contract 4.49.0): how an ontology is drafted
// in parts, a draft plan's subgraphs over a first draft's sources, or a
// version's split into subgraphs (schema/plan_request.json,
// schema/plan_result.json).

const (
	// minPlanUSD is the least a Plan call may spend: what a cheap or free
	// model's is given, since the agent takes no cap of 0.
	minPlanUSD = 0.5
	// planPromptTokens and planAnswerTokens are the most a Plan call's
	// prompt and answer are priced at before it is made: the agent fits the
	// prompt to 400 KiB (agent::plan::prompt::MAX_PROMPT_BYTES), counts
	// three bytes a token, and prices an answer of 16,384 tokens
	// (plan::OUTPUT_ESTIMATE_TOKENS).
	planPromptTokens = 400<<10/3 + 1
	planAnswerTokens = 16_384
	// maxInventoryColumns is how many of a table's columns an inventory
	// names, so 200 tables stay within a local model's context.
	maxInventoryColumns = 24
	// maxInventorySources is the most sources an inventory holds.
	maxInventorySources = 1000
)

// PlanRequest is one Plan call's request: Draft or Split, never both.
type PlanRequest struct {
	// RequestID is the generation, the same every attempt.
	RequestID string      `json:"request_id"`
	Models    PlanModels  `json:"models"`
	Limits    PlanLimits  `json:"limits"`
	Draft     *Inventory  `json:"draft,omitempty"`
	Split     *SplitInput `json:"split,omitempty"`
}

// PlanModels are the model a plan is proposed by: the workspace's draft
// model.
type PlanModels struct {
	Endpoint Endpoint  `json:"endpoint"`
	Plan     ModelSpec `json:"plan"`
}

// PlanLimits are what a Plan call may spend.
type PlanLimits struct {
	MaxUSD float64 `json:"max_usd"`
}

// planMaxUSD is what a Plan call on a model of these rates may spend: the
// most the agent can price one at before it makes it, so the call isn't
// refused for the model's price or the sources' width, within ceiling, the
// most a whole draft may spend. short says the ceiling is under that most,
// so a call over many sources may still be refused.
func planMaxUSD(rates Rates, ceiling float64) (maxUSD float64, short bool) {
	most := max(minPlanUSD, (planPromptTokens*float64(rates.Input)+planAnswerTokens*float64(rates.Output))/1e9)
	maxUSD = min(most, max(minPlanUSD, ceiling))
	return maxUSD, maxUSD < most
}

// SplitInput is the version a split plan cuts: its two files.
type SplitInput struct {
	OntologyTOML string `json:"ontology_toml"`
	MappingsTOML string `json:"mappings_toml"`
}

// Inventory is a first draft's sources as a draft plan reads them: the
// goal, the most own sources one subgraph drafts in a step (UnitCap), and
// the sources, each an InventoryTable, InventoryFile or InventorySet.
type Inventory struct {
	Goal    string            `json:"goal"`
	UnitCap int               `json:"unit_cap"`
	Sources []InventorySource `json:"sources"`
}

// InventorySource is one source of an inventory: an InventoryTable,
// InventoryFile or InventorySet, nothing else, as the unexported method
// seals it. Each marshals with its "kind".
type InventorySource interface {
	json.Marshaler
	inventorySource()
}

// InventoryTable is a connector's table or an API source's: its columns
// (the first maxInventoryColumns), its rows when known, and the foreign keys
// it declares to the inventory's other tables.
type InventoryTable struct {
	ID          string
	Name        string
	Columns     []string
	Rows        *int64
	ForeignKeys []InventoryKey
}

// InventoryKey is a table's foreign key: each pair its column and the
// column of To it references.
type InventoryKey struct {
	To      string      `json:"to"`
	Columns [][2]string `json:"columns"`
}

// InventoryFile is a table file, by its document id.
type InventoryFile struct{ ID, Name string }

// InventorySet is a document set, or an API source's set of pieces, with
// how many documents it holds.
type InventorySet struct {
	ID, Name  string
	Documents int64
}

func (InventoryTable) inventorySource() {}
func (InventoryFile) inventorySource()  {}
func (InventorySet) inventorySource()   {}

// MarshalJSON writes {"kind": "table", "id", "name", "columns", "rows"?,
// "foreign_keys"}.
func (t InventoryTable) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Kind        string         `json:"kind"`
		ID          string         `json:"id"`
		Name        string         `json:"name"`
		Columns     []string       `json:"columns"`
		Rows        *int64         `json:"rows,omitempty"`
		ForeignKeys []InventoryKey `json:"foreign_keys"`
	}{"table", t.ID, t.Name, nonNil(t.Columns), t.Rows, nonNil(t.ForeignKeys)})
}

// MarshalJSON writes {"kind": "file", "id", "name"}.
func (f InventoryFile) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
		Name string `json:"name"`
	}{"file", f.ID, f.Name})
}

// MarshalJSON writes {"kind": "set", "id", "name", "documents"}.
func (s InventorySet) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Kind      string `json:"kind"`
		ID        string `json:"id"`
		Name      string `json:"name"`
		Documents int64  `json:"documents"`
	}{"set", s.ID, s.Name, s.Documents})
}

// PlanStatus is how a Plan call ended.
type PlanStatus string

const (
	PlanDone   PlanStatus = "done"
	PlanFailed PlanStatus = "failed"
)

// PlanResult is what a Plan call returned: done with exactly one of Draft
// and Partition (kept as the agent wrote it), or failed with Error and,
// for a failed model call, Failure.
type PlanResult struct {
	Status    PlanStatus
	Draft     *ProposedDraft
	Partition json.RawMessage
	Error     string
	Failure   ModelFailure
	Usage     Usage
}

// ProposedDraft is a draft plan as the agent fitted it (plan_result.json
// $defs/DraftPlan): whether to draft in parts (Suggest, "plan" or
// "one_draft"), why, the subgraphs in order and the sources left out.
type ProposedDraft struct {
	Suggest   string             `json:"suggest"`
	Reason    string             `json:"reason"`
	Subgraphs []ProposedSubgraph `json:"subgraphs"`
	LeftOut   []ProposedLeftOut  `json:"left_out"`
}

// ProposedSubgraph is one subgraph of a draft plan: its sources by id.
type ProposedSubgraph struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Uses        []string `json:"uses"`
	Sources     []string `json:"sources"`
}

// ProposedLeftOut is a source a draft plan leaves out, by id, and why.
type ProposedLeftOut struct {
	Source string `json:"source"`
	Reason string `json:"reason"`
}

// DecodePlanResult reads a Plan result, refusing one that is neither a done
// plan with exactly one of draft and partition nor a failure with its
// error, or that has no usage.
func DecodePlanResult(data []byte) (PlanResult, error) {
	var raw struct {
		Status    PlanStatus      `json:"status"`
		Draft     *ProposedDraft  `json:"draft"`
		Partition json.RawMessage `json:"partition"`
		Error     string          `json:"error"`
		Failure   *ModelFailure   `json:"failure"`
		Usage     *Usage          `json:"usage"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return PlanResult{}, fmt.Errorf("read plan result: %w", err)
	}
	partition := len(raw.Partition) > 0 && string(raw.Partition) != "null"
	switch {
	case raw.Usage == nil:
		return PlanResult{}, errors.New("plan result has no usage")
	case raw.Status == PlanFailed && raw.Error != "":
		out := PlanResult{Status: PlanFailed, Error: raw.Error, Usage: *raw.Usage}
		if raw.Failure != nil {
			out.Failure = *raw.Failure
		}
		return out, nil
	case raw.Status != PlanDone || (raw.Draft != nil) == partition:
		return PlanResult{}, fmt.Errorf("plan result %q is neither a plan nor a failure", raw.Status)
	}
	out := PlanResult{Status: PlanDone, Draft: raw.Draft, Usage: *raw.Usage}
	if partition {
		out.Partition = raw.Partition
	}
	return out, nil
}

// Plan proposes a plan (a PlanRequest), key the endpoint's: one unary call,
// which returns the PlanResult or the agent's gRPC status. A model's
// failure is a result, not an error.
func (c *Client) Plan(ctx context.Context, request []byte, key ModelKey) (json.RawMessage, error) {
	resp, err := c.agent.Plan(withKey(ctx, key), &agentv1.PlanRequest{RequestJson: string(request)})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(resp.GetResultJson()), nil
}

// Propose runs a planning generation (Input.Propose) through the agent's
// Plan call, on the workspace's draft model and at most planMaxUSD:
//   - a draft proposal sends the inventory of the generation's sources
//     (Inventory: its tables with their columns, rows and the foreign keys
//     between them, its table files and its sets, as a draft would read
//     them), its goal and unitCap, the most own sources a step drafts; its
//     Result's Plan is the plan proposed, its sources as Foundry names them
//     (an API source's table or set by the source), every entry drafting a
//     new subgraph; the worker validates it;
//   - a split proposal sends Propose.VersionID's files; its result is the
//     partition alone.
//
// The Result holds the call's result as the agent wrote it (Proposal), what
// it spent, and no Definition: the worker stores no version of it. A failed
// plan fails for good with the agent's words, and a failed model call as
// a turn's would, the result kept either way; a busy agent is retried
// uncounted, as a turn is.
func (g *Generator) Propose(ctx context.Context, gen *model.OntologyGeneration, unitCap int, report Report) (drafting.Result, error) {
	var result drafting.Result
	propose := gen.Input.Propose
	if propose == nil {
		return result, &drafting.Failure{Message: "this generation proposes nothing", Permanent: true}
	}
	draft, err := g.models(ctx, gen)
	if err != nil {
		return result, err
	}
	result.Model, result.ModelProvider = draft.Models.Draft.Name, string(draft.Models.Endpoint.Provider.Kind())
	limits := g.Limits
	maxUSD, short := planMaxUSD(draft.Rates, limits.MaxUSD)
	progress := model.OntologyGenerationProgress{Phase: model.GenerationPreparing, MaxSteps: 1, MaxUSD: maxUSD,
		MaxWallSecs: limits.MaxWallSecs, UpdatedAt: g.Now()}
	report(ctx, progress)
	request := PlanRequest{RequestID: gen.ID, Models: PlanModels{Endpoint: draft.Models.Endpoint, Plan: draft.Models.Draft},
		Limits: PlanLimits{MaxUSD: maxUSD}}
	var named map[string]model.PlanSource
	switch propose.Kind {
	case model.ProposeDraft:
		var inventory *Inventory
		if inventory, named, err = g.inventory(ctx, gen, unitCap); err != nil {
			return result, err
		}
		request.Draft = inventory
	case model.ProposeSplit:
		split, err := g.splitInput(ctx, gen)
		if err != nil {
			return result, err
		}
		request.Split = split
	default:
		return result, &drafting.Failure{Message: fmt.Sprintf("unknown proposal kind %q", propose.Kind), Permanent: true}
	}
	body, err := json.Marshal(request)
	if err != nil {
		return result, fmt.Errorf("encode plan request: %w", err)
	}
	if len(body) > MaxRequestBytes {
		return result, &drafting.Failure{Message: fmt.Sprintf("this plan's request to the ontology agent is larger than %d MiB: choose fewer tables", MaxMessageBytes>>20), Permanent: true}
	}
	spend, err := g.Pay(ctx, gen, draft.Payer)
	if err != nil {
		return result, err
	}
	defer func() { spend.Close(ctx, result.SpentUSDMicros) }()
	started := g.Now()
	progress.Phase, progress.UpdatedAt = model.GenerationWriting, started
	report(ctx, progress)
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(limits.MaxWallSecs)*time.Second+TurnTail)
	raw, err := g.Agent.Plan(callCtx, body, draft.Key)
	cancel()
	if err != nil {
		return result, planFailure(err)
	}
	result.Began = true
	planned, err := DecodePlanResult(raw)
	if err != nil {
		return result, &drafting.Failure{Message: "the ontology agent returned a plan Helix can't read", Permanent: true, Err: err}
	}
	tokens(&result, planned.Usage)
	result.Proposal = raw
	progress.Phase, progress.Steps, progress.USD = model.GenerationFinishing, 1, planned.Usage.USD
	progress.ElapsedSecs, progress.UpdatedAt = uint64(max(g.Now().Sub(started), 0)/time.Second), g.Now()
	result.Progress = &progress
	switch {
	case planned.Status == PlanFailed && planned.Failure != "":
		return result, draft.Failure(ctx, planned.Failure)
	case planned.Status == PlanFailed:
		message := "the ontology agent could not propose a plan: " + planned.Error
		if short && planned.Usage.USD == 0 {
			message += ". Choose a less expensive model for drafting in Settings › AI models, or plan over fewer sources"
		}
		return result, &drafting.Failure{Message: message, Permanent: true}
	case propose.Kind == model.ProposeSplit && planned.Partition == nil, propose.Kind == model.ProposeDraft && planned.Draft == nil:
		return result, &drafting.Failure{Message: "the ontology agent returned another kind of plan than was asked", Permanent: true}
	case propose.Kind == model.ProposeDraft:
		plan, err := draftPlanOf(gen, planned.Draft, named)
		if err != nil {
			return result, &drafting.Failure{Message: "the ontology agent returned a plan Helix can't read", Permanent: true, Err: err}
		}
		result.Plan = plan
	}
	return result, nil
}

// planFailure classifies a Plan call that failed: the agent busy at its
// turns at once (RESOURCE_EXHAUSTED) did nothing, and is retried uncounted;
// a request it refuses, or models it can't plan on, fail for good; INTERNAL
// is retried within InternalAttempts; anything else may get through on
// another attempt.
func planFailure(err error) error {
	switch status.Code(err) {
	case codes.ResourceExhausted:
		return &drafting.Failure{Message: "the ontology agent is busy; Helix will retry", Uncounted: true, Err: err}
	case codes.InvalidArgument:
		return &drafting.Failure{Message: "the ontology agent refused the request", Permanent: true, Err: err}
	case codes.FailedPrecondition:
		return &drafting.Failure{Message: "the ontology agent can't plan on these models", Permanent: true, Err: err}
	case codes.Unimplemented:
		return &drafting.Failure{Message: "the ontology agent does not propose plans", Permanent: true, Err: err}
	case codes.Internal:
		return &drafting.Failure{Message: InternalMessage("propose a plan"), Internal: true, Err: err}
	}
	return &drafting.Failure{Message: "the ontology agent is unavailable; Helix will retry", Err: err}
}

// inventory is a draft proposal's sources as a first draft of gen would
// read them, and each source's id to the plan source it is: its tables
// still synced (an API source's as that source's, structured), with their
// first columns, rows and the foreign keys among them; its table files
// still in its sets; and its live sets (an API source's set of pieces as
// that source's, extraction). Nothing left fails for good, as a draft does.
func (g *Generator) inventory(ctx context.Context, gen *model.OntologyGeneration, unitCap int) (*Inventory, map[string]model.PlanSource, error) {
	retry := func(err error) error {
		return &drafting.Failure{Message: "could not read the sources; Helix will retry", Err: err}
	}
	connectors, err := g.DB.ListConnectors(ctx, gen.WorkspaceID)
	if err != nil {
		return nil, nil, retry(fmt.Errorf("list connectors: %w", err))
	}
	byID := map[string]*model.Connector{}
	for _, c := range connectors {
		byID[c.ID] = c
	}
	rows := map[string][]*model.ConnectorTable{}
	var sent []SentTable
	named := map[string]model.PlanSource{}
	var tables []InventoryTable
	for _, t := range gen.Input.Tables {
		c, ok := byID[t.ConnectorID]
		if !ok {
			continue
		}
		if _, read := rows[c.ID]; !read {
			if rows[c.ID], err = g.DB.ListConnectorTables(ctx, gen.WorkspaceID, c.ID); err != nil {
				return nil, nil, retry(fmt.Errorf("list connector %s tables: %w", c.ID, err))
			}
		}
		i := slices.IndexFunc(rows[c.ID], func(r *model.ConnectorTable) bool { return r.TableName == t.Table })
		id := TableSourceID(c.ID, t.Table)
		if _, twice := named[id]; i < 0 || twice {
			continue
		}
		row := rows[c.ID][i]
		var columns []struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(row.Columns, &columns) // a table with no columns stored names none
		names := make([]string, 0, min(len(columns), maxInventoryColumns))
		for _, col := range columns[:min(len(columns), maxInventoryColumns)] {
			names = append(names, col.Name)
		}
		count := row.RowCount
		tables = append(tables, InventoryTable{ID: id, Name: TableDisplayName(c.Name, t.Table), Columns: names, Rows: &count})
		sent = append(sent, SentTable{ConnectorID: c.ID, Row: row})
		if model.TakesPieces(c.Kind) {
			named[id] = model.PlanEventSource{ConnectorID: c.ID, Mode: model.PlanEventStructured}
		} else {
			named[id] = model.PlanTable{ConnectorID: c.ID, Table: t.Table}
		}
	}
	for _, edge := range ForeignKeyEdges(connectors, sent) {
		i := slices.IndexFunc(tables, func(t InventoryTable) bool { return t.ID == edge.From })
		if i < 0 {
			continue // every edge is from a table sent: never
		}
		tables[i].ForeignKeys = append(tables[i].ForeignKeys, InventoryKey{To: edge.To, Columns: edge.Columns})
	}
	sources := make([]InventorySource, 0, len(tables)+len(gen.Input.Documents)+len(gen.Input.DocumentSetIDs))
	for _, t := range tables {
		sources = append(sources, t)
	}
	files, _, err := ResolveDocumentTables(ctx, g.DB, gen.WorkspaceID, gen.Input.Documents, gen.Input.DocumentSetIDs)
	if err != nil {
		return nil, nil, retry(err)
	}
	for _, f := range files {
		sources = append(sources, InventoryFile{ID: f.Document.ID, Name: f.DisplayName()})
		named[f.Document.ID] = model.PlanFile{DocumentID: f.Document.ID}
	}
	for _, setID := range gen.Input.DocumentSetIDs {
		set, err := g.DB.GetFoundryDocumentSet(ctx, gen.WorkspaceID, setID)
		if errors.Is(err, foundrystore.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, retry(fmt.Errorf("get document set %s: %w", setID, err))
		}
		sources = append(sources, InventorySet{ID: set.ID, Name: set.DisplayName(), Documents: int64(set.Documents)})
		if owner := set.Owner; owner != nil && model.TakesPieces(owner.ConnectorKind) {
			named[set.ID] = model.PlanEventSource{ConnectorID: owner.ConnectorID, Mode: model.PlanEventExtraction}
		} else {
			named[set.ID] = model.PlanSet{SetID: set.ID}
		}
	}
	switch {
	case len(sources) == 0:
		return nil, nil, &drafting.Failure{Permanent: true,
			Message: "nothing to plan from is left: the tables, files and documents chosen were deleted or moved; choose others and try again"}
	case len(sources) > maxInventorySources:
		return nil, nil, &drafting.Failure{Permanent: true, Message: fmt.Sprintf("a plan reads at most %d sources: choose fewer", maxInventorySources)}
	}
	goal := ""
	if gen.Goal != nil {
		goal = *gen.Goal
	}
	return &Inventory{Goal: goal, UnitCap: unitCap, Sources: sources}, named, nil
}

// splitInput is a split proposal's version, Propose.VersionID, as its two
// files. A version that is gone or isn't an agent draft fails for good.
func (g *Generator) splitInput(ctx context.Context, gen *model.OntologyGeneration) (*SplitInput, error) {
	v, err := g.DB.GetOntologyVersion(ctx, gen.OntologyID, gen.Input.Propose.VersionID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, &drafting.Failure{Message: "the version to split was deleted", Permanent: true, Err: err}
	case err != nil:
		return nil, &drafting.Failure{Message: "could not read the version to split; Helix will retry", Err: err}
	case v.Format != model.OntologyFormatAgentBundle:
		return nil, &drafting.Failure{Message: "only an ontology agent draft can be split", Permanent: true}
	}
	var def Definition
	if err := json.Unmarshal(v.Definition, &def); err != nil {
		return nil, &drafting.Failure{Message: "the version to split doesn't read", Permanent: true, Err: err}
	}
	return &SplitInput{OntologyTOML: def.OntologyTOML, MappingsTOML: def.MappingsTOML}, nil
}

// draftPlanOf is the plan a draft proposal proposes, from the agent's
// fitted draft: each subgraph an entry drafting a new subgraph, its
// sources as Foundry names them (named, the inventory's), the sources left
// out with why. A source the inventory didn't hold is an error: the fit
// drops those, so the result isn't the agent's.
func draftPlanOf(gen *model.OntologyGeneration, proposed *ProposedDraft, named map[string]model.PlanSource) (*model.DraftPlan, error) {
	ref := func(id string) (model.PlanSourceRef, error) {
		source, ok := named[id]
		if !ok {
			return model.PlanSourceRef{}, fmt.Errorf("the plan names source %q, which wasn't sent", id)
		}
		return model.PlanSourceRef{Source: source}, nil
	}
	plan := &model.DraftPlan{Entries: []model.PlanEntry{}, LeftOut: []model.PlanLeftOut{}}
	if gen.Goal != nil {
		plan.Goal = *gen.Goal
	}
	for _, s := range proposed.Subgraphs {
		entry := model.PlanEntry{Name: s.Name, Description: s.Description, Uses: nonNil(s.Uses), Mode: model.PlanEntryDraft}
		for _, id := range s.Sources {
			r, err := ref(id)
			if err != nil {
				return nil, err
			}
			entry.Sources = append(entry.Sources, r)
		}
		plan.Entries = append(plan.Entries, entry)
	}
	for _, l := range proposed.LeftOut {
		r, err := ref(l.Source)
		if err != nil {
			return nil, err
		}
		plan.LeftOut = append(plan.LeftOut, model.PlanLeftOut{Source: r, Reason: l.Reason})
	}
	return plan, nil
}
