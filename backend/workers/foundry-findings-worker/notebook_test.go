package foundryfindingsworker

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

const breaksIdentity = "breaks|Invoice|paid_after_issued"

// seriesRow is a stored series of the breaks share, one point a day from days days before the run's day, each value
// from f(day index).
func seriesRow(t *testing.T, days int, f func(i int) float64) model.FoundryFindingsSeries {
	t.Helper()
	var h findings.History
	asked := findings.DayOf(testNow)
	for i := 0; i < days; i++ {
		var err error
		h, err = h.Add(asked.Add(-(days - i)), f(i))
		require.NoError(t, err)
	}
	return model.FoundryFindingsSeries{
		ID: findings.SeriesID(breaksIdentity, ""), OntologyID: ontID, WorkspaceID: wsID, Identity: breaksIdentity, Family: model.FamilyBreaks, Unit: unitPercent,
		Basis: "basis-" + breaksIdentity, Points: h.Encode(), LastLoadID: loadID, LastLoadRev: 6,
	}
}

func ramp(flat int, perDay float64) func(int) float64 {
	return func(i int) float64 {
		if i < flat {
			return 0.05
		}
		return 0.05 + perDay*float64(i-flat)
	}
}

func savedHyps(fx *fixture) map[string]model.FoundryFindingsHypothesis {
	out := map[string]model.FoundryFindingsHypothesis{}
	for _, batch := range fx.db.hypSaved {
		for _, h := range batch {
			out[h.Fingerprint] = h
		}
	}
	return out
}

// A series that held flat and then rose registers a hypothesis; no finding is published from the test itself.
func TestDriftRegistersAHypothesisAndPublishesNothing(t *testing.T) {
	fx := breaksFixture(t)
	fx.setAnswer(breaksIdentity, countAnswer(2)) // nothing for detection to publish today
	fx.db.series = []model.FoundryFindingsSeries{seriesRow(t, 40, ramp(20, 0.004))}
	end := fx.run(model.FoundryFindingsFull)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	hyps := savedHyps(fx)
	require.Len(t, hyps, 1)
	for _, h := range hyps {
		assert.IsType(t, model.HypWatching{}, h.State)
		assert.Equal(t, "detector", h.Origin)
		assert.Equal(t, findings.SeriesID(breaksIdentity, ""), h.SeriesID)
		assert.Equal(t, findings.DayOf(testNow).Add(-1), findings.DayOf(h.RegisteredPoint), "out of sample is after its last point")
		assert.Equal(t, loadID, h.RegisteredLoadID)
	}
	assert.Empty(t, fx.db.written(), "a history test never publishes")
}

// A flat series is not a hypothesis.
func TestFlatSeriesRegistersNothing(t *testing.T) {
	fx := breaksFixture(t)
	fx.setAnswer(breaksIdentity, countAnswer(2))
	fx.db.series = []model.FoundryFindingsSeries{seriesRow(t, 40, func(i int) float64 { return 0.05 + 0.0001*float64(i%2) })}
	fx.run(model.FoundryFindingsFull)
	assert.Empty(t, savedHyps(fx))
}

// A series with an open change or insight on its identity is not registered: the finding says it.
func TestDriftIgnoresAnIdentityWithAnOpenFinding(t *testing.T) {
	first := firstBreaks(t)
	fx := breaksFixture(t)
	fx.open(first, model.OriginDetector, testNow.AddDate(0, 0, -1), 0)
	fx.db.series = []model.FoundryFindingsSeries{seriesRow(t, 40, ramp(20, 0.004))}
	fx.run(model.FoundryFindingsFull)
	assert.Empty(t, savedHyps(fx))
}

func watchingRow(t *testing.T, dir model.FindingDir, registeredAt time.Time, pointOffset int, evals []findings.Look) model.FoundryFindingsHypothesis {
	t.Helper()
	h := findings.Hypothesis{
		Origin: findings.HypDetector{}, Test: model.SeriesTrend{Series: findings.SeriesID(breaksIdentity, ""), Dir: dir},
		Registered: findings.Registered{At: registeredAt, Load: findings.LoadState{LoadID: loadID, Rev: 6}, Point: findings.DayOf(testNow).Add(pointOffset)},
		State:      model.HypWatching{}, Evals: evals,
	}
	fp, err := emergingFingerprint(h)
	require.NoError(t, err)
	h.Fingerprint = fp
	return rowFromHyp(h, nil, testNow)
}

