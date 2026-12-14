package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/helixdb/helix-foundry/backend/ai"
	foundryconfig "github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

// probeTail is how long the start's test of the AI default may outlast its
// probe's wall-time cap, for the agent to end its checks and answer.
const probeTail = time.Minute

// testAIDefault says what became of the install's configured AI default
// (foundry.ai.default, its .env's FOUNDRY_AI_PROVIDER) as it starts, in the
// background: one that can't be used is none, which it logs with why (the
// owner reads the same in Settings › AI models), as it logs an extra beside
// it that can't be (foundry.ai.extra), which it runs without; one that can is tested
// once (ai.Deployment.TestDefault), and its runs then send each task's
// reasoning knob and output bound as the test found them. A failed test is
// logged with what the provider said, and the default still runs, so a
// provider down at start doesn't take it away. It returns once it has
// logged, or when ctx ends.
func testAIDefault(ctx context.Context, fcfg *foundryconfig.Config, logger *slog.Logger) {
	d, err := ai.NewDeployment(fcfg)
	switch {
	case err != nil:
		return
	case d.Problem != "":
		logger.Error("ai default: can't be used, so model work waits for a provider chosen in Settings > AI models", "why", d.Problem)
		return
	case d.Default == nil:
		return
	case len(d.Default.Dropped) > 0:
		logger.Error("ai default: an extra beside it can't be used, so Founder doesn't offer its models; the default still runs", "why", d.Default.DroppedText())
	}
	if d.Tested == nil {
		return
	}
	logger = logger.With("provider", d.Default.Settings.Provider.Kind())
	addr := fcfg.Foundry.Ontology.Agent.Addr
	client, err := ontologyagent.Dial(addr)
	if err != nil {
		logger.Warn("ai default: can't reach the ontology agent to test it; it runs untested", "addr", addr, "err", err)
		return
	}
	defer func() { _ = client.Close() }()
	infoCtx, cancel := context.WithTimeout(ctx, agentCheckWait)
	info, err := client.Info(infoCtx)
	cancel()
	switch {
	case ctx.Err() != nil:
		return
	case err != nil || info.GetContractVersion() != ontologyagent.ContractVersion:
		logger.Warn("ai default: the ontology agent isn't answering, or speaks another contract; the default runs untested", "addr", addr, "err", err)
		return
	}
	timeout := fcfg.Foundry.AI.Probe.Timeout
	probeCtx, cancel := context.WithTimeout(ctx, timeout+probeTail)
	defer cancel()
	result, err := d.TestDefault(probeCtx, client, timeout)
	switch f := result.Failed(); {
	case ctx.Err() != nil:
	case err != nil:
		logger.Warn("ai default: its test couldn't run; it runs untested", "err", err)
	case f != nil:
		logger.Error("ai default: failed its test; it still runs, and its tasks may fail as the test did",
			"task", f.Role, "failure", f.Failure, "detail", f.Detail, "provider_said", f.ProviderMessage)
	default:
		logger.Info("ai default: passed its test")
	}
}
