package directory

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	"github.com/helixdb/helix-foundry/backend/store"
)

// The member and invitation routes, a team install's: the WFE's paths and
// JSON. A standalone install has one owner and refuses them. The front end
// has checked the caller may read (or manage) the request's workspace; the
// store holds the rules a role can't express (an owner set by the install,
// the last owner, an admin and owners).

// errOneOwner refuses the member routes on a standalone install.
var errOneOwner = status.Error(codes.FailedPrecondition, "local mode has one owner")

// teamCaller is the caller's id on a team install, or why not.
func (s *Service) teamCaller(ctx context.Context) (string, error) {
	if s.team == nil {
		return "", errOneOwner
	}
	return caller(ctx)
}

func (s *Service) ListWorkspaceMembers(ctx context.Context, req *directoryv1.ListWorkspaceMembersRequest) (*directoryv1.ListWorkspaceMembersResponse, error) {
	if _, err := s.teamCaller(ctx); err != nil {
		return nil, err
	}
	if req.GetWorkspaceId() == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	users, err := s.store.ListMembers(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list members: %v", err)
	}
	out := &directoryv1.ListWorkspaceMembersResponse{}
	for _, u := range users {
		out.Members = append(out.Members, memberProto(req.GetWorkspaceId(), u))
	}
	return out, nil
}

func (s *Service) InviteWorkspaceMember(ctx context.Context, req *directoryv1.InviteWorkspaceMemberRequest) (*emptypb.Empty, error) {
	actor, err := s.teamCaller(ctx)
	if err != nil {
		return nil, err
	}
	role, err := roleOf(req.GetRole())
	if err != nil {
		return nil, err
	}
	if err := teamError(s.store.Invite(ctx, actor, req.GetEmail(), role, s.team.policy), "invite"); err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, nil
}

func (s *Service) ListWorkspaceInvitations(ctx context.Context, req *directoryv1.ListWorkspaceInvitationsRequest) (*directoryv1.ListWorkspaceInvitationsResponse, error) {
	if _, err := s.teamCaller(ctx); err != nil {
		return nil, err
	}
	invitations, err := s.store.ListInvitations(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list invitations: %v", err)
	}
	out := &directoryv1.ListWorkspaceInvitationsResponse{}
	for _, inv := range invitations {
		out.Invitations = append(out.Invitations, &directoryv1.WorkspaceInvitation{
			Id: inv.ID, WorkspaceId: req.GetWorkspaceId(), Email: inv.Email, Role: roleProto(inv.Role),
			Timestamps: timestamps(inv.CreatedAt, inv.UpdatedAt, nil),
		})
	}
	return out, nil
}

func (s *Service) RevokeWorkspaceInvitation(ctx context.Context, req *directoryv1.RevokeWorkspaceInvitationRequest) (*emptypb.Empty, error) {
	actor, err := s.teamCaller(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetInvitationId() == "" {
		return nil, status.Error(codes.InvalidArgument, "invitation_id is required")
	}
	if err := teamError(s.store.RevokeInvitation(ctx, actor, req.GetInvitationId()), "revoke invitation"); err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, nil
}

func (s *Service) RemoveWorkspaceMember(ctx context.Context, req *directoryv1.RemoveWorkspaceMemberRequest) (*emptypb.Empty, error) {
	actor, err := s.teamCaller(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetUserId() == "" {
		return nil, status.Error(codes.InvalidArgument, "user_id is required")
	}
	if err := teamError(s.store.RemoveMember(ctx, actor, req.GetUserId(), s.team.policy), "remove member"); err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, nil
}

func (s *Service) UpdateMemberRole(ctx context.Context, req *directoryv1.UpdateMemberRoleRequest) (*directoryv1.UpdateMemberRoleResponse, error) {
	actor, err := s.teamCaller(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetUserId() == "" {
		return nil, status.Error(codes.InvalidArgument, "user_id is required")
	}
	role, err := roleOf(req.GetRole())
	if err != nil {
		return nil, err
	}
	u, err := s.store.SetRole(ctx, actor, req.GetUserId(), role, s.team.policy)
	if err := teamError(err, "update role"); err != nil {
		return nil, err
	}
	return &directoryv1.UpdateMemberRoleResponse{Member: memberProto(req.GetWorkspaceId(), u)}, nil
}

// teamError is err as the caller is told it: a status as it is, anything
// else Internal.
func teamError(err error, what string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrNotFound):
		return status.Error(codes.NotFound, "member not found")
	case status.Code(err) != codes.Unknown:
		return err
	}
	return status.Errorf(codes.Internal, "%s: %v", what, err)
}

func roleOf(r directoryv1.WorkspaceRole) (Role, error) {
	switch r {
	case directoryv1.WorkspaceRole_WORKSPACE_ROLE_OWNER:
		return RoleOwner, nil
	case directoryv1.WorkspaceRole_WORKSPACE_ROLE_ADMIN:
		return RoleAdmin, nil
	case directoryv1.WorkspaceRole_WORKSPACE_ROLE_MEMBER:
		return RoleMember, nil
	}
	return "", status.Error(codes.InvalidArgument, "role must be WORKSPACE_ROLE_OWNER, WORKSPACE_ROLE_ADMIN or WORKSPACE_ROLE_MEMBER")
}

func roleProto(r Role) directoryv1.WorkspaceRole {
	switch r {
	case RoleOwner:
		return directoryv1.WorkspaceRole_WORKSPACE_ROLE_OWNER
	case RoleAdmin:
		return directoryv1.WorkspaceRole_WORKSPACE_ROLE_ADMIN
	case RoleMember:
		return directoryv1.WorkspaceRole_WORKSPACE_ROLE_MEMBER
	}
	return directoryv1.WorkspaceRole_WORKSPACE_ROLE_UNSPECIFIED
}

func memberProto(workspaceID string, u User) *directoryv1.WorkspaceMember {
	return &directoryv1.WorkspaceMember{
		Id: u.ID, WorkspaceId: workspaceID, User: userProto(u), Role: roleProto(u.Role),
		Timestamps: timestamps(u.CreatedAt, u.UpdatedAt, nil),
	}
}

// slugOf is a workspace slug made from a name: lowercase letters and numbers,
// words joined by "-"; "workspace" when nothing is left.
func slugOf(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
		default:
			dash = true
		}
		if b.Len() >= MaxSlug-1 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	for _, reserved := range reservedSlugs {
		if slug == reserved {
			slug += "-workspace"
		}
	}
	if slug == "" {
		return "workspace"
	}
	return truncate(slug, MaxSlug)
}
