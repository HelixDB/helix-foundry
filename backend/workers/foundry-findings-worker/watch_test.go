package foundryfindingsworker

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func watchRow(t *testing.T, n int, registeredAt time.Time, evals []findings.Look) model.FoundryFindingsHypothesis {
	t.Helper()
	spec := findings.WatchSpec{
		Reads: []json.RawMessage{json.RawMessage(`{"query":` + countQuery("Invoice", fmt.Sprintf("watch%d", n)) + `}`)},
		Dated: findings.DatedProp{Type: "Invoice", Prop: "issued_on"},
		Claims: []findings.Named[findings.Claim]{{ID: "c1", V: findings.MinSupport{N: findings.Ref{E: "w1", Pointer: "/result/count"},
			AtLeast: findings.Const{Name: "n_min", V: findings.NumInt(30)}}}},
		Template: "no.such.template",
	}
	test, err := spec.Marshal()
	require.NoError(t, err)
	h := findings.Hypothesis{
		Fingerprint: fmt.Sprintf("watch-%02d", n), Origin: findings.HypLens{Lens: "risk"}, Test: test, State: model.HypWatching{}, Evals: evals,
		Registered: findings.Registered{At: registeredAt, Load: findings.LoadState{LoadID: loadID, Rev: 6}, Point: findings.DayOf(registeredAt)},
	}
	return rowFromHyp(h, nil, testNow)
}

// answerWatch answers every watch read with a count.
func (fx *fixture) answerWatch(count int) {
	inner := fx.read.answerFn
	fx.read.answerFn = func(item string) (string, bool) {
		if strings.Contains(item, `"issued_on"`) && strings.Contains(item, `"watch`) {
			return countAnswer(count), true
		}
		return inner(item)
	}
}

// A Watch's reads are limited to records dated after its registration, so the past cannot hold the claim again.
func TestWatchIsEvaluatedOnDataAfterItsRegistration(t *testing.T) {
	fx := breaksFixture(t)
	fx.setAnswer(breaksIdentity, countAnswer(2))
	fx.answerWatch(45)
	reg := testNow.AddDate(0, 0, -3)
	fx.db.hypotheses = []model.FoundryFindingsHypothesis{watchRow(t, 1, reg, nil)}
	fx.run(model.FoundryFindingsFull)

	var restricted bool
	for _, it := range fx.read.itemsRead() {
		if strings.Contains(it, `"watch1"`) {
			restricted = strings.Contains(it, `"prop":"issued_on"`) && strings.Contains(it, `"op":"\u003e"`) || strings.Contains(it, `"op":">"`)
			assert.Contains(t, it, findings.DayOf(reg).String(), "after the day it was registered")
		}
	}
	assert.True(t, restricted)
	h, err := hypFromRow(savedHyps(fx)["watch-01"])
	require.NoError(t, err)
	require.Len(t, h.Evals, 1)
	assert.IsType(t, findings.Held{}, h.Evals[0].Outcome)
	assert.IsType(t, model.HypWatching{}, h.State, "one look is not enough")
}

func TestWatchLooksFailOrGoUnmeasured(t *testing.T) {
	reg := testNow.AddDate(0, 0, -3)
	t.Run("too few new records: failed", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer(breaksIdentity, countAnswer(2))
		fx.answerWatch(5)
		fx.db.hypotheses = []model.FoundryFindingsHypothesis{watchRow(t, 1, reg, nil)}
		fx.run(model.FoundryFindingsFull)
		h, _ := hypFromRow(savedHyps(fx)["watch-01"])
		require.Len(t, h.Evals, 1)
		assert.IsType(t, findings.FailedEval{}, h.Evals[0].Outcome)
	})
	t.Run("a read that fails is unmeasured, never failed", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer(breaksIdentity, countAnswer(2))
		fx.read.errs[compact(`{"query":`+countQuery("Invoice", "watch1")+`}`)] = `{"code":"budget","message":"x","limit":1}`
		inner := fx.read.answerFn
		fx.read.answerFn = func(item string) (string, bool) {
			if strings.Contains(item, `"watch1"`) {
				return "", false // no answer: the table's error stands
			}
			return inner(item)
		}
		fx.db.hypotheses = []model.FoundryFindingsHypothesis{watchRow(t, 1, reg, nil)}
		fx.run(model.FoundryFindingsFull)
		// the restricted read is another read than the one the error is scripted for: it fails as invalid
		h, _ := hypFromRow(savedHyps(fx)["watch-01"])
		require.Len(t, h.Evals, 1)
		assert.IsType(t, findings.NotMeasured{}, h.Evals[0].Outcome)
	})
	t.Run("three unmeasured looks in a row: unreadable", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer(breaksIdentity, countAnswer(2))
		skip := func(d int) findings.Look {
			return findings.Look{Day: findings.DayOf(testNow).Add(-d), Outcome: findings.NotMeasured{Skip: model.SkipBudget{}}}
		}
		fx.db.hypotheses = []model.FoundryFindingsHypothesis{watchRow(t, 1, reg, []findings.Look{skip(2), skip(1)})}
		fx.run(model.FoundryFindingsFull) // the read is not scripted: unmeasured again
		dropped, ok := savedHyps(fx)["watch-01"].State.(model.HypDropped)
		require.True(t, ok)
		assert.Equal(t, model.DropUnreadable, dropped.Reason)
	})
	t.Run("a spent day is unmeasured and the run goes on", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer(breaksIdentity, countAnswer(2))
		fx.db.hypotheses = []model.FoundryFindingsHypothesis{watchRow(t, 1, reg, nil)}
		fx.db.requestsDay = DailyHelixRequests - 3 // the catalogue and the measures spend it
		fx.read.helix = 2
		end := fx.run(model.FoundryFindingsFull)
		assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	})
}

// Held on two looks at least 14 days apart, a Watch is promoted: its candidate goes through the gate, which here refuses
// its text, so the hypothesis keeps watching and the run says so.
func TestWatchPromotionThroughTheGate(t *testing.T) {
	fx := breaksFixture(t)
	fx.setAnswer(breaksIdentity, countAnswer(2))
	fx.answerWatch(45)
	reg := testNow.AddDate(0, 0, -20)
	earlier := []findings.Look{{Day: findings.DayOf(testNow).Add(-15), Outcome: findings.Held{}}}
	fx.db.hypotheses = []model.FoundryFindingsHypothesis{watchRow(t, 1, reg, earlier)}
	end := fx.run(model.FoundryFindingsFull)
	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	assert.NotEmpty(t, cov.Rejected, "the candidate was gated")
	h, _ := hypFromRow(savedHyps(fx)["watch-01"])
	assert.IsType(t, model.HypWatching{}, h.State)
	assert.Empty(t, fx.db.written())
}

// At most 20 Watch evaluations a run.
func TestWatchEvaluationsAreBoundedPerRun(t *testing.T) {
	fx := breaksFixture(t)
	fx.setAnswer(breaksIdentity, countAnswer(2))
	fx.answerWatch(45)
	var rows []model.FoundryFindingsHypothesis
	for i := 0; i < 25; i++ {
		rows = append(rows, watchRow(t, i, testNow.AddDate(0, 0, -3), nil))
	}
	fx.db.hypotheses = rows
	fx.run(model.FoundryFindingsFull)
	looked := 0
	for _, h := range savedHyps(fx) {
		if got, _ := hypFromRow(h); len(got.Evals) > 0 {
			looked++
		}
	}
	assert.Equal(t, MaxWatchEvals, looked)
}
