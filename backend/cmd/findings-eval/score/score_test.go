package score

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func countAnswer(n int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"kind":"query","query_echo":{},"result":{"kind":"count","count":%d},"stats":{"matched":1,"patterns":1,"terminal":"store"}}`, n))
}

func recMeasure(key string, fam model.FindingFamily, ty string, now int, before int, baseVersion string) RecMeasure {
	m := RecMeasure{Key: key, Family: fam, Types: []string{ty}, Basis: "b-" + key,
		Read:   json.RawMessage(fmt.Sprintf(`{"query":{"start":{"type":%q,"where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}},"tag":%q}}`, ty, key)),
		Answer: countAnswer(now), LoadID: "load1", LoadRev: 7, VersionID: "v2", AskedOn: "2026-11-03"}
	if before >= 0 {
		m.Base = &RecBase{Basis: "b-" + key, Answer: countAnswer(before), LoadID: "load0", LoadRev: 3, VersionID: baseVersion, AskedOn: "2026-10-27"}
	}
	return m
}

// An invoice count that jumps is a change; a contact count that jumps under a new version is the source-change guard's
// suppression (P6); invoices lacking a link are a coverage insight carrying the generator's 400 (P12).
func syntheticWeek() Recording {
	return Recording{Name: "synthetic", AskedOn: "2026-11-03", LoadID: "load1", LoadRev: 7, Version: "v2", Measures: []RecMeasure{
		recMeasure("count|Invoice", model.FamilyVolume, "Invoice", 1611, 1200, "v2"),
		recMeasure("count|Contact", model.FamilyVolume, "Contact", 471, 371, "v1"),
		recMeasure("lacks|Invoice|invoice_for|out|Account", model.FamilyCoverage, "Invoice", 400, 3, "v2"),
	}}
}

func TestReplayScoresPlants(t *testing.T) {
	rep, err := syntheticWeek().Replay()
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, o := range rep.Observed {
		if o.Verified {
			texts = append(texts, o.Text)
		}
	}
	if len(texts) == 0 {
		t.Fatalf("nothing verified: %+v", rep.Observed)
	}
	// the plants of the week's snapshot that the synthetic data holds
	results, unexplained := ScorePlants("anchor+7d", rep)
	got := map[string]PlantResult{}
	for _, r := range results {
		got[r.ID] = r
	}
	if !got["P6"].OK {
		t.Errorf("P6 (suppressed): %+v; texts %v", got["P6"], texts)
	}
	if got["P3"].OK || got["P4"].OK {
		t.Errorf("P3 and P4 are not in the synthetic data: %+v %+v", got["P3"], got["P4"])
	}
	// the anchor's P12 is scored from the same replay of the data: found, with the 400 in its words
	anchor, _ := ScorePlants("anchor", rep)
	for _, r := range anchor {
		if r.ID == "P12" && !r.OK {
			t.Errorf("P12 not found: %+v (%v)", r, texts)
		}
	}
	if len(unexplained) == 0 {
		t.Errorf("the invoice jump is no plant: it must be reported as unexplained")
	}
}

func TestSuppressionNeedsABaseline(t *testing.T) {
	rec := syntheticWeek()
	rec.Measures[1].Base = nil
	rep, err := rec.Replay()
	if err != nil {
		t.Fatal(err)
	}
	results, _ := ScorePlants("anchor+7d", rep)
	for _, r := range results {
		if r.ID == "P6" && r.OK {
			t.Fatalf("a Contact count with no baseline was taken for a suppression")
		}
	}
}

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
	pub := []Published{
		{Kind: "decision", Family: "flags", Text: "Contact the renewal_due accounts", FlipsVerified: 1},
		{Kind: "emerging", Text: "ticket_closed_after_opened breaks are rising", Series: "ticket_closed_after_opened"},
	}
	got := map[string]bool{}
	for _, r := range ScorePublished(pub) {
		got[r.ID] = r.OK
	}
	if !got["P8"] || !got["P15"] || got["P16"] {
		t.Fatalf("%v", got)
	}
	pub[0].FlipsVerified = 0
	for _, r := range ScorePublished(pub) {
		if r.ID == "P8" && r.OK {
			t.Fatal("a decision with no verified flip is not P8")
		}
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
