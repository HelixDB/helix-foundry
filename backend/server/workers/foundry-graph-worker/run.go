package foundrygraphworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/enrichment"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

const (
	// agentReadyWait is how long an attempt waits for a sidecar still starting.
	agentReadyWait = 30 * time.Second
	// maxReportBytes bounds the report a job keeps; past it the ingest
	// report is cut to its status.
	maxReportBytes = 256 << 10
	// jobsDir, under the work dir, holds what each attempt stages for the
	// agent, in jobsDir/<job>: removed as the attempt ends, and all of it as
	// a worker starts.
	jobsDir = "jobs"
)

// store is what an attempt reads and records of Foundry's store.
type store interface {
	engine.TableStore
	engine.DocumentTableStore
	graphproxy.Store
	GetOntologyVersionScope(ctx context.Context, ontologyID, versionID string) ([]string, error)
	ListFoundryLoadDecisions(ctx context.Context, loadID, afterID string, documentIDs []string, limit int) ([]*model.FoundryReviewDecision, error)
	ListFoundryLoadAliasesNamed(ctx context.Context, loadID string, keys []int64) ([]*model.FoundryReviewDecision, error)
	FillFoundryLoadNameKeys(ctx context.Context, loadID string) (int, error)
	FoundryLoadHasAliases(ctx context.Context, loadID string) (bool, error)
	GetOntologyVersion(ctx context.Context, ontologyID, id string) (*model.OntologyVersion, error)
	GetOntologyGeneration(ctx context.Context, ontologyID, id string) (*model.OntologyGeneration, error)
	ListPendingFoundryDocuments(ctx context.Context, loadID string) ([]*model.FoundryDocument, error)
	ListFoundryLoadUnread(ctx context.Context, loadIDs []string) (map[string]model.FoundryLoadUnread, error)
	FoundryLoadWithdraws(ctx context.Context, ontologyID, loadID string) (bool, error)
	ListRemovedFoundryDocuments(ctx context.Context, loadID string) ([]string, error)
	RecordFoundryDocumentRemoval(ctx context.Context, jobID, workerID, documentID string) error
	DeleteFoundryDocument(ctx context.Context, workspaceID, id string) error
	SumFoundryGraphJobSpend(ctx context.Context, workspaceID string, since time.Time) (int64, error)
	UpdateFoundryGraphJob(ctx context.Context, id, workerID string, update model.FoundryGraphJobUpdate) error
	FoundryGraphJobWaiting(ctx context.Context, waited time.Duration, maxRunning int) (bool, error)
	SetFoundryGraphJobSources(ctx context.Context, id, workerID string, sources []model.FoundryLoadSource) error
	ListFoundryLoadSources(ctx context.Context, loadIDs []string) (map[string][]model.FoundryLoadSource, error)
	ListConnectorChangeBatchesAfter(ctx context.Context, workspaceID, connectorID, table string, afterSeq, toSeq int64) (
		[]*model.ConnectorChangeBatch, error)
	RecordFoundryDocumentExtraction(ctx context.Context, jobID, workerID string, e *model.FoundryDocumentExtraction, keepExisting bool) error
	RecordFoundryLoadEnrichmentIngest(ctx context.Context, loadID, jobWorker string, applied, unmatched int64) error
	FoundryDocumentSetSpend(ctx context.Context, workspaceID string, setIDs []string, month time.Time) (map[string]model.FoundryDocumentSetSpend, error)
	GetFoundryLoad(ctx context.Context, ontologyID, id string) (*model.FoundryLoad, error)
	ListFoundryDocumentExtractions(ctx context.Context, loadID string, documentIDs []string) (map[string]*model.FoundryDocumentExtraction, error)
	ListFoundryLoadResends(ctx context.Context, loadID string) ([]*model.FoundryLoadResend, error)
	ListFoundryCarriedAliases(ctx context.Context, loadID string, limit int) ([]*model.FoundryReviewDecision, error)
	OweFoundryAskingResends(ctx context.Context, job *model.FoundryGraphJob, workerID string, aliasIDs, documentIDs []string) (bool, error)
	FoundryLoadDecisionsOwed(ctx context.Context, loadID string) (*model.FoundryLoadResend, error)
	EndFoundryLoadResend(ctx context.Context, jobID, workerID string, end model.FoundryResendEnd) error
	RecordFoundryReleaseOutcomes(ctx context.Context, jobID, workerID, docID string, outcomes []model.FoundryReleaseOutcome, names []model.FoundryDocumentName) error
	ReconcileFoundryLoadMarker(ctx context.Context, loadID, storedVersion string) (bool, error)
	MarkFoundryGraphJobTouched(ctx context.Context, id, workerID string) error
	DropFoundryLoadMove(ctx context.Context, jobID, workerID, loadID string) error
	RecordFoundryReloadRemap(ctx context.Context, jobID, workerID, toVersionID string, reread model.FoundryRemapReread) error
	ListFoundryRemapResends(ctx context.Context, jobID, workerID string) ([]*model.FoundryLoadResend, error)
	FoundryLoadMoveOwed(ctx context.Context, loadID string) (*model.FoundryHealFill, error)
	RecordFoundryLoadMove(ctx context.Context, jobID, workerID string, fill *model.FoundryHealFill, outcome model.FoundryFoldOutcome) error
	FoundryAskedApart(ctx context.Context, loadID string) ([]string, error)
	FoundryFillApplying(ctx context.Context, loadID string) (*model.FoundryHealFill, error)
	ListFoundryLinkResends(ctx context.Context, loadID string, limit int) ([]*model.FoundryLoadResend, error)
	RecordFoundryFillDocument(ctx context.Context, jobID, workerID string, d model.FoundryFillDocument) error
	SpendFoundryFillDocument(ctx context.Context, jobID, workerID string, d model.FoundryFillDocument) error
	EndFoundryFillDocument(ctx context.Context, jobID, workerID, fillID, docID string, requests int, reason string) error
	StopFoundryFill(ctx context.Context, jobID, workerID, loadID, fillID, reason string) error
	PauseFoundryFill(ctx context.Context, jobID, workerID, loadID, fillID string, until time.Time) error
	SumFoundryFillSpend(ctx context.Context, ontologyID string, since time.Time) (int64, error)
}

