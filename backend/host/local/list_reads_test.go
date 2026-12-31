package local

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// listFixture is a workspace whose lists the site reads on every page, with
// ontologies and connectors in every state a list tells apart.
type listFixture struct {
	rebuildFixture
	api     deleteFixture
	project string
}

func newListFixture(t *testing.T) listFixture {
	t.Helper()
	f := newDeleteFixture(t)
	ws, connector := f.workspace(t, "lists")
	require.NoError(t, f.st.DeleteConnector(context.Background(), ws, connector))
	project, err := f.dir.CreateProject(context.Background(), ws, "default", "Default")
	require.NoError(t, err)
	return listFixture{rebuildFixture: rebuildFixture{db: f.db, st: f.st, ws: ws, log: &bytes.Buffer{}}, api: f, project: project.ID}
}

func (f listFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := f.db.Exec(query, args...)
	require.NoError(t, err)
}

// tenant makes a database named for the ontology it is bound to.
func (f listFixture) tenant(t *testing.T, ontologyID, name string) string {
	t.Helper()
	tenantID := id.New()
	f.exec(t, `INSERT INTO tenants (id, workspace_id, project_id, name, slug, status) VALUES (?, ?, ?, ?, ?, 'active')`,
		tenantID, f.ws, f.project, name, tenantID)
	f.exec(t, `UPDATE foundry_ontologies SET tenant_id=? WHERE id=?`, tenantID, ontologyID)
	return tenantID
}

// set makes a document set holding documents uploaded, one still waiting for
// its bytes, and one deleted.
func (f listFixture) set(t *testing.T, tag string, documents int) string {
	t.Helper()
	ctx := context.Background()
	setID := tagID("ST" + tag)
	require.NoError(t, f.st.CreateFoundryDocumentSet(ctx, &model.FoundryDocumentSet{ID: setID, WorkspaceID: f.ws, Name: "Set " + tag}, 1000))
	for i := range documents + 2 {
		docID := tagID(fmt.Sprintf("DC%s%d", tag, i))
		token := "doc-" + docID
		_, _, err := f.st.CreateFoundryDocument(ctx, &model.FoundryDocument{ID: docID, WorkspaceID: f.ws, SetID: setID, Name: docID + ".md",
			MediaType: model.FoundryMediaMarkdown, SizeBytes: 1, SHA256: fmt.Sprintf("%064s", docID), ClientToken: &token, S3Key: docID},
			model.FoundryDocumentCap{Max: 1000})
		require.NoError(t, err)
		if i < documents {
			f.exec(t, `UPDATE foundry_documents SET status='uploaded' WHERE id=?`, docID)
		}
	}
	return setID
}

// version stores an agent draft of the ontology reading sets, with an
// [extractions] route of the first of them and the subgraphs named.
func (f listFixture) version(t *testing.T, ontologyID, tag string, sets []string, subgraphs ...string) string {
	t.Helper()
	ontology := "version = \"1\"\n"
	for _, name := range subgraphs {
		ontology += fmt.Sprintf("[subgraphs.%s]\ndescription = \"%s.\"\n", name, name)
	}
	mappings := ""
	if len(sets) > 0 {
		mappings = fmt.Sprintf("[extractions.read]\ndocuments = [%q]\n", sets[0])
	}
	definition, err := json.Marshal(map[string]string{"format": "agent_bundle", "status": "done", "ontology_toml": ontology, "mappings_toml": mappings})
	require.NoError(t, err)
	v := &model.OntologyVersion{ID: tagID("FV" + tag), WorkspaceID: f.ws, OntologyID: ontologyID, Source: model.OntologySourceGenerated,
		Format: model.OntologyFormatAgentBundle, Definition: definition, DocumentSetIDs: &sets}
	require.NoError(t, f.st.CreateOntologyVersion(context.Background(), v))
	return v.ID
}

func (f listFixture) makeCurrent(t *testing.T, ontologyID, versionID string) {
	t.Helper()
	f.exec(t, `UPDATE foundry_ontologies SET current_version_id=? WHERE id=?`, versionID, ontologyID)
}

