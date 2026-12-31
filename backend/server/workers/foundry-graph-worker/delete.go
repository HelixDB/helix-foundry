package foundrygraphworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// deleteLoad deletes the job's load from the ontology's database, a batch
// per request. DeleteLoad is idempotent and resumable: a retry goes on from
// whatever is left, and a load already gone is done.
//
// What it removed is the job's progress (FoundryGraphJobProgress.ChunksDone
// counts a delete's nodes and edges removed, by every attempt so far),
// recorded every deleteProgressEvery and when the attempt ends, so a retry
// shows it going on from where the last stopped; each attempt logs what it
// removed and how long its requests took. A delete is no person's work in
// waiting: once it has run deleteYieldAfter, it gives its slot to a job
// that has waited deleteWaited for one (yieldTo), stopping between
// requests, and is queued again behind it, the attempt given back; and no
// attempt runs past deleteWindow, queued again at once the same way.
func (r *runner) deleteLoad(ctx context.Context, job *model.FoundryGraphJob, a *attempt) error {
	a.progress = job.Progress
	if err := r.update(ctx, job, model.FoundryGraphJobDeleting, a); err != nil {
		return err
	}
	binding, target, stop, err := r.serve(ctx, job, a)
	if err != nil {
		return err
	}
	defer stop()
	body, err := json.Marshal(engine.DeleteLoadRequest{
		RequestID: job.ID, Database: binding.TenantID, Load: job.LoadID, Helix: target, Batch: uint64(r.cfg.Foundry.Graph.DeleteBatch),
	})
	if err != nil {
		return fmt.Errorf("encode delete load request: %w", err)
	}
	callCtx, cancelCall := context.WithCancelCause(ctx)
	defer cancelCall(nil)
	stopYield := r.yieldTo(callCtx, job, cancelCall)
	start := r.now()
	d := deleteTally{started: start, last: start, recorded: start, logged: start}
	streamed := false
	raw, err := r.agent.DeleteLoad(callCtx, body, func(event json.RawMessage) error {
		streamed = true
		return r.deleted(ctx, job, a, &d, event)
	})
	stopYield()
	log.From(ctx).Info("graph job: load delete attempt ended", "job", job.ID, "load", job.LoadID, "label", d.label,
		"nodes", d.nodes, "edges", d.edges, "removed", a.progress.ChunksDone, "requests", d.requests,
		"mean_request_ms", d.meanMillis(), "slowest_request_ms", d.slowest.Milliseconds(), "seconds", r.now().Sub(d.started).Seconds())
	yielded := errors.Is(context.Cause(callCtx), errYielded) && ctx.Err() == nil
	if err != nil {
		if yielded {
			return yield()
		}
		return callFailure("delete a load", err, streamed)
	}
	a.results["delete"] = raw
	result, err := engine.DecodeDeleteLoadResult(raw)
	if err != nil {
		return permanent("the ontology agent returned a result Helix can't read", err)
	}
	switch result.Status {
	case engine.DeleteLoadDone:
		return nil
	case engine.DeleteLoadCancelled:
		if yielded {
			return yield()
		}
		return retry("the delete was stopped; Helix will retry", nil)
	case engine.DeleteLoadOutcomeUnknown:
		if err := conflictFailure(result.Error); err != nil {
			return err
		}
		if err := hostFailure(result.Error); err != nil {
			return err
		}
		return retry("a delete may not have landed; Helix will retry", fmt.Errorf("label %s: %s", result.Label, result.Error))
	default:
		if err := conflictFailure(result.Error); err != nil {
			return err
		}
		if err := hostFailure(result.Error); err != nil {
			return err
		}
		return retry("the database refused a delete; Helix will retry", errors.New(result.Error))
	}
}

const (
	// deleteProgressEvery is how often a delete records what it removed.
	deleteProgressEvery = 10 * time.Second
	// deleteLogEvery is how often it logs what it removed.
	deleteLogEvery = time.Minute
	// deleteYieldAfter is how long a delete's attempt runs before it gives
	// its slot to a job waiting for one, and deleteYieldCheck how often it
	// then asks whether one waits: one due deleteWaited and still queued,
	// which every worker's poll had the time to claim had it a slot free.
	deleteYieldAfter = time.Minute
	deleteYieldCheck = 15 * time.Second
	deleteWaited     = 30 * time.Second
	// deleteWindow bounds one attempt of a delete: past it the attempt ends
	// and the delete is queued again at once, uncounted, going on from what
	// is left (the agent's delete is stateless), so no attempt of a large
	// delete runs to foundry.graph.timeout.
	deleteWindow = 15 * time.Minute
)

