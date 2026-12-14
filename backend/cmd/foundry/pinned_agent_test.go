package main

import (
	"cmp"
	"context"
	"os"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

// TestPinnedAgentContract asks the ontology agent serving at
// FOUNDRY_AGENT_CONTRACT_ADDR which contract it speaks, and wants
// FOUNDRY_AGENT_CONTRACT, else this checkout's (ontologyagent.ContractVersion).
// Without the address it is skipped. The Foundry image workflow runs it
// against a released agent image (.github/workflows/foundry-image.yml): before
// a foundry release, the agent local/compose.yaml will pin beside it, wanting
// this checkout's contract; on a change to local/compose.yaml, its pinned
// agent, wanting the contract its pinned foundry was built with. foundry
// refuses every draft, load and question of an agent of another contract, so
// a compose file that pairs the two wrongly ships an install that can't work.
func TestPinnedAgentContract(t *testing.T) {
	addr := os.Getenv("FOUNDRY_AGENT_CONTRACT_ADDR")
	if addr == "" {
		t.Skip("FOUNDRY_AGENT_CONTRACT_ADDR names no agent to ask")
	}
	want := cmp.Or(os.Getenv("FOUNDRY_AGENT_CONTRACT"), ontologyagent.ContractVersion)
	client, err := ontologyagent.Dial(addr)
	if err != nil {
		t.Fatalf("dial the agent at %s: %v", addr, err)
	}
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	info, err := client.Info(ctx)
	if err != nil {
		t.Fatalf("ask the agent at %s for its contract: %v", addr, err)
	}
	if got := info.GetContractVersion(); got != want {
		t.Fatalf("the agent (build %s) speaks contract %s, not %s", info.GetBuild(), got, want)
	}
}
