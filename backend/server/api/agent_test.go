package api

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	foundryagent "github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/integration"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

// agentStore keeps the Assistant's rows in memory. The MySQL tests hold the
// store's rules (one live turn, one click, expiry); this one answers with
// refusal when it is set.
type agentStore struct {
	foundrystore.Unimplemented
	mu       sync.Mutex
	threads  map[string]*foundrymodel.FoundryAgentThread
	turns    map[string]*foundrymodel.FoundryAgentTurn
	actions  map[string]*foundrymodel.FoundryAgentAction
	events   map[string][]json.RawMessage
	refusal  error
	finished []foundrymodel.FoundryAgentActionEnd
	// currentLoad is Sales graph's (ont-1).
	currentLoad string
	// generations are Sales graph's, by id.
	generations map[string]*foundrymodel.OntologyGeneration
	// groups and autoSettle are how people keep their threads
	// (agent_organize_test.go): every person's groups, in the order made,
	// and settings by "<workspace> <user>".
	groups     []*foundrymodel.FoundryAgentThreadGroup
	autoSettle map[string]foundrymodel.FoundryThreadAutoSettle
	// approvals are what Google asked, by turn, with the choices a turn
	// brought; a test that expires one deletes it.
	approvals map[string]*foundrymodel.GmailApproval
}

// FoundrySlackBotScope is ws-1's Slack bot's, cred-bot: no other key is one.
func (s *agentStore) FoundrySlackBotScope(_ context.Context, _, credentialID string) (foundrymodel.SlackBotScope, error) {
	if credentialID != "cred-bot" {
		return nil, foundrystore.ErrNotFound
	}
	return foundrymodel.SlackBotWorkspace{}, nil
}

func (s *agentStore) GetFoundryGmailApproval(_ context.Context, turnID string) (*foundrymodel.GmailApproval, error) {
	if a, ok := s.approvals[turnID]; ok && a.Choices == nil {
		return a, nil
	}
	return nil, foundrystore.ErrNotFound
}

func (s *agentStore) GetOntologyGeneration(_ context.Context, ontologyID, id string) (*foundrymodel.OntologyGeneration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.generations[id]
	if !ok || g.OntologyID != ontologyID {
		return nil, foundrystore.ErrNotFound
	}
	return g, nil
}

func newAgentStore() *agentStore {
	return &agentStore{threads: map[string]*foundrymodel.FoundryAgentThread{}, turns: map[string]*foundrymodel.FoundryAgentTurn{},
		actions: map[string]*foundrymodel.FoundryAgentAction{}, events: map[string][]json.RawMessage{}, currentLoad: "load-1"}
}

// What a card names of ws-1: Sales graph (ont-1), its versions ver-<n> and
// loads, Stripe (c-1), the sets General (set-1) and Contracts (set-2), and
// contract.md (doc-1).
func (s *agentStore) GetFoundryOntology(_ context.Context, ws, id string) (*foundrymodel.FoundryOntology, error) {
	if ws != "ws-1" || id != "ont-1" {
		return nil, foundrystore.ErrNotFound
	}
	return &foundrymodel.FoundryOntology{ID: id, WorkspaceID: ws, Name: "Sales graph", CurrentLoadID: &s.currentLoad}, nil
}

func (s *agentStore) ListFoundryOntologies(ctx context.Context, ws, _ string, _ int) ([]*foundrymodel.FoundryOntology, string, error) {
	o, err := s.GetFoundryOntology(ctx, ws, "ont-1")
	if err != nil {
		return nil, "", nil
	}
	return []*foundrymodel.FoundryOntology{o}, "", nil
}

func (s *agentStore) GetOntologyVersion(_ context.Context, _, id string) (*foundrymodel.OntologyVersion, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(id, "ver-"))
	if err != nil {
		return nil, foundrystore.ErrNotFound
	}
	return &foundrymodel.OntologyVersion{ID: id, Version: n}, nil
}

func (s *agentStore) GetFoundryLoad(_ context.Context, _, id string) (*foundrymodel.FoundryLoad, error) {
	return &foundrymodel.FoundryLoad{ID: id, VersionID: "ver-1", Version: 1, MarkerVersion: 1, Status: foundrymodel.FoundryLoadReady,
		CreatedAt: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)}, nil
}

var agentConnectors = []*foundrymodel.Connector{{ID: "c-1", WorkspaceID: "ws-1", Name: "Stripe", Kind: "stripe"}}

func (s *agentStore) GetConnector(_ context.Context, ws, id string) (*foundrymodel.Connector, error) {
	for _, c := range agentConnectors {
		if c.WorkspaceID == ws && c.ID == id {
			return c, nil
		}
	}
	return nil, foundrystore.ErrNotFound
}

func (s *agentStore) ListConnectors(context.Context, string) ([]*foundrymodel.Connector, error) {
	return agentConnectors, nil
}

func (s *agentStore) GetFoundryDocumentSet(_ context.Context, ws, id string) (*foundrymodel.FoundryDocumentSet, error) {
	name := map[string]string{"set-1": "General", "set-2": "Contracts"}[id]
	if name == "" {
		return nil, foundrystore.ErrNotFound
	}
	return &foundrymodel.FoundryDocumentSet{ID: id, WorkspaceID: ws, Name: name}, nil
}

func (s *agentStore) GetFoundryDocument(_ context.Context, ws, id string) (*foundrymodel.FoundryDocument, error) {
	if id != "doc-1" {
		return nil, foundrystore.ErrNotFound
	}
	return &foundrymodel.FoundryDocument{ID: id, WorkspaceID: ws, SetID: "set-1", Name: "contract.md"}, nil
}

func (s *agentStore) GetActiveFoundryAIConfig(context.Context, string) (*foundrymodel.FoundryAIConfig, error) {
	return nil, foundrystore.ErrNotFound
}

func (s *agentStore) CreateFoundryAgentTurn(_ context.Context, t *foundrymodel.FoundryAgentTurn, thread *foundrymodel.FoundryAgentThread, _ foundrymodel.FoundryAgentLimits,
	first json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refusal != nil {
		return s.refusal
	}
	if first != nil {
		s.events[t.ID] = append(s.events[t.ID], first)
	}
	if thread != nil {
		s.threads[thread.ID] = thread
	} else if th, ok := s.threads[t.ThreadID]; !ok || th.Principal != t.Principal {
		return foundrystore.ErrNotFound
	} else if t.LeavesHelper {
		th.Runtime, th.RuntimeSessionID = foundrymodel.FoundryAgentRuntimeAPI, ""
	}
	if t.GmailChoices != nil {
		s.approvals[t.Input].Choices = t.GmailChoices
	}
	stored := *t
	stored.Status, stored.LeavesHelper, stored.GmailChoices = foundrymodel.FoundryAgentTurnQueued, false, nil
	s.turns[t.ID] = &stored
	return nil
}

func (s *agentStore) GetFoundryAgentTurnByClientToken(_ context.Context, ws string, principal foundrymodel.FoundryAgentPrincipal, token string) (
	*foundrymodel.FoundryAgentTurn, error) {
	for _, t := range s.turns {
		if t.WorkspaceID == ws && t.Principal == principal && t.ClientToken != nil && *t.ClientToken == token {
			return t, nil
		}
	}
	return nil, foundrystore.ErrNotFound
}

func (s *agentStore) GetFoundryAgentTurn(_ context.Context, ws, id string) (*foundrymodel.FoundryAgentTurn, error) {
	if t, ok := s.turns[id]; ok && t.WorkspaceID == ws {
		return t, nil
	}
	return nil, foundrystore.ErrNotFound
}

func (s *agentStore) GetFoundryAgentThread(_ context.Context, ws, id string) (*foundrymodel.FoundryAgentThread, error) {
	if t, ok := s.threads[id]; ok && t.WorkspaceID == ws {
		return t, nil
	}
	return nil, foundrystore.ErrNotFound
}

// RecordFoundryAgentThreadGrants records a turn's reach as the store does:
// nil for good, else adding to a restricted member's thread.
func (s *agentStore) RecordFoundryAgentThreadGrants(_ context.Context, ws, id string, granted *foundrymodel.FoundryAgentThreadGrants) error {
	t, ok := s.threads[id]
	switch {
	case !ok || t.WorkspaceID != ws:
		return foundrystore.ErrNotFound
	case t.Granted == nil:
	case granted == nil:
		t.Granted = nil
	default:
		for _, target := range granted.Targets {
			if !slices.Contains(t.Granted.Targets, target) {
				t.Granted.Targets = append(t.Granted.Targets, target)
			}
		}
		t.Granted.Items = access.SortItems(slices.Concat(t.Granted.Items, granted.Items))
	}
	return nil
}

