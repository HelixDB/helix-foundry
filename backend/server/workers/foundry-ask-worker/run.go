package foundryaskworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/sourceaccess"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/internal/boost"
	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

// flushEvery is how often a running question's new events are stored.
const flushEvery = 500 * time.Millisecond

// store is what an attempt reads and records of Foundry's store.
type store interface {
	graphproxy.Store
	GetFoundryLoad(ctx context.Context, ontologyID, id string) (*model.FoundryLoad, error)
	GetOntologyVersion(ctx context.Context, ontologyID, id string) (*model.OntologyVersion, error)
	GetOntologyGeneration(ctx context.Context, ontologyID, id string) (*model.OntologyGeneration, error)
	ListConnectors(ctx context.Context, workspaceID string) ([]*model.Connector, error)
	ListFoundryDocumentSets(ctx context.Context, workspaceID string) ([]*model.FoundryDocumentSet, error)
	ListFoundryDocumentsByID(ctx context.Context, workspaceID string, ids []string) (map[string]*model.FoundryDocument, error)
	GetOntologyVersionScope(ctx context.Context, ontologyID, versionID string) ([]string, error)
	ListFoundryQuestionHistory(ctx context.Context, q *model.FoundryQuestion, limit int) ([]*model.FoundryQuestion, error)
	ListFoundryQuestionThreadScopes(ctx context.Context, q *model.FoundryQuestion, limit int) ([]model.ThreadScopeRow, error)
	AppendFoundryQuestionEvents(ctx context.Context, id, workerID string, events []json.RawMessage) error
	ReleaseFoundryQuestionReservation(ctx context.Context, id, workerID string) error
	// sourceaccess.TargetStore reads a grantee's effective targets: its
	// source grants and what its subgraph grants give; LimitStore its
	// ontology limit.
	sourceaccess.TargetStore
	sourceaccess.LimitStore
	ListFoundryCurrentLoadInputs(ctx context.Context, workspaceID string, ontologyIDs []string) (map[string]model.FoundryLoadInputs, error)
	ListFoundryLoadInputs(ctx context.Context, workspaceID string, loadIDs []string) (map[string]model.FoundryLoadInputs, error)
	FoundryLoadHoldings(ctx context.Context, workspaceID, loadID string) (access.Holdings, error)
	SetFoundryQuestionSeen(ctx context.Context, questionID string, seen *access.Inputs, items []access.ItemRef) error
	FoundryTeamsOf(ctx context.Context, workspaceID, userID string) ([]string, error)
	FoundrySlackBotScope(ctx context.Context, workspaceID, credentialID string) (model.SlackBotScope, error)
	SourceSharingFor(ctx context.Context, workspaceID string, reader *connector.Email) ([]model.FoundrySourceSharing, error)
	GetFoundryAnswerSettings(ctx context.Context, workspaceID string) (model.FoundryAnswerSettings, error)
	ReconcileFoundryLoadMarker(ctx context.Context, loadID, storedVersion string) (bool, error)
	FoundryLoadRemapLabel(ctx context.Context, loadID string) (string, error)
}

// agent is the sidecar; *engine.Client calls it.
type agent interface {
	Info(ctx context.Context) (*agentv1.GetInfoResponse, error)
	Ask(ctx context.Context, request []byte, key engine.ModelKey, onEvent func(json.RawMessage) error) (json.RawMessage, error)
	Probe(ctx context.Context, request []byte, key engine.ModelKey) (json.RawMessage, error)
}

// resolver is where a workspace's model calls go; *ai.Resolver resolves it.
type resolver interface {
	ResolveServed(ctx context.Context, workspaceID string, providers []string) (ai.Resolved, error)
}

// failure is why an attempt did not end with the agent's result, worded for
// the user. Permanent fails the question; anything else is retried, and an
// Uncounted one (the agent too busy) gives its attempt back when the agent
// hadn't begun (attempt.began): one that began is counted, as it may have
// spent.
// An Internal one (the agent's own error, gRPC INTERNAL) is retried within
// engine.InternalAttempts attempts.
type failure struct {
	Message   string
	Permanent bool
	Uncounted bool
	Internal  bool
	Err       error
}

func (f *failure) Error() string {
	if f.Err != nil {
		return f.Message + ": " + f.Err.Error()
	}
	return f.Message
}

func (f *failure) Unwrap() error { return f.Err }

func retry(message string, err error) error { return &failure{Message: message, Err: err} }

func permanent(message string, err error) error {
	return &failure{Message: message, Permanent: true, Err: err}
}

// attempt is what one attempt leaves: its outcome when the agent sent a
// result, and what it spent either way, as its result or else the agent's
// last spent event said.
type attempt struct {
	outcome model.FoundryQuestionOutcome
	// spend is its row of the ledger, which each spent event is reported to;
	// nil until it is admitted.
	spend *allowance.Spend
	// began says the agent sent an event or a result: the attempt's events
	// are stored, and it is counted however it ended. One that never began
	// spent nothing.
	began bool
	// mismatch means the agent's result said the graph holds the load under
	// another version than the request named (AskLoadMismatch).
	mismatch bool
}

