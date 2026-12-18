package runner_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/evals/evaltest"
	"github.com/helixdb/helix-foundry/backend/evals/runner"
	"github.com/helixdb/helix-foundry/backend/evals/tape"
)

// in is the test eval's input: what its Run does, named by Do.
type in struct {
	Do string `json:"do"`
}

type gold struct {
	Want string `json:"want"`
}

// The behaviours, by in.Do:
//
//	ok        one call, the model answers "yes"
//	wrong     one call, the model answers "no" (graded 0)
//	two       two calls, the second going on from the first
//	truncate  the model stops at max_tokens
//	rate2     rate limited twice, then "yes"
//	rateall   rate limited every time
//	auth      refused (auth): not retryable
//	swallow   refused, but Run ignores the error and returns "yes"
//	runerr    Run fails before calling
//	badgrade  the grader scores an undeclared metric
//	panic     Run panics
//	hang      the model waits for the case's context
//	deaf      Run ignores its context and never returns
//	again     unavailable every time, and Run calls again, as llm.CallTool does
var testEval = evals.Define(evals.Spec[in, gold, string]{
	Name:        "runner-test",
	Description: "The runner's own test eval.",
	Target:      evals.TargetSystemPrompt,
	Role:        evals.RoleExtract,
	Metrics:     []evals.Metric{{ID: "right", Kind: evals.Binary}, {ID: "chars", Kind: evals.Float, Better: evals.Lower}},
	Sources:     fstest.MapFS{"eval.go": {Data: []byte("package eval")}},
	Cases:       casesOf("ok", "wrong", "two", "truncate", "rate2"),
	Run: func(ctx context.Context, b llm.Binding, c in) (string, error) {
		switch c.Do {
		case "runerr":
			return "", errors.New("the fixture didn't build")
		case "panic":
			panic("boom")
		case "deaf":
			select {}
		}
		r := llm.Request{System: "Answer yes.", Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: c.Do}}}}, MaxOutput: b.MaxOutput}
		a, err := evals.Collect(ctx, b.Model, r)
		if c.Do == "again" && err != nil {
			_, err = evals.Collect(ctx, b.Model, r)
		}
		if c.Do == "swallow" {
			return "yes", nil
		}
		if err != nil {
			return "", err
		}
		if c.Do == "two" {
			r.Messages = append(r.Messages, a.Message(), llm.Message{Role: llm.User, Content: []llm.Block{llm.Text{Text: "again"}}})
			if a, err = evals.Collect(ctx, b.Model, r); err != nil {
				return "", err
			}
		}
		return a.Text(), nil
	},
	Grade: func(c in, g gold, out string) evals.Grade {
		if c.Do == "badgrade" {
			return evals.Grade{Scores: map[string]float64{"made_up": 1}}
		}
		right := 0.0
		if out == g.Want {
			right = 1
		}
		return evals.Grade{Scores: map[string]float64{"right": right, "chars": float64(len(out))}, Explanation: map[string]string{"right": "said " + out}}
	},
})

func casesOf(dos ...string) []byte {
	var cs []map[string]any
	for _, do := range dos {
		cs = append(cs, map[string]any{"id": do, "prompt": "do " + do, "tags": []string{"t-" + do}, "input": in{do}, "gold": gold{"yes"}})
	}
	raw, _ := json.Marshal(cs)
	return raw
}

// script answers by what the case asks for; rate2 counts its calls.
type script struct {
	mu    sync.Mutex
	calls map[string]int
}

