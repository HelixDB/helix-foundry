package local

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/local/directory"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/ports"
	"github.com/helixdb/helix-foundry/backend/store"
)

const maxServiceCredentialBody = 1 << 20

type serviceCredentialStore interface {
	Workspace(context.Context, string) (directory.Workspace, error)
	CreateServiceCredential(context.Context, string, string, string, *time.Time) (directory.ServiceCredential, string, error)
	ListServiceCredentials(context.Context, string) ([]directory.ServiceCredential, error)
	RevokeServiceCredential(context.Context, string, string) (directory.ServiceCredential, error)
}

type serviceCredentialGrantRemover interface {
	SetFoundryAccessGrants(context.Context, *foundryv1.SetFoundryAccessGrantsRequest, ...grpc.CallOption) (*foundryv1.SetFoundryAccessGrantsResponse, error)
}

type serviceCredentialView struct {
	ID             string                   `json:"id"`
	Name           string                   `json:"name"`
	TokenPrefix    string                   `json:"tokenPrefix"`
	WorkspaceOwner serviceCredentialOwner   `json:"workspaceOwner"`
	Grants         []serviceCredentialGrant `json:"grants"`
	CreatedBy      string                   `json:"createdBy"`
	ExpiresAt      *time.Time               `json:"expiresAt"`
	RevokedAt      *time.Time               `json:"revokedAt"`
	LastUsedAt     *time.Time               `json:"lastUsedAt"`
	Timestamps     serviceCredentialTimes   `json:"timestamps"`
}

type serviceCredentialOwner struct {
	WorkspaceID string `json:"workspaceId"`
}

type serviceCredentialGrant struct {
	ProjectID   string   `json:"projectId"`
	Permissions []string `json:"permissions"`
}

