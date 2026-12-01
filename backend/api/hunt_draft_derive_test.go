package api

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
	"github.com/helixdb/helix-foundry/backend/findings"
)

// vcWorld is the VC sample's ontology as a draft is read against it.
func vcWorld(t *testing.T, goal string, values draftValues) draftWorld {
	t.Helper()
	schema, err := score.SampleSchema("../sample/vc.json")
	require.NoError(t, err)
	var sample struct {
		OntologyTOML string `json:"ontology_toml"`
		MappingsTOML string `json:"mappings_toml"`
	}
	raw, err := os.ReadFile("../sample/vc.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &sample))
	notes, err := draftNotesOf(sample.OntologyTOML, sample.MappingsTOML)
	require.NoError(t, err)
	return draftWorld{schema: schema, values: values, links: notes.Links, goal: goal}
}

func huntOf(t *testing.T, sketch string) draftAnswer {
	t.Helper()
	h, err := decodeDraft(json.RawMessage(sketch))
	require.NoError(t, err)
	return h
}

// plain is a query's path and conditions as a line.
func plain(q draftQuery) string {
	var b strings.Builder
	b.WriteString(q.Start.Type)
	for _, c := range q.Start.Where {
		fmt.Fprintf(&b, "[%s]", strings.TrimSpace(c.Prop+" "+c.Op+" "+string(c.Value)))
	}
	for _, st := range q.Steps {
		fmt.Fprintf(&b, " -%s %s-> %s", st.Via, st.Dir, st.To)
		for _, c := range st.Where {
			fmt.Fprintf(&b, "[%s]", strings.TrimSpace(c.Prop+" "+c.Op+" "+string(c.Value)))
		}
	}
	return b.String()
}

func lines(c draftCriterion) []string {
	var out []string
	for _, q := range c.Any {
		out = append(out, plain(q))
	}
	return out
}

func TestMatchesReadAsTheyWereWhereTheCompanyKeepsThem(t *testing.T) {
	w := vcWorld(t, "x", nil)
	h := huntOf(t, `{"subject":"Company","match":[
	  {"name":"sector","any":[{"start":{"type":"Company","where":[{"prop":"sector","op":"contains","value":"ools"}]},"steps":[]}]},
	  {"name":"region","any":[{"start":{"type":"Company","where":[{"prop":"region","op":"=","value":"EU"}]},"steps":[]},{"start":{"type":"Company","where":[{"prop":"region","op":"=","value":"EU"}]},"steps":[]}]},
	  {"name":"mixed","any":[{"start":{"type":"Company","where":[{"prop":"sector","op":"=","value":"fintech"},{"prop":"stage","op":"=","value":"seed"},{"prop":"region","op":"=","value":"US"}]},"steps":[]}]},
	  {"name":"empty","any":[{"start":{"type":"Company","where":[{"prop":"region","op":"is_null"}]},"steps":[]}]}],
	 "alternatives":[]}`)
	h.readTwins(w)
	assert.Equal(t, []string{`Company[sector contains "ools"]`}, lines(h.Match[0]), "what a company is is read as it is")
	assert.Equal(t, []string{
		`Company[region_at_first_seen = "EU"]`,
		`Company -deal_for in-> Deal[region_at_decision = "EU"]`,
	}, lines(h.Match[1]), "the place is read from where it was kept, and the same query twice is once")
	assert.Equal(t, []string{
		`Company[sector = "fintech"][stage_at_first_seen = "seed"][region_at_first_seen = "US"]`,
		`Company[sector = "fintech"] -deal_for in-> Deal[stage_at_decision = "seed"][region_at_decision = "US"]`,
	}, lines(h.Match[2]), "what a query tests of one record stays on one record")
	assert.Equal(t, []string{`Company[region is_null]`}, lines(h.Match[3]), "a test for no value stays as it is")
}

func TestAPropertyWithNoTwinOnTheSubjectIsReadAsItIs(t *testing.T) {
	w := vcWorld(t, "x", nil)
	// Deal keeps its sector as it was, but a company's own record keeps none, so a company with no deal would drop out
	h := huntOf(t, `{"subject":"Company","match":[{"name":"s","any":[{"start":{"type":"Company","where":[{"prop":"sector","op":"=","value":"devtools"}]},"steps":[]}]}],"alternatives":[]}`)
	h.readTwins(w)
	assert.Equal(t, []string{`Company[sector = "devtools"]`}, lines(h.Match[0]))
}

func TestSpellingsAndDeadBranches(t *testing.T) {
	values := draftValues{"Company": {
		"region": {Values: []string{"EU", "US", "UK"}, Complete: true},
		"sector": {Values: []string{"devtools", "Devtools", "DevTools"}, Complete: true},
		"stage":  {Values: []string{"seed"}, Complete: false},
	}}
	w := vcWorld(t, "x", values)
	h := huntOf(t, `{"subject":"Company","match":[
	  {"name":"region","any":[{"start":{"type":"Company","where":[{"prop":"region","op":"=","value":"eu"}]},"steps":[]},
	                          {"start":{"type":"Company","where":[{"prop":"region","op":"=","value":"Europe"}]},"steps":[]},
	                          {"start":{"type":"Company","where":[{"prop":"region","op":"!=","value":"Europe"}]},"steps":[]}]},
	  {"name":"sector","any":[{"start":{"type":"Company","where":[{"prop":"sector","op":"=","value":"DEVTOOLS"}]},"steps":[]}]},
	  {"name":"stage","any":[{"start":{"type":"Company","where":[{"prop":"stage","op":"=","value":"Seed"}]},"steps":[]}]},
	  {"name":"nowhere","any":[{"start":{"type":"Company","where":[{"prop":"region","op":"=","value":"Mars"}]},"steps":[]}]}],
	 "alternatives":[]}`)
	h.fixSpellings(w)
	h.dropDeadBranches(w)
	assert.Equal(t, []string{`Company[region = "EU"]`, `Company[region != "Europe"]`}, lines(h.Match[0]), "capitals fixed to the one spelling held, a branch that can never match dropped, a != kept")
	assert.Equal(t, []string{`Company[sector = "DEVTOOLS"]`}, lines(h.Match[1]), "three spellings differ from it only in capitals: a choice the model makes")
	assert.Equal(t, []string{`Company[stage = "Seed"]`}, lines(h.Match[2]), "a set that is only the most common is not held to")
	assert.Equal(t, []string{`Company[region = "Mars"]`}, lines(h.Match[3]), "a criterion with no branch left stays whole, for the grounding to refuse with what the data holds")
}

func TestPeriodsOfTheWords(t *testing.T) {
	days := func(goal string) []int {
		var out []int
		for _, p := range goalPeriods(goal) {
			out = append(out, p.days)
		}
		return out
	}
	assert.Equal(t, []int{180}, days("we never spoke to in the last six months"))
	assert.Equal(t, []int{365}, days("not met in the past year"))
	assert.Equal(t, []int{90}, days("nobody replied within 90 days"))
	assert.Equal(t, []int{14}, days("no contact in the last 2 weeks"))
	assert.Equal(t, []int{180, 180}, days("six months ago, and in six months"), "an ago and an in are a period each")
	assert.Equal(t, []int{180}, days("no contact from us for half a year"))
	assert.Equal(t, []int{180}, days("silent in the last half-year"))
	assert.Equal(t, []int{180}, days("nobody has been in touch in the past half year"))
	assert.Equal(t, []int{90}, days("no reply in the last quarter"))
	assert.Equal(t, []int{14}, days("untouched for a fortnight"))
	assert.Empty(t, days("a quarter of our companies, and half a year of runway"), "a span is a period when it is in, for, within or the last of something")
	assert.Equal(t, []int{180, 365}, days("no contact for half a year and no deal in the past year"))
	assert.Empty(t, days("never decided on"))
	assert.Empty(t, days("companies founded in 2024 with 5 months of runway left in the account"))
}

func absence(name, said string, conds ...string) string {
	return fmt.Sprintf(`{"name":%q,"said":%q,"any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"deal_for","dir":"in","to":"Deal","where":[%s]}]}]}`, name, said, strings.Join(conds, ","))
}

func windowed(goal string, absences ...string) (draftAnswer, error) {
	h, err := decodeDraft(json.RawMessage(`{"subject":"Company","match":[{"name":"m","any":[{"start":{"type":"Company","where":[]},"steps":[]}]}],
	 "alternatives":[{"name":"a","anchor":{"known":{"name":"k","any":[{"start":{"type":"Company","where":[]},"steps":[],"date":{"at":0,"prop":"created_at"}}]}},
	 "absent":[` + strings.Join(absences, ",") + `]}]}`))
	return h, err
}

func TestAPeriodBoundsTheActItFollows(t *testing.T) {
	const goal = "Companies that we never decided on or spoke to in the last six months"
	decided := `{"prop":"decided_on","op":"not_null"}`
	spoke := `{"prop":"last_interaction_on","op":"not_null"}`
	mine := `{"prop":"decided_on","op":">=","value":"today-180d"}`
	got := func(t *testing.T, h draftAnswer) []string {
		t.Helper()
		return append(lines(h.Alternatives[0].Absent[0]), lines(h.Alternatives[0].Absent[1])...)
	}
	w := vcWorld(t, goal, nil)

	t.Run("an act with no period of its own means ever, and the one the period follows is bounded", func(t *testing.T) {
		h, err := windowed(goal, absence("no_decision", "never decided on", decided), absence("no_contact", "spoke to in the last six months", spoke))
		require.NoError(t, err)
		require.NoError(t, h.bindPeriods(w))
		assert.Equal(t, []string{
			`Company -deal_for in-> Deal[decided_on not_null]`,
			`Company -deal_for in-> Deal[last_interaction_on >= "today-180d"]`,
		}, got(t, h))
	})
	t.Run("a window the model wrote on the unbounded act is taken back to ever", func(t *testing.T) {
		h, err := windowed(goal, absence("no_decision", "never decided on", mine), absence("no_contact", "spoke to in the last six months", spoke))
		require.NoError(t, err)
		require.NoError(t, h.bindPeriods(w))
		assert.Contains(t, got(t, h)[0], "decided_on not_null]")
	})
	t.Run("and a period given to no act of the model's is given to the one it follows", func(t *testing.T) {
		h, err := windowed(goal, absence("no_decision", "never decided on", decided), absence("no_contact", "spoke to", spoke))
		require.NoError(t, err)
		require.NoError(t, h.bindPeriods(w))
		assert.Contains(t, got(t, h)[1], `>= "today-180d"`, "the period follows the second act's words: the nearest before it")
	})
	t.Run("a period before every act goes to the first after it", func(t *testing.T) {
		const g = "In the last six months nobody spoke to us and we never decided on them"
		h, err := windowed(g, absence("no_contact", "nobody spoke to us", spoke), absence("no_decision", "never decided on", decided))
		require.NoError(t, err)
		require.NoError(t, h.bindPeriods(vcWorld(t, g, nil)))
		assert.Contains(t, got(t, h)[0], `>= "today-180d"`)
		assert.Contains(t, got(t, h)[1], "not_null")
	})
	t.Run("an absence that tests a date quotes the goal, once, in its own words", func(t *testing.T) {
		for name, absences := range map[string][]string{
			"no words":       {absence("no_decision", "", decided), absence("no_contact", "spoke to in the last six months", spoke)},
			"not the goal's": {absence("no_decision", "never made a decision", decided), absence("no_contact", "spoke to in the last six months", spoke)},
			"the same words": {absence("no_decision", "never decided on or spoke to", decided), absence("no_contact", "spoke to in the last six months", spoke)},
		} {
			h, err := windowed(goal, absences...)
			require.NoError(t, err, name)
			assert.Error(t, h.bindPeriods(w), name)
		}
	})
	t.Run("two periods of one act's words are not one period", func(t *testing.T) {
		const g = "Never spoke to in the last six months or in the past year"
		h, err := windowed(g, absence("no_contact", g, spoke))
		require.NoError(t, err)
		err = h.bindPeriods(vcWorld(t, g, nil))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "two periods")
	})
	t.Run("an absence that tests no date needs no words", func(t *testing.T) {
		h, err := windowed(goal, absence("not_invested", "", `{"prop":"status","op":"=","value":"invested"}`))
		require.NoError(t, err)
		require.NoError(t, h.bindPeriods(w))
	})
}

