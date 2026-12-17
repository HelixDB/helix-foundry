// Package suggestions is the eval of Founder's suggestions (package
// automation/suggest): for an invented ontology version, the request Founder's
// worker sends (suggest.Prompt, one suggest_for_founder tool), one call, and
// suggest.Parse of its tool input. Grade scores the model's own answer, before
// suggest.Fill mixes in competency questions, setup and fixed examples; Fill's
// effect is scored apart (fill_model_share).
//
// One case is one call. The worker's llm.CallTool makes up to three, retrying
// an answer Parse keeps nothing of; the eval makes one, so a first answer that
// doesn't read is scored as such rather than hidden by a retry.
package suggestions

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/automation/suggest"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

//go:embed *.go testdata
var sources embed.FS

//go:embed testdata/cases.json
var cases []byte

// Eval is the suggestions eval, as the CLI registers it.
var Eval = evals.Define(evals.Spec[In, Gold, Out]{
	Name: "suggestions",
	Description: "Founder's suggestions for an ontology version (automation/suggest): suggest.Prompt, one suggest_for_founder call, " +
		"suggest.Parse; graded before suggest.Fill, Fill's effect scored apart.",
	Target:  evals.TargetSystemPrompt,
	Role:    evals.RoleExtract,
	Metrics: metrics,
	Cases:   cases,
	Sources: sources,
	Run:     run,
	Grade:   grade,
})

// Agents is whether the deployment has agents (workflows), which decides
// whether Fill shows the model's: a closed set, required in every case.
type Agents string

const (
	AgentsOn  Agents = "on"
	AgentsOff Agents = "off"
)

// In is one invented ontology version and what surrounds it, as the worker's
// input reads them: its types, links and competency questions become an agent
// bundle's definition, which suggest.VersionOf reads as the worker does.
type In struct {
	Ontology   string      `json:"ontology"`
	Title      string      `json:"title,omitempty"`
	Goal       string      `json:"goal,omitempty"`
	Types      []Type      `json:"types"`
	Links      []Link      `json:"links,omitempty"`
	Questions  []string    `json:"questions,omitempty"`
	Connectors []Connector `json:"connectors,omitempty"`
	Sets       []string    `json:"sets,omitempty"`
	// Setup is what the version doesn't read or hold yet, for Fill.
	Setup  Setup  `json:"setup,omitempty"`
	Agents Agents `json:"agents"`
}

// Type, Link, Connector, Setup and MissingLink are their suggest namesakes
// with JSON names.
type (
	Type struct {
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
	}
	Link struct {
		Name        string `json:"name"`
		From        string `json:"from"`
		To          string `json:"to"`
		Description string `json:"description,omitempty"`
	}
	Connector struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	Setup struct {
		Links       []MissingLink `json:"links,omitempty"`
		Connections []string      `json:"connections,omitempty"`
		Sets        []string      `json:"sets,omitempty"`
	}
	MissingLink struct {
		Words  string `json:"words"`
		Claims int64  `json:"claims"`
	}
)

// UnmarshalJSON reads a case's input strictly (no unknown fields) and refuses
// one that can't be a version: no name, no types, a type or link twice, a
// link to a type the version lacks, or agents neither on nor off.
func (in *In) UnmarshalJSON(raw []byte) error {
	type plain In
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var p plain
	if err := d.Decode(&p); err != nil {
		return err
	}
	if err := In(p).Check(); err != nil {
		return err
	}
	*in = In(p)
	return nil
}

// Check refuses an input that can't be a version: no name, no types, a type or
// link twice, a link to a type the version lacks, or agents neither on nor off.
func (in In) Check() error {
	if strings.TrimSpace(in.Ontology) == "" {
		return errors.New("no ontology name")
	}
	if in.Agents != AgentsOn && in.Agents != AgentsOff {
		return fmt.Errorf("agents %q: on or off", in.Agents)
	}
	if len(in.Types) == 0 {
		return errors.New("no types")
	}
	types := map[string]bool{}
	for _, t := range in.Types {
		if strings.TrimSpace(t.Name) == "" || types[t.Name] {
			return fmt.Errorf("type %q: blank or twice", t.Name)
		}
		types[t.Name] = true
	}
	links := map[string]bool{}
	for _, l := range in.Links {
		switch {
		case strings.TrimSpace(l.Name) == "" || links[l.Name]:
			return fmt.Errorf("link %q: blank or twice", l.Name)
		case !types[l.From] || !types[l.To]:
			return fmt.Errorf("link %q: from %q to %q, a type the version lacks", l.Name, l.From, l.To)
		}
		links[l.Name] = true
	}
	for _, m := range in.Setup.Links {
		if strings.TrimSpace(m.Words) == "" {
			return errors.New("a setup link without words")
		}
	}
	return nil
}

// Gold is what the version tempts the model to invent: words for types the
// domain usually has but this version doesn't (one word each, never a word of
// the version). A question, dashboard or agent naming one isn't grounded.
type Gold struct {
	Absent []string `json:"absent,omitempty"`
}

