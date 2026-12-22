package ontologyagent

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/ontologyagent/contracttest"
)

// scoped is the worker's request with scope, as JSON, beside its question.
func scoped(t *testing.T, scope string) []byte {
	t.Helper()
	body, err := json.Marshal(askRequest())
	if err != nil {
		t.Fatal(err)
	}
	return []byte(strings.Replace(string(body), `"question":`, `"scope":`+scope+`,"question":`, 1))
}

// withScope is a budget_exhausted result recording scope.
func withScope(scope string) string {
	return `{"status":"budget_exhausted","limit":"steps","queries":[],"scope":` + scope + `,` + askUsage + `}`
}

// The spec's three records (build-L3.md §2.3), one of each mode.
const (
	routeRecord = `{"mode":"route","opened":[{"subgraph":"core","by":"base"},{"subgraph":"billing","by":"start"},` +
		`{"subgraph":"usage","by":"route"},{"subgraph":"support","by":"widen"},{"subgraph":"accounts","by":"focus"}],` +
		`"unopened":["hr"],"ignored":["bilings"]}`
	onlyRecord = `{"mode":"only","opened":[{"subgraph":"core","by":"base"},{"subgraph":"billing","by":"pinned"}],"unopened":["usage"]}`
	// namedRecord is a route whose start opened billing: the question named it.
	namedRecord = `{"mode":"route","opened":[{"subgraph":"core","by":"base"},{"subgraph":"billing","by":"question"}],"unopened":["usage"],"ignored":[]}`
	allRecord   = `{"mode":"all","opened":[{"subgraph":"core","by":"base"},{"subgraph":"billing","by":"all"},{"subgraph":"usage","by":"all"}]}`
)

func TestValidSubgraphName(t *testing.T) {
	// The backend reads a subgraph's name as the schema does, at each edge,
	// so a name it takes is one the engine takes.
	t.Run("agrees with the schema's SubgraphName", func(t *testing.T) {
		schema := contracttest.Schema(t, "ask_request.json")
		for name, valid := range map[string]bool{
			"billing": true, "a": true, "a1_": true, "core_2": true, "foundryx": true, "allx": true, "z" + strings.Repeat("9", 63): true,
			"": false, "Billing": false, "1a": false, "_a": false, "a-b": false, "a b": false, "é": false, "aé": false,
			"z" + strings.Repeat("9", 64): false, "all": false, "auto": false, "bridges": false, "default": false, "foundry": false,
			"none": false, "foundry_": false, "foundry_usage": false,
		} {
			if ValidSubgraphName(name) != valid {
				t.Errorf("ValidSubgraphName(%q) = %t", name, !valid)
			}
			quoted, _ := json.Marshal(name)
			if err := contracttest.Validate(t, schema, scoped(t, `{"only":[`+string(quoted)+`]}`)); (err == nil) != valid {
				t.Errorf("the schema with only %q: %v", name, err)
			}
		}
	})
}

