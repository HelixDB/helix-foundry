package draftplan

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/onboarding/sample"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// fakeStore is a workspace's connectors, tables, sets and documents, and an
// ontology's generations, in memory; each failure is set by name.
type fakeStore struct {
	connectors []*model.Connector
	// deleted are the names of connectors deleted since, by id.
	deleted map[string]string
	tables  map[string][]*model.ConnectorTable
	sets    []*model.FoundryDocumentSet
	docs    map[string]*model.FoundryDocument
	text    map[string]int // a set's documents read as text
	gens    map[string]*model.OntologyGeneration
	// fail is the error of each method by name, and of ListConnectorTables
	// by "tables:<connector>"; docsCalls counts ListFoundryDocumentsByID,
	// which failDocsAt fails at that call (from 1).
	fail       map[string]error
	docsCalls  int
	failDocsAt int
}

func (f *fakeStore) ListConnectors(context.Context, string) ([]*model.Connector, error) {
	return f.connectors, f.fail["ListConnectors"]
}

func (f *fakeStore) GetConnectorName(_ context.Context, _, id string) (string, error) {
	if err := f.fail["GetConnectorName"]; err != nil {
		return "", err
	}
	if i := slices.IndexFunc(f.connectors, func(c *model.Connector) bool { return c.ID == id }); i >= 0 {
		return f.connectors[i].Name, nil
	}
	name, ok := f.deleted[id]
	if !ok {
		return "", store.ErrNotFound
	}
	return name, nil
}

func (f *fakeStore) ListConnectorTables(_ context.Context, _, connectorID string) ([]*model.ConnectorTable, error) {
	return f.tables[connectorID], f.fail["tables:"+connectorID]
}

func (f *fakeStore) ListFoundryDocumentSets(context.Context, string) ([]*model.FoundryDocumentSet, error) {
	return f.sets, f.fail["ListFoundryDocumentSets"]
}

func (f *fakeStore) ListFoundryDocumentsByID(_ context.Context, _ string, ids []string) (map[string]*model.FoundryDocument, error) {
	f.docsCalls++
	if f.docsCalls == f.failDocsAt {
		return nil, errors.New("documents down")
	}
	out := map[string]*model.FoundryDocument{}
	for _, docID := range ids {
		if d, ok := f.docs[docID]; ok {
			out[docID] = d
		}
	}
	return out, nil
}

func (f *fakeStore) CountReadableFoundryTextDocuments(_ context.Context, _ string, setIDs []string) (int, error) {
	n := 0
	for _, setID := range setIDs {
		n += f.text[setID]
	}
	return n, f.fail["CountReadableFoundryTextDocuments"]
}

func (f *fakeStore) GetOntologyGeneration(_ context.Context, _, genID string) (*model.OntologyGeneration, error) {
	if err := f.fail["GetOntologyGeneration"]; err != nil {
		return nil, err
	}
	gen, ok := f.gens[genID]
	if !ok {
		return nil, store.ErrNotFound
	}
	return gen, nil
}

// fakeAI answers Usable with err.
type fakeAI struct{ err error }

func (a fakeAI) Usable(context.Context, string) error { return a.err }

func columns(names ...string) json.RawMessage {
	var out []connector.Column
	for _, n := range names {
		out = append(out, connector.Column{Name: n, Type: "text"})
	}
	raw, _ := json.Marshal(out)
	return raw
}

func fks(keys ...connector.ForeignKey) json.RawMessage {
	raw, _ := json.Marshal(keys)
	return raw
}

func src(connectorID, table string) string { return engine.TableSourceID(connectorID, table) }

const shopConfig = `{"host":"db.example","port":5432,"database":"shop","user":"reader","schema":"public"}`

// fixture is a workspace whose ontology is split into core (exporting
// Account) and sales (using core), at version 2, which generation gen_head
// drafted from the shop database's accounts and orders and the file
// old.csv, and whose plan redrafts sales.
type fixture struct {
	store *fakeStore
	deps  Deps
	plan  *model.OntologyPlan
	head  *model.OntologyVersion
}

func headDefinition(ontologyTOML, mappingsTOML string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{
		"format": "agent_bundle", "status": "done", "ontology_toml": ontologyTOML, "mappings_toml": mappingsTOML,
		"draft": map[string]any{"draft": map[string]any{
			"items":    map[string]any{"type.Account": map[string]any{"toml": "[types.Account]\nsubgraph = \"core\"", "status": "approved"}},
			"left_out": []any{},
		}},
	})
	return raw
}

var headOntology = `version = "draft"

[subgraphs.core]
description = "Accounts."
exports = ["Account", 7]

[subgraphs.sales]
description = "Orders."
uses = ["core"]

[types.Account]
subgraph = "core"
`

func headMappings() string {
	return fmt.Sprintf(`version = "draft"
ontology = "draft"

[mappings.accounts]
source = %q
[mappings.accounts.bind.account]
type = "Account"
missing = "create"

[mappings.old_accounts]
source = "doc_old"
[mappings.old_accounts.bind.account]
type = "Account"
missing = "create"

[mappings.gone]
source = %q
[mappings.gone.bind.account]
type = "Account"
missing = "create"

[mappings.dropped]
source = %q
[mappings.dropped.bind.account]
type = "Account"
missing = "create"

[mappings.orders]
source = %q
[mappings.orders.bind.account]
type = "Account"
missing = "report"
[mappings.orders.bind.order]
type = "Order"
missing = "create"

[mappings.order_lines]
parent = "orders"
[mappings.order_lines.bind.line]
type = "Line"
missing = "create"

[mappings.loop_a]
parent = "loop_b"
[mappings.loop_a.bind.account]
type = "Account"
missing = "create"

[mappings.loop_b]
parent = "loop_a"
`, src("conn_shop", "accounts"), src("conn_gone", "x"), src("conn_shop", "dropped"), src("conn_shop", "orders"))
}

