package ontologyagent

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/automation/suggest"
	"github.com/helixdb/helix-foundry/backend/sample"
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
	split, err := os.ReadFile("../store/model/testdata/acme_split.toml")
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
		was, err := BaseOf(before)
		if err != nil {
			t.Fatal(err)
		}
		got, err := BaseOf(after)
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
		was, err := MappedSources(before.MappingsTOML)
		if err != nil || len(was) != len(sample.Tables) {
			t.Fatalf("whole: %v, %v", was, err)
		}
		if got, err := MappedSources(after.MappingsTOML); err != nil || !reflect.DeepEqual(got, was) {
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
