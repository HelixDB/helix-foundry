package directory_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// auditRow is a row of foundry_audit_events, as the tests compare it.
type auditRow struct {
	Workspace, Action, ActorKind, ActorID, Source, ResourceType, ResourceID, ResourceName string
}

// auditRows are the audit log's rows, in no order: ids minted within one
// millisecond don't order by when.
func auditRows(t *testing.T) []auditRow {
	t.Helper()
	rows, err := testDB.Query(`SELECT workspace_id, action, actor_kind, actor_id, source, resource_type, resource_id, COALESCE(resource_name, '')
FROM foundry_audit_events`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		require.NoError(t, rows.Scan(&r.Workspace, &r.Action, &r.ActorKind, &r.ActorID, &r.Source, &r.ResourceType, &r.ResourceID, &r.ResourceName))
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

// pending is a context carrying a call's pending event, by user u through
// the app, of action on a resource of type rt (resourceID, "" for one the
// store fills), in workspace, with fill the store's fields.
func pending(workspace, u string, action audit.Action, rt audit.ResourceType, resourceID string, fill audit.Fill) (context.Context, *audit.Pending) {
	p := audit.NewPending(audit.Event{WorkspaceID: workspace, Action: action, Actor: audit.User{ID: u, Source: audit.UserApp},
		Resource: audit.Resource{Type: rt, ID: resourceID}}, fill)
	return audit.WithPending(context.Background(), p), p
}

// userRow is the row a staged event of u through the app writes.
func userRow(workspace, u string, action audit.Action, rt audit.ResourceType, resourceID, name string) auditRow {
	return auditRow{Workspace: workspace, Action: action.Key(), ActorKind: audit.ActorKindUser.Key(), ActorID: u, Source: audit.SourceApp.Key(),
		ResourceType: rt.Key(), ResourceID: resourceID, ResourceName: name}
}

// An agent key's create and revoke stage their event in their transaction,
// with what only the store knows: the new key's id, the revoked key's name.
// A revoke that finds no key stages none, and a stage that fails undoes the
// revoke.
func TestServiceCredentialsStageTheirAuditEvent(t *testing.T) {
	st := needDB(t)
	ws := createWorkspace(t, context.Background(), newService(st, ""), "audited-keys").GetId()
	owner, err := st.Owner(context.Background())
	require.NoError(t, err)

	ctx, p := pending(ws, owner.ID, audit.ActionAgentKeyCreated, audit.ResourceTypeAgentKey, "", audit.FillID)
	key, _, err := st.CreateServiceCredential(ctx, ws, "Zapier", owner.ID, nil)
	require.NoError(t, err)
	assert.True(t, p.Staged())
	assert.Equal(t, key.ID, p.Event().Resource.ID)

	ctx, p = pending(ws, owner.ID, audit.ActionAgentKeyRevoked, audit.ResourceTypeAgentKey, key.ID, audit.FillName)
	_, err = st.RevokeServiceCredential(ctx, ws, key.ID)
	require.NoError(t, err)
	assert.True(t, p.Staged())

	ctx, p = pending(ws, owner.ID, audit.ActionAgentKeyRevoked, audit.ResourceTypeAgentKey, "nope", audit.FillName)
	_, err = st.RevokeServiceCredential(ctx, ws, "nope")
	assert.ErrorIs(t, err, store.ErrNotFound)
	assert.False(t, p.Staged(), "no key, no event")

	// A stage the store can't fill (an id a revoke doesn't know) fails, and
	// the revoke rolls back with it.
	other, _, err := st.CreateServiceCredential(context.Background(), ws, "Other", owner.ID, nil)
	require.NoError(t, err)
	ctx, _ = pending(ws, owner.ID, audit.ActionAgentKeyRevoked, audit.ResourceTypeAgentKey, "", audit.FillID)
	_, err = st.RevokeServiceCredential(ctx, ws, other.ID)
	require.Error(t, err)
	keys, err := st.ListServiceCredentials(context.Background(), ws)
	require.NoError(t, err)
	for _, k := range keys {
		if k.ID == other.ID {
			assert.Nil(t, k.RevokedAt, "the failed stage undid the revoke")
		}
	}

	assert.ElementsMatch(t, []auditRow{
		userRow(ws, owner.ID, audit.ActionAgentKeyCreated, audit.ResourceTypeAgentKey, key.ID, ""),
		userRow(ws, owner.ID, audit.ActionAgentKeyRevoked, audit.ResourceTypeAgentKey, key.ID, "Zapier"),
	}, auditRows(t))
}

// A pairing code and a revoke stage their event; a revoke names the helper.
// A helper's pairing, which no call of a workspace makes, is a system event
// in each live workspace. Without a call's event, a change writes none of
// its own.
func TestAgentHostsAreAudited(t *testing.T) {
	st := needHosts(t)
	svc := newService(st, "")
	ws := createWorkspace(t, context.Background(), svc, "audited-hosts").GetId()
	second := createWorkspace(t, context.Background(), svc, "audited-hosts-2").GetId()
	gone := createWorkspace(t, context.Background(), svc, "audited-hosts-gone").GetId()
	_, err := testDB.Exec(`UPDATE workspaces SET status = ? WHERE id = ?`, directory.StatusDeleted, gone)
	require.NoError(t, err)
	owner, err := st.Owner(context.Background())
	require.NoError(t, err)

	ctx, p := pending(ws, owner.ID, audit.ActionAgentHostPairingCreated, audit.ResourceTypeWorkspace, ws, 0)
	code, _, err := st.CreateAgentPairing(ctx)
	require.NoError(t, err)
	assert.True(t, p.Staged())
	_, _, err = st.CreateAgentPairing(context.Background())
	require.NoError(t, err, "a code made outside a call records nothing")

	host, _, err := st.PairAgentHost(context.Background(), code, agent.Host{Name: " Ada's Mac ", Version: "0.1.0", Platform: "darwin-arm64", Runtimes: claude})
	require.NoError(t, err)
	_, _, err = st.PairAgentHost(context.Background(), code, agent.Host{Name: "Again", Runtimes: claude})
	require.ErrorIs(t, err, store.ErrNotFound, "a refused pairing records nothing")

	ctx, p = pending(ws, owner.ID, audit.ActionAgentHostRevoked, audit.ResourceTypeAgentHost, host.ID, audit.FillName)
	_, err = st.RevokeAgentHost(ctx, host.ID)
	require.NoError(t, err)
	assert.True(t, p.Staged())
	unknown := id.New()
	ctx, p = pending(ws, owner.ID, audit.ActionAgentHostRevoked, audit.ResourceTypeAgentHost, unknown, audit.FillName)
	_, err = st.RevokeAgentHost(ctx, unknown)
	assert.ErrorIs(t, err, store.ErrNotFound)
	assert.False(t, p.Staged())

	paired := func(workspace string) auditRow {
		return auditRow{Workspace: workspace, Action: audit.ActionAgentHostPaired.Key(), ActorKind: audit.ActorKindSystem.Key(),
			ActorID: audit.WorkerAgentHosts.Key(), Source: audit.SourceWorker.Key(), ResourceType: audit.ResourceTypeAgentHost.Key(),
			ResourceID: host.ID, ResourceName: "Ada's Mac"}
	}
	assert.ElementsMatch(t, []auditRow{
		userRow(ws, owner.ID, audit.ActionAgentHostPairingCreated, audit.ResourceTypeWorkspace, ws, ""),
		paired(ws), paired(second), // every live workspace, never a deleted one
		userRow(ws, owner.ID, audit.ActionAgentHostRevoked, audit.ResourceTypeAgentHost, host.ID, "Ada's Mac"),
	}, auditRows(t))
}

// The relay's link, its approvals and its unlink each stage their event in
// their transaction; a change refused while unlinked stages none.
func TestRelayChangesStageTheirAuditEvent(t *testing.T) {
	st := needRelayDB(t)
	ws := createWorkspace(t, context.Background(), newService(st, ""), "audited-relay").GetId()
	owner, err := st.Owner(context.Background())
	require.NoError(t, err)
	call := func(action audit.Action) (context.Context, *audit.Pending) {
		return pending(ws, owner.ID, action, audit.ResourceTypeRelay, ws, 0)
	}

	ctx, p := call(audit.ActionRelayUpdated)
	assert.ErrorIs(t, st.SetRelaySlackApprovals(ctx, false), store.ErrNotFound)
	assert.False(t, p.Staged(), "unlinked")

	ctx, p = call(audit.ActionRelayLinkStarted)
	_, err = st.StartRelayLink(ctx, relayHash("state"), []byte("sealed"), "k1")
	require.NoError(t, err)
	assert.True(t, p.Staged())

	ctx, p = call(audit.ActionRelayLinked)
	require.NoError(t, st.LinkRelay(ctx, relayLink(id.New())))
	assert.True(t, p.Staged())

	for _, on := range []bool{false, false, true} { // the same value again is still the owner's change
		ctx, p = call(audit.ActionRelayUpdated)
		require.NoError(t, st.SetRelaySlackApprovals(ctx, on))
		assert.True(t, p.Staged())
	}
	link, err := st.RelayLink(context.Background())
	require.NoError(t, err)
	assert.True(t, link.SlackApprovals)

	ctx, p = call(audit.ActionRelayUnlinked)
	_, err = st.UnlinkRelay(ctx)
	require.NoError(t, err)
	assert.True(t, p.Staged())
	ctx, p = call(audit.ActionRelayUnlinked)
	_, err = st.UnlinkRelay(ctx)
	assert.ErrorIs(t, err, store.ErrNotFound)
	assert.False(t, p.Staged())

	var actions []string
	for _, r := range auditRows(t) {
		actions = append(actions, r.Action)
	}
	assert.ElementsMatch(t, []string{audit.ActionRelayLinkStarted.Key(), audit.ActionRelayLinked.Key(), audit.ActionRelayUpdated.Key(),
		audit.ActionRelayUpdated.Key(), audit.ActionRelayUpdated.Key(), audit.ActionRelayUnlinked.Key()}, actions)
}

// A team's invitations, roles and removals stage their event in their
// transaction: an invitation by its id (kept when inviting again) or, for
// a member, theirs, and by the email invited; a revoked invitation by its
// email. Nothing is staged for a change refused, or a role already held.
func TestTeamChangesStageTheirAuditEvent(t *testing.T) {
	st := teamDB(t)
	ctx := context.Background()
	ws := id.New()
	ada := signIn(t, st, "sub-ada", "ada@acme.com", "Ada")
	bob := signIn(t, st, "sub-bob", "bob@acme.com", "Bob")
	invite := func() (context.Context, *audit.Pending) {
		return pending(ws, ada.ID, audit.ActionMemberInvited, audit.ResourceTypeInvitation, "", audit.FillID|audit.FillName)
	}

	var invitation string
	for _, role := range []directory.Role{directory.RoleAdmin, directory.RoleMember, directory.RoleMember} {
		c, p := invite()
		require.NoError(t, st.Invite(c, ada.ID, "Carol@acme.com", role, policy))
		require.True(t, p.Staged(), role)
		invitations, err := st.ListInvitations(ctx)
		require.NoError(t, err)
		require.Len(t, invitations, 1)
		invitation = invitations[0].ID
		assert.Equal(t, invitation, p.Event().Resource.ID, "inviting again is the same invitation")
		assert.Equal(t, "carol@acme.com", p.Event().Resource.Name)
	}
	c, p := invite()
	require.NoError(t, st.Invite(c, ada.ID, "bob@acme.com", directory.RoleAdmin, policy))
	assert.Equal(t, bob.ID, p.Event().Resource.ID, "a member's invitation is theirs")
	c, p = invite()
	require.Error(t, st.Invite(c, ada.ID, "ada@acme.com", directory.RoleOwner, policy))
	assert.False(t, p.Staged(), "a refused invitation")

	c, p = pending(ws, ada.ID, audit.ActionInvitationRevoked, audit.ResourceTypeInvitation, invitation, audit.FillName)
	require.NoError(t, st.RevokeInvitation(c, ada.ID, invitation))
	assert.True(t, p.Staged())
	c, p = pending(ws, ada.ID, audit.ActionInvitationRevoked, audit.ResourceTypeInvitation, invitation, audit.FillName)
	assert.Equal(t, codes.NotFound, status.Code(st.RevokeInvitation(c, ada.ID, invitation)))
	assert.False(t, p.Staged())

	role := func() (context.Context, *audit.Pending) {
		return pending(ws, ada.ID, audit.ActionMemberRoleChanged, audit.ResourceTypeMember, bob.ID, 0)
	}
	c, p = role()
	_, err := st.SetRole(c, ada.ID, bob.ID, directory.RoleMember, policy)
	require.NoError(t, err)
	assert.True(t, p.Staged())
	c, p = role()
	_, err = st.SetRole(c, ada.ID, bob.ID, directory.RoleMember, policy)
	require.NoError(t, err)
	assert.False(t, p.Staged(), "the role bob holds already changes nothing")

	c, p = pending(ws, ada.ID, audit.ActionMemberRemoved, audit.ResourceTypeMember, ada.ID, 0)
	require.Error(t, st.RemoveMember(c, ada.ID, ada.ID, policy))
	assert.False(t, p.Staged(), "nobody removes themselves")
	c, p = pending(ws, ada.ID, audit.ActionMemberRemoved, audit.ResourceTypeMember, bob.ID, 0)
	require.NoError(t, st.RemoveMember(c, ada.ID, bob.ID, policy))
	assert.True(t, p.Staged())

	user := func(action audit.Action, rt audit.ResourceType, resourceID, name string) auditRow {
		return userRow(ws, ada.ID, action, rt, resourceID, name)
	}
	assert.ElementsMatch(t, []auditRow{
		user(audit.ActionMemberInvited, audit.ResourceTypeInvitation, invitation, "carol@acme.com"),
		user(audit.ActionMemberInvited, audit.ResourceTypeInvitation, invitation, "carol@acme.com"),
		user(audit.ActionMemberInvited, audit.ResourceTypeInvitation, invitation, "carol@acme.com"),
		user(audit.ActionMemberInvited, audit.ResourceTypeInvitation, bob.ID, "bob@acme.com"),
		user(audit.ActionInvitationRevoked, audit.ResourceTypeInvitation, invitation, "carol@acme.com"),
		user(audit.ActionMemberRoleChanged, audit.ResourceTypeMember, bob.ID, ""),
		user(audit.ActionMemberRemoved, audit.ResourceTypeMember, bob.ID, ""),
	}, auditRows(t))
}
