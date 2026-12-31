package api

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// actorKey is the gRPC metadata key a front end sends the caller's Actor
// in, as a marshalled helix.foundry.v1.Actor.
const actorKey = "helix-foundry-actor-bin"

// foundryMethods prefixes the full method names of Foundry's services.
const foundryMethods = "/helix.foundry.v1."

// AttachActor returns ctx with a as its only outgoing metadata: a call made
// with it reaches Foundry's API as a, and carries nothing else of ctx's
// metadata.
func AttachActor(ctx context.Context, a ports.Actor) context.Context {
	raw, err := proto.Marshal(actorToProto(a))
	if err != nil {
		panic(err) // an Actor of strings and enums always marshals
	}
	return metadata.NewOutgoingContext(ctx, metadata.Pairs(actorKey, string(raw)))
}

// ActorInterceptor puts the Actor a call to Foundry's services carries in
// its metadata (AttachActor) on the call's context, and refuses such a call
// without one (UNAUTHENTICATED). Calls to other services pass untouched.
// Install it only on a server no one but trusted front ends reaches.
func ActorInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if !strings.HasPrefix(info.FullMethod, foundryMethods) {
			return handler(ctx, req)
		}
		a, err := actorFromMetadata(ctx)
		if err != nil {
			return nil, err
		}
		return handler(ports.WithActor(ctx, a), req)
	}
}

func actorFromMetadata(ctx context.Context) (ports.Actor, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	values := md.Get(actorKey)
	if len(values) != 1 {
		return ports.Actor{}, status.Error(codes.Unauthenticated, "a Foundry call needs exactly one actor")
	}
	var pa foundryv1.Actor
	if err := proto.Unmarshal([]byte(values[0]), &pa); err != nil {
		return ports.Actor{}, status.Error(codes.Unauthenticated, "the call's actor is malformed")
	}
	a, ok := actorFromProto(&pa)
	if !ok {
		return ports.Actor{}, status.Error(codes.Unauthenticated, "the call's actor names no caller")
	}
	if err := checkActor(a); err != nil {
		return ports.Actor{}, status.Error(codes.Unauthenticated, err.Error())
	}
	return a, nil
}

// checkActor refuses an Actor whose fields don't fit its source: a service
// credential beside a user or outside MCP and grantee calls, and a grantee
// that is not exactly one user or credential of one workspace, without
// scopes or a send token. A grantee is admitted by Foundry's grants alone,
// so one that claimed anything more is a front end's mistake. Its via gives
// it nothing, but one that can't be true is refused too: on an event
// source's sender, an automation run without VIA_AUTOMATION or the reverse,
// and VIA_MCP, which only a local install's own MCP sets (hosted names MCP
// callers by SOURCE_MCP).
func checkActor(a ports.Actor) error {
	switch {
	case a.Via != ports.ViaUnspecified && a.Source == ports.SourceEventSource:
		return errors.New("an event source's sender comes through nothing")
	case (a.Via == ports.ViaAutomation) != (a.AutomationRunID != ""):
		return errors.New("an automation run is named exactly when the call is a step of one")
	case a.Via == ports.ViaMCP:
		return errors.New("an MCP caller is named by its source")
	}
	if a.ServiceCredentialID != "" && (a.UserID != "" || (a.Source != ports.SourceMCP && a.Source != ports.SourceGrantee)) {
		return errors.New("the call's actor names a service credential where none may be")
	}
	if a.Source != ports.SourceGrantee {
		if a.SendsToSources {
			return errors.New("only a grantee sends to API sources by its grants")
		}
		return nil
	}
	readAny := a.QueryRead.All() || len(a.QueryRead.Projects()) > 0
	writeAny := a.QueryWrite.All() || len(a.QueryWrite.Projects()) > 0
	switch {
	case a.WorkspaceID == "":
		return errors.New("a grantee needs a workspace")
	case (a.UserID == "") == (a.ServiceCredentialID == ""):
		return errors.New("a grantee is exactly one user or service credential")
	case a.EventSourceTokenID != "" || readAny || writeAny:
		return errors.New("a grantee carries no query scope or send token")
	case a.SendsToSources && a.ServiceCredentialID == "":
		return errors.New("only a service credential's grantee sends to API sources")
	}
	return nil
}

var actorSourceToProto = map[ports.Source]foundryv1.Source{
	ports.SourceUser:        foundryv1.Source_SOURCE_USER,
	ports.SourceMCP:         foundryv1.Source_SOURCE_MCP,
	ports.SourceEventSource: foundryv1.Source_SOURCE_EVENT_SOURCE,
	ports.SourceGrantee:     foundryv1.Source_SOURCE_GRANTEE,
}

