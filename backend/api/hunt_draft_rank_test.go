package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/findings"
)

// rankedSketch is a hunt over the VC sample whose success is a round of a company, with the rank written as given.
func rankedSketch(t *testing.T, rank string) string {
	t.Helper()
	round := `{"name":"later_round","any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"raised","dir":"out","to":"FundingRound","where":[{"prop":"amount_currency","op":"=","value":"USD"}]}],"date":{"at":1,"prop":"announced_on"}}]}`
	out := `{"subject":"Company","identity":"domain","match":[{"name":"thesis","any":[{"start":{"type":"Company","where":[]},"steps":[]}]}],
	 "alternatives":[{"name":"passed","anchor":{"decided":{"name":"passed_deal","any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"deal_for","dir":"in","to":"Deal","where":[{"prop":"status","op":"=","value":"passed"}]}],"date":{"at":1,"prop":"status_since"}}]}},"absent":[],"success":` + round + `}]`
	if rank != "" {
		out += `,"rank":` + rank
	}
	return out + `}`
}

func TestADraftMayRankItsLeadsByANumber(t *testing.T) {
	w := vcWorld(t, "Companies we passed on, the biggest round first", spellingValues)
	w.values = draftValues{"Deal": {"status": {Complete: true, Values: []string{"passed", "met"}}}, "FundingRound": {"amount_currency": {Complete: true, Values: []string{"USD", "EUR"}}}}

	t.Run("a number of the success's record is a column the rank reads", func(t *testing.T) {
		got, err := parseDraft(w, json.RawMessage(rankedSketch(t, `{"criterion":"later_round","prop":"amount"}`)))
		require.NoError(t, err)
		require.NotNil(t, got.criteria.Rank)
		assert.Equal(t, "later_round", got.criteria.Rank.Criterion)
		assert.EqualValues(t, 2, got.criteria.Rank.Col, "after the entity and the date")
		assert.True(t, got.criteria.Rank.Scale.Equal(decimal.NewFromInt(1)), "until the dry run sets it")
		assert.Contains(t, strings.Join(got.warnings, "\n"), `ordered by the greatest amount of "later_round"`)
		raw, err := got.criteria.JSON()
		require.NoError(t, err)
		again, err := findings.ParseCriteria(raw)
		require.NoError(t, err, "what the person confirms reads back")
		assert.Equal(t, got.criteria.Rank.Col, again.Rank.Col)
	})
	t.Run("the first match carries its identity before the number", func(t *testing.T) {
		sketch := strings.Replace(rankedSketch(t, `{"criterion":"thesis","prop":"press_round_usd"}`), `"steps":[]}]}],`, `"steps":[]}]}],`, 1)
		got, err := parseDraft(w, json.RawMessage(sketch))
		require.NoError(t, err)
		assert.EqualValues(t, 2, got.criteria.Rank.Col, "the entity, the identity, then the number")
	})
	t.Run("no rank is the recency of the success, as before", func(t *testing.T) {
		got, err := parseDraft(w, json.RawMessage(rankedSketch(t, "")))
		require.NoError(t, err)
		assert.Nil(t, got.criteria.Rank)
	})
}

func TestARankThatCannotBeReadIsRefused(t *testing.T) {
	w := vcWorld(t, "Companies we passed on, the biggest round first", nil)
	w.values = draftValues{"Deal": {"status": {Complete: true, Values: []string{"passed", "met"}}}, "FundingRound": {"amount_currency": {Complete: true, Values: []string{"USD", "EUR"}}}}
	for name, tc := range map[string]struct{ rank, why string }{
		"a criterion of no name":               {`{"criterion":"biggest","prop":"amount"}`, "no criterion of the hunt"},
		"a property no record of it has":       {`{"criterion":"later_round","prop":"valuation"}`, "no record on its path has a number property"},
		"a property that is no number":         {`{"criterion":"later_round","prop":"round"}`, "no record on its path has a number property"},
		"a date":                               {`{"criterion":"later_round","prop":"announced_on"}`, "no record on its path has a number property"},
		"a number of a record the path misses": {`{"criterion":"passed_deal","prop":"amount"}`, "no record on its path has a number property"},
		"no property":                          {`{"criterion":"later_round"}`, "no record on its path"},
		"a field of no grammar":                {`{"criterion":"later_round","prop":"amount","scale":"5"}`, "unknown field"},
		"a string":                             {`"later_round"`, "cannot unmarshal"},
	} {
		_, err := parseDraft(w, json.RawMessage(rankedSketch(t, tc.rank)))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), tc.why, name)
	}
	t.Run("an absence finds no row to rank by", func(t *testing.T) {
		sketch := strings.Replace(rankedSketch(t, `{"criterion":"met_deal","prop":"amount"}`), `"absent":[]`, `"absent":[{"name":"met_deal","said":"passed on","any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"deal_for","dir":"in","to":"Deal","where":[{"prop":"status","op":"=","value":"met"}]}]}]}]`, 1)
		_, err := parseDraft(w, json.RawMessage(sketch))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "an absence")
	})
	t.Run("a rank is no hunt by itself", func(t *testing.T) {
		_, err := parseDraft(w, json.RawMessage(`{"rank":{"criterion":"later_round","prop":"amount"}}`))
		require.Error(t, err)
	})
	t.Run("one branch of the criterion with no number on its path", func(t *testing.T) {
		sketch := strings.Replace(rankedSketch(t, `{"criterion":"later_round","prop":"amount"}`), `"date":{"at":1,"prop":"announced_on"}}]}`,
			`"date":{"at":1,"prop":"announced_on"}},{"start":{"type":"Company","where":[]},"steps":[],"date":{"at":0,"prop":"first_seen_on"}}]}`, 1)
		_, err := parseDraft(w, json.RawMessage(sketch))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "query 2")
	})
}

