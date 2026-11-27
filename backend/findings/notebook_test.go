package findings

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

var t0 = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)

func hyp(fp string, test model.HypTest, goal *GoalID, origin HypOrigin) Hypothesis {
	return Hypothesis{Fingerprint: fp, GoalID: goal, Origin: origin, Test: test, Registered: Registered{At: t0, Point: DayOf(t0)}, State: model.HypWatching{}}
}

func seriesHyp(fp string) Hypothesis {
	return hyp(fp, model.SeriesTrend{Series: fp, Dir: model.DirUp}, nil, HypDetector{})
}

func watchHyp(fp string, goal *GoalID) Hypothesis {
	return hyp(fp, model.WatchTest{Spec: []byte(`{}`)}, goal, HypLens{Lens: "risk"})
}

func look(day string, o EvalOutcome, checkpoint bool) Look {
	return Look{Day: MustDay(day), Load: newState, Outcome: o, Checkpoint: checkpoint}
}

func TestStepSeriesCheckpoints(t *testing.T) {
	now := t0.AddDate(0, 0, 20)
	t.Run("a held checkpoint promotes", func(t *testing.T) {
		h, ev := Step(seriesHyp("s1"), look("2026-09-20", Held{P: 1e-5}, true), now)
		require.IsType(t, StepPromote{}, ev)
		require.IsType(t, model.HypWatching{}, h.State, "code promotes after the gate: the state is still watching")
		require.Equal(t, 1, h.Taken)
		done := h.Promoted("fp", now)
		require.Equal(t, model.HypEmerging{Finding: "fp", At: now}, done.State)
	})
	t.Run("a futile first look drops it", func(t *testing.T) {
		h, ev := Step(seriesHyp("s1"), look("2026-09-20", FailedEval{P: 0.6, Futile: true}, true), now)
		require.Equal(t, StepDrop{model.DropFutile}, ev)
		require.Equal(t, model.HypDropped{Reason: model.DropFutile, At: now}, h.State)
	})
	t.Run("a failed look that is not futile waits for the next", func(t *testing.T) {
		h, ev := Step(seriesHyp("s1"), look("2026-09-20", FailedEval{P: 0.1}, true), now)
		require.IsType(t, StepNone{}, ev)
		h, ev = Step(h, look("2026-10-01", FailedEval{P: 0.1}, true), now)
		require.IsType(t, StepNone{}, ev)
		_, ev = Step(h, look("2026-10-20", FailedEval{P: 0.1}, true), now)
		require.Equal(t, StepDrop{model.DropFailed}, ev, "after the last checkpoint")
	})
	t.Run("a futile second look is not futility", func(t *testing.T) {
		h, _ := Step(seriesHyp("s1"), look("2026-09-20", FailedEval{P: 0.1}, true), now)
		_, ev := Step(h, look("2026-10-01", FailedEval{P: 0.6, Futile: true}, true), now)
		require.IsType(t, StepNone{}, ev)
	})
	t.Run("a look that is not a checkpoint changes nothing", func(t *testing.T) {
		_, ev := Step(seriesHyp("s1"), look("2026-09-20", Held{P: 1e-9}, false), now)
		require.IsType(t, StepNone{}, ev)
	})
	t.Run("three unmeasured looks in a row are unreadable", func(t *testing.T) {
		h := seriesHyp("s1")
		var ev StepEvent
		for i := 0; i < 3; i++ {
			h, ev = Step(h, look("2026-09-20", NotMeasured{Skip: model.SkipBudget{}}, false), now)
		}
		require.Equal(t, StepDrop{model.DropUnreadable}, ev)
	})
	t.Run("a measured look breaks the run of unmeasured ones", func(t *testing.T) {
		h := seriesHyp("s1")
		var ev StepEvent
		for _, o := range []EvalOutcome{NotMeasured{}, NotMeasured{}, FailedEval{P: 0.5}, NotMeasured{}} {
			h, ev = Step(h, look("2026-09-20", o, false), now)
		}
		require.IsType(t, StepNone{}, ev)
	})
	t.Run("180 days unpromoted expire it", func(t *testing.T) {
		_, ev := Step(seriesHyp("s1"), look("2027-03-01", FailedEval{P: 0.5}, false), t0.AddDate(0, 0, 181))
		require.Equal(t, StepDrop{model.DropExpired}, ev)
	})
	t.Run("a hypothesis that is not watching takes no look", func(t *testing.T) {
		h := seriesHyp("s1").Dropped(model.DropFaded, now)
		h2, ev := Step(h, look("2026-09-20", Held{}, true), now)
		require.IsType(t, StepNone{}, ev)
		require.Equal(t, h, h2)
	})
	t.Run("the ring keeps 16", func(t *testing.T) {
		h := seriesHyp("s1")
		for i := 0; i < 20; i++ {
			h, _ = Step(h, look("2026-09-20", FailedEval{P: 0.5}, false), now)
		}
		require.Len(t, h.Evals, EvalRing)
	})
}

