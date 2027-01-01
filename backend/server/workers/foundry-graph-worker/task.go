// Package foundrygraphworker loads Foundry ontologies' databases. It claims
// one graph job at a time, binds a loopback proxy to the ontology's tenant,
// and drives the ontology agent sidecar: a load's Ingest writes an approved
// version's tables into a new load, then Extract adds the ontology's
// documents to it; a resend's Extract sends documents a load holds again, so
// a person's approval of a held claim is written at once, and carries the
// load's value decisions, so a value a person chose shows at once; a
// delete's DeleteLoad removes an old load. The sidecar
// holds only its model keys; the proxy holds the database's.
package foundrygraphworker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/dig"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/data/enrichment"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/internal/boost"
	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/internal/objectstore"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/pkg/helixgateway"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/server/endpoint"
	"github.com/helixdb/helix-foundry/backend/server/workers/kit"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

const Name = "foundry-graph-worker"

// errAttemptTimedOut is the cause of an attempt's context ending at
// GraphConfig.Timeout, told apart from the lease lost or the worker stopping.
var errAttemptTimedOut = errors.New("the attempt reached foundry.graph.timeout")

const (
	// finishTimeout bounds recording an attempt's outcome, which runs after the
	// attempt's own context may have ended.
	finishTimeout = 15 * time.Second
	// stopMargin is what Stop allows past the drain and the finish, for the
	// lease renewal in flight and the loop's return.
	stopMargin = 5 * time.Second
	// indexWait is how long a job is retried for an index still building,
	// from the attempt that first found one (FoundryGraphJob.
	// IndexesPendingSince). Those retries give their attempts back, so
	// without it a build that never finishes would retry the job forever.
	indexWait = 2 * time.Hour
	// conflictWait is how long after a job's first attempt began a write
	// Helix aborted as a conflict (failure.Conflict) still gives its attempt
	// back. Past it a conflict counts as any failure does, so one that never
	// clears fails the job at max_attempts rather than retrying it forever.
	conflictWait = 24 * time.Hour
)

type Deps struct {
	dig.In

	Cfg    *config.Config
	Logger *slog.Logger
	Health endpoint.Health    `optional:"true"`
	DB     foundrystore.Store `optional:"true"`
	// Boosts lift a database's rate limit while a job writes it; nil never
	// does, and foundry.graph.load_rate_limit is then refused.
	Boosts ports.Boosts `optional:"true"`
	// Databases are the databases ontologies load into.
	Databases ports.Databases `optional:"true"`
	// Plans tells People enrichment which workspaces are on Foundry Pro, and
	// the AI resolver which may read documents on their own provider.
	Plans ports.PlanReader `optional:"true"`
	AWS   aws.Config       `optional:"true"`
	// Objects is the data bucket when the host keeps it elsewhere than S3
	// (an install on Azure); nil, it is the S3 store AWS reaches.
	Objects *objectstore.Store `optional:"true"`
}

type jobQueue interface {
	ClaimFoundryGraphJob(ctx context.Context, workerID string, lease time.Duration, maxRunning int) (*model.FoundryGraphJob, error)
	RenewFoundryGraphJobLease(ctx context.Context, id, workerID string, lease time.Duration) error
	FinishFoundryGraphJob(ctx context.Context, jobID, workerID string, outcome model.FoundryGraphJobOutcome) (model.FoundryGraphJobFinish, error)
	ParkFoundryGraphJob(ctx context.Context, jobID, workerID string, until time.Time) (bool, error)
}

// Task runs queued graph jobs, foundry.graph.concurrency at once, each on a
// goroutine of its own: its agent sidecar and work volume are sized for that
// many loads' snapshots, which share the worker's snapshot cache. A
// deployment that keeps one at a time runs more jobs with more replicas of
// the worker, each with its own sidecar. The claim (ClaimFoundryGraphJob)
// hands each job to one worker, workspaces taking turns, none running more
// than foundry.graph.max_running_per_workspace; an ontology has at most one
// live job, so slots never run two jobs of one ontology, and
// renewLease stops an attempt before its lease could lapse, so no two
// workers ever write one load. Each job boosts only its own database
// (boost), and the proxy sends a query the gateway rate limited (429) again
// with backoff.
type Task struct {
	deps  Deps
	cfg   config.GraphConfig
	queue jobQueue
	// boosts is the host's, whose lapsed ones the worker sweeps; nil has none.
	boosts   ports.Boosts
	runner   *runner
	closeFn  func() error
	workerID string
	now      func() time.Time
	worker   kit.Worker
	// slots holds one token per running job.
	slots   chan struct{}
	running sync.WaitGroup
	// reviews keeps the review cards index beside the jobs, and advice
	// asks the model about the cards the rules leave undecided.
	reviews *indexer
	advice  *advisor
	// refreshLag records how long a refresh load waited for its first claim.
	refreshLag prometheus.Observer
	// refused are the databases this worker's attempts found no connection to.
	refused refusals
}

