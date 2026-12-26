package foundrygraphworker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/document"
	"github.com/helixdb/helix-foundry/backend/enrichment"
	"github.com/helixdb/helix-foundry/backend/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/ontologygen"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/pkg/namewords"
	"github.com/helixdb/helix-foundry/backend/ports"
	"github.com/helixdb/helix-foundry/backend/sample"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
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
	ontologyagent.TableStore
	ontologyagent.DocumentTableStore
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
	ListRemovedFoundryDocuments(ctx context.Context, loadID string) ([]string, error)
	RecordFoundryDocumentRemoval(ctx context.Context, jobID, workerID, documentID string) error
	DeleteFoundryDocument(ctx context.Context, workspaceID, id string) error
	SumFoundryGraphJobSpend(ctx context.Context, workspaceID string, since time.Time) (int64, error)
	UpdateFoundryGraphJob(ctx context.Context, id, workerID string, update model.FoundryGraphJobUpdate) error
	FoundryGraphJobWaiting(ctx context.Context, waited time.Duration) (bool, error)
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

// agent is the sidecar; *ontologyagent.Client calls it.
type agent interface {
	Info(ctx context.Context) (*agentv1.GetInfoResponse, error)
	Ingest(ctx context.Context, request []byte, onEvent func(json.RawMessage) error) (json.RawMessage, error)
	Extract(ctx context.Context, request []byte, key ontologyagent.ModelKey, onEvent func(json.RawMessage) error) (json.RawMessage, error)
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

// failure is why an attempt did not succeed, worded for the customer.
// Permanent ends the job; Budget ends it as budget_exhausted; anything else
// is retried with backoff, and an Uncounted one (the database still building
// an index, its only cause) gives its attempt back until indexWait after the
// job began. A Busy one (the agent turned the call away before it started:
// every one of its calls taken, or another job writing the database) did
// nothing: it gives its attempt back and is retried after busyRetry. An Internal one (the agent's own error, gRPC
// INTERNAL) is retried within ontologyagent.InternalAttempts attempts.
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

// attempt is what one attempt did, kept whether or not it succeeded.
type attempt struct {
	// ingestDone means the version's tables are in the load.
	ingestDone bool
	// askedApart are the links every Extract of the attempt asks apart: those
	// moves in place along the version's chain added (FoundryAskedApart).
	askedApart []string
	// applied is what an apply's or a reload's Ingest did to each stream,
	// once it is done, and settled what it did beyond them.
	applied []ontologyagent.AppliedStream
	settled ontologyagent.Settled
	// remaps are the documents a remap owes a read again (model.FoundryResendRemap)
	// that an Extract of the attempt was sent and has not ended yet, each
	// with the request it read (extract): its event ends that request.
	remaps map[string]*model.FoundryLoadResend
	// mayHaveWritten means the attempt sent its load an Ingest that may have
	// written it: set as each Ingest is sent, cleared when the engine
	// answers it with a refusal it gives before it writes (prewrite). A
	// reload ends untouched only when no attempt of it did (reloadUntouched).
	mayHaveWritten bool
	// version is the number of the version the job writes, once read: a
	// reload's endings name it.
	version int
	// sentExtract means the attempt sent the agent an Extract.
	sentExtract bool
	// wroteChunk means an Ingest of the attempt wrote a chunk the load did
	// not hold, so the next attempt starts further on.
	wroteChunk bool
	// ingestViolations is how many violation records this attempt's Ingest
	// left open, once its report counted them: every update records it on
	// the load (FoundryGraphJobUpdate.IngestViolations).
	ingestViolations *uint64
	progress         model.FoundryGraphJobProgress
	// rows are the table rows the attempt's chunks covered, for its finish log.
	rows uint64
	// results are the agent's results by call, kept as the job's report.
	results map[string]json.RawMessage
	// spent is what the documents this attempt recorded spent, in
	// millionths of a dollar, which the job's spend its claim read lacks.
	spent int64
	// held are the sets with an allowance whose documents a budget stop of
	// the attempt left unrecorded (extract), which its outcome hands on.
	held []string
	// resends are the documents a resend job's Extract was sent and has not
	// ended yet, each with the requests it read (resend), one a reason; nil
	// in any other job.
	resends map[string][]*model.FoundryLoadResend
	// resendFailed are those of resends the engine failed.
	resendFailed map[string]bool
	// fills are the documents a resend job's Extract sent to be filled and
	// has not ended yet, each with the request it read (fill); filled is
	// each one's "filled" event, which comes just before its "document"
	// event (contract 4.33.0); fillID is the fill they were sent for, which
	// alone counts them and is booked what they spent.
	fills  map[string]*model.FoundryLoadResend
	filled map[string]ontologyagent.FilledEvent
	fillID string
	// moveSent means the attempt sent its load's move in place (move), so
	// its failure counts against the move (FoundryGraphJobOutcome.MoveSent).
	moveSent bool
	// aliases are the load's aliases each staged document writes, by its id
	// (documentAliases): an Extract sends those of its documents.
	aliases map[string][]*model.FoundryReviewDecision
	// replayed are the staged documents that went with their saved model
	// work (stage): only such a send can settle a name in place, so only its
	// word on a resolve is the decision's (recordDocument).
	replayed map[string]bool
	// sample are the staged documents that went with the sample's shipped
	// extraction (stage).
	sample map[string]bool
	// keyed means the load's aliases all have their name keys
	// (store.FillFoundryLoadNameKeys), as the alias reads need, and
	// hasAliases that the load holds one (store.FoundryLoadHasAliases).
	keyed, hasAliases bool
	// proxy is the attempt's proxy to the database, once serve started it,
	// ontologyCreated when the ontology it serves was created (starting), and
	// endpoint the database's query URL (refusals).
	proxy           *graphproxy.Proxy
	ontologyCreated time.Time
	endpoint        string
	// grant gives back what the attempt holds of its workspace's month
	// (budget), or is nil.
	grant func()
}

// letGo gives back what the attempt holds of its workspace's month.
func (a *attempt) letGo() {
	if a.grant != nil {
		a.grant()
		a.grant = nil
	}
}

const (
	// startingWindow is how long after its ontology was created a database
	// may still be starting: Helix's gateway takes a new database on within
	// its first minutes (the site's STARTING_MS,
	// src/web/areas/explore/database-query.ts).
	startingWindow = 15 * time.Minute
	// startingRetry is how soon an attempt a database still starting turned
	// away is tried again. Its proxy already sent each query again for a third
	// of the Helix timeout; this only lets another gateway sync land.
	startingRetry = 10 * time.Second
	// busyRetry is how soon an attempt the agent turned away for being busy
	// is tried again: a call of another job, or a draft, ends any moment, and
	// a job this one preempted stops at its next lease renewal.
	busyRetry = 10 * time.Second
	// unreachableWait is how long a database this worker can't connect to
	// is taken for one opening its store or restarting (refusals): a local
	// HelixDB opens a large store in a minute or two. unreachableRetry is how
	// soon an attempt that met only that is tried again.
	unreachableWait  = 15 * time.Minute
	unreachableRetry = 10 * time.Second
)

// refusals is, per database endpoint, since when this worker's attempts have
// found no connection to it, with nothing of theirs reaching it
// (graphproxy.Proxy.Unreachable); an attempt that reached it ends the streak.
// It is the worker's own, so a worker started anew starts every streak anew:
// as it starts beside the database it can't reach, more often than not.
type refusals struct {
	mu    sync.Mutex
	since map[string]time.Time
}

// note records how the attempt found its database, and reports, for one that
// found no connection to it and reached nothing, since when the streak runs.
func (r *refusals) note(a *attempt, now time.Time) (time.Time, bool) {
	if a.proxy == nil {
		return time.Time{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case a.proxy.Reached():
		delete(r.since, a.endpoint)
	case a.proxy.Unreachable():
		since, ok := r.since[a.endpoint]
		if !ok {
			if r.since == nil {
				r.since = map[string]time.Time{}
			}
			since = now
			r.since[a.endpoint] = since
		}
		return since, true
	}
	return time.Time{}, false
}

// starting reports whether, at now, the attempt met a database its gateway
// had not taken on yet, with nothing of it reaching the database
// (graphproxy.Proxy.Starting), within the database's first minutes. Past them
// the same refusal is a gateway that can't reach its limiter, which backs off
// as any failure does.
func (a *attempt) starting(now time.Time) bool {
	return a.proxy != nil && a.proxy.Starting() && now.Before(a.ontologyCreated.Add(startingWindow))
}

// reindexReviews reports whether the attempt may have changed the load's
// reviews past the documents it recorded: it sent an Extract, or an apply's
// Ingest changed rows (stored values and entities a value or a name card
// reads).
func (a *attempt) reindexReviews() bool {
	if a.sentExtract {
		return true
	}
	for _, s := range a.applied {
		if s.Added+s.Changed+s.Removed > 0 {
			return true
		}
	}
	return false
}

// report is the job's report: each call's result, each cut to its status
// and what it settled (an apply's or a reload's Ingest) when the whole would
// pass maxReportBytes.
func (a *attempt) report() json.RawMessage {
	if len(a.results) == 0 {
		return nil
	}
	raw, err := json.Marshal(a.results)
	if err == nil && len(raw) <= maxReportBytes {
		return raw
	}
	trimmed := map[string]json.RawMessage{}
	for call, result := range a.results {
		var kept struct {
			Status  string          `json:"status"`
			Settled json.RawMessage `json:"settled,omitempty"`
		}
		_ = json.Unmarshal(result, &kept) // best-effort: an unreadable result keeps no status
		trimmed[call], _ = json.Marshal(kept)
	}
	raw, _ = json.Marshal(trimmed)
	return raw
}

// runner runs one attempt of a graph job.
type runner struct {
	db  store
	dbs ports.Databases
	// boosts lift its database's rate limit for an attempt; nil never does.
	boosts ports.Boosts
	agent  agent
	// ai resolves, every attempt that extracts, the models and key it runs on.
	ai        resolver
	documents documentStore
	snapshots *ontologyagent.SnapshotCache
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
	// (ontologyagent.MaxRequestBytes).
	maxRequestBytes int
	// grants is what this process's Extracts hold of each workspace's month
	// (budget).
	grants monthGrants
}

// monthGrants is what the Extracts this process runs hold of each
// workspace's month, in millionths of a dollar. An Extract is granted what
// it may spend only once the month, less what the others hold, covers all of
// it, and otherwise waits for one to give its grant back: loads at once (a
// local install's slots all run its one workspace's) never spend past the
// month together, and none stops short for money another holds and doesn't
// spend. A grant still counts what its Extract has recorded of it, so the
// wait is conservative. It is per process: hosted replicas of one workspace
// can still each spend up to what the month leaves. Its zero value holds
// none.
type monthGrants struct {
	mu   sync.Mutex
	held map[string]int64
	// released is closed, and replaced, whenever a grant is given back.
	released chan struct{}
}

// take grants want of workspace ws's month, of which left is unspent, when
// what the others hold leaves room for it: release gives it back, once. Else
// release is nil and released closes when another grant is given back.
func (m *monthGrants) take(ws string, want, left int64) (release func(), released <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.released == nil {
		m.released = make(chan struct{})
	}
	if m.held[ws] > left-want {
		return nil, m.released
	}
	if m.held == nil {
		m.held = map[string]int64{}
	}
	m.held[ws] += want
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.held[ws] -= want; m.held[ws] == 0 {
				delete(m.held, ws)
			}
			close(m.released)
			m.released = make(chan struct{})
		})
	}, nil
}

