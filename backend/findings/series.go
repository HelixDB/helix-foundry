package findings

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// Floors and error budgets behind every statistic in this package.
const (
	// NMin is the least number of records behind any statistic.
	NMin = 30
	// GroupMin is the least number of records in a group; smaller groups are pooled.
	GroupMin = 20
	// NotebookCap is the most hypotheses an ontology's notebook watches.
	NotebookCap = 70
	// AlphaFamily is the family-wise error rate of a run's long-horizon tests:
	// each opens at AlphaFamily/m for m tests (FamilyAlpha).
	AlphaFamily = 0.01
	// AlphaKeep is the level at which an open long-horizon finding is kept.
	AlphaKeep = 0.05
	// AlphaPromote is the notebook's error budget for promoting one hypothesis,
	// spent over Checkpoints looks (AlphaCheckpoint each).
	AlphaPromote = 0.05 / NotebookCap
	// Checkpoints is how many looks a hypothesis gets.
	Checkpoints = 3
	// AlphaCheckpoint is the level of one look.
	AlphaCheckpoint = AlphaPromote / Checkpoints
	// DriftQ is the Benjamini–Hochberg level at which a history test registers a hypothesis.
	DriftQ = 0.1
	// DriftMaxRegistered is how many hypotheses a run's history tests register.
	DriftMaxRegistered = 2
	// MaxObs bounds a series: the pairwise statistics are O(n²), and no
	// series is longer (a history holds at most 278 points, a long series 60 buckets).
	MaxObs = 512
	// SeasonalFrom is the least number of monthly buckets that gets the seasonal tests.
	SeasonalFrom = 36
	// MonthsPerYear is the season length of a monthly series.
	MonthsPerYear = 12
)

// ErrNotFinite refuses a NaN or infinite value; a measure that failed is
// not measured, never zero.
var ErrNotFinite = errors.New("findings: value is NaN or infinite")

// ErrNotIncreasing refuses observations whose positions do not strictly increase.
var ErrNotIncreasing = errors.New("findings: observation positions must strictly increase")

// ErrTooMany refuses a series longer than MaxObs.
var ErrTooMany = errors.New("findings: series is longer than MaxObs")

// ErrBadSeasons refuses a season length outside 2..53.
var ErrBadSeasons = errors.New("findings: season length must be 2..53")

// ErrBadProbability refuses a p-value or level outside [0, 1].
var ErrBadProbability = errors.New("findings: probability must be in [0, 1]")

// ErrBadCounts refuses a proportion whose successes exceed its trials, or no trials.
var ErrBadCounts = errors.New("findings: counts must satisfy 0 <= x <= n and n > 0")

// TooShortError is a series or sample too short for the test asked.
type TooShortError struct{ Have, Need int }

func (e *TooShortError) Error() string {
	return fmt.Sprintf("findings: %d observations, the test needs %d", e.Have, e.Need)
}

// Obs is one bucket or point: T is its position on the series' own axis (a
// bucket number or a day), V its value.
type Obs struct {
	T int32
	V float64
}

// Observations is a series of buckets or points in strictly increasing T,
// every V finite, 1..MaxObs long. A gap (a bucket dropped as an import date)
// is a missing T, never a zero. It is only made by NewObservations, so the
// statistics need not check again.
type Observations struct {
	obs []Obs
	// percent: the values are a share of a total, in percent, not a count per bucket.
	percent bool
}

// AsPercent marks the values as percentages of a total: the per-bucket floors of counts do not apply to them.
func (o Observations) AsPercent() Observations {
	o.percent = true
	return o
}

// NewObservations validates and copies obs.
func NewObservations(obs []Obs) (Observations, error) {
	if len(obs) == 0 {
		return Observations{}, &TooShortError{Have: 0, Need: 1}
	}
	if len(obs) > MaxObs {
		return Observations{}, ErrTooMany
	}
	for i, o := range obs {
		if math.IsNaN(o.V) || math.IsInf(o.V, 0) {
			return Observations{}, fmt.Errorf("observation %d: %w", i, ErrNotFinite)
		}
		if i > 0 && o.T <= obs[i-1].T {
			return Observations{}, fmt.Errorf("observation %d: %w", i, ErrNotIncreasing)
		}
	}
	return Observations{obs: slices.Clone(obs)}, nil
}

// Len is the number of observations.
func (o Observations) Len() int { return len(o.obs) }

// At is the i-th observation.
func (o Observations) At(i int) Obs { return o.obs[i] }

// Span is the number of positions from the first to the last observation, gaps included.
func (o Observations) Span() int {
	if len(o.obs) == 0 {
		return 0
	}
	return int(o.obs[len(o.obs)-1].T-o.obs[0].T) + 1
}

// Values copies the values in order.
func (o Observations) Values() []float64 {
	v := make([]float64, len(o.obs))
	for i, x := range o.obs {
		v[i] = x.V
	}
	return v
}

// Serial is how a test treats serial dependence.
type Serial uint8

const (
	// SerialNone assumes independent observations.
	SerialNone Serial = iota
	// SerialAR1 inflates the variance for lag-1 autocorrelation (Yue and Wang
	// 2004): the factor for an AR(1) process, from the lag-1 autocorrelation of
	// the residuals, clamped to [1, 4].
	SerialAR1
	// SerialAR1Bound is SerialAR1 for a series tested once among many, where the test must hold its level whatever the
	// dependence: the lag-1 autocorrelation is taken serialMargin standard errors (1/√n) above its estimate. The
	// sample value of a short series is biased low, and a change point is picked to take the dependence out of the
	// residuals about it (measured: Pettitt at p < 0.005 on AR(1) levels of 0.5, 36 months, 1000 series: 2.0% with SerialAR1, 0.3% with this).
	SerialAR1Bound
)

// Line is a Theil–Sen line: Slope per unit of T, Intercept at T = 0.
type Line struct{ Slope, Intercept float64 }

// At is the line's value at t.
func (l Line) At(t int32) float64 { return l.Slope*float64(t) + l.Intercept }

