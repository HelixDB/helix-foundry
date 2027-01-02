package api

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	foundryagent "github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/automation"
	"github.com/helixdb/helix-foundry/backend/gmail/gmaildraft"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/integration"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// The Assistant's routes (foundry.agent). Every thread, turn and action is its
// principal's own (a person's, or a Slack install's bot's): another's answers
// NotFound, as one that doesn't exist.

const (
	// maxAgentMessageChars bounds a message's text, in characters.
	maxAgentMessageChars = 4000
	// agentThreadPage is how many threads a list returns at once.
	agentThreadPage = 50
	// agentThreadTurns is how many of its newest turns a thread returns.
	agentThreadTurns = 100
	// agentEventsPage is how many events one poll returns.
	agentEventsPage = 200
	// maxAgentModelChars bounds a picked model's name, as its column does.
	maxAgentModelChars = 128
)

// agentEfforts are the efforts a message may pick, as the API names them
// and the store keeps them; UNSPECIFIED is no pick.
var agentEfforts = map[foundryv1.FoundryAgentEffort]foundrymodel.FoundryAgentEffort{
	foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_UNSPECIFIED: foundrymodel.FoundryAgentEffortDefault,
	foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_LOW:         foundrymodel.FoundryAgentEffortLow,
	foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_MEDIUM:      foundrymodel.FoundryAgentEffortMedium,
	foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_HIGH:        foundrymodel.FoundryAgentEffortHigh,
}

// llmEfforts are the efforts the model calls take, as the API names them.
var llmEfforts = map[llm.Effort]foundryv1.FoundryAgentEffort{
	llm.EffortLow:    foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_LOW,
	llm.EffortMedium: foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_MEDIUM,
	llm.EffortHigh:   foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_HIGH,
}

// agentIDPattern is an id a page context may name.
var agentIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// reviewCardIDPattern is a review card's id as the API writes it.
var reviewCardIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// agentPrincipal is whom the call is for: a person signed in
// (foundrymodel.AgentPerson), never a key, an agent, or a person the host
// sent on as a grantee (SourceGrantee: one the host's own check refused, who
// may not be restricted here at all), a restricted member being a person
// narrowed by the access check and the turn's Reach; or the bot of
// workspaceID's live Slack install in bot mode (foundrymodel.AgentBot): a
// SourceGrantee service credential the store names as that bot: a reader of
// the whole workspace (access.Reader) or a grantee narrowed to its source
// grants, as its scope says. Off, the Assistant is
// FAILED_PRECONDITION, reason FOUNDRY_AGENT_DISABLED.
func (s *Service) agentPrincipal(ctx context.Context, workspaceID string) (foundrymodel.FoundryAgentPrincipal, error) {
	if !s.deps.Cfg.Foundry.Agent.Enabled {
		return nil, foundryPrecondition(workspaceID, "FOUNDRY_AGENT_DISABLED", "Founder isn't available here")
	}
	a := actor(ctx)
	switch {
	case a.Source == ports.SourceUser && a.UserID != "" && a.ServiceCredentialID == "":
		return foundrymodel.AgentPerson{UserID: a.UserID}, nil
	case a.Source == ports.SourceGrantee && a.ServiceCredentialID != "" && a.UserID == "" && workspaceID != "":
		switch _, err := s.deps.DB.FoundrySlackBotScope(ctx, workspaceID, a.ServiceCredentialID); {
		case err == nil:
			return foundrymodel.AgentBot{CredentialID: a.ServiceCredentialID}, nil
		case !errors.Is(err, foundrystore.ErrNotFound):
			return nil, status.Errorf(codes.Internal, "read the Slack install: %v", err)
		}
	}
	return nil, status.Error(codes.PermissionDenied, "Founder answers people signed in to Foundry, and a Slack install's bot")
}

