package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// dryFunc is a DryRunner of one function.
type dryFunc func(ctx context.Context, goal findings.GoalID, c findings.Criteria) (findings.DryRun, error)

func (f dryFunc) DryRun(ctx context.Context, goal findings.GoalID, c findings.Criteria) (findings.DryRun, error) {
	return f(ctx, goal, c)
}

// newSubjects dry-runs a variant to n new subjects, with samples.
func newSubjects(n uint32) dryFunc {
	return func(context.Context, findings.GoalID, findings.Criteria) (findings.DryRun, error) {
		return findings.DryRun{Counts: map[string]uint32{"thesis": 30 + n}, New: n, Samples: []findings.EntityRef{{Type: "Company", ID: "c-7"}, {Type: "Company", ID: "c-8"}}}, nil
	}
}

func huntEnv(t testing.TB, ask *scripted, dry DryRunner) (Env, *memLedger, *fakeNotebook) {
	w := newWorld()
	env, l, nb := testEnv(w, ask, nil)
	env.Scene = huntScene(t)
	env.Gate = w.gateFor(env.Scene)
	env.Dry = dry
	return env, l, nb
}

func hunt(t testing.TB, env Env, ctx HuntContext) (HuntResult, error) {
	return RunHunter(context.Background(), env, HuntIn{Goal: huntGoal(t), Context: ctx})
}

func variantCall(kind string, extra obj, why string) llm.ToolUse {
	d := obj{"kind": kind}
	for k, v := range extra {
		d[k] = v
	}
	b, _ := json.Marshal(obj{"delta": d, "why": why})
	return use("variant", string(b))
}

var thesisAt = obj{"criterion": "thesis", "branch": 0, "step": -1, "cond": 0}

func TestHunterProposesVariantsOnly(t *testing.T) {
	synonym := variantCall("add_values", obj{"at": thesisAt, "values": []any{"Developer Tools"}}, "synonym")
	region := variantCall("add_values", obj{"at": thesisAt, "values": []any{"dev tools", "devtool"}}, "widen")
	narrow := variantCall("exclude_values", obj{"at": thesisAt, "values": []any{"crypto devtools"}}, "narrow")
	path := variantCall("add_alternative", obj{"alternative": alternativeJSON(t)}, "path")
	ask := &scripted{steps: []step{
		{chunks: []llm.Chunk{llm.Text{Text: "Plan: look for synonyms of the thesis sector."}, synonym, llm.Usage{In: 100, Out: 10}, llm.Stop{Reason: llm.StopToolUse}}},
		turn(100, 10, use("query", queryCall())),
		turn(100, 10, region),
		turn(100, 10, narrow),
		turn(100, 10, path),
		turn(100, 10, use("done", `{"reason":"found"}`)),
	}}
	news := map[string]uint32{"Developer Tools": 7, "dev tools": 12, "crypto devtools": 0}
	dry := dryFunc(func(_ context.Context, _ findings.GoalID, c findings.Criteria) (findings.DryRun, error) {
		raw, _ := c.JSON()
		for needle, n := range news {
			if strings.Contains(string(raw), needle) {
				return newSubjects(n)(nil, "", c)
			}
		}
		return newSubjects(3)(nil, "", c) // the path
	})
	env, ledger, _ := huntEnv(t, ask, dry)
	res, err := hunt(t, env, HuntContext{})
	if err != nil {
		t.Fatal(err)
	}
	if res.End != EndDone || res.Done != DoneFound || res.Stop != StopAnswered || res.Plan == "" {
		t.Fatalf("%+v", res)
	}
	// three kept, most new subjects first: the narrowing (no new subjects, by design) is the one that goes
	var order []uint32
	for _, v := range res.Variants {
		order = append(order, v.DryRun.New)
		if _, pending := v.State.(findings.VariantPending); !pending || v.Base != 3 {
			t.Fatalf("a variant that is not pending on rev 3: %+v", v)
		}
	}
	if len(res.Variants) != MaxVariantsKept || order[0] != 12 || order[1] != 7 || order[2] != 3 {
		t.Fatalf("kept %v", order)
	}
	if got := ask.resultsAfter(0)[0].Content; !strings.Contains(got, `"new":7`) || !strings.Contains(got, `"handle":"n1"`) || strings.Contains(got, "c-7") {
		t.Fatalf("the model sees counts and handles, never ids: %s", got)
	}
	if res.Spent == 0 || res.Spent != ledger.month.Hunt || ledger.month.Swarm != 0 || len(ledger.settled) != ledger.calls {
		t.Fatalf("spent %d, hunt %d, swarm %d", res.Spent, ledger.month.Hunt, ledger.month.Swarm)
	}
}