// TrendResult is a Kendall trend test with its Sen line.
type TrendResult struct {
	N       int     // observations
	Seasons int     // 0 for a plain test, else the season length
	S       float64 // Kendall score
	VarS    float64 // variance of S, inflated when Inflation > 1
	Z       float64 // continuity-corrected standard score; its sign is the direction
	P       float64 // two-sided p
	// Inflation is the variance factor applied: 1 unless SerialAR1 found
	// positive autocorrelation.
	Inflation float64
	Line      Line
}

// OneSided is the p of a trend in one direction.
func (r TrendResult) OneSided(up bool) float64 {
	if up {
		return normSF(r.Z)
	}
	return normSF(-r.Z)
}

// Dir is 1 for a rising trend, -1 for a falling one, 0 for none (Z = 0).
func (r TrendResult) Dir() int { return sign(r.Z) }

func sign(x float64) int {
	switch {
	case x > 0:
		return 1
	case x < 0:
		return -1
	}
	return 0
}

// normSF is the standard normal survival function P(Z > z).
func normSF(z float64) float64 { return 0.5 * math.Erfc(z/math.Sqrt2) }

// median of v (copied, not reordered); v must not be empty.
func median(v []float64) float64 {
	s := slices.Clone(v)
	slices.Sort(s)
	if n := len(s); n%2 == 1 {
		return s[n/2]
	}
	n := len(s)
	return (s[n/2-1] + s[n/2]) / 2
}

// kendallScore is S = Σ_{i<j} sign(v_j − v_i), exact on equal values.
func kendallScore(v []float64) float64 {
	var s float64
	for i := range v {
		for j := i + 1; j < len(v); j++ {
			switch {
			case v[j] > v[i]:
				s++
			case v[j] < v[i]:
				s--
			}
		}
	}
	return s
}

// kendallVar is Var(S) under no trend, corrected for ties:
// [n(n−1)(2n+5) − Σ t(t−1)(2t+5)]/18 over tie groups of size t.
func kendallVar(v []float64) float64 {
	n := float64(len(v))
	s := slices.Clone(v)
	slices.Sort(s)
	tied := 0.0
	for i := 0; i < len(s); {
		j := i
		for j < len(s) && s[j] == s[i] {
			j++
		}
		t := float64(j - i)
		tied += t * (t - 1) * (2*t + 5)
		i = j
	}
	return (n*(n-1)*(2*n+5) - tied) / 18
}

// kendallZ is the continuity-corrected standard score of S; no variance, no evidence.
func kendallZ(s, variance float64) float64 {
	if variance <= 0 {
		return 0
	}
	switch {
	case s > 0:
		return (s - 1) / math.Sqrt(variance)
	case s < 0:
		return (s + 1) / math.Sqrt(variance)
	}
	return 0
}

func twoSided(z float64) float64 { return math.Erfc(math.Abs(z) / math.Sqrt2) }

// pairSlopes are (v_j − v_i)/(t_j − t_i) for every pair, optionally only pairs
// in one season. Positions strictly increase, so no divisor is zero.
func pairSlopes(o Observations, seasons int) []float64 {
	var d []float64
	for i := range o.obs {
		for j := i + 1; j < len(o.obs); j++ {
			if seasons > 0 && floorMod(o.obs[i].T, seasons) != floorMod(o.obs[j].T, seasons) {
				continue
			}
			d = append(d, (o.obs[j].V-o.obs[i].V)/float64(o.obs[j].T-o.obs[i].T))
		}
	}
	return d
}

func floorMod(t int32, m int) int { return ((int(t) % m) + m) % m }

func floorDiv(t int32, m int) int {
	q := int(t) / m
	if int(t)%m < 0 {
		q--
	}
	return q
}

// SenSlope is the Theil–Sen line: the median slope over every pair, and the
// median of v − slope·t as intercept (Conover). It needs two observations.
func SenSlope(o Observations) (Line, error) {
	if o.Len() < 2 {
		return Line{}, &TooShortError{Have: o.Len(), Need: 2}
	}
	return senLine(o, median(pairSlopes(o, 0))), nil
}

func senLine(o Observations, slope float64) Line {
	r := make([]float64, len(o.obs))
	for i, x := range o.obs {
		r[i] = x.V - slope*float64(x.T)
	}
	return Line{Slope: slope, Intercept: median(r)}
}

// lag1 is the lag-1 autocorrelation of r over consecutive positions (a gap
// breaks a pair); 0 when r is constant or has no pair.
func lag1(o Observations, r []float64) float64 {
	var mean float64
	for _, x := range r {
		mean += x
	}
	mean /= float64(len(r))
	var den, num float64
	for i, x := range r {
		den += (x - mean) * (x - mean)
		if i+1 < len(r) && o.obs[i+1].T-o.obs[i].T == 1 {
			num += (x - mean) * (r[i+1] - mean)
		}
	}
	if den == 0 {
		return 0
	}
	return num / den
}

// ar1Inflation is n/n* for an AR(1) process with lag-1 autocorrelation rho:
// 1 + 2/(n(n−1)(n−2)) Σ_k (n−k)(n−k−1)(n−k−2) rho^k, clamped to [1, 4].
func ar1Inflation(n int, rho float64) float64 {
	if n < 4 || rho <= 0 {
		return 1
	}
	fn := float64(n)
	var sum float64
	for k := 1; k < n-2; k++ {
		fk := float64(k)
		sum += (fn - fk) * (fn - fk - 1) * (fn - fk - 2) * math.Pow(rho, fk)
	}
	return min(4, max(1, 1+2*sum/(fn*(fn-1)*(fn-2))))
}

// serialMargin is how many standard errors (1/√n) above the estimate SerialAR1Bound reads the lag-1 autocorrelation.
const serialMargin = 1.0

// serialInflation is the AR(1) variance factor of the residuals res of the series o (lag-1 autocorrelation over
// neighbouring positions), read at its upper bound under SerialAR1Bound: serialMargin standard errors above the
// estimate, which falls short in a short series and where the model fitted to the series has taken the dependence
// out of its residuals.
func serialInflation(o Observations, res []float64, serial Serial) float64 {
	rho := lag1(o, res)
	if serial == SerialAR1Bound {
		rho += serialMargin / math.Sqrt(float64(len(res)))
	}
	return ar1Inflation(len(res), math.Min(0.95, rho))
}