type serviceCredentialTimes struct {
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func serviceCredentialResponse(credential directory.ServiceCredential) serviceCredentialView {
	return serviceCredentialView{
		ID: credential.ID, Name: credential.Name, TokenPrefix: credential.TokenPrefix,
		WorkspaceOwner: serviceCredentialOwner{WorkspaceID: credential.WorkspaceID},
		Grants:         []serviceCredentialGrant{}, CreatedBy: credential.CreatedBy,
		ExpiresAt: credential.ExpiresAt, RevokedAt: credential.RevokedAt,
		Timestamps: serviceCredentialTimes{CreatedAt: credential.CreatedAt, UpdatedAt: credential.UpdatedAt},
	}
}

func serviceCredentialsHTTPHandler(dir serviceCredentialStore, grants serviceCredentialGrantRemover) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/workspaces/{workspaceID}/service-credentials", func(w http.ResponseWriter, r *http.Request) {
		if _, err := requireLocalCredentialOwner(r.Context()); err != nil {
			writeCredentialError(w, err)
			return
		}
		workspaceID := r.PathValue("workspaceID")
		if err := requireLiveWorkspace(r.Context(), dir, workspaceID); err != nil {
			writeCredentialError(w, err)
			return
		}
		credentials, err := dir.ListServiceCredentials(r.Context(), workspaceID)
		if err != nil {
			writeCredentialError(w, credentialStoreError(err))
			return
		}
		writeCredentialJSON(w, map[string]any{"credentials": serviceCredentialResponses(credentials)})
	})
	mux.HandleFunc("POST /v1/workspaces/{workspaceID}/service-credentials", func(w http.ResponseWriter, r *http.Request) {
		actor, err := requireLocalCredentialOwner(r.Context())
		if err != nil {
			writeCredentialError(w, err)
			return
		}
		workspaceID := r.PathValue("workspaceID")
		if err := requireLiveWorkspace(r.Context(), dir, workspaceID); err != nil {
			writeCredentialError(w, err)
			return
		}
		var request struct {
			Name      string            `json:"name"`
			Grants    []json.RawMessage `json:"grants"`
			ExpiresAt *string           `json:"expiresAt"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxServiceCredentialBody))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			writeCredentialError(w, status.Error(codes.InvalidArgument, "invalid request body"))
			return
		}
		var trailing any
		if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
			writeCredentialError(w, status.Error(codes.InvalidArgument, "invalid request body"))
			return
		}
		if len(request.Grants) != 0 {
			writeCredentialError(w, status.Error(codes.FailedPrecondition, "local service credentials use Foundry source grants, not project grants"))
			return
		}
		var expiresAt *time.Time
		if request.ExpiresAt != nil {
			parsed, err := time.Parse(time.RFC3339, *request.ExpiresAt)
			if err != nil || !parsed.After(time.Now()) {
				writeCredentialError(w, status.Error(codes.InvalidArgument, "expiresAt must be a future RFC 3339 timestamp"))
				return
			}
			expiresAt = &parsed
		}
		credential, token, err := dir.CreateServiceCredential(r.Context(), workspaceID, request.Name, actor.UserID, expiresAt)
		if err != nil {
			writeCredentialError(w, credentialStoreError(err))
			return
		}
		writeCredentialJSON(w, map[string]any{"credential": serviceCredentialResponse(credential), "token": token})
	})
	mux.HandleFunc("PUT /v1/workspaces/{workspaceID}/foundry/access/grants", func(w http.ResponseWriter, r *http.Request) {
		if _, err := requireLocalCredentialOwner(r.Context()); err != nil {
			writeCredentialError(w, err)
			return
		}
		workspaceID := r.PathValue("workspaceID")
		if err := requireLiveWorkspace(r.Context(), dir, workspaceID); err != nil {
			writeCredentialError(w, err)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxServiceCredentialBody))
		if err != nil {
			writeCredentialError(w, status.Error(codes.InvalidArgument, "invalid access-grants request"))
			return
		}
		var request foundryv1.SetFoundryAccessGrantsRequest
		if err := protojson.Unmarshal(body, &request); err != nil || request.GetWorkspaceId() != "" && request.GetWorkspaceId() != workspaceID {
			writeCredentialError(w, status.Error(codes.InvalidArgument, "invalid access-grants request"))
			return
		}
		request.WorkspaceId = workspaceID
		ctx, err := serviceCredentialGRPCContext(r)
		if err != nil {
			writeCredentialError(w, err)
			return
		}
		response, err := grants.SetFoundryAccessGrants(ctx, &request)
		if err != nil {
			writeCredentialError(w, err)
			return
		}
		body, err = protojson.Marshal(response)
		if err != nil {
			writeCredentialError(w, status.Error(codes.Internal, "encode access-grants response"))
			return
		}
		writeCredentialJSON(w, json.RawMessage(body))
	})
	mux.HandleFunc("DELETE /v1/workspaces/{workspaceID}/service-credentials/{id}", func(w http.ResponseWriter, r *http.Request) {
		if _, err := requireLocalCredentialOwner(r.Context()); err != nil {
			writeCredentialError(w, err)
			return
		}
		workspaceID, credentialID := r.PathValue("workspaceID"), r.PathValue("id")
		if err := requireLiveWorkspace(r.Context(), dir, workspaceID); err != nil {
			writeCredentialError(w, err)
			return
		}
		credential, err := dir.RevokeServiceCredential(r.Context(), workspaceID, credentialID)
		if err != nil {
			writeCredentialError(w, credentialStoreError(err))
			return
		}
		ctx, err := serviceCredentialGRPCContext(r)
		if err != nil {
			writeCredentialError(w, err)
			return
		}
		workflows := false
		_, err = grants.SetFoundryAccessGrants(ctx, &foundryv1.SetFoundryAccessGrantsRequest{
			WorkspaceId: workspaceID,
			Principal: &foundryv1.FoundryPrincipal{
				Kind: foundryv1.FoundryPrincipal_KIND_SERVICE_CREDENTIAL,
				Id:   credentialID,
			},
			Workflows: &workflows,
		})
		if err != nil {
			writeCredentialError(w, err)
			return
		}
		writeCredentialJSON(w, map[string]any{"credential": serviceCredentialResponse(credential)})
	})
	return mux
}

func serviceCredentialResponses(credentials []directory.ServiceCredential) []serviceCredentialView {
	views := make([]serviceCredentialView, 0, len(credentials))
	for _, credential := range credentials {
		views = append(views, serviceCredentialResponse(credential))
	}
	return views
}

func requireLocalCredentialOwner(ctx context.Context) (ports.Actor, error) {
	actor, ok := ports.ActorFrom(ctx)
	if !ok || actor.Source != ports.SourceUser || actor.UserID == "" {
		return ports.Actor{}, status.Error(codes.PermissionDenied, "only the workspace owner can manage service credentials")
	}
	return actor, nil
}

func serviceCredentialGRPCContext(r *http.Request) (context.Context, error) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return nil, status.Error(codes.Unauthenticated, "invalid token")
	}
	return metadata.NewOutgoingContext(r.Context(), metadata.Pairs("authorization", values[0])), nil
}

func requireLiveWorkspace(ctx context.Context, dir serviceCredentialStore, workspaceID string) error {
	workspace, err := dir.Workspace(ctx, workspaceID)
	if errors.Is(err, store.ErrNotFound) || err == nil && !workspace.Live() {
		return status.Error(codes.NotFound, "workspace not found")
	}
	if err != nil {
		return status.Errorf(codes.Internal, "read workspace: %v", err)
	}
	return nil
}

func credentialStoreError(err error) error {
	if errors.Is(err, directory.ErrInvalidServiceCredentialName) {
		return status.Error(codes.InvalidArgument, "name must be valid UTF-8, up to 64 characters, and contain no control characters")
	}
	if errors.Is(err, directory.ErrInvalidServiceCredentialExpiry) {
		return status.Error(codes.InvalidArgument, "expiresAt must be a future RFC 3339 timestamp")
	}
	if errors.Is(err, store.ErrNotFound) {
		return status.Error(codes.NotFound, "service credential or workspace not found")
	}
	return status.Errorf(codes.Internal, "service credential: %v", err)
}

func writeCredentialJSON(w http.ResponseWriter, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		writeCredentialError(w, status.Error(codes.Internal, "encode service credential response"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func writeCredentialError(w http.ResponseWriter, err error) {
	w.Header().Set("Cache-Control", "no-store")
	integration.WriteHTTPError(w, err, newRequestID(w))
}
