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

	keys := SegmentKeys(f.cur)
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
	require.Equal(t, keys, SegmentKeys(f.cur), "the same keys in the same order every time")
	require.Empty(t, SegmentKeys(map[string]Measure{}))

	// a window that failed to be measured leaves its date prop unsegmented
	failed := f.cur["window|Invoice|issued_on|2"]
	failed.Outcome = Failed{Code: "budget"}
	f.cur["window|Invoice|issued_on|2"] = failed
	require.Empty(t, SegmentKeys(f.cur))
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
