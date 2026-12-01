package main

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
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
