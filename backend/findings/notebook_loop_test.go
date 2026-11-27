package findings

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// loopResult is what one golden series did in the notebook, day by day.
type loopResult struct {
	registered, promoted int // the day index, or -1
	dropped              model.HypDropReason
	candidate            *Candidate
	run                  Run
	hyp                  Hypothesis
	track                Track
}

// driveNotebook replays a golden series through the whole path a run takes: Record, drift test, BH
// registration, Notebook.Register, then at each checkpoint SeriesLook and Step, and on promotion
// Promote and the gate.
func driveNotebook(t *testing.T, s goldenSeries, gate bool, lastRegDay ...int) loopResult {
	t.Helper()
	res := loopResult{registered: -1, promoted: -1}
	tr := Track{Identity: s.Name, Point: "value", Unit: UnitPercent{}}
	start := dayOf(s.Start)
	var nb Notebook
	for i, v := range s.Values {
		d := start + Day(i)
		var splits []Day
		if res.registered >= 0 {
			splits = []Day{start + Day(res.registered)}
		}
		var err error
		tr, _, err = tr.Record(Sample{Day: d, Value: v, Load: LoadState{LoadID: "l", Rev: uint64(i + 1)}, Basis: "b"}, d, splits)
		require.NoError(t, err)
		now := d.Time()
		if res.registered < 0 {
			if i < DriftMinDays || (len(lastRegDay) > 0 && i > lastRegDay[0]) {
				continue
			}
			tested, err := tr.Tested(d)
			if err != nil {
				continue
			}
			regs, err := Register([]Tested{tested}, nil)
			require.NoError(t, err)
			if len(regs) != 1 {
				continue
			}
			h := Hypothesis{Fingerprint: regs[0].Series, Origin: HypDetector{}, Test: regs[0].Test,
				Registered: Registered{At: now, Load: LoadState{LoadID: "l", Rev: uint64(i + 1)}, Point: d}}
			nb2, err := nb.Register(h, now)
			if err != nil {
				continue // a shift that could never promote: not registered
			}
			nb, res.registered = nb2, i
			continue
		}
		h := nb.Hyps[0]
		if _, ok := h.State.(model.HypWatching); !ok {
			break
		}
		if _, ok := h.NextLook(tr.History, d); !ok {
			continue
		}
		look, err := h.SeriesLook(tr.History, d, LoadState{LoadID: "l", Rev: uint64(i + 1)})
		require.NoError(t, err)
		h, ev := Step(h, look, now)
		nb = nb.Replace(h)
		switch ev := ev.(type) {
		case StepDrop:
			res.dropped = ev.Reason
		case StepPromote:
			res.promoted = i
			res.hyp, res.track = h, tr
			if gate {
				m := measure("holds|late_payer|Invoice", model.FamilyFlags, []string{"Invoice"}, countAnswer(60), newState, d)
				f := newFixture()
				f.cur[m.Key] = m
				f.histories = map[string]History{tr.ID(): tr.History}
				run := f.run()
				run.AskedOn = d
				run.History[tr.ID()] = HistoryAnswer(tr.ID(), tr.History)
				cand, err := Promote(PromoteIn{Hyp: h, SeriesID: tr.ID(), History: tr.History, Measure: m, Run: run})
				require.NoError(t, err)
				res.candidate, res.run = &cand, run
			}
		}
		if res.promoted >= 0 {
			break
		}
	}
	if len(nb.Hyps) > 0 {
		res.hyp = nb.Hyps[0]
	}
	res.track = tr
	return res
}

func TestNotebookPromotesPlantedDrifts(t *testing.T) {
	for name, tc := range map[string]struct {
		file   string
		series int
	}{"P15": {"acme-p15.json", 0}, "E1": {"vc-e1.json", 0}} {
		t.Run(name, func(t *testing.T) {
			s := loadGolden(t, tc.file).Series[tc.series]
			r := driveNotebook(t, s, true)
			require.GreaterOrEqual(t, r.registered, 0, "registered")
			require.LessOrEqual(t, r.registered, 28, "by day 28")
			require.GreaterOrEqual(t, r.promoted, 0, "promoted at a checkpoint")
			require.Equal(t, r.registered+14, r.promoted, "at the 14-new-point checkpoint")
			require.NotNil(t, r.candidate)
			v := Gate(*r.candidate, r.run)
			require.IsType(t, Verified{}, v, "%+v", v)
			require.Equal(t, 14, r.candidate.NewPoints)
		})
	}
}

