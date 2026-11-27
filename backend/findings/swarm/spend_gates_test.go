package swarm

import (
	"context"
	"encoding/json"
	"iter"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/findings"
)

// The spend gates of plan §14: a fake llm.Model with retries under two replicas overshoots by 0; a soak of 100 runs
// stays within $2 a swarm run and $1.25 a hunt goal; and the swarm and the hunts share a month by the 60% rule
// without either starving the other.

// burner is a model that spends as much as it may. It reads a quarter of a byte of the request a token, which is
// above what real text costs, writes the most a call may, and (every `retry`th call, the first attempt)
// is refused after it spent, so the retry pays again. It never ends its conversation: the caps do.
type burner struct {
	mu    sync.Mutex
	n     int
	retry int
	tool  string
}

func (b *burner) Stream(_ context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	b.mu.Lock()
	b.n++
	n := b.n
	b.mu.Unlock()
	size := len(r.System)
	if raw, err := json.Marshal(r.Messages); err == nil {
		size += len(raw)
	}
	usage := llm.Usage{In: int64(size) / 4, Out: int64(r.MaxOutput)}
	return func(yield func(llm.Chunk, error) bool) {
		if b.retry > 0 && n%b.retry == 0 {
			if !yield(usage, nil) {
				return
			}
			yield(nil, &llm.Error{Kind: llm.ErrRateLimited})
			return
		}
		tool := b.tool
		if tool == "" {
			tool = "schema"
		}
		_ = yield(llm.ToolUse{ID: "t", Name: tool, Input: json.RawMessage(`{}`)}, nil) && yield(usage, nil) && yield(llm.Stop{Reason: llm.StopToolUse}, nil)
	}
}

// peakLedger records the most the month ever held, reserved or settled.
type peakLedger struct {
	*memLedger
	peak int64
}

func (l *peakLedger) Reserve(ctx context.Context, c Component, micros int64) (Reservation, error) {
	res, err := l.memLedger.Reserve(ctx, c, micros)
	if err != nil {
		return nil, err
	}
	l.see()
	return peakRes{res, l}, nil
}

func (l *peakLedger) see() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.peak = max(l.peak, l.month.used())
}

type peakRes struct {
	Reservation
	l *peakLedger
}

func (r peakRes) Settle(ctx context.Context, actual int64) error {
	err := r.Reservation.Settle(ctx, actual)
	r.l.see()
	return err
}

func quickRetries(t *testing.T) {
	t.Helper()
	was := retryWait
	retryWait = time.Millisecond
	t.Cleanup(func() { retryWait = was })
}