func New(d Deps) (*Task, error) {
	if d.DB == nil || d.Databases == nil {
		return nil, errors.New("foundry-graph-worker: db not configured")
	}
	cfg := d.Cfg.Foundry.Graph
	if cfg.LoadRateLimit.Enabled() && d.Boosts == nil {
		return nil, errors.New("foundry-graph-worker: foundry.graph.load_rate_limit is set, but the host has no rate-limit boosts")
	}
	resolver, err := ai.NewResolver(d.Cfg, d.DB, d.Plans)
	if err != nil {
		return nil, fmt.Errorf("foundry-graph-worker: %w", err)
	}
	catalog, err := ai.VendoredCatalog()
	if err != nil {
		return nil, fmt.Errorf("foundry-graph-worker: %w", err)
	}
	agent, err := engine.Dial(cfg.Agent.Addr)
	if err != nil {
		return nil, fmt.Errorf("foundry-graph-worker: %w", err)
	}
	objects := objectstore.Or(d.Objects, d.AWS)
	bucket := d.Cfg.Foundry.Sync.DataBucket
	workerID := id.NewWorkerID()
	t := &Task{deps: d, cfg: cfg, queue: d.DB, boosts: d.Boosts, closeFn: agent.Close, workerID: workerID, now: time.Now, refreshLag: refreshLag,
		slots: make(chan struct{}, cfg.Concurrency)}
	snapshots := snapshot.NewS3(objects.API, bucket)
	enrich := &enrichment.Load{DB: d.DB, Files: &enrichment.Files{Store: snapshots}, Cfg: d.Cfg.Foundry.Enrichment, Now: time.Now}
	// Without Foundry plans sold no workspace is on Pro: loads apply the
	// profiles found before, look no one up, and read documents on Helix's
	// Claude alone.
	enrich.Pro = d.Plans
	meter := allowance.NewMeter(d.Cfg.Billing, d.DB, resolver.Plans)
	t.runner = &runner{
		db: d.DB, dbs: d.Databases, boosts: d.Boosts, agent: agent, ai: resolver, meter: meter, documents: document.On(objects, bucket), cfg: d.Cfg, bucket: bucket, workerID: workerID, now: time.Now,
		syncWait: boostSyncWait, syncPoll: boostSyncPoll, yieldAfter: deleteYieldAfter, yieldCheck: deleteYieldCheck, deleteWindow: deleteWindow, enrichment: enrich, maxRequestBytes: engine.MaxRequestBytes,
		snapshots: &engine.SnapshotCache{
			DB: d.DB, Snapshots: snapshots, WorkDir: cfg.Agent.WorkDir, Dir: engine.GraphCache,
			MaxBytes: cfg.Agent.MaxWorkBytes, KeepBytes: cfg.Agent.CacheKeepBytes, Now: time.Now,
		},
		// One request waits up to the agent's Helix timeout; the margin
		// covers the gateway's own. Each job's Extract writes as many
		// documents at once as documents_in_flight.
		gateway: &helixgateway.Client{
			HTTP:             helixgateway.NewHTTPClient(time.Duration(cfg.HelixTimeoutSecs)*time.Second+10*time.Second, cfg.Concurrency*cfg.DocumentsInFlight),
			ProvisionerKey:   d.Cfg.Host.GatewayKey,
			Keyless:          d.Cfg.Host.Local,
			MaxResponseBytes: graphproxy.MaxResponseBytes,
		},
	}
	t.reviews = newIndexer(d.DB, d.Databases, t.runner.gateway, workerID, reviewLeaseFor(cfg.HelixTimeoutSecs))
	t.advice = &advisor{
		db: d.DB, dbs: d.Databases, gateway: t.runner.gateway, ai: resolver, meter: meter, plans: resolver.Plans, local: d.Cfg.Host.Local,
		models: llm.NewFor, catalog: catalog, cfg: d.Cfg.Foundry.Reviews.Advise, billing: d.Cfg.Billing, workerID: workerID, now: time.Now,
		readGap: reviewReadGap, retryWait: adviceRetryWait,
	}
	return t, nil
}