func TestTheHuntHoldsTheNumbersAndPeriodsOfTheWords(t *testing.T) {
	const goal = "Companies that raised 5 million or more, not met in the last six months"
	hasRound := func(n string) string {
		return `{"name":"round","any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"raised","dir":"out","to":"FundingRound","where":[{"prop":"amount","op":">=","value":` + n + `}]}],"date":{"at":1,"prop":"announced_on"}}]}`
	}
	met := func(days string) string {
		return `{"name":"met","said":"not met in the last six months","any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"deal_for","dir":"in","to":"Deal","where":[{"prop":"last_interaction_on","op":">=","value":"today-` + days + `d"}]}]}]}`
	}
	build := func(round, absent string) draftAnswer {
		return huntOf(t, `{"subject":"Company","match":[{"name":"m","any":[{"start":{"type":"Company","where":[]},"steps":[]}]}],
		 "alternatives":[{"name":"a","anchor":{"known":{"name":"k","any":[{"start":{"type":"Company","where":[]},"steps":[],"date":{"at":0,"prop":"created_at"}}]}},"absent":[`+absent+`],"success":`+round+`}]}`)
	}
	w := vcWorld(t, goal, nil)
	good := build(hasRound("5000000"), met("180"))
	require.NoError(t, good.derive(w))

	for name, c := range map[string]struct {
		h    draftAnswer
		want string
	}{
		"a sum the goal doesn't carry": {build(hasRound("4000000"), met("180")), "4000000, which is no number of the goal"},
		"a sum the hunt leaves out":    {build(`{"name":"round","any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"raised","dir":"out","to":"FundingRound","where":[]}],"date":{"at":1,"prop":"announced_on"}}]}`, met("180")), "names 5000000 but no condition"},
	} {
		t.Run(name, func(t *testing.T) {
			err := c.h.derive(w)
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
		})
	}
	t.Run("a period the hunt leaves out", func(t *testing.T) {
		h := build(hasRound("5000000"), `{"name":"met","said":"not met","any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"deal_for","dir":"in","to":"Deal","where":[{"prop":"status","op":"=","value":"met"}]}]}]}`)
		err := h.derive(w)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "in the last six months")
	})
	t.Run("a window the model writes elsewhere is held to the goal's periods", func(t *testing.T) {
		withWindow := func(days string) draftAnswer {
			return huntOf(t, `{"subject":"Company","match":[{"name":"m","any":[{"start":{"type":"Company","where":[]},"steps":[]}]}],
			 "alternatives":[{"name":"a","anchor":{"decided":{"name":"k","any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"deal_for","dir":"in","to":"Deal","where":[{"prop":"status_since","op":">=","value":"today-`+days+`d"}]}],"date":{"at":1,"prop":"status_since"}}]}},"absent":[],"success":`+hasRound("5000000")+`}]}`)
		}
		h := withWindow("182")
		require.NoError(t, h.derive(vcWorld(t, "Passed on in the last six months, then raised 5 million", nil)), "within a few days of the period")
		h = withWindow("90")
		require.Error(t, h.derive(vcWorld(t, "Passed on in the last six months, then raised 5 million", nil)))
	})
}

