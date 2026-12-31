package draftplan

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func tbl(name string) model.PlanSourceRef {
	return model.PlanSourceRef{Source: model.PlanTable{ConnectorID: "conn_shop", Table: name}}
}

func tables(n int, prefix string) []model.PlanSourceRef {
	out := make([]model.PlanSourceRef, n)
	for i := range out {
		out[i] = tbl(fmt.Sprintf("%s_%d", prefix, i))
	}
	return out
}

func draft(name string, uses []string, sources ...model.PlanSourceRef) model.PlanEntry {
	return model.PlanEntry{Name: name, Description: name + ".", Uses: uses, Sources: sources, Mode: model.PlanEntryDraft}
}

func redraft(name string, uses []string, sources ...model.PlanSourceRef) model.PlanEntry {
	e := draft(name, uses, sources...)
	e.Mode = model.PlanEntryRedraft
	return e
}

// splitBase is core; sales uses core; support uses sales and core;
// billing uses core; hr uses nothing.
func splitBase() *Base {
	sub := func(name string, uses ...string) BaseSubgraph {
		return BaseSubgraph{Name: name, Description: name + ".", Uses: uses, Sources: []model.PlanSourceRef{tbl("public." + name)}}
	}
	return &Base{Subgraphs: []BaseSubgraph{
		sub("billing", "core"), sub("core"), sub("hr"), sub("sales", "core"), sub("support", "core", "sales"),
	}}
}

var caps = Caps{UnitCap: 16, MaxTables: 200}