// agent is the sidecar; *engine.Client calls it.
type agent interface {
	Info(ctx context.Context) (*agentv1.GetInfoResponse, error)
	Ingest(ctx context.Context, request []byte, onEvent func(json.RawMessage) error) (json.RawMessage, error)
	Extract(ctx context.Context, request []byte, key engine.ModelKey, onEvent func(json.RawMessage) error) (json.RawMessage, error)
	DeleteLoad(ctx context.Context, request []byte, onEvent func(json.RawMessage) error) (json.RawMessage, error)
	Compare(ctx context.Context, request []byte) (json.RawMessage, error)
	Clues(ctx context.Context, request []byte, onEvent func(json.RawMessage) error) (json.RawMessage, error)
}

// resolver is where a workspace's model calls go; *ai.Resolver resolves it:
// a load's through the agent (ResolveServed), review advice's directly.
type resolver interface {
	ResolveServed(ctx context.Context, workspaceID string, providers []string) (ai.Resolved, error)
	Resolve(ctx context.Context, workspaceID string) (ai.Resolved, error)
}

// documentStore is where documents and their artifacts live (document.Store).
type documentStore interface {
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	List(ctx context.Context, prefix string) ([]string, error)
	OpenArtifact(ctx context.Context, key string) ([]byte, error)
	PutArtifact(ctx context.Context, key string, artifact []byte) error
}