func TestAFragmentFindsEverySpellingTheDataHolds(t *testing.T) {
	values := draftValues{"Company": {"sector": {Values: []string{"infrastructure", "Infra", "infra", "fintech"}, Complete: true}}}
	w := vcWorld(t, "x", values)
	h := huntOf(t, `{"subject":"Company","match":[
	  {"name":"a","any":[{"start":{"type":"Company","where":[{"prop":"sector","op":"contains","value":"infra"}]},"steps":[]}]},
	  {"name":"b","any":[{"start":{"type":"Company","where":[{"prop":"sector","op":"=","value":"Fintech"}]},"steps":[]}]},
	  {"name":"c","any":[{"start":{"type":"Company","where":[{"prop":"sector","op":"=","value":"infra"}]},"steps":[]},
	                     {"start":{"type":"Company","where":[{"prop":"sector","op":"=","value":"x"}]},"steps":[]},
	                     {"start":{"type":"Company","where":[{"prop":"sector","op":"=","value":"y"}]},"steps":[]},
	                     {"start":{"type":"Company","where":[{"prop":"sector","op":"=","value":"z"}]},"steps":[]}]}],
	 "alternatives":[]}`)
	h.expandSpellings(w)
	assert.Equal(t, []string{`Company[sector contains "infra"]`, `Company[sector = "Infra"]`}, lines(h.Match[0]), "the spelling that differs in capitals is a branch of its own")
	assert.Equal(t, []string{`Company[sector = "Fintech"]`, `Company[sector = "fintech"]`}, lines(h.Match[1]))
	assert.Len(t, h.Match[2].Any, 4, "a criterion that can't take more branches is left as it was")
}

