package suggestions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/automation/suggest"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/evals/evaltest"
	"github.com/helixdb/helix-foundry/backend/evals/runner"
	"github.com/helixdb/helix-foundry/backend/evals/tape"
)

var strata = []string{"sales-crm", "support-tickets", "finance-invoices", "hr-people", "logistics", "tiny-ontology", "no-cqs", "agents-off"}

// rawCases are the cases file's, with their input and gold read.
func rawCases(t *testing.T) []struct {
	evals.Meta
	Input In   `json:"input"`
	Gold  Gold `json:"gold"`
} {
	t.Helper()
	var out []struct {
		evals.Meta
		Input In   `json:"input"`
		Gold  Gold `json:"gold"`
	}
	if err := json.Unmarshal(cases, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCases(t *testing.T) {
	loaded, err := Eval.Load(cases)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) < 40 {
		t.Errorf("%d cases, want at least 40", len(loaded))
	}
	per := map[string]int{}
	for _, c := range rawCases(t) {
		stratum := c.Tags[0]
		per[stratum]++
		if !slices.Contains(strata, stratum) {
			t.Errorf("%s: stratum %q", c.ID, stratum)
		}
		in := c.Input
		switch {
		case stratum == "tiny-ontology" && len(in.Types) != 2:
			t.Errorf("%s: %d types in a tiny ontology", c.ID, len(in.Types))
		case stratum == "no-cqs" && len(in.Questions) > 0:
			t.Errorf("%s: competency questions", c.ID)
		case stratum == "agents-off" && in.Agents != AgentsOff:
			t.Errorf("%s: agents on", c.ID)
		}
		// The worker's read of the version holds every type, link and
		// question the case gives.
		input, err := in.input()
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		if len(input.Types) != len(in.Types) || len(input.Links) != len(in.Links) || len(input.Questions) != min(len(in.Questions), suggest.MaxQuestions) {
			t.Errorf("%s: read %d types, %d links, %d questions of %d, %d, %d", c.ID, len(input.Types), len(input.Links), len(input.Questions),
				len(in.Types), len(in.Links), len(in.Questions))
		}
		// An absent type is one word the version never says, so a
		// suggestion naming it is ungrounded.
		vocab := vocabulary(in)
		for _, a := range c.Gold.Absent {
			if strings.ContainsFunc(a, func(r rune) bool { return r == ' ' || r == '_' }) || known(vocab, a) {
				t.Errorf("%s: absent %q is a word of the version", c.ID, a)
			}
		}
		if len(c.Gold.Absent) == 0 {
			t.Errorf("%s: no absent types to tempt the model", c.ID)
		}
	}
	for _, s := range strata {
		if per[s] < 4 {
			t.Errorf("stratum %s has %d cases, want at least 4", s, per[s])
		}
	}
}

// generic is an answer every case's version grounds: no capitals but a
// sentence's first word, no type of any domain.
const generic = `{
 "questions": [
  {"title": "Recent records", "prompt": "Which records were added most recently, and where did they come from?", "topic": "Activity"},
  {"title": "Missing details", "prompt": "Which records are missing important details?", "topic": "Data quality"}],
 "dashboards": [
  {"title": "At a glance", "prompt": "Build me a dashboard of how many records each type holds and what was added this week.", "topic": "Overview"},
  {"title": "Gaps by type", "prompt": "Build me a dashboard of the records without key details, by type.", "topic": "Data quality"}],
 "ontologies": [
  {"title": "Flag gaps", "prompt": "Draft a new version with a rule that flags records without key details.", "topic": "Data quality"},
  {"title": "Link related", "prompt": "Draft a new version that links related types that aren't linked yet.", "topic": "Links"}],
 "workflows": [
  {"title": "Monday brief", "prompt": "Every Monday at 9am, summarise what changed last week and email me.", "topic": "Activity", "icon": "briefing"},
  {"title": "Fresh data", "prompt": "Every day at 6am, sync my connections, then load the ontology.", "topic": "Data", "icon": "refresh"},
  {"title": "Load check", "prompt": "When a load is ready, check for incomplete records and email me any it finds.", "topic": "Data quality", "icon": "check"},
  {"title": "New documents", "prompt": "When documents arrive in a set, tell me in an email what they add.", "topic": "Documents", "icon": "report"}]
}`

func TestRunEveryCase(t *testing.T) {
	var bad atomic.Value
	var calls atomic.Int64
	m := evaltest.Script(func(_ context.Context, r llm.Request) ([]llm.Chunk, error) {
		calls.Add(1)
		if r.MaxOutput != suggest.MaxOutputTokens || len(r.Tools) != 1 || r.Tools[0].Name != suggest.ToolName ||
			!strings.HasPrefix(r.System, "You suggest what to ask Founder") || len(r.Messages) != 1 {
			bad.Store(fmt.Sprintf("a request unlike the worker's: %+v", r))
		}
		return evaltest.Tool(suggest.ToolName, generic), nil
	})
	res := evaltest.Run(t, Eval, m)
	if len(res.Errors) > 0 {
		t.Fatalf("harness errors: %+v", res.Errors)
	}
	if why, _ := bad.Load().(string); why != "" {
		t.Fatal(why)
	}
	total := len(rawCases(t))
	if len(res.Rows) != total || int(calls.Load()) != total {
		t.Fatalf("%d rows, %d calls, want %d of each", len(res.Rows), calls.Load(), total)
	}
	for _, r := range res.Rows {
		if r.Grade["pass"] != 1 || r.Calls != 1 || r.Status != runner.StatusOK {
			t.Errorf("%s: %v %v (%d calls)", r.PromptID, r.Grade, r.Explanation, r.Calls)
		}
		share, off := r.Grade["fill_model_share"], r.Tags[0] == "agents-off" || strings.Contains(r.Prompt, "agents off")
		if share <= 0 || share > 1 || off != strings.Contains(r.Explanation["fill_model_share"], "agents are off") {
			t.Errorf("%s: fill_model_share %v (%s)", r.PromptID, share, r.Explanation["fill_model_share"])
		}
	}
	turns := evaltest.Trace(t, res.Dir, "sales-crm-01-brightwater", 0)
	if len(turns) == 0 || turns[0].Call == nil || !strings.Contains(string(turns[0].Call.Request), suggest.ToolName) {
		t.Fatalf("trace %+v", turns)
	}
	if last := turns[len(turns)-1]; !strings.Contains(last.Content, `"filled"`) {
		t.Errorf("the trace's output: %q", last.Content)
	}
	if res.Summary.Eval != "suggestions" || res.Summary.Role != string(evals.RoleExtract) || res.Summary.Counts.OK != total {
		t.Errorf("summary %+v", res.Summary)
	}
}

func TestRunAnswersThatDontRead(t *testing.T) {
	// A model that writes text, or calls another tool, is scored, not a
	// harness error.
	res := evaltest.Run(t, Eval, evaltest.Script(func(_ context.Context, r llm.Request) ([]llm.Chunk, error) {
		if strings.Contains(r.Messages[0].Content[0].(llm.Text).Text, "Brightwater") {
			return evaltest.Text("I suggest asking about your opportunities."), nil
		}
		return evaltest.Tool("other_tool", `{}`), nil
	}), func(o *runner.Options) { o.Only = []string{"sales-crm-01-brightwater", "sales-crm-02-pinecrest"} })
	if len(res.Errors) > 0 || len(res.Rows) != 2 {
		t.Fatalf("rows %+v, errors %+v", res.Rows, res.Errors)
	}
	for _, r := range res.Rows {
		if r.Grade["parses"] != 0 || r.Grade["pass"] != 0 || r.Error != nil {
			t.Errorf("%s: %v", r.PromptID, r.Grade)
		}
	}
}

func TestRunHarnessErrors(t *testing.T) {
	only := func(o *runner.Options) { o.Only = []string{"tiny-ontology-01-books"} }
	for name, c := range map[string]struct {
		err  error
		want runner.FailureClass
	}{
		"refused":  {&llm.Error{Kind: llm.ErrAuth, Err: errors.New("bad key")}, runner.FailModel},
		"overload": {&llm.Error{Kind: llm.ErrUnavailable, Err: errors.New("overloaded")}, runner.FailModel},
	} {
		t.Run(name, func(t *testing.T) {
			res := evaltest.Run(t, Eval, evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) { return nil, c.err }), only)
			if len(res.Rows) != 0 || len(res.Errors) != 1 || res.Errors[0].FailureClass != c.want {
				t.Fatalf("rows %+v, errors %+v", res.Rows, res.Errors)
			}
		})
	}
	// A call cut at its output bound is scored, as truncated.
	res := evaltest.Run(t, Eval, evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) {
		return []llm.Chunk{llm.ToolUse{ID: "t", Name: suggest.ToolName, Input: json.RawMessage(`{"questions":[`)}, evaltest.Usage,
			llm.Stop{Reason: llm.StopMaxTokens}}, nil
	}), only)
	if len(res.Rows) != 1 || res.Rows[0].Status != runner.StatusTruncated || res.Rows[0].Grade["parses"] != 0 {
		t.Fatalf("rows %+v, errors %+v", res.Rows, res.Errors)
	}
}

func TestReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tape.jsonl")
	only := []string{"logistics-01-freight", "agents-off-01-campaigns"}
	record, err := tape.Open(path, tape.Record)
	if err != nil {
		t.Fatal(err)
	}
	live := evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) {
		return evaltest.Tool(suggest.ToolName, generic), nil
	})
	first := evaltest.Run(t, Eval, live, func(o *runner.Options) { o.Only, o.Tape, o.TapePath = only, record, path })
	if err := record.Close(); err != nil {
		t.Fatal(err)
	}
	replay, err := tape.Open(path, tape.Replay)
	if err != nil {
		t.Fatal(err)
	}
	never := evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) {
		return nil, errors.New("a replay called the model")
	})
	again := evaltest.Run(t, Eval, never, func(o *runner.Options) { o.Only, o.Tape, o.TapePath = only, replay, path })
	if len(again.Errors) > 0 || len(again.Rows) != len(first.Rows) || len(first.Rows) != 2 {
		t.Fatalf("replay: rows %d of %d, errors %+v", len(again.Rows), len(first.Rows), again.Errors)
	}
	grades := func(rows []runner.Row) map[string]map[string]float64 {
		out := map[string]map[string]float64{}
		for _, r := range rows {
			out[r.PromptID] = r.Grade
		}
		return out
	}
	if a, b := grades(first.Rows), grades(again.Rows); fmt.Sprint(a) != fmt.Sprint(b) {
		t.Errorf("replay graded %v, the recording %v", b, a)
	}
}

// TestRequestSize logs each case's request in bytes and an estimate of its
// input tokens (bytes / 4): an estimate, never a measurement.
func TestRequestSize(t *testing.T) {
	var least, most, sum int
	for i, c := range rawCases(t) {
		input, err := c.Input.input()
		if err != nil {
			t.Fatal(err)
		}
		r := request(input)
		n := len(r.System) + len(r.Messages[0].Content[0].(llm.Text).Text) + len(r.Tools[0].Name) + len(r.Tools[0].Description) + len(r.Tools[0].InputSchema)
		if i == 0 || n < least {
			least = n
		}
		most, sum = max(most, n), sum+n
	}
	n := len(rawCases(t))
	t.Logf("request bytes: least %d, mean %d, most %d; input tokens ≈ bytes/4: %d to %d, mean %d", least, sum/n, most, least/4, most/4, sum/n/4)
}
