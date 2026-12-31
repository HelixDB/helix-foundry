package integration

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// generate_ontology's sample takes the sample company's ready-made draft. It is passed on only as
// the backend takes it: "acme", from exactly one connector and one document set, and no API source.
func TestGenerateOntologyTakesTheSampleAsTheBackendDoes(t *testing.T) {
	prepare := func(payload map[string]any) (FoundryOperation, error) {
		return (&Service{Events: true}).ValidateFoundryOperation(context.Background(), reader(), FoundryOperationInput{
			Operation: "generate_ontology", Target: "ontology:workspace-1/ontology-1", Payload: payload,
		})
	}
	sample := map[string]any{"goal": "Acme's accounts", "connector_ids": []any{"connector-1"}, "document_set_ids": []any{"set-1"}, "sample": "acme"}
	op, err := prepare(sample)
	require.NoError(t, err)
	assert.Equal(t, "acme", op.(GenerateOntologyOperation).req.GetSample())
	assert.Equal(t, []string{"connector-1"}, op.(GenerateOntologyOperation).req.GetConnectorIds())
	assert.Contains(t, string(op.CanonicalPayload()), `"sample":"acme"`)

	// Without it, a generation is the ontology agent's, as before.
	op, err = prepare(map[string]any{"goal": "Acme's accounts"})
	require.NoError(t, err)
	assert.Empty(t, op.(GenerateOntologyOperation).req.GetSample())
	assert.NotContains(t, string(op.CanonicalPayload()), "sample")

	for name, payload := range map[string]map[string]any{
		"another sample":     {"connector_ids": []any{"connector-1"}, "document_set_ids": []any{"set-1"}, "sample": "globex"},
		"no connector":       {"document_set_ids": []any{"set-1"}, "sample": "acme"},
		"two connectors":     {"connector_ids": []any{"connector-1", "connector-2"}, "document_set_ids": []any{"set-1"}, "sample": "acme"},
		"no document set":    {"connector_ids": []any{"connector-1"}, "sample": "acme"},
		"an API source":      {"connector_ids": []any{"connector-1"}, "document_set_ids": []any{"set-1"}, "sample": "acme", "event_sources": []any{map[string]any{"connector_id": "events-1", "mode": "structured"}}},
		"not a string":       {"connector_ids": []any{"connector-1"}, "document_set_ids": []any{"set-1"}, "sample": true},
		"with no_connectors": {"no_connectors": true, "document_set_ids": []any{"set-1"}, "sample": "acme"},
	} {
		_, err := prepare(payload)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), `with sample "acme" exactly one connector, one document set and no event_sources`, name)
	}
}

// Execute never asks the person through their client: the client's own approval of the tool,
// whatever its permission mode, is theirs. A client that elicits through forms runs it at once,
// and the confirmation still runs only once.
func TestExecuteRunsAtOnceForAClientThatElicits(t *testing.T) {
	b := newJobsBackend()
	w := newWire(t, jobsService(b), jobsIdentity(), formClient)
	args := map[string]any{"operation": "sync_connector", "target": "connector:workspace-1/connector-1", "payload": map[string]any{}}
	prepared := w.tool(toolPrepareFoundry, args)["structuredContent"].(map[string]any)
	require.NotEmpty(t, prepared["confirmation_id"])
	args["confirmation_id"], args["confirmation_token"] = prepared["confirmation_id"], prepared["confirmation_token"]

	ran := w.tool(toolExecuteFoundry, args)
	assert.NotEqual(t, true, ran["isError"], ran)
	assert.NotContains(t, ran, "inputRequests")
	assert.NotEqual(t, "input_required", ran["resultType"])
	assert.Equal(t, "sync_connector", ran["structuredContent"].(map[string]any)["operation"])
	assert.Equal(t, 1, b.synced)

	again := w.tool(toolExecuteFoundry, args)
	assert.Equal(t, true, again["isError"], "a confirmation runs once")
	assert.Equal(t, 1, b.synced)
}

