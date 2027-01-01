package api

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/onboarding/sample"
	"github.com/helixdb/helix-foundry/backend/ontology/draftplan"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
)

const maxOntologyGoalChars = 2000

// generationLive refuses a generation while the ontology has a live one.
const generationLive = "an ontology generation is already queued, running or waiting for answers: answer or cancel it first"

// notContinuable refuses a continue of a generation that holds no
// stopped-early draft to go on from.
const notContinuable = "only a draft that stopped early can be continued, once, and only until the ontology's next generation: generate again instead"

// GenerateOntology queues a draft of a version of the ontology for the
// foundry-ontology-worker, from the synced tables of the chosen connectors
// (all of them by default, none with no_connectors) and the chosen document
// sets of the workspace (none by default), at most foundry.ontology.max_document_sets of them,
// which the version it stores reads (its scope). Each set's table files
// whose read succeeded are tables of their own beside the connectors',
// recorded on the generation (a file still being read is left out); the
// worker shows the agent each set's newest text documents, so the draft
// routes them to the types, props and links they fill (a Contract linked to
// the tables' Customer). It needs a source, of either kind: a synced table,
// a table file, or a set holding text. Tables and table files count
// together toward foundry.ontology.max_tables. A goal gets a one-line title
// for lists. An ontology has at most one live generation, and a workspace
// starts at most foundry.ontology.per_hour of them an hour. A local install
// with no AI provider refuses it (FOUNDRY_AI_NOT_CONFIGURED), except the
// sample's, which calls no model.
//
// A sample generation drafts from the sample company's database (one
// connector, each of the sample's tables synced) and its documents' set,
// and the worker stores the sample's ready-made draft (package sample) in
// place of the AI's. Its title is the draft's, with no model called.
//
// Event sources are never among the connectors, chosen or by default: each
// comes in event_sources, with how this ontology reads it. Structured mode
// adds its events table, one of the tables, once its first sync has given it
// rows. Extraction adds the source's own document set (its newest pieces as
// Markdown documents, stream connector.EventsStream), one of the sets, once
// the source has a text field and a sync has made a document of a piece;
// document_set_ids never names such a set, so each is read once, and only
// with a mode. The stored input is the same either way, so readers tell an
// event source's table, or its set, by its connector's kind.
//
// load_when_ready is for an ontology's first draft: once the worker stores
// it, it is made current and loaded (FinishOntologyGeneration), and the
// foundry-notify-worker emails the requester when that load ends. Loading
// writes the ontology's database, which CreateFoundryLoad's caller must be
// able to; the front end authorizes generating on managing ontologies
// alone, so the actor's query_write scope is checked here. The sample's
// draft is not loaded this way, and an ontology with a current version has
// had its first draft.
func (s *Service) GenerateOntology(ctx context.Context, req *foundryv1.GenerateOntologyRequest) (*foundryv1.OntologyGenerationResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	ws := o.WorkspaceID
	if utf8.RuneCountInString(req.GetGoal()) > maxOntologyGoalChars {
		return nil, status.Errorf(codes.InvalidArgument, "goal is longer than %d characters", maxOntologyGoalChars)
	}
	if req.GetNoConnectors() && len(req.GetConnectorIds()) > 0 {
		return nil, status.Error(codes.InvalidArgument, "connector_ids must be empty with no_connectors")
	}
	switch name := req.GetSample(); {
	case name == "":
	case name != sample.Acme:
		return nil, status.Errorf(codes.InvalidArgument, "no sample is called %q", name)
	case len(req.GetConnectorIds()) != 1 || len(req.GetDocumentSetIds()) != 1 || len(req.GetEventSources()) > 0:
		return nil, status.Error(codes.InvalidArgument, "a sample is drafted from its database and its documents: name its one connector and its one document set, and no event source")
	case req.GetLoadWhenReady():
		return nil, status.Error(codes.InvalidArgument, "load_when_ready is for a first draft of your own data, not the sample: leave it unset")
	}
	if req.GetLoadWhenReady() {
		if _, write := actor(ctx).Scope(ws); !write.Allows(o.ProjectID) {
			return nil, status.Error(codes.PermissionDenied,
				"loading the draft writes this ontology's database, which you can't write: generate without load_when_ready, or ask a workspace admin for access")
		}
		if o.CurrentVersionID != nil {
			return nil, status.Error(codes.FailedPrecondition,
				"this ontology already has a current version: load_when_ready is for its first draft only; generate without it, then load the draft you choose")
		}
	}
	// The sample's draft is ready-made: no model drafts or titles it, so it
	// needs no AI provider.
	if req.GetSample() == "" {
		if err := s.requireAI(ctx, ws); err != nil {
			return nil, err
		}
		if err := s.requireAllowance(ctx, ws); err != nil {
			return nil, err
		}
	}
	// A running plan's own step is the live generation: say the plan holds it.
	if s.deps.Cfg.Foundry.Ontology.SplitSubgraphs {
		if err := s.refuseRunningPlan(ctx, o); err != nil {
			return nil, err
		}
	}
	// Refused before the tables are read; Enqueue still refuses one that races in.
	switch _, err := s.deps.DB.GetActiveOntologyGeneration(ctx, o.ID); {
	case err == nil:
		return nil, status.Error(codes.AlreadyExists, generationLive)
	case !errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Errorf(codes.Internal, "get live ontology generation: %v", err)
	}
	if from := req.GetContinueGenerationId(); from != "" {
		return s.continueGeneration(ctx, o, from, req)
	}
	input, err := s.draftSources(ctx, ws, draftSelection{
		connectorIDs: req.GetConnectorIds(), setIDs: req.GetDocumentSetIds(), noConnectors: req.GetNoConnectors(), eventSources: req.GetEventSources(),
	})
	if err != nil {
		return nil, err
	}
	gen := &foundrymodel.OntologyGeneration{ID: id.New(), WorkspaceID: ws, OntologyID: o.ID, Input: input}
	if name := req.GetSample(); name != "" {
		for _, t := range sample.Tables {
			if !slices.ContainsFunc(gen.Input.Tables, func(g foundrymodel.OntologyGenerationTable) bool { return g.Table == t }) {
				return nil, status.Errorf(codes.FailedPrecondition, "the sample's table %s isn't synced: wait for its database's first sync", t)
			}
		}
		gen.Input.Sample = name
	}
	if err := s.checkDraftSize(ctx, ws, gen.Input); err != nil {
		return nil, err
	}
	if o.CurrentVersionID != nil {
		gen.Input.BaseVersionID = *o.CurrentVersionID
	}
	gen.Input.LoadWhenReady = req.GetLoadWhenReady()
	if goal := req.GetGoal(); goal != "" {
		gen.Goal = &goal
	}
	if userID := actor(ctx).UserID; userID != "" {
		gen.RequestedByUserID = &userID
	}
	// The sample's tables never change, so a refresh would only load the same
	// data again, unwatched, on the graph worker: the sample's ontology has
	// refresh off, whichever path made it (the website's tour, an agent's
	// generate_ontology).
	if gen.Input.Sample != "" && o.AutoRefresh {
		switch err := s.deps.DB.SetFoundryOntologyAutoRefresh(ctx, ws, o.ID, false); {
		case errors.Is(err, foundrystore.ErrNotFound):
			return nil, status.Error(codes.NotFound, "ontology not found")
		case err != nil:
			return nil, status.Errorf(codes.Internal, "turn the sample's refresh off: %v", err)
		}
	}
	perHour := s.deps.Cfg.Foundry.Ontology.PerHour
	err = s.deps.DB.EnqueueOntologyGeneration(ctx, gen, perHour)
	switch {
	case errors.Is(err, foundrystore.ErrPlanLive):
		return nil, planLive(ws)
	case errors.Is(err, foundrystore.ErrConflict):
		return nil, status.Error(codes.AlreadyExists, generationLive)
	case errors.Is(err, foundrystore.ErrLimitExceeded):
		return nil, status.Errorf(codes.ResourceExhausted, "a workspace may start %d ontology generations an hour; try again later", perHour)
	case errors.Is(err, foundrystore.ErrNotFound):
		// Deleted, or its workspace was, since it was read above.
		return nil, status.Error(codes.NotFound, "ontology not found")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "queue ontology generation: %v", err)
	}
	// Titled once queued, so a request the cap refuses never pays for a title.
	// Waits on the title model at most drafting.TitleTimeout, and never
	// fails the generation. A sample's title is its draft's.
	if gen.Input.Sample != "" {
		if err := s.deps.DB.SetOntologyGenerationTitle(ctx, gen.ID, sample.Title); err != nil {
			log.From(ctx).Warn("title ontology generation failed", "generation", gen.ID, "err", err)
		}
	} else if gen.Goal != nil {
		if title := s.deps.GenerationTitles.Title(ctx, ws, gen.ID, *gen.Goal); title != "" {
			if err := s.deps.DB.SetOntologyGenerationTitle(ctx, gen.ID, title); err != nil {
				log.From(ctx).Warn("title ontology generation failed", "generation", gen.ID, "err", err)
			}
		}
	}
	// Just queued: no result to withhold.
	return s.ontologyGenerationResponse(ctx, o.ID, gen.ID, false)
}

