package findings

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func planned(key string, fam model.FindingFamily, requests uint32, timeDep bool, terminal Terminal) Planned {
	r := requests
	return Planned{Key: key, Identity: IdentityOf(key), Family: fam, Types: []string{"T"}, Query: []byte(`{}`), Terminal: terminal, TimeDep: timeDep, Requests: &r}
}

func TestSelectPriority(t *testing.T) {
	plan := Plan{Measures: []Planned{
		planned("count|A", model.FamilyVolume, 1, false, TerminalStore),
		planned("holds|f|A", model.FamilyFlags, 1, false, TerminalStore),
		planned("breaks|A|c", model.FamilyBreaks, 1, false, TerminalStore),
		planned("newest|A|p", model.FamilyFreshness, 3, false, TerminalStore),
		planned("newest|B|p", model.FamilyFreshness, 1, false, TerminalStore),
	}}
	q := []byte(`{"start":{"type":"A"},"return":{"count":{}}}`)
	g := Goal{ID: "g1", Status: GoalActive, Kind: Metric{Query: q, Pointer: "/count"}}
	keys := func(s Selection) []string {
		var out []string
		for _, p := range s.Picked {
			out = append(out, p.Key)
		}
		return out
	}
	sel := Select(SelectIn{Plan: plan, Goals: []Goal{g}, Open: map[string]bool{"holds|f|A": true}, RunSeq: 0})
	require.Equal(t, "holds|f|A", keys(sel)[0], "keys behind open findings first")
	require.Equal(t, "goal|g1", keys(sel)[1], "then goal metrics")
	require.Len(t, sel.Picked, 6)
	// the rotation: run 3 starts at the fourth family
	rot := Select(SelectIn{Plan: plan, RunSeq: 3})
	require.Equal(t, model.FamilyFreshness, rot.Picked[0].Family, "the rotation starts at the fourth family, trend, which is not planned: the next present")
	fresh := Select(SelectIn{Plan: plan, RunSeq: 4})
	require.Equal(t, model.FamilyFreshness, fresh.Picked[0].Family)
	require.Equal(t, "newest|B|p", fresh.Picked[0].Key, "the cheapest first within a family")
	neg := Select(SelectIn{Plan: plan, RunSeq: -2})
	require.Len(t, neg.Picked, 5)

	t.Run("a cap", func(t *testing.T) {
		sel := Select(SelectIn{Plan: plan, Max: 2})
		require.Len(t, sel.Picked, 2)
		require.Len(t, sel.Skipped, 3)
		for _, s := range sel.Skipped {
			require.Equal(t, model.SkipBudget{}, s)
		}
	})
	t.Run("unchanged keys are skipped unless time-dependent or windowed", func(t *testing.T) {
		plan := Plan{Measures: []Planned{
			planned("count|A", model.FamilyVolume, 1, false, TerminalStore),
			planned("holds|f|A", model.FamilyFlags, 1, true, TerminalStore),
			planned("window|A|p|0", model.FamilyTrend, 1, false, TerminalStore),
			planned("count|B", model.FamilyVolume, 1, false, TerminalStore),
		}}
		last := map[string]Measure{}
		for _, p := range plan.Measures[:3] {
			last[p.Key] = Measure{Key: p.Key, State: newState, AskedOn: today.Add(-1)}
		}
		sel := Select(SelectIn{Plan: plan, Last: last, State: newState, AsOf: today})
		require.Equal(t, model.SkipUnchanged{}, sel.Skipped["count|A"])
		require.Len(t, sel.Picked, 3, "the flag, the window and the key never measured")
		sel = Select(SelectIn{Plan: plan, Last: last, State: LoadState{testLoad, 99}, AsOf: today})
		require.Empty(t, sel.Skipped, "a new load state measures everything")
	})
	t.Run("series wait for a new load state or a bucket rollover", func(t *testing.T) {
		plan := Plan{Measures: []Planned{planned("series|A|d|month|count", model.FamilyLongTrend, 1, false, TerminalStore)}}
		last := map[string]Measure{"series|A|d|month|count": {State: newState, AskedOn: MustDay("2026-10-20")}}
		sel := Select(SelectIn{Plan: plan, Last: last, State: newState, AsOf: MustDay("2026-10-27"), OntologyID: "o"})
		require.Contains(t, sel.Skipped, "series|A|d|month|count")
		// the first week of November, past this ontology's offset
		off := RolloverOffset("o")
		due := MustDay("2026-11-01").Add(off)
		sel = Select(SelectIn{Plan: plan, Last: last, State: newState, AsOf: due, OntologyID: "o"})
		require.Empty(t, sel.Skipped, "the bucket rolled over")
		if off > 0 {
			sel = Select(SelectIn{Plan: plan, Last: last, State: newState, AsOf: MustDay("2026-11-01"), OntologyID: "o"})
			require.Contains(t, sel.Skipped, "series|A|d|month|count", "spread over the first week by the ontology's hash")
		}
	})
	t.Run("one series per identity", func(t *testing.T) {
		plan := Plan{Measures: []Planned{
			planned("series|A|d|month|count", model.FamilyLongTrend, 1, false, TerminalStore),
			planned("series|A|d|year|count", model.FamilyLongTrend, 1, false, TerminalStore),
		}}
		sel := Select(SelectIn{Plan: plan})
		require.Len(t, sel.Picked, 1)
	})
}