func (s *agentStore) ListFoundryAgentTurns(_ context.Context, threadID string, _ int) ([]*foundrymodel.FoundryAgentTurn, error) {
	var out []*foundrymodel.FoundryAgentTurn
	for _, t := range s.turns {
		if t.ThreadID == threadID {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *agentStore) ListFoundryAgentActions(_ context.Context, threadID string) ([]*foundrymodel.FoundryAgentAction, error) {
	var out []*foundrymodel.FoundryAgentAction
	for _, a := range s.actions {
		if a.ThreadID == threadID {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *agentStore) ListFoundryAgentEvents(_ context.Context, turnID string, afterSeq, _ int) ([]foundrymodel.FoundryAgentEvent, error) {
	var out []foundrymodel.FoundryAgentEvent
	for i, e := range s.events[turnID] {
		if i+1 > afterSeq {
			out = append(out, foundrymodel.FoundryAgentEvent{Seq: i + 1, Event: e})
		}
	}
	return out, nil
}

func (s *agentStore) GetFoundryAgentAction(_ context.Context, ws, id string) (*foundrymodel.FoundryAgentAction, error) {
	if a, ok := s.actions[id]; ok && a.WorkspaceID == ws {
		return a, nil
	}
	return nil, foundrystore.ErrNotFound
}

func (s *agentStore) ClaimFoundryAgentAction(_ context.Context, ws, userID, id, hash string) (*foundrymodel.FoundryAgentAction, error) {
	if s.refusal != nil {
		return nil, s.refusal
	}
	a, ok := s.actions[id]
	switch {
	case !ok || a.WorkspaceID != ws || a.Principal != foundrymodel.AgentPerson{UserID: userID}:
		return nil, foundrystore.ErrNotFound
	case a.Status != foundrymodel.FoundryAgentActionPrepared:
		return nil, foundrymodel.FoundryAgentRefusal{Reason: foundrymodel.FoundryAgentNotPrepared, Detail: "the action is " + string(a.Status)}
	case a.PayloadHash != hash:
		return nil, foundrymodel.FoundryAgentRefusal{Reason: foundrymodel.FoundryAgentChanged, Detail: "changed"}
	}
	a.Status = foundrymodel.FoundryAgentActionExecuting
	return a, nil
}

func (s *agentStore) FinishFoundryAgentAction(_ context.Context, id string, end foundrymodel.FoundryAgentActionEnd, next *foundrymodel.FoundryAgentTurn, first json.RawMessage) error {
	if err := end.Validate(); err != nil {
		return err
	}
	a := s.actions[id]
	a.Status, a.Result = end.Status, end.Result
	if end.Error != "" {
		a.Error = &end.Error
	}
	s.finished = append(s.finished, end)
	if next == nil {
		return nil
	}
	if th := s.threads[next.ThreadID]; next.LeavesHelper {
		th.Runtime, th.RuntimeSessionID = foundrymodel.FoundryAgentRuntimeAPI, ""
	}
	queued := *next
	queued.Status, queued.LastSeq, queued.LeavesHelper = foundrymodel.FoundryAgentTurnQueued, 1, false
	s.turns[next.ID] = &queued
	s.events[next.ID] = []json.RawMessage{first}
	return nil
}

func (s *agentStore) RefreshFoundryAgentAction(_ context.Context, _, _, id, hash string, display json.RawMessage, confirmationID string, sealed []byte,
	keyID string, expires time.Time) (*foundrymodel.FoundryAgentAction, error) {
	a := s.actions[id]
	if a.PayloadHash != hash {
		return nil, foundrymodel.FoundryAgentRefusal{Reason: foundrymodel.FoundryAgentChanged, Detail: "changed"}
	}
	a.Status, a.Display, a.ExpiresAt = foundrymodel.FoundryAgentActionPrepared, display, expires
	a.Approval = foundrymodel.PersonApproval{ConfirmationID: confirmationID, TokenSealed: sealed, KeyID: keyID}
	return a, nil
}

func (s *agentStore) DismissFoundryAgentAction(_ context.Context, _, userID, id string) (*foundrymodel.FoundryAgentAction, error) {
	a, ok := s.actions[id]
	if !ok || a.Principal != (foundrymodel.AgentPerson{UserID: userID}) {
		return nil, foundrystore.ErrNotFound
	}
	a.Status = foundrymodel.FoundryAgentActionDismissed
	return a, nil
}

// agentLoads runs the actions people run, failing with err when set: calls
// counts them, and ran names each one's backend call.
type agentLoads struct {
	integration.FoundryActionAPI
	err   error
	calls int
	ran   []string
	// answered are the generations' answers sent.
	answered []*foundryv1.AnswerOntologyGenerationRequest
}

// done records a call and answers it with out, or err.
func done[T any](l *agentLoads, method string, out T) (T, error) {
	l.calls++
	l.ran = append(l.ran, method)
	if l.err != nil {
		var none T
		return none, l.err
	}
	return out, nil
}

func (l *agentLoads) AnswerOntologyGeneration(_ context.Context, r *foundryv1.AnswerOntologyGenerationRequest, _ ...grpc.CallOption) (
	*foundryv1.OntologyGenerationResponse, error) {
	l.answered = append(l.answered, r)
	return done(l, "AnswerOntologyGeneration", &foundryv1.OntologyGenerationResponse{Generation: &foundryv1.OntologyGeneration{Id: r.GetId()}})
}

func (l *agentLoads) CreateFoundryLoad(context.Context, *foundryv1.CreateFoundryLoadRequest, ...grpc.CallOption) (*foundryv1.FoundryLoadResponse, error) {
	return done(l, "CreateFoundryLoad", &foundryv1.FoundryLoadResponse{Load: &foundryv1.FoundryLoad{Id: "load-9"}})
}

func (l *agentLoads) CreateFoundryOntology(context.Context, *foundryv1.CreateFoundryOntologyRequest, ...grpc.CallOption) (*foundryv1.FoundryOntologyResponse, error) {
	return done(l, "CreateFoundryOntology", &foundryv1.FoundryOntologyResponse{Ontology: &foundryv1.FoundryOntology{Id: "ont-2"}})
}

func (l *agentLoads) GenerateOntology(context.Context, *foundryv1.GenerateOntologyRequest, ...grpc.CallOption) (*foundryv1.OntologyGenerationResponse, error) {
	return done(l, "GenerateOntology", &foundryv1.OntologyGenerationResponse{Generation: &foundryv1.OntologyGeneration{Id: "gen-1"}})
}

func (l *agentLoads) SetCurrentOntologyVersion(context.Context, *foundryv1.SetCurrentOntologyVersionRequest, ...grpc.CallOption) (*foundryv1.OntologyVersionResponse, error) {
	return done(l, "SetCurrentOntologyVersion", &foundryv1.OntologyVersionResponse{Version: &foundryv1.OntologyVersion{Id: "ver-1"}})
}

func (l *agentLoads) SetCurrentFoundryLoad(context.Context, *foundryv1.SetCurrentFoundryLoadRequest, ...grpc.CallOption) (*foundryv1.FoundryLoadResponse, error) {
	return done(l, "SetCurrentFoundryLoad", &foundryv1.FoundryLoadResponse{Load: &foundryv1.FoundryLoad{Id: "load-1"}})
}

func (l *agentLoads) CancelFoundryLoad(context.Context, *foundryv1.CancelFoundryLoadRequest, ...grpc.CallOption) (*foundryv1.FoundryLoadResponse, error) {
	return done(l, "CancelFoundryLoad", &foundryv1.FoundryLoadResponse{Load: &foundryv1.FoundryLoad{Id: "load-2", Status: "deleting"}})
}

func (l *agentLoads) ReviseOntologyVersion(context.Context, *foundryv1.ReviseOntologyVersionRequest, ...grpc.CallOption) (*foundryv1.OntologyGenerationResponse, error) {
	return done(l, "ReviseOntologyVersion", &foundryv1.OntologyGenerationResponse{Generation: &foundryv1.OntologyGeneration{Id: "gen-2"}})
}

func (l *agentLoads) SyncConnector(context.Context, *foundryv1.SyncConnectorRequest, ...grpc.CallOption) (*foundryv1.ConnectorSyncResponse, error) {
	return done(l, "SyncConnector", &foundryv1.ConnectorSyncResponse{Sync: &foundryv1.ConnectorSync{Id: "sync-1"}})
}

func (l *agentLoads) CreateFoundryOntologyDocumentSet(context.Context, *foundryv1.CreateFoundryOntologyDocumentSetRequest, ...grpc.CallOption) (
	*foundryv1.FoundryDocumentSetResponse, error) {
	return done(l, "CreateFoundryOntologyDocumentSet", &foundryv1.FoundryDocumentSetResponse{Set: &foundryv1.FoundryDocumentSet{Id: "set-2"}})
}

func (l *agentLoads) UpdateFoundryOntologyDocumentSet(context.Context, *foundryv1.UpdateFoundryOntologyDocumentSetRequest, ...grpc.CallOption) (
	*foundryv1.FoundryDocumentSetResponse, error) {
	return done(l, "UpdateFoundryOntologyDocumentSet", &foundryv1.FoundryDocumentSetResponse{Set: &foundryv1.FoundryDocumentSet{Id: "set-1"}})
}

func (l *agentLoads) MoveFoundryOntologyDocument(context.Context, *foundryv1.MoveFoundryOntologyDocumentRequest, ...grpc.CallOption) (
	*foundryv1.FoundryDocumentReadsResponse, error) {
	return done(l, "MoveFoundryOntologyDocument", &foundryv1.FoundryDocumentReadsResponse{Document: &foundryv1.FoundryDocument{Id: "doc-1"}})
}

func (l *agentLoads) SettleFoundryReview(context.Context, *foundryv1.SettleFoundryReviewRequest, ...grpc.CallOption) (*foundryv1.FoundryReviewDecisionResponse, error) {
	return done(l, "SettleFoundryReview", &foundryv1.FoundryReviewDecisionResponse{Decision: &foundryv1.FoundryReviewDecision{Id: "dec-1", Kind: "release"}})
}

// agentReviews is the current load's reviews, as the person reads them.
type agentReviews struct {
	foundryv1.FoundryServiceClient
	reviews []*foundryv1.FoundryReview
}

func (r *agentReviews) ListFoundryReviews(_ context.Context, req *foundryv1.ListFoundryReviewsRequest, _ ...grpc.CallOption) (
	*foundryv1.ListFoundryReviewsResponse, error) {
	out := &foundryv1.ListFoundryReviewsResponse{LoadId: "load-1"}
	for _, review := range r.reviews {
		if slices.Contains(req.GetReviewKeys(), review.GetReviewKey()) {
			out.Reviews = append(out.Reviews, review)
		}
	}
	return out, nil
}

// agentDatabases holds t-1 in ws-1.
type agentDatabases struct{ ports.Databases }

func (agentDatabases) Get(_ context.Context, tenantID string) (ports.Database, error) {
	if tenantID != "t-1" {
		return ports.Database{}, foundrystore.ErrNotFound
	}
	return ports.Database{TenantID: tenantID, WorkspaceID: "ws-1", Name: "sales"}, nil
}

// agentDirectory holds every database in ws-1.
type agentDirectory struct{ integration.Directory }

func (agentDirectory) TenantWorkspace(context.Context, string) (string, error) { return "ws-1", nil }

// agentConfirmations spends a confirmation once, bound to its action.
type agentConfirmations struct {
	kept     map[string]integration.ConfirmationBinding
	prepared int
}

func (c *agentConfirmations) Prepare(_ context.Context, b integration.ConfirmationBinding) (integration.Confirmation, error) {
	c.prepared++
	b.ID, b.Token = "conf-new", "hlxc_new"
	c.kept[b.ID] = b
	return integration.Confirmation{ID: b.ID, Token: b.Token, ExpiresAt: time.Now().Add(5 * time.Minute)}, nil
}

func (c *agentConfirmations) Consume(_ context.Context, b integration.ConfirmationBinding) error {
	if c.kept[b.ID] != b {
		return status.Error(codes.FailedPrecondition, "confirmation does not match")
	}
	delete(c.kept, b.ID)
	return nil
}

// agentHost opens every session as the person whose call it is, who may do
// anything unless refuse says why not.
type agentHost struct {
	service *integration.Service
	err     error
	refuse  error
	actors  []ports.Actor
	// deadlines is how long each session had to run.
	deadlines []time.Duration
}

func (h *agentHost) Session(ctx context.Context, a ports.Actor, confirm integration.ConfirmMode) (integration.Session, error) {
	h.actors = append(h.actors, a)
	if d, ok := ctx.Deadline(); ok {
		h.deadlines = append(h.deadlines, time.Until(d))
	}
	return integration.Session{Ctx: ctx, Service: h.service, Identity: &integration.Identity{
		User: true, HasPermission: func(integration.Permission) bool { return true },
		Authorize: func(context.Context, any, integration.Grant, ...string) error { return h.refuse }, Confirm: confirm,
		WithScope: func(ctx context.Context, _ string, _ bool) context.Context { return ctx },
		Allows:    func(string, string, integration.Grant) bool { return true },
	}}, h.err
}

type agentFixture struct {
	s       *Service
	store   *agentStore
	loads   *agentLoads
	confirm *agentConfirmations
	host    *agentHost
	reviews *agentReviews
}

// agentStatement is the statement review r-1 holds back.
var agentStatement = strings.Repeat("ab", 32)

func newAgentFixture(t *testing.T) agentFixture {
	t.Helper()
	cfg := config.Defaults()
	cfg.Foundry.Agent.Enabled = true
	store, loads, confirm := newAgentStore(), &agentLoads{}, &agentConfirmations{kept: map[string]integration.ConfirmationBinding{}}
	reviews := &agentReviews{reviews: []*foundryv1.FoundryReview{{ReviewKey: "r-1", Reason: "low_confidence",
		Settle: foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_RELEASE, DocId: "doc-1", Link: "signed_with", StatementHash: agentStatement}}}
	host := &agentHost{service: (&integration.Service{Foundry: reviews, Actions: loads, Confirmations: confirm, Directory: agentDirectory{}}).ForAgent()}
	s := &Service{deps: &runtimeDeps{Cfg: &cfg, DB: store, AI: hostedAI(t), Allowance: (&allowancetest.Ledger{}).Meter(), ConnectorKeys: aiKeyring(t), AgentSessions: host, Databases: agentDatabases{}}}
	return agentFixture{s: s, store: store, loads: loads, confirm: confirm, host: host, reviews: reviews}
}

// prepared stores a create_load of person's, with its confirmation kept by the host.
func (f agentFixture) prepared(t *testing.T, id string) *foundrymodel.FoundryAgentAction {
	t.Helper()
	return f.preparedAs(t, id, integration.FoundryOperationInput{Operation: "create_load", Target: "ontology:ws-1/ont-1",
		Payload: map[string]any{"version_id": "ver-1"}})
}

// preparedAs stores an action of person's for input.
func (f agentFixture) preparedAs(t *testing.T, id string, input integration.FoundryOperationInput) *foundrymodel.FoundryAgentAction {
	t.Helper()
	sink := &capture{}
	_, err := f.host.service.PrepareAgain(context.Background(), &integration.Identity{User: true, HasPermission: func(integration.Permission) bool { return true },
		Authorize: func(context.Context, any, integration.Grant, ...string) error { return nil }}, input, sink)
	require.NoError(t, err)
	sealed, keyID, err := f.s.deps.ConnectorKeys.Seal([]byte(sink.got.Confirmation.Token), id)
	require.NoError(t, err)
	f.store.threads["th-1"] = &foundrymodel.FoundryAgentThread{ID: "th-1", WorkspaceID: "ws-1", Principal: foundrymodel.AgentPerson{UserID: person.UserID}}
	a := &foundrymodel.FoundryAgentAction{ID: id, TurnID: "turn-1", ThreadID: "th-1", WorkspaceID: "ws-1", Principal: foundrymodel.AgentPerson{UserID: person.UserID},
		Operation: input.Operation, Target: input.Target, Payload: sink.got.Payload, PayloadHash: sink.got.PayloadHash,
		Approval: foundrymodel.PersonApproval{ConfirmationID: sink.got.Confirmation.ID, TokenSealed: sealed, KeyID: keyID}, Status: foundrymodel.FoundryAgentActionPrepared,
		ExpiresAt: sink.got.Confirmation.ExpiresAt}
	f.store.actions[id] = a
	return a
}

type capture struct{ got integration.PreparedAction }

func (c *capture) Allows(string) bool { return true }
func (c *capture) Record(_ context.Context, p integration.PreparedAction) (integration.Recorded, error) {
	c.got = p
	return integration.AwaitingPerson{ActionID: "x", ExpiresAt: p.Confirmation.ExpiresAt}, nil
}

var personCtx = ports.WithActor(context.Background(), person)

func TestTheAssistantAnswersPeopleOnlyAndOnlyWhenOn(t *testing.T) {
	f := newAgentFixture(t)
	req := &foundryv1.ListFoundryAgentThreadsRequest{WorkspaceId: "ws-1"}
	for _, a := range []ports.Actor{{Source: ports.SourceMCP, UserID: "u"}, {Source: ports.SourceGrantee, UserID: "u", WorkspaceID: "ws-1"},
		{Source: ports.SourceUser}, {Source: ports.SourceEventSource, EventSourceTokenID: "tok"}} {
		_, err := f.s.ListFoundryAgentThreads(ports.WithActor(context.Background(), a), req)
		assert.Equal(t, codes.PermissionDenied, status.Code(err), "%+v", a)
	}
	f.s.deps.Cfg.Foundry.Agent.Enabled = false
	_, err := f.s.ListFoundryAgentThreads(personCtx, req)
	assert.Equal(t, "FOUNDRY_AGENT_DISABLED", reasonOf(err))
}

func TestSendFoundryAgentMessage(t *testing.T) {
	send := func(f agentFixture, mutate func(*foundryv1.SendFoundryAgentMessageRequest)) (*foundryv1.FoundryAgentTurnResponse, error) {
		req := &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: "ws-1", Input: textInput("  Load the sales graph\nplease "), ClientToken: "c1",
			PageContext: &foundryv1.FoundryAgentPageContext{OntologyId: "ont-1", LoadId: "load-1"}}
		if mutate != nil {
			mutate(req)
		}
		return f.s.SendFoundryAgentMessage(personCtx, req)
	}
	t.Run("a new thread, titled by the message", func(t *testing.T) {
		f := newAgentFixture(t)
		resp, err := send(f, nil)
		require.NoError(t, err)
		assert.Equal(t, "Load the sales graph", resp.GetThread().GetTitle())
		assert.Equal(t, "message", resp.GetTurn().GetKind())
		assert.Equal(t, "Load the sales graph\nplease", resp.GetTurn().GetText())
		assert.Equal(t, "load-1", resp.GetTurn().GetPageContext().GetLoadId())
		stored := f.store.turns[resp.GetTurn().GetId()]
		assert.Equal(t, foundrymodel.AgentPerson{UserID: person.UserID}, stored.Principal)
		assert.EqualValues(t, 500_000, stored.MaxUSDMicros)
		// The same click is the same message.
		again, err := send(f, nil)
		require.NoError(t, err)
		assert.Equal(t, resp.GetTurn().GetId(), again.GetTurn().GetId())
		_, err = send(f, func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Input = textInput("something else") })
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})
	t.Run("where its person reads it", func(t *testing.T) {
		f := newAgentFixture(t)
		site, err := send(f, nil)
		require.NoError(t, err)
		assert.Equal(t, foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_UNSPECIFIED, site.GetTurn().GetSurface())
		assert.Equal(t, foundrymodel.FoundryAgentSurfaceSite, f.store.turns[site.GetTurn().GetId()].Surface)
		slackTurn := func(r *foundryv1.SendFoundryAgentMessageRequest) {
			r.ClientToken, r.Surface = "c2", foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_SLACK
		}
		inSlack, err := send(f, slackTurn)
		require.NoError(t, err)
		assert.Equal(t, foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_SLACK, inSlack.GetTurn().GetSurface())
		assert.Equal(t, foundrymodel.FoundryAgentSurfaceSlack, f.store.turns[inSlack.GetTurn().GetId()].Surface)
		// The same token from another surface is another message.
		_, err = send(f, func(r *foundryv1.SendFoundryAgentMessageRequest) {
			r.Surface = foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_SLACK
		})
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		_, err = send(f, func(r *foundryv1.SendFoundryAgentMessageRequest) {
			r.ClientToken, r.Surface = "c3", foundryv1.FoundryAgentSurface(9)
		})
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "a surface the API doesn't know")
	})
	t.Run("who in Slack asked", func(t *testing.T) {
		f := newAgentFixture(t)
		asker := func(token, slackUser string, private bool) func(*foundryv1.SendFoundryAgentMessageRequest) {
			return func(r *foundryv1.SendFoundryAgentMessageRequest) {
				r.ClientToken, r.Surface = token, foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_SLACK
				r.SlackUserId, r.SlackPrivate = slackUser, private
			}
		}
		resp, err := send(f, asker("c1", "U0ADA0001", true))
		require.NoError(t, err)
		assert.Equal(t, &foundrymodel.FoundryAgentTurnSlack{UserID: "U0ADA0001", Private: true}, f.store.turns[resp.GetTurn().GetId()].Slack)
		again, err := send(f, asker("c1", "U0ADA0001", true))
		require.NoError(t, err)
		assert.Equal(t, resp.GetTurn().GetId(), again.GetTurn().GetId())
		_, err = send(f, asker("c1", "U0ADA0001", false))
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "the same token from a channel is another message")
		inChannel, err := send(f, asker("c2", "U0ADA0001", false))
		require.NoError(t, err)
		assert.Equal(t, &foundrymodel.FoundryAgentTurnSlack{UserID: "U0ADA0001"}, f.store.turns[inChannel.GetTurn().GetId()].Slack)
		for name, mutate := range map[string]func(*foundryv1.SendFoundryAgentMessageRequest){
			"on the site": func(r *foundryv1.SendFoundryAgentMessageRequest) {
				asker("c3", "U0ADA0001", true)(r)
				r.Surface = foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_UNSPECIFIED
			},
			"not a Slack id":     asker("c3", "ada; drop", true),
			"private, but whose": asker("c3", "", true),
		} {
			_, err := send(f, mutate)
			assert.Equal(t, codes.InvalidArgument, status.Code(err), name)
		}
	})
	t.Run("read-only", func(t *testing.T) {
		f := newAgentFixture(t)
		readOnly := func(r *foundryv1.SendFoundryAgentMessageRequest) { r.ReadOnly = true }
		resp, err := send(f, readOnly)
		require.NoError(t, err)
		assert.True(t, f.store.turns[resp.GetTurn().GetId()].ReadOnly, "any caller narrows its turn")
		again, err := send(f, readOnly)
		require.NoError(t, err)
		assert.Equal(t, resp.GetTurn().GetId(), again.GetTurn().GetId())
		_, err = send(f, nil)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "the same token, not read-only, is another message")
	})
	t.Run("malformed", func(t *testing.T) {
		f := newAgentFixture(t)
		for name, mutate := range map[string]func(*foundryv1.SendFoundryAgentMessageRequest){
			"no token":   func(r *foundryv1.SendFoundryAgentMessageRequest) { r.ClientToken = "" },
			"long token": func(r *foundryv1.SendFoundryAgentMessageRequest) { r.ClientToken = strings.Repeat("c", 65) },
			"no text":    func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Input = textInput("   ") },
			"no input":   func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Input = nil },
			"long text": func(r *foundryv1.SendFoundryAgentMessageRequest) {
				r.Input = textInput(strings.Repeat("é", maxAgentMessageChars+1))
			},
			"bad thread":     func(r *foundryv1.SendFoundryAgentMessageRequest) { r.ThreadId = "a/b" },
			"bad page":       func(r *foundryv1.SendFoundryAgentMessageRequest) { r.PageContext.OntologyId = "x y" },
			"load, no owner": func(r *foundryv1.SendFoundryAgentMessageRequest) { r.PageContext.OntologyId = "" },
			"bad dashboard":  func(r *foundryv1.SendFoundryAgentMessageRequest) { r.PageContext.DashboardId = "a/b" },
			"a card that isn't hex": func(r *foundryv1.SendFoundryAgentMessageRequest) {
				r.PageContext.ReviewCardId = strings.Repeat("G", 64)
			},
			"a card in capitals": func(r *foundryv1.SendFoundryAgentMessageRequest) {
				r.PageContext.ReviewCardId = strings.Repeat("AB", 32)
			},
			"a short card": func(r *foundryv1.SendFoundryAgentMessageRequest) { r.PageContext.ReviewCardId = "ab" },
			"a card, no ontology": func(r *foundryv1.SendFoundryAgentMessageRequest) {
				r.PageContext = &foundryv1.FoundryAgentPageContext{ReviewCardId: strings.Repeat("ab", 32)}
			},
		} {
			_, err := send(f, mutate)
			assert.Equal(t, codes.InvalidArgument, status.Code(err), name)
		}
	})
	t.Run("a review card the person decides", func(t *testing.T) {
		f := newAgentFixture(t)
		card := strings.Repeat("ab", 32)
		resp, err := send(f, func(r *foundryv1.SendFoundryAgentMessageRequest) {
			r.PageContext = &foundryv1.FoundryAgentPageContext{OntologyId: "ont-1", ReviewCardId: card}
		})
		require.NoError(t, err)
		assert.Equal(t, card, resp.GetTurn().GetPageContext().GetReviewCardId(), "the thread echoes it")
		assert.JSONEq(t, `{"ontology_id":"ont-1","review_card_id":"`+card+`"}`, string(f.store.turns[resp.GetTurn().GetId()].PageContext))
	})
	t.Run("a dashboard the person looks at", func(t *testing.T) {
		f := newAgentFixture(t)
		resp, err := send(f, func(r *foundryv1.SendFoundryAgentMessageRequest) {
			r.PageContext = &foundryv1.FoundryAgentPageContext{DashboardId: "dash-1"}
		})
		require.NoError(t, err)
		assert.Equal(t, "dash-1", resp.GetTurn().GetPageContext().GetDashboardId())
		assert.JSONEq(t, `{"dashboard_id":"dash-1"}`, string(f.store.turns[resp.GetTurn().GetId()].PageContext))
	})
	t.Run("the page that starts a new automation", func(t *testing.T) {
		f := newAgentFixture(t)
		resp, err := send(f, func(r *foundryv1.SendFoundryAgentMessageRequest) {
			r.PageContext = &foundryv1.FoundryAgentPageContext{NewAutomation: true}
		})
		require.NoError(t, err)
		assert.True(t, resp.GetTurn().GetPageContext().GetNewAutomation())
		assert.JSONEq(t, `{"new_automation":true}`, string(f.store.turns[resp.GetTurn().GetId()].PageContext))
	})
	t.Run("the browser's time zone", func(t *testing.T) {
		f := newAgentFixture(t)
		resp, err := send(f, func(r *foundryv1.SendFoundryAgentMessageRequest) {
			r.PageContext = &foundryv1.FoundryAgentPageContext{NewAutomation: true, TimeZone: "America/New_York"}
		})
		require.NoError(t, err)
		assert.Equal(t, "America/New_York", resp.GetTurn().GetPageContext().GetTimeZone())
		assert.JSONEq(t, `{"new_automation":true,"time_zone":"America/New_York"}`, string(f.store.turns[resp.GetTurn().GetId()].PageContext))
	})
	t.Run("a time zone that isn't one is dropped, not refused", func(t *testing.T) {
		for i, zone := range []string{"Mars/Olympus", "Local", "New York", "../../etc/passwd", strings.Repeat("A", 65), "Etc/Unknown"} {
			f := newAgentFixture(t)
			resp, err := send(f, func(r *foundryv1.SendFoundryAgentMessageRequest) {
				r.ClientToken = "tz-" + strconv.Itoa(i)
				r.PageContext = &foundryv1.FoundryAgentPageContext{TimeZone: zone}
			})
			require.NoError(t, err, zone)
			assert.Empty(t, resp.GetTurn().GetPageContext().GetTimeZone(), zone)
			assert.Nil(t, f.store.turns[resp.GetTurn().GetId()].PageContext, "nothing else, so no page context: %s", zone)
		}
	})
	t.Run("another user's thread isn't found", func(t *testing.T) {
		f := newAgentFixture(t)
		f.store.threads["th-eve"] = &foundrymodel.FoundryAgentThread{ID: "th-eve", WorkspaceID: "ws-1", Principal: foundrymodel.AgentPerson{UserID: "user-eve"}}
		_, err := send(f, func(r *foundryv1.SendFoundryAgentMessageRequest) { r.ThreadId = "th-eve" })
		assert.Equal(t, codes.NotFound, status.Code(err))
		_, err = f.s.GetFoundryAgentThread(personCtx, &foundryv1.GetFoundryAgentThreadRequest{WorkspaceId: "ws-1", Id: "th-eve"})
		assert.Equal(t, codes.NotFound, status.Code(err))
	})
	t.Run("refusals keep their reasons", func(t *testing.T) {
		for reason, want := range map[foundrymodel.FoundryAgentRefusalReason]string{
			foundrymodel.FoundryAgentThreadBusy: "FOUNDRY_AGENT_THREAD_BUSY", foundrymodel.FoundryAgentBudget: "FOUNDRY_AGENT_BUDGET",
			foundrymodel.FoundryAgentSlackSearched: "FOUNDRY_AGENT_THREAD_SLACK_SEARCHED",
			foundrymodel.FoundryAgentMailRead:      "FOUNDRY_AGENT_THREAD_MAIL_READ",
		} {
			f := newAgentFixture(t)
			f.store.refusal = foundrymodel.FoundryAgentRefusal{Reason: reason, Detail: "no"}
			_, err := send(f, nil)
			assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			assert.Equal(t, want, reasonOf(err))
		}
		f := newAgentFixture(t)
		f.store.refusal = foundrymodel.FoundryAgentRefusal{Reason: foundrymodel.FoundryAgentPerHour, Detail: "slow down"}
		_, err := send(f, nil)
		assert.Equal(t, codes.ResourceExhausted, status.Code(err))
	})
}

