package ontologyplan_test

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/connector"
	"github.com/helixdb/helix-foundry/backend/ontologyplan"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func table(name string) model.PlanSourceRef {
	return model.PlanSourceRef{Source: model.PlanTable{ConnectorID: "conn_shop", Table: name}}
}

func ExampleNewBase() {
	base, _ := ontologyplan.NewBase(`
[subgraphs.sales]
description = "Orders."
uses = ["core"]

[subgraphs.core]
description = "Accounts."
exports = ["Account"]
`)
	for _, s := range base.Subgraphs {
		fmt.Printf("%s %q %v\n", s.Name, s.Description, s.Uses)
	}
	// Output:
	// core "Accounts." []
	// sales "Orders." [core]
}

func ExampleExpand() {
	base := &ontologyplan.Base{Subgraphs: []ontologyplan.BaseSubgraph{
		{Name: "core", Sources: []model.PlanSourceRef{table("public.accounts")}},
		{Name: "sales", Uses: []string{"core"}, Sources: []model.PlanSourceRef{table("public.orders")}},
		{Name: "support", Uses: []string{"sales"}, Sources: []model.PlanSourceRef{table("public.tickets")}},
	}}
	plan := ontologyplan.Expand(model.DraftPlan{IncludeDependents: true, Entries: []model.PlanEntry{
		{Name: "core", Mode: model.PlanEntryRedraft, Sources: []model.PlanSourceRef{table("public.accounts")}},
	}}, base)
	for _, e := range plan.Entries {
		fmt.Println(e.Name, e.Mode, e.Uses)
	}
	// Output:
	// core redraft []
	// sales redraft [core]
	// support redraft [sales]
}

func ExampleValidate() {
	plan := model.DraftPlan{Entries: []model.PlanEntry{
		{Name: "support", Description: "Tickets.", Mode: model.PlanEntryDraft, Uses: []string{"billing"}, Sources: []model.PlanSourceRef{table("public.tickets")}},
		{Name: "billing", Description: "Invoices.", Mode: model.PlanEntryDraft, Sources: []model.PlanSourceRef{table("public.invoices")}},
	}}
	fmt.Println(ontologyplan.Validate(plan, nil, ontologyplan.Caps{UnitCap: 16, MaxTables: 200}))
	plan.Entries[0], plan.Entries[1] = plan.Entries[1], plan.Entries[0]
	fmt.Println(ontologyplan.Validate(plan, nil, ontologyplan.Caps{UnitCap: 16, MaxTables: 200}))
	// Output:
	// support uses billing, which comes later in the plan: move billing first
	// <nil>
}

func ExampleSampleOf() {
	fmt.Printf("%+v\n", ontologyplan.SampleOf(model.OntologyRateSample{ProgressUSD: 1.5, Secs: 300, Units: 3}))
	fmt.Printf("%+v\n", ontologyplan.SampleOf(model.OntologyRateSample{SpentUSDMicros: 900_000, ProgressUSD: 1.5, Secs: 300, Units: 3}))
	// Output:
	// {USDMicros:1500000 Secs:300 Units:3}
	// {USDMicros:900000 Secs:300 Units:3}
}

func ExampleStepRates() {
	three := []ontologyplan.RateSample{
		{USDMicros: 900_000, Secs: 300, Units: 3}, {USDMicros: 400_000, Secs: 100, Units: 2}, {USDMicros: 1_000_000, Secs: 400, Units: 4},
	}
	fmt.Printf("%+v\n", ontologyplan.StepRates(three, nil))
	fmt.Printf("%+v\n", ontologyplan.StepRates(nil, three))
	fmt.Printf("%+v\n", ontologyplan.StepRates(nil, nil))
	// Output:
	// {PlanRates:{USDMicrosPerUnit:250000 SecsPerUnit:100 Samples:3} Basis:2}
	// {PlanRates:{USDMicrosPerUnit:475000 SecsPerUnit:100 Samples:3} Basis:1}
	// {PlanRates:{USDMicrosPerUnit:250000 SecsPerUnit:45 Samples:0} Basis:0}
}

func ExampleUnitCap() {
	rates := model.PlanRates{USDMicrosPerUnit: 250_000, SecsPerUnit: 45}
	fmt.Println(ontologyplan.UnitCap(ontologyplan.Limits{MaxUSDMicros: 5_000_000, MaxWallSecs: 1200}, rates))
	// Output: 16
}

