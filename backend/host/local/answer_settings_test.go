package local

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/server/api"
	"github.com/helixdb/helix-foundry/backend/store"
)

// The owner sets a workspace's answer style through the API, as the site does; an agent then
// connecting through the install's /mcp, as the owner or as a key, is told it in initialize's
// instructions, each its own workspace's.
func TestAnswerSettingsReachTheMCPInstructions(t *testing.T) {
	db := freshDB(t)
	ctx := context.Background()
	require.NoError(t, Migrate(ctx, db))
	dir := directory.NewStore(db)
	require.NoError(t, dir.SeedOwner(ctx))
	styled, plain := id.New(), id.New()
	for i, workspace := range []string{styled, plain} {
		require.NoError(t, dir.CreateWorkspace(ctx, directory.Workspace{ID: workspace, Slug: fmt.Sprintf("styled-%d", i), DisplayName: "Styled", Region: directory.Region}))
	}
	st := store.NewMySQL(db, Workspaces{})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	auth, err := NewAuthenticator(token, dir, st, logger)
	require.NoError(t, err)
	cfg := config.Defaults()
	cfg.Host.Local = true
	svc, err := api.New(api.Deps{Cfg: &cfg, DB: st, Logger: logger, People: People{Directory: dir}, Databases: Databases{Directory: dir}})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, svc.Close()) })
	server := grpc.NewServer(grpc.UnaryInterceptor(auth.Unary()))
	svc.Register(server)
	directoryv1.RegisterDirectoryServiceServer(server, directory.NewService(dir, "http://helix", http.DefaultClient))
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///styled", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	client := foundryv1.NewFoundryServiceClient(conn)
	owner := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+token))

	keyOf := func(workspace string) string {
		made, err := directoryv1.NewDirectoryServiceClient(conn).CreateServiceCredential(owner,
			&directoryv1.CreateServiceCredentialRequest{WorkspaceId: workspace, Name: "Reader"})
		require.NoError(t, err)
		return made.GetToken()
	}
	styledKey, plainKey := keyOf(styled), keyOf(plain)

	integrationServer := httptest.NewServer(IntegrationHandler(auth, dir, conn, cfg.Foundry.Documents, true, "http://localhost:3000", nil, logger))
	t.Cleanup(integrationServer.Close)
	instructions := func(bearer string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, integrationServer.URL+"/mcp", strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"styled","version":"1"}}}`))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		var out struct {
			Result struct {
				Instructions string `json:"instructions"`
			} `json:"result"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
		return out.Result.Instructions
	}
	for _, bearer := range []string{token, styledKey, plainKey} {
		require.NotContains(t, instructions(bearer), "How Foundry's answers read", "nothing set, nothing said")
	}

	// A key reads the setting and can't change it; the owner changes it.
	keyCtx := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+styledKey))
	read, err := client.GetFoundryAnswerSettings(keyCtx, &foundryv1.GetFoundryAnswerSettingsRequest{WorkspaceId: styled})
	require.NoError(t, err)
	require.False(t, read.GetSettings().GetCanChange())
	_, err = client.UpdateFoundryAnswerSettings(keyCtx, &foundryv1.UpdateFoundryAnswerSettingsRequest{WorkspaceId: styled, Language: "fr"})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = client.GetFoundryAnswerSettings(keyCtx, &foundryv1.GetFoundryAnswerSettingsRequest{WorkspaceId: plain})
	require.Error(t, err, "a key reads its own workspace's only")
	saved, err := client.UpdateFoundryAnswerSettings(owner, &foundryv1.UpdateFoundryAnswerSettingsRequest{WorkspaceId: styled, Language: "FR",
		Length: foundryv1.FoundryAnswerLength_FOUNDRY_ANSWER_LENGTH_SHORT, Instruction: "Lead with the figure.", CompactWidgets: true})
	require.NoError(t, err)
	require.True(t, saved.GetSettings().GetCanChange())
	require.Equal(t, "fr", saved.GetSettings().GetLanguage())

	line := "- Workspace " + styled + ": answer in French (fr); keep answers short"
	for _, bearer := range []string{token, styledKey} {
		got := instructions(bearer)
		require.Contains(t, got, line)
		require.Contains(t, got, `their style note: "Lead with the figure."`)
		require.NotContains(t, got, plain)
	}
	require.NotContains(t, instructions(plainKey), "How Foundry's answers read", "another workspace's key is told nothing of it")
}