func TestStepWatch(t *testing.T) {
	now := t0.AddDate(0, 0, 60)
	t.Run("two held looks 14 days apart promote", func(t *testing.T) {
		h := watchHyp("w", nil)
		h, ev := Step(h, look("2026-09-10", Held{}, false), now)
		require.IsType(t, StepNone{}, ev)
		_, ev = Step(h, look("2026-09-20", Held{}, false), now)
		require.IsType(t, StepNone{}, ev, "ten days apart is too close")
		_, ev = Step(h, look("2026-09-25", Held{}, false), now)
		require.IsType(t, StepPromote{}, ev)
	})
	t.Run("a failed look blocks promotion", func(t *testing.T) {
		h := watchHyp("w", nil)
		h, _ = Step(h, look("2026-09-10", Held{}, false), now)
		h, _ = Step(h, look("2026-09-15", FailedEval{}, false), now)
		_, ev := Step(h, look("2026-09-30", Held{}, false), now)
		require.IsType(t, StepNone{}, ev)
	})
	t.Run("two of the last four failed drops it", func(t *testing.T) {
		h := watchHyp("w", nil)
		var ev StepEvent
		for _, o := range []EvalOutcome{FailedEval{}, Held{}, Held{}, FailedEval{}} {
			h, ev = Step(h, look("2026-09-10", o, false), now)
		}
		require.Equal(t, StepDrop{model.DropFailed}, ev)
	})
}