// run runs an attempt of job.
//  1. Check the agent speaks the vendored contract; another fails the job.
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
	if info.GetContractVersion() != ontologyagent.ContractVersion {
		return a, permanent(fmt.Sprintf("the ontology agent speaks contract %s, not %s", info.GetContractVersion(), ontologyagent.ContractVersion), nil)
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
	var def ontologyagent.Definition
	if err := json.Unmarshal(version.Definition, &def); err != nil || version.Format != model.OntologyFormatAgentBundle {
		return a, permanent("the version is not an ontology agent draft", err)
	}
	a.version = version.Version
	var item *ontologyagent.Enrichment
	var profiles *model.FoundryEnrichmentApplied
	if !a.ingestDone {
		if item, err = ontologyagent.ParseEnrichments(def.MappingsTOML); err != nil {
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
		a.ingestDone = true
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
// make the load: failed when the model read none of them, else partial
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
		return &failure{Message: message, Permanent: true, Err: cause}
	}
	return &failure{Message: message, Budget: true, Model: true, Err: cause}
}

// compareRebuild compares a refresh load with the load it replaces when
// applies brought that one up to date: a fresh load of the same version is
// what an applied load should hold, so what differs is drift
// (helix_foundry_graph_apply_drift_total). It runs before the refresh
// finishes, while both loads are in the database, and never fails it.
//
// Held claims (contract 4.9.0's `held` kind) are reviews whose claims the
// load doesn't hold, and a load stored before 4.9.0 keys them by review key
// rather than claim key, so its first rebuild differs there whatever the
// applies did. A rebuild that differs only in them is counted as held, not
// drifted: it is no drift in what the graph holds.
//
// A rebuild of a load an earlier engine wrote (model.FoundryRebuildToken,
// store.QueueFoundryRebuild) is not compared: what differs there is how the
// engines write the graph (text against Helix's typed DateTime, say), not
// what the applies did, and comparing each would read both loads whole.
//
// Nor is a rebuild of a load set-current moved in place between versions
// (counted skipped): the engine's Compare takes one version label for both
// loads, and the replaced load's graph records another than the rebuild's.
func (r *runner) compareRebuild(ctx context.Context, job *model.FoundryGraphJob, def ontologyagent.Definition, binding graphproxy.Binding,
	target ontologyagent.HelixTarget, ontologyVersion model.LoadLabel) {
	if job.RefreshesLoadID == nil || (job.ClientToken != nil && strings.HasPrefix(*job.ClientToken, model.FoundryRebuildToken)) {
		return
	}
	logger := log.From(ctx).With("job", job.ID, "ontology", job.OntologyID)
	replaced, err := r.db.GetFoundryLoad(ctx, job.OntologyID, *job.RefreshesLoadID)
	if err != nil || replaced.AppliedAt == nil {
		return
	}
	if replaced.OntologyVersion() != ontologyVersion {
		rebuilds.WithLabelValues("skipped").Inc()
		logger.Info("graph job: a rebuild was not compared: the load it replaces was moved in place", "applied", replaced.ID)
		return
	}
	body, err := json.Marshal(ontologyagent.CompareRequest{
		RequestID: job.ID + ":compare", Database: binding.TenantID, LoadA: replaced.ID, LoadB: job.LoadID,
		OntologyTOML: def.OntologyTOML, OntologyVersion: ontologyVersion, Helix: target,
	})
	if err != nil {
		return
	}
	start := r.now()
	raw, err := r.agent.Compare(ctx, body)
	r.timeStep("compare", start)
	var result ontologyagent.CompareResult
	if err == nil {
		result, err = ontologyagent.DecodeCompareResult(raw)
	}
	if err != nil {
		rebuilds.WithLabelValues("failed").Inc()
		logger.Warn("graph job: compare the applied load with its rebuild failed", "applied", replaced.ID, "err", err)
		return
	}
	if result.Equal {
		rebuilds.WithLabelValues("equal").Inc()
		logger.Info("graph job: the rebuild holds what applies left", "applied", replaced.ID)
		return
	}
	outcome := "equal"
	for _, k := range result.Kinds {
		if k.Equal {
			continue
		}
		applyDrift.WithLabelValues(k.Kind).Inc()
		attrs := []any{"applied", replaced.ID, "kind", k.Kind, "label", k.Label, "applied_count", k.ACount, "rebuilt_count", k.BCount,
			"differing", k.Differing}
		if k.Kind == "held" {
			if outcome == "equal" {
				outcome = "held"
			}
			logger.Info("graph job: the rebuild holds back other claims than the applied load", attrs...)
			continue
		}
		outcome = "drifted"
		logger.Warn("graph job: applies drifted from a fresh load", attrs...)
	}
	rebuilds.WithLabelValues(outcome).Inc()
}

func (r *runner) timeStep(step string, start time.Time) {
	stepSeconds.WithLabelValues(step).Observe(r.now().Sub(start).Seconds())
}

// chunkCounts reads a chunk event's rows and outcome. The report's shape is
// not part of the contract, so a report it can't read counts as no rows of an
// unknown outcome rather than failing the load.
func chunkCounts(event json.RawMessage) (rows uint64, outcome string) {
	var chunk struct {
		Report struct {
			Rows    uint64 `json:"rows"`
			Outcome string `json:"outcome"`
		} `json:"report"`
	}
	if json.Unmarshal(event, &chunk) != nil || chunk.Report.Outcome == "" {
		return chunk.Report.Rows, "unknown"
	}
	return chunk.Report.Rows, chunk.Report.Outcome
}

// enrich runs the load's People enrichment step (enrichment.Load.Step)
// before anything is written, and returns the profiles its Ingest applies,
// the same on every attempt. A step still looking people up parks the job
// (*parked). The step reads the load's people with the engine's Clues
// (people); whatever else goes wrong preparing it ends the step failed, and
// the load goes on with the profiles found before: enrichment never fails a
// load.
func (r *runner) enrich(ctx context.Context, job *model.FoundryGraphJob, version *model.OntologyVersion, def ontologyagent.Definition,
	item *ontologyagent.Enrichment) (*model.FoundryEnrichmentApplied, error) {
	next, err := r.enrichment.Step(ctx, job, r.workerID, item, func(ctx context.Context, add func(enrichment.Clue) error) (int64, error) {
		return r.people(ctx, job, version, def, add)
	})
	var f *failure
	switch {
	case errors.As(err, &f):
		return nil, f
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, retry("the job's lease was lost", err)
	case err != nil:
		return nil, retry("could not prepare People enrichment; Helix will retry", err)
	case next.Apply == nil:
		return nil, &parked{until: next.Until}
	}
	return next.Apply, nil
}

// people is the engine's Clues over the tables the load's Ingest reads: it
// hands add every person of the item's type, with the clues and name the
// load's identifier index holds, as each page comes, and returns Clues'
// shared count. What would fail the load's Ingest (the tables unreadable,
// the mappings invalid, a call a retry may get through) fails the attempt
// as Ingest would (*enrichment.LoadFailure); anything else, add's error
// included, fails the step, and the load goes on.
func (r *runner) people(ctx context.Context, job *model.FoundryGraphJob, version *model.OntologyVersion, def ontologyagent.Definition,
	add func(enrichment.Clue) error) (int64, error) {
	sources, err := r.tables(ctx, job, version, def)
	if err != nil {
		return 0, &enrichment.LoadFailure{Err: err}
	}
	streamed := false
	clues := func(ctx context.Context, request []byte, onEvent func(json.RawMessage) error) (json.RawMessage, error) {
		return r.agent.Clues(ctx, request, func(e json.RawMessage) error { streamed = true; return onEvent(e) })
	}
	end, err := ontologyagent.ReadClues(ctx, clues, ontologyagent.CluesRequest{
		RequestID: job.ID + ":clues", Load: job.LoadID, OntologyTOML: def.OntologyTOML, MappingsTOML: def.MappingsTOML,
		Sources: sources, MaxRequestBytes: graphproxy.MaxRequestBytes,
	}, add)
	if err != nil {
		var f *failure
		_, isCall := status.FromError(err)
		if (isCall || errors.Is(err, ontologyagent.ErrNoResult)) && errors.As(callFailure("read the people to look up", err, streamed), &f) && !f.Permanent {
			return 0, &enrichment.LoadFailure{Err: f}
		}
		return 0, fmt.Errorf("clues: %w", err)
	}
	switch end := end.(type) {
	case ontologyagent.CluesDone:
		return end.Shared, nil
	case ontologyagent.CluesInvalidMappings:
		return 0, &enrichment.LoadFailure{
			Err: permanent(clip("the version's mappings don't fit its tables: "+strings.Join(end.Errors, "; ")), nil),
		}
	case ontologyagent.CluesSourceUnavailable:
		r.snapshots.Forget(sources, end.Source)
		return 0, &enrichment.LoadFailure{
			Err: retry("the ontology agent could not read a synced table; Helix will retry", fmt.Errorf("source %s unavailable", end.Source)),
		}
	}
	return 0, errors.New("clues: the ontology agent found no [enrichments] item where Helix read one")
}

// tables resolves the version's generation's tables to the snapshots the
// job pinned, and its table files still uploaded in the version's sets to
// their reads (documentTables), as local files under the agent's files root.
// A table its mappings read that is no longer synced fails the load for good,
// naming it, as a mapped table file that is gone does, before anything is
// pinned or written: a refresh that fails so leaves the current load serving
// as it was. A table they don't read is left out.
// The job's first call pins the newest snapshot of each table, before
// downloading any (SnapshotCache.Pinned), and sets job.Sources; every later
// call, in that attempt or another, reads those. So a load's People
// enrichment step and its Ingest read the same rows, however long the job
// parks while its people are looked up: a parked job is queued, and the
// sweep keeps the snapshots a queued or running job pins.
func (r *runner) tables(ctx context.Context, job *model.FoundryGraphJob, version *model.OntologyVersion, def ontologyagent.Definition) ([]ontologyagent.Source, error) {
	if version.GenerationID == nil {
		return nil, permanent("the version has no generation to name its tables", nil)
	}
	gen, err := r.db.GetOntologyGeneration(ctx, job.OntologyID, *version.GenerationID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, permanent("the version's generation is gone", err)
	}
	if err != nil {
		return nil, retry("could not read the synced data; Helix will retry", err)
	}
	mapped, err := model.MappedSources(def.MappingsTOML)
	if err != nil {
		return nil, permanent("the version's mappings can't be read", err)
	}
	files, err := r.documentTables(ctx, job, version, mapped, gen)
	if err != nil {
		return nil, err
	}
	// The first attempt pins the snapshots it reads, so a sync that lands
	// before a retry can't change the data under the load.
	pin := func(pins []model.FoundryLoadSource) error {
		if err := r.db.SetFoundryGraphJobSources(ctx, job.ID, r.workerID, pins); errors.Is(err, foundrystore.ErrNotFound) {
			return &ontologygen.Failure{Message: "the load moved to another worker", Err: err}
		} else if err != nil {
			return &ontologygen.Failure{Message: "could not record the synced data the load reads; Helix will retry", Err: err}
		}
		return nil
	}
	tables, record := gen.Input.Tables, pin
	if job.Kind == model.FoundryGraphJobReload {
		// A reload reads exactly what it was queued with: the generation's
		// tables it pinned, and none it didn't (one no mapping reads that the
		// load holds no snapshot of), never a newest snapshot in their place.
		tables, record = reloadTables(gen.Input.Tables, job.Sources), nil
	}
	sources, pins, err := r.snapshots.Pinned(ctx, job.WorkspaceID, tables, files, mapped, job.Sources, record)
	var genFailure *ontologygen.Failure
	if errors.As(err, &genFailure) {
		var missing *ontologyagent.MissingSnapshotError
		if job.Kind == model.FoundryGraphJobReload && genFailure.Permanent && errors.As(err, &missing) {
			return nil, permanent(reloadSnapshotGone(missing), err)
		}
		return nil, &failure{Message: clip(genFailure.Message), Permanent: genFailure.Permanent, Err: genFailure.Err}
	}
	if err != nil {
		return nil, retry("could not read the synced data; Helix will retry", err)
	}
	job.Sources = pins
	return sources, nil
}

// serve binds the job's ontology's database and serves a proxy to it for the
// attempt. Every kind of job writes the database, so with
// foundry.graph.load_rate_limit set it first lifts the database's rate limit
// for the attempt (boost). The stop it returns closes the proxy, then lowers
// the limit again; the caller runs it however the attempt ends. The proxy
// lives as long as the attempt: a lease that may lapse ends ctx, and with it
// every write. A query the gateway turns away before running it is sent
// again for up to a third of the agent's Helix timeout, which leaves the
// rest to the query itself. The attempt keeps the proxy, which says once it
// ends whether a database still starting turned it away (attempt.starting).
func (r *runner) serve(ctx context.Context, job *model.FoundryGraphJob, a *attempt) (graphproxy.Binding, ontologyagent.HelixTarget, func(), error) {
	binding, err := graphproxy.Bind(ctx, r.db, r.dbs, job.WorkspaceID, job.OntologyID, job.Kind)
	switch code := status.Code(err); {
	case err == nil:
	case code == codes.NotFound:
		return binding, ontologyagent.HelixTarget{}, nil, permanent(status.Convert(err).Message(), err)
	case code == codes.FailedPrecondition:
		// Paused queries or a cluster mid-change: either can lift before the attempts run out.
		return binding, ontologyagent.HelixTarget{}, nil, retry(status.Convert(err).Message(), err)
	default:
		return binding, ontologyagent.HelixTarget{}, nil, retry("the ontology's database can't be reached; Helix will retry", err)
	}
	release := func() {}
	if r.cfg.Foundry.Graph.LoadRateLimit.Enabled() {
		boostStart := r.now()
		release, err = r.boost(ctx, job, binding.TenantID)
		r.timeStep("boost", boostStart)
		if err != nil {
			return binding, ontologyagent.HelixTarget{}, nil, err
		}
	}
	helixTimeout := time.Duration(r.cfg.Foundry.Graph.HelixTimeoutSecs) * time.Second
	proxy, err := graphproxy.Serve(ctx, binding, r.gateway, func(ctx context.Context) error {
		_, err := graphproxy.Bind(ctx, r.db, r.dbs, job.WorkspaceID, job.OntologyID, job.Kind)
		return err
	}, helixTimeout/3)
	if err != nil {
		release()
		return binding, ontologyagent.HelixTarget{}, nil, retry("the database proxy could not start; Helix will retry", err)
	}
	a.proxy, a.ontologyCreated, a.endpoint = proxy, binding.CreatedAt, binding.Endpoint
	stop := func() {
		_ = proxy.Close() // best-effort: the next attempt has its own
		release()         // after the proxy closes: no write of the attempt outlives its boost
	}
	return binding, ontologyagent.HelixTarget{
		URL: proxy.URL(), Token: proxy.Token(), MaxRequestBytes: graphproxy.MaxRequestBytes,
		TimeoutSecs: uint64(r.cfg.Foundry.Graph.HelixTimeoutSecs),
	}, stop, nil
}

// update records the attempt's phase and progress; a lost lease ends the attempt.
func (r *runner) update(ctx context.Context, job *model.FoundryGraphJob, phase model.FoundryGraphJobPhase, a *attempt) error {
	err := r.db.UpdateFoundryGraphJob(ctx, job.ID, r.workerID, model.FoundryGraphJobUpdate{
		Phase: phase, Progress: a.progress, IngestViolations: a.ingestViolations,
	})
	if errors.Is(err, foundrystore.ErrNotFound) {
		return retry("the job's lease was lost", err)
	}
	if err != nil {
		log.From(ctx).Warn("record graph job progress failed", "job", job.ID, "err", err)
	}
	return nil
}

// documentTables are the table files the version's generation recorded that
// are still uploaded, read and in the version's sets, which the load reads
// as tables. A file its mappings read (mapped, model.MappedSources) that is
// gone fails the load for good: the version maps a table that is no longer
// there, until it is revised.
func (r *runner) documentTables(ctx context.Context, job *model.FoundryGraphJob, version *model.OntologyVersion, mapped []string,
	gen *model.OntologyGeneration) ([]ontologyagent.DocumentTable, error) {
	if len(gen.Input.Documents) == 0 {
		return nil, nil
	}
	scope, err := r.db.GetOntologyVersionScope(ctx, job.OntologyID, version.ID)
	if err != nil {
		return nil, retry("could not read the version's document sets; Helix will retry", err)
	}
	files, gone, err := ontologyagent.ResolveDocumentTables(ctx, r.db, job.WorkspaceID, gen.Input.Documents, scope)
	if err != nil {
		return nil, retry("could not read the version's files; Helix will retry", err)
	}
	for _, g := range gone {
		if slices.Contains(mapped, g.ID) {
			return nil, permanent(clip(ontologyagent.GoneFileWords(g.Name)), nil)
		}
	}
	return files, nil
}

// ingest loads the tables, at the snapshots the job pinned (tables), and,
// for a version that enriches people (item), the profiles its step chose. They
// are staged as foundry_enrichment in the attempt's own directory, which is
// removed once Ingest returns: the profiles' bytes are the load's, so every
// attempt stages the same ones.
func (r *runner) ingest(ctx context.Context, job *model.FoundryGraphJob, version *model.OntologyVersion, def ontologyagent.Definition,
	binding graphproxy.Binding, target ontologyagent.HelixTarget, ontologyVersion model.LoadLabel, item *ontologyagent.Enrichment,
	profiles *model.FoundryEnrichmentApplied, a *attempt) error {
	if err := r.update(ctx, job, model.FoundryGraphJobIngest, a); err != nil {
		return err
	}
	tablesStart := r.now()
	tables, err := r.tables(ctx, job, version, def)
	if err != nil {
		return err
	}
	r.timeStep("tables", tablesStart)
	sources := tables
	if profiles != nil {
		dir := filepath.Join(jobsDir, job.ID, "enrichment")
		if err := os.RemoveAll(filepath.Join(r.snapshots.WorkDir, dir)); err != nil {
			return retry("could not prepare People enrichment's profiles; Helix will retry", err)
		}
		defer func() { _ = os.RemoveAll(filepath.Join(r.snapshots.WorkDir, dir)) }() // best-effort: the next attempt stages afresh
		path := filepath.Join(dir, ontologyagent.EnrichmentSourceID+".jsonl")
		if err := enrichment.Stage(ctx, r.enrichment.Files.Store, *profiles, filepath.Join(r.snapshots.WorkDir, path)); err != nil {
			return retry("could not read People enrichment's profiles; Helix will retry", err)
		}
		sources = append(slices.Clip(tables), ontologyagent.EnrichmentSource(path, profiles.SHA256))
	}
	req := ontologyagent.IngestRequest{
		RequestID: job.ID, Database: binding.TenantID, Load: job.LoadID, OntologyTOML: def.OntologyTOML, OntologyVersion: ontologyVersion,
		Helix: target, MappingsTOML: def.MappingsTOML, Sources: sources, ChunkRows: uint64(r.cfg.Foundry.Graph.ChunkRows),
	}
	var moved func(json.RawMessage) error
	switch remap, err := r.remapOf(ctx, job, version); {
	case err != nil:
		return err
	case remap != nil:
		// The load moves to the job's version: every call names it so, and
		// the engine finds the marker at the version it moves from, or, on a
		// retry, at this one. A remapped stream refuses change files, and
		// every other is pinned where the load holds it, so none goes.
		req.OntologyVersion, req.Reload = version.LoadLabel(), remap.reload
		moved = func(e json.RawMessage) error { return r.markerMoved(ctx, job, version, def, remap, e) }
	case inPlace(job.Kind):
		req.Reload = ontologyagent.ReloadDiff{}
		changes := filepath.Join(r.snapshots.WorkDir, jobsDir, job.ID, "changes")
		defer func() { _ = os.RemoveAll(changes) }() // best-effort: the next attempt merges afresh
		req.Sources = changeFiles(ctx, r.db, r.snapshots.Snapshots, r.snapshots.WorkDir, job, def.MappingsTOML, sources)
	}
	result, err := r.callIngest(ctx, job, req, moved, a)
	if err == nil && result.Status == ontologyagent.IngestPositionMismatch {
		// The load holds those tables at other positions than their change files start from.
		if req.Sources, err = withoutChanges(req.Sources, result.Positions); err != nil {
			return permanent("the ontology agent returned a result Helix can't read", err)
		}
		req.RequestID = job.ID + ":snapshots"
		result, err = r.callIngest(ctx, job, req, moved, a)
	}
	if err != nil {
		return err
	}
	switch result.Status {
	case ontologyagent.IngestDone:
		// An apply's or a reload's report counts what it changed, not what
		// the load holds.
		if inPlace(job.Kind) {
			a.applied, a.settled = result.Applied, result.Settled
			if n := result.Settled.Unsettled; n > 0 {
				reloadUnsettled.WithLabelValues(string(job.Kind)).Add(float64(n))
				log.From(ctx).Warn("graph job: rows still wait for what changed around them", "job", job.ID, "kind", job.Kind,
					"unsettled", n, "rounds", result.Settled.Rounds)
			}
			return nil
		}
		// The next update records it with the phase past Ingest, which no retry runs again.
		a.ingestViolations = ontologyagent.IngestViolations(result.Report)
		if item == nil {
			return nil
		}
		applied, unmatched, ok := ontologyagent.EnrichmentApplied(result.Report, item.Name)
		if !ok {
			log.From(ctx).Warn("graph job: the ingest report doesn't say what the profiles bound", "job", job.ID)
			return nil
		}
		switch err := r.db.RecordFoundryLoadEnrichmentIngest(ctx, job.LoadID, r.workerID, applied, unmatched); {
		case errors.Is(err, foundrystore.ErrNotFound):
			return retry("the job's lease was lost", err)
		case err != nil:
			log.From(ctx).Warn("graph job: record what the profiles bound failed", "job", job.ID, "err", err)
		}
		return nil
	case ontologyagent.IngestLoadMismatch:
		a.mayHaveWritten = false
		return r.mismatch(ctx, job, result.StoredVersion, "; start a new load")
	case ontologyagent.IngestLoadUnknown:
		a.mayHaveWritten = false
		return permanent("this load is being deleted from the database; start a new load", nil)
	case ontologyagent.IngestIndexesPending:
		return &failure{Uncounted: true, Message: "the database is still indexing its data; Helix will retry",
			Err: fmt.Errorf("index on %s still building", result.Label)}
	case ontologyagent.IngestSourcesChanged:
		a.mayHaveWritten = false
		return permanent("the tables were synced again while this load was written; start a new load", nil)
	case ontologyagent.IngestInvalidMappings:
		a.mayHaveWritten = false
		return permanent(clip("the version's mappings don't fit its tables: "+strings.Join(result.Errors, "; ")), nil)
	case ontologyagent.IngestSourceUnavailable:
		r.snapshots.Forget(tables, result.Source)
		return retry("the ontology agent could not read a synced table; Helix will retry", fmt.Errorf("source %s unavailable", result.Source))
	case ontologyagent.IngestOutcomeUnknown:
		if err := conflictFailure(result.Error); err != nil {
			return err
		}
		return inDoubt(result, r.cfg.Host.Local)
	case ontologyagent.IngestCancelled:
		return retry("the load was stopped; Helix will retry", nil)
	case ontologyagent.IngestDiffUnsupported:
		a.mayHaveWritten = false
		why := fmt.Sprintf("%s (%s)", result.Reason, strings.Join(result.Unsupported, ", "))
		if job.Kind == model.FoundryGraphJobReload {
			return reloadUnsupported(why)
		}
		return unsupported(why)
	case ontologyagent.IngestPositionMismatch:
		a.mayHaveWritten = false
		why := "the graph holds the tables at other positions than their snapshots"
		if job.Kind == model.FoundryGraphJobReload {
			return reloadUnsupported(why)
		}
		return unsupported(why)
	case ontologyagent.IngestNotConfined:
		a.mayHaveWritten = false
		var selected []string
		if job.Reload != nil {
			selected = job.Reload.Subgraphs()
		}
		return permanent(notConfined(selected, version.Version, result.Unconfined), nil)
	default:
		if err := conflictFailure(result.Error); err != nil {
			return err
		}
		if err := sweepFailure(result, r.cfg.Host.Local); err != nil {
			return err
		}
		if err := hostFailure(result.Error); err != nil {
			return err
		}
		return retry("the database refused a write; Helix will retry", errors.New(result.Error))
	}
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
func inDoubt(result ontologyagent.IngestResult, local bool) error {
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
func sweepFailure(result ontologyagent.IngestResult, local bool) error {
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
	if result.Status == ontologyagent.IngestOutcomeUnknown {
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

// callIngest sends req to Ingest, counting its chunks as they come, and
// keeps its result as the job's ingest report. A remap's marker_moved event
// goes to moved; an error it returns cancels the call and is the attempt's.
func (r *runner) callIngest(ctx context.Context, job *model.FoundryGraphJob, req ontologyagent.IngestRequest,
	moved func(json.RawMessage) error, a *attempt) (ontologyagent.IngestResult, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return ontologyagent.IngestResult{}, fmt.Errorf("encode ingest request: %w", err)
	}
	// A reload records, before its first Ingest, that the job may have
	// written its load from here on: its failure then queues a full load.
	if job.Kind == model.FoundryGraphJobReload && !a.mayHaveWritten {
		switch err := r.db.MarkFoundryGraphJobTouched(ctx, job.ID, r.workerID); {
		case errors.Is(err, foundrystore.ErrNotFound):
			return ontologyagent.IngestResult{}, retry("the job's lease was lost", err)
		case err != nil:
			return ontologyagent.IngestResult{}, retry("could not record the reload's start; Helix will retry", err)
		}
	}
	a.mayHaveWritten = true
	ingestStart := r.now()
	streamed := false
	raw, err := r.agent.Ingest(ctx, body, func(e json.RawMessage) error {
		streamed = true
		switch name, _ := ontologyagent.EventName(e); {
		case name == "marker_moved" && moved != nil:
			return moved(e)
		case name != "chunk":
			return nil
		}
		rows, outcome := chunkCounts(e)
		a.rows += rows
		chunkRows.WithLabelValues(string(job.Kind)).Add(float64(rows))
		chunks.WithLabelValues(string(job.Kind), outcome).Inc()
		a.wroteChunk = a.wroteChunk || outcome == "loaded"
		a.progress.ChunksDone++
		return r.update(ctx, job, model.FoundryGraphJobIngest, a)
	})
	r.timeStep("ingest", ingestStart)
	if err != nil {
		return ontologyagent.IngestResult{}, callFailure("load the tables", err, streamed)
	}
	a.results["ingest"] = raw
	result, err := ontologyagent.DecodeIngestResult(raw)
	if err != nil {
		return ontologyagent.IngestResult{}, permanent("the ontology agent returned a result Helix can't read", err)
	}
	return result, nil
}

// reachedBudget ends a run the job's or the month's budget stopped.
const reachedBudget = "the load reached its budget; documents it did not finish wait for the next load"

// allowanceSet is one set's pending documents, newest first, which a job no
// person started extracts within the set's allowance: what such work may
// spend this UTC month on the set, and on its workspace's sets of its
// connector's kind together.
type allowanceSet struct {
	id        string
	allowance model.FoundrySetAllowance
	docs      []*model.FoundryDocument
}

// extract sends the documents the job's load waits for to Extract, each
// with every artifact saved for it (run, step 5). A job no person started
// splits them (partition): the rest go first, in one Extract under the
// job's and the month's budget (budget); then each set with an allowance,
// in an Extract of its own. Just before a set's Extract its spend is read
// again: with nothing left of its allowance or of its workspace's
// (model.FoundryDocumentSetSpend.Left), its documents are held, never
// downloaded or recorded (helix_foundry_graph_documents_held_total);
// otherwise the Extract spends at most the least of what the budget leaves
// after what the attempt recorded and what the allowance leaves, so a call
// overshoots it by at most the documents in flight. An Extract the
// allowance stops goes on to the next set; one the job's or the month's
// budget stops ends the run, as the first Extract's does. A held or stopped
// set then ends the job budget_exhausted, naming its source: ended
// succeeded with documents it never recorded, the job would be requeued at
// once (FinishFoundryGraphJob). Any budget stop, the allowance's, the
// job's or the month's, hands the sets it left unfinished to the job's
// outcome (HeldSets), so a refresh that held a source's pieces never
// replaces the load it refreshed with less of that source than it had. An
// attempt that owes the sweep and sent nothing sends an empty Extract,
// which spends nothing.
func (r *runner) extract(ctx context.Context, job *model.FoundryGraphJob, def ontologyagent.Definition,
	binding graphproxy.Binding, target ontologyagent.HelixTarget, ontologyVersion model.LoadLabel, providers []string, a *attempt) (err error) {
	if err := r.update(ctx, job, model.FoundryGraphJobDocuments, a); err != nil {
		return err
	}
	pending, err := r.db.ListPendingFoundryDocuments(ctx, job.LoadID)
	if err != nil {
		return retry("could not list the documents; Helix will retry", err)
	}
	// A re-read Foundry queued on its own (store.QueueFoundryReread) sends
	// what a failure that passes left unread (ai.Rereads), and what no job
	// recorded: a document the model failed for good (too long, refused)
	// would be paid for again on every re-read, for nothing. The next job
	// anything else queues sends it.
	if job.ClientToken != nil && strings.HasPrefix(*job.ClientToken, model.FoundryRereadToken) && len(pending) > 0 {
		ids := make([]string, len(pending))
		for i, d := range pending {
			ids[i] = d.ID
		}
		rows, err := r.db.ListFoundryDocumentExtractions(ctx, job.LoadID, ids)
		if err != nil {
			return retry("could not read the documents' extractions; Helix will retry", err)
		}
		pending = slices.DeleteFunc(slices.Clone(pending), func(d *model.FoundryDocument) bool {
			e, ok := rows[d.ID]
			return ok && (e.Error == nil || e.Error.Code != model.FoundryExtractionModel ||
				!ai.Rereads(ontologyagent.ModelFailure(e.Error.ModelFailure)))
		})
	}
	// What a remap owes a read again (model.FoundryResendRemap) goes with
	// the rest, under the same budget: a document waiting anyway goes as it
	// is, any other as a replacement (replace: its id also in its Extract's
	// remove), which the engine places first and reads again in place.
	owed, err := r.db.ListFoundryRemapResends(ctx, job.ID, r.workerID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return retry("the job's lease was lost", err)
	}
	if err != nil {
		return retry("could not list the documents to read again; Helix will retry", err)
	}
	replace := map[string]bool{}
	a.remaps = map[string]*model.FoundryLoadResend{}
	waiting := make(map[string]bool, len(pending))
	for _, d := range pending {
		waiting[d.ID] = true
	}
	for _, o := range owed {
		a.remaps[o.DocumentID] = o
		if !waiting[o.DocumentID] {
			pending = append(pending, o.Document)
			replace[o.DocumentID] = true
		}
	}
	removed, err := r.db.ListRemovedFoundryDocuments(ctx, job.LoadID)
	if err != nil {
		return retry("could not list the documents to remove; Helix will retry", err)
	}
	// A previous attempt in documents may have committed every document but
	// stopped before Extract's final sweep. Any Extract finishes it.
	needsSweep := job.Phase == model.FoundryGraphJobDocuments
	if len(pending) == 0 && len(removed) == 0 && !needsSweep {
		return r.update(ctx, job, model.FoundryGraphJobFinishing, a)
	}
	free, sets, err := r.partition(ctx, job, pending)
	if err != nil {
		return err
	}
	// finished are the sets whose Extract ended every document it was sent;
	// a budget stop holds the rest (attempt.held).
	finished := map[string]bool{}
	defer func() {
		var f *failure
		if !errors.As(err, &f) || !f.Budget {
			return
		}
		for _, set := range sets {
			if !finished[set.id] {
				a.held = append(a.held, set.id)
			}
		}
	}()
	jobDir := filepath.Join(jobsDir, job.ID)
	if len(pending) > 0 {
		if err := os.RemoveAll(filepath.Join(r.snapshots.WorkDir, jobDir)); err != nil {
			return retry("could not prepare the documents; Helix will retry", err)
		}
		defer func() { _ = os.RemoveAll(filepath.Join(r.snapshots.WorkDir, jobDir)) }() // best-effort: the next attempt starts afresh
	}
	// swept means an Extract reached the run's end, where the engine sweeps.
	swept := false
	if len(removed) > 0 {
		// Removals go first, in an Extract of their own: they spend nothing.
		if _, err := r.send(ctx, job, def, binding, target, ontologyVersion, job.ID+":remove", "remove", []ontologyagent.ExtractDocument{},
			removed, 0, providers, a); err != nil {
			return err
		}
		swept = true
	}
	if len(free) > 0 {
		maxUSD, spent, err := r.budget(ctx, job, a)
		if err != nil {
			return err
		}
		documents, err := r.stage(ctx, job, jobDir, free, everyDocument, a)
		if err != nil {
			return err
		}
		if err := r.endUnstaged(ctx, job, free, documents, a); err != nil {
			return err
		}
		if len(documents) > 0 {
			exhausted, sent, err := r.sendSplit(ctx, job, def, binding, target, ontologyVersion, job.ID, "extract", documents, replace, maxUSD,
				providers, a)
			a.letGo()
			switch {
			case err != nil:
				return err
			case exhausted && spent != nil:
				return spent
			case exhausted:
				return &failure{Budget: true, Message: reachedBudget}
			}
			swept = swept || sent
		}
	}
	// stop is how the first set its allowance held or stopped ends the job.
	var stop *failure
	for _, set := range sets {
		spends, err := r.db.FoundryDocumentSetSpend(ctx, job.WorkspaceID, []string{set.id}, r.now())
		if err != nil {
			return retry("could not read an API source's spend; Helix will retry", err)
		}
		spend, ok := spends[set.id]
		if !ok {
			return retry("could not read an API source's spend; Helix will retry", fmt.Errorf("document set %s is gone", set.id))
		}
		remaining := spend.Left(set.allowance)
		if remaining <= 0 {
			documentsHeld.WithLabelValues("set_allowance").Add(float64(len(set.docs)))
			if stop == nil {
				stop = allowanceSpent(spend, set.allowance)
			}
			continue
		}
		maxUSD, spent, err := r.budget(ctx, job, a)
		if err != nil {
			return err
		}
		documents, err := r.stage(ctx, job, jobDir, set.docs, everyDocument, a)
		if err != nil {
			return err
		}
		if err := r.endUnstaged(ctx, job, set.docs, documents, a); err != nil {
			return err
		}
		if len(documents) == 0 {
			a.letGo()
			finished[set.id] = true
			continue
		}
		remainingUSD := float64(remaining) / 1e6
		exhausted, sent, err := r.sendSplit(ctx, job, def, binding, target, ontologyVersion, job.ID+":"+set.id, "extract:"+set.id, documents,
			replace, min(maxUSD, remainingUSD), providers, a)
		a.letGo()
		switch {
		case err != nil:
			return err
		case !exhausted:
			finished[set.id] = true
		case spent != nil:
			return spent
		case remainingUSD >= maxUSD:
			return &failure{Budget: true, Message: reachedBudget}
		case stop == nil:
			stop = allowanceSpent(spend, set.allowance)
		}
		swept = swept || sent
	}
	if needsSweep && !swept {
		// JSON [] even when staging found only deleted originals.
		exhausted, err := r.send(ctx, job, def, binding, target, ontologyVersion, job.ID, "extract", []ontologyagent.ExtractDocument{}, nil, 0,
			providers, a)
		switch {
		case err != nil:
			return err
		case exhausted && stop == nil:
			return &failure{Budget: true, Message: reachedBudget}
		}
	}
	if stop != nil {
		return stop
	}
	return r.update(ctx, job, model.FoundryGraphJobFinishing, a)
}

// resend sends the engine what the job's load owes it again. The documents
// the load owes a resend (ListFoundryLoadResends) go to Extract, each with
// the load's decisions of it and no artifact, with nothing to spend: the
// load holds them, so the engine commits none again and takes none out.
// Since contract 4.17.0 it writes what each release names from the load's
// held review, its statement at its place with its score, and asks no
// model, whatever prompt or model the load was built under; each document's
// event says what became of every decision (recordDocument). So a person's
// approval of a held claim is a fact of the load within one job, at no model
// cost, and the document is never out of the load.
//
// They go in one Extract where one takes them. A mass of approvals, as the
// first carry after a deploy or a large Approve all brings, may be past what
// one request takes in decisions or bytes (failure.TooLarge): its documents
// then go in halves, in the load's order, each split again while it is too
// large, so no approval fails for the company it keeps. A single document
// too large for an Extract is not sent: its approvals are refused as
// too_large, and the resend goes on with the rest.
//
// A document the engine sends no event for, though the run ended, would
// have needed a model call the run has no money for, so the run ended
// budget_exhausted: its approvals are refused as not_replayed, as a new
// load is what applies them. Through contract 4.16.0 that was a document
// whose saved extraction didn't replay (the models or the engine's prompts
// changed since); since 4.17.0 a document the load holds needs none. A
// document the load holds with other text than it sends ends failed, and
// the engine refuses its releases as document_changed (contract 4.17.0):
// only a new load reads the new text. One the load can no
// longer send refuses them as document_gone (deleted, out of the load, or
// its text gone) or as document_unread (the load holds it, but no extraction
// of it to replay), one the engine failed as document_failed, one too large
// to send as too_large. Each ends its request, so a job never sends a
// document twice for one request, and one owed again while the job ran stays
// owed for the job that follows (EndFoundryLoadResend). A run that stops
// ends nothing it hadn't heard of, and the retry sends those again: the
// engine writes a release once, and a decision sent again finds no review
// (model.FoundryDecisionApplied.After).
//
// A document owed for a name (model.FoundryResendName: a resolve settled
// since its commit, of it or, as an alias, of a name its reviews ask about)
// goes with its saved model work, still with nothing to spend: the engine
// settles the name by replaying the commit's calls (contract 4.22.0), and
// says what became of each resolve of the document in its event's names,
// recorded on the load's copy (store recordFoundryNameOutcomes). Under a
// load read before prompt 9 the saved work lacks calls settling asks, so the
// names read not_replayed and the next load applies them. A document owed
// for several reasons goes once, and each request ends; one the engine sent
// no event for refuses each request's decisions, a name's its resolves. An
// alias carried to the load from another time (store carryFoundryResolves)
// owes, before anything owed is read, the documents of this load whose
// reviews ask about its name (oweAskingDocuments), which go the same way;
// until it has, its own document's name is not listed as owed. A name whose
// read fails waits, the rest is sent, and then the attempt is retried.
//
// The load's own decisions (model.FoundryResendDecisions) are owed when a
// person chose a value of a property or took a choice back. Every Extract
// carries all of the load's value decisions, and the engine sets each one's
// value and withdraws those it is no longer sent, before it reads any
// document: so the Extracts above answer that request too, and when none was
// sent (no document is owed, or none could be sent: each was gone, unread or
// too large), one of no documents does. If that one is too large, the value
// decisions alone are more than an Extract takes, and the job fails. The
// request is read before the first
// Extract and ended after one succeeds, and ends only if no decision changed
// meanwhile (EndFoundryLoadResend), so every value decision it marks applied
// was in an Extract that ended. That is all the job knows of one: the engine
// reports nothing of a value decision.
//
// Every reason so far spends nothing (model.FoundryResendApproval,
// model.FoundryResendDecisions). A reason that may spend, as a backfill of
// documents whose model calls a new version changes, passes its budget where
// this passes none.
func (r *runner) resend(ctx context.Context, job *model.FoundryGraphJob, def ontologyagent.Definition,
	binding graphproxy.Binding, target ontologyagent.HelixTarget, ontologyVersion model.LoadLabel, providers []string, a *attempt) error {
	if err := r.update(ctx, job, model.FoundryGraphJobDocuments, a); err != nil {
		return err
	}
	// What an alias carried to the load owes, before what is owed is read.
	unread, err := r.oweAskingDocuments(ctx, job, binding)
	if err != nil {
		return err
	}
	// Before the documents, and so before any Extract reads the decisions.
	decisions, err := r.db.FoundryLoadDecisionsOwed(ctx, job.LoadID)
	if err != nil {
		return retry("could not read what the load owes; Helix will retry", err)
	}
	owed, err := r.db.ListFoundryLoadResends(ctx, job.LoadID)
	if err != nil {
		return retry("could not list the documents to send again; Helix will retry", err)
	}
	// unsaid is a document an Extract carried to a run that reached its
	// documents and said nothing of its withdraws: they wait, unconfirmed
	// (model.FoundryResendEnd.Unsaid).
	end := func(o *model.FoundryLoadResend, refused string, unsaid bool) error {
		err := r.db.EndFoundryLoadResend(ctx, job.ID, r.workerID, model.FoundryResendEnd{
			DocumentID: o.DocumentID, Reason: o.Reason, Requests: o.Requests, Refused: refused, Unsaid: unsaid,
		})
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not record a document sent again; Helix will retry", err)
		}
		if refused != "" {
			resendsRefused.WithLabelValues(refused).Inc()
			log.From(ctx).Warn("graph job: a document's approvals were not applied", "job", job.ID, "document", o.DocumentID, "reason", refused)
		}
		return nil
	}
	a.resends, a.resendFailed = map[string][]*model.FoundryLoadResend{}, map[string]bool{}
	// endAll ends every request of a document, each refused as refused.
	endAll := func(doc, refused string, unsaid bool) error {
		for _, o := range a.resends[doc] {
			// A name's request says nothing of withdraws; with no event of its
			// document, no word came of its resolves.
			why, unsaidHere := refused, unsaid
			if o.Reason == model.FoundryResendName {
				unsaidHere = false
				if refused == model.FoundryReleaseNotReplayed {
					why = model.FoundryNameNoWord
				}
			}
			if err := end(o, why, unsaidHere); err != nil {
				return err
			}
		}
		delete(a.resends, doc)
		return nil
	}
	// named are the documents owed for a name, which go with their saved
	// model work: the engine settles the name by replaying it.
	named := map[string]bool{}
	var docs []*model.FoundryDocument
	for _, o := range owed {
		if o.Document == nil {
			if err := end(o, cmp.Or(o.Unsendable, model.FoundryReleaseDocumentGone), false); err != nil {
				return err
			}
			continue
		}
		if a.resends[o.DocumentID] == nil {
			docs = append(docs, o.Document)
		}
		a.resends[o.DocumentID] = append(a.resends[o.DocumentID], o)
		named[o.DocumentID] = named[o.DocumentID] || o.Reason == model.FoundryResendName
	}
	var documents []ontologyagent.ExtractDocument
	if len(docs) > 0 {
		jobDir := filepath.Join(jobsDir, job.ID)
		if err := os.RemoveAll(filepath.Join(r.snapshots.WorkDir, jobDir)); err != nil {
			return retry("could not prepare the documents; Helix will retry", err)
		}
		defer func() { _ = os.RemoveAll(filepath.Join(r.snapshots.WorkDir, jobDir)) }() // best-effort: the next attempt starts afresh
		if documents, err = r.stage(ctx, job, jobDir, docs, func(doc string) bool { return named[doc] }, a); err != nil {
			return err
		}
	}
	staged := map[string]bool{}
	for _, d := range documents {
		staged[d.DocID] = true
	}
	// stage leaves out a document whose text is gone.
	for _, doc := range docs {
		if staged[doc.ID] {
			continue
		}
		if err := endAll(doc.ID, model.FoundryReleaseDocumentGone, false); err != nil {
			return err
		}
	}
	// sent counts the Extracts sent: each has its own request id and call.
	sent := 0
	var sendAll func(batch []ontologyagent.ExtractDocument) error
	sendAll = func(batch []ontologyagent.ExtractDocument) error {
		requestID, call := job.ID, "resend"
		if sent > 0 {
			n := strconv.Itoa(sent + 1)
			requestID, call = job.ID+":"+n, "resend:"+n
		}
		_, err := r.send(ctx, job, def, binding, target, ontologyVersion, requestID, call, batch, nil, 0, providers, a)
		var f *failure
		switch {
		case err == nil:
			sent++
			return nil
		case !errors.As(err, &f) || !f.TooLarge:
			return err
		case len(batch) > 1:
			if err := sendAll(batch[:len(batch)/2]); err != nil {
				return err
			}
			return sendAll(batch[len(batch)/2:])
		case len(batch) == 0:
			// The load's value decisions alone are past what an Extract
			// takes: there is no document to leave out, so the job fails, as
			// a load of them would, and they are left unconfirmed.
			return err
		}
		// One document no Extract takes: failing the job for it would leave
		// every document after it unsent, and their approvals unconfirmed.
		return endAll(batch[0].DocID, model.FoundryReleaseTooLarge, false)
	}
	if len(documents) > 0 {
		if err := sendAll(documents); err != nil {
			return err
		}
	}
	// Each run reached its end: what it sent no event for needed a model call.
	// The engine decided its withdraws before it read any document, and said
	// nothing of them: they wait, unconfirmed.
	for _, d := range documents {
		if _, waiting := a.resends[d.DocID]; !waiting {
			continue
		}
		refused := model.FoundryReleaseNotReplayed
		if a.resendFailed[d.DocID] {
			refused = model.FoundryReleaseDocumentFailed
		}
		if err := endAll(d.DocID, refused, true); err != nil {
			return err
		}
	}
	if decisions != nil {
		// JSON [], as the sweep's Extract of no documents sends.
		if sent == 0 {
			if err := sendAll([]ontologyagent.ExtractDocument{}); err != nil {
				return err
			}
		}
		if err := end(decisions, "", false); err != nil {
			return err
		}
	}
	// Then the documents a fill owes, bounded, under the fill's budget.
	if err := r.fill(ctx, job, def, binding, target, ontologyVersion, providers, a); err != nil {
		return err
	}
	// What else was owed went; a name whose read failed is read again.
	if unread != nil {
		return unread
	}
	return r.update(ctx, job, model.FoundryGraphJobFinishing, a)
}

// fill sends the documents the load's applying fill owes
// (model.FoundryResendLink, a suggestion's "Add this link" after its move in
// place), with their saved work, the suggestion's link to fill and its
// spellings, whose reviews the fill takes (contract 4.33.0): each document
// is asked that link alone, of those the move added, and written as a later
// transaction of it. Off (foundry.heal.add_in_place), the binary is the
// rollback floor and sends none: it pauses the fill for
// model.FoundryFillOffPause instead, so its rows queue no job meanwhile and
// no job's end queues another that fills nothing. At most model.FoundryFillDocsPerJob a job,
// model.FoundryFillDocsPerExtract an Extract, for model.FoundryFillJobWall:
// what is left stays owed, and the job's end queues the next resend behind
// whatever else is due. Each Extract's budget is fillBudget's; one the fill
// can't afford stops the fill (cap reached) or pauses it (the ontology's
// day, or the workspace's month, spent), its documents still owed. A
// document that can't be sent ends refused; each that ends is recorded by
// recordFill.
func (r *runner) fill(ctx context.Context, job *model.FoundryGraphJob, def ontologyagent.Definition, binding graphproxy.Binding,
	target ontologyagent.HelixTarget, ontologyVersion model.LoadLabel, providers []string, a *attempt) error {
	fill, err := r.db.FoundryFillApplying(ctx, job.LoadID)
	if err != nil {
		return retry("could not read the load's fill; Helix will retry", err)
	}
	if fill == nil || fill.PausedUntil != nil && fill.PausedUntil.After(r.now()) {
		return nil
	}
	if !r.cfg.Foundry.Heal.AddInPlace {
		// Its rows would stay owed, and each job's end queue another that
		// sends none of them: paused, they queue none.
		err := r.db.PauseFoundryFill(ctx, job.ID, r.workerID, job.LoadID, fill.ID, r.now().Add(model.FoundryFillOffPause))
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not pause the load's fill; Helix will retry", err)
		}
		return nil
	}
	if fill.Link == "" || len(fill.Spellings) == 0 || !slices.Contains(fill.LinksAdded, fill.Link) {
		err := r.db.StopFoundryFill(ctx, job.ID, r.workerID, job.LoadID, fill.ID, model.FoundryFillFindingGone)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not record the fill's end; Helix will retry", err)
		}
		return nil
	}
	owed, err := r.db.ListFoundryLinkResends(ctx, job.LoadID, model.FoundryFillDocsPerJob)
	if err != nil {
		return retry("could not list the documents to fill; Helix will retry", err)
	}
	if len(owed) == 0 {
		return nil
	}
	jobDir := filepath.Join(jobsDir, job.ID, "fill")
	if err := os.RemoveAll(filepath.Join(r.snapshots.WorkDir, jobDir)); err != nil {
		return retry("could not prepare the documents; Helix will retry", err)
	}
	defer func() { _ = os.RemoveAll(filepath.Join(r.snapshots.WorkDir, jobDir)) }() // best-effort: the next attempt starts afresh
	ended := func(o *model.FoundryLoadResend, reason string) error {
		err := r.db.EndFoundryFillDocument(ctx, job.ID, r.workerID, fill.ID, o.DocumentID, o.Requests, reason)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not record a document filled; Helix will retry", err)
		}
		return nil
	}
	a.fills, a.filled, a.fillID = map[string]*model.FoundryLoadResend{}, map[string]ontologyagent.FilledEvent{}, fill.ID
	started := r.now()
	for n, chunk := 1, owed; len(chunk) > 0 && r.now().Sub(started) < model.FoundryFillJobWall; n++ {
		part := chunk[:min(len(chunk), model.FoundryFillDocsPerExtract)]
		chunk = chunk[len(part):]
		maxUSD, bound, err := r.fillBudget(ctx, job, fill.ID, a)
		if err != nil || bound == fillStopped {
			return err
		}
		var docs []*model.FoundryDocument
		for _, o := range part {
			if o.Document == nil {
				if err := ended(o, o.Unsendable); err != nil {
					return err
				}
				continue
			}
			docs = append(docs, o.Document)
			a.fills[o.DocumentID] = o
		}
		if len(docs) == 0 {
			continue
		}
		documents, err := r.stage(ctx, job, filepath.Join(jobDir, strconv.Itoa(n)), docs, everyDocument, a)
		if err != nil {
			return err
		}
		staged := map[string]bool{}
		for i := range documents {
			documents[i].Fill, documents[i].FillSpellings = []string{fill.Link}, fill.Spellings
			staged[documents[i].DocID] = true
		}
		// stage leaves out a document whose text is gone.
		for _, d := range docs {
			if !staged[d.ID] {
				if err := ended(a.fills[d.ID], model.FoundryReleaseDocumentGone); err != nil {
					return err
				}
				delete(a.fills, d.ID)
			}
		}
		if len(documents) == 0 {
			continue
		}
		exhausted, err := r.send(ctx, job, def, binding, target, ontologyVersion, job.ID+":fill:"+strconv.Itoa(n), "fill:"+strconv.Itoa(n),
			documents, nil, maxUSD, providers, a)
		a.letGo()
		if err != nil {
			return err
		}
		if exhausted {
			// A document needed more than the budget left: what bound it
			// says whether the fill stops (its own cap), pauses (the day's),
			// or goes on in the next job (the job's), so no job follows
			// another that can afford nothing.
			return r.fillSpent(ctx, job, fill.ID, bound)
		}
	}
	return nil
}

