package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// reloadBackend answers ReloadFoundryLoad with the current load reloading its selection, or
// with err.
type reloadBackend struct {
	foundryv1.FoundryServiceClient
	reloads []*foundryv1.ReloadFoundryLoadRequest
	err     error
}

func (b *reloadBackend) ReloadFoundryLoad(_ context.Context, req *foundryv1.ReloadFoundryLoadRequest, _ ...grpc.CallOption) (
	*foundryv1.FoundryLoadResponse, error) {
	b.reloads = append(b.reloads, req)
	if b.err != nil {
		return nil, b.err
	}
	load := &foundryv1.FoundryLoad{Id: req.GetId(), Status: "ready", Version: "foundry-v8", Current: true}
	for _, name := range req.GetSubgraphs() {
		load.Subgraphs = append(load.Subgraphs, &foundryv1.FoundryLoadSubgraph{
			Name: name, Status: foundryv1.FoundryLoadSubgraphStatus_FOUNDRY_LOAD_SUBGRAPH_STATUS_RELOADING, JobId: "job-1", JobKind: "reload",
		})
	}
	return &foundryv1.FoundryLoadResponse{Load: load}, nil
}

// reload_subgraphs takes the current load's id and a selection, is authorized as a person's
// reload, binds the selection sorted, and runs ReloadFoundryLoad under the confirmation's id.
func TestReloadSubgraphsOperation(t *testing.T) {
	b := &reloadBackend{}
	s := &Service{Actions: FoundryClients{FoundryServiceClient: b}}
	prepare := func(identity *Identity, payload any) (FoundryOperation, error) {
		raw, err := json.Marshal(payload)
		require.NoError(t, err)
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(raw, &decoded))
		return s.ValidateFoundryOperation(context.Background(), identity, FoundryOperationInput{
			Operation: "reload_subgraphs", Target: "ontology:workspace-1/ontology-1", Payload: decoded,
		})
	}

	var methods []string
	identity := reader()
	identity.Authorize = func(_ context.Context, req any, grant Grant, called ...string) error {
		assert.Equal(t, foundryUserOnly, grant, "a reload is a person's: no key's")
		assert.IsType(t, &foundryv1.ReloadFoundryLoadRequest{}, req)
		methods = append(methods, called...)
		return nil
	}
	op, err := prepare(identity, map[string]any{"load_id": "load-2", "subgraphs": []string{"usage", "billing"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"ReloadFoundryLoad"}, methods)
	assert.JSONEq(t, `{"load_id":"load-2","subgraphs":["billing","usage"]}`, string(op.CanonicalPayload()), "the selection is bound sorted")
	same, err := prepare(reader(), map[string]any{"load_id": "load-2", "subgraphs": []string{"billing", "usage"}})
	require.NoError(t, err)
	assert.Equal(t, op.CanonicalPayload(), same.CanonicalPayload(), "the same reload in another order")

	result, err := op.Execute(context.Background(), s, reader(), "conf-1")
	require.NoError(t, err)
	require.Len(t, b.reloads, 1)
	got := b.reloads[0]
	assert.Equal(t, "workspace-1", got.GetWorkspaceId())
	assert.Equal(t, "ontology-1", got.GetOntologyId())
	assert.Equal(t, "load-2", got.GetId())
	assert.Equal(t, []string{"billing", "usage"}, got.GetSubgraphs())
	assert.Nil(t, got.VersionId)
	assert.Equal(t, "conf-1", got.GetClientToken(), "the confirmation is the client token: running it again returns the same reload")
	out := result.(FoundryLoadOutput)
	assert.Equal(t, "load-2", out.ID)
	require.Len(t, out.Subgraphs, 2)
	assert.Equal(t, "reloading", out.Subgraphs[0].Status)

	// With version_id, the remap: carried as it was given.
	remap, err := prepare(reader(), map[string]any{"load_id": "load-2", "subgraphs": []string{"billing"}, "version_id": "v-9"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"load_id":"load-2","subgraphs":["billing"],"version_id":"v-9"}`, string(remap.CanonicalPayload()))
	_, err = remap.Execute(context.Background(), s, reader(), "conf-2")
	require.NoError(t, err)
	assert.Equal(t, "v-9", b.reloads[1].GetVersionId())

	// A malformed payload says what it takes and shows what it was given.
	for name, payload := range map[string]map[string]any{
		"no load":       {"subgraphs": []string{"billing"}},
		"a bad load id": {"load_id": "../load", "subgraphs": []string{"billing"}},
		"a bad version": {"load_id": "load-2", "subgraphs": []string{"billing"}, "version_id": "../v"},
		"another field": {"load_id": "load-2", "subgraphs": []string{"billing"}, "staged": true},
		"names as text": {"load_id": "load-2", "subgraphs": "billing"},
	} {
		_, err := prepare(reader(), payload)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "reload_subgraphs takes payload {load_id, subgraphs, version_id}", name)
		assert.Contains(t, err.Error(), "it was given {", name)
	}
	long := strings.Repeat("x", 400)
	_, err = prepare(reader(), map[string]any{"load_id": "load-2", "subgraphs": []string{"billing"}, long: 1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "…", "a long payload is cut short")
	assert.NotContains(t, err.Error(), long)

	// A selection the model can't make: none, too many, twice or not a name.
	many := make([]string, 17)
	for i := range many {
		many[i] = fmt.Sprintf("s%d", i)
	}
	for name, subgraphs := range map[string][]string{
		"none": {}, "too many": many, "twice": {"billing", "billing"}, "not a name": {"Billing!"},
	} {
		_, err := prepare(reader(), map[string]any{"load_id": "load-2", "subgraphs": subgraphs})
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "subgraphs", name)
	}

	refusing := reader()
	refusing.Authorize = func(context.Context, any, Grant, ...string) error { return errors.New("may not write") }
	_, err = prepare(refusing, map[string]any{"load_id": "load-2", "subgraphs": []string{"billing"}})
	require.ErrorContains(t, err, "may not write")

	// The backend's refusal comes back as it is.
	b.err = status.Error(codes.FailedPrecondition, "only the current load can be reloaded; make this load current first")
	_, err = op.Execute(context.Background(), s, reader(), "conf-3")
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

// reload_subgraphs is offered and documented beside the other load operations.
func TestReloadSubgraphsIsDocumented(t *testing.T) {
	names, payloads := foundryOperations(&Service{}, func(string) bool { return true })
	assert.Contains(t, names, "reload_subgraphs")
	assert.Contains(t, payloads, "- reload_subgraphs: {load_id, subgraphs, version_id}")
}

// A load's subgraphs show on the current load only, within 6,144 bytes: past it every
// subgraph's shared_with goes first, then the last subgraphs, counted.
func TestFoundryLoadSubgraphs(t *testing.T) {
	s := &Service{FoundryURL: "https://foundry.example.com"}
	row := func(name string, shared ...string) *foundryv1.FoundryLoadSubgraph {
		return &foundryv1.FoundryLoadSubgraph{
			Name: name, Status: foundryv1.FoundryLoadSubgraphStatus_FOUNDRY_LOAD_SUBGRAPH_STATUS_READY, JobId: "job-1", JobKind: "load",
			Tables: 3, TablesBehind: 1, SharedWith: shared,
		}
	}
	load := &foundryv1.FoundryLoad{Id: "load-1", Current: true, RemapVersionId: proto.String("v-9"),
		Subgraphs: []*foundryv1.FoundryLoadSubgraph{row("billing", "core"), row("core", "billing")}}
	out := s.FoundryLoad("workspace-1", "ontology-1", load)
	require.Len(t, out.Subgraphs, 2)
	assert.Equal(t, "ready", out.Subgraphs[0].Status)
	assert.Equal(t, []string{"core"}, out.Subgraphs[0].SharedWith)
	assert.Equal(t, 0, out.SubgraphsCut)
	assert.Equal(t, "v-9", out.RemapVersionID)

	load.Current = false
	out = s.FoundryLoad("workspace-1", "ontology-1", load)
	assert.Empty(t, out.Subgraphs, "only the current load says its subgraphs")
	assert.Empty(t, out.RemapVersionID)

	// Shared lists alone too large: they go, every subgraph stays.
	var wide []*foundryv1.FoundryLoadSubgraph
	others := make([]string, 60)
	for i := range others {
		others[i] = fmt.Sprintf("subgraph_with_a_long_name_%02d", i)
	}
	for i := range 16 {
		wide = append(wide, row(fmt.Sprintf("s%02d", i), others...))
	}
	rows, cut := FoundryLoadSubgraphs(wide)
	assert.Len(t, rows, 16)
	assert.Equal(t, 0, cut)
	for _, r := range rows {
		assert.Empty(t, r.SharedWith)
	}
	size, _ := json.Marshal(rows)
	assert.LessOrEqual(t, len(size), maxLoadSubgraphsBytes)

	// Rows still too large: the last go, counted.
	var long []*foundryv1.FoundryLoadSubgraph
	for i := range 16 {
		r := row(fmt.Sprintf("s%02d", i))
		r.Error = proto.String(strings.Repeat("e", 900))
		long = append(long, r)
	}
	rows, cut = FoundryLoadSubgraphs(long)
	assert.Positive(t, cut)
	assert.Equal(t, 16, len(rows)+cut)
	assert.Equal(t, "s00", rows[0].Name, "the first subgraphs stay")
	size, _ = json.Marshal(rows)
	assert.LessOrEqual(t, len(size), maxLoadSubgraphsBytes)

	rows, cut = FoundryLoadSubgraphs(nil)
	assert.Empty(t, rows)
	assert.Equal(t, 0, cut)
}
