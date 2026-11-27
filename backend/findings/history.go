package findings

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The history tiers: a point is a day for DailyDays, a week up to WeeklyDays,
// a month up to KeepDays, then gone.
const (
	DailyDays  = 90
	WeeklyDays = 730
	KeepDays   = 3650
)

// Drift tests need this many points over this many days.
const (
	DriftMinPoints = 12
	DriftMinDays   = 28
	// driftWeekly and driftMonthly bound the resampled series of a long history.
	driftWeekly  = 104
	driftMonthly = 120
	// driftMinBefore is the least points before a step for it to be a SeriesShift:
	// its out-of-sample test needs a level of at least this many.
	driftMinBefore = 12
	// driftPercentFloor and driftDaysFloor are the least change over the span
	// worth a hypothesis: 2 percentage points (a fraction), 2 days.
	driftPercentFloor = 0.02
	driftDaysFloor    = 2
)

func daysSinceMonday(d Day) int { return floorMod(int32(d)+3, 7) }

// monday is the Monday of d's ISO week.
func monday(d Day) Day { return d - Day(daysSinceMonday(d)) }

// firstOfMonth is the first day of d's month; nextMonth the first of the next.
func firstOfMonth(d Day) Day {
	t := d.Time()
	return DayOf(time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC))
}

func nextMonth(d Day) Day {
	t := d.Time()
	return DayOf(time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC))
}

// Compact is the history as it is kept at asOf: a point per day for the
// newest DailyDays; before that whole ISO weeks (all seven days older than
// that) merged into one point on their Monday; before WeeklyDays whole months
// (the month's last week older than that) merged into one point on the 1st;
// older than KeepDays (by the day it is kept under) dropped. Merged points take the N-weighted mean and the
// sum of N. A point is never merged across a split: a split is the day a
// watching hypothesis was registered, and points up to it are before it,
// points after it are out of sample; the after-group's point takes the first
// day after the split when its week or month starts before it. The result
// has no more points than the history (so at most MaxPoints), is itself compact
// (Compact is idempotent at one asOf) and keeps every record's weight.
//
//	h.Compact(today, []Day{registered})
func (h History) Compact(asOf Day, splits []Day) History {
	sp := slices.Clone(splits)
	slices.Sort(sp)
	sp = slices.Compact(sp)
	dailyFrom := asOf - DailyDays
	weeklyFrom := asOf - WeeklyDays

	var out []Point
	var group []Point
	var key, floor Day
	var seg int
	flush := func() {
		if len(group) > 0 {
			out = append(out, merge(group, max(key, floor)))
			group = group[:0]
		}
	}
	for _, p := range h.points {
		k := tierKey(p.Day, dailyFrom, weeklyFrom)
		if k < asOf-KeepDays {
			continue
		}
		// seg splits lie before p; floor is the first day after the last of them
		s := splitsBefore(sp, p.Day)
		lo := Day(math.MinInt32)
		if s > 0 {
			lo = sp[s-1] + 1
		}
		if len(group) > 0 && (s != seg || k != key) {
			flush()
		}
		group, key, floor, seg = append(group, p), k, lo, s
	}
	flush()
	return History{points: out}
}

// splitsBefore is how many of the sorted days lie strictly before d.
func splitsBefore(days []Day, d Day) int {
	i, _ := slices.BinarySearch(days, d)
	return i
}

// tierKey is the day a point of day d is kept under once compacted: the 1st
// of its month if that month's last week is older than weeklyFrom, else the
// Monday of its week if the whole week is older than dailyFrom, else d itself.
// A week that crosses into a younger month is merged into the older month's
// point (at most 6 days' records), so the key is a fixed point: tierKey of a
// key is itself, which makes Compact idempotent.
func tierKey(d, dailyFrom, weeklyFrom Day) Day {
	for range 3 {
		k := d
		if f := firstOfMonth(d); monday(nextMonth(f)-1)+6 < weeklyFrom {
			k = f
		} else if w := monday(d); w+6 < dailyFrom {
			k = w
		}
		if k == d {
			break
		}
		d = k
	}
	return d
}

