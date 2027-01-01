package foundryontologyworker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"go.uber.org/dig"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/internal/boost"
	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/internal/objectstore"
	"github.com/helixdb/helix-foundry/backend/onboarding/sample"
	"github.com/helixdb/helix-foundry/backend/ontology/drafting"
	"github.com/helixdb/helix-foundry/backend/ontology/draftplan"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/pkg/helixgateway"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/server/endpoint"
	"github.com/helixdb/helix-foundry/backend/server/workers/kit"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

const Name = "foundry-ontology-worker"

const (
	// finishTimeout bounds recording an attempt's outcome once the worker is
	// stopping; while it runs, a record waits as long as the store does (a
	// draft's waits for its ontology's lock).
	finishTimeout = 15 * time.Second
	// finishTries is how many times a draft, or the questions a turn asked,
	// is sent to a store that refuses it before the attempt is recorded as
	// failed: the turn is paid for, and another attempt pays for it again.
	finishTries = 3
	// finishPause is the wait between those tries.
	finishPause = 2 * time.Second
	// stopMargin is what Stop allows past recording the outcome, for the
	// lease renewal in flight and the loop's return.
	stopMargin = 5 * time.Second
	// retryBackoff is the first retry's wait, which doubles with each failed
	// attempt. An attempt the worker stopped itself is retried after it when
	// its turn had not begun, as the graph worker retries one after its own;
	// one whose turn began waits the doubling backoff as any failure.
	retryBackoff = time.Minute
	// stoppedMessage is the error of an attempt the worker stopped itself.
	stoppedMessage = "Helix restarted during the attempt; Helix will retry"
	// draftHoldMicros is what a draft's attempt, or a proposal's, counts for
	// until it has spent more: a part of its cap, or one draft would hold a
	// small plan's whole allowance.
	draftHoldMicros = 2_000_000
)

type Deps struct {
	dig.In

	Cfg    *config.Config
	Logger *slog.Logger
	Health endpoint.Health `optional:"true"`
	DB     store.Store     `optional:"true"`
	// Boosts lift a database's rate limit while a revision reads it; nil
	// never does, and foundry.graph.load_rate_limit is then refused.
	Boosts ports.Boosts `optional:"true"`
	// Databases are the databases a revision reads.
	Databases ports.Databases `optional:"true"`
	// Plans says which workspaces' plans let them draft on their own provider.
	Plans ports.PlanReader `optional:"true"`
	// People says who may still drive a subgraph plan: its run sweep holds
	// one whose driver is no longer an owner or admin. Nil, a host that
	// reads no roles, lets every driver go on.
	People ports.People `optional:"true"`
	AWS    aws.Config   `optional:"true"`
	// Objects is the data bucket when the host keeps it elsewhere than S3
	// (an install on Azure); nil, it is the S3 store AWS reaches.
	Objects *objectstore.Store `optional:"true"`
}

type generationQueue interface {
	ClaimOntologyGeneration(ctx context.Context, workerID string, lease time.Duration, lane model.OntologyGenerationLane, maxRunning int) (*model.OntologyGeneration, error)
	RenewOntologyGenerationLease(ctx context.Context, id, workerID string, lease time.Duration) error
	SetOntologyGenerationProgress(ctx context.Context, id, workerID string, progress model.OntologyGenerationProgress) error
	FinishOntologyGeneration(ctx context.Context, id, workerID string, outcome model.OntologyGenerationOutcome) error
	// ListOntologyGenerationsAskedBefore and AnswerOntologyGeneration answer
	// questions no one answered in time (answerOverdue).
	ListOntologyGenerationsAskedBefore(ctx context.Context, asked time.Time, limit int) ([]*model.OntologyGeneration, error)
	AnswerOntologyGeneration(ctx context.Context, ontologyID, id string, draftRev uint64, answers []agentquestion.Answer) error
	// SumFoundryGraphJobSpend is what a first draft's load checks the
	// month's budget with, as CreateFoundryLoad does.
	SumFoundryGraphJobSpend(ctx context.Context, workspaceID string, since time.Time) (int64, error)
}

type generator interface {
	Run(ctx context.Context, gen *model.OntologyGeneration, report engine.Report) (drafting.Result, error)
}

// busyRetry is how soon an attempt the agent was too busy to start is tried
// again, its attempt given back.
const busyRetry = 10 * time.Second

// allowanceRetry is how often a draft that waits for its workspace's AI is
// tried again.
const allowanceRetry = 10 * time.Minute

// lane is one of the worker's queues (model.OntologyGenerationLane), with a
// slot for each attempt it runs at once.
type lane struct {
	kind  model.OntologyGenerationLane
	slots chan struct{}
}

