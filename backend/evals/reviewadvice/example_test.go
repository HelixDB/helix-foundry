package reviewadvice_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/evals/evaltest"
	"github.com/helixdb/helix-foundry/backend/evals/models"
	"github.com/helixdb/helix-foundry/backend/evals/reviewadvice"
	"github.com/helixdb/helix-foundry/backend/evals/runner"
	ra "github.com/helixdb/helix-foundry/backend/reviewadvice"
)

// A model that leaves every card to the person passes a card whose gold
// abstains (too few quotes to tell) and fails one a quote settles.
func Example() {
	dir, _ := os.MkdirTemp("", "review-advice")
	defer func() { _ = os.RemoveAll(dir) }()
	catalog, _ := ai.VendoredCatalog()
	bound, _ := models.Bind(models.Config{Provider: models.Anthropic, Replay: true}, catalog, evals.RoleVerify)
	bound.Binding.Model = evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) {
		var advice []string
		for i := range ra.MaxCards {
			advice = append(advice, fmt.Sprintf(`{"card":"c%d","choice":null,"rationale":"","cites":[]}`, i+1))
		}
		return evaltest.Tool(ra.ToolName, `{"advice":[`+strings.Join(advice, ",")+`]}`), nil
	})
	_, err := runner.Run(context.Background(), reviewadvice.Eval, runner.Options{
		Out: dir, Reps: 1, Concurrency: 1, Timeout: time.Minute, Model: bound, Harness: runner.HarnessSources(),
		Only: []string{"few-seats", "tied-acme-freight"}, Progress: io.Discard,
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "results.jsonl"))
	var rows []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		var r runner.Row
		_ = json.Unmarshal([]byte(line), &r)
		rows = append(rows, fmt.Sprintf("%s pass=%v pick_correct=%v", r.PromptID, r.Grade["pass"], r.Grade["pick_correct"]))
	}
	slices.Sort(rows)
	fmt.Println(strings.Join(rows, "\n"))
	// Output:
	// few-seats pass=1 pick_correct=1
	// tied-acme-freight pass=0 pick_correct=0
}
