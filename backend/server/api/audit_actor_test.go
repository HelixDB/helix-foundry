package api

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// Each caller is stored as who it is and how it came: an agent key by its
// via (Founder, Slack, a workspace-scoped Slack bot's Reader), then its
// source (MCP, else its own API calls); a person by their via, then MCP,
// else the app; nothing for an event source's sender or a call with no
// one in it.
func TestAuditActorOf(t *testing.T) {
	host, grantee := access.Caller(access.Host{}), access.Caller(access.Grantee{WorkspaceID: "ws-1"})
	reader := access.Caller(access.Reader{WorkspaceID: "ws-1"})
	key := func(src ports.Source, via ports.Via) ports.Actor {
		return ports.Actor{Source: src, ServiceCredentialID: "cred-1", WorkspaceID: "ws-1", Via: via}
	}
	user := func(src ports.Source, via ports.Via) ports.Actor {
		return ports.Actor{Source: src, UserID: "user-1", WorkspaceID: "ws-1", Via: via}
	}
	for name, tc := range map[string]struct {
		actor  ports.Actor
		caller access.Caller
		want   audit.Actor
	}{
		"an event source's sender": {ports.Actor{Source: ports.SourceEventSource, EventSourceTokenID: "tok"}, host, nil},
		"no source":                {ports.Actor{UserID: "user-1"}, host, nil},
		"no one":                   {ports.Actor{Source: ports.SourceUser}, host, nil},
		"no one, as a grantee":     {ports.Actor{Source: ports.SourceGrantee, WorkspaceID: "ws-1"}, grantee, nil},

		"a key in Founder":          {key(ports.SourceGrantee, ports.ViaFounder), grantee, audit.AgentKey{ID: "cred-1", Source: audit.KeyFounder}},
		"a key in Founder over MCP": {key(ports.SourceMCP, ports.ViaFounder), host, audit.AgentKey{ID: "cred-1", Source: audit.KeyFounder}},
		"a key in Slack":            {key(ports.SourceGrantee, ports.ViaSlack), grantee, audit.AgentKey{ID: "cred-1", Source: audit.KeySlack}},
		"the shared Slack bot":      {key(ports.SourceGrantee, ports.ViaUnspecified), reader, audit.AgentKey{ID: "cred-1", Source: audit.KeySlack}},
		"a key over MCP":            {key(ports.SourceMCP, ports.ViaUnspecified), host, audit.AgentKey{ID: "cred-1", Source: audit.KeyMCP}},
		"a partner app's key":       {key(ports.SourceGrantee, ports.ViaUnspecified), grantee, audit.AgentKey{ID: "cred-1", Source: audit.KeyAPI}},
		"a key's unverified run":    {key(ports.SourceGrantee, ports.ViaAutomation), grantee, audit.AgentKey{ID: "cred-1", Source: audit.KeyAPI}},

		"a person in Founder":            {user(ports.SourceUser, ports.ViaFounder), host, audit.User{ID: "user-1", Source: audit.UserFounder}},
		"a person in Slack":              {user(ports.SourceUser, ports.ViaSlack), host, audit.User{ID: "user-1", Source: audit.UserSlack}},
		"a person over a local MCP":      {user(ports.SourceUser, ports.ViaMCP), host, audit.User{ID: "user-1", Source: audit.UserMCP}},
		"a person over MCP":              {user(ports.SourceMCP, ports.ViaUnspecified), host, audit.User{ID: "user-1", Source: audit.UserMCP}},
		"a person on the site":           {user(ports.SourceUser, ports.ViaUnspecified), host, audit.User{ID: "user-1", Source: audit.UserApp}},
		"a restricted member":            {user(ports.SourceGrantee, ports.ViaUnspecified), grantee, audit.User{ID: "user-1", Source: audit.UserApp}},
		"a person's unverified run":      {user(ports.SourceUser, ports.ViaAutomation), host, audit.User{ID: "user-1", Source: audit.UserApp}},
		"a restricted member in Founder": {user(ports.SourceGrantee, ports.ViaFounder), grantee, audit.User{ID: "user-1", Source: audit.UserFounder}},
	} {
		got, ok := auditActorOf(tc.actor, tc.caller)
		if ok != (tc.want != nil) || got != tc.want {
			t.Errorf("%s: %#v, %v; want %#v", name, got, ok, tc.want)
		}
	}
	for name, a := range map[string]ports.Actor{
		"an unknown source": {Source: ports.Source(99), UserID: "user-1"},
		"an unknown via":    {Source: ports.SourceUser, UserID: "user-1", Via: ports.Via(99)},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			auditActorOf(a, host)
		}()
	}
}

// runStore answers GetFoundryAutomationRun from runs, by id, whatever the
// workspace asked: the actor checks it again.
type runStore struct {
	foundrystore.Unimplemented
	runs  map[string]*foundrymodel.FoundryAutomationRun
	asked []string
}

func (s *runStore) GetFoundryAutomationRun(_ context.Context, workspaceID, id string) (*foundrymodel.FoundryAutomationRun, error) {
	s.asked = append(s.asked, workspaceID+"/"+id)
	if r, ok := s.runs[id]; ok {
		return r, nil
	}
	return nil, foundrystore.ErrNotFound
}

