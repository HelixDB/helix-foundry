package foundryfindingsworker

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// segmentsRun is a run whose plan states sources of `gaps` source gaps, long type names making each of the keys the
// run plans for them `width` bytes or so; the engine plans the first key of each `measures` read it is asked.
func segmentsRun(t *testing.T, gaps, width int) (*fixture, *runCtx, []string) {
	t.Helper()
	fx := newFixture(t)
	rc := fx.rcFor()
	rc.load = loadRef{WorkspaceID: wsID, OntologyID: ontID, LoadID: loadID}
	rc.state = findings.LoadState{LoadID: fx.db.state.LoadID, Rev: fx.db.state.Rev}
	rc.rd = &background{client: fx.read, db: fx.db, load: rc.load, state: rc.state, asked: rc.asked}
	rc.adhocKeys, rc.adhocShapes = map[string]bool{}, map[string]bool{}
	for i := range gaps {
		ty := fmt.Sprintf("T%04d%s", i, strings.Repeat("x", width))
		rc.plan.Measures = append(rc.plan.Measures, findings.Planned{Key: "gap|" + ty + "|src_a|src_b", Family: model.FamilySourceGap})
	}
	fx.read.answerFn = func(item string) (string, bool) {
		var read struct {
			Measures struct{ Keys []string }
		}
		if err := json.Unmarshal([]byte(item), &read); err != nil || len(read.Measures.Keys) == 0 {
			return countAnswer(1), strings.HasPrefix(item, `{"query":`)
		}
		return fmt.Sprintf(`{"kind":"measures","measures":[{"measure_key":%q,"identity":%q,"family":"source_gap","types":[],"query":%s,"more":[],"terminal":"store","time_dependent":false,"sources":[],"requests":1,"basis":"b"}],"preds":[],"fills":{},"ends":{},"left_out":0,"refused":[]}`,
			read.Measures.Keys[0], read.Measures.Keys[0], countQuery("Invoice", read.Measures.Keys[0])), true
	}
	return fx, rc, findings.StatedKeys(rc.plan.Measures)
}

// measuresAsked are the keys each `measures` read of the run asked, and the bytes of the read as it was sent.
func measuresAsked(t *testing.T, fx *fixture) (reads [][]string, sizes []int) {
	t.Helper()
	for _, c := range fx.read.calls {
		for _, it := range c.Items {
			if !strings.HasPrefix(it, `{"measures":`) {
				continue
			}
			var read struct {
				Measures struct{ Keys []string }
			}
			require.NoError(t, json.Unmarshal([]byte(it), &read))
			reads = append(reads, read.Measures.Keys)
			sizes = append(sizes, len(it)+2) // the call's array
		}
	}
	return reads, sizes
}

// The keys of a fund's second run, past the size of a read, are asked once each, in order, in reads within both limits.
func TestSegmentsAskManyKeysInSeveralReads(t *testing.T) {
	fx, rc, planned := segmentsRun(t, 600, 60)
	require.Greater(t, len(planned), ontologyagent.MaxMeasureKeys)
	require.Greater(t, len(strings.Join(planned[:ontologyagent.MaxMeasureKeys], `","`)), ontologyagent.MaxReadsBytes)

	sel, byKey := findings.Selection{}, map[string]findings.Planned{}
	require.NoError(t, rc.segments(t.Context(), nil, map[string]findings.Measure{}, byKey, &sel))

	reads, sizes := measuresAsked(t, fx)
	require.Greater(t, len(reads), 1)
	var asked []string
	for i, keys := range reads {
		assert.LessOrEqual(t, len(keys), ontologyagent.MaxMeasureKeys)
		assert.LessOrEqual(t, sizes[i], ontologyagent.MaxReadsBytes)
		asked = append(asked, keys...)
	}
	assert.Equal(t, planned[:ontologyagent.MaxMeasureKeys], asked, "each planned key once, in order")
	assert.Len(t, rc.adhocKeys, ontologyagent.MaxMeasureKeys)
	for _, keys := range reads {
		assert.Contains(t, byKey, keys[0], "the plan of every read is merged")
	}
	assert.Equal(t, uint32(len(sel.Picked)), rc.rd.Requests(), "every read counts against the day's requests as a call does")
}

func TestSegmentsAskFewKeysInOneRead(t *testing.T) {
	fx, rc, planned := segmentsRun(t, 3, 5)
	require.Len(t, planned, 6)
	require.NoError(t, rc.segments(t.Context(), nil, map[string]findings.Measure{}, map[string]findings.Planned{}, &findings.Selection{}))
	reads, _ := measuresAsked(t, fx)
	assert.Equal(t, [][]string{planned}, reads)
}

