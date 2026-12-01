package swarm

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// restating is an insight whose only number is the routed signal's own count.
func restating() obj {
	n := ref("r1", "/result/count")
	return obj{
		"kind": "insight", "signals": []any{"s1"},
		"claims": []any{
			obj{"kind": "non_empty", "e": "r1"},
			obj{"kind": "min_support", "n": n, "at_least": obj{"const": "n_min"}},
		},
		"template": "agent.count",
		"slots":    obj{"n": obj{"operand": n, "type": "Invoice"}, "what": obj{"name": obj{"kind": "type", "name": "Invoice"}}},
	}
}

// countText is a detector's words for its count: the one slot holds the number.
func countText(n int64) findings.Rendered {
	return findings.Rendered{Template: "agent.count", Slots: map[string]findings.Slot{"n": {V: findings.Num{D: decimal.NewFromInt(n)}}}}
}

func restateRun(t *testing.T, signalCount int64, proposals ...obj) Result {
	t.Helper()
	sig := flagSignal(t)
	sig.Text = countText(signalCount)
	steps := []step{turn(1, 1, use("query", queryCall()))}
	for _, p := range proposals {
		steps = append(steps, turn(1, 1, use("propose", mustJSON(t, p))))
	}
	env, _, _ := testEnv(newWorld(), &scripted{steps: steps}, concede())
	res, err := RunSwarm(context.Background(), env, Input{Signals: scored(sig)})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// An insight whose numbers are a routed signal's own is not refused: it would share that signal's fingerprint, and the plan
// attaches such a candidate to the detector's row, with origin agent and claims unioned (plan line 479), rather than
// refusing it. The model's own allowance of proposals is not spent on it.
func TestAnInsightShowingItsSignalsNumbersIsNotRefused(t *testing.T) {
	res := restateRun(t, 412, restating())
	if rep := res.Agents[0]; len(rep.Refused) != 0 || rep.Stop != StopAnswered {
		t.Fatalf("refused %v: %s (%s)", rep.Refused, rep.Refusal, rep.Stop)
	}
	if len(res.Proposals) != 1 || res.Proposals[0].Candidate.Proof.Text.Template != "agent.count" {
		t.Fatalf("%d proposals", len(res.Proposals))
	}
	if _, ok := res.Proposals[0].Verdict.(findings.Verified); !ok {
		t.Fatalf("%+v", res.Proposals[0].Verdict)
	}
}
