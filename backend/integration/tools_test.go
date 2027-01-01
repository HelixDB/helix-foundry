package integration

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	protoschemas "github.com/helixdb/helix-foundry/backend/pb/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// everyTool is a user's identity on a host that grants everything, so every
// tool registers.
func everyTool() *Identity {
	return &Identity{User: true, HasPermission: func(Permission) bool { return true }}
}

// connect is a client of a server holding s's tools for identity.
func connect(t *testing.T, s *Service, identity *Identity) *mcp.ClientSession {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	s.AddTools(server, identity)
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	ctx := context.Background()
	_, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// What an agent reads of the tools names API sources only where it can use them.
func TestToolsNameAPISourcesOnlyOnAHostWithThem(t *testing.T) {
	listed := func(s *Service) string {
		tools, err := connect(t, s, everyTool()).ListTools(context.Background(), nil)
		require.NoError(t, err)
		raw, err := json.Marshal(tools.Tools)
		require.NoError(t, err)
		return string(raw)
	}
	words := []string{"API source", "create_event_source", "event_source", "send_pieces", "send token", "kind events", "or events", "clay"}
	local := listed(&Service{FoundryURL: "http://localhost:3000"})
	for _, word := range words {
		assert.NotContains(t, local, word)
	}
	assert.Contains(t, local, `"enum":["create_ontology","add_sample_data","sync_connector",`)
	assert.Contains(t, local, "- generate_ontology: {goal, connector_ids, document_set_ids, no_connectors, sample}")
	assert.Contains(t, local, "s3, sqlserver, snowflake, bigquery, clickhouse, mongodb, oracle, redshift, databricks, sap_hana, convex, shopify, klaviyo, meta_ads, google_ads, microsoft_ads, amazon_seller, paypal, mollie, triple_whale, sevdesk, dealhub, apollo (Apollo.io), rest or ebay.")
	hosted := listed(&Service{FoundryURL: "https://foundry.example", Events: true})
	for _, word := range words {
		assert.Contains(t, hosted, word)
	}
	// Neither names what a database runs on or a plan it needs.
	for _, word := range []string{"subscription", "shared cluster"} {
		assert.NotContains(t, local, word)
		assert.NotContains(t, hosted, word)
	}
	assert.Contains(t, hosted, `"enum":["create_ontology","create_event_source","add_sample_data","sync_connector",`)
}

// Clients and MCP directories show a tool's title beside its name: every Foundry tool has one,
// wherever it is offered.
func TestEveryToolHasATitle(t *testing.T) {
	var names []string
	// The use case tools need the backend's workflow RPCs, which listing them never calls.
	workflows := struct{ FoundryWorkflowBackendAPI }{}
	for _, s := range []*Service{
		{FoundryURL: "http://localhost:3000", Workflows: workflows},
		// No host has both API sources and the Assistant's helpers; one with every tool would.
		{FoundryURL: "https://foundry.example", Events: true, SignIn: true, Workflows: workflows, AgentHosts: true},
	} {
		listed, err := connect(t, s, everyTool()).ListTools(context.Background(), nil)
		require.NoError(t, err)
		require.NotEmpty(t, listed.Tools)
		names = names[:0]
		for _, tool := range listed.Tools {
			assert.NotEmpty(t, tool.Title, tool.Name)
			names = append(names, tool.Name)
		}
	}
	// The host with every tool lists each title's tool: none is left over.
	titled := make([]string, 0, len(toolTitles))
	for name := range toolTitles {
		titled = append(titled, name)
	}
	assert.ElementsMatch(t, titled, names)
}

// An agent picks a tool by its description, so the ones it starts from say first what they are
// for: the business's knowledge, to ask, look up and add to.
func TestEntryToolsSayWhatTheyAreFor(t *testing.T) {
	listed, err := connect(t, &Service{FoundryURL: "https://foundry.example", Events: true}, everyTool()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	tools := map[string]string{}
	for _, tool := range listed.Tools {
		tools[tool.Name] = tool.Description
	}
	for name, lead := range map[string]string{
		toolFoundryListOntologies: "Start here to use what a business knows: Helix Foundry holds its customers, accounts, people, deals, documents",
		toolFoundryAsk:            "Answer a question about a business from its Foundry ontology, with every claim citing",
		toolFoundryReadGraph:      "Look up exact records in a business's Foundry ontology:",
		toolFoundrySendPieces:     "Remember something for later in a business's Foundry ontology:",
		toolFoundryRecall:         "Recall what was remembered in a business's Foundry API source:",
	} {
		assert.True(t, strings.HasPrefix(tools[name], lead), name)
	}
	// Then what each takes, in one lead rather than two.
	assert.Contains(t, tools[toolFoundryListOntologies], "List the Foundry ontologies of one workspace, with their current version and load.")
	assert.Contains(t, tools[toolFoundryReadGraph], "read from a load with its version's rules applied. 1 to 20 reads in one call")
	assert.Contains(t, tools[toolFoundryAsk], "use it, in plain language, for questions about the user's customers")
	assert.Contains(t, tools[toolFoundryAsk], "write each date in full (2026-03-14)")
	assert.Contains(t, tools[toolFoundrySendPieces], "sent as JSON pieces (objects with an id) to a Foundry API source (a connector of kind events)")
	// A send token sees the send tool alone, so its description names no other.
	for name := range tools {
		if name != toolFoundrySendPieces {
			assert.NotContains(t, tools[toolFoundrySendPieces], name)
		}
	}
}

// The Analyst reads "today" as the day a question was asked, or its valid_at day when it has
// one (a follow-up takes its thread's), whatever its text states, and finds a document by its
// sections' text, never by its name: the ask tool says so, its question field asks for dates in
// full, and HTTP Ask's contract says both in the same words. valid_at's own field says nothing
// of "today": the shared text does.
func TestAskSaysWhatTodayMeans(t *testing.T) {
	assert.Contains(t, askTodayText, `"today" in a question is the day it is asked, or its valid_at day when it has one`)
	assert.Contains(t, askTodayText, "write each date in full (2026-03-14)")
	assert.Contains(t, askTodayText, "A question about a later day may be declined.")
	assert.Contains(t, askDocumentText, "quote its heading or a phrase from it, and name its document set")

	listed, err := connect(t, &Service{}, reader()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	i := slices.IndexFunc(listed.Tools, func(tool *mcp.Tool) bool { return tool.Name == toolFoundryAsk })
	require.GreaterOrEqual(t, i, 0)
	ask := listed.Tools[i]
	assert.Contains(t, ask.Description, askTodayText+" A follow-up is read the same way, as of its thread's valid_at day if it has one, whatever its thread said. "+askDocumentText)
	// No lookup by a document's name is promised: the engine has none.
	assert.NotContains(t, ask.Description, "by its title")
	var input struct {
		Properties map[string]struct{ Description string } `json:"properties"`
	}
	require.NoError(t, json.Unmarshal([]byte(mustJSON(t, ask.InputSchema)), &input))
	question := input.Properties["question"].Description
	assert.Equal(t, "The question, in plain language, each date written in full (2026-03-14).", question)
	assert.NotContains(t, input.Properties["valid_at"].Description, `"today"`)

	var contract struct {
		Paths map[string]map[string]struct {
			Description string `json:"description"`
			RequestBody struct {
				Content map[string]struct {
					Schema struct {
						Properties map[string]struct{ Description string } `json:"properties"`
					} `json:"schema"`
				} `json:"content"`
			} `json:"requestBody"`
		} `json:"paths"`
	}
	raw, err := os.ReadFile("../../contract/foundry-integration.openapi.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &contract))
	published := contract.Paths["/v1/ontologies/{ontologyId}/ask"]["post"]
	// HTTP Ask has no thread, so it says nothing of a follow-up.
	assert.Equal(t, askTodayText+" "+askDocumentText, published.Description)
	body := published.RequestBody.Content["application/json"].Schema.Properties
	assert.Equal(t, question, body["question"].Description, "the tool's own words")
	assert.NotContains(t, body["valid_at"].Description, `"today"`)
}

// A generation's status, attempts and error mean something only together: answering its
// questions queues it with attempts 0 again, and an attempt Helix stopped itself before its
// turn began is given back, so the tool says a queued one with no error waits its turn and one with an error runs again.
// It only describes, as Founder reads it too, and names no minutes: it serves revisions and
// installs whose drafts take longer.
func TestGenerationToolSaysWhatItsStatesMean(t *testing.T) {
	listed, err := connect(t, &Service{}, reader()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	i := slices.IndexFunc(listed.Tools, func(tool *mcp.Tool) bool { return tool.Name == toolFoundryGetGeneration })
	require.GreaterOrEqual(t, i, 0)
	description := listed.Tools[i].Description
	for _, text := range []string{
		"Queued with attempts 0 and no error, it waits its turn, or to carry on after its questions were answered.",
		"Queued or running with an error, its last attempt ended that way and Helix is running it again, a queued one at next_attempt_at.",
		"Running with attempts above 1, an earlier attempt failed or stopped and it is running again.",
		"relays them with",
	} {
		assert.Contains(t, description, text)
	}
	for _, text := range []string{"minutes", "ell the user"} {
		assert.NotContains(t, description, text)
	}
	schema := mustJSON(t, listed.Tools[i].OutputSchema)
	assert.Contains(t, schema, "While it is queued, when it is due to run: now or earlier while it waits its turn, later while it waits to run again after an attempt.")
}

// The default runner answers clients that read only content, not just those
// that read structuredContent.
func TestRunPutsTheOutputInContent(t *testing.T) {
	s := &Service{}
	want := FoundryReadGuideOutput{Notes: "from the tool", MaxReads: 3}
	result, out, err := s.Run(context.Background(), "tool", func(context.Context, *Call) (any, int, error) { return want, 1, nil })
	require.NoError(t, err)
	assert.Equal(t, want, out)
	require.Len(t, result.Content, 2)
	assert.Equal(t, untrustedContentNotice, result.Content[0].(*mcp.TextContent).Text)
	var got FoundryReadGuideOutput
	require.NoError(t, json.Unmarshal([]byte(result.Content[1].(*mcp.TextContent).Text), &got))
	assert.Equal(t, want.Notes, got.Notes)
	assert.Equal(t, want.MaxReads, got.MaxReads)
}

func TestRunGivesAFailureItsStableCode(t *testing.T) {
	s := &Service{}
	_, _, err := s.Run(context.Background(), "tool", func(context.Context, *Call) (any, int, error) { return nil, 0, errors.New("private") })
	require.EqualError(t, err, "internal_error")
	_, _, err = s.Run(context.Background(), "tool", func(context.Context, *Call) (any, int, error) { return make(chan int), 1, nil })
	require.EqualError(t, err, "internal_error", "an output that can't be encoded")
}

// connectorsBackend lists one connector of each sort, and fails the test's
// call if the API source's batches are read.
type connectorsBackend struct {
	foundryv1.FoundryServiceClient
	batches int
}

// GetFoundryAnswerSettings reads as a workspace that never set how its answers read.
func (*connectorsBackend) GetFoundryAnswerSettings(context.Context, *foundryv1.GetFoundryAnswerSettingsRequest, ...grpc.CallOption) (
	*foundryv1.FoundryAnswerSettingsResponse, error) {
	return &foundryv1.FoundryAnswerSettingsResponse{Settings: &foundryv1.FoundryAnswerSettings{}}, nil
}

func (b *connectorsBackend) ListConnectors(context.Context, *foundryv1.ListConnectorsRequest, ...grpc.CallOption) (*foundryv1.ListConnectorsResponse, error) {
	return &foundryv1.ListConnectorsResponse{Connectors: []*foundryv1.Connector{
		{Id: "stripe-1", Kind: "stripe", Name: "Stripe"},
		{Id: "source-1", Kind: "events", Name: "Source", Config: &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Events{Events: &foundryv1.EventsConnectorConfig{}}}},
	}}, nil
}

func (b *connectorsBackend) ListFoundryEventBatches(context.Context, *foundryv1.ListFoundryEventBatchesRequest, ...grpc.CallOption) (*foundryv1.ListFoundryEventBatchesResponse, error) {
	b.batches++
	return &foundryv1.ListFoundryEventBatchesResponse{}, nil
}

// A host without API sources doesn't serve their batches, so listing connectors
// neither asks to call that method nor calls it, whatever the connectors are.
func TestListConnectorsReadsBatchesOnlyOnAHostWithAPISources(t *testing.T) {
	for _, events := range []bool{false, true} {
		b := &connectorsBackend{}
		var authorized []string
		identity := &Identity{Authorize: func(_ context.Context, _ any, _ Grant, methods ...string) error {
			authorized = methods
			return nil
		}}
		out, count, err := (&Service{Foundry: b, Events: events}).ListFoundryConnectors(context.Background(), identity, &Call{}, FoundryWorkspaceInput{WorkspaceID: "workspace-1"})
		require.NoError(t, err)
		assert.Equal(t, 2, count)
		if events {
			assert.Contains(t, authorized, "ListFoundryEventBatches")
			assert.Equal(t, 1, b.batches)
			assert.NotNil(t, out.Connectors[1].EventSource)
			continue
		}
		assert.NotContains(t, authorized, "ListFoundryEventBatches")
		assert.Zero(t, b.batches)
		assert.Nil(t, out.Connectors[1].EventSource)
	}
}

// A connector says how many documents its syncs could not read and why, and
// nothing when they read them all.
func TestConnectorSaysItsMissedDocuments(t *testing.T) {
	s := &Service{}
	assert.Nil(t, s.FoundryConnector("workspace-1", &foundryv1.Connector{Id: "sevdesk-1"}).MissedDocuments)
	out := s.FoundryConnector("workspace-1", &foundryv1.Connector{Id: "sevdesk-1", MissedDocuments: []*foundryv1.ConnectorMissedDocuments{
		{Stream: "voucher_files", Count: 3, Reason: "sevdesk didn't answer"},
	}})
	assert.Equal(t, []FoundryMissedDocumentsOutput{{Stream: "voucher_files", Count: 3, Reason: "sevdesk didn't answer"}}, out.MissedDocuments)
}

// piecesBackend answers a list of an API source's pieces, keeping the request.
type piecesBackend struct {
	foundryv1.FoundryServiceClient
	req *foundryv1.ListFoundryEventPiecesRequest
	err error
	// pieces, when set, are the answer's, none left out.
	pieces []*foundryv1.FoundryEventSourcePiece
}

func (b *piecesBackend) ListFoundryEventPieces(_ context.Context, req *foundryv1.ListFoundryEventPiecesRequest, _ ...grpc.CallOption) (*foundryv1.ListFoundryEventPiecesResponse, error) {
	b.req = req
	if b.err != nil {
		return nil, b.err
	}
	if b.pieces != nil {
		return &foundryv1.ListFoundryEventPiecesResponse{Pieces: b.pieces}, nil
	}
	return &foundryv1.ListFoundryEventPiecesResponse{Truncated: true, Pieces: []*foundryv1.FoundryEventSourcePiece{
		{Id: "n-2", ReceivedAt: timestamppb.New(time.Date(2026, 11, 17, 9, 30, 0, 0, time.UTC)), Title: "Short emails", Text: "# Short emails\n\n- Piece: n-2\n\nShort emails"},
		{Id: "n-1", ReceivedAt: timestamppb.New(time.Date(2026, 11, 16, 9, 30, 0, 0, time.UTC)), Title: "Long emails", Text: "# Long emails\n", Synced: true},
	}}, nil
}

// Recall is a user's read of a Workspace's API source: the registry's check of the backend's
// list, which takes the query and the limit as given.
func TestRecallListsAnAPISourcesPieces(t *testing.T) {
	b := &piecesBackend{}
	var authorized []string
	var grant Grant
	identity := &Identity{Authorize: func(_ context.Context, _ any, g Grant, methods ...string) error {
		authorized, grant = methods, g
		return nil
	}}
	s := &Service{Foundry: b, Events: true}
	call := &Call{}
	out, count, err := s.RecallFoundryPieces(context.Background(), identity, call, RecallInput{WorkspaceID: "workspace-1", EventSourceID: "source-1", Query: "emails", Limit: 5})
	require.NoError(t, err)
	assert.Equal(t, []string{"ListFoundryEventPieces"}, authorized)
	assert.Equal(t, foundryUserOnly, grant)
	assert.Equal(t, "connector", call.ResourceKind)
	assert.Equal(t, "source-1", call.ResourceID)
	assert.True(t, proto.Equal(&foundryv1.ListFoundryEventPiecesRequest{WorkspaceId: "workspace-1", ConnectorId: "source-1", Query: "emails", Limit: 5}, b.req))
	assert.Equal(t, 2, count)
	assert.Equal(t, RecallOutput{ContentTrust: contentTrustUntrusted, EventSourceID: "source-1", Truncated: true, Pieces: []RecalledPieceOutput{
		{ID: "n-2", ReceivedAt: "2026-11-17T09:30:00Z", Title: "Short emails", Text: "# Short emails\n\n- Piece: n-2\n\nShort emails"},
		{ID: "n-1", ReceivedAt: "2026-11-16T09:30:00Z", Title: "Long emails", Text: "# Long emails\n", Synced: true},
	}}, out)

	// An agent's context holds less than the backend lists: the newest notes within 64 KiB of
	// text, and always the newest, saying the rest were left out.
	long := strings.Repeat("x", 40<<10)
	b.pieces = []*foundryv1.FoundryEventSourcePiece{{Id: "n-3", Text: long}, {Id: "n-2", Text: long}, {Id: "n-1", Text: "short"}}
	out, count, err = s.RecallFoundryPieces(context.Background(), identity, &Call{}, RecallInput{WorkspaceID: "workspace-1", EventSourceID: "source-1"})
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	assert.Equal(t, "n-3", out.Pieces[0].ID)
	assert.True(t, out.Truncated)
	b.pieces = []*foundryv1.FoundryEventSourcePiece{{Id: "n-9", Text: strings.Repeat("x", 100<<10)}}
	out, _, err = s.RecallFoundryPieces(context.Background(), identity, &Call{}, RecallInput{WorkspaceID: "workspace-1", EventSourceID: "source-1"})
	require.NoError(t, err)
	assert.Len(t, out.Pieces, 1)
	assert.False(t, out.Truncated)
	b.pieces = []*foundryv1.FoundryEventSourcePiece{}
	out, _, err = s.RecallFoundryPieces(context.Background(), identity, &Call{}, RecallInput{WorkspaceID: "workspace-1", EventSourceID: "source-1"})
	require.NoError(t, err)
	assert.Equal(t, []RecalledPieceOutput{}, out.Pieces, "no notes is an empty list, not null")

	// An id that is no id never reaches the backend, and a denial is the registry's.
	b.req = nil
	_, _, err = s.RecallFoundryPieces(context.Background(), identity, &Call{}, RecallInput{WorkspaceID: "workspace-1", EventSourceID: "not an id"})
	require.ErrorIs(t, err, errCodeInvalidArguments)
	identity.Authorize = func(context.Context, any, Grant, ...string) error { return errCodeNotFound }
	_, _, err = s.RecallFoundryPieces(context.Background(), identity, &Call{}, RecallInput{WorkspaceID: "workspace-1", EventSourceID: "source-1"})
	require.ErrorIs(t, err, errCodeNotFound)
	assert.Nil(t, b.req)

	// The backend's refusal of a source with no text field reaches the agent in its words.
	identity.Authorize = func(context.Context, any, Grant, ...string) error { return nil }
	b.err = status.Error(codes.FailedPrecondition, "this API source has no text field")
	_, _, err = s.RecallFoundryPieces(context.Background(), identity, &Call{}, RecallInput{WorkspaceID: "workspace-1", EventSourceID: "source-1"})
	require.ErrorContains(t, err, "this API source has no text field")
}

// Recall reads a Workspace's API source, so only a user who may browse the Workspace gets it,
// on a host with API sources: never a service key, a send token or an agent registration.
func TestRecallIsAUsersOnAHostWithAPISources(t *testing.T) {
	sendToken := &Identity{EventSource: &EventSourceIdentity{WorkspaceID: "workspace-1", ConnectorID: "source-1"}, HasPermission: func(Permission) bool { return false }}
	serviceKey := &Identity{ServiceKey: true, WorkspaceID: "workspace-1", HasPermission: func(Permission) bool { return true }}
	for name, tc := range map[string]struct {
		s        *Service
		identity *Identity
		want     bool
	}{
		"a user on a host with API sources": {&Service{FoundryURL: "https://foundry.example", Events: true}, everyTool(), true},
		"a user on a host without them":     {&Service{FoundryURL: "https://foundry.example"}, everyTool(), false},
		"a service key":                     {&Service{FoundryURL: "https://foundry.example", Events: true}, serviceKey, false},
		"a send token":                      {&Service{FoundryURL: "https://foundry.example", Events: true}, sendToken, false},
	} {
		_, listed := listedTools(t, tc.s, tc.identity)[toolFoundryRecall]
		assert.Equal(t, tc.want, listed, name)
	}
}

// What the backend relayed keeps a number no JSON reader would, as a string of it.
func TestUntrustedJSONKeepsNumbersExact(t *testing.T) {
	got := UntrustedJSON(`{"big":9007199254740993,"low":-9007199254740993,"safe":9007199254740991,"rate":0.5,"huge":1e400,"list":[12345678901234567890]}`)
	encoded, err := json.Marshal(got)
	require.NoError(t, err)
	assert.JSONEq(t, `{"big":"9007199254740993","low":"-9007199254740993","safe":9007199254740991,"rate":0.5,"huge":"1e400","list":["12345678901234567890"]}`, string(encoded))
	assert.Equal(t, map[string]string{"opaque_response": `{"a":1} trailing`}, UntrustedJSON(`{"a":1} trailing`))
	assert.Equal(t, map[string]string{"opaque_response": "not json"}, UntrustedJSON("not json"))
}

type graphBackend struct {
	foundryv1.FoundryServiceClient
	reads string
}

func (b *graphBackend) GetFoundryLoad(context.Context, *foundryv1.GetFoundryLoadRequest, ...grpc.CallOption) (*foundryv1.FoundryLoadResponse, error) {
	return &foundryv1.FoundryLoadResponse{Load: &foundryv1.FoundryLoad{Status: "ready"}}, nil
}

func (b *graphBackend) ReadFoundryGraph(_ context.Context, r *foundryv1.ReadFoundryGraphRequest, _ ...grpc.CallOption) (*foundryv1.ReadFoundryGraphResponse, error) {
	b.reads = r.GetReadsJson()
	return &foundryv1.ReadFoundryGraphResponse{ResultJson: `[{"count":9007199254740993}]`}, nil
}

// The SDK reads a call's arguments and a tool's output through float64s, which round a large
// integer. A read's filter reaches the backend as written, and a result reaches the client exact
// in content and structuredContent alike.
func TestReadGraphKeepsLargeIntegersExactBothWays(t *testing.T) {
	b := &graphBackend{}
	identity := everyTool()
	identity.Authorize = func(context.Context, any, Grant, ...string) error { return nil }
	session := connect(t, &Service{Foundry: b}, identity)
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: toolFoundryReadGraph, Arguments: json.RawMessage(
		`{"workspace_id":"workspace-1","ontology_id":"ontology-1","load_id":"load-1","reads":[{"query":{"value":9007199254740993}}]}`)})
	require.NoError(t, err)
	require.False(t, result.IsError, result.Content)
	assert.JSONEq(t, `[{"query":{"value":9007199254740993}}]`, b.reads)
	assert.Contains(t, b.reads, "9007199254740993")

	text := result.Content[len(result.Content)-1].(*mcp.TextContent).Text
	assert.Contains(t, text, `"count":"9007199254740993"`)
	structured, err := json.Marshal(result.StructuredContent)
	require.NoError(t, err)
	assert.Contains(t, string(structured), `"count":"9007199254740993"`)
}

type documentsBackend struct {
	foundryv1.FoundryServiceClient
	readBy   string
	setCalls int
}

func (b *documentsBackend) ListFoundryOntologyDocuments(context.Context, *foundryv1.ListFoundryOntologyDocumentsRequest, ...grpc.CallOption) (*foundryv1.ListFoundryDocumentsResponse, error) {
	return &foundryv1.ListFoundryDocumentsResponse{}, nil
}

func (b *documentsBackend) ListFoundryDocuments(context.Context, *foundryv1.ListFoundryDocumentsRequest, ...grpc.CallOption) (*foundryv1.ListFoundryDocumentsResponse, error) {
	b.setCalls++
	return &foundryv1.ListFoundryDocumentsResponse{}, nil
}

func (b *documentsBackend) ListFoundryDocumentSets(context.Context, *foundryv1.ListFoundryDocumentSetsRequest, ...grpc.CallOption) (*foundryv1.ListFoundryDocumentSetsResponse, error) {
	return &foundryv1.ListFoundryDocumentSetsResponse{Sets: []*foundryv1.FoundryDocumentSet{
		{Id: "set-1", ReadBy: []*foundryv1.FoundryDocumentSetReader{{OntologyId: b.readBy}}},
	}}, nil
}

// A set's documents are authorized as the call that lists them, and a key reaches only a set the
// ontology its grant is on reads.
func TestListDocumentsOfASet(t *testing.T) {
	list := func(identity *Identity, b *documentsBackend, set string) ([]string, error) {
		var authorized []string
		identity.Authorize = func(_ context.Context, _ any, _ Grant, methods ...string) error {
			authorized = methods
			return nil
		}
		_, _, err := (&Service{Foundry: b}).ListFoundryDocuments(context.Background(), identity, &Call{}, ListFoundryDocumentsInput{
			OntologyInput: OntologyInput{WorkspaceID: "workspace-1", OntologyID: "ontology-a"}, SetID: set,
		})
		return authorized, err
	}

	authorized, err := list(&Identity{}, &documentsBackend{}, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"ListFoundryOntologyDocuments"}, authorized)

	// A user: any set of the Workspace, as on the website, on the call's own check.
	user := &documentsBackend{readBy: "ontology-b"}
	authorized, err = list(&Identity{User: true}, user, "set-1")
	require.NoError(t, err)
	assert.Contains(t, authorized, "ListFoundryDocuments")
	assert.Equal(t, 1, user.setCalls)

	// A key: only a set the ontology reads.
	other := &documentsBackend{readBy: "ontology-b"}
	_, err = list(&Identity{ServiceKey: true}, other, "set-1")
	require.ErrorIs(t, err, errCodeNotFound)
	assert.Zero(t, other.setCalls)
	_, err = list(&Identity{ServiceKey: true}, &documentsBackend{readBy: "ontology-a"}, "another-set")
	require.ErrorIs(t, err, errCodeNotFound)

	reads := &documentsBackend{readBy: "ontology-a"}
	_, err = list(&Identity{ServiceKey: true}, reads, "set-1")
	require.NoError(t, err)
	assert.Equal(t, 1, reads.setCalls)
}

type createDirectory struct {
	Directory
	authorized int
}

func (d *createDirectory) AuthorizeCreate(context.Context, string, string) error {
	d.authorized++
	return nil
}

// A new database is a user's to make, whatever the host's check reads.
func TestCreateOntologyOnANewDatabaseIsUserOnly(t *testing.T) {
	all := func(Permission) bool { return true }
	input := FoundryOperationInput{Operation: "create_ontology", Target: "workspace:workspace-1", Payload: map[string]any{
		"name": "Ontology", "database": map[string]any{"name": "Database", "slug": "database", "project_name": "Project"},
	}}
	for name, identity := range map[string]*Identity{
		"a service key":         {ServiceKey: true, HasPermission: all},
		"an agent registration": {Agent: true, HasPermission: all},
		"no user":               {HasPermission: all},
		"a user who can't manage ontologies": {User: true, HasPermission: func(p Permission) bool {
			return p != PermissionWorkspaceOntologyManage
		}},
	} {
		t.Run(name, func(t *testing.T) {
			directory := &createDirectory{}
			_, err := (&Service{Directory: directory}).ValidateFoundryOperation(context.Background(), identity, input)
			require.ErrorIs(t, err, errCodeNotFound)
			assert.Zero(t, directory.authorized)
		})
	}
	directory := &createDirectory{}
	operation, err := (&Service{Directory: directory}).ValidateFoundryOperation(context.Background(), &Identity{User: true, HasPermission: all}, input)
	require.NoError(t, err)
	assert.IsType(t, NewDatabaseOntologyOperation{}, operation)
	assert.Equal(t, 1, directory.authorized)
}

// refusingDirectory makes a project, then no database.
type refusingDirectory struct{ Directory }

func (refusingDirectory) AuthorizeCreate(context.Context, string, string) error { return nil }

func (refusingDirectory) CreateProject(context.Context, string, string, string) (string, error) {
	return "project-1", nil
}

func (refusingDirectory) CreateDatabase(context.Context, string, string, string) (string, error) {
	refused, err := status.New(codes.FailedPrecondition, "this workspace has no active subscription").
		WithDetails(&errdetails.ErrorInfo{Reason: "NO_WORKSPACE_SUBSCRIPTION", Metadata: map[string]string{"state": "expired"}})
	if err != nil {
		return "", err
	}
	return "", refused.Err()
}

// A Workspace Helix makes no database for is told to contact Helix, never of a plan, and which
// project was made for it.
func TestCreateOntologySaysAWorkspaceGetsNoNewDatabase(t *testing.T) {
	for project, made := range map[string]string{
		"project_id":   "",
		"project_name": "; Foundry made project project-1, for database.project_id rather than making another",
	} {
		t.Run(project, func(t *testing.T) {
			s := &Service{Directory: refusingDirectory{}}
			operation, err := s.ValidateFoundryOperation(context.Background(), everyTool(), FoundryOperationInput{
				Operation: "create_ontology", Target: "workspace:workspace-1", Payload: map[string]any{
					"name": "Ontology", "database": map[string]any{"name": "Database", "slug": "database", project: "production"},
				}})
			require.NoError(t, err)
			_, err = operation.(NewDatabaseOntologyOperation).Execute(context.Background(), s, everyTool(), "confirmation-1")
			require.ErrorIs(t, err, errCodeFailedPrecondition)
			var refused detailedToolError
			require.ErrorAs(t, err, &refused)
			assert.Equal(t, NoNewDatabase+made, refused.message)
			assert.NotContains(t, refused.message, "subscription")
		})
	}
}

type tenantDirectory struct {
	Directory
	err error
}

func (d tenantDirectory) TenantWorkspace(context.Context, string) (string, error) { return "", d.err }

// Told a database doesn't exist, an agent may make another, so a failed lookup must not say so.
func TestCreateOntologyTellsAMissingDatabaseFromAFailedLookup(t *testing.T) {
	input := FoundryOperationInput{Operation: "create_ontology", Target: "tenant:tenant-1", Payload: map[string]any{"name": "Ontology"}}
	identity := &Identity{User: true, HasPermission: func(Permission) bool { return true }}
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"it doesn't exist", status.Error(codes.NotFound, "database not found"), errCodeNotFound},
		{"the store failed", errors.New("connection reset"), errCodeBackendUnavailable},
		{"the host's backend is down", status.Error(codes.Unavailable, "down"), errCodeBackendUnavailable},
		{"the call was cut", context.DeadlineExceeded, errCodeBackendUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := (&Service{Directory: tenantDirectory{err: tc.err}}).ValidateFoundryOperation(context.Background(), identity, input)
			assert.ErrorIs(t, err, tc.want)
		})
	}
}