func newFixture() *fixture {
	read := &model.FoundryFileRead{Status: model.FoundryFileReadSucceeded}
	driver := "user_driver"
	f := &fakeStore{
		connectors: []*model.Connector{
			{ID: "conn_shop", WorkspaceID: "ws_1", Kind: "postgres", Name: "Shop", Config: json.RawMessage(shopConfig)},
			{ID: "conn_events", WorkspaceID: "ws_1", Kind: model.ConnectorKindEvents, Name: "Signals", Config: json.RawMessage(`{"text_field":"body"}`)},
			{ID: "conn_sample", WorkspaceID: "ws_1", Kind: "postgres", Name: "Acme Corp",
				Config: json.RawMessage(fmt.Sprintf(`{"host":"acme-db","database":%q,"user":%q}`, sample.DatabaseName, sample.DatabaseUser))},
		},
		tables: map[string][]*model.ConnectorTable{
			"conn_shop": {
				{TableName: "accounts", SyncID: "sync_2", Columns: columns("id", "name")},
				{TableName: "orders", SyncID: "sync_2", Columns: columns("id", "customer_id"),
					ForeignKeys: fks(connector.ForeignKey{Constraint: "orders_customer_id_fkey", Column: "customer_id", ReferencedTable: "accounts", ReferencedColumn: "id"})},
				{TableName: "tickets", SyncID: "sync_2", Columns: columns("id")},
			},
			"conn_events": {{TableName: "events", SyncID: "sync_e", RowCount: 3}},
			"conn_sample": {{TableName: "accounts", SyncID: "sync_s"}},
		},
		sets: []*model.FoundryDocumentSet{
			{ID: "set_general", Name: "General", Documents: 2},
			{ID: "set_notes", Name: "Notes", Documents: 1},
			{ID: "set_pieces", Name: "Pieces", Documents: 2,
				Owner: &model.FoundryDocumentSetOwner{ConnectorID: "conn_events", ConnectorKind: model.ConnectorKindEvents, Stream: connector.EventsStream}},
			{ID: "set_sample", Name: sample.SetName, Documents: 9},
			{ID: "set_files", Name: "Files"},
			{ID: "set_empty", Name: "Empty"},
		},
		docs: map[string]*model.FoundryDocument{
			"doc_new":     {ID: "doc_new", SetID: "set_files", Name: "new.csv", MediaType: model.FoundryMediaCSV, Status: model.FoundryDocumentUploaded, Read: read},
			"doc_old":     {ID: "doc_old", SetID: "set_files", Name: "old.csv", MediaType: model.FoundryMediaCSV, Status: model.FoundryDocumentUploaded, Read: read},
			"doc_unread":  {ID: "doc_unread", SetID: "set_files", Name: "slow.csv", MediaType: model.FoundryMediaCSV, Status: model.FoundryDocumentUploaded},
			"doc_deleted": {ID: "doc_deleted", SetID: "set_files", Name: "gone.csv", MediaType: model.FoundryMediaCSV, Status: model.FoundryDocumentUploaded, DeletedAt: &time.Time{}},
		},
		text: map[string]int{"set_general": 2, "set_notes": 1, "set_pieces": 2, "set_sample": 9},
		gens: map[string]*model.OntologyGeneration{"gen_head": {ID: "gen_head", Input: model.OntologyGenerationInput{
			Tables: []model.OntologyGenerationTable{
				{ConnectorID: "conn_shop", Table: "accounts", SyncID: "sync_1"},
				{ConnectorID: "conn_shop", Table: "orders", SyncID: "sync_1"},
				{ConnectorID: "conn_gone", Table: "x", SyncID: "sync_1"},
				{ConnectorID: "conn_shop", Table: "dropped", SyncID: "sync_1"},
			},
			DocumentSetIDs: []string{"set_general"},
			Documents:      []model.OntologyGenerationDocument{{ID: "doc_old", SetID: "set_files"}},
		}}},
		fail: map[string]error{},
	}
	genID := "gen_head"
	scope := []string{"set_general", "set_notes"}
	return &fixture{
		store: f,
		deps:  Deps{Store: f, AI: fakeAI{}, MaxTables: 200, MaxDocumentSets: 20},
		plan: &model.OntologyPlan{ID: "plan_1", WorkspaceID: "ws_1", OntologyID: "ont_1", DriverUserID: &driver, CreatedByUserID: "user_maker",
			Plan: model.DraftPlan{Goal: "Know what each customer ordered.", Entries: []model.PlanEntry{
				{Name: "sales", Description: "Orders.", Uses: []string{"core"}, Mode: model.PlanEntryRedraft, Sources: []model.PlanSourceRef{
					{Source: model.PlanTable{ConnectorID: "conn_shop", Table: "orders"}},
					{Source: model.PlanSet{SetID: "set_general"}},
					{Source: model.PlanFile{DocumentID: "doc_new"}},
				}},
				{Name: "support", Description: "Tickets.", Uses: []string{"sales"}, Mode: model.PlanEntryDraft,
					Sources: []model.PlanSourceRef{{Source: model.PlanTable{ConnectorID: "conn_shop", Table: "tickets"}}}},
				{Name: "billing", Description: "Invoices.", Uses: []string{"core"}, Mode: model.PlanEntryDraft,
					Sources: []model.PlanSourceRef{{Source: model.PlanSet{SetID: "set_notes"}}}},
			}}},
		head: &model.OntologyVersion{ID: "ver_2", Version: 2, Format: model.OntologyFormatAgentBundle, GenerationID: &genID,
			DocumentSetIDs: &scope, Definition: headDefinition(headOntology, headMappings())},
	}
}

func (fx *fixture) run(entry int, mode model.PlanStepMode) (*model.OntologyGeneration, *Refusal, error) {
	return StepInput(context.Background(), fx.deps, fx.plan, Enqueue{Entry: entry, Mode: mode}, fx.head)
}

// sources sets entry's sources.
func (fx *fixture) sources(entry int, sources ...model.PlanSource) {
	fx.plan.Plan.Entries[entry].Sources = nil
	for _, s := range sources {
		fx.plan.Plan.Entries[entry].Sources = append(fx.plan.Plan.Entries[entry].Sources, model.PlanSourceRef{Source: s})
	}
}