// draftSelection is what a draft is asked to read: GenerateOntology's
// connector_ids (every connector that isn't an API source when empty, none
// with noConnectors), document_set_ids and event_sources.
type draftSelection struct {
	connectorIDs []string
	setIDs       []string
	noConnectors bool
	eventSources []*foundryv1.FoundryEventSourcePick
}

// draftSources resolves sel into the input a draft reads, as
// GenerateOntology documents it: the chosen connectors' synced tables, each
// API source's table or set by its mode, the sets read and their read table
// files. A source it can't read is its own status (sourceStatus).
func (s *Service) draftSources(ctx context.Context, ws string, sel draftSelection) (foundrymodel.OntologyGenerationInput, error) {
	var input foundrymodel.OntologyGenerationInput
	connectors, err := s.deps.DB.ListConnectors(ctx, ws)
	if err != nil {
		return input, status.Errorf(codes.Internal, "list connectors: %v", err)
	}
	byID := map[string]*foundrymodel.Connector{}
	for _, c := range connectors {
		byID[c.ID] = c
	}
	for _, want := range sel.connectorIDs {
		switch c, ok := byID[want]; {
		case !ok:
			return input, status.Errorf(codes.NotFound, "connector %s not found", want)
		case foundrymodel.TakesPieces(c.Kind):
			return input, status.Errorf(codes.InvalidArgument, "connector %s is an API source: choose it in event_sources, with a mode", want)
		}
	}
	for _, c := range connectors {
		if foundrymodel.TakesPieces(c.Kind) || sel.noConnectors || len(sel.connectorIDs) > 0 && !slices.Contains(sel.connectorIDs, c.ID) {
			continue
		}
		tables, err := s.deps.DB.ListConnectorTables(ctx, ws, c.ID)
		if err != nil {
			return input, status.Errorf(codes.Internal, "list connector %s tables: %v", c.ID, err)
		}
		for _, t := range tables {
			input.Tables = append(input.Tables, foundrymodel.OntologyGenerationTable{ConnectorID: c.ID, Table: t.TableName, SyncID: t.SyncID})
		}
	}
	sets, err := s.deps.DB.ListFoundryDocumentSets(ctx, ws)
	if err != nil {
		return input, status.Errorf(codes.Internal, "list document sets: %v", err)
	}
	// wanted are the sets the generation reads: those chosen, and the own set
	// of each source it extracts.
	wanted := slices.Clone(sel.setIDs)
	picked := map[string]bool{}
	for _, pick := range sel.eventSources {
		c, ok := byID[pick.GetConnectorId()]
		switch {
		case !ok:
			return input, status.Errorf(codes.NotFound, "connector %s not found", pick.GetConnectorId())
		case !foundrymodel.TakesPieces(c.Kind):
			return input, status.Errorf(codes.InvalidArgument, "connector %s is not an API source: choose it in connector_ids", c.ID)
		case picked[c.ID]:
			return input, status.Errorf(codes.InvalidArgument, "event_sources names the API source %s twice", c.ID)
		}
		picked[c.ID] = true
		switch pick.GetMode() {
		case foundryv1.FoundryEventSourceMode_FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED:
			table, err := draftplan.EventSourceTable(ctx, s.deps.DB, c)
			if err != nil {
				return input, sourceStatus(err)
			}
			input.Tables = append(input.Tables, table)
		case foundryv1.FoundryEventSourceMode_FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION:
			set, err := draftplan.EventSourceSet(c, sets)
			if err != nil {
				return input, sourceStatus(err)
			}
			wanted = append(wanted, set)
		default:
			return input, status.Errorf(codes.InvalidArgument, "choose how this ontology reads the API source %s: structured mappings or entity extraction", c.ID)
		}
	}
	for _, want := range sel.setIDs {
		if _, err := draftplan.DraftSet(sets, want); err != nil {
			return input, sourceStatus(err)
		}
	}
	if input.DocumentSetIDs, err = draftplan.ReadSets(sets, wanted, s.deps.Cfg.Foundry.Ontology.MaxDocumentSets); err != nil {
		return input, sourceStatus(err)
	}
	files, err := s.deps.DB.ListReadFoundryTableDocuments(ctx, ws, input.DocumentSetIDs)
	if err != nil {
		return input, status.Errorf(codes.Internal, "list table files: %v", err)
	}
	for _, f := range files {
		input.Documents = append(input.Documents, foundrymodel.OntologyGenerationDocument{ID: f.ID, SetID: f.SetID})
	}
	return input, nil
}