// runner runs one attempt of a graph job.
type runner struct {
	db  store
	dbs ports.Databases
	// boosts lift its database's rate limit for an attempt; nil never does.
	boosts ports.Boosts
	agent  agent
	// ai resolves, every attempt that extracts, the models and key it runs on.
	ai resolver
	// meter records what each Extract spends, and refuses one past the
	// workspace's AI allowance.
	meter     *allowance.Meter
	documents documentStore
	snapshots *engine.SnapshotCache
	// enrichment is the load's side of People enrichment's step.
	enrichment *enrichment.Load
	gateway    graphproxy.Querier
	cfg        *config.Config
	bucket     string
	workerID   string
	now        func() time.Time
	// syncWait and syncPoll bound the wait for the gateway sync that carries
	// an attempt's boost (boostSyncWait, boostSyncPoll).
	syncWait time.Duration
	syncPoll time.Duration
	// yieldAfter and yieldCheck time a delete's giving its slot to a job
	// waiting for one (deleteYieldAfter, deleteYieldCheck).
	yieldAfter, yieldCheck, deleteWindow time.Duration
	// maxRequestBytes is the most JSON one Extract may send
	// (engine.MaxRequestBytes).
	maxRequestBytes int
	// grants is what this process's Extracts hold of each workspace's month
	// (budget).
	grants monthGrants
}

