package api

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// googleAsked is person's thread whose newest turn, turn-ask, ended with
// Google asking about two calls.
func googleAsked(t *testing.T) agentFixture {
	t.Helper()
	f := newAgentFixture(t)
	owner := foundrymodel.AgentPerson{UserID: person.UserID}
	started := time.Now().Add(-time.Minute)
	f.store.threads["th-1"] = &foundrymodel.FoundryAgentThread{ID: "th-1", WorkspaceID: "ws-1", Principal: owner, Runtime: foundrymodel.FoundryAgentRuntimeAPI}
	f.store.turns["turn-ask"] = &foundrymodel.FoundryAgentTurn{ID: "turn-ask", WorkspaceID: "ws-1", ThreadID: "th-1", Principal: owner,
		Kind: foundrymodel.FoundryAgentTurnMessage, Input: "Any mail from Grace?", Status: foundrymodel.FoundryAgentTurnDone, StartedAt: &started,
		Asked: foundrymodel.GmailAsked()}
	f.store.approvals = map[string]*foundrymodel.GmailApproval{"turn-ask": googleApproval(t, f.s.deps.ConnectorKeys, "turn-ask")}
	return f
}

// googleApproval is Google asking about a search and a thread in turnID.
func googleApproval(t *testing.T, keys *secretbox.Keyring, turnID string) *foundrymodel.GmailApproval {
	t.Helper()
	sealed, keyID, err := keys.Seal([]byte(`{"asks":[
		{"id":"toolu_1","tool":"search_threads","request":"approval_choice","field":"approval_choice","state":"canary-state","message":"canary-message","title":"canary-title",
		 "choices":[{"value":"ALLOW_ONCE","label":"Allow once"},{"value":"DENY_ONCE","label":"Deny once"}]},
		{"id":"toolu_2","tool":"get_thread","request":"approval_choice","field":"approval_choice","state":"canary-state","message":"canary-message","title":"canary-title",
		 "choices":[{"value":"DENY_ONCE","label":"Deny once"},{"value":"ALLOW_TOOL_ALWAYS","label":"Always allow"}]}]}`), foundrymodel.GmailApprovalContext(turnID))
	require.NoError(t, err)
	return &foundrymodel.GmailApproval{TurnID: turnID, Sealed: sealed, KeyID: keyID}
}

// googleAnswers are a Send of the person's choices, the first call's then the
// second's.
func googleAnswers(token string, values ...string) *foundryv1.SendFoundryAgentMessageRequest {
	var given []*foundryv1.AgentQuestionAnswer
	for i, value := range values {
		given = append(given, &foundryv1.AgentQuestionAnswer{QuestionId: []string{"toolu_1", "toolu_2", "toolu_3"}[i], Options: []string{value}})
	}
	return &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: "ws-1", ThreadId: "th-1", ClientToken: token,
		Input: &foundryv1.SendFoundryAgentMessageRequest_Answers{Answers: &foundryv1.FoundryAgentAnswers{TurnId: "turn-ask", Answers: given}}}
}

func getThread(t *testing.T, f agentFixture, ctx context.Context) *foundryv1.FoundryAgentThreadResponse {
	t.Helper()
	got, err := f.s.GetFoundryAgentThread(ctx, &foundryv1.GetFoundryAgentThreadRequest{WorkspaceId: "ws-1", Id: "th-1"})
	require.NoError(t, err)
	return got
}

func asText(t *testing.T, m proto.Message) string {
	t.Helper()
	raw, err := protojson.Marshal(m)
	require.NoError(t, err)
	return string(raw)
}

