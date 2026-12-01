package foundryfindingsworker

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestRunSeqIsZeroUntilSomethingIsStored(t *testing.T) {
	day := findings.DayOf(testNow)
	assert.Equal(t, 0, runSeq(0, day))
	assert.Equal(t, 0, runSeq(0, day.Add(7)))
	assert.Equal(t, int(day), runSeq(1, day))
	assert.Equal(t, int(day)+7, runSeq(300, day.Add(7)))
}

// widerThanARun is a catalogue of 270 keys in four families, which a run (200) cannot all read: 100 volumes, 80
// spreads, 30 yearly series and 60 hubs. The asked day, 2026-10-27, rotates the family start to the long series, 13 of
// 17: a run that follows the day cuts the spreads.
func widerThanARun(t *testing.T) *fixture {
	fx := newFixture(t)
	add := func(n int, family, keyFmt string) {
		for i := 0; i < n; i++ {
			ty := fmt.Sprintf("T%03d", i)
			key := fmt.Sprintf(keyFmt, ty)
			fx.measure(planEntry{key: key, family: family, types: []string{ty}, query: countQuery(ty, key), answer: countAnswer(400)})
		}
	}
	add(100, "volume", "count|%s")
	add(80, "outlier", "spread|%s|amount|status")
	add(30, "long_trend", "series|%s|created_at|month|count")
	add(60, "hub", "hub|%s|owner")
	return fx
}

func readKeys(t *testing.T, fx *fixture) map[string]int {
	t.Helper()
	require.Len(t, fx.db.saved, 1)
	byFamily := map[string]int{}
	for _, m := range fx.db.saved[0].Measures {
		byFamily[string(m.Family)]++
	}
	return byFamily
}

// The first run of an ontology reads a catalogue from its first family, the plan's order, whatever day it is asked on:
// the 80 spreads are read, the long series wait for the next run.
func TestTheFirstRunReadsTheCatalogueFromTheFirstFamily(t *testing.T) {
	fx := widerThanARun(t)
	end := fx.run(model.FoundryFindingsFull)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	var c counts
	require.NoError(t, json.Unmarshal(end.Counts, &c))
	assert.Equal(t, 270, c.Planned)
	assert.Equal(t, findings.MaxMeasuresPerRun, c.Selected)
	assert.Equal(t, map[string]int{"volume": 100, "outlier": 80, "hub": 20}, readKeys(t, fx))
	for _, call := range fx.read.calls {
		for _, item := range call.Items {
			assert.False(t, strings.Contains(item, `"series|`), "no long series in the first run")
		}
	}
}

// A run after it goes on where it stopped: what was not measured comes first, from the day's rotation.
func TestTheRunAfterTheFirstGoesOnWithWhatWasNotMeasured(t *testing.T) {
	fx := widerThanARun(t)
	require.Equal(t, model.FoundryFindingsPublished, fx.run(model.FoundryFindingsFull).Status)
	fx.db.measures = map[string]model.FoundryFindingsMeasurePair{}
	for _, m := range fx.db.saved[0].Measures {
		fx.db.measures[m.Key] = model.FoundryFindingsMeasurePair{Current: m}
	}
	fx.db.saved = nil
	fx.db.state.Rev++
	end := fx.run(model.FoundryFindingsFull)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	got := readKeys(t, fx)
	assert.Equal(t, 40, got["hub"], "every hub the first run left")
	assert.GreaterOrEqual(t, got["long_trend"], 30, "every long series")
	assert.Equal(t, 100, got["volume"])
	assert.Less(t, got["outlier"], 80, "the spreads read the first time wait their turn")
}

// The values that name a type's segments are read on the load that reads its windows, so a segment's finding rests on
// one load: the catalogue's 10 shares a run leave the values of the other props where an earlier load left them, and the
// segment stage reads those it needs.
func TestTheValuesOfWindowedTypesAreReadOnTheLoadOfTheirWindows(t *testing.T) {
	fx := newFixture(t)
	values := `{"kind":"query","query_echo":{},"result":{"kind":"group_count","groups":[{"value":"a","count":90},{"value":"b","count":30}],"total_groups":2},"stats":{"matched":0,"patterns":0,"terminal":"store"}}`
	var keys []string
	for i := range 8 {
		ty := fmt.Sprintf("T%d", i)
		for _, back := range []string{"0", "1", "2", "3", "364"} {
			key := "window|" + ty + "|made_on|" + back
			fx.measure(planEntry{key: key, family: "trend", types: []string{ty}, query: countQuery(ty, key), answer: countAnswer(40)})
		}
		for _, prop := range []string{"kind", "tier"} {
			key := "values|" + ty + "|" + prop
			fx.measure(planEntry{key: key, family: "mix", types: []string{ty}, query: countQuery(ty, key), answer: values})
			fx.storedMeasure(key, values, oldState, testNow.AddDate(0, 0, -7))
			keys = append(keys, key)
		}
	}
	end := fx.run(model.FoundryFindingsFull)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	require.Len(t, fx.db.saved, 1)
	rev := map[string]uint64{}
	for _, m := range fx.db.saved[0].Measures {
		rev[m.Key] = m.LoadRev
	}
	for _, key := range keys {
		assert.Equal(t, fx.db.state.Rev, rev[key], "%s is read on this load", key)
	}
}