// The values of a prop whose segments are stored are read on every new load state, before the others, so a segment can
// stand for its window's total on one load; the bound of mix measures a run holds.
func TestSelectReadsTheValuesOfSegmentedPropsFirst(t *testing.T) {
	var ms []Planned
	for i := range 30 {
		ms = append(ms, planned(fmt.Sprintf("values|T|p%02d", i), model.FamilyMix, 1, false, TerminalStore))
	}
	last := map[string]Measure{}
	// the last props of the plan are the segmented ones, on an older load; the others were never measured
	for _, i := range []int{27, 28, 29} {
		last[fmt.Sprintf("values|T|p%02d", i)] = Measure{State: oldState}
		last[segmentedKey("window|T|made_on|0", fmt.Sprintf("p%02d", i), "x")] = Measure{State: oldState}
	}
	sel := Select(SelectIn{Plan: Plan{Measures: ms}, Last: last, State: newState, RunSeq: 0})
	var picked []string
	for _, p := range sel.Picked {
		picked = append(picked, p.Key)
	}
	require.Len(t, picked, maxShares)
	require.Equal(t, []string{"values|T|p27", "values|T|p28", "values|T|p29"}, picked[:3])
	none := Select(SelectIn{Plan: Plan{Measures: ms}, State: newState})
	require.NotContains(t, none.Picked[0].Key, "p29", "no segments stored: the order is the rotation's")
}

// The mix of a prop needs its type's total read in the same run, so the total of a type whose segments are stored goes
// with the values, not by the rotation.
func TestSelectReadsTheTotalOfASegmentedTypeWithItsValues(t *testing.T) {
	other := planned("count|U", model.FamilyVolume, 1, false, TerminalStore)
	other.Types = []string{"U"}
	total := planned("count|T", model.FamilyVolume, 1, false, TerminalStore)
	values := planned("values|T|p", model.FamilyMix, 1, false, TerminalStore)
	plan := Plan{Measures: []Planned{other, total, values}}
	last := map[string]Measure{
		"values|T|p": {State: oldState}, "count|T": {State: oldState}, "count|U": {State: oldState},
		segmentedKey("window|T|made_on|0", "p", "x"): {State: oldState},
	}
	sel := Select(SelectIn{Plan: plan, Last: last, State: newState, Max: 2})
	var picked []string
	for _, p := range sel.Picked {
		picked = append(picked, p.Key)
	}
	require.ElementsMatch(t, []string{"values|T|p", "count|T"}, picked)
	sel = Select(SelectIn{Plan: plan, Last: map[string]Measure{"count|T": {State: oldState}}, State: newState, Max: 2})
	require.Equal(t, "count|U", sel.Picked[0].Key, "no segments stored: the rotation's order")
}

func TestSelectGoesOnWhereTheLastRunStopped(t *testing.T) {
	var plan Plan
	for i := 0; i < 6; i++ {
		plan.Measures = append(plan.Measures,
			planned(fmt.Sprintf("count|T%d", i), model.FamilyVolume, 1, false, TerminalStore),
			planned(fmt.Sprintf("newest|T%d|p", i), model.FamilyFreshness, 1, false, TerminalStore))
	}
	// the asked day is the same every run (the sample company's anchor), so the rotation does not move: a cap of
	// four keys still reaches every key over runs, one load state after another
	last := map[string]Measure{}
	seen := map[string]bool{}
	for run := 0; run < 3; run++ {
		sel := Select(SelectIn{Plan: plan, Last: last, State: LoadState{testLoad, uint64(run + 1)}, AsOf: today, Max: 4})
		for _, p := range sel.Picked {
			require.False(t, seen[p.Key], "run %d measured %s again before every key was measured", run, p.Key)
			seen[p.Key] = true
			last[p.Key] = Measure{Key: p.Key, State: LoadState{testLoad, uint64(run + 1)}, AskedOn: today}
		}
	}
	require.Len(t, seen, 12)
}

