package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/ontology/drafting"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

const (
	// defaultWorkflow is the brief's workflow when the generation has no goal.
	defaultWorkflow = "Model the business entities, links and rules in this data."
	// agentReadyWait is how long a generation waits for a sidecar that is
	// still starting, as after a rollout, before it counts as a failed attempt.
	agentReadyWait = 30 * time.Second
	// TurnTail is how long the turn's call may outlast the agent's wall-time
	// cap, for the agent to finish its last step and send its draft.
	TurnTail = 2 * time.Minute
	// MaxDefinitionBytes bounds a stored draft below gRPC's 4 MiB default,
	// which the backend's and WFE's clients keep, with room for the response.
	MaxDefinitionBytes = 3 << 20
	// maxStateBytes bounds the session state a generation waiting for
	// answers keeps: the agent bounds it at about 1 MB.
	maxStateBytes = 4 << 20
	// maxNamedSources is how many new sources a start's brief names
	// (NewSourcesBrief); it says how many more there are.
	maxNamedSources = 20
	// MaxSetDocuments is how many of a document set's newest uploaded
	// documents that read as text (Markdown, MDX, plain text, and PDFs whose
	// text was read) a generation shows the agent: enough to see what the set
	// holds, which its routes then extract from every document.
	MaxSetDocuments = 5
)

type store interface {
	WorkspaceDeleting(ctx context.Context, id string) (bool, error)
	// GetOntologyVersion and GetOntologyGeneration find what the
	// ontology's current version was drafted from, so a start names the
	// sources new since (NewSources).
	GetOntologyVersion(ctx context.Context, ontologyID, id string) (*model.OntologyVersion, error)
	GetOntologyGeneration(ctx context.Context, ontologyID, id string) (*model.OntologyGeneration, error)
	// GetFoundryEnrichmentConsent is the workspace's People enrichment
	// setting; foundrystore.ErrNotFound means never set, which is off.
	GetFoundryEnrichmentConsent(ctx context.Context, workspaceID string) (*model.FoundryEnrichmentConsent, error)
	TableStore
	DocumentSetStore
	DocumentTableStore
}

// DocumentSetStore is what staging a generation's document sets reads.
type DocumentSetStore interface {
	GetFoundryDocumentSet(ctx context.Context, workspaceID, id string) (*model.FoundryDocumentSet, error)
	ListUploadedFoundryDocuments(ctx context.Context, workspaceID, setID string, limit int) ([]*model.FoundryDocument, error)
}

// TableStore is what resolving a generation's tables to snapshots reads.
type TableStore interface {
	ListConnectors(ctx context.Context, workspaceID string) ([]*model.Connector, error)
	ListConnectorTables(ctx context.Context, workspaceID, connectorID string) ([]*model.ConnectorTable, error)
}

// agent is the sidecar; *Client calls it.
type agent interface {
	Info(ctx context.Context) (*agentv1.GetInfoResponse, error)
	Turn(ctx context.Context, request []byte, key ModelKey, onEvent func(json.RawMessage)) (json.RawMessage, error)
	Plan(ctx context.Context, request []byte, key ModelKey) (json.RawMessage, error)
}

// Draft is what one attempt drafts on: the turn's models and their key, as
// the workspace's AI setting resolved, and how a failure of them reads.
type Draft struct {
	Models TurnModels
	Key    ModelKey
	// Payer is whose key Key is.
	Payer model.AIPayer
	// Rates are what the agent charges Models.Draft's tokens at.
	Rates Rates
	// Failure is the attempt's *drafting.Failure for a turn whose model
	// calls failed with f.
	Failure func(ctx context.Context, f ModelFailure) error
	// CallFailure words a model call the agent warned failed, for the
	// progress a person reads while the attempt goes on ("" says nothing).
	CallFailure func(FailedCall) string
}

// Rates are a model's price in nano-USD per token, uncached; both 0 for one
// that is free.
type Rates struct{ Input, Output uint64 }

// drafter resolves what each attempt drafts on; *ai.Resolver is one.
type drafter interface {
	// Draft is the workspace's provider for one attempt on a sidecar that
	// calls providers (GetInfo's), or the *drafting.Failure of a setting
	// that can't run there.
	Draft(ctx context.Context, workspaceID string, providers []string) (Draft, error)
}

// Spend is an attempt's row of the ledger of AI work, by its running total in
// micro-USD.
type Spend interface {
	Record(ctx context.Context, usdMicros int64)
	// Close ends the row, written even when ctx has ended.
	Close(ctx context.Context, usdMicros int64)
	// UsedUp reports whether another attempt would be refused for what the
	// workspace has spent, what was Recorded here included.
	UsedUp(ctx context.Context) bool
}

// DocumentStore reads an uploaded document's original, or the text its read
// stored (document.Store); a missing one is document.ErrMissing.
type DocumentStore interface {
	Open(ctx context.Context, key string) (io.ReadCloser, error)
}

// Generator drafts a generation's ontology with the agent, a turn per
// attempt, for the foundry-ontology-worker, which runs up to
// foundry.ontology.concurrency drafts at once.
type Generator struct {
	DB        store
	Snapshots snapshot.Store
	// Documents holds the originals of the generation's documents.
	Documents DocumentStore
	Agent     agent
	// AI resolves, every attempt, the models and key the turn runs on.
	AI drafter
	// Pay opens what an attempt of gen is about to spend on payer's key, just
	// before its model is called. An attempt it refuses, with a
	// *drafting.Failure, calls none.
	Pay func(ctx context.Context, gen *model.OntologyGeneration, payer model.AIPayer) (Spend, error)
	// WorkDir is the agent's files root. Snapshots are decompressed into
	// WorkDir/GenerationCache, one file per snapshot key.
	WorkDir string
	Limits  Limits
	// MaxWorkBytes caps the snapshots unpacked into WorkDir for one attempt.
	MaxWorkBytes int64
	// CacheKeepBytes is what the cache keeps of snapshots no attempt uses
	// (SnapshotCache.KeepBytes).
	CacheKeepBytes int64
	// Enrichment is Helix's People enrichment flag (foundry.enrichment.enabled):
	// with it on and the workspace's consent, the turn may draft an
	// [enrichments] item.
	Enrichment bool
	Now        func() time.Time
	// ReportEvery is how often a running turn's progress is reported
	// (ProgressEvery for the worker); it must be positive.
	ReportEvery time.Duration
}

// Definition is what an agent generation stores as its version, in format
// agent_bundle: the draft its last turn built, as the agent rendered it.
type Definition struct {
	// Format is always "agent_bundle", so a reader of the JSON alone knows it.
	Format          string `json:"format"`
	ParentVersionID string `json:"parent_version_id,omitempty"`
	// Status is how the turn ended: done or budget_exhausted. A turn that
	// needs input stores no version: its generation waits for answers.
	// Versions stored before that may say needs_input.
	Status       StatusKind `json:"status"`
	OntologyTOML string     `json:"ontology_toml"`
	MappingsTOML string     `json:"mappings_toml"`
	// Draft is the agent's DraftView without its questions, which are
	// Questions: those left open, none of which blocks a finished draft.
	Draft     json.RawMessage `json:"draft"`
	Questions json.RawMessage `json:"questions"`
	Summary   *string         `json:"summary"`
	// Rules are the draft's rule counts as the turn reported them (null when
	// it reported none); a load needs every rule evaluated. A scoped turn's
	// count the whole draft's, the gates it carried evaluated.
	Rules *RuleCounts `json:"rules"`
	// Scoped is what a plan step's scoped turn said of its subgraph, the
	// wanted exports and uses the plan reads among it; absent for a whole
	// draft.
	Scoped *Scoped `json:"scoped,omitempty"`
	Usage  Usage   `json:"usage"`
}

