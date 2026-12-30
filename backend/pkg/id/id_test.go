package id

import (
	"crypto/rand"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
)

// Each claim's lease owner is its own, fits the row, and keeps the end of the
// worker's id.
func TestNewLeaseOwner(t *testing.T) {
	for _, worker := range []string{"host:1", strings.Repeat("pod-", 30) + "x7k2p:12345"} {
		a, b := NewLeaseOwner(worker), NewLeaseOwner(worker)
		if a == b || len(a) > maxLeaseOwner || a[26] != '@' || !strings.HasSuffix(a, worker[max(0, len(worker)-(maxLeaseOwner-27)):]) {
			t.Fatalf("owners of %s = %s, %s", worker, a, b)
		}
	}
}

func TestNewLeaseOwnerKeepsWholeRunes(t *testing.T) {
	for _, suffix := range []string{":1", ":12"} {
		worker := strings.Repeat("é", 20) + suffix
		a, b := NewLeaseOwner(worker), NewLeaseOwner(worker)
		if !utf8.ValidString(a) || len(a) > 63 || a == b ||
			!strings.HasSuffix(a, strings.Repeat("é", (36-len(suffix))/2)+suffix) {
			t.Fatalf("owners of %q = %q, %q", worker, a, b)
		}
	}
}

// Floor bounds ids by time: an id minted in t's millisecond or later sorts
// at or above Floor(t), one minted before it below, and times outside the
// ULID's range clamp to its ends.
func TestFloor(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 30, 0, 123_456_789, time.UTC)
	floor := Floor(at)
	u, err := ulid.ParseStrict(floor)
	if err != nil {
		t.Fatal(err)
	}
	if got := ulid.Time(u.Time()); !got.Equal(at.Truncate(time.Millisecond)) {
		t.Fatalf("Floor's time is %v, want %v", got, at.Truncate(time.Millisecond))
	}
	if string(u.Entropy()) != string(make([]byte, 10)) {
		t.Fatalf("Floor has entropy %x", u.Entropy())
	}
	same, _ := ulid.New(ulid.Timestamp(at), rand.Reader)
	if same.String() < floor {
		t.Fatalf("an id of the same millisecond %s sorts below %s", same, floor)
	}
	before, _ := ulid.New(ulid.Timestamp(at.Add(-time.Millisecond)), fullEntropy{})
	if before.String() >= floor {
		t.Fatalf("an id a millisecond earlier %s sorts at or above %s", before, floor)
	}
	if now := New(); now < Floor(time.Now().Add(-time.Second)) || now >= Floor(time.Now().Add(time.Second)) {
		t.Fatalf("New() = %s is outside the second around now", now)
	}
	if got := Floor(time.Unix(-1, 0)); got != "00000000000000000000000000" {
		t.Fatalf("a time before the epoch floors to %s", got)
	}
	if got, want := Floor(time.Date(20000, 1, 1, 0, 0, 0, 0, time.UTC)), "7ZZZZZZZZZ0000000000000000"; got != want {
		t.Fatalf("a time past the ULID's range floors to %s, want %s", got, want)
	}
}

// fullEntropy reads as all ones: the greatest id of a millisecond.
type fullEntropy struct{}

func (fullEntropy) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0xff
	}
	return len(p), nil
}
