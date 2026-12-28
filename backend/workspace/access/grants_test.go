package access_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

func TestParseTarget(t *testing.T) {
	for _, tc := range []struct {
		kind, connector, table, set string
		want                        access.Target
	}{
		{"connector", "c", "", "", access.ConnectorTarget("c")},
		{"table", "c", "customers", "", access.TableTarget("c", "customers")},
		{"document_set", "", "", "s", access.DocumentSetTarget("s")},
		{"enrichment", "", "", "", access.EnrichmentTarget()},
		{"workspace", "", "", "", access.WorkspaceTarget()},
	} {
		got, err := access.ParseTarget(tc.kind, tc.connector, tc.table, tc.set)
		if err != nil || got != tc.want {
			t.Fatalf("%s: %+v, %v", tc.kind, got, err)
		}
		if got.Kind().String() != tc.kind || got.ConnectorID() != tc.connector || got.Table() != tc.table || got.DocumentSetID() != tc.set {
			t.Fatalf("%s reads back as %v %q %q %q", tc.kind, got.Kind(), got.ConnectorID(), got.Table(), got.DocumentSetID())
		}
	}
	// Each kind names exactly what it needs.
	for _, bad := range [][4]string{
		{"", "", "", ""}, {"agent", "c", "", ""},
		{"connector", "", "", ""}, {"connector", "c", "t", ""}, {"connector", "c", "", "s"},
		{"table", "c", "", ""}, {"table", "", "t", ""}, {"table", "c", "t", "s"},
		{"document_set", "", "", ""}, {"document_set", "c", "", "s"}, {"document_set", "", "t", "s"},
		{"enrichment", "c", "", ""}, {"enrichment", "", "t", ""}, {"enrichment", "", "", "s"},
		{"workspace", "c", "", ""}, {"workspace", "", "t", ""}, {"workspace", "", "", "s"}, {"workspace", "c", "t", "s"},
		{"Workspace", "", "", ""}, {"everything", "", "", ""},
	} {
		if got, err := access.ParseTarget(bad[0], bad[1], bad[2], bad[3]); err == nil {
			t.Fatalf("%q parsed as %+v", bad, got)
		}
	}
}

