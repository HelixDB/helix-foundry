package evals

import (
	"context"
	"strings"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
)

// Answer is one call's whole answer: the blocks the model wrote, in order
// (Text, ToolUse, Reasoning; never the deltas), what it used, and why it
// stopped.
type Answer struct {
	Blocks []llm.Block
	Usage  llm.Usage
	Stop   llm.StopReason
}

// Collect makes one call and reads its answer whole, for an eval whose
// production code builds a Request rather than calling the model itself.
func Collect(ctx context.Context, m llm.Model, r llm.Request) (Answer, error) {
	var a Answer
	for c, err := range m.Stream(ctx, r) {
		if err != nil {
			return a, err
		}
		switch c := c.(type) {
		case llm.Text:
			a.Blocks = append(a.Blocks, c)
		case llm.ToolUse:
			a.Blocks = append(a.Blocks, c)
		case llm.Reasoning:
			a.Blocks = append(a.Blocks, c)
		case llm.Usage:
			a.Usage.In += c.In
			a.Usage.Out += c.Out
			a.Usage.CacheRead += c.CacheRead
			a.Usage.CacheWrite += c.CacheWrite
		case llm.Stop:
			a.Stop = c.Reason
		}
	}
	return a, nil
}

// Text is the answer's text blocks, joined.
func (a Answer) Text() string {
	var b strings.Builder
	for _, x := range a.Blocks {
		if t, ok := x.(llm.Text); ok {
			b.WriteString(t.Text)
		}
	}
	return b.String()
}

// ToolUses are the answer's tool calls, in order.
func (a Answer) ToolUses() []llm.ToolUse {
	var out []llm.ToolUse
	for _, x := range a.Blocks {
		if u, ok := x.(llm.ToolUse); ok {
			out = append(out, u)
		}
	}
	return out
}

// Message is the answer as the next request's assistant message.
func (a Answer) Message() llm.Message { return llm.Message{Role: llm.Assistant, Content: a.Blocks} }
