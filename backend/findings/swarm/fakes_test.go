package swarm

import (
	"context"
	"sync"
)

// memLedger is a Ledger over a Month, applying Month.Allows as the store does.
type memLedger struct {
	mu    sync.Mutex
	month Month
	// calls counts reservations that were made; settled the actual amounts settled.
	calls   int
	settled []int64
}

func (l *memLedger) Reserve(_ context.Context, c Component, micros int64) (Reservation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.month.Allows(c, micros); err != nil {
		return nil, err
	}
	l.calls++
	l.add(c, micros)
	return &memRes{l: l, c: c, held: micros}, nil
}

func (l *memLedger) add(c Component, n int64) {
	switch c {
	case Swarm:
		l.month.Swarm += n
	case Hunt:
		l.month.Hunt += n
	case Draft:
		l.month.Draft += n
	}
}

type memRes struct {
	l    *memLedger
	c    Component
	held int64
}

func (r *memRes) Settle(_ context.Context, actual int64) error {
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	r.l.add(r.c, actual-r.held)
	r.l.settled = append(r.l.settled, actual)
	return nil
}

// openLedger never refuses.
func openLedger() *memLedger { return &memLedger{month: Month{Cap: 1 << 40}} }