func TestValidate(t *testing.T) {
	file := model.PlanSourceRef{Source: model.PlanFile{DocumentID: "doc_1"}}
	set := model.PlanSourceRef{Source: model.PlanSet{SetID: "set_1"}}
	structured := model.PlanSourceRef{Source: model.PlanEventSource{ConnectorID: "conn_ev", Mode: model.PlanEventStructured}}
	extraction := model.PlanSourceRef{Source: model.PlanEventSource{ConnectorID: "conn_ev", Mode: model.PlanEventExtraction}}
	sixteen := make([]model.PlanEntry, 17)
	for i := range sixteen {
		sixteen[i] = draft(fmt.Sprintf("s%d", i), nil, tbl(fmt.Sprintf("t%d", i)))
	}
	tooManyNew := make([]model.PlanEntry, 12)
	for i := range tooManyNew {
		tooManyNew[i] = draft(fmt.Sprintf("n%d", i), nil, tbl(fmt.Sprintf("t%d", i)))
	}
	for _, tc := range []struct {
		name string
		plan model.DraftPlan
		base *Base
		caps Caps
		want string // "" valid, else a part of the error
	}{
		{"a new ontology's plan", model.DraftPlan{Goal: "Sales and support.", Entries: []model.PlanEntry{
			draft("core", nil, tbl("public.accounts")), draft("sales", []string{"core"}, tbl("public.orders"), tbl("public.accounts")),
		}}, nil, caps, ""},
		{"no entries", model.DraftPlan{}, nil, caps, "at least one subgraph"},
		{"too many entries", model.DraftPlan{Entries: sixteen}, nil, caps, "at most 16 subgraphs"},
		{"a long goal", model.DraftPlan{Goal: strings.Repeat("é", 2001), Entries: []model.PlanEntry{draft("core", nil, tbl("a"))}}, nil, caps,
			"at most 2000 characters"},
		{"a goal of 2000 characters", model.DraftPlan{Goal: strings.Repeat("é", 2000), Entries: []model.PlanEntry{draft("core", nil, tbl("a"))}}, nil, caps, ""},
		{"an unsplit base", model.DraftPlan{Entries: []model.PlanEntry{draft("core", nil, tbl("a"))}}, &Base{}, caps,
			"isn't split into subgraphs yet: split it on the version's Subgraphs tab first"},
		{"too many subgraphs with the base's", model.DraftPlan{Entries: tooManyNew}, splitBase(), caps, "would make 17 subgraphs"},
		{"a bad name", model.DraftPlan{Entries: []model.PlanEntry{draft("Sales", nil, tbl("a"))}}, nil, caps, `"Sales" isn't a subgraph name`},
		{"a reserved name", model.DraftPlan{Entries: []model.PlanEntry{draft("foundry_x", nil, tbl("a"))}}, nil, caps, "isn't a subgraph name"},
		{"a name twice", model.DraftPlan{Entries: []model.PlanEntry{draft("core", nil, tbl("a")), draft("core", nil, tbl("b"))}}, nil, caps,
			"core is in the plan twice"},
		{"a long description", model.DraftPlan{Entries: []model.PlanEntry{{Name: "core", Description: strings.Repeat("x", 241), Mode: model.PlanEntryDraft,
			Sources: []model.PlanSourceRef{tbl("a")}}}}, nil, caps, "description is 241 bytes"},
		{"an unknown mode", model.DraftPlan{Entries: []model.PlanEntry{{Name: "core", Description: "Core.", Sources: []model.PlanSourceRef{tbl("a")}}}}, nil, caps,
			`not ""`},
		// The engine refuses a scope, or a dependent, without a description.
		{"no description", model.DraftPlan{Entries: []model.PlanEntry{{Name: "core", Mode: model.PlanEntryDraft,
			Sources: []model.PlanSourceRef{tbl("a")}}}}, nil, caps, "core has no description"},
		{"a blank description", model.DraftPlan{Entries: []model.PlanEntry{draft("core", nil, tbl("a")), {Name: "sales", Description: " \n\t",
			Uses: []string{"core"}, Mode: model.PlanEntryDraft, Sources: []model.PlanSourceRef{tbl("b")}}}}, nil, caps, "sales has no description"},
		{"a redraft whose description differs only by spaces", model.DraftPlan{Entries: []model.PlanEntry{{Name: "core", Description: " core. ",
			Mode: model.PlanEntryRedraft, Sources: []model.PlanSourceRef{tbl("a")}}}}, splitBase(), caps, ""},
		{"a draft of a base subgraph", model.DraftPlan{Entries: []model.PlanEntry{draft("core", nil, tbl("a"))}}, splitBase(), caps,
			"core is already a subgraph of this version: redraft it instead"},
		{"a redraft of a new subgraph", model.DraftPlan{Entries: []model.PlanEntry{redraft("ops", nil, tbl("a"))}}, splitBase(), caps,
			"ops isn't a subgraph of this version: add it as a new subgraph"},
		{"a redraft without a base", model.DraftPlan{Entries: []model.PlanEntry{redraft("core", nil, tbl("a"))}}, nil, caps,
			"core isn't a subgraph of this version"},
		{"a redraft changing the description", model.DraftPlan{Entries: []model.PlanEntry{{Name: "core", Description: "Other.",
			Mode: model.PlanEntryRedraft, Sources: []model.PlanSourceRef{tbl("a")}}}}, splitBase(), caps, "core's description differs"},
		{"a redraft changing its uses", model.DraftPlan{Entries: []model.PlanEntry{redraft("sales", []string{"hr"}, tbl("a"))}}, splitBase(), caps,
			"sales's uses differ"},
		{"a redraft keeping its uses in another order", model.DraftPlan{Entries: []model.PlanEntry{
			redraft("support", []string{"sales", "core"}, tbl("a"))}}, splitBase(), caps, ""},
		{"a new subgraph using base subgraphs", model.DraftPlan{Entries: []model.PlanEntry{
			draft("ops", []string{"core", "hr"}, tbl("a"))}}, splitBase(), caps, ""},
		{"uses twice", model.DraftPlan{Entries: []model.PlanEntry{draft("ops", []string{"core", "core"}, tbl("a"))}}, splitBase(), caps,
			"ops uses core twice"},
		{"uses itself", model.DraftPlan{Entries: []model.PlanEntry{draft("ops", []string{"ops"}, tbl("a"))}}, splitBase(), caps,
			"ops can't use itself"},
		{"uses a later entry", model.DraftPlan{Entries: []model.PlanEntry{
			draft("support", []string{"billing"}, tbl("a")), draft("billing", nil, tbl("b"))}}, nil, caps,
			"support uses billing, which comes later in the plan: move billing first"},
		{"uses a base subgraph a later entry redrafts", model.DraftPlan{Entries: []model.PlanEntry{
			draft("ops", []string{"core"}, tbl("a")), redraft("core", nil, tbl("b"))}}, splitBase(), caps,
			"ops uses core, which comes later in the plan"},
		{"uses nothing anyone has", model.DraftPlan{Entries: []model.PlanEntry{draft("ops", []string{"people"}, tbl("a"))}}, splitBase(), caps,
			"ops uses people, which neither the plan nor the version has"},
		{"a no-base first entry using anything", model.DraftPlan{Entries: []model.PlanEntry{draft("core", []string{"core2"}, tbl("a"))}}, nil, caps,
			"neither the plan nor the version has"},
		{"no sources", model.DraftPlan{Entries: []model.PlanEntry{draft("core", nil)}}, nil, caps, "core has no sources"},
		{"a source that is none", model.DraftPlan{Entries: []model.PlanEntry{draft("core", nil, model.PlanSourceRef{})}}, nil, caps,
			"a source that is none"},
		{"a source twice", model.DraftPlan{Entries: []model.PlanEntry{draft("core", nil, tbl("a"), file, tbl("a"))}}, nil, caps,
			"core has a source twice"},
		{"every kind of source", model.DraftPlan{Entries: []model.PlanEntry{draft("core", nil, tbl("a"), file, set, structured, extraction)}}, nil, caps, ""},
		{"a source in two entries", model.DraftPlan{Entries: []model.PlanEntry{draft("core", nil, tbl("a")), draft("sales", nil, tbl("a"))}}, nil, caps, ""},
		{"tables over the unit cap", model.DraftPlan{Entries: []model.PlanEntry{draft("sales", nil, tables(24, "t")...)}}, nil, caps,
			"sales has 24 tables; one subgraph drafts at most 16 in a step: split it"},
		{"sources over the unit cap", model.DraftPlan{Entries: []model.PlanEntry{draft("sales", nil, append(tables(16, "t"), set)...)}}, nil, caps,
			"sales has 17 sources; one subgraph drafts at most 16"},
		{"at the unit cap", model.DraftPlan{Entries: []model.PlanEntry{draft("sales", nil, tables(16, "t")...)}}, nil, caps, ""},
		{"tables over max tables", model.DraftPlan{Entries: []model.PlanEntry{
			draft("a", nil, tables(3, "a")...), draft("b", nil, append(tables(2, "b"), file)...)}}, nil, Caps{UnitCap: 16, MaxTables: 5},
			"this plan reads 6 tables and files, and one ontology is drafted from at most 5"},
		{"a shared table counts once, sets and extraction never", model.DraftPlan{Entries: []model.PlanEntry{
			draft("a", nil, tbl("x"), tbl("y"), set), draft("b", nil, tbl("x"), structured, extraction)}}, nil, Caps{UnitCap: 16, MaxTables: 3}, ""},
		{"the base's tables count", model.DraftPlan{Entries: []model.PlanEntry{draft("ops", nil, tbl("public.ops"))}}, splitBase(),
			Caps{UnitCap: 16, MaxTables: 5}, "reads 6 tables and files"},
		{"no table cap", model.DraftPlan{Entries: []model.PlanEntry{draft("a", nil, tables(16, "t")...)}}, nil, Caps{UnitCap: 16, MaxTables: model.NoCap}, ""},
		{"a table cap nobody set", model.DraftPlan{Entries: []model.PlanEntry{draft("a", nil, tbl("t"))}}, nil, Caps{UnitCap: 16},
			"drafted from at most 0"},
		{"dependents left out", model.DraftPlan{IncludeDependents: true, Entries: []model.PlanEntry{redraft("core", nil, tbl("a"))}}, splitBase(), caps,
			"billing uses core: redraft it too"},
		{"dependents included", Expand(model.DraftPlan{IncludeDependents: true, Entries: []model.PlanEntry{redraft("core", nil, tbl("a"))}},
			splitBase()), splitBase(), caps, ""},
		{"dependents included beside a new subgraph", Expand(model.DraftPlan{IncludeDependents: true, Entries: []model.PlanEntry{
			redraft("core", nil, tbl("a")), draft("ops", []string{"core"}, tbl("b"))}}, splitBase()), splitBase(), caps, ""},
		{"dependents not asked for", model.DraftPlan{Entries: []model.PlanEntry{redraft("core", nil, tbl("a"))}}, splitBase(), caps, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(tc.plan, tc.base, tc.caps)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("Validate: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("Validate = %v, want it to say %q", err, tc.want)
			}
		})
	}
}