func TestGrantsCover(t *testing.T) {
	stripe := access.TableRef{ConnectorID: "stripe", Table: "customers"}
	invoices := access.TableRef{ConnectorID: "stripe", Table: "invoices"}
	postgres := access.TableRef{ConnectorID: "pg", Table: "people"}
	contracts := access.SetRef{SetID: "contracts"}
	notes := access.SetRef{SetID: "notes", ConnectorID: "granola"}
	gone := access.SetRef{}
	for name, tc := range map[string]struct {
		grants []access.Target
		in     access.Inputs
		covers bool
		miss   access.Inputs
	}{
		"nothing held, nothing granted": {covers: false},
		"nothing granted":               {in: access.Inputs{Tables: []access.TableRef{stripe}}, miss: access.Inputs{Tables: []access.TableRef{stripe}}},
		"a connector covers its tables, now and later": {
			grants: []access.Target{access.ConnectorTarget("stripe")}, in: access.Inputs{Tables: []access.TableRef{stripe, invoices}}, covers: true},
		"a table covers itself only": {
			grants: []access.Target{access.TableTarget("stripe", "customers")}, in: access.Inputs{Tables: []access.TableRef{stripe, invoices}},
			miss: access.Inputs{Tables: []access.TableRef{invoices}}},
		"a connector covers the sets it owns": {
			grants: []access.Target{access.ConnectorTarget("granola")}, in: access.Inputs{Sets: []access.SetRef{notes}}, covers: true},
		"a connector covers no one else's set": {
			grants: []access.Target{access.ConnectorTarget("granola")}, in: access.Inputs{Sets: []access.SetRef{contracts}},
			miss: access.Inputs{Sets: []access.SetRef{contracts}}},
		"a set covers its documents": {
			grants: []access.Target{access.DocumentSetTarget("contracts"), access.DocumentSetTarget("notes")},
			in:     access.Inputs{Sets: []access.SetRef{contracts, notes}}, covers: true},
		"a document in no set is covered by nothing": {
			grants: []access.Target{access.DocumentSetTarget(""), access.ConnectorTarget("")}, in: access.Inputs{Sets: []access.SetRef{gone}},
			miss: access.Inputs{Sets: []access.SetRef{gone}}},
		"People enrichment needs its own grant": {
			grants: []access.Target{access.ConnectorTarget("pg")}, in: access.Inputs{Tables: []access.TableRef{postgres}, Enrichment: true},
			miss: access.Inputs{Enrichment: true}},
		"People enrichment granted": {
			grants: []access.Target{access.ConnectorTarget("pg"), access.EnrichmentTarget()},
			in:     access.Inputs{Tables: []access.TableRef{postgres}, Enrichment: true}, covers: true},
		"what nothing covers": {
			grants: []access.Target{access.ConnectorTarget("pg"), access.EnrichmentTarget()}, in: access.Inputs{Uncoverable: true},
			miss: access.Inputs{Uncoverable: true}},
		"the workspace covers every table, uploaded set and connector's set": {
			grants: []access.Target{access.WorkspaceTarget()},
			in:     access.Inputs{Tables: []access.TableRef{stripe, invoices, postgres}, Sets: []access.SetRef{contracts, notes}, DecisionSets: []access.SetRef{contracts}},
			covers: true},
		// It names nothing, so what the workspace adds after the grant is covered too.
		"the workspace covers a connector and a set added later": {
			grants: []access.Target{access.WorkspaceTarget()},
			in:     access.Inputs{Tables: []access.TableRef{{ConnectorID: "new", Table: "t"}}, Sets: []access.SetRef{{SetID: "new-set"}, {SetID: "new-notes", ConnectorID: "new"}}},
			covers: true},
		"the workspace never gives People enrichment": {
			grants: []access.Target{access.WorkspaceTarget()}, in: access.Inputs{Tables: []access.TableRef{postgres}, Enrichment: true},
			miss: access.Inputs{Enrichment: true}},
		"the workspace and People enrichment cover a load that applied profiles": {
			grants: []access.Target{access.WorkspaceTarget(), access.EnrichmentTarget()},
			in:     access.Inputs{Tables: []access.TableRef{postgres}, Sets: []access.SetRef{notes}, Enrichment: true}, covers: true},
		"the workspace with other grants covers as much": {
			grants: []access.Target{access.TableTarget("stripe", "customers"), access.WorkspaceTarget(), access.DocumentSetTarget("contracts")},
			in:     access.Inputs{Tables: []access.TableRef{stripe, invoices}, Sets: []access.SetRef{contracts, notes}}, covers: true},
		"the workspace covers no document in no set": {
			grants: []access.Target{access.WorkspaceTarget()}, in: access.Inputs{Tables: []access.TableRef{stripe}, Sets: []access.SetRef{gone}, DecisionSets: []access.SetRef{gone}},
			miss: access.Inputs{Sets: []access.SetRef{gone}, DecisionSets: []access.SetRef{gone}}},
		"the workspace covers nothing that can't be covered or told": {
			grants: []access.Target{access.WorkspaceTarget(), access.EnrichmentTarget()}, in: access.Inputs{Tables: []access.TableRef{stripe}, Uncoverable: true, Unknown: true},
			miss: access.Inputs{Uncoverable: true, Unknown: true}},
	} {
		// Every connector named is live: a grant gives a connector's
		// tables and sets only while it is (TestGrantsDeletedConnector).
		g := access.NewGrants(tc.grants).WithSharing(access.NewSharing([]string{"stripe", "pg", "granola", "new"}, nil, nil))
		if got := g.Covers(tc.in); got != tc.covers {
			t.Errorf("%s: covers %v", name, got)
		}
		if got := g.Missing(tc.in); fmt.Sprint(got) != fmt.Sprint(tc.miss) {
			t.Errorf("%s: missing %+v, want %+v", name, got, tc.miss)
		}
	}
}

func TestGrantsEmpty(t *testing.T) {
	if !access.NewGrants(nil).Empty() {
		t.Fatal("no grants aren't empty")
	}
	for _, target := range []access.Target{access.ConnectorTarget("c"), access.TableTarget("c", "t"), access.DocumentSetTarget("s"), access.EnrichmentTarget(),
		access.WorkspaceTarget()} {
		if access.NewGrants([]access.Target{target}).Empty() {
			t.Fatalf("%v is empty", target.Kind())
		}
	}
}

