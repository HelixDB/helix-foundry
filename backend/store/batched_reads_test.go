package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The lists' reads answer for several ontologies at once what the reads of
// one do: nothing of an ontology, a load or a version not asked for or not
// there, and naming none reads none.
func TestOntologiesReadTogether(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "TOG")
	o := f.ontology.ID
	other := foundryFixture{db: f.db, ontology: sampleOntology(t, f.db, id26("FWS-TOG2"), "TOG2")}
	bare := sampleOntology(t, f.db, id26("FWS-TOG3"), "TOG3")
	missing := id26("FO-missing")
	all := []string{o, other.ontology.ID, bare.ID, missing}

	// f: a ready load, then a failed one. other: a load queued.
	first := f.load(t, "TOG1")
	f.loaded(t, "w1")
	second := f.load(t, "TOG2")
	f.finish(t, "w1", "TOG2", model.FoundryGraphJobFailed)
	live := other.load(t, "TOGO")

	latest, err := f.db.ListLatestFoundryGraphJobs(ctx, all, model.FoundryGraphJobLoad)
	require.NoError(t, err)
	assert.Len(t, latest, 2)
	assert.Equal(t, second, latest[o].ID, "the newest, whatever became of it")
	assert.Equal(t, live, latest[other.ontology.ID].ID)

	active, err := f.db.ListActiveFoundryGraphJobs(ctx, all)
	require.NoError(t, err)
	alone, err := f.db.GetActiveFoundryGraphJob(ctx, other.ontology.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]*model.FoundryGraphJob{other.ontology.ID: alone}, active)

	loads, err := f.db.ListFoundryLoadsByID(ctx, []string{first, live, missing})
	require.NoError(t, err)
	require.Len(t, loads, 2)
	for ontologyID, loadID := range map[string]string{o: first, other.ontology.ID: live} {
		one, err := f.db.GetFoundryLoad(ctx, ontologyID, loadID)
		require.NoError(t, err)
		assert.Equal(t, one, loads[loadID])
	}

	// Two legacy versions of one ontology read its live sets, in the order
	// they were made; another ontology's reads its own.
	versionIDs := []string{id26("FV-TOG1"), id26("FV-TOG2"), id26("FV-TOGO"), missing}
	third := f.version(t, "TOG4")
	_, err = testDB.Exec(`UPDATE foundry_ontology_versions SET document_set_ids=NULL WHERE id<>?`, versionIDs[1])
	require.NoError(t, err)
	require.NoError(t, f.db.CreateFoundryDocumentSet(ctx, f.documentSet("TOG"), 10))
	for setID, ontologyID := range map[string]string{generalSetID(o): o, f.documentSet("TOG").ID: o, generalSetID(other.ontology.ID): other.ontology.ID} {
		_, err = testDB.Exec(`UPDATE foundry_document_sets SET ontology_id=? WHERE id=?`, ontologyID, setID)
		require.NoError(t, err)
	}
	versions, err := f.db.ListOntologyVersionSources(ctx, append(versionIDs, third))
	require.NoError(t, err)
	require.Len(t, versions, 4)
	sets := []string{generalSetID(o), f.documentSet("TOG").ID}
	assert.Equal(t, sets, versions[versionIDs[0]].DocumentSetIDs)
	assert.Equal(t, sets[:1], versions[versionIDs[1]].DocumentSetIDs, "a stored scope is as stored")
	assert.Equal(t, sets, versions[third].DocumentSetIDs)
	assert.Equal(t, []string{generalSetID(other.ontology.ID)}, versions[versionIDs[2]].DocumentSetIDs)
	assert.Equal(t, other.ontology.ID, versions[versionIDs[2]].OntologyID)
	one, err := f.db.GetOntologyVersionSources(ctx, o, versionIDs[0])
	require.NoError(t, err)
	assert.Equal(t, versions[versionIDs[0]], one)

	// Another workspace's documents count for nothing.
	f.uploaded(t, "TOG")
	counts, err := f.db.CountFoundryDocumentsBySet(ctx, bare.WorkspaceID, sets)
	require.NoError(t, err)
	assert.Empty(t, counts)

	none, err := f.db.ListLatestFoundryGraphJobs(ctx, nil, model.FoundryGraphJobLoad)
	require.NoError(t, err)
	assert.Empty(t, none)
	none, err = f.db.ListActiveFoundryGraphJobs(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, none)
	loads, err = f.db.ListFoundryLoadsByID(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, loads)
	versions, err = f.db.ListOntologyVersionSources(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, versions)
}