// run runs an attempt of job.
//  1. Check the agent speaks the vendored contract; another fails the job.
//     A load job that continues a load (store.RetryFoundryLoad) runs as any
//     later attempt of the job it goes on from.
//  2. A delete job binds a proxy to the ontology's database and deletes its
//     load (deleteLoad). Otherwise:
//  3. Read the version's ontology and mappings. Unless the tables are in,
//     a version with an [enrichments] item runs the load's People
//     enrichment step first (enrich), which either chooses the profiles the
//     load applies or parks the job while the people are looked up: the
//     attempt then ends there, with no outcome (*parked).
//  4. Bind a proxy to the ontology's database and, unless the tables are
//     in, Ingest the generation's tables through the mappings, with the
//     profiles chosen, creating the job's load.
//  5. A resend job sends the documents its load owes one, each with every
//     artifact saved for it and nothing to spend, and the load's value
//     decisions where those changed, and ends there (resend). Otherwise:
//  6. Extract the documents the load waits for, each with its set and every
//     artifact saved for it, under what is left of the job's and the month's
//     budget, on the models and key the workspace's AI setting resolves to,
//     of a provider the agent calls. The version's mappings go with them:
//     their extraction routes scope each document by its set, and a document
//     no route names ends out_of_scope with no model call. Each artifact the
//     agent sends is saved before its document commits, and each document's
//     end is recorded as it comes. With the budget gone they still go, with
//     nothing to spend: those whose saved artifacts replay commit at $0, the
//     rest wait, so a refresh keeps the graph's documents with the month
//     spent. A job no person started extracts each API source's documents in
//     an Extract of its own, within what is left of the source's month's
//     allowance (extract). An attempt after one that reached the documents
//     may owe the sweep the engine runs only at a run's end: it calls
//     Extract whatever is pending. A request past the agent's message limit
//     fails for good.
//
// Both proxies come from serve: with foundry.graph.load_rate_limit set, the
// database's rate limit is lifted for the attempt first (boost), and lowered
// again however the attempt ends.
//
// Its error is a *failure, or another error to retry on.
//
// The tables are the generation's synced tables, at the snapshots the job's
// first read of them pinned, and its table files still uploaded in the
// version's sets (documentTables).
func (r *runner) run(ctx context.Context, job *model.FoundryGraphJob) (*attempt, error) {
	a := &attempt{ingestDone: !job.Phase.RunsIngest(), results: map[string]json.RawMessage{}, aliases: map[string][]*model.FoundryReviewDecision{}}
	if a.ingestDone {
		// Each attempt's report replaces the last: one resumed past Ingest
		// carries an earlier attempt's ingest result, which says what it
		// settled (the subgraph rows' unsettled count reads it).
		var held map[string]json.RawMessage
		if json.Unmarshal(job.Report, &held) == nil && held["ingest"] != nil {
			a.results["ingest"] = held["ingest"]
		}
	}
	defer a.letGo()
	infoCtx, cancelInfo := context.WithTimeout(ctx, agentReadyWait)
	info, err := r.agent.Info(infoCtx)
	cancelInfo()
	if err != nil {
		return a, retry("the ontology agent is unavailable; Helix will retry", err)
	}
	if info.GetContractVersion() != engine.ContractVersion {
		return a, fixable(fmt.Sprintf("the ontology agent speaks contract %s, not %s", info.GetContractVersion(), engine.ContractVersion), nil)
	}
	if job.Kind == model.FoundryGraphJobDelete {
		defer r.timeStep("delete", r.now())
		return a, r.deleteLoad(ctx, job, a)
	}
	version, err := r.db.GetOntologyVersion(ctx, job.OntologyID, job.VersionID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return a, permanent("the version to load is gone", err)
	}
	if err != nil {
		return a, retry("could not read the version; Helix will retry", err)
	}
	var def engine.Definition
	if err := json.Unmarshal(version.Definition, &def); err != nil || version.Format != model.OntologyFormatAgentBundle {
		return a, permanent("the version is not an ontology agent draft", err)
	}
	a.version = version.Version
	var item *engine.Enrichment
	var profiles *model.FoundryEnrichmentApplied
	if !a.ingestDone {
		if item, err = engine.ParseEnrichments(def.MappingsTOML); err != nil {
			return a, permanent("the version's People enrichment item can't be read", err)
		}
		// Applying in place would reuse the profiles the load was built with.
		if item != nil && job.Kind == model.FoundryGraphJobApply {
			return a, unsupported("the version enriches people")
		}
		// So would a reload, which the API refuses for such a version.
		if item != nil && job.Kind == model.FoundryGraphJobReload {
			return a, permanent(model.FoundryReloadEnriches(version.Version).Message, nil)
		}
		if item != nil {
			if profiles, err = r.enrich(ctx, job, version, def, item); err != nil {
				return a, err
			}
		}
	}
	if a.askedApart, err = r.db.FoundryAskedApart(ctx, job.LoadID); err != nil {
		return a, retry("could not read the links the version asks apart; Helix will retry", err)
	}
	binding, target, stop, err := r.serve(ctx, job, a)
	if err != nil {
		return a, err
	}
	defer stop()
	// A reload first folds a marker set-current left behind: what it writes
	// then goes at the version the load is read at.
	if job.Kind == model.FoundryGraphJobReload {
		if err := r.foldMarker(ctx, job, binding, target, info.GetProviders(), a); err != nil {
			return a, err
		}
	}
	// The label every call names the load by is the load's own, its
	// marker's: not the job's version's, which set-current may have moved
	// the load to in place since the graph recorded it.
	ontologyVersion, err := r.loadLabel(ctx, job)
	if err != nil {
		return a, err
	}
	if !a.ingestDone {
		if err := r.ingest(ctx, job, version, def, binding, target, ontologyVersion, item, profiles, a); err != nil {
			return a, err
		}
		a.ingestDone, a.unsavedReport = true, true
		if job.Kind == model.FoundryGraphJobReload {
			countReloadRows(ctx, job, def, a.applied)
			// The load's row may have moved with its marker (a remap): what
			// follows names it, and reads its version, as it is now.
			if ontologyVersion, def, err = r.reloaded(ctx, job, version, def); err != nil {
				return a, err
			}
		}
	}
	if job.Kind == model.FoundryGraphJobResend {
		defer r.timeStep("resend", r.now())
		// A move in place the load owes goes first: what follows runs at the
		// version it moved to.
		moved, err := r.move(ctx, job, binding, target, info.GetProviders(), a)
		if err != nil {
			return a, err
		}
		if moved {
			if version, err = r.db.GetOntologyVersion(ctx, job.OntologyID, job.VersionID); err != nil {
				return a, retry("could not read the version the load moved to; Helix will retry", err)
			}
			if err := json.Unmarshal(version.Definition, &def); err != nil {
				return a, permanent("the version the load moved to is not an ontology agent draft", err)
			}
			// The engine moved the marker: the load's label is the new version's.
			if ontologyVersion, err = r.loadLabel(ctx, job); err != nil {
				return a, err
			}
			if a.askedApart, err = r.db.FoundryAskedApart(ctx, job.LoadID); err != nil {
				return a, retry("could not read the links the version asks apart; Helix will retry", err)
			}
		}
		return a, r.resend(ctx, job, def, binding, target, ontologyVersion, info.GetProviders(), a)
	}
	extractStart := r.now()
	err = r.extract(ctx, job, def, binding, target, ontologyVersion, info.GetProviders(), a)
	r.timeStep("extract", extractStart)
	if job.Kind == model.FoundryGraphJobLoad {
		err = r.unread(ctx, job, err)
	}
	if err == nil && job.Kind == model.FoundryGraphJobLoad && job.Origin == model.FoundryLoadByRefresh {
		r.compareRebuild(ctx, job, def, binding, target, ontologyVersion)
	}
	return a, err
}

