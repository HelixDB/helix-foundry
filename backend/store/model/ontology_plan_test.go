package model

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func ExamplePlanState_Valid() {
	fmt.Println(PlanHolding.Valid(), PlanState("paused").Valid())
	fmt.Println(PlanProposed.Live(), PlanRunning.Live(), PlanDone.Live())
	fmt.Println(PlanHolding.Running(), PlanProposed.Running())
	// Output:
	// true false
	// true true false
	// true false
}

func ExampleHoldReason_Valid() {
	fmt.Println(HoldCeiling.Valid(), HoldReason("stuck").Valid())
	// Output: true false
}

func ExampleHoldDetail() {
	fmt.Println(HoldDetail("the connector was deleted"))
	long := HoldDetail(strings.Repeat("é", 600))
	fmt.Println(len(long) <= 1024, strings.HasSuffix(long, "…"), utf8.ValidString(long))
	// Output:
	// the connector was deleted
	// true true true
}

func ExamplePlanSourceRef() {
	raw, _ := json.Marshal([]PlanSourceRef{
		{PlanTable{ConnectorID: "c1", Table: "public.orders"}}, {PlanFile{DocumentID: "d1"}}, {PlanSet{SetID: "s1"}},
		{PlanEventSource{ConnectorID: "c2", Mode: PlanEventExtraction}},
	})
	fmt.Println(string(raw))
	// Output: [{"table":{"connector_id":"c1","table":"public.orders"}},{"file":"d1"},{"set":"s1"},{"event_source":{"connector_id":"c2","mode":"extraction"}}]
}

func ExampleMergeDraftSubgraphs() {
	merged := MergeDraftSubgraphs([]OntologyVersionSubgraph{{Name: "core", Types: 2}, {Name: "sales", Types: 1}},
		json.RawMessage(`{"subgraphs": [{"name": "core", "digest": "sha256:ab", "sources": ["src_1"]}, {"name": "gone", "digest": "sha256:cd"}]}`))
	fmt.Printf("%+v\n", merged)
	// Output: [{Name:core Description: Types:2 Digest:sha256:ab Sources:[src_1]} {Name:sales Description: Types:1 Digest: Sources:[]}]
}

func ExampleFoundryCompanyResearchKind_Class() {
	fmt.Println(FoundryCompanyResearchGoal.Class(), FoundryCompanyResearchPlanAdvice.Class())
	fmt.Println(FoundryCompanyResearchPlanAdvice.Valid(), FoundryCompanyResearchKind("audit").Valid())
	// Output:
	// [research goal] [plan_advice]
	// true false
}

// Every source reads back as it was written, and anything but one source
// under one known key is refused.
func TestPlanSourceRefJSON(t *testing.T) {
	for _, source := range []PlanSource{
		PlanTable{ConnectorID: "c1", Table: "public.orders"}, PlanFile{DocumentID: "d1"}, PlanSet{SetID: "s1"},
		PlanEventSource{ConnectorID: "c2", Mode: PlanEventStructured},
	} {
		raw, err := json.Marshal(PlanSourceRef{source})
		if err != nil {
			t.Fatal(err)
		}
		var back PlanSourceRef
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if back.Source != source {
			t.Fatalf("%s read back as %#v", raw, back.Source)
		}
	}
	if _, err := json.Marshal(PlanSourceRef{}); err == nil {
		t.Fatal("a source ref without a source was written")
	}
	for _, bad := range []string{
		`{}`, `{"file":"d1","set":"s1"}`, `{"query":"x"}`, `{"file":""}`, `{"set":""}`, `{"table":{"connector_id":"c1"}}`,
		`{"table":{"connector_id":"c1","table":"t","extra":1}}`, `{"event_source":{"connector_id":"c1","mode":"live"}}`,
		`{"event_source":{"mode":"structured"}}`, `"d1"`, `null`,
	} {
		var ref PlanSourceRef
		if err := json.Unmarshal([]byte(bad), &ref); err == nil {
			t.Errorf("%s read as %#v", bad, ref.Source)
		}
	}
}

// A plan reads back as stored; an unknown entry mode is refused.
func TestDraftPlanJSON(t *testing.T) {
	plan := DraftPlan{
		Goal: "Sales and support",
		Entries: []PlanEntry{
			{Name: "core", Description: "Customers.", Uses: []string{}, Mode: PlanEntryDraft,
				Sources: []PlanSourceRef{{PlanTable{ConnectorID: "c1", Table: "public.customers"}}}},
			{Name: "sales", Description: "Orders.", Uses: []string{"core"}, Mode: PlanEntryRedraft,
				Sources: []PlanSourceRef{{PlanTable{ConnectorID: "c1", Table: "public.orders"}}, {PlanSet{SetID: "s1"}}}},
		},
		LeftOut:           []PlanLeftOut{{Source: PlanSourceRef{PlanFile{DocumentID: "d1"}}, Reason: "an audit log"}},
		IncludeDependents: true,
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	var back DraftPlan
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, plan) {
		t.Fatalf("read back %+v, want %+v", back, plan)
	}
	bad := strings.Replace(string(raw), `"mode":"redraft"`, `"mode":"combine"`, 1)
	if err := json.Unmarshal([]byte(bad), &back); err == nil {
		t.Fatal("an unknown entry mode was read")
	}
}