// plan gives the ontology a live plan of two entries, core then sales, with
// a step of each entry in steps, the newest last.
func (f listFixture) plan(t *testing.T, ontologyID, tag, state string, holdReason, holdEntry any, steps ...int) {
	t.Helper()
	planID := tagID("PL" + tag)
	f.exec(t, `INSERT INTO foundry_ontology_plans (id, workspace_id, ontology_id, state, live_key, plan, hold_reason, hold_entry, created_by_user_id)
VALUES (?, ?, ?, ?, ?, '{"goal":"","entries":[{"name":"core"},{"name":"sales"}],"left_out":[]}', ?, ?, ?)`,
		planID, f.ws, ontologyID, state, ontologyID, holdReason, holdEntry, tagID("USER"))
	for i, entry := range steps {
		f.exec(t, `INSERT INTO foundry_ontology_generations (id, workspace_id, ontology_id, status, input, plan_id, created_at)
VALUES (?, ?, ?, 'succeeded', JSON_OBJECT('tables', JSON_ARRAY(), 'plan', JSON_OBJECT('plan_id', ?, 'entry', ?)), ?, DATE_ADD('2026-01-01', INTERVAL ? DAY))`,
			tagID(fmt.Sprintf("GN%s%d", tag, i)), f.ws, ontologyID, planID, entry, planID, i)
	}
}

