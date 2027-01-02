package api

import (
	"context"
	"slices"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// arrive is what a server behind ActorInterceptor sees of a call to method
// made on ctx: the Actor its handler gets, or the interceptor's refusal.
func arrive(ctx context.Context, method string) (ports.Actor, bool, error) {
	md, _ := metadata.FromOutgoingContext(ctx)
	var got ports.Actor
	var ok bool
	_, err := ActorInterceptor()(metadata.NewIncomingContext(context.Background(), md), nil, &grpc.UnaryServerInfo{FullMethod: method},
		func(ctx context.Context, _ any) (any, error) {
			got, ok = ports.ActorFrom(ctx)
			return nil, nil
		})
	return got, ok, err
}

// An Actor attached by a front end reaches the handler as it was sent:
// source, user or send token, workspace, and both query scopes.
func TestActorRoundTrip(t *testing.T) {
	for name, a := range map[string]ports.Actor{
		"a user":       {Source: ports.SourceUser, UserID: "user-1", WorkspaceID: "ws-1", QueryRead: ports.AllProjects(), QueryWrite: ports.SelectedProjects([]string{"p-1", "p-2"})},
		"an MCP agent": {Source: ports.SourceMCP, WorkspaceID: "ws-1", QueryRead: ports.SelectedProjects([]string{"p-1"})},
		"a send token": {Source: ports.SourceEventSource, EventSourceTokenID: "tok-1", WorkspaceID: "ws-1"},
		"an agent's key": {Source: ports.SourceMCP, ServiceCredentialID: "cred-1", WorkspaceID: "ws-1",
			QueryRead: ports.SelectedProjects([]string{"p-1"})},
		"a grantee":               {Source: ports.SourceGrantee, ServiceCredentialID: "cred-1", WorkspaceID: "ws-1"},
		"a Founder turn's bot":    {Source: ports.SourceGrantee, ServiceCredentialID: "cred-1", WorkspaceID: "ws-1", Via: ports.ViaSlack},
		"a person's Founder turn": {Source: ports.SourceUser, UserID: "user-1", WorkspaceID: "ws-1", Via: ports.ViaFounder},
		"an automation's step": {Source: ports.SourceUser, UserID: "user-1", WorkspaceID: "ws-1", Via: ports.ViaAutomation,
			AutomationRunID: "run-1"},
	} {
		got, ok, err := arrive(AttachActor(context.Background(), a), foundryv1.FoundryService_GetFoundryAI_FullMethodName)
		if err != nil || !ok {
			t.Fatalf("%s: %v", name, err)
		}
		gotRead, gotWrite := got.Scope("ws-1")
		wantRead, wantWrite := a.Scope("ws-1")
		if got.Source != a.Source || got.UserID != a.UserID || got.EventSourceTokenID != a.EventSourceTokenID || got.WorkspaceID != a.WorkspaceID ||
			got.ServiceCredentialID != a.ServiceCredentialID || got.Via != a.Via || got.AutomationRunID != a.AutomationRunID ||
			gotRead.All() != wantRead.All() || !slices.Equal(gotRead.Projects(), wantRead.Projects()) ||
			gotWrite.All() != wantWrite.All() || !slices.Equal(gotWrite.Projects(), wantWrite.Projects()) {
			t.Fatalf("%s: sent %+v, got %+v", name, a, got)
		}
	}
}

// AttachActor replaces the outgoing metadata ctx had: nothing the caller
// set, a forged Actor least of all, goes with the call.
func TestAttachActorDropsOtherMetadata(t *testing.T) {
	forged, err := proto.Marshal(&foundryv1.Actor{Source: foundryv1.Source_SOURCE_USER, UserId: "someone-else"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := metadata.AppendToOutgoingContext(context.Background(), actorKey, string(forged), "authorization", "Bearer x")
	ctx = AttachActor(ctx, ports.Actor{Source: ports.SourceUser, UserID: "user-1"})
	md, _ := metadata.FromOutgoingContext(ctx)
	if len(md) != 1 || len(md.Get(actorKey)) != 1 {
		t.Fatalf("outgoing metadata = %v", md)
	}
	if got, _, err := arrive(ctx, foundryv1.FoundryService_GetFoundryAI_FullMethodName); err != nil || got.UserID != "user-1" {
		t.Fatalf("arrived as %+v, %v", got, err)
	}
}

// A call to Foundry's services needs exactly one well-formed Actor of a known
// source; a call to another service passes untouched, with no Actor.
func TestActorInterceptorRefusals(t *testing.T) {
	foundryMethods := []string{foundryv1.FoundryService_ListConnectors_FullMethodName, foundryv1.FoundryEventsService_SendFoundryEvents_FullMethodName}
	valid, err := proto.Marshal(&foundryv1.Actor{Source: foundryv1.Source_SOURCE_USER, UserId: "user-1"})
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := proto.Marshal(&foundryv1.Actor{Source: foundryv1.Source(42), UserId: "user-1"})
	if err != nil {
		t.Fatal(err)
	}
	for name, md := range map[string]metadata.MD{
		"no actor":        {},
		"two actors":      metadata.Pairs(actorKey, string(valid), actorKey, string(valid)),
		"a malformed one": metadata.Pairs(actorKey, "\xff\xff"),
		"no source":       metadata.Pairs(actorKey, ""),
		"an unknown one":  metadata.Pairs(actorKey, string(unknown)),
	} {
		for _, method := range foundryMethods {
			ctx := metadata.NewOutgoingContext(context.Background(), md)
			if _, _, err := arrive(ctx, method); status.Code(err) != codes.Unauthenticated {
				t.Fatalf("%s to %s: %v", name, method, err)
			}
		}
	}
	if _, ok, err := arrive(context.Background(), "/helix.backend.v1.BackendService/GetWorkspace"); err != nil || ok {
		t.Fatalf("another service's call: actor %v, %v", ok, err)
	}
}

// A via grants nothing, so any caller but an event source's sender may
// carry one, a credential's grantee (Founder's and Slack's bots) included;
// one that can't be true is refused: an automation run without
// VIA_AUTOMATION or the reverse, VIA_MCP, which hosted names by source, and
// one this release doesn't know, which read as none would be the person
// themselves.
func TestActorVia(t *testing.T) {
	user := ports.Actor{Source: ports.SourceUser, UserID: "user-1", WorkspaceID: "ws-1"}
	with := func(a ports.Actor, via ports.Via, run string) ports.Actor {
		a.Via, a.AutomationRunID = via, run
		return a
	}
	bot := ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: "cred-1", WorkspaceID: "ws-1"}
	sender := ports.Actor{Source: ports.SourceEventSource, EventSourceTokenID: "tok-1", WorkspaceID: "ws-1"}
	for name, a := range map[string]ports.Actor{
		"direct":              user,
		"Founder":             with(user, ports.ViaFounder, ""),
		"Slack":               with(user, ports.ViaSlack, ""),
		"an automation's run": with(user, ports.ViaAutomation, "run-1"),
		"a grantee's bot":     with(bot, ports.ViaFounder, ""),
		"an MCP agent's key":  with(ports.Actor{Source: ports.SourceMCP, ServiceCredentialID: "cred-1"}, ports.ViaSlack, ""),
	} {
		if err := checkActor(a); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	for name, a := range map[string]ports.Actor{
		"a sender via Founder":           with(sender, ports.ViaFounder, ""),
		"an automation with no run":      with(user, ports.ViaAutomation, ""),
		"a run without the automation":   with(user, ports.ViaFounder, "run-1"),
		"a run with no via":              with(user, ports.ViaUnspecified, "run-1"),
		"VIA_MCP on hosted":              with(user, ports.ViaMCP, ""),
		"a grantee's run with no via":    with(bot, ports.ViaUnspecified, "run-1"),
		"a grantee's automation, no run": with(bot, ports.ViaAutomation, ""),
	} {
		if err := checkActor(a); err == nil {
			t.Errorf("%s: admitted", name)
		}
		if _, _, err := arrive(AttachActor(context.Background(), a), foundryv1.FoundryService_GetFoundryAI_FullMethodName); status.Code(err) != codes.Unauthenticated {
			t.Errorf("%s: arrived with %v", name, err)
		}
	}
	raw, err := proto.Marshal(&foundryv1.Actor{Source: foundryv1.Source_SOURCE_USER, UserId: "user-1", Via: foundryv1.Via(42)})
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := arrive(metadata.NewOutgoingContext(context.Background(), metadata.Pairs(actorKey, string(raw))),
		foundryv1.FoundryService_GetFoundryAI_FullMethodName); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("an unknown via arrived as %v, %v", got.Via, err)
	}
	for via := ports.ViaUnspecified; via <= ports.ViaMCP; via++ {
		if back := actorViaFromProto[actorViaToProto[via]]; back != via {
			t.Errorf("via %d reads back as %d", via, back)
		}
	}
}

// A scope that is malformed on the wire grants nothing: all with projects
// named, or a mode this build doesn't know.
func TestActorScopeFromProto(t *testing.T) {
	for name, s := range map[string]*foundryv1.ProjectScope{
		"unset":             nil,
		"none":              {},
		"all with projects": {Mode: foundryv1.ProjectScope_MODE_ALL, ProjectIds: []string{"p-1"}},
		"selected, empty":   {Mode: foundryv1.ProjectScope_MODE_SELECTED},
		"an unknown mode":   {Mode: foundryv1.ProjectScope_Mode(9), ProjectIds: []string{"p-1"}},
	} {
		if got := scopeFromProto(s); got.All() || got.Projects() != nil || got.Allows("p-1") {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	if got := scopeFromProto(&foundryv1.ProjectScope{Mode: foundryv1.ProjectScope_MODE_SELECTED, ProjectIds: []string{"p-1"}}); !got.Allows("p-1") || got.Allows("p-2") {
		t.Fatalf("selected: %+v", got)
	}
}
