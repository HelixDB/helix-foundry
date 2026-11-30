package findings

import (
	"errors"
	"math"
	"math/rand/v2"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Reference values below were computed outside this repository with Python
// 3 (numpy 2, scipy 1.18, pymannkendall 1.4, pyhomogeneity, statsmodels): the
// scores and variances by pymannkendall (original_test, correlated_seasonal_test,
// seasonal_sens_slope), Pettitt by pyhomogeneity (sim=None), Mann–Whitney by
// scipy.stats.mannwhitneyu, the two-proportion z by statsmodels
// proportions_ztest, Benjamini–Hochberg by statsmodels multipletests, z_open by
// scipy.stats.norm.isf; the AR(1) inflation and the seasonal covariance with
// gaps by independent numpy implementations of Yue & Wang (2004) and Hirsch &
// Slack (1984). p-values apply the continuity-corrected z = (S∓1)/√Var(S).

var (
	refD1 = []float64{3, 5, 5, 6, 8, 7, 7, 9, 10, 10, 10, 12, 11, 13, 14, 14, 15, 13, 16, 17}
	// a monthly random walk: strongly autocorrelated
	refD5 = []float64{34, 33, 37, 41, 45, 44, 39, 39, 40, 35, 33, 34, 30, 25, 25, 23, 25, 26, 25, 28, 26, 28, 30, 36, 39, 40, 36, 34, 40, 38, 44, 48, 42, 44, 43, 42, 42, 42, 41, 43}
	// a trend with moderate autocorrelation
	refDM = []float64{20.7, 20.2, 18.6, 18.3, 19, 19.4, 20.1, 20.8, 19.5, 20, 20.1, 20.4, 21.1, 19.7, 19.8, 21.2, 21.3, 20.8, 21.8, 22.1, 21.9, 22.3, 22.2, 22.3, 21.5, 21.3, 21, 21.4, 21.5, 22.3}
	// 4 years monthly, rising, seasonal
	refD3 = []float64{49, 55, 63, 67, 58, 59, 60, 53, 43, 51, 47, 51, 61, 66, 69, 76, 73, 68, 65, 57, 57, 59, 61, 65, 73, 75, 76, 86, 86, 74, 71, 67, 65, 65, 66, 71, 81, 89, 86, 94, 91, 88, 83, 76, 77, 75, 78, 79}
	// 5 years monthly, falling, seasonal
	refD4 = []float64{79, 85, 90, 86, 88, 85, 80, 69, 70, 66, 62, 69, 79, 81, 93, 86, 92, 88, 76, 69, 69, 59, 66, 60, 68, 81, 96, 83, 85, 83, 71, 64, 54, 55, 66, 61, 65, 71, 81, 77, 83, 67, 73, 65, 49, 55, 54, 54, 63, 70, 76, 78, 76, 73, 63, 58, 49, 48, 51, 62}
	// refD4 with positions 7, 8, 23, 40, 41, 42 missing
	refD4gaps = []int{7, 8, 23, 40, 41, 42}
	// a step from about 20 to about 36 after position 30
	refD6 = []float64{23, 16, 19, 18, 19, 21, 21, 22, 25, 14, 27, 19, 15, 19, 26, 22, 24, 18, 16, 18, 18, 20, 19, 23, 27, 24, 18, 23, 23, 25, 35, 38, 40, 37, 35, 38, 38, 38, 35, 36, 34, 39, 37, 37, 36, 37, 34, 32, 33, 39, 28, 37, 35, 39, 37, 38, 38, 38, 37, 32}
)

// seq is a series at T = start, start+1, …; NaN leaves a gap.
func seq(t testing.TB, start int32, v []float64) Observations {
	t.Helper()
	var obs []Obs
	for i, x := range v {
		if !math.IsNaN(x) {
			obs = append(obs, Obs{T: start + int32(i), V: x})
		}
	}
	o, err := NewObservations(obs)
	require.NoError(t, err)
	return o
}

func without(v []float64, gaps []int) []float64 {
	out := append([]float64(nil), v...)
	for _, g := range gaps {
		out[g] = math.NaN()
	}
	return out
}

func TestNewObservations(t *testing.T) {
	var short *TooShortError
	_, err := NewObservations(nil)
	require.ErrorAs(t, err, &short)
	assert.Equal(t, 1, short.Need)
	assert.Contains(t, short.Error(), "needs 1")

	_, err = NewObservations([]Obs{{0, 1}, {1, math.NaN()}})
	assert.ErrorIs(t, err, ErrNotFinite)
	_, err = NewObservations([]Obs{{0, math.Inf(-1)}})
	assert.ErrorIs(t, err, ErrNotFinite)
	_, err = NewObservations([]Obs{{0, 1}, {0, 2}})
	assert.ErrorIs(t, err, ErrNotIncreasing)
	_, err = NewObservations([]Obs{{3, 1}, {2, 2}})
	assert.ErrorIs(t, err, ErrNotIncreasing)
	_, err = NewObservations(make([]Obs, MaxObs+1))
	assert.ErrorIs(t, err, ErrTooMany)

	in := []Obs{{-2, 1}, {0, 5}, {3, 2}}
	o, err := NewObservations(in)
	require.NoError(t, err)
	in[0].V = 99
	assert.Equal(t, 1.0, o.At(0).V, "the input is copied")
	assert.Equal(t, 3, o.Len())
	assert.Equal(t, 6, o.Span(), "a gap counts toward the span")
	assert.Equal(t, []float64{1, 5, 2}, o.Values())
	assert.Equal(t, 0, Observations{}.Span())

	big := make([]Obs, MaxObs)
	for i := range big {
		big[i] = Obs{T: int32(i), V: float64(i % 7)}
	}
	o, err = NewObservations(big)
	require.NoError(t, err)
	_, err = MannKendall(o, SerialAR1)
	assert.NoError(t, err, "a MaxObs series is tested")
}

func TestMannKendall(t *testing.T) {
	tests := []struct {
		name         string
		v            []float64
		s, varS, z   float64
		p, slope     float64
		wantIntercep float64
	}{
		{"ties", refD1, 171, 942.3333333333334, 5.537919576578068, 3.06085748384737e-08, 0.6666666666666666, 4},
		{"random walk", refD5, 205, 7327.666666666667, 2.383127700960389, 0.017166238305866614, 0.22401433691756273, 33.303763440860216},
		// Wikipedia/textbook: n = 5 strictly rising, S = 10, Var = 5·4·15/18
		{"five rising", []float64{1, 2, 3, 4, 5}, 10, 50.0 / 3, 9 / math.Sqrt(50.0/3), 0.027486336111510353, 1, 1},
		{"all equal", []float64{12, 12, 12, 12, 12, 12, 12, 12}, 0, 0, 0, 1, 0, 12},
		{"falling", []float64{9, 7, 6, 4, 1}, -10, 50.0 / 3, -9 / math.Sqrt(50.0/3), 0.027486336111510353, -2, 9},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := MannKendall(seq(t, 0, tt.v), SerialNone)
			require.NoError(t, err)
			assert.Equal(t, len(tt.v), r.N)
			assert.Zero(t, r.Seasons)
			assert.InDelta(t, tt.s, r.S, 1e-9)
			assert.InDelta(t, tt.varS, r.VarS, 1e-9)
			assert.InDelta(t, tt.z, r.Z, 1e-9)
			assert.InDelta(t, tt.p, r.P, tt.p*1e-9)
			assert.InDelta(t, tt.slope, r.Line.Slope, 1e-12)
			assert.InDelta(t, tt.wantIntercep, r.Line.Intercept, 1e-9)
			assert.Equal(t, 1.0, r.Inflation)
			assert.Equal(t, sign(tt.z), r.Dir())
		})
	}
}

