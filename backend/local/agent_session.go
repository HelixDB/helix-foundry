package local

import (
	"context"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/local/directory"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	"github.com/helixdb/helix-foundry/backend/ports"
	"github.com/helixdb/helix-foundry/backend/store"
)

// AgentSessions opens the Assistant's sessions on a standalone install
// (integration.SessionHost): the owner's tools, as the install's MCP gives
// them, and Founder's own API (integration.FounderAPI), both calling the
// install's own gRPC with the site token, inside this process only. Its
// confirmations bind the owner, so the worker that prepares an action and
// the API that runs it match.
type AgentSessions struct {
	auth      *Authenticator
	service   *integration.Service
	founder   integration.FounderAPI
	directory directoryv1.DirectoryServiceClient
	siteToken string
}

var _ integration.SessionHost = (*AgentSessions)(nil)

// NewAgentSessions opens sessions on service (LocalService's) as the owner
// auth authenticates, with founder (the install's gRPC client) as their
// Founder and siteToken on every call.
func NewAgentSessions(auth *Authenticator, service *integration.Service, founder integration.FounderAPI, directory directoryv1.DirectoryServiceClient,
	siteToken string) *AgentSessions {
	return &AgentSessions{auth: auth, service: service.ForAgent(), founder: founder, directory: directory, siteToken: siteToken}
}

// Session opens the owner's tools in actor's workspace, and that workspace
// alone: a call naming another is not found, though the owner has it, so a
// turn reads and prepares only in its own. Any other user, or a workspace the
// owner no longer has, is refused: an install has one person. Its calls say
// what they came through (actor's Via, in ViaHeader), for the audit log.
func (s *AgentSessions) Session(ctx context.Context, actor ports.Actor, confirm integration.ConfirmMode) (integration.Session, error) {
	via, err := viaValue(actor)
	if err != nil {
		return integration.Session{}, status.Error(codes.InvalidArgument, err.Error())
	}
	if s.auth.team != nil {
		return s.teamSession(ctx, actor, via, confirm)
	}
	owner, err := s.auth.directory.Owner(ctx)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return integration.Session{}, status.Error(codes.PermissionDenied, "the install has no owner")
	case err != nil:
		return integration.Session{}, err
	case actor.Source != ports.SourceUser || actor.UserID != owner.ID:
		return integration.Session{}, status.Error(codes.PermissionDenied, "Founder acts only for the install's owner")
	}
	w, err := s.auth.directory.Workspace(ctx, actor.WorkspaceID)
	switch {
	case errors.Is(err, store.ErrNotFound) || err == nil && (w.DeletedAt != nil || w.Status == directory.StatusDeleted):
		return integration.Session{}, status.Error(codes.NotFound, "workspace not found")
	case err != nil:
		return integration.Session{}, err
	}
	// The owner, as the front end's gate makes them: what the confirmations bind.
	ctx = ports.WithActor(ctx, ports.Actor{Source: ports.SourceUser, UserID: owner.ID, WorkspaceID: actor.WorkspaceID,
		QueryRead: ports.AllProjects(), QueryWrite: ports.AllProjects()})
	// Only the site token goes to gRPC, which checks it as it checks the site's,
	// with what the session came through.
	md := metadata.Pairs("authorization", "Bearer "+s.siteToken)
	if via != "" {
		md.Set(ViaHeader, via)
	}
	ctx = metadata.NewOutgoingContext(ctx, md)
	identity := ownerIdentity(s.auth, func(context.Context) string { return actor.WorkspaceID })
	identity.Confirm = confirm
	authorize := identity.Authorize
	identity.Authorize = func(ctx context.Context, req any, grant integration.Grant, methods ...string) error {
		if r, ok := req.(interface{ GetWorkspaceId() string }); ok && r.GetWorkspaceId() != actor.WorkspaceID {
			return status.Error(codes.NotFound, "resource not found")
		}
		return authorize(ctx, req, grant, methods...)
	}
	identity.Allows = func(workspaceID, _ string, _ integration.Grant) bool { return workspaceID == actor.WorkspaceID }
	return integration.Session{Ctx: ctx, Service: s.service, Identity: identity, Founder: s.founder, HostTools: func(server *mcp.Server) {
		addLocalDiscovery(s.service, server, identity, s.directory, actor.WorkspaceID)
	}}, nil
}

