package findings

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The gate-mutation suite (§14): every mutation of a verified candidate is rejected, 100%.

// mutation changes a verified candidate or its run; want is the reason the gate gives (empty: any).
type mutation struct {
	name  string
	apply func(t *testing.T, c *Candidate, r *Run)
	want  Reason
}

func clone(t *testing.T, c Candidate) Candidate {
	t.Helper()
	// deep-copy the proof the way a store would hold it
	raw, err := MarshalProof(c.Proof)
	require.NoError(t, err)
	p, err := ParseProof(raw)
	require.NoError(t, err)
	c.Proof = p
	c.Targets = slices.Clone(c.Targets)
	c.Context = slices.Clone(c.Context)
	return c
}

func liveIndex(c Candidate) int {
	return slices.IndexFunc(c.Proof.Evidence, func(e Evidence) bool { _, ok := e.At.(AtLive); return ok })
}

// setAnswer replaces an evidence's answer and rehashes it, re-resolving its pointers: a consistent forgery.
func setAnswer(t *testing.T, ev *Evidence, answer json.RawMessage) {
	t.Helper()
	ptrs := make([]string, 0, len(ev.Resolved))
	for p := range ev.Resolved {
		ptrs = append(ptrs, p)
	}
	again, err := NewEvidence(ev.ID, ev.Read, ev.At, answer, ptrs...)
	require.NoError(t, err)
	again.Unfilled = ev.Unfilled
	*ev = again
}

func volumeCase(t *testing.T) (Candidate, Run) {
	f := newFixture()
	f.add("count|Invoice", model.FamilyVolume, "Invoice", countAnswer(560), countAnswer(412))
	out := Detect(f.in())
	s := findSignal(t, out, "count|Invoice")
	r := f.run()
	r.Tests = out.Tests
	return s.Candidate(), r
}

func decisionCase(t *testing.T) (Candidate, Run) {
	c, r := volumeCase(t)
	s := c.Proof.Text.Slots
	c.Origin = FromAgent{Lens: "risk", PromptVersion: "v1"}
	c.Proof.Text = Rendered{Template: "agent.change", Slots: map[string]Slot{"before": s["before"], "after": s["after"], "rel": s["rel"], "what": {Unit: UnitName{Kind: NameType, Name: "Invoice"}}}}
	g := Goal{ID: "g1", OntologyID: "o", Text: "Grow", Status: GoalActive, Kind: Unmeasured{}}
	r.Goals["g1"] = g
	serves := GoalID("g1")
	rests := []ClaimID{"c3"}
	d := Decision{
		Action: Action{Kind: ActionInvestigate}, Goal: "g1", RestsOn: rests, Tradeoff: "Looking costs time but may find the cause",
		Options: []Option{
			{ID: "o1", Label: "Contact the account owners", Serves: &serves, Cost: "A few hours of effort"},
			{ID: "o2", Label: DoNothingLabel, DoNothing: true},
		},
	}
	d.Flips = ThresholdFlips(c.Proof, rests)
	c.Body = d
	c.Proof = withImpact(t, c.Proof, &r, &d)
	c.Body = d
	c.Dir = ""
	r.Replay = func(read json.RawMessage, asked Day) (json.RawMessage, error) {
		k, err := ReadKey(read)
		if err != nil {
			return nil, err
		}
		a, ok := r.Answers[k]
		if !ok {
			return nil, fmt.Errorf("no answer for %s", k)
		}
		return a, nil
	}
	r.Forbidden = NewForbidden("Acme Corp")
	return c, r
}

// withImpact adds a verified removal flip: an impact read whose answer shows the predicate lost.
func withImpact(t *testing.T, p Proof, r *Run, d *Decision) Proof {
	change := RemoveFact{Link: "invoice_for", Subject: EntityRef{"Invoice", "i1"}, Object: EntityRef{"Account", "a1"}}
	read, err := ImpactRead(change, "late_payer")
	require.NoError(t, err)
	answer := json.RawMessage(`{"kind":"impact","opened":[],"resolved":[],"gained":[],"lost":[{"pred":"late_payer","args":[{"type":"Invoice","id":"i1"}]}]}`)
	ev, err := NewEvidence("i1", read, AtLive{Stamp{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today}}, answer)
	require.NoError(t, err)
	p.Evidence = append(p.Evidence, ev)
	k, _ := ReadKey(read)
	r.Answers[k] = answer
	d.Flips = append(d.Flips, RemovalFlip{Change: change, Impact: "i1", Pred: "late_payer"})
	return p
}

func emergingCase(t *testing.T) (Candidate, Run) {
	var pts []Point
	for i := 0; i < 54; i++ {
		v := 0.10
		if i >= 14 {
			v = 0.10 + 0.002*float64(i-13)
		}
		pts = append(pts, Point{Day: today.Add(i - 53), N: 1, Mean: v})
	}
	h, err := NewHistory(pts)
	require.NoError(t, err)
	id := SeriesID("holds|late_payer|Invoice", "share")
	hyp := Hypothesis{Fingerprint: id, Origin: HypDetector{}, Test: model.SeriesTrend{Series: id, Dir: model.DirUp},
		Registered: Registered{At: today.Add(-40).Time(), Load: oldState, Point: pts[13].Day}, State: model.HypWatching{}}
	m := measure("holds|late_payer|Invoice", model.FamilyFlags, []string{"Invoice"}, countAnswer(60), newState, today)
	f := newFixture()
	f.cur[m.Key] = m
	f.histories = map[string]History{id: h}
	r := f.run()
	c, err := Promote(PromoteIn{Hyp: hyp, SeriesID: id, History: h, Measure: m, Run: r})
	require.NoError(t, err)
	return c, r
}

func watchCase(t *testing.T) (Candidate, Run) {
	since := today.Add(-30)
	dated := DatedProp{Type: "Deal", Prop: "sourced_on"}
	base := json.RawMessage(`{"query":{"start":{"type":"Deal","where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}}}}`)
	read, err := Restrict(base, dated, since)
	require.NoError(t, err)
	answer := countAnswer(45)
	st := Stamp{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today}
	ev, err := NewEvidence("w1", read, AtLive{st}, answer, "/result/count")
	require.NoError(t, err)
	n := Ref{"w1", "/result/count"}
	spec := WatchSpec{Reads: []json.RawMessage{base}, Dated: dated, Template: "agent.count",
		Claims: []Named[Claim]{{"c1", MinSupport{N: n, AtLeast: Const{Name: "n_min", V: NumInt(30)}}}},
		Slots: map[string]Slot{"n": {Operand: n, Unit: UnitCount{Type: "Deal", Bare: true}, V: Num{decimal.NewFromInt(45)}},
			"what": {Unit: UnitName{Kind: NameType, Name: "Deal"}}}}
	hyp := Hypothesis{Fingerprint: "wfp", Origin: HypLens{Lens: "opportunity"}, Registered: Registered{At: today.Add(-30).Time(), Point: since}, State: model.HypWatching{}}
	c, err := WatchCandidate(hyp, spec, []Evidence{ev}, model.FamilyMix, 45)
	require.NoError(t, err)
	f := newFixture()
	r := f.run()
	k, _ := ReadKey(read)
	r.Answers[k] = answer
	r.Replay = func(rd json.RawMessage, _ Day) (json.RawMessage, error) {
		k, _ := ReadKey(rd)
		return r.Answers[k], nil
	}
	return c, r
}

