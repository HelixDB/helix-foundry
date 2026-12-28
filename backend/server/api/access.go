package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/data/sourceaccess"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// maxGrantsPerPrincipal bounds one principal's grants: a workspace's
// connectors' tables and its 20 sets come to far fewer.
const maxGrantsPerPrincipal = 1000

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
// then held to their role's levels (checkRole). A call it admits is
// recorded in the workspace's audit log (audit).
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
		ctx = access.WithCaller(ctx, c)
		return s.audit(ctx, req, info, handler)
	}
	if ctx, err = s.checkRole(ctx, info.FullMethod, req); err != nil {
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
	if rule == access.Syncs {
		return ctx, s.admitSyncs(ctx, g, req)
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

// admitSources checks a grantee's call to a Sources method: only a service credential's whose front
// end lets it write to API sources (Actor.SendsToSources: a partner app's install holding
// foundry.write) is admitted, and a call naming a connector (a send) only to a live API source its
// grants cover, which is NotFound otherwise, as a source it can't see is. A call naming none
// (ListConnectors) is narrowed by its handler (sendableSources).
func (s *Service) admitSources(ctx context.Context, g access.Grantee, req any) error {
	if g.Principal.Kind != access.PrincipalServiceCredential || !actor(ctx).SendsToSources {
		return errNotGranted
	}
	r, ok := req.(interface{ GetConnectorId() string })
	if !ok {
		return nil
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

// admitSyncs checks a grantee's call to a Syncs method: only a service credential's whose Syncs
// permission is on is admitted, and only for a connector its grants cover whole
// (Grants.CoversConnector): the connector it syncs (SyncConnector), or the one whose sync it reads or
// cancels (GetConnectorSync, CancelConnectorSync). Any other is NotFound, as a connector or sync it
// can't see is.
func (s *Service) admitSyncs(ctx context.Context, g access.Grantee, req any) error {
	if g.Principal.Kind != access.PrincipalServiceCredential {
		return errNotGranted
	}
	on, err := s.deps.DB.ListFoundryAccessSyncsOn(ctx, g.WorkspaceID, []access.Principal{g.Principal})
	if err != nil {
		return status.Errorf(codes.Internal, "read the Syncs permission: %v", err)
	}
	if len(on) == 0 {
		return errSyncsOff
	}
	var connectorID string
	notFound := status.Error(codes.NotFound, "connector not found")
	switch r := req.(type) {
	case *foundryv1.SyncConnectorRequest:
		connectorID = r.GetId()
	case *foundryv1.GetConnectorSyncRequest, *foundryv1.CancelConnectorSyncRequest:
		notFound = status.Error(codes.NotFound, "sync not found")
		sync, err := s.deps.DB.GetConnectorSync(ctx, g.WorkspaceID, r.(interface{ GetId() string }).GetId())
		switch {
		case errors.Is(err, foundrystore.ErrNotFound):
			return notFound
		case err != nil:
			return status.Errorf(codes.Internal, "get connector sync: %v", err)
		}
		connectorID = sync.ConnectorID
	default:
		return errNotGranted
	}
	grants, err := s.grantsOf(ctx, g)
	if err != nil {
		return err
	}
	if !grants.CoversConnector(connectorID) {
		return notFound
	}
	return nil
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

// targetsOf are the targets principals' grants give in workspaceID: their
// source grants and what their subgraph grants give at each ontology's
// current load (sourceaccess.Reads.Targets).
func (s *Service) targetsOf(ctx context.Context, workspaceID string, principals []access.Principal) ([]access.Target, error) {
	targets, _, err := s.sourceReads(ctx).Targets(ctx, workspaceID, principals)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read grants: %v", err)
	}
	return targets, nil
}

// granteeLoads are the current loads g's grants hold anything of, by ontology:
// of ontologyIDs, or of every live ontology when it names none. One they hold
// only some of, or whose sources share only some of it with g, is Partial.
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

// ListFoundryAccess returns every grant and, for each live ontology with a
// current load, what it holds and whose own grants cover it. Authz has
// checked the caller manages the workspace's members.
func (s *Service) ListFoundryAccess(ctx context.Context, req *foundryv1.ListFoundryAccessRequest) (*foundryv1.ListFoundryAccessResponse, error) {
	if req.GetWorkspaceId() == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	// Every grant of either kind, and what each subgraph grant gives now.
	snap, err := sourceaccess.ReadSnapshot(ctx, s.deps.DB, req.GetWorkspaceId(), nil)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read grants: %v", err)
	}
	loads, err := s.deps.DB.ListFoundryCurrentLoadInputs(ctx, req.GetWorkspaceId(), nil)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read current loads: %v", err)
	}
	// One read of every ontology's subgraphs, no version's files: those are
	// read only for a load whose version declares subgraphs.
	splits, err := s.deps.DB.ListFoundryOntologySplits(ctx, req.GetWorkspaceId(), slices.Collect(maps.Keys(loads)))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the ontologies' subgraphs: %v", err)
	}
	// Only what a split load's subgraphs give depends on what is live.
	var live sourceaccess.Live
	if slices.ContainsFunc(slices.Collect(maps.Values(splits)), func(o foundrymodel.FoundryOntologySplits) bool { return o.LoadSplit }) {
		if live, err = snap.Live(ctx, s.deps.DB); err != nil {
			return nil, status.Errorf(codes.Internal, "read what is live: %v", err)
		}
	}
	teams, err := s.deps.DB.ListFoundryTeams(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read teams: %v", err)
	}
	restricted, err := s.deps.DB.ListFoundryRestrictedMembers(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read restricted members: %v", err)
	}
	off, err := s.deps.DB.ListFoundryAccessWorkflowsOff(ctx, req.GetWorkspaceId(), nil)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the Usage permission: %v", err)
	}
	on, err := s.deps.DB.ListFoundryAccessSyncsOn(ctx, req.GetWorkspaceId(), nil)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the Syncs permission: %v", err)
	}
	resp := &foundryv1.ListFoundryAccessResponse{RestrictedUserIds: restricted, SubgraphGrants: subgraphGrantsToProto(snap.States()),
		SubgraphGrantsOn: s.deps.Cfg.Foundry.Ontology.SplitSubgraphs}
	for _, p := range off {
		resp.WorkflowsOff = append(resp.WorkflowsOff, principalToProto(p))
	}
	for _, p := range on {
		resp.SyncsOn = append(resp.SyncsOn, principalToProto(p))
	}
	for _, t := range teams {
		resp.Teams = append(resp.Teams, teamToProto(t))
	}
	for _, gr := range snap.Grants() {
		resp.Grants = append(resp.Grants, grantToProto(gr))
	}
	// Each principal reads by its own grants of either kind (a team's
	// members each as themselves): its source grants and what its own
	// subgraph grants give, its teams' left out.
	principals := snap.Principals()
	readAs := map[access.Principal]access.Grants{}
	for _, p := range principals {
		if readAs[p], err = s.principalGrants(ctx, req.GetWorkspaceId(), p, snap.Of(p)); err != nil {
			return nil, err
		}
	}
	for _, ontologyID := range slices.Sorted(maps.Keys(loads)) {
		l := loads[ontologyID]
		split, servable := splits[ontologyID]
		if !servable {
			// Deleted, or its load no longer servable, since its load was read.
			continue
		}
		out := &foundryv1.FoundryOntologyAccess{OntologyId: ontologyID, LoadId: l.LoadID, Inputs: inputsToProto(l.Inputs)}
		for _, p := range principals {
			// A team reads as no one in any source: each member reads as themselves.
			switch grants := readAs[p]; {
			case grants.Covers(l.Inputs):
				out.Readers = append(out.Readers, principalToProto(p))
			case grants.Reaches(l.Inputs):
				out.PartialReaders = append(out.PartialReaders, principalToProto(p))
			}
		}
		if err := s.ontologySubgraphAccess(ctx, req.GetWorkspaceId(), live, l, split, out); err != nil {
			return nil, err
		}
		resp.Ontologies = append(resp.Ontologies, out)
	}
	return resp, nil
}

