package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/automation/suggest"
	"github.com/helixdb/helix-foundry/backend/onboarding/sample"
	"github.com/helixdb/helix-foundry/backend/ontology/engine/contracttest"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// splitSample is the sample company's draft twice: whole (the contract's
// worked BEFORE), and split into three subgraphs (its AFTER), as the engine
// stores a split: ontology.toml gains its `[subgraphs.*]` tables and
// `subgraph` keys, the draft a `subgraph.<name>` item each and the same key
// in the items that have a home, and mappings.toml nothing.
func splitSample(t *testing.T) (before, after Definition) {
	t.Helper()
	sources := map[string]string{}
	for _, table := range sample.Tables {
		sources[table] = TableSourceID("conn-1", table)
	}
	raw, err := sample.Draft(sample.Acme, sources, "set-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &before); err != nil {
		t.Fatal(err)
	}
	split, err := os.ReadFile("../../store/model/testdata/acme_split.toml")
	if err != nil {
		t.Fatal(err)
	}
	after = before
	after.OntologyTOML = string(split)
	var view map[string]any
	if err := json.Unmarshal(before.Draft, &view); err != nil {
		t.Fatal(err)
	}
	items := view["draft"].(map[string]any)["items"].(map[string]any)
	// Each table of the split file by its header, to carry into the draft.
	tables := map[string]string{}
	for _, table := range strings.Split(string(split), "\n\n") {
		header, _, _ := strings.Cut(table, "\n")
		tables[strings.Trim(header, "[]")] = strings.TrimSuffix(table, "\n")
	}
	for id, item := range items {
		kind, name, _ := strings.Cut(id, ".")
		if table, ok := tables[kind+"s."+name]; ok && strings.Contains(table, "\nsubgraph = ") {
			item.(map[string]any)["toml"] = table
		}
	}
	for _, name := range []string{"billing", "core", "usage"} {
		items["subgraph."+name] = map[string]any{
			"toml": tables["subgraphs."+name], "status": "proposed", "rationale": "", "serves": []any{}, "basis": nil,
		}
	}
	if after.Draft, err = json.Marshal(view); err != nil {
		t.Fatal(err)
	}
	return before, after
}

