package swarm

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// refuseAfter is a Ledger that grants n reservations and then reports the month's cap: the point at which a
// month runs out, however much each call reserved.
type refuseAfter struct {
	*memLedger
	mu sync.Mutex
	n  int
}

func (r *refuseAfter) Reserve(ctx context.Context, c Component, micros int64) (Reservation, error) {
	r.mu.Lock()
	r.n--
	left := r.n
	r.mu.Unlock()
	if left < 0 {
		return nil, &CapError{CapMonth}
	}
	return r.memLedger.Reserve(ctx, c, micros)
}

// twoLenses routes a risk signal and an anomaly signal: two agents, risk first.
func twoLenses(t testing.TB) []Scored {
	return scored(flagSignal(t), sig(model.FamilyTrend, "window|Invoice|issued_on|0|30", 0.3))
}

func nothingCall() step { return turn(100, 10, use("nothing", `{"reason":"nothing_new"}`)) }

// A schema call that read tokens in tokens: at $3 a million, 3 µ$ per thousand.
func spender(tokens int64) step { return turn(tokens, 10, use("schema", `{}`)) }

// A call's reservation is the most it can cost with its retry (about 105 thousand µ$ for an agent's, its tools' schemas included), so these
// caps sit between one call's reservation and two.
func TestBudgetExhaustionOfTheSwarm(t *testing.T) {
	tests := []struct {
		name   string
		caps   Caps
		month  *Month
		after  int // grant this many reservations, then the month's cap
		steps  []step
		verify *scripted
		check  func(t *testing.T, res Result, l *memLedger)
	}{
		{
			name: "the agent's cap ends that agent and the next lens runs", caps: Caps{Agent: 150_000},
			steps: []step{spender(20000), spender(1), nothingCall()},
			check: func(t *testing.T, res Result, l *memLedger) {
				if res.End != EndDone || len(res.Agents) != 2 {
					t.Fatalf("end %s, %d agents", res.End, len(res.Agents))
				}
				first := res.Agents[0]
				if first.Stop != StopStarved || first.Starve == nil || *first.Starve != (Starve{PartAgent, CapAgent}) || first.Calls != 1 {
					t.Fatalf("first agent %+v", first)
				}
				if res.Agents[1].Stop != StopAnswered && res.Agents[1].Stop != StopSilent {
					t.Fatalf("second agent %+v", res.Agents[1])
				}
			},
		},
		{
			name: "the run's cap ends the run, naming the agent", caps: Caps{Agent: 500_000, Run: 120_000},
			steps: []step{spender(20000), spender(1), nothingCall()},
			check: func(t *testing.T, res Result, l *memLedger) {
				if res.End != EndStarved || res.Starve == nil || *res.Starve != (Starve{PartAgent, CapRun}) {
					t.Fatalf("end %s starve %v", res.End, res.Starve)
				}
				if len(res.Agents) != 1 {
					t.Fatalf("%d agents ran", len(res.Agents))
				}
			},
		},
		{
			name: "the month's cap ends the run", month: &Month{Cap: 50_000},
			steps: []step{nothingCall()},
			check: func(t *testing.T, res Result, l *memLedger) {
				if res.End != EndStarved || *res.Starve != (Starve{PartAgent, CapMonth}) || res.Agents[0].Calls != 0 || l.calls != 0 {
					t.Fatalf("end %s starve %v agent %+v", res.End, res.Starve, res.Agents[0])
				}
			},
		},
		{
			name: "the swarm may not reserve what the hunts' due runs need", month: &Month{Cap: 150_000, DueHuntRuns: 2},
			steps: []step{nothingCall()},
			check: func(t *testing.T, res Result, l *memLedger) {
				if res.End != EndStarved || *res.Starve != (Starve{PartAgent, CapHuntReserve}) || l.calls != 0 {
					t.Fatalf("end %s starve %v", res.End, res.Starve)
				}
			},
		},
		{
			name: "the same month with no hunts due runs", month: &Month{Cap: 150_000},
			steps: []step{nothingCall()},
			check: func(t *testing.T, res Result, l *memLedger) {
				if res.End != EndDone || l.calls == 0 {
					t.Fatalf("end %s starve %v", res.End, res.Starve)
				}
			},
		},
		{
			name: "the refuter's cap skips the refuter and keeps the finding", caps: Caps{Refuter: 20_000},
			steps:  []step{turn(2000, 200, use("query", queryCall())), turn(3000, 400, use("propose", "PROPOSAL"))},
			verify: concede(),
			check: func(t *testing.T, res Result, l *memLedger) {
				if len(res.Proposals) != 1 {
					t.Fatalf("%d proposals", len(res.Proposals))
				}
				p := res.Proposals[0]
				if _, ok := isVerified(p.Verdict); !ok || p.Refuter.Outcome != OutcomeSkipped || p.Refuter.Starve == nil || *p.Refuter.Starve != (Starve{PartRefuter, CapRefuter}) {
					t.Fatalf("refuter %+v verdict %T", p.Refuter, p.Verdict)
				}
				if res.End != EndDone {
					t.Fatalf("end %s: a refuter's own cap ends only the refuter", res.End)
				}
			},
		},
		{
			name: "the month's cap at the refuter ends the run and keeps what was proposed", after: 2,
			steps:  []step{turn(2000, 200, use("query", queryCall())), turn(3000, 400, use("propose", "PROPOSAL"))},
			verify: concede(),
			check: func(t *testing.T, res Result, l *memLedger) {
				if res.End != EndStarved || *res.Starve != (Starve{PartRefuter, CapMonth}) || len(res.Proposals) != 1 {
					t.Fatalf("end %s starve %v proposals %d", res.End, res.Starve, len(res.Proposals))
				}
				if _, ok := isVerified(res.Proposals[0].Verdict); !ok {
					t.Fatal("a refuter that never ran dropped the finding")
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ask := &scripted{steps: withProposal(t, tt.steps)}
			verify := tt.verify
			if verify == nil {
				verify = concede()
			}
			env, ledger, _ := testEnv(newWorld(), ask, verify)
			env.Caps = tt.caps
			if tt.month != nil {
				ledger.month = *tt.month
			}
			if tt.after > 0 {
				env.Ledger = &refuseAfter{memLedger: ledger, n: tt.after}
			}
			res, err := RunSwarm(context.Background(), env, Input{Signals: twoLenses(t)})
			if err != nil {
				t.Fatal(err)
			}
			tt.check(t, res, ledger)
			// whatever came of it, every reservation was settled and the run's spend is what the month was charged
			if len(ledger.settled) != ledger.calls || res.Spent != ledger.month.Swarm {
				t.Fatalf("settled %d of %d; run spent %d, month charged %d", len(ledger.settled), ledger.calls, res.Spent, ledger.month.Swarm)
			}
		})
	}
}

// withProposal swaps the "PROPOSAL" placeholder of a scripted propose call for the valid proposal on s1.
func withProposal(t testing.TB, steps []step) []step {
	out := make([]step, len(steps))
	for i, s := range steps {
		cs := make([]llm.Chunk, len(s.chunks))
		for j, c := range s.chunks {
			if u, ok := c.(llm.ToolUse); ok && string(u.Input) == "PROPOSAL" {
				u.Input = []byte(mustJSON(t, signalProposal()))
				c = u
			}
			cs[j] = c
		}
		s.chunks = cs
		out[i] = s
	}
	return out
}

func TestSpendIsSettledWhenAReadFails(t *testing.T) {
	// a model that spends and then has its read refused still pays: the reservation settles to what was used
	w := newWorld()
	w.onRead = func(int, []json.RawMessage) (*Reply, error) {
		return nil, &ReadError{Why: ReadThrottled, Err: context.Canceled}
	}
	env, ledger, _ := testEnv(w, goodAgent(t), concede())
	res, _ := RunSwarm(context.Background(), env, Input{Signals: scored(flagSignal(t))})
	if res.End != EndReads || res.ReadErr.Why != ReadThrottled || res.Spent == 0 || res.Spent != ledger.month.Swarm {
		t.Fatalf("end %s spent %d month %d", res.End, res.Spent, ledger.month.Swarm)
	}
}

var _ findings.Verdict