// MannKendall is the Mann–Kendall trend test with the Sen line, ties
// corrected. With SerialAR1 the variance of S is inflated by Yue and Wang's
// factor for the lag-1 autocorrelation of the Sen-detrended values, clamped
// to [1, 4]. It needs 3 observations; an all-equal series gives S = 0, P = 1.
func MannKendall(o Observations, serial Serial) (TrendResult, error) {
	if o.Len() < 3 {
		return TrendResult{}, &TooShortError{Have: o.Len(), Need: 3}
	}
	return mannKendall(o, serial), nil
}

func mannKendall(o Observations, serial Serial) TrendResult {
	v := o.Values()
	line := senLine(o, median(pairSlopes(o, 0)))
	r := TrendResult{N: len(v), S: kendallScore(v), VarS: kendallVar(v), Inflation: 1, Line: line}
	if serial != SerialNone {
		res := make([]float64, len(v))
		for i, x := range o.obs {
			res[i] = x.V - line.At(x.T)
		}
		r.Inflation = serialInflation(o, res, serial)
		r.VarS *= r.Inflation
	}
	r.Z = kendallZ(r.S, r.VarS)
	r.P = twoSided(r.Z)
	return r
}

// Covariance is how SeasonalKendall estimates the covariance between seasons.
type Covariance uint8

const (
	// CovRaw is Hirsch and Slack (1984) as published: ranks of the observed
	// values. A trend itself correlates the seasons' ranks, so with 3 to 6
	// years the variance swells until nothing opens: a perfect 4-year rise
	// tests at p = 0.044, and a +25%-a-year series has no power at all at the
	// plan's p < 0.005.
	CovRaw Covariance = iota
	// CovDetrended takes the ranks of the values less the seasonal Sen line,
	// so the covariance is that of the seasons without the trend under test, and
	// never lets the variance fall below the seasons' independent sum (a
	// 4-to-6-year covariance estimate is noisy, and a negative total would
	// manufacture significance). This is what AnalyzeLong uses.
	CovDetrended
)

// SeasonalKendall is Hirsch and Slack's seasonal Kendall test for a series
// whose position T has a season T mod seasons (12 for monthly): the sum of
// each season's S, its variance the seasons' variances plus the covariance
// between seasons (ranks taken over the years both seasons have, per cov),
// and the seasonal Sen slope, the median of the within-season pair slopes.
// It needs at least 3 seasons' worth of positions and a season holding a
// pair. It does not inflate for autocorrelation across years (the plan has none for it, and a correction that reads
// the dependence off a series' residuals takes a seasonal share's rounding for it: T1's own series loses its test).
func SeasonalKendall(o Observations, seasons int, cov Covariance) (TrendResult, error) {
	if seasons < 2 || seasons > 53 {
		return TrendResult{}, ErrBadSeasons
	}
	if need := seasons * 3; o.Span() < need {
		return TrendResult{}, &TooShortError{Have: o.Span(), Need: need}
	}
	slopes := pairSlopes(o, seasons)
	if len(slopes) == 0 {
		return TrendResult{}, &TooShortError{Have: 1, Need: 2}
	}
	line := senLine(o, median(slopes))
	// vals[g][y] is the value of season g in year y (NaN: no bucket); ranked
	// holds the values the covariance ranks.
	// a year is 12 buckets from the series' first, not a calendar year: a window that starts in October would else
	// hold two partial years, and the seasons' ranks would overlap in fewer of them (the same data tested at p = 2e-4
	// where it tests at 3e-9 from January)
	start := o.obs[0].T
	years := floorDiv(o.obs[len(o.obs)-1].T-start, seasons) + 1
	vals, ranked := make([][]float64, seasons), make([][]float64, seasons)
	for g := range vals {
		vals[g], ranked[g] = make([]float64, years), make([]float64, years)
		for y := range vals[g] {
			vals[g][y], ranked[g][y] = math.NaN(), math.NaN()
		}
	}
	for _, x := range o.obs {
		g, y := floorMod(x.T, seasons), floorDiv(x.T-start, seasons)
		vals[g][y], ranked[g][y] = x.V, x.V
		if cov == CovDetrended {
			ranked[g][y] = x.V - line.Slope*float64(x.T)
		}
	}
	var s, independent float64
	for g := range vals {
		col := present(vals[g])
		s += kendallScore(col)
		independent += kendallVar(col)
	}
	varS := independent
	for g := range ranked {
		for h := g + 1; h < seasons; h++ {
			varS += 2 * seasonCovariance(ranked[g], ranked[h])
		}
	}
	if cov == CovDetrended {
		varS = math.Max(varS, independent)
	}
	r := TrendResult{N: o.Len(), Seasons: seasons, S: s, VarS: varS, Inflation: 1, Line: line}
	r.Z = kendallZ(r.S, r.VarS)
	r.P = twoSided(r.Z)
	return r, nil
}

func present(col []float64) []float64 {
	out := make([]float64, 0, len(col))
	for _, x := range col {
		if !math.IsNaN(x) {
			out = append(out, x)
		}
	}
	return out
}

// seasonCovariance is Hirsch and Slack's σ_gh = (K + 4ΣR_g R_h − n(n+1)²)/3
// over the n years both seasons have, with R the average rank within them
// and K = Σ_{i<j} sign((a_i−a_j)(b_i−b_j)).
func seasonCovariance(a, b []float64) float64 {
	var x, y []float64
	for i := range a {
		if !math.IsNaN(a[i]) && !math.IsNaN(b[i]) {
			x = append(x, a[i])
			y = append(y, b[i])
		}
	}
	n := len(x)
	if n < 2 {
		return 0
	}
	rx, ry := averageRanks(x), averageRanks(y)
	var k, rr float64
	for i := range x {
		rr += rx[i] * ry[i]
		for j := i + 1; j < n; j++ {
			k += float64(sign(x[i]-x[j]) * sign(y[i]-y[j]))
		}
	}
	fn := float64(n)
	return (k + 4*rr - fn*(fn+1)*(fn+1)) / 3
}

