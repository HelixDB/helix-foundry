package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A database that is starting, paused or in use ends the run without a finding lost: the run is paused or
// deferred, nothing is published, and the ontology is owed the run again.
func TestRunPausesOrDefersWithoutLosingFindings(t *testing.T) {
	for name, tc := range map[string]struct {
		set    func(*fixture)
		status model.FoundryFindingsRunStatus
		retry  time.Duration
		reads  int
	}{
		"findings switched off for the workspace": {func(fx *fixture) { fx.db.settings.Enabled = false }, model.FoundryFindingsPaused, retryOff, 0},
		"people use the database":                 {func(fx *fixture) { fx.db.boosted = true }, model.FoundryFindingsDeferred, retryDeferred, 0},
		"a graph job writes the load":             {func(fx *fixture) { fx.db.state.Writing = true }, model.FoundryFindingsDeferred, retryDeferred, 0},
		"no current load":                         {func(fx *fixture) { fx.db.stateErr = store.ErrNotFound }, model.FoundryFindingsPaused, retryPaused, 0},
		"the database is paused": {func(fx *fixture) {
			fx.read.failCall[1] = status.Error(codes.FailedPrecondition, "the database is paused")
		}, model.FoundryFindingsPaused, retryPaused, 1},
		"the database is starting": {func(fx *fixture) {
			fx.read.failCall[1] = status.Error(codes.Unavailable, "rate_limit_unavailable")
		}, model.FoundryFindingsPaused, retryPaused, 1},
		"a boost starts after the catalogue": {func(fx *fixture) {
			inner := fx.read.answerFn
			fx.read.answerFn = func(item string) (string, bool) {
				a, ok := inner(item)
				fx.db.boosted = true // people start a question as the catalogue is read
				return a, ok
			}
		}, model.FoundryFindingsDeferred, retryDeferred, 1},
		"the day's Helix requests are spent": {func(fx *fixture) { fx.db.requestsDay = DailyHelixRequests }, model.FoundryFindingsDeferred, retryPaused, 0},
	} {
		t.Run(name, func(t *testing.T) {
			fx := breaksFixture(t)
			tc.set(fx)
			end := fx.run(model.FoundryFindingsFull)
			assert.Equal(t, tc.status, end.Status, end.Error)
			assert.Equal(t, tc.retry, end.Retry)
			assert.Empty(t, fx.db.published, "no finding is published, so none is lost")
			assert.Equal(t, tc.reads, fx.read.callCount())
			assert.NotEmpty(t, end.Error)
		})
	}
}

// The hosted gateway answers a query that outran its attempt budget with a 503 failover_wait_unavailable after ~90 s,
// not a 408. One read too slow is that read's budget skip: the others in its call are answered and the run finishes.
func TestTooSlowReadIsThatMeasuresBudgetSkip(t *testing.T) {
	fx := breaksFixture(t)
	fx.read.failWhen = func(items []string) error {
		for _, it := range items {
			if strings.Contains(it, `"tag":"breaks"`) {
				return status.Error(codes.Unavailable, "the graph failed: helix: Got Error from server: managed writer did not stabilize within the failover wait budget")
			}
		}
		return nil
	}
	end := fx.run(model.FoundryFindingsFull)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	assert.Equal(t, 1, cov.SkipCounts["budget"], "the slow fold only")
	assert.Equal(t, 4, fx.read.callCount(), "the catalogue, the call that failed, then each read alone")
}

// Reads that are slow call after call with nothing answered between them are the database's trouble: the run pauses
// as for a database that is starting.
func TestSlowCallAfterSlowCallPausesTheRun(t *testing.T) {
	fx := breaksFixture(t)
	fx.measure(planEntry{key: "count|Contact", family: "volume", types: []string{"Contact"}, query: countQuery("Contact", "count"), answer: countAnswer(9)})
	fx.read.failWhen = func(items []string) error {
		for _, it := range items {
			if !strings.HasPrefix(it, `{"measures":`) {
				return status.Error(codes.Unavailable, "the graph failed: helix: Got Error from server: managed writer did not stabilize within the failover wait budget")
			}
		}
		return nil
	}
	end := fx.run(model.FoundryFindingsFull)
	assert.Equal(t, model.FoundryFindingsPaused, end.Status, end.Error)
	assert.Equal(t, retryPaused, end.Retry)
	assert.Empty(t, fx.db.written())
}