// fillBound is which cap bounds a fill's next Extract (fillBudget).
type fillBound int

const (
	// fillStopped: none is left; the fill stopped or paused already.
	fillStopped fillBound = iota
	// fillOwn: the fill's own cap.
	fillOwn
	// fillDay: the ontology's fills' day.
	fillDay
	// fillJob: the job's, or the workspace's month, as budget gives it.
	fillJob
)

// fillBudget is what the next Extract of the load's fill fillID may spend,
// and which cap bounds it: none once another fill applies, or none (a
// dismissal, a stop, another load made current), so a job never carries a
// fill's documents into the next fill's budget. Else the least of what the fill's cap leaves
// (model.FoundryFillCapUSD), what the ontology's fills may still spend
// today (model.FoundryFillDailyCapUSD, its resend jobs' spend over 24 hours,
// this one's so far), and the job's and the workspace's month caps
// (budget). A fill that can't go on now is fillStopped: past its cap it
// stops (model.FoundryFillCapReached), its documents no longer owed; past
// the day's, or the month's, it pauses until a day later, still owed, and
// the heal worker resumes it.
func (r *runner) fillBudget(ctx context.Context, job *model.FoundryGraphJob, fillID string, a *attempt) (maxUSD float64, bound fillBound,
	err error) {
	fill, err := r.db.FoundryFillApplying(ctx, job.LoadID)
	if err != nil {
		return 0, fillStopped, retry("could not read the load's fill; Helix will retry", err)
	}
	if fill == nil || fill.ID != fillID {
		return 0, fillStopped, nil
	}
	fillLeft := fill.CapUSD - fill.SpentUSD
	if fillLeft <= 0 {
		return 0, fillStopped, r.fillSpent(ctx, job, fillID, fillOwn)
	}
	day, err := r.db.SumFoundryFillSpend(ctx, job.OntologyID, r.now().Add(-24*time.Hour))
	if err != nil {
		return 0, fillStopped, retry("could not read the day's spend; Helix will retry", err)
	}
	// The job's row counts what its documents spent as each is recorded
	// (store.RecordFoundryFillDocument), this attempt's included.
	dayLeft := model.FoundryFillDailyCapUSD - float64(day)/1e6
	jobLeft, spent, err := r.budget(ctx, job, a)
	if err != nil {
		return 0, fillStopped, err
	}
	if dayLeft <= 0 || spent != nil {
		return 0, fillStopped, r.fillSpent(ctx, job, fillID, fillDay)
	}
	switch least := min(fillLeft, dayLeft, jobLeft); least {
	case fillLeft:
		return least, fillOwn, nil
	case dayLeft:
		return least, fillDay, nil
	default:
		return least, fillJob, nil
	}
}

