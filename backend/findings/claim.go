package findings

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/shopspring/decimal"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// EvidenceID names one evidence read in a proof; ClaimID one claim.
type (
	EvidenceID string
	ClaimID    string
)

// Value is what an operand resolves to: a number or a period of days.
type Value interface{ value() }

// Num is a number, decimal so a threshold never meets float noise.
type Num struct{ D decimal.Decimal }

func (Num) value()    {}
func (Period) value() {}

func (n Num) String() string { return n.D.String() }

// NumInt is the number n.
func NumInt(n int64) Num { return Num{decimal.NewFromInt(n)} }

// NumFloat is the number f, as its shortest decimal.
func NumFloat(f float64) Num { return Num{decimal.NewFromFloat(f)} }

// Operand is a number or a period a claim or a text slot is built from.
// Only Ref reads an answer; every other variant is arithmetic over operands,
// so a claim can't hold a number the answers don't.
type Operand interface{ operand() }

type (
	// Ref is the value at Pointer (a JSON pointer in the answer) of evidence E,
	// as the evidence's Resolved holds it.
	Ref struct {
		E       EvidenceID
		Pointer string
	}
	// Const is a threshold or a confirmed criteria value. Name says where it comes
	// from: a Thresholds entry (detect.go), or "criteria:<name>" for a lead's;
	// the gate refuses a Const that differs from its source.
	Const struct {
		Name string
		V    Value
	}
	// Ratio is N / D (D must not be zero).
	Ratio struct{ N, D Operand }
	// Diff is L − R.
	Diff struct{ L, R Operand }
	// RelChange is (After − Before) / Before (Before must not be zero).
	RelChange struct{ Before, After Operand }
	// Abs is |X|.
	Abs struct{ X Operand }
	// Max is the greater of L and R.
	Max struct{ L, R Operand }
	// Sqrt is the square root of X (X must not be negative).
	Sqrt struct{ X Operand }
	// Mul is L × R.
	Mul struct{ L, R Operand }
	// Extrapolate is the least-squares line through Windows (oldest first),
	// read one step past the last.
	Extrapolate struct{ Windows []Operand }
	// Dispersion is max(1, variance / mean) of Windows: how much more than Poisson
	// they scatter.
	Dispersion struct{ Windows []Operand }
	// LongStat is a number of a long series' analysis: what the text of a long-trend finding shows.
	LongStat struct {
		Series  Series
		Cadence Cadence
		Stat    Stat
	}
	// Project is a history's Sen line read at day At: where a steady goal metric is headed.
	Project struct {
		Series Series
		At     Day
	}
	// HistStat is a number of a history evidence E over its points after Since (all when nil): how many,
	// the first, the Sen slope a week, the mean of those points, or the mean of the earlier ones.
	HistStat struct {
		E     EvidenceID
		Since *Day
		Stat  HistStatKind
	}
	// PointCount is how many observations a series has.
	PointCount struct{ Series Series }
	// Sum is the total of Of.
	Sum struct{ Of []Operand }
	// DaysBetween is the days from the end of From to the start of To (both periods).
	DaysBetween struct{ From, To Operand }
	// Latest is the latest period among the refs that resolve (every Any branch's
	// first row, not the first branch that hits); none resolving is an error.
	Latest struct{ Of []Ref }
)

func (Ref) operand()         {}
func (Const) operand()       {}
func (Ratio) operand()       {}
func (Diff) operand()        {}
func (RelChange) operand()   {}
func (Abs) operand()         {}
func (Max) operand()         {}
func (Sqrt) operand()        {}
func (Mul) operand()         {}
func (Extrapolate) operand() {}
func (Dispersion) operand()  {}
func (Latest) operand()      {}
func (Sum) operand()         {}
func (LongStat) operand()    {}
func (Project) operand()     {}
func (PointCount) operand()  {}
func (HistStat) operand()    {}
func (DaysBetween) operand() {}