// LoadRefusal says why a load can't ingest version v, written for the customer, or
// "" when it can. CreateFoundryLoad refuses with it, and the MCP shows it on a version
// before an agent asks for a load. A load ingests only an agent draft that:
//   - finished (done), every one of its rules evaluated against data;
//   - has a generation to name its tables.
//
// A hand-written Definition v1 never loads. The error is a definition that doesn't
// read as a Definition.
func LoadRefusal(v *model.OntologyVersion) (string, error) {
	if v.Format != model.OntologyFormatAgentBundle {
		return "only an ontology agent draft can be loaded; generate one", nil
	}
	var def Definition
	if err := json.Unmarshal(v.Definition, &def); err != nil {
		return "", err
	}
	switch {
	case def.Status != StatusDone:
		return fmt.Sprintf("this draft ended as %s; only a finished draft can be loaded", def.Status), nil
	case def.Rules == nil:
		return "this draft records no evaluation of its rules; generate it again", nil
	case def.Rules.Evaluated != def.Rules.Count:
		return fmt.Sprintf("%d of this draft's %d rules were evaluated against data; only a draft whose rules all were can be loaded",
			def.Rules.Evaluated, def.Rules.Count), nil
	case v.GenerationID == nil:
		return "this draft has no generation to name its tables", nil
	}
	return "", nil
}

// Run drafts one ontology.
//  1. Check the agent speaks the vendored contract. A sidecar still starting
//     gets agentReadyWait; another contract fails the generation for good.
//  2. Load the workspace, which must not be being deleted, and resolve its
//     AI setting: the models and key the turn runs on, of a provider the
//     agent calls (GetInfo's providers). Then decompress the
//     newest snapshot of each of the generation's tables, and the read of
//     each of its table files still uploaded in its sets, into the cache: a
//     table file is a table of its own, named "Set / file", whose source id
//     is its document id. Download the newest MaxSetDocuments uploaded text
//     documents of each of its document sets into
//     WorkDir/generations/<generation>, removed after the turn, MDX with its
//     code blanked (StageText). Each set is one source, routed to
//     extraction, so the draft can route it to the types, props and links
//     its documents fill. A set or a document deleted since is left out; an
//     empty set is sent for routing. With no table and no text left, the
//     generation fails for good.
//     With the enrichment flag on and the workspace's consent, People
//     enrichment's profiles are a source too: a zero-byte file the turn
//     never reads, so the draft may propose an [enrichments] item.
//  3. Run a turn on those models, the key in the call's metadata, with the
//     generation's id as the session. A generation the agent has asked
//     nothing of sends a start: the goal is the brief, with the sources the
//     ontology's current version wasn't drafted from named (NewSources),
//     and the request id is the generation's. When that version (its base,
//     Input.BaseVersionID) is a finished agent draft (FinishedDraft), the
//     start builds on it (BaseOf), so the draft keeps its items and changes
//     what the brief needs; otherwise, or if the agent refuses that base
//     (invalid_input), it drafts from the sources alone. One whose questions were
//     answered (gen.Questions.Answers) sends the asking turn's state
//     (gen.TurnState) and feedback on the draft revision asked of, with the
//     answers, as request id "<generation>.<revision>". The call ends at the
//     agent's wall-time cap plus TurnTail. A retry sends the same request
//     and pays again. The result records the model the turn started on, and
//     its provider.
//  4. A turn that asked questions (needs_input) returns them with its state
//     and draft revision in Result.Asked, at least one blocking, and no
//     version. A finished turn (done, or budget_exhausted) stores the draft
//     as an agent_bundle Definition of at most 3 MiB, with the turn's rule
//     counts.
//
// Scoped turns. A plan step's generation carries a scope (Input.Scope, the
// engine's Start.scope): its turn is sent only the scope's own sources and
// its interface's (Input's tables, files and sets stay the union loads
// read), and the progress counts its own tables. Its start builds on its
// base (Input.BaseVersionID, none for a plan's first step without one)
// with each item's stored verdict (BaseOf, scoped), so the turn carries the
// gates of every other subgraph. A base that can't be read, or that the
// engine refuses, fails the step for good: it never drafts from the sources
// alone. A scope the engine refuses (a "scope." error: an interface mapping
// that no longer fits its source, a base with unevaluated rules) fails it
// for good in the engine's words, before any model is paid for. Its stored
// draft is checked to change nothing but its subgraph (AssertScoped), keeps
// every other item as the base stored it, card and evidence included
// (rejoin), and keeps what the turn said of its subgraph (Scoped).
//
// Every failure is an drafting.Failure; tokens are set even then, from the
// agent's last usage event, and Began once the agent's turn began.
//
// Progress. Once the agent answers GetInfo, report gets the attempt's
// progress (Progress), then, while the turn runs, every g.ReportEvery,
// events or not (one model call may run for minutes): the phase from the
// tool the agent last called (waiting for the model from the turn's start
// until one does), the steps and spend against the generation's caps, the
// turn's time against its own, the tables read, and the last model call that
// failed (Draft.CallFailure's words, the attempt before's until the model
// answers). The result carries the attempt's last progress.
//
// Spend. What the turn spends, and never what the turns before did, goes in
// the ledger (Pay) with each of those reports, and at its end, however it
// ends: an attempt cut off midway leaves its last report.
//
// Continues. A generation whose last turn stopped short holds that turn's
// state with where to resume it (gen.Progress.Resume): its turn sends a
// continue from that draft revision with the state, as request id
// "<generation>.continue.<n>", capped at the generation's spend and steps
// less what the turns before spent. A turn that ends budget_exhausted short
// of the spending cap (its time, its steps, a conversation too long for the
// model, rule evidence still pending) or with a model failure that passes
// with time (unavailable, rate limited, timed out, malformed) returns its
// state with where to resume it, and no version, to be continued
// (Progress.Continues: at most MaxContinues times, with a tenth of the
// caps left; after a model failure, in modelContinueWait). Past that, or
// with the workspace's AI used up (Spend.UsedUp), as at the spending cap, a
// budget_exhausted draft is stored as it stopped, its state kept for a
// later generation to continue, and a model failure fails the attempt as
// before.
func (g *Generator) Run(ctx context.Context, gen *model.OntologyGeneration, report Report) (drafting.Result, error) {
	return g.run(ctx, gen, true, report)
}