func TestStepInputRedraft(t *testing.T) {
	// Step 2 over the head reads the head generation's tables, sets and
	// files with its own (sets in the workspace's order, deleted ones left
	// out), and the scope holds only its own sources and the interface.
	fx := newFixture()
	gen, refusal, err := StepInput(context.Background(), fx.deps, fx.plan, Enqueue{Entry: 0, Mode: model.PlanStepRedraft, Counted: true}, fx.head)
	if err != nil || refusal != nil {
		t.Fatalf("StepInput = (%v, %v)", refusal, err)
	}
	orders, accounts := src("conn_shop", "orders"), src("conn_shop", "accounts")
	constraint := "orders_customer_id_fkey"
	want := model.OntologyGenerationInput{
		Tables: []model.OntologyGenerationTable{
			{ConnectorID: "conn_shop", Table: "accounts", SyncID: "sync_1"},
			{ConnectorID: "conn_shop", Table: "orders", SyncID: "sync_1"},
			{ConnectorID: "conn_gone", Table: "x", SyncID: "sync_1"},
			{ConnectorID: "conn_shop", Table: "dropped", SyncID: "sync_1"},
		},
		DocumentSetIDs: []string{"set_general", "set_notes", "set_files"},
		Documents:      []model.OntologyGenerationDocument{{ID: "doc_old", SetID: "set_files"}, {ID: "doc_new", SetID: "set_files"}},
		BaseVersionID:  "ver_2",
		Plan:           &model.OntologyPlanStep{PlanID: "plan_1", Entry: 0, Mode: model.PlanStepRedraft, Counted: true},
		Scope: &model.OntologyScope{
			Subgraph: "sales", Description: "Orders.", Uses: []string{"core"},
			Sources:    slices.Sorted(slices.Values([]string{orders, "set_general", "doc_new"})),
			Interface:  slices.Sorted(slices.Values([]string{accounts, "doc_old"})),
			Bridges:    []model.OntologyScopeBridge{{From: orders, To: accounts, Columns: [][2]string{{"customer_id", "id"}}, Constraint: &constraint}},
			Dependents: []model.OntologyScopeDependent{{Name: "support", Description: "Tickets."}},
		},
	}
	if !reflect.DeepEqual(gen.Input, want) {
		got, _ := json.MarshalIndent(gen.Input, "", " ")
		t.Fatalf("Input = %s", got)
	}
	if gen.ID == "" || gen.WorkspaceID != "ws_1" || gen.OntologyID != "ont_1" || *gen.Title != "Redraft sales" ||
		*gen.Goal != "Know what each customer ordered." || *gen.RequestedByUserID != "user_driver" {
		t.Fatalf("generation = %+v", gen)
	}
	// A description with spaces around it (a plan stored before they were
	// trimmed) is the subgraph's: sent trimmed, as the engine keeps it.
	spaced := newFixture()
	spaced.plan.Plan.Entries[0].Description = " Orders. \n"
	spaced.plan.Plan.Entries[1].Description = "Tickets.  "
	again, refusal, err := StepInput(context.Background(), spaced.deps, spaced.plan, Enqueue{Entry: 0, Mode: model.PlanStepRedraft}, spaced.head)
	if err != nil || refusal != nil || again.Input.Scope.Description != "Orders." ||
		!reflect.DeepEqual(again.Input.Scope.Dependents, []model.OntologyScopeDependent{{Name: "support", Description: "Tickets."}}) {
		t.Fatalf("spaced: StepInput = (%+v, %+v, %v)", again.Input.Scope, refusal, err)
	}
	// The scope's JSON is the engine's, its lists never null.
	raw, _ := json.Marshal(gen.Input.Scope)
	for _, key := range []string{`"uses":["core"]`, `"interface":[`, `"bridges":[{`, `"constraint":"orders_customer_id_fkey"`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("scope JSON %s lacks %s", raw, key)
		}
	}
}

func TestStepInputDraftWithoutHead(t *testing.T) {
	// A plan's first step over an ontology with no version reads its own
	// sources only, with no base, interface, bridge or dependent, and a
	// plan without a goal or a driver titles it and names its maker.
	fx := newFixture()
	fx.plan.DriverUserID, fx.plan.Plan.Goal = nil, ""
	fx.plan.Plan.Entries = []model.PlanEntry{{Name: "core", Description: "Accounts.", Mode: model.PlanEntryDraft,
		Sources: []model.PlanSourceRef{{Source: model.PlanTable{ConnectorID: "conn_shop", Table: "accounts"}}}}}
	fx.head = nil
	gen, refusal, err := fx.run(0, model.PlanStepDraft)
	if err != nil || refusal != nil {
		t.Fatalf("StepInput = (%v, %v)", refusal, err)
	}
	scope := gen.Input.Scope
	if gen.Input.BaseVersionID != "" || len(gen.Input.Tables) != 1 || gen.Input.DocumentSetIDs != nil || gen.Input.Documents != nil ||
		!reflect.DeepEqual(scope.Sources, []string{src("conn_shop", "accounts")}) ||
		scope.Uses == nil || len(scope.Uses) != 0 || scope.Interface == nil || len(scope.Interface) != 0 ||
		scope.Bridges == nil || len(scope.Bridges) != 0 || scope.Dependents == nil || len(scope.Dependents) != 0 {
		t.Fatalf("Input = %+v, scope = %+v", gen.Input, scope)
	}
	if *gen.Title != "Draft core" || gen.Goal != nil || *gen.RequestedByUserID != "user_maker" {
		t.Fatalf("generation = %+v", gen)
	}
}

