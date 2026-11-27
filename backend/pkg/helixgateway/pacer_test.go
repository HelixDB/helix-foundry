package helixgateway

import (
	"context"
	"sync"
	"testing"
	"time"
)

// Background queries of a tenant go one every interval after a burst, and the
// bucket of one tenant is not another's.
func TestPacerPacesBackground(t *testing.T) {
	p := NewPacer(40*time.Millisecond, 2)
	start := time.Now()
	for i := range 2 {
		if _, err := p.Acquire(context.Background(), "a", Background); err != nil {
			t.Fatal(err)
		}
		if time.Since(start) > 20*time.Millisecond {
			t.Fatalf("query %d of the burst waited %s", i, time.Since(start))
		}
	}
	if _, err := p.Acquire(context.Background(), "b", Background); err != nil || time.Since(start) > 20*time.Millisecond {
		t.Fatalf("another tenant waited %s (err %v)", time.Since(start), err)
	}
	if _, err := p.Acquire(context.Background(), "a", Background); err != nil {
		t.Fatal(err)
	}
	if got := time.Since(start); got < 35*time.Millisecond {
		t.Fatalf("the third query went after %s, before a token was due", got)
	}
}

// People first: no Background query of a tenant goes while one of its
// Interactive queries is in flight, however full the bucket; other tenants
// are not held.
func TestPacerDefersToInteractive(t *testing.T) {
	p := NewPacer(time.Millisecond, 2)
	release, err := p.Acquire(context.Background(), "a", Interactive)
	if err != nil {
		t.Fatal(err)
	}
	second, _ := p.Acquire(context.Background(), "a", Interactive)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = p.Acquire(context.Background(), "a", Background)
	}()
	if _, err := p.Acquire(context.Background(), "b", Background); err != nil {
		t.Fatalf("another tenant's background query was held: %v", err)
	}
	select {
	case <-done:
		t.Fatal("a background query went while two interactive ones were in flight")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	release() // counted once
	select {
	case <-done:
		t.Fatal("a background query went while one interactive query was in flight")
	case <-time.After(30 * time.Millisecond):
	}
	second()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the background query never went once the interactive ones ended")
	}
}

// Waiting Background queries of a tenant go in the order they came.
func TestPacerFirstInFirstOut(t *testing.T) {
	p := NewPacer(15*time.Millisecond, 1)
	if _, err := p.Acquire(context.Background(), "a", Background); err != nil {
		t.Fatal(err)
	}
	var (
		mu    sync.Mutex
		order []int
		wg    sync.WaitGroup
	)
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := p.Acquire(context.Background(), "a", Background); err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			order = append(order, i)
			mu.Unlock()
		}()
		time.Sleep(5 * time.Millisecond) // arrive in order
	}
	wg.Wait()
	for i, got := range order {
		if got != i {
			t.Fatalf("order = %v", order)
		}
	}
}

// A query that gives up while waiting leaves nothing behind: no place in
// the queue, no token taken, and the next one goes on schedule.
func TestPacerCancellationLeaksNothing(t *testing.T) {
	p := NewPacer(time.Hour, 1)
	if _, err := p.Acquire(context.Background(), "a", Background); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errs := make(chan error)
	go func() { _, err := p.Acquire(ctx, "a", Background); errs <- err }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-errs; err != context.Canceled {
		t.Fatalf("err = %v", err)
	}
	pre, cancelPre := context.WithCancel(context.Background())
	cancelPre()
	if _, err := p.Acquire(pre, "a", Background); err != context.Canceled {
		t.Fatalf("a cancelled context went: %v", err)
	}
	p.mu.Lock()
	queued, interactive := len(p.tenants["a"].queue), p.tenants["a"].interactive
	p.mu.Unlock()
	if queued != 0 || interactive != 0 {
		t.Fatalf("queue %d, interactive %d", queued, interactive)
	}

	// An interactive query cancelled in flight still releases, once its caller does.
	release, _ := p.Acquire(context.Background(), "a", Interactive)
	release()
	p.mu.Lock()
	interactive = p.tenants["a"].interactive
	p.mu.Unlock()
	if interactive != 0 {
		t.Fatalf("interactive = %d after release", interactive)
	}
}

// A query granted its token at the moment its context ends either keeps the
// token (and its caller goes) or gives it back (and the caller sees the
// error): never both, never neither.
func TestPacerGrantedAndCancelledTogether(t *testing.T) {
	for range 200 {
		p := NewPacer(time.Hour, 1)
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		p.now = func() time.Time { // the second call is dispatch's, before the caller selects
			if calls++; calls == 2 {
				cancel()
			}
			return time.Now()
		}
		_, err := p.Acquire(ctx, "a", Background)
		p.mu.Lock()
		if calls < 2 {
			t.Fatal("the cancellation never raced the grant")
		}
		tokens := p.tenants["a"].tokens
		p.mu.Unlock()
		if (err == nil) != (tokens < 1) {
			t.Fatalf("err = %v with %v tokens left", err, tokens)
		}
	}
}

// Many people and many Foundry workers at once never strand a query.
func TestPacerConcurrent(t *testing.T) {
	p := NewPacer(time.Millisecond, 4)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			priority := Background
			if i%3 == 0 {
				priority = Interactive
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			release, err := p.Acquire(ctx, "a", priority)
			if err != nil {
				t.Error(err)
				return
			}
			time.Sleep(time.Millisecond)
			release()
		}()
	}
	wg.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	if tp := p.tenants["a"]; tp.interactive != 0 || len(tp.queue) != 0 {
		t.Fatalf("interactive %d, queued %d", tp.interactive, len(tp.queue))
	}
}

func TestNewPacerRefusesNothing(t *testing.T) {
	for _, bad := range []func(){func() { NewPacer(0, 1) }, func() { NewPacer(time.Second, 0) }} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("a pacer that admits nothing was made")
				}
			}()
			bad()
		}()
	}
}