// ontologyBackend answers get_ontology's reads once all of them are in flight, so a test fails
// unless they run at once.
type ontologyBackend struct {
	foundryv1.FoundryServiceClient
	missing bool
	mu      sync.Mutex
	calls   int
	all     chan struct{}
}

func (b *ontologyBackend) arrive(ctx context.Context) error {
	b.mu.Lock()
	b.calls++
	if b.calls == 5 {
		close(b.all)
	}
	b.mu.Unlock()
	select {
	case <-b.all:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5 * time.Second):
		return status.Error(codes.Internal, "the reads ran one at a time")
	}
}

func (b *ontologyBackend) GetFoundryOntology(context.Context, *foundryv1.GetFoundryOntologyRequest, ...grpc.CallOption) (*foundryv1.FoundryOntologyResponse, error) {
	if b.missing {
		return nil, status.Error(codes.NotFound, "ontology not found")
	}
	return &foundryv1.FoundryOntologyResponse{Ontology: &foundryv1.FoundryOntology{Id: "ontology-1"}}, nil
}

func (b *ontologyBackend) GetCurrentOntologyVersion(ctx context.Context, _ *foundryv1.GetCurrentOntologyVersionRequest, _ ...grpc.CallOption) (*foundryv1.OntologyVersionResponse, error) {
	return &foundryv1.OntologyVersionResponse{}, b.arrive(ctx)
}

