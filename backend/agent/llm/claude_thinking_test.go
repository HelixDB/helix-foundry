package llm

import (
	"encoding/json"
	"errors"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// The rule is the model's however its id is written, and an id that isn't
// known, or isn't Claude's, has none.
func TestClaudeThinkingOf(t *testing.T) {
	for id, want := range map[string]claudeThinking{
		"claude-sonnet-5-5":                           claudeLeast,
		"claude-sonnet-5-5-20261001":                  claudeLeast,
		"global.anthropic.claude-sonnet-5-5":          claudeLeast,
		"anthropic.claude-sonnet-5-5-20261001-v1:0":   claudeLeast,
		"claude-opus-5":                               claudeLeast,
		"global.anthropic.claude-opus-5":              claudeLeast,
		"claude-sonnet-5":                             claudeDisabled,
		"us.anthropic.claude-haiku-5-5":               claudeDisabled,
		"claude-opus-5-5":                             claudeLeast,
		"us-gov.anthropic.claude-opus-5-5-v1:0":       claudeLeast,
		"claude-fable-5-1":                            claudeLeast,
		"claude-mythos-5":                             claudeLeast,
		"claude-opus-4-8":                             claudeUnsaid,
		"claude-sonnet-4-5-20250929":                  claudeUnsaid,
		"anthropic.claude-3-5-haiku-20241022-v1:0":    claudeUnsaid,
		"claude-opus-6":                               claudeUnsaid,
		"claude-sonnet-5-5-preview":                   claudeUnsaid,
		"mistral.mistral-large-3:0":                   claudeUnsaid,
		"acme-claude-sonnet-5-5":                      claudeUnsaid,
		"arn:aws:bedrock:us-east-1:1:prompt/ABCDEFGH": claudeUnsaid,
		"": claudeUnsaid,
		"arn:aws:bedrock:us-east-1:1:inference-profile/us.anthropic.claude-opus-5-5": claudeLeast,
	} {
		assert.Equal(t, want, claudeThinkingOf(id), id)
	}
}

// Every Claude model a setting or a pick can run without an effort has a rule
// chosen for it: a row added to the table lands here to be given one.
func TestEveryPricedClaudeHasARule(t *testing.T) {
	catalog, err := ai.VendoredCatalog()
	require.NoError(t, err)
	unsaid := map[string]bool{}
	for _, row := range append(catalog.Rows(ai.KindAnthropic), catalog.Rows(ai.KindBedrock)...) {
		if (row.Kind == ai.KindAnthropic || family(row.Model) == "anthropic") && claudeThinkingOf(row.Model) == claudeUnsaid {
			unsaid[row.Model] = true
		}
	}
	assert.Equal(t, map[string]bool{"claude-opus-4-8": true, "anthropic.claude-opus-4-8": true, "global.anthropic.claude-opus-4-8": true}, unsaid,
		"those that don't think unasked")
}

// With no effort picked, each model is told not to think in the one way its
// API takes, or to think as little as it can, on the Messages API and through
// Bedrock alike; with one, it thinks at that effort and nothing else is said.
func TestNoEffortOnTheWire(t *testing.T) {
	disabled := map[string]any{"type": "disabled"}
	adaptive, low := map[string]any{"type": "adaptive"}, map[string]any{"effort": "low"}
	for id, c := range map[string]struct {
		thinking, output map[string]any
		// goesBack is whether the model's own thinking is sent back to it.
		goesBack bool
	}{
		"claude-sonnet-5-5": {adaptive, low, true},
		"claude-haiku-5-5":  {disabled, nil, false},
		"claude-opus-5":     {adaptive, low, true},
		"claude-sonnet-5":   {disabled, nil, false},
		"claude-opus-5-5":   {adaptive, low, true},
		"claude-opus-4-8":   {nil, nil, true},
		"claude-unheard-of": {nil, nil, true},
	} {
		t.Run(id, func(t *testing.T) {
			var body map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				body = nil
				assert.NoError(t, json.Unmarshal(raw, &body))
				if _, converse := body["inferenceConfig"]; converse {
					writeFrames(t, w, converseStream...)
					return
				}
				sse(w)
			}))
			defer server.Close()
			thought := func(writer string) Request {
				return Request{System: "s", MaxOutput: 100, Messages: []Message{{Role: User, Content: []Block{Text{Text: "Hi"}}},
					{Role: Assistant, Content: []Block{Reasoning{Writer: writer, Signature: "sig", Text: "I'll look."}, Reasoning{Writer: writer, Redacted: "cmVk"},
						Reasoning{Writer: "another", Signature: "sig", Text: "theirs"}, Text{Text: "Looking."}}},
					{Role: User, Content: []Block{Text{Text: "Go on"}}}}}
			}
			want := func(m map[string]any) any {
				if m == nil {
					return nil
				}
				return m
			}

			messages := newAnthropic("k", id, "", 0, local, option.WithBaseURL(server.URL), option.WithMaxRetries(0))
			_, err := collect(t, messages, thought(messages.writer))
			require.NoError(t, err)
			assert.Equal(t, want(c.thinking), body["thinking"])
			assert.Equal(t, want(c.output), body["output_config"])
			content := body["messages"].([]any)[1].(map[string]any)["content"].([]any)
			if c.goesBack {
				require.Len(t, content, 3)
				assert.Equal(t, map[string]any{"type": "thinking", "thinking": "I'll look.", "signature": "sig"}, content[0], "unchanged")
				assert.Equal(t, map[string]any{"type": "redacted_thinking", "data": "cmVk"}, content[1])
			} else {
				assert.Len(t, content, 1, "a call that takes no thinking is sent none")
			}

			bedrock := newConverse(server.URL, "k", "global.anthropic."+id, 0, local)
			_, err = collect(t, bedrock, thought(bedrock.writer))
			require.NoError(t, err)
			fields, _ := body["additionalModelRequestFields"].(map[string]any)
			assert.Equal(t, want(c.thinking), fields["thinking"])
			assert.Equal(t, want(c.output), fields["output_config"])
			content = body["messages"].([]any)[1].(map[string]any)["content"].([]any)
			if c.goesBack {
				require.Len(t, content, 3)
				assert.Equal(t, map[string]any{"reasoningContent": map[string]any{"reasoningText": map[string]any{"text": "I'll look.", "signature": "sig"}}}, content[0])
				assert.Equal(t, map[string]any{"reasoningContent": map[string]any{"redactedContent": "cmVk"}}, content[1])
			} else {
				assert.Len(t, content, 1)
			}

			picked := newAnthropic("k", id, anthropic.OutputConfigEffortHigh, 0, local, option.WithBaseURL(server.URL), option.WithMaxRetries(0))
			_, err = collect(t, picked, thought(picked.writer))
			require.NoError(t, err)
			assert.Equal(t, adaptive, body["thinking"])
			assert.Equal(t, map[string]any{"effort": "high"}, body["output_config"])
			assert.Len(t, body["messages"].([]any)[1].(map[string]any)["content"], 3, "its own thinking goes back")
		})
	}
}

