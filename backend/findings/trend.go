package findings

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// LongKind says which verdict a LongTest expects of a long series.
type LongKind uint8

const (
	// ExpectTrending: a monotone trend, seasonality removed when monthly and long enough.
	ExpectTrending LongKind = iota
	// ExpectStepping: one level shift.
	ExpectStepping
	// ExpectDataStart: the series' history begins where its level jumps from nothing (a backfill window).
	ExpectDataStart
	// ExpectRamp: an adoption ramp at the start, trimmed before the tests.
	ExpectRamp
)

// Stat names a number of a long series' analysis.
type Stat uint8

const (
	// StatBefore and StatAfter are a step's medians before and after it (per bucket).
	StatBefore Stat = iota
	StatAfter
	// StatAt is the bucket where a step, a data start or a ramp's end falls.
	StatAt
	// StatAnnual is a trend's annual Sen slope as a fraction of the median bucket.
	StatAnnual
	// StatYears is the years the tested series spans.
	StatYears
	// StatStart is the bucket where the series' history begins.
	StatStart
)

func seriesRefs(s Series) []EvidenceID {
	switch s := s.(type) {
	case FromAnswer:
		out := []EvidenceID{s.E}
		if s.Bulk != nil {
			out = append(out, s.Bulk.Values, s.Bulk.Count)
		}
		return out
	case FromHistory:
		return []EvidenceID{s.E}
	case FromShare:
		return append(seriesRefs(s.Part), seriesRefs(s.Total)...)
	}
	return nil
}

// ---- buckets ----

// BucketT is the integer place of a bucket on its grain's axis: months, quarters or years from year 0.
func BucketT(g Grain, p Period) int32 {
	t := p.Start.Time()
	switch g {
	case GrainMonth:
		return int32(t.Year()*12 + int(t.Month()) - 1)
	case GrainQuarter:
		return int32(t.Year()*4 + (int(t.Month())-1)/3)
	}
	return int32(t.Year())
}

// BucketPeriod is the days of the bucket at place t.
func BucketPeriod(g Grain, t int32) Period {
	switch g {
	case GrainMonth:
		y, m := int(t)/12, int(t)%12
		p, _ := ParsePeriod(fmt.Sprintf("%04d-%02d", y, m+1))
		return p
	case GrainQuarter:
		y, q := int(t)/4, int(t)%4
		start := MustDay(fmt.Sprintf("%04d-%02d-01", y, q*3+1))
		return Period{start, DayOf(start.Time().AddDate(0, 3, -1))}
	}
	p, _ := ParsePeriod(fmt.Sprintf("%04d", t))
	return p
}

func cadenceOf(g Grain) Cadence {
	switch g {
	case GrainMonth:
		return Monthly
	case GrainQuarter:
		return Quarterly
	}
	return Yearly
}

func grainOf(c Cadence) Grain { return [...]Grain{GrainMonth, GrainQuarter, GrainYear}[c] }

