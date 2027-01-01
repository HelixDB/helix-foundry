package allowance

import (
	"strings"

	"github.com/helixdb/helix-foundry/backend/host/ports/plan"
)

// Reader is who reads that a workspace's AI is used up, by what they can do
// about it.
type Reader int

const (
	// ReaderRestricted reads only what was shared with them, so nothing of
	// how the workspace is doing.
	ReaderRestricted Reader = iota
	// ReaderMember can ask an owner. An agent's key and a channel's bot read
	// as one.
	ReaderMember
	// ReaderAdmin can change the plan, and an owner alone adds a model key.
	ReaderAdmin
	ReaderOwner
)

// HeldWords say why work waits that was Held.
const HeldWords = "Waiting for work that is running to finish."

// TooLittleWords say why a load waits that what was left ended no document of.
const TooLittleWords = "What is left of this workspace's AI is too little for the next document. Helix goes on once there is more."

// What a workspace that has used its AI reads first. Work it stopped says no
// other why in its error, so a client that reads one tells it by these
// (Stopped, and src/web/areas/workspace/usage.ts's stoppedByAllowance).
const (
	usedForPeriod = "This workspace has used its AI for this period"
	usedInTrial   = "This workspace has used the AI in its trial"
	haveStopped   = ", so questions, Founder, loads, drafts and agents have stopped."
)

// Stopped reports whether why, the error of work that failed or waits, is
// that the workspace's AI was used up.
func Stopped(why string) bool {
	return strings.HasPrefix(why, usedForPeriod) || strings.HasPrefix(why, usedInTrial) || why == TooLittleWords
}

// Words tell reader what has stopped, when it starts again, and what they can
// do to go on now. They never say how much AI a plan includes.
func (u UsedUp) Words(reader Reader) string {
	resets := ""
	if u.ResetsAt != nil {
		resets = u.ResetsAt.UTC().Format("2 January")
	}
	if reader == ReaderRestricted {
		if resets == "" {
			return "Questions are paused here."
		}
		return "Questions are paused here until " + resets + "."
	}

	said, upgrade := "", ""
	if u.Upgrade != "" {
		upgrade = "upgrade to " + u.Upgrade
	}
	// A plan that is sold lets its workspace bring a model key.
	ownKey := u.Plan.Plan.Sold()
	switch state := u.Plan.State.(type) {
	case plan.Trialing:
		said, upgrade = usedInTrial+haveStopped, "add a card"
	case plan.Ended:
		upgrade, ownKey = "add a card", false
		switch state.Why.(type) {
		case plan.TrialOver:
			said = "This workspace's trial has ended."
		case plan.PaidOver:
			said = "This workspace's plan has ended."
		default:
			said = "This workspace has no plan."
		}
	case plan.Included, plan.Paid:
		said = usedForPeriod + haveStopped
		if resets != "" {
			said += " It resets on " + resets + "."
		}
	}

	var can []string
	if upgrade != "" {
		can = append(can, upgrade)
	}
	switch {
	case !ownKey:
	case reader == ReaderOwner:
		can = append(can, "add your own model key")
	case reader == ReaderAdmin:
		can = append(can, "ask an owner to add a model key")
	default:
		can = append(can, "add a model key")
	}
	switch {
	case len(can) == 0:
		return said
	case reader == ReaderMember:
		return said + " An owner can " + strings.Join(can, " or ") + "."
	default:
		return said + " To go on now, " + strings.Join(can, " or ") + "."
	}
}
