package swarm

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The counter-read: a decision that rests on a rule's population and cites no explain gets its removal flips from code.

const (
	popRead = `{"query":{"start":{"type":"Invoice"},"filters":[{"at":0,"holds":"late_payer"}],"return":{"aggregate":{"fns":["count","avg"],"at":0,"prop":"amount_usd","group_by":{"at":0,"prop":"status"}}}}}`
	// the same query listing its members of the segment the claims point at (the group "overdue")
	popMembers = `{"query":{"start":{"type":"Invoice","where":[{"prop":"status","op":"=","value":"overdue"}]},"filters":[{"at":0,"holds":"late_payer"}],"return":{"rows":{"columns":[{"at":0}],"limit":3}}}}`
	popExplain = `{"explain":{"pred":"derived:late_payer","args":[{"type":"Invoice","id":"i1"}]}}`
	popAnswer  = `{"kind":"query","query_echo":{},"result":{"kind":"fold","groups":[{"key":"open","results":{"avg":10,"count":40},"values":40},{"key":"overdue","results":{"avg":50,"count":21},"values":21}],"total_groups":2,"total":{"results":{"avg":25,"count":61},"values":61}},"stats":{"matched":1,"patterns":1,"terminal":"store"}}`
	popRows    = `{"kind":"rows","rows":[{"cells":[{"type":"Invoice","id":"i1","name":"INV-1"}]}],"total":1}`
	popTree    = `{"kind":"explain","root":0,"steps":[
		{"pred":"derived:late_payer","args":[{"type":"Invoice","id":"i1"}],"via":"derived"},
		{"pred":"link:invoice_for","args":[{"type":"Invoice","id":"i1"},{"type":"Account","id":"acc-1"}],"via":"stated"},
		{"pred":"test:late","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"status = overdue"}]}`
)

func lostAnswer(lost bool) json.RawMessage {
	if lost {
		return json.RawMessage(`{"kind":"impact","opened":[],"resolved":[],"gained":[],"lost":[{"pred":"derived:late_payer","args":[]}]}`)
	}
	return json.RawMessage(`{"kind":"impact","opened":[],"resolved":[],"gained":[],"lost":[]}`)
}

// counterWorld answers the population's read, its members, the explain for one and the impact of each premise.
func counterWorld(t testing.TB, loses bool) *world {
	w := newWorld()
	w.put(json.RawMessage(popRead), json.RawMessage(popAnswer))
	w.put(json.RawMessage(popMembers), query(popRows))
	w.put(json.RawMessage(popExplain), json.RawMessage(popTree))
	leaves, err := findings.Leaves(json.RawMessage(popTree))
	if err != nil || len(leaves) != 2 {
		t.Fatalf("%v %v", leaves, err)
	}
	for _, l := range leaves {
		read, err := findings.ImpactRead(l, "derived:late_payer")
		if err != nil {
			t.Fatal(err)
		}
		w.put(read, lostAnswer(loses))
	}
	return w
}

// popDecision is an outlier decision over the population's read: no explain, no target, so no removal flip of the model's.
func popDecision(c3 any) obj {
	total, group := ref("r2", "/result/total/results/count"), ref("r2", "/result/groups/1/results/count")
	claims := []any{
		obj{"kind": "min_support", "n": total, "at_least": obj{"const": "n_min"}},
		obj{"kind": "compare", "l": obj{"diff": []any{ref("r2", "/result/groups/1/results/avg"), ref("r2", "/result/total/results/avg")}}, "op": ">", "r": obj{"const": "zero"}},
	}
	if c3 != nil {
		claims = append(claims, c3)
	}
	return obj{
		"kind": "decision", "family": "outlier", "claims": claims,
		"template": "agent.share",
		"slots": obj{
			"part": obj{"operand": group, "type": "Invoice"}, "total": obj{"operand": total, "type": "Invoice"},
			"share": obj{"operand": obj{"ratio": []any{group, total}}},
		},
		"decision": obj{"action": "contact", "targets": []any{}, "goal": "g1", "rests_on": []any{"c1", "c2"},
			"options":  []any{obj{"label": "Reach out soon", "cost": "Some effort"}},
			"tradeoff": "Less time elsewhere"},
	}
}