func TestStepInputSources(t *testing.T) {
	// Each kind of own source resolves as GenerateOntology resolves it: an
	// API source's table or its set of pieces, a set, a read table file.
	t.Run("API sources and sets", func(t *testing.T) {
		fx := newFixture()
		fx.sources(1, model.PlanEventSource{ConnectorID: "conn_events", Mode: model.PlanEventStructured})
		fx.sources(2, model.PlanEventSource{ConnectorID: "conn_events", Mode: model.PlanEventExtraction}, model.PlanSet{SetID: "set_notes"})
		structured, refusal, err := fx.run(1, model.PlanStepDraft)
		if err != nil || refusal != nil {
			t.Fatalf("structured = (%v, %v)", refusal, err)
		}
		events := src("conn_events", "events")
		if !reflect.DeepEqual(structured.Input.Scope.Sources, []string{events}) ||
			!slices.Contains(structured.Input.Tables, model.OntologyGenerationTable{ConnectorID: "conn_events", Table: "events", SyncID: "sync_e"}) {
			t.Fatalf("structured = %+v", structured.Input)
		}
		// support uses sales, which the head declares without exports: no interface.
		if len(structured.Input.Scope.Interface) != 0 {
			t.Fatalf("interface = %v", structured.Input.Scope.Interface)
		}
		extraction, refusal, err := fx.run(2, model.PlanStepDraft)
		if err != nil || refusal != nil {
			t.Fatalf("extraction = (%v, %v)", refusal, err)
		}
		if !reflect.DeepEqual(extraction.Input.Scope.Sources, []string{"set_notes", "set_pieces"}) ||
			!reflect.DeepEqual(extraction.Input.DocumentSetIDs, []string{"set_general", "set_notes", "set_pieces", "set_files"}) {
			t.Fatalf("extraction = %+v", extraction.Input)
		}
		// billing uses core and looks nothing up: every creator of Account
		// that still resolves, with nothing to rank them by but their ids.
		if want := slices.Sorted(slices.Values([]string{src("conn_shop", "accounts"), "doc_old"})); !reflect.DeepEqual(extraction.Input.Scope.Interface, want) ||
			len(extraction.Input.Scope.Bridges) != 0 {
			t.Fatalf("interface = %v, bridges = %v", extraction.Input.Scope.Interface, extraction.Input.Scope.Bridges)
		}
	})
	t.Run("the sample's data where the head reads it", func(t *testing.T) {
		fx := newFixture()
		gen := fx.store.gens["gen_head"]
		gen.Input.Tables = append(gen.Input.Tables, model.OntologyGenerationTable{ConnectorID: "conn_sample", Table: "accounts"})
		*fx.head.DocumentSetIDs = append(*fx.head.DocumentSetIDs, "set_sample")
		fx.sources(2, model.PlanTable{ConnectorID: "conn_sample", Table: "accounts"}, model.PlanSet{SetID: "set_sample"})
		if _, refusal, err := fx.run(2, model.PlanStepDraft); err != nil || refusal != nil {
			t.Fatalf("StepInput = (%v, %v)", refusal, err)
		}
	})
	t.Run("sets alone, with text to read", func(t *testing.T) {
		fx := newFixture()
		fx.sources(2, model.PlanSet{SetID: "set_notes"})
		if _, refusal, err := fx.run(2, model.PlanStepDraft); err != nil || refusal != nil {
			t.Fatalf("StepInput = (%v, %v)", refusal, err)
		}
	})
}

func TestStepInputInterfaceRanking(t *testing.T) {
	// More than 20 creators of exported types: those an own mapping looks up
	// and bridges to, then those it looks up, then those it bridges to, then
	// the rest by id; bridges go either way, and only to the interface kept.
	fx := newFixture()
	var ontology, mappings strings.Builder
	ontology.WriteString("version = \"draft\"\n[subgraphs.wide]\ndescription = \"Many.\"\nexports = [")
	mappings.WriteString("version = \"draft\"\nontology = \"draft\"\n")
	var rows []*model.ConnectorTable
	var base []model.OntologyGenerationTable
	for i := range 25 {
		name := fmt.Sprintf("t%02d", i)
		fmt.Fprintf(&ontology, "%q,", fmt.Sprintf("T%02d", i))
		fmt.Fprintf(&mappings, "[mappings.m%02d]\nsource = %q\n[mappings.m%02d.bind.x]\ntype = \"T%02d\"\nmissing = \"create\"\n", i, src("conn_shop", name), i, i)
		row := &model.ConnectorTable{TableName: name, Columns: columns("id", "own_id")}
		switch i {
		case 0: // t00 references t01: no bridge, neither end the entry's own
			row.ForeignKeys = fks(connector.ForeignKey{Column: "own_id", ReferencedTable: "t01", ReferencedColumn: "id"})
		case 24: // t24 references the own table: a bridge the other way
			row.ForeignKeys = fks(connector.ForeignKey{Column: "own_id", ReferencedTable: "own", ReferencedColumn: "id"})
		}
		rows = append(rows, row)
		base = append(base, model.OntologyGenerationTable{ConnectorID: "conn_shop", Table: name})
	}
	ontology.WriteString("]\n[subgraphs.mine]\ndescription = \"Mine.\"\nuses = [\"wide\"]\n")
	// The own table looks up T00, T01 and T22, and references t22 and t23.
	own := src("conn_shop", "own")
	fmt.Fprintf(&mappings, "[mappings.own]\nsource = %q\n", own)
	for _, typ := range []string{"T00", "T01", "T22"} {
		fmt.Fprintf(&mappings, "[mappings.own.bind.%s]\ntype = %q\nmissing = \"report\"\n", strings.ToLower(typ), typ)
	}
	rows = append(rows, &model.ConnectorTable{TableName: "own", Columns: columns("id", "t22_id", "t23_id"), ForeignKeys: fks(
		connector.ForeignKey{Column: "t22_id", ReferencedTable: "t22", ReferencedColumn: "id"},
		connector.ForeignKey{Column: "t23_id", ReferencedTable: "t23", ReferencedColumn: "id"},
	)})
	fx.store.tables["conn_shop"] = rows
	fx.store.gens["gen_head"].Input.Tables = base
	fx.store.gens["gen_head"].Input.Documents = nil
	fx.head.Definition = headDefinition(ontology.String(), mappings.String())
	fx.plan.Plan.Entries = []model.PlanEntry{{Name: "mine", Description: "Mine.", Uses: []string{"wide"}, Mode: model.PlanEntryRedraft,
		Sources: []model.PlanSourceRef{{Source: model.PlanTable{ConnectorID: "conn_shop", Table: "own"}}}}}
	gen, refusal, err := fx.run(0, model.PlanStepRedraft)
	if err != nil || refusal != nil {
		t.Fatalf("StepInput = (%v, %v)", refusal, err)
	}
	t22, t23, t24 := src("conn_shop", "t22"), src("conn_shop", "t23"), src("conn_shop", "t24")
	first := []string{t22, src("conn_shop", "t00"), src("conn_shop", "t01"), t23, t24}
	var rest []string
	for i := 2; i < 22; i++ {
		rest = append(rest, src("conn_shop", fmt.Sprintf("t%02d", i)))
	}
	slices.Sort(rest)
	want := slices.Sorted(slices.Values(append(first, rest[:15]...)))
	if !reflect.DeepEqual(gen.Input.Scope.Interface, want) {
		t.Fatalf("interface = %v, want %v", gen.Input.Scope.Interface, want)
	}
	bridges := gen.Input.Scope.Bridges
	if len(bridges) != 3 || bridges[0].Constraint != nil ||
		!slices.ContainsFunc(bridges, func(b model.OntologyScopeBridge) bool { return b.From == own && b.To == t22 }) ||
		!slices.ContainsFunc(bridges, func(b model.OntologyScopeBridge) bool { return b.From == t24 && b.To == own }) {
		t.Fatalf("bridges = %+v", bridges)
	}
	// The 20 interface tables join the input beside the head's.
	if len(gen.Input.Tables) != 26 {
		t.Fatalf("tables = %d", len(gen.Input.Tables))
	}
}