// agentUser is the person the call is for, as agentPrincipal, for what only
// a person does: run, prepare again or dismiss their actions (an owner or
// admin runs a bot's proposal as themselves, in Slack), and choose where
// Founder runs.
func (s *Service) agentUser(ctx context.Context, workspaceID string) (string, error) {
	p, err := s.agentPrincipal(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	person, ok := p.(foundrymodel.AgentPerson)
	if !ok {
		return "", status.Error(codes.PermissionDenied, "a Slack install's bot doesn't run, dismiss or prepare actions: an owner or admin does, in Slack")
	}
	return person.UserID, nil
}

// agentRefusal is a refusal of the Assistant's rules as the API answers it;
// false when err is none.
func agentRefusal(workspaceID string, err error) (error, bool) {
	var r foundrymodel.FoundryAgentRefusal
	if !errors.As(err, &r) {
		return nil, false
	}
	reason := map[foundrymodel.FoundryAgentRefusalReason]string{
		foundrymodel.FoundryAgentThreadBusy:   "FOUNDRY_AGENT_THREAD_BUSY",
		foundrymodel.FoundryAgentBudget:       "FOUNDRY_AGENT_BUDGET",
		foundrymodel.FoundryAgentTooManyCards: "FOUNDRY_AGENT_TOO_MANY_ACTIONS",
		foundrymodel.FoundryAgentNotPrepared:  "FOUNDRY_AGENT_ACTION_NOT_PREPARED",
		foundrymodel.FoundryAgentChanged:      "FOUNDRY_AGENT_ACTION_CHANGED",
		foundrymodel.FoundryAgentExpired:      "FOUNDRY_AGENT_ACTION_EXPIRED",
		// The answers are to questions no longer open.
		foundrymodel.FoundryAgentQuestionsClosed: "FOUNDRY_AGENT_QUESTIONS_CLOSED",
		// The thread's queue holds as many held messages as it may.
		foundrymodel.FoundryAgentQueueFull: "FOUNDRY_AGENT_QUEUE_FULL",
		// An edit of a turn that no longer waits held.
		foundrymodel.FoundryAgentTurnNotHeld: "FOUNDRY_AGENT_TURN_NOT_HELD",
		// A channel's turn in a thread that searched someone's own Slack.
		foundrymodel.FoundryAgentSlackSearched: "FOUNDRY_AGENT_THREAD_SLACK_SEARCHED",
		// A Slack turn in a thread that read someone's own Gmail.
		foundrymodel.FoundryAgentMailRead: "FOUNDRY_AGENT_THREAD_MAIL_READ",
		// A message brings an older version of an email Founder drafted.
		foundrymodel.FoundryAgentDraftChanged: "FOUNDRY_GMAIL_DRAFT_CHANGED",
	}[r.Reason]
	if r.Reason == foundrymodel.FoundryAgentPerHour {
		return status.Error(codes.ResourceExhausted, r.Detail), true
	}
	return foundryPrecondition(workspaceID, reason, r.Detail), true
}

// SendFoundryAgentMessage queues a person's message in their thread, or a new
// one, which takes the workspace's runtime (agentThreadRuntime), or their
// answers to the questions their thread's newest turn asked them, checked by
// agentquestion.Check, opened by an answers event. Answers to a relayed
// generation's questions are sent to it first, as the person
// (foundryagent.SendAnswers), while it still waits on that round
// (FOUNDRY_AGENT_QUESTIONS_CLOSED once it doesn't). Answers to Google's own
// questions about the person's mail (Asked.Gmail) are the person's alone, on
// the site, each a value it offers; the worker has them, once, and the turn
// and its event hold none. The same client token
// returns the turn it queued. A message on the site to a busy thread is held
// (the store's CreateFoundryAgentTurn), at most 5 a thread
// (FOUNDRY_AGENT_QUEUE_FULL). One that brings the thread's open emails as
// their person left them (gmailDraftEdits) keeps those with it. A thread a
// helper runs is refused while no
// helper that runs it is online; one Foundry's worker runs, while the
// workspace's model can't run. A grantee's page context keeps only what its
// grants show (granteePage), and it relays no generation's answers: an owner
// or admin answers a draft. A Slack install's bot is such a grantee, or a
// reader of the whole workspace whose threads hold no grants as a member's
// don't; its threads always run on Foundry's worker, within
// foundry.slack.bot.per_hour, and it relays no answers either.
func (s *Service) SendFoundryAgentMessage(ctx context.Context, req *foundryv1.SendFoundryAgentMessageRequest) (*foundryv1.FoundryAgentTurnResponse, error) {
	ws := req.GetWorkspaceId()
	principal, err := s.agentPrincipal(ctx, ws)
	if err != nil {
		return nil, err
	}
	g, grantee := access.GranteeFrom(ctx)
	token := req.GetClientToken()
	page := foundryagent.PageContext{OntologyID: req.GetPageContext().GetOntologyId(), LoadID: req.GetPageContext().GetLoadId(),
		DashboardID: req.GetPageContext().GetDashboardId(), NewAutomation: req.GetPageContext().GetNewAutomation(),
		ReviewCardID: req.GetPageContext().GetReviewCardId()}
	// A browser's zone Go's database lacks is dropped: the Assistant asks then.
	if _, err := automation.Zone(req.GetPageContext().GetTimeZone()); err == nil {
		page.TimeZone = req.GetPageContext().GetTimeZone()
	}
	switch {
	case !clientTokenTaken(token):
		return nil, errClientToken
	case req.GetThreadId() != "" && !agentIDPattern.MatchString(req.GetThreadId()):
		return nil, status.Error(codes.InvalidArgument, "thread_id is malformed")
	case page.OntologyID != "" && !agentIDPattern.MatchString(page.OntologyID), page.LoadID != "" && !agentIDPattern.MatchString(page.LoadID),
		page.LoadID != "" && page.OntologyID == "", page.DashboardID != "" && !agentIDPattern.MatchString(page.DashboardID):
		return nil, status.Error(codes.InvalidArgument, "page_context names a load of an ontology, or a dashboard, by their ids")
	case page.ReviewCardID != "" && (page.OntologyID == "" || !reviewCardIDPattern.MatchString(page.ReviewCardID)):
		return nil, status.Error(codes.InvalidArgument, "page_context names a review card by its 64 lowercase hexadecimal characters, with its ontology")
	}
	if grantee {
		if page, err = s.granteePage(ctx, g, page); err != nil {
			return nil, err
		}
	}
	t := &foundrymodel.FoundryAgentTurn{
		ID: id.New(), WorkspaceID: ws, ThreadID: req.GetThreadId(), Principal: principal, ClientToken: &token, MaxUSDMicros: s.deps.Cfg.Foundry.Agent.MaxMicros(),
	}
	// Where its person reads it only narrows the turn, so any caller sets it.
	switch req.GetSurface() {
	case foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_UNSPECIFIED:
		t.Surface = foundrymodel.FoundryAgentSurfaceSite
	case foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_SLACK:
		t.Surface = foundrymodel.FoundryAgentSurfaceSlack
	default:
		return nil, status.Error(codes.InvalidArgument, "surface is unspecified (Foundry's site) or slack")
	}
	// A turn that only reads and asks only narrows it too.
	t.ReadOnly = req.GetReadOnly()
	// The pick changes no setting, so anyone who sends picks: checked
	// against what the thread's runtime offers once it is known.
	effort, ok := agentEfforts[req.GetEffort()]
	switch {
	case !ok:
		return nil, status.Error(codes.InvalidArgument, "effort is unspecified, low, medium or high")
	case len(req.GetModel()) > maxAgentModelChars || !utf8.ValidString(req.GetModel()):
		return nil, status.Errorf(codes.InvalidArgument, "model is a model's id, at most %d characters", maxAgentModelChars)
	}
	t.Model, t.Effort = req.GetModel(), effort
	// Who in Slack asked reaches only the caller's own Slack token, which
	// Founder's search opens only while that Slack user's full link names
	// the turn's person (agent.offeredSlackSearch).
	switch slackUser := req.GetSlackUserId(); {
	case slackUser == "" && req.GetSlackPrivate():
		return nil, status.Error(codes.InvalidArgument, "slack_private comes with slack_user_id")
	case slackUser == "":
	case t.Surface != foundrymodel.FoundryAgentSurfaceSlack || !foundrymodel.ValidSlackID(slackUser):
		return nil, status.Error(codes.InvalidArgument, "slack_user_id is a Slack user's id, on a Slack turn only")
	default:
		t.Slack = &foundrymodel.FoundryAgentTurnSlack{UserID: slackUser, Private: req.GetSlackPrivate()}
	}
	if t.GmailDrafts, err = s.gmailDraftEdits(ctx, req); err != nil {
		return nil, err
	}
	var first json.RawMessage
	// answered is the turn the answers answer, and choices the person's
	// answers to Google, when it was Google that asked.
	var answered *foundrymodel.FoundryAgentTurn
	var choices []agentquestion.Answer
	switch input := req.GetInput().(type) {
	case *foundryv1.SendFoundryAgentMessageRequest_Text:
		text, err := agentMessageText(input.Text)
		if err != nil {
			return nil, err
		}
		t.Kind, t.Input = foundrymodel.FoundryAgentTurnMessage, text
	case *foundryv1.SendFoundryAgentMessageRequest_Answers:
		if t.ThreadID == "" {
			return nil, status.Error(codes.InvalidArgument, "thread_id is required with answers: the thread of the turn they answer")
		}
		asking, err := s.agentTurn(ctx, ws, principal, input.Answers.GetTurnId())
		switch {
		case err != nil:
			return nil, err
		case asking.ThreadID != t.ThreadID:
			return nil, status.Error(codes.NotFound, "turn not found")
		case asking.Asked == nil:
			return nil, foundryPrecondition(ws, "FOUNDRY_AGENT_QUESTIONS_CLOSED", "that turn asked you nothing")
		case asking.Asked.Generation != nil && (grantee || principal.Access().Kind != access.PrincipalUser):
			return nil, foundryPrecondition(ws, "FOUNDRY_AGENT_QUESTIONS_CLOSED",
				"a draft's questions are answered by an owner or admin, on the generation's page in Foundry")
		case asking.Asked.Gmail && (!onSite(ctx, ws) || t.Surface != foundrymodel.FoundryAgentSurfaceSite || t.Slack != nil || t.ReadOnly):
			return nil, foundryPrecondition(ws, "FOUNDRY_AGENT_QUESTIONS_CLOSED", "Google's questions about your mail are answered by you alone, in Foundry")
		}
		given := make([]agentquestion.Answer, 0, len(input.Answers.GetAnswers()))
		for _, a := range input.Answers.GetAnswers() {
			given = append(given, agentquestion.Answer{QuestionID: a.GetQuestionId(), Options: a.GetOptions(), Text: a.GetText()})
		}
		if asking.Asked.Gmail {
			// Checked against what Google asked once the client token is
			// known to be new, since a turn that has it took the questions.
			choices, given = given, nil
		}
		answers, err := agentquestion.Check(asking.Asked.Questions, given, false)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		t.Kind, t.Input, t.Answers, answered = foundrymodel.FoundryAgentTurnAnswers, asking.ID, answers, asking
		if first, err = foundryagent.MarshalEvent(foundryagent.Answered{TurnID: asking.ID, Answers: answers}); err != nil {
			return nil, status.Errorf(codes.Internal, "write the answers: %v", err)
		}
	default:
		return nil, status.Error(codes.InvalidArgument, "text or answers is required")
	}
	// The same client token is the same turn: its kind, where it is read,
	// whether it only reads, what it says, and what it picked.
	same := func(other *foundrymodel.FoundryAgentTurn) bool {
		return other.Kind == t.Kind && other.Surface == t.Surface && other.ReadOnly == t.ReadOnly && reflect.DeepEqual(other.Slack, t.Slack) &&
			other.Input == t.Input && reflect.DeepEqual(other.Answers, t.Answers) && other.Model == t.Model && other.Effort == t.Effort
	}
	existing, err := s.deps.DB.GetFoundryAgentTurnByClientToken(ctx, ws, principal, token)
	switch {
	case err == nil && !same(existing):
		return nil, status.Error(codes.InvalidArgument, "client_token was already used for another message")
	case err == nil:
		// A restricted member reads again only a turn of a thread they
		// still may (agentThread).
		if grantee {
			if _, err := s.agentThread(ctx, ws, principal, existing.ThreadID); err != nil {
				return nil, err
			}
		}
		return s.agentTurnResponse(ctx, existing)
	case !errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Errorf(codes.Internal, "look up the message: %v", err)
	}
	if answered != nil && answered.Asked.Gmail {
		asks, err := s.gmailAsks(ctx, answered.ID)
		switch {
		case err != nil:
			return nil, err
		case asks == nil:
			return nil, foundryPrecondition(ws, "FOUNDRY_AGENT_QUESTIONS_CLOSED",
				"these questions are no longer open: they were answered, or the conversation went on since")
		}
		if t.GmailChoices, err = foundryagent.CheckMailChoices(asks, choices); err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
	}
	runtime, leaves, err := s.agentThreadRuntime(ctx, ws, principal, req.GetThreadId())
	if err != nil {
		return nil, err
	}
	// A helper's thread runs on its owner's subscription, not the workspace's model.
	if !runtime.Subscription() {
		if err := s.requireAI(ctx, ws); err != nil {
			return nil, err
		}
		if err := s.requireAllowance(ctx, ws); err != nil {
			return nil, err
		}
	}
	t.LeavesHelper = leaves
	// A thread that leaves its helper runs the pick on Foundry's worker.
	if err := s.agentPick(ctx, ws, runtime, t); err != nil {
		return nil, err
	}
	// sent: the answers reached a relayed generation before the turn is
	// queued. Only a person who is no grantee gets here (a grantee's are
	// refused above), so never a bot.
	sent := answered != nil && answered.Asked.Generation != nil
	if person, ok := principal.(foundrymodel.AgentPerson); sent && ok {
		if err := s.sendRelayedAnswers(ctx, ws, person.UserID, answered, t.Answers); err != nil {
			// The same click again, which sent them first, has its turn.
			if raced, lookupErr := s.deps.DB.GetFoundryAgentTurnByClientToken(ctx, ws, principal, token); lookupErr == nil && same(raced) {
				return s.agentTurnResponse(ctx, raced)
			}
			return nil, err
		}
	}
	if page != (foundryagent.PageContext{}) {
		t.PageContext, _ = json.Marshal(page) // strings only: it can't fail
	}
	var thread *foundrymodel.FoundryAgentThread
	if t.ThreadID != "" && !grantee {
		// Its turn runs with the whole view: the thread is no restricted
		// member's from now on, even should they be one again before it runs.
		switch err := s.deps.DB.RecordFoundryAgentThreadGrants(ctx, ws, t.ThreadID, nil); {
		case errors.Is(err, foundrystore.ErrNotFound):
			return nil, status.Error(codes.NotFound, "thread not found")
		case err != nil:
			return nil, status.Errorf(codes.Internal, "record the thread's reach: %v", err)
		}
	}
	if t.ThreadID == "" {
		t.ThreadID = id.New()
		thread = &foundrymodel.FoundryAgentThread{ID: t.ThreadID, WorkspaceID: ws, Principal: principal, Title: foundryagent.Title(t.Input),
			Runtime: runtime}
		// A restricted member's thread holds what their grants give now;
		// each of its turns adds what they hold when it runs, and the
		// channels of what its calls read (Founder's worker records them).
		if grantee {
			// What their grants give: their source grants, and what their
			// subgraph grants give at each ontology's current load.
			targets, _, err := s.sourceReads(ctx).Targets(ctx, ws, g.Principals())
			if err != nil {
				return nil, status.Errorf(codes.Internal, "read grants: %v", err)
			}
			thread.Granted = &foundrymodel.FoundryAgentThreadGrants{Targets: targets}
		}
	}
	err = s.deps.DB.CreateFoundryAgentTurn(ctx, t, thread, s.agentLimits(principal), first)
	var refusal foundrymodel.FoundryAgentRefusal
	if sent && errors.As(err, &refusal) {
		// The draft has the answers: only the Assistant's reply is refused.
		refusal.Detail = "your answers reached the draft, which carries on from them, but Founder can't reply: " + refusal.Detail
		err = refusal
	}
	if refused, ok := agentRefusal(ws, err); ok {
		return nil, refused
	}
	switch {
	case errors.Is(err, foundrystore.ErrConflict):
		// The same click again won the race.
		raced, lookupErr := s.deps.DB.GetFoundryAgentTurnByClientToken(ctx, ws, principal, token)
		if lookupErr != nil || !same(raced) {
			return nil, status.Error(codes.InvalidArgument, "client_token was already used for another message")
		}
		return s.agentTurnResponse(ctx, raced)
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "thread not found")
	case errors.Is(err, gmaildraft.ErrEmail):
		return nil, status.Error(codes.InvalidArgument, err.Error())
	case err != nil:
		return nil, status.Errorf(codes.Internal, "queue the message: %v", err)
	}
	stored, err := s.deps.DB.GetFoundryAgentTurn(ctx, ws, t.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the message: %v", err)
	}
	return s.agentTurnResponse(ctx, stored)
}

