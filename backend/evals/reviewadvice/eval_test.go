package reviewadvice

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals/evaltest"
	"github.com/helixdb/helix-foundry/backend/evals/runner"
	"github.com/helixdb/helix-foundry/backend/evals/tape"
	ra "github.com/helixdb/helix-foundry/backend/reviewadvice"
)

// oracle is a model that answers every batch with its cards' gold: the
// gold option (or null) and its supporting quotes.
func oracle(t *testing.T) evaltest.Script {
	t.Helper()
	byBatch := map[string][]any{}
	for _, c := range readCases(t, cases) {
		sent, err := batch(c.Input)
		require.NoError(t, err)
		_, user, err := ra.Prompt(sent)
		require.NoError(t, err)
		choice, cites := goldIDs(t, c)
		e := entry{Card: cardID(c), Choice: nil, Cites: cites, Rationale: "The quotes that name the record settle it."}
		if choice != "" {
			e.Choice = choice
		}
		byBatch[user] = append(byBatch[user], e)
	}
	return func(_ context.Context, r llm.Request) ([]llm.Chunk, error) {
		user := r.Messages[0].Content[0].(llm.Text).Text
		return answer(byBatch[user]...), nil
	}
}

// Every case, end to end through the runner on an oracle: all pass, one row
// a card, its prompt_id the card's.
func TestEndToEndOracle(t *testing.T) {
	res := evaltest.Run(t, Eval, oracle(t))
	require.Empty(t, res.Errors)
	all := readCases(t, cases)
	require.Len(t, res.Rows, len(all))
	ids := map[string]bool{}
	for _, c := range all {
		ids[c.ID] = true
	}
	for _, row := range res.Rows {
		assert.True(t, ids[row.PromptID], row.PromptID)
		assert.Equal(t, 1.0, row.Grade[MetricPass], "%s: %v", row.PromptID, row.Explanation)
		assert.Equal(t, 1.0, row.Grade[MetricPickCorrect], row.PromptID)
		assert.Equal(t, 1, row.Calls, row.PromptID)
	}
	turns := evaltest.Trace(t, res.Dir, all[0].ID, 0)
	assert.NotEmpty(t, turns)
}

// A model that never picks passes exactly the cases whose gold abstains.
func TestEndToEndNeverPicks(t *testing.T) {
	res := evaltest.Run(t, Eval, evaltest.Script(func(_ context.Context, r llm.Request) ([]llm.Chunk, error) {
		var entries []any
		for i := range 10 {
			entries = append(entries, entry{Card: fmt.Sprintf("c%d", i+1), Choice: nil})
		}
		return answer(entries...), nil
	}))
	require.Empty(t, res.Errors)
	gold := map[string]bool{}
	for _, c := range readCases(t, cases) {
		gold[c.ID] = c.Gold.Abstain
	}
	passed := 0
	for _, row := range res.Rows {
		want := 0.0
		if gold[row.PromptID] {
			want, passed = 1, passed+1
		}
		assert.Equal(t, want, row.Grade[MetricPass], row.PromptID)
	}
	assert.GreaterOrEqual(t, passed, 4)
}

// A refused provider is an errors.jsonl row, never a zero.
func TestEndToEndRefused(t *testing.T) {
	res := evaltest.Run(t, Eval, evaltest.Script(func(context.Context, llm.Request) ([]llm.Chunk, error) {
		return nil, &llm.Error{Kind: llm.ErrAuth}
	}), func(o *runner.Options) { o.Only = []string{"tied-acme-freight", "few-seats"} })
	assert.Empty(t, res.Rows)
	require.Len(t, res.Errors, 2)
	for _, e := range res.Errors {
		assert.Equal(t, runner.FailModel, e.FailureClass, e.Error)
	}
}

// A batch's cases send one request, so a tape makes one live call a batch,
// and replaying it makes none.
func TestTapeCallsOnceABatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tape.jsonl")
	live := evaltest.Calls{Model: oracle(t)}
	rec, err := tape.Open(path, tape.Record)
	require.NoError(t, err)
	res := evaltest.Run(t, Eval, &live, func(o *runner.Options) { o.Tape, o.TapePath, o.Concurrency = rec, path, 1 })
	require.NoError(t, rec.Close())
	require.Empty(t, res.Errors)
	n := len(readCases(t, cases))
	assert.Equal(t, (n+defaultCardsPerCall-1)/defaultCardsPerCall, live.N())

	replay, err := tape.Open(path, tape.Replay)
	require.NoError(t, err)
	defer func() { _ = replay.Close() }()
	res = evaltest.Run(t, Eval, nil, func(o *runner.Options) { o.Tape, o.TapePath = replay, path })
	require.Empty(t, res.Errors)
	assert.Len(t, res.Rows, n)
}
