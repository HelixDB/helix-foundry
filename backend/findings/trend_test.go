package findings

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestBucketAxis(t *testing.T) {
	for _, g := range []Grain{GrainMonth, GrainQuarter, GrainYear} {
		for _, label := range map[Grain][]string{GrainMonth: {"2024-02", "2026-12"}, GrainQuarter: {"2025-Q3"}, GrainYear: {"2020"}}[g] {
			p, ok := ParseBucket(label)
			require.True(t, ok)
			tt := BucketT(g, p)
			require.Equal(t, p, BucketPeriod(g, tt), label)
		}
	}
	require.Equal(t, Monthly, cadenceOf(GrainMonth))
	require.Equal(t, Quarterly, cadenceOf(GrainQuarter))
	require.Equal(t, Yearly, cadenceOf(GrainYear))
	require.Equal(t, GrainQuarter, grainOf(Quarterly))
}

func TestSeriesFromAnswer(t *testing.T) {
	labels := monthLabels("2024-01-01", 12)
	counts := []int{5, 6, 0, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	answer := seriesAnswer(GrainMonth, "2024-01-01", "2025-01-01", labels, counts, 3)
	e := newEnv([]Evidence{{ID: "a", Answer: answer}})
	sd, err := e.seriesData(FromAnswer{E: "a", Pointer: "/result/groups"}, nil)
	require.NoError(t, err)
	require.Equal(t, 12, sd.obs.Len(), "an empty bucket is a zero, from the read's own bounds")
	require.Equal(t, 0.0, sd.obs.At(2).V)
	require.Equal(t, GrainMonth, sd.grain)

	t.Run("a bulk day drops its bucket", func(t *testing.T) {
		vals := groupsAnswer(60, "2024-04-01", 120, "2024-05-03", 3)
		count := countAnswer(1000)
		e := newEnv([]Evidence{{ID: "a", Answer: answer}, {ID: "v", Answer: vals}, {ID: "c", Answer: count}})
		sd, err := e.seriesData(FromAnswer{E: "a", Pointer: "/result/groups", Bulk: &BulkSource{"v", "c"}}, nil)
		require.NoError(t, err)
		require.Equal(t, 11, sd.obs.Len(), "April is a gap, not a zero")
		_, err = newEnv([]Evidence{{ID: "a", Answer: answer}}).seriesData(FromAnswer{E: "a", Bulk: &BulkSource{"v", "c"}}, nil)
		require.Error(t, err)
	})
	t.Run("a share of the whole", func(t *testing.T) {
		part := seriesAnswer(GrainMonth, "2024-01-01", "2025-01-01", labels, repeat(10, 12), 0)
		total := seriesAnswer(GrainMonth, "2024-01-01", "2025-01-01", labels, repeat(40, 12), 0)
		e := newEnv([]Evidence{{ID: "p", Answer: part}, {ID: "t", Answer: total}})
		sd, err := e.seriesData(FromShare{FromAnswer{E: "p"}, FromAnswer{E: "t"}}, nil)
		require.NoError(t, err)
		require.InDelta(t, 25, sd.obs.At(0).V, 1e-12, "a share is in percent, so the effect floors mean points")
		require.True(t, sd.obs.percent, "a share is marked as percent: no per-bucket floor of counts applies to it")
		counted, err := e.seriesData(FromAnswer{E: "p"}, nil)
		require.NoError(t, err)
		require.False(t, counted.obs.percent)
	})
	t.Run("a fold leaves a bucket with none as a gap", func(t *testing.T) {
		ga := json.RawMessage(`{"kind":"query","query_echo":{"return":{"aggregate":{"group_by":{"at":0,"prop":"d","bucket":{"grain":"quarter","from":"2024-01-01","to":"2025-01-01"}}}}},"result":{"kind":"fold","groups":[{"key":"2024-Q1","results":{"count":3,"sum":10.5},"values":3},{"key":"2024-Q3","results":{"count":0,"sum":null},"values":0},{"key":"2024-Q4","results":{"count":2,"sum":12},"values":2}],"total_groups":3,"total":{"results":{"count":5,"sum":22.5},"values":5}}}`)
		sd, err := newEnv([]Evidence{{ID: "a", Answer: ga}}).seriesData(FromAnswer{E: "a", Fn: "sum"}, nil)
		require.NoError(t, err)
		require.Equal(t, 2, sd.obs.Len())
		require.Equal(t, GrainQuarter, sd.grain)
	})
	for name, bad := range map[string]json.RawMessage{
		"no bucket":   json.RawMessage(`{"kind":"query","query_echo":{"start":{}},"result":{"kind":"group_count","groups":[],"total_groups":0}}`),
		"a bad grain": json.RawMessage(`{"kind":"query","query_echo":{"bucket":{"grain":"week","from":"2024-01-01","to":"2025-01-01"}},"result":{"kind":"group_count","groups":[],"total_groups":0}}`),
		"a bad from":  json.RawMessage(`{"kind":"query","query_echo":{"bucket":{"grain":"month","from":"x","to":"2025-01-01"}},"result":{"kind":"group_count","groups":[],"total_groups":0}}`),
		"a bad to":    json.RawMessage(`{"kind":"query","query_echo":{"bucket":{"grain":"month","from":"2024-01-01","to":"x"}},"result":{"kind":"group_count","groups":[],"total_groups":0}}`),
		"not json":    json.RawMessage(`{`),
	} {
		_, err := newEnv([]Evidence{{ID: "a", Answer: bad}}).seriesData(FromAnswer{E: "a"}, nil)
		require.Error(t, err, name)
	}
	_, err = newEnv(nil).seriesData(FromAnswer{E: "a"}, nil)
	require.Error(t, err)
	_, err = newEnv(nil).seriesData(FromHistory{"a"}, nil)
	require.Error(t, err)
	_, err = newEnv(nil).seriesData(badSeries{}, nil)
	require.Error(t, err)
}

type badSeries struct{}

func (badSeries) series() {}

func TestTrendTests(t *testing.T) {
	// 40 daily points: flat 0.1 for 14, then rising with alternating noise
	h := hist(54, func(i int) float64 {
		if i < 14 {
			return 0.10
		}
		return 0.10 + 0.002*float64(i-13) + 0.0005*float64(1-2*(i%2))
	})
	reg := h.Points()[13].Day
	a := func(f float64) Operand { return Const{Name: "n", V: NumFloat(f)} }
	e := []Evidence{{ID: "h", Answer: HistoryAnswer("s", h)}}
	eval := func(c Trend) Result {
		r, err := Eval(c, e)
		require.NoError(t, err)
		return r
	}
	require.True(t, eval(Trend{Series: FromHistory{"h"}, Test: KendallTest{}, Dir: model.DirUp, Alpha: a(1e-4), Since: &reg}).Holds)
	require.False(t, eval(Trend{Series: FromHistory{"h"}, Test: KendallTest{}, Dir: model.DirDown, Alpha: a(1e-4), Since: &reg}).Holds)
	require.True(t, eval(Trend{Series: FromHistory{"h"}, Test: StepTest{}, Dir: model.DirUp, Alpha: a(0.05)}).Holds)
	require.False(t, eval(Trend{Series: FromHistory{"h"}, Test: StepTest{}, Dir: model.DirDown, Alpha: a(0.05)}).Holds)
	shift := Trend{Series: FromHistory{"h"}, Test: Shift{model.HypLevel{Median: 0.1, N: 12}}, Dir: model.DirUp, Alpha: a(1e-3), Since: &reg}
	require.True(t, eval(shift).Holds)
	shift.Test = Shift{model.HypLevel{Median: 0.1, N: 60}}
	require.False(t, eval(shift).Holds, "fewer earlier points than it claims")
	shift.Test = Shift{model.HypLevel{Median: 0.1, N: 12}}
	shift.Dir = model.DirDown
	require.False(t, eval(shift).Holds)
	short := Trend{Series: FromHistory{"h"}, Test: KendallTest{}, Dir: model.DirUp, Alpha: a(1e-4), Since: func() *Day { d := h.Points()[52].Day; return &d }()}
	require.False(t, eval(short).Holds, "too few points to test")
	_, err := Eval(Trend{Series: FromHistory{"h"}, Test: badTest{}, Dir: model.DirUp, Alpha: a(0.1)}, e)
	require.Error(t, err)
	_, err = Eval(Trend{Series: FromHistory{"zz"}, Test: StepTest{}, Dir: model.DirUp, Alpha: a(0.1)}, e)
	require.Error(t, err)
	_, err = Eval(Trend{Series: FromHistory{"h"}, Test: StepTest{}, Dir: model.DirUp, Alpha: Ref{"zz", "/x"}}, e)
	require.Error(t, err)
	hs, err := HistoryPoints(HistoryAnswer("s", h))
	require.NoError(t, err)
	require.Len(t, hs, 54)
	_, err = HistoryPoints(countAnswer(1))
	require.Error(t, err)
	_, err = HistoryPoints(json.RawMessage(`{"kind":"history","points":[{"day":"x"}]}`))
	require.Error(t, err)

	t.Run("history stats", func(t *testing.T) {
		since := reg
		st := func(k HistStatKind) Value {
			v, err := Resolve(HistStat{E: "h", Since: &since, Stat: k}, e)
			require.NoError(t, err)
			return v
		}
		require.Equal(t, NumInt(40), st(HSCount))
		require.Equal(t, OnDay(reg.Add(1)), st(HSFirst))
		require.InDelta(t, 0.1, st(HSMeanBefore).(Num).D.InexactFloat64(), 1e-9)
		require.Greater(t, st(HSMean).(Num).D.InexactFloat64(), 0.1)
		require.InDelta(t, 0.014, st(HSSlopeWeek).(Num).D.InexactFloat64(), 1e-3, "0.002 a day, seven days")
		_, err := Resolve(HistStat{E: "zz"}, e)
		require.Error(t, err)
		_, err = Resolve(HistStat{E: "h", Since: &today, Stat: HSFirst}, e)
		require.Error(t, err, "no point after today")
		_, err = Resolve(HistStat{E: "h", Since: &today, Stat: HSSlopeWeek}, e)
		require.Error(t, err)
		_, err = Resolve(HistStat{E: "h", Stat: HistStatKind(99)}, e)
		require.Error(t, err)
		_, err = Resolve(HistStat{E: "h", Since: &today, Stat: HSMean}, e)
		require.Error(t, err)
	})
	t.Run("projection", func(t *testing.T) {
		line := hist(20, func(i int) float64 { return 500 + 3*float64(i) })
		pe := []Evidence{{ID: "h", Answer: HistoryAnswer("s", line)}}
		v, err := Resolve(Project{Series: FromHistory{"h"}, At: today.Add(10)}, pe)
		require.NoError(t, err)
		require.InDelta(t, 500+3*29, v.(Num).D.InexactFloat64(), 1e-6)
		_, err = Resolve(Project{Series: FromHistory{"h"}, At: today}, []Evidence{{ID: "h", Answer: HistoryAnswer("s", hist(5, func(int) float64 { return 1 }))}})
		require.Error(t, err)
		n, err := Resolve(PointCount{FromHistory{"h"}}, pe)
		require.NoError(t, err)
		require.Equal(t, NumInt(20), n)
	})
}

type badTest struct{}

func (badTest) trendTest() {}

func TestLongStats(t *testing.T) {
	f, key := longFixture(60, func(i int) float64 {
		if i < 30 {
			return 20 + float64(i%3)
		}
		return 35 + float64(i%3)
	})
	a := mustAnswer(f.cur[key]).Answer
	e := newEnv([]Evidence{{ID: "a", Answer: a}})
	s := FromAnswer{E: "a", Pointer: "/result/groups"}
	val := func(st Stat) Value {
		v, err := e.longStat(LongStat{Series: s, Cadence: Monthly, Stat: st})
		require.NoError(t, err)
		return v
	}
	require.InDelta(t, 21, val(StatBefore).(Num).D.InexactFloat64(), 1.5)
	require.InDelta(t, 36, val(StatAfter).(Num).D.InexactFloat64(), 1.5)
	require.Equal(t, "2024-04", val(StatAt).(Period).Label())
	require.Equal(t, 5.0, math.Round(val(StatYears).(Num).D.InexactFloat64()))
	require.GreaterOrEqual(t, val(StatAnnual).(Num).D.InexactFloat64(), 0.0)
	// the verdicts
	for _, tc := range []struct {
		expect LongKind
		dir    model.FindingDir
		alpha  float64
		want   bool
	}{
		{ExpectStepping, model.DirUp, 0.005, true},
		{ExpectStepping, model.DirDown, 0.005, false},
		{ExpectTrending, model.DirUp, 0.005, false},
		{ExpectStepping, model.DirUp, 0.05, true},
		{ExpectStepping, model.DirDown, 0.05, false},
		{ExpectTrending, model.DirUp, 0.05, false},
		{ExpectRamp, model.DirUp, 0.05, false},
	} {
		r, err := Eval(Trend{Series: s, Test: LongTest{Monthly, tc.expect}, Dir: tc.dir, Alpha: Const{Name: "a", V: NumFloat(tc.alpha)}}, []Evidence{{ID: "a", Answer: a}})
		require.NoError(t, err)
		require.Equal(t, tc.want, r.Holds, "%v %v %v", tc.expect, tc.dir, tc.alpha)
	}
	_, err := e.longStat(LongStat{Series: FromAnswer{E: "zz"}, Cadence: Monthly})
	require.Error(t, err)
	_, err = e.longStat(LongStat{Series: s, Cadence: Monthly, Stat: Stat(99)})
	require.Error(t, err)
	short, _ := longFixture(10, func(i int) float64 { return 30 })
	se := newEnv([]Evidence{{ID: "a", Answer: mustAnswer(short.cur[key]).Answer}})
	_, err = se.longStat(LongStat{Series: s, Cadence: Monthly, Stat: StatAnnual})
	require.Error(t, err, "a series too short to test")
	r, err := se.evalTrend(Trend{Series: s, Test: LongTest{Monthly, ExpectTrending}, Dir: model.DirUp, Alpha: Const{Name: "a", V: NumFloat(0.005)}})
	require.NoError(t, err)
	require.False(t, r.Holds)
}