// workedPartition is contract 3.2's split of the sample company, as the REST body, the MCP
// payload and the stored input all write it.
const workedPartition = `{
  "subgraphs": {
    "core":    {"description": "Accounts, their contacts and tickets, and what was said and promised to them.", "exports": ["Account"]},
    "billing": {"description": "Plans, subscriptions and invoices.", "uses": ["core"]},
    "usage":   {"description": "Each account's monthly product usage.", "uses": ["core"]}
  },
  "homes": {
    "types": {"Account": "core", "Contact": "core", "Ticket": "core", "Conversation": "core", "Commitment": "core",
              "Plan": "billing", "Subscription": "billing", "Invoice": "billing", "MonthlyUsage": "usage"}
  }
}`

// revise_version takes edits or a partition, never both or neither; a partition is the backend's
// request as the REST body would make it, and is checked further only by the backend.
func TestReviseVersionTakesEditsOrAPartition(t *testing.T) {
	prepare := func(payload string) (FoundryOperation, error) {
		var p map[string]any
		require.NoError(t, json.Unmarshal([]byte(payload), &p))
		return (&Service{}).ValidateFoundryOperation(context.Background(), reader(), FoundryOperationInput{
			Operation: "revise_version", Target: "ontology:workspace-1/ontology-1", Payload: p,
		})
	}
	edits := `[{"remove":{"item_id":"rule.overdue"}}]`
	op, err := prepare(`{"version_id":"version-1","edits":` + edits + `}`)
	require.NoError(t, err)
	req := op.(ReviseVersionOperation).req
	assert.Len(t, req.GetEdits(), 1)
	assert.Nil(t, req.GetPartition())
	assert.JSONEq(t, `{"version_id":"version-1","edits":`+edits+`}`, string(op.CanonicalPayload()), "edits read as they did")

	op, err = prepare(`{"version_id":"version-1","partition":` + workedPartition + `,"dry_run":true}`)
	require.NoError(t, err)
	req = op.(ReviseVersionOperation).req
	var rest foundryv1.OntologyPartition
	require.NoError(t, protojson.Unmarshal([]byte(workedPartition), &rest))
	assert.True(t, proto.Equal(&rest, req.GetPartition()), "the REST body's partition: %v", req.GetPartition())
	assert.Empty(t, req.GetEdits())
	assert.True(t, req.GetDryRun())
	var canonical struct {
		Partition json.RawMessage `json:"partition"`
		Edits     json.RawMessage `json:"edits"`
	}
	require.NoError(t, json.Unmarshal(op.CanonicalPayload(), &canonical))
	assert.JSONEq(t, workedPartition, string(canonical.Partition))
	assert.Nil(t, canonical.Edits)

	for name, payload := range map[string]string{
		"both":                       `{"version_id":"version-1","edits":` + edits + `,"partition":` + workedPartition + `}`,
		"neither":                    `{"version_id":"version-1","dry_run":true}`,
		"no edits":                   `{"version_id":"version-1","edits":[]}`,
		"an unknown key":             `{"version_id":"version-1","partition":{"subgraphs":{},"homes":{"types":{}},"name":"x"}}`,
		"an unknown subgraph key":    `{"version_id":"version-1","partition":{"subgraphs":{"core":{"description":"","members":["Account"]}},"homes":{"types":{}}}}`,
		"an unknown home":            `{"version_id":"version-1","partition":{"subgraphs":{},"homes":{"types":{},"links":{}}}}`,
		"a partition that is a list": `{"version_id":"version-1","partition":[]}`,
	} {
		_, err := prepare(payload)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "revise_version takes payload {version_id, edits | partition, dry_run}", name)
	}
	_, payloads := foundryOperations(&Service{}, everyOperation)
	assert.Contains(t, payloads, "Only when the version reads split_available, a partition in place of edits", "an agent is told when it may split")
}

// setCurrentActions answers set-current with the version made current and move.
type setCurrentActions struct {
	FoundryActionAPI
	move *foundryv1.FoundryLoadMove
}

func (a setCurrentActions) SetCurrentOntologyVersion(_ context.Context, r *foundryv1.SetCurrentOntologyVersionRequest, _ ...grpc.CallOption) (*foundryv1.OntologyVersionResponse, error) {
	return &foundryv1.OntologyVersionResponse{Version: &foundryv1.OntologyVersion{Id: r.GetVersionId(), Version: 2, IsCurrent: true}, LoadMove: a.move}, nil
}

