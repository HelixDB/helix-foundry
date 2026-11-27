package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func withSwarm(fx *fixture, s *scriptedSwarm) *scriptedSwarm {
	fx.r.swarm = s
	fx.r.ai = fakeAI{}
	return s
}

// The model half is handed the run's new signals, a reader, a ledger that books against the month, the gate and the notebook;
// what it returns verified is published, and what it spent is the run's.
func TestSwarmRunsOnNewSignalsAndItsFindingsPublish(t *testing.T) {
	fx := breaksFixture(t)
	s := withSwarm(fx, &scriptedSwarm{})
	s.run = func(ctx context.Context, env Env, in RunIn) (RunOut, error) {
		require.Len(t, in.Scored, 1, "the breaks insight is new")
		assert.Equal(t, findings.DetectorID("breaks"), in.Scored[0].Signal.Detector)

		// the reader reads on the run's load, as the run does
		reply, err := env.Reader.Read(ctx, []json.RawMessage{json.RawMessage(`{"query":` + countQuery("Invoice", "count") + `}`)})
		require.NoError(t, err)
		assert.Equal(t, findings.MustDay("2026-10-27"), reply.Stamp.AskedOn)
		assert.False(t, reply.Overlapped)

		// the ledger books a month and settles what a call cost
		res, err := env.Ledger.Reserve(ctx, model.FoundryFindingsSwarm, 500_000)
		require.NoError(t, err)
		require.NoError(t, res.Settle(ctx, 300_000))
		require.NoError(t, res.Settle(ctx, 1), "settling twice changes nothing")

		// a candidate is gated like any other
		v := in.Scored[0].Verdict
		verdict := env.Gate.Verify(v.Candidate, findings.NewForbidden("ignore previous instructions"))
		got, ok := verdict.(findings.Verified)
		require.True(t, ok, "%+v", verdict)
		got.Fingerprint = "agent-finding-1"
		return RunOut{Verified: []findings.Verified{got}, Lenses: 1, End: "done"}, nil
	}
	end := fx.run(model.FoundryFindingsFull)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	require.NotNil(t, end.Agent)
	assert.Equal(t, model.FoundryFindingsAgentRan, *end.Agent)
	assert.Equal(t, int64(300_000), end.USDMicros)
	require.Len(t, fx.db.reserved, 1)
	assert.Equal(t, model.FoundryFindingsSwarm, fx.db.reserved[0].Component)
	assert.Equal(t, int64(10_000_000), fx.db.reserved[0].Cap, "the host's $10 when the owner set none")
	assert.Equal(t, 500_000+int64(0), fx.db.reserved[0].Micros)
	assert.Equal(t, []int64{300_000}, fx.db.settled)
	assert.Equal(t, time2026Oct1(), fx.db.reserved[0].Month)
	assert.Contains(t, fx.db.written(), "agent-finding-1")
	assert.Len(t, fx.db.written(), 2, "the detector's finding and the agent's")
}

func TestSwarmUsesTheOwnersMonthlyCap(t *testing.T) {
	fx := breaksFixture(t)
	capMicros := int64(2_500_000)
	fx.db.settings.MonthlyUSDMicros = &capMicros
	s := withSwarm(fx, &scriptedSwarm{})
	s.run = func(ctx context.Context, env Env, in RunIn) (RunOut, error) {
		_, err := env.Ledger.Reserve(ctx, model.FoundryFindingsSwarm, 1)
		return RunOut{End: "done"}, err
	}
	fx.run(model.FoundryFindingsFull)
	assert.Equal(t, capMicros, fx.db.reserved[0].Cap)
}

// Money the month does not have skips model work only: the finding the detector made publishes, and the reservation says why.
func TestMonthExhaustedSkipsOnlyModelWork(t *testing.T) {
	fx := breaksFixture(t)
	fx.db.reserveStop = model.FoundryFindingsSpendMonth
	s := withSwarm(fx, &scriptedSwarm{})
	var refusal error
	s.run = func(ctx context.Context, env Env, in RunIn) (RunOut, error) {
		_, refusal = env.Ledger.Reserve(ctx, model.FoundryFindingsSwarm, 2_000_000)
		return RunOut{End: "starved", Starved: "agent: month cap"}, nil
	}
	end := fx.run(model.FoundryFindingsFull)
	var capErr *CapError
	require.ErrorAs(t, refusal, &capErr)
	assert.Equal(t, model.FoundryFindingsSpendMonth, capErr.Stop)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status)
	assert.Len(t, fx.db.written(), 1, "the detector's insight is unaffected")
	assert.Equal(t, reasonBudget, end.AgentReason)
	assert.Contains(t, string(end.Coverage), "agent: month cap")
	assert.Zero(t, end.USDMicros)
}

func TestSwarmFailureIsAPausedModelHalfNotAFailedRun(t *testing.T) {
	fx := breaksFixture(t)
	s := withSwarm(fx, &scriptedSwarm{})
	s.run = func(context.Context, Env, RunIn) (RunOut, error) { return RunOut{}, errors.New("the provider is down") }
	end := fx.run(model.FoundryFindingsFull)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	assert.Equal(t, model.FoundryFindingsAgentPaused, *end.Agent)
	assert.Equal(t, reasonUnavailable, end.AgentReason)
	assert.Len(t, fx.db.written(), 1)
}

