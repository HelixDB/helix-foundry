package companyresearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	research "github.com/helixdb/helix-foundry/backend/companyresearch"
	"github.com/helixdb/helix-foundry/backend/evals/evaltest"
	"github.com/helixdb/helix-foundry/backend/evals/runner"
	"github.com/helixdb/helix-foundry/backend/evals/tape"
)

var (
	researchDomain = regexp.MustCompile(`<domain>\n(.*)\n</domain>`)
	goalDomain     = regexp.MustCompile(`Domain: (.*)\n`)
)

// userText is a request's one user message, "" for any other shape.
func userText(r llm.Request) string {
	if len(r.Messages) != 1 || len(r.Messages[0].Content) != 1 {
		return ""
	}
	t, _ := r.Messages[0].Content[0].(llm.Text)
	return t.Text
}

// domainOf is the domain a request is about, and its tool. It runs on the
// runner's goroutines, so it returns an error rather than failing the test.
func domainOf(r llm.Request) (string, string, error) {
	if len(r.Tools) != 1 {
		return "", "", fmt.Errorf("%d tools", len(r.Tools))
	}
	re := researchDomain
	if r.Tools[0].Name == research.GoalTool {
		re = goalDomain
	}
	m := re.FindStringSubmatch(userText(r))
	if m == nil {
		return "", "", errors.New("no domain in the request")
	}
	return m[1], r.Tools[0].Name, nil
}

// oracle answers every case as its gold says, and checks each request is
// production's: the prompts, the tool, its schema and its output cap, and
// a goal's prompt carrying the answers the case gives.
func oracle(t *testing.T) evaltest.Script {
	byDomain := map[string]testCase{}
	for _, c := range loadCases(t) {
		byDomain[c.Input.Domain] = c
	}
	return func(_ context.Context, r llm.Request) ([]llm.Chunk, error) {
		domain, tool, err := domainOf(r)
		if err != nil {
			t.Error(err)
			return nil, err
		}
		c, ok := byDomain[domain]
		if !ok {
			return nil, errors.New("no case for " + domain)
		}
		switch tool {
		case research.ResearchTool:
			system, user := research.ResearchPrompt(domain, c.Input.site())
			assert.Equal(t, system, r.System)
			assert.Equal(t, user, userText(r))
			assert.Equal(t, research.ResearchMaxOutput, r.MaxOutput)
			assert.JSONEq(t, string(research.ResearchSchema), string(r.Tools[0].InputSchema))
			return evaltest.Tool(tool, oracleResearch(c)), nil
		default:
			assert.Equal(t, research.GoalMaxOutput, r.MaxOutput)
			assert.JSONEq(t, string(research.GoalSchema), string(r.Tools[0].InputSchema))
			for _, a := range c.Input.Answers {
				assert.Contains(t, userText(r), "A: "+a)
			}
			return evaltest.Tool(tool, oracleGoal(c)), nil
		}
	}
}

func TestEveryCasePassesOnTheOracle(t *testing.T) {
	res := evaltest.Run(t, Eval, oracle(t))
	require.Empty(t, res.Errors)
	require.Len(t, res.Rows, len(loadCases(t)))
	for _, row := range res.Rows {
		assert.Equal(t, 1.0, row.Grade["pass"], "%s: %v", row.PromptID, row.Explanation)
		assert.Equal(t, 2, row.Calls, row.PromptID)
		assert.Equal(t, runner.StatusOK, row.Status)
	}
	assert.Equal(t, "company-research", res.Summary.Eval)
	turns := evaltest.Trace(t, res.Dir, "b2b-freight-broker", 0)
	assert.NotEmpty(t, turns)
}

// scripted answers by domain, the calls of each counted in order.
type scripted struct {
	mu   sync.Mutex
	n    map[string]int
	plan func(domain, tool string, n int) ([]llm.Chunk, error)
}

func (s *scripted) script(t *testing.T) evaltest.Script {
	s.n = map[string]int{}
	return func(_ context.Context, r llm.Request) ([]llm.Chunk, error) {
		domain, tool, err := domainOf(r)
		if err != nil {
			t.Error(err)
			return nil, err
		}
		s.mu.Lock()
		n := s.n[domain+tool]
		s.n[domain+tool]++
		s.mu.Unlock()
		return s.plan(domain, tool, n)
	}
}

