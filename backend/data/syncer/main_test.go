package syncer

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/data/connector"
)

// TestMain lifts the vendors' pacing, which the fakes here don't need and
// which would be nearly all this package's time. A run with a FOUNDRY_LIVE_
// credential reads a real account, so it keeps to the vendor's limits.
func TestMain(m *testing.M) {
	live := slices.ContainsFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "FOUNDRY_LIVE_") })
	if !live {
		connector.Unpaced()
	}
	os.Exit(m.Run())
}