// agentPick refuses a message's pick its thread's runtime doesn't offer
// (INVALID_ARGUMENT): on Foundry's worker, a model and effort the
// workspace's AI setting offers Founder (llm.Offers, as FoundryAI.agent_models
// lists them), which the worker checks again when it runs; on a helper's,
// one of its account's models. No pick passes.
func (s *Service) agentPick(ctx context.Context, workspaceID string, runtime foundrymodel.FoundryAgentRuntime, t *foundrymodel.FoundryAgentTurn) error {
	if t.Model == "" && t.Effort == foundrymodel.FoundryAgentEffortDefault {
		return nil
	}
	if runtime.Subscription() {
		return s.agentHostPick(ctx, runtime, t)
	}
	resolved, err := (&ai.Resolver{DB: s.deps.DB, Deployment: s.deps.AI, Plans: s.deps.AIPlans}).Choice(ctx, workspaceID)
	if err != nil {
		return status.Errorf(codes.Unavailable, "read the AI setting: %v", err)
	}
	if _, err := llm.Offered(resolved, s.deps.AI.Catalog, foundryagent.PickOf(t)); err != nil {
		return status.Errorf(codes.InvalidArgument, "the workspace's AI setting doesn't offer Founder that model and effort: %v", err)
	}
	return nil
}