func TestAPropertyWrittenOnItsTwinIsReadFromTheOthersToo(t *testing.T) {
	w := vcWorld(t, "x", nil)
	h := huntOf(t, `{"subject":"Company","match":[{"name":"r","any":[{"start":{"type":"Company","where":[{"prop":"region_at_first_seen","op":"=","value":"EU"}]},"steps":[]}]}],"alternatives":[]}`)
	h.readTwins(w)
	assert.Equal(t, []string{`Company[region_at_first_seen = "EU"]`, `Company -deal_for in-> Deal[region_at_decision = "EU"]`}, lines(h.Match[0]))
}

func TestAnEmptyCriterionIsWarnedOfNotRefused(t *testing.T) {
	c, err := findings.ParseCriteria([]byte(huntCriteria("Company", "devtools")))
	require.NoError(t, err)
	warned := emptyWarnings(c, []huntCount{{name: "thesis", count: 3}, {name: "passed_deal", count: 2}, {name: "later_round"}})
	assert.Equal(t, []string{`criterion "later_round" finds no record in the data yet`}, warned)
	assert.Empty(t, emptyWarnings(c, []huntCount{{name: "later_round", unfilled: true}}), "an unfilled read says nothing yet")
	assert.Empty(t, emptyWarnings(c, []huntCount{{name: "later_round", unread: true}}), "a count that ran past the read budget is unknown, not empty")
	assert.Empty(t, emptyWarnings(c, []huntCount{{name: "thesis", count: 3}}))
}

