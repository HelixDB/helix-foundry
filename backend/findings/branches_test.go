package findings

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestProofCheckRefusals(t *testing.T) {
	e1, err := NewEvidence("e1", json.RawMessage(`{"query":{}}`), AtLive{}, countAnswer(40), "/result/count")
	require.NoError(t, err)
	e2, _ := NewEvidence("e2", json.RawMessage(`{"query":{}}`), AtLive{}, countAnswer(40), "/result/count")
	ok := NonEmpty{E: "e1"}
	ms := MinSupport{N: Ref{"e1", "/result/count"}, AtLeast: Const{Name: "n_min", V: NumInt(30)}}
	stat := Compare{L: Ratio{Ref{"e1", "/result/count"}, Ref{"e2", "/result/count"}}, Op: Ge, R: Const{Name: "one", V: NumInt(0)}}
	bad := map[string]Proof{
		"evidence with no id":              {Evidence: []Evidence{{}}},
		"evidence twice":                   {Evidence: []Evidence{e1, e1}},
		"evidence that lies":               {Evidence: []Evidence{func() Evidence { x := e1; x.Hash = "x"; return x }()}},
		"a claim with no id":               {Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"", ok}}},
		"a claim twice":                    {Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"c", ok}, {"c", ok}}},
		"a claim with no body":             {Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"c", nil}}},
		"a statistic unsupported":          {Evidence: []Evidence{e1, e2}, Claims: []Named[Claim]{{"c1", stat}}},
		"a why chain dangling":             {Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"c1", ok}}, Why: []WhyChain{{"c9", "e1"}}},
		"a why chain's evidence":           {Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"c1", ok}}, Why: []WhyChain{{"c1", "e9"}}},
		"too much provenance":              {Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"c1", ok}}, Provenance: []EvidenceID{"e1", "e1", "e1", "e1"}},
		"a dangling provenance":            {Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"c1", ok}}, Provenance: []EvidenceID{"e9"}},
		"an unknown template":              {Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"c1", ok}}, Text: Rendered{Template: "made.up"}},
		"a slot with no value":             {Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"c1", ok}}, Text: Rendered{Template: "agent.count", Slots: map[string]Slot{"n": {Unit: UnitCount{}}, "what": {Unit: UnitName{}}}}},
		"a slot unbound":                   {Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"c1", ok}}, Text: Rendered{Template: "agent.count", Slots: map[string]Slot{"what": {Unit: UnitName{}}}}},
		"a slot of a read the proof lacks": {Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"c1", ok}}, Text: Rendered{Template: "agent.count", Slots: map[string]Slot{"n": {Operand: Ref{"e9", "/p"}, Unit: UnitCount{}, V: NumInt(1)}, "what": {Unit: UnitName{}}}}},
	}
	for name, p := range bad {
		require.Error(t, p.Check(), name)
	}
	supported := Proof{Evidence: []Evidence{e1, e2}, Claims: []Named[Claim]{{"c0", ms}, {"c1", stat}}, Why: []WhyChain{{"c1", "e1"}}, Provenance: []EvidenceID{"e1"}}
	require.NoError(t, supported.Check(), "the sample behind a statistic is one of its reads")
	c, found := supported.ClaimByID("c1")
	require.True(t, found)
	require.NotNil(t, c)
	_, found = supported.ClaimByID("nope")
	require.False(t, found)
	_, found = supported.EvidenceByID("nope")
	require.False(t, found)
	_, err = NewEvidence("x", nil, nil, json.RawMessage(`{`))
	require.Error(t, err)
	_, err = NewEvidence("x", nil, nil, countAnswer(1), "/nowhere")
	require.Error(t, err)
	_, err = NewEvidence("x", nil, nil, json.RawMessage(`{"a":null,"b":true}`), "/a")
	require.Error(t, err, "null is no value")
	_, err = NewEvidence("x", nil, nil, json.RawMessage(`{"b":true}`), "/b")
	require.Error(t, err, "a boolean is no number")
	ev, err := NewEvidence("x", nil, nil, json.RawMessage(`{"s":"acme.io"}`), "/s")
	require.NoError(t, err)
	require.Equal(t, Label{"acme.io"}, ev.Resolved["/s"], "a string that is no date is a label")
	require.True(t, sameValue(Label{"a"}, Label{"a"}))
	require.False(t, sameValue(Label{"a"}, NumInt(1)))
	require.False(t, sameValue(nil, nil))
}