func (t *Task) Name() string { return Name }

// Start claims jobs every PollInterval while it has a free slot and, beside
// them, keeps the review cards index every PollInterval (review_cards.go),
// advises review cards while foundry.reviews.advise is on
// (review_advice.go), and sweeps lapsed load boosts every boost.SweepEvery,
// so a long job holds none of them up; Stop waits for all of it.
// First it removes what attempts staged under the work dir's jobs/: each
// attempt removes its own as it ends, but one a worker that died (an OOM
// kill) left, documents and the profiles People enrichment chose, would stay
// on the pod's volume until the pod goes. No attempt runs here yet.
func (t *Task) Start(ctx context.Context) error {
	if err := os.RemoveAll(filepath.Join(t.cfg.Agent.WorkDir, jobsDir)); err != nil {
		return fmt.Errorf("foundry-graph-worker: remove what attempts staged: %w", err)
	}
	return t.worker.Run(ctx, Name, t.cfg.HTTP.Listen, t.deps.Health, t.deps.Logger, func(ctx context.Context) error {
		var sweeping sync.WaitGroup
		if t.reviews != nil {
			sweeping.Add(1)
			go func() {
				defer sweeping.Done()
				kit.Tick(ctx, t.cfg.PollInterval, t.reviews.tick)
			}()
		}
		if t.advice != nil && t.advice.cfg.Enabled {
			sweeping.Add(1)
			go func() {
				defer sweeping.Done()
				kit.Tick(ctx, t.cfg.PollInterval, t.advice.tick)
			}()
		}
		if t.boosts != nil {
			sweeping.Add(1)
			go func() {
				defer sweeping.Done()
				kit.Tick(ctx, boost.SweepEvery, t.sweep)
			}()
		}
		kit.Tick(ctx, t.cfg.PollInterval, t.drain)
		sweeping.Wait()
		t.running.Wait()
		return nil
	})
}

// Stop stops claiming and waits for the attempts in flight to end and record
// their outcomes, all at once: ShutdownDrain for the agent's stream, boost.ReleaseTimeout for
// its load boost, then finishTimeout, plus stopMargin (115s by default). The wait
// is the task's own, not bounded by ctx: the process's
// shared shutdown grace (provision.shutdown_grace, 30s) is shorter than a
// drain, so the pod's grace period must be longer than both.
// The agent's connection closes last, so no running attempt loses its stream.
func (t *Task) Stop(ctx context.Context) error {
	waitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), t.cfg.ShutdownDrain+boost.ReleaseTimeout+finishTimeout+stopMargin)
	defer cancel()
	return errors.Join(t.worker.Stop(waitCtx), t.closeFn())
}

// drain claims due jobs while a slot is free, each run on its own goroutine.
func (t *Task) drain(ctx context.Context) {
	kit.Drain(ctx, t.slots, &t.running, "claim graph job failed", func(ctx context.Context) (func(context.Context), error) {
		job, err := t.queue.ClaimFoundryGraphJob(ctx, t.workerID, t.cfg.Lease, t.cfg.MaxRunningPerWorkspace)
		if err != nil || job == nil {
			return nil, err
		}
		return func(ctx context.Context) { t.process(ctx, job) }, nil
	})
}

