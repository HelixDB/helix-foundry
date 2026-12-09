package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// versionsBackend holds an ontology's versions by id, current the one current ("" for none).
type versionsBackend struct {
	foundryv1.FoundryServiceClient
	versions map[string]*foundryv1.OntologyVersion
	current  string
	// versionReads counts the versions read.
	versionReads int
}

func (b *versionsBackend) GetFoundryOntology(context.Context, *foundryv1.GetFoundryOntologyRequest, ...grpc.CallOption) (*foundryv1.FoundryOntologyResponse, error) {
	ontology := &foundryv1.FoundryOntology{}
	if b.current != "" {
		ontology.CurrentVersionId = &b.current
	}
	return &foundryv1.FoundryOntologyResponse{Ontology: ontology}, nil
}

func (b *versionsBackend) GetOntologyVersion(_ context.Context, req *foundryv1.GetOntologyVersionRequest, _ ...grpc.CallOption) (*foundryv1.OntologyVersionResponse, error) {
	b.versionReads++
	v, ok := b.versions[req.GetId()]
	if !ok {
		return nil, status.Error(codes.NotFound, "ontology version not found")
	}
	v.IsCurrent = v.GetId() == b.current
	return &foundryv1.OntologyVersionResponse{Version: v}, nil
}

func (b *versionsBackend) GetOntologyGeneration(context.Context, *foundryv1.GetOntologyGenerationRequest, ...grpc.CallOption) (*foundryv1.OntologyGenerationResponse, error) {
	return nil, status.Error(codes.NotFound, "generation not found")
}

// agentVersion is version n, an ontology agent draft of these types (each with one prop, id)
// and rules.
func agentVersion(t *testing.T, n int, types []string, rules ...string) *foundryv1.OntologyVersion {
	t.Helper()
	var ontology strings.Builder
	ontology.WriteString("version = \"draft\"\n")
	for _, name := range types {
		fmt.Fprintf(&ontology, "\n[types.%s]\nprops = { id = \"string\" }\n", name)
	}
	for _, name := range rules {
		fmt.Fprintf(&ontology, "\n[rules.%s]\ndatalog = \"%s(X) :- a(X).\"\n", name, name)
	}
	def, err := structpb.NewStruct(map[string]any{
		"format": "agent_bundle", "status": "done", "ontology_toml": ontology.String(), "mappings_toml": "", "questions": []any{},
	})
	require.NoError(t, err)
	return &foundryv1.OntologyVersion{Id: fmt.Sprint("version-", n), Version: int32(n), Format: foundryv1.OntologyFormat_ONTOLOGY_FORMAT_AGENT_BUNDLE, Definition: def}
}

// get_version compares a version with the current one by what each defines, so an agent can
// say what making it current would drop; it says nothing of the current version itself, one of
// another format, or to a caller refused the ontology or reading part of a load.
func TestGetVersionSaysWhatItChangesFromTheCurrentVersion(t *testing.T) {
	backend := func() *versionsBackend {
		return &versionsBackend{current: "version-2", versions: map[string]*foundryv1.OntologyVersion{
			"version-2": agentVersion(t, 2, []string{"Customer", "Shipment"}, "late"),
			"version-3": agentVersion(t, 3, []string{"Customer", "Order"}),
			"version-1": {Id: "version-1", Version: 1, Definition: &structpb.Struct{Fields: map[string]*structpb.Value{
				"entities": structpb.NewListValue(&structpb.ListValue{Values: []*structpb.Value{
					structpb.NewStructValue(&structpb.Struct{Fields: map[string]*structpb.Value{"name": structpb.NewStringValue("Customer")}}),
				}}),
			}}},
		}}
	}
	arguments := func(id string) map[string]any {
		return map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1", "version_id": id}
	}
	out := called(t, &Service{Foundry: backend()}, toolFoundryGetVersion, arguments("version-3"))["version"].(map[string]any)
	assert.Equal(t, map[string]any{
		"against_version_id": "version-2", "against_version": 2.0,
		"added":   []any{map[string]any{"kind": "type", "name": "Order"}},
		"changed": []any{},
		"removed": []any{map[string]any{"kind": "type", "name": "Shipment"}, map[string]any{"kind": "rule", "name": "late"}},
	}, out["changes"])

	// The current version itself, one of another format, and one with nothing current are
	// compared with nothing.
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
	// The current version that can't be read leaves it out.
	b = backend()
	delete(b.versions, "version-2")
	out = called(t, &Service{Foundry: b}, toolFoundryGetVersion, arguments("version-3"))["version"].(map[string]any)
	assert.NotContains(t, out, "changes")
}