// children are an operand's own operands.
func children(o Operand) []Operand {
	switch o := o.(type) {
	case Ratio:
		return []Operand{o.N, o.D}
	case Diff:
		return []Operand{o.L, o.R}
	case RelChange:
		return []Operand{o.Before, o.After}
	case Abs:
		return []Operand{o.X}
	case Max:
		return []Operand{o.L, o.R}
	case Sqrt:
		return []Operand{o.X}
	case Mul:
		return []Operand{o.L, o.R}
	case Extrapolate:
		return o.Windows
	case Dispersion:
		return o.Windows
	case Sum:
		return o.Of
	case DaysBetween:
		return []Operand{o.From, o.To}
	}
	return nil
}

// walk calls f on o and every operand under it.
func walk(o Operand, f func(Operand)) {
	if o == nil {
		return
	}
	f(o)
	for _, c := range children(o) {
		walk(c, f)
	}
}

// Refs are the evidence ids o reads, in order of first use.
func Refs(o Operand) []EvidenceID {
	var out []EvidenceID
	walk(o, func(o Operand) {
		switch o := o.(type) {
		case Ref:
			out = append(out, o.E)
		case Latest:
			for _, r := range o.Of {
				out = append(out, r.E)
			}
		case LongStat:
			out = append(out, seriesRefs(o.Series)...)
		case Project:
			out = append(out, seriesRefs(o.Series)...)
		case PointCount:
			out = append(out, seriesRefs(o.Series)...)
		case HistStat:
			out = append(out, o.E)
		}
	})
	return dedupe(out)
}