// live is a workspace whose connectors, all live, no source narrows.
func live(connectors ...string) access.Sharing { return access.NewSharing(connectors, nil, nil) }

func ExampleParseTarget() {
	t, err := access.ParseTarget("table", "conn_1", "customers", "")
	fmt.Println(t.Kind(), t.ConnectorID(), t.Table(), err)
	// Output: table conn_1 customers <nil>
}

func ExampleGrants_Covers() {
	g := access.NewGrants([]access.Target{access.ConnectorTarget("stripe")}).WithSharing(access.NewSharing([]string{"stripe"}, nil, nil))
	fmt.Println(g.Covers(access.Inputs{Tables: []access.TableRef{{ConnectorID: "stripe", Table: "customers"}}}))
	fmt.Println(g.Covers(access.Inputs{Tables: []access.TableRef{{ConnectorID: "stripe", Table: "customers"}}, Enrichment: true}))
	// Output:
	// true
	// false
}

func TestGrantsReach(t *testing.T) {
	stripe := access.TableRef{ConnectorID: "stripe", Table: "customers"}
	crm := access.TableRef{ConnectorID: "crm", Table: "accounts"}
	general := access.SetRef{SetID: "general"}
	g := access.NewGrants([]access.Target{access.ConnectorTarget("stripe"), access.DocumentSetTarget("general"), access.EnrichmentTarget()}).WithSharing(live("stripe", "crm"))
	for name, tc := range map[string]struct {
		in   access.Inputs
		want bool
	}{
		"a table it holds":          {access.Inputs{Tables: []access.TableRef{crm, stripe}}, true},
		"a set it holds":            {access.Inputs{Sets: []access.SetRef{{SetID: "hr"}, general}}, true},
		"profiles":                  {access.Inputs{Enrichment: true}, true},
		"a decision it can't cover": {access.Inputs{Tables: []access.TableRef{stripe}, Uncoverable: true}, true},
		"nothing it holds":          {access.Inputs{Tables: []access.TableRef{crm}, Sets: []access.SetRef{{SetID: "hr"}}}, false},
		"what can't be told":        {access.Inputs{Tables: []access.TableRef{stripe}, Unknown: true}, false},
	} {
		if got := g.Reaches(tc.in); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if access.NewGrants(nil).Reaches(access.Inputs{Enrichment: true}) {
		t.Error("no grants reach profiles")
	}
	if g.Covers(access.Inputs{Tables: []access.TableRef{stripe}, Unknown: true}) {
		t.Error("what can't be told isn't covered")
	}
	workspace := access.NewGrants([]access.Target{access.WorkspaceTarget()}).WithSharing(access.NewSharing([]string{"crm"}, nil, nil))
	for name, tc := range map[string]struct {
		in   access.Inputs
		want bool
	}{
		"any table":                   {access.Inputs{Tables: []access.TableRef{crm}}, true},
		"any set":                     {access.Inputs{Sets: []access.SetRef{{SetID: "hr"}}}, true},
		"profiles alone":              {access.Inputs{Enrichment: true}, false},
		"profiles and a table":        {access.Inputs{Tables: []access.TableRef{crm}, Enrichment: true}, true},
		"only a document in no set":   {access.Inputs{Sets: []access.SetRef{{}}}, false},
		"what can't be told, even so": {access.Inputs{Tables: []access.TableRef{crm}, Unknown: true}, false},
	} {
		assert.Equal(t, tc.want, workspace.Reaches(tc.in), "workspace: %s", name)
	}
}

func TestGrantsPart(t *testing.T) {
	stripe := access.TableRef{ConnectorID: "stripe", Table: "customers"}
	crm := access.TableRef{ConnectorID: "crm", Table: "accounts"}
	general, hr := access.SetRef{SetID: "general"}, access.SetRef{SetID: "hr"}
	holdings := access.Holdings{
		Tables:     []access.TableRef{stripe, crm},
		Files:      []access.DocumentRef{{ID: "f1", Set: general}, {ID: "f2", Set: hr}},
		Documents:  []access.DocumentRef{{ID: "d1", Set: general}, {ID: "d2", Set: hr}, {ID: "d3", Set: general}},
		Enrichment: true,
		Decisions: []access.PropDecision{
			{Type: "A", Prop: "kept", Sets: []access.SetRef{general}, Recorded: true},
			{Type: "A", Prop: "other", Sets: []access.SetRef{hr}, Recorded: true},
			{Type: "A", Prop: "other", Sets: []access.SetRef{hr}, Recorded: true},
			{Type: "B", Prop: "unrecorded"},
		},
	}
	part := access.NewGrants([]access.Target{access.ConnectorTarget("stripe"), access.DocumentSetTarget("general")}).WithSharing(live("stripe", "crm")).Part(holdings)
	want := access.Part{
		Tables: []access.TableRef{stripe}, Files: []string{"f1"}, Documents: []string{"d1", "d3"}, Sets: []access.SetRef{general}, DecisionSets: []access.SetRef{general},
		Withheld: []access.PropRef{{Type: "A", Prop: "other"}, {Type: "B", Prop: "unrecorded"}},
	}
	if fmt.Sprintf("%+v", part) != fmt.Sprintf("%+v", want) {
		t.Fatalf("%+v, want %+v", part, want)
	}
	if got := part.Inputs(); fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", access.Inputs{Tables: []access.TableRef{stripe}, Sets: []access.SetRef{general}, DecisionSets: []access.SetRef{general}}) {
		t.Fatalf("%+v", got)
	}
	all := access.NewGrants([]access.Target{access.ConnectorTarget("stripe"), access.DocumentSetTarget("general"), access.DocumentSetTarget("hr"), access.EnrichmentTarget()}).
		WithSharing(live("stripe", "crm")).Part(holdings)
	if !all.AllDocuments || !all.Enrichment {
		t.Fatalf("%+v", all)
	}
	// The workspace holds every table, file, document and decision of it, but
	// not the profiles.
	workspace := access.NewGrants([]access.Target{access.WorkspaceTarget()}).WithSharing(access.NewSharing([]string{"stripe", "crm"}, nil, nil)).Part(holdings)
	want = access.Part{
		Tables: []access.TableRef{stripe, crm}, Files: []string{"f1", "f2"}, AllDocuments: true, Documents: []string{"d1", "d2", "d3"},
		Sets: []access.SetRef{general, hr}, DecisionSets: []access.SetRef{general, hr}, Withheld: []access.PropRef{{Type: "B", Prop: "unrecorded"}},
	}
	if fmt.Sprintf("%+v", workspace) != fmt.Sprintf("%+v", want) {
		t.Fatalf("workspace: %+v, want %+v", workspace, want)
	}
	if !workspace.Holds(part) || part.Holds(workspace) {
		t.Fatal("the workspace's part holds a connector's and a set's, and not the other way round")
	}
}