// models checks the agent speaks the vendored contract (a sidecar still
// starting gets agentReadyWait; another contract fails for good) and the
// workspace isn't being deleted, then resolves the models gen's attempt
// runs on, of a provider the agent calls. Every failure is an
// drafting.Failure.
func (g *Generator) models(ctx context.Context, gen *model.OntologyGeneration) (Draft, error) {
	infoCtx, cancelInfo := context.WithTimeout(ctx, agentReadyWait)
	info, err := g.Agent.Info(infoCtx)
	cancelInfo()
	if err != nil {
		return Draft{}, &drafting.Failure{Message: "the ontology agent is unavailable; Helix will retry", Err: err}
	}
	if info.GetContractVersion() != ContractVersion {
		return Draft{}, &drafting.Failure{Permanent: true,
			Message: fmt.Sprintf("the ontology agent speaks contract %s, not %s", info.GetContractVersion(), ContractVersion)}
	}
	deleting, err := g.DB.WorkspaceDeleting(ctx, gen.WorkspaceID)
	if errors.Is(err, foundrystore.ErrNotFound) || err == nil && deleting {
		return Draft{}, &drafting.Failure{Message: "the workspace was deleted", Permanent: true}
	}
	if err != nil {
		return Draft{}, &drafting.Failure{Message: "could not read the synced data; Helix will retry", Err: fmt.Errorf("load workspace: %w", err)}
	}
	return g.AI.Draft(ctx, gen.WorkspaceID, info.GetProviders())
}

// Report records an attempt's progress; a failure to is the reporter's to
// log, and never stops the attempt.
type Report func(context.Context, model.OntologyGenerationProgress)

// passing are the model failures that pass with time, which a continue may
// get past.
var passing = []ModelFailure{ModelUnavailable, ModelRateLimited, ModelTimeout, ModelMalformed}

