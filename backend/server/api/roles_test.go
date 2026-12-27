package api

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// roleStore is accessStore keeping the audit log's events.
type roleStore struct {
	*accessStore
	events []audit.Event
}

func (s *roleStore) AppendFoundryAuditEvent(_ context.Context, ev audit.Event) error {
	s.events = append(s.events, ev)
	return nil
}

// The people of ws-1 by role, signed in to the site.
var (
	asOwner  = ports.Actor{Source: ports.SourceUser, UserID: "user-owner", WorkspaceID: "ws-1"}
	asAdmin  = ports.Actor{Source: ports.SourceUser, UserID: "user-admin", WorkspaceID: "ws-1"}
	asMember = ports.Actor{Source: ports.SourceUser, UserID: "user-member", WorkspaceID: "ws-1"}
)

func roleService(t *testing.T) (*Service, *roleStore) {
	t.Helper()
	s, access := accessService(t)
	store := &roleStore{accessStore: access}
	s.deps.DB = store
	s.deps.People = accessPeople{
		"user-owner": {Role: ports.RoleOwner}, "user-admin": {Role: ports.RoleAdmin}, "user-member": {Role: ports.RoleMember},
		"user-9": {Role: ports.RoleMember},
	}
	return s, store
}

// refusedByRole reports whether err is a role's refusal.
func refusedByRole(err error) bool {
	return status.Code(err) == codes.PermissionDenied && reason(err) == roleRefusedReason
}

