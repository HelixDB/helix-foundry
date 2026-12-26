package model

import (
	"testing"
	"time"
)

func TestNextDailyRunKeepsTheMinimumInterval(t *testing.T) {
	at := func(d, h, m int) time.Time { return time.Date(2026, time.October, d, h, m, 0, 0, time.UTC) }
	for _, tc := range []struct {
		now, last, want time.Time
		gap             time.Duration
	}{
		// A run at 13:00 puts a daily minimum past the next 02:30.
		{at(17, 13, 0), at(17, 13, 0), at(19, 2, 30), 24 * time.Hour},
		// The daily run itself, started a little late, comes round again.
		{at(17, 2, 45), at(17, 2, 31), at(18, 2, 30), 24 * time.Hour},
		// An hour's minimum after a run a minute ago.
		{at(17, 2, 29), at(17, 2, 28), at(18, 2, 30), time.Hour},
	} {
		got, err := NextDailyRun("02:30 UTC", tc.now, &tc.last, tc.gap)
		if err != nil || !got.Equal(tc.want) {
			t.Fatalf("last %s, gap %s: got %s, %v, want %s", tc.last, tc.gap, got, err, tc.want)
		}
	}
}
