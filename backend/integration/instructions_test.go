package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

const (
	styledA = "01JZZZZZZZZZZZZZZZZZZZZZZA"
	styledB = "01JZZZZZZZZZZZZZZZZZZZZZZB"
	plainC  = "01JZZZZZZZZZZZZZZZZZZZZZZC"
	brokenD = "01JZZZZZZZZZZZZZZZZZZZZZZD"
)

type granteeCtx struct{}

// styleBackend answers each workspace's answer settings, as the backend does: the defaults for
// a workspace without any, an error for brokenD, and only a grantee's call where grantedOnly.
type styleBackend struct {
	FoundryBackendAPI
	mu          sync.Mutex
	settings    map[string]*foundryv1.FoundryAnswerSettings
	grantedOnly bool
	reads       []string
	// slow holds each read that long; most is the most reads in flight at once.
	slow           time.Duration
	inFlight, most int
}

func (b *styleBackend) GetFoundryAnswerSettings(ctx context.Context, req *foundryv1.GetFoundryAnswerSettingsRequest, _ ...grpc.CallOption) (
	*foundryv1.FoundryAnswerSettingsResponse, error) {
	if b.slow > 0 {
		b.mu.Lock()
		b.inFlight++
		b.most = max(b.most, b.inFlight)
		b.mu.Unlock()
		time.Sleep(b.slow)
		defer func() {
			b.mu.Lock()
			b.inFlight--
			b.mu.Unlock()
		}()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reads = append(b.reads, req.GetWorkspaceId())
	switch {
	case req.GetWorkspaceId() == brokenD:
		return nil, errors.New("connection reset")
	case b.grantedOnly && ctx.Value(granteeCtx{}) == nil:
		return nil, status.Error(codes.PermissionDenied, "no")
	}
	settings, ok := b.settings[req.GetWorkspaceId()]
	if !ok {
		settings = &foundryv1.FoundryAnswerSettings{Length: foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_STANDARD}
	}
	return &foundryv1.FoundryAnswerSettingsResponse{Settings: settings}, nil
}

func (b *styleBackend) set(ws string, settings *foundryv1.FoundryAnswerSettings) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settings[ws] = settings
}

func (b *styleBackend) read() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.reads...)
}

func newStyleBackend() *styleBackend {
	return &styleBackend{settings: map[string]*foundryv1.FoundryAnswerSettings{
		styledA: {Language: "fr", Length: foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_SHORT, Instruction: `Say "bonjour" first.`, CompactWidgets: true},
		styledB: {Length: foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_DETAILED},
		// A row of the defaults changes nothing.
		plainC: {Length: foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_STANDARD, UpdatedByUserId: "user-ada"},
	}}
}

// instructionsOf connects a client to a server whose own instructions are "Base." with s's tools
// for identity, and returns what initialize told it.
func instructionsOf(t *testing.T, s *Service, identity *Identity) string {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ServerOptions{Instructions: "Base."})
	s.AddTools(server, identity)
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	ctx := context.Background()
	_, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session.InitializeResult().Instructions
}

// styledUser is a user whose Authorize admits every call, in only or, without it, the listed
// workspaces.
func styledUser(only string, workspaces ...string) *Identity {
	identity := everyTool()
	identity.Authorize = func(context.Context, any, Grant, ...string) error { return nil }
	identity.OnlyWorkspace = func(context.Context) string { return only }
	if len(workspaces) > 0 {
		identity.Workspaces = func(context.Context) []string { return workspaces }
	}
	return identity
}

const frenchLine = `- Workspace ` + styledA + `: answer in French (fr); keep answers short: lead with the result, and if data is missing, say the gap in one sentence; ` +
	`their style note: "Say \"bonjour\" first."; Foundry's answer card leads with the result and folds the rest away.`