// agentModelToProto is an offer as FoundryAI.agent_models lists it.
func agentModelToProto(o llm.Offer) *foundryv1.FoundryAgentModel {
	out := &foundryv1.FoundryAgentModel{Id: o.Model.Name, Label: o.Model.Name, Default: o.Default, Kind: kindToProto[o.Kind]}
	for _, e := range o.Efforts {
		out.Efforts = append(out.Efforts, llmEfforts[e])
	}
	return out
}

// agentMessageText is a message's text as it is stored, trimmed: at most
// maxAgentMessageChars of valid UTF-8, and not empty.
func agentMessageText(text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" || !utf8.ValidString(text) || utf8.RuneCountInString(text) > maxAgentMessageChars {
		return "", status.Errorf(codes.InvalidArgument, "text is required, at most %d characters", maxAgentMessageChars)
	}
	return text, nil
}

// granteePage is page as g may name it to Founder: an ontology whose current
// load its grants cover, that load, and a pinned dashboard; anything else,
// a new automation and a review card (the walk is an owner's or admin's),
// is dropped, so Founder never reads a name the
// grantee can't see. The time zone, the person's own, stays.
func (s *Service) granteePage(ctx context.Context, g access.Grantee, page foundryagent.PageContext) (foundryagent.PageContext, error) {
	out := foundryagent.PageContext{TimeZone: page.TimeZone}
	if page.OntologyID != "" {
		loads, err := s.granteeLoads(ctx, g, []string{page.OntologyID})
		if err != nil {
			return out, err
		}
		if l, ok := loads[page.OntologyID]; ok {
			out.OntologyID = page.OntologyID
			if page.LoadID == l.LoadID {
				out.LoadID = page.LoadID
			}
		}
	}
	if page.DashboardID != "" {
		limit, err := s.sourceReads(ctx).Limit(ctx, g.WorkspaceID, g.Principal)
		if err != nil {
			return out, status.Errorf(codes.Internal, "read your ontology limit: %v", err)
		}
		switch _, err := s.visibleDashboard(ctx, dashboardCaller{grantee: true, ontologies: limit}, g.WorkspaceID, page.DashboardID); {
		case err == nil:
			out.DashboardID = page.DashboardID
		case status.Code(err) != codes.NotFound:
			return out, err
		}
	}
	return out, nil
}

// sendRelayedAnswers sends a relayed generation the person's answers, as
// them, while asking is still the thread's newest turn, done, and the
// generation still waits on the round asked: else (the conversation went on,
// or the round was answered on its page or moved on) the questions are
// closed (FOUNDRY_AGENT_QUESTIONS_CLOSED) and nothing is sent. The store
// checks the thread again, under its lock, when it queues the turn.
func (s *Service) sendRelayedAnswers(ctx context.Context, ws, userID string, asking *foundrymodel.FoundryAgentTurn, answers []agentquestion.Answer) error {
	newest, err := s.deps.DB.ListFoundryAgentTurns(ctx, asking.ThreadID, 1)
	switch {
	case err != nil:
		return status.Errorf(codes.Internal, "read the thread: %v", err)
	case len(newest) == 0 || newest[len(newest)-1].ID != asking.ID || asking.Status != foundrymodel.FoundryAgentTurnDone:
		return foundryPrecondition(ws, "FOUNDRY_AGENT_QUESTIONS_CLOSED", "these questions are closed: they were answered, or the conversation went on")
	}
	g := asking.Asked.Generation
	gen, err := s.deps.DB.GetOntologyGeneration(ctx, g.OntologyID, g.GenerationID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound) || err == nil && (gen.Status != foundrymodel.OntologyGenerationNeedsInput || gen.Questions == nil ||
		gen.Questions.Round != g.Round):
		return foundryPrecondition(ws, "FOUNDRY_AGENT_QUESTIONS_CLOSED",
			"the draft isn't waiting for these answers any more: they were answered on its page, or it moved on")
	case err != nil:
		return status.Errorf(codes.Internal, "read the generation: %v", err)
	}
	sessions, err := s.agentSessions()
	if err != nil {
		return err
	}
	return foundryagent.SendAnswers(ctx, sessions, userID, asking.Asked, ws, answers)
}

// agentLimits are foundry.agent's limits this month for p's turns: a Slack
// install's bot, which a whole Slack workspace talks to, sends
// foundry.slack.bot.per_hour an hour in place of a person's
// foundry.agent.per_hour, from the same workspace budget.
func (s *Service) agentLimits(p foundrymodel.FoundryAgentPrincipal) foundrymodel.FoundryAgentLimits {
	now := time.Now().UTC()
	a := s.deps.Cfg.FoundryAt(now).Agent
	limits := foundrymodel.FoundryAgentLimits{
		Since: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), CapMicros: a.MonthlyMicros(), PerHour: a.PerHour, Running: a.MaxRunning,
	}
	if _, bot := p.(foundrymodel.AgentBot); bot {
		limits.PerHour = foundrymodel.Cap(s.deps.Cfg.Foundry.Slack.Bot.PerHour)
	}
	return limits
}

func (s *Service) agentTurnResponse(ctx context.Context, t *foundrymodel.FoundryAgentTurn) (*foundryv1.FoundryAgentTurnResponse, error) {
	thread, err := s.deps.DB.GetFoundryAgentThread(ctx, t.WorkspaceID, t.ThreadID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the thread: %v", err)
	}
	return &foundryv1.FoundryAgentTurnResponse{Turn: agentTurnToProto(t), Thread: agentThreadToProto(thread)}, nil
}

