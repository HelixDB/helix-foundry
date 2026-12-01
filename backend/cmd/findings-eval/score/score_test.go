package score

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestScoreLeads(t *testing.T) {
	s := ScoreLeads([]string{"a", "b", "b", "z"}, []string{"a", "b", "c"})
	if s.Precision != 2.0/3 || s.Recall != 2.0/3 || len(s.Duplicates) != 1 || s.Missed[0] != "c" || s.Spurious[0] != "z" {
		t.Fatalf("%+v", s)
	}
	if e := ScoreLeads(nil, nil); e.Precision != 1 || e.Recall != 1 {
		t.Fatalf("nothing expected, nothing found is perfect: %+v", e)
	}
}

func TestExpectedLeadsLeaveOutDismissals(t *testing.T) {
	var p VCPlanted
	raw := `{"snapshots":{"vc.sql":{"leads":["a.example","b.example","c.example"]}},
	 "variants":{"V7":{"new_leads":[{"domain":"v7.example"}]}},
	 "seeded_dismissals":[{"domain":"b.example"}],
	 "non_leads":[{"id":"X3","domain":"x3.example","why":"none"}]}`
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(p.Expected("vc.sql"), ","); got != "a.example,c.example" {
		t.Fatalf("%s", got)
	}
	if got := strings.Join(p.Expected("vc.sql", "V7"), ","); got != "a.example,c.example,v7.example" {
		t.Fatalf("%s", got)
	}
	rec := Recording{Leads: []Lead{{Domain: "x3.example"}}, Runs: []RunLeads{{Leads: []string{"b.example"}}}}
	hits := NonLeadHits(p, rec)
	if len(hits) != 2 {
		t.Fatalf("a non-lead and a dismissed lead raised again: %v", hits)
	}
}

func TestChurnAndCoverage(t *testing.T) {
	same := []string{"a", "b", "c", "d"}
	if c := Churn([][]string{same, same, same}); c != 0 {
		t.Fatalf("%v", c)
	}
	if c := Churn([][]string{same, {"a", "b", "c", "x"}}); c != 0.5 {
		t.Fatalf("one dropped and one added of four: %v", c)
	}
	if c := Churn([][]string{same, {"a", "b", "c", "d", "x", "y"}}); c != 0.5 {
		t.Fatalf("every fingerprint a reload adds counts, not one a reload: %v", c)
	}
	if got := RunsToCover([]RunLeads{{Leads: []string{"a"}}, {Leads: []string{"b", "c"}}}, []string{"a", "b", "c"}); got != 2 {
		t.Fatalf("%d", got)
	}
	if got := RunsToCover([]RunLeads{{Leads: []string{"a"}}}, []string{"a", "b"}); got != 0 {
		t.Fatalf("%d", got)
	}
	if CeilDiv(150, 20) != 8 || CeilDiv(40, 20) != 2 {
		t.Fatal("ceil")
	}
}

func TestHunterVariantIdentity(t *testing.T) {
	var p VCPlanted
	if err := json.Unmarshal([]byte(`{"variants":{"V7":{"new_leads":[{"domain":"v7.example"}]},"V6":{"new_leads":[{"domain":"v6.example"}]}}}`), &p); err != nil {
		t.Fatal(err)
	}
	vs := []VariantEntry{
		{Delta: json.RawMessage(`{"kind":"add_values","values":["Developer Tools"]}`), NewDomains: []string{"v7.example", "other.example"}},
		{Delta: json.RawMessage(`{"kind":"add_alternative","alternative":{"x":"founded"}}`), NewDomains: []string{"v6.example"}},
		{Delta: json.RawMessage(`{"kind":"drop_condition"}`)},
	}
	s := ScoreHunter(p, vs)
	if !s.Found["V7"] || !s.Found["V6"] || s.Found["X13"] || s.Precision["V7"] != 0.5 || s.Precision["V6"] != 1 {
		t.Fatalf("%+v", s)
	}
	if got := ScoreHunter(p, nil); got.Found["V7"] || got.Found["V6"] || got.Found["X13"] {
		t.Fatalf("a no-op hunter scores zero: %+v", got)
	}
}