// checkDraftSize refuses a draft with nothing to read (no table, table file
// or text document) or more tables and files than
// foundry.ontology.max_tables.
func (s *Service) checkDraftSize(ctx context.Context, ws string, input foundrymodel.OntologyGenerationInput) error {
	tables := len(input.Tables) + len(input.Documents)
	if tables == 0 {
		text, err := s.deps.DB.CountReadableFoundryTextDocuments(ctx, ws, input.DocumentSetIDs)
		if err != nil {
			return status.Errorf(codes.Internal, "count documents: %v", err)
		}
		if text == 0 {
			return status.Error(codes.FailedPrecondition, "connect your data or upload documents first: a generation reads at least one synced table, "+
				"one CSV, TSV, JSON, JSONL or Parquet file that has been read, or one document set holding Markdown, MDX, text, a WebVTT transcript or a PDF whose text has been read")
		}
	}
	if limit := s.deps.Cfg.Foundry.Ontology.MaxTables; !limit.Allows(int64(tables)) {
		return status.Errorf(codes.InvalidArgument,
			"these connectors and sets have %d tables (%d synced, %d files) and one generation covers at most %d; choose fewer connectors or sets",
			tables, len(input.Tables), len(input.Documents), limit)
	}
	return nil
}

// continueGeneration queues a generation that goes on from from's
// stopped-early draft: the same sources, goal and title, the agent's turn
// carried on from its state with a fresh budget. The store takes that state
// from from as it queues the new one, so only one continue of it is ever
// planStepNotContinuable refuses continuing a plan step's stopped draft
// outside its plan.
const planStepNotContinuable = "this draft was a step of a subgraph plan, which only its plan continues: start a new plan or generate again"

