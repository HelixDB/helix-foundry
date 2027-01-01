package foundrygraphworker

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

// spentBy is what each of the ledger's attempts spent, oldest first.
func spentBy(runs []allowancetest.Run) []int64 {
	out := make([]int64, len(runs))
	for i, r := range runs {
		out[i] = r.Spent()
	}
	return out
}

// Every Extract that may spend opens a row of its own, for the job, and
// reports to it as its calls are paid for.
func TestLoadRecordsWhatItSpends(t *testing.T) {
	h := newHarness(t)
	h.agent.extract = extractCosting(1500)
	outcome := h.run(t, loadJob())
	require.Equal(t, model.FoundryGraphJobSucceeded, outcome.Status)

	runs := h.ledger.Runs()
	require.Len(t, runs, 1)
	r := runs[0]
	assert.Equal(t, model.AISpend{ID: r.ID, WorkspaceID: "ws-1", SubjectID: "job-1", Work: model.AIWorkLoad, Payer: model.AIPayerHelix,
		AskMicros: 20_000_000, Partial: true}, r.AISpend)
	assert.Equal(t, []int64{1500, 3000, 4500, 6000, 6000}, r.Reports, "each document's as it is paid for, then the end")
	assert.True(t, r.Closed)
}

// An install's key is its own: an Extract asks for all its job may spend,
// and is recorded as the install's.
func TestInstallLoadIsGrantedItsWholeCap(t *testing.T) {
	h := newHarness(t)
	h.onInstallKey(t)
	h.ledger.Refuse(foundrystore.ErrAIUsedUp)
	h.agent.extract = extractCosting(7_000_000)
	h.run(t, loadJob())
	runs := h.ledger.Runs()
	require.Len(t, runs, 1)
	assert.Equal(t, model.AIPayerInstall, runs[0].Payer)
	assert.EqualValues(t, 20_000_000, runs[0].AskMicros)
	assert.EqualValues(t, 28_000_000, runs[0].Spent())
	require.Len(t, h.extractRequests(t), 1)
}

// asked is what each Extract the agent was sent could spend, in dollars.
func asked(t *testing.T, h *harness) (usd []float64) {
	for _, r := range h.extractRequests(t) {
		usd = append(usd, r.Limits.MaxUSD)
	}
	return usd
}

// A load is one Extract that may spend all its job may, whatever its
// documents cost: one cut short pays again for what it had read of them.
func TestLoadIsOneExtract(t *testing.T) {
	for name, from := range map[string]time.Time{
		"no allowance":                  {},
		"the day before it decides":     time.Now().Add(24 * time.Hour),
		"an allowance with enough left": time.Now().Add(-24 * time.Hour),
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.ledger.Leave(200_000_000, 0)
			billing := allowancetest.Billing()
			billing.AllowanceFrom = from
			h.task.runner.meter = h.ledger.MeterOf(billing)
			h.task.runner.cfg.Foundry.Graph.DocumentsInFlight = 1
			h.agent.extract = extractCosting(3_500_000)
			assert.Equal(t, model.FoundryGraphJobSucceeded, h.run(t, loadJob()).Status)
			assert.Equal(t, []float64{20}, asked(t, h))
			assert.Equal(t, []int64{14_000_000}, spentBy(h.ledger.Runs()))
		})
	}

	// Its own cap ends it, for a person to go on with.
	h := newHarness(t)
	h.task.runner.cfg.Foundry.Graph.DocumentsInFlight = 1
	h.agent.extract = extractCosting(7_000_000)
	outcome := h.run(t, loadJob())
	assert.Equal(t, model.FoundryGraphJobBudgetExhausted, outcome.Status)
	assert.Equal(t, reachedBudget, outcome.Error)
	assert.False(t, outcome.AwaitsAllowance)
	assert.Equal(t, []int64{21_000_000}, spentBy(h.ledger.Runs()))
	assert.Len(t, h.store.extractions, 3)
}