// A generation's input carries a plan step, a scope and a proposal as the
// worker and the engine read them, and leaves all three out of any other.
func TestOntologyGenerationInputPlanJSON(t *testing.T) {
	constraint := "orders_customer_id_fkey"
	input := OntologyGenerationInput{
		Tables:        []OntologyGenerationTable{{ConnectorID: "c1", Table: "public.orders", SyncID: "s1"}},
		BaseVersionID: "v1",
		Plan:          &OntologyPlanStep{PlanID: "p1", Entry: 1, Mode: PlanStepRedraft},
		Scope: &OntologyScope{Subgraph: "sales", Description: "Orders.", Uses: []string{"core"}, Sources: []string{"src_a"},
			Interface: []string{"src_b"}, Bridges: []OntologyScopeBridge{{From: "src_a", To: "src_b", Columns: [][2]string{{"customer_id", "id"}},
				Constraint: &constraint}}, Dependents: []OntologyScopeDependent{{Name: "support", Description: "Tickets."}}},
	}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"plan":{"plan_id":"p1","entry":1,"mode":"redraft","counted":false}`,
		`"bridges":[{"from":"src_a","to":"src_b","columns":[["customer_id","id"]],"constraint":"orders_customer_id_fkey"}]`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s lacks %s", raw, want)
		}
	}
	var back OntologyGenerationInput
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, input) {
		t.Fatalf("read back %+v, want %+v", back, input)
	}
	plain, err := json.Marshal(OntologyGenerationInput{Tables: []OntologyGenerationTable{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"plan"`, `"scope"`, `"propose"`} {
		if strings.Contains(string(plain), key) {
			t.Errorf("a generation of no plan writes %s: %s", key, plain)
		}
	}
	proposal := OntologyGenerationInput{Propose: &OntologyPropose{Kind: ProposeDraft, LoadWhenDone: true}}
	raw, err = json.Marshal(proposal)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"propose":{"kind":"draft","load_when_done":true}`) {
		t.Fatalf("a proposal writes %s", raw)
	}
	for _, bad := range []string{
		`{"tables":[],"plan":{"plan_id":"p1","entry":0,"mode":"merge","counted":true}}`,
		`{"tables":[],"propose":{"kind":"combine"}}`,
	} {
		if err := json.Unmarshal([]byte(bad), &back); err == nil {
			t.Errorf("%s was read", bad)
		}
	}
}

// An update holds exactly while it is holding, with a reason and a detail
// that fit.
func TestPlanUpdateCheck(t *testing.T) {
	for _, tc := range []struct {
		update PlanUpdate
		ok     bool
	}{
		{PlanUpdate{State: PlanRunning}, true},
		{PlanUpdate{State: PlanHolding, Hold: &PlanHold{Reason: HoldReview}}, true},
		{PlanUpdate{State: PlanHolding}, false},
		{PlanUpdate{State: PlanRunning, Hold: &PlanHold{Reason: HoldReview}}, false},
		{PlanUpdate{State: "paused"}, false},
		{PlanUpdate{State: PlanHolding, Hold: &PlanHold{Reason: "stuck"}}, false},
		{PlanUpdate{State: PlanHolding, Hold: &PlanHold{Reason: HoldFailed, Entry: -1}}, false},
		{PlanUpdate{State: PlanHolding, Hold: &PlanHold{Reason: HoldFailed, Detail: strings.Repeat("x", 1025)}}, false},
		{PlanUpdate{State: PlanHolding, Hold: &PlanHold{Reason: HoldFailed, Detail: HoldDetail(strings.Repeat("x", 5000))}}, true},
	} {
		if err := tc.update.Check(); (err == nil) != tc.ok {
			t.Errorf("%+v: %v, want ok %v", tc.update, err, tc.ok)
		}
	}
}

// Every enum reads its values back and refuses others.
func TestPlanEnumsJSON(t *testing.T) {
	read := func(raw string, v any) error { return json.Unmarshal([]byte(raw), v) }
	var state PlanState
	var reason HoldReason
	var step PlanStepMode
	var entry PlanEntryMode
	var event PlanEventMode
	var kind ProposeKind
	for _, ok := range []struct {
		raw string
		v   any
	}{
		{`"expired"`, &state}, {`"too_large"`, &reason}, {`"continue"`, &step}, {`"redraft"`, &entry}, {`"extraction"`, &event}, {`"split"`, &kind},
	} {
		if err := read(ok.raw, ok.v); err != nil {
			t.Errorf("%s: %v", ok.raw, err)
		}
	}
	for _, bad := range []any{&state, &reason, &step, &entry, &event, &kind} {
		if err := read(`"nope"`, bad); err == nil {
			t.Errorf("%T read nope", bad)
		}
		if err := read(`1`, bad); err == nil {
			t.Errorf("%T read a number", bad)
		}
	}
}

// A draft that does not read, or names no subgraph the list holds, adds
// nothing.
func TestMergeDraftSubgraphsLenient(t *testing.T) {
	list := func() []OntologyVersionSubgraph { return []OntologyVersionSubgraph{{Name: "core", Types: 1}} }
	for _, draft := range []string{``, `not json`, `{}`, `{"subgraphs": []}`, `{"subgraphs": [{"name": "sales", "digest": "x"}]}`} {
		if got := MergeDraftSubgraphs(list(), json.RawMessage(draft)); !reflect.DeepEqual(got, list()) {
			t.Errorf("%q merged %+v", draft, got)
		}
	}
	if got := MergeDraftSubgraphs(nil, json.RawMessage(`{"subgraphs": [{"name": "core", "digest": "x"}]}`)); got != nil {
		t.Errorf("a version declaring none got %+v", got)
	}
}
