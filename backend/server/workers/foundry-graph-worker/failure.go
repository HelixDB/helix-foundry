package foundrygraphworker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// failure is why an attempt did not succeed, worded for the customer.
// Permanent ends the job; Budget ends it as budget_exhausted; anything else
// is retried with backoff, and an Uncounted one (the database still building
// an index, its only cause) gives its attempt back until indexWait after the
// job began. A Busy one (the agent turned the call away before it started:
// every one of its calls taken, or another job writing the database) did
// nothing: it gives its attempt back and is retried after busyRetry. An Internal one (the agent's own error, gRPC
// INTERNAL) is retried within engine.InternalAttempts attempts.
type failure struct {
	Message   string
	Permanent bool
	Budget    bool
	Uncounted bool
	Busy      bool
	Internal  bool
	// Conflict is a write Helix aborted against another writer's and marked
	// retryable: the attempt is given back, retried after a jittered pause,
	// until conflictWait after the job's first attempt began.
	Conflict bool
	// Yielded is a delete that gave its slot to a job waiting for one
	// (yield): queued again at once, the attempt given back.
	Yielded bool
	// Model is a budget stop for the model: the workspace's own provider
	// refused its key, account or models (ai.DocumentFailure), so every
	// document after would fail the same way.
	Model bool
	// Allowance is a budget stop for the workspace's AI: used up, or too
	// little of it left for the next document. What is left goes on once there
	// is more (model.FoundryGraphJobOutcome.AwaitsAllowance).
	Allowance bool
	// Continuable, only with Permanent, means no retry helps but a person may
	// fix what failed the attempt: a load can then be continued
	// (store.RetryFoundryLoad), where any other Permanent one would fail the
	// same way again.
	Continuable bool
	// Unsupported is an apply the agent can't do in place (unsupported).
	Unsupported bool
	// TooLarge is an Extract that was never sent, as it is past what one
	// request takes (tooLarge): its documents go in smaller ones (sendSplit,
	// and a resend's halves). Bytes says it was past the agent's message
	// limit rather than the engine's decision caps.
	TooLarge, Bytes bool
	Err             error
}

func (f *failure) Error() string {
	if f.Err != nil {
		return f.Message + ": " + f.Err.Error()
	}
	return f.Message
}

func (f *failure) Unwrap() error { return f.Err }

// parked is an attempt that ends without an outcome: its load waits for its
// People enrichment step, so the job is queued again at until, at
// provisioning, the attempt given back (ParkFoundryGraphJob).
type parked struct{ until time.Time }

func (p *parked) Error() string {
	return "the load waits for its people to be looked up until " + p.until.Format(time.RFC3339)
}

func retry(message string, err error) error { return &failure{Message: message, Err: err} }

func permanent(message string, err error) error {
	return &failure{Message: message, Permanent: true, Err: err}
}

// fixable fails an attempt no retry gets past until a person fixes what it
// names, after which a failed load can be continued.
func fixable(message string, err error) error {
	return &failure{Message: message, Permanent: true, Continuable: true, Err: err}
}

// tooLarge fails for good an Extract past what one request takes, in
// decisions (maxKindDecisions of a kind, maxExtractDecisions in all) or in
// bytes (runner.maxRequestBytes),
// before it is sent: no retry of the same documents sends less.
func tooLarge(message string, err error) error {
	return &failure{Message: message, Permanent: true, TooLarge: true, Err: err}
}

// unsupported ends an apply the agent can't bring up to date in place; the
// finish queues a full refresh load instead (FinishFoundryGraphJob).
func unsupported(reason string) error {
	return &failure{Message: clip("Helix rebuilt the graph instead of updating it in place: " + reason), Permanent: true, Unsupported: true}
}

// hostFailure words a store failure the graph proxy answered for a query
// this host had no local port or file to open a connection for
// (graphproxy.LocalFailureText, which the agent's error carries), nil for
// any other: the write never left this host, so neither the database
// refused it nor may it have landed. It is tied to the failure the agent
// reports, never to another query of the attempt.
func hostFailure(storeError string) error {
	if !strings.Contains(storeError, graphproxy.LocalFailureText) {
		return nil
	}
	return retry("Foundry's host ran out of connections to the database (no local port or file free); Helix will retry",
		errors.New(storeError))
}

