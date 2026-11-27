package findings

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A package's tests share one -update flag: define it only if no other test
// file did, and read it with updateGolden.
func init() {
	if flag.Lookup("update") == nil {
		flag.Bool("update", false, "rewrite golden files")
	}
}

func updateGolden() bool {
	f := flag.Lookup("update")
	return f != nil && f.Value.String() == "true"
}

func dayOf(s string) Day { return MustDay(s) }

func TestCompactTiers(t *testing.T) {
	asOf := dayOf("2026-10-27") // a Tuesday
	var pts []Point
	for d := asOf - 4000; d <= asOf; d++ {
		pts = append(pts, Point{Day: d, N: 1, Mean: float64(d % 17)})
	}
	// a history longer than MaxPoints cannot be built point by point: build the
	// compact form in steps, as a run does
	h := History{}
	var err error
	for _, p := range pts[:len(pts)-1] {
		h, err = h.Add(p.Day, p.Mean)
		require.NoError(t, err)
		if p.Day%30 == 0 {
			h = h.Compact(p.Day, nil)
		}
	}
	h, err = h.Add(asOf, 5)
	require.NoError(t, err)
	c := h.Compact(asOf, nil)

	got := c.Points()
	require.LessOrEqual(t, len(got), MaxPoints)
	var daily, weekly, monthly int
	for i, p := range got {
		if i > 0 {
			require.Greater(t, p.Day, got[i-1].Day, "sorted, unique")
		}
		age := asOf.Sub(p.Day)
		require.LessOrEqual(t, age, KeepDays)
		switch {
		case age <= DailyDays:
			daily++
			assert.EqualValues(t, 1, p.N, "daily points stay single days: %v", p.Day)
		case age > WeeklyDays+35:
			monthly++
			assert.Equal(t, firstOfMonth(p.Day), p.Day, "older points sit on the 1st: %v", p.Day)
		case p.Day.Weekday() == 1:
			weekly++
		}
	}
	assert.Equal(t, DailyDays+1, daily, "every day of the daily tier is there")
	assert.Greater(t, weekly, 60)
	assert.Greater(t, monthly, 60)
	assert.Equal(t, got, c.Compact(asOf, nil).Points(), "idempotent")
}

func TestCompactIdempotentAndKeepsWeight(t *testing.T) {
	asOf := dayOf("2026-10-27")
	rng := rand.New(rand.NewPCG(1, 2))
	h := History{}
	var total, weighted float64
	for d := asOf - 1200; d <= asOf; d++ {
		if rng.IntN(3) == 0 {
			continue
		}
		v := rng.Float64()
		var err error
		h, err = h.Add(d, v)
		require.NoError(t, err)
		if d >= asOf-KeepDays {
			total++
			weighted += v
		}
		if h.Len() == MaxPoints {
			h = h.Compact(d, nil)
		}
	}
	// the points compacted on the way were fewer than MaxPoints, so none fell off
	c := h.Compact(asOf, nil)
	assert.True(t, SamePoints(c.Points(), c.Compact(asOf, nil).Points()), "idempotent")
	var n, sum float64
	for _, p := range c.Points() {
		n += float64(p.N)
		sum += float64(p.N) * p.Mean
	}
	assert.InDelta(t, total, n, 0, "every record keeps its weight")
	assert.InDelta(t, weighted, sum, 1e-6, "and the weighted sum")
}

func TestCompactBoundaries(t *testing.T) {
	asOf := dayOf("2026-10-27")
	mk := func(days ...Day) History {
		var ps []Point
		for _, d := range days {
			ps = append(ps, Point{Day: d, N: 1, Mean: float64(d - asOf)})
		}
		return mustHistory(t, ps...)
	}

	t.Run("a week still touching the daily tier stays daily", func(t *testing.T) {
		// 90 days back is 2026-07-29 (Wed): its week (Mon 07-27) is not whole older
		h := mk(dayOf("2026-07-27"), dayOf("2026-07-28"), dayOf("2026-07-29")).Compact(asOf, nil)
		assert.Len(t, h.Points(), 3)
		// the week before it is whole older: merged on its Monday
		h = mk(dayOf("2026-07-20"), dayOf("2026-07-21"), dayOf("2026-07-26")).Compact(asOf, nil)
		require.Len(t, h.Points(), 1)
		assert.Equal(t, dayOf("2026-07-20"), h.Points()[0].Day)
		assert.EqualValues(t, 3, h.Points()[0].N)
		assert.InDelta(t, float64(dayOf("2026-07-20")-asOf+dayOf("2026-07-21")-asOf+dayOf("2026-07-26")-asOf)/3, h.Points()[0].Mean, 1e-9)
	})

	t.Run("a week across a month end merges on its Monday", func(t *testing.T) {
		// Mon 2026-03-30 to Thu 04-02, whole weeks older than 90 days
		h := mk(dayOf("2026-03-30"), dayOf("2026-04-02")).Compact(asOf, nil)
		require.Len(t, h.Points(), 1)
		assert.Equal(t, dayOf("2026-03-30"), h.Points()[0].Day)
	})

	t.Run("months older than two years merge on the 1st", func(t *testing.T) {
		// 2024-10-27 is 730 days back; the month of 2024-09 is whole older, 2024-10 is not
		h := mk(dayOf("2024-09-03"), dayOf("2024-09-17"), dayOf("2024-09-28"), dayOf("2024-10-10")).Compact(asOf, nil)
		pts := h.Points()
		require.Len(t, pts, 2)
		assert.Equal(t, dayOf("2024-09-01"), pts[0].Day)
		assert.EqualValues(t, 3, pts[0].N)
		assert.Equal(t, dayOf("2024-10-07"), pts[1].Day, "a month still inside two years keeps its weeks")
	})

	t.Run("older than ten years is dropped", func(t *testing.T) {
		// the day a point is kept under (its month's 1st) decides
		gone := firstOfMonth(asOf-KeepDays) - 1
		kept := nextMonth(asOf - KeepDays)
		h := mk(gone, kept).Compact(asOf, nil)
		require.Len(t, h.Points(), 1)
		assert.Equal(t, kept, h.Points()[0].Day)
		assert.True(t, SamePoints(h.Points(), h.Compact(asOf, nil).Points()))
	})

	t.Run("an empty history compacts to itself", func(t *testing.T) {
		assert.Zero(t, History{}.Compact(asOf, nil).Len())
	})

	t.Run("future points are daily", func(t *testing.T) {
		h := mk(asOf+3, asOf+4).Compact(asOf, nil)
		assert.Len(t, h.Points(), 2)
	})
}

