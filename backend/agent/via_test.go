package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A turn's calls are attributed to its automation's run, else its surface.
func TestATurnsViaIsItsRunElseItsSurface(t *testing.T) {
	run, empty := "run1", ""
	turn := func(surface model.FoundryAgentSurface, kind model.FoundryAgentTurnKind, runID *string) *model.FoundryAgentTurn {
		turn := message("Hi")
		turn.Surface, turn.Kind, turn.AutomationRunID = surface, kind, runID
		return turn
	}
	site, slack := model.FoundryAgentSurfaceSite, model.FoundryAgentSurfaceSlack
	for name, tc := range map[string]struct {
		turn *model.FoundryAgentTurn
		want Via
	}{
		"a message on the site":          {turn(site, model.FoundryAgentTurnMessage, nil), ViaFounder},
		"a message in Slack":             {turn(slack, model.FoundryAgentTurnMessage, nil), ViaSlack},
		"a Slack bot's":                  {botMessage("Hi"), ViaSlack},
		"answers in Slack":               {turn(slack, model.FoundryAgentTurnAnswers, nil), ViaSlack},
		"an action's result on the site": {turn(site, model.FoundryAgentTurnActionResult, nil), ViaFounder},
		"an automation's step":           {turn(site, model.FoundryAgentTurnAutomation, &run), ViaRun("run1")},
		"a step that names no run":       {turn(site, model.FoundryAgentTurnAutomation, nil), ViaFounder},
		"a step whose run is empty":      {turn(site, model.FoundryAgentTurnAutomation, &empty), ViaFounder},
		"another kind naming a run":      {turn(site, model.FoundryAgentTurnActionResult, &run), ViaFounder},
	} {
		assert.Equal(t, tc.want, TurnVia(tc.turn), name)
	}
	odd := message("Hi")
	odd.Surface = model.FoundryAgentSurface(7)
	assert.PanicsWithValue(t, "agent: no via for FoundryAgentSurface(7)", func() { TurnVia(odd) }, "a surface outside the closed set is a bug")
}

// What Founder runs for a caller is attributed as the caller's call came,
// else to Founder.
func TestACallersViaIsItsOwnElseFounder(t *testing.T) {
	for name, tc := range map[string]struct {
		caller *ports.Actor
		want   Via
	}{
		"no actor":              {nil, ViaFounder},
		"a direct call":         {&ports.Actor{Source: ports.SourceUser, UserID: "u1"}, ViaFounder},
		"Founder":               {&ports.Actor{Via: ports.ViaFounder}, ViaFounder},
		"a click in Slack":      {&ports.Actor{Via: ports.ViaSlack}, ViaSlack},
		"an automation's step":  {&ports.Actor{Via: ports.ViaAutomation, AutomationRunID: "run1"}, ViaRun("run1")},
		"a step naming no run":  {&ports.Actor{Via: ports.ViaAutomation}, ViaFounder},
		"a local install's MCP": {&ports.Actor{Via: ports.ViaMCP}, ViaFounder},
	} {
		ctx := context.Background()
		if tc.caller != nil {
			ctx = ports.WithActor(ctx, *tc.caller)
		}
		assert.Equal(t, tc.want, CallerVia(ctx), name)
	}
	assert.PanicsWithValue(t, "agent: no via for 9", func() { CallerVia(ports.WithActor(context.Background(), ports.Actor{Via: 9})) },
		"a via outside the closed set is a bug")
}

// Attribute sets the via and the run, and nothing else; a run is never
// named without its id.
func TestAViaAttributesAnActor(t *testing.T) {
	actor := ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: "cred1", WorkspaceID: "ws1", Via: ports.ViaMCP, AutomationRunID: "stale"}
	assert.Equal(t, ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: "cred1", WorkspaceID: "ws1", Via: ports.ViaSlack},
		ViaSlack.Attribute(actor), "a via replaces the actor's, and clears a run")
	assert.Equal(t, ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: "cred1", WorkspaceID: "ws1", Via: ports.ViaFounder},
		ViaFounder.Attribute(actor))
	assert.Equal(t, ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: "cred1", WorkspaceID: "ws1", Via: ports.ViaAutomation, AutomationRunID: "run1"},
		ViaRun("run1").Attribute(actor))
	assert.PanicsWithValue(t, "agent: an automation's step names its run", func() { ViaRun("") })
}
