package syncer

import (
	"encoding/json"
	"testing"
	"time"
)

// The rows a window keeps are those older than its first day: a date in the
// window's timezone, a timestamp as its instant, with or without a colon.
func TestKeptBeforeWindow(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	w := &passWriter{before: time.Date(2026, 1, 1, 0, 0, 0, 0, zone), beforeColumns: []string{"at"}}
	for value, kept := range map[string]bool{
		"2025-12-31":                true,
		"2026-01-01":                false,
		"2026-01-01T04:59:59+0000":  true,
		"2026-01-01T05:00:00+0000":  false,
		"2025-12-31T23:59:59-05:00": true,
	} {
		got, err := w.unseen(map[string]json.RawMessage{"at": json.RawMessage(`"` + value + `"`)})
		if err != nil || got != kept {
			t.Errorf("%s: kept = %v, %v, want %v", value, got, err, kept)
		}
	}
}
