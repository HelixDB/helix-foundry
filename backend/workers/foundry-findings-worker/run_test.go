package foundryfindingsworker

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestFullRunPublishesWithNoAIProvider(t *testing.T) {
	fx := breaksFixture(t)
	end := fx.run(model.FoundryFindingsFull)

	assert.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	require.Len(t, fx.db.saved, 1, "the measures are saved once")
	assert.Len(t, fx.db.saved[0].Measures, 2)
	assert.Equal(t, 2, len(fx.db.saved[0].Planned))

	written := fx.db.written()
	require.Len(t, written, 1, "the breaks insight")
	for _, w := range written {
		assert.Equal(t, model.FindingInsight, w.Kind)
		assert.Equal(t, model.FamilyBreaks, w.Family)
		assert.Equal(t, model.TabHealth, w.Tab)
		assert.Equal(t, model.OriginDetector, w.Origin)
		seen, ok := w.Event.(findings.Seen)
		require.True(t, ok)
		assert.IsType(t, findings.Opens{}, seen.Strength)
		var proof json.RawMessage = w.Proof
		_, err := findings.ParseProof(proof)
		require.NoError(t, err, "the stored proof reads back")
	}
	// The model half is a clean skip with a reason.
	require.NotNil(t, end.Agent)
	assert.Equal(t, model.FoundryFindingsAgentPaused, *end.Agent)
	assert.Equal(t, reasonNotConfigured, end.AgentReason)

	// Every read went on the background lane, asked on the run's day.
	for _, c := range fx.read.calls {
		assert.Equal(t, foundryreadv1.ReadLane_READ_LANE_BACKGROUND, c.Lane)
		assert.Equal(t, "2026-10-27", c.Asked)
	}
	assert.Greater(t, end.HelixRequests, uint32(0))
	assert.Contains(t, string(end.Counts), `"opened":1`)
}

func TestRunRecordsTheCounts(t *testing.T) {
	fx := breaksFixture(t)
	end := fx.run(model.FoundryFindingsFull)
	var c counts
	require.NoError(t, json.Unmarshal(end.Counts, &c))
	assert.Equal(t, 2, c.Planned)
	assert.Equal(t, 2, c.Selected)
	assert.Equal(t, 2, c.Answered)
	assert.Equal(t, 1, c.Verified)
	assert.Equal(t, 1, c.Opened)
}

// The segmented windows of a measured prop's top values are planned by their keys, read and saved with the run.
func TestSegmentedWindowsArePlannedFromTheValuesMeasured(t *testing.T) {
	fx := newFixture(t)
	for _, back := range []string{"0", "1", "2", "3", "364"} {
		key := "window|Invoice|issued_on|" + back
		fx.measure(planEntry{key: key, family: "trend", types: []string{"Invoice"}, query: countQuery("Invoice", key), answer: countAnswer(40)})
	}
	values := `{"kind":"query","query_echo":{},"result":{"kind":"group_count","groups":[{"value":"paid","count":90},{"value":"overdue","count":30}],"total_groups":2},"stats":{"matched":0,"patterns":0,"terminal":"store"}}`
	fx.measure(planEntry{key: "values|Invoice|status", family: "mix", types: []string{"Invoice"}, query: countQuery("Invoice", "values"), answer: values})
	for _, back := range []string{"0", "1", "2", "3", "364"} {
		key := "segmented|window%7CInvoice%7Cissued_on%7C" + back + "|status|overdue"
		fx.measure(planEntry{key: key, family: "segment_trend", types: []string{"Invoice"}, query: countQuery("Invoice", key), answer: countAnswer(12), segment: true})
	}
	end := fx.run(model.FoundryFindingsFull)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	require.Len(t, fx.db.saved, 1)
	var keys []string
	for _, m := range fx.db.saved[0].Measures {
		keys = append(keys, m.Key)
	}
	assert.Contains(t, keys, "segmented|window%7CInvoice%7Cissued_on%7C0|status|overdue")
	assert.Contains(t, keys, "segmented|window%7CInvoice%7Cissued_on%7C364|status|overdue")
	assert.Len(t, keys, 11, "the six measured of the catalogue and the five segmented windows")
	assert.Contains(t, fx.db.saved[0].Planned, "segmented|window%7CInvoice%7Cissued_on%7C0|status|overdue")
	assert.Contains(t, fx.db.saved[0].Planned, "segmented|window%7CInvoice%7Cissued_on%7C0|status|paid", "a window not read this run is still planned, so the store keeps its row")
}

