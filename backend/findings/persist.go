package findings

import "math"

// The out-of-sample looks of a notebook test the points after registration, a handful (14, 28, 56). A
// lag-1 autocorrelation read off that window alone is biased towards zero (a window of 14 gives -0.25 on
// a random walk that is 0.9 correlated over its whole record), so a persistent series, whose effective
// sample is far smaller than its point count, passes a test that assumes independence. The dependence is
// therefore read off the stored series, which every look has, and the larger of the two inflates the
// variance (Yue and Wang's factor, as everywhere else).

// persistWindow is how many of the newest stored points the dependence is read from.
const persistWindow = 90

// persistMinPoints is the fewest points whose dependence is read (two segments of at least six).
const persistMinPoints = 12

// Persistence is the lag-1 autocorrelation left in a series once one line per segment, with a single
// break, is taken out: the break that leaves the least squared residual. A flat series, a steady ramp or
// flat-then-ramp leaves none (its noise is its own); a random walk leaves a lot at any break, because its
// level wanders. Zero for too few points.
func Persistence(pts []Point) float64 {
	if len(pts) > persistWindow {
		pts = pts[len(pts)-persistWindow:]
	}
	n := len(pts)
	if n < persistMinPoints {
		return 0
	}
	obs := make([]Obs, n)
	for i, p := range pts {
		obs[i] = Obs{T: int32(p.Day), V: p.Mean}
	}
	whole, err := NewObservations(obs)
	if err != nil {
		return 0
	}
	side := func(from, to int) ([]float64, float64) {
		o := Observations{obs: obs[from:to]}
		line := senLine(o, median(pairSlopes(o, 0)))
		res := make([]float64, to-from)
		var rss float64
		for i, x := range obs[from:to] {
			res[i] = x.V - line.At(x.T)
			rss += res[i] * res[i]
		}
		return res, rss
	}
	best, bestRSS := []float64(nil), math.Inf(1)
	for b := persistMinPoints / 2; b <= n-persistMinPoints/2; b++ {
		left, l := side(0, b)
		right, r := side(b, n)
		if l+r < bestRSS {
			bestRSS, best = l+r, append(left, right...)
		}
	}
	return lag1(whole, best)
}

// inflationFor is the variance factor of a test over k new points of a series whose stored points are pts:
// the larger of the window's own factor and the series' persistence's.
func inflationFor(pts []Point, k int, own float64) float64 {
	return math.Max(own, ar1Inflation(k, Persistence(pts)))
}

// trendLook is a one-sided Mann–Kendall of the new points with its variance inflated for the series'
// persistence: the p in the given direction and the sign of its Sen slope.
func trendLook(oa Observations, up bool, pts []Point) (p float64, slope int, err error) {
	r, err := MannKendall(oa, SerialAR1)
	if err != nil {
		return 0, 0, err
	}
	z := kendallZ(r.S, r.VarS/r.Inflation*inflationFor(pts, oa.Len(), r.Inflation))
	if !up {
		z = -z
	}
	return normSF(z), sign(r.Line.Slope), nil
}

// shiftP is the one-sided p of a Mann–Whitney of k new points against earlier ones, corrected for the
// series' persistence: the z the independent test gives, over the root of the inflation.
func shiftP(p float64, k int, pts []Point) float64 {
	infl := ar1Inflation(k, Persistence(pts))
	if infl <= 1 {
		return p
	}
	z := math.Sqrt2 * math.Erfcinv(2*p)
	return normSF(z / math.Sqrt(infl))
}

// obsPoints are observations as history points (a day each), for reading a series' persistence.
func obsPoints(o Observations) []Point {
	out := make([]Point, o.Len())
	for i := range out {
		x := o.At(i)
		out[i] = Point{Day: Day(x.T), N: 1, Mean: x.V}
	}
	return out
}