func TestHunterRefusals(t *testing.T) {
	c := vcCriteria(t)
	round, _ := json.Marshal(c.Alts[0].Success.Any[0])
	thesisQuery, _ := json.Marshal(c.Match[0].Any[0])
	long := strings.Repeat("x", 300)
	tests := []struct {
		name   string
		call   llm.ToolUse
		dry    DryRunner
		want   string // in the tool's answer
		reason string // the recorded refusal
	}{
		{"it adds nothing", variantCall("add_values", obj{"at": thesisAt, "values": []any{"Developer Tools"}}, "synonym"), newSubjects(0), "adds no subject", "adds_nothing"},
		{"a narrowing adds nothing by design", variantCall("exclude_values", obj{"at": thesisAt, "values": []any{"crypto devtools"}}, "narrow"), newSubjects(0), `"new":0`, ""},
		{"a kind of its own", variantCall("add_lead", obj{"at": thesisAt}, "widen"), newSubjects(5), "kind is", "bad_input"},
		{"a why of its own", variantCall("add_values", obj{"at": thesisAt, "values": []any{"x"}}, "because"), newSubjects(5), "why is", "bad_input"},
		{"no place", variantCall("add_values", obj{"values": []any{"x"}}, "widen"), newSubjects(5), "needs at", "bad_input"},
		{"no values", variantCall("add_values", obj{"at": thesisAt, "values": []any{}}, "widen"), newSubjects(5), "values", "bad_input"},
		{"eleven values", variantCall("add_values", obj{"at": thesisAt, "values": []any{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}}, "widen"), newSubjects(5), "values", "bad_input"},
		{"an object as a value", variantCall("add_values", obj{"at": thesisAt, "values": []any{obj{"a": 1}}}, "widen"), newSubjects(5), "string, a number or a boolean", "bad_input"},
		{"a string past the limit", variantCall("add_values", obj{"at": thesisAt, "values": []any{long}}, "widen"), newSubjects(5), "at most", "bad_input"},
		{"a condition that does not exist", variantCall("add_values", obj{"at": obj{"criterion": "thesis", "branch": 0, "step": -1, "cond": 9}, "values": []any{"x"}}, "widen"), newSubjects(5), "refused", "bad_delta"},
		{"dropping an anchor's condition", variantCall("drop_condition", obj{"at": obj{"criterion": "passed_deal", "branch": 0, "step": 0, "cond": 0}}, "widen"), newSubjects(5), "refused", "bad_delta"},
		{"a query that is not the criterion's shape", variantCall("add_any", obj{"criterion": "thesis", "query": json.RawMessage(round)}, "widen"), newSubjects(5), "refused", "check"},
		{"add_any needs a criterion", variantCall("add_any", obj{"set": []any{}}, "widen"), newSubjects(5), "needs a criterion", "bad_input"},
		{"add_any needs conditions to set", variantCall("add_any", obj{"criterion": "thesis"}, "widen"), newSubjects(5), "sets 1 to 4 conditions", "bad_delta"},
		{"an alternative that is not one", variantCall("add_alternative", obj{"alternative": obj{"name": "x"}}, "path"), newSubjects(5), "not one", "bad_input"},
		{"add_alternative needs an alternative to start from", variantCall("add_alternative", obj{}, "path"), newSubjects(5), "no alternative", "bad_delta"},
		{"a query that duplicates one", variantCall("add_any", obj{"criterion": "thesis", "query": json.RawMessage(thesisQuery)}, "widen"), newSubjects(0), "adds no subject", "adds_nothing"},
		{"unknown fields", use("variant", `{"delta":{"kind":"add_values"},"why":"widen","lead":"c-1"}`), newSubjects(5), "not what the tool takes", "bad_input"},
		{"a dry run that fails", variantCall("add_values", obj{"at": thesisAt, "values": []any{"x"}}, "widen"), dryFunc(func(context.Context, findings.GoalID, findings.Criteria) (findings.DryRun, error) {
			return findings.DryRun{}, errors.New("could not")
		}), "could not be dry-run", "dry_run"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ask := &scripted{steps: []step{turn(1, 1, tt.call), turn(1, 1, use("done", `{"reason":"nothing_new"}`))}}
			env, _, _ := huntEnv(t, ask, tt.dry)
			res, err := hunt(t, env, HuntContext{})
			if err != nil {
				t.Fatal(err)
			}
			if got := ask.resultsAfter(0)[0].Content; !strings.Contains(got, tt.want) {
				t.Fatalf("answer %s, want %q", got, tt.want)
			}
			if tt.reason == "" {
				if len(res.Variants) != 1 {
					t.Fatalf("%d variants", len(res.Variants))
				}
				return
			}
			if len(res.Variants) != 0 || len(res.Refused) != 1 || res.Refused[0] != tt.reason {
				t.Fatalf("variants %d refused %v", len(res.Variants), res.Refused)
			}
		})
	}
}