func (s *script) model() llm.Model {
	return evaltest.Script(func(ctx context.Context, r llm.Request) ([]llm.Chunk, error) {
		do := r.Messages[0].Content[0].(llm.Text).Text
		s.mu.Lock()
		if s.calls == nil {
			s.calls = map[string]int{}
		}
		s.calls[do]++
		n := s.calls[do]
		s.mu.Unlock()
		switch do {
		case "wrong":
			return evaltest.Text("no"), nil
		case "truncate":
			return []llm.Chunk{llm.Text{Text: "ye"}, evaltest.Usage, llm.Stop{Reason: llm.StopMaxTokens}}, nil
		case "rate2":
			if n <= 2 {
				return []llm.Chunk{llm.Usage{In: 10}}, &llm.Error{Kind: llm.ErrRateLimited, Err: errors.New("429")}
			}
		case "rateall", "again":
			return nil, &llm.Error{Kind: llm.ErrUnavailable, Err: errors.New("503")}
		case "auth", "swallow":
			return nil, &llm.Error{Kind: llm.ErrAuth, Err: errors.New("401")}
		case "hang":
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return evaltest.Text("yes"), nil
	})
}

func (s *script) n(do string) int { s.mu.Lock(); defer s.mu.Unlock(); return s.calls[do] }

// options are a fast run's into dir.
func options(t *testing.T, m llm.Model) runner.Options {
	o := runner.Options{
		Out: t.TempDir(), Reps: 1, Concurrency: 3, Timeout: 5 * time.Second,
		Harness: runner.HarnessSources(), Model: evaltest.Bound(t, testEval, m), Progress: io.Discard,
		Backoff: runner.Backoff{Base: time.Millisecond, Max: 4 * time.Millisecond, Tries: 4},
	}
	// $1 a million input tokens, $5 output: a case of evaltest.Usage costs $0.00125.
	o.Model.Binding.Pricer = llm.Pricer{Input: 1000, Output: 5000}
	return o
}

func run(t *testing.T, o runner.Options) (runner.Summary, evaltest.Result) {
	t.Helper()
	sum, err := runner.Run(context.Background(), testEval, o)
	if err != nil {
		t.Fatal(err)
	}
	return sum, evaltest.Read(t, o.Out)
}

func byID[T any](rows []T, id func(T) string) map[string]T {
	out := map[string]T{}
	for _, r := range rows {
		out[id(r)] = r
	}
	return out
}

func rowID(r runner.Row) string      { return fmt.Sprintf("%s/%d", r.PromptID, r.Rep) }
func errID(r runner.ErrorRow) string { return fmt.Sprintf("%s/%d", r.PromptID, r.Rep) }
func approx(a, b float64) bool       { return a-b < 1e-9 && b-a < 1e-9 }
func lines(t *testing.T, p string) int {
	raw, _ := os.ReadFile(p)
	return strings.Count(string(raw), "\n")
}

func TestEndToEnd(t *testing.T) {
	s := &script{}
	o := options(t, s.model())
	o.Reps = 2
	sum, res := run(t, o)
	if len(res.Rows) != 10 || len(res.Errors) != 0 {
		t.Fatalf("%d rows, %d errors: %+v", len(res.Rows), len(res.Errors), res.Errors)
	}
	rows := byID(res.Rows, rowID)
	ok := rows["ok/1"]
	if ok.Grade["right"] != 1 || ok.Grade["chars"] != 3 || ok.Explanation["right"] != "said yes" || ok.Prompt != "do ok" ||
		!slices.Equal(ok.Tags, []string{"t-ok"}) || ok.Status != runner.StatusOK || ok.Model != "claude-haiku-5-5" ||
		ok.Meta != (runner.RowMeta{Eval: "runner-test", ModelSource: "binding"}) || ok.Calls != 1 || ok.Retries != 0 || ok.Error != nil {
		t.Errorf("ok row: %+v", ok)
	}
	if ok.Usage != (runner.Usage{InputTokens: 1000, OutputTokens: 50}) || !approx(ok.CostUSD, 0.00125) || !approx(ok.BilledUSD, 0.00125) {
		t.Errorf("ok's usage and cost: %+v %v %v", ok.Usage, ok.CostUSD, ok.BilledUSD)
	}
	if rows["wrong/0"].Grade["right"] != 0 {
		t.Error("a wrong answer wasn't graded 0")
	}
	if r := rows["two/0"]; r.Calls != 2 || r.Usage.InputTokens != 2000 {
		t.Errorf("two calls: %+v", r)
	}
	if r := rows["truncate/0"]; r.Status != runner.StatusTruncated {
		t.Errorf("truncate: %+v", r)
	}
	// rate2: the first rep's two refusals are retried and counted; their
	// usage counts too.
	r0, r1 := rows["rate2/0"], rows["rate2/1"]
	if r0.Retries+r1.Retries != 2 || r0.Grade["right"]+r1.Grade["right"] != 2 || r0.Usage.InputTokens+r1.Usage.InputTokens != 2020 {
		t.Errorf("rate2: %+v %+v", r0, r1)
	}
	if s.n("rate2") != 4 {
		t.Errorf("rate2 made %d calls", s.n("rate2"))
	}
	want := runner.Counts{Cases: 5, Planned: 10, OK: 8, Truncated: 2}
	if sum.Counts != want || sum.Stopped != runner.NotStopped || !approx(sum.Spend.BilledUSD, 12*0.00125+2*0.00001) {
		t.Errorf("summary: %+v %+v", sum.Counts, sum.Spend)
	}
	var onDisk runner.Summary
	raw, _ := os.ReadFile(filepath.Join(o.Out, "summary.json"))
	if err := json.Unmarshal(raw, &onDisk); err != nil || onDisk.HarnessSHA != sum.HarnessSHA || len(sum.HarnessSHA) != 64 ||
		onDisk.Eval != "runner-test" || onDisk.Description == "" || onDisk.Target != "system_prompt" || onDisk.Role != "extract" ||
		onDisk.Provider != "anthropic" || onDisk.ModelSource != "binding" || onDisk.Reps != 2 || !strings.Contains(string(onDisk.Metrics), `"chars"`) {
		t.Errorf("summary.json: %v %+v", err, onDisk)
	}
	progress, _ := os.ReadFile(filepath.Join(o.Out, "progress.txt"))
	if !strings.HasPrefix(string(progress), "[runner-test] 10/10 done (8 ok, 2 truncated, 0 failed)") {
		t.Errorf("progress.txt: %q", progress)
	}

	// The two-call trace shows the second call's new turns only, each call
	// whole on its first turn.
	turns := evaltest.Trace(t, o.Out, "two", 0)
	var roles []string
	for _, tr := range turns {
		roles = append(roles, tr.Role+":"+tr.Name+":"+tr.Content)
	}
	wantTurns := []string{"system:call 1:Answer yes.", "user::two", "assistant::yes", "user::again", "assistant::yes", "system:eval_output:\"yes\""}
	if !slices.Equal(roles, wantTurns) {
		t.Errorf("trace:\n%q\nwant\n%q", roles, wantTurns)
	}
	if turns[0].Call == nil || turns[3].Call == nil || turns[0].Call.Attempts != 1 || len(turns[3].Call.Chunks) != 4 {
		t.Errorf("calls on the trace: %+v %+v", turns[0].Call, turns[3].Call)
	}
	if turns := evaltest.Trace(t, o.Out, "rate2", 0); turns[0].Call == nil {
		t.Error("rate2's trace")
	}
}

func TestHarnessErrorsAreNotGrades(t *testing.T) {
	s := &script{}
	o := options(t, s.model())
	o.Cases = casesOf("ok", "auth", "swallow", "rateall", "runerr", "badgrade", "panic")
	_, res := run(t, o)
	if len(res.Rows) != 1 || res.Rows[0].PromptID != "ok" {
		t.Fatalf("rows: %+v", res.Rows)
	}
	errs := byID(res.Errors, errID)
	for id, class := range map[string]runner.FailureClass{
		"auth/0": runner.FailModel, "swallow/0": runner.FailModel, "rateall/0": runner.FailModel,
		"runerr/0": runner.FailRun, "badgrade/0": runner.FailGrade, "panic/0": runner.FailPanic,
	} {
		if errs[id].FailureClass != class {
			t.Errorf("%s: %+v, want %s", id, errs[id], class)
		}
	}
	if e := errs["rateall/0"]; e.Retries != 3 || e.Calls != 1 || !strings.Contains(e.Error, "503") {
		t.Errorf("rateall gave up after %d retries: %+v", e.Retries, e)
	}
	if e := errs["auth/0"]; e.Retries != 0 || s.n("auth") != 1 {
		t.Errorf("auth was retried: %+v", e)
	}
	if e := errs["badgrade/0"]; !strings.Contains(e.Error, "made_up") {
		t.Errorf("badgrade: %+v", e)
	}
	turns := evaltest.Trace(t, o.Out, "auth", 0)
	if last := turns[len(turns)-1]; last.Name != "harness_error" || !strings.HasPrefix(last.Content, "model_error: ") {
		t.Errorf("auth's trace ends %+v", last)
	}
	// A resume runs the errored slots again, and only them.
	_, res = run(t, o)
	if len(res.Rows) != 1 || len(res.Errors) != 12 || s.n("ok") != 1 {
		t.Errorf("resume: %d rows, %d errors, ok called %d times", len(res.Rows), len(res.Errors), s.n("ok"))
	}
}

func TestTimeouts(t *testing.T) {
	o := options(t, (&script{}).model())
	o.Cases = casesOf("hang", "deaf", "ok")
	o.Timeout = 50 * time.Millisecond
	sum, res := run(t, o)
	errs := byID(res.Errors, errID)
	if errs["hang/0"].FailureClass != runner.FailTimeout || errs["deaf/0"].FailureClass != runner.FailTimeout || len(res.Rows) != 1 {
		t.Fatalf("errors %+v, rows %+v", res.Errors, res.Rows)
	}
	if !strings.Contains(errs["deaf/0"].Error, "wall-clock ceiling") || sum.Counts.Errors != 2 {
		t.Errorf("deaf: %+v, %+v", errs["deaf/0"], sum.Counts)
	}
}

func TestRetryStopsAtTheCeiling(t *testing.T) {
	o := options(t, (&script{}).model())
	o.Cases = casesOf("rateall")
	o.Backoff = runner.Backoff{Base: time.Hour, Max: time.Hour, Tries: 5}
	start := time.Now()
	_, res := run(t, o)
	if time.Since(start) > 2*time.Second || len(res.Errors) != 1 || res.Errors[0].Retries != 0 || res.Errors[0].FailureClass != runner.FailModel {
		t.Fatalf("a retry that would outlive the ceiling: %+v after %s", res.Errors, time.Since(start))
	}
}

func TestResumeAfterACrash(t *testing.T) {
	s := &script{}
	o := options(t, s.model())
	o.Reps = 2
	_, first := run(t, o)
	// The crash: keep ok/0 and wrong/1, then a torn line.
	var kept []string
	for _, r := range first.Rows {
		if rowID(r) == "ok/0" || rowID(r) == "wrong/1" {
			raw, _ := json.Marshal(r)
			kept = append(kept, string(raw))
		}
	}
	results := filepath.Join(o.Out, "results.jsonl")
	torn := strings.Join(kept, "\n") + "\n" + `{"prompt_id":"two","rep":0,"grade":{"ri`
	if err := os.WriteFile(results, []byte(torn), 0o644); err != nil {
		t.Fatal(err)
	}
	s2 := &script{}
	o.Model.Binding.Model = s2.model()
	sum, res := run(t, o)
	if s2.n("ok") != 1 || s2.n("wrong") != 1 || s2.n("two") != 2*2 {
		t.Errorf("resumed calls: %v", s2.calls)
	}
	if sum.Counts.Before != 2 || sum.Counts.OK+sum.Counts.Truncated != 8 {
		t.Errorf("counts: %+v", sum.Counts)
	}
	if len(res.Rows) != 10 || len(byID(res.Rows, rowID)) != 10 || res.Torn != 1 {
		t.Fatalf("after resume, %d rows (%d distinct)", len(res.Rows), len(byID(res.Rows, rowID)))
	}
	// The torn fragment stays on a line of its own: 2 kept + 1 torn + 8 new.
	if n := lines(t, results); n != 11 {
		t.Errorf("%d lines", n)
	}
	// Nothing left: a third run calls nothing.
	s3 := &script{}
	o.Model.Binding.Model = s3.model()
	sum, _ = run(t, o)
	if len(s3.calls) != 0 || sum.Counts.Before != 10 {
		t.Errorf("a finished run ran again: %v %+v", s3.calls, sum.Counts)
	}
}

func TestSpendGuard(t *testing.T) {
	s := &script{}
	o := options(t, s.model())
	o.Cases = casesOf("ok", "wrong", "two", "truncate")
	o.Concurrency = 1
	o.Reps = 3
	// $0.00125 a case, one at a time: the third takes it past the ceiling.
	o.MaxUSD = 0.003
	sum, res := run(t, o)
	if sum.Stopped != runner.StoppedMaxUSD || sum.Counts.NotRun != 9 || len(res.Rows) != 3 {
		t.Fatalf("stopped %q with %d rows, counts %+v", sum.Stopped, len(res.Rows), sum.Counts)
	}
	if sum.Spend.BilledUSD < o.MaxUSD || sum.Spend.MaxUSD != o.MaxUSD {
		t.Errorf("spend %+v", sum.Spend)
	}
	// The ceiling covers the directory: a second run starts nothing.
	s2 := &script{}
	o.Model.Binding.Model = s2.model()
	sum, _ = run(t, o)
	if sum.Stopped != runner.StoppedMaxUSD || len(s2.calls) != 0 {
		t.Errorf("a second run under a spent ceiling: %q, %v", sum.Stopped, s2.calls)
	}
	// Raised, it resumes.
	o.MaxUSD = 1
	sum, res = run(t, o)
	if sum.Stopped != runner.NotStopped || len(res.Rows) != 12 {
		t.Errorf("raised: %q, %d rows", sum.Stopped, len(res.Rows))
	}
}

func TestOnly(t *testing.T) {
	s := &script{}
	o := options(t, s.model())
	o.Only = []string{"two", "ok"}
	sum, res := run(t, o)
	if len(res.Rows) != 2 || sum.Counts.Cases != 2 || s.n("wrong") != 0 {
		t.Fatalf("only: %+v", res.Rows)
	}
	o.Only = []string{"nope"}
	if _, err := runner.Run(context.Background(), testEval, o); !errors.Is(err, runner.ErrRefused) {
		t.Errorf("an unknown --only id: %v", err)
	}
}

func TestReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tape.jsonl")
	rec, err := tape.Open(path, tape.Record)
	if err != nil {
		t.Fatal(err)
	}
	s := &script{}
	o := options(t, s.model())
	o.Reps = 2
	o.Tape, o.TapePath = rec, path
	_, recorded := run(t, o)
	_ = rec.Close()

	rp, err := tape.Open(path, tape.Replay)
	if err != nil {
		t.Fatal(err)
	}
	o2 := options(t, nil)
	o2.Reps = 2
	o2.Tape, o2.TapePath = rp, path
	sum, replayed := run(t, o2)
	if len(replayed.Rows) != 10 || len(replayed.Errors) != 0 || !sum.Replay || sum.Spend.BilledUSD != 0 {
		t.Fatalf("replay: %d rows, %+v, %+v", len(replayed.Rows), replayed.Errors, sum.Spend)
	}
	want, got := byID(recorded.Rows, rowID), byID(replayed.Rows, rowID)
	for id, r := range want {
		g := got[id]
		if fmt.Sprint(g.Grade) != fmt.Sprint(r.Grade) || g.BilledUSD != 0 {
			t.Errorf("%s replayed as %+v, recorded %+v", id, g, r)
		}
		// rate2's failed attempts used tokens live; the tape holds only
		// the answer.
		if !strings.HasPrefix(id, "rate2/") && (g.Usage != r.Usage || !approx(g.CostUSD, r.CostUSD)) {
			t.Errorf("%s's usage replayed as %+v, recorded %+v", id, g.Usage, r.Usage)
		}
	}
	// A case the tape lacks is not_recorded, never a call.
	o3 := options(t, nil)
	o3.Cases = casesOf("ok", "auth")
	o3.Tape = rp
	_, res := run(t, o3)
	errs := byID(res.Errors, errID)
	if len(res.Rows) != 1 || errs["auth/0"].FailureClass != runner.FailNotRecorded {
		t.Errorf("not recorded: %+v %+v", res.Rows, res.Errors)
	}
}

