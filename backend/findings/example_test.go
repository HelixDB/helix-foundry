package findings

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func ExampleNext() {
	// a finding opens, is acknowledged, goes stale, and comes back
	tr, _ := Next(model.FindingInsight, nil, Seen{Strength: Opens{}})
	fmt.Println(tr.To.Name(), tr.Opened)
	tr, _ = Next(model.FindingInsight, tr.To, Acknowledge{})
	fmt.Println(tr.To.Name(), tr.Opened)
	tr, _ = Next(model.FindingInsight, tr.To, Lost{model.StaleNotRefound{}})
	fmt.Println(tr.To.Name(), tr.To.(model.FindingStale).Was.Name())
	tr, _ = Next(model.FindingInsight, tr.To, Seen{Strength: Opens{}})
	fmt.Println(tr.To.Name(), tr.Opened, "(silent: it was only stale)")

	// a lead dismissed "already handled" reopens on a later success, not before
	reason := model.DismissAlreadyHandled
	on := MustDay("2025-02-03")
	dismissed, _ := Next(model.FindingLead, model.FindingNew{}, Dismiss{Reason: &reason, SuccessOn: &on})
	same, _ := Next(model.FindingLead, dismissed.To, Seen{Strength: Opens{}, SuccessOn: &on})
	later := MustDay("2026-01-10")
	again, _ := Next(model.FindingLead, dismissed.To, Seen{Strength: Opens{}, SuccessOn: &later})
	fmt.Println(same.To.Name(), again.To.Name(), again.Opened)

	// a lead can't be dismissed without a reason
	_, err := Next(model.FindingLead, model.FindingNew{}, Dismiss{})
	fmt.Println(err != nil)
	// Output:
	// new true
	// acknowledged false
	// stale acknowledged
	// acknowledged false (silent: it was only stale)
	// dismissed new true
	// true
}

func ExampleFingerprint() {
	fp := func(c Candidate) string { f, _ := Fingerprint(c); return f[:8] }
	// a finding is its signals' identities and kind: numbers, wording and targets are not in it
	a := Candidate{Body: Insight{}, Signals: []SignalID{"breaks|Ticket|late"}}
	b := Candidate{Body: Insight{Claims: []ClaimID{"c1", "c2"}}, Signals: []SignalID{"breaks|Ticket|late"}, Magnitude: 0.9}
	fmt.Println(fp(a) == fp(b))

	// a lead is its goal and its identity, so twins in two tables are one lead
	lead := func(goal GoalID, id, identity string) Candidate {
		return Candidate{Body: Lead{Goal: goal, Subject: EntityRef{"Company", id}, Identity: identity}}
	}
	fmt.Println(fp(lead("g1", "companies:1", "acme.io")) == fp(lead("g1", "crm_companies:77", "acme.io")))
	fmt.Println(fp(lead("g1", "c1", "acme.io")) == fp(lead("g2", "c1", "acme.io")))
	// Output:
	// true
	// true
	// false
}

func ExampleScore() {
	c := Candidate{Body: Insight{}, Magnitude: 0.5, TimeDep: true}
	s := Score(c, ScoreCtx{})
	fmt.Printf("relevance %.1f magnitude %.1f confidence %.1f novelty %.1f -> %.2f\n", s.Relevance, s.Magnitude, s.Confidence, s.Novelty, s.Value())
	// a dismissed finding scores nothing, whatever it measures
	fmt.Println(Score(c, ScoreCtx{Dismissed: true}).Value())
	// Output:
	// relevance 1.0 magnitude 0.5 confidence 0.5 novelty 1.0 -> 0.25
	// 0
}

func ExampleRendered_Segments() {
	r := Rendered{Template: "flags.insight", Slots: map[string]Slot{
		"n":     {Operand: Ref{"e1", "/result/count"}, Unit: UnitCount{Type: "Invoice"}, V: NumInt(60)},
		"flag":  {Unit: UnitName{Kind: NameRule, Type: "Invoice", Name: "late_payer"}},
		"share": {Operand: Ratio{Ref{"e1", "/result/count"}, Ref{"e2", "/result/count"}}, Unit: UnitPercent{}, V: NumFloat(0.15)},
		"total": {Operand: Ref{"e2", "/result/count"}, Unit: UnitCount{Type: "Invoice"}, V: NumInt(400)},
	}}
	for _, s := range r.Segments(PlainNames{}) {
		switch s := s.(type) {
		case Text:
			fmt.Printf("text  %q\n", s.S)
		case SegmentValue:
			fmt.Printf("value %q (slot %s, evidence %q)\n", s.Display, s.Slot, s.E)
		}
	}
	// Output:
	// value "60 Invoices" (slot n, evidence "e1")
	// text  " are "
	// value "late_payer" (slot flag, evidence "")
	// text  ", "
	// value "15%" (slot share, evidence "e1")
	// text  " of "
	// value "400 Invoices" (slot total, evidence "e2")
	// text  "."
}