func TestSegmentsWithNoKeysAskNothing(t *testing.T) {
	fx, rc, _ := segmentsRun(t, 0, 5)
	require.NoError(t, rc.segments(t.Context(), nil, map[string]findings.Measure{}, map[string]findings.Planned{}, &findings.Selection{}))
	assert.Zero(t, fx.read.callCount())
}

// A read that is refused leaves its keys out and the others are asked on; a load that moved or a database that is
// paused ends the run with no read after.
func TestSegmentsReadsThatFailOnTheSecondBatch(t *testing.T) {
	t.Run("a refusal leaves that read's keys out", func(t *testing.T) {
		fx, rc, _ := segmentsRun(t, 600, 200)
		fx.read.failCall[2] = status.Error(codes.InvalidArgument, "not a read")
		byKey := map[string]findings.Planned{}
		require.NoError(t, rc.segments(t.Context(), nil, map[string]findings.Measure{}, byKey, &findings.Selection{}))
		reads, _ := measuresAsked(t, fx)
		require.Greater(t, len(reads), 2, "the reads after the refused one are asked")
		assert.Contains(t, byKey, reads[0][0])
		assert.NotContains(t, byKey, reads[1][0])
		assert.Contains(t, byKey, reads[2][0])
	})
	t.Run("a load that moved ends the run", func(t *testing.T) {
		fx, rc, _ := segmentsRun(t, 600, 200)
		fx.db.stateAt = map[int]model.FoundryFindingsLoadState{3: {LoadID: fx.db.state.LoadID, Rev: fx.db.state.Rev + 1}}
		err := rc.segments(t.Context(), nil, map[string]findings.Measure{}, map[string]findings.Planned{}, &findings.Selection{})
		assert.ErrorIs(t, err, ErrStale)
		reads, _ := measuresAsked(t, fx)
		assert.Len(t, reads, 1, "nothing is asked of a load that moved")
	})
	t.Run("a paused database ends the run", func(t *testing.T) {
		fx, rc, _ := segmentsRun(t, 600, 200)
		fx.read.failCall[2] = status.Error(codes.FailedPrecondition, "paused")
		err := rc.segments(t.Context(), nil, map[string]findings.Measure{}, map[string]findings.Planned{}, &findings.Selection{})
		var stop *stopErr
		require.ErrorAs(t, err, &stop)
		assert.Equal(t, model.FoundryFindingsPaused, stop.status)
		reads, _ := measuresAsked(t, fx)
		assert.Len(t, reads, 2)
	})
}

// segmentWorld is `types` types of two date props each, measured with their five windows and the values of a prop
// of five values: the segmented windows are 25 keys of a (type, date prop), 50 of a type.
func segmentWorld(t *testing.T, types int) (fx *fixture, rc *runCtx, windows map[string]findings.Measure, all []string) {
	t.Helper()
	fx, rc, _ = segmentsRun(t, 0, 5)
	fx.read.answerFn = func(item string) (string, bool) {
		var read struct {
			Measures struct{ Keys []string }
		}
		if err := json.Unmarshal([]byte(item), &read); err != nil || len(read.Measures.Keys) == 0 {
			return countAnswer(1), strings.HasPrefix(item, `{"query":`)
		}
		var ms []string
		for _, k := range read.Measures.Keys {
			ms = append(ms, fmt.Sprintf(`{"measure_key":%q,"identity":%q,"family":"segment_trend","types":["Invoice"],"query":%s,"more":[],"terminal":"store","time_dependent":false,"sources":[],"requests":1,"basis":"b"}`,
				k, k, countQuery("Invoice", k)))
		}
		return `{"kind":"measures","measures":[` + strings.Join(ms, ",") + `],"preds":[],"fills":{},"ends":{},"left_out":0,"refused":[]}`, true
	}
	windows = map[string]findings.Measure{}
	groups := `{"kind":"query","query_echo":{},"result":{"kind":"group_count","groups":[{"value":"a","count":9},{"value":"b","count":8},{"value":"c","count":7},{"value":"d","count":6},{"value":"e","count":5}],"total_groups":5},"stats":{"matched":1,"patterns":1,"terminal":"store"}}`
	for i := range types {
		ty := fmt.Sprintf("Ty%02d", i)
		windows["values|"+ty+"|kind"] = findings.Measure{Key: "values|" + ty + "|kind", Family: model.FamilyMix, Types: []string{ty}, Outcome: findings.Answered{Answer: json.RawMessage(groups)}}
		for _, prop := range []string{"made_on", "ended_on"} {
			for _, back := range []string{"0", "1", "2", "3", "364"} {
				key := "window|" + ty + "|" + prop + "|" + back
				windows[key] = findings.Measure{Key: key, Family: model.FamilyTrend, Types: []string{ty}, Outcome: findings.Answered{Answer: json.RawMessage(countAnswer(10))}}
			}
		}
	}
	windowKeys, _ := findings.SegmentKeys(windows)
	require.Len(t, windowKeys, types*50)
	return fx, rc, windows, windowKeys
}