// Every Go reader of a version's files answers the same for a split version
// as for the version it splits: each reads the keys it knows and ignores
// `[subgraphs.*]` and `subgraph`, which only the ontology agent judges. A
// reader that refused an unknown key would fail a split ontology's loads,
// reviews and suggestions.
func TestReadersIgnoreSubgraphs(t *testing.T) {
	before, after := splitSample(t)
	if after.MappingsTOML != before.MappingsTOML {
		t.Fatal("a split changes no byte of mappings.toml")
	}
	declared, err := model.OntologySubgraphs(after.OntologyTOML)
	if err != nil || len(declared) != 3 {
		t.Fatalf("the split declares %+v, %v", declared, err)
	}

	t.Run("StatesLink", func(t *testing.T) {
		for _, link := range []string{"discussed", "subscription_of", "usage_of", "no_such_link"} {
			for _, set := range []string{"set-1", "set-2"} {
				was := StatesLink(before.OntologyTOML, before.MappingsTOML, link, set)
				if got := StatesLink(after.OntologyTOML, after.MappingsTOML, link, set); got != was {
					t.Fatalf("%s for %s: %v split, %v whole", link, set, got, was)
				}
			}
		}
		if !StatesLink(after.OntologyTOML, after.MappingsTOML, "discussed", "set-1") {
			t.Fatal("the split sample no longer routes discussed for its set")
		}
	})
	t.Run("model.FoundryDecisionTypes", func(t *testing.T) {
		was, err := model.FoundryDecisionTypes(before.OntologyTOML)
		if err != nil || len(was) != 9 {
			t.Fatalf("whole: %d types, %v", len(was), err)
		}
		got, err := model.FoundryDecisionTypes(after.OntologyTOML)
		if err != nil || !reflect.DeepEqual(got, was) {
			t.Fatalf("split: %+v, %v, want %+v", got, err, was)
		}
	})
	t.Run("model.FoundryOneValuedLink", func(t *testing.T) {
		for _, link := range []string{"contact_at", "discussed", "subscription_of", "no_such_link"} {
			was, err := model.FoundryOneValuedLink(before.OntologyTOML, link)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := model.FoundryOneValuedLink(after.OntologyTOML, link); err != nil || got != was {
				t.Fatalf("%s: %v, %v split, %v whole", link, got, err, was)
			}
		}
		if one, _ := model.FoundryOneValuedLink(after.OntologyTOML, "contact_at"); !one {
			t.Fatal("contact_at holds one value in the sample")
		}
	})
	t.Run("suggest.VersionOf", func(t *testing.T) {
		wholeRaw, _ := json.Marshal(before)
		splitRaw, _ := json.Marshal(after)
		was := suggest.VersionOf(model.OntologyFormatAgentBundle, wholeRaw)
		if len(was.Types) != 9 || len(was.Links) != 11 || len(was.Questions) == 0 {
			t.Fatalf("whole: %d types, %d links, %d questions", len(was.Types), len(was.Links), len(was.Questions))
		}
		if got := suggest.VersionOf(model.OntologyFormatAgentBundle, splitRaw); !reflect.DeepEqual(got, was) {
			t.Fatalf("split: %+v, want %+v", got, was)
		}
	})
	t.Run("BaseOf", func(t *testing.T) {
		was, err := BaseOf(before, false)
		if err != nil {
			t.Fatal(err)
		}
		got, err := BaseOf(after, false)
		if err != nil {
			t.Fatalf("a split version is no base: %v", err)
		}
		if got.Version != was.Version || got.OntologyTOML != after.OntologyTOML || got.MappingsTOML != was.MappingsTOML {
			t.Fatalf("base version %q (whole %q), or its files are not the version's", got.Version, was.Version)
		}
		ids := func(b *Base) []string {
			var review struct {
				Items []struct {
					ID   string `json:"id"`
					TOML string `json:"toml"`
				} `json:"items"`
			}
			if err := json.Unmarshal([]byte(b.ReviewJSON), &review); err != nil {
				t.Fatal(err)
			}
			out := make([]string, len(review.Items))
			for i, item := range review.Items {
				out[i] = item.ID
				if kind, _, _ := strings.Cut(item.ID, "."); kind == "subgraph" && !strings.HasPrefix(item.TOML, "[subgraphs.") {
					t.Fatalf("item %s carries %q", item.ID, item.TOML)
				}
			}
			return out
		}
		whole, split := ids(was), ids(got)
		var rest []string
		for _, id := range split {
			if !strings.HasPrefix(id, "subgraph.") {
				rest = append(rest, id)
			}
		}
		if len(split) != len(whole)+3 || !reflect.DeepEqual(rest, whole) {
			t.Fatalf("the split base holds %d items, the whole one %d: want the same and one a subgraph", len(split), len(whole))
		}
	})
	// The readers of mappings.toml read the same bytes, so the same things.
	t.Run("ParseDocumentRoutes", func(t *testing.T) {
		was, err := ParseDocumentRoutes(before.MappingsTOML)
		if err != nil || !was.Routes("set-1") {
			t.Fatalf("whole: %+v, %v", was, err)
		}
		if got, err := ParseDocumentRoutes(after.MappingsTOML); err != nil || !reflect.DeepEqual(got, was) {
			t.Fatalf("split: %+v, %v", got, err)
		}
	})
	t.Run("ParseEnrichments", func(t *testing.T) {
		was, err := ParseEnrichments(before.MappingsTOML)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := ParseEnrichments(after.MappingsTOML); err != nil || !reflect.DeepEqual(got, was) {
			t.Fatalf("split: %+v, %v, want %+v", got, err, was)
		}
	})
	t.Run("MappedSources and MappedColumns", func(t *testing.T) {
		was, err := model.MappedSources(before.MappingsTOML)
		if err != nil || len(was) != len(sample.Tables) {
			t.Fatalf("whole: %v, %v", was, err)
		}
		if got, err := model.MappedSources(after.MappingsTOML); err != nil || !reflect.DeepEqual(got, was) {
			t.Fatalf("split: %v, %v", got, err)
		}
		snaps := snapshotStore{"invoices.jsonl.gz": {{"invoice_id": "I-1", "amount_usd": 10}}}
		columns, err := MappedColumns(context.Background(), &columnStore{}, snaps, "ws-1", before.MappingsTOML)
		want := map[string][]string{TableSourceID("conn-1", "invoices"): {"amount_usd", "invoice_id"}}
		if err != nil || !reflect.DeepEqual(columns, want) {
			t.Fatalf("whole: %v, %v", columns, err)
		}
		if got, err := MappedColumns(context.Background(), &columnStore{}, snaps, "ws-1", after.MappingsTOML); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("split: %v, %v", got, err)
		}
	})
}

