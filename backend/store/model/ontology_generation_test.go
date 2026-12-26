package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func ExampleOntologyEdits() {
	edits := OntologyEdits{
		OntologyPut{ItemID: "rule.overdue", TOML: "[rules.overdue]"},
		OntologyRemove{ItemID: "constraint.old"},
	}
	raw, _ := json.Marshal(edits)
	fmt.Println(string(raw))
	var back OntologyEdits
	_ = json.Unmarshal(raw, &back)
	fmt.Println(back[0].Item(), back[1].Item())
	// Output:
	// [{"put":{"item_id":"rule.overdue","toml":"[rules.overdue]"}},{"remove":{"item_id":"constraint.old"}}]
	// rule.overdue constraint.old
}

func TestOntologyEdits(t *testing.T) {
	edits := OntologyEdits{OntologyPut{ItemID: "extraction.contracts", TOML: ""}, OntologyRemove{ItemID: "constraint.old"}}
	raw, err := json.Marshal(edits)
	if err != nil {
		t.Fatal(err)
	}
	var got OntologyEdits
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != edits[0] || got[1] != edits[1] {
		t.Fatalf("%#v", got)
	}
	if raw, _ := json.Marshal(OntologyEdits{}); string(raw) != `[]` {
		t.Fatalf("no edits = %s", raw)
	}
	if _, err := json.Marshal(OntologyEdits{nil}); err == nil {
		t.Fatal("wrote a nil edit")
	}
	for _, raw := range []string{
		`{`, `{}`, `[null]`, `[{}]`, `[{"put":"wrong"}]`, `[{"put":{"item_id":"rule.x"}}]`, `[{"put":{"toml":"x"}}]`,
		`[{"remove":{"item_id":"rule.x","toml":""}}]`, `[{"remove":{}}]`, `[{"unknown":{"item_id":"rule.x"}}]`,
		`[{"put":{"item_id":"rule.x","toml":""},"remove":{"item_id":"rule.x"}}]`, `[{"put":{"item_id":"rule.x","toml":"","extra":1}}]`,
	} {
		var edits OntologyEdits
		if err := json.Unmarshal([]byte(raw), &edits); err == nil {
			t.Errorf("accepted %s as %#v", raw, edits)
		}
	}
}

// workedPartition is the L2 contract's worked split (section 3.2), as the REST
// body, the MCP payload, the stored input and the engine's partition write it.
const workedPartition = `{
  "subgraphs": {
    "core":    { "description": "Accounts, their contacts and tickets, and what was said and promised to them.", "exports": ["Account"] },
    "billing": { "description": "Plans, subscriptions and invoices.", "uses": ["core"] },
    "usage":   { "description": "Each account's monthly product usage.", "uses": ["core"] }
  },
  "homes": {
    "types": { "Account": "core", "Contact": "core", "Ticket": "core", "Conversation": "core", "Commitment": "core",
               "Plan": "billing", "Subscription": "billing", "Invoice": "billing", "MonthlyUsage": "usage" }
  }
}`

func ExampleOntologyPartition() {
	revision := OntologyRevision{ParentVersionID: "v1", DryRun: true, Change: OntologyPartition{
		Subgraphs: map[string]OntologySubgraphPlan{"core": {Description: "Accounts."}, "billing": {Description: "Invoices.", Uses: []string{"core"}}},
		Homes:     OntologyHomes{Types: map[string]string{"Account": "core", "Invoice": "billing"}},
	}}
	raw, _ := json.Marshal(revision)
	fmt.Println(string(raw))
	var back OntologyRevision
	_ = json.Unmarshal(raw, &back)
	fmt.Println(back.Split(), back.DryRun)
	// Output:
	// {"parent_version_id":"v1","partition":{"subgraphs":{"billing":{"description":"Invoices.","uses":["core"]},"core":{"description":"Accounts."}},"homes":{"types":{"Account":"core","Invoice":"billing"}}},"dry_run":true}
	// true true
}