func dedupe[T comparable](in []T) []T {
	seen := make(map[T]bool, len(in))
	out := in[:0:0]
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// Op compares two values.
type Op string

const (
	Lt Op = "<"
	Le Op = "<="
	Gt Op = ">"
	Ge Op = ">="
	Eq Op = "="
	Ne Op = "!="
)

// Claim is something code checks about evidence. Closed: Compare, Holds,
// NonEmpty, Ranked, MinSupport, ZScore, CountZ, Trend and TwoProp.
type Claim interface{ claim() }

type (
	// Compare holds when L Op R, over numbers, or over periods: `a > b` holds iff a
	// starts after b ends, so a month after a day is provable and an overlap is not.
	Compare struct {
		L  Operand
		Op Op
		R  Operand
	}
	// Holds says a flag, derived fact or violation holds: evidence E's explain has a
	// root, its violations a record, its count is above zero.
	Holds struct{ E EvidenceID }
	// NonEmpty says evidence E's query answered at least one row, group or entity.
	NonEmpty struct{ E EvidenceID }
	// Ranked says Entity is among the first Within rows or groups of evidence E.
	Ranked struct {
		E      EvidenceID
		Entity EntityRef
		Within int
	}
	// MinSupport says N is at least AtLeast (a Const): a statistic needs it.
	MinSupport struct{ N, AtLeast Operand }
	// ZScore is Welch's z of group 1 over group 2 (sample variances): holds when
	// z ≥ AtLeast. Both groups must have at least two values.
	ZScore struct {
		Mean1, Var1, N1 Operand
		Mean2, Var2, N2 Operand
		AtLeast         Operand
	}
	// CountZ is (X − Expected) / √(Dispersion·max(Expected, 1)): holds when its
	// absolute value is at least AtLeast.
	CountZ struct {
		X, Expected, Dispersion Operand
		AtLeast                 Operand
	}
	// Outlier says group Group of the fold answer of evidence E (grouped, with count, mean and
	// sample variance, and the totals) differs from all the other groups by Welch's z of
	// at least AtLeast, with at least MinGroup values in it and in the rest and at least
	// MinGroups groups.
	Outlier struct {
		E         EvidenceID
		Group     int
		AtLeast   Operand
		MinGroup  Operand
		MinGroups Operand
	}
	// Trend is a statistical test of a series (series.go): holds when the test's
	// p-value is below Alpha and its direction is Dir.
	Trend struct {
		Series Series
		Test   TrendTest
		Dir    model.FindingDir
		Alpha  Operand
		// Since, if set, counts only a history's points after that day: out of sample.
		Since *Day
	}
	// TwoProp is the two-proportion z of X1/N1 over X2/N2 (pooled): holds when
	// z ≥ AtLeast and the first share is at least MinDiff percentage points higher.
	TwoProp struct {
		X1, N1, X2, N2 Operand
		AtLeast        Operand
		MinDiff        Operand
	}
)

func (Compare) claim()    {}
func (Holds) claim()      {}
func (NonEmpty) claim()   {}
func (Ranked) claim()     {}
func (MinSupport) claim() {}
func (ZScore) claim()     {}
func (CountZ) claim()     {}
func (Trend) claim()      {}
func (Outlier) claim()    {}
func (TwoProp) claim()    {}

// Series is where a trend's observations come from.
type Series interface{ series() }

type (
	// FromAnswer reads a bucketed answer of evidence E at Pointer (the groups array): a group_count's counts,
	// filled with zeros between its first and last bucket from the read's own bucket bounds, or the Fn
	// results of a fold.
	FromAnswer struct {
		E       EvidenceID
		Pointer string
		// Fn names the fold function whose result is each bucket's value ("sum", "avg"); empty for the counts
		// of a group_count, and for those a bucket the answer lacks is zero, for a fold's a gap.
		Fn string
		// Bulk drops the buckets that hold an import day (a day 5% of the rows, and at least
		// 20, share), found in two other evidence reads; nil keeps every bucket.
		Bulk *BulkSource
	}
	// FromHistory reads a stored series' points (a History evidence).
	FromHistory struct{ E EvidenceID }
	// FromShare is Part's value over Total's, in percent, in each bucket they share (a segment's
	// share of the whole); a bucket where Total is zero is a gap.
	FromShare struct{ Part, Total Series }
)

func (FromAnswer) series()  {}
func (FromHistory) series() {}
func (FromShare) series()   {}

// BulkSource names the reads bulk dates are found from: a `Values` read of the date prop
// (its days and their counts) and the type's count.
type BulkSource struct{ Values, Count EvidenceID }

// TrendTest is which test a Trend runs.
type TrendTest interface{ trendTest() }

type (
	// KendallTest is Mann–Kendall (seasonal Kendall when Seasonal) with Sen's slope.
	KendallTest struct{ Seasonal bool }
	// StepTest is Pettitt's change point on detrended residuals.
	StepTest struct{}
	// LongTest is the long-horizon verdict on a bucketed series (AnalyzeLong): Expect says
	// which, and Cadence the bucket size. The effect floors and the family-wise level are in
	// it: a Trending or Stepping verdict holds at the claim's Alpha (opening at 0.01/m, or
	// keeping at 0.05).
	LongTest struct {
		Cadence Cadence
		Expect  LongKind
	}
	// Shift is a one-sided Mann–Whitney of the series' newest points against the
	// level it had before.
	Shift struct{ Before model.HypLevel }
)

func (KendallTest) trendTest() {}
func (LongTest) trendTest()    {}
func (StepTest) trendTest()    {}
func (Shift) trendTest()       {}

// Named is a claim with the id the proof and the text refer to it by.
type Named[T any] struct {
	ID ClaimID
	V  T
}

// isStatistic reports whether c needs a MinSupport on each evidence it reads.
func isStatistic(c Claim) bool {
	switch c := c.(type) {
	case ZScore, CountZ, Trend, TwoProp, Outlier:
		return true
	case Compare:
		stat := false
		for _, o := range []Operand{c.L, c.R} {
			walk(o, func(o Operand) {
				switch o.(type) {
				case Ratio, RelChange, Extrapolate, Dispersion:
					stat = true
				}
			})
		}
		return stat
	}
	return false
}

// claimOperands are the operands a claim is built from, the top ones.
func claimOperands(c Claim) []Operand {
	switch c := c.(type) {
	case Compare:
		return []Operand{c.L, c.R}
	case MinSupport:
		return []Operand{c.N, c.AtLeast}
	case ZScore:
		return []Operand{c.Mean1, c.Var1, c.N1, c.Mean2, c.Var2, c.N2, c.AtLeast}
	case CountZ:
		return []Operand{c.X, c.Expected, c.Dispersion, c.AtLeast}
	case TwoProp:
		return []Operand{c.X1, c.N1, c.X2, c.N2, c.AtLeast, c.MinDiff}
	case Trend:
		return []Operand{c.Alpha}
	case Outlier:
		return []Operand{c.AtLeast, c.MinGroup, c.MinGroups}
	}
	return nil
}

// ClaimRefs are the evidence ids a claim reads.
func ClaimRefs(c Claim) []EvidenceID {
	var out []EvidenceID
	for _, o := range claimOperands(c) {
		out = append(out, Refs(o)...)
	}
	switch c := c.(type) {
	case Holds:
		out = append(out, c.E)
	case NonEmpty:
		out = append(out, c.E)
	case Ranked:
		out = append(out, c.E)
	case Outlier:
		out = append(out, c.E)
	case Trend:
		out = append(out, seriesRefs(c.Series)...)
	}
	return dedupe(out)
}

// env is what claims evaluate against.
type env struct {
	evidence map[EvidenceID]*Evidence
}

func newEnv(evidence []Evidence) env {
	e := env{evidence: make(map[EvidenceID]*Evidence, len(evidence))}
	for i := range evidence {
		e.evidence[evidence[i].ID] = &evidence[i]
	}
	return e
}

var errDivZero = errors.New("division by zero")

// Resolve evaluates an operand against evidence.
func Resolve(o Operand, evidence []Evidence) (Value, error) { return newEnv(evidence).resolve(o) }

func (e env) resolve(o Operand) (Value, error) {
	switch o := o.(type) {
	case Ref:
		ev, ok := e.evidence[o.E]
		if !ok {
			return nil, fmt.Errorf("evidence %q is not in the proof", o.E)
		}
		v, ok := ev.Resolved[o.Pointer]
		if !ok {
			return nil, fmt.Errorf("evidence %q resolves nothing at %q", o.E, o.Pointer)
		}
		return v, nil
	case Const:
		if o.V == nil {
			return nil, fmt.Errorf("constant %q has no value", o.Name)
		}
		return o.V, nil
	case Ratio:
		n, d, err := e.nums(o.N, o.D)
		if err != nil {
			return nil, err
		}
		if d.IsZero() {
			return nil, fmt.Errorf("ratio: %w", errDivZero)
		}
		return Num{n.Div(d)}, nil
	case Diff:
		l, r, err := e.nums(o.L, o.R)
		if err != nil {
			return nil, err
		}
		return Num{l.Sub(r)}, nil
	case RelChange:
		b, a, err := e.nums(o.Before, o.After)
		if err != nil {
			return nil, err
		}
		if b.IsZero() {
			return nil, fmt.Errorf("relative change: %w", errDivZero)
		}
		return Num{a.Sub(b).Div(b)}, nil
	case Abs:
		x, err := e.num(o.X)
		if err != nil {
			return nil, err
		}
		return Num{x.Abs()}, nil
	case Max:
		l, r, err := e.nums(o.L, o.R)
		if err != nil {
			return nil, err
		}
		return Num{decimal.Max(l, r)}, nil
	case Sqrt:
		x, err := e.num(o.X)
		if err != nil {
			return nil, err
		}
		if x.IsNegative() {
			return nil, errors.New("square root of a negative number")
		}
		return NumFloat(math.Sqrt(x.InexactFloat64())), nil
	case Mul:
		l, r, err := e.nums(o.L, o.R)
		if err != nil {
			return nil, err
		}
		return Num{l.Mul(r)}, nil
	case Sum:
		total := decimal.Zero
		for _, x := range o.Of {
			n, err := e.num(x)
			if err != nil {
				return nil, err
			}
			total = total.Add(n)
		}
		return Num{total}, nil
	case DaysBetween:
		from, err := e.resolve(o.From)
		if err != nil {
			return nil, err
		}
		to, err := e.resolve(o.To)
		if err != nil {
			return nil, err
		}
		f, ok1 := from.(Period)
		t, ok2 := to.(Period)
		if !ok1 || !ok2 {
			return nil, errors.New("days between needs two periods")
		}
		return NumInt(int64(t.Start - f.End)), nil
	case Extrapolate:
		ws, err := e.floats(o.Windows)
		if err != nil {
			return nil, err
		}
		if len(ws) < 2 {
			return nil, errors.New("extrapolation needs at least two windows")
		}
		return NumFloat(extrapolate(ws)), nil
	case Dispersion:
		ws, err := e.floats(o.Windows)
		if err != nil {
			return nil, err
		}
		if len(ws) < 2 {
			return nil, errors.New("dispersion needs at least two windows")
		}
		return NumFloat(dispersion(ws)), nil
	case LongStat:
		return e.longStat(o)
	case HistStat:
		return e.histStat(o)
	case PointCount:
		sd, err := e.seriesData(o.Series, nil)
		if err != nil {
			return nil, err
		}
		return NumInt(int64(sd.obs.Len())), nil
	case Project:
		sd, err := e.seriesData(o.Series, nil)
		if err != nil {
			return nil, err
		}
		if sd.obs.Len() < MinProjectPoints {
			return nil, fmt.Errorf("a projection needs %d points, not %d", MinProjectPoints, sd.obs.Len())
		}
		line, err := SenSlope(sd.obs)
		if err != nil {
			return nil, err
		}
		return NumFloat(line.At(int32(o.At))), nil
	case Latest:
		var latest *Period
		for _, r := range o.Of {
			v, err := e.resolve(r)
			if err != nil {
				continue
			}
			p, ok := v.(Period)
			if !ok {
				return nil, fmt.Errorf("latest of %s: not a period", r.Pointer)
			}
			if latest == nil || p.Start > latest.Start || (p.Start == latest.Start && p.End > latest.End) {
				latest = &p
			}
		}
		if latest == nil {
			return nil, errors.New("latest: no branch has a date")
		}
		return *latest, nil
	}
	return nil, fmt.Errorf("unknown operand %T", o)
}

func (e env) num(o Operand) (decimal.Decimal, error) {
	v, err := e.resolve(o)
	if err != nil {
		return decimal.Decimal{}, err
	}
	n, ok := v.(Num)
	if !ok {
		return decimal.Decimal{}, fmt.Errorf("%T is a period where a number is needed", o)
	}
	return n.D, nil
}

func (e env) nums(a, b Operand) (decimal.Decimal, decimal.Decimal, error) {
	x, err := e.num(a)
	if err != nil {
		return decimal.Decimal{}, decimal.Decimal{}, err
	}
	y, err := e.num(b)
	return x, y, err
}

func (e env) floats(os []Operand) ([]float64, error) {
	out := make([]float64, len(os))
	for i, o := range os {
		d, err := e.num(o)
		if err != nil {
			return nil, err
		}
		out[i] = d.InexactFloat64()
	}
	return out, nil
}

// extrapolate is the least-squares line through ys at x = 0..n-1, read at x = n.
func extrapolate(ys []float64) float64 {
	n := float64(len(ys))
	var sx, sy, sxy, sxx float64
	for i, y := range ys {
		x := float64(i)
		sx, sy, sxy, sxx = sx+x, sy+y, sxy+x*y, sxx+x*x
	}
	slope := (n*sxy - sx*sy) / (n*sxx - sx*sx)
	return (sy-slope*sx)/n + slope*n
}

// dispersion is max(1, sample variance / mean).
func dispersion(ys []float64) float64 {
	var mean float64
	for _, y := range ys {
		mean += y
	}
	mean /= float64(len(ys))
	if mean <= 0 {
		return 1
	}
	var ss float64
	for _, y := range ys {
		ss += (y - mean) * (y - mean)
	}
	return math.Max(1, ss/float64(len(ys)-1)/mean)
}

// Result is how a claim fared: whether it holds, and what its operands came to
// (shown as "actual" when it is false).
type Result struct {
	Holds  bool
	Actual string
}

// Eval evaluates a claim against the proof's evidence.
func Eval(c Claim, evidence []Evidence) (Result, error) { return newEnv(evidence).eval(c) }

func (e env) eval(c Claim) (Result, error) {
	switch c := c.(type) {
	case Compare:
		l, err := e.resolve(c.L)
		if err != nil {
			return Result{}, err
		}
		r, err := e.resolve(c.R)
		if err != nil {
			return Result{}, err
		}
		ok, err := compare(l, c.Op, r)
		return Result{ok, fmt.Sprintf("%s %s %s", show(l), c.Op, show(r))}, err
	case MinSupport:
		n, min, err := e.nums(c.N, c.AtLeast)
		if err != nil {
			return Result{}, err
		}
		return Result{n.GreaterThanOrEqual(min), fmt.Sprintf("%s of at least %s", n, min)}, nil
	case Holds:
		ev, ok := e.evidence[c.E]
		if !ok {
			return Result{}, fmt.Errorf("evidence %q is not in the proof", c.E)
		}
		held, err := ev.holds()
		return Result{held, string(c.E)}, err
	case NonEmpty:
		ev, ok := e.evidence[c.E]
		if !ok {
			return Result{}, fmt.Errorf("evidence %q is not in the proof", c.E)
		}
		some, err := ev.nonEmpty()
		return Result{some, string(c.E)}, err
	case Ranked:
		ev, ok := e.evidence[c.E]
		if !ok {
			return Result{}, fmt.Errorf("evidence %q is not in the proof", c.E)
		}
		rank, err := ev.rank(c.Entity)
		if err != nil {
			return Result{}, err
		}
		return Result{rank >= 0 && rank < c.Within, fmt.Sprintf("rank %d, within %d", rank+1, c.Within)}, nil
	case ZScore:
		f, err := e.floats([]Operand{c.Mean1, c.Var1, c.N1, c.Mean2, c.Var2, c.N2, c.AtLeast})
		if err != nil {
			return Result{}, err
		}
		if f[2] < 2 || f[5] < 2 {
			return Result{false, "fewer than two values in a group"}, nil
		}
		se := math.Sqrt(f[1]/f[2] + f[4]/f[5])
		if se == 0 {
			return Result{false, "no variance"}, nil
		}
		z := (f[0] - f[3]) / se
		return Result{z >= f[6], fmt.Sprintf("z %.2f", z)}, nil
	case CountZ:
		f, err := e.floats([]Operand{c.X, c.Expected, c.Dispersion, c.AtLeast})
		if err != nil {
			return Result{}, err
		}
		z := (f[0] - f[1]) / math.Sqrt(f[2]*math.Max(f[1], 1))
		return Result{math.Abs(z) >= f[3], fmt.Sprintf("z %.2f", z)}, nil
	case TwoProp:
		f, err := e.floats([]Operand{c.X1, c.N1, c.X2, c.N2, c.AtLeast, c.MinDiff})
		if err != nil {
			return Result{}, err
		}
		r, err := TwoProportion(uint32(f[0]), uint32(f[1]), uint32(f[2]), uint32(f[3]))
		if err != nil {
			return Result{false, err.Error()}, nil
		}
		z, diff := r.Z, r.Diff*100
		return Result{z >= f[4] && diff >= f[5], fmt.Sprintf("z %.2f, %.1f pp", z, diff)}, nil
	case Trend:
		return e.evalTrend(c)
	case Outlier:
		return e.evalOutlier(c)
	}
	return Result{}, fmt.Errorf("unknown claim %T", c)
}

func show(v Value) string {
	switch v := v.(type) {
	case Num:
		return v.D.String()
	case Period:
		return v.String()
	}
	return "?"
}

// compare orders two values of one kind.
func compare(l Value, op Op, r Value) (bool, error) {
	switch l := l.(type) {
	case Num:
		r, ok := r.(Num)
		if !ok {
			return false, errors.New("compares a number with a period")
		}
		c := l.D.Cmp(r.D)
		switch op {
		case Lt:
			return c < 0, nil
		case Le:
			return c <= 0, nil
		case Gt:
			return c > 0, nil
		case Ge:
			return c >= 0, nil
		case Eq:
			return c == 0, nil
		case Ne:
			return c != 0, nil
		}
	case Period:
		r, ok := r.(Period)
		if !ok {
			return false, errors.New("compares a period with a number")
		}
		switch op {
		case Lt:
			return l.Before(r), nil
		case Le:
			return l.End <= r.Start, nil
		case Gt:
			return l.After(r), nil
		case Ge:
			return l.Start >= r.End, nil
		case Eq:
			return l == r, nil
		case Ne:
			return l != r, nil
		}
	}
	return false, fmt.Errorf("unknown comparison %q", op)
}

// answerKind is the kind of an evidence answer, and for a query the kind of
// its result.
func answerKind(raw json.RawMessage) (kind, result string, err error) {
	var a struct {
		Kind   string `json:"kind"`
		Result struct {
			Kind string `json:"kind"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", "", fmt.Errorf("answer: %w", err)
	}
	return a.Kind, a.Result.Kind, nil
}

// holds reports whether the evidence's answer shows its flag, derived fact or
// violation holding.
func (ev *Evidence) holds() (bool, error) {
	kind, result, err := answerKind(ev.Answer)
	if err != nil {
		return false, err
	}
	switch {
	case kind == "explain":
		var a struct {
			Root *int `json:"root"`
		}
		if err := json.Unmarshal(ev.Answer, &a); err != nil {
			return false, err
		}
		return a.Root != nil, nil
	case kind == "violations":
		var a struct {
			Records []json.RawMessage `json:"records"`
		}
		if err := json.Unmarshal(ev.Answer, &a); err != nil {
			return false, err
		}
		return len(a.Records) > 0, nil
	case kind == "query" && result == "count":
		return ev.nonEmpty()
	}
	return false, fmt.Errorf("a %s answer shows nothing holding", kind)
}

// nonEmpty reports whether the evidence's query answered anything.
func (ev *Evidence) nonEmpty() (bool, error) {
	kind, result, err := answerKind(ev.Answer)
	if err != nil {
		return false, err
	}
	if kind != "query" {
		return false, fmt.Errorf("a %s answer is not a query's", kind)
	}
	var a struct {
		Result struct {
			Count  uint64            `json:"count"`
			Rows   []json.RawMessage `json:"rows"`
			Groups []json.RawMessage `json:"groups"`
			Values uint64            `json:"values"`
		} `json:"result"`
	}
	if err := json.Unmarshal(ev.Answer, &a); err != nil {
		return false, err
	}
	switch result {
	case "count":
		return a.Result.Count > 0, nil
	case "rows":
		return len(a.Result.Rows) > 0, nil
	case "group_count", "grouped_aggregate", "fold":
		return len(a.Result.Groups) > 0, nil
	case "aggregate":
		return a.Result.Values > 0, nil
	}
	return false, fmt.Errorf("a %q result", result)
}

// rank is where entity sits in the evidence's rows (the first column) or
// groups, or -1.
func (ev *Evidence) rank(entity EntityRef) (int, error) {
	var a struct {
		Result struct {
			Rows []struct {
				Cells []json.RawMessage `json:"cells"`
			} `json:"rows"`
			Groups []struct {
				Value json.RawMessage `json:"value"`
				Key   json.RawMessage `json:"key"`
			} `json:"groups"`
		} `json:"result"`
	}
	if err := json.Unmarshal(ev.Answer, &a); err != nil {
		return -1, err
	}
	var cells []json.RawMessage
	for _, r := range a.Result.Rows {
		if len(r.Cells) == 0 {
			return -1, errors.New("a row with no cells")
		}
		cells = append(cells, r.Cells[0])
	}
	for _, g := range a.Result.Groups {
		if len(g.Key) > 0 {
			cells = append(cells, g.Key) // a fold's group
			continue
		}
		cells = append(cells, g.Value)
	}
	return slices.IndexFunc(cells, func(c json.RawMessage) bool {
		var got EntityRef
		return json.Unmarshal(c, &got) == nil && got == entity
	}), nil
}

// EntityRef is an entity a result names: its type and its id within the type.
type EntityRef struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

func (r EntityRef) String() string { return r.Type + ":" + r.ID }

// evalOutlier is Welch's z of one group of a fold over the rest, the rest taken from the
// fold's totals (the answer holds only the top groups): with total n, mean m and sample
// variance v, and the group's n1, m1, v1,
//
//	n2 = n − n1, m2 = (n·m − n1·m1)/n2,
//	v2 = (v(n−1) − v1(n1−1) − n1(m1−m)² − n2(m2−m)²) / (n2−1).
func (e env) evalOutlier(c Outlier) (Result, error) {
	ev, ok := e.evidence[c.E]
	if !ok {
		return Result{}, fmt.Errorf("evidence %q is not in the proof", c.E)
	}
	g, err := Answered{Answer: ev.Answer}.Groups()
	if err != nil {
		return Result{}, err
	}
	if c.Group < 0 || c.Group >= len(g.Groups) || g.Total == nil {
		return Result{}, errors.New("outlier needs a fold of count, mean and variance with totals")
	}
	n1, m1, v1, ok1 := spread(g.Groups[c.Group].Results)
	n, m, v, ok2 := spread(g.Total.Results)
	if !ok1 || !ok2 {
		return Result{false, "a group without a mean or variance"}, nil
	}
	f, err := e.floats([]Operand{c.AtLeast, c.MinGroup, c.MinGroups})
	if err != nil {
		return Result{}, err
	}
	n2 := n - n1
	if n1 < f[1] || n2 < f[1] || float64(g.TotalGroups) < f[2] || n2 < 2 || n1 < 2 {
		return Result{false, fmt.Sprintf("%.0f values in the group, %.0f in the rest, %d groups", n1, n2, g.TotalGroups)}, nil
	}
	m2 := (n*m - n1*m1) / n2
	v2 := (v*(n-1) - v1*(n1-1) - n1*(m1-m)*(m1-m) - n2*(m2-m)*(m2-m)) / (n2 - 1)
	if v2 < 0 {
		v2 = 0
	}
	se := math.Sqrt(v1/n1 + v2/n2)
	if se == 0 {
		return Result{false, "no variance"}, nil
	}
	z := (m1 - m2) / se
	return Result{math.Abs(z) >= f[0], fmt.Sprintf("z %.2f", z)}, nil
}

// MinProjectPoints is how many history points a goal projection needs.
const MinProjectPoints = 12

// HistStatKind says which number of a history a HistStat is.
type HistStatKind uint8

const (
	HSCount HistStatKind = iota
	HSFirst
	HSSlopeWeek
	HSMean
	HSMeanBefore
)

func (e env) histStat(o HistStat) (Value, error) {
	ev, ok := e.evidence[o.E]
	if !ok {
		return nil, fmt.Errorf("evidence %q is not in the proof", o.E)
	}
	pts, err := HistoryPoints(ev.Answer)
	if err != nil {
		return nil, err
	}
	var after, before []Point
	for _, p := range pts {
		if o.Since != nil && p.Day <= *o.Since {
			before = append(before, p)
		} else {
			after = append(after, p)
		}
	}
	mean := func(ps []Point) (Value, error) {
		if len(ps) == 0 {
			return nil, errors.New("no points")
		}
		var s float64
		for _, p := range ps {
			s += p.Mean
		}
		return NumFloat(s / float64(len(ps))), nil
	}
	switch o.Stat {
	case HSCount:
		return NumInt(int64(len(after))), nil
	case HSFirst:
		if len(after) == 0 {
			return nil, errors.New("no points")
		}
		return OnDay(after[0].Day), nil
	case HSMean:
		return mean(after)
	case HSMeanBefore:
		return mean(before)
	case HSSlopeWeek:
		obs := make([]Obs, len(after))
		for i, p := range after {
			obs[i] = Obs{T: int32(p.Day), V: p.Mean}
		}
		so, err := NewObservations(obs)
		if err != nil {
			return nil, err
		}
		line, err := SenSlope(so)
		if err != nil {
			return nil, err
		}
		return NumFloat(line.Slope * 7), nil
	}
	return nil, fmt.Errorf("history stat %d", o.Stat)
}