// averageRanks are 1-based ranks, tied values sharing the mean of their ranks.
func averageRanks(v []float64) []float64 {
	idx := make([]int, len(v))
	for i := range idx {
		idx[i] = i
	}
	slices.SortFunc(idx, func(a, b int) int {
		switch {
		case v[a] < v[b]:
			return -1
		case v[a] > v[b]:
			return 1
		}
		return 0
	})
	r := make([]float64, len(v))
	for i := 0; i < len(idx); {
		j := i
		for j < len(idx) && v[idx[j]] == v[idx[i]] {
			j++
		}
		for k := i; k < j; k++ {
			r[idx[k]] = float64(i+j+1) / 2
		}
		i = j
	}
	return r
}

// StepResult is a Pettitt change-point test.
type StepResult struct {
	After     int     // index of the first observation after the change
	K         float64 // max |U_t|
	P         float64 // approximate two-sided p, 2·exp(−6K²/(f(n³+n²))), capped at 1
	Inflation float64 // f: 1 unless SerialAR1 found positive autocorrelation
	N         int
	// Before and AfterMedian are the segments' medians (of the values tested).
	Before, AfterMedian float64
}

// Dir is 1 when the level rises across the change, -1 when it falls, 0 when it does not move.
func (r StepResult) Dir() int { return sign(r.AfterMedian - r.Before) }

// Pettitt is Pettitt's change-point test on the values in order: U_t =
// Σ_{i≤t} Σ_{j>t} sign(v_i − v_j), K = max|U_t|, the change after the first
// t reaching K, and p ≈ 2·exp(−6K²/(n³+n²)). With SerialAR1 K² is divided
// by the Yue–Wang factor of the lag-1 autocorrelation left once each side's
// median is removed. It needs 4 observations.
func Pettitt(o Observations, serial Serial) (StepResult, error) {
	if o.Len() < 4 {
		return StepResult{}, &TooShortError{Have: o.Len(), Need: 4}
	}
	return pettitt(o, serial), nil
}

func pettitt(o Observations, serial Serial) StepResult {
	n := o.Len()
	v := o.Values()
	var u, k float64
	at := 0
	for t := 0; t < n-1; t++ {
		for j := range v {
			u += float64(sign(v[t] - v[j]))
		}
		if math.Abs(u) > k {
			k, at = math.Abs(u), t+1
		}
	}
	r := StepResult{After: at, K: k, Inflation: 1, N: n, Before: math.NaN(), AfterMedian: math.NaN()}
	if at > 0 {
		r.Before, r.AfterMedian = median(v[:at]), median(v[at:])
	} else {
		// every U_t is 0: the series has no order, every value ties
		r.Before, r.AfterMedian = median(v), median(v)
		r.After = n / 2
	}
	if serial != SerialNone && at > 0 {
		res := make([]float64, n)
		for i, x := range v {
			if i < at {
				res[i] = x - r.Before
			} else {
				res[i] = x - r.AfterMedian
			}
		}
		r.Inflation = serialInflation(o, res, serial)
	}
	fn := float64(n)
	r.P = min(1, 2*math.Exp(-6*k*k/(r.Inflation*(fn*fn*fn+fn*fn))))
	return r
}

// Side is the side of a one-sided test.
type Side uint8

const (
	// Greater: the first sample tends to be larger.
	Greater Side = iota
	// Less: the first sample tends to be smaller.
	Less
	// TwoSided: either.
	TwoSided
)

// MWResult is a Mann–Whitney test.
type MWResult struct {
	U     float64 // of the first sample: pairs where x > y, ties half
	P     float64
	Exact bool // P is the exact permutation p; else the normal approximation
}

// exact tests only run where they are cheap: the smaller sample at most
// mwExactSmall and, without ties, the pooled sample at most mwExactPooled
// (a table), or with ties no more than mwExactTiedCombos permutations to enumerate.
const (
	mwExactSmall  = 10
	mwExactPooled = 200
	// with ties the permutations are enumerated: up to this many.
	mwExactTiedCombos = 2e6
)

// MannWhitney tests whether x tends to exceed y (or the reverse, or either).
// With a small sample on either side it is exact, with or without ties (the p
// of a 3-point sample is not left to a normal approximation); otherwise it is
// the tie-corrected normal approximation with continuity correction.
func MannWhitney(x, y []float64, alt Side) (MWResult, error) {
	n1, n2 := len(x), len(y)
	if n1 == 0 || n2 == 0 {
		return MWResult{}, &TooShortError{Have: min(n1, n2), Need: 1}
	}
	for _, s := range [][]float64{x, y} {
		for _, v := range s {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return MWResult{}, ErrNotFinite
			}
		}
	}
	return mannWhitney(x, y, alt), nil
}

// mannWhitney is MannWhitney on samples already known finite and non-empty.
func mannWhitney(x, y []float64, alt Side) MWResult {
	n1, n2 := len(x), len(y)
	var u float64
	for _, a := range x {
		for _, b := range y {
			switch {
			case a > b:
				u++
			case a == b:
				u += 0.5
			}
		}
	}
	pooled := append(slices.Clone(x), y...)
	slices.Sort(pooled)
	var tieTerm float64
	ties := false
	for i := 0; i < len(pooled); {
		j := i
		for j < len(pooled) && pooled[j] == pooled[i] {
			j++
		}
		t := float64(j - i)
		tieTerm += t*t*t - t
		ties = ties || j-i > 1
		i = j
	}
	if !ties && min(n1, n2) <= mwExactSmall && n1+n2 <= mwExactPooled {
		return MWResult{U: u, P: exactMW(n1, n2, u, alt), Exact: true}
	}
	if min(n1, n2) <= mwExactSmall && choose(n1+n2, min(n1, n2)) <= mwExactTiedCombos {
		return MWResult{U: u, P: exactTiedMW(x, y, alt), Exact: true}
	}
	fn, fn1, fn2 := float64(n1+n2), float64(n1), float64(n2)
	mu := fn1 * fn2 / 2
	sd := math.Sqrt(fn1 * fn2 / 12 * ((fn + 1) - tieTerm/(fn*(fn-1))))
	if sd == 0 {
		return MWResult{U: u, P: 1}
	}
	var p float64
	switch alt {
	case Greater:
		p = normSF((u - mu - 0.5) / sd)
	case Less:
		p = normSF((mu - u - 0.5) / sd)
	default:
		p = min(1, 2*normSF((math.Abs(u-mu)-0.5)/sd))
	}
	return MWResult{U: u, P: min(1, p)}
}

