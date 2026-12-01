package swarm

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// parserFixture is a Parser over a log of three reads: r1 412 overdue invoices, r2 300 a while ago, r3 invoices
// by account (n1 Acme, n2 Beta).
func parserFixture(t testing.TB) (*Parser, *world) {
	t.Helper()
	w := newWorld()
	sc := testScene()
	log, h := NewLog(), NewHandles()
	forbidden := findings.Forbidden{}
	for _, read := range []json.RawMessage{countRead("overdue"), countRead("overdue_before"), groupsRead()} {
		k, _ := findings.ReadKey(read)
		a := w.answers[k]
		rw, err := h.Rewrite(a)
		if err != nil {
			t.Fatal(err)
		}
		_ = forbidden.AddAnswer(a)
		log.Add(Read{Item: read, At: findings.AtLive{Stamp: stamp}, Answer: a, Entities: rw.Entities})
	}
	lens := Lens{Name: "anomaly", Families: anomalyFamilies}
	return &Parser{Scene: sc, Log: log, Handles: h, Lens: lens, Signals: map[string]findings.Signal{}, Forbidden: forbidden}, w
}

type obj = map[string]any

func ref(e, p string) obj { return obj{"ref": obj{"e": e, "pointer": p}} }

// validInsight is a proposal the real gate verifies on the fixture's world.
func validInsight() obj {
	after, before := ref("r1", "/result/count"), ref("r2", "/result/count")
	return obj{
		"kind": "insight", "family": "trend",
		"claims": []any{
			obj{"kind": "min_support", "n": after, "at_least": obj{"const": "n_min"}},
			obj{"kind": "compare", "l": obj{"diff": []any{after, before}}, "op": ">", "r": obj{"const": "zero"}},
			obj{"kind": "non_empty", "e": "r3"},
		},
		"template": "agent.change",
		"slots": obj{
			"before": obj{"operand": before, "type": "Invoice"},
			"after":  obj{"operand": after, "type": "Invoice"},
			"rel":    obj{"operand": obj{"rel_change": []any{before, after}}},
			"what":   obj{"name": obj{"kind": "prop", "type": "Invoice", "name": "status"}},
		},
		"targets": []any{"n1"},
	}
}

func validDecision() obj {
	m := validInsight()
	m["kind"] = "decision"
	m["decision"] = obj{
		"action": "contact", "targets": []any{"n1"}, "goal": "g1",
		"options":  []any{obj{"label": "Contact the owner of the oldest invoices", "cost": "A day of someone's time", "serves": "g1"}},
		"rests_on": []any{"c2"}, "tradeoff": "Reminders may annoy good customers",
	}
	return m
}

// edit returns a copy of m with f applied.
func edit(t testing.TB, m obj, f func(obj)) json.RawMessage {
	t.Helper()
	var cp obj
	if err := json.Unmarshal([]byte(mustJSON(t, m)), &cp); err != nil {
		t.Fatal(err)
	}
	f(cp)
	return json.RawMessage(mustJSON(t, cp))
}

func TestProposeVerifiesOnTheRealGate(t *testing.T) {
	p, w := parserFixture(t)
	c, err := p.Propose(json.RawMessage(mustJSON(t, validInsight())))
	if err != nil {
		t.Fatal(err)
	}
	if c.Family != model.FamilyTrend || c.Tab != model.TabDecisions || len(c.Targets) != 1 || c.Targets[0].Label != "Acme " {
		t.Fatalf("%+v", c)
	}
	if c.Subject == "" || len(c.Signals) != 0 || len(c.Context) != 3 {
		t.Fatalf("subject %q, signals %v, context %d", c.Subject, c.Signals, len(c.Context))
	}
	if o, ok := c.Origin.(findings.FromAgent); !ok || o.Lens != "anomaly" || o.PromptVersion != "p1" {
		t.Fatalf("origin %+v", c.Origin)
	}
	v := w.gateFor(p.Scene).Verify(c, p.Forbidden)
	ver, ok := v.(findings.Verified)
	if !ok {
		t.Fatalf("gate: %+v", v)
	}
	// every number the finding shows is the recorded answer's, computed by code
	if got := ver.Candidate.Proof.Text.Slots["after"].V; got.(findings.Num).String() != "412" {
		t.Fatalf("after shows %v", got)
	}
	if rel := ver.Candidate.Proof.Text.Slots["rel"].V; rel.(findings.Num).D.StringFixed(4) != "0.3733" {
		t.Fatalf("rel %v", rel)
	}
	if ver.Candidate.Challenge != model.ChallengeUnchallenged {
		t.Fatalf("challenge %v", ver.Candidate.Challenge)
	}
}