// run is Run, building on gen's base version only when extend is set.
func (g *Generator) run(ctx context.Context, gen *model.OntologyGeneration, extend bool, report Report) (drafting.Result, error) {
	result := drafting.Result{Format: model.OntologyFormatAgentBundle}
	draft, err := g.models(ctx, gen)
	if err != nil {
		return result, err
	}
	result.Model, result.ModelProvider = draft.Models.Draft.Name, string(draft.Models.Endpoint.Provider.Kind())
	// A held turn to continue: one that stopped short, with where to resume.
	// before is what the generation's turns so far spent, which this one's
	// caps leave out: the held turn's, or, for answers to a generation that
	// has continued, what its turns spent before asking (a generation's
	// continues share its caps, asking or not). A first turn's answers get
	// caps of their own, as before continues.
	var resume, before *model.OntologyGenerationResume
	continues, lastFailed := 0, ""
	if p := gen.Progress; p != nil {
		continues, lastFailed = p.Continues, p.FailedCall
		if len(gen.TurnState) > 0 {
			resume = p.Resume
		}
		before = resume
		if before == nil && p.Continues > 0 {
			before = &model.OntologyGenerationResume{Steps: p.Steps, USD: p.USD, WallSecs: p.ElapsedSecs}
		}
	}
	// A plan step's scoped turn is sent its own sources and its interface's
	// alone, over its base, which it never drafts without.
	scope := gen.Input.Scope
	sent := scopedIDs(scope)
	var base *Definition
	var bundle *Base
	if scope != nil && gen.Input.BaseVersionID != "" {
		if base, bundle, err = g.scopedBase(ctx, gen); err != nil {
			return result, err
		}
	}
	// The tables the progress counts: a scoped turn's own, not its
	// interface's, which it reads but doesn't draft.
	own := func(id string) bool { return scope == nil || slices.Contains(scope.Sources, id) }
	sentTables := slices.DeleteFunc(slices.Clone(gen.Input.Tables), func(t model.OntologyGenerationTable) bool {
		return !sent(TableSourceID(t.ConnectorID, t.Table))
	})
	tables := make([]string, 0, len(sentTables)+len(gen.Input.Documents))
	for _, t := range sentTables {
		if id := TableSourceID(t.ConnectorID, t.Table); own(id) {
			tables = append(tables, id)
		}
	}
	for _, d := range gen.Input.Documents {
		if own(d.ID) {
			tables = append(tables, d.ID)
		}
	}
	progress := NewProgress(g.Limits, tables, before, continues)
	progress.Words(draft.CallFailure, lastFailed)
	current := func() *model.OntologyGenerationProgress {
		v := progress.View(g.Now())
		return &v
	}
	report(ctx, *current())
	files, _, err := ResolveDocumentTables(ctx, g.DB, gen.WorkspaceID, gen.Input.Documents, gen.Input.DocumentSetIDs)
	if err != nil {
		return result, &drafting.Failure{Message: "could not read the documents; Helix will retry", Err: err}
	}
	files = slices.DeleteFunc(files, func(d DocumentTable) bool { return !sent(d.Document.ID) })
	cache := &SnapshotCache{DB: g.DB, Snapshots: g.Snapshots, WorkDir: g.WorkDir, Dir: GenerationCache, MaxBytes: g.MaxWorkBytes,
		KeepBytes: g.CacheKeepBytes, Now: g.Now}
	sources, err := cache.Sources(ctx, gen.WorkspaceID, sentTables, files)
	if err != nil {
		return result, err
	}
	defer func() { _ = os.RemoveAll(filepath.Join(g.WorkDir, "generations", gen.ID)) }() // best-effort: the next attempt starts afresh
	documents, err := g.stageDocumentSets(ctx, gen, slices.DeleteFunc(slices.Clone(gen.Input.DocumentSetIDs), func(id string) bool { return !sent(id) }))
	if err != nil {
		return result, &drafting.Failure{Message: "could not read the documents; Helix will retry", Err: err}
	}
	sources = append(sources, documents...)
	if !slices.ContainsFunc(sources, func(s Source) bool { return s.Kind == SourceTable || len(s.Documents) > 0 }) {
		return result, &drafting.Failure{Permanent: true,
			Message: "nothing to generate from is left: the files and documents chosen were deleted or moved; choose others and try again"}
	}
	profiles, err := g.enrichmentSource(ctx, gen)
	if err != nil {
		return result, err
	}
	sources = append(sources, profiles...)
	tables = tables[:0]
	for _, s := range sources {
		if s.Kind == SourceTable && own(s.ID) {
			tables = append(tables, s.ID)
		}
	}
	progress.SetTables(tables)
	request := TurnRequest{SessionID: gen.ID, RequestID: gen.ID, Sources: sources, Limits: progress.TurnLimits(), Models: draft.Models}
	if resume != nil {
		request.RequestID = fmt.Sprintf("%s.continue.%d", gen.ID, continues)
		request.State, request.Input = gen.TurnState, Continue{DraftRev: resume.DraftRev}
	} else if asked := gen.Questions; asked != nil && asked.Answers != nil {
		if len(gen.TurnState) == 0 {
			return result, &drafting.Failure{Permanent: true, Message: "the ontology agent's session for these answers was lost; generate again"}
		}
		request.RequestID = fmt.Sprintf("%s.%d", gen.ID, asked.DraftRev)
		request.State, request.Input = gen.TurnState, Feedback{DraftRev: asked.DraftRev, Answers: asked.Answers}
	} else {
		start := Start{Workflow: defaultWorkflow, Goals: []string{}}
		if gen.Goal != nil && *gen.Goal != "" {
			start = Start{Workflow: *gen.Goal, Goals: []string{*gen.Goal}}
		}
		baseVersion, drafted, ok := g.draftedFrom(ctx, gen)
		if ok {
			start.Workflow += NewSourcesBrief(NewSources(sources, drafted))
		}
		switch {
		case scope != nil:
			start.Base, start.Scope = bundle, (*Scope)(scope)
			log.From(ctx).Info("generation start", "generation", gen.ID, "base", gen.Input.BaseVersionID, "subgraph", scope.Subgraph)
		case extend && baseVersion != nil:
			start.Base = g.base(ctx, gen, baseVersion)
			log.From(ctx).Info("generation start", "generation", gen.ID, "base", baseVersion.ID, "builds_on_base", start.Base != nil)
		}
		request.Input = start
	}
	body, err := json.Marshal(request)
	if err != nil {
		return result, fmt.Errorf("encode turn request: %w", err)
	}
	// The client refuses a larger message with RESOURCE_EXHAUSTED before any
	// event, which turnFailure would take for the agent's busy refusal and
	// retry uncounted for good: no attempt sends it.
	if len(body) > MaxRequestBytes {
		return result, &drafting.Failure{Message: fmt.Sprintf("this draft's request to the ontology agent is larger than %d MiB: choose fewer tables", MaxMessageBytes>>20), Permanent: true}
	}

	spend, err := g.Pay(ctx, gen, draft.Payer)
	if err != nil {
		return result, err
	}
	defer func() { spend.Close(ctx, result.SpentUSDMicros) }()

	var events int
	var spent Usage
	turnCtx, cancelTurn := context.WithTimeout(ctx, time.Duration(progress.TurnLimits().MaxWallSecs)*time.Second+TurnTail)
	defer cancelTurn()
	// The stream's events move the progress and a ticker reports it, so a
	// long model call, which sends none, still moves its time on; mu
	// serializes the two until the ticker has stopped.
	var mu sync.Mutex
	progress.Start(g.Now())
	stopTicker := make(chan struct{})
	var ticker sync.WaitGroup
	ticker.Go(func() {
		tick := time.NewTicker(g.ReportEvery)
		defer tick.Stop()
		for {
			select {
			case <-stopTicker:
				return
			case <-tick.C:
				mu.Lock()
				report(ctx, progress.View(g.Now()))
				spend.Record(ctx, usdMicros(progress.usd))
				mu.Unlock()
			}
		}
	})
	raw, err := g.Agent.Turn(turnCtx, body, draft.Key, func(e json.RawMessage) {
		events++
		mu.Lock()
		progress.Event(e)
		mu.Unlock()
		var line struct {
			Event string    `json:"event"`
			Usage *Usage    `json:"usage"`
			Model *ModelRef `json:"model"`
		}
		if json.Unmarshal(e, &line) != nil {
			return
		}
		switch {
		case line.Event == "usage" && line.Usage != nil:
			spent = *line.Usage
		case line.Event == "turn_started" && line.Model != nil && line.Model.Name != "":
			result.Model, result.ModelProvider = line.Model.Name, string(line.Model.Provider)
		}
	})
	close(stopTicker)
	ticker.Wait()
	result.Progress = current()
	result.Began = err == nil || events > 0
	if err != nil {
		tokens(&result, spent)
		if refused := scopeStatus(err); scope != nil && refused != "" {
			return result, &drafting.Failure{Message: refused, Permanent: true, Err: err}
		}
		return result, turnFailure(err, result.Began)
	}
	turn, err := DecodeTurnResult(raw)
	if err != nil {
		tokens(&result, spent)
		return result, &drafting.Failure{Message: "the ontology agent returned a result Helix can't read", Permanent: true, Err: err}
	}
	tokens(&result, turn.Usage)
	progress.Ended(turn.Usage)
	result.Progress = current()
	// stopped is a turn that stopped short with stop: continued, its state
	// held with where to resume, while Continues allows and the state fits;
	// otherwise not.
	stopped := func(stop model.OntologyGenerationStop) bool {
		if len(turn.State) == 0 || len(turn.State) > maxStateBytes || !progress.Continues(g.Now(), stop) {
			return false
		}
		p := progress.Stopped(g.Now(), stop, turn.DraftRev, true)
		result.State, result.Progress = turn.State, &p
		log.From(ctx).Info("ontology generation turn stopped short; continuing it", "generation", gen.ID, "stop", stop, "continue", p.Continues)
		return true
	}
	switch turn.Status.Kind {
	case StatusDone:
	case StatusBudgetExhausted:
		stop := progress.Stop(turn.Usage)
		// What the turn spent counts toward whether another may start.
		spend.Record(ctx, result.SpentUSDMicros)
		if spend.UsedUp(ctx) {
			stop = model.GenerationStopUSD
		}
		if stopped(stop) {
			return result, nil
		}
		// Stored as it stopped, its state kept for a later generation to
		// continue when it fits.
		p := progress.Stopped(g.Now(), stop, turn.DraftRev, false)
		result.Progress = &p
		if n := len(turn.State); n > 0 && n <= maxStateBytes {
			result.State = turn.State
		} else {
			result.Progress.Resume = nil
		}
	case StatusNeedsInput:
		// Each question is read as agentquestion takes it, its ids unique.
		var questions []model.OntologyQuestion
		err := json.Unmarshal(turn.Questions, &questions)
		for i, q := range questions {
			if err == nil && slices.ContainsFunc(questions[:i], func(p model.OntologyQuestion) bool { return p.ID == q.ID }) {
				err = fmt.Errorf("question %s is asked twice", q.ID)
			}
		}
		switch {
		case err != nil:
			return result, &drafting.Failure{Message: "the ontology agent returned a result Helix can't read", Permanent: true, Err: err}
		case !slices.ContainsFunc(questions, func(q model.OntologyQuestion) bool { return q.Blocking }):
			return result, &drafting.Failure{Message: "the ontology agent asked for input without a question", Permanent: true}
		case len(turn.State) > maxStateBytes:
			return result, &drafting.Failure{Permanent: true,
				Message: fmt.Sprintf("the ontology agent's session is %d KiB; Helix keeps sessions of up to %d MiB", len(turn.State)>>10, maxStateBytes>>20)}
		}
		result.Asked = &model.OntologyGenerationAsked{State: turn.State, DraftRev: turn.DraftRev, Questions: questions}
		return result, nil
	case StatusStaleDraft:
		if resume != nil {
			return result, &drafting.Failure{Message: "the draft to continue changed in the ontology agent's session; generate again", Permanent: true}
		}
		return result, &drafting.Failure{Message: "the answers were for an earlier draft of the ontology agent's; generate again", Permanent: true}
	case StatusModelFailed:
		if slices.Contains(passing, turn.Status.Failure) && stopped(model.GenerationStopModel) {
			result.ContinueAfter = modelContinueWait
			return result, nil
		}
		return result, draft.Failure(ctx, turn.Status.Failure)
	case StatusSourceUnavailable:
		// The next attempt downloads the file again. Drafts running beside
		// this one (foundry.ontology.concurrency) share the cache.
		cache.Forget(sources, turn.Status.Source)
		return result, &drafting.Failure{Message: "the ontology agent could not read a synced table; Helix will retry",
			Err: fmt.Errorf("source %s unavailable", turn.Status.Source)}
	case StatusInvalidInput:
		if refused := scopeRefusal(turn.Status.Invalid); scope != nil && refused != "" {
			// Refused before any model call: the step's scope no longer fits
			// its base or the sources sent.
			return result, &drafting.Failure{Message: refused, Permanent: true, Err: fmt.Errorf("invalid_input: %s", turn.Status.Invalid)}
		}
		if start, ok := request.Input.(Start); ok && start.Base != nil && start.Scope == nil && BaseRefused(turn.Status.Invalid) {
			// A refused base would otherwise fail every regeneration: draft
			// from the sources, as before bases, and say why in the logs.
			log.From(ctx).Error("the ontology agent refused the base version; drafting from the sources alone",
				"generation", gen.ID, "base", gen.Input.BaseVersionID, "invalid", turn.Status.Invalid)
			return g.run(ctx, gen, false, report)
		}
		return result, &drafting.Failure{Message: "the ontology agent refused the request", Permanent: true,
			Err: fmt.Errorf("invalid_input: %s", turn.Status.Invalid)}
	case StatusFailed:
		// The engine failed the turn itself (a scoped turn that wrote outside
		// its subgraph): its draft is not to be used and the same state fails
		// again, so the step fails for good in the engine's words.
		return result, &drafting.Failure{Message: "the ontology agent failed the draft: " + turn.Status.Error, Permanent: true,
			Err: fmt.Errorf("failed: %s", turn.Status.Error)}
	default:
		return result, &drafting.Failure{Message: "the ontology agent ended a draft's turn as " + string(turn.Status.Kind), Permanent: true}
	}
	// The website reads the questions at the top level, so the draft's own copy goes.
	var view, inner map[string]json.RawMessage
	if err := json.Unmarshal(turn.Draft, &view); err != nil {
		return result, fmt.Errorf("read agent draft: %w", err)
	}
	if err := json.Unmarshal(view["draft"], &inner); err != nil {
		return result, fmt.Errorf("read agent draft: %w", err)
	}
	delete(inner, "questions")
	if view["draft"], err = json.Marshal(inner); err != nil {
		return result, fmt.Errorf("encode agent draft: %w", err)
	}
	drafted, err := json.Marshal(view)
	if err != nil {
		return result, fmt.Errorf("encode agent draft: %w", err)
	}
	if scope != nil {
		// The engine checked the turn wrote only its subgraph; the stored
		// draft is checked again, then keeps every other item as stored.
		if err := AssertScoped(base, scope.Subgraph, turn); err != nil {
			return result, &drafting.Failure{Message: err.Error(), Permanent: true}
		}
		if drafted, err = rejoin(drafted, base, turn.Scoped); err != nil {
			return result, fmt.Errorf("rejoin the scoped draft: %w", err)
		}
	}
	definition, err := json.Marshal(Definition{
		Format: string(model.OntologyFormatAgentBundle), Status: turn.Status.Kind, OntologyTOML: turn.OntologyTOML,
		MappingsTOML: turn.MappingsTOML, Draft: drafted, Questions: turn.Questions, Summary: turn.Summary, Rules: turn.Rules, Scoped: turn.Scoped,
		Usage: turn.Usage,
	})
	if err != nil {
		return result, fmt.Errorf("encode agent draft: %w", err)
	}
	if len(definition) > MaxDefinitionBytes {
		return result, &drafting.Failure{Permanent: true,
			Message: fmt.Sprintf("the ontology agent's draft is %d KiB; Helix stores drafts of up to %d MiB", len(definition)>>10, MaxDefinitionBytes>>20)}
	}
	result.Definition = definition
	return result, nil
}