// loadLabel is the label the job's load is recorded under in the graph,
// which every engine call of the job sends (model.FoundryLoad.OntologyVersion).
// A load job's own load exists from the queue, at the version it writes.
func (r *runner) loadLabel(ctx context.Context, job *model.FoundryGraphJob) (model.LoadLabel, error) {
	load, err := r.db.GetFoundryLoad(ctx, job.OntologyID, job.LoadID)
	if err != nil {
		return "", retry("could not read the load; Helix will retry", err)
	}
	return load.OntologyVersion(), nil
}

// unread ends a load job whose documents the model left unread as they
// make the load: failed when the model read none of them, though it can be
// continued, as its tables are in, else partial
// (FoundryGraphJobOutcome.ModelUnread: a person's replaces the current load,
// a refresh only once it holds what that load held), its message saying how
// many went unread and why (ai.UnreadMessage). A
// document the model failed is never counted as read: no names or facts of
// it are in the load. err is how the job's extract ended: nil, or a stop
// for the model (failure.Model), whose own words (the workspace's provider
// refusing its key or quota) it keeps; any other ending is returned as it
// is.
func (r *runner) unread(ctx context.Context, job *model.FoundryGraphJob, err error) error {
	var stop *failure
	if err != nil && (!errors.As(err, &stop) || !stop.Model) {
		return err
	}
	counts, cerr := r.db.ListFoundryLoadUnread(ctx, []string{job.LoadID})
	if cerr != nil {
		return retry("could not count the load's documents; Helix will retry", cerr)
	}
	u := counts[job.LoadID]
	if u.Failures() == 0 {
		return err
	}
	// A run the model stopped never sent the rest: they went unread for the
	// same reason. A run that went on sent every document it had, so what it
	// never recorded came since, and the next job reads it (extract_owed).
	unread, class := u.Failures(), ai.UnreadFailure(u.Failed)
	if stop != nil {
		unread += u.Unrecorded
	}
	cause := fmt.Errorf("the model left %d of the load's documents unread (%s), %d read", unread, class, u.Read)
	message := ai.UnreadMessage(unread, u.Read, class)
	if stop != nil {
		message = stop.Message
		if u.Read == 0 {
			message = "None of the load's documents could be read. " + stop.Message
		}
	}
	documentsUnread.WithLabelValues(string(class)).Add(float64(unread))
	if u.Read == 0 {
		return fixable(message, cause)
	}
	return &failure{Message: message, Budget: true, Model: true, Err: cause}
}

func (r *runner) timeStep(step string, start time.Time) {
	stepSeconds.WithLabelValues(step).Observe(r.now().Sub(start).Seconds())
}

// update records the attempt's phase and progress; a lost lease ends the attempt.
func (r *runner) update(ctx context.Context, job *model.FoundryGraphJob, phase model.FoundryGraphJobPhase, a *attempt) error {
	var report json.RawMessage
	if a.unsavedReport {
		report = a.report()
	}
	err := r.db.UpdateFoundryGraphJob(ctx, job.ID, r.workerID, model.FoundryGraphJobUpdate{
		Phase: phase, Progress: a.progress, IngestViolations: a.ingestViolations, Report: report,
	})
	if errors.Is(err, foundrystore.ErrNotFound) {
		return retry("the job's lease was lost", err)
	}
	if err != nil {
		log.From(ctx).Warn("record graph job progress failed", "job", job.ID, "err", err)
		return nil
	}
	a.unsavedReport = false
	return nil
}
