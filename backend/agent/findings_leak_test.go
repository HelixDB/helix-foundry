package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/access"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// The Founder cells of the leak matrix (plan §14): whatever the family of a finding, a restricted member's thread
// holds the Slack channels of the load it was measured on (drew), so it stays hers only while they are shared with her;
// a member who reads everything, and a finding on a load with no audienced source, hold nothing; a load since gone
// holds every channel, as a thread never under-restricts.
func TestFounderThreadsHoldWhatFindingsDrewOn(t *testing.T) {
	general, leadership := access.ItemRef{ConnectorID: "conn-slack", Item: "C1"}, access.ItemRef{ConnectorID: "conn-slack", Item: "C2"}
	kinds := map[string]foundryv1.FoundryFindingKind{
		"insight":  foundryv1.FoundryFindingKind_FOUNDRY_FINDING_KIND_INSIGHT,
		"change":   foundryv1.FoundryFindingKind_FOUNDRY_FINDING_KIND_CHANGE,
		"decision": foundryv1.FoundryFindingKind_FOUNDRY_FINDING_KIND_DECISION,
		"lead":     foundryv1.FoundryFindingKind_FOUNDRY_FINDING_KIND_LEAD,
		"emerging": foundryv1.FoundryFindingKind_FOUNDRY_FINDING_KIND_EMERGING,
	}
	loads := map[string][]access.ItemRef{"load-general": {general}, "load-leadership": {leadership}, "load-both": {general, leadership}, "load-plain": nil, "load-gone": {general, leadership}}
	for kind, k := range kinds {
		for load, channels := range loads {
			for _, restricted := range []bool{true, false} {
				name := kind + " on " + load
				if !restricted {
					name += " read by a member of everything"
				}
				t.Run(name, func(t *testing.T) {
					get := call("toolu_1", toolGetFinding, `{"workspace_id":"ws1","ontology_id":"ont1","fingerprint":"`+leadPrint+`"}`)
					h := newHarness(t, get, say("Here it is."))
					slackWorkspace(h)
					h.db.holdings["load-plain"] = access.Holdings{}
					h.backend.grantee = restricted
					h.backend.findings = []*foundryv1.FoundryFinding{findingOn(leadPrint, load, k)}
					_, err := h.runner.Run(context.Background(), message("What did you find?"))
					require.NoError(t, err)
					granted := h.db.thread("thread1").Granted
					if !restricted || len(channels) == 0 {
						assert.True(t, granted == nil || len(granted.Items) == 0, "holds nothing")
						return
					}
					require.NotNil(t, granted)
					assert.Equal(t, channels, granted.Items)
				})
			}
		}
	}
}

// A finding the API says isn't there (a restricted member's admit refused it) draws on nothing.
func TestAFindingTheAPIRefusesDrawsOnNothing(t *testing.T) {
	h := newHarness(t, call("toolu_1", toolGetFinding, `{"workspace_id":"ws1","ontology_id":"ont1","fingerprint":"`+leadPrint+`"}`), say("Not found."))
	slackWorkspace(h)
	_, err := h.runner.Run(context.Background(), message("What did you find?"))
	require.NoError(t, err)
	assert.Empty(t, h.db.thread("thread1").Granted.Items)
}
