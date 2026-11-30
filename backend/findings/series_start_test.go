package findings

import (
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stagedSeries is a quarterly series of 6 leading buckets near nothing, then levels of 24 and 42.
func stagedSeries(lowRun, midRun, highRun int) []float64 {
	var v []float64
	for i := range lowRun {
		v = append(v, float64(1+i%2))
	}
	for range midRun {
		v = append(v, 24)
	}
	for range highRun {
		v = append(v, 42)
	}
	return v
}

// The change point before a larger step is tested against every later bucket, exactly, and its p carries the
// number of change points Pettitt chose among.
func TestStartUnderAStepIsExactAndAdjusted(t *testing.T) {
	v := stagedSeries(6, 14, 15)
	a, err := AnalyzeLong(seq(t, 0, v), Quarterly)
	require.NoError(t, err)
	require.True(t, a.HasLead)
	mw, err := MannWhitney(v[:6], v[6:], Less)
	require.NoError(t, err)
	require.True(t, mw.Exact)
	splits := float64(a.Lead.N - 2*stepSideMin + 1)
	assert.Greater(t, splits, 1.0)
	assert.InDelta(t, mw.P*splits, a.Lead.P, 1e-15)
	_, ok := a.OpensStart(500)
	assert.True(t, ok)

	t.Run("a test that is only approximate does not stand in for the exact one", func(t *testing.T) {
		// 6 of 52 with ties is more than the exact test enumerates: Pettitt's own p, 0.013, stays
		a, err := AnalyzeLong(seq(t, 0, stagedSeries(6, 12, 40)), Quarterly)
		require.NoError(t, err)
		require.True(t, a.HasLead)
		mw, err := MannWhitney(stagedSeries(6, 0, 0), stagedSeries(0, 12, 40), Less)
		require.NoError(t, err)
		require.False(t, mw.Exact)
		_, ok := a.OpensStart(2)
		assert.False(t, ok, "p %.3g", a.Lead.P)
	})
}

// A start needs two level medians (three, with a later step) to fit better than a line: a smooth climb from under two
// a bucket is a trend, not a start, however sharp the split Pettitt finds in it.
func TestStartNeedsTheStepToBeatTheLine(t *testing.T) {
	v := make([]float64, 24)
	for i := range v {
		v[i] = math.Round(5*math.Exp(0.08*float64(i))) / 10
	}
	a, err := AnalyzeLong(seq(t, 0, v), Quarterly)
	require.NoError(t, err)
	require.True(t, a.HasLead && startShape(a.Lead, a.startFloor), "the split has the shape of a start")
	require.Less(t, a.Lead.P, FamilyAlpha(500), "and the p of one")
	assert.False(t, a.stepWins())
	_, ok := a.OpensStart(500)
	assert.False(t, ok)
}

// A share is in percent: under 2 points is not "under 2 a bucket".
func TestStartFloorIsNotForPercentages(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	v := gen(rng, genOpts{n: 60, base: 1.2, stepAt: 30, stepTo: 12, noise: 0.2})
	counts, err := AnalyzeLong(seq(t, 0, v), Monthly)
	require.NoError(t, err)
	_, isStart := counts.Opens(2).(DataStart)
	assert.True(t, isStart, "counts of 1 a bucket: %T", counts.Opens(2))
	_, ok := counts.OpensStart(2)
	assert.True(t, ok)

	share, err := AnalyzeLong(seq(t, 0, v).AsPercent(), Monthly)
	require.NoError(t, err)
	st, isStep := share.Opens(2).(Stepping)
	assert.True(t, isStep, "a share from 1.2% to 12% is a change: %T", share.Opens(2))
	assert.InDelta(t, 12, st.After, 3)
	_, ok = share.OpensStart(2)
	assert.False(t, ok)
}

// The start test holds its size on series that have no start: flat counts, a low count, a strongly seasonal one, a
// share, a drifting AR(1) level, at both grains.
func TestOpensStartNulls(t *testing.T) {
	ar1 := func(rng *rand.Rand, n int, base float64) []float64 {
		v := make([]float64, n)
		e := 0.0
		for i := range v {
			e = 0.6*e + rng.NormFloat64()*math.Sqrt(base)
			v[i] = max(0, math.Round(base+e))
		}
		return v
	}
	kinds := map[string]func(rng *rand.Rand, i int) (Observations, Cadence){
		"flat counts": func(rng *rand.Rand, i int) (Observations, Cadence) {
			return seq(t, 0, gen(rng, genOpts{n: 30 + i%40, base: 50, noise: 1})), Monthly
		},
		"low counts": func(rng *rand.Rand, i int) (Observations, Cadence) {
			return seq(t, 0, gen(rng, genOpts{n: 30 + i%40, base: 3, noise: 1})), Monthly
		},
		"seasonal": func(rng *rand.Rand, i int) (Observations, Cadence) {
			return seq(t, 0, gen(rng, genOpts{n: 30 + i%40, base: 80, seasonAmp: 0.6, noise: 1, start: i % 12})), Monthly
		},
		"quarterly counts": func(rng *rand.Rand, i int) (Observations, Cadence) {
			return seq(t, 0, gen(rng, genOpts{n: 20 + i%30, base: 30, noise: 1})), Quarterly
		},
		"share": func(rng *rand.Rand, i int) (Observations, Cadence) {
			return seq(t, 0, gen(rng, genOpts{n: 30 + i%40, base: 12, noise: 0.5})).AsPercent(), Monthly
		},
		"AR(1)": func(rng *rand.Rand, i int) (Observations, Cadence) {
			return seq(t, 0, ar1(rng, 30+i%40, 40)), Monthly
		},
	}
	for name, make := range kinds {
		t.Run(name, func(t *testing.T) {
			rng := rand.New(rand.NewPCG(71, 72))
			opened := 0
			for i := range 300 {
				o, c := make(rng, i)
				a, err := AnalyzeLong(o, c)
				require.NoError(t, err)
				if _, ok := a.OpensStart(2); ok {
					opened++
				}
			}
			assert.LessOrEqual(t, opened, 1, "starts among 300 null series at p < 0.005")
		})
	}
}

// Nulls that do reach the start test: counts near nothing (Poisson, mean 1 to 2 a bucket) have a before-median under
// the floor wherever the change point falls, so only the test's p stands between them and a start, and a real step
// between two levels near each other must fail the start's shape. Each opens no more often than the level it states.
func TestOpensStartNullsThatReachTheTest(t *testing.T) {
	const series = 500
	poisson := func(rng *rand.Rand, lambda float64) float64 {
		limit, p, k := math.Exp(-lambda), 1.0, 0
		for p *= rng.Float64(); p > limit; p *= rng.Float64() {
			k++
		}
		return float64(k)
	}
	counts := func(rng *rand.Rand, n int) []float64 {
		lambda := 1 + rng.Float64()
		v := make([]float64, n)
		for i := range v {
			v[i] = poisson(rng, lambda)
		}
		return v
	}
	kinds := map[string]func(rng *rand.Rand, i int) (Observations, Cadence){
		"monthly Poisson 1 to 2": func(rng *rand.Rand, i int) (Observations, Cadence) {
			return seq(t, 0, counts(rng, 30+i%51)), Monthly
		},
		"quarterly Poisson 1 to 2": func(rng *rand.Rand, i int) (Observations, Cadence) {
			return seq(t, 0, counts(rng, 30+i%51)), Quarterly
		},
		"a step that is not from near nothing": func(rng *rand.Rand, i int) (Observations, Cadence) {
			n := 30 + i%51
			v := make([]float64, n)
			for j := range v {
				level := 20.0
				if j >= n/2 {
					level = 35
				}
				v[j] = poisson(rng, level)
			}
			return seq(t, 0, v), Monthly
		},
	}
	for name, make := range kinds {
		t.Run(name, func(t *testing.T) {
			rng := rand.New(rand.NewPCG(81, 82))
			opened, shaped := 0, 0
			for i := range series {
				o, c := make(rng, i)
				a, err := AnalyzeLong(o, c)
				require.NoError(t, err)
				if startShape(a.Step, a.startFloor) || a.HasLead && startShape(a.Lead, a.startFloor) {
					shaped++
				}
				if _, ok := a.OpensStart(2); ok {
					opened++
				}
			}
			t.Logf("%s: %d of %d have a start's shape, %d opened (level %.4f)", name, shaped, series, opened, FamilyAlpha(2))
			if strings.HasPrefix(name, "a step") {
				assert.Zero(t, shaped, "a step between near levels has no start's shape")
			} else {
				assert.Greater(t, shaped, series/4, "the nulls reach the start test")
			}
			assert.LessOrEqual(t, float64(opened), FamilyAlpha(2)*series, "opened a start more often than its level")
		})
	}
}
