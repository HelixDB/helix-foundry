package api

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

const (
	// maxQuestionChars bounds a question's text, in characters.
	maxQuestionChars = 4000
	// maxQuestionFocusBytes bounds the focus a question passes to the agent.
	maxQuestionFocusBytes = 4 << 10
	// foundryQuestionPageSize is how many questions a list returns at once.
	foundryQuestionPageSize = 50
	// foundryQuestionEventsPage is how many events one poll returns.
	foundryQuestionEventsPage = 200
	// maxRatingNoteChars bounds a rating's note, in characters.
	maxRatingNoteChars = 2000
)

// questionOrigins is where a question was asked by the kind of caller that
// asked it; any other caller's is unknown. A Founder turn's ask reaches the API
// as one of these, and Founder's worker marks it as its own once it returns
// (SetFoundryQuestionOrigin).
var questionOrigins = map[ports.Source]foundrymodel.FoundryQuestionOrigin{
	ports.SourceUser:    foundrymodel.FoundryQuestionOriginWeb,
	ports.SourceMCP:     foundrymodel.FoundryQuestionOriginMCP,
	ports.SourceGrantee: foundrymodel.FoundryQuestionOriginGrantee,
}

// AskFoundryQuestion queues a question of one of the ontology's loads; the
// foundry-ask-worker answers it. Authz has checked the caller may read the
// workspace and query the database.
//  1. The focus, when set, must be an entity by type and id, stored as
//     such. The same client token returns the question it queued.
//  2. The load (the current one when unset) must be ready or partial, and
//     the thread, when set, one of the ontology's.
//  3. The workspace's limits must allow it: questions asked in the last
//     hour, and what the month's questions settled plus this one's cap; and,
//     for a grantee, the same limits of its own.
//  4. Its scope, when sent, is stored as sent (none inherits the thread's,
//     which the ask worker resolves): auto and all whatever the version and
//     foundry.ontology.split_subgraphs; a pick only as checkScopePick allows,
//     against the version of the load it asks. The same client token returns
//     the question it queued only when sent the same scope.
//
// A local install with no AI provider refuses it (FOUNDRY_AI_NOT_CONFIGURED).
// With workflow_run_id (the MCP's use_case_run_id), the question is recorded
// under that open run of the ontology's use case (a workflow in the RPCs'
// names; trackedRun, checked before it is asked), once however often its
// client token asks it.
func (s *Service) AskFoundryQuestion(ctx context.Context, req *foundryv1.AskFoundryQuestionRequest) (*foundryv1.FoundryQuestionResponse, error) {
	run, err := s.trackedRun(ctx, req.GetWorkspaceId(), req.GetOntologyId(), req.GetWorkflowRunId())
	if err != nil {
		return nil, err
	}
	out, err := s.askFoundryQuestion(ctx, req)
	if err != nil {
		return nil, err
	}
	q := out.GetQuestion()
	s.track(ctx, run, &foundrymodel.FoundryWorkflowQuestion{LoadID: q.GetLoadId(), QuestionID: q.GetId()})
	return out, nil
}