// A type's volume series is segmented by the top values of its props, planned by their keys (the engine files them under
// segment_trend, the run keeps them as long trends), at most MaxSegmentSeries read a run, all of them planned.
func TestSegmentedSeriesAreSharesOfTheVolumeSeriesAndBoundedPerRun(t *testing.T) {
	fx := newFixture(t)
	series := `{"kind":"query","query_echo":{},"result":{"kind":"group_count","groups":[{"value":"2026-09","count":30}],"total_groups":1},"stats":{"matched":0,"patterns":0,"terminal":"store"}}`
	base := "series|Ticket|opened_on|month|count"
	fx.measure(planEntry{key: base, family: "long_trend", types: []string{"Ticket"}, query: countQuery("Ticket", "series"), answer: series})
	days := `{"kind":"query","query_echo":{},"result":{"kind":"fold","total":{"values":30,"results":{"count":30}},"groups":[{"key":"2026-09-01","values":30,"results":{"count":30}}],"total_groups":1},"stats":{"matched":0,"patterns":0,"terminal":"store"}}`
	fx.reads[compact(`{"query":`+string(jsonOf(dayCountsQuery("Ticket", "opened_on")))+`}`)] = days
	var planned []string
	for _, prop := range []string{"queue", "severity", "team"} {
		values := fmt.Sprintf(`{"kind":"query","query_echo":{},"result":{"kind":"group_count","groups":[%s],"total_groups":6},"stats":{"matched":0,"patterns":0,"terminal":"store"}}`,
			`{"value":"a","count":9},{"value":"b","count":8},{"value":"c","count":7},{"value":"d","count":6},{"value":"e","count":5},{"value":"f","count":4}`)
		fx.measure(planEntry{key: "values|Ticket|" + prop, family: "mix", types: []string{"Ticket"}, query: countQuery("Ticket", "values"+prop), answer: values})
		for _, v := range []string{"a", "b", "c", "d", "e"} {
			key := "segmented|series%7CTicket%7Copened_on%7Cmonth%7Ccount|" + prop + "|" + v
			fx.measure(planEntry{key: key, family: "segment_trend", types: []string{"Ticket"}, query: countQuery("Ticket", key), answer: series, segment: true})
			planned = append(planned, key)
		}
	}
	end := fx.run(model.FoundryFindingsFull)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	require.Len(t, fx.db.saved, 1)
	var shares int
	for _, m := range fx.db.saved[0].Measures {
		if findings.KeyParts(m.Key)[0] == "segmented" {
			shares++
			assert.Equal(t, model.FamilyLongTrend, m.Family, m.Key)
		}
	}
	assert.Equal(t, findings.MaxSegmentSeries, shares, "the shares read in a run")
	for _, key := range planned {
		assert.Contains(t, fx.db.saved[0].Planned, key, "every share is planned, so the store keeps its row")
	}
}

// A type's volume series that holds rows before its window is also read by the quarter, planned by its key, as a long
// trend the run keeps; the monthly one is still the one in the catalogue.
func TestVolumeSeriesWithRowsBeforeItsWindowIsAlsoReadByTheQuarter(t *testing.T) {
	fx := newFixture(t)
	series := `{"kind":"query","query_echo":{},"result":{"kind":"group_count","groups":[{"value":"before","count":225},{"value":"2026-09","count":30}],"total_groups":2},"stats":{"matched":0,"patterns":0,"terminal":"store"}}`
	quarters := `{"kind":"query","query_echo":{},"result":{"kind":"group_count","groups":[{"value":"2019-Q3","count":24},{"value":"2026-Q3","count":42}],"total_groups":2},"stats":{"matched":0,"patterns":0,"terminal":"store"}}`
	fx.measure(planEntry{key: "series|Ticket|opened_on|month|count", family: "long_trend", types: []string{"Ticket"}, query: countQuery("Ticket", "series"), answer: series})
	fx.measure(planEntry{key: "series|Ticket|opened_on|quarter|count", family: "long_trend", types: []string{"Ticket"}, query: countQuery("Ticket", "quarter"), answer: quarters, segment: true})
	days := `{"kind":"query","query_echo":{},"result":{"kind":"fold","total":{"values":30,"results":{"count":30}},"groups":[{"key":"2026-09-01","values":30,"results":{"count":30}}],"total_groups":1},"stats":{"matched":0,"patterns":0,"terminal":"store"}}`
	fx.reads[compact(`{"query":`+string(jsonOf(dayCountsQuery("Ticket", "opened_on")))+`}`)] = days
	end := fx.run(model.FoundryFindingsFull)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	require.Len(t, fx.db.saved, 1)
	var got []string
	for _, m := range fx.db.saved[0].Measures {
		if findings.KeyParts(m.Key)[0] == "series" {
			got = append(got, m.Key)
			assert.Equal(t, model.FamilyLongTrend, m.Family, m.Key)
		}
	}
	assert.ElementsMatch(t, []string{"series|Ticket|opened_on|month|count", "series|Ticket|opened_on|quarter|count"}, got)
	assert.Contains(t, fx.db.saved[0].Planned, "series|Ticket|opened_on|quarter|count", "planned, so the store keeps its row")
}

