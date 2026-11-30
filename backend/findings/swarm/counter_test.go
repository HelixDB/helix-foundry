package swarm

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The counter-read: a decision that rests on a rule its goal counts, aims at an entity of it and cites no explain gets
// its removal flips from code.

const (
	popRead = `{"query":{"start":{"type":"Invoice"},"filters":[{"at":0,"holds":"late_payer"}],"return":{"aggregate":{"fns":["count","avg"],"at":0,"prop":"amount_usd","group_by":{"at":0,"prop":"status"}}}}}`
	// the entities the decision aims at
	popListing = `{"query":{"start":{"type":"Invoice"},"filters":[{"at":0,"holds":"late_payer"}],"return":{"rows":{"columns":[{"at":0}],"limit":5}}}}`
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

// counterWorld answers the population's read, its listing, the explain for one entity and the impact of each premise.
func counterWorld(t testing.TB, loses bool) *world {
	w := newWorld()
	w.put(json.RawMessage(popRead), json.RawMessage(popAnswer))
	w.put(json.RawMessage(popListing), query(popRows))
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

// popDecision is an outlier decision over the population's read that aims at one of its entities (n1, listed by r3) and
// cites no explain, so it has no removal flip of the model's.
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
		"targets": []any{"n1"}, "provenance": []any{"r3"},
		"decision": obj{"action": "contact", "targets": []any{"n1"}, "goal": "g1", "rests_on": []any{"c1", "c2"},
			"options":  []any{obj{"label": "Reach out soon", "cost": "Some effort"}},
			"tradeoff": "Less time elsewhere"},
	}
}

const counterGoal = `{"start":{"type":"Invoice"},"filters":[{"at":0,"holds":"late_payer"}],"return":{"count":{"distinct_at":0}}}`

// counterEnv is the world with a goal whose metric counts what the rule flags (metric), and the lens the goal makes.
func counterEnv(t testing.TB, w *world, ask *scripted, metric string) (Env, Input) {
	env, _, _ := testEnv(w, ask, concede())
	for _, p := range []string{"late_payer", "big"} {
		env.Scene.Plan.Preds["derived:"+p] = findings.PredInfo{Name: "derived:" + p, Kind: "derived"}
	}
	env.Scene.Goals["g1"] = findings.Goal{ID: "g1", OntologyID: "o1", Text: "Collect what we are owed", Status: findings.GoalActive,
		Kind: findings.Metric{Query: json.RawMessage(metric), Pointer: "/count"}}
	env.Gate = w.gateFor(env.Scene)
	return env, Input{Signals: scored(flagSignal(t))}
}

