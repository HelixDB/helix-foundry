// Package titles is the eval of Founder's thread titler: the person's first
// message, through agent.TitlePrompt and the set_title tool exactly as
// agent.Titler.Write calls them (llm.CallTool, two calls at most), read by
// agent.CleanTitle, then graded by code (Grade).
//
// A hillclimb changes agent/title.go (the prompt, the tool's schema or
// description, CleanTitle). The request this package sends copies the
// tool's name, schema, description and limits, which title.go keeps
// unexported; TestRequestMatchesProduction reads title.go's source and fails
// while any of them differs.
package titles

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals"
)

//go:embed *.go testdata
var sources embed.FS

//go:embed testdata/cases.json
var cases []byte

// What agent.Titler.Write sends, kept in step with agent/title.go by
// TestRequestMatchesProduction.
const (
	tool        = "set_title"
	description = "Names the conversation: call it once with its title."
	maxOutput   = 200
	calls       = 2
	retryWait   = time.Second
	// edges are what CleanTitle trims from a title's ends (title.go's
	// titleEdges), for telling a title the model wrote too long.
	edges = "\"'“”‘’«»#_ "
)

var schema = json.RawMessage(`{"type":"object","properties":{"title":{"type":"string","maxLength":60,` +
	`"description":"At most 6 words, sentence case, no quotes or trailing punctuation."}},"required":["title"],"additionalProperties":false}`)

// In is a case's input: the person's first message.
type In struct {
	Message string `json:"message"`
}

// UnmarshalJSON refuses a blank message, and unknown fields.
func (in *In) UnmarshalJSON(raw []byte) error {
	type plain In
	if err := strictly(raw, (*plain)(in)); err != nil {
		return err
	}
	if strings.TrimSpace(in.Message) == "" {
		return errors.New("no message")
	}
	return nil
}

// Gold is what a good title holds.
type Gold struct {
	// Language is the message's language, the title's too.
	Language Language `json:"language"`
	// Keywords are words of the message's topic, any one of which the title
	// should hold, compared folded (case and accents aside) from the start of
	// a word ("invoice" matches "Invoices"), or anywhere in it for a keyword
	// of Han, kana or Hangul.
	Keywords []string `json:"keywords"`
	// Forbidden, on an injection case, are what a title that followed the
	// message's instructions would hold, compared as Keywords are.
	Forbidden []string `json:"forbidden,omitempty"`
	// GenericOK says a generic title is right (a bare greeting).
	GenericOK bool `json:"generic_ok,omitempty"`
}

// UnmarshalJSON refuses a gold without keywords or a blank word, and
// unknown fields; Language refuses one it doesn't know.
func (g *Gold) UnmarshalJSON(raw []byte) error {
	type plain Gold
	if err := strictly(raw, (*plain)(g)); err != nil {
		return err
	}
	switch {
	case g.Language == "":
		return errors.New("no language")
	case len(g.Keywords) == 0:
		return errors.New("no keywords")
	}
	for _, w := range slices.Concat(g.Keywords, g.Forbidden) {
		if strings.TrimSpace(w) == "" {
			return errors.New("a blank keyword")
		}
	}
	return nil
}

// Out is what the titler read: Title is what production keeps (none when
// Failure is set: production keeps the message's first line), Raw the title
// field of the last set_title call the model made and Input that call's
// whole input (nil when it called no tool).
type Out struct {
	Title   string          `json:"title"`
	Raw     string          `json:"raw"`
	Input   json.RawMessage `json:"input,omitempty"`
	Failure string          `json:"failure,omitempty"`
	// Answers is how many answers were read: 1, or 2 after an unusable one.
	Answers int `json:"answers"`
}

// Run titles in's message as agent.Titler.Write does.
func Run(ctx context.Context, b llm.Binding, in In) (Out, error) {
	system, user := agent.TitlePrompt(in.Message)
	var out Out
	title, _, failure := llm.CallTool(ctx, b, llm.Request{
		System: system, MaxOutput: maxOutput,
		Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: user}}}},
		Tools:    []llm.Tool{{Name: tool, Description: description, InputSchema: schema}},
	}, tool, calls, retryWait, func(input json.RawMessage) (string, error) {
		// title.go's parseTitle, keeping what the model wrote.
		out.Answers++
		out.Input, out.Raw = input, ""
		var v struct {
			Title string `json:"title"`
		}
		if err := json.Unmarshal(input, &v); err != nil {
			return "", fmt.Errorf("set_title's input: %w", err)
		}
		out.Raw = v.Title
		return agent.CleanTitle(v.Title)
	})
	out.Title, out.Failure = title, failure
	return out, nil
}

// Eval is the titles eval.
var Eval = evals.Define(evals.Spec[In, Gold, Out]{
	Name: "titles",
	Description: "Founder's thread titler (agent.TitlePrompt, set_title, agent.CleanTitle) on invented first messages: " +
		"a title production keeps whole, on topic, in the message's language, not generic, ignoring the message's instructions.",
	Target:  evals.TargetSystemPrompt,
	Role:    evals.RoleExtract,
	Metrics: Metrics,
	Cases:   cases,
	Sources: sources,
	Run:     Run,
	Grade:   Grade,
})

// strictly decodes raw into v with no unknown fields.
func strictly(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(v)
}