// exactMW is the exact p from the permutation distribution of U without
// ties. f[m][u] counts arrangements of m x-values among the first n y-values
// with U = u; the largest of them is an x (it beats all n y-values: u − n
// with one fewer x) or a y (u unchanged).
func exactMW(n1, n2 int, u float64, alt Side) float64 {
	f := make([][]float64, n1+1)
	for m := range f {
		f[m] = make([]float64, n1*n2+1)
	}
	for m := range f {
		f[m][0] = 1
	}
	for n := 1; n <= n2; n++ {
		for m := 1; m <= n1; m++ {
			for k := n; k <= m*n; k++ {
				f[m][k] += f[m-1][k-n]
			}
		}
	}
	var total, ge, le float64
	for k, c := range f[n1] {
		total += c
		if float64(k) >= u {
			ge += c
		}
		if float64(k) <= u {
			le += c
		}
	}
	switch alt {
	case Greater:
		return ge / total
	case Less:
		return le / total
	}
	return min(1, 2*min(ge, le)/total)
}

// exactTiedMW is the exact p when values tie: every way the smaller sample
// could take its places among the pooled midranks is enumerated, and the
// rank sum compared with the observed one (midranks are multiples of 0.5,
// so the sums are exact in floating point).
func exactTiedMW(x, y []float64, alt Side) float64 {
	pooled := append(slices.Clone(x), y...)
	ranks := averageRanks(pooled)
	small, observed := len(x), 0.0
	for _, r := range ranks[:len(x)] {
		observed += r
	}
	if len(y) < len(x) {
		small, observed = len(y), 0
		for _, r := range ranks[len(x):] {
			observed += r
		}
	}
	var total, ge, le float64
	var walk func(from, left int, sum float64)
	walk = func(from, left int, sum float64) {
		if left == 0 {
			total++
			if sum >= observed {
				ge++
			}
			if sum <= observed {
				le++
			}
			return
		}
		for i := from; i <= len(ranks)-left; i++ {
			walk(i+1, left-1, sum+ranks[i])
		}
	}
	walk(0, small, 0)
	// the sample that is x has the larger rank sum when it tends to be larger;
	// if the enumerated sample is y, the sides swap
	greater, less := ge/total, le/total
	if len(y) < len(x) {
		greater, less = less, greater
	}
	switch alt {
	case Greater:
		return greater
	case Less:
		return less
	}
	return min(1, 2*min(greater, less))
}

// choose is C(n, k) as a float.
func choose(n, k int) float64 {
	c := 1.0
	for i := 1; i <= k; i++ {
		c = c * float64(n-k+i) / float64(i)
	}
	return c
}

// MannWhitneyMinP is the smallest exact one-sided p two samples of these
// sizes can give, 1/C(n1+n2, n1): a test at a level below it can never pass.
func MannWhitneyMinP(n1, n2 int) float64 { return 1 / choose(n1+n2, min(n1, n2)) }

// TwoPropResult is a two-proportion z test.
type TwoPropResult struct {
	Z    float64 // pooled standard score of p1 − p2
	P    float64 // two-sided
	Diff float64 // p1 − p2
}

// TwoProportion is the pooled two-proportion z test of x1/n1 against x2/n2.
// When both proportions are 0 or both 1 there is no variance and no evidence (Z = 0, P = 1).
func TwoProportion(x1, n1, x2, n2 uint32) (TwoPropResult, error) {
	if n1 == 0 || n2 == 0 || x1 > n1 || x2 > n2 {
		return TwoPropResult{}, ErrBadCounts
	}
	p1, p2 := float64(x1)/float64(n1), float64(x2)/float64(n2)
	pooled := (float64(x1) + float64(x2)) / (float64(n1) + float64(n2))
	se := math.Sqrt(pooled * (1 - pooled) * (1/float64(n1) + 1/float64(n2)))
	if se == 0 {
		return TwoPropResult{P: 1, Diff: p1 - p2}, nil
	}
	z := (p1 - p2) / se
	return TwoPropResult{Z: z, P: twoSided(z), Diff: p1 - p2}, nil
}

// BenjaminiHochberg returns each p's adjusted q-value (the least FDR level
// at which it is rejected), in the order given: sorted ascending,
// q_(i) = min_{j≥i} p_(j)·m/j, capped at 1.
func BenjaminiHochberg(p []float64) ([]float64, error) {
	for _, x := range p {
		if math.IsNaN(x) || x < 0 || x > 1 {
			return nil, ErrBadProbability
		}
	}
	idx := make([]int, len(p))
	for i := range idx {
		idx[i] = i
	}
	slices.SortStableFunc(idx, func(a, b int) int {
		switch {
		case p[a] < p[b]:
			return -1
		case p[a] > p[b]:
			return 1
		}
		return 0
	})
	q := make([]float64, len(p))
	next := 1.0
	for rank := len(idx); rank >= 1; rank-- {
		next = min(next, p[idx[rank-1]]*(float64(len(p))/float64(rank)))
		q[idx[rank-1]] = next
	}
	return q, nil
}

// FamilyAlpha is the level of one of m tests with a family-wise error of
// AlphaFamily (Bonferroni): AlphaFamily/m, m at least 1.
func FamilyAlpha(m uint16) float64 { return AlphaFamily / float64(max(m, 1)) }

// ZOpen is z_open = Φ⁻¹(1 − AlphaFamily/(2m)), the two-sided standard score
// that opens a change among m tests, m at least 1.
func ZOpen(m uint16) float64 {
	return math.Sqrt2 * math.Erfcinv(AlphaFamily/float64(max(m, 1)))
}

// Cadence is the size of a long series' buckets.
type Cadence uint8

const (
	// Monthly buckets: 12 seasons, at least 24 buckets.
	Monthly Cadence = iota
	// Quarterly buckets: 4 seasons, at least 12 buckets.
	Quarterly
	// Yearly buckets: no season, at least 6 buckets.
	Yearly
)

func (c Cadence) perYear() int     { return [...]int{12, 4, 1}[c] }
func (c Cadence) minBuckets() int  { return [...]int{24, 12, 6}[c] }
func (c Cadence) String() string   { return [...]string{"month", "quarter", "year"}[c] }
func (c Cadence) isMonthly() bool  { return c == Monthly }
func (c Cadence) rampBuckets() int { return [...]int{18, 6, 2}[c] }