// ontologies adds an ontology in each state the list tells apart, with ids
// and names from tag, and returns what the list says of each, by id.
func (f listFixture) ontologies(t *testing.T, tag string) map[string]*foundryv1.FoundryOntology {
	t.Helper()
	ctx := context.Background()
	want := map[string]*foundryv1.FoundryOntology{}
	add := func(state string, out *foundryv1.FoundryOntology) *foundryv1.FoundryOntology {
		out.Id, out.Name, out.ProjectId, out.TenantId, out.AutoRefresh = tagID("FO"+tag+state), "Ontology "+tag+state, tagID("FP"+tag+state), tagID("FT"+tag+state), true
		if out.Counts == nil {
			out.Counts = &foundryv1.FoundryOntologyCounts{}
		}
		want[out.Id] = out
		return out
	}
	bare := func(state string) string {
		o := &model.FoundryOntology{ID: tagID("FO" + tag + state), WorkspaceID: f.ws, Name: "Ontology " + tag + state, ProjectID: tagID("FP" + tag + state),
			TenantID: tagID("FT" + tag + state), ClientToken: "ontology-" + tag + state}
		require.NoError(t, f.st.CreateFoundryOntology(ctx, o))
		return o.ID
	}
	limit := &foundryv1.FoundryOntologyQueryLimit{RequestsPerSecond: 20, Burst: 40}
	ready := func(state, version string) *foundryv1.FoundryOntologyCurrentLoad {
		return &foundryv1.FoundryOntologyCurrentLoad{Id: tagID("FJ" + tag + state), Version: version, VersionId: tagID("FV" + tag + state)}
	}
	wide, narrow := f.set(t, tag+"W", 3), f.set(t, tag+"N", 1)

	// Nothing but its row; its database is unknown to the host.
	bare("BARE")
	add("BARE", &foundryv1.FoundryOntology{})

	// A deleted database has no name; the current version counts with no load.
	drafted := bare("DRAFTED")
	f.exec(t, `UPDATE tenants SET deleted_at=NOW(6) WHERE id=?`, f.tenant(t, drafted, "Gone"))
	f.makeCurrent(t, drafted, f.version(t, drafted, tag+"DRAFTED", []string{wide, narrow, wide}, "core", "sales"))
	f.plan(t, drafted, tag+"DRAFTED", "running", nil, nil, 1, 0)
	add("DRAFTED", &foundryv1.FoundryOntology{
		CurrentVersionId: proto.String(tagID("FV" + tag + "DRAFTED")), Counts: &foundryv1.FoundryOntologyCounts{Documents: 4},
		Subgraphs: []*foundryv1.OntologyVersionSubgraph{{Name: "core", Description: "core."}, {Name: "sales", Description: "sales."}},
		LivePlan:  &foundryv1.FoundryOntologyLivePlan{Id: tagID("PL" + tag + "DRAFTED"), State: "running", EntryName: "core"},
	})

	// Loaded at version 1 while version 2 is current: the load's version's
	// scope counts, the current version's subgraphs show. The newest load
	// failed, and an extract runs, which a due refresh waits for.
	loaded := f.ontology(t, tag+"LOADED", false)
	f.tenant(t, loaded, "Sales")
	f.exec(t, `UPDATE foundry_ontology_versions SET document_set_ids=JSON_ARRAY(?) WHERE id=?`, narrow, tagID("FV"+tag+"LOADED"))
	f.makeCurrent(t, loaded, f.version(t, loaded, tag+"SECOND", []string{wide}, "billing"))
	f.load(t, loaded, tagID("FV"+tag+"SECOND"), "FJ"+tag+"FAILED")
	f.end(t, tagID("FJ"+tag+"FAILED"), model.FoundryGraphJobFailed)
	f.exec(t, `INSERT INTO foundry_load_jobs (id, workspace_id, ontology_id, version_id, load_id, kind, status, phase, active_key, documents_total)
VALUES (?, ?, ?, ?, ?, 'extract', 'running', 'documents', 1, 7)`, tagID("FX"+tag+"LOADED"), f.ws, loaded, tagID("FV"+tag+"LOADED"), tagID("FJ"+tag+"LOADED"))
	f.exec(t, `UPDATE foundry_ontologies SET refresh_due_at='2026-01-01' WHERE id=?`, loaded)
	f.plan(t, loaded, tag+"LOADED", "holding", "review", 1, 0)
	add("LOADED", &foundryv1.FoundryOntology{
		DatabaseName: "Sales", QueryLimit: limit, CurrentVersionId: proto.String(tagID("FV" + tag + "SECOND")),
		LastLoad:    &foundryv1.FoundryOntologyLastLoad{JobId: tagID("FJ" + tag + "FAILED"), Status: "failed"},
		CurrentLoad: ready("LOADED", "foundry-v1"), Counts: &foundryv1.FoundryOntologyCounts{Documents: 1},
		ActiveJob: &foundryv1.FoundryOntologyActiveJob{Kind: "extract", LoadId: tagID("FJ" + tag + "LOADED"), Phase: "documents",
			Progress: &foundryv1.FoundryGraphJobProgress{DocumentsTotal: 7}},
		RefreshDueAt: timestamppb.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)), RefreshWaiting: "busy",
		Subgraphs: []*foundryv1.OntologyVersionSubgraph{{Name: "billing", Description: "billing."}},
		LivePlan:  &foundryv1.FoundryOntologyLivePlan{Id: tagID("PL" + tag + "LOADED"), State: "holding", HoldReason: "review", EntryName: "sales"},
	})

	// A legacy version's scope is its ontology's own live sets.
	legacy := f.ontology(t, tag+"LEGACY", false)
	f.tenant(t, legacy, "Legacy")
	f.exec(t, `UPDATE foundry_ontology_versions SET document_set_ids=NULL WHERE id=?`, tagID("FV"+tag+"LEGACY"))
	f.exec(t, `UPDATE foundry_document_sets SET ontology_id=? WHERE id=?`, legacy, f.set(t, tag+"L", 2))
	add("LEGACY", &foundryv1.FoundryOntology{
		DatabaseName: "Legacy", QueryLimit: limit, CurrentLoad: ready("LEGACY", "foundry-v1"), Counts: &foundryv1.FoundryOntologyCounts{Documents: 2},
		LastLoad: &foundryv1.FoundryOntologyLastLoad{JobId: tagID("FJ" + tag + "LEGACY"), Status: "succeeded"},
	})
	return want
}