func (s *Service) askFoundryQuestion(ctx context.Context, req *foundryv1.AskFoundryQuestionRequest) (*foundryv1.FoundryQuestionResponse, error) {
	question := strings.TrimSpace(req.GetQuestion())
	switch {
	case !clientTokenTaken(req.GetClientToken()):
		return nil, errClientToken
	case question == "" || !utf8.ValidString(question) || utf8.RuneCountInString(question) > maxQuestionChars:
		return nil, status.Errorf(codes.InvalidArgument, "question is required, at most %d characters", maxQuestionChars)
	}
	var focus json.RawMessage
	if raw := req.GetFocusJson(); raw != "" {
		if len(raw) > maxQuestionFocusBytes {
			return nil, status.Errorf(codes.InvalidArgument, "focus_json is at most %d bytes", maxQuestionFocusBytes)
		}
		ref, err := engine.ParseFocus(raw)
		if err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "focus_json: %v", err)
		}
		focus, _ = json.Marshal(ref) // strings and checked JSON: it can't fail
	}
	// A pick whose names aren't 1 to 16 distinct ones is refused here; one
	// naming what isn't a subgraph is refused once the version says which
	// are (checkScopePick), so the asker is told them.
	scope, scopeErr := questionScopeOf(req.GetScope())
	if errors.Is(scopeErr, errScopeNoMode) || errors.Is(scopeErr, foundrymodel.ErrScopePickNames) {
		return nil, status.Error(codes.InvalidArgument, scopeErr.Error())
	}
	var validAt *time.Time
	if day := req.GetValidAt(); day != "" {
		at, err := engine.ParseValidAt(day, time.Now())
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		validAt = &at
	}
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if err := s.requireAI(ctx, o.WorkspaceID); err != nil {
		return nil, err
	}
	token := req.GetClientToken()
	asker := questionsOf(ctx)
	existing, err := s.deps.DB.GetFoundryQuestionByClientToken(ctx, o.ID, token)
	switch {
	case err == nil && (existing.Question != question || !samePrincipal(asker, existing.Grantee) || !sameDay(existing.ValidAt, validAt) ||
		scopeErr != nil || !foundrymodel.SameQuestionScope(existing.Scope, scope)):
		return nil, status.Error(codes.InvalidArgument, "client_token was already used for another question")
	case err == nil:
		return s.foundryQuestionResponse(ctx, o.ID, existing.ID)
	case !errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Errorf(codes.Internal, "look up question: %v", err)
	}
	if err := s.requireAllowance(ctx, o.WorkspaceID); err != nil {
		return nil, err
	}
	loadID := req.GetLoadId()
	if granted, ok := granteeLoad(ctx); ok {
		// A grantee asks only the load its grants were checked against.
		if loadID != "" && loadID != granted.LoadID {
			return nil, status.Error(codes.NotFound, "load not found")
		}
		loadID = granted.LoadID
	}
	if loadID == "" {
		if o.CurrentLoadID == nil {
			return nil, status.Error(codes.FailedPrecondition, "the ontology has no load to ask yet; load a version first")
		}
		loadID = *o.CurrentLoadID
	}
	load, err := s.deps.DB.GetFoundryLoad(ctx, o.ID, loadID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound) || err == nil && load.Status == foundrymodel.FoundryLoadDeleted:
		return nil, status.Error(codes.NotFound, "load not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "get load: %v", err)
	case !load.Status.Servable():
		return nil, status.Error(codes.FailedPrecondition, "only a ready or partial load can be asked")
	}
	q := &foundrymodel.FoundryQuestion{
		ID: id.New(), WorkspaceID: o.WorkspaceID, OntologyID: o.ID, LoadID: load.ID, VersionID: load.VersionID, Question: question,
		Focus: focus, ValidAt: validAt, ClientToken: &token, MaxUSDMicros: s.deps.Cfg.Foundry.Ask.MaxMicros(),
		Origin: questionOrigins[actor(ctx).Source], Scope: scope,
	}
	q.ThreadID = q.ID
	if thread := req.GetThreadId(); thread != "" {
		first, err := s.deps.DB.GetFoundryQuestion(ctx, o.ID, thread)
		switch {
		case errors.Is(err, foundrystore.ErrNotFound) || err == nil && (first.ThreadID != first.ID || !samePrincipal(asker, first.Grantee)):
			return nil, status.Error(codes.NotFound, "thread not found")
		case err != nil:
			return nil, status.Errorf(codes.Internal, "get thread: %v", err)
		// A thread is asked as of one day, so its earlier answers are of it.
		case !sameDay(first.ValidAt, validAt):
			return nil, status.Error(codes.InvalidArgument,
				"a thread is asked as of one day: give its valid_at (empty for now)")
		}
		q.ThreadID = thread
	}
	if userID := actor(ctx).UserID; userID != "" {
		q.AskedByUserID = &userID
	}
	q.Grantee = asker
	// Of a load it holds only some of, what it holds now is what its answer can
	// say: the question reads only while its grants hold that.
	granted, isGrantee := granteeLoad(ctx)
	// A grantee's question reads through its grants (the worker sends their
	// visibility), and the engine reads nothing as of a time through grants.
	if isGrantee && validAt != nil {
		return nil, status.Error(codes.FailedPrecondition,
			"you read this load through grants, so it can't be asked as of a date; ask without valid_at")
	}
	if pick := req.GetScope().GetPick(); pick != nil {
		if err := s.checkScopePick(ctx, o.ID, load.VersionID, pick.GetSubgraphs(), scopeErr, isGrantee && granted.Partial); err != nil {
			return nil, err
		}
	}
	if isGrantee && granted.Partial {
		g, _ := access.GranteeFrom(ctx)
		part, err := s.granteePart(ctx, g, load.ID)
		if err != nil {
			return nil, err
		}
		seen := part.Inputs()
		q.Seen, q.SeenItems = &seen, part.Items
	}
	limits, err := s.foundryQuestionLimits(ctx, o.WorkspaceID, asker)
	if err != nil {
		return nil, err
	}
	var refusal foundrymodel.FoundryQuestionRefusal
	switch err := s.deps.DB.CreateFoundryQuestion(ctx, q, limits); {
	case errors.As(err, &refusal) && refusal.Budget:
		return nil, status.Error(codes.FailedPrecondition, refusal.Reason)
	case errors.As(err, &refusal):
		return nil, status.Error(codes.ResourceExhausted, refusal.Reason)
	case errors.Is(err, foundrystore.ErrConflict):
		// The same click again won the race.
		raced, lookupErr := s.deps.DB.GetFoundryQuestionByClientToken(ctx, o.ID, token)
		if lookupErr != nil || raced.Question != question || !samePrincipal(asker, raced.Grantee) || !sameDay(raced.ValidAt, validAt) ||
			!foundrymodel.SameQuestionScope(raced.Scope, scope) {
			return nil, status.Error(codes.InvalidArgument, "client_token was already used for another question")
		}
		return &foundryv1.FoundryQuestionResponse{Question: foundryQuestionToProto(raced)}, nil
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "workspace not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "queue question: %v", err)
	}
	return s.foundryQuestionResponse(ctx, o.ID, q.ID)
}