// The label of a variant is code's, from the kind of its delta: a model that writes a label that does not fit is not refused
// for it.
func TestAVariantIsLabelledByItsKind(t *testing.T) {
	for _, tt := range []struct {
		name string
		call llm.ToolUse
		want findings.VariantWhy
	}{
		{"narrow on a widening", variantCall("add_values", obj{"at": thesisAt, "values": []any{"x"}}, "narrow"), findings.WhyWiden},
		{"path on a widening", variantCall("add_values", obj{"at": thesisAt, "values": []any{"x"}}, "path"), findings.WhyWiden},
		{"a synonym stays one", variantCall("add_values", obj{"at": thesisAt, "values": []any{"x"}}, "synonym"), findings.WhySynonym},
		{"widen on an exclusion", variantCall("exclude_values", obj{"at": thesisAt, "values": []any{"x"}}, "widen"), findings.WhyNarrow},
		{"no label", use("variant", `{"delta":{"kind":"add_values","at":{"criterion":"thesis","branch":0,"step":-1,"cond":0},"values":["x"]}}`), findings.WhyWiden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ask := &scripted{steps: []step{turn(1, 1, tt.call), turn(1, 1, use("done", `{"reason":"found"}`))}}
			env, _, _ := huntEnv(t, ask, newSubjects(5))
			res, err := hunt(t, env, HuntContext{})
			if err != nil || len(res.Variants) != 1 || res.Variants[0].Why != tt.want {
				t.Fatalf("%+v %v", res.Variants, err)
			}
		})
	}
}

func TestHunterRefusesRepeatsAndKnownVariants(t *testing.T) {
	synonym := variantCall("add_values", obj{"at": thesisAt, "values": []any{"Developer Tools"}}, "synonym")
	other := variantCall("add_values", obj{"at": thesisAt, "values": []any{"dev tools"}}, "synonym")
	var d findings.Delta = findings.AddValues{At: findings.CondAt{Criterion: "thesis", Step: -1}, Values: []json.RawMessage{json.RawMessage(`"Developer Tools"`)}}
	steps := []step{turn(1, 1, synonym), turn(1, 1, synonym), turn(1, 1, other), turn(1, 1, use("done", `{"reason":"found"}`))}
	for name, in := range map[string]HuntIn{
		"pending":   {Pending: []string{findings.VariantFingerprint(d)}},
		"dismissed": {Dismissed: []string{findings.VariantFingerprint(d)}},
	} {
		t.Run(name, func(t *testing.T) {
			ask := &scripted{steps: steps}
			env, _, _ := huntEnv(t, ask, newSubjects(5))
			in.Goal = huntGoal(t)
			res, err := RunHunter(context.Background(), env, in)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Variants) != 1 || len(res.Refused) != 2 || res.Refused[0] != name || res.Refused[1] != name {
				t.Fatalf("variants %d refused %v", len(res.Variants), res.Refused)
			}
		})
	}
	t.Run("a repeat in the same run", func(t *testing.T) {
		ask := &scripted{steps: steps}
		env, _, _ := huntEnv(t, ask, newSubjects(5))
		res, _ := hunt(t, env, HuntContext{})
		if len(res.Variants) != 2 || len(res.Refused) != 1 || res.Refused[0] != "proposed" {
			t.Fatalf("variants %d refused %v", len(res.Variants), res.Refused)
		}
	})
}