// conflictFailure is the retry of a write Helix aborted as a retryable
// transaction conflict, nil for any other store error.
func conflictFailure(storeError string) error {
	if !strings.Contains(storeError, `"error":"transaction_conflict"`) || !strings.Contains(storeError, `"retryable":true`) {
		return nil
	}
	return &failure{Conflict: true, Message: "another write to the database conflicted with this one; Helix will retry",
		Err: errors.New(storeError)}
}

// sweepFailed opens the agent's error for the constraint sweep that follows
// a load's writes (the engine's IngestError::Sweep: "sweeping the created
// entities: …", or, from the engine whose sweep resumes, "sweeping the
// created entities, page 2 of 5 (…): reading 16 of its entities: …" or
// "…: recording its violations: …"), which names no mapping: the rows were
// written, and the sweep, which reads the load and records its rule breaks,
// didn't finish. A page's records left unanswered end outcome_unknown; its
// reads that timed out, and anything the store refused, store_failed.
const sweepFailed = "sweeping the "

// storeTimedOut opens the engine's words for a store that didn't answer in
// time (StoreError::Timeout, "the store did not answer within 60s"); any
// other unanswered request (a connection refused or reset, an answer cut
// short, an error answer) reaches the worker with the store's own text.
const storeTimedOut = "the store did not answer within "

// inDoubt words an Ingest that ended outcome_unknown. A sweep's failure comes
// after the rows were written, so it says so: a timeout with the engine's
// words for it (they name only the time) and, on a standalone install, which
// setting gives each Helix request longer; any other failure with no store
// text, which may name the gateway, and no hint, as a longer timeout doesn't
// help it. Anything else is a write that may not have landed. The retry
// waits for the database to settle either way, and the agent's whole error
// stays in the failure's Err for the logs.
func inDoubt(result engine.IngestResult, local bool) error {
	if err := sweepFailure(result, local); err != nil {
		return err
	}
	if err := hostFailure(result.Error); err != nil {
		return err
	}
	return retry("a write may not have landed; Helix will retry once the database settles",
		fmt.Errorf("mapping %s pass %s chunk %d: %s", result.Mapping, result.Pass, result.Chunk, result.Error))
}

// sweepFailure words an Ingest whose constraint sweep failed after the rows
// were written (sweepFailed), nil for any other: a store that timed out
// with the engine's words for it and, on a standalone install, the settings
// that give it longer; any other failure with none of the store's text: an
// unanswered one couldn't reach the database, one the store answered failed
// there.
func sweepFailure(result engine.IngestResult, local bool) error {
	if result.Mapping != "" || !strings.HasPrefix(result.Error, sweepFailed) {
		return nil
	}
	if i := strings.Index(result.Error, storeTimedOut); i >= 0 {
		message := clip("the rows were written, but the constraint sweep after the write timed out (" + result.Error[i:] + "); Helix will retry")
		if local {
			message += " (raising FOUNDRY_GRAPH_HELIX_TIMEOUT_SECS, with FOUNDRY_GRAPH_LEASE and FOUNDRY_GRAPH_RETRY_BACKOFF at least twice it, gives it longer)"
		}
		return retry(message, errors.New(result.Error))
	}
	if strings.Contains(result.Error, graphproxy.LocalFailureText) {
		return retry("the rows were written, but Foundry's host ran out of connections to the database for the constraint sweep after the write "+
			"(no local port or file free); Helix will retry", errors.New(result.Error))
	}
	if result.Status == engine.IngestOutcomeUnknown {
		return retry("the rows were written, but the constraint sweep after the write could not reach the database; Helix will retry",
			errors.New(result.Error))
	}
	return retry("the rows were written, but the database refused the constraint sweep after the write; Helix will retry",
		errors.New(result.Error))
}

