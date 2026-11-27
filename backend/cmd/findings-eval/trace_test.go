package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
)

func TestTracedModelWritesWhatItWasShownAndWrote(t *testing.T) {
	var out bytes.Buffer
	var mu sync.Mutex
	m := &scripted{steps: []step{turn(10, 5, use("query", `{"items":[]}`)), turn(10, 5)}}
	b := traceBinding(m.binding(), "ask", &out, &mu)
	first := llm.Request{System: "sys", Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: "go"}}}}}
	for range b.Model.Stream(context.Background(), first) {
	}
	second := first
	second.Messages = append(second.Messages,
		llm.Message{Role: llm.Assistant, Content: []llm.Block{llm.ToolUse{ID: "t1", Name: "query"}}},
		llm.Message{Role: llm.User, Content: []llm.Block{llm.ToolResult{ToolUseID: "t1", Content: `{"error":"nope"}`, IsError: true}}})
	for range b.Model.Stream(context.Background(), second) {
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 2)
	var l1, l2 struct {
		Model  string
		System string
		Shown  []struct {
			Error   bool
			Content string
		}
		Wrote []map[string]any
	}
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &l1))
	require.NoError(t, json.Unmarshal([]byte(lines[1]), &l2))
	assert.Equal(t, "ask", l1.Model)
	assert.Equal(t, "sys", l1.System, "the first call records the instructions")
	assert.Equal(t, "query", l1.Wrote[0]["tool"])
	assert.Equal(t, "tool_use", l1.Wrote[len(l1.Wrote)-1]["stop"])
	require.Len(t, l2.Shown, 1)
	assert.True(t, l2.Shown[0].Error)
	assert.Equal(t, `{"error":"nope"}`, l2.Shown[0].Content)
	assert.Empty(t, l2.System, "later calls record only what is new")
}