// teamSession opens a team member's tools in actor's workspace, as their role
// lets them: their calls go to the install's own gRPC with the internal token
// and the member they act for, which the front end checks as it checks the
// member's own, and via. Anyone who isn't a member now is refused.
func (s *AgentSessions) teamSession(ctx context.Context, actor ports.Actor, via string, confirm integration.ConfirmMode) (integration.Session, error) {
	if actor.Source != ports.SourceUser || actor.UserID == "" {
		return integration.Session{}, status.Error(codes.PermissionDenied, "Founder acts only for a member of this install")
	}
	u, err := s.auth.directory.User(ctx, actor.UserID)
	switch {
	case errors.Is(err, store.ErrNotFound) || err == nil && (u.Issuer == "" || u.RemovedAt != nil):
		return integration.Session{}, status.Error(codes.PermissionDenied, "Founder acts only for a member of this install")
	case err != nil:
		return integration.Session{}, err
	}
	w, err := s.auth.directory.Workspace(ctx, actor.WorkspaceID)
	switch {
	case errors.Is(err, store.ErrNotFound) || err == nil && (w.DeletedAt != nil || w.Status == directory.StatusDeleted):
		return integration.Session{}, status.Error(codes.NotFound, "workspace not found")
	case err != nil:
		return integration.Session{}, err
	}
	member := actorFor(u)
	member.WorkspaceID = actor.WorkspaceID
	ctx = withRole(ports.WithActor(ctx, member), u.Role)
	md := metadata.Pairs("authorization", "Bearer "+s.auth.team.Internal, ActAsHeader, u.ID)
	if via != "" {
		md.Set(ViaHeader, via)
	}
	ctx = metadata.NewOutgoingContext(ctx, md)
	identity := memberIdentity(s.auth, u.Role, func(context.Context) string { return actor.WorkspaceID })
	identity.Confirm = confirm
	authorize := identity.Authorize
	identity.Authorize = func(ctx context.Context, req any, grant integration.Grant, methods ...string) error {
		if r, ok := req.(interface{ GetWorkspaceId() string }); ok && r.GetWorkspaceId() != actor.WorkspaceID {
			return status.Error(codes.NotFound, "resource not found")
		}
		return authorize(ctx, req, grant, methods...)
	}
	allows := identity.Allows
	identity.Allows = func(workspaceID, projectID string, grant integration.Grant) bool {
		return workspaceID == actor.WorkspaceID && allows(workspaceID, projectID, grant)
	}
	return integration.Session{Ctx: ctx, Service: s.service, Identity: identity, Founder: s.founder, HostTools: func(server *mcp.Server) {
		addLocalDiscovery(s.service, server, identity, s.directory, actor.WorkspaceID)
	}}, nil
}

// memberIdentity is a team member's tools' identity: what role may do, each
// call checked as the front end checks it.
func memberIdentity(auth *Authenticator, role directory.Role, only func(context.Context) string) *integration.Identity {
	may := rolePermissions[role]
	return &integration.Identity{
		User:          true,
		HasPermission: func(p integration.Permission) bool { return may[permission(p)] },
		Allows: func(_, _ string, grant integration.Grant) bool {
			switch grant {
			case integration.QueryRead:
				return may[permQueryRead]
			case integration.QueryWrite:
				return may[permQueryWrite]
			}
			return may[permRead]
		},
		WithScope:     func(ctx context.Context, _ string, _ bool) context.Context { return ctx },
		Authorize:     authorizeTool(auth),
		OnlyWorkspace: only,
	}
}