func ExampleEstimate() {
	plan := model.DraftPlan{Entries: []model.PlanEntry{
		{Name: "core", Sources: []model.PlanSourceRef{table("public.accounts"), table("public.contacts")}},
		{Name: "sales", Sources: []model.PlanSourceRef{table("public.orders"), table("public.lines"), table("public.products")}},
	}}
	e := ontologyplan.Estimate(plan, ontologyplan.Rates{PlanRates: model.PlanRates{USDMicrosPerUnit: 250_000, SecsPerUnit: 45}})
	fmt.Printf("%+v %d %d %d %v\n", e.Entries, e.USDMicros, e.Secs, e.CeilingUSDMicros, e.Measured)
	// Output: [{Units:2 USDMicros:500000 Secs:90} {Units:3 USDMicros:750000 Secs:135}] 1250000 225 1875000 false
}

func ExampleNext() {
	plan := model.DraftPlan{Entries: []model.PlanEntry{
		{Name: "core", Mode: model.PlanEntryDraft}, {Name: "sales", Mode: model.PlanEntryDraft},
	}}
	run := ontologyplan.RunState{ReviewAfterFirst: true, CeilingUSDMicros: 2_000_000}
	fmt.Printf("%+v\n", ontologyplan.Next(plan, nil, run))
	core := ontologyplan.StepView{GenerationID: "gen_1", Entry: 0, Mode: model.PlanStepDraft,
		Status: model.OntologyGenerationSucceeded, Finished: true, SpentUSDMicros: 400_000}
	fmt.Printf("%+v\n", ontologyplan.Next(plan, []ontologyplan.StepView{core}, run))
	core.Acknowledged = true
	fmt.Printf("%+v\n", ontologyplan.Next(plan, []ontologyplan.StepView{core}, run))
	// Output:
	// {Entry:0 Mode:draft Counted:true}
	// {Reason:review Entry:0 Detail:}
	// {Entry:1 Mode:draft Counted:false}
}

// shop is a workspace with one PostgreSQL connection syncing accounts, an
// API source whose table has rows and whose pieces fill a set, and a set of
// notes: what the examples resolve.
type shop struct{}

func (shop) ListConnectors(context.Context, string) ([]*model.Connector, error) {
	return []*model.Connector{
		{ID: "conn_shop", WorkspaceID: "ws_1", Kind: "postgres", Name: "Shop", Config: json.RawMessage(`{"host":"db","database":"shop"}`)},
		{ID: "conn_events", WorkspaceID: "ws_1", Kind: model.ConnectorKindEvents, Name: "Signals", Config: json.RawMessage(`{"text_field":"body"}`)},
	}, nil
}

func (shop) GetConnectorName(context.Context, string, string) (string, error) {
	return "", store.ErrNotFound
}

func (shop) ListConnectorTables(_ context.Context, _, connectorID string) ([]*model.ConnectorTable, error) {
	if connectorID == "conn_events" {
		return []*model.ConnectorTable{{TableName: "events", SyncID: "sync_e", RowCount: 12}}, nil
	}
	return []*model.ConnectorTable{{TableName: "accounts", SyncID: "sync_1"}}, nil
}

func (shop) ListFoundryDocumentSets(context.Context, string) ([]*model.FoundryDocumentSet, error) {
	return shopSets, nil
}

func (shop) ListFoundryDocumentsByID(context.Context, string, []string) (map[string]*model.FoundryDocument, error) {
	return map[string]*model.FoundryDocument{}, nil
}

func (shop) CountReadableFoundryTextDocuments(context.Context, string, []string) (int, error) {
	return 3, nil
}

func (shop) GetOntologyGeneration(context.Context, string, string) (*model.OntologyGeneration, error) {
	return nil, store.ErrNotFound
}

var shopSets = []*model.FoundryDocumentSet{
	{ID: "set_notes", Name: "Notes", Documents: 3},
	{ID: "set_pieces", Name: "Pieces", Documents: 12,
		Owner: &model.FoundryDocumentSetOwner{ConnectorID: "conn_events", ConnectorKind: model.ConnectorKindEvents, Stream: connector.EventsStream}},
}

// usable is an AI setting that allows model work.
type usable struct{}

func (usable) Usable(context.Context, string) error { return nil }