// runner runs one attempt of a question.
type runner struct {
	db  store
	dbs ports.Databases
	// people tells a grantee's verified email, which what its sources share
	// with it is matched by, as the API does (Deps.People).
	people ports.People
	// boosts lift its database's rate limit for an attempt; nil never does.
	boosts ports.Boosts
	agent  agent
	// ai resolves, every attempt, the model and key the question runs on.
	ai resolver
	// meter admits each attempt as it is about to ask.
	meter *allowance.Meter
	// proxy is the pod's read-only proxy: each attempt registers its binding
	// on it for the attempt's life.
	proxy    *graphproxy.ReadProxy
	cfg      *config.Config
	workerID string
	// flushEvery is how often new events are stored (flushEvery).
	flushEvery time.Duration
}

// run runs an attempt of q. lost stops the attempt for good: a cancel or
// another worker took the question.
//  1. Check the agent speaks the vendored contract, waiting up to
//     config.AskReadyWait for a sidecar still starting; another contract fails
//     the question. Resolve the workspace's AI setting: the model and key the
//     question runs on, of a provider the agent calls. A model priced free
//     (ai.PriceFree) spends nothing, so the attempt gives back the cap the
//     claim reserved.
//  2. Read the load, which must still be ready or partial, its version's
//     Definition, the generation's goal and tables, and the thread's history;
//     take the question's focus as the entity it names, and where it reads
//     of a version with subgraphs (resolveScope): the scope it was sent, else
//     its thread's, resolved again at each attempt.
//  3. Bind the ontology's database and register the binding on the pod's
//     read-only proxy until run returns; with foundry.graph.load_rate_limit
//     set, lift the database's limit for the question first, without waiting
//     for the gateway's sync.
//  4. Once the workspace's AI allowance admits it, ask, the key in the
//     call's metadata, storing the events every flushEvery as they come, and
//     the rest once the call ends, before the question is settled. What it
//     has spent is reported to the ledger as the agent says it, so an attempt
//     that is cancelled or dies is charged that. The started event names the
//     model asked, which is logged.
//
// Its error is a *failure, or another error to retry on.
func (r *runner) run(ctx context.Context, q *model.FoundryQuestion, lost func()) (*attempt, error) {
	a := &attempt{}
	infoCtx, cancelInfo := context.WithTimeout(ctx, config.AskReadyWait)
	info, err := r.agent.Info(infoCtx)
	cancelInfo()
	if err != nil {
		return a, retry("the ontology agent is unavailable; Helix will retry", err)
	}
	if info.GetContractVersion() != engine.ContractVersion {
		return a, permanent(fmt.Sprintf("the ontology agent speaks contract %s, not %s", info.GetContractVersion(), engine.ContractVersion), nil)
	}
	resolved, err := r.ai.ResolveServed(ctx, q.WorkspaceID, info.GetProviders())
	if err != nil {
		c := ai.ResolveFailure(err).Logged(ctx, err)
		return a, &failure{Message: c.Message, Permanent: c.Permanent, Err: err}
	}
	if _, free := resolved.Settings.Models.Ask.Price.(ai.PriceFree); free {
		switch err := r.db.ReleaseFoundryQuestionReservation(ctx, q.ID, r.workerID); {
		case errors.Is(err, foundrystore.ErrNotFound):
			lost()
			return a, retry("the question's lease was lost", err)
		case err != nil:
			// The settle releases it too.
			log.From(ctx).Warn("foundry-ask-worker: release a free question's reservation failed", "question", q.ID, "err", err)
		}
	}
	held, err := r.granted(ctx, q)
	if err != nil {
		return a, err
	}
	request, err := r.request(ctx, q, held)
	if err != nil {
		return a, err
	}
	request.Models = resolved.Ask()
	// A deleted ontology is not asked.
	bind := func(ctx context.Context) (graphproxy.Binding, error) {
		return graphproxy.BindRead(ctx, r.db, r.dbs, q.WorkspaceID, q.OntologyID)
	}
	binding, err := bind(ctx)
	switch code := status.Code(err); {
	case err == nil:
	case code == codes.NotFound:
		return a, permanent(status.Convert(err).Message(), err)
	case code == codes.FailedPrecondition:
		return a, retry(status.Convert(err).Message(), err)
	default:
		return a, retry("the ontology's database can't be reached; Helix will retry", err)
	}
	release := func() {}
	if limit := r.cfg.Foundry.Graph.LoadRateLimit; limit.Enabled() {
		booster := boost.Booster{Boosts: r.boosts, WorkerID: r.workerID, Limit: limit}
		release, err = booster.Acquire(ctx, boost.Attempt{
			Holder: model.FoundryBoostQuestion, ID: q.ID, Number: q.Attempts, TenantID: binding.TenantID, Timeout: r.cfg.Foundry.Ask.AttemptTimeout(),
		})
		if errors.Is(err, foundrystore.ErrNotFound) {
			lost()
			return a, retry("the question's lease was lost", err)
		}
	}
	defer release() // after endCall: no read of the question outlives its boost
	// The question's token, and any of its reads in flight, end with callCtx.
	// An attempt outlives graphproxy.RecheckEvery, so its binding is checked
	// again: a database paused or deleted meanwhile takes no more of its reads.
	callCtx, endCall := context.WithCancel(ctx)
	defer endCall()
	token, err := r.proxy.Register(callCtx, binding, func(ctx context.Context) error {
		_, err := bind(ctx)
		return err
	})
	if err != nil {
		return a, retry("the database proxy could not take the question; Helix will retry", err)
	}
	request.Database = binding.TenantID
	request.Helix = engine.HelixTarget{
		URL: r.proxy.URL(), Token: token, MaxRequestBytes: graphproxy.MaxRequestBytes, TimeoutSecs: uint64(r.cfg.Foundry.Ask.HelixTimeoutSecs),
	}
	body, err := json.Marshal(request)
	if err != nil {
		return a, permanent("the question could not be sent to the agent", err)
	}
	work := model.AIWorkQuestion
	if q.Origin == model.FoundryQuestionOriginAutomation {
		work = model.AIWorkAgentQuestion
	}
	opened, err := r.meter.Open(ctx, allowance.Run{WorkspaceID: q.WorkspaceID, SubjectID: q.ID, Work: work,
		Payer: resolved.Source.Payer(), HoldMicros: q.MaxUSDMicros})
	if err != nil {
		return a, retry("could not read the workspace's AI allowance; Helix will retry", err)
	}
	switch opened := opened.(type) {
	case allowance.UsedUp:
		reader := allowance.ReaderMember
		if held.grants != nil {
			reader = allowance.ReaderRestricted
		}
		return a, permanent(opened.Words(reader), nil)
	case allowance.Held:
		return a, &failure{Message: allowance.HeldWords, Uncounted: true}
	case allowance.Admitted:
		a.spend = opened.Spend
	}
	defer func() { a.spend.Close(ctx, a.outcome.Spend.USDMicros) }()
	if err := r.ask(ctx, q, body, resolved, lost, a); err != nil {
		return a, err
	}
	if a.mismatch {
		if err := r.askMoved(ctx, q, held, request, resolved, lost, a); err != nil {
			return a, err
		}
	}
	// A grantee whose grants were taken away while it ran gets no answer, and
	// one who holds less of the load than it did gets none it could say more in.
	still, err := r.granted(ctx, q)
	if err == nil && !still.within(held) {
		err = errNoLongerGranted
	}
	if err != nil {
		a.outcome.Result = nil
		return a, err
	}
	return a, nil
}

