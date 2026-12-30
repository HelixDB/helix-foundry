package directory_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	"github.com/helixdb/helix-foundry/backend/store"
)

const issuer = "https://acme.okta.example"

// policy owns the install by ada@acme.com, and lets in acme.com alone.
var policy = directory.NewTeamPolicy([]string{" Ada@Acme.com "}, []string{"@acme.com"})

// teamDB is the directory, emptied: a team install has no seeded owner.
func teamDB(t *testing.T) *directory.Store {
	t.Helper()
	st := needDB(t)
	if _, err := testDB.Exec("DELETE FROM users"); err != nil {
		t.Fatal(err)
	}
	return st
}

func signIn(t *testing.T, st *directory.Store, subject, email, name string) directory.User {
	t.Helper()
	u, err := st.SignIn(context.Background(), directory.Identity{Issuer: issuer, Subject: subject, Email: email, Name: name}, policy)
	if err != nil {
		t.Fatalf("sign in %s: %v", email, err)
	}
	return u
}

func TestTeamPolicy(t *testing.T) {
	for email, want := range map[string]bool{
		"bob@acme.com": true, "BOB@ACME.COM": true, "ada@acme.com": true, "eve@evil.com": false, "": false, "bob@sub.acme.com": false,
	} {
		if got := policy.Allows(email); got != want {
			t.Errorf("Allows(%q) = %v, want %v", email, got, want)
		}
	}
	// An owner outside the allowed domains may always sign in.
	p := directory.NewTeamPolicy([]string{"boss@gmail.com"}, []string{"acme.com"})
	if !p.Allows("boss@gmail.com") || !p.IsOwner("Boss@Gmail.com") || p.Allows("x@gmail.com") {
		t.Fatal("an owner email isn't held to the domains")
	}
	if !directory.NewTeamPolicy(nil, nil).Allows("anyone@anywhere.io") {
		t.Fatal("no domains is anyone")
	}
}

// The first sign-in makes the user: an owner email an owner, anyone else a
// member; signing in again refreshes their email and name and keeps their
// role.
func TestSignIn(t *testing.T) {
	st := teamDB(t)
	ada := signIn(t, st, "sub-ada", "ADA@acme.com", "Ada Lovelace")
	if ada.Role != directory.RoleOwner || ada.Email != "ada@acme.com" || ada.DisplayName != "Ada Lovelace" || ada.Issuer != issuer {
		t.Fatalf("ada = %+v", ada)
	}
	bob := signIn(t, st, "sub-bob", "bob@acme.com", "")
	if bob.Role != directory.RoleMember || bob.DisplayName != "bob@acme.com" {
		t.Fatalf("bob = %+v", bob)
	}
	again := signIn(t, st, "sub-bob", "robert@acme.com", "Robert")
	if again.ID != bob.ID || again.Email != "robert@acme.com" || again.DisplayName != "Robert" || again.Role != directory.RoleMember {
		t.Fatalf("bob again = %+v", again)
	}
	// Outside the domains, without an email, or no email at all: refused.
	for _, who := range []directory.Identity{
		{Issuer: issuer, Subject: "eve", Email: "eve@evil.com"},
		{Issuer: issuer, Subject: "nobody", Email: ""},
		{Issuer: issuer, Subject: "two", Email: "a@acme.com, b@acme.com"},
	} {
		wantRefused(t, st, who, "")
	}
}

// wantRefused signs who in and wants a NotAllowedError saying says.
func wantRefused(t *testing.T, st *directory.Store, who directory.Identity, says string) {
	t.Helper()
	_, err := st.SignIn(context.Background(), who, policy)
	var refused *directory.NotAllowedError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), says) {
		t.Errorf("%+v: err = %v, want NotAllowedError saying %q", who, err, says)
	}
}