// SetFoundryAccessGrants replaces a principal's grants, and sets its Workflows
// and Syncs permissions when the request names them; only a service credential
// may have Syncs on. Authz has checked the caller manages the workspace's
// members.
func (s *Service) SetFoundryAccessGrants(ctx context.Context, req *foundryv1.SetFoundryAccessGrantsRequest) (*foundryv1.SetFoundryAccessGrantsResponse, error) {
	if req.GetWorkspaceId() == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	principal, err := principalFromProto(req.GetPrincipal())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if req.GetSyncs() && principal.Kind != access.PrincipalServiceCredential {
		return nil, status.Error(codes.InvalidArgument, "only a service credential may have the Syncs permission")
	}
	if len(req.GetTargets()) > maxGrantsPerPrincipal {
		return nil, status.Errorf(codes.InvalidArgument, "a principal holds at most %d grants", maxGrantsPerPrincipal)
	}
	var targets []access.Target
	for _, t := range req.GetTargets() {
		target, err := access.ParseTarget(targetKindNames[t.GetKind()], t.GetConnectorId(), t.GetTable(), t.GetDocumentSetId())
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		if !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
	}
	// Subgraph grants, when the save names them: absent leaves them as they
	// are, so a site that knows none never takes them away.
	var refs []foundrymodel.SubgraphRef
	if req.SubgraphGrants != nil {
		if refs, err = subgraphRefsOf(req.GetSubgraphGrants().GetRefs()); err != nil {
			return nil, err
		}
	}
	// Only what's new has to confine them: taking some away is always allowed,
	// also from someone given raw access since.
	var synced bool
	held, err := s.deps.DB.ListFoundryAccessGrants(ctx, req.GetWorkspaceId(), []access.Principal{principal})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read grants: %v", err)
	}
	heldTargets := make([]access.Target, len(held))
	for i, g := range held {
		heldTargets[i] = g.Target
	}
	heldRefs, err := s.deps.DB.ListFoundryAccessSubgraphGrants(ctx, req.GetWorkspaceId(), []access.Principal{principal})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read subgraph grants: %v", err)
	}
	newRefs := slices.DeleteFunc(slices.Clone(refs), func(r foundrymodel.SubgraphRef) bool {
		return slices.ContainsFunc(heldRefs, func(g foundrymodel.FoundryAccessSubgraphGrant) bool { return g.Ref == r })
	})
	// A new ref is checked now, before the transaction: a version made
	// current in between can leave it of a subgraph the load lacks, which
	// gives nothing (NOT_IN_VERSION) until a version declaring it is.
	if err := s.checkNewSubgraphRefs(ctx, req.GetWorkspaceId(), newRefs); err != nil {
		return nil, err
	}
	covered := access.NewGrants(heldTargets)
	// A target the held grants already give (a table of a granted connector,
	// anything but People enrichment under a workspace grant) is nothing new.
	if len(newRefs) > 0 || slices.ContainsFunc(targets, func(t access.Target) bool { return !covered.Holds([]access.Target{t}) }) {
		if synced, err = s.checkGrantee(ctx, req.GetWorkspaceId(), principal); err != nil {
			return nil, err
		}
	}
	err = s.deps.DB.WithTx(ctx, func(tx foundrystore.Store) error {
		if synced {
			// Under the workspace's lock, which a sync takes too, so whom the
			// team leaves out is read from the members its grants restrict.
			if err := tx.LeaveOutFoundryTeamMembers(ctx, req.GetWorkspaceId(), principal.ID, nil); err != nil {
				return err
			}
			teams, err := tx.ListFoundryTeams(ctx, req.GetWorkspaceId())
			if err != nil {
				return err
			}
			if i := slices.IndexFunc(teams, func(t foundrymodel.FoundryTeam) bool { return t.ID == principal.ID }); i >= 0 {
				leaveOut, err := s.unconfinable(ctx, req.GetWorkspaceId(), teams[i].MemberUserIDs)
				if err != nil {
					return err
				}
				if err := tx.LeaveOutFoundryTeamMembers(ctx, req.GetWorkspaceId(), principal.ID, leaveOut); err != nil {
					return err
				}
			}
		}
		if req.Workflows != nil {
			if err := tx.SetFoundryAccessWorkflows(ctx, req.GetWorkspaceId(), principal, req.GetWorkflows(), byUser(ctx)); err != nil {
				return err
			}
		}
		if req.Syncs != nil {
			if err := tx.SetFoundryAccessSyncs(ctx, req.GetWorkspaceId(), principal, req.GetSyncs(), byUser(ctx)); err != nil {
				return err
			}
		}
		if err := tx.SetFoundryAccessGrants(ctx, req.GetWorkspaceId(), principal, targets, byUser(ctx)); err != nil {
			return err
		}
		if req.SubgraphGrants == nil {
			return nil
		}
		return tx.SetFoundryAccessSubgraphGrants(ctx, req.GetWorkspaceId(), principal, refs, byUser(ctx))
	})
	switch {
	case errors.Is(err, foundrystore.ErrOntologyNotFound):
		return nil, status.Error(codes.NotFound, ontologyGoneWords)
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "a connector or document set to grant is not in the workspace")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "set grants: %v", err)
	}
	grants, err := s.deps.DB.ListFoundryAccessGrants(ctx, req.GetWorkspaceId(), []access.Principal{principal})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read grants: %v", err)
	}
	off, err := s.deps.DB.ListFoundryAccessWorkflowsOff(ctx, req.GetWorkspaceId(), []access.Principal{principal})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the Usage permission: %v", err)
	}
	on, err := s.deps.DB.ListFoundryAccessSyncsOn(ctx, req.GetWorkspaceId(), []access.Principal{principal})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the Syncs permission: %v", err)
	}
	subgraphGrants, err := s.subgraphGrantsOf(ctx, req.GetWorkspaceId(), principal)
	if err != nil {
		return nil, err
	}
	resp := &foundryv1.SetFoundryAccessGrantsResponse{Workflows: len(off) == 0, Syncs: len(on) > 0, SubgraphGrants: subgraphGrants}
	for _, gr := range grants {
		resp.Grants = append(resp.Grants, grantToProto(gr))
	}
	return resp, nil
}