// textInput is a message's text, as a request's input.
func textInput(text string) *foundryv1.SendFoundryAgentMessageRequest_Text {
	return &foundryv1.SendFoundryAgentMessageRequest_Text{Text: text}
}

// The person answers the questions their thread's newest turn asked, checked
// against them, as the next turn, opened by an answers event.
func TestSendFoundryAgentAnswers(t *testing.T) {
	// asking is a thread whose turn turn-ask asked three questions: a choice
	// of one, a free one, and an optional choice of several.
	asking := func(t *testing.T) agentFixture {
		f := newAgentFixture(t)
		f.store.threads["th-1"] = &foundrymodel.FoundryAgentThread{ID: "th-1", WorkspaceID: "ws-1", Principal: foundrymodel.AgentPerson{UserID: person.UserID}, Runtime: foundrymodel.FoundryAgentRuntimeAPI}
		f.store.turns["turn-ask"] = &foundrymodel.FoundryAgentTurn{ID: "turn-ask", WorkspaceID: "ws-1", ThreadID: "th-1", Principal: foundrymodel.AgentPerson{UserID: person.UserID},
			Kind: foundrymodel.FoundryAgentTurnMessage, Input: "Build me an ontology", Status: foundrymodel.FoundryAgentTurnDone,
			Asked: &foundrymodel.FoundryAgentAsked{Questions: []agentquestion.Question{
				{ID: "q1", Header: "Ontology", Text: "Which ontology?", Blocking: true,
					Choice: &agentquestion.Choice{Options: []agentquestion.Option{{Label: "Sales graph"}, {Label: "A new one"}}}, Recommended: "Sales graph"},
				{ID: "q2", Text: "What should it answer?", Blocking: true},
				{ID: "q3", Text: "Which sources?", Choice: &agentquestion.Choice{Options: []agentquestion.Option{{Label: "Stripe"}, {Label: "Documents"}}, Multiple: true}},
			}}}
		return f
	}
	answers := func(turnID string, given ...*foundryv1.AgentQuestionAnswer) *foundryv1.SendFoundryAgentMessageRequest {
		return &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: "ws-1", ThreadId: "th-1", ClientToken: "c-answers",
			Input: &foundryv1.SendFoundryAgentMessageRequest_Answers{Answers: &foundryv1.FoundryAgentAnswers{TurnId: turnID, Answers: given}}}
	}
	sales := &foundryv1.AgentQuestionAnswer{QuestionId: "q1", Options: []string{"Sales graph"}}
	why := &foundryv1.AgentQuestionAnswer{QuestionId: "q2", Text: " Which customers churn? "}

	t.Run("queues the answers as the next turn", func(t *testing.T) {
		f := asking(t)
		resp, err := f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, sales))
		require.NoError(t, err)
		turn := resp.GetTurn()
		assert.Equal(t, "answers", turn.GetKind())
		assert.Empty(t, turn.GetText())
		assert.Equal(t, "turn-ask", turn.GetAnswers().GetTurnId())
		require.Len(t, turn.GetAnswers().GetAnswers(), 2, "the optional question is left to the Assistant")
		assert.Equal(t, []string{"Sales graph"}, turn.GetAnswers().GetAnswers()[0].GetOptions(), "in the order asked")
		assert.Equal(t, "Which customers churn?", turn.GetAnswers().GetAnswers()[1].GetText())
		stored := f.store.turns[turn.GetId()]
		assert.Equal(t, foundrymodel.FoundryAgentTurnAnswers, stored.Kind)
		assert.Equal(t, "turn-ask", stored.Input)
		require.Len(t, f.store.events[turn.GetId()], 1)
		assert.JSONEq(t, `{"type":"answers","turn_id":"turn-ask","answers":[{"question_id":"q1","options":["Sales graph"]},
			{"question_id":"q2","options":[],"text":"Which customers churn?"}]}`, string(f.store.events[turn.GetId()][0]))

		// The same click is the same answers; other answers under its token aren't.
		again, err := f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, sales))
		require.NoError(t, err)
		assert.Equal(t, turn.GetId(), again.GetTurn().GetId())
		_, err = f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, &foundryv1.AgentQuestionAnswer{QuestionId: "q1", Text: "Neither"}))
		assert.Equal(t, codes.InvalidArgument, status.Code(err))

		// The asking turn shows what it asked.
		asked := agentTurnToProto(f.store.turns["turn-ask"]).GetAsked()
		require.Len(t, asked.GetQuestions(), 3)
		assert.Equal(t, "Sales graph", asked.GetQuestions()[0].GetRecommended())
		assert.True(t, asked.GetQuestions()[2].GetMultiple())
		assert.False(t, asked.GetQuestions()[2].GetBlocking())
		assert.Nil(t, asked.GetGeneration())
	})

	t.Run("refuses answers the questions don't take", func(t *testing.T) {
		for name, req := range map[string]*foundryv1.SendFoundryAgentMessageRequest{
			"a blocking one left out": answers("turn-ask", sales),
			"an option not offered":   answers("turn-ask", why, &foundryv1.AgentQuestionAnswer{QuestionId: "q1", Options: []string{"Renewals"}}),
			"two of a choice of one":  answers("turn-ask", why, &foundryv1.AgentQuestionAnswer{QuestionId: "q1", Options: []string{"Sales graph", "A new one"}}),
			"a question not asked":    answers("turn-ask", why, sales, &foundryv1.AgentQuestionAnswer{QuestionId: "q9", Text: "x"}),
			"no thread": func() *foundryv1.SendFoundryAgentMessageRequest {
				r := answers("turn-ask", why, sales)
				r.ThreadId = ""
				return r
			}(),
		} {
			f := asking(t)
			_, err := f.s.SendFoundryAgentMessage(personCtx, req)
			assert.Equal(t, codes.InvalidArgument, status.Code(err), name)
		}
	})

	t.Run("refuses answers to questions no longer open", func(t *testing.T) {
		f := asking(t)
		f.store.turns["turn-ask"].Asked = nil
		_, err := f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, sales))
		assert.Equal(t, "FOUNDRY_AGENT_QUESTIONS_CLOSED", reasonOf(err), "a turn that asked nothing")
		f = asking(t)
		f.store.refusal = foundrymodel.FoundryAgentRefusal{Reason: foundrymodel.FoundryAgentQuestionsClosed, Detail: "the conversation went on"}
		_, err = f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, sales))
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Equal(t, "FOUNDRY_AGENT_QUESTIONS_CLOSED", reasonOf(err), "the store's check, under the thread's lock")
	})

	t.Run("another's turn, or another thread's, isn't found", func(t *testing.T) {
		f := asking(t)
		f.store.turns["turn-ask"].Principal = foundrymodel.AgentPerson{UserID: "user-eve"}
		_, err := f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, sales))
		assert.Equal(t, codes.NotFound, status.Code(err))
		f = asking(t)
		f.store.turns["turn-ask"].ThreadID = "th-2"
		_, err = f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, sales))
		assert.Equal(t, codes.NotFound, status.Code(err))
	})

	// relaying is asking's thread with the questions relayed from gen-1's
	// round 1, which it waits on.
	relaying := func(t *testing.T) agentFixture {
		f := asking(t)
		f.store.turns["turn-ask"].Asked.Generation = &foundrymodel.FoundryAgentAskedGeneration{OntologyID: "ont-1", GenerationID: "gen-1", Round: 1}
		f.store.generations = map[string]*foundrymodel.OntologyGeneration{"gen-1": {ID: "gen-1", OntologyID: "ont-1",
			Status: foundrymodel.OntologyGenerationNeedsInput, Questions: &foundrymodel.OntologyQuestions{Round: 1}}}
		return f
	}

	// The person's Send answers is their consent: the answers reach the
	// generation at once, as them, with no card and no model in between.
	t.Run("sends a relayed generation's answers to it, then queues the turn", func(t *testing.T) {
		f := relaying(t)
		resp, err := f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, sales))
		require.NoError(t, err)
		require.Len(t, f.loads.answered, 1)
		sent := f.loads.answered[0]
		assert.Equal(t, []any{"ws-1", "ont-1", "gen-1", int32(1), true}, []any{sent.GetWorkspaceId(), sent.GetOntologyId(), sent.GetId(), sent.GetRound(), sent.GetUseDefaults()},
			"the optional question left out is left to the ontology agent")
		require.Len(t, sent.GetAnswers(), 2)
		assert.Equal(t, "Which customers churn?", sent.GetAnswers()[1].GetText())
		assert.Equal(t, []ports.Actor{{Source: ports.SourceUser, UserID: person.UserID, WorkspaceID: "ws-1", Via: ports.ViaFounder}}, f.host.actors,
			"as the person, through Founder")
		assert.Equal(t, "answers", resp.GetTurn().GetKind())
		assert.Empty(t, f.store.actions, "no card")

		// The same click again finds its turn, and sends nothing more.
		f.store.generations["gen-1"].Status = foundrymodel.OntologyGenerationQueued
		again, err := f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, sales))
		require.NoError(t, err)
		assert.Equal(t, resp.GetTurn().GetId(), again.GetTurn().GetId())
		assert.Len(t, f.loads.answered, 1)
	})

	// Answered on the generation's page, or moved on to another round, the
	// draft no longer waits on these: nothing is sent, no turn is queued.
	t.Run("refuses a relayed round the generation no longer waits on", func(t *testing.T) {
		for name, change := range map[string]func(*foundrymodel.OntologyGeneration){
			"answered on its page": func(g *foundrymodel.OntologyGeneration) { g.Status = foundrymodel.OntologyGenerationQueued },
			"another round":        func(g *foundrymodel.OntologyGeneration) { g.Questions.Round = 2 },
			"cancelled":            func(g *foundrymodel.OntologyGeneration) { g.Status = foundrymodel.OntologyGenerationCancelled },
		} {
			f := relaying(t)
			change(f.store.generations["gen-1"])
			_, err := f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, sales))
			assert.Equal(t, "FOUNDRY_AGENT_QUESTIONS_CLOSED", reasonOf(err), name)
			assert.Empty(t, f.loads.answered, name)
			assert.Len(t, f.store.turns, 1, name)
		}
		f := relaying(t)
		f.store.generations = nil
		_, err := f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, sales))
		assert.Equal(t, "FOUNDRY_AGENT_QUESTIONS_CLOSED", reasonOf(err), "deleted")
		// Nor once the questions closed in the thread: nothing reaches the draft.
		f = relaying(t)
		f.store.turns["turn-ask"].Status = foundrymodel.FoundryAgentTurnRunning
		_, err = f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, sales))
		assert.Equal(t, "FOUNDRY_AGENT_QUESTIONS_CLOSED", reasonOf(err), "the asking turn not done")
		assert.Empty(t, f.loads.answered)
	})

	t.Run("queues nothing when the answers aren't sent", func(t *testing.T) {
		f := relaying(t)
		f.loads.err = status.Error(codes.PermissionDenied, "only owners and admins answer")
		_, err := f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, sales))
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Contains(t, status.Convert(err).Message(), "your answers weren't sent to the draft")
		assert.Len(t, f.store.turns, 1)
	})

	// The draft has them: only the Assistant's reply is refused, and the
	// refusal says so.
	t.Run("says the answers were sent when only the turn is refused", func(t *testing.T) {
		f := relaying(t)
		f.store.refusal = foundrymodel.FoundryAgentRefusal{Reason: foundrymodel.FoundryAgentPerHour, Detail: "slow down"}
		_, err := f.s.SendFoundryAgentMessage(personCtx, answers("turn-ask", why, sales))
		assert.Equal(t, codes.ResourceExhausted, status.Code(err))
		assert.Contains(t, status.Convert(err).Message(), "your answers reached the draft, which carries on from them, but Founder can't reply: slow down")
		assert.Len(t, f.loads.answered, 1)
	})

	t.Run("a relayed generation's questions show which", func(t *testing.T) {
		f := asking(t)
		f.store.turns["turn-ask"].Asked.Generation = &foundrymodel.FoundryAgentAskedGeneration{OntologyID: "ont-1", GenerationID: "gen-1", Round: 2}
		g := agentTurnToProto(f.store.turns["turn-ask"]).GetAsked().GetGeneration()
		assert.Equal(t, "ont-1", g.GetOntologyId())
		assert.Equal(t, "gen-1", g.GetGenerationId())
		assert.EqualValues(t, 2, g.GetRound())
	})
}

