package swarm_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func ExampleAllowed() {
	for _, p := range []ai.Provider{ai.Anthropic{}, ai.Ollama{BaseURL: "http://localhost:11434"}, ai.Compatible{MaxCallsInFlight: 2}, ai.Compatible{MaxCallsInFlight: 8}} {
		err := swarm.Allowed(ai.Resolved{Settings: ai.Settings{Provider: p}})
		var excluded swarm.Excluded
		fmt.Println(p.Kind(), errors.As(err, &excluded))
	}
	// Output:
	// anthropic false
	// ollama true
	// openai_compatible true
	// openai_compatible false
}

func ExampleMonth_Allows() {
	const usd = 1_000_000
	month := swarm.Month{Cap: 10 * usd, DueHuntRuns: 2}
	// two hunts still due keep $2.50 of the month for themselves: the swarm may take the rest
	fmt.Println(month.Allows(swarm.Swarm, 7*usd))
	err := month.Allows(swarm.Swarm, 8*usd)
	capName, starved := swarm.Starved(err)
	fmt.Println(capName, starved)
	// hunts themselves stop at 60% of the month
	month = swarm.Month{Cap: 10 * usd, Hunt: 5 * usd}
	capName, _ = swarm.Starved(month.Allows(swarm.Hunt, 2*usd))
	fmt.Println(capName)
	// Output:
	// <nil>
	// hunt_reserve true
	// hunt_share
}

func ExampleTriggered() {
	s := findings.Signal{Family: model.FamilyBreaks, Identities: []string{"breaks|Ticket|closed_after_opened"}}
	fmt.Println(swarm.Triggered([]swarm.Scored{{Signal: s, Novelty: 0.2}}))
	fmt.Println(swarm.Triggered([]swarm.Scored{{Signal: s, Novelty: 1}}))
	// Output:
	// false
	// true
}

func ExampleRoute() {
	signals := []swarm.Scored{
		{Signal: findings.Signal{Family: model.FamilyBreaks, Identities: []string{"breaks|Ticket|c"}, Magnitude: 0.5}, Novelty: 1},
		{Signal: findings.Signal{Family: model.FamilyMix, Identities: []string{"values|Account|segment"}, Magnitude: 0.3}, Novelty: 1},
		{Signal: findings.Signal{Family: model.FamilyLongTrend, Identities: []string{"series|Account|created_on|count"}, Magnitude: 0.9}, Novelty: 1},
	}
	for _, lens := range swarm.Route(signals, nil) {
		fmt.Println(lens.Name, len(lens.Signals))
	}
	// Output:
	// risk 1
	// opportunity 1
}

func ExampleCallMax() {
	// a call of 10,000 tokens read and 1,500 written at $3 and $15 a million, with its retry
	fmt.Println(swarm.CallMax(swarm.SwarmPricer(), 10_000, 1_500, 2))
	// Output: 105000
}

func ExampleNewPurse() {
	ctx := context.Background()
	run := swarm.NewPurse(openMonth{}, swarm.Swarm, swarm.CapRun, 500_000)
	agent := run.Child(swarm.CapAgent, 300_000)
	hold, _ := agent.Reserve(ctx, 250_000)
	_ = hold.Settle(ctx, 40_000) // what the call cost
	fmt.Println(agent.Spent(), run.Spent())
	_, err := agent.Reserve(ctx, 300_000)
	capName, _ := swarm.Starved(err)
	fmt.Println(capName)
	// Output:
	// 40000 40000
	// agent
}

type openMonth struct{}

func (openMonth) Reserve(context.Context, swarm.Component, int64) (swarm.Reservation, error) {
	return openHold{}, nil
}

type openHold struct{}

func (openHold) Settle(context.Context, int64) error { return nil }