func TestNotebookNullsPromoteAtMostOnceInTwoHundred(t *testing.T) {
	// the plan's null fixture: registration is looked at in the first run that can test (day 28); the
	// hundred random walks are real drifts now and then, which is what the one in 200 allows for
	percent := loadGolden(t, "null/percent.json")
	promoted, registered, promotedLate := 0, 0, 0
	for _, s := range percent.Series {
		if r := driveNotebook(t, s, false, DriftMinDays); r.promoted >= 0 {
			promoted++
		}
		r := driveNotebook(t, s, false) // registering on any later day too: every extra run is another look
		if r.registered >= 0 {
			registered++
		}
		if r.promoted >= 0 {
			promotedLate++
		}
	}
	t.Logf("nulls: %d promoted registering on day 28; %d of %d registered and %d promoted registering on any day", promoted, registered, len(percent.Series), promotedLate)
	require.LessOrEqual(t, promoted, 1)
	require.LessOrEqual(t, promotedLate, 2, "a flat series never promotes; only a random walk that really drifted does")
	seq := loadGolden(t, "null/sequential.json")
	for _, s := range seq.Series {
		r := driveNotebook(t, s, false)
		require.Equal(t, -1, r.promoted, "%s: 180 days of checkpoints on a flat series", s.Name)
	}
	e1 := loadGolden(t, "vc-e1.json").Series[1]
	require.Equal(t, -1, driveNotebook(t, e1, false).promoted, "E1-null never")
}

func TestNotebookSeriesResetAndDismissal(t *testing.T) {
	s := loadGolden(t, "acme-p15.json").Series[0]
	r := driveNotebook(t, s, false)
	require.GreaterOrEqual(t, r.promoted, 0)
	h, tr := r.hyp, r.track
	h = h.Promoted("fp", tr.History.Points()[tr.History.Len()-1].Day.Time())

	t.Run("a basis change drops it SeriesReset", func(t *testing.T) {
		last := tr.History.Points()[tr.History.Len()-1].Day
		tr2, rec, err := tr.Record(Sample{Day: last + 1, Value: 0.1, Load: LoadState{LoadID: "l", Rev: 99}, Basis: "another"}, last+1, nil)
		require.NoError(t, err)
		require.Equal(t, Reset, rec)
		require.Equal(t, 1, tr2.History.Len())
		rc, drop := EmergingCheck(h, tr2.History, rec == Reset)
		require.Equal(t, Lost{model.StaleNotMeasurable{}}, rc.Event)
		require.Equal(t, model.DropSeriesReset, *drop)
		nb := Notebook{Hyps: []Hypothesis{h}}.Replace(h.Dropped(*drop, last.Time()))
		require.Equal(t, model.HypDropped{Reason: model.DropSeriesReset, At: last.Time()}, nb.Hyps[0].State)
	})
	t.Run("a dismissed hypothesis is still re-tested, for free, and never registered again", func(t *testing.T) {
		d := h.Dismissed(0.3, tr.History.Points()[0].Day.Time())
		fresh := d
		fresh.Taken = 0
		_, ok := fresh.NextLook(tr.History, tr.History.Points()[tr.History.Len()-1].Day)
		require.True(t, ok, "its look is a read of its own stored points, never of the graph")
		_, err0 := fresh.SeriesLook(tr.History, tr.History.Points()[tr.History.Len()-1].Day, newState)
		require.NoError(t, err0)
		after, ev := Step(d, Look{Outcome: Held{P: 1e-9}, Checkpoint: true}, t0)
		require.IsType(t, StepNone{}, ev, "code never promotes a dismissed hypothesis")
		require.Equal(t, d, after)
		_, err := Notebook{Hyps: []Hypothesis{d}}.Register(d, t0)
		require.ErrorIs(t, err, ErrDismissed)
	})
	t.Run("180 days unpromoted expire it", func(t *testing.T) {
		w := h
		w.State = model.HypWatching{}
		_, ev := Step(w, Look{Outcome: FailedEval{P: 0.5}}, w.Registered.At.AddDate(0, 0, 181))
		require.Equal(t, StepDrop{model.DropExpired}, ev)
	})
}