func TestAskScope(t *testing.T) {
	// Each scope the worker sends is one the agent accepts; none leaves the
	// field out, so a whole version's request is as before 4.48.0.
	t.Run("builds requests the agent accepts", func(t *testing.T) {
		schema := contracttest.Schema(t, "ask_request.json")
		for name, scope := range map[string]AskScope{
			"route":             AskRoute{Start: []string{"billing", "bilings"}},
			"route, no start":   AskRoute{},
			"route, full start": AskRoute{Start: slices.Repeat([]string{strings.Repeat("é", 64)}, MaxSubgraphs)},
			"only":              AskOnly{Subgraphs: []string{"usage", "core"}},
			"only, every one":   AskOnly{Subgraphs: []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "p"}},
			"all":               AskAll{},
		} {
			req := askRequest()
			req.Scope = scope
			body, err := json.Marshal(req)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if err := contracttest.Validate(t, schema, body); err != nil {
				t.Errorf("%s: %s does not match ask_request.json: %v", name, body, err)
			}
		}
		plain, _ := json.Marshal(askRequest())
		if strings.Contains(string(plain), `"scope"`) {
			t.Fatalf("a request without a scope sends one: %s", plain)
		}
	})

	// A scope is written as the engine writes it back: hints in the order
	// given, each once, and pinned names sorted.
	t.Run("writes the engine's form", func(t *testing.T) {
		for _, c := range []struct {
			scope AskScope
			want  string
		}{
			{AskRoute{}, `{"route":{"start":[]}}`},
			{AskRoute{Start: []string{"usage", "core", "usage", ""}}, `{"route":{"start":["usage","core",""]}}`},
			{AskOnly{Subgraphs: []string{"usage", "core"}}, `{"only":["core","usage"]}`},
			{AskAll{}, `{"all":{}}`},
		} {
			got, err := json.Marshal(c.scope)
			if err != nil || string(got) != c.want {
				t.Errorf("%#v = %s, %v; want %s", c.scope, got, err, c.want)
			}
		}
	})

	// A scope the engine would refuse never reaches it: the request fails
	// to build, in the engine's words.
	t.Run("refuses to write what the engine refuses", func(t *testing.T) {
		seventeen := make([]string, MaxSubgraphs+1)
		for i := range seventeen {
			seventeen[i] = fmt.Sprintf("s%d", i)
		}
		for name, c := range map[string]struct {
			scope AskScope
			words string
		}{
			"17 hints":            {AskRoute{Start: seventeen}, "scope.route.start names at most 16"},
			"17 hints, repeated":  {AskRoute{Start: slices.Repeat([]string{"core"}, MaxSubgraphs+1)}, "scope.route.start names at most 16"},
			"a hint of 65":        {AskRoute{Start: []string{strings.Repeat("é", 65)}}, "each at most 64 characters"},
			"nothing pinned":      {AskOnly{}, "scope.only names 1 to 16 subgraphs, each once"},
			"an empty pin":        {AskOnly{Subgraphs: []string{}}, "scope.only names 1 to 16 subgraphs, each once"},
			"17 pinned":           {AskOnly{Subgraphs: seventeen}, "scope.only names 1 to 16 subgraphs, each once"},
			"a pin twice":         {AskOnly{Subgraphs: []string{"core", "usage", "core"}}, "scope.only names 1 to 16 subgraphs, each once"},
			"a pin of no name":    {AskOnly{Subgraphs: []string{"Core"}}, "subgraph `Core` is not a valid name: a lower-case letter"},
			"a pin of a reserved": {AskOnly{Subgraphs: []string{"core", "all"}}, "subgraph `all` is not a valid name"},
		} {
			req := askRequest()
			req.Scope = c.scope
			if body, err := json.Marshal(req); err == nil || !strings.Contains(err.Error(), c.words) {
				t.Errorf("%s: %s, %v", name, body, err)
			}
			if err := c.scope.Check(); err == nil || !strings.Contains(err.Error(), c.words) {
				t.Errorf("%s: Check = %v", name, err)
			}
		}
	})

	// ParseAskScope takes what the schema takes and refuses what it
	// refuses, so a scope the API stores is one the worker can send. (A null
	// scope, which the schema takes as none, is the caller's to read as
	// none: it is no scope to parse.)
	t.Run("reads what the schema takes, and nothing else", func(t *testing.T) {
		schema := contracttest.Schema(t, "ask_request.json")
		hints := func(n, chars int) string {
			return `{"route":{"start":["` + strings.Join(slices.Repeat([]string{strings.Repeat("é", chars)}, n), `","`) + `"]}}`
		}
		for raw, ok := range map[string]bool{
			`{"route":{"start":["billing","bilings","billing"]}}`: true,
			`{"route":{"start":[]}}`:                              true,
			`{"route":{}}`:                                        true,
			hints(MaxSubgraphs, 64):                               true,
			`{"only":["core","billing"]}`:                         true,
			`{"all":{}}`:                                          true,
			hints(MaxSubgraphs+1, 1):                              false,
			hints(1, 65):                                          false,
			`{"only":[]}`:                                         false,
			`{"only":["core","core"]}`:                            false,
			`{"only":["Core"]}`:                                   false,
			`{"only":["foundry_x"]}`:                              false,
			`{"only":"core"}`:                                     false,
			`{"only":null}`:                                       false,
			`{"only":[1]}`:                                        false,
			`{"all":{"x":1}}`:                                     false,
			`{"all":null}`:                                        false,
			`{"all":[]}`:                                          false,
			`{"route":{"start":[],"x":1}}`:                        false,
			`{"route":{"start":null}}`:                            false,
			`{"route":{"start":"billing"}}`:                       false,
			`{"route":{"start":[7]}}`:                             false,
			`{"route":null}`:                                      false,
			`{"route":[]}`:                                        false,
			`{"route":{},"all":{}}`:                               false,
			`{"pick":["core"]}`:                                   false,
			`{}`:                                                  false,
			`"all"`:                                               false,
			`[]`:                                                  false,
		} {
			if err := contracttest.Validate(t, schema, scoped(t, raw)); (err == nil) != ok {
				t.Errorf("the schema with scope %s: %v", raw, err)
			}
			if _, err := ParseAskScope([]byte(raw)); (err == nil) != ok {
				t.Errorf("ParseAskScope(%s): %v", raw, err)
			}
		}
		for _, raw := range []string{`null`, ``, `{"all":{}} {}`, `{"all":{}`} {
			if scope, err := ParseAskScope([]byte(raw)); err == nil {
				t.Errorf("ParseAskScope(%q) = %#v", raw, scope)
			}
		}
	})

	// What it reads is as written, and writes again as the engine would.
	t.Run("reads a scope as written", func(t *testing.T) {
		for raw, want := range map[string]struct {
			scope   AskScope
			written string
		}{
			`{"route":{"start":["b","a","b"]}}`: {AskRoute{Start: []string{"b", "a", "b"}}, `{"route":{"start":["b","a"]}}`},
			`{"route":{}}`:                      {AskRoute{Start: []string{}}, `{"route":{"start":[]}}`},
			`{"only":["usage","core"]}`:         {AskOnly{Subgraphs: []string{"usage", "core"}}, `{"only":["core","usage"]}`},
			` { "all" : { } } `:                 {AskAll{}, `{"all":{}}`},
		} {
			got, err := ParseAskScope([]byte(raw))
			if err != nil {
				t.Fatalf("ParseAskScope(%s): %v", raw, err)
			}
			if fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", want.scope) {
				t.Errorf("ParseAskScope(%s) = %#v, want %#v", raw, got, want.scope)
			}
			if written, err := json.Marshal(got); err != nil || string(written) != want.written {
				t.Errorf("%s written again: %s, %v", raw, written, err)
			}
		}
	})

	// The API shows a refused scope as the engine words it.
	t.Run("refuses in the engine's words", func(t *testing.T) {
		for raw, words := range map[string]string{
			`{"only":["core","core"]}`:                                "scope.only names 1 to 16 subgraphs, each once",
			`{"only":["Usage"]}`:                                      "subgraph `Usage` is not a valid name: a lower-case letter, then lower-case letters, digits or `_`",
			`{"route":{"start":["` + strings.Repeat("x", 65) + `"]}}`: "scope.route.start names at most 16 subgraphs, each at most 64 characters",
			`{"pick":["core"]}`:                                       `a scope is {"route": {"start": [...]}}, {"only": [...]} or {"all": {}}`,
		} {
			if _, err := ParseAskScope([]byte(raw)); err == nil || !strings.HasPrefix(err.Error(), words) {
				t.Errorf("ParseAskScope(%s): %v", raw, err)
			}
		}
	})
}