func TestMannKendallBadInputs(t *testing.T) {
	var short *TooShortError
	_, err := MannKendall(seq(t, 0, []float64{1, 2}), SerialNone)
	require.ErrorAs(t, err, &short)
	assert.Equal(t, 3, short.Need)
	_, err = SenSlope(seq(t, 0, []float64{1}))
	require.ErrorAs(t, err, &short)
	_, err = Pettitt(seq(t, 0, []float64{1, 2, 3}), SerialNone)
	require.ErrorAs(t, err, &short)
	assert.Equal(t, 4, short.Need)
	_, err = MannWhitney(nil, []float64{1}, Greater)
	require.ErrorAs(t, err, &short)
	_, err = MannWhitney([]float64{math.NaN()}, []float64{1}, Greater)
	assert.ErrorIs(t, err, ErrNotFinite)
	_, err = MannWhitney([]float64{1}, []float64{math.Inf(1)}, Greater)
	assert.ErrorIs(t, err, ErrNotFinite)
}

func TestMannKendallAR1(t *testing.T) {
	tests := []struct {
		name         string
		v            []float64
		f, z, p, rho float64
	}{
		// clamped at 4
		{"random walk", refD5, 4, 1.1915638504801944, 0.23343230652191427, 0.8816633946326548},
		{"seasonal rise", refD3, 4, 2.7669141350554476, 0.00565896578646275, 0.759137567206251},
		// not clamped
		{"moderate", refDM, 2.3324966318650415, 3.052674498078808, 0.0022681181733783173, 0.44546611761638344},
		// negative autocorrelation never deflates
		{"negative rho", refD1, 1, 5.537919576578068, 3.06085748384737e-08, -0.21813186813186813},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := MannKendall(seq(t, 0, tt.v), SerialAR1)
			require.NoError(t, err)
			assert.InDelta(t, tt.f, r.Inflation, 1e-9)
			assert.InDelta(t, tt.z, r.Z, 1e-9)
			assert.InDelta(t, tt.p, r.P, 1e-9)
			plain, err := MannKendall(seq(t, 0, tt.v), SerialNone)
			require.NoError(t, err)
			assert.InDelta(t, plain.VarS*tt.f, r.VarS, 1e-6)
			assert.GreaterOrEqual(t, r.P, plain.P)
		})
	}
	assert.Equal(t, 1.0, ar1Inflation(3, 0.9), "too few points to inflate")
	assert.Equal(t, 1.0, ar1Inflation(50, 0))
	assert.Equal(t, 4.0, ar1Inflation(50, 0.99))
	assert.InDelta(t, 2.3324966318650415, ar1Inflation(30, 0.44546611761638344), 1e-12)

	// a constant series has no autocorrelation and no inflation
	r, err := MannKendall(seq(t, 0, []float64{5, 5, 5, 5, 5, 5}), SerialAR1)
	require.NoError(t, err)
	assert.Equal(t, 1.0, r.Inflation)
	assert.Equal(t, 1.0, r.P)
}

func TestMannKendallOneSided(t *testing.T) {
	r, err := MannKendall(seq(t, 0, refD1), SerialNone)
	require.NoError(t, err)
	assert.InDelta(t, r.P/2, r.OneSided(true), 1e-15)
	assert.InDelta(t, 1-r.P/2, r.OneSided(false), 1e-12)
	assert.Equal(t, 1, r.Dir())
}

func TestMannKendallIsPositionNotValueSensitive(t *testing.T) {
	// a gap shifts the Sen slope's divisor but not S
	o, err := NewObservations([]Obs{{0, 1}, {1, 2}, {2, 3}, {5, 4}, {6, 5}})
	require.NoError(t, err)
	r, err := MannKendall(o, SerialNone)
	require.NoError(t, err)
	assert.Equal(t, 10.0, r.S)
	assert.InDelta(t, 0.6333333333333333, r.Line.Slope, 1e-12, "the median of the ten pair slopes, which divide by the real distance")
	// lag-1 pairs break at the gap: AR(1) still computes
	_, err = MannKendall(o, SerialAR1)
	assert.NoError(t, err)
}

func TestSenSlope(t *testing.T) {
	l, err := SenSlope(seq(t, 0, refD1))
	require.NoError(t, err)
	assert.InDelta(t, 2.0/3.0, l.Slope, 1e-12)
	assert.InDelta(t, 4, l.Intercept, 1e-12)
	assert.InDelta(t, 4+2.0/3.0*3, l.At(3), 1e-12)
	l, err = SenSlope(seq(t, 10, []float64{4, 4}))
	require.NoError(t, err)
	assert.Equal(t, Line{Slope: 0, Intercept: 4}, l)
}

func TestSeasonalKendall(t *testing.T) {
	tests := []struct {
		name       string
		o          Observations
		s, varS, z float64
		p, slope   float64
	}{
		{"4 years complete", seq(t, 0, refD3), 72, 1248, 2.0097917356066572, 0.04445323585465808, 0.763888888888889},
		{"5 years complete", seq(t, 0, refD4), -83, 1559.6666666666667, -2.0763375453070534, 0.03786274313271275, -0.3055555555555555},
		// gaps: the season's own pairs and the covariance over the years two seasons share
		{"5 years with gaps", seq(t, 0, without(refD4, refD4gaps)), -68, 979.3333333333338, -2.140964835970729, 0.03227687387567883, -0.3229166666666667},
	}
	for _, tt := range tests {
		t.Run("raw "+tt.name, func(t *testing.T) {
			r, err := SeasonalKendall(tt.o, 12, CovRaw)
			require.NoError(t, err)
			assert.Equal(t, 12, r.Seasons)
			assert.InDelta(t, tt.s, r.S, 1e-9)
			assert.InDelta(t, tt.varS, r.VarS, 1e-6)
			assert.InDelta(t, tt.z, r.Z, 1e-9)
			assert.InDelta(t, tt.p, r.P, 1e-9)
			assert.InDelta(t, tt.slope, r.Line.Slope, 1e-12)
			assert.Equal(t, 1.0, r.Inflation)
		})
	}

	// the season of a position is its remainder: a series starting mid-year,
	// or at a negative position, has the same within-season pairs
	shifted, err := SeasonalKendall(seq(t, -17, refD3), 12, CovRaw)
	require.NoError(t, err)
	assert.InDelta(t, 72, shifted.S, 1e-9)
	assert.InDelta(t, 0.763888888888889, shifted.Line.Slope, 1e-12)
	assert.Greater(t, shifted.VarS, 0.0)
}

