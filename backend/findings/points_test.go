package findings

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mustHistory(t testing.TB, points ...Point) History {
	t.Helper()
	h, err := NewHistory(points)
	require.NoError(t, err)
	return h
}

func TestPointsLayout(t *testing.T) {
	h := mustHistory(t, Point{Day: 20000, N: 2, Mean: 0.25}, Point{Day: 20001, N: 1, Mean: -3})
	b := h.Encode()
	require.Len(t, b, 33)
	assert.Equal(t, byte(PointsVersion), b[0])
	assert.Equal(t, uint32(20000), binary.LittleEndian.Uint32(b[1:]))
	assert.Equal(t, uint32(2), binary.LittleEndian.Uint32(b[5:]))
	assert.Equal(t, 0.25, math.Float64frombits(binary.LittleEndian.Uint64(b[9:])))
	assert.Equal(t, 1, len(b)%PointBytes, "LENGTH(points) % 16 = 1")
	assert.Equal(t, 4449, MaxPointsBytes)

	// an empty history is the version byte alone
	assert.Equal(t, []byte{PointsVersion}, History{}.Encode())
	e, err := Decode([]byte{PointsVersion})
	require.NoError(t, err)
	assert.Zero(t, e.Len())
	_, ok := e.Last()
	assert.False(t, ok)
}

func TestPointsRoundTrip(t *testing.T) {
	cases := map[string][]Point{
		"one":      {{Day: 0, N: 1, Mean: 0}},
		"negative": {{Day: -400, N: 7, Mean: -1.5}, {Day: -3, N: 1, Mean: 1e300}, {Day: 5, N: math.MaxUint32, Mean: math.SmallestNonzeroFloat64}},
		"neg zero": {{Day: 1, N: 1, Mean: math.Copysign(0, -1)}},
		"max days": {{Day: math.MinInt32, N: 1, Mean: 1}, {Day: math.MaxInt32, N: 1, Mean: 2}},
	}
	for name, pts := range cases {
		t.Run(name, func(t *testing.T) {
			h := mustHistory(t, pts...)
			got, err := Decode(h.Encode())
			require.NoError(t, err)
			assert.True(t, SamePoints(pts, got.Points()), "bit for bit")
			assert.Equal(t, h.Encode(), got.Encode())
		})
	}

	// a full history packs into the column
	pts := make([]Point, MaxPoints)
	for i := range pts {
		pts[i] = Point{Day: Day(20000 + i), N: 1, Mean: float64(i)}
	}
	b := mustHistory(t, pts...).Encode()
	assert.Len(t, b, MaxPointsBytes)
	_, err := Decode(b)
	assert.NoError(t, err)
}

func TestDecodeRefusesCorruption(t *testing.T) {
	good := mustHistory(t, Point{Day: 10, N: 1, Mean: 1}, Point{Day: 11, N: 3, Mean: 2}).Encode()
	mut := func(f func(b []byte) []byte) []byte { return f(append([]byte(nil), good...)) }
	nan := math.Float64bits(math.NaN())
	tests := []struct {
		name string
		b    []byte
		want error
	}{
		{"nil", nil, ErrPointsLength},
		{"truncated by a byte", good[:len(good)-1], ErrPointsLength},
		{"one extra byte", append(append([]byte(nil), good...), 0), ErrPointsLength},
		{"only half a point", good[:9], ErrPointsLength},
		{"version 0", mut(func(b []byte) []byte { b[0] = 0; return b }), ErrPointsVersion},
		{"version 2", mut(func(b []byte) []byte { b[0] = 2; return b }), ErrPointsVersion},
		{"days equal", mut(func(b []byte) []byte { binary.LittleEndian.PutUint32(b[17:], 10); return b }), ErrPointsOrder},
		{"days fall", mut(func(b []byte) []byte { binary.LittleEndian.PutUint32(b[17:], 3); return b }), ErrPointsOrder},
		{"no records", mut(func(b []byte) []byte { binary.LittleEndian.PutUint32(b[5:], 0); return b }), ErrPointsValue},
		{"NaN mean", mut(func(b []byte) []byte { binary.LittleEndian.PutUint64(b[9:], nan); return b }), ErrPointsValue},
		{"infinite mean", mut(func(b []byte) []byte {
			binary.LittleEndian.PutUint64(b[25:], math.Float64bits(math.Inf(-1)))
			return b
		}), ErrPointsValue},
		{"279 points", append([]byte{PointsVersion}, make([]byte, (MaxPoints+1)*PointBytes)...), ErrPointsTooMany},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Decode(tt.b)
			assert.ErrorIs(t, err, tt.want)
		})
	}
}

func TestNewHistoryRefusesWhatDecodeRefuses(t *testing.T) {
	_, err := NewHistory([]Point{{Day: 2, N: 1, Mean: 1}, {Day: 1, N: 1, Mean: 1}})
	assert.ErrorIs(t, err, ErrPointsOrder)
	_, err = NewHistory([]Point{{Day: 1, N: 0, Mean: 1}})
	assert.ErrorIs(t, err, ErrPointsValue)
	_, err = NewHistory([]Point{{Day: 1, N: 1, Mean: math.NaN()}})
	assert.ErrorIs(t, err, ErrPointsValue)
	_, err = NewHistory(make([]Point, MaxPoints+1))
	assert.ErrorIs(t, err, ErrPointsTooMany)

	in := []Point{{Day: 1, N: 1, Mean: 1}}
	h, err := NewHistory(in)
	require.NoError(t, err)
	in[0].Mean = 99
	assert.Equal(t, 1.0, h.Points()[0].Mean, "NewHistory copies")
	h.Points()[0].Mean = 99
	assert.Equal(t, 1.0, h.Points()[0].Mean, "Points copies")
}