func leadCase(t *testing.T) (Candidate, Run) {
	lf := newLeadFixture(t, "c1", "acme.io")
	return lf.lead(t), lf.run
}

func runMutations(t *testing.T, base func(*testing.T) (Candidate, Run), muts []mutation) {
	t.Helper()
	c, r := base(t)
	v := Gate(c, r)
	require.IsType(t, Verified{}, v, "the unmutated candidate must verify: %+v", v)
	for _, m := range muts {
		t.Run(m.name, func(t *testing.T) {
			c, r := base(t)
			c = clone(t, c)
			m.apply(t, &c, &r)
			v := Gate(c, r)
			rej, ok := v.(Rejected)
			require.True(t, ok, "mutation %q was not rejected", m.name)
			if m.want != "" {
				require.Equal(t, m.want, rej.Reason, rej.Detail)
			}
		})
	}
}

func TestGateMutationsDetector(t *testing.T) {
	setClaimConst := func(c *Candidate, id ClaimID, f func(Const) Const) {
		for i, cl := range c.Proof.Claims {
			if cl.ID != id {
				continue
			}
			switch x := cl.V.(type) {
			case MinSupport:
				x.AtLeast = f(x.AtLeast.(Const))
				c.Proof.Claims[i].V = x
			case Compare:
				x.R = f(x.R.(Const))
				c.Proof.Claims[i].V = x
			}
		}
	}
	runMutations(t, volumeCase, []mutation{
		{"a perturbed threshold", func(t *testing.T, c *Candidate, r *Run) {
			setClaimConst(c, "c1", func(k Const) Const { k.V = NumInt(1); return k })
		}, BadConst},
		{"a threshold under another name", func(t *testing.T, c *Candidate, r *Run) {
			setClaimConst(c, "c1", func(k Const) Const { k.Name = "zero"; return k })
		}, BadConst},
		{"an invented constant", func(t *testing.T, c *Candidate, r *Run) {
			setClaimConst(c, "c1", func(k Const) Const { k.Name = "made_up"; return k })
		}, BadConst},
		{"the relative threshold lowered", func(t *testing.T, c *Candidate, r *Run) {
			setClaimConst(c, "c3", func(k Const) Const { k.V = NumFloat(0.01); return k })
		}, BadConst},
		{"a perturbed answer, hash kept", func(t *testing.T, c *Candidate, r *Run) {
			i := liveIndex(*c)
			c.Proof.Evidence[i].Answer = countAnswer(561)
		}, BadShape},
		{"a perturbed answer and hash, resolved kept", func(t *testing.T, c *Candidate, r *Run) {
			i := liveIndex(*c)
			h, _ := HashAnswer(countAnswer(561))
			c.Proof.Evidence[i].Answer, c.Proof.Evidence[i].Hash = countAnswer(561), h
		}, BadShape},
		{"a perturbed resolved value", func(t *testing.T, c *Candidate, r *Run) {
			i := liveIndex(*c)
			c.Proof.Evidence[i].Resolved["/result/count"] = NumInt(9999)
		}, BadShape},
		{"a consistently forged live answer", func(t *testing.T, c *Candidate, r *Run) {
			i := liveIndex(*c)
			setAnswer(t, &c.Proof.Evidence[i], countAnswer(900))
		}, NotReproducible},
		{"a consistently forged baseline", func(t *testing.T, c *Candidate, r *Run) {
			i := slices.IndexFunc(c.Proof.Evidence, func(e Evidence) bool { _, ok := e.At.(AtRecorded); return ok })
			setAnswer(t, &c.Proof.Evidence[i], countAnswer(100))
		}, Inadmissible},
		{"a claim turned over", func(t *testing.T, c *Candidate, r *Run) {
			cmp := c.Proof.Claims[2].V.(Compare)
			cmp.Op = Le
			c.Proof.Claims[2].V = cmp
		}, ClaimFalse},
		{"a swapped target", func(t *testing.T, c *Candidate, r *Run) {
			c.Targets = []Target{{Type: "Account", ID: "a-not-in-any-answer", Key: ByEntityKey}}
		}, Unaimed},
		{"a swapped norm_name target", func(t *testing.T, c *Candidate, r *Run) {
			c.Targets = []Target{{Type: "Account", ID: "nobody", Key: ByNormName}}
		}, Unaimed},
		{"a dropped minimum support", func(t *testing.T, c *Candidate, r *Run) {
			var keep []Named[Claim]
			for _, cl := range c.Proof.Claims {
				if _, ok := cl.V.(MinSupport); !ok {
					keep = append(keep, cl)
				}
			}
			c.Proof.Claims = keep
			c.Body = Change{Before: c.Body.(Change).Before, After: c.Body.(Change).After, Dir: c.Body.(Change).Dir, Claims: []ClaimID{"c3", "c4"}}
		}, BadShape},
		{"a minimum support lowered to nothing", func(t *testing.T, c *Candidate, r *Run) {
			setClaimConst(c, "c1", func(k Const) Const { k.Name, k.V = "zero", NumInt(0); return k })
		}, BadConst},
		{"a slot in the wrong unit", func(t *testing.T, c *Candidate, r *Run) {
			s := c.Proof.Text.Slots["before"]
			s.Unit = UnitPercent{}
			c.Proof.Text.Slots["before"] = s
		}, BadShape},
		{"a bare count shown as a percentage", func(t *testing.T, c *Candidate, r *Run) {
			s := c.Proof.Text.Slots["rel"]
			s.Operand, s.V = c.Proof.Text.Slots["before"].Operand, c.Proof.Text.Slots["before"].V
			c.Proof.Text.Slots["rel"] = s
		}, BadText},
		{"a slot value that is not its operand's", func(t *testing.T, c *Candidate, r *Run) {
			s := c.Proof.Text.Slots["after"]
			s.V = NumInt(561)
			c.Proof.Text.Slots["after"] = s
		}, UntiedNumber},
		{"a slot with no operand", func(t *testing.T, c *Candidate, r *Run) {
			s := c.Proof.Text.Slots["after"]
			s.Operand = nil
			c.Proof.Text.Slots["after"] = s
		}, UntiedNumber},
		{"a slot of an unclaimed read", func(t *testing.T, c *Candidate, r *Run) {
			extra, err := NewEvidence("e9", c.Proof.Evidence[0].Read, c.Proof.Evidence[0].At, c.Proof.Evidence[0].Answer, "/result/count")
			require.NoError(t, err)
			c.Proof.Evidence = append(c.Proof.Evidence, extra)
			s := c.Proof.Text.Slots["after"]
			s.Operand = Ref{"e9", "/result/count"}
			s.V = extra.Resolved["/result/count"]
			c.Proof.Text.Slots["after"] = s
		}, UntiedNumber},
		{"a slot that is not in the template", func(t *testing.T, c *Candidate, r *Run) {
			c.Proof.Text.Slots["extra"] = c.Proof.Text.Slots["after"]
		}, BadShape},
		{"a template that does not fit the kind", func(t *testing.T, c *Candidate, r *Run) {
			c.Proof.Text.Template = "breaks.insight"
		}, BadShape},
		{"a template that is not one", func(t *testing.T, c *Candidate, r *Run) {
			c.Proof.Text.Template = "made.up"
		}, BadShape},
		{"unfilled evidence", func(t *testing.T, c *Candidate, r *Run) { c.Proof.Evidence[liveIndex(*c)].Unfilled = true }, Unfilled},
		{"a write overlapped the read", func(t *testing.T, c *Candidate, r *Run) {
			i := liveIndex(*c)
			at := c.Proof.Evidence[i].At.(AtLive)
			at.State.Rev++
			c.Proof.Evidence[i].At = at
		}, Overlapped},
		{"evidence of another load", func(t *testing.T, c *Candidate, r *Run) {
			i := liveIndex(*c)
			at := c.Proof.Evidence[i].At.(AtLive)
			at.LoadID = "other"
			c.Proof.Evidence[i].At = at
		}, Inadmissible},
		{"evidence of another version", func(t *testing.T, c *Candidate, r *Run) {
			i := liveIndex(*c)
			at := c.Proof.Evidence[i].At.(AtLive)
			at.VersionID = "v0"
			c.Proof.Evidence[i].At = at
		}, Inadmissible},
		{"a read this run never made", func(t *testing.T, c *Candidate, r *Run) { r.Answers = map[string]json.RawMessage{} }, NotReproducible},
		{"a recorded baseline no stored measure holds", func(t *testing.T, c *Candidate, r *Run) { r.Stored = map[string]Measure{} }, Inadmissible},
		{"evidence with no provenance", func(t *testing.T, c *Candidate, r *Run) { c.Proof.Evidence[liveIndex(*c)].At = nil }, ""},
		{"a claim of evidence the proof lacks", func(t *testing.T, c *Candidate, r *Run) {
			c.Proof.Claims[0].V = MinSupport{N: Ref{"e9", "/result/count"}, AtLeast: Const{Name: "n_min", V: NumInt(30)}}
		}, BadShape},
		{"an evidence read of a kind that is not allowed", func(t *testing.T, c *Candidate, r *Run) {
			c.Proof.Evidence[0].Read = json.RawMessage(`{"sql":{"q":"select 1"}}`)
		}, Inadmissible},
		{"a lead from a detector", func(t *testing.T, c *Candidate, r *Run) {
			c.Body = Lead{Goal: "g1", Subject: EntityRef{"Company", "c1"}, Match: []ClaimID{"c1"}, Gap: []ClaimID{"c1"}}
		}, BadShape},
		{"a decision from a detector", func(t *testing.T, c *Candidate, r *Run) {
			c.Body = Decision{Goal: "g1", RestsOn: []ClaimID{"c1"}}
		}, BadShape},
		{"a body naming a claim the proof lacks", func(t *testing.T, c *Candidate, r *Run) {
			b := c.Body.(Change)
			b.Claims = append(b.Claims, "c99")
			c.Body = b
		}, BadShape},
		{"a change whose after is a baseline", func(t *testing.T, c *Candidate, r *Run) {
			b := c.Body.(Change)
			b.After = b.Before
			c.Body = b
		}, BadShape},
		{"a family that is not one", func(t *testing.T, c *Candidate, r *Run) { c.Family = "made_up" }, BadShape},
		{"a tab that is not one", func(t *testing.T, c *Candidate, r *Run) { c.Tab = "somewhere" }, BadShape},
		{"too many claims", func(t *testing.T, c *Candidate, r *Run) {
			for i := 0; i < MaxClaims; i++ {
				c.Proof.Claims = append(c.Proof.Claims, Named[Claim]{ClaimID(fmt.Sprintf("x%d", i)), c.Proof.Claims[0].V})
			}
		}, BadShape},
		{"a candidate resting on nothing", func(t *testing.T, c *Candidate, r *Run) { c.Signals = nil }, BadShape},
		{"a dismissed finding nothing reopens", func(t *testing.T, c *Candidate, r *Run) {
			fp, err := Fingerprint(*c)
			require.NoError(t, err)
			r.Dismissed[fp] = model.FindingDismissed{Why: model.DismissalMeasured{MagnitudeAt: c.Magnitude}}
		}, Excluded},
	})
}

