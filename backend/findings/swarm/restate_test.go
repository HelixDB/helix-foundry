package swarm

import (
	"context"
	"strings"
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

// An insight showing only what a routed signal's words already show is refused, and the model may propose again.
func TestAnInsightThatRestatesItsSignalIsRefused(t *testing.T) {
	res := restateRun(t, 412, restating(), signalProposal())
	rep := res.Agents[0]
	if len(rep.Refused) != 1 || rep.Refused[0] != "restates_signal" || !strings.Contains(rep.Refusal, "s1") {
		t.Fatalf("refused %v: %s", rep.Refused, rep.Refusal)
	}
	if len(res.Proposals) != 1 || res.Proposals[0].Candidate.Proof.Text.Template != "agent.change" {
		t.Fatalf("%d proposals", len(res.Proposals))
	}
}

// A number the signal does not show (here the signal counts 7), or a decision, is not a restatement.
func TestAnInsightWithAnotherNumberIsKept(t *testing.T) {
	if res := restateRun(t, 7, restating()); len(res.Proposals) != 1 || len(res.Agents[0].Refused) != 0 {
		t.Fatalf("%d proposals, refused %v", len(res.Proposals), res.Agents[0].Refused)
	}
}

// The same share found again over other counts is a restatement; another share is not.
func TestAnInsightThatFindsTheSignalsShareAgainIsRefused(t *testing.T) {
	text := func(part, total, share string) findings.Rendered {
		num := func(s string) findings.Value { return findings.Num{D: decimal.RequireFromString(s)} }
		return findings.Rendered{Template: "agent.share", Slots: map[string]findings.Slot{
			"part": {V: num(part), Unit: findings.UnitCount{Type: "Contact"}}, "total": {V: num(total), Unit: findings.UnitCount{Type: "Contact"}},
			"share": {V: num(share), Unit: findings.UnitPercent{}}}}
	}
	sig := flagSignal(t)
	sig.Text = text("40", "159", "0.2512")
	sigs := map[string]findings.Signal{"s1": sig}
	c := findings.Candidate{Signals: []findings.SignalID{sig.ID()}, Body: findings.Insight{}, Proof: findings.Proof{Text: text("93", "371", "0.25067")}}
	if h, restates := restatesSignal(c, sigs); !restates || h != "s1" {
		t.Fatalf("25.1%% again: %q %v", h, restates)
	}
	c.Proof.Text = text("93", "371", "0.2807")
	if _, restates := restatesSignal(c, sigs); restates {
		t.Fatal("another share")
	}
}

func TestARestatementIsOnlyAnInsightOrAChange(t *testing.T) {
	sig := flagSignal(t)
	sig.Text = countText(1)
	sigs := map[string]findings.Signal{"s1": sig}
	c := findings.Candidate{Signals: []findings.SignalID{sig.ID()}, Body: findings.Decision{},
		Proof: findings.Proof{Text: countText(1)}}
	if h, restates := restatesSignal(c, sigs); restates {
		t.Fatalf("a decision restates %s", h)
	}
	c.Body = findings.Insight{}
	if h, restates := restatesSignal(c, sigs); !restates || h != "s1" {
		t.Fatalf("%q %v", h, restates)
	}
	c.Signals = nil
	if _, restates := restatesSignal(c, sigs); restates {
		t.Fatal("it cites no signal")
	}
}
