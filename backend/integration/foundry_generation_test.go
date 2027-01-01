package integration

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// generationBackend answers get_generation with one generation and its result version
// (versionErr when that can't be read), and records every method called.
type generationBackend struct {
	foundryv1.FoundryServiceClient
	generation *foundryv1.OntologyGeneration
	version    *foundryv1.OntologyVersion
	versionErr error
	called     []string
}

func (b *generationBackend) GetOntologyGeneration(context.Context, *foundryv1.GetOntologyGenerationRequest, ...grpc.CallOption) (*foundryv1.OntologyGenerationResponse, error) {
	b.called = append(b.called, "GetOntologyGeneration")
	return &foundryv1.OntologyGenerationResponse{Generation: b.generation}, nil
}

func (b *generationBackend) GetOntologyVersion(_ context.Context, req *foundryv1.GetOntologyVersionRequest, _ ...grpc.CallOption) (*foundryv1.OntologyVersionResponse, error) {
	b.called = append(b.called, "GetOntologyVersion "+req.GetId())
	if b.versionErr != nil {
		return nil, b.versionErr
	}
	return &foundryv1.OntologyVersionResponse{Version: b.version}, nil
}

func (b *generationBackend) ListConnectors(context.Context, *foundryv1.ListConnectorsRequest, ...grpc.CallOption) (*foundryv1.ListConnectorsResponse, error) {
	b.called = append(b.called, "ListConnectors")
	return &foundryv1.ListConnectorsResponse{Connectors: []*foundryv1.Connector{{Id: "connector-events", Kind: foundrymodel.ConnectorKindEvents}}}, nil
}

func (b *generationBackend) ListFoundryDocumentSets(context.Context, *foundryv1.ListFoundryDocumentSetsRequest, ...grpc.CallOption) (*foundryv1.ListFoundryDocumentSetsResponse, error) {
	b.called = append(b.called, "ListFoundryDocumentSets")
	return &foundryv1.ListFoundryDocumentSetsResponse{}, nil
}

var generationArgs = map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1", "generation_id": "generation-1"}

// draftVersion is generation-1's result version, an agent bundle whose definition is fields.
func draftVersion(t *testing.T, fields map[string]any) *foundryv1.OntologyVersion {
	t.Helper()
	definition := map[string]any{"format": "agent_bundle", "ontology_toml": "", "mappings_toml": "", "questions": []any{}}
	for k, v := range fields {
		definition[k] = v
	}
	s, err := structpb.NewStruct(definition)
	require.NoError(t, err)
	return &foundryv1.OntologyVersion{Id: "version-1", Version: 1, Format: foundryv1.OntologyFormat_ONTOLOGY_FORMAT_AGENT_BUNDLE, GenerationId: "generation-1",
		Definition: s}
}