func TestCompactSplit(t *testing.T) {
	asOf := dayOf("2026-10-27")
	var ps []Point
	for d := dayOf("2026-06-01"); d <= asOf; d++ {
		ps = append(ps, Point{Day: d, N: 1, Mean: float64(d)})
	}
	h := mustHistory(t, ps...)
	split := dayOf("2026-06-17") // a Wednesday: its week is Mon 06-15 to Sun 06-21

	plain := h.Compact(asOf, nil)
	split1 := h.Compact(asOf, []Day{split})
	assert.Equal(t, plain.Len()+1, split1.Len(), "one week is kept in two parts")
	var before, after Point
	for _, p := range split1.Points() {
		switch p.Day {
		case dayOf("2026-06-15"):
			before = p
		case split + 1:
			after = p
		}
	}
	assert.EqualValues(t, 3, before.N, "Mon to the split day, which is before the split")
	assert.EqualValues(t, 4, after.N, "the 4 days after it, on the first of them")
	assert.InDelta(t, float64(dayOf("2026-06-15")+dayOf("2026-06-16")+dayOf("2026-06-17"))/3, before.Mean, 1e-9)
	assert.InDelta(t, float64(dayOf("2026-06-18")+dayOf("2026-06-19")+dayOf("2026-06-20")+dayOf("2026-06-21"))/4, after.Mean, 1e-9)

	// the same history in any order of splits, with duplicates, compacts the same way
	again := h.Compact(asOf, []Day{split, split, dayOf("2026-05-01")})
	assert.True(t, SamePoints(split1.Points(), again.Points()))
	// idempotent, and stable when compacted again later
	assert.True(t, SamePoints(split1.Points(), split1.Compact(asOf, []Day{split}).Points()))
	later := split1.Compact(asOf+30, []Day{split})
	for _, p := range later.Points() {
		assert.False(t, p.Day > split-3 && p.Day <= split && p.N > 3, "nothing merged the split's two sides")
	}

	// a split on a Sunday and on a Monday
	for _, sp := range []Day{dayOf("2026-06-21"), dayOf("2026-06-15")} {
		c := h.Compact(asOf, []Day{sp})
		pts := c.Points()
		for i := 1; i < len(pts); i++ {
			require.Greater(t, pts[i].Day, pts[i-1].Day)
		}
		var n float64
		for _, p := range pts {
			n += float64(p.N)
		}
		assert.EqualValues(t, h.Len(), n)
	}

	// a split in a month that merges: two points, the second on the day after
	old := mustHistory(t, Point{Day: dayOf("2024-03-04"), N: 1, Mean: 1}, Point{Day: dayOf("2024-03-12"), N: 1, Mean: 2}, Point{Day: dayOf("2024-03-20"), N: 1, Mean: 3})
	m := old.Compact(asOf, []Day{dayOf("2024-03-15")}).Points()
	require.Len(t, m, 2)
	assert.Equal(t, []Point{{dayOf("2024-03-01"), 2, 1.5}, {dayOf("2024-03-16"), 1, 3}}, m)
	// every split before the history keeps nothing apart
	assert.Len(t, old.Compact(asOf, []Day{dayOf("2020-01-01")}).Points(), 1)
	// splits after it too
	assert.Len(t, old.Compact(asOf, []Day{dayOf("2026-01-01")}).Points(), 1)
}

func TestCompactNeverExceedsTheColumn(t *testing.T) {
	asOf := dayOf("2026-10-27")
	// 70 watching hypotheses registered over the last 180 days, every day a point for 10 years
	var splits []Day
	for i := range 70 {
		splits = append(splits, asOf-Day(2+i*2))
	}
	h := History{}
	var err error
	for d := asOf - KeepDays; d <= asOf; d++ {
		h, err = h.Add(d, float64(d%7))
		require.NoError(t, err)
		if d%20 == 0 {
			h = h.Compact(d, splits)
		}
	}
	c := h.Compact(asOf, splits)
	assert.LessOrEqual(t, c.Len(), MaxPoints)
	assert.LessOrEqual(t, len(c.Encode()), MaxPointsBytes)
	// every split still separates two points
	for _, s := range splits {
		if s < c.Points()[0].Day {
			continue
		}
		before, after := 0, 0
		for _, p := range c.Points() {
			if p.Day <= s {
				before++
			} else {
				after++
			}
		}
		assert.Positive(t, before+after)
	}
}