// checkGrantee refuses grants for a user who isn't a member of the workspace or
// a team it doesn't have, who would hold them on joining, or as a team by that
// name. A service credential is the host's to tell: one of another workspace
// holds nothing, its calls being refused there. A synced team's members are
// its directory group's, which the workspace can't take off it, so instead of
// refusing it, the team leaves out those its grants can't confine (synced:
// the caller works out whom under the workspace's lock).
func (s *Service) checkGrantee(ctx context.Context, workspaceID string, principal access.Principal) (synced bool, err error) {
	switch principal.Kind {
	case access.PrincipalUser:
		if s.deps.People == nil {
			return false, nil
		}
		return false, s.restrictable(ctx, workspaceID, principal.ID)
	case access.PrincipalTeam:
		teams, err := s.deps.DB.ListFoundryTeams(ctx, workspaceID)
		if err != nil {
			return false, status.Errorf(codes.Internal, "read teams: %v", err)
		}
		i := slices.IndexFunc(teams, func(t foundrymodel.FoundryTeam) bool { return t.ID == principal.ID })
		if i < 0 {
			return false, status.Error(codes.NotFound, "the workspace has no such team")
		}
		if teams[i].Directory != nil {
			return true, nil
		}
		return false, s.teamRestrictable(ctx, workspaceID, teams[i].MemberUserIDs)
	}
	return false, nil
}