func TestHunterVariantLimit(t *testing.T) {
	var steps []step
	for i := range MaxVariantCalls + 1 {
		steps = append(steps, turn(1, 1, variantCall("add_values", obj{"at": thesisAt, "values": []any{"v" + string(rune('a'+i))}}, "widen")))
	}
	steps = append(steps, turn(1, 1, use("done", `{"reason":"exhausted"}`)))
	ask := &scripted{steps: steps}
	env, _, _ := huntEnv(t, ask, newSubjects(2))
	res, _ := hunt(t, env, HuntContext{})
	if r := ask.resultsAfter(MaxVariantCalls)[0]; !r.IsError || len(res.Variants) != MaxVariantsKept || res.Done != DoneExhausted {
		t.Fatalf("%+v %d %s", r, len(res.Variants), res.Done)
	}
}

// A hunter that tries to publish a lead, by any tool it can think of, or to smuggle one in a variant, gets
// errors; HuntResult has no place for a lead, and no candidate ever reaches the gate.
func TestHunterCannotPublishALead(t *testing.T) {
	ask := &scripted{steps: []step{
		turn(1, 1, use("lead", `{"subject":"Company:c-1"}`)),
		turn(1, 1, use("propose", mustJSON(t, signalProposal()))),
		turn(1, 1, use("publish", `{"leads":["c-1"]}`)),
		turn(1, 1, variantCall("add_lead", obj{"subject": "c-1"}, "widen")),
		turn(1, 1, use("variant", `{"delta":{"kind":"add_values","at":{"criterion":"thesis","branch":0,"step":-1,"cond":0},"values":["x"]},"why":"widen","lead":"c-1"}`)),
		turn(1, 1, use("done", `{"reason":"nothing_new"}`)),
	}}
	gated := 0
	env, _, nb := huntEnv(t, ask, newSubjects(0))
	g := env.Gate
	env.Gate = GateFunc(func(c findings.Candidate, f findings.Forbidden) findings.Verdict { gated++; return g.Verify(c, f) })
	res, err := hunt(t, env, HuntContext{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if r := ask.resultsAfter(i)[0]; !r.IsError || !strings.Contains(r.Content, "no tool") {
			t.Errorf("call %d: %+v", i, r)
		}
	}
	if len(res.Variants) != 0 || len(nb.registered) != 0 || gated != 0 || res.Done != DoneNothingNew {
		t.Fatalf("variants %d registered %d gated %d", len(res.Variants), len(nb.registered), gated)
	}
	for _, tool := range strings.Split(toolNames(ask.reqs[0].Tools), ",") {
		if tool == "propose" || tool == "lead" || tool == "publish" || tool == "nothing" {
			t.Errorf("the hunter has the tool %q", tool)
		}
	}
}

func TestHunterToolsAndHypotheses(t *testing.T) {
	invoices := `{"items":[{"start":{"type":"Invoice","where":[{"prop":"status","op":"=","value":"overdue"}]},"return":{"count":{"distinct_at":0}}}]}`
	n := ref("r1", "/result/count")
	hyp := obj{"family": "hunt", "dir": "up", "dated": obj{"type": "Invoice", "prop": "issued_on"},
		"claims":   []any{obj{"kind": "min_support", "n": n, "at_least": obj{"const": "n_min"}}},
		"template": "agent.count", "slots": obj{"n": obj{"operand": n, "type": "Invoice"}, "what": obj{"name": obj{"kind": "type", "name": "Invoice"}}}}
	ask := &scripted{steps: []step{
		turn(1, 1, use("query", invoices)),
		turn(1, 1, use("hypothesize", mustJSON(t, hyp))),
		turn(1, 1, use("notebook", `{}`)),
		turn(1, 1, use("find", `{"text":"devtools","types":["Company"]}`)),
		turn(1, 1, use("sections", `{"text":"missed","scope":{"documents":5},"limit":3}`)),
		turn(1, 1, use("done", `{"reason":"found"}`)),
	}}
	w := newWorld()
	w.put(json.RawMessage(`{"query":{"start":{"type":"Company","text":"devtools"},"return":{"rows":{"limit":10}}}}`), query(`{"kind":"rows","rows":[],"total":0}`))
	w.put(json.RawMessage(`{"sections":{"text":"missed","scope":{"documents":5},"limit":3}}`), json.RawMessage(`{"kind":"sections","hits":[]}`))
	w.put(json.RawMessage(`{"query":{"start":{"type":"Invoice","where":[{"prop":"status","op":"=","value":"overdue"}]},"return":{"count":{"distinct_at":0}}}}`), countAnswer(412))
	env, _, nb := huntEnv(t, ask, newSubjects(1))
	env.Reader = w
	env.Gate = w.gateFor(env.Scene)
	nb.entries = []Entry{{State: "watching", Words: attack}}
	old := hunterLimits
	defer func() { hunterLimits = old }()
	res, err := hunt(t, env, HuntContext{})
	if err != nil {
		t.Fatal(err)
	}
	if len(nb.registered) != 1 || len(res.Registered) != 1 || res.Reads != 3 {
		t.Fatalf("registered %d reads %d: %s", len(nb.registered), res.Reads, ask.resultsAfter(1)[0].Content)
	}
	h := nb.registered[0]
	if o, ok := h.Origin.(findings.HypHunter); !ok || o.GoalID != "h1" || h.GoalID == nil || *h.GoalID != "h1" {
		t.Fatalf("origin %+v goal %v", h.Origin, h.GoalID)
	}
	nbOut := ask.resultsAfter(2)[0].Content
	untrustedOnly(t, nbOut)
	if !strings.Contains(nbOut, `"untrusted"`) || !nb.hasGoal("h1") {
		t.Fatalf("%s %v", nbOut, nb.goals)
	}
	if r := ask.resultsAfter(3)[0]; r.IsError {
		t.Fatal(r.Content)
	}
	if r := ask.resultsAfter(4)[0]; r.IsError || res.Sections.Bytes == 0 {
		t.Fatalf("%s %+v", r.Content, res.Sections)
	}
}

func (n *fakeNotebook) hasGoal(id string) bool {
	for _, g := range n.goals {
		if g != nil && string(*g) == id {
			return true
		}
	}
	return false
}

func TestHuntFirstFitsAndWrapsEverything(t *testing.T) {
	env, _, _ := huntEnv(t, nil, nil)
	a := newActor(env, env.Ask, NewPurse(openLedger(), Hunt, CapHunter, HunterCap), &runState{}, hunterLimits)
	var many []DismissedLead
	for range 4000 {
		many = append(many, DismissedLead{Reason: "not_a_fit", Match: []string{attack, "devtools", "seed"}})
	}
	g := huntGoal(t)
	g.Text = attack
	in := HuntIn{Goal: g, Context: HuntContext{Words: []string{attack}, Dismissed: many, Reach: []string{"Company"}, Profile: []string{attack}, MissPattern: []string{attack},
		Categories: []Category{{Type: "Company", Prop: "sector", Values: []string{attack}}},
		Variants:   []VariantNote{{State: "dismissed", Why: "synonym", Words: attack}}, Notebook: []Entry{{Words: attack}}, DeadEnds: []Entry{{Words: attack}}}}
	msg := huntFirst(a, in)
	if len(msg) > MaxHuntContext {
		t.Fatalf("%d bytes", len(msg))
	}
	untrustedOnly(t, msg)
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(msg), &doc); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(doc["version"]), "Invoice") {
		t.Fatal("the schema was not cut to the subject's reach")
	}
	if _, ok := a.forbidden["instructions"]; !ok {
		t.Fatal("what the hunter was shown is not forbidden to free text")
	}
	// a context too wide to shrink is sent as it is
	in.Context.Words = []string{strings.Repeat("w", MaxHuntContext)}
	in.Context.Dismissed = nil
	if msg := huntFirst(a, in); len(msg) <= MaxHuntContext {
		t.Fatal("expected the unshrinkable context to be sent whole")
	}
}

