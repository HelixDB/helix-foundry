package findings

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func pointsOf(vs []float64) []Point {
	out := make([]Point, len(vs))
	for i, v := range vs {
		out[i] = Point{Day: today.Add(i - len(vs)), N: 1, Mean: v}
	}
	return out
}

func TestPersistence(t *testing.T) {
	var walkRho, flatRho []float64
	for _, s := range loadGolden(t, "null/percent.json").Series {
		rho := Persistence(pointsOf(s.Values[:45]))
		if s.Name[5:9] == "walk" {
			walkRho = append(walkRho, rho)
		} else {
			flatRho = append(flatRho, rho)
		}
	}
	mean := func(x []float64) float64 {
		var s float64
		for _, v := range x {
			s += v
		}
		return s / float64(len(x))
	}
	require.Greater(t, mean(walkRho), 0.35, "a random walk's level wanders")
	require.Less(t, mean(flatRho), 0.0, "a flat series' noise is its own")

	// the planted drifts are not persistence
	require.Less(t, Persistence(pointsOf(loadGolden(t, "acme-p15.json").Series[0].Values[:43])), 0.1)
	require.Less(t, Persistence(pointsOf(loadGolden(t, "vc-e1.json").Series[0].Values[:43])), 0.1)

	require.Zero(t, Persistence(pointsOf(make([]float64, persistMinPoints-1))), "too few points")
	require.Zero(t, Persistence(nil))
	long := make([]float64, 200)
	for i := range long {
		long[i] = float64(i % 5)
	}
	require.Equal(t, Persistence(pointsOf(long[110:])), Persistence(pointsOf(long)), "the newest ninety")
	days := make([]Point, 12)
	for i := range days {
		days[i] = Point{Day: 5, N: 1, Mean: float64(i)}
	}
	require.Zero(t, Persistence(days), "days that do not increase")
}

func TestPersistenceInflatesTheLooks(t *testing.T) {
	alt := make([]float64, 45)
	for i := range alt {
		alt[i] = 0.1 + 0.001*float64(i%2)
	}
	flat := pointsOf(alt)
	walk := pointsOf(loadGolden(t, "null/percent.json").Series[176].Values[:45])
	require.Equal(t, 1e-4, shiftP(1e-4, 14, flat), "an independent series keeps the p it has")
	require.Greater(t, shiftP(1e-4, 14, walk), 1e-3, "a persistent one has fewer points than it seems")
	require.Greater(t, inflationFor(walk, 14, 1), 2.0)
	require.Equal(t, 3.5, inflationFor(flat, 14, 3.5), "the window's own factor stands when it is larger")

	// a clean ramp is as significant as ever; the same trend on a random walk is not
	ramp := make([]Obs, 14)
	for i := range ramp {
		ramp[i] = Obs{T: int32(i), V: 0.1 + 0.002*float64(i) + 0.0005*float64(1-2*(i%2))}
	}
	o, err := NewObservations(ramp)
	require.NoError(t, err)
	p, slope, err := trendLook(o, true, flat)
	require.NoError(t, err)
	require.Less(t, p, 1e-4)
	require.Equal(t, 1, slope)
	pw, _, _ := trendLook(o, true, walk)
	require.Greater(t, pw, p)
	pd, _, _ := trendLook(o, false, flat)
	require.Greater(t, pd, 0.5, "the other direction")
	_, _, err = trendLook(Observations{}, true, flat)
	require.Error(t, err)
	require.Equal(t, 14, len(obsPoints(o)))
}