func TestPartHolds(t *testing.T) {
	stripe := access.TableRef{ConnectorID: "stripe", Table: "customers"}
	before := access.Part{Tables: []access.TableRef{stripe}, Files: []string{"f"}, Documents: []string{"d"}, Enrichment: true,
		Withheld: []access.PropRef{{Type: "A", Prop: "p"}}}
	for name, tc := range map[string]struct {
		now  access.Part
		want bool
	}{
		"the same":        {before, true},
		"more":            {access.Part{Tables: []access.TableRef{stripe, {ConnectorID: "crm", Table: "x"}}, Files: []string{"f", "g"}, Documents: []string{"d", "e"}, Enrichment: true}, true},
		"every document":  {access.Part{Tables: []access.TableRef{stripe}, Files: []string{"f"}, AllDocuments: true, Enrichment: true}, true},
		"a table less":    {access.Part{Files: []string{"f"}, Documents: []string{"d"}, Enrichment: true}, false},
		"a file less":     {access.Part{Tables: []access.TableRef{stripe}, Documents: []string{"d"}, Enrichment: true}, false},
		"a document less": {access.Part{Tables: []access.TableRef{stripe}, Files: []string{"f"}, Enrichment: true}, false},
		"no profiles":     {access.Part{Tables: []access.TableRef{stripe}, Files: []string{"f"}, Documents: []string{"d"}}, false},
		"more withheld": {access.Part{Tables: []access.TableRef{stripe}, Files: []string{"f"}, Documents: []string{"d"}, Enrichment: true,
			Withheld: []access.PropRef{{Type: "A", Prop: "q"}}}, false},
	} {
		if got := tc.now.Holds(before); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	wasAll := access.Part{AllDocuments: true}
	if (access.Part{Documents: []string{"d"}}).Holds(wasAll) {
		t.Error("some documents don't hold what every document did")
	}
}

func TestCoversNothing(t *testing.T) {
	g := access.NewGrants([]access.Target{access.ConnectorTarget("stripe")}).WithSharing(live("stripe"))
	if g.Covers(access.Inputs{}) {
		t.Error("a load holding nothing is no one's to read")
	}
	if g.Reaches(access.Inputs{}) {
		t.Error("nor is it reached")
	}
	noDocuments := g.Part(access.Holdings{Tables: []access.TableRef{{ConnectorID: "stripe", Table: "customers"}}})
	if noDocuments.AllDocuments {
		t.Error("no documents aren't every document, which would hold every route")
	}
}

func TestInputsUnion(t *testing.T) {
	a, b := access.TableRef{ConnectorID: "a", Table: "t"}, access.TableRef{ConnectorID: "b", Table: "t"}
	x, y := access.SetRef{SetID: "x"}, access.SetRef{SetID: "y"}
	got := access.Inputs{Tables: []access.TableRef{a}, Sets: []access.SetRef{x}, Enrichment: true}.Union(
		access.Inputs{Tables: []access.TableRef{a, b}, Sets: []access.SetRef{y, x}, Uncoverable: true, Unknown: true})
	want := access.Inputs{Tables: []access.TableRef{a, b}, Sets: []access.SetRef{x, y}, Enrichment: true, Uncoverable: true, Unknown: true}
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Fatalf("%+v", got)
	}
}