func TestAStageAndAPlaceAreOneRecord(t *testing.T) {
	w := vcWorld(t, "x", nil)
	h := huntOf(t, `{"subject":"Company","match":[
	  {"name":"sector","any":[{"start":{"type":"Company","where":[{"prop":"sector","op":"contains","value":"ools"}]},"steps":[]}]},
	  {"name":"stage","any":[{"start":{"type":"Company","where":[{"prop":"stage","op":"=","value":"seed"}]},"steps":[]}]},
	  {"name":"region","any":[{"start":{"type":"Company","where":[{"prop":"region_at_first_seen","op":"=","value":"EU"}]},"steps":[]}]}],
	 "alternatives":[]}`)
	h.readTwins(w)
	require.Len(t, h.Match, 2)
	assert.Equal(t, "sector", h.Match[0].Name)
	assert.Equal(t, "stage", h.Match[1].Name)
	assert.Equal(t, []string{
		`Company[stage_at_first_seen = "seed"][region_at_first_seen = "EU"]`,
		`Company -deal_for in-> Deal[stage_at_decision = "seed"][region_at_decision = "EU"]`,
	}, lines(h.Match[1]), "the stage and the place the company had at once, first seen or at a deal")
}

func TestAFloorIsAskedInEachCurrencyTheDataHolds(t *testing.T) {
	values := draftValues{"FundingRound": {"amount_currency": {Values: []string{"EUR", "GBP", "USD"}, Complete: true}}}
	round := func(where string) string {
		return `{"name":"round","any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"raised","dir":"out","to":"FundingRound","where":[` + where + `]}],"date":{"at":1,"prop":"announced_on"}}]}`
	}
	build := func(where string) draftAnswer {
		return huntOf(t, `{"subject":"Company","match":[{"name":"m","any":[{"start":{"type":"Company","where":[]},"steps":[]}]}],"alternatives":[{"name":"a","anchor":{"known":{"name":"k","any":[{"start":{"type":"Company","where":[]},"steps":[],"date":{"at":0,"prop":"created_at"}}]}},"absent":[],"success":`+round(where)+`}]}`)
	}
	want := []string{
		`Company -raised out-> FundingRound[amount >= 5000000][amount_currency = "EUR"]`,
		`Company -raised out-> FundingRound[amount >= 5000000][amount_currency = "GBP"]`,
		`Company -raised out-> FundingRound[amount >= 5000000][amount_currency = "USD"]`,
	}
	for name, where := range map[string]string{
		"one currency":  `{"prop":"amount","op":">=","value":5000000},{"prop":"amount_currency","op":"=","value":"USD"}`,
		"no currency":   `{"prop":"amount","op":">=","value":5000000}`,
		"another order": `{"prop":"amount_currency","op":"=","value":"EUR"},{"prop":"amount","op":">","value":5000000}`,
	} {
		h := build(where)
		w := vcWorld(t, "raised 5 million", values)
		h.expandCurrencies(w)
		assert.Len(t, h.Alternatives[0].Success.Any, 3, name)
	}
	h := build(`{"prop":"amount","op":">=","value":5000000},{"prop":"amount_currency","op":"=","value":"USD"}`)
	h.expandCurrencies(vcWorld(t, "raised 5 million", values))
	assert.Equal(t, want, lines(*h.Alternatives[0].Success))

	h = build(`{"prop":"amount","op":">=","value":5000000},{"prop":"amount_currency","op":"=","value":"USD"}`)
	h.expandCurrencies(vcWorld(t, "raised $5 million", values))
	assert.Len(t, h.Alternatives[0].Success.Any, 1, "a currency the person named is the one asked")
}