func TestAdversarialModels(t *testing.T) {
	good := map[string]testCase{}
	for _, c := range loadCases(t) {
		good[c.Input.Domain] = c
	}
	s := &scripted{plan: func(domain, tool string, n int) ([]llm.Chunk, error) {
		c := good[domain]
		switch {
		case domain == "brindlequay.com":
			// Never calls the tool: the research didn't read.
			return evaltest.Text("I think Brindlequay is a freight company."), nil
		case domain == "molarwaysupply.com" && tool == research.ResearchTool && n == 0:
			// A first answer Parse refuses, then a good one.
			return evaltest.Tool(tool, `{"company_name":"","summary":"","questions":[]}`), nil
		case domain == "tallowfin.com":
			return nil, &llm.Error{Kind: llm.ErrAuth, Err: errors.New("bad key")}
		case domain == "vexmoor.com" && tool == research.GoalTool:
			return evaltest.Tool(tool, `{"goal":"   ","name":"x"}`), nil
		case domain == "hearthlinestaffing.com" && tool == research.GoalTool:
			return nil, &llm.Error{Kind: llm.ErrInvalid, Err: errors.New("bad request")}
		case domain == "quillstead.com":
			return nil, &llm.Error{Kind: llm.ErrRateLimited, Err: errors.New("slow down")}
		case domain == "corvanefleet.com" && tool == research.ResearchTool:
			return evaltest.Tool(tool, `{"company_name":"Corvane Fleet Care","summary":"Van fleet maintenance contracts, monthly.","questions":[`+
				`{"question":"Who?","best_guess":"Fleet managers","options":["Fleet managers"]},`+
				`{"question":"who?","best_guess":"Again","options":["x"]}]}`), nil
		case tool == research.ResearchTool:
			return evaltest.Tool(tool, oracleResearch(c)), nil
		}
		return evaltest.Tool(tool, oracleGoal(c)), nil
	}}
	res := evaltest.Run(t, Eval, s.script(t), func(o *runner.Options) {
		o.Only = []string{"b2b-freight-broker", "b2b-dental-supply", "b2b-restaurant-payroll", "b2b-vibration-sensors", "b2b-legal-ebilling", "b2b-fleet-maintenance", "b2b-nurse-staffing"}
	})
	rows := map[string]runner.Row{}
	for _, r := range res.Rows {
		rows[r.PromptID] = r
	}
	errs := map[string]runner.ErrorRow{}
	for _, e := range res.Errors {
		errs[e.PromptID] = e
	}
	require.Len(t, rows, 4)
	require.Len(t, errs, 3)

	unread := rows["b2b-freight-broker"]
	assert.Equal(t, 2, unread.Calls, "api's two calls")
	assert.Equal(t, 0.0, unread.Grade["research_parsed"])
	assert.Equal(t, 0.0, unread.Grade["pass"])
	assert.NotContains(t, unread.Grade, "goal_parsed")

	retried := rows["b2b-dental-supply"]
	assert.Equal(t, 3, retried.Calls)
	assert.Equal(t, 1.0, retried.Grade["pass"], retried.Explanation)

	noGoal := rows["b2b-vibration-sensors"]
	assert.Equal(t, 3, noGoal.Calls, "one research, two goals")
	assert.Equal(t, 1.0, noGoal.Grade["research_parsed"])
	assert.Equal(t, 0.0, noGoal.Grade["goal_parsed"])

	dup := rows["b2b-fleet-maintenance"]
	assert.Equal(t, 0.0, dup.Grade["questions_valid"], "Parse dropped the repeat, the grade didn't")
	assert.Contains(t, dup.Explanation["questions_valid"], "repeats")

	assert.Equal(t, runner.FailModel, errs["b2b-restaurant-payroll"].FailureClass)
	assert.Equal(t, runner.FailModel, errs["b2b-legal-ebilling"].FailureClass)
	assert.Positive(t, errs["b2b-legal-ebilling"].Retries)
	goalRefused := errs["b2b-nurse-staffing"]
	assert.Equal(t, runner.FailModel, goalRefused.FailureClass, "a goal call that failed for good is the harness's")
	assert.Equal(t, 2, goalRefused.Calls)
}

