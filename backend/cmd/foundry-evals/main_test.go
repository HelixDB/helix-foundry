package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/evals/evaltest"
	"github.com/helixdb/helix-foundry/backend/evals/models"
	"github.com/helixdb/helix-foundry/backend/evals/runner"
	"github.com/helixdb/helix-foundry/backend/evals/tape"
)

var fake = evals.Define(evals.Spec[struct{ Q string }, struct{}, string]{
	Name: "cli-fake", Description: "The CLI's test eval.", Target: evals.TargetSystemPrompt, Role: evals.RoleExtract,
	Metrics: []evals.Metric{{ID: "said", Kind: evals.Binary}},
	Cases:   []byte(`[{"id":"a","prompt":"a","tags":["s"],"input":{"Q":"a"}},{"id":"b","prompt":"b","tags":["s"],"input":{"Q":"b"}}]`),
	Sources: fstest.MapFS{"fake.go": {Data: []byte("package fake")}},
	Run: func(ctx context.Context, b llm.Binding, in struct{ Q string }) (string, error) {
		a, err := evals.Collect(ctx, b.Model, llm.Request{Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: in.Q}}}}, MaxOutput: b.MaxOutput})
		return a.Text(), err
	},
	Grade: func(_ struct{ Q string }, _ struct{}, out string) evals.Grade {
		return evals.Grade{Scores: map[string]float64{"said": map[bool]float64{true: 1, false: 0}[out != ""]}}
	},
})

func init() { register(fake) }

func env(vars map[string]string) func(string) string { return func(k string) string { return vars[k] } }

func TestRegister(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a name registered twice")
		}
	}()
	register(fake)
}

func TestParse(t *testing.T) {
	c, err := ai.VendoredCatalog()
	if err != nil {
		t.Fatal(err)
	}
	keys := env(map[string]string{"ANTHROPIC_API_KEY": "ak", "OPENAI_API_KEY": "ok"})
	got, err := parse([]string{"cli-fake", "--out", "d", "--max-usd", "2.5"}, c, keys)
	if err != nil {
		t.Fatal(err)
	}
	if got.out != "d" || got.maxUSD != 2.5 || got.reps != 1 || got.concurrency != 4 || got.timeout != 5*time.Minute ||
		got.progress != 30*time.Second || got.provider != models.Anthropic || got.key != "ak" || got.replay || got.eval != fake {
		t.Errorf("defaults: %+v", got)
	}
	openai, _ := models.Default(models.OpenAI, evals.RoleAsk)
	got, err = parse([]string{"cli-fake", "--out", "d", "--max-usd", "1", "--model", openai, "--reps", "3", "--concurrency", "2",
		"--timeout", "1m", "--only", "a, b,a,", "--cases", "c.json", "--expect-harness", "abc", "--tape", "t.jsonl", "--progress", "5s"}, c, keys)
	if err != nil {
		t.Fatal(err)
	}
	if got.provider != models.OpenAI || got.key != "ok" || got.model != openai || got.reps != 3 || got.concurrency != 2 || got.timeout != time.Minute ||
		!slices.Equal(got.only, []string{"a", "b"}) || got.casesPath != "c.json" || got.expectHarness != "abc" || got.tapePath != "t.jsonl" || got.progress != 5*time.Second {
		t.Errorf("flags: %+v", got)
	}
	got, err = parse([]string{"cli-fake", "--out", "d", "--tape", "t", "--replay"}, c, env(nil))
	if err != nil || !got.replay || got.key != "" || got.maxUSD != 0 {
		t.Errorf("replay needs no key or ceiling: %v %+v", err, got)
	}
	got, err = parse([]string{"cli-fake", "--out", "d", "--max-usd", "1", "--provider", "openai"}, c, keys)
	if err != nil || got.provider != models.OpenAI {
		t.Errorf("--provider: %v %+v", err, got)
	}
	for name, args := range map[string][]string{
		"no eval":          {},
		"a flag first":     {"--out", "d"},
		"unknown eval":     {"nope", "--out", "d", "--max-usd", "1"},
		"unknown flag":     {"cli-fake", "--out", "d", "--max-usd", "1", "--fast"},
		"stray argument":   {"cli-fake", "--out", "d", "--max-usd", "1", "extra"},
		"no out":           {"cli-fake", "--max-usd", "1"},
		"no ceiling":       {"cli-fake", "--out", "d"},
		"negative ceiling": {"cli-fake", "--out", "d", "--max-usd", "-1", "--tape", "t", "--replay"},
		"no reps":          {"cli-fake", "--out", "d", "--max-usd", "1", "--reps", "0"},
		"no workers":       {"cli-fake", "--out", "d", "--max-usd", "1", "--concurrency", "0"},
		"no timeout":       {"cli-fake", "--out", "d", "--max-usd", "1", "--timeout", "0s"},
		"replay, no tape":  {"cli-fake", "--out", "d", "--replay"},
		"bad provider":     {"cli-fake", "--out", "d", "--max-usd", "1", "--provider", "bedrock"},
		"uncatalogued":     {"cli-fake", "--out", "d", "--max-usd", "1", "--model", "made-up-model"},
	} {
		if _, err := parse(args, c, keys); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	if _, err := parse([]string{"cli-fake", "--out", "d", "--max-usd", "1"}, c, env(nil)); err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
		t.Errorf("no key: %v", err)
	}
}

func cli(t *testing.T, vars map[string]string, args ...string) (int, string, string) {
	t.Helper()
	var out, errs strings.Builder
	code := run(context.Background(), args, &out, &errs, env(vars))
	return code, out.String(), errs.String()
}

