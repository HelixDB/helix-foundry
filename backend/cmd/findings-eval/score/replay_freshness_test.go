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

// freshnessPlan is the catalogue answer of a run whose data ends on the day.
func freshnessPlan(end string) []byte {
	return []byte(`{"kind":"measures","measures":[],"fills":{},"ends":{"MonthlyUsage":"` + end + `"},"preds":[],"left_out":0,"refused":[]}`)
}

// An earlier run is detected with the catalogue it was planned from, not the last run's: where the data ended that day
// is what a stop is measured against (plan §5 row 5: newest < ends[T] - 30 d), so a stop is not news in a run that
// ended its data a few days after the newest month, whatever the last run's catalogue says.
func TestReplayDetectsAnEarlierRunWithItsOwnCatalogue(t *testing.T) {
	first, _ := freshnessRun("load-2", "load-1", "2026-10-27")
	_, m := freshnessRun("load-3", "load-2", "2026-11-03") // the last run's baseline had stopped: it opens nothing itself
	rec := func(plan []byte) Recording {
		first := first
		first.Plan = plan
		return Recording{Name: "w", AskedOn: "2026-11-03", LoadID: "load-3", LoadRev: 1, Version: "v1", Measures: []RecMeasure{m}, Plan: freshnessPlan("2026-11-03"),
			Earlier: []RecRun{first}, Runs: make([]RunLeads, 2)}
	}
	require.True(t, freshnessFound(t, rec(nil)), "the first run is planned as the last: the stop opens in it and holds in the last")
	require.False(t, freshnessFound(t, rec(freshnessPlan("2026-10-15"))), "the first run's data ended 15 days after the newest month: no stop, so nothing to hold")
	require.True(t, freshnessFound(t, rec(freshnessPlan("2026-11-03"))), "the same end as the last run's opens it")
}

// An open finding is not open for ever: the product's re-check loses a finding whose measures a run read and whose
// detector did not make it again (plan §7: "measured, nothing -> Stale{NotRefound}", a time-dependent one the second
// time), and keeps one whose measures the run did not read. What is lost is no longer held against the data that follows.
func TestReplayLosesAFindingARunMeasuredAndDidNotMakeAgain(t *testing.T) {
	opens, _ := freshnessRun("load-2", "load-1", "2026-10-27")
	_, stopped := freshnessRun("load-9", "load-8", "2026-11-03") // the stop again, against a baseline that had stopped
	arrived := func(load string, timeDep bool) RecRun {
		run, m := freshnessRun(load, "load-1", "2026-11-03")
		m.Answer, m.TimeDep = newestRows("2026-10-30"), timeDep
		run.Measures = []RecMeasure{m}
		return run
	}
	notRead := RecRun{LoadID: "load-4", LoadRev: 1, AskedOn: "2026-11-03", Version: "v1"}
	rec := func(between ...RecRun) Recording {
		return Recording{Name: "w", AskedOn: "2026-11-03", LoadID: "load-9", LoadRev: 1, Version: "v1", Measures: []RecMeasure{stopped},
			Earlier: append([]RecRun{opens}, between...), Runs: make([]RunLeads, len(between)+2)}
	}
	require.True(t, freshnessFound(t, rec()), "the control: held by the run that opened it")
	require.True(t, freshnessFound(t, rec(notRead)), "a run that did not read its measures leaves it open")
	require.False(t, freshnessFound(t, rec(arrived("load-3", false))), "a run read it, the data had arrived and the stop was not made again: lost, so the stop is news again only against a baseline that had not stopped")
	require.True(t, freshnessFound(t, rec(arrived("load-3", true))), "a time-dependent finding is lost the second time")
	require.False(t, freshnessFound(t, rec(arrived("load-3", true), arrived("load-4", true))), "gone twice")
	require.False(t, freshnessFound(t, rec(arrived("load-3", true), notRead, arrived("load-5", true))), "a run that did not read it neither counts as gone nor forgives the first time")
}