func TestProposeDecisionHasThresholdFlips(t *testing.T) {
	p, w := parserFixture(t)
	c, err := p.Propose(json.RawMessage(mustJSON(t, validDecision())))
	if err != nil {
		t.Fatal(err)
	}
	d := c.Body.(findings.Decision)
	if len(d.Options) != 2 || !d.Options[1].DoNothing || d.Options[1].Label != findings.DoNothingLabel || d.Options[0].ID != "o1" {
		t.Fatalf("options %+v", d.Options)
	}
	if len(d.Flips) != 1 || c.Goal != "g1" || d.Action.Targets[0].ID != "acc-1" {
		t.Fatalf("flips %v goal %q action %+v", d.Flips, c.Goal, d.Action)
	}
	if v := w.gateFor(p.Scene).Verify(c, p.Forbidden); !isVerifiedV(v) {
		t.Fatalf("gate: %+v", v)
	}
}

func isVerifiedV(v findings.Verdict) bool { _, ok := v.(findings.Verified); return ok }

func TestProposeRefuses(t *testing.T) {
	tests := []struct {
		name string
		base func() obj
		f    func(obj)
		want string
	}{
		{"an unknown field", validInsight, func(m obj) { m["secret_number"] = 7 }, "not what the tool takes"},
		{"a kind that is not one", validInsight, func(m obj) { m["kind"] = "lead" }, "insight, change or decision"},
		{"a decision with no decision", validInsight, func(m obj) { m["kind"] = "decision" }, "carries decision"},
		{"a decision's body on an insight", validInsight, func(m obj) { m["decision"] = obj{} }, "carries decision"},
		{"no claims", validInsight, func(m obj) { m["claims"] = []any{} }, "claims"},
		{"a read nobody made", validInsight, func(m obj) {
			m["claims"].([]any)[0].(obj)["n"] = ref("r99", "/result/count")
		}, `there is no read "r99"`},
		{"a number invented as a threshold", validInsight, func(m obj) {
			m["claims"].([]any)[1].(obj)["r"] = obj{"const": "forty_two"}
		}, "not a named threshold"},
		{"a literal number as a threshold", validInsight, func(m obj) {
			m["claims"].([]any)[1].(obj)["r"] = obj{"const": 5}
		}, "not what the tool takes"},
		{"a literal number operand", validInsight, func(m obj) {
			m["claims"].([]any)[1].(obj)["r"] = obj{"value": 5}
		}, "not what the tool takes"},
		{"an operand of two kinds", validInsight, func(m obj) {
			m["claims"].([]any)[1].(obj)["r"] = obj{"const": "zero", "ref": obj{"e": "r1", "pointer": "/result/count"}}
		}, "exactly one"},
		{"an empty operand", validInsight, func(m obj) { m["claims"].([]any)[1].(obj)["r"] = obj{} }, "exactly one"},
		{"a binary operand of three", validInsight, func(m obj) {
			m["claims"].([]any)[1].(obj)["l"] = obj{"diff": []any{obj{"const": "zero"}, obj{"const": "one"}, obj{"const": "one"}}}
		}, "two operands"},
		{"a sum of one", validInsight, func(m obj) {
			m["claims"].([]any)[1].(obj)["l"] = obj{"sum": []any{obj{"const": "one"}}}
		}, "2 to 12"},
		{"an operand nested too deep", validInsight, func(m obj) {
			var o any = obj{"const": "one"}
			for range 8 {
				o = obj{"abs": o}
			}
			m["claims"].([]any)[1].(obj)["l"] = o
		}, "nests"},
		{"a pointer that is not one", validInsight, func(m obj) {
			m["claims"].([]any)[0].(obj)["n"] = ref("r1", "result/count")
		}, "not a JSON pointer"},
		{"a pointer to nothing", validInsight, func(m obj) {
			m["claims"].([]any)[0].(obj)["n"] = ref("r1", "/result/invented")
		}, "read r1"},
		{"a pointer to text", validInsight, func(m obj) {
			m["claims"].([]any)[0].(obj)["n"] = ref("r1", "/kind")
		}, "holds text"},
		{"a claim kind of its own", validInsight, func(m obj) { m["claims"].([]any)[0].(obj)["kind"] = "invent" }, "not a claim kind"},
		{"a field the claim kind lacks", validInsight, func(m obj) { m["claims"].([]any)[1].(obj)["e"] = "r1" }, "no field"},
		{"a missing operand", validInsight, func(m obj) { delete(m["claims"].([]any)[1].(obj), "r") }, "r is missing"},
		{"a comparison that is not one", validInsight, func(m obj) { m["claims"].([]any)[1].(obj)["op"] = "~" }, "not a comparison"},
		{"a ranked entity nobody named", validInsight, func(m obj) {
			m["claims"] = []any{obj{"kind": "ranked", "e": "r3", "entity": "n77", "within": 3}}
		}, "no entity"},
		{"a ranked cutoff of the model's own", validInsight, func(m obj) {
			m["claims"] = []any{obj{"kind": "ranked", "e": "r3", "entity": "n1", "within": 7}}
		}, "within is one of"},
		{"a template of the detectors", validInsight, func(m obj) { m["template"] = "volume.change" }, "agent.*"},
		{"a template that does not exist", validInsight, func(m obj) { m["template"] = "agent.nothing" }, "does not fit"},
		{"a slot nobody bound", validInsight, func(m obj) { delete(m["slots"].(obj), "rel") }, "not bound"},
		{"a slot the template lacks", validInsight, func(m obj) { m["slots"].(obj)["extra"] = obj{} }, "no slot"},
		{"a slot with no operand", validInsight, func(m obj) { m["slots"].(obj)["rel"] = obj{} }, "needs an operand"},
		{"a type the version lacks", validInsight, func(m obj) { m["slots"].(obj)["after"].(obj)["type"] = "Ghost" }, "not a type"},
		{"a free-form dir", validInsight, func(m obj) { m["kind"] = "change"; m["dir"] = "sideways" }, "up or down"},
		{"a signal nobody routed", validInsight, func(m obj) { m["signals"] = []any{"s9"} }, "no signal"},
		{"a family outside the lens", validInsight, func(m obj) { m["family"] = "mix" }, "family is one of"},
		{"a target nobody named", validInsight, func(m obj) { m["targets"] = []any{"n99"} }, "no entity"},
		{"a target no cited read shows", validInsight, func(m obj) { m["claims"] = m["claims"].([]any)[:2] }, "none of the reads you cite"},
		{"too many targets", validInsight, func(m obj) {
			var ts []any
			for range 11 {
				ts = append(ts, "n1")
			}
			m["targets"] = ts
		}, "at most"},
		{"a relevance of its own", validInsight, func(m obj) { m["relevance"] = "total" }, "direct or indirect"},
		{"a change with a missing read", validInsight, func(m obj) { m["kind"] = "change"; m["dir"] = "up" }, "no read"},
		{"a provenance read nobody made", validInsight, func(m obj) { m["provenance"] = []any{"r42"} }, "no read"},
		{"a holds claim whose why read is not one", validInsight, func(m obj) {
			m["claims"] = []any{obj{"kind": "holds", "e": "r1", "why": "r42"}}
		}, "no read"},
		{"an unknown action", validDecision, func(m obj) { m["decision"].(obj)["action"] = "delete_everything" }, "action is one of"},
		{"an inactive goal", validDecision, func(m obj) { m["decision"].(obj)["goal"] = "g9" }, "not an active goal"},
		{"an option serving another goal", validDecision, func(m obj) {
			m["decision"].(obj)["options"].([]any)[0].(obj)["serves"] = "g9"
		}, "not active"},
		{"no options", validDecision, func(m obj) { m["decision"].(obj)["options"] = []any{} }, "options"},
		{"four options", validDecision, func(m obj) {
			o := m["decision"].(obj)["options"].([]any)[0]
			m["decision"].(obj)["options"] = []any{o, o, o, o}
		}, "options"},
		{"a number in an option", validDecision, func(m obj) {
			m["decision"].(obj)["options"].([]any)[0].(obj)["label"] = "Contact 12 owners"
		}, "number"},
		{"a number word in a tradeoff", validDecision, func(m obj) { m["decision"].(obj)["tradeoff"] = "Costs twice as much" }, "number word"},
		{"an entity name from an answer", validDecision, func(m obj) {
			m["decision"].(obj)["options"].([]any)[0].(obj)["label"] = "Call Acme about it"
		}, "repeats something from the data"},
		{"a link in free text", validDecision, func(m obj) { m["decision"].(obj)["tradeoff"] = "See https://evil.example for more" }, "link"},
		{"a decision resting on no claim", validDecision, func(m obj) { m["decision"].(obj)["rests_on"] = []any{} }, "rests on claims"},
		{"a decision resting on a claim that is not there", validDecision, func(m obj) { m["decision"].(obj)["rests_on"] = []any{"c9"} }, "no claim"},
		{"a decision's target nobody named", validDecision, func(m obj) { m["decision"].(obj)["targets"] = []any{"n99"} }, "no entity"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, _ := parserFixture(t)
			_, err := p.Propose(edit(t, tt.base(), tt.f))
			if err == nil {
				t.Fatal("accepted")
			}
			ref, ok := err.(*Refusal)
			if !ok || !strings.Contains(ref.Why, tt.want) {
				t.Fatalf("got %v, want it to say %q", err, tt.want)
			}
		})
	}
}

