package api

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/findings"
)

// A hunt draft makes at most two model calls (plan §3 decision 17, §12): the draft and either its repair or the lookup
// of spellings, never both.

// callsModel answers a draft's calls in turn and its lookups from lookup (an error when it has none), counting both.
type callsModel struct {
	drafts   []string
	lookup   string
	lookErr  error
	asked    int
	requests []llm.Request
}

func (m *callsModel) Stream(_ context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	m.requests = append(m.requests, r)
	name, input := draftTool, ""
	if r.Tools[0].Name == draftCloseTool {
		if m.lookErr != nil {
			return func(yield func(llm.Chunk, error) bool) { yield(nil, m.lookErr) }
		}
		name, input = draftCloseTool, m.lookup
	} else {
		input = m.drafts[min(m.asked, len(m.drafts)-1)]
		m.asked++
	}
	return func(yield func(llm.Chunk, error) bool) {
		_ = yield(llm.ToolUse{ID: "t", Name: name, Input: json.RawMessage(input)}, nil) && yield(llm.Usage{In: 1000, Out: 200}, nil) && yield(llm.Stop{Reason: llm.StopToolUse}, nil)
	}
}

var spellingValues = draftValues{
	"Company": {
		"sector":            {Complete: true, Values: []string{"devtools", "Devtools", "dev tools", "Developer Tools", "fintech", "Fin Tech"}},
		"press_round_stage": {Complete: true, Values: []string{"Seed", "seed round", "Series A", "series_a"}},
	},
	"Deal": {"status": {Complete: true, Values: []string{"passed", "met"}}},
}

// twoKinds names a sector and a stage of press rounds: two properties a lookup widens.
const twoKinds = `{"subject":"Company","identity":"domain","match":[
 {"name":"sector","any":[{"start":{"type":"Company","where":[{"prop":"sector","op":"=","value":"devtools"}]},"steps":[]}]},
 {"name":"round_stage","any":[{"start":{"type":"Company","where":[{"prop":"press_round_stage","op":"=","value":"Seed"}]},"steps":[]}]}],
 "alternatives":[{"name":"passed","anchor":{"decided":{"name":"passed_deal","any":[{"start":{"type":"Company","where":[]},
  "steps":[{"via":"deal_for","dir":"in","to":"Deal","where":[{"prop":"status","op":"=","value":"passed"}]}],"date":{"at":1,"prop":"status_since"}}]}},"absent":[]}]}`

func runDraft(t *testing.T, model *callsModel, pricer llm.Pricer, goal string) (draftResult, int64, string, error) {
	t.Helper()
	w := vcWorld(t, goal, spellingValues)
	ask := draftPrompt(goal, w.schema, draftNotes{Links: w.links}, w.values)
	b := llm.Binding{Model: model, Pricer: pricer}
	maxOut, fits := draftOutput(b.Pricer, ask)
	require.True(t, fits)
	return draftCriteria(context.Background(), b, ask, maxOut, 0)
}

// wordsOf is the hunt's words a person confirms.
func wordsOf(res draftResult) []string {
	var out []string
	for _, line := range res.criteria.Words(findings.PlainNames{}) {
		out = append(out, findings.SegmentsText(line.Segments))
	}
	return out
}

