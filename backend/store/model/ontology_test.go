package model

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestMappedSources(t *testing.T) {
	// A load reads the sources its mappings name: a nested mapping reads its
	// parent's, so it names none; each source once, sorted.
	t.Run("lists the sources mappings read", func(t *testing.T) {
		got, err := MappedSources(`
[mappings.offices]
source = "doc_b"
records = "/offices"
[mappings.office_visits]
parent = "offices"
records = "/visits"
[mappings.customers]
source = "src_1"
[mappings.orders]
source = "doc_b"
records = "/orders"
[extractions.docs]
documents = "all"
`)
		if err != nil || !slices.Equal(got, []string{"doc_b", "src_1"}) {
			t.Fatalf("MappedSources = (%v, %v)", got, err)
		}
		none, err := MappedSources(`[extractions.docs]` + "\n" + `documents = "all"`)
		if err != nil || len(none) != 0 {
			t.Fatalf("routes alone = (%v, %v)", none, err)
		}
	})
	// Mappings it can't read are an error, never "reads nothing".
	t.Run("refuses mappings it can't read", func(t *testing.T) {
		for name, toml := range map[string]string{
			"not TOML":              "[mappings",
			"mappings not a table":  `mappings = 1`,
			"a mapping not a table": "[mappings]\norders = 1",
			"a source not a string": "[mappings.orders]\nsource = 1",
		} {
			if _, err := MappedSources(toml); err == nil {
				t.Errorf("%s: no error", name)
			}
		}
	})
}

func ExampleOntologySubgraphs() {
	subgraphs, _ := OntologySubgraphs(`
[subgraphs.billing]
description = "Plans and invoices."
[types.Invoice]
subgraph = "billing"
`)
	fmt.Printf("%+v\n", subgraphs)
	whole, _ := OntologySubgraphs(`[types.Invoice]`)
	fmt.Println(whole == nil)
	// Output:
	// [{Name:billing Description:Plans and invoices. Types:1 Digest: Sources:[]}]
	// true
}

// sampleOntologyTOML is the sample company's ready-made draft, the
// contract's worked BEFORE.
func sampleOntologyTOML(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../onboarding/sample/acme.json")
	if err != nil {
		t.Fatal(err)
	}
	var def struct {
		OntologyTOML string `json:"ontology_toml"`
	}
	if err := json.Unmarshal(raw, &def); err != nil || def.OntologyTOML == "" {
		t.Fatalf("read the sample's ontology.toml: %v", err)
	}
	return def.OntologyTOML
}