// Test is the points a drift test reads, at one resolution whatever tiers
// the history is kept in: the raw points when they span DailyDays or less,
// else each complete week (up to a span of WeeklyDays; the newest 104) or
// complete month (the newest 120), N-weighted, on its Monday or 1st. A bucket
// is complete when its last day is before asOf.
func (h History) Test(asOf Day) []Point {
	pts, _ := h.testPoints(asOf)
	return pts
}

// bucket gives a point's resampling key and a bucket ordinal for a test's axis.
type resolution uint8

const (
	rawDays resolution = iota
	weekly
	monthly
)

func (h History) testPoints(asOf Day) ([]Point, resolution) {
	if len(h.points) == 0 {
		return nil, rawDays
	}
	span := int(h.points[len(h.points)-1].Day - h.points[0].Day)
	if span <= DailyDays {
		return h.Points(), rawDays
	}
	res, limit := weekly, driftWeekly
	if span > WeeklyDays {
		res, limit = monthly, driftMonthly
	}
	var out, group []Point
	var key Day
	flush := func() {
		if len(group) == 0 {
			return
		}
		end := key + 6
		if res == monthly {
			end = nextMonth(key) - 1
		}
		if end < asOf {
			out = append(out, merge(group, key))
		}
		group = group[:0]
	}
	for _, p := range h.points {
		k := monday(p.Day)
		if res == monthly {
			k = firstOfMonth(p.Day)
		}
		if k != key {
			flush()
		}
		group, key = append(group, p), k
	}
	flush()
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, res
}

// axis is a test point's position: the day itself, the week or the month number.
func (r resolution) axis(d Day) int32 {
	switch r {
	case weekly:
		return int32((d + 3) / 7)
	case monthly:
		t := d.Time()
		return int32(t.Year()*12 + int(t.Month()) - 1)
	}
	return int32(d)
}

// Testable says whether a series of this unit is drift-tested: only Percent
// and Days. A count is a stock that grows with the business, and dated
// volume is long_trend's job.
func Testable(u Unit) bool {
	switch u.(type) {
	case UnitPercent, UnitDays:
		return true
	}
	return false
}

// SeriesID is a stored series' id, sha256(identity|point) in hex.
func SeriesID(identity, point string) string {
	sum := sha256.Sum256([]byte(identity + "|" + point))
	return hex.EncodeToString(sum[:])
}

// Track is a stored series: a row of foundry_finding_series.
type Track struct {
	Identity, Point string
	Family          model.FindingFamily
	Unit            Unit
	// Basis is the plan's basis the points were measured under; a change of
	// it clears them.
	Basis    string
	History  History
	LastLoad LoadState
	// ResetAt is when a basis change last cleared the points.
	ResetAt *Day
	// UnplannedSince is the day the catalogue stopped planning the key.
	UnplannedSince *Day
}

// ID is the series' id.
func (t Track) ID() string { return SeriesID(t.Identity, t.Point) }

// Sample is one measure's value for a series.
type Sample struct {
	Day     Day
	Value   float64
	Load    LoadState
	Basis   string
	TimeDep bool
}

// Recorded is what Record did with a sample.
type Recorded uint8

const (
	// Appended: the sample is a new point (or joined its day's).
	Appended Recorded = iota
	// Skipped: nothing is new (an Unchanged load, or a time-dependent key already measured today).
	Skipped
	// Reset: the basis changed and the series restarted from this sample. Its
	// hypotheses drop as SeriesReset and its emerging findings go stale as NotMeasurable.
	Reset
)

// Record adds a sample: one point per new LoadState (per day for a
// time-dependent key), the history compacted at asOf around splits. A
// changed Basis restarts the series at this sample, since a series measured
// under another query is another series. The key is planned again.
func (t Track) Record(s Sample, asOf Day, splits []Day) (Track, Recorded, error) {
	if math.IsNaN(s.Value) || math.IsInf(s.Value, 0) {
		return t, Skipped, ErrNotFinite
	}
	out := t
	out.UnplannedSince = nil
	last, have := t.History.Last()
	switch {
	case t.Basis != "" && t.Basis != s.Basis:
		out.History = History{}
		out.ResetAt = &s.Day
		out.Basis, out.LastLoad = s.Basis, s.Load
		out.History = History{}.add(s.Day, s.Value)
		return out, Reset, nil
	case have && !s.TimeDep && s.Load == t.LastLoad:
		return out, Skipped, nil
	case have && s.TimeDep && last.Day == s.Day:
		return out, Skipped, nil
	}
	out.History = t.History.add(s.Day, s.Value).Compact(asOf, splits)
	out.Basis, out.LastLoad = s.Basis, s.Load
	return out, Appended, nil
}