// noLongerGranted fails a grantee's question its grants no longer cover.
const noLongerGranted = "your access to this ontology changed; ask again"

var errNoLongerGranted = permanent(noLongerGranted, nil)

// heldLoad is what the grantee that asked a question holds of its load.
type heldLoad struct {
	grants *access.Grants
	// part is what it holds, when it isn't all of the load.
	part *access.Part
	// visibility is what the agent is told it holds, all of it or that part: a
	// grantee reads nothing raw or historic, which holds what the load no
	// longer does.
	visibility engine.Visibility
	// inputs are what the load holds.
	inputs access.Inputs
	// subgraphs are, for one holding part of the load, the subgraphs of its
	// ontology its subgraph grants give (sourceaccess.HeldSubgraphs): what it
	// is told of, and may pick among.
	subgraphs access.SubgraphSet
}

// pickable says whether the asker may pick subgraph: any, holding all of
// the load (or asking as no grantee); holding part of it, one of the
// subgraphs its grants give now, as the API checked when the pick was sent.
func (h heldLoad) pickable(subgraph string) bool {
	return h.part == nil || h.subgraphs.Has(subgraph)
}

// within reports whether h, read after an answer, still holds all that the
// answer read, before.
func (h heldLoad) within(before heldLoad) bool {
	if before.grants == nil || before.part == nil {
		return h.part == nil
	}
	return h.part == nil || h.part.Holds(*before.part)
}

