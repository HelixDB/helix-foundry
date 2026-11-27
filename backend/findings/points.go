package findings

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
)

// The packed form of a measure's history, foundry_finding_series.points: a
// version byte, then 16-byte points in strictly increasing day order. LENGTH
// % 16 = 1 and at most MaxPointsBytes, the column's CHECK and size.
const (
	// PointsVersion is the format's first byte.
	PointsVersion = 1
	// PointBytes is one point: day int32, n uint32, mean float64, little endian.
	PointBytes = 16
	// MaxPoints is the longest history: 90 daily, 92 weekly and 96 monthly points.
	MaxPoints = 278
	// MaxPointsBytes is the column's size, VARBINARY(4449).
	MaxPointsBytes = 1 + MaxPoints*PointBytes
)

// ErrPointsLength refuses bytes that are not a version byte and whole points.
var ErrPointsLength = errors.New("findings: points are not 1 + 16n bytes")

// ErrPointsVersion refuses a version byte this code does not read.
var ErrPointsVersion = errors.New("findings: unknown points version")

// ErrPointsTooMany refuses more than MaxPoints points.
var ErrPointsTooMany = errors.New("findings: more than MaxPoints points")

// ErrPointsOrder refuses days that do not strictly increase.
var ErrPointsOrder = errors.New("findings: point days must strictly increase")

// ErrPointsValue refuses a point of no records, or a mean that is NaN or infinite.
var ErrPointsValue = errors.New("findings: a point needs n > 0 and a finite mean")

// Point is a measure's value on a day: the mean of N recorded values (one per
// load that day), 16 bytes packed.
type Point struct {
	Day  Day
	N    uint32
	Mean float64
}

// History is a series' points: strictly increasing days, each of N ≥ 1
// records and a finite mean, at most MaxPoints. It is only made by Decode,
// NewHistory and Add, and never changes: its methods return a new History.
type History struct{ points []Point }

// NewHistory checks and copies points.
func NewHistory(points []Point) (History, error) {
	if len(points) > MaxPoints {
		return History{}, ErrPointsTooMany
	}
	for i, p := range points {
		if p.N == 0 || math.IsNaN(p.Mean) || math.IsInf(p.Mean, 0) {
			return History{}, fmt.Errorf("point %d: %w", i, ErrPointsValue)
		}
		if i > 0 && p.Day <= points[i-1].Day {
			return History{}, fmt.Errorf("point %d: %w", i, ErrPointsOrder)
		}
	}
	return History{points: slices.Clone(points)}, nil
}

// Decode reads the packed form. Anything Decode accepts, Encode writes back
// byte for byte; corrupted bytes are an error, never a partial history.
func Decode(b []byte) (History, error) {
	if len(b) == 0 || (len(b)-1)%PointBytes != 0 {
		return History{}, ErrPointsLength
	}
	if b[0] != PointsVersion {
		return History{}, fmt.Errorf("%w: %d", ErrPointsVersion, b[0])
	}
	n := (len(b) - 1) / PointBytes
	if n > MaxPoints {
		return History{}, ErrPointsTooMany
	}
	points := make([]Point, n)
	for i := range points {
		rec := b[1+i*PointBytes:]
		points[i] = Point{
			Day:  Day(int32(binary.LittleEndian.Uint32(rec))),
			N:    binary.LittleEndian.Uint32(rec[4:]),
			Mean: math.Float64frombits(binary.LittleEndian.Uint64(rec[8:])),
		}
	}
	return NewHistory(points)
}

// Encode is the packed form: PointsVersion and the points.
func (h History) Encode() []byte {
	b := make([]byte, 1, 1+len(h.points)*PointBytes)
	b[0] = PointsVersion
	for _, p := range h.points {
		b = binary.LittleEndian.AppendUint32(b, uint32(int32(p.Day)))
		b = binary.LittleEndian.AppendUint32(b, p.N)
		b = binary.LittleEndian.AppendUint64(b, math.Float64bits(p.Mean))
	}
	return b
}

// Len is the number of points.
func (h History) Len() int { return len(h.points) }

// Points copies the points, oldest first.
func (h History) Points() []Point { return slices.Clone(h.points) }

// Last is the newest point.
func (h History) Last() (Point, bool) {
	if len(h.points) == 0 {
		return Point{}, false
	}
	return h.points[len(h.points)-1], true
}

// Add records v on day: a new day inserts a point, a day already there takes
// the N-weighted mean of its records and v (N saturates at its maximum). At
// MaxPoints the oldest point makes room, so a History always packs into its column.
func (h History) Add(day Day, v float64) (History, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return History{}, ErrNotFinite
	}
	return h.add(day, v), nil
}

// add is Add for a finite v.
func (h History) add(day Day, v float64) History {
	i, found := slices.BinarySearchFunc(h.points, day, func(p Point, d Day) int { return int(p.Day) - int(d) })
	points := slices.Clone(h.points)
	if found {
		points[i] = merge([]Point{points[i], {Day: day, N: 1, Mean: v}}, day)
		return History{points: points}
	}
	points = slices.Insert(points, i, Point{Day: day, N: 1, Mean: v})
	if len(points) > MaxPoints {
		points = points[len(points)-MaxPoints:]
	}
	return History{points: points}
}

// merge is one point at day holding ps' records: N summed (saturating), the mean N-weighted.
func merge(ps []Point, day Day) Point {
	var n uint64
	var total, sum float64
	for _, p := range ps {
		n += uint64(p.N)
		total += float64(p.N)
		sum += float64(p.N) * p.Mean
	}
	return Point{Day: day, N: uint32(min(n, math.MaxUint32)), Mean: sum / total}
}

// Window is the points from day from to day to, both included.
func (h History) Window(from, to Day) []Point {
	lo, _ := slices.BinarySearchFunc(h.points, from, func(p Point, d Day) int { return int(p.Day) - int(d) })
	hi, found := slices.BinarySearchFunc(h.points, to, func(p Point, d Day) int { return int(p.Day) - int(d) })
	if found {
		hi++
	}
	if lo >= hi {
		return nil
	}
	return slices.Clone(h.points[lo:hi])
}

// SamePoints is whether two lists of points are the same, bit for bit: how the
// gate checks a History evidence against the stored series.
func SamePoints(a, b []Point) bool {
	return slices.EqualFunc(a, b, func(x, y Point) bool {
		return x.Day == y.Day && x.N == y.N && math.Float64bits(x.Mean) == math.Float64bits(y.Mean)
	})
}