// Preparing set_current_version says what the version lacks that the current one defines, so
// the user hears it before they run it; nothing when it lacks nothing or can't be compared.
func TestSetCurrentVersionNotesWhatItDrops(t *testing.T) {
	many := make([]string, 0, maxNotedItems+3)
	for i := range maxNotedItems + 3 {
		many = append(many, fmt.Sprintf("T%02d", i))
	}
	b := &versionsBackend{current: "version-2", versions: map[string]*foundryv1.OntologyVersion{
		"version-2": agentVersion(t, 2, []string{"Customer", "Shipment"}, "late"),
		"version-3": agentVersion(t, 3, []string{"Customer", "Order"}),
		"version-4": agentVersion(t, 4, []string{"Customer", "Shipment", "Order"}, "late"),
		"version-5": agentVersion(t, 5, []string{"Customer", "Shipment"}),
		"version-6": agentVersion(t, 6, append([]string{"Customer"}, many...)),
		"version-7": agentVersion(t, 7, []string{"Customer"}),
	}}
	s := &Service{Foundry: b, Actions: FoundryClients{FoundryServiceClient: b}, Confirmations: &memConfirmations{}}
	note := func(next, current string) string {
		t.Helper()
		prepared, _, err := s.PrepareFoundryOperation(context.Background(), reader(), &Call{}, FoundryOperationInput{
			Operation: "set_current_version", Target: "ontology:workspace-1/ontology-1",
			Payload: map[string]any{"version_id": next, "expected_current_version_id": current},
		})
		require.NoError(t, err)
		return prepared.Note
	}
	// A type it lacks takes its review decisions with it, for good.
	assert.Equal(t, "Version 3 lacks 2 things that version 2, the current version, defines: the type Shipment and the rule late. "+
		"Once it is current, new loads no longer write them. "+
		"Review decisions about the types and properties it lacks are deleted, and making version 2 current again doesn't bring them back. "+
		"Tell the user before they run it; to keep them, keep version 2 current (a new generation builds on the current version).",
		note("version-3", "version-2"))
	// A rule takes none.
	assert.Equal(t, "Version 5 lacks 1 thing that version 2, the current version, defines: the rule late. "+
		"Once it is current, new loads no longer write it. "+
		"Tell the user before they run it; to keep it, keep version 2 current (a new generation builds on the current version).",
		note("version-5", "version-2"))
	assert.Empty(t, note("version-4", "version-2"), "it adds only")
	assert.Empty(t, note("version-3", ""), "nothing is current")
	assert.Empty(t, note("version-2", "version-2"), "it is the current version")
	assert.Empty(t, note("version-3", "version-9"), "the current version can't be read")
	assert.Empty(t, note("version-9", "version-2"), "the version can't be read")
	// A note names at most maxNotedItems and counts the rest.
	long := note("version-7", "version-6")
	assert.Contains(t, long, fmt.Sprintf("Version 7 lacks %d things", maxNotedItems+3))
	assert.Contains(t, long, "the type T29 and 3 more. ")
	assert.NotContains(t, long, "T30")
	// Other operations note nothing.
	prepared, _, err := s.PrepareFoundryOperation(context.Background(), reader(), &Call{}, FoundryOperationInput{
		Operation: "set_current_load", Target: "ontology:workspace-1/ontology-1", Payload: map[string]any{"load_id": "load-1"},
	})
	require.NoError(t, err)
	assert.Empty(t, prepared.Note)
	assert.NotContains(t, mustJSON(t, prepared), "note")
}

// noteSink allows every operation, and records each action as waiting for its person, or as run
// at once (ran).
type noteSink struct{ ran bool }

func (s *noteSink) Allows(string) bool { return true }

func (s *noteSink) Record(_ context.Context, a PreparedAction) (Recorded, error) {
	if s.ran {
		return RanApproved{ActionID: "act-2", Status: "succeeded"}, nil
	}
	return AwaitingPerson{ActionID: "act-1", ExpiresAt: a.Confirmation.ExpiresAt}, nil
}

// A person's agent (Founder) preparing set_current_version hears the note too, so it says what
// the version drops beside the card that lists it; an action that ran at once is past it.
func TestAPersonsAgentHearsWhatAVersionDrops(t *testing.T) {
	b := &versionsBackend{current: "version-2", versions: map[string]*foundryv1.OntologyVersion{
		"version-2": agentVersion(t, 2, []string{"Customer"}, "late"),
		"version-3": agentVersion(t, 3, []string{"Customer"}),
	}}
	prepare := func(sink ActionSink) map[string]any {
		t.Helper()
		s := (&Service{Foundry: b, Actions: FoundryClients{FoundryServiceClient: b}, Confirmations: &memConfirmations{}}).ForAgent()
		result, err := connect(t, s, personIdentity(sink)).CallTool(context.Background(), &mcp.CallToolParams{Name: toolPrepareFoundry, Arguments: map[string]any{
			"operation": "set_current_version", "target": "ontology:workspace-1/ontology-1",
			"payload": map[string]any{"version_id": "version-3", "expected_current_version_id": "version-2"},
		}})
		require.NoError(t, err)
		require.False(t, result.IsError, "%v", result.Content)
		raw, err := json.Marshal(result.StructuredContent)
		require.NoError(t, err)
		var out map[string]any
		require.NoError(t, json.Unmarshal(raw, &out))
		return out
	}
	waiting := prepare(&noteSink{})
	assert.Equal(t, "awaiting_person", waiting["status"])
	assert.Contains(t, waiting["note"], "Version 3 lacks 1 thing that version 2, the current version, defines: the rule late. ")
	ran := prepare(&noteSink{ran: true})
	assert.Equal(t, "ran", ran["status"])
	assert.NotContains(t, ran, "note")
}