// counterAsk reads the population and its listing, proposes the decision and, refused or not, ends.
func counterAsk(t testing.TB, decision obj, reads ...string) *scripted {
	items := popRead[len(`{"query":`):len(popRead)-1] + `,` + popListing[len(`{"query":`):len(popListing)-1]
	for _, r := range reads {
		items += `,` + r[len(`{"query":`):len(r)-1]
	}
	return &scripted{steps: []step{
		turn(1, 1, use("query", `{"items":[`+items+`]}`)),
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

func asked(w *world, item string) bool {
	k, _ := findings.ReadKey(json.RawMessage(item))
	return slices.ContainsFunc(w.items, func(it json.RawMessage) bool { k2, _ := findings.ReadKey(it); return k == k2 })
}

func TestAPopulationDecisionGetsRemovalFlipsFromCode(t *testing.T) {
	w := counterWorld(t, true)
	env, in := counterEnv(t, w, counterAsk(t, popDecision(nil)), counterGoal)
	res, err := RunSwarm(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	v, d := decisionOf(t, res)
	if removals(d) != 2 {
		t.Fatalf("%d removal flips: %+v", removals(d), d.Flips)
	}
	if i := slices.IndexFunc(res.Agents, func(a AgentReport) bool { return a.CounterFlips > 0 }); i < 0 || res.Agents[i].CounterFlips != 2 || res.Agents[i].FlipReads != 3 {
		t.Fatalf("the report says what code did (an explain, two impacts): %+v", res.Agents)
	}
	if !asked(w, popExplain) {
		t.Error("the target was not explained")
	}
	why := v.Candidate.Proof.Why
	if len(why) != 1 || why[0].Evidence != "x1" || !slices.Contains(d.RestsOn, why[0].Claim) {
		t.Fatalf("the decision rests on the rule's flag, explained by x1: %+v %v", why, d.RestsOn)
	}
	// the decision rests on a rule's flag, which the explain code read proves: its family is flags (about_test.go)
	if v.Candidate.Family != model.FamilyFlags || v.Candidate.Tab != findings.FamilyTab(model.FamilyFlags) {
		t.Fatalf("family %s tab %s", v.Candidate.Family, v.Candidate.Tab)
	}
	if v.Candidate.Goal != "g1" || len(d.Flips) != 3 {
		t.Fatalf("goal %q flips %d (a threshold and two removals)", v.Candidate.Goal, len(d.Flips))
	}
}

// What the engine does not confirm is not claimed: the candidate stays as the model wrote it.
func TestNoRemovalIsMadeUpWhenTheEngineConfirmsNone(t *testing.T) {
	w := counterWorld(t, false)
	env, in := counterEnv(t, w, counterAsk(t, popDecision(nil)), counterGoal)
	res, err := RunSwarm(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	v, d := decisionOf(t, res)
	if removals(d) != 0 || len(v.Candidate.Proof.Why) != 0 || v.Candidate.Family != model.FamilyOutlier || len(v.Candidate.Proof.Claims) != 2 || len(d.RestsOn) != 2 {
		t.Fatalf("%+v family %s", d, v.Candidate.Family)
	}
	for _, e := range v.Candidate.Proof.Evidence {
		if e.ID == "x1" {
			t.Fatal("the explain stayed in the proof")
		}
	}
}

// The counter-read belongs to the decision: one that aims at nothing, or whose goal does not count the rule, gets none.
func TestTheCounterReadNeedsATargetAndTheGoalsRule(t *testing.T) {
	noTarget := popDecision(nil)
	noTarget["targets"], noTarget["provenance"] = []any{}, nil
	noTarget["decision"].(obj)["targets"] = []any{}
	for name, c := range map[string]struct {
		decision obj
		metric   string
	}{
		"no target":    {noTarget, counterGoal},
		"another rule": {popDecision(nil), `{"start":{"type":"Invoice"},"filters":[{"at":0,"holds":"big"}],"return":{"count":{"distinct_at":0}}}`},
		"no rule":      {popDecision(nil), `{"start":{"type":"Invoice"},"return":{"count":{"distinct_at":0}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			w := counterWorld(t, true)
			env, in := counterEnv(t, w, counterAsk(t, c.decision), c.metric)
			res, err := RunSwarm(context.Background(), env, in)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range res.Proposals {
				if v, ok := isVerified(p.Verdict); ok {
					if d, _ := v.Candidate.Body.(findings.Decision); removals(d) != 0 {
						t.Fatalf("flips of its own: %+v", d.Flips)
					}
				}
			}
			if asked(w, popExplain) {
				t.Error("code explained an entity the decision does not rest on")
			}
			for _, a := range res.Agents {
				if a.FlipReads != 0 || a.CounterFlips != 0 {
					t.Fatalf("%+v", a)
				}
			}
		})
	}
}

// Code's reads are the decision's, not the model's: it flips with the model's one read spent, and its reads are not
// among the model's.
func TestTheCounterReadIsOutsideTheModelsAllowance(t *testing.T) {
	was := agentLimits
	agentLimits.Reads = 1
	t.Cleanup(func() { agentLimits = was })
	w := counterWorld(t, true)
	env, in := counterEnv(t, w, counterAsk(t, popDecision(nil)), counterGoal)
	res, err := RunSwarm(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, d := decisionOf(t, res); removals(d) != 2 {
		t.Fatalf("%+v", d.Flips)
	}
	for _, a := range res.Agents {
		if a.Reads > agentLimits.Reads {
			t.Fatalf("%s: %d reads, code's included", a.Lens, a.Reads)
		}
	}
}

// A decision has three impact reads, however many premises the rule rests on.
func TestADecisionHasThreeImpactReads(t *testing.T) {
	w := counterWorld(t, true)
	tree := `{"kind":"explain","root":0,"steps":[
		{"pred":"derived:late_payer","args":[{"type":"Invoice","id":"i1"}],"via":"derived"},
		{"pred":"test:a","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"status = overdue"},
		{"pred":"test:b","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"amount_usd > 5"},
		{"pred":"test:c","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"kind = card"},
		{"pred":"test:d","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"region = north"}]}`
	w.put(json.RawMessage(popExplain), json.RawMessage(tree))
	leaves, err := findings.Leaves(json.RawMessage(tree))
	if err != nil || len(leaves) != 4 {
		t.Fatalf("%v %v", leaves, err)
	}
	for _, l := range leaves {
		read, err := findings.ImpactRead(l, "derived:late_payer")
		if err != nil {
			t.Fatal(err)
		}
		w.put(read, lostAnswer(true))
	}
	env, in := counterEnv(t, w, counterAsk(t, popDecision(nil)), counterGoal)
	res, err := RunSwarm(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	_, d := decisionOf(t, res)
	impacts := 0
	for _, it := range w.items {
		if k, _ := findings.ReadKey(it); strings.Contains(string(it), `"impact"`) && k != "" {
			impacts++
		}
	}
	if removals(d) != findings.MaxImpactReads || impacts != findings.MaxImpactReads {
		t.Fatalf("%d removals, %d impact reads", removals(d), impacts)
	}
}

// Two rules the goal counts: the first one's explain confirms nothing and is taken back whole, so the second one's
// claim takes its place and the decision rests on one claim of its own, not on a stale one.
func TestARestoredPopulationLeavesNothingBehindForTheNext(t *testing.T) {
	w := counterWorld(t, true)
	bigRead := `{"query":{"start":{"type":"Invoice"},"filters":[{"at":0,"holds":"big"}],"return":{"count":{"distinct_at":0}}}}`
	w.put(json.RawMessage(bigRead), countAnswer(61))
	// the first rule (big) has one premise the engine shows no loss for; the second (late_payer) has two that lose it
	bigExplain := `{"explain":{"pred":"derived:big","args":[{"type":"Invoice","id":"i1"}]}}`
	bigTree := `{"kind":"explain","root":0,"steps":[
		{"pred":"derived:big","args":[{"type":"Invoice","id":"i1"}],"via":"derived"},
		{"pred":"test:big","args":[{"type":"Invoice","id":"i1"}],"via":"property","test":"amount_usd > 100"}]}`
	w.put(json.RawMessage(bigExplain), json.RawMessage(bigTree))
	bl, err := findings.Leaves(json.RawMessage(bigTree))
	if err != nil || len(bl) != 1 {
		t.Fatalf("%v %v", bl, err)
	}
	read, err := findings.ImpactRead(bl[0], "derived:big")
	if err != nil {
		t.Fatal(err)
	}
	w.put(read, lostAnswer(false))
	d := popDecision(nil)
	// the claim on the big rule's read comes first, so its population is the first tried: the reads are r2 (big), r3, r4
	d["claims"] = append([]any{obj{"kind": "min_support", "n": ref("r2", "/result/count"), "at_least": obj{"const": "n_min"}}}, d["claims"].([]any)...)
	d["decision"].(obj)["rests_on"] = []any{"c2", "c3"}
	text := strings.NewReplacer(`"r3"`, `"r4"`, `"r2"`, `"r3"`).Replace(string(mustJSON(t, d)))
	text = strings.Replace(text, `"e":"r3","pointer":"/result/count"`, `"e":"r2","pointer":"/result/count"`, 1)
	items := bigRead[len(`{"query":`):len(bigRead)-1] + `,` + popRead[len(`{"query":`):len(popRead)-1] + `,` + popListing[len(`{"query":`):len(popListing)-1]
	ask := &scripted{steps: []step{
		turn(1, 1, use("query", `{"items":[`+items+`]}`)),
		turn(1, 1, use("propose", text)),
		turn(1, 1, use("nothing", `{"reason":"not_actionable"}`)),
		turn(1, 1, use("nothing", `{"reason":"not_actionable"}`)),
	}}
	metric := `{"start":{"type":"Invoice"},"filters":[{"at":0,"holds":"big"},{"at":0,"holds":"late_payer"}],"return":{"count":{"distinct_at":0}}}`
	env, in := counterEnv(t, w, ask, metric)
	res, err := RunSwarm(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	v, dec := decisionOf(t, res)
	if !asked(w, bigExplain) || !asked(w, popExplain) {
		t.Fatalf("both rules should have been explained, the big one first: %v %v\n%s\n%+v", asked(w, bigExplain), asked(w, popExplain), text, res.Agents)
	}
	if removals(dec) != 2 || len(dec.RestsOn) != 3 || len(v.Candidate.Proof.Why) != 1 {
		t.Fatalf("restsOn %v, why %+v, %d removals", dec.RestsOn, v.Candidate.Proof.Why, removals(dec))
	}
	seen := map[findings.ClaimID]bool{}
	for _, id := range dec.RestsOn {
		if seen[id] {
			t.Fatalf("a claim rested on twice: %v", dec.RestsOn)
		}
		seen[id] = true
		if _, ok := v.Candidate.Proof.ClaimByID(id); !ok {
			t.Fatalf("rests on %s, which is no claim", id)
		}
	}
}