// BulkDays are the days a share of a date prop's rows hold: at least 5% of n and at least 20,
// from its `Values` read (group counts by day): an import date.
func BulkDays(values Groups, n uint64) []Day {
	var out []Day
	for _, g := range values.Groups {
		if g.Null || g.Count < 20 || float64(g.Count) < 0.05*float64(n) {
			continue
		}
		if d, err := ParseDay(g.Key); err == nil {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out
}

// ---- series ----

type seriesData struct {
	obs   Observations
	grain Grain
	// byT is the observations by place, for aligning two series.
	byT map[int32]float64
}

// bucketEcho finds the bucket of a bucketed query in its echo: {"grain", "from", "to"}.
func bucketEcho(answer json.RawMessage) (g Grain, from, to Day, err error) {
	var a struct {
		Echo json.RawMessage `json:"query_echo"`
	}
	if err := json.Unmarshal(answer, &a); err != nil {
		return "", 0, 0, err
	}
	var doc any
	if err := json.Unmarshal(a.Echo, &doc); err != nil {
		return "", 0, 0, err
	}
	var find func(any) map[string]any
	find = func(v any) map[string]any {
		switch v := v.(type) {
		case map[string]any:
			if b, ok := v["bucket"].(map[string]any); ok {
				return b
			}
			for _, e := range v {
				if b := find(e); b != nil {
					return b
				}
			}
		case []any:
			for _, e := range v {
				if b := find(e); b != nil {
					return b
				}
			}
		}
		return nil
	}
	b := find(doc)
	if b == nil {
		return "", 0, 0, errors.New("the answer's query has no bucket")
	}
	gs, _ := b["grain"].(string)
	fs, _ := b["from"].(string)
	ts, _ := b["to"].(string)
	g = Grain(gs)
	if g != GrainMonth && g != GrainQuarter && g != GrainYear {
		return "", 0, 0, fmt.Errorf("grain %q", gs)
	}
	if from, err = ParseDay(fs); err != nil {
		return "", 0, 0, err
	}
	if to, err = ParseDay(ts); err != nil {
		return "", 0, 0, err
	}
	return g, from, to, nil
}

func (e env) seriesData(s Series, since *Day) (seriesData, error) {
	switch s := s.(type) {
	case FromAnswer:
		ev, ok := e.evidence[s.E]
		if !ok {
			return seriesData{}, fmt.Errorf("evidence %q is not in the proof", s.E)
		}
		g, from, to, err := bucketEcho(ev.Answer)
		if err != nil {
			return seriesData{}, err
		}
		var drop []Day
		if s.Bulk != nil {
			vals, ok1 := e.evidence[s.Bulk.Values]
			count, ok2 := e.evidence[s.Bulk.Count]
			if !ok1 || !ok2 {
				return seriesData{}, errors.New("a series' bulk-date reads are not in the proof")
			}
			vg, err := Answered{Answer: vals.Answer}.Groups()
			if err != nil {
				return seriesData{}, err
			}
			n, err := Answered{Answer: count.Answer}.Count()
			if err != nil {
				return seriesData{}, err
			}
			drop = BulkDays(vg, n)
		}
		a := Answered{Answer: ev.Answer}
		groups, err := a.Groups()
		if err != nil {
			return seriesData{}, err
		}
		counts := groups.Groups
		zeroFill := s.Fn == ""
		vals := map[int32]float64{}
		for _, grp := range counts {
			if grp.Null {
				continue
			}
			p, ok := ParseBucket(grp.Key)
			if !ok {
				continue // "before"
			}
			v := float64(grp.Count)
			if !zeroFill {
				fv, ok := grp.Result(s.Fn)
				if !ok {
					continue
				}
				v = fv
			}
			vals[BucketT(g, p)] = v
		}
		first, last := BucketT(g, OnDay(from)), BucketT(g, OnDay(to.Add(-1)))
		var obs []Obs
		for t := first; t <= last; t++ {
			per := BucketPeriod(g, t)
			dropped := slices.ContainsFunc(drop, func(d Day) bool { return d >= per.Start && d <= per.End })
			v, present := vals[t]
			if dropped || (!present && !zeroFill) {
				continue
			}
			obs = append(obs, Obs{T: t, V: v})
		}
		o, err := NewObservations(obs)
		return seriesData{obs: o, grain: g, byT: valuesByT(obs)}, err
	case FromHistory:
		ev, ok := e.evidence[s.E]
		if !ok {
			return seriesData{}, fmt.Errorf("evidence %q is not in the proof", s.E)
		}
		pts, err := HistoryPoints(ev.Answer)
		if err != nil {
			return seriesData{}, err
		}
		var obs []Obs
		for _, p := range pts {
			if since != nil && p.Day <= *since {
				continue
			}
			obs = append(obs, Obs{T: int32(p.Day), V: p.Mean})
		}
		o, err := NewObservations(obs)
		return seriesData{obs: o, byT: valuesByT(obs)}, err
	case FromShare:
		part, err := e.seriesData(s.Part, since)
		if err != nil {
			return seriesData{}, err
		}
		total, err := e.seriesData(s.Total, since)
		if err != nil {
			return seriesData{}, err
		}
		var obs []Obs
		for i := 0; i < part.obs.Len(); i++ {
			x := part.obs.At(i)
			if d, ok := total.byT[x.T]; ok && d > 0 {
				obs = append(obs, Obs{T: x.T, V: 100 * x.V / d}) // in percent, so the effect floors in units mean points
			}
		}
		o, err := NewObservations(obs)
		return seriesData{obs: o.AsPercent(), grain: part.grain, byT: valuesByT(obs)}, err
	}
	return seriesData{}, fmt.Errorf("series %T", s)
}

func valuesByT(obs []Obs) map[int32]float64 {
	m := make(map[int32]float64, len(obs))
	for _, o := range obs {
		m[o.T] = o.V
	}
	return m
}

// ---- history evidence ----

// HistoryAnswer is the answer a History evidence records: a stored series' points, canonical.
func HistoryAnswer(seriesID string, h History) json.RawMessage {
	type pt struct {
		Day  string  `json:"day"`
		N    uint32  `json:"n"`
		Mean float64 `json:"mean"`
	}
	var pts []pt
	for _, p := range h.Points() {
		pts = append(pts, pt{p.Day.String(), p.N, p.Mean})
	}
	out, err := json.Marshal(map[string]any{"kind": "history", "series": seriesID, "points": pts})
	if err != nil {
		panic(fmt.Sprintf("findings: history answer: %v", err)) // fixed shapes always encode
	}
	return out
}

// HistoryPoints reads a History evidence's points.
func HistoryPoints(answer json.RawMessage) ([]Point, error) {
	var a struct {
		Kind   string `json:"kind"`
		Points []struct {
			Day  string  `json:"day"`
			N    uint32  `json:"n"`
			Mean float64 `json:"mean"`
		} `json:"points"`
	}
	if err := json.Unmarshal(answer, &a); err != nil {
		return nil, err
	}
	if a.Kind != "history" {
		return nil, fmt.Errorf("a %q answer is not a history", a.Kind)
	}
	out := make([]Point, len(a.Points))
	for i, p := range a.Points {
		d, err := ParseDay(p.Day)
		if err != nil {
			return nil, err
		}
		out[i] = Point{Day: d, N: p.N, Mean: p.Mean}
	}
	return out, nil
}

// NewHistoryEvidence is the evidence of a stored series' points between from and to: the only way to make
// AtHistory evidence, which the gate checks against the stored series row.
func NewHistoryEvidence(id EvidenceID, seriesID string, h History, from, to Day) (Evidence, error) {
	var kept []Point
	for _, p := range h.Points() {
		if p.Day >= from && p.Day <= to {
			kept = append(kept, p)
		}
	}
	hh, err := NewHistory(kept)
	if err != nil {
		return Evidence{}, err
	}
	read, err := json.Marshal(map[string]any{"history": map[string]any{"series": seriesID, "from": from.String(), "to": to.String()}})
	if err != nil {
		return Evidence{}, err
	}
	return NewEvidence(id, read, AtHistory{SeriesID: seriesID, From: from, To: to}, HistoryAnswer(seriesID, hh))
}

// NewRecorded is the evidence of a stored measure's answer, a baseline a change holds against.
func NewRecorded(id EvidenceID, m Measure, pointers ...string) (Evidence, error) {
	a, ok := m.Answer()
	if !ok {
		return Evidence{}, fmt.Errorf("measure %s has no answer", m.Key)
	}
	ev, err := NewEvidence(id, m.Read, AtRecorded{m.Stamp()}, a.Answer, pointers...)
	ev.Unfilled = a.Unfilled
	return ev, err
}

// ---- evaluation ----

func (e env) evalTrend(c Trend) (Result, error) {
	alphaN, err := e.num(c.Alpha)
	if err != nil {
		return Result{}, err
	}
	alpha := alphaN.InexactFloat64()
	sd, err := e.seriesData(c.Series, c.Since)
	if err != nil {
		return Result{}, err
	}
	up := c.Dir == model.DirUp
	dirNum := map[bool]int{true: 1, false: -1}[up]
	fail := func(f string, a ...any) (Result, error) { return Result{false, fmt.Sprintf(f, a...)}, nil }
	switch t := c.Test.(type) {
	case KendallTest:
		if _, hist := c.Series.(FromHistory); hist && !t.Seasonal {
			// a stored series: the dependence is read off all of its points, as the notebook's looks do
			all, err := e.seriesData(c.Series, nil)
			if err != nil {
				return Result{}, err
			}
			p, slope, err := trendLook(sd.obs, up, obsPoints(all.obs))
			if err != nil {
				return fail("%v", err)
			}
			return Result{p < alpha && slope == dirNum, fmt.Sprintf("p %.2g, slope sign %d", p, slope)}, nil
		}
		var r TrendResult
		if t.Seasonal {
			r, err = SeasonalKendall(sd.obs, MonthsPerYear, CovDetrended)
		} else {
			r, err = MannKendall(sd.obs, SerialAR1)
		}
		if err != nil {
			return fail("%v", err)
		}
		p := r.OneSided(up)
		return Result{p < alpha && sign(r.Line.Slope) == dirNum, fmt.Sprintf("p %.2g, slope %.3g", p, r.Line.Slope)}, nil
	case StepTest:
		r, err := Pettitt(sd.obs, SerialAR1)
		if err != nil {
			return fail("%v", err)
		}
		return Result{r.P < alpha && r.Dir() == dirNum, fmt.Sprintf("p %.2g", r.P)}, nil
	case Shift:
		// out of sample: the points after Since against the ones before it
		all, err := e.seriesData(c.Series, nil)
		if err != nil {
			return Result{}, err
		}
		var before, after []float64
		for i := 0; i < all.obs.Len(); i++ {
			x := all.obs.At(i)
			if c.Since != nil && x.T > int32(*c.Since) {
				after = append(after, x.V)
			} else {
				before = append(before, x.V)
			}
		}
		if uint16(len(before)) < t.Before.N {
			return fail("%d earlier points; %d needed", len(before), t.Before.N)
		}
		side := Less
		if up {
			side = Greater
		}
		r, err := MannWhitney(after, before, side)
		if err != nil {
			return fail("%v", err)
		}
		p := shiftP(r.P, len(after), obsPoints(all.obs))
		return Result{p < alpha, fmt.Sprintf("p %.2g", p)}, nil
	case LongTest:
		a, err := AnalyzeLong(sd.obs, t.Cadence)
		var tooShort *TooShortError
		if err != nil && !errors.As(err, &tooShort) {
			return fail("%v", err)
		}
		if t.Expect == ExpectRamp {
			return Result{a.Ramp, "ramp"}, nil
		}
		if tooShort != nil {
			return fail("%v", err)
		}
		if t.Expect == ExpectDataStart {
			if alpha >= AlphaKeep {
				return Result{a.KeepsStart(), "data start"}, nil
			}
			_, ok := a.OpensStart(uint16(math.Round(AlphaFamily / alpha)))
			return Result{ok, "data start"}, nil
		}
		var v Long
		if alpha >= AlphaKeep {
			var was Long = Trending{Dir: dirNum}
			if t.Expect == ExpectStepping {
				was = Stepping{Dir: dirNum}
			}
			if a.Keeps(was) {
				v = was
			} else {
				v = NoLong{}
			}
		} else {
			v = a.Opens(uint16(math.Round(AlphaFamily / alpha)))
		}
		switch v := v.(type) {
		case Trending:
			return Result{t.Expect == ExpectTrending && v.Dir == dirNum, fmt.Sprintf("trend p %.2g", v.P)}, nil
		case Stepping:
			return Result{t.Expect == ExpectStepping && v.Dir == dirNum, fmt.Sprintf("step p %.2g", v.P)}, nil
		}
		return fail("no long-horizon verdict")
	}
	return Result{}, fmt.Errorf("trend test %T", c.Test)
}

// longStat is a number of a long series' analysis.
func (e env) longStat(o LongStat) (Value, error) {
	sd, err := e.seriesData(o.Series, nil)
	if err != nil {
		return nil, err
	}
	a, err := AnalyzeLong(sd.obs, o.Cadence)
	var tooShort *TooShortError
	if err != nil && !errors.As(err, &tooShort) {
		return nil, err
	}
	g := grainOf(o.Cadence)
	switch o.Stat {
	case StatStart:
		if tooShort != nil {
			return nil, tooShort
		}
		s, ok := a.start()
		if !ok {
			return nil, errors.New("the series' history does not begin in it")
		}
		return BucketPeriod(g, a.Obs.At(s.After).T), nil
	case StatBefore, StatAfter, StatAt:
		if a.Obs.Len() == 0 {
			return nil, errors.New("no series")
		}
		if o.Stat == StatAt && a.Ramp {
			return BucketPeriod(g, a.RampUntil), nil
		}
		if tooShort != nil {
			return nil, tooShort
		}
		s := a.Step
		switch o.Stat {
		case StatBefore:
			return NumFloat(s.Before), nil
		case StatAfter:
			return NumFloat(s.AfterMedian), nil
		}
		return BucketPeriod(g, a.Obs.At(s.After).T), nil
	case StatAnnual:
		if tooShort != nil {
			return nil, tooShort
		}
		if a.Median == 0 {
			return nil, errors.New("a zero median")
		}
		return NumFloat(math.Abs(a.Trend.Line.Slope*float64(o.Cadence.perYear())) / math.Abs(a.Median)), nil
	case StatYears:
		if a.Obs.Len() == 0 {
			return nil, errors.New("no series")
		}
		span := float64(a.Obs.At(a.Obs.Len()-1).T - a.Obs.At(0).T + 1)
		return NumFloat(span / float64(o.Cadence.perYear())), nil
	}
	return nil, fmt.Errorf("stat %d", o.Stat)
}
