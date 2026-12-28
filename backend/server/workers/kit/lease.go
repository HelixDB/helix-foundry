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
	// tick tries again.
	Lost, Failed string
	Attrs        []any
}

// Hold renews l in the background until the returned stop is called or ctx is
// done. Once the lease is gone it calls cancel, which the caller made for the
// work the lease covers, and renews no more. stop waits for the renewing to
// end and reports whether the lease was lost.
func (l Lease) Hold(ctx context.Context, cancel context.CancelFunc) (stop func() (lost bool)) {
	done := make(chan struct{})
	var lost atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(l.Every)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				err := l.Renew(ctx)
				if errors.Is(err, l.Gone) {
					log.From(ctx).Warn(l.Lost, l.Attrs...)
					lost.Store(true)
					cancel()
					return
				}
				if err != nil {
					log.From(ctx).Warn(l.Failed, append(l.Attrs[:len(l.Attrs):len(l.Attrs)], "err", err)...)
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
