package gmail

import (
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Google may ask the account's person before it answers a call: an MCP form
// elicitation (https://developers.google.com/workspace/guides/mcp-elicitation)
// whose words name senders and subjects. So a Question is a value a call
// returns, never part of an error, which is logged.

// askingProtocol is the first MCP version in which a server answers a call
// with a question. Below it Google can't ask, and refuses.
const askingProtocol = "2026-07-28"

// maxQuestionBytes bounds all of a question's text. A longer one is refused
// whole: a question cut short isn't the one Google asks.
const maxQuestionBytes = 16 << 10

// DenyOnce is the choice that refuses the call.
const DenyOnce = "DENY_ONCE"

// choiceValues are every choice Google documents. A question that offers any
// other isn't one Foundry can explain, so it isn't shown.
var choiceValues = []string{"ALLOW_ONCE", DenyOnce, "ALLOW_TOOL_ALWAYS", "ALLOW_RESOURCE_ALWAYS", "ALLOW_OWNER_ALWAYS", "ALLOW_AUDIENCE_ALWAYS"}

// ErrDenied is a call answered with DenyOnce: whatever Google answered, it is
// refused, and nothing of the answer was read.
var ErrDenied = errors.New("gmail: the person refused the read")

// Question is what Google asks the account's person before it answers a call,
// which is then made again with their Answer. Its JSON is what Foundry seals.
type Question struct {
	// Request is Google's key for the question and Field the form's one
	// field; State is what Google wants back, bound to the call's arguments.
	Request string `json:"request"`
	Field   string `json:"field"`
	State   string `json:"state"`
	// Message, Markdown, and Title are Google's words, which hold what
	// someone wrote in an email: untrusted.
	Message string `json:"message"`
	Title   string `json:"title"`
	// Choices are Google's, in its order: DenyOnce and at least one other.
	Choices []Choice `json:"choices"`
}

// Choice is one answer Google takes: its value, and its words for it.
type Choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Answer is the person's answer to a Question of the same call: Value is one
// of its choices'.
type Answer struct{ Request, Field, State, Value string }

// Answer is q answered with value, one of its choices'.
func (q Question) Answer(value string) Answer {
	return Answer{Request: q.Request, Field: q.Field, State: q.State, Value: value}
}

// Denies reports the answer that refuses the call.
func (a Answer) Denies() bool { return a.Value == DenyOnce }

// A question and an answer print as what they are, never what they say.
func (Question) String() string       { return "gmail question" }
func (Question) GoString() string     { return "gmail question" }
func (Question) LogValue() slog.Value { return slog.StringValue("gmail question") }
func (Answer) String() string         { return "gmail answer" }
func (Answer) GoString() string       { return "gmail answer" }
func (Answer) LogValue() slog.Value   { return slog.StringValue("gmail answer") }

// params is a as the call made again carries it. Refusing is an answer too:
// never "decline" or "cancel", which Google takes for a closed dialog.
func (a Answer) params() mcp.InputResponseMap {
	return mcp.InputResponseMap{a.Request: &mcp.ElicitResult{Action: "accept", Content: map[string]any{a.Field: a.Value}}}
}

// questionOf reads the question a call was answered with. Anything but one
// form with one field, a choice among values Google documents, is
// KindNeedsApproval: Google wants an approval Foundry can't show.
func questionOf(res *mcp.CallToolResult) (*Question, error) {
	refused := Error{Kind: KindNeedsApproval}
	if len(res.InputRequests) != 1 {
		return nil, refused
	}
	q := Question{State: res.RequestState}
	var form *mcp.ElicitParams
	for request, in := range res.InputRequests {
		q.Request = request
		form, _ = in.(*mcp.ElicitParams)
	}
	if form == nil || form.Mode != "form" {
		return nil, refused
	}
	raw, err := json.Marshal(form.RequestedSchema)
	if err != nil {
		return nil, refused
	}
	var schema struct {
		Properties map[string]struct {
			Type  string   `json:"type"`
			Title string   `json:"title"`
			Enum  []string `json:"enum"`
			Names []string `json:"enumNames"`
		} `json:"properties"`
	}
	if json.Unmarshal(raw, &schema) != nil || len(schema.Properties) != 1 {
		return nil, refused
	}
	q.Message = form.Message
	size := len(q.Request) + len(q.State) + len(q.Message)
	for name, field := range schema.Properties {
		q.Field, q.Title = name, field.Title
		size += len(name) + len(field.Title)
		if field.Type != "string" || len(field.Enum) != len(field.Names) {
			return nil, refused
		}
		for i, value := range field.Enum {
			if !slices.Contains(choiceValues, value) || slices.Contains(field.Enum[:i], value) {
				return nil, refused
			}
			q.Choices = append(q.Choices, Choice{Value: value, Label: field.Names[i]})
			size += len(value) + len(field.Names[i])
		}
		if len(field.Enum) < 2 || !slices.Contains(field.Enum, DenyOnce) {
			return nil, refused
		}
	}
	if size > maxQuestionBytes {
		return nil, refused
	}
	return &q, nil
}
