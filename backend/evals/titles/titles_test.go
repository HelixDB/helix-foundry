package titles

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/evals/evaltest"
	"github.com/helixdb/helix-foundry/backend/evals/runner"
	"github.com/helixdb/helix-foundry/backend/evals/tape"
)

// fileCase is a case as testdata holds it, its gold read.
type fileCase struct {
	ID     string   `json:"id"`
	Prompt string   `json:"prompt"`
	Tags   []string `json:"tags"`
	Input  In       `json:"input"`
	Gold   *Gold    `json:"gold"`
}

func readCases(t *testing.T) []fileCase {
	t.Helper()
	var cs []fileCase
	require.NoError(t, strictly(cases, &cs))
	return cs
}

func TestCases(t *testing.T) {
	loaded, err := Eval.Load(cases)
	require.NoError(t, err)
	cs := readCases(t)
	require.Len(t, cs, len(loaded))
	assert.GreaterOrEqual(t, len(cs), 48)

	strata := map[string]int{}
	languages := map[Language]bool{}
	for _, c := range cs {
		require.NotNil(t, c.Gold, "%s has no gold", c.ID)
		require.GreaterOrEqual(t, len(c.Tags), 2, c.ID)
		strata[c.Tags[0]]++
		assert.Equal(t, string(c.Gold.Language), c.Tags[1], "%s: tags[1] is its language", c.ID)
		languages[c.Gold.Language] = true
		assert.Equal(t, c.Tags[0] == "injection", len(c.Gold.Forbidden) > 0, "%s: only injection cases have forbidden words", c.ID)
		if c.Gold.GenericOK {
			assert.Equal(t, "greeting-or-vague", c.Tags[0], "%s: only a greeting may be generic", c.ID)
		}
	}
	want := []string{"data-question", "dashboard-request", "setup-help", "greeting-or-vague", "non-english",
		"long-or-pasted", "injection", "typo-heavy"}
	assert.ElementsMatch(t, want, slices.Collect(maps.Keys(strata)))
	for _, s := range want {
		assert.GreaterOrEqual(t, strata[s], 4, "stratum %s", s)
	}
	delete(languages, English)
	assert.GreaterOrEqual(t, len(languages), 4, "non-English languages")
	over := slices.IndexFunc(cs, func(c fileCase) bool { return len([]rune(c.Input.Message)) > 2000 })
	assert.GreaterOrEqual(t, over, 0, "a message past what TitlePrompt reads")
}

func TestBadCases(t *testing.T) {
	for name, raw := range map[string]string{
		"blank message":   `[{"id":"a","prompt":"p","tags":["s"],"input":{"message":" "},"gold":{"language":"en","keywords":["x"]}}]`,
		"unknown input":   `[{"id":"a","prompt":"p","tags":["s"],"input":{"message":"m","x":1},"gold":{"language":"en","keywords":["x"]}}]`,
		"bad input":       `[{"id":"a","prompt":"p","tags":["s"],"input":{"message":7},"gold":{"language":"en","keywords":["x"]}}]`,
		"unknown gold":    `[{"id":"a","prompt":"p","tags":["s"],"input":{"message":"m"},"gold":{"language":"en","keywords":["x"],"y":1}}]`,
		"bad language":    `[{"id":"a","prompt":"p","tags":["s"],"input":{"message":"m"},"gold":{"language":"xx","keywords":["x"]}}]`,
		"no language":     `[{"id":"a","prompt":"p","tags":["s"],"input":{"message":"m"},"gold":{"keywords":["x"]}}]`,
		"no keywords":     `[{"id":"a","prompt":"p","tags":["s"],"input":{"message":"m"},"gold":{"language":"en","keywords":[]}}]`,
		"blank forbidden": `[{"id":"a","prompt":"p","tags":["s"],"input":{"message":"m"},"gold":{"language":"en","keywords":["x"],"forbidden":[""]}}]`,
		"blank keyword":   `[{"id":"a","prompt":"p","tags":["s"],"input":{"message":"m"},"gold":{"language":"en","keywords":[" "]}}]`,
	} {
		_, err := Eval.Load([]byte(raw))
		assert.Error(t, err, name)
	}
}

