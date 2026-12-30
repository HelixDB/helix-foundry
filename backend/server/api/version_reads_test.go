package api

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/lru"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// versionReads counts how often each version's definition, or its mappings
// alone, is read. err fails every read of one.
type versionReads struct {
	*foundryStore
	definitions, mappings map[string]int
	err                   error
}

func (s *versionReads) GetOntologyVersion(ctx context.Context, ontologyID, id string) (*foundrymodel.OntologyVersion, error) {
	s.definitions[id]++
	if s.err != nil {
		return nil, s.err
	}
	return s.foundryStore.GetOntologyVersion(ctx, ontologyID, id)
}

func (s *versionReads) GetOntologyVersionMappings(ctx context.Context, ontologyID, id string) (string, error) {
	s.mappings[id]++
	if s.err != nil {
		return "", s.err
	}
	return s.foundryStore.GetOntologyVersionMappings(ctx, ontologyID, id)
}

// countedService is foundryService as New makes it, keeping what it reads of
// versions, over a store that counts those reads.
func countedService(t *testing.T) (*Service, *versionReads) {
	t.Helper()
	s, base, _ := foundryService(t)
	store := &versionReads{foundryStore: base, definitions: map[string]int{}, mappings: map[string]int{}}
	s.deps.DB = store
	s.routes, s.definitions = lru.New[keptRoutes](keptVersionRoutes, nil), lru.New(keptDefinitionBytes, readDefinition.size)
	return s, store
}

// loadedAt makes a ready load of ont-1 at the version its current one.
func loadedAt(store *versionReads, loadID, versionID string) {
	store.loads = append(store.loads, &foundrymodel.FoundryLoad{ID: loadID, WorkspaceID: "ws-1", OntologyID: "ont-1", VersionID: versionID,
		Version: 1, MarkerVersion: 1, Status: foundrymodel.FoundryLoadReady})
	store.ontologies["ont-1"].CurrentLoadID, store.ontologies["ont-1"].CurrentVersionID = &loadID, &versionID
}

// A page reads a load many times over: its version's definition, which never
// changes, is read for the first alone. A read of it that failed isn't kept.
func TestReadsReadAVersionOnce(t *testing.T) {
	ctx := context.Background()
	s, store := countedService(t)
	agentVersion(t, store.foundryStore, "v-1", "[mappings.one]\n")
	agentVersion(t, store.foundryStore, "v-2", "[mappings.two]\n")
	loadedAt(store, "load-1", "v-1")
	loadedAt(store, "load-2", "v-2")
	reader := &fakeFoundryRead{result: `{}`}
	s.deps.FoundryRead = reader
	read := func(loadID string) error {
		_, err := s.ReadFoundryGraph(ctx, &foundryv1.ReadFoundryGraphRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", LoadId: loadID,
			ReadsJson: `[{"entity":{"type":"Customer","id":"c-1"}}]`})
		return err
	}

	store.err = errors.New("db down")
	require.Equal(t, codes.Internal, status.Code(read("load-1")))
	store.err = nil
	for range 3 {
		require.NoError(t, read("load-1"))
	}
	require.NoError(t, read("load-2"))
	assert.Equal(t, map[string]int{"v-1": 2, "v-2": 1}, store.definitions)

	// A load is read at the version its row says, at every read.
	for _, l := range store.loads {
		if l.ID == "load-2" {
			l.Status = foundrymodel.FoundryLoadDeleted
		}
	}
	assert.Equal(t, codes.NotFound, status.Code(read("load-2")))
	assert.Len(t, reader.requests, 4)
}

