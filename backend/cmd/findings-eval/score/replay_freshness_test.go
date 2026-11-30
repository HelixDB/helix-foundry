package score

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

const freshnessKey = "newest|MonthlyUsage|month"

func newestRows(day string) []byte {
	return []byte(`{"kind":"query","query_echo":{},"result":{"kind":"rows","rows":[{"cells":["` + day + `"]}],"total":1},"stats":{"matched":1,"patterns":0,"terminal":"store"}}`)
}

// freshnessRun is the run of a recording whose newest month is 2026-09-30 on the day it asked, against a baseline of
// another load that asked on baseAsked and saw the same newest month.
func freshnessRun(load, baseLoad, baseAsked string) (RecRun, RecMeasure) {
	read := []byte(`{"query":{"start":{"type":"MonthlyUsage","ids":null,"text":null,"where":[]},"steps":[],"return":{"rows":{"limit":1}},"filters":[]}}`)
	m := RecMeasure{Key: freshnessKey, Family: model.FamilyFreshness, Types: []string{"MonthlyUsage"}, Basis: "b", Read: read,
		Answer: newestRows("2026-09-30"), LoadID: load, LoadRev: 1, AskedOn: "2026-11-03",
		Base: &RecBase{Basis: "b", Answer: newestRows("2026-09-30"), LoadID: baseLoad, LoadRev: 1, VersionID: "v1", AskedOn: baseAsked}}
	return RecRun{LoadID: load, LoadRev: 1, AskedOn: "2026-11-03", Version: "v1", Measures: []RecMeasure{m}}, m
}

func freshnessFound(t *testing.T, r Recording) bool {
	t.Helper()
	rep, err := r.Replay()
	require.NoError(t, err)
	for _, o := range rep.Observed {
		if o.Signal.Family == model.FamilyFreshness {
			require.True(t, o.Verified, "%+v", o.Verdict)
			return true
		}
	}
	return false
}

// The replay scores the detectors under test, not the stack that made the recording: a finding the stack published
// holds nothing in it, whatever its status, so a stop the detector would never open is not found.
func TestReplayIgnoresWhatTheStackPublished(t *testing.T) {
	_, m := freshnessRun("load-3", "load-2", "2026-11-03") // the baseline had stopped already
	for _, status := range []string{"new", "acknowledged", "accepted", "stale", "dismissed"} {
		r := Recording{Name: "w", AskedOn: "2026-11-03", LoadID: "load-3", LoadRev: 1, Version: "v1", Measures: []RecMeasure{m},
			Published: []Published{{Kind: "insight", Family: "freshness", Origin: "detector", Status: status, Identities: []string{freshnessKey}}}}
		require.False(t, freshnessFound(t, r), status)
	}
}

// A stop opens against a baseline that was still arriving and holds while the data is still that old, however many
// loads follow: the baseline of a re-load of the stopped data has stopped too. The replay holds it by what its own
// earlier run opened, never by what the recording published.
func TestReplayHoldsWhatItsOwnEarlierRunOpened(t *testing.T) {
	first, _ := freshnessRun("load-2", "load-1", "2026-10-27") // the baseline's newest month was within 30 days
	_, m := freshnessRun("load-3", "load-2", "2026-11-03")
	rec := func(earlier ...RecRun) Recording {
		return Recording{Name: "w", AskedOn: "2026-11-03", LoadID: "load-3", LoadRev: 1, Version: "v1", Measures: []RecMeasure{m},
			Earlier: earlier, Runs: make([]RunLeads, len(earlier)+1)}
	}
	require.True(t, freshnessFound(t, rec(first)), "the first run opened it, the last holds it")
	require.False(t, freshnessFound(t, rec()), "no run opened it: a baseline that had stopped is no news")
	stopped, _ := freshnessRun("load-2", "load-1", "2026-11-03")
	require.False(t, freshnessFound(t, rec(stopped)), "an earlier run against a baseline that had stopped opens nothing")
	arrived := m
	arrived.Answer = newestRows("2026-10-30")
	r := rec(first)
	r.Measures = []RecMeasure{arrived}
	require.False(t, freshnessFound(t, r), "the data arrives again: nothing holds")
}
