package main

import (
	"context"
	"encoding/json"
	"io"
	"iter"
	"sync"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
)

// traced is an llm.Model that writes every call to w as one JSON line: the tool results the model was just shown (the
// last message of the request) and what it wrote back, with its stop reason. It changes nothing a call sees or does.
type traced struct {
	llm.Model
	mu    *sync.Mutex
	w     io.Writer
	label string
}

func (t traced) Stream(ctx context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	line := map[string]any{"model": t.label, "messages": len(r.Messages)}
	if last := r.Messages[len(r.Messages)-1]; len(r.Messages) > 1 {
		var shown []map[string]any
		for _, b := range last.Content {
			if tr, ok := b.(llm.ToolResult); ok {
				shown = append(shown, map[string]any{"id": tr.ToolUseID, "error": tr.IsError, "content": tr.Content})
			}
		}
		line["shown"] = shown
	} else {
		line["system"], line["tools"] = r.System, r.Tools
	}
	return func(yield func(llm.Chunk, error) bool) {
		var wrote []map[string]any
		defer func() {
			line["wrote"] = wrote
			b, _ := json.Marshal(line)
			t.mu.Lock()
			defer t.mu.Unlock()
			_, _ = t.w.Write(append(b, '\n'))
		}()
		for c, err := range t.Model.Stream(ctx, r) {
			switch c := c.(type) {
			case llm.Text:
				wrote = append(wrote, map[string]any{"text": c.Text})
			case llm.ToolUse:
				wrote = append(wrote, map[string]any{"tool": c.Name, "id": c.ID, "input": c.Input})
			case llm.Usage:
				wrote = append(wrote, map[string]any{"usage": c})
			case llm.Stop:
				wrote = append(wrote, map[string]any{"stop": c.Reason})
			}
			if err != nil {
				wrote = append(wrote, map[string]any{"error": err.Error()})
			}
			if !yield(c, err) {
				return
			}
		}
	}
}

// traceBinding is b with its model traced into w.
func traceBinding(b llm.Binding, label string, w io.Writer, mu *sync.Mutex) llm.Binding {
	b.Model = traced{Model: b.Model, mu: mu, w: w, label: label}
	return b
}