func TestPublishedPlants(t *testing.T) {
	const rule = "derived:renewal_due"
	other := []string{"derived:late_payer"}
	p8 := func(pub ...Published) PlantResult {
		rs := ScorePublished(append(pub, Published{Kind: "emerging", Text: "ticket_closed_after_opened breaks are rising", Series: "ticket_closed_after_opened"}))
		if len(rs) != 1 || rs[0].ID != "P8" {
			t.Fatalf("%v", rs)
		}
		return rs[0]
	}
	// what the commit before this one passed: any decision with a removal flip on the rule, whatever its words and family
	outlier := Published{Kind: "decision", Family: "outlier", Text: "61 Subscriptions Subscription.", FlipsVerified: 2, FlipPreds: []string{"link:subscription_of", rule}, ExplainPreds: []string{rule}}
	if r := p8(outlier); r.OK {
		t.Fatalf("a decision of another family that does not name the rule is not P8, whatever its flips end: %+v", r)
	}
	// what the commit before that one passed: words or family, and any removal flip
	late := Published{Kind: "decision", Family: "flags", Text: "Contact the renewal_due accounts", FlipsVerified: 1, FlipPreds: other, ExplainPreds: other}
	if r := p8(late); r.OK {
		t.Fatalf("a flags decision whose words name the rule and whose flip ends another is not P8: %+v", r)
	}
	flags := Published{Kind: "decision", Family: "flags", Text: "61 Subscriptions renewal_due.", FlipsVerified: 2, FlipPreds: []string{rule}, ExplainPreds: []string{rule}}
	if r := p8(flags); !r.OK || r.Matched != 2 {
		t.Fatalf("a flags decision whose flips end the rule, on an explain of it, is P8: %+v", r)
	}
	words := flags
	words.Family = "outlier"
	if r := p8(words); !r.OK {
		t.Fatalf("words that name the rule are enough with the flips: %+v", r)
	}
	if r := p8(late, outlier, flags); !r.OK {
		t.Fatalf("one decision on the rule is enough: %+v", r)
	}
	noPreds := flags
	noPreds.FlipPreds = nil
	if r := p8(noPreds); r.OK {
		t.Fatalf("a recording with no flip_preds scores false: %+v", r)
	}
	noExplain := flags
	noExplain.ExplainPreds = nil
	if r := p8(noExplain); r.OK || !strings.Contains(r.Why, "explain") {
		t.Fatalf("a decision whose proof shows no explain of the rule is not P8: %+v", r)
	}
	noFlip := flags
	noFlip.FlipsVerified, noFlip.FlipPreds = 0, nil
	if r := p8(noFlip); r.OK {
		t.Fatalf("a decision with no verified flip is not P8: %+v", r)
	}
	if r := p8(Published{Kind: "insight", Family: "flags", Text: "renewal_due", FlipsVerified: 1, FlipPreds: []string{rule}, ExplainPreds: []string{rule}}); r.OK {
		t.Fatalf("only a decision is P8: %+v", r)
	}
}

func TestPublishedReadings(t *testing.T) {
	const rule = "derived:renewal_due"
	read := func(pub ...Published) (flip, byRule bool) {
		f, r := PublishedReadings(pub)
		return f.OK, r.OK
	}
	outlier := Published{Kind: "decision", Family: "outlier", Text: "61 Subscriptions Subscription.", FlipsVerified: 2, FlipPreds: []string{rule}, ExplainPreds: []string{rule}}
	if f, r := read(outlier); !f || !r {
		t.Fatalf("by plan line 1525 and line 1407, a decision with verified flips on an explain of the rule is found, whatever its words: %v %v", f, r)
	}
	late := Published{Kind: "decision", Family: "flags", Text: "renewal_due", FlipsVerified: 1, FlipPreds: []string{"derived:late_payer"}, ExplainPreds: []string{"derived:late_payer"}}
	if f, r := read(late); !f || r {
		t.Fatalf("a verified flip on another rule is line 1525's and not line 1407's: %v %v", f, r)
	}
	noExplain := outlier
	noExplain.ExplainPreds = nil
	if f, r := read(noExplain); !f || r {
		t.Fatalf("line 1407 asks for an explain: %v %v", f, r)
	}
	if f, r := read(Published{Kind: "decision", Family: "flags", Text: "renewal_due"}); f || r {
		t.Fatalf("a decision with no verified flip is neither: %v %v", f, r)
	}
	if f, r := read(); f || r {
		t.Fatalf("no decision is neither: %v %v", f, r)
	}
}