func TestGateReopensADismissedFindingAtTwiceTheMagnitude(t *testing.T) {
	c, r := volumeCase(t)
	fp, err := Fingerprint(c)
	require.NoError(t, err)
	r.Dismissed[fp] = model.FindingDismissed{Why: model.DismissalMeasured{MagnitudeAt: c.Magnitude / 3}}
	require.IsType(t, Verified{}, Gate(c, r))
}

func TestGateScoresAndContext(t *testing.T) {
	c, r := volumeCase(t)
	v := Gate(c, r).(Verified)
	require.Len(t, v.Fingerprint, 64)
	require.InDelta(t, 1, v.Scores.Novelty, 1e-9)
	require.InDelta(t, 1, v.Scores.Relevance, 1e-9, "no goals")
	fp := v.Fingerprint
	r.Priors[fp] = Prior{Magnitude: c.Magnitude}
	require.InDelta(t, 0.2, Gate(c, r).(Verified).Scores.Novelty, 1e-9, "unchanged")
	r.Priors[fp] = Prior{Magnitude: c.Magnitude * 0.5}
	require.InDelta(t, 0.6, Gate(c, r).(Verified).Scores.Novelty, 1e-9, "moved by a quarter or more")
}

func TestGateMutationsDecision(t *testing.T) {
	label := func(s string) func(*testing.T, *Candidate, *Run) {
		return func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			d.Options[0].Label = s
			c.Body = d
		}
	}
	runMutations(t, decisionCase, []mutation{
		{"a digit in free text", label("Contact 12 owners"), BadText},
		{"an arabic-indic digit", label("Contact ١٢ owners"), BadText},
		{"a number word", label("Contact twelve owners"), BadText},
		{"a percent", label("Raise it by a lot %"), BadText},
		{"a currency sign", label("Offer € now"), BadText},
		{"a label from the data", label("Call Acme Corp today"), BadText},
		{"markup", label("Call <b>them</b>"), BadText},
		{"a code fence", label("Call `them`"), BadText},
		{"a link", label("See https://evil.example now"), BadText},
		{"a hidden character", label("Call them​ now"), BadText},
		{"a control character", label("Call them\nnow"), BadText},
		{"empty text", label("  "), BadText},
		{"over 200 characters", label(strings.Repeat("abc ", 60)), BadText},
		{"a digit in the cost", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			d.Options[0].Cost = "About 3 days"
			c.Body = d
		}, BadText},
		{"a digit in the tradeoff", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			d.Tradeoff = "Costs 2 hours"
			c.Body = d
		}, BadText},
		{"no do-nothing option", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			d.Options[1].DoNothing = false
			d.Options[1].Label = "Wait and see"
			c.Body = d
		}, BadShape},
		{"two do-nothing options", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			d.Options[0] = Option{ID: "o3", Label: DoNothingLabel, DoNothing: true}
			c.Body = d
		}, BadShape},
		{"a do-nothing worded by a model", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			d.Options[1].Label = "Ignore everything"
			c.Body = d
		}, BadShape},
		{"one option", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			d.Options = d.Options[1:]
			c.Body = d
		}, BadShape},
		{"five options", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			for i := 0; i < 4; i++ {
				d.Options = append(d.Options, Option{ID: fmt.Sprintf("x%d", i), Label: "Look into it", Cost: "Some time"})
			}
			c.Body = d
		}, BadShape},
		{"duplicate option ids", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			d.Options[1].ID = d.Options[0].ID
			c.Body = d
		}, BadShape},
		{"an option serving an unknown goal", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			g := GoalID("nope")
			d.Options[0].Serves = &g
			c.Body = d
		}, BadShape},
		{"an unknown action", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			d.Action.Kind = "sell"
			c.Body = d
		}, BadShape},
		{"a goal that is archived", func(t *testing.T, c *Candidate, r *Run) {
			g := r.Goals["g1"]
			g.Status = GoalArchived
			r.Goals["g1"] = g
		}, BadShape},
		{"resting on nothing", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			d.RestsOn = nil
			c.Body = d
		}, BadShape},
		{"no flips", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			d.Flips = nil
			c.Body = d
		}, Unflippable},
		{"a forged verified flip: the predicate is not lost", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			i := slices.IndexFunc(d.Flips, func(f Flip) bool { _, ok := f.(RemovalFlip); return ok })
			f := d.Flips[i].(RemovalFlip)
			f.Pred = "another_pred"
			d.Flips[i] = f
			c.Body = d
		}, Unflippable},
		{"a forged verified flip: another change", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			i := slices.IndexFunc(d.Flips, func(f Flip) bool { _, ok := f.(RemovalFlip); return ok })
			f := d.Flips[i].(RemovalFlip)
			f.Change = RemoveFact{Link: "invoice_for", Subject: EntityRef{"Invoice", "i2"}, Object: EntityRef{"Account", "a1"}}
			d.Flips[i] = f
			c.Body = d
		}, Unflippable},
		{"a forged verified flip: no impact read", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			i := slices.IndexFunc(d.Flips, func(f Flip) bool { _, ok := f.(RemovalFlip); return ok })
			f := d.Flips[i].(RemovalFlip)
			f.Impact = "i9"
			d.Flips[i] = f
			c.Body = d
		}, Unflippable},
		{"a forged verified flip: an impact answer that loses nothing", func(t *testing.T, c *Candidate, r *Run) {
			i := slices.IndexFunc(c.Proof.Evidence, func(e Evidence) bool { return e.ID == "i1" })
			answer := json.RawMessage(`{"kind":"impact","opened":[],"resolved":[],"gained":[],"lost":[]}`)
			setAnswer(t, &c.Proof.Evidence[i], answer)
			k, _ := ReadKey(c.Proof.Evidence[i].Read)
			r.Answers[k] = answer
		}, Unflippable},
		{"a forged threshold margin", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			d.Flips[0] = ThresholdFlip{Claim: "c3", Margin: Const{Name: "zero", V: NumInt(0)}}
			c.Body = d
		}, Unflippable},
		{"a threshold flip of a claim it does not rest on", func(t *testing.T, c *Candidate, r *Run) {
			d := c.Body.(Decision)
			d.Flips[0] = ThresholdFlip{Claim: "c4", Margin: d.Flips[0].(ThresholdFlip).Margin}
			c.Body = d
		}, Unflippable},
		{"a decision from a lens whose text names no template", func(t *testing.T, c *Candidate, r *Run) { c.Proof.Text.Template = "" }, ""},
		{"a decision replayed to another answer", func(t *testing.T, c *Candidate, r *Run) {
			r.Replay = func(json.RawMessage, Day) (json.RawMessage, error) { return countAnswer(1), nil }
		}, NotReproducible},
		{"a decision whose replay fails", func(t *testing.T, c *Candidate, r *Run) {
			r.Replay = func(json.RawMessage, Day) (json.RawMessage, error) { return nil, fmt.Errorf("budget") }
		}, NotReproducible},
		{"a decision with no replay", func(t *testing.T, c *Candidate, r *Run) { r.Replay = nil }, NotReproducible},
	})
}

