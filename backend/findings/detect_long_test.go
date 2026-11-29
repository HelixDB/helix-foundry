package findings

import (
	"fmt"
	"maps"
	"math"
	"math/rand"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// longFixture is a Ticket series of n monthly buckets, value(i) a count each.
func longFixture(n int, value func(i int) float64) (*detectFixture, string) {
	from := "2021-10-01"
	labels := monthLabels(from, n)
	counts := make([]int, n)
	for i := range counts {
		counts[i] = int(math.Round(value(i)))
	}
	key := "series|Ticket|opened_on|month|count"
	f := newFixture()
	f.cur[key] = measure(key, model.FamilyLongTrend, []string{"Ticket"}, seriesAnswer(GrainMonth, from, monthEnd(from, n), labels, counts, 0), newState, today)
	return f, key
}

func seasonal(i int) float64 { return 1 + 0.3*math.Sin(2*math.Pi*float64(i)/12) }

func TestLongTrendRising(t *testing.T) {
	// P14: +25% a year with yearly seasonality over five years
	f, key := longFixture(60, func(i int) float64 { return 40 * (1 + 0.25*float64(i)/12) * seasonal(i) })
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilyLongTrend, model.FindingInsight)
	require.Equal(t, IdentityOf(key), s.Identities[0])
	requireVerified(t, f, out, s)
	require.Equal(t, "long_trend.up", string(s.Text.Template))
	require.Contains(t, textOf(s), "has risen for 5 years")
	require.False(t, s.Unseasoned)
}

func TestLongTrendFalling(t *testing.T) {
	f, _ := longFixture(60, func(i int) float64 { return 120 * (1 - 0.18*float64(i)/12) * seasonal(i) })
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilyLongTrend, model.FindingInsight)
	require.Equal(t, "long_trend.down", string(s.Text.Template))
	requireVerified(t, f, out, s)
}

func TestLongTrendStepAndDataStart(t *testing.T) {
	t.Run("a step", func(t *testing.T) {
		f, _ := longFixture(60, func(i int) float64 {
			if i < 30 {
				return 20 + float64(i%3)
			}
			return 35 + float64(i%3)
		})
		out := Detect(f.in())
		s := signalByFamily(t, out, model.FamilyLongTrend, model.FindingInsight)
		require.Equal(t, "long_trend.step", string(s.Text.Template))
		requireVerified(t, f, out, s)
		require.Contains(t, textOf(s), "around 2024-04")
	})
	t.Run("where history starts is Health, never a change", func(t *testing.T) {
		f, _ := longFixture(60, func(i int) float64 {
			if i < 30 {
				return 1
			}
			return 30 + float64(i%3)
		})
		out := Detect(f.in())
		s := signalByFamily(t, out, model.FamilyLongTrend, model.FindingInsight)
		require.Equal(t, model.TabHealth, s.Tab)
		require.Equal(t, "history.starts", string(s.Text.Template))
		requireVerified(t, f, out, s)
	})
}

func TestLongTrendNulls(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	cases := map[string]struct {
		n     int
		value func(i int) float64
	}{
		"flat and strongly seasonal":     {60, func(i int) float64 { return 40 * (1 + 0.6*math.Sin(2*math.Pi*float64(i)/12)) }},
		"steady 5%/month over 18 months": {18, func(i int) float64 { return 20 * math.Pow(1.05, float64(i)) }},
		"flat noise":                     {60, func(i int) float64 { return 40 + rng.Float64()*4 - 2 }},
		"a weekly-cyclic series":         {60, func(i int) float64 { return 40 + float64(i%4)*2 }},
		"too short":                      {20, func(i int) float64 { return 30 + float64(i) }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f, _ := longFixture(c.n, c.value)
			require.Empty(t, signalIDs(Detect(f.in())))
		})
	}
	t.Run("most dates not to the day", func(t *testing.T) {
		f, key := longFixture(60, func(i int) float64 { return 40 * (1 + 0.25*float64(i)/12) })
		m := f.cur[key]
		a := mustAnswer(m)
		m.Outcome = Answered{Answer: seriesAnswer(GrainMonth, "2021-10-01", monthEnd("2021-10-01", 60), monthLabels("2021-10-01", 60), repeat(40, 60), 5000), Unfilled: a.Unfilled}
		f.cur[key] = m
		out := Detect(f.in())
		require.Empty(t, out.Signals)
		require.Equal(t, "dates not to the day", out.Notes[0].Why)
	})
}