// connectors adds a connector never synced, one synced twice whose newest
// sync changed two tables, and returns the second's id.
func (f listFixture) connectors(t *testing.T, tag string) string {
	t.Helper()
	connector := func(tag string) string {
		connectorID := tagID("CN" + tag)
		require.NoError(t, f.st.CreateConnector(context.Background(), &model.Connector{ID: connectorID, WorkspaceID: f.ws, Kind: "stripe",
			Name: "Stripe " + tag, Config: json.RawMessage(`{}`), SecretCiphertext: []byte("sealed"), SecretKeyID: "k1"}))
		return connectorID
	}
	connector(tag + "NEW")
	synced := connector(tag + "SYNCED")
	for i, sync := range []string{"OLD", "NEWEST"} {
		f.exec(t, `INSERT INTO connector_syncs (id, connector_id, workspace_id, status, created_at) VALUES (?, ?, ?, 'succeeded', DATE_ADD('2026-01-01', INTERVAL ? DAY))`,
			tagID("SY"+tag+sync), synced, f.ws, i)
	}
	for seq, b := range []struct {
		sync, table string
		inserts     int
	}{{"OLD", "invoices", 100}, {"NEWEST", "invoices", 1}, {"NEWEST", "invoices", 2}, {"NEWEST", "customers", 4}} {
		f.exec(t, `INSERT INTO connector_change_batches (id, workspace_id, connector_id, table_name, seq, sync_id, kind, inserts, updates, deletes)
VALUES (?, ?, ?, ?, ?, ?, 'changes', ?, 0, 1)`, id.New(), f.ws, synced, b.table, seq, tagID("SY"+tag+b.sync), b.inserts)
	}
	for _, table := range []string{"invoices", "customers"} {
		f.exec(t, `INSERT INTO connector_tables (id, connector_id, workspace_id, table_name, columns, primary_key, foreign_keys, s3_key, row_count, sync_id, synced_at)
VALUES (?, ?, ?, ?, '[{"name":"id","type":"string"}]', '["id"]', '[]', '', 5, ?, '2026-01-02')`, id.New(), synced, f.ws, table, tagID("SY"+tag+"NEWEST"))
	}
	return synced
}

// statements is how many statements the server ran for call.
func (f listFixture) statements(t *testing.T, call func()) int {
	t.Helper()
	f.db.SetMaxOpenConns(1) // the count is a session's
	read := func() (n int) {
		var name string
		require.NoError(t, f.db.QueryRow(`SHOW SESSION STATUS LIKE 'Questions'`).Scan(&name, &n))
		return n
	}
	before := read()
	call()
	return read() - before
}

// The site reads the workspace's ontologies before it shows any page. The
// list says of each what reading it alone does, and costs the same reads
// however many there are.
func TestOntologyListReads(t *testing.T) {
	f := newListFixture(t)
	want := f.ontologies(t, "A")
	list := func() []*foundryv1.FoundryOntology {
		t.Helper()
		resp, err := f.api.foundry.ListFoundryOntologies(f.api.owner, &foundryv1.ListFoundryOntologiesRequest{WorkspaceId: f.ws})
		require.NoError(t, err)
		return resp.GetOntologies()
	}
	check := func() {
		t.Helper()
		got := list()
		require.Len(t, got, len(want))
		for _, o := range got {
			one, err := f.api.foundry.GetFoundryOntology(f.api.owner, &foundryv1.GetFoundryOntologyRequest{WorkspaceId: f.ws, OntologyId: o.GetId()})
			require.NoError(t, err)
			require.True(t, proto.Equal(o, one.GetOntology()), "listed %v\nalone  %v", o, one.GetOntology())
			// The times and the database's id are the rows' own.
			w := want[o.GetId()]
			w.CreatedAt = o.GetCreatedAt()
			if w.TenantId != o.GetTenantId() {
				w.TenantId = o.GetTenantId()
			}
			if w.LastLoad != nil {
				require.NotNil(t, o.GetLastLoad().GetFinishedAt())
				w.LastLoad.FinishedAt = o.GetLastLoad().GetFinishedAt()
			}
			if w.CurrentLoad != nil {
				require.NotNil(t, o.GetCurrentLoad().GetFinishedAt())
				w.CurrentLoad.FinishedAt = o.GetCurrentLoad().GetFinishedAt()
			}
			require.True(t, proto.Equal(w, o), "got  %v\nwant %v", o, w)
		}
	}
	check()

	few := f.statements(t, func() { list() })
	for _, tag := range []string{"B", "C", "D"} {
		for ontologyID, o := range f.ontologies(t, tag) {
			want[ontologyID] = o
		}
	}
	check()
	many := f.statements(t, func() { list() })
	t.Logf("%d statements", few)
	require.Equal(t, few, many, "listing %d ontologies takes the statements of %d", len(want), len(want)/4)
}

