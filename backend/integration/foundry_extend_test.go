package integration

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// extendBackend holds an ontology's versions by id, current the one current ("" for none).
type extendBackend struct {
	foundryv1.FoundryServiceClient
	versions map[string]*foundryv1.OntologyVersion
	current  string
	// versionReads counts the versions read.
	versionReads int
}

func (b *extendBackend) GetFoundryOntology(context.Context, *foundryv1.GetFoundryOntologyRequest, ...grpc.CallOption) (*foundryv1.FoundryOntologyResponse, error) {
	ontology := &foundryv1.FoundryOntology{}
	if b.current != "" {
		ontology.CurrentVersionId = &b.current
	}
	return &foundryv1.FoundryOntologyResponse{Ontology: ontology}, nil
}

func (b *extendBackend) GetOntologyVersion(_ context.Context, req *foundryv1.GetOntologyVersionRequest, _ ...grpc.CallOption) (*foundryv1.OntologyVersionResponse, error) {
	b.versionReads++
	v, ok := b.versions[req.GetId()]
	if !ok {
		return nil, status.Error(codes.NotFound, "ontology version not found")
	}
	v.IsCurrent = v.GetId() == b.current
	return &foundryv1.OntologyVersionResponse{Version: v}, nil
}

func (b *extendBackend) GetOntologyGeneration(context.Context, *foundryv1.GetOntologyGenerationRequest, ...grpc.CallOption) (*foundryv1.OntologyGenerationResponse, error) {
	return nil, status.Error(codes.NotFound, "generation not found")
}

// agentVersion is version n, an ontology agent draft of these items.
func agentVersion(t *testing.T, n int, items ...string) *foundryv1.OntologyVersion {
	t.Helper()
	byID := map[string]any{}
	for _, id := range items {
		byID[id] = map[string]any{"toml": "# " + id, "status": "approved", "rationale": "", "serves": []any{}}
	}
	def, err := structpb.NewStruct(map[string]any{
		"format": "agent_bundle", "status": "done", "ontology_toml": "version = \"draft\"\n", "mappings_toml": "", "questions": []any{},
		"draft": map[string]any{"ontology_toml": "", "mappings_toml": "", "draft": map[string]any{"items": byID, "left_out": []any{}}},
	})
	require.NoError(t, err)
	return &foundryv1.OntologyVersion{Id: fmt.Sprint("version-", n), Version: int32(n), Format: foundryv1.OntologyFormat_ONTOLOGY_FORMAT_AGENT_BUNDLE, Definition: def}
}

// generate_ontology builds on a version by default: base_version_id names another, from_scratch
// starts over; never both, and the sample builds on none. Each is passed on as it was asked.
func TestGenerateOntologyTakesWhatItBuildsOn(t *testing.T) {
	prepare := func(payload map[string]any) (FoundryOperation, error) {
		return (&Service{Events: true}).ValidateFoundryOperation(context.Background(), reader(), FoundryOperationInput{
			Operation: "generate_ontology", Target: "ontology:workspace-1/ontology-1", Payload: payload,
		})
	}
	op, err := prepare(map[string]any{"goal": "Add shipments"})
	require.NoError(t, err)
	req := op.(GenerateOntologyOperation).req
	assert.False(t, req.GetFromScratch())
	assert.Empty(t, req.GetBaseVersionId())
	assert.NotContains(t, string(op.CanonicalPayload()), "from_scratch")
	assert.NotContains(t, string(op.CanonicalPayload()), "base_version_id")

	op, err = prepare(map[string]any{"goal": "Add shipments back", "base_version_id": "version-1"})
	require.NoError(t, err)
	assert.Equal(t, "version-1", op.(GenerateOntologyOperation).req.GetBaseVersionId())
	assert.Contains(t, string(op.CanonicalPayload()), `"base_version_id":"version-1"`)

	op, err = prepare(map[string]any{"goal": "Start over", "from_scratch": true})
	require.NoError(t, err)
	assert.True(t, op.(GenerateOntologyOperation).req.GetFromScratch())
	assert.Contains(t, string(op.CanonicalPayload()), `"from_scratch":true`)

	for name, payload := range map[string]map[string]any{
		"both":            {"base_version_id": "version-1", "from_scratch": true},
		"not an id":       {"base_version_id": "version 1!"},
		"not a string":    {"base_version_id": 1},
		"not a bool":      {"from_scratch": "yes"},
		"a sample's base": {"connector_ids": []any{"connector-1"}, "document_set_ids": []any{"set-1"}, "sample": "acme", "base_version_id": "version-1"},
	} {
		_, err := prepare(payload)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "base_version_id or from_scratch, not both", name)
		assert.Contains(t, err.Error(), "no base_version_id", name)
	}
	// Local's message lists them too.
	_, err = (&Service{}).ValidateFoundryOperation(context.Background(), reader(), FoundryOperationInput{
		Operation: "generate_ontology", Target: "ontology:workspace-1/ontology-1", Payload: map[string]any{"base_version_id": "version-1", "from_scratch": true},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "{goal, connector_ids, document_set_ids, no_connectors, sample, base_version_id, from_scratch}")
}

// get_generation says what a generation built on.
func TestGetGenerationSaysWhatItBuiltOn(t *testing.T) {
	out := (&Service{}).FoundryGeneration("workspace-1", "ontology-1", &foundryv1.OntologyGeneration{Id: "generation-1", BaseVersionId: "version-2", ExtendsBase: true})
	assert.Equal(t, "version-2", out.BaseVersionID)
	assert.True(t, out.ExtendsBase)
	raw := mustJSON(t, (&Service{}).FoundryGeneration("workspace-1", "ontology-1", &foundryv1.OntologyGeneration{Id: "generation-1"}))
	assert.NotContains(t, raw, "extends_base")
	assert.NotContains(t, raw, "base_version_id")
}