func TestStepInputBridgeToDroppedCandidate(t *testing.T) {
	// An own table referencing a creator of an exported type that the 20
	// kept leave out bridges to nothing.
	fx := newFixture()
	var ontology, mappings strings.Builder
	ontology.WriteString("version = \"draft\"\n[subgraphs.wide]\ndescription = \"Many.\"\nexports = [")
	mappings.WriteString("version = \"draft\"\nontology = \"draft\"\n")
	var rows []*model.ConnectorTable
	var base []model.OntologyGenerationTable
	for i := range 22 {
		name := fmt.Sprintf("t%02d", i)
		fmt.Fprintf(&ontology, "%q,", fmt.Sprintf("T%02d", i))
		fmt.Fprintf(&mappings, "[mappings.m%02d]\nsource = %q\n[mappings.m%02d.bind.x]\ntype = \"T%02d\"\nmissing = \"create\"\n", i, src("conn_shop", name), i, i)
		rows = append(rows, &model.ConnectorTable{TableName: name, Columns: columns("id")})
		base = append(base, model.OntologyGenerationTable{ConnectorID: "conn_shop", Table: name})
	}
	ontology.WriteString("]\n[subgraphs.mine]\ndescription = \"Mine.\"\nuses = [\"wide\"]\n")
	// The own table looks up T00 to T19 and references the largest id of t20 and t21.
	own := src("conn_shop", "own")
	fmt.Fprintf(&mappings, "[mappings.own]\nsource = %q\n", own)
	for i := range 20 {
		fmt.Fprintf(&mappings, "[mappings.own.bind.b%02d]\ntype = \"T%02d\"\nmissing = \"report\"\n", i, i)
	}
	left := max(src("conn_shop", "t20"), src("conn_shop", "t21"))
	leftTable := map[string]string{src("conn_shop", "t20"): "t20", src("conn_shop", "t21"): "t21"}[left]
	rows = append(rows, &model.ConnectorTable{TableName: "own", Columns: columns("id", "ref"),
		ForeignKeys: fks(connector.ForeignKey{Constraint: "own_ref", Column: "ref", ReferencedTable: leftTable, ReferencedColumn: "id"})})
	fx.store.tables["conn_shop"] = rows
	fx.store.gens["gen_head"].Input.Tables = base
	fx.store.gens["gen_head"].Input.Documents = nil
	fx.head.Definition = headDefinition(ontology.String(), mappings.String())
	fx.plan.Plan.Entries = []model.PlanEntry{{Name: "mine", Description: "Mine.", Uses: []string{"wide"}, Mode: model.PlanEntryRedraft,
		Sources: []model.PlanSourceRef{{Source: model.PlanTable{ConnectorID: "conn_shop", Table: "own"}}}}}
	gen, refusal, err := fx.run(0, model.PlanStepRedraft)
	if err != nil || refusal != nil {
		t.Fatalf("StepInput = (%v, %v)", refusal, err)
	}
	// 20 looked up, one bridged: the bridged one ranks after them all and is cut.
	if len(gen.Input.Scope.Interface) != 20 || slices.Contains(gen.Input.Scope.Interface, left) || len(gen.Input.Scope.Bridges) != 0 {
		t.Fatalf("interface = %v, bridges = %+v", gen.Input.Scope.Interface, gen.Input.Scope.Bridges)
	}
}

func TestStepInputInterfaceLookups(t *testing.T) {
	// core exports Customer and Employee; employees looks Department up in
	// departments, which creates a type core doesn't export. The interface
	// sends departments with employees, else the engine reads employees as a
	// mapping that no longer fits the sources sent; a lookup target that no
	// longer resolves takes its referrer out of the interface.
	ontology := `version = "draft"

[subgraphs.core]
description = "Shared."
exports = ["Customer", "Employee"]

[subgraphs.sales]
description = "Orders."
uses = ["core"]
`
	mappings := fmt.Sprintf(`version = "draft"
ontology = "draft"

[mappings.customers]
source = %q
[mappings.customers.bind.customer]
type = "Customer"
missing = "create"

[mappings.employees]
source = %q
[mappings.employees.bind.department]
type = "Department"
lookup = { mapping = "departments", on = { id = "department_id" } }
missing = "report"
[mappings.employees.bind.employee]
type = "Employee"
missing = "create"

[mappings.departments]
source = %q
[mappings.departments.bind.department]
type = "Department"
missing = "create"

[mappings.orders]
source = %q
[mappings.orders.bind.customer]
type = "Customer"
lookup = { mapping = "customers", on = { id = "customer_id" } }
missing = "report"
[mappings.orders.bind.order]
type = "Order"
missing = "create"
`, src("conn_shop", "customers"), src("conn_shop", "employees"), src("conn_shop", "departments"), src("conn_shop", "orders"))
	setup := func(tables ...string) *fixture {
		fx := newFixture()
		var rows []*model.ConnectorTable
		var base []model.OntologyGenerationTable
		for _, name := range tables {
			rows = append(rows, &model.ConnectorTable{TableName: name, Columns: columns("id")})
			base = append(base, model.OntologyGenerationTable{ConnectorID: "conn_shop", Table: name})
		}
		fx.store.tables["conn_shop"] = rows
		fx.store.gens["gen_head"].Input.Tables = base
		fx.store.gens["gen_head"].Input.Documents = nil
		fx.head.Definition = headDefinition(ontology, mappings)
		fx.plan.Plan.Entries = []model.PlanEntry{{Name: "sales", Description: "Orders.", Uses: []string{"core"}, Mode: model.PlanEntryRedraft,
			Sources: []model.PlanSourceRef{{Source: model.PlanTable{ConnectorID: "conn_shop", Table: "orders"}}}}}
		return fx
	}
	for name, tc := range map[string]struct {
		tables []string
		want   []string
	}{
		"its lookup target comes with it": {
			tables: []string{"customers", "employees", "departments", "orders"},
			want:   []string{src("conn_shop", "customers"), src("conn_shop", "employees"), src("conn_shop", "departments")},
		},
		"without its lookup target it stays out": {
			tables: []string{"customers", "employees", "orders"},
			want:   []string{src("conn_shop", "customers")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			gen, refusal, err := setup(tc.tables...).run(0, model.PlanStepRedraft)
			if err != nil || refusal != nil {
				t.Fatalf("StepInput = (%v, %v)", refusal, err)
			}
			if want := slices.Sorted(slices.Values(tc.want)); !reflect.DeepEqual(gen.Input.Scope.Interface, want) {
				t.Fatalf("interface = %v, want %v", gen.Input.Scope.Interface, want)
			}
		})
	}
}

