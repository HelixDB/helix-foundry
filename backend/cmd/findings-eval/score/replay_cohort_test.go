package score

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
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

// missRecording is a recording whose hunt published a miss pattern: the finding's proof holds its two reads (one
// partner's passes and the leads among them), which the hunt stated at the level of `tests` groups. A pair of reads that
// is no pattern at that level has no claims to state one: the finding holds its reads alone.
func missRecording(t *testing.T, tests int, flintLeads, restLeads int) Recording {
	t.Helper()
	read := func(ids int) json.RawMessage {
		list := make([]string, ids)
		for i := range list {
			list[i] = fmt.Sprintf("d%d", i)
		}
		return mustJSON(t, map[string]any{"query": map[string]any{"start": map[string]any{"type": "Deal", "where": []any{}, "ids": list, "text": nil},
			"return": map[string]any{"group_count": map[string]any{"at": 0, "prop": "owner", "limit": 100}}}})
	}
	answer := func(flint, rest int) json.RawMessage {
		return mustJSON(t, map[string]any{"kind": "query", "query_echo": map[string]any{}, "result": map[string]any{"kind": "group_count", "total_groups": 2,
			"groups": []any{map[string]any{"value": "Flint Partner", "count": flint}, map[string]any{"value": "Rest", "count": rest}}}})
	}
	asked, err := findings.ParseDay("2026-10-27")
	require.NoError(t, err)
	stamp := findings.Stamp{LoadID: "load-1", VersionID: "v1", State: findings.LoadState{LoadID: "load-1", Rev: 1}, AskedOn: asked}
	var ev []findings.Evidence
	for i, e := range []struct {
		read, answer json.RawMessage
	}{{read(61), answer(25, 36)}, {read(flintLeads + restLeads), answer(flintLeads, restLeads)}} {
		x, err := findings.NewEvidence(findings.EvidenceID(fmt.Sprintf("e%d", i+1)), e.read, findings.AtLive{Stamp: stamp}, e.answer)
		require.NoError(t, err)
		ev = append(ev, x)
	}
	reads := findings.Proof{Evidence: ev}
	if in, ok := findings.MissReads("g1", reads); ok {
		in.Run = findings.Run{LoadID: "load-1", VersionID: "v1", State: stamp.State, AskedOn: asked, MissTests: tests}
		for _, m := range []*findings.Measure{&in.Matched, &in.Leads} {
			m.State, m.VersionID, m.AskedOn = stamp.State, "v1", asked
		}
		if sigs := findings.MissPattern(in); len(sigs) == 1 {
			reads = sigs[0].Candidate().Proof
		}
	}
	proof, err := findings.MarshalProof(reads)
	require.NoError(t, err)
	return Recording{Name: "vc", AskedOn: "2026-10-27", LoadID: "load-1", LoadRev: 1, Version: "v1",
		Published: []Published{
			{Fingerprint: "a", Kind: "insight", Family: "hunt", Origin: "detector", Status: "new", Goal: "g1", Text: "a pattern", Proof: proof},
			{Fingerprint: "b", Kind: "lead", Family: "hunt", Origin: "seeded", Status: "new", Text: "a lead"},
			{Fingerprint: "c", Kind: "insight", Family: "hunt", Origin: "detector", Status: "stale", Goal: "g1", Text: "an old pattern", Proof: proof},
		}}
}

// T6: the miss pattern is re-derived from the two reads its stored proof holds, and gated, as the detectors' are.
func TestReplayRederivesThePublishedMissPattern(t *testing.T) {
	rep, err := missRecording(t, 6, 19, 4).Replay()
	require.NoError(t, err)
	require.Len(t, rep.Observed, 1, "the stale pattern and the lead are not observed")
	require.True(t, rep.Observed[0].Verified)
	require.Contains(t, rep.Observed[0].Text, "Passes with owner Flint Partner became leads")
}