func TestDecodeAskScopeRecord(t *testing.T) {
	// Each mode's reasons are its schema's, in its order.
	t.Run("knows every mode's reasons", func(t *testing.T) {
		for mode, def := range map[AskScopeMode]string{AskScopeRoute: "RouteBy", AskScopeOnly: "PinBy", AskScopeAll: "AllBy"} {
			want := contracttest.Consts(t, "ask_result.json", def)
			got := make([]string, 0, len(scopeReasons[mode]))
			for _, by := range scopeReasons[mode] {
				got = append(got, string(by))
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s's reasons are %v, the schema's %s %v", mode, got, def, want)
			}
		}
		if len(scopeReasons) != 3 {
			t.Fatalf("modes: %v", scopeReasons)
		}
	})

	// A record of each mode reads whole: what it opened and why, what it
	// didn't and, routed, the hints that named nothing.
	t.Run("reads a record of every mode", func(t *testing.T) {
		for raw, want := range map[string]AskScopeRecord{
			routeRecord: {Mode: AskScopeRoute, Opened: []AskOpened{{"core", OpenedBase}, {"billing", OpenedStart}, {"usage", OpenedRoute},
				{"support", OpenedWiden}, {"accounts", OpenedFocus}}, Unopened: []string{"hr"}, Ignored: []string{"bilings"}},
			onlyRecord: {Mode: AskScopeOnly, Opened: []AskOpened{{"core", OpenedBase}, {"billing", OpenedPinned}}, Unopened: []string{"usage"}},
			allRecord:  {Mode: AskScopeAll, Opened: []AskOpened{{"core", OpenedBase}, {"billing", OpenedAll}, {"usage", OpenedAll}}},
			`{"mode":"route","opened":[],"unopened":[],"ignored":[]}`: {Mode: AskScopeRoute, Opened: []AskOpened{}, Unopened: []string{},
				Ignored: []string{}},
			// The engine opened billing before the first step: the question named it.
			namedRecord: {Mode: AskScopeRoute, Opened: []AskOpened{{"core", OpenedBase}, {"billing", OpenedQuestion}},
				Unopened: []string{"usage"}, Ignored: []string{}},
		} {
			got, err := DecodeAskScopeRecord([]byte(raw))
			if err != nil || fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", want) {
				t.Errorf("DecodeAskScopeRecord(%s) = %#v, %v", raw, got, err)
			}
		}
	})

	// The decoder takes what the schema takes and refuses what it refuses.
	t.Run("reads what the schema takes, and nothing else", func(t *testing.T) {
		schema := contracttest.Schema(t, "ask_result.json")
		for raw, ok := range map[string]bool{
			routeRecord: true, onlyRecord: true, allRecord: true, namedRecord: true,
			`{"mode":"only","opened":[{"subgraph":"core","by":"question"}],"unopened":[]}`:             false,
			`{"mode":"only","opened":[],"unopened":[]}`:                                                true,
			`{"mode":"all","opened":[]}`:                                                               true,
			`{"mode":"only","opened":[{"subgraph":"core","by":"widen"}],"unopened":[]}`:                false,
			`{"mode":"only","opened":[{"subgraph":"core","by":"all"}],"unopened":[]}`:                  false,
			`{"mode":"all","opened":[{"subgraph":"core","by":"pinned"}]}`:                              false,
			`{"mode":"route","opened":[{"subgraph":"core","by":"pinned"}],"unopened":[],"ignored":[]}`: false,
			`{"mode":"route","opened":[{"subgraph":"core","by":"all"}],"unopened":[],"ignored":[]}`:    false,
			`{"mode":"all","opened":[],"unopened":[]}`:                                                 false,
			`{"mode":"all","opened":[],"ignored":[]}`:                                                  false,
			`{"mode":"only","opened":[],"unopened":[],"ignored":[]}`:                                   false,
			`{"mode":"only","opened":[]}`:                                                              false,
			`{"mode":"route","opened":[],"unopened":[]}`:                                               false,
			`{"mode":"route","opened":[],"ignored":[]}`:                                                false,
			`{"mode":"route","unopened":[],"ignored":[]}`:                                              false,
			`{"mode":"route","opened":null,"unopened":[],"ignored":[]}`:                                false,
			`{"mode":"route","opened":[],"unopened":null,"ignored":[]}`:                                false,
			`{"mode":"pick","opened":[]}`:                                                              false,
			`{"opened":[]}`:                                                                            false,
			`{"mode":"only","opened":[{"subgraph":"Core","by":"base"}],"unopened":[]}`:                 false,
			`{"mode":"only","opened":[{"subgraph":"core","by":"base"}],"unopened":["all"]}`:            false,
			`{"mode":"only","opened":[{"subgraph":"core"}],"unopened":[]}`:                             false,
			`{"mode":"only","opened":[{"by":"base"}],"unopened":[]}`:                                   false,
			`{"mode":"only","opened":[{"subgraph":"core","by":"base","why":"x"}],"unopened":[]}`:       false,
			`{"mode":"all","opened":[],"why":"x"}`:                                                     false,
			`{"mode":"all","opened":"core"}`:                                                           false,
			`"all"`:                                                                                    false,
		} {
			if err := contracttest.Validate(t, schema, []byte(withScope(raw))); (err == nil) != ok {
				t.Errorf("the schema with scope %s: %v", raw, err)
			}
			if _, err := DecodeAskScopeRecord([]byte(raw)); (err == nil) != ok {
				t.Errorf("DecodeAskScopeRecord(%s): %v", raw, err)
			}
		}
		for _, raw := range []string{`null`, ``, allRecord + ` {}`} {
			if r, err := DecodeAskScopeRecord([]byte(raw)); err == nil {
				t.Errorf("DecodeAskScopeRecord(%q) = %#v", raw, r)
			}
		}
	})
}

