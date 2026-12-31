package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/onboarding/companyresearch"
	"github.com/helixdb/helix-foundry/backend/onboarding/companyresearch/calls"
)

// sites reads every site as one page naming its domain.
type sites struct{}

func (sites) Fetch(_ context.Context, domain string) companyresearch.Site {
	return companyresearch.Site{Pages: []companyresearch.Page{{URL: "https://" + domain + "/", Text: domain + " sells anvils."}}}
}

// model answers each tool with its input, "" for no tool call, and keeps the
// prompts it was sent.
type model struct {
	inputs  map[string]string
	hang    bool
	mu      sync.Mutex
	prompts map[string][]string
}

func (m *model) Stream(ctx context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	tool := r.Tools[0].Name
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prompts[tool] = append(m.prompts[tool], r.Messages[0].Content[0].(llm.Text).Text)
	return func(yield func(llm.Chunk, error) bool) {
		if m.hang {
			<-ctx.Done()
			yield(nil, ctx.Err())
			return
		}
		if input := m.inputs[tool]; input != "" && !yield(llm.ToolUse{ID: "t1", Name: tool, Input: json.RawMessage(input)}, nil) {
			return
		}
		_ = yield(llm.Usage{In: 1000, Out: 500}, nil) && yield(llm.Stop{Reason: llm.StopToolUse}, nil)
	}
}

const (
	acme = `{"company_name":"Acme","summary":"Acme sells anvils.","suggested_name":"Acme operations","questions":[
	  {"question":"Who will use it?","best_guess":"The sales team","options":["Sales","Support"]}]}`
	goal = `{"goal":"For sales. Which orders are late?","name":"Acme orders"}`
	// callMicros is one answered call: 1,000 tokens in and 500 out.
	callMicros = 2000
)

func newResearcher(left int64, inputs map[string]string) (researcher, *model) {
	m := &model{inputs: inputs, prompts: map[string][]string{}}
	return researcher{sites: sites{}, budget: &budget{left: left},
		binding: llm.Binding{Model: m, Pricer: llm.Pricer{Input: 1000, Output: 2000}}}, m
}

func answered() map[string]string {
	return map[string]string{companyresearch.ResearchTool: acme, companyresearch.GoalTool: goal}
}

func TestCompany(t *testing.T) {
	r, m := newResearcher(1e6, answered())
	got := r.company(t.Context(), "acme.com")
	assert.Empty(t, got.Error)
	assert.Equal(t, "Acme", got.Research.CompanyName)
	assert.Equal(t, []string{"https://acme.com/"}, got.Research.Sources)
	assert.Equal(t, &companyresearch.Goal{Goal: "For sales. Which orders are late?", Name: "Acme orders"}, got.Goal)
	assert.EqualValues(t, 2*callMicros, got.USDMicros)
	assert.Contains(t, m.prompts[companyresearch.ResearchTool][0], "acme.com sells anvils.")
	assert.Contains(t, m.prompts[companyresearch.GoalTool][0], "Q: Who will use it?\nA: The sales team", "the best guess answers")
	assert.EqualValues(t, 1e6-2*callMicros, r.budget.left, "what a call didn't use is given back")
}

func TestCompanyFailures(t *testing.T) {
	t.Run("no research", func(t *testing.T) {
		r, m := newResearcher(1e6, nil)
		got := r.company(t.Context(), "acme.com")
		assert.Equal(t, "research: "+llm.FailureUnusable, got.Error)
		assert.Nil(t, got.Research)
		assert.Empty(t, m.prompts[companyresearch.GoalTool])
		assert.EqualValues(t, calls.Max*callMicros, got.USDMicros, "every try is charged")
	})
	t.Run("no goal keeps the research", func(t *testing.T) {
		r, _ := newResearcher(1e6, map[string]string{companyresearch.ResearchTool: acme})
		got := r.company(t.Context(), "acme.com")
		assert.Equal(t, "goal: "+llm.FailureUnusable, got.Error)
		assert.Equal(t, "Acme", got.Research.CompanyName)
		assert.Nil(t, got.Goal)
	})
	t.Run("the budget", func(t *testing.T) {
		r, m := newResearcher(callMicros, answered())
		got := r.company(t.Context(), "acme.com")
		assert.Equal(t, "research: --max-usd reached", got.Error)
		assert.Empty(t, m.prompts, "a call that could pass it isn't made")
		assert.Zero(t, r.budget.spent)
	})
	t.Run("interrupted", func(t *testing.T) {
		r, m := newResearcher(1e6, answered())
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		assert.Equal(t, "stopped before it started", r.company(ctx, "acme.com").Error)
		assert.Empty(t, m.prompts)
	})
	t.Run("out of time is charged its worst case", func(t *testing.T) {
		r, m := newResearcher(1e6, answered())
		m.hang = true
		ctx, cancel := context.WithCancel(t.Context())
		call := calls.Research(r.binding, "acme.com", companyresearch.Site{})
		cancel()
		var micros int64
		_, failure := spend(ctx, r.budget, call, &micros)
		assert.Equal(t, llm.FailureTimeout, failure)
		assert.Equal(t, call.Worst(), micros)
		assert.EqualValues(t, 1e6-call.Worst(), r.budget.left)
	})
}

