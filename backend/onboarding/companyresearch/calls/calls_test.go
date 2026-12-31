package calls_test

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/onboarding/companyresearch"
	"github.com/helixdb/helix-foundry/backend/onboarding/companyresearch/calls"
)

// model answers every request with input as its tool's, and keeps them.
type model struct {
	input    string
	requests []llm.Request
}

func (m *model) Stream(_ context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	m.requests = append(m.requests, r)
	return func(yield func(llm.Chunk, error) bool) {
		_ = yield(llm.ToolUse{ID: "t1", Name: r.Tools[0].Name, Input: json.RawMessage(m.input)}, nil) &&
			yield(llm.Usage{In: 1000, Out: 500}, nil) && yield(llm.Stop{Reason: llm.StopToolUse}, nil)
	}
}

var pricer = llm.Pricer{Input: 1000, Output: 2000}

// worst is Max calls at system, user and schema, each with room out.
func worst(system, user string, schema json.RawMessage, room int) int64 {
	return calls.Max * pricer.Micros(llm.Usage{In: int64((len(system)+len(user)+len(schema))/3 + 1), Out: int64(room)})
}

func TestResearch(t *testing.T) {
	site := companyresearch.Site{Pages: []companyresearch.Page{{URL: "https://acme.com/", Text: "Acme sells anvils."}}}
	m := &model{input: `{"company_name":"Acme","summary":"Anvils.","suggested_name":"Acme operations","questions":[{"question":"Who?","best_guess":"Sales","options":[]}]}`}
	call := calls.Research(llm.Binding{Model: m, Pricer: pricer}, "acme.com", site)
	system, user := companyresearch.ResearchPrompt("acme.com", site)
	assert.Equal(t, worst(system, user, companyresearch.ResearchSchema, companyresearch.ResearchMaxOutput), call.Worst())

	got, micros, failure := call.Run(t.Context())
	require.Empty(t, failure)
	assert.EqualValues(t, 2000, micros)
	assert.Equal(t, []string{"https://acme.com/"}, got.Sources, "read against the site it was asked of")
	require.Len(t, m.requests, 1)
	assert.Equal(t, system, m.requests[0].System)
	assert.Equal(t, companyresearch.ResearchTool, m.requests[0].Tools[0].Name)
	assert.Equal(t, companyresearch.ResearchToolDescription, m.requests[0].Tools[0].Description)
	assert.Equal(t, companyresearch.ResearchMaxOutput, m.requests[0].MaxOutput)
}

func TestGoal(t *testing.T) {
	r := companyresearch.Research{CompanyName: "Acme", SuggestedName: "Acme operations",
		Questions: []companyresearch.Question{{ID: "q1", Question: "Who?"}}}
	m := &model{input: `{"goal":"For sales.","name":""}`}
	call := calls.Goal(llm.Binding{Model: m, Pricer: pricer}, "acme.com", r, map[string]string{"q1": "Sales"}, "stripe")
	system, user := companyresearch.GoalPrompt("acme.com", r, map[string]string{"q1": "Sales"}, "stripe")
	assert.Equal(t, worst(system, user, companyresearch.GoalSchema, companyresearch.GoalMaxOutput), call.Worst())

	got, _, failure := call.Run(t.Context())
	require.Empty(t, failure)
	assert.Equal(t, companyresearch.Goal{Goal: "For sales.", Name: "Acme operations"}, got, "named as the research suggested")
	assert.Equal(t, []llm.Block{llm.Text{Text: user}}, m.requests[0].Messages[0].Content)
	assert.Equal(t, companyresearch.GoalTool, m.requests[0].Tools[0].Name)
}

func TestAdvice(t *testing.T) {
	m := &model{input: `{}`}
	call := calls.Advice(llm.Binding{Model: m, Pricer: pricer}, "One goal", "stripe")
	system, user := companyresearch.AdvicePrompt("One goal", "stripe")
	assert.Equal(t, worst(system, user, companyresearch.AdviceSchema, companyresearch.AdviceMaxOutput), call.Worst())

	_, micros, failure := call.Run(t.Context())
	assert.Equal(t, llm.FailureUnusable, failure, "an answer that doesn't read is asked for again, then is none")
	assert.Len(t, m.requests, calls.Max)
	assert.EqualValues(t, calls.Max*2000, micros, "and every call is charged")
	assert.Equal(t, companyresearch.AdviceTool, m.requests[0].Tools[0].Name)
}

// A call says the most it can cost before it is made.
func ExampleCall() {
	m := &model{input: `{"goal":"For sales. Which orders are late?","name":"Acme orders"}`}
	call := calls.Goal(llm.Binding{Model: m, Pricer: pricer}, "acme.com", companyresearch.Research{CompanyName: "Acme"}, nil, "")
	goal, micros, failure := call.Run(context.Background())
	fmt.Printf("%q %q %v\n", goal.Name, failure, micros <= call.Worst())
	// Output:
	// "Acme orders" "" true
}
