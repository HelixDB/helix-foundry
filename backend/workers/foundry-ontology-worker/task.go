package foundryontologyworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"go.uber.org/dig"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/agentquestion"
	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/document"
	"github.com/helixdb/helix-foundry/backend/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/ontologygen"
	"github.com/helixdb/helix-foundry/backend/pkg/helixgateway"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/ports"
	"github.com/helixdb/helix-foundry/backend/sample"
	"github.com/helixdb/helix-foundry/backend/server/endpoint"
	"github.com/helixdb/helix-foundry/backend/server/tasks"
	"github.com/helixdb/helix-foundry/backend/snapshot"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

const Name = "foundry-ontology-worker"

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
	AWS   aws.Config       `optional:"true"`
}

type generationQueue interface {
	ClaimOntologyGeneration(ctx context.Context, workerID string, lease time.Duration, lane model.OntologyGenerationLane) (*model.OntologyGeneration, error)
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
	Run(ctx context.Context, gen *model.OntologyGeneration, report ontologyagent.Report) (ontologygen.Result, error)
}

// busyRetry is how soon an attempt the agent was too busy to start is tried
// again, its attempt given back.
const busyRetry = 10 * time.Second

// lane is one of the worker's queues (model.OntologyGenerationLane), with a
// slot for each attempt it runs at once.
type lane struct {
	kind  model.OntologyGenerationLane
	slots chan struct{}
}