var actorSourceFromProto = map[foundryv1.Source]ports.Source{
	foundryv1.Source_SOURCE_USER:         ports.SourceUser,
	foundryv1.Source_SOURCE_MCP:          ports.SourceMCP,
	foundryv1.Source_SOURCE_EVENT_SOURCE: ports.SourceEventSource,
	foundryv1.Source_SOURCE_GRANTEE:      ports.SourceGrantee,
}

var actorViaToProto = map[ports.Via]foundryv1.Via{
	ports.ViaUnspecified: foundryv1.Via_VIA_UNSPECIFIED,
	ports.ViaFounder:     foundryv1.Via_VIA_FOUNDER,
	ports.ViaSlack:       foundryv1.Via_VIA_SLACK,
	ports.ViaAutomation:  foundryv1.Via_VIA_AUTOMATION,
	ports.ViaMCP:         foundryv1.Via_VIA_MCP,
}

// actorViaFromProto reads a via. One this release doesn't know isn't here,
// and its call is refused: read as none, it would be the person themselves,
// who alone may send their email. A new via ships to the API first.
var actorViaFromProto = map[foundryv1.Via]ports.Via{
	foundryv1.Via_VIA_UNSPECIFIED: ports.ViaUnspecified,
	foundryv1.Via_VIA_FOUNDER:     ports.ViaFounder,
	foundryv1.Via_VIA_SLACK:       ports.ViaSlack,
	foundryv1.Via_VIA_AUTOMATION:  ports.ViaAutomation,
	foundryv1.Via_VIA_MCP:         ports.ViaMCP,
}

func actorToProto(a ports.Actor) *foundryv1.Actor {
	return &foundryv1.Actor{
		Source: actorSourceToProto[a.Source], UserId: a.UserID, EventSourceTokenId: a.EventSourceTokenID, WorkspaceId: a.WorkspaceID,
		QueryRead: scopeToProto(a.QueryRead), QueryWrite: scopeToProto(a.QueryWrite), ServiceCredentialId: a.ServiceCredentialID,
		SendsToSources: a.SendsToSources, Via: actorViaToProto[a.Via], AutomationRunId: a.AutomationRunID,
	}
}

// actorFromProto reads an Actor; false for one of no known source or via.
func actorFromProto(pa *foundryv1.Actor) (ports.Actor, bool) {
	source, ok := actorSourceFromProto[pa.GetSource()]
	if !ok {
		return ports.Actor{}, false
	}
	via, ok := actorViaFromProto[pa.GetVia()]
	if !ok {
		return ports.Actor{}, false
	}
	return ports.Actor{
		Source: source, UserID: pa.GetUserId(), EventSourceTokenID: pa.GetEventSourceTokenId(), WorkspaceID: pa.GetWorkspaceId(),
		QueryRead: scopeFromProto(pa.GetQueryRead()), QueryWrite: scopeFromProto(pa.GetQueryWrite()), ServiceCredentialID: pa.GetServiceCredentialId(),
		SendsToSources: pa.GetSendsToSources(), Via: via, AutomationRunID: pa.GetAutomationRunId(),
	}, true
}

func scopeToProto(s ports.ProjectScope) *foundryv1.ProjectScope {
	switch {
	case s.All():
		return &foundryv1.ProjectScope{Mode: foundryv1.ProjectScope_MODE_ALL}
	case len(s.Projects()) > 0:
		return &foundryv1.ProjectScope{Mode: foundryv1.ProjectScope_MODE_SELECTED, ProjectIds: s.Projects()}
	default:
		return &foundryv1.ProjectScope{}
	}
}

// scopeFromProto reads a scope; one that is malformed (all with projects,
// or a mode it doesn't know) grants none.
func scopeFromProto(s *foundryv1.ProjectScope) ports.ProjectScope {
	switch s.GetMode() {
	case foundryv1.ProjectScope_MODE_ALL:
		if len(s.GetProjectIds()) == 0 {
			return ports.AllProjects()
		}
	case foundryv1.ProjectScope_MODE_SELECTED:
		return ports.SelectedProjects(s.GetProjectIds())
	}
	return ports.NoProjects()
}

// actor is the call's Actor: the zero Actor, of no user and no projects,
// where the call carries none.
func actor(ctx context.Context) ports.Actor {
	a, _ := ports.ActorFrom(ctx)
	return a
}
