package local

import (
	"bytes"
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
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/server/api"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Exercise the real authentication and source-grant guard together, not an
// integration identity that already assumes the caller was authorized.
func TestScopedCredentialsAcrossLocalTransports(t *testing.T) {
	db := freshDB(t)
	ctx := context.Background()
	require.NoError(t, Migrate(ctx, db))
	dir := directory.NewStore(db)
	require.NoError(t, dir.SeedOwner(ctx))
	ws, other := id.New(), id.New()
	for i, workspace := range []string{ws, other} {
		require.NoError(t, dir.CreateWorkspace(ctx, directory.Workspace{ID: workspace, Slug: fmt.Sprintf("scoped-%d", i), DisplayName: "Scoped test", Region: directory.Region}))
	}
	st := store.NewMySQL(db, Workspaces{})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	auth, err := NewAuthenticator(token, dir, st, logger)
	require.NoError(t, err)
	cfg := config.Defaults()
	cfg.Host.Local = true
	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "A")
	}))
	t.Cleanup(objects.Close)
	documents := document.New(s3.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}, func(options *s3.Options) { options.BaseEndpoint = &objects.URL; options.UsePathStyle = true }), "scoped")
	svc, err := api.New(api.Deps{Cfg: &cfg, DB: st, Logger: logger, Documents: documents, People: People{Directory: dir}, Databases: Databases{Directory: dir}})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, svc.Close()) })
	server := grpc.NewServer(grpc.UnaryInterceptor(auth.Unary()))
	svc.Register(server)
	directoryv1.RegisterDirectoryServiceServer(server, directory.NewService(dir, "http://helix", http.DefaultClient))
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///scoped", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	directoryClient := directoryv1.NewDirectoryServiceClient(conn)
	client := foundryv1.NewFoundryServiceClient(conn)
	owner := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+token))
	made, err := directoryClient.CreateServiceCredential(owner, &directoryv1.CreateServiceCredentialRequest{WorkspaceId: ws, Name: "Scoped reader", ExpiresAt: timestamppb.New(time.Now().Add(time.Hour))})
	require.NoError(t, err)
	require.NotEmpty(t, made.GetToken())
	key := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+made.GetToken()))
	principal := &foundryv1.FoundryPrincipal{Kind: foundryv1.FoundryPrincipal_KIND_SERVICE_CREDENTIAL, Id: made.GetCredential().GetId()}
	sets, docs := []string{id.New(), id.New()}, []string{id.New(), id.New()}
	for i, set := range sets {
		require.NoError(t, st.CreateFoundryDocumentSet(ctx, &model.FoundryDocumentSet{ID: set, WorkspaceID: ws, Name: fmt.Sprintf("set-%d", i)}, 20))
		nonce := id.New()
		_, _, err := st.CreateFoundryDocument(ctx, &model.FoundryDocument{ID: docs[i], WorkspaceID: ws, SetID: set, Name: fmt.Sprintf("document-%d.md", i), MediaType: model.FoundryMediaType("text/markdown"), SizeBytes: 1, SHA256: fmt.Sprintf("%064x", i+1), ClientToken: &nonce, S3Key: docs[i]}, model.FoundryDocumentCap{Max: 100, PendingSince: time.Now().Add(-time.Hour)})
		require.NoError(t, err)
	}
	// Seed a completed load without model calls; its real membership determines scope.
	ontology, generation, version, load := id.New(), id.New(), id.New(), id.New()
	require.NoError(t, st.CreateFoundryOntology(ctx, &model.FoundryOntology{ID: ontology, WorkspaceID: ws, ProjectID: id.New(), TenantID: id.New(), Name: "Documents", ClientToken: id.New()}))
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO foundry_ontology_generations(id,workspace_id,ontology_id,status,input) VALUES(?,?,?,'succeeded','{}')`, []any{generation, ws, ontology}},
		{`INSERT INTO foundry_ontology_versions(id,workspace_id,ontology_id,version,format,definition,source,generation_id,document_set_ids) VALUES(?,?,?,1,'foundry_v1','{}','generated',?,JSON_ARRAY(?,?))`, []any{version, ws, ontology, generation, sets[0], sets[1]}},
		{`INSERT INTO foundry_loads(id,workspace_id,ontology_id,version_id,status,finished_at) VALUES(?,?,?,?,'ready',UTC_TIMESTAMP(6))`, []any{load, ws, ontology, version}},
		{`INSERT INTO foundry_load_access(load_id) VALUES(?)`, []any{load}},
		{`UPDATE foundry_ontologies SET current_version_id=?,current_load_id=? WHERE id=?`, []any{version, load, ontology}},
	} {
		_, err := db.ExecContext(ctx, statement.query, statement.args...)
		require.NoError(t, err)
	}
	for i, docID := range docs {
		_, err := db.ExecContext(ctx, `UPDATE foundry_documents SET status='uploaded',uploaded_at=UTC_TIMESTAMP(6) WHERE id=?`, docID)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO foundry_load_documents(load_id,document_id,set_id) VALUES(?,?,?)`, load, docID, sets[i])
		require.NoError(t, err)
	}
	list := &foundryv1.ListFoundryDocumentsRequest{WorkspaceId: ws, Ids: docs}
	listed, err := client.ListFoundryDocuments(key, list)
	require.NoError(t, err)
	require.Empty(t, listed.GetDocuments(), "a new credential has no implicit access")
	workflows := false
	grant := &foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: ws, Principal: principal, Targets: []*foundryv1.FoundryAccessTarget{{Kind: foundryv1.FoundryAccessTarget_KIND_DOCUMENT_SET, DocumentSetId: sets[0]}}, Workflows: &workflows}
	_, err = client.SetFoundryAccessGrants(owner, grant)
	require.NoError(t, err)
	listed, err = client.ListFoundryDocuments(key, list)
	require.NoError(t, err)
	require.Len(t, listed.GetDocuments(), 1)
	require.Equal(t, docs[0], listed.GetDocuments()[0].GetId())
	for _, docID := range docs {
		_, err := client.GetFoundryDocument(key, &foundryv1.GetFoundryDocumentRequest{WorkspaceId: ws, Id: docID})
		require.Equal(t, codes.PermissionDenied, status.Code(err), "raw document metadata is not a grantee route")
	}
	content, err := client.GetFoundryDocumentContent(key, &foundryv1.GetFoundryDocumentContentRequest{WorkspaceId: ws, Id: docs[0]})
	require.NoError(t, err)
	require.Equal(t, "A", content.GetText())
	_, err = client.GetFoundryDocumentContent(key, &foundryv1.GetFoundryDocumentContentRequest{WorkspaceId: ws, Id: docs[1]})
	require.Equal(t, codes.NotFound, status.Code(err), "knowing an ungranted document ID exposes no content")
	_, err = client.ListFoundryDocuments(key, &foundryv1.ListFoundryDocumentsRequest{WorkspaceId: other, Ids: docs})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = directoryClient.ListServiceCredentials(key, &directoryv1.ListServiceCredentialsRequest{WorkspaceId: ws})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = client.SetFoundryAccessGrants(key, grant)
	require.Equal(t, codes.PermissionDenied, status.Code(err), "a key cannot widen its grants")

	integrationServer := httptest.NewServer(IntegrationHandler(auth, dir, conn, cfg.Foundry.Documents, true, "http://localhost:3000", nil, logger))
	t.Cleanup(integrationServer.Close)
	httpCall := func(bearer, method, path, body string) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(method, integrationServer.URL+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "scoped-test")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		var result map[string]any
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
		return resp.StatusCode, result
	}
	code, _ := httpCall(made.GetToken(), http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"scoped-test","version":"1"}}}`)
	require.Equal(t, http.StatusOK, code)
	code, tools := httpCall(made.GetToken(), http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	require.Equal(t, http.StatusOK, code)
	encoded, err := json.Marshal(tools)
	require.NoError(t, err)
	require.Contains(t, string(encoded), "helix_foundry_ask")
	require.NotContains(t, string(encoded), "helix_foundry_prepare_operation")
	require.NotContains(t, string(encoded), "helix_list_workspaces")
	// The ontology as a caller lists it, over MCP and, for a key, which selects its own workspace
	// even when the install has several, over HTTP too.
	ontologyAs := func(bearer string, overHTTP bool) []map[string]any {
		t.Helper()
		args, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 4, "method": "tools/call", "params": map[string]any{"name": "helix_foundry_list_ontologies", "arguments": map[string]string{"workspace_id": ws}}})
		require.NoError(t, err)
		code, read := httpCall(bearer, http.MethodPost, "/mcp", string(args))
		require.Equal(t, http.StatusOK, code)
		require.Nil(t, read["error"], read)
		result, ok := read["result"].(map[string]any)
		require.True(t, ok, read)
		require.NotEqual(t, true, result["isError"], read)
		listed := []map[string]any{result["structuredContent"].(map[string]any)}
		if overHTTP {
			code, out := httpCall(bearer, http.MethodGet, "/v1/ontologies", "")
			require.Equal(t, http.StatusOK, code, out)
			listed = append(listed, out)
		}
		seen := make([]map[string]any, 0, len(listed))
		for _, out := range listed {
			ontologies := out["ontologies"].([]any)
			require.Len(t, ontologies, 1)
			seen = append(seen, ontologies[0].(map[string]any))
		}
		return seen
	}
	// A key reading part of the load, or all of it through set grants, is never told the count:
	// absent, not 0.
	for _, o := range ontologyAs(made.GetToken(), true) {
		require.Equal(t, ontology, o["id"])
		require.Equal(t, true, o["partial_access"])
		require.NotContains(t, o, "documents")
	}
	grant.Targets = []*foundryv1.FoundryAccessTarget{{Kind: foundryv1.FoundryAccessTarget_KIND_DOCUMENT_SET, DocumentSetId: sets[0]}, {Kind: foundryv1.FoundryAccessTarget_KIND_DOCUMENT_SET, DocumentSetId: sets[1]}}
	_, err = client.SetFoundryAccessGrants(owner, grant)
	require.NoError(t, err)
	for _, o := range ontologyAs(made.GetToken(), true) {
		require.NotContains(t, o, "partial_access", "the sets cover the whole load")
		require.NotContains(t, o, "documents")
	}
	for _, o := range ontologyAs(token, false) {
		require.Equal(t, float64(2), o["documents"], "the owner is told the count")
	}
	grant.Targets = grant.Targets[:1]
	_, err = client.SetFoundryAccessGrants(owner, grant)
	require.NoError(t, err)
	code, read := httpCall(made.GetToken(), http.MethodGet, "/v1/ontologies/"+ontology+"/documents/"+docs[0], "")
	require.Equal(t, http.StatusOK, code, read)
	require.Equal(t, "A", read["text"])
	code, _ = httpCall(made.GetToken(), http.MethodGet, "/v1/ontologies/"+ontology+"/documents/"+docs[1], "")
	require.Equal(t, http.StatusNotFound, code)
	code, _ = httpCall(made.GetToken(), http.MethodPost, "/v1/ontologies/"+ontology+"/ask", `{"question":"What is loaded?"}`)
	require.Equal(t, http.StatusPreconditionFailed, code, "the scoped Ask reaches the no-model check, not an access refusal")
	privateOntology := id.New()
	require.NoError(t, st.CreateFoundryOntology(ctx, &model.FoundryOntology{ID: privateOntology, WorkspaceID: other, ProjectID: id.New(), TenantID: id.New(), Name: "Other workspace"}))
	code, _ = httpCall(made.GetToken(), http.MethodPost, "/v1/ontologies/"+privateOntology+"/ask", `{"question":"What is loaded?"}`)
	require.Equal(t, http.StatusNotFound, code)
	second, err := directoryClient.CreateServiceCredential(owner, &directoryv1.CreateServiceCredentialRequest{WorkspaceId: ws, Name: "Second reader"})
	require.NoError(t, err)
	limited := false
	for range 200 {
		if code, _ = httpCall(made.GetToken(), http.MethodGet, "/v1/ontologies", ""); code == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	require.True(t, limited)
	code, _ = httpCall(second.GetToken(), http.MethodGet, "/v1/ontologies", "")
	require.Equal(t, http.StatusOK, code, "credentials are separate HTTP callers")
	_, err = directoryClient.RevokeServiceCredential(owner, &directoryv1.RevokeServiceCredentialRequest{WorkspaceId: ws, Id: second.GetCredential().GetId()})
	require.NoError(t, err)

	grant.Targets = nil
	_, err = client.SetFoundryAccessGrants(owner, grant)
	require.NoError(t, err)
	listed, err = client.ListFoundryDocuments(key, list)
	require.NoError(t, err)
	require.Empty(t, listed.GetDocuments(), "removing the last grant never widens access")
	grant.Targets = []*foundryv1.FoundryAccessTarget{{Kind: foundryv1.FoundryAccessTarget_KIND_WORKSPACE}}
	_, err = client.SetFoundryAccessGrants(owner, grant)
	require.NoError(t, err)
	listed, err = client.ListFoundryDocuments(key, list)
	require.NoError(t, err)
	require.Len(t, listed.GetDocuments(), 2, "workspace grants include every document set without raw database access")
	_, err = directoryClient.RevokeServiceCredential(owner, &directoryv1.RevokeServiceCredentialRequest{WorkspaceId: ws, Id: principal.GetId()})
	require.NoError(t, err)
	_, err = client.ListFoundryDocuments(key, list)
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	code, _ = httpCall(made.GetToken(), http.MethodGet, "/v1/ontologies", "")
	require.Equal(t, http.StatusUnauthorized, code)
	code, _ = httpCall(made.GetToken(), http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{}}`)
	require.Equal(t, http.StatusUnauthorized, code)
	for _, req := range []*directoryv1.RevokeServiceCredentialRequest{
		{WorkspaceId: ws},
		{WorkspaceId: ws, Id: id.New()},
		{WorkspaceId: other, Id: principal.GetId()},
	} {
		_, err := directoryClient.RevokeServiceCredential(owner, req)
		if req.GetId() == "" {
			require.Equal(t, codes.InvalidArgument, status.Code(err))
		} else {
			require.Equal(t, codes.NotFound, status.Code(err))
		}
	}
	_, err = directoryClient.RevokeServiceCredential(owner, &directoryv1.RevokeServiceCredentialRequest{WorkspaceId: ws, Id: principal.GetId()})
	require.NoError(t, err, "revocation is idempotent")
	owned, err := client.ListFoundryDocuments(owner, list)
	require.NoError(t, err)
	require.Len(t, owned.GetDocuments(), 2, "owner access is unchanged")

	for _, req := range []*directoryv1.CreateServiceCredentialRequest{
		{WorkspaceId: ws, Name: ""},
		{WorkspaceId: ws, Name: "raw grants", Grants: []*directoryv1.ServiceCredentialGrant{{ProjectId: id.New()}}},
		{WorkspaceId: ws, Name: "expired", ExpiresAt: timestamppb.New(time.Now().Add(-time.Hour))},
		{WorkspaceId: ws, Name: "invalid instant", ExpiresAt: &timestamppb.Timestamp{Seconds: 253402300800}},
	} {
		_, err := directoryClient.CreateServiceCredential(owner, req)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	}
	credentials, err := directoryClient.ListServiceCredentials(owner, &directoryv1.ListServiceCredentialsRequest{WorkspaceId: ws})
	require.NoError(t, err)
	require.Len(t, credentials.GetCredentials(), 2)
	for _, credential := range credentials.GetCredentials() {
		require.NotNil(t, credential.RevokedAt)
	}
	wire, err := json.Marshal(credentials)
	require.NoError(t, err)
	require.False(t, bytes.Contains(wire, []byte(made.GetToken())), "list never reveals a bearer")
	directoryService := directory.NewService(dir, "http://helix", http.DefaultClient)
	_, err = directoryService.ListServiceCredentials(ctx, &directoryv1.ListServiceCredentialsRequest{WorkspaceId: ws})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	wrongOwner := ports.WithActor(ctx, ports.Actor{Source: ports.SourceUser, UserID: "not-the-owner"})
	_, err = directoryService.ListServiceCredentials(wrongOwner, &directoryv1.ListServiceCredentialsRequest{WorkspaceId: ws})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	ownerRow, err := dir.Owner(ctx)
	require.NoError(t, err)
	directOwner := ports.WithActor(ctx, ports.Actor{Source: ports.SourceUser, UserID: ownerRow.ID})
	for _, tc := range []struct {
		workspace string
		code      codes.Code
	}{{"", codes.InvalidArgument}, {id.New(), codes.NotFound}} {
		_, err := directoryService.ListServiceCredentials(directOwner, &directoryv1.ListServiceCredentialsRequest{WorkspaceId: tc.workspace})
		require.Equal(t, tc.code, status.Code(err))
	}
	cleanupFailure, err := directoryClient.CreateServiceCredential(owner, &directoryv1.CreateServiceCredentialRequest{WorkspaceId: ws, Name: "Cleanup failure"})
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `DROP TABLE foundry_access_workflows_off`)
	require.NoError(t, err)
	_, err = directoryClient.RevokeServiceCredential(owner, &directoryv1.RevokeServiceCredentialRequest{WorkspaceId: ws, Id: cleanupFailure.GetCredential().GetId()})
	require.Equal(t, codes.Internal, status.Code(err))
	failedKey := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+cleanupFailure.GetToken()))
	_, err = client.ListFoundryDocuments(failedKey, list)
	require.Equal(t, codes.Unauthenticated, status.Code(err), "failed cleanup never restores access")

}
