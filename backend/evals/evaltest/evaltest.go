// Package evaltest runs an eval end to end in a test, on a scripted model:
// the runner, its rows and traces, exactly as the CLI runs it, but with no
// provider, key or network.
//
//	res := evaltest.Run(t, titles.Eval, evaltest.Script(func(_ context.Context, r llm.Request) ([]llm.Chunk, error) {
//		return evaltest.Tool("set_title", `{"title":"Overdue invoices by customer"}`), nil
//	}))
//	// res.Rows: one per case, graded; res.Errors: none.
package evaltest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"iter"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/evals/models"
	"github.com/helixdb/helix-foundry/backend/evals/runner"
)

// Script is a model whose every call's answer is the func's: its chunks
// streamed in order, then its error, if any.
type Script func(ctx context.Context, r llm.Request) ([]llm.Chunk, error)

// Stream streams s's answer to r.
func (s Script) Stream(ctx context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	return func(yield func(llm.Chunk, error) bool) {
		chunks, err := s(ctx, r)
		for _, c := range chunks {
			if !yield(c, nil) {
				return
			}
		}
		if err != nil {
			yield(nil, err)
		}
	}
}

// Usage is what Text's and Tool's answers say they used.
var Usage = llm.Usage{In: 1000, Out: 50}

// Text is an answer of text s.
func Text(s string) []llm.Chunk {
	return []llm.Chunk{llm.TextDelta{Text: s}, llm.Text{Text: s}, Usage, llm.Stop{Reason: llm.StopEnd}}
}

// Tool is an answer that calls tool with input (JSON).
func Tool(tool, input string) []llm.Chunk {
	return []llm.Chunk{llm.ToolUse{ID: "toolu_" + tool, Name: tool, Input: json.RawMessage(input)}, Usage, llm.Stop{Reason: llm.StopToolUse}}
}

// Result is a run's files, read back.
type Result struct {
	Dir     string
	Rows    []runner.Row
	Errors  []runner.ErrorRow
	Summary runner.Summary
	// Torn are lines of either file that didn't read: a crash's, never a
	// whole run's.
	Torn int
}

// Calls counts a model's calls, for a test that asserts how many it made.
type Calls struct {
	Model llm.Model
	n     atomic.Int64
}

// Stream counts the call and makes it.
func (c *Calls) Stream(ctx context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	c.n.Add(1)
	return c.Model.Stream(ctx, r)
}

// N is how many calls it made.
func (c *Calls) N() int { return int(c.n.Load()) }

// Bound is e's role bound as the CLI binds it on Anthropic's hosted
// default, with m as its model.
func Bound(t testing.TB, e evals.Eval, m llm.Model) models.Bound {
	t.Helper()
	catalog, err := ai.VendoredCatalog()
	if err != nil {
		t.Fatal(err)
	}
	b, err := models.Bind(models.Config{Provider: models.Anthropic, Replay: true}, catalog, e.Info().Role)
	if err != nil {
		t.Fatal(err)
	}
	b.Binding.Model = m
	return b
}

// Run runs e's cases on m into a temporary directory (one rep, two at a
// time, 30 s a case) and reads back what it wrote; opts change the options
// first. A refused run fails the test.
func Run(t testing.TB, e evals.Eval, m llm.Model, opts ...func(*runner.Options)) Result {
	t.Helper()
	o := runner.Options{
		Out: t.TempDir(), Reps: 1, Concurrency: 2, Timeout: 30 * time.Second,
		Harness: runner.HarnessSources(), Model: Bound(t, e, m), Progress: io.Discard,
		Backoff: runner.Backoff{Base: time.Millisecond, Max: 5 * time.Millisecond, Tries: 3},
	}
	for _, f := range opts {
		f(&o)
	}
	sum, err := runner.Run(context.Background(), e, o)
	if err != nil {
		t.Fatalf("run %s: %v", e.Info().Name, err)
	}
	res := Read(t, o.Out)
	if res.Torn > 0 {
		t.Fatalf("run %s left %d lines that don't read", e.Info().Name, res.Torn)
	}
	res.Summary = sum
	return res
}

// Read reads a run directory's rows and errors.
func Read(t testing.TB, dir string) Result {
	t.Helper()
	res := Result{Dir: dir}
	res.Torn = readLines(t, filepath.Join(dir, "results.jsonl"), &res.Rows) +
		readLines(t, filepath.Join(dir, "errors.jsonl"), &res.Errors)
	return res
}

func readLines[T any](t testing.TB, path string, out *[]T) (torn int) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for line := range bytes.SplitSeq(raw, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var v T
		if json.Unmarshal(line, &v) != nil {
			torn++
			continue
		}
		*out = append(*out, v)
	}
	return torn
}

// Trace reads a (case, rep)'s trace.
func Trace(t testing.TB, dir, id string, rep int) []runner.Turn {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "traces", id+"_rep"+strconv.Itoa(rep)+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var turns []runner.Turn
	if err := json.Unmarshal(raw, &turns); err != nil {
		t.Fatal(err)
	}
	return turns
}