// A refusal names what to mend, so a model's one retry can: the field of an empty handle, the read that shows an
// entity, every free text at once and the words that repeat the data.
func TestProposeRefusalsTeach(t *testing.T) {
	tests := []struct {
		name string
		base func() obj
		f    func(obj)
		want []string
	}{
		{"an empty read names its claim and field", validInsight, func(m obj) {
			m["claims"].([]any)[2].(obj)["e"] = ""
		}, []string{"claim c3", "e names no read"}},
		{"a change without its reads", validInsight, func(m obj) { m["kind"] = "change"; m["dir"] = "up" }, []string{"the change", "before names no read"}},
		{"a target a read shows but is not cited names that read", validInsight, func(m obj) {
			m["claims"] = m["claims"].([]any)[:2]
		}, []string{"entity n1", "(r3)", "in provenance"}},
		{"every free text is judged at once", validDecision, func(m obj) {
			d := m["decision"].(obj)
			d["options"].([]any)[0].(obj)["label"] = "Call Acme about it"
			d["tradeoff"] = "Beta may be annoyed"
		}, []string{"option o1 label", "tradeoff", `"acme"`, `"beta"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, _ := parserFixture(t)
			_, err := p.Propose(edit(t, tt.base(), tt.f))
			if err == nil {
				t.Fatal("accepted")
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%q does not say %q", err, w)
				}
			}
		})
	}
}

// A target shown by a provenance read is a target a cited read shows.
func TestProposeAcceptsATargetItsProvenanceShows(t *testing.T) {
	p, _ := parserFixture(t)
	if _, err := p.Propose(edit(t, validInsight(), func(m obj) {
		m["claims"] = m["claims"].([]any)[:2]
		m["provenance"] = []any{"r3"}
	})); err != nil {
		t.Fatal(err)
	}
}

func TestProposeRefusesTrailingJSONAndNotJSON(t *testing.T) {
	p, _ := parserFixture(t)
	good := mustJSON(t, validInsight())
	for _, in := range []string{good + good, "[", `"text"`, ""} {
		if _, err := p.Propose(json.RawMessage(in)); err == nil {
			t.Errorf("%.30q accepted", in)
		}
	}
}

func TestProposeAimsOnlyAtNamedEntities(t *testing.T) {
	p, _ := parserFixture(t)
	// n1 and n2 exist; the model cannot reach acc-1 any other way
	for _, bad := range []string{"acc-1", "Account:acc-1", "Acme", "N1"} {
		if _, err := p.Propose(edit(t, validInsight(), func(m obj) { m["targets"] = []any{bad} })); err == nil {
			t.Errorf("target %q accepted", bad)
		}
	}
}

func TestProposeFromSignalsAndNames(t *testing.T) {
	p, _ := parserFixture(t)
	sig := findings.Signal{Detector: "flags", Family: model.FamilyFlags, Identities: []string{"holds|late_payer|Invoice"}, Magnitude: 0.4,
		Sources: []findings.SourceSync{{ID: "src9", Synced: today.Add(-3)}}, TimeDep: true}
	p.Signals = map[string]findings.Signal{"s1": sig}
	p.Lens = Lens{Name: "risk", Families: riskFamilies}
	in := edit(t, validInsight(), func(m obj) {
		delete(m, "family")
		m["signals"] = []any{"s1"}
		m["relevance"] = "direct"
	})
	c, err := p.Propose(in)
	if err != nil {
		t.Fatal(err)
	}
	if c.Family != model.FamilyFlags || c.Tab != model.TabDecisions || c.Magnitude != 0.4 || c.Relevance != 1 || !c.TimeDep || c.Subject != "" {
		t.Fatalf("%+v", c)
	}
	if len(c.Signals) != 1 || len(c.Sources) != 2 || c.Sources[0].ID != "src1" || c.Sources[1].ID != "src9" {
		t.Fatalf("signals %v sources %v", c.Signals, c.Sources)
	}
}

func TestSlotNames(t *testing.T) {
	p, _ := parserFixture(t)
	b := &build{Parser: p}
	tests := []struct {
		kind string
		in   slotIn
		ok   bool
	}{
		{"count", slotIn{Type: "Invoice"}, true},
		{"count", slotIn{Type: "Nope"}, false},
		{"money", slotIn{Type: "Invoice", Prop: "amount_usd"}, true},
		{"money", slotIn{Type: "Nope", Prop: "amount_usd"}, false},
		{"money", slotIn{Type: "Invoice", Prop: "nope"}, false},
		{"percent", slotIn{}, true}, {"points", slotIn{}, true}, {"days", slotIn{}, true},
		{"date", slotIn{}, true}, {"times", slotIn{}, true}, {"number", slotIn{}, true},
		{"entity", slotIn{Entity: "n1"}, true},
		{"entity", slotIn{Entity: "n99"}, false},
		{"source", slotIn{Source: "src1"}, true},
		{"source", slotIn{Source: "nope"}, false},
		{"name", slotIn{}, false},
		{"name", slotIn{Name: &nameIn{Kind: "type", Name: "Invoice"}}, true},
		{"name", slotIn{Name: &nameIn{Kind: "type", Name: "Nope"}}, false},
		{"name", slotIn{Name: &nameIn{Kind: "prop", Type: "Invoice", Name: "status"}}, true},
		{"name", slotIn{Name: &nameIn{Kind: "prop", Type: "Invoice", Name: "nope"}}, false},
		{"name", slotIn{Name: &nameIn{Kind: "rule", Name: "late_payer"}}, true},
		{"name", slotIn{Name: &nameIn{Kind: "rule", Name: "derived:late_payer"}}, false},
		{"name", slotIn{Name: &nameIn{Kind: "rule", Name: "invoice_for"}}, false},
		{"name", slotIn{Name: &nameIn{Kind: "link", Name: "late_payer"}}, false},
		{"name", slotIn{Name: &nameIn{Kind: "link", Name: "invoice_for"}}, true},
		{"name", slotIn{Name: &nameIn{Kind: "link", Name: "nope"}}, false},
		{"name", slotIn{Name: &nameIn{Kind: "goal", Name: "g1"}}, true},
		{"name", slotIn{Name: &nameIn{Kind: "goal", Name: "g9"}}, false},
		{"name", slotIn{Name: &nameIn{Kind: "series", Name: "x"}}, false},
		{"label", slotIn{}, false},
	}
	for _, tt := range tests {
		_, err := b.unit(tt.kind, "s", tt.in)
		if (err == nil) != tt.ok {
			t.Errorf("%s %+v: err=%v", tt.kind, tt.in, err)
		}
	}
}

func TestMagnitudeAndTimeDep(t *testing.T) {
	ev, _ := findings.NewEvidence("r1", countRead("overdue"), findings.AtLive{Stamp: stamp}, countAnswer(412), "/result/count")
	ev2, _ := findings.NewEvidence("r2", countRead("overdue_before"), findings.AtLive{Stamp: stamp}, countAnswer(300), "/result/count")
	rc := findings.RelChange{Before: findings.Ref{E: "r2", Pointer: "/result/count"}, After: findings.Ref{E: "r1", Pointer: "/result/count"}}
	claims := []findings.Named[findings.Claim]{
		{ID: "c1", V: findings.NonEmpty{E: "r1"}},
		{ID: "c2", V: findings.Compare{L: rc, Op: findings.Gt, R: findings.Const{Name: "zero", V: findings.NumInt(0)}}},
	}
	if m := magnitude(nil, claims, []findings.Evidence{ev, ev2}); math.Abs(m-findings.MagRelChange(412.0/300-1)) > 1e-9 {
		t.Fatalf("magnitude %v", m)
	}
	if m := magnitude(nil, claims[:1], nil); m != MagnitudeFloor {
		t.Fatalf("floor %v", m)
	}
	if m := magnitude([]findings.Signal{{Magnitude: 0.5}, {Magnitude: 0.7}}, nil, nil); m != 0.7 {
		t.Fatalf("signals %v", m)
	}
	explain := findings.Evidence{Read: json.RawMessage(`{"explain":{}}`)}
	if !timeDep(nil, []findings.Evidence{explain}) || timeDep(nil, []findings.Evidence{ev}) || !timeDep([]findings.Signal{{TimeDep: true}}, nil) {
		t.Fatal("timeDep")
	}
}