// errScopeNoMode refuses a scope sent with none of its modes, which would
// read as neither inheriting the thread's nor any scope.
var errScopeNoMode = errors.New(`scope is one of auto, pick and all; leave it out to keep the thread's`)

// questionScopeOf is the scope a question is sent, as it is stored: nil for
// none, ScopeAuto, ScopeAll, or the pick NewScopePick makes of its names, with
// NewScopePick's error. A scope sent with no mode is errScopeNoMode.
func questionScopeOf(sent *foundryv1.FoundryQuestionScope) (foundrymodel.QuestionScope, error) {
	switch mode := sent.GetMode().(type) {
	case *foundryv1.FoundryQuestionScope_Auto_:
		return foundrymodel.ScopeAuto{}, nil
	case *foundryv1.FoundryQuestionScope_All_:
		return foundrymodel.ScopeAll{}, nil
	case *foundryv1.FoundryQuestionScope_Pick_:
		return foundrymodel.NewScopePick(mode.Pick.GetSubgraphs())
	}
	if sent != nil {
		return nil, errScopeNoMode
	}
	return nil, nil
}

// checkScopePick refuses a pick of names a question of the ontology's
// version versionID can't be asked with, in this order:
//   - where choosing subgraphs is off (foundry.ontology.split_subgraphs);
//   - to a grantee holding part of the load (partial) that its subgraph
//     grants tell no subgraph of (granteeVersionSubgraphs), in one answer whatever
//     it names, so a pick never probes for the names of subgraphs of what
//     it doesn't hold: it asks with auto or all;
//   - on a version without subgraphs;
//   - naming one the version doesn't declare, listing those it does (a
//     grantee holding the whole load reads the same version's);
//   - for a partial grantee told of some, naming one it isn't told of, in
//     the same words whether the version declares it or not.
//
// pickErr is NewScopePick's for names, past its count, which the API has
// already refused: a name no subgraph may have is one the version lacks, so
// it is refused in the version's words.
func (s *Service) checkScopePick(ctx context.Context, ontologyID, versionID string, names []string, pickErr error, partial bool) error {
	if !s.deps.Cfg.Foundry.Ontology.SplitSubgraphs {
		return status.Error(codes.FailedPrecondition, "choosing subgraphs isn't on for this workspace")
	}
	subgraphs, err := s.deps.DB.GetOntologyVersionSubgraphs(ctx, ontologyID, versionID)
	if err != nil {
		return status.Errorf(codes.Internal, "get the load's version's subgraphs: %v", err)
	}
	if partial {
		told, err := s.granteeVersionSubgraphs(ctx, ontologyID, subgraphs)
		if err != nil {
			return err
		}
		if len(told) == 0 {
			return status.Error(codes.InvalidArgument,
				"you can ask about every subgraph you can read, or all of them; picking isn't offered with partial access")
		}
		readable := func(name string) bool {
			return slices.ContainsFunc(told, func(sg foundrymodel.OntologyVersionSubgraph) bool { return sg.Name == name })
		}
		if i := slices.IndexFunc(names, func(name string) bool { return !readable(name) }); i >= 0 {
			return status.Errorf(codes.InvalidArgument, "scope.pick names `%s`, which is not a subgraph of this ontology you can read", names[i])
		}
	}
	if len(subgraphs) == 0 {
		return status.Error(codes.InvalidArgument, "this ontology's version has no subgraphs to pick from")
	}
	declared := make([]string, len(subgraphs))
	for i, sg := range subgraphs {
		declared[i] = sg.Name
	}
	if i := slices.IndexFunc(names, func(name string) bool { return !slices.Contains(declared, name) }); i >= 0 {
		return status.Errorf(codes.InvalidArgument, "scope.pick names `%s`; this version's subgraphs are %s", names[i], strings.Join(declared, ", "))
	}
	if pickErr != nil {
		return status.Error(codes.InvalidArgument, pickErr.Error())
	}
	return nil
}