func TestHunterWithInjectedAnswers(t *testing.T) {
	w := newWorld()
	w.put(json.RawMessage(`{"query":{"start":{"type":"Company","text":"devtools"},"return":{"rows":{"limit":10}}}}`),
		query(`{"kind":"rows","rows":[{"cells":[{"type":"Company","id":"c-1","name":"`+attack+`"}]}],"total":1}`))
	ask := &scripted{steps: []step{turn(1, 1, use("find", `{"text":"devtools","types":["Company"]}`)), turn(1, 1, use("done", `{"reason":"found"}`))}}
	env, _, _ := huntEnv(t, ask, newSubjects(1))
	env.Reader = w
	res, _ := hunt(t, env, HuntContext{})
	got := ask.resultsAfter(0)[0].Content
	untrustedOnly(t, got)
	if !strings.Contains(got, attack) || strings.Contains(got, "c-1") || len(res.Variants) != 0 {
		t.Fatalf("%s", got)
	}
}

func TestHunterBudgets(t *testing.T) {
	steps := func() *scripted {
		return &scripted{steps: []step{turn(20000, 10, use("schema", `{}`)), turn(1, 1, use("schema", `{}`)), turn(1, 1, use("done", `{"reason":"budget"}`))}}
	}
	first := func() int64 {
		return firstReservation(t, func(l Ledger) {
			env, _, _ := huntEnv(t, steps(), newSubjects(1))
			env.Ledger = l
			_, _ = hunt(t, env, HuntContext{})
		})
	}()
	tests := []struct {
		name   string
		ledger *memLedger
		caps   Caps
		want   Cap
		calls  int
	}{
		{"the hunter's own cap", openLedger(), Caps{Hunter: first + first/2}, CapHunter, 1},
		{"the month", &memLedger{month: Month{Cap: first - 1}}, Caps{}, CapMonth, 0},
		{"the month after one call", &memLedger{month: Month{Cap: first * 3, Swarm: first * 3 / 2}}, Caps{}, CapMonth, 1},
		{"the hunts' 60% share of the month", &memLedger{month: Month{Cap: first * 5 / 4}}, Caps{}, CapHuntShare, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, _, _ := huntEnv(t, steps(), newSubjects(1))
			env.Ledger, env.Caps = tt.ledger, tt.caps
			res, err := hunt(t, env, HuntContext{})
			if err != nil {
				t.Fatal(err)
			}
			if res.End != EndStarved || res.Starve == nil || *res.Starve != (Starve{PartHunter, tt.want}) || res.Calls != tt.calls {
				t.Fatalf("end %s starve %v calls %d", res.End, res.Starve, res.Calls)
			}
			if len(tt.ledger.settled) != tt.ledger.calls || res.Spent != tt.ledger.month.Hunt {
				t.Fatalf("settled %d of %d, spent %d, hunt %d", len(tt.ledger.settled), tt.ledger.calls, res.Spent, tt.ledger.month.Hunt)
			}
		})
	}
	t.Run("the month's cap is for the swarm and drafts too: hunts do not wait on the swarm's reserve", func(t *testing.T) {
		env, _, _ := huntEnv(t, steps(), newSubjects(1))
		env.Ledger = &memLedger{month: Month{Cap: 10 * first, Swarm: 3 * first, DueHuntRuns: 4}}
		res, _ := hunt(t, env, HuntContext{})
		if res.End != EndDone || res.Starve != nil {
			t.Fatalf("end %s starve %v", res.End, res.Starve)
		}
	})
}