// MarkUnplanned notes the catalogue no longer plans the key, from asOf if not already.
func (t Track) MarkUnplanned(asOf Day) Track {
	if t.UnplannedSince == nil {
		t.UnplannedSince = &asOf
	}
	return t
}

// UnplannedDays is how long an unplanned series is kept.
const UnplannedDays = 90

// MaxSeries is how many series an ontology keeps.
const MaxSeries = 500

// Expired is whether the series has been unplanned long enough to delete.
func (t Track) Expired(asOf Day) bool {
	return t.UnplannedSince != nil && asOf.Sub(*t.UnplannedSince) >= UnplannedDays
}

// Standing is a stored series' place when the ontology is at its cap.
type Standing struct {
	ID string
	// Rank orders keeping: lower is kept first (a goal metric 0, a key behind
	// an open finding 1, a hunt series 2, breaks, flags and coverage 3, the rest 4).
	Rank           uint8
	UnplannedSince *Day
}

// Evict names the series to delete so rows plus incoming fit MaxSeries:
// every expired unplanned series, then (if still over) unplanned ones the
// longest unplanned first, then the highest Rank, the oldest id breaking ties.
func Evict(rows []Standing, incoming int, asOf Day) []string {
	var drop []string
	var keep []Standing
	for _, r := range rows {
		if r.UnplannedSince != nil && asOf.Sub(*r.UnplannedSince) >= UnplannedDays {
			drop = append(drop, r.ID)
		} else {
			keep = append(keep, r)
		}
	}
	over := len(keep) + incoming - MaxSeries
	if over <= 0 {
		return drop
	}
	slices.SortFunc(keep, func(a, b Standing) int {
		switch {
		case (a.UnplannedSince != nil) != (b.UnplannedSince != nil):
			if a.UnplannedSince != nil {
				return -1
			}
			return 1
		case a.UnplannedSince != nil:
			if c := cmp.Compare(*a.UnplannedSince, *b.UnplannedSince); c != 0 {
				return c
			}
		}
		if c := cmp.Compare(b.Rank, a.Rank); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	for _, r := range keep[:min(over, len(keep))] {
		drop = append(drop, r.ID)
	}
	return drop
}

// ErrDriftSpan refuses a history of fewer than DriftMinDays days.
var ErrDriftSpan = errors.New("findings: history spans fewer than 28 days")

// Drift is what the history tests found in one series: a Mann–Kendall trend
// (Yue–Wang corrected) with the Sen line and a Pettitt change point on the
// points Test gives. They never publish; BH over a run's drifts registers hypotheses.
type Drift struct {
	Trend TrendResult
	Step  StepResult
	// Shift is whether two levels fit better than a line, with at least
	// driftMinBefore points before the step: the hypothesis is a SeriesShift,
	// else a SeriesTrend.
	Shift  bool
	Before model.HypLevel // the level before the step, for a shift
	// Dir is the direction of the change over the span.
	Dir model.FindingDir
	// P is one p for the series: min(1, 2·min(trend, step)), the 2 for the two tests.
	P float64
	// Effect is the change over the span, robustly: the median of the last
	// third of the points less the median of the first third, in absolute value.
	Effect float64
	N      int
	Days   int
	// agrees is whether the model that explains the series moves with Dir.
	agrees bool
}

// Meets is whether the change is worth a hypothesis for a series of this
// unit: tested at all (Percent or Days), at least 2 percentage points or 2
// days over the span, and the explaining model moves the same way.
func (d Drift) Meets(u Unit) bool {
	switch u.(type) {
	case UnitPercent:
		return d.agrees && d.Effect >= driftPercentFloor
	case UnitDays:
		return d.agrees && d.Effect >= driftDaysFloor
	}
	return false
}

// Drift tests the history at asOf: it needs DriftMinPoints points of Test
// over DriftMinDays days. The line or the step is reported, whichever leaves
// the smaller squared residual (a trend must not read as a midpoint step).
func (h History) Drift(asOf Day) (Drift, error) {
	pts, res := h.testPoints(asOf)
	if len(pts) < DriftMinPoints {
		return Drift{}, &TooShortError{Have: len(pts), Need: DriftMinPoints}
	}
	if pts[len(pts)-1].Day-pts[0].Day < DriftMinDays {
		return Drift{}, ErrDriftSpan
	}
	obs := make([]Obs, len(pts))
	vals := make([]float64, len(pts))
	for i, p := range pts {
		obs[i] = Obs{T: res.axis(p.Day), V: p.Mean}
		vals[i] = p.Mean
	}
	o := Observations{obs: obs} // days, weeks and months are strictly increasing
	d := Drift{N: len(pts), Days: int(pts[len(pts)-1].Day - pts[0].Day)}
	d.Trend = mannKendall(o, SerialAR1)
	d.Step = pettitt(o, SerialAR1)
	d.P = min(1, 2*min(d.Trend.P, d.Step.P))

	var trendRSS, stepRSS float64
	for i, x := range o.obs {
		r := x.V - d.Trend.Line.At(x.T)
		trendRSS += r * r
		seg := d.Step.Before
		if i >= d.Step.After {
			seg = d.Step.AfterMedian
		}
		r = x.V - seg
		stepRSS += r * r
	}
	d.Shift = stepRSS < trendRSS && d.Step.After >= driftMinBefore
	d.Before = model.HypLevel{Median: d.Step.Before, N: uint16(d.Step.After)}

	third := max(1, len(vals)/3)
	change := median(vals[len(vals)-third:]) - median(vals[:third])
	d.Effect = math.Abs(change)
	d.Dir = model.DirUp
	if change < 0 {
		d.Dir = model.DirDown
	}
	if d.Shift {
		d.agrees = d.Step.Dir() == sign(change)
	} else {
		d.agrees = d.Trend.Dir() == sign(change)
	}
	return d, nil
}

// Hypothesis is the test a registration of this drift makes, for a series.
func (d Drift) Hypothesis(series string) model.HypTest {
	if d.Shift {
		return model.SeriesShift{Series: series, Dir: d.Dir, Before: d.Before}
	}
	return model.SeriesTrend{Series: series, Dir: d.Dir}
}

// Tested is one series' drift test this run, for Register.
type Tested struct {
	Series, Identity string
	P, Effect        float64
	// Eligible is whether it may register: the unit is tested and the change
	// clears the floors (Drift.Meets).
	Eligible bool
	Test     model.HypTest
}

// Registration is a hypothesis to register.
type Registration struct {
	Series, Identity string
	Test             model.HypTest
	Q, Effect        float64
}

// Register picks the hypotheses a run's history tests register: Benjamini–
// Hochberg q < DriftQ over every series tested that run (the family a run
// looked at, eligible or not), then only eligible series with no open change
// or insight on their identity (blocked), ranked by q then effect, at most
// DriftMaxRegistered.
func Register(tested []Tested, blocked map[string]bool) ([]Registration, error) {
	ps := make([]float64, len(tested))
	for i, t := range tested {
		ps[i] = t.P
	}
	q, err := BenjaminiHochberg(ps)
	if err != nil {
		return nil, err
	}
	var picks []Registration
	for i, t := range tested {
		if q[i] < DriftQ && t.Eligible && !blocked[t.Identity] {
			picks = append(picks, Registration{Series: t.Series, Identity: t.Identity, Test: t.Test, Q: q[i], Effect: t.Effect})
		}
	}
	slices.SortStableFunc(picks, func(a, b Registration) int {
		if c := cmp.Compare(a.Q, b.Q); c != 0 {
			return c
		}
		return cmp.Compare(b.Effect, a.Effect)
	})
	return picks[:min(len(picks), DriftMaxRegistered)], nil
}

// Tested is the drift test of a stored series as Register reads it.
func (t Track) Tested(asOf Day) (Tested, error) {
	d, err := t.History.Drift(asOf)
	if err != nil {
		return Tested{}, err
	}
	id := t.ID()
	return Tested{Series: id, Identity: t.Identity, P: d.P, Effect: d.Effect, Eligible: d.Meets(t.Unit), Test: d.Hypothesis(id)}, nil
}
