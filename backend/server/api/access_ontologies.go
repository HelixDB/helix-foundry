package api

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// maxOntologiesPerLimit bounds the ontologies one limit names.
const maxOntologiesPerLimit = 200

// checkOntologyLimit refuses a limit that says nothing, and one that would
// limit no one: a team's (its members are limited each as themselves), one of
// a member who isn't restricted, holding no source after the save either
// (sources), and one of a Slack bot that reads the whole workspace. Lifting a
// limit is always allowed.
func (s *Service) checkOntologyLimit(ctx context.Context, workspaceID string, principal access.Principal, limit *foundryv1.FoundryOntologyLimit,
	sources bool) error {
	if limit == nil {
		return nil
	}
	if limit.GetLimit() == nil {
		return status.Error(codes.InvalidArgument, "ontology_limit must say none or only")
	}
	only := limit.GetOnly()
	if only == nil {
		return nil
	}
	if len(only.GetOntologyIds()) > maxOntologiesPerLimit {
		return status.Errorf(codes.InvalidArgument, "a limit names at most %d ontologies", maxOntologiesPerLimit)
	}
	switch principal.Kind {
	case access.PrincipalUser:
		restricted, err := s.deps.DB.IsFoundryMemberRestricted(ctx, workspaceID, principal.ID)
		if err != nil {
			return status.Errorf(codes.Internal, "read restrictions: %v", err)
		}
		if !restricted && !sources {
			return status.Error(codes.FailedPrecondition, "this member isn't restricted, so a limit would change nothing: restrict them or give them sources first")
		}
		return nil
	case access.PrincipalServiceCredential:
		_, whole, err := s.readerOf(ctx, workspaceID, principal.ID)
		if err != nil {
			return err
		}
		if whole {
			return status.Error(codes.FailedPrecondition, "this Slack bot reads everything in the workspace, so a limit would change nothing: have it read only the sources you choose first")
		}
		return nil
	}
	return status.Error(codes.InvalidArgument, "a team has no ontology limit: limit its members")
}

func ontologyLimitToProto(l foundrymodel.FoundryAccessOntologyLimit) *foundryv1.FoundryAccessOntologyLimit {
	return &foundryv1.FoundryAccessOntologyLimit{Principal: principalToProto(l.Principal), OntologyIds: l.OntologyIDs}
}

// limitedDocuments takes out of byID, for a g with an ontology limit, every
// document no ontology g reads holds: which others the workspace has is not
// its to learn. It reads each of byID's (at most maxFoundryDocumentIDs) holders.
func (s *Service) limitedDocuments(ctx context.Context, g access.Grantee, byID map[string]*foundrymodel.FoundryDocument) error {
	limit, err := s.sourceReads(ctx).Limit(ctx, g.WorkspaceID, g.Principal)
	if err != nil {
		return status.Errorf(codes.Internal, "read the ontology limit: %v", err)
	}
	if !limit.Limits() {
		return nil
	}
	loads, err := s.granteeLoads(ctx, g, nil)
	if err != nil {
		return err
	}
	for id, d := range byID {
		switch err := s.heldBy(ctx, d, func(ontologyID string) bool { _, ok := loads[ontologyID]; return ok }); {
		case status.Code(err) == codes.NotFound:
			delete(byID, id)
		case err != nil:
			return err
		}
	}
	return nil
}