// At its first checkpoint a hypothesis that held out of sample is promoted to an emerging finding through the gate.
func TestSeriesHypothesisPromotesToEmerging(t *testing.T) {
	fx := breaksFixture(t)
	fx.setAnswer(breaksIdentity, countAnswer(2))
	// 60 points: the first 30 flat, then a steady rise; registered after the 40th, so 20 points are new
	fx.db.series = []model.FoundryFindingsSeries{seriesRow(t, 60, ramp(30, 0.004))}
	row := watchingRow(t, model.DirUp, testNow.AddDate(0, 0, -21), -21, nil)
	fx.db.hypotheses = []model.FoundryFindingsHypothesis{row}
	end := fx.run(model.FoundryFindingsFull)
	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)

	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	require.Empty(t, cov.Rejected, "the gate passed it")
	em := only(t, fx.db.written())
	assert.Equal(t, model.FindingEmerging, em.Kind)
	assert.Equal(t, row.Fingerprint, em.Fingerprint, "a series hypothesis' fingerprint is its finding's")
	assert.Equal(t, model.OriginDetector, em.Origin)
	seen, ok := em.Event.(findings.Seen)
	require.True(t, ok)
	assert.IsType(t, findings.Opens{}, seen.Strength)
	proof, err := findings.ParseProof(em.Proof)
	require.NoError(t, err)
	var history, live int
	for _, ev := range proof.Evidence {
		switch ev.At.(type) {
		case findings.AtHistory:
			history++
		case findings.AtLive:
			live++
		}
	}
	assert.Equal(t, 1, history, "the stored points")
	assert.Equal(t, 1, live, "and a live replay of the measure behind them")

	hyps := savedHyps(fx)
	got := hyps[row.Fingerprint]
	assert.IsType(t, model.HypEmerging{}, got.State, "the hypothesis is promoted once its finding is published")
	assert.Contains(t, string(end.Coverage), `"promoted":1`)
}

// A first look that goes the wrong way drops the hypothesis as futile; no finding is made.
func TestSeriesHypothesisFutileDrop(t *testing.T) {
	fx := breaksFixture(t)
	fx.setAnswer(breaksIdentity, countAnswer(2))
	fx.db.series = []model.FoundryFindingsSeries{seriesRow(t, 60, func(i int) float64 {
		if i < 40 {
			return 0.05 + 0.004*float64(i)
		}
		return 0.2 - 0.004*float64(i-40) // after registration it falls
	})}
	row := watchingRow(t, model.DirUp, testNow.AddDate(0, 0, -21), -21, nil)
	fx.db.hypotheses = []model.FoundryFindingsHypothesis{row}
	fx.run(model.FoundryFindingsFull)
	got := savedHyps(fx)[row.Fingerprint]
	dropped, ok := got.State.(model.HypDropped)
	require.True(t, ok, "%T", got.State)
	assert.Equal(t, model.DropFutile, dropped.Reason)
	assert.Empty(t, fx.db.written())
}

// No look before its checkpoint: fewer than 14 new points waits.
func TestNoLookBeforeTheCheckpoint(t *testing.T) {
	fx := breaksFixture(t)
	fx.setAnswer(breaksIdentity, countAnswer(2))
	fx.db.series = []model.FoundryFindingsSeries{seriesRow(t, 60, ramp(30, 0.004))}
	fx.db.hypotheses = []model.FoundryFindingsHypothesis{watchingRow(t, model.DirUp, testNow.AddDate(0, 0, -5), -5, nil)}
	fx.run(model.FoundryFindingsFull)
	assert.Empty(t, savedHyps(fx))
	assert.Empty(t, fx.db.written())
}

