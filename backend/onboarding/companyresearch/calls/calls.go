// Package calls makes company research's model calls: Research, Goal and
// Advice each pair a prompt of companyresearch with its tool, room and
// parser as one Call, which says the most it can cost (Worst) before it is
// made (Run). The API and the company-research command make the same ones, so
// what the command writes for a company is what the wizard would show.
//
// It holds no store, caller or budget: whoever runs a Call reserves its
// Worst and charges what Run says it cost.
package calls

import (
	"context"
	"encoding/json"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/onboarding/companyresearch"
)

const (
	// Max is the most model calls one answer makes: one, and one more for an
	// answer that doesn't read or a passing refusal.
	Max = 2
	// retryWait is the wait before a call after a passing refusal.
	retryWait = time.Second
	// charsPerToken estimates a prompt's tokens from its bytes, on the
	// generous side, for a call's worst case against a budget.
	charsPerToken = 3
)

// Call is one question to a model whose answer reads as a T.
type Call[T any] struct {
	binding llm.Binding
	request llm.Request
	parse   func(json.RawMessage) (T, error)
}

// Research asks b's model who the company at domain is and what its website,
// site, doesn't say.
func Research(b llm.Binding, domain string, site companyresearch.Site) Call[companyresearch.Research] {
	system, user := companyresearch.ResearchPrompt(domain, site)
	return Call[companyresearch.Research]{
		binding: b,
		request: request(b, system, user, companyresearch.ResearchMaxOutput, llm.Tool{Name: companyresearch.ResearchTool,
			Description: companyresearch.ResearchToolDescription, InputSchema: companyresearch.ResearchSchema}),
		parse: func(raw json.RawMessage) (companyresearch.Research, error) {
			return companyresearch.ParseResearch(raw, site)
		},
	}
}

// Goal asks b's model for the goal of the company's ontology: from r, the
// answers to its questions by their ids (companyresearch.Research.Answered)
// and the data chosen, "" for none yet.
func Goal(b llm.Binding, domain string, r companyresearch.Research, answers map[string]string, inventory string) Call[companyresearch.Goal] {
	system, user := companyresearch.GoalPrompt(domain, r, answers, inventory)
	return Call[companyresearch.Goal]{
		binding: b,
		request: request(b, system, user, companyresearch.GoalMaxOutput, llm.Tool{Name: companyresearch.GoalTool,
			Description: companyresearch.GoalToolDescription, InputSchema: companyresearch.GoalSchema}),
		parse: func(raw json.RawMessage) (companyresearch.Goal, error) {
			return companyresearch.ParseGoal(raw, r.SuggestedName)
		},
	}
}

// Advice asks b's model whether goal and the chosen data want a plan of
// subgraphs or one draft.
func Advice(b llm.Binding, goal, inventory string) Call[companyresearch.Advice] {
	system, user := companyresearch.AdvicePrompt(goal, inventory)
	return Call[companyresearch.Advice]{
		binding: b,
		request: request(b, system, user, companyresearch.AdviceMaxOutput, llm.Tool{Name: companyresearch.AdviceTool,
			Description: companyresearch.AdviceToolDescription, InputSchema: companyresearch.AdviceSchema}),
		parse: companyresearch.ParseAdvice,
	}
}

// Worst is the most Run can cost, in millionths of a US dollar: Max calls,
// each at the whole prompt and all the room its answer has.
func (c Call[T]) Worst() int64 {
	prompt := len(c.request.System)
	for _, m := range c.request.Messages {
		for _, block := range m.Content {
			if text, ok := block.(llm.Text); ok {
				prompt += len(text.Text)
			}
		}
	}
	for _, tool := range c.request.Tools {
		prompt += len(tool.InputSchema)
	}
	return Max * c.binding.Pricer.Micros(llm.Usage{In: int64(prompt/charsPerToken + 1), Out: int64(c.request.MaxOutput)})
}

// Run makes the call within ctx: the answer, what every try cost in
// millionths of a US dollar, and why there is no answer, "" when there is
// one (llm.CallTool's failures).
func (c Call[T]) Run(ctx context.Context) (out T, micros int64, failure string) {
	return llm.CallTool(ctx, c.binding, c.request, c.request.Tools[0].Name, Max, retryWait, c.parse)
}

// request asks b's model for tool's one call, its answer at most maxOutput
// tokens.
func request(b llm.Binding, system, user string, maxOutput int, tool llm.Tool) llm.Request {
	return llm.Request{System: system, MaxOutput: b.Room(maxOutput), Tools: []llm.Tool{tool},
		Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: user}}}}}
}
