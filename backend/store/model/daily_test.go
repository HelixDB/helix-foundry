package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNextDailySync(t *testing.T) {
	for after, want := range map[string]string{
		"2026-03-27T00:00:00Z": "2026-03-27T01:30:00Z", // later the same day
		"2026-03-27T01:30:00Z": "2026-03-28T01:30:00Z", // at the time: the next day
		"2026-03-29T02:00:00Z": "2026-03-30T00:30:00Z", // across the spring change
		"2026-10-24T23:00:00Z": "2026-10-25T01:30:00Z", // the autumn change: once
		"2026-10-25T01:30:00Z": "2026-10-26T01:30:00Z",
	} {
		from, err := time.Parse(time.RFC3339, after)
		require.NoError(t, err)
		next, err := NextDailySync("02:30 Europe/Berlin", from)
		require.NoError(t, err)
		assert.Equal(t, want, next.UTC().Format(time.RFC3339), after)
	}
	for _, bad := range []string{"", "02:30", "2:30 UTC", "25:00 UTC", "02:30 Local", "02:30 Mars/Base"} {
		_, err := NextDailySync(bad, time.Now())
		assert.Error(t, err, bad)
	}
}
