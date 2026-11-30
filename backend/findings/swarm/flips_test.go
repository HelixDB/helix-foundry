package swarm

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
)

const explainItem = `{"pred":"late_payer","args":[{"type":"Invoice","id":"i1"}]}`

const explainAnswer = `{"kind":"explain","root":0,"steps":[
	{"pred":"late_payer","args":[{"type":"Invoice","id":"i1"}],"via":"derived"},
	{"pred":"link:invoice_for","args":[{"type":"Invoice","id":"i1"},{"type":"Account","id":"acc-1"}],"via":"stated"},
	{"pred":"test:late","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"status = overdue"}]}`

func impactAnswer(lost bool) json.RawMessage {
	if lost {
		return json.RawMessage(`{"kind":"impact","opened":[],"resolved":[],"gained":[],"lost":[{"pred":"late_payer","args":[]}]}`)
	}
	return json.RawMessage(`{"kind":"impact","opened":[],"resolved":[],"gained":[],"lost":[]}`)
}

// flipWorld knows the explain and the two impact reads that follow from it.
func flipWorld(t testing.TB, removeFactLoses, unsetLoses bool) *world {
	w := newWorld()
	w.put(json.RawMessage(`{"explain":`+explainItem+`}`), json.RawMessage(explainAnswer))
	leaves, err := findings.Leaves(json.RawMessage(explainAnswer))
	if err != nil || len(leaves) != 2 {
		t.Fatalf("%v %v", leaves, err)
	}
	for i, lost := range []bool{removeFactLoses, unsetLoses} {
		read, err := findings.ImpactRead(leaves[i], "late_payer")
		if err != nil {
			t.Fatal(err)
		}
		w.put(read, impactAnswer(lost))
	}
	return w
}

func holdsDecision() obj {
	n := ref("r3", "/result/count")
	return obj{
		"kind": "decision", "family": "flags",
		"claims": []any{
			obj{"kind": "holds", "e": "r2", "why": "r2"},
			obj{"kind": "non_empty", "e": "r3"},
			obj{"kind": "min_support", "n": n, "at_least": obj{"const": "n_min"}},
		},
		"template": "agent.count",
		"slots":    obj{"n": obj{"operand": n, "type": "Invoice"}, "what": obj{"name": obj{"kind": "type", "name": "Invoice"}}},
		"decision": obj{"action": "fix", "targets": []any{}, "goal": "g1", "rests_on": []any{"c1"},
			"options":  []any{obj{"label": "Review the rule with finance", "cost": "An afternoon"}},
			"tradeoff": "A rule change affects every customer"},
	}
}

func TestRemovalFlipsAreMadeByCodeAndVerifiedByTheEngine(t *testing.T) {
	tests := []struct {
		name         string
		removeFact   bool
		unset        bool
		wantFlips    int
		wantVerified bool
	}{
		{"both premises end it", true, true, 2, true},
		{"only one does", true, false, 1, true},
		{"none does: nothing would change it", false, false, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := flipWorld(t, tt.removeFact, tt.unset)
			ask := &scripted{steps: []step{
				turn(1, 1, use("explain", `{"items":[`+explainItem+`]}`)),
				turn(1, 1, use("query", queryCall())),
				turn(1, 1, use("propose", mustJSON(t, holdsDecision()))),
				turn(1, 1, use("nothing", `{"reason":"not_actionable"}`)),
			}}
			env, _, _ := testEnv(w, ask, concede())
			res, err := RunSwarm(context.Background(), env, Input{Signals: scored(flagSignal(t))})
			if err != nil {
				t.Fatal(err)
			}
			if !tt.wantVerified {
				if len(res.Proposals) != 0 || len(res.Agents[0].Refused) == 0 || res.Agents[0].Refused[0] != "unflippable" {
					t.Fatalf("refused %v, proposals %d", res.Agents[0].Refused, len(res.Proposals))
				}
				return
			}
			if len(res.Proposals) != 1 {
				t.Fatalf("refused %v", res.Agents[0].Refused)
			}
			v, ok := isVerified(res.Proposals[0].Verdict)
			if !ok {
				t.Fatalf("%+v", res.Proposals[0].Verdict)
			}
			d := v.Candidate.Body.(findings.Decision)
			removals := 0
			for _, f := range d.Flips {
				if _, ok := f.(findings.RemovalFlip); ok {
					removals++
				}
			}
			if removals != tt.wantFlips {
				t.Fatalf("%d removal flips: %+v", removals, d.Flips)
			}
		})
	}
}

