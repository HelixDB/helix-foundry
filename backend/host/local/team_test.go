package local

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/integration"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	"github.com/helixdb/helix-foundry/backend/store"
)

const internalToken = "internal-token-0123456789abcdefghijk"

// fakeSessions are sessions by their token's hash.
type fakeSessions struct {
	dir      *fakeDirectory
	sessions map[string]string
}

func (f fakeSessions) SessionUser(_ context.Context, hash string, _ time.Duration, _ time.Time) (directory.User, error) {
	id, ok := f.sessions[hash]
	if !ok {
		return directory.User{}, store.ErrNotFound
	}
	return get(f.dir.users, id, f.dir.err)
}

// teamDirectory is testDirectory with an owner, an admin, a member and a
// removed member who signed in with the identity provider, and no owner of
// a standalone install.
func teamDirectory() *fakeDirectory {
	dir := testDirectory()
	dir.owner = nil
	gone := time.Now()
	for _, u := range []directory.User{
		{ID: "ada", Email: "ada@acme.com", Role: directory.RoleOwner, Issuer: "https://idp", Subject: "1"},
		{ID: "ann", Email: "ann@acme.com", Role: directory.RoleAdmin, Issuer: "https://idp", Subject: "2"},
		{ID: "bob", Email: "bob@acme.com", Role: directory.RoleMember, Issuer: "https://idp", Subject: "3"},
		{ID: "cat", Email: "cat@acme.com", Role: directory.RoleMember, Issuer: "https://idp", Subject: "4", RemovedAt: &gone},
	} {
		dir.users[u.ID] = u
	}
	return dir
}