func TestWithLookups(t *testing.T) {
	// a looks up b, b looks up c, d looks up the own source: dropping c
	// strands b, then a; d stays.
	head := headFiles{mappings: []headMapping{
		{source: "a", lookups: []string{"b"}},
		{source: "b", lookups: []string{"c", "b"}},
		{source: "d", lookups: []string{"own"}},
	}}
	if got := withLookups(head, []string{"a", "b", "d"}, []string{"own"}); !reflect.DeepEqual(got, []string{"d"}) {
		t.Fatalf("withLookups = %v, want [d]", got)
	}
	if got := withLookups(head, []string{"a", "b", "c", "d"}, []string{"own"}); !reflect.DeepEqual(got, []string{"a", "b", "c", "d"}) {
		t.Fatalf("withLookups = %v, want all", got)
	}
}

func TestStepInputRefusals(t *testing.T) {
	// Each refusal holds the plan with the reason and words to show, and
	// queues nothing.
	tooBig := strings.Repeat("x", 3<<20)
	for name, tc := range map[string]struct {
		change func(*fixture)
		entry  int
		mode   model.PlanStepMode
		reason model.HoldReason
		says   string
	}{
		"no AI provider": {change: func(fx *fixture) { fx.deps.AI = fakeAI{ai.ErrNotConfigured} },
			says: "No AI provider is set up"},
		"own key off Pro": {change: func(fx *fixture) { fx.deps.AI = fakeAI{fmt.Errorf("x: %w", ai.ErrProRequired)} },
			says: "needs Foundry Pro"},
		"no description": {change: func(fx *fixture) { fx.plan.Plan.Entries[0].Description = "  " },
			says: "sales has no description"},
		"head too large": {change: func(fx *fixture) { fx.head.Definition = json.RawMessage(`"` + tooBig + `"`) },
			reason: model.HoldTooLarge, says: "too large to draft one more subgraph"},
		"head's base too large": {change: func(fx *fixture) {
			fx.head.Definition = headDefinition(headOntology+"# "+strings.Repeat("x", 700<<10)+"\n", headMappings())
		}, reason: model.HoldTooLarge, says: "a step drafts over at most 640 KiB"},
		"head not an agent draft": {change: func(fx *fixture) { fx.head.Format = model.OntologyFormatFoundryV1 },
			says: "isn't the ontology agent's draft"},
		"head not JSON": {change: func(fx *fixture) { fx.head.Definition = json.RawMessage(`{`) },
			says: "version 2, which this step builds on, can't be read"},
		"head stopped early": {change: func(fx *fixture) {
			fx.head.Definition = json.RawMessage(strings.Replace(string(fx.head.Definition), `"status":"done"`, `"status":"budget_exhausted"`, 1))
		}, says: "version 2's draft stopped before it finished"},
		"head without a version": {change: func(fx *fixture) { fx.head.Definition = headDefinition("[subgraphs.core]\n", headMappings()) },
			says: "names no version"},
		"head mappings unreadable": {change: func(fx *fixture) { fx.head.Definition = headDefinition(headOntology, "[mappings") },
			says: "its mappings.toml doesn't read"},
		"head unsplit": {change: func(fx *fixture) { fx.head.Definition = headDefinition("version = \"draft\"\n", headMappings()) },
			says: "isn't split into subgraphs yet"},
		"draft of a declared subgraph": {mode: model.PlanStepDraft, says: "sales is already a subgraph"},
		"redraft of an undeclared one": {entry: 1, says: "support isn't a subgraph"},
		"redraft with other uses":      {change: func(fx *fixture) { fx.plan.Plan.Entries[0].Uses = nil }, says: "description or uses differ"},
		"redraft with another description": {change: func(fx *fixture) { fx.plan.Plan.Entries[0].Description = "Sales." },
			says: "description or uses differ"},
		"uses the head lacks": {entry: 2, mode: model.PlanStepDraft, change: func(fx *fixture) { fx.plan.Plan.Entries[2].Uses = []string{"hr"} },
			says: "billing uses hr, which the version this step builds on doesn't have"},
		"no head, a redraft": {change: func(fx *fixture) { fx.head = nil }, says: "this ontology has none"},
		"no head, with uses": {mode: model.PlanStepDraft, change: func(fx *fixture) { fx.head = nil }, says: "this ontology has none"},
		"connection deleted": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) { fx.sources(2, model.PlanTable{ConnectorID: "conn_gone", Table: "invoices"}) },
			says:   "billing read invoices from a connection that was deleted"},
		"connection deleted, named from its row": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) {
				fx.store.deleted = map[string]string{"conn_gone": "Old shop"}
				fx.sources(2, model.PlanTable{ConnectorID: "conn_gone", Table: "invoices"})
			},
			says: `billing read invoices from "Old shop", a connection that was deleted: give billing other sources`},
		"an API source as a table": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) { fx.sources(2, model.PlanTable{ConnectorID: "conn_events", Table: "events"}) },
			says:   `"Signals" is an API source`},
		"table no longer synced": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) { fx.sources(2, model.PlanTable{ConnectorID: "conn_shop", Table: "invoices"}) },
			says:   `"Shop" no longer syncs invoices`},
		"the sample's table": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) { fx.sources(2, model.PlanTable{ConnectorID: "conn_sample", Table: "accounts"}) },
			says:   "billing reads accounts, the sample company's data"},
		"the sample's set": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) { fx.sources(2, model.PlanSet{SetID: "set_sample"}) },
			says:   `the set "Acme Corp sample", the sample company's data`},
		"API source deleted": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) {
				fx.sources(2, model.PlanEventSource{ConnectorID: "conn_gone", Mode: model.PlanEventStructured})
			},
			says: "billing read an API source that was deleted"},
		"API source deleted, named from its row": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) {
				fx.store.deleted = map[string]string{"conn_gone": "Signals v1"}
				fx.sources(2, model.PlanEventSource{ConnectorID: "conn_gone", Mode: model.PlanEventExtraction})
			},
			says: `billing read the API source "Signals v1", which was deleted: give billing other sources`},
		"a connection as an API source": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) {
				fx.sources(2, model.PlanEventSource{ConnectorID: "conn_shop", Mode: model.PlanEventStructured})
			},
			says: `"Shop" is not an API source`},
		"API source without rows": {entry: 2, mode: model.PlanStepDraft, change: func(fx *fixture) {
			fx.store.tables["conn_events"][0].RowCount = 0
			fx.sources(2, model.PlanEventSource{ConnectorID: "conn_events", Mode: model.PlanEventStructured})
		}, says: `the API source "Signals" has no pieces in its table yet`},
		"API source without a text field": {entry: 2, mode: model.PlanStepDraft, change: func(fx *fixture) {
			fx.store.connectors[1].Config = json.RawMessage(`{}`)
			fx.sources(2, model.PlanEventSource{ConnectorID: "conn_events", Mode: model.PlanEventExtraction})
		}, says: `the API source "Signals" has no text field`},
		"set deleted": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) { fx.sources(2, model.PlanSet{SetID: "set_gone"}) },
			says:   "document set set_gone not found"},
		"an API source's set": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) { fx.sources(2, model.PlanSet{SetID: "set_pieces"}) },
			says:   "holds the API source conn_events's pieces"},
		"file unknown": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) { fx.sources(2, model.PlanFile{DocumentID: "doc_never"}) },
			says:   "billing read a file, which was deleted"},
		"file deleted": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) { fx.sources(2, model.PlanFile{DocumentID: "doc_deleted"}) },
			says:   `billing read the file "gone.csv", which was deleted`},
		"file unread": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) { fx.sources(2, model.PlanFile{DocumentID: "doc_unread"}) },
			says:   `the file "slow.csv" of billing hasn't been read as a table`},
		"nothing to read": {entry: 2, mode: model.PlanStepDraft,
			change: func(fx *fixture) { fx.sources(2, model.PlanSet{SetID: "set_empty"}) },
			says:   "billing has nothing to read yet"},
		"more tables than a generation covers": {change: func(fx *fixture) { fx.deps.MaxTables = 3 },
			says: "sales reads 4 tables and files with those it uses, and one generation covers at most 3"},
		"more sets than a generation reads": {change: func(fx *fixture) {
			for i := range 20 {
				setID := fmt.Sprintf("set_%02d", i)
				fx.store.sets = append(fx.store.sets, &model.FoundryDocumentSet{ID: setID})
				*fx.head.DocumentSetIDs = append(*fx.head.DocumentSetIDs, setID)
			}
		}, says: "a generation reads at most 20 document sets"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newFixture()
			if tc.change != nil {
				tc.change(fx)
			}
			mode := cmp.Or(tc.mode, model.PlanStepRedraft)
			gen, refusal, err := fx.run(tc.entry, mode)
			if err != nil || gen != nil || refusal == nil {
				t.Fatalf("StepInput = (%v, %+v, %v)", gen, refusal, err)
			}
			if want := cmp.Or(tc.reason, model.HoldRefused); refusal.Reason != want || !strings.Contains(refusal.Message, tc.says) {
				t.Fatalf("refusal = %+v, want %s saying %q", refusal, want, tc.says)
			}
		})
	}
}

