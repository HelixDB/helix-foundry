package api

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// Role permissions (access.RolePermissions, Settings › Roles): what a
// workspace's admins and members may do in each area, as its owners set it.
// authorize refuses every call of an admin or member, a grantee's included,
// whose method's use (access.UseOf) their role's levels don't admit, after
// the front end's own checks and the source-grant rules: they only ever
// narrow. Owners, service credentials (agents' keys, a Slack bot), event
// sources and the door are not roles' and pass. A workspace whose owners
// set nothing stores nothing, and its calls read no role.

// roleRefusedReason names a call a role's level refused, in its ErrorInfo.
const roleRefusedReason = "FOUNDRY_ROLE_REFUSED"

// areaNames are the areas as a refusal names them.
var areaNames = map[access.Area]string{
	access.AreaAnalyst: "the Analyst", access.AreaFounder: "Founder", access.AreaDashboards: "dashboards", access.AreaAgents: "agents",
	access.AreaOntologies: "ontologies", access.AreaConnectors: "connectors", access.AreaUsage: "usage", access.AreaSettings: "settings",
}

// roleScope is the role a call was admitted as, with its workspace's
// levels: what a handler reads to say what the caller may do.
type roleScope struct {
	role   access.Role
	levels access.RolePermissions
}

type roleScopeKey struct{}

// areaEditable reports whether the call ctx is of may change area: true
// unless authorize admitted it as an admin or member whose level there is
// below Edit. Handlers clear the Can* flags they answer with it, so a page
// offers nothing its role's level refuses.
func areaEditable(ctx context.Context, area access.Area) bool {
	sc, ok := ctx.Value(roleScopeKey{}).(roleScope)
	return !ok || sc.levels.Level(sc.role, area) == access.LevelEdit
}

// roleOf is the configurable role of a workspace member: false for an
// owner, who may do everything, and for no member, whom the front end
// refused already.
func roleOf(r ports.Role) (access.Role, bool) {
	switch r {
	case ports.RoleAdmin:
		return access.RoleAdmin, true
	case ports.RoleMember:
		return access.RoleMember, true
	}
	return 0, false
}

// checkRole refuses a person's call to method that their role's levels in
// the request's workspace don't admit, PERMISSION_DENIED with reason
// FOUNDRY_ROLE_REFUSED; it returns ctx carrying the roleScope it admitted
// the call as. It reads the workspace's levels first and stops when its
// owners set none, so a workspace without Roles reads no role. Levels or a
// role that can't be read refuse the call (Unavailable): set levels fail
// closed.
func (s *Service) checkRole(ctx context.Context, method string, req any) (context.Context, error) {
	a := actor(ctx)
	if a.UserID == "" || a.ServiceCredentialID != "" {
		return ctx, nil
	}
	workspaceID := a.WorkspaceID
	if r, ok := req.(interface{ GetWorkspaceId() string }); ok && r.GetWorkspaceId() != "" {
		workspaceID = r.GetWorkspaceId()
	}
	if workspaceID == "" {
		return ctx, nil
	}
	perms, err := s.deps.DB.GetFoundryRolePermissions(ctx, workspaceID)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "read the workspace's roles: %v", err)
	}
	if len(perms.Levels) == 0 {
		return ctx, nil
	}
	if s.deps.People == nil {
		return nil, status.Error(codes.Unavailable, "read your role: this host has no members")
	}
	m, err := s.deps.People.Member(ctx, workspaceID, a.UserID)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "read your role: %v", err)
	}
	role, ok := roleOf(m.Role)
	if !ok {
		return ctx, nil
	}
	use := access.UseOf(method)
	if !perms.Levels.Admits(role, use) {
		return nil, roleRefusal(workspaceID, role, use, perms.Levels)
	}
	return context.WithValue(ctx, roleScopeKey{}, roleScope{role: role, levels: perms.Levels}), nil
}

// roleRefusal says why role may not make a call of use: it names the first
// area use needs and the role's level there.
func roleRefusal(workspaceID string, role access.Role, use access.Use, levels access.RolePermissions) error {
	area := use.Areas()[0]
	level := levels.Level(role, area)
	msg := fmt.Sprintf("%ss of this workspace can't see %s: an owner hid it in Settings › Roles", role.Key(), areaNames[area])
	if level == access.LevelView {
		msg = fmt.Sprintf("%ss of this workspace can only view %s: an owner set it in Settings › Roles", role.Key(), areaNames[area])
	}
	st := status.New(codes.PermissionDenied, msg)
	detail, err := st.WithDetails(&errdetails.ErrorInfo{Reason: roleRefusedReason, Domain: foundryDomain,
		Metadata: map[string]string{"workspace_id": workspaceID, "role": role.Key(), "area": area.Key(), "level": level.Key()}})
	if err != nil {
		return st.Err()
	}
	return detail.Err()
}