func repeat(v, n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func TestLongTrendBulkDate(t *testing.T) {
	// 40% of the rows share one import day: its bucket is a gap, not a spike, so no step
	n := 60
	value := func(i int) float64 { return 40 + float64(i%3) }
	f, key := longFixture(n, func(i int) float64 {
		if i == 30 {
			return 1500
		}
		return value(i)
	})
	// without the guard the import month is a spike and a step
	_ = key
	f.add("values|Ticket|opened_on", model.FamilyMix, "Ticket", groupsAnswer(60, "2024-04-01", 1500, "2024-05-03", 3), nil)
	f.add("count|Ticket", model.FamilyVolume, "Ticket", countAnswer(3600), nil)
	out := Detect(f.in())
	for _, s := range out.Signals {
		require.Equal(t, "bulk.import", string(s.Text.Template), "an import day is dropped from series tests, and Health says so")
	}
	s := signalByFamily(t, out, model.FamilyLongTrend, model.FindingInsight)
	require.Equal(t, model.TabHealth, s.Tab)
	requireVerified(t, f, out, s)
	require.Equal(t, "1,500 Tickets share the date 2024-04-01, likely an import.", textOf(s))
}

func TestBulkDays(t *testing.T) {
	g, err := Answered{Answer: groupsAnswer(60, "2023-06-01", 120, "2023-06-02", 10, "2023-06-03", 25)}.Groups()
	require.NoError(t, err)
	require.Equal(t, []Day{MustDay("2023-06-01")}, BulkDays(g, 1000), "5%% and at least 20 rows; 25 is under 5%% of 1000")
	require.Equal(t, []Day{MustDay("2023-06-01"), MustDay("2023-06-03")}, BulkDays(g, 400))
}

func TestGoalOffTrack(t *testing.T) {
	q := []byte(`{"start":{"type":"Invoice","where":[],"ids":null,"text":null},"return":{"count":{"distinct_at":null}}}`)
	by := MustDay("2027-01-31")
	g := Goal{ID: "g1", OntologyID: "o", Text: "Reach 1000", Status: GoalActive,
		Kind: Metric{Query: q, Pointer: "/count", Target: &GoalTarget{Value: NumInt(1000).D, Direction: model.GoalIncrease, By: &by}}}
	f := newFixture()
	f.goals = []Goal{g}
	f.add("goal|g1", model.FamilyGoalProgress, "Invoice", countAnswer(560), nil)
	var pts []Point
	for i := 0; i < 20; i++ {
		pts = append(pts, Point{Day: today.Add(i - 19), N: 1, Mean: 500 + 3*float64(i)})
	}
	h, err := NewHistory(pts)
	require.NoError(t, err)
	id := SeriesID("goal|g1", "value")
	f.histories = map[string]History{id: h}
	in := f.in()
	out := Detect(in)
	s := signalByFamily(t, out, model.FamilyGoalProgress, model.FindingInsight)
	require.Equal(t, "goal.off_track", string(s.Text.Template))
	requireVerified(t, f, out, s)

	t.Run("on track", func(t *testing.T) {
		var pts []Point
		for i := 0; i < 20; i++ {
			pts = append(pts, Point{Day: today.Add(i - 19), N: 1, Mean: 500 + 20*float64(i)})
		}
		h, _ := NewHistory(pts)
		f.histories = map[string]History{id: h}
		for _, s := range Detect(f.in()).Signals {
			require.NotEqual(t, "goal.off_track", string(s.Text.Template))
		}
	})
	t.Run("too few points", func(t *testing.T) {
		h, _ := NewHistory(pts[:8])
		f.histories = map[string]History{id: h}
		require.Empty(t, signalIDs(Detect(f.in())))
	})
}

func TestLongTrendRampAndSegmentShare(t *testing.T) {
	t.Run("an adoption ramp is Health, never a trend", func(t *testing.T) {
		f, _ := longFixture(60, func(i int) float64 {
			if i < 18 {
				return 2 + 2.2*float64(i)
			}
			return 42 + float64(i%3)
		})
		out := Detect(f.in())
		s := signalByFamily(t, out, model.FamilyLongTrend, model.FindingInsight)
		require.Equal(t, "history.builds", string(s.Text.Template))
		require.Equal(t, model.TabHealth, s.Tab)
		requireVerified(t, f, out, s)
		for _, o := range out.Signals {
			require.NotEqual(t, "long_trend.up", string(o.Text.Template))
		}
	})
	t.Run("a segment's share of the total, seasonal Kendall", func(t *testing.T) {
		n := 60
		from := "2021-10-01"
		labels := monthLabels(from, n)
		total, part := make([]int, n), make([]int, n)
		for i := 0; i < n; i++ {
			total[i] = int(math.Round(200 * seasonal(i)))
			share := 0.5 - 0.1*float64(i)/12 // falls by ten points a year
			part[i] = int(math.Round(float64(total[i]) * share))
		}
		f := newFixture()
		mk := func(key string, counts []int) {
			f.cur[key] = measure(key, model.FamilyLongTrend, []string{"Deal"}, seriesAnswer(GrainMonth, from, monthEnd(from, n), labels, counts, 0), newState, today)
		}
		mk("series|Deal|created_on|month|count", total)
		mk(segmentedKey("series|Deal|created_on|month|count", "segment", "devtools"), part)
		f.add("values|Deal|segment", model.FamilyMix, "Deal", groupsAnswer(2, "devtools", 900, "other", 800), nil)
		out := Detect(f.in())
		var share *Signal
		for i, s := range out.Signals {
			if s.Family == model.FamilyLongTrend && len(s.Identities[0]) > 9 && s.Identities[0][:9] == "segmented" {
				share = &out.Signals[i]
			}
		}
		require.NotNil(t, share, "%v", signalIDs(out))
		require.Equal(t, "long_trend.share_down", string(share.Text.Template))
		requireVerified(t, f, out, *share)
		require.Contains(t, textOf(*share), "devtools's share of Deal by created_on has fallen for 5 years")
	})
	t.Run("only one raw volume trend per type", func(t *testing.T) {
		f, _ := longFixture(60, func(i int) float64 { return 40 * (1 + 0.25*float64(i)/12) * seasonal(i) })
		key2 := "series|Ticket|closed_on|month|count"
		labels := monthLabels("2021-10-01", 60)
		counts := make([]int, 60)
		for i := range counts {
			counts[i] = int(math.Round(40 * (1 + 0.25*float64(i)/12) * seasonal(i)))
		}
		f.cur[key2] = measure(key2, model.FamilyLongTrend, []string{"Ticket"}, seriesAnswer(GrainMonth, "2021-10-01", monthEnd("2021-10-01", 60), labels, counts, 0), newState, today)
		n := 0
		for _, s := range Detect(f.in()).Signals {
			if s.Family == model.FamilyLongTrend {
				n++
			}
		}
		require.Equal(t, 1, n)
	})
	t.Run("the raw volume trend is the date prop that dates the most entities, then the earliest", func(t *testing.T) {
		counts := func(from string, drop int) []int {
			c := make([]int, 60)
			for i := range c {
				c[i] = int(math.Round(40*(1+0.25*float64(i)/12)*seasonal(i))) - drop
			}
			return c
		}
		series := func(f *detectFixture, key, from string, drop int) {
			f.cur[key] = measure(key, model.FamilyLongTrend, []string{"Ticket"}, seriesAnswer(GrainMonth, from, monthEnd(from, 60), monthLabels(from, 60), counts(from, drop), 0), newState, today)
		}
		published := func(f *detectFixture) []string {
			var ids []string
			for _, s := range Detect(f.in()).Signals {
				if s.Family == model.FamilyLongTrend {
					ids = append(ids, s.Identities[0])
				}
			}
			return ids
		}
		// closed_on sorts first but leaves some tickets undated (still open): opened_on carries the trend
		f := newFixture()
		series(f, "series|Ticket|closed_on|month|count", "2021-10-01", 1)
		series(f, "series|Ticket|opened_on|month|count", "2021-10-01", 0)
		require.Equal(t, []string{"series|Ticket|opened_on|count"}, published(f))
		// as many entities dated, but closed_on's a month later: the earlier opened_on wins
		f = newFixture()
		series(f, "series|Ticket|closed_on|month|count", "2021-11-01", 0)
		series(f, "series|Ticket|opened_on|month|count", "2021-10-01", 0)
		require.Equal(t, []string{"series|Ticket|opened_on|count"}, published(f))
	})
	t.Run("an open finding is kept while it holds at the lower bar", func(t *testing.T) {
		f, key := longFixture(60, func(i int) float64 { return 40 * (1 + 0.25*float64(i)/12) * seasonal(i) })
		f.open[IdentityOf(key)] = true
		out := Detect(f.in())
		s := signalByFamily(t, out, model.FamilyLongTrend, model.FindingInsight)
		requireVerified(t, f, out, s)
	})
}

// A series' complete buckets are kept as points, and its newest three, far from their season's, are a departure the
// notebook may register: out-of-sample buckets confirm it. Neither publishes.
func TestLongSeriesBucketsAndDeparture(t *testing.T) {
	flat := func(i int) float64 { return 100 * seasonal(i) }
	t.Run("a departure from the season", func(t *testing.T) {
		f, key := longFixture(60, func(i int) float64 {
			if i >= 57 {
				return 2.2 * flat(i)
			}
			return flat(i)
		})
		out := Detect(f.in())
		require.Len(t, out.Buckets, 1)
		b := out.Buckets[0]
		require.Equal(t, IdentityOf(key), b.Identity)
		require.Equal(t, BucketSeriesPoint, b.Point)
		require.Len(t, b.Points, 60)
		require.Equal(t, MustDay("2021-10-01"), b.Points[0].Day, "a bucket's point is the day it starts")
		require.Equal(t, MustDay("2026-09-01"), b.Points[59].Day)
		require.Len(t, out.Departures, 1)
		dep := out.Departures[0]
		require.Equal(t, SeriesID(IdentityOf(key), BucketSeriesPoint), dep.Series)
		require.True(t, dep.Eligible)
		require.Less(t, dep.P, 0.1)
		require.Greater(t, dep.Effect, DepartureEffectFloor)
		shift, ok := dep.Test.(model.SeriesShift)
		require.True(t, ok)
		require.True(t, shift.Buckets)
		require.Equal(t, model.DirUp, shift.Dir)
		require.EqualValues(t, 57, shift.Before.N)
		require.Empty(t, signalIDs(out), "a departure is not a finding")
		regs, err := Register(out.Departures, nil)
		require.NoError(t, err)
		require.Len(t, regs, 1, "it clears Benjamini–Hochberg alone")
		nb := Notebook{}
		_, err = nb.Register(Hypothesis{Fingerprint: "dep", Origin: HypDetector{}, Test: regs[0].Test}, time.Now())
		require.NoError(t, err, "its shift can reach the promotion level on three new buckets")
	})
	t.Run("a series in its season is no departure", func(t *testing.T) {
		f, _ := longFixture(60, flat)
		out := Detect(f.in())
		require.Len(t, out.Buckets, 1, "its buckets are kept all the same")
		require.Empty(t, out.Departures, "no deviation from the season at all")
	})
	t.Run("too short a record has neither", func(t *testing.T) {
		f, _ := longFixture(20, flat)
		out := Detect(f.in())
		require.Empty(t, out.Departures)
	})
	t.Run("history that is still building up is no baseline", func(t *testing.T) {
		f, _ := longFixture(60, func(i int) float64 { return 100 * seasonal(i) * math.Min(1, float64(i+1)/20) })
		out := Detect(f.in())
		require.Empty(t, out.Buckets)
		require.Empty(t, out.Departures)
	})
}

// A date prop's days are measures of the long_trend family, which no test counts: only a series is one.
func TestDateValuesAddNoTest(t *testing.T) {
	f := newFixture()
	f.add("values|Deal|created_at", model.FamilyLongTrend, "Deal", groupsAnswer(1, "2023-06-01", 300), nil)
	f.add("series|Deal|created_at|month|count", model.FamilyLongTrend, "Deal", countAnswer(5), nil)
	d := &dctx{in: f.in()}
	require.Equal(t, 2, d.countTests(), "the series' two tests, not the days'")
}

// T1 of the VC fixture: devtools' monthly deals (a few a month) as a share of all deals, falling about 20% a year with
// a dip each Q4, over the five years a monthly series reads. The share is a long trend, not a step.
func TestLongTrendOfADevtoolsShareFalling(t *testing.T) {
	devtools := []int{
		2, 2, 2, 3, 3, 2, 2, 2, 2, 2, 2, 2, 2, 1, 2, 5, 4, 2, 2, 2, 3, 3, 3, 3, 2, 2, 2, 3, 3, 3,
		3, 3, 3, 3, 3, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 1, 1, 1, 2, 2, 2, 2, 2, 2, 2, 2, 2,
	}
	total := make([]int, len(devtools))
	for i := range total {
		total[i] = 8
		if i >= 20 {
			total[i] = 14 // the all-deals step of T2
		}
	}
	from := "2021-10-01"
	n := len(devtools)
	f := newFixture()
	mk := func(key string, counts []int) {
		f.cur[key] = measure(key, model.FamilyLongTrend, []string{"Deal"}, seriesAnswer(GrainMonth, from, monthEnd(from, n), monthLabels(from, n), counts, 0), newState, today)
	}
	mk("series|Deal|sourced_on|month|count", total)
	mk(segmentedKey("series|Deal|sourced_on|month|count", "sector_at_decision", "devtools"), devtools)
	f.add("values|Deal|sector_at_decision", model.FamilyMix, "Deal", groupsAnswer(2, "devtools", 239, "other", 719), nil)
	out := Detect(f.in())
	var share *Signal
	for i, s := range out.Signals {
		if s.Family == model.FamilyLongTrend && s.Identities[0] == IdentityOf(segmentedKey("series|Deal|sourced_on|month|count", "sector_at_decision", "devtools")) {
			share = &out.Signals[i]
		}
	}
	require.NotNil(t, share, "%v", signalIDs(out))
	require.Equal(t, "long_trend.share_down", string(share.Text.Template))
	requireVerified(t, f, out, *share)
	require.NotContains(t, textOf(*share), "stepped")
}

// The rows a series dates before its window are the earliest it has: of two series dating the same number of
// entities, the one with more of them before the window is the type's volume series (T1's share is read on the
// deal's arrival date, not on the list entry's, which an import moved to one day inside the window).
func TestVolumeSeriesCountsTheRowsBeforeItsWindow(t *testing.T) {
	from, n := "2021-10-01", 60
	labels := append([]string{"before"}, monthLabels(from, n)...)
	mk := func(key string, counts []int) Measure {
		return measure(key, model.FamilyLongTrend, []string{"Deal"}, seriesAnswer(GrainMonth, from, monthEnd(from, n), labels, counts, 0), newState, today)
	}
	arrived := mk("series|Deal|sourced_on|month|count", append([]int{225}, repeat(12, n)...))
	listedCounts := append([]int{148}, repeat(12, n)...)
	listedCounts[1+20] += 77 // the import day, in the window
	listed := mk("series|Deal|created_at|month|count", listedCounts)
	ranks := rawRanks([]Measure{listed, arrived})
	require.Equal(t, ranks[arrived.Key].counted, ranks[listed.Key].counted)
	require.Less(t, ranks[arrived.Key].mean, ranks[listed.Key].mean)
	require.True(t, ranks[arrived.Key].outranks(ranks[listed.Key]))
	require.False(t, ranks[listed.Key].outranks(ranks[arrived.Key]))
}

// T2: the deals' dates that follow their arrival step later and blurred (a decision comes months after a sourcing);
// only the type's volume series, the one that dates the most rows and the earliest, publishes the step.
func TestOneRawVolumeStepPerType(t *testing.T) {
	from, n := "2021-10-01", 60
	labels := append([]string{"before"}, monthLabels(from, n)...)
	step := func(at int, lo, hi int) []int {
		out := make([]int, n)
		for i := range out {
			out[i] = lo
			if i >= at {
				out[i] = hi
			}
		}
		return out
	}
	f := newFixture()
	mk := func(key string, before int, counts []int) {
		f.cur[key] = measure(key, model.FamilyLongTrend, []string{"Deal"}, seriesAnswer(GrainMonth, from, monthEnd(from, n), labels, append([]int{before}, counts...), 0), newState, today)
	}
	mk("series|Deal|sourced_on|month|count", 225, step(20, 8, 14))
	mk("series|Deal|decided_on|month|count", 76, step(23, 4, 9))
	mk("series|Deal|last_interaction_on|month|count", 100, step(25, 9, 14))
	out := Detect(f.in())
	var steps []Signal
	for _, s := range out.Signals {
		if s.Family == model.FamilyLongTrend && s.Text.Template == "long_trend.step" {
			steps = append(steps, s)
		}
	}
	require.Equal(t, 1, len(steps), "%v", signalIDs(out))
	require.Equal(t, IdentityOf("series|Deal|sourced_on|month|count")+"|step", steps[0].Identities[0])
	requireVerified(t, f, out, steps[0])
	require.Contains(t, textOf(steps[0]), "around 2023-06")
}

// A step on another date of the type is its own finding unless it repeats the volume step: later, in the same
// direction, within the cycle a row's life takes. The same step the other way, or a year and a half on, publishes.
func TestAStepOnAnotherDateOfTheTypePublishes(t *testing.T) {
	from, n := "2021-10-01", 60
	labels := append([]string{"before"}, monthLabels(from, n)...)
	step := func(at, lo, hi int) []int {
		out := make([]int, n)
		for i := range out {
			out[i] = lo
			if i >= at {
				out[i] = hi
			}
		}
		return out
	}
	steps := func(others map[string][]int) []string {
		f := newFixture()
		mk := func(key string, before int, counts []int) {
			f.cur[key] = measure(key, model.FamilyLongTrend, []string{"Deal"}, seriesAnswer(GrainMonth, from, monthEnd(from, n), labels, append([]int{before}, counts...), 0), newState, today)
		}
		mk("series|Deal|sourced_on|month|count", 225, step(20, 8, 14))
		before := 200
		for _, name := range slices.Sorted(maps.Keys(others)) {
			before -= 10
			mk("series|Deal|"+name+"|month|count", before, others[name])
		}
		out := Detect(f.in())
		var got []string
		for _, s := range out.Signals {
			if s.Family == model.FamilyLongTrend && s.Text.Template == "long_trend.step" {
				requireVerified(t, f, out, s)
				got = append(got, textOf(s))
			}
		}
		sort.Strings(got)
		return got
	}
	volume := "sourced_on on Deal stepped from 8 to 14 a bucket around 2023-06."
	require.Equal(t, []string{volume}, steps(map[string][]int{"decided_on": step(23, 4, 9)}), "a decision three months on is the same step")
	got := steps(map[string][]int{"decided_on": step(23, 4, 9), "renewed_on": step(42, 5, 10)})
	require.Len(t, got, 2, "%v", got)
	require.Contains(t, got, volume)
	require.Contains(t, got[0]+got[1], "renewed_on on Deal stepped from 5 to 10 a bucket around 2025-04")
	got = steps(map[string][]int{"decided_on": step(23, 9, 4)})
	require.Len(t, got, 2, "a fall right after a rise is not its echo: %v", got)
	got = steps(map[string][]int{"decided_on": step(12, 4, 9)})
	require.Len(t, got, 2, "a step before the volume's is not its echo: %v", got)
}

// T5 and T2 on one type: the monthly series (2021-10 on) holds the step of 2023-06; a quarterly one over the ten years
// before it holds the history that starts in 2019-07 under that step. Each is published from the series that sees it,
// and the quarterly one publishes no trend or step of its own.
func TestHistoryStartsUnderALaterStep(t *testing.T) {
	quarter := func(from string, counts []int) Measure {
		key := "series|Deal|sourced_on|quarter|count"
		n := len(counts)
		labels := make([]string, n)
		d := MustDay(from).Time()
		for i := range labels {
			tt := d.AddDate(0, 3*i, 0)
			labels[i] = fmt.Sprintf("%d-Q%d", tt.Year(), (int(tt.Month())-1)/3+1)
		}
		return measure(key, model.FamilyLongTrend, []string{"Deal"}, seriesAnswer(GrainQuarter, from, MustDay(from).Time().AddDate(0, 3*n, 0).Format("2006-01-02"), labels, counts, 0), newState, today)
	}
	counts := append(repeat(0, 5), 2, 1, 2, 1, 2, 1) // 2018-Q1 to 2019-Q2: a deal every other month
	counts = append(counts, repeat(24, 14)...)
	counts = append(counts, 25, 31)
	counts = append(counts, repeat(42, 13)...)
	require.Len(t, counts, 40)

	from, n := "2021-10-01", 60
	labels := append([]string{"before"}, monthLabels(from, n)...)
	months := repeat(8, n)
	months[15], months[19] = 9, 9
	for i := 20; i < n; i++ {
		months[i] = 14
	}
	f := newFixture()
	key := "series|Deal|sourced_on|month|count"
	f.cur[key] = measure(key, model.FamilyLongTrend, []string{"Deal"}, seriesAnswer(GrainMonth, from, monthEnd(from, n), labels, append([]int{225}, months...), 0), newState, today)
	q := quarter("2016-10-01", counts)
	f.cur[q.Key] = q
	out := Detect(f.in())
	var texts []string
	for _, s := range out.Signals {
		if s.Family == model.FamilyLongTrend && s.Tab != model.TabHealth || s.Text.Template == "history.starts" {
			requireVerified(t, f, out, s)
			texts = append(texts, string(s.Text.Template)+": "+textOf(s))
		}
	}
	require.Equal(t, 2, len(texts), "%v", texts)
	require.Contains(t, texts, "long_trend.step: sourced_on on Deal stepped from 8 to 14 a bucket around 2023-06.")
	var start string
	for _, x := range texts {
		if strings.HasPrefix(x, "history.starts") {
			start = x
		}
	}
	require.Contains(t, start, "2019-Q3", start)
	require.Contains(t, out.Notes, Note{model.FamilyLongTrend, IdentityOf("series|Deal|sourced_on|month|count") + "|start", "history starts 2019-Q3"})
}
