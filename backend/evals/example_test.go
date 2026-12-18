package evals_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing/fstest"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/evals/evaltest"
	"github.com/helixdb/helix-foundry/backend/evals/models"
	"github.com/helixdb/helix-foundry/backend/evals/runner"
)

// greeting is an in-memory eval: the model is asked to greet a name, and
// the grade is whether the reply names it.
var greeting = evals.Define(evals.Spec[struct{ Name string }, struct{ Want string }, string]{
	Name:        "greeting",
	Description: "Greets a person by name.",
	Target:      evals.TargetSystemPrompt,
	Role:        evals.RoleExtract,
	Metrics:     []evals.Metric{{ID: "names_them", Kind: evals.Binary}},
	Cases: []byte(`[
		{"id": "ada", "prompt": "Greet Ada", "tags": ["short"], "input": {"Name": "Ada"}, "gold": {"Want": "Ada"}},
		{"id": "alan", "prompt": "Greet Alan", "tags": ["short"], "input": {"Name": "Alan"}, "gold": {"Want": "Alan"}}
	]`),
	Sources: fstest.MapFS{"greeting.go": {Data: []byte("package greeting")}},
	Run: func(ctx context.Context, b llm.Binding, in struct{ Name string }) (string, error) {
		a, err := evals.Collect(ctx, b.Model, llm.Request{
			System:    "Greet the person.",
			Messages:  []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: in.Name}}}},
			MaxOutput: b.MaxOutput,
		})
		return a.Text(), err
	},
	Grade: func(_ struct{ Name string }, gold struct{ Want string }, out string) evals.Grade {
		score := 0.0
		if strings.Contains(out, gold.Want) {
			score = 1
		}
		return evals.Grade{Scores: map[string]float64{"names_them": score}}
	},
})

func Example() {
	dir, _ := os.MkdirTemp("", "greeting")
	defer func() { _ = os.RemoveAll(dir) }()
	catalog, _ := ai.VendoredCatalog()
	// The extract role on Anthropic's hosted default, with no client: a
	// scripted model that greets everyone as Ada stands in for it.
	bound, _ := models.Bind(models.Config{Provider: models.Anthropic, Replay: true}, catalog, evals.RoleExtract)
	bound.Binding.Model = evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) {
		return evaltest.Text("Hello, Ada!"), nil
	})
	sum, err := runner.Run(context.Background(), greeting, runner.Options{
		Out: dir, Reps: 2, Concurrency: 2, Timeout: time.Minute, Model: bound, Harness: runner.HarnessSources(),
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(sum.Model, sum.Counts.OK, "scored,", sum.Counts.Errors, "errors")
	raw, _ := os.ReadFile(filepath.Join(dir, "results.jsonl"))
	var rows []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		var r runner.Row
		_ = json.Unmarshal([]byte(line), &r)
		rows = append(rows, fmt.Sprintf("%s rep %d: names_them=%v", r.PromptID, r.Rep, r.Grade["names_them"]))
	}
	slices.Sort(rows)
	fmt.Println(strings.Join(rows, "\n"))
	// Output:
	// claude-haiku-5-5 4 scored, 0 errors
	// ada rep 0: names_them=1
	// ada rep 1: names_them=1
	// alan rep 0: names_them=0
	// alan rep 1: names_them=0
}