func ExampleGate() {
	f := newFixtureForExample()
	cand, run := volumeExample(f)
	fmt.Printf("%T\n", Gate(cand, run))
	// a perturbed number is caught by the replay of the same read
	i := liveIndex(cand)
	forged, _ := NewEvidence(cand.Proof.Evidence[i].ID, cand.Proof.Evidence[i].Read, cand.Proof.Evidence[i].At, countAnswer(900), "/result/count")
	cand.Proof.Evidence[i] = forged
	v := Gate(cand, run).(Rejected)
	fmt.Println(v.Reason)
	// Output:
	// findings.Verified
	// not_reproducible
}

func newFixtureForExample() *detectFixture {
	f := newFixture()
	f.add("count|Invoice", model.FamilyVolume, "Invoice", countAnswer(560), countAnswer(412))
	return f
}

func volumeExample(f *detectFixture) (Candidate, Run) {
	out := Detect(f.in())
	for _, s := range out.Signals {
		if s.Identities[0] == "count|Invoice" {
			r := f.run()
			r.Tests = out.Tests
			return s.Candidate(), r
		}
	}
	panic("no volume signal")
}

func ExampleProof_Check() {
	e1, _ := NewEvidence("e1", json.RawMessage(`{"query":{}}`), AtLive{}, countAnswer(412), "/result/count")
	ok := Proof{Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"c1", NonEmpty{E: "e1"}}}}
	fmt.Println(ok.Check())
	dangling := Proof{Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"c1", NonEmpty{E: "e9"}}}}
	fmt.Println(dangling.Check())
	// a statistic without a minimum support is refused
	n := Ref{"e1", "/result/count"}
	stat := Proof{Evidence: []Evidence{e1}, Claims: []Named[Claim]{{"c1", Compare{L: Ratio{n, n}, Op: Ge, R: Const{Name: "one", V: NumInt(1)}}}}}
	fmt.Println(stat.Check())
	// Output:
	// <nil>
	// claim c1 reads e9, which is not in the proof
	// claim c1 is a statistic over [e1] with no minimum support on any of them
}

func ExampleCompare_periods() {
	// "after" is over periods: a month that overlaps a day is not provably after it
	pass, _ := ParsePeriod("2023-04-18")
	march, _ := ParsePeriod("2023-03")
	april, _ := ParsePeriod("2023-04")
	may, _ := ParsePeriod("2023-05")
	fmt.Println(may.After(pass), april.After(pass), march.After(pass), march.Before(pass))
	// Output: true false false true
}

func ExampleCriteria_Check() {
	c, _ := ParseCriteria([]byte(vcCriteriaJSON()))
	_, err := c.Check(vcSchema())
	fmt.Println(err)
	// a decision may not be dated by a record-creation column
	bad, _ := ParseCriteria([]byte(replaceOnce(vcCriteriaJSON(), `{"at":1,"prop":"status_since"}]`, `{"at":0,"prop":"created_at"}]`, `"order_by":{"at":1,"prop":"status_since","desc":true}`, `"order_by":{"at":0,"prop":"created_at","desc":true}`)))
	_, err = bad.Check(vcSchema())
	fmt.Println(err)
	// Output:
	// <nil>
	// criterion "passed_deal" query 1: a decision cannot be dated by "created_at", a record-creation column: use it only for "known since"
}

func replaceOnce(s string, pairs ...string) string {
	for i := 0; i < len(pairs); i += 2 {
		for j := 0; j+len(pairs[i]) <= len(s); j++ {
			if s[j:j+len(pairs[i])] == pairs[i] {
				s = s[:j] + pairs[i+1] + s[j+len(pairs[i]):]
				break
			}
		}
	}
	return s
}

func ExampleCriteria_Words() {
	c, _ := ParseCriteria([]byte(vcCriteriaJSON()))
	for _, line := range c.Words(PlainNames{})[:3] {
		fmt.Printf("%s: %s\n", line.Role, plainText(line.Segments))
	}
	// Output:
	// match: Company whose sector is devtools
	// anchor: Company, deal_for Deal whose status is passed
	// success: Company, raised FundingRound whose amount_usd is at least 5000000 and amount_usd_currency is USD
}

func ExampleDelta_Apply() {
	c, _ := ParseCriteria([]byte(vcCriteriaJSON()))
	// the hunter saw "Developer Tools" in the data: a synonym, proposed, dry-run, confirmed by a person
	d := AddValues{At: CondAt{Criterion: "thesis", Branch: 0, Step: -1, Cond: 0}, Values: []json.RawMessage{json.RawMessage(`"Developer Tools"`)}}
	out, err := d.Apply(c)
	fmt.Println(err, len(c.Match[0].Any), "->", len(out.Match[0].Any))
	// an anchor can't lose a condition
	_, err = DropCondition{At: CondAt{Criterion: "passed_deal", Step: 0, Cond: 0}}.Apply(c)
	fmt.Println(err)
	// Output:
	// <nil> 1 -> 2
	// a condition of "passed_deal", an anchor or a success, cannot be dropped
}

func ExampleHuntMark() {
	last := HuntMark{Load: LoadState{LoadID: "l1", Rev: 4}, CriteriaRev: 2, DismissSeq: 7}
	fmt.Println(last.Unchanged(last))
	fmt.Println(last.Unchanged(HuntMark{Load: LoadState{LoadID: "l1", Rev: 4}, CriteriaRev: 2, DismissSeq: 8}), "(a dismissal)")
	// Output:
	// true
	// false (a dismissal)
}

