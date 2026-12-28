package api

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/data/sourceaccess"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// access_subgraphs.go is the access API's subgraph grants: a principal
// given one named subgraph of an ontology reads, at each call, what that
// subgraph reads in the version of the ontology's current load
// (sourceaccess.Snapshot). Their rows are listed raw; every check of what a
// grantee reads takes the expansion.

// maxSubgraphGrantsPerPrincipal is how many subgraph grants one principal
// holds.
const maxSubgraphGrantsPerPrincipal = 100

// The subgraph grant refusals, word for word.
const (
	subgraphNameWords    = "subgraph names are lowercase letters, digits and underscores"
	subgraphCapWords     = "a principal holds at most 100 subgraph grants"
	subgraphTwiceWords   = "each subgraph is granted once"
	subgraphOntologyWord = "name the ontology of each subgraph grant"
	ontologyGoneWords    = "the ontology was not found"
	subgraphSplitOff     = "granting subgraphs is off in this deployment"
)

// subgraphRefsOf are the refs a save names: each of an ontology, its name
// a subgraph name (foundrymodel.ValidSubgraphName), each once and at most
// maxSubgraphGrantsPerPrincipal of them; INVALID_ARGUMENT otherwise.
func subgraphRefsOf(sent []*foundryv1.FoundrySubgraphRef) ([]foundrymodel.SubgraphRef, error) {
	if len(sent) > maxSubgraphGrantsPerPrincipal {
		return nil, status.Error(codes.InvalidArgument, subgraphCapWords)
	}
	refs := make([]foundrymodel.SubgraphRef, 0, len(sent))
	for _, r := range sent {
		ref := foundrymodel.SubgraphRef{OntologyID: r.GetOntologyId(), Subgraph: r.GetSubgraph()}
		switch {
		case ref.OntologyID == "":
			return nil, status.Error(codes.InvalidArgument, subgraphOntologyWord)
		case !foundrymodel.ValidSubgraphName(ref.Subgraph):
			return nil, status.Error(codes.InvalidArgument, subgraphNameWords)
		case slices.Contains(refs, ref):
			return nil, status.Error(codes.InvalidArgument, subgraphTwiceWords)
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// checkNewSubgraphRefs refuses a save adding refs, those the principal
// doesn't hold yet: where granting by subgraph is off
// (FOUNDRY_SUBGRAPH_SPLIT_OFF), of an ontology that isn't live in the
// workspace (NOT_FOUND), and of a subgraph its current load's version
// doesn't declare, or with no current load (FOUNDRY_SUBGRAPH_NOT_LOADED).
// Refs it holds are never checked again: a grant kept across an
// un-partition, or once the flag is off, stays as it is.
func (s *Service) checkNewSubgraphRefs(ctx context.Context, workspaceID string, refs []foundrymodel.SubgraphRef) error {
	if len(refs) == 0 {
		return nil
	}
	if !s.deps.Cfg.Foundry.Ontology.SplitSubgraphs {
		return foundryPrecondition(workspaceID, "FOUNDRY_SUBGRAPH_SPLIT_OFF", subgraphSplitOff)
	}
	var ontologies []string
	for _, r := range refs {
		if !slices.Contains(ontologies, r.OntologyID) {
			ontologies = append(ontologies, r.OntologyID)
		}
	}
	for _, id := range ontologies {
		o, err := s.deps.DB.GetFoundryOntology(ctx, workspaceID, id)
		switch {
		case errors.Is(err, foundrystore.ErrNotFound) || err == nil && o.DeletedAt != nil:
			return status.Error(codes.NotFound, ontologyGoneWords)
		case err != nil:
			return status.Errorf(codes.Internal, "get ontology: %v", err)
		}
	}
	current, err := s.deps.DB.ListFoundryCurrentLoadVersions(ctx, workspaceID, ontologies)
	if err != nil {
		return status.Errorf(codes.Internal, "read current loads: %v", err)
	}
	declared := map[string][]string{}
	for _, r := range refs {
		notLoaded := foundryPrecondition(workspaceID, "FOUNDRY_SUBGRAPH_NOT_LOADED",
			fmt.Sprintf("the ontology's current load has no subgraph %q", r.Subgraph))
		versionID, ok := current[r.OntologyID]
		if !ok {
			return notLoaded
		}
		names, ok := declared[r.OntologyID]
		if !ok {
			subgraphs, err := s.deps.DB.GetOntologyVersionSubgraphs(ctx, r.OntologyID, versionID)
			if err != nil {
				return status.Errorf(codes.Internal, "get the current load's version's subgraphs: %v", err)
			}
			for _, sg := range subgraphs {
				names = append(names, sg.Name)
			}
			declared[r.OntologyID] = names
		}
		if !slices.Contains(names, r.Subgraph) {
			return notLoaded
		}
	}
	return nil
}

// subgraphGrantsOf are principal's subgraph grants in workspaceID as they
// read now.
func (s *Service) subgraphGrantsOf(ctx context.Context, workspaceID string, principal access.Principal) ([]*foundryv1.FoundrySubgraphGrant, error) {
	snap, err := sourceaccess.ReadSnapshot(ctx, s.deps.DB, workspaceID, []access.Principal{principal})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read grants: %v", err)
	}
	return subgraphGrantsToProto(snap.States()), nil
}

// ontologySubgraphAccess fills out, an ontology's current load as grants
// see it, with its subgraphs as a grant of each reads them at the load's
// version (none for a version that declares none, or whose subgraphs can't
// be read), what is deleted since given to none, whether that version
// enriches people, and, when the ontology's
// current version declares subgraphs and the load isn't at it, that
// version's label. split says which: a version is read only when the load's
// declares subgraphs, so a page of unsplit ontologies reads no definition.
func (s *Service) ontologySubgraphAccess(ctx context.Context, workspaceID string, live sourceaccess.Live, l foundrymodel.FoundryLoadInputs,
	split foundrymodel.FoundryOntologySplits, out *foundryv1.FoundryOntologyAccess) error {
	if split.SplitVersion > 0 {
		label := fmt.Sprintf("v%d", split.SplitVersion)
		out.SplitVersion = &label
	}
	if !split.LoadSplit {
		return nil
	}
	v, err := sourceaccess.VersionClaims(ctx, s.deps.DB, live, workspaceID, out.GetOntologyId(), l.VersionID)
	switch {
	case errors.Is(err, sourceaccess.ErrSubgraphsUnreadable):
	case err != nil:
		return status.Errorf(codes.Internal, "read the current load's subgraphs: %v", err)
	default:
		out.Subgraphs = versionSubgraphAccess(v)
		out.EnrichesPeople = v.Enriches
	}
	return nil
}

// versionSubgraphAccess are v's subgraphs, in name order, each with what
// it reads alone and what it reads with others.
func versionSubgraphAccess(v sourceaccess.Version) []*foundryv1.FoundryOntologySubgraphAccess {
	if v.Members == nil {
		return nil
	}
	members := v.Members.Members()
	names := make([]string, len(members))
	for i, m := range members {
		names[i] = m.Name
	}
	// Every target any of them reads, in a stable order.
	claimed := v.Claims.Expand(access.Subgraphs(names...))
	out := make([]*foundryv1.FoundryOntologySubgraphAccess, len(members))
	for i, m := range members {
		sg := &foundryv1.FoundryOntologySubgraphAccess{Name: m.Name, Uses: m.Uses, Types: m.Types}
		if j := slices.IndexFunc(v.Subgraphs, func(s foundrymodel.OntologyVersionSubgraph) bool { return s.Name == m.Name }); j >= 0 {
			sg.Description = v.Subgraphs[j].Description
		}
		for _, t := range claimed {
			by := v.Claims.By[t]
			switch {
			case !by.Has(m.Name):
			case len(by) == 1:
				sg.Targets = append(sg.Targets, targetToProto(t))
			default:
				sg.Shared = append(sg.Shared, &foundryv1.FoundrySharedSource{Target: targetToProto(t), Subgraphs: by.Names()})
			}
		}
		out[i] = sg
	}
	return out
}

// granteeSubgraphs are those of subgraphs, the subgraphs of the version
// ontologyID's current load is read at, that states, a grantee's own and
// its teams' subgraph grants, give anything of: the subgraphs a grantee
// holding part of a load is told of. A grantee with no subgraph grant of
// the ontology is told of none, since a subgraph's name and description
// may be of what is withheld. A grant of billing alone, active, of a
// version declaring billing and core tells billing alone.
func granteeSubgraphs(ontologyID string, subgraphs []foundrymodel.OntologyVersionSubgraph,
	states []sourceaccess.SubgraphGrantState) []foundrymodel.OntologyVersionSubgraph {
	held := sourceaccess.HeldSubgraphs(ontologyID, states)
	return slices.DeleteFunc(slices.Clone(subgraphs), func(sg foundrymodel.OntologyVersionSubgraph) bool { return !held.Has(sg.Name) })
}

// granteeVersionSubgraphs are the subgraphs of versionID, the version of
// ontologyID's current load, that the call's grantee is told of
// (granteeSubgraphs).
func (s *Service) granteeVersionSubgraphs(ctx context.Context, ontologyID string,
	subgraphs []foundrymodel.OntologyVersionSubgraph) ([]foundrymodel.OntologyVersionSubgraph, error) {
	g, ok := access.GranteeFrom(ctx)
	if !ok || len(subgraphs) == 0 {
		return nil, nil
	}
	_, states, err := s.sourceReads(ctx).Targets(ctx, g.WorkspaceID, g.Principals())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read grants: %v", err)
	}
	return granteeSubgraphs(ontologyID, subgraphs, states), nil
}

// granteeOntologyTOML is ontologyTOML, of v, the version of the current load
// the call's grantee holds part of, as the agent is given it for that
// grantee, and the subgraphs of v the grantee is told of
// (granteeVersionSubgraphs). Told of none, it is v whole, its subgraphs
// taken out (engine.WithoutSubgraphs), as the ask worker asks it: no
// read, view or answer of the agent then names one, the projected
// ontology.toml included, since a subgraph's name and description may be of
// what is withheld. Told of some, the call's visibility names them
// (granteeVisibility), and the agent names no other: holding what shows
// another (core's tables, through grants of their sources), it reads the
// version whole for that grantee.
func (s *Service) granteeOntologyTOML(ctx context.Context, ontologyID string, v *foundrymodel.OntologyVersion,
	ontologyTOML string) (string, []foundrymodel.OntologyVersionSubgraph, error) {
	told, err := s.granteeVersionSubgraphs(ctx, ontologyID, v.Subgraphs)
	if err != nil || len(told) > 0 || len(v.Subgraphs) == 0 {
		return ontologyTOML, told, err
	}
	whole, err := engine.WithoutSubgraphs(ontologyTOML)
	if err != nil {
		return "", nil, status.Errorf(codes.Internal, "the load's version %s doesn't read: %v", v.ID, err)
	}
	return whole, nil, nil
}

// subgraphStateToProto is state as the API answers it, with how many
// sources are gone for one that applies in part.
func subgraphStateToProto(state access.SubgraphState) (foundryv1.FoundrySubgraphGrantState, int32) {
	switch st := state.(type) {
	case access.SubgraphActive:
		return foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE, 0
	case access.SubgraphUnresolved:
		return foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED, int32(st.Sources)
	case access.SubgraphNoCurrentLoad:
		return foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_NO_CURRENT_LOAD, 0
	case access.SubgraphNotInVersion:
		return foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION, 0
	case access.SubgraphUnreadable:
		return foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_UNREADABLE, 0
	}
	panic(fmt.Sprintf("unknown subgraph grant state %T", state))
}

func subgraphGrantsToProto(states []sourceaccess.SubgraphGrantState) []*foundryv1.FoundrySubgraphGrant {
	out := make([]*foundryv1.FoundrySubgraphGrant, len(states))
	for i, st := range states {
		g := st.Grant
		state, gone := subgraphStateToProto(st.State)
		out[i] = &foundryv1.FoundrySubgraphGrant{Id: g.ID, Principal: principalToProto(g.Principal), OntologyId: g.Ref.OntologyID,
			Subgraph: g.Ref.Subgraph, CreatedByUserId: g.CreatedByUserID, CreatedAt: timestamppb.New(g.CreatedAt), State: state,
			UnresolvedSources: gone}
	}
	return out
}

func subgraphRefToProto(r foundrymodel.SubgraphRef) *foundryv1.FoundrySubgraphRef {
	return &foundryv1.FoundrySubgraphRef{OntologyId: r.OntologyID, Subgraph: r.Subgraph}
}

func targetToProto(t access.Target) *foundryv1.FoundryAccessTarget {
	return &foundryv1.FoundryAccessTarget{Kind: targetKindToProto[t.Kind()], ConnectorId: t.ConnectorID(), Table: t.Table(),
		DocumentSetId: t.DocumentSetID()}
}