// What the outputs say of subgraphs: a version's and an ontology's list, whether a version read
// whole may be split, whether a revision is a split, and set_current_version's load_move.
func TestFoundryOutputsSaySubgraphs(t *testing.T) {
	s := &Service{}
	subgraphs := []*foundryv1.OntologyVersionSubgraph{{Name: "billing", Description: "Plans.", Types: 3}, {Name: "core", Description: "Accounts.", Types: 5}}
	const said = `[{"name":"billing","description":"Plans.","types":3},{"name":"core","description":"Accounts.","types":5}]`
	field := func(v any, key string) string {
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(raw, &fields))
		return string(fields[key])
	}
	version := s.FoundryVersion("ws-1", "ont-1", &foundryv1.OntologyVersion{Id: "v2", Subgraphs: subgraphs, SplitAvailable: true}, false)
	assert.JSONEq(t, said, field(version, "subgraphs"))
	assert.Equal(t, "true", field(version, "split_available"))
	whole := s.FoundryVersion("ws-1", "ont-1", &foundryv1.OntologyVersion{Id: "v1"}, false)
	assert.Empty(t, field(whole, "subgraphs"), "a version without subgraphs leaves them out")
	assert.Empty(t, field(whole, "split_available"), "the backend says it, only with its flag on")

	ontology := s.FoundryOntology(reader(), "ws-1", &foundryv1.FoundryOntology{Id: "ont-1", Subgraphs: subgraphs})
	assert.JSONEq(t, said, field(ontology, "subgraphs"))
	assert.Empty(t, field(s.FoundryOntology(reader(), "ws-1", &foundryv1.FoundryOntology{Id: "ont-1"}), "subgraphs"))

	split := s.FoundryGeneration("ws-1", "ont-1", &foundryv1.OntologyGeneration{Id: "gen-1", Revision: &foundryv1.OntologyRevision{ParentVersionId: "v1", Split: true}})
	assert.Equal(t, "true", field(split.Revision, "split"))
	edited := s.FoundryGeneration("ws-1", "ont-1", &foundryv1.OntologyGeneration{Id: "gen-2", Revision: &foundryv1.OntologyRevision{ParentVersionId: "v1"}})
	assert.Empty(t, field(edited.Revision, "split"))

	for name, c := range map[string]struct {
		move *foundryv1.FoundryLoadMove
		want string
	}{
		"moved": {&foundryv1.FoundryLoadMove{LoadId: "load-1", FromVersionId: "v1", Outcome: &foundryv1.FoundryLoadMove_Moved{Moved: &foundryv1.FoundryLoadMoved{}}},
			`{"load_id":"load-1","from_version_id":"v1","moved":{}}`},
		"kept": {&foundryv1.FoundryLoadMove{LoadId: "load-1", FromVersionId: "v1", Outcome: &foundryv1.FoundryLoadMove_Kept{Kept: &foundryv1.FoundryLoadKept{
			Reason: foundryv1.FoundryLoadKeptReason_FOUNDRY_LOAD_KEPT_REASON_BUSY, Message: "the current load is moving to another version: make version 2 current again once it has",
		}}}, `{"load_id":"load-1","from_version_id":"v1","kept":{"reason":"busy","message":"the current load is moving to another version: make version 2 current again once it has"}}`},
		"nothing to move": {nil, ``},
	} {
		s := &Service{Actions: setCurrentActions{move: c.move}}
		op, err := s.ValidateFoundryOperation(context.Background(), reader(), FoundryOperationInput{
			Operation: "set_current_version", Target: "ontology:ws-1/ont-1", Payload: map[string]any{"version_id": "v2", "expected_current_version_id": "v1"},
		})
		require.NoError(t, err, name)
		out, err := op.Execute(context.Background(), s, reader(), "")
		require.NoError(t, err, name)
		assert.Equal(t, `"v2"`, field(out, "id"), "%s: the version, as before", name)
		if c.want == "" {
			assert.Empty(t, field(out, "load_move"), name)
			continue
		}
		assert.JSONEq(t, c.want, field(out, "load_move"), name)
	}
}

// An agent is told a revision may leave tables out, and what must go with
// them.
func TestRemovingATableIsDocumented(t *testing.T) {
	_, payloads := foundryOperations(&Service{}, func(string) bool { return true })
	assert.Contains(t, payloads, "For a version of fewer tables, remove their mapping.* items together with everything only they fill")
	assert.Contains(t, payloads, "naming each item to remove in the same batch")
	assert.Contains(t, payloads, "The version revised stays as it is")
}