// errYielded is the cause a delete's call ends with when it gives its slot
// to a job waiting for one.
var errYielded = errors.New("a job waits for the delete's slot")

// yield is a delete that gave its slot to a job waiting for one: queued
// again at once, behind that job, the attempt given back.
func yield() error {
	return &failure{Message: "the delete gave its slot to a job that waited for one; it goes on after it", Yielded: true}
}

// yieldTo ends the delete's call with errYielded once a job waits for its
// slot (FoundryGraphJobWaiting), from deleteYieldAfter into the attempt; the
// agent stops between requests. A check that fails is logged and asked again.
func (r *runner) yieldTo(ctx context.Context, job *model.FoundryGraphJob, cancel context.CancelCauseFunc) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		wait := time.NewTimer(r.yieldAfter)
		defer wait.Stop()
		window := time.NewTimer(r.deleteWindow)
		defer window.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-window.C:
				log.From(ctx).Info("graph job: the delete's attempt ran its window; it goes on in the next", "job", job.ID, "load", job.LoadID)
				cancel(errYielded)
				return
			case <-wait.C:
			}
			waiting, err := r.db.FoundryGraphJobWaiting(ctx, deleteWaited, r.cfg.Foundry.Graph.MaxRunningPerWorkspace)
			switch {
			case err != nil && ctx.Err() == nil:
				log.From(ctx).Warn("graph job: could not tell whether a job waits for the delete's slot", "job", job.ID, "err", err)
			case waiting:
				log.From(ctx).Info("graph job: the delete gives its slot to a job waiting for one", "job", job.ID, "load", job.LoadID)
				cancel(errYielded)
				return
			}
			wait.Reset(r.yieldCheck)
		}
	}()
	return func() {
		close(done)
		wg.Wait()
	}
}

// deleteTally is what an attempt of a delete removed, and how long its
// requests took: each "deleted" event ends one request, timed from the end
// of the one before (the first from the call's start).
type deleteTally struct {
	nodes, edges, requests          uint64
	label                           string
	started, last, recorded, logged time.Time
	spent, slowest                  time.Duration
}

func (d *deleteTally) meanMillis() int64 {
	if d.requests == 0 {
		return 0
	}
	return d.spent.Milliseconds() / int64(d.requests)
}

// deleted counts a delete's event: a "deleted" event's nodes or edges go to
// the job's progress, recorded every deleteProgressEvery, and logged every
// deleteLogEvery. Any other event, or one it can't read, counts nothing.
// Only a lost lease ends the call.
func (r *runner) deleted(ctx context.Context, job *model.FoundryGraphJob, a *attempt, d *deleteTally, event json.RawMessage) error {
	var e struct {
		Event   string `json:"event"`
		Label   string `json:"label"`
		Element string `json:"element"`
		Count   uint64 `json:"count"`
	}
	if json.Unmarshal(event, &e) != nil || e.Event != "deleted" {
		return nil
	}
	now := r.now()
	took := now.Sub(d.last)
	d.last, d.requests, d.label, d.spent = now, d.requests+1, e.Label, d.spent+took
	d.slowest = max(d.slowest, took)
	if e.Element == "node" {
		d.nodes += e.Count
	} else {
		d.edges += e.Count
	}
	a.progress.ChunksDone += int(e.Count)
	if now.Sub(d.logged) >= deleteLogEvery {
		d.logged = now
		log.From(ctx).Info("graph job: deleting a load", "job", job.ID, "load", job.LoadID, "label", e.Label,
			"removed", a.progress.ChunksDone, "requests", d.requests, "last_request_ms", took.Milliseconds(),
			"mean_request_ms", d.meanMillis(), "slowest_request_ms", d.slowest.Milliseconds())
	}
	if now.Sub(d.recorded) < deleteProgressEvery {
		return nil
	}
	d.recorded = now
	return r.update(ctx, job, model.FoundryGraphJobDeleting, a)
}