// Two replicas of the worker run swarms against one month with a model that is refused and retried: the ledger never
// holds more than the month's cap, so the month is never overshot, and every reservation is settled.
func TestTwoReplicasWithRetriesNeverOvershoot(t *testing.T) {
	quickRetries(t)
	const monthCap = 1_500_000
	ledger := &peakLedger{memLedger: &memLedger{month: Month{Cap: monthCap}}}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var spent int64
	starved := 0
	for replica := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 6 {
				ask := &burner{retry: 2 + replica}
				env, _, _ := testEnv(newWorld(), nil, concede())
				env.Ask, env.Ledger = llm.Binding{Model: ask, Pricer: pricer}, ledger
				res, err := RunSwarm(context.Background(), env, Input{Signals: twoLenses(t)})
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				spent += res.Spent
				if res.End == EndStarved {
					starved++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ledger.peak > monthCap {
		t.Fatalf("the month held %d of %d", ledger.peak, monthCap)
	}
	if ledger.month.Swarm > monthCap || ledger.month.Swarm != spent {
		t.Fatalf("charged %d, runs spent %d, cap %d", ledger.month.Swarm, spent, monthCap)
	}
	if len(ledger.settled) != ledger.calls {
		t.Fatalf("settled %d of %d reservations", len(ledger.settled), ledger.calls)
	}
	if starved == 0 {
		t.Fatal("the month never ran out: the test spent too little to prove anything")
	}
}

// A hundred swarm runs and a hundred hunt goals' runs, on models that retry and are priced up to burn every cap:
// no swarm run passes $2 and no hunt goal, its hunter and its lead refuter together, passes $1.25.
func TestSoakStaysWithinTheCaps(t *testing.T) {
	quickRetries(t)
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(7, 11))
	expensive := llm.Pricer{Input: pricer.Input * 2, Output: pricer.Output * 2}
	var swarmTotal, huntTotal int64
	capped := 0
	for i := range 100 {
		binding := func(b *burner) llm.Binding {
			if i%2 == 0 {
				return llm.Binding{Model: b, Pricer: expensive}
			}
			return llm.Binding{Model: b, Pricer: pricer}
		}
		retry := rng.IntN(4)

		env, ledger, _ := testEnv(newWorld(), nil, nil)
		env.Ask, env.Verify = binding(&burner{retry: retry}), binding(&burner{retry: retry, tool: "concede"})
		res, err := RunSwarm(ctx, env, Input{Signals: twoLenses(t)})
		if err != nil {
			t.Fatal(err)
		}
		if res.Spent > RunCap || res.Spent != ledger.month.Swarm || len(ledger.settled) != ledger.calls {
			t.Fatalf("run %d spent %d (cap %d), month charged %d, settled %d of %d", i, res.Spent, RunCap, ledger.month.Swarm, len(ledger.settled), ledger.calls)
		}
		swarmTotal += res.Spent
		for _, a := range res.Agents {
			if a.Starve != nil {
				capped++
			}
		}

		henv, hledger, _ := huntEnv(t, nil, newSubjects(1))
		henv.Ask = binding(&burner{retry: retry})
		hres, err := RunHunter(ctx, henv, HuntIn{Goal: huntGoal(t)})
		if err != nil {
			t.Fatal(err)
		}
		lenv, _, _ := testEnv(leadWorld(nil), nil, nil)
		lenv.Verify, lenv.Ledger = binding(&burner{retry: retry, tool: "schema"}), hledger
		lres, err := RefuteLeads(ctx, lenv, LeadRefuteIn{Leads: []findings.Candidate{leadLike(t, "overdue", 412)}})
		if err != nil {
			t.Fatal(err)
		}
		goal := hres.Spent + lres.Spent
		if hres.Spent > HunterCap || lres.Spent > LeadRefuterCap || goal > HuntRunCap || goal != hledger.month.Hunt {
			t.Fatalf("hunt %d spent hunter %d (cap %d) and lead refuter %d (cap %d); month charged %d", i, hres.Spent, HunterCap, lres.Spent, LeadRefuterCap, hledger.month.Hunt)
		}
		huntTotal += goal
		if hres.End == EndStarved {
			capped++
		}
	}
	if capped == 0 {
		t.Fatal("no run reached a cap: the soak proves nothing")
	}
	t.Logf("100 swarm runs spent $%.2f (≤ $2 each), 100 hunt goals $%.2f (≤ $1.25 each); %d runs hit a cap", float64(swarmTotal)/1e6, float64(huntTotal)/1e6, capped)
}

// spendIn makes reservations of chunk micros on a purse of limit until a cap refuses, settling each in full, and
// returns what it held.
func spendIn(ctx context.Context, l Ledger, c Component, cap Cap, limit, chunk int64) int64 {
	p := NewPurse(l, c, cap, limit)
	for {
		h, err := p.Reserve(ctx, chunk)
		if err != nil {
			return p.Spent()
		}
		_ = h.Settle(ctx, chunk)
	}
}

// A month of daily swarm runs and weekly hunts on the 60% rule: whichever goes first each day, every due hunt run
// gets its whole allowance, however greedy the swarm, and the swarm still gets the 40% the hunts may not take, however
// many hunts there are.
func TestTheSwarmAndTheHuntsShareTheMonthWithoutStarving(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		goals      int64
		huntsFirst bool
	}{{"three goals, the swarm first", 3, false}, {"three goals, the hunts first", 3, true}, {"ten goals, the swarm first", 10, false}, {"ten goals, the hunts first", 10, true}} {
		t.Run(tc.name, func(t *testing.T) {
			const monthCap = 60_000_000
			l := &memLedger{month: Month{Cap: monthCap, DueHuntRuns: tc.goals * 4}}
			var hunted, swarmed, fullRuns, shortRuns int64
			for day := range 30 {
				hunts := func() {
					if day%7 != 0 || day/7 >= 4 {
						return
					}
					for range tc.goals {
						got := spendIn(ctx, l, Hunt, CapHunter, HuntRunCap, 125_000)
						l.mu.Lock()
						l.month.DueHuntRuns--
						l.mu.Unlock()
						hunted += got
						if got == HuntRunCap {
							fullRuns++
						} else {
							shortRuns++
						}
					}
				}
				if tc.huntsFirst {
					hunts()
				}
				swarmed += spendIn(ctx, l, Swarm, CapRun, RunCap, 100_000)
				if !tc.huntsFirst {
					hunts()
				}
			}
			if l.month.used() > monthCap {
				t.Fatalf("the month holds %d of %d", l.month.used(), monthCap)
			}
			if tc.goals == 3 && (shortRuns != 0 || fullRuns != 12) {
				t.Fatalf("hunts within their share: %d runs full, %d short; the swarm took what they needed", fullRuns, shortRuns)
			}
			if hunted > monthCap*HuntSharePercent/100 {
				t.Fatalf("the hunts took %d, past their share", hunted)
			}
			if swarmed < monthCap*(100-HuntSharePercent)/100 {
				t.Fatalf("the swarm got %d, under the 40%% the hunts may not take", swarmed)
			}
			t.Logf("hunts $%.2f (%d full runs, %d short), swarm $%.2f of $%d", float64(hunted)/1e6, fullRuns, shortRuns, float64(swarmed)/1e6, monthCap/1_000_000)
		})
	}
}