// A load with less of the workspace's AI free than it may spend is granted
// what is free, and goes on while there is more: work that ran beside it
// spent less than it held.
func TestLoadWithLessOfTheAllowanceFree(t *testing.T) {
	load := func(t *testing.T, leftMicros, heldMicros, perDoc int64) (*harness, model.FoundryGraphJobOutcome) {
		h := newHarness(t)
		h.ledger.Leave(leftMicros, heldMicros)
		h.task.runner.cfg.Foundry.Graph.DocumentsInFlight = 1
		extract := extractCosting(perDoc)
		h.agent.extract = func(raw string, stream agentv1.Agent_ExtractServer) error {
			h.ledger.Release()
			return extract(raw, stream)
		}
		return h, h.run(t, loadJob())
	}

	t.Run("it goes on with what running work gave back", func(t *testing.T) {
		h, outcome := load(t, 10_000_000, 5_000_000, 2_000_000)
		assert.Equal(t, model.FoundryGraphJobSucceeded, outcome.Status)
		// Each document is counted once, however many Extracts sent it.
		assert.Equal(t, 4, outcome.Progress.DocumentsDone)
		assert.Equal(t, 4, outcome.Progress.DocumentsTotal)
		requests := h.extractRequests(t)
		require.Len(t, requests, 2)
		assert.Equal(t, []string{"doc-a", "doc-b", "doc-c", "doc-d"}, docIDs(requests[0]))
		assert.Equal(t, []string{"doc-d"}, docIDs(requests[1]))
		assert.Equal(t, []string{"job-1", "job-1:more2"}, []string{requests[0].RequestID, requests[1].RequestID})
		assert.Equal(t, []float64{5, 4}, asked(t, h))
		assert.Equal(t, []int64{6_000_000, 2_000_000}, spentBy(h.ledger.Runs()))
	})

	t.Run("it waits for more once that is spent", func(t *testing.T) {
		h, outcome := load(t, 3_000_000, 0, 2_000_000)
		assert.Equal(t, model.FoundryGraphJobBudgetExhausted, outcome.Status)
		assert.True(t, outcome.AwaitsAllowance)
		assert.Contains(t, outcome.Error, "This workspace has used its AI for this period")
		assert.Equal(t, []float64{3, 0}, asked(t, h), "what replays still goes")
		assert.Len(t, h.store.extractions, 2)
	})

	t.Run("it waits while running work holds most of it", func(t *testing.T) {
		h, outcome := load(t, 10_000_000, 6_000_000, 1_500)
		require.NotNil(t, outcome.RetryAt)
		assert.True(t, outcome.Uncounted)
		assert.Equal(t, allowance.HeldWords, outcome.Error)
		assert.Empty(t, h.extractRequests(t))
	})

	// What is left isn't asked for twice when it ended no document.
	t.Run("it waits for more when that is too little for a document", func(t *testing.T) {
		h := newHarness(t)
		h.ledger.Leave(500_000, 0)
		h.agent.extract = func(raw string, stream agentv1.Agent_ExtractServer) error {
			return extractEvents(stream, []string{spentEvent(400_000)}, `{"status":"budget_exhausted","totals":`+totals+`}`)
		}
		outcome := h.run(t, loadJob())
		assert.Equal(t, model.FoundryGraphJobBudgetExhausted, outcome.Status)
		assert.True(t, outcome.AwaitsAllowance)
		assert.Contains(t, outcome.Error, "too little for the next document")
		assert.Equal(t, []float64{0.5}, asked(t, h))
		assert.Zero(t, outcome.Progress.DocumentsDone)
		assert.Equal(t, 4, outcome.Progress.DocumentsTotal)
	})
}

// A load cut short in a document has recorded what that document cost.
func TestLoadCancelledInADocumentRecordsIt(t *testing.T) {
	for name, tc := range map[string]struct {
		end       func(stream agentv1.Agent_ExtractServer) error
		recordErr error
	}{
		// A cancelled job's lease is lost: its next document isn't recorded.
		"the job is cancelled": {end: func(stream agentv1.Agent_ExtractServer) error {
			if err := extractEvents(stream, []string{documentEvent("doc-a", `{"kind":"ingested"}`, usage)}, ""); err != nil {
				return err
			}
			<-stream.Context().Done()
			return stream.Context().Err()
		}, recordErr: foundrystore.ErrNotFound},
		"the agent dies": {end: func(agentv1.Agent_ExtractServer) error { return status.Error(codes.Unavailable, "gone") }},
		"a write is in doubt": {end: func(stream agentv1.Agent_ExtractServer) error {
			return extractEvents(stream, nil, `{"status":"outcome_unknown","doc_id":"doc-a","error":"reset"}`)
		}},
		"the store fails": {end: func(stream agentv1.Agent_ExtractServer) error {
			return extractEvents(stream, nil, `{"status":"store_failed","error":"refused"}`)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.store.recordErr = tc.recordErr
			h.agent.extract = func(_ string, stream agentv1.Agent_ExtractServer) error {
				if err := extractEvents(stream, []string{spentEvent(1_000), spentEvent(2_400)}, ""); err != nil {
					return err
				}
				return tc.end(stream)
			}
			h.task.process(context.Background(), loadJob())
			runs := h.ledger.Runs()
			require.Len(t, runs, 1)
			assert.EqualValues(t, 2_400, runs[0].Spent())
			assert.True(t, runs[0].Closed)
		})
	}
}

