package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

// agentCheckWait is how long the start's contract check waits for an agent
// that is still starting.
const agentCheckWait = 2 * time.Minute

// checkAgentContract reads the contract the agent at addr speaks and logs
// whether it is this build's (ontologyagent.ContractVersion), once, so an
// install running a foundry and an ontology agent of different releases says
// so at start rather than at its first draft, load or question, which the
// workers refuse. It never stops the install: what needs no agent still
// works. It returns once it has logged, or when ctx ends.
func checkAgentContract(ctx context.Context, addr string, logger *slog.Logger) {
	client, err := ontologyagent.Dial(addr)
	if err != nil {
		logger.Warn("ontology agent: can't check its contract", "addr", addr, "err", err)
		return
	}
	defer func() { _ = client.Close() }()
	infoCtx, cancel := context.WithTimeout(ctx, agentCheckWait)
	defer cancel()
	info, err := client.Info(infoCtx)
	switch {
	case ctx.Err() != nil:
	case err != nil:
		logger.Warn("ontology agent: not answering, so its contract is unchecked", "addr", addr, "waited", agentCheckWait, "err", err)
	case info.GetContractVersion() != ontologyagent.ContractVersion:
		logger.Error("ontology agent: speaks another contract, so every draft, load and question will fail; run foundry and ontology-agent images of one release",
			"agent_contract", info.GetContractVersion(), "foundry_contract", ontologyagent.ContractVersion, "agent_build", info.GetBuild())
	default:
		logger.Info("ontology agent: contract matches", "contract", ontologyagent.ContractVersion)
	}
}