// lanes are the worker's queues: foundry.ontology.concurrency drafts at
// once and, with revision_lane, a revision (an edit's preview or save)
// beside them, so an edit never waits behind drafts; without it, one lane
// of concurrency slots takes whichever generation of either kind has been
// due longest, so the worker runs no more than concurrency attempts in all
// and neither kind waits behind the other.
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
	// graph is foundry.graph, whose month's budget a first draft's load
	// must have room in (MonthBudget).
	graph     config.GraphConfig
	queue     generationQueue
	generator generator
	reviser   *reviser
	// closeGenerator releases the agent client and the read-only proxy.
	closeGenerator func() error
	workerID       string
	now            func() time.Time
	worker         tasks.Worker
	lanes          []lane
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
	client := s3.NewFromConfig(d.AWS)
	snapshots := snapshot.NewS3(client, d.Cfg.Foundry.Sync.DataBucket)
	t := &Task{deps: d, cfg: cfg, graph: d.Cfg.Foundry.Graph, queue: d.DB, workerID: id.NewWorkerID(), now: time.Now, lanes: lanes(cfg)}
	resolver, err := ai.NewResolver(d.Cfg, d.DB, d.Plans)
	if err != nil {
		return nil, fmt.Errorf("foundry-ontology-worker: %w", err)
	}
	agent, err := ontologyagent.Dial(cfg.Agent.Addr)
	if err != nil {
		return nil, fmt.Errorf("foundry-ontology-worker: %w", err)
	}
	limits := cfg.Agent.Limits
	t.generator = &ontologyagent.Generator{
		DB: d.DB, Snapshots: snapshots, Documents: document.New(client, d.Cfg.Foundry.Sync.DataBucket), Agent: agent, AI: resolver,
		WorkDir: cfg.Agent.WorkDir, MaxWorkBytes: cfg.Agent.MaxWorkBytes, CacheKeepBytes: cfg.Agent.CacheKeepBytes, Now: time.Now, ReportEvery: ontologyagent.ProgressEvery,
		Enrichment: d.Cfg.Foundry.Enrichment.Enabled, Limits: ontologyagent.Limits{MaxUSD: limits.MaxUSD, MaxSteps: uint32(limits.MaxSteps), MaxWallSecs: uint64(limits.MaxWallSecs)},
	}
	// A revision's evaluation reads the load through the pod's read-only
	// proxy. One read waits up to the agent's Helix timeout; the margin
	// covers the gateway's own. A read the gateway turned away is sent
	// again for a third of it.
	helixTimeout := time.Duration(d.Cfg.Foundry.Graph.HelixTimeoutSecs) * time.Second
	proxy, err := graphproxy.ServeReadOnly(&helixgateway.Client{
		HTTP:             helixgateway.NewHTTPClient(helixTimeout + 10*time.Second),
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

func (t *Task) Name() string { return Name }

func (t *Task) Start(ctx context.Context) error {
	return t.worker.Run(ctx, Name, t.cfg.HTTP.Listen, t.deps.Health, t.deps.Logger, func(ctx context.Context) error {
		tasks.Tick(ctx, t.cfg.PollInterval, func(ctx context.Context) { t.drain(ctx) })
		t.running.Wait()
		return nil
	})
}

func (t *Task) Stop(ctx context.Context) error {
	err := t.worker.Stop(ctx)
	if t.closeGenerator != nil {
		err = errors.Join(err, t.closeGenerator())
	}
	return err
}

// overdueBatch is how many overdue generations one tick answers; the next
// tick answers more.
const overdueBatch = 50

// drain answers overdue questions, then fills each lane's free slots with
// due generations; it reports whether it claimed any.
func (t *Task) drain(ctx context.Context) bool {
	t.answerOverdue(ctx)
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
	claimed := false
	for ctx.Err() == nil {
		select {
		case l.slots <- struct{}{}:
		default:
			return claimed
		}
		gen, err := t.queue.ClaimOntologyGeneration(ctx, t.workerID, t.cfg.Lease, l.kind)
		if err != nil || gen == nil {
			<-l.slots
			if err != nil {
				log.From(ctx).Error("claim ontology generation failed", "err", err)
			}
			return claimed
		}
		claimed = true
		t.running.Add(1)
		go func() {
			defer t.running.Done()
			defer func() { <-l.slots }()
			t.process(ctx, gen)
		}()
	}
	return claimed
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

// process runs one attempt while renewing its lease, then records the outcome.
// Losing the lease cancels the attempt: another worker owns the generation now.
func (t *Task) process(ctx context.Context, gen *model.OntologyGeneration) {
	// Past max_attempts, its attempts ended without recording an outcome (a
	// worker stopped, or the store refused it), and a claim took it back when
	// the lease ran out: another turn would spend the model again for the
	// same end, so it fails now.
	if gen.Attempts > t.cfg.MaxAttempts {
		log.From(ctx).Error("ontology generation gave up: its attempts ended without an outcome", "generation", gen.ID, "attempts", gen.Attempts-1)
		failed := model.OntologyGenerationOutcome{Status: model.OntologyGenerationFailed,
			Error: fmt.Sprintf("the generation failed; Helix gave up after %d attempts", gen.Attempts-1)}
		if err := t.queue.FinishOntologyGeneration(ctx, gen.ID, t.workerID, failed); err != nil {
			log.From(ctx).Warn("finish ontology generation failed", "generation", gen.ID, "err", err)
			return
		}
		generations.WithLabelValues("failed").Inc()
		return
	}
	runCtx, cancel := context.WithTimeout(ctx, t.cfg.Timeout)
	defer cancel()
	stopRenewing := t.renewLease(runCtx, cancel, gen.ID)
	var result ontologygen.Result
	var revision revisionResult
	var err error
	if gen.Input.Revise != nil {
		if t.reviser == nil {
			err = &ontologygen.Failure{Message: "revisions require the ontology agent", Permanent: true}
		} else {
			revision, err = t.reviser.run(runCtx, gen)
			result.Format, result.Definition = model.OntologyFormatAgentBundle, revision.definition
		}
	} else if gen.Input.Sample != "" {
		result, err = sampleDraft(gen)
	} else {
		result, err = t.generator.Run(runCtx, gen, func(ctx context.Context, p model.OntologyGenerationProgress) {
			// A lost lease cancels the attempt at its next renewal.
			if err := t.queue.SetOntologyGenerationProgress(ctx, gen.ID, t.workerID, p); err != nil && !errors.Is(err, store.ErrNotFound) {
				log.From(ctx).Warn("write ontology generation progress failed", "generation", gen.ID, "err", err)
			}
		})
	}
	stopRenewing()

	outcome := t.outcome(ctx, gen, result, err)
	outcome.ReviseResult = revision.report
	if err := t.queue.FinishOntologyGeneration(ctx, gen.ID, t.workerID, outcome); err != nil {
		log.From(ctx).Warn("finish ontology generation failed", "generation", gen.ID, "err", err)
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

func (t *Task) renewLease(ctx context.Context, cancel context.CancelFunc, genID string) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(t.cfg.Lease / 3)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				err := t.queue.RenewOntologyGenerationLease(ctx, genID, t.workerID, t.cfg.Lease)
				if errors.Is(err, store.ErrNotFound) {
					log.From(ctx).Warn("ontology generation lease lost", "generation", genID)
					cancel()
					return
				}
				if err != nil {
					log.From(ctx).Warn("renew ontology generation lease failed", "generation", genID, "err", err)
				}
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
	}
}

// sampleDraft is a sample generation's result, with no model called: the
// sample's draft, each of its tables named by its source id in the
// connector the generation drafts from. A generation that recorded one
// missing fails for good.
func sampleDraft(gen *model.OntologyGeneration) (ontologygen.Result, error) {
	result := ontologygen.Result{Format: model.OntologyFormatAgentBundle}
	sources := map[string]string{}
	for _, t := range gen.Input.Tables {
		sources[t.Table] = ontologyagent.TableSourceID(t.ConnectorID, t.Table)
	}
	set := ""
	if len(gen.Input.DocumentSetIDs) > 0 {
		set = gen.Input.DocumentSetIDs[0]
	}
	var err error
	if result.Definition, err = sample.Draft(gen.Input.Sample, sources, set); err != nil {
		return result, &ontologygen.Failure{Message: "the sample's database is missing a table: add the sample again", Permanent: true, Err: err}
	}
	return result, nil
}

// outcome decides what an attempt leaves behind: a draft version, the
// questions the agent asked (needs_input), a continue of a turn that
// stopped short (result.State without a draft, after result.ContinueAfter,
// its attempts starting again), a retry after a backoff that doubles from a
// minute, or a failure for good. An attempt the agent was too busy to start
// is retried in busyRetry, its attempt given back. A stopped-early draft
// keeps its turn's state for a later generation to continue, and the
// attempt's progress replaces the generation's. Each answer pays for
// another turn, so a turn that asks once the generation has had
// foundry.ontology.max_question_rounds rounds fails it. The
// agent's internal error is Helix's bug: it is logged as an error, for
// on-call, and gets ontologyagent.InternalAttempts attempts at most. The
// version's scope is the sets the generation read: for a revision, its
// parent version's scope and the sets its revised routes name (storing the
// version keeps the live ones of the workspace). A first draft
// (LoadWhenReady) comes with its load (firstDraftLoad).
func (t *Task) outcome(ctx context.Context, gen *model.OntologyGeneration, result ontologygen.Result, err error) model.OntologyGenerationOutcome {
	usage := model.OntologyGenerationOutcome{
		Model: result.Model, ModelProvider: result.ModelProvider, InputTokens: result.InputTokens, OutputTokens: result.OutputTokens,
		Progress: result.Progress,
	}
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
	if err == nil {
		usage.Status, usage.State = model.OntologyGenerationSucceeded, result.State
		source := model.OntologySourceGenerated
		scope := append([]string{}, gen.Input.DocumentSetIDs...)
		if rev := gen.Input.Revise; rev != nil {
			if rev.DryRun {
				return usage
			}
			source = model.OntologySourceManual
			var def ontologyagent.Definition
			var routes ontologyagent.DocumentRoutes
			readErr := json.Unmarshal(result.Definition, &def)
			if readErr == nil {
				routes, readErr = ontologyagent.ParseDocumentRoutes(def.MappingsTOML)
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
			usage.Load = t.firstDraftLoad(ctx, gen, usage.Result)
		}
		return usage
	}
	var failure *ontologygen.Failure
	if !errors.As(err, &failure) {
		failure = &ontologygen.Failure{Message: "the generation failed; Helix will retry", Err: err}
	}
	logger := log.From(ctx).With("generation", gen.ID, "workspace", gen.WorkspaceID,
		"attempt", gen.Attempts, "permanent", failure.Permanent, "err", err)
	maxAttempts := t.cfg.MaxAttempts
	if failure.Internal {
		s := status.Convert(failure.Err)
		logger.Error("ontology generation attempt failed", "code", s.Code().String(), "description", s.Message())
		maxAttempts = min(maxAttempts, ontologyagent.InternalAttempts)
	} else {
		logger.Warn("ontology generation attempt failed")
	}
	if failure.Uncounted {
		retryAt := t.now().Add(busyRetry)
		usage.RetryAt, usage.Uncounted, usage.Error = &retryAt, true, failure.Message
		return usage
	}
	if !failure.Permanent && gen.Attempts < maxAttempts {
		retryAt := t.now().Add(time.Minute << (gen.Attempts - 1))
		usage.RetryAt, usage.Error = &retryAt, failure.Message
		return usage
	}
	usage.Status, usage.Error = model.OntologyGenerationFailed, failure.Message
	if !failure.Permanent {
		usage.Error = fmt.Sprintf("%s (gave up after %d attempts)", failure.Message, gen.Attempts)
	}
	return usage
}

// firstDraftLoad is the load of v, a first draft, that storing it queues
// once it has made v current, as CreateFoundryLoad would: credited to the
// generation's requester, under the token FirstDraftLoadTokenPrefix and the
// generation's id. It is nil, and v waits for review as a draft without
// LoadWhenReady does, when a load would refuse v (ontologyagent.LoadRefusal)
// or the workspace has spent this month's budget of loads; the requester's
// email then says the draft is ready to review.
func (t *Task) firstDraftLoad(ctx context.Context, gen *model.OntologyGeneration, v *model.OntologyVersion) *model.FoundryGraphJob {
	refusal, err := ontologyagent.LoadRefusal(v)
	switch {
	case err != nil:
		log.From(ctx).Warn("read a first draft failed; it waits for review", "generation", gen.ID, "err", err)
		return nil
	case refusal != "":
		log.From(ctx).Info("a load would refuse the first draft; it waits for review", "generation", gen.ID, "why", refusal)
		return nil
	}
	budget := t.graph.MonthBudget(t.now())
	spent, err := t.queue.SumFoundryGraphJobSpend(ctx, gen.WorkspaceID, budget.Since)
	switch {
	case err != nil:
		log.From(ctx).Warn("sum the month's load spend failed; the first draft waits for review", "generation", gen.ID, "err", err)
		return nil
	case spent >= budget.CapMicros:
		log.From(ctx).Info("the workspace has spent this month's loads; the first draft waits for review", "generation", gen.ID,
			"workspace", gen.WorkspaceID, "spent_micros", spent)
		return nil
	}
	token := model.FirstDraftLoadTokenPrefix + gen.ID
	loadID := id.New()
	return &model.FoundryGraphJob{
		ID: loadID, WorkspaceID: gen.WorkspaceID, OntologyID: gen.OntologyID, VersionID: v.ID, LoadID: loadID, Kind: model.FoundryGraphJobLoad,
		Phase: model.FoundryGraphJobProvisioning, ClientToken: &token, RequestedByUserID: gen.RequestedByUserID,
	}
}