func TestExecuteFoundryAgentAction(t *testing.T) {
	execute := func(f agentFixture, ctx context.Context, id, hash string) (*foundryv1.FoundryAgentActionResponse, error) {
		return f.s.ExecuteFoundryAgentAction(ctx, &foundryv1.ExecuteFoundryAgentActionRequest{WorkspaceId: "ws-1", Id: id, PayloadHash: hash})
	}
	t.Run("runs once, as the clicker, and the agent goes on", func(t *testing.T) {
		f := newAgentFixture(t)
		a := f.prepared(t, "act-1")
		resp, err := execute(f, personCtx, "act-1", a.PayloadHash)
		require.NoError(t, err)
		assert.Equal(t, "succeeded", resp.GetAction().GetStatus())
		assert.Contains(t, resp.GetAction().GetResultJson(), "load-9")
		assert.Equal(t, 1, f.loads.calls)
		assert.Equal(t, []ports.Actor{{Source: ports.SourceUser, UserID: person.UserID, WorkspaceID: "ws-1", Via: ports.ViaFounder}}, f.host.actors,
			"the session is the clicker's, now, in the action's workspace, through Founder")
		require.Len(t, f.host.deadlines, 1, "a click's run has a deadline")
		assert.Less(t, f.host.deadlines[0], foundrymodel.FoundryAgentExecutingFor, "it ends before a send reads it as unknown")
		next := resp.GetContinuation()
		assert.Equal(t, "action_result", next.GetKind())
		assert.Equal(t, "act-1", next.GetActionId())
		assert.Contains(t, string(f.store.events[next.GetId()][0]), `"type":"action_result"`)
		_, err = execute(f, personCtx, "act-1", a.PayloadHash)
		assert.Equal(t, "FOUNDRY_AGENT_ACTION_NOT_PREPARED", reasonOf(err), "a double click runs once")
		assert.Equal(t, 1, f.loads.calls)
	})
	t.Run("a click in Slack runs it through Slack", func(t *testing.T) {
		f := newAgentFixture(t)
		a := f.prepared(t, "act-1")
		inSlack := person
		inSlack.Via = ports.ViaSlack
		_, err := execute(f, ports.WithActor(context.Background(), inSlack), "act-1", a.PayloadHash)
		require.NoError(t, err)
		assert.Equal(t, []ports.Actor{{Source: ports.SourceUser, UserID: person.UserID, WorkspaceID: "ws-1", Via: ports.ViaSlack}}, f.host.actors,
			"attributed as the click came")
	})
	t.Run("another user's action isn't found", func(t *testing.T) {
		f := newAgentFixture(t)
		a := f.prepared(t, "act-1")
		_, err := execute(f, ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceUser, UserID: "user-eve"}), "act-1", a.PayloadHash)
		assert.Equal(t, codes.NotFound, status.Code(err))
		assert.Zero(t, f.loads.calls)
	})
	t.Run("another payload is refused", func(t *testing.T) {
		f := newAgentFixture(t)
		f.prepared(t, "act-1")
		_, err := execute(f, personCtx, "act-1", "nothex")
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		_, err = execute(f, personCtx, "act-1", strings.Repeat("a", 64))
		assert.Equal(t, "FOUNDRY_AGENT_ACTION_CHANGED", reasonOf(err))
	})
	t.Run("an expired card asks for a refresh", func(t *testing.T) {
		f := newAgentFixture(t)
		a := f.prepared(t, "act-1")
		f.store.refusal = foundrymodel.FoundryAgentRefusal{Reason: foundrymodel.FoundryAgentExpired, Detail: "expired"}
		_, err := execute(f, personCtx, "act-1", a.PayloadHash)
		assert.Equal(t, "FOUNDRY_AGENT_ACTION_EXPIRED", reasonOf(err))
	})
	t.Run("a lost answer is unknown, a refusal failed", func(t *testing.T) {
		for want, backendErr := range map[string]error{"unknown": status.Error(codes.Unavailable, "gone"), "failed": status.Error(codes.FailedPrecondition, "over the cap")} {
			f := newAgentFixture(t)
			a := f.prepared(t, "act-1")
			f.loads.err = backendErr
			resp, err := execute(f, personCtx, "act-1", a.PayloadHash)
			require.NoError(t, err)
			assert.Equal(t, want, resp.GetAction().GetStatus())
			assert.NotEmpty(t, resp.GetAction().GetError())
			assert.NotNil(t, resp.GetContinuation(), "the agent learns how it ended")
		}
	})
	t.Run("a session that won't open runs nothing", func(t *testing.T) {
		f := newAgentFixture(t)
		a := f.prepared(t, "act-1")
		f.host.err = errors.New("hydrate failed")
		resp, err := execute(f, personCtx, "act-1", a.PayloadHash)
		require.NoError(t, err)
		assert.Equal(t, "failed", resp.GetAction().GetStatus())
		assert.Zero(t, f.loads.calls)
	})
	t.Run("a token sealed for another action doesn't open", func(t *testing.T) {
		f := newAgentFixture(t)
		a := f.prepared(t, "act-1")
		other := f.prepared(t, "act-2")
		mine, theirs := a.Approval.(foundrymodel.PersonApproval), other.Approval.(foundrymodel.PersonApproval)
		mine.TokenSealed, mine.KeyID = theirs.TokenSealed, theirs.KeyID
		a.Approval = mine
		resp, err := execute(f, personCtx, "act-1", a.PayloadHash)
		require.NoError(t, err)
		assert.Equal(t, "failed", resp.GetAction().GetStatus())
		assert.Zero(t, f.loads.calls)
	})
	t.Run("a helper's thread goes on only while a helper runs it", func(t *testing.T) {
		f, hosts := withHosts(t)
		hosts.set("ws-1", foundrymodel.FoundryAgentRuntimeCodex)
		a := f.prepared(t, "act-1")
		f.store.threads["th-1"].Runtime = foundrymodel.FoundryAgentRuntimeCodex
		resp, err := execute(f, personCtx, "act-1", a.PayloadHash)
		require.NoError(t, err)
		assert.Equal(t, "succeeded", resp.GetAction().GetStatus(), "the click runs")
		assert.Nil(t, resp.GetContinuation(), "no helper runs Codex: a turn queued for none would only wait")

		b := f.prepared(t, "act-2")
		f.store.threads["th-1"].Runtime = foundrymodel.FoundryAgentRuntimeClaudeCode
		resp, err = execute(f, personCtx, "act-2", b.PayloadHash)
		require.NoError(t, err)
		assert.NotNil(t, resp.GetContinuation(), "Ada's Mac runs Claude Code")

		hosts.hosts = nil
		c := f.prepared(t, "act-3")
		f.store.threads["th-1"].Runtime = foundrymodel.FoundryAgentRuntimeClaudeCode
		resp, err = execute(f, personCtx, "act-3", c.PayloadHash)
		require.NoError(t, err)
		assert.Nil(t, resp.GetContinuation(), "a helper just revoked runs nothing more")
	})
	t.Run("a helper's thread goes on on the install's provider once the workspace runs there again", func(t *testing.T) {
		f, hosts := withHosts(t)
		hosts.hosts = nil
		a := f.prepared(t, "act-1")
		f.store.threads["th-1"].Runtime, f.store.threads["th-1"].RuntimeSessionID = foundrymodel.FoundryAgentRuntimeCodex, "s-1"
		resp, err := execute(f, personCtx, "act-1", a.PayloadHash)
		require.NoError(t, err)
		require.NotNil(t, resp.GetContinuation(), "the workspace runs on Foundry's worker: the thread goes on there")
		assert.Equal(t, foundrymodel.FoundryAgentRuntimeAPI, f.store.threads["th-1"].Runtime)
		assert.Empty(t, f.store.threads["th-1"].RuntimeSessionID, "the helper's session is forgotten")

		// A runtime that can't be read leaves the thread on its helper, and
		// ends with its click.
		b := f.prepared(t, "act-2")
		f.store.threads["th-1"].Runtime, f.store.threads["th-1"].RuntimeSessionID = foundrymodel.FoundryAgentRuntimeCodex, "s-2"
		hosts.runtimeRefusal = errors.New("directory down")
		resp, err = execute(f, personCtx, "act-2", b.PayloadHash)
		require.NoError(t, err)
		assert.Equal(t, "succeeded", resp.GetAction().GetStatus())
		assert.Nil(t, resp.GetContinuation())
		assert.Equal(t, foundrymodel.FoundryAgentRuntimeCodex, f.store.threads["th-1"].Runtime)
		assert.Equal(t, "s-2", f.store.threads["th-1"].RuntimeSessionID)
	})
	t.Run("a helper's thread on a host without helpers ends with its click", func(t *testing.T) {
		f := newAgentFixture(t)
		a := f.prepared(t, "act-1")
		f.store.threads["th-1"].Runtime = foundrymodel.FoundryAgentRuntimeClaudeCode
		resp, err := execute(f, personCtx, "act-1", a.PayloadHash)
		require.NoError(t, err)
		assert.Nil(t, resp.GetContinuation())
	})
	t.Run("a host without sessions refuses", func(t *testing.T) {
		f := newAgentFixture(t)
		a := f.prepared(t, "act-1")
		f.s.deps.AgentSessions = nil
		_, err := execute(f, personCtx, "act-1", a.PayloadHash)
		assert.Equal(t, codes.Unavailable, status.Code(err))
	})
}

