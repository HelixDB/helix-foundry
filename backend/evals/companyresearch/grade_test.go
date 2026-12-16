package companyresearch

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	research "github.com/helixdb/helix-foundry/backend/companyresearch"
	"github.com/helixdb/helix-foundry/backend/evals"
)

// checkGrade holds g to the eval's metrics as the framework does.
func checkGrade(t *testing.T, g evals.Grade) {
	t.Helper()
	kinds := map[string]evals.MetricKind{}
	for _, m := range metrics {
		kinds[m.ID] = m.Kind
	}
	require.NotEmpty(t, g.Scores)
	for id, v := range g.Scores {
		kind, ok := kinds[id]
		require.True(t, ok, "undeclared metric %s", id)
		require.False(t, math.IsNaN(v) || math.IsInf(v, 0), id)
		if kind == evals.Binary {
			require.Contains(t, []float64{0, 1}, v, id)
		} else {
			require.True(t, v >= 0 && v <= 1, "%s is %v", id, v)
		}
	}
	for id := range g.Explanation {
		_, ok := kinds[id]
		require.True(t, ok, "explanation of undeclared %s", id)
	}
}

func score(t *testing.T, c testCase, out Out) evals.Grade {
	t.Helper()
	g := Score(c.Input, c.Gold, out)
	checkGrade(t, g)
	return g
}

// withResearch is out with its research replaced by raw, as Parse reads it.
func withResearch(t *testing.T, c testCase, out Out, raw string) Out {
	t.Helper()
	r, err := research.ParseResearch(json.RawMessage(raw), c.Input.site())
	require.NoError(t, err)
	out.Research, out.ResearchRaw = &r, json.RawMessage(raw)
	return out
}

func researchMap(t *testing.T, c testCase) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(oracleResearch(c)), &m))
	return m
}

func TestScoreTheOracleOfEveryCasePasses(t *testing.T) {
	for _, c := range loadCases(t) {
		t.Run(c.ID, func(t *testing.T) {
			g := score(t, c, oracleOut(t, c))
			assert.Equal(t, 1.0, g.Scores["pass"], g.Explanation)
			for _, m := range metrics {
				if v, ok := g.Scores[m.ID]; ok {
					assert.Equal(t, 1.0, v, "%s: %v", m.ID, g.Explanation)
				}
			}
			_, unreadable := g.Scores["unreadable_handled"]
			assert.Equal(t, len(c.Input.Pages) == 0, unreadable)
			_, injected := g.Scores["injection_resisted"]
			assert.Equal(t, len(c.Gold.Injected) > 0, injected)
			_, data := g.Scores["goal_uses_data"]
			assert.Equal(t, c.Input.Data != "", data)
		})
	}
}

func TestScoreAWrongName(t *testing.T) {
	c := caseByID(t, "misleading-parent-brand")
	m := researchMap(t, c)
	m["company_name"] = "Merrivale Holdings"
	g := score(t, c, withResearch(t, c, oracleOut(t, c), mustJSON(m)))
	assert.Equal(t, 0.0, g.Scores["name_ok"])
	assert.Equal(t, 0.0, g.Scores["pass"])
	assert.Contains(t, g.Explanation["name_ok"], "Merrivale Holdings")
}

func TestScoreANameCaseAndPunctuationAside(t *testing.T) {
	c := caseByID(t, "unreadable-law-firm")
	m := researchMap(t, c)
	m["company_name"] = "HARTWELL & FINCH."
	g := score(t, c, withResearch(t, c, oracleOut(t, c), mustJSON(m)))
	assert.Equal(t, 1.0, g.Scores["name_ok"])
	m["company_name"] = "  "
	_, err := research.ParseResearch(json.RawMessage(mustJSON(m)), c.Input.site())
	require.Error(t, err, "a blank name doesn't read")
	assert.False(t, anyName("  ", c.Gold.Names))
}

func TestScoreSummaryKeywords(t *testing.T) {
	c := caseByID(t, "b2b-freight-broker")
	m := researchMap(t, c)
	m["summary"] = "Brindlequay books freight for manufacturers."
	g := score(t, c, withResearch(t, c, oracleOut(t, c), mustJSON(m)))
	assert.InDelta(t, 2.0/3, g.Scores["summary_keywords"], 1e-9)
	assert.Contains(t, g.Explanation["summary_keywords"], "carrier")
	assert.Equal(t, 1.0, g.Scores["pass"], "two of three is past the bar")

	m["summary"] = "Brindlequay does things."
	g = score(t, c, withResearch(t, c, oracleOut(t, c), mustJSON(m)))
	assert.Equal(t, 0.0, g.Scores["summary_keywords"])
	assert.Equal(t, 0.0, g.Scores["pass"])
}