// A set only a decision came from must be covered, but isn't what a load holds to read.
func TestDecisionSets(t *testing.T) {
	stripe := access.TableRef{ConnectorID: "stripe", Table: "customers"}
	hr, general := access.SetRef{SetID: "hr"}, access.SetRef{SetID: "general"}
	in := access.Inputs{Tables: []access.TableRef{stripe}, DecisionSets: []access.SetRef{hr}}
	onlyHR := access.NewGrants([]access.Target{access.DocumentSetTarget("hr")})
	if onlyHR.Reaches(in) {
		t.Error("holding only what a decision came from reaches nothing of the load")
	}
	both := access.NewGrants([]access.Target{access.DocumentSetTarget("hr"), access.ConnectorTarget("stripe")}).WithSharing(live("stripe"))
	if !both.Covers(in) {
		t.Error("holding it and the rest covers it")
	}
	if access.NewGrants([]access.Target{access.ConnectorTarget("stripe")}).WithSharing(live("stripe")).Covers(in) {
		t.Error("the table alone doesn't cover what a decision came from")
	}
	got := in.Union(access.Inputs{DecisionSets: []access.SetRef{general, hr}})
	if len(got.DecisionSets) != 2 {
		t.Fatalf("%+v", got)
	}
}

func ExampleGrants_Holds() {
	g := access.NewGrants([]access.Target{access.ConnectorTarget("stripe")})
	fmt.Println(g.Holds([]access.Target{access.TableTarget("stripe", "customers")}))
	fmt.Println(g.Holds([]access.Target{access.ConnectorTarget("stripe"), access.DocumentSetTarget("general")}))
	// Output:
	// true
	// false
}

// Holds asks for at least each target: a table by itself or its connector,
// everything else by itself; nothing is held by everything, and an unknown
// target never.
func TestGrantsHolds(t *testing.T) {
	g := access.NewGrants([]access.Target{access.ConnectorTarget("stripe"), access.TableTarget("crm", "accounts"),
		access.DocumentSetTarget("general"), access.EnrichmentTarget()})
	for name, tc := range map[string]struct {
		targets []access.Target
		want    bool
	}{
		"nothing":                     {nil, true},
		"its connector":               {[]access.Target{access.ConnectorTarget("stripe")}, true},
		"a table of its connector":    {[]access.Target{access.TableTarget("stripe", "invoices")}, true},
		"a table it holds alone":      {[]access.Target{access.TableTarget("crm", "accounts")}, true},
		"the connector of that table": {[]access.Target{access.ConnectorTarget("crm")}, false},
		"another table":               {[]access.Target{access.TableTarget("crm", "deals")}, false},
		"its set":                     {[]access.Target{access.DocumentSetTarget("general")}, true},
		"another set":                 {[]access.Target{access.DocumentSetTarget("hr")}, false},
		"profiles":                    {[]access.Target{access.EnrichmentTarget()}, true},
		"all of them":                 {[]access.Target{access.ConnectorTarget("stripe"), access.TableTarget("crm", "accounts"), access.DocumentSetTarget("general"), access.EnrichmentTarget()}, true},
		"one too many":                {[]access.Target{access.ConnectorTarget("stripe"), access.DocumentSetTarget("hr")}, false},
		"an unknown target":           {[]access.Target{{}}, false},
	} {
		assert.Equal(t, tc.want, g.Holds(tc.targets), name)
	}
	assert.False(t, access.NewGrants(nil).Holds([]access.Target{access.EnrichmentTarget()}), "no grants hold profiles")
}

