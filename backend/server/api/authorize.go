package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/data/sourceaccess"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// guarded is desc with authorize run on every call to it, after the
// server's own interceptors (ActorInterceptor among them): a host that
// registers the service through Register can't serve a method around it.
// Foundry's services stream nothing; a stream would pass unchecked, so one
// is refused here.
func guarded(desc *grpc.ServiceDesc, authorize grpc.UnaryServerInterceptor) *grpc.ServiceDesc {
	if len(desc.Streams) > 0 {
		panic(fmt.Sprintf("api: %s streams, which the access check doesn't cover", desc.ServiceName))
	}
	out := *desc
	out.Methods = make([]grpc.MethodDesc, len(desc.Methods))
	for i, m := range desc.Methods {
		handler := m.Handler
		out.Methods[i] = grpc.MethodDesc{MethodName: m.MethodName,
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				if interceptor == nil {
					return handler(srv, ctx, dec, authorize)
				}
				return handler(srv, ctx, dec, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
					return interceptor(ctx, req, info, func(ctx context.Context, req any) (any, error) {
						return authorize(ctx, req, info, next)
					})
				})
			}}
	}
	return &out
}

// authorize serves the host's caller as before grants; a grantee only as
// access's rule for the method lets it, with its Grantee (and, for an
// ontology's method, the current load its grants cover) on the handler's
// context, for the handler to narrow what it answers; and a reader only
// where access.ReaderAdmits, in its own workspace, with its Reader on the
// context and nothing narrowed. A person's call, a grantee's included, is
// then held to their role's levels (checkRole), and everyone's to the
// workspace's plan (requirePlan). A call it admits is recorded in the
// workspace's audit log (audit).
func (s *Service) authorize(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	ctx = context.WithValue(ctx, sourceReadsKey{}, sourceaccess.New(s.deps.DB, s.deps.People, time.Now()))
	c, err := s.callerOf(ctx, actor(ctx), req)
	if err != nil {
		return nil, err
	}
	switch c := c.(type) {
	case access.Grantee:
		if ctx, err = s.admit(access.WithCaller(ctx, c), c, access.RuleOf(info.FullMethod), req); err != nil {
			return nil, err
		}
	case access.Reader:
		ws, ok := req.(interface{ GetWorkspaceId() string })
		if !access.ReaderAdmits(info.FullMethod) || !ok || ws.GetWorkspaceId() != c.WorkspaceID {
			return nil, errNotGranted
		}
		if err := s.requirePlan(ctx, info.FullMethod, req); err != nil {
			return nil, err
		}
		ctx = access.WithCaller(ctx, c)
		return s.audit(ctx, req, info, handler)
	}
	if ctx, err = s.checkRole(ctx, info.FullMethod, req); err != nil {
		return nil, err
	}
	if err := s.requirePlan(ctx, info.FullMethod, req); err != nil {
		return nil, err
	}
	return s.audit(ctx, req, info, handler)
}

// callerOf is who a call is for (access.Caller):
//   - a Reader: a SourceGrantee service credential that is the shared bot of
//     its workspace's live Slack install whose scope is the workspace;
//   - a Grantee: any other SourceGrantee call, of its user or service
//     credential, or a member restricted in the request's workspace while
//     their role is member. A user's grantee holds their teams' grants too;
//   - else the host's caller.
func (s *Service) callerOf(ctx context.Context, a ports.Actor, req any) (access.Caller, error) {
	var g access.Grantee
	switch {
	case a.Source == ports.SourceGrantee && a.ServiceCredentialID != "":
		reader, ok, err := s.readerOf(ctx, a.WorkspaceID, a.ServiceCredentialID)
		switch {
		case err != nil:
			return nil, err
		case ok:
			return reader, nil
		}
		return access.Grantee{WorkspaceID: a.WorkspaceID, Principal: access.Principal{Kind: access.PrincipalServiceCredential, ID: a.ServiceCredentialID}}, nil
	case a.Source == ports.SourceGrantee:
		g = access.Grantee{WorkspaceID: a.WorkspaceID, Principal: access.Principal{Kind: access.PrincipalUser, ID: a.UserID}}
	case (a.Source == ports.SourceUser || a.Source == ports.SourceMCP) && a.UserID != "":
		workspaceID := a.WorkspaceID
		if r, ok := req.(interface{ GetWorkspaceId() string }); ok && r.GetWorkspaceId() != "" {
			workspaceID = r.GetWorkspaceId()
		}
		if workspaceID == "" {
			return access.Host{}, nil
		}
		restricted, err := s.deps.DB.IsFoundryMemberRestricted(ctx, workspaceID, a.UserID)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "read restrictions: %v", err)
		}
		if !restricted || s.promoted(ctx, workspaceID, a.UserID) {
			return access.Host{}, nil
		}
		g = access.Grantee{WorkspaceID: workspaceID, Principal: access.Principal{Kind: access.PrincipalUser, ID: a.UserID}}
	default:
		return access.Host{}, nil
	}
	teams, err := s.deps.DB.FoundryTeamsOf(ctx, g.WorkspaceID, g.Principal.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read teams: %v", err)
	}
	g.Teams = teams
	return g, nil
}