// granted is what the grants of the grantee that asked q (and of its teams,
// now) hold of its load, narrowed by what its sources share with it as the
// API narrows them (package sourceaccess), none for a question someone else
// asked, or the Slack bot asked while its scope is the workspace (the API's
// access.Reader): q's load must still be its ontology's current one, their
// limit must allow that ontology, and they must hold some of it, or the
// question fails (errNoLongerGranted).
func (r *runner) granted(ctx context.Context, q *model.FoundryQuestion) (heldLoad, error) {
	if q.Grantee == nil {
		return heldLoad{}, nil
	}
	if q.Grantee.Kind == access.PrincipalServiceCredential {
		scope, err := r.db.FoundrySlackBotScope(ctx, q.WorkspaceID, q.Grantee.ID)
		if err != nil && !errors.Is(err, foundrystore.ErrNotFound) {
			return heldLoad{}, retry("could not read your access; Helix will retry", err)
		}
		if _, whole := scope.(model.SlackBotWorkspace); whole {
			return heldLoad{}, nil
		}
	}
	g := access.Grantee{WorkspaceID: q.WorkspaceID, Principal: *q.Grantee}
	if q.Grantee.Kind == access.PrincipalUser {
		teams, err := r.db.FoundryTeamsOf(ctx, q.WorkspaceID, q.Grantee.ID)
		if err != nil {
			return heldLoad{}, retry("could not read your access; Helix will retry", err)
		}
		g.Teams = teams
	}
	reads := sourceaccess.New(r.db, r.people, time.Now())
	grants, err := reads.Grants(ctx, g)
	if err != nil {
		return heldLoad{}, retry("could not read your access; Helix will retry", err)
	}
	loads, err := r.db.ListFoundryCurrentLoadInputs(ctx, q.WorkspaceID, []string{q.OntologyID})
	if err != nil {
		return heldLoad{}, retry("could not read your access; Helix will retry", err)
	}
	load, ok := loads[q.OntologyID]
	if !ok || load.LoadID != q.LoadID || !grants.ReadsOntology(q.OntologyID) || !grants.Reaches(load.Inputs) {
		return heldLoad{}, errNoLongerGranted
	}
	holdings, err := r.db.FoundryLoadHoldings(ctx, q.WorkspaceID, q.LoadID)
	if err != nil {
		return heldLoad{}, retry("could not read your access; Helix will retry", err)
	}
	part := grants.Part(holdings)
	out := heldLoad{grants: &grants, visibility: engine.VisibilityOf(part), inputs: load.Inputs}
	if grants.Covers(load.Inputs) {
		out.visibility.Documents = engine.VisibleDocuments{All: true}
		return out, nil
	}
	out.part = &part
	// The read the grants came from: Reads keeps it for the call.
	_, states, err := reads.Targets(ctx, g.WorkspaceID, g.Principals())
	if err != nil {
		return heldLoad{}, retry("could not read your access; Helix will retry", err)
	}
	out.subgraphs = sourceaccess.HeldSubgraphs(q.OntologyID, states)
	return out, nil
}