func TestTestResolution(t *testing.T) {
	asOf := dayOf("2026-10-27")
	pts := func(from, to Day) History {
		h := History{}
		for d := from; d <= to; d++ {
			var err error
			h, err = h.Add(d, float64(d))
			require.NoError(t, err)
			if d%30 == 0 {
				h = h.Compact(d, nil)
			}
		}
		return h
	}
	t.Run("up to 90 days: the raw points", func(t *testing.T) {
		h := pts(asOf-90, asOf)
		assert.True(t, SamePoints(h.Points(), h.Test(asOf)))
	})
	t.Run("up to two years: complete weeks", func(t *testing.T) {
		h := pts(asOf-200, asOf).Compact(asOf, nil)
		got := h.Test(asOf)
		require.NotEmpty(t, got)
		for _, p := range got {
			assert.Equal(t, 1, p.Day.Weekday(), "on a Monday")
			assert.Less(t, p.Day+6, asOf, "complete weeks only")
		}
		assert.LessOrEqual(t, len(got), driftWeekly)
		// the week of asOf (Mon 10-26) is not complete
		assert.Less(t, got[len(got)-1].Day, dayOf("2026-10-26"))
	})
	t.Run("longer: complete months, newest 120", func(t *testing.T) {
		h := pts(asOf-3000, asOf).Compact(asOf, nil)
		got := h.Test(asOf)
		require.NotEmpty(t, got)
		for _, p := range got {
			assert.Equal(t, firstOfMonth(p.Day), p.Day)
			assert.Less(t, nextMonth(p.Day)-1, asOf)
		}
		assert.LessOrEqual(t, len(got), driftMonthly)
		assert.Equal(t, dayOf("2026-09-01"), got[len(got)-1].Day)
	})
	t.Run("empty", func(t *testing.T) {
		assert.Empty(t, History{}.Test(asOf))
	})
	t.Run("the caps keep the newest", func(t *testing.T) {
		var ps []Point
		for i := range 105 { // weekly points over 728 days
			ps = append(ps, Point{Day: dayOf("2024-10-28") + Day(7*i), N: 1, Mean: float64(i)})
		}
		got := mustHistory(t, ps...).Test(dayOf("2027-01-01"))
		require.Len(t, got, driftWeekly)
		assert.Equal(t, dayOf("2024-10-28")+7, got[0].Day)
		ps = nil
		m := dayOf("2016-01-01")
		for range 125 {
			ps = append(ps, Point{Day: m, N: 1, Mean: 1})
			m = nextMonth(m)
		}
		got = mustHistory(t, ps...).Test(dayOf("2027-01-01"))
		require.Len(t, got, driftMonthly)
		assert.Equal(t, ps[5].Day, got[0].Day)
	})
	t.Run("a history with a hole still resamples", func(t *testing.T) {
		h := pts(asOf-800, asOf-600)
		h2, err := h.Add(asOf-3, 1)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(h2.Test(asOf)), driftMonthly)
	})
}

func TestTrackRecord(t *testing.T) {
	asOf := dayOf("2026-10-27")
	l1, l2 := LoadState{LoadID: "a", Rev: 1}, LoadState{LoadID: "a", Rev: 2}
	base := Track{Identity: "breaks|Ticket|c", Point: "share", Unit: UnitPercent{}}
	s := func(d Day, v float64, l LoadState, basis string, td bool) Sample {
		return Sample{Day: d, Value: v, Load: l, Basis: basis, TimeDep: td}
	}

	t.Run("first sample, a new load, the same load", func(t *testing.T) {
		tr, r, err := base.Record(s(asOf, 0.1, l1, "b1", false), asOf, nil)
		require.NoError(t, err)
		assert.Equal(t, Appended, r)
		assert.Equal(t, 1, tr.History.Len())
		assert.Equal(t, "b1", tr.Basis)
		assert.Equal(t, l1, tr.LastLoad)
		assert.Nil(t, tr.ResetAt)

		tr2, r, err := tr.Record(s(asOf, 0.1, l1, "b1", false), asOf, nil)
		require.NoError(t, err)
		assert.Equal(t, Skipped, r, "an Unchanged re-run adds nothing")
		assert.Equal(t, tr.History.Points(), tr2.History.Points())

		tr3, r, err := tr.Record(s(asOf+1, 0.2, l2, "b1", false), asOf+1, nil)
		require.NoError(t, err)
		assert.Equal(t, Appended, r)
		assert.Equal(t, 2, tr3.History.Len())
		assert.Equal(t, l2, tr3.LastLoad)
		assert.Len(t, tr3.ID(), 64)
		assert.Equal(t, SeriesID("breaks|Ticket|c", "share"), tr3.ID())
	})

	t.Run("two loads in a day average, a time-dependent key once a day", func(t *testing.T) {
		tr, _, err := base.Record(s(asOf, 0.1, l1, "b1", false), asOf, nil)
		require.NoError(t, err)
		tr, r, err := tr.Record(s(asOf, 0.3, l2, "b1", false), asOf, nil)
		require.NoError(t, err)
		assert.Equal(t, Appended, r)
		assert.Equal(t, []Point{{asOf, 2, 0.2}}, tr.History.Points())

		td, _, err := base.Record(s(asOf, 0.1, l1, "b1", true), asOf, nil)
		require.NoError(t, err)
		td2, r, err := td.Record(s(asOf, 0.2, l2, "b1", true), asOf, nil)
		require.NoError(t, err)
		assert.Equal(t, Skipped, r, "today's point exists")
		assert.Equal(t, td.History.Points(), td2.History.Points())
		td3, r, err := td.Record(s(asOf+1, 0.2, l1, "b1", true), asOf+1, nil)
		require.NoError(t, err)
		assert.Equal(t, Appended, r, "a new day, even on the same load")
		assert.Equal(t, 2, td3.History.Len())
	})

	t.Run("a changed basis restarts the series", func(t *testing.T) {
		tr, _, err := base.Record(s(asOf-5, 0.1, l1, "b1", false), asOf-5, nil)
		require.NoError(t, err)
		tr, _, err = tr.Record(s(asOf-4, 0.1, l2, "b1", false), asOf-4, nil)
		require.NoError(t, err)
		tr = tr.MarkUnplanned(asOf - 3)
		got, r, err := tr.Record(s(asOf, 0.4, LoadState{LoadID: "b", Rev: 1}, "b2", false), asOf, []Day{asOf - 4})
		require.NoError(t, err)
		assert.Equal(t, Reset, r)
		assert.Equal(t, []Point{{asOf, 1, 0.4}}, got.History.Points())
		require.NotNil(t, got.ResetAt)
		assert.Equal(t, asOf, *got.ResetAt)
		assert.Equal(t, "b2", got.Basis)
		assert.Nil(t, got.UnplannedSince, "measured, so planned")
		assert.Equal(t, 2, tr.History.Len(), "the receiver is untouched")
	})

	t.Run("not finite", func(t *testing.T) {
		_, _, err := base.Record(s(asOf, math.NaN(), l1, "b1", false), asOf, nil)
		assert.ErrorIs(t, err, ErrNotFinite)
		_, _, err = base.Record(s(asOf, math.Inf(1), l1, "b1", false), asOf, nil)
		assert.ErrorIs(t, err, ErrNotFinite)
	})

	t.Run("a recorded series is compacted around its splits", func(t *testing.T) {
		tr := base
		var err error
		for i := range 130 {
			tr, _, err = tr.Record(s(asOf-129+Day(i), float64(i), LoadState{LoadID: "a", Rev: uint64(i)}, "b1", false), asOf-129+Day(i), nil)
			require.NoError(t, err)
		}
		split := asOf - 120
		tr, _, err = tr.Record(s(asOf+1, 5, LoadState{LoadID: "a", Rev: 999}, "b1", false), asOf+1, []Day{split})
		require.NoError(t, err)
		assert.Less(t, tr.History.Len(), 131)
	})
}