func TestStepInputErrors(t *testing.T) {
	// A step the caller got wrong, or a read that failed, is an error: the
	// sweep tries again, and nothing is queued or held.
	down := errors.New("down")
	for name, tc := range map[string]struct {
		change func(*fixture)
		step   Enqueue
		says   string
	}{
		"an exports step":   {step: Enqueue{Mode: model.PlanStepExports}, says: "not \"exports\""},
		"no such entry":     {step: Enqueue{Entry: 9, Mode: model.PlanStepRedraft}, says: "plan plan_1 has no entry 9"},
		"a negative entry":  {step: Enqueue{Entry: -1, Mode: model.PlanStepRedraft}, says: "has no entry -1"},
		"AI setting unread": {change: func(fx *fixture) { fx.deps.AI = fakeAI{down} }, says: "down"},
		"connectors":        {change: func(fx *fixture) { fx.store.fail["ListConnectors"] = down }, says: "list connectors: down"},
		"sets":              {change: func(fx *fixture) { fx.store.fail["ListFoundryDocumentSets"] = down }, says: "list document sets: down"},
		"head generation": {change: func(fx *fixture) { fx.store.fail["GetOntologyGeneration"] = down },
			says: "get the head's generation gen_head: down"},
		"own tables":      {change: func(fx *fixture) { fx.store.fail["tables:conn_shop"] = down }, says: "list connector conn_shop tables: down"},
		"own files":       {change: func(fx *fixture) { fx.store.failDocsAt = 1 }, says: "list table files: documents down"},
		"interface files": {change: func(fx *fixture) { fx.store.failDocsAt = 2 }, says: "list table files: documents down"},
		"API source tables": {step: Enqueue{Entry: 2, Mode: model.PlanStepDraft}, change: func(fx *fixture) {
			fx.store.fail["tables:conn_events"] = down
			fx.sources(2, model.PlanEventSource{ConnectorID: "conn_events", Mode: model.PlanEventStructured})
		}, says: "list connector conn_events tables: down"},
		"API source settings": {step: Enqueue{Entry: 2, Mode: model.PlanStepDraft}, change: func(fx *fixture) {
			fx.store.connectors[1].Config = json.RawMessage(`[`)
			fx.sources(2, model.PlanEventSource{ConnectorID: "conn_events", Mode: model.PlanEventExtraction})
		}, says: "read API source conn_events settings"},
		"a deleted connection's name": {step: Enqueue{Entry: 2, Mode: model.PlanStepDraft}, change: func(fx *fixture) {
			fx.store.fail["GetConnectorName"] = down
			fx.sources(2, model.PlanTable{ConnectorID: "conn_gone", Table: "invoices"})
		}, says: "read deleted connector conn_gone: down"},
		"a deleted API source's name": {step: Enqueue{Entry: 2, Mode: model.PlanStepDraft}, change: func(fx *fixture) {
			fx.store.fail["GetConnectorName"] = down
			fx.sources(2, model.PlanEventSource{ConnectorID: "conn_gone", Mode: model.PlanEventStructured})
		}, says: "read deleted connector conn_gone: down"},
		"text count": {step: Enqueue{Entry: 2, Mode: model.PlanStepDraft}, change: func(fx *fixture) {
			fx.store.fail["CountReadableFoundryTextDocuments"] = down
		}, says: "count documents: down"},
		"interface tables": {change: func(fx *fixture) {
			// The head read its accounts from another connection, whose tables don't read.
			fx.store.connectors = append(fx.store.connectors, &model.Connector{ID: "conn_other", Kind: "postgres", Config: json.RawMessage(shopConfig)})
			gen := fx.store.gens["gen_head"]
			gen.Input.Tables = []model.OntologyGenerationTable{{ConnectorID: "conn_other", Table: "accounts"}}
			fx.head.Definition = headDefinition(headOntology, strings.ReplaceAll(headMappings(), src("conn_shop", "accounts"), src("conn_other", "accounts")))
			fx.store.fail["tables:conn_other"] = down
		}, says: "list connector conn_other tables: down"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newFixture()
			if tc.change != nil {
				tc.change(fx)
			}
			step := tc.step
			if step.Mode == "" {
				step.Mode = model.PlanStepRedraft
			}
			gen, refusal, err := StepInput(context.Background(), fx.deps, fx.plan, step, fx.head)
			if err == nil || gen != nil || refusal != nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("StepInput = (%v, %+v, %v), want an error saying %q", gen, refusal, err, tc.says)
			}
		})
	}
}