func TestDecodeAskResultScope(t *testing.T) {
	// A question of a split version records where it read on every
	// outcome; the result carries it.
	t.Run("reads the scope of every outcome", func(t *testing.T) {
		schema := contracttest.Schema(t, "ask_result.json")
		for name, raw := range map[string]string{
			"answered":         strings.Replace(answered(citeEveryTarget), `"status":"answered",`, `"status":"answered","scope":`+routeRecord+`,`, 1),
			"cannot_answer":    `{"status":"cannot_answer","reason":"r","gap":"g","kind":"not_opened","scope":` + onlyRecord + `,` + askQueries + `,` + askUsage + `}`,
			"budget_exhausted": withScope(allRecord),
			"failed":           `{"status":"failed","reason":"no_answer","scope":` + routeRecord + `,"queries":[],` + askUsage + `}`,
		} {
			if err := contracttest.Validate(t, schema, []byte(raw)); err != nil {
				t.Fatalf("%s does not match ask_result.json: %v", name, err)
			}
			got, err := DecodeAskResult([]byte(raw))
			if err != nil || got.Scope == nil || got.ScopeErr != nil || len(got.Scope.Opened) == 0 {
				t.Fatalf("%s: %+v, %v", name, got, err)
			}
		}
	})

	// A whole version's result, and every result before 4.48.0, has none.
	t.Run("has none where none is recorded", func(t *testing.T) {
		for _, raw := range []string{withScope("null"), `{"status":"budget_exhausted","limit":"steps","queries":[],` + askUsage + `}`} {
			got, err := DecodeAskResult([]byte(raw))
			if err != nil || got.Scope != nil || got.ScopeErr != nil {
				t.Fatalf("%s: %+v, %v", raw, got, err)
			}
		}
	})

	// A route the backend can't read never costs the answer: it is left out,
	// and the worker logs why.
	t.Run("leaves out a scope it can't read", func(t *testing.T) {
		for _, scope := range []string{`{"mode":"only","opened":[{"subgraph":"core","by":"widen"}],"unopened":[]}`, `"all"`, `{"mode":"pick"}`} {
			raw := strings.Replace(answered(citeEveryTarget), `"status":"answered",`, `"status":"answered","scope":`+scope+`,`, 1)
			got, err := DecodeAskResult([]byte(raw))
			if err != nil || got.Status != AskAnswered || len(got.Citations) != 12 || got.Scope != nil || got.ScopeErr == nil {
				t.Fatalf("%s: %+v, %v", scope, got, err)
			}
		}
	})
}