func TestExplainPred(t *testing.T) {
	for in, want := range map[string]string{
		explainAnswer:                        "late_payer",
		`{"root":null,"steps":[]}`:           "",
		`{"root":3,"steps":[{"pred":"x"}]}`:  "",
		`{"root":-1,"steps":[{"pred":"x"}]}`: "",
		`{"root":0,"steps":[{"pred":""}]}`:   "",
		`not json`:                           "",
	} {
		got, ok := explainPred(json.RawMessage(in))
		if got != want || ok != (want != "") {
			t.Errorf("%.40s: %q %v", in, got, ok)
		}
	}
}

// A premise the explain tree tests twice is asked about once and is one flip.
func TestARepeatedPremiseIsOneRemovalFlip(t *testing.T) {
	twice := explainAnswer[:len(explainAnswer)-2] + `,
	{"pred":"test:late","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"status = overdue"}]}`
	w := newWorld()
	w.put(json.RawMessage(`{"explain":`+explainItem+`}`), json.RawMessage(twice))
	leaves, err := findings.Leaves(json.RawMessage(twice))
	if err != nil || len(leaves) != 3 || leaves[1] != leaves[2] {
		t.Fatalf("%v %v", leaves, err)
	}
	for _, leaf := range leaves[:2] {
		read, _ := findings.ImpactRead(leaf, "late_payer")
		w.put(read, impactAnswer(true))
	}
	ask := &scripted{steps: []step{
		turn(1, 1, use("explain", `{"items":[`+explainItem+`]}`)),
		turn(1, 1, use("query", queryCall())),
		turn(1, 1, use("propose", mustJSON(t, holdsDecision()))),
	}}
	env, _, _ := testEnv(w, ask, concede())
	res, err := RunSwarm(context.Background(), env, Input{Signals: scored(flagSignal(t))})
	if err != nil || len(res.Proposals) != 1 {
		t.Fatalf("%v, %d proposals, refused %v", err, len(res.Proposals), res.Agents[0].Refused)
	}
	v, _ := isVerified(res.Proposals[0].Verdict)
	if flips := v.Candidate.Body.(findings.Decision).Flips; len(flips) != 2 {
		t.Fatalf("%d flips: %+v", len(flips), flips)
	}
}

// A decision has three impact reads, however many premises its rule rests on, and they are not the model's reads.
func TestADecisionHasThreeImpactReadsOutsideTheModelsAllowance(t *testing.T) {
	was := agentLimits
	agentLimits.Reads = 2
	t.Cleanup(func() { agentLimits = was })
	tree := `{"kind":"explain","root":0,"steps":[
		{"pred":"late_payer","args":[{"type":"Invoice","id":"i1"}],"via":"derived"},
		{"pred":"test:a","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"status = overdue"},
		{"pred":"test:b","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"amount_usd > 5"},
		{"pred":"test:c","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"kind = card"},
		{"pred":"test:d","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"region = north"}]}`
	w := newWorld()
	w.put(json.RawMessage(`{"explain":`+explainItem+`}`), json.RawMessage(tree))
	leaves, err := findings.Leaves(json.RawMessage(tree))
	if err != nil || len(leaves) != 4 {
		t.Fatalf("%v %v", leaves, err)
	}
	for _, l := range leaves {
		read, _ := findings.ImpactRead(l, "late_payer")
		w.put(read, impactAnswer(true))
	}
	ask := &scripted{steps: []step{
		turn(1, 1, use("explain", `{"items":[`+explainItem+`]}`)),
		turn(1, 1, use("query", queryCall())),
		turn(1, 1, use("propose", mustJSON(t, holdsDecision()))),
	}}
	env, _, _ := testEnv(w, ask, concede())
	res, err := RunSwarm(context.Background(), env, Input{Signals: scored(flagSignal(t))})
	if err != nil || len(res.Proposals) != 1 {
		t.Fatalf("%v, %d proposals", err, len(res.Proposals))
	}
	v, _ := isVerified(res.Proposals[0].Verdict)
	if n := len(v.Candidate.Body.(findings.Decision).Flips); n != findings.MaxImpactReads {
		t.Fatalf("%d flips", n)
	}
	if a := res.Agents[0]; a.FlipReads != findings.MaxImpactReads || a.Reads != 2 {
		t.Fatalf("code's reads %d, the model's %d", a.FlipReads, a.Reads)
	}
}