// NewSources are those of a start's sources that drafted, the input of the
// generation that drafted the ontology's current version, didn't read: a
// table by its source id, a table file by its document id, a document set by
// its id. People enrichment's profiles are never new.
func NewSources(sources []Source, drafted model.OntologyGenerationInput) []Source {
	known := map[string]bool{EnrichmentSourceID: true}
	for _, t := range drafted.Tables {
		known[TableSourceID(t.ConnectorID, t.Table)] = true
	}
	for _, d := range drafted.Documents {
		known[d.ID] = true
	}
	for _, id := range drafted.DocumentSetIDs {
		known[id] = true
	}
	return slices.DeleteFunc(slices.Clone(sources), func(s Source) bool { return known[s.ID] })
}

// NewSourcesBrief follows the workflow of a start drafting a new version of
// an ontology whose current version was drafted without fresh, so the agent
// asks what it must about those: "" for none. It names them by their source
// ids alone, at most maxNamedSources: their names are the connections',
// sets' and files', which members and synced sources choose, and the
// workflow is the user's own words to the agent, so a name there could
// pass for an instruction. The agent reads each name beside its id among
// the sources, as data.
func NewSourcesBrief(fresh []Source) string {
	if len(fresh) == 0 {
		return ""
	}
	ids := make([]string, 0, min(len(fresh), maxNamedSources))
	for _, s := range fresh[:min(len(fresh), maxNamedSources)] {
		ids = append(ids, s.ID)
	}
	more := ""
	if n := len(fresh) - len(ids); n > 0 {
		more = fmt.Sprintf(" and %d more", n)
	}
	return fmt.Sprintf("\n\nThe ontology's current version was drafted without these sources, which are new (by source id): %s%s. "+
		"Fit them into the ontology; if how they relate to the rest is unclear from the data and this brief, ask about them first.",
		strings.Join(ids, ", "), more)
}

// BaseRefused reports whether an invalid_input ({"errors": [...]}, as the
// engine writes it) refused a start's base rather than the rest of the
// request: an error naming an item (a start names items only in its base),
// or one of bundle::seed's own, which name none and say to start from a
// bundle as an approval emitted it. Anything else, or errors that don't
// read, is the request's, which a start without the base would meet too.
func BaseRefused(invalid string) bool {
	var refusal struct {
		Errors []refusalError `json:"errors"`
	}
	if json.Unmarshal([]byte(invalid), &refusal) != nil {
		return false
	}
	return slices.ContainsFunc(refusal.Errors, func(e refusalError) bool {
		return e.Item != nil && *e.Item != "" || strings.HasPrefix(e.Message, "the base's ") || strings.HasPrefix(e.Hint, "Start from a bundle")
	})
}

// refusalError is one of an invalid_input's errors, as BaseRefused reads it.
type refusalError struct {
	Item    *string `json:"item"`
	Message string  `json:"message"`
	Hint    string  `json:"hint"`
}