// The person reads what Google asks in their thread alone, answers with its
// own values, and neither the turn nor its event says what they chose.
func TestThePersonAnswersGoogle(t *testing.T) {
	f := googleAsked(t)
	asks := getThread(t, f, personCtx).GetTurns()[0].GetAsked().GetGmail().GetAsks()
	require.Len(t, asks, 2)
	assert.True(t, proto.Equal(&foundryv1.FoundryAgentGmailAsk{Id: "toolu_1", Tool: "search_threads", Message: "canary-message", Title: "canary-title",
		Choices: []*foundryv1.FoundryAgentGmailChoice{{Value: "ALLOW_ONCE", Label: "Allow once"}, {Value: "DENY_ONCE", Label: "Deny once"}}}, asks[0]))
	assert.Equal(t, "get_thread", asks[1].GetTool())
	assert.NotContains(t, asText(t, getThread(t, f, personCtx)), "canary-state", "what goes back to Google is Foundry's to keep")

	sent, err := f.s.SendFoundryAgentMessage(personCtx, googleAnswers("c-1", "ALLOW_ONCE", "DENY_ONCE"))
	require.NoError(t, err)
	turn := sent.GetTurn()
	assert.Equal(t, "answers", turn.GetKind())
	assert.Equal(t, "turn-ask", turn.GetAnswers().GetTurnId())
	assert.Empty(t, turn.GetAnswers().GetAnswers())
	assert.Equal(t, []foundrymodel.GmailChoice{{CallID: "toolu_1", Value: "ALLOW_ONCE"}, {CallID: "toolu_2", Value: "DENY_ONCE"}}, f.store.approvals["turn-ask"].Choices)
	require.Len(t, f.store.events[turn.GetId()], 1)
	assert.JSONEq(t, `{"type":"answers","turn_id":"turn-ask","answers":[]}`, string(f.store.events[turn.GetId()][0]))

	// The same click finds its turn; other choices are another client
	// token's, and the questions are closed by then.
	again, err := f.s.SendFoundryAgentMessage(personCtx, googleAnswers("c-1", "ALLOW_ONCE", "DENY_ONCE"))
	require.NoError(t, err)
	assert.Equal(t, turn.GetId(), again.GetTurn().GetId())
	_, err = f.s.SendFoundryAgentMessage(personCtx, googleAnswers("c-2", "DENY_ONCE", "DENY_ONCE"))
	assert.Equal(t, "FOUNDRY_AGENT_QUESTIONS_CLOSED", reasonOf(err))
	assert.Len(t, f.store.turns, 2)
	f.store.turns[turn.GetId()].CreatedAt = time.Now()
	shown := asText(t, getThread(t, f, personCtx))
	assert.NotContains(t, shown, "canary", "closed")
	assert.NotContains(t, shown, "_ONCE")
}

// No one but the person, from Foundry's site, answers Google or reads what it
// asks, and nothing is queued for anyone else.
func TestOnlyThePersonAnswersGoogle(t *testing.T) {
	caller := func(a ports.Actor) context.Context { return ports.WithActor(context.Background(), a) }
	owns := person.UserID
	for name, c := range map[string]struct {
		ctx    context.Context
		req    func(*foundryv1.SendFoundryAgentMessageRequest)
		code   codes.Code
		reason string
	}{
		"an agent through the MCP": {ctx: caller(ports.Actor{Source: ports.SourceMCP, UserID: owns}), code: codes.PermissionDenied},
		"a key of theirs":          {ctx: caller(ports.Actor{Source: ports.SourceUser, UserID: owns, ServiceCredentialID: "key-1"}), code: codes.PermissionDenied},
		"a key":                    {ctx: caller(ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: "key-1"}), code: codes.PermissionDenied},
		"the Slack bot":            {ctx: caller(ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: "cred-bot"}), code: codes.NotFound},
		"a local MCP":              {ctx: caller(ports.Actor{Source: ports.SourceUser, UserID: owns, Via: ports.ViaMCP}), code: codes.FailedPrecondition, reason: "FOUNDRY_AGENT_QUESTIONS_CLOSED"},
		"Founder as them":          {ctx: caller(ports.Actor{Source: ports.SourceUser, UserID: owns, Via: ports.ViaFounder}), code: codes.FailedPrecondition, reason: "FOUNDRY_AGENT_QUESTIONS_CLOSED"},
		"an agent of theirs":       {ctx: caller(ports.Actor{Source: ports.SourceUser, UserID: owns, Via: ports.ViaAutomation}), code: codes.FailedPrecondition, reason: "FOUNDRY_AGENT_QUESTIONS_CLOSED"},
		// The workspace's owner is any other member here: no role is asked.
		"another member, or an owner": {ctx: caller(ports.Actor{Source: ports.SourceUser, UserID: "user-eve"}), code: codes.NotFound},
		"in Slack": {ctx: personCtx, code: codes.FailedPrecondition, reason: "FOUNDRY_AGENT_QUESTIONS_CLOSED",
			req: func(r *foundryv1.SendFoundryAgentMessageRequest) {
				r.Surface = foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_SLACK
			}},
		"in a direct message": {ctx: personCtx, code: codes.FailedPrecondition, reason: "FOUNDRY_AGENT_QUESTIONS_CLOSED",
			req: func(r *foundryv1.SendFoundryAgentMessageRequest) {
				r.Surface, r.SlackUserId, r.SlackPrivate = foundryv1.FoundryAgentSurface_FOUNDRY_AGENT_SURFACE_SLACK, "U0ADA0001", true
			}},
		"read only": {ctx: personCtx, code: codes.FailedPrecondition, reason: "FOUNDRY_AGENT_QUESTIONS_CLOSED",
			req: func(r *foundryv1.SendFoundryAgentMessageRequest) { r.ReadOnly = true }},
	} {
		t.Run(name, func(t *testing.T) {
			f := googleAsked(t)
			req := googleAnswers("c-1", "ALLOW_ONCE", "DENY_ONCE")
			if c.req != nil {
				c.req(req)
			}
			_, err := f.s.SendFoundryAgentMessage(c.ctx, req)
			assert.Equal(t, c.code, status.Code(err))
			assert.Equal(t, c.reason, reasonOf(err))
			assert.Len(t, f.store.turns, 1)
			assert.Nil(t, f.store.approvals["turn-ask"].Choices)
			if c.req == nil {
				got, err := f.s.GetFoundryAgentThread(c.ctx, &foundryv1.GetFoundryAgentThreadRequest{WorkspaceId: "ws-1", Id: "th-1"})
				if err == nil {
					assert.NotContains(t, asText(t, got), "canary")
				}
			}
		})
	}
}