func TestAListOfWhatACompanyTouchesIsNotWhatItIs(t *testing.T) {
	values := draftValues{"Company": {
		"sector":  {Values: []string{"infra", "Infrastructure", "fintech"}, Complete: true},
		"sectors": {Values: []string{"fintech; infra", "infra"}, Complete: true},
	}}
	w := vcWorld(t, "x", values)
	h := huntOf(t, `{"subject":"Company","match":[
	  {"name":"a","any":[{"start":{"type":"Company","where":[{"prop":"sector","op":"=","value":"infra"}]},"steps":[]},{"start":{"type":"Company","where":[{"prop":"sectors","op":"contains","value":"infra"}]},"steps":[]}]},
	  {"name":"b","any":[{"start":{"type":"Company","where":[{"prop":"sectors","op":"contains","value":"infra"}]},"steps":[]}]},
	  {"name":"c","any":[{"start":{"type":"Company","where":[{"prop":"sector","op":"=","value":"fintech"}]},"steps":[]},{"start":{"type":"Company","where":[{"prop":"sectors","op":"contains","value":"infra"}]},"steps":[]}]}],"alternatives":[]}`)
	h.dropListBranches(w)
	assert.Equal(t, []string{`Company[sector = "infra"]`}, lines(h.Match[0]))
	assert.Equal(t, []string{`Company[sectors contains "infra"]`}, lines(h.Match[1]), "the list alone is what the model chose")
	assert.Len(t, h.Match[2].Any, 2, "a branch that says another thing than the single-valued one stays")
}

func TestAFieldWrittenAsItsJSONWithTheHuntsOwnClosersIsRead(t *testing.T) {
	const query = `{"start":{"type":"Company","where":[]},"steps":[]}`
	for name, tc := range map[string]struct{ answer, tail string }{
		"a brace":                         {`{"subject":"Company","match":[{"name":"m","any":[` + query + `]}],"alternatives":"[]%s"}`, `}`},
		"spaces":                          {`{"subject":"Company","match":[{"name":"m","any":[` + query + `]}],"alternatives":"[]%s"}`, ` `},
		"a field of an alternative":       {`{"subject":"Company","match":[],"alternatives":[{"name":"a","absent":"[]%s"}]}`, `}`},
		"the closers of the whole answer": {`{"subject":"Company","match":[],"alternatives":[{"name":"a","absent":"[]%s"}]}`, `} ] }`},
	} {
		h, err := decodeDraft(json.RawMessage(strings.Replace(tc.answer, "%s", tc.tail, 1)))
		require.NoError(t, err, name)
		for _, a := range h.Alternatives {
			assert.Empty(t, a.Absent, name)
		}
		assert.Equal(t, strings.Contains(name, "alternative") || strings.Contains(name, "whole"), len(h.Alternatives) == 1, name)
	}
}

// What follows a string-written value is read only when it can add nothing to it: the closers the hunt has at that
// place, in order. Anything else is a malformed answer, for the repair, not a different hunt.
func TestAFieldWrittenAsJSONWithAnythingElseAfterItIsNotRead(t *testing.T) {
	const alt = `{"name":"a","absent":"[]%s"}`
	for name, answer := range map[string]string{
		"words":                             `{"subject":"Company","match":[],"alternatives":"[] and then some words"}`,
		"a bracket where the hunt has none": `{"subject":"Company","match":[],"alternatives":"[]]"}`,
		"a brace and a bracket at the top":  `{"subject":"Company","match":[],"alternatives":"[]}]"}`,
		"more braces than the hunt has":     `{"subject":"Company","match":[],"alternatives":"[]}}"}`,
		"a brace where a bracket closes":    `{"subject":"Company","match":[],"alternatives":[` + strings.Replace(alt, "%s", "]", 1) + `]}`,
		"another value after the first":     `{"subject":"Company","match":[],"alternatives":"[], [{\"name\":\"b\"}]"}`,
		"the rest of the hunt after it":     `{"subject":"Company","match":"[]}, \"alternatives\": []"}`,
	} {
		_, err := decodeDraft(json.RawMessage(answer))
		assert.Error(t, err, name)
	}
}

func TestAFieldWrittenAsBrokenJSONIsNamedForTheRepair(t *testing.T) {
	_, err := decodeDraft(json.RawMessage(`{"subject":"Company","match":[],"alternatives":"[{\"name\":\"a\"}}]"}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"alternatives" is written as a string of JSON that does not parse`)
	assert.Contains(t, err.Error(), "write the field itself")
	_, err = decodeDraft(json.RawMessage(`{"subject":"Company","match":[],"alternatives":"words"}`))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "does not parse", "text that is no JSON at all keeps the decoder's words")
}

func TestAFieldWrittenAsItsJSONIsRead(t *testing.T) {
	h, err := decodeDraft(json.RawMessage(`{"subject":"Company","match":"[{\"name\":\"m\",\"any\":[{\"start\":{\"type\":\"Company\",\"where\":[{\"prop\":\"sector\",\"op\":\">=\",\"value\":5000000}]},\"steps\":[]}]}]","alternatives":"[]"}`))
	require.NoError(t, err)
	require.Len(t, h.Match, 1)
	assert.Equal(t, `5000000`, string(h.Match[0].Any[0].Start.Where[0].Value), "a number keeps its digits")
	_, err = decodeDraft(json.RawMessage(`{"subject":"Company","match":"not json","alternatives":[]}`))
	assert.Error(t, err)
	_, err = decodeDraft(json.RawMessage(`{"subject":"Company","name":"[1]","match":[],"alternatives":[]}`))
	require.NoError(t, err, "only the grammar's structural fields are read this way")
}