// lanes are the worker's queues: foundry.ontology.concurrency drafts at
// once and, with revision_lane, a revision (an edit's preview or save)
// beside them, so an edit never waits behind drafts; without it, one lane
// of concurrency slots takes generations of either kind as they became due,
// so the worker runs no more than concurrency attempts in all and neither
// kind waits behind the other. In each, workspaces take turns, none running
// more than foundry.ontology.max_running_per_workspace (the claim).
func lanes(cfg config.OntologyConfig) []lane {
	slots := make(chan struct{}, max(cfg.Concurrency, 1))
	if !cfg.RevisionLane {
		return []lane{{kind: model.OntologyAnyLane, slots: slots}}
	}
	return []lane{{kind: model.OntologyDraftLane, slots: slots}, {kind: model.OntologyRevisionLane, slots: make(chan struct{}, 1)}}
}

// Task drafts queued ontologies with the ontology agent, up to
// foundry.ontology.concurrency at once, and runs revisions of drafts, in a
// lane of their own with foundry.ontology.revision_lane.
type Task struct {
	deps Deps
	cfg  config.OntologyConfig
	// graphBudget is the month's budget a first draft's load must have room
	// in (config.Config.FoundryAt, GraphConfig.MonthBudget).
	graphBudget func(now time.Time) model.FoundryGraphBudget
	// allowance is where a workspace stands with the AI its plan includes,
	// nil where nothing limits it (allowance.Meter.NewWork).
	allowance func(ctx context.Context, workspaceID string) (*allowance.Status, error)
	queue     generationQueue
	generator generator
	// planner runs planning generations (Input.Propose).
	planner planner
	reviser *reviser
	// plans, planDeps and driver are the run sweep's: the plans' store,
	// what building a step reads, and who may drive a plan.
	plans    planStore
	planDeps draftplan.Deps
	driver   draftplan.DriverCheck
	// heldPlansAt is when the sweep next looks at the plans that hold for
	// their workspace's AI (resumePlans).
	heldPlansAt time.Time
	// closeGenerator releases the agent client and the read-only proxy.
	closeGenerator func() error
	workerID       string
	now            func() time.Time
	// finishPause is the wait between tries of a record the store refused
	// (finishPause, the constant).
	finishPause time.Duration
	worker      kit.Worker
	lanes       []lane
	// running are the attempts in flight, each on its own goroutine.
	running sync.WaitGroup
}

func New(d Deps) (*Task, error) {
	if d.DB == nil || d.Databases == nil {
		return nil, errors.New("foundry-ontology-worker: db not configured")
	}
	if d.Cfg.Foundry.Graph.LoadRateLimit.Enabled() && d.Boosts == nil {
		return nil, errors.New("foundry-ontology-worker: foundry.graph.load_rate_limit is set, but the host has no rate-limit boosts")
	}
	cfg := d.Cfg.Foundry.Ontology
	objects := objectstore.Or(d.Objects, d.AWS)
	snapshots := snapshot.NewS3(objects.API, d.Cfg.Foundry.Sync.DataBucket)
	t := &Task{deps: d, cfg: cfg, queue: d.DB, workerID: id.NewWorkerID(), now: time.Now, finishPause: finishPause, lanes: lanes(cfg)}
	resolver, err := ai.NewResolver(d.Cfg, d.DB, d.Plans)
	if err != nil {
		return nil, fmt.Errorf("foundry-ontology-worker: %w", err)
	}
	meter := allowance.NewMeter(d.Cfg.Billing, d.DB, resolver.Plans)
	t.graphBudget = func(now time.Time) model.FoundryGraphBudget { return d.Cfg.FoundryAt(now).Graph.MonthBudget(now) }
	t.allowance = func(ctx context.Context, workspaceID string) (*allowance.Status, error) {
		return meter.NewWork(ctx, resolver, workspaceID)
	}
	agent, err := engine.Dial(cfg.Agent.Addr)
	if err != nil {
		return nil, fmt.Errorf("foundry-ontology-worker: %w", err)
	}
	limits := cfg.Agent.Limits
	generator := &engine.Generator{
		DB: d.DB, Snapshots: snapshots, Documents: document.On(objects, d.Cfg.Foundry.Sync.DataBucket), Agent: agent, AI: resolver,
		WorkDir: cfg.Agent.WorkDir, MaxWorkBytes: cfg.Agent.MaxWorkBytes, CacheKeepBytes: cfg.Agent.CacheKeepBytes, Now: time.Now, ReportEvery: engine.ProgressEvery,
		Pay: payer(meter), Enrichment: d.Cfg.Foundry.Enrichment.Enabled, Limits: engine.Limits{MaxUSD: limits.MaxUSD, MaxSteps: uint32(limits.MaxSteps), MaxWallSecs: uint64(limits.MaxWallSecs)},
	}
	t.generator, t.planner = generator, generator
	t.plans, t.planDeps, t.driver = d.DB, draftplan.Deps{Store: d.DB, AI: resolver, MaxTables: cfg.MaxTables, MaxDocumentSets: cfg.MaxDocumentSets}, draftplan.Managers(d.People)
	// A revision's evaluation reads the load through the pod's read-only
	// proxy. One read waits up to the agent's Helix timeout; the margin
	// covers the gateway's own. A read the gateway turned away is sent
	// again for a third of it.
	helixTimeout := time.Duration(d.Cfg.Foundry.Graph.HelixTimeoutSecs) * time.Second
	proxy, err := graphproxy.ServeReadOnly(&helixgateway.Client{
		HTTP:             helixgateway.NewHTTPClient(helixTimeout+10*time.Second, 0),
		ProvisionerKey:   d.Cfg.Host.GatewayKey,
		Keyless:          d.Cfg.Host.Local,
		MaxResponseBytes: graphproxy.MaxResponseBytes,
	}, helixTimeout/3)
	if err != nil {
		_ = agent.Close()
		return nil, fmt.Errorf("foundry-ontology-worker: %w", err)
	}
	t.reviser = newReviser(d.DB, snapshots, d.Databases, d.Boosts, d.Cfg, t.workerID, agent, proxy)
	t.closeGenerator = func() error { return errors.Join(proxy.Close(), agent.Close()) }
	return t, nil
}