// base is the bundle a start builds on to extend v, gen's base version
// (BaseOf); nil when v isn't a finished agent draft (a hand-written
// definition, or a draft that ran out of budget), whose start drafts from
// the sources alone.
func (g *Generator) base(ctx context.Context, gen *model.OntologyGeneration, v *model.OntologyVersion) *Base {
	def, why, err := FinishedDraft(v)
	if why != "" {
		if err != nil {
			log.From(ctx).Warn("the base version doesn't read; drafting from the sources alone", "generation", gen.ID, "err", err)
		}
		return nil
	}
	base, err := BaseOf(def, false)
	if err != nil {
		log.From(ctx).Warn("the base version doesn't build; drafting from the sources alone", "generation", gen.ID, "err", err)
		return nil
	}
	return base
}

// scopedBase is a scoped step's base, gen.Input.BaseVersionID: its stored
// draft, which must be a finished agent draft, and the bundle its start
// sends (BaseOf, scoped). A base that is gone, isn't a finished draft or
// doesn't build fails the step for good (BaseUnreadMessage): a step never
// drafts from the sources alone, which would drop every other subgraph. A
// read that fails is retried.
func (g *Generator) scopedBase(ctx context.Context, gen *model.OntologyGeneration) (*Definition, *Base, error) {
	v, err := g.DB.GetOntologyVersion(ctx, gen.OntologyID, gen.Input.BaseVersionID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, nil, &drafting.Failure{Message: BaseUnreadMessage, Permanent: true, Err: err}
	case err != nil:
		return nil, nil, &drafting.Failure{Message: "could not read the base version; Helix will retry", Err: err}
	}
	def, why, err := FinishedDraft(v)
	if why != "" {
		return nil, nil, &drafting.Failure{Message: BaseUnreadMessage, Permanent: true, Err: errors.Join(errors.New(why), err)}
	}
	bundle, err := BaseOf(def, true)
	if err != nil {
		return nil, nil, &drafting.Failure{Message: BaseUnreadMessage, Permanent: true, Err: err}
	}
	return &def, bundle, nil
}

// draftedFrom is gen's base version, the ontology's current version when
// gen was requested (nil for a first draft, or one that can't be read), and
// the input of the generation that drafted it; false for a first draft, a
// version no generation drafted, and one that can't be read, whose start
// names no source as new.
func (g *Generator) draftedFrom(ctx context.Context, gen *model.OntologyGeneration) (*model.OntologyVersion, model.OntologyGenerationInput, bool) {
	if gen.Input.BaseVersionID == "" {
		return nil, model.OntologyGenerationInput{}, false
	}
	base, err := g.DB.GetOntologyVersion(ctx, gen.OntologyID, gen.Input.BaseVersionID)
	if err != nil {
		if !errors.Is(err, foundrystore.ErrNotFound) {
			log.From(ctx).Warn("read the current version failed; the brief names no new source", "generation", gen.ID, "err", err)
		}
		return nil, model.OntologyGenerationInput{}, false
	}
	if base.GenerationID == nil {
		return base, model.OntologyGenerationInput{}, false
	}
	drafted, err := g.DB.GetOntologyGeneration(ctx, gen.OntologyID, *base.GenerationID)
	if err != nil {
		if !errors.Is(err, foundrystore.ErrNotFound) {
			log.From(ctx).Warn("read the current version's generation failed; the brief names no new source", "generation", gen.ID, "err", err)
		}
		return base, model.OntologyGenerationInput{}, false
	}
	return base, drafted.Input, true
}

// stageDocumentSets writes the newest MaxSetDocuments uploaded documents
// that read as text (model.FoundryDocument.TextKey: text documents, and PDFs
// whose read succeeded) of each of the generation's document sets, as
// StageText writes them, under WorkDir/generations/<generation>, the
// generation's alone, and returns a source per live set. Deleted sets and
// documents whose text is gone are left out. Empty live sets stay available
// for routing future uploads. A set's fingerprint hashes its staged
// documents' ids and the SHA-256 of the text staged, so a change to how a
// document is staged (an MDX blanked otherwise) measures it afresh.
func (g *Generator) stageDocumentSets(ctx context.Context, gen *model.OntologyGeneration, setIDs []string) ([]Source, error) {
	dir := filepath.Join("generations", gen.ID)
	if err := os.RemoveAll(filepath.Join(g.WorkDir, dir)); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(g.WorkDir, dir), 0o755); err != nil {
		return nil, err
	}
	var out []Source
	for _, setID := range setIDs {
		set, err := g.DB.GetFoundryDocumentSet(ctx, gen.WorkspaceID, setID)
		if errors.Is(err, foundrystore.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("get document set %s: %w", setID, err)
		}
		docs, err := g.DB.ListUploadedFoundryDocuments(ctx, gen.WorkspaceID, set.ID, MaxSetDocuments)
		if err != nil {
			return nil, fmt.Errorf("list document set %s: %w", set.ID, err)
		}
		files := []DocumentFile{}
		fingerprint := sha256.New()
		for _, d := range docs {
			key, ok := d.TextKey()
			if !ok {
				// The listing returns only documents with text; one that slips through is still not staged.
				continue
			}
			body, err := g.Documents.Open(ctx, key)
			if errors.Is(err, document.ErrMissing) {
				continue
			}
			if err != nil {
				return nil, err
			}
			stored, err := io.ReadAll(body)
			_ = body.Close() // best-effort: only read
			if err != nil {
				return nil, fmt.Errorf("read document %s: %w", d.ID, err)
			}
			media, ext, text, _ := StageText(d.MediaType, stored) // a document with text, checked above
			path := filepath.Join(dir, d.ID+ext)
			if err := os.WriteFile(filepath.Join(g.WorkDir, path), text, 0o644); err != nil {
				return nil, fmt.Errorf("stage document %s: %w", d.ID, err)
			}
			files = append(files, DocumentFile{DocID: d.ID, Path: path, MediaType: media, Title: d.Name})
			fmt.Fprintf(fingerprint, "%s %x\n", d.ID, sha256.Sum256(text))
		}
		out = append(out, Source{
			Kind: SourceDocuments, ID: set.ID, DisplayName: set.DisplayName(), Description: set.Description, Documents: files,
			Fingerprint: hex.EncodeToString(fingerprint.Sum(nil)),
		})
	}
	return out, nil
}

// enrichmentSource is People enrichment's profiles for gen's turn, only
// while the flag and the workspace's consent are both on: a zero-byte file
// under WorkDir/generations/<generation>, which the engine never reads (its
// catalog is a constant) and which the turn's cleanup removes.
func (g *Generator) enrichmentSource(ctx context.Context, gen *model.OntologyGeneration) ([]Source, error) {
	if !g.Enrichment {
		return nil, nil
	}
	consent, err := g.DB.GetFoundryEnrichmentConsent(ctx, gen.WorkspaceID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, &drafting.Failure{Message: "could not read the workspace's People enrichment setting; Helix will retry", Err: err}
	case !consent.Enabled:
		return nil, nil
	}
	path := filepath.Join("generations", gen.ID, EnrichmentSourceID+".jsonl")
	if err := os.WriteFile(filepath.Join(g.WorkDir, path), nil, 0o644); err != nil {
		return nil, &drafting.Failure{Message: "could not prepare the sources; Helix will retry", Err: err}
	}
	return []Source{EnrichmentSource(path, model.FoundryEnrichmentNone.SHA256)}, nil
}

