package local

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/integration"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/server/api"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// auditInstall is an install's front end as cmd/foundry serves it: its
// gate, FoundryService and the audited directory on one gRPC server, on a
// fresh database with one workspace. A standalone install's calls are the
// owner's, with the site token; a team install's are the owner's session's
// (bearer), ada@acme.com's.
type auditInstall struct {
	dir       *directory.Store
	st        store.Store
	auth      *Authenticator
	conn      *grpc.ClientConn
	cfg       config.Config
	workspace string
	owner     string
	bearer    string

	mu sync.Mutex
	// vias are the vias the gate gave each call, by method.
	vias map[string][]ports.Via
}

func newAuditInstall(t *testing.T, team bool) *auditInstall {
	t.Helper()
	db := freshDB(t)
	ctx := context.Background()
	require.NoError(t, Migrate(ctx, db))
	in := &auditInstall{dir: directory.NewStore(db), vias: map[string][]ports.Via{}, workspace: id.New(), bearer: token}
	require.NoError(t, in.dir.CreateWorkspace(ctx, directory.Workspace{ID: in.workspace, Slug: "audited", DisplayName: "Audited", Region: directory.Region}))
	in.st = store.NewMySQL(db, Workspaces{})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var err error
	in.auth, err = NewAuthenticator(token, in.dir, in.st, logger)
	require.NoError(t, err)
	directorySvc := directory.NewService(in.dir, "http://helix", http.DefaultClient)
	if team {
		ada, err := in.dir.SignIn(ctx, directory.Identity{Issuer: "https://idp", Subject: "ada", Email: "ada@acme.com"}, auditPolicy)
		require.NoError(t, err)
		in.owner, in.bearer = ada.ID, SessionPrefix+id.New()
		require.NoError(t, in.dir.CreateSession(ctx, ada.ID, HashSession(in.bearer), time.Now(), time.Now().Add(time.Hour)))
		require.NoError(t, in.auth.EnableTeam(TeamAuth{Sessions: in.dir, Idle: time.Hour, Internal: internalToken}))
		directorySvc.EnableTeam(auditPolicy, "Acme")
	} else {
		require.NoError(t, in.dir.SeedOwner(ctx))
		owner, err := in.dir.Owner(ctx)
		require.NoError(t, err)
		in.owner = owner.ID
	}
	in.cfg = config.Defaults()
	in.cfg.Host.Local = true
	in.cfg.Foundry.Agent.Enabled = true
	svc, err := api.New(api.Deps{Cfg: &in.cfg, DB: in.st, Logger: logger, People: People{Directory: in.dir, Team: team},
		Databases: Databases{Directory: in.dir}, AgentHosts: in.dir})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, svc.Close()) })
	server := grpc.NewServer(grpc.ChainUnaryInterceptor(in.auth.Unary(),
		func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			a, _ := ports.ActorFrom(ctx)
			in.mu.Lock()
			in.vias[info.FullMethod] = append(in.vias[info.FullMethod], a.Via)
			in.mu.Unlock()
			return handler(ctx, req)
		}))
	svc.Register(server)
	server.RegisterService(svc.Audited(&directoryv1.DirectoryService_ServiceDesc), directorySvc)
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	in.conn, err = grpc.NewClient("passthrough:///audited", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, in.conn.Close()) })
	return in
}

// auditPolicy owns a team install by ada@acme.com, and lets in acme.com.
var auditPolicy = directory.NewTeamPolicy([]string{"ada@acme.com"}, []string{"@acme.com"})

// as is a call's context with in's bearer.
func (in *auditInstall) as() context.Context {
	return metadata.NewOutgoingContext(context.Background(), metadata.Pairs("authorization", "Bearer "+in.bearer))
}

// events are workspace's audit events, newest first.
func (in *auditInstall) events(t *testing.T, workspace string) []audit.Event {
	t.Helper()
	page, err := in.st.ListFoundryAuditEvents(context.Background(), audit.Query{WorkspaceID: workspace, Limit: audit.MaxLimit, Window: audit.DefaultWindow})
	require.NoError(t, err)
	return page.Events
}

// recorded is what a test compares of an event.
type recorded struct {
	Action   audit.Action
	Actor    audit.Actor
	Resource audit.Resource
}

func recordedOf(events []audit.Event) []recorded {
	out := make([]recorded, 0, len(events))
	for _, ev := range events {
		out = append(out, recorded{ev.Action, ev.Actor, ev.Resource})
	}
	return out
}

