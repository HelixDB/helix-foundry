package runner

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals/tape"
)

// Backoff is how a call refused with a retryable *llm.Error (rate limited,
// unavailable) is tried again: after Base·2ⁿ, at most Max, times a jitter
// in [0.5, 1.5), at most Tries attempts in all, never past the case's
// ceiling.
type Backoff struct {
	Base, Max time.Duration
	Tries     int
	// Jitter is a number in [0, 1); nil is math/rand.
	Jitter func() float64
}

// DefaultBackoff is 1 s doubling to 60 s, five attempts.
var DefaultBackoff = Backoff{Base: time.Second, Max: time.Minute, Tries: 5}

// delay is the wait before attempt n+1, n from 0.
func (b Backoff) delay(n int) time.Duration {
	d := b.Base << min(n, 30)
	if d > b.Max || d <= 0 {
		d = b.Max
	}
	j := rand.Float64
	if b.Jitter != nil {
		j = b.Jitter
	}
	return time.Duration(float64(d) * (0.5 + j()))
}

// meter counts what a live model's calls cost, in micro-USD: the case's
// and the run's.
type meter struct {
	inner       llm.Model
	pricer      llm.Pricer
	caseMicros  *atomic.Int64
	totalMicros *atomic.Int64
}

func (m meter) Stream(ctx context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	return func(yield func(llm.Chunk, error) bool) {
		for c, err := range m.inner.Stream(ctx, r) {
			if u, ok := c.(llm.Usage); ok {
				n := m.pricer.Micros(u)
				m.caseMicros.Add(n)
				m.totalMicros.Add(n)
			}
			if !yield(c, err) || err != nil {
				return
			}
		}
	}
}

// Call is one call of a case, as its trace keeps it: the canonical request,
// the last attempt's chunks, its error if it failed for good, how many
// attempts it took and the last one's seconds.
type Call struct {
	Request  json.RawMessage `json:"request"`
	Chunks   []tape.Chunk    `json:"chunks"`
	Error    string          `json:"error,omitempty"`
	Attempts int             `json:"attempts"`
	Seconds  float64         `json:"seconds"`
	request  llm.Request
	blocks   []llm.Block
}

// recorder is the model a case's Run calls: it reads each answer whole
// (retrying what may pass), keeps it for the trace and the row, then
// streams it on. Once a call failed for good, it calls nothing more
// (errAfterFailure).
type recorder struct {
	inner    llm.Model
	backoff  Backoff
	deadline time.Time
	pricer   llm.Pricer

	mu        sync.Mutex
	calls     []Call
	usage     Usage
	micros    int64
	retries   int
	seconds   float64
	truncated bool
	failed    error // the first call that failed for good
}

// errAfterFailure is every call of a case after one failed for good: the
// runner fails the case on that one, so a later call (llm.CallTool trying
// again after a retryable refusal the recorder gave up on) would only spend.
// It wraps no *llm.Error, so CallTool doesn't try again.
var errAfterFailure = errors.New("an earlier call of this case failed for good")

func (r *recorder) Stream(ctx context.Context, req llm.Request) iter.Seq2[llm.Chunk, error] {
	return func(yield func(llm.Chunk, error) bool) {
		r.mu.Lock()
		failed := r.failed != nil
		r.mu.Unlock()
		if failed {
			yield(nil, errAfterFailure)
			return
		}
		c := Call{request: req}
		c.Request, _ = tape.Canonical(req)
		for attempt := 0; ; attempt++ {
			c.Attempts = attempt + 1
			start := time.Now()
			got, err := r.attempt(ctx, req)
			c.Seconds = time.Since(start).Seconds()
			if err == nil {
				r.done(c, got, nil)
				for _, ch := range got {
					if !yield(ch, nil) {
						return
					}
				}
				return
			}
			var refused *llm.Error
			retry := errors.As(err, &refused) && refused.Retryable() && attempt+1 < r.backoff.Tries && ctx.Err() == nil
			wait := r.backoff.delay(attempt)
			if retry && time.Now().Add(wait).Before(r.deadline) && r.sleep(ctx, wait) {
				r.mu.Lock()
				r.retries++
				r.mu.Unlock()
				continue
			}
			r.done(c, got, err)
			yield(nil, err)
			return
		}
	}
}

// attempt reads one attempt whole; its usage counts even when it failed.
func (r *recorder) attempt(ctx context.Context, req llm.Request) ([]llm.Chunk, error) {
	var got []llm.Chunk
	for ch, err := range r.inner.Stream(ctx, req) {
		if err != nil {
			return got, err
		}
		got = append(got, ch)
		if u, ok := ch.(llm.Usage); ok {
			r.mu.Lock()
			r.usage.add(u)
			r.micros += r.pricer.Micros(u)
			r.mu.Unlock()
		}
	}
	return got, nil
}

func (r *recorder) sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (r *recorder) done(c Call, got []llm.Chunk, err error) {
	c.Chunks = make([]tape.Chunk, 0, len(got))
	for _, ch := range got {
		if enc, encErr := tape.Encode(ch); encErr == nil {
			c.Chunks = append(c.Chunks, enc)
		}
		switch ch := ch.(type) {
		case llm.Text:
			c.blocks = append(c.blocks, ch)
		case llm.ToolUse:
			c.blocks = append(c.blocks, ch)
		case llm.Reasoning:
			c.blocks = append(c.blocks, ch)
		case llm.Stop:
			if ch.Reason == llm.StopMaxTokens {
				r.mu.Lock()
				r.truncated = true
				r.mu.Unlock()
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		c.Error = err.Error()
		if r.failed == nil {
			r.failed = err
		}
	} else {
		r.seconds += c.Seconds
	}
	r.calls = append(r.calls, c)
}

// snapshot is what the recorder holds now: a case that outlived its ceiling
// may still be calling.
type snapshot struct {
	calls     []Call
	usage     Usage
	micros    int64
	retries   int
	seconds   float64
	truncated bool
	failed    error
}

func (r *recorder) snapshot() snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return snapshot{append([]Call(nil), r.calls...), r.usage, r.micros, r.retries, r.seconds, r.truncated, r.failed}
}
