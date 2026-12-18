package evals

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"regexp"
	"strings"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
)

// Sources are this package's files, hashed into every run's harness_sha.
//
//go:embed *.go
var Sources embed.FS

// Role is the model a case calls, bound as production binds it: one of
// ai's four roles through llm.NewFor, or RoleFounder through llm.New.
type Role string

const (
	RoleAsk     Role = "ask"
	RoleDraft   Role = "draft"
	RoleExtract Role = "extract"
	RoleVerify  Role = "verify"
	// RoleFounder is the ask model bound as a Founder turn binds it: llm.New
	// with no pick.
	RoleFounder Role = "founder"
)

// Valid reports one of the five roles.
func (r Role) Valid() bool {
	switch r {
	case RoleAsk, RoleDraft, RoleExtract, RoleVerify, RoleFounder:
		return true
	}
	return false
}

// Target is what a hillclimb on the eval changes, as summary.json says it.
type Target string

const (
	TargetSystemPrompt Target = "system_prompt"
	TargetTools        Target = "tools"
	TargetCode         Target = "code"
	TargetSkill        Target = "skill"
)

// MetricKind is how a metric's scores read.
type MetricKind string

const (
	// Binary scores are 0 or 1.
	Binary MetricKind = "binary"
	// Float scores are any finite number.
	Float MetricKind = "float"
)

// Better is which way a metric improves.
type Better string

const (
	Higher Better = "higher"
	Lower  Better = "lower"
)

// Metric is one key of a case's grade, as the hillclimb report declares it.
type Metric struct {
	ID     string     `json:"id"`
	Label  string     `json:"label,omitempty"`
	Kind   MetricKind `json:"kind"`
	Better Better     `json:"better,omitempty"`
	// Scale is a Float metric's upper bound, when it isn't the report's 10.
	Scale float64 `json:"scale,omitempty"`
}

// Grade is a grader's verdict on one case: a score per metric that applies
// (a metric left out doesn't apply to the case), and optional words why.
type Grade struct {
	Scores      map[string]float64
	Explanation map[string]string
}

// Meta is what every case carries, whatever its eval: its id (path safe,
// unique whatever its case), the prompt the report shows, and its tags,
// tags[0] the stratum the train/test split is drawn by.
type Meta struct {
	ID     string   `json:"id"`
	Prompt string   `json:"prompt"`
	Tags   []string `json:"tags"`
}

// Spec is one eval: its cases' input, ground truth and the output its Run
// reads. In and Gold are decoded from each case's "input" and "gold" (no
// unknown fields); only Grade sees Gold, so the model's request can't hold
// it.
type Spec[In, Gold, Out any] struct {
	// Name is the CLI's name for it: lower case, digits and dashes.
	Name        string
	Description string
	Target      Target
	Role        Role
	// Metrics are every key Grade may score, the headline first.
	Metrics []Metric
	// Cases is the default cases file (testdata/cases.json, embedded).
	Cases []byte
	// Sources are the eval's own files (//go:embed *.go testdata), hashed
	// into harness_sha with the cases.
	Sources fs.FS
	// Run makes the case's model calls through b, with the flow's
	// production prompt and parse functions, and returns what it read. An
	// answer production code refuses is part of Out, for Grade to score; an
	// error means the case couldn't be measured (a harness error, never a
	// grade).
	Run func(ctx context.Context, b llm.Binding, in In) (Out, error)
	// Grade scores out: pure code, no model calls.
	Grade func(in In, gold Gold, out Out) Grade
}

// Info is an eval's description, whatever its types.
type Info struct {
	Name        string
	Description string
	Target      Target
	Role        Role
	Metrics     []Metric
	Cases       []byte
	Sources     fs.FS
}

// Eval is a Spec with its types erased, for the registry and the runner.
type Eval interface {
	Info() Info
	// Load reads a cases file: a JSON array of {id, prompt, tags, input,
	// gold}.
	Load(cases []byte) ([]Case, error)
}

// Case is one loaded case: its Meta, and its Run and Grade bound to its
// input and gold. Only Load makes one.
type Case struct {
	Meta
	run   func(ctx context.Context, b llm.Binding) (Output, error)
	grade func(Output) (Grade, error)
}

// Output is what a case's Run read, opaque but for its JSON.
type Output struct{ v any }

// JSON is the output as JSON, for its trace.
func (o Output) JSON() (json.RawMessage, error) { return json.Marshal(o.v) }

// Run runs the case's model calls through b.
func (c Case) Run(ctx context.Context, b llm.Binding) (Output, error) { return c.run(ctx, b) }

// Grade scores what Run read, checked against the eval's metrics: an
// undeclared key, a binary score other than 0 or 1, a score that isn't
// finite, or no score at all is a *GradeError.
func (c Case) Grade(o Output) (Grade, error) { return c.grade(o) }

// GradeError is a grade its eval's metrics refuse: the grader's bug, never
// the model's.
type GradeError struct{ Reason string }

func (e *GradeError) Error() string { return "grade: " + e.Reason }

