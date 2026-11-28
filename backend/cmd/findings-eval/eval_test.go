package main

import (
	"context"
	"path/filepath"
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