// newTeamAuth is a team install's front end over dir, with a session for each
// of its people, "hxs_<id>".
func newTeamAuth(t *testing.T, dir *fakeDirectory) *Authenticator {
	t.Helper()
	a := newAuth(t, dir)
	sessions := fakeSessions{dir: dir, sessions: map[string]string{}}
	for id := range dir.users {
		sessions.sessions[HashSession(SessionPrefix+id)] = id
	}
	if err := a.EnableTeam(TeamAuth{Sessions: sessions, Idle: time.Hour, Internal: internalToken}); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestEnableTeamRefusesAShortInternalToken(t *testing.T) {
	a := newAuth(t, testDirectory())
	if err := a.EnableTeam(TeamAuth{Sessions: fakeSessions{}, Idle: time.Hour, Internal: "short"}); err == nil {
		t.Fatal("accepted a short internal token")
	}
	if err := a.EnableTeam(TeamAuth{Internal: internalToken, Idle: time.Hour}); err == nil {
		t.Fatal("accepted no sessions")
	}
}

// On a team install a session is its person, with their role's scopes; the
// site token is no one; an unknown or removed member's session is refused.
func TestTeamSessions(t *testing.T) {
	a := newTeamAuth(t, teamDirectory())
	method := foundry("ListConnectors")

	actor, err := call(a, bearer("Bearer "+SessionPrefix+"bob"), method, request{workspace: "ws"})
	if err != nil || actor.UserID != "bob" || actor.Source != ports.SourceUser || actor.WorkspaceID != "ws" {
		t.Fatalf("bob = %+v, %v", actor, err)
	}
	if read, write := actor.Scope("ws"); !read.All() || write.All() || len(write.Projects()) != 0 {
		t.Fatalf("a member's scopes = %v %v", read, write)
	}
	actor, err = call(a, bearer("Bearer "+SessionPrefix+"ann"), method, request{workspace: "ws"})
	if read, write := actor.Scope("ws"); err != nil || !read.All() || !write.All() {
		t.Fatalf("an admin's scopes = %v %v, %v", read, write, err)
	}

	for name, value := range map[string]string{
		"the site token":   "Bearer " + token,
		"an unknown one":   "Bearer " + SessionPrefix + "nobody",
		"the internal one": "Bearer " + internalToken,
	} {
		_, err := call(a, bearer(value), method, request{workspace: "ws"})
		if status.Code(err) != codes.Unauthenticated {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// A removed member's session is refused: the store finds none, and the
	// gate checks the row it is handed too.
	if _, err := call(a, bearer("Bearer "+SessionPrefix+"cat"), method, request{workspace: "ws"}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("a removed member's session: %v", err)
	}
}

// Each call is checked against what the caller's role may do: hosted's
// permissions, a member reading, an admin managing connectors but not the
// model provider, an owner everything.
func TestTeamPermissions(t *testing.T) {
	a := newTeamAuth(t, teamDirectory())
	for _, c := range []struct {
		who, method string
		req         any
		allowed     bool
	}{
		{"bob", foundry("ListConnectors"), request{workspace: "ws"}, true},
		{"bob", foundry("CreateConnector"), request{workspace: "ws"}, false},
		{"bob", foundry("AskFoundryQuestion"), request{workspace: "ws", ontology: "o"}, true},
		{"bob", foundry("CreateFoundryLoad"), request{workspace: "ws", ontology: "o"}, false},
		{"bob", foundry("UpdateFoundryAI"), request{workspace: "ws"}, false},
		{"ann", foundry("CreateConnector"), request{workspace: "ws"}, true},
		{"ann", foundry("CreateFoundryLoad"), request{workspace: "ws", ontology: "o"}, true},
		{"bob", foundry("UpdateFoundryOntology"), request{workspace: "ws", ontology: "o"}, false},
		{"ann", foundry("UpdateFoundryOntology"), request{workspace: "ws", ontology: "o"}, true},
		{"bob", foundry("ReloadFoundryLoad"), request{workspace: "ws", ontology: "o"}, false},
		{"ann", foundry("ReloadFoundryLoad"), request{workspace: "ws", ontology: "o"}, true},
		{"ann", foundry("UpdateFoundryAI"), request{workspace: "ws"}, false},
		{"ada", foundry("UpdateFoundryAI"), request{workspace: "ws"}, true},
		{"bob", directoryv1.DirectoryService_ListWorkspaceMembers_FullMethodName, request{workspace: "ws"}, true},
		{"bob", directoryv1.DirectoryService_InviteWorkspaceMember_FullMethodName, request{workspace: "ws"}, false},
		{"ann", directoryv1.DirectoryService_UpdateMemberRole_FullMethodName, request{workspace: "ws"}, true},
		{"bob", directoryv1.DirectoryService_Whoami_FullMethodName, nil, true},
	} {
		_, err := call(a, bearer("Bearer "+SessionPrefix+c.who), c.method, c.req)
		if c.allowed && err != nil {
			t.Errorf("%s %s: %v", c.who, c.method, err)
		}
		if !c.allowed && (status.Code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "role")) {
			t.Errorf("%s %s: err = %v, want PermissionDenied", c.who, c.method, err)
		}
	}
	// What a team install serves no one: Helix's Slack relay, the helpers,
	// agent keys (an owner's included).
	for _, method := range []string{foundry("GetFoundryRelay"), foundry("CreateFoundryAgentHostPairing"), foundry("StartFoundrySlackInstall"),
		directoryv1.DirectoryService_CreateServiceCredential_FullMethodName, directoryv1.DirectoryService_ListServiceCredentials_FullMethodName} {
		_, err := call(a, bearer("Bearer "+SessionPrefix+"ada"), method, request{workspace: "ws"})
		if status.Code(err) != codes.FailedPrecondition || reason(err) != UnsupportedReason+"@foundry.helix-db.com" {
			t.Errorf("%s: err = %v", method, err)
		}
	}
	// A standalone install's owner is checked against no role, and reloads a subgraph as it loads.
	for _, method := range []string{foundry("UpdateFoundryAI"), foundry("ReloadFoundryLoad")} {
		if _, err := call(newAuth(t, testDirectory()), bearer("Bearer "+token), method, request{workspace: "ws", ontology: "o"}); err != nil {
			t.Fatalf("standalone owner, %s: %v", method, err)
		}
	}
}

// The internal token acts for the member it names, and nothing else does.
func TestTeamActAs(t *testing.T) {
	a := newTeamAuth(t, teamDirectory())
	actAs := func(bearerValue string, ids ...string) context.Context {
		md := metadata.Pairs("authorization", bearerValue)
		for _, id := range ids {
			md.Append(ActAsHeader, id)
		}
		return metadata.NewIncomingContext(context.Background(), md)
	}
	actor, err := call(a, actAs("Bearer "+internalToken, "bob"), foundry("ListConnectors"), request{workspace: "ws"})
	if err != nil || actor.UserID != "bob" {
		t.Fatalf("act as bob = %+v, %v", actor, err)
	}
	// As bob, bob's role: no connector made.
	if _, err := call(a, actAs("Bearer "+internalToken, "bob"), foundry("CreateConnector"), request{workspace: "ws"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("act as bob, create: %v", err)
	}
	for name, ctx := range map[string]context.Context{
		"a removed member": actAs("Bearer "+internalToken, "cat"),
		"nobody":           actAs("Bearer "+internalToken, "nobody"),
		"two people":       actAs("Bearer "+internalToken, "bob", "ada"),
		"the site token":   actAs("Bearer "+token, "ada"),
		"a session":        actAs("Bearer "+SessionPrefix+"bob", "ada"),
	} {
		actor, err := call(a, ctx, foundry("ListConnectors"), request{workspace: "ws"})
		if name == "a session" {
			if err != nil || actor.UserID != "bob" {
				t.Errorf("%s: acted for %q, %v", name, actor.UserID, err)
			}
			continue
		}
		if status.Code(err) != codes.Unauthenticated {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// Every method the install serves has what a team member needs of it.
func TestPermissions(t *testing.T) {
	for method := range methods {
		if _, ok := permissions[method]; !ok {
			t.Errorf("%s has no permission entry: a team install lets only owners call it", method)
		}
	}
	for method := range permissions {
		if _, ok := methods[method]; !ok {
			t.Errorf("%s has a permission entry but the install doesn't serve it", method)
		}
	}
	for method := range teamRefused {
		if _, ok := methods[method]; !ok {
			t.Errorf("%s is refused on a team install but not served at all", method)
		}
	}
	// An unlisted method is the owner's alone.
	if mayAll(directory.RoleAdmin, nil, false) || !mayAll(directory.RoleOwner, nil, false) {
		t.Fatal("an unlisted method isn't the owner's alone")
	}
}

func TestTeamPeople(t *testing.T) {
	ctx := context.Background()
	people := People{Directory: teamDirectory(), Team: true}
	for id, want := range map[string]ports.Role{"ada": ports.RoleOwner, "ann": ports.RoleAdmin, "bob": ports.RoleMember, "cat": ports.RoleNone, "nobody": ports.RoleNone} {
		m, err := people.Member(ctx, "ws", id)
		if err != nil || m.Role != want {
			t.Errorf("%s = %+v, %v; want %v", id, m, err, want)
		}
		if want != ports.RoleNone && (!m.RawAccess || m.Email != id+"@acme.com") {
			t.Errorf("%s = %+v", id, m)
		}
	}
	if m, _ := people.Member(ctx, "gone", "ada"); m.Role != ports.RoleNone {
		t.Fatal("a member of a deleted workspace")
	}
	if !people.MayManageAI(ctx, "ws", "ada") || people.MayManageAI(ctx, "ws", "ann") || people.MayManageAI(ctx, "ws", "bob") {
		t.Fatal("only owners manage the model provider")
	}
}

// Founder acts for the member whose turn it is, as their role lets them,
// through the internal token; nobody else.
func TestTeamAgentSession(t *testing.T) {
	dir := teamDirectory()
	a := newTeamAuth(t, dir)
	sessions := &AgentSessions{auth: a, service: &integration.Service{}}
	ctx := context.Background()
	s, err := sessions.Session(ctx, ports.Actor{Source: ports.SourceUser, UserID: "bob", WorkspaceID: "ws"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	md, _ := metadata.FromOutgoingContext(s.Ctx)
	if got := md.Get("authorization"); len(got) != 1 || got[0] != "Bearer "+internalToken {
		t.Fatalf("authorization = %v", got)
	}
	if got := md.Get(ActAsHeader); len(got) != 1 || got[0] != "bob" {
		t.Fatalf("act as = %v", got)
	}
	if actor, _ := ports.ActorFrom(s.Ctx); actor.UserID != "bob" || actor.WorkspaceID != "ws" {
		t.Fatalf("actor = %+v", actor)
	}
	id := s.Identity
	if !id.HasPermission(integration.PermissionWorkspaceRead) || id.HasPermission(integration.PermissionWorkspaceConnectorsManage) ||
		!id.Allows("ws", "p", integration.QueryRead) || id.Allows("ws", "p", integration.QueryWrite) || id.Allows("other", "p", integration.QueryRead) {
		t.Fatal("bob's tools aren't a member's")
	}
	// His tools are checked as his calls are.
	if err := id.Authorize(s.Ctx, request{workspace: "ws"}, integration.QueryRead, "CreateConnector"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("bob's tool made a connector: %v", err)
	}
	if err := id.Authorize(s.Ctx, request{workspace: "ws"}, integration.QueryRead, "ListConnectors"); err != nil {
		t.Fatalf("bob's tool can't list connectors: %v", err)
	}

	for name, actor := range map[string]ports.Actor{
		"a removed member": {Source: ports.SourceUser, UserID: "cat", WorkspaceID: "ws"},
		"nobody":           {Source: ports.SourceUser, UserID: "nobody", WorkspaceID: "ws"},
		"a key":            {Source: ports.SourceGrantee, ServiceCredentialID: "k", WorkspaceID: "ws"},
	} {
		if _, err := sessions.Session(ctx, actor, nil); status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := sessions.Session(ctx, ports.Actor{Source: ports.SourceUser, UserID: "ada", WorkspaceID: "gone"}, nil); status.Code(err) != codes.NotFound {
		t.Fatalf("a deleted workspace: %v", err)
	}
}