// fillSpent ends what the load's fill fillID may do now, bound spent: its own cap
// stops it (model.FoundryFillCapReached), its documents no longer owed; the
// day's, or the workspace's month, pauses it a day, still owed; the job's
// leaves it to the next job, which has its own.
func (r *runner) fillSpent(ctx context.Context, job *model.FoundryGraphJob, fillID string, bound fillBound) error {
	var err error
	switch bound {
	case fillOwn:
		err = r.db.StopFoundryFill(ctx, job.ID, r.workerID, job.LoadID, fillID, model.FoundryFillCapReached)
		log.From(ctx).Info("graph job: a fill spent its cap", "job", job.ID, "load", job.LoadID)
	case fillDay:
		err = r.db.PauseFoundryFill(ctx, job.ID, r.workerID, job.LoadID, fillID, r.now().Add(24*time.Hour))
		log.From(ctx).Info("graph job: a fill paused for a day", "job", job.ID, "load", job.LoadID)
	default:
		return nil
	}
	if errors.Is(err, foundrystore.ErrNotFound) {
		return retry("the job's lease was lost", err)
	}
	if err != nil {
		return retry("could not record the fill's budget; Helix will retry", err)
	}
	return nil
}

// recordFill records what the engine said of a document it was sent to be
// filled (its "filled" event, then its "document" event), with what it
// spent, which ends its request (store.RecordFoundryFillDocument). One the
// engine failed for its model stays owed, and the attempt ends: a failure
// the workspace's own provider gives every document stops the job as for
// any, another is retried with the job's backoff; a job that fails for good
// backs the fill off (store failFoundryFill), so a model that keeps failing
// never sends job after job. One that ended with no "filled" event, or
// failed otherwise, ends refused.
func (r *runner) recordFill(ctx context.Context, job *model.FoundryGraphJob, event ontologyagent.DocumentEvent, o *model.FoundryLoadResend,
	resolved ai.Resolved, a *attempt) error {
	delete(a.fills, event.DocID)
	a.progress.DocumentsDone++
	a.spent += int64(event.Usage.USDMicros)
	u := event.Usage
	if f := event.Outcome.ModelFailure; f != "" {
		// What its calls spent before the failure is paid: the job's, the
		// fill's and the month's, so failures never spend past a cap unseen.
		spent := model.FoundryFillDocument{FillID: a.fillID, DocumentID: event.DocID, Requests: o.Requests, USDMicros: int64(u.USDMicros),
			InputTokens: int64(u.InputTokens), OutputTokens: int64(u.OutputTokens)}
		switch err := r.db.SpendFoundryFillDocument(ctx, job.ID, r.workerID, spent); {
		case errors.Is(err, foundrystore.ErrNotFound):
			return retry("the job's lease was lost", err)
		case err != nil:
			return retry("could not record a document's spend; Helix will retry", err)
		}
		cause := fmt.Errorf("document %s: the model failed: %s", event.DocID, f)
		c, stop := ai.DocumentFailure(resolved, f)
		if stop {
			return &failure{Model: true, Message: c.Message, Err: cause}
		}
		return retry(c.Message, cause)
	}
	d := model.FoundryFillDocument{FillID: a.fillID, DocumentID: event.DocID, Requests: o.Requests, USDMicros: int64(u.USDMicros),
		InputTokens: int64(u.InputTokens), OutputTokens: int64(u.OutputTokens), Outcome: ontologyagent.FillRefused,
		Reason: model.FoundryReleaseUnanswered}
	if filled, ok := a.filled[event.DocID]; ok && event.Outcome.Kind != ontologyagent.OutcomeFailed {
		d.Outcome, d.Reason, d.Facts, d.Held, d.ReviewsTaken = filled.Outcome.Kind, filled.Outcome.Reason, filled.Facts, filled.Held,
			filled.ReviewsTaken
	} else if event.Outcome.Kind == ontologyagent.OutcomeFailed {
		d.Reason = model.FoundryReleaseDocumentFailed
	}
	fillOutcomes.WithLabelValues(d.Outcome, d.Reason).Inc()
	p := event.Usage.Phases
	log.From(ctx).Info("graph job: a document filled", "job", job.ID, "document", event.DocID, "outcome", d.Outcome, "reason", d.Reason,
		"facts", d.Facts, "held", d.Held, "reviews_taken", d.ReviewsTaken, "usd_micros", d.USDMicros,
		"entity_calls", p.Entity.Calls, "link_calls", p.Link.Calls, "verify_calls", p.Verify.Calls,
		"replayed", p.Entity.Replayed+p.Link.Replayed+p.Verify.Replayed+p.Adjudicate.Replayed)
	err := r.db.RecordFoundryFillDocument(ctx, job.ID, r.workerID, d)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return retry("the job's lease was lost", err)
	}
	if err != nil {
		return retry("could not record a document filled; Helix will retry", err)
	}
	return r.update(ctx, job, model.FoundryGraphJobDocuments, a)
}