// A window whose total shows a change gets its segments read first on the new load, whatever else was never measured,
// and the others keep their own limit, so they are not starved. The totals equal the stored ones: the change is within the load.
func TestSegmentsOfAWindowWhoseTotalMovedAreReadFirst(t *testing.T) {
	fx, rc, windows, all := segmentWorld(t, 10)
	require.Greater(t, len(all), maxSegmentKeys)
	last, fresh := map[string]findings.Measure{}, map[string]findings.Measure{}
	old := findings.LoadState{LoadID: "01OLDLOAD00000000000000AAA", Rev: 1}
	for k, m := range windows {
		m.State = old
		last[k] = m
		m.State = rc.state
		fresh[k] = m
	}
	// Ty07's ended_on current window is 3 times its priors; the segments of its windows were measured on an older
	// load, the rest never were
	const moved = "Ty07|ended_on"
	for _, m := range []map[string]findings.Measure{last, fresh} {
		k := "window|Ty07|ended_on|0"
		w := m[k]
		w.Outcome = findings.Answered{Answer: json.RawMessage(countAnswer(30))}
		m[k] = w
	}
	for _, k := range all {
		if seg, _ := findings.ParseSegmented(k); strings.Contains(seg.Of, moved) {
			last[k] = findings.Measure{Key: k, Family: model.FamilySegmentTrend, State: old, Outcome: findings.Answered{Answer: json.RawMessage(countAnswer(1))}}
		}
	}
	sel, byKey := findings.Selection{}, map[string]findings.Planned{}
	require.NoError(t, rc.segments(t.Context(), last, fresh, byKey, &sel))

	require.Len(t, sel.Picked, maxSegmentKeys, "the moved total's 25 segments and the others, within the one limit")
	isMoved := func(k string) bool {
		seg, ok := findings.ParseSegmented(k)
		return ok && strings.HasPrefix(seg.Of, "window|Ty07|ended_on|")
	}
	var first []string
	for _, p := range sel.Picked {
		if isMoved(p.Key) {
			first = append(first, p.Key)
		}
	}
	assert.ElementsMatch(t, first, slices.DeleteFunc(slices.Clone(all), func(k string) bool { return !strings.Contains(k, "window%7CTy07%7Cended_on%7C") }), "every segment of the moved total is read")
	for _, p := range sel.Picked[:3] {
		assert.True(t, isMoved(p.Key), "%s is read before the segments of totals that did not move", p.Key)
	}
	reads, sizes := measuresAsked(t, fx)
	for i, keys := range reads {
		assert.LessOrEqual(t, len(keys), ontologyagent.MaxMeasureKeys)
		assert.LessOrEqual(t, sizes[i], ontologyagent.MaxReadsBytes)
	}
}

// When many totals show a change their segments take the run's limit but for a reserve, which is interleaved with them,
// so a run ended early by the request allowance has read some of the others and they do not starve.
func TestSegmentsOfMovedTotalsLeaveAReserveForTheOthers(t *testing.T) {
	_, rc, windows, all := segmentWorld(t, 10)
	last, fresh := map[string]findings.Measure{}, map[string]findings.Measure{}
	for k, m := range windows {
		m.State = findings.LoadState{LoadID: "01OLDLOAD00000000000000AAA", Rev: 1}
		last[k] = m
		m.State = rc.state
		fresh[k] = m
	}
	for i := range 10 { // ended_on of every type tripled: 250 keys that moved, 250 that did not
		k := fmt.Sprintf("window|Ty%02d|ended_on|0", i)
		m := fresh[k]
		m.Outcome = findings.Answered{Answer: json.RawMessage(countAnswer(30))}
		fresh[k] = m
	}
	require.Len(t, all, 500)
	sel := findings.Selection{}
	require.NoError(t, rc.segments(t.Context(), last, fresh, map[string]findings.Planned{}, &sel))
	require.Len(t, sel.Picked, maxSegmentKeys)
	moved := func(k string) bool { return strings.Contains(k, "ended_on") }
	var nMoved int
	for i, p := range sel.Picked {
		if moved(p.Key) {
			nMoved++
		}
		if i < 40 {
			assert.Equal(t, i%4 != 3, moved(p.Key), "three moved, then one other: %d %s", i, p.Key)
		}
	}
	assert.Equal(t, maxSegmentKeys-segmentReserve, nMoved)
}