// process runs one attempt while renewing its lease, then records the
// outcome. Losing the lease cancels the attempt: another worker owns the job.
// When the worker stops, the agent gets ShutdownDrain to end its stream (it
// stops at its next chunk or commit and says so) before the call is
// cancelled; the outcome is recorded either way, as a retry that gives the
// attempt back.
func (t *Task) process(ctx context.Context, job *model.FoundryGraphJob) {
	// A load parked for its People enrichment lookups gave its attempt back,
	// so it is claimed again at attempt 1; by then its step's Clues pinned
	// the snapshots it reads, so only a refresh's first claim has no pins.
	refresh := job.Kind == model.FoundryGraphJobApply || job.Kind == model.FoundryGraphJobLoad && job.Origin == model.FoundryLoadByRefresh
	if refresh && job.Attempts == 1 && job.Sources == nil {
		t.refreshLag.Observe(t.now().Sub(job.CreatedAt).Seconds())
	}
	// A job claimed again after its lease ran out has had no outcome for that
	// attempt; one that keeps killing the pod stops here rather than loop.
	if job.Attempts > t.cfg.MaxAttempts {
		outcome := model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobFailed, Progress: job.Progress, Continuable: true,
			Error: fmt.Sprintf("the load stopped without finishing %d times; Helix gave up", job.Attempts-1),
		}
		// A reload no attempt marked touched never sent an Ingest: its load
		// is as it was. One that did is loaded again in full.
		if job.Kind == model.FoundryGraphJobReload {
			outcome.GraphUntouched = job.GraphTouchedAt == nil
			if !outcome.GraphUntouched {
				outcome.Error = reloadStopped(0)
			}
		}
		t.finish(ctx, job, outcome)
		return
	}
	runCtx, cancel := context.WithTimeoutCause(context.WithoutCancel(ctx), t.cfg.Timeout, errAttemptTimedOut)
	defer cancel()
	stopDrain := context.AfterFunc(ctx, func() {
		timer := time.NewTimer(t.cfg.ShutdownDrain)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancel()
		case <-runCtx.Done():
		}
	})
	defer stopDrain()
	stopRenewing := t.renewLease(runCtx, cancel, job.ID)
	start := t.now()
	a, err := t.runner.run(runCtx, job)
	stopRenewing()

	var wait *parked
	ended := "parked"
	var outcome model.FoundryGraphJobOutcome
	if errors.As(err, &wait) {
		t.park(ctx, job, wait.until)
	} else {
		outcome = t.outcome(runCtx, job, a, err, ctx.Err() != nil)
		ended = t.finish(ctx, job, outcome)
	}
	seconds := t.now().Sub(start).Seconds()
	jobSeconds.WithLabelValues(string(job.Kind), string(job.Origin), ended).Observe(seconds)
	switch job.Kind {
	case model.FoundryGraphJobApply:
		countApply(ended, a, err)
	case model.FoundryGraphJobReload:
		countReload(ended, a, outcome)
	}
	log.From(ctx).Info("graph job attempt ended", "job", job.ID, "kind", job.Kind, "origin", job.Origin, "outcome", ended,
		"seconds", seconds, "rows", a.rows, "chunks", a.progress.ChunksDone, "documents", a.progress.DocumentsDone)
}

// countApply counts an apply job that ended: done once its tables are in.
// An attempt that is retried, parked or not recorded counts nothing.
func countApply(ended string, a *attempt, err error) {
	switch model.FoundryGraphJobStatus(ended) {
	case model.FoundryGraphJobSucceeded, model.FoundryGraphJobBudgetExhausted, model.FoundryGraphJobFailed, model.FoundryGraphJobCancelled:
	default:
		return
	}
	var f *failure
	switch {
	case a.ingestDone:
		applies.WithLabelValues("done").Inc()
	case errors.As(err, &f) && f.Unsupported:
		applies.WithLabelValues("unsupported").Inc()
	default:
		applies.WithLabelValues("failed").Inc()
	}
	for _, s := range a.applied {
		applyRows.WithLabelValues("added").Add(float64(s.Added))
		applyRows.WithLabelValues("changed").Add(float64(s.Changed))
		applyRows.WithLabelValues("removed").Add(float64(s.Removed))
	}
}

// park ends an attempt whose load waits for its People enrichment step: the
// job goes back to the queue, due at until (sooner if the step ends first,
// which wakes it), at provisioning, the attempt given back. It runs after
// the attempt's context may have ended, with a bound of its own. A park that
// fails leaves the lease to run out, and the job is claimed again then.
func (t *Task) park(ctx context.Context, job *model.FoundryGraphJob, until time.Time) {
	parkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	due, err := t.queue.ParkFoundryGraphJob(parkCtx, job.ID, t.workerID, until)
	if err != nil {
		log.From(ctx).Warn("park graph job failed", "job", job.ID, "err", err)
		return
	}
	jobs.WithLabelValues("parked").Inc()
	log.From(ctx).Info("graph job parked for its people lookups", "job", job.ID, "until", until, "due", due)
}