// Every load makes every stored key stale. The loads of one day, each reading its first 200, must go on where the
// one before stopped: a key read on the asked day waits for the measured keys not read that day.
func TestSelectLoadsOfOneDayReadWhatTheOneBeforeDidNot(t *testing.T) {
	var plan Plan
	last := map[string]Measure{}
	for i := 0; i < 6; i++ {
		for _, p := range []Planned{
			planned(fmt.Sprintf("count|T%d", i), model.FamilyVolume, 1, false, TerminalStore),
			planned(fmt.Sprintf("newest|T%d|p", i), model.FamilyFreshness, 1, false, TerminalStore),
		} {
			plan.Measures = append(plan.Measures, p)
			last[p.Key] = Measure{Key: p.Key, State: oldState, AskedOn: today.Add(-7)}
		}
	}
	seen := map[string]bool{}
	for run := 0; run < 3; run++ {
		state := LoadState{testLoad, uint64(run + 10)}
		sel := Select(SelectIn{Plan: plan, Last: last, State: state, AsOf: today, RunSeq: 5, Max: 4})
		for _, p := range sel.Picked {
			require.False(t, seen[p.Key], "load %d read %s again before every key was read that day", run, p.Key)
			seen[p.Key] = true
			last[p.Key] = Measure{Key: p.Key, State: state, AskedOn: today}
		}
	}
	require.Len(t, seen, 12)
	// every key read that day: the rotation's order again
	first := Select(SelectIn{Plan: plan, Last: last, State: LoadState{testLoad, 99}, AsOf: today, RunSeq: 5, Max: 4})
	require.Len(t, first.Picked, 4)
	again := Select(SelectIn{Plan: plan, Last: map[string]Measure{}, State: LoadState{testLoad, 99}, AsOf: today, RunSeq: 5, Max: 4})
	require.Equal(t, again.Picked, first.Picked)
}

// The detectors that show a share or a rate of a type read its total in the same run: the total of a type with an open
// finding is read first, whatever the rotation holds back.
func TestSelectReadsTheTotalOfATypeWithAnOpenFinding(t *testing.T) {
	other := planned("count|U", model.FamilyVolume, 1, false, TerminalStore)
	other.Types = []string{"U"}
	plan := Plan{Measures: []Planned{
		other,
		planned("newest|U|p", model.FamilyFreshness, 1, false, TerminalStore),
		planned("count|T", model.FamilyVolume, 1, false, TerminalStore),
		planned("breaks|T|c", model.FamilyBreaks, 1, false, TerminalStore),
	}}
	sel := Select(SelectIn{Plan: plan, Open: map[string]bool{IdentityOf("breaks|T|c"): true}, Max: 2})
	var picked []string
	for _, p := range sel.Picked {
		picked = append(picked, p.Key)
	}
	require.ElementsMatch(t, []string{"breaks|T|c", "count|T"}, picked)
}

func TestSelectKeepsAWindowsMeasuresTogether(t *testing.T) {
	var plan Plan
	for _, ty := range []string{"A", "B", "C"} {
		for _, back := range []string{"0", "1", "2", "3", "364"} {
			plan.Measures = append(plan.Measures, planned("window|"+ty+"|d|"+back, model.FamilyTrend, 1, false, TerminalStore))
		}
		for _, back := range []string{"0", "1"} {
			plan.Measures = append(plan.Measures, planned("span|"+ty+"|a|b|"+back, model.FamilyCycleTime, 1, false, TerminalStore))
		}
	}
	for _, max := range []int{1, 6, 7, 8, 10, 13, 14, 20} {
		sel := Select(SelectIn{Plan: plan, State: newState, AsOf: today, Max: max})
		require.LessOrEqual(t, len(sel.Picked), max)
		groups := map[string]int{}
		for _, p := range sel.Picked {
			groups[pairGroup(p)]++
		}
		for g, n := range groups {
			want := 5
			if strings.HasPrefix(g, "span") {
				want = 2
			}
			require.Equal(t, want, n, "max %d: %s is taken whole or not at all", max, g)
		}
	}
}

func TestSelectBounds(t *testing.T) {
	var ms []Planned
	for i := 0; i < 12; i++ {
		ms = append(ms, planned(fmt.Sprintf("values|T|p%d", i), model.FamilyMix, 1, false, TerminalStore))
	}
	for i := 0; i < 25; i++ {
		ms = append(ms, planned(fmt.Sprintf("holds|f%d|T", i), model.FamilyFlags, 1, false, TerminalStore))
	}
	for i := 0; i < 5; i++ {
		ms = append(ms, planned(fmt.Sprintf("cohort|T|p%d|year|prop:x", i), model.FamilyCohort, 1, false, TerminalStore))
	}
	for ty := 0; ty < 10; ty++ {
		for p := 0; p < 5; p++ {
			ms = append(ms, planned(fmt.Sprintf("window|T%d|p%d|0", ty, p), model.FamilyTrend, 1, false, TerminalStore))
		}
	}
	for i := 0; i < 12; i++ {
		ms = append(ms, planned(segmentedKey("series|T|d|month|count", "p", fmt.Sprintf("v%d", i)), model.FamilyLongTrend, 1, false, TerminalStore))
	}
	for i := 0; i < 6; i++ {
		ms = append(ms, planned(fmt.Sprintf("series|T|d%d|month|sum:v", i), model.FamilyLongTrend, 1, false, TerminalStore))
		ms = append(ms, planned(fmt.Sprintf("series|T|d%d|month|days:a", i), model.FamilyLongTrend, 1, false, TerminalStore))
		ms = append(ms, planned(segmentedKey("window|T|d|0", "p", fmt.Sprintf("w%d", i)), model.FamilySegmentTrend, 1, false, TerminalStore))
	}
	sel := Select(SelectIn{Plan: Plan{Measures: ms}, Max: 1000})
	count := map[model.FindingFamily]int{}
	for _, p := range sel.Picked {
		count[p.Family]++
	}
	require.Equal(t, 10, count[model.FamilyMix])
	require.Equal(t, 20, count[model.FamilyFlags])
	require.Equal(t, 3, count[model.FamilyCohort])
	require.Equal(t, 8*4, count[model.FamilyTrend], "eight types, four date props each")
	types := map[string]bool{}
	for _, p := range sel.Picked {
		if p.Family == model.FamilyTrend {
			types[KeyParts(p.Key)[1]] = true
		}
	}
	require.Len(t, types, 8)
	require.Equal(t, 10+4+4, count[model.FamilyLongTrend], "ten segmented, four sums, four days")
}