func TestSmallHelpers(t *testing.T) {
	require.Equal(t, 0, MustDay("1970-01-04").Weekday(), "a Sunday")
	require.Panics(t, func() { MustDay("nope") })
	require.Equal(t, SignalID(joinKey("a", "b")), Signal{Identities: []string{"b", "a"}}.ID())
	require.Equal(t, model.OriginDetector, FromDetector{}.Name())
	require.Equal(t, model.OriginAgent, FromAgent{}.Name())
	require.Equal(t, model.OriginSeeded, FromCriteria{}.Name())
	require.Equal(t, model.TabHealth, FamilyTab(model.FamilyBreaks))
	require.Equal(t, model.TabHealth, FamilyTab(model.FamilySourceGap))
	require.Equal(t, model.TabLeads, FamilyTab(model.FamilyHunt))
	require.Equal(t, model.TabDecisions, FamilyTab(model.FamilyVolume))
	require.IsType(t, PlainNames{}, Run{}.names())
	require.IsType(t, namedNames{}, Run{Names: namedNames{}}.names())
	require.True(t, Seasonal(100, 100))
	require.False(t, Seasonal(100, 0))
	require.False(t, Seasonal(100, -4))
	require.True(t, removalEqual(RemoveFact{Link: "l"}, RemoveFact{Link: "l"}))
	require.False(t, removalEqual(RemoveFact{Link: "l"}, UnsetProp{}))
	require.False(t, removalEqual(UnsetProp{Prop: "p"}, UnsetProp{Prop: "q"}))
	require.False(t, removalEqual(nil, nil))
	require.Equal(t, uint32(0), storedRev(Stored{Body: Insight{}}))
	require.Equal(t, uint32(3), storedRev(Stored{Body: Lead{CriteriaRev: 3}}))
	k, err := readKind(json.RawMessage(`{"query":{}}`))
	require.NoError(t, err)
	require.Equal(t, "query", k)
	for _, bad := range []string{`{}`, `{"a":1,"b":2}`, `[]`, `{`} {
		_, err := readKind(json.RawMessage(bad))
		require.Error(t, err, bad)
	}
	require.Len(t, goalsOf(Run{Goals: map[GoalID]Goal{"b": {ID: "b"}, "a": {ID: "a"}, "c": {ID: "c"}}}), 3)
	require.Equal(t, GoalID("a"), goalsOf(Run{Goals: map[GoalID]Goal{"b": {ID: "b"}, "a": {ID: "a"}}})[0].ID)
	v, ok := ConstValue("volume.rel.keep", 1)
	require.True(t, ok)
	require.InDelta(t, 0.1, v.D.InexactFloat64(), 1e-12)
	_, ok = ConstValue("volume.k.keep", 1)
	require.False(t, ok, "a threshold that does not halve has no keeping value")
	_, ok = ConstValue("made_up", 1)
	require.False(t, ok)
	z1, _ := ConstValue("z_open", 1)
	z9, _ := ConstValue("z_open", 9)
	require.Greater(t, z9.D.InexactFloat64(), z1.D.InexactFloat64(), "more tests, a higher bar")
	a2, _ := ConstValue("alpha_open", 2)
	require.InDelta(t, 0.005, a2.D.InexactFloat64(), 1e-12)
	_, ok = ConstValue("z_open", 0)
	require.True(t, ok)
	k1 := Thresholds{Strength: Keeps{}, M: 1}
	require.Equal(t, "z_keep", k1.C("z_open").Name)
	require.Equal(t, "alpha_keep", k1.C("alpha_open").Name)
	require.Equal(t, "volume.rel.keep", k1.C("volume.rel").Name)
	require.Equal(t, "volume.k", k1.C("volume.k").Name)
	require.Equal(t, "volume.rel", Thresholds{Strength: Opens{}, M: 1}.C("volume.rel").Name)
	require.Panics(t, func() { Thresholds{Strength: Opens{}}.C("made_up") })
	require.Panics(t, func() { Thresholds{Strength: Keeps{}}.C("made_up") })
}

