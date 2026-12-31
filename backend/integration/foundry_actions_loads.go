package integration

import (
	"context"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

type CreateLoadPayload struct {
	VersionID string `json:"version_id"`
	// Staged writes the load beside the current one, which keeps serving
	// until set_current_load makes this one current.
	Staged bool `json:"staged,omitempty"`
}

type CreateLoadOperation struct {
	payload CreateLoadPayload
	req     *foundryv1.CreateFoundryLoadRequest
}

func (o CreateLoadOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

func (o CreateLoadOperation) Execute(ctx context.Context, s *Service, _ *Identity, confirmationID string) (any, error) {
	o.req.ClientToken = confirmationID
	response, err := s.Actions.CreateFoundryLoad(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryLoad(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetLoad()), nil
}

type SetCurrentLoadPayload struct {
	LoadID string `json:"load_id"`
}

type SetCurrentLoadOperation struct {
	payload SetCurrentLoadPayload
	req     *foundryv1.SetCurrentFoundryLoadRequest
}

func (o SetCurrentLoadOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

func (o SetCurrentLoadOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.SetCurrentFoundryLoad(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryLoad(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetLoad()), nil
}

type CancelLoadPayload struct {
	LoadID string `json:"load_id"`
}

type CancelLoadOperation struct {
	payload CancelLoadPayload
	req     *foundryv1.CancelFoundryLoadRequest
}

func (o CancelLoadOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

func (o CancelLoadOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.CancelFoundryLoad(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryLoad(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetLoad()), nil
}

type RetryLoadPayload struct {
	LoadID string `json:"load_id"`
}

type RetryLoadOperation struct {
	payload RetryLoadPayload
	req     *foundryv1.RetryFoundryLoadRequest
}

func (o RetryLoadOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

// Execute continues the load under the confirmation's id as its client token: running the same
// confirmation again returns the same load.
func (o RetryLoadOperation) Execute(ctx context.Context, s *Service, _ *Identity, confirmationID string) (any, error) {
	o.req.ClientToken = confirmationID
	response, err := s.Actions.RetryFoundryLoad(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryLoad(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetLoad()), nil
}

type ReloadSubgraphsPayload struct {
	LoadID string `json:"load_id"`
	// Subgraphs are 1 to 16 distinct names the load's version declares, sorted once prepared.
	Subgraphs []string `json:"subgraphs"`
	// VersionID, the ontology's current version, also moves the load to it in place.
	VersionID *string `json:"version_id,omitempty"`
}

type ReloadSubgraphsOperation struct {
	payload ReloadSubgraphsPayload
	req     *foundryv1.ReloadFoundryLoadRequest
}

func (o ReloadSubgraphsOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

// Execute queues the reload under the confirmation's id as its client token: running the same
// confirmation again returns the same reload.
func (o ReloadSubgraphsOperation) Execute(ctx context.Context, s *Service, _ *Identity, confirmationID string) (any, error) {
	o.req.ClientToken = confirmationID
	response, err := s.Actions.ReloadFoundryLoad(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryLoad(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetLoad()), nil
}

type DeleteLoadPayload struct {
	LoadID string `json:"load_id"`
}

type DeleteLoadOperation struct {
	payload DeleteLoadPayload
	req     *foundryv1.DeleteFoundryLoadRequest
}

func (o DeleteLoadOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

func (o DeleteLoadOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.DeleteFoundryLoad(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return s.FoundryLoad(o.req.GetWorkspaceId(), o.req.GetOntologyId(), response.GetLoad()), nil
}