func TestStepInputHeadGenerationGone(t *testing.T) {
	// A head whose generation is gone, or that a person wrote, reads its
	// scope alone; its tables are the entry's.
	for name, change := range map[string]func(*fixture){
		"generation gone":     func(fx *fixture) { delete(fx.store.gens, "gen_head") },
		"written by a person": func(fx *fixture) { fx.head.GenerationID = nil },
	} {
		t.Run(name, func(t *testing.T) {
			fx := newFixture()
			change(fx)
			gen, refusal, err := fx.run(0, model.PlanStepRedraft)
			if err != nil || refusal != nil {
				t.Fatalf("StepInput = (%v, %v)", refusal, err)
			}
			if len(gen.Input.Tables) != 1 || len(gen.Input.Scope.Interface) != 0 ||
				!reflect.DeepEqual(gen.Input.DocumentSetIDs, []string{"set_general", "set_notes", "set_files"}) {
				t.Fatalf("Input = %+v", gen.Input)
			}
		})
	}
}

func TestRefusalHold(t *testing.T) {
	long := strings.Repeat("é", 600)
	hold := (&Refusal{Reason: model.HoldTooLarge, Message: long}).Hold(2)
	if hold.Reason != model.HoldTooLarge || hold.Entry != 2 || hold.Check() != nil || !strings.HasSuffix(hold.Detail, "…") {
		t.Fatalf("Hold = %+v", hold)
	}
}

func TestDependents(t *testing.T) {
	// Later entries that use it, each once, never one it uses itself.
	plan := model.DraftPlan{Entries: []model.PlanEntry{
		{Name: "sales", Uses: []string{"core"}},
		{Name: "core", Uses: []string{"sales"}},
		{Name: "support", Description: "Tickets.", Uses: []string{"sales"}},
		{Name: "support", Description: "Again.", Uses: []string{"sales"}},
		{Name: "hr"},
	}}
	if got := dependents(plan, 0); !reflect.DeepEqual(got, []model.OntologyScopeDependent{{Name: "support", Description: "Tickets."}}) {
		t.Fatalf("dependents = %+v", got)
	}
}

func TestSources(t *testing.T) {
	// The resolvers GenerateOntology shares, by their codes.
	fx := newFixture()
	events := fx.store.connectors[1]
	if _, err := EventSourceSet(events, nil); codeOf(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "no pieces as documents yet") {
		t.Errorf("EventSourceSet without its set = %v", err)
	}
	fx.store.sets[2].Documents = 0
	if _, err := EventSourceSet(events, fx.store.sets); codeOf(err) != codes.FailedPrecondition {
		t.Errorf("EventSourceSet of an empty set = %v", err)
	}
	if _, err := DraftSet(fx.store.sets, "set_pieces"); codeOf(err) != codes.InvalidArgument {
		t.Errorf("DraftSet of pieces = %v", err)
	}
	if _, err := DraftSet(fx.store.sets, "nope"); codeOf(err) != codes.NotFound {
		t.Errorf("DraftSet of none = %v", err)
	}
	if set, err := DraftSet(fx.store.sets, "set_notes"); err != nil || set.ID != "set_notes" {
		t.Errorf("DraftSet = (%v, %v)", set, err)
	}
	if got, err := ReadSets(fx.store.sets, []string{"set_files", "set_general", "set_gone", "set_files"}, 2); err != nil ||
		!reflect.DeepEqual(got, []string{"set_general", "set_files"}) {
		t.Errorf("ReadSets = (%v, %v)", got, err)
	}
	if got, err := ReadSets(fx.store.sets, []string{"set_files", "set_general"}, 1); codeOf(err) != codes.InvalidArgument {
		t.Errorf("ReadSets past the cap = (%v, %v)", got, err)
	}
	if got, err := ReadSets(fx.store.sets, []string{"set_files", "set_general"}, model.NoCap); err != nil || len(got) != 2 {
		t.Errorf("ReadSets with no cap = (%v, %v)", got, err)
	}
	if _, err := EventSourceTable(context.Background(), fx.store, events); err != nil {
		t.Errorf("EventSourceTable = %v", err)
	}
}

func codeOf(err error) codes.Code {
	var refusal *SourceError
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return codes.Unknown
}