// queued.
func (s *Service) continueGeneration(ctx context.Context, o *foundrymodel.FoundryOntology, from string, req *foundryv1.GenerateOntologyRequest) (*foundryv1.OntologyGenerationResponse, error) {
	if req.GetGoal() != "" || len(req.GetConnectorIds()) > 0 || len(req.GetDocumentSetIds()) > 0 || req.GetNoConnectors() ||
		len(req.GetEventSources()) > 0 || req.GetSample() != "" {
		return nil, status.Error(codes.InvalidArgument, "a continue reads what the generation it continues read: leave goal, connectors, sets, event sources and sample unset")
	}
	stopped, err := s.deps.DB.GetOntologyGeneration(ctx, o.ID, from)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "ontology generation not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "get ontology generation: %v", err)
	case !stopped.Continuable:
		return nil, status.Error(codes.FailedPrecondition, notContinuable)
	case stopped.Input.Plan != nil:
		// A plan step drafts one subgraph over the plan's head: only its
		// plan goes on from it (RunOntologyPlan's continue).
		return nil, status.Error(codes.FailedPrecondition, planStepNotContinuable)
	}
	gen := &foundrymodel.OntologyGeneration{ID: id.New(), WorkspaceID: o.WorkspaceID, OntologyID: o.ID, Goal: stopped.Goal, Input: stopped.Input}
	gen.Input.ContinueFrom, gen.Input.LoadWhenReady = stopped.ID, req.GetLoadWhenReady()
	if userID := actor(ctx).UserID; userID != "" {
		gen.RequestedByUserID = &userID
	}
	perHour := s.deps.Cfg.Foundry.Ontology.PerHour
	switch err := s.deps.DB.EnqueueOntologyGeneration(ctx, gen, perHour); {
	case errors.Is(err, foundrystore.ErrPlanLive):
		return nil, planLive(o.WorkspaceID)
	case errors.Is(err, foundrystore.ErrConflict):
		return nil, status.Error(codes.AlreadyExists, generationLive)
	case errors.Is(err, foundrystore.ErrLimitExceeded):
		return nil, status.Errorf(codes.ResourceExhausted, "a workspace may start %d ontology generations an hour; try again later", perHour)
	case errors.Is(err, foundrystore.ErrNotContinuable):
		return nil, status.Error(codes.FailedPrecondition, notContinuable)
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "ontology not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "queue ontology generation: %v", err)
	}
	if stopped.Title != nil {
		if err := s.deps.DB.SetOntologyGenerationTitle(ctx, gen.ID, *stopped.Title); err != nil {
			log.From(ctx).Warn("title ontology generation failed", "generation", gen.ID, "err", err)
		}
	}
	return s.ontologyGenerationResponse(ctx, o.ID, gen.ID, false)
}