// payer opens each attempt of a draft or a proposal at meter
// (engine.Generator.Pay). One refused for running work is tried again in
// busyRetry, its attempt given back. Past the allowance, one that hasn't had
// a turn fails for good; one that goes on from a turn already paid for, which
// would be lost, and a plan's step, whose run goes on by itself, are tried
// again in allowanceRetry until there is more.
func payer(meter *allowance.Meter) func(context.Context, *model.OntologyGeneration, model.AIPayer) (engine.Spend, error) {
	return func(ctx context.Context, gen *model.OntologyGeneration, payer model.AIPayer) (engine.Spend, error) {
		opened, err := meter.Open(ctx, allowance.Run{WorkspaceID: gen.WorkspaceID, SubjectID: gen.ID, Work: model.AIWorkDraft,
			Payer: payer, HoldMicros: draftHoldMicros})
		if err != nil {
			return nil, &drafting.Failure{Message: "could not read the workspace's AI allowance; Helix will retry", Err: err}
		}
		switch opened := opened.(type) {
		case allowance.UsedUp:
			if len(gen.TurnState) > 0 || gen.Input.Plan != nil {
				return nil, &drafting.Failure{Message: opened.Words(allowance.ReaderMember), Uncounted: true, After: allowanceRetry}
			}
			return nil, &drafting.Failure{Message: opened.Words(allowance.ReaderMember), Permanent: true}
		case allowance.Admitted:
			return draftSpend{Spend: opened.Spend, usedUp: func(ctx context.Context) bool {
				if payer != model.AIPayerHelix {
					return false
				}
				stands, err := meter.Status(ctx, gen.WorkspaceID)
				if err != nil {
					log.From(ctx).Warn("read whether the workspace's AI is used up failed; the draft goes on", "generation", gen.ID, "err", err)
				}
				return err == nil && stands != nil && stands.UsedUp != nil
			}}, nil
		default:
			return nil, &drafting.Failure{Message: allowance.HeldWords, Uncounted: true}
		}
	}
}

// draftSpend is a draft's attempt at the meter (engine.Spend).
type draftSpend struct {
	*allowance.Spend
	usedUp func(ctx context.Context) bool
}

func (s draftSpend) UsedUp(ctx context.Context) bool { return s.usedUp(ctx) }

func (t *Task) Name() string { return Name }

func (t *Task) Start(ctx context.Context) error {
	return t.worker.Run(ctx, Name, t.cfg.HTTP.Listen, t.deps.Health, t.deps.Logger, func(ctx context.Context) error {
		kit.Tick(ctx, t.cfg.PollInterval, func(ctx context.Context) { t.drain(ctx) })
		t.running.Wait()
		return nil
	})
}