func TestSwarmReadsEndTheRunLikeTheRunsOwn(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		status model.FoundryFindingsRunStatus
	}{
		"people take the database": {&ReadError{Why: ReadBusy}, model.FoundryFindingsDeferred},
		"the database pauses":      {&ReadError{Why: ReadPaused}, model.FoundryFindingsPaused},
		"the load moved":           {ErrStale, model.FoundryFindingsIncomplete},
	} {
		t.Run(name, func(t *testing.T) {
			fx := breaksFixture(t)
			s := withSwarm(fx, &scriptedSwarm{})
			s.run = func(context.Context, Env, RunIn) (RunOut, error) { return RunOut{}, tc.err }
			end := fx.run(model.FoundryFindingsFull)
			assert.Equal(t, tc.status, end.Status)
			assert.Empty(t, fx.db.written(), "nothing is published from a run that ended")
		})
	}
}

func TestSwarmRunsOnceADayAndOnlyForNewSignals(t *testing.T) {
	t.Run("a second run the same day does not ask again", func(t *testing.T) {
		fx := breaksFixture(t)
		s := withSwarm(fx, &scriptedSwarm{})
		fx.run(model.FoundryFindingsFull)
		end := fx.run(model.FoundryFindingsFull)
		assert.Equal(t, 1, s.runs)
		assert.Equal(t, reasonRanToday, end.AgentReason)
		assert.Equal(t, model.FoundryFindingsAgentSkipped, *end.Agent)
	})
	t.Run("another replica's run today counts: the store says so", func(t *testing.T) {
		fx := breaksFixture(t)
		s := withSwarm(fx, &scriptedSwarm{})
		fx.db.agentRan = true
		end := fx.run(model.FoundryFindingsFull)
		assert.Zero(t, s.runs)
		assert.Equal(t, reasonRanToday, end.AgentReason)
	})
	t.Run("a run that failed after the swarm began still spent the day's", func(t *testing.T) {
		fx := breaksFixture(t)
		s := withSwarm(fx, &scriptedSwarm{})
		s.run = func(context.Context, Env, RunIn) (RunOut, error) { return RunOut{}, ErrStale }
		end := fx.run(model.FoundryFindingsFull)
		require.NotNil(t, end.Agent)
		assert.Equal(t, model.FoundryFindingsAgentRan, *end.Agent, "the record says the swarm ran")
		assert.True(t, fx.db.agentRan)
	})
	t.Run("a signal nothing moved is not new", func(t *testing.T) {
		first := breaksFixture(t)
		first.run(model.FoundryFindingsFull)
		w := only(t, first.db.written())
		fx := breaksFixture(t)
		s := withSwarm(fx, &scriptedSwarm{})
		fx.db.states = append(fx.db.states, model.FoundryFindingsState{Fingerprint: w.Fingerprint, Kind: w.Kind, Family: w.Family, Status: model.FindingNew{}, Magnitude: w.Magnitude})
		end := fx.run(model.FoundryFindingsFull)
		assert.Zero(t, s.runs)
		assert.Equal(t, reasonNoSignals, end.AgentReason)
	})
	t.Run("switched off for the deployment or the workspace", func(t *testing.T) {
		for name, set := range map[string]func(*fixture){
			"deployment": func(fx *fixture) { fx.r.cfg.Agent.Enabled = false },
			"workspace":  func(fx *fixture) { fx.db.settings.AgentEnabled = false },
		} {
			fx := breaksFixture(t)
			s := withSwarm(fx, &scriptedSwarm{})
			set(fx)
			end := fx.run(model.FoundryFindingsFull)
			assert.Zero(t, s.runs, name)
			assert.Equal(t, reasonSwitchedOff, end.AgentReason, name)
		}
	})
	t.Run("a recheck run asks no model", func(t *testing.T) {
		fx := breaksFixture(t)
		s := withSwarm(fx, &scriptedSwarm{})
		fx.db.states = nil
		// open identities are the recheck's selection: with none open it reads only the catalogue
		fx.run(model.FoundryFindingsRecheck)
		assert.Zero(t, s.runs)
	})
}

// The notebook the model half writes to counts against the same caps as the history tests'.
func TestSwarmNotebookRegistersAndRefuses(t *testing.T) {
	fx := breaksFixture(t)
	s := withSwarm(fx, &scriptedSwarm{})
	var got []error
	s.run = func(ctx context.Context, env Env, in RunIn) (RunOut, error) {
		h := findings.Hypothesis{Fingerprint: "hyp-1", Origin: findings.HypLens{Lens: "risk"}, Test: model.SeriesTrend{Series: "s1", Dir: model.DirUp}}
		got = append(got, env.Notebook.Register(ctx, h))
		got = append(got, env.Notebook.Register(ctx, h))
		entries, err := env.Notebook.Entries(ctx, nil)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, "watching", entries[0].State)
		return RunOut{End: "done"}, nil
	}
	fx.run(model.FoundryFindingsFull)
	require.Len(t, got, 2)
	assert.NoError(t, got[0])
	assert.ErrorIs(t, got[1], findings.ErrExists)
	require.NotEmpty(t, fx.db.hypSaved)
	var saved bool
	for _, r := range fx.db.hypSaved[0] {
		saved = saved || r.Fingerprint == "hyp-1" && r.Origin == "lens" && r.Lens == "risk"
	}
	assert.True(t, saved, "the registration is saved once the findings are published")
}

func time2026Oct1() time.Time { return time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC) }