func ExampleStepInput() {
	plan := &model.OntologyPlan{ID: "plan_1", WorkspaceID: "ws_1", OntologyID: "ont_1", CreatedByUserID: "user_1",
		Plan: model.DraftPlan{Entries: []model.PlanEntry{{Name: "core", Description: "Accounts.", Mode: model.PlanEntryDraft,
			Sources: []model.PlanSourceRef{{Source: model.PlanTable{ConnectorID: "conn_shop", Table: "accounts"}}, {Source: model.PlanSet{SetID: "set_notes"}}}}}}}
	deps := ontologyplan.Deps{Store: shop{}, AI: usable{}, MaxTables: 200}
	gen, refusal, err := ontologyplan.StepInput(context.Background(), deps, plan, ontologyplan.Enqueue{Entry: 0, Mode: model.PlanStepDraft, Counted: true}, nil)
	fmt.Println(*gen.Title, gen.Input.Tables, gen.Input.DocumentSetIDs, len(gen.Input.Scope.Sources), *gen.Input.Plan, refusal, err)
	// A redraft needs a version to build on.
	_, refusal, _ = ontologyplan.StepInput(context.Background(), deps, plan, ontologyplan.Enqueue{Entry: 0, Mode: model.PlanStepRedraft}, nil)
	fmt.Println(refusal.Reason, refusal.Message)
	// Output:
	// Draft core [{conn_shop accounts sync_1}] [set_notes] 2 {plan_1 0 draft true} <nil> <nil>
	// refused core needs the version the plan builds on, and this ontology has none: draft it whole first
}

func ExampleRefusal_Hold() {
	refusal := &ontologyplan.Refusal{Reason: model.HoldRefused, Message: "sales read accounts from a connection that was deleted"}
	fmt.Printf("%+v\n", refusal.Hold(1))
	// Output: {Reason:refused Entry:1 Detail:sales read accounts from a connection that was deleted}
}

func ExampleEventSourceTable() {
	connectors, _ := shop{}.ListConnectors(context.Background(), "ws_1")
	table, err := ontologyplan.EventSourceTable(context.Background(), shop{}, connectors[1])
	fmt.Println(table, err)
	// Output: {conn_events events sync_e} <nil>
}

func ExampleEventSourceSet() {
	connectors, _ := shop{}.ListConnectors(context.Background(), "ws_1")
	for _, sets := range [][]*model.FoundryDocumentSet{shopSets, nil} {
		set, err := ontologyplan.EventSourceSet(connectors[1], sets)
		fmt.Printf("%q %v\n", set, err)
	}
	// Output:
	// "set_pieces" <nil>
	// "" the API source "Signals" has no pieces as documents yet: send some, and wait for its next sync (about a minute)
}

func ExampleDraftSet() {
	set, err := ontologyplan.DraftSet(shopSets, "set_notes")
	fmt.Println(set.Name, err)
	_, err = ontologyplan.DraftSet(shopSets, "set_pieces")
	fmt.Println(err)
	// Output:
	// Notes <nil>
	// document set set_pieces holds the API source conn_events's pieces: choose that source in event_sources with mode extraction
}

func ExampleReadSets() {
	fmt.Println(ontologyplan.ReadSets(shopSets, []string{"set_pieces", "set_gone", "set_notes"}))
	// Output: [set_notes set_pieces] <nil>
}

func ExampleParseWanted() {
	w, _ := ontologyplan.ParseWanted(json.RawMessage(`{"exports": [{"subgraph": "core", "type": "Customer"}], "uses": ["core"]}`))
	fmt.Println(w.Exports[0].Subgraph, w.Exports[0].Type, w.Uses)
	none, _ := ontologyplan.ParseWanted(json.RawMessage(`null`))
	fmt.Println(none == nil)
	// Output:
	// core Customer [core]
	// true
}

func ExamplePartitionOf() {
	p, _ := ontologyplan.PartitionOf(`
[subgraphs.core]
description = "People."
exports = ["Person"]

[types.Person]
subgraph = "core"
`)
	fmt.Println(p.Subgraphs["core"].Description, p.Subgraphs["core"].Exports, p.Homes.Types["Person"])
	// Output:
	// People. [Person] core
}

func ExampleWithWanted() {
	p := model.OntologyPartition{Subgraphs: map[string]model.OntologySubgraphPlan{"core": {}, "sales": {}}}
	p, _ = ontologyplan.WithWanted(p, "sales", &ontologyplan.Wanted{
		Exports: []ontologyplan.WantedExport{{Subgraph: "core", Type: "Customer"}}, Uses: []string{"core"},
	})
	fmt.Println(p.Subgraphs["core"].Exports, p.Subgraphs["sales"].Uses)
	// Output:
	// [Customer] [core]
}