// With the workspace's AI used up, what replays still goes, at no cost; what
// doesn't ends the load in the allowance's words.
func TestLoadWithTheAllowanceUsedUp(t *testing.T) {
	h := newHarness(t)
	h.ledger.Refuse(foundrystore.ErrAIUsedUp)
	h.agent.extract = extractCosting(1500)
	outcome := h.run(t, loadJob())
	assert.Equal(t, model.FoundryGraphJobBudgetExhausted, outcome.Status)
	assert.Contains(t, outcome.Error, "This workspace has used its AI for this period")
	assert.True(t, outcome.AwaitsAllowance)
	requests := h.extractRequests(t)
	require.Len(t, requests, 1)
	assert.Zero(t, requests[0].Limits.MaxUSD)
	assert.Empty(t, h.ledger.Runs())

	h = newHarness(t)
	h.ledger.Refuse(foundrystore.ErrAIUsedUp)
	h.agent.extract = extractCosting(1500)
	for _, id := range []string{"doc-a", "doc-b", "doc-c", "doc-d"} {
		h.bucket.put(document.ArtifactPrefix("ws-1", id)+"k.json.gz", []byte(`{}`))
	}
	assert.Equal(t, model.FoundryGraphJobSucceeded, h.run(t, loadJob()).Status)
}

// A load held by running work, or that can't reach the ledger, sends no
// document and is tried again, its attempt given back while it is held.
func TestLoadWaitsForTheAllowance(t *testing.T) {
	for name, tc := range map[string]struct {
		refuse    func(*allowancetest.Ledger)
		says      string
		uncounted bool
	}{
		"held":            {func(l *allowancetest.Ledger) { l.Refuse(foundrystore.ErrAIHeld) }, allowance.HeldWords, true},
		"the ledger away": {func(l *allowancetest.Ledger) { l.Fail(errors.New("database away")) }, "could not read the workspace's AI allowance; Helix will retry", false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			tc.refuse(h.ledger)
			outcome := h.run(t, loadJob())
			require.NotNil(t, outcome.RetryAt)
			assert.Equal(t, tc.says, outcome.Error)
			assert.Equal(t, tc.uncounted, outcome.Uncounted)
			assert.Empty(t, h.extractRequests(t))
		})
	}
}

// The load that takes withdrawn People enrichment out of a graph isn't cut
// short by the allowance: it replaces the load that holds it even partial.
func TestWithdrawalIsNeverRefused(t *testing.T) {
	h := newHarness(t)
	h.store.withdraws = "job-1"
	h.ledger.Refuse(foundrystore.ErrAIUsedUp)
	h.agent.extract = extractCosting(1500)
	assert.Equal(t, model.FoundryGraphJobSucceeded, h.run(t, loadJob()).Status)
	assert.Equal(t, []int64{6000}, spentBy(h.ledger.Runs()))
}

// What the engine is given nothing to spend on opens no row: a removal, a
// sweep, a resend of approvals.
func TestNothingToSpendOpensNoRow(t *testing.T) {
	h := newHarness(t)
	h.store.pending = nil
	assert.Equal(t, model.FoundryGraphJobSucceeded, h.run(t, extractJob()).Status)
	require.Len(t, h.extractRequests(t), 1)
	assert.Empty(t, h.ledger.Runs())
}

