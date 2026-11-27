package foundryfindingsworker

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

const monthlyKey = "series|Ticket|opened_on|month|count"

// monthly is a series answer of n months from 2021-10, month i holding counts(i) tickets.
func monthly(n int, counts func(i int) int) string {
	from := time.Date(2021, 10, 1, 0, 0, 0, 0, time.UTC)
	var gs []string
	for i := 0; i < n; i++ {
		if c := counts(i); c > 0 {
			gs = append(gs, fmt.Sprintf(`{"value":%q,"count":%d}`, from.AddDate(0, i, 0).Format("2006-01"), c))
		}
	}
	return fmt.Sprintf(`{"kind":"query","query_echo":{"start":{"type":"Ticket"},"return":{"group_count":{"at":0,"prop":"opened_on","limit":61,"bucket":{"grain":"month","from":"2021-10-01","to":%q}}}},"result":{"kind":"group_count","groups":[%s],"total_groups":%d},"stats":{"matched":1,"patterns":1,"terminal":"store"}}`,
		from.AddDate(0, n, 0).Format(time.DateOnly), strings.Join(gs, ","), len(gs))
}

func seasonalCount(i int, last float64) int {
	v := 100 * (1 + 0.3*math.Sin(2*math.Pi*float64(i)/12))
	if i >= 57 {
		v *= last
	}
	return int(math.Round(v))
}

func departureFixture(t *testing.T, n int, last float64) *fixture {
	fx := newFixture(t)
	fx.measure(planEntry{key: monthlyKey, family: "long_trend", types: []string{"Ticket"}, query: countQuery("Ticket", "series"),
		answer: monthly(n, func(i int) int { return seasonalCount(i, last) })})
	return fx
}

// A long series' complete buckets are kept as points of a series of their own, and its newest three buckets far from their
// season register a shift the next buckets confirm; nothing is published from it.
func TestRecentDepartureRegistersAShiftOnBuckets(t *testing.T) {
	fx := departureFixture(t, 60, 2.2)
	end := fx.run(model.FoundryFindingsFull)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	id := findings.SeriesID(findings.IdentityOf(monthlyKey), findings.BucketSeriesPoint)
	var row model.FoundryFindingsSeries
	for _, r := range fx.db.series {
		if r.ID == id {
			row = r
		}
	}
	require.NotEmpty(t, row.ID, "the buckets are a series of their own")
	h, err := findings.Decode(row.Points)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, h.Len(), 59, "a month at the edge of history's tiers may join its neighbour when compacted")
	last, _ := h.Last()
	assert.Equal(t, findings.MustDay("2026-09-01"), last.Day)

	hyps := savedHyps(fx)
	var shift *model.SeriesShift
	for _, hyp := range hyps {
		if s, ok := hyp.Test.(model.SeriesShift); ok && s.Series == id {
			shift = &s
			assert.Equal(t, last.Day.Time(), hyp.RegisteredPoint, "out of sample is whatever completes after the newest bucket")
		}
	}
	require.NotNil(t, shift, "a departure registers a hypothesis: %v", hyps)
	assert.True(t, shift.Buckets)
	assert.Equal(t, model.DirUp, shift.Dir)
	assert.Empty(t, fx.db.written(), "a departure is no finding")
}

// Only the buckets that completed since the last run are added to the series.
func TestBucketsAreAppendedOnlyOnce(t *testing.T) {
	fx := departureFixture(t, 60, 1)
	fx.run(model.FoundryFindingsFull)
	before := len(fx.db.seriesAdded)
	require.NotZero(t, before)
	// the same answer again, on another load state: nothing is new
	fx.db.state.Rev = 8
	fx.run(model.FoundryFindingsFull)
	assert.Len(t, fx.db.seriesAdded, before, "no new bucket, no sample")

	fx2 := departureFixture(t, 61, 1) // a month later
	fx2.db.series = fx.db.series
	fx2.run(model.FoundryFindingsFull)
	require.Len(t, fx2.db.seriesAdded, 1)
	s := fx2.db.seriesAdded[0]
	assert.Equal(t, findings.MustDay("2026-10-01"), s.Sample.Day, "just the new bucket")
	assert.Empty(t, s.More)
	assert.True(t, s.Sample.TimeDep, "a day's point, whatever the load state")
}

func TestShortSeriesKeepNoBuckets(t *testing.T) {
	fx := departureFixture(t, 20, 1)
	fx.run(model.FoundryFindingsFull)
	for _, s := range fx.db.seriesAdded {
		assert.NotEqual(t, findings.BucketSeriesPoint, s.Point)
	}
}