// The directory's calls, and FoundryService's on the directory's tables, are
// in the workspace's audit log, each once, by who made them and how they
// came: the site, Founder, an automation's run (recorded as its user's own
// until the run verifies), or the install's MCP. A helper's pairing is the
// install's own, in every live workspace. A refused call records nothing.
func TestTheInstallsChangesAreAudited(t *testing.T) {
	in := newAuditInstall(t, false)
	ctx := context.Background()
	ws := in.workspace
	owner := in.as()
	directoryClient := directoryv1.NewDirectoryServiceClient(in.conn)
	client := foundryv1.NewFoundryServiceClient(in.conn)

	made, err := directoryClient.CreateServiceCredential(owner, &directoryv1.CreateServiceCredentialRequest{WorkspaceId: ws, Name: "Zapier"})
	require.NoError(t, err)
	key := made.GetCredential().GetId()
	_, err = directoryClient.RevokeServiceCredential(owner, &directoryv1.RevokeServiceCredentialRequest{WorkspaceId: ws, Id: key})
	require.NoError(t, err)
	_, err = directoryClient.RevokeServiceCredential(owner, &directoryv1.RevokeServiceCredentialRequest{WorkspaceId: ws, Id: id.New()})
	require.Equal(t, codes.NotFound, status.Code(err))
	second, err := directoryClient.CreateWorkspace(owner, &directoryv1.CreateWorkspaceRequest{Slug: "second", Region: directory.Region})
	require.NoError(t, err)

	// A pairing code from the site, from a Founder session, from a step of a
	// run no automation of this workspace has, and from the MCP.
	pairing, err := client.CreateFoundryAgentHostPairing(owner, &foundryv1.CreateFoundryAgentHostPairingRequest{WorkspaceId: ws})
	require.NoError(t, err)
	sessions := NewAgentSessions(in.auth, LocalService(in.dir, in.conn, in.cfg.Foundry.Documents, false, "http://localhost:3000", slog.Default()),
		client, directoryClient, token)
	for _, a := range []ports.Actor{{Via: ports.ViaFounder}, {Via: ports.ViaAutomation, AutomationRunID: id.New()}} {
		a.Source, a.UserID, a.WorkspaceID = ports.SourceUser, in.owner, ws
		session, err := sessions.Session(ctx, a, integration.ConfirmByCaller{})
		require.NoError(t, err)
		_, err = client.CreateFoundryAgentHostPairing(session.Ctx, &foundryv1.CreateFoundryAgentHostPairingRequest{WorkspaceId: ws})
		require.NoError(t, err)
	}
	mcp := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+token, ViaHeader, viaMCP))
	_, err = client.CreateFoundryAgentHostPairing(mcp, &foundryv1.CreateFoundryAgentHostPairingRequest{WorkspaceId: ws})
	require.NoError(t, err)

	host, _, err := in.dir.PairAgentHost(ctx, pairing.GetCode(), agent.Host{Name: "Ada's Mac", Version: "0.1.0", Platform: "darwin-arm64",
		Runtimes: []model.FoundryAgentRuntime{model.FoundryAgentRuntimeClaudeCode}})
	require.NoError(t, err)
	_, err = client.RevokeFoundryAgentHost(owner, &foundryv1.RevokeFoundryAgentHostRequest{WorkspaceId: ws, Id: host.ID})
	require.NoError(t, err)
	_, err = client.RevokeFoundryAgentHost(owner, &foundryv1.RevokeFoundryAgentHostRequest{WorkspaceId: ws, Id: id.New()})
	require.Equal(t, codes.NotFound, status.Code(err))

	user := func(source audit.UserSource) audit.User { return audit.User{ID: in.owner, Source: source} }
	pairingCode := audit.Resource{Type: audit.ResourceTypeWorkspace, ID: ws}
	paired := func() recorded {
		return recorded{audit.ActionAgentHostPaired, audit.System{Worker: audit.WorkerAgentHosts},
			audit.Resource{Type: audit.ResourceTypeAgentHost, ID: host.ID, Name: "Ada's Mac"}}
	}
	assert.ElementsMatch(t, []recorded{
		{audit.ActionAgentKeyCreated, user(audit.UserApp), audit.Resource{Type: audit.ResourceTypeAgentKey, ID: key, Name: "Zapier"}},
		{audit.ActionAgentKeyRevoked, user(audit.UserApp), audit.Resource{Type: audit.ResourceTypeAgentKey, ID: key, Name: "Zapier"}},
		{audit.ActionAgentHostPairingCreated, user(audit.UserApp), pairingCode},
		{audit.ActionAgentHostPairingCreated, user(audit.UserFounder), pairingCode},
		{audit.ActionAgentHostPairingCreated, user(audit.UserApp), pairingCode},
		{audit.ActionAgentHostPairingCreated, user(audit.UserMCP), pairingCode},
		paired(),
		{audit.ActionAgentHostRevoked, user(audit.UserApp), audit.Resource{Type: audit.ResourceTypeAgentHost, ID: host.ID, Name: "Ada's Mac"}},
	}, recordedOf(in.events(t, ws)))
	created := recorded{audit.ActionWorkspaceCreated, user(audit.UserApp), audit.Resource{Type: audit.ResourceTypeWorkspace, ID: second.GetId(),
		Name: second.GetDisplayName()}}
	assert.ElementsMatch(t, []recorded{created, paired()}, recordedOf(in.events(t, second.GetId())))
}