// A live plan is read with those of other ontologies as alone, and its
// newest step's entry as its steps list it.
func TestPlansReadTogether(t *testing.T) {
	ctx := context.Background()
	f := newPlanFixture(t, "PTG")
	p := f.newPlan("PTG")
	require.NoError(t, f.db.CreateOntologyPlan(ctx, p))
	f.confirm(t, p, f.step("PTG-1", p.ID, 0, model.PlanStepDraft, true, ""))

	plans, err := f.db.ListLiveOntologyPlans(ctx, []string{f.o.ID, f.other.ID})
	require.NoError(t, err)
	alone, err := f.db.LiveOntologyPlan(ctx, f.o.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]*model.OntologyPlan{f.o.ID: alone}, plans)

	entries, err := f.db.ListPlanStepEntries(ctx, []string{p.ID, id26("PL-missing")})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{p.ID: 0}, entries)
	_, err = testDB.Exec(`INSERT INTO foundry_ontology_generations (id, workspace_id, ontology_id, status, input, plan_id, created_at)
VALUES (?, ?, ?, 'failed', JSON_OBJECT('tables', JSON_ARRAY(), 'plan', JSON_OBJECT('plan_id', ?, 'entry', 1)), ?, ?)`,
		id26("FG-PTG-2"), f.ws, f.o.ID, p.ID, p.ID, time.Now().Add(time.Hour))
	require.NoError(t, err)
	entries, err = f.db.ListPlanStepEntries(ctx, []string{p.ID})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{p.ID: 1}, entries, "the newest step's")

	plans, err = f.db.ListLiveOntologyPlans(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, plans)
	entries, err = f.db.ListPlanStepEntries(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// Connectors' tables, newest syncs and what those changed are read together,
// for the workspace's own connectors only.
func TestConnectorsReadTogether(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "CTG")
	ws := f.ontology.WorkspaceID
	a, b := id26("CONN-CTGa"), id26("CONN-CTGb")
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := testDB.Exec(query, args...)
		require.NoError(t, err)
	}
	for _, connectorID := range []string{a, b} {
		require.NoError(t, f.db.CreateConnector(ctx, &model.Connector{ID: connectorID, WorkspaceID: ws, Kind: "stripe", Name: connectorID,
			Config: json.RawMessage(`{}`), SecretCiphertext: []byte{1}, SecretKeyID: "k1"}))
	}
	for i, sync := range [][2]string{{"CS-old", a}, {"CS-CTGa", a}, {"CS-CTGb", b}} {
		exec(`INSERT INTO connector_syncs (id, connector_id, workspace_id, status, created_at) VALUES (?, ?, ?, 'succeeded', DATE_ADD('2026-01-01', INTERVAL ? DAY))`,
			id26(sync[0]), sync[1], ws, i)
	}
	for i, row := range [][3]string{{a, "orders", "CS-CTGa"}, {a, "events", "CS-CTGa"}, {b, "orders", "CS-CTGb"}, {a, "orders", "CS-old"}} {
		if row[2] != "CS-old" {
			exec(`INSERT INTO connector_tables (id, connector_id, workspace_id, table_name, columns, primary_key, foreign_keys, s3_key, row_count, sync_id, synced_at)
VALUES (?, ?, ?, ?, '[]', '[]', '[]', '', 5, ?, '2026-01-02')`, id26("CT-"+row[2]+row[1]), row[0], ws, row[1], id26(row[2]))
		}
		exec(`INSERT INTO connector_change_batches (id, workspace_id, connector_id, table_name, seq, sync_id, kind, inserts, updates, deletes)
VALUES (?, ?, ?, ?, ?, ?, 'changes', 1, 0, 0)`, id26("CB-"+row[2]+row[1]), ws, row[0], row[1], i+1, id26(row[2]))
	}
	connectorIDs := []string{a, b, id26("CONN-missing")}

	syncs, err := f.db.ListLatestConnectorSyncs(ctx, ws, connectorIDs)
	require.NoError(t, err)
	assert.Len(t, syncs, 2)
	tables, err := f.db.ListTablesOfConnectors(ctx, ws, connectorIDs)
	require.NoError(t, err)
	assert.Len(t, tables, 2)
	batches, err := f.db.ListChangeBatchesOfSyncs(ctx, ws, []string{syncs[a].ID, syncs[b].ID})
	require.NoError(t, err)
	assert.Len(t, batches, 2)
	for _, connectorID := range connectorIDs[:2] {
		newest, err := f.db.ListConnectorSyncs(ctx, ws, connectorID, 1)
		require.NoError(t, err)
		assert.Equal(t, newest[0], syncs[connectorID])
		assert.NotEqual(t, id26("CS-old"), syncs[connectorID].ID)
		own, err := f.db.ListConnectorTables(ctx, ws, connectorID)
		require.NoError(t, err)
		assert.Equal(t, own, tables[connectorID])
		changed, err := f.db.ListConnectorChangeBatches(ctx, ws, syncs[connectorID].ID)
		require.NoError(t, err)
		assert.Equal(t, changed, batches[syncs[connectorID].ID])
	}
	assert.Len(t, tables[a], 2)
	assert.Equal(t, "events", tables[a][0].TableName, "by name")

	elsewhere := id26("FWS-elsewhere")
	for _, read := range []struct {
		ws           string
		connectorIDs []string
		syncIDs      []string
	}{{elsewhere, connectorIDs, []string{syncs[a].ID}}, {ws, nil, nil}} {
		syncs, err := f.db.ListLatestConnectorSyncs(ctx, read.ws, read.connectorIDs)
		require.NoError(t, err)
		assert.Empty(t, syncs)
		tables, err := f.db.ListTablesOfConnectors(ctx, read.ws, read.connectorIDs)
		require.NoError(t, err)
		assert.Empty(t, tables)
		batches, err := f.db.ListChangeBatchesOfSyncs(ctx, read.ws, read.syncIDs)
		require.NoError(t, err)
		assert.Empty(t, batches)
	}
}
