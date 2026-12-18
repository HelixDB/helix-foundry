package evals_test

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"math"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals"
)

type tin struct {
	Q string `json:"q"`
}
type tgold struct {
	A string `json:"a"`
}

func spec() evals.Spec[tin, tgold, string] {
	return evals.Spec[tin, tgold, string]{
		Name: "t", Description: "d", Target: evals.TargetCode, Role: evals.RoleVerify,
		Metrics: []evals.Metric{{ID: "pass", Kind: evals.Binary}, {ID: "len", Kind: evals.Float, Better: evals.Lower}},
		Sources: fstest.MapFS{},
		Run:     func(_ context.Context, _ llm.Binding, in tin) (string, error) { return in.Q, nil },
		Grade: func(in tin, g tgold, out string) evals.Grade {
			switch out {
			case "none":
				return evals.Grade{}
			case "made_up":
				return evals.Grade{Scores: map[string]float64{"made_up": 1}}
			case "half":
				return evals.Grade{Scores: map[string]float64{"pass": 0.5}}
			case "nan":
				return evals.Grade{Scores: map[string]float64{"len": math.NaN()}}
			case "inf":
				return evals.Grade{Scores: map[string]float64{"len": math.Inf(1)}}
			case "explain":
				return evals.Grade{Scores: map[string]float64{"pass": 1}, Explanation: map[string]string{"why": "x"}}
			}
			pass := 0.0
			if out == g.A {
				pass = 1
			}
			return evals.Grade{Scores: map[string]float64{"pass": pass, "len": float64(len(out))}}
		},
	}
}

func TestDefineRefuses(t *testing.T) {
	for name, f := range map[string]func(*evals.Spec[tin, tgold, string]){
		"name":         func(s *evals.Spec[tin, tgold, string]) { s.Name = "Bad Name" },
		"description":  func(s *evals.Spec[tin, tgold, string]) { s.Description = "" },
		"role":         func(s *evals.Spec[tin, tgold, string]) { s.Role = "judge" },
		"target":       func(s *evals.Spec[tin, tgold, string]) { s.Target = "everything" },
		"run":          func(s *evals.Spec[tin, tgold, string]) { s.Run = nil },
		"grade":        func(s *evals.Spec[tin, tgold, string]) { s.Grade = nil },
		"metrics":      func(s *evals.Spec[tin, tgold, string]) { s.Metrics = nil },
		"sources":      func(s *evals.Spec[tin, tgold, string]) { s.Sources = nil },
		"metric id":    func(s *evals.Spec[tin, tgold, string]) { s.Metrics = []evals.Metric{{ID: "a b", Kind: evals.Binary}} },
		"metric twice": func(s *evals.Spec[tin, tgold, string]) { s.Metrics = append(s.Metrics, s.Metrics[0]) },
		"metric kind":  func(s *evals.Spec[tin, tgold, string]) { s.Metrics = []evals.Metric{{ID: "a", Kind: "judge"}} },
		"metric better": func(s *evals.Spec[tin, tgold, string]) {
			s.Metrics = []evals.Metric{{ID: "a", Kind: evals.Float, Better: "up"}}
		},
	} {
		s := spec()
		f(&s)
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: defined", name)
				}
			}()
			evals.Define(s)
		}()
	}
	for _, r := range []evals.Role{evals.RoleAsk, evals.RoleDraft, evals.RoleExtract, evals.RoleVerify, evals.RoleFounder} {
		s := spec()
		s.Role = r
		evals.Define(s)
	}
	info := evals.Define(spec()).Info()
	if info.Name != "t" || info.Role != evals.RoleVerify || info.Target != evals.TargetCode || len(info.Metrics) != 2 || info.Sources == nil {
		t.Errorf("info: %+v", info)
	}
}