func TestPrint(t *testing.T) {
	var b strings.Builder
	ok := Print(&b, []Row{Verdict("a", "100%", "100%", true), Waiting("b", "1", "later"), Verdict("c", "1", "0", false, "case 1")})
	if ok {
		t.Fatal("a failing row is not a pass")
	}
	for _, want := range []string{"PASS", "PENDING", "FAIL", "1 pass, 1 fail, 1 pending", "case 1"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in\n%s", want, b.String())
		}
	}
}

func TestPrintReportsRowsThatAreNotGates(t *testing.T) {
	var b strings.Builder
	if !Print(&b, []Row{Verdict("a", "100%", "100%", true), Report("a reading", "not found", "why not")}) {
		t.Fatal("a reported row is neither a pass nor a fail")
	}
	for _, want := range []string{"REPORTED", "reported, not a gate", "1 pass, 0 fail, 0 pending, 1 reported", "why not"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in\n%s", want, b.String())
		}
	}
}

// The planted intent is a set of domains with names; a variant's subjects are read by the domain the recording holds
// for them, and by the dry run's name where it holds none, so a correct V7 is not scored 0 for carrying engine ids.
func TestHunterPrecisionReadsTheIntentByDomainOrName(t *testing.T) {
	var p VCPlanted
	if err := json.Unmarshal([]byte(`{"variants":{"V7":{"new_leads":[{"domain":"tarnjet.example","name":"Tarnjet"},{"domain":"pyx.example","name":"Pyxster"}]}}}`), &p); err != nil {
		t.Fatal(err)
	}
	v7 := json.RawMessage(`{"kind":"add_values","values":["Developer Tools"]}`)
	for name, tt := range map[string]struct {
		v    VariantEntry
		want float64
	}{
		"an engine id, no name (what the recorder wrote before)": {VariantEntry{Delta: v7, NewDomains: []string{"sC-00008"}}, 0},
		"an engine id and the generator's name":                  {VariantEntry{Delta: v7, NewDomains: []string{"sC-00008"}, NewNames: []string{"Tarnjet"}}, 1},
		"the domain the recording holds":                         {VariantEntry{Delta: v7, NewDomains: []string{"tarnjet.example"}, NewNames: []string{"Other"}}, 1},
		"one in, one out":                                        {VariantEntry{Delta: v7, NewDomains: []string{"pyx.example", "z.example"}, NewNames: []string{"Pyxster", "Z"}}, 0.5},
		"neither":                                                {VariantEntry{Delta: v7, NewDomains: []string{"sC-1"}, NewNames: []string{"Nobody"}}, 0},
	} {
		if got := ScoreHunter(p, []VariantEntry{tt.v}).Precision["V7"]; got != tt.want {
			t.Errorf("%s: precision %v, want %v", name, got, tt.want)
		}
	}
	perRun := func(runs ...int) HunterScore {
		var vs []VariantEntry
		for _, r := range runs {
			vs = append(vs, VariantEntry{Run: r})
		}
		return ScoreHunter(p, vs)
	}
	if s := perRun(1, 1, 1, 2, 2, 3); s.PerRunMax != 3 || s.Excess {
		t.Fatalf("three in a run is within the limit: %+v", s)
	}
	if s := perRun(1, 1, 1, 1, 2); s.PerRunMax != 4 || !s.Excess {
		t.Fatalf("four in one run is over it: %+v", s)
	}
}