// The document sets' list says which ontologies read each set, and whether
// they route it, in the same reads however many ontologies there are once
// each version's routes were read.
func TestDocumentSetListReads(t *testing.T) {
	f := newListFixture(t)
	f.ontologies(t, "A")
	list := func() map[string][]*foundryv1.FoundryDocumentSetReader {
		t.Helper()
		resp, err := f.api.foundry.ListFoundryDocumentSets(f.api.owner, &foundryv1.ListFoundryDocumentSetsRequest{WorkspaceId: f.ws})
		require.NoError(t, err)
		out := map[string][]*foundryv1.FoundryDocumentSetReader{}
		for _, set := range resp.GetSets() {
			out[set.GetId()] = set.GetReadBy()
		}
		return out
	}
	first := f.statements(t, func() { list() })
	readBy := list()
	reads := func(set string, want ...*foundryv1.FoundryDocumentSetReader) {
		t.Helper()
		got := readBy[tagID("ST"+set)]
		require.Len(t, got, len(want))
		for _, w := range want {
			require.Contains(t, fmt.Sprint(got), fmt.Sprint(w))
		}
	}
	reads("AW", &foundryv1.FoundryDocumentSetReader{OntologyId: tagID("FOADRAFTED"), Routed: true})
	reads("AN", &foundryv1.FoundryDocumentSetReader{OntologyId: tagID("FOADRAFTED")}, &foundryv1.FoundryDocumentSetReader{OntologyId: tagID("FOALOADED")})
	reads("AL", &foundryv1.FoundryDocumentSetReader{OntologyId: tagID("FOALEGACY")})

	few := f.statements(t, func() { list() })
	require.Less(t, few, first, "a version's routes are read once")
	f.ontologies(t, "B")
	list()
	require.Equal(t, few, f.statements(t, func() { list() }))

	// A legacy version's scope is read at every call: a set its ontology
	// gains shows at once.
	f.exec(t, `UPDATE foundry_document_sets SET ontology_id=? WHERE id=?`, tagID("FOALEGACY"), tagID("STAW"))
	readBy = list()
	require.Len(t, readBy[tagID("STAW")], 2)
}

// The connectors' list reads the plan, the tables, the newest syncs and what
// they changed once each, and says of a connector what reading it alone does.
func TestConnectorListReads(t *testing.T) {
	f := newListFixture(t)
	synced := f.connectors(t, "A")
	list := func() []*foundryv1.Connector {
		t.Helper()
		resp, err := f.api.foundry.ListConnectors(f.api.owner, &foundryv1.ListConnectorsRequest{WorkspaceId: f.ws})
		require.NoError(t, err)
		return resp.GetConnectors()
	}
	got := list()
	require.Len(t, got, 2)
	for _, c := range got {
		one, err := f.api.foundry.GetConnector(f.api.owner, &foundryv1.GetConnectorRequest{WorkspaceId: f.ws, Id: c.GetId()})
		require.NoError(t, err)
		require.True(t, proto.Equal(c, one.GetConnector()), "listed %v\nalone  %v", c, one.GetConnector())
		if c.GetId() != synced {
			require.Empty(t, c.GetTables())
			require.Nil(t, c.GetLastSync())
			continue
		}
		require.Len(t, c.GetTables(), 2)
		require.Equal(t, "customers", c.GetTables()[0].GetName(), "by name")
		require.Equal(t, tagID("SYANEWEST"), c.GetLastSync().GetId())
		require.Len(t, c.GetLastSync().GetTables(), 2)
		require.EqualValues(t, 4, c.GetLastSync().GetTables()[0].GetInserts())
		require.EqualValues(t, 3, c.GetLastSync().GetTables()[1].GetInserts(), "a table's batches add up")
		require.EqualValues(t, 2, c.GetLastSync().GetTables()[1].GetDeletes())
	}

	few := f.statements(t, func() { list() })
	for _, tag := range []string{"B", "C", "D"} {
		f.connectors(t, tag)
	}
	require.Len(t, list(), 8)
	require.Equal(t, few, f.statements(t, func() { list() }))
}
