package swarm

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
)

// Caps, in millionths of a US dollar (§12, decision 8).
const (
	// RunCap is one swarm run, refuters included.
	RunCap int64 = 2_000_000
	// AgentCap is one lens agent; RefuterCap one model refuter.
	AgentCap   int64 = 300_000
	RefuterCap int64 = 150_000
	// HunterCap is one hunt goal's hunter and LeadRefuterCap its lead refuter.
	HunterCap      int64 = 1_000_000
	LeadRefuterCap int64 = 250_000
	// HuntRunCap is what a hunt goal's run may spend, and what a due hunt reserves.
	HuntRunCap = HunterCap + LeadRefuterCap
	// DraftCap is one hunt draft (api's, listed so the month's rule has every cap).
	DraftCap int64 = 100_000
	// HuntSharePercent is the most of the month hunts may reserve.
	HuntSharePercent = 60
)

// Component is what spends: a row of `foundry_finding_spend`.
type Component string

const (
	// Swarm is the lens agents and their refuters.
	Swarm Component = "swarm"
	// Hunt is a hunt goal's hunter and lead refuter.
	Hunt Component = "hunt"
	// Draft is a hunt draft.
	Draft Component = "draft"
)

// Cap is the limit that stopped a reservation: a closed set. Coverage names it, so a
// person sees which allowance ran out.
type Cap string

const (
	CapAgent       Cap = "agent"
	CapRefuter     Cap = "refuter"
	CapHunter      Cap = "hunter"
	CapLeadRefuter Cap = "lead_refuter"
	CapRun         Cap = "run"
	// CapMonth is the workspace's monthly allowance; CapHuntShare the 60% hunts may reserve of it;
	// CapHuntReserve what the swarm and drafts may not reserve into: the active hunts' remaining weekly runs.
	CapMonth       Cap = "month"
	CapHuntShare   Cap = "hunt_share"
	CapHuntReserve Cap = "hunt_reserve"
)

// CapError says a reservation did not fit under Cap. Model work stops, and only model work.
type CapError struct{ Cap Cap }

func (e *CapError) Error() string { return "model spend: the " + string(e.Cap) + " cap has no room" }

// Starved reports whether err is a CapError, and which cap.
func Starved(err error) (Cap, bool) {
	var ce *CapError
	if errors.As(err, &ce) {
		return ce.Cap, true
	}
	return "", false
}

// Ledger is the workspace's month: the worker implements it over the store's
// ReserveFoundryFindingSpend and SettleFoundryFindingSpend (a settings row locked FOR UPDATE, so
// replicas never overshoot together). Reserve takes micros against the component's share of the month and
// returns a *CapError{CapMonth|CapHuntShare|CapHuntReserve} when it does not fit (Month.Allows is the rule).
type Ledger interface {
	Reserve(ctx context.Context, c Component, micros int64) (Reservation, error)
}

// Reservation is micros held on the month until it is settled to what the call cost.
type Reservation interface {
	// Settle replaces the reservation with actual, however much was spent (a failed call too).
	Settle(ctx context.Context, actual int64) error
}

// Month is a workspace's spend for the month, as the ledger rule needs it.
type Month struct {
	// Cap is `monthly_usd`; zero allows nothing.
	Cap int64
	// Swarm, Hunt and Draft are each component's settled and reserved micros.
	Swarm, Hunt, Draft int64
	// DueHuntRuns is the weekly runs the active hunts still have this month.
	DueHuntRuns int64
}

func (m Month) used() int64 { return m.Swarm + m.Hunt + m.Draft }