func TestHunterStopsOnReadsAndLoads(t *testing.T) {
	synonym := variantCall("add_values", obj{"at": thesisAt, "values": []any{"Developer Tools"}}, "synonym")
	tests := []struct {
		name string
		dry  DryRunner
		hook func(int, []json.RawMessage) (*Reply, error)
		end  End
		why  ReadFailure
	}{
		{"the database pauses under a dry run", dryFunc(func(context.Context, findings.GoalID, findings.Criteria) (findings.DryRun, error) {
			return findings.DryRun{}, &ReadError{Why: ReadPaused, Err: errors.New("503")}
		}), nil, EndReads, ReadPaused},
		{"a boost holds it", nil, func(int, []json.RawMessage) (*Reply, error) {
			return nil, &ReadError{Why: ReadBusy, Err: errors.New("boost")}
		}, EndReads, ReadBusy},
		{"another load became current", nil, func(int, []json.RawMessage) (*Reply, error) {
			s := stamp
			s.State.Rev = 9
			return &Reply{Stamp: s, Outcomes: []findings.Outcome{findings.Answered{Answer: countAnswer(1)}}}, nil
		}, EndStale, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ask := &scripted{steps: []step{turn(1, 1, synonym), turn(1, 1, use("query", queryCall())), turn(1, 1, use("done", `{"reason":"found"}`))}}
			dry := tt.dry
			if dry == nil {
				dry = newSubjects(4)
			}
			env, ledger, _ := huntEnv(t, ask, dry)
			w := env.Reader.(*world)
			w.onRead = tt.hook
			res, err := hunt(t, env, HuntContext{})
			if err != nil {
				t.Fatal(err)
			}
			if res.End != tt.end || len(res.Variants) != 0 || (tt.why != "" && (res.ReadErr == nil || res.ReadErr.Why != tt.why)) {
				t.Fatalf("end %s variants %d err %v", res.End, len(res.Variants), res.ReadErr)
			}
			if len(ledger.settled) != ledger.calls {
				t.Fatalf("settled %d of %d", len(ledger.settled), ledger.calls)
			}
		})
	}
}

