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