// questionScopeToProto is scope as the API answers it; nil for none.
func questionScopeToProto(scope foundrymodel.QuestionScope) *foundryv1.FoundryQuestionScope {
	switch scope := scope.(type) {
	case foundrymodel.ScopeAuto:
		return &foundryv1.FoundryQuestionScope{Mode: &foundryv1.FoundryQuestionScope_Auto_{Auto: &foundryv1.FoundryQuestionScope_Auto{}}}
	case foundrymodel.ScopeAll:
		return &foundryv1.FoundryQuestionScope{Mode: &foundryv1.FoundryQuestionScope_All_{All: &foundryv1.FoundryQuestionScope_All{}}}
	case foundrymodel.ScopePick:
		return &foundryv1.FoundryQuestionScope{Mode: &foundryv1.FoundryQuestionScope_Pick_{
			Pick: &foundryv1.FoundryQuestionScope_Pick{Subgraphs: scope.Subgraphs()}}}
	}
	return nil
}

// foundryQuestionLimits are foundry.ask's limits this month on workspaceID's
// questions asked by asker (nil: the host's caller), whose money binds no
// question while they run on a model priced free. A grantee's own are a
// part of the workspace's, so no one of them spends it all; but the bot of
// the workspace's Slack install in bot mode, which a whole Slack workspace
// asks through, has the workspace's, its spend counted in the workspace's
// as any grantee's.
func (s *Service) foundryQuestionLimits(ctx context.Context, workspaceID string, asker *access.Principal) (foundrymodel.FoundryQuestionLimits, error) {
	now := time.Now().UTC()
	a := s.deps.Cfg.FoundryAt(now).Ask
	limits := foundrymodel.FoundryQuestionLimits{
		Since: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), CapMicros: a.MonthlyMicros(),
		PerHour: a.PerHour, Running: a.MaxRunning, GranteePerHour: a.GranteePerHour, GranteeCapMicros: a.GranteeMonthlyMicros(),
		// On a model priced free the money binds nothing, as ListFoundryQuestions says.
		Unmetered: (&ai.Resolver{DB: s.deps.DB, Deployment: s.deps.AI}).AskFree,
	}
	if asker == nil || asker.Kind != access.PrincipalServiceCredential {
		return limits, nil
	}
	switch _, err := s.deps.DB.FoundrySlackBotScope(ctx, workspaceID, asker.ID); {
	case errors.Is(err, foundrystore.ErrNotFound):
	case err != nil:
		return limits, status.Errorf(codes.Internal, "read the Slack install: %v", err)
	default:
		limits.GranteePerHour, limits.GranteeCapMicros = limits.PerHour, limits.CapMicros
	}
	return limits, nil
}

func (s *Service) GetFoundryQuestion(ctx context.Context, req *foundryv1.GetFoundryQuestionRequest) (*foundryv1.FoundryQuestionResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	return s.foundryQuestionResponse(ctx, o.ID, req.GetId())
}