// Detection floors of §5 "Long horizons".
const (
	// stepSideMin is the least buckets either side of a change point.
	stepSideMin = 6
	// rampFraction: a series whose first rampBuckets rise from below this
	// fraction of its later median is an adoption ramp, not a trend.
	rampFraction = 0.25
	// dataStartFraction: a change whose before-median is below this fraction of the after-median is where history begins.
	dataStartFraction = 0.10
	// dataStartFloor: or whose before-median is below this per bucket.
	dataStartFloor = 2
	// trendAnnualFloor: |annual Sen slope| must reach this fraction of the median bucket,
	trendAnnualFloor = 0.10
	// trendChangeFloor: and the fitted change this fraction of it (at least trendChangeUnits),
	trendChangeFloor = 0.20
	trendChangeUnits = 10
	// stepFraction and stepUnits: |median after − before| must reach max(stepUnits, stepFraction·before).
	stepFraction = 0.25
	stepUnits    = 5
)

// Long is the verdict on a long series (§5 "Long horizons"); one of NoLong,
// DataStart, Trending, Stepping.
type Long interface{ long() }

// NoLong is nothing to publish.
type NoLong struct{}

// DataStart is where history begins (a connector's backfill window): a
// Health note "history starts ‹bucket›", never a change.
type DataStart struct{ At int32 }

// Trending is a monotone trend, seasonality removed when Seasoned.
type Trending struct {
	Dir        int
	Annual     float64 // Sen slope per year
	RelAnnual  float64 // Annual / median bucket
	Fitted     float64 // slope × the span of T: the fitted change over the series
	P          float64
	Seasoned   bool
	Unseasoned bool // a monthly series too short for the seasonal test: halve the confidence
}

// Stepping is one level shift (a Pettitt change point).
type Stepping struct {
	Dir           int
	At            int32 // T of the first bucket after the change
	Before, After float64
	P             float64
}

func (NoLong) long()    {}
func (DataStart) long() {}
func (Trending) long()  {}
func (Stepping) long()  {}

// LongAnalysis is the tests of one long series, before any threshold.
type LongAnalysis struct {
	Cadence Cadence
	// Obs is the series tested: leading empty buckets and an adoption ramp trimmed.
	Obs Observations
	// Ramp is set when the first buckets were an adoption ramp (Health "history
	// builds up from RampUntil"); it is set on a TooShortError too.
	Ramp      bool
	RampUntil int32
	Seasoned  bool
	Trend     TrendResult // seasonal when Seasoned, else Yue–Wang corrected
	Step      StepResult  // on the deseasonalized values, see AnalyzeLong
	// Lead is the change point of the buckets before Step's, tested on its own (HasLead): where the history begins
	// when a later, larger step hides it from the one change point a series reports.
	Lead    StepResult
	HasLead bool
	// LeadRSS is the squared residuals of three level medians, split at Lead's change point and at Step's: the model
	// of a start under a later step, against which the line is held.
	LeadRSS float64
	// startFloor is the per-bucket level under which a change is where history begins (none for percentages).
	startFloor float64
	// TrendRSS and StepRSS are the squared residuals of a Sen line and of two
	// level medians over the deseasonalized values: the smaller model is the one reported.
	TrendRSS, StepRSS float64
	Median            float64 // of the buckets' values
}