func TestRefreshAndDismissFoundryAgentAction(t *testing.T) {
	f := newAgentFixture(t)
	a := f.prepared(t, "act-1")
	a.Status = foundrymodel.FoundryAgentActionExpired
	before := f.confirm.prepared
	resp, err := f.s.RefreshFoundryAgentAction(personCtx, &foundryv1.RefreshFoundryAgentActionRequest{WorkspaceId: "ws-1", Id: "act-1"})
	require.NoError(t, err)
	assert.Equal(t, "prepared", resp.GetAction().GetStatus())
	assert.Equal(t, before+1, f.confirm.prepared, "no model: the same payload, confirmed again")
	confirmation := a.Approval.(foundrymodel.PersonApproval)
	token, err := f.s.deps.ConnectorKeys.Open(confirmation.TokenSealed, confirmation.KeyID, a.ID)
	require.NoError(t, err)
	assert.Equal(t, "hlxc_new", string(token))
	assert.Equal(t, []ports.Actor{{Source: ports.SourceUser, UserID: person.UserID, WorkspaceID: "ws-1", Via: ports.ViaFounder}}, f.host.actors,
		"drawn again as the clicker, through Founder")
	_, err = f.s.RefreshFoundryAgentAction(ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceUser, UserID: "user-eve"}),
		&foundryv1.RefreshFoundryAgentActionRequest{WorkspaceId: "ws-1", Id: "act-1"})
	assert.Equal(t, codes.NotFound, status.Code(err))

	dismissed, err := f.s.DismissFoundryAgentAction(personCtx, &foundryv1.DismissFoundryAgentActionRequest{WorkspaceId: "ws-1", Id: "act-1"})
	require.NoError(t, err)
	assert.Equal(t, "dismissed", dismissed.GetAction().GetStatus())
	assert.Empty(t, f.store.finished, "dismissing starts no turn")
}