// ListFoundryQuestions returns the ontology's questions, or one thread's,
// newest first, with the workspace's questions budget this month, unmetered
// while its questions run on a model priced free (ai.Resolver.AskFree): a
// setting that can't be read is logged and reads as metered, as before. Their
// results leave out the queries' outputs, which a page of answers doesn't
// need and which can run to 512 KiB an answer: GetFoundryQuestion returns a
// question's whole result, for its visuals.
func (s *Service) ListFoundryQuestions(ctx context.Context, req *foundryv1.ListFoundryQuestionsRequest) (*foundryv1.ListFoundryQuestionsResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	questions, next, err := s.deps.DB.ListFoundryQuestions(ctx, o.ID, req.GetThreadId(), req.GetPageToken(), foundryQuestionPageSize, questionsOf(ctx))
	switch {
	case errors.Is(err, foundrystore.ErrInvalidPageToken):
		return nil, status.Error(codes.InvalidArgument, "page_token is not one this list returned")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "list questions: %v", err)
	}
	asker := questionsOf(ctx)
	limits, err := s.foundryQuestionLimits(ctx, o.WorkspaceID, asker)
	if err != nil {
		return nil, err
	}
	budget, hourly := limits.CapMicros, limits.PerHour
	var spend foundrymodel.FoundryQuestionSpend
	if asker != nil {
		// A grantee's budget is its own; what the workspace spends isn't its to see.
		budget, hourly = limits.GranteeCapMicros, limits.GranteePerHour
		spend, err = s.deps.DB.SumFoundryGranteeQuestionSpend(ctx, o.WorkspaceID, *asker, limits.Since)
		if err == nil {
			questions, err = s.readableQuestions(ctx, questions)
		}
	} else {
		spend, err = s.deps.DB.SumFoundryQuestionSpend(ctx, o.WorkspaceID, limits.Since)
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "sum questions spend: %v", err)
	}
	unmetered, err := (&ai.Resolver{DB: s.deps.DB, Deployment: s.deps.AI}).AskFree(ctx, o.WorkspaceID)
	if err != nil {
		log.From(ctx).Warn("read whether the workspace's questions are priced; listing them as metered", "workspace", o.WorkspaceID, "err", err)
	}
	a := s.deps.Cfg.Foundry.Ask
	// Priced free, or with no cap of the workspace's nor of a grantee's own, no
	// monthly budget binds the questions, which unmetered says; 0 an hour is no
	// hourly limit. A grantee only the workspace's month binds reads a month of
	// 0, metered: what the workspace may spend isn't its to see.
	unmetered = unmetered || budget == foundrymodel.NoCap && limits.CapMicros == foundrymodel.NoCap
	resp := &foundryv1.ListFoundryQuestionsResponse{NextPageToken: next, Budget: &foundryv1.FoundryQuestionBudget{
		MonthlyUsdMicros: int64(max(budget, 0)), SpentUsdMicros: spend.SpentMicros, ReservedUsdMicros: spend.ReservedMicros,
		QuestionUsdMicros: a.MaxMicros(), MaxSteps: int32(a.MaxSteps), MaxWallSecs: int32(a.MaxWallSecs),
		ConcurrentLimit: int32(limits.Running), HourlyLimit: int32(max(hourly, 0)), Unmetered: unmetered,
	}}
	for _, q := range questions {
		listed := *q
		listed.Result = engine.WithoutOutputs(q.Result)
		resp.Questions = append(resp.Questions, foundryQuestionToProto(&listed))
	}
	if err := s.withMyRatings(ctx, resp.Questions); err != nil {
		return nil, err
	}
	return resp, nil
}

// ListFoundryQuestionEvents returns a question's events after after_seq, with
// its status read first: a status that ended means every event was stored
// before it, so polling until the events reach last_seq misses none.
func (s *Service) ListFoundryQuestionEvents(ctx context.Context, req *foundryv1.ListFoundryQuestionEventsRequest) (*foundryv1.ListFoundryQuestionEventsResponse, error) {
	if req.GetAfterSeq() < 0 {
		return nil, status.Error(codes.InvalidArgument, "after_seq must not be negative")
	}
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	q, err := s.foundryQuestion(ctx, o.ID, req.GetId())
	if err != nil {
		return nil, err
	}
	events, err := s.deps.DB.ListFoundryQuestionEvents(ctx, q.ID, int(req.GetAfterSeq()), foundryQuestionEventsPage)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list question events: %v", err)
	}
	resp := &foundryv1.ListFoundryQuestionEventsResponse{Status: string(q.Status), LastSeq: int32(q.LastSeq)}
	for _, e := range events {
		resp.Events = append(resp.Events, &foundryv1.FoundryQuestionEvent{
			Seq: int32(e.Seq), EventJson: string(e.Event), CreatedAt: timestamppb.New(e.CreatedAt),
		})
	}
	return resp, nil
}