// The counts of the source gaps come first, then the windows behind open findings, then those no run has measured,
// then those of an older load: the same first keys every run would never reach the others.
func TestSegmentedWindowsGoToTheKeysNeverMeasured(t *testing.T) {
	cur, old := findings.LoadState{LoadID: "l2", Rev: 2}, findings.LoadState{LoadID: "l1", Rev: 1}
	last := map[string]findings.Measure{"a": {State: cur}, "c": {State: cur}, "e": {State: old}, "f": {State: cur}}
	planned := []findings.Planned{{Key: "a"}, {Key: "b"}, {Key: "c"}, {Key: "d"}, {Key: "e"}, {Key: "f", Identity: "open"}, {Key: "g", Family: model.FamilySourceGap}}
	keys := func(ps []findings.Planned) []string {
		var out []string
		for _, p := range segmentOrder(ps, last, map[string]bool{"open": true}, cur, nil) {
			out = append(out, p.Key)
		}
		return out
	}
	assert.Equal(t, []string{"g", "f", "b", "d", "e", "a", "c"}, keys(planned))
}

// A finding on a segment's windows holds the segment, not one window of it: every window of the segment is read first
// each run, or the finding's measure goes stale on the load the replay checks.
func TestSegmentsBehindAnOpenSegmentFindingGoFirst(t *testing.T) {
	cur := findings.LoadState{LoadID: "l2", Rev: 2}
	key := func(back, value string) string {
		return "segmented|window%7CInvoice%7Cissued_on%7C" + back + "|status|" + value
	}
	planned := []findings.Planned{{Key: key("0", "paid"), Identity: key("0", "paid")}, {Key: key("0", "overdue"), Identity: key("0", "overdue")}, {Key: key("1", "overdue"), Identity: key("1", "overdue")}}
	last := map[string]findings.Measure{}
	for _, p := range planned {
		last[p.Key] = findings.Measure{State: cur}
	}
	open := map[string]bool{findings.SegmentGroup(key("0", "overdue")): true}
	var got []string
	for _, p := range segmentOrder(planned, last, open, cur, nil) {
		got = append(got, p.Key)
	}
	assert.Equal(t, []string{key("0", "overdue"), key("1", "overdue"), key("0", "paid")}, got)
}

// A source gap is read against the counts of what each source states, which the catalogue leaves to the caller.
func TestSourceGapCountsAreNamedAndRead(t *testing.T) {
	fx := newFixture(t)
	fx.measure(planEntry{key: "stated|Invoice|src_a|src_b", family: "source_gap", types: []string{"Invoice"}, query: countQuery("Invoice", "gap"), answer: countAnswer(30)})
	for _, src := range []string{"src_a", "src_b"} {
		key := "stated|Invoice|" + src + "|"
		fx.measure(planEntry{key: key, family: "source_gap", types: []string{"Invoice"}, query: countQuery("Invoice", key), answer: countAnswer(400), segment: true})
	}
	end := fx.run(model.FoundryFindingsFull)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	var keys []string
	for _, m := range fx.db.saved[0].Measures {
		keys = append(keys, m.Key)
	}
	assert.ElementsMatch(t, []string{"stated|Invoice|src_a|src_b", "stated|Invoice|src_a|", "stated|Invoice|src_b|"}, keys)
}

// The engine plans `values` of text props only, so a series' date prop has its days read as the same count grouped
// by the date a hunt reads, saved as `values|T|P` where the bulk-date guard finds it.
func TestDateValuesOfASeriesAreReadAndKept(t *testing.T) {
	fx := newFixture(t)
	fx.measure(planEntry{key: "series|Deal|created_at|month|count", family: "long_trend", types: []string{"Deal"}, query: countQuery("Deal", "series"), answer: countAnswer(900)})
	days := `{"kind":"query","query_echo":{},"result":{"kind":"fold","total":{"values":900,"results":{"count":900}},"groups":[{"key":"2023-06-01","values":300,"results":{"count":300}}],"total_groups":1},"stats":{"matched":0,"patterns":0,"terminal":"store"}}`
	fx.reads[compact(`{"query":`+string(jsonOf(dayCountsQuery("Deal", "created_at")))+`}`)] = days
	end := fx.run(model.FoundryFindingsFull)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	require.Len(t, fx.db.saved, 1)
	var keys []string
	for _, m := range fx.db.saved[0].Measures {
		keys = append(keys, m.Key)
	}
	assert.Contains(t, keys, "values|Deal|created_at")
	assert.Contains(t, fx.db.saved[0].Planned, "values|Deal|created_at", "kept while its series is planned")
}