// A refresh draws the card again as its clicker reads the workspace now,
// in the same write as its new confirmation; what its checks refuse is
// refused, and leaves the action as it was.
func TestRefreshDrawsTheCardAgain(t *testing.T) {
	refresh := func(f agentFixture) (*foundryv1.FoundryAgentActionResponse, error) {
		return f.s.RefreshFoundryAgentAction(personCtx, &foundryv1.RefreshFoundryAgentActionRequest{WorkspaceId: "ws-1", Id: "act-1"})
	}
	t.Run("the current load named as it is now", func(t *testing.T) {
		f := newAgentFixture(t)
		a := f.preparedAs(t, "act-1", integration.FoundryOperationInput{Operation: "set_current_load", Target: "ontology:ws-1/ont-1",
			Payload: map[string]any{"load_id": "load-2"}})
		a.Status, a.Display = foundrymodel.FoundryAgentActionExpired, json.RawMessage(`{"ontology":{"id":"ont-1"},"load":{"id":"load-2"},"current":{"id":"load-1"}}`)
		f.store.currentLoad = "load-7"
		resp, err := refresh(f)
		require.NoError(t, err)
		var d foundryagent.SetCurrentLoadDisplay
		require.NoError(t, json.Unmarshal([]byte(resp.GetAction().GetDisplayJson()), &d))
		require.NotNil(t, d.Current)
		assert.Equal(t, "load-7", d.Current.ID, "in place of the load current now")
		assert.Equal(t, foundryagent.Ref{ID: "ont-1", Name: "Sales graph"}, d.Ontology)
	})
	t.Run("a review the current load no longer holds", func(t *testing.T) {
		f := newAgentFixture(t)
		a := f.preparedAs(t, "act-1", integration.FoundryOperationInput{Operation: "settle_review", Target: "ontology:ws-1/ont-1",
			Payload: map[string]any{"review_id": "r-1", "decision": map[string]any{"release": map[string]any{"statement_hash": agentStatement}}}})
		a.Status = foundrymodel.FoundryAgentActionExpired
		before := *a
		f.reviews.reviews = nil
		_, err := refresh(f)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Contains(t, status.Convert(err).Message(), "holds no review r-1")
		assert.Equal(t, before, *a, "nothing of it changes")
	})
	t.Run("a statement that reads differently now", func(t *testing.T) {
		f := newAgentFixture(t)
		a := f.preparedAs(t, "act-1", integration.FoundryOperationInput{Operation: "settle_review", Target: "ontology:ws-1/ont-1",
			Payload: map[string]any{"review_id": "r-1", "decision": map[string]any{"release": map[string]any{"statement_hash": agentStatement}}}})
		a.Status = foundrymodel.FoundryAgentActionExpired
		f.reviews.reviews[0].StatementHash = strings.Repeat("cd", 32)
		_, err := refresh(f)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Contains(t, status.Convert(err).Message(), "reads differently now")
	})
	t.Run("an ontology the workspace no longer holds", func(t *testing.T) {
		f := newAgentFixture(t)
		a := f.preparedAs(t, "act-1", integration.FoundryOperationInput{Operation: "create_load", Target: "ontology:ws-1/ont-9",
			Payload: map[string]any{"version_id": "ver-1"}})
		a.Status = foundrymodel.FoundryAgentActionExpired
		_, err := refresh(f)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Contains(t, status.Convert(err).Message(), "holds no ontology ont-9")
	})
}