// Stop stops claiming and waits for the attempt in flight to end and record
// its outcome. The stop cancels the attempt at once (a turn runs for many
// minutes, so nothing waits for it), then the attempt gives a revision's
// boost back (boost.ReleaseTimeout), decides its outcome and records it:
// one finishTimeout for each, and for each further try and the failure a
// refused draft ends as (record), plus stopMargin (89s). The wait is the
// task's own, not bounded by ctx: the process's shared shutdown grace is
// shorter, so the pod's grace period must be longer than both. An attempt
// that doesn't record in time is taken back when its lease runs out, and
// that claim says so (model.OntologyGenerationLapsed). The agent's
// connection closes last.
func (t *Task) Stop(ctx context.Context) error {
	waitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx),
		boost.ReleaseTimeout+(finishTries+2)*finishTimeout+(finishTries-1)*finishPause+stopMargin)
	defer cancel()
	err := t.worker.Stop(waitCtx)
	if t.closeGenerator != nil {
		err = errors.Join(err, t.closeGenerator())
	}
	return err
}

// overdueBatch is how many overdue generations one tick answers; the next
// tick answers more.
const overdueBatch = 50

// drain answers overdue questions, ends subgraph plans left waiting and
// moves running ones along (the run sweep, plans.go), then fills each lane's
// free slots with due generations, a step the sweep queued among them; it
// reports whether it claimed any.
func (t *Task) drain(ctx context.Context) bool {
	t.answerOverdue(ctx)
	t.expirePlans(ctx)
	t.advancePlans(ctx)
	t.resumePlans(ctx)
	claimed := false
	for _, l := range t.lanes {
		claimed = t.fill(ctx, l) || claimed
	}
	return claimed
}

// fill claims due generations of l while it has a free slot, each run on its
// own goroutine, which frees the slot as it ends; it reports whether it
// claimed any.
func (t *Task) fill(ctx context.Context, l lane) bool {
	return kit.Drain(ctx, l.slots, &t.running, "claim ontology generation failed", func(ctx context.Context) (func(context.Context), error) {
		gen, err := t.queue.ClaimOntologyGeneration(ctx, t.workerID, t.cfg.Lease, l.kind, t.cfg.MaxRunningPerWorkspace)
		if err != nil || gen == nil {
			return nil, err
		}
		return func(ctx context.Context) { t.process(ctx, gen) }, nil
	})
}

// answerOverdue answers, with the agent's defaults
// (agentquestion.Check), the questions of each generation that has waited
// longer than foundry.ontology.answer_days, and queues it to carry on, so
// questions no one answers never hold an ontology. One answered or
// cancelled meanwhile is left as it is.
func (t *Task) answerOverdue(ctx context.Context) {
	overdue, err := t.queue.ListOntologyGenerationsAskedBefore(ctx, t.now().Add(-t.cfg.AnswerWait()), overdueBatch)
	if err != nil {
		log.From(ctx).Error("list overdue ontology generation questions failed", "err", err)
		return
	}
	for _, gen := range overdue {
		answers, err := agentquestion.Check(gen.Questions.Questions(), nil, true)
		if err == nil {
			err = t.queue.AnswerOntologyGeneration(ctx, gen.OntologyID, gen.ID, gen.Questions.DraftRev, answers)
		}
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			log.From(ctx).Error("answer overdue ontology generation questions failed", "generation", gen.ID, "err", err)
		default:
			log.From(ctx).Info("answered overdue ontology generation questions with the agent's defaults", "generation", gen.ID)
		}
	}
}

