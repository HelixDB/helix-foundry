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

// familyResult is what a whole ontology's histories did in one notebook.
type familyResult struct {
	registered map[string]int       // series -> day index of registration
	promoted   map[string]int       // series -> day index of promotion
	looks      map[string][]float64 // series -> p of each checkpoint look
}

// driveFamily replays a real run's flow over a whole ontology: each day every series is tested together
// (Benjamini–Hochberg over the family, at most DriftMaxRegistered a run, none for a series already watched),
// registrations enter one notebook, and every watching hypothesis takes its checkpoint looks. from is the
// first day a series may register on.
func driveFamily(t *testing.T, series []goldenSeries, from int) familyResult {
	t.Helper()
	res := familyResult{registered: map[string]int{}, promoted: map[string]int{}, looks: map[string][]float64{}}
	tracks := make([]Track, len(series))
	byID := map[string]int{}
	for i, s := range series {
		tracks[i] = Track{Identity: s.Name, Point: "value", Unit: UnitPercent{}}
		byID[tracks[i].ID()] = i
	}
	var nb Notebook
	for i := range series[0].Values {
		d := dayOf(series[0].Start) + Day(i)
		now := d.Time()
		var tested []Tested
		for k, s := range series {
			var splits []Day
			if r, ok := res.registered[s.Name]; ok {
				splits = []Day{dayOf(s.Start) + Day(r)}
			}
			var err error
			tracks[k], _, err = tracks[k].Record(Sample{Day: d, Value: s.Values[i], Load: LoadState{LoadID: "l", Rev: uint64(i + 1)}, Basis: "b"}, d, splits)
			require.NoError(t, err)
			if _, watched := res.registered[s.Name]; watched || i < from {
				continue
			}
			if tt, err := tracks[k].Tested(d); err == nil {
				tested = append(tested, tt)
			}
		}
		if len(tested) > 0 {
			regs, err := Register(tested, nil)
			require.NoError(t, err)
			for _, r := range regs {
				k := byID[r.Series]
				h := Hypothesis{Fingerprint: r.Series, Origin: HypDetector{}, Test: r.Test, Registered: Registered{At: now, Load: LoadState{LoadID: "l", Rev: uint64(i + 1)}, Point: d}}
				if nb2, err := nb.Register(h, now); err == nil {
					nb, res.registered[series[k].Name] = nb2, i
				}
			}
		}
		for _, h := range nb.Watching() {
			k := byID[h.Fingerprint]
			if _, ok := h.NextLook(tracks[k].History, d); !ok {
				continue
			}
			look, err := h.SeriesLook(tracks[k].History, d, LoadState{LoadID: "l", Rev: uint64(i + 1)})
			require.NoError(t, err)
			switch o := look.Outcome.(type) {
			case Held:
				res.looks[series[k].Name] = append(res.looks[series[k].Name], o.P)
			case FailedEval:
				res.looks[series[k].Name] = append(res.looks[series[k].Name], o.P)
			}
			h2, ev := Step(h, look, now)
			nb = nb.Replace(h2)
			if _, ok := ev.(StepPromote); ok {
				res.promoted[series[k].Name] = i
				nb = nb.Replace(h2.Promoted("fp", now))
			}
		}
	}
	return res
}

// The plan's null gate (§14): at most one promotion in 200 null histories, over 180 days of sequential
// checkpoints. It is run as a real run is (driveFamily), and a series may register on any day, not only the
// first it can be tested. Persistence is read off the whole stored series (persist.go): the window of the
// looks alone is too short to see that a random walk is one. The evidence is in ledger/foundry-core.md,
// "Null gate".
func TestNotebookNullsPromoteAtMostOnceInTwoHundred(t *testing.T) {
	percent := loadGolden(t, "null/percent.json")
	first := driveFamily(t, percent.Series, DriftMinDays)
	anyDay := driveFamily(t, percent.Series, 0)
	t.Logf("nulls: registering from day 28: %d registered, %d promoted %v; from any day: %d registered, %d promoted %v",
		len(first.registered), len(first.promoted), first.promoted, len(anyDay.registered), len(anyDay.promoted), anyDay.promoted)
	require.LessOrEqual(t, len(first.promoted), 1)
	require.LessOrEqual(t, len(anyDay.promoted), 1)
	for name := range anyDay.promoted {
		require.Contains(t, name, "walk", "a flat series never promotes")
	}

	// 20 flat sequences over 180 days, all tested together from day 28
	seq := loadGolden(t, "null/sequential.json")
	require.Empty(t, driveFamily(t, seq.Series, DriftMinDays).promoted)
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