// ListFoundryAgentThreads lists the caller's chats; a restricted member's
// only as agentThread finds them: the threads they made whose every grant
// they still hold, begun since their ontology limit last took one away.
func (s *Service) ListFoundryAgentThreads(ctx context.Context, req *foundryv1.ListFoundryAgentThreadsRequest) (*foundryv1.ListFoundryAgentThreadsResponse, error) {
	ws := req.GetWorkspaceId()
	principal, err := s.agentPrincipal(ctx, ws)
	if err != nil {
		return nil, err
	}
	var keep func(*foundrymodel.FoundryAgentThread) bool
	if g, grantee := access.GranteeFrom(ctx); grantee {
		grants, err := s.grantsOf(ctx, g)
		if err != nil {
			return nil, err
		}
		keep = func(t *foundrymodel.FoundryAgentThread) bool {
			return grants.Holds(t.Granted.Targets) && grants.SeesItems(t.Granted.Items) && grants.KeepsSince(t.CreatedAt)
		}
	}
	threads, next, err := s.deps.DB.ListFoundryAgentThreads(ctx, ws, principal, keep, req.GetPageToken(), agentThreadPage)
	switch {
	case errors.Is(err, foundrystore.ErrInvalidPageToken):
		return nil, status.Error(codes.InvalidArgument, "page_token is not one this list returned")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "list threads: %v", err)
	}
	out := &foundryv1.ListFoundryAgentThreadsResponse{NextPageToken: next}
	for _, t := range threads {
		out.Threads = append(out.Threads, agentThreadToProto(t))
	}
	// A person's groups and setting; a bot keeps none.
	if person, ok := principal.(foundrymodel.AgentPerson); ok {
		keeping, err := s.deps.DB.GetFoundryAgentThreadKeeping(ctx, ws, person.UserID)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "read your thread groups: %v", err)
		}
		threadKeepingToProto(out, keeping)
	}
	return out, nil
}

// agentThread is the caller's live thread. A restricted member's is there
// only while they hold every grant its turns ran under: one made or run with
// the workspace's whole view (before their restriction, or while they were
// an owner or admin) isn't, nor one whose grants they lost, as an Analyst
// answer goes with its grants, nor one begun before their ontology limit took
// an ontology away, which it may have read.
func (s *Service) agentThread(ctx context.Context, workspaceID string, principal foundrymodel.FoundryAgentPrincipal,
	threadID string) (*foundrymodel.FoundryAgentThread, error) {
	t, err := s.deps.DB.GetFoundryAgentThread(ctx, workspaceID, threadID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound) || err == nil && t.Principal != principal:
		return nil, status.Error(codes.NotFound, "thread not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read the thread: %v", err)
	}
	g, grantee := access.GranteeFrom(ctx)
	if !grantee {
		return t, nil
	}
	if t.Granted == nil {
		return nil, status.Error(codes.NotFound, "thread not found")
	}
	grants, err := s.grantsOf(ctx, g)
	if err != nil {
		return nil, err
	}
	if !grants.Holds(t.Granted.Targets) || !grants.SeesItems(t.Granted.Items) || !grants.KeepsSince(t.CreatedAt) {
		return nil, status.Error(codes.NotFound, "thread not found")
	}
	return t, nil
}

// onSite reports a person calling from Foundry's site: no key, no agent of
// theirs, and no turn or automation acting as them.
func onSite(ctx context.Context, workspaceID string) bool {
	_, err := gmailPerson(ctx, workspaceID)
	return err == nil && actor(ctx).Via == ports.ViaUnspecified
}

// gmailAsks is what Google asked in turn turnID while it waits for its
// person's answers, whom the caller has checked is asking; nil once it
// doesn't. What can't be opened is as good as gone: they ask again.
func (s *Service) gmailAsks(ctx context.Context, turnID string) ([]foundryagent.MailAsk, error) {
	approval, err := s.deps.DB.GetFoundryGmailApproval(ctx, turnID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read what Google asked: %v", err)
	}
	asks, err := foundryagent.OpenMailAsks(s.deps.ConnectorKeys, approval)
	if err != nil {
		log.From(ctx).Warn("what Google asked a person can't be opened; it shows as closed", "turn", turnID, "err", err)
		return nil, nil
	}
	return asks, nil
}

// GetFoundryAgentThread returns the caller's thread, its newest turns and its
// actions. It alone returns what Google asks its person, while its newest
// turn waits on their answer.
func (s *Service) GetFoundryAgentThread(ctx context.Context, req *foundryv1.GetFoundryAgentThreadRequest) (*foundryv1.FoundryAgentThreadResponse, error) {
	principal, err := s.agentPrincipal(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	thread, err := s.agentThread(ctx, req.GetWorkspaceId(), principal, req.GetId())
	if err != nil {
		return nil, err
	}
	turns, err := s.deps.DB.ListFoundryAgentTurns(ctx, thread.ID, agentThreadTurns)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list turns: %v", err)
	}
	actions, err := s.deps.DB.ListFoundryAgentActions(ctx, thread.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list actions: %v", err)
	}
	out := &foundryv1.FoundryAgentThreadResponse{Thread: agentThreadToProto(thread)}
	// The thread's newest turn, but for messages that wait or never ran.
	newest := -1
	for i, t := range turns {
		out.Turns = append(out.Turns, agentTurnToProto(t))
		if t.Status != foundrymodel.FoundryAgentTurnHeld && (t.Status != foundrymodel.FoundryAgentTurnCancelled || t.StartedAt != nil) {
			newest = i
		}
	}
	if newest >= 0 && turns[newest].Status == foundrymodel.FoundryAgentTurnDone && turns[newest].Asked != nil && turns[newest].Asked.Gmail &&
		onSite(ctx, req.GetWorkspaceId()) {
		asks, err := s.gmailAsks(ctx, turns[newest].ID)
		if err != nil {
			return nil, err
		}
		for _, ask := range asks {
			shown := &foundryv1.FoundryAgentGmailAsk{Id: ask.ID, Tool: ask.Tool, Message: ask.Message, Title: ask.Title}
			for _, c := range ask.Choices {
				shown.Choices = append(shown.Choices, &foundryv1.FoundryAgentGmailChoice{Value: c.Value, Label: c.Label})
			}
			out.Turns[newest].Asked.Gmail.Asks = append(out.Turns[newest].Asked.Gmail.Asks, shown)
		}
	}
	now := time.Now()
	for _, a := range actions {
		out.Actions = append(out.Actions, agentActionToProto(a, now))
	}
	return out, nil
}

func (s *Service) DeleteFoundryAgentThread(ctx context.Context, req *foundryv1.DeleteFoundryAgentThreadRequest) (*emptypb.Empty, error) {
	principal, err := s.agentPrincipal(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	if _, grantee := access.GranteeFrom(ctx); grantee {
		if _, err := s.agentThread(ctx, req.GetWorkspaceId(), principal, req.GetId()); err != nil {
			return nil, err
		}
	}
	switch err := s.deps.DB.DeleteFoundryAgentThread(ctx, req.GetWorkspaceId(), principal, req.GetId()); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "thread not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "delete the thread: %v", err)
	}
	return &emptypb.Empty{}, nil
}