// process runs one attempt while renewing its lease, then records the outcome
// (record). Losing the lease cancels the attempt: another worker owns the
// generation now. So does the worker stopping: a turn runs for many minutes,
// so the attempt is queued again (outcome) rather than waited for.
func (t *Task) process(ctx context.Context, gen *model.OntologyGeneration) {
	// Past max_attempts, its last attempt ended without recording an outcome
	// (its worker was killed, or the store refused it), and a claim took it
	// back when the lease ran out: another turn would spend the model again
	// for the same end, so it fails now. This claim ran no attempt, so it is
	// given back (Unrun) and the generation's attempts read those that ran.
	if gen.Attempts > t.cfg.MaxAttempts {
		log.From(ctx).Error("ontology generation gave up: its last attempt ended without an outcome", "generation", gen.ID, "attempts", gen.Attempts-1)
		failed := model.OntologyGenerationOutcome{Status: model.OntologyGenerationFailed, Unrun: true,
			Error: fmt.Sprintf("the last attempt stopped without finishing; Helix gave up after %d attempts", gen.Attempts-1)}
		settleCtx, done := settling(ctx)
		defer done()
		if err := t.queue.FinishOntologyGeneration(settleCtx, gen.ID, t.workerID, failed); err != nil {
			log.From(ctx).Warn("finish ontology generation failed", "generation", gen.ID, "err", err)
			return
		}
		generations.WithLabelValues("failed").Inc()
		return
	}
	runCtx, cancel := context.WithTimeout(ctx, t.cfg.Timeout)
	defer cancel()
	stopRenewing := t.renewLease(runCtx, cancel, gen.ID)
	var result drafting.Result
	var revision revisionResult
	var proposed *model.ProposedPlan
	var err error
	// A plan's exports step is a revision; every other plan step a draft.
	if gen.Input.Revise != nil {
		if t.reviser == nil {
			err = &drafting.Failure{Message: "revisions require the ontology agent", Permanent: true}
		} else {
			revision, err = t.reviser.run(runCtx, gen)
			result.Format, result.Definition = model.OntologyFormatAgentBundle, revision.definition
		}
	} else if gen.Input.Sample != "" {
		result, err = sampleDraft(gen)
	} else {
		report := func(ctx context.Context, p model.OntologyGenerationProgress) {
			// A lost lease cancels the attempt at its next renewal.
			if err := t.queue.SetOntologyGenerationProgress(ctx, gen.ID, t.workerID, p); err != nil && !errors.Is(err, store.ErrNotFound) {
				log.From(ctx).Warn("write ontology generation progress failed", "generation", gen.ID, "err", err)
			}
		}
		if gen.Input.Propose != nil {
			// A draft proposal plans within the unit cap the workspace's
			// rates give, which its plan is then validated and estimated at.
			var rates draftplan.Rates
			var unitCap int
			if rates, unitCap, err = t.planRates(runCtx, gen.WorkspaceID); err == nil {
				result, err = t.planner.Propose(runCtx, gen, unitCap, report)
			}
			if err == nil && gen.Input.Propose.Kind == model.ProposeDraft {
				proposed, err = t.proposedPlan(runCtx, gen, result, rates, unitCap)
			}
		} else {
			// A plan step drafts as any draft does, its Input.Scope telling
			// the generator which subgraph it writes.
			result, err = t.generator.Run(runCtx, gen, report)
		}
	}
	stopRenewing()

	// The worker's stop has cancelled ctx by now when it is why the attempt
	// ended; what is left runs under contexts of its own (settling).
	stopping := ctx.Err() != nil
	settleCtx, done := settling(ctx)
	outcome := t.outcome(settleCtx, gen, result, err, stopping)
	done()
	outcome.ReviseResult = revision.report
	if outcome.Status == model.OntologyGenerationSucceeded && outcome.RetryAt == nil {
		outcome.ProposedPlan = proposed
	}
	outcome, recorded := t.record(ctx, gen, outcome, result)
	if !recorded {
		return
	}
	tokens.WithLabelValues("input").Add(float64(result.InputTokens))
	tokens.WithLabelValues("output").Add(float64(result.OutputTokens))
	switch {
	case outcome.Status == model.OntologyGenerationSucceeded:
		generations.WithLabelValues("succeeded").Inc()
	case outcome.Status == model.OntologyGenerationNeedsInput:
		generations.WithLabelValues("needs_input").Inc()
	case outcome.State != nil:
		generations.WithLabelValues("continued").Inc()
	case outcome.RetryAt != nil:
		generations.WithLabelValues("retried").Inc()
	default:
		generations.WithLabelValues("failed").Inc()
	}
}

// settling is a context for deciding and recording an attempt's outcome,
// which runs after the attempt's own context may have ended, the worker's
// included. The worker stopping doesn't cancel it: it bounds it, at
// finishTimeout from the stop or, for one made after the stop, from when it
// was made. While the worker runs it has no bound of its own, as a draft's
// record waits for its ontology's lock, which a settle or a load may hold.
func settling(ctx context.Context) (context.Context, context.CancelFunc) {
	settleCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		timer := time.NewTimer(finishTimeout)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancel()
		case <-settleCtx.Done():
		}
	})
	return settleCtx, func() {
		stop()
		cancel()
	}
}

