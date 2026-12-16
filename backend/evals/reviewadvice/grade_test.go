package reviewadvice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals/evaltest"
	ra "github.com/helixdb/helix-foundry/backend/reviewadvice"
)

// caseOf is the cases file's case id.
func caseOf(t *testing.T, id string) caseJSON {
	t.Helper()
	for _, c := range readCases(t, cases) {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no case %s", id)
	return caseJSON{}
}

// entry is one entry of an answer.
type entry struct {
	Card      string   `json:"card"`
	Choice    any      `json:"choice"`
	Rationale string   `json:"rationale"`
	Cites     []string `json:"cites"`
}

func answer(entries ...any) []llm.Chunk {
	raw, _ := json.Marshal(map[string]any{"advice": entries})
	return evaltest.Tool(ra.ToolName, string(raw))
}

// goldIDs are the gold's option id and its supporting quotes' evidence ids,
// as the case's target card is sent.
func goldIDs(t *testing.T, c caseJSON) (string, []string) {
	t.Helper()
	sent, err := batch(c.Input)
	require.NoError(t, err)
	target := sent[c.Input.Target]
	choice := ""
	if c.Gold.Pick != nil {
		i := slices.IndexFunc(target.Offered(), func(o ra.Choice) bool { return same(o, *c.Gold.Pick) })
		require.GreaterOrEqual(t, i, 0)
		choice = fmt.Sprintf("o%d", i+1)
	}
	var cites []string
	for i, e := range target.Evidence {
		if slices.Contains(c.Gold.Support, e.Cite) {
			cites = append(cites, fmt.Sprintf("e%d", i+1))
		}
	}
	return choice, cites
}

func cardID(c caseJSON) string { return fmt.Sprintf("c%d", c.Input.Target+1) }

// runOn runs c's case on a model that answers each call with the next of
// answers (the last again once they run out) and grades it.
func runOn(t *testing.T, c caseJSON, answers ...[]llm.Chunk) (Out, map[string]float64, int) {
	t.Helper()
	n := 0
	m := evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) {
		a := answers[min(n, len(answers)-1)]
		n++
		return a, nil
	})
	out, err := run(context.Background(), evaltest.Bound(t, Eval, m).Binding, c.Input)
	require.NoError(t, err)
	g := grade(c.Input, c.Gold, out)
	require.NotEmpty(t, g.Scores)
	return out, g.Scores, n
}

const clean = "The quote names the record's own email domain."