// get_version compares a version with the current one item by item, so an agent can say what
// making it current would drop; it says nothing of the current version itself, a hand-written
// one, or to a grantee.
func TestGetVersionSaysWhatItChangesFromTheCurrentVersion(t *testing.T) {
	backend := func() *extendBackend {
		return &extendBackend{current: "version-2", versions: map[string]*foundryv1.OntologyVersion{
			"version-2": agentVersion(t, 2, "type.Customer", "type.Shipment", "link.eta_of", "rule.late"),
			"version-3": agentVersion(t, 3, "type.Customer", "type.Order", "rule.late"),
			"version-1": {Id: "version-1", Version: 1, Definition: &structpb.Struct{Fields: map[string]*structpb.Value{}}},
		}}
	}
	arguments := func(id string) map[string]any {
		return map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1", "version_id": id}
	}
	out := called(t, &Service{Foundry: backend()}, toolFoundryGetVersion, arguments("version-3"))["version"].(map[string]any)
	assert.Equal(t, map[string]any{
		"against_version_id": "version-2", "against_version": 2.0,
		"added": []any{"type.Order"}, "changed": []any{}, "removed": []any{"link.eta_of", "type.Shipment"},
	}, out["changes"])

	// The current version itself, and a hand-written one, are compared with nothing.
	out = called(t, &Service{Foundry: backend()}, toolFoundryGetVersion, arguments("version-2"))["version"].(map[string]any)
	assert.NotContains(t, out, "changes")
	b := backend()
	b.current = "version-1"
	out = called(t, &Service{Foundry: b}, toolFoundryGetVersion, arguments("version-3"))["version"].(map[string]any)
	assert.NotContains(t, out, "changes")
	b.current = ""
	out = called(t, &Service{Foundry: b}, toolFoundryGetVersion, arguments("version-3"))["version"].(map[string]any)
	assert.NotContains(t, out, "changes")

	// A caller refused the ontology, and a grantee, read only the version they asked for.
	input := GetFoundryVersionInput{OntologyInput: OntologyInput{WorkspaceID: "01JZZZZZZZZZZZZZZZZZZZZZZW", OntologyID: "01JZZZZZZZZZZZZZZZZZZZZZZA"}, VersionID: "01JZZZZZZZZZZZZZZZZZZZZZZB"}
	refused := reader()
	refused.Authorize = func(_ context.Context, _ any, _ Grant, methods ...string) error {
		for _, m := range methods {
			if m == "GetFoundryOntology" {
				return errCodeNotFound
			}
		}
		return nil
	}
	for name, identity := range map[string]*Identity{"refused": refused, "grantee": grantKey()} {
		b := backend()
		b.versions[input.VersionID] = b.versions["version-3"]
		got, _, err := (&Service{Foundry: b}).GetFoundryVersion(context.Background(), identity, &Call{}, input)
		require.NoError(t, err, name)
		assert.Nil(t, got.Version.Changes, name)
		assert.Equal(t, 1, b.versionReads, name)
	}
}

// Preparing set_current_version says what the version lacks that the current one has, so the
// user hears it before they run it; nothing when it lacks nothing or can't be compared.
func TestSetCurrentVersionNotesWhatItDrops(t *testing.T) {
	b := &extendBackend{current: "version-2", versions: map[string]*foundryv1.OntologyVersion{
		"version-2": agentVersion(t, 2, "type.Customer", "type.Shipment", "extraction.notes", "cq.CQ1"),
		"version-3": agentVersion(t, 3, "type.Customer", "type.Order", "cq.CQ1"),
		"version-4": agentVersion(t, 4, "type.Customer", "type.Shipment", "extraction.notes", "cq.CQ1", "type.Order"),
	}}
	s := &Service{Foundry: b}
	note := func(next, current string) string {
		op, err := s.ValidateFoundryOperation(context.Background(), reader(), FoundryOperationInput{
			Operation: "set_current_version", Target: "ontology:workspace-1/ontology-1",
			Payload: map[string]any{"version_id": next, "expected_current_version_id": current},
		})
		require.NoError(t, err)
		return op.(notedOperation).note(context.Background(), s)
	}
	assert.Equal(t, "Version 3 lacks 2 items that version 2, the current version, has: the document route notes and the type Shipment. "+
		"Once it is current, new loads no longer write them. Tell the user before they run it; to keep them, generate again with base_version_id version-2, or keep version 2 current.",
		note("version-3", "version-2"))
	assert.Empty(t, note("version-4", "version-2"), "it adds only")
	assert.Empty(t, note("version-3", ""), "nothing is current")
	assert.Empty(t, note("version-3", "version-9"), "the current version can't be read")
}

// A note names at most maxNotedItems items, and counts the rest.
func TestItemsText(t *testing.T) {
	assert.Equal(t, "the type A", itemsText([]string{"type.A"}, 3))
	assert.Equal(t, "the type A, the competency question CQ1 and the item odd", itemsText([]string{"type.A", "cq.CQ1", "odd"}, 3))
	assert.Equal(t, "the type A, the link b (cardinality) and 2 more", itemsText([]string{"type.A", "link.b.cardinality", "rule.c", "mapping.d"}, 2))
}