// Windows of a total that shows a change come first in the keys asked, so the limit of keys in a run cuts the others.
func TestMovedWindowsAreAskedBeforeTheKeyLimit(t *testing.T) {
	fx, rc, windows, all := segmentWorld(t, 25)
	require.Greater(t, len(all), ontologyagent.MaxMeasureKeys)
	last, fresh := map[string]findings.Measure{}, map[string]findings.Measure{}
	for k, m := range windows {
		m.State = findings.LoadState{LoadID: "01OLDLOAD00000000000000AAA", Rev: 1}
		last[k] = m
		m.State = rc.state
		fresh[k] = m
	}
	const lastType = "window|Ty24|ended_on|0"
	m := fresh[lastType]
	m.Outcome = findings.Answered{Answer: json.RawMessage(countAnswer(40))}
	fresh[lastType] = m
	require.NoError(t, rc.segments(t.Context(), last, fresh, map[string]findings.Planned{}, &findings.Selection{}))
	reads, _ := measuresAsked(t, fx)
	var asked []string
	for _, keys := range reads {
		asked = append(asked, keys...)
	}
	assert.Len(t, asked, ontologyagent.MaxMeasureKeys)
	for _, k := range all {
		if strings.Contains(k, "window%7CTy24%7Cended_on%7C") {
			assert.Contains(t, asked, k, "the last type's moved windows are asked although they sort after the limit")
		}
	}
}

// With nothing moved the keys never measured go first, so a run goes on where the last stopped and every key is
// reached over runs.
func TestSegmentRotationReachesEveryKeyWhenNothingMoved(t *testing.T) {
	_, rc, _, all := segmentWorld(t, 10)
	var planned []findings.Planned
	for _, k := range all {
		planned = append(planned, findings.Planned{Key: k, Family: model.FamilySegmentTrend})
	}
	last := map[string]findings.Measure{}
	for run := 0; run < 3; run++ {
		fresh := min(maxSegmentKeys, len(all)-len(last))
		for i, p := range segmentOrder(planned, last, nil, rc.state, map[string]bool{})[:maxSegmentKeys] {
			if i < fresh {
				assert.NotContains(t, last, p.Key, "run %d reads the keys it has not read before first", run)
			}
			last[p.Key] = findings.Measure{Key: p.Key, State: rc.state}
		}
	}
	assert.Len(t, last, len(all))
}

// A total that shows a change gets the values of its type's props on this load before its segments are planned, so the
// change is retargeted from one load; the values a run read already are not read again.
func TestValuesOfAMovedTotalsTypeAreReadOnTheLoadItMovedOn(t *testing.T) {
	_, rc, windows, _ := segmentWorld(t, 2)
	fresh := map[string]findings.Measure{}
	for k, m := range windows {
		if !strings.HasPrefix(k, "values|") {
			m.State = rc.state
			fresh[k] = m
		}
	}
	w := fresh["window|Ty01|ended_on|0"]
	w.Outcome = findings.Answered{Answer: json.RawMessage(countAnswer(30))}
	fresh["window|Ty01|ended_on|0"] = w
	for _, ty := range []string{"Ty00", "Ty01"} {
		rc.plan.Measures = append(rc.plan.Measures, findings.Planned{Key: "values|" + ty + "|kind", Identity: "values|" + ty + "|kind", Family: model.FamilyMix, Types: []string{ty}, Query: json.RawMessage(countQuery("Invoice", ty)), Terminal: findings.TerminalStore})
	}
	sel := findings.Selection{}
	require.NoError(t, rc.segments(t.Context(), map[string]findings.Measure{}, fresh, map[string]findings.Planned{}, &sel))
	assert.Contains(t, fresh, "values|Ty01|kind", "the moved total's type has its values read on this load")
	assert.NotContains(t, fresh, "values|Ty00|kind", "a type whose totals did not move has none read for it")
	require.NotEmpty(t, sel.Picked)
	assert.Equal(t, "values|Ty01|kind", sel.Picked[0].Key)
}