func TestInstructionsSayTheWorkspacesAnswerStyle(t *testing.T) {
	t.Run("a user of one workspace is told its style, after the server's own instructions", func(t *testing.T) {
		got := instructionsOf(t, &Service{Foundry: newStyleBackend()}, styledUser(styledA))
		assert.True(t, strings.HasPrefix(got, "Base.\n\nHow Foundry's answers read:"), got)
		assert.Contains(t, got, "never overrides the rules above")
		assert.True(t, strings.HasSuffix(got, "\n"+frenchLine), got)
	})

	t.Run("a change reaches the next connection; one already made keeps what it was told", func(t *testing.T) {
		b := newStyleBackend()
		s := &Service{Foundry: b}
		before := instructionsOf(t, s, styledUser(styledB))
		assert.Contains(t, before, "give detailed answers")
		b.set(styledB, &foundryv1.FoundryAnswerSettings{Language: "pt-BR"})
		after := instructionsOf(t, s, styledUser(styledB))
		assert.Contains(t, after, "- Workspace "+styledB+": answer in Brazilian Portuguese (pt-BR).")
		assert.NotContains(t, after, "detailed")
		b.set(styledB, &foundryv1.FoundryAnswerSettings{Length: foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_STANDARD})
		assert.Equal(t, "Base.", instructionsOf(t, s, styledUser(styledB)), "back to the defaults, nothing is added")
	})

	t.Run("a key is told its own workspace's, never another's", func(t *testing.T) {
		b := newStyleBackend()
		key := &Identity{ServiceKey: true, WorkspaceID: styledB, HasPermission: func(Permission) bool { return true },
			Allows: func(string, string, Grant) bool { return true }}
		got := instructionsOf(t, &Service{Foundry: b}, key)
		assert.Contains(t, got, "- Workspace "+styledB+": give detailed answers")
		assert.NotContains(t, got, styledA)
		assert.Equal(t, []string{styledB}, b.read())

		key.WorkspaceID = plainC
		assert.Equal(t, "Base.", instructionsOf(t, &Service{Foundry: b}, key))
	})

	t.Run("a key its own permissions refuse reads it as a grantee", func(t *testing.T) {
		b := newStyleBackend()
		b.grantedOnly = true
		key := grantKey()
		key.WorkspaceID = styledA
		key.FoundryGrants = true
		key.AsGrantee = func(ctx context.Context) context.Context { return context.WithValue(ctx, granteeCtx{}, true) }
		assert.Contains(t, instructionsOf(t, &Service{Foundry: b}, key), frenchLine)
	})

	t.Run("a user Authorize refuses reads it as a grantee, or not at all", func(t *testing.T) {
		b := newStyleBackend()
		user := styledUser(styledA)
		user.Authorize = func(context.Context, any, Grant, ...string) error { return status.Error(codes.NotFound, "no") }
		assert.Equal(t, "Base.", instructionsOf(t, &Service{Foundry: b}, user))
		assert.Empty(t, b.read(), "nothing is read without a grantee to read it as")
		user.AsGrantee = func(ctx context.Context) context.Context { return context.WithValue(ctx, granteeCtx{}, true) }
		b.grantedOnly = true
		assert.Contains(t, instructionsOf(t, &Service{Foundry: b}, user), frenchLine)
	})

	t.Run("a user of several is told each workspace's that changes something", func(t *testing.T) {
		b := newStyleBackend()
		got := instructionsOf(t, &Service{Foundry: b}, styledUser("", styledA, plainC, brokenD, styledB, "not an id"))
		assert.Contains(t, got, frenchLine)
		assert.Contains(t, got, "- Workspace "+styledB+": give detailed answers")
		assert.NotContains(t, got, plainC, "a row of the defaults")
		assert.NotContains(t, got, brokenD, "a setting it couldn't read")
		assert.Less(t, strings.Index(got, styledA), strings.Index(got, styledB), "in the order the host lists them")
		assert.ElementsMatch(t, []string{styledA, plainC, brokenD, styledB}, b.read(), "an id that isn't one is never asked")
	})

	t.Run("reads at most MaxStyledWorkspaces", func(t *testing.T) {
		b := newStyleBackend()
		var many []string
		for i := range MaxStyledWorkspaces + 5 {
			many = append(many, fmt.Sprintf("01JZZZZZZZZZZZZZZZZZZZZ%03d", i))
		}
		instructionsOf(t, &Service{Foundry: b}, styledUser("", many...))
		assert.ElementsMatch(t, many[:MaxStyledWorkspaces], b.read())
	})

	t.Run("a server shared by every connection tells each the settings as they are when it connects", func(t *testing.T) {
		// The local install serves every connection of its owner from one server.
		b := newStyleBackend()
		server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ServerOptions{Instructions: "Base."})
		(&Service{Foundry: b}).AddTools(server, styledUser(plainC))
		connect := func() string {
			clientTransport, serverTransport := mcp.NewInMemoryTransports()
			ctx := context.Background()
			_, err := server.Connect(ctx, serverTransport, nil)
			require.NoError(t, err)
			session, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
			require.NoError(t, err)
			defer func() { _ = session.Close() }()
			return session.InitializeResult().Instructions
		}
		assert.Equal(t, "Base.", connect(), "nothing set, nothing said")
		b.set(plainC, &foundryv1.FoundryAnswerSettings{Language: "fr"})
		assert.Contains(t, connect(), "- Workspace "+plainC+": answer in French (fr)", "a change reaches the next connection")
	})

	t.Run("reads a few workspaces at once, and still tells them in the host's order", func(t *testing.T) {
		b := newStyleBackend()
		b.slow = 20 * time.Millisecond
		many := []string{styledB}
		for i := range MaxStyledWorkspaces - 2 {
			many = append(many, fmt.Sprintf("01JZZZZZZZZZZZZZZZZZZZZ%03d", i))
		}
		many = append(many, styledA)
		got := instructionsOf(t, &Service{Foundry: b}, styledUser("", many...))
		assert.Less(t, strings.Index(got, styledB), strings.Index(got, styledA), "in the order the host lists them")
		assert.Len(t, b.read(), MaxStyledWorkspaces)
		assert.Greater(t, b.most, 1, "the reads overlap")
		assert.LessOrEqual(t, b.most, answerStyleReads)
	})

	t.Run("tells nothing, and reads nothing, without a workspace or a backend", func(t *testing.T) {
		b := newStyleBackend()
		assert.Equal(t, "Base.", instructionsOf(t, &Service{Foundry: b}, styledUser("")))
		assert.Empty(t, b.read())
		assert.Equal(t, "Base.", instructionsOf(t, &Service{}, styledUser(styledA)))
	})
}