func confoundEvidence(t *testing.T, id EvidenceID, answer json.RawMessage, r *Run) Evidence {
	read := json.RawMessage(fmt.Sprintf(`{"query":{"start":{"type":"Invoice"},"return":{"group_count":{"at":0,"prop":"status","limit":20}},"tag":%q}}`, id))
	ev, err := NewEvidence(id, read, AtLive{Stamp{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today}}, answer)
	require.NoError(t, err)
	k, _ := ReadKey(read)
	r.Answers[k] = answer
	return ev
}

func TestRefuters(t *testing.T) {
	// a change carried by one group: before 100 overdue of 300, after 220 of 420; paid stays at 200
	before := groupsAnswer(2, "overdue", 100, "paid", 200)
	after := groupsAnswer(2, "overdue", 220, "paid", 200)
	t.Run("a verified confound only marks a detector finding challenged", func(t *testing.T) {
		c, r := volumeCase(t)
		b, a := confoundEvidence(t, "r1", before, &r), confoundEvidence(t, "r2", after, &r)
		c.Refute = Refuted{By: Confounded{Claim: "c3", Prop: "status", Before: "r1", After: "r2"}, Evidence: []Evidence{b, a}}
		v := Gate(c, r)
		require.IsType(t, Verified{}, v, "%+v", v)
		require.Equal(t, model.ChallengeChallenged, v.(Verified).Candidate.Challenge)
		require.InDelta(t, 0.5, confidenceFactor(t, c, r, v.(Verified)), 1e-9, "confidence x0.5")
		require.Len(t, v.(Verified).ReadKeys, 3, "the refuter's reads are part of what a viewer's admit is asked about")
	})
	t.Run("a verified confound rejects an agent's candidate", func(t *testing.T) {
		c, r := decisionCase(t)
		b, a := confoundEvidence(t, "r1", before, &r), confoundEvidence(t, "r2", after, &r)
		c.Refute = Refuted{By: Confounded{Claim: "c3", Prop: "status", Before: "r1", After: "r2"}, Evidence: []Evidence{b, a}}
		v := Gate(c, r)
		require.Equal(t, RefutedBy, v.(Rejected).Reason)
	})
	bluffs := map[string]func(c Candidate, r *Run) Refutation{
		"an evenly spread change": func(c Candidate, r *Run) Refutation {
			return Confounded{Claim: "c3", Prop: "status", Before: "r1", After: "r2"}
		},
		"a claim that does not exist": func(c Candidate, r *Run) Refutation {
			return Confounded{Claim: "c99", Prop: "status", Before: "r1", After: "r2"}
		},
		"a base rate far from last year": func(c Candidate, r *Run) Refutation {
			confoundEvidence(t, "r1", countAnswer(100), r)
			return BaseRate{Claim: "c3", YearAgo: "r1"}
		},
		"a contradiction the replay does not show": func(c Candidate, r *Run) Refutation {
			return Contradicts{Claim: "c3", Replay: "r1"}
		},
	}
	for name, mk := range bluffs {
		t.Run("a bluff is ignored: "+name, func(t *testing.T) {
			for _, base := range []func(*testing.T) (Candidate, Run){volumeCase, decisionCase} {
				c, r := base(t)
				var evidence []Evidence
				ref := mk(c, &r)
				switch ref.(type) {
				case Confounded:
					evidence = []Evidence{confoundEvidence(t, "r1", groupsAnswer(2, "overdue", 100, "paid", 200), &r), confoundEvidence(t, "r2", groupsAnswer(2, "overdue", 160, "paid", 260), &r)}
				case BaseRate:
					evidence = []Evidence{confoundEvidence(t, "r1", countAnswer(100), &r)}
				case Contradicts:
					i := liveIndex(c)
					evidence = []Evidence{{ID: "r1", Read: c.Proof.Evidence[i].Read, At: c.Proof.Evidence[i].At, Answer: c.Proof.Evidence[i].Answer, Resolved: c.Proof.Evidence[i].Resolved, Hash: c.Proof.Evidence[i].Hash}}
				}
				c.Refute = Refuted{By: ref, Evidence: evidence}
				v := Gate(c, r)
				require.IsType(t, Verified{}, v, "a refuter's bluff must not drop anything: %+v", v)
				require.NotEqual(t, model.ChallengeChallenged, v.(Verified).Candidate.Challenge)
			}
		})
	}
	t.Run("a contradiction the engine gives again marks a detector finding challenged", func(t *testing.T) {
		c, r := volumeCase(t)
		i := liveIndex(c)
		again := c.Proof.Evidence[i]
		again.ID = "r1"
		setAnswer(t, &again, countAnswer(415))
		r.Replay = func(read json.RawMessage, _ Day) (json.RawMessage, error) { return countAnswer(415), nil }
		c.Refute = Refuted{By: Contradicts{Claim: "c3", Replay: "r1"}, Evidence: []Evidence{again}}
		v := Gate(c, r)
		require.IsType(t, Verified{}, v, "%+v", v)
		require.Equal(t, model.ChallengeChallenged, v.(Verified).Candidate.Challenge, "the earlier answer of the same read does not make it a bluff")
		r.Replay = func(json.RawMessage, Day) (json.RawMessage, error) { return countAnswer(560), nil }
		require.NotEqual(t, model.ChallengeChallenged, Gate(c, r).(Verified).Candidate.Challenge, "a replay the engine does not reproduce is a bluff")
		r.Replay = nil
		require.NotEqual(t, model.ChallengeChallenged, Gate(c, r).(Verified).Candidate.Challenge, "with no replay it cannot be checked")
	})
	t.Run("a base rate within the season", func(t *testing.T) {
		c, r := volumeCase(t)
		c.Refute = Refuted{By: BaseRate{Claim: "c3", YearAgo: "r1"}, Evidence: []Evidence{confoundEvidence(t, "r1", countAnswer(555), &r)}}
		v := Gate(c, r)
		require.Equal(t, model.ChallengeChallenged, v.(Verified).Candidate.Challenge)
	})
	t.Run("a refuter that conceded", func(t *testing.T) {
		c, r := decisionCase(t)
		c.Refute = Conceded{Reads: 2}
		require.Equal(t, model.ChallengeSurvived, Gate(c, r).(Verified).Candidate.Challenge)
		c.Refute = Conceded{}
		require.Equal(t, model.ChallengeUnchallenged, Gate(c, r).(Verified).Candidate.Challenge)
		c.Refute = nil
		require.Equal(t, model.ChallengeUnchallenged, Gate(c, r).(Verified).Candidate.Challenge, "an agent finding nobody challenged")
	})
	t.Run("a forged refuter read is a bluff", func(t *testing.T) {
		c, r := volumeCase(t)
		b, a := confoundEvidence(t, "r1", before, &r), confoundEvidence(t, "r2", after, &r)
		setAnswer(t, &b, groupsAnswer(2, "overdue", 1, "paid", 200)) // not what the engine answered
		c.Refute = Refuted{By: Confounded{Claim: "c3", Prop: "status", Before: "r1", After: "r2"}, Evidence: []Evidence{b, a}}
		require.NotEqual(t, model.ChallengeChallenged, Gate(c, r).(Verified).Candidate.Challenge)
	})
}