// GetMyFoundryAccess says what the caller reads through grants: as a
// grantee, or as the host's caller holding grants of its own (a member the
// front end sends on as a grantee where its own permissions fall short).
func (s *Service) GetMyFoundryAccess(ctx context.Context, req *foundryv1.GetMyFoundryAccessRequest) (*foundryv1.GetMyFoundryAccessResponse, error) {
	if req.GetWorkspaceId() == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	var g access.Grantee
	grantee := false
	switch c := access.CallerFrom(ctx).(type) {
	case access.Reader:
		return s.readerAccess(ctx, c)
	case access.Grantee:
		g, grantee = c, true
	default:
		a := actor(ctx)
		switch {
		case a.UserID != "":
			teams, err := s.deps.DB.FoundryTeamsOf(ctx, req.GetWorkspaceId(), a.UserID)
			if err != nil {
				return nil, status.Errorf(codes.Internal, "read teams: %v", err)
			}
			g = access.Grantee{WorkspaceID: req.GetWorkspaceId(), Principal: access.Principal{Kind: access.PrincipalUser, ID: a.UserID}, Teams: teams}
		case a.ServiceCredentialID != "":
			// The host's own key, asking for discovery: the bot says what
			// it reads as itself.
			reader, ok, err := s.readerOf(ctx, req.GetWorkspaceId(), a.ServiceCredentialID)
			switch {
			case err != nil:
				return nil, err
			case ok:
				return s.readerAccess(ctx, reader)
			}
			g = access.Grantee{WorkspaceID: req.GetWorkspaceId(), Principal: access.Principal{Kind: access.PrincipalServiceCredential, ID: a.ServiceCredentialID}}
		default:
			return &foundryv1.GetMyFoundryAccessResponse{Workflows: true}, nil
		}
	}
	grants, err := s.grantsOf(ctx, g)
	if err != nil {
		return nil, err
	}
	// Its subgraph grants count as grants even while they give nothing.
	_, states, err := s.sourceReads(ctx).Targets(ctx, g.WorkspaceID, g.Principals())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read grants: %v", err)
	}
	loads, err := s.granteeLoads(ctx, g, nil)
	if err != nil {
		return nil, err
	}
	workflows := true
	if grantee {
		if workflows, err = s.workflowsOn(ctx, g); err != nil {
			return nil, err
		}
	}
	resp := &foundryv1.GetMyFoundryAccessResponse{Grantee: grantee, HasGrants: !grants.Empty() || len(states) > 0,
		OntologyIds: slices.Sorted(maps.Keys(loads)), Workflows: workflows}
	if grantee {
		// Its own and its teams', each with its principal: never another's.
		resp.SubgraphGrants = subgraphGrantsToProto(states)
		for _, item := range grants.VisibleItems() {
			resp.SourceItems = append(resp.SourceItems, &foundryv1.FoundrySourceItem{ConnectorId: item.ConnectorID, ItemKey: item.Item})
		}
	}
	for _, id := range resp.OntologyIds {
		if loads[id].Partial {
			resp.PartialOntologyIds = append(resp.PartialOntologyIds, id)
		}
	}
	return resp, nil
}