func ExampleStep() {
	now := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	h := Hypothesis{Fingerprint: "s", Origin: HypDetector{}, Test: model.SeriesTrend{Series: "s", Dir: model.DirUp},
		Registered: Registered{At: now.AddDate(0, 0, -30)}, State: model.HypWatching{}}
	// first look: 14 new points that do not hold, but not futile: look again
	h, ev := Step(h, Look{Outcome: FailedEval{P: 0.1}, Checkpoint: true}, now)
	fmt.Printf("%T\n", ev)
	// second look: it holds out of sample
	_, ev = Step(h, Look{Outcome: Held{P: 1e-5}, Checkpoint: true}, now)
	fmt.Printf("%T\n", ev)
	// a futile first look drops it
	_, ev = Step(Hypothesis{State: model.HypWatching{}, Test: model.SeriesTrend{}, Registered: Registered{At: now}}, Look{Outcome: FailedEval{P: 0.8, Futile: true}, Checkpoint: true}, now)
	fmt.Printf("%+v\n", ev)
	// Output:
	// findings.StepNone
	// findings.StepPromote
	// {Reason:futile}
}

func ExampleNotebook_Register() {
	now := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	h := Hypothesis{Fingerprint: "s", Origin: HypDetector{}, Test: model.SeriesTrend{Series: "s", Dir: model.DirUp}, Registered: Registered{At: now}}
	nb, err := Notebook{}.Register(h, now)
	fmt.Println(len(nb.Hyps), err)
	_, err = nb.Register(h, now)
	fmt.Println(err)
	nb.Hyps[0] = nb.Hyps[0].Dismissed(0.4, now)
	_, err = nb.Register(h, now)
	fmt.Println(err)
	// Output:
	// 1 <nil>
	// the hypothesis is already registered
	// the hypothesis was dismissed
}

func ExampleRegister() {
	// each run tests every stored series and registers at most two hypotheses, by Benjamini–Hochberg over all of them
	tested := []Tested{
		{Series: "s1", Identity: "breaks|T|c", P: 1e-6, Effect: 0.05, Eligible: true, Test: model.SeriesTrend{Series: "s1", Dir: model.DirUp}},
		{Series: "s2", Identity: "holds|f|T", P: 0.6, Effect: 0.01, Eligible: true},
		{Series: "s3", Identity: "count|T", P: 1e-7, Effect: 40, Eligible: false}, // a count is a stock: tested, never registered
	}
	regs, _ := Register(tested, nil)
	for _, r := range regs {
		fmt.Println(r.Series, r.Identity)
	}
	blocked, _ := Register(tested, map[string]bool{"breaks|T|c": true})
	fmt.Println(len(blocked), "when an open finding already holds the identity")
	// Output:
	// s1 breaks|T|c
	// 0 when an open finding already holds the identity
}

func ExampleParseSegmented() {
	seg, ok := ParseSegmented("segmented|window%7CInvoice%7Cissued_on%7C0|status|overdue")
	fmt.Println(seg.Of, seg.Prop, seg.Value, ok)
	// Output: window|Invoice|issued_on|0 status overdue true
}

func ExampleWithin() {
	whole := []byte(`{"ends":{"A":"2026-10-27","B":"2026-10-01"},"measures":[1,2]}`)
	fmt.Println(Within(whole, []byte(`{"ends":{"A":"2026-10-27"}}`)))
	fmt.Println(Within(whole, []byte(`{"ends":{"A":"2026-10-26"}}`)))
	fmt.Println(Within(whole, []byte(`{"measures":[1]}`)))
	// Output:
	// true
	// false
	// false
}

func ExampleSegmentGroup() {
	fmt.Println(SegmentGroup("segmented|window%7CInvoice%7Cissued_on%7C0|status|overdue"))
	fmt.Println(SegmentGroup("segmented|window%7CInvoice%7Cissued_on%7C3|status|overdue"))
	fmt.Printf("%q\n", SegmentGroup("window|Invoice|issued_on|0"))
	// Output:
	// segmented|window%7CInvoice%7Cissued_on|status|overdue
	// segmented|window%7CInvoice%7Cissued_on|status|overdue
	// ""
}

func ExampleWindowBack() {
	for _, f := range []string{"0", "3", "364", "30"} {
		back, ok := WindowBack(f)
		fmt.Println(f, back, ok)
	}
	// Output:
	// 0 0 true
	// 3 3 true
	// 364 4 true
	// 30 0 false
}

func ExampleDeltaWords() {
	c, _ := ParseCriteria([]byte(vcCriteriaJSON()))
	d := AddValues{At: CondAt{Criterion: "thesis", Step: -1}, Values: []json.RawMessage{json.RawMessage(`"Developer Tools"`)}}
	fmt.Println(SegmentsText(DeltaWords(c, d, PlainNames{})))
	// Output: Add Developer Tools to the sector condition of thesis
}