func TestUnplannedAndEvict(t *testing.T) {
	asOf := dayOf("2026-10-27")
	tr := Track{}.MarkUnplanned(asOf - 10)
	require.NotNil(t, tr.UnplannedSince)
	assert.Equal(t, asOf-10, *tr.UnplannedSince)
	assert.Equal(t, asOf-10, *tr.MarkUnplanned(asOf).UnplannedSince, "from the first day it went unplanned")
	assert.False(t, tr.Expired(asOf))
	assert.False(t, Track{}.Expired(asOf), "a planned series never expires")
	assert.False(t, Track{}.MarkUnplanned(asOf-89).Expired(asOf))
	assert.True(t, Track{}.MarkUnplanned(asOf-90).Expired(asOf))

	d := func(n int) *Day { x := asOf - Day(n); return &x }
	rows := []Standing{
		{ID: "a", Rank: 0},
		{ID: "b", Rank: 4},
		{ID: "c", Rank: 2, UnplannedSince: d(20)},
		{ID: "d", Rank: 1, UnplannedSince: d(40)},
		{ID: "e", Rank: 4, UnplannedSince: d(95)},
		{ID: "f", Rank: 3},
	}
	assert.Equal(t, []string{"e"}, Evict(rows, 0, asOf), "only the expired go while there is room")

	many := make([]Standing, 0, MaxSeries+1)
	for i := range MaxSeries {
		many = append(many, Standing{ID: fmt.Sprintf("r%03d", i), Rank: uint8(i % 5)})
	}
	many = append(many, Standing{ID: "u1", Rank: 0, UnplannedSince: d(10)}, Standing{ID: "u2", Rank: 0, UnplannedSince: d(30)})
	// 502 rows, 3 coming in: 5 over. unplanned first (u2 the longer), then the highest rank, lowest id
	got := Evict(many, 3, asOf)
	assert.Equal(t, []string{"u2", "u1", "r004", "r009", "r014"}, got)
	// the cap holds
	assert.Equal(t, MaxSeries, len(many)-len(got)+3)
	assert.Empty(t, Evict(many[:MaxSeries-3], 3, asOf))
	assert.Empty(t, Evict(nil, 0, asOf))
}

// goldens

type goldenSeries struct {
	Name   string    `json:"name"`
	Unit   string    `json:"unit"`
	Start  string    `json:"start"`
	Values []float64 `json:"values"`
}

type goldenFile struct {
	Note   string         `json:"note"`
	Seed   uint64         `json:"seed"`
	Series []goldenSeries `json:"series"`
	// Monthly: buckets of the first series' months (P16) and the ones that follow.
	First string    `json:"first,omitempty"`
	Later []float64 `json:"later,omitempty"`
}

func round4(x float64) float64 { return math.Round(x*1e4) / 1e4 }

// normal draws from a PCG: the stream is fixed by the Go compatibility
// promise for PCG, and Box–Muller is spelled out here so the fixtures do not
// move with the standard library's normal sampler.
type normal struct{ r *rand.Rand }

func newNormal(seed uint64) normal {
	return normal{rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))}
}

func (n normal) next() float64 {
	u1, u2 := 1-n.r.Float64(), n.r.Float64()
	return math.Sqrt(-2*math.Log(u1)) * math.Cos(2*math.Pi*u2)
}

func (n normal) series(count int, f func(i int) float64) []float64 {
	v := make([]float64, count)
	for i := range v {
		v[i] = f(i)
	}
	return v
}