// finish records an attempt's outcome. It runs after the attempt's context
// may have ended, the worker's included, so it has a bound of its own. A job
// that ends hands over what may follow it: the ids of an extract it owes
// (queued within this month's budget), of a resend of what the current load
// owes one (a person's approvals), of the next delete, or of the full
// refresh load an apply hands over to (in place of a failed one, or as the
// rebuild of a load older than rebuild_every), and how many loads the
// ontology keeps. It returns the outcome it counted, or "unrecorded" when the finish
// didn't land.
func (t *Task) finish(ctx context.Context, job *model.FoundryGraphJob, outcome model.FoundryGraphJobOutcome) string {
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	outcome.Next = model.FoundryGraphNext{
		ExtractID: id.New(), DeleteID: id.New(), RefreshID: id.New(), ResendID: id.New(), RetainLoads: t.cfg.RetainLoads,
		Budget:        t.deps.Cfg.FoundryAt(t.now()).Graph.MonthBudget(t.now()),
		RebuildBefore: t.now().Add(-t.cfg.RebuildEvery),
	}
	finish, err := t.queue.FinishFoundryGraphJob(finishCtx, job.ID, t.workerID, outcome)
	if err != nil {
		log.From(ctx).Warn("finish graph job failed", "job", job.ID, "err", err)
		return "unrecorded"
	}
	ended := string(outcome.Status)
	switch {
	case finish == model.FoundryGraphJobMerged:
		ended = "merged"
	case outcome.RetryAt != nil:
		ended = "retried"
	}
	jobs.WithLabelValues(ended).Inc()
	if job.Kind != model.FoundryGraphJobDelete {
		return ended
	}
	switch {
	case outcome.RetryAt != nil:
		loadDeletes.WithLabelValues("retried").Inc()
	case outcome.Status == model.FoundryGraphJobSucceeded:
		loadDeletes.WithLabelValues("done").Inc()
	default:
		// The load is delete_failed and stays in the database until the user deletes it again, or, for a deleted
		// ontology, which holds its database meanwhile, asks for the database again.
		loadDeletes.WithLabelValues("failed").Inc()
		log.From(ctx).Error("graph job: a load could not be deleted", "job", job.ID, "ontology", job.OntologyID, "load", job.LoadID,
			"err", outcome.Error)
	}
	return ended
}

// renewLease keeps the job's lease while the attempt runs, and fences the
// attempt on it. ErrNotFound means another worker owns the job: the attempt
// is cancelled. Any other failure (the database unreachable) leaves the lease
// running out, and a replacement worker may claim the job once it has: so
// once no renewal has held for Lease less a Helix timeout, the attempt is
// cancelled too, which ends its proxy. A write admitted before then lands
// before the lease could lapse; none is admitted after. Renewals come every
// third of that, so two in a row may fail before the fence, and none may
// outlast it: a database that hangs is one that fails. The claim's lease
// began just before the attempt.
func (t *Task) renewLease(ctx context.Context, cancel context.CancelFunc, jobID string) (stop func()) {
	held := t.cfg.Lease - time.Duration(t.cfg.HelixTimeoutSecs)*time.Second
	renewing := kit.Lease{
		Every: held / 3, Fence: held,
		Gone:   foundrystore.ErrNotFound,
		Lost:   "graph job lease lost",
		Lapsed: "graph job lease could lapse; stopping the attempt",
		Failed: "renew graph job lease failed",
		Attrs:  []any{"job", jobID},
		Renew: func(ctx context.Context) error {
			return t.queue.RenewFoundryGraphJobLease(ctx, jobID, t.workerID, t.cfg.Lease)
		},
	}.Hold(ctx, cancel)
	return func() { renewing() }
}