// A load that changes between phases, or is written in place mid-run, publishes nothing of the old one.
func TestRunOnALoadThatMovesPublishesNothing(t *testing.T) {
	other := model.FoundryFindingsLoadState{LoadID: "01OTHERLOAD000000000000AA", VersionID: verID, Rev: 9}
	for name, tc := range map[string]struct {
		set        func(*fixture)
		savedAtMax int
	}{
		// state calls: prelude 1, catalogue 2-3, batch 4-5, publish check 6
		"a new load becomes current before the batch":  {func(fx *fixture) { fx.db.stateAt = map[int]model.FoundryFindingsLoadState{4: other} }, 0},
		"a new load becomes current before publishing": {func(fx *fixture) { fx.db.stateAt = map[int]model.FoundryFindingsLoadState{6: other} }, 1},
		"an Extract writes the load during the batch": {func(fx *fixture) {
			fx.db.stateAt = map[int]model.FoundryFindingsLoadState{5: {LoadID: loadID, VersionID: verID, Rev: 8}}
		}, 1},
		"an enrichment write is live when publishing": {func(fx *fixture) {
			fx.db.stateAt = map[int]model.FoundryFindingsLoadState{6: {LoadID: loadID, VersionID: verID, Rev: 7, Writing: true}}
		}, 1},
		"the load is gone when publishing": {func(fx *fixture) { fx.db.stateAt = nil; fx.db.publishErr = store.ErrStale }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			fx := breaksFixture(t)
			tc.set(fx)
			end := fx.run(model.FoundryFindingsFull)
			assert.Equal(t, model.FoundryFindingsIncomplete, end.Status, end.Error)
			assert.Equal(t, retryLoadChanged, end.Retry)
			assert.Empty(t, fx.db.written(), "nothing of the old load is published")
			assert.LessOrEqual(t, len(fx.db.saved), tc.savedAtMax)
		})
	}
}

// An Extract that lands during a call makes its measures overlapped: coverage says so, and no event follows.
func TestOverlappedMeasuresAreSkipped(t *testing.T) {
	fx := breaksFixture(t)
	// the load's rev moves between the call's two state checks, then settles back for the publish check
	fx.db.stateAt = map[int]model.FoundryFindingsLoadState{5: {LoadID: loadID, VersionID: verID, Rev: 8}, 6: {LoadID: loadID, VersionID: verID, Rev: 7}}
	end := fx.run(model.FoundryFindingsFull)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	assert.Equal(t, 2, cov.SkipCounts["overlapped"], "both measures of the call were refused")
	assert.Empty(t, fx.db.written(), "an overlapped read gives no signal")
}

// The lease taken mid-run (an enrichment purge) records nothing more, and its in-flight publish is refused.
func TestLostLeaseRecordsNothing(t *testing.T) {
	t.Run("the publish is refused and so is the end", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.db.publishErr = store.ErrStale
		fx.db.finishErr = store.ErrStale
		fx.run(model.FoundryFindingsFull)
		assert.Empty(t, fx.db.written())
		assert.Len(t, fx.db.finished, 1, "an end the store refused is not retried: the run is stale already")
	})
	t.Run("the renewal is refused", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.r.lease = 30 * time.Millisecond
		fx.db.renewErr = store.ErrStale
		inner := fx.read.answerFn
		fx.read.answerFn = func(item string) (string, bool) {
			time.Sleep(60 * time.Millisecond) // a slow read: the lease is up for renewal meanwhile
			return inner(item)
		}
		fx.run(model.FoundryFindingsFull)
		assert.GreaterOrEqual(t, fx.db.calls["renew"], 1)
		assert.Empty(t, fx.db.written(), "the run was cancelled when its lease was lost")
		assert.Len(t, fx.db.finished, 1)
	})
}

// An end the store failed to record is recorded again as failed, so the ontology is not left leased.
func TestFailedEndIsRecordedAgain(t *testing.T) {
	fx := breaksFixture(t)
	fx.db.finishErr, fx.db.finishErrOnce = errors.New("connection reset"), true
	fx.run(model.FoundryFindingsFull)
	require.Len(t, fx.db.finished, 2)
	assert.Equal(t, model.FoundryFindingsFailed, fx.db.finished[1].Status)
	assert.Equal(t, retryFailed, fx.db.finished[1].Retry)
}

// A claim whose load moved since is a stale run: nothing is read.
func TestClaimOfAMovedLoadReadsNothing(t *testing.T) {
	fx := breaksFixture(t)
	fx.db.state.Rev = 99 // the claim holds rev 7
	claim := fx.claim(model.FoundryFindingsFull)
	claim.Run.LoadRev = 7
	fx.r.run(context.Background(), claim)
	end := fx.db.lastFinish(t)
	assert.Equal(t, model.FoundryFindingsIncomplete, end.Status)
	assert.Zero(t, fx.read.callCount())
}