func TestBatch(t *testing.T) {
	var ps []Planned
	for i := 0; i < 25; i++ {
		ps = append(ps, planned(fmt.Sprintf("count|T%d", i), model.FamilyVolume, 1, false, TerminalStore))
	}
	ps = append(ps[:12], append([]Planned{planned("holds|rec|T", model.FamilyFlags, 1, false, TerminalRust)}, ps[12:]...)...)
	batches := Batch(ps)
	sizes := []int{}
	for _, b := range batches {
		sizes = append(sizes, len(b))
	}
	require.Equal(t, []int{10, 2, 1, 10, 3}, sizes, "Store items ten a call; a Rust-terminal one alone")
	require.Empty(t, Batch(nil))

	// a cohort is several reads: a call never carries more than the contract allows
	cohort := planned("cohort|T|p", model.FamilyCohort, 1, false, TerminalStore)
	cohort.More = make([]json.RawMessage, 4)
	var cs []Planned
	for i := 0; i < 8; i++ {
		cs = append(cs, cohort)
	}
	for _, b := range Batch(cs) {
		n := 0
		for _, p := range b {
			n += len(p.Reads())
		}
		require.LessOrEqual(t, n, MaxCallReads)
	}
	require.Len(t, Batch(cs), 2, "eight five-read cohorts: four a call")
}

func TestChooseGrainAndRollover(t *testing.T) {
	require.Equal(t, GrainMonth, ChooseGrain(5, 12))
	require.Equal(t, GrainYear, ChooseGrain(30, 12), "more history beats monthly detail")
	require.Equal(t, GrainQuarter, ChooseGrain(5, 4))
	require.True(t, RolloverOffset("x") >= 0 && RolloverOffset("x") < 7)
	require.False(t, BucketRollover(GrainMonth, MustDay("2026-10-05"), MustDay("2026-10-27"), "x"))
	require.True(t, BucketRollover(GrainMonth, MustDay("2026-10-05"), MustDay("2026-11-09"), "x"))
	require.True(t, BucketRollover(GrainYear, MustDay("2025-12-30"), MustDay("2026-01-10"), "x"))
	require.True(t, BucketRollover(GrainQuarter, MustDay("2026-09-30"), MustDay("2026-10-10"), "x"))
}

// The planted Subscription ended_on windows (170 against 100, 100, 100) show a change, and the flat Ticket windows do
// not, with no stored answer to compare with.
func TestMovedWindowsFromTheLoadItself(t *testing.T) {
	count := func(n int) Outcome {
		return Answered{Answer: json.RawMessage(fmt.Sprintf(`{"kind":"query","query_echo":{},"result":{"kind":"count","count":%d}}`, n))}
	}
	cur := map[string]Measure{}
	for ty, counts := range map[string][]int{"Subscription": {170, 100, 100, 100, 100}, "Ticket": {101, 99, 100, 100, 100}} {
		for back, n := range counts {
			key := fmt.Sprintf("window|%s|ended_on|%s", ty, []string{"0", "1", "2", "3", "364"}[back])
			cur[key] = Measure{Key: key, Family: model.FamilyTrend, Outcome: count(n)}
		}
	}
	require.Equal(t, map[string]bool{"Subscription|ended_on": true}, MovedWindows(cur))

	delete(cur, "window|Subscription|ended_on|2")
	require.Empty(t, MovedWindows(cur), "a window set missing a window shows nothing")
}

func spanAnswer(n int, mean, variance float64) Outcome {
	return Answered{Answer: json.RawMessage(fmt.Sprintf(`{"kind":"query","query_echo":{},"result":{"kind":"fold","total":{"values":%d,"results":{"avg":%v,"count":%d,"var_samp":%v}},"groups":[],"total_groups":0}}`, n, mean, n, variance))}
}

