package kit

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

// Lease is the lease a worker holds on a job while it works on it: how to
// renew it, and what to say when it is lost or a renewal fails.
type Lease struct {
	// Every is how often Renew is called: a third of the lease, so two
	// renewals may fail before it lapses.
	Every time.Duration
	// Renew extends the lease. It returns Gone (or an error wrapping it) once
	// the job is no longer this worker's.
	Renew func(context.Context) error
	Gone  error
	// Lost is logged, with Attrs, when the lease is gone. Failed is logged,
	// with Attrs and the error, when a renewal fails any other way; the next
	// tick tries again. Either left empty logs nothing.
	Lost, Failed string
	Attrs        []any

	// Fence, when positive, stops work a lapsed lease no longer covers: once
	// no renewal has succeeded for Fence, the lease is taken as lost, Lapsed
	// is logged with Attrs, and cancel runs. A worker sets it short of the
	// lease by what its last write may take, so nothing it starts lands
	// after another worker could have claimed the job. The lease is taken to
	// have begun when Hold was called.
	Fence  time.Duration
	Lapsed string
	// RenewWithin bounds one renewal. Zero bounds it by the fence, so a
	// database that hangs is one that fails; with no fence, by ctx alone.
	RenewWithin time.Duration
}

// Hold renews l in the background until the returned stop is called or ctx is
// done. Once the lease is gone, or its fence passes, it calls cancel, which
// the caller made for the work the lease covers, and renews no more. stop
// waits for the renewing to end and reports whether the lease was lost.
func (l Lease) Hold(ctx context.Context, cancel context.CancelFunc) (stop func() (lost bool)) {
	done := make(chan struct{})
	var lost atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(l.Every)
		defer ticker.Stop()
		// A nil channel never fires: no fence, no lapse.
		var lapsed <-chan time.Time
		var fence *time.Timer
		var deadline time.Time
		if l.Fence > 0 {
			deadline = time.Now().Add(l.Fence)
			fence = time.NewTimer(l.Fence)
			defer fence.Stop()
			lapsed = fence.C
		}
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-lapsed:
				if l.Lapsed != "" {
					log.From(ctx).Warn(l.Lapsed, l.Attrs...)
				}
				lost.Store(true)
				cancel()
				return
			case <-ticker.C:
				renewed := time.Now()
				err := l.renew(ctx, deadline)
				switch {
				case errors.Is(err, l.Gone):
					if l.Lost != "" {
						log.From(ctx).Warn(l.Lost, l.Attrs...)
					}
					lost.Store(true)
					cancel()
					return
				case err != nil:
					if l.Failed != "" {
						log.From(ctx).Warn(l.Failed, append(l.Attrs[:len(l.Attrs):len(l.Attrs)], "err", err)...)
					}
				case fence != nil:
					deadline = renewed.Add(l.Fence)
					fence.Reset(time.Until(deadline))
				}
			}
		}
	}()
	return func() bool {
		close(done)
		wg.Wait()
		return lost.Load()
	}
}

// renew calls Renew within RenewWithin, else by the fence's deadline, else
// under ctx alone.
func (l Lease) renew(ctx context.Context, deadline time.Time) error {
	switch {
	case l.RenewWithin > 0:
		renewCtx, cancel := context.WithTimeout(ctx, l.RenewWithin)
		defer cancel()
		return l.Renew(renewCtx)
	case !deadline.IsZero():
		renewCtx, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		return l.Renew(renewCtx)
	}
	return l.Renew(ctx)
}
