package model

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestNewScopePick(t *testing.T) {
	sixteen := make([]string, MaxSubgraphs)
	for i := range sixteen {
		sixteen[i] = fmt.Sprintf("s%02d", MaxSubgraphs-i)
	}
	t.Run("takes 1 to 16 distinct names, sorted", func(t *testing.T) {
		for name, tc := range map[string]struct{ names, want []string }{
			"one":       {[]string{"billing"}, []string{"billing"}},
			"two":       {[]string{"usage", "core"}, []string{"core", "usage"}},
			"sixteen":   {sixteen, slices.Sorted(slices.Values(sixteen))},
			"long name": {[]string{"z" + strings.Repeat("9", 63)}, []string{"z" + strings.Repeat("9", 63)}},
		} {
			pick, err := NewScopePick(tc.names)
			if err != nil || !slices.Equal(pick.Subgraphs(), tc.want) {
				t.Errorf("%s: %v, %v", name, pick.Subgraphs(), err)
			}
		}
	})
	t.Run("refuses none, too many, a repeat or a name that isn't one", func(t *testing.T) {
		for name, tc := range map[string]struct {
			names []string
			want  string
		}{
			"nil":          {nil, "scope.pick names 1 to 16 subgraphs, each once"},
			"empty":        {[]string{}, "scope.pick names 1 to 16 subgraphs, each once"},
			"seventeen":    {append(slices.Clone(sixteen), "s99"), "scope.pick names 1 to 16 subgraphs, each once"},
			"a repeat":     {[]string{"core", "billing", "core"}, "scope.pick names 1 to 16 subgraphs, each once"},
			"upper case":   {[]string{"core", "Billing"}, `scope.pick names "Billing", which is not a subgraph's name`},
			"reserved":     {[]string{"all"}, `scope.pick names "all", which is not a subgraph's name`},
			"foundry's":    {[]string{"foundry_usage"}, `scope.pick names "foundry_usage", which is not a subgraph's name`},
			"empty name":   {[]string{""}, `scope.pick names "", which is not a subgraph's name`},
			"too long":     {[]string{"z" + strings.Repeat("9", 64)}, "which is not a subgraph's name"},
			"repeat first": {[]string{"Bad", "Bad"}, "scope.pick names 1 to 16 subgraphs, each once"},
		} {
			pick, err := NewScopePick(tc.names)
			if err == nil || !strings.Contains(err.Error(), tc.want) || pick.Subgraphs() != nil {
				t.Errorf("%s: %v, %v; want %q", name, pick.Subgraphs(), err, tc.want)
			}
			// The API tells a count or a repeat from a name, which it checks
			// against the version's list first.
			if counted := strings.HasPrefix(tc.want, "scope.pick names 1 to"); errors.Is(err, ErrScopePickNames) != counted {
				t.Errorf("%s: errors.Is(%v, ErrScopePickNames) = %t", name, err, !counted)
			}
		}
	})
	t.Run("keeps its names from the caller's slices", func(t *testing.T) {
		names := []string{"usage", "billing"}
		pick, _ := NewScopePick(names)
		names[0] = "core"
		got := pick.Subgraphs()
		got[0] = "core"
		if !slices.Equal(pick.Subgraphs(), []string{"billing", "usage"}) || names[1] != "billing" {
			t.Fatalf("the pick holds %v, the caller's slice %v", pick.Subgraphs(), names)
		}
	})
}