// The planted Invoice issued_on to paid_on spans (14.7 days over 105 against 10.5 over 109) show a change; a span that
// did not move, one with a thin window and one missing its prior do not.
func TestShownSpans(t *testing.T) {
	last := map[string]Measure{}
	put := func(group string, cur, prior Outcome) {
		last[group+"|0"] = Measure{Key: group + "|0", Family: model.FamilyCycleTime, Outcome: cur}
		if prior != nil {
			last[group+"|1"] = Measure{Key: group + "|1", Family: model.FamilyCycleTime, Outcome: prior}
		}
	}
	put("span|Invoice|issued_on|paid_on", spanAnswer(105, 14.733, 15.313), spanAnswer(109, 10.523, 10.807))
	put("span|Invoice|due_on|paid_on", spanAnswer(105, 10.7, 10.9), spanAnswer(109, 10.5, 10.8))
	put("span|Invoice|issued_on|due_on", spanAnswer(10, 14.7, 15.3), spanAnswer(10, 10.5, 10.8))
	put("span|Invoice|paid_on|due_on", spanAnswer(105, 14.7, 15.3), nil)
	require.Equal(t, map[string]bool{"span|Invoice|issued_on|paid_on": true}, ShownSpans(last, nil))
}

// The tier holds no more groups than the cap opens a run, the largest relative change first; a group with an open
// finding, one half-filled, or one whose two windows were read on different loads is no part of it.
func TestShownSpansAreBoundAndOneLoad(t *testing.T) {
	last := map[string]Measure{}
	put := func(group string, ratio float64, skipped int, priorState LoadState) {
		cur, prior := spanAnswer(105, 10.5*ratio, 15), spanAnswer(109, 10.5, 15)
		if skipped > 0 {
			cur = Answered{Answer: json.RawMessage(strings.Replace(string(cur.(Answered).Answer), `"values":105`, fmt.Sprintf(`"skipped":%d,"values":105`, skipped), 1))}
		}
		last[group+"|0"] = Measure{Key: group + "|0", Identity: IdentityOf(group + "|0"), Family: model.FamilyCycleTime, Outcome: cur}
		last[group+"|1"] = Measure{Key: group + "|1", Family: model.FamilyCycleTime, Outcome: prior, State: priorState}
	}
	for i := range MaxChangesPerRun + 3 {
		put(fmt.Sprintf("span|T|a|b%d", i), 1.5+float64(i)/10, 0, LoadState{})
	}
	put("span|T|half|filled", 3, 200, LoadState{})
	put("span|T|two|loads", 3, 0, oldState)
	got := ShownSpans(last, nil)
	var want []string
	for i := 3; i < MaxChangesPerRun+3; i++ {
		want = append(want, fmt.Sprintf("span|T|a|b%d", i))
	}
	require.Len(t, got, MaxChangesPerRun)
	for _, g := range want {
		require.True(t, got[g], g)
	}
	// an open finding takes its group out of the tier: the next one enters
	got = ShownSpans(last, map[string]bool{IdentityOf("span|T|a|b7|0"): true})
	require.Len(t, got, MaxChangesPerRun)
	require.False(t, got["span|T|a|b7"])
	require.True(t, got["span|T|a|b2"])
}

// A cycle time whose stored windows show a change is read before the keys never measured, which a change held back by
// the run's cap needs to be seen again; an open finding still goes first.
func TestSelectReadsShownSpansFirst(t *testing.T) {
	plan := Plan{Measures: []Planned{
		planned("count|A", model.FamilyVolume, 1, false, TerminalStore),
		planned("count|B", model.FamilyVolume, 1, false, TerminalStore),
		planned("span|A|x|y|0", model.FamilyCycleTime, 2, false, TerminalStore),
		planned("span|A|x|y|1", model.FamilyCycleTime, 2, false, TerminalStore),
	}}
	got := Select(SelectIn{Plan: plan, Max: 3, Shown: map[string]bool{"span|A|x|y": true}})
	var keys []string
	for _, p := range got.Picked {
		keys = append(keys, p.Key)
	}
	require.Equal(t, []string{"span|A|x|y|0", "span|A|x|y|1", "count|A"}, keys)
	got = Select(SelectIn{Plan: plan, Max: 3, Open: map[string]bool{IdentityOf("count|B"): true}, Shown: map[string]bool{"span|A|x|y": true}})
	require.Equal(t, "count|B", got.Picked[0].Key)
}

