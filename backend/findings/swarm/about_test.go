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

const (
	derivedItem   = `{"pred":"derived:late_payer","args":[{"type":"Invoice","id":"i1"}]}`
	derivedAnswer = `{"kind":"explain","root":0,"steps":[
		{"pred":"derived:late_payer","args":[{"type":"Invoice","id":"i1"}],"via":"derived"},
		{"pred":"link:invoice_for","args":[{"type":"Invoice","id":"i1"},{"type":"Account","id":"acc-1"}],"via":"stated"},
		{"pred":"test:late","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"status = overdue"}]}`
)

// aboutRun is a lens routed an outlier signal that explains the rule, cites it in a decision the model words as it is told
// and ends; the engine confirms the premises' removal when loses.
func aboutRun(t *testing.T, loses bool, floor string, explains bool) findings.Verified {
	t.Helper()
	w := newWorld()
	w.put(json.RawMessage(`{"explain":`+derivedItem+`}`), json.RawMessage(derivedAnswer))
	leaves, err := findings.Leaves(json.RawMessage(derivedAnswer))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range leaves {
		read, _ := findings.ImpactRead(l, "derived:late_payer")
		answer := impactAnswer(false)
		if loses {
			answer = json.RawMessage(`{"kind":"impact","opened":[],"resolved":[],"gained":[],"lost":[{"pred":"derived:late_payer","args":[]}]}`)
		}
		w.put(read, answer)
	}
	d := holdsDecision()
	d["family"] = "outlier"
	d["claims"].([]any)[2].(obj)["at_least"] = obj{"const": floor}
	if !explains {
		// a threshold of its own instead of an explain
		d["claims"] = []any{
			obj{"kind": "non_empty", "e": "r2"},
			obj{"kind": "min_support", "n": ref("r2", "/result/count"), "at_least": obj{"const": floor}},
			obj{"kind": "compare", "l": ref("r2", "/result/count"), "op": ">", "r": obj{"const": "zero"}},
		}
		d["slots"].(obj)["n"] = obj{"operand": ref("r2", "/result/count"), "type": "Invoice"}
		d["decision"].(obj)["rests_on"] = []any{"c3"}
	}
	steps := []step{turn(1, 1, use("explain", `{"items":[`+derivedItem+`]}`)), turn(1, 1, use("query", queryCall()))}
	if !explains {
		steps = steps[1:]
	}
	ask := &scripted{steps: append(steps, turn(1, 1, use("propose", mustJSON(t, d))), turn(1, 1, use("nothing", `{"reason":"not_actionable"}`)))}
	sig := flagSignal(t)
	sig.Detector, sig.Family = "outlier", model.FamilyOutlier
	env, _, _ := testEnv(w, ask, concede())
	res, err := RunSwarm(context.Background(), env, Input{Signals: scored(sig)})
	if err != nil || len(res.Proposals) != 1 {
		t.Fatalf("%v, %d proposals, refused %v: %s", err, len(res.Proposals), res.Agents[0].Refused, res.Agents[0].Refusal)
	}
	v, ok := isVerified(res.Proposals[0].Verdict)
	if !ok {
		t.Fatalf("%+v", res.Proposals[0].Verdict)
	}
	return v
}

func words(v findings.Verified) string {
	return sentence(v.Candidate.Proof.Text.Segments(findings.PlainNames{}))
}

func TestADecisionNamesTheRuleItsExplainProves(t *testing.T) {
	v := aboutRun(t, true, "n_min", true)
	if got := words(v); !strings.Contains(got, "late_payer") || strings.Contains(got, "Invoice.") {
		t.Fatalf("the rule is named in place of the type the model named: %q", got)
	}
	if v.Candidate.Family != model.FamilyFlags || v.Candidate.Tab != findings.FamilyTab(model.FamilyFlags) {
		t.Fatalf("family %s tab %s", v.Candidate.Family, v.Candidate.Tab)
	}
}

// The family is the gate's to refuse: a claim naming a threshold of the routed signal's own family keeps that family,
// and the words still name the rule.
func TestTheFamilyStaysWhereTheGateRefusesTheNewOne(t *testing.T) {
	v := aboutRun(t, true, "outlier.groups", true)
	if got := words(v); v.Candidate.Family != model.FamilyOutlier || !strings.Contains(got, "late_payer") {
		t.Fatalf("family %s: %q", v.Candidate.Family, got)
	}
}

// With no explain behind it a decision keeps what the model wrote.
func TestADecisionWithoutAnExplainKeepsItsWords(t *testing.T) {
	v := aboutRun(t, true, "n_min", false)
	if got := words(v); strings.Contains(got, "late_payer") || v.Candidate.Family != model.FamilyOutlier {
		t.Fatalf("%s: %q", v.Candidate.Family, got)
	}
}

// An explain whose premises the engine does not show ending the rule gives the decision no flip: it is not published.
func TestAnExplainWithNoRemovalIsNoFlip(t *testing.T) {
	w := newWorld()
	w.put(json.RawMessage(`{"explain":`+derivedItem+`}`), json.RawMessage(derivedAnswer))
	leaves, _ := findings.Leaves(json.RawMessage(derivedAnswer))
	for _, l := range leaves {
		read, _ := findings.ImpactRead(l, "derived:late_payer")
		w.put(read, impactAnswer(false))
	}
	ask := &scripted{steps: []step{
		turn(1, 1, use("explain", `{"items":[`+derivedItem+`]}`)),
		turn(1, 1, use("query", queryCall())),
		turn(1, 1, use("propose", mustJSON(t, holdsDecision()))),
		turn(1, 1, use("nothing", `{"reason":"not_actionable"}`)),
	}}
	env, _, _ := testEnv(w, ask, concede())
	res, err := RunSwarm(context.Background(), env, Input{Signals: scored(flagSignal(t))})
	if err != nil || len(res.Proposals) != 0 || len(res.Agents[0].Refused) == 0 || res.Agents[0].Refused[0] != "unflippable" {
		t.Fatalf("%v: %d proposals, refused %v", err, len(res.Proposals), res.Agents[0].Refused)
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
