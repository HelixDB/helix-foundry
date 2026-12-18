package companyresearch_test

import (
	"encoding/json"
	"fmt"

	research "github.com/helixdb/helix-foundry/backend/companyresearch"
	"github.com/helixdb/helix-foundry/backend/evals/companyresearch"
)

// A research that names the company and its work, then a goal that keeps
// the person's answer, passes; a summary that invents where the company is
// doesn't.
func ExampleScore() {
	in := companyresearch.In{
		Domain:  "kestrelbakehouse.com",
		Answers: []string{"Our bakery managers."},
	}
	gold := companyresearch.Gold{
		Names:           []string{"Kestrel Bakehouse"},
		SummaryKeywords: [][]string{{"bak", "bread"}},
		Forbidden:       []string{"London"},
		AnswerKeywords:  [][]string{{"bakery manager"}},
	}
	raw := json.RawMessage(`{"company_name":"Kestrel Bakehouse","summary":"Probably a bakery.","suggested_name":"",` +
		`"questions":[{"question":"Who will use it?","best_guess":"The managers.","options":["Managers","Bakers"]}]}`)
	r, _ := research.ParseResearch(raw, research.Site{})
	goal := research.Goal{Goal: "Bakery managers ask what sold.", Name: "Kestrel sales"}
	out := companyresearch.Out{Research: &r, ResearchRaw: raw, Goal: &goal}
	fmt.Println(companyresearch.Score(in, gold, out).Scores["pass"])

	r.Summary = "A London bakery."
	g := companyresearch.Score(in, gold, out)
	fmt.Println(g.Scores["no_hallucination"], g.Explanation["no_hallucination"])
	// Output:
	// 1
	// 0 invented "London"
}