// request builds the question's AskRequest, all but its Helix target. A
// grantee's question is asked without the goal its ontology was drafted from,
// and with only what it holds of the catalog; of a load it holds only some of,
// with what it holds.
func (r *runner) request(ctx context.Context, q *model.FoundryQuestion, held heldLoad) (*engine.AskRequest, error) {
	grants := held.grants
	load, err := r.db.GetFoundryLoad(ctx, q.OntologyID, q.LoadID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound) || err == nil && load.Status == model.FoundryLoadDeleted:
		return nil, permanent("the load was deleted", err)
	case err != nil:
		return nil, retry("could not read the load; Helix will retry", err)
	case !load.Status.Servable():
		return nil, permanent("the load is being deleted; ask another load", nil)
	}
	version, err := r.db.GetOntologyVersion(ctx, q.OntologyID, q.VersionID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, permanent("the load's version is gone", err)
	}
	if err != nil {
		return nil, retry("could not read the version; Helix will retry", err)
	}
	var def engine.Definition
	if err := json.Unmarshal(version.Definition, &def); err != nil || version.Format != model.OntologyFormatAgentBundle {
		return nil, permanent("the load's version is not an ontology agent draft", err)
	}
	cfg := r.cfg.Foundry.Ask
	req := &engine.AskRequest{
		RequestID: q.ID, Load: load.ID, OntologyVersion: load.OntologyVersion(),
		OntologyTOML: def.OntologyTOML, MappingsTOML: def.MappingsTOML, DraftJSON: rawText(def.Draft, "{}"),
		QuestionsJSON: rawText(def.Questions, "[]"), Catalog: []engine.CatalogEntry{}, Question: q.Question,
		History: []engine.AskTurn{}, AskedAt: q.CreatedAt.UTC().Format(time.RFC3339),
		// The cap is the question's own, reserved by it: config may have moved since it was asked.
		Limits: engine.AskLimits{
			MaxUSD: float64(q.MaxUSDMicros) / 1e6, MaxSteps: uint32(cfg.MaxSteps), MaxWallSecs: uint64(cfg.MaxWallSecs),
			MaxReads: uint32(cfg.MaxReads),
			Read:     engine.AskReadLimits{WallMS: uint64(cfg.ReadWallMS), ScanEntities: uint64(cfg.ReadScanEntities)},
		},
	}
	if q.ValidAt != nil {
		// A day, from its midnight where the question was asked (UTC), never
		// after the day it was asked, as AskFoundryQuestion checked: by the API's
		// clock, which may run ahead of the database's created_at at midnight,
		// so it is asked no earlier than that day.
		req.ValidAt = q.ValidAt.UTC().Format(time.DateOnly)
		if q.ValidAt.After(q.CreatedAt) {
			req.AskedAt = q.ValidAt.UTC().Format(time.RFC3339)
		}
	}
	// The workspace's answer style as it is now, at each attempt: a change
	// reaches every question's next attempt, and the question keeps none.
	settings, err := r.db.GetFoundryAnswerSettings(ctx, q.WorkspaceID)
	if err != nil {
		return nil, retry("could not read the workspace's answer settings; Helix will retry", err)
	}
	req.Style = engine.StyleOf(settings.Style)
	if len(q.Focus) > 0 {
		// AskFoundryQuestion stored it as the lookup ParseFocus read.
		focus, err := engine.ParseFocus(string(q.Focus))
		if err != nil {
			return nil, permanent("the question's focus is not an entity", err)
		}
		req.Focus = &focus
	}
	var tables []model.OntologyGenerationTable
	var files []model.OntologyGenerationDocument
	if version.GenerationID != nil {
		gen, err := r.db.GetOntologyGeneration(ctx, q.OntologyID, *version.GenerationID)
		switch {
		case errors.Is(err, foundrystore.ErrNotFound):
			// A version outlives its generation's row only by hand; the agent asks without the goal and the tables' names.
		case err != nil:
			return nil, retry("could not read the version's generation; Helix will retry", err)
		default:
			if gen.Goal != nil && grants == nil {
				req.Goal = *gen.Goal
			}
			tables, files = gen.Input.Tables, gen.Input.Documents
		}
	}
	scope, err := r.db.GetOntologyVersionScope(ctx, q.OntologyID, version.ID)
	if err != nil {
		return nil, retry("could not read the version's document sets; Helix will retry", err)
	}
	if req.Catalog, err = r.catalog(ctx, q.WorkspaceID, tables, files, scope, held); err != nil {
		return nil, err
	}
	if grants != nil {
		req.Visibility = &held.visibility
	}
	history, err := r.db.ListFoundryQuestionHistory(ctx, q, engine.MaxAskHistory)
	if err != nil {
		return nil, retry("could not read the thread; Helix will retry", err)
	}
	// Where it reads, of a version with subgraphs: only a question sent no
	// scope, of a version it may route in, reads its thread's.
	split := make([]string, len(version.Subgraphs))
	for i, s := range version.Subgraphs {
		split[i] = s.Name
	}
	// One holding part of the load whose subgraph grants give none of them
	// is told of no subgraph (the API's granteeVersionSubgraphs: a subgraph's name
	// and description may be of what is withheld), so it asks the version
	// whole, as the API reads it for it: then no route, scope record, event
	// or prompt of the engine names one, nor the answer that reads them.
	if held.part != nil && len(split) > 0 && !slices.ContainsFunc(split, held.subgraphs.Has) {
		if req.OntologyTOML, err = engine.WithoutSubgraphs(req.OntologyTOML); err != nil {
			return nil, permanent("the load's version doesn't read", err)
		}
		split = nil
	}
	// Told of some, it is told of no other: the engine names only those, and
	// reads the version whole where what it holds (core's tables, through
	// grants of their sources) would show another.
	if held.part != nil && len(split) > 0 {
		for _, name := range split {
			if held.subgraphs.Has(name) {
				req.Visibility.Subgraphs = append(req.Visibility.Subgraphs, name)
			}
		}
	}
	flagOn := r.cfg.Foundry.Ontology.SplitSubgraphs
	var thread []model.ThreadScopeRow
	if len(split) > 0 && flagOn && q.Scope == nil {
		if thread, err = r.db.ListFoundryQuestionThreadScopes(ctx, q, engine.MaxAskHistory); err != nil {
			return nil, retry("could not read the thread; Helix will retry", err)
		}
	}
	// What the turns it's told of read, and the channels their documents were
	// of: its answer can repeat them.
	var told access.Inputs
	var toldItems []access.ItemRef
	if grants != nil && len(history)+len(thread) > 0 {
		// A grantee is told only what it said of loads its grants cover now, or
		// of the part of one they still hold, and its thread's scope is only
		// theirs.
		loadIDs := make([]string, 0, len(history)+len(thread))
		for _, h := range history {
			loadIDs = append(loadIDs, h.LoadID)
		}
		for _, row := range thread {
			loadIDs = append(loadIDs, row.LoadID)
		}
		slices.Sort(loadIDs)
		loads, err := r.db.ListFoundryLoadInputs(ctx, q.WorkspaceID, slices.Compact(loadIDs))
		if err != nil {
			return nil, retry("could not read the thread; Helix will retry", err)
		}
		// keeps is what a turn of loadID read, and whether the grantee may be
		// told of it, as the API keeps a grantee's questions
		// (readableQuestions).
		keeps := func(loadID string, seen *access.Inputs, items []access.ItemRef) (access.Inputs, bool) {
			l, ok := loads[loadID]
			if seen == nil {
				return l.Inputs, ok && grants.Covers(l.Inputs)
			}
			return *seen, ok && grants.Keeps(*seen, items)
		}
		history = slices.DeleteFunc(history, func(h *model.FoundryQuestion) bool {
			read, kept := keeps(h.LoadID, h.Seen, h.SeenItems)
			if kept {
				told, toldItems = told.Union(read), append(toldItems, h.SeenItems...)
			}
			return !kept
		})
		thread = slices.DeleteFunc(thread, func(row model.ThreadScopeRow) bool {
			_, kept := keeps(row.LoadID, row.Seen, row.SeenItems)
			return !kept
		})
	}
	req.Scope = resolveScope(split, flagOn, held.pickable, q.Scope, thread)
	switch {
	case held.part != nil:
		// What it reads of the load is what its answer can say; the answer reads
		// only while its grants hold that, with what an earlier attempt's events
		// show, all of the load if it ran whole.
		seen, items := held.part.Inputs().Union(told), slices.Concat(held.part.Items, toldItems)
		if q.Attempts > 1 {
			earlier := held.inputs
			if q.Seen != nil {
				earlier = *q.Seen
			}
			seen, items = seen.Union(earlier), append(items, q.SeenItems...)
		}
		if err := r.db.SetFoundryQuestionSeen(ctx, q.ID, &seen, access.SortItems(items)); err != nil {
			return nil, retry("could not record your access; Helix will retry", err)
		}
	case grants != nil && slices.ContainsFunc(history, func(h *model.FoundryQuestion) bool { return h.LoadID != q.LoadID }):
		// All of this load, and a turn of another that may hold what this one doesn't.
		seen := held.inputs.Union(told)
		if err := r.db.SetFoundryQuestionSeen(ctx, q.ID, &seen, access.SortItems(toldItems)); err != nil {
			return nil, retry("could not record your access; Helix will retry", err)
		}
	case q.Seen != nil:
		// It holds all of the load now: the answer reads only while it does.
		if err := r.db.SetFoundryQuestionSeen(ctx, q.ID, nil, nil); err != nil {
			return nil, retry("could not record your access; Helix will retry", err)
		}
	}
	for _, h := range history {
		req.History = append(req.History, engine.AskTurn{Question: h.Question, Answer: engine.AnswerText(h.Result)})
	}
	return req, nil
}