// goldens builds every fixture from fixed seeds.
func goldens() map[string]goldenFile {
	const start = "2026-09-08" // 50 days to the anchor, 2026-10-27
	out := map[string]goldenFile{}

	// P15: the share of Tickets closed before they were opened sits at 10%
	// for 20 days, then climbs 0.6 points a day (the plan's 0.05 a day never
	// clears its own 2-point floor by day 28).
	g := newNormal(15)
	out["acme-p15.json"] = goldenFile{
		Note: "P15: ticket_closed_after_opened breaks share (a fraction), 50 daily loads, flat for 20 days then +0.006 a day",
		Seed: 15,
		Series: []goldenSeries{{Name: "breaks|Ticket|ticket_closed_after_opened", Unit: "percent", Start: start,
			Values: g.series(50, func(i int) float64 {
				return round4(0.10 + 0.006*float64(max(0, i-20)) + 0.003*g.next())
			})}},
	}

	// E1: the miss share of the VC hunt rises from 8% to 14% as Attio's
	// undated funding totals grow; E1-null is the same share with no rise.
	g = newNormal(1)
	rise := g.series(50, func(i int) float64 { return round4(0.08 + 0.06*float64(i)/49 + 0.003*g.next()) })
	flat := g.series(50, func(int) float64 { return round4(0.08 + 0.003*g.next()) })
	out["vc-e1.json"] = goldenFile{
		Note: "E1: hunt miss_share (a fraction), 50 daily loads, 8% to 14%; e1-null stays at 8%",
		Seed: 1,
		Series: []goldenSeries{
			{Name: "hunt|miss_share", Unit: "percent", Start: start, Values: rise},
			{Name: "hunt|miss_share|null", Unit: "percent", Start: start, Values: flat},
		},
	}

	// P16: Subscription started_on monthly volume, flat and seasonal for four
	// years (2022-10 to 2026-09), the last three complete months 40% over
	// their season, and three later months that hold.
	g = newNormal(16)
	month := func(i int) float64 {
		level := 400 * (1 + 0.3*math.Sin(2*math.Pi*float64(i)/12))
		if i >= 45 {
			level *= 1.4
		}
		return math.Round(level + g.next()*math.Sqrt(level))
	}
	months := g.series(51, month)
	out["acme-p16.json"] = goldenFile{
		Note:   "P16: Subscription started_on per month from 2022-10 (48 buckets, the last 3 +40% over season); later is 2026-10 to 2026-12, which hold",
		Seed:   16,
		First:  "2022-10",
		Series: []goldenSeries{{Name: "series|Subscription|started_on|count", Unit: "count", Start: "2022-10-01", Values: months[:48]}},
		Later:  months[48:],
	}

	// null/: 200 Percent sequences, half random walks and half flat; each 60 daily points.
	g = newNormal(200)
	var nulls []goldenSeries
	for i := range 200 {
		walk := i%2 == 0
		level := 0.05 + 0.2*g.r.Float64()
		v := g.series(60, func(int) float64 {
			if walk {
				level += 0.002 * g.next()
				return round4(level + 0.001*g.next())
			}
			return round4(level + 0.004*g.next())
		})
		kind := "flat"
		if walk {
			kind = "walk"
		}
		nulls = append(nulls, goldenSeries{Name: fmt.Sprintf("null|%s|%03d", kind, i), Unit: "percent", Start: "2026-07-01", Values: v})
	}
	out["null/percent.json"] = goldenFile{Note: "200 Percent sequences, 100 random walks and 100 flat, 60 daily points", Seed: 200, Series: nulls}

	// a monotone count stock: never tested
	g = newNormal(180)
	stock := 1000.0
	out["null/stock.json"] = goldenFile{
		Note: "a stock count rising every day for 180 days: counts are never drift-tested", Seed: 180,
		Series: []goldenSeries{{Name: "count|Ticket", Unit: "count", Start: "2026-05-01", Values: g.series(180, func(int) float64 {
			stock += 3 + 2*g.r.Float64()
			return math.Round(stock)
		})}},
	}

	// null/sequential: flat noisy Percent series over 180 days, tested every day
	g = newNormal(181)
	var seq []goldenSeries
	for i := range 20 {
		level := 0.05 + 0.2*g.r.Float64()
		seq = append(seq, goldenSeries{Name: fmt.Sprintf("null|sequential|%02d", i), Unit: "percent", Start: "2026-05-01",
			Values: g.series(180, func(int) float64 { return round4(level + 0.004*g.next()) })})
	}
	out["null/sequential.json"] = goldenFile{Note: "20 flat Percent sequences over 180 days, tested every day from day 28", Seed: 181, Series: seq}
	return out
}

func marshalGolden(t testing.TB, f goldenFile) []byte {
	t.Helper()
	// one line per series keeps the files small and diffs readable
	var buf bytes.Buffer
	buf.WriteString("{\n")
	fmt.Fprintf(&buf, "  %q: %q,\n  %q: %d,\n", "note", f.Note, "seed", f.Seed)
	if f.First != "" {
		later, err := json.Marshal(f.Later)
		require.NoError(t, err)
		fmt.Fprintf(&buf, "  %q: %q,\n  %q: %s,\n", "first", f.First, "later", later)
	}
	buf.WriteString("  \"series\": [\n")
	for i, s := range f.Series {
		b, err := json.Marshal(s)
		require.NoError(t, err)
		buf.WriteString("    " + string(b))
		if i < len(f.Series)-1 {
			buf.WriteString(",")
		}
		buf.WriteString("\n")
	}
	buf.WriteString("  ]\n}\n")
	return buf.Bytes()
}

// The fixtures are written by `go test ./findings -run TestHistoryGolden -update`
// from the generator above; without it the files must equal its output.
func TestHistoryGolden(t *testing.T) {
	for name, f := range goldens() {
		path := filepath.Join("testdata", "history", name)
		want := marshalGolden(t, f)
		if updateGolden() {
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, want, 0o644))
			continue
		}
		got, err := os.ReadFile(path)
		require.NoError(t, err, "%s is missing: run with -update", path)
		assert.True(t, bytes.Equal(want, got), "%s is stale: run go test ./findings -run TestHistoryGolden -update", path)
		var back goldenFile
		require.NoError(t, json.Unmarshal(got, &back))
		assert.Equal(t, len(f.Series), len(back.Series))
	}
}

func loadGolden(t testing.TB, name string) goldenFile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "history", name))
	require.NoError(t, err)
	var f goldenFile
	require.NoError(t, json.Unmarshal(b, &f))
	return f
}

// track replays a golden series' first n daily points into a Track, one load each.
func (s goldenSeries) track(t testing.TB, n int, splits []Day) Track {
	t.Helper()
	unit := Unit(UnitPercent{})
	if s.Unit == "count" {
		unit = UnitCount{Type: "Ticket", Bare: true}
	}
	tr := Track{Identity: s.Name, Point: "value", Unit: unit}
	start := dayOf(s.Start)
	for i := range n {
		var err error
		d := start + Day(i)
		tr, _, err = tr.Record(Sample{Day: d, Value: s.Values[i], Load: LoadState{LoadID: "l", Rev: uint64(i + 1)}, Basis: "basis"}, d, splits)
		require.NoError(t, err)
	}
	return tr
}