// A published entry is no evidence: the replay finds a pattern only in the reads the worker made, at the level its own
// claim states, which may not be below the groups those reads hold.
func TestReplayDoesNotObserveAForgedMissPattern(t *testing.T) {
	forged := Recording{Name: "vc", AskedOn: "2026-10-27", LoadID: "load-1", LoadRev: 1, Version: "v1", Coverage: &HuntCoverage{MissTests: 6},
		Published: []Published{{Fingerprint: "a", Kind: "insight", Family: "hunt", Origin: "detector", Status: "new", Goal: "g1",
			Text: "Passes with owner Flint Partner became leads 4.5× as often as the fund's average (79% of 29)."}}}
	rep, err := forged.Replay()
	require.NoError(t, err)
	require.Empty(t, rep.Observed, "a published entry with no reads")

	t.Run("no level", func(t *testing.T) {
		rep, err := missRecording(t, 0, 19, 4).Replay()
		require.NoError(t, err)
		require.Empty(t, rep.Observed, "no groups tested is no level to hold a z to")
	})
	t.Run("the level is the groups tested", func(t *testing.T) {
		// 15 of 25 against 8 of 36 is a z of 3.0: a pattern among 2 groups, not among 6
		rep, err := missRecording(t, 2, 15, 8).Replay()
		require.NoError(t, err)
		require.Len(t, rep.Observed, 1)
		require.True(t, rep.Observed[0].Verified)
		rep, err = missRecording(t, 6, 15, 8).Replay()
		require.NoError(t, err)
		require.Empty(t, rep.Observed)
	})
	t.Run("a level below the groups its reads hold", func(t *testing.T) {
		// the reads hold 2 groups of at least GroupMin rows: a claim of z_open(1) is the level of one group
		rec := missRecording(t, 2, 19, 4)
		proof, err := findings.ParseProof(rec.Published[0].Proof)
		require.NoError(t, err)
		require.Equal(t, 2, findings.MissFloor(proof))
		one, ok := findings.ConstValue("z_open", 1)
		require.True(t, ok)
		for i, cl := range proof.Claims {
			if tp, ok := cl.V.(findings.TwoProp); ok {
				tp.AtLeast = findings.Const{Name: "z_open", V: one}
				proof.Claims[i].V = tp
			}
		}
		rec.Published[0].Proof, err = findings.MarshalProof(proof)
		require.NoError(t, err)
		rep, err := rec.Replay()
		require.NoError(t, err)
		require.Empty(t, rep.Observed, "a stated level of 1 against a read of 2 testable groups")
	})
	t.Run("answers that do not make a pattern", func(t *testing.T) {
		rep, err := missRecording(t, 6, 12, 11).Replay()
		require.NoError(t, err)
		require.Empty(t, rep.Observed, "48% against 31% is no pattern")
	})
}

// A later hunt run that tested nothing overwrites the recording's last coverage with a miss level of 0: the pattern a
// pass published keeps the level its own claim states.
func TestReplayTakesTheMissLevelFromTheFindingNotTheLastRun(t *testing.T) {
	rec := missRecording(t, 6, 19, 4)
	for _, last := range []*HuntCoverage{nil, {}, {MissTests: 1}, {MissTests: 600}} {
		rec.Coverage = last
		rep, err := rec.Replay()
		require.NoError(t, err)
		require.Len(t, rep.Observed, 1)
		require.True(t, rep.Observed[0].Verified)
	}
}

// The partner the fixture plants is a pattern the plan's own rule finds, at the level of the groups the engine would
// test: the numbers are the generator's, read from planted.json, and the pattern is the product's.
func TestPlantedMissPatternIsOneThePlansRuleFinds(t *testing.T) {
	raw, err := os.ReadFile(vcDir + "planted.json")
	require.NoError(t, err)
	var p struct {
		Series struct {
			T6 struct {
				Matched map[string]struct{ N, Leads int } `json:"matched_by_owner"`
				Tested  int                               `json:"groups_tested"`
			}
		}
	}
	require.NoError(t, json.Unmarshal(raw, &p))
	var names []string
	for name := range p.Series.T6.Matched {
		names = append(names, name)
	}
	sort.Strings(names)
	var mg, lg []any
	var nm, nl int
	for _, name := range names {
		g := p.Series.T6.Matched[name]
		mg = append(mg, map[string]any{"value": name, "count": g.N})
		lg = append(lg, map[string]any{"value": name, "count": g.Leads})
		nm += g.N
		nl += g.Leads
	}
	measure := func(key string, groups []any, n int) findings.Measure {
		ids := make([]string, n)
		for i := range ids {
			ids[i] = fmt.Sprintf("d%d", i)
		}
		read := mustJSON(t, map[string]any{"query": map[string]any{"start": map[string]any{"type": "Deal", "where": []any{}, "ids": ids, "text": nil},
			"return": map[string]any{"group_count": map[string]any{"at": 0, "prop": "owner", "limit": 100}}}})
		answer := mustJSON(t, map[string]any{"kind": "query", "query_echo": map[string]any{}, "result": map[string]any{"kind": "group_count", "total_groups": len(groups), "groups": groups}})
		return findings.Measure{Key: key, Identity: "miss|g1|owner", Family: model.FamilyHunt, Types: []string{"Deal"}, Read: read, Outcome: findings.Answered{Answer: answer},
			State: findings.LoadState{LoadID: "load-1", Rev: 1}, VersionID: "v1"}
	}
	matched, leads := measure("miss|g1|owner|matched", mg, nm), measure("miss|g1|owner|leads", lg, nl)
	require.Equal(t, p.Series.T6.Tested, findings.MissTests(matched), "the groups the engine tests are the generator's")
	run := findings.Run{LoadID: "load-1", VersionID: "v1", State: matched.State, MissTests: p.Series.T6.Tested}
	sigs := findings.MissPattern(findings.MissIn{Run: run, Goal: "g1", Prop: "owner", Matched: matched, Leads: leads})
	require.Len(t, sigs, 1)
	require.Contains(t, PlainText(sigs[0].Text), "Flint Partner")
	run.MissTests = 60
	require.Empty(t, findings.MissPattern(findings.MissIn{Run: run, Goal: "g1", Prop: "owner", Matched: matched, Leads: leads}), "the plant is not a pattern among 60 groups")
}
