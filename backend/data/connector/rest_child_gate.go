package connector

import (
	"context"
	"sync"
	"time"
)

// restChildGate drains in-flight attempts on a rate limit, then admits one
// at a time for the remainder of the read. All workers share the cooldown.
type restChildGate struct {
	mu       sync.Mutex
	changed  chan struct{}
	inFlight int
	until    time.Time
}

func (g *restChildGate) acquire(ctx context.Context) (func(time.Duration), bool, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		g.mu.Lock()
		wait := time.Until(g.until)
		serial := !g.until.IsZero()
		if !serial || g.inFlight == 0 && wait <= 0 {
			g.inFlight++
			g.mu.Unlock()
			return g.release, serial, nil
		}
		changed := g.changed
		g.mu.Unlock()

		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
			case <-changed:
			case <-timer.C:
			}
			timer.Stop()
		} else {
			select {
			case <-ctx.Done():
			case <-changed:
			}
		}
	}
}

func (g *restChildGate) release(wait time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if wait > 0 {
		if until := time.Now().Add(wait); until.After(g.until) {
			g.until = until
		}
	}
	g.inFlight--
	close(g.changed)
	g.changed = make(chan struct{})
}