// A step of an automation's run is the automation, for its owner, once the
// run is the workspace's and the caller its owner; any other is its user's
// own call, and counted.
func TestAuditActorAutomation(t *testing.T) {
	store := &runStore{runs: map[string]*foundrymodel.FoundryAutomationRun{
		"run-1": {ID: "run-1", AutomationID: "auto-1", WorkspaceID: "ws-1", OwnerUserID: "user-1"},
		"run-2": {ID: "run-2", AutomationID: "auto-2", WorkspaceID: "ws-2", OwnerUserID: "user-1"},
	}}
	s := &Service{deps: &runtimeDeps{DB: store}}
	step := func(run string) context.Context {
		return ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceUser, UserID: "user-1", Via: ports.ViaAutomation, AutomationRunID: run})
	}
	got, ok := s.auditActor(step("run-1"), "ws-1")
	if want := (audit.Automation{ID: "auto-1", RunID: "run-1", OwnerUserID: "user-1"}); !ok || got != want {
		t.Fatalf("%#v, %v", got, ok)
	}
	person := audit.User{ID: "user-1", Source: audit.UserApp}
	for name, tc := range map[string]struct {
		ctx       context.Context
		workspace string
	}{
		"another workspace's run": {step("run-2"), "ws-1"},
		"an unknown run":          {step("run-9"), "ws-1"},
		"no workspace":            {step("run-1"), ""},
		"another owner's run": {ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceUser, UserID: "user-2",
			Via: ports.ViaAutomation, AutomationRunID: "run-1"}), "ws-1"},
	} {
		before := testutil.ToFloat64(auditViaRefused)
		got, ok := s.auditActor(tc.ctx, tc.workspace)
		want := audit.Actor(person)
		if name == "another owner's run" {
			want = audit.User{ID: "user-2", Source: audit.UserApp}
		}
		if !ok || got != want {
			t.Errorf("%s: %#v, %v", name, got, ok)
		}
		if testutil.ToFloat64(auditViaRefused) != before+1 {
			t.Errorf("%s: the refused via isn't counted", name)
		}
	}
	// A run with no user to own it is refused without a read.
	asked := len(store.asked)
	got, ok = s.auditActor(ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: "cred-1",
		WorkspaceID: "ws-1", Via: ports.ViaAutomation, AutomationRunID: "run-1"}), "ws-1")
	if !ok || got != (audit.AgentKey{ID: "cred-1", Source: audit.KeyAPI}) || len(store.asked) != asked {
		t.Fatalf("%#v, %v, %v", got, ok, store.asked)
	}
	// Without a via, nothing is read.
	if got, ok := s.auditActor(ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceUser, UserID: "user-1"}), "ws-1"); !ok ||
		got != person || len(store.asked) != asked {
		t.Fatalf("%#v, %v", got, ok)
	}
}

// runAuditStore is a runStore that keeps the events written to it.
type runAuditStore struct {
	runStore
	events []audit.Event
}

func (s *runAuditStore) AppendFoundryAuditEvent(_ context.Context, ev audit.Event) error {
	if err := ev.Validate(); err != nil {
		return err
	}
	s.events = append(s.events, ev)
	return nil
}

// An automation's step whose request names no workspace (a local
// directory's CreateTenant, through the install's own gRPC) is checked
// against the workspace its response names: its run's there, it is the
// automation's step, and nothing is counted refused; another workspace's
// run is its user's own call, and counted.
func TestAuditRunCheckedAgainstResponseWorkspace(t *testing.T) {
	store := &runAuditStore{runStore: runStore{runs: map[string]*foundrymodel.FoundryAutomationRun{
		"run-1": {ID: "run-1", AutomationID: "auto-1", WorkspaceID: "ws-1", OwnerUserID: "user-1"},
		"run-2": {ID: "run-2", AutomationID: "auto-2", WorkspaceID: "ws-2", OwnerUserID: "user-1"},
	}}}
	s := &Service{deps: &runtimeDeps{DB: store}}
	create := func(run string) (audit.Event, float64) {
		t.Helper()
		ctx := ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceUser, UserID: "user-1", Via: ports.ViaAutomation, AutomationRunID: run})
		before := testutil.ToFloat64(auditViaRefused)
		store.events = nil
		if _, err := s.audit(ctx, &directoryv1.CreateTenantRequest{ProjectId: "proj-1", Name: "sales"},
			&grpc.UnaryServerInfo{FullMethod: directoryv1.DirectoryService_CreateTenant_FullMethodName},
			func(context.Context, any) (any, error) {
				return &directoryv1.CreateTenantResponse{Tenant: &directoryv1.Tenant{Id: "ten-1", WorkspaceId: "ws-1", ProjectId: "proj-1", Name: "sales"}}, nil
			}); err != nil {
			t.Fatal(err)
		}
		if len(store.events) != 1 {
			t.Fatalf("%d events", len(store.events))
		}
		return store.events[0], testutil.ToFloat64(auditViaRefused) - before
	}
	ev, refused := create("run-1")
	if want := (audit.Automation{ID: "auto-1", RunID: "run-1", OwnerUserID: "user-1"}); ev.Actor != want || refused != 0 || ev.WorkspaceID != "ws-1" {
		t.Fatalf("%#v, refused %v", ev, refused)
	}
	ev, refused = create("run-2")
	if want := (audit.User{ID: "user-1", Source: audit.UserApp}); ev.Actor != want || refused != 1 {
		t.Fatalf("%#v, refused %v", ev, refused)
	}
}