// tokens records what the turn spent: every kind of input token as input,
// and its price in micro-USD.
func tokens(result *drafting.Result, u Usage) {
	result.InputTokens, result.OutputTokens = int(u.Input+u.CacheRead+u.CacheWrite), int(u.Output)
	result.SpentUSDMicros = usdMicros(u.USD)
}

func usdMicros(usd float64) int64 { return int64(math.Round(max(usd, 0) * 1e6)) }

// InternalAttempts is the most attempts a generation, graph job or question
// gets when the agent ends its call with INTERNAL, whatever the worker's
// max_attempts: INTERNAL is the agent's own bug (a panic it caught) on this
// input, so one retry covers a fluke and more would only repeat it.
const InternalAttempts = 2

// InternalMessage words a call to `what` that the agent ended with INTERNAL
// for the customer: the agent failed on this input, it isn't unavailable,
// and Helix retries once. The status's code and description (engine paths
// and panic text) are Helix's to read, never the customer's: they stay in
// the failure's Err and the worker's error log. grpc-go also ends a stream
// INTERNAL on a transport fault (a reset or unreadable stream), rare over
// the sidecar's loopback; that gets the same words and the same one retry.
//
//	InternalMessage("extract the documents")
//	// the ontology agent failed to extract the documents on this input; Helix will retry once
func InternalMessage(what string) string {
	return "the ontology agent failed to " + what + " on this input; Helix will retry once"
}

// turnFailure classifies a failed call. A result past the agent's 32 MiB
// limit is OUT_OF_RANGE: the agent (tonic) refuses to encode it and ends the
// stream with that status. The client's own limit gives RESOURCE_EXHAUSTED
// after events; the agent's busy refusal (at its turns at once) comes before
// any event, did nothing, and is retried uncounted. INTERNAL, before or
// after events, is the agent's own bug: retried within InternalAttempts.
func turnFailure(err error, afterEvents bool) error {
	switch code := status.Code(err); {
	case code == codes.ResourceExhausted && !afterEvents:
		return &drafting.Failure{Message: "the ontology agent is busy; Helix will retry", Uncounted: true, Err: err}
	case code == codes.OutOfRange, code == codes.ResourceExhausted && afterEvents:
		return &drafting.Failure{Message: fmt.Sprintf("the ontology agent's draft is larger than %d MiB", MaxMessageBytes>>20), Permanent: true, Err: err}
	case code == codes.InvalidArgument:
		return &drafting.Failure{Message: "the ontology agent refused the request", Permanent: true, Err: err}
	case code == codes.FailedPrecondition:
		// A provider the agent doesn't call, or a model it can't price.
		return &drafting.Failure{Message: "the ontology agent can't draft on these models", Permanent: true, Err: err}
	case code == codes.Unimplemented:
		return &drafting.Failure{Message: "the ontology agent does not serve turns", Permanent: true, Err: err}
	case code == codes.Internal:
		return &drafting.Failure{Message: InternalMessage("draft this ontology"), Internal: true, Err: err}
	}
	// UNAVAILABLE, a dropped stream, a deadline: another attempt may get
	// through.
	return &drafting.Failure{Message: "the ontology agent is unavailable; Helix will retry", Err: err}
}

// The cache directories under the agent's files root, one per worker: each
// keeps, within its worker's work budget, the files its attempts used last.
// In the cloud each worker has a pod and a files root of its own; in local
// mode the ontology and graph workers share one process and one files root,
// and run at once.
const (
	GenerationCache = "cache"
	GraphCache      = "graph-cache"
)

// SnapshotCache gives the agent the tables as local files: each synced
// table's newest snapshot, and each table file's read, decompressed into
// WorkDir/Dir once per key, and shared by every attempt that reads it: the
// graph worker's slots, and the generation worker's attempts. A file a live
// attempt uses stays; the others are evicted, the least recently used first,
// once the directory holds more than KeepBytes.
type SnapshotCache struct {
	DB        TableStore
	Snapshots snapshot.Store
	// WorkDir is the agent's files root.
	WorkDir string
	// Dir is this worker's cache directory under WorkDir, GenerationCache or
	// GraphCache: the only one its calls evict from.
	Dir string
	// MaxBytes caps the cache files one attempt uses, decompressed: the
	// volume holding WorkDir is only so big. Attempts at once may each use
	// MaxBytes.
	MaxBytes int64
	// KeepBytes is what the directory keeps of files no attempt uses, for
	// the next ones: past it they are evicted, the least recently used
	// first. Every sync writes new snapshots, so without it the replaced
	// ones would pile up. The directory holds at most the larger of
	// KeepBytes and what live attempts use; 0 keeps nothing unused.
	KeepBytes int64
	Now       func() time.Time
}

// Sources resolves each table to its newest snapshot, and makes sure the
// agent has it and each table file of documents as a local file: a table
// file's source id is its document id, and its file is its read's, JSON
// Lines unless it is a JSON document. An event source's table carries the
// source's description. Tables no longer synced are left out; with no table
// synced and no file left, asking for some fails for good.
// The files stay pinned until ctx ends, which must be when the attempt
// that hands them to the agent ends: no other call evicts them meanwhile.
// More than MaxBytes in all fails for good. Every failure is an
// drafting.Failure.
func (c *SnapshotCache) Sources(ctx context.Context, workspaceID string, tables []model.OntologyGenerationTable, documents []DocumentTable) (
	[]Source, error) {
	sources, _, err := c.Pinned(ctx, workspaceID, tables, documents, nil, nil, nil)
	return sources, err
}

