package integration

import (
	"context"
	"errors"
	"testing"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// cancelBackend answers CancelFoundryLoad with the load deleting, or with err.
type cancelBackend struct {
	foundryv1.FoundryServiceClient
	cancels []*foundryv1.CancelFoundryLoadRequest
	err     error
}

func (b *cancelBackend) CancelFoundryLoad(_ context.Context, req *foundryv1.CancelFoundryLoadRequest, _ ...grpc.CallOption) (
	*foundryv1.FoundryLoadResponse, error) {
	b.cancels = append(b.cancels, req)
	if b.err != nil {
		return nil, b.err
	}
	return &foundryv1.FoundryLoadResponse{Load: &foundryv1.FoundryLoad{Id: req.GetId(), Status: "deleting", Version: "foundry-v2"}}, nil
}

// cancel_load takes one load id on an ontology, is authorized as a write of its database, and runs
// CancelFoundryLoad on that load, returning it as the backend left it.
func TestCancelLoadOperation(t *testing.T) {
	b := &cancelBackend{}
	s := &Service{Actions: FoundryClients{FoundryServiceClient: b}}
	prepare := func(identity *Identity, payload map[string]any) (FoundryOperation, error) {
		return s.ValidateFoundryOperation(context.Background(), identity, FoundryOperationInput{
			Operation: "cancel_load", Target: "ontology:workspace-1/ontology-1", Payload: payload,
		})
	}

	var methods []string
	identity := reader()
	identity.Authorize = func(_ context.Context, _ any, grant Grant, called ...string) error {
		assert.Equal(t, QueryWrite, grant)
		methods = append(methods, called...)
		return nil
	}
	op, err := prepare(identity, map[string]any{"load_id": "load-2"})
	require.NoError(t, err)
	assert.Equal(t, []string{"CancelFoundryLoad"}, methods)
	assert.JSONEq(t, `{"load_id":"load-2"}`, string(op.CanonicalPayload()))
	result, err := op.Execute(context.Background(), s, reader(), "conf-1")
	require.NoError(t, err)
	require.Len(t, b.cancels, 1)
	assert.Equal(t, "workspace-1", b.cancels[0].GetWorkspaceId())
	assert.Equal(t, "ontology-1", b.cancels[0].GetOntologyId())
	assert.Equal(t, "load-2", b.cancels[0].GetId())
	assert.Equal(t, "deleting", result.(FoundryLoadOutput).Status)
	assert.Equal(t, "load-2", result.(FoundryLoadOutput).ID)

	for name, payload := range map[string]map[string]any{
		"no load":       {},
		"a bad id":      {"load_id": "../load"},
		"another field": {"load_id": "load-2", "version_id": "v-1"},
	} {
		_, err := prepare(reader(), payload)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "cancel_load takes payload {load_id}", name)
	}

	refusing := reader()
	refusing.Authorize = func(context.Context, any, Grant, ...string) error { return errors.New("may not write") }
	_, err = prepare(refusing, map[string]any{"load_id": "load-2"})
	require.ErrorContains(t, err, "may not write")

	// The backend's refusal comes back as it is.
	b.err = status.Error(codes.FailedPrecondition, "only a load being written can be cancelled")
	_, err = op.Execute(context.Background(), s, reader(), "conf-2")
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

// cancel_load is offered and documented beside create_load.
func TestCancelLoadIsDocumented(t *testing.T) {
	names, payloads := foundryOperations(&Service{}, func(string) bool { return true })
	assert.Contains(t, names, "cancel_load")
	assert.Contains(t, payloads, "- cancel_load: {load_id}: stops a load still being written")
}