// A workspace grant holds every connector, table and set, named or not, and
// is held only by itself; People enrichment it neither holds nor gives.
func TestWorkspaceGrantHolds(t *testing.T) {
	workspace := access.NewGrants([]access.Target{access.WorkspaceTarget()})
	for name, tc := range map[string]struct {
		targets []access.Target
		want    bool
	}{
		"any connector":         {[]access.Target{access.ConnectorTarget("stripe"), access.ConnectorTarget("later")}, true},
		"any table":             {[]access.Target{access.TableTarget("crm", "accounts")}, true},
		"any set":               {[]access.Target{access.DocumentSetTarget("hr")}, true},
		"itself":                {[]access.Target{access.WorkspaceTarget()}, true},
		"profiles":              {[]access.Target{access.EnrichmentTarget()}, false},
		"a set and the profile": {[]access.Target{access.DocumentSetTarget("hr"), access.EnrichmentTarget()}, false},
		"an unknown target":     {[]access.Target{{}}, false},
	} {
		assert.Equal(t, tc.want, workspace.Holds(tc.targets), name)
	}
	assert.True(t, access.NewGrants([]access.Target{access.WorkspaceTarget(), access.EnrichmentTarget()}).
		Holds([]access.Target{access.ConnectorTarget("c"), access.EnrichmentTarget()}), "with profiles granted too")
	// Nothing narrower holds it: a thread read under the workspace is lost
	// once the person holds every source by name instead.
	for name, targets := range map[string][]access.Target{
		"a connector":                  {access.ConnectorTarget("stripe")},
		"every source by name":         {access.ConnectorTarget("stripe"), access.TableTarget("crm", "accounts"), access.DocumentSetTarget("hr")},
		"profiles":                     {access.EnrichmentTarget()},
		"every source and the profile": {access.ConnectorTarget("stripe"), access.DocumentSetTarget("hr"), access.EnrichmentTarget()},
		"nothing":                      nil,
	} {
		assert.False(t, access.NewGrants(targets).Holds([]access.Target{access.WorkspaceTarget()}), name)
	}
}

func ExampleWorkspaceTarget() {
	// The workspace's live connectors: "deleted" is gone, though a load still
	// holds its table.
	g := access.NewGrants([]access.Target{access.WorkspaceTarget()}).WithSharing(access.NewSharing([]string{"stripe", "added-later"}, nil, nil))
	fmt.Println(g.Covers(access.Inputs{Tables: []access.TableRef{{ConnectorID: "added-later", Table: "accounts"}}}))
	fmt.Println(g.Covers(access.Inputs{Tables: []access.TableRef{{ConnectorID: "deleted", Table: "accounts"}}}))
	fmt.Println(g.Covers(access.Inputs{Sets: []access.SetRef{{SetID: "contracts"}}, Enrichment: true}))
	fmt.Println(g.Holds([]access.Target{access.ConnectorTarget("stripe")}), access.NewGrants([]access.Target{access.ConnectorTarget("stripe")}).Holds([]access.Target{access.WorkspaceTarget()}))
	// Output:
	// true
	// false
	// false
	// true false
}