// Allows is the month's rule for reserving micros as c: the whole month has room, hunts stay within 60%
// of it, and the swarm and drafts leave what the active hunts' remaining runs need (each HuntRunCap, but
// never more than the hunts' share still holds).
//
//	Month{Cap: 10_000_000, DueHuntRuns: 2}.Allows(Swarm, 1_000_000) // nil: the hunts' 2.5 are kept
func (m Month) Allows(c Component, micros int64) error {
	switch {
	case micros < 0:
		return fmt.Errorf("model spend: a reservation of %d", micros)
	case m.used()+micros > m.Cap:
		return &CapError{CapMonth}
	}
	share := m.Cap * HuntSharePercent / 100
	switch c {
	case Hunt:
		if m.Hunt+micros > share {
			return &CapError{CapHuntShare}
		}
	case Swarm, Draft:
		need := min(m.DueHuntRuns*HuntRunCap, max(0, share-m.Hunt))
		if m.used()+micros+need > m.Cap {
			return &CapError{CapHuntReserve}
		}
	default:
		return fmt.Errorf("model spend: unknown component %q", c)
	}
	return nil
}

// Purse is a bounded allowance of a run or an agent: a limit of micros, held or settled, under a
// parent that has its own. A reservation must fit every limit up to the root, then the Ledger's month.
// Reserving takes the maximum a call can cost; settling puts back what it did.
type Purse struct {
	mu     *sync.Mutex
	cap    Cap
	limit  int64
	used   int64
	parent *Purse
	// root only:
	ledger Ledger
	comp   Component
}

// NewPurse is a run's root purse of limit micros on component c's share of the month.
func NewPurse(l Ledger, c Component, cap Cap, limit int64) *Purse {
	return &Purse{mu: &sync.Mutex{}, cap: cap, limit: limit, ledger: l, comp: c}
}

// Child is an allowance inside p's: an agent's or a refuter's.
func (p *Purse) Child(cap Cap, limit int64) *Purse {
	return &Purse{mu: p.mu, cap: cap, limit: limit, parent: p}
}

// Spent is what the purse has held or settled so far.
func (p *Purse) Spent() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.used
}

// Left is what the purse may still reserve, whatever its parents allow.
func (p *Purse) Left() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	left := p.limit - p.used
	for q := p.parent; q != nil; q = q.parent {
		left = min(left, q.limit-q.used)
	}
	return max(left, 0)
}

// Hold is a reservation made against a purse chain.
type Hold struct {
	p    *Purse
	n    int64
	res  Reservation
	done bool
}

// Reserve holds micros on p, its parents and the month. The error is a *CapError naming the first limit
// it did not fit under, innermost first; nothing is held then.
func (p *Purse) Reserve(ctx context.Context, micros int64) (*Hold, error) {
	if micros < 0 {
		return nil, fmt.Errorf("model spend: a reservation of %d", micros)
	}
	p.mu.Lock()
	root := p
	for q := p; q != nil; q = q.parent {
		if q.used+micros > q.limit {
			p.mu.Unlock()
			return nil, &CapError{q.cap}
		}
		root = q
	}
	for q := p; q != nil; q = q.parent {
		q.used += micros
	}
	p.mu.Unlock()
	res, err := root.ledger.Reserve(ctx, root.comp, micros)
	if err != nil {
		p.add(-micros)
		return nil, err
	}
	return &Hold{p: p, n: micros, res: res}, nil
}

func (p *Purse) add(n int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for q := p; q != nil; q = q.parent {
		q.used += n
	}
}

// Settle replaces the hold with what the call cost. Only the first settle counts. An actual above the
// hold (an estimate that was too low) is charged as it is, so the month is never told less than was spent.
func (h *Hold) Settle(ctx context.Context, actual int64) error {
	if h.done {
		return nil
	}
	h.done = true
	h.p.add(actual - h.n)
	return h.res.Settle(ctx, actual)
}

// EstimateTokens is a deliberately high count of the tokens of n bytes of prompt (a token is at least
// three bytes of JSON), so a reservation is never below what the call costs.
func EstimateTokens(n int) int64 { return int64(n)/3 + 1 }

// CallMax is the most a model call can cost, retries included: attempts calls of in tokens read in full
// and out tokens written. A reservation of it is settled to the real cost afterwards.
//
//	CallMax(llm.Pricer{Input: 3000, Output: 15000}, 10_000, 1_500, 2) // 105,000 micros
func CallMax(p llm.Pricer, in, out int64, attempts int) int64 {
	return int64(attempts) * p.Micros(llm.Usage{In: in, Out: out})
}