// A model that thinks with no effort picked has Low's room, and beside a
// caller's own bound what so short a call's thinking takes; every other keeps
// no pick's.
func TestRoomForThinkingNoOneAskedFor(t *testing.T) {
	catalog, err := ai.VendoredCatalog()
	require.NoError(t, err)
	key := engine.NewModelKey("k")
	for name, c := range map[string]struct {
		provider               ai.Provider
		model                  string
		room, short, long, max int
	}{
		"always thinks":            {ai.Anthropic{}, "claude-opus-5-5", 16384, 200 + 2048, 4096 + 2048, 9000},
		"always thinks on Bedrock": {ai.Bedrock{Region: "us-east-1"}, "global.anthropic.claude-opus-5-5", 16384, 200 + 2048, 4096 + 2048, 9000},
		"thinks to call tools":     {ai.Anthropic{}, "claude-opus-5", 16384, 200 + 2048, 4096 + 2048, 9000},
		"declines less thinking":   {ai.Anthropic{}, "claude-sonnet-5-5", 16384, 200 + 2048, 4096 + 2048, 9000},
		"declines less on Bedrock": {ai.Bedrock{Region: "us-east-1"}, "global.anthropic.claude-sonnet-5-5", 16384, 200 + 2048, 4096 + 2048, 9000},
		"told not to":              {ai.Anthropic{}, "claude-haiku-5-5", 8192, 200, 4096, 6000},
	} {
		b, err := NewFor(ai.Resolved{Settings: ai.Settings{Provider: c.provider, Models: every(ai.Model{Name: c.model, Price: ai.PriceTable{}})}, Key: key},
			catalog, ai.RoleExtract)
		require.NoError(t, err, name)
		assert.Equal(t, c.room, b.MaxOutput, name)
		assert.Equal(t, []int{c.short, c.long, c.max}, []int{b.Room(200), b.Room(4096), b.Room(6000)}, name)
	}
}