// A measure the engine refuses as too broad is a note in coverage with its count, never an error and never zero.
func TestTooBroadMeasureIsACoverageNote(t *testing.T) {
	fx := breaksFixture(t)
	fx.read.errs[compact(`{"query":`+countQuery("Invoice", "breaks")+`}`)] = `{"code":"too_broad","message":"too many","limit":100000,"count":412118}`
	end := fx.run(model.FoundryFindingsFull)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	require.Len(t, cov.Skips, 1)
	assert.Equal(t, skipNote{Key: "breaks|Invoice|paid_after_issued", Family: "breaks", Code: "too_broad", Count: 412118}, cov.Skips[0])
	assert.Empty(t, fx.db.written(), "not measured is not zero, and gives no finding")
	require.Len(t, fx.db.saved, 1)
	for _, m := range fx.db.saved[0].Measures {
		if m.Key == "breaks|Invoice|paid_after_issued" {
			assert.Equal(t, "too_broad", m.Failure)
			assert.Empty(t, m.Answer)
		}
	}
}

// A failed read of another code is a skip named by the engine's code.
func TestFailedMeasureNamesItsCode(t *testing.T) {
	fx := breaksFixture(t)
	fx.read.errs[compact(`{"query":`+countQuery("Invoice", "count")+`}`)] = `{"code":"invalid","message":"no such type"}`
	end := fx.run(model.FoundryFindingsFull)
	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	assert.Equal(t, 1, cov.SkipCounts["failed"])
	assert.Equal(t, "invalid", cov.Skips[0].ReadCode)
}

// The day's Helix bound stops measures part-way: those read are kept, the rest are budget skips, the run is published.
func TestDayBudgetStopsReadsMidRun(t *testing.T) {
	fx := breaksFixture(t)
	fx.db.requestsDay = DailyHelixRequests - 2
	fx.read.helix = 2 // the catalogue read spends the last of the day's requests
	end := fx.run(model.FoundryFindingsFull)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	assert.Equal(t, 2, cov.SkipCounts["budget"])
	assert.Equal(t, 1, fx.read.callCount(), "no read past the bound")
}

// Refused batches (throttled, contended) end the run incomplete after two, with the rest skipped; what a refused batch
// left unmeasured is measured again by the next run.
func TestRefusedBatchesEndIncomplete(t *testing.T) {
	for name, msg := range map[string]string{"throttled": "rate limited", "contended": "the pod already runs 2 background reads"} {
		t.Run(name, func(t *testing.T) {
			fx := breaksFixture(t)
			// two measures go in one batch: split into singles by a Rust terminal? no: one batch refused, so one refusal only
			fx.read.failCall[2] = status.Error(codes.ResourceExhausted, msg)
			end := fx.run(model.FoundryFindingsFull)
			assert.Equal(t, model.FoundryFindingsIncomplete, end.Status, end.Error)
			assert.Equal(t, retryThrottled, end.Retry)
			var cov coverage
			require.NoError(t, json.Unmarshal(end.Coverage, &cov))
			assert.Equal(t, 2, cov.SkipCounts[name])
			assert.Empty(t, fx.db.written())
		})
	}
}

// A call too large for foundry-read is read again as halves, down to a single read.
func TestOversizedBatchIsSplit(t *testing.T) {
	fx := breaksFixture(t)
	fx.read.failWhen = func(items []string) error {
		if len(items) > 1 {
			return status.Error(codes.ResourceExhausted, "the reads' result is 5 MiB, past the 3 MiB a read returns")
		}
		return nil
	}
	end := fx.run(model.FoundryFindingsFull)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	assert.Len(t, fx.db.written(), 1, "the finding is made from the two halves")
}

// Findings, measures and notebook are not lost when the model half is not there: a build without a swarm,
// an excluded server, a provider not set up, a key off its plan.
func TestModelHalfPausesWithAReason(t *testing.T) {
	for name, tc := range map[string]struct {
		ai     error
		swarm  Swarm
		reason string
	}{
		"no provider":         {errNotConfigured(), nil, reasonNotConfigured},
		"off its plan":        {errProRequired(), nil, reasonProRequired},
		"no swarm in a build": {nil, nil, reasonNoSwarm},
		"an excluded server":  {nil, &scriptedSwarm{allowed: errors.New("Ollama serves one call at a time")}, reasonExcluded + "Ollama serves one call at a time"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := breaksFixture(t)
			fx.r.ai = fakeAI{err: tc.ai}
			if s, ok := tc.swarm.(*scriptedSwarm); ok {
				fx.r.swarm = s
			}
			end := fx.run(model.FoundryFindingsFull)
			assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
			require.NotNil(t, end.Agent)
			assert.Equal(t, model.FoundryFindingsAgentPaused, *end.Agent)
			assert.Equal(t, tc.reason, end.AgentReason)
			assert.Len(t, fx.db.written(), 1, "the insight publishes all the same")
		})
	}
}