func TestGapKind(t *testing.T) {
	// The kinds are the schema's, in its order, not_opened among them.
	t.Run("names every kind the schema does", func(t *testing.T) {
		want := contracttest.Consts(t, "ask_result.json", "GapKind")
		got := make([]string, 0, len(GapKinds))
		for _, k := range GapKinds {
			got = append(got, string(k))
		}
		if !slices.Equal(got, want) || GapKinds[len(GapKinds)-1] != GapNotOpened {
			t.Fatalf("GapKinds = %v, the schema's %v", got, want)
		}
	})

	// A cannot_answer reads its kind; one from before 4.7.0 has none.
	t.Run("reads each kind of cannot_answer", func(t *testing.T) {
		schema := contracttest.Schema(t, "ask_result.json")
		for _, kind := range append([]GapKind{""}, GapKinds...) {
			field := ""
			if kind != "" {
				field = `"kind":"` + string(kind) + `",`
			}
			raw := `{"status":"cannot_answer","reason":"r","gap":"g",` + field + `"queries":[],` + askUsage + `}`
			if err := contracttest.Validate(t, schema, []byte(raw)); err != nil {
				t.Fatalf("%s does not match ask_result.json: %v", raw, err)
			}
			if got, err := DecodeAskResult([]byte(raw)); err != nil || got.Kind != kind {
				t.Fatalf("%s: %+v, %v", raw, got, err)
			}
		}
		raw := `{"status":"cannot_answer","reason":"r","gap":"g","kind":null,"queries":[],` + askUsage + `}`
		if got, err := DecodeAskResult([]byte(raw)); err != nil || got.Kind != "" {
			t.Fatalf("a null kind: %+v, %v", got, err)
		}
	})

	// A kind the contract doesn't name, or on another outcome, is refused.
	t.Run("refuses a kind the contract doesn't allow", func(t *testing.T) {
		schema := contracttest.Schema(t, "ask_result.json")
		unknown := `{"status":"cannot_answer","reason":"r","gap":"g","kind":"out_of_scope","queries":[],` + askUsage + `}`
		if err := contracttest.Validate(t, schema, []byte(unknown)); err == nil {
			t.Fatal("ask_result.json accepted kind out_of_scope")
		}
		for _, raw := range []string{
			unknown,
			`{"status":"budget_exhausted","limit":"steps","kind":"absent","queries":[],` + askUsage + `}`,
			strings.Replace(answered(citeEveryTarget), `"status":"answered",`, `"status":"answered","kind":"not_opened",`, 1),
		} {
			if got, err := DecodeAskResult([]byte(raw)); err == nil {
				t.Errorf("decoded %s: %+v", raw, got)
			}
		}
	})
}