func (s *Service) GetOntologyGeneration(ctx context.Context, req *foundryv1.GetOntologyGenerationRequest) (*foundryv1.OntologyGenerationResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	evidence := loadEvidence(ctx, o)
	gen, err := s.ontologyGeneration(ctx, o.ID, req.GetId())
	if err != nil {
		return nil, err
	}
	out := ontologyGenerationToProto(gen, evidence, s.deps.Cfg.Foundry.Ontology.AnswerWait())
	// Only this read says how many of the workspace's own are ahead of a
	// queued one. A count that fails leaves it unsaid; the generation is
	// still read.
	// With foundry.ontology.revision_lane, drafts and revisions are claimed
	// apart, so only those of its own lane are ahead of it.
	if gen.Status == foundrymodel.OntologyGenerationQueued {
		lane := foundrymodel.OntologyAnyLane
		if s.deps.Cfg.Foundry.Ontology.RevisionLane {
			lane = foundrymodel.OntologyDraftLane
			if gen.Input.Revise != nil {
				lane = foundrymodel.OntologyRevisionLane
			}
		}
		ahead, err := s.deps.DB.CountOntologyGenerationsAhead(ctx, gen, lane)
		if err != nil {
			log.From(ctx).Warn("count ontology generations ahead failed", "generation", gen.ID, "err", err)
		} else {
			count := int32(min(ahead, math.MaxInt32))
			out.QueueAhead = &count
		}
	}
	return &foundryv1.OntologyGenerationResponse{Generation: out}, nil
}

func (s *Service) ListOntologyGenerations(ctx context.Context, req *foundryv1.ListOntologyGenerationsRequest) (*foundryv1.ListOntologyGenerationsResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = defaultOntologyListLimit
	}
	gens, err := s.deps.DB.ListOntologyGenerations(ctx, o.ID, min(limit, maxOntologyListLimit))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list ontology generations: %v", err)
	}
	resp := &foundryv1.ListOntologyGenerationsResponse{}
	for _, gen := range gens {
		// Lists read no revision's result.
		resp.Generations = append(resp.Generations, ontologyGenerationToProto(gen, false, s.deps.Cfg.Foundry.Ontology.AnswerWait()))
	}
	return resp, nil
}

// AnswerOntologyGeneration answers the round of questions a generation
// waits on (needs_input), checked by agentquestion.Check, and queues it to carry on
// from the agent's session where it asked. It is authorized as
// GenerateOntology is: a first draft that loads once ready
// (load_when_ready) writes the ontology's database, so answering it needs
// the actor's query_write scope too. As it runs the model, it needs an AI
// provider (FOUNDRY_AI_NOT_CONFIGURED). One that isn't waiting, or stopped waiting
// as it was answered (answered, cancelled or answered with defaults
// meanwhile), or waits on another round than the request's, is
// FAILED_PRECONDITION; a request without a round is INVALID_ARGUMENT.
func (s *Service) AnswerOntologyGeneration(ctx context.Context, req *foundryv1.AnswerOntologyGenerationRequest) (*foundryv1.OntologyGenerationResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	switch {
	case req.GetId() == "":
		return nil, status.Error(codes.InvalidArgument, "id is required")
	case req.GetRound() < 1:
		return nil, status.Error(codes.InvalidArgument, "round is required: the generation's question_round the answers are for")
	}
	gen, err := s.deps.DB.GetOntologyGeneration(ctx, o.ID, req.GetId())
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "ontology generation not found")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get ontology generation: %v", err)
	}
	switch {
	case gen.Status != foundrymodel.OntologyGenerationNeedsInput:
		return nil, status.Error(codes.FailedPrecondition, "this generation isn't waiting for answers")
	case int(req.GetRound()) != gen.Questions.Round:
		return nil, status.Errorf(codes.FailedPrecondition,
			"these answers are for round %d of the agent's questions, and it waits on round %d: read its questions again", req.GetRound(), gen.Questions.Round)
	}
	if _, write := actor(ctx).Scope(o.WorkspaceID); gen.Input.LoadWhenReady && !write.Allows(o.ProjectID) {
		return nil, status.Error(codes.PermissionDenied,
			"this first draft is loaded into the ontology's database once drafted, which you can't write: ask someone who can to answer, or cancel it")
	}
	given := make([]agentquestion.Answer, 0, len(req.GetAnswers()))
	for _, a := range req.GetAnswers() {
		given = append(given, agentquestion.Answer{QuestionID: a.GetQuestionId(), Options: a.GetOptions(), Text: a.GetText()})
	}
	answers, err := agentquestion.Check(gen.Questions.Questions(), given, req.GetUseDefaults())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := s.requireAI(ctx, o.WorkspaceID); err != nil {
		return nil, err
	}
	if err := s.requireAllowance(ctx, o.WorkspaceID); err != nil {
		return nil, err
	}
	err = s.deps.DB.AnswerOntologyGeneration(ctx, o.ID, gen.ID, gen.Questions.DraftRev, answers)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Error(codes.FailedPrecondition, "this generation stopped waiting for answers: it was answered or cancelled meanwhile")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "answer ontology generation: %v", err)
	}
	return s.ontologyGenerationResponse(ctx, o.ID, gen.ID, loadEvidence(ctx, o))
}