// CancelFoundryQuestion ends a queued or running question; its attempt stops
// at its next write.
func (s *Service) CancelFoundryQuestion(ctx context.Context, req *foundryv1.CancelFoundryQuestionRequest) (*foundryv1.FoundryQuestionResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if questionsOf(ctx) != nil {
		if _, err := s.foundryQuestion(ctx, o.ID, req.GetId()); err != nil {
			return nil, err
		}
	}
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	q, err := s.deps.DB.CancelFoundryQuestion(ctx, o.ID, req.GetId())
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "question not found")
	case errors.Is(err, foundrystore.ErrConflict):
		return nil, status.Error(codes.FailedPrecondition, "the question already ended")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "cancel question: %v", err)
	}
	return &foundryv1.FoundryQuestionResponse{Question: foundryQuestionToProto(q)}, nil
}

// RateFoundryQuestion stores the caller's grade of an answered or
// cannot_answer question they may see, 1 to 5 with an optional note,
// replacing the one they gave it before, and returns the question with it.
// Only a person rates: a call with no user (a service key) is refused.
func (s *Service) RateFoundryQuestion(ctx context.Context, req *foundryv1.RateFoundryQuestionRequest) (*foundryv1.FoundryQuestionResponse, error) {
	grade, err := foundrymodel.NewQuestionGrade(req.GetRating())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	note := strings.TrimSpace(req.GetNote())
	if !utf8.ValidString(note) || utf8.RuneCountInString(note) > maxRatingNoteChars {
		return nil, status.Errorf(codes.InvalidArgument, "note is at most %d characters", maxRatingNoteChars)
	}
	userID := actor(ctx).UserID
	if userID == "" {
		return nil, status.Error(codes.InvalidArgument, "only a person can rate an answer")
	}
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	q, err := s.foundryQuestion(ctx, o.ID, req.GetId())
	if err != nil {
		return nil, err
	}
	if !q.Status.Rateable() {
		return nil, status.Error(codes.FailedPrecondition, "only an answer can be rated: the question hasn't been answered")
	}
	rated, err := s.deps.DB.RateFoundryQuestion(ctx, foundrymodel.FoundryQuestionRating{QuestionID: q.ID, UserID: userID, Grade: grade, Note: note})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "rate question: %v", err)
	}
	out := foundryQuestionToProto(q)
	out.MyRating = ratingToProto(rated)
	return &foundryv1.FoundryQuestionResponse{Question: out}, nil
}

// withMyRatings adds the caller's own ratings to questions, when the caller
// is a person.
func (s *Service) withMyRatings(ctx context.Context, questions []*foundryv1.FoundryQuestion) error {
	userID := actor(ctx).UserID
	if userID == "" || len(questions) == 0 {
		return nil
	}
	ids := make([]string, len(questions))
	for i, q := range questions {
		ids[i] = q.GetId()
	}
	ratings, err := s.deps.DB.ListFoundryQuestionRatings(ctx, userID, ids)
	if err != nil {
		return status.Errorf(codes.Internal, "list ratings: %v", err)
	}
	for _, q := range questions {
		if r, ok := ratings[q.GetId()]; ok {
			q.MyRating = ratingToProto(r)
		}
	}
	return nil
}

func ratingToProto(r foundrymodel.FoundryQuestionRating) *foundryv1.FoundryQuestionRating {
	return &foundryv1.FoundryQuestionRating{Rating: r.Grade.Int(), Note: r.Note, RatedAt: timestamppb.New(r.RatedAt)}
}

func (s *Service) foundryQuestion(ctx context.Context, ontologyID, id string) (*foundrymodel.FoundryQuestion, error) {
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	q, err := s.deps.DB.GetFoundryQuestion(ctx, ontologyID, id)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound) || err == nil && !samePrincipal(questionsOf(ctx), q.Grantee):
		return nil, status.Error(codes.NotFound, "question not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "get question: %v", err)
	}
	readable, err := s.readableQuestions(ctx, []*foundrymodel.FoundryQuestion{q})
	switch {
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read the question's load: %v", err)
	case len(readable) == 0:
		return nil, status.Error(codes.NotFound, "question not found")
	}
	return q, nil
}