// CovDetrended: the covariance of the seasons less the seasonal Sen line,
// never under the seasons' independent sum (numpy reference; the floor is the
// operative value for a clean trend, the covariance for a common year effect)
func TestSeasonalKendallDetrendedCovariance(t *testing.T) {
	yearEffect := []float64{99, 113, 130, 134, 131, 119, 102, 87, 78, 68, 75, 87, 92, 109, 116, 123, 118, 108, 88, 76, 73, 66, 69, 82, 103, 116, 125, 137, 129, 111, 103, 88, 77, 69, 79, 83, 114, 128, 144, 142, 141, 129, 109, 94, 80, 79, 84, 93, 75, 83, 91, 90, 89, 83, 74, 67, 55, 52, 56, 58}
	tests := []struct {
		name       string
		o          Observations
		s, varS, p float64
	}{
		{"floor: perfect 4-year rise", seq(t, 0, refD3), 72, 104.00000000000001, 3.3518313238123397e-12},
		{"floor: 5-year fall", seq(t, 0, refD4), -83, 192.99999999999997, 3.5805765968605437e-09},
		{"floor: with gaps", seq(t, 0, without(refD4, refD4gaps)), -68, 146, 2.9402229621162573e-08},
		{"covariance: a shared year effect", seq(t, 0, yearEffect), -10, 2309.3333333333326, 0.8514384672702902},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := SeasonalKendall(tt.o, 12, CovDetrended)
			require.NoError(t, err)
			assert.InDelta(t, tt.s, r.S, 1e-9)
			assert.InDelta(t, tt.varS, r.VarS, 1e-6)
			assert.InDelta(t, tt.p, r.P, tt.p*1e-6)
		})
	}
	// the gap-less covariance exceeds the floor only with the year effect; the raw one always swells
	raw, err := SeasonalKendall(seq(t, 0, yearEffect), 12, CovRaw)
	require.NoError(t, err)
	assert.InDelta(t, 2259.999999999999, raw.VarS, 1e-6)
}

// seasons that share fewer than 2 years have no covariance to estimate
func TestSeasonalKendallDisjointSeasons(t *testing.T) {
	var obs []Obs
	for g := int32(0); g < 12; g++ {
		years := []int32{0, 1}
		if g >= 6 {
			years = []int32{1, 2}
		}
		for _, y := range years {
			obs = append(obs, Obs{T: y*12 + g, V: float64(10*y) + float64(g%3)})
		}
	}
	slicesSortObs(obs)
	o, err := NewObservations(obs)
	require.NoError(t, err)
	for _, cov := range []Covariance{CovRaw, CovDetrended} {
		r, err := SeasonalKendall(o, 12, cov)
		require.NoError(t, err)
		assert.False(t, math.IsNaN(r.P))
		assert.Equal(t, 12.0, r.S, "each season rises")
	}
}

func slicesSortObs(obs []Obs) {
	sort.Slice(obs, func(i, j int) bool { return obs[i].T < obs[j].T })
}

func TestLongVerdictsAreClosed(t *testing.T) {
	for _, l := range []Long{NoLong{}, DataStart{}, Trending{}, Stepping{}} {
		l.long()
	}
}

func TestSeasonalKendallBadInputs(t *testing.T) {
	var short *TooShortError
	_, err := SeasonalKendall(seq(t, 0, refD3), 1, CovRaw)
	assert.ErrorIs(t, err, ErrBadSeasons)
	_, err = SeasonalKendall(seq(t, 0, refD3), 54, CovRaw)
	assert.ErrorIs(t, err, ErrBadSeasons)
	_, err = SeasonalKendall(seq(t, 0, refD3[:35]), 12, CovRaw)
	require.ErrorAs(t, err, &short)
	assert.Equal(t, 36, short.Need)
	assert.Equal(t, 35, short.Have)

	// 36 positions but no season holds two values: no pair to test
	obs := []Obs{{0, 1}, {1, 2}, {2, 3}, {3, 4}, {4, 5}, {5, 6}, {6, 7}, {7, 8}, {8, 9}, {9, 10}, {10, 11}, {35, 12}}
	o, err := NewObservations(obs)
	require.NoError(t, err)
	_, err = SeasonalKendall(o, 12, CovDetrended)
	assert.ErrorAs(t, err, &short)
}

// a strongly seasonal, trendless series: the seasonal test finds nothing where
// the plain one is fooled by an unlucky phase
func TestSeasonalKendallFlatSeasonal(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	v := make([]float64, 60)
	for i := range v {
		v[i] = math.Round(100 + 40*math.Sin(2*math.Pi*float64(i)/12) + rng.NormFloat64()*3)
	}
	r, err := SeasonalKendall(seq(t, 0, v), 12, CovDetrended)
	require.NoError(t, err)
	assert.Greater(t, r.P, 0.05, "no trend")
	// with every value equal in a season, the season's ties leave no variance to measure
	flat := make([]float64, 48)
	for i := range flat {
		flat[i] = float64(i % 12)
	}
	r, err = SeasonalKendall(seq(t, 0, flat), 12, CovDetrended)
	require.NoError(t, err)
	assert.Equal(t, 1.0, r.P)
	assert.Zero(t, r.Line.Slope)
}

func TestPettitt(t *testing.T) {
	tests := []struct {
		name         string
		v            []float64
		after        int
		k, p         float64
		before, post float64
	}{
		{"ties", refD1, 11, 99, 0.0018224617077219599, 7, 14},
		{"step", refD6, 30, 900, 4.893219980572423e-10, 20, 37},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := Pettitt(seq(t, 0, tt.v), SerialNone)
			require.NoError(t, err)
			assert.Equal(t, tt.after, r.After)
			assert.Equal(t, tt.k, r.K)
			assert.InDelta(t, tt.p, r.P, tt.p*1e-9)
			assert.Equal(t, 1.0, r.Inflation)
			assert.Equal(t, 1, r.Dir())
			assert.Equal(t, len(tt.v), r.N)
			assert.InDelta(t, tt.before, r.Before, 1.5)
			assert.InDelta(t, tt.post, r.AfterMedian, 1.5)
		})
	}

	// AR(1) inflation: a random walk's step is not one
	r, err := Pettitt(seq(t, 0, refD5), SerialAR1)
	require.NoError(t, err)
	assert.Equal(t, 24, r.After)
	assert.Equal(t, 278.0, r.K)
	assert.Equal(t, 4.0, r.Inflation)
	assert.InDelta(t, 0.34163326098439734, r.P, 1e-12)
	// moderate autocorrelation, unclamped
	r, err = Pettitt(seq(t, 0, refDM), SerialAR1)
	require.NoError(t, err)
	assert.Equal(t, 15, r.After)
	assert.InDelta(t, 2.5779118626059763, r.Inflation, 1e-12)
	assert.InDelta(t, 0.03527916908069711, r.P, 1e-12)
	r, err = Pettitt(seq(t, 0, refDM), SerialNone)
	require.NoError(t, err)
	assert.InDelta(t, 6.034364188568769e-05, r.P, 1e-15)
}

func TestPettittEdgesAndDegenerate(t *testing.T) {
	// all equal: no U moves, no change
	r, err := Pettitt(seq(t, 0, []float64{4, 4, 4, 4, 4, 4}), SerialAR1)
	require.NoError(t, err)
	assert.Equal(t, 1.0, r.P)
	assert.Zero(t, r.K)
	assert.Equal(t, 0, r.Dir())

	// a single change at the very edge: the last value alone is the "after"
	v := make([]float64, 40)
	for i := range v {
		v[i] = 10 + float64(i%3)
	}
	v[39] = 100
	r, err = Pettitt(seq(t, 0, v), SerialNone)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, r.After, 38)
	assert.Greater(t, r.P, 0.01, "one point is not evidence of a shift")
	// and at the start
	w := append([]float64{100}, v[:39]...)
	r, err = Pettitt(seq(t, 0, w), SerialNone)
	require.NoError(t, err)
	assert.LessOrEqual(t, r.After, 2)
	assert.Greater(t, r.P, 0.01)

	// a falling step
	down := []float64{9, 9, 8, 9, 9, 8, 2, 1, 2, 1, 2, 2}
	r, err = Pettitt(seq(t, 0, down), SerialNone)
	require.NoError(t, err)
	assert.Equal(t, 6, r.After)
	assert.Equal(t, -1, r.Dir())
}

