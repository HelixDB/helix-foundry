package agent

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/integration"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// compact is for an outside agent that polls a generation: its answer has
// empty tables, files and sets whatever the generation drafts from, which
// Founder, who reads a draft's sources from this tool, would take for a
// draft from none. So Founder is never offered it, on the worker's model or
// a helper's CLI, and a call that sends it anyway is answered whole.
func TestFounderIsNeverOfferedACompactGeneration(t *testing.T) {
	// The MCP's own tool has it, in and out: what this test keeps from Founder.
	input, err := jsonschema.For[integration.GetFoundryGenerationInput](nil)
	require.NoError(t, err)
	require.Contains(t, input.Properties, compactField)
	output, err := jsonschema.For[integration.GetFoundryGenerationOutput](nil)
	require.NoError(t, err)
	require.Contains(t, output.Properties, compactField)

	generation := &foundryv1.OntologyGeneration{Id: "gen1", Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_RUNNING,
		Goal: "Understand our customers.", Tables: []*foundryv1.OntologyGenerationTable{{ConnectorId: "conn1", Table: "customers"}}}
	const polled = `{"workspace_id":"ws1","ontology_id":"ont1","generation_id":"gen1","compact":true}`
	properties := func(t *testing.T, schema any) map[string]any {
		t.Helper()
		raw, err := json.Marshal(schema)
		require.NoError(t, err)
		var read struct {
			Properties map[string]any `json:"properties"`
		}
		require.NoError(t, json.Unmarshal(raw, &read))
		return read.Properties
	}

	t.Run("the worker's model", func(t *testing.T) {
		h := newHarness(t, call("toolu_1", toolGetGeneration, polled), say("It is still drafting."))
		h.backend.generation = generation
		_, err := h.runner.Run(context.Background(), message("How is the draft?"))
		require.NoError(t, err)
		tools := h.model.requests[0].Tools
		i := slices.IndexFunc(tools, func(tool llm.Tool) bool { return tool.Name == toolGetGeneration })
		require.GreaterOrEqual(t, i, 0)
		offered := properties(t, tools[i].InputSchema)
		assert.NotContains(t, offered, compactField)
		assert.Contains(t, offered, "wait", "the rest of the tool is as outside agents see it")
		assert.Contains(t, offered, "generation_id")
		assert.NotContains(t, tools[i].Description, compactField)

		result := lastResult(t, h)
		assert.False(t, result.IsError, result.Content)
		assert.Contains(t, result.Content, "Understand our customers.")
		assert.Contains(t, result.Content, `"table":"customers"`)
		assert.NotContains(t, result.Content, `"compact"`)
	})
	t.Run("a helper's CLI", func(t *testing.T) {
		hosts, db, h := newHosts(t)
		h.backend.generation = generation
		turn := message("How is the draft?")
		db.turns = []*model.FoundryAgentTurn{turn}
		client := connectHost(t, hosts, turn, func(context.Context, bool) error { return nil })
		listed, err := client.ListTools(context.Background(), nil)
		require.NoError(t, err)
		i := slices.IndexFunc(listed.Tools, func(tool *mcp.Tool) bool { return tool.Name == toolGetGeneration })
		require.GreaterOrEqual(t, i, 0)
		assert.NotContains(t, properties(t, listed.Tools[i].InputSchema), compactField)
		assert.Contains(t, properties(t, listed.Tools[i].InputSchema), "wait")
		assert.NotContains(t, properties(t, listed.Tools[i].OutputSchema), compactField)
		assert.Contains(t, properties(t, listed.Tools[i].OutputSchema), "generation")
		assert.NotContains(t, listed.Tools[i].Description, compactField)

		result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: toolGetGeneration, Arguments: json.RawMessage(polled)})
		require.NoError(t, err)
		require.False(t, result.IsError, "%v", result.Content)
		raw, err := json.Marshal(result.StructuredContent)
		require.NoError(t, err)
		assert.Contains(t, string(raw), "Understand our customers.")
		assert.Contains(t, string(raw), `"table":"customers"`)
		assert.NotContains(t, string(raw), `"compact"`)
	})
}