// counterEnv is the world with a goal that counts what the rule flags, and the lens the goal makes.
func counterEnv(t testing.TB, w *world, ask *scripted) (Env, Input) {
	env, _, _ := testEnv(w, ask, concede())
	env.Scene.Plan.Preds["derived:late_payer"] = findings.PredInfo{Name: "derived:late_payer", Kind: "derived"}
	env.Scene.Goals["g1"] = findings.Goal{ID: "g1", OntologyID: "o1", Text: "Collect what we are owed", Status: findings.GoalActive,
		Kind: findings.Metric{Query: json.RawMessage(`{"start":{"type":"Invoice"},"filters":[{"at":0,"holds":"late_payer"}],"return":{"count":{"distinct_at":0}}}`), Pointer: "/count"}}
	env.Gate = w.gateFor(env.Scene)
	return env, Input{Signals: scored(flagSignal(t))}
}

func counterAsk(t testing.TB, decision obj) *scripted {
	return &scripted{steps: []step{
		turn(1, 1, use("query", `{"items":[`+popRead[len(`{"query":`):len(popRead)-1]+`]}`)),
		turn(1, 1, use("propose", mustJSON(t, decision))),
		turn(1, 1, use("nothing", `{"reason":"not_actionable"}`)),
		turn(1, 1, use("nothing", `{"reason":"not_actionable"}`)),
		turn(1, 1, use("nothing", `{"reason":"not_actionable"}`)),
	}}
}

func decisionOf(t testing.TB, res Result) (findings.Verified, findings.Decision) {
	t.Helper()
	for _, p := range res.Proposals {
		if v, ok := isVerified(p.Verdict); ok {
			if d, isDecision := v.Candidate.Body.(findings.Decision); isDecision {
				return v, d
			}
		}
	}
	t.Fatalf("no verified decision: %+v %+v", res.Proposals, res.Agents)
	return findings.Verified{}, findings.Decision{}
}