// readerAccess is what r reads: the whole workspace, so every live ontology
// with a current load, and no workflow (access.ReaderAdmits).
func (s *Service) readerAccess(ctx context.Context, r access.Reader) (*foundryv1.GetMyFoundryAccessResponse, error) {
	loads, err := s.deps.DB.ListFoundryCurrentLoadInputs(ctx, r.WorkspaceID, nil)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read current loads: %v", err)
	}
	return &foundryv1.GetMyFoundryAccessResponse{ReadsWorkspace: true, OntologyIds: slices.Sorted(maps.Keys(loads))}, nil
}

// PreviewFoundryAccessChange returns each principal whose own grants cover
// an ontology's current load now and wouldn't after the change, each
// subgraph grant that would stop applying, and each that would give more
// (whoever may make a version current widens what a subgraph grant gives,
// workspace-wide, so the site warns of it). A principal's grants are its
// source grants and what its own subgraph grants give, now and as the
// change would leave them: a version made current reads its subgraphs, a
// table file moved is read in its new set, a connector deleted gives
// nothing. Authz has checked the caller may read the workspace.
func (s *Service) PreviewFoundryAccessChange(ctx context.Context, req *foundryv1.PreviewFoundryAccessChangeRequest) (*foundryv1.PreviewFoundryAccessChangeResponse, error) {
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	snap, err := sourceaccess.ReadSnapshot(ctx, s.deps.DB, ws, nil)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read grants: %v", err)
	}
	if len(snap.Grants()) == 0 && len(snap.States()) == 0 {
		return &foundryv1.PreviewFoundryAccessChangeResponse{}, nil
	}
	loads, err := s.deps.DB.ListFoundryCurrentLoadInputs(ctx, ws, nil)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read current loads: %v", err)
	}
	before := map[string]access.Inputs{}
	for ontologyID, l := range loads {
		before[ontologyID] = l.Inputs
	}
	// after is what the change makes an ontology's current load hold; one
	// it doesn't name holds what it holds now.
	after := map[string]access.Inputs{}
	var next *sourceaccess.Snapshot
	// deleted is the connector the change deletes, if it does.
	var deleted string
	switch change := req.GetChange().GetChange().(type) {
	case *foundryv1.FoundryAccessChange_LoadVersion_:
		ontologyID, versionID := change.LoadVersion.GetOntologyId(), change.LoadVersion.GetVersionId()
		in, err := s.versionInputs(ctx, ws, ontologyID, versionID)
		if err != nil {
			return nil, err
		}
		after[ontologyID] = in
		if next, err = snap.WithVersion(ctx, s.deps.DB, ontologyID, versionID); err != nil {
			return nil, status.Errorf(codes.Internal, "read the version's subgraphs: %v", err)
		}
	case *foundryv1.FoundryAccessChange_DeleteConnector:
		connector, err := s.deps.DB.GetConnector(ctx, ws, change.DeleteConnector)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return nil, status.Error(codes.NotFound, "connector not found")
		}
		if err != nil {
			return nil, status.Errorf(codes.Internal, "get connector: %v", err)
		}
		sets, err := s.deps.DB.ListFoundryDocumentSets(ctx, ws)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "list sets: %v", err)
		}
		var owned []string
		for _, set := range sets {
			if set.Owner != nil && set.Owner.ConnectorID == connector.ID {
				owned = append(owned, set.ID)
			}
		}
		// Deleting a connector deletes its grants and its sets' grants, and
		// no subgraph reads them after.
		next = snap.WithoutConnector(connector.ID, owned)
		// No grant left (a workspace's) gives any of its tables and sets.
		deleted = connector.ID
	case *foundryv1.FoundryAccessChange_MoveDocument_:
		set, err := s.deps.DB.GetFoundryDocumentSet(ctx, ws, change.MoveDocument.GetDocumentSetId())
		if errors.Is(err, foundrystore.ErrNotFound) {
			return nil, status.Error(codes.NotFound, "document set not found")
		}
		if err != nil {
			return nil, status.Errorf(codes.Internal, "get set: %v", err)
		}
		holding, err := s.deps.DB.ListFoundryOntologiesHoldingDocument(ctx, ws, change.MoveDocument.GetDocumentId())
		if err != nil {
			return nil, status.Errorf(codes.Internal, "find loads holding the document: %v", err)
		}
		// The document's old set may stay for its others; only the new one can
		// take a load away.
		moved := access.SetRef{SetID: set.ID}
		if set.Owner != nil {
			moved.ConnectorID = set.Owner.ConnectorID
		}
		for _, ontologyID := range holding {
			in := before[ontologyID]
			in.Sets = append(slices.Clone(in.Sets), moved)
			after[ontologyID] = in
		}
		// A table file a subgraph maps is read in its new set.
		next = snap.WithMove(change.MoveDocument.GetDocumentId(), set.ID)
	default:
		return nil, status.Error(codes.InvalidArgument, "name a change")
	}
	principals := snap.Principals()
	type readAs struct{ then, next access.Grants }
	narrowed := map[access.Principal]readAs{}
	for _, p := range principals {
		then, err := s.principalGrants(ctx, ws, p, snap.Of(p))
		if err != nil {
			return nil, err
		}
		later, err := s.principalGrants(ctx, ws, p, next.Of(p))
		if err != nil {
			return nil, err
		}
		if deleted != "" {
			later = later.WithoutConnector(deleted)
		}
		narrowed[p] = readAs{then, later}
	}
	// nowOf is what ontologyID's current load holds after the change.
	nowOf := func(ontologyID string) access.Inputs {
		if in, ok := after[ontologyID]; ok {
			return in
		}
		return before[ontologyID]
	}
	resp := &foundryv1.PreviewFoundryAccessChangeResponse{}
	// Every ontology's, not only the one the change names: a table one
	// version stops giving through a subgraph is granted workspace-wide, so
	// another ontology that reads it may be what is lost.
	for _, ontologyID := range slices.Sorted(maps.Keys(before)) {
		was, now := before[ontologyID], nowOf(ontologyID)
		for _, p := range principals {
			// Whoever read it whole and no longer would, and whoever read part of it and would read none.
			then, later := narrowed[p].then, narrowed[p].next
			if then.Covers(was) && !later.Covers(now) || then.Reaches(was) && !later.Reaches(now) {
				resp.Losses = append(resp.Losses, &foundryv1.FoundryAccessLoss{Principal: principalToProto(p), OntologyId: ontologyID,
					KeepsPart: later.Reaches(now)})
			}
		}
	}
	for _, g := range snap.Stops(next) {
		resp.Losses = append(resp.Losses, &foundryv1.FoundryAccessLoss{Principal: principalToProto(g.Principal), OntologyId: g.Ref.OntologyID,
			KeepsPart: narrowed[g.Principal].next.Reaches(nowOf(g.Ref.OntologyID)), Subgraph: subgraphRefToProto(g.Ref)})
	}
	for _, gain := range snap.Gains(next) {
		out := &foundryv1.FoundryAccessGain{Principal: principalToProto(gain.Grant.Principal), Subgraph: subgraphRefToProto(gain.Grant.Ref)}
		for _, t := range gain.Added {
			out.Added = append(out.Added, targetToProto(t))
		}
		resp.Gains = append(resp.Gains, out)
	}
	return resp, nil
}