// catalog names the generation's tables and table files, and the document
// sets of the load's version's scope, as the agent knows them, by what the
// user calls them: a table file by its document id and "Set / file", a
// document set by its id, as the generator gave them. A connector, file or
// set deleted since is named by its id.
func (r *runner) catalog(ctx context.Context, workspaceID string, tables []model.OntologyGenerationTable, files []model.OntologyGenerationDocument,
	scope []string, held heldLoad) ([]engine.CatalogEntry, error) {
	grants := held.grants
	connectors, err := r.db.ListConnectors(ctx, workspaceID)
	if err != nil {
		return nil, retry("could not read the workspace's connectors; Helix will retry", err)
	}
	names := make(map[string]string, len(connectors))
	for _, c := range connectors {
		names[c.ID] = c.Name
	}
	out := make([]engine.CatalogEntry, 0, len(tables)+len(files)+len(scope))
	for _, t := range tables {
		if held.part != nil && !grants.ReadsTable(access.TableRef{ConnectorID: t.ConnectorID, Table: t.Table}) {
			continue
		}
		name, ok := names[t.ConnectorID]
		if !ok {
			name = t.ConnectorID
		}
		out = append(out, engine.CatalogEntry{
			ID: engine.TableSourceID(t.ConnectorID, t.Table), Kind: engine.CatalogTable, Name: engine.TableDisplayName(name, t.Table),
		})
	}
	if len(files)+len(scope) == 0 {
		return out, nil
	}
	sets, err := r.db.ListFoundryDocumentSets(ctx, workspaceID)
	if err != nil {
		return nil, retry("could not read the workspace's document sets; Helix will retry", err)
	}
	setNames := make(map[string]string, len(sets))
	for _, s := range sets {
		ref := access.SetRef{SetID: s.ID}
		if s.Owner != nil {
			ref.ConnectorID = s.Owner.ConnectorID
		}
		// A grantee's catalog names only the sets it holds any of; of a load it
		// holds all of, its tables and files are all covered.
		if grants == nil || grants.ReachesSet(ref) {
			setNames[s.ID] = s.DisplayName()
		}
	}
	if len(files) > 0 {
		ids := make([]string, len(files))
		for i, f := range files {
			ids[i] = f.ID
		}
		docs, err := r.db.ListFoundryDocumentsByID(ctx, workspaceID, ids)
		if err != nil {
			return nil, retry("could not read the version's files; Helix will retry", err)
		}
		for _, f := range files {
			if held.part != nil && !slices.Contains(held.part.Files, f.ID) {
				continue
			}
			name := f.ID
			if d, ok := docs[f.ID]; ok {
				set, ok := setNames[d.SetID]
				if !ok {
					set = d.SetID
				}
				name = engine.TableDisplayName(set, d.Name)
			}
			out = append(out, engine.CatalogEntry{ID: f.ID, Kind: engine.CatalogTable, Name: name})
		}
	}
	for _, id := range scope {
		name, ok := setNames[id]
		if !ok && grants != nil {
			continue
		}
		if !ok {
			name = id
		}
		out = append(out, engine.CatalogEntry{ID: id, Kind: engine.CatalogDocumentSet, Name: name})
	}
	return out, nil
}

