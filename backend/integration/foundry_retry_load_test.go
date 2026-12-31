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

// retryBackend answers RetryFoundryLoad with the load being written, or with err.
type retryBackend struct {
	foundryv1.FoundryServiceClient
	retries []*foundryv1.RetryFoundryLoadRequest
	err     error
}

func (b *retryBackend) RetryFoundryLoad(_ context.Context, req *foundryv1.RetryFoundryLoadRequest, _ ...grpc.CallOption) (
	*foundryv1.FoundryLoadResponse, error) {
	b.retries = append(b.retries, req)
	if b.err != nil {
		return nil, b.err
	}
	return &foundryv1.FoundryLoadResponse{Load: &foundryv1.FoundryLoad{Id: req.GetId(), Status: "writing", Version: "foundry-v2"}}, nil
}

// retry_load takes one load id on an ontology, is authorized as a write of its database, and runs
// RetryFoundryLoad on that load, under the confirmation's id, so running it again continues it once.
func TestRetryLoadOperation(t *testing.T) {
	b := &retryBackend{}
	s := &Service{Actions: FoundryClients{FoundryServiceClient: b}}
	prepare := func(identity *Identity, payload map[string]any) (FoundryOperation, error) {
		return s.ValidateFoundryOperation(context.Background(), identity, FoundryOperationInput{
			Operation: "retry_load", Target: "ontology:workspace-1/ontology-1", Payload: payload,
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
	assert.Equal(t, []string{"RetryFoundryLoad"}, methods)
	assert.JSONEq(t, `{"load_id":"load-2"}`, string(op.CanonicalPayload()))
	result, err := op.Execute(context.Background(), s, reader(), "conf-1")
	require.NoError(t, err)
	require.Len(t, b.retries, 1)
	assert.Equal(t, "workspace-1", b.retries[0].GetWorkspaceId())
	assert.Equal(t, "ontology-1", b.retries[0].GetOntologyId())
	assert.Equal(t, "load-2", b.retries[0].GetId())
	assert.Equal(t, "conf-1", b.retries[0].GetClientToken())
	assert.Equal(t, "writing", result.(FoundryLoadOutput).Status)
	assert.Equal(t, "load-2", result.(FoundryLoadOutput).ID)

	for name, payload := range map[string]map[string]any{
		"no load":       {},
		"a bad id":      {"load_id": "../load"},
		"another field": {"load_id": "load-2", "version_id": "v-1"},
	} {
		_, err := prepare(reader(), payload)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "retry_load takes payload {load_id}", name)
	}

	refusing := reader()
	refusing.Authorize = func(context.Context, any, Grant, ...string) error { return errors.New("may not write") }
	_, err = prepare(refusing, map[string]any{"load_id": "load-2"})
	require.ErrorContains(t, err, "may not write")

	// The backend's refusal comes back as it is.
	b.err = status.Error(codes.FailedPrecondition, "only a failed or partial load can be continued")
	_, err = op.Execute(context.Background(), s, reader(), "conf-2")
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

// retry_load is offered and documented beside create_load, and a load says whether it takes it.
func TestRetryLoadIsDocumented(t *testing.T) {
	names, payloads := foundryOperations(&Service{}, func(string) bool { return true })
	assert.Contains(t, names, "retry_load")
	assert.Contains(t, payloads, "- retry_load: {load_id}: continues a load that stopped")
	s := &Service{}
	assert.True(t, s.FoundryLoad("workspace-1", "ontology-1", &foundryv1.FoundryLoad{Id: "load-2", Status: "failed", Continuable: true}).Continuable)
	assert.False(t, s.FoundryLoad("workspace-1", "ontology-1", &foundryv1.FoundryLoad{Id: "load-2", Status: "failed"}).Continuable)
}