// AnalyzeLong runs §5's tests on a count, sum or days series whose empty
// buckets are zero-filled and whose dropped (bulk-date) buckets are gaps.
//
// It trims leading zero buckets and an adoption ramp, and needs the cadence's
// minimum span (24 months, 12 quarters, 6 years; else *TooShortError, with
// Ramp still reported). The trend is the seasonal Kendall test (the covariance
// of the seasons' ranks taken over the values less the Sen trend) when monthly
// with at least SeasonalFrom buckets, else Mann–Kendall with the AR(1)
// correction. The step is Pettitt's test on the deseasonalized values, with
// each season's offset measured against the Sen line, then against the step's
// own two levels (the better fit of the two is kept). Neither test is inflated
// for dependence between months beyond what those corrections hold: see
// TestAnalyzeLongSeasonalNullSize for the size measured.
//
// Deviation from the plan, which runs Pettitt on the Sen-detrended residuals:
// the Sen slope of a clean step is a median that falls on the step's ramp, so
// detrending removes most of the step (a 5σ step in 60 buckets tests at
// p = 4e-4..8e-3, below the power the plan's T2 needs). Pettitt runs on the
// deseasonalized values instead, and a trend never reports a midpoint step
// because the model with the smaller squared residual (line or step) is the
// only one reported (the plan's "one per series"). Where a step rises from
// under a level near nothing, its change point is where history starts
// (OpensStart), tested apart.
func AnalyzeLong(o Observations, c Cadence) (LongAnalysis, error) {
	a := LongAnalysis{Cadence: c, startFloor: dataStartFloor}
	if o.percent {
		a.startFloor = 0
	}
	obs := o.obs
	for len(obs) > 0 && obs[0].V == 0 {
		obs = obs[1:]
	}
	if len(obs) == 0 {
		return a, &TooShortError{Have: 0, Need: c.minBuckets()}
	}
	first := obs[0].T
	cut := slices.IndexFunc(obs, func(x Obs) bool { return x.T >= first+int32(c.rampBuckets()) })
	if cut > 0 && len(obs)-cut >= 3 {
		later := make([]float64, 0, len(obs)-cut)
		for _, x := range obs[cut:] {
			later = append(later, x.V)
		}
		early := Observations{obs: obs[:cut]}
		head := early.Values()[:min(3, cut)]
		if m := median(later); m > 0 && median(head) < rampFraction*m && cut >= 3 {
			if r, err := MannKendall(early, SerialNone); err == nil && r.Z > 0 && r.P < AlphaKeep {
				a.Ramp, a.RampUntil = true, obs[cut].T
				obs = obs[cut:]
			}
		}
	}
	a.Obs = Observations{obs: obs, percent: o.percent}
	if a.Obs.Span() < c.minBuckets() || a.Obs.Len() < 4 {
		return a, &TooShortError{Have: a.Obs.Span(), Need: c.minBuckets()}
	}
	a.Median = median(a.Obs.Values())

	seasons := 0
	if c.isMonthly() && a.Obs.Span() >= SeasonalFrom {
		seasons = MonthsPerYear
	}
	var err error
	if seasons > 0 {
		a.Trend, err = SeasonalKendall(a.Obs, seasons, CovDetrended)
		a.Seasoned = err == nil
	}
	if !a.Seasoned {
		seasons = 0
		a.Trend = mannKendall(a.Obs, SerialAR1Bound)
	}

	// y: the values less each season's median offset from the Sen line.
	y := a.Obs.Values()
	if seasons > 0 {
		var all []float64
		bySeason := make([][]float64, seasons)
		for _, x := range a.Obs.obs {
			r := x.V - a.Trend.Line.Slope*float64(x.T)
			all = append(all, r)
			g := floorMod(x.T, seasons)
			bySeason[g] = append(bySeason[g], r)
		}
		overall := median(all)
		for i, x := range a.Obs.obs {
			y[i] -= median(bySeason[floorMod(x.T, seasons)]) - overall
		}
	}
	yo := Observations{obs: slices.Clone(a.Obs.obs)}
	for i := range yo.obs {
		yo.obs[i].V = y[i]
	}
	a.Step = pettitt(yo, SerialAR1Bound)
	stepObs := yo
	if seasons > 0 {
		if alt, step := stepDeseasonalized(a.Obs, seasons, a.Step); step.After > 0 && stepRSS(alt, step) < stepRSS(yo, a.Step) {
			a.Step, stepObs = step, alt
		}
	}

	line := senLine(yo, a.Trend.Line.Slope)
	for _, x := range yo.obs {
		d := x.V - line.At(x.T)
		a.TrendRSS += d * d
	}
	a.StepRSS = stepRSS(stepObs, a.Step)
	if a.Step.After >= 2*stepSideMin {
		lead := pettitt(Observations{obs: stepObs.obs[:a.Step.After]}, SerialAR1Bound)
		// six buckets against the rest cannot reach a family-wise level by Pettitt's approximation, which is loose in
		// samples this small: the leading buckets are tested against every bucket after them, exactly (never by the
		// normal approximation), and the p is multiplied by the change points Pettitt chose among, as it picked the split
		// from the same data
		if v := stepObs.Values(); startShape(lead, a.startFloor) {
			if mw, err := MannWhitney(v[:lead.After], v[lead.After:], Less); err == nil && mw.Exact {
				lead.P = min(1, mw.P*float64(lead.N-2*stepSideMin+1))
			}
			for _, seg := range [][]float64{v[:lead.After], v[lead.After:a.Step.After], v[a.Step.After:]} {
				m := median(seg)
				for _, x := range seg {
					a.LeadRSS += (x - m) * (x - m)
				}
			}
		}
		a.Lead, a.HasLead = lead, true
	}
	return a, nil
}

// stepRSS is the squared residuals of o from the two level medians of a step.
func stepRSS(o Observations, s StepResult) float64 {
	var rss float64
	for i, x := range o.obs {
		seg := s.Before
		if i >= s.After {
			seg = s.AfterMedian
		}
		rss += (x.V - seg) * (x.V - seg)
	}
	return rss
}

// stepDeseasonalized is Pettitt's test on the values with each season's offset measured against the two levels of the
// step itself, from the candidate's change point until it holds. The Sen line a step leaves sloped puts a spurious
// offset on every month of the year (a clean step in 60 buckets tests at p = 7e-3 deseasonalized against it).
func stepDeseasonalized(o Observations, seasons int, from StepResult) (Observations, StepResult) {
	v := o.Values()
	cand := from
	var y Observations
	for range 4 {
		at := cand.After
		r := make([]float64, len(v))
		bySeason := make([][]float64, seasons)
		for i, x := range o.obs {
			level := median(v[:at])
			if i >= at {
				level = median(v[at:])
			}
			r[i] = x.V - level
			g := floorMod(x.T, seasons)
			bySeason[g] = append(bySeason[g], r[i])
		}
		overall := median(r)
		y = Observations{obs: slices.Clone(o.obs)}
		for i, x := range o.obs {
			y.obs[i].V = x.V - (median(bySeason[floorMod(x.T, seasons)]) - overall)
		}
		next := pettitt(y, SerialAR1Bound)
		if next.After == at || next.After == 0 {
			return y, next
		}
		cand = next
	}
	return y, cand
}

// stepWins is whether two level medians fit the series better than a line.
func (a LongAnalysis) stepWins() bool { return a.StepRSS < a.TrendRSS }

// Opens is the verdict at the family-wise level of m tests: p < 0.01/m and
// the effect floors. A step whose before-level is under 10% of its
// after-level (or under 2 a bucket) is DataStart, never a Stepping.
func (a LongAnalysis) Opens(m uint16) Long {
	alpha := FamilyAlpha(m)
	if a.stepWins() {
		s := a.Step
		if s.P >= alpha || s.After < stepSideMin || s.N-s.After < stepSideMin {
			return NoLong{}
		}
		at := a.Obs.At(s.After).T
		if s.AfterMedian > s.Before && (s.Before < dataStartFraction*s.AfterMedian || s.Before < a.startFloor) {
			return DataStart{At: at}
		}
		if math.Abs(s.AfterMedian-s.Before) < math.Max(stepUnits, stepFraction*math.Abs(s.Before)) {
			return NoLong{}
		}
		return Stepping{Dir: s.Dir(), At: at, Before: s.Before, After: s.AfterMedian, P: s.P}
	}
	t := a.Trend
	if t.P >= alpha {
		return NoLong{}
	}
	span := float64(a.Obs.obs[a.Obs.Len()-1].T - a.Obs.obs[0].T)
	annual := t.Line.Slope * float64(a.Cadence.perYear())
	med := math.Abs(a.Median)
	if math.Abs(annual) < trendAnnualFloor*med || math.Abs(t.Line.Slope*span) < math.Max(trendChangeUnits, trendChangeFloor*med) {
		return NoLong{}
	}
	rel := 0.0
	if med > 0 {
		rel = annual / med
	}
	return Trending{
		Dir: sign(t.Line.Slope), Annual: annual, RelAnnual: rel, Fitted: t.Line.Slope * span,
		P: t.P, Seasoned: a.Seasoned, Unseasoned: a.Cadence.isMonthly() && !a.Seasoned,
	}
}

