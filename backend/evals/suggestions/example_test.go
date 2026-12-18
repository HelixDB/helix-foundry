package suggestions_test

import (
	"context"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/automation/suggest"
	"github.com/helixdb/helix-foundry/backend/evals/evaltest"
	"github.com/helixdb/helix-foundry/backend/evals/suggestions"
)

// A case runs the worker's request on the model and grades its one answer:
// here a model that writes text instead of calling suggest_for_founder.
func Example() {
	cases, _ := suggestions.Eval.Load(suggestions.Eval.Info().Cases)
	model := evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) {
		return evaltest.Text("Ask about your accounts."), nil
	})
	out, _ := cases[0].Run(context.Background(), llm.Binding{Model: model})
	g, err := cases[0].Grade(out)
	fmt.Println(cases[0].ID, err)
	fmt.Println("pass", g.Scores["pass"], "parses", g.Scores["parses"])
	fmt.Println(g.Explanation["parses"] == "no "+suggest.ToolName+" call")
	// Output:
	// sales-crm-01-brightwater <nil>
	// pass 0 parses 0
	// true
}