// agentTurn is the caller's turn: a restricted member's only in a thread
// agentThread finds for them.
func (s *Service) agentTurn(ctx context.Context, workspaceID string, principal foundrymodel.FoundryAgentPrincipal,
	turnID string) (*foundrymodel.FoundryAgentTurn, error) {
	t, err := s.deps.DB.GetFoundryAgentTurn(ctx, workspaceID, turnID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound) || err == nil && t.Principal != principal:
		return nil, status.Error(codes.NotFound, "turn not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read the turn: %v", err)
	}
	if _, grantee := access.GranteeFrom(ctx); grantee {
		if _, err := s.agentThread(ctx, workspaceID, principal, t.ThreadID); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// ListFoundryAgentTurnEvents returns a turn's events after after_seq, with
// its status read first: a status that ended means every event was stored
// before it, so polling until the events reach last_seq misses none.
func (s *Service) ListFoundryAgentTurnEvents(ctx context.Context, req *foundryv1.ListFoundryAgentTurnEventsRequest) (*foundryv1.ListFoundryAgentTurnEventsResponse, error) {
	if req.GetAfterSeq() < 0 {
		return nil, status.Error(codes.InvalidArgument, "after_seq must not be negative")
	}
	principal, err := s.agentPrincipal(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	t, err := s.agentTurn(ctx, req.GetWorkspaceId(), principal, req.GetId())
	if err != nil {
		return nil, err
	}
	events, err := s.deps.DB.ListFoundryAgentEvents(ctx, t.ID, int(req.GetAfterSeq()), agentEventsPage)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list turn events: %v", err)
	}
	out := &foundryv1.ListFoundryAgentTurnEventsResponse{Status: string(t.Status), LastSeq: int32(t.LastSeq)}
	for _, e := range events {
		out.Events = append(out.Events, &foundryv1.FoundryAgentEvent{Seq: int32(e.Seq), EventJson: string(e.Event), CreatedAt: timestamppb.New(e.CreatedAt)})
	}
	return out, nil
}

func (s *Service) CancelFoundryAgentTurn(ctx context.Context, req *foundryv1.CancelFoundryAgentTurnRequest) (*foundryv1.FoundryAgentTurnResponse, error) {
	principal, err := s.agentPrincipal(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	if _, grantee := access.GranteeFrom(ctx); grantee {
		if _, err := s.agentTurn(ctx, req.GetWorkspaceId(), principal, req.GetId()); err != nil {
			return nil, err
		}
	}
	t, err := s.deps.DB.CancelFoundryAgentTurn(ctx, req.GetWorkspaceId(), principal, req.GetId())
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "turn not found")
	case errors.Is(err, foundrystore.ErrConflict):
		return nil, status.Error(codes.FailedPrecondition, "the turn already ended")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "cancel the turn: %v", err)
	}
	return s.agentTurnResponse(ctx, t)
}

// EditFoundryAgentTurn gives the caller's held turn, a message waiting its
// turn in its thread, new text, checked as a send's; one no longer held is
// FAILED_PRECONDITION, reason FOUNDRY_AGENT_TURN_NOT_HELD. A restricted
// member edits only in a thread agentThread finds for them.
func (s *Service) EditFoundryAgentTurn(ctx context.Context, req *foundryv1.EditFoundryAgentTurnRequest) (*foundryv1.FoundryAgentTurnResponse, error) {
	ws := req.GetWorkspaceId()
	principal, err := s.agentPrincipal(ctx, ws)
	if err != nil {
		return nil, err
	}
	text, err := agentMessageText(req.GetText())
	if err != nil {
		return nil, err
	}
	if _, grantee := access.GranteeFrom(ctx); grantee {
		if _, err := s.agentTurn(ctx, ws, principal, req.GetId()); err != nil {
			return nil, err
		}
	}
	t, err := s.deps.DB.EditFoundryAgentTurn(ctx, ws, principal, req.GetId(), text)
	if refused, ok := agentRefusal(ws, err); ok {
		return nil, refused
	}
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "turn not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "edit the message: %v", err)
	}
	return s.agentTurnResponse(ctx, t)
}

// agentSessions is the host's session port, refusing while it has none.
func (s *Service) agentSessions() (integration.SessionHost, error) {
	if s.deps.AgentSessions == nil || s.deps.ConnectorKeys == nil {
		return nil, status.Error(codes.Unavailable, "Founder's actions aren't available on this host")
	}
	return s.deps.AgentSessions, nil
}

// ExecuteFoundryAgentAction runs the caller's prepared action, once:
//  1. it must be theirs, prepared, for the payload they were shown, with its
//     confirmation live and its thread idle, and moves to executing in the
//     same write, so a second click finds it running;
//  2. it runs as the caller now, through a session that confirms as the
//     caller: validated and authorized again, its confirmation consumed;
//  3. it ends succeeded, failed, or unknown when its answer was lost after the
//     confirmation was spent, never to run again; and the agent's next turn,
//     which goes on from it, is queued with it.
func (s *Service) ExecuteFoundryAgentAction(ctx context.Context, req *foundryv1.ExecuteFoundryAgentActionRequest) (*foundryv1.FoundryAgentActionResponse, error) {
	ws := req.GetWorkspaceId()
	userID, err := s.agentUser(ctx, ws)
	if err != nil {
		return nil, err
	}
	sessions, err := s.agentSessions()
	if err != nil {
		return nil, err
	}
	if _, err := hex.DecodeString(req.GetPayloadHash()); err != nil || len(req.GetPayloadHash()) != 64 {
		return nil, status.Error(codes.InvalidArgument, "payload_hash is the action's 64 hex digits")
	}
	a, err := s.deps.DB.ClaimFoundryAgentAction(ctx, ws, userID, req.GetId(), req.GetPayloadHash())
	if refused, ok := agentRefusal(ws, err); ok {
		return nil, refused
	}
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "action not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "start the action: %v", err)
	}
	// From here the click's end is recorded, whatever happens to the caller,
	// and its run ends before a send would sweep it up as unknown.
	ctx = context.WithoutCancel(ctx)
	runCtx, cancel := context.WithTimeout(ctx, foundrymodel.FoundryAgentExecutingFor-agentRunMargin)
	end := foundryagent.RunAction(runCtx, sessions, s.deps.ConnectorKeys, a, foundryagent.CallerVia(ctx))
	cancel()
	if end.Status == foundrymodel.FoundryAgentActionSucceeded && (a.Operation == "create_workflow" || a.Operation == "update_workflow") {
		end = s.approveOnClick(ctx, ws, userID, a.Payload, end)
	}
	continuation := &foundrymodel.FoundryAgentTurn{
		ID: id.New(), WorkspaceID: ws, ThreadID: a.ThreadID, Principal: foundrymodel.AgentPerson{UserID: userID}, Kind: foundrymodel.FoundryAgentTurnActionResult, Input: a.ID,
		MaxUSDMicros: s.deps.Cfg.Foundry.Agent.MaxMicros(),
	}
	switch continues, leaves := s.agentContinues(ctx, ws, a.ThreadID); {
	case !continues:
		// No helper would take it: the click ends, and the thread waits for
		// the person's next message.
		continuation = nil
	case leaves:
		continuation.LeavesHelper = true
	}
	first, err := foundryagent.MarshalEvent(foundryagent.ActionResult{ActionID: a.ID, Operation: a.Operation, Status: string(end.Status), Result: end.Result, Error: end.Error})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "write the action's result: %v", err)
	}
	if err := s.deps.DB.FinishFoundryAgentAction(ctx, a.ID, end, continuation, first); err != nil {
		return nil, status.Errorf(codes.Internal, "record the action's result: %v", err)
	}
	done, err := s.deps.DB.GetFoundryAgentAction(ctx, ws, a.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the action: %v", err)
	}
	out := &foundryv1.FoundryAgentActionResponse{Action: agentActionToProto(done, time.Now())}
	if continuation == nil {
		return out, nil
	}
	switch queued, err := s.deps.DB.GetFoundryAgentTurn(ctx, ws, continuation.ID); {
	case errors.Is(err, foundrystore.ErrNotFound):
		// Another turn went live first: the click ended with no continuation.
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read the next turn: %v", err)
	default:
		out.Continuation = agentTurnToProto(queued)
	}
	return out, nil
}