// Every operation the Assistant prepares runs from its person's click
// through its own backend call, once, and its card refreshes without a
// model. What the person may no longer do fails, running nothing.
func TestEveryAssistantOperationRunsFromAClick(t *testing.T) {
	hash := agentStatement
	for _, c := range []struct {
		input  integration.FoundryOperationInput
		method string
	}{
		{integration.FoundryOperationInput{Operation: "create_ontology", Target: "tenant:t-1", Payload: map[string]any{"name": "Renewals"}}, "CreateFoundryOntology"},
		{integration.FoundryOperationInput{Operation: "generate_ontology", Target: "ontology:ws-1/ont-1", Payload: map[string]any{"goal": "Renewals"}}, "GenerateOntology"},
		{integration.FoundryOperationInput{Operation: "set_current_version", Target: "ontology:ws-1/ont-1",
			Payload: map[string]any{"version_id": "ver-2", "expected_current_version_id": "ver-1"}}, "SetCurrentOntologyVersion"},
		{integration.FoundryOperationInput{Operation: "create_load", Target: "ontology:ws-1/ont-1", Payload: map[string]any{"version_id": "ver-1"}}, "CreateFoundryLoad"},
		{integration.FoundryOperationInput{Operation: "set_current_load", Target: "ontology:ws-1/ont-1", Payload: map[string]any{"load_id": "load-1"}}, "SetCurrentFoundryLoad"},
		{integration.FoundryOperationInput{Operation: "revise_version", Target: "ontology:ws-1/ont-1", Payload: map[string]any{"version_id": "ver-1",
			"edits": []any{map[string]any{"remove": map[string]any{"item_id": "rule.old"}}}}}, "ReviseOntologyVersion"},
		{integration.FoundryOperationInput{Operation: "sync_connector", Target: "connector:ws-1/c-1", Payload: map[string]any{}}, "SyncConnector"},
		{integration.FoundryOperationInput{Operation: "create_document_set", Target: "ontology:ws-1/ont-1", Payload: map[string]any{"name": "Leases"}},
			"CreateFoundryOntologyDocumentSet"},
		{integration.FoundryOperationInput{Operation: "update_document_set", Target: "ontology:ws-1/ont-1", Payload: map[string]any{"set_id": "set-1", "name": "Signed"}},
			"UpdateFoundryOntologyDocumentSet"},
		{integration.FoundryOperationInput{Operation: "move_document", Target: "ontology:ws-1/ont-1", Payload: map[string]any{"document_id": "doc-1", "set_id": "set-2"}},
			"MoveFoundryOntologyDocument"},
		{integration.FoundryOperationInput{Operation: "settle_review", Target: "ontology:ws-1/ont-1", Payload: map[string]any{"review_id": "r-1",
			"decision": map[string]any{"release": map[string]any{"statement_hash": hash}}}}, "SettleFoundryReview"},
	} {
		t.Run(c.input.Operation, func(t *testing.T) {
			f := newAgentFixture(t)
			a := f.preparedAs(t, "act-1", c.input)
			a.Status = foundrymodel.FoundryAgentActionExpired
			refreshed, err := f.s.RefreshFoundryAgentAction(personCtx, &foundryv1.RefreshFoundryAgentActionRequest{WorkspaceId: "ws-1", Id: "act-1"})
			require.NoError(t, err)
			assert.Equal(t, "prepared", refreshed.GetAction().GetStatus())
			assert.True(t, json.Valid([]byte(refreshed.GetAction().GetDisplayJson())) && refreshed.GetAction().GetDisplayJson() != "",
				"its card is drawn again")
			a.Status = foundrymodel.FoundryAgentActionPrepared
			resp, err := f.s.ExecuteFoundryAgentAction(personCtx, &foundryv1.ExecuteFoundryAgentActionRequest{WorkspaceId: "ws-1", Id: "act-1", PayloadHash: a.PayloadHash})
			require.NoError(t, err)
			assert.Equal(t, "succeeded", resp.GetAction().GetStatus(), resp.GetAction().GetError())
			assert.Equal(t, []string{c.method}, f.loads.ran)
			assert.Equal(t, "action_result", resp.GetContinuation().GetKind(), "the agent goes on from it")
		})
	}
	t.Run("what the person may no longer do", func(t *testing.T) {
		f := newAgentFixture(t)
		a := f.preparedAs(t, "act-1", integration.FoundryOperationInput{Operation: "sync_connector", Target: "connector:ws-1/c-1", Payload: map[string]any{}})
		f.host.refuse = status.Error(codes.PermissionDenied, "not an admin")
		resp, err := f.s.ExecuteFoundryAgentAction(personCtx, &foundryv1.ExecuteFoundryAgentActionRequest{WorkspaceId: "ws-1", Id: "act-1", PayloadHash: a.PayloadHash})
		require.NoError(t, err)
		assert.Equal(t, "failed", resp.GetAction().GetStatus())
		assert.Zero(t, f.loads.calls)
		_, err = f.s.RefreshFoundryAgentAction(personCtx, &foundryv1.RefreshFoundryAgentActionRequest{WorkspaceId: "ws-1", Id: "act-1"})
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "nor is it prepared again")
	})
}

