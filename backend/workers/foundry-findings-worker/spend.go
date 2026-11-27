package foundryfindingsworker

import (
	"context"
	"sync"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// settleWait is how long settling a reservation may take after its work was cancelled: the money
// reserved is returned either way.
const settleWait = 15 * time.Second

// spendLedger is the Ledger over a workspace's month in the store: each reservation is the most a call
// can cost counting its retries, taken against the month's cap and the hunt share before the call, and
// settled to what it cost after. The store enforces the 60% hunt share and what the active hunts' weekly
// runs still need.
type spendLedger struct {
	db    findingsStore
	ws    string
	ont   string
	month time.Time
	// cap is the month's cap: the owner's setting, else the host's default.
	cap int64

	mu    sync.Mutex
	spent int64
}

// monthOf is the first of the month of now, UTC.
func monthOf(now time.Time) time.Time {
	n := now.UTC()
	return time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// Spent is what the run has settled.
func (l *spendLedger) Spent() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.spent
}

func (l *spendLedger) Reserve(ctx context.Context, c model.FoundryFindingsComponent, micros int64) (Reservation, error) {
	stop, err := l.db.ReserveFoundryFindingSpend(ctx, model.FoundryFindingsSpendRequest{
		WorkspaceID: l.ws, OntologyID: l.ont, Component: c, Month: l.month, Micros: micros, Cap: l.cap,
	})
	if err != nil {
		return nil, err
	}
	if stop != model.FoundryFindingsSpendFits {
		return nil, &CapError{Stop: stop}
	}
	return &reservation{l: l, c: c, reserved: micros}, nil
}

type reservation struct {
	l        *spendLedger
	c        model.FoundryFindingsComponent
	reserved int64
	once     sync.Once
	err      error
}

// Settle records what the call cost, at most what was reserved.
func (r *reservation) Settle(ctx context.Context, actual int64) error {
	r.once.Do(func() {
		used := min(max(actual, 0), r.reserved)
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleWait)
		defer cancel()
		r.err = r.l.db.SettleFoundryFindingSpend(sctx, r.l.ws, r.l.ont, r.l.month, r.c, r.reserved, used)
		if r.err == nil {
			r.l.mu.Lock()
			r.l.spent += used
			r.l.mu.Unlock()
		}
	})
	return r.err
}