func TestGateOriginAndAssembleRules(t *testing.T) {
	c, r := volumeCase(t)
	// the criteria pass publishes leads only, and a lead needs its criteria
	for name, mut := range map[string]func(*Candidate){
		"a criteria insight": func(c *Candidate) { c.Origin = FromCriteria{GoalID: "g", Rev: 1} },
		"no origin":          func(c *Candidate) { c.Origin = nil },
		"an unknown body":    func(c *Candidate) { c.Body = nil },
		"a criteria emerging": func(c *Candidate) {
			c.Origin = FromCriteria{}
			c.Body = Emerging{}
		},
	} {
		cc := clone(t, c)
		mut(&cc)
		require.IsType(t, Rejected{}, Gate(cc, r), name)
	}
	// a flag claim needs its explain chain
	d, dr := decisionCase(t)
	e := Evidence{ID: "x1", Answer: json.RawMessage(`{"kind":"explain","root":2,"steps":[]}`), Read: json.RawMessage(`{"explain":{"pred":"late","args":[]}}`),
		At: AtLive{Stamp{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today}}}
	e, _ = NewEvidence("x1", e.Read, e.At, e.Answer)
	k, _ := ReadKey(e.Read)
	dr.Answers[k] = e.Answer
	d.Proof.Evidence = append(d.Proof.Evidence, e)
	d.Proof.Claims = append(d.Proof.Claims, Named[Claim]{"c9", Holds{E: "x1"}})
	require.Equal(t, BadShape, Gate(d, dr).(Rejected).Reason, "a claim that a flag holds needs a why chain")
	d.Proof.Why = []WhyChain{{"c9", "x1"}}
	require.IsType(t, Verified{}, Gate(d, dr))
	d.Proof.Why = []WhyChain{{"c9", "e2"}}
	require.IsType(t, Rejected{}, Gate(d, dr), "the chain is an explain read")
	// more than three removal flips
	dec := d.Body.(Decision)
	for i := 0; i < 4; i++ {
		dec.Flips = append(dec.Flips, dec.Flips[len(dec.Flips)-1])
	}
	d.Body = dec
	d.Proof.Why = []WhyChain{{"c9", "x1"}}
	require.Equal(t, BadShape, Gate(d, dr).(Rejected).Reason)
}

func TestGateTargetsAndAimedDecisions(t *testing.T) {
	d, r := decisionCase(t)
	dec := d.Body.(Decision)
	dec.Action.Targets = []EntityRef{{"Account", "nobody"}}
	d.Body = dec
	require.Equal(t, Unaimed, Gate(d, r).(Rejected).Reason)
	c, r2 := volumeCase(t)
	for i := 0; i < MaxTargets+1; i++ {
		c.Targets = append(c.Targets, Target{Type: "Invoice", ID: "x", Key: ByEntityKey})
	}
	require.IsType(t, Rejected{}, Gate(c, r2))
}

func TestFlipEval(t *testing.T) {
	c, _ := decisionCase(t)
	dec := c.Body.(Decision)
	f := dec.Flips[0].(ThresholdFlip)
	margin, holds, err := f.Eval(c.Proof)
	require.NoError(t, err)
	require.True(t, holds)
	require.Greater(t, margin.InexactFloat64(), 0.0)
	_, _, err = ThresholdFlip{Claim: "nope"}.Eval(c.Proof)
	require.Error(t, err)
	_, _, err = ThresholdFlip{Claim: "c1", Margin: f.Margin}.Eval(c.Proof)
	require.Error(t, err, "a minimum support is no comparison")
	_, _, err = ThresholdFlip{Claim: f.Claim, Margin: Ref{"zz", "/x"}}.Eval(c.Proof)
	require.Error(t, err)
	d := Const{Name: "d", V: OnDay(today)}
	_, _, err = ThresholdFlip{Claim: f.Claim, Margin: d}.Eval(c.Proof)
	require.Error(t, err, "a margin is a number")
	flips := ThresholdFlips(c.Proof, []ClaimID{"c1", "c3", "nope", "c4"})
	require.Len(t, flips, 2, "only comparisons of numbers")
}