// An admin's or member's call is held to their role's levels: Hidden
// refuses an area's reads and writes, View its writes, and a read several
// areas share passes while any of them is seen. Owners, keys and a
// workspace that set nothing are never held.
func TestRoleLevelsHoldCalls(t *testing.T) {
	s, store := roleService(t)
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	listQuestions := func(a ports.Actor) error {
		_, err := client.ListFoundryQuestions(as(a), &foundryv1.ListFoundryQuestionsRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		return err
	}
	cancelQuestion := func(a ports.Actor) error {
		_, err := client.CancelFoundryQuestion(as(a), &foundryv1.CancelFoundryQuestionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: "q-x"})
		return err
	}
	listOntologies := func(a ports.Actor) error {
		_, err := client.ListFoundryOntologies(as(a), &foundryv1.ListFoundryOntologiesRequest{WorkspaceId: "ws-1"})
		return err
	}

	t.Run("a workspace that set nothing reads no role", func(t *testing.T) {
		people := s.deps.People
		s.deps.People = failingPeople{}
		defer func() { s.deps.People = people }()
		for _, a := range []ports.Actor{asAdmin, asMember} {
			assert.False(t, refusedByRole(cancelQuestion(a)))
			assert.NotEqual(t, codes.Unavailable, status.Code(listQuestions(a)), "no role was read")
		}
	})

	t.Run("view refuses writes, hidden reads too", func(t *testing.T) {
		store.roles = map[string]access.RolePermissions{"ws-1": {{Role: access.RoleMember, Area: access.AreaAnalyst}: access.LevelView}}
		err := cancelQuestion(asMember)
		require.True(t, refusedByRole(err), "%v", err)
		assert.Contains(t, status.Convert(err).Message(), "members of this workspace can only view the Analyst")
		assert.False(t, refusedByRole(listQuestions(asMember)))
		assert.False(t, refusedByRole(cancelQuestion(asAdmin)), "an admin's levels are their own")

		store.roles["ws-1"] = access.RolePermissions{
			{Role: access.RoleMember, Area: access.AreaAnalyst}: access.LevelHidden,
			// Founder and agents' runs read questions too.
			{Role: access.RoleMember, Area: access.AreaFounder}: access.LevelHidden,
			{Role: access.RoleMember, Area: access.AreaAgents}:  access.LevelHidden,
		}
		err = listQuestions(asMember)
		require.True(t, refusedByRole(err), "%v", err)
		assert.Contains(t, status.Convert(err).Message(), "can't see the Analyst")
	})

	t.Run("Founder asks with the Analyst hidden", func(t *testing.T) {
		ask := func(a ports.Actor) error {
			_, err := client.AskFoundryQuestion(as(a), &foundryv1.AskFoundryQuestionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1",
				Question: "How many customers?", ClientToken: "tok-1"})
			return err
		}
		store.roles = map[string]access.RolePermissions{"ws-1": {{Role: access.RoleMember, Area: access.AreaAnalyst}: access.LevelHidden}}
		assert.False(t, refusedByRole(ask(asMember)), "Founder's helix_foundry_ask, at Edit, asks")
		store.roles["ws-1"][access.RoleArea{Role: access.RoleMember, Area: access.AreaFounder}] = access.LevelView
		assert.False(t, refusedByRole(ask(asMember)), "an agent's run, at Edit, asks")
		store.roles["ws-1"][access.RoleArea{Role: access.RoleMember, Area: access.AreaAgents}] = access.LevelView
		err := ask(asMember)
		require.True(t, refusedByRole(err), "%v", err)
		assert.Contains(t, status.Convert(err).Message(), "can't see the Analyst")
	})

	t.Run("a read several areas share needs any one of them", func(t *testing.T) {
		hidden := access.RolePermissions{}
		for _, a := range []access.Area{access.AreaOntologies, access.AreaAnalyst, access.AreaFounder, access.AreaDashboards, access.AreaAgents} {
			hidden[access.RoleArea{Role: access.RoleAdmin, Area: a}] = access.LevelHidden
		}
		store.roles = map[string]access.RolePermissions{"ws-1": hidden}
		assert.False(t, refusedByRole(listOntologies(asAdmin)), "Usage still picks an ontology")
		hidden[access.RoleArea{Role: access.RoleAdmin, Area: access.AreaUsage}] = access.LevelHidden
		assert.True(t, refusedByRole(listOntologies(asAdmin)))
		assert.False(t, refusedByRole(listOntologies(asMember)))
	})

	t.Run("owners, keys and calls of no workspace pass", func(t *testing.T) {
		all := access.RolePermissions{}
		for _, r := range access.Roles() {
			for _, a := range access.Areas() {
				all[access.RoleArea{Role: r, Area: a}] = access.LevelHidden
			}
		}
		store.roles = map[string]access.RolePermissions{"ws-1": all}
		assert.False(t, refusedByRole(cancelQuestion(asOwner)))
		assert.False(t, refusedByRole(listOntologies(asOwner)))
		key := ports.Actor{Source: ports.SourceMCP, ServiceCredentialID: "cred-x", WorkspaceID: "ws-1"}
		assert.False(t, refusedByRole(listOntologies(key)))
		// Not a member of ws-1 (accessPeople answers none elsewhere): the
		// front end decides.
		stranger := ports.Actor{Source: ports.SourceUser, UserID: "user-stranger", WorkspaceID: "ws-1"}
		assert.False(t, refusedByRole(listOntologies(stranger)))
		// Every member reads the roles, so the site hides what is hidden.
		_, err := client.GetFoundryRolePermissions(as(asMember), &foundryv1.GetFoundryRolePermissionsRequest{WorkspaceId: "ws-1"})
		require.NoError(t, err)
	})

	t.Run("a grantee is held too", func(t *testing.T) {
		hidden := access.RolePermissions{}
		for _, a := range []access.Area{access.AreaOntologies, access.AreaAnalyst, access.AreaFounder, access.AreaDashboards, access.AreaAgents, access.AreaUsage} {
			hidden[access.RoleArea{Role: access.RoleMember, Area: a}] = access.LevelHidden
		}
		store.roles = map[string]access.RolePermissions{"ws-1": hidden}
		assert.True(t, refusedByRole(listOntologies(member)), "user-9 calls through their grants, as a member")
	})

	t.Run("set levels fail closed", func(t *testing.T) {
		store.roles = map[string]access.RolePermissions{"ws-1": {{Role: access.RoleMember, Area: access.AreaAnalyst}: access.LevelView}}
		people := s.deps.People
		s.deps.People = failingPeople{}
		assert.Equal(t, codes.Unavailable, status.Code(listQuestions(asMember)))
		s.deps.People = nil
		assert.Equal(t, codes.Unavailable, status.Code(listQuestions(asMember)))
		s.deps.People = people
		store.rolesErr = errors.New("db down")
		assert.Equal(t, codes.Unavailable, status.Code(listQuestions(asMember)))
		store.rolesErr = nil
	})
}

