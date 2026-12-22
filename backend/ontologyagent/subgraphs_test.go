package ontologyagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func ExampleReadSubgraphMembers() {
	members, err := ReadSubgraphMembers(Definition{
		OntologyTOML: `
[subgraphs.billing]
description = "Invoices."
[types.Invoice]
subgraph = "billing"
description = "A bill."
`,
		MappingsTOML: `
[mappings.invoices]
source = "src_1"
[mappings.invoices.bind.invoice]
type = "Invoice"
props = { total = "total" }
missing = "create"
`,
	})
	if err != nil {
		panic(err)
	}
	billing, _ := members.Member("billing")
	fmt.Println(billing.Types, billing.Mappings, billing.Sources)
	// Output: [Invoice] [invoices] [src_1]
}

func ExampleSubgraphMembers_Closure() {
	members, err := ReadSubgraphMembers(Definition{OntologyTOML: `
[subgraphs.core]
description = "Accounts."
exports = ["Account"]
[subgraphs.billing]
description = "Invoices."
uses = ["core"]
[subgraphs.usage]
description = "Usage."
uses = ["billing"]
[subgraphs.ops]
description = "Runbooks."
[types.Account]
subgraph = "core"
description = "A customer."
[types.Invoice]
subgraph = "billing"
description = "A bill."
[types.Month]
subgraph = "usage"
description = "A month of usage."
[types.Runbook]
subgraph = "ops"
description = "A runbook."
`})
	if err != nil {
		panic(err)
	}
	fmt.Println(members.Closure([]string{"billing"}))
	fmt.Println(members.Closure([]string{"core"}))
	fmt.Println(members.Closure([]string{"ops", "nowhere"}))
	// Output:
	// [billing core usage]
	// [billing core usage]
	// [ops]
}

// subgraphCases is the engine's case table, as testdata/subgraph_cases.json
// holds it: what of it the reader is held to.
type subgraphCases struct {
	Contract string `json:"contract"`
	Files    []struct {
		Name         string `json:"name"`
		OntologyTOML string `json:"ontology_toml"`
		MappingsTOML string `json:"mappings_toml"`
		Layout       *struct {
			Subgraphs []struct {
				Name    string    `json:"name"`
				Uses    []string  `json:"uses"`
				Types   int       `json:"types"`
				Sources *[]string `json:"sources"`
			} `json:"subgraphs"`
			Homes struct {
				Types       map[string]string  `json:"types"`
				Mappings    map[string]*string `json:"mappings"`
				Extractions map[string]*string `json:"extractions"`
			} `json:"homes"`
		} `json:"layout"`
		Findings []struct {
			Boundary string  `json:"boundary"`
			ItemID   *string `json:"item_id"`
		} `json:"findings"`
	} `json:"files"`
}