func TestHistoryKeysAreTheQuarterlyVolumeSeriesOfTypesWithRowsBeforeTheWindow(t *testing.T) {
	from, n := "2021-10-01", 60
	labels := append([]string{"before"}, monthLabels(from, n)...)
	series := func(key string, before int) Measure {
		return measure(key, model.FamilyLongTrend, []string{"Deal"}, seriesAnswer(GrainMonth, from, monthEnd(from, n), labels, append([]int{before}, repeat(14, n)...), 0), newState, today)
	}
	cur := map[string]Measure{}
	for _, m := range []Measure{
		series("series|Deal|sourced_on|month|count", 225),
		series("series|Deal|created_at|month|count", 148), // the same rows, listed later: not the volume series
		series("series|Ticket|opened_on|month|count", 5),  // nothing before the window to see further back
	} {
		cur[m.Key] = m
	}
	require.Equal(t, []string{"series|Deal|sourced_on|quarter|count"}, HistoryKeys(cur, nil))
	// once the quarterly one is measured, the type's volume series is still the monthly one
	q := measure("series|Deal|sourced_on|quarter|count", model.FamilyLongTrend, []string{"Deal"}, seriesAnswer(GrainQuarter, "2016-10-01", "2026-10-01", []string{"2026-Q3"}, []int{42}, 0), newState, today)
	cur[q.Key] = q
	require.Equal(t, []string{"series|Deal|sourced_on|quarter|count"}, HistoryKeys(cur, nil))
	cur["series|Deal|sourced_on|month|count"] = Measure{Key: "series|Deal|sourced_on|month|count", Identity: IdentityOf("series|Deal|sourced_on|month|count"), Family: model.FamilyLongTrend, Outcome: Failed{}}
	require.Equal(t, []string{"series|Deal|created_at|quarter|count"}, HistoryKeys(cur, nil), "a series that failed is no volume series")
}

// T3: three cohorts a run cut the 74 the catalogue plans. The cohorts of the date companies arrive on, by a link they
// have, come first once the volume series is measured; the catalogue's order put every list-entry date's first.
func TestCohortsOfTheArrivalDateAndOfLinksAreReadFirst(t *testing.T) {
	var ms []Planned
	for _, born := range []string{"created_at", "first_seen_on"} {
		for _, now := range []string{"prop:region", "prop:sector", "has:raised:out:FundingRound"} {
			ms = append(ms, planned("cohort|Company|"+born+"|year|"+now, model.FamilyCohort, 6, false, TerminalStore))
		}
	}
	keys := func(last map[string]Measure) []string {
		var out []string
		for _, p := range Select(SelectIn{Plan: Plan{Measures: ms}, Last: last}).Picked {
			out = append(out, p.Key)
		}
		return out
	}
	require.Equal(t, []string{
		"cohort|Company|created_at|year|has:raised:out:FundingRound",
		"cohort|Company|first_seen_on|year|has:raised:out:FundingRound",
		"cohort|Company|created_at|year|prop:region",
	}, keys(nil)[:3], "nothing is measured: the links first, in the catalogue's order")

	from, n := "2021-10-01", 60
	labels := append([]string{"before"}, monthLabels(from, n)...)
	series := func(key string, before int) Measure {
		return measure(key, model.FamilyLongTrend, []string{"Company"}, seriesAnswer(GrainMonth, from, monthEnd(from, n), labels, append([]int{before}, repeat(5, n)...), 0), newState, today)
	}
	last := map[string]Measure{}
	for _, m := range []Measure{series("series|Company|first_seen_on|month|count", 226), series("series|Company|created_at|month|count", 197)} {
		last[m.Key] = m
	}
	require.Equal(t, []string{
		"cohort|Company|first_seen_on|year|has:raised:out:FundingRound",
		"cohort|Company|created_at|year|has:raised:out:FundingRound",
		"cohort|Company|first_seen_on|year|prop:region",
	}, keys(last)[:3], "the links of every date first, the date they arrive on before the others")
	// the dates a cohort of a link that was read is born on are read by the quarter too, for the totals of the old cohorts
	cur := map[string]Measure{}
	for k, m := range last {
		cur[k] = m
	}
	cur["series|Company|press_round_on|month|count"] = series("series|Company|press_round_on|month|count", 3)
	for _, born := range []string{"created_at", "first_seen_on"} { // the cohorts that were read: only theirs have totals to add up
		key := "cohort|Company|" + born + "|year|has:raised:out:FundingRound"
		cur[key] = measure(key, model.FamilyCohort, []string{"Company"}, countAnswer(1), newState, today)
	}
	require.Equal(t, []string{"series|Company|created_at|quarter|count", "series|Company|first_seen_on|quarter|count"}, HistoryKeys(cur, ms))
}

