package api

import (
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
)

// The held-out answer sets are computed from the fixture generator: a set the fixture has moved away from scores a
// model against a meant set that is no longer true, silently.
func TestTheHeldOutSetsAreTheGeneratorsToday(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed: `node testdata/mkheldout.mjs --check ../../scripts/vc-fund.mjs` is the check")
	}
	out, err := exec.Command(node, "testdata/mkheldout.mjs", "--check", "../../scripts/vc-fund.mjs").CombinedOutput()
	require.NoError(t, err, "regenerate with `node testdata/mkheldout.mjs ../../scripts/vc-fund.mjs` (the sets are regenerated, not retuned): %s", out)
}