func TestAHuntTooLongForTheRecordsIsAskedOfTheCompanyAlone(t *testing.T) {
	w := vcWorld(t, "x", nil)
	var anys []string
	for i := range 9 { // nine spellings of the place: eighteen queries once each deal is asked too
		anys = append(anys, fmt.Sprintf(`{"start":{"type":"Company","where":[{"prop":"region_at_first_seen","op":"=","value":"v%d"}]},"steps":[]}`, i))
	}
	h := huntOf(t, `{"subject":"Company","match":[{"name":"r","any":[`+strings.Join(anys, ",")+`]}],"alternatives":[]}`)
	h.readTwins(w)
	h.dropLinkedTwins(w)
	assert.Len(t, h.Match[0].Any, 9, "the company's own record only")
	require.Len(t, h.notes, 1)
	assert.Contains(t, h.notes[0], "own record only")

	h = huntOf(t, `{"subject":"Company","match":[{"name":"r","any":[`+anys[0]+`]}],"alternatives":[]}`)
	h.readTwins(w)
	h.dropLinkedTwins(w)
	assert.Len(t, h.Match[0].Any, 2)
	assert.Empty(t, h.notes)
}

func TestSpellingsTheDataLacksDoNotCrowdOutTheRecordsThatKeepAPlace(t *testing.T) {
	// four spellings of a place, of which the data holds one, beside the rest of a hunt: the three that are dropped
	// anyway are no reason to give up asking each deal
	goal := "US dev tools companies that sat in our CRM, that we never decided on and never spoke to in the last six months, that later raised 5 million or more"
	w := vcWorld(t, goal, draftValues{
		"Company": {
			"sector":               {Complete: true, Values: []string{"devtools", "Devtools", "Developer Tools", "dev tools"}},
			"region":               {Complete: true, Values: []string{"US", "EU"}},
			"region_at_first_seen": {Complete: true, Values: []string{"US", "EU"}},
		},
		"Deal":         {"region_at_decision": {Complete: true, Values: []string{"US", "EU"}}},
		"FundingRound": {"amount_currency": {Complete: true, Values: []string{"USD", "EUR", "GBP"}}},
	})
	spelled := func(prop, value string) string {
		return fmt.Sprintf(`{"start":{"type":"Company","where":[{"prop":%q,"op":"=","value":%q}]},"steps":[]}`, prop, value)
	}
	round := func(cur string) string {
		return `{"start":{"type":"Company","where":[]},"steps":[{"via":"raised","dir":"out","to":"FundingRound","where":[{"prop":"amount","op":">=","value":5000000},{"prop":"amount_currency","op":"=","value":"` + cur + `"}]}],"date":{"at":1,"prop":"announced_on"}}`
	}
	act := func(name, said, prop string) string {
		return `{"name":"` + name + `","said":"` + said + `","any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"deal_for","dir":"in","to":"Deal","where":[{"prop":"` + prop + `","op":"not_null"}]}]}]}`
	}
	sketch := `{"subject":"Company","identity":"domain","match":[
	 {"name":"region","any":[` + strings.Join([]string{spelled("region", "US"), spelled("region", "us"), spelled("region", "USA"), spelled("region", "United States")}, ",") + `]},
	 {"name":"sector","any":[` + strings.Join([]string{spelled("sector", "devtools"), spelled("sector", "Devtools"), spelled("sector", "Developer Tools"), spelled("sector", "dev tools")}, ",") + `]}],
	 "alternatives":[{"name":"missed","anchor":{"known":{"name":"in_crm","any":[{"start":{"type":"Company","where":[]},"steps":[],"date":{"at":0,"prop":"created_at"}}]}},
	  "absent":[` + act("no_decision", "decided on", "decided_on") + `,` + act("no_contact", "spoke to", "last_interaction_on") + `],
	  "success":{"name":"raised","any":[` + round("USD") + `,` + round("EUR") + `,` + round("GBP") + `]}}]}`
	got, err := parseDraft(w, json.RawMessage(sketch))
	require.NoError(t, err)
	var words []string
	for _, l := range got.criteria.Words(findings.PlainNames{}) {
		words = append(words, findings.SegmentsText(l.Segments))
	}
	assert.Contains(t, strings.Join(words, "\n"), "Deal whose region_at_decision is US", "each deal is asked the place too")
	assert.NotContains(t, strings.Join(got.warnings, "\n"), "own record only")
}

