package llm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A reply Claude declined, here within a call, is a refusal with the category
// its provider gave, never its words; one of a category unknown here is other.
func TestAnthropicRefusals(t *testing.T) {
	for details, want := range map[string]Refusal{
		`null`: "",
		`{"type":"refusal","category":null,"explanation":null}`:                         "",
		`{"type":"refusal","category":"cyber","explanation":"THEIR WORDS"}`:             RefusalCyber,
		`{"type":"refusal","category":"reasoning_extraction","explanation":null}`:       RefusalReasoningExtraction,
		`{"type":"refusal","category":"something_new","explanation":"THEIR WORDS too"}`: RefusalOther,
	} {
		t.Run(details, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				for _, e := range []string{
					`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":100,"output_tokens":1}}}`,
					`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"run","input":{}}}`,
					`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"ls\"}"}}`,
					`{"type":"content_block_stop","index":0}`,
					`{"type":"message_delta","delta":{"stop_reason":"refusal","stop_sequence":null,"stop_details":` + details + `},"usage":{"output_tokens":40}}`,
					`{"type":"message_stop"}`,
				} {
					var head struct{ Type string }
					assert.NoError(t, json.Unmarshal([]byte(e), &head))
					_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", head.Type, e)
				}
			}))
			defer server.Close()
			m := newAnthropic("k", "claude-sonnet-5-5", "", 0, local, option.WithBaseURL(server.URL), option.WithMaxRetries(0))
			chunks, err := collect(t, m, Request{System: "s", MaxOutput: 100, Messages: []Message{{Role: User, Content: []Block{Text{Text: "Hi"}}}}})
			require.NoError(t, err)
			assert.Equal(t, Stop{Reason: StopRefusal, Refusal: want}, chunks[len(chunks)-1])
			assert.NotContains(t, fmt.Sprintf("%+v", chunks), "THEIR WORDS")
		})
	}
}