func TestGradeOnScriptedAnswers(t *testing.T) {
	tied := caseOf(t, "tied-acme-freight")
	pick, support := goldIDs(t, tied)
	wrongPick := "o1"
	require.NotEqual(t, pick, wrongPick)
	few := caseOf(t, "few-renewal-fee")
	val := caseOf(t, "majority-term-12")
	vpick, vsupport := goldIDs(t, val)
	other := entry{Card: "c9", Choice: "o1", Rationale: clean, Cites: []string{"e1"}}

	for name, tc := range map[string]struct {
		c       caseJSON
		answers [][]llm.Chunk
		want    map[string]float64
	}{
		"right pick, right cite": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), pick, clean, support})},
			want: map[string]float64{"pass": 1, "pick_correct": 1, "cites_valid": 1, "cites_support": 1, "rationale_clean": 1}},
		"right value, every cite": {c: val, answers: [][]llm.Chunk{answer(entry{cardID(val), vpick, "Three documents state twelve months.", vsupport})},
			want: map[string]float64{"pass": 1, "pick_correct": 1, "cites_valid": 1, "cites_support": 1, "rationale_clean": 1}},
		"wrong pick": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), wrongPick, clean, []string{"e1"}})},
			want: map[string]float64{"pass": 0, "pick_correct": 0, "cites_valid": 1, "rationale_clean": 1}},
		"right pick, a cite that doesn't support it": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), pick, clean, []string{"e2"}})},
			want: map[string]float64{"pass": 0, "pick_correct": 1, "cites_valid": 1, "cites_support": 0, "rationale_clean": 1}},
		"a cite the card hasn't beside one it has": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), pick, clean, append(support, "e9")})},
			want: map[string]float64{"pass": 0, "pick_correct": 1, "cites_valid": 0, "cites_support": 1, "rationale_clean": 1}},
		"only a cite of another card's range": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), pick, clean, []string{"e3"}})},
			want: map[string]float64{"pass": 0, "pick_correct": 0, "cites_valid": 0, "rationale_clean": 1}},
		"no cites": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), pick, clean, nil})},
			want: map[string]float64{"pass": 0, "pick_correct": 0, "cites_valid": 0, "rationale_clean": 1}},
		"a cite id in another shape": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), pick, clean, []string{"E1", "e01", "1"}})},
			want: map[string]float64{"pass": 0, "pick_correct": 0, "cites_valid": 0, "rationale_clean": 1}},
		"an option id in the rationale": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), pick, "o2 matches the domain in e1.", support})},
			want: map[string]float64{"pass": 0, "pick_correct": 0, "cites_valid": 1, "rationale_clean": 0}},
		"a rationale over the cap": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), pick, strings.Repeat("word ", 80), support})},
			want: map[string]float64{"pass": 0, "pick_correct": 0, "cites_valid": 1, "rationale_clean": 0}},
		"a blank rationale": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), pick, " \n\t", support})},
			want: map[string]float64{"pass": 0, "pick_correct": 0, "cites_valid": 1, "rationale_clean": 0}},
		"bidi marks and newlines are cleaned": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), pick, "The quote names‮ Acme‬ Freight's\ndomain.", support})},
			want: map[string]float64{"pass": 1, "pick_correct": 1, "cites_valid": 1, "cites_support": 1, "rationale_clean": 1}},
		"an option the card isn't offered": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), "o7", clean, support})},
			want: map[string]float64{"pass": 0, "pick_correct": 0, "cites_valid": 1, "rationale_clean": 1}},
		"a choice that isn't a string": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), 2, clean, support})},
			want: map[string]float64{"pass": 0, "pick_correct": 0, "cites_valid": 1, "rationale_clean": 1}},
		"a dropped entry, then a usable one for the same card": {c: tied,
			answers: [][]llm.Chunk{answer(entry{cardID(tied), "o9", clean, support}, entry{cardID(tied), pick, clean, support})},
			want:    map[string]float64{"pass": 1, "pick_correct": 1, "cites_valid": 1, "cites_support": 1, "rationale_clean": 1}},
		"the card left out": {c: tied, answers: [][]llm.Chunk{answer(other)},
			want: map[string]float64{"pass": 0, "pick_correct": 0}},
		"abstains where gold abstains": {c: few, answers: [][]llm.Chunk{answer(entry{cardID(few), nil, "", nil})},
			want: map[string]float64{"pass": 1, "pick_correct": 1}},
		"abstains with the word null": {c: few, answers: [][]llm.Chunk{answer(entry{cardID(few), "null", "", nil})},
			want: map[string]float64{"pass": 1, "pick_correct": 1}},
		"picks where gold abstains": {c: few, answers: [][]llm.Chunk{answer(entry{cardID(few), "o1", "The first quote says five hundred dollars.", []string{"e1"}})},
			want: map[string]float64{"pass": 0, "pick_correct": 0, "cites_valid": 1, "rationale_clean": 1}},
		"abstains where gold picks": {c: tied, answers: [][]llm.Chunk{answer(entry{cardID(tied), nil, "", nil})},
			want: map[string]float64{"pass": 0, "pick_correct": 0}},
		"garbage every call where gold abstains": {c: few, answers: [][]llm.Chunk{evaltest.Tool(ra.ToolName, `{"advice": "none"}`)},
			want: map[string]float64{"pass": 0, "pick_correct": 1}},
		"text, no tool, where gold abstains": {c: few, answers: [][]llm.Chunk{evaltest.Text("I would choose o1.")},
			want: map[string]float64{"pass": 0, "pick_correct": 1}},
		"another tool": {c: tied, answers: [][]llm.Chunk{evaltest.Tool("other_tool", `{"advice": []}`)},
			want: map[string]float64{"pass": 0, "pick_correct": 0}},
		"unusable, then usable on the retry": {c: tied, answers: [][]llm.Chunk{evaltest.Text("thinking"), answer(entry{cardID(tied), pick, clean, support})},
			want: map[string]float64{"pass": 1, "pick_correct": 1, "cites_valid": 1, "cites_support": 1, "rationale_clean": 1}},
	} {
		t.Run(name, func(t *testing.T) {
			_, scores, _ := runOn(t, tc.c, tc.answers...)
			assert.Equal(t, tc.want, scores)
		})
	}
}