// startShape is whether a change point is where history begins: at least stepSideMin buckets on each side and a level
// before it under dataStartFraction of the level after, or under floor a bucket.
func startShape(s StepResult, floor float64) bool {
	return s.After >= stepSideMin && s.N-s.After >= stepSideMin && s.AfterMedian > s.Before &&
		(s.Before < dataStartFraction*s.AfterMedian || s.Before < floor)
}

// start is the change point that is where history begins, if the series has one: its change point when that is one
// and two level medians fit the series better than a line, else the one before it when its split does.
func (a LongAnalysis) start() (StepResult, bool) {
	switch {
	case startShape(a.Step, a.startFloor) && a.stepWins():
		return a.Step, true
	case a.HasLead && startShape(a.Lead, a.startFloor) && a.LeadRSS < a.TrendRSS:
		return a.Lead, true
	}
	return StepResult{}, false
}

// OpensStart is whether history begins in the series, at the family-wise level of m tests: a change point, the
// series' own or the one before a larger later step, from a level near nothing (never a change, a Health note).
func (a LongAnalysis) OpensStart(m uint16) (DataStart, bool) {
	s, ok := a.start()
	if !ok || s.P >= FamilyAlpha(m) {
		return DataStart{}, false
	}
	return DataStart{At: a.Obs.At(s.After).T}, true
}

// KeepsStart is whether an open data start still holds, at p < AlphaKeep.
func (a LongAnalysis) KeepsStart() bool {
	s, ok := a.start()
	return ok && s.P < AlphaKeep
}

// Keeps is whether an open Trending or Stepping still holds: the same model
// wins, in the same direction, at p < AlphaKeep.
func (a LongAnalysis) Keeps(was Long) bool {
	switch w := was.(type) {
	case Trending:
		return !a.stepWins() && a.Trend.P < AlphaKeep && sign(a.Trend.Line.Slope) == w.Dir
	case Stepping:
		return a.stepWins() && a.Step.P < AlphaKeep && a.Step.Dir() == w.Dir
	}
	return false
}

// DepartureBuckets is how many of the newest complete buckets a recent
// departure compares, and DeparturePrior how many earlier ones it needs.
const (
	DepartureBuckets = 3
	DeparturePrior   = 24
)

// Departure is the last DepartureBuckets buckets against a seasonal expectation.
type Departure struct {
	Dir int     // sign of the median recent deviation
	P   float64 // two-sided over both directions: min(1, 2·the one-sided p in Dir)
	// Shift is the median deviation of the recent buckets from their
	// expectation, relative to it when every expectation is positive.
	Shift    float64
	Relative bool
}

// Deviations are how far buckets sit from the median of their season among
// the other earlier buckets: the newest DepartureBuckets (Recent) and every
// earlier one (Prior, each against the others of its season). Relative says
// the deviations are fractions of the expectation, which needs every
// expectation positive; otherwise they are differences.
type Deviations struct {
	Recent, Prior []float64
	Relative      bool
}

// SeasonalDeviations is the deviations of o's last DepartureBuckets buckets
// from their season's median among the earlier ones (at least DeparturePrior
// of them, each season with 2 or more). A bucket whose season has no peer is left out.
func SeasonalDeviations(o Observations, c Cadence) (Deviations, error) {
	n := o.Len()
	if n < DepartureBuckets+DeparturePrior {
		return Deviations{}, &TooShortError{Have: n, Need: DepartureBuckets + DeparturePrior}
	}
	prior, recent := o.obs[:n-DepartureBuckets], o.obs[n-DepartureBuckets:]
	seasons := c.perYear()
	bySeason := make([][]float64, seasons)
	for _, x := range prior {
		g := floorMod(x.T, seasons)
		bySeason[g] = append(bySeason[g], x.V)
	}
	var priorV, recentV, priorE, recentE []float64
	for _, x := range prior {
		g := bySeason[floorMod(x.T, seasons)]
		if len(g) < 2 {
			continue
		}
		others := make([]float64, 0, len(g)-1)
		skipped := false
		for _, v := range g {
			if v == x.V && !skipped {
				skipped = true
				continue
			}
			others = append(others, v)
		}
		priorV, priorE = append(priorV, x.V), append(priorE, median(others))
	}
	for _, x := range recent {
		if g := bySeason[floorMod(x.T, seasons)]; len(g) >= 2 {
			recentV, recentE = append(recentV, x.V), append(recentE, median(g))
		}
	}
	if len(recentV) < DepartureBuckets || len(priorV) < DeparturePrior {
		return Deviations{}, &TooShortError{Have: min(len(recentV)+DeparturePrior-DepartureBuckets, len(priorV)), Need: DeparturePrior}
	}
	d := Deviations{Relative: true}
	for _, e := range slices.Concat(priorE, recentE) {
		d.Relative = d.Relative && e > 0
	}
	dev := func(v, e []float64) []float64 {
		out := make([]float64, len(v))
		for i := range v {
			out[i] = v[i] - e[i]
			if d.Relative {
				out[i] /= e[i]
			}
		}
		return out
	}
	d.Recent, d.Prior = dev(recentV, recentE), dev(priorV, priorE)
	return d, nil
}

// DetectDeparture compares the last DepartureBuckets buckets with the
// median of their season among the earlier buckets (SeasonalDeviations) by
// Mann–Whitney: the recent deviations against the earlier buckets' own. It
// never publishes; at BH q < DriftQ the notebook registers it.
func DetectDeparture(o Observations, c Cadence) (Departure, error) {
	dv, err := SeasonalDeviations(o, c)
	if err != nil {
		return Departure{}, err
	}
	d := Departure{Dir: sign(median(dv.Recent)), Shift: median(dv.Recent), Relative: dv.Relative}
	side := Greater
	if d.Dir < 0 {
		side = Less
	}
	if d.Dir == 0 {
		d.P = 1
		return d, nil
	}
	d.P = min(1, 2*mannWhitney(dv.Recent, dv.Prior, side).P)
	return d, nil
}