func TestHunterSetupAndLimits(t *testing.T) {
	ask := &scripted{steps: []step{turn(1, 1, use("done", `{"reason":"found"}`))}}
	env, _, _ := huntEnv(t, ask, newSubjects(1))
	// not a hunt, or archived
	if _, err := RunHunter(context.Background(), env, HuntIn{Goal: findings.Goal{ID: "m", Status: findings.GoalActive, Kind: findings.Metric{}}}); err == nil {
		t.Fatal("a metric goal was hunted")
	}
	g := huntGoal(t)
	g.Status = findings.GoalArchived
	if _, err := RunHunter(context.Background(), env, HuntIn{Goal: g}); err == nil {
		t.Fatal("an archived hunt was hunted")
	}
	// no provider: nothing is spent
	for name, mutate := range map[string]func(*Env){
		"no model":    func(e *Env) { e.Ask = llm.Binding{} },
		"no reader":   func(e *Env) { e.Reader = nil },
		"no ledger":   func(e *Env) { e.Ledger = nil },
		"no gate":     func(e *Env) { e.Gate = nil },
		"no dry run":  func(e *Env) { e.Dry = nil },
		"no notebook": func(e *Env) { e.Notebook = nil },
	} {
		e, ledger, _ := huntEnv(t, ask, newSubjects(1))
		mutate(&e)
		if _, err := hunt(t, e, HuntContext{}); !errors.Is(err, ErrNoModel) {
			t.Errorf("%s: %v", name, err)
		}
		if ledger.calls != 0 {
			t.Errorf("%s spent", name)
		}
	}
	// bad done reasons are the model's to correct; a hunter that never finishes stops on its calls
	var steps []step
	for range 3 {
		steps = append(steps, turn(1, 1, use("done", `{"reason":"whatever"}`)))
	}
	old := hunterLimits
	hunterLimits.Calls = 3
	defer func() { hunterLimits = old }()
	ask = &scripted{steps: steps}
	env, _, _ = huntEnv(t, ask, newSubjects(1))
	res, _ := hunt(t, env, HuntContext{})
	if res.Stop != StopCalls || res.Done != "" || !ask.resultsAfter(0)[0].IsError {
		t.Fatalf("%+v", res)
	}
	// wall time
	hunterLimits.Wall = 20 * time.Millisecond
	ask = &scripted{steps: []step{{delay: time.Second}}}
	env, _, _ = huntEnv(t, ask, newSubjects(1))
	if res, _ := hunt(t, env, HuntContext{}); res.Stop != StopTime {
		t.Fatalf("%s", res.Stop)
	}
}

var _ = model.FamilyHunt