// ask calls the agent on resolved's key and records what it sends: the
// events, stored every flushEvery and, once the call ends, the rest, before
// the result settles the question; what it has spent, as the agent says it;
// then the result as a's outcome, a failed model call worded as resolved's
// provider's copy (ai.AskFailure). Its spend adds to what a's outcome holds of
// a call before it.
func (r *runner) ask(ctx context.Context, q *model.FoundryQuestion, request []byte, resolved ai.Resolved, lost func(), a *attempt) error {
	before := a.outcome.Spend
	spent := func(u engine.Usage) model.FoundryGraphJobSpend {
		return model.FoundryGraphJobSpend{
			USDMicros:    before.USDMicros + int64(math.Round(u.USD*1e6)),
			InputTokens:  before.InputTokens + int64(u.Input+u.CacheRead+u.CacheWrite),
			OutputTokens: before.OutputTokens + int64(u.Output),
		}
	}
	events := &eventBuffer{}
	flushing := make(chan struct{})
	flushCtx, stopFlushing := context.WithCancel(ctx)
	go func() {
		defer close(flushing)
		ticker := time.NewTicker(r.flushEvery)
		defer ticker.Stop()
		for {
			select {
			case <-flushCtx.Done():
				return
			case <-ticker.C:
				if err := r.flush(flushCtx, q, events); errors.Is(err, foundrystore.ErrNotFound) {
					lost()
					return
				}
			}
		}
	}()
	raw, callErr := r.agent.Ask(ctx, request, resolved.Key, func(e json.RawMessage) error {
		event, err := engine.DecodeAskEvent(e)
		if err != nil {
			return err
		}
		a.began = true
		switch event := event.(type) {
		case engine.AskStartedEvent:
			log.From(ctx).Info("foundry-ask-worker: asking", "question", q.ID, "attempt", q.Attempts,
				"model", event.Model.Name, "provider", event.Model.Provider)
		case engine.AskSpentEvent:
			// Helix's books, not a step of the question's.
			a.outcome.Spend = spent(event.Usage)
			a.spend.Record(ctx, a.outcome.Spend.USDMicros)
			return nil
		}
		events.add(e)
		return nil
	})
	stopFlushing()
	<-flushing
	flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	if err := r.flush(flushCtx, q, events); errors.Is(err, foundrystore.ErrNotFound) {
		lost()
		return retry("the question's lease was lost", err)
	} else if err != nil {
		return retry("the question's steps could not be stored; Helix will retry", err)
	}
	if callErr != nil {
		return askFailure(ctx, callErr)
	}
	result, err := engine.DecodeAskResult(raw)
	if err != nil {
		return retry("the agent's answer could not be read; Helix will retry", err)
	}
	if result.ScopeErr != nil {
		// The result is stored as the agent sent it; the website reads its
		// scope without trust and shows no route for one it can't read.
		log.From(ctx).Warn("foundry-ask-worker: the agent's scope could not be read", "question", q.ID, "err", result.ScopeErr)
	}
	a.began = true
	a.outcome = model.FoundryQuestionOutcome{Result: raw, Spend: spent(result.Usage)}
	switch result.Status {
	case engine.AskAnswered:
		a.outcome.Status = model.FoundryQuestionAnswered
	case engine.AskCannotAnswer:
		a.outcome.Status = model.FoundryQuestionCannotAnswer
	case engine.AskBudgetExhausted:
		_, free := resolved.Settings.Models.Ask.Price.(ai.PriceFree)
		a.outcome.Status, a.outcome.Error = model.FoundryQuestionFailed, budgetMessage(result.Limit, q.MaxUSDMicros, r.cfg.Foundry.Ask, free)
	default:
		a.outcome.Status, a.outcome.Error = model.FoundryQuestionFailed, failureMessage(ctx, resolved, result.Failure)
		a.mismatch = result.Failure == engine.AskLoadMismatch
	}
	return nil
}

// budgetMessage words, for the user, the cap that ended a budget_exhausted
// question: its spend (maxUSDMicros, the question's own), its steps or its
// wall time (cfg's, as the request sent them), or the model's context
// window. A result that names none (AskLimitUnnamed) lists every cap. Wall
// time may be the model's or the database's latency rather than the
// question's size, so it says so.
func budgetMessage(limit engine.AskLimit, maxUSDMicros int64, cfg config.AskConfig, free bool) string {
	const narrower = " before an answer; ask something narrower"
	switch limit {
	case engine.AskLimitSpend:
		return fmt.Sprintf("the question reached its spending limit of $%.2f", float64(maxUSDMicros)/1e6) + narrower
	case engine.AskLimitSteps:
		return fmt.Sprintf("the question used its %d steps", cfg.MaxSteps) + narrower
	case engine.AskLimitWallTime:
		return fmt.Sprintf("the question ran past its %d-second limit before an answer; "+
			"the model or the database may have been slow, so ask again or ask something narrower", cfg.MaxWallSecs)
	case engine.AskLimitContext:
		return "the question grew too long for the model's context window" + narrower
	default:
		// A result from before the engine named its cap: the caps that apply, a
		// dollar cap only on a priced model.
		if free {
			return fmt.Sprintf("the question reached its limit of %d steps or %d seconds, or the model's context window,", cfg.MaxSteps, cfg.MaxWallSecs) + narrower
		}
		return fmt.Sprintf("the question reached its limit of $%.2f, %d steps or %d seconds",
			float64(maxUSDMicros)/1e6, cfg.MaxSteps, cfg.MaxWallSecs) + narrower
	}
}