// move sends the move in place the job's load owes, if any
// (model.FoundryResendMove, a suggestion's "Add this link"): one Extract of
// no documents and no decisions, with fold, which spends nothing, at
// the version the load moves to. The engine moves its marker if the change
// only adds (contract 4.33.0), and its fold event says what came of it, which
// RecordFoundryLoadMove records in one transaction with the load's and the
// job's version. moved reports the load, and job, records the new version
// now. The engine's move is idempotent: sent again after its event was lost,
// it finds the marker moved and says so.
//
// The fold names the version it moves from by the load's own label, its
// marker's, which is not the fill's from version's where set-current moved
// the load in place since the graph recorded it. Where that label is already
// the target's (the load's row records the target while the fill still
// moves, as ReconcileFoundryLoadMarker leaves it after an attempt moved the
// marker and ended before its record), the fold names the fill's own from
// version, as it did before: the engine refuses a from_version equal to
// ontology_version before it reads the marker, and with the fill's it finds
// the marker at the target and says moved, with the links.
func (r *runner) move(ctx context.Context, job *model.FoundryGraphJob, binding graphproxy.Binding, target ontologyagent.HelixTarget,
	providers []string, a *attempt) (moved bool, err error) {
	fill, err := r.db.FoundryLoadMoveOwed(ctx, job.LoadID)
	if err != nil {
		return false, retry("could not read the load's move; Helix will retry", err)
	}
	if fill == nil {
		return false, nil
	}
	read := func(id string) (*model.OntologyVersion, ontologyagent.Definition, error) {
		var def ontologyagent.Definition
		v, err := r.db.GetOntologyVersion(ctx, job.OntologyID, id)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return nil, def, permanent("a version of the load's move is gone", err)
		}
		if err != nil {
			return nil, def, retry("could not read the load's move; Helix will retry", err)
		}
		if err := json.Unmarshal(v.Definition, &def); err != nil || v.Format != model.OntologyFormatAgentBundle {
			return nil, def, permanent("a version of the load's move is not an ontology agent draft", err)
		}
		return v, def, nil
	}
	from, fromDef, err := read(fill.FromVersionID)
	if err != nil {
		return false, err
	}
	to, toDef, err := read(fill.ToVersionID)
	if err != nil {
		return false, err
	}
	resolved, err := r.ai.ResolveServed(ctx, job.WorkspaceID, providers)
	if err != nil {
		c := ai.ResolveFailure(err).Logged(ctx, err)
		return false, &failure{Message: c.Message, Permanent: c.Permanent, Err: err}
	}
	fromLabel, err := r.loadLabel(ctx, job)
	if err != nil {
		return false, err
	}
	if fromLabel == to.LoadLabel() {
		fromLabel = from.LoadLabel()
	}
	body, err := json.Marshal(ontologyagent.ExtractRequest{
		RequestID: job.ID + ":move", Database: binding.TenantID, Load: job.LoadID, OntologyTOML: toDef.OntologyTOML,
		OntologyVersion: to.LoadLabel(), MappingsTOML: toDef.MappingsTOML, Helix: target, Documents: []ontologyagent.ExtractDocument{},
		// A move in place does nothing else (contract 4.33.0): no decision goes
		// with it, so none is applied that this call wouldn't record.
		Limits: ontologyagent.ExtractLimits{
			MaxUSD: 0, DocumentsInFlight: uint64(r.cfg.Foundry.Graph.DocumentsInFlight), MaxTextBytes: uint64(r.cfg.Foundry.Documents.MaxBytes),
		},
		Models: resolved.Extract(),
		Fold: &ontologyagent.ExtractFold{
			FromVersion: fromLabel, FromOntologyTOML: fromDef.OntologyTOML, FromMappingsTOML: fromDef.MappingsTOML,
		},
	})
	if err != nil {
		return false, fmt.Errorf("encode the move's extract request: %w", err)
	}
	var folded *ontologyagent.FoldEvent
	a.sentExtract, a.moveSent = true, true
	streamed := false
	raw, err := r.agent.Extract(ctx, body, resolved.Key, func(e json.RawMessage) error {
		streamed = true
		if name, _ := ontologyagent.EventName(e); name == "fold" {
			folded = &ontologyagent.FoldEvent{}
			if err := json.Unmarshal(e, folded); err != nil {
				return permanent("the ontology agent's word on the move can't be read", err)
			}
		}
		return nil
	})
	if err != nil {
		return false, callFailure("move the load to its new version", err, streamed)
	}
	a.results["move"] = raw
	if folded == nil {
		result, err := ontologyagent.DecodeExtractResult(raw)
		if err == nil && result.Status == ontologyagent.ExtractLoadUnknown {
			return false, permanent("the database does not hold this load, or it is being deleted; make another load current or start a new one", nil)
		}
		return false, retry("the ontology agent said nothing of the load's move; Helix will retry", err)
	}
	var outcome model.FoundryFoldOutcome
	switch folded.Outcome.Kind {
	case ontologyagent.FoldMoved:
		outcome = model.FoundryFoldOutcome{State: model.FoundryFillMoved, LinksAdded: folded.Outcome.LinksAdded}
	case ontologyagent.FoldNotAdditive:
		outcome = model.FoundryFoldOutcome{State: model.FoundryFillNeedsLoad, Why: folded.Outcome.Why}
	case ontologyagent.FoldMarkerElsewhere:
		// A move Foundry recorded and whose row never followed its marker:
		// put right, the job tries again at that version.
		switch reconciled, err := r.db.ReconcileFoundryLoadMarker(ctx, job.LoadID, folded.Outcome.Version); {
		case err != nil:
			return false, retry("could not read the load's version; Helix will retry", err)
		case reconciled:
			return false, retry(fmt.Sprintf("the load moved to %s in place; Helix will retry at it", folded.Outcome.Version), nil)
		}
		outcome = model.FoundryFoldOutcome{State: model.FoundryFillNeedsLoad,
			Why: []model.FoundryFoldWhy{{Kind: ontologyagent.FoldMarkerElsewhere, Item: folded.Outcome.Version}}}
	default:
		return false, retry("the ontology agent's word on the load's move can't be read; Helix will retry",
			fmt.Errorf("fold outcome %q", folded.Outcome.Kind))
	}
	switch err := r.db.RecordFoundryLoadMove(ctx, job.ID, r.workerID, fill, outcome); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return false, retry("the job's lease was lost", err)
	case err != nil:
		return false, retry("could not record the load's move; Helix will retry", err)
	}
	log.From(ctx).Info("graph job: a move in place", "job", job.ID, "load", job.LoadID, "from", fromLabel, "to", to.LoadLabel(),
		"outcome", folded.Outcome.Kind, "links", folded.Outcome.LinksAdded)
	if outcome.State != model.FoundryFillMoved {
		return false, nil
	}
	job.VersionID = fill.ToVersionID
	return true, nil
}