// A document failed as it is filled is recorded with the rest of its Extract,
// and a fill the allowance stops is paused, still owed, and waits for more.
func TestFillRecordsWhatItSpends(t *testing.T) {
	h := newHarness(t)
	filling(h, "doc-a", "doc-b")
	h.agent.extract = func(_ string, stream agentv1.Agent_ExtractServer) error {
		return extractEvents(stream, []string{
			spentEvent(900), documentEvent("doc-a", `{"kind":"failed","code":"store","retryable":false}`, noUsage),
			spentEvent(2_400), filledEvent("doc-b", `{"kind":"written"}`, 1, 0, 1), held("doc-b"),
		}, `{"status":"done","totals":`+totals+`}`)
	}
	outcome := h.run(t, resendJob())
	assert.Equal(t, model.FoundryGraphJobSucceeded, outcome.Status)
	assert.False(t, outcome.AwaitsAllowance)
	runs := h.ledger.Runs()
	require.Len(t, runs, 1)
	assert.Equal(t, resendJob().ID, runs[0].SubjectID)
	assert.EqualValues(t, 2_400, runs[0].Spent())

	h = newHarness(t)
	filling(h, "doc-a")
	h.ledger.Refuse(foundrystore.ErrAIUsedUp)
	h.agent.extract = func(raw string, stream agentv1.Agent_ExtractServer) error {
		assert.Zero(t, decodeExtract(t, raw).Limits.MaxUSD)
		return extractEvents(stream, nil, `{"status":"budget_exhausted","totals":`+totals+`}`)
	}
	outcome = h.run(t, resendJob())
	assert.Equal(t, model.FoundryGraphJobSucceeded, outcome.Status)
	assert.True(t, outcome.AwaitsAllowance, "it goes on once there is more")
	assert.NotNil(t, h.store.fillPause)
	assert.Empty(t, h.store.fillEnded)
}

// What a remap reads again in place is taken out again only with the Extract
// that reads it.
func TestGrantsRemoveOnlyWhatTheyStillSend(t *testing.T) {
	h := newHarness(t)
	h.ledger.Leave(4_000_000, 1_500_000)
	extract := extractCosting(1_500_000)
	h.agent.extract = func(raw string, stream agentv1.Agent_ExtractServer) error {
		h.ledger.Release()
		return extract(raw, stream)
	}
	h.task.runner.cfg.Foundry.Graph.DocumentsInFlight = 1
	job := loadJob()
	var docs []engine.ExtractDocument
	for _, id := range []string{"doc-a", "doc-b", "doc-c"} {
		docs = append(docs, engine.ExtractDocument{DocID: id, Set: "set-general", URI: "s3://b/" + id, Path: "jobs/job-1/docs/" + id, MediaType: engine.MediaMarkdown, Artifacts: []string{}})
	}
	a := &attempt{results: map[string]json.RawMessage{}}
	exhausted, err := h.task.runner.send(context.Background(), job, engine.Definition{}, graphproxy.Binding{TenantID: "tenant-1"},
		engine.HelixTarget{MaxRequestBytes: engine.MaxRequestBytes, TimeoutSecs: 30}, "foundry-v3", "job-1", "extract", docs, []string{"doc-a", "doc-c"}, 20, []string{"anthropic"}, a)
	require.NoError(t, err)
	assert.False(t, exhausted)
	requests := h.extractRequests(t)
	require.Len(t, requests, 2)
	assert.True(t, slices.Equal(requests[1].Remove, []string{"doc-c"}), "%v", requests[1].Remove)
}

// Until the day the allowance decides, the month's caps do, exactly as they
// did; from then they bind nothing, a job's own cap stays, and what runs next
// has no month either.
func TestMonthlyCapsEndWhenTheAllowanceDecides(t *testing.T) {
	for name, tc := range map[string]struct {
		from    time.Duration
		status  model.FoundryGraphJobStatus
		maxUSD  float64
		capNext model.Cap
	}{
		"the day before": {24 * time.Hour, model.FoundryGraphJobBudgetExhausted, 0, 100_000_000},
		"the day after":  {-24 * time.Hour, model.FoundryGraphJobSucceeded, 20, model.NoCap},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			billing := allowancetest.Billing()
			billing.AllowanceFrom = h.task.now().Add(tc.from)
			h.task.runner.cfg.Billing, h.task.runner.now = billing, h.task.now
			h.store.spent = 100_000_000
			h.agent.extract = extractCosting(1500)
			outcome := h.run(t, loadJob())
			assert.Equal(t, tc.status, outcome.Status)
			assert.False(t, outcome.AwaitsAllowance)
			assert.Equal(t, tc.capNext, outcome.Next.Budget.CapMicros)
			requests := h.extractRequests(t)
			require.Len(t, requests, 1)
			assert.Equal(t, tc.maxUSD, requests[0].Limits.MaxUSD)
		})
	}
}