// The quarterly reads are bounded: the volume series of the 8 types that date the most rows, then 3 cohort dates; the
// rest wait for a run in which those are gone, and no run reads them all.
func TestHistoryKeysAreBounded(t *testing.T) {
	from, n := "2021-10-01", 60
	labels := append([]string{"before"}, monthLabels(from, n)...)
	cur := map[string]Measure{}
	add := func(ty, prop string, before int) {
		key := "series|" + ty + "|" + prop + "|month|count"
		cur[key] = measure(key, model.FamilyLongTrend, []string{ty}, seriesAnswer(GrainMonth, from, monthEnd(from, n), labels, append([]int{before}, repeat(14, n)...), 0), newState, today)
	}
	for i := range 11 {
		add(fmt.Sprintf("T%02d", i), "arrived_on", 100+i)
	}
	got := HistoryKeys(cur, nil)
	require.Len(t, got, 8)
	require.NotContains(t, got, "series|T00|arrived_on|quarter|count", "the types that date fewest rows wait")
	require.NotContains(t, got, "series|T02|arrived_on|quarter|count")
	require.Contains(t, got, "series|T10|arrived_on|quarter|count")

	clear(cur)
	var ms []Planned
	for i := range 6 {
		prop := fmt.Sprintf("born%d", i)
		add("Co", prop, 40+i)
		ms = append(ms, planned("cohort|Co|"+prop+"|year|has:raised:out:Round", model.FamilyCohort, 6, false, TerminalStore))
		if i != 4 { // born4's cohort could not be read: it has no totals to add up
			key := ms[len(ms)-1].Key
			cur[key] = measure(key, model.FamilyCohort, []string{"Co"}, countAnswer(1), newState, today)
		}
	}
	require.Equal(t, []string{
		"series|Co|born1|quarter|count", "series|Co|born2|quarter|count", "series|Co|born3|quarter|count", "series|Co|born5|quarter|count",
	}, HistoryKeys(cur, ms), "the volume series, then the dates of the 3 cohorts read first that could be read")
	require.LessOrEqual(t, len(HistoryKeys(cur, ms)), MaxHistorySeries)
}

// Cohorts already measured are read in the order they were last read, oldest first, so the three a run reads rotate
// through the family; those of a link no longer keep the others waiting for good.
func TestCohortsAlreadyMeasuredRotate(t *testing.T) {
	var ms []Planned
	last := map[string]Measure{}
	for i, now := range []string{"has:raised:out:Round", "prop:region", "prop:sector", "prop:stage", "has:exited:out:Round", "prop:size"} {
		p := planned("cohort|Company|created_at|year|"+now, model.FamilyCohort, 6, false, TerminalStore)
		ms = append(ms, p)
		last[p.Key] = Measure{Key: p.Key, Identity: p.Identity, Family: model.FamilyCohort, State: LoadState{LoadID: "old"}, AskedOn: today.Add(-10 + i)}
	}
	keys := func() []string {
		var out []string
		for _, p := range Select(SelectIn{Plan: Plan{Measures: ms}, Last: last, State: LoadState{LoadID: "new"}, AsOf: today}).Picked {
			out = append(out, p.Key)
		}
		return out
	}
	first := keys()
	require.Len(t, first, 3)
	require.Equal(t, []string{
		"cohort|Company|created_at|year|has:raised:out:Round", "cohort|Company|created_at|year|prop:region", "cohort|Company|created_at|year|prop:sector",
	}, first, "the longest unread")
	for _, k := range first {
		m := last[k]
		m.AskedOn, m.State = today, LoadState{LoadID: "new"}
		last[k] = m
	}
	second := keys()
	require.Equal(t, []string{
		"cohort|Company|created_at|year|prop:stage", "cohort|Company|created_at|year|has:exited:out:Round", "cohort|Company|created_at|year|prop:size",
	}, second, "the three a bound cut come next, the links after the props they outranked")
}

// A key the source-change guard holds back from this load is read before the keys never measured and the rotation's,
// so the guard has its measure in every run that follows a change; below open findings and goals.
func TestSelectReadsGuardedKeysFirst(t *testing.T) {
	var plan Plan
	last := map[string]Measure{}
	for i := 0; i < 8; i++ {
		plan.Measures = append(plan.Measures, planned(fmt.Sprintf("newest|T%d|p", i), model.FamilyFreshness, 1, false, TerminalStore))
	}
	for _, k := range []string{"count|C", "lacks|C|l|out|D", "count|Other"} {
		fam := model.FamilyVolume
		if strings.HasPrefix(k, "lacks") {
			fam = model.FamilyCoverage
		}
		plan.Measures = append(plan.Measures, planned(k, fam, 1, false, TerminalStore))
		last[k] = Measure{Key: k, State: oldState, AskedOn: today.Add(-7)}
	}
	keys := func(sel Selection) []string {
		var out []string
		for _, p := range sel.Picked {
			out = append(out, p.Key)
		}
		return out
	}
	base := SelectIn{Plan: plan, Last: last, State: newState, AsOf: today, Max: 4}
	require.NotContains(t, keys(Select(base)), "count|C", "measured keys wait for the ones never measured")
	base.Guarded = map[string]bool{"count|C": true, "lacks|C|l|out|D": true}
	require.ElementsMatch(t, []string{"count|C", "lacks|C|l|out|D"}, keys(Select(base))[:2])
	base.Open = map[string]bool{IdentityOf("newest|T3|p"): true}
	got := keys(Select(base))
	require.Equal(t, "newest|T3|p", got[0], "an open finding still goes first")
	require.Contains(t, got[:3], "count|C")
	// a key read on this very state needs no guard
	base.Last = map[string]Measure{"count|C": {Key: "count|C", State: newState, AskedOn: today}}
	require.NotContains(t, keys(Select(base)), "count|C")
}