// record stores an attempt's outcome and returns the outcome that landed,
// or false when none did. ctx is the worker's: each write runs under a
// context of its own (settling). ErrNotFound is a lost lease: another worker owns
// the generation, or it ended meanwhile (cancelled, its ontology deleted),
// and nothing is recorded.
//
// A draft, or the questions a turn asked, is a turn already paid for, so a
// store that refuses it is sent the same outcome again, finishTries times
// in all, each try under a renewed lease and a bound of its own (settling):
// a repeat after a commit whose answer was lost finds the generation no
// longer running and is ErrNotFound. Then the attempt is recorded as failed,
// counted as any failure: retried after its backoff, or given up on. An
// outcome the store refuses whenever it is sent (store.ErrInvalidOutcome)
// fails the generation at once, since another turn would be refused the
// same. A retry or a failure the store refuses is only logged. Whatever
// isn't recorded leaves the lease to run out, and the claim that takes the
// generation back says so (model.OntologyGenerationLapsed).
func (t *Task) record(ctx context.Context, gen *model.OntologyGeneration, outcome model.OntologyGenerationOutcome, result drafting.Result) (model.OntologyGenerationOutcome, bool) {
	logger := log.From(ctx).With("generation", gen.ID)
	paid := outcome.RetryAt == nil && (outcome.Status == model.OntologyGenerationSucceeded || outcome.Status == model.OntologyGenerationNeedsInput)
	tries := 1
	if paid {
		tries = finishTries
	}
	var err error
	for try := 1; try <= tries; try++ {
		tryCtx, done := settling(ctx)
		if try > 1 {
			err = t.again(tryCtx, gen)
		}
		if try == 1 || err == nil {
			err = t.queue.FinishOntologyGeneration(tryCtx, gen.ID, t.workerID, outcome)
		}
		done()
		switch {
		case err == nil:
			return outcome, true
		case errors.Is(err, store.ErrNotFound):
			logger.Info("ontology generation lease lost; nothing recorded")
			return outcome, false
		case !paid:
			logger.Warn("finish ontology generation failed", "err", err)
			return outcome, false
		}
		logger.Error("store the ontology generation's result failed", "status", outcome.Status, "try", try, "err", err)
		if errors.Is(err, store.ErrInvalidOutcome) {
			break
		}
	}
	// The usage of the turn stays, and a proposal's result; its draft,
	// questions or plan are lost.
	spent := drafting.Result{Model: result.Model, ModelProvider: result.ModelProvider, InputTokens: result.InputTokens, OutputTokens: result.OutputTokens,
		SpentUSDMicros: result.SpentUSDMicros, Proposal: result.Proposal}
	what := "the draft"
	switch {
	case outcome.Status == model.OntologyGenerationNeedsInput:
		what = "the ontology agent's questions"
	case gen.Input.Propose != nil:
		what = "the ontology agent's proposal"
	}
	failure := &drafting.Failure{Message: fmt.Sprintf("Helix could not store %s; Helix will retry", what), Err: err}
	if errors.Is(err, store.ErrInvalidOutcome) {
		failure = &drafting.Failure{Message: fmt.Sprintf("Helix could not store %s", what), Permanent: true, Err: err}
	}
	failed := t.outcome(ctx, gen, spent, failure, false)
	// A revision's report (its findings, and its refused edits') stays too.
	failed.ReviseResult = outcome.ReviseResult
	failedCtx, done := settling(ctx)
	defer done()
	if err := t.queue.FinishOntologyGeneration(failedCtx, gen.ID, t.workerID, failed); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			logger.Info("ontology generation lease lost; nothing recorded")
		} else {
			logger.Warn("finish ontology generation failed", "err", err)
		}
		return failed, false
	}
	return failed, true
}

// again waits out the pause before another try of a record the store
// refused, then renews the lease, which nothing has renewed since the
// attempt ended, so the tries stay inside it. ErrNotFound is a lost lease.
// A renewal that fails otherwise is logged, and the try goes on: the store
// checks the lease itself.
func (t *Task) again(ctx context.Context, gen *model.OntologyGeneration) error {
	timer := time.NewTimer(t.finishPause)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return ctx.Err()
	}
	err := t.queue.RenewOntologyGenerationLease(ctx, gen.ID, t.workerID, t.cfg.Lease)
	if errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err != nil {
		log.From(ctx).Warn("renew ontology generation lease failed", "generation", gen.ID, "err", err)
	}
	return nil
}

func (t *Task) renewLease(ctx context.Context, cancel context.CancelFunc, genID string) (stop func()) {
	held := kit.Lease{
		Every: t.cfg.Lease / 3, Gone: store.ErrNotFound,
		Renew: func(ctx context.Context) error {
			return t.queue.RenewOntologyGenerationLease(ctx, genID, t.workerID, t.cfg.Lease)
		},
		Lost: "ontology generation lease lost", Failed: "renew ontology generation lease failed", Attrs: []any{"generation", genID},
	}.Hold(ctx, cancel)
	return func() { held() }
}

// sampleDraft is a sample generation's result, with no model called: the
// sample's draft, each of its tables named by its source id in the
// connector the generation drafts from. A generation that recorded one
// missing fails for good.
func sampleDraft(gen *model.OntologyGeneration) (drafting.Result, error) {
	result := drafting.Result{Format: model.OntologyFormatAgentBundle}
	sources := map[string]string{}
	for _, t := range gen.Input.Tables {
		sources[t.Table] = engine.TableSourceID(t.ConnectorID, t.Table)
	}
	set := ""
	if len(gen.Input.DocumentSetIDs) > 0 {
		set = gen.Input.DocumentSetIDs[0]
	}
	var err error
	if result.Definition, err = sample.Draft(gen.Input.Sample, sources, set); err != nil {
		return result, &drafting.Failure{Message: "the sample's database is missing a table: add the sample again", Permanent: true, Err: err}
	}
	return result, nil
}