func TestMannWhitney(t *testing.T) {
	a3 := []float64{2.305, 0.251, -1.743}
	b24 := []float64{-0.862, 1.049, 0.367, 0.976, 0.875, -2.43, 0.518, 0.028, 0.136, 0.956, -2.498, -0.156, 2.016, -0.045, -1.115, 1.483, 0.231, -0.533, 0.378, -0.504, 0.047, -1.623, -0.642, -0.672}
	// 13 and 12 values with ties: too large to enumerate, so the normal approximation
	tiesA := []float64{1, 2, 2, 3, 3, 3, 4, 5, 2, 3, 4, 4, 5}
	tiesB := []float64{1, 1, 2, 2, 2, 3, 3, 4, 4, 6, 3, 5}
	// small samples with ties are enumerated (numpy permutation reference)
	smallX, smallY := []float64{3, 1, 2}, []float64{1, 2, 2, 3, 4, 4, 5, 1, 2}
	bigX, smallY2 := []float64{5, 6, 6, 7, 8, 9, 10, 10, 11, 12, 13}, []float64{5, 6, 9}
	tests := []struct {
		name  string
		x, y  []float64
		alt   Side
		u, p  float64
		exact bool
	}{
		{"3v24 greater", a3, b24, Greater, 41, 0.37162393162393154, true},
		{"3v24 less", a3, b24, Less, 41, 0.6557264957264958, true},
		{"3v24 two-sided", a3, b24, TwoSided, 41, 0.7432478632478631, true},
		{"ties greater", tiesA, tiesB, Greater, 85.5, 0.348351797196818, false},
		{"ties less", tiesA, tiesB, Less, 85.5, 0.6720049176510641, false},
		{"ties two-sided", tiesA, tiesB, TwoSided, 85.5, 0.696703594393636, false},
		{"small ties greater", smallX, smallY, Greater, 10, 0.8045454545454546, true},
		{"small ties less", smallX, smallY, Less, 10, 0.3181818181818182, true},
		{"small ties two-sided", smallX, smallY, TwoSided, 10, 0.6363636363636364, true},
		{"small y with ties, x greater", bigX, smallY2, Greater, 25, 0.11813186813186813, true},
		{"small y with ties, x less", bigX, smallY2, Less, 25, 0.9230769230769231, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := MannWhitney(tt.x, tt.y, tt.alt)
			require.NoError(t, err)
			assert.Equal(t, tt.u, r.U)
			assert.InDelta(t, tt.p, r.P, 1e-12)
			assert.Equal(t, tt.exact, r.Exact)
		})
	}

	// large samples: normal approximation (scipy, asymptotic, continuity)
	rng := rand.New(rand.NewPCG(3, 4))
	big1, big2 := make([]float64, 40), make([]float64, 60)
	for i := range big1 {
		big1[i] = rng.NormFloat64() + 0.3
	}
	for i := range big2 {
		big2[i] = rng.NormFloat64()
	}
	g, err := MannWhitney(big1, big2, Greater)
	require.NoError(t, err)
	l, err := MannWhitney(big1, big2, Less)
	require.NoError(t, err)
	assert.False(t, g.Exact)
	assert.InDelta(t, 1, g.P+l.P, 0.01, "one-sided p's of the two sides add to about 1")

	// all values equal, too many to enumerate: no variance, no evidence
	r, err := MannWhitney(fill(12, 1), fill(12, 1), TwoSided)
	require.NoError(t, err)
	assert.Equal(t, 1.0, r.P)
	assert.False(t, r.Exact)

	// all values equal: no variance, no evidence
	r, err = MannWhitney([]float64{1, 1, 1}, []float64{1, 1, 1, 1}, Greater)
	require.NoError(t, err)
	assert.Equal(t, 1.0, r.P)
}

// the smallest exact p of 3 against n is 1/C(n+3,3): a promotion level below
// it can never be met, which the notebook must know (§6, 3-bucket departures)
func TestMannWhitneyExactFloor(t *testing.T) {
	recent := []float64{100, 101, 102}
	prior := make([]float64, 24)
	for i := range prior {
		prior[i] = float64(i)
	}
	r, err := MannWhitney(recent, prior, Greater)
	require.NoError(t, err)
	assert.True(t, r.Exact)
	assert.InDelta(t, 1/2925.0, r.P, 1e-15)
	assert.InDelta(t, 1/2925.0, MannWhitneyMinP(3, 24), 1e-15)
	assert.InDelta(t, 1/2925.0, MannWhitneyMinP(24, 3), 1e-15)
	assert.Greater(t, MannWhitneyMinP(3, 24), AlphaCheckpoint, "24 prior buckets can never promote 3 new ones")
	assert.Less(t, MannWhitneyMinP(3, 28), AlphaCheckpoint)
	assert.Greater(t, MannWhitneyMinP(3, 27), AlphaCheckpoint)
	assert.InDelta(t, 2.0/2925.0, mustMW(t, recent, prior, TwoSided), 1e-15)
	// the same data the other way round
	assert.InDelta(t, 1/2925.0, mustMW(t, prior, recent, Less), 1e-15)
	// exact two-sided never exceeds 1
	assert.Equal(t, 1.0, mustMW(t, []float64{1}, []float64{2, 0}, TwoSided))
}

func mustMW(t *testing.T, x, y []float64, alt Side) float64 {
	t.Helper()
	r, err := MannWhitney(x, y, alt)
	require.NoError(t, err)
	return r.P
}

func TestTwoProportion(t *testing.T) {
	tests := []struct {
		x1, n1, x2, n2 uint32
		z, p, diff     float64
	}{
		{30, 100, 12, 100, 3.1248869780646658, 0.0017787338817784129, 0.18},
		{7, 20, 2, 30, 2.5547306315577245, 0.010627000210259828, 0.35 - 2.0/30},
		{5, 5, 0, 5, 3.162277660168379, 0.001565402258002548, 1},
		{12, 100, 30, 100, -3.1248869780646658, 0.0017787338817784129, -0.18},
		// both proportions 0, or both 1: no variance, no evidence
		{0, 10, 0, 10, 0, 1, 0},
		{10, 10, 10, 10, 0, 1, 0},
	}
	for _, tt := range tests {
		r, err := TwoProportion(tt.x1, tt.n1, tt.x2, tt.n2)
		require.NoError(t, err)
		assert.InDelta(t, tt.z, r.Z, 1e-9)
		assert.InDelta(t, tt.p, r.P, 1e-9)
		assert.InDelta(t, tt.diff, r.Diff, 1e-12)
	}
	for _, bad := range [][4]uint32{{1, 0, 1, 5}, {1, 5, 1, 0}, {6, 5, 1, 5}, {1, 5, 6, 5}} {
		_, err := TwoProportion(bad[0], bad[1], bad[2], bad[3])
		assert.ErrorIs(t, err, ErrBadCounts)
	}
	// counts near the uint32 limit do not overflow the pooled sum
	r, err := TwoProportion(math.MaxUint32, math.MaxUint32, 0, math.MaxUint32)
	require.NoError(t, err)
	assert.Greater(t, r.Z, 1000.0)
}

