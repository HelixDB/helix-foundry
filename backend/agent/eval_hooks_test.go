package agent

import (
	"context"
	"encoding/json"
	"io/fs"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// EvalFirstRequest is Runner.Run's first request, byte for byte, for every
// shape a page context takes and both reaches a person's turn has: the
// system prompt, the tools in their order, the opening message and the room.
// The worker reads the page from the workspace (memStore), the hook from
// EvalPage, so each case names the same things both ways.
func TestEvalFirstRequestIsTheWorkersFirstRequest(t *testing.T) {
	pages := map[string]struct {
		context string
		page    *EvalPage
		// shown is the page_context the model reads; "" is none.
		shown string
	}{
		"no page":    {},
		"empty page": {context: `{}`, page: &EvalPage{}},
		"ontology":   {context: `{"ontology_id":"ont1"}`, page: &EvalPage{OntologyID: ontology, OntologyName: "Sales graph"}, shown: `{"ontology_id":"ont1","ontology_name":"Sales graph"}`},
		"ontology and load": {context: `{"ontology_id":"ont1","load_id":"load9"}`, page: &EvalPage{OntologyID: ontology, OntologyName: "Sales graph", LoadID: "load9"},
			shown: `{"ontology_id":"ont1","ontology_name":"Sales graph","load_id":"load9"}`},
		"a load without its ontology": {context: `{"load_id":"load9"}`, page: &EvalPage{LoadID: "load9"}},
		"dashboard": {context: `{"dashboard_id":"dash1"}`, page: &EvalPage{DashboardID: "dash1", DashboardName: "Revenue"},
			shown: `{"dashboard_id":"dash1","dashboard_name":"Revenue"}`},
		"new agent":    {context: `{"new_automation":true}`, page: &EvalPage{CreatingAutomation: true}, shown: `{"creating_workflow":true}`},
		"time zone":    {context: `{"time_zone":"Europe/London"}`, page: &EvalPage{TimeZone: "Europe/London"}, shown: `{"time_zone":"Europe/London"}`},
		"unknown zone": {context: `{"time_zone":"Mars/Olympus"}`, page: &EvalPage{TimeZone: "Mars/Olympus"}},
		"unknown zone, ontology kept": {context: `{"ontology_id":"ont1","time_zone":"Mars/Olympus"}`,
			page: &EvalPage{OntologyID: ontology, OntologyName: "Sales graph", TimeZone: "Mars/Olympus"}, shown: `{"ontology_id":"ont1","ontology_name":"Sales graph"}`},
		"everything": {context: `{"ontology_id":"ont1","load_id":"load9","dashboard_id":"dash1","new_automation":true,"time_zone":"America/New_York"}`,
			page: &EvalPage{OntologyID: ontology, OntologyName: "Sales graph", LoadID: "load9", DashboardID: "dash1", DashboardName: "Revenue",
				CreatingAutomation: true, TimeZone: "America/New_York"},
			shown: `{"ontology_id":"ont1","ontology_name":"Sales graph","load_id":"load9","dashboard_id":"dash1","dashboard_name":"Revenue","creating_workflow":true,"time_zone":"America/New_York"}`},
	}
	const text = "How many invoices are overdue?"
	for _, reach := range []Reach{ReachWorkspace, ReachGrants} {
		for name, c := range pages {
			h := newHarness(t, say("Twelve."))
			h.backend.grantee = reach == ReachGrants
			h.db.dashboards = []*model.FoundryDashboard{{ID: "dash1", WorkspaceID: ws, Name: "Revenue", Share: &model.FoundryDashboardShare{}}}
			turn := message(text)
			turn.Surface = model.FoundryAgentSurfaceSite
			if c.context != "" {
				turn.PageContext = json.RawMessage(c.context)
			}
			_, err := h.runner.Run(context.Background(), turn)
			require.NoError(t, err, name)
			require.NotEmpty(t, h.model.requests, name)
			worker := h.model.requests[0]

			session, err := h.host.Session(context.Background(), ports.Actor{Source: ports.SourceUser, UserID: user, WorkspaceID: ws}, nil)
			require.NoError(t, err)
			hook, err := EvalFirstRequest(session, reach, ws, c.page, text, PickOf(turn).Effort.MaxOutput())
			require.NoError(t, err, name)
			assert.Equal(t, worker, hook, "%v, %s", reach, name)

			opening := text
			if c.shown != "" {
				opening = "<page_context>" + c.shown + "</page_context>\n\n" + text
			}
			assert.Equal(t, []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: opening}}}}, hook.Messages, "%v, %s", reach, name)
			if reach == ReachGrants {
				assert.Contains(t, hook.System, granteePrompt, name)
			}
		}
	}
}

// EvalHooks holds this file, as the eval's harness hash reads it.
func TestEvalHooksIsThisFile(t *testing.T) {
	embedded, err := fs.ReadFile(EvalHooks, "eval_hooks.go")
	require.NoError(t, err)
	assert.Contains(t, string(embedded), "func EvalFirstRequest(")
}