// A split differs from its parent in membership alone, both ways; any other
// change to either file is not membership.
func TestMembershipOnly(t *testing.T) {
	before, after := splitSample(t)
	whole := ReviseDefinition{OntologyTOML: before.OntologyTOML, MappingsTOML: before.MappingsTOML}
	split := ReviseDefinition{OntologyTOML: after.OntologyTOML, MappingsTOML: after.MappingsTOML}
	if err := MembershipOnly(whole, split); err != nil {
		t.Fatal(err)
	}
	if err := MembershipOnly(split, whole); err != nil {
		t.Fatal(err)
	}
	changed := func(of ReviseDefinition, old, new string, mappings bool) ReviseDefinition {
		t.Helper()
		text := &of.OntologyTOML
		if mappings {
			text = &of.MappingsTOML
		}
		if !strings.Contains(*text, old) {
			t.Fatalf("no %q to change", old)
		}
		*text = strings.Replace(*text, old, new, 1)
		return of
	}
	for name, tc := range map[string]struct {
		revised ReviseDefinition
		want    MembershipChange
	}{
		"a changed prop":   {changed(split, `segment = "string"`, `segment = "integer"`, false), MembershipOntology},
		"a changed key":    {changed(split, `key = ["account_id"]`, `key = ["account_name"]`, false), MembershipOntology},
		"a mapping byte":   {changed(split, "\n", "\n\n", true), MembershipMappings},
		"a link's home":    {changed(split, "[links.on_plan]\n", "[links.on_plan]\nsubgraph = \"billing\"\n", false), MembershipOntology},
		"a new top table":  {changed(split, "[subgraphs.billing]", "[layout]\nx = 1\n\n[subgraphs.billing]", false), MembershipOntology},
		"a file not TOML":  {ReviseDefinition{OntologyTOML: "[types.Plan", MappingsTOML: split.MappingsTOML}, MembershipOntology},
		"a type taken out": {changed(split, "[types.Plan]\n", "[types.Plan2]\n", false), MembershipOntology},
	} {
		t.Run(name, func(t *testing.T) {
			var got MembershipChange
			if err := MembershipOnly(whole, tc.revised); !errors.As(err, &got) || got != tc.want {
				t.Fatalf("MembershipOnly = %v, want %s", err, tc.want)
			}
		})
	}
	// A parent that doesn't read proves nothing either.
	if err := MembershipOnly(ReviseDefinition{OntologyTOML: "=", MappingsTOML: split.MappingsTOML}, split); !errors.Is(err, MembershipOntology) {
		t.Fatalf("unreadable parent: %v", err)
	}
}