// Any grant gives a connector's tables and sets only while the connector is
// live: a deleted one's grants and its source's permissions go with it, but a
// load still holds its tables and its documents keep its sets, which the
// workspace, or a table or set a subgraph's grant gave, would otherwise give
// whole, its source's sharing unread. Uploaded sets a grant always gives.
func TestGrantsDeletedConnector(t *testing.T) {
	messages := access.TableRef{ConnectorID: "slack", Table: "messages"}
	customers := access.TableRef{ConnectorID: "stripe", Table: "customers"}
	conversations := access.SetRef{SetID: "conv", ConnectorID: "slack"}
	contracts := access.SetRef{SetID: "contracts"}
	private := access.DocumentRef{ID: "d-private", Set: conversations, Stream: "conversations", ExternalID: "C2:2026-11-01"}
	upload := access.DocumentRef{ID: "d-upload", Set: contracts}
	holdings := access.Holdings{Tables: []access.TableRef{messages, customers}, Documents: []access.DocumentRef{private, upload}}
	slackOnly := access.Inputs{Tables: []access.TableRef{messages}, Sets: []access.SetRef{conversations}}
	workspace := []access.Target{access.WorkspaceTarget()}

	for name, sharing := range map[string]access.Sharing{
		"Slack deleted":   access.NewSharing([]string{"stripe"}, nil, nil),
		"no live sharing": {},
	} {
		g := access.NewGrants(workspace).WithSharing(sharing)
		assert.False(t, g.CoversTable(messages), "%s: the deleted connector's table", name)
		assert.False(t, g.ReadsTable(messages), "%s: none of its rows", name)
		assert.False(t, g.CoversSet(conversations), "%s: its Conversations set", name)
		assert.False(t, g.ReachesSet(conversations), "%s: nothing of the set", name)
		assert.False(t, g.Reads(private), "%s: a private channel's day", name)
		assert.False(t, g.Reaches(slackOnly), "%s: a load of it alone", name)
		assert.False(t, g.Covers(access.Inputs{Tables: []access.TableRef{customers}, Sets: []access.SetRef{conversations}}), "%s: a load holding it", name)
		assert.False(t, g.Keeps(slackOnly, nil), "%s: an answer from it", name)
		assert.True(t, g.CoversSet(contracts), "%s: an uploaded set", name)
		assert.True(t, g.Reads(upload), "%s: an upload", name)
		part := g.Part(holdings)
		assert.Equal(t, []string{"d-upload"}, part.Documents, "%s: documents", name)
		assert.False(t, part.AllDocuments, name)
		assert.Empty(t, part.Rows, name)
		assert.Equal(t, name == "Slack deleted", slices.Contains(part.Tables, customers), "%s: a live connector's table, only when it is known live", name)
		assert.NotContains(t, part.Tables, messages, name)
	}

	// Live, the workspace gives it, and its source narrows it as a
	// connector's grant (TestGrantsWithSharing).
	now := time.Now()
	live := access.NewSharing([]string{"slack", "stripe"}, map[string]access.SourceReach{"slack": access.ReachOf(&now, nil, access.Shared{Items: []string{"C1"}}, now)}, kinds)
	g := access.NewGrants(workspace).WithSharing(live)
	assert.True(t, g.ReachesSet(conversations))
	assert.False(t, g.CoversSet(conversations), "narrowed: never whole")
	assert.False(t, g.Reads(private), "narrowed: not a channel Slack doesn't share with them")
	assert.True(t, g.Reads(access.DocumentRef{ID: "d-public", Set: conversations, Stream: "conversations", ExternalID: "C1:2026-11-01"}))
	assert.True(t, g.CoversTable(customers))
	// As it reads once Slack is deleted, leaving g as it was.
	gone := g.WithoutConnector("slack")
	assert.False(t, gone.ReachesSet(conversations), "deleted: nothing of its set")
	assert.False(t, gone.ReadsTable(messages), "deleted: nothing of its table")
	assert.True(t, gone.CoversTable(customers), "deleted: the others are as they were")
	assert.Empty(t, gone.VisibleItems(), "deleted: nothing its source shared")
	assert.True(t, g.ReachesSet(conversations), "g itself is as it was")
	assert.Equal(t, []access.ItemRef{{ConnectorID: "slack", Item: "C1"}}, g.VisibleItems())
	unnarrowed := access.NewGrants(workspace).WithSharing(access.NewSharing([]string{"slack"}, nil, nil))
	assert.True(t, unnarrowed.CoversTable(messages), "a live connector no source narrows is whole")
	assert.True(t, unnarrowed.CoversSet(conversations))

	// A connector's, a table's or a set's own grant is no different: read
	// before the connector was deleted, it gives nothing after.
	for _, targets := range [][]access.Target{{access.ConnectorTarget("slack")}, {access.TableTarget("slack", "messages"), access.DocumentSetTarget("conv")}} {
		for name, sharing := range map[string]access.Sharing{"Slack not live": access.NewSharing([]string{"stripe"}, nil, nil), "no sharing": {}} {
			g := access.NewGrants(append(targets, access.DocumentSetTarget("contracts"))).WithSharing(sharing)
			assert.False(t, g.ReadsTable(messages), "%v, %s", targets, name)
			assert.False(t, g.ReachesSet(conversations), "%v, %s", targets, name)
			assert.False(t, g.Reaches(slackOnly) || g.Keeps(slackOnly, nil), "%v, %s", targets, name)
			assert.Equal(t, []string{"d-upload"}, g.Part(holdings).Documents, "%v, %s", targets, name)
			assert.True(t, g.Holds(targets), "%v, %s: grants compare as given", targets, name)
		}
	}
}

