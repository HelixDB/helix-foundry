package local

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/local/directory"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/ports"
	"github.com/helixdb/helix-foundry/backend/store"
)

type credentialStoreFake struct {
	workspaces  map[string]directory.Workspace
	credentials map[string]directory.ServiceCredential
	nextID      string
	token       string
}

func (f *credentialStoreFake) Workspace(_ context.Context, id string) (directory.Workspace, error) {
	workspace, ok := f.workspaces[id]
	if !ok {
		return directory.Workspace{}, store.ErrNotFound
	}
	return workspace, nil
}

func (f *credentialStoreFake) CreateServiceCredential(_ context.Context, workspaceID, name, createdBy string, expiresAt *time.Time) (directory.ServiceCredential, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 64 || createdBy == "" {
		return directory.ServiceCredential{}, "", directory.ErrInvalidServiceCredentialName
	}
	credential := directory.ServiceCredential{
		ID: f.nextID, WorkspaceID: workspaceID, Name: name, TokenPrefix: f.token[:12], CreatedBy: createdBy,
		CreatedAt: time.Now(), UpdatedAt: time.Now(), ExpiresAt: expiresAt,
	}
	f.credentials[credential.ID] = credential
	return credential, f.token, nil
}

func (f *credentialStoreFake) ListServiceCredentials(_ context.Context, workspaceID string) ([]directory.ServiceCredential, error) {
	var credentials []directory.ServiceCredential
	for _, credential := range f.credentials {
		if credential.WorkspaceID == workspaceID {
			credentials = append(credentials, credential)
		}
	}
	return credentials, nil
}

func (f *credentialStoreFake) RevokeServiceCredential(_ context.Context, workspaceID, id string) (directory.ServiceCredential, error) {
	credential, ok := f.credentials[id]
	if !ok || credential.WorkspaceID != workspaceID {
		return directory.ServiceCredential{}, store.ErrNotFound
	}
	if credential.RevokedAt == nil {
		revoked := time.Now()
		credential.RevokedAt = &revoked
		f.credentials[id] = credential
	}
	return credential, nil
}

type grantRemoverFake struct {
	requests []*foundryv1.SetFoundryAccessGrantsRequest
	contexts []context.Context
	err      error
}

func (f *grantRemoverFake) SetFoundryAccessGrants(ctx context.Context, req *foundryv1.SetFoundryAccessGrantsRequest, _ ...grpc.CallOption) (*foundryv1.SetFoundryAccessGrantsResponse, error) {
	f.requests = append(f.requests, req)
	f.contexts = append(f.contexts, ctx)
	return &foundryv1.SetFoundryAccessGrantsResponse{}, f.err
}

func callCredentialsHandler(h http.Handler, actor ports.Actor, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if actor.Source == ports.SourceUser {
		r.Header.Set("Authorization", "Bearer owner-token")
	}
	r = r.WithContext(ports.WithActor(r.Context(), actor))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestServiceCredentialEndpointsAreOwnerOnly(t *testing.T) {
	store := &credentialStoreFake{
		workspaces:  map[string]directory.Workspace{"ws": {ID: "ws", Status: directory.StatusActive}},
		credentials: map[string]directory.ServiceCredential{}, nextID: "cred-1", token: "hlxs_0123456789abcdef",
	}
	h := serviceCredentialsHTTPHandler(store, &grantRemoverFake{})
	actor := ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: "cred-1", WorkspaceID: "ws"}
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/workspaces/ws/service-credentials", ""},
		{http.MethodPost, "/v1/workspaces/ws/service-credentials", `{"name":"agent"}`},
		{http.MethodDelete, "/v1/workspaces/ws/service-credentials/cred-1", ""},
	} {
		w := callCredentialsHandler(h, actor, tc.method, tc.path, tc.body)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s %s: status %d, body %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
	if len(store.credentials) != 0 {
		t.Fatalf("non-owner created credentials: %+v", store.credentials)
	}
}