func TestQuestionScopeJSON(t *testing.T) {
	pick, err := NewScopePick([]string{"usage", "billing"})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("writes each scope as its column keeps it, and reads it back", func(t *testing.T) {
		for want, scope := range map[string]QuestionScope{
			`{"auto":{}}`:                  ScopeAuto{},
			`{"all":{}}`:                   ScopeAll{},
			`{"pick":["billing","usage"]}`: pick,
		} {
			raw, err := MarshalQuestionScope(scope)
			if err != nil || string(raw) != want {
				t.Errorf("%T: %s, %v; want %s", scope, raw, err, want)
			}
			back, err := ParseQuestionScope(raw)
			if err != nil || !SameQuestionScope(back, scope) {
				t.Errorf("%s reads back as %#v, %v", raw, back, err)
			}
		}
	})
	t.Run("writes no scope that isn't one", func(t *testing.T) {
		for name, scope := range map[string]QuestionScope{"nil": nil, "the zero pick": ScopePick{}} {
			if raw, err := MarshalQuestionScope(scope); err == nil {
				t.Errorf("%s was written as %s", name, raw)
			}
		}
	})
	t.Run("reads what MySQL's JSON column gives back", func(t *testing.T) {
		for raw, want := range map[string]QuestionScope{
			`{"auto": {}}`:                               ScopeAuto{},
			` {"all": {}} `:                              ScopeAll{},
			`{"pick": ["usage", "billing"]}`:             pick,
			"{\n  \"pick\": [\"billing\", \"usage\"]\n}": pick,
		} {
			got, err := ParseQuestionScope([]byte(raw))
			if err != nil || !SameQuestionScope(got, want) {
				t.Errorf("%s: %#v, %v", raw, got, err)
			}
		}
	})
	t.Run("no bytes is no scope", func(t *testing.T) {
		for _, raw := range [][]byte{nil, {}} {
			if got, err := ParseQuestionScope(raw); got != nil || err != nil {
				t.Errorf("%q: %#v, %v", raw, got, err)
			}
		}
	})
	t.Run("refuses anything else", func(t *testing.T) {
		for _, raw := range []string{
			`null`, `{}`, `[]`, `"auto"`, `1`, `{"auto":{},"all":{}}`, `{"auto":null}`, `{"auto":[]}`, `{"auto":{"start":[]}}`,
			`{"all":{"x":1}}`, `{"all":true}`, `{"pick":null}`, `{"pick":[]}`, `{"pick":"core"}`, `{"pick":[1]}`, `{"pick":["core","core"]}`,
			`{"pick":["Core"]}`, `{"route":{"start":[]}}`, `{"only":["core"]}`, `{"auto":{}} {}`, `{"auto":{}}x`, `{"auto":{}} }`, `{"auto":{}`, `not json`,
		} {
			if got, err := ParseQuestionScope([]byte(raw)); err == nil {
				t.Errorf("%s was read as %#v", raw, got)
			}
		}
	})
}

func TestSameQuestionScope(t *testing.T) {
	billing, _ := NewScopePick([]string{"billing"})
	billingAgain, _ := NewScopePick([]string{"billing"})
	both, _ := NewScopePick([]string{"usage", "billing"})
	bothReordered, _ := NewScopePick([]string{"billing", "usage"})
	scopes := []QuestionScope{nil, ScopeAuto{}, ScopeAll{}, billing, both}
	for i, a := range scopes {
		for j, b := range scopes {
			if got := SameQuestionScope(a, b); got != (i == j) {
				t.Errorf("SameQuestionScope(%#v, %#v) = %t", a, b, got)
			}
		}
	}
	if !SameQuestionScope(billing, billingAgain) || !SameQuestionScope(both, bothReordered) {
		t.Error("two picks of the same names differ")
	}
	if SameQuestionScope(ScopePick{}, nil) || SameQuestionScope(nil, ScopePick{}) {
		t.Error("the zero pick is nil")
	}
}

func ExampleNewScopePick() {
	pick, err := NewScopePick([]string{"usage", "billing"})
	fmt.Println(pick.Subgraphs(), err)
	_, err = NewScopePick([]string{"billing", "billing"})
	fmt.Println(err)
	// Output:
	// [billing usage] <nil>
	// scope.pick names 1 to 16 subgraphs, each once
}

func ExampleMarshalQuestionScope() {
	pick, _ := NewScopePick([]string{"usage", "billing"})
	for _, scope := range []QuestionScope{ScopeAuto{}, pick, ScopeAll{}} {
		raw, _ := MarshalQuestionScope(scope)
		fmt.Println(string(raw))
	}
	// Output:
	// {"auto":{}}
	// {"pick":["billing","usage"]}
	// {"all":{}}
}

func ExampleParseQuestionScope() {
	scope, err := ParseQuestionScope([]byte(`{"pick": ["usage", "billing"]}`))
	fmt.Println(scope.(ScopePick).Subgraphs(), err)
	scope, err = ParseQuestionScope(nil)
	fmt.Println(scope, err)
	_, err = ParseQuestionScope([]byte(`{"route":{}}`))
	fmt.Println(err)
	// Output:
	// [billing usage] <nil>
	// <nil> <nil>
	// a question's scope is {"auto":{}}, {"pick":[...]} or {"all":{}}
}

func ExampleSameQuestionScope() {
	pick, _ := NewScopePick([]string{"billing"})
	again, _ := NewScopePick([]string{"billing"})
	fmt.Println(SameQuestionScope(pick, again), SameQuestionScope(ScopeAuto{}, ScopeAll{}), SameQuestionScope(nil, nil))
	// Output:
	// true false true
}

func ExampleValidSubgraphName() {
	fmt.Println(ValidSubgraphName("billing"), ValidSubgraphName("Billing"), ValidSubgraphName("foundry_x"))
	// Output:
	// true false false
}