// The document pages ask which ontologies read a set at every poll: a
// version's routes are read once, those that don't parse too, while its
// scope is read every time.
func TestDocumentSetsReadAVersionsRoutesOnce(t *testing.T) {
	ctx := context.Background()
	readBy := func(s *Service) []*foundryv1.FoundryDocumentSetReader {
		t.Helper()
		resp, err := s.ListFoundryDocumentSets(ctx, &foundryv1.ListFoundryDocumentSetsRequest{WorkspaceId: "ws-1"})
		require.NoError(t, err)
		require.Len(t, resp.GetSets(), 1)
		return resp.GetSets()[0].GetReadBy()
	}
	for mappings, routed := range map[string]bool{
		"[extractions.notes]\ndocuments = [\"set-general\"]\n": true,
		"not toml": false,
	} {
		s, store := countedService(t)
		agentVersion(t, store.foundryStore, "v-1", mappings, "set-general")
		loadedAt(store, "load-1", "v-1")
		for range 3 {
			got := readBy(s)
			require.Len(t, got, 1)
			assert.Equal(t, routed, got[0].GetRouted())
		}
		assert.Equal(t, map[string]int{"v-1": 1}, store.mappings)

		none := []string{}
		store.versions[len(store.versions)-1].DocumentSetIDs = &none
		assert.Empty(t, readBy(s), "the scope is not kept")
	}

	s, store := countedService(t)
	agentVersion(t, store.foundryStore, "v-1", "", "set-general")
	loadedAt(store, "load-1", "v-1")
	store.err = errors.New("db down")
	_, err := s.ListFoundryDocumentSets(ctx, &foundryv1.ListFoundryDocumentSetsRequest{WorkspaceId: "ws-1"})
	require.Equal(t, codes.Internal, status.Code(err))
	store.err = nil
	require.Len(t, readBy(s), 1)
	assert.Equal(t, map[string]int{"v-1": 2}, store.mappings, "a failed read is not kept")
}

// The Loads page's list reads no definition of versions that declare no
// subgraphs, which most don't.
func TestLoadsOfVersionsWithoutSubgraphsReadNoDefinition(t *testing.T) {
	s, store := countedService(t)
	s.deps.Cfg.Foundry.Ontology.SplitSubgraphs, s.deps.Cfg.Foundry.Graph.RemapInPlace = true, true
	agentVersion(t, store.foundryStore, "v-1", "")
	loadedAt(store, "load-1", "v-1")
	resp, err := s.ListFoundryLoads(context.Background(), &foundryv1.ListFoundryLoadsRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
	require.NoError(t, err)
	require.Len(t, resp.GetLoads(), 1)
	assert.Empty(t, resp.GetLoads()[0].GetSubgraphs())
	assert.Empty(t, store.definitions)
}

// The rate the host gives a database is the ontology's; none is said of a
// database it gives none for, or a deleted one.
func TestOntologyQueryLimit(t *testing.T) {
	ctx := context.Background()
	s, store, _ := foundryService(t)
	limit := func() *foundryv1.FoundryOntologyQueryLimit {
		t.Helper()
		resp, err := s.GetFoundryOntology(ctx, &foundryv1.GetFoundryOntologyRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		require.NoError(t, err)
		return resp.GetOntology().GetQueryLimit()
	}
	assert.Nil(t, limit())

	database := store.databases["tenant-1"]
	database.QueryLimit = &ports.QueryLimit{RequestsPerSecond: 5, Burst: 10}
	store.databases["tenant-1"] = database
	assert.EqualValues(t, 5, limit().GetRequestsPerSecond())
	assert.EqualValues(t, 10, limit().GetBurst())

	database.Deleted = true
	store.databases["tenant-1"] = database
	assert.Nil(t, limit())
}

// The connectors' list asks what the workspace pays for once, however many
// connectors it has, and reads it as Free when it can't be read.
func TestListConnectorsReadsThePlanOnce(t *testing.T) {
	plans := &countedPlans{stubFoundryPlans: &stubFoundryPlans{status: held("pro")}}
	s, store, _ := connectorService(t, "", plans)
	s.deps.Catalog = testCatalog()
	for _, id := range []string{"a", "b", "c"} {
		store.rows[id] = &foundrymodel.Connector{ID: id, WorkspaceID: "ws-1", Kind: "stripe", Name: id, Config: json.RawMessage(`{}`)}
	}
	list := func() []*foundryv1.Connector {
		t.Helper()
		plans.reads = 0
		resp, err := s.ListConnectors(context.Background(), &foundryv1.ListConnectorsRequest{WorkspaceId: "ws-1"})
		require.NoError(t, err)
		require.Len(t, resp.GetConnectors(), 3)
		assert.Equal(t, 1, plans.reads)
		return resp.GetConnectors()
	}
	pro := list()[0].GetSchedule().GetEffectiveEverySeconds()
	plans.err = errors.New("billing is down")
	assert.Greater(t, list()[0].GetSchedule().GetEffectiveEverySeconds(), pro, "Free syncs less often")
}
