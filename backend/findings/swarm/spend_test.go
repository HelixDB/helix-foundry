package swarm

import (
	"context"
	"errors"
	"testing"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
)

func TestMonthAllows(t *testing.T) {
	const usd = 1_000_000
	tests := []struct {
		name  string
		month Month
		c     Component
		ask   int64
		want  Cap // "" allows
	}{
		{"swarm fits an empty month", Month{Cap: 10 * usd}, Swarm, 2 * usd, ""},
		{"month exactly full", Month{Cap: 10 * usd, Swarm: 8 * usd}, Swarm, 2 * usd, ""},
		{"month one micro over", Month{Cap: 10 * usd, Swarm: 8 * usd}, Swarm, 2*usd + 1, CapMonth},
		{"zero cap allows nothing", Month{}, Hunt, 1, CapMonth},
		{"a zero reservation fits a full month", Month{Cap: 10 * usd, Hunt: 10 * usd}, Swarm, 0, ""},
		{"hunts may reserve 60%", Month{Cap: 10 * usd, Hunt: 5 * usd}, Hunt, usd, ""},
		{"hunts may not pass 60%", Month{Cap: 10 * usd, Hunt: 5 * usd}, Hunt, usd + 1, CapHuntShare},
		{"swarm may not take the hunts' due runs", Month{Cap: 10 * usd, Swarm: 6 * usd, DueHuntRuns: 3}, Swarm, usd, CapHuntReserve},
		{"swarm leaves exactly the due runs", Month{Cap: 10 * usd, Swarm: 4 * usd, DueHuntRuns: 3}, Swarm, 2 * usd, ""},
		{"draft is kept out of the due runs too", Month{Cap: 4 * usd, Swarm: 1 * usd, DueHuntRuns: 1}, Draft, 2 * usd, CapHuntReserve},
		{"the hunts' need is at most what their share still holds", Month{Cap: 10 * usd, Hunt: 5_500_000, DueHuntRuns: 9}, Swarm, 4_100_000, CapHuntReserve},
		{"a used-up hunt share needs no reserve", Month{Cap: 10 * usd, Hunt: 6 * usd, DueHuntRuns: 9}, Swarm, 4 * usd, ""},
		{"hunts ignore the swarm's reserve rule", Month{Cap: 10 * usd, Swarm: 7 * usd, DueHuntRuns: 3}, Hunt, usd, ""},
		{"hunts still need the whole month", Month{Cap: 10 * usd, Swarm: 9 * usd}, Hunt, 2 * usd, CapMonth},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.month.Allows(tt.c, tt.ask)
			got, starved := Starved(err)
			switch {
			case tt.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tt.want != "" && (!starved || got != tt.want):
				t.Fatalf("got %v (cap %q), want cap %q", err, got, tt.want)
			}
		})
	}
	if err := (Month{Cap: 1}).Allows("bogus", 1); err == nil {
		t.Error("an unknown component was allowed")
	}
	if err := (Month{Cap: 1}).Allows(Swarm, -1); err == nil {
		t.Error("a negative reservation was allowed")
	}
}

func TestPurseChain(t *testing.T) {
	ctx := context.Background()
	l := openLedger()
	run := NewPurse(l, Swarm, CapRun, 500_000)
	agent := run.Child(CapAgent, 300_000)

	h1, err := agent.Reserve(ctx, 200_000)
	if err != nil {
		t.Fatal(err)
	}
	if got := run.Spent(); got != 200_000 {
		t.Fatalf("run holds %d, want 200000", got)
	}
	// the agent's own cap names itself before the run's.
	if _, err := agent.Reserve(ctx, 100_001); err == nil {
		t.Fatal("agent cap not enforced")
	} else if c, _ := Starved(err); c != CapAgent {
		t.Fatalf("got cap %q, want agent", c)
	}
	// settling returns what a call did not use.
	if err := h1.Settle(ctx, 50_000); err != nil {
		t.Fatal(err)
	}
	if err := h1.Settle(ctx, 1); err != nil { // only the first settle counts
		t.Fatal(err)
	}
	if agent.Spent() != 50_000 || run.Spent() != 50_000 || agent.Left() != 250_000 {
		t.Fatalf("agent %d run %d left %d", agent.Spent(), run.Spent(), agent.Left())
	}
	if len(l.settled) != 1 || l.month.Swarm != 50_000 {
		t.Fatalf("ledger settled %v, month %+v", l.settled, l.month)
	}
	// a third agent runs into the run's cap, not its own.
	other := run.Child(CapAgent, 300_000)
	if _, err := other.Reserve(ctx, 250_000); err != nil {
		t.Fatal(err)
	}
	third := run.Child(CapAgent, 300_000)
	if _, err := third.Reserve(ctx, 250_000); err == nil {
		t.Fatal("run cap not enforced")
	} else if c, _ := Starved(err); c != CapRun {
		t.Fatalf("got cap %q, want run", c)
	}
	if got := third.Left(); got != 200_000 {
		t.Fatalf("Left=%d, want the run's 200000 not the agent's 300000", got)
	}
	if _, err := run.Reserve(ctx, -1); err == nil {
		t.Fatal("negative reservation accepted")
	}
}

func TestPurseMonthRefusalRollsBack(t *testing.T) {
	ctx := context.Background()
	l := &memLedger{month: Month{Cap: 100}}
	run := NewPurse(l, Swarm, CapRun, 1_000_000)
	agent := run.Child(CapAgent, 1_000_000)
	_, err := agent.Reserve(ctx, 101)
	if c, ok := Starved(err); !ok || c != CapMonth {
		t.Fatalf("got %v, want the month cap", err)
	}
	if agent.Spent() != 0 || run.Spent() != 0 {
		t.Fatalf("a refused reservation left %d/%d held", agent.Spent(), run.Spent())
	}
	// other ledger failures pass through and also roll back.
	boom := errors.New("db down")
	bad := NewPurse(failLedger{boom}, Swarm, CapRun, 10)
	if _, err := bad.Reserve(ctx, 5); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	} else if _, starved := Starved(err); starved {
		t.Fatal("a database failure is not a cap")
	}
	if bad.Spent() != 0 {
		t.Fatal("not rolled back")
	}
}

type failLedger struct{ err error }

func (f failLedger) Reserve(context.Context, Component, int64) (Reservation, error) {
	return nil, f.err
}

func TestSettleAboveTheHoldIsCharged(t *testing.T) {
	ctx := context.Background()
	l := openLedger()
	p := NewPurse(l, Hunt, CapHunter, 100)
	h, _ := p.Reserve(ctx, 40)
	_ = h.Settle(ctx, 70)
	if p.Spent() != 70 || l.month.Hunt != 70 {
		t.Fatalf("purse %d month %d, want the real 70", p.Spent(), l.month.Hunt)
	}
}

func TestCallMax(t *testing.T) {
	p := llm.Pricer{Input: 3000, Output: 15000}
	if got := CallMax(p, 10_000, 1_500, 2); got != 105_000 {
		t.Fatalf("CallMax=%d", got)
	}
	if EstimateTokens(0) != 1 || EstimateTokens(300) != 101 {
		t.Fatal("EstimateTokens")
	}
}

func TestCapStrings(t *testing.T) {
	if got := (&CapError{CapHuntShare}).Error(); got == "" {
		t.Fatal("empty")
	}
	if s := (Starve{PartRefuter, CapMonth}).String(); s != "refuter: month cap" {
		t.Fatal(s)
	}
	if _, ok := Starved(errors.New("x")); ok {
		t.Fatal("a plain error is not a cap")
	}
}