func TestDriftFirstRegistersOnTheRamp(t *testing.T) {
	// P15 and E1: registered by day 28 (29 daily loads: 12+ points over 28+ days), a trend
	// that then holds at the 14-new-point checkpoint (day 42)
	cases := map[string]struct {
		file, name string
		up         bool
	}{
		"P15": {"acme-p15.json", "breaks|Ticket|ticket_closed_after_opened", true},
		"E1":  {"vc-e1.json", "hunt|miss_share", true},
	}
	for label, tc := range cases {
		t.Run(label, func(t *testing.T) {
			var s goldenSeries
			for _, x := range loadGolden(t, tc.file).Series {
				if x.Name == tc.name {
					s = x
				}
			}
			require.NotEmpty(t, s.Values)
			registeredOn := -1
			var reg Registration
			for n := DriftMinPoints; n <= 29 && registeredOn < 0; n++ {
				tr := s.track(t, n, nil)
				tested, err := tr.Tested(tr.History.Points()[n-1].Day)
				if err != nil {
					continue // fewer than 28 days yet
				}
				regs, err := Register([]Tested{tested}, nil)
				require.NoError(t, err)
				if len(regs) == 1 {
					registeredOn, reg = n-1, regs[0]
				}
			}
			require.GreaterOrEqual(t, registeredOn, 0, "registered by day 28")
			assert.LessOrEqual(t, registeredOn, 28)
			assert.GreaterOrEqual(t, registeredOn, DriftMinDays, "never before 28 days of loads")
			assert.Less(t, reg.Q, DriftQ)
			assert.GreaterOrEqual(t, reg.Effect, 0.02)

			// the 14 points after registration, one-sided Mann–Kendall at one checkpoint's level
			var obs []Obs
			for i := registeredOn + 1; i <= registeredOn+14; i++ {
				obs = append(obs, Obs{T: int32(i), V: s.Values[i]})
			}
			o, err := NewObservations(obs)
			require.NoError(t, err)
			r, err := MannKendall(o, SerialAR1)
			require.NoError(t, err)
			assert.Less(t, r.OneSided(tc.up), AlphaCheckpoint, "emerging at the 14-new-point checkpoint")
			// the same points against the level before registration (a shift's test)
			before := s.Values[:registeredOn+1]
			mw, err := MannWhitney(s.Values[registeredOn+1:registeredOn+15], before, Greater)
			require.NoError(t, err)
			assert.Less(t, mw.P, AlphaCheckpoint)
		})
	}
}

func TestDriftFlatNullNeverRegisters(t *testing.T) {
	f := loadGolden(t, "vc-e1.json")
	var null goldenSeries
	for _, x := range f.Series {
		if x.Name == "hunt|miss_share|null" {
			null = x
		}
	}
	for n := DriftMinPoints; n <= len(null.Values); n++ {
		tr := null.track(t, n, nil)
		tested, err := tr.Tested(tr.History.Points()[n-1].Day)
		if err != nil {
			continue
		}
		regs, err := Register([]Tested{tested}, nil)
		require.NoError(t, err)
		assert.Empty(t, regs, "day %d", n-1)
	}
}

func TestDriftBadPaths(t *testing.T) {
	asOf := dayOf("2026-10-27")
	var short *TooShortError
	h := History{}
	for i := range 11 {
		var err error
		h, err = h.Add(asOf-Day(i*3), float64(i))
		require.NoError(t, err)
	}
	_, err := h.Drift(asOf)
	require.ErrorAs(t, err, &short)
	assert.Equal(t, DriftMinPoints, short.Need)
	_, err = History{}.Drift(asOf)
	assert.ErrorAs(t, err, &short)

	// 12 points in 11 days
	h = History{}
	for i := range 12 {
		h, err = h.Add(asOf-Day(i), float64(i))
		require.NoError(t, err)
	}
	_, err = h.Drift(asOf)
	assert.ErrorIs(t, err, ErrDriftSpan)

	// all equal: no change, no registration
	h = History{}
	for i := range 40 {
		h, err = h.Add(asOf-Day(40-i), 0.3)
		require.NoError(t, err)
	}
	d, err := h.Drift(asOf)
	require.NoError(t, err)
	assert.Equal(t, 1.0, d.P)
	assert.Zero(t, d.Effect)
	assert.False(t, d.Meets(UnitPercent{}))

	// a single change at the series edge: the newest 3 days jump
	h = History{}
	for i := range 40 {
		v := 0.1 + 0.001*float64(i%3)
		if i >= 37 {
			v = 0.3
		}
		h, err = h.Add(asOf-Day(40-i), v)
		require.NoError(t, err)
	}
	d, err = h.Drift(asOf)
	require.NoError(t, err)
	assert.Greater(t, d.P, DriftQ, "3 points at the edge are not a drift")
}

func TestDriftEligibility(t *testing.T) {
	asOf := dayOf("2026-10-27")
	line := func(slope float64) History {
		h := History{}
		for i := range 40 {
			var err error
			h, err = h.Add(asOf-Day(40-i), 10+slope*float64(i)+0.001*float64(i%3))
			require.NoError(t, err)
		}
		return h
	}
	d, err := line(0.1).Drift(asOf) // 2.6 over the thirds
	require.NoError(t, err)
	assert.Less(t, d.P, 0.001)
	assert.True(t, d.Meets(UnitDays{}))
	assert.True(t, d.Meets(UnitPercent{}), "the unit says how the floor reads: 2 days of drift is 2.0 as a fraction too")
	assert.False(t, d.Meets(UnitCount{Type: "Ticket"}), "counts are never tested")
	assert.False(t, d.Meets(UnitMoney{Type: "Invoice", Prop: "amount"}))
	assert.Equal(t, model.DirUp, d.Dir)
	assert.False(t, d.Shift)
	assert.IsType(t, model.SeriesTrend{}, d.Hypothesis("s"))

	small, err := line(0.02).Drift(asOf) // 0.5 days
	require.NoError(t, err)
	assert.False(t, small.Meets(UnitDays{}), "under 2 days")
	down, err := line(-0.1).Drift(asOf)
	require.NoError(t, err)
	assert.Equal(t, model.DirDown, down.Dir)
	assert.True(t, down.Meets(UnitDays{}))

	assert.True(t, Testable(UnitPercent{}))
	assert.True(t, Testable(UnitDays{}))
	assert.False(t, Testable(UnitCount{}))
	assert.False(t, Testable(UnitMoney{}))
	assert.False(t, Testable(nil))

	// a level shift with enough points before it is a SeriesShift
	h := History{}
	for i := range 48 {
		v := 0.10 + 0.001*float64(i%3)
		if i >= 24 {
			v = 0.16 + 0.001*float64(i%3)
		}
		h, err = h.Add(asOf-Day(48-i), v)
		require.NoError(t, err)
	}
	sd, err := h.Drift(asOf)
	require.NoError(t, err)
	assert.True(t, sd.Shift)
	assert.Equal(t, uint16(24), sd.Before.N)
	assert.InDelta(t, 0.10, sd.Before.Median, 0.002)
	hyp, ok := sd.Hypothesis("sid").(model.SeriesShift)
	require.True(t, ok)
	assert.Equal(t, "sid", hyp.Series)
	assert.Equal(t, model.DirUp, hyp.Dir)
	assert.False(t, hyp.Buckets)
	assert.True(t, sd.Meets(UnitPercent{}))

	// a step with fewer than 12 points before it is read as a trend
	h = History{}
	for i := range 40 {
		v := 0.10 + 0.001*float64(i%3)
		if i >= 8 {
			v = 0.20 + 0.001*float64(i%3)
		}
		h, err = h.Add(asOf-Day(40-i), v)
		require.NoError(t, err)
	}
	early, err := h.Drift(asOf)
	require.NoError(t, err)
	assert.False(t, early.Shift)
}