// readerOf is the Reader credentialID calls as in workspaceID: the shared
// bot of the workspace's live Slack install whose scope is the workspace.
// False for any other key, and for a bot whose scope is its sources, which
// is a grantee.
func (s *Service) readerOf(ctx context.Context, workspaceID, credentialID string) (access.Reader, bool, error) {
	if workspaceID == "" {
		return access.Reader{}, false, nil
	}
	scope, err := s.deps.DB.FoundrySlackBotScope(ctx, workspaceID, credentialID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return access.Reader{}, false, nil
	case err != nil:
		return access.Reader{}, false, status.Errorf(codes.Internal, "read the Slack install: %v", err)
	}
	if _, whole := scope.(foundrymodel.SlackBotWorkspace); !whole {
		return access.Reader{}, false, nil
	}
	return access.Reader{WorkspaceID: workspaceID, Principal: access.Principal{Kind: access.PrincipalServiceCredential, ID: credentialID}}, true, nil
}

// promoted reports a restricted member made an owner or admin since, whose
// restriction no longer holds; it holds again should they be a member once
// more. Any doubt keeps it.
func (s *Service) promoted(ctx context.Context, workspaceID, userID string) bool {
	if s.deps.People == nil {
		return false
	}
	m, err := s.deps.People.Member(ctx, workspaceID, userID)
	return err == nil && (m.Role == ports.RoleOwner || m.Role == ports.RoleAdmin)
}

// errNotGranted refuses a grantee a method its grants can't admit.
var errNotGranted = status.Error(codes.PermissionDenied, "source grants don't allow this call")

type granteeLoadKey struct{}

// granteeLoad is the current load a grantee's call to an ontology's method
// was admitted on: the handler serves that load and no other, whatever is
// current by the time it reads.
func granteeLoad(ctx context.Context) (foundrymodel.FoundryLoadInputs, bool) {
	l, ok := ctx.Value(granteeLoadKey{}).(foundrymodel.FoundryLoadInputs)
	return l, ok
}

// errWorkflowsOff refuses a grantee whose Workflows permission is off.
var errWorkflowsOff = status.Error(codes.PermissionDenied,
	"use cases are off for this member or key: an owner or admin turns them on with its sources in Settings › Access")

// workflowsOn reports whether g's Workflows permission is on: neither it nor
// any of its teams has it off.
func (s *Service) workflowsOn(ctx context.Context, g access.Grantee) (bool, error) {
	off, err := s.deps.DB.ListFoundryAccessWorkflowsOff(ctx, g.WorkspaceID, g.Principals())
	if err != nil {
		return false, status.Errorf(codes.Internal, "read the Usage permission: %v", err)
	}
	return len(off) == 0, nil
}

