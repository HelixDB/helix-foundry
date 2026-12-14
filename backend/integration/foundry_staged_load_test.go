package integration

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// stagedBackend answers CreateFoundryLoad with a staged or user load and
// DeleteFoundryLoad with the load deleting, or with err.
type stagedBackend struct {
	foundryv1.FoundryServiceClient
	creates []*foundryv1.CreateFoundryLoadRequest
	deletes []*foundryv1.DeleteFoundryLoadRequest
	err     error
}

func (b *stagedBackend) CreateFoundryLoad(_ context.Context, req *foundryv1.CreateFoundryLoadRequest, _ ...grpc.CallOption) (
	*foundryv1.FoundryLoadResponse, error) {
	b.creates = append(b.creates, req)
	origin := "user"
	if req.GetStaged() {
		origin = "staged"
	}
	return &foundryv1.FoundryLoadResponse{Load: &foundryv1.FoundryLoad{Id: "load-3", Status: "writing", Version: "foundry-v3", Origin: origin}}, nil
}

func (b *stagedBackend) DeleteFoundryLoad(_ context.Context, req *foundryv1.DeleteFoundryLoadRequest, _ ...grpc.CallOption) (
	*foundryv1.FoundryLoadResponse, error) {
	b.deletes = append(b.deletes, req)
	if b.err != nil {
		return nil, b.err
	}
	return &foundryv1.FoundryLoadResponse{Load: &foundryv1.FoundryLoad{Id: req.GetId(), Status: "deleting", Version: "foundry-v3", Origin: "staged"}}, nil
}

// create_load's staged is part of the payload the person confirms, and is
// sent as it was confirmed; left out, it is a load that becomes current.
func TestCreateLoadStaged(t *testing.T) {
	b := &stagedBackend{}
	s := &Service{Actions: FoundryClients{FoundryServiceClient: b}}
	prepare := func(payload map[string]any) (FoundryOperation, error) {
		return s.ValidateFoundryOperation(context.Background(), reader(), FoundryOperationInput{
			Operation: "create_load", Target: "ontology:workspace-1/ontology-1", Payload: payload,
		})
	}
	op, err := prepare(map[string]any{"version_id": "v-3", "staged": true})
	require.NoError(t, err)
	assert.JSONEq(t, `{"version_id":"v-3","staged":true}`, string(op.CanonicalPayload()))
	result, err := op.Execute(context.Background(), s, reader(), "conf-1")
	require.NoError(t, err)
	require.Len(t, b.creates, 1)
	assert.True(t, b.creates[0].GetStaged())
	assert.Equal(t, "conf-1", b.creates[0].GetClientToken())
	assert.Equal(t, "staged", result.(FoundryLoadOutput).Origin)

	op, err = prepare(map[string]any{"version_id": "v-3"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"version_id":"v-3"}`, string(op.CanonicalPayload()), "unstaged keeps the payload it always had")
	_, err = op.Execute(context.Background(), s, reader(), "conf-2")
	require.NoError(t, err)
	assert.False(t, b.creates[1].GetStaged())

	for name, payload := range map[string]map[string]any{
		"staged not a bool": {"version_id": "v-3", "staged": "yes"},
		"another field":     {"version_id": "v-3", "load_id": "l-1"},
	} {
		_, err := prepare(payload)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "create_load takes payload {version_id, staged}", name)
	}
}

// delete_load takes one load id on an ontology, is authorized as a write of
// its database, and runs DeleteFoundryLoad on that load, returning it as the
// backend left it.
func TestDeleteLoadOperation(t *testing.T) {
	b := &stagedBackend{}
	s := &Service{Actions: FoundryClients{FoundryServiceClient: b}}
	prepare := func(identity *Identity, payload map[string]any) (FoundryOperation, error) {
		return s.ValidateFoundryOperation(context.Background(), identity, FoundryOperationInput{
			Operation: "delete_load", Target: "ontology:workspace-1/ontology-1", Payload: payload,
		})
	}

	var methods []string
	identity := reader()
	identity.Authorize = func(_ context.Context, _ any, grant Grant, called ...string) error {
		assert.Equal(t, QueryWrite, grant)
		methods = append(methods, called...)
		return nil
	}
	op, err := prepare(identity, map[string]any{"load_id": "load-3"})
	require.NoError(t, err)
	assert.Equal(t, []string{"DeleteFoundryLoad"}, methods)
	assert.JSONEq(t, `{"load_id":"load-3"}`, string(op.CanonicalPayload()))
	result, err := op.Execute(context.Background(), s, reader(), "conf-1")
	require.NoError(t, err)
	require.Len(t, b.deletes, 1)
	assert.Equal(t, "workspace-1", b.deletes[0].GetWorkspaceId())
	assert.Equal(t, "ontology-1", b.deletes[0].GetOntologyId())
	assert.Equal(t, "load-3", b.deletes[0].GetId())
	assert.Equal(t, "deleting", result.(FoundryLoadOutput).Status)

	for name, payload := range map[string]map[string]any{
		"no load":       {},
		"a bad id":      {"load_id": "../load"},
		"another field": {"load_id": "load-3", "version_id": "v-1"},
	} {
		_, err := prepare(reader(), payload)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "delete_load takes payload {load_id}", name)
	}

	refusing := reader()
	refusing.Authorize = func(context.Context, any, Grant, ...string) error { return errors.New("may not write") }
	_, err = prepare(refusing, map[string]any{"load_id": "load-3"})
	require.ErrorContains(t, err, "may not write")

	// The backend's refusals come back as they are: the current load, and
	// one a job writes.
	for _, refusal := range []string{"the current load can't be deleted; make another load current first",
		"a job is writing this load; delete it once the job ends"} {
		b.err = status.Error(codes.FailedPrecondition, refusal)
		_, err = op.Execute(context.Background(), s, reader(), "conf-2")
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Contains(t, err.Error(), refusal)
	}
}

// Staging, promoting and discarding are documented beside the other load
// operations.
func TestStagedLoadIsDocumented(t *testing.T) {
	names, payloads := foundryOperations(&Service{}, func(string) bool { return true })
	assert.Contains(t, names, "delete_load")
	assert.Contains(t, payloads, "- create_load: {version_id, staged}: staged (optional) writes the load beside the current load")
	assert.Contains(t, payloads, "- delete_load: {load_id}: deletes a ready, partial or failed load that is not current")
}