func TestHarness(t *testing.T) {
	o := options(t, (&script{}).model())
	sum, _ := run(t, o)
	a, err := runner.HarnessSHA(append(runner.HarnessSources(), runner.Source{Name: "eval/runner-test", FS: testEval.Info().Sources}), testEval.Info().Cases)
	if err != nil || a != sum.HarnessSHA {
		t.Fatalf("HarnessSHA %s, the run's %s (%v)", a, sum.HarnessSHA, err)
	}
	b, _ := runner.HarnessSHA(runner.HarnessSources(), testEval.Info().Cases)
	c, _ := runner.HarnessSHA(runner.HarnessSources(), casesOf("ok"))
	if a == b || b == c {
		t.Error("the hash doesn't cover the eval's sources or its cases")
	}
	o.ExpectHarness = sum.HarnessSHA
	if _, err := runner.Run(context.Background(), testEval, o); err != nil {
		t.Errorf("the matching harness: %v", err)
	}
	o.ExpectHarness = strings.Repeat("0", 64)
	if _, err := runner.Run(context.Background(), testEval, o); !errors.Is(err, runner.ErrHarnessMismatch) {
		t.Errorf("a mismatch: %v", err)
	}
	o.ExpectHarness = ""
	o.Cases = casesOf("ok")
	o.Out = t.TempDir()
	sum2, _ := run(t, o)
	if sum2.HarnessSHA == sum.HarnessSHA {
		t.Error("--cases didn't change the hash")
	}
}