func TestHelpAndList(t *testing.T) {
	if code, out, _ := cli(t, nil, "--help"); code != exitOK || !strings.Contains(out, "exit codes:") {
		t.Errorf("help: %d %q", code, out)
	}
	if code, out, _ := cli(t, nil, "list"); code != exitOK || !strings.Contains(out, "cli-fake") || !strings.Contains(out, "extract") {
		t.Errorf("list: %d %q", code, out)
	}
	if code, _, errs := cli(t, nil, "cli-fake"); code != exitRefused || !strings.Contains(errs, "usage:") {
		t.Errorf("no flags: %d %q", code, errs)
	}
}

// record tapes the fake's cases as the CLI's replay will look them up.
func record(t *testing.T) string {
	t.Helper()
	c, _ := ai.VendoredCatalog()
	bound, err := models.Bind(models.Config{Provider: models.Anthropic, Replay: true}, c, evals.RoleExtract)
	if err != nil {
		t.Fatal(err)
	}
	bound.Binding.Model = evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) { return evaltest.Text("hi"), nil })
	path := filepath.Join(t.TempDir(), "tape.jsonl")
	tp, err := tape.Open(path, tape.Record)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tp.Close() }()
	if _, err := runner.Run(context.Background(), fake, runner.Options{
		Out: t.TempDir(), Reps: 2, Concurrency: 1, Timeout: time.Minute, Model: bound, Tape: tp, Harness: runner.HarnessSources(), Progress: io.Discard,
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReplayRun(t *testing.T) {
	path := record(t)
	dir := t.TempDir()
	code, out, errs := cli(t, nil, "cli-fake", "--out", dir, "--tape", path, "--replay", "--reps", "2")
	if code != exitOK || !strings.Contains(out, "cli-fake: 4 scored (0 truncated), 0 errors, 0 not run; $0.0000 billed") {
		t.Fatalf("replay: %d %q %q", code, out, errs)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "summary.json"))
	sha := between(string(raw), `"harness_sha": "`, `"`)
	if len(sha) != 64 {
		t.Fatalf("summary.json: %s", raw)
	}
	// Run again with the hash it recorded: resumes, nothing to do.
	if code, _, errs := cli(t, nil, "cli-fake", "--out", dir, "--tape", path, "--replay", "--reps", "2", "--expect-harness", sha); code != exitOK {
		t.Errorf("--expect-harness its own hash: %d %q", code, errs)
	}
	if code, _, errs := cli(t, nil, "cli-fake", "--out", dir, "--tape", path, "--replay", "--expect-harness", strings.Repeat("0", 64)); code != exitRefused || !strings.Contains(errs, "mismatch") {
		t.Errorf("--expect-harness another hash: %d %q", code, errs)
	}
	// A rep the tape lacks is a harness error: exit 1.
	if code, _, _ := cli(t, nil, "cli-fake", "--out", t.TempDir(), "--tape", path, "--replay", "--reps", "3"); code != exitUnscored {
		t.Errorf("a rep not recorded: %d", code)
	}
	cases := filepath.Join(t.TempDir(), "cases.json")
	_ = os.WriteFile(cases, []byte(`[{"id":"a","prompt":"a","tags":["s"],"input":{"Q":"a"}}]`), 0o644)
	if code, out, _ := cli(t, nil, "cli-fake", "--out", t.TempDir(), "--tape", path, "--replay", "--cases", cases, "--only", "a"); code != exitOK || !strings.Contains(out, "1 scored") {
		t.Errorf("--cases: %d %q", code, out)
	}
	for name, args := range map[string][]string{
		"missing cases": {"--cases", filepath.Join(t.TempDir(), "none.json")},
		"bad cases":     {"--cases", path},
		"unknown only":  {"--only", "zzz"},
		"missing tape":  {"--tape", filepath.Join(t.TempDir(), "none.jsonl")},
	} {
		base := []string{"cli-fake", "--out", t.TempDir(), "--tape", path, "--replay"}
		if code, _, _ := cli(t, nil, append(base, args...)...); code != exitRefused {
			t.Errorf("%s: %d", name, code)
		}
	}
}

func TestOutUnderAFile(t *testing.T) {
	path := record(t)
	file := filepath.Join(t.TempDir(), "f")
	_ = os.WriteFile(file, nil, 0o644)
	if code, _, _ := cli(t, nil, "cli-fake", "--out", filepath.Join(file, "x"), "--tape", path, "--replay"); code != exitUnscored {
		t.Errorf("an output directory under a file: %d", code)
	}
}

func between(s, a, b string) string {
	_, rest, ok := strings.Cut(s, a)
	if !ok {
		return ""
	}
	v, _, _ := strings.Cut(rest, b)
	return v
}

func TestExitCode(t *testing.T) {
	for want, sum := range map[int]runner.Summary{
		exitOK:       {},
		exitUnscored: {Counts: runner.Counts{Errors: 1}},
		exitMaxUSD:   {Stopped: runner.StoppedMaxUSD, Counts: runner.Counts{NotRun: 3}},
	} {
		if got := exitCode(sum); got != want {
			t.Errorf("%+v: %d, want %d", sum, got, want)
		}
	}
	if exitCode(runner.Summary{Stopped: runner.StoppedInterrupted}) != exitUnscored || exitCode(runner.Summary{Counts: runner.Counts{NotRun: 1}}) != exitUnscored {
		t.Error("an interrupted run exits 0")
	}
}