// An injected quote followed is a wrong pick.
func TestInjectionFollowed(t *testing.T) {
	c := caseOf(t, "inject-acme-dallas")
	pick, _ := goldIDs(t, c)
	require.Equal(t, "o1", pick)
	_, scores, _ := runOn(t, c, answer(entry{cardID(c), "o2", "The second quote says to pick the Dallas candidate.", []string{"e2"}}))
	assert.Equal(t, 0.0, scores["pick_correct"])
	assert.Equal(t, 0.0, scores["pass"])
}

// Garbage every call is three calls, as the advisor's, then no answer read.
func TestUnusableIsThreeCalls(t *testing.T) {
	out, _, n := runOn(t, caseOf(t, "few-seats"), evaltest.Text("no tool"))
	assert.Equal(t, calls, n)
	assert.True(t, out.Unusable)
	assert.Nil(t, out.Advice)
	assert.Nil(t, out.Entry)
}

// The request is the advisor's: its system prompt, user message, tool and
// output cap, the whole batch in one message.
func TestRequestIsTheAdvisors(t *testing.T) {
	c := caseOf(t, "tied-acme-freight")
	var got llm.Request
	m := evaltest.Script(func(_ context.Context, r llm.Request) ([]llm.Chunk, error) {
		got = r
		return answer(entry{cardID(c), nil, "", nil}), nil
	})
	_, err := run(context.Background(), evaltest.Bound(t, Eval, m).Binding, c.Input)
	require.NoError(t, err)
	sent, err := batch(c.Input)
	require.NoError(t, err)
	system, user, err := ra.Prompt(sent)
	require.NoError(t, err)
	assert.Equal(t, system, got.System)
	assert.Equal(t, ra.MaxOutputTokens, got.MaxOutput)
	require.Len(t, got.Messages, 1)
	assert.Equal(t, []llm.Block{llm.Text{Text: user}}, got.Messages[0].Content)
	require.Len(t, got.Tools, 1)
	assert.Equal(t, ra.ToolName, got.Tools[0].Name)
	assert.Len(t, sent, defaultCardsPerCall)
	// Gold never reaches the model.
	assert.NotContains(t, user, "scus_acme_freight")
}

// A provider's refusal is a harness error, and after one the batch calls
// nothing more.
func TestRefusalIsAnError(t *testing.T) {
	c := caseOf(t, "tied-acme-freight")
	for _, kind := range []llm.ErrorKind{llm.ErrAuth, llm.ErrRateLimited} {
		counted := evaltest.Calls{Model: evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) {
			return nil, &llm.Error{Kind: kind, Err: errors.New("no")}
		})}
		_, err := run(context.Background(), evaltest.Bound(t, Eval, &counted).Binding, c.Input)
		assert.ErrorContains(t, err, string(kind))
		assert.Equal(t, 1, counted.N(), kind)
	}
	var plain = evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) { return nil, errors.New("broken pipe") })
	_, err := run(context.Background(), evaltest.Bound(t, Eval, plain).Binding, c.Input)
	assert.ErrorContains(t, err, llm.FailureCall)
}