// Any member reads every cell; only an owner sets them, never above a
// role's default, and the change is in the audit log.
func TestRolePermissionsRoutes(t *testing.T) {
	s, store := roleService(t)
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	get := func(a ports.Actor) (*foundryv1.FoundryRolePermissions, error) {
		resp, err := client.GetFoundryRolePermissions(as(a), &foundryv1.GetFoundryRolePermissionsRequest{WorkspaceId: "ws-1"})
		return resp.GetPermissions(), err
	}
	set := func(a ports.Actor, perms ...*foundryv1.FoundryRolePermission) (*foundryv1.FoundryRolePermissions, error) {
		resp, err := client.SetFoundryRolePermissions(as(a), &foundryv1.SetFoundryRolePermissionsRequest{WorkspaceId: "ws-1", Permissions: perms})
		return resp.GetPermissions(), err
	}
	cell := func(role foundryv1.FoundryRole, area foundryv1.FoundryArea, level foundryv1.FoundryAreaLevel) *foundryv1.FoundryRolePermission {
		return &foundryv1.FoundryRolePermission{Role: role, Area: area, Level: level}
	}
	levelOf := func(p *foundryv1.FoundryRolePermissions, role foundryv1.FoundryRole, area foundryv1.FoundryArea) *foundryv1.FoundryRolePermission {
		for _, c := range p.GetPermissions() {
			if c.GetRole() == role && c.GetArea() == area {
				return c
			}
		}
		return nil
	}
	const (
		pMember     = foundryv1.FoundryRole_FOUNDRY_ROLE_MEMBER
		pAdmin      = foundryv1.FoundryRole_FOUNDRY_ROLE_ADMIN
		pDashboards = foundryv1.FoundryArea_FOUNDRY_AREA_DASHBOARDS
		pConnectors = foundryv1.FoundryArea_FOUNDRY_AREA_CONNECTORS
		pView       = foundryv1.FoundryAreaLevel_FOUNDRY_AREA_LEVEL_VIEW
		pEdit       = foundryv1.FoundryAreaLevel_FOUNDRY_AREA_LEVEL_EDIT
		pHidden     = foundryv1.FoundryAreaLevel_FOUNDRY_AREA_LEVEL_HIDDEN
	)

	t.Run("every member reads every cell at its default", func(t *testing.T) {
		for _, a := range []ports.Actor{asMember, asAdmin, asOwner} {
			p, err := get(a)
			require.NoError(t, err)
			require.Len(t, p.GetPermissions(), 16)
			assert.Equal(t, a.UserID == asOwner.UserID, p.GetCanChange())
			assert.Nil(t, p.GetUpdatedAt())
			c := levelOf(p, pMember, pConnectors)
			assert.Equal(t, pView, c.GetLevel())
			assert.Equal(t, pView, c.GetDefaultLevel())
			assert.Equal(t, pEdit, levelOf(p, pAdmin, pConnectors).GetLevel())
		}
		assert.Equal(t, pAdmin, (func() foundryv1.FoundryRole { p, _ := get(asMember); return p.GetPermissions()[0].GetRole() })(), "admins first")
	})

	t.Run("only an owner sets them", func(t *testing.T) {
		for _, a := range []ports.Actor{asAdmin, asMember, member,
			{Source: ports.SourceMCP, ServiceCredentialID: "cred-x", WorkspaceID: "ws-1"}} {
			_, err := set(a, cell(pMember, pDashboards, pView))
			assert.Equal(t, codes.PermissionDenied, status.Code(err), "%+v", a)
		}
		assert.Empty(t, store.roles["ws-1"])
	})

	t.Run("an owner's set replaces them, and is recorded", func(t *testing.T) {
		p, err := set(asOwner, cell(pMember, pDashboards, pView), cell(pAdmin, pConnectors, pHidden), cell(pMember, pConnectors, pView))
		require.NoError(t, err)
		assert.True(t, p.GetCanChange())
		assert.Equal(t, pView, levelOf(p, pMember, pDashboards).GetLevel())
		assert.Equal(t, pEdit, levelOf(p, pMember, pDashboards).GetDefaultLevel())
		assert.Equal(t, pHidden, levelOf(p, pAdmin, pConnectors).GetLevel())
		assert.Equal(t, access.RolePermissions{
			{Role: access.RoleMember, Area: access.AreaDashboards}: access.LevelView,
			{Role: access.RoleAdmin, Area: access.AreaConnectors}:  access.LevelHidden,
		}, store.roles["ws-1"], "a default is kept as none")
		require.NotEmpty(t, store.events)
		ev := store.events[len(store.events)-1]
		assert.Equal(t, audit.ActionRolePermissionsSet, ev.Action)
		assert.Equal(t, "ws-1", ev.WorkspaceID)

		// None resets them all.
		p, err = set(asOwner)
		require.NoError(t, err)
		assert.Equal(t, pEdit, levelOf(p, pMember, pDashboards).GetLevel())
		assert.Empty(t, store.roles["ws-1"])
	})

	t.Run("refuses a level above its default, a cell named twice, or one it doesn't know", func(t *testing.T) {
		for name, perms := range map[string][]*foundryv1.FoundryRolePermission{
			"wider than today": {cell(pMember, pConnectors, pEdit)},
			"twice":            {cell(pMember, pDashboards, pView), cell(pMember, pDashboards, pHidden)},
			"no role":          {cell(foundryv1.FoundryRole_FOUNDRY_ROLE_UNSPECIFIED, pDashboards, pView)},
			"no area":          {cell(pMember, foundryv1.FoundryArea_FOUNDRY_AREA_UNSPECIFIED, pView)},
			"no level":         {cell(pMember, pDashboards, foundryv1.FoundryAreaLevel_FOUNDRY_AREA_LEVEL_UNSPECIFIED)},
			"unknown level":    {cell(pMember, pDashboards, foundryv1.FoundryAreaLevel(9))},
		} {
			_, err := set(asOwner, perms...)
			assert.Equal(t, codes.InvalidArgument, status.Code(err), name)
		}
		_, err := client.GetFoundryRolePermissions(as(asOwner), &foundryv1.GetFoundryRolePermissionsRequest{})
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		_, err = client.SetFoundryRolePermissions(as(asOwner), &foundryv1.SetFoundryRolePermissionsRequest{})
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})

	t.Run("a role that can't be read can't set them, and reads them unchangeable", func(t *testing.T) {
		s.deps.People = failingPeople{}
		_, err := set(asOwner, cell(pMember, pDashboards, pView))
		assert.Equal(t, codes.Unavailable, status.Code(err))
		_, err = get(asOwner)
		assert.Equal(t, codes.Unavailable, status.Code(err))
	})
}