func TestRefusals(t *testing.T) {
	good := options(t, (&script{}).model())
	for name, f := range map[string]func(*runner.Options){
		"no out":       func(o *runner.Options) { o.Out = "" },
		"no reps":      func(o *runner.Options) { o.Reps = 0 },
		"no workers":   func(o *runner.Options) { o.Concurrency = 0 },
		"no timeout":   func(o *runner.Options) { o.Timeout = 0 },
		"negative usd": func(o *runner.Options) { o.MaxUSD = -1 },
		"another role": func(o *runner.Options) { o.Model.Role = evals.RoleAsk },
		"no model":     func(o *runner.Options) { o.Model.Binding.Model = nil },
		"bad cases":    func(o *runner.Options) { o.Cases = []byte(`[{"id":"a"}]`) },
	} {
		o := good
		f(&o)
		if _, err := runner.Run(context.Background(), testEval, o); !errors.Is(err, runner.ErrRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	o := good
	o.Out = filepath.Join(good.Out, "results.jsonl", "x")
	_ = os.WriteFile(filepath.Join(good.Out, "results.jsonl"), nil, 0o644)
	if _, err := runner.Run(context.Background(), testEval, o); err == nil {
		t.Error("an output directory under a file")
	}
}

func TestInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var started atomic.Int64
	m := evaltest.Script(func(c context.Context, r llm.Request) ([]llm.Chunk, error) {
		if started.Add(1) == 2 {
			cancel()
		}
		<-c.Done()
		return nil, c.Err()
	})
	o := options(t, m)
	o.Concurrency = 2
	o.Reps = 3
	sum, err := runner.Run(ctx, testEval, o)
	if err != nil {
		t.Fatal(err)
	}
	res := evaltest.Read(t, o.Out)
	if sum.Stopped != runner.StoppedInterrupted || len(res.Errors) != 0 || len(res.Rows) != 0 || sum.Counts.NotRun != 15 {
		t.Fatalf("interrupted: %q %+v, %d errors", sum.Stopped, sum.Counts, len(res.Errors))
	}
}

func TestProgress(t *testing.T) {
	var b strings.Builder
	var mu sync.Mutex
	w := writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return b.Write(p) })
	m := evaltest.Script(func(ctx context.Context, r llm.Request) ([]llm.Chunk, error) {
		time.Sleep(30 * time.Millisecond)
		return evaltest.Text("yes"), nil
	})
	o := options(t, m)
	o.Concurrency = 1
	o.Progress, o.ProgressEvery = w, 10*time.Millisecond
	run(t, o)
	mu.Lock()
	defer mu.Unlock()
	out := b.String()
	if !strings.Contains(out, "s left") || !strings.Contains(out, "[runner-test] 5/5 done") || !strings.Contains(out, "billed") {
		t.Errorf("progress:\n%s", out)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// A call after one that failed for good calls nothing: the case fails on the
// first.
func TestNoCallAfterAFailure(t *testing.T) {
	s := &script{}
	o := options(t, s.model())
	o.Cases = casesOf("again")
	_, res := run(t, o)
	if len(res.Errors) != 1 || res.Errors[0].FailureClass != runner.FailModel || !strings.Contains(res.Errors[0].Error, "503") {
		t.Fatalf("errors: %+v", res.Errors)
	}
	if s.n("again") != o.Backoff.Tries || res.Errors[0].Calls != 1 {
		t.Errorf("%d attempts and %d calls, want %d and 1", s.n("again"), res.Errors[0].Calls, o.Backoff.Tries)
	}
}

// streamFunc is a model whose stream is the func.
type streamFunc func(ctx context.Context, yield func(llm.Chunk, error) bool)

func (f streamFunc) Stream(ctx context.Context, _ llm.Request) iter.Seq2[llm.Chunk, error] {
	return func(yield func(llm.Chunk, error) bool) { f(ctx, yield) }
}

// A cancelled call's late usage still counts: the case gets a moment to end.
func TestTimeoutCountsLateUsage(t *testing.T) {
	o := options(t, streamFunc(func(ctx context.Context, yield func(llm.Chunk, error) bool) {
		if !yield(llm.Usage{In: 1000}, nil) {
			return
		}
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		if yield(llm.Usage{Out: 50}, nil) {
			yield(nil, ctx.Err())
		}
	}))
	o.Cases = casesOf("ok")
	o.Timeout = 50 * time.Millisecond
	sum, res := run(t, o)
	if len(res.Errors) != 1 || res.Errors[0].FailureClass != runner.FailTimeout {
		t.Fatalf("errors: %+v", res.Errors)
	}
	e := res.Errors[0]
	if e.Usage != (runner.Usage{InputTokens: 1000, OutputTokens: 50}) || !approx(e.BilledUSD, 0.00125) || !approx(sum.Spend.BilledUSD, 0.00125) {
		t.Errorf("the late usage: %+v, summary %+v", e, sum.Spend)
	}
}

// An interrupted case's spend is kept in errors.jsonl, never as a failure:
// a resume counts it toward the ceiling and runs the case again.
func TestInterruptedSpendIsKept(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var started atomic.Int64
	o := options(t, streamFunc(func(c context.Context, yield func(llm.Chunk, error) bool) {
		if !yield(evaltest.Usage, nil) {
			return
		}
		if started.Add(1) == 2 {
			cancel()
		}
		<-c.Done()
		yield(nil, c.Err())
	}))
	o.Cases = casesOf("ok", "wrong")
	o.Concurrency = 2
	sum, err := runner.Run(ctx, testEval, o)
	if err != nil {
		t.Fatal(err)
	}
	res := evaltest.Read(t, o.Out)
	if sum.Stopped != runner.StoppedInterrupted || sum.Counts.Errors != 0 || len(res.Rows) != 0 || len(res.Errors) != 2 {
		t.Fatalf("interrupted: %q %+v, %+v", sum.Stopped, sum.Counts, res.Errors)
	}
	for _, e := range res.Errors {
		if e.FailureClass != runner.FailInterrupted || !approx(e.BilledUSD, 0.00125) || !approx(e.CostUSD, 0.00125) {
			t.Errorf("interrupted row: %+v", e)
		}
	}
	if !approx(sum.Spend.BilledUSD, 0.0025) || !approx(sum.Spend.CostUSD, 0.0025) {
		t.Errorf("spend: %+v", sum.Spend)
	}
	// A run that starts nothing reports the same spend, read back.
	done, stop := context.WithCancel(context.Background())
	stop()
	again, err := runner.Run(done, testEval, o)
	if err != nil || !approx(again.Spend.BilledUSD, sum.Spend.BilledUSD) || !approx(again.Spend.CostUSD, sum.Spend.CostUSD) {
		t.Errorf("read back: %v %+v, want %+v", err, again.Spend, sum.Spend)
	}
	// The resume runs both and adds their spend.
	o.Model.Binding.Model = (&script{}).model()
	sum, res = run(t, o)
	if len(res.Rows) != 2 || sum.Counts.Before != 0 || !approx(sum.Spend.BilledUSD, 0.005) {
		t.Errorf("resumed: %d rows, %+v, %+v", len(res.Rows), sum.Counts, sum.Spend)
	}
}

// A directory's rows are its first run's: another harness, cases file or
// model is refused, as are rows with no run.json; a directory with no rows
// takes any.
func TestResumeKeepsOneIdentity(t *testing.T) {
	o := options(t, (&script{}).model())
	o.Cases = casesOf("ok")
	run(t, o)
	for name, f := range map[string]func(*runner.Options){
		"another model":    func(o *runner.Options) { o.Model.Name = "claude-sonnet-5-5" },
		"another cases":    func(o *runner.Options) { o.Cases = casesOf("ok", "wrong") },
		"another provider": func(o *runner.Options) { o.Model.Provider = "openai" },
	} {
		changed := o
		f(&changed)
		_, err := runner.Run(context.Background(), testEval, changed)
		if !errors.Is(err, runner.ErrRefused) || !strings.Contains(err.Error(), "use a new --out") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The same identity resumes.
	if sum, _ := run(t, o); sum.Counts.Before != 1 {
		t.Errorf("the same run: %+v", sum.Counts)
	}
	// Rows with no run.json are refused.
	runJSON := filepath.Join(o.Out, "run.json")
	if err := os.Remove(runJSON); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), testEval, o); !errors.Is(err, runner.ErrRefused) || !strings.Contains(err.Error(), "no run.json") {
		t.Errorf("no run.json: %v", err)
	}
	// A run.json that doesn't read is refused.
	_ = os.WriteFile(runJSON, []byte("{"), 0o644)
	if _, err := runner.Run(context.Background(), testEval, o); !errors.Is(err, runner.ErrRefused) {
		t.Errorf("a torn run.json: %v", err)
	}
	// No rows: another run takes the directory.
	empty := options(t, (&script{}).model())
	empty.Cases = casesOf("ok")
	_ = os.WriteFile(filepath.Join(empty.Out, "run.json"), []byte(`{"eval":"other"}`), 0o644)
	if sum, _ := run(t, empty); sum.Eval != "runner-test" {
		t.Errorf("an empty directory: %+v", sum.Identity)
	}
	raw, _ := os.ReadFile(filepath.Join(empty.Out, "run.json"))
	var id runner.Identity
	if err := json.Unmarshal(raw, &id); err != nil || id.Eval != "runner-test" || id.Model != "claude-haiku-5-5" || len(id.HarnessSHA) != 64 {
		t.Errorf("run.json: %v %s", err, raw)
	}
}