// carriedAliasesPerJob is the most aliases carried to a load whose asking
// documents one resend job owes (oweAskingDocuments), and
// askingDocumentsPerJob how many documents it owes them before it stops
// reading names: each document it owes is sent with its saved work, so a
// load that became current with many is worked through by job after job,
// each queued as the last ends (their documents' requests stay owed), rather
// than holding one job back for all of them. Each name's read is one lookup
// of the engine's index of reviews by name (contract 4.24.0), and owes every
// document that asks, so a job owes at most askingDocumentsPerJob - 1 plus
// one name's documents.
const (
	carriedAliasesPerJob  = 100
	askingDocumentsPerJob = 10000
)

// oweAskingDocuments owes the job's load, for a name
// (model.FoundryResendName), the documents whose reviews ask about the name
// of each alias carried to it (store ListFoundryCarriedAliases: a resolve
// that chose an entity, saved while another load was current), at most
// carriedAliasesPerJob of them and until askingDocumentsPerJob are owed, as
// store.SettleFoundryReviews owes them for one settled against the load; the
// store, in its transaction, has no Helix to read them from. One read of the
// load's reviews a type and name (ontologyagent.AskingQuery, the read the
// API makes, one lookup of the engine's index of reviews by name), every
// document that asks. They are owed under the ontology's lock while the load
// is current (store OweFoundryAskingResends), so the documents are this
// load's and the job reads them next, with the aliases' own documents; with
// the load no longer current none is owed, and the aliases wait, their
// documents' names held back, until a resend of the load owes them when it
// is current again.
// Owing a document again is harmless: a send whose reviews no longer ask
// about the name writes nothing (not_asked).
//
// A read that fails (an error, a status other than 200, an answer it can't
// read) leaves its aliases carried and their documents held back, and reads
// no other name: each goes to the same graph, and would fail the same way.
// The job goes on and sends what else is owed, so approvals and values never
// wait on a name's read, and unread says the attempt is retried once it has
// (Task.outcome's backoff); the store's failFoundryResends leaves an alias
// still unread when the attempts run out, for the next resend of the load.
// err is a failure of the store's, which retries the attempt at once.
func (r *runner) oweAskingDocuments(ctx context.Context, job *model.FoundryGraphJob, binding graphproxy.Binding) (unread, err error) {
	carried, err := r.db.ListFoundryCarriedAliases(ctx, job.LoadID, carriedAliasesPerJob)
	if err != nil {
		return nil, retry("could not read the names carried to the load; Helix will retry", err)
	}
	// The copies of each name, in the order first read.
	var names [][2]string
	copies := map[[2]string][]string{}
	for _, d := range carried {
		name := [2]string{d.Type, *d.NormName}
		if copies[name] == nil {
			names = append(names, name)
		}
		copies[name] = append(copies[name], d.ID)
	}
	owedDocuments := 0
	for _, name := range names {
		if owedDocuments >= askingDocumentsPerJob {
			log.From(ctx).Info("graph job: the names carried to the load owe more documents than a job sends; the rest wait for the next",
				"job", job.ID, "documents", owedDocuments)
			return nil, nil
		}
		body, err := ontologyagent.AskingQuery(job.LoadID, name[0], name[1])
		if err != nil {
			return nil, permanent("could not build the read of a name's reviews", err)
		}
		resp, err := r.gateway.Query(ctx, binding.Endpoint, binding.TenantID, body, nil)
		if err == nil && resp.StatusCode != 200 {
			err = fmt.Errorf("the database answered %d", resp.StatusCode)
		}
		var docs []string
		var past bool
		if err == nil {
			docs, past, err = ontologyagent.AskingDocuments(resp.Body)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, retry("the attempt stopped while reading a name's reviews", ctx.Err())
			}
			log.From(ctx).Warn("graph job: could not read which documents ask about a carried name; it waits, and the rest go",
				"job", job.ID, "aliases", len(carried), "err", err)
			return retry("could not read which documents ask about a name; Helix will retry", err), nil
		}
		if past {
			log.From(ctx).Warn("graph job: a carried name has more reviews in the load than one read returns; the rest of its documents wait for the next load",
				"job", job.ID, "documents", len(docs), "reviews", ontologyagent.AskingReviewsMax)
		}
		owed, err := r.db.OweFoundryAskingResends(ctx, job, r.workerID, copies[name], docs)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return nil, retry("the job's lease was lost", err)
		}
		if err != nil {
			return nil, retry("could not owe the documents that ask about a name; Helix will retry", err)
		}
		if !owed {
			log.From(ctx).Info("graph job: the load is no longer current; its carried names wait until it is", "job", job.ID)
			return nil, nil
		}
		owedDocuments += len(docs)
	}
	return nil, nil
}

// partition splits the documents a job sends. For a job no person started,
// those of each set whose connector's kind has an allowance
// (config.Foundry.SetAllowances: an API source's) go to that set's
// own Extract: the sets in the order of their newest pending document, each
// one's documents newest first, as ListPendingFoundryDocuments orders them.
// The rest are free, under the job's and the month's budget alone: uploads,
// other kinds' documents, and the documents a refresh replays, which the
// load it refreshes recorded extracted, duplicate or out of scope. Their
// saved artifacts replay at no cost (unless the engine, its prompts or its
// models changed), and the refresh replaces that load only once it holds
// them all, partial or not (FinishFoundryGraphJob). Any other job replays
// none: an extract's documents are new to its load, and what another
// ontology's loads extracted is theirs. A person's job has no allowance:
// every document is free. One read of the sets' spend, by primary key; a
// refresh also reads its load, and what the load it refreshes recorded of
// the sets' documents.
func (r *runner) partition(ctx context.Context, job *model.FoundryGraphJob, pending []*model.FoundryDocument) (
	free []*model.FoundryDocument, sets []*allowanceSet, err error) {
	if job.RequestedByUserID != nil || len(pending) == 0 {
		return pending, nil, nil
	}
	var setIDs []string
	seen := map[string]bool{}
	for _, doc := range pending {
		if !seen[doc.SetID] {
			seen[doc.SetID] = true
			setIDs = append(setIDs, doc.SetID)
		}
	}
	spend, err := r.db.FoundryDocumentSetSpend(ctx, job.WorkspaceID, setIDs, r.now())
	if err != nil {
		return nil, nil, retry("could not read the document sets' spend; Helix will retry", err)
	}
	allowances := r.cfg.Foundry.SetAllowances()
	limited := map[string]*allowanceSet{}
	for _, id := range setIDs {
		owned, isOwned := spend[id]
		if allowance, ok := allowances[owned.ConnectorKind]; isOwned && ok {
			limited[id] = &allowanceSet{id: id, allowance: allowance}
			sets = append(sets, limited[id])
		}
	}
	if len(sets) == 0 {
		return pending, nil, nil
	}
	replays := map[string]bool{}
	if job.Kind == model.FoundryGraphJobLoad && job.Origin == model.FoundryLoadByRefresh {
		load, err := r.db.GetFoundryLoad(ctx, job.OntologyID, job.LoadID)
		if err != nil {
			return nil, nil, retry("could not read the load; Helix will retry", err)
		}
		if load.RefreshesLoadID != nil {
			var ids []string
			for _, doc := range pending {
				if limited[doc.SetID] != nil {
					ids = append(ids, doc.ID)
				}
			}
			prior, err := r.db.ListFoundryDocumentExtractions(ctx, *load.RefreshesLoadID, ids)
			if err != nil {
				return nil, nil, retry("could not read what the refreshed load recorded; Helix will retry", err)
			}
			for id, e := range prior {
				switch e.Status {
				case model.FoundryExtractionExtracted, model.FoundryExtractionDuplicate, model.FoundryExtractionOutOfScope:
					replays[id] = true
				}
			}
		}
	}
	for _, doc := range pending {
		if set := limited[doc.SetID]; set != nil && !replays[doc.ID] {
			set.docs = append(set.docs, doc)
		} else {
			free = append(free, doc)
		}
	}
	// A set whose every document replays has no Extract of its own.
	return free, slices.DeleteFunc(sets, func(s *allowanceSet) bool { return len(s.docs) == 0 }), nil
}

// allowanceSpent ends a job no person started whose set's allowance held or
// stopped documents, naming the set's source: its own allowance when that
// had no more left than its workspace's, else the workspace's. Only API
// sources (connector kind events) have an allowance.
func allowanceSpent(spend model.FoundryDocumentSetSpend, a model.FoundrySetAllowance) *failure {
	if a.SetMicros-spend.USDMicros <= a.WorkspaceMicros-spend.WorkspaceUSDMicros {
		return &failure{Budget: true, Message: clip(fmt.Sprintf("the API source %q spent its $%.2f of this month's extraction by work no one "+
			"started; its newest pieces wait for next month or a load a person starts", spend.ConnectorName, float64(a.SetMicros)/1e6))}
	}
	return &failure{Budget: true, Message: clip(fmt.Sprintf("the workspace's API sources spent their $%.2f of this month's extraction by work "+
		"no one started; the newest pieces of %q wait for next month or a load a person starts", float64(a.WorkspaceMicros)/1e6,
		spend.ConnectorName))}
}

// send is one Extract of documents into the job's load, spending at most
// maxUSD, under requestID, its result kept in the job's report as call. It
// runs on the models and key the workspace's AI setting resolves to just
// before the call, of one of providers, the ones the agent calls.
// Each artifact the agent sends is saved before its document commits, and
// each document's end is recorded as it comes, with what became of each
// release decision sent with it. Exhausted means the run
// ended budget_exhausted, what it did not finish waiting; a done run must
// have ended every document it was sent. Any other end is the attempt's
// failure, and a request past the agent's message limit, or with more
// decisions than an Extract takes, fails for good before it is sent
// (failure.TooLarge).
func (r *runner) send(ctx context.Context, job *model.FoundryGraphJob, def ontologyagent.Definition, binding graphproxy.Binding,
	target ontologyagent.HelixTarget, ontologyVersion model.LoadLabel, requestID, call string, documents []ontologyagent.ExtractDocument, remove []string,
	maxUSD float64, providers []string, a *attempt) (exhausted bool, err error) {
	decisions, err := r.decisions(ctx, job, def.OntologyTOML, documents, a)
	if err != nil {
		return false, err
	}
	resolved, err := r.ai.ResolveServed(ctx, job.WorkspaceID, providers)
	if err != nil {
		c := ai.ResolveFailure(err).Logged(ctx, err)
		return false, &failure{Message: c.Message, Permanent: c.Permanent, Err: err}
	}
	body, err := json.Marshal(ontologyagent.ExtractRequest{
		RequestID: requestID, Database: binding.TenantID, Load: job.LoadID, OntologyTOML: def.OntologyTOML, OntologyVersion: ontologyVersion,
		MappingsTOML: def.MappingsTOML, Helix: target, Documents: documents, Decisions: decisions,
		Limits: ontologyagent.ExtractLimits{
			MaxUSD: maxUSD, DocumentsInFlight: uint64(r.cfg.Foundry.Graph.DocumentsInFlight),
			MaxTextBytes: uint64(r.cfg.Foundry.Documents.MaxBytes),
		},
		Models:     resolved.Extract(),
		Remove:     remove,
		AskedApart: a.askedApart,
	})
	if err != nil {
		return false, fmt.Errorf("encode extract request: %w", err)
	}
	if len(body) > r.maxRequestBytes {
		// gRPC would refuse it as a full agent, and every retry would too.
		return false, &failure{Message: "this version reads more documents than one load can send", Permanent: true, TooLarge: true, Bytes: true,
			Err: fmt.Errorf("the extract request is %d bytes; the agent takes %d", len(body), r.maxRequestBytes)}
	}
	// The job's total counts the documents of the Extracts it sends: one too
	// large to send, which a resend splits, counts none.
	a.progress.DocumentsTotal += len(documents)
	if err := r.update(ctx, job, model.FoundryGraphJobDocuments, a); err != nil {
		return false, err
	}
	sent := map[string]bool{}
	for _, d := range documents {
		sent[d.DocID] = true
	}
	// released is each release decision and withdraw sent, by its id.
	released := map[string]sentRelease{}
	for _, d := range decisions {
		if d.Kind == model.FoundryReviewRelease || d.Kind == model.FoundryReviewWithdraw {
			released[d.DecisionID] = sentRelease{doc: d.DocID, hash: d.StatementHash, withdraw: d.Kind == model.FoundryReviewWithdraw}
		}
	}
	artifacts := map[string]string{}
	done := a.progress.DocumentsDone
	// removing are the documents of remove not yet recorded as taken out:
	// not those documents also lists, which the engine replaces in place.
	removing := map[string]bool{}
	for _, docID := range remove {
		removing[docID] = !sent[docID]
	}
	// From here the engine may change the load's reviews: its sweep at the
	// run's end, the value decisions sent.
	a.sentExtract = true
	streamed := false
	raw, err := r.agent.Extract(ctx, body, resolved.Key, func(e json.RawMessage) error {
		streamed = true
		switch name, _ := ontologyagent.EventName(e); name {
		case "artifact":
			r.saveArtifact(ctx, job, e, sent, artifacts)
		case "filled":
			filled, err := ontologyagent.DecodeFilledEvent(e)
			if err != nil || !sent[filled.DocID] {
				log.From(ctx).Warn("graph job: ignored a fill Helix didn't send", "job", job.ID, "err", err)
				return nil
			}
			if a.filled != nil {
				a.filled[filled.DocID] = filled
			}
		case "document":
			return r.recordDocument(ctx, job, e, sent, artifacts, released, resolved, a)
		case "document_removed":
			var removed ontologyagent.DocumentRemoved
			switch err := json.Unmarshal(e, &removed); {
			case err == nil && sent[removed.DocID]:
				// A replacement, out before it is read again: its event follows.
				log.From(ctx).Info("graph job: a document left the load to be read again", "job", job.ID, "document", removed.DocID)
				return nil
			case err != nil || !removing[removed.DocID]:
				log.From(ctx).Warn("graph job: the ontology agent removed a document Helix didn't send", "job", job.ID, "event", string(e))
				return nil
			}
			log.From(ctx).Info("graph job: a document left the load", "job", job.ID, "document", removed.DocID,
				"facts", removed.FactsRemoved, "entities", removed.EntitiesRemoved)
			return r.recordRemoval(ctx, job, removed.DocID, removing)
		}
		return nil
	})
	if err != nil {
		return false, callFailure("extract the documents", err, streamed)
	}
	a.results[call] = raw
	result, err := ontologyagent.DecodeExtractResult(raw)
	if err != nil {
		return false, permanent("the ontology agent returned a result Helix can't read", err)
	}
	switch result.Status {
	case ontologyagent.ExtractDone:
		// Done took out every document of remove, those the load didn't hold included.
		for _, docID := range remove {
			if err := r.recordRemoval(ctx, job, docID, removing); err != nil {
				return false, err
			}
		}
		// Done means every document ended; one that didn't would be sent, and merged, forever.
		if ended := a.progress.DocumentsDone - done; ended < len(documents) {
			return false, retry("the ontology agent left documents unfinished; Helix will retry",
				fmt.Errorf("%d of %d documents ended", ended, len(documents)))
		}
		return false, nil
	case ontologyagent.ExtractBudgetExhausted:
		return true, nil
	case ontologyagent.ExtractLoadMismatch:
		return false, r.mismatch(ctx, job, result.StoredVersion, "")
	case ontologyagent.ExtractLoadUnknown:
		return false, permanent("the database does not hold this load, or it is being deleted; make another load current or start a new one", nil)
	case ontologyagent.ExtractIndexesPending:
		return false, &failure{Uncounted: true, Message: "the database is still indexing its data; Helix will retry",
			Err: fmt.Errorf("index on %s still building", result.Label)}
	case ontologyagent.ExtractCancelled:
		return false, retry("the load was stopped; Helix will retry", nil)
	case ontologyagent.ExtractOutcomeUnknown:
		if err := conflictFailure(result.Error); err != nil {
			return false, err
		}
		if err := hostFailure(result.Error); err != nil {
			return false, err
		}
		return false, retry("a document's write may not have landed; Helix will retry once the database settles",
			fmt.Errorf("document %s: %s", result.DocID, result.Error))
	default:
		if err := conflictFailure(result.Error); err != nil {
			return false, err
		}
		if err := hostFailure(result.Error); err != nil {
			return false, err
		}
		return false, retry("the database refused a write; Helix will retry", errors.New(result.Error))
	}
}