func FuzzDecode(f *testing.F) {
	f.Add([]byte{PointsVersion})
	f.Add(mustHistory(f, Point{Day: 1, N: 1, Mean: 0.5}, Point{Day: 9, N: 4, Mean: -2}).Encode())
	f.Add([]byte{})
	f.Add([]byte{1, 2, 3})
	f.Fuzz(func(t *testing.T, b []byte) {
		h, err := Decode(b)
		if err != nil {
			return
		}
		assert.Equal(t, b, h.Encode(), "an accepted encoding is the canonical one")
		assert.LessOrEqual(t, len(b), MaxPointsBytes)
		prev := Point{Day: math.MinInt32}
		for i, p := range h.Points() {
			assert.NotZero(t, p.N)
			assert.False(t, math.IsNaN(p.Mean) || math.IsInf(p.Mean, 0))
			if i > 0 {
				assert.Greater(t, p.Day, prev.Day)
			}
			prev = p
		}
	})
}

func TestAdd(t *testing.T) {
	h := History{}
	var err error
	for _, p := range []struct {
		d Day
		v float64
	}{{10, 1}, {12, 3}, {11, 2}, {10, 3}, {10, 5}} {
		h, err = h.Add(p.d, p.v)
		require.NoError(t, err)
	}
	// day 10 holds 1, 3, 5 in turn: the N-weighted mean 3 of three records
	assert.Equal(t, []Point{{10, 3, 3}, {11, 1, 2}, {12, 1, 3}}, h.Points())
	last, ok := h.Last()
	assert.True(t, ok)
	assert.Equal(t, Day(12), last.Day)

	before := h
	_, err = h.Add(13, 4)
	require.NoError(t, err)
	assert.Equal(t, before.Points(), h.Points(), "Add leaves its receiver alone")

	_, err = h.Add(13, math.NaN())
	assert.ErrorIs(t, err, ErrNotFinite)
	_, err = h.Add(13, math.Inf(1))
	assert.ErrorIs(t, err, ErrNotFinite)

	// N saturates rather than wrapping
	s := mustHistory(t, Point{Day: 1, N: math.MaxUint32, Mean: 1})
	s, err = s.Add(1, 1)
	require.NoError(t, err)
	assert.Equal(t, uint32(math.MaxUint32), s.Points()[0].N)
	assert.InDelta(t, 1, s.Points()[0].Mean, 1e-12)

	// at the cap the oldest point makes room
	full := make([]Point, MaxPoints)
	for i := range full {
		full[i] = Point{Day: Day(i), N: 1, Mean: float64(i)}
	}
	f := mustHistory(t, full...)
	f, err = f.Add(MaxPoints, 9)
	require.NoError(t, err)
	assert.Equal(t, MaxPoints, f.Len())
	assert.Equal(t, Day(1), f.Points()[0].Day)
	assert.Equal(t, Day(MaxPoints), f.Points()[MaxPoints-1].Day)
	assert.LessOrEqual(t, len(f.Encode()), MaxPointsBytes)
}

func TestAddKeepsAnyOrderValid(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	h := History{}
	for range 2000 {
		var err error
		h, err = h.Add(Day(rng.IntN(600)-100), rng.NormFloat64())
		require.NoError(t, err)
		require.LessOrEqual(t, h.Len(), MaxPoints)
	}
	got, err := Decode(h.Encode())
	require.NoError(t, err)
	assert.True(t, SamePoints(h.Points(), got.Points()))
}

func TestWindowAndSamePoints(t *testing.T) {
	h := mustHistory(t, Point{Day: 1, N: 1, Mean: 1}, Point{Day: 3, N: 1, Mean: 3}, Point{Day: 5, N: 1, Mean: 5}, Point{Day: 7, N: 1, Mean: 7})
	assert.Equal(t, []Point{{3, 1, 3}, {5, 1, 5}}, h.Window(2, 5), "both ends included")
	assert.Equal(t, []Point{{3, 1, 3}}, h.Window(3, 3))
	assert.Equal(t, h.Points(), h.Window(-10, 100))
	assert.Nil(t, h.Window(4, 4))
	assert.Nil(t, h.Window(6, 2))
	assert.Nil(t, History{}.Window(0, 9))
	assert.Nil(t, h.Window(8, 20))

	a, b := h.Window(1, 3), h.Window(1, 3)
	assert.True(t, SamePoints(a, b))
	assert.True(t, SamePoints(nil, nil))
	assert.False(t, SamePoints(a, a[:1]))
	b[1].Mean = math.Nextafter(b[1].Mean, 4)
	assert.False(t, SamePoints(a, b), "one ulp is a different point")
	b[1] = a[1]
	b[1].N = 2
	assert.False(t, SamePoints(a, b))
	b[1] = a[1]
	b[1].Day = 4
	assert.False(t, SamePoints(a, b))
}