// agentContinues reports whether a click's thread goes on from it: always
// on Foundry's worker; on a helper's runtime while a helper that runs it is
// online, or when the thread goes on on Foundry's worker (agentLeavesHelper:
// leaves, and the continuation moves it as it is queued), since a turn queued
// for no helper (the helper just revoked, or stopped) would only wait. A
// failed read of the thread goes on, as before helpers.
func (s *Service) agentContinues(ctx context.Context, workspaceID, threadID string) (continues, leaves bool) {
	thread, err := s.deps.DB.GetFoundryAgentThread(ctx, workspaceID, threadID)
	if err != nil || !thread.Runtime.Subscription() {
		return true, false
	}
	if s.deps.AgentHosts == nil {
		return false, false
	}
	if online, err := s.deps.AgentHosts.AgentRuntimeOnline(ctx, thread.Runtime); err != nil || online {
		return true, false
	}
	leaves, err = s.agentLeavesHelper(ctx, workspaceID)
	leaves = err == nil && leaves
	return leaves, leaves
}

// approveOnClick approves the automation a create or an edit the person just
// ran made: their click on the card, which showed the steps in payload, is
// their approval of exactly those steps, as their click on Approve in the
// site is. An edit whose payload carries no spec (a new name or description)
// showed no steps, so it approves nothing: the automation's approval stays as
// it was. Saved but not approved (what it names is gone, its steps no longer
// the card's), the action still succeeded, and says why. An approval is
// recorded in the audit log as ApproveFoundryAutomation's is, by the person
// who clicked: the hook sees only the click (founder_action_executed).
func (s *Service) approveOnClick(ctx context.Context, workspaceID, userID string, payload json.RawMessage,
	end foundrymodel.FoundryAgentActionEnd) foundrymodel.FoundryAgentActionEnd {
	var card struct {
		Spec json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(payload, &card); err != nil {
		end.Error = "it was saved, but the steps its card showed can't be read: approve it on its page in Foundry"
		return end
	}
	if len(card.Spec) == 0 {
		return end
	}
	shown, err := automation.ParseSpec(card.Spec)
	if err != nil {
		end.Error = "it was saved, but the steps its card showed can't be read: approve it on its page in Foundry"
		return end
	}
	var ran struct {
		Result struct {
			ID       string `json:"id"`
			Revision int64  `json:"revision"`
		} `json:"result"`
	}
	if err := json.Unmarshal(end.Result, &ran); err != nil || ran.Result.ID == "" || ran.Result.Revision < 1 {
		end.Error = "it was saved, but its approval can't be read: approve it on its page in Foundry"
		return end
	}
	a, err := s.approveAutomation(ctx, workspaceID, userID, ran.Result.ID, ran.Result.Revision, &shown)
	if err != nil {
		end.Error = "it was saved, but not approved (" + status.Convert(err).Message() + "): approve it on its page in Foundry"
		return end
	}
	s.auditInProcess(ctx, foundryv1.FoundryService_ApproveFoundryAutomation_FullMethodName,
		&foundryv1.ApproveFoundryAutomationRequest{WorkspaceId: workspaceID, Id: a.ID, ExpectedRevision: ran.Result.Revision},
		&foundryv1.FoundryAutomationResponse{Automation: automationToProto(a, automationCaller{userID: userID, site: true}, false)})
	return end
}

// agentRunMargin is how long before foundrymodel.FoundryAgentExecutingFor a
// click's run is stopped, leaving it time to record how it ended.
const agentRunMargin = 15 * time.Second

// agentAction is the caller's action.
func (s *Service) agentAction(ctx context.Context, workspaceID, userID, actionID string) (*foundrymodel.FoundryAgentAction, error) {
	a, err := s.deps.DB.GetFoundryAgentAction(ctx, workspaceID, actionID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound) || err == nil && a.Principal != foundrymodel.AgentPerson{UserID: userID}:
		return nil, status.Error(codes.NotFound, "action not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read the action: %v", err)
	}
	return a, nil
}

// RefreshFoundryAgentAction prepares the caller's action again, as the caller
// and with no model: its card is drawn again as they read the workspace now
// (a review must still be in the current load, the load current named as it
// is), and its new confirmation replaces the one that ran out. What the
// card's checks refuse, or the caller may no longer do, is refused in the
// tool's words.
func (s *Service) RefreshFoundryAgentAction(ctx context.Context, req *foundryv1.RefreshFoundryAgentActionRequest) (*foundryv1.FoundryAgentActionResponse, error) {
	ws := req.GetWorkspaceId()
	userID, err := s.agentUser(ctx, ws)
	if err != nil {
		return nil, err
	}
	sessions, err := s.agentSessions()
	if err != nil {
		return nil, err
	}
	a, err := s.agentAction(ctx, ws, userID, req.GetId())
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	decoder := json.NewDecoder(bytes.NewReader(a.Payload))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil {
		return nil, status.Errorf(codes.Internal, "read the action's payload: %v", err)
	}
	sink := &refreshSink{s: s, action: a, userID: userID}
	session, err := sessions.Session(ctx, foundryagent.CallerVia(ctx).Attribute(ports.Actor{Source: ports.SourceUser, UserID: userID, WorkspaceID: a.WorkspaceID}),
		integration.ConfirmByPerson{Sink: sink})
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "open your session: %v", err)
	}
	sink.cards = foundryagent.SessionCards(s.deps.DB, s.deps.Databases, session, a.WorkspaceID)
	_, err = session.Service.PrepareAgain(session.Ctx, session.Identity, integration.FoundryOperationInput{
		Operation: a.Operation, Target: a.Target, Payload: payload,
	}, sink)
	if refused, ok := agentRefusal(ws, err); ok {
		return nil, refused
	}
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "action not found")
	case err != nil:
		// Checked again as the caller, now: what they may no longer do is refused.
		return nil, status.Error(codes.FailedPrecondition, foundryagent.ToolErrorText(integration.ToolError(err)))
	}
	return &foundryv1.FoundryAgentActionResponse{Action: agentActionToProto(sink.refreshed, time.Now())}, nil
}