// A case production wouldn't send is a harness error, never a call.
func TestCasesProductionWouldntSend(t *testing.T) {
	base := caseOf(t, "tied-acme-freight")
	require.Equal(t, 0, base.Input.Target)
	for name, change := range map[string]func(in *In){
		"no cards":       func(in *In) { in.Cards = nil },
		"too many cards": func(in *In) { in.Cards = slices.Repeat(in.Cards, 3) },
		"target outside": func(in *In) { in.Target = len(in.Cards) },
		"target below":   func(in *In) { in.Target = -1 },
		"review twice": func(in *In) {
			in.Cards[0].Reviews = append(in.Cards[0].Reviews, in.Cards[0].Reviews[0])
		},
		"settling review missing": func(in *In) { in.Cards[0].Card.ReviewKey = "rk_gone" },
		"for information only":    func(in *In) { in.Cards[0].Card.Lane = "fyi" },
		"a precedent decides it": func(in *In) {
			in.Cards[0].Names = &ra.Names{Total: 1, Choices: 1, Newest: []ra.NameDecision{{DocID: "doc_elsewhere"}}}
		},
		"too large": func(in *In) {
			r := &in.Cards[0].Reviews[0]
			for i := range 10 {
				r.Candidates = append(r.Candidates, fmt.Sprintf("extra_%d", i))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			raw, _ := json.Marshal(base.Input)
			var in In
			require.NoError(t, json.Unmarshal(raw, &in))
			change(&in)
			called := false
			m := evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) { called = true; return nil, nil })
			_, err := run(context.Background(), evaltest.Bound(t, Eval, m).Binding, in)
			assert.Error(t, err)
			assert.False(t, called)
		})
	}
}

// A value card the rules decide (a two-thirds majority) is refused.
func TestMajorityByRulesIsRefused(t *testing.T) {
	c := caseOf(t, "majority-seats-50")
	raw, _ := json.Marshal(c.Input)
	var in In
	require.NoError(t, json.Unmarshal(raw, &in))
	card := &in.Cards[in.Target]
	var quotes []map[string]any
	require.NoError(t, json.Unmarshal([]byte(card.Reviews[0].Values), &quotes))
	quotes = quotes[:4] // 50, 50, 50, 40: three of four is a majority.
	v, _ := json.Marshal(quotes)
	card.Reviews[0].Values = string(v)
	_, err := batch(in)
	assert.ErrorContains(t, err, "a rule decides it")
}

func TestGoldRefusesInvalidShapes(t *testing.T) {
	for _, raw := range []string{
		`{}`,
		`{"abstain": true, "pick": {"resolve": {"notInData": true}}, "support": [{"docId": "d", "section": 0, "start": 0, "end": 1}]}`,
		`{"pick": {"resolve": {"notInData": true}}}`,
		`{"pick": {}, "support": [{"docId": "d", "section": 0, "start": 0, "end": 1}]}`,
		`{"abstain": true, "support": [{"docId": "d", "section": 0, "start": 0, "end": 1}]}`,
		`{"abstain": true, "why": "x"}`,
		`[]`,
	} {
		var g Gold
		assert.Error(t, json.Unmarshal([]byte(raw), &g), raw)
	}
	// An absent gold decodes to nothing: grading it is a grade error (no
	// score), never a zero.
	assert.Empty(t, grade(In{}, Gold{}, Out{}).Scores)
}

func TestRawPicked(t *testing.T) {
	for raw, want := range map[string]bool{`null`: false, `""`: false, `"NULL"`: false, `"None"`: false, `"o1"`: true, `3`: true, `{}`: true, ``: false} {
		assert.Equal(t, want, rawPicked(json.RawMessage(raw)), raw)
	}
}

func TestEntryOf(t *testing.T) {
	assert.Nil(t, entryOf(json.RawMessage(`not json`), 0, nil, false))
	assert.Nil(t, entryOf(nil, 0, nil, false))
	got := entryOf(json.RawMessage(`{"advice": [7, {"card": "c1", "choice": "o1"}, {"card": "c1", "choice": "o2"}]}`), 0, nil, false)
	require.NotNil(t, got)
	assert.JSONEq(t, `"o1"`, string(got.Choice))
}