func TestServiceCredentialCreateListAndRevoke(t *testing.T) {
	store := &credentialStoreFake{
		workspaces:  map[string]directory.Workspace{"ws": {ID: "ws", Status: directory.StatusActive}},
		credentials: map[string]directory.ServiceCredential{}, nextID: "cred-1", token: "hlxs_0123456789abcdef",
	}
	grants := &grantRemoverFake{}
	h := serviceCredentialsHTTPHandler(store, grants)
	owner := ports.Actor{Source: ports.SourceUser, UserID: "owner"}

	created := callCredentialsHandler(h, owner, http.MethodPost, "/v1/workspaces/ws/service-credentials", `{"name":"  deploy bot  ","expiresAt":"2099-01-01T00:00:00Z"}`)
	if created.Code != http.StatusOK || created.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("create: status %d, headers %v, body %s", created.Code, created.Header(), created.Body)
	}
	var made struct {
		Credential struct {
			ID             string `json:"id"`
			Name           string `json:"name"`
			WorkspaceOwner struct {
				WorkspaceID string `json:"workspaceId"`
			} `json:"workspaceOwner"`
			Grants    []any      `json:"grants"`
			ExpiresAt *time.Time `json:"expiresAt"`
		} `json:"credential"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &made); err != nil {
		t.Fatal(err)
	}
	if made.Token != store.token || made.Credential.ID != "cred-1" || made.Credential.Name != "deploy bot" ||
		made.Credential.WorkspaceOwner.WorkspaceID != "ws" || made.Credential.Grants == nil || len(made.Credential.Grants) != 0 || made.Credential.ExpiresAt == nil {
		t.Fatalf("create response = %+v", made)
	}

	listed := callCredentialsHandler(h, owner, http.MethodGet, "/v1/workspaces/ws/service-credentials", "")
	if listed.Code != http.StatusOK || strings.Contains(listed.Body.String(), store.token) || listed.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list leaked token or failed: status %d, headers %v, body %s", listed.Code, listed.Header(), listed.Body)
	}

	badJSON := callCredentialsHandler(h, owner, http.MethodPost, "/v1/workspaces/ws/service-credentials", `{"name":`)
	if badJSON.Code != http.StatusBadRequest {
		t.Fatalf("malformed request: %d %s", badJSON.Code, badJSON.Body)
	}
	unknownField := callCredentialsHandler(h, owner, http.MethodPost, "/v1/workspaces/ws/service-credentials", `{"name":"agent","extra":true}`)
	if unknownField.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d %s", unknownField.Code, unknownField.Body)
	}
	projectGrants := callCredentialsHandler(h, owner, http.MethodPost, "/v1/workspaces/ws/service-credentials", `{"name":"agent","grants":[{}]}`)
	if projectGrants.Code != http.StatusPreconditionFailed {
		t.Fatalf("project grants: %d %s", projectGrants.Code, projectGrants.Body)
	}
	invalidExpiry := callCredentialsHandler(h, owner, http.MethodPost, "/v1/workspaces/ws/service-credentials", `{"name":"agent","expiresAt":"yesterday"}`)
	if invalidExpiry.Code != http.StatusBadRequest {
		t.Fatalf("invalid expiry: %d %s", invalidExpiry.Code, invalidExpiry.Body)
	}
	invalidName := callCredentialsHandler(h, owner, http.MethodPost, "/v1/workspaces/ws/service-credentials", `{"name":""}`)
	if invalidName.Code != http.StatusBadRequest {
		t.Fatalf("empty name: %d %s", invalidName.Code, invalidName.Body)
	}
	missingWorkspace := callCredentialsHandler(h, owner, http.MethodGet, "/v1/workspaces/missing/service-credentials", "")
	if missingWorkspace.Code != http.StatusNotFound {
		t.Fatalf("missing workspace: %d %s", missingWorkspace.Code, missingWorkspace.Body)
	}

	revoked := callCredentialsHandler(h, owner, http.MethodDelete, "/v1/workspaces/ws/service-credentials/cred-1", "")
	if revoked.Code != http.StatusOK || len(grants.requests) != 1 {
		t.Fatalf("revoke: status %d, grants %d, body %s", revoked.Code, len(grants.requests), revoked.Body)
	}
	request := grants.requests[0]
	if request.GetWorkspaceId() != "ws" || request.GetPrincipal().GetKind() != foundryv1.FoundryPrincipal_KIND_SERVICE_CREDENTIAL ||
		request.GetPrincipal().GetId() != "cred-1" || len(request.GetTargets()) != 0 || request.Workflows == nil || request.GetWorkflows() {
		t.Fatalf("grants not cleared: %+v", request)
	}
	listed = callCredentialsHandler(h, owner, http.MethodGet, "/v1/workspaces/ws/service-credentials", "")
	if !strings.Contains(listed.Body.String(), `"revokedAt":"`) || strings.Contains(listed.Body.String(), store.token) {
		t.Fatalf("revoked key missing or token leaked: %s", listed.Body)
	}
	missing := callCredentialsHandler(h, owner, http.MethodDelete, "/v1/workspaces/ws/service-credentials/no-such-key", "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing key: %d %s", missing.Code, missing.Body)
	}
}

func TestServiceCredentialRevokeFailureStillInvalidatesKey(t *testing.T) {
	store := &credentialStoreFake{
		workspaces:  map[string]directory.Workspace{"ws": {ID: "ws", Status: directory.StatusActive}},
		credentials: map[string]directory.ServiceCredential{"cred-1": {ID: "cred-1", WorkspaceID: "ws", Name: "agent"}},
		nextID:      "cred-2", token: "hlxs_0123456789abcdef",
	}
	grants := &grantRemoverFake{err: status.Error(codes.Unavailable, "store offline")}
	h := serviceCredentialsHTTPHandler(store, grants)
	owner := ports.Actor{Source: ports.SourceUser, UserID: "owner"}
	w := callCredentialsHandler(h, owner, http.MethodDelete, "/v1/workspaces/ws/service-credentials/cred-1", "")
	if w.Code != http.StatusServiceUnavailable || store.credentials["cred-1"].RevokedAt == nil {
		t.Fatalf("revoke failure: status %d, revoked %v, body %s", w.Code, store.credentials["cred-1"].RevokedAt, w.Body)
	}
	if len(grants.requests) != 1 {
		t.Fatalf("expected attempted cleanup, got %d requests", len(grants.requests))
	}
}