// The install's MCP and HTTP Ask forward the owner's calls (the site
// token's) as through the MCP; an agent's key's calls are its own.
func TestTheInstallsMCPForwardsTheOwnerAsMCP(t *testing.T) {
	in := newAuditInstall(t, false)
	ws := in.workspace
	owner := in.as()
	made, err := directoryv1.NewDirectoryServiceClient(in.conn).CreateServiceCredential(owner,
		&directoryv1.CreateServiceCredentialRequest{WorkspaceId: ws, Name: "Reader"})
	require.NoError(t, err)
	server := httptest.NewServer(IntegrationHandler(in.auth, in.dir, in.conn, in.cfg.Foundry.Documents, false, "http://localhost:3000", nil,
		slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(server.Close)
	list := foundryv1.FoundryService_ListFoundryOntologies_FullMethodName
	for _, c := range []struct {
		bearer string
		want   ports.Via
	}{{token, ports.ViaMCP}, {made.GetToken(), ports.ViaUnspecified}} {
		in.mu.Lock()
		in.vias[list] = nil
		in.mu.Unlock()
		req, err := http.NewRequest(http.MethodGet, server.URL+"/v1/ontologies", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+c.bearer)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		in.mu.Lock()
		got := in.vias[list]
		in.mu.Unlock()
		require.NotEmpty(t, got, "HTTP Ask lists the ontologies through gRPC")
		for _, via := range got {
			assert.Equal(t, c.want, via)
		}
	}
}

// A team install's member changes are in the workspace's audit log, each
// once, by the owner who made them: an invitation by its id and the email
// invited, a revoked one by that email, a member by their id.
func TestATeamsMemberChangesAreAudited(t *testing.T) {
	in := newAuditInstall(t, true)
	ctx := context.Background()
	ws := in.workspace
	bob, err := in.dir.SignIn(ctx, directory.Identity{Issuer: "https://idp", Subject: "bob", Email: "bob@acme.com"}, auditPolicy)
	require.NoError(t, err)
	client := directoryv1.NewDirectoryServiceClient(in.conn)

	_, err = client.InviteWorkspaceMember(in.as(), &directoryv1.InviteWorkspaceMemberRequest{WorkspaceId: ws, Email: "Carol@acme.com",
		Role: directoryv1.WorkspaceRole_WORKSPACE_ROLE_ADMIN})
	require.NoError(t, err)
	invitations, err := in.dir.ListInvitations(ctx)
	require.NoError(t, err)
	require.Len(t, invitations, 1)
	invitation := invitations[0].ID
	_, err = client.RevokeWorkspaceInvitation(in.as(), &directoryv1.RevokeWorkspaceInvitationRequest{WorkspaceId: ws, InvitationId: invitation})
	require.NoError(t, err)
	_, err = client.RevokeWorkspaceInvitation(in.as(), &directoryv1.RevokeWorkspaceInvitationRequest{WorkspaceId: ws, InvitationId: invitation})
	require.Equal(t, codes.NotFound, status.Code(err))
	_, err = client.UpdateMemberRole(in.as(), &directoryv1.UpdateMemberRoleRequest{WorkspaceId: ws, UserId: bob.ID,
		Role: directoryv1.WorkspaceRole_WORKSPACE_ROLE_ADMIN})
	require.NoError(t, err)
	_, err = client.RemoveWorkspaceMember(in.as(), &directoryv1.RemoveWorkspaceMemberRequest{WorkspaceId: ws, UserId: bob.ID})
	require.NoError(t, err)
	_, err = client.RemoveWorkspaceMember(in.as(), &directoryv1.RemoveWorkspaceMemberRequest{WorkspaceId: ws, UserId: in.owner})
	require.Error(t, err, "nobody removes themselves")

	ada := audit.User{ID: in.owner, Source: audit.UserApp}
	assert.ElementsMatch(t, []recorded{
		{audit.ActionMemberInvited, ada, audit.Resource{Type: audit.ResourceTypeInvitation, ID: invitation, Name: "carol@acme.com"}},
		{audit.ActionInvitationRevoked, ada, audit.Resource{Type: audit.ResourceTypeInvitation, ID: invitation, Name: "carol@acme.com"}},
		{audit.ActionMemberRoleChanged, ada, audit.Resource{Type: audit.ResourceTypeMember, ID: bob.ID}},
		{audit.ActionMemberRemoved, ada, audit.Resource{Type: audit.ResourceTypeMember, ID: bob.ID}},
	}, recordedOf(in.events(t, ws)))
}