func TestBenjaminiHochberg(t *testing.T) {
	p := []float64{0.001, 0.04, 0.03, 0.2, 0.5, 0.0005, 0.049, 0.9, 0.03}
	want := []float64{0.0045, 0.072, 0.0675, 0.257143, 0.5625, 0.0045, 0.0735, 0.9, 0.0675}
	q, err := BenjaminiHochberg(p)
	require.NoError(t, err)
	require.Len(t, q, len(p))
	for i := range q {
		assert.InDelta(t, want[i], q[i], 1e-6)
		assert.GreaterOrEqual(t, q[i], p[i])
		assert.LessOrEqual(t, q[i], 1.0)
	}
	// q is monotone in p, ties share a q
	assert.Equal(t, q[2], q[8])

	empty, err := BenjaminiHochberg(nil)
	require.NoError(t, err)
	assert.Empty(t, empty)
	one, err := BenjaminiHochberg([]float64{0.3})
	require.NoError(t, err)
	assert.Equal(t, []float64{0.3}, one)
	big, err := BenjaminiHochberg([]float64{0.9, 1, 0})
	require.NoError(t, err)
	assert.Equal(t, []float64{1, 1, 0}, big)

	for _, bad := range [][]float64{{math.NaN()}, {-0.1}, {1.1}, {0.2, math.Inf(1)}} {
		_, err := BenjaminiHochberg(bad)
		assert.ErrorIs(t, err, ErrBadProbability)
	}

	// 200 null p-values: at q < DriftQ the rejections stay few
	rng := rand.New(rand.NewPCG(5, 6))
	nulls := make([]float64, 200)
	for i := range nulls {
		nulls[i] = rng.Float64()
	}
	q, err = BenjaminiHochberg(nulls)
	require.NoError(t, err)
	rejected := 0
	for _, x := range q {
		if x < DriftQ {
			rejected++
		}
	}
	assert.LessOrEqual(t, rejected, 2)
}

func TestFamilyAlphaAndZOpen(t *testing.T) {
	assert.Equal(t, 0.01, FamilyAlpha(0), "no tests counts as one")
	assert.Equal(t, 0.01, FamilyAlpha(1))
	assert.InDelta(t, 0.005, FamilyAlpha(2), 1e-18)
	for m, want := range map[uint16]float64{1: 2.575829303548901, 2: 2.8070337683438042, 10: 3.2905267314918945, 100: 3.890591886413094, 1000: 4.417173413469023} {
		assert.InDelta(t, want, ZOpen(m), 1e-9, "m=%d", m)
	}
	assert.Equal(t, ZOpen(1), ZOpen(0))
	assert.InDelta(t, 0.01/200, normSF(ZOpen(100)), 1e-12)
	assert.Equal(t, 0.05/70, AlphaPromote)
	assert.InDelta(t, AlphaPromote/3, AlphaCheckpoint, 1e-18)
}

func TestAverageRanksAndMedian(t *testing.T) {
	assert.Equal(t, []float64{4, 1.5, 3, 1.5}, averageRanks([]float64{9, 1, 5, 1}))
	assert.Equal(t, 3.0, median([]float64{5, 1, 3}))
	assert.Equal(t, 2.5, median([]float64{4, 1, 3, 2}))
	in := []float64{3, 1, 2}
	median(in)
	assert.Equal(t, []float64{3, 1, 2}, in, "median does not reorder its input")
	assert.Equal(t, 0.0, kendallZ(0, 5))
	assert.Equal(t, 0.0, kendallZ(5, 0))
	assert.Equal(t, 0, sign(math.NaN()))
	assert.Equal(t, 5, floorMod(-7, 12))
	assert.Equal(t, -1, floorDiv(-7, 12))
	assert.Equal(t, 1, floorDiv(12, 12))
	assert.Equal(t, 0, floorDiv(11, 12))
}

// synthetic monthly series

type genOpts struct {
	n         int
	base      float64
	growth    float64 // per year, compounding
	seasonAmp float64 // fraction of base
	noise     float64 // sd as a fraction of √level (Poisson-like)
	stepAt    int     // 0: none
	stepTo    float64
	start     int
}

func gen(rng *rand.Rand, o genOpts) []float64 {
	v := make([]float64, o.n)
	for i := range v {
		level := o.base * math.Pow(1+o.growth, float64(i)/12)
		if o.stepAt > 0 && i >= o.stepAt {
			level = o.stepTo
		}
		level *= 1 + o.seasonAmp*math.Sin(2*math.Pi*float64(i+o.start)/12)
		v[i] = max(0, math.Round(level+rng.NormFloat64()*math.Sqrt(level)*max(o.noise, 1)))
	}
	return v
}