// refreshSink gives an action its card drawn again, as its clicker, and the
// confirmation prepared again for it.
type refreshSink struct {
	s         *Service
	action    *foundrymodel.FoundryAgentAction
	userID    string
	cards     foundryagent.Cards
	refreshed *foundrymodel.FoundryAgentAction
}

func (r *refreshSink) Allows(operation string) bool { return foundryagent.Operations[operation] }

func (r *refreshSink) Record(ctx context.Context, p integration.PreparedAction) (integration.Recorded, error) {
	card, err := r.cards.Draw(ctx, p)
	if err != nil {
		return nil, err
	}
	sealed, keyID, err := r.s.deps.ConnectorKeys.Seal([]byte(p.Confirmation.Token), r.action.ID)
	if err != nil {
		return nil, err
	}
	refreshed, err := r.s.deps.DB.RefreshFoundryAgentAction(ctx, r.action.WorkspaceID, r.userID, r.action.ID, p.PayloadHash, card.Display,
		p.Confirmation.ID, sealed, keyID, p.Confirmation.ExpiresAt)
	if err != nil {
		return nil, err
	}
	r.refreshed = refreshed
	return integration.AwaitingPerson{ActionID: refreshed.ID, ExpiresAt: refreshed.ExpiresAt}, nil
}

func (s *Service) DismissFoundryAgentAction(ctx context.Context, req *foundryv1.DismissFoundryAgentActionRequest) (*foundryv1.FoundryAgentActionResponse, error) {
	ws := req.GetWorkspaceId()
	userID, err := s.agentUser(ctx, ws)
	if err != nil {
		return nil, err
	}
	a, err := s.deps.DB.DismissFoundryAgentAction(ctx, ws, userID, req.GetId())
	if refused, ok := agentRefusal(ws, err); ok {
		return nil, refused
	}
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "action not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "dismiss the action: %v", err)
	}
	return &foundryv1.FoundryAgentActionResponse{Action: agentActionToProto(a, time.Now())}, nil
}

func agentThreadToProto(t *foundrymodel.FoundryAgentThread) *foundryv1.FoundryAgentThread {
	out := &foundryv1.FoundryAgentThread{Id: t.ID, Title: t.Title, Runtime: string(t.Runtime), CreatedAt: timestamppb.New(t.CreatedAt),
		UpdatedAt: timestamppb.New(t.UpdatedAt), Live: t.Live}
	if t.Surface == foundrymodel.FoundryAgentSurfaceSlack {
		out.Surface = foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_SLACK
	}
	if t.MailRead != nil {
		out.DeletesAt = timestamppb.New(t.MailRead.DeletesAt())
	}
	threadMarkToProto(out, t)
	return out
}

func agentTurnToProto(t *foundrymodel.FoundryAgentTurn) *foundryv1.FoundryAgentTurn {
	out := &foundryv1.FoundryAgentTurn{
		Id: t.ID, ThreadId: t.ThreadID, Kind: string(t.Kind), Status: string(t.Status), UsdMicros: t.Spend.USDMicros, Steps: int32(t.Steps),
		LastSeq: int32(t.LastSeq), Attempts: int32(t.Attempts), CreatedAt: timestamppb.New(t.CreatedAt),
	}
	if t.Surface == foundrymodel.FoundryAgentSurfaceSlack {
		out.Surface = foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_SLACK
	}
	out.Model = t.Model
	for proto, effort := range agentEfforts {
		if effort == t.Effort {
			out.Effort = proto
		}
	}
	switch t.Kind {
	case foundrymodel.FoundryAgentTurnMessage:
		out.Text = t.Input
	case foundrymodel.FoundryAgentTurnActionResult:
		out.ActionId = t.Input
	case foundrymodel.FoundryAgentTurnAnswers:
		out.Answers = &foundryv1.FoundryAgentAnswers{TurnId: t.Input}
		for _, a := range t.Answers {
			out.Answers.Answers = append(out.Answers.Answers, agentAnswerToProto(a))
		}
	}
	if asked := t.Asked; asked != nil {
		out.Asked = &foundryv1.FoundryAgentAsked{}
		for _, q := range asked.Questions {
			out.Asked.Questions = append(out.Asked.Questions, agentQuestionToProto(q))
		}
		if g := asked.Generation; g != nil {
			out.Asked.Generation = &foundryv1.FoundryAgentAskedGeneration{OntologyId: g.OntologyID, GenerationId: g.GenerationID, Round: int32(g.Round)}
		}
		if asked.Gmail {
			// Its words are GetFoundryAgentThread's alone to add.
			out.Asked.Gmail = &foundryv1.FoundryAgentGmailApproval{}
		}
	}
	var page foundryagent.PageContext
	if len(t.PageContext) > 0 && json.Unmarshal(t.PageContext, &page) == nil {
		out.PageContext = &foundryv1.FoundryAgentPageContext{OntologyId: page.OntologyID, LoadId: page.LoadID, DashboardId: page.DashboardID,
			NewAutomation: page.NewAutomation, TimeZone: page.TimeZone, ReviewCardId: page.ReviewCardID}
	}
	if t.Error != nil {
		out.Error = *t.Error
	}
	if t.StartedAt != nil {
		out.StartedAt = timestamppb.New(*t.StartedAt)
	}
	if t.FinishedAt != nil {
		out.FinishedAt = timestamppb.New(*t.FinishedAt)
	}
	return out
}

func agentActionToProto(a *foundrymodel.FoundryAgentAction, now time.Time) *foundryv1.FoundryAgentAction {
	out := &foundryv1.FoundryAgentAction{
		Id: a.ID, TurnId: a.TurnID, ThreadId: a.ThreadID, Operation: a.Operation, Target: a.Target, PayloadJson: string(a.Payload),
		PayloadHash: a.PayloadHash, DisplayJson: string(a.Display), TargetNamedByUser: a.TargetNamedByUser, Status: string(a.Shown(now)),
		ResultJson: string(a.Result), ExpiresAt: timestamppb.New(a.ExpiresAt), CreatedAt: timestamppb.New(a.CreatedAt),
	}
	if a.Error != nil {
		out.Error = *a.Error
	}
	if a.DecidedBy != nil {
		out.DecidedByUserId = *a.DecidedBy
	}
	if a.DecidedAt != nil {
		out.DecidedAt = timestamppb.New(*a.DecidedAt)
	}
	return out
}
