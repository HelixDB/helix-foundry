package foundryaskworker

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/ontologyagent/contracttest"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// wire is a scope as the request carries it; null for none.
func wire(t *testing.T, scope ontologyagent.AskScope) string {
	t.Helper()
	raw, err := json.Marshal(scope)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// pick is a question's pick of names.
func pick(t *testing.T, names ...string) model.ScopePick {
	t.Helper()
	p, err := model.NewScopePick(names)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Records as the engine writes them, of a split of core, billing and usage.
const (
	routeRecord = `{"mode":"route","opened":[{"subgraph":"core","by":"base"},{"subgraph":"billing","by":"start"},` +
		`{"subgraph":"usage","by":"route"},{"subgraph":"support","by":"widen"},{"subgraph":"hr","by":"focus"}],"unopened":[],"ignored":["bilings"]}`
	onlyRecord = `{"mode":"only","opened":[{"subgraph":"core","by":"base"},{"subgraph":"billing","by":"pinned"}],"unopened":["usage"]}`
	// namedRecord is a route whose start opened billing: the question named it.
	namedRecord = `{"mode":"route","opened":[{"subgraph":"core","by":"base"},{"subgraph":"billing","by":"question"}],"unopened":["usage"],"ignored":[]}`
	// namedRoutedRecord is one whose words opened billing and whose model then
	// opened usage.
	namedRoutedRecord = `{"mode":"route","opened":[{"subgraph":"core","by":"base"},{"subgraph":"billing","by":"question"},` +
		`{"subgraph":"usage","by":"route"}],"unopened":[],"ignored":[]}`
	// baseOnlyRecord is a pick of the base alone: the engine records it as base.
	baseOnlyRecord = `{"mode":"only","opened":[{"subgraph":"core","by":"base"}],"unopened":["billing","usage"]}`
	allRecord      = `{"mode":"all","opened":[{"subgraph":"core","by":"base"},{"subgraph":"billing","by":"all"},{"subgraph":"usage","by":"all"}]}`
	// badRecord is one DecodeAskScopeRecord refuses: a pick never widens.
	badRecord = `{"mode":"only","opened":[{"subgraph":"billing","by":"widen"}],"unopened":[]}`
)

func TestResolveScope(t *testing.T) {
	split := []string{"billing", "core", "usage"}
	wide := []string{"billing", "core", "hr", "support", "usage"}
	sent := func(scope model.QuestionScope) model.ThreadScopeRow {
		return model.ThreadScopeRow{ID: "q-0", Scope: scope}
	}
	recorded := func(record string) model.ThreadScopeRow {
		return model.ThreadScopeRow{ID: "q-0", Record: json.RawMessage(record)}
	}
	both := func(scope model.QuestionScope, record string) model.ThreadScopeRow {
		return model.ThreadScopeRow{ID: "q-0", Scope: scope, Record: json.RawMessage(record)}
	}
	// holds is a grantee holding part of the load whose subgraph grants give
	// names; none holds part of it through source grants alone.
	holds := func(names ...string) pickable { return func(n string) bool { return slices.Contains(names, n) } }
	none := holds()
	for _, tc := range []struct {
		name    string
		split   []string
		flagOff bool
		may     pickable
		sent    model.QuestionScope
		thread  []model.ThreadScopeRow
		want    string
	}{
		// 1: a whole version is asked as before subgraphs, whatever was sent.
		{name: "1 whole, sent none", want: `null`},
		{name: "1 whole, sent all", sent: model.ScopeAll{}, want: `null`},
		{name: "1 whole, sent a pick", sent: pick(t, "billing"), thread: []model.ThreadScopeRow{sent(model.ScopeAll{})}, want: `null`},
		// 2: with choosing subgraphs off nothing routes.
		{name: "2 flag off, sent none", split: split, flagOff: true, want: `{"all":{}}`},
		{name: "2 flag off, sent auto", split: split, flagOff: true, sent: model.ScopeAuto{}, want: `{"all":{}}`},
		{name: "2 flag off, sent a pick", split: split, flagOff: true, sent: pick(t, "billing"), want: `{"all":{}}`},
		{name: "2 flag off, a thread's pick", split: split, flagOff: true, thread: []model.ThreadScopeRow{sent(pick(t, "billing"))}, want: `{"all":{}}`},
		// 3: auto resets the thread.
		{name: "3 sent auto", split: split, sent: model.ScopeAuto{}, want: `{"route":{"start":[]}}`},
		{name: "3 sent auto after all", split: split, sent: model.ScopeAuto{}, thread: []model.ThreadScopeRow{sent(model.ScopeAll{})},
			want: `{"route":{"start":[]}}`},
		{name: "3 sent auto after a route", split: split, sent: model.ScopeAuto{}, thread: []model.ThreadScopeRow{recorded(routeRecord)},
			want: `{"route":{"start":[]}}`},
		// 4: a pick the API checked against the version.
		{name: "4 sent a pick", split: split, sent: pick(t, "usage", "billing"), thread: []model.ThreadScopeRow{sent(model.ScopeAll{})},
			want: `{"only":["billing","usage"]}`},
		{name: "4 sent a pick, holding part of the load by source grants", split: split, may: none, sent: pick(t, "usage", "billing"),
			want: `{"route":{"start":["billing","usage"]}}`},
		{name: "4 sent a pick of the subgraphs its grants give", split: split, may: holds("billing", "usage"), sent: pick(t, "usage", "billing"),
			want: `{"only":["billing","usage"]}`},
		{name: "4 sent a pick, a grant of one lost since", split: split, may: holds("billing"), sent: pick(t, "usage", "billing"),
			want: `{"route":{"start":["billing","usage"]}}`},
		// 5
		{name: "5 sent all", split: split, sent: model.ScopeAll{}, thread: []model.ThreadScopeRow{sent(pick(t, "billing"))}, want: `{"all":{}}`},
		// 6a: nothing in the thread says anything.
		{name: "6a no thread", split: split, want: `{"route":{"start":[]}}`},
		{name: "6a rows that say nothing", split: split,
			thread: []model.ThreadScopeRow{{ID: "q-queued"}, recorded(badRecord), recorded(`not json`)}, want: `{"route":{"start":[]}}`},
		// 6b
		{name: "6b a thread's pick", split: split, thread: []model.ThreadScopeRow{sent(pick(t, "core", "billing"))},
			want: `{"only":["billing","core"]}`},
		{name: "6b a thread's pick, over what it read", split: split, thread: []model.ThreadScopeRow{both(pick(t, "billing"), allRecord)},
			want: `{"only":["billing"]}`},
		{name: "6b a thread's pick naming one the version dropped", split: split,
			thread: []model.ThreadScopeRow{sent(pick(t, "billing", "support"))}, want: `{"route":{"start":["billing"]}}`},
		{name: "6b a thread's pick of only what the version dropped", split: split, thread: []model.ThreadScopeRow{sent(pick(t, "support"))},
			want: `{"route":{"start":[]}}`},
		{name: "6b a thread's pick, holding part of the load by source grants", split: split, may: none,
			thread: []model.ThreadScopeRow{sent(pick(t, "core", "billing"))}, want: `{"route":{"start":["billing","core"]}}`},
		{name: "6b a thread's pick of the subgraphs its grants give", split: split, may: holds("billing", "core"),
			thread: []model.ThreadScopeRow{sent(pick(t, "core", "billing"))}, want: `{"only":["billing","core"]}`},
		// 6c
		{name: "6c a thread's all", split: split, thread: []model.ThreadScopeRow{sent(model.ScopeAll{}), sent(pick(t, "billing"))},
			want: `{"all":{}}`},
		// 6d: where the route went, but its base, that the version has.
		{name: "6d a thread's auto and its route", split: split, thread: []model.ThreadScopeRow{both(model.ScopeAuto{}, routeRecord)},
			want: `{"route":{"start":["billing","usage"]}}`},
		{name: "6d a thread's auto and its route, every hint kept", split: wide,
			thread: []model.ThreadScopeRow{both(model.ScopeAuto{}, routeRecord)}, want: `{"route":{"start":["billing","usage","support","hr"]}}`},
		{name: "6d a thread's auto still queued", split: split, thread: []model.ThreadScopeRow{sent(model.ScopeAuto{}), recorded(allRecord)},
			want: `{"route":{"start":[]}}`},
		{name: "6d a thread's auto that read all, the flag off then", split: split,
			thread: []model.ThreadScopeRow{both(model.ScopeAuto{}, allRecord)}, want: `{"route":{"start":[]}}`},
		{name: "6d a thread's auto whose record can't be read", split: split,
			thread: []model.ThreadScopeRow{both(model.ScopeAuto{}, badRecord)}, want: `{"route":{"start":[]}}`},
		{name: "6d a recorded route", split: split, thread: []model.ThreadScopeRow{recorded(routeRecord), sent(model.ScopeAll{})},
			want: `{"route":{"start":["billing","usage"]}}`},
		// What a question's words opened is that question's guess: the next one
		// routes by its own words, from what the model opened.
		{name: "6d a recorded route its question's words opened", split: split, thread: []model.ThreadScopeRow{recorded(namedRecord)},
			want: `{"route":{"start":[]}}`},
		{name: "6d a recorded route its question's words and the model opened", split: split, thread: []model.ThreadScopeRow{recorded(namedRoutedRecord)},
			want: `{"route":{"start":["usage"]}}`},
		// 6e
		{name: "6e a recorded pick", split: split, thread: []model.ThreadScopeRow{recorded(onlyRecord)}, want: `{"only":["billing"]}`},
		{name: "6e a recorded pick, holding part of the load by source grants", split: split, may: none,
			thread: []model.ThreadScopeRow{recorded(onlyRecord)}, want: `{"route":{"start":["billing"]}}`},
		{name: "6e a recorded pick of a subgraph its grants give", split: split, may: holds("billing"),
			thread: []model.ThreadScopeRow{recorded(onlyRecord)}, want: `{"only":["billing"]}`},
		{name: "6e a recorded pick the version dropped", split: []string{"core", "usage"}, thread: []model.ThreadScopeRow{recorded(onlyRecord)},
			want: `{"route":{"start":[]}}`},
		{name: "6e a recorded pick of the base", split: split, thread: []model.ThreadScopeRow{recorded(baseOnlyRecord)},
			want: `{"only":["core"]}`},
		{name: "6e a recorded pick of the base, its grants giving another", split: split, may: holds("billing"),
			thread: []model.ThreadScopeRow{recorded(baseOnlyRecord)}, want: `{"route":{"start":["core"]}}`},
		// 6f
		{name: "6f a recorded all", split: split, thread: []model.ThreadScopeRow{recorded(allRecord), sent(pick(t, "billing"))},
			want: `{"all":{}}`},
		// The first row that says something decides; one that doesn't is skipped.
		{name: "skips rows that say nothing", split: split,
			thread: []model.ThreadScopeRow{{ID: "q-queued"}, recorded(badRecord), recorded(onlyRecord), sent(model.ScopeAll{})},
			want:   `{"only":["billing"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			may := tc.may
			if may == nil {
				may = anyPick
			}
			got := resolveScope(tc.split, !tc.flagOff, may, tc.sent, tc.thread)
			if w := wire(t, got); w != tc.want {
				t.Fatalf("resolved %s, want %s", w, tc.want)
			}
		})
	}

	// A thread follows its scope from question to question until one is sent:
	// what each is sent and what the engine records of it.
	t.Run("a pick sticks", func(t *testing.T) {
		q1 := model.ThreadScopeRow{ID: "q-1", Scope: pick(t, "billing"), Record: json.RawMessage(onlyRecord)}
		q2 := resolveScope(split, true, anyPick, nil, []model.ThreadScopeRow{q1})
		q2Row := model.ThreadScopeRow{ID: "q-2", Record: json.RawMessage(onlyRecord)}
		q3 := resolveScope(split, true, anyPick, nil, []model.ThreadScopeRow{q2Row, q1})
		if wire(t, q2) != `{"only":["billing"]}` || wire(t, q3) != `{"only":["billing"]}` {
			t.Fatalf("q2 %s, q3 %s: a pick stays a pick", wire(t, q2), wire(t, q3))
		}
	})
	// The engine leaves a pinned base out of the pinned names: a pick of the
	// base still sticks past the follow-up that inherited it.
	t.Run("a pick of the base sticks", func(t *testing.T) {
		q1 := model.ThreadScopeRow{ID: "q-1", Scope: pick(t, "core"), Record: json.RawMessage(baseOnlyRecord)}
		q2 := resolveScope(split, true, anyPick, nil, []model.ThreadScopeRow{q1})
		q2Row := model.ThreadScopeRow{ID: "q-2", Record: json.RawMessage(baseOnlyRecord)}
		q3 := resolveScope(split, true, anyPick, nil, []model.ThreadScopeRow{q2Row, q1})
		if wire(t, q2) != `{"only":["core"]}` || wire(t, q3) != `{"only":["core"]}` {
			t.Fatalf("q2 %s, q3 %s: a pick of the base stays a pick", wire(t, q2), wire(t, q3))
		}
	})
	t.Run("all sticks until auto is sent", func(t *testing.T) {
		q1 := model.ThreadScopeRow{ID: "q-1", Scope: model.ScopeAll{}, Record: json.RawMessage(allRecord)}
		q2 := resolveScope(split, true, anyPick, nil, []model.ThreadScopeRow{q1})
		q2Row := model.ThreadScopeRow{ID: "q-2", Record: json.RawMessage(allRecord)}
		q3 := resolveScope(split, true, anyPick, model.ScopeAuto{}, []model.ThreadScopeRow{q2Row, q1})
		q3Row := model.ThreadScopeRow{ID: "q-3", Scope: model.ScopeAuto{},
			Record: json.RawMessage(`{"mode":"route","opened":[{"subgraph":"core","by":"base"},{"subgraph":"usage","by":"route"}],"unopened":["billing"],"ignored":[]}`)}
		q4 := resolveScope(split, true, anyPick, nil, []model.ThreadScopeRow{q3Row, q2Row, q1})
		if wire(t, q2) != `{"all":{}}` || wire(t, q3) != `{"route":{"start":[]}}` || wire(t, q4) != `{"route":{"start":["usage"]}}` {
			t.Fatalf("q2 %s, q3 %s, q4 %s", wire(t, q2), wire(t, q3), wire(t, q4))
		}
	})
	// Every scope it resolves is one the engine takes.
	t.Run("the engine takes what it resolves", func(t *testing.T) {
		for _, scope := range []ontologyagent.AskScope{
			resolveScope(split, true, anyPick, nil, nil),
			resolveScope(wide, true, anyPick, nil, []model.ThreadScopeRow{recorded(routeRecord)}),
			resolveScope(split, true, anyPick, pick(t, "billing", "core", "usage"), nil),
			resolveScope(split, false, anyPick, nil, nil),
		} {
			if _, err := ontologyagent.ParseAskScope([]byte(wire(t, scope))); err != nil {
				t.Fatalf("%s: %v", wire(t, scope), err)
			}
		}
	})
}

func Example_resolveScope() {
	split := []string{"billing", "core"}
	for _, scope := range []ontologyagent.AskScope{
		resolveScope(nil, true, anyPick, model.ScopeAll{}, nil),
		resolveScope(split, false, anyPick, nil, nil),
		resolveScope(split, true, anyPick, nil, nil),
		resolveScope(split, true, anyPick, nil, []model.ThreadScopeRow{{Scope: model.ScopeAll{}}}),
	} {
		raw, _ := json.Marshal(scope)
		fmt.Println(string(raw))
	}
	// Output:
	// null
	// {"all":{}}
	// {"route":{"start":[]}}
	// {"all":{}}
}

// askedScope is the scope of the agent's first request, as sent; "" for none.
// The request is checked against ask_request.json.
func askedScope(t *testing.T, h *harness) string {
	t.Helper()
	raw := h.agent.calls()[0]
	if err := contracttest.Validate(t, contracttest.Schema(t, "ask_request.json"), []byte(raw)); err != nil {
		t.Fatalf("the request does not match ask_request.json: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	return string(fields["scope"])
}

// splitHarness is the harness with ver-3 split into billing, core and usage,
// and choosing subgraphs on.
func splitHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.store.version.Subgraphs = []model.OntologyVersionSubgraph{{Name: "billing", Types: 1}, {Name: "core", Types: 2}, {Name: "usage", Types: 1}}
	h.task.runner.cfg.Foundry.Ontology.SplitSubgraphs = true
	return h
}

func TestAskScope(t *testing.T) {
	answered := func(t *testing.T, h *harness, q *model.FoundryQuestion) {
		t.Helper()
		if settled := h.run(t, q); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
			t.Fatalf("settled %+v", settled)
		}
	}
	// A whole version's question is sent no scope, whatever it was sent, and
	// its thread isn't read.
	t.Run("a whole version's question has none", func(t *testing.T) {
		h := newHarness(t)
		h.task.runner.cfg.Foundry.Ontology.SplitSubgraphs = true
		h.store.threadScopes = []model.ThreadScopeRow{{ID: "q-1", Scope: model.ScopeAll{}}}
		q := question(1)
		q.Scope = pick(t, "billing")
		answered(t, h, q)
		if got := askedScope(t, h); got != "" || h.store.threadScopeReads != 0 {
			t.Fatalf("scope %q, %d reads of the thread", got, h.store.threadScopeReads)
		}
	})
	t.Run("all with choosing subgraphs off", func(t *testing.T) {
		h := splitHarness(t)
		h.task.runner.cfg.Foundry.Ontology.SplitSubgraphs = false
		q := question(1)
		q.Scope = pick(t, "billing")
		answered(t, h, q)
		if got := askedScope(t, h); got != `{"all":{}}` || h.store.threadScopeReads != 0 {
			t.Fatalf("scope %s, %d reads of the thread", got, h.store.threadScopeReads)
		}
	})
	// A scope sent is the question's own: the thread isn't read.
	t.Run("the scope it was sent", func(t *testing.T) {
		h := splitHarness(t)
		q := question(1)
		q.Scope = pick(t, "usage", "billing")
		answered(t, h, q)
		if got := askedScope(t, h); got != `{"only":["billing","usage"]}` || h.store.threadScopeReads != 0 {
			t.Fatalf("scope %s, %d reads of the thread", got, h.store.threadScopeReads)
		}
	})
	// One sent none takes its thread's, resolved again at each attempt: a
	// retry may see an earlier question that ended meanwhile.
	t.Run("its thread's, at each attempt", func(t *testing.T) {
		h := splitHarness(t)
		answered(t, h, question(1))
		if got := askedScope(t, h); got != `{"route":{"start":[]}}` {
			t.Fatalf("scope %s", got)
		}
		h = splitHarness(t)
		h.store.threadScopes = []model.ThreadScopeRow{{ID: "q-1", LoadID: "load-1", Record: json.RawMessage(onlyRecord)}}
		answered(t, h, question(2))
		if got := askedScope(t, h); got != `{"only":["billing"]}` || h.store.threadScopeReads != 1 {
			t.Fatalf("scope %s, %d reads of the thread", got, h.store.threadScopeReads)
		}
	})
	t.Run("retries when the thread can't be read", func(t *testing.T) {
		h := splitHarness(t)
		h.store.threadScopeErr = errors.New("connection reset")
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].RetryAt == nil || !strings.Contains(settled[0].Error, "could not read the thread") ||
			len(h.agent.calls()) != 0 {
			t.Fatalf("settled %+v", settled)
		}
	})
	// A grantee's question follows only the questions it may be told of, as
	// its history does: one of a load its grants don't cover is no part of
	// its thread's scope, and one it read part of a load in counts while its
	// grants keep what it read.
	t.Run("a grantee follows only what it may be told of", func(t *testing.T) {
		h, q := granteeHarness(t)
		h.store.version.Subgraphs = []model.OntologyVersionSubgraph{{Name: "billing"}, {Name: "core"}}
		h.task.runner.cfg.Foundry.Ontology.SplitSubgraphs = true
		h.store.history = nil
		h.store.olderLoads = map[string]model.FoundryLoadInputs{
			"load-other": {LoadID: "load-other", Inputs: access.Inputs{Sets: []access.SetRef{{SetID: "set-no-one-holds"}}}},
		}
		kept := access.Inputs{Sets: []access.SetRef{{SetID: "set-1"}}}
		withheld := access.Inputs{Sets: []access.SetRef{{SetID: "set-no-one-holds"}}}
		h.store.threadScopes = []model.ThreadScopeRow{
			{ID: "q-uncovered", LoadID: "load-other", Scope: model.ScopeAll{}},
			{ID: "q-gone", LoadID: "load-gone", Scope: model.ScopeAll{}},
			{ID: "q-withheld", LoadID: "load-1", Seen: &withheld, Scope: model.ScopeAll{}},
			{ID: "q-part", LoadID: "load-1", Seen: &kept, Record: json.RawMessage(onlyRecord)},
		}
		answered(t, h, q)
		if got := askedScope(t, h); got != `{"only":["billing"]}` {
			t.Fatalf("scope %s: want q-part's pick, the rows before it dropped", got)
		}
	})
	// One holding part of the load by source grants alone is told of no
	// subgraph, so is never sent a pick: it starts a route from its thread's.
	// A question it asked when it held all of the load isn't one it may be
	// told of now.
	t.Run("part of the load routes from its thread's pick", func(t *testing.T) {
		h, q := partHarness(t)
		h.store.version.Subgraphs = []model.OntologyVersionSubgraph{{Name: "billing"}, {Name: "core"}}
		h.task.runner.cfg.Foundry.Ontology.SplitSubgraphs = true
		h.store.history = nil
		// What it held of the load then, which its grants still keep.
		held := access.Inputs{Tables: []access.TableRef{{ConnectorID: "conn-1", Table: "customers"}}, Sets: []access.SetRef{{SetID: "set-1"}}}
		h.store.threadScopes = []model.ThreadScopeRow{
			{ID: "q-whole", LoadID: "load-1", Scope: model.ScopeAll{}},
			{ID: "q-1", LoadID: "load-1", Seen: &held, Scope: pick(t, "billing")},
		}
		answered(t, h, q)
		if got := askedScope(t, h); got != `{"route":{"start":["billing"]}}` {
			t.Fatalf("scope %s", got)
		}
	})
}
