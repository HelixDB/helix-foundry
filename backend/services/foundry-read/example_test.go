package foundryread_test

import (
	"fmt"
	"time"

	foundryread "github.com/helixdb/helix-foundry/backend/services/foundry-read"
)

// A read's asked_at is a day not after today; a replay sends the day its
// answer was recorded at.
func ExampleParseAskedAt() {
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	for _, day := range []string{"2026-10-27", "2026-10-7", "2026-11-27"} {
		at, err := foundryread.ParseAskedAt(day, now)
		fmt.Println(at.Format(time.DateOnly), err != nil)
	}
	// Output:
	// 2026-10-27 false
	// 0001-01-01 true
	// 0001-01-01 true
}