func (b *ontologyBackend) ListOntologyVersions(ctx context.Context, _ *foundryv1.ListOntologyVersionsRequest, _ ...grpc.CallOption) (*foundryv1.ListOntologyVersionsResponse, error) {
	return &foundryv1.ListOntologyVersionsResponse{}, b.arrive(ctx)
}

func (b *ontologyBackend) ListFoundryLoads(ctx context.Context, _ *foundryv1.ListFoundryLoadsRequest, _ ...grpc.CallOption) (*foundryv1.ListFoundryLoadsResponse, error) {
	return &foundryv1.ListFoundryLoadsResponse{}, b.arrive(ctx)
}

func (b *ontologyBackend) ListOntologyGenerations(ctx context.Context, _ *foundryv1.ListOntologyGenerationsRequest, _ ...grpc.CallOption) (*foundryv1.ListOntologyGenerationsResponse, error) {
	return &foundryv1.ListOntologyGenerationsResponse{}, b.arrive(ctx)
}

func (b *ontologyBackend) ListFoundryDocumentSets(ctx context.Context, _ *foundryv1.ListFoundryDocumentSetsRequest, _ ...grpc.CallOption) (*foundryv1.ListFoundryDocumentSetsResponse, error) {
	return &foundryv1.ListFoundryDocumentSetsResponse{}, b.arrive(ctx)
}

func TestGetOntologyReadsAtOnceOnceItExists(t *testing.T) {
	identity := &Identity{
		Authorize: func(context.Context, any, Grant, ...string) error { return nil },
		Allows:    func(string, string, Grant) bool { return true },
	}
	input := OntologyInput{WorkspaceID: "workspace-1", OntologyID: "ontology-1"}
	b := &ontologyBackend{all: make(chan struct{})}
	out, _, err := (&Service{Foundry: b}).GetFoundryOntology(context.Background(), identity, &Call{}, input)
	require.NoError(t, err)
	assert.Equal(t, "ontology-1", out.Ontology.ID)
	assert.Equal(t, 5, b.calls)

	missing := &ontologyBackend{missing: true, all: make(chan struct{})}
	_, _, err = (&Service{Foundry: missing}).GetFoundryOntology(context.Background(), identity, &Call{}, input)
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.Zero(t, missing.calls, "an ontology that isn't there costs one read")
}

// A host's own tool runs as Foundry's do: it logs its call, and says its output is untrusted.
func TestAddReadToolRunsUnderRun(t *testing.T) {
	var logs bytes.Buffer
	s := &Service{Logger: slog.New(slog.NewTextHandler(&logs, nil))}
	type input struct {
		Name string `json:"name"`
	}
	type output struct {
		Hello string `json:"hello"`
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	AddReadTool(s, server, everyTool(), "host_tool", "Host tool", "A host's tool.", func(_ context.Context, _ *Identity, call *Call, in input) (output, int, error) {
		call.ResourceKind, call.ResourceID = "thing", in.Name
		if in.Name == "bad" {
			return output{}, 0, status.Error(codes.Internal, "private")
		}
		return output{Hello: in.Name}, 1, nil
	})
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	ctx := context.Background()
	_, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	listed, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, listed.Tools, 1)
	assert.True(t, listed.Tools[0].Annotations.ReadOnlyHint)
	assert.Equal(t, "Host tool", listed.Tools[0].Title)

	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "host_tool", Arguments: map[string]any{"name": "ada"}})
	require.NoError(t, err)
	require.False(t, result.IsError)
	require.Len(t, result.Content, 2)
	assert.Equal(t, untrustedContentNotice, result.Content[0].(*mcp.TextContent).Text)
	assert.JSONEq(t, `{"hello":"ada"}`, result.Content[1].(*mcp.TextContent).Text)
	assert.Contains(t, logs.String(), "Foundry tool call")
	assert.Contains(t, logs.String(), "tool=host_tool")
	assert.Contains(t, logs.String(), "resource_id=ada")

	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "host_tool", Arguments: map[string]any{"name": "bad"}})
	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.NotContains(t, result.Content[0].(*mcp.TextContent).Text, "private")
	assert.Contains(t, logs.String(), "error_code=internal_error")
}

// grantBackend answers as Foundry does for a key its own permissions refuse: one list for what
// it may read through its own grants, another for what source grants give it.
type grantBackend struct {
	FoundryBackendAPI
	granted      []*foundryv1.FoundryOntology
	grantedErr   error
	currentErr   error
	loadRequests int
}

type grantCtx struct{}

func (b *grantBackend) ListFoundryOntologies(ctx context.Context, _ *foundryv1.ListFoundryOntologiesRequest, _ ...grpc.CallOption) (*foundryv1.ListFoundryOntologiesResponse, error) {
	if ctx.Value(grantCtx{}) == nil {
		return &foundryv1.ListFoundryOntologiesResponse{Ontologies: []*foundryv1.FoundryOntology{{Id: "01JZZZZZZZZZZZZZZZZZZZZZZA", ProjectId: "own"}}}, nil
	}
	return &foundryv1.ListFoundryOntologiesResponse{Ontologies: b.granted}, b.grantedErr
}

func (b *grantBackend) GetFoundryOntology(context.Context, *foundryv1.GetFoundryOntologyRequest, ...grpc.CallOption) (*foundryv1.FoundryOntologyResponse, error) {
	return &foundryv1.FoundryOntologyResponse{Ontology: &foundryv1.FoundryOntology{PartialAccess: true, CurrentLoad: &foundryv1.FoundryOntologyCurrentLoad{Id: "load"}}}, nil
}

func (b *grantBackend) GetFoundryLoad(context.Context, *foundryv1.GetFoundryLoadRequest, ...grpc.CallOption) (*foundryv1.FoundryLoadResponse, error) {
	b.loadRequests++
	return &foundryv1.FoundryLoadResponse{Load: &foundryv1.FoundryLoad{Id: "load", VersionId: "version"}}, nil
}

func (b *grantBackend) GetOntologyVersion(context.Context, *foundryv1.GetOntologyVersionRequest, ...grpc.CallOption) (*foundryv1.OntologyVersionResponse, error) {
	return &foundryv1.OntologyVersionResponse{Version: &foundryv1.OntologyVersion{Id: "version"}}, nil
}

func (b *grantBackend) GetCurrentOntologyVersion(context.Context, *foundryv1.GetCurrentOntologyVersionRequest, ...grpc.CallOption) (*foundryv1.OntologyVersionResponse, error) {
	return nil, b.currentErr
}

func (b *grantBackend) ListOntologyVersions(context.Context, *foundryv1.ListOntologyVersionsRequest, ...grpc.CallOption) (*foundryv1.ListOntologyVersionsResponse, error) {
	return &foundryv1.ListOntologyVersionsResponse{}, nil
}

func (b *grantBackend) ListFoundryLoads(context.Context, *foundryv1.ListFoundryLoadsRequest, ...grpc.CallOption) (*foundryv1.ListFoundryLoadsResponse, error) {
	return &foundryv1.ListFoundryLoadsResponse{}, nil
}