func TestNewSharingOfAConnectorNotLive(t *testing.T) {
	assert.PanicsWithValue(t, `access: sharing of connector "slack", which isn't live`, func() {
		access.NewSharing([]string{"stripe"}, map[string]access.SourceReach{"slack": {}}, kinds)
	})
}

func ExampleGrants_WithoutConnector() {
	g := access.NewGrants([]access.Target{access.WorkspaceTarget()}).WithSharing(access.NewSharing([]string{"stripe"}, nil, nil))
	customers := access.TableRef{ConnectorID: "stripe", Table: "customers"}
	fmt.Println(g.CoversTable(customers), g.WithoutConnector("stripe").CoversTable(customers))
	// Output: true false
}

// A connector is covered whole by its own grant or the workspace's, while it
// is live, and only while its source narrows none of it; grants of its
// tables, of another connector or of its sets never cover it.
func TestGrantsCoverConnector(t *testing.T) {
	now := time.Now()
	slackNarrowed := access.NewSharing([]string{"slack", "stripe"},
		map[string]access.SourceReach{"slack": access.ReachOf(&now, nil, access.Shared{Items: []string{"C1"}}, now)}, kinds)
	liveBoth := access.NewSharing([]string{"slack", "stripe"}, nil, nil)
	for name, tc := range map[string]struct {
		grants  []access.Target
		sharing access.Sharing
		stripe  bool
		slack   bool
	}{
		"its own grant":                 {[]access.Target{access.ConnectorTarget("stripe")}, liveBoth, true, false},
		"its own grant, not known live": {[]access.Target{access.ConnectorTarget("stripe")}, access.Sharing{}, false, false},
		"the workspace's, live":         {[]access.Target{access.WorkspaceTarget()}, liveBoth, true, true},
		"the workspace's, deleted":      {[]access.Target{access.WorkspaceTarget()}, access.NewSharing([]string{"slack"}, nil, nil), false, true},
		"every table it has":            {[]access.Target{access.TableTarget("stripe", "customers"), access.TableTarget("stripe", "invoices")}, liveBoth, false, false},
		"its set":                       {[]access.Target{access.DocumentSetTarget("stripe")}, liveBoth, false, false},
		"People enrichment":             {[]access.Target{access.EnrichmentTarget()}, liveBoth, false, false},
		"nothing":                       {nil, liveBoth, false, false},
		"narrowed by its source":        {[]access.Target{access.ConnectorTarget("slack"), access.ConnectorTarget("stripe")}, slackNarrowed, true, false},
		"the workspace's, narrowed":     {[]access.Target{access.WorkspaceTarget()}, slackNarrowed, true, false},
	} {
		g := access.NewGrants(tc.grants).WithSharing(tc.sharing)
		assert.Equal(t, tc.stripe, g.CoversConnector("stripe"), "%s: stripe", name)
		assert.Equal(t, tc.slack, g.CoversConnector("slack"), "%s: slack", name)
		assert.False(t, g.CoversConnector(""), "%s: no connector", name)
	}
}

func ExampleGrants_CoversConnector() {
	live := access.NewSharing([]string{"stripe"}, nil, nil)
	table := access.NewGrants([]access.Target{access.TableTarget("stripe", "customers")}).WithSharing(live)
	connector := access.NewGrants([]access.Target{access.ConnectorTarget("stripe")}).WithSharing(live)
	fmt.Println(table.CoversConnector("stripe"), connector.CoversConnector("stripe"))
	// Output: false true
}