// A message picks a model and effort the workspace's setting offers Founder
// (Helix's Claude here: every Claude model, each at three efforts): the turn
// keeps and echoes them, the same token must pick the same, and a pick the
// setting doesn't offer is refused before anything is queued.
func TestSendFoundryAgentMessagePicks(t *testing.T) {
	send := func(f agentFixture, token string, mutate func(*foundryv1.SendFoundryAgentMessageRequest)) (*foundryv1.FoundryAgentTurnResponse, error) {
		req := &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: "ws-1", Input: textInput("Think it through"), ClientToken: token,
			Model: "claude-opus-5-5", Effort: foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_HIGH}
		if mutate != nil {
			mutate(req)
		}
		return f.s.SendFoundryAgentMessage(personCtx, req)
	}
	f := newAgentFixture(t)
	resp, err := send(f, "c1", nil)
	require.NoError(t, err)
	assert.Equal(t, "claude-opus-5-5", resp.GetTurn().GetModel())
	assert.Equal(t, foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_HIGH, resp.GetTurn().GetEffort())
	stored := f.store.turns[resp.GetTurn().GetId()]
	assert.Equal(t, "claude-opus-5-5", stored.Model)
	assert.Equal(t, foundrymodel.FoundryAgentEffortHigh, stored.Effort)
	again, err := send(f, "c1", nil)
	require.NoError(t, err)
	assert.Equal(t, resp.GetTurn().GetId(), again.GetTurn().GetId(), "the same click, the same pick")
	for name, other := range map[string]func(*foundryv1.SendFoundryAgentMessageRequest){
		"another model": func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Model = "claude-haiku-5-5" },
		"another effort": func(r *foundryv1.SendFoundryAgentMessageRequest) {
			r.Effort = foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_LOW
		},
		"no pick": func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Model, r.Effort = "", 0 },
	} {
		_, err := send(f, "c1", other)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "%s: the token was used for another message", name)
	}

	// No pick runs on the setting's ask model, and echoes none.
	plain, err := send(newAgentFixture(t), "c2", func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Model, r.Effort = "", 0 })
	require.NoError(t, err)
	assert.Empty(t, plain.GetTurn().GetModel())
	assert.Equal(t, foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_UNSPECIFIED, plain.GetTurn().GetEffort())
	// An effort alone is the ask model's.
	_, err = send(newAgentFixture(t), "c3", func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Model = "" })
	require.NoError(t, err)

	for name, bad := range map[string]func(*foundryv1.SendFoundryAgentMessageRequest){
		"a model the setting doesn't offer": func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Model = "gpt-6.1-sol" },
		"a Bedrock profile of Claude":       func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Model = "global.anthropic.claude-opus-5-5" },
		"an effort the API doesn't know":    func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Effort = foundryv1.FoundryAgentEffort(9) },
		"a model past 128 characters":       func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Model = strings.Repeat("m", 129) },
		"a model that isn't UTF-8":          func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Model = "claude-\xff" },
	} {
		f := newAgentFixture(t)
		_, err := send(f, "c4", bad)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), name)
		assert.Empty(t, f.store.turns, "%s: nothing is queued", name)
	}

	// With Helix's OpenAI beside its Claude, OpenAI's models may be picked.
	f = newAgentFixture(t)
	withOpenAI := aiConfig(modeCloud, false)
	withOpenAI.Foundry.AI.Extra = map[string]config.AIExtra{"openai": {APIKey: "sk-helix-openai"}}
	f.s.deps.AI = deployment(t, withOpenAI)
	resp, err = send(f, "c5", func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Model = "gpt-6.1-sol" })
	require.NoError(t, err)
	assert.Equal(t, "gpt-6.1-sol", resp.GetTurn().GetModel())
}

// An action's continuation goes on in its turn's pick: the store copies it,
// and the continuation echoes it.
func TestAgentTurnEchoesItsPick(t *testing.T) {
	for effort, proto := range map[foundrymodel.FoundryAgentEffort]foundryv1.FoundryAgentEffort{
		foundrymodel.FoundryAgentEffortDefault: foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_UNSPECIFIED,
		foundrymodel.FoundryAgentEffortLow:     foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_LOW,
		foundrymodel.FoundryAgentEffortMedium:  foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_MEDIUM,
		foundrymodel.FoundryAgentEffortHigh:    foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_HIGH,
	} {
		got := agentTurnToProto(&foundrymodel.FoundryAgentTurn{ID: "t", Kind: foundrymodel.FoundryAgentTurnActionResult, Model: "gpt-6.1-sol", Effort: effort})
		assert.Equal(t, proto, got.GetEffort())
		assert.Equal(t, "gpt-6.1-sol", got.GetModel())
	}
}
