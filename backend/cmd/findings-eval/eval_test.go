package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The deterministic gates that need no recording and no model run in CI: the scripted swarm and hunter harnesses
// pass, and a gate with no recording is pending, never passing.
func TestGatesWithoutRecordings(t *testing.T) {
	root, err := repoRoot("")
	if err != nil {
		t.Fatal(err)
	}
	p := newPaths(root)
	p.testdata = t.TempDir() // the committed recordings are scored by the gates command, whose failures are findings, not CI's
	rows := Gates(context.Background(), p, true)
	byGate := map[string]score.Row{}
	for _, r := range rows {
		byGate[r.Gate] = r
		if r.Status == score.Fail {
			t.Errorf("%s: %s %v", r.Gate, r.Measured, r.Detail)
		}
	}
	for _, g := range []string{"Swarm harness, scripted model", "Hunter harness, scripted model"} {
		if byGate[g].Status != score.Pass {
			t.Errorf("%s: %+v", g, byGate[g])
		}
	}
}

func TestSelfTestCatchesAForgery(t *testing.T) {
	// a harness whose gate accepted everything would pass the scenarios above; this one makes sure the forgeries are
	// run at all and rejected
	for _, mutate := range []func(obj){
		func(m obj) { m["claims"].([]any)[1].(obj)["r"] = obj{"value": 9999} },
	} {
		sig, err := selfSignal()
		if err != nil {
			t.Fatal(err)
		}
		env, w, l := selfEnv(selfAgent(mutate), concede(), swarm.Caps{})
		rep, _, err := runSwarm(context.Background(), env, w, l, []findings.Signal{sig}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Verified != 0 || rep.Agents != 1 {
			t.Fatalf("%+v", rep)
		}
	}
}

func TestRepoRootFindsTheBackend(t *testing.T) {
	root, err := repoRoot("")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(root) == "" {
		t.Fatal(root)
	}
}

// `swarm --out` writes what `precision` reads as the top five: the verified findings by their score, not in the
// order the lenses finished.
func TestVerifiedFindingsAreWrittenBestFirst(t *testing.T) {
	verified := func(fp string, value float64) swarm.Proposal {
		return swarm.Proposal{Verdict: findings.Verified{Fingerprint: fp, Scores: findings.Scores{Relevance: 1, Magnitude: value, Confidence: 1, Novelty: 1}}}
	}
	rejected := swarm.Proposal{Verdict: findings.Rejected{Reason: findings.SmallSample}}
	got := bestFirst([]swarm.Proposal{verified("low", 0.1), rejected, verified("high", 0.9), verified("tie-a", 0.5), verified("tie-b", 0.5)})
	var order []string
	for _, p := range got {
		order = append(order, p.Verdict.(findings.Verified).Fingerprint)
	}
	if want := []string{"high", "tie-a", "tie-b", "low"}; !slices.Equal(order, want) {
		t.Fatalf("order %v, want %v", order, want)
	}
}

// Every recording shows P8 under the plan's three wordings: the gate and two reported readings, which never fail a run.
func TestP8IsReadTheTwoOtherWays(t *testing.T) {
	const rule = "derived:renewal_due"
	pub := []score.Published{{Kind: "decision", Family: "outlier", Text: "61 Subscriptions Subscription.", FlipsVerified: 2, FlipPreds: []string{rule}, ExplainPreds: []string{rule}}}
	rows := p8Readings(pub)
	if len(rows) != 2 || rows[0].Status != score.Reported || rows[1].Status != score.Reported ||
		rows[0].Gate != "P8 by plan line 1525: a decision with >= 1 Verified flip" ||
		rows[1].Gate != "P8 by plan line 1407: a decision on renewal_due with an explain and a verified removal flip" {
		t.Fatalf("%+v", rows)
	}
	if rows[0].Measured != "found (2 verified removal flips)" || rows[1].Measured != "found (2 verified removal flips)" {
		t.Fatalf("%+v", rows)
	}
	pub[0].ExplainPreds = nil
	if rows = p8Readings(pub); rows[0].Measured[:5] != "found" || rows[1].Measured != "not found" || len(rows[1].Detail) != 1 {
		t.Fatalf("%+v", rows)
	}
	if rows = p8Readings(nil); len(rows) != 2 || rows[0].Status != score.Reported || rows[0].Measured != "no published findings recorded" {
		t.Fatalf("%+v", rows)
	}
}

// Acme has a directory for each path: both are pending when nothing is recorded, never passing and never skipped, and a
// no-AI recording holds no agent finding.
func TestAcmeRowsAreOfBothPaths(t *testing.T) {
	p := newPaths(t.TempDir())
	p.testdata = t.TempDir()
	var gates []string
	for _, r := range acmeRows(p) {
		if r.Status != score.Pending {
			t.Errorf("%s: %s", r.Gate, r.Status)
		}
		gates = append(gates, r.Gate)
	}
	for _, want := range []string{"Planted Acme: recall P1-P5, P9-P13 (no AI)", "Planted Acme: recall P1-P5, P9-P13 (model path)",
		"Planted Acme: P14 found, and no agent finding published (no AI)", "Planted Acme: P8 decision with a Verified flip, P14 found (model path)",
		"Planted Acme: fingerprint churn across 5 re-loads (model path)"} {
		if !slices.Contains(gates, want) {
			t.Errorf("no row %q in %q", want, gates)
		}
	}
	recs := map[string]score.Recording{"anchor": {Published: []score.Published{{Kind: "insight", Origin: "detector"}}}}
	if got := agentFindings(recs); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	recs["anchor+7d"] = score.Recording{Published: []score.Published{{Kind: "decision", Origin: "agent", Text: "x"}}}
	if got := agentFindings(recs); len(got) != 1 || got[0] != "anchor+7d: an agent decision: x" {
		t.Fatalf("%v", got)
	}
}

// The recorded hunter row: V6, V7 and X13 all proposed, at least half of each one's new subjects in the intent, at most
// three a run; the no-op hunter, and a model recording that proposed only V7, fail it; no recording is pending.
func TestRecordedHunterRow(t *testing.T) {
	var planted score.VCPlanted
	raw := `{"variants":{"V7":{"new_leads":[{"domain":"a.example","name":"A"}]},"V6":{"new_leads":[{"domain":"b.example","name":"B"}]},"X13":{"new_leads":[]}}}`
	if err := json.Unmarshal([]byte(raw), &planted); err != nil {
		t.Fatal(err)
	}
	v7 := score.VariantEntry{Delta: json.RawMessage(`{"kind":"add_values","values":["Developer Tools"]}`), NewDomains: []string{"sC-1"}, NewNames: []string{"A"}, Run: 1}
	v6 := score.VariantEntry{Delta: json.RawMessage(`{"kind":"add_alternative","alternative":{"via":"founded"}}`), NewDomains: []string{"b.example"}, Run: 2}
	x13 := score.VariantEntry{Delta: json.RawMessage(`{"kind":"exclude_values","values":["crypto devtools"]}`), Run: 3}
	row := func(vs ...score.VariantEntry) score.Row {
		return hunterRecordedRow(planted, map[string]score.Recording{"vc.model": {Variants: vs}})
	}
	if r := hunterRecordedRow(planted, nil); r.Status != score.Pending {
		t.Fatalf("no model recording is pending: %+v", r)
	}
	if r := row(v7, v6, x13); r.Status != score.Pass {
		t.Fatalf("%+v", r)
	}
	if r := row(v7); r.Status != score.Fail || len(r.Detail) != 2 {
		t.Fatalf("V6 and X13 not proposed (what the round-5b recording came to): %+v", r)
	}
	if r := row(); r.Status != score.Fail {
		t.Fatalf("the no-op hunter scores 0: %+v", r)
	}
	wrong := v7
	wrong.NewNames = []string{"Nobody"}
	if r := row(wrong, v6, x13); r.Status != score.Fail {
		t.Fatalf("a V7 whose new subjects are not in the intent: %+v", r)
	}
	crowded := []score.VariantEntry{v7, v6, x13, {Delta: json.RawMessage(`{"kind":"drop_condition"}`), Run: 1}, {Delta: json.RawMessage(`{"kind":"drop_condition"}`), Run: 1}, {Delta: json.RawMessage(`{"kind":"drop_condition"}`), Run: 1}}
	if r := row(crowded...); r.Status != score.Fail {
		t.Fatalf("four variants in the first run: %+v", r)
	}
}

// The success coverage row holds every phase to the SQL's number for that phase's own criteria: the model recording
// that confirmed V7 and V6 is right at 0.4096 before and at the confirmed hunt's number after, and wrong at any other.
func TestCoverageRowHoldsEveryPhase(t *testing.T) {
	root, err := repoRoot("")
	if err != nil {
		t.Fatal(err)
	}
	planted, err := score.LoadVCPlanted(newPaths(root).vcPlanted)
	if err != nil {
		t.Fatal(err)
	}
	st := planted.CoverageStates
	base := []string{"contains dev tools", "contains devtools"}
	both := []string{"contains Developer Tools", "contains dev tools", "contains devtools"}
	phase := func(name string, rev uint32, sector []string, path bool, cov float64) score.HuntPhase {
		return score.HuntPhase{Phase: name, Rev: rev, Sector: sector, Path: path, Coverage: &score.HuntCoverage{SuccessCoverage: cov}}
	}
	right := []score.HuntPhase{
		phase("run1", 1, base, false, st["base"].SuccessCoverage), phase("run3", 1, base, false, st["base"].SuccessCoverage),
		phase("confirmed", 3, both, true, st["V6+V7"].SuccessCoverage), phase("variants", 1, base, false, st["base"].SuccessCoverage)}
	row := func(ps ...score.HuntPhase) score.Row {
		var last *score.HuntCoverage
		if len(ps) > 0 {
			last = ps[len(ps)-1].Coverage
		}
		return coverageRow(planted, "vc, model path", score.Recording{HuntPhases: ps, Coverage: last})
	}
	if r := row(right...); r.Status != score.Pass || len(r.Detail) != 4 {
		t.Fatalf("%+v", r)
	}
	wrongFirst := slices.Clone(right)
	wrongFirst[0] = phase("run1", 1, base, false, 0.3)
	if r := row(wrongFirst...); r.Status != score.Fail || !strings.Contains(r.Measured, "1 of 4 phases") {
		t.Fatalf("a wrong phase before the last: %+v", r)
	}
	atLastPhaseAlone := slices.Clone(right)
	atLastPhaseAlone[2] = phase("confirmed", 3, both, true, st["base"].SuccessCoverage)
	if r := row(atLastPhaseAlone...); r.Status != score.Fail {
		t.Fatalf("the confirmed hunt held to the unconfirmed number (the failure this row was written for): %+v", r)
	}
	unknown := slices.Clone(right)
	unknown[2] = phase("confirmed", 3, append([]string{"contains Devtools"}, both...), true, st["V6+V7"].SuccessCoverage)
	if r := row(unknown...); r.Status != score.Fail || !strings.Contains(strings.Join(r.Detail, "\n"), "no state the fixture holds") {
		t.Fatalf("criteria no state matches: %+v", r)
	}
	if r := row(); r.Status != score.Fail {
		t.Fatalf("a recording with no phase: %+v", r)
	}
	if r := coverageRow(planted, "vc, model path", score.Recording{Coverage: &score.HuntCoverage{SuccessCoverage: st["base"].SuccessCoverage}}); r.Status != score.Fail {
		t.Fatalf("a recording that holds only its last phase's coverage cannot say what criteria it ran under: %+v", r)
	}
}

// A recording may not pass the row on the phases it has a hunt for alone: a phase with no hunt goal row, a recording with
// no coverage of its own, or fewer hunts than phases fails it, as "no coverage recorded" always did.
func TestCoverageRowFailsWhatItCannotCompare(t *testing.T) {
	root, err := repoRoot("")
	if err != nil {
		t.Fatal(err)
	}
	planted, err := score.LoadVCPlanted(newPaths(root).vcPlanted)
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"contains dev tools", "contains devtools"}
	cov := &score.HuntCoverage{SuccessCoverage: planted.CoverageStates["base"].SuccessCoverage}
	phase := func(name string) score.HuntPhase {
		return score.HuntPhase{Phase: name, Rev: 1, Sector: base, Coverage: cov}
	}
	runs := []score.RunLeads{{}, {}, {}}
	ok := score.Recording{HuntPhases: []score.HuntPhase{phase("a"), phase("b"), phase("c")}, Coverage: cov, Runs: runs}
	if r := coverageRow(planted, "vc", ok); r.Status != score.Pass {
		t.Fatalf("%+v", r)
	}
	cases := map[string]func(r score.Recording) score.Recording{
		"the last phase has no hunt goal row": func(r score.Recording) score.Recording {
			r.HuntPhases[2], r.Coverage = score.HuntPhase{Phase: "c", NoHunt: true}, nil
			return r
		},
		"a phase before the last has none": func(r score.Recording) score.Recording {
			r.HuntPhases[1] = score.HuntPhase{Phase: "b", NoHunt: true}
			return r
		},
		"the variants phase has none": func(r score.Recording) score.Recording {
			r.HuntPhases = append(r.HuntPhases, score.HuntPhase{Phase: "v", NoHunt: true})
			return r
		},
		"no coverage of its own": func(r score.Recording) score.Recording { r.Coverage = nil; return r },
		"a hunt phase missing":   func(r score.Recording) score.Recording { r.HuntPhases = r.HuntPhases[:2]; return r },
	}
	for name, mutate := range cases {
		r := coverageRow(planted, "vc", mutate(score.Recording{HuntPhases: slices.Clone(ok.HuntPhases), Coverage: cov, Runs: runs}))
		if r.Status != score.Fail {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// The plan's bound of 16 queries holds the planted path or the planted synonym beside the base, not both, so a model
// recording may confirm V6 alone: it is scored against the leads and the success coverage of that state, and neither
// the unconfirmed base's nor V7's.
func TestARecordingThatConfirmedOnlyV6IsScoredAgainstThatState(t *testing.T) {
	root, err := repoRoot("")
	if err != nil {
		t.Fatal(err)
	}
	planted, err := score.LoadVCPlanted(newPaths(root).vcPlanted)
	if err != nil {
		t.Fatal(err)
	}
	v6 := score.VariantEntry{Delta: json.RawMessage(`{"kind":"add_alternative","alternative":{"via":"founded"}}`), State: "confirmed", Run: 1}
	v7 := score.VariantEntry{Delta: json.RawMessage(`{"kind":"add_values","values":["Developer Tools"]}`), Run: 1}
	leads := func(ids []string) []score.Lead {
		var out []score.Lead
		for _, d := range ids {
			out = append(out, score.Lead{Domain: d})
		}
		return out
	}
	st := planted.CoverageStates
	phase := func(name, state string, cov float64) score.HuntPhase {
		return score.HuntPhase{Phase: name, Rev: st[state].Rev, Sector: st[state].Sector, Path: st[state].Path, Coverage: &score.HuntCoverage{SuccessCoverage: cov}}
	}
	rec := func(want []string, state string, cov float64) score.Recording {
		ps := []score.HuntPhase{phase("run1", "base", st["base"].SuccessCoverage), phase("confirmed", state, cov)}
		return score.Recording{Variants: []score.VariantEntry{v6, v7}, Leads: leads(want), HuntPhases: ps, Coverage: ps[1].Coverage, Runs: []score.RunLeads{{}, {}}}
	}
	rowOf := func(rows []score.Row, gate string) score.Row {
		for _, r := range rows {
			if strings.HasPrefix(r.Gate, gate) {
				return r
			}
		}
		t.Fatalf("no row %q in %+v", gate, rows)
		return score.Row{}
	}
	withV6 := planted.Expected("vc.sql", "V6")
	if got := planted.Expected("vc.sql"); len(withV6) != len(got)+1 {
		t.Fatalf("V6 adds one lead: %v against %v", withV6, got)
	}
	rows := vcLeadRows(planted, "vc.sql", "vc, model path", rec(withV6, "V6", st["V6"].SuccessCoverage), true)
	for _, gate := range []string{"VC leads = predicate", "VC X-plants and dismissals not raised", "VC success coverage = SQL"} {
		if r := rowOf(rows, gate); r.Status != score.Pass {
			t.Errorf("a recording in the state V6 only fails %q: %+v", gate, r)
		}
	}
	rows = vcLeadRows(planted, "vc.sql", "vc, model path", rec(planted.Expected("vc.sql", "V7"), "V6", st["V6"].SuccessCoverage), true)
	if r := rowOf(rows, "VC leads = predicate"); r.Status != score.Fail {
		t.Errorf("V7's leads in a V6-only recording: %+v", r)
	}
	rows = vcLeadRows(planted, "vc.sql", "vc, model path", rec(withV6, "V6", st["V7"].SuccessCoverage), true)
	if r := rowOf(rows, "VC success coverage = SQL"); r.Status != score.Fail {
		t.Errorf("V7's coverage number under V6's criteria: %+v", r)
	}
	rows = vcLeadRows(planted, "vc+7d.sql", "vc+7d, model path", rec(planted.Expected("vc+7d.sql", "V6"), "V6", st["V6"].SuccessCoverage), false)
	if r := rowOf(rows, "VC leads = predicate"); r.Status != score.Pass {
		t.Errorf("the week-on snapshot with V6 confirmed: %+v", r)
	}
}

// The recorder's reason a planted variant was not confirmed is in the hunter's row, whether proposed or not.
func TestRecordedHunterRowPrintsWhyAVariantWasNotConfirmed(t *testing.T) {
	var planted score.VCPlanted
	raw := `{"variants":{"V7":{"new_leads":[{"domain":"a.example","name":"A"}]},"V6":{"new_leads":[{"domain":"b.example","name":"B"}]},"X13":{"new_leads":[]}}}`
	if err := json.Unmarshal([]byte(raw), &planted); err != nil {
		t.Fatal(err)
	}
	v7 := score.VariantEntry{Delta: json.RawMessage(`{"kind":"add_values","values":["Developer Tools"]}`), NewDomains: []string{"sC-1"}, NewNames: []string{"A"}, Run: 1, State: "confirmed"}
	v6 := score.VariantEntry{Delta: json.RawMessage(`{"kind":"add_alternative","alternative":{"via":"founded"}}`), NewDomains: []string{"b.example"}, Run: 1}
	x13 := score.VariantEntry{Delta: json.RawMessage(`{"kind":"exclude_values","values":["crypto devtools"]}`), Run: 1}
	rec := score.Recording{Variants: []score.VariantEntry{v7, v6, x13}, Unconfirmed: score.Unconfirmed{"V6": score.RefusedForRoom}}
	r := hunterRecordedRow(planted, map[string]score.Recording{"vc.model": rec})
	if r.Status != score.Pass || !strings.Contains(r.Measured, "V6 proposed, 100% in the intent, not confirmed: refused_for_room") ||
		!slices.Contains(r.Detail, "V6 was not confirmed by the recorder: refused_for_room") || strings.Contains(r.Measured, "V7 proposed, 100% in the intent, not confirmed") {
		t.Fatalf("%+v", r)
	}
	rec.Variants = []score.VariantEntry{v7}
	rec.Unconfirmed = score.Unconfirmed{"V6": score.NotProposed}
	r = hunterRecordedRow(planted, map[string]score.Recording{"vc.model": rec})
	if r.Status != score.Fail || !strings.Contains(r.Measured, "V6 not proposed, not confirmed: not_proposed") {
		t.Fatalf("a variant not proposed stays a failure and says why: %+v", r)
	}
}

// The model path's Acme recording is written to testdata/acme-model, never over the no-AI one in testdata/acme.
func TestTheModelPathsAcmeIsRecordedBesideTheNoAIOne(t *testing.T) {
	dump := t.TempDir()
	for name, body := range map[string]string{
		"index.json":       `{"fixture":"acme","recordings":[{"name":"anchor","phases":["p"]}]}`,
		"p.goals.jsonl":    `{"id":"g","last_hunt":null,"variants_json":null}`,
		"p.measures.jsonl": ``,
		"p.findings.jsonl": ``,
		"p.runs.jsonl":     ``,
	} {
		if err := os.WriteFile(filepath.Join(dump, name), []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for ai, dir := range map[string]string{"none": "acme", "model": "acme-model"} {
		p := paths{testdata: t.TempDir()}
		if rc := recordCommand(p, dump, false, "", ai, ""); rc != 0 {
			t.Fatalf("%s: rc %d", ai, rc)
		}
		if _, err := os.Stat(filepath.Join(p.testdata, dir, "anchor.json")); err != nil {
			t.Errorf("--ai %s must write testdata/%s: %v", ai, dir, err)
		}
		other := map[string]string{"acme": "acme-model", "acme-model": "acme"}[dir]
		if _, err := os.Stat(filepath.Join(p.testdata, other)); err == nil {
			t.Errorf("--ai %s wrote testdata/%s too", ai, other)
		}
	}
}

// A verified decision whose rule and family code derived is in the swarm report, in the rows and in what `swarm --out`
// writes, with the rule, the explain reads and the family it replaced.
func TestTheReportNamesWhatCodeDerived(t *testing.T) {
	text := findings.Rendered{Template: "agent.count", Slots: map[string]findings.Slot{
		"n":    {V: findings.Num{D: decimal.NewFromInt(61)}, Unit: findings.UnitCount{Type: "Subscription"}},
		"what": {Unit: findings.UnitName{Kind: findings.NameRule, Name: "renewal_due"}}}}
	derived := &swarm.Derivation{Rule: "renewal_due", Reads: []findings.EvidenceID{"e4"}, From: model.FamilyOutlier, To: model.FamilyFlags}
	res := swarm.Result{Proposals: []swarm.Proposal{
		{Verdict: findings.Verified{Candidate: findings.Candidate{Body: findings.Decision{}, Proof: findings.Proof{Text: text}}}, Derived: derived},
		{Verdict: findings.Verified{Candidate: findings.Candidate{Body: findings.Decision{}, Proof: findings.Proof{Text: text}}}},
	}}
	w := newWorld(findings.Stamp{})
	rep := reportOf(res, w, openLedger(), findings.Forbidden{})
	if len(rep.Derived) != 1 || rep.Derived[0].Rule != "renewal_due" || rep.Derived[0].From != model.FamilyOutlier || rep.Derived[0].To != model.FamilyFlags {
		t.Fatalf("%+v", rep.Derived)
	}
	var row score.Row
	for _, r := range swarmRows("x", rep, res) {
		if strings.HasSuffix(r.Gate, "decisions whose rule and family code derived") {
			row = r
		}
	}
	if row.Measured != "1" || len(row.Detail) != 1 || !strings.Contains(row.Detail[0], "renewal_due") || !strings.Contains(row.Detail[0], "e4") || !strings.Contains(row.Detail[0], "was outlier") {
		t.Fatalf("%+v", row)
	}
	doc, _ := json.Marshal(rep.Derived)
	if !strings.Contains(string(doc), `"rule":"renewal_due"`) || !strings.Contains(string(doc), `"reads":["e4"]`) || !strings.Contains(string(doc), `"from":"outlier"`) {
		t.Fatalf("%s", doc)
	}
}