// admit checks a grantee's call against rule: every rule but Deny needs the
// grantee's own workspace, Ontology and Workflows an ontology whose current
// load it covers, which is NotFound otherwise, as an ontology it can't see
// is, and Workflows the grantee's Workflows permission.
func (s *Service) admit(ctx context.Context, g access.Grantee, rule access.Rule, req any) (context.Context, error) {
	if rule == access.Deny {
		return nil, errNotGranted
	}
	ws, ok := req.(interface{ GetWorkspaceId() string })
	if !ok || ws.GetWorkspaceId() != g.WorkspaceID {
		return nil, errNotGranted
	}
	if rule == access.Workspace {
		return ctx, nil
	}
	if rule == access.Sources {
		return ctx, s.admitSources(ctx, g, req)
	}
	if rule == access.Connectors {
		return ctx, s.admitConnectors(ctx, g)
	}
	if rule == access.Syncs || rule == access.SyncRead || rule == access.SyncStatus {
		return s.admitSyncs(ctx, g, rule, req)
	}
	if rule == access.Workflows {
		switch on, err := s.workflowsOn(ctx, g); {
		case err != nil:
			return nil, err
		case !on:
			return nil, errWorkflowsOff
		}
	}
	o, ok := req.(interface{ GetOntologyId() string })
	if !ok || o.GetOntologyId() == "" {
		return nil, errNotGranted
	}
	loads, err := s.granteeLoads(ctx, g, []string{o.GetOntologyId()})
	if err != nil {
		return nil, err
	}
	load, ok := loads[o.GetOntologyId()]
	if !ok {
		return nil, status.Error(codes.NotFound, "ontology not found")
	}
	return context.WithValue(ctx, granteeLoadKey{}, load), nil
}

// sendsToSources reports whether g is a service credential whose front end lets it write to API
// sources.
func sendsToSources(ctx context.Context, g access.Grantee) bool {
	return g.Principal.Kind == access.PrincipalServiceCredential && actor(ctx).SendsToSources
}

// admitSources checks a grantee's call to a Sources method: only a service credential's whose front
// end lets it write to API sources (Actor.SendsToSources: a partner app's install holding
// foundry.write) is admitted, and a call naming a connector (a send) only to a live API source its
// grants cover, which is NotFound otherwise, as a source it can't see is.
func (s *Service) admitSources(ctx context.Context, g access.Grantee, req any) error {
	if !sendsToSources(ctx, g) {
		return errNotGranted
	}
	r, ok := req.(interface{ GetConnectorId() string })
	if !ok {
		return errNotGranted
	}
	sources, err := s.sendableSources(ctx, g)
	if err != nil {
		return err
	}
	if !sources[r.GetConnectorId()] {
		return status.Error(codes.NotFound, "API source not found")
	}
	return nil
}

// errSyncsOff refuses a service credential whose Syncs permission is off.
var errSyncsOff = status.Error(codes.PermissionDenied,
	"this key may not sync: an owner or admin turns its Syncs permission on with its grants")

// errSyncStatusOff refuses a service credential whose Sync status permission is off.
var errSyncStatusOff = status.Error(codes.PermissionDenied,
	"this key may not read syncs: an owner or admin turns its Sync status permission on with its grants")

// syncsOn reports whether g's Syncs permission is on, which only a service credential's can be.
func (s *Service) syncsOn(ctx context.Context, g access.Grantee) (bool, error) {
	if g.Principal.Kind != access.PrincipalServiceCredential {
		return false, nil
	}
	on, err := s.deps.DB.ListFoundryAccessSyncsOn(ctx, g.WorkspaceID, []access.Principal{g.Principal})
	if err != nil {
		return false, status.Errorf(codes.Internal, "read the Syncs permission: %v", err)
	}
	return len(on) > 0, nil
}

// syncStatusOn is syncsOn of the Sync status permission.
func (s *Service) syncStatusOn(ctx context.Context, g access.Grantee) (bool, error) {
	if g.Principal.Kind != access.PrincipalServiceCredential {
		return false, nil
	}
	on, err := s.deps.DB.ListFoundryAccessSyncStatusOn(ctx, g.WorkspaceID, []access.Principal{g.Principal})
	if err != nil {
		return false, status.Errorf(codes.Internal, "read the Sync status permission: %v", err)
	}
	return len(on) > 0, nil
}

type unattributedKey struct{}

// unattributed reports a call that reads syncs without who asked for each: one the Sync status
// permission alone admits (admitSyncs).
func unattributed(ctx context.Context) bool {
	only, _ := ctx.Value(unattributedKey{}).(bool)
	return only
}