// outcome decides what an attempt leaves behind: a draft version, the
// questions the agent asked (needs_input), a continue of a turn that
// stopped short (result.State without a draft, after result.ContinueAfter,
// its attempts starting again), a retry after a backoff that doubles from
// retryBackoff, or a failure for good. An attempt the agent was too busy to
// start is retried in busyRetry, its attempt given back. A stopped-early
// draft keeps its turn's state for a later generation to continue, and the
// attempt's progress replaces the generation's. A planning generation
// (Input.Propose) succeeds with its proposal and no version or load, and
// keeps its proposal when it fails for good; every outcome carries what its
// attempt spent. Each answer pays for
// another turn, so a turn that asks once the generation has had
// foundry.ontology.max_question_rounds rounds fails it. An attempt that
// would be retried while the worker is stopping was stopped, not failed, and
// is retried after retryBackoff: given back (Uncounted) when its turn had not
// begun (Result.Began), whatever attempt it was, and counted when it had, as
// the model ran and is paid for, so max_attempts bounds how often repeated
// stops pay for a turn. A draft or questions that came in as the worker
// stopped are stored as any are. The
// agent's internal error is Helix's bug: it is logged as an error, for
// on-call, and gets engine.InternalAttempts attempts at most. The
// version's scope is the sets the generation read: for a revision, its
// parent version's scope and the sets its revised routes name (storing the
// version keeps the live ones of the workspace). A first draft
// (LoadWhenReady) comes with its load (versionLoad).
func (t *Task) outcome(ctx context.Context, gen *model.OntologyGeneration, result drafting.Result, err error, stopping bool) (usage model.OntologyGenerationOutcome) {
	// The store keeps where to resume exactly with a turn's state
	// (FinishOntologyGeneration refuses anything else), so an outcome that
	// holds no state says nowhere to resume: a failure above all, though its
	// turn stopped short with a draft that then failed (too large to store,
	// or unreadable). Refused, it would be recorded nowhere: the lease would
	// run out and the generation run, and spend, again. A retry keeps the
	// state the generation already holds.
	defer func() {
		if usage.State == nil && usage.Progress != nil && usage.Progress.Resume != nil {
			p := *usage.Progress
			p.Resume = nil
			usage.Progress = &p
		}
	}()
	usage = model.OntologyGenerationOutcome{
		Model: result.Model, ModelProvider: result.ModelProvider, InputTokens: result.InputTokens, OutputTokens: result.OutputTokens,
		SpentUSDMicros: result.SpentUSDMicros, Progress: result.Progress,
	}
	// A proposal's result is stored with the generation's end, whatever it
	// ended as, and never with a retry.
	defer func() {
		if gen.Input.Propose != nil && usage.RetryAt == nil && (usage.Status == model.OntologyGenerationSucceeded || usage.Status == model.OntologyGenerationFailed) {
			usage.Proposal = result.Proposal
		}
	}()
	if err == nil && result.State != nil && result.Definition == nil {
		continueAt := t.now().Add(result.ContinueAfter)
		usage.RetryAt, usage.State = &continueAt, result.State
		return usage
	}
	if err == nil && result.Asked != nil {
		if gen.Questions != nil && gen.Questions.Round >= t.cfg.MaxQuestionRounds {
			log.From(ctx).Warn("ontology generation asked past its rounds of questions", "generation", gen.ID, "rounds", gen.Questions.Round)
			usage.Status = model.OntologyGenerationFailed
			usage.Error = fmt.Sprintf("the ontology agent kept asking after %d rounds of questions; generate again with a goal that says more", gen.Questions.Round)
			return usage
		}
		usage.Status, usage.Asked = model.OntologyGenerationNeedsInput, result.Asked
		return usage
	}
	if err == nil && gen.Input.Propose != nil {
		// A planning generation stores its proposal, never a version or a
		// load (process adds a draft proposal's plan).
		usage.Status = model.OntologyGenerationSucceeded
		return usage
	}
	if err == nil {
		usage.Status, usage.State = model.OntologyGenerationSucceeded, result.State
		source := model.OntologySourceGenerated
		scope := append([]string{}, gen.Input.DocumentSetIDs...)
		if rev := gen.Input.Revise; rev != nil {
			if rev.DryRun {
				return usage
			}
			source = model.OntologySourceManual
			var def engine.Definition
			var routes engine.DocumentRoutes
			readErr := json.Unmarshal(result.Definition, &def)
			if readErr == nil {
				routes, readErr = engine.ParseDocumentRoutes(def.MappingsTOML)
			}
			if readErr != nil {
				log.From(ctx).Warn("read revised routes failed; the version reads its parent's sets", "generation", gen.ID, "err", readErr)
			}
			scope = append(scope, routes.Sets()...)
		}
		usage.Result = &model.OntologyVersion{
			ID: id.New(), WorkspaceID: gen.WorkspaceID, OntologyID: gen.OntologyID, Format: result.Format, Definition: result.Definition,
			Source: source, GenerationID: &gen.ID, DocumentSetIDs: &scope, CreatedByUserID: gen.RequestedByUserID,
		}
		if gen.Input.LoadWhenReady && gen.Input.Revise == nil {
			usage.Load = t.versionLoad(ctx, usage.Result, gen.RequestedByUserID, model.FirstDraftLoadTokenPrefix+gen.ID)
		}
		return usage
	}
	var failure *drafting.Failure
	if !errors.As(err, &failure) {
		failure = &drafting.Failure{Message: "the generation failed; Helix will retry", Err: err}
	}
	logger := log.From(ctx).With("generation", gen.ID, "workspace", gen.WorkspaceID,
		"attempt", gen.Attempts, "permanent", failure.Permanent, "stopping", stopping, "err", err)
	maxAttempts := t.cfg.MaxAttempts
	if failure.Internal {
		s := status.Convert(failure.Err)
		logger.Error("ontology generation attempt failed", "code", s.Code().String(), "description", s.Message())
		maxAttempts = min(maxAttempts, engine.InternalAttempts)
	} else {
		logger.Warn("ontology generation attempt failed")
	}
	if failure.Uncounted {
		retryAt := t.now().Add(cmp.Or(failure.After, busyRetry))
		usage.RetryAt, usage.Uncounted, usage.Error = &retryAt, true, failure.Message
		return usage
	}
	if failure.Permanent {
		usage.Status, usage.Error = model.OntologyGenerationFailed, failure.Message
		return usage
	}
	message := failure.Message
	if stopping {
		message = stoppedMessage
	}
	switch {
	case stopping && !result.Began:
		retryAt := t.now().Add(retryBackoff)
		usage.RetryAt, usage.Uncounted, usage.Error = &retryAt, true, message
	case gen.Attempts < maxAttempts:
		retryAt := t.now().Add(retryBackoff << (gen.Attempts - 1))
		usage.RetryAt, usage.Error = &retryAt, message
	default:
		usage.Status, usage.Error = model.OntologyGenerationFailed, fmt.Sprintf("%s (gave up after %d attempts)", message, gen.Attempts)
	}
	return usage
}