// sentRelease is a release decision an Extract sent, or a withdraw of one:
// its document, and the statement it binds.
type sentRelease struct {
	doc, hash string
	withdraw  bool
}

// recordRemoval forgets a document the agent took out of the job's load,
// once: a lost lease ends the attempt, and any other failure leaves it for
// the next extract to send again, which changes nothing in the graph.
func (r *runner) recordRemoval(ctx context.Context, job *model.FoundryGraphJob, docID string, removing map[string]bool) error {
	if !removing[docID] {
		return nil
	}
	delete(removing, docID)
	switch err := r.db.RecordFoundryDocumentRemoval(ctx, job.ID, r.workerID, docID); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return retry("the job's lease was lost", err)
	case err != nil:
		log.From(ctx).Warn("graph job: record a document's removal failed", "job", job.ID, "document", docID, "err", err)
		return nil
	}
	documentsRemoved.Inc()
	return nil
}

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
	body, err := json.Marshal(ontologyagent.DeleteLoadRequest{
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
	result, err := ontologyagent.DecodeDeleteLoadResult(raw)
	if err != nil {
		return permanent("the ontology agent returned a result Helix can't read", err)
	}
	switch result.Status {
	case ontologyagent.DeleteLoadDone:
		return nil
	case ontologyagent.DeleteLoadCancelled:
		if yielded {
			return yield()
		}
		return retry("the delete was stopped; Helix will retry", nil)
	case ontologyagent.DeleteLoadOutcomeUnknown:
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
			waiting, err := r.db.FoundryGraphJobWaiting(ctx, deleteWaited)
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

// budget is what an Extract of the attempt may spend, in dollars: what is
// left of the job's cap, less what the attempt recorded, and of the
// workspace's month, whichever is less. A job no person started (a refresh,
// or an extract no one asked for) has the month less a job's cap
// (model.FoundryGraphBudget.CapFor), which a person's work keeps. It is the
// attempt's grant of the month (monthGrants) until the attempt's next budget
// or its end, or until letGo; while the others this process runs hold too
// much of the month for it, it waits for them to give some back. With
// nothing left it is 0, and spent is how the run ends if it stops: the
// documents still go, with nothing to spend, so those whose saved artifacts
// replay commit at $0 (a refresh's, mostly), the rest wait, and the run ends
// budget_exhausted, or done when every one replayed. It also reaches the
// run's end, where the engine sweeps what an earlier attempt committed.
func (r *runner) budget(ctx context.Context, job *model.FoundryGraphJob, a *attempt) (maxUSD float64, spent *failure, err error) {
	a.letGo()
	g := r.cfg.Foundry.Graph
	for {
		month := g.MonthBudget(r.now())
		monthSpent, err := r.db.SumFoundryGraphJobSpend(ctx, job.WorkspaceID, month.Since)
		if err != nil {
			return 0, nil, retry("could not read the month's spend; Helix will retry", err)
		}
		monthCap := month.CapFor(job.RequestedByUserID)
		jobLeft := int64(g.MaxJobUSD*1e6) - job.Spend.USDMicros - a.spent
		monthLeft := monthCap - monthSpent
		switch {
		case jobLeft <= 0:
			return 0, &failure{Budget: true, Message: fmt.Sprintf("the load spent its $%.2f cap", g.MaxJobUSD)}, nil
		case monthLeft <= 0 && job.RequestedByUserID == nil:
			return 0, &failure{Budget: true, Message: fmt.Sprintf(
				"the workspace spent the $%.2f of this month's $%.2f that work no one started may use; the rest is kept for loads people start",
				float64(monthCap)/1e6, g.MonthlyUSD)}, nil
		case monthLeft <= 0:
			return 0, &failure{Budget: true, Message: fmt.Sprintf("the workspace spent this month's $%.2f of loads", g.MonthlyUSD)}, nil
		}
		want := min(jobLeft, monthLeft)
		release, released := r.grants.take(job.WorkspaceID, want, monthLeft)
		if release != nil {
			a.grant = release
			return float64(want) / 1e6, nil, nil
		}
		select {
		case <-released:
		case <-ctx.Done():
			return 0, nil, retry("the attempt stopped while other loads held the month's budget", ctx.Err())
		}
	}
}

// stage downloads each pending document's text under jobDir, for the agent,
// which reads the work directory, and, where replay says so, every artifact
// saved for it, whose model calls the agent replays at no cost: a document a
// run may commit, or a held one a name is settled in (contract 4.22.0),
// which replays its commit's model work. A resend's documents owed only
// approvals are held by its load, which writes them from what its reviews
// keep and reads no artifact (contract 4.17.0), so those stage none. Each
// artifact is a few kilobytes gzipped (1-5 KB for the 493 documents of a
// real load), stored once in the bucket and staged as a file the agent
// reads: no request carries one. A sample document, by its bytes' SHA-256,
// also gets the extraction shipped with the sample (sample.Extraction) as
// shippedArtifact, after its own, wherever saved work goes: a load of the
// sample replays it rather than paying the model for it again. The text is
// a text document's original, or what a PDF's read stored
// (model.FoundryDocument.TextKey), staged as ontologyagent.StageText writes
// it: a PDF is plain_text. A document whose text is gone is left out and
// marked deleted: a delete that removed its prefix but not the row would
// otherwise be owed, and merged, forever. A document with no text to send is never sent, and is recorded
// failed, which no later job sends again: a PDF whose read failed with the
// read's code (the document's read says why), anything else as unsupported.
// A PDF still being read never gets here: it is not pending until its read
// ends.
func (r *runner) stage(ctx context.Context, job *model.FoundryGraphJob, jobDir string, pending []*model.FoundryDocument,
	replay func(docID string) bool, a *attempt) ([]ontologyagent.ExtractDocument, error) {
	root := r.snapshots.WorkDir
	var out []ontologyagent.ExtractDocument
	for _, doc := range pending {
		key, ok := doc.TextKey()
		if !ok {
			code := model.FoundryExtractionUnsupported
			if doc.Read != nil && doc.Read.Error != nil {
				code = model.FoundryExtractionErrorCode(doc.Read.Error.Code)
			}
			err := r.db.RecordFoundryDocumentExtraction(ctx, job.ID, r.workerID, &model.FoundryDocumentExtraction{
				DocumentID: doc.ID, Status: model.FoundryExtractionFailed,
				Error: &model.FoundryExtractionError{Code: code, Retryable: false},
			}, false)
			if errors.Is(err, foundrystore.ErrNotFound) {
				return nil, retry("the job's lease was lost", err)
			}
			if err != nil {
				return nil, retry("could not record a document; Helix will retry", err)
			}
			continue
		}
		body, err := r.documents.Open(ctx, key)
		if errors.Is(err, document.ErrMissing) {
			if err := r.db.DeleteFoundryDocument(ctx, doc.WorkspaceID, doc.ID); err != nil && !errors.Is(err, foundrystore.ErrNotFound) {
				return nil, retry("could not read a document; Helix will retry", err)
			}
			continue
		}
		if err != nil {
			return nil, retry("could not read a document; Helix will retry", err)
		}
		stored, err := io.ReadAll(body)
		_ = body.Close() // best-effort: only read
		if err != nil {
			return nil, retry("could not read a document; Helix will retry", err)
		}
		media, ext, text, _ := ontologyagent.StageText(doc.MediaType, stored) // a document with text, checked above
		docPath := path.Join(jobDir, "docs", doc.ID+ext)
		if err := writeFile(filepath.Join(root, docPath), bytes.NewReader(text)); err != nil {
			return nil, retry("could not prepare the documents; Helix will retry", err)
		}
		if a.aliases[doc.ID], err = r.documentAliases(ctx, job, a, text); err != nil {
			return nil, err
		}
		prefix := document.ArtifactPrefix(job.WorkspaceID, doc.ID)
		var keys []string
		if replay(doc.ID) {
			if a.replayed == nil {
				a.replayed = map[string]bool{}
			}
			a.replayed[doc.ID] = true
			if keys, err = r.documents.List(ctx, prefix); err != nil {
				return nil, retry("could not read a document's saved extraction; Helix will retry", err)
			}
		}
		saved := []string{}
		for _, key := range keys {
			name, ok := strings.CutSuffix(strings.TrimPrefix(key, prefix), ".json.gz")
			if !ok || strings.Contains(name, "/") {
				continue
			}
			raw, err := r.documents.OpenArtifact(ctx, key)
			if err != nil {
				return nil, retry("could not read a document's saved extraction; Helix will retry", err)
			}
			artifactPath := path.Join(jobDir, "artifacts", doc.ID, name+".json")
			if err := writeFile(filepath.Join(root, artifactPath), bytes.NewReader(raw)); err != nil {
				return nil, retry("could not prepare the documents; Helix will retry", err)
			}
			saved = append(saved, artifactPath)
		}
		// A sample document's shipped extraction goes wherever saved work does,
		// last, so the document's own answers first.
		if shipped, ok := sample.Extraction(doc.SHA256); ok && a.replayed[doc.ID] {
			artifactPath := path.Join(jobDir, "artifacts", doc.ID, shippedArtifact)
			if err := writeFile(filepath.Join(root, artifactPath), bytes.NewReader(shipped)); err != nil {
				return nil, retry("could not prepare the documents; Helix will retry", err)
			}
			saved = append(saved, artifactPath)
			if a.sample == nil {
				a.sample = map[string]bool{}
			}
			a.sample[doc.ID] = true
		}
		out = append(out, ontologyagent.ExtractDocument{
			DocID: doc.ID, Set: doc.SetID, URI: "s3://" + r.bucket + "/" + doc.S3Key, Path: docPath, MediaType: media, Artifacts: saved,
		})
	}
	return out, nil
}

// shippedArtifact is the file a sample document's shipped extraction is
// staged as: no saved artifact's (a key, document.ArtifactKey, has no dot).
const shippedArtifact = "sample.shipped.json"

// documentAliases are the aliases of job's load that a document whose staged
// text is text writes (contract 4.23.0: an alias acts only on a document
// whose text writes its name): the load's resolves that chose an entity
// whose name the text's words hold (namewords.Text.Writes), every row of
// each, found by the keys of the text's words through the load's name index
// (store.ListFoundryLoadAliasesNamed), store.FoundryAliasKeysPerRead keys a
// read, each alias once (a type, name and entity). What it reads is bounded
// by the document, at most namewords.KeyWords keys a word, and not by how
// many names the ontology links. The first call of an attempt keys the
// load's aliases that have no key yet (store.FillFoundryLoadNameKeys) and
// asks whether the load holds any: with none, nothing more is read.
func (r *runner) documentAliases(ctx context.Context, job *model.FoundryGraphJob, a *attempt, text []byte) ([]*model.FoundryReviewDecision, error) {
	if !a.keyed {
		started := time.Now()
		filled, err := r.db.FillFoundryLoadNameKeys(ctx, job.LoadID)
		if err != nil {
			return nil, retry("could not read review decisions; Helix will retry", err)
		}
		if filled > 0 {
			log.From(ctx).Info("graph job: keyed the names of settled resolves", "job", job.ID, "load", job.LoadID, "count", filled,
				"seconds", time.Since(started).Seconds())
		}
		if a.hasAliases, err = r.db.FoundryLoadHasAliases(ctx, job.LoadID); err != nil {
			return nil, retry("could not read review decisions; Helix will retry", err)
		}
		a.keyed = true
	}
	if !a.hasAliases {
		return nil, nil
	}
	words := namewords.NewText(string(text))
	var out []*model.FoundryReviewDecision
	for keys := range slices.Chunk(words.Keys(), foundrystore.FoundryAliasKeysPerRead) {
		page, err := r.db.ListFoundryLoadAliasesNamed(ctx, job.LoadID, keys)
		if err != nil {
			return nil, retry("could not read review decisions; Helix will retry", err)
		}
		for _, d := range page {
			if words.Writes(*d.NormName) {
				out = append(out, d)
			}
		}
	}
	return out, nil
}

// sendSplit sends documents in one Extract, as send does, or, past what one
// takes (failure.TooLarge: more decisions of their documents than an Extract
// takes, their aliases included, or more bytes), in halves, in their order,
// each split again while it is too large: since contract 4.23.0 an Extract
// carries the aliases its documents write, so fewer documents carry fewer,
// and a load needs any number of Extracts but never one past the caps. The
// first goes as requestID and call, each later one numbered after them
// (requestID:2, call:2, ...). Each may spend what the earlier ones left of
// maxUSD, and every one goes, with nothing left to spend if need be, as one
// Extract of them all would have read every document. Each Extract's remove
// is its documents replace names, which the engine takes out and reads
// again in place. A document with saved
// work commits at $0 (exhausted says some Extract's budget ran out). A
// single document whose own decisions (its resolves, approvals and the
// aliases it writes) are past the caps is recorded failed, too_large, never
// retried (one replace names, a remap's read again, keeps what the load read
// of it, and its read again ends), and the rest go on: an ontology links any number of names, and
// one document that writes more than an Extract carries must not stop the
// load. One past the agent's message limit, or past it with what every
// Extract carries (the version, its value decisions), fails the job, as no
// smaller Extract sends less of that. sent says an Extract went: one that
// recorded every document too_large sent none, so the run's sweep is owed.
func (r *runner) sendSplit(ctx context.Context, job *model.FoundryGraphJob, def ontologyagent.Definition, binding graphproxy.Binding,
	target ontologyagent.HelixTarget, ontologyVersion model.LoadLabel, requestID, call string, documents []ontologyagent.ExtractDocument,
	replace map[string]bool, maxUSD float64, providers []string, a *attempt) (exhausted, sent bool, err error) {
	count, start := 0, a.spent
	var each func(batch []ontologyagent.ExtractDocument) error
	each = func(batch []ontologyagent.ExtractDocument) error {
		id, name := requestID, call
		if count > 0 {
			n := strconv.Itoa(count + 1)
			id, name = requestID+":"+n, call+":"+n
		}
		left := max(maxUSD-float64(a.spent-start)/1e6, 0)
		var remove []string
		for _, d := range batch {
			if replace[d.DocID] {
				remove = append(remove, d.DocID)
			}
		}
		ran, err := r.send(ctx, job, def, binding, target, ontologyVersion, id, name, batch, remove, left, providers, a)
		var f *failure
		switch {
		case err == nil:
			count++
			exhausted = exhausted || ran
			return nil
		case !errors.As(err, &f) || !f.TooLarge:
			return err
		case len(batch) > 1:
			if err := each(batch[:len(batch)/2]); err != nil {
				return err
			}
			return each(batch[len(batch)/2:])
		case len(batch) == 0 || f.Bytes:
			// The load's value decisions alone are past what an Extract takes,
			// or the request past the agent's message limit.
			return err
		}
		if _, shared := r.decisions(ctx, job, def.OntologyTOML, nil, a); shared != nil {
			return shared
		}
		doc := batch[0].DocID
		if replace[doc] {
			// The load holds what it read of it before: it keeps that, and
			// the read again it was owed ends, as no Extract takes it.
			log.From(ctx).Warn("graph job: a document to read again is too large for an Extract; the load keeps what it read",
				"job", job.ID, "document", doc, "err", f.Message)
			return r.endRemap(ctx, job, doc, a)
		}
		log.From(ctx).Warn("graph job: a document is too large for an Extract", "job", job.ID, "document", doc, "err", f.Message)
		err = r.db.RecordFoundryDocumentExtraction(ctx, job.ID, r.workerID, &model.FoundryDocumentExtraction{
			DocumentID: doc, Status: model.FoundryExtractionFailed,
			Error: &model.FoundryExtractionError{Code: model.FoundryExtractionTooLarge, Retryable: false},
		}, false)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not record a document; Helix will retry", err)
		}
		return nil
	}
	err = each(documents)
	return exhausted, count > 0, err
}

// everyDocument stages every document's saved model work (stage), as a load
// or an extract does: what replays costs nothing.
func everyDocument(string) bool { return true }

// saveArtifact stores a document's model output so a later run replays it.
// A failure costs only a later run's model calls, so it is logged, not fatal.
func (r *runner) saveArtifact(ctx context.Context, job *model.FoundryGraphJob, e json.RawMessage, sent map[string]bool, saved map[string]string) {
	artifact, err := ontologyagent.DecodeArtifact(e)
	if err != nil || !sent[artifact.DocID] {
		log.From(ctx).Warn("graph job: ignored an artifact", "job", job.ID, "err", err)
		return
	}
	key, ok := document.ArtifactKey(job.WorkspaceID, artifact.DocID, artifact.Key)
	if !ok {
		log.From(ctx).Warn("graph job: ignored an artifact with an unusable key", "job", job.ID, "document", artifact.DocID)
		return
	}
	if err := r.documents.PutArtifact(ctx, key, []byte(artifact.JSON)); err != nil {
		log.From(ctx).Warn("graph job: save artifact failed", "job", job.ID, "document", artifact.DocID, "err", err)
		return
	}
	saved[artifact.DocID] = key
}

// recordDocument stores how a document ended, with what it spent, which
// the attempt counts, and ends the read again a remap owed it
// (attempt.remaps), whatever its outcome. A document whose model call failed keeps the code
// model; when the failure is the workspace's own provider's that every
// document would meet (its key, account, models or endpoint), the load then
// stops as partial, worded as ai.DocumentFailure says, and the documents it
// didn't reach wait for the next load.
//
// What the run did with each release decision sent with the document
// (released) is recorded on the load's decisions with it. A document a resend
// job sent ends its request too (attempt.resends), and one the engine failed
// there is recorded nowhere but on its decisions: its row says what its
// commit put in the load, which a failure to send it again doesn't change,
// and resend ends its request once the run has. A decision a resend sent that the engine's event says
// nothing of is refused as unanswered, so its card never waits for a word
// that isn't coming.
func (r *runner) recordDocument(ctx context.Context, job *model.FoundryGraphJob, e json.RawMessage, sent map[string]bool,
	artifacts map[string]string, released map[string]sentRelease, resolved ai.Resolved, a *attempt) error {
	event, err := ontologyagent.DecodeDocumentEvent(e)
	if err != nil {
		return permanent("the ontology agent sent a document Helix can't read", err)
	}
	if !sent[event.DocID] {
		log.From(ctx).Warn("graph job: ignored a document it did not send", "job", job.ID, "document", event.DocID)
		return nil
	}
	if o := a.fills[event.DocID]; o != nil {
		return r.recordFill(ctx, job, event, o, resolved, a)
	}
	c, u := event.Counts, event.Usage
	if c.ReleaseRefused+c.ReleaseMissed > 0 {
		log.From(ctx).Warn("graph job: an approved claim wasn't written", "job", job.ID, "document", event.DocID,
			"refused", c.ReleaseRefused, "missed", c.ReleaseMissed)
	}
	// A release moved these from the reviews the commit counted. What they
	// became is counted below, by decision: c.Released counts reviews, and
	// several can hold one claim, which is written as one fact. An
	// already_ingested event counts nothing, whatever it released.
	moved := min(c.Released, c.Reviews)
	extraction := &model.FoundryDocumentExtraction{
		DocumentID: event.DocID, Status: model.FoundryExtractionExtracted,
		Counts: model.FoundryExtractionCounts{
			Attributes: int(c.Attributes), AttributeReviews: int(c.AttributeReviews), PropConflicts: int(c.PropConflicts),
			Created: int(c.Created), IdentifiersUnverified: int(c.IdentifiersUnverified), AttributesOverEntries: int(c.AttributesOverEntries),
			ResolvedUser: int(c.Resolved.User), ResolvedAdjudicated: int(c.Resolved.Adjudicated),
			ResolvedIdentifier: int(c.Resolved.Identifier), ResolvedName: int(c.Resolved.Name),
			ResolvedAlias: int(c.Resolved.Alias), ResolvedCreated: int(c.Resolved.Created), ResolvedCarried: int(c.Resolved.Carried),
			Sections: int(event.Sections), Entities: int(c.Entities), Mentions: int(c.Mentions), Facts: int(c.Facts),
			Reviews: int(c.Reviews - moved), Unresolved: int(c.Unresolved), Rejected: int(c.Rejected),
		},
		USDMicros: int64(u.USDMicros), InputTokens: int64(u.InputTokens), OutputTokens: int64(u.OutputTokens),
		Released: int(c.Released),
	}
	if key, ok := artifacts[event.DocID]; ok {
		extraction.ArtifactKey = &key
	}
	extraction.SettlesNames = a.replayed[event.DocID]
	if a.sample[event.DocID] {
		sampleDocuments.WithLabelValues(strconv.FormatBool(u.Replayed)).Inc()
	}
	// What became of each name decision is the document's, kept on its row;
	// the store also records a resolve's word on its own document on the
	// load's copy the load waits to settle (store.SettleFoundryReviews).
	refused := 0
	for _, n := range event.Names {
		nameOutcomes.WithLabelValues(string(n.Decision), string(n.Outcome.Kind), string(n.Outcome.Reason)).Inc()
		if n.Outcome.Kind == model.FoundryNameRefused {
			refused++
		}
		extraction.Names = append(extraction.Names, model.FoundryDocumentName{
			Decision: n.Decision, Type: n.Type, NormName: n.NormName, DecisionID: n.DecisionID, Outcome: n.Outcome.Kind, Reason: n.Outcome.Reason,
		})
	}
	if refused > 0 {
		log.From(ctx).Info("graph job: a document's names were not settled", "job", job.ID, "document", event.DocID,
			"refused", refused, "names", len(event.Names))
	}
	said := map[string]bool{}
	for _, release := range event.Releases {
		of, ok := released[release.DecisionID]
		if !ok || of.doc != event.DocID {
			log.From(ctx).Warn("graph job: the ontology agent said what became of a release Helix didn't send with the document", "job", job.ID,
				"document", event.DocID, "decision", release.DecisionID)
			continue
		}
		said[release.DecisionID] = true
		releases.WithLabelValues(string(release.Outcome.Kind), release.Outcome.Reason).Inc()
		// A decision written is one claim written: one fact, however many
		// reviews held it. One taken back moves that back as the store
		// records it, knowing whether the load had recorded it written.
		if !of.withdraw && release.Outcome.Kind == model.FoundryReleaseOutcomeWritten {
			extraction.Counts.Facts++
		}
		extraction.Releases = append(extraction.Releases, model.FoundryReleaseOutcome{
			DecisionID: release.DecisionID, StatementHash: of.hash, Withdraw: of.withdraw, Kind: release.Outcome.Kind, Reason: release.Outcome.Reason,
		})
	}
	owed := a.resends[event.DocID]
	if owed != nil && event.Outcome.Kind != ontologyagent.OutcomeFailed {
		for id, of := range released {
			if of.doc != event.DocID || said[id] {
				continue
			}
			log.From(ctx).Error("graph job: the ontology agent said nothing of a release sent with a document", "job", job.ID,
				"document", event.DocID, "decision", id)
			extraction.Releases = append(extraction.Releases, model.FoundryReleaseOutcome{
				DecisionID: id, StatementHash: of.hash, Withdraw: of.withdraw, Kind: model.FoundryReleaseOutcomeRefused, Reason: model.FoundryReleaseUnanswered,
			})
		}
	}
	if owed != nil && event.Outcome.Kind == ontologyagent.OutcomeFailed {
		log.From(ctx).Warn("graph job: the ontology agent failed a document sent again", "job", job.ID, "document", event.DocID,
			"code", event.Outcome.Code, "retryable", event.Outcome.Retryable)
		// Its row stays as the load wrote it. The engine took back its
		// withdraws before it read the document, and its event says what
		// became of each (contract 4.16.0); one it failed because the load
		// holds the document with other text refuses each of its releases
		// as document_changed (contract 4.17.0). Approvals it says nothing
		// of wait to be refused as document_failed. What a stopped run's
		// settling wrote of its names joins the row's (contract 4.22.0).
		err := r.db.RecordFoundryReleaseOutcomes(ctx, job.ID, r.workerID, event.DocID, extraction.Releases, extraction.Names)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not record a document sent again; Helix will retry", err)
		}
		a.resendFailed[event.DocID] = true
		a.progress.DocumentsDone++
		return r.update(ctx, job, model.FoundryGraphJobDocuments, a)
	}
	switch event.Outcome.Kind {
	case ontologyagent.OutcomeOutOfScope:
		extraction.Status = model.FoundryExtractionOutOfScope
	case ontologyagent.OutcomeDuplicate:
		of := event.Outcome.Of
		extraction.Status, extraction.DuplicateOf = model.FoundryExtractionDuplicate, &of
	case ontologyagent.OutcomeFailed:
		extraction.Status = model.FoundryExtractionFailed
		extraction.Error = &model.FoundryExtractionError{
			Code: model.FoundryExtractionErrorCode(event.Outcome.Code), Retryable: event.Outcome.Retryable,
			ModelFailure: string(event.Outcome.ModelFailure),
		}
	}
	keep := event.Outcome.Kind == ontologyagent.OutcomeAlreadyIngested
	err = r.db.RecordFoundryDocumentExtraction(ctx, job.ID, r.workerID, extraction, keep)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return retry("the job's lease was lost", err)
	}
	if err != nil {
		return retry("could not record a document; Helix will retry", err)
	}
	for _, o := range owed {
		err := r.db.EndFoundryLoadResend(ctx, job.ID, r.workerID, model.FoundryResendEnd{
			DocumentID: o.DocumentID, Reason: o.Reason, Requests: o.Requests,
		})
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not record a document sent again; Helix will retry", err)
		}
	}
	delete(a.resends, event.DocID)
	if err := r.endRemap(ctx, job, event.DocID, a); err != nil {
		return err
	}
	a.progress.DocumentsDone++
	a.spent += extraction.USDMicros
	if err := r.update(ctx, job, model.FoundryGraphJobDocuments, a); err != nil {
		return err
	}
	if f := event.Outcome.ModelFailure; f != "" {
		cause := fmt.Errorf("document %s: the model failed: %s", event.DocID, f)
		c, stop := ai.DocumentFailure(resolved, f)
		if stop {
			// Ends the load as partial, as a spent budget does: what is in stays.
			return &failure{Budget: true, Model: true, Message: c.Message, Err: cause}
		}
		c.Logged(ctx, cause)
	}
	return nil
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
// this input: retried within ontologyagent.InternalAttempts.
func callFailure(what string, err error, streamed bool) error {
	var f *failure
	if errors.As(err, &f) {
		return f
	}
	switch status.Code(err) {
	case codes.InvalidArgument:
		return permanent("the ontology agent refused the request to "+what, err)
	case codes.Unimplemented:
		return permanent("the ontology agent does not "+what+"; it must serve contract "+ontologyagent.ContractVersion, err)
	case codes.FailedPrecondition:
		return permanent("the ontology agent can't run these models, so it can't "+what, err)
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
		return &failure{Message: ontologyagent.InternalMessage(what), Internal: true, Err: err}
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

// writeFile writes body to path whole, making its directory.
func writeFile(path string, body io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, body); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
