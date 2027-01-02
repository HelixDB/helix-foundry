package agent

import (
	"context"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Via is how the calls of a session Founder opens reach Foundry. The audit
// log shows it, and it keeps those calls from what is the person's alone on
// Foundry's site, such as sending their email. It is ViaFounder, ViaSlack or ViaRun's, so a step of an
// automation's run always names its run.
type Via struct {
	via   ports.Via
	runID string
}

var (
	// ViaFounder is a Founder turn on the site, or a click on its card there.
	ViaFounder = Via{via: ports.ViaFounder}
	// ViaSlack is a Founder turn in Slack, or a click on its card there.
	ViaSlack = Via{via: ports.ViaSlack}
)

// ViaRun is a step of the automation run runID, which it panics without.
func ViaRun(runID string) Via {
	if runID == "" {
		panic("agent: an automation's step names its run")
	}
	return Via{via: ports.ViaAutomation, runID: runID}
}

// TurnVia is how turn's calls reach Foundry: an automation's step's, as a
// step of its run; a Slack thread's, through Slack; any other's, through
// Founder.
func TurnVia(turn *model.FoundryAgentTurn) Via {
	if turn.Kind == model.FoundryAgentTurnAutomation && turn.AutomationRunID != nil && *turn.AutomationRunID != "" {
		return ViaRun(*turn.AutomationRunID)
	}
	switch turn.Surface {
	case model.FoundryAgentSurfaceSite:
		return ViaFounder
	case model.FoundryAgentSurfaceSlack:
		return ViaSlack
	}
	panic(fmt.Sprintf("agent: no via for %v", turn.Surface))
}

// CallerVia is how what Founder runs for the call ctx carries reaches
// Foundry: as the caller's own call came, through Slack or as an automation
// run's step, else through Founder (a click on the site, or a caller that
// names no via).
func CallerVia(ctx context.Context) Via {
	caller, _ := ports.ActorFrom(ctx)
	switch caller.Via {
	case ports.ViaSlack:
		return ViaSlack
	case ports.ViaAutomation:
		if caller.AutomationRunID == "" {
			return ViaFounder
		}
		return ViaRun(caller.AutomationRunID)
	case ports.ViaUnspecified, ports.ViaFounder, ports.ViaMCP:
		return ViaFounder
	}
	panic(fmt.Sprintf("agent: no via for %v", caller.Via))
}

// Attribute is actor, its calls attributed to v.
func (v Via) Attribute(actor ports.Actor) ports.Actor {
	actor.Via, actor.AutomationRunID = v.via, v.runID
	return actor
}