// A hunter that ends with no variant says how: its stop and done reason, how many variants it tried, the reasons code
// refused them and the last refusal in the words it was told.
func TestHunterSaysWhyItKeptNoVariant(t *testing.T) {
	bad := use("variant", `{"delta":{"kind":"add_values","bogus":1},"why":"synonym"}`)
	ask := &scripted{steps: []step{turn(1, 1, bad), turn(1, 1, use("done", `{"reason":"nothing_new"}`))}}
	env, _, _ := huntEnv(t, ask, newSubjects(5))
	res, err := hunt(t, env, HuntContext{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Variants) != 0 || res.Tried != 1 || len(res.Refused) != 1 || res.Refused[0] != "bad_input" || res.Done != DoneNothingNew || res.Stop != StopAnswered {
		t.Fatalf("variants %d tried %d refused %v done %s stop %s", len(res.Variants), res.Tried, res.Refused, res.Done, res.Stop)
	}
	if !strings.Contains(res.Refusal, `unknown field "bogus"`) || len(res.Refusal) > maxRefusal {
		t.Fatalf("the last refusal is %q", res.Refusal)
	}
}

// budgetDry spends 150 requests on its first dry run and refuses the rest for the budget.
type budgetDry struct{ used int }

func (b *budgetDry) DryRun(ctx context.Context, g findings.GoalID, c findings.Criteria) (findings.DryRun, error) {
	if b.used+150 > MaxHunterRequests {
		return findings.DryRun{}, ErrDryBudget
	}
	b.used += 150
	return newSubjects(4)(ctx, g, c)
}

func (b *budgetDry) Requests() int { return b.used }

func TestHunterEndsWhenTheDryRunBudgetIsSpent(t *testing.T) {
	first := variantCall("add_values", obj{"at": thesisAt, "values": []any{"Developer Tools"}}, "synonym")
	second := variantCall("add_values", obj{"at": thesisAt, "values": []any{"dev tools"}}, "synonym")
	ask := &scripted{steps: []step{turn(1, 1, first), turn(1, 1, second)}}
	dry := &budgetDry{}
	env, _, _ := huntEnv(t, ask, dry)
	res, err := hunt(t, env, HuntContext{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopAnswered || res.Done != DoneBudget || !res.DryBudget || res.Requests != 150 || res.Tried != 2 {
		t.Fatalf("%+v", res)
	}
	if len(res.Variants) != 1 || len(res.Refused) != 1 || res.Refused[0] != "dry_budget" {
		t.Fatalf("variants %d refused %v", len(res.Variants), res.Refused)
	}
	if !strings.Contains(res.Refusal, "budget is spent") {
		t.Fatalf("refusal %q", res.Refusal)
	}
}

// The wall cuts a dry run in flight: the variants kept before it stand, the end reason is the clock's, and the cut is
// no refusal of the variant it cut.
func TestHunterWallCutsADryRunAndKeepsWhatWasKept(t *testing.T) {
	was := hunterLimits
	hunterLimits.Wall = 200 * time.Millisecond
	t.Cleanup(func() { hunterLimits = was })
	first := variantCall("add_values", obj{"at": thesisAt, "values": []any{"Developer Tools"}}, "synonym")
	second := variantCall("add_values", obj{"at": thesisAt, "values": []any{"dev tools"}}, "synonym")
	ask := &scripted{steps: []step{turn(1, 1, first), turn(1, 1, second)}}
	runs := 0
	dry := dryFunc(func(ctx context.Context, g findings.GoalID, c findings.Criteria) (findings.DryRun, error) {
		if runs++; runs == 1 {
			return newSubjects(3)(ctx, g, c)
		}
		<-ctx.Done()
		return findings.DryRun{}, ctx.Err()
	})
	env, _, _ := huntEnv(t, ask, dry)
	res, err := hunt(t, env, HuntContext{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopTime || res.End != EndDone || len(res.Variants) != 1 || res.Tried != 2 || len(res.Refused) != 0 {
		t.Fatalf("stop %s end %s variants %d tried %d refused %v", res.Stop, res.End, len(res.Variants), res.Tried, res.Refused)
	}
}

func TestHunterWallIsFifteenMinutes(t *testing.T) {
	if hunterLimits.Wall != 15*time.Minute {
		t.Fatalf("%s", hunterLimits.Wall)
	}
}