func TestNewBase(t *testing.T) {
	base, err := NewBase(`
version = "draft"
[subgraphs]
loose = 1
[subgraphs.sales]
description = 3
uses = ["core", 4]
[subgraphs.core]
description = "Accounts."
uses = "nothing"
`)
	if err != nil {
		t.Fatal(err)
	}
	want := []BaseSubgraph{{Name: "core", Description: "Accounts."}, {Name: "sales", Uses: []string{"core"}}}
	if !reflect.DeepEqual(base.Subgraphs, want) {
		t.Fatalf("subgraphs = %+v, want %+v", base.Subgraphs, want)
	}
	unsplit, err := NewBase("[types.Account]\n")
	if err != nil || unsplit == nil || len(unsplit.Subgraphs) != 0 {
		t.Fatalf("unsplit = %+v, %v; want a base with no subgraphs", unsplit, err)
	}
	if _, err := NewBase("[subgraphs"); err == nil {
		t.Fatal("a file that isn't TOML reads")
	}
}

func TestExpand(t *testing.T) {
	names := func(p model.DraftPlan) string {
		var out []string
		for _, e := range p.Entries {
			out = append(out, e.Name+":"+string(e.Mode))
		}
		return strings.Join(out, " ")
	}
	core := redraft("core", nil, tbl("public.core"))
	for _, tc := range []struct {
		name string
		plan model.DraftPlan
		base *Base
		want string
	}{
		{"not asked", model.DraftPlan{Entries: []model.PlanEntry{core}}, splitBase(), "core:redraft"},
		// support uses sales and core, so it comes after sales; billing
		// and sales are ready together and go in name order.
		{"transitive, in use order", model.DraftPlan{IncludeDependents: true, Entries: []model.PlanEntry{core}}, splitBase(),
			"core:redraft billing:redraft sales:redraft support:redraft"},
		{"already held", model.DraftPlan{IncludeDependents: true, Entries: []model.PlanEntry{core, redraft("sales", []string{"core"}, tbl("x"))}},
			splitBase(), "core:redraft sales:redraft billing:redraft support:redraft"},
		{"a leaf", model.DraftPlan{IncludeDependents: true, Entries: []model.PlanEntry{redraft("support", []string{"core", "sales"}, tbl("x"))}},
			splitBase(), "support:redraft"},
		{"a draft has none", model.DraftPlan{IncludeDependents: true, Entries: []model.PlanEntry{draft("ops", []string{"core"}, tbl("x"))}},
			splitBase(), "ops:draft"},
		{"no base", model.DraftPlan{IncludeDependents: true, Entries: []model.PlanEntry{core}}, nil, "core:redraft"},
		{"a cycle keeps its members", model.DraftPlan{IncludeDependents: true, Entries: []model.PlanEntry{core}}, &Base{Subgraphs: []BaseSubgraph{
			{Name: "a", Uses: []string{"core", "b"}}, {Name: "b", Uses: []string{"a"}}, {Name: "core"},
		}}, "core:redraft a:redraft b:redraft"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Expand(tc.plan, tc.base)
			if names(got) != tc.want {
				t.Fatalf("Expand = %s, want %s", names(got), tc.want)
			}
			if again := Expand(got, tc.base); names(again) != tc.want {
				t.Fatalf("Expand again = %s", names(again))
			}
		})
	}
	// An added dependent is the base's subgraph as it is, and the plan's
	// own entries are not changed.
	plan := model.DraftPlan{IncludeDependents: true, Entries: []model.PlanEntry{core}}
	got := Expand(plan, splitBase())
	sales := got.Entries[2]
	if sales.Description != "sales." || !reflect.DeepEqual(sales.Uses, []string{"core"}) ||
		!reflect.DeepEqual(sales.Sources, []model.PlanSourceRef{tbl("public.sales")}) {
		t.Fatalf("sales = %+v", sales)
	}
	if len(plan.Entries) != 1 {
		t.Fatalf("Expand changed its argument: %+v", plan.Entries)
	}
	// Descriptions are stored trimmed, as the engine keeps a scope's, with
	// or without dependents; the argument keeps its own.
	for _, include := range []bool{false, true} {
		spaced := model.DraftPlan{IncludeDependents: include, Entries: []model.PlanEntry{draft("ops", nil, tbl("x"))}}
		spaced.Entries[0].Description = " Orders. \n"
		if got := Expand(spaced, splitBase()); got.Entries[0].Description != "Orders." {
			t.Fatalf("include %v: description %q", include, got.Entries[0].Description)
		}
		if spaced.Entries[0].Description != " Orders. \n" {
			t.Fatalf("Expand changed its argument's description")
		}
	}
}