func TestAllResumes(t *testing.T) {
	r, _ := newResearcher(1e6, answered())
	var out bytes.Buffer
	domains := []string{"acme.com", "globex.com", "initech.com"}
	failed, err := r.all(t.Context(), domains, map[string]bool{"globex.com": true}, 2, &out, io.Discard)
	require.NoError(t, err)
	assert.Zero(t, failed)
	assert.Equal(t, 2, strings.Count(out.String(), "\n"), "the one done isn't researched again")
	done, err := finished(&out)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"acme.com": true, "initech.com": true}, done)

	r, _ = newResearcher(1e6, nil)
	out.Reset()
	failed, err = r.all(t.Context(), domains, nil, 2, &out, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, 3, failed)
	done, err = finished(&out)
	require.NoError(t, err)
	assert.Empty(t, done, "a failed company is tried again")

	_, err = r.all(t.Context(), domains[:1], nil, 1, unwritable{}, io.Discard)
	assert.ErrorIs(t, err, io.ErrClosedPipe)
}

type unwritable struct{}

func (unwritable) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestReadDomains(t *testing.T) {
	domains, refused, err := readDomains(strings.NewReader("# leads\n\nhttps://www.Acme.com/about\nada@acme.com\ngmail.com\nglobex.com\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"acme.com", "globex.com"}, domains)
	require.Len(t, refused, 1)
	assert.Contains(t, refused[0], `"gmail.com"`)
}

func TestRun(t *testing.T) {
	key := func(string) string { return "sk-test" }
	out := filepath.Join(t.TempDir(), "out.jsonl")
	for name, c := range map[string]struct {
		args []string
		env  func(string) string
		want string
	}{
		"no out":        {[]string{"--max-usd", "1"}, key, "--out"},
		"no budget":     {[]string{"--out", out}, key, "--max-usd"},
		"no key":        {[]string{"--out", out, "--max-usd", "1"}, func(string) string { return "" }, keyEnv},
		"unknown model": {[]string{"--out", out, "--max-usd", "1", "--model", "nope"}, key, `no price for the model "nope"`},
		"an argument":   {[]string{"--out", out, "--max-usd", "1", "acme.com"}, key, "stdin"},
		"unknown flag":  {[]string{"--nope"}, key, "not defined"},
	} {
		t.Run(name, func(t *testing.T) {
			var stderr bytes.Buffer
			assert.Equal(t, exitRefused, run(t.Context(), c.args, strings.NewReader("acme.com\n"), &stderr, c.env))
			assert.Contains(t, stderr.String(), c.want)
			assert.NoFileExists(t, out)
		})
	}

	args := []string{"--out", out, "--max-usd", "1"}
	var stderr bytes.Buffer
	require.NoError(t, os.WriteFile(out, []byte(`{"domain":"acme.com","goal":{"goal":"g","name":"n"},"usd_micros":1}`+"\n"), 0o600))
	assert.Equal(t, exitDone, run(t.Context(), args, strings.NewReader("acme.com\n"), &stderr, key), "every company is done")
	assert.Contains(t, stderr.String(), "1 of 1 companies have a goal; $0.0000 spent")
	assert.Equal(t, exitUnfinished, run(t.Context(), args, strings.NewReader("acme.com\ngmail.com\n"), &stderr, key), "a line that names no company")

	require.NoError(t, os.WriteFile(out, []byte("not json\n"), 0o600))
	assert.Equal(t, exitRefused, run(t.Context(), args, strings.NewReader("acme.com\n"), &stderr, key), "a file of something else is left alone")
}