// The sample declares no subgraph, and the worked split of it (the
// contract's AFTER: three subgraphs with a core) lists them in name order
// with their descriptions and how many types each holds. The split file is
// the sample's with only the subgraph tables and keys added.
func TestOntologySubgraphsOfTheWorkedSplit(t *testing.T) {
	before := sampleOntologyTOML(t)
	got, err := OntologySubgraphs(before)
	if err != nil || got != nil {
		t.Fatalf("the sample's subgraphs = %+v, %v, want none", got, err)
	}
	raw, err := os.ReadFile("testdata/acme_split.toml")
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, line := range strings.SplitAfter(string(raw), "\n") {
		if !strings.HasPrefix(line, "subgraph = ") {
			kept = append(kept, line)
		}
	}
	unsplit := strings.Join(kept, "")
	start, end := strings.Index(unsplit, "[subgraphs.billing]"), strings.Index(unsplit, "[types.Account]")
	if start < 0 || end < start || unsplit[:start]+unsplit[end:] != before {
		t.Fatal("testdata/acme_split.toml without its subgraphs is not the sample's ontology.toml")
	}
	got, err = OntologySubgraphs(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	want := []OntologyVersionSubgraph{
		{Name: "billing", Description: "Plans, subscriptions and invoices.", Types: 3},
		{Name: "core", Description: "Accounts, their contacts and tickets, and what was said and promised to them.", Types: 5},
		{Name: "usage", Description: "Each account's monthly product usage.", Types: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("subgraphs = %+v, want %+v", got, want)
	}
	stored, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	const answer = `[{"name":"billing","description":"Plans, subscriptions and invoices.","types":3},` +
		`{"name":"core","description":"Accounts, their contacts and tickets, and what was said and promised to them.","types":5},` +
		`{"name":"usage","description":"Each account's monthly product usage.","types":1}]`
	if string(stored) != answer {
		t.Fatalf("stored as %s, want %s", stored, answer)
	}
}

// The read is lenient: the ontology agent judges the file, so whatever is
// not a subgraph table is left out and nothing but a file that is not TOML
// is an error.
func TestOntologySubgraphsReadsLeniently(t *testing.T) {
	many := &strings.Builder{}
	for i := range 500 {
		fmt.Fprintf(many, "[subgraphs.s%03d]\ndescription = \"%d\"\n[types.T%03d]\nsubgraph = \"s%03d\"\n", i, i, i, i)
	}
	for _, tc := range []struct {
		name, toml string
		want       []OntologyVersionSubgraph
	}{
		{"an empty file", ``, nil},
		{"subgraphs is a number", "subgraphs = 3\n[types.A]\nsubgraph = \"core\"", nil},
		{"subgraphs is an array", `subgraphs = ["core"]`, nil},
		{"an empty subgraphs table", "[subgraphs]\n[types.A]", nil},
		{"a subgraph that is not a table", "[subgraphs]\ncore = \"everything\"\nbilling = { description = \"Invoices.\" }",
			[]OntologyVersionSubgraph{{Name: "billing", Description: "Invoices."}}},
		{"a description that is not a string", "[subgraphs.core]\ndescription = 3", []OntologyVersionSubgraph{{Name: "core"}}},
		{"a type naming an undeclared subgraph", "[subgraphs.core]\ndescription = \"All.\"\n[types.A]\nsubgraph = \"billing\"\n[types.B]\nsubgraph = \"core\"",
			[]OntologyVersionSubgraph{{Name: "core", Description: "All.", Types: 1}}},
		{"a type whose subgraph is not a string, and types that are not tables", "types = 3\n[subgraphs.core]", []OntologyVersionSubgraph{{Name: "core"}}},
		{"a type table with a subgraph of another kind", "[subgraphs.core]\n[types.A]\nsubgraph = [\"core\"]", []OntologyVersionSubgraph{{Name: "core"}}},
		{"only types count, not rules or links", "[subgraphs.core]\n[rules.r]\nsubgraph = \"core\"\n[links.l]\nsubgraph = \"core\"",
			[]OntologyVersionSubgraph{{Name: "core"}}},
		{"a subgraph named __proto__", "[subgraphs.__proto__]\ndescription = \"x\"\n[types.A]\nsubgraph = \"__proto__\"",
			[]OntologyVersionSubgraph{{Name: "__proto__", Description: "x", Types: 1}}},
		{"names sort by byte", "[subgraphs.b]\n[subgraphs.B]\n[subgraphs.a_1]\n[subgraphs.a]",
			[]OntologyVersionSubgraph{{Name: "B"}, {Name: "a"}, {Name: "a_1"}, {Name: "b"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := OntologySubgraphs(tc.toml)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, %v, want %+v", got, err, tc.want)
			}
		})
	}
	got, err := OntologySubgraphs(many.String())
	if err != nil || len(got) != 500 || !reflect.DeepEqual(got[0], OntologyVersionSubgraph{Name: "s000", Description: "0", Types: 1}) ||
		!reflect.DeepEqual(got[499], OntologyVersionSubgraph{Name: "s499", Description: "499", Types: 1}) {
		t.Fatalf("500 subgraphs: %d, first %+v, %v", len(got), got[:1], err)
	}
	for _, broken := range []string{"[subgraphs.core", "[subgraphs.core]\ndescription = ", "[types.A]\n[types.A]"} {
		if got, err := OntologySubgraphs(broken); err == nil || got != nil {
			t.Fatalf("%q read as %+v, %v, want an error", broken, got, err)
		}
	}
}
