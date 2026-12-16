package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestFoundryAgentThreadChangeApply(t *testing.T) {
	earlier, now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	settled, kept := FoundryThreadSettled, FoundryThreadKept
	yes, no, group, none := true, false, "grp-1", ""
	for name, c := range map[string]struct {
		before, after FoundryAgentThread
		change        FoundryAgentThreadChange
	}{
		"nothing changes nothing": {
			before: FoundryAgentThread{PinnedAt: &earlier, GroupID: group, Mark: &FoundryThreadMark{Settle: kept, At: earlier}},
			after:  FoundryAgentThread{PinnedAt: &earlier, GroupID: group, Mark: &FoundryThreadMark{Settle: kept, At: earlier}},
		},
		"a pin keeps its first time": {
			before: FoundryAgentThread{PinnedAt: &earlier}, change: FoundryAgentThreadChange{Pinned: &yes},
			after: FoundryAgentThread{PinnedAt: &earlier},
		},
		"a pin takes off a settled mark": {
			before: FoundryAgentThread{Mark: &FoundryThreadMark{Settle: settled, At: earlier}}, change: FoundryAgentThreadChange{Pinned: &yes},
			after: FoundryAgentThread{PinnedAt: &now},
		},
		"and keeps a kept one": {
			before: FoundryAgentThread{Mark: &FoundryThreadMark{Settle: kept, At: earlier}}, change: FoundryAgentThreadChange{Pinned: &yes},
			after: FoundryAgentThread{PinnedAt: &now, Mark: &FoundryThreadMark{Settle: kept, At: earlier}},
		},
		"the mark goes first: settling as it pins leaves no mark": {
			change: FoundryAgentThreadChange{Pinned: &yes, Settle: &FoundryThreadSettleChange{To: &settled}},
			after:  FoundryAgentThread{PinnedAt: &now},
		},
		"unpinning leaves a mark": {
			before: FoundryAgentThread{PinnedAt: &earlier, Mark: &FoundryThreadMark{Settle: kept, At: earlier}}, change: FoundryAgentThreadChange{Pinned: &no},
			after: FoundryAgentThread{Mark: &FoundryThreadMark{Settle: kept, At: earlier}},
		},
		"a mark is stamped now": {
			before: FoundryAgentThread{Mark: &FoundryThreadMark{Settle: kept, At: earlier}}, change: FoundryAgentThreadChange{Settle: &FoundryThreadSettleChange{To: &settled}},
			after: FoundryAgentThread{Mark: &FoundryThreadMark{Settle: settled, At: now}},
		},
		"no mark takes it off": {
			before: FoundryAgentThread{PinnedAt: &earlier, Mark: &FoundryThreadMark{Settle: kept, At: earlier}}, change: FoundryAgentThreadChange{Settle: &FoundryThreadSettleChange{}},
			after: FoundryAgentThread{PinnedAt: &earlier},
		},
		"a group, and none": {
			before: FoundryAgentThread{GroupID: group}, change: FoundryAgentThreadChange{GroupID: &none},
			after: FoundryAgentThread{},
		},
		"into a group": {
			change: FoundryAgentThreadChange{GroupID: &group},
			after:  FoundryAgentThread{GroupID: group},
		},
	} {
		got := c.before
		c.change.Apply(&got, now)
		assert.Equal(t, c.after, got, name)
	}
}

func TestParseFoundryThreadKeeping(t *testing.T) {
	for _, s := range []string{"settled", "kept"} {
		got, err := ParseFoundryThreadSettle(s)
		assert.NoError(t, err)
		assert.Equal(t, FoundryThreadSettle(s), got)
	}
	for _, s := range []string{"", "Settled", "off"} {
		_, err := ParseFoundryThreadSettle(s)
		assert.Error(t, err, s)
	}
	for _, s := range []string{"off", "hour", "day", "three_days", "week"} {
		got, err := ParseFoundryThreadAutoSettle(s)
		assert.NoError(t, err)
		assert.Equal(t, FoundryThreadAutoSettle(s), got)
	}
	for _, s := range []string{"", "Day", "month", "settled"} {
		_, err := ParseFoundryThreadAutoSettle(s)
		assert.Error(t, err, s)
	}
}
