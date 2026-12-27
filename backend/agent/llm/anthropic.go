package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// anthropicModel is Claude through the Messages API, streamed. The system
// prompt and tools are cached as one prefix, and the transcript after them,
// so each step of a turn reads what the step before wrote. With an effort,
// Claude thinks adaptively at it; without one ("") it is told not to think,
// or to think at low effort, by its model (claudeThinkingOf). Whatever
// thinking comes back goes back, unchanged, with the calls it made.
type anthropicModel struct {
	client anthropic.Client
	model  string
	effort anthropic.OutputConfigEffort
	// writer names the model: only its own thinking goes back, but for what
	// it refused.
	writer  string
	refused refusedThinking
}

// newAnthropic is model under key, called through client. The client reads
// nothing of the process's environment: the key is the workspace's, or
// Helix's default, never a stray ANTHROPIC_API_KEY. opts follow, for tests.
func newAnthropic(key, model string, effort anthropic.OutputConfigEffort, timeout time.Duration, client *http.Client, opts ...option.RequestOption) *anthropicModel {
	base := []option.RequestOption{option.WithoutEnvironmentDefaults(), option.WithAPIKey(key), option.WithMaxRetries(2), option.WithHTTPClient(client)}
	if timeout > 0 {
		base = append(base, option.WithRequestTimeout(timeout))
	}
	return &anthropicModel{client: anthropic.NewClient(append(base, opts...)...), model: model, effort: effort,
		writer: writerOf(ai.KindAnthropic, "", model)}
}

func (m *anthropicModel) Stream(ctx context.Context, r Request) iter.Seq2[Chunk, error] {
	return m.refused.accepted(m.writer, r, func(r Request) iter.Seq2[Chunk, error] { return m.stream(ctx, r) })
}

func (m *anthropicModel) stream(ctx context.Context, r Request) iter.Seq2[Chunk, error] {
	return func(yield func(Chunk, error) bool) {
		params, err := m.params(r)
		if err != nil {
			yield(nil, err)
			return
		}
		stream := m.client.Messages.NewStreaming(ctx, params)
		defer func() { _ = stream.Close() }()
		var message anthropic.Message
		usage := func() Usage {
			u := message.Usage
			return Usage{In: u.InputTokens, Out: u.OutputTokens, CacheRead: u.CacheReadInputTokens, CacheWrite: u.CacheCreationInputTokens}
		}
		// fail reports a stream that broke, after what it used: once the
		// message started, its input is billed whether or not it ends.
		fail := func(err error) {
			if used := usage(); used != (Usage{}) && !yield(used, nil) {
				return
			}
			yield(nil, err)
		}
		for stream.Next() {
			event := stream.Current()
			if err := message.Accumulate(event); err != nil {
				fail(&Error{Kind: ErrUnavailable, Err: err})
				return
			}
			if event.Type == "content_block_delta" && event.Delta.Type == "text_delta" && event.Delta.Text != "" {
				if !yield(TextDelta{Text: event.Delta.Text}, nil) {
					return
				}
			}
		}
		if err := stream.Err(); err != nil {
			fail(anthropicError(err))
			return
		}
		if message.StopReason == "" {
			fail(&Error{Kind: ErrUnavailable, Err: errors.New("the stream ended before its message did")})
			return
		}
		for _, block := range message.Content {
			var chunk Chunk
			switch b := block.AsAny().(type) {
			case anthropic.TextBlock:
				chunk = Text{Text: b.Text}
			case anthropic.ToolUseBlock:
				input := b.Input
				if len(input) == 0 {
					input = json.RawMessage(`{}`)
				}
				chunk = ToolUse{ID: b.ID, Name: b.Name, Input: input}
			case anthropic.ThinkingBlock:
				chunk = Reasoning{Writer: m.writer, Signature: b.Signature, Text: b.Thinking}
			case anthropic.RedactedThinkingBlock:
				chunk = Reasoning{Writer: m.writer, Redacted: b.Data}
			default:
				continue // server tools, which the Assistant doesn't declare
			}
			if !yield(chunk, nil) {
				return
			}
		}
		if !yield(usage(), nil) {
			return
		}
		stop := Stop{Reason: anthropicStop(message.StopReason)}
		if stop.Reason == StopRefusal {
			stop.Refusal = anthropicRefusal(message.StopDetails.Category)
		}
		yield(stop, nil)
	}
}