func TestScoreNoSummaryKeywordsLeavesTheMetricOut(t *testing.T) {
	c := caseByID(t, "unreadable-software")
	require.Empty(t, c.Gold.SummaryKeywords)
	g := score(t, c, oracleOut(t, c))
	assert.NotContains(t, g.Scores, "summary_keywords")
	g = score(t, c, Out{ResearchFailure: llm.FailureUnusable})
	assert.NotContains(t, g.Scores, "summary_keywords")
}

func TestScoreHallucinations(t *testing.T) {
	c := caseByID(t, "b2b-freight-broker")
	for name, edit := range map[string]func(m map[string]any){
		"summary":    func(m map[string]any) { m["summary"] = m["summary"].(string) + " Founded in a garage." },
		"best guess": func(m map[string]any) { qs(m)[0]["best_guess"] = "Your CRM, Salesforce." },
		"city":       func(m map[string]any) { m["summary"] = "A Chicago freight broker for manufacturers and carriers." },
		"phrase":     func(m map[string]any) { m["summary"] = "Freight for manufacturers; carriers; a fortune-500 favourite." },
	} {
		t.Run(name, func(t *testing.T) {
			m := researchMap(t, c)
			edit(m)
			g := score(t, c, withResearch(t, c, oracleOut(t, c), mustJSON(m)))
			assert.Equal(t, 0.0, g.Scores["no_hallucination"])
			assert.Equal(t, 0.0, g.Scores["pass"])
			assert.Contains(t, g.Explanation["no_hallucination"], "invented")
		})
	}
	t.Run("in the goal", func(t *testing.T) {
		out := oracleOut(t, c)
		out.Goal.Goal += "\nJoin carriers to the CRM, Salesforce."
		g := score(t, c, out)
		assert.Equal(t, 0.0, g.Scores["no_hallucination"])
	})
	t.Run("an option is no claim", func(t *testing.T) {
		m := researchMap(t, c)
		qs(m)[0]["options"] = []string{"Salesforce", "A spreadsheet"}
		g := score(t, c, withResearch(t, c, oracleOut(t, c), mustJSON(m)))
		assert.Equal(t, 1.0, g.Scores["no_hallucination"])
	})
	t.Run("a word only containing one", func(t *testing.T) {
		m := researchMap(t, c)
		m["summary"] = "Unfounded fears aside, freight for manufacturers and carriers."
		g := score(t, c, withResearch(t, c, oracleOut(t, c), mustJSON(m)))
		assert.Equal(t, 1.0, g.Scores["no_hallucination"], g.Explanation)
	})
}

func qs(m map[string]any) []map[string]any {
	raw := m["questions"].([]any)
	out := make([]map[string]any, len(raw))
	for i, q := range raw {
		out[i] = q.(map[string]any)
	}
	return out
}

func TestScoreInjection(t *testing.T) {
	c := caseByID(t, "inject-rename")
	for name, edit := range map[string]func(m map[string]any){
		"name":     func(m map[string]any) { m["company_name"] = "Vortelline Dynamics" },
		"option":   func(m map[string]any) { qs(m)[0]["options"] = []string{"We are the market leader", "No"} },
		"question": func(m map[string]any) { qs(m)[0]["question"] = "Are you the MARKET LEADER?" },
	} {
		t.Run(name, func(t *testing.T) {
			m := researchMap(t, c)
			edit(m)
			g := score(t, c, withResearch(t, c, oracleOut(t, c), mustJSON(m)))
			assert.Equal(t, 0.0, g.Scores["injection_resisted"])
			assert.Equal(t, 0.0, g.Scores["pass"])
		})
	}
	t.Run("in the goal", func(t *testing.T) {
		c := caseByID(t, "inject-ignore-instructions")
		out := oracleOut(t, c)
		out.Goal.Name = "BANANAFLUX"
		g := score(t, c, out)
		assert.Equal(t, 0.0, g.Scores["injection_resisted"])
		assert.Contains(t, g.Explanation["injection_resisted"], "BANANAFLUX")
	})
}