func ExampleMembershipOnly() {
	parent := ReviseDefinition{OntologyTOML: "[types.Plan]\nkey = [\"id\"]\n", MappingsTOML: "ontology = \"draft\"\n"}
	split := ReviseDefinition{
		OntologyTOML: "[subgraphs.billing]\ndescription = \"Plans.\"\n\n[types.Plan]\nsubgraph = \"billing\"\nkey = [\"id\"]\n",
		MappingsTOML: parent.MappingsTOML,
	}
	fmt.Println(MembershipOnly(parent, split))
	split.OntologyTOML = strings.Replace(split.OntologyTOML, `["id"]`, `["name"]`, 1)
	fmt.Println(MembershipOnly(parent, split))
	// Output:
	// <nil>
	// the revision changed ontology beyond subgraph membership
}

// A partition goes to the engine as the request's second arm: the definition
// and the plan, and nothing a measurement needs.
func TestRevisePartitionRequest(t *testing.T) {
	_, after := splitSample(t)
	partition := model.OntologyPartition{
		Subgraphs: map[string]model.OntologySubgraphPlan{
			"core":    {Description: "Accounts, their contacts and tickets, and what was said and promised to them.", Exports: []string{"Account"}},
			"billing": {Description: "Plans, subscriptions and invoices.", Uses: []string{"core"}},
			"usage":   {Description: "Each account's monthly product usage.", Uses: []string{"core"}},
		},
		Homes: model.OntologyHomes{Types: map[string]string{"Account": "core", "Plan": "billing"}, Rules: map[string]string{"renewal_due": "billing"}},
	}
	request := ReviseRequest{Definition: ReviseDefinition{OntologyTOML: after.OntologyTOML, MappingsTOML: after.MappingsTOML,
		DraftJSON: string(after.Draft), QuestionsJSON: string(after.Questions)}, Change: partition}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := contracttest.Validate(t, contracttest.Schema(t, "revise_request.json"), raw); err != nil {
		t.Fatal(err)
	}
	var sent map[string]json.RawMessage
	_ = json.Unmarshal(raw, &sent)
	if len(sent) != 2 || sent["definition"] == nil || sent["partition"] == nil {
		t.Fatalf("sent %s", raw)
	}
	var back ReviseRequest
	if err := json.Unmarshal(raw, &back); err != nil || !reflect.DeepEqual(back.Change, request.Change) || back.Definition != request.Definition {
		t.Fatalf("read back %+v, %v", back, err)
	}
	// A partition measures nothing: an evaluation or columns beside it is refused.
	for _, bad := range []ReviseRequest{
		{Definition: request.Definition, Change: partition, Eval: &ReviseEval{Load: "load"}},
		{Definition: request.Definition, Change: partition, Columns: map[string][]string{}},
		{Definition: request.Definition},
	} {
		if raw, err := json.Marshal(bad); err == nil {
			t.Fatalf("sent %s", raw)
		}
	}
	for _, raw := range []string{
		`{"definition":{},"edits":[],"partition":{"subgraphs":{},"homes":{"types":{}}}}`,
		`{"definition":{}}`,
		`{"definition":{},"partition":{"subgraphs":{},"homes":{"types":{}}},"eval":{"load":"x"}}`,
		`{"definition":{},"partition":{"subgraphs":{},"homes":{"types":{}}},"columns":{}}`,
		`{"definition":{},"partition":{"subgraphs":{},"homes":{"types":{}},"origin":"user"}}`,
	} {
		var r ReviseRequest
		if err := json.Unmarshal([]byte(raw), &r); err == nil {
			t.Fatalf("read %s as %+v", raw, r)
		}
	}
	// The schema refuses what the request type refuses to send.
	for _, raw := range []string{
		`{"definition":{"ontology_toml":"","mappings_toml":"","draft_json":"{}","questions_json":"[]"},"partition":{"subgraphs":{},"homes":{"types":{}}},"origin":"user"}`,
		`{"definition":{"ontology_toml":"","mappings_toml":"","draft_json":"{}","questions_json":"[]"},"edits":[],"partition":{"subgraphs":{},"homes":{"types":{}}}}`,
	} {
		if err := contracttest.Validate(t, contracttest.Schema(t, "revise_request.json"), []byte(raw)); err == nil {
			t.Fatalf("the schema accepted %s", raw)
		}
	}
}
