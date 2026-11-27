package foundryfindingsworker

import (
	"encoding/json"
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
}

// Keys no run has measured come first: the same first keys every run would never reach the others.
func TestSegmentedWindowsGoToTheKeysNeverMeasured(t *testing.T) {
	last := map[string]findings.Measure{"a": {}, "c": {}}
	assert.Equal(t, []string{"b", "d", "a", "c"}, unmeasuredFirst([]string{"a", "b", "c", "d"}, last), "each part in its order")
	assert.Equal(t, []string{"x"}, unmeasuredFirst([]string{"x"}, nil))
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
