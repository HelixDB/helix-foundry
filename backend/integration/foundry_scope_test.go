package integration

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

var (
	sentAuto = &foundryv1.FoundryQuestionScope{Mode: &foundryv1.FoundryQuestionScope_Auto_{Auto: &foundryv1.FoundryQuestionScope_Auto{}}}
	sentAll  = &foundryv1.FoundryQuestionScope{Mode: &foundryv1.FoundryQuestionScope_All_{All: &foundryv1.FoundryQuestionScope_All{}}}
	sentPick = func(names ...string) *foundryv1.FoundryQuestionScope {
		return &foundryv1.FoundryQuestionScope{Mode: &foundryv1.FoundryQuestionScope_Pick_{Pick: &foundryv1.FoundryQuestionScope_Pick{Subgraphs: names}}}
	}
)

// A scope's mode and subgraphs go together: only pick names subgraphs, and it names some. What
// the names are is the API's to check, against the load's version.
func TestAskScopePairsSubgraphsWithPickOnly(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   *FoundryScopeIO
		want *foundryv1.FoundryQuestionScope
		err  string
	}{
		{name: "none keeps the thread's"},
		{name: "auto", in: &FoundryScopeIO{Mode: scopeAuto}, want: sentAuto},
		{name: "all", in: &FoundryScopeIO{Mode: scopeAll}, want: sentAll},
		{name: "pick", in: &FoundryScopeIO{Mode: scopePick, Subgraphs: []string{"billing", "core"}}, want: sentPick("billing", "core")},
		// A name the version lacks, or a repeat, is the API's to refuse, in its words.
		{name: "pick passes its names on", in: &FoundryScopeIO{Mode: scopePick, Subgraphs: []string{"nosuch", "nosuch"}}, want: sentPick("nosuch", "nosuch")},
		{name: "auto with subgraphs", in: &FoundryScopeIO{Mode: scopeAuto, Subgraphs: []string{"core"}}, err: `scope.subgraphs goes with mode "pick" only`},
		{name: "all with subgraphs", in: &FoundryScopeIO{Mode: scopeAll, Subgraphs: []string{"core"}}, err: `scope.subgraphs goes with mode "pick" only`},
		{name: "all with an empty list", in: &FoundryScopeIO{Mode: scopeAll, Subgraphs: []string{}}, err: `scope.subgraphs goes with mode "pick" only`},
		{name: "pick without subgraphs", in: &FoundryScopeIO{Mode: scopePick}, err: `scope.subgraphs goes with mode "pick" only`},
		{name: "pick of none", in: &FoundryScopeIO{Mode: scopePick, Subgraphs: []string{}}, err: `scope.subgraphs goes with mode "pick" only`},
		{name: "no mode", in: &FoundryScopeIO{}, err: `scope.mode is "auto", "pick" or "all"`},
		{name: "another mode", in: &FoundryScopeIO{Mode: "route"}, err: `scope.mode is "auto", "pick" or "all"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := askScope(tc.in)
			if tc.err != "" {
				var detailed detailedToolError
				require.ErrorAs(t, err, &detailed)
				assert.Equal(t, errCodeInvalidArguments, detailed.code)
				assert.Equal(t, tc.err, detailed.message)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.True(t, proto.Equal(tc.want, got), "%v", got)
		})
	}
}

// A question returns the scope it was sent, in the tool's own words; none when none was.
func TestAQuestionSaysTheScopeItWasSent(t *testing.T) {
	for _, tc := range []struct {
		name string
		sent *foundryv1.FoundryQuestionScope
		want *FoundryScopeIO
	}{
		{name: "none"},
		{name: "no mode", sent: &foundryv1.FoundryQuestionScope{}},
		{name: "auto", sent: sentAuto, want: &FoundryScopeIO{Mode: scopeAuto}},
		{name: "all", sent: sentAll, want: &FoundryScopeIO{Mode: scopeAll}},
		{name: "pick", sent: sentPick("usage"), want: &FoundryScopeIO{Mode: scopePick, Subgraphs: []string{"usage"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, questionScope(tc.sent))
			assert.Equal(t, tc.want, (&Service{}).FoundryQuestion(&foundryv1.FoundryQuestion{Id: "question-1", Scope: tc.sent}).Scope)
		})
	}
}

// scopeBackend asks a question as the API does, keeping the scope it was sent, and answers it
// at once with its result's scope: where it read.
type scopeBackend struct {
	foundryv1.FoundryServiceClient
	asked []*foundryv1.AskFoundryQuestionRequest
}

func (b *scopeBackend) question() *foundryv1.FoundryQuestion {
	return &foundryv1.FoundryQuestion{
		Id: "question-1", ThreadId: "question-1", Status: "cannot_answer", Scope: b.asked[len(b.asked)-1].GetScope(),
		ResultJson: `{"answer":null,"scope":{"mode":"route","opened":[{"subgraph":"core","by":"base"}],"unopened":["usage"]}}`,
	}
}

func (b *scopeBackend) AskFoundryQuestion(_ context.Context, r *foundryv1.AskFoundryQuestionRequest, _ ...grpc.CallOption) (*foundryv1.FoundryQuestionResponse, error) {
	b.asked = append(b.asked, r)
	return &foundryv1.FoundryQuestionResponse{Question: b.question()}, nil
}

func (b *scopeBackend) GetFoundryQuestion(context.Context, *foundryv1.GetFoundryQuestionRequest, ...grpc.CallOption) (*foundryv1.FoundryQuestionResponse, error) {
	return &foundryv1.FoundryQuestionResponse{Question: b.question()}, nil
}

func (*scopeBackend) GetFoundryAnswerSettings(context.Context, *foundryv1.GetFoundryAnswerSettingsRequest, ...grpc.CallOption) (
	*foundryv1.FoundryAnswerSettingsResponse, error) {
	return &foundryv1.FoundryAnswerSettingsResponse{Settings: &foundryv1.FoundryAnswerSettings{}}, nil
}

// helix_foundry_ask sends the API the scope it was given, or none to keep the thread's, and
// returns it as sent beside the result's own scope; a scope whose mode and subgraphs don't go
// together never reaches the API.
func TestAskSendsItsScope(t *testing.T) {
	ask := func(t *testing.T, b *scopeBackend, scope any) *mcp.CallToolResult {
		t.Helper()
		args := maps.Clone(askArgs)
		if scope != nil {
			args["scope"] = scope
		}
		result, err := questionSession(t, &Service{Foundry: b}).CallTool(context.Background(), &mcp.CallToolParams{Name: toolFoundryAsk, Arguments: args})
		require.NoError(t, err)
		return result
	}
	for _, tc := range []struct {
		name  string
		scope any
		sent  *foundryv1.FoundryQuestionScope
	}{
		{name: "none"},
		{name: "auto", scope: map[string]any{"mode": "auto"}, sent: sentAuto},
		{name: "all", scope: map[string]any{"mode": "all"}, sent: sentAll},
		{name: "pick", scope: map[string]any{"mode": "pick", "subgraphs": []string{"usage"}}, sent: sentPick("usage")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &scopeBackend{}
			result := ask(t, b, tc.scope)
			require.False(t, result.IsError, "%v", result.Content)
			require.Len(t, b.asked, 1)
			assert.True(t, proto.Equal(tc.sent, b.asked[0].GetScope()), "%v", b.asked[0].GetScope())
			out := result.StructuredContent.(map[string]any)
			if tc.scope == nil {
				assert.NotContains(t, out, "scope", "none was sent")
			} else {
				assert.Equal(t, mustJSON(t, tc.scope), mustJSON(t, out["scope"]))
			}
			// Where it read rides in the result as the engine wrote it.
			assert.Equal(t, "route", out["result"].(map[string]any)["scope"].(map[string]any)["mode"])
		})
	}
	for _, scope := range []map[string]any{
		{"mode": "auto", "subgraphs": []string{"core"}},
		{"mode": "all", "subgraphs": []string{}},
		{"mode": "pick"},
		{"mode": "pick", "subgraphs": []string{}},
	} {
		b := &scopeBackend{}
		result := ask(t, b, scope)
		require.True(t, result.IsError, "%v", scope)
		assert.Contains(t, mustJSON(t, result.Content), `scope.subgraphs goes with mode \"pick\" only`)
		assert.Empty(t, b.asked, "refused before it is asked")
	}
	// A mode the schema doesn't list is refused before the call.
	b := &scopeBackend{}
	args := maps.Clone(askArgs)
	args["scope"] = map[string]any{"mode": "route"}
	result, err := questionSession(t, &Service{Foundry: b}).CallTool(context.Background(), &mcp.CallToolParams{Name: toolFoundryAsk, Arguments: args})
	if err == nil {
		assert.True(t, result.IsError)
	}
	assert.Empty(t, b.asked)
}