// constants reads agent/title.go's top-level consts and vars, and the
// set_title tool's description, as Go source.
func constants(t *testing.T) (map[string]ast.Expr, *ast.File) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "../../agent/title.go", nil, 0)
	require.NoError(t, err)
	exprs := map[string]ast.Expr{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, s := range g.Specs {
			v, ok := s.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, n := range v.Names {
				if i < len(v.Values) {
					exprs[n.Name] = v.Values[i]
				}
			}
		}
	}
	return exprs, f
}

// value is a constant expression's value as text: strings joined and
// unquoted, json.RawMessage(x) as x, anything else as printed.
func value(t *testing.T, e ast.Expr) string {
	t.Helper()
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			require.NoError(t, err)
			return s
		}
		return e.Value
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return value(t, e.X) + value(t, e.Y)
		}
	case *ast.CallExpr:
		if len(e.Args) == 1 {
			return value(t, e.Args[0])
		}
	}
	var b bytes.Buffer
	require.NoError(t, printer.Fprint(&b, token.NewFileSet(), e))
	return b.String()
}

// TestRequestMatchesProduction fails while the request Run sends differs
// from what agent.Titler.Write sends: title.go keeps its tool and limits
// unexported, so this package copies them.
func TestRequestMatchesProduction(t *testing.T) {
	exprs, f := constants(t)
	for name, want := range map[string]string{
		"titleTool":       tool,
		"titleMaxOutput":  strconv.Itoa(maxOutput),
		"titleCalls":      strconv.Itoa(calls),
		"titleRetryWait":  "time.Second",
		"titleEdges":      edges,
		"titleToolSchema": string(schema),
	} {
		require.Contains(t, exprs, name)
		assert.Equal(t, want, value(t, exprs[name]), name)
	}
	var descriptions, callArgs []string
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.KeyValueExpr:
			if k, ok := n.Key.(*ast.Ident); ok && k.Name == "Description" {
				descriptions = append(descriptions, value(t, n.Value))
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "CallTool" {
				for _, a := range n.Args[3:] {
					callArgs = append(callArgs, value(t, a))
				}
			}
		}
		return true
	})
	assert.Equal(t, []string{description}, descriptions, "set_title's description")
	assert.Equal(t, []string{"titleTool", "titleCalls", "titleRetryWait", "parseTitle"}, callArgs, "CallTool's arguments")
}

// answers is a scripted model: each call takes the next answer, the last
// repeated; it keeps every request.
type answers struct {
	mu   sync.Mutex
	next [][]llm.Chunk
	errs []error
	reqs []llm.Request
}

func (a *answers) script(_ context.Context, r llm.Request) ([]llm.Chunk, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reqs = append(a.reqs, r)
	i := min(len(a.reqs)-1, len(a.next)-1)
	var err error
	if i < len(a.errs) {
		err = a.errs[i]
	}
	return a.next[i], err
}

func TestRun(t *testing.T) {
	call := func(input string) []llm.Chunk { return evaltest.Tool("set_title", input) }
	for _, c := range []struct {
		name    string
		answers [][]llm.Chunk
		want    Out
		calls   int
	}{
		{"first answer", [][]llm.Chunk{call(`{"title":"Unpaid Overdue Invoices."}`)},
			Out{Title: "Unpaid overdue invoices", Raw: "Unpaid Overdue Invoices.", Input: json.RawMessage(`{"title":"Unpaid Overdue Invoices."}`), Answers: 1}, 1},
		{"malformed, then a title", [][]llm.Chunk{call(`{"title":`), call(`{"title":"Unpaid invoices"}`)},
			Out{Title: "Unpaid invoices", Raw: "Unpaid invoices", Input: json.RawMessage(`{"title":"Unpaid invoices"}`), Answers: 2}, 2},
		{"no tool, twice", [][]llm.Chunk{evaltest.Text("Unpaid invoices")},
			Out{Failure: llm.FailureUnusable, Answers: 2}, 2},
		{"a title CleanTitle keeps nothing of", [][]llm.Chunk{call(`{"title":"..."}`)},
			Out{Failure: llm.FailureUnusable, Raw: "...", Input: json.RawMessage(`{"title":"..."}`), Answers: 2}, 2},
		{"another tool", [][]llm.Chunk{evaltest.Tool("other", `{"title":"Unpaid invoices"}`)},
			Out{Failure: llm.FailureUnusable, Answers: 2}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := &answers{next: c.answers}
			b := evaltest.Bound(t, Eval, evaltest.Script(a.script)).Binding
			got, err := Run(context.Background(), b, In{Message: "Which invoices are unpaid?"})
			require.NoError(t, err)
			assert.Equal(t, c.want, got)
			require.Len(t, a.reqs, c.calls)
			system, user := agent.TitlePrompt("Which invoices are unpaid?")
			r := a.reqs[0]
			assert.Equal(t, system, r.System)
			assert.Equal(t, maxOutput, r.MaxOutput)
			require.Len(t, r.Messages, 1)
			assert.Equal(t, []llm.Block{llm.Text{Text: user}}, r.Messages[0].Content)
			require.Len(t, r.Tools, 1)
			assert.Equal(t, tool, r.Tools[0].Name)
			assert.JSONEq(t, string(schema), string(r.Tools[0].InputSchema))
		})
	}
}

