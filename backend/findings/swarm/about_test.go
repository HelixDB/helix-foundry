package swarm

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A decision that rests on a rule's flag says so in its words and its family, whatever the model called it.

// countDecision is popDecision worded by agent.count, with the model naming the type where the rule belongs.
func countDecision(floor string) obj {
	d := popDecision(nil)
	total := ref("r2", "/result/total/results/count")
	d["template"] = "agent.count"
	d["slots"] = obj{"n": obj{"operand": total, "type": "Invoice"}, "what": obj{"name": obj{"kind": "type", "name": "Invoice"}}}
	d["claims"].([]any)[0].(obj)["at_least"] = obj{"const": floor}
	return d
}

func TestADecisionNamesTheRuleItsExplainProves(t *testing.T) {
	w := counterWorld(t, true)
	env, in := counterEnv(t, w, counterAsk(t, countDecision("n_min")), counterGoal)
	res, err := RunSwarm(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := decisionOf(t, res)
	words := sentence(v.Candidate.Proof.Text.Segments(findings.PlainNames{}))
	if !strings.Contains(words, "late_payer") || strings.Count(words, "Invoice") != 1 {
		t.Fatalf("the rule is named in place of the type: %q", words)
	}
	if v.Candidate.Family != model.FamilyFlags || v.Candidate.Tab != findings.FamilyTab(model.FamilyFlags) {
		t.Fatalf("family %s tab %s", v.Candidate.Family, v.Candidate.Tab)
	}
}

// The family is the gate's to refuse: a claim naming a threshold of the model's own family keeps that family, and the
// words still name the rule.
func TestTheFamilyStaysWhereTheGateRefusesTheNewOne(t *testing.T) {
	w := counterWorld(t, true)
	env, in := counterEnv(t, w, counterAsk(t, countDecision("outlier.groups")), counterGoal)
	res, err := RunSwarm(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := decisionOf(t, res)
	if v.Candidate.Family != model.FamilyOutlier || !strings.Contains(sentence(v.Candidate.Proof.Text.Segments(findings.PlainNames{})), "late_payer") {
		t.Fatalf("family %s: %q", v.Candidate.Family, sentence(v.Candidate.Proof.Text.Segments(findings.PlainNames{})))
	}
}

// With no explain behind it a decision keeps what the model wrote.
func TestADecisionWithoutAnExplainKeepsItsWords(t *testing.T) {
	w := counterWorld(t, false)
	env, in := counterEnv(t, w, counterAsk(t, countDecision("n_min")), counterGoal)
	res, err := RunSwarm(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := decisionOf(t, res)
	if got := sentence(v.Candidate.Proof.Text.Segments(findings.PlainNames{})); strings.Contains(got, "late_payer") || v.Candidate.Family != model.FamilyOutlier {
		t.Fatalf("%s: %q", v.Candidate.Family, got)
	}
}

func TestRestsOnRule(t *testing.T) {
	explain := func(pred string) json.RawMessage {
		return json.RawMessage(`{"kind":"explain","root":0,"steps":[{"pred":"` + pred + `","args":[{"type":"Invoice","id":"i1"}],"via":"derived"}]}`)
	}
	proof := func(preds ...string) findings.Candidate {
		var p findings.Proof
		var d findings.Decision
		for i, pred := range preds {
			id, ev := findings.ClaimID("c"+string(rune('1'+i))), findings.EvidenceID("x"+string(rune('1'+i)))
			p.Claims = append(p.Claims, findings.Named[findings.Claim]{ID: id, V: findings.Holds{E: ev}})
			p.Evidence = append(p.Evidence, findings.Evidence{ID: ev, Answer: explain(pred)})
			p.Why = append(p.Why, findings.WhyChain{Claim: id, Evidence: ev})
			d.RestsOn = append(d.RestsOn, id)
		}
		return findings.Candidate{Proof: p, Body: d}
	}
	for name, tt := range map[string]struct {
		c    findings.Candidate
		want string
	}{
		"one derived rule":    {proof("derived:late_payer"), "late_payer"},
		"the same one twice":  {proof("derived:late_payer", "derived:late_payer"), "late_payer"},
		"two rules":           {proof("derived:late_payer", "derived:big"), ""},
		"a constraint":        {proof("violation:late"), ""},
		"a rule and a flag":   {proof("derived:late_payer", "violation:late"), ""},
		"no Holds claim":      {findings.Candidate{Body: findings.Decision{}}, ""},
		"an insight":          {findings.Candidate{Body: findings.Insight{}}, ""},
		"a claim with no why": {func() findings.Candidate { c := proof("derived:big"); c.Proof.Why = nil; return c }(), ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got, ok := restsOnRule(tt.c); got != tt.want || ok != (tt.want != "") {
				t.Fatalf("%q %v", got, ok)
			}
		})
	}
}