// Only answers Google takes are sent: each question's, once, with a value of
// its own and no words; a refusal leaves the question open.
func TestAnswersToGoogleAreItsOwn(t *testing.T) {
	for name, req := range map[string]*foundryv1.SendFoundryAgentMessageRequest{
		"a value not offered": googleAnswers("c-1", "ALLOW_ONCE", "ALLOW_ONCE"),
		"one left out":        googleAnswers("c-1", "ALLOW_ONCE"),
		"none":                googleAnswers("c-1"),
		"one too many":        googleAnswers("c-1", "ALLOW_ONCE", "DENY_ONCE", "DENY_ONCE"),
		"words": func() *foundryv1.SendFoundryAgentMessageRequest {
			r := googleAnswers("c-1", "ALLOW_ONCE", "DENY_ONCE")
			r.GetAnswers().Answers[0].Text = "yes"
			return r
		}(),
	} {
		f := googleAsked(t)
		_, err := f.s.SendFoundryAgentMessage(personCtx, req)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), name)
		assert.NotContains(t, status.Convert(err).Message(), "canary", name)
		assert.Len(t, f.store.turns, 1, name)
		assert.Len(t, getThread(t, f, personCtx).GetTurns()[0].GetAsked().GetGmail().GetAsks(), 2, name)
	}
	f := googleAsked(t)
	f.store.refusal = foundrymodel.FoundryAgentRefusal{Reason: foundrymodel.FoundryAgentPerHour, Detail: "slow down"}
	_, err := f.s.SendFoundryAgentMessage(personCtx, googleAnswers("c-1", "ALLOW_ONCE", "DENY_ONCE"))
	assert.Equal(t, codes.ResourceExhausted, status.Code(err))
	assert.Len(t, getThread(t, f, personCtx).GetTurns()[0].GetAsked().GetGmail().GetAsks(), 2)
}