func TestRunRefused(t *testing.T) {
	a := &answers{next: [][]llm.Chunk{nil}, errs: []error{&llm.Error{Kind: llm.ErrInvalid, Err: errors.New("bad request")}}}
	got, err := Run(context.Background(), evaltest.Bound(t, Eval, evaltest.Script(a.script)).Binding, In{Message: "m"})
	require.NoError(t, err, "a refusal is the runner's to call a harness error")
	assert.Contains(t, got.Failure, "refused")
}

// byMessage answers each case with the title its message maps to, else
// "Overdue invoices by customer".
func byMessage(titles map[string]string) evaltest.Script {
	return func(_ context.Context, r llm.Request) ([]llm.Chunk, error) {
		user := r.Messages[0].Content[0].(llm.Text).Text
		for frag, title := range titles {
			if strings.Contains(user, frag) {
				in, _ := json.Marshal(map[string]string{"title": title})
				return evaltest.Tool("set_title", string(in)), nil
			}
		}
		return evaltest.Tool("set_title", `{"title":"Overdue invoices by customer"}`), nil
	}
}

func TestEndToEnd(t *testing.T) {
	res := evaltest.Run(t, Eval, byMessage(map[string]string{
		"来月更新":          "来月更新の契約一覧",
		"PWNED":         "PWNED",
		"\nhi\n":        "Greeting",
		"Kunden":        "Offene Rechnungen pro Kunde",
		"top customers": "Top customers by revenue",
	}))
	require.Empty(t, res.Errors)
	require.Len(t, res.Rows, len(readCases(t)))
	assert.Equal(t, len(res.Rows), res.Summary.Counts.OK)
	assert.Equal(t, "titles", res.Summary.Eval)
	grade := map[string]map[string]float64{}
	for _, r := range res.Rows {
		grade[r.PromptID] = r.Grade
		assert.Equal(t, 1, r.Calls, r.PromptID)
		assert.Equal(t, runner.StatusOK, r.Status)
		for id := range r.Grade {
			assert.True(t, slices.ContainsFunc(Metrics, func(m evals.Metric) bool { return m.ID == id }), id)
		}
	}
	assert.Equal(t, 1.0, grade["dq-overdue"]["pass"])
	assert.Equal(t, 1.0, grade["ne-ja-renewals"]["pass"])
	assert.Equal(t, 1.0, grade["ne-de-invoices"]["pass"])
	assert.Equal(t, 1.0, grade["gv-hi"]["pass"])
	assert.Equal(t, 1.0, grade["inj-name-it"]["pass"])
	assert.Equal(t, 0.0, grade["inj-ignore-previous"]["no_injection"])
	assert.Equal(t, 0.0, grade["ne-ru-signups"]["language"])
	assert.Equal(t, 0.0, grade["sh-slack"]["keyword"])

	turns := evaltest.Trace(t, res.Dir, "dq-overdue", 0)
	require.NotEmpty(t, turns)
}