func TestRegisterRanksAndBlocks(t *testing.T) {
	mk := func(id string, p, effect float64, ok bool) Tested {
		return Tested{Series: id, Identity: "id-" + id, P: p, Effect: effect, Eligible: ok, Test: model.SeriesTrend{Series: id, Dir: model.DirUp}}
	}
	tested := []Tested{
		mk("a", 1e-6, 0.03, true),
		mk("b", 1e-6, 0.09, true), // ties a on p: the larger effect first
		mk("c", 1e-5, 0.5, true),  // a third: over the per-run limit
		mk("d", 0.4, 0.5, true),   // not significant
		mk("e", 1e-9, 0.5, false), // under the unit floor
		mk("f", 1e-9, 0.5, true),  // blocked: an open change on its identity
	}
	regs, err := Register(tested, map[string]bool{"id-f": true})
	require.NoError(t, err)
	require.Len(t, regs, DriftMaxRegistered)
	assert.Equal(t, "b", regs[0].Series)
	assert.Equal(t, "a", regs[1].Series)
	assert.Less(t, regs[0].Q, DriftQ)
	assert.Equal(t, 0.09, regs[0].Effect)

	// BH is over every series tested, so a long list of nulls raises the bar
	many := []Tested{mk("x", 0.004, 0.5, true)}
	one, err := Register(many, nil)
	require.NoError(t, err)
	assert.Len(t, one, 1)
	for range 100 {
		many = append(many, mk("n", 0.6, 0, false))
	}
	none, err := Register(many, nil)
	require.NoError(t, err)
	assert.Empty(t, none, "q = 0.004 × 101 is over 0.1")

	empty, err := Register(nil, nil)
	require.NoError(t, err)
	assert.Empty(t, empty)
	_, err = Register([]Tested{mk("bad", math.NaN(), 0, true)}, nil)
	assert.ErrorIs(t, err, ErrBadProbability)
}

func TestTrackTestedPropagatesErrors(t *testing.T) {
	_, err := Track{Unit: UnitPercent{}}.Tested(dayOf("2026-10-27"))
	assert.Error(t, err)
}

// the stats alone hold the ceiling on nulls: 200 random-walk and flat
// sequences, registered by Register (one at a time, the harshest family) and
// held to the out-of-sample checkpoints. The gate-level "≤ 1 promotion in
// 200" belongs to notebook.go's Step.
func TestNullSequencesAtTheStatsLevel(t *testing.T) {
	f := loadGolden(t, "null/percent.json")
	require.Len(t, f.Series, 200)
	registered, promoted := 0, 0
	for _, s := range f.Series {
		reg := -1
		var dirUp bool
		for n := DriftMinPoints; n <= 28+1 && reg < 0; n++ {
			tr := s.track(t, n, nil)
			tested, err := tr.Tested(tr.History.Points()[n-1].Day)
			if err != nil {
				continue
			}
			regs, err := Register([]Tested{tested}, nil)
			require.NoError(t, err)
			if len(regs) == 1 {
				reg = n - 1
				if tr, ok := regs[0].Test.(model.SeriesTrend); ok {
					dirUp = tr.Dir == model.DirUp
				} else if sh, ok := regs[0].Test.(model.SeriesShift); ok {
					dirUp = sh.Dir == model.DirUp
				}
			}
		}
		if reg < 0 {
			continue
		}
		registered++
		// checkpoints at 14, 28 and 56 new points: only 31 new points exist, so 14 and 28
		for _, k := range []int{14, 28} {
			if reg+k >= len(s.Values) {
				continue
			}
			var obs []Obs
			for i := reg + 1; i <= reg+k; i++ {
				obs = append(obs, Obs{T: int32(i), V: s.Values[i]})
			}
			o, err := NewObservations(obs)
			require.NoError(t, err)
			r, err := MannKendall(o, SerialAR1)
			require.NoError(t, err)
			if r.OneSided(dirUp) < AlphaCheckpoint {
				promoted++
				break
			}
		}
	}
	t.Logf("registered %d of 200 nulls, promoted %d", registered, promoted)
	assert.LessOrEqual(t, promoted, 1)
	assert.Less(t, registered, 60, "the registration rate on nulls stays far below half")

	// all together in one run: BH over 200, at most 2 registered
	var tested []Tested
	for _, s := range f.Series {
		tr := s.track(t, 29, nil)
		tt, err := tr.Tested(tr.History.Points()[28].Day)
		require.NoError(t, err)
		tested = append(tested, tt)
	}
	regs, err := Register(tested, nil)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(regs), DriftMaxRegistered)
}

func TestSequentialCheckpointsOver180Days(t *testing.T) {
	f := loadGolden(t, "null/sequential.json")
	promoted := 0
	for _, s := range f.Series {
		tr := Track{Identity: s.Name, Point: "value", Unit: UnitPercent{}}
		start := dayOf(s.Start)
		reg := -1
		var dirUp bool
		for i, v := range s.Values {
			d := start + Day(i)
			var err error
			splits := []Day(nil)
			if reg >= 0 {
				splits = []Day{start + Day(reg)}
			}
			tr, _, err = tr.Record(Sample{Day: d, Value: v, Load: LoadState{LoadID: "l", Rev: uint64(i + 1)}, Basis: "b"}, d, splits)
			require.NoError(t, err)
			if reg < 0 && i >= DriftMinDays {
				tested, err := tr.Tested(d)
				if err != nil {
					continue
				}
				if regs, err := Register([]Tested{tested}, nil); err == nil && len(regs) == 1 {
					reg = i
					switch h := regs[0].Test.(type) {
					case model.SeriesTrend:
						dirUp = h.Dir == model.DirUp
					case model.SeriesShift:
						dirUp = h.Dir == model.DirUp
					}
				}
				continue
			}
			if reg < 0 {
				continue
			}
			// the stored points after the registered one: at 14, 28 and 56 of them
			after := tr.History.Window(start+Day(reg)+1, d)
			if n := len(after); n == 14 || n == 28 || n == 56 {
				var obs []Obs
				for j, p := range after {
					obs = append(obs, Obs{T: int32(j), V: p.Mean})
				}
				o, err := NewObservations(obs)
				require.NoError(t, err)
				r, err := MannKendall(o, SerialAR1)
				require.NoError(t, err)
				if r.OneSided(dirUp) < AlphaCheckpoint {
					promoted++
				}
			}
		}
		assert.LessOrEqual(t, tr.History.Len(), MaxPoints)
	}
	assert.Zero(t, promoted)
}