func TestOntologyRevision(t *testing.T) {
	// The worked partition writes the contract's JSON: no key added, none
	// left out (subgraphs without uses or exports, homes with types only).
	// Only the order of a map's keys differs: Go writes them sorted.
	var worked OntologyPartition
	if err := json.Unmarshal([]byte(workedPartition), &worked); err != nil {
		t.Fatal(err)
	}
	if len(worked.Subgraphs) != 3 || worked.Subgraphs["billing"].Uses[0] != "core" || worked.Homes.Types["MonthlyUsage"] != "usage" || worked.Homes.Rules != nil {
		t.Fatalf("read %+v", worked)
	}
	raw, err := json.Marshal(worked)
	var contract, written any
	_ = json.Unmarshal([]byte(workedPartition), &contract)
	if err != nil || json.Unmarshal(raw, &written) != nil || !reflect.DeepEqual(written, contract) {
		t.Fatalf("worked partition = %s, %v\nwant %s", raw, err, workedPartition)
	}

	// Both arms round-trip.
	for name, revision := range map[string]OntologyRevision{
		"edits":     {ParentVersionID: "v1", Change: OntologyEdits{OntologyRemove{ItemID: "rule.old"}}},
		"partition": {ParentVersionID: "v1", DryRun: true, Change: worked},
	} {
		raw, err := json.Marshal(revision)
		if err != nil {
			t.Fatal(err)
		}
		var back OntologyRevision
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if again, _ := json.Marshal(back); !bytes.Equal(again, raw) || back.Split() != (name == "partition") || back.DryRun != revision.DryRun {
			t.Fatalf("%s: %s read back as %s", name, raw, again)
		}
	}
	// Empty plans write objects, and an empty partition is still one.
	if raw, _ := json.Marshal(OntologyRevision{Change: OntologyPartition{}}); string(raw) != `{"parent_version_id":"","partition":{"subgraphs":{},"homes":{"types":{}}},"dry_run":false}` {
		t.Fatalf("empty partition = %s", raw)
	}
	if _, err := json.Marshal(OntologyRevision{ParentVersionID: "v1"}); err == nil {
		t.Fatal("wrote a revision with no change")
	}

	// A list's rows: neither key is no edits; a partition without its plan
	// is still a split.
	for raw, split := range map[string]bool{
		`{"parent_version_id":"v1","dry_run":true}`:                   false,
		`{"parent_version_id":"v1","partition":{},"dry_run":true}`:    true,
		`{"parent_version_id":"v1","edits":null,"dry_run":false}`:     false,
		`{"parent_version_id":"v1","partition":null,"dry_run":false}`: true,
	} {
		var r OntologyRevision
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if r.Split() != split || r.ParentVersionID != "v1" || r.Change == nil {
			t.Fatalf("%s read as %+v", raw, r)
		}
		if edits, ok := r.Change.(OntologyEdits); ok && len(edits) != 0 {
			t.Fatalf("%s read edits %v", raw, edits)
		}
	}

	// Both keys, an unknown key at any depth of the partition, or edits that
	// don't read, are refused.
	for _, raw := range []string{
		`{"parent_version_id":"v1","edits":[],"partition":{}}`,
		`{"parent_version_id":"v1","edits":[{"remove":{"item_id":"rule.x"}}],"partition":{"subgraphs":{}}}`,
		`{"parent_version_id":"v1","partition":{"subgraphs":{},"homes":{"types":{}},"eval":{}}}`,
		`{"parent_version_id":"v1","partition":{"subgraphs":{"core":{"description":"x","owner":"me"}}}}`,
		`{"parent_version_id":"v1","partition":{"homes":{"types":{},"links":{}}}}`,
		`{"parent_version_id":"v1","partition":{"subgraphs":[]}}`,
		`{"parent_version_id":"v1","partition":"core"}`,
		`{"parent_version_id":"v1","edits":[{}]}`,
		`{"parent_version_id":"v1","edits":{}}`,
	} {
		var r OntologyRevision
		if err := json.Unmarshal([]byte(raw), &r); err == nil {
			t.Errorf("accepted %s as %+v", raw, r)
		}
	}
}

// A question reads and writes as the ontology agent does: its recommended
// answer named default, and header and default null for none.
func TestOntologyQuestionJSON(t *testing.T) {
	for _, raw := range []string{
		`{"id":"Q1","items":["type.Customer"],"header":"Customers","text":"Is a customer an account?",` +
			`"options":[{"label":"An account","description":"One per billing account"},{"label":"A person"}],"multiple":false,"default":"An account","blocking":true}`,
		`{"id":"Q2","items":[],"header":null,"text":"Which sources?","options":[{"label":"Stripe"},{"label":"Documents"}],"multiple":true,"default":null,"blocking":false}`,
		`{"id":"Q3","items":[],"header":null,"text":"Which currency?","options":[],"multiple":false,"default":"GBP","blocking":false}`,
	} {
		var q OntologyQuestion
		if err := json.Unmarshal([]byte(raw), &q); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		back, err := json.Marshal(q)
		if err != nil || string(back) != raw {
			t.Errorf("%s wrote back as %s (%v)", raw, back, err)
		}
	}
	var q OntologyQuestion
	_ = json.Unmarshal([]byte(`{"id":"Q3","items":[],"text":"Which currency?","default":"GBP","blocking":false}`), &q)
	if q.Choice != nil || q.Recommended != "GBP" || q.Items == nil {
		t.Errorf("a free answer with suggested words: %+v", q)
	}
	for _, bad := range []string{
		`{"id":"Q1","items":[],"text":"Which?","options":[],"multiple":true,"blocking":true}`,
		`{"id":"Q1","items":[],"text":"Which?","options":[{"label":"A"},{"label":"B"}],"default":"C","blocking":true}`,
		`{"id":"Q1","items":[],"text":"Which?","options":[{"label":"A"}],"blocking":true}`,
		`{"id":"","items":[],"text":"Which?","blocking":true}`,
	} {
		if err := json.Unmarshal([]byte(bad), &q); err == nil {
			t.Errorf("%s read as %+v", bad, q)
		}
	}
}