func ExampleValidSubgraphName() {
	fmt.Println(ValidSubgraphName("billing"), ValidSubgraphName("Billing"), ValidSubgraphName("all"), ValidSubgraphName("foundry_x"))
	// Output:
	// true false false false
}

func ExampleParseAskScope() {
	scope, err := ParseAskScope([]byte(`{"only":["usage","core"]}`))
	written, _ := json.Marshal(scope)
	fmt.Println(string(written), err)
	scope, err = ParseAskScope([]byte(`{"route":{"start":["billing","billing"]}}`))
	written, _ = json.Marshal(scope)
	fmt.Println(string(written), err)
	_, err = ParseAskScope([]byte(`{"only":["core","core"]}`))
	fmt.Println(err)
	// Output:
	// {"only":["core","usage"]} <nil>
	// {"route":{"start":["billing"]}} <nil>
	// scope.only names 1 to 16 subgraphs, each once
}

func ExampleAskScope() {
	req := AskRequest{Scope: AskAll{}}
	body, _ := json.Marshal(req.Scope)
	fmt.Println(string(body))
	_, err := json.Marshal(AskOnly{Subgraphs: []string{"core", "core"}})
	fmt.Println(err)
	// Output:
	// {"all":{}}
	// json: error calling MarshalJSON for type ontologyagent.AskOnly: scope.only names 1 to 16 subgraphs, each once
}

func ExampleDecodeAskScopeRecord() {
	r, err := DecodeAskScopeRecord([]byte(`{"mode":"only","opened":[{"subgraph":"core","by":"base"},` +
		`{"subgraph":"billing","by":"pinned"}],"unopened":["usage"]}`))
	fmt.Println(r.Mode, r.Opened, r.Unopened, err)
	_, err = DecodeAskScopeRecord([]byte(`{"mode":"only","opened":[{"subgraph":"core","by":"widen"}],"unopened":[]}`))
	fmt.Println(err)
	// Output:
	// only [{core base} {billing pinned}] [usage] <nil>
	// the question's only scope opened core by "widen"
}
