package findings

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAnEmptyLabelIsNoChip(t *testing.T) {
	slotsOf := func(gap string) []string {
		r := Rendered{Template: "lead.not_pursued", Slots: map[string]Slot{
			"fits": {Unit: UnitLabel{}, V: Label{"a"}},
			"gap":  {Unit: UnitLabel{}, V: Label{gap}},
		}}
		var out []string
		for _, s := range r.Segments(PlainNames{}) {
			if v, ok := s.(SegmentValue); ok {
				require.NotEmpty(t, v.Display, "a chip with no words: %s", v.Slot)
				out = append(out, v.Slot)
			}
		}
		return out
	}
	require.NotContains(t, slotsOf(""), "gap")
	require.Contains(t, slotsOf(", no Invoice recorded"), "gap")
}
