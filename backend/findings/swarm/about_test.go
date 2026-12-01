package swarm

import (
	"context"
	"encoding/json"
	"reflect"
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
func aboutRun(t *testing.T, loses bool, floor string, explains bool, tweak ...func(obj)) Proposal {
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
	for _, f := range tweak {
		f(d)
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
	if _, ok := isVerified(res.Proposals[0].Verdict); !ok {
		t.Fatalf("%+v", res.Proposals[0].Verdict)
	}
	return res.Proposals[0]
}

func words(p Proposal) string {
	return sentence(p.Candidate.Proof.Text.Segments(findings.PlainNames{}))
}

// A decision routed from an outlier signal, whose claim an explain of one rule proves, names the rule and is a flags
// decision: the plan's flags family is a Holds with an explain of a derived rule (§5 row 7). The record says which read
// the rule came from and the family it replaced.
func TestADecisionNamesTheRuleItsExplainProves(t *testing.T) {
	p := aboutRun(t, true, "n_min", true)
	if got := words(p); !strings.Contains(got, "late_payer") || strings.Contains(got, "Invoice.") {
		t.Fatalf("the rule is named in place of the type the model named: %q", got)
	}
	if p.Candidate.Family != model.FamilyFlags || p.Candidate.Tab != findings.FamilyTab(model.FamilyFlags) {
		t.Fatalf("family %s tab %s", p.Candidate.Family, p.Candidate.Tab)
	}
	why := p.Candidate.Proof.Why[0].Evidence
	if want := (&Derivation{Rule: "late_payer", Reads: []findings.EvidenceID{why}, From: model.FamilyOutlier, To: model.FamilyFlags}); !reflect.DeepEqual(p.Derived, want) {
		t.Fatalf("derivation %+v, want %+v", p.Derived, want)
	}
}

// The family is the gate's to refuse: a claim naming a threshold of the routed signal's own family keeps that family,
// the words still name the rule, and the record says the family did not change.
func TestTheFamilyStaysWhereTheGateRefusesTheNewOne(t *testing.T) {
	p := aboutRun(t, true, "outlier.groups", true)
	if got := words(p); p.Candidate.Family != model.FamilyOutlier || !strings.Contains(got, "late_payer") {
		t.Fatalf("family %s: %q", p.Candidate.Family, got)
	}
	if p.Derived == nil || p.Derived.From != model.FamilyOutlier || p.Derived.To != model.FamilyOutlier || p.Derived.Rule != "late_payer" {
		t.Fatalf("derivation %+v", p.Derived)
	}
}

// With no explain behind it a decision keeps what the model wrote, and nothing is recorded.
func TestADecisionWithoutAnExplainKeepsItsWords(t *testing.T) {
	p := aboutRun(t, true, "n_min", false)
	if got := words(p); strings.Contains(got, "late_payer") || p.Candidate.Family != model.FamilyOutlier || p.Derived != nil {
		t.Fatalf("%s: %q %+v", p.Candidate.Family, got, p.Derived)
	}
}

// A decision on a template that says what the numbers are about (every agent.* template does) names the rule its explain
// proves there, in place of the property the model chose, and is a flags decision; a text with no name slot has nowhere to
// say the rule, so namesRule leaves it and its family alone.
func TestADecisionOnTheChangeTemplateNamesTheRuleItsExplainProves(t *testing.T) {
	p := aboutRun(t, true, "n_min", true, func(d obj) {
		before, after := ref("r3", "/result/count"), ref("r1", "/result/count")
		d["template"] = "agent.change"
		d["claims"] = []any{
			obj{"kind": "holds", "e": "r2", "why": "r2"},
			obj{"kind": "min_support", "n": after, "at_least": obj{"const": "n_min"}},
			obj{"kind": "compare", "l": obj{"diff": []any{after, before}}, "op": ">", "r": obj{"const": "zero"}},
		}
		d["slots"] = obj{
			"before": obj{"operand": before, "type": "Invoice"},
			"after":  obj{"operand": after, "type": "Invoice"},
			"rel":    obj{"operand": obj{"rel_change": []any{before, after}}},
			"what":   obj{"name": obj{"kind": "prop", "type": "Invoice", "name": "status"}},
		}
	})
	if got := words(p); !strings.HasPrefix(got, "late_payer: ") || strings.Contains(got, "status") || p.Candidate.Family != model.FamilyFlags || p.Derived == nil || p.Derived.Rule != "late_payer" {
		t.Fatalf("family %s, %+v: %q", p.Candidate.Family, p.Derived, got)
	}
	c := p.Candidate
	c.Proof.Text = findings.Rendered{Template: "agent.count", Slots: map[string]findings.Slot{"n": c.Proof.Text.Slots["before"]}}
	if got, named := namesRule(c, "late_payer", true); named || got.Family != c.Family {
		t.Fatalf("a text with no name slot is named: %+v", got.Proof.Text)
	}
}

// Two Holds claims explaining two rules say nothing about which rule the decision is about, and a Holds claim the
// decision does not rest on still counts: its explain must prove the same rule.
func TestADecisionOverTwoRulesKeepsItsFamilyAndWords(t *testing.T) {
	other := `{"pred":"derived:big_spender","args":[{"type":"Invoice","id":"i1"}]}`
	otherAnswer := `{"kind":"explain","root":0,"steps":[{"pred":"derived:big_spender","args":[{"type":"Invoice","id":"i1"}],"via":"derived"},` +
		`{"pred":"test:big","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"amount > 1"}]}`
	for name, rests := range map[string][]any{"rested on both": {"c1", "c4"}, "rested on one": {"c1"}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			w.put(json.RawMessage(`{"explain":`+derivedItem+`}`), json.RawMessage(derivedAnswer))
			w.put(json.RawMessage(`{"explain":`+other+`}`), json.RawMessage(otherAnswer))
			for _, answer := range []string{derivedAnswer, otherAnswer} {
				pred := "derived:late_payer"
				if answer == otherAnswer {
					pred = "derived:big_spender"
				}
				leaves, _ := findings.Leaves(json.RawMessage(answer))
				for _, l := range leaves {
					read, _ := findings.ImpactRead(l, pred)
					w.put(read, json.RawMessage(`{"kind":"impact","opened":[],"resolved":[],"gained":[],"lost":[{"pred":"`+pred+`","args":[]}]}`))
				}
			}
			d := holdsDecision()
			d["family"] = "outlier"
			d["claims"] = append(d["claims"].([]any), obj{"kind": "holds", "e": "r3", "why": "r3"})
			d["slots"].(obj)["n"] = obj{"operand": ref("r4", "/result/count"), "type": "Invoice"}
			d["claims"].([]any)[1] = obj{"kind": "non_empty", "e": "r4"}
			d["claims"].([]any)[2].(obj)["n"] = ref("r4", "/result/count")
			d["decision"].(obj)["rests_on"] = rests
			ask := &scripted{steps: []step{
				turn(1, 1, use("explain", `{"items":[`+derivedItem+`,`+other+`]}`)),
				turn(1, 1, use("query", queryCall())),
				turn(1, 1, use("propose", mustJSON(t, d))),
				turn(1, 1, use("nothing", `{"reason":"not_actionable"}`)),
			}}
			sig := flagSignal(t)
			sig.Detector, sig.Family = "outlier", model.FamilyOutlier
			env, _, _ := testEnv(w, ask, concede())
			res, err := RunSwarm(context.Background(), env, Input{Signals: scored(sig)})
			if err != nil || len(res.Proposals) != 1 {
				t.Fatalf("%v, %d proposals, refused %v: %s", err, len(res.Proposals), res.Agents[0].Refused, res.Agents[0].Refusal)
			}
			p := res.Proposals[0]
			if p.Candidate.Family != model.FamilyOutlier || p.Derived != nil || strings.Contains(words(p), "_") {
				t.Fatalf("family %s, %+v: %q", p.Candidate.Family, p.Derived, words(p))
			}
		})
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
		"a second rule's claim the decision does not rest on": {func() findings.Candidate {
			c := proof("derived:late_payer", "derived:big")
			d := c.Body.(findings.Decision)
			d.RestsOn = d.RestsOn[:1]
			c.Body = d
			return c
		}(), ""},
		"it rests on none of its Holds claims": {func() findings.Candidate {
			c := proof("derived:big")
			c.Body = findings.Decision{}
			return c
		}(), ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got, reads, ok := restsOnRule(tt.c); got != tt.want || ok != (tt.want != "") || (ok && len(reads) == 0) {
				t.Fatalf("%q %v %v", got, reads, ok)
			}
		})
	}
}