// admitConnectors admits a grantee's call that lists connectors: one Sources admits, or one whose
// Sync status permission is on. The handler answers what each gives (granteeConnectors).
func (s *Service) admitConnectors(ctx context.Context, g access.Grantee) error {
	if sendsToSources(ctx, g) {
		return nil
	}
	switch on, err := s.syncStatusOn(ctx, g); {
	case err != nil:
		return err
	case !on:
		return errNotGranted
	}
	return nil
}

// admitSyncs checks a grantee's call to a Syncs, SyncRead or SyncStatus method: only a service
// credential's with a permission rule takes on is admitted, and only for a connector its grants cover
// whole (Grants.CoversConnector): the connector it syncs or lists the syncs of (SyncConnector,
// ListConnectorSyncs), or the one whose sync it reads or cancels (GetConnectorSync,
// CancelConnectorSync). Any other is NotFound, as a connector or sync it can't see is. A call Sync
// status alone admits reads no sync's origin (unattributed).
func (s *Service) admitSyncs(ctx context.Context, g access.Grantee, rule access.Rule, req any) (context.Context, error) {
	if g.Principal.Kind != access.PrincipalServiceCredential {
		return nil, errNotGranted
	}
	var on bool
	var err error
	off := errSyncsOff
	if rule == access.SyncStatus {
		off = errSyncStatusOff
	} else if on, err = s.syncsOn(ctx, g); err != nil {
		return nil, err
	}
	if !on && rule != access.Syncs {
		if on, err = s.syncStatusOn(ctx, g); err != nil {
			return nil, err
		}
		ctx = context.WithValue(ctx, unattributedKey{}, true)
	}
	if !on {
		return nil, off
	}
	var connectorID string
	notFound := status.Error(codes.NotFound, "connector not found")
	switch r := req.(type) {
	case *foundryv1.SyncConnectorRequest:
		connectorID = r.GetId()
	case *foundryv1.ListConnectorSyncsRequest:
		connectorID = r.GetConnectorId()
	case *foundryv1.GetConnectorSyncRequest, *foundryv1.CancelConnectorSyncRequest:
		notFound = status.Error(codes.NotFound, "sync not found")
		sync, err := s.deps.DB.GetConnectorSync(ctx, g.WorkspaceID, r.(interface{ GetId() string }).GetId())
		switch {
		case errors.Is(err, foundrystore.ErrNotFound):
			return nil, notFound
		case err != nil:
			return nil, status.Errorf(codes.Internal, "get connector sync: %v", err)
		}
		connectorID = sync.ConnectorID
	default:
		return nil, errNotGranted
	}
	grants, err := s.grantsOf(ctx, g)
	if err != nil {
		return nil, err
	}
	if !grants.CoversConnector(connectorID) {
		return nil, notFound
	}
	return ctx, nil
}

// sendableSources are the ids of the live API sources of g's workspace whose table g's grants cover:
// what a partner app's install lists and sends to.
func (s *Service) sendableSources(ctx context.Context, g access.Grantee) (map[string]bool, error) {
	grants, err := s.grantsOf(ctx, g)
	if err != nil {
		return nil, err
	}
	list, err := s.deps.DB.ListConnectors(ctx, g.WorkspaceID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list connectors: %v", err)
	}
	out := map[string]bool{}
	for _, c := range list {
		if foundrymodel.TakesPieces(c.Kind) && grants.CoversTable(access.TableRef{ConnectorID: c.ID, Table: foundrymodel.EventSourceTable}) {
			out[c.ID] = true
		}
	}
	return out, nil
}

// granteeConnectors are the connectors of list a grantee's call lists: the API sources it sends to
// (sendableSources) as anyone reads them, sources, and, while its Sync status permission is on, the
// others its grants hold in full, held.
func (s *Service) granteeConnectors(ctx context.Context, g access.Grantee, list []*foundrymodel.Connector) (sources, held []*foundrymodel.Connector, err error) {
	sendable := map[string]bool{}
	if sendsToSources(ctx, g) {
		if sendable, err = s.sendableSources(ctx, g); err != nil {
			return nil, nil, err
		}
	}
	statuses, err := s.syncStatusOn(ctx, g)
	if err != nil {
		return nil, nil, err
	}
	grants, err := s.grantsOf(ctx, g)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range list {
		switch {
		case sendable[c.ID]:
			sources = append(sources, c)
		case statuses && grants.CoversConnector(c.ID):
			held = append(held, c)
		}
	}
	return sources, held, nil
}