func TestACriterionOverItsBranchesIsAskedOfTheCompanyAlone(t *testing.T) {
	w := vcWorld(t, "x", nil)
	var anys []string
	for i := range 3 { // three spellings of the place: six queries once each deal is asked too, two over a criterion's four
		anys = append(anys, fmt.Sprintf(`{"start":{"type":"Company","where":[{"prop":"region_at_first_seen","op":"=","value":"v%d"}]},"steps":[]}`, i))
	}
	h := huntOf(t, `{"subject":"Company","match":[{"name":"r","any":[`+strings.Join(anys, ",")+`]}],"alternatives":[]}`)
	h.readTwins(w)
	require.Len(t, h.Match[0].Any, 6)
	h.dropLinkedTwins(w)
	assert.Len(t, h.Match[0].Any, 3, "the company's own record only, the person told")
	require.Len(t, h.notes, 1)
}

func TestTheRepairNamesEveryBrokenFieldInTheSameOrder(t *testing.T) {
	answer := json.RawMessage(`{"subject":"Company","match":"[{\"name\":}","alternatives":"[{\"name\":\"a\"}}]"}`)
	_, first := decodeDraft(answer)
	require.Error(t, first)
	assert.Regexp(t, `"alternatives" is written as a string of JSON that does not parse.*"match" is written as a string of JSON that does not parse`, first.Error(), "all of them, by field name")
	for range 30 {
		_, err := decodeDraft(answer)
		assert.Equal(t, first.Error(), err.Error(), "the same words every time")
	}
	_, err := decodeDraft(json.RawMessage(`{"subject":"Company","match":[],"alternatives":[{"name":"a","absent":"[{"}]}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"alternatives[0].absent" is written as a string of JSON that does not parse`, "a field of an alternative is named by its place")
}

func TestWordsThatBoundNoActNeedNotBeWordsOfTheGoal(t *testing.T) {
	const goal = "Companies that we passed on at seed, that later raised 5 million"
	w := vcWorld(t, goal, nil)
	taken := absence("taken_up", "taken up", `{"prop":"status","op":"=","value":"invested"}`)
	h, err := windowed(goal, taken)
	require.NoError(t, err)
	require.NoError(t, h.bindPeriods(w), "the opposite result is the hunt's own, not the goal's: its words are dropped")
	assert.Empty(t, h.Alternatives[0].Absent[0].Said)
	assert.Equal(t, []string{`Company -deal_for in-> Deal[status = "invested"]`}, lines(h.Alternatives[0].Absent[0]))

	heard := absence("no_contact", "spoke to", `{"prop":"last_interaction_on","op":"not_null"}`)
	h, err = windowed(goal, heard)
	require.NoError(t, err)
	err = h.bindPeriods(w)
	require.Error(t, err, "an act that is tested by when it happened is named by the goal's own words")
	assert.Contains(t, err.Error(), "are not words of the goal")
}

func TestAStepWrittenTheWrongWayRoundItsLinkIsTurned(t *testing.T) {
	w := vcWorld(t, "x", nil)
	h := huntOf(t, `{"subject":"Company","match":[{"name":"m","any":[
	  {"start":{"type":"Company","where":[]},"steps":[{"via":"deal_for","dir":"out","to":"Deal","where":[]}]},
	  {"start":{"type":"Deal","where":[]},"steps":[{"via":"deal_for","dir":"in","to":"Company","where":[]}]},
	  {"start":{"type":"Company","where":[]},"steps":[{"via":"deal_for","dir":"out","to":"FundingRound","where":[]}]}]}],"alternatives":[]}`)
	h.fixDirections(w)
	dirs := []string{}
	for _, q := range h.Match[0].Any {
		dirs = append(dirs, q.Steps[0].Dir)
	}
	assert.Equal(t, []string{"in", "out", "out"}, dirs, "the types settle the way; a link that does not join them is left as written")
}

func TestANameBesideTheHuntsFieldsIsNoPartOfIt(t *testing.T) {
	h, err := decodeDraft(json.RawMessage(`{"name":"a hunt","subject":"Company","match":[],"alternatives":[]}`))
	require.NoError(t, err)
	assert.Equal(t, "Company", h.Subject)
	_, err = decodeDraft(json.RawMessage(`{"name":{"a":1},"subject":"Company","match":[],"alternatives":[]}`))
	assert.Error(t, err, "only a name written as text")
	_, err = decodeDraft(json.RawMessage(`{"title":"a hunt","subject":"Company","match":[],"alternatives":[]}`))
	assert.Error(t, err, "any other field is still refused")
}