// Another account never takes a row over by its email: not a member's, not
// an owner's (an owner email binds to the first account that signs in with
// it), and an email change that runs into another row is refused, not a
// failure. Only a removed member's row passes on, through an invitation.
func TestSignInKeepsAccountsApart(t *testing.T) {
	st := teamDB(t)
	ctx := context.Background()
	ada := signIn(t, st, "sub-ada", "ada@acme.com", "Ada")
	bob := signIn(t, st, "sub-bob", "bob@acme.com", "Bob")

	wantRefused(t, st, directory.Identity{Issuer: issuer, Subject: "mallory", Email: "ada@acme.com"}, "another account")
	wantRefused(t, st, directory.Identity{Issuer: issuer, Subject: "mallory", Email: "bob@acme.com"}, "another account")
	wantRefused(t, st, directory.Identity{Issuer: "https://other.example", Subject: "sub-ada", Email: "ada@acme.com"}, "another account")
	if u, _ := st.User(ctx, ada.ID); u.Subject != "sub-ada" || u.Role != directory.RoleOwner {
		t.Fatalf("ada = %+v", u)
	}
	if u, _ := st.User(ctx, bob.ID); u.Subject != "sub-bob" {
		t.Fatalf("bob = %+v", u)
	}

	// Bob's identity provider gives him Ada's email: refused, and his row stays.
	wantRefused(t, st, directory.Identity{Issuer: issuer, Subject: "sub-bob", Email: "ada@acme.com"}, "another account in this Foundry")
	if u, _ := st.User(ctx, bob.ID); u.Email != "bob@acme.com" {
		t.Fatalf("bob = %+v", u)
	}

	// Removed, Bob's row passes to another account only through an invitation.
	if err := st.RemoveMember(ctx, ada.ID, bob.ID, policy); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, st, directory.Identity{Issuer: issuer, Subject: "sub-bob-2", Email: "bob@acme.com"}, "removed")
	if err := st.Invite(ctx, ada.ID, "bob@acme.com", directory.RoleMember, policy); err != nil {
		t.Fatal(err)
	}
	if back := signIn(t, st, "sub-bob-2", "bob@acme.com", "Bob"); back.ID != bob.ID || back.Subject != "sub-bob-2" || back.RemovedAt != nil {
		t.Fatalf("bob back = %+v", back)
	}
}