// versionLoad is the load of v that storing it queues once it has made v
// current, as CreateFoundryLoad would: credited to requester, under token:
// a first draft's (FirstDraftLoadTokenPrefix and its generation's id) or a
// plan's last version's (PlanDoneLoadTokenPrefix and the plan's id). It is
// nil, and v waits for review as a draft without a load does, when a load
// would refuse v (engine.LoadRefusal) or the workspace has spent
// this month's budget of loads; a first draft's requester's email then says
// the draft is ready to review.
func (t *Task) versionLoad(ctx context.Context, v *model.OntologyVersion, requester *string, token string) *model.FoundryGraphJob {
	logger := log.From(ctx).With("version", v.ID, "ontology", v.OntologyID)
	if v.GenerationID != nil {
		logger = logger.With("generation", *v.GenerationID)
	}
	refusal, err := engine.LoadRefusal(v)
	switch {
	case err != nil:
		logger.Warn("read a version to load failed; it waits for review", "err", err)
		return nil
	case refusal != "":
		logger.Info("a load would refuse the version; it waits for review", "why", refusal)
		return nil
	}
	budget := t.graphBudget(t.now())
	spent, err := t.queue.SumFoundryGraphJobSpend(ctx, v.WorkspaceID, budget.Since)
	switch {
	case err != nil:
		logger.Warn("sum the month's load spend failed; the version waits for review", "err", err)
		return nil
	case budget.CapMicros.Left(spent) <= 0:
		logger.Info("the workspace has spent this month's loads; the version waits for review", "workspace", v.WorkspaceID, "spent_micros", spent)
		return nil
	}
	loadID := id.New()
	return &model.FoundryGraphJob{
		ID: loadID, WorkspaceID: v.WorkspaceID, OntologyID: v.OntologyID, VersionID: v.ID, LoadID: loadID, Kind: model.FoundryGraphJobLoad,
		Phase: model.FoundryGraphJobProvisioning, ClientToken: &token, RequestedByUserID: requester,
	}
}