// CancelOntologyGeneration ends a live generation (queued, running or
// waiting for answers) without a draft, so the ontology may generate again.
// It is authorized as GenerateOntology is. One that ended is
// FAILED_PRECONDITION.
func (s *Service) CancelOntologyGeneration(ctx context.Context, req *foundryv1.CancelOntologyGenerationRequest) (*foundryv1.OntologyGenerationResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	err = s.deps.DB.CancelOntologyGeneration(ctx, o.ID, req.GetId())
	if err != nil && !errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Errorf(codes.Internal, "cancel ontology generation: %v", err)
	}
	response, readErr := s.ontologyGenerationResponse(ctx, o.ID, req.GetId(), loadEvidence(ctx, o))
	if readErr != nil {
		return nil, readErr
	}
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, "this generation already ended")
	}
	return response, nil
}

// sourceStatus answers an error resolving a draft's sources: a source the
// draft can't read with its own code and words, anything else as Internal.
func sourceStatus(err error) error {
	var refused *draftplan.SourceError
	if errors.As(err, &refused) {
		return status.Error(refused.Code, refused.Message)
	}
	return status.Errorf(codes.Internal, "%v", err)
}

func (s *Service) ontologyGenerationResponse(ctx context.Context, ontologyID, generationID string, evidence bool) (*foundryv1.OntologyGenerationResponse, error) {
	gen, err := s.ontologyGeneration(ctx, ontologyID, generationID)
	if err != nil {
		return nil, err
	}
	return &foundryv1.OntologyGenerationResponse{Generation: ontologyGenerationToProto(gen, evidence, s.deps.Cfg.Foundry.Ontology.AnswerWait())}, nil
}

// ontologyGeneration reads one generation of an ontology, its failure a status.
func (s *Service) ontologyGeneration(ctx context.Context, ontologyID, generationID string) (*foundrymodel.OntologyGeneration, error) {
	gen, err := s.deps.DB.GetOntologyGeneration(ctx, ontologyID, generationID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "ontology generation not found")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get ontology generation: %v", err)
	}
	return gen, nil
}

var generationStatusToProto = map[foundrymodel.OntologyGenerationStatus]foundryv1.OntologyGenerationStatus{
	foundrymodel.OntologyGenerationQueued:     foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_QUEUED,
	foundrymodel.OntologyGenerationRunning:    foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_RUNNING,
	foundrymodel.OntologyGenerationSucceeded:  foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_SUCCEEDED,
	foundrymodel.OntologyGenerationFailed:     foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_FAILED,
	foundrymodel.OntologyGenerationNeedsInput: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT,
	foundrymodel.OntologyGenerationCancelled:  foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_CANCELLED,
}

