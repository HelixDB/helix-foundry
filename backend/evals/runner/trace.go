package runner

import (
	"bytes"
	"encoding/json"
	"strconv"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
)

// Turn is one turn of a trace, as the hillclimb report reads it. A call's
// first turn also carries the call whole (Call): its canonical request and
// every chunk it streamed.
type Turn struct {
	Role     string `json:"role"`
	Content  string `json:"content"`
	Name     string `json:"name,omitempty"`
	Thinking string `json:"thinking,omitempty"`
	Call     *Call  `json:"call,omitempty"`
}

// traceOf is a case's calls as turns, then what its Run read (or why it
// failed). A call that goes on from the last (its messages start with the
// last's and its answer) shows only what it adds.
func traceOf(calls []Call, output json.RawMessage, failure string) []Turn {
	turns := []Turn{}
	var prevSystem string
	var prev []llm.Message
	for i := range calls {
		c := &calls[i]
		msgs := c.request.Messages
		fresh := i == 0 || c.request.System != prevSystem || !prefix(prev, msgs)
		start := len(turns)
		if fresh {
			turns = append(turns, Turn{Role: "system", Content: c.request.System, Name: callName(i)})
		} else {
			msgs = msgs[len(prev):]
		}
		names := toolNames(c.request.Messages)
		for _, m := range msgs {
			turns = append(turns, blockTurns(m.Role, m.Content, names)...)
		}
		turns = append(turns, blockTurns(llm.Assistant, c.blocks, names)...)
		if c.Error != "" {
			turns = append(turns, Turn{Role: "system", Name: "call_error", Content: c.Error})
		}
		if len(turns) == start {
			turns = append(turns, Turn{Role: "system", Name: callName(i)})
		}
		turns[start].Call = c
		prevSystem = c.request.System
		prev = append(append([]llm.Message(nil), c.request.Messages...), llm.Message{Role: llm.Assistant, Content: c.blocks})
	}
	if output != nil {
		turns = append(turns, Turn{Role: "system", Name: "eval_output", Content: pretty(output)})
	}
	if failure != "" {
		turns = append(turns, Turn{Role: "system", Name: "harness_error", Content: failure})
	}
	return turns
}

func callName(i int) string { return "call " + strconv.Itoa(i+1) }

// prefix reports whether msgs starts with prev.
func prefix(prev, msgs []llm.Message) bool {
	if len(prev) > len(msgs) {
		return false
	}
	for i := range prev {
		if prev[i].Role != msgs[i].Role {
			return false
		}
		a, errA := llm.MarshalBlocks(prev[i].Content)
		b, errB := llm.MarshalBlocks(msgs[i].Content)
		if errA != nil || errB != nil || !bytes.Equal(a, b) {
			return false
		}
	}
	return true
}

func toolNames(msgs []llm.Message) map[string]string {
	out := map[string]string{}
	for _, m := range msgs {
		for _, b := range m.Content {
			if u, ok := b.(llm.ToolUse); ok {
				out[u.ID] = u.Name
			}
		}
	}
	return out
}

// blockTurns are a message's blocks as turns: reasoning rides on the turn
// after it.
func blockTurns(role llm.Role, blocks []llm.Block, names map[string]string) []Turn {
	var out []Turn
	var thinking string
	add := func(t Turn) {
		t.Thinking, thinking = thinking, ""
		out = append(out, t)
	}
	for _, b := range blocks {
		switch b := b.(type) {
		case llm.Text:
			add(Turn{Role: string(role), Content: b.Text})
		case llm.ToolUse:
			names[b.ID] = b.Name
			add(Turn{Role: "tool_call", Name: b.Name, Content: pretty(b.Input)})
		case llm.ToolResult:
			add(Turn{Role: "tool_result", Name: names[b.ToolUseID], Content: b.Content})
		case llm.Reasoning:
			switch {
			case b.Text != "":
				thinking += b.Text
			case b.Redacted != "":
				thinking += "[redacted reasoning]"
			}
		}
	}
	if thinking != "" {
		add(Turn{Role: string(role)})
	}
	return out
}

// pretty indents raw JSON, or gives it back as it is when it doesn't read.
func pretty(raw json.RawMessage) string {
	var b bytes.Buffer
	if json.Indent(&b, raw, "", "  ") != nil {
		return string(raw)
	}
	return b.String()
}
