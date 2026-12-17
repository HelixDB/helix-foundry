package prodsample

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/evals/founderrouting"
)

func ids(cs []candidate) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.id
	}
	return out
}

// pick is the same for the same seed whatever the rows' order, keeps at most
// perWorkspace a workspace and limit in all, and another seed picks others.
func TestPick(t *testing.T) {
	var cs []candidate
	for w := range 4 {
		for i := range 10 {
			cs = append(cs, candidate{id: fmt.Sprintf("w%d-%02d", w, i), workspace: fmt.Sprintf("w%d", w)})
		}
	}
	got := ids(pick(cs, "s1", 3, 100))
	if len(got) != 12 {
		t.Fatalf("picked %d, want 4 workspaces × 3", len(got))
	}
	per := map[string]int{}
	for _, id := range got {
		per[id[:2]]++
	}
	for w, n := range per {
		if n != 3 {
			t.Errorf("%s gave %d", w, n)
		}
	}
	reversed := slices.Clone(cs)
	slices.Reverse(reversed)
	if again := ids(pick(reversed, "s1", 3, 100)); !slices.Equal(again, got) {
		t.Errorf("order changed the pick: %v vs %v", again, got)
	}
	if other := ids(pick(cs, "s2", 3, 100)); slices.Equal(other, got) {
		t.Error("another seed picked the same")
	}
	if limited := ids(pick(cs, "s1", 3, 5)); !slices.Equal(limited, got[:5]) {
		t.Errorf("limit 5 picked %v, want the first 5 of %v", limited, got)
	}
	if none := pick(nil, "s1", 3, 5); len(none) != 0 {
		t.Errorf("nothing picked %v", none)
	}
}

func TestOptionsCheck(t *testing.T) {
	ok := Options{Since: time.Unix(1, 0), Limit: 1, PerWorkspace: 1, Seed: "s", ExcludeDomains: []string{"helix-db.com"}}
	if err := ok.Check(); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*Options){
		"limit":      func(o *Options) { o.Limit = 0 },
		"per":        func(o *Options) { o.PerWorkspace = 0 },
		"seed":       func(o *Options) { o.Seed = "" },
		"since":      func(o *Options) { o.Since = time.Time{} },
		"empty":      func(o *Options) { o.ExcludeDomains = []string{""} },
		"email":      func(o *Options) { o.ExcludeDomains = []string{"x@helix-db.com"} },
		"wildcard":   func(o *Options) { o.ExcludeDomains = []string{"%"} },
		"underscore": func(o *Options) { o.ExcludeDomains = []string{"a_b.com"} },
	} {
		o := ok
		mut(&o)
		if o.Check() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// external asks for a live user outside every domain and its subdomains,
// lowercased.
func TestExternal(t *testing.T) {
	sql, args := external("q.user_id", []string{"Helix-DB.com"})
	want := "EXISTS (SELECT 1 FROM users ux WHERE ux.id = q.user_id AND ux.deleted_at IS NULL AND " +
		"LOWER(ux.email) NOT LIKE ? AND LOWER(ux.email) NOT LIKE ?)"
	if sql != want {
		t.Errorf("sql %q", sql)
	}
	if !slices.Equal(args, []any{"%@helix-db.com", "%.helix-db.com"}) {
		t.Errorf("args %v", args)
	}
	if sql, args := external("x", nil); sql != "EXISTS (SELECT 1 FROM users ux WHERE ux.id = x AND ux.deleted_at IS NULL)" || len(args) != 0 {
		t.Errorf("no domains: %q %v", sql, args)
	}
	// A key's row asks its workspace's members; its arguments come first.
	sql, args = externalOrKey("q.user_id", "q.workspace_id", []string{"a.com"})
	if !strings.HasPrefix(sql, "((q.user_id IS NULL AND EXISTS (SELECT 1 FROM users uy WHERE uy.id IN (SELECT mx.user_id FROM workspace_members mx WHERE mx.workspace_id = q.workspace_id") ||
		strings.Count(sql, "?") != len(args) || len(args) != 4 {
		t.Errorf("or key: %q %v", sql, args)
	}
}

func TestAskerOf(t *testing.T) {
	for _, tc := range []struct {
		role       string
		restricted bool
		want       founderrouting.Asker
		ok         bool
	}{
		{"owner", false, founderrouting.Owner, true},
		{"admin", false, founderrouting.Admin, true},
		{"member", false, founderrouting.Member, true},
		{"member", true, founderrouting.Grantee, true},
		// An owner or admin reads the whole view however restricted.
		{"admin", true, founderrouting.Admin, true},
		{"owner", true, founderrouting.Owner, true},
		{"", true, "", false},
		{"", false, "", false},
		{"viewer", false, "", false},
	} {
		if got, ok := askerOf(tc.role, tc.restricted); got != tc.want || ok != tc.ok {
			t.Errorf("%q %v: %q %v", tc.role, tc.restricted, got, ok)
		}
	}
}

func TestMergeLabels(t *testing.T) {
	rows := []Row{
		{ID: "a", Prompt: "pa", Tags: []string{"prod"}, Input: json.RawMessage(`{"x":1}`)},
		{ID: "b", Prompt: "pb", Tags: []string{"prod"}, Input: json.RawMessage(`{"x":2}`)},
		{ID: "c", Prompt: "pc", Tags: []string{"prod"}, Input: json.RawMessage(`{"x":3}`)},
	}
	got, err := MergeLabels(rows, []Label{{ID: "c", Gold: json.RawMessage(`{"g":3}`)}, {ID: "a", Gold: json.RawMessage(`{"g":1}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "c" || string(got[1].Gold) != `{"g":3}` {
		t.Fatalf("merged %+v", got)
	}
	if !slices.Equal(got[0].Tags, []string{"prod", "gold:human"}) || !slices.Equal(rows[0].Tags, []string{"prod"}) {
		t.Errorf("tags %v, rows' %v", got[0].Tags, rows[0].Tags)
	}
	for name, labels := range map[string][]Label{
		"twice":   {{ID: "a", Gold: json.RawMessage(`{}`)}, {ID: "a", Gold: json.RawMessage(`{}`)}},
		"no row":  {{ID: "zz", Gold: json.RawMessage(`{}`)}},
		"null":    {{ID: "a", Gold: json.RawMessage(`null`)}},
		"missing": {{ID: "a"}},
	} {
		if _, err := MergeLabels(rows, labels); err == nil {
			t.Errorf("%s: merged", name)
		}
	}
	if got, err := MergeLabels(rows, nil); err != nil || len(got) != 0 || got == nil {
		t.Errorf("no labels: %v %v", got, err)
	}
}

func TestCaseID(t *testing.T) {
	if got := caseID("titles", "01JF8B2K7Q4M9W3XRT5VN6CPHD"); got != "prod-titles-01jf8b2k7q4m9w3xrt5vn6cphd" {
		t.Errorf("%q", got)
	}
}

func TestFlowNames(t *testing.T) {
	names := FlowNames()
	if !slices.IsSorted(names) || len(names) != len(Flows) || !strings.Contains(strings.Join(names, " "), "titles") {
		t.Errorf("%v", names)
	}
}
