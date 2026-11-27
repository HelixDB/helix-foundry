package helixgateway

import (
	"context"
	"slices"
	"sync"
	"time"
)

// LocalPacer is the process's pacer: a standalone install's one Foundry
// process sends every Helix request, so one pacer sees them all.
var LocalPacer = NewPacer(time.Second, 2)

// Pacer paces Background queries per tenant, in process: one a Every, a
// Burst at most after a quiet spell, and none while any Interactive query to
// the tenant is in flight. Background queries of a tenant go in arrival
// order. A Pacer keeps a few bytes for each tenant it has seen, which is a
// standalone install's handful of databases.
type Pacer struct {
	every time.Duration
	burst float64
	now   func() time.Time

	mu      sync.Mutex
	tenants map[string]*tenantPace
}

// tenantPace is one tenant's bucket and queue.
type tenantPace struct {
	// interactive counts the tenant's Interactive queries in flight.
	interactive int
	// tokens is the bucket as of at; a Background query takes one.
	tokens float64
	at     time.Time
	// queue holds Background queries waiting, first in first out.
	queue []*waiter
	// timer fires when the head of the queue may have a token.
	timer *time.Timer
}

// waiter is one Background query waiting; granted is set under the Pacer's
// lock together with closing ready, so a waiter that gives up knows whether
// it holds a token.
type waiter struct {
	ready   chan struct{}
	granted bool
}

// NewPacer paces each tenant's Background queries one every `every`, with
// room for burst at once after a quiet spell.
func NewPacer(every time.Duration, burst int) *Pacer {
	if every <= 0 || burst < 1 {
		panic("helixgateway: a pacer needs a positive interval and burst")
	}
	return &Pacer{every: every, burst: float64(burst), now: time.Now, tenants: map[string]*tenantPace{}}
}

// Acquire is a query's turn: an Interactive one is counted at once, and a
// Background one waits for its token and for the tenant to have no
// Interactive query in flight. The caller releases when the query is done
// (any number of times: only the first counts); a Background release does
// nothing, as its token is spent. An error is ctx's, with nothing held: a
// query that gives up leaves no token and no place in the queue.
func (p *Pacer) Acquire(ctx context.Context, tenant string, priority Priority) (release func(), err error) {
	p.mu.Lock()
	t := p.tenants[tenant]
	if t == nil {
		t = &tenantPace{tokens: p.burst, at: p.now()}
		p.tenants[tenant] = t
	}
	if _, background := priority.(background); !background {
		t.interactive++
		p.mu.Unlock()
		var once sync.Once
		return func() {
			once.Do(func() {
				p.mu.Lock()
				defer p.mu.Unlock()
				t.interactive--
				p.dispatch(t)
			})
		}, nil
	}
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return nil, err
	}
	w := &waiter{ready: make(chan struct{})}
	t.queue = append(t.queue, w)
	p.dispatch(t)
	p.mu.Unlock()
	select {
	case <-w.ready:
		return func() {}, nil
	case <-ctx.Done():
		p.mu.Lock()
		defer p.mu.Unlock()
		if w.granted {
			t.tokens = min(t.tokens+1, p.burst)
		} else {
			t.queue = slices.DeleteFunc(t.queue, func(q *waiter) bool { return q == w })
		}
		p.dispatch(t)
		return nil, ctx.Err()
	}
}

// dispatch grants tokens to the head of t's queue while the tenant has no
// Interactive query in flight, and arms the timer for the next token. The
// lock is held.
func (p *Pacer) dispatch(t *tenantPace) {
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	for len(t.queue) > 0 && t.interactive == 0 {
		now := p.now()
		t.tokens = min(t.tokens+float64(now.Sub(t.at))/float64(p.every), p.burst)
		t.at = now
		if t.tokens < 1 {
			t.timer = time.AfterFunc(time.Duration((1-t.tokens)*float64(p.every)), func() {
				p.mu.Lock()
				defer p.mu.Unlock()
				p.dispatch(t)
			})
			return
		}
		t.tokens--
		w := t.queue[0]
		t.queue = t.queue[1:]
		w.granted = true
		close(w.ready)
	}
}