func TestNotebookRegister(t *testing.T) {
	now := t0.AddDate(0, 3, 0)
	g1, g2 := GoalID("g1"), GoalID("g2")
	nb := Notebook{}
	var err error

	t.Run("registering, existing, dismissed and dropped", func(t *testing.T) {
		nb, err = nb.Register(seriesHyp("s1"), now)
		require.NoError(t, err)
		require.Len(t, nb.Hyps, 1)
		_, err = nb.Register(seriesHyp("s1"), now)
		require.ErrorIs(t, err, ErrExists)
		nb.Hyps[0] = nb.Hyps[0].Dismissed(0.4, now)
		_, err = nb.Register(seriesHyp("s1"), now)
		require.ErrorIs(t, err, ErrDismissed)
		nb.Hyps[0] = nb.Hyps[0].Dropped(model.DropFaded, now)
		nb, err = nb.Register(seriesHyp("s1"), now)
		require.NoError(t, err, "a dropped hypothesis is registered again, in place")
		require.Len(t, nb.Hyps, 1)
		require.IsType(t, model.HypWatching{}, nb.Hyps[0].State)
	})
	t.Run("bad hypotheses", func(t *testing.T) {
		_, err := Notebook{}.Register(Hypothesis{}, now)
		require.Error(t, err)
		shift := hyp("sh", model.SeriesShift{Series: "sh", Dir: model.DirUp, Buckets: true, Before: model.HypLevel{Median: 0.1, N: 8}}, nil, HypDetector{})
		_, err = Notebook{}.Register(shift, now)
		require.ErrorIs(t, err, ErrUnpowered, "fewer than 12 earlier points")
		shift.Test = model.SeriesShift{Series: "sh", Dir: model.DirUp, Buckets: true, Before: model.HypLevel{Median: 0.1, N: 24}}
		_, err = Notebook{}.Register(shift, now)
		require.ErrorIs(t, err, ErrUnpowered, "three buckets against 24 can never reach the promotion level")
		shift.Test = model.SeriesShift{Series: "sh", Dir: model.DirUp, Buckets: true, Before: model.HypLevel{Median: 0.1, N: 30}}
		_, err = Notebook{}.Register(shift, now)
		require.NoError(t, err)
		shift.Test = model.SeriesShift{Series: "sh", Dir: model.DirUp, Before: model.HypLevel{Median: 0.1, N: 14}}
		_, err = Notebook{}.Register(shift, now)
		require.NoError(t, err, "fourteen new points have power against fourteen earlier ones")
	})
	t.Run("an ontology holds twenty, a goal five", func(t *testing.T) {
		nb := Notebook{}
		for i := 0; i < WatchingWide; i++ {
			nb, err = nb.Register(seriesHyp("w"+string(rune('a'+i))), now)
			require.NoError(t, err)
		}
		_, err = nb.Register(seriesHyp("zz"), t0)
		require.ErrorIs(t, err, ErrFull, "all are younger than 28 days")
	})
	t.Run("full: the lowest scored old one of the same kind is crowded out", func(t *testing.T) {
		nb := Notebook{}
		for i := 0; i < WatchingPerGoal; i++ {
			h := hyp("g"+string(rune('a'+i)), model.SeriesTrend{Series: "x", Dir: model.DirUp}, &g1, HypDetector{})
			h.Score = float64(i + 1)
			nb, err = nb.Register(h, t0)
			require.NoError(t, err)
		}
		young := hyp("new", model.SeriesTrend{Series: "x", Dir: model.DirUp}, &g1, HypDetector{})
		_, err = nb.Register(young, t0.AddDate(0, 0, 10))
		require.ErrorIs(t, err, ErrFull, "none is 28 days old")
		nb, err = nb.Register(young, t0.AddDate(0, 0, 40))
		require.NoError(t, err)
		require.Equal(t, model.HypDropped{Reason: model.DropCrowdedOut, At: t0.AddDate(0, 0, 40)}, nb.Hyps[0].State, "the lowest score")
		// another goal has its own five
		other := hyp("o1", model.SeriesTrend{Series: "x", Dir: model.DirUp}, &g2, HypDetector{})
		nb, err = nb.Register(other, t0.AddDate(0, 0, 40))
		require.NoError(t, err)
	})
	t.Run("a Watch holds two of a goal's five and never crowds out a series hypothesis", func(t *testing.T) {
		nb := Notebook{}
		for i := 0; i < 2; i++ {
			nb, err = nb.Register(watchHyp("w"+string(rune('a'+i)), &g1), t0)
			require.NoError(t, err)
		}
		_, err = nb.Register(watchHyp("wz", &g1), t0.AddDate(0, 0, 90))
		require.NoError(t, err, "a Watch crowds out an old Watch")
		for i := 0; i < 3; i++ {
			nb, err = nb.Register(hyp("s"+string(rune('a'+i)), model.SeriesTrend{Series: "x", Dir: model.DirUp}, &g1, HypDetector{}), t0)
			require.NoError(t, err)
		}
		_, err = nb.Register(watchHyp("wq", &g1), t0.AddDate(0, 0, 200))
		require.NoError(t, err, "its two Watch slots are still its own to crowd out")
		full := Notebook{}
		for i := 0; i < WatchingPerGoal; i++ {
			full, _ = full.Register(hyp("s"+string(rune('a'+i)), model.SeriesTrend{Series: "x", Dir: model.DirUp}, &g1, HypDetector{}), t0)
		}
		_, err = full.Register(watchHyp("wq", &g1), t0.AddDate(0, 0, 200))
		require.ErrorIs(t, err, ErrFull)
	})
	t.Run("watching, replace and capacity", func(t *testing.T) {
		nb := Notebook{}
		nb, _ = nb.Register(seriesHyp("a"), t0)
		older := seriesHyp("b")
		older.Registered.At = t0.AddDate(0, 0, -3)
		nb, _ = nb.Register(older, t0)
		w := nb.Watching()
		require.Len(t, w, 2)
		require.Equal(t, "b", w[0].Fingerprint, "oldest first")
		nb = nb.Replace(w[0].Dropped(model.DropFaded, t0))
		require.Len(t, nb.Watching(), 1)
		require.Equal(t, 70, NotebookCapacity())
		require.Equal(t, 14, Checkpoint(0))
		require.Equal(t, 56, Checkpoint(2))
	})
}

