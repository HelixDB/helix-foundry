package directory

import (
	"context"
	"errors"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

func (s *Service) credentialOwner(ctx context.Context, workspaceID string) (string, error) {
	actor, ok := ports.ActorFrom(ctx)
	if !ok || actor.Source != ports.SourceUser || actor.UserID == "" {
		return "", status.Error(codes.PermissionDenied, "only the owner can manage service credentials")
	}
	owner, err := s.store.Owner(ctx)
	if err != nil {
		return "", status.Error(codes.Internal, "read owner")
	}
	if actor.UserID != owner.ID {
		return "", status.Error(codes.PermissionDenied, "only the owner can manage service credentials")
	}
	if workspaceID == "" {
		return "", status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	workspace, err := s.store.Workspace(ctx, workspaceID)
	if errors.Is(err, store.ErrNotFound) || err == nil && !workspace.Live() {
		return "", status.Error(codes.NotFound, "workspace not found")
	}
	if err != nil {
		return "", status.Error(codes.Internal, "read workspace")
	}
	return owner.ID, nil
}

func (s *Service) CreateServiceCredential(ctx context.Context, req *directoryv1.CreateServiceCredentialRequest) (*directoryv1.CreateServiceCredentialResponse, error) {
	owner, err := s.credentialOwner(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	if len(req.GetGrants()) != 0 {
		return nil, status.Error(codes.InvalidArgument, "local service credentials use Foundry source grants, not project grants")
	}
	var expires *time.Time
	if req.ExpiresAt != nil {
		if err := req.ExpiresAt.CheckValid(); err != nil {
			return nil, status.Error(codes.InvalidArgument, "expires_at must be a future timestamp")
		}
		value := req.ExpiresAt.AsTime()
		expires = &value
	}
	credential, token, err := s.store.CreateServiceCredential(ctx, req.GetWorkspaceId(), req.GetName(), owner, expires)
	switch {
	case errors.Is(err, ErrInvalidServiceCredentialName), errors.Is(err, ErrInvalidServiceCredentialExpiry):
		return nil, status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, store.ErrNotFound):
		return nil, status.Error(codes.NotFound, "workspace not found")
	case err != nil:
		return nil, status.Error(codes.Internal, "create service credential")
	}
	return &directoryv1.CreateServiceCredentialResponse{Credential: credentialProto(credential), Token: token}, nil
}

func (s *Service) ListServiceCredentials(ctx context.Context, req *directoryv1.ListServiceCredentialsRequest) (*directoryv1.ListServiceCredentialsResponse, error) {
	if _, err := s.credentialOwner(ctx, req.GetWorkspaceId()); err != nil {
		return nil, err
	}
	credentials, err := s.store.ListServiceCredentials(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, status.Error(codes.Internal, "list service credentials")
	}
	out := &directoryv1.ListServiceCredentialsResponse{}
	for _, credential := range credentials {
		out.Credentials = append(out.Credentials, credentialProto(credential))
	}
	return out, nil
}

func (s *Service) RevokeServiceCredential(ctx context.Context, req *directoryv1.RevokeServiceCredentialRequest) (*emptypb.Empty, error) {
	if _, err := s.credentialOwner(ctx, req.GetWorkspaceId()); err != nil {
		return nil, err
	}
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}
	if _, err := s.store.RevokeServiceCredential(ctx, req.GetWorkspaceId(), req.GetId()); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, status.Error(codes.NotFound, "service credential not found")
		}
		return nil, status.Error(codes.Internal, "revoke service credential")
	}
	// Disable the key before cleanup: a failed cleanup never restores access.
	if err := store.DeleteFoundryAccessPrincipal(ctx, s.store.db, req.GetWorkspaceId(), access.Principal{Kind: access.PrincipalServiceCredential, ID: req.GetId()}); err != nil {
		return nil, status.Error(codes.Internal, "remove service credential grants")
	}
	return &emptypb.Empty{}, nil
}

func credentialProto(credential ServiceCredential) *directoryv1.ServiceCredential {
	out := &directoryv1.ServiceCredential{
		Id: credential.ID, Name: credential.Name, TokenPrefix: credential.TokenPrefix,
		WorkspaceOwner: &directoryv1.WorkspaceServiceCredentialOwner{WorkspaceId: credential.WorkspaceID},
		CreatedBy:      credential.CreatedBy, Timestamps: timestamps(credential.CreatedAt, credential.UpdatedAt, nil),
	}
	if credential.ExpiresAt != nil {
		out.ExpiresAt = timestamppb.New(*credential.ExpiresAt)
	}
	if credential.RevokedAt != nil {
		out.RevokedAt = timestamppb.New(*credential.RevokedAt)
	}
	return out
}