func (b *grantBackend) ListOntologyGenerations(context.Context, *foundryv1.ListOntologyGenerationsRequest, ...grpc.CallOption) (*foundryv1.ListOntologyGenerationsResponse, error) {
	return &foundryv1.ListOntologyGenerationsResponse{}, nil
}

func (b *grantBackend) ListFoundryDocumentSets(context.Context, *foundryv1.ListFoundryDocumentSetsRequest, ...grpc.CallOption) (*foundryv1.ListFoundryDocumentSetsResponse, error) {
	return &foundryv1.ListFoundryDocumentSetsResponse{}, nil
}

// grantKey is a key with no permissions of its own, on a host with grants.
func grantKey(permissions ...Permission) *Identity {
	return &Identity{
		ServiceKey: true, WorkspaceID: "01JZZZZZZZZZZZZZZZZZZZZZZW",
		HasPermission: func(p Permission) bool { return slices.Contains(permissions, p) },
		Allows:        func(_, project string, _ Grant) bool { return project == "own" },
		AsGrantee:     func(ctx context.Context) context.Context { return context.WithValue(ctx, grantCtx{}, true) },
		IsGrantee:     func(context.Context) bool { return true },
		Authorize:     func(context.Context, any, Grant, ...string) error { return nil },
	}
}

// Grants stand in for database.query.read in what a key discovers, and nothing else.
func TestSourceGrantsListTheReadToolsOnly(t *testing.T) {
	tools := func(identity *Identity) []string {
		listed, err := connect(t, &Service{}, identity).ListTools(context.Background(), nil)
		require.NoError(t, err)
		names := make([]string, 0, len(listed.Tools))
		for _, tool := range listed.Tools {
			names = append(names, tool.Name)
		}
		return names
	}
	bare := grantKey()
	assert.NotContains(t, tools(bare), toolFoundryListOntologies)
	assert.NotContains(t, tools(bare), toolFoundryReadGraph)
	granted := grantKey()
	granted.FoundryGrants = true
	names := tools(granted)
	assert.Contains(t, names, toolFoundryListOntologies)
	assert.Contains(t, names, toolFoundryReadGraph)
	assert.Contains(t, names, toolFoundryAsk)
	assert.NotContains(t, names, toolFoundryConnect)
}

func TestAKeyListsWhatSourceGrantsGiveIt(t *testing.T) {
	workspace := "01JZZZZZZZZZZZZZZZZZZZZZZW"
	own, other := "01JZZZZZZZZZZZZZZZZZZZZZZA", "01JZZZZZZZZZZZZZZZZZZZZZZB"
	ids := func(out ListFoundryOntologiesOutput) []string {
		got := make([]string, 0, len(out.Ontologies))
		for _, o := range out.Ontologies {
			got = append(got, o.ID)
		}
		return got
	}
	list := func(b *grantBackend, identity *Identity, page string) (ListFoundryOntologiesOutput, error) {
		out, _, err := (&Service{Foundry: b}).ListFoundryOntologies(context.Background(), identity, &Call{},
			ListFoundryOntologiesInput{WorkspaceID: workspace, PageToken: page})
		return out, err
	}
	b := &grantBackend{granted: []*foundryv1.FoundryOntology{{Id: own, PartialAccess: true}, {Id: other, PartialAccess: true}}}
	out, err := list(b, grantKey(), "")
	require.NoError(t, err)
	assert.Equal(t, []string{own, other}, ids(out), "what it holds both ways shows once")
	assert.False(t, out.Ontologies[0].PartialAccess)
	assert.True(t, out.Ontologies[1].PartialAccess)
	out, err = list(b, grantKey(), "next")
	require.NoError(t, err)
	assert.Equal(t, []string{own}, ids(out), "grants list on the first page only")

	// Foundry can't say what grants give: a key with its own grant keeps its list, and one
	// reading only through grants gets the failure.
	failing := &grantBackend{grantedErr: status.Error(codes.Unavailable, "down")}
	out, err = list(failing, grantKey(PermissionDatabaseQueryRead), "")
	require.NoError(t, err)
	assert.Equal(t, []string{own}, ids(out))
	_, err = list(failing, grantKey(), "")
	require.Error(t, err)

	// A host without grants lists as it did.
	plain := grantKey()
	plain.AsGrantee = nil
	out, err = list(b, plain, "")
	require.NoError(t, err)
	assert.Equal(t, []string{own}, ids(out))
}