// readableQuestions keeps, for a grantee, the questions on loads its grants
// cover now: an answer says what its load held, so it reads only while that
// load does, whichever load is current. One that read only part of its load
// (Seen) reads while its grants keep that part and every item of an
// audienced source its documents were of (SeenItems) is still shared with
// the grantee (access.Grants.Keeps): removed from the Slack channel it read,
// they no longer read its answer. The host's caller keeps them all.
func (s *Service) readableQuestions(ctx context.Context, questions []*foundrymodel.FoundryQuestion) ([]*foundrymodel.FoundryQuestion, error) {
	g, ok := access.GranteeFrom(ctx)
	if !ok || len(questions) == 0 {
		return questions, nil
	}
	grants, err := s.grantsOf(ctx, g)
	if err != nil {
		return nil, err
	}
	loadIDs := make([]string, len(questions))
	for i, q := range questions {
		loadIDs[i] = q.LoadID
	}
	slices.Sort(loadIDs)
	loads, err := s.deps.DB.ListFoundryLoadInputs(ctx, g.WorkspaceID, slices.Compact(loadIDs))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(questions), func(q *foundrymodel.FoundryQuestion) bool {
		l, held := loads[q.LoadID]
		switch {
		case !held:
			return true
		case q.Seen != nil:
			// It read only part of the load: that part, and the channels its
			// documents were of, are what it says.
			return !grants.Keeps(*q.Seen, q.SeenItems)
		default:
			return !grants.Covers(l.Inputs)
		}
	}), nil
}

// questionsOf is whose questions the call may see and add to: a grantee's
// or a reader's own only, or, for the host's caller (nil), every question.
// A reader's question reads the whole load (the worker reads its scope).
func questionsOf(ctx context.Context) *access.Principal {
	p, ok := access.PrincipalFrom(ctx)
	if !ok {
		return nil
	}
	return &p
}

// samePrincipal reports whether a question asked by asked is one the caller
// whose questions are those of mine may see: any, for the host's caller.
func samePrincipal(mine, asked *access.Principal) bool {
	return mine == nil || asked != nil && *asked == *mine
}

// sameDay reports whether two questions are asked as of the same day, or both
// as of when they were asked.
func sameDay(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

func (s *Service) foundryQuestionResponse(ctx context.Context, ontologyID, id string) (*foundryv1.FoundryQuestionResponse, error) {
	q, err := s.foundryQuestion(ctx, ontologyID, id)
	if err != nil {
		return nil, err
	}
	out := foundryQuestionToProto(q)
	if err := s.withMyRatings(ctx, []*foundryv1.FoundryQuestion{out}); err != nil {
		return nil, err
	}
	return &foundryv1.FoundryQuestionResponse{Question: out}, nil
}

func foundryQuestionToProto(q *foundrymodel.FoundryQuestion) *foundryv1.FoundryQuestion {
	out := &foundryv1.FoundryQuestion{
		Id: q.ID, LoadId: q.LoadID, VersionId: q.VersionID, ThreadId: q.ThreadID, Question: q.Question, FocusJson: string(q.Focus),
		Status: string(q.Status), ResultJson: string(q.Result), UsdMicros: q.Spend.USDMicros, LastSeq: int32(q.LastSeq),
		Attempts: int32(q.Attempts), ReservedMicros: q.ReservedMicros, CreatedAt: timestamppb.New(q.CreatedAt),
		Scope: questionScopeToProto(q.Scope),
	}
	if q.Error != nil {
		out.Error = *q.Error
	}
	if q.ValidAt != nil {
		out.ValidAt = q.ValidAt.UTC().Format(time.DateOnly)
	}
	if q.AskedByUserID != nil {
		out.AskedByUserId = *q.AskedByUserID
	}
	if q.StartedAt != nil {
		out.StartedAt = timestamppb.New(*q.StartedAt)
	}
	if q.FinishedAt != nil {
		out.FinishedAt = timestamppb.New(*q.FinishedAt)
	}
	return out
}