// A question that expired, was passed by, or can't be opened is closed: its
// turn says Google asked, and nothing of what.
func TestGooglesClosedQuestions(t *testing.T) {
	send := func(f agentFixture) error {
		_, err := f.s.SendFoundryAgentMessage(personCtx, googleAnswers("c-1", "ALLOW_ONCE", "DENY_ONCE"))
		return err
	}
	closed := func(t *testing.T, f agentFixture) {
		t.Helper()
		assert.Equal(t, "FOUNDRY_AGENT_QUESTIONS_CLOSED", reasonOf(send(f)))
		for _, turn := range getThread(t, f, personCtx).GetTurns() {
			if turn.GetId() == "turn-ask" {
				assert.NotNil(t, turn.GetAsked().GetGmail())
				assert.Empty(t, turn.GetAsked().GetGmail().GetAsks())
				assert.Empty(t, turn.GetAsked().GetQuestions())
			}
		}
	}
	t.Run("expired", func(t *testing.T) {
		f := googleAsked(t)
		f.store.approvals = nil
		closed(t, f)
	})
	t.Run("sealed for another turn", func(t *testing.T) {
		f := googleAsked(t)
		f.store.approvals["turn-ask"].TurnID = "turn-other"
		closed(t, f)
	})
	t.Run("sealed under a key that is gone", func(t *testing.T) {
		f := googleAsked(t)
		f.store.approvals["turn-ask"].KeyID = "gone"
		closed(t, f)
	})
	t.Run("the thread went on", func(t *testing.T) {
		f := googleAsked(t)
		started := time.Now()
		f.store.turns = map[string]*foundrymodel.FoundryAgentTurn{"turn-ask": f.store.turns["turn-ask"]}
		f.store.refusal = foundrymodel.FoundryAgentRefusal{Reason: foundrymodel.FoundryAgentQuestionsClosed, Detail: "the conversation went on"}
		assert.Equal(t, "FOUNDRY_AGENT_QUESTIONS_CLOSED", reasonOf(send(f)), "the store's check, under the thread's lock")

		ask := f.store.turns["turn-ask"]
		next := func(status foundrymodel.FoundryAgentTurnStatus, startedAt *time.Time) string {
			f.s.deps.DB = &orderedTurns{agentStore: f.store, turns: []*foundrymodel.FoundryAgentTurn{ask,
				{ID: "turn-next", WorkspaceID: "ws-1", ThreadID: "th-1", Principal: ask.Principal, Kind: foundrymodel.FoundryAgentTurnMessage, Input: "And?",
					Status: status, StartedAt: startedAt}}}
			return asText(t, getThread(t, f, personCtx))
		}
		for _, status := range []foundrymodel.FoundryAgentTurnStatus{foundrymodel.FoundryAgentTurnQueued, foundrymodel.FoundryAgentTurnRunning, foundrymodel.FoundryAgentTurnDone} {
			assert.NotContains(t, next(status, &started), "canary", status)
		}
		assert.NotContains(t, next(foundrymodel.FoundryAgentTurnCancelled, &started), "canary", "stopped once it ran")
		assert.Contains(t, next(foundrymodel.FoundryAgentTurnHeld, nil), "canary-message", "a message that waits passes nothing by")
		assert.Contains(t, next(foundrymodel.FoundryAgentTurnCancelled, nil), "canary-message", "nor one removed before it ran")
	})
	t.Run("the turn isn't done", func(t *testing.T) {
		f := googleAsked(t)
		f.store.turns["turn-ask"].Status = foundrymodel.FoundryAgentTurnFailed
		assert.NotContains(t, asText(t, getThread(t, f, personCtx)), "canary")
	})
}

// orderedTurns lists turns in their own order.
type orderedTurns struct {
	*agentStore
	turns []*foundrymodel.FoundryAgentTurn
}

func (s *orderedTurns) ListFoundryAgentTurns(context.Context, string, int) ([]*foundrymodel.FoundryAgentTurn, error) {
	return s.turns, nil
}

// Nothing of Foundry's own answers for a person: no tool, operation, Slack
// intake or worker makes a Send with answers, only this package reads one,
// and only it and Founder's worker open what Google asked.
func TestNothingAnswersForThePerson(t *testing.T) {
	allowed := map[string][]string{
		"SendFoundryAgentMessageRequest_Answers": {"server/api/agent.go"},
		"OpenMailAsks(":                          {"agent/mail_approval.go", "server/api/agent.go"},
		"GetFoundryGmailApproval(":               {"server/api/agent.go", "store/foundry_gmail.go", "store/store.go"},
	}
	found := map[string][]string{}
	root := filepath.Join("..", "..")
	require.NoError(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "pb/gen" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		for name := range allowed {
			if strings.Contains(string(raw), name) {
				found[name] = append(found[name], rel)
			}
		}
		return err
	}))
	for name, files := range allowed {
		assert.ElementsMatch(t, files, found[name], name)
	}
}
