package model

import (
	"fmt"
	"time"
)

// How a person keeps their Founder threads
// (migrations/20261231070000_foundry_agent_thread_organize.sql): pinned, in
// groups of their own, and settled. Whether a thread reads settled is the
// site's to work out from its mark, its UpdatedAt and the person's
// FoundryThreadAutoSettle: the store keeps only the marks.

// FoundryThreadSettle is a settle mark: a closed set.
type FoundryThreadSettle string

const (
	// FoundryThreadSettled is settled by hand, until the thread changes
	// after it.
	FoundryThreadSettled FoundryThreadSettle = "settled"
	// FoundryThreadKept is taken back out of Settled by hand: its idle clock
	// starts again from the mark.
	FoundryThreadKept FoundryThreadSettle = "kept"
)

// ParseFoundryThreadSettle reads a mark as its column keeps it, refusing
// any other.
func ParseFoundryThreadSettle(s string) (FoundryThreadSettle, error) {
	switch m := FoundryThreadSettle(s); m {
	case FoundryThreadSettled, FoundryThreadKept:
		return m, nil
	}
	return "", fmt.Errorf("unknown foundry thread settle mark %q", s)
}

// FoundryThreadMark is a thread's settle mark and when its person set it.
type FoundryThreadMark struct {
	Settle FoundryThreadSettle
	At     time.Time
}

// FoundryThreadAutoSettle is how long a person's thread that isn't working
// stays unchanged before it reads settled: a closed set. A person who never
// chose has none stored, which reads as FoundryThreadAutoSettleDay.
type FoundryThreadAutoSettle string

const (
	FoundryThreadAutoSettleOff       FoundryThreadAutoSettle = "off"
	FoundryThreadAutoSettleHour      FoundryThreadAutoSettle = "hour"
	FoundryThreadAutoSettleDay       FoundryThreadAutoSettle = "day"
	FoundryThreadAutoSettleThreeDays FoundryThreadAutoSettle = "three_days"
	FoundryThreadAutoSettleWeek      FoundryThreadAutoSettle = "week"
)

// ParseFoundryThreadAutoSettle reads a setting as its column keeps it,
// refusing any other.
func ParseFoundryThreadAutoSettle(s string) (FoundryThreadAutoSettle, error) {
	switch a := FoundryThreadAutoSettle(s); a {
	case FoundryThreadAutoSettleOff, FoundryThreadAutoSettleHour, FoundryThreadAutoSettleDay, FoundryThreadAutoSettleThreeDays,
		FoundryThreadAutoSettleWeek:
		return a, nil
	}
	return "", fmt.Errorf("unknown foundry thread auto-settle %q", s)
}

// FoundryAgentThreadGroup is a person's named group of their threads in a
// workspace.
type FoundryAgentThreadGroup struct {
	ID          string
	WorkspaceID string
	UserID      string
	// Name is trimmed, 1 to FoundryThreadGroupNameMax characters, with no
	// control character, unique among the person's groups whatever its case.
	Name      string
	CreatedAt time.Time
}

const (
	// FoundryThreadGroupNameMax bounds a group's name, in characters, as its
	// column does.
	FoundryThreadGroupNameMax = 80
	// FoundryThreadGroupsMax is how many groups a person keeps per hosted
	// workspace (config.Host.Hold).
	FoundryThreadGroupsMax = 50
)

// FoundryAgentThreadKeeping is how a person keeps their threads in a
// workspace: their groups, in the order made, and their auto-settle
// setting, nil while they never chose one.
type FoundryAgentThreadKeeping struct {
	Groups     []*FoundryAgentThreadGroup
	AutoSettle *FoundryThreadAutoSettle
}

// FoundryAgentThreadChange is what a person changes of how they keep a
// thread: what is nil stays. None of it is activity.
type FoundryAgentThreadChange struct {
	// Pinned pins (keeping an earlier pin's time) or unpins it.
	Pinned *bool
	// GroupID puts it in one of its person's groups, or in none with "".
	GroupID *string
	// Settle replaces its mark.
	Settle *FoundryThreadSettleChange
}

// FoundryThreadSettleChange replaces a thread's mark with To, set at the
// change's time, or takes it off when To is nil.
type FoundryThreadSettleChange struct {
	To *FoundryThreadSettle
}

// Apply makes the change on t at now: the mark first, then the pin, which
// takes off a FoundryThreadSettled mark (a pinned thread never reads
// settled), then the group.
func (c FoundryAgentThreadChange) Apply(t *FoundryAgentThread, now time.Time) {
	if c.Settle != nil {
		t.Mark = nil
		if c.Settle.To != nil {
			t.Mark = &FoundryThreadMark{Settle: *c.Settle.To, At: now}
		}
	}
	if c.Pinned != nil {
		switch {
		case !*c.Pinned:
			t.PinnedAt = nil
		case t.PinnedAt == nil:
			t.PinnedAt = &now
		}
		if *c.Pinned && t.Mark != nil && t.Mark.Settle == FoundryThreadSettled {
			t.Mark = nil
		}
	}
	if c.GroupID != nil {
		t.GroupID = *c.GroupID
	}
}