// A mapping change on a large type guards every key of it: more guarded keys than a run holds read ahead of the
// rotation only up to half a run, so the keys never measured and the totals of the types with open findings still go.
func TestGuardedKeysCannotFillARun(t *testing.T) {
	var plan Plan
	last := map[string]Measure{}
	guarded := map[string]bool{}
	for i := 0; i < 60; i++ {
		k := fmt.Sprintf("count|G%02d", i)
		plan.Measures = append(plan.Measures, planned(k, model.FamilyVolume, 1, false, TerminalStore))
		last[k] = Measure{Key: k, State: oldState, AskedOn: today.Add(-7)}
		guarded[k] = true
	}
	var fresh []string
	for i := 0; i < 6; i++ {
		k := fmt.Sprintf("newest|N%d|p", i)
		plan.Measures = append(plan.Measures, planned(k, model.FamilyFreshness, 1, false, TerminalStore))
		fresh = append(fresh, k)
	}
	got := map[string]bool{}
	sel := Select(SelectIn{Plan: plan, Last: last, Guarded: guarded, State: newState, AsOf: today, Max: 20})
	nGuarded := 0
	for _, p := range sel.Picked {
		got[p.Key] = true
		if guarded[p.Key] {
			nGuarded++
		}
	}
	require.Len(t, sel.Picked, 20)
	for _, k := range fresh {
		require.True(t, got[k], "%s: a key never measured is not starved by guarded ones", k)
	}
	require.GreaterOrEqual(t, nGuarded, 10, "guarded keys still go ahead of measured ones")
}

// The windows of a cohort are measures of their own and the bound of 3 cohort keys counts cohorts, whole: the first
// three cohorts' windows are picked, the others skipped for budget, and a cohort is never cut in the middle.
func TestCohortBoundCountsCohortsNotWindows(t *testing.T) {
	var ms []Planned
	for _, now := range []string{"has:a", "has:b", "has:c", "has:d", "has:e"} {
		for year := 2020; year < 2026; year++ {
			ms = append(ms, planned(fmt.Sprintf("cohort|T|born|year|%s|%d-01-01", now, year), model.FamilyCohort, 1, false, TerminalStore))
		}
	}
	sel := Select(SelectIn{Plan: Plan{Measures: ms}})
	require.Len(t, sel.Picked, 18)
	cohorts := map[string]int{}
	for _, p := range sel.Picked {
		c, _ := CohortOf(p.Key)
		cohorts[c]++
	}
	require.Equal(t, map[string]int{
		"cohort|T|born|year|has:a": 6, "cohort|T|born|year|has:b": 6, "cohort|T|born|year|has:c": 6,
	}, cohorts)
	require.Len(t, sel.Skipped, 12)
	for _, b := range sel.Batches {
		require.LessOrEqual(t, len(b), MaxStoreBatch)
	}
}

// The quarterly reads follow the dates of the cohorts that were read, whatever the number of windows each was read in.
func TestHistoryKeysNameTheDateOfACohortReadByWindows(t *testing.T) {
	from, n := "2021-10-01", 60
	labels := append([]string{"before"}, monthLabels(from, n)...)
	key := "series|Co|born|month|count"
	cur := map[string]Measure{key: measure(key, model.FamilyLongTrend, []string{"Co"}, seriesAnswer(GrainMonth, from, monthEnd(from, n), labels, append([]int{50}, repeat(14, n)...), 0), newState, today)}
	var ms []Planned
	for year := 2020; year < 2026; year++ {
		w := planned(fmt.Sprintf("cohort|Co|other|year|has:raised:out:Round|%d-01-01", year), model.FamilyCohort, 1, false, TerminalStore)
		ms = append(ms, w)
		cur[w.Key] = measure(w.Key, model.FamilyCohort, []string{"Co"}, countAnswer(1), newState, today)
	}
	require.Equal(t, []string{"series|Co|born|quarter|count"}, HistoryKeys(cur, ms), "a date with no series of its own to read the quarters of is not named")
	delete(cur, key)
	require.Empty(t, HistoryKeys(cur, ms))
	cur[key] = measure(key, model.FamilyLongTrend, []string{"Co"}, seriesAnswer(GrainMonth, from, monthEnd(from, n), labels, append([]int{50}, repeat(14, n)...), 0), newState, today)
	for year := 2020; year < 2026; year++ {
		w := planned(fmt.Sprintf("cohort|Co|born|year|has:raised:out:Round|%d-01-01", year), model.FamilyCohort, 1, false, TerminalStore)
		ms = append(ms, w)
		cur[w.Key] = measure(w.Key, model.FamilyCohort, []string{"Co"}, countAnswer(1), newState, today)
	}
	require.Equal(t, []string{"series|Co|born|quarter|count"}, HistoryKeys(cur, ms), "once, not once a window")
	require.Len(t, HistoryKeys(cur, ms[len(ms)-6:]), 1)
}
