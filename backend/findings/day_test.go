package findings

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDay(t *testing.T) {
	d := MustDay("2026-10-27")
	require.Equal(t, "2026-10-27", d.String())
	require.Equal(t, "2026-11-01", d.Add(5).String())
	require.Equal(t, 5, d.Add(5).Sub(d))
	require.Equal(t, MustDay("1970-01-01"), Day(0))
	for _, bad := range []string{"2026-10", "2026-13-01", "2026-1-1", "", "x", "2026-10-27T00:00:00Z"} {
		_, err := ParseDay(bad)
		require.Error(t, err, bad)
	}
}

func TestPeriod(t *testing.T) {
	tests := []struct {
		in         string
		start, end string
		err        bool
	}{
		{"2024-03-18", "2024-03-18", "2024-03-18", false},
		{"2024-03", "2024-03-01", "2024-03-31", false},
		{"2024-02", "2024-02-01", "2024-02-29", false},
		{"2024", "2024-01-01", "2024-12-31", false},
		{"2024-03-18T23:59:59.999Z", "2024-03-18", "2024-03-18", false},
		{"2024-03-19T01:00:00+02:00", "2024-03-18", "2024-03-18", false},
		{"2024-13", "", "", true},
		{"nope", "", "", true},
		{"20240318", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			p, err := ParsePeriod(tt.in)
			if tt.err {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, Period{MustDay(tt.start), MustDay(tt.end)}, p)
		})
	}
}

func TestPeriodOrder(t *testing.T) {
	day := func(s string) Period { p, err := ParsePeriod(s); require.NoError(t, err); return p }
	require.True(t, day("2024-05-02").After(day("2023-03-14")))
	require.False(t, day("2023-04").After(day("2023-04-18")), "a month overlapping the day is not after it")
	require.True(t, day("2023-05").After(day("2023-04-18")))
	require.True(t, day("2023-03").Before(day("2023-04-01")))
	require.False(t, day("2023-04").Before(day("2023-04-01")))
	require.True(t, day("2023-04-01").Precise())
	require.False(t, day("2023-04").Precise())
}