// versionInputs is what a new load of the ontology's version would hold.
func (s *Service) versionInputs(ctx context.Context, workspaceID, ontologyID, versionID string) (access.Inputs, error) {
	if _, err := s.liveFoundryOntology(ctx, workspaceID, ontologyID); err != nil {
		return access.Inputs{}, err
	}
	in, err := s.deps.DB.FoundryVersionInputs(ctx, workspaceID, ontologyID, versionID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return access.Inputs{}, status.Error(codes.NotFound, "version not found")
	}
	if err != nil {
		return access.Inputs{}, status.Errorf(codes.Internal, "read the version's inputs: %v", err)
	}
	version, err := s.loadOntologyVersion(ctx, ontologyID, versionID)
	if err != nil {
		return access.Inputs{}, err
	}
	var def engine.Definition
	if json.Unmarshal(version.Definition, &def) == nil {
		item, err := engine.ParseEnrichments(def.MappingsTOML)
		in.Enrichment = err != nil || item != nil // a load fails on mappings it can't read; say it would enrich
	}
	return in, nil
}

var principalKindToProto = map[access.PrincipalKind]foundryv1.FoundryPrincipal_Kind{
	access.PrincipalUser:              foundryv1.FoundryPrincipal_KIND_USER,
	access.PrincipalServiceCredential: foundryv1.FoundryPrincipal_KIND_SERVICE_CREDENTIAL,
	access.PrincipalTeam:              foundryv1.FoundryPrincipal_KIND_TEAM,
}