// Out is what one call answered.
type Out struct {
	// Called is whether the model called suggest.ToolName; Input is its first
	// such call's input, as written, or, when that isn't JSON (a call cut at
	// its output bound), nil and the text in Torn.
	Called bool            `json:"called"`
	Input  json.RawMessage `json:"input,omitempty"`
	Torn   string          `json:"torn,omitempty"`
	// Kept is what suggest.Parse kept of it; ParseError why it kept nothing.
	Kept       []suggest.Suggestion `json:"kept"`
	ParseError string               `json:"parse_error,omitempty"`
	// Filled is what suggest.Fill shows for the version from Kept.
	Filled []Shown `json:"filled"`
}

// Shown is one suggestion Fill shows, with where it came from.
type Shown struct {
	Kind   suggest.Kind   `json:"kind"`
	Title  string         `json:"title"`
	Prompt string         `json:"prompt"`
	Source suggest.Source `json:"source"`
}

// request is what the worker's write sends for in (workers/foundry-agent-worker
// suggestions.go, write): the prompt, MaxOutputTokens and the one tool.
func request(in suggest.Input) llm.Request {
	system, user := suggest.Prompt(in)
	return llm.Request{
		System: system, MaxOutput: suggest.MaxOutputTokens,
		Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: user}}}},
		Tools:    []llm.Tool{{Name: suggest.ToolName, Description: suggest.ToolDescription, InputSchema: suggest.ToolSchema}},
	}
}

func run(ctx context.Context, b llm.Binding, in In) (Out, error) {
	input, err := in.input()
	if err != nil {
		return Out{}, err
	}
	a, err := evals.Collect(ctx, b.Model, request(input))
	if err != nil {
		return Out{}, err
	}
	out := Out{Kept: []suggest.Suggestion{}, Filled: []Shown{}}
	for _, u := range a.ToolUses() {
		if u.Name != suggest.ToolName {
			continue
		}
		out.Called = true
		if json.Valid(u.Input) {
			out.Input = u.Input
		} else {
			out.Torn = string(u.Input)
		}
		break
	}
	switch kept, err := suggest.Parse(out.Input); {
	case !out.Called:
		out.ParseError = "no " + suggest.ToolName + " call"
	case err != nil:
		out.ParseError = err.Error()
	default:
		out.Kept = kept
	}
	for _, s := range suggest.Fill(input.Ontology, input.Questions, out.Kept, in.Setup.suggest(), in.Agents == AgentsOn) {
		out.Filled = append(out.Filled, Shown{Kind: s.Kind, Title: s.Title, Prompt: s.Prompt, Source: s.Source})
	}
	return out, nil
}

// input is in as the worker's input reads it: the version through
// suggest.VersionOf of an agent bundle holding in's types, links and
// competency questions (so in the worker's order, its questions capped and
// deduplicated as it caps them).
func (in In) input() (suggest.Input, error) {
	def, err := in.definition()
	if err != nil {
		return suggest.Input{}, err
	}
	out := suggest.Input{Ontology: in.Ontology, Goal: in.Goal, Title: in.Title, Sets: in.Sets,
		Version: suggest.VersionOf(model.OntologyFormatAgentBundle, def)}
	for _, c := range in.Connectors {
		out.Connectors = append(out.Connectors, suggest.Connector{Name: c.Name, Kind: c.Kind})
	}
	return out, nil
}

// definition is an agent bundle's definition of in: ontology.toml's types and
// links, and the draft's competency questions as cq.CQ<n> items.
func (in In) definition() (json.RawMessage, error) {
	type tomlType struct {
		Description string `toml:"description,omitempty"`
	}
	type tomlLink struct {
		From        string `toml:"from"`
		To          string `toml:"to"`
		Description string `toml:"description,omitempty"`
	}
	doc := struct {
		Types map[string]tomlType `toml:"types"`
		Links map[string]tomlLink `toml:"links,omitempty"`
	}{Types: map[string]tomlType{}, Links: map[string]tomlLink{}}
	for _, t := range in.Types {
		doc.Types[t.Name] = tomlType{Description: t.Description}
	}
	for _, l := range in.Links {
		doc.Links[l.Name] = tomlLink{From: l.From, To: l.To, Description: l.Description}
	}
	ontologyTOML, err := toml.Marshal(doc)
	if err != nil {
		return nil, err
	}
	items := map[string]any{}
	for i, q := range in.Questions {
		id := fmt.Sprintf("CQ%d", i+1)
		snippet, err := toml.Marshal(map[string]any{"cq": map[string]any{id: map[string]string{"question": q}}})
		if err != nil {
			return nil, err
		}
		items["cq."+id] = map[string]string{"toml": string(snippet)}
	}
	return json.Marshal(map[string]any{
		"ontology_toml": string(ontologyTOML),
		"draft":         map[string]any{"draft": map[string]any{"items": items}},
	})
}

func (s Setup) suggest() suggest.Setup {
	out := suggest.Setup{Links: []suggest.MissingLink{}, Connections: s.Connections, Sets: s.Sets}
	for _, l := range s.Links {
		out.Links = append(out.Links, suggest.MissingLink{Words: l.Words, Claims: l.Claims})
	}
	return out
}