// mismatch ends an attempt that found the job's load held at storedVersion:
// retried, at that version, when Foundry recorded a move of the load to it
// whose row hadn't followed the marker (ReconcileFoundryLoadMarker), else
// failed for good, with more said after.
func (r *runner) mismatch(ctx context.Context, job *model.FoundryGraphJob, storedVersion, more string) error {
	switch reconciled, err := r.db.ReconcileFoundryLoadMarker(ctx, job.LoadID, storedVersion); {
	case err != nil:
		return retry("could not read the load's version; Helix will retry", err)
	case reconciled:
		return retry(fmt.Sprintf("the load moved to %s in place; Helix will retry at it", storedVersion), nil)
	}
	return permanent(fmt.Sprintf("the database holds this load from another version (%s)%s", storedVersion, more), nil)
}

// allowanceSpent ends a job no person started whose set's allowance held or
// stopped documents, naming the set's source: its own allowance when that
// had no more left than its workspace's, else the workspace's. Only API
// sources (connector kind events) have an allowance.
func allowanceSpent(spend model.FoundryDocumentSetSpend, a model.FoundrySetAllowance) *failure {
	if a.SetMicros.Left(spend.USDMicros) <= a.WorkspaceMicros.Left(spend.WorkspaceUSDMicros) {
		return &failure{Budget: true, Message: clip(fmt.Sprintf("the API source %q spent its $%.2f of this month's extraction by work no one "+
			"started; its newest pieces wait for next month or a load a person starts", spend.ConnectorName, float64(a.SetMicros)/1e6))}
	}
	return &failure{Budget: true, Message: clip(fmt.Sprintf("the workspace's API sources spent their $%.2f of this month's extraction by work "+
		"no one started; the newest pieces of %q wait for next month or a load a person starts", float64(a.WorkspaceMicros)/1e6,
		spend.ConnectorName))}
}

// callFailure classifies a failed Ingest, Extract, DeleteLoad or Clues call,
// whose stream sent an event before it failed when streamed. The agent's own
// refusals come before any event: RESOURCE_EXHAUSTED then is the agent busy,
// every one of its calls taken, and ABORTED another job writing the
// ontology's database (one this job preempted, still running until it
// finds its lease gone); either did nothing (Busy). After an event,
// RESOURCE_EXHAUSTED is a message past the client's limit, retried as any
// dropped stream, and ABORTED a counted retry. A
// dropped stream or a deadline may get through on another attempt, and the
// agent skips what is already stored or deleted. FAILED_PRECONDITION is
// Extract on models the agent can't run (a provider it doesn't call, a model
// it can't price): no retry fixes that. INTERNAL is the agent's own bug on
// this input: retried within engine.InternalAttempts.
func callFailure(what string, err error, streamed bool) error {
	var f *failure
	if errors.As(err, &f) {
		return f
	}
	switch status.Code(err) {
	case codes.InvalidArgument:
		return permanent("the ontology agent refused the request to "+what, err)
	case codes.Unimplemented:
		return fixable("the ontology agent does not "+what+"; it must serve contract "+engine.ContractVersion, err)
	case codes.FailedPrecondition:
		return fixable("the ontology agent can't run these models, so it can't "+what, err)
	case codes.Aborted:
		if !streamed {
			return &failure{Message: "another job is writing this database; Helix will retry", Busy: true, Err: err}
		}
		return retry("another job is writing this database; Helix will retry", err)
	case codes.ResourceExhausted:
		if !streamed {
			return &failure{Message: "the ontology agent is busy; Helix will retry", Busy: true, Err: err}
		}
	case codes.Internal:
		return &failure{Message: engine.InternalMessage(what), Internal: true, Err: err}
	}
	return retry("the ontology agent is unavailable; Helix will retry", err)
}

// clip keeps a message for the customer under a kilobyte.
func clip(message string) string {
	const limit = 1000
	if len(message) <= limit {
		return message
	}
	return strings.ToValidUTF8(message[:limit], "") + "…"
}