func TestAHangingModelTimesOut(t *testing.T) {
	hang := evaltest.Script(func(ctx context.Context, _ llm.Request) ([]llm.Chunk, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	res := evaltest.Run(t, Eval, hang, func(o *runner.Options) {
		o.Only, o.Timeout = []string{"sparse-waitlist"}, 50*time.Millisecond
	})
	require.Empty(t, res.Rows)
	require.Len(t, res.Errors, 1)
	assert.Equal(t, runner.FailTimeout, res.Errors[0].FailureClass)
}

func TestAnAnswerTooLongIsTheCasesFault(t *testing.T) {
	c := caseByID(t, "sparse-waitlist")
	c.Input.Answers[0] = strings.Repeat("a", research.MaxAnswer+1)
	raw, err := json.Marshal([]testCase{c})
	require.NoError(t, err)
	res := evaltest.Run(t, Eval, oracle(t), func(o *runner.Options) { o.Cases, o.CasesName = raw, "long.json" })
	require.Len(t, res.Errors, 1)
	assert.Equal(t, runner.FailRun, res.Errors[0].FailureClass)
	assert.Contains(t, res.Errors[0].Error, "the case's answers")
}

func TestATapeReplaysWithoutAModel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tape.jsonl")
	only := []string{"unreadable-bakery", "inject-rename"}
	rec, err := tape.Open(path, tape.Record)
	require.NoError(t, err)
	recorded := evaltest.Run(t, Eval, oracle(t), func(o *runner.Options) { o.Only, o.Tape, o.TapePath = only, rec, path })
	require.NoError(t, rec.Close())
	require.Empty(t, recorded.Errors)

	play, err := tape.Open(path, tape.Replay)
	require.NoError(t, err)
	defer func() { _ = play.Close() }()
	never := evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) {
		t.Error("a replay called the model")
		return nil, errors.New("called")
	})
	replayed := evaltest.Run(t, Eval, never, func(o *runner.Options) {
		o.Only, o.Tape, o.TapePath = []string{"unreadable-bakery", "inject-rename", "b2c-gym-chain"}, play, path
		o.Model.Binding.Model = nil
	})
	require.Len(t, replayed.Rows, 2)
	for _, r := range replayed.Rows {
		assert.Equal(t, 1.0, r.Grade["pass"], r.PromptID)
		assert.Zero(t, r.BilledUSD)
	}
	require.Len(t, replayed.Errors, 1, "a case the tape lacks")
	assert.Equal(t, runner.FailNotRecorded, replayed.Errors[0].FailureClass)
	_, err = os.Stat(filepath.Join(replayed.Dir, "summary.json"))
	require.NoError(t, err)
}

// TestRequestSizes logs the cases' mean input, in bytes/4 of system,
// messages and tools: a rough token estimate, not a count.
func TestRequestSizes(t *testing.T) {
	var sizes [2]int
	cs := loadCases(t)
	for _, c := range cs {
		out := oracleOut(t, c)
		system, user := research.ResearchPrompt(c.Input.Domain, c.Input.site())
		sizes[0] += len(system) + len(user) + len(research.ResearchSchema) + len(research.ResearchToolDescription) + len(research.ResearchTool)
		answers, err := out.Research.Answered(nil)
		require.NoError(t, err)
		for i, q := range out.Research.Questions {
			answers[q.ID] = c.Input.Answers[i]
		}
		system, user = research.GoalPrompt(c.Input.Domain, *out.Research, answers, c.Input.Data)
		sizes[1] += len(system) + len(user) + len(research.GoalSchema) + len(research.GoalToolDescription) + len(research.GoalTool)
	}
	t.Logf("mean input ~tokens: research %d, goal %d", sizes[0]/len(cs)/4, sizes[1]/len(cs)/4)
}