var targetKindToProto = map[access.TargetKind]foundryv1.FoundryAccessTarget_Kind{
	access.TargetConnector:   foundryv1.FoundryAccessTarget_KIND_CONNECTOR,
	access.TargetTable:       foundryv1.FoundryAccessTarget_KIND_TABLE,
	access.TargetDocumentSet: foundryv1.FoundryAccessTarget_KIND_DOCUMENT_SET,
	access.TargetEnrichment:  foundryv1.FoundryAccessTarget_KIND_ENRICHMENT,
	access.TargetWorkspace:   foundryv1.FoundryAccessTarget_KIND_WORKSPACE,
}

// targetKindNames are the proto's kinds by the names ParseTarget reads; an
// unknown kind is "", which it refuses.
var targetKindNames = func() map[foundryv1.FoundryAccessTarget_Kind]string {
	out := map[foundryv1.FoundryAccessTarget_Kind]string{}
	for k, p := range targetKindToProto {
		out[p] = k.String()
	}
	return out
}()

func principalToProto(p access.Principal) *foundryv1.FoundryPrincipal {
	return &foundryv1.FoundryPrincipal{Kind: principalKindToProto[p.Kind], Id: p.ID}
}

func principalFromProto(p *foundryv1.FoundryPrincipal) (access.Principal, error) {
	for k, kind := range principalKindToProto {
		if kind == p.GetKind() && p.GetId() != "" {
			return access.Principal{Kind: k, ID: p.GetId()}, nil
		}
	}
	return access.Principal{}, errors.New("name a principal: a user, a service credential or a team, and its id")
}

func grantToProto(gr foundrymodel.FoundryAccessGrant) *foundryv1.FoundryAccessGrant {
	out := &foundryv1.FoundryAccessGrant{Id: gr.ID, Principal: principalToProto(gr.Principal), CreatedAt: timestamppb.New(gr.CreatedAt),
		Target: targetToProto(gr.Target)}
	if gr.CreatedByUserID != nil {
		out.CreatedByUserId = *gr.CreatedByUserID
	}
	return out
}

func inputsToProto(in access.Inputs) *foundryv1.FoundryLoadAccessInputs {
	in.Uncoverable = in.Uncoverable || in.Unknown
	out := &foundryv1.FoundryLoadAccessInputs{Enrichment: in.Enrichment, Uncoverable: in.Uncoverable}
	for _, t := range in.Tables {
		out.Tables = append(out.Tables, &foundryv1.FoundryLoadAccessInputs_Table{ConnectorId: t.ConnectorID, Table: t.Table})
	}
	for _, set := range in.Sets {
		out.DocumentSets = append(out.DocumentSets, &foundryv1.FoundryLoadAccessInputs_DocumentSet{DocumentSetId: set.SetID, ConnectorId: set.ConnectorID})
	}
	for _, set := range in.DecisionSets {
		if !slices.Contains(in.Sets, set) {
			out.DocumentSets = append(out.DocumentSets, &foundryv1.FoundryLoadAccessInputs_DocumentSet{DocumentSetId: set.SetID, ConnectorId: set.ConnectorID})
		}
	}
	return out
}