var (
	nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	idRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// Define checks s and erases its types. A Spec that breaks the contract (no
// name, metrics or funcs, an unknown role, target or metric kind, a metric
// id twice) panics: it is a programming error, found by the eval's first
// test.
func Define[In, Gold, Out any](s Spec[In, Gold, Out]) Eval {
	if err := s.check(); err != nil {
		panic("evals: " + err.Error())
	}
	return &eval[In, Gold, Out]{s}
}

func (s Spec[In, Gold, Out]) check() error {
	switch {
	case !nameRe.MatchString(s.Name):
		return fmt.Errorf("eval name %q: lower case letters, digits and dashes", s.Name)
	case s.Description == "":
		return fmt.Errorf("%s: no description", s.Name)
	case !s.Role.Valid():
		return fmt.Errorf("%s: unknown role %q", s.Name, s.Role)
	case s.Run == nil || s.Grade == nil:
		return fmt.Errorf("%s: Run and Grade are required", s.Name)
	case len(s.Metrics) == 0:
		return fmt.Errorf("%s: no metrics", s.Name)
	case s.Sources == nil:
		return fmt.Errorf("%s: no Sources to hash", s.Name)
	}
	switch s.Target {
	case TargetSystemPrompt, TargetTools, TargetCode, TargetSkill:
	default:
		return fmt.Errorf("%s: unknown target %q", s.Name, s.Target)
	}
	seen := map[string]bool{}
	for _, m := range s.Metrics {
		switch {
		case !idRe.MatchString(m.ID):
			return fmt.Errorf("%s: metric id %q", s.Name, m.ID)
		case seen[m.ID]:
			return fmt.Errorf("%s: metric %s twice", s.Name, m.ID)
		case m.Kind != Binary && m.Kind != Float:
			return fmt.Errorf("%s: metric %s has kind %q", s.Name, m.ID, m.Kind)
		case m.Better != "" && m.Better != Higher && m.Better != Lower:
			return fmt.Errorf("%s: metric %s is better %q", s.Name, m.ID, m.Better)
		}
		seen[m.ID] = true
	}
	return nil
}

type eval[In, Gold, Out any] struct{ s Spec[In, Gold, Out] }

func (e *eval[In, Gold, Out]) Info() Info {
	s := e.s
	return Info{Name: s.Name, Description: s.Description, Target: s.Target, Role: s.Role, Metrics: s.Metrics, Cases: s.Cases, Sources: s.Sources}
}

// rawCase is a case as its file holds it.
type rawCase struct {
	Meta
	Input json.RawMessage `json:"input"`
	Gold  json.RawMessage `json:"gold"`
}

func (e *eval[In, Gold, Out]) Load(cases []byte) ([]Case, error) {
	var raws []rawCase
	if err := strict(cases, &raws); err != nil {
		return nil, fmt.Errorf("%s cases: %w", e.s.Name, err)
	}
	if len(raws) == 0 {
		return nil, fmt.Errorf("%s cases: none", e.s.Name)
	}
	seen := map[string]string{}
	out := make([]Case, 0, len(raws))
	for i, r := range raws {
		c, err := e.load(r)
		if err != nil {
			return nil, fmt.Errorf("%s case %d (%q): %w", e.s.Name, i, r.ID, err)
		}
		folded := strings.ToLower(r.ID)
		if prev, ok := seen[folded]; ok {
			return nil, fmt.Errorf("%s case %q: its id collides with %q", e.s.Name, r.ID, prev)
		}
		seen[folded] = r.ID
		out = append(out, c)
	}
	return out, nil
}

func (e *eval[In, Gold, Out]) load(r rawCase) (Case, error) {
	switch {
	case !idRe.MatchString(r.ID):
		return Case{}, errors.New("id must be 1 to 128 of A-Z a-z 0-9 . _ - (it names trace files)")
	case strings.TrimSpace(r.Prompt) == "":
		return Case{}, errors.New("no prompt")
	case len(r.Tags) == 0 || strings.TrimSpace(r.Tags[0]) == "":
		return Case{}, errors.New("no tags[0] stratum")
	case len(r.Input) == 0 || string(r.Input) == "null":
		return Case{}, errors.New("no input")
	}
	var in In
	if err := strict(r.Input, &in); err != nil {
		return Case{}, fmt.Errorf("input: %w", err)
	}
	var gold Gold
	if len(r.Gold) > 0 {
		if err := strict(r.Gold, &gold); err != nil {
			return Case{}, fmt.Errorf("gold: %w", err)
		}
	}
	metrics := e.s.Metrics
	return Case{
		Meta: r.Meta,
		run: func(ctx context.Context, b llm.Binding) (Output, error) {
			out, err := e.s.Run(ctx, b, in)
			return Output{out}, err
		},
		grade: func(o Output) (Grade, error) {
			out, ok := o.v.(Out)
			if !ok {
				return Grade{}, &GradeError{Reason: fmt.Sprintf("output is %T, not this eval's", o.v)}
			}
			g := e.s.Grade(in, gold, out)
			return g, checkGrade(metrics, g)
		},
	}, nil
}

// checkGrade holds g to metrics.
func checkGrade(metrics []Metric, g Grade) error {
	if len(g.Scores) == 0 {
		return &GradeError{Reason: "no score"}
	}
	kinds := make(map[string]MetricKind, len(metrics))
	for _, m := range metrics {
		kinds[m.ID] = m.Kind
	}
	for id, v := range g.Scores {
		kind, ok := kinds[id]
		switch {
		case !ok:
			return &GradeError{Reason: fmt.Sprintf("undeclared metric %q", id)}
		case math.IsNaN(v) || math.IsInf(v, 0):
			return &GradeError{Reason: fmt.Sprintf("%s is %v", id, v)}
		case kind == Binary && v != 0 && v != 1:
			return &GradeError{Reason: fmt.Sprintf("binary %s is %v", id, v)}
		}
	}
	for id := range g.Explanation {
		if _, ok := kinds[id]; !ok {
			return &GradeError{Reason: fmt.Sprintf("explanation of undeclared metric %q", id)}
		}
	}
	return nil
}

// strict decodes raw into v with no unknown fields and nothing after it.
func strict(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.More() {
		return errors.New("more than one JSON value")
	}
	return nil
}