// wideValues is segmentWorld's catalogue planning the values of every type's prop, all measured on an older load, the
// older the lower the type's number: each of them is read by the segment stage or by no stage.
func wideValues(t *testing.T, types int) (fx *fixture, rc *runCtx, last map[string]findings.Measure) {
	t.Helper()
	fx, rc, windows, _ := segmentWorld(t, types)
	last = map[string]findings.Measure{}
	for k, m := range windows {
		m.State = findings.LoadState{LoadID: "01OLDLOAD00000000000000AAA", Rev: 1}
		last[k] = m
	}
	for i := range types {
		ty := fmt.Sprintf("Ty%02d", i)
		key := "values|" + ty + "|kind"
		rc.plan.Measures = append(rc.plan.Measures, findings.Planned{Key: key, Identity: key, Family: model.FamilyMix, Types: []string{ty}, Query: json.RawMessage(countQuery("Invoice", ty)), Terminal: findings.TerminalStore})
	}
	rc.open = map[string]bool{}
	return fx, rc, last
}

func valuesOf(picked []findings.Planned) (keys []string) {
	for _, p := range picked {
		if strings.HasPrefix(p.Key, "values|") {
			keys = append(keys, p.Key)
		}
	}
	return keys
}

// The values of the props that have segments count inside the segment stage's limit with the segments: a catalogue
// with more of them than the limit reads the limit less its reserve, and the stage never reads more than the limit.
func TestSegmentValuesAreReadWithinTheStageLimit(t *testing.T) {
	_, rc, last := wideValues(t, 220)
	sel := findings.Selection{}
	require.NoError(t, rc.segments(t.Context(), last, map[string]findings.Measure{}, map[string]findings.Planned{}, &sel))
	assert.Equal(t, maxSegmentKeys-segmentReserve, len(valuesOf(sel.Picked)), "the values leave the windows their reserve")
	assert.Equal(t, maxSegmentKeys, len(sel.Picked), "values and windows are the stage's limit together")
	assert.Equal(t, len(sel.Picked), rc.cnt.Selected)
}

// Every values key is read within ceil(keys / (limit - reserve)) runs on new loads, the least recently read first, and
// none is read twice before all are read once.
func TestEverySegmentValuesKeyIsReadWithinKnownRuns(t *testing.T) {
	const types = 400
	_, rc, last := wideValues(t, types)
	perRun := maxSegmentKeys - segmentReserve
	runs := (types + perRun - 1) / perRun
	read := map[string]int{}
	for run := range runs {
		rc.state.Rev++
		fresh := map[string]findings.Measure{}
		sel := findings.Selection{}
		require.NoError(t, rc.segments(t.Context(), last, fresh, map[string]findings.Planned{}, &sel))
		require.LessOrEqual(t, len(sel.Picked), maxSegmentKeys, "run %d", run)
		for _, k := range valuesOf(sel.Picked) {
			read[k]++
			assert.Equal(t, 1, read[k], "%s is read again before every key was read once", k)
		}
		maps.Copy(last, fresh)
	}
	assert.Equal(t, types, len(read), "every values key is read within %d runs", runs)
}

// A type behind an open finding and a type whose total moved have their values read first, whichever was read
// last, so the segments of a change are retargeted on one load.
func TestSegmentValuesOfOpenAndMovedTypesComeFirst(t *testing.T) {
	_, rc, last := wideValues(t, 220)
	newer := findings.LoadState{LoadID: "01OLDLOAD00000000000000BBB", Rev: 2}
	for _, ty := range []string{"Ty218", "Ty219"} {
		m := last["values|"+ty+"|kind"]
		m.State = newer
		last["values|"+ty+"|kind"] = m
	}
	rc.open["values|Ty219|kind"] = true
	fresh := map[string]findings.Measure{}
	for _, back := range []string{"0", "1", "2", "3", "364"} {
		k := "window|Ty218|ended_on|" + back
		m := last[k]
		m.State = rc.state
		if back == "0" {
			m.Outcome = findings.Answered{Answer: json.RawMessage(countAnswer(30))}
		}
		fresh[k] = m
	}
	sel := findings.Selection{}
	require.NoError(t, rc.segments(t.Context(), last, fresh, map[string]findings.Planned{}, &sel))
	picked := valuesOf(sel.Picked)
	require.Equal(t, maxSegmentKeys-segmentReserve, len(picked))
	assert.Equal(t, []string{"values|Ty219|kind", "values|Ty218|kind"}, picked[:2], "the open type, then the moved one, ahead of the keys read longer ago")
}
