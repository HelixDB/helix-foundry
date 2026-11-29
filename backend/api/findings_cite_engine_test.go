package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
	"github.com/helixdb/helix-foundry/backend/sample"
)

// engineRead is foundry-read's relay of an admit read to a real ontology agent (services/foundry-read.reader.Read,
// without its database binding, which an admit read never uses): the request becomes the agent's, on the admit lane's
// budget, and its result comes back as the agent wrote it.
type engineRead struct {
	foundryreadv1.FoundryReadClient
	agent *ontologyagent.Client
	// helix is where the agent's Helix requests go.
	helix string
}

func (e engineRead) Read(ctx context.Context, in *foundryreadv1.ReadRequest, _ ...grpc.CallOption) (*foundryreadv1.ReadResponse, error) {
	reads, err := ontologyagent.ParseReads(in.GetReadsJson())
	if err != nil {
		return nil, err
	}
	var visibility *ontologyagent.Visibility
	if raw := in.GetVisibilityJson(); raw != "" {
		visibility = &ontologyagent.Visibility{}
		if err := json.Unmarshal([]byte(raw), visibility); err != nil {
			return nil, err
		}
	}
	budget := ontologyagent.DefaultReadBudget
	budget.WallMS, budget.HelixRequests = 2_000, 1
	body, err := json.Marshal(ontologyagent.ReadRequest{
		RequestID: "cite-admit", Database: "tenant-1", Load: in.GetLoadId(), OntologyTOML: in.GetOntologyToml(),
		OntologyVersion: in.GetOntologyVersion(),
		Helix:           ontologyagent.HelixTarget{URL: e.helix, Token: "unused", MaxRequestBytes: 1 << 20, TimeoutSecs: 1},
		AskedAt:         time.Now().UTC().Format(time.DateOnly), Budget: budget, Reads: reads, Visibility: visibility, MappingsTOML: in.GetMappingsToml(),
	})
	if err != nil {
		return nil, err
	}
	result, err := e.agent.Read(ctx, body)
	if err != nil {
		return nil, err
	}
	return &foundryreadv1.ReadResponse{ResultJson: string(result)}, nil
}

// The engine's own `admit` judges the lead's cite (an evidence read of the VC sample's Press-stated round date) for a
// partial viewer: Whole for who holds the document set the words come from, Narrowed for who holds every table but not
// that set, which Foundry's own admit call (admitCall) reads as no. It needs an ontology agent of the stack's image:
// FOUNDRY_ENGINE_ADDR names its gRPC address; without it the test is skipped.
func TestLeadCiteAdmitOnTheRealEngine(t *testing.T) {
	addr := os.Getenv("FOUNDRY_ENGINE_ADDR")
	if addr == "" {
		t.Skip("FOUNDRY_ENGINE_ADDR names no ontology agent")
	}
	agent, err := ontologyagent.Dial(addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = agent.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)

	const connector, set = "conn-vc", "set-fund"
	sources := map[string]string{}
	var tables []access.TableRef
	for _, name := range sample.VCTables {
		sources[name] = ontologyagent.TableSourceID(connector, name)
		tables = append(tables, access.TableRef{ConnectorID: connector, Table: name})
	}
	raw, err := sample.Draft(sample.VC, sources, set)
	require.NoError(t, err)
	var def ontologyagent.Definition
	require.NoError(t, json.Unmarshal(raw, &def))
	holdings := access.Holdings{Tables: tables, Documents: []access.DocumentRef{{ID: "doc-press", Set: access.SetRef{SetID: set}}}}

	// A read checks the load's marker in Helix first: this one holds only that marker, and no data.
	marker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"m": []any{map[string]any{
			"ontology_version": "draft", "node_labels": []string{}, "edge_labels": []string{}, "deleting": false, "indexes": nil,
		}}})
	}))
	t.Cleanup(marker.Close)
	s, _, _ := findingsService(t)
	s.deps.FoundryRead = engineRead{agent: agent, helix: marker.URL}
	admit := func(t *testing.T, targets []access.Target, reads ...string) []bool {
		t.Helper()
		visibility, err := json.Marshal(ontologyagent.VisibilityOf(access.NewGrants(targets).Part(holdings)))
		require.NoError(t, err)
		sc := &admitScope{req: &foundryreadv1.ReadRequest{
			WorkspaceId: "ws-1", OntologyId: "ont-1", LoadId: "load-1", OntologyVersion: "draft",
			OntologyToml: def.OntologyTOML, MappingsToml: def.MappingsTOML, VisibilityJson: string(visibility),
			Lane: foundryreadv1.ReadLane_READ_LANE_ADMIT,
		}}
		items := make([]json.RawMessage, len(reads))
		for i, r := range reads {
			items[i] = json.RawMessage(r)
		}
		whole, err := s.admitCall(ctx, sc, items)
		require.NoError(t, err)
		return whole
	}
	const (
		cite = `{"evidence":{"entity":{"id":"sC-00003","type":"Company"},"prop":"press_round_on"}}`
		// a date the CRM export's tables state
		table = `{"evidence":{"entity":{"id":"sC-00003","type":"Company"},"prop":"first_seen_on"}}`
	)
	tablesOnly := []access.Target{access.ConnectorTarget(connector)}
	withSet := []access.Target{access.ConnectorTarget(connector), access.DocumentSetTarget(set)}

	assert.Equal(t, []bool{false, true}, admit(t, tablesOnly, cite, table), "a viewer without the Press set: the cite is narrowed, a table's read whole")
	assert.Equal(t, []bool{true, true}, admit(t, withSet, cite, table), "a viewer who holds the set: both whole")
	assert.Equal(t, []bool{false}, admit(t, []access.Target{access.DocumentSetTarget(set)}, table), "a viewer without the tables: the table's read is narrowed")
}