// outcome decides what an attempt leaves behind: success, a budget stop
// (with the sets the attempt held for their allowance), a retry after a
// backoff that doubles from RetryBackoff, or a failure for good.
// The backoff's floor outlasts two Helix timeouts, so a write that timed out
// has settled before the retry reads the database. An attempt that would be
// retried while the worker is stopping was stopped, not failed, and one that
// found an index still building did nothing wrong: either is retried after
// the floor and given back, whatever attempt it was, until an index still
// building indexWait after an attempt first found one fails the job. So is
// one a new database's gateway turned away before any query of it reached
// the database (attempt.starting), but after startingRetry: it left no write
// to settle, and the database is taken on within minutes. So is one that
// found no connection to its database and reached nothing (refusals), after
// unreachableRetry, until the database has refused this worker for
// unreachableWait: a HelixDB opening its store or restarting, or this host
// out of local ports, which closed connections free within a minute
// (hostFailure says so). So is one the
// agent turned away for being busy (failure.Busy), after busyRetry: its
// call did nothing, and every call before it in the attempt ended. So is one
// whose write Helix aborted as a conflict (failure.Conflict), after busyRetry
// to twice that, until conflictWait after the job's first attempt began: it
// then counts, backing off as any failure. The agent's
// internal error is Helix's bug: it is logged as an error, for on-call, and
// gets engine.InternalAttempts attempts at most. A failure whose attempts or
// time ran out, or that a person can fix (failure.Continuable), leaves a load
// that can be continued.
func (t *Task) outcome(ctx context.Context, job *model.FoundryGraphJob, a *attempt, err error, stopping bool) model.FoundryGraphJobOutcome {
	outcome := model.FoundryGraphJobOutcome{IngestDone: a.ingestDone, Report: a.report(), Progress: a.progress, ReindexReviews: a.reindexReviews(),
		MoveSent: a.moveSent}
	refusedSince, refused := t.refused.note(a, t.now())
	if err == nil {
		outcome.Status, outcome.AwaitsAllowance = model.FoundryGraphJobSucceeded, a.fillAwaits
		return outcome
	}
	var f *failure
	if !errors.As(err, &f) {
		f = &failure{Message: "the load failed; Helix will retry", Err: err}
	}
	// The agent holds the attempt's deadline too (gRPC carries it), so its
	// end of a call can arrive the moment the deadline passes, before the
	// timer has ended ctx: the client then reads its own deadline as passed
	// and reports DeadlineExceeded with no cause yet. Past the deadline,
	// ctx ends at once, so wait for it to say why.
	if dl, ok := ctx.Deadline(); ok && !time.Now().Before(dl) {
		<-ctx.Done()
	}
	timedOut := !f.Permanent && !f.Budget && errors.Is(context.Cause(ctx), errAttemptTimedOut)
	if timedOut {
		// The attempt's own deadline ended whatever call was running, which
		// would otherwise read as that call's failure (an agent "unavailable").
		limit := t.cfg.Timeout.String()
		switch {
		case t.cfg.Timeout%time.Hour == 0:
			limit = fmt.Sprintf("%dh", t.cfg.Timeout/time.Hour)
		case t.cfg.Timeout%time.Minute == 0:
			limit = fmt.Sprintf("%dm", t.cfg.Timeout/time.Minute)
		}
		// The log says the limit too, over the call's own error.
		cause := f.Err
		if cause == nil {
			cause = err
		}
		f = &failure{Message: fmt.Sprintf("the attempt reached its %s limit (foundry.graph.timeout); Helix will retry", limit), Err: cause}
		err = f
	}
	logger := log.From(ctx).With("job", job.ID, "ontology", job.OntologyID, "attempt", job.Attempts,
		"permanent", f.Permanent, "budget", f.Budget, "stopping", stopping, "err", err)
	maxAttempts := t.cfg.MaxAttempts
	if f.Internal {
		s := status.Convert(f.Err)
		logger.Error("graph job attempt failed", "code", s.Code().String(), "description", s.Message())
		maxAttempts = min(maxAttempts, engine.InternalAttempts)
	} else {
		logger.Warn("graph job attempt failed")
	}
	switch {
	case f.Budget:
		outcome.Status, outcome.Error, outcome.HeldSets = model.FoundryGraphJobBudgetExhausted, f.Message, a.held
		outcome.ModelUnread, outcome.AwaitsAllowance = f.Model, f.Allowance
	case f.Permanent:
		outcome.Status, outcome.Error, outcome.Continuable = model.FoundryGraphJobFailed, f.Message, f.Continuable
	case stopping:
		// Interrupted, not refused: a streak of indexes still building goes on.
		retryAt := t.now().Add(t.cfg.RetryBackoff)
		outcome.RetryAt, outcome.Uncounted, outcome.Error = &retryAt, true, f.Message
		outcome.IndexesPendingSince = job.IndexesPendingSince
	case f.Yielded:
		// It did nothing wrong: queued again at once, it goes behind the job it
		// gave its slot to, which has been due longer.
		retryAt := t.now()
		outcome.RetryAt, outcome.Uncounted, outcome.Error = &retryAt, true, f.Message
		outcome.IndexesPendingSince = job.IndexesPendingSince
	case f.Busy:
		// Nothing reached the database, so a streak of indexes still building
		// goes on, as for a worker stopping.
		busyRetries.Inc()
		retryAt := t.now().Add(busyRetry)
		outcome.RetryAt, outcome.Uncounted, outcome.Error = &retryAt, true, f.Message
		outcome.IndexesPendingSince = job.IndexesPendingSince
	case f.Conflict && t.now().Sub(*job.StartedAt) <= conflictWait:
		// Jittered, so two jobs that collided don't come due together again.
		// The write reached the database, so a streak of indexes still building
		// ends.
		retryAt := t.now().Add(busyRetry + rand.N(busyRetry))
		outcome.RetryAt, outcome.Uncounted, outcome.Error = &retryAt, true, f.Message
	case f.Uncounted:
		since := t.now()
		if job.IndexesPendingSince != nil {
			since = *job.IndexesPendingSince
		}
		if t.now().Sub(since) > indexWait {
			then := "start a new load"
			if job.Kind == model.FoundryGraphJobLoad {
				then = "continue this load or start a new one"
			}
			outcome.Status, outcome.Continuable = model.FoundryGraphJobFailed, true
			outcome.Error = fmt.Sprintf("the database's indexes were still building %d hours after Helix first found them building; %s",
				int(indexWait.Hours()), then)
			break
		}
		retryAt := t.now().Add(t.cfg.RetryBackoff)
		outcome.RetryAt, outcome.Uncounted, outcome.Error = &retryAt, true, f.Message
		outcome.IndexesPendingSince = &since
	case !f.Internal && a.starting(t.now()):
		// Nothing reached the database, so a streak of indexes still building
		// goes on, as for a worker stopping.
		startingRetries.Inc()
		retryAt := t.now().Add(startingRetry)
		outcome.RetryAt, outcome.Uncounted, outcome.Error = &retryAt, true, f.Message
		outcome.IndexesPendingSince = job.IndexesPendingSince
	case !f.Internal && refused && t.now().Sub(refusedSince) < unreachableWait:
		// As for a database still starting.
		unreachableRetries.Inc()
		retryAt := t.now().Add(unreachableRetry)
		outcome.RetryAt, outcome.Uncounted, outcome.Error = &retryAt, true, f.Message
		outcome.IndexesPendingSince = job.IndexesPendingSince
	case timedOut && a.wroteChunk:
		// A load larger than one attempt's time finishes over several: a
		// retry skips the stored chunks, so only attempts that wrote none count.
		retryAt := t.now().Add(t.cfg.RetryBackoff)
		outcome.RetryAt, outcome.Uncounted, outcome.Error = &retryAt, true, f.Message
	case job.Attempts < maxAttempts:
		retryAt := t.now().Add(t.cfg.RetryBackoff << (job.Attempts - 1))
		outcome.RetryAt, outcome.Error = &retryAt, f.Message
	default:
		outcome.Status, outcome.Continuable = model.FoundryGraphJobFailed, true
		outcome.Error = fmt.Sprintf("%s (gave up after %d attempts)", f.Message, job.Attempts)
	}
	// A reload that ends failed with its tables not in either left its load
	// as it was, or may have written part of it, which a full refresh then
	// replaces (FinishFoundryGraphJob), whatever the attempt failed for.
	if job.Kind == model.FoundryGraphJobReload && outcome.Status == model.FoundryGraphJobFailed && outcome.RetryAt == nil && !outcome.IngestDone {
		if reloadUntouched(job, a) {
			outcome.GraphUntouched = true
		} else {
			logger.Warn("graph job: a reload stopped part way; a full load replaces it", "failure", outcome.Error)
			outcome.Error = reloadStopped(a.version)
		}
	}
	return outcome
}
