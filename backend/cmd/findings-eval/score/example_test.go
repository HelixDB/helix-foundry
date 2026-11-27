package score_test

import (
	"fmt"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
)

func ExampleScoreLeads() {
	s := score.ScoreLeads([]string{"a.example", "b.example", "z.example"}, []string{"a.example", "b.example", "c.example"})
	fmt.Printf("precision %.2f, recall %.2f, missed %v, spurious %v\n", s.Precision, s.Recall, s.Missed, s.Spurious)
	// Output: precision 0.67, recall 0.67, missed [c.example], spurious [z.example]
}

func ExampleChurn() {
	first := []string{"f1", "f2", "f3", "f4"}
	again := []string{"f1", "f2", "f3", "f5"}
	fmt.Printf("%.0f%%\n", 100*score.Churn([][]string{first, again}))
	// Output: 50%
}

func ExamplePrint() {
	rows := []score.Row{score.Verdict("Gate mutation", "100%", "2626/2626", true), score.Waiting("Planted Acme", "10/10", "not recorded yet")}
	score.Print(stdout{}, rows)
	// Output:
	// gate           threshold (plan §14)  measured          result
	// -------------  --------------------  ----------------  ------
	// Gate mutation  100%                  2626/2626         PASS
	// Planted Acme   10/10                 not recorded yet  PENDING
	//
	// 1 pass, 0 fail, 1 pending
}

type stdout struct{}

func (stdout) Write(p []byte) (int, error) { fmt.Print(string(p)); return len(p), nil }