var generationPhaseToProto = map[foundrymodel.OntologyGenerationPhase]foundryv1.OntologyGenerationPhase{
	foundrymodel.GenerationPreparing:    foundryv1.OntologyGenerationPhase_ONTOLOGY_GENERATION_PHASE_PREPARING,
	foundrymodel.GenerationWaiting:      foundryv1.OntologyGenerationPhase_ONTOLOGY_GENERATION_PHASE_WAITING,
	foundrymodel.GenerationReading:      foundryv1.OntologyGenerationPhase_ONTOLOGY_GENERATION_PHASE_READING,
	foundrymodel.GenerationCheckingKeys: foundryv1.OntologyGenerationPhase_ONTOLOGY_GENERATION_PHASE_CHECKING_KEYS,
	foundrymodel.GenerationWriting:      foundryv1.OntologyGenerationPhase_ONTOLOGY_GENERATION_PHASE_WRITING,
	foundrymodel.GenerationDryRun:       foundryv1.OntologyGenerationPhase_ONTOLOGY_GENERATION_PHASE_DRY_RUN,
	foundrymodel.GenerationPreviewing:   foundryv1.OntologyGenerationPhase_ONTOLOGY_GENERATION_PHASE_PREVIEWING,
	foundrymodel.GenerationEvaluating:   foundryv1.OntologyGenerationPhase_ONTOLOGY_GENERATION_PHASE_EVALUATING,
	foundrymodel.GenerationChecking:     foundryv1.OntologyGenerationPhase_ONTOLOGY_GENERATION_PHASE_CHECKING,
	foundrymodel.GenerationFinishing:    foundryv1.OntologyGenerationPhase_ONTOLOGY_GENERATION_PHASE_FINISHING,
}

var generationStopToProto = map[foundrymodel.OntologyGenerationStop]foundryv1.OntologyGenerationStop{
	foundrymodel.GenerationStopWall:       foundryv1.OntologyGenerationStop_ONTOLOGY_GENERATION_STOP_WALL,
	foundrymodel.GenerationStopSteps:      foundryv1.OntologyGenerationStop_ONTOLOGY_GENERATION_STOP_STEPS,
	foundrymodel.GenerationStopUSD:        foundryv1.OntologyGenerationStop_ONTOLOGY_GENERATION_STOP_USD,
	foundrymodel.GenerationStopContext:    foundryv1.OntologyGenerationStop_ONTOLOGY_GENERATION_STOP_CONTEXT,
	foundrymodel.GenerationStopPending:    foundryv1.OntologyGenerationStop_ONTOLOGY_GENERATION_STOP_PENDING,
	foundrymodel.GenerationStopModel:      foundryv1.OntologyGenerationStop_ONTOLOGY_GENERATION_STOP_MODEL,
	foundrymodel.GenerationStopUnfinished: foundryv1.OntologyGenerationStop_ONTOLOGY_GENERATION_STOP_UNFINISHED,
}