type sourceReadsKey struct{}

// sourceReads reads grants and what sources share for the call ctx is of,
// once each (authorize gives every call its own); a fresh one for a call
// that never passed authorize.
func (s *Service) sourceReads(ctx context.Context) *sourceaccess.Reads {
	if r, ok := ctx.Value(sourceReadsKey{}).(*sourceaccess.Reads); ok {
		return r
	}
	return sourceaccess.New(s.deps.DB, s.deps.People, time.Now())
}

// grantsOf are what g holds, through itself and its teams, narrowed by what
// each source that reports its permissions shares with it
// (sourceaccess.Reads.Grants): every check of what a grantee reads starts
// here.
func (s *Service) grantsOf(ctx context.Context, g access.Grantee) (access.Grants, error) {
	grants, err := s.sourceReads(ctx).Grants(ctx, g)
	if err != nil {
		return access.Grants{}, status.Errorf(codes.Internal, "read grants: %v", err)
	}
	return grants, nil
}

// principalGrants are targets, held by principal p in workspaceID, as p
// reads them (sourceaccess.Reads.Of), for telling who reads what.
func (s *Service) principalGrants(ctx context.Context, workspaceID string, p access.Principal, targets []access.Target) (access.Grants, error) {
	grants, err := s.sourceReads(ctx).Of(ctx, workspaceID, p, targets)
	if err != nil {
		return access.Grants{}, status.Errorf(codes.Internal, "read grants: %v", err)
	}
	return grants, nil
}

// granteeLoads are the current loads g's grants hold anything of, by ontology:
// of ontologyIDs, or of every live ontology when it names none, less those
// g's limit leaves out. One they hold only some of, or whose sources share
// only some of it with g, is Partial.
func (s *Service) granteeLoads(ctx context.Context, g access.Grantee, ontologyIDs []string) (map[string]foundrymodel.FoundryLoadInputs, error) {
	grants, err := s.grantsOf(ctx, g)
	if err != nil || grants.Empty() {
		return map[string]foundrymodel.FoundryLoadInputs{}, err
	}
	loads, err := s.deps.DB.ListFoundryCurrentLoadInputs(ctx, g.WorkspaceID, ontologyIDs)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read current loads: %v", err)
	}
	held := map[string]foundrymodel.FoundryLoadInputs{}
	for ontologyID, l := range loads {
		switch {
		case !grants.ReadsOntology(ontologyID):
		case grants.Covers(l.Inputs):
			held[ontologyID] = l
		case grants.Reaches(l.Inputs):
			l.Partial = true
			held[ontologyID] = l
		}
	}
	return held, nil
}

// granteePart is what g holds of a load it holds only some of.
func (s *Service) granteePart(ctx context.Context, g access.Grantee, loadID string) (access.Part, error) {
	grants, err := s.grantsOf(ctx, g)
	if err != nil {
		return access.Part{}, err
	}
	holdings, err := s.deps.DB.FoundryLoadHoldings(ctx, g.WorkspaceID, loadID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return access.Part{}, status.Error(codes.NotFound, "load not found")
	}
	if err != nil {
		return access.Part{}, status.Errorf(codes.Internal, "read the load's holdings: %v", err)
	}
	return grants.Part(holdings), nil
}

// granteeVisibility is what a grantee's call sends the agent of a load it holds
// only some of, as JSON, told of told, the subgraphs of the load's version it
// is told of (granteeOntologyTOML): the agent names no other.
func (s *Service) granteeVisibility(ctx context.Context, g access.Grantee, loadID string,
	told []foundrymodel.OntologyVersionSubgraph) (string, error) {
	part, err := s.granteePart(ctx, g, loadID)
	if err != nil {
		return "", err
	}
	visibility := engine.VisibilityOf(part)
	for _, sg := range told {
		visibility.Subgraphs = append(visibility.Subgraphs, sg.Name)
	}
	raw, err := json.Marshal(visibility)
	if err != nil {
		return "", status.Errorf(codes.Internal, "encode visibility: %v", err)
	}
	return string(raw), nil
}
