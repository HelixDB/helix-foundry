package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
)

// lastSaid is the turn's last text event, and its Finished.
func lastSaid(t *testing.T, h *harness) (said string, end Finished) {
	t.Helper()
	for _, raw := range h.db.events {
		var e struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		require.NoError(t, json.Unmarshal(raw, &e))
		switch e.Type {
		case "text":
			said = e.Text
		case "finished":
			require.NoError(t, json.Unmarshal(raw, &end))
		}
	}
	return said, end
}

// A reply its model declined is part of one: nothing of it is kept, run or
// shown, and the turn's last word is Foundry's own.
func TestARefusedReplyIsDiscarded(t *testing.T) {
	list := `{"workspace_id":"ws1"}`
	for name, partial := range map[string][]llm.Chunk{
		"nothing yet":  nil,
		"its thinking": {llm.Reasoning{Writer: "w", Signature: "sig", Text: "This part of the response was interrupted before it finished."}},
		"words":        {llm.TextDelta{Text: "I'll now"}, llm.Text{Text: "I'll now"}},
		"a call":       {llm.ToolUse{ID: "half", Name: "helix_foundry_list_ontologies", Input: json.RawMessage(list)}},
		"all of them": {llm.Reasoning{Writer: "w", Signature: "sig", Text: "hm"}, llm.Text{Text: "I'll now"},
			llm.ToolUse{ID: "half", Name: "helix_foundry_list_ontologies", Input: json.RawMessage(`{}`)}},
	} {
		t.Run(name, func(t *testing.T) {
			refused := append(partial, llm.Usage{In: 100, Out: 10}, llm.Stop{Reason: llm.StopRefusal, Refusal: llm.RefusalReasoningExtraction})
			h := newHarness(t, call("t1", "helix_foundry_list_ontologies", list), refused)
			turn := message("Go")
			a, err := h.runner.Run(context.Background(), turn)
			require.NoError(t, err)
			assert.Equal(t, StopRefused, a.Stop)
			assert.Equal(t, llm.RefusalReasoningExtraction, a.Refusal)
			said, end := lastSaid(t, h)
			assert.Equal(t, Declined, said)
			assert.Equal(t, StopRefused, end.Reason)
			assert.Equal(t, 1, h.backend.listed, "the call it was writing never ran")
			assert.Len(t, h.model.requests, 2, "nor is the model asked again")

			// The thread holds the word alone, so no later turn sends the rest.
			all, err := entries(h.db.messages)
			require.NoError(t, err)
			assert.Equal(t, []llm.Block{llm.Text{Text: Declined}}, all[len(all)-1].msg.Content)
			for _, raw := range h.db.events {
				assert.NotContains(t, string(raw), string(llm.RefusalReasoningExtraction), "the category is the log's")
				assert.NotContains(t, string(raw), "half")
			}

			// An attempt that finds the word ends as this one did.
			h.db.events = nil
			turn.Attempts++
			a, err = h.runner.Run(context.Background(), turn)
			require.NoError(t, err)
			assert.Equal(t, StopRefused, a.Stop)
			assert.Len(t, h.model.requests, 2)
		})
	}
}