// A role at View in an area is offered none of its changes: handlers clear
// the flags they answer with areaEditable.
func TestAreaEditable(t *testing.T) {
	ctx := context.Background()
	assert.True(t, areaEditable(ctx, access.AreaDashboards), "a call checkRole didn't scope: an owner's, a key's, or of no levels")
	scoped := context.WithValue(ctx, roleScopeKey{}, roleScope{role: access.RoleMember,
		levels: access.RolePermissions{{Role: access.RoleMember, Area: access.AreaDashboards}: access.LevelView}})
	assert.False(t, areaEditable(scoped, access.AreaDashboards))
	assert.True(t, areaEditable(scoped, access.AreaAgents))
	assert.False(t, areaEditable(scoped, access.AreaConnectors), "a member's default there is View")

	a := &foundrymodel.FoundryAutomation{OwnerUserID: "u1", Status: foundrymodel.FoundryAutomationActive}
	mine := automationToProto(a, automationCaller{userID: "u1", site: true}, false)
	assert.True(t, mine.GetCanEdit() && mine.GetCanRun() && mine.GetCanDelete() && mine.GetCanPause())
	viewed := automationToProto(a, automationCaller{userID: "u1", site: true, view: true}, false)
	assert.False(t, viewed.GetCanEdit() || viewed.GetCanRun() || viewed.GetCanDelete() || viewed.GetCanPause() || viewed.GetCanResume() ||
		viewed.GetCanApprove())

	d := &foundrymodel.FoundryDashboard{CreatedByUserID: "u1"}
	assert.True(t, dashboardCaller{userID: "u1"}.mayEdit(d))
	assert.False(t, dashboardCaller{userID: "u1", view: true}.mayEdit(d))
	assert.False(t, dashboardCaller{userID: "u1", manager: true, view: true}.mayDelete(d))
}
