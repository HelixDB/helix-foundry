package score

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A stop that opened against a baseline still arriving holds while the data is still that old: the baseline of the
// week's last load is a re-load of the stopped data, so the replay finds the stop only through what the stack held open.
func TestReplayHoldsAnOpenFreshnessFinding(t *testing.T) {
	rows := func(day string) []byte {
		return []byte(`{"kind":"query","query_echo":{},"result":{"kind":"rows","rows":[{"cells":["` + day + `"]}],"total":1},"stats":{"matched":1,"patterns":0,"terminal":"store"}}`)
	}
	read := []byte(`{"query":{"start":{"type":"MonthlyUsage","ids":null,"text":null,"where":[]},"steps":[],"return":{"rows":{"limit":1}},"filters":[]}}`)
	rec := func(published ...Published) Recording {
		return Recording{Name: "w", AskedOn: "2026-11-03", LoadID: "load-3", LoadRev: 1, Version: "v1", Published: published,
			Measures: []RecMeasure{{Key: "newest|MonthlyUsage|month", Family: model.FamilyFreshness, Types: []string{"MonthlyUsage"}, Basis: "b", Read: read,
				Answer: rows("2026-09-30"), LoadID: "load-3", LoadRev: 1, AskedOn: "2026-11-03",
				Base: &RecBase{Basis: "b", Answer: rows("2026-09-30"), LoadID: "load-2", LoadRev: 1, VersionID: "v1", AskedOn: "2026-11-03"}}}}
	}
	freshness := func(r Recording) bool {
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
	open := Published{Kind: "insight", Family: "freshness", Origin: "detector", Status: "new", Identities: []string{"newest|MonthlyUsage|month"}}
	require.True(t, freshness(rec(open)), "the finding the stack held open is held")
	require.False(t, freshness(rec()), "nothing was open: a baseline that had stopped is no news")
	for _, status := range []string{"stale", "dismissed"} {
		closed := open
		closed.Status = status
		require.False(t, freshness(rec(closed)), status)
	}
	other := open
	other.Identities = []string{"newest|Invoice|issued_on"}
	require.False(t, freshness(rec(other)), "another key's finding holds nothing here")
}
