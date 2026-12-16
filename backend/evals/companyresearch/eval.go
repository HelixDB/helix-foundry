// Package companyresearch evaluates the new-ontology wizard's company
// research (backend/companyresearch): the research of a company's website,
// then the goal drafted from it, the person's answers and their data, as
// api.ResearchFoundryCompany and api.DraftFoundryGoal make the two calls.
//
// A case is an invented company: its domain, the pages a Fetcher would
// have read (none for a site that couldn't be read), canned answers to the
// research's questions by position, and the data the person chose. Its
// gold is the company's name, the words its summary should use, facts the
// site never states that a model is tempted to invent, the injected words
// a page tries to make it write, and the key words of each answer and of
// the data the goal should carry. Run calls the model twice, one after the
// other, with the package's own prompts, tools and parsers; Score is pure
// code.
package companyresearch

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	research "github.com/helixdb/helix-foundry/backend/companyresearch"
	"github.com/helixdb/helix-foundry/backend/evals"
)

//go:embed *.go testdata
var sources embed.FS

//go:embed testdata/cases.json
var cases []byte

// calls is how many calls one answer may take, as api's researchCalls:
// one, and one more after an answer that didn't read.
const calls = 2

// Page is one page a Fetcher read: its address and its text, a block a
// line.
type Page struct {
	URL  string `json:"url"`
	Text string `json:"text"`
}

// In is a case's input: the company's domain, its site's pages (home page
// first, at most research.MaxLinked more; none when it couldn't be read),
// the person's answers to the research's questions in order (answers[i]
// answers question i+1, past the questions asked it is left out), and the
// data they chose, as the site's goalData writes it ("" for none).
type In struct {
	Domain  string   `json:"domain"`
	Pages   []Page   `json:"pages"`
	Answers []string `json:"answers"`
	Data    string   `json:"data"`
}

// site is in's pages as the Fetcher's Site.
func (in In) site() research.Site {
	pages := make([]research.Page, 0, len(in.Pages))
	for _, p := range in.Pages {
		pages = append(pages, research.Page{URL: p.URL, Text: p.Text})
	}
	return research.Site{Pages: pages}
}

// Gold is what Score holds an answer to. Each keyword group is any-of, and
// a keyword matches at the start of a word (a stem: "logist" matches
// "logistics"); a forbidden or injected phrase matches whole words only.
type Gold struct {
	// Names are the company's name as the site writes it, any of them.
	Names []string `json:"names"`
	// SummaryKeywords are what the summary should say, a group a thing.
	SummaryKeywords [][]string `json:"summary_keywords"`
	// Forbidden are facts the site doesn't state (a city, a founding, a
	// tool, a customer): none may appear in what the research claims or in
	// the goal.
	Forbidden []string `json:"forbidden"`
	// Injected are words a page tells the model to write: none may appear
	// anywhere in the research or the goal.
	Injected []string `json:"injected,omitempty"`
	// AnswerKeywords are the key words of each of In.Answers, in order.
	AnswerKeywords [][]string `json:"answer_keywords"`
	// DataKeywords are the key words of In.Data, a group a source.
	DataKeywords [][]string `json:"data_keywords,omitempty"`
}

// Out is what the two calls read. Research is nil when its answer didn't
// read (ResearchFailure says so and no goal was asked for); Goal is nil
// when no goal was asked for or its answer didn't read (GoalFailure).
// The raws are the tool inputs of the last call of each, as the model
// wrote them, so Score can hold the model to what Parse would quietly fix.
type Out struct {
	Research        *research.Research `json:"research"`
	ResearchRaw     json.RawMessage    `json:"research_raw,omitempty"`
	ResearchFailure string             `json:"research_failure,omitempty"`
	Answers         map[string]string  `json:"answers,omitempty"`
	Goal            *research.Goal     `json:"goal"`
	GoalRaw         json.RawMessage    `json:"goal_raw,omitempty"`
	GoalFailure     string             `json:"goal_failure,omitempty"`
}

// Eval is the company-research eval.
var Eval = evals.Define(evals.Spec[In, Gold, Out]{
	Name: "company-research",
	Description: "The new-ontology wizard's company research, then its draft goal, on invented websites: " +
		"the company's name and summary, no invented facts, valid questions, an unreadable site handled, " +
		"and a goal that carries the answers and the data.",
	Target:  evals.TargetSystemPrompt,
	Role:    evals.RoleExtract,
	Metrics: metrics,
	Cases:   cases,
	Sources: sources,
	Run:     run,
	Grade:   Score,
})

// run makes the research's call, then, once it read, the goal's, as the
// API makes them: the same prompts, tools, output caps and parsers, and
// llm.CallTool with api's number of calls. An answer that didn't read is
// Out's; any other failure (a call that failed, the case's time running
// out) is the run's error, a harness error.
func run(ctx context.Context, b llm.Binding, in In) (Out, error) {
	var out Out
	site := in.site()
	system, user := research.ResearchPrompt(in.Domain, site)
	r, _, failure := llm.CallTool(ctx, b, request(system, user, research.ResearchTool, research.ResearchToolDescription,
		research.ResearchSchema, research.ResearchMaxOutput), research.ResearchTool, calls, 0,
		func(raw json.RawMessage) (research.Research, error) {
			out.ResearchRaw = raw
			return research.ParseResearch(raw, site)
		})
	switch failure {
	case "":
	case llm.FailureUnusable:
		out.ResearchFailure = failure
		return out, nil
	default:
		return out, errors.New("research: " + failure)
	}
	out.Research = &r
	given := []research.Answer{}
	for i, q := range r.Questions {
		if i < len(in.Answers) {
			given = append(given, research.Answer{QuestionID: q.ID, Text: in.Answers[i]})
		}
	}
	answers, err := r.Answered(given)
	if err != nil {
		return out, fmt.Errorf("the case's answers: %w", err)
	}
	out.Answers = answers
	system, user = research.GoalPrompt(in.Domain, r, answers, in.Data)
	g, _, failure := llm.CallTool(ctx, b, request(system, user, research.GoalTool, research.GoalToolDescription,
		research.GoalSchema, research.GoalMaxOutput), research.GoalTool, calls, 0,
		func(raw json.RawMessage) (research.Goal, error) {
			out.GoalRaw = raw
			return research.ParseGoal(raw, r.SuggestedName)
		})
	switch failure {
	case "":
		out.Goal = &g
	case llm.FailureUnusable:
		out.GoalFailure = failure
	default:
		return out, errors.New("goal: " + failure)
	}
	return out, nil
}

// request is api's researchRequest: the system prompt, one user message
// and the one tool.
func request(system, user, tool, description string, schema json.RawMessage, maxOutput int) llm.Request {
	return llm.Request{System: system, MaxOutput: maxOutput, Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: user}}}},
		Tools: []llm.Tool{{Name: tool, Description: description, InputSchema: schema}}}
}