// The ask tool says what its scope does and lists its modes; HTTP Ask, which takes none, says
// nothing of it.
func TestAskSaysWhatItsScopeDoes(t *testing.T) {
	listed, err := connect(t, &Service{}, reader()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	i := slices.IndexFunc(listed.Tools, func(tool *mcp.Tool) bool { return tool.Name == toolFoundryAsk })
	require.GreaterOrEqual(t, i, 0)
	ask := listed.Tools[i]
	assert.Contains(t, ask.Description, "On an ontology with subgraphs (helix_foundry_get_ontology's current_load.subgraphs), scope picks where the answer reads: "+
		"auto (the default; it routes and widens on a miss), pick (only these) or all. Leave it out in a thread to keep the thread's.")
	assert.Contains(t, ask.Description, "kind not_opened")
	var input struct {
		Properties map[string]struct {
			Properties map[string]struct {
				Enum []string `json:"enum"`
			} `json:"properties"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	require.NoError(t, json.Unmarshal([]byte(mustJSON(t, ask.InputSchema)), &input))
	assert.Equal(t, []string{"auto", "pick", "all"}, input.Properties["scope"].Properties["mode"].Enum)
	assert.NotContains(t, input.Required, "scope", "left out, a question keeps its thread's")
	assert.NotContains(t, askTodayText+askDocumentText, "scope")
}

// subgraphsBackend answers get_ontology for an ontology whose current load is of loadVersion:
// v-current is current, v-recent is among the newest listed, and v-old is read on its own.
type subgraphsBackend struct {
	foundryv1.FoundryServiceClient
	loadVersion string
	noLoad      bool
	partial     bool
	// told are the subgraphs the API tells a partial grantee of, by the
	// ontology and its version alike (none for source grants alone).
	told       []string
	versionErr error
	reads      []string
}

func subgraphsVersion(id string, names ...string) *foundryv1.OntologyVersion {
	v := &foundryv1.OntologyVersion{Id: id}
	for _, name := range names {
		v.Subgraphs = append(v.Subgraphs, &foundryv1.OntologyVersionSubgraph{Name: name, Types: 1})
	}
	return v
}

func (b *subgraphsBackend) GetFoundryOntology(context.Context, *foundryv1.GetFoundryOntologyRequest, ...grpc.CallOption) (*foundryv1.FoundryOntologyResponse, error) {
	o := &foundryv1.FoundryOntology{Id: "ontology-1", CurrentVersionId: proto.String("v-current"), Subgraphs: subgraphsVersion("v-current", "core", "sales").Subgraphs}
	if b.partial {
		// As the API answers one holding part of the load: the subgraphs it is told of.
		o.PartialAccess, o.Subgraphs = true, subgraphsVersion("", b.told...).Subgraphs
	}
	if !b.noLoad {
		o.CurrentLoad = &foundryv1.FoundryOntologyCurrentLoad{Id: "load-1", Version: "foundry-v1", VersionId: b.loadVersion}
	}
	return &foundryv1.FoundryOntologyResponse{Ontology: o}, nil
}

func (b *subgraphsBackend) GetCurrentOntologyVersion(context.Context, *foundryv1.GetCurrentOntologyVersionRequest, ...grpc.CallOption) (*foundryv1.OntologyVersionResponse, error) {
	return &foundryv1.OntologyVersionResponse{Version: subgraphsVersion("v-current", "core", "sales")}, nil
}

func (b *subgraphsBackend) ListOntologyVersions(context.Context, *foundryv1.ListOntologyVersionsRequest, ...grpc.CallOption) (*foundryv1.ListOntologyVersionsResponse, error) {
	return &foundryv1.ListOntologyVersionsResponse{Versions: []*foundryv1.OntologyVersion{
		subgraphsVersion("v-current", "core", "sales"), subgraphsVersion("v-recent", "billing", "core", "usage"), subgraphsVersion("v-whole"),
	}}, nil
}

func (b *subgraphsBackend) GetOntologyVersion(_ context.Context, r *foundryv1.GetOntologyVersionRequest, _ ...grpc.CallOption) (*foundryv1.OntologyVersionResponse, error) {
	b.reads = append(b.reads, r.GetId())
	if b.versionErr != nil {
		return nil, b.versionErr
	}
	switch {
	case b.partial:
		return &foundryv1.OntologyVersionResponse{Version: subgraphsVersion(r.GetId(), b.told...)}, nil
	case r.GetId() == "v-current":
		return &foundryv1.OntologyVersionResponse{Version: subgraphsVersion("v-current", "core", "sales")}, nil
	}
	return &foundryv1.OntologyVersionResponse{Version: subgraphsVersion(r.GetId(), "archive", "core")}, nil
}

func (b *subgraphsBackend) GetFoundryLoad(context.Context, *foundryv1.GetFoundryLoadRequest, ...grpc.CallOption) (*foundryv1.FoundryLoadResponse, error) {
	return &foundryv1.FoundryLoadResponse{Load: &foundryv1.FoundryLoad{Id: "load-1", VersionId: b.loadVersion}}, nil
}

func (b *subgraphsBackend) ListFoundryLoads(context.Context, *foundryv1.ListFoundryLoadsRequest, ...grpc.CallOption) (*foundryv1.ListFoundryLoadsResponse, error) {
	return &foundryv1.ListFoundryLoadsResponse{}, nil
}

func (b *subgraphsBackend) ListOntologyGenerations(context.Context, *foundryv1.ListOntologyGenerationsRequest, ...grpc.CallOption) (*foundryv1.ListOntologyGenerationsResponse, error) {
	return &foundryv1.ListOntologyGenerationsResponse{}, nil
}

func (b *subgraphsBackend) ListFoundryDocumentSets(context.Context, *foundryv1.ListFoundryDocumentSetsRequest, ...grpc.CallOption) (*foundryv1.ListFoundryDocumentSetsResponse, error) {
	return &foundryv1.ListFoundryDocumentSetsResponse{}, nil
}

// get_ontology's current_load names the subgraphs of the load's version, which a question of
// the load is asked with and may not be the current version: read from what get_ontology read
// already when it is the current version or among the newest, else on its own.
func TestGetOntologyNamesTheCurrentLoadsSubgraphs(t *testing.T) {
	input := OntologyInput{WorkspaceID: "workspace-1", OntologyID: "ontology-1"}
	var authorized [][]string
	identity := &Identity{
		Authorize: func(_ context.Context, _ any, _ Grant, methods ...string) error {
			authorized = append(authorized, methods)
			return nil
		},
		Allows: func(string, string, Grant) bool { return true },
	}
	for _, tc := range []struct {
		name, loadVersion string
		want              []string
		reads             []string
	}{
		{name: "the current version", loadVersion: "v-current", want: []string{"core", "sales"}},
		{name: "a newer one listed", loadVersion: "v-recent", want: []string{"billing", "core", "usage"}},
		{name: "a whole version", loadVersion: "v-whole"},
		{name: "an older one", loadVersion: "v-old", want: []string{"archive", "core"}, reads: []string{"v-old"}},
		{name: "a load that names no version", loadVersion: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authorized = nil
			b := &subgraphsBackend{loadVersion: tc.loadVersion}
			out, _, err := (&Service{Foundry: b}).GetFoundryOntology(context.Background(), identity, &Call{}, input)
			require.NoError(t, err)
			require.NotNil(t, out.Ontology.CurrentLoad)
			assert.Equal(t, tc.want, out.Ontology.CurrentLoad.Subgraphs)
			assert.Equal(t, tc.reads, b.reads)
			if tc.reads != nil {
				assert.Contains(t, authorized, []string{"GetOntologyVersion"}, "the version read on its own is authorized on its own")
			}
		})
	}

	b := &subgraphsBackend{noLoad: true}
	out, _, err := (&Service{Foundry: b}).GetFoundryOntology(context.Background(), identity, &Call{}, input)
	require.NoError(t, err)
	assert.Nil(t, out.Ontology.CurrentLoad)
	assert.Empty(t, b.reads)

	// The older version can't be read: get_ontology says so rather than leave its names out.
	_, _, err = (&Service{Foundry: &subgraphsBackend{loadVersion: "v-old", versionErr: status.Error(codes.Unavailable, "down")}}).
		GetFoundryOntology(context.Background(), identity, &Call{}, input)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	denied := errors.New("denied")
	refused := &Identity{
		Authorize: func(_ context.Context, _ any, _ Grant, methods ...string) error {
			if slices.Equal(methods, []string{"GetOntologyVersion"}) {
				return denied
			}
			return nil
		},
		Allows: func(string, string, Grant) bool { return true },
	}
	reads := &subgraphsBackend{loadVersion: "v-old"}
	_, _, err = (&Service{Foundry: reads}).GetFoundryOntology(context.Background(), refused, &Call{}, input)
	require.ErrorIs(t, err, denied)
	assert.Empty(t, reads.reads, "refused before it is read")

	// The output's schema takes the names, as a client reads them; list_ontologies, which reads
	// no version, names none.
	read := called(t, &Service{Foundry: &subgraphsBackend{loadVersion: "v-recent"}}, toolFoundryGetOntology,
		map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1"})
	assert.Equal(t, []any{"billing", "core", "usage"}, read["ontology"].(map[string]any)["current_load"].(map[string]any)["subgraphs"])
	assert.Nil(t, (&Service{}).FoundryOntology(identity, "workspace-1", &foundryv1.FoundryOntology{
		CurrentLoad: &foundryv1.FoundryOntologyCurrentLoad{Id: "load-1", VersionId: "v-current"},
	}).CurrentLoad.Subgraphs)
}

// A grantee's current_load names the subgraphs of the version its grants' load is read at, as
// its current_version has them: projected, for one that holds part of the load.
func TestAGranteesCurrentLoadNamesItsVersionsSubgraphs(t *testing.T) {
	key := grantKey()
	key.Authorize = func(_ context.Context, _ any, _ Grant, methods ...string) error {
		if slices.Contains(methods, "ListOntologyVersions") {
			return errors.New("denied")
		}
		return nil
	}
	b := &subgraphsBackend{loadVersion: "v-old"}
	out, _, err := (&Service{Foundry: b}).GetFoundryOntology(context.Background(), key, &Call{},
		OntologyInput{WorkspaceID: "01JZZZZZZZZZZZZZZZZZZZZZZW", OntologyID: "01JZZZZZZZZZZZZZZZZZZZZZZA"})
	require.NoError(t, err)
	require.NotNil(t, out.CurrentVersion)
	assert.Equal(t, []string{"archive", "core"}, out.Ontology.CurrentLoad.Subgraphs)
	assert.Equal(t, []string{"v-old"}, b.reads, "the version it reads already, read once")

	// One that holds part of the load by source grants alone is told of no subgraph, so is
	// offered nothing to pick from: a pick from them is refused (checkScopePick).
	out, _, err = (&Service{Foundry: &subgraphsBackend{loadVersion: "v-old", partial: true}}).GetFoundryOntology(context.Background(), key, &Call{},
		OntologyInput{WorkspaceID: "01JZZZZZZZZZZZZZZZZZZZZZZW", OntologyID: "01JZZZZZZZZZZZZZZZZZZZZZZA"})
	require.NoError(t, err)
	require.NotNil(t, out.Ontology.CurrentLoad)
	assert.True(t, out.Ontology.PartialAccess)
	assert.Nil(t, out.Ontology.CurrentLoad.Subgraphs)
	assert.Nil(t, out.Ontology.Subgraphs)

	// One holding part of it by a subgraph grant is told of that subgraph alone, by the
	// ontology and the load alike, and picks it.
	out, _, err = (&Service{Foundry: &subgraphsBackend{loadVersion: "v-old", partial: true, told: []string{"core"}}}).GetFoundryOntology(
		context.Background(), key, &Call{}, OntologyInput{WorkspaceID: "01JZZZZZZZZZZZZZZZZZZZZZZW", OntologyID: "01JZZZZZZZZZZZZZZZZZZZZZZA"})
	require.NoError(t, err)
	assert.Equal(t, []string{"core"}, out.Ontology.CurrentLoad.Subgraphs)
	require.Len(t, out.Ontology.Subgraphs, 1)
	assert.Equal(t, "core", out.Ontology.Subgraphs[0].Name)

	// One whose grants cover no load has none to name.
	out, _, err = (&Service{Foundry: &subgraphsBackend{noLoad: true}}).GetFoundryOntology(context.Background(), key, &Call{},
		OntologyInput{WorkspaceID: "01JZZZZZZZZZZZZZZZZZZZZZZW", OntologyID: "01JZZZZZZZZZZZZZZZZZZZZZZA"})
	require.NoError(t, err)
	assert.Nil(t, out.Ontology.CurrentLoad)
}