func TestLoad(t *testing.T) {
	e := evals.Define(spec())
	good := `{"id":"a.1_x-y","prompt":"p","tags":["s","more"],"input":{"q":"yes"},"gold":{"a":"yes"}}`
	cs, err := e.Load([]byte("[" + good + `,{"id":"b","prompt":"p","tags":["s"],"input":{"q":"x"}}]`))
	if err != nil || len(cs) != 2 || cs[0].ID != "a.1_x-y" || cs[0].Prompt != "p" || cs[0].Tags[1] != "more" {
		t.Fatalf("%v %+v", err, cs)
	}
	out, err := cs[0].Run(context.Background(), llm.Binding{})
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := out.JSON(); string(raw) != `"yes"` {
		t.Errorf("output JSON %s", raw)
	}
	if g, err := cs[0].Grade(out); err != nil || g.Scores["pass"] != 1 || g.Scores["len"] != 3 {
		t.Errorf("grade %+v %v", g, err)
	}
	// No gold is the zero gold.
	out, _ = cs[1].Run(context.Background(), llm.Binding{})
	if g, err := cs[1].Grade(out); err != nil || g.Scores["pass"] != 0 {
		t.Errorf("no gold: %+v %v", g, err)
	}
	for name, raw := range map[string]string{
		"not json":      `[`,
		"not an array":  `{}`,
		"none":          `[]`,
		"trailing":      `[] []`,
		"unknown field": `[{"id":"a","prompt":"p","tags":["s"],"input":{"q":"x"},"extra":1}]`,
		"unknown input": `[{"id":"a","prompt":"p","tags":["s"],"input":{"q":"x","z":1}}]`,
		"unknown gold":  `[{"id":"a","prompt":"p","tags":["s"],"input":{"q":"x"},"gold":{"b":1}}]`,
		"bad input":     `[{"id":"a","prompt":"p","tags":["s"],"input":{"q":1}}]`,
		"no input":      `[{"id":"a","prompt":"p","tags":["s"]}]`,
		"null input":    `[{"id":"a","prompt":"p","tags":["s"],"input":null}]`,
		"no id":         `[{"prompt":"p","tags":["s"],"input":{"q":"x"}}]`,
		"path id":       `[{"id":"../a","prompt":"p","tags":["s"],"input":{"q":"x"}}]`,
		"no prompt":     `[{"id":"a","prompt":" ","tags":["s"],"input":{"q":"x"}}]`,
		"no tags":       `[{"id":"a","prompt":"p","tags":[],"input":{"q":"x"}}]`,
		"blank stratum": `[{"id":"a","prompt":"p","tags":[""],"input":{"q":"x"}}]`,
		"twice by case": "[" + good + `,{"id":"A.1_X-Y","prompt":"p","tags":["s"],"input":{"q":"x"}}]`,
		"long id":       `[{"id":"` + strings.Repeat("a", 129) + `","prompt":"p","tags":["s"],"input":{"q":"x"}}]`,
	} {
		if _, err := e.Load([]byte(raw)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

func TestGradeChecks(t *testing.T) {
	e := evals.Define(spec())
	for q, want := range map[string]string{"none": "no score", "made_up": "undeclared", "half": "binary", "nan": "NaN", "inf": "Inf", "explain": "explanation"} {
		cs, err := e.Load([]byte(`[{"id":"a","prompt":"p","tags":["s"],"input":{"q":"` + q + `"}}]`))
		if err != nil {
			t.Fatal(err)
		}
		out, _ := cs[0].Run(context.Background(), llm.Binding{})
		_, err = cs[0].Grade(out)
		var ge *evals.GradeError
		if !errors.As(err, &ge) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", q, err)
		}
	}
	// An Output of another eval's type is refused, never panics.
	other := evals.Define(evals.Spec[tin, tgold, int]{
		Name: "o", Description: "d", Target: evals.TargetCode, Role: evals.RoleVerify, Metrics: []evals.Metric{{ID: "x", Kind: evals.Float}},
		Sources: fstest.MapFS{},
		Run:     func(context.Context, llm.Binding, tin) (int, error) { return 1, nil },
		Grade:   func(tin, tgold, int) evals.Grade { return evals.Grade{Scores: map[string]float64{"x": 1}} },
	})
	oc, _ := other.Load([]byte(`[{"id":"a","prompt":"p","tags":["s"],"input":{"q":""}}]`))
	out, _ := oc[0].Run(context.Background(), llm.Binding{})
	cs, _ := e.Load([]byte(`[{"id":"a","prompt":"p","tags":["s"],"input":{"q":""}}]`))
	if _, err := cs[0].Grade(out); err == nil {
		t.Error("another eval's output graded")
	}
}

// stream streams its chunks, then its error.
type stream struct {
	cs  []llm.Chunk
	err error
}

func (s stream) Stream(context.Context, llm.Request) iter.Seq2[llm.Chunk, error] {
	return func(yield func(llm.Chunk, error) bool) {
		for _, x := range s.cs {
			if !yield(x, nil) {
				return
			}
		}
		if s.err != nil {
			yield(nil, s.err)
		}
	}
}

func TestCollect(t *testing.T) {
	m := stream{cs: []llm.Chunk{
		llm.TextDelta{Text: "He"}, llm.Text{Text: "Hello"},
		llm.Reasoning{Text: "hmm"},
		llm.ToolUse{ID: "1", Name: "a", Input: json.RawMessage(`{}`)},
		llm.Text{Text: " world"},
		llm.ToolUse{ID: "2", Name: "b"},
		llm.Usage{In: 1, Out: 2, CacheRead: 3, CacheWrite: 4}, llm.Usage{In: 10},
		llm.Stop{Reason: llm.StopToolUse},
	}}
	a, err := evals.Collect(context.Background(), m, llm.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if a.Text() != "Hello world" || len(a.Blocks) != 5 || a.Stop != llm.StopToolUse || a.Usage != (llm.Usage{In: 11, Out: 2, CacheRead: 3, CacheWrite: 4}) {
		t.Errorf("%+v", a)
	}
	if uses := a.ToolUses(); len(uses) != 2 || uses[1].Name != "b" {
		t.Errorf("tool uses %+v", uses)
	}
	if msg := a.Message(); msg.Role != llm.Assistant || len(msg.Content) != 5 {
		t.Errorf("message %+v", msg)
	}
	boom := errors.New("boom")
	a, err = evals.Collect(context.Background(), stream{cs: []llm.Chunk{llm.Text{Text: "half"}}, err: boom}, llm.Request{})
	if !errors.Is(err, boom) || a.Text() != "half" {
		t.Errorf("an error mid-stream: %v %+v", err, a)
	}
}
