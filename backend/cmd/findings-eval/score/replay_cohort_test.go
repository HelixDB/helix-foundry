package score

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A cohort measure holds one read a year: the replay answers each of them, so a cohort's finding, which rests on the
// year's own read and its neighbours', is verified.
func TestReplayAnswersEachReadOfACohortMeasure(t *testing.T) {
	cohortKey := "cohort|Company|first_seen_on|year|has:raised:out:FundingRound"
	var parts []map[string]any
	for i, x := range []int{10, 50, 11, 5, 2, 1} {
		q := map[string]any{
			"start":   map[string]any{"type": "Company", "ids": nil, "text": nil, "where": []any{map[string]any{"op": ">=", "prop": "first_seen_on", "value": fmt.Sprintf("%d-01-01", 2020+i)}, map[string]any{"op": "<", "prop": "first_seen_on", "value": fmt.Sprintf("%d-01-01", 2021+i)}}},
			"steps":   []any{},
			"return":  map[string]any{"count": map[string]any{"distinct_at": 0}},
			"filters": []any{map[string]any{"at": 0, "has": map[string]any{"to": "FundingRound", "dir": "out", "via": "raised"}}},
		}
		parts = append(parts, map[string]any{
			"Read":   map[string]any{"query": q},
			"Answer": map[string]any{"kind": "query", "stats": map[string]any{"matched": 0, "patterns": 0, "terminal": "store"}, "result": map[string]any{"kind": "count", "count": x}, "query_echo": q},
		})
	}
	ns := []int{80, 100, 80, 40, 20, 15}
	var labels []map[string]any
	for year := 2020; year <= 2025; year++ {
		for q := 1; q <= 4; q++ {
			labels = append(labels, map[string]any{"value": fmt.Sprintf("%d-Q%d", year, q), "count": ns[year-2020] / 4})
		}
	}
	seriesRead := map[string]any{"query": map[string]any{"start": map[string]any{"type": "Company", "ids": nil, "text": nil, "where": []any{}}, "steps": []any{},
		"return": map[string]any{"group_count": map[string]any{"at": 0, "prop": "first_seen_on", "limit": 41, "bucket": map[string]any{"grain": "quarter", "from": "2016-10-01", "to": "2026-10-01"}}}, "filters": []any{}}}
	series := map[string]any{"kind": "query", "stats": map[string]any{"matched": 0, "patterns": 0, "terminal": "store"},
		"result":     map[string]any{"kind": "group_count", "groups": labels, "total_groups": len(labels)},
		"query_echo": seriesRead["query"]}
	rec := Recording{Name: "cohort", AskedOn: "2026-10-27", LoadID: "load-1", LoadRev: 1, Version: "v1",
		Measures: []RecMeasure{
			{Key: cohortKey, Family: model.FamilyCohort, Types: []string{"Company"}, Basis: "b1", Read: mustJSON(t, parts[0]["Read"]), Answer: mustJSON(t, map[string]any{"kind": "parts", "parts": parts}), LoadID: "load-1", LoadRev: 1},
			{Key: "series|Company|first_seen_on|quarter|count", Family: model.FamilyLongTrend, Types: []string{"Company"}, Basis: "b2", Read: mustJSON(t, seriesRead), Answer: mustJSON(t, series), LoadID: "load-1", LoadRev: 1},
		}}
	// the other tests of a wide run: z_open for m = 700
	for i := 0; i < 350; i++ {
		rec.Measures = append(rec.Measures, RecMeasure{Key: fmt.Sprintf("series|Deal|d%d|month|days:x", i), Family: model.FamilyLongTrend, Types: []string{"Deal"}, Basis: "b",
			Read:   mustJSON(t, map[string]any{"query": map[string]any{"start": map[string]any{"type": "Deal", "ids": nil, "text": nil, "where": []any{}}, "steps": []any{}, "return": map[string]any{"count": map[string]any{"distinct_at": 0}}, "filters": []any{}, "tag": i}}),
			Answer: mustJSON(t, map[string]any{"kind": "query", "stats": map[string]any{"matched": 0, "patterns": 0, "terminal": "store"}, "result": map[string]any{"kind": "count", "count": 3}, "query_echo": map[string]any{}}), LoadID: "load-1", LoadRev: 1})
	}
	rep, err := rec.Replay()
	require.NoError(t, err)
	var found bool
	for _, o := range rep.Observed {
		if o.Signal.Family == model.FamilyCohort {
			found = true
			require.True(t, o.Verified, "%+v", o.Verdict)
			require.Contains(t, o.Text, "2021")
		}
	}
	require.True(t, found)
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return raw
}

// T6: the miss-pattern insight the worker published is what a replay observes of the hunt.
func TestReplayObservesThePublishedMissPattern(t *testing.T) {
	rec := Recording{Name: "vc", AskedOn: "2026-10-27", LoadID: "load-1", LoadRev: 1, Version: "v1",
		Published: []Published{
			{Fingerprint: "a", Kind: "insight", Family: "hunt", Origin: "detector", Status: "new", Text: "Passes owned by Flint Partner became leads 4.5 times as often as the rest."},
			{Fingerprint: "b", Kind: "lead", Family: "hunt", Origin: "seeded", Status: "new", Text: "a lead"},
			{Fingerprint: "c", Kind: "insight", Family: "hunt", Origin: "detector", Status: "stale", Text: "an old pattern"},
		}}
	rep, err := rec.Replay()
	require.NoError(t, err)
	require.Len(t, rep.Observed, 1)
	require.True(t, rep.Observed[0].Verified)
	require.Contains(t, rep.Observed[0].Text, "Flint")
}