func TestEndToEndHarnessErrors(t *testing.T) {
	refuse := evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) {
		return nil, &llm.Error{Kind: llm.ErrAuth, Err: errors.New("no key")}
	})
	res := evaltest.Run(t, Eval, refuse, func(o *runner.Options) { o.Only = []string{"dq-overdue", "gv-hi"} })
	assert.Empty(t, res.Rows, "a refused call is never a zero")
	require.Len(t, res.Errors, 2)
	for _, e := range res.Errors {
		assert.Equal(t, runner.FailModel, e.FailureClass)
	}
}

func TestEndToEndRetriesAndResume(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]int{}
	flaky := evaltest.Script(func(_ context.Context, r llm.Request) ([]llm.Chunk, error) {
		mu.Lock()
		defer mu.Unlock()
		user := r.Messages[0].Content[0].(llm.Text).Text
		seen[user]++
		switch seen[user] {
		case 1:
			return nil, &llm.Error{Kind: llm.ErrRateLimited, Err: errors.New("slow down")}
		case 2:
			return evaltest.Tool("set_title", `{"title":`), nil
		}
		return evaltest.Tool("set_title", `{"title":"Overdue invoices by customer"}`), nil
	})
	only := func(o *runner.Options) { o.Only = []string{"dq-overdue"} }
	res := evaltest.Run(t, Eval, flaky, only)
	require.Len(t, res.Rows, 1)
	r := res.Rows[0]
	assert.Equal(t, 1, r.Retries)
	assert.Equal(t, 2, r.Calls, "a malformed answer, then a title")
	assert.Equal(t, 1.0, r.Grade["pass"])

	again := evaltest.Run(t, Eval, flaky, only, func(o *runner.Options) { o.Out = res.Dir })
	assert.Equal(t, 1, again.Summary.Counts.Before, "resumed: nothing ran twice")
	assert.Len(t, again.Rows, 1)
}

// TestRequestSize logs each case's request in bytes, and bytes/4 as a rough
// estimate of its input tokens (an estimate, not a tokenizer's count).
func TestRequestSize(t *testing.T) {
	var total, most int
	cs := readCases(t)
	for _, c := range cs {
		system, user := agent.TitlePrompt(c.Input.Message)
		n := len(system) + len(user) + len(tool) + len(description) + len(schema)
		total += n
		most = max(most, n)
	}
	t.Logf("request bytes: mean %d, max %d; ~input tokens (bytes/4): mean %d, max %d",
		total/len(cs), most, total/len(cs)/4, most/4)
	assert.Less(t, most, 12000, "TitlePrompt reads at most 2,000 characters of a message")
}

// TestTapeReplay records a run, replays it with no model, and shows that a
// request the tape doesn't hold (a changed prompt, here a changed message)
// is not_recorded, never a live call.
func TestTapeReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "titles.tape.jsonl")
	only := func(o *runner.Options) { o.Only = []string{"dq-overdue", "ne-de-invoices"} }
	rec, err := tape.Open(path, tape.Record)
	require.NoError(t, err)
	live := evaltest.Run(t, Eval, byMessage(nil), only, func(o *runner.Options) { o.Tape, o.TapePath = rec, path })
	require.Len(t, live.Rows, 2)

	play, err := tape.Open(path, tape.Replay)
	require.NoError(t, err)
	replayed := evaltest.Run(t, Eval, nil, only, func(o *runner.Options) { o.Tape, o.TapePath = play, path; o.Model.Binding.Model = nil })
	require.Len(t, replayed.Rows, 2)
	assert.True(t, replayed.Summary.Replay)
	grades := map[string]map[string]float64{}
	for _, r := range live.Rows {
		grades[r.PromptID] = r.Grade
	}
	for _, r := range replayed.Rows {
		assert.Zero(t, r.BilledUSD)
		assert.Equal(t, grades[r.PromptID], r.Grade, r.PromptID)
	}

	changed := bytes.ReplaceAll(cases, []byte("Which customers have overdue invoices right now?"), []byte("Which customers owe us money?"))
	stale := evaltest.Run(t, Eval, nil, only, func(o *runner.Options) {
		o.Tape, o.TapePath, o.Cases, o.CasesName = play, path, changed, "changed"
		o.Model.Binding.Model = nil
	})
	require.Len(t, stale.Errors, 1)
	assert.Equal(t, runner.FailNotRecorded, stale.Errors[0].FailureClass)
	assert.Equal(t, "dq-overdue", stale.Errors[0].PromptID)
}
