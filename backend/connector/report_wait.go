package connector

import (
	"context"
	"sync"
)

type reportWaitKey struct{}

// WithReportWait makes a read under ctx tell note when it starts and stops
// waiting for its vendor to build a report.
func WithReportWait(ctx context.Context, note func(waiting bool)) context.Context {
	return context.WithValue(ctx, reportWaitKey{}, note)
}

// reportWait notes a wait; call what it returns when the wait ends. Further
// calls change nothing.
func reportWait(ctx context.Context) func() {
	note, ok := ctx.Value(reportWaitKey{}).(func(bool))
	if !ok {
		return func() {}
	}
	note(true)
	return sync.OnceFunc(func() { note(false) })
}
