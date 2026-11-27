package findings

import (
	"encoding/json"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// ev makes an evidence of a hand-written answer with its pointers resolved.
func ev(t *testing.T, id EvidenceID, answer json.RawMessage, ptrs ...string) Evidence {
	t.Helper()
	e, err := NewEvidence(id, json.RawMessage(`{"query":{}}`), AtLive{Stamp{LoadID: testLoad, State: newState, AskedOn: today}}, answer, ptrs...)
	require.NoError(t, err)
	return e
}

func n(i int64) Const     { return Const{Name: "n", V: NumInt(i)} }
func ref(e, p string) Ref { return Ref{EvidenceID(e), p} }

func TestOperands(t *testing.T) {
	e := []Evidence{
		ev(t, "a", countAnswer(10), "/result/count"),
		ev(t, "b", countAnswer(40), "/result/count"),
		ev(t, "d", rowsAnswer(1, row(`"2024-05-01"`, `"2024-03"`)), "/result/rows/0/cells/0", "/result/rows/0/cells/1"),
	}
	a, b := ref("a", "/result/count"), ref("b", "/result/count")
	d0, d1 := ref("d", "/result/rows/0/cells/0"), ref("d", "/result/rows/0/cells/1")
	val := func(o Operand) Value {
		v, err := Resolve(o, e)
		require.NoError(t, err)
		return v
	}
	num := func(o Operand) string { return val(o).(Num).D.Round(6).String() }
	require.Equal(t, "10", num(a))
	require.Equal(t, "0.25", num(Ratio{a, b}))
	require.Equal(t, "-30", num(Diff{a, b}))
	require.Equal(t, "3", num(RelChange{a, b}))
	require.Equal(t, "30", num(Abs{Diff{a, b}}))
	require.Equal(t, "40", num(Max{a, b}))
	require.Equal(t, "400", num(Mul{a, b}))
	require.Equal(t, "50", num(Sum{[]Operand{a, b}}))
	require.Equal(t, "3.162278", num(Sqrt{a}))
	require.Equal(t, "40", num(Extrapolate{[]Operand{n(10), n(20), n(30)}}))
	require.Equal(t, "5", num(Dispersion{[]Operand{n(10), n(20), n(30)}}))
	require.Equal(t, "1", num(Dispersion{[]Operand{n(5), n(5), n(5)}}), "never under Poisson")
	require.Equal(t, "1", num(Dispersion{[]Operand{n(0), n(0)}}))
	require.Equal(t, OnDay(MustDay("2024-05-01")), val(Latest{[]Ref{d1, d0, ref("zz", "/nowhere")}}), "a branch that has nothing is skipped")
	require.Equal(t, "31", num(DaysBetween{d1, d0}))

	for name, o := range map[string]Operand{
		"division by zero":                  Ratio{a, n(0)},
		"a relative change of 0":            RelChange{n(0), a},
		"the root of a negative":            Sqrt{n(-1)},
		"one window":                        Extrapolate{[]Operand{n(1)}},
		"one window of dispersion":          Dispersion{[]Operand{n(1)}},
		"latest of nothing":                 Latest{[]Ref{ref("zz", "/x")}},
		"a missing evidence":                ref("zz", "/x"),
		"a missing pointer":                 ref("a", "/result/nothing"),
		"a constant with no value":          Const{Name: "n"},
		"a period where a number is needed": Diff{d0, a},
		"days between numbers":              DaysBetween{a, b},
		"latest of numbers":                 Latest{[]Ref{a}},
		"a long stat with no evidence":      LongStat{Series: FromAnswer{E: "zz"}, Cadence: Monthly, Stat: StatYears},
	} {
		_, err := Resolve(o, e)
		require.Error(t, err, name)
	}
	require.Equal(t, []EvidenceID{"a", "b"}, Refs(Ratio{a, Ratio{b, a}}))
	require.Equal(t, []EvidenceID{"d"}, Refs(Latest{[]Ref{d0, d1}}))
	require.Equal(t, []EvidenceID{"a"}, Refs(LongStat{Series: FromAnswer{E: "a", Bulk: nil}}))
	require.Equal(t, []EvidenceID{"x", "v", "c"}, Refs(Project{Series: FromAnswer{E: "x", Bulk: &BulkSource{"v", "c"}}}))
	require.Equal(t, []EvidenceID{"x"}, Refs(PointCount{FromHistory{"x"}}))
	require.Equal(t, []EvidenceID{"h"}, Refs(HistStat{E: "h"}))
	require.Equal(t, []EvidenceID{"p", "q"}, Refs(LongStat{Series: FromShare{FromHistory{"p"}, FromHistory{"q"}}}))
}

func TestPeriodComparisons(t *testing.T) {
	e := []Evidence{ev(t, "d", rowsAnswer(1, row(`"2024-05-02"`, `"2023-03-14"`, `"2023-03"`, `"2023-03-20"`)),
		"/result/rows/0/cells/0", "/result/rows/0/cells/1", "/result/rows/0/cells/2", "/result/rows/0/cells/3")}
	c := func(i int) Ref { return ref("d", "/result/rows/0/cells/"+string(rune('0'+i))) }
	for _, tc := range []struct {
		name string
		l    Operand
		op   Op
		r    Operand
		want bool
	}{
		{"a round after a pass", c(0), Gt, c(1), true},
		{"a pass is not after a round", c(1), Gt, c(0), false},
		{"a month overlapping a day is not after it", c(2), Gt, c(1), false},
		{"a month overlapping a day is not before it", c(2), Lt, c(3), false},
		{"a day before a month", Ref{"d", "/result/rows/0/cells/1"}, Lt, c(0), true},
		{"on or after", c(0), Ge, c(1), true},
		{"on or before", c(1), Le, c(0), true},
		{"the same period", c(1), Eq, c(1), true},
		{"another period", c(1), Ne, c(3), true},
		{"a month is not a day", c(2), Eq, c(1), false},
	} {
		r, err := Eval(Compare{tc.l, tc.op, tc.r}, e)
		require.NoError(t, err, tc.name)
		require.Equal(t, tc.want, r.Holds, tc.name)
	}
	_, err := Eval(Compare{c(0), Gt, n(1)}, e)
	require.Error(t, err, "a period against a number")
	_, err = Eval(Compare{n(1), Gt, c(0)}, e)
	require.Error(t, err, "a number against a period")
	_, err = Eval(Compare{n(1), Op("~"), n(2)}, e)
	require.Error(t, err, "no such comparison")
	_, err = Eval(Compare{c(0), Op("~"), c(1)}, e)
	require.Error(t, err)
}

func TestNumberComparisons(t *testing.T) {
	for _, tc := range []struct {
		op   Op
		l, r int64
		want bool
	}{
		{Lt, 1, 2, true}, {Lt, 2, 2, false}, {Le, 2, 2, true}, {Gt, 3, 2, true}, {Gt, 2, 2, false}, {Ge, 2, 2, true}, {Eq, 2, 2, true}, {Eq, 2, 3, false}, {Ne, 2, 3, true}, {Ne, 2, 2, false},
	} {
		r, err := Eval(Compare{n(tc.l), tc.op, n(tc.r)}, nil)
		require.NoError(t, err)
		require.Equal(t, tc.want, r.Holds, "%d %s %d", tc.l, tc.op, tc.r)
	}
}

func TestPresenceClaims(t *testing.T) {
	explainOK := json.RawMessage(`{"kind":"explain","root":1,"steps":[]}`)
	explainNo := json.RawMessage(`{"kind":"explain","root":null,"steps":[]}`)
	violations := json.RawMessage(`{"kind":"violations","records":[{"violation_key":"k"}],"next":null}`)
	noViolations := json.RawMessage(`{"kind":"violations","records":[],"next":null}`)
	for name, tc := range map[string]struct {
		c    Claim
		a    json.RawMessage
		want bool
		err  bool
	}{
		"an explain with a root holds":    {Holds{"x"}, explainOK, true, false},
		"an explain without one does not": {Holds{"x"}, explainNo, false, false},
		"a violation holds":               {Holds{"x"}, violations, true, false},
		"no violation does not":           {Holds{"x"}, noViolations, false, false},
		"a count above zero holds":        {Holds{"x"}, countAnswer(2), true, false},
		"a count of zero does not":        {Holds{"x"}, countAnswer(0), false, false},
		"rows answer is no flag":          {Holds{"x"}, rowsAnswer(1, row(`1`)), false, true},
		"rows are non-empty":              {NonEmpty{"x"}, rowsAnswer(1, row(`1`)), true, false},
		"no rows are empty":               {NonEmpty{"x"}, rowsAnswer(0), false, false},
		"a count is non-empty":            {NonEmpty{"x"}, countAnswer(1), true, false},
		"groups are non-empty":            {NonEmpty{"x"}, groupsAnswer(1, "a", 1), true, false},
		"no groups are empty":             {NonEmpty{"x"}, groupsAnswer(0), false, false},
		"an aggregate over values":        {NonEmpty{"x"}, query(`{"kind":"aggregate","value":1,"values":3}`), true, false},
		"an aggregate over none":          {NonEmpty{"x"}, query(`{"kind":"aggregate","value":null,"values":0}`), false, false},
		"a fold with groups":              {NonEmpty{"x"}, foldAnswer(`["count"]`, 1, foldTotal(1, 0, 1), foldGroup(`"a"`, 1, 1)), true, false},
		"an explain is no query":          {NonEmpty{"x"}, explainOK, false, true},
		"not json":                        {NonEmpty{"x"}, json.RawMessage(`{`), false, true},
	} {
		e := Evidence{ID: "x", Answer: tc.a}
		r, err := Eval(tc.c, []Evidence{e})
		if tc.err {
			require.Error(t, err, name)
			continue
		}
		require.NoError(t, err, name)
		require.Equal(t, tc.want, r.Holds, name)
	}
	_, err := Eval(Holds{"missing"}, nil)
	require.Error(t, err)
	_, err = Eval(NonEmpty{"missing"}, nil)
	require.Error(t, err)
	_, err = Eval(Ranked{E: "missing"}, nil)
	require.Error(t, err)
}

func TestRankedClaim(t *testing.T) {
	groups := foldAnswer(`["sum"]`, 3, foldTotal(10, 0, 100), foldGroup(entityValue("A", "a1"), 5, 60), foldGroup(entityValue("A", "a2"), 3, 30), foldGroup(entityValue("A", "a3"), 2, 10))
	e := []Evidence{{ID: "x", Answer: groups}}
	for _, tc := range []struct {
		id     string
		within int
		want   bool
	}{{"a1", 1, true}, {"a2", 1, false}, {"a2", 2, true}, {"a9", 3, false}} {
		r, err := Eval(Ranked{E: "x", Entity: EntityRef{"A", tc.id}, Within: tc.within}, e)
		require.NoError(t, err)
		require.Equal(t, tc.want, r.Holds, "%s within %d", tc.id, tc.within)
	}
	rows := rowsAnswer(2, row(entityCell("A", "r1"), `1`), row(entityCell("A", "r2"), `1`))
	r, err := Eval(Ranked{E: "x", Entity: EntityRef{"A", "r2"}, Within: 2}, []Evidence{{ID: "x", Answer: rows}})
	require.NoError(t, err)
	require.True(t, r.Holds)
}

func TestStatisticClaims(t *testing.T) {
	c := func(f float64) Operand { return Const{Name: "n", V: NumFloat(f)} }
	zero := func(cl Claim) Result { r, err := Eval(cl, nil); require.NoError(t, err); return r }
	t.Run("minimum support", func(t *testing.T) {
		require.True(t, zero(MinSupport{N: c(30), AtLeast: c(30)}).Holds)
		require.False(t, zero(MinSupport{N: c(29), AtLeast: c(30)}).Holds)
	})
	t.Run("welch", func(t *testing.T) {
		z := ZScore{Mean1: c(30), Var1: c(25), N1: c(100), Mean2: c(20), Var2: c(25), N2: c(100), AtLeast: c(4)}
		require.True(t, zero(z).Holds)
		z.AtLeast = c(20)
		require.False(t, zero(z).Holds)
		z.AtLeast, z.N1 = c(1), c(1)
		require.False(t, zero(z).Holds, "a group of one has no variance")
		z.N1, z.Var1, z.Var2 = c(100), c(0), c(0)
		require.False(t, zero(z).Holds, "no variance")
	})
	t.Run("count z", func(t *testing.T) {
		z := CountZ{X: c(60), Expected: c(42), Dispersion: c(1), AtLeast: c(2.5)}
		require.True(t, zero(z).Holds)
		z.X = c(24)
		require.True(t, zero(z).Holds, "either way")
		z.X = c(45)
		require.False(t, zero(z).Holds)
	})
	t.Run("two proportions", func(t *testing.T) {
		z := TwoProp{X1: c(30), N1: c(100), X2: c(12), N2: c(100), AtLeast: c(2.5), MinDiff: c(10)}
		require.True(t, zero(z).Holds)
		z.MinDiff = c(30)
		require.False(t, zero(z).Holds, "z holds, ten points do not")
		z.MinDiff, z.AtLeast = c(10), c(9)
		require.False(t, zero(z).Holds)
		z.N1 = c(0)
		require.False(t, zero(z).Holds, "an empty group")
	})
	t.Run("an outlier group", func(t *testing.T) {
		var gs [][3]float64
		var groups []string
		for i, g := range [][3]float64{{40, 30, 4}, {100, 10, 4}, {100, 10, 4}} {
			gs = append(gs, g)
			groups = append(groups, foldGroup(`"g`+string(rune('a'+i))+`"`, int(g[0]), g[0], g[1], g[2]))
		}
		nn, mean, variance := foldStats(gs)
		answer := foldAnswer(`["count","mean","var_samp"]`, 3, foldTotal(int(nn), 0, nn, mean, variance), groups...)
		e := []Evidence{{ID: "x", Answer: answer}}
		o := Outlier{E: "x", Group: 0, AtLeast: c(4), MinGroup: c(20), MinGroups: c(3)}
		r, err := Eval(o, e)
		require.NoError(t, err)
		require.True(t, r.Holds)
		var eq [][3]float64
		var eqGroups []string
		for i := 0; i < 3; i++ {
			eq = append(eq, [3]float64{100, 10, 4})
			eqGroups = append(eqGroups, foldGroup(`"g`+string(rune('a'+i))+`"`, 100, 100, 10, 4))
		}
		en, em, ev2 := foldStats(eq)
		same := []Evidence{{ID: "x", Answer: foldAnswer(`["count","mean","var_samp"]`, 3, foldTotal(int(en), 0, en, em, ev2), eqGroups...)}}
		r, _ = Eval(Outlier{E: "x", Group: 1, AtLeast: c(4), MinGroup: c(20), MinGroups: c(3)}, same)
		require.False(t, r.Holds, "a group like the rest")
		o.Group, o.MinGroup = 0, c(50)
		r, _ = Eval(o, e)
		require.False(t, r.Holds, "a group under the floor")
		o.MinGroup, o.MinGroups = c(20), c(4)
		r, _ = Eval(o, e)
		require.False(t, r.Holds, "too few groups")
		o.MinGroups, o.Group = c(3), 9
		_, err = Eval(o, e)
		require.Error(t, err)
	})
	t.Run("statistics need a support", func(t *testing.T) {
		require.True(t, isStatistic(CountZ{}))
		require.True(t, isStatistic(Compare{L: Ratio{n(1), n(2)}, R: n(0)}))
		require.False(t, isStatistic(Compare{L: n(1), R: n(0)}))
		require.False(t, isStatistic(NonEmpty{}))
	})
}

func TestExtrapolationHelpers(t *testing.T) {
	require.InDelta(t, 42, extrapolate([]float64{40, 42, 41}), 1e-9)
	require.InDelta(t, 40, extrapolate([]float64{10, 20, 30}), 1e-9)
	require.InDelta(t, 5, dispersion([]float64{10, 20, 30}), 1e-9)
	d, err := GrowthExpected([]float64{10, 20, 30})
	require.NoError(t, err)
	require.InDelta(t, 40, d, 1e-9)
	_, err = GrowthExpected([]float64{1})
	require.Error(t, err)
	_ = decimal.Zero
	_ = model.DirUp
}