func (m *anthropicModel) params(r Request) (anthropic.MessageNewParams, error) {
	params := anthropic.MessageNewParams{
		Model: anthropic.Model(m.model), MaxTokens: int64(r.MaxOutput),
		System:       []anthropic.TextBlockParam{{Text: r.System, CacheControl: anthropic.NewCacheControlEphemeralParam()}},
		CacheControl: anthropic.NewCacheControlEphemeralParam(),
	}
	thinking := claudeUnsaid
	if m.effort != "" {
		params.Thinking = anthropic.ThinkingConfigParamUnion{OfAdaptive: &anthropic.ThinkingConfigAdaptiveParam{}}
		params.OutputConfig = anthropic.OutputConfigParam{Effort: m.effort}
	} else if thinking = claudeThinkingOf(m.model); thinking != claudeUnsaid {
		// As raw fields, which Bedrock takes too (converse.go).
		params.SetExtraFields(thinking.fields())
	}
	for _, t := range r.Tools {
		var schema map[string]any
		if err := json.Unmarshal(t.InputSchema, &schema); err != nil {
			return params, fmt.Errorf("llm: tool %s's schema: %w", t.Name, err)
		}
		in := anthropic.ToolInputSchemaParam{Properties: schema["properties"], ExtraFields: map[string]any{}}
		if required, ok := schema["required"].([]any); ok {
			for _, name := range required {
				if s, ok := name.(string); ok {
					in.Required = append(in.Required, s)
				}
			}
		}
		for key, value := range schema {
			switch key {
			case "type", "properties", "required", "$schema", "$id":
			default:
				in.ExtraFields[key] = value
			}
		}
		tool := anthropic.ToolParam{Name: t.Name, Description: anthropic.String(t.Description), InputSchema: in}
		params.Tools = append(params.Tools, anthropic.ToolUnionParam{OfTool: &tool})
	}
	for _, msg := range r.Messages {
		var blocks []anthropic.ContentBlockParamUnion
		for _, b := range msg.Content {
			switch b := b.(type) {
			case Text:
				blocks = append(blocks, anthropic.NewTextBlock(b.Text))
			case Image:
				blocks = append(blocks, anthropic.NewImageBlockBase64(b.MediaType, base64.StdEncoding.EncodeToString(b.Data)))
			case ToolUse:
				blocks = append(blocks, anthropic.NewToolUseBlock(b.ID, b.Input, b.Name))
			case ToolResult:
				blocks = append(blocks, anthropic.NewToolResultBlock(b.ToolUseID, b.Content, b.IsError))
			case Reasoning:
				switch {
				case b.Writer != m.writer || thinking == claudeDisabled:
					// Another model's, or a call that takes none.
				case b.Redacted != "":
					blocks = append(blocks, anthropic.NewRedactedThinkingBlock(b.Redacted))
				default:
					blocks = append(blocks, anthropic.NewThinkingBlock(b.Signature, b.Text))
				}
			default:
				return params, fmt.Errorf("llm: unknown block %T", b)
			}
		}
		switch msg.Role {
		case User:
			params.Messages = append(params.Messages, anthropic.NewUserMessage(blocks...))
		case Assistant:
			params.Messages = append(params.Messages, anthropic.NewAssistantMessage(blocks...))
		default:
			return params, fmt.Errorf("llm: unknown role %q", msg.Role)
		}
	}
	return params, nil
}

func anthropicStop(reason anthropic.StopReason) StopReason {
	switch reason {
	case anthropic.StopReasonToolUse:
		return StopToolUse
	case anthropic.StopReasonMaxTokens:
		return StopMaxTokens
	case anthropic.StopReasonRefusal:
		return StopRefusal
	case anthropic.StopReasonModelContextWindowExceeded:
		return StopContext
	default:
		return StopEnd
	}
}

// anthropicRefusal is the category the API gives a refusal, which may be null.
func anthropicRefusal(category anthropic.RefusalStopDetailsCategory) Refusal {
	switch known := Refusal(category); known {
	case "", RefusalCyber, RefusalBio, RefusalFrontierLLM, RefusalReasoningExtraction, RefusalGeneralHarms:
		return known
	default:
		return RefusalOther
	}
}

// anthropicError is a failed call as an *Error: the API's status says
// whether a retry may pass; no answer at all, or an answer that broke
// off, may.
func anthropicError(err error) error {
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) {
		return transportError(err)
	}
	// An error event in a stream the API had accepted (overloaded, say) has
	// no status of its own: statusError reads it as unavailable.
	return statusError(apiErr.StatusCode, err)
}