func TestTheRankScaleIsTheDryRunsMedian(t *testing.T) {
	c := findings.Criteria{Rank: &findings.Rank{Criterion: "later_round", Col: 2, Scale: decimal.NewFromInt(1)}}
	got, warn := withRankScale(c, []huntCount{{name: "thesis", ranks: []float64{999}}, {name: "later_round", ranks: []float64{8e6, 2e6, 4e6}}})
	assert.Empty(t, warn)
	assert.True(t, got.Rank.Scale.Equal(decimal.NewFromInt(4_000_000)), got.Rank.Scale.String())
	assert.True(t, c.Rank.Scale.Equal(decimal.NewFromInt(1)), "the draft's own criteria are not changed")
	for name, counts := range map[string][]huntCount{
		"no rows":           {{name: "later_round"}},
		"a median of zero":  {{name: "later_round", ranks: []float64{0, 0, 5}}},
		"another criterion": {{name: "thesis", ranks: []float64{5}}},
	} {
		got, warn := withRankScale(c, counts)
		assert.True(t, got.Rank.Scale.Equal(decimal.NewFromInt(1)), name)
		require.Len(t, warn, 1, name)
		assert.Contains(t, warn[0], "the scale is 1", name)
	}
	plain, warn := withRankScale(findings.Criteria{}, nil)
	assert.Nil(t, plain.Rank)
	assert.Empty(t, warn)
	assert.Nil(t, rankValues(findings.Criteria{}, "x", [][]json.RawMessage{{json.RawMessage(`1`)}}))
	assert.Equal(t, []float64{7}, rankValues(c, "later_round", [][]json.RawMessage{{json.RawMessage(`"e"`), json.RawMessage(`"d"`), json.RawMessage(`7`)}, {json.RawMessage(`"e"`)}, {json.RawMessage(`"e"`), json.RawMessage(`"d"`), json.RawMessage(`"x"`)}}))
}

func TestADraftWithARankFixesItsScaleFromTheRowsItReads(t *testing.T) {
	good := sketchOf(huntCriteria("Company", "devtools"))
	var sketch map[string]any
	require.NoError(t, json.Unmarshal([]byte(good), &sketch))
	sketch["rank"] = map[string]any{"criterion": "later_round", "prop": "amount_usd"}
	raw, err := json.Marshal(sketch)
	require.NoError(t, err)
	s, store, reader := goalsService(t)
	store.settings.AgentEnabled = true
	model := &researchModelFake{answers: []researchAnswer{{tool: draftTool, input: string(raw)}}}
	s.deps.ResearchModels = func(ai.Resolved, *ai.Catalog, ai.Role) (llm.Binding, error) {
		return llm.Binding{Model: model, Pricer: llm.Pricer{Input: 1000, Output: 2000}}, nil
	}
	reader.answer = func(item string) string {
		if strings.Contains(item, `"rows"`) && strings.Contains(item, `"FundingRound"`) {
			return `{"ok":{"kind":"query","result":{"kind":"rows","rows":[{"cells":[{"type":"Company","id":"c1","name":"Ada Co"},"2022-01-01",8000000],"edges":[]},{"cells":[{"type":"Company","id":"c2","name":"Bo Inc"},"2022-02-01",2000000],"edges":[]},{"cells":[{"type":"Company","id":"c3","name":"Cy Inc"},"2022-02-01",4000000],"edges":[]}],"total":3}}}`
		}
		return huntAnswers(item)
	}
	c, ctx := client(t, s, fOwner)
	got, err := draftHunt(c, ctx, fiveMillion)
	require.NoError(t, err)
	d := got.GetDraft()
	require.NotNil(t, d)
	var wire struct {
		Rank struct {
			Criterion string `json:"criterion"`
			Col       int    `json:"col"`
			Scale     string `json:"scale"`
		} `json:"rank"`
	}
	require.NoError(t, json.Unmarshal([]byte(d.GetCriteriaJson()), &wire))
	assert.Equal(t, "later_round", wire.Rank.Criterion)
	assert.Equal(t, 2, wire.Rank.Col)
	assert.Equal(t, "4000000", wire.Rank.Scale, "the median of the rows the dry run read")
	assert.Contains(t, strings.Join(d.GetWarnings(), "\n"), "ordered by the greatest amount_usd")
}