func hist(days int, f func(i int) float64) History {
	var pts []Point
	for i := 0; i < days; i++ {
		pts = append(pts, Point{Day: today.Add(i - days + 1), N: 1, Mean: f(i)})
	}
	h, err := NewHistory(pts)
	if err != nil {
		panic(err)
	}
	return h
}

func TestSeriesLook(t *testing.T) {
	// 20 flat points, then 14 rising: registered at the 20th
	h := hist(34, func(i int) float64 {
		if i < 20 {
			return 0.10
		}
		return 0.10 + 0.003*float64(i-19) + 0.001*float64(1-2*(i%2)) // alternating noise: no serial correlation to inflate by
	})
	reg := Registered{At: today.Add(-14).Time(), Point: today.Add(-14)}
	trend := Hypothesis{Fingerprint: "s", Origin: HypDetector{}, Test: model.SeriesTrend{Series: "s", Dir: model.DirUp}, Registered: reg, State: model.HypWatching{}}
	n, ok := trend.NextLook(h, today)
	require.True(t, ok)
	require.Equal(t, 14, n)
	l, err := trend.SeriesLook(h, today, newState)
	require.NoError(t, err)
	require.True(t, l.Checkpoint)
	require.IsType(t, Held{}, l.Outcome)

	t.Run("before the checkpoint", func(t *testing.T) {
		early := trend
		early.Registered = Registered{At: today.Add(-5).Time(), Point: today.Add(-5)}
		_, ok := early.NextLook(h, today)
		require.False(t, ok)
		_, err := early.SeriesLook(h, today, newState)
		require.ErrorIs(t, err, ErrNoLook)
		recent := trend
		recent.Registered = Registered{At: today.Add(-3).Time(), Point: today.Add(-14)}
		_, ok = recent.NextLook(h, today)
		require.False(t, ok, "registered under 14 days ago")
	})
	t.Run("a trend the other way is futile", func(t *testing.T) {
		down := trend
		down.Test = model.SeriesTrend{Series: "s", Dir: model.DirDown}
		l, err := down.SeriesLook(h, today, newState)
		require.NoError(t, err)
		require.True(t, l.Outcome.(FailedEval).Futile)
	})
	t.Run("a flat continuation fails", func(t *testing.T) {
		flat := hist(34, func(i int) float64 { return 0.1 + 0.0001*float64(i%2) })
		l, err := trend.SeriesLook(flat, today, newState)
		require.NoError(t, err)
		require.IsType(t, FailedEval{}, l.Outcome)
	})
	t.Run("a shift", func(t *testing.T) {
		stepped := hist(60, func(i int) float64 {
			if i < 40 {
				return 0.10 + 0.0001*float64(i%3)
			}
			return 0.30 + 0.0001*float64(i%3)
		})
		shift := Hypothesis{Fingerprint: "sh", Origin: HypDetector{}, Registered: Registered{At: today.Add(-20).Time(), Point: today.Add(-20)},
			Test: model.SeriesShift{Series: "sh", Dir: model.DirUp, Before: model.HypLevel{Median: 0.1, N: 40}}, State: model.HypWatching{}}
		shift.Taken = 0
		l, err := shift.SeriesLook(stepped, today, newState)
		require.NoError(t, err)
		require.IsType(t, Held{}, l.Outcome)
		small := shift
		small.Test = model.SeriesShift{Series: "sh", Dir: model.DirUp, Before: model.HypLevel{Median: 0.1, N: 5}}
		_, err = small.SeriesLook(stepped, today, newState)
		require.Error(t, err)
	})
	t.Run("not a series test", func(t *testing.T) {
		_, err := watchHyp("w", nil).SeriesLook(h, today, newState)
		require.Error(t, err)
	})
}