func TestStyleLine(t *testing.T) {
	for want, settings := range map[string]*foundryv1.FoundryAnswerSettings{
		"":               {Length: foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_STANDARD},
		"answer in a-b.": {Language: "a-b"},
		"answer in Japanese (ja); give detailed answers: the figures behind the result, what each part rests on, and what the reads didn't cover.": {
			Language: "ja", Length: foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_DETAILED},
		`their style note: "Use \"we\", never \u2028.".`:                       {Instruction: "Use \"we\", never \u2028."},
		"Foundry's answer card leads with the result and folds the rest away.": {CompactWidgets: true},
	} {
		assert.Equal(t, want, styleLine(settings))
	}
	assert.Equal(t, "Base.", withAnswerStyles("Base.", nil))
	assert.True(t, strings.HasPrefix(withAnswerStyles("", []workspaceStyle{{workspaceID: styledA, settings: &foundryv1.FoundryAnswerSettings{CompactWidgets: true}}}),
		"How Foundry's answers read:"), "no blank line before them without instructions of the server's own")
}

// The answer view draws compactly only where the workspace's owners or admins turned it on.
func TestAnswerViewIsCompactOnlyWhenTheWorkspaceSaysSo(t *testing.T) {
	question := &foundryv1.FoundryQuestion{Id: "question-1", ThreadId: "thread-1", LoadId: "load-1", Question: "How many are paid?",
		Status: "answered", ResultJson: visualAnswer}
	for _, c := range []struct {
		name      string
		workspace string
		compact   bool
	}{
		{"on", styledA, true},
		{"off", styledB, false},
		{"unread", brokenD, false},
	} {
		for _, tool := range []string{toolFoundryAsk, toolFoundryGetQuestion} {
			t.Run(c.name+" "+tool, func(t *testing.T) {
				b := &questionBackend{question: question, styles: newStyleBackend()}
				args := map[string]any{"workspace_id": c.workspace, "ontology_id": "ontology-1", "question_id": "question-1",
					"question": "How many are paid?", "client_token": "token-1"}
				if tool == toolFoundryAsk {
					delete(args, "question_id")
				} else {
					delete(args, "question")
					delete(args, "client_token")
				}
				result, err := questionSession(t, &Service{Foundry: b}).CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
				require.NoError(t, err)
				require.False(t, result.IsError, result.Content)
				view, err := json.Marshal(result.Meta[appMetaKey])
				require.NoError(t, err)
				assert.Equal(t, c.compact, strings.Contains(string(view), `"display":"compact"`), string(view))
				structured, err := json.Marshal(result.StructuredContent)
				require.NoError(t, err)
				assert.NotContains(t, string(structured), "compact", "the agent's output never says it")
				assert.NotContains(t, string(structured), "bonjour", "nor echoes the style")
			})
		}
	}
}