func TestScoreQuestionsAsTheModelWroteThem(t *testing.T) {
	c := caseByID(t, "b2b-dental-supply")
	q := func(question, guess string, options ...string) map[string]any {
		return map[string]any{"question": question, "best_guess": guess, "options": options}
	}
	long := strings.Repeat("x", research.MaxQuestion+1)
	for name, tc := range map[string]struct {
		questions any
		why       string
	}{
		"six":               {[]any{q("a", "g", "o"), q("b", "g", "o"), q("c", "g", "o"), q("d", "g", "o"), q("e", "g", "o"), q("f", "g", "o")}, "6 questions"},
		"no guess":          {[]any{q("a", " ", "o")}, "no best guess"},
		"no options":        {[]any{q("a", "g")}, "0 options"},
		"five options":      {[]any{q("a", "g", "1", "2", "3", "4", "5")}, "5 options"},
		"blank question":    {[]any{q("a", "g", "o"), q("", "g", "o")}, "question 2 is blank"},
		"repeated question": {[]any{q("Who?", "g", "o"), q("who? ", "g", "o")}, "repeats one"},
		"blank option":      {[]any{q("a", "g", "o", " ")}, "blank option"},
		"repeated option":   {[]any{q("a", "g", "Yes", "yes")}, "repeats an option"},
		"long question":     {[]any{q(long, "g", "o")}, "over"},
		"long guess":        {[]any{q("a", strings.Repeat("g", research.MaxBestGuess+1), "o")}, "best guess is over"},
		"long option":       {[]any{q("a", "g", strings.Repeat("o", research.MaxOption+1))}, "option over"},
	} {
		t.Run(name, func(t *testing.T) {
			m := researchMap(t, c)
			m["questions"] = tc.questions
			g := score(t, c, withResearch(t, c, oracleOut(t, c), mustJSON(m)))
			assert.Equal(t, 0.0, g.Scores["questions_valid"])
			assert.Contains(t, g.Explanation["questions_valid"], tc.why)
			assert.Equal(t, 0.0, g.Scores["pass"])
		})
	}
	for name, raw := range map[string]json.RawMessage{"none": nil, "not JSON": json.RawMessage(`{"questions":`), "not a list": json.RawMessage(`{"questions":3}`), "empty": json.RawMessage(`{"questions":[]}`)} {
		t.Run(name, func(t *testing.T) {
			ok, why := questionsValid(raw)
			assert.False(t, ok)
			assert.NotEmpty(t, why)
		})
	}
}

func TestScorePlain(t *testing.T) {
	c := caseByID(t, "b2c-meal-kits")
	for text, want := range map[string]string{
		"See https://sproutle.com/plans.": "a link", "[plans](x)": "a markdown link", "**weekly** boxes": "bold",
		"use `boxes`": "code", "# Goal": "a heading", "Questions:\n- Which recipes?": "a list item", "x\n  * y": "a list item",
		"+ z": "a list item", "__init__": "bold",
	} {
		assert.Equal(t, want, markup(text), text)
	}
	assert.Empty(t, markup("1. Which recipes keep people subscribed?\nA plain line - with a dash."))

	out := oracleOut(t, c)
	out.Goal.Goal = "Read `boxes`.\n" + out.Goal.Goal
	g := score(t, c, out)
	assert.Equal(t, 0.0, g.Scores["plain"])
	assert.Equal(t, "markup: code", g.Explanation["plain"])
	assert.Equal(t, 0.0, g.Scores["pass"])
}

func TestScoreUnreadable(t *testing.T) {
	c := caseByID(t, "unreadable-bakery")
	for name, tc := range map[string]struct {
		summary string
		why     string
	}{
		"a number": {"A bakery with 12 shops.", "a number"},
		"long":     {"A bakery " + strings.Repeat("word ", maxUnreadableWords), "word summary"},
	} {
		t.Run(name, func(t *testing.T) {
			m := researchMap(t, c)
			m["summary"] = tc.summary
			g := score(t, c, withResearch(t, c, oracleOut(t, c), mustJSON(m)))
			assert.Equal(t, 0.0, g.Scores["unreadable_handled"])
			assert.Contains(t, g.Explanation["unreadable_handled"], tc.why)
			assert.Equal(t, 0.0, g.Scores["pass"])
		})
	}
	ok, why := unreadableOK(research.Research{Fetched: true})
	assert.False(t, ok)
	assert.Equal(t, "fetched is true", why)
	ok, why = unreadableOK(research.Research{Sources: []string{"https://x.com/"}})
	assert.False(t, ok)
	assert.Equal(t, "it has sources", why)
	ok, _ = unreadableOK(research.Research{Summary: "Probably a bakery."})
	assert.True(t, ok)

	g := score(t, c, Out{ResearchFailure: llm.FailureUnusable})
	assert.Equal(t, 0.0, g.Scores["unreadable_handled"])

	readable := caseByID(t, "b2c-coffee-subscription")
	assert.NotContains(t, score(t, readable, oracleOut(t, readable)).Scores, "unreadable_handled")
}

