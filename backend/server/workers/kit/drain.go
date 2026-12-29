package kit

import (
	"context"
	"sync"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

// Drain claims jobs with next while a slot of slots is free and next finds
// work, and runs each on a goroutine of its own, which holds its slot until
// it ends and is counted in running, so a worker's Stop can wait for it. next
// returns the claimed job as the function that runs it, or nil when nothing
// is due. A claim that fails is logged as failed and ends the drain: the next
// tick tries again. Drain reports whether it claimed any.
//
// slots is a channel of the worker's concurrency: a token in it is a job
// running here.
func Drain(ctx context.Context, slots chan struct{}, running *sync.WaitGroup, failed string,
	next func(context.Context) (run func(context.Context), err error)) (claimed bool) {
	for ctx.Err() == nil {
		select {
		case slots <- struct{}{}:
		default:
			return claimed
		}
		run, err := next(ctx)
		if err != nil || run == nil {
			<-slots
			if err != nil {
				log.From(ctx).Error(failed, "err", err)
			}
			return claimed
		}
		claimed = true
		running.Add(1)
		go func() {
			defer running.Done()
			defer func() { <-slots }()
			run(ctx)
		}()
	}
	return claimed
}