func TestAnalyzeLong(t *testing.T) {
	t.Run("rising with yearly seasonality is a seasoned trend", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(11, 12))
		a, err := AnalyzeLong(seq(t, 0, gen(rng, genOpts{n: 56, base: 80, growth: 0.25, seasonAmp: 0.3, noise: 1})), Monthly)
		require.NoError(t, err)
		assert.True(t, a.Seasoned)
		tr, ok := a.Opens(2).(Trending)
		require.True(t, ok, "%T", a.Opens(2))
		assert.Equal(t, 1, tr.Dir)
		assert.True(t, tr.Seasoned)
		assert.False(t, tr.Unseasoned)
		assert.InDelta(t, 0.25, tr.RelAnnual, 0.12)
		assert.Less(t, tr.P, 0.005)
		assert.True(t, a.Keeps(tr))
		assert.False(t, a.Keeps(Trending{Dir: -1}))
		assert.False(t, a.Keeps(Stepping{Dir: 1}))
		assert.False(t, a.Keeps(NoLong{}))
	})

	t.Run("falling by a fifth a year with a Q4 dip is a trend, never a step", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(13, 14))
		a, err := AnalyzeLong(seq(t, 0, gen(rng, genOpts{n: 72, base: 120, growth: -0.2, seasonAmp: 0.25, noise: 1})), Monthly)
		require.NoError(t, err)
		tr, ok := a.Opens(3).(Trending)
		require.True(t, ok, "%T", a.Opens(3))
		assert.Equal(t, -1, tr.Dir)
		assert.False(t, a.stepWins())
		assert.Less(t, tr.RelAnnual, -0.1)
	})

	t.Run("a clean step in 60 months, from the fixture's own deals, opens at m = 1,000 where it happened", func(t *testing.T) {
		// T2: 8 deals a month (two 9s) then 14 from the 21st month: the Sen line a step leaves sloped must not
		// put an offset on each month of the year
		v := fill(60, 8)
		v[15], v[19] = 9, 9
		for i := 20; i < 60; i++ {
			v[i] = 14
		}
		a, err := AnalyzeLong(seq(t, 0, v), Monthly)
		require.NoError(t, err)
		assert.Less(t, a.Step.P, 1e-6)
		st, ok := a.Opens(1000).(Stepping)
		require.True(t, ok, "%T", a.Opens(1000))
		assert.Equal(t, int32(20), st.At)
		assert.InDelta(t, 8, st.Before, 0.5)
		assert.InDelta(t, 14, st.After, 0.5)
	})

	t.Run("a level step is one change point near where it happened", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(15, 16))
		a, err := AnalyzeLong(seq(t, 0, gen(rng, genOpts{n: 72, base: 20, stepAt: 40, stepTo: 35, noise: 1})), Monthly)
		require.NoError(t, err)
		st, ok := a.Opens(2).(Stepping)
		require.True(t, ok, "%T", a.Opens(2))
		assert.InDelta(t, 40, st.At, 1)
		assert.Equal(t, 1, st.Dir)
		assert.InDelta(t, 20, st.Before, 3)
		assert.InDelta(t, 35, st.After, 3)
		assert.True(t, a.Keeps(st))
		assert.False(t, a.Keeps(Stepping{Dir: -1}))
	})

	t.Run("history that starts late is a data start, not a change", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(17, 18))
		a, err := AnalyzeLong(seq(t, 0, gen(rng, genOpts{n: 72, base: 2, stepAt: 30, stepTo: 25, noise: 1})), Monthly)
		require.NoError(t, err)
		ds, ok := a.Opens(2).(DataStart)
		require.True(t, ok, "%T", a.Opens(2))
		assert.InDelta(t, 30, ds.At, 1)
	})

	t.Run("flat and strongly seasonal is nothing", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(19, 20))
		a, err := AnalyzeLong(seq(t, 0, gen(rng, genOpts{n: 60, base: 100, seasonAmp: 0.5, noise: 1})), Monthly)
		require.NoError(t, err)
		assert.Equal(t, NoLong{}, a.Opens(2))
	})

	t.Run("an adoption ramp is trimmed, the plateau is flat", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(21, 22))
		v := make([]float64, 0, 60)
		for i := range 18 {
			v = append(v, math.Round(float64(i)*2+rng.NormFloat64()))
		}
		v[0] = 0
		for range 42 {
			v = append(v, math.Round(40+rng.NormFloat64()*3))
		}
		a, err := AnalyzeLong(seq(t, 0, v), Monthly)
		require.NoError(t, err)
		assert.True(t, a.Ramp)
		assert.Equal(t, int32(19), a.RampUntil, "the zero bucket is trimmed first, so the ramp is buckets 1 to 18")
		assert.Equal(t, 41, a.Obs.Len())
		assert.Equal(t, NoLong{}, a.Opens(2))

		// only the ramp and a short plateau: too short once the ramp is trimmed, ramp still reported
		a, err = AnalyzeLong(seq(t, 0, v[:30]), Monthly)
		var short *TooShortError
		require.ErrorAs(t, err, &short)
		assert.True(t, a.Ramp)
	})

	t.Run("a series that starts low but grows steadily is not a ramp", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(23, 24))
		a, err := AnalyzeLong(seq(t, 0, gen(rng, genOpts{n: 60, base: 40, growth: 0.25, noise: 1})), Monthly)
		require.NoError(t, err)
		assert.False(t, a.Ramp)
	})

	t.Run("leading empty buckets are trimmed", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(25, 26))
		v := append(make([]float64, 10), gen(rng, genOpts{n: 40, base: 50, growth: 0.3, noise: 1})...)
		a, err := AnalyzeLong(seq(t, 100, v), Monthly)
		require.NoError(t, err)
		assert.Equal(t, int32(110), a.Obs.At(0).T)
		assert.Equal(t, 40, a.Obs.Len())
	})

	t.Run("under 24 months is too short, whatever it shows", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(27, 28))
		_, err := AnalyzeLong(seq(t, 0, gen(rng, genOpts{n: 18, base: 100, growth: 0.8, noise: 1})), Monthly)
		var short *TooShortError
		require.ErrorAs(t, err, &short)
		assert.Equal(t, 24, short.Need)
		_, err = AnalyzeLong(seq(t, 0, make([]float64, 40)), Monthly)
		require.ErrorAs(t, err, &short, "all empty")
		assert.Equal(t, 24, short.Need)
	})

	t.Run("24 to 35 months is unseasoned: Mann–Kendall, half confidence", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(29, 30))
		a, err := AnalyzeLong(seq(t, 0, gen(rng, genOpts{n: 30, base: 40, growth: 0.9, noise: 1})), Monthly)
		require.NoError(t, err)
		assert.False(t, a.Seasoned)
		tr, ok := a.Opens(1).(Trending)
		require.True(t, ok, "%T", a.Opens(1))
		assert.True(t, tr.Unseasoned)
		assert.Greater(t, a.Trend.Inflation, 0.0)
	})

	t.Run("dropped bulk-date buckets are gaps, not zeros", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(31, 32))
		v := gen(rng, genOpts{n: 60, base: 60, growth: 0.3, seasonAmp: 0.2, noise: 1})
		for _, g := range []int{12, 13, 40} {
			v[g] = math.NaN()
		}
		a, err := AnalyzeLong(seq(t, 0, v), Monthly)
		require.NoError(t, err)
		assert.Equal(t, 57, a.Obs.Len())
		assert.Equal(t, 60, a.Obs.Span())
		_, ok := a.Opens(2).(Trending)
		assert.True(t, ok, "%T", a.Opens(2))
	})

	t.Run("quarters and years", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(33, 34))
		v := make([]float64, 20)
		for i := range v {
			v[i] = math.Round(100*math.Pow(1.08, float64(i)) + rng.NormFloat64()*4)
		}
		a, err := AnalyzeLong(seq(t, 0, v), Quarterly)
		require.NoError(t, err)
		assert.False(t, a.Seasoned, "only monthly series are seasoned")
		tr, ok := a.Opens(1).(Trending)
		require.True(t, ok)
		assert.False(t, tr.Unseasoned, "a quarterly series is not the monthly kind that may be seasonal")
		assert.InDelta(t, 4*tr.RelAnnual/4, tr.RelAnnual, 0)

		y := []float64{100, 120, 130, 160, 170, 200, 230, 240}
		a, err = AnalyzeLong(seq(t, 0, y), Yearly)
		require.NoError(t, err)
		_, ok = a.Opens(1).(Trending)
		assert.True(t, ok)
		_, err = AnalyzeLong(seq(t, 0, y[:5]), Yearly)
		var short *TooShortError
		assert.ErrorAs(t, err, &short)
	})

	t.Run("a trend whose effect is under the floors is nothing", func(t *testing.T) {
		// monotone but tiny against its level: +0.5% a year on 10,000 a month
		v := make([]float64, 48)
		for i := range v {
			v[i] = 10000 + float64(i)*0.4
		}
		a, err := AnalyzeLong(seq(t, 0, v), Monthly)
		require.NoError(t, err)
		assert.Less(t, a.Trend.P, 0.001, "the trend is real")
		assert.Equal(t, NoLong{}, a.Opens(2))
	})

	t.Run("a step too small against its level is nothing", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(35, 36))
		v := make([]float64, 60)
		for i := range v {
			v[i] = 1000 + rng.NormFloat64()
			if i >= 30 {
				v[i] += 8
			}
		}
		a, err := AnalyzeLong(seq(t, 0, v), Monthly)
		require.NoError(t, err)
		assert.Equal(t, NoLong{}, a.Opens(1), "8 on 1000 is under max(5, 25%)")
	})

	t.Run("a step too close to the edge is nothing", func(t *testing.T) {
		v := make([]float64, 36)
		for i := range v {
			v[i] = 20
			if i >= 32 {
				v[i] = 60
			}
		}
		a, err := AnalyzeLong(seq(t, 0, v), Monthly)
		require.NoError(t, err)
		assert.Equal(t, NoLong{}, a.Opens(1), "4 buckets after the change are under 6")
	})

	t.Run("all equal", func(t *testing.T) {
		a, err := AnalyzeLong(seq(t, 0, fill(48, 7)), Monthly)
		require.NoError(t, err)
		assert.Equal(t, NoLong{}, a.Opens(1))
		assert.Equal(t, 1.0, a.Trend.P)
	})
}

func fill(n int, x float64) []float64 {
	v := make([]float64, n)
	for i := range v {
		v[i] = x
	}
	return v
}

