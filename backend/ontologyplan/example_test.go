package ontologyplan_test

import (
	"fmt"

	"github.com/helixdb/helix-foundry/backend/ontologyplan"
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
		{Name: "support", Mode: model.PlanEntryDraft, Uses: []string{"billing"}, Sources: []model.PlanSourceRef{table("public.tickets")}},
		{Name: "billing", Mode: model.PlanEntryDraft, Sources: []model.PlanSourceRef{table("public.invoices")}},
	}}
	fmt.Println(ontologyplan.Validate(plan, nil, ontologyplan.Caps{UnitCap: 16, MaxTables: 200}))
	plan.Entries[0], plan.Entries[1] = plan.Entries[1], plan.Entries[0]
	fmt.Println(ontologyplan.Validate(plan, nil, ontologyplan.Caps{UnitCap: 16, MaxTables: 200}))
	// Output:
	// support uses billing, which comes later in the plan: move billing first
	// <nil>
}

func ExampleMeasureRates() {
	fmt.Printf("%+v\n", ontologyplan.MeasureRates([]ontologyplan.RateSample{
		{USDMicros: 900_000, Secs: 300, Units: 3}, {USDMicros: 400_000, Secs: 100, Units: 2}, {USDMicros: 1_000_000, Secs: 400, Units: 4},
	}))
	fmt.Printf("%+v\n", ontologyplan.MeasureRates(nil))
	// Output:
	// {USDMicrosPerUnit:250000 SecsPerUnit:100 Samples:3}
	// {USDMicrosPerUnit:250000 SecsPerUnit:45 Samples:0}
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
	e := ontologyplan.Estimate(plan, model.PlanRates{USDMicrosPerUnit: 250_000, SecsPerUnit: 45})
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