// An emerging finding holds while its hypothesis does; once the points flatten it goes stale and the hypothesis fades.
func TestEmergingFindingIsRetestedOnItsHistory(t *testing.T) {
	promoted := func(t *testing.T) (model.FoundryFindingsHypothesis, store.FoundryFindingWrite) {
		fx := breaksFixture(t)
		fx.setAnswer(breaksIdentity, countAnswer(2))
		fx.db.series = []model.FoundryFindingsSeries{seriesRow(t, 60, ramp(30, 0.004))}
		row := watchingRow(t, model.DirUp, testNow.AddDate(0, 0, -21), -21, nil)
		fx.db.hypotheses = []model.FoundryFindingsHypothesis{row}
		fx.run(model.FoundryFindingsFull)
		w := only(t, fx.db.written())
		row.State = model.HypEmerging{Finding: w.Fingerprint, At: testNow}
		return row, w
	}
	row, w := promoted(t)

	t.Run("still rising: seen again with the history now", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer(breaksIdentity, countAnswer(2))
		fx.db.series = []model.FoundryFindingsSeries{seriesRow(t, 60, ramp(30, 0.004))}
		fx.db.hypotheses = []model.FoundryFindingsHypothesis{row}
		f := fx.open(w, model.OriginDetector, testNow.AddDate(0, 0, -1), 0)
		f.Kind = model.FindingEmerging
		fx.run(model.FoundryFindingsFull)
		got, ok := fx.db.written()[w.Fingerprint]
		require.True(t, ok)
		_, seen := got.Event.(findings.Seen)
		assert.True(t, seen)
	})
	t.Run("flat since: not refound, and the hypothesis fades", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer(breaksIdentity, countAnswer(2))
		fx.db.series = []model.FoundryFindingsSeries{seriesRow(t, 60, func(i int) float64 { return 0.05 + 0.0001*float64(i%2) })}
		fx.db.hypotheses = []model.FoundryFindingsHypothesis{row}
		f := fx.open(w, model.OriginDetector, testNow.AddDate(0, 0, -1), 0)
		f.Kind = model.FindingEmerging
		fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleNotRefound{}, lostOf(t, fx, w))
		dropped, ok := savedHyps(fx)[row.Fingerprint].State.(model.HypDropped)
		require.True(t, ok)
		assert.Equal(t, model.DropFaded, dropped.Reason)
	})
	t.Run("the series was reset by a mapping change: not measurable", func(t *testing.T) {
		fx := breaksFixture(t)
		fx.setAnswer(breaksIdentity, countAnswer(2))
		fx.db.hypotheses = []model.FoundryFindingsHypothesis{row} // its series is gone from the store
		f := fx.open(w, model.OriginDetector, testNow.AddDate(0, 0, -1), 0)
		f.Kind = model.FindingEmerging
		fx.run(model.FoundryFindingsFull)
		assert.IsType(t, model.StaleNotMeasurable{}, lostOf(t, fx, w))
		dropped, ok := savedHyps(fx)[row.Fingerprint].State.(model.HypDropped)
		require.True(t, ok)
		assert.Equal(t, model.DropSeriesReset, dropped.Reason)
	})
}

// The notebook's rows and the hypotheses they hold are the same thing, whatever the origin or the test.
func TestHypothesisRowsRoundTrip(t *testing.T) {
	goal := findings.GoalID("g1")
	looks := []findings.Look{
		{Day: findings.MustDay("2026-10-01"), Load: findings.LoadState{LoadID: "l1", Rev: 3}, Outcome: findings.Held{P: 0.001}, Checkpoint: true},
		{Day: findings.MustDay("2026-10-08"), Load: findings.LoadState{LoadID: "l1", Rev: 4}, Outcome: findings.FailedEval{P: 0.4, Futile: true}},
		{Day: findings.MustDay("2026-10-09"), Outcome: findings.NotMeasured{Skip: model.SkipThrottled{}}},
	}
	for name, h := range map[string]findings.Hypothesis{
		"a detector's trend": {Fingerprint: "a", Origin: findings.HypDetector{}, Test: model.SeriesTrend{Series: "s", Dir: model.DirUp}, State: model.HypWatching{}},
		"a lens's shift":     {Fingerprint: "b", Origin: findings.HypLens{Lens: "risk"}, Test: model.SeriesShift{Series: "s", Dir: model.DirDown, Before: model.HypLevel{Median: 0.1, N: 20}}, GoalID: &goal, State: model.HypWatching{}},
		"a hunter's watch":   {Fingerprint: "c", Origin: findings.HypHunter{GoalID: goal}, Test: model.WatchTest{Spec: json.RawMessage(`{}`)}, GoalID: &goal, State: model.HypWatching{}},
	} {
		t.Run(name, func(t *testing.T) {
			h.Evals, h.Registered = looks, findings.Registered{At: testNow, Load: findings.LoadState{LoadID: "l0", Rev: 2}, Point: findings.MustDay("2026-09-30")}
			h.Taken, h.Score = 1, 0.5
			back, err := hypFromRow(rowFromHyp(h, nil, testNow))
			require.NoError(t, err)
			assert.Equal(t, h.Origin, back.Origin)
			assert.Equal(t, h.Test, back.Test)
			assert.Equal(t, h.GoalID, back.GoalID)
			assert.Equal(t, h.Evals, back.Evals)
			assert.Equal(t, h.Registered.Point, back.Registered.Point)
			assert.Equal(t, h.Registered.Load, back.Registered.Load)
			assert.Equal(t, 1, back.Taken)
		})
	}
	_, err := hypFromRow(model.FoundryFindingsHypothesis{Origin: "ghost"})
	assert.Error(t, err)
	_, err = decEvals(json.RawMessage(`[{"day":"2026-10-01","outcome":"maybe"}]`))
	assert.Error(t, err)
}