// Claude's refusal of its own thinking is answered once without it, before
// anything was heard; any other end is the call's, and a call that holds none
// of the model's own thinking is made once whatever becomes of it.
func TestRefusedThinkingIsLeftOutOnce(t *testing.T) {
	own := Message{Role: Assistant, Content: []Block{Reasoning{Writer: "w", Signature: "s", Text: "mine"}, Reasoning{Writer: "x", Text: "theirs"}, Text{Text: "hi"}}}
	invalid := &Error{Kind: ErrInvalid, Err: errors.New("thinking blocks cannot be modified")}
	busy := &Error{Kind: ErrRateLimited, Err: errors.New("429")}
	type answer struct {
		chunks []Chunk
		err    error
	}
	for name, c := range map[string]struct {
		message Message
		answers []answer
		calls   int
		heard   []Chunk
		err     error
	}{
		"taken":            {own, []answer{{chunks: []Chunk{Text{Text: "a"}}}}, 1, []Chunk{Text{Text: "a"}}, nil},
		"refused":          {own, []answer{{err: invalid}, {chunks: []Chunk{Text{Text: "b"}}}}, 2, []Chunk{Text{Text: "b"}}, nil},
		"refused twice":    {own, []answer{{err: invalid}, {err: invalid}}, 2, nil, invalid},
		"busy":             {own, []answer{{err: busy}}, 1, nil, busy},
		"refused mid-word": {own, []answer{{chunks: []Chunk{TextDelta{Text: "a"}}, err: invalid}}, 1, []Chunk{TextDelta{Text: "a"}}, invalid},
		"nothing heard":    {own, []answer{{}}, 1, nil, nil},
		"none of its own":  {Message{Role: Assistant, Content: own.Content[1:]}, []answer{{err: invalid}}, 1, nil, invalid},
	} {
		t.Run(name, func(t *testing.T) {
			var sent []Request
			stream := func(r Request) iter.Seq2[Chunk, error] {
				a := c.answers[len(sent)]
				sent = append(sent, r)
				return func(yield func(Chunk, error) bool) {
					for _, chunk := range a.chunks {
						if !yield(chunk, nil) {
							return
						}
					}
					if a.err != nil {
						yield(nil, a.err)
					}
				}
			}
			var heard []Chunk
			var failed error
			for chunk, err := range new(refusedThinking).accepted("w", Request{System: "s", Messages: []Message{c.message}}, stream) {
				if err != nil {
					failed = err
					break
				}
				heard = append(heard, chunk)
			}
			require.Len(t, sent, c.calls)
			assert.Equal(t, c.heard, heard)
			assert.Equal(t, c.err, failed)
			assert.Equal(t, c.message, sent[0].Messages[0], "the first call keeps every block")
			if c.calls == 2 {
				assert.Equal(t, "s", sent[1].System)
				assert.Equal(t, own.Content[1:], sent[1].Messages[0].Content, "only its own thinking is left out")
			}
			assert.Len(t, own.Content, 3, "the transcript keeps its thinking")
		})
	}
}

// Thinking a model refused isn't sent again, so a turn whose transcript was
// shortened pays for one refusal, not one a call; what it thinks since is.
func TestRefusedThinkingIsNotSentAgain(t *testing.T) {
	thought := func(text string) Message {
		return Message{Role: Assistant, Content: []Block{Reasoning{Writer: "w", Signature: "s", Text: text}, ToolUse{ID: text, Name: "x", Input: json.RawMessage(`{}`)}}}
	}
	var sent []string
	stale := []string{"old"}
	stream := func(r Request) iter.Seq2[Chunk, error] {
		thoughts := ""
		for _, m := range r.Messages {
			for _, b := range m.Content {
				if thought, ok := b.(Reasoning); ok {
					thoughts += thought.Text + " "
				}
			}
		}
		sent = append(sent, thoughts)
		return func(yield func(Chunk, error) bool) {
			for _, text := range stale {
				if strings.Contains(thoughts, text) {
					yield(nil, &Error{Kind: ErrInvalid, Err: errors.New("thinking blocks cannot be modified")})
					return
				}
			}
			yield(Text{Text: "a"}, nil)
		}
	}
	var refused refusedThinking
	call := func(messages ...Message) {
		for _, err := range refused.accepted("w", Request{Messages: messages}, stream) {
			require.NoError(t, err)
		}
	}
	call(thought("old"))
	call(thought("old"), thought("new"))
	call(thought("old"), thought("new"), thought("newer"))
	assert.Equal(t, []string{"old ", "", "new ", "new newer "}, sent)
	// The transcript changed again.
	stale = append(stale, "new")
	call(thought("old"), thought("new"), thought("newer"))
	call(thought("old"), thought("new"), thought("newer"))
	call(thought("old"), thought("new"), thought("newer"), thought("last"))
	assert.Equal(t, []string{"new newer ", "", "", "last "}, sent[4:])
}

// Both wires make that second call.
func TestRefusedThinkingOnTheWire(t *testing.T) {
	fastRetries(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		raw, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(raw), "mine"):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"thinking blocks cannot be modified"},"message":"thinking"}`)
		case strings.Contains(string(raw), "inferenceConfig"):
			writeFrames(t, w, converseStream...)
		default:
			sse(w)
		}
	}))
	defer server.Close()
	messages := newAnthropic("k", "claude-sonnet-5-5", "", 0, local, option.WithBaseURL(server.URL), option.WithMaxRetries(0))
	bedrock := newConverse(server.URL, "k", "anthropic.claude-sonnet-5-5", 0, local)
	for writer, m := range map[string]Model{messages.writer: messages, bedrock.writer: bedrock} {
		calls = 0
		chunks, err := collect(t, m, Request{System: "s", MaxOutput: 10, Messages: []Message{
			{Role: Assistant, Content: []Block{Reasoning{Writer: writer, Signature: "s", Text: "mine"}, Text{Text: "hi"}}}, {Role: User, Content: []Block{Text{Text: "go"}}}}})
		require.NoError(t, err, writer)
		assert.Equal(t, 2, calls, writer)
		assert.Equal(t, Stop{Reason: StopToolUse}, chunks[len(chunks)-1], writer)
	}
}
