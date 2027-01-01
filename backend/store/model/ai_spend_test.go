package model

import "testing"

// What a limit of $20 grants an attempt, and what it holds of it.
func TestAILimitGrant(t *testing.T) {
	const usd = 1_000_000
	spent := func(micros, held int64) AISpent { return AISpent{Micros: micros, CountedMicros: micros + held} }
	for name, c := range map[string]struct {
		ask         int64
		partial     bool
		spent       AISpent
		grant, hold int64
		wait        bool
	}{
		"all, a micro left":                     {ask: 5 * usd, spent: spent(20*usd-1, 0), grant: 5 * usd, hold: 5 * usd},
		"all, held to the last micro":           {ask: 5 * usd, spent: spent(15*usd, 5*usd), wait: true},
		"all, spent":                            {ask: 5 * usd, spent: spent(20*usd, 5*usd)},
		"a part, plenty left":                   {ask: 4 * usd, partial: true, spent: spent(4*usd, 0), grant: 4 * usd, hold: 4 * usd},
		"a part, all that is left":              {ask: 20 * usd, partial: true, spent: spent(4*usd, 0), grant: 16 * usd, hold: 8 * usd},
		"a part, half of what is left held":     {ask: 20 * usd, partial: true, spent: spent(4*usd, 8*usd), grant: 8 * usd, hold: 4 * usd},
		"a part, over half held":                {ask: 20 * usd, partial: true, spent: spent(4*usd, 8*usd+1), wait: true},
		"a part, over half held, enough for it": {ask: 3 * usd, partial: true, spent: spent(4*usd, 13*usd), grant: 3 * usd, hold: 3 * usd / 2},
		"a part, less than the least left":      {ask: 20 * usd, partial: true, spent: spent(20*usd-7, 0), grant: 7, hold: 4},
		"a part, held to less than the least":   {ask: 20 * usd, partial: true, spent: spent(17*usd, usd+1), wait: true},
		"a part, a micro left":                  {ask: 20 * usd, partial: true, spent: spent(20*usd-1, 0), grant: 1, hold: 1},
		"a part, held past the limit":           {ask: 20 * usd, partial: true, spent: spent(0, 30*usd), wait: true},
		"a part, spent":                         {ask: 20 * usd, partial: true, spent: spent(21*usd, 0)},
	} {
		grant, hold, wait := (AILimit{Micros: 20 * usd}).Grant(AISpend{AskMicros: c.ask, Partial: c.partial}, c.spent)
		if grant != c.grant || hold != c.hold || wait != c.wait {
			t.Errorf("%s: granted %d, held %d, wait %v; want %d, %d, %v", name, grant, hold, wait, c.grant, c.hold, c.wait)
		}
	}
}