// An invitation gives its role at the first sign-in, and goes; inviting a
// member changes their role at once.
func TestInvitations(t *testing.T) {
	st := teamDB(t)
	ctx := context.Background()
	ada := signIn(t, st, "sub-ada", "ada@acme.com", "Ada")
	if err := st.Invite(ctx, ada.ID, "Carol@acme.com", directory.RoleAdmin, policy); err != nil {
		t.Fatal(err)
	}
	if err := st.Invite(ctx, ada.ID, "carol@acme.com", directory.RoleMember, policy); err != nil {
		t.Fatal(err)
	}
	invitations, err := st.ListInvitations(ctx)
	if err != nil || len(invitations) != 1 || invitations[0].Email != "carol@acme.com" || invitations[0].Role != directory.RoleMember {
		t.Fatalf("invitations = %+v, %v", invitations, err)
	}
	if err := st.Invite(ctx, ada.ID, "carol@acme.com", directory.RoleAdmin, policy); err != nil {
		t.Fatal(err)
	}
	carol := signIn(t, st, "sub-carol", "carol@acme.com", "Carol")
	if carol.Role != directory.RoleAdmin {
		t.Fatalf("carol = %+v", carol)
	}
	if invitations, _ := st.ListInvitations(ctx); len(invitations) != 0 {
		t.Fatalf("the invitation stayed: %+v", invitations)
	}
	// Inviting a member sets their role.
	if err := st.Invite(ctx, ada.ID, "carol@acme.com", directory.RoleMember, policy); err != nil {
		t.Fatal(err)
	}
	if u, _ := st.User(ctx, carol.ID); u.Role != directory.RoleMember {
		t.Fatalf("carol = %+v", u)
	}

	wantCode(t, st.Invite(ctx, ada.ID, "eve@evil.com", directory.RoleMember, policy), codes.FailedPrecondition, "outside")
	wantCode(t, st.Invite(ctx, ada.ID, "ada@acme.com", directory.RoleMember, policy), codes.FailedPrecondition, "owner set by the install")
	wantCode(t, st.Invite(ctx, ada.ID, "not an email", directory.RoleMember, policy), codes.InvalidArgument, "email")
	wantCode(t, st.Invite(ctx, ada.ID, "dan@acme.com", directory.Role("boss"), policy), codes.InvalidArgument, "role")
	// An admin may invite, but never an owner; a member may not invite.
	if _, err := st.SetRole(ctx, ada.ID, carol.ID, directory.RoleAdmin, policy); err != nil {
		t.Fatal(err)
	}
	if err := st.Invite(ctx, carol.ID, "dan@acme.com", directory.RoleAdmin, policy); err != nil {
		t.Fatal(err)
	}
	wantCode(t, st.Invite(ctx, carol.ID, "erin@acme.com", directory.RoleOwner, policy), codes.PermissionDenied, "only an owner")
	bob := signIn(t, st, "sub-bob", "bob@acme.com", "Bob")
	wantCode(t, st.Invite(ctx, bob.ID, "erin@acme.com", directory.RoleMember, policy), codes.PermissionDenied, "owners and admins")

	invitations, _ = st.ListInvitations(ctx)
	if len(invitations) != 1 {
		t.Fatalf("invitations = %+v", invitations)
	}
	wantCode(t, st.RevokeInvitation(ctx, bob.ID, invitations[0].ID), codes.PermissionDenied, "owners and admins")
	if err := st.RevokeInvitation(ctx, carol.ID, invitations[0].ID); err != nil {
		t.Fatal(err)
	}
	wantCode(t, st.RevokeInvitation(ctx, carol.ID, invitations[0].ID), codes.NotFound, "invitation")

	// Nobody invites themselves.
	wantCode(t, st.Invite(ctx, carol.ID, "carol@acme.com", directory.RoleMember, policy), codes.FailedPrecondition, "your own role")

	// An owner's invitation is an owner's to change or revoke: an admin
	// neither overwrites it nor revokes it.
	if err := st.Invite(ctx, ada.ID, "erin@acme.com", directory.RoleOwner, policy); err != nil {
		t.Fatal(err)
	}
	for _, role := range []directory.Role{directory.RoleAdmin, directory.RoleMember} {
		wantCode(t, st.Invite(ctx, carol.ID, "erin@acme.com", role, policy), codes.PermissionDenied, "owner's invitation")
	}
	invitations, _ = st.ListInvitations(ctx)
	if len(invitations) != 1 || invitations[0].Role != directory.RoleOwner {
		t.Fatalf("invitations = %+v", invitations)
	}
	wantCode(t, st.RevokeInvitation(ctx, carol.ID, invitations[0].ID), codes.PermissionDenied, "owner's invitation")
	if err := st.Invite(ctx, ada.ID, "erin@acme.com", directory.RoleAdmin, policy); err != nil {
		t.Fatal(err)
	}
	if err := st.RevokeInvitation(ctx, carol.ID, invitations[0].ID); err != nil {
		t.Fatalf("an admin revokes an admin's invitation: %v", err)
	}
}