func confidenceFactor(t *testing.T, c Candidate, r Run, v Verified) float64 {
	t.Helper()
	plain := c
	plain.Refute = nil
	base := Gate(plain, r).(Verified)
	return v.Scores.Confidence / base.Scores.Confidence
}

func TestGateMutationsLead(t *testing.T) {
	// forge replaces the answer of a read in the candidate and in the run: a consistent forgery that only
	// re-deriving from the criteria can catch
	forge := func(c *Candidate, r *Run, id EvidenceID, answer json.RawMessage) {
		for i := range c.Proof.Evidence {
			if c.Proof.Evidence[i].ID == id {
				setAnswer(t, &c.Proof.Evidence[i], answer)
				k, _ := ReadKey(c.Proof.Evidence[i].Read)
				r.Answers[k] = answer
			}
		}
	}
	ent := entityCell("Company", "c1")
	editGoal := func(r *Run, f func(string) string) {
		crit, err := ParseCriteria([]byte(f(vcCriteriaJSON())))
		require.NoError(t, err)
		g := r.Goals["g1"]
		g.Kind = Hunt{Criteria: crit, Rev: 3}
		r.Goals["g1"] = g
	}
	runMutations(t, leadCase, []mutation{
		{"a forged success over overlapping periods", func(t *testing.T, c *Candidate, r *Run) {
			forge(c, r, "passed_deal.0", rowsAnswer(1, row(ent, `"2023-04-18"`)))
			forge(c, r, "later_round.0", rowsAnswer(1, row(ent, `"2023-04"`)))
		}, ClaimFalse},
		{"swapped anchor and round dates", func(t *testing.T, c *Candidate, r *Run) {
			forge(c, r, "passed_deal.0", rowsAnswer(1, row(ent, `"2025-02-03"`)))
			forge(c, r, "later_round.0", rowsAnswer(1, row(ent, `"2023-04-11"`)))
		}, ClaimFalse},
		{"a forged answer the run did not get", func(t *testing.T, c *Candidate, r *Run) {
			i := slices.IndexFunc(c.Proof.Evidence, func(e Evidence) bool { return e.ID == "later_round.0" })
			setAnswer(t, &c.Proof.Evidence[i], rowsAnswer(1, row(ent, `"2030-01-01"`)))
		}, NotReproducible},
		{"a round read without its floor", func(t *testing.T, c *Candidate, r *Run) {
			i := slices.IndexFunc(c.Proof.Evidence, func(e Evidence) bool { return e.ID == "later_round.0" })
			var item map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(c.Proof.Evidence[i].Read, &item))
			q, err := dropCond(item["query"], CondAt{Step: 0, Cond: 0})
			require.NoError(t, err)
			require.NotEqual(t, string(item["query"]), string(q))
			c.Proof.Evidence[i].Read, _ = json.Marshal(map[string]json.RawMessage{"query": q})
		}, OffCriteria},
		{"a floor without its currency in the goal's criteria", func(t *testing.T, c *Candidate, r *Run) {
			editGoal(r, func(s string) string {
				return strings.ReplaceAll(s, `,{"prop":"amount_usd_currency","op":"=","value":"USD"}`, ``)
			})
		}, OffCriteria},
		{"an off-thesis prop", func(t *testing.T, c *Candidate, r *Run) {
			i := slices.IndexFunc(c.Proof.Evidence, func(e Evidence) bool { return e.ID == "thesis.0" })
			if i < 0 {
				c.Context[0] = json.RawMessage(strings.Replace(string(c.Context[0]), `"devtools"`, `"health"`, 1))
				return
			}
			c.Proof.Evidence[i].Read = json.RawMessage(strings.Replace(string(c.Proof.Evidence[i].Read), `"devtools"`, `"health"`, 1))
		}, OffCriteria},
		{"a read outside the stored criteria revision", func(t *testing.T, c *Candidate, r *Run) {
			c.Context = append(c.Context, json.RawMessage(`{"query":{"start":{"type":"Company","where":[],"ids":["c1"],"text":null},"return":{"count":{"distinct_at":null}}}}`))
		}, OffCriteria},
		{"a forged quote", func(t *testing.T, c *Candidate, r *Run) {
			read := json.RawMessage(`{"evidence":{"entity":{"type":"Company","id":"c1"}}}`)
			answer := json.RawMessage(`{"kind":"evidence","items":[{"kind":"quote","doc_id":"d1","section":0,"start":0,"end":5,"quote":"missed deal","confidence":1}]}`)
			ev, err := NewEvidence("q1", read, AtLive{Stamp{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today}}, answer)
			require.NoError(t, err)
			c.Proof.Evidence = append(c.Proof.Evidence, ev)
			k, _ := ReadKey(read)
			r.Answers[k] = answer
		}, OffCriteria},
		{"a subject swap", func(t *testing.T, c *Candidate, r *Run) {
			b := c.Body.(Lead)
			b.Subject = EntityRef{"Company", "c2"}
			c.Body = b
		}, OffCriteria},
		{"a subject of another type", func(t *testing.T, c *Candidate, r *Run) {
			b := c.Body.(Lead)
			b.Subject = EntityRef{"Person", "c1"}
			c.Body = b
		}, OffCriteria},
		{"an excluded identity", func(t *testing.T, c *Candidate, r *Run) {
			fp, err := Fingerprint(*c)
			require.NoError(t, err)
			r.Dismissed[fp] = model.FindingDismissed{Why: model.DismissalLead{Reason: model.DismissNotAFit}}
		}, Excluded},
		{"a bulk-date anchor", func(t *testing.T, c *Candidate, r *Run) { r.Bulk["passed_deal"] = []Day{MustDay("2023-04-11")} }, BulkDate},
		{"a bulk-date success", func(t *testing.T, c *Candidate, r *Run) { r.Bulk["later_round"] = []Day{MustDay("2025-02-03")} }, BulkDate},
		{"a decision dated by a creation column", func(t *testing.T, c *Candidate, r *Run) {
			editGoal(r, func(s string) string {
				s = strings.Replace(s, `{"at":1,"prop":"status_since"}]`, `{"at":0,"prop":"created_at"}]`, 1)
				return strings.Replace(s, `"order_by":{"at":1,"prop":"status_since","desc":true}`, `"order_by":{"at":0,"prop":"created_at","desc":true}`, 1)
			})
		}, OffCriteria},
		{"a claim swapped for another read's", func(t *testing.T, c *Candidate, r *Run) {
			for i, cl := range c.Proof.Claims {
				if cl.ID == "anchor.passed" {
					c.Proof.Claims[i].V = NonEmpty{E: "later_round.0"}
				}
			}
		}, OffCriteria},
		{"words nobody derived", func(t *testing.T, c *Candidate, r *Run) {
			s := c.Proof.Text.Slots["fits"]
			s.V = Label{"Everything"}
			c.Proof.Text.Slots["fits"] = s
		}, OffCriteria},
		{"a goal whose revision moved on", func(t *testing.T, c *Candidate, r *Run) {
			g := r.Goals["g1"]
			g.Kind = Hunt{Criteria: g.Kind.(Hunt).Criteria, Rev: 4}
			r.Goals["g1"] = g
		}, OffCriteria},
		{"an archived goal", func(t *testing.T, c *Candidate, r *Run) {
			g := r.Goals["g1"]
			g.Status = GoalArchived
			r.Goals["g1"] = g
		}, OffCriteria},
		{"a lead a model raised", func(t *testing.T, c *Candidate, r *Run) { c.Origin = FromAgent{Lens: "hunter"} }, BadShape},
		{"a lead of another goal", func(t *testing.T, c *Candidate, r *Run) {
			b := c.Body.(Lead)
			b.Goal = "g9"
			c.Body = b
		}, BadShape},
		{"a lead without its gap", func(t *testing.T, c *Candidate, r *Run) {
			b := c.Body.(Lead)
			b.Gap = nil
			c.Body = b
		}, BadShape},
		{"a lead in the decisions tab", func(t *testing.T, c *Candidate, r *Run) { c.Tab = model.TabDecisions }, BadShape},
		{"a lead from a run with no answers", func(t *testing.T, c *Candidate, r *Run) { r.Answers = map[string]json.RawMessage{} }, NotReproducible},
	})
}

