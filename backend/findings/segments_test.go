package findings

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestSegmentKeys(t *testing.T) {
	f := newFixture()
	for _, back := range []string{"0", "1", "2", "3", "364"} {
		f.add("window|Invoice|issued_on|"+back, model.FamilyTrend, "Invoice", countAnswer(40), nil)
	}
	// a date prop whose year-ago window was never measured is not segmented: the detector reads all five
	for _, back := range []string{"0", "1", "2", "3"} {
		f.add("window|Invoice|paid_on|"+back, model.FamilyTrend, "Invoice", countAnswer(40), nil)
	}
	f.add("values|Invoice|status", model.FamilyMix, "Invoice", groupsAnswer(7, "paid", 90, "overdue", 30, "open", 10, "void", 5, "credit", 4, "draft", 3, "late", 1), nil)
	// one group is no segmentation, and another type's values are not this type's
	f.add("values|Invoice|currency", model.FamilyMix, "Invoice", groupsAnswer(1, "USD", 140), nil)
	f.add("values|Account|segment", model.FamilyMix, "Account", groupsAnswer(2, "SMB", 5, "Ent", 4), nil)

	keys, _ := SegmentKeys(f.cur)
	// the top five values of the one prop, five windows each
	require.Len(t, keys, 25)
	require.Contains(t, keys, segmentedKey("window|Invoice|issued_on|0", "status", "overdue"))
	require.Contains(t, keys, segmentedKey("window|Invoice|issued_on|364", "status", "overdue"))
	require.NotContains(t, keys, segmentedKey("window|Invoice|issued_on|0", "status", "late"), "a sixth value is not tested")
	for _, k := range keys {
		seg, ok := ParseSegmented(k)
		require.True(t, ok, k)
		w, back, ok := windowOf(seg.Of)
		require.True(t, ok, k)
		require.Equal(t, windowRef{ty: "Invoice", prop: "issued_on"}, w, k)
		require.GreaterOrEqual(t, back, 0)
	}
	again, _ := SegmentKeys(f.cur)
	require.Equal(t, keys, again, "the same keys in the same order every time")
	none, noSeries := SegmentKeys(map[string]Measure{})
	require.Empty(t, none)
	require.Empty(t, noSeries)

	// a window that failed to be measured leaves its date prop unsegmented
	failed := f.cur["window|Invoice|issued_on|2"]
	failed.Outcome = Failed{Code: "budget"}
	f.cur["window|Invoice|issued_on|2"] = failed
	unsegmented, _ := SegmentKeys(f.cur)
	require.Empty(t, unsegmented)
}

// The volume series of each type is segmented by the top values of its props, the type that dates the most
// entities first; a type with no usable count series, a prop with one group and the null group give none.
func TestSegmentKeysOfSeries(t *testing.T) {
	f := newFixture()
	series := func(key, ty string, counts ...int) {
		f.cur[key] = measure(key, model.FamilyLongTrend, []string{ty}, seriesAnswer(GrainMonth, "2021-10-01", monthEnd("2021-10-01", len(counts)), monthLabels("2021-10-01", len(counts)), counts, 0), newState, today)
	}
	series("series|Deal|created_at|month|count", "Deal", 9, 9, 9)
	series("series|Deal|sourced_on|month|count", "Deal", 10, 10, 10) // dates more: the volume series
	series("series|Account|opened_on|month|count", "Account", 1, 1, 1)
	series("series|Deal|sourced_on|month|sum:amount", "Deal", 100, 100, 100)
	series("series|Ticket|opened_on|month|count", "Ticket", 5, 5, 5)
	f.cur["series|Ticket|opened_on|month|count"] = Measure{Key: "series|Ticket|opened_on|month|count", Family: model.FamilyLongTrend, Outcome: Failed{Code: "budget"}}
	f.add("values|Deal|sector", model.FamilyMix, "Deal", groupsAnswer(8, "devtools", 20, "health", 10, "fintech", 5, "climate", 4, "security", 3, "consumer", 2, "other", 1, "x", 1), nil)
	f.add("values|Deal|owner", model.FamilyMix, "Deal", groupsAnswer(1, "Flint", 40), nil)
	f.add("values|Account|segment", model.FamilyMix, "Account", groupsAnswer(2, "SMB", 5, "Ent", 4), nil)
	f.add("values|Ticket|queue", model.FamilyMix, "Ticket", groupsAnswer(2, "a", 5, "b", 4), nil)

	windows, series2 := SegmentKeys(f.cur)
	require.Empty(t, windows)
	sector := func(v string) string {
		return segmentedKey("series|Deal|sourced_on|month|count", "sector", v)
	}
	require.Equal(t, []string{
		sector("devtools"), sector("health"), sector("fintech"), sector("climate"), sector("security"),
		segmentedKey("series|Account|opened_on|month|count", "segment", "SMB"),
		segmentedKey("series|Account|opened_on|month|count", "segment", "Ent"),
	}, series2, "five values of the one prop with groups, of the volume series, Deal before Account")
	for _, k := range series2 {
		seg, ok := ParseSegmented(k)
		require.True(t, ok, k)
		require.Equal(t, "series", KeyParts(seg.Of)[0], k)
	}
}

func TestStatedKeys(t *testing.T) {
	gap := func(key string) Planned { return Planned{Key: key, Family: model.FamilySourceGap} }
	got := StatedKeys([]Planned{
		gap("stated|Account|src_a|src_b"),
		gap("stated|Account|src_b|src_a"),
		gap("stated|Account|src_a|"), // a denominator already
		{Key: "count|Account", Family: model.FamilyVolume},
	})
	require.Equal(t, []string{"stated|Account|src_a|", "stated|Account|src_b|"}, got)
	require.Empty(t, StatedKeys(nil))
}
