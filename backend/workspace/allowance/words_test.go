package allowance

import (
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/host/ports/plan"
)

// The words each reader gets in each plan state.
func TestWords(t *testing.T) {
	_, catalog := selling(t)
	free, pro, most := catalog.Free(), catalog.Get("pro"), catalog.Get("max")
	// Late on the 14th here is the 15th further east: the date is UTC's.
	resets := time.Date(2030, 4, 14, 23, 30, 0, 0, time.UTC).In(time.FixedZone("", 2*3600))
	const stopped = "This workspace has used its AI for this period, so questions, Founder, loads, drafts and agents have stopped."
	const trial = "This workspace has used the AI in its trial, so questions, Founder, loads, drafts and agents have stopped."
	for name, c := range map[string]struct {
		refused UsedUp
		want    map[Reader]string
	}{
		"Pro": {UsedUp{Plan: plan.Status{Plan: pro, State: plan.Paid{}}, ResetsAt: &resets, Upgrade: "Max"}, map[Reader]string{
			ReaderOwner:      stopped + " It resets on 14 April. To go on now, upgrade to Max or add your own model key.",
			ReaderAdmin:      stopped + " It resets on 14 April. To go on now, upgrade to Max or ask an owner to add a model key.",
			ReaderMember:     stopped + " It resets on 14 April. An owner can upgrade to Max or add a model key.",
			ReaderRestricted: "Questions are paused here until 14 April.",
		}},
		"Max": {UsedUp{Plan: plan.Status{Plan: most, State: plan.Paid{}}, ResetsAt: &resets}, map[Reader]string{
			ReaderOwner:      stopped + " It resets on 14 April. To go on now, add your own model key.",
			ReaderAdmin:      stopped + " It resets on 14 April. To go on now, ask an owner to add a model key.",
			ReaderMember:     stopped + " It resets on 14 April. An owner can add a model key.",
			ReaderRestricted: "Questions are paused here until 14 April.",
		}},
		"Pro, cancelled": {UsedUp{Plan: plan.Status{Plan: pro, State: plan.Paid{Cancelling: true}}, Upgrade: "Max"}, map[Reader]string{
			ReaderOwner:      stopped + " To go on now, upgrade to Max or add your own model key.",
			ReaderRestricted: "Questions are paused here.",
		}},
		"free": {UsedUp{Plan: plan.Status{Plan: free, State: plan.Included{}}, ResetsAt: &resets, Upgrade: "Pro"}, map[Reader]string{
			ReaderOwner:  stopped + " It resets on 14 April. To go on now, upgrade to Pro.",
			ReaderAdmin:  stopped + " It resets on 14 April. To go on now, upgrade to Pro.",
			ReaderMember: stopped + " It resets on 14 April. An owner can upgrade to Pro.",
		}},
		"free, nothing to buy": {UsedUp{Plan: plan.Status{Plan: free, State: plan.Included{}}, ResetsAt: &resets}, map[Reader]string{
			ReaderOwner:  stopped + " It resets on 14 April.",
			ReaderMember: stopped + " It resets on 14 April.",
		}},
		"on trial": {UsedUp{Plan: plan.Status{Plan: pro, State: plan.Trialing{}}, Upgrade: "Max"}, map[Reader]string{
			ReaderOwner:      trial + " To go on now, add a card or add your own model key.",
			ReaderAdmin:      trial + " To go on now, add a card or ask an owner to add a model key.",
			ReaderMember:     trial + " An owner can add a card or add a model key.",
			ReaderRestricted: "Questions are paused here.",
		}},
		"trial over": {UsedUp{Plan: plan.Status{Plan: pro, State: plan.Ended{Why: plan.TrialOver{}}}}, map[Reader]string{
			ReaderOwner:      "This workspace's trial has ended. To go on now, add a card.",
			ReaderMember:     "This workspace's trial has ended. An owner can add a card.",
			ReaderRestricted: "Questions are paused here.",
		}},
		"plan over": {UsedUp{Plan: plan.Status{Plan: pro, State: plan.Ended{Why: plan.PaidOver{}}}, Upgrade: "Max"}, map[Reader]string{
			ReaderOwner: "This workspace's plan has ended. To go on now, add a card.",
		}},
		"refused a trial": {UsedUp{Plan: plan.Status{Plan: pro, State: plan.Ended{Why: plan.CompanyHadTrial{Domain: "acme.example"}}}}, map[Reader]string{
			ReaderAdmin: "This workspace has no plan. To go on now, add a card.",
		}},
	} {
		for reader, want := range c.want {
			if got := c.refused.Words(reader); got != want {
				t.Errorf("%s, reader %d:\n got %q\nwant %q", name, reader, got, want)
			}
		}
		// No amount is ever said, and a restricted reader learns nothing of
		// the workspace.
		for _, reader := range []Reader{ReaderRestricted, ReaderMember, ReaderAdmin, ReaderOwner} {
			words := c.refused.Words(reader)
			if strings.ContainsAny(words, "$%") || words == "" || strings.Contains(words, "  ") {
				t.Errorf("%s, reader %d: %q", name, reader, words)
			}
			if reader == ReaderRestricted && strings.Contains(words, "workspace") {
				t.Errorf("%s tells a restricted reader %q", name, words)
			}
		}
	}
	if strings.ContainsAny(HeldWords, "$%") {
		t.Errorf("held: %q", HeldWords)
	}
}

// Work that stopped or waits for the workspace's AI is told by its error from
// work that did for anything else.
func TestStopped(t *testing.T) {
	_, catalog := selling(t)
	pro := catalog.Get("pro")
	for _, state := range []plan.State{plan.Paid{}, plan.Trialing{}, plan.Included{}} {
		if why := (UsedUp{Plan: plan.Status{Plan: pro, State: state}}).Words(ReaderMember); !Stopped(why) {
			t.Errorf("%T: %q", state, why)
		}
	}
	if !Stopped(TooLittleWords) {
		t.Error("a load short of its next document")
	}
	for _, why := range []string{"", HeldWords, "The Claude account is out of credit or quota.", "This workspace's trial has ended. An owner can add a card."} {
		if Stopped(why) {
			t.Errorf("%q", why)
		}
	}
}