// An ontology's document count is told only where Foundry counted it: a grantee's comes without
// one, whatever share of the load its grants cover, so the tool leaves it out rather than say 0,
// and the HTTP contract publishes it optional, in the tool's words.
func TestAnUncountedOntologyHasNoDocumentCount(t *testing.T) {
	s := &Service{}
	documents := func(o *foundryv1.FoundryOntology) (any, bool) {
		var out map[string]any
		require.NoError(t, json.Unmarshal([]byte(mustJSON(t, s.FoundryOntology(reader(), "ws", o))), &out))
		n, ok := out["documents"]
		return n, ok
	}
	for _, partial := range []bool{false, true} {
		_, ok := documents(&foundryv1.FoundryOntology{Id: "o", PartialAccess: partial})
		assert.False(t, ok, "a grantee's count is unknown, never 0 (partial %v)", partial)
	}
	for _, n := range []int32{0, 3} {
		got, ok := documents(&foundryv1.FoundryOntology{Id: "o", Counts: &foundryv1.FoundryOntologyCounts{Documents: n}})
		assert.True(t, ok)
		assert.Equal(t, float64(n), got, "a counted 0 is said")
	}

	field, ok := reflect.TypeOf(FoundryOntologyOutput{}).FieldByName("Documents")
	require.True(t, ok)
	described := field.Tag.Get("jsonschema")
	for _, text := range []string{"Documents stored in the document sets the ontology's reading version was given", "absence means unknown, never none", "partial_access doesn't tell the two apart"} {
		assert.Contains(t, described, text)
	}
	listed, err := connect(t, s, reader()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	i := slices.IndexFunc(listed.Tools, func(tool *mcp.Tool) bool { return tool.Name == toolFoundryListOntologies })
	require.GreaterOrEqual(t, i, 0)
	var schema struct {
		Properties struct {
			Ontologies struct {
				Items struct {
					Required   []string                                `json:"required"`
					Properties map[string]struct{ Description string } `json:"properties"`
				} `json:"items"`
			} `json:"ontologies"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal([]byte(mustJSON(t, listed.Tools[i].OutputSchema)), &schema))
	item := schema.Properties.Ontologies.Items
	assert.NotContains(t, item.Required, "documents")
	assert.Equal(t, described, item.Properties["documents"].Description)

	var contract struct {
		Components struct {
			Schemas struct {
				Ontology struct {
					Required   []string `json:"required"`
					Properties map[string]struct {
						Type, Description string
					} `json:"properties"`
				} `json:"Ontology"`
			} `json:"schemas"`
		} `json:"components"`
	}
	raw, err := os.ReadFile("../../contract/foundry-integration.openapi.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &contract))
	published := contract.Components.Schemas.Ontology
	assert.NotContains(t, published.Required, "documents")
	assert.Equal(t, "integer", published.Properties["documents"].Type)
	// The same words, but the HTTP route in place of the tool.
	shared, _, found := strings.Cut(described, " Such a caller lists")
	require.True(t, found)
	assert.Equal(t, shared+" Such a caller lists the documents it may read with GET /v1/ontologies/{ontologyId}/documents.", published.Properties["documents"].Description)
}

func TestAGranteeGetsTheOntologyItsGrantsCover(t *testing.T) {
	input := OntologyInput{WorkspaceID: "01JZZZZZZZZZZZZZZZZZZZZZZW", OntologyID: "01JZZZZZZZZZZZZZZZZZZZZZZA"}
	get := func(b *grantBackend, identity *Identity) (GetFoundryOntologyOutput, error) {
		out, _, err := (&Service{Foundry: b}).GetFoundryOntology(context.Background(), identity, &Call{}, input)
		return out, err
	}
	denied := errors.New("denied")
	// Refused the owner's reads, admitted to the grantee's: only the load it holds, and its version.
	onlyGrantee := func(_ context.Context, _ any, _ Grant, methods ...string) error {
		if slices.Contains(methods, "ListOntologyVersions") {
			return denied
		}
		return nil
	}
	key := grantKey()
	key.Authorize = onlyGrantee
	b := &grantBackend{}
	out, err := get(b, key)
	require.NoError(t, err)
	assert.True(t, out.Ontology.PartialAccess)
	require.Len(t, out.Loads, 1)
	assert.Equal(t, "load", out.Loads[0].ID)
	require.NotNil(t, out.CurrentVersion)
	assert.Empty(t, out.Versions)
	assert.Empty(t, out.Generations)
	assert.Equal(t, 1, b.loadRequests)

	// Someone neither admits: the first refusal stands.
	key.IsGrantee = func(context.Context) bool { return false }
	_, err = get(&grantBackend{}, key)
	require.ErrorIs(t, err, denied)
	key.IsGrantee = nil
	_, err = get(&grantBackend{}, key)
	require.ErrorIs(t, err, denied)

	// A restricted member passes the host's checks; Foundry refuses what grants don't reach.
	restricted := grantKey()
	out, err = get(&grantBackend{currentErr: status.Error(codes.PermissionDenied, "no")}, restricted)
	require.NoError(t, err)
	assert.Len(t, out.Loads, 1)

	// Only a host with grants reads that refusal so.
	plain := grantKey()
	plain.IsGrantee = nil
	_, err = get(&grantBackend{currentErr: status.Error(codes.PermissionDenied, "no")}, plain)
	require.Error(t, err)
}

// testScope is what reader's WithScope puts on a context: the workspace and
// whether it is the write scope, so a backend can tell the caller's scope
// reached it.
type testScope struct {
	workspace string
	write     bool
}

type testScopeKey struct{}

// scopeOf is the scope reader's WithScope put on ctx, if any.
func scopeOf(ctx context.Context) (testScope, bool) {
	scope, ok := ctx.Value(testScopeKey{}).(testScope)
	return scope, ok
}

// reader is a user's identity on a host that grants every read.
func reader() *Identity {
	return &Identity{
		User: true, HasPermission: func(Permission) bool { return true },
		Authorize: func(context.Context, any, Grant, ...string) error { return nil },
		Allows:    func(string, string, Grant) bool { return true },
		WithScope: func(ctx context.Context, workspace string, write bool) context.Context {
			return context.WithValue(ctx, testScopeKey{}, testScope{workspace, write})
		},
	}
}

// called is a tool's structured output, as a client reads it: the SDK checked it against the
// tool's schema on the way.
func called(t *testing.T, s *Service, name string, arguments map[string]any) map[string]any {
	t.Helper()
	result, err := connect(t, s, reader()).CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: arguments})
	require.NoError(t, err)
	require.False(t, result.IsError, "%v", result.Content)
	raw, err := json.Marshal(result.StructuredContent)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

// loadBackend answers get_load with one load.
type loadBackend struct {
	foundryv1.FoundryServiceClient
	load *foundryv1.FoundryLoad
}

func (b *loadBackend) GetFoundryLoad(context.Context, *foundryv1.GetFoundryLoadRequest, ...grpc.CallOption) (*foundryv1.FoundryLoadResponse, error) {
	return &foundryv1.FoundryLoadResponse{Load: b.load}, nil
}

// A load's jobs count every document as done. What came of them is in documents: twelve sets
// of which the version reads two, so most of what was uploaded added nothing to the graph, and
// the caller is told how much, in all and set by set.
func TestGetLoadCountsWhatItMadeOfItsDocuments(t *testing.T) {
	load := &foundryv1.FoundryLoad{Id: "load-1", VersionId: "version-1", Status: "ready", Jobs: []*foundryv1.FoundryGraphJob{
		{Id: "load-1", Kind: "load", Status: "succeeded", Progress: &foundryv1.FoundryGraphJobProgress{DocumentsDone: 121, DocumentsTotal: 121}},
	}}
	load.DocumentSets = append(load.DocumentSets,
		&foundryv1.FoundryLoadDocumentSet{SetId: "set-01", Routed: true, Documents: 10, Read: 8, Duplicate: 1, Failed: 1, Reviews: 30},
		&foundryv1.FoundryLoadDocumentSet{SetId: "set-02", Routed: true, Documents: 12, Read: 10, Waiting: 2, Facts: 3, Attributes: 4, Reviews: 37, Unresolved: 5})
	for _, set := range []string{"03", "04", "05", "06", "07", "08", "09", "10", "11"} {
		load.DocumentSets = append(load.DocumentSets, &foundryv1.FoundryLoadDocumentSet{SetId: "set-" + set, Documents: 10, NotRead: 10})
	}
	load.DocumentSets = append(load.DocumentSets, &foundryv1.FoundryLoadDocumentSet{SetId: "set-12", Documents: 9, NotRead: 9})
	arguments := map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1", "load_id": "load-1"}

	out := called(t, &Service{Foundry: &loadBackend{load: load}}, toolFoundryGetLoad, arguments)
	documents, ok := out["documents"].(map[string]any)
	require.True(t, ok, "%v", out)
	for field, want := range map[string]float64{
		"total": 121, "read": 18, "not_read_by_version": 99, "duplicate": 1, "failed": 1, "waiting": 2,
		"facts_written": 3, "values_written": 4, "left_for_review": 67, "names_unresolved": 5,
	} {
		assert.Equal(t, want, documents[field], field)
	}
	sets := documents["sets"].([]any)
	require.Len(t, sets, 12)
	// Each set says how every one of its documents ended, so "12 documents, 10 read" explains itself.
	assert.Equal(t, map[string]any{
		"set_id": "set-01", "read_by_version": true, "documents": 10.0, "read": 8.0, "not_read_by_version": 0.0, "duplicate": 1.0,
		"failed": 1.0, "waiting": 0.0, "facts_written": 0.0, "values_written": 0.0, "left_for_review": 30.0, "names_unresolved": 0.0,
	}, sets[0])
	assert.Equal(t, map[string]any{
		"set_id": "set-02", "read_by_version": true, "documents": 12.0, "read": 10.0, "not_read_by_version": 0.0, "duplicate": 0.0,
		"failed": 0.0, "waiting": 2.0, "facts_written": 3.0, "values_written": 4.0, "left_for_review": 37.0, "names_unresolved": 5.0,
	}, sets[1])
	assert.Equal(t, map[string]any{
		"set_id": "set-12", "read_by_version": false, "documents": 9.0, "read": 0.0, "not_read_by_version": 9.0, "duplicate": 0.0,
		"failed": 0.0, "waiting": 0.0, "facts_written": 0.0, "values_written": 0.0, "left_for_review": 0.0, "names_unresolved": 0.0,
	}, sets[11])
	for _, set := range sets {
		set := set.(map[string]any)
		assert.Equal(t, set["documents"], set["read"].(float64)+set["not_read_by_version"].(float64)+set["duplicate"].(float64)+
			set["failed"].(float64)+set["waiting"].(float64), "%v adds up", set["set_id"])
	}
	unread := 0
	for _, set := range sets {
		if !set.(map[string]any)["read_by_version"].(bool) {
			unread++
		}
	}
	assert.Equal(t, 10, unread, "the sets the version doesn't read are named")

	// A load that holds no documents, or one read in part, says nothing of them.
	out = called(t, &Service{Foundry: &loadBackend{load: &foundryv1.FoundryLoad{Id: "load-1", Status: "ready"}}}, toolFoundryGetLoad, arguments)
	assert.NotContains(t, out, "documents")

	// What the tool says of itself tells an agent to report them, and what each number is: the
	// reviews are counted as the documents were written, not as they stand, the unresolved names
	// are among them, a fact counts once a document, and absence is not "no documents".
	tools, err := connect(t, &Service{}, reader()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	for _, tool := range tools.Tools {
		if tool.Name != toolFoundryGetLoad {
			continue
		}
		assert.Contains(t, tool.Description, "not_read_by_version")
		assert.Contains(t, tool.Description, "not the number still open")
		schema := mustJSON(t, tool.OutputSchema)
		for _, says := range []string{
			"This is not the number of open reviews", "stays counted until the load writes the decision",
			"overlaps left_for_review", "a fact two documents state counts twice", "absence does not say nothing was left unread",
			// Values written are evidence, also of values documents disagree on.
			"It counts evidence, not the properties that hold a value", "the property holds no value (or keeps its table row's)",
			"one prop_conflict review is left and, until a person chooses, the property holds no value (or keeps its table row's)", "helix_foundry_list_documents without set_id gives each document's value_conflicts and values_held_back",
			"only the values that differ from the row's", "The set's part of values_written",
		} {
			assert.Contains(t, schema, says)
		}
		assert.NotContains(t, schema, "in conflict is a review, not a value written")
		assert.Contains(t, tool.Description, "values_written: evidence, counted even where documents disagree and the property holds no value")
	}
	// A document's extraction says where its values went, and what each count is not.
	for _, tool := range tools.Tools {
		if tool.Name != toolFoundryListDocuments {
			continue
		}
		schema := mustJSON(t, tool.OutputSchema)
		for _, says := range []string{
			`"values_held_back"`, `"value_conflicts"`, `"values_left_out"`, `"entities_created"`, "on the document committed second",
			"it is not the number of conflicts still open", "see value_conflicts", "scored under the bar, or its passage doesn't name whose value it is",
			"An entity an earlier document created is not counted", "leaves no review and is not counted",
		} {
			assert.Contains(t, schema, says)
		}
		assert.NotContains(t, schema, `"values_held":`, "held reads as stored: the field is values_held_back")
	}
}

// A load that left rows of its tables out says how many, by mapping, and why for a few; one
// that left none says 0, and one that doesn't count them says nothing.
func TestGetLoadCountsTheRowsItLeftOut(t *testing.T) {
	arguments := map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1", "load_id": "load-1"}
	get := func(left *foundryv1.FoundryLoadRowsLeftOut) map[string]any {
		return called(t, &Service{Foundry: &loadBackend{load: &foundryv1.FoundryLoad{Id: "load-1", Status: "ready", RowsLeftOut: left}}}, toolFoundryGetLoad, arguments)
	}
	assert.NotContains(t, get(nil), "rows_left_out")
	assert.Equal(t, map[string]any{"count": 0.0, "mappings": []any{}}, get(&foundryv1.FoundryLoadRowsLeftOut{})["rows_left_out"])
	assert.Equal(t, map[string]any{"count": 3.0, "mappings": []any{
		map[string]any{"mapping": "surveys", "count": 2.0, "examples": []any{"row 4: the same key"}},
		map[string]any{"mapping": "people", "count": 1.0},
	}}, get(&foundryv1.FoundryLoadRowsLeftOut{Count: 3, Mappings: []*foundryv1.FoundryMappingRowsLeftOut{
		{Mapping: "surveys", Count: 2, Examples: []string{"row 4: the same key"}}, {Mapping: "people", Count: 1},
	}})["rows_left_out"])

	many := &foundryv1.FoundryLoadRowsLeftOut{Count: 30}
	for i := range 30 {
		many.Mappings = append(many.Mappings, &foundryv1.FoundryMappingRowsLeftOut{Mapping: fmt.Sprint("m", i), Count: 1})
	}
	left := get(many)["rows_left_out"].(map[string]any)
	assert.Equal(t, 30.0, left["count"], "the count is every mapping's")
	assert.Len(t, left["mappings"], maxRowsLeftOutMappings)

	tools, err := connect(t, &Service{}, reader()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	i := slices.IndexFunc(tools.Tools, func(tool *mcp.Tool) bool { return tool.Name == toolFoundryGetLoad })
	require.GreaterOrEqual(t, i, 0)
	assert.Contains(t, tools.Tools[i].Description, "rows_left_out counts the rows, or parts of rows, of its tables it couldn't write")
}

// versionBackend answers get_version with one version, and with its generation (generationErr
// when that can't be read), counting how often the generation was read.
type versionBackend struct {
	foundryv1.FoundryServiceClient
	version       *foundryv1.OntologyVersion
	generation    *foundryv1.OntologyGeneration
	generationErr error
	generations   int
}

func (b *versionBackend) GetOntologyVersion(context.Context, *foundryv1.GetOntologyVersionRequest, ...grpc.CallOption) (*foundryv1.OntologyVersionResponse, error) {
	return &foundryv1.OntologyVersionResponse{Version: b.version}, nil
}

// GetFoundryOntology answers with no current version, so get_version compares with nothing.
func (b *versionBackend) GetFoundryOntology(context.Context, *foundryv1.GetFoundryOntologyRequest, ...grpc.CallOption) (*foundryv1.FoundryOntologyResponse, error) {
	return &foundryv1.FoundryOntologyResponse{Ontology: &foundryv1.FoundryOntology{}}, nil
}

func (b *versionBackend) GetOntologyGeneration(_ context.Context, req *foundryv1.GetOntologyGenerationRequest, _ ...grpc.CallOption) (*foundryv1.OntologyGenerationResponse, error) {
	b.generations++
	if b.generationErr != nil || req.GetId() != b.generation.GetId() {
		return nil, cmp.Or(b.generationErr, status.Error(codes.NotFound, "generation not found"))
	}
	return &foundryv1.OntologyGenerationResponse{Generation: b.generation}, nil
}

// A draft given three sets that routes one of them reads one: the caller sees which, what the
// draft says it left out and why, and its open questions, without the rest of its working draft.
func TestGetVersionSaysWhatItLeavesUnread(t *testing.T) {
	definition := func(mappings string, draft map[string]any) *structpb.Struct {
		s, err := structpb.NewStruct(map[string]any{
			"format": "agent_bundle", "status": "done", "ontology_toml": "", "mappings_toml": mappings, "summary": "Drafted memos.",
			"questions": []any{map[string]any{"id": "Q1", "text": "Should the minutes be read too?", "default": "Yes", "blocking": false}},
			"draft":     map[string]any{"ontology_toml": "", "mappings_toml": mappings, "draft": draft},
		})
		require.NoError(t, err)
		return s
	}
	version := &foundryv1.OntologyVersion{
		Id: "version-1", Version: 2, Format: foundryv1.OntologyFormat_ONTOLOGY_FORMAT_AGENT_BUNDLE, GenerationId: "generation-1",
		DocumentSetIds: []string{"set-memos", "set-minutes", "set-calls"},
		Definition: definition("[extractions.memos]\ndocuments = [\"set-memos\"]\n", map[string]any{
			"rev":   3.0,
			"items": map[string]any{"type.Memo": map[string]any{"toml": "[types.Memo]", "rationale": "The working notes."}},
			"left_out": []any{
				map[string]any{"what": "set-minutes", "reason": "No question needs the minutes."},
				map[string]any{"what": "set-calls", "reason": "Waiting for an answer to Q1."},
			},
		}),
	}
	arguments := map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1", "version_id": "version-1"}

	out := called(t, &Service{Foundry: &versionBackend{version: version}}, toolFoundryGetVersion, arguments)["version"].(map[string]any)
	assert.Equal(t, []any{"set-memos", "set-minutes", "set-calls"}, out["document_set_ids"])
	assert.Equal(t, map[string]any{"read_set_ids": []any{"set-memos"}, "unread_set_ids": []any{"set-minutes", "set-calls"}}, out["document_reads"])
	got := out["definition"].(map[string]any)
	assert.NotContains(t, got, "draft", "the working draft stays out")
	assert.NotContains(t, mustJSON(t, got), "working notes")
	assert.Equal(t, []any{
		map[string]any{"what": "set-minutes", "reason": "No question needs the minutes."},
		map[string]any{"what": "set-calls", "reason": "Waiting for an answer to Q1."},
	}, got["left_out"])
	assert.Len(t, got["questions"], 1)

	assert.NotContains(t, out, "tables", "a generation that can't be read names no table")

	// A route that reads every set reads the whole scope, and a draft that left nothing out says nothing.
	version.Definition = definition("[extractions.all]\ndocuments = \"all\"\n", map[string]any{"rev": 1.0})
	out = called(t, &Service{Foundry: &versionBackend{version: version}}, toolFoundryGetVersion, arguments)["version"].(map[string]any)
	assert.Equal(t, map[string]any{"read_set_ids": []any{"set-memos", "set-minutes", "set-calls"}, "unread_set_ids": []any{}}, out["document_reads"])
	assert.NotContains(t, out["definition"], "left_out")

	// Mappings that can't be read don't say which sets are read: no set is called read or unread.
	version.Definition = definition("[extractions.memos]\ndocuments = 7\n", map[string]any{})
	out = called(t, &Service{Foundry: &versionBackend{version: version}}, toolFoundryGetVersion, arguments)["version"].(map[string]any)
	assert.NotContains(t, out, "document_reads")

	// A listed version has no definition, so nothing is said of what it reads; nor of a Definition v1, which reads no documents.
	listed := (&Service{}).FoundryVersion("workspace-1", "ontology-1", &foundryv1.OntologyVersion{Id: "version-1", DocumentSetIds: []string{"set-memos"}}, false)
	assert.Nil(t, listed.DocumentReads)
	v1, err := structpb.NewStruct(map[string]any{"entities": []any{}})
	require.NoError(t, err)
	assert.Nil(t, (&Service{}).FoundryVersion("workspace-1", "ontology-1", &foundryv1.OntologyVersion{Id: "version-0", Definition: v1}, true).DocumentReads)
}

// A draft's mappings and left-out list name a synced table by an id no tool returns: a hash of
// its connector and name. get_version says which table each id is, from the tables its
// generation drafted from, and names the table on each left-out entry about one, so a caller
// can say what was left out and pass the table to another tool.
func TestGetVersionNamesTheTablesItsDraftLeftOut(t *testing.T) {
	orders, notes := engine.TableSourceID("connector-1", "orders"), engine.TableSourceID("connector-2", "public.notes")
	draft := map[string]any{
		"rev": 1.0,
		// Each with its kind of reason, when the agent gave one (4.19.0), passed through.
		"left_out": []any{
			map[string]any{"what": notes, "reason": "No question needs the notes.", "because": "not_assessed"},
			map[string]any{"what": orders + " file.internal_memo", "reason": "Free text no question needs.",
				"because": map[string]any{"user_asked": map[string]any{"said": "leave the memos out"}}},
			map[string]any{"what": "src_0123456789abcdef", "reason": "A table its generation didn't read.",
				"because": map[string]any{"documents_state": map[string]any{"route": "notes", "item": "Customer.tier"}}},
			map[string]any{"what": "set-minutes", "reason": "No question needs the minutes."},
			map[string]any{"what": "the " + orders + " audit columns", "reason": "An entry that doesn't start with an id."},
		},
	}
	definition, err := structpb.NewStruct(map[string]any{
		"format": "agent_bundle", "status": "done", "ontology_toml": "", "mappings_toml": "", "questions": []any{},
		"draft": map[string]any{"ontology_toml": "", "mappings_toml": "", "draft": draft},
	})
	require.NoError(t, err)
	version := func() *foundryv1.OntologyVersion {
		return &foundryv1.OntologyVersion{
			Id: "version-1", Version: 2, Format: foundryv1.OntologyFormat_ONTOLOGY_FORMAT_AGENT_BUNDLE, GenerationId: "generation-1",
			Definition: proto.Clone(definition).(*structpb.Struct),
		}
	}
	generation := &foundryv1.OntologyGeneration{Id: "generation-1", Tables: []*foundryv1.OntologyGenerationTable{
		{ConnectorId: "connector-1", Table: "orders"}, {ConnectorId: "connector-2", Table: "public.notes"},
	}}
	arguments := map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1", "version_id": "version-1"}
	unnamed := []any{
		map[string]any{"what": notes, "reason": "No question needs the notes.", "because": "not_assessed"},
		map[string]any{"what": orders + " file.internal_memo", "reason": "Free text no question needs.",
			"because": map[string]any{"user_asked": map[string]any{"said": "leave the memos out"}}},
		map[string]any{"what": "src_0123456789abcdef", "reason": "A table its generation didn't read.",
			"because": map[string]any{"documents_state": map[string]any{"route": "notes", "item": "Customer.tier"}}},
		map[string]any{"what": "set-minutes", "reason": "No question needs the minutes."},
		map[string]any{"what": "the " + orders + " audit columns", "reason": "An entry that doesn't start with an id."},
	}

	backend := &versionBackend{version: version(), generation: generation}
	out := called(t, &Service{Foundry: backend}, toolFoundryGetVersion, arguments)["version"].(map[string]any)
	assert.Equal(t, []any{
		map[string]any{"source_id": orders, "connector_id": "connector-1", "table": "orders"},
		map[string]any{"source_id": notes, "connector_id": "connector-2", "table": "public.notes"},
	}, out["tables"])
	assert.Equal(t, []any{
		map[string]any{"what": notes, "reason": "No question needs the notes.", "because": "not_assessed", "connector_id": "connector-2", "table": "public.notes"},
		map[string]any{"what": orders + " file.internal_memo", "reason": "Free text no question needs.",
			"because": map[string]any{"user_asked": map[string]any{"said": "leave the memos out"}}, "connector_id": "connector-1", "table": "orders"},
		unnamed[2], unnamed[3], unnamed[4],
	}, out["definition"].(map[string]any)["left_out"])

	// A caller who may not read the generation, and a generation that is gone, keep the ids
	// as the draft wrote them: the version is still returned.
	for name, lose := range map[string]func(*versionBackend, *Identity){
		"refused": func(_ *versionBackend, identity *Identity) {
			identity.Authorize = func(_ context.Context, _ any, _ Grant, methods ...string) error {
				if slices.Contains(methods, "GetOntologyGeneration") {
					return errCodeNotFound
				}
				return nil
			}
		},
		"gone": func(b *versionBackend, _ *Identity) {
			b.generationErr = status.Error(codes.NotFound, "generation not found")
		},
	} {
		backend, identity := &versionBackend{version: version(), generation: generation}, reader()
		lose(backend, identity)
		got, _, err := (&Service{Foundry: backend}).GetFoundryVersion(context.Background(), identity, &Call{},
			GetFoundryVersionInput{OntologyInput: OntologyInput{WorkspaceID: "01JZZZZZZZZZZZZZZZZZZZZZZW", OntologyID: "01JZZZZZZZZZZZZZZZZZZZZZZA"}, VersionID: "01JZZZZZZZZZZZZZZZZZZZZZZB"})
		require.NoError(t, err, name)
		assert.Empty(t, got.Version.Tables, name)
		assert.Equal(t, unnamed, got.Version.Definition.(map[string]any)["left_out"], name)
	}

	// A version no generation drafted has no tables to name, and none is looked for.
	handWritten := version()
	handWritten.GenerationId = ""
	backend = &versionBackend{version: handWritten, generation: generation}
	out = called(t, &Service{Foundry: backend}, toolFoundryGetVersion, arguments)["version"].(map[string]any)
	assert.NotContains(t, out, "tables")
	assert.Zero(t, backend.generations)
}

// A grantee reads the version its load holds as Foundry narrows it: without what the draft left
// out, which names sources the load may not hold. The tool adds nothing back: it reads no
// generation for a grantee, so it names none of the tables the draft was given.
func TestGetVersionNamesNoTablesForAGrantee(t *testing.T) {
	// As GetOntologyVersion answers a grantee: the draft kept, its left_out removed.
	definition, err := structpb.NewStruct(map[string]any{
		"format": "agent_bundle", "status": "done", "ontology_toml": "", "questions": []any{},
		"mappings_toml": "[extractions.memos]\ndocuments = [\"set-memos\"]\n",
		"draft":         map[string]any{"ontology_toml": "", "mappings_toml": "", "draft": map[string]any{"rev": 1.0}},
	})
	require.NoError(t, err)
	backend := &versionBackend{
		version: &foundryv1.OntologyVersion{
			Id: "version-1", Version: 2, Format: foundryv1.OntologyFormat_ONTOLOGY_FORMAT_AGENT_BUNDLE, GenerationId: "generation-1",
			DocumentSetIds: []string{"set-memos", "set-minutes"}, Definition: definition,
		},
		generation: &foundryv1.OntologyGeneration{Id: "generation-1", Tables: []*foundryv1.OntologyGenerationTable{{ConnectorId: "connector-1", Table: "salaries"}}},
	}
	got, _, err := (&Service{Foundry: backend}).GetFoundryVersion(context.Background(), grantKey(), &Call{},
		GetFoundryVersionInput{OntologyInput: OntologyInput{WorkspaceID: "01JZZZZZZZZZZZZZZZZZZZZZZW", OntologyID: "01JZZZZZZZZZZZZZZZZZZZZZZA"}, VersionID: "01JZZZZZZZZZZZZZZZZZZZZZZB"})
	require.NoError(t, err)
	assert.Zero(t, backend.generations, "a grantee's read asks for no generation")
	assert.Empty(t, got.Version.Tables)
	out := mustJSON(t, got)
	assert.NotContains(t, out, `"load_refusal"`)
	assert.NotContains(t, out, "salaries")
	assert.NotContains(t, out, "left_out")
	assert.NotContains(t, out, `"tables"`)
	// Which of the sets it may see its routes read is no more than its mappings say.
	assert.Equal(t, &FoundryVersionReadsOutput{ReadSetIDs: []string{"set-memos"}, UnreadSetIDs: []string{"set-minutes"}}, got.Version.DocumentReads)
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return string(raw)
}

// An empty workspace_id is the caller's only workspace, a user's as a key's, read once as the
// caller connects (for its answer style) and then only when a call leaves it empty; a user of
// several is told to name one.
func TestAnEmptyWorkspaceIsTheCallersOnlyOne(t *testing.T) {
	for name, only := range map[string]string{"one workspace": "workspace-1", "several": ""} {
		t.Run(name, func(t *testing.T) {
			var asked string
			reads := 0
			identity := &Identity{User: true, HasPermission: func(Permission) bool { return true },
				OnlyWorkspace: func(context.Context) string { reads++; return only },
				Authorize: func(_ context.Context, req any, _ Grant, _ ...string) error {
					if r, ok := req.(*foundryv1.ListConnectorsRequest); ok {
						asked = r.GetWorkspaceId()
					}
					return nil
				}}
			client := connect(t, &Service{Foundry: &connectorsBackend{}}, identity)
			assert.Equal(t, 1, reads, "connecting reads it once, for its answer style")
			result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: toolFoundryListConnectors, Arguments: map[string]any{}})
			require.NoError(t, err)
			assert.Equal(t, 2, reads)
			if only == "" {
				require.True(t, result.IsError)
				assert.Equal(t, errWorkspaceRequired.Error(), result.Content[0].(*mcp.TextContent).Text)
				assert.Empty(t, asked, "nothing is authorized or asked")
				return
			}
			require.False(t, result.IsError)
			assert.Equal(t, only, asked)

			// A workspace the call names is used as it is, without reading the memberships.
			_, err = client.CallTool(context.Background(), &mcp.CallToolParams{Name: toolFoundryListConnectors,
				Arguments: map[string]any{"workspace_id": "workspace-2"}})
			require.NoError(t, err)
			assert.Equal(t, "workspace-2", asked)
			assert.Equal(t, 2, reads)
		})
	}
	// A key's own workspace comes before any membership read.
	key := &Identity{ServiceKey: true, WorkspaceID: "workspace-key", OnlyWorkspace: func(context.Context) string { panic("a key has no memberships") }}
	assert.Equal(t, "workspace-key", key.onlyWorkspace(context.Background()))
	assert.Empty(t, (&Identity{User: true}).onlyWorkspace(context.Background()), "a host that names none")
}

// Preparing an action changes nothing, so only executing it is destructive: a client that asks
// before a destructive tool asks once.
func TestOnlyExecutingAnActionIsDestructive(t *testing.T) {
	listed, err := connect(t, &Service{FoundryURL: "https://foundry.example", Events: true}, everyTool()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	annotations := map[string]*mcp.ToolAnnotations{}
	for _, tool := range listed.Tools {
		annotations[tool.Name] = tool.Annotations
	}
	prepare, execute := annotations[toolPrepareFoundry], annotations[toolExecuteFoundry]
	require.NotNil(t, prepare)
	require.NotNil(t, execute)
	assert.False(t, prepare.ReadOnlyHint, "it stores a confirmation")
	assert.False(t, *prepare.DestructiveHint)
	assert.True(t, *execute.DestructiveHint)
}

// A required input is never null; an optional one may be, as some clients send for a field they
// leave unset. read_graph's reads say how many it takes.
func TestRequiredInputsTakeNoNull(t *testing.T) {
	s := &Service{FoundryURL: "https://foundry.example", Events: true, SignIn: true, Workflows: struct{ FoundryWorkflowBackendAPI }{}}
	listed, err := connect(t, s, everyTool()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	nullable := map[string]bool{}
	for _, tool := range listed.Tools {
		var schema struct {
			Required   []string                  `json:"required"`
			Properties map[string]map[string]any `json:"properties"`
		}
		require.NoError(t, json.Unmarshal([]byte(mustJSON(t, tool.InputSchema)), &schema))
		for _, name := range schema.Required {
			assert.NotContains(t, mustJSON(t, schema.Properties[name]["type"]), "null", tool.Name+"."+name)
		}
		for name, property := range schema.Properties {
			if strings.Contains(mustJSON(t, property["type"]), "null") {
				nullable[tool.Name+"."+name] = true
			}
		}
		if tool.Name == toolFoundryReadGraph {
			reads := tool.InputSchema.(map[string]any)["properties"].(map[string]any)["reads"].(map[string]any)
			assert.Equal(t, "array", reads["type"])
			assert.EqualValues(t, 1, reads["minItems"])
			assert.EqualValues(t, engine.MaxReads, reads["maxItems"])
		}
	}
	assert.True(t, nullable[toolFoundryConnect+".repos"], "an optional array still takes null")
	assert.True(t, nullable[toolFoundryAsk+".focus"], "an optional object still takes null")
}

// Each input that names a workspace hands its workspace_id field to the default, whatever tool
// takes it.
func TestEveryWorkspaceInputDefaultsItsWorkspaceID(t *testing.T) {
	for _, in := range []WorkspaceInput{
		&ListFoundryOntologiesInput{}, &OntologyInput{}, &FoundryWorkspaceInput{},
		&GetFoundrySyncInput{}, &FoundryConnectInput{}, &GetFoundrySignInInput{},
	} {
		*in.Workspace() = "workspace-1"
		assert.Contains(t, mustJSON(t, in), `"workspace_id":"workspace-1"`, "%T", in)
	}
}

// What the MCP's ask takes as a focus is what the backend's ParseFocus takes:
// an entity by its id, its key's plain values or a name (contract 4.27.0).
func TestFoundryEntityInputIsAFocus(t *testing.T) {
	var fromJSON FoundryEntityInput
	require.NoError(t, json.Unmarshal([]byte(`{"type":"Ticket","key":42}`), &fromJSON))
	for _, in := range []FoundryEntityInput{
		{Type: "Customer", ID: "scus_1"},
		{Type: "Site", Key: "app.example.com"},
		{Key: map[string]any{"flight": "AA 100", "day": "2026-03-14"}},
		{Name: "Acme Corp"},
		fromJSON,
	} {
		raw, err := json.Marshal(in)
		require.NoError(t, err)
		_, err = engine.ParseFocus(string(raw))
		assert.NoError(t, err, "%s", raw)
	}
	for _, in := range []FoundryEntityInput{
		{Type: "Customer"},
		{Type: "Customer", ID: "scus_1", Name: "Acme"},
		{ID: "scus_1"},
		{Key: 1.5},
	} {
		raw, _ := json.Marshal(in)
		_, err := engine.ParseFocus(string(raw))
		assert.Error(t, err, "%s", raw)
	}
}

// A load the model left documents unread of says so, how many, why and when Helix reads them
// again, so an agent never reports it as complete; one with none says nothing.
func TestGetLoadSaysWhatTheModelLeftUnread(t *testing.T) {
	at := time.Date(2026, 11, 14, 12, 41, 0, 0, time.UTC)
	load := &foundryv1.FoundryLoad{Id: "load-1", VersionId: "version-1", Status: "partial", Current: true,
		Unread: &foundryv1.FoundryLoadUnread{Documents: 9, ModelFailure: "quota", Reason: "provider quota", RereadAt: timestamppb.New(at)}}
	arguments := map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1", "load_id": "load-1"}
	out := called(t, &Service{Foundry: &loadBackend{load: load}}, toolFoundryGetLoad, arguments)
	assert.Equal(t, map[string]any{"documents": 9.0, "model_failure": "quota", "reason": "provider quota", "reread_at": "2026-11-14T12:41:00Z"},
		out["load"].(map[string]any)["unread"])

	out = called(t, &Service{Foundry: &loadBackend{load: &foundryv1.FoundryLoad{Id: "load-1", Status: "ready"}}}, toolFoundryGetLoad, arguments)
	assert.NotContains(t, out["load"], "unread")

	tools, err := connect(t, &Service{}, reader()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	for _, tool := range tools.Tools {
		if tool.Name == toolFoundryGetLoad {
			assert.Contains(t, mustJSON(t, tool.OutputSchema), "is not complete")
		}
	}
}

// A job's error is its last attempt's, and a claim from the queue clears it: the tools say when
// an agent sees one, so a queued retry isn't read as a failure nor a running one as stuck, and
// what each phase of a load job is, provisioning among them.
func TestToolsSayWhatAJobsPhaseAndErrorMean(t *testing.T) {
	tools, err := connect(t, &Service{}, reader()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	want := map[string]struct{ description, schema []string }{
		toolFoundryGetLoad: {
			description: []string{"A queued job with an error is waiting to try again", "a job claimed from the queue has none while its attempt runs"},
			schema: []string{
				"Absent while an attempt claimed from the queue runs and on a job that succeeded",
				"running, preparing its attempt (usually under a second)", "an extract or resend starts here",
				"A queued job keeps the phase its last attempt reached", "apply (brings its tables up to their newest sync in place)",
			},
		},
		toolFoundryGetQuestion: {
			description: []string{"A queued question with an error says why it waits"},
			schema:      []string{"attempts can still be 0", "Absent while an attempt claimed from the queue runs."},
		},
		toolFoundryGetSync: {
			schema: []string{"On a queued sync, why Helix waits to try again; absent while an attempt claimed from the queue runs."},
		},
		// A generation's attempts always leave a word: a queued one says why it waits, and a
		// running one says so only when the attempt before it recorded nothing of its own.
		toolFoundryGetGeneration: {
			schema: []string{
				"While it is queued, why its last attempt ended: Helix runs it again at next_attempt_at.",
				"While it is running, set only when the attempt before it stopped without finishing.",
				"How many attempts have started since it was created or last answered.",
				"One Helix stopped itself, for a restart, is given back only when it stopped before the agent's turn began.",
				"0 while it waits its turn.",
			},
		},
	}
	seen := 0
	for _, tool := range tools.Tools {
		says, ok := want[tool.Name]
		if !ok {
			continue
		}
		seen++
		for _, text := range says.description {
			assert.Contains(t, tool.Description, text, tool.Name)
		}
		schema := mustJSON(t, tool.OutputSchema)
		for _, text := range says.schema {
			assert.Contains(t, schema, text, tool.Name)
		}
		// A reclaimed running row may carry a note one day: nothing promises a running job none.
		assert.NotContains(t, tool.Description+schema, "a running job has none", tool.Name)
	}
	assert.Equal(t, len(want), seen, "every tool was listed")
}

// questionsBackend answers list_questions with its questions.
type questionsBackend struct {
	foundryv1.FoundryServiceClient
	questions []*foundryv1.FoundryQuestion
	budget    *foundryv1.FoundryQuestionBudget
}

func (b *questionsBackend) ListFoundryQuestions(context.Context, *foundryv1.ListFoundryQuestionsRequest, ...grpc.CallOption) (*foundryv1.ListFoundryQuestionsResponse, error) {
	return &foundryv1.ListFoundryQuestionsResponse{Questions: b.questions, Budget: b.budget}, nil
}

// With no monthly budget, or on a model counted at no cost, nothing meters a question:
// list_questions' budget leaves the month's money out and says unmetered, carrying the counts
// and the steps and time a question may take, and a question charged nothing says 0 in its
// usd_micros, which stays in the contract. A metered budget says its money as before. The tools that ask, list
// and cancel name no dollar amount and qualify every charge by a priced model. All of it on a
// host that shows costs.
func TestUnmeteredQuestionsSayNoMoney(t *testing.T) {
	limits := func(unmetered bool) *foundryv1.FoundryQuestionBudget {
		return &foundryv1.FoundryQuestionBudget{
			MonthlyUsdMicros: 30_000_000, SpentUsdMicros: 1_250_000, ReservedUsdMicros: 500_000, QuestionUsdMicros: 500_000,
			MaxSteps: 20, MaxWallSecs: 299, ConcurrentLimit: 2, HourlyLimit: 30, Unmetered: unmetered,
		}
	}
	args := map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1"}
	free := &questionsBackend{budget: limits(true), questions: []*foundryv1.FoundryQuestion{
		{Id: "question-1", Status: "failed", Attempts: 2, Error: "the question stopped before an answer; Helix will retry (gave up after 2 attempts)"},
		{Id: "question-2", Status: "queued", Error: "waiting: 2 of the workspace's questions are running, the most at once"},
	}}
	listed := called(t, &Service{Foundry: free, ShowsCosts: true}, toolFoundryListQuestions, args)
	assert.Equal(t, map[string]any{
		"unmetered": true, "max_steps": 20.0, "max_wall_secs": 299.0, "concurrent_limit": 2.0, "hourly_limit": 30.0,
	}, listed["budget"])
	for _, q := range listed["questions"].([]any) {
		assert.Equal(t, 0.0, q.(map[string]any)["usd_micros"], "a question charged nothing still says so")
		assert.NotContains(t, q, "earlier_attempts_usd_micros")
	}
	assert.Equal(t, "waiting: 2 of the workspace's questions are running, the most at once", listed["questions"].([]any)[1].(map[string]any)["error"])

	priced := called(t, &Service{Foundry: &questionsBackend{budget: limits(false)}, ShowsCosts: true}, toolFoundryListQuestions, args)
	assert.Equal(t, map[string]any{
		"monthly_usd_micros": 30_000_000.0, "spent_usd_micros": 1_250_000.0, "reserved_usd_micros": 500_000.0, "question_usd_micros": 500_000.0,
		"max_steps": 20.0, "max_wall_secs": 299.0, "concurrent_limit": 2.0, "hourly_limit": 30.0,
	}, priced["budget"], "a priced model's budget says its money, and a month spent nothing says 0")
	nothingYet := limits(false)
	nothingYet.SpentUsdMicros, nothingYet.ReservedUsdMicros = 0, 0
	fresh := called(t, &Service{Foundry: &questionsBackend{budget: nothingYet}, ShowsCosts: true}, toolFoundryListQuestions, args)["budget"].(map[string]any)
	assert.Equal(t, 0.0, fresh["spent_usd_micros"], "a priced month that spent nothing says so")

	// An install has no monthly budget and no hourly limit: neither is said, as 0 would read as
	// none allowed.
	install := &foundryv1.FoundryQuestionBudget{QuestionUsdMicros: 2_000_000, MaxSteps: 40, MaxWallSecs: 299, ConcurrentLimit: 4, Unmetered: true}
	assert.Equal(t, map[string]any{"unmetered": true, "max_steps": 40.0, "max_wall_secs": 299.0, "concurrent_limit": 4.0},
		called(t, &Service{Foundry: &questionsBackend{budget: install}, ShowsCosts: true}, toolFoundryListQuestions, args)["budget"])

	// A grantee only the workspace's month binds is told its own spend, and no month: 0 would read
	// as none allowed.
	granted := limits(false)
	granted.MonthlyUsdMicros = 0
	assert.Equal(t, map[string]any{
		"spent_usd_micros": 1_250_000.0, "reserved_usd_micros": 500_000.0, "question_usd_micros": 500_000.0,
		"max_steps": 20.0, "max_wall_secs": 299.0, "concurrent_limit": 2.0, "hourly_limit": 30.0,
	}, called(t, &Service{Foundry: &questionsBackend{budget: granted}, ShowsCosts: true}, toolFoundryListQuestions, args)["budget"])

	// The output schema says which fields go when unmetered, and the descriptions carry no dollars.
	tools, err := connect(t, &Service{ShowsCosts: true}, everyTool()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	seen := 0
	for _, tool := range tools.Tools {
		switch tool.Name {
		case toolFoundryAsk, toolFoundryListQuestions, toolFoundryCancelQuestion:
		default:
			continue
		}
		seen++
		assert.NotContains(t, tool.Description, "$", tool.Name)
		assert.NotContains(t, tool.Description, "spends no more of the workspace's question budget", tool.Name)
		if tool.Name != toolFoundryListQuestions {
			assert.Contains(t, strings.ToLower(tool.Description), "on a priced model", tool.Name)
		}
	}
	assert.Equal(t, 3, seen)
	for _, tool := range tools.Tools {
		if tool.Name != toolFoundryListQuestions {
			continue
		}
		schema := mustJSON(t, tool.OutputSchema)
		for _, text := range []string{"unmetered", "max_steps", "max_wall_secs", "Absent when unmetered.", "Absent when there is no hourly limit."} {
			assert.Contains(t, schema, text)
		}
	}
}

// A question's usd_micros is what every attempt was charged, and its result's usage what the
// attempt that answered spent: the output says the difference, what earlier attempts were
// charged, so an agent need not take a stopped attempt's spend for the answer's cost. It is left
// out when there is none to say, and where no result says what the last attempt spent.
func TestQuestionSaysWhatEarlierAttemptsWereCharged(t *testing.T) {
	result := func(status, usage string) string {
		return `{"status":"` + status + `","queries":[]` + usage + `}`
	}
	for name, tc := range map[string]struct {
		question *foundryv1.FoundryQuestion
		want     int64
	}{
		"an attempt stopped at its cap, then the answer": {
			&foundryv1.FoundryQuestion{Status: "answered", Attempts: 2, UsdMicros: 1_218_903, ResultJson: result("answered", `,"usage":{"usd":0.218903}`)}, 1_000_000},
		"a failed question whose agent sent a result": {
			&foundryv1.FoundryQuestion{Status: "failed", Attempts: 2, UsdMicros: 1_500_000, ResultJson: result("budget_exhausted", `,"usage":{"usd":0.5}`)}, 1_000_000},
		"an earlier attempt whose own result wasn't kept": {
			&foundryv1.FoundryQuestion{Status: "answered", Attempts: 2, UsdMicros: 249_903, ResultJson: result("answered", `,"usage":{"usd":0.218903}`)}, 31_000},
		"one attempt": {
			&foundryv1.FoundryQuestion{Status: "answered", Attempts: 1, UsdMicros: 218_903, ResultJson: result("answered", `,"usage":{"usd":0.218903}`)}, 0},
		"a micro of rounding": {
			&foundryv1.FoundryQuestion{Status: "answered", Attempts: 1, UsdMicros: 218_904, ResultJson: result("answered", `,"usage":{"usd":0.218903}`)}, 0},
		"less than its result says": {
			&foundryv1.FoundryQuestion{Status: "answered", Attempts: 1, UsdMicros: 218_000, ResultJson: result("answered", `,"usage":{"usd":0.218903}`)}, 0},
		"queued again after a stopped attempt": {
			&foundryv1.FoundryQuestion{Status: "queued", Attempts: 1, UsdMicros: 1_000_000}, 0},
		"given up on after two caps, with no result": {
			&foundryv1.FoundryQuestion{Status: "failed", Attempts: 2, UsdMicros: 2_000_000}, 0},
		"a result without usage": {
			&foundryv1.FoundryQuestion{Status: "answered", Attempts: 2, UsdMicros: 1_218_903, ResultJson: result("answered", "")}, 0},
		"a result that isn't an object": {
			&foundryv1.FoundryQuestion{Status: "answered", Attempts: 2, UsdMicros: 1_218_903, ResultJson: `"opaque"`}, 0},
	} {
		out := (&Service{ShowsCosts: true}).FoundryQuestion(tc.question)
		var fields map[string]any
		require.NoError(t, json.Unmarshal([]byte(mustJSON(t, out)), &fields), name)
		if tc.want == 0 {
			assert.NotContains(t, fields, "earlier_attempts_usd_micros", name)
		} else {
			assert.Equal(t, float64(tc.want), fields["earlier_attempts_usd_micros"], name)
		}
		assert.Equal(t, float64(tc.question.GetUsdMicros()), fields["usd_micros"], name)
		assert.Equal(t, float64(tc.question.GetAttempts()), fields["attempts"], name)
	}

	// A list leaves each answer out and keeps what its earlier attempts were charged.
	backend := &questionsBackend{questions: []*foundryv1.FoundryQuestion{
		{Id: "question-1", Status: "answered", Attempts: 2, UsdMicros: 1_218_903, ResultJson: result("answered", `,"usage":{"usd":0.218903}`)},
		{Id: "question-2", Status: "answered", Attempts: 1, UsdMicros: 218_903, ResultJson: result("answered", `,"usage":{"usd":0.218903}`)},
	}}
	listed := called(t, &Service{Foundry: backend, ShowsCosts: true}, toolFoundryListQuestions, map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1"})
	questions := listed["questions"].([]any)
	require.Len(t, questions, 2)
	first, second := questions[0].(map[string]any), questions[1].(map[string]any)
	assert.Equal(t, 1_000_000.0, first["earlier_attempts_usd_micros"])
	assert.NotContains(t, first, "result")
	assert.NotContains(t, second, "earlier_attempts_usd_micros")

	// The tools say the rule: what is counted, what is charged, and what the new field is.
	tools, err := connect(t, &Service{ShowsCosts: true}, everyTool()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	seen := 0
	for _, tool := range tools.Tools {
		schema := mustJSON(t, tool.OutputSchema)
		switch tool.Name {
		case toolFoundryAsk:
			assert.Contains(t, tool.Description, "on a priced model, an attempt that stopped before its result is charged what it had spent")
		case toolFoundryCancelQuestion:
			assert.Contains(t, tool.Description, "a running question that is cancelled is charged what it had spent")
		case toolFoundryGetQuestion:
		default:
			continue
		}
		seen++
		for _, text := range []string{
			"while it is queued, why it waits: why its last attempt stopped",
			"only when its worker stopped, or the agent was too busy, before the agent began; every other attempt is counted",
			"is charged what it had spent, so this can exceed result.usage.usd",
			"earlier_attempts_usd_micros", "usd_micros less result.usage.usd", "Left out when none was charged, and when it has no result.",
		} {
			assert.Contains(t, schema, text, tool.Name)
		}
	}
	assert.Equal(t, 3, seen, "ask, get_question and cancel_question were listed")

	// The HTTP contract publishes the field, optional, as the tools return it.
	var contract struct {
		Components struct {
			Schemas struct {
				Question struct {
					Required   []string `json:"required"`
					Properties map[string]struct {
						Type, Format, Description string
					} `json:"properties"`
				} `json:"Question"`
			} `json:"schemas"`
		} `json:"components"`
	}
	raw, err := os.ReadFile("../../contract/foundry-integration.openapi.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &contract))
	published := contract.Components.Schemas.Question
	require.Contains(t, published.Properties, "earlier_attempts_usd_micros")
	field := published.Properties["earlier_attempts_usd_micros"]
	assert.Equal(t, "integer", field.Type)
	assert.Equal(t, "int64", field.Format)
	assert.NotContains(t, published.Required, "earlier_attempts_usd_micros")
	// Its descriptions are the tools' own, so the two can't drift.
	described := map[string]string{}
	typ := reflect.TypeOf(FoundryQuestionOutput{})
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		described[name] = typ.Field(i).Tag.Get("jsonschema")
	}
	for _, name := range []string{"error", "attempts", "usd_micros", "earlier_attempts_usd_micros"} {
		require.NotEmpty(t, described[name], name)
		assert.Equal(t, described[name], published.Properties[name].Description, name)
	}
}

// The read guide is an index of kinds and a section a kind: each, as a tool result's text
// (the untrusted notice, then its JSON), fits the 16 KiB Founder reads of one result, which
// the whole guide doesn't, and together the sections hold every definition ReadItem uses.
func TestTheReadGuideFitsOneResultPerKind(t *testing.T) {
	s := &Service{}
	const founderReads = 16 << 10
	read := func(kind string) (FoundryReadGuideOutput, int) {
		t.Helper()
		result, _, err := s.Run(context.Background(), "helix_foundry_read_guide", func(ctx context.Context, call *Call) (any, int, error) {
			return s.FoundryReadGuide(ctx, nil, call, FoundryReadGuideInput{Kind: kind})
		})
		require.NoError(t, err)
		var texts []string
		for _, c := range result.Content {
			texts = append(texts, c.(*mcp.TextContent).Text)
		}
		var out FoundryReadGuideOutput
		require.NoError(t, json.Unmarshal([]byte(texts[len(texts)-1]), &out))
		return out, len(strings.Join(texts, "\n"))
	}
	index, size := read("")
	assert.LessOrEqual(t, size, founderReads, "the index")
	assert.Nil(t, index.Schema)
	kinds := []string{}
	for _, k := range index.Kinds {
		assert.NotEmpty(t, k.Description, k.Kind)
		kinds = append(kinds, k.Kind)
	}
	assert.ElementsMatch(t, engine.ReadKinds, kinds)
	var request struct {
		Defs map[string]any `json:"$defs"`
	}
	require.NoError(t, json.Unmarshal(protoschemas.OntologyAgentReadRequest, &request))
	used := map[string]bool{}
	for _, kind := range engine.ReadKinds {
		section, size := read(kind)
		assert.LessOrEqual(t, size, founderReads, kind)
		assert.Equal(t, kind, section.Kind)
		schema := section.Schema.(map[string]any)
		assert.Contains(t, schema["properties"], kind)
		assert.Equal(t, []any{kind}, schema["required"])
		for name := range schema["$defs"].(map[string]any) {
			used[name] = true
			// Every definition a section refers to is in it.
			for _, ref := range SchemaRefs(schema["$defs"].(map[string]any)[name]) {
				assert.Contains(t, schema["$defs"], ref, "%s: %s", kind, name)
			}
		}
	}
	// Every definition ReadItem reaches is in some section.
	pending := SchemaRefs(request.Defs["ReadItem"])
	for len(pending) > 0 {
		name := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if !used[name] {
			t.Errorf("%s is in no section", name)
		}
		if _, seen := used["walked:"+name]; seen {
			continue
		}
		used["walked:"+name] = true
		pending = append(pending, SchemaRefs(request.Defs[name])...)
	}
	_, _, err := s.FoundryReadGuide(context.Background(), nil, nil, FoundryReadGuideInput{Kind: "rows"})
	var refused detailedToolError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, errCodeInvalidArguments, refused.code)
	assert.Contains(t, refused.message, "query")
}

// The guide's notes say what read_request.json leaves out to fit Ask's prompt: every bucket
// the schema takes, the zone, the cyclic labels and limits, DST and UTC's reach.
func TestTheReadGuideSaysEveryBucketAndTheTimeZone(t *testing.T) {
	var request struct {
		Defs map[string]struct {
			Enum []string `json:"enum"`
		} `json:"$defs"`
	}
	require.NoError(t, json.Unmarshal(protoschemas.OntologyAgentReadRequest, &request))
	buckets := request.Defs["Bucket"].Enum
	require.Contains(t, buckets, "hour_of_day")
	for _, bucket := range buckets {
		assert.Contains(t, readGuideNotes, bucket)
	}
	for _, said := range []string{"time_zone", "IANA", `"00:00"`, `"Mon"`, "24 or 7", "falls back", "stay UTC"} {
		assert.Contains(t, readGuideNotes, said)
	}
}

// An answer's citation of a table row names the row and the step that showed it, neither its
// values nor a query of the answer's: get_question and HTTP Ask's contract say in the same words
// how to read them, the guide's notes say it where the reads are described, and
// local/README.md's example of it is reads the engine's schema takes.
func TestACitedRowSaysHowToReadItsValues(t *testing.T) {
	for _, said := range []string{
		"queries lists only typed queries", "on the question's load_id", "the answer's entity citations usually name it",
		`{"evidence": {"entity": {"type", "id"}, "prop"}}`, "source, mapping and row_key",
		"as it is now", "on source grants", "of the current load",
	} {
		assert.Contains(t, citedRowText, said)
	}

	listed, err := connect(t, &Service{}, reader()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	i := slices.IndexFunc(listed.Tools, func(tool *mcp.Tool) bool { return tool.Name == toolFoundryGetQuestion })
	require.GreaterOrEqual(t, i, 0)
	assert.Contains(t, listed.Tools[i].Description, "For a cited row's values, call "+toolFoundryReadGraph+". "+citedRowText)

	var contract struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct{ Description string } `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	raw, err := os.ReadFile("../../contract/foundry-integration.openapi.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &contract))
	assert.Contains(t, contract.Components.Schemas["Question"].Properties["result"].Description,
		"For a cited row's values, POST to reads. "+citedRowText)

	assert.Contains(t, readGuideNotes, "A row an answer cites")
	assert.Contains(t, readGuideNotes, "an evidence read of its entity with prop")

	readme, err := os.ReadFile("../../local/README.md")
	require.NoError(t, err)
	_, passage, found := strings.Cut(string(readme), "A citation of a table row")
	require.True(t, found, "local/README.md says how to read a cited row")
	_, example, found := strings.Cut(passage, "```json\n")
	require.True(t, found)
	example, _, _ = strings.Cut(example, "```")
	var body ReadFoundryGraphInput
	require.NoError(t, json.Unmarshal([]byte(example), &body))
	assert.NotEmpty(t, body.LoadID, "the question's load, not the current one")
	kinds := []string{}
	for _, read := range body.Reads {
		for kind := range read {
			kinds = append(kinds, kind)
			var section jsonschema.Schema
			require.NoError(t, json.Unmarshal([]byte(mustJSON(t, readGuide.sections[kind])), &section))
			schema, err := section.Resolve(nil)
			require.NoError(t, err)
			assert.NoError(t, schema.Validate(read), kind)
		}
	}
	assert.Equal(t, []string{"evidence", "query"}, kinds)
}

// A load says how fresh each connector behind its tables is: when the snapshots it holds and
// the connector's newest were synced, its newest sync and what keeps it from syncing, so an
// agent can say how current a figure is. A load of documents alone names none.
func TestGetLoadSaysHowFreshItsSourcesAre(t *testing.T) {
	held := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	load := &foundryv1.FoundryLoad{Id: "load-1", Status: "ready", Current: true,
		Sources: []*foundryv1.FoundryLoadSource{
			{ConnectorId: "conn-1", Table: "customers", SyncedAt: timestamppb.New(held.Add(time.Hour)),
				CoveredFrom: "2026-07-01", CoveredThrough: "2026-12-01"},
			{ConnectorId: "conn-1", Table: "charges", SyncedAt: timestamppb.New(held), Short: []*foundryv1.FoundryLoadShortfall{
				{Period: "2026-08", CountedTable: "charges", SourceCount: proto.Int64(1204), ReadCount: proto.Int64(0)}, {Period: "2026-09"}}},
			{ConnectorId: "conn-2", Table: "events"},
		},
		Connectors: []*foundryv1.FoundryLoadConnector{
			{ConnectorId: "conn-1", Name: "Stripe", Kind: "stripe", SyncedAt: timestamppb.New(held.Add(5 * time.Hour)),
				LastSyncId: "sync-9", LastSyncStatus: foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_FAILED,
				LastSyncFinishedAt: timestamppb.New(held.Add(6 * time.Hour)), Problem: "failed",
				NextSyncAt: timestamppb.New(held.Add(7 * time.Hour)), SyncEverySeconds: 3600},
			{ConnectorId: "conn-2", Name: "Orders", Kind: "events", Pushed: true},
		}}
	arguments := map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1", "load_id": "load-1"}
	out := called(t, &Service{Foundry: &loadBackend{load: load}}, toolFoundryGetLoad, arguments)
	assert.Equal(t, []any{
		map[string]any{
			"connector_id": "conn-1", "name": "Stripe", "kind": "stripe",
			"tables": []any{
				map[string]any{"table": "customers", "synced_at": "2026-12-01T10:00:00Z", "coverage": "known",
					"covered_from": "2026-07-01", "covered_through": "2026-12-01"},
				map[string]any{"table": "charges", "synced_at": "2026-12-01T09:00:00Z", "coverage": "unknown", "short": []any{
					map[string]any{"period": "2026-08", "counted_table": "charges", "source_count": 1204.0, "read_count": 0.0},
					map[string]any{"period": "2026-09"}}},
			},
			"tables_held_from": "2026-12-01T09:00:00Z", "synced_at": "2026-12-01T14:00:00Z",
			"last_sync": map[string]any{"id": "sync-9", "status": "failed", "finished_at": "2026-12-01T15:00:00Z"},
			"problem":   "failed", "next_sync_at": "2026-12-01T16:00:00Z", "sync_every_seconds": 3600.0,
		},
		map[string]any{
			"connector_id": "conn-2", "name": "Orders", "kind": "events", "tables": []any{map[string]any{"table": "events", "coverage": "unknown"}},
			"sync_every_seconds": 0.0, "pushed": true,
		},
	}, out["sources"])

	out = called(t, &Service{Foundry: &loadBackend{load: &foundryv1.FoundryLoad{Id: "load-1", Status: "ready"}}}, toolFoundryGetLoad, arguments)
	assert.Equal(t, []any{}, out["sources"])

	tools, err := connect(t, &Service{}, reader()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	for _, tool := range tools.Tools {
		if tool.Name == toolFoundryGetLoad {
			assert.Contains(t, tool.Description, "how current the data is")
			schema := mustJSON(t, tool.OutputSchema)
			assert.Contains(t, schema, "needs_sign_in")
			assert.Contains(t, schema, "it does not promise that the source had delivered everything by then")
		}
	}
}