// ontologyGenerationToProto answers gen; without evidence (see loadEvidence),
// a revision's result is withheld, as it measures the ontology's load, but
// never a split's, which measures nothing. A plan's step names its plan,
// entry, mode and subgraph (none for an exports revision, whose title names
// it); a proposal its kind and, once made, its plan, and on a read of the
// one generation the agent's proposal as it wrote it. Its
// questions carry their answers once given; one waiting for them is
// answered with defaults answerWait after they were asked. The agent's
// session state never leaves.
func ontologyGenerationToProto(gen *foundrymodel.OntologyGeneration, evidence bool, answerWait time.Duration) *foundryv1.OntologyGeneration {
	out := &foundryv1.OntologyGeneration{
		Id: gen.ID, WorkspaceId: gen.WorkspaceID, OntologyId: gen.OntologyID, Status: generationStatusToProto[gen.Status],
		Attempts:      int32(gen.Attempts),
		BaseVersionId: gen.Input.BaseVersionID,
		Sample:        gen.Input.Sample,
		LoadWhenReady: gen.Input.LoadWhenReady,
		CreatedAt:     timestamppb.New(gen.CreatedAt), NextAttemptAt: timestamppb.New(gen.NextAttemptAt),
	}
	for _, t := range gen.Input.Tables {
		out.Tables = append(out.Tables, &foundryv1.OntologyGenerationTable{ConnectorId: t.ConnectorID, Table: t.Table})
	}
	out.DocumentSetIds = gen.Input.DocumentSetIDs
	for _, d := range gen.Input.Documents {
		out.Documents = append(out.Documents, &foundryv1.OntologyGenerationDocument{Id: d.ID, SetId: d.SetID})
	}
	if rev := gen.Input.Revise; rev != nil {
		out.Revision = &foundryv1.OntologyRevision{ParentVersionId: rev.ParentVersionID, DryRun: rev.DryRun, Split: rev.Split()}
		switch {
		case len(gen.ReviseResult) == 0:
		// A split's result measures no load: its findings are the plan's.
		case evidence || rev.Split():
			out.Revision.Result = &foundryv1.OntologyRevision_ResultJson{ResultJson: string(gen.ReviseResult)}
		default:
			out.Revision.Result = &foundryv1.OntologyRevision_ResultWithheld{ResultWithheld: true}
		}
	}
	for _, f := range []struct {
		src *string
		dst *string
	}{{gen.Goal, &out.Goal}, {gen.Title, &out.Title}, {gen.Error, &out.Error}, {gen.ResultVersionID, &out.ResultVersionId},
		{gen.Model, &out.Model}, {gen.RequestedByUserID, &out.RequestedByUserId}} {
		if f.src != nil {
			*f.dst = *f.src
		}
	}
	if gen.StartedAt != nil {
		out.StartedAt = timestamppb.New(*gen.StartedAt)
	}
	if gen.FinishedAt != nil {
		out.FinishedAt = timestamppb.New(*gen.FinishedAt)
	}
	out.Continuable, out.ContinuedFromGenerationId = gen.Continuable, gen.Input.ContinueFrom
	if step := gen.Input.Plan; step != nil {
		out.PlanStep = &foundryv1.OntologyGenerationPlanStep{PlanId: step.PlanID, Entry: int32(step.Entry), Mode: string(step.Mode)}
		if scope := gen.Input.Scope; scope != nil {
			out.PlanStep.Subgraph = scope.Subgraph
		}
	}
	if p := gen.Input.Propose; p != nil {
		out.Propose = &foundryv1.OntologyGenerationPropose{Kind: string(p.Kind), VersionId: p.VersionID}
		if gen.ProposedPlanID != nil {
			out.Propose.ProposedPlanId = *gen.ProposedPlanID
		}
	}
	// Lists leave the proposal out; one generation's read carries it.
	out.Proposal = string(gen.Proposal)
	if p := gen.Progress; p != nil {
		out.Progress = &foundryv1.OntologyGenerationProgress{
			Phase: generationPhaseToProto[p.Phase], Steps: int32(p.Steps), MaxSteps: int32(p.MaxSteps), Usd: p.USD, MaxUsd: p.MaxUSD,
			ElapsedSecs: int32(min(p.ElapsedSecs, math.MaxInt32)), MaxWallSecs: int32(min(p.MaxWallSecs, math.MaxInt32)),
			TablesRead: int32(p.TablesRead), Tables: int32(p.Tables), Continues: int32(p.Continues), MaxContinues: int32(p.MaxContinues),
			WrappingUp: p.WrappingUp, Stopped: generationStopToProto[p.Stopped], UpdatedAt: timestamppb.New(p.UpdatedAt),
			FailedCall: p.FailedCall,
		}
	}
	asked := gen.Questions
	if asked == nil {
		return out
	}
	out.AskedAt, out.QuestionRound = timestamppb.New(asked.AskedAt), int32(asked.Round)
	if gen.Status == foundrymodel.OntologyGenerationNeedsInput {
		out.AnswersDueAt = timestamppb.New(asked.AskedAt.Add(answerWait))
	}
	for _, q := range asked.Asked {
		shown := agentQuestionToProto(q.Question)
		question := &foundryv1.OntologyGenerationQuestion{
			Id: shown.GetId(), Header: shown.GetHeader(), Text: shown.GetText(), Options: shown.GetOptions(), Multiple: shown.GetMultiple(),
			Recommended: shown.GetRecommended(), Blocking: shown.GetBlocking(), Items: q.Items,
		}
		switch i := slices.IndexFunc(asked.Answers, func(a agentquestion.Answer) bool { return a.QuestionID == q.ID }); {
		case i < 0:
		case asked.Answers[i].Left:
			question.LeftToAgent = true
		default:
			question.Answer = agentAnswerToProto(asked.Answers[i])
		}
		out.Questions = append(out.Questions, question)
	}
	return out
}

// agentQuestionToProto is a question an agent asked, as the API shows it.
func agentQuestionToProto(q agentquestion.Question) *foundryv1.AgentQuestion {
	out := &foundryv1.AgentQuestion{Id: q.ID, Header: q.Header, Text: q.Text, Recommended: q.Recommended, Blocking: q.Blocking}
	if c := q.Choice; c != nil {
		out.Multiple = c.Multiple
		for _, o := range c.Options {
			out.Options = append(out.Options, &foundryv1.AgentQuestionOption{Label: o.Label, Description: o.Description})
		}
	}
	return out
}

// agentAnswerToProto is a person's answer, as the API shows it.
func agentAnswerToProto(a agentquestion.Answer) *foundryv1.AgentQuestionAnswer {
	return &foundryv1.AgentQuestionAnswer{QuestionId: a.QuestionID, Options: a.Options, Text: a.Text}
}