func readSubgraphCases(t *testing.T) subgraphCases {
	t.Helper()
	raw, err := os.ReadFile("testdata/subgraph_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases subgraphCases
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

// The reader homes every mapping and route of every layout the engine's
// case table holds as the engine does, says each subgraph's sources as it
// does, reads a whole file as nil, and refuses every file the engine
// refuses, with the engine's boundaries in its order.
func TestReadSubgraphMembersHoldsToTheCaseTable(t *testing.T) {
	cases := readSubgraphCases(t)
	layouts, refusals := 0, 0
	for _, c := range cases.Files {
		t.Run(c.Name, func(t *testing.T) {
			members, err := ReadSubgraphMembers(Definition{OntologyTOML: c.OntologyTOML, MappingsTOML: c.MappingsTOML})
			if len(c.Findings) > 0 {
				refusals++
				var refused *SubgraphsRefusedError
				if !errors.As(err, &refused) || members != nil {
					t.Fatalf("read %+v, %v; want refused", members, err)
				}
				var want []SubgraphFinding
				for _, f := range c.Findings {
					want = append(want, SubgraphFinding{ReviseBoundary(f.Boundary), deref(f.ItemID)})
				}
				if !reflect.DeepEqual(refused.Findings, want) {
					t.Fatalf("findings\n%+v\nwant\n%+v", refused.Findings, want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.Layout == nil {
				if members != nil {
					t.Fatalf("a whole file read as %+v", members.Members())
				}
				return
			}
			layouts++
			got := members.Members()
			if len(got) != len(c.Layout.Subgraphs) {
				t.Fatalf("%d subgraphs, want %d", len(got), len(c.Layout.Subgraphs))
			}
			for i, want := range c.Layout.Subgraphs {
				member := got[i]
				if member.Name != want.Name || !slices.Equal(member.Uses, want.Uses) || len(member.Types) != want.Types {
					t.Fatalf("subgraph %d is %+v, want %+v", i, member, want)
				}
				if want.Sources != nil && !slices.Equal(member.Sources, *want.Sources) {
					t.Fatalf("%s reads %q, want %q", member.Name, member.Sources, *want.Sources)
				}
				for _, ty := range member.Types {
					if c.Layout.Homes.Types[ty] != member.Name {
						t.Fatalf("type %s is in %s, want %s", ty, member.Name, c.Layout.Homes.Types[ty])
					}
				}
			}
			homes := func(of func(SubgraphMember) []string) map[string]*string {
				out := map[string]*string{}
				for _, member := range got {
					for _, name := range of(member) {
						if out[name] != nil {
							t.Fatalf("%s is in %s and %s", name, *out[name], member.Name)
						}
						out[name] = &member.Name
					}
				}
				return out
			}
			for what, check := range map[string]struct {
				got, want map[string]*string
			}{
				"mapping": {homes(func(m SubgraphMember) []string { return m.Mappings }), c.Layout.Homes.Mappings},
				"route":   {homes(func(m SubgraphMember) []string { return m.Routes }), c.Layout.Homes.Extractions},
			} {
				for name, want := range check.want {
					if deref(check.got[name]) != deref(want) {
						t.Fatalf("%s %s is in %q, want %q", what, name, deref(check.got[name]), deref(want))
					}
				}
				for name := range check.got {
					if _, ok := check.want[name]; !ok {
						t.Fatalf("%s %s is no %s of the file", what, name, what)
					}
				}
			}
		})
	}
	if layouts == 0 || refusals == 0 {
		t.Fatalf("%d layouts and %d refusals: the table lost its cases", layouts, refusals)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// The acme split reads as its parts: sources from its real source ids,
// every mapped source once, and its route reading every set.
func TestReadSubgraphMembersOfTheSampleSplit(t *testing.T) {
	before, after := splitSample(t)
	if members, err := ReadSubgraphMembers(before); err != nil || members != nil {
		t.Fatalf("the whole sample reads as %+v, %v", members, err)
	}
	members, err := ReadSubgraphMembers(after)
	if err != nil {
		t.Fatal(err)
	}
	all, err := model.MappedSources(after.MappingsTOML)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(members.MappedSources(), all) {
		t.Fatalf("mapped %q, want %q", members.MappedSources(), all)
	}
	var homed []string
	for _, member := range members.Members() {
		homed = append(homed, member.Sources...)
	}
	if !slices.Equal(sortedSet(homed), all) {
		t.Fatalf("the subgraphs read %q, the version %q", sortedSet(homed), all)
	}
	core, _ := members.Member("core")
	if len(core.Routes) != 1 || len(core.Sets) != 0 || !core.AllSets {
		t.Fatalf("core routes %q to %q (all %v)", core.Routes, core.Sets, core.AllSets)
	}
	usage, _ := members.Member("usage")
	if !slices.Equal(usage.Sources, []string{TableSourceID("conn-1", "product_usage")}) {
		t.Fatalf("usage reads %q", usage.Sources)
	}
}

// subgraphShapes is a split with one of each shape a writer may take.
const subgraphShapes = `
[subgraphs.core]
description = "Accounts."
exports = ["Account"]
[subgraphs.billing]
description = "Invoices."
uses = ["core"]
[types.Account]
subgraph = "core"
description = "A customer."
props = { account_id = "string", name = "string" }
key = ["account_id"]
[types.Invoice]
subgraph = "billing"
description = "A bill."
props = { invoice_id = "string", total = "float" }
key = ["invoice_id"]
[types.Line]
subgraph = "billing"
description = "A line of a bill."
props = { line_id = "string" }
key = ["line_id"]
[links.billed_to]
from = "Invoice"
to = "Account"
description = "The invoice bills the account."
[links.on_invoice]
from = "Line"
to = "Invoice"
description = "The line is on the invoice."
`

func TestReadSubgraphMembersHomesEachShape(t *testing.T) {
	members, err := ReadSubgraphMembers(Definition{OntologyTOML: subgraphShapes, MappingsTOML: `
[mappings.accounts]
source = "src_accounts"
[mappings.accounts.bind.account]
type = "Account"
props = { name = "name" }
missing = "create"

# A second subgraph reads the same table.
[mappings.account_invoices]
source = "src_accounts"
links = [{ link = "billed_to", from = "invoice", to = "account" }]
[mappings.account_invoices.bind.invoice]
type = "Invoice"
missing = "create"
[mappings.account_invoices.bind.account]
type = "Account"
missing = "report"

# Nested under core's mapping, homed by its own writes: it reads its parent's source.
[mappings.lines]
parent = "accounts"
records = "/lines"
links = [{ link = "on_invoice", from = "line", to = "invoice" }]
[mappings.lines.bind.line]
type = "Line"
props = { line_id = "id" }
missing = "create"
[mappings.lines.bind.invoice]
type = "Invoice"
missing = "report"

# Nested twice: still the root's source.
[mappings.line_notes]
parent = "lines"
[mappings.line_notes.bind.line]
type = "Line"
props = { line_id = "id" }

# Only looks up: no subgraph's, but a mapped source.
[mappings.checks]
source = "src_checks"
[mappings.checks.bind.account]
type = "Account"
missing = "report"

# A parent that loops reads nothing.
[mappings.loop_a]
parent = "loop_b"
[mappings.loop_b]
parent = "loop_a"

[extractions.notes]
documents = "all"
[extractions.notes.types.Account]
props = ["name"]

[extractions.letters]
documents = ["set-2", "set-1"]
links = ["billed_to"]
[extractions.letters.types.Account]

[extractions.more_letters]
documents = ["set-1"]
[extractions.more_letters.types.Invoice]
create = true

# Resolves only: it writes nothing.
[extractions.mentions]
documents = ["set-9"]
[extractions.mentions.types.Account]
`})
	if err != nil {
		t.Fatal(err)
	}
	want := []SubgraphMember{
		{
			Name: "billing", Uses: []string{"core"}, Types: []string{"Invoice", "Line"},
			Mappings: []string{"account_invoices", "line_notes", "lines"},
			Sources:  []string{"src_accounts"},
			Routes:   []string{"letters", "more_letters"}, Sets: []string{"set-1", "set-2"},
		},
		{
			Name: "core", Uses: nil, Types: []string{"Account"},
			Mappings: []string{"accounts"}, Sources: []string{"src_accounts"},
			Routes: []string{"notes"}, AllSets: true,
		},
	}
	if got := members.Members(); !reflect.DeepEqual(got, want) {
		t.Fatalf("members\n%+v\nwant\n%+v", got, want)
	}
	if got := members.MappedSources(); !slices.Equal(got, []string{"src_accounts", "src_checks"}) {
		t.Fatalf("mapped %q", got)
	}
	if _, ok := members.Member("nowhere"); ok {
		t.Fatal("an undeclared subgraph is a member")
	}
	// Every accessor hands out a copy.
	billing, _ := members.Member("billing")
	billing.Sources[0], billing.Uses[0] = "changed", "changed"
	got := members.Members()
	got[0].Types[0] = "changed"
	members.MappedSources()[0] = "changed"
	if again := members.Members(); !reflect.DeepEqual(again, want) || members.MappedSources()[0] != "src_accounts" {
		t.Fatalf("a copy changed the members: %+v", again)
	}
}

func TestReadSubgraphMembersRefuses(t *testing.T) {
	split := `
[subgraphs.core]
description = "Accounts."
[types.Account]
subgraph = "core"
description = "A customer."
`
	route := func(documents string) string {
		return "[extractions.notes]\n" + documents + "\n[extractions.notes.types.Account]\ncreate = true\n"
	}
	for name, c := range map[string]struct {
		ontology, mappings string
		is                 error
		says               string
	}{
		"an ontology that isn't TOML":       {ontology: "[types", says: "read ontology"},
		"mappings that aren't TOML":         {ontology: split, mappings: "[mappings", says: "read mappings"},
		"documents that aren't a selector":  {ontology: split, mappings: route("documents = 3"), is: errRouteDocuments},
		"documents naming no set":           {ontology: split, mappings: route("documents = []"), is: errRouteDocuments},
		"documents that aren't set ids":     {ontology: split, mappings: route("documents = [1]"), is: errRouteDocuments},
		"documents in another word":         {ontology: split, mappings: route(`documents = "every"`), is: errRouteDocuments},
		"no documents":                      {ontology: split, mappings: route(""), is: errRouteDocuments},
		"a route homed nowhere is read too": {ontology: split, mappings: "[extractions.notes]\ndocuments = 2\n", is: errRouteDocuments},
	} {
		t.Run(name, func(t *testing.T) {
			members, err := ReadSubgraphMembers(Definition{OntologyTOML: c.ontology, MappingsTOML: c.mappings})
			if members != nil || err == nil || (c.is != nil && !errors.Is(err, c.is)) || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("read %+v, %v", members, err)
			}
		})
	}
	// A whole file names no subgraph; `subgraphs` that isn't a table, or is
	// empty, declares none.
	for _, whole := range []string{"[types.A]\ndescription = \"A.\"\n", "subgraphs = 3\n", "[subgraphs]\n"} {
		if members, err := ReadSubgraphMembers(Definition{OntologyTOML: whole}); members != nil || err != nil {
			t.Fatalf("%q reads %+v, %v", whole, members, err)
		}
	}
}

func TestSubgraphsRefusedErrorSaysItsFirstFindings(t *testing.T) {
	one := &SubgraphsRefusedError{Findings: []SubgraphFinding{{BoundaryTooManySubgraphs, ""}}}
	if got := one.Error(); got != "the version's subgraphs don't read: the ontology: too_many_subgraphs" {
		t.Fatal(got)
	}
	many := &SubgraphsRefusedError{Findings: []SubgraphFinding{
		{BoundaryNoSubgraph, "type.A"}, {BoundaryNoSubgraph, "type.B"}, {BoundaryNoSubgraph, "type.C"},
		{BoundaryNoSubgraph, "type.D"}, {BoundaryMore, ""},
	}}
	want := "the version's subgraphs don't read: type.A: no_subgraph, type.B: no_subgraph, type.C: no_subgraph and 2 more"
	if got := many.Error(); got != want {
		t.Fatal(got)
	}
}

// The engine lists at most 100 findings, then says how many more.
func TestListedFindingsCutsAtAHundred(t *testing.T) {
	var found []SubgraphFinding
	for i := range 103 {
		found = append(found, SubgraphFinding{BoundaryNoSubgraph, fmt.Sprintf("type.T%03d", 102-i)})
	}
	found = append(found, SubgraphFinding{BoundaryTooManySubgraphs, ""}, SubgraphFinding{BoundaryUsesCycle, "subgraph.a"})
	listed := listedFindings(found)
	if len(listed) != 101 || listed[100] != (SubgraphFinding{Boundary: BoundaryMore}) {
		t.Fatalf("listed %d, last %+v", len(listed), listed[len(listed)-1])
	}
	if listed[0].Boundary != BoundaryTooManySubgraphs || listed[1].ItemID != "subgraph.a" || listed[2].ItemID != "type.T000" {
		t.Fatalf("listed first %+v", listed[:3])
	}
}

func TestDatalogNames(t *testing.T) {
	for _, c := range []struct {
		datalog      string
		heads, reads []string
	}{
		{"covers(k, i) :- signed_with(k, c), billed_to(i, c).", []string{"covers"}, []string{"signed_with", "billed_to"}},
		{`due(s) :- Subscription(s), s.status != "paid(x)", s.ends <= date("2027-01-01"). % late(s)`, []string{"due"}, []string{"Subscription"}},
		{"a(x) :- b(x).\na(x) :- c(x), b(x).\n% d(x) :- e(x).\n:- f(x).", []string{"a"}, []string{"b", "c", "f"}},
		{`x(a) :- y(a), a.t >= datetime("2027"), a.n = "q\"(z)".`, []string{"x"}, []string{"y"}},
		{"no clause here", nil, nil},
	} {
		heads, reads := datalogNames(c.datalog)
		if !slices.Equal(heads, c.heads) || !slices.Equal(reads, c.reads) {
			t.Fatalf("%q: heads %q reads %q", c.datalog, heads, reads)
		}
	}
}

// listOf reads both shapes the TOML reader makes of an array.
func TestListOf(t *testing.T) {
	if got := listOf([]tomlTable{{"a": 1}}); len(got) != 1 {
		t.Fatal(got)
	}
	if got := listOf([]any{"a", 1}); len(got) != 2 {
		t.Fatal(got)
	}
	if got := listOf("a"); got != nil {
		t.Fatal(got)
	}
}

// A rule reads a relation of a subgraph it uses only while it reads every
// link that implies it; a link lives at its `to` end when that end's
// subgraph uses the other's.
func TestReadSubgraphMembersReadsRelationsThroughTheirLinks(t *testing.T) {
	ontology := func(exports, uses string) string {
		return `
[subgraphs.core]
description = "Accounts."
` + exports + `
[subgraphs.billing]
description = "Invoices."
` + uses + `
[types.Account]
subgraph = "core"
description = "A customer."
[types.Invoice]
subgraph = "billing"
description = "A bill."
[relations.related]
subgraph = "core"
description = "Accounts that know each other."
[links.knows]
from = "Account"
to = "Account"
description = "One account knows another."
implies = ["related"]
[links.pays]
from = "Account"
to = "Invoice"
description = "The account pays the invoice."
[rules.flagged]
subgraph = "billing"
description = "An invoice of related accounts."
datalog = "flagged(i) :- Invoice(i), pays(a, i), related(a, b)."
`
	}
	members, err := ReadSubgraphMembers(Definition{OntologyTOML: ontology(`exports = ["Account"]`, `uses = ["core"]`)})
	if err != nil {
		t.Fatal(err)
	}
	if billing, _ := members.Member("billing"); !slices.Equal(billing.Uses, []string{"core"}) {
		t.Fatalf("billing %+v", billing)
	}
	for name, c := range map[string]struct {
		exports, uses string
		want          []SubgraphFinding
	}{
		// knows is core's, which billing uses, but billing can't see its ends.
		"not exported": {"", `uses = ["core"]`, []SubgraphFinding{
			{BoundaryEndNotExported, "link.pays"}, {BoundaryRuleReadsHidden, "rule.flagged"},
		}},
		// billing doesn't use core: pays joins nothing, related is out of sight.
		"not used": {`exports = ["Account"]`, "", []SubgraphFinding{
			{BoundaryLinkUnbridged, "link.pays"}, {BoundaryRuleReadsHidden, "rule.flagged"},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ReadSubgraphMembers(Definition{OntologyTOML: ontology(c.exports, c.uses)})
			var refused *SubgraphsRefusedError
			if !errors.As(err, &refused) || !reflect.DeepEqual(refused.Findings, c.want) {
				t.Fatalf("%v, want %+v", err, c.want)
			}
		})
	}
	// A name given twice is walked once.
	if got := members.Closure([]string{"billing", "billing"}); !slices.Equal(got, []string{"billing", "core"}) {
		t.Fatal(got)
	}
}

// A type or link the ontology doesn't declare counts for nothing here (the
// agent refuses it with an error of its own): what names only those
// belongs to no subgraph.
func TestReadSubgraphMembersSkipsUndeclaredNames(t *testing.T) {
	members, err := ReadSubgraphMembers(Definition{
		OntologyTOML: `
[subgraphs.core]
description = "Accounts."
[types.Account]
subgraph = "core"
description = "A customer."
[links.haunts]
from = "Ghost"
to = "Account"
description = "Nothing."
`,
		MappingsTOML: `
[mappings.ghosts]
source = "src_ghosts"
links = [{ link = "haunts", from = "ghost", to = "account" }, { link = "nowhere", from = "ghost", to = "account" }]
[mappings.ghosts.bind.ghost]
type = "Ghost"
props = { name = "name" }
missing = "create"
[extractions.sightings]
documents = ["set-1"]
links = ["haunts"]
[extractions.sightings.types.Ghost]
create = true
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	core, _ := members.Member("core")
	if len(core.Mappings) != 0 || len(core.Routes) != 0 || !slices.Equal(members.MappedSources(), []string{"src_ghosts"}) {
		t.Fatalf("core %+v, mapped %q", core, members.MappedSources())
	}
}

func ExampleWithoutSubgraphs() {
	whole, err := WithoutSubgraphs(`
[subgraphs.billing]
description = "Invoices."
[types.Invoice]
subgraph = "billing"
description = "A bill."
`)
	members, _ := ReadSubgraphMembers(Definition{OntologyTOML: whole})
	fmt.Println(strings.Contains(whole, "subgraph"), strings.Contains(whole, `description = "A bill."`), members == nil, err)
	unsplit := "[types.Plan]\ndescription = \"A tier.\"\n"
	same, err := WithoutSubgraphs(unsplit)
	fmt.Println(same == unsplit, err)
	// Output:
	// false true true <nil>
	// true <nil>
}

// Taking the subgraphs out of every split file of the engine's case table
// leaves a file the reader reads whole, with every other value as it was:
// the split acme file is then its whole one, as the engine's own test of
// schema::without_subgraphs finds. A whole file is given back as it is.
func TestWithoutSubgraphsHoldsToTheCaseTable(t *testing.T) {
	cases := readSubgraphCases(t)
	decode := func(t *testing.T, text string) tomlTable {
		t.Helper()
		var file tomlTable
		if _, err := toml.Decode(text, &file); err != nil {
			t.Fatal(err)
		}
		return file
	}
	files := map[string]string{}
	split := 0
	for _, c := range cases.Files {
		files[c.Name] = c.OntologyTOML
		if len(c.Findings) > 0 {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			whole, err := WithoutSubgraphs(c.OntologyTOML)
			if err != nil {
				t.Fatal(err)
			}
			if c.Layout == nil {
				if whole != c.OntologyTOML {
					t.Fatalf("a whole file was written again:\n%s", whole)
				}
				return
			}
			split++
			if members, err := ReadSubgraphMembers(Definition{OntologyTOML: whole, MappingsTOML: c.MappingsTOML}); members != nil || err != nil {
				t.Fatalf("read %+v, %v; want whole", members, err)
			}
			if strings.Contains(whole, "subgraph") {
				t.Fatalf("a subgraph is still named:\n%s", whole)
			}
			// Every value but membership, as it was.
			want := decode(t, c.OntologyTOML)
			delete(want, "subgraphs")
			for _, items := range []string{"types", "relations", "rules", "constraints"} {
				for _, item := range tablesOf(want[items]) {
					delete(item, "subgraph")
				}
			}
			if got := decode(t, whole); !reflect.DeepEqual(got, want) {
				t.Fatalf("read back\n%v\nwant\n%v", got, want)
			}
			if again, err := WithoutSubgraphs(whole); again != whole || err != nil {
				t.Fatalf("again: %v\n%s", err, again)
			}
		})
	}
	if split == 0 {
		t.Fatal("no split file in the case table")
	}
	after, err := WithoutSubgraphs(files["after"])
	if err != nil {
		t.Fatal(err)
	}
	if got, want := decode(t, after), decode(t, files["before"]); !reflect.DeepEqual(got, want) {
		t.Fatalf("the split acme file without its subgraphs is\n%v\nwant its whole one\n%v", got, want)
	}
}

// Membership goes wherever it is written, whatever else the file holds: a
// `subgraphs` that is no table, a type whose only key was its subgraph, and
// values of every TOML kind kept as they were. A file that doesn't parse is
// an error.
func TestWithoutSubgraphsKeepsEveryOtherValue(t *testing.T) {
	whole, err := WithoutSubgraphs(`
version = "v1"
subgraphs = 3
links = { owns = { from = "Account", to = "Plan" } }
[types.Plan]
subgraph = "billing"
[types.Account]
subgraph = "core"
description = """
Two
lines."""
props = { since = "date", seats = "integer" }
started = 1979-05-27
seen = 1979-05-27T07:32:00Z
ratio = 0.25
tags = ["a", 1, { x = true }]
[[rules.of.tests]]
name = "one"
[relations.peer]
subgraph = "core"
symmetric = true
[constraints.seats_positive]
subgraph = "billing"
check = "seats > 0"
[rules.renewal_due]
subgraph = "billing"
datalog = "renewal_due(X) :- Plan(X)."
`)
	if err != nil {
		t.Fatal(err)
	}
	var got tomlTable
	if _, err := toml.Decode(whole, &got); err != nil {
		t.Fatalf("%v\n%s", err, whole)
	}
	var want tomlTable
	if _, err := toml.Decode(`
version = "v1"
links = { owns = { from = "Account", to = "Plan" } }
[types.Plan]
[types.Account]
description = """
Two
lines."""
props = { since = "date", seats = "integer" }
started = 1979-05-27
seen = 1979-05-27T07:32:00Z
ratio = 0.25
tags = ["a", 1, { x = true }]
[[rules.of.tests]]
name = "one"
[relations.peer]
symmetric = true
[constraints.seats_positive]
check = "seats > 0"
[rules.renewal_due]
datalog = "renewal_due(X) :- Plan(X)."
`, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%v\nwant\n%v\nwritten\n%s", got, want, whole)
	}
	if _, err := WithoutSubgraphs("[types.Plan\n"); err == nil {
		t.Fatal("a file that doesn't parse was written")
	}
}