func TestRolesAndRemoval(t *testing.T) {
	st := teamDB(t)
	ctx := context.Background()
	ada := signIn(t, st, "sub-ada", "ada@acme.com", "Ada")
	bob := signIn(t, st, "sub-bob", "bob@acme.com", "Bob")
	carol := signIn(t, st, "sub-carol", "carol@acme.com", "Carol")

	// Nobody changes their own role; Ada, an owner set by the install, stays
	// one whoever asks.
	_, err := st.SetRole(ctx, ada.ID, ada.ID, directory.RoleMember, policy)
	wantCode(t, err, codes.FailedPrecondition, "your own role")
	// Bob made an owner, then the last owner rule: two owners, so Bob may go
	// back to member.
	if _, err := st.SetRole(ctx, ada.ID, bob.ID, directory.RoleOwner, policy); err != nil {
		t.Fatal(err)
	}
	_, err = st.SetRole(ctx, bob.ID, ada.ID, directory.RoleMember, policy)
	wantCode(t, err, codes.FailedPrecondition, "owner set by the install")
	_, err = st.SetRole(ctx, bob.ID, bob.ID, directory.RoleAdmin, policy)
	wantCode(t, err, codes.FailedPrecondition, "your own role")
	if u, err := st.SetRole(ctx, ada.ID, bob.ID, directory.RoleAdmin, policy); err != nil || u.Role != directory.RoleAdmin {
		t.Fatalf("bob = %+v, %v", u, err)
	}
	// An admin changes no owner and makes none; a member changes nothing.
	_, err = st.SetRole(ctx, bob.ID, carol.ID, directory.RoleOwner, policy)
	wantCode(t, err, codes.PermissionDenied, "only an owner")
	if u, err := st.SetRole(ctx, bob.ID, carol.ID, directory.RoleAdmin, policy); err != nil || u.Role != directory.RoleAdmin {
		t.Fatalf("carol = %+v, %v", u, err)
	}
	_, err = st.SetRole(ctx, ada.ID, "nobody", directory.RoleAdmin, policy)
	wantCode(t, err, codes.NotFound, "member")

	members, err := st.ListMembers(ctx)
	if err != nil || len(members) != 3 || members[0].ID != ada.ID {
		t.Fatalf("members = %+v, %v", members, err)
	}

	// Removing: never yourself, never an owner set by the install, not by a
	// member; a removed member's sessions end, and they can't sign in again
	// until invited.
	wantCode(t, st.RemoveMember(ctx, bob.ID, bob.ID, policy), codes.FailedPrecondition, "yourself")
	wantCode(t, st.RemoveMember(ctx, bob.ID, ada.ID, policy), codes.FailedPrecondition, "owner set by the install")
	now := time.Now()
	if err := st.CreateSession(ctx, carol.ID, "carol-session", now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveMember(ctx, bob.ID, carol.ID, policy); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SessionUser(ctx, "carol-session", time.Hour, now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a removed member's session works: %v", err)
	}
	_, err = st.SignIn(ctx, directory.Identity{Issuer: issuer, Subject: "sub-carol", Email: "carol@acme.com"}, policy)
	var refused *directory.NotAllowedError
	if !errors.As(err, &refused) {
		t.Fatalf("removed carol signed in: %v", err)
	}
	if members, _ := st.ListMembers(ctx); len(members) != 2 {
		t.Fatalf("members = %+v", members)
	}
	if err := st.Invite(ctx, ada.ID, "carol@acme.com", directory.RoleMember, policy); err != nil {
		t.Fatal(err)
	}
	if back := signIn(t, st, "sub-carol", "carol@acme.com", "Carol"); back.ID != carol.ID || back.RemovedAt != nil || back.Role != directory.RoleMember {
		t.Fatalf("carol back = %+v", back)
	}
}

// The last owner stays one: nobody changes their own role, and only an
// owner changes an owner's.
func TestLastOwner(t *testing.T) {
	st := teamDB(t)
	ctx := context.Background()
	loose := directory.NewTeamPolicy(nil, nil)
	first, err := st.SignIn(ctx, directory.Identity{Issuer: issuer, Subject: "first", Email: "first@acme.com"}, loose)
	if err != nil {
		t.Fatal(err)
	}
	// With no owner emails nobody is an owner yet; make one through an
	// invitation, as an install's owner email would have.
	if _, err := testDB.Exec("UPDATE users SET role = 'owner' WHERE id = ?", first.ID); err != nil {
		t.Fatal(err)
	}
	_, err = st.SetRole(ctx, first.ID, first.ID, directory.RoleAdmin, loose)
	wantCode(t, err, codes.FailedPrecondition, "your own role")
	second, err := st.SignIn(ctx, directory.Identity{Issuer: issuer, Subject: "second", Email: "second@acme.com"}, loose)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testDB.Exec("UPDATE users SET role = 'admin' WHERE id = ?", second.ID); err != nil {
		t.Fatal(err)
	}
	_, err = st.SetRole(ctx, second.ID, first.ID, directory.RoleAdmin, loose)
	wantCode(t, err, codes.PermissionDenied, "only an owner")
}

func TestSessions(t *testing.T) {
	st := teamDB(t)
	ctx := context.Background()
	ada := signIn(t, st, "sub-ada", "ada@acme.com", "Ada")
	start := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	if err := st.CreateSession(ctx, ada.ID, "s1", start, start.Add(7*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	idle := 12 * time.Hour
	if u, err := st.SessionUser(ctx, "s1", idle, start.Add(11*time.Hour)); err != nil || u.ID != ada.ID || u.Role != directory.RoleOwner {
		t.Fatalf("session = %+v, %v", u, err)
	}
	// Used at 11h, so it lasts until 23h; at 24h it has been idle 13h.
	if _, err := st.SessionUser(ctx, "s1", idle, start.Add(22*time.Hour)); err != nil {
		t.Fatalf("a session used 11 hours ago ran out: %v", err)
	}
	if _, err := st.SessionUser(ctx, "s1", idle, start.Add(35*time.Hour)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("an idle session works: %v", err)
	}
	// However busy, a session ends at its expiry.
	if err := st.CreateSession(ctx, ada.ID, "s2", start, start.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SessionUser(ctx, "s2", idle, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SessionUser(ctx, "s2", idle, start.Add(2*time.Hour)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("an expired session works: %v", err)
	}
	if _, err := st.SessionUser(ctx, "nope", idle, start); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("an unknown session: %v", err)
	}
	// Sign-out ends one; the sweep deletes those that ran out.
	if err := st.CreateSession(ctx, ada.ID, "s3", start, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSession(ctx, "s3"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SessionUser(ctx, "s3", idle, start); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("a signed-out session works")
	}
	if err := st.CreateSession(ctx, ada.ID, "s4", start, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n, err := st.DeleteExpiredSessions(ctx, idle, start.Add(2*time.Hour), 1000); err != nil || n != 1 {
		t.Fatalf("swept %d, %v", n, err)
	}
}

// The member routes: a team install's, by the store's rules; a standalone
// install has one owner and refuses them.
func TestMemberRoutes(t *testing.T) {
	st := teamDB(t)
	svc := newService(st, "")
	svc.EnableTeam(policy, "Acme Corp")
	ctx := context.Background()
	seeded, err := svc.SeedWorkspace(ctx)
	if err != nil || seeded == nil || seeded.GetDisplayName() != "Acme Corp" || seeded.GetSlug() != "acme-corp" {
		t.Fatalf("seeded = %v, %v", seeded, err)
	}
	ws := seeded.GetId()
	ada := signIn(t, st, "sub-ada", "ada@acme.com", "Ada")
	bob := signIn(t, st, "sub-bob", "bob@acme.com", "Bob")
	as := func(u directory.User) context.Context {
		return ports.WithActor(ctx, ports.Actor{Source: ports.SourceUser, UserID: u.ID})
	}

	who, err := svc.Whoami(as(bob), &directoryv1.WhoamiRequest{})
	if err != nil || who.GetUser().GetEmail() != "bob@acme.com" || len(who.GetWorkspaces()) != 1 ||
		who.GetWorkspaces()[0].GetRole() != directoryv1.WorkspaceRole_WORKSPACE_ROLE_MEMBER || who.GetWorkspaces()[0].GetId() != bob.ID {
		t.Fatalf("whoami = %v, %v", who, err)
	}
	_, err = svc.CreateWorkspace(as(ada), &directoryv1.CreateWorkspaceRequest{Slug: "another", Region: directory.Region})
	wantCode(t, err, codes.FailedPrecondition, "one workspace")

	list, err := svc.ListWorkspaceMembers(as(bob), &directoryv1.ListWorkspaceMembersRequest{WorkspaceId: ws})
	if err != nil || len(list.GetMembers()) != 2 || list.GetMembers()[0].GetRole() != directoryv1.WorkspaceRole_WORKSPACE_ROLE_OWNER ||
		list.GetMembers()[0].GetWorkspaceId() != ws {
		t.Fatalf("members = %v, %v", list, err)
	}
	updated, err := svc.UpdateMemberRole(as(ada), &directoryv1.UpdateMemberRoleRequest{WorkspaceId: ws, UserId: bob.ID,
		Role: directoryv1.WorkspaceRole_WORKSPACE_ROLE_ADMIN})
	if err != nil || updated.GetMember().GetRole() != directoryv1.WorkspaceRole_WORKSPACE_ROLE_ADMIN || updated.GetMember().GetId() != bob.ID {
		t.Fatalf("update = %v, %v", updated, err)
	}
	_, err = svc.UpdateMemberRole(as(ada), &directoryv1.UpdateMemberRoleRequest{WorkspaceId: ws, UserId: bob.ID})
	wantCode(t, err, codes.InvalidArgument, "role")
	if _, err := svc.InviteWorkspaceMember(as(bob), &directoryv1.InviteWorkspaceMemberRequest{WorkspaceId: ws, Email: "carol@acme.com",
		Role: directoryv1.WorkspaceRole_WORKSPACE_ROLE_MEMBER}); err != nil {
		t.Fatal(err)
	}
	invitations, err := svc.ListWorkspaceInvitations(as(bob), &directoryv1.ListWorkspaceInvitationsRequest{WorkspaceId: ws})
	if err != nil || len(invitations.GetInvitations()) != 1 || invitations.GetInvitations()[0].GetEmail() != "carol@acme.com" {
		t.Fatalf("invitations = %v, %v", invitations, err)
	}
	if _, err := svc.RevokeWorkspaceInvitation(as(bob), &directoryv1.RevokeWorkspaceInvitationRequest{WorkspaceId: ws,
		InvitationId: invitations.GetInvitations()[0].GetId()}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RemoveWorkspaceMember(as(ada), &directoryv1.RemoveWorkspaceMemberRequest{WorkspaceId: ws, UserId: bob.ID}); err != nil {
		t.Fatal(err)
	}
	_, err = svc.RemoveWorkspaceMember(as(ada), &directoryv1.RemoveWorkspaceMemberRequest{WorkspaceId: ws, UserId: bob.ID})
	wantCode(t, err, codes.NotFound, "member")
	// A removed member is no one.
	_, err = svc.Whoami(as(bob), &directoryv1.WhoamiRequest{})
	wantCode(t, err, codes.Unauthenticated, "no longer exists")

	// A standalone install refuses them all.
	standalone := needDB(t)
	local := newService(standalone, "")
	owner := asOwner(t, standalone)
	_, err = local.ListWorkspaceMembers(owner, &directoryv1.ListWorkspaceMembersRequest{WorkspaceId: ws})
	wantCode(t, err, codes.FailedPrecondition, "one owner")
	_, err = local.InviteWorkspaceMember(owner, &directoryv1.InviteWorkspaceMemberRequest{WorkspaceId: ws, Email: "x@acme.com"})
	wantCode(t, err, codes.FailedPrecondition, "one owner")
}