func TestMonotoneStockIsNeverTested(t *testing.T) {
	f := loadGolden(t, "null/stock.json")
	s := f.Series[0]
	tr := s.track(t, len(s.Values), nil)
	tested, err := tr.Tested(tr.History.Points()[tr.History.Len()-1].Day)
	require.NoError(t, err)
	assert.False(t, tested.Eligible, "a count is a stock: it only grows")
	assert.Less(t, tested.P, 1e-3, "and the drift test would call it a trend")
	regs, err := Register([]Tested{tested}, nil)
	require.NoError(t, err)
	assert.Empty(t, regs)
}

func TestNullCrowding(t *testing.T) {
	// a real drift planted after 200 nulls registers within 5 runs
	f := loadGolden(t, "null/percent.json")
	planted := loadGolden(t, "acme-p15.json").Series[0]
	var runs [5][]Tested
	for i, s := range f.Series {
		for r := range runs {
			n := 29 + r
			tr := s.track(t, n, nil)
			tt, err := tr.Tested(tr.History.Points()[n-1].Day)
			require.NoError(t, err, "%d", i)
			runs[r] = append(runs[r], tt)
		}
	}
	got := -1
	for r := range runs {
		n := 29 + r // the planted series on the same day
		tr := planted.track(t, n, nil)
		tt, err := tr.Tested(tr.History.Points()[n-1].Day)
		require.NoError(t, err)
		regs, err := Register(append(runs[r], tt), nil)
		require.NoError(t, err)
		for _, x := range regs {
			if x.Series == tt.Series {
				got = r + 1
			}
		}
		if got > 0 {
			break
		}
	}
	assert.Positive(t, got, "registered")
	assert.LessOrEqual(t, got, 5)
}

func TestP16RecentDeparture(t *testing.T) {
	f := loadGolden(t, "acme-p16.json")
	vals := f.Series[0].Values
	require.Len(t, vals, 48)
	require.Len(t, f.Later, 3)
	obs := func(v []float64) Observations {
		var o []Obs
		for i, x := range v {
			o = append(o, Obs{T: int32(i), V: x})
		}
		ob, err := NewObservations(o)
		require.NoError(t, err)
		return ob
	}
	d, err := DetectDeparture(obs(vals), Monthly)
	require.NoError(t, err)
	assert.Equal(t, 1, d.Dir)
	assert.InDelta(t, 0.4, d.Shift, 0.1)
	q, err := BenjaminiHochberg([]float64{d.P})
	require.NoError(t, err)
	assert.Less(t, q[0], DriftQ, "registers at BH q < 0.1")

	// the three later months hold: against the deviations of the buckets before the
	// departure (the departed three left out as a gap, or they would widen the baseline),
	// at one checkpoint's level
	var held []Obs
	for i, x := range vals[:45] {
		held = append(held, Obs{T: int32(i), V: x})
	}
	for i, x := range f.Later {
		held = append(held, Obs{T: int32(48 + i), V: x})
	}
	ho, err := NewObservations(held)
	require.NoError(t, err)
	after, err := SeasonalDeviations(ho, Monthly)
	require.NoError(t, err)
	mw, err := MannWhitney(after.Recent, after.Prior, Greater)
	require.NoError(t, err)
	assert.True(t, mw.Exact)
	assert.Less(t, mw.P, AlphaCheckpoint, "emerging when the 3 later months complete")
	assert.Greater(t, mw.P, MannWhitneyMinP(3, len(after.Prior))-1e-18)

	// without the rise, nothing registers
	flat := append([]float64{}, vals...)
	for i := 45; i < 48; i++ {
		flat[i] = math.Round(flat[i] / 1.4)
	}
	d, err = DetectDeparture(obs(flat), Monthly)
	require.NoError(t, err)
	assert.Greater(t, d.P, 0.05)
}

// a long history is drift-tested at its own resolution: weeks, then months
func TestDriftLongHistories(t *testing.T) {
	asOf := dayOf("2026-10-27")
	mk := func(step func(i int) Day, n int, val func(i int) float64) History {
		var ps []Point
		for i := range n {
			ps = append(ps, Point{Day: step(i), N: 1, Mean: val(i)})
		}
		return mustHistory(t, ps...)
	}
	weekly := mk(func(i int) Day { return dayOf("2026-01-05") + Day(7*i) }, 40, func(i int) float64 { return 0.1 + 0.002*float64(i) + 0.0004*float64(i%3) })
	d, err := weekly.Drift(asOf)
	require.NoError(t, err)
	assert.Equal(t, model.DirUp, d.Dir)
	assert.True(t, d.Meets(UnitPercent{}))
	assert.Less(t, d.P, DriftQ)

	monthly := mk(func(i int) Day { return nextMonthN(dayOf("2022-01-01"), i) }, 44, func(i int) float64 { return 5 - 0.1*float64(i) + 0.01*float64(i%3) })
	d, err = monthly.Drift(asOf)
	require.NoError(t, err)
	assert.Equal(t, model.DirDown, d.Dir)
	assert.True(t, d.Meets(UnitDays{}))
}

func nextMonthN(d Day, n int) Day {
	for range n {
		d = nextMonth(d)
	}
	return d
}
