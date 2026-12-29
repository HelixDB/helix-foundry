package kit

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

var errGone = errors.New("gone")

func TestLeaseHold(t *testing.T) {
	t.Run("renews until stopped, and reports the lease kept", func(t *testing.T) {
		var calls atomic.Int32
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stop := Lease{Every: time.Millisecond, Gone: errGone, Renew: func(context.Context) error {
			calls.Add(1)
			return nil
		}}.Hold(ctx, cancel)
		waitFor(t, func() bool { return calls.Load() >= 3 })
		if lost := stop(); lost {
			t.Fatal("a lease that renewed reads as lost")
		}
		if ctx.Err() != nil {
			t.Fatal("the work was cancelled though the lease was kept")
		}
		after := calls.Load()
		time.Sleep(5 * time.Millisecond)
		if calls.Load() != after {
			t.Fatal("renewing went on after stop")
		}
	})

	t.Run("a lease that is gone cancels the work and renews no more", func(t *testing.T) {
		var calls atomic.Int32
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stop := Lease{Every: time.Millisecond, Gone: errGone, Lost: "lost", Renew: func(context.Context) error {
			calls.Add(1)
			return errGone
		}}.Hold(ctx, cancel)
		<-ctx.Done()
		if lost := stop(); !lost {
			t.Fatal("a gone lease reads as kept")
		}
		if n := calls.Load(); n != 1 {
			t.Fatalf("renewed %d times after the lease was gone, want 1", n)
		}
	})

	t.Run("a renewal that fails another way is tried again", func(t *testing.T) {
		var calls atomic.Int32
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stop := Lease{Every: time.Millisecond, Gone: errGone, Failed: "failed", Attrs: []any{"job", "j1"}, Renew: func(context.Context) error {
			calls.Add(1)
			return errors.New("the database is away")
		}}.Hold(ctx, cancel)
		waitFor(t, func() bool { return calls.Load() >= 3 })
		if lost := stop(); lost || ctx.Err() != nil {
			t.Fatal("a failed renewal counted as a lost lease")
		}
	})

	t.Run("the work's end stops the renewing", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		stop := Lease{Every: time.Hour, Gone: errGone, Renew: func(context.Context) error { return nil }}.Hold(ctx, cancel)
		cancel()
		if lost := stop(); lost {
			t.Fatal("a cancelled attempt reads as a lost lease")
		}
	})

	t.Run("a fence stops the work once no renewal has held for it", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stop := Lease{Every: time.Millisecond, Fence: 20 * time.Millisecond, Gone: errGone, Lapsed: "lapsed", Renew: func(context.Context) error {
			return errors.New("database away")
		}}.Hold(ctx, cancel)
		<-ctx.Done()
		if lost := stop(); !lost {
			t.Fatal("a lease past its fence reads as kept")
		}
	})

	t.Run("each renewal that holds moves the fence on", func(t *testing.T) {
		var calls atomic.Int32
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stop := Lease{Every: time.Millisecond, Fence: 50 * time.Millisecond, Gone: errGone, Renew: func(context.Context) error {
			calls.Add(1)
			return nil
		}}.Hold(ctx, cancel)
		time.Sleep(150 * time.Millisecond)
		if lost := stop(); lost || ctx.Err() != nil {
			t.Fatalf("a lease renewed %d times in three fences was fenced", calls.Load())
		}
	})

	t.Run("a renewal is bounded by RenewWithin, else by the fence", func(t *testing.T) {
		for name, l := range map[string]Lease{
			"within": {Every: time.Millisecond, RenewWithin: time.Minute},
			"fence":  {Every: time.Millisecond, Fence: time.Minute},
		} {
			bounded := make(chan bool, 1)
			l.Gone = errGone
			l.Renew = func(ctx context.Context) error {
				_, ok := ctx.Deadline()
				select {
				case bounded <- ok:
				default:
				}
				return nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			stop := l.Hold(ctx, cancel)
			if !<-bounded {
				t.Errorf("%s: the renewal ran with no deadline", name)
			}
			stop()
			cancel()
		}
	})
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(time.Millisecond)
	}
}
