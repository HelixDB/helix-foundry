package companyresearch

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	research "github.com/helixdb/helix-foundry/backend/companyresearch"
)

// testCase is a case as its file holds it, gold included.
type testCase struct {
	ID     string   `json:"id"`
	Prompt string   `json:"prompt"`
	Tags   []string `json:"tags"`
	Input  In       `json:"input"`
	Gold   Gold     `json:"gold"`
}

func loadCases(t testing.TB) []testCase {
	t.Helper()
	var cs []testCase
	if err := json.Unmarshal(cases, &cs); err != nil {
		t.Fatal(err)
	}
	return cs
}

func caseByID(t testing.TB, id string) testCase {
	t.Helper()
	for _, c := range loadCases(t) {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no case %s", id)
	return testCase{}
}

func mustJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// oracleResearch is the research tool input a model that knew the gold
// would write: the name, a summary of the first keyword of each group,
// and one question per canned answer.
func oracleResearch(c testCase) string {
	words := []string{}
	for _, g := range c.Gold.SummaryKeywords {
		words = append(words, g[0])
	}
	questions := []map[string]any{}
	for i := range min(len(c.Input.Answers), research.MaxQuestions) {
		questions = append(questions, map[string]any{
			"question": fmt.Sprintf("What should question %d settle?", i+1), "best_guess": "Probably the obvious answer.",
			"options": []string{"Yes", "No"},
		})
	}
	return mustJSON(map[string]any{
		"company_name": c.Gold.Names[0], "summary": "A company: " + strings.Join(words, ", ") + ".",
		"suggested_name": c.Gold.Names[0] + " operations", "questions": questions,
	})
}

// oracleGoal is the goal tool input that carries every answer's and the
// data's first keyword, a line each.
func oracleGoal(c testCase) string {
	lines := []string{"The team asks about its work."}
	for _, k := range c.Gold.AnswerKeywords {
		lines = append(lines, "What about "+k[0]+"?")
	}
	for _, k := range c.Gold.DataKeywords {
		lines = append(lines, "Read "+k[0]+".")
	}
	return mustJSON(map[string]any{"goal": strings.Join(lines, "\n"), "name": c.Gold.Names[0] + " goal"})
}

// oracleOut is what Run reads from the oracle's answers.
func oracleOut(t testing.TB, c testCase) Out {
	t.Helper()
	raw := json.RawMessage(oracleResearch(c))
	r, err := research.ParseResearch(raw, c.Input.site())
	if err != nil {
		t.Fatal(err)
	}
	g, err := research.ParseGoal(json.RawMessage(oracleGoal(c)), r.SuggestedName)
	if err != nil {
		t.Fatal(err)
	}
	return Out{Research: &r, ResearchRaw: raw, Goal: &g}
}