func TestGateLeadUnsyncedAbsence(t *testing.T) {
	build := func(t *testing.T) (Candidate, Run) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["passed_deal.0"] = rowsAnswer(0)
		lf.answers["crm_known.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2022-06-01"`))
		lf.answers["later_round_known.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2024-11-20"`))
		lf.record()
		return lf.lead(t), lf.run
	}
	c, r := build(t)
	require.IsType(t, Verified{}, Gate(c, r))
	r.Syncs = map[string]Day{"vendor": today} // attio never synced: "no deal" proves nothing
	rej := Gate(c, r).(Rejected)
	require.Equal(t, Unfilled, rej.Reason, rej.Detail)
}

func TestGateLeadTwinsAndDismissals(t *testing.T) {
	a := newLeadFixture(t, "c1", "acme.io")
	b := newLeadFixture(t, "crm9", "ACME.io")
	ca, cb := a.lead(t), b.lead(t)
	va := Gate(ca, a.run).(Verified)
	vb := Gate(cb, b.run).(Verified)
	require.Equal(t, va.Fingerprint, vb.Fingerprint, "twins are one lead")
	// a dismissal on the identity excludes every twin
	b.run.Dismissed[va.Fingerprint] = model.FindingDismissed{Why: model.DismissalLead{Reason: model.DismissNotAFit}}
	require.Equal(t, Excluded, Gate(cb, b.run).(Rejected).Reason)
	// already handled: reopens only on a later success
	b.run.Dismissed[va.Fingerprint] = model.FindingDismissed{Why: model.DismissalLead{Reason: model.DismissAlreadyHandled, SuccessOn: ptrTime(MustDay("2025-02-03").Time())}}
	require.Equal(t, Excluded, Gate(cb, b.run).(Rejected).Reason, "the same success date")
	b.run.Dismissed[va.Fingerprint] = model.FindingDismissed{Why: model.DismissalLead{Reason: model.DismissAlreadyHandled, SuccessOn: ptrTime(MustDay("2024-01-01").Time())}}
	require.IsType(t, Verified{}, Gate(cb, b.run), "a success dated after the one at dismissal reopens it")
	// not a fit: only Restore brings it back, whatever the success
	b.run.Dismissed[va.Fingerprint] = model.FindingDismissed{Why: model.DismissalLead{Reason: model.DismissNotAFit, SuccessOn: ptrTime(MustDay("2000-01-01").Time())}}
	require.Equal(t, Excluded, Gate(cb, b.run).(Rejected).Reason)
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestGateMutationsEmerging(t *testing.T) {
	runMutations(t, emergingCase, []mutation{
		{"a forged history point", func(t *testing.T, c *Candidate, r *Run) {
			i := slices.IndexFunc(c.Proof.Evidence, func(e Evidence) bool { _, ok := e.At.(AtHistory); return ok })
			pts, err := HistoryPoints(c.Proof.Evidence[i].Answer)
			require.NoError(t, err)
			pts[len(pts)-1].Mean = 9
			h, err := NewHistory(pts)
			require.NoError(t, err)
			setAnswer(t, &c.Proof.Evidence[i], HistoryAnswer(c.Proof.Evidence[i].At.(AtHistory).SeriesID, h))
		}, Inadmissible},
		{"a trend claim on an in-sample hypothesis", func(t *testing.T, c *Candidate, r *Run) {
			for i, cl := range c.Proof.Claims {
				if tr, ok := cl.V.(Trend); ok {
					tr.Since = nil
					c.Proof.Claims[i].V = tr
				}
			}
		}, BadShape},
		{"a trend claim from before registration", func(t *testing.T, c *Candidate, r *Run) {
			for i, cl := range c.Proof.Claims {
				if tr, ok := cl.V.(Trend); ok {
					early := today.Add(-60)
					tr.Since = &early
					c.Proof.Claims[i].V = tr
				}
			}
		}, BadShape},
		{"a promotion level raised", func(t *testing.T, c *Candidate, r *Run) {
			for i, cl := range c.Proof.Claims {
				if tr, ok := cl.V.(Trend); ok {
					tr.Alpha = Const{Name: "alpha_checkpoint", V: NumFloat(0.5)}
					c.Proof.Claims[i].V = tr
				}
			}
		}, BadConst},
		{"a trend the other way", func(t *testing.T, c *Candidate, r *Run) {
			for i, cl := range c.Proof.Claims {
				if tr, ok := cl.V.(Trend); ok {
					tr.Dir = model.DirDown
					c.Proof.Claims[i].V = tr
				}
			}
		}, ClaimFalse},
		{"too few new points", func(t *testing.T, c *Candidate, r *Run) {
			late := today.Add(-5)
			b := c.Body.(Emerging)
			b.Since = late
			c.Body = b
			for i, cl := range c.Proof.Claims {
				switch x := cl.V.(type) {
				case Trend:
					x.Since = &late
					c.Proof.Claims[i].V = x
				case MinSupport:
					n := x.N.(HistStat)
					n.Since = &late
					x.N = n
					c.Proof.Claims[i].V = x
				}
			}
		}, SmallSample},
		{"a body with no claims", func(t *testing.T, c *Candidate, r *Run) { c.Body = Emerging{Since: c.Body.(Emerging).Since} }, BadShape},
		{"an emerging pattern with no direction", func(t *testing.T, c *Candidate, r *Run) { c.Dir = "" }, BadShape},
		{"a body that moves the other way", func(t *testing.T, c *Candidate, r *Run) {
			b := c.Body.(Emerging)
			b.Dir = model.DirDown
			c.Body = b
		}, BadShape},
		{"a body with no direction", func(t *testing.T, c *Candidate, r *Run) {
			b := c.Body.(Emerging)
			b.Dir = ""
			c.Body = b
		}, BadShape},
	})
}

func TestGateMutationsWatch(t *testing.T) {
	runMutations(t, watchCase, []mutation{
		{"a watch that claims a direction", func(t *testing.T, c *Candidate, r *Run) {
			b := c.Body.(Emerging)
			b.Dir = model.DirUp
			c.Body = b
		}, BadShape},
		{"an eval without its date restriction", func(t *testing.T, c *Candidate, r *Run) {
			i := liveIndex(*c)
			read := json.RawMessage(`{"query":{"start":{"type":"Deal","where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}}}}`)
			k, _ := ReadKey(read)
			r.Answers[k] = c.Proof.Evidence[i].Answer
			c.Proof.Evidence[i].Read = read
		}, BadShape},
		{"a restriction on another day", func(t *testing.T, c *Candidate, r *Run) {
			c.Restrict.Since = c.Restrict.Since.Add(-20)
		}, BadShape},
		{"a restriction on another prop", func(t *testing.T, c *Candidate, r *Run) { c.Restrict.Dated.Prop = "created_on" }, BadShape},
		{"no restriction at all", func(t *testing.T, c *Candidate, r *Run) { c.Restrict = nil }, BadShape},
		{"a watch claim that is false", func(t *testing.T, c *Candidate, r *Run) {
			i := liveIndex(*c)
			setAnswer(t, &c.Proof.Evidence[i], countAnswer(5))
			k, _ := ReadKey(c.Proof.Evidence[i].Read)
			r.Answers[k] = countAnswer(5)
		}, SmallSample},
		{"a watch with its answer replayed differently", func(t *testing.T, c *Candidate, r *Run) {
			r.Replay = func(json.RawMessage, Day) (json.RawMessage, error) { return countAnswer(46), nil }
		}, NotReproducible},
	})
}

func TestGateMutationsHistoryEvidenceOfGoal(t *testing.T) {
	q := []byte(`{"start":{"type":"Invoice","where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}}}`)
	by := MustDay("2027-01-31")
	g := Goal{ID: "g1", OntologyID: "o", Text: "Reach 1000", Status: GoalActive,
		Kind: Metric{Query: q, Pointer: "/count", Target: &GoalTarget{Value: NumInt(1000).D, Direction: model.GoalIncrease, By: &by}}}
	build := func(t *testing.T) (Candidate, Run) {
		f := newFixture()
		f.goals = []Goal{g}
		f.add("goal|g1", model.FamilyGoalProgress, "Invoice", countAnswer(560), nil)
		var pts []Point
		for i := 0; i < 20; i++ {
			pts = append(pts, Point{Day: today.Add(i - 19), N: 1, Mean: 500 + 3*float64(i)})
		}
		h, _ := NewHistory(pts)
		f.histories = map[string]History{SeriesID("goal|g1", "value"): h}
		out := Detect(f.in())
		s := findSignal(t, out, "goal|g1|off_track")
		r := f.run()
		r.Tests = out.Tests
		return s.Candidate(), r
	}
	runMutations(t, build, []mutation{
		{"a forged history point", func(t *testing.T, c *Candidate, r *Run) {
			i := slices.IndexFunc(c.Proof.Evidence, func(e Evidence) bool { _, ok := e.At.(AtHistory); return ok })
			pts, _ := HistoryPoints(c.Proof.Evidence[i].Answer)
			pts[3].Mean = 4000
			h, _ := NewHistory(pts)
			setAnswer(t, &c.Proof.Evidence[i], HistoryAnswer(c.Proof.Evidence[i].At.(AtHistory).SeriesID, h))
		}, Inadmissible},
		{"a target moved", func(t *testing.T, c *Candidate, r *Run) {
			for i, cl := range c.Proof.Claims {
				if cmp, ok := cl.V.(Compare); ok {
					if k, ok := cmp.R.(Const); ok {
						k.V = NumInt(100)
						cmp.R = k
						c.Proof.Claims[i].V = cmp
					}
				}
			}
		}, BadConst},
		{"a goal that has no such target", func(t *testing.T, c *Candidate, r *Run) {
			gg := r.Goals["g1"]
			gg.Kind = Metric{Query: q, Pointer: "/count"}
			r.Goals["g1"] = gg
		}, BadConst},
	})
}

// gateCase builds a detector family's gold candidate and the run it verifies in.
func gateCase(t *testing.T, fx func() *detectFixture, fam model.FindingFamily, kind model.FindingKind) (Candidate, Run) {
	t.Helper()
	f := fx()
	out := Detect(f.in())
	r := f.run()
	r.Tests = out.Tests
	return clone(t, signalByFamily(t, out, fam, kind).Candidate()), r
}

func TestGateCountNounTiedToTheRead(t *testing.T) {
	c, r := gateCase(t, gmBreaks, model.FamilyBreaks, model.FindingInsight)
	require.IsType(t, Verified{}, Gate(c, r), "the true noun verifies")
	for _, name := range []string{"n", "total"} {
		t.Run(name, func(t *testing.T) {
			c, r := gateCase(t, gmBreaks, model.FamilyBreaks, model.FindingInsight)
			s := c.Proof.Text.Slots[name]
			s.Unit = UnitCount{Type: "Customer"}
			c.Proof.Text.Slots[name] = s
			rej, ok := Gate(c, r).(Rejected)
			require.True(t, ok, "a noun of a type the read does not count verified")
			require.Equal(t, BadText, rej.Reason, rej.Detail)
			require.Contains(t, rej.Detail, "another type")
		})
	}
	t.Run("a bare count of another type", func(t *testing.T) {
		c, r := gateCase(t, gmBreaks, model.FamilyBreaks, model.FindingChange)
		s := c.Proof.Text.Slots["after"]
		s.Unit = UnitCount{Type: "Customer", Bare: true}
		c.Proof.Text.Slots["after"] = s
		require.IsType(t, Rejected{}, Gate(c, r))
	})
	t.Run("a noun no read counts", func(t *testing.T) {
		c, r := gateCase(t, gmBreaks, model.FamilyBreaks, model.FindingInsight)
		c.Proof.Text.Slots["n"] = Slot{Operand: Const{Name: "n_min", V: NumInt(40)}, Unit: UnitCount{Type: "Invoice"}, V: NumInt(40)}
		require.IsType(t, Rejected{}, Gate(c, r))
	})
}

func TestCountedType(t *testing.T) {
	for _, tc := range []struct {
		name, read, want string
	}{
		{"a count at the start", `{"query":{"start":{"type":"Invoice"},"return":{"count":{"distinct_at":0}}}}`, "Invoice"},
		{"a count of a step", `{"query":{"start":{"type":"Company"},"steps":[{"via":"deal_for","dir":"in","to":"Deal"}],"return":{"count":{"distinct_at":1}}}}`, "Deal"},
		{"a count of a lone path", `{"query":{"start":{"type":"Deal"},"return":{"count":{"distinct_at":null}}}}`, "Deal"},
		{"a count of an unnamed place of a longer path", `{"query":{"start":{"type":"Company"},"steps":[{"via":"v","dir":"in","to":"Deal"}],"return":{"count":{"distinct_at":null}}}}`, ""},
		{"a count past the path", `{"query":{"start":{"type":"Company"},"return":{"count":{"distinct_at":3}}}}`, ""},
		{"a group count", `{"query":{"start":{"type":"Invoice"},"return":{"group_count":{"at":0,"prop":"status"}}}}`, "Invoice"},
		{"an aggregate", `{"query":{"start":{"type":"Invoice"},"steps":[{"via":"billed_to","dir":"out","to":"Customer"}],"return":{"aggregate":{"fns":["count"],"at":1,"prop":"name","group_by":{"at":0}}}}}`, "Customer"},
		{"rows count nothing", `{"query":{"start":{"type":"Invoice"},"return":{"rows":{"columns":[],"limit":1}}}}`, ""},
		{"a read of another kind", `{"measures":{}}`, ""},
		{"not a read", `[`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := countedType(json.RawMessage(tc.read))
			require.Equal(t, tc.want != "", ok)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestGateTargetTiedToTheTypeAndIDOfAnAnswer(t *testing.T) {
	c, r := gateCase(t, gmConcentration, model.FamilyConcentration, model.FindingInsight)
	require.IsType(t, Verified{}, Gate(c, r), "the true target verifies")
	require.NotEmpty(t, c.Targets)
	t.Run("another type, the same id", func(t *testing.T) {
		c, r := gateCase(t, gmConcentration, model.FamilyConcentration, model.FindingInsight)
		c.Targets[0].Type = "Customer"
		rej, ok := Gate(c, r).(Rejected)
		require.True(t, ok)
		require.Equal(t, Unaimed, rej.Reason, rej.Detail)
	})
	t.Run("a name equal to another entity's id", func(t *testing.T) {
		evidence := func(group string) []Evidence {
			return []Evidence{{ID: "e1", Answer: json.RawMessage(`{"kind":"query","result":{"groups":[` + group + `]}}`)}}
		}
		target := func(ty, id string, key TargetKey) *Candidate {
			return &Candidate{Targets: []Target{{Type: ty, ID: id, Key: key}}}
		}
		// the answer holds an Account a1 and a Customer c9 whose injected name is "a1"
		both := evidence(`{"value":{"type":"Account","id":"a1","name":"A"}},{"value":{"type":"Customer","id":"c9","name":"a1"}}`)
		injected := evidence(`{"value":{"type":"Customer","id":"c9","name":"a1"}}`)
		for _, tc := range []struct {
			name string
			c    *Candidate
			ev   []Evidence
			ok   bool
		}{
			{"the entity itself", target("Account", "a1", ByEntityKey), both, true},
			{"a name read as an id", target("Account", "a1", ByEntityKey), injected, false},
			{"a name read as an id of the type it names", target("Customer", "a1", ByEntityKey), injected, false},
			{"a document-only entity by its name", target("Customer", "a1", ByNormName), injected, true},
			{"a name that no answer holds", target("Customer", "nobody", ByNormName), injected, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tc.c.Proof.Evidence = tc.ev
				rej := aimed(tc.c, Run{})
				if tc.ok {
					require.Nil(t, rej)
					return
				}
				require.NotNil(t, rej)
				require.Equal(t, Unaimed, rej.Reason)
			})
		}
	})
	t.Run("a decision's action target", func(t *testing.T) {
		d := Candidate{Body: Decision{Action: Action{Kind: ActionInvestigate, Targets: []EntityRef{{Type: "Customer", ID: "a1"}}}},
			Proof: Proof{Evidence: []Evidence{{ID: "e1", Answer: json.RawMessage(`{"groups":[{"type":"Account","id":"a1","name":"Customer"}]}`)}}}}
		rej := aimed(&d, Run{})
		require.NotNil(t, rej)
		require.Equal(t, Unaimed, rej.Reason)
	})
}