// A generation succeeds when its draft is stored, whatever the draft's own status: the tool
// reads the result version and says how the draft ended, why a load would refuse it and what
// its last turn spent. Nothing is said of a draft that couldn't be read.
func TestGetGenerationSaysHowItsDraftEnded(t *testing.T) {
	succeeded := func() *foundryv1.OntologyGeneration {
		return &foundryv1.OntologyGeneration{Id: "generation-1", Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_SUCCEEDED,
			ResultVersionId: "version-1"}
	}
	rules := map[string]any{"count": 2.0, "evaluated": 2.0}
	usage := map[string]any{"input": 1200.0, "cache_read": 0.0, "cache_write": 0.0, "output": 300.0, "usd": 0.4213}

	t.Run("out of budget", func(t *testing.T) {
		b := &generationBackend{generation: succeeded(), version: draftVersion(t, map[string]any{"status": "budget_exhausted", "rules": rules, "usage": usage})}
		out := called(t, &Service{Foundry: b, ShowsCosts: true}, toolFoundryGetGeneration, generationArgs)["generation"].(map[string]any)
		assert.Equal(t, "succeeded", out["status"])
		assert.Equal(t, map[string]any{
			"version_id": "version-1", "status": "budget_exhausted", "usd": 0.4213,
			"load_refusal": "this draft ended as budget_exhausted; only a finished draft can be loaded",
		}, out["draft"])
		assert.Contains(t, b.called, "GetOntologyVersion version-1")
	})
	t.Run("finished", func(t *testing.T) {
		b := &generationBackend{generation: succeeded(), version: draftVersion(t, map[string]any{"status": "done", "rules": rules,
			"usage": map[string]any{"input": 0.0, "cache_read": 0.0, "cache_write": 0.0, "output": 0.0, "usd": 0.0}})}
		out := called(t, &Service{Foundry: b, ShowsCosts: true}, toolFoundryGetGeneration, generationArgs)["generation"].(map[string]any)
		assert.Equal(t, map[string]any{"version_id": "version-1", "status": "done"}, out["draft"],
			"it would load: no refusal, and a spend of nothing is left out, as on a model counted at no cost")
	})
	t.Run("a definition that records no spend", func(t *testing.T) {
		b := &generationBackend{generation: succeeded(), version: draftVersion(t, map[string]any{"status": "done"})}
		out := called(t, &Service{Foundry: b}, toolFoundryGetGeneration, generationArgs)["generation"].(map[string]any)
		assert.Equal(t, map[string]any{
			"version_id": "version-1", "status": "done", "load_refusal": "this draft records no evaluation of its rules; generate it again",
		}, out["draft"])
	})

	// Without the draft's own status nothing says whether a load would take it, so the tool
	// says nothing of the draft, and still answers.
	for name, lose := range map[string]func(*testing.T, *generationBackend, *Identity){
		"a caller who may not read versions": func(_ *testing.T, _ *generationBackend, identity *Identity) {
			identity.Authorize = func(_ context.Context, _ any, _ Grant, methods ...string) error {
				if slices.Contains(methods, "GetOntologyVersion") {
					return errCodeNotFound
				}
				return nil
			}
		},
		"a version that is gone": func(_ *testing.T, b *generationBackend, _ *Identity) {
			b.versionErr = status.Error(codes.NotFound, "version not found")
		},
		"a version read without its definition": func(_ *testing.T, b *generationBackend, _ *Identity) { b.version.Definition = nil },
		"a definition that doesn't say": func(t *testing.T, b *generationBackend, _ *Identity) {
			b.version = draftVersion(t, map[string]any{"rules": rules})
		},
		"a hand-written version": func(t *testing.T, b *generationBackend, _ *Identity) {
			b.version = draftVersion(t, map[string]any{"status": "done"})
			b.version.Format = foundryv1.OntologyFormat_ONTOLOGY_FORMAT_FOUNDRY_V1
		},
	} {
		t.Run(name, func(t *testing.T) {
			b, identity := &generationBackend{generation: succeeded(), version: draftVersion(t, map[string]any{"status": "done", "rules": rules})}, reader()
			lose(t, b, identity)
			got, _, err := (&Service{Foundry: b}).GetFoundryGeneration(context.Background(), identity, &Call{},
				GetFoundryGenerationInput{OntologyInput: OntologyInput{WorkspaceID: "workspace-1", OntologyID: "ontology-1"}, GenerationID: "generation-1"})
			require.NoError(t, err)
			assert.Equal(t, "succeeded", got.Generation.Status)
			assert.Equal(t, "version-1", got.Generation.ResultVersionID)
			assert.Nil(t, got.Generation.Draft)
		})
	}

	// Only a succeeded generation with a result version has a draft to read: a preview, and
	// one still running, read no version.
	for name, gen := range map[string]*foundryv1.OntologyGeneration{
		"a preview": {Id: "generation-1", Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_SUCCEEDED},
		"running":   {Id: "generation-1", Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_RUNNING, ResultVersionId: "version-1"},
		"failed":    {Id: "generation-1", Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_FAILED},
	} {
		b := &generationBackend{generation: gen, version: draftVersion(t, map[string]any{"status": "done", "rules": rules})}
		out := called(t, &Service{Foundry: b}, toolFoundryGetGeneration, generationArgs)["generation"].(map[string]any)
		assert.NotContains(t, out, "draft", name)
		assert.Equal(t, []string{"GetOntologyGeneration"}, b.called, name)
	}

	// A proposal succeeds without drafting: it says what it proposed, never that a draft was stored.
	for name, c := range map[string]struct {
		propose *foundryv1.OntologyGenerationPropose
		want    map[string]any
	}{
		"a plan":  {&foundryv1.OntologyGenerationPropose{Kind: "draft", ProposedPlanId: "plan-1"}, map[string]any{"kind": "draft", "plan_id": "plan-1"}},
		"a split": {&foundryv1.OntologyGenerationPropose{Kind: "split", VersionId: "version-1"}, map[string]any{"kind": "split", "version_id": "version-1"}},
	} {
		b := &generationBackend{generation: &foundryv1.OntologyGeneration{Id: "generation-1", Propose: c.propose,
			Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_SUCCEEDED}}
		out := called(t, &Service{Foundry: b}, toolFoundryGetGeneration, generationArgs)["generation"].(map[string]any)
		assert.Equal(t, c.want, out["proposal"], name)
		assert.NotContains(t, out, "draft", name)
		assert.NotContains(t, out, "result_version_id", name)
	}

	// The description sends an agent from succeeded to the draft.
	tools, err := connect(t, &Service{}, reader()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	i := slices.IndexFunc(tools.Tools, func(tool *mcp.Tool) bool { return tool.Name == toolFoundryGetGeneration })
	require.GreaterOrEqual(t, i, 0)
	assert.Contains(t, tools.Tools[i].Description, "a draft that ended budget_exhausted can't be loaded")
	assert.Contains(t, tools.Tools[i].Description, "not a stuck job")
	assert.Contains(t, tools.Tools[i].Description, "succeeded means a draft was stored, or a preview ended", "as status says it")
	assert.Contains(t, tools.Tools[i].Description, "One with proposal drafts nothing")
	schema := mustJSON(t, tools.Tools[i].OutputSchema)
	assert.Contains(t, schema, "read draft on helix_foundry_get_generation")
	assert.Contains(t, schema, "absent while its first attempt is still running", "no model is no sign that none was called")
	assert.Contains(t, schema, "absent when nothing about the draft stops a load", "a load is refused for more than the draft")
}

// compact is for polling: the inputs every call would repeat are left out, and the reads
// that name its API sources aren't made. The lists stay lists, which the output's schema
// requires, and the output says it is compact, so empty lists aren't read as no sources.
func TestGetGenerationCompact(t *testing.T) {
	generation := func() *foundryv1.OntologyGeneration {
		return &foundryv1.OntologyGeneration{Id: "generation-1", Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_SUCCEEDED,
			Goal: "Understand our customers.", Title: "Customers", ResultVersionId: "version-1",
			Tables:         []*foundryv1.OntologyGenerationTable{{ConnectorId: "connector-1", Table: "customers"}, {ConnectorId: "connector-events", Table: eventSourceTable}},
			DocumentSetIds: []string{"set-1"}, Documents: []*foundryv1.OntologyGenerationDocument{{Id: "document-1", SetId: "set-1"}},
			Questions: []*foundryv1.OntologyGenerationQuestion{{Id: "q1", Text: "Is a customer an account?", Blocking: true}}}
	}
	version := draftVersion(t, map[string]any{"status": "done", "rules": map[string]any{"count": 0.0, "evaluated": 0.0}})

	whole := &generationBackend{generation: generation(), version: version}
	out := called(t, &Service{Foundry: whole, Events: true}, toolFoundryGetGeneration, generationArgs)
	assert.NotContains(t, out, "compact")
	gen := out["generation"].(map[string]any)
	assert.Equal(t, "Understand our customers.", gen["goal"])
	assert.Len(t, gen["tables"], 2)
	assert.Equal(t, []any{"set-1"}, gen["document_set_ids"])
	assert.Len(t, gen["files"], 1)
	assert.Equal(t, []any{map[string]any{"event_source_id": "connector-events", "mode": "structured"}}, gen["event_sources"])
	assert.Contains(t, whole.called, "ListConnectors")
	assert.Contains(t, whole.called, "ListFoundryDocumentSets")

	args := map[string]any{"compact": true}
	for k, v := range generationArgs {
		args[k] = v
	}
	polled := &generationBackend{generation: generation(), version: version}
	out = called(t, &Service{Foundry: polled, Events: true}, toolFoundryGetGeneration, args)
	assert.Equal(t, true, out["compact"])
	gen = out["generation"].(map[string]any)
	assert.NotContains(t, gen, "goal")
	assert.NotContains(t, gen, "event_sources")
	assert.Equal(t, []any{}, gen["tables"])
	assert.Equal(t, []any{}, gen["document_set_ids"])
	assert.Equal(t, []any{}, gen["files"])
	assert.Equal(t, []string{"GetOntologyGeneration", "GetOntologyVersion version-1"}, polled.called, "neither the connectors nor the sets are read")
	// What a poll is for stays: how it stands, its questions and its draft.
	assert.Equal(t, "succeeded", gen["status"])
	assert.Equal(t, "Customers", gen["title"])
	assert.Equal(t, "version-1", gen["result_version_id"])
	assert.Len(t, gen["questions"], 1)
	assert.Equal(t, map[string]any{"version_id": "version-1", "status": "done"}, gen["draft"])
}

// A queued generation says how many the worker takes before it, as the backend counted them,
// and any generation when it first started and on what model. A list's generations, which the
// backend counts nothing for, say nothing of the queue.
func TestGetGenerationSaysWhenItStartedAndWhatIsAhead(t *testing.T) {
	started := timestamppb.New(jobCreated.AsTime().Add(90 * time.Second))
	get := func(gen *foundryv1.OntologyGeneration) map[string]any {
		return called(t, &Service{Foundry: &generationBackend{generation: gen}}, toolFoundryGetGeneration, generationArgs)["generation"].(map[string]any)
	}

	waiting := get(&foundryv1.OntologyGeneration{Id: "generation-1", Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_QUEUED,
		CreatedAt: jobCreated, NextAttemptAt: jobCreated, QueueAhead: new(int32(3))})
	assert.EqualValues(t, 3, waiting["queue_ahead"])
	assert.NotContains(t, waiting, "started_at", "it has never started")
	assert.NotContains(t, waiting, "model")

	next := get(&foundryv1.OntologyGeneration{Id: "generation-1", Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_QUEUED,
		CreatedAt: jobCreated, NextAttemptAt: jobCreated, QueueAhead: new(int32(0))})
	require.Contains(t, next, "queue_ahead", "none ahead is said, not left out")
	assert.EqualValues(t, 0, next["queue_ahead"])

	uncounted := get(&foundryv1.OntologyGeneration{Id: "generation-1", Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_QUEUED, CreatedAt: jobCreated})
	assert.NotContains(t, uncounted, "queue_ahead", "a backend that counted nothing")

	// The model is stored as an attempt ends, so a first attempt still running has none yet.
	first := get(&foundryv1.OntologyGeneration{Id: "generation-1", Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_RUNNING,
		CreatedAt: jobCreated, StartedAt: started, Attempts: 1})
	assert.Equal(t, "2026-11-24T09:31:30Z", first["started_at"])
	assert.NotContains(t, first, "model", "no attempt has ended")

	running := get(&foundryv1.OntologyGeneration{Id: "generation-1", Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_RUNNING,
		CreatedAt: jobCreated, StartedAt: started, Model: "claude-opus-5-5", Attempts: 2, QueueAhead: new(int32(3))})
	assert.Equal(t, "2026-11-24T09:31:30Z", running["started_at"])
	assert.Equal(t, "claude-opus-5-5", running["model"], "the attempt before it recorded it")
	assert.NotContains(t, running, "queue_ahead", "only a queued one waits behind others")

	// A client that took the wait as a task reads only the task's message while it is live.
	queued := &foundryv1.OntologyGeneration{Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_QUEUED}
	assert.Equal(t, "Generation queued", generationTaskMessage(queued))
	queued.QueueAhead = new(int32(3))
	assert.Equal(t, "Generation queued, 3 of your drafts are ahead of it", generationTaskMessage(queued))
	queued.QueueAhead = new(int32(1))
	assert.Equal(t, "Generation queued, 1 of your drafts is ahead of it", generationTaskMessage(queued))
	queued.QueueAhead = new(int32(0))
	assert.Equal(t, "Generation queued, waiting its turn", generationTaskMessage(queued))
	assert.Equal(t, "Generation running", generationTaskMessage(&foundryv1.OntologyGeneration{
		Status: foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_RUNNING, QueueAhead: new(int32(3))}))
}

// A task-capable client waiting on a queued generation is told how many are ahead in the
// task's message, the only thing tasks/get returns while it is live.
func TestAQueuedGenerationsTaskSaysWhatIsAhead(t *testing.T) {
	b := newJobsBackend()
	b.generation.Status, b.generation.QueueAhead = foundryv1.OntologyGenerationStatus_ONTOLOGY_GENERATION_STATUS_QUEUED, new(int32(2))
	w := newWire(t, jobsService(b), jobsIdentity(), tasksClient)
	args := map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1", "generation_id": "generation-1", "wait": true}
	answer := w.tool(toolFoundryGetGeneration, args)
	assert.Equal(t, "task", answer["resultType"])
	assert.Equal(t, "Generation queued, 2 of your drafts are ahead of it", answer["statusMessage"])

	b.set(func() { b.generation.QueueAhead = new(int32(0)) })
	state := w.call("tasks/get", map[string]any{"taskId": answer["taskId"]})
	assert.Equal(t, "working", state["status"])
	assert.Equal(t, "Generation queued, waiting its turn", state["statusMessage"])
}
