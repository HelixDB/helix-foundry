package tape

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
)

// Chunk is one llm.Chunk as a tape and a trace store it: lossless, so
// Decode gives back exactly the chunk Encode was given (a tool call's input
// byte for byte, as a string).
type Chunk struct {
	Type       string         `json:"type"`
	Text       string         `json:"text,omitempty"`
	ID         string         `json:"id,omitempty"`
	Name       string         `json:"name,omitempty"`
	Input      *string        `json:"input,omitempty"`
	Writer     string         `json:"writer,omitempty"`
	Signature  string         `json:"signature,omitempty"`
	Redacted   string         `json:"redacted,omitempty"`
	In         int64          `json:"in,omitempty"`
	Out        int64          `json:"out,omitempty"`
	CacheRead  int64          `json:"cache_read,omitempty"`
	CacheWrite int64          `json:"cache_write,omitempty"`
	Reason     llm.StopReason `json:"reason,omitempty"`
}

// The chunk types, as Chunk.Type names them.
const (
	typeText      = "text"
	typeTextDelta = "text_delta"
	typeToolUse   = "tool_use"
	typeReasoning = "reasoning"
	typeUsage     = "usage"
	typeStop      = "stop"
)

// Encode is c as a Chunk; an llm.Chunk this package doesn't know is an
// error, so nothing is taped that couldn't be replayed.
func Encode(c llm.Chunk) (Chunk, error) {
	switch c := c.(type) {
	case llm.Text:
		return Chunk{Type: typeText, Text: c.Text}, nil
	case llm.TextDelta:
		return Chunk{Type: typeTextDelta, Text: c.Text}, nil
	case llm.ToolUse:
		out := Chunk{Type: typeToolUse, ID: c.ID, Name: c.Name}
		if c.Input != nil {
			s := string(c.Input)
			out.Input = &s
		}
		return out, nil
	case llm.Reasoning:
		return Chunk{Type: typeReasoning, Writer: c.Writer, Signature: c.Signature, Text: c.Text, Redacted: c.Redacted}, nil
	case llm.Usage:
		return Chunk{Type: typeUsage, In: c.In, Out: c.Out, CacheRead: c.CacheRead, CacheWrite: c.CacheWrite}, nil
	case llm.Stop:
		return Chunk{Type: typeStop, Reason: c.Reason}, nil
	default:
		return Chunk{}, fmt.Errorf("tape: unknown chunk %T", c)
	}
}

// Decode is the llm.Chunk c holds.
func (c Chunk) Decode() (llm.Chunk, error) {
	switch c.Type {
	case typeText:
		return llm.Text{Text: c.Text}, nil
	case typeTextDelta:
		return llm.TextDelta{Text: c.Text}, nil
	case typeToolUse:
		u := llm.ToolUse{ID: c.ID, Name: c.Name}
		if c.Input != nil {
			u.Input = json.RawMessage(*c.Input)
		}
		return u, nil
	case typeReasoning:
		return llm.Reasoning{Writer: c.Writer, Signature: c.Signature, Text: c.Text, Redacted: c.Redacted}, nil
	case typeUsage:
		return llm.Usage{In: c.In, Out: c.Out, CacheRead: c.CacheRead, CacheWrite: c.CacheWrite}, nil
	case typeStop:
		return llm.Stop{Reason: c.Reason}, nil
	default:
		return nil, fmt.Errorf("tape: unknown chunk type %q", c.Type)
	}
}

// Canonical is r as canonical JSON: fixed field order, every JSON value r
// carries (a tool's schema, a call's input) re-encoded with sorted keys and
// no insignificant space, so two requests that mean the same encode the
// same. A value that isn't JSON is an error.
func Canonical(r llm.Request) (json.RawMessage, error) {
	type block struct {
		Type      string          `json:"type"`
		Text      string          `json:"text,omitempty"`
		ID        string          `json:"id,omitempty"`
		Name      string          `json:"name,omitempty"`
		Input     json.RawMessage `json:"input,omitempty"`
		ToolUseID string          `json:"tool_use_id,omitempty"`
		Content   string          `json:"content,omitempty"`
		IsError   bool            `json:"is_error,omitempty"`
		Writer    string          `json:"writer,omitempty"`
		Signature string          `json:"signature,omitempty"`
		Redacted  string          `json:"redacted,omitempty"`
	}
	type message struct {
		Role    llm.Role `json:"role"`
		Content []block  `json:"content"`
	}
	type tool struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"input_schema,omitempty"`
	}
	out := struct {
		System    string    `json:"system"`
		Messages  []message `json:"messages"`
		Tools     []tool    `json:"tools"`
		MaxOutput int       `json:"max_output"`
	}{System: r.System, Messages: []message{}, Tools: []tool{}, MaxOutput: r.MaxOutput}
	for _, m := range r.Messages {
		cm := message{Role: m.Role, Content: []block{}}
		for _, b := range m.Content {
			switch b := b.(type) {
			case llm.Text:
				cm.Content = append(cm.Content, block{Type: "text", Text: b.Text})
			case llm.ToolUse:
				in, err := canonicalJSON(b.Input)
				if err != nil {
					return nil, fmt.Errorf("tape: tool call %s's input: %w", b.ID, err)
				}
				cm.Content = append(cm.Content, block{Type: "tool_use", ID: b.ID, Name: b.Name, Input: in})
			case llm.ToolResult:
				cm.Content = append(cm.Content, block{Type: "tool_result", ToolUseID: b.ToolUseID, Content: b.Content, IsError: b.IsError})
			case llm.Reasoning:
				cm.Content = append(cm.Content, block{Type: "reasoning", Writer: b.Writer, Signature: b.Signature, Text: b.Text, Redacted: b.Redacted})
			default:
				return nil, fmt.Errorf("tape: unknown block %T", b)
			}
		}
		out.Messages = append(out.Messages, cm)
	}
	for _, t := range r.Tools {
		schema, err := canonicalJSON(t.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("tape: tool %s's schema: %w", t.Name, err)
		}
		out.Tools = append(out.Tools, tool{Name: t.Name, Description: t.Description, InputSchema: schema})
	}
	return json.Marshal(out)
}

// canonicalJSON re-encodes raw with sorted keys, numbers as written; empty
// stays empty.
func canonicalJSON(raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if d.More() {
		return nil, errors.New("more than one JSON value")
	}
	return json.Marshal(v)
}