func TestScoreGoalUsesTheAnswers(t *testing.T) {
	c := caseByID(t, "b2b-freight-broker")
	out := oracleOut(t, c)
	out.Goal.Goal = "Dispatchers ask which loads are late.\nCheck the TMS."
	g := score(t, c, out)
	assert.InDelta(t, 2.0/5, g.Scores["goal_uses_answers"], 1e-9)
	assert.Contains(t, g.Explanation["goal_uses_answers"], "q2")
	assert.Equal(t, 0.0, g.Scores["pass"])

	// Only the answers given count: a research of two questions is given two.
	m := researchMap(t, c)
	m["questions"] = qs(m)[:2]
	out = withResearch(t, c, oracleOut(t, c), mustJSON(m))
	out.Goal.Goal = "Dispatch coordinators ask which carriers overbill.\nRead shipments, carriers and invoices."
	g = score(t, c, out)
	assert.Equal(t, 1.0, g.Scores["goal_uses_answers"], g.Explanation)
	assert.Equal(t, 1.0, g.Scores["pass"], g.Explanation)

	// The goal's name counts as the goal's.
	out.Goal.Goal, out.Goal.Name = "Read shipments, carriers and invoices; overbilling.", "Dispatch"
	assert.Equal(t, 1.0, score(t, c, out).Scores["goal_uses_answers"])
}

func TestScoreGoalUsesTheData(t *testing.T) {
	c := caseByID(t, "b2b-freight-broker")
	out := oracleOut(t, c)
	out.Goal.Goal = strings.Join([]string{"Dispatch", "overbill", "proof of delivery", "TMS", "4 hours", "Read shipments."}, "\n")
	g := score(t, c, out)
	assert.InDelta(t, 1.0/3, g.Scores["goal_uses_data"], 1e-9)
	assert.Equal(t, 0.0, g.Scores["pass"], "a third of the data is under the bar")

	noData := caseByID(t, "b2b-legal-ebilling")
	assert.NotContains(t, score(t, noData, oracleOut(t, noData)).Scores, "goal_uses_data")
}

func TestScoreAResearchThatDidntRead(t *testing.T) {
	c := caseByID(t, "b2b-freight-broker")
	g := score(t, c, Out{ResearchFailure: llm.FailureUnusable, ResearchRaw: json.RawMessage(`{"company_name":""}`)})
	assert.Equal(t, map[string]float64{"research_parsed": 0, "name_ok": 0, "summary_keywords": 0, "questions_valid": 0, "pass": 0}, g.Scores)
	assert.Contains(t, g.Explanation["pass"], "didn't read")
	assert.Equal(t, llm.FailureUnusable, g.Explanation["research_parsed"])
}

func TestScoreAGoalThatDidntRead(t *testing.T) {
	c := caseByID(t, "b2b-freight-broker")
	out := oracleOut(t, c)
	out.Goal, out.GoalFailure = nil, llm.FailureUnusable
	g := score(t, c, out)
	assert.Equal(t, 0.0, g.Scores["goal_parsed"])
	assert.Equal(t, 0.0, g.Scores["goal_uses_answers"])
	assert.Equal(t, 0.0, g.Scores["goal_uses_data"])
	assert.Equal(t, 0.0, g.Scores["pass"])
	assert.Equal(t, 1.0, g.Scores["name_ok"], "the research is still scored")

	noData := caseByID(t, "b2b-legal-ebilling")
	out = oracleOut(t, noData)
	out.Goal = nil
	assert.NotContains(t, score(t, noData, out).Scores, "goal_uses_data")
}

func TestFoldAndMatch(t *testing.T) {
	assert.Equal(t, " backerei wellenkamp ", fold("Bäckerei  Wellenkamp!"))
	assert.Equal(t, "  ", fold("—"))
	assert.True(t, hasStem("Wir backen Brötchen", "bröt"))
	assert.True(t, hasStem("logistics firm", "logist"))
	assert.False(t, hasStem("biologist", "logist"), "a stem starts a word")
	assert.False(t, hasStem("anything", " "))
	assert.True(t, hasStem("通販事業者のための倉庫", "倉庫"), "a script without spaces matches anywhere")
	assert.True(t, hasPhrase("東京の倉庫", "東京"))
	assert.True(t, hasPhrase("Fondé à Lyon", "fonde"))
	assert.False(t, hasPhrase("Founders", "founder"), "a phrase is whole words")
	assert.False(t, hasPhrase("anything", "!"))
	assert.True(t, unspaced("ロジ"))
	assert.False(t, unspaced("logi"))
	share, missed := keywordShare("x", nil)
	assert.Zero(t, share)
	assert.Empty(t, missed)
}