var (
	rolesToProto = map[access.Role]foundryv1.FoundryRole{
		access.RoleAdmin: foundryv1.FoundryRole_FOUNDRY_ROLE_ADMIN, access.RoleMember: foundryv1.FoundryRole_FOUNDRY_ROLE_MEMBER,
	}
	areasToProto = map[access.Area]foundryv1.FoundryArea{
		access.AreaAnalyst: foundryv1.FoundryArea_FOUNDRY_AREA_ANALYST, access.AreaFounder: foundryv1.FoundryArea_FOUNDRY_AREA_FOUNDER,
		access.AreaDashboards: foundryv1.FoundryArea_FOUNDRY_AREA_DASHBOARDS, access.AreaAgents: foundryv1.FoundryArea_FOUNDRY_AREA_AGENTS,
		access.AreaOntologies: foundryv1.FoundryArea_FOUNDRY_AREA_ONTOLOGIES, access.AreaConnectors: foundryv1.FoundryArea_FOUNDRY_AREA_CONNECTORS,
		access.AreaUsage: foundryv1.FoundryArea_FOUNDRY_AREA_USAGE, access.AreaSettings: foundryv1.FoundryArea_FOUNDRY_AREA_SETTINGS,
	}
	levelsToProto = map[access.Level]foundryv1.FoundryAreaLevel{
		access.LevelHidden: foundryv1.FoundryAreaLevel_FOUNDRY_AREA_LEVEL_HIDDEN, access.LevelView: foundryv1.FoundryAreaLevel_FOUNDRY_AREA_LEVEL_VIEW,
		access.LevelEdit: foundryv1.FoundryAreaLevel_FOUNDRY_AREA_LEVEL_EDIT,
	}
)

// fromProto is the key of m that maps to v: false for UNSPECIFIED or a
// value this release doesn't know.
func fromProto[K comparable, V comparable](m map[K]V, v V) (K, bool) {
	for k, x := range m {
		if x == v {
			return k, true
		}
	}
	var zero K
	return zero, false
}

// GetFoundryRolePermissions answers every role's level in every area, and
// whether the caller may change them: any member reads them, so the site
// hides what their role's levels hide.
func (s *Service) GetFoundryRolePermissions(ctx context.Context, req *foundryv1.GetFoundryRolePermissionsRequest) (
	*foundryv1.FoundryRolePermissionsResponse, error) {
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	err := s.roleOwner(ctx, ws)
	if err != nil && !errors.Is(err, errRolesOwners) {
		return nil, err
	}
	return s.rolePermissionsResponse(ctx, ws, err == nil)
}

// SetFoundryRolePermissions replaces what the workspace's admins and members
// may do: a signed-in owner only. Every call of theirs reads it at once.
func (s *Service) SetFoundryRolePermissions(ctx context.Context, req *foundryv1.SetFoundryRolePermissionsRequest) (
	*foundryv1.FoundryRolePermissionsResponse, error) {
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	if err := s.roleOwner(ctx, ws); err != nil {
		return nil, err
	}
	levels := access.RolePermissions{}
	for _, p := range req.GetPermissions() {
		role, okRole := fromProto(rolesToProto, p.GetRole())
		area, okArea := fromProto(areasToProto, p.GetArea())
		level, okLevel := fromProto(levelsToProto, p.GetLevel())
		if !okRole || !okArea || !okLevel {
			return nil, status.Errorf(codes.InvalidArgument, "role %v, area %v and level %v must each be one Foundry knows", p.GetRole(), p.GetArea(), p.GetLevel())
		}
		cell := access.RoleArea{Role: role, Area: area}
		if _, twice := levels[cell]; twice {
			return nil, status.Errorf(codes.InvalidArgument, "%ss' %s is named twice", role.Key(), area.Key())
		}
		levels[cell] = level
	}
	if err := levels.Check(); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	switch err := s.deps.DB.SetFoundryRolePermissions(ctx, ws, levels, actor(ctx).UserID); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "workspace not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "save the roles: %v", err)
	}
	return s.rolePermissionsResponse(ctx, ws, true)
}

// errRolesOwners refuses a change by anyone but an owner.
var errRolesOwners = status.Error(codes.PermissionDenied, "only the workspace's owners change what its roles can do")

// roleOwner refuses the caller unless they are a signed-in owner of
// workspaceID, asked now: never a grantee, a key or an event source, and no
// one where the host has no People port to ask. A role that can't be read
// is Unavailable.
func (s *Service) roleOwner(ctx context.Context, workspaceID string) error {
	a := actor(ctx)
	if _, grantee := access.GranteeFrom(ctx); grantee || (a.Source != ports.SourceUser && a.Source != ports.SourceMCP) ||
		a.UserID == "" || a.ServiceCredentialID != "" || s.deps.People == nil {
		return errRolesOwners
	}
	m, err := s.deps.People.Member(ctx, workspaceID, a.UserID)
	switch {
	case err != nil:
		return status.Errorf(codes.Unavailable, "read your role: %v", err)
	case m.Role != ports.RoleOwner:
		return errRolesOwners
	}
	return nil
}

// rolePermissionsResponse reads the workspace's levels, every cell of them,
// canChange saying whether the caller may change them.
func (s *Service) rolePermissionsResponse(ctx context.Context, workspaceID string, canChange bool) (*foundryv1.FoundryRolePermissionsResponse, error) {
	stored, err := s.deps.DB.GetFoundryRolePermissions(ctx, workspaceID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the workspace's roles: %v", err)
	}
	out := &foundryv1.FoundryRolePermissions{CanChange: canChange, UpdatedByUserId: stored.UpdatedByUserID}
	if stored.UpdatedAt != nil {
		out.UpdatedAt = timestamppb.New(*stored.UpdatedAt)
	}
	for _, role := range access.Roles() {
		for _, area := range access.Areas() {
			out.Permissions = append(out.Permissions, &foundryv1.FoundryRolePermission{Role: rolesToProto[role], Area: areasToProto[area],
				Level: levelsToProto[stored.Levels.Level(role, area)], DefaultLevel: levelsToProto[access.Default(role, area)]})
		}
	}
	return &foundryv1.FoundryRolePermissionsResponse{Permissions: out}, nil
}
