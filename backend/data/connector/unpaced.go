package connector

import (
	"testing"
	"time"

	"golang.org/x/time/rate"
)

// Unpaced lifts, for the rest of the process, the pace every kind but Slack's
// keeps its requests to and the wait before a retry. It is for the tests of
// other packages that run the kinds against fakes, which limit nothing; this
// package's tests set the pace each needs. It panics outside a test binary,
// so nothing that reaches a vendor can call it. Slack's stays, since the
// syncer's tests of a read near its deadline time its calls.
func Unpaced() {
	if !testing.Testing() {
		panic("connector: Unpaced outside a test")
	}
	retryBackoff = func(int, string) time.Duration { return 0 }

	for family := range klaviyoPaces {
		klaviyoPaces[family] = rate.Inf
	}
	for name := range amazonOps {
		amazonOps[name] = amazonOp{rate.Inf, 1}
	}
	ebayRate = rate.Inf
	hubspotPace, hubspotSearchPace = rate.Inf, rate.Inf
	metaAdsPace = rate.Inf
	tripleWhalePace = rate.Inf

	atlassianInterval, atlassianNearInterval = 0, 0
	attioNotesInterval = 0
	calcomEvery = 0
	dealhubEvery = 0
	googleInterval = 0
	granolaInterval = 0
	m365Interval = 0
	notionInterval, notionFastInterval = 0, 0
	powerbiInterval, powerbiQueryInterval = 0, 0
	sevdeskEvery = 0
}