// The parser's slot check follows the template: a sentence that says what its numbers are about must have that slot bound,
// to a name the version has; and the prompt lists the slot for every template, which is all a schema says of slots.
func TestTheWhatSlotIsBoundToANameOfTheVersion(t *testing.T) {
	p, _ := parserFixture(t)
	for name, tt := range map[string]struct {
		what any
		want string
	}{
		"missing":             {nil, `slot "what" of "agent.change" is not bound`},
		"a prop of no type":   {obj{"name": obj{"kind": "prop", "type": "Invoice", "name": "no_such_prop"}}, `"no_such_prop" is not a property of "Invoice"`},
		"a rule of no rule":   {obj{"name": obj{"kind": "rule", "name": "no_such_rule"}}, `"no_such_rule" is not a rule of the version`},
		"a count, not a name": {obj{"operand": ref("r1", "/result/count"), "type": "Invoice"}, `slot what: a name slot takes name`},
		"a prop of the type":  {obj{"name": obj{"kind": "prop", "type": "Invoice", "name": "status"}}, ""},
		"a type":              {obj{"name": obj{"kind": "type", "name": "Invoice"}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			in := validInsight()
			if tt.what == nil {
				delete(in["slots"].(obj), "what")
			} else {
				in["slots"].(obj)["what"] = tt.what
			}
			_, err := p.Propose(json.RawMessage(mustJSON(t, in)))
			if (tt.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("%v, want %q", err, tt.want)
			}
		})
	}
	s := agentSystem(Lens{Name: "risk"}, agentLimits)
	for _, id := range agentTemplates {
		if !strings.Contains(s, string(id)+" {") || !strings.Contains(strings.SplitN(strings.SplitN(s, string(id)+" {", 2)[1], "}", 2)[0], "what:name") {
			t.Errorf("the prompt does not list the what slot of %s", id)
		}
	}
}