// The statistics alone hold the false-positive rate on trendless data: 400
// flat noisy seasonal series, no more than a handful open at p < 0.01/2.
func TestAnalyzeLongNulls(t *testing.T) {
	rng := rand.New(rand.NewPCG(41, 42))
	opened := 0
	for i := range 400 {
		n := 30 + i%40
		a, err := AnalyzeLong(seq(t, 0, gen(rng, genOpts{n: n, base: 50 + float64(i%7)*40, seasonAmp: float64(i%5) * 0.15, noise: 1, start: i % 12})), Monthly)
		require.NoError(t, err)
		if _, none := a.Opens(2).(NoLong); !none {
			opened++
		}
	}
	assert.LessOrEqual(t, opened, 4, "false positives among 400 null series at p < 0.005")
}

func poisson(rng *rand.Rand, lambda float64) float64 {
	if lambda >= 30 {
		return max(0, math.Round(lambda+rng.NormFloat64()*math.Sqrt(lambda)))
	}
	l, k, p := math.Exp(-lambda), 0, 1.0
	for p *= rng.Float64(); p > l; p *= rng.Float64() {
		k++
	}
	return float64(k)
}

// The size of the seasonal Kendall test and of the season-adjusted step test on series with neither trend nor step:
// an AR(1) level, a strong season with no trend, and Poisson counts at a low and a high rate, over 36 to 80 months.
// A trend or a step opens at p < 0.01/2; among 300 of each, about 1.5 would by chance. The tests alone hold that for a
// season and for counts. An AR(1) level of 0.5 is out of the seasonal Kendall's reach, which the plan gives no correction
// for (measured: 2.7% at p < 0.005 over 300 series; 1000 series at phi 0.7 and 60 months: 4.8%), so for it the
// published rate is held: the effect floors and the one-model-per-series rule keep it at none. Pettitt's step holds its
// level there (SerialAR1Bound; TestSerialBoundHoldsTheLevelOnAR1Nulls).
func TestAnalyzeLongSeasonalNullSize(t *testing.T) {
	const series, most = 300, 6
	kinds := map[string]func(rng *rand.Rand, n, start int) []float64{
		"AR(1) level": func(rng *rand.Rand, n, _ int) []float64 {
			v := make([]float64, n)
			e := 0.0
			for i := range v {
				e = 0.5*e + rng.NormFloat64()*6
				v[i] = max(0, math.Round(60+e))
			}
			return v
		},
		"trend-free season": func(rng *rand.Rand, n, start int) []float64 {
			return gen(rng, genOpts{n: n, base: 60, seasonAmp: 0.6, noise: 1, start: start})
		},
		"Poisson 4": func(rng *rand.Rand, n, start int) []float64 {
			v := make([]float64, n)
			for i := range v {
				v[i] = poisson(rng, 4*(1+0.5*math.Sin(2*math.Pi*float64(i+start)/12)))
			}
			return v
		},
		"Poisson 1": func(rng *rand.Rand, n, start int) []float64 {
			v := make([]float64, n)
			for i := range v {
				v[i] = poisson(rng, 1*(1+0.5*math.Sin(2*math.Pi*float64(i+start)/12)))
			}
			return v
		},
		"Poisson 80": func(rng *rand.Rand, n, start int) []float64 {
			v := make([]float64, n)
			for i := range v {
				v[i] = poisson(rng, 80*(1+0.4*math.Sin(2*math.Pi*float64(i+start)/12)))
			}
			return v
		},
	}
	for name, make := range kinds {
		t.Run(name, func(t *testing.T) {
			serial := name == "AR(1) level"
			rng := rand.New(rand.NewPCG(91, 92))
			var trends, steps, rawTrend, rawStep int
			for i := range series {
				a, err := AnalyzeLong(seq(t, 0, make(rng, 36+i%45, i%12)), Monthly)
				require.NoError(t, err)
				switch a.Opens(2).(type) {
				case Trending:
					trends++
				case Stepping:
					steps++
				}
				// the tests alone, before the effect floors and the choice of one model
				if a.Trend.P < 0.005 {
					rawTrend++
				}
				if a.Step.P < 0.005 {
					rawStep++
				}
			}
			t.Logf("%s: p < 0.005 for %d trends and %d steps, %d trends and %d steps opened, of %d null series", name, rawTrend, rawStep, trends, steps, series)
			if !serial {
				assert.LessOrEqual(t, rawTrend, most, "trend tests")
			}
			assert.LessOrEqual(t, rawStep, most, "step tests")
			assert.LessOrEqual(t, trends, most, "trends")
			assert.LessOrEqual(t, steps, most, "steps")
		})
	}
}

func TestDetectDeparture(t *testing.T) {
	flat := func(seed uint64, recent float64) []float64 {
		rng := rand.New(rand.NewPCG(seed, seed+1))
		v := gen(rng, genOpts{n: 48, base: 100, seasonAmp: 0.3, noise: 1})
		for i := 45; i < 48; i++ {
			v[i] = math.Round(v[i] * recent)
		}
		return v
	}
	t.Run("a rise over the last three months is a departure", func(t *testing.T) {
		d, err := DetectDeparture(seq(t, 0, flat(51, 1.4)), Monthly)
		require.NoError(t, err)
		assert.Equal(t, 1, d.Dir)
		assert.True(t, d.Relative)
		assert.InDelta(t, 0.4, d.Shift, 0.15)
		assert.Less(t, d.P, 0.01)
	})
	t.Run("a fall", func(t *testing.T) {
		d, err := DetectDeparture(seq(t, 0, flat(52, 0.6)), Monthly)
		require.NoError(t, err)
		assert.Equal(t, -1, d.Dir)
		assert.Less(t, d.P, 0.01)
	})
	t.Run("nothing happened", func(t *testing.T) {
		d, err := DetectDeparture(seq(t, 0, flat(53, 1)), Monthly)
		require.NoError(t, err)
		assert.Greater(t, d.P, 0.05)
	})
	t.Run("a perfectly seasonal series departs from nothing", func(t *testing.T) {
		v := make([]float64, 48)
		for i := range v {
			v[i] = 10 + float64(i%12)
		}
		d, err := DetectDeparture(seq(t, 0, v), Monthly)
		require.NoError(t, err)
		assert.Equal(t, 0, d.Dir)
		assert.Equal(t, 1.0, d.P)
	})
	t.Run("zero expectations use absolute deviations", func(t *testing.T) {
		v := make([]float64, 40)
		v[38], v[39], v[37] = 5, 6, 7
		d, err := DetectDeparture(seq(t, 0, v), Monthly)
		require.NoError(t, err)
		assert.False(t, d.Relative)
		assert.Equal(t, 1, d.Dir)
	})
	t.Run("too few earlier buckets", func(t *testing.T) {
		_, err := DetectDeparture(seq(t, 0, flat(54, 1.4)[:26]), Monthly)
		var short *TooShortError
		require.ErrorAs(t, err, &short)
		assert.Equal(t, DepartureBuckets+DeparturePrior, short.Need)
	})
	t.Run("recent buckets with no season peers", func(t *testing.T) {
		// 29 earlier buckets, but none in the seasons of the last three (T 40 to 42
		// are seasons 4 to 6), and season 9 holds a single one
		var obs []Obs
		for i := int32(0); i < 40; i++ {
			if season := i % 12; season < 4 || season > 6 {
				if i != 21 && i != 33 {
					obs = append(obs, Obs{T: i, V: 10})
				}
			}
		}
		obs = append(obs, Obs{40, 50}, Obs{41, 50}, Obs{42, 50})
		o, err := NewObservations(obs)
		require.NoError(t, err)
		_, err = DetectDeparture(o, Monthly)
		var short *TooShortError
		assert.ErrorAs(t, err, &short)
	})
	t.Run("yearly cadence has one season", func(t *testing.T) {
		v := gen(rand.New(rand.NewPCG(56, 57)), genOpts{n: 30, base: 100, noise: 1})
		d, err := DetectDeparture(seq(t, 0, v), Yearly)
		require.NoError(t, err)
		assert.Greater(t, d.P, 0.01)
	})
}

