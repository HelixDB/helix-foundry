package integration

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// slowQuestionBackend runs a question that is answered at its answeredAt-th look.
type slowQuestionBackend struct {
	foundryv1.FoundryServiceClient
	answeredAt int32
	looks      atomic.Int32
}

func (b *slowQuestionBackend) question(look int32) *foundryv1.FoundryQuestion {
	status := "running"
	if look >= b.answeredAt {
		status = "answered"
	}
	return &foundryv1.FoundryQuestion{Id: "question-1", ThreadId: "question-1", Status: status}
}

func (b *slowQuestionBackend) AskFoundryQuestion(context.Context, *foundryv1.AskFoundryQuestionRequest, ...grpc.CallOption) (*foundryv1.FoundryQuestionResponse, error) {
	return &foundryv1.FoundryQuestionResponse{Question: b.question(0)}, nil
}

func (b *slowQuestionBackend) GetFoundryQuestion(context.Context, *foundryv1.GetFoundryQuestionRequest, ...grpc.CallOption) (*foundryv1.FoundryQuestionResponse, error) {
	return &foundryv1.FoundryQuestionResponse{Question: b.question(b.looks.Add(1))}, nil
}

// GetFoundryAnswerSettings reads as a workspace that never set how its answers read.
func (*slowQuestionBackend) GetFoundryAnswerSettings(context.Context, *foundryv1.GetFoundryAnswerSettingsRequest, ...grpc.CallOption) (
	*foundryv1.FoundryAnswerSettingsResponse, error) {
	return &foundryv1.FoundryAnswerSettingsResponse{Settings: &foundryv1.FoundryAnswerSettings{}}, nil
}

// A host that sets QuestionWait (the install's MCP, Founder's tools) waits for the question past
// the host's other waits, so its agent asks once; without it, ask waits as long as Wait.
func TestQuestionWaitOutlastsTheHostsWait(t *testing.T) {
	polls := []time.Duration{time.Millisecond}
	short := &slowQuestionBackend{answeredAt: 1000}
	result, err := questionSession(t, &Service{Foundry: short, Wait: 5 * time.Millisecond, Polls: polls}).
		CallTool(context.Background(), &mcp.CallToolParams{Name: toolFoundryAsk, Arguments: askArgs})
	require.NoError(t, err)
	require.False(t, result.IsError, result.Content)
	assert.Equal(t, "running", result.StructuredContent.(map[string]any)["status"], "the host's Wait ends it")

	long := &slowQuestionBackend{answeredAt: 30}
	result, err = questionSession(t, &Service{Foundry: long, Wait: 5 * time.Millisecond, QuestionWait: time.Minute, Polls: polls}).
		CallTool(context.Background(), &mcp.CallToolParams{Name: toolFoundryAsk, Arguments: askArgs})
	require.NoError(t, err)
	require.False(t, result.IsError, result.Content)
	assert.Equal(t, "answered", result.StructuredContent.(map[string]any)["status"])
	assert.Equal(t, int32(30), long.looks.Load(), "it stops looking once the question ends")

	// The Assistant's copy, and the descriptions, wait as long as a question runs.
	assert.Equal(t, MaxQuestionWait, (&Service{}).ForAgent().questionWait())
	assert.Equal(t, time.Second, (&Service{QuestionWait: time.Second}).ForAgent().questionWait(), "a host's own wait stays")
	assert.Equal(t, 6*time.Minute, MaxQuestionWait)
	assert.Equal(t, defaultFoundryWait, (&Service{}).questionWait())
	assert.Equal(t, time.Second, (&Service{Wait: time.Second}).questionWait())
	assert.Equal(t, "25 seconds", waitWords(defaultFoundryWait))
	assert.Equal(t, "6 minutes", waitWords(MaxQuestionWait))
	tools, err := questionSession(t, &Service{QuestionWait: MaxQuestionWait}).ListTools(context.Background(), nil)
	require.NoError(t, err)
	described := map[string]string{}
	for _, tool := range tools.Tools {
		described[tool.Name] = tool.Description
	}
	assert.Contains(t, described[toolFoundryAsk], "Waits up to 6 minutes for it to end")
	assert.Contains(t, described[toolFoundryGetQuestion], "waiting up to 6 minutes for it to finish")
}

// WaitDeadline ends a wait waitDeadlineMargin before it, as a deadline on the call's context does,
// whichever comes first: the in-process Assistant's client deadline never reaches the server.
func TestWaitDeadlineEndsAQuestionsWait(t *testing.T) {
	polls := []time.Duration{10 * time.Millisecond}
	b := &slowQuestionBackend{answeredAt: 1 << 30}
	began := time.Now()
	result, err := questionSession(t, &Service{Foundry: b, QuestionWait: time.Minute, Polls: polls, WaitDeadline: began.Add(waitDeadlineMargin + 300*time.Millisecond)}).
		CallTool(context.Background(), &mcp.CallToolParams{Name: toolFoundryAsk, Arguments: askArgs})
	took := time.Since(began)
	require.NoError(t, err)
	require.False(t, result.IsError, result.Content)
	assert.Equal(t, "running", result.StructuredContent.(map[string]any)["status"])
	assert.Equal(t, "question-1", result.StructuredContent.(map[string]any)["id"], "it answers with the question's ID")
	assert.Less(t, took, time.Second+waitDeadlineMargin)
	assert.Greater(t, took, 200*time.Millisecond)

	// A deadline already past ends it at once.
	began = time.Now()
	result, err = questionSession(t, &Service{Foundry: b, QuestionWait: time.Minute, Polls: polls, WaitDeadline: time.Now().Add(-time.Minute)}).
		CallTool(context.Background(), &mcp.CallToolParams{Name: toolFoundryAsk, Arguments: askArgs})
	require.NoError(t, err)
	assert.Equal(t, "running", result.StructuredContent.(map[string]any)["status"])
	assert.Less(t, time.Since(began), 200*time.Millisecond)
}

// A client that asks for progress hears from each look, so one that resets its timeout on progress
// keeps waiting; one that doesn't ask hears nothing.
func TestQuestionWaitTellsItsProgress(t *testing.T) {
	var mu sync.Mutex
	var heard []*mcp.ProgressNotificationParams
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	identity := everyTool()
	identity.Authorize = func(context.Context, any, Grant, ...string) error { return nil }
	b := &slowQuestionBackend{answeredAt: 3}
	(&Service{Foundry: b, QuestionWait: time.Minute, Polls: []time.Duration{time.Millisecond}}).AddTools(server, identity)
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	ctx := context.Background()
	_, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			mu.Lock()
			defer mu.Unlock()
			heard = append(heard, req.Params)
		},
	})
	session, err := client.Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })

	params := &mcp.CallToolParams{Name: toolFoundryAsk, Arguments: askArgs}
	params.SetProgressToken("ask-1")
	result, err := session.CallTool(ctx, params)
	require.NoError(t, err)
	require.False(t, result.IsError, result.Content)
	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(heard) == 3 }, time.Second, time.Millisecond)
	mu.Lock()
	for i, p := range heard {
		assert.Equal(t, "ask-1", p.ProgressToken)
		assert.Equal(t, float64(i+1), p.Progress)
	}
	assert.Equal(t, "Question running", heard[0].Message)
	assert.Equal(t, "Question answered", heard[2].Message)
	heard = nil
	mu.Unlock()

	b.looks.Store(0)
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: toolFoundryAsk, Arguments: askArgs})
	require.NoError(t, err)
	require.False(t, result.IsError, result.Content)
	time.Sleep(20 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	assert.Empty(t, heard, "no token, no progress")
}