// Pinned is Sources reading the snapshots pins names, or each table's newest
// when pins is empty, and returns the snapshots it read so a load's retries
// read the same data. A pinned snapshot that is gone fails for good: the
// tables changed and were swept while the load waited. When pins is empty,
// record gets the newest snapshots before any is downloaded: the sweep spares
// a replaced snapshot only for its grace until something pins it. Each
// table's source says the sync its snapshot was pinned at (ObservedSync), so
// every attempt sends the same; each table file's, its upload. mapped are
// the source ids a load's mappings read (model.MappedSources): a table among them
// that is no longer synced, or that pins leave out, fails for good before
// anything is pinned or downloaded, naming each such table, as a table file
// the version maps that is gone does: the version maps a table that is no
// longer there, until it is revised or the table is synced again. A table
// the mappings don't read is left out as Sources leaves it out, and a
// generation (Sources) passes none: it drafts from what is synced now.
func (c *SnapshotCache) Pinned(ctx context.Context, workspaceID string, tables []model.OntologyGenerationTable, documents []DocumentTable,
	mapped []string, pins []model.FoundryLoadSource, record func([]model.FoundryLoadSource) error) ([]Source, []model.FoundryLoadSource, error) {
	retry := func(err error) error {
		return &drafting.Failure{Message: "could not read the synced data; Helix will retry", Err: err}
	}
	// Pruning WorkDir itself, or another worker's directory, would delete files
	// in use: the directory is one of the two, and set.
	if c.Dir != GenerationCache && c.Dir != GraphCache {
		panic(fmt.Sprintf("engine: SnapshotCache.Dir is %q, not GenerationCache or GraphCache", c.Dir))
	}
	cacheDir := filepath.Join(c.WorkDir, c.Dir)
	connectors, err := c.DB.ListConnectors(ctx, workspaceID)
	if err != nil {
		return nil, nil, retry(fmt.Errorf("list connectors: %w", err))
	}
	type table struct {
		connectorName string
		pin           model.FoundryLoadSource
		// row is the table's stored discovery, kept only for a generation's
		// (Sources': no pins, no record) tables of a database connector: what
		// a database declares, not what a connector's code or a file's data
		// says. A load's tables carry none.
		row *model.ConnectorTable
	}
	names, descriptions := map[string]string{}, map[string]string{}
	for _, conn := range connectors {
		names[conn.ID] = conn.Name
		// An event source (an API or a Clay source) says what each of its
		// pieces is, which its table's name alone ("<name> / events") does not.
		var settings connector.EventsSettings
		if model.TakesPieces(conn.Kind) && json.Unmarshal(conn.Config, &settings) == nil && settings.Description != nil {
			descriptions[conn.ID] = *settings.Description
		}
	}
	// where is each declaring connector's database and schema (a MySQL
	// database).
	where := map[string]place{}
	synced := map[[2]string]table{}
	for _, pin := range pins {
		synced[[2]string{pin.ConnectorID, pin.Table}] = table{names[pin.ConnectorID], pin, nil}
	}
	for _, conn := range connectors {
		if len(pins) > 0 {
			break
		}
		rows, err := c.DB.ListConnectorTables(ctx, workspaceID, conn.ID)
		if err != nil {
			return nil, nil, retry(fmt.Errorf("list connector %s tables: %w", conn.ID, err))
		}
		at, declares := declaringPlace(conn)
		declares = declares && record == nil
		if declares {
			where[conn.ID] = at
		}
		for _, row := range rows {
			t := table{conn.Name, model.FoundryLoadSource{
				ConnectorID: conn.ID, Table: row.TableName, S3Key: row.S3Key,
				SyncID: row.SyncID, SyncedAt: row.SyncedAt.UTC(), ChangeSeq: row.ChangeSeq, Coverage: row.Coverage,
			}, nil}
			if declares {
				t.row = row
			}
			synced[[2]string{conn.ID, row.TableName}] = t
		}
	}
	out := []Source{} // never nil: the contract takes an array, empty for a version drafted from documents alone
	var read []model.FoundryLoadSource
	discovered := map[database][]DeclaringTable{} // the sent tables' rows, by database
	keys := map[string]string{}                   // cache file name to the key of the object it copies
	var missing []string                          // the mapped tables no longer synced, quoted as people call them
	for _, t := range tables {
		found, ok := synced[[2]string{t.ConnectorID, t.Table}]
		if !ok {
			if !slices.Contains(mapped, TableSourceID(t.ConnectorID, t.Table)) {
				continue
			}
			name, live := names[t.ConnectorID]
			if !live {
				missing = append(missing, strconv.Quote(t.Table)+" (its connection was deleted)")
				continue
			}
			missing = append(missing, strconv.Quote(TableDisplayName(name, t.Table)))
			continue
		}
		read = append(read, found.pin)
		if found.row != nil {
			at := where[t.ConnectorID]
			discovered[at.db] = append(discovered[at.db], DeclaringTable{ConnectorID: t.ConnectorID, Schema: at.schema, Row: found.row})
		}
		keySum := sha256.Sum256([]byte(found.pin.S3Key))
		keyHash := hex.EncodeToString(keySum[:])
		keys[keyHash+".jsonl"] = found.pin.S3Key
		var observed Observed // a pin from before pins kept their sync doesn't say
		if found.pin.SyncID != "" {
			observed = ObservedSync{At: found.pin.SyncedAt, SyncID: found.pin.SyncID, ChangeSeq: uint64(found.pin.ChangeSeq)}
		}
		// The fingerprint is the key's hash: the agent shows it to the model, and the key names the workspace and connector.
		out = append(out, Source{
			ID: TableSourceID(t.ConnectorID, t.Table), DisplayName: TableDisplayName(found.connectorName, t.Table),
			Description: descriptions[t.ConnectorID], Path: filepath.Join(c.Dir, keyHash+".jsonl"), Fingerprint: keyHash,
			Observed: observed,
		})
	}
	if len(missing) > 0 {
		what, it := "the table "+missing[0]+" this version maps is", "it"
		if len(missing) > 1 {
			what = "the tables " + strings.Join(missing[:len(missing)-1], ", ") + " and " + missing[len(missing)-1] + " this version maps are"
			it = "them"
		}
		return nil, nil, &drafting.Failure{Permanent: true, Message: what + " no longer synced; revise the version to stop mapping " + it +
			", or sync " + it + " again, then load again"}
	}
	declared := map[string]*Declared{}
	for _, sending := range discovered {
		maps.Copy(declared, DeclaredSchemas(sending))
	}
	for i := range out {
		out[i].Declared = declared[out[i].ID]
	}
	if len(tables) > 0 && len(out) == 0 && len(documents) == 0 {
		return nil, nil, &drafting.Failure{Message: "none of the tables to generate from are synced any more; sync a connector and try again", Permanent: true}
	}
	for _, d := range documents {
		key := *d.Document.Read.ArtifactKey
		keySum := sha256.Sum256([]byte(key))
		keyHash := hex.EncodeToString(keySum[:])
		name := keyHash + "." + d.Format().String()
		keys[name] = key
		var observed Observed // every uploaded document has its time; nil only if one slipped through without
		if d.Document.UploadedAt != nil {
			observed = ObservedUpload{DocumentID: d.Document.ID, UploadedAt: d.Document.UploadedAt.UTC()}
		}
		out = append(out, Source{
			ID: d.Document.ID, DisplayName: d.DisplayName(), Path: filepath.Join(c.Dir, name), Format: d.Format(), Fingerprint: keyHash,
			Observed: observed,
		})
	}
	if len(pins) == 0 && record != nil {
		if err := record(read); err != nil {
			return nil, nil, err
		}
	}
	if err := c.use(ctx, cacheDir, keys, len(pins) > 0); err != nil {
		// A pinned snapshot that is gone names the table it held.
		var missing *MissingSnapshotError
		if errors.As(err, &missing) {
			for _, pin := range read {
				if pin.S3Key == missing.Key {
					missing.ConnectorID, missing.ConnectorName, missing.Table = pin.ConnectorID, names[pin.ConnectorID], pin.Table
					break
				}
			}
		}
		// A download that failed names its table too: the retry's message is
		// all a user sees of why the load is not moving.
		var unread *unreadError
		var failure *drafting.Failure
		if errors.As(err, &unread) && errors.As(err, &failure) && !failure.Permanent {
			for _, pin := range read {
				if pin.S3Key == unread.key {
					failure.Message = "could not read the synced data of " +
						strconv.Quote(TableDisplayName(names[pin.ConnectorID], pin.Table)) + "; Helix will retry"
					break
				}
			}
		}
		return nil, nil, err
	}
	return out, read, nil
}