func TestADraftMakesTwoModelCallsAtMost(t *testing.T) {
	both := `{"items":[{"item":0,"picked":[1,2,3]},{"item":1,"picked":[1]}]}`
	t.Run("a draft that reads is widened by one lookup of every kind it names: two calls", func(t *testing.T) {
		m := &callsModel{drafts: []string{twoKinds}, lookup: both}
		res, cost, failure, err := runDraft(t, m, draftPricers["small"], "devtools that raised")
		require.NoError(t, err)
		assert.Empty(t, failure)
		require.Len(t, m.requests, 2, "the draft and one lookup for both properties")
		assert.Equal(t, draftCloseTool, m.requests[1].Tools[0].Name)
		look := m.requests[1].Messages[0].Content[0].(llm.Text).Text
		assert.Contains(t, look, `"property":"sector"`)
		assert.Contains(t, look, `"property":"press_round_stage"`)
		assert.Equal(t, 2*draftPricers["small"].Micros(llm.Usage{In: 1000, Out: 200}), cost)
		words := strings.Join(wordsOf(res), "\n")
		assert.Contains(t, words, "sector contains ools", "the spellings the lookup added are in the hunt, as the fewest queries")
		assert.Contains(t, words, "press_round_stage contains eed")
		assert.NotContains(t, strings.Join(res.warnings, "\n"), "not widened")
	})
	t.Run("a draft that needed its repair has no call left for the lookup, and says so", func(t *testing.T) {
		m := &callsModel{drafts: []string{`{"subject":"Planet","match":[],"alternatives":[]}`, twoKinds}, lookup: both}
		res, _, failure, err := runDraft(t, m, draftPricers["small"], "devtools that raised")
		require.NoError(t, err)
		assert.Empty(t, failure)
		assert.Len(t, m.requests, 2, "the draft and its repair: no lookup")
		for _, r := range m.requests {
			assert.Equal(t, draftTool, r.Tools[0].Name)
		}
		require.NotEmpty(t, res.warnings)
		assert.Contains(t, strings.Join(res.warnings, "\n"), "the spellings of sector, press_round_stage were not widened: the draft's model calls were used")
	})
	t.Run("two refused answers are two calls", func(t *testing.T) {
		m := &callsModel{drafts: []string{`{"subject":"Planet","match":[],"alternatives":[]}`}, lookup: both}
		_, _, failure, _ := runDraft(t, m, draftPricers["small"], "devtools")
		assert.NotEmpty(t, failure)
		assert.Len(t, m.requests, 2)
	})
	t.Run("a lookup that fails is a warning and leaves the draft as written", func(t *testing.T) {
		m := &callsModel{drafts: []string{twoKinds}, lookErr: errors.New("down")}
		res, _, failure, err := runDraft(t, m, draftPricers["small"], "devtools")
		require.NoError(t, err)
		assert.Empty(t, failure)
		assert.Len(t, m.requests, 2)
		assert.Contains(t, strings.Join(res.warnings, "\n"), "were not widened: the model's lookup failed")
		assert.NotContains(t, strings.Join(wordsOf(res), "\n"), "sector contains ools", "no spelling of the lookup's; only those that differ in capitals and spaces")
	})
	t.Run("a price that leaves the lookup no room is a warning and one call", func(t *testing.T) {
		m := &callsModel{drafts: []string{twoKinds}, lookup: both}
		res, _, _, err := runDraft(t, m, llm.Pricer{Input: 100, Output: 2_000}, "devtools")
		require.NoError(t, err)
		assert.Len(t, m.requests, 1)
		assert.Contains(t, strings.Join(res.warnings, "\n"), "were not widened: the model's price leaves no room for it under the draft's cap")
	})
	t.Run("a lookup that adds no spelling asks for nothing more and says nothing", func(t *testing.T) {
		m := &callsModel{drafts: []string{twoKinds}, lookup: `{"items":[]}`}
		res, _, _, err := runDraft(t, m, draftPricers["small"], "devtools")
		require.NoError(t, err)
		assert.Len(t, m.requests, 2)
		assert.NotContains(t, strings.Join(res.warnings, "\n"), "not widened")
	})
	t.Run("a widening the checks refuse leaves the hunt as drafted, with the reason", func(t *testing.T) {
		values := []string{"devtools", "abcdefghijklmnopqrstuvwxyz"}
		for c := 'a'; c <= 't'; c++ {
			values = append(values, string([]rune{c, c}))
		}
		saved := spellingValues["Company"]["sector"]
		spellingValues["Company"]["sector"] = valueSet{Complete: true, Values: values}
		defer func() { spellingValues["Company"]["sector"] = saved }()
		// every value but the alphabet is picked: no fragment is shared, so each is a query of its own, over the 16 a hunt holds
		picked := make([]int, len(values)-2)
		for i := range picked {
			picked[i] = i + 2
		}
		raw, _ := json.Marshal(map[string]any{"items": []any{map[string]any{"item": 0, "picked": picked}}})
		m := &callsModel{drafts: []string{twoKinds}, lookup: string(raw)}
		res, _, failure, err := runDraft(t, m, draftPricers["small"], "devtools")
		require.NoError(t, err)
		assert.Empty(t, failure)
		assert.Len(t, m.requests, 2)
		assert.Contains(t, strings.Join(res.warnings, "\n"), "were not widened: the hunt with them was refused")
	})
}