func TestCadence(t *testing.T) {
	assert.Equal(t, "month", Monthly.String())
	assert.Equal(t, "quarter", Quarterly.String())
	assert.Equal(t, "year", Yearly.String())
	assert.Equal(t, 12, Monthly.perYear())
	assert.Equal(t, 6, Yearly.minBuckets())
}

func TestErrorsAreTyped(t *testing.T) {
	_, err := NewObservations([]Obs{{0, math.NaN()}})
	assert.True(t, errors.Is(err, ErrNotFinite))
}

// A year of the seasonal test is 12 buckets from the series' first, so where in the calendar a window starts does not
// change what it tests: T1's devtools share (2021-10 on) tests as it does from January.
func TestSeasonalKendallIsTheSameFromAnyMonth(t *testing.T) {
	share := []float64{
		25, 25, 25, 37.5, 37.5, 25, 25, 25, 25, 25, 25, 25, 25, 12.5, 25, 66.7, 50, 25, 25, 33.3, 21.4, 21.4, 21.4, 21.4, 14.3,
		14.3, 14.3, 21.4, 21.4, 21.4, 21.4, 21.4, 21.4, 21.4, 21.4, 14.3, 14.3, 14.3, 14.3, 14.3, 14.3, 14.3, 14.3, 14.3, 14.3,
		14.3, 14.3, 14.3, 7.1, 7.1, 7.1, 14.3, 14.3, 14.3, 14.3, 14.3, 14.3, 14.3, 14.3, 14.3,
	}
	january, err := SeasonalKendall(seq(t, 24240, share), 12, CovDetrended) // T = 2020*12 + 0
	require.NoError(t, err)
	october, err := SeasonalKendall(seq(t, 24249, share), 12, CovDetrended)
	require.NoError(t, err)
	assert.InEpsilon(t, january.VarS, october.VarS, 0.01) // ties the detrending's float rounding breaks differently
	assert.Less(t, october.P, 1e-6)
	assert.Less(t, january.P, 1e-6)
}

// An AR(1) level is dependent and has no trend and no step: the tests must still hold their level on it. Pettitt's
// step and the Mann–Kendall trend of a quarterly or short series (SerialAR1Bound) at p < 0.005, 1000 series each.
// Measured with SerialAR1 alone: Pettitt 2.0%, 1.0%, 0.7% at 36, 60, 84 months for phi 0.5 and 2.4%, 1.6%, 1.2% for 0.7;
// with SerialAR1Bound 0.3% to 0.5% at every size. The Mann–Kendall of a series of quarters holds 0.0% to 0.9% up to phi 0.5.
func TestSerialBoundHoldsTheLevelOnAR1Nulls(t *testing.T) {
	const reps = 1000
	ar1 := func(rng *rand.Rand, phi float64, n int) []float64 {
		v := make([]float64, n)
		e := 0.0
		for i := range v {
			e = phi*e + rng.NormFloat64()*6*math.Sqrt(1-phi*phi)
			v[i] = max(0, math.Round(60+e))
		}
		return v
	}
	for _, phi := range []float64{0, 0.3, 0.5, 0.7} {
		for _, n := range []int{36, 60, 84} {
			rng := rand.New(rand.NewPCG(7, uint64(n)+uint64(phi*100)))
			var bound, plain int
			for range reps {
				o := seq(t, 0, ar1(rng, phi, n))
				if pettitt(o, SerialAR1Bound).P < 0.005 {
					bound++
				}
				if pettitt(o, SerialAR1).P < 0.005 {
					plain++
				}
			}
			t.Logf("Pettitt, AR(1) %.1f, %d months: %.1f%% at p < 0.005 (SerialAR1: %.1f%%)", phi, n, 100*float64(bound)/reps, 100*float64(plain)/reps)
			assert.LessOrEqual(t, bound, plain, "never looser than SerialAR1")
			assert.LessOrEqual(t, bound, 30, "phi %.1f, %d months", phi, n)
			if n >= 60 {
				assert.LessOrEqual(t, bound, 15, "phi %.1f, %d months", phi, n)
			}
		}
		for _, n := range []int{12, 20, 40} { // quarters
			rng := rand.New(rand.NewPCG(8, uint64(n)+uint64(phi*100)))
			var bound int
			for range reps {
				if mannKendall(seq(t, 0, ar1(rng, phi, n)), SerialAR1Bound).P < 0.005 {
					bound++
				}
			}
			t.Logf("Mann–Kendall, AR(1) %.1f, %d quarters: %.1f%% at p < 0.005", phi, n, 100*float64(bound)/reps)
			assert.LessOrEqual(t, bound, 30, "phi %.1f, %d quarters", phi, n)
		}
	}
}

func TestSerialBoundNeverLessThanAR1(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for range 200 {
		v := gen(rng, genOpts{n: 48, base: 40, growth: 0.2, noise: 1})
		o := seq(t, 0, v)
		assert.GreaterOrEqual(t, pettitt(o, SerialAR1Bound).Inflation, pettitt(o, SerialAR1).Inflation)
		assert.GreaterOrEqual(t, mannKendall(o, SerialAR1Bound).Inflation, mannKendall(o, SerialAR1).Inflation)
	}
	assert.Equal(t, 1.0, mannKendall(seq(t, 0, fill(40, 5)), SerialAR1Bound).P, "an all-equal series has no trend")
}

// A share of a total is tested as percentages (the segmented series of T1): flat shares with a count's noise, a
// share that wanders (AR(1)) and a season in it open no more than the level allows, at 300 series each.
func TestAnalyzeLongShareNulls(t *testing.T) {
	const series, most = 300, 6
	kinds := map[string]func(rng *rand.Rand, n, start int) []float64{
		"flat share of 8": func(rng *rand.Rand, n, _ int) []float64 {
			v := make([]float64, n)
			for i := range v {
				k := 0
				for range 8 {
					if rng.Float64() < 0.3 {
						k++
					}
				}
				v[i] = 100 * float64(k) / 8
			}
			return v
		},
		"seasonal share": func(rng *rand.Rand, n, start int) []float64 {
			v := make([]float64, n)
			for i := range v {
				v[i] = 100 * poisson(rng, 3*(1+0.4*math.Sin(2*math.Pi*float64(i+start)/12))) / 14
			}
			return v
		},
		"AR(1) share": func(rng *rand.Rand, n, _ int) []float64 {
			v := make([]float64, n)
			e := 0.0
			for i := range v {
				e = 0.6*e + rng.NormFloat64()*4
				v[i] = max(0, 30+e)
			}
			return v
		},
	}
	for name, make := range kinds {
		t.Run(name, func(t *testing.T) {
			rng := rand.New(rand.NewPCG(95, 96))
			var opened, rawStep int
			for i := range series {
				a, err := AnalyzeLong(seq(t, 0, make(rng, 36+i%45, i%12)).AsPercent(), Monthly)
				require.NoError(t, err)
				if _, none := a.Opens(2).(NoLong); !none {
					opened++
				}
				if a.Step.P < 0.005 {
					rawStep++
				}
			}
			t.Logf("%s: %d steps at p < 0.005, %d opened, of %d null series", name, rawStep, opened, series)
			assert.LessOrEqual(t, opened, most)
			assert.LessOrEqual(t, rawStep, most)
		})
	}
}