// askMoved asks q once more after the agent found its load under another
// version than the request named. The agent's result names no version, so
// what the store can put right from is the load's own row, read again:
//   - its label is no longer the one the request was built with: a fold or a
//     remap moved the load, and recorded it, after the request was built;
//   - its row and marker disagree (a foundry_load_moves row): a reload's fold
//     moved the marker to the version the row names, and its job stopped
//     before it dropped the move (DropFoundryLoadMove);
//   - else a subgraph remap of the load from the version its row names
//     (FoundryLoadRemapLabel; none while a fill from that version could be
//     the marker's move instead) moved the marker before its job recorded it
//     (RecordFoundryReloadRemap), its marker_moved lost or not handled yet.
//
// In the last two ReconcileFoundryLoadMarker puts the row right only when it
// records such a move. Then q is asked again by the label the load's row now
// names, in the same attempt, within what is left of its cap. Anything else
// leaves the mismatch's failure as it is, as does a second mismatch.
func (r *runner) askMoved(ctx context.Context, q *model.FoundryQuestion, held heldLoad, asked *engine.AskRequest,
	resolved ai.Resolved, lost func(), a *attempt) error {
	load, err := r.db.GetFoundryLoad(ctx, q.OntologyID, q.LoadID)
	if err != nil {
		return retry("could not read the load; Helix will retry", err)
	}
	if load.OntologyVersion() == asked.OntologyVersion {
		stored := load.VersionLabel()
		if load.MarkerVersion == load.Version {
			if stored, err = r.db.FoundryLoadRemapLabel(ctx, load.ID); err != nil {
				return retry("could not read the load's reloads; Helix will retry", err)
			}
			if stored == "" {
				return nil
			}
		}
		switch reconciled, err := r.db.ReconcileFoundryLoadMarker(ctx, load.ID, stored); {
		case err != nil:
			return retry("could not read the load's version; Helix will retry", err)
		case !reconciled:
			return nil
		}
	}
	log.From(ctx).Info("foundry-ask-worker: the load moved to another version; asking again", "question", q.ID, "load", load.ID,
		"asked", asked.OntologyVersion)
	request, err := r.request(ctx, q, held)
	if err != nil {
		return err
	}
	first := a.outcome.Spend
	request.Models, request.Database, request.Helix = asked.Models, asked.Database, asked.Helix
	request.Limits.MaxUSD = max(0, asked.Limits.MaxUSD-float64(first.USDMicros)/1e6)
	body, err := json.Marshal(request)
	if err != nil {
		return permanent("the question could not be sent to the agent", err)
	}
	a.outcome, a.mismatch = model.FoundryQuestionOutcome{Spend: first}, false
	return r.ask(ctx, q, body, resolved, lost, a)
}

// failureMessage words, for the user, why a question failed: a model call's
// failure as its provider's copy says, the rest as failureMessages do.
func failureMessage(ctx context.Context, resolved ai.Resolved, f engine.AskFailure) string {
	if m, ok := f.ModelFailure(); ok {
		return ai.AskFailure(resolved, m).Logged(ctx, fmt.Errorf("the question's model failed: %s", m)).Message
	}
	return failureMessages[f]
}

// failureMessages word, for the user, each reason a question fails for that
// is not a model call's.
var failureMessages = map[engine.AskFailure]string{
	engine.AskNoAnswer:     "the agent stopped without an answer; ask again",
	engine.AskLoadUnknown:  "the load is no longer in the database; ask another load",
	engine.AskLoadMismatch: "the database holds this load from another version; ask another load",
	engine.AskStoreFailed:  "the graph could not be read; ask again",
}

// askFailure words a failed Ask call. A request the agent can't take, or an
// agent that can't answer questions, won't change on a retry; an agent too
// busy to start did nothing (Uncounted, while it sent no event); an attempt
// past its time stopped for good.
// INTERNAL is the agent's own bug on this input: retried within
// engine.InternalAttempts, worded as any stopped attempt is.
func askFailure(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return permanent("the question ran past its time limit", err)
	}
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition, codes.Unimplemented:
		return permanent("the ontology agent can't answer this question: "+status.Convert(err).Message(), err)
	case codes.ResourceExhausted:
		return &failure{Message: "the ontology agent is busy; Helix will retry", Uncounted: true, Err: err}
	case codes.Internal:
		return &failure{Message: "the question stopped before an answer; Helix will retry", Internal: true, Err: err}
	}
	return retry("the question stopped before an answer; Helix will retry", err)
}

// eventBuffer holds the events not yet stored.
type eventBuffer struct {
	mu      sync.Mutex
	pending []json.RawMessage
}

func (b *eventBuffer) add(e json.RawMessage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = append(b.pending, e)
}

// take removes the pending events; giveBack returns ones that failed to
// store, ahead of any added since.
func (b *eventBuffer) take() []json.RawMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.pending
	b.pending = nil
	return out
}

func (b *eventBuffer) giveBack(events []json.RawMessage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = append(events, b.pending...)
}

// flush stores the pending events in order. ErrNotFound means the question's
// lease was lost; on any other failure they are kept for the next flush.
func (r *runner) flush(ctx context.Context, q *model.FoundryQuestion, events *eventBuffer) error {
	pending := events.take()
	if len(pending) == 0 {
		return nil
	}
	err := r.db.AppendFoundryQuestionEvents(ctx, q.ID, r.workerID, pending)
	if err != nil && !errors.Is(err, foundrystore.ErrNotFound) {
		events.giveBack(pending)
		log.From(ctx).Warn("storing question events failed; they are kept for the next flush", "question", q.ID, "err", err)
	}
	return err
}

// rawText is raw as JSON text, or empty when raw is.
func rawText(raw json.RawMessage, empty string) string {
	if len(raw) == 0 {
		return empty
	}
	return string(raw)
}