func TestAPopulationDecisionGetsRemovalFlipsFromCode(t *testing.T) {
	w := counterWorld(t, true)
	env, in := counterEnv(t, w, counterAsk(t, popDecision(nil)))
	res, err := RunSwarm(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	v, d := decisionOf(t, res)
	if removals(d) != 2 {
		t.Fatalf("%d removal flips: %+v", removals(d), d.Flips)
	}
	if i := slices.IndexFunc(res.Agents, func(a AgentReport) bool { return a.CounterFlips > 0 }); i < 0 || res.Agents[i].CounterFlips != 2 || res.Agents[i].FlipReads != 4 {
		t.Fatalf("the report says what code did: %+v", res.Agents)
	}
	// code's own reads: the members of the segment, the explain, the two impacts; nothing the model wrote
	for _, want := range []string{popMembers, popExplain} {
		k, _ := findings.ReadKey(json.RawMessage(want))
		if !slices.ContainsFunc(w.items, func(it json.RawMessage) bool { k2, _ := findings.ReadKey(it); return k == k2 }) {
			t.Errorf("no read of %s", want)
		}
	}
	why := v.Candidate.Proof.Why
	if len(why) != 1 || why[0].Evidence != "x1" || !slices.Contains(d.RestsOn, why[0].Claim) {
		t.Fatalf("the decision rests on the rule's flag, explained by x1: %+v %v", why, d.RestsOn)
	}
	if v.Candidate.Family != model.FamilyFlags || v.Candidate.Tab != findings.FamilyTab(model.FamilyFlags) {
		t.Fatalf("it is about what the goal's rule flags: %s", v.Candidate.Family)
	}
	if v.Candidate.Goal != "g1" || len(d.Flips) != 3 {
		t.Fatalf("goal %q flips %d (a threshold and two removals)", v.Candidate.Goal, len(d.Flips))
	}
}

// What the engine does not confirm is not claimed: the candidate stays as the model wrote it.
func TestNoRemovalIsMadeUpWhenTheEngineConfirmsNone(t *testing.T) {
	w := counterWorld(t, false)
	env, in := counterEnv(t, w, counterAsk(t, popDecision(nil)))
	res, err := RunSwarm(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	v, d := decisionOf(t, res)
	if removals(d) != 0 || len(v.Candidate.Proof.Why) != 0 || v.Candidate.Family != model.FamilyOutlier || len(v.Candidate.Proof.Claims) != 2 {
		t.Fatalf("%+v family %s", d, v.Candidate.Family)
	}
	for _, e := range v.Candidate.Proof.Evidence {
		if e.ID == "x1" {
			t.Fatal("the explain stayed in the proof")
		}
	}
}

// A threshold the flags family does not take keeps the decision what the model wrote, with its flips.
func TestTheFamilyStaysWhenItsClaimsNameAThresholdOfTheirOwn(t *testing.T) {
	w := counterWorld(t, true)
	own := obj{"kind": "compare", "l": obj{"const": "outlier.z"}, "op": ">", "r": obj{"const": "zero"}}
	env, in := counterEnv(t, w, counterAsk(t, popDecision(own)))
	res, err := RunSwarm(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	v, d := decisionOf(t, res)
	if v.Candidate.Family != model.FamilyOutlier || removals(d) != 2 {
		t.Fatalf("family %s, %d removals", v.Candidate.Family, removals(d))
	}
}

// The counter-read is code's: it is made though the model spent every read it had, and it is bounded.
func TestTheCounterReadIsOutsideTheModelsAllowance(t *testing.T) {
	was := agentLimits
	agentLimits.Reads = 1
	t.Cleanup(func() { agentLimits = was })
	w := counterWorld(t, true)
	env, in := counterEnv(t, w, counterAsk(t, popDecision(nil)))
	res, err := RunSwarm(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, d := decisionOf(t, res); removals(d) != 2 {
		t.Fatalf("%+v", d.Flips)
	}
	for _, a := range res.Agents {
		if a.Reads > agentLimits.Reads+maxFlipReads {
			t.Fatalf("%s made %d reads", a.Lens, a.Reads)
		}
	}
}

// A target the decision names is explained before any member is looked for.
func TestATargetOfTheDecisionIsExplainedFirst(t *testing.T) {
	w := counterWorld(t, true)
	listing := `{"query":{"start":{"type":"Invoice"},"filters":[{"at":0,"holds":"late_payer"}],"return":{"rows":{"columns":[{"at":0}],"limit":5}}}}`
	w.put(json.RawMessage(listing), query(popRows))
	d := popDecision(nil)
	d["targets"] = []any{"n1"}
	d["provenance"] = []any{"r3"}
	d["decision"].(obj)["targets"] = []any{"n1"}
	ask := &scripted{steps: []step{
		turn(1, 1, use("query", `{"items":[`+popRead[len(`{"query":`):len(popRead)-1]+`,`+listing[len(`{"query":`):len(listing)-1]+`]}`)),
		turn(1, 1, use("propose", mustJSON(t, d))),
		turn(1, 1, use("nothing", `{"reason":"not_actionable"}`)),
		turn(1, 1, use("nothing", `{"reason":"not_actionable"}`)),
	}}
	env, in := counterEnv(t, w, ask)
	res, err := RunSwarm(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, dec := decisionOf(t, res); removals(dec) != 2 {
		t.Fatalf("%+v", dec.Flips)
	}
	k, _ := findings.ReadKey(json.RawMessage(popMembers))
	if slices.ContainsFunc(w.items, func(it json.RawMessage) bool { k2, _ := findings.ReadKey(it); return k == k2 }) {
		t.Error("it looked for members though the decision had a target")
	}
}
