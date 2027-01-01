package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

// callCost is what one reply of the harness's scripted model costs: 100
// tokens in and 10 out at its prices.
const callCost = 300

// Each attempt has one row of the ledger, which hears what it has spent after
// each model call and ends when the attempt does.
func TestATurnRecordsItsSpend(t *testing.T) {
	h := newHarness(t, call("t1", "helix_foundry_list_ontologies", `{"workspace_id":"ws1"}`), say("One."))
	turn := message("How many ontologies are there?")
	a, err := h.runner.Run(context.Background(), turn)
	require.NoError(t, err)
	runs := h.ledger.Runs()
	require.Len(t, runs, 1)
	assert.Equal(t, []int64{callCost, 2 * callCost, 2 * callCost}, runs[0].Reports)
	assert.EqualValues(t, a.Spend.USDMicros, runs[0].Spent(), "the turn is charged what the ledger says")
	assert.True(t, runs[0].Closed)
	assert.Equal(t, model.AISpend{ID: runs[0].ID, WorkspaceID: ws, SubjectID: "turn1", Work: model.AIWorkFounder, Payer: model.AIPayerHelix,
		AskMicros: turn.MaxUSDMicros}, runs[0].AISpend)

	t.Run("a Foundry agent's step is another kind of work", func(t *testing.T) {
		h := newHarness(t, call("t1", toolReport, `{"summary":"Nothing to do."}`), say("Done."))
		_, err := h.runner.Run(context.Background(), automationTurn(h, ""))
		require.NoError(t, err)
		require.Len(t, h.ledger.Runs(), 1)
		assert.Equal(t, model.AIWorkAgentStep, h.ledger.Runs()[0].Work)
	})

	t.Run("on the workspace's own key", func(t *testing.T) {
		h := newHarness(t, say("Hi."))
		h.runner.AI = fixedAI{source: ai.SourceWorkspace}
		h.ledger.Refuse(foundrystore.ErrAIUsedUp)
		_, err := h.runner.Run(context.Background(), message("Hi"))
		require.NoError(t, err, "an allowance is for Helix's key")
		require.Len(t, h.ledger.Runs(), 1)
		assert.Equal(t, model.AIPayerWorkspace, h.ledger.Runs()[0].Payer)
	})

	t.Run("a call that broke after it was billed", func(t *testing.T) {
		h := newHarness(t, say("Hi."))
		h.model.failAfter = errors.New("connection reset")
		a, err := h.runner.Run(context.Background(), message("Hi"))
		require.Error(t, err)
		assert.EqualValues(t, callCost, a.Spend.USDMicros)
		require.Len(t, h.ledger.Runs(), 1)
		assert.EqualValues(t, callCost, h.ledger.Runs()[0].Spent())
		assert.True(t, h.ledger.Runs()[0].Closed)
	})

	// A cancel, a deletion or another worker took the turn while the model
	// answered: the attempt settles nothing, and its row keeps what it spent.
	t.Run("a turn lost while it ran", func(t *testing.T) {
		h := newHarness(t, say("Hi."))
		h.model.tick = func() { h.db.lost = true }
		_, err := h.runner.Run(context.Background(), message("Hi"))
		require.ErrorIs(t, err, ErrLost)
		require.Len(t, h.ledger.Runs(), 1)
		assert.EqualValues(t, callCost, h.ledger.Runs()[0].Spent())
		assert.True(t, h.ledger.Runs()[0].Closed)
	})
}

// An attempt the workspace's allowance refuses calls no model.
func TestATurnWithinTheAllowance(t *testing.T) {
	refused := func(t *testing.T, h *harness) *Failure {
		t.Helper()
		_, err := h.runner.Run(context.Background(), message("Hi"))
		var f *Failure
		require.ErrorAs(t, err, &f)
		assert.Empty(t, h.model.requests)
		assert.Empty(t, h.ledger.Runs())
		return f
	}
	h := newHarness(t, say("Hi."))
	h.ledger.Refuse(foundrystore.ErrAIUsedUp)
	f := refused(t, h)
	assert.True(t, f.Permanent)
	assert.Contains(t, f.Message, "This workspace has used its AI for this period")
	assert.Contains(t, f.Message, "An owner can")

	h = newHarness(t, say("Hi."))
	h.backend.grantee = true
	h.ledger.Refuse(foundrystore.ErrAIUsedUp)
	f = refused(t, h)
	assert.True(t, f.Permanent)
	assert.Contains(t, f.Message, "Questions are paused here", "a restricted member isn't told how the workspace is doing")

	// An agent's step waits for more instead, its attempt given back: its run
	// waits with it and hasn't failed.
	h = newHarness(t, say("Hi."))
	h.ledger.Refuse(foundrystore.ErrAIUsedUp)
	_, err := h.runner.Run(context.Background(), automationTurn(h, ""))
	require.ErrorAs(t, err, &f)
	assert.True(t, f.Uncounted && !f.Permanent)
	assert.Equal(t, allowanceRetry, f.After)
	assert.Empty(t, h.model.requests)

	h = newHarness(t, say("Hi."))
	h.ledger.Refuse(foundrystore.ErrAIHeld)
	assert.Equal(t, &Failure{Message: allowance.HeldWords, Uncounted: true}, refused(t, h))

	h = newHarness(t, say("Hi."))
	h.ledger.Fail(errors.New("connection reset"))
	f = refused(t, h)
	assert.False(t, f.Permanent || f.Uncounted)
}

// A title has a row of its thread's, so the turn's own holds the turn alone;
// one refused keeps the first line.
func TestATitleRecordsItsSpend(t *testing.T) {
	db, turn := titleFixture()
	w, _ := newTitler(db, &titleModel{answers: []titleAnswer{titled("  "), titled("Renewals in March")}}, nil)
	require.True(t, w.Write(context.Background(), turn))
	runs := db.ledger.Runs()
	require.Len(t, runs, 1)
	assert.Equal(t, []int64{240}, runs[0].Reports, "both calls")
	assert.True(t, runs[0].Closed)
	assert.Equal(t, model.AIWorkChatTitle, runs[0].Work)
	assert.Equal(t, "th-1", runs[0].SubjectID)
	system, user := TitlePrompt(turn.Input)
	worst := llm.Pricer{Input: 1000, Output: 2000}.Micros(llm.Usage{In: int64((len(system)+len(user)+len(titleToolSchema))/3 + 1), Out: titleMaxOutput})
	assert.Equal(t, titleCalls*worst, runs[0].AskMicros, "it holds the most its calls can cost")

	for name, refuse := range map[string]func(*titleDB){
		"used up":                     func(d *titleDB) { d.ledger.Refuse(foundrystore.ErrAIUsedUp) },
		"held":                        func(d *titleDB) { d.ledger.Refuse(foundrystore.ErrAIHeld) },
		"a ledger that can't be read": func(d *titleDB) { d.ledger.Fail(errors.New("down")) },
	} {
		db, turn := titleFixture()
		refuse(db)
		m := &titleModel{answers: []titleAnswer{titled("Renewals in March")}}
		w, _ := newTitler(db, m, nil)
		assert.False(t, w.Write(context.Background(), turn), name)
		assert.Empty(t, m.requests, name)
		assert.Zero(t, db.charged, name)
	}
}
