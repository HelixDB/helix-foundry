package syncer

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/events"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// memoryStore holds one workspace; leaseOwner is the worker that still holds every sync's lease.
type memoryStore struct {
	documentRows
	workspace  *workspace
	connectors map[string]*model.Connector
	tables     map[string]*model.ConnectorTable
	leaseOwner string
	// batches are the change batches recorded, by table; replaced the
	// snapshot keys left for the sweep, in order.
	batches  map[string][]*model.ConnectorChangeBatch
	replaced []string
	// failPrune fails the next prune, as an attempt that dies after writing its tables does.
	failPrune bool
	// owedForDropped are the excluded tables a drop owed refreshes for.
	owedForDropped []string
	// reconciles are the tables owed a reconcile, and stopped those whose
	// full read stopped at a limit, in order.
	reconciles, stopped []string
	// covered are the tables whose coverage was stored without a snapshot.
	covered []string
	// breaks are the accounts broken, as connector@generation:reason;
	// checked counts the tokens vended.
	breaks  []string
	checked int
	// renewErr fails every renewed credential's store.
	renewErr error
	// discarded are the cursors a sync of an older account generation
	// wrote, which the store dropped.
	discarded []string
	// audiences are each connector's stored audiences, read at audiencesAt;
	// problems the audience problems recorded, as "connector: problem", the
	// latest of each at problemAt. failAudiences fails the next
	// ReplaceSourceAudiences; onAudiences runs as one starts.
	audiences     map[string]connector.Audiences
	audiencesAt   map[string]time.Time
	problems      []string
	problemAt     map[string]time.Time
	failAudiences error
	onAudiences   func()
	// progress are the progress writes, as sync@worker; failProgress fails
	// every one.
	progress     []string
	states       []model.ConnectorSyncState
	failProgress error
}

func (m *memoryStore) MarkConnectorSyncProgress(_ context.Context, id, workerID string, state model.ConnectorSyncState, read bool) error {
	switch {
	case m.failProgress != nil:
		return m.failProgress
	case workerID != m.leaseOwner:
		return foundrystore.ErrNotFound
	}
	m.states = append(m.states, state)
	if read {
		m.progress = append(m.progress, id+"@"+workerID)
	}
	return nil
}

func (m *memoryStore) SourceAudienceRead(_ context.Context, workspaceID, connectorID string) (model.FoundrySourceAudienceRead, error) {
	if c := m.connectors[connectorID]; c == nil || c.WorkspaceID != workspaceID {
		return model.FoundrySourceAudienceRead{}, foundrystore.ErrNotFound
	}
	var out model.FoundrySourceAudienceRead
	if at, ok := m.audiencesAt[connectorID]; ok {
		out.ReadAt = &at
	}
	if at, ok := m.problemAt[connectorID]; ok {
		out.ProblemAt = &at
	}
	return out, nil
}

func (m *memoryStore) ReplaceSourceAudiences(_ context.Context, workspaceID, connectorID string, readAt time.Time, a connector.Audiences) error {
	if m.onAudiences != nil {
		m.onAudiences()
	}
	if err := m.failAudiences; err != nil {
		m.failAudiences = nil
		return err
	}
	if c := m.connectors[connectorID]; c == nil || c.WorkspaceID != workspaceID {
		return foundrystore.ErrNotFound
	}
	if m.audiences == nil {
		m.audiences, m.audiencesAt = map[string]connector.Audiences{}, map[string]time.Time{}
	}
	m.audiences[connectorID], m.audiencesAt[connectorID] = a, readAt
	return nil
}

func (m *memoryStore) RecordSourceAudienceProblem(_ context.Context, workspaceID, connectorID string, at time.Time, problem string) error {
	if c := m.connectors[connectorID]; c == nil || c.WorkspaceID != workspaceID {
		return foundrystore.ErrNotFound
	}
	if m.problemAt == nil {
		m.problemAt = map[string]time.Time{}
	}
	m.problems, m.problemAt[connectorID] = append(m.problems, connectorID+": "+problem), at
	return nil
}

func (m *memoryStore) BreakConnectorAccount(_ context.Context, _, connectorID string, generation int, reason string) (bool, error) {
	c := m.connectors[connectorID]
	if c == nil || c.Account == nil || c.Account.Generation != generation || c.Account.Broken != nil {
		return false, nil
	}
	c.Account.Broken = &reason
	m.breaks = append(m.breaks, fmt.Sprintf("%s@%d:%s", connectorID, generation, reason))
	return true, nil
}

func (m *memoryStore) MarkConnectorAccountChecked(context.Context, string, string) error {
	m.checked++
	return nil
}

func (m *memoryStore) RenewConnectorSecret(_ context.Context, workspaceID, connectorID string, was, sealed []byte, keyID string) (bool, error) {
	if m.renewErr != nil {
		return false, m.renewErr
	}
	c := m.connectors[connectorID]
	if c == nil || c.WorkspaceID != workspaceID || !bytes.Equal(c.SecretCiphertext, was) {
		return false, nil
	}
	c.SecretCiphertext, c.SecretKeyID = sealed, keyID
	return true, nil
}

func (m *memoryStore) WorkspaceDeleting(_ context.Context, id string) (bool, error) {
	if m.workspace == nil || m.workspace.ID != id {
		return false, foundrystore.ErrNotFound
	}
	return m.workspace.Deleting, nil
}

// workspace is the host's workspace, as Foundry's store reads it.
type workspace struct {
	ID       string
	Deleting bool
}

func (m *memoryStore) GetConnector(_ context.Context, workspaceID, id string) (*model.Connector, error) {
	c, ok := m.connectors[id]
	if !ok || c.WorkspaceID != workspaceID {
		return nil, foundrystore.ErrNotFound
	}
	copied := *c
	return &copied, nil
}

func (m *memoryStore) ListConnectorTables(context.Context, string, string) ([]*model.ConnectorTable, error) {
	var out []*model.ConnectorTable
	for _, t := range m.tables {
		copied := *t
		out = append(out, &copied)
	}
	return out, nil
}

// ConnectorTableTwins folds case alone, of what MySQL's collation does.
func (m *memoryStore) ConnectorTableTwins(_ context.Context, names []string) (map[string]string, error) {
	twins := map[string]string{}
	for i, name := range names {
		if first := names[slices.IndexFunc(names[:i+1], func(n string) bool { return strings.EqualFold(n, name) })]; first != name {
			twins[name] = first
		}
	}
	return twins, m.failStep("twins")
}

func (m *memoryStore) UpsertConnectorTable(_ context.Context, t *model.ConnectorTable, batch *model.ConnectorChangeBatch, workerID string) error {
	if workerID != m.leaseOwner {
		return foundrystore.ErrNotFound
	}
	if err := m.failStep("table"); err != nil {
		return err
	}
	if prev, ok := m.tables[t.TableName]; ok {
		t.ChangeSeq = prev.ChangeSeq
		if prev.ReconciledAt != nil && t.ReconciledAt == nil {
			m.reconciles = append(m.reconciles, t.TableName)
		}
		if prev.S3Key != t.S3Key {
			m.replaced = append(m.replaced, prev.S3Key)
		}
	}
	if batch != nil {
		t.ChangeSeq++
		batch.Seq = t.ChangeSeq
		m.batches[t.TableName] = append(m.batches[t.TableName], batch)
	}
	m.tables[t.TableName] = t
	return m.failStep("stored " + t.TableName)
}

// finish settles res's tables, as a terminal FinishConnectorSync does.
func (m *memoryStore) finish(res Result) {
	for _, table := range res.Settled {
		m.tables[table].ReconciledAt = &m.tables[table].SyncedAt
	}
}

func (m *memoryStore) ListConnectorChangeBatches(_ context.Context, _, syncID string) ([]*model.ConnectorChangeBatch, error) {
	var out []*model.ConnectorChangeBatch
	for _, batches := range m.batches {
		for _, b := range batches {
			if b.SyncID == syncID {
				out = append(out, b)
			}
		}
	}
	return out, nil
}

func (m *memoryStore) TouchConnectorTable(_ context.Context, _, table, syncID string, reconciled bool, workerID string) error {
	if workerID != m.leaseOwner {
		return foundrystore.ErrNotFound
	}
	// One NOW(6) stamps both, as MySQL's statement does.
	t, now := m.tables[table], time.Now()
	t.SyncID, t.SyncedAt = syncID, now
	if reconciled {
		t.ReconciledAt = &now
	}
	return m.failStep("stored " + table)
}

func (m *memoryStore) SetConnectorTablesReconciled(_ context.Context, _ string, tables []string, _ string, at *time.Time, workerID string) error {
	if workerID != m.leaseOwner {
		return foundrystore.ErrNotFound
	}
	for _, table := range tables {
		m.tables[table].ReconciledAt = at
	}
	if at == nil {
		m.reconciles = append(m.reconciles, tables...)
	} else {
		m.stopped = append(m.stopped, tables...)
	}
	return m.failStep("owed " + tables[0])
}

func (m *memoryStore) SetConnectorTableCoverage(_ context.Context, t *model.ConnectorTable, _, workerID string) error {
	if workerID != m.leaseOwner {
		return foundrystore.ErrNotFound
	}
	if stored := m.tables[t.TableName]; stored.S3Key == t.S3Key {
		stored.Coverage = t.Coverage
		m.covered = append(m.covered, t.TableName)
	}
	return m.failStep("covered " + t.TableName)
}

func (m *memoryStore) PruneConnectorTables(_ context.Context, _, _ string, keep []string, _, workerID string) ([]string, error) {
	if workerID != m.leaseOwner {
		return nil, foundrystore.ErrNotFound
	}
	if m.failPrune {
		m.failPrune = false
		return nil, errors.New("connection reset")
	}
	var removed []string
	for name, t := range m.tables {
		if !slices.Contains(keep, name) {
			removed = append(removed, name)
			m.replaced = append(m.replaced, t.S3Key)
			delete(m.tables, name)
		}
	}
	return removed, nil
}

func (m *memoryStore) DropExcludedConnectorTables(_ context.Context, _, _ string, excluded []string, _, workerID string) ([]string, error) {
	if workerID != m.leaseOwner {
		return nil, foundrystore.ErrNotFound
	}
	var removed []string
	for name, t := range m.tables {
		if slices.Contains(excluded, name) {
			removed = append(removed, name)
			m.replaced = append(m.replaced, t.S3Key)
			delete(m.tables, name)
		}
	}
	m.owedForDropped = append(m.owedForDropped, removed...)
	return removed, nil
}

func (m *memoryStore) UpdateConnectorCursor(_ context.Context, connectorID string, generation int, cursor json.RawMessage, _, workerID string) error {
	if workerID != m.leaseOwner {
		return foundrystore.ErrNotFound
	}
	c := m.connectors[connectorID]
	if current := AccountGeneration(c); *current != generation {
		m.discarded = append(m.discarded, string(cursor))
		return nil
	}
	c.ChangeCursor = cursor
	return nil
}

func (m *memoryStore) KeepConnectorReadPart(ctx context.Context, _, connectorID string, generation int, cursor json.RawMessage, s3Key, syncID, workerID string) error {
	if err := m.UpdateConnectorCursor(ctx, connectorID, generation, cursor, syncID, workerID); err != nil {
		return err
	}
	m.replaced = append(m.replaced, s3Key)
	return nil
}

func (m *memoryStore) ClearConnectorCursor(_ context.Context, connectorID string, cursor json.RawMessage) error {
	if c := m.connectors[connectorID]; bytes.Equal(c.ChangeCursor, cursor) {
		c.ChangeCursor = nil
	}
	return nil
}

type memorySnapshots struct{ objects map[string][]byte }

func (m *memorySnapshots) Put(_ context.Context, key string, body io.ReadSeeker) error {
	b, err := io.ReadAll(body)
	m.objects[key] = b
	return err
}

func (m *memorySnapshots) Open(_ context.Context, key string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(m.objects[key])), nil
}

func (m *memorySnapshots) Delete(_ context.Context, key string) error {
	delete(m.objects, key)
	return nil
}

func catalog(t *testing.T) *foundryplan.Catalog {
	t.Helper()
	c, err := foundryplan.NewCatalog(config.DefaultPlans())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// plan answers every workspace with one catalog plan, or err when Autumn is down.
type plan struct {
	code string
	err  error
}

func (p plan) Status(_ context.Context, _ string) (foundryplan.Status, error) {
	c, err := foundryplan.NewCatalog(config.DefaultPlans())
	if err != nil {
		return foundryplan.Status{}, err
	}
	if p.err != nil {
		return foundryplan.Status{Plan: c.Free()}, p.err
	}
	return foundryplan.Status{Plan: c.Get(p.code)}, nil
}

// stripeServer serves customers and charges; every other object is unreadable.
func stripeServer(t *testing.T, status int) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case status != http.StatusOK:
			w.WriteHeader(status)
		case r.URL.Path == "/v1/customers":
			_, _ = w.Write([]byte(`{"data":[{"id":"cus_1","email":"a@b.c"},{"id":"cus_2","name":"B"}],"has_more":false}`))
		case r.URL.Path == "/v1/charges":
			_, _ = w.Write([]byte(`{"data":[{"id":"ch_1","customer":"cus_1"}],"has_more":false}`))
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

type fixture struct {
	syncer    *Syncer
	store     *memoryStore
	snapshots *memorySnapshots
	documents *memoryObjects
	sync      *model.ConnectorSync
}

func newFixture(t *testing.T, stripeURL, kind string, settings string, p planReader) fixture {
	t.Helper()
	keys, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	sealed, keyID, _ := keys.Seal([]byte("sk_test_abc"), connector.SecretContext("conn-1"))
	endpoints := connector.DefaultEndpoints()
	endpoints.Stripe = stripeURL
	store := &memoryStore{
		workspace:  &workspace{ID: "ws-1"},
		leaseOwner: "worker-1",
		connectors: map[string]*model.Connector{"conn-1": {
			ID: "conn-1", WorkspaceID: "ws-1", Kind: kind, Config: json.RawMessage(settings),
			SecretCiphertext: sealed, SecretKeyID: keyID,
		}},
		tables:       map[string]*model.ConnectorTable{},
		batches:      map[string][]*model.ConnectorChangeBatch{},
		documentRows: newDocumentRows(),
	}
	snapshots := &memorySnapshots{objects: map[string][]byte{}}
	documents := &memoryObjects{objects: map[string][]byte{}}
	return fixture{
		syncer: &Syncer{
			DB: store, Catalog: connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{}), Keys: keys,
			Plans: p, PlanCatalog: catalog(t), Snapshots: snapshots, MaxRows: 100, MaxBytes: 1 << 20, TempDir: t.TempDir(),
			Documents: documents, MaxDocumentBytes: 1 << 10, MaxPDFBytes: 1 << 10, MaxPerStream: 1000, PurgeGrace: time.Hour,
			MonthBudget: func(time.Time) model.FoundryGraphBudget {
				return model.FoundryGraphBudget{CapMicros: 50e6, ReserveMicros: 10e6}
			},
			Allowances: func(time.Time) map[string]model.FoundrySetAllowance { return nil },
			AIUsedUp:   func(context.Context, string) (bool, error) { return store.aiUsedUp, nil },
		},
		store: store, snapshots: snapshots, documents: documents,
		sync: newSync("sync-1"),
	}
}

func newSync(id string) *model.ConnectorSync {
	owner := "worker-1"
	return &model.ConnectorSync{ID: id, ConnectorID: "conn-1", WorkspaceID: "ws-1", LeaseOwner: &owner}
}

// published is the snapshot keys connector_tables points at.
func (f fixture) published() []string {
	var keys []string
	for _, t := range f.store.tables {
		keys = append(keys, t.S3Key)
	}
	slices.Sort(keys)
	return keys
}

func (f fixture) stored() []string {
	keys := slices.Collect(maps.Keys(f.snapshots.objects))
	slices.Sort(keys)
	return keys
}

func lines(t *testing.T, gz []byte) []string {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func failure(t *testing.T, err error) *Failure {
	t.Helper()
	var f *Failure
	if !errors.As(err, &f) {
		t.Fatalf("error = %v, want *Failure", err)
	}
	return f
}

func TestSyncerRun(t *testing.T) {
	// Every readable object becomes one snapshot and one connector_tables row.
	t.Run("snapshots each readable table", func(t *testing.T) {
		f := newFixture(t, stripeServer(t, http.StatusOK), "stripe", `{"mode":"test"}`, nil)
		res, err := f.syncer.Run(context.Background(), f.sync)
		if err != nil {
			t.Fatal(err)
		}
		if res.Rows != 3 || len(f.store.tables) != 2 {
			t.Fatalf("rows = %d, tables = %v", res.Rows, f.store.tables)
		}
		customers := f.store.tables["customers"]
		if customers.RowCount != 2 || !strings.HasPrefix(customers.S3Key, "ws/ws-1/connectors/conn-1/customers/") || customers.SyncID != "sync-1" {
			t.Fatalf("customers = %+v", customers)
		}
		if string(customers.Columns) != `[{"name":"customer_id"},{"name":"email"},{"name":"name"}]` ||
			string(customers.PrimaryKey) != `["customer_id"]` || string(customers.ForeignKeys) != `[]` {
			t.Fatalf("customers schema = %s %s %s", customers.Columns, customers.PrimaryKey, customers.ForeignKeys)
		}
		charges := f.store.tables["charges"]
		if !strings.Contains(string(charges.ForeignKeys), `"referenced_table":"customers"`) {
			t.Fatalf("charges foreign keys = %s", charges.ForeignKeys)
		}
		if got := lines(t, f.snapshots.objects[customers.S3Key]); len(got) != 2 || !strings.Contains(got[0], `"customer_id":"cus_1"`) {
			t.Fatalf("snapshot = %q", got)
		}
	})
	// An unchanged source keeps its snapshots: a load reading them, and the graph, are left alone.
	t.Run("keeps the snapshot of an unchanged table", func(t *testing.T) {
		f := newFixture(t, stripeServer(t, http.StatusOK), "stripe", `{"mode":"test"}`, nil)
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		first := f.published()
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(f.published(), first) || !slices.Equal(f.stored(), first) || len(res.Changed) != 0 || len(f.store.replaced) != 0 {
			t.Fatalf("published %v, first %v, changed %v", f.published(), first, res.Changed)
		}
		if f.store.tables["customers"].SyncID != "sync-2" || f.store.tables["customers"].ReconciledAt == nil {
			t.Fatalf("customers = %+v", f.store.tables["customers"])
		}
	})
	// A retry of the same sync keeps what an earlier attempt wrote instead of
	// reading it again, so it never rewrites a published snapshot either.
	t.Run("skips the tables an earlier attempt wrote", func(t *testing.T) {
		f := newFixture(t, stripeServer(t, http.StatusOK), "stripe", `{"mode":"test"}`, nil)
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		first := f.published()
		res, err := f.syncer.Run(context.Background(), f.sync)
		if err != nil {
			t.Fatal(err)
		}
		if res.Rows != 3 || !slices.Equal(f.published(), first) || !slices.Equal(f.stored(), first) {
			t.Fatalf("rows = %d, published %v, first %v", res.Rows, f.published(), first)
		}
	})
	// A worker that lost its lease leaves the new owner's tables and objects alone.
	t.Run("publishes nothing after losing the lease", func(t *testing.T) {
		f := newFixture(t, stripeServer(t, http.StatusOK), "stripe", `{"mode":"test"}`, nil)
		f.store.leaseOwner = "worker-2"
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); fl.Permanent || !strings.Contains(fl.Error(), "lease lost") {
			t.Fatalf("failure = %+v", fl)
		}
		if len(f.store.tables) != 0 || len(f.snapshots.objects) != 0 {
			t.Fatalf("tables = %v, objects = %v", f.store.tables, f.stored())
		}
	})
	t.Run("drops tables no longer selected", func(t *testing.T) {
		f := newFixture(t, stripeServer(t, http.StatusOK), "stripe", `{"mode":"test"}`, nil)
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		f.store.connectors["conn-1"].Config = json.RawMessage(`{"mode":"test","tables":["charges"]}`)
		if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); err != nil {
			t.Fatal(err)
		}
		if _, ok := f.store.tables["customers"]; ok || len(f.store.replaced) != 1 {
			t.Fatalf("tables = %v, replaced = %v", f.store.tables, f.store.replaced)
		}
	})
	t.Run("syncs only the chosen tables", func(t *testing.T) {
		f := newFixture(t, stripeServer(t, http.StatusOK), "stripe", `{"mode":"test","tables":["charges"]}`, nil)
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		if _, ok := f.store.tables["customers"]; ok || len(f.store.tables) != 1 {
			t.Fatalf("tables = %v", f.store.tables)
		}
	})
	// Nothing of a deleted workspace is read with its stored credential.
	t.Run("ends the sync of a deleted workspace", func(t *testing.T) {
		for _, ws := range []*workspace{{ID: "ws-1", Deleting: true}, nil} {
			f := newFixture(t, "http://unused", "stripe", `{}`, nil)
			f.store.workspace = ws
			_, err := f.syncer.Run(context.Background(), f.sync)
			if fl := failure(t, err); !fl.Permanent || fl.Message != "the workspace was deleted" {
				t.Fatalf("workspace %+v: failure = %+v", ws, fl)
			}
		}
	})
	t.Run("ends the sync of a deleted connector", func(t *testing.T) {
		f := newFixture(t, stripeServer(t, http.StatusOK), "stripe", `{}`, nil)
		delete(f.store.connectors, "conn-1")
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); !fl.Permanent || fl.Message != "the connector was deleted" {
			t.Fatalf("failure = %+v", fl)
		}
	})
	// The deployment's list decides which kinds sync, whatever the plan.
	t.Run("stops a kind switched off", func(t *testing.T) {
		f := newFixture(t, stripeServer(t, http.StatusOK), "stripe", `{"mode":"test"}`, plan{code: "max"})
		f.syncer.Catalog = f.syncer.Catalog.Offering([]string{"mysql"})
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); !fl.Permanent || !fl.NotOffered || fl.Message != "Stripe connections are switched off here" {
			t.Fatalf("failure = %+v", fl)
		}
	})
	// A sync whose plan can't be read is tried again rather than run on a
	// guess: Free's rules would read every table in full and drop the cursor.
	t.Run("waits while the plan can't be read", func(t *testing.T) {
		f := newFixture(t, stripeServer(t, http.StatusOK), "stripe", `{"mode":"test"}`, plan{err: errors.New("billing is away")})
		const cursor = `{"since":"evt_1"}`
		f.store.connectors["conn-1"].ChangeCursor = json.RawMessage(cursor)
		res, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); fl.Permanent || fl.TablesFailed || res.Plan != nil {
			t.Fatalf("failure = %+v, plan = %+v", fl, res.Plan)
		}
		if got := string(f.store.connectors["conn-1"].ChangeCursor); got != cursor || len(f.store.tables) != 0 {
			t.Fatalf("cursor = %s, tables = %v", got, f.store.tables)
		}
	})
	// A key the provider rejects comes back every time until someone enters
	// another: for good, so the schedule pauses rather than failing daily.
	t.Run("stops for good on a rejected key, with its message", func(t *testing.T) {
		f := newFixture(t, stripeServer(t, http.StatusUnauthorized), "stripe", `{}`, nil)
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); !fl.Permanent || fl.Message != "Stripe rejected this key; check it and test again" {
			t.Fatalf("failure = %+v", fl)
		}
	})
	// Any other refusal may be a blip, so it is retried until attempts run out.
	t.Run("retries a source refusal that isn't the key's", func(t *testing.T) {
		f := newFixture(t, stripeServer(t, http.StatusServiceUnavailable), "stripe", `{}`, nil)
		_, err := f.syncer.Run(context.Background(), f.sync)
		var rejected *connector.AuthError
		if fl := failure(t, err); fl.Permanent || errors.As(err, &rejected) || !strings.Contains(fl.Message, "Stripe") {
			t.Fatalf("failure = %+v", fl)
		}
	})
	// A table over the limit fails alone; the others still sync.
	t.Run("fails a table over the row limit alone", func(t *testing.T) {
		f := newFixture(t, stripeServer(t, http.StatusOK), "stripe", `{}`, nil)
		f.syncer.MaxRows = 1
		res, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); fl.Permanent || !fl.TablesFailed ||
			fl.Message != "table customers has more than 1 rows, the most one table may hold; the other tables synced" ||
			!errors.Is(err, snapshot.ErrRowLimit) {
			t.Fatalf("failure = %+v", fl)
		}
		if _, ok := f.store.tables["customers"]; ok || f.store.tables["charges"] == nil || res.Rows != 1 {
			t.Fatalf("tables = %v, rows = %d", f.store.tables, res.Rows)
		}
	})
	t.Run("writes the row limit for a person", func(t *testing.T) {
		r := &run{s: &Syncer{MaxRows: 2_000_000}}
		if fl := r.limitFailure("ARInvoice", snapshot.ErrRowLimit, tableOverInFull); fl == nil || fl.table != "ARInvoice" || fl.cause != tableOverInFull ||
			fl.message != "table ARInvoice has more than 2,000,000 rows, the most one table may hold" {
			t.Fatalf("failure = %+v", fl)
		}
		if r.limitFailure("ARInvoice", errors.New("disk full"), tableOverInFull) != nil {
			t.Fatal("an error that is no limit is a limit failure")
		}
	})
}

// fakeKind discovers a fixed set of tables and writes each table's rows.
type fakeKind struct {
	discovery connector.Discovery
	rows      map[string][]string
	written   map[string]connector.Table
	syncErr   error
	// failOnce fails the next read of each table it names, once.
	failOnce map[string]error
	synced   []string
	sources  []connector.Source
}

func (k *fakeKind) Name() string                                          { return "fake" }
func (k *fakeKind) DisplayName() string                                   { return "Fake" }
func (k *fakeKind) Prepare(src connector.Source) (json.RawMessage, error) { return src.Settings, nil }
func (k *fakeKind) Hint(string) string                                    { return "" }

func (k *fakeKind) Discover(_ context.Context, src connector.Source) (connector.Discovery, error) {
	k.sources = append(k.sources, src)
	return k.discovery, nil
}

func (k *fakeKind) Sync(_ context.Context, src connector.Source, table connector.Table, w connector.RowWriter) (connector.Table, error) {
	k.sources = append(k.sources, src)
	k.synced = append(k.synced, table.Name)
	if k.syncErr != nil {
		return connector.Table{}, k.syncErr
	}
	if err := k.failOnce[table.Name]; err != nil {
		delete(k.failOnce, table.Name)
		return connector.Table{}, err
	}
	for _, row := range k.rows[table.Name] {
		if err := w.WriteJSON([]byte(row)); err != nil {
			return connector.Table{}, err
		}
	}
	if written, ok := k.written[table.Name]; ok {
		return written, nil
	}
	return table, nil
}

func newFakeFixture(t *testing.T, kind *fakeKind, settings string) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "fake", settings, nil)
	f.syncer.Catalog = connector.NewCatalogOf(kind)
	return f
}

func storedTable(name, key, syncID string) *model.ConnectorTable {
	return &model.ConnectorTable{TableName: name, S3Key: key, SyncID: syncID, RowCount: 4}
}

// A table the connector leaves out is never read nor stored, and what one
// held goes at the next sync, before anything else it does.
func TestSyncerExcludedTables(t *testing.T) {
	discovery := connector.Discovery{
		Tables:      []connector.Table{{Name: "orders"}, {Name: "customers"}},
		Unavailable: []connector.Unavailable{{Name: "profiles", Reason: "the key lacks profiles:read"}},
	}
	rows := map[string][]string{"orders": {`{"id":1}`}, "customers": {`{"id":2,"email":"a@example.com"}`}}
	excluding := func(t *testing.T, kind *fakeKind, tables ...string) fixture {
		f := newFakeFixture(t, kind, `{}`)
		f.store.connectors["conn-1"].ExcludedTables = tables
		return f
	}
	t.Run("never reads or stores an excluded table", func(t *testing.T) {
		kind := &fakeKind{discovery: discovery, rows: rows}
		f := excluding(t, kind, "customers")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(kind.synced, []string{"orders"}) || f.store.tables["customers"] != nil || f.store.tables["orders"] == nil {
			t.Fatalf("synced %v, tables %v", kind.synced, f.store.tables)
		}
	})
	t.Run("drops what an excluded table held", func(t *testing.T) {
		f := excluding(t, &fakeKind{discovery: discovery, rows: rows}, "customers")
		f.store.tables["customers"] = storedTable("customers", "customers-key", "sync-0")
		f.snapshots.objects["customers-key"] = []byte("x")
		res, err := f.syncer.Run(context.Background(), f.sync)
		if err != nil {
			t.Fatal(err)
		}
		if f.store.tables["customers"] != nil || !slices.Equal(f.store.replaced, []string{"customers-key"}) || res.StoredRows != 0 {
			t.Fatalf("tables %v, replaced %v, stored rows %d", f.store.tables, f.store.replaced, res.StoredRows)
		}
		// The drop owes the refreshes that take its rows out of the graphs.
		if !slices.Equal(f.store.owedForDropped, []string{"customers"}) {
			t.Fatalf("owed refreshes for %v", f.store.owedForDropped)
		}
	})
	t.Run("drops nothing, and owes nothing, once the table is gone", func(t *testing.T) {
		f := excluding(t, &fakeKind{discovery: discovery, rows: rows}, "customers")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		if f.store.owedForDropped != nil || f.store.replaced != nil {
			t.Fatalf("owed refreshes for %v, replaced %v", f.store.owedForDropped, f.store.replaced)
		}
	})
	// The rows go even when nothing else of the sync works out.
	t.Run("drops them before a read that fails", func(t *testing.T) {
		f := excluding(t, &fakeKind{discovery: discovery, rows: rows, syncErr: errors.New("connection reset")}, "customers")
		f.store.tables["customers"] = storedTable("customers", "customers-key", "sync-0")
		f.store.tables["orders"] = storedTable("orders", "orders-key", "sync-0")
		if _, err := f.syncer.Run(context.Background(), f.sync); err == nil {
			t.Fatal("the read succeeded")
		}
		if f.store.tables["customers"] != nil || f.store.tables["orders"] == nil || !slices.Equal(f.store.replaced, []string{"customers-key"}) {
			t.Fatalf("tables %v, replaced %v", f.store.tables, f.store.replaced)
		}
		if !slices.Equal(f.store.owedForDropped, []string{"customers"}) {
			t.Fatalf("a failed sync owed refreshes for %v", f.store.owedForDropped)
		}
	})
	// One the source can't read is no failure once it is left out.
	t.Run("ignores an excluded table the source can't read", func(t *testing.T) {
		f := excluding(t, &fakeKind{discovery: discovery, rows: rows}, "profiles")
		f.store.tables["profiles"] = storedTable("profiles", "profiles-key", "sync-0")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		if f.store.tables["profiles"] != nil || f.store.tables["customers"] == nil {
			t.Fatalf("tables %v", f.store.tables)
		}
	})
	t.Run("loses no lease to drop them", func(t *testing.T) {
		f := excluding(t, &fakeKind{discovery: discovery, rows: rows}, "customers")
		f.store.tables["customers"] = storedTable("customers", "customers-key", "sync-0")
		f.store.leaseOwner = "worker-2"
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); fl.Permanent || !strings.Contains(fl.Error(), "lease lost") || f.store.tables["customers"] == nil {
			t.Fatalf("failure %+v, tables %v", fl, f.store.tables)
		}
	})
	// Discovery is the kind's, whatever the connector leaves out.
	t.Run("leaves the discovery as the kind found it", func(t *testing.T) {
		kind := &fakeKind{discovery: discovery, rows: rows}
		f := excluding(t, kind, "orders")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		if len(kind.discovery.Tables) != 2 || kind.discovery.Tables[0].Name != "orders" || !slices.Equal(kind.synced, []string{"customers"}) {
			t.Fatalf("discovery %v, synced %v", kind.discovery.Tables, kind.synced)
		}
	})
}

func TestSyncerUnavailableTables(t *testing.T) {
	discovery := connector.Discovery{
		Tables:      []connector.Table{{Name: "orders"}},
		Unavailable: []connector.Unavailable{{Name: "big", Reason: "is 3.1 GB, over the 2 GB limit"}, {Name: "charges"}},
	}
	rows := map[string][]string{"orders": {`{"id":1}`}}
	// The default choice syncs every table, so one synced before must not
	// silently disappear because it cannot be read now. It fails alone,
	// keeping its snapshot, and owes a full read once it can be read again.
	t.Run("fails a stored table that turned unavailable alone", func(t *testing.T) {
		for name, want := range map[string]string{
			"big":     "table big can't be synced: is 3.1 GB, over the 2 GB limit; the other tables synced",
			"charges": "table charges can't be synced: the connection cannot read it; the other tables synced",
		} {
			f := newFakeFixture(t, &fakeKind{discovery: discovery, rows: rows}, `{}`)
			reconciled := time.Now()
			f.store.tables[name] = storedTable(name, "old-key", "sync-0")
			f.store.tables[name].ReconciledAt = &reconciled
			f.snapshots.objects["old-key"] = []byte("x")
			res, err := f.syncer.Run(context.Background(), f.sync)
			if fl := failure(t, err); fl.Permanent || !fl.TablesFailed || fl.Message != want {
				t.Fatalf("failure = %+v", fl)
			}
			kept, ok := f.store.tables[name]
			if !ok || kept.S3Key != "old-key" || kept.ReconciledAt != nil || f.snapshots.objects["old-key"] == nil || !slices.Equal(f.store.reconciles, []string{name}) {
				t.Fatalf("pruned or not owed %s: tables %v, owed %v", name, f.store.tables, f.store.reconciles)
			}
			if f.store.tables["orders"] == nil || res.Rows != 5 {
				t.Fatalf("orders = %+v, rows = %d", f.store.tables["orders"], res.Rows)
			}
		}
	})
	t.Run("fails an unavailable table chosen by name alone", func(t *testing.T) {
		f := newFakeFixture(t, &fakeKind{discovery: discovery, rows: rows}, `{"tables":["orders","big"]}`)
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); fl.Permanent || !fl.TablesFailed ||
			fl.Message != "table big can't be synced: is 3.1 GB, over the 2 GB limit; the other tables synced" || f.store.tables["orders"] == nil {
			t.Fatalf("failure = %+v, tables = %v", fl, f.store.tables)
		}
	})
	// Nothing would sync: the owner must change the choice or the source.
	t.Run("fails for good when every table in scope is unavailable", func(t *testing.T) {
		f := newFakeFixture(t, &fakeKind{discovery: discovery, rows: rows}, `{"tables":["big","charges"]}`)
		f.store.tables["big"] = storedTable("big", "old-key", "sync-0")
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); !fl.Permanent || fl.TablesFailed ||
			fl.Message != "table big can't be synced: is 3.1 GB, over the 2 GB limit; table charges can't be synced: the connection cannot read it" {
			t.Fatalf("failure = %+v", fl)
		}
		if f.store.tables["big"] == nil || f.store.tables["big"].S3Key != "old-key" {
			t.Fatalf("tables = %v", f.store.tables)
		}
	})
	// A connection holds one of the tables whose names differ by case alone
	// (connector_tables' unique key): written too, the other would take its
	// place at every sync.
	t.Run("fails a table whose name differs from another's by case alone", func(t *testing.T) {
		twins := connector.Discovery{Tables: []connector.Table{{Name: "Users"}, {Name: "orders"}, {Name: "users"}}}
		both := map[string][]string{"Users": {`{"id":1}`}, "users": {`{"id":2}`}, "orders": {`{"id":1}`}}
		run := func(f fixture, id, refused, holds string) {
			t.Helper()
			_, err := f.syncer.Run(context.Background(), newSync(id))
			want := fmt.Sprintf("table %s can't be synced: its name differs from table %s's by no more than case, accents or symbols, and a connection holds only one of them; leave one out; the other tables synced", refused, holds)
			if fl := failure(t, err); fl.Permanent || !fl.TablesFailed || fl.Message != want {
				t.Fatalf("%s: failure = %+v", id, fl)
			}
			if f.store.tables[holds] == nil || f.store.tables[refused] != nil || f.store.tables["orders"] == nil {
				t.Fatalf("%s: tables = %v", id, f.store.tables)
			}
		}
		f := newFakeFixture(t, &fakeKind{discovery: twins, rows: both}, `{}`)
		run(f, "first", "users", "Users")
		if got := f.snapshotRows(t, "Users"); !slices.Equal(got, both["Users"]) {
			t.Fatalf("Users = %v", got)
		}
		before := f.published()
		run(f, "second", "users", "Users")
		if !slices.Equal(f.published(), before) {
			t.Fatal("an unchanged read published new snapshots")
		}
		// The one held stays, whichever the source lists first.
		f = newFakeFixture(t, &fakeKind{discovery: twins, rows: both}, `{}`)
		f.store.tables["users"] = storedTable("users", "old-key", "sync-0")
		run(f, "held", "Users", "users")
		// So does one held that the source can't read now.
		f = newFakeFixture(t, &fakeKind{discovery: connector.Discovery{Tables: []connector.Table{{Name: "orders"}, {Name: "users"}},
			Unavailable: []connector.Unavailable{{Name: "Users", Reason: "permission denied"}}}, rows: both}, `{}`)
		f.store.tables["Users"] = storedTable("Users", "old-key", "sync-0")
		if _, err := f.syncer.Run(context.Background(), f.sync); err == nil || f.store.tables["users"] != nil || f.store.tables["Users"].S3Key != "old-key" {
			t.Fatalf("err = %v, tables = %v", err, f.store.tables)
		}
		// Left out or not chosen, the other one is no conflict.
		for _, settings := range []string{`{}`, `{"tables":["users","orders"]}`} {
			f = newFakeFixture(t, &fakeKind{discovery: twins, rows: both}, settings)
			if settings == `{}` {
				f.store.connectors["conn-1"].ExcludedTables = []string{"Users"}
			}
			if _, err := f.syncer.Run(context.Background(), f.sync); err != nil || f.store.tables["users"] == nil || f.store.tables["Users"] != nil {
				t.Fatalf("%s: err = %v, tables = %v", settings, err, f.store.tables)
			}
		}
	})
	t.Run("ignores an unavailable table out of scope", func(t *testing.T) {
		for _, settings := range []string{`{}`, `{"tables":["orders"]}`} {
			f := newFakeFixture(t, &fakeKind{discovery: discovery, rows: rows}, settings)
			if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
				t.Fatalf("%s: %v", settings, err)
			}
		}
	})
	// A table the source no longer has at all is dropped; its snapshot waits for the sweep.
	t.Run("prunes a stored table that is gone", func(t *testing.T) {
		f := newFakeFixture(t, &fakeKind{discovery: discovery, rows: rows}, `{}`)
		f.store.tables["gone"] = storedTable("gone", "gone-key", "sync-0")
		f.snapshots.objects["gone-key"] = []byte("x")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		if _, ok := f.store.tables["gone"]; ok || !slices.Equal(f.store.replaced, []string{"gone-key"}) {
			t.Fatalf("tables = %v, replaced = %v", f.store.tables, f.store.replaced)
		}
	})
	// A probe that was rate limited is retried; only a real refusal fails for good.
	t.Run("retries a SaaS probe that was rate limited", func(t *testing.T) {
		posthog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "FROM groups") {
				w.WriteHeader(http.StatusTooManyRequests)
			}
			_, _ = w.Write([]byte(`{"results":[]}`))
		}))
		t.Cleanup(posthog.Close)
		f := newFixture(t, "", "posthog", `{"region":"us","project_id":"42","event_days":30}`, nil)
		endpoints := connector.DefaultEndpoints()
		endpoints.PostHogUS = posthog.URL
		f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
		f.store.tables["groups"] = storedTable("groups", "groups-key", "sync-0")
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); fl.Permanent || fl.Message != "PostHog returned HTTP 429; try again" {
			t.Fatalf("failure = %+v", fl)
		}
		if _, ok := f.store.tables["groups"]; !ok {
			t.Fatal("pruned groups")
		}
	})
	t.Run("covers a SaaS kind", func(t *testing.T) {
		f := newFixture(t, stripeServer(t, http.StatusOK), "stripe", `{"mode":"test"}`, nil)
		f.store.tables["subscriptions"] = storedTable("subscriptions", "sub-key", "sync-0")
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); fl.Permanent || !fl.TablesFailed ||
			fl.Message != "table subscriptions can't be synced: the connection cannot read it; the other tables synced" {
			t.Fatalf("failure = %+v", fl)
		}
		if f.store.tables["subscriptions"].S3Key != "sub-key" || f.store.tables["customers"] == nil {
			t.Fatalf("tables = %v", f.store.tables)
		}
	})
}

func TestSyncerWrittenTables(t *testing.T) {
	discovery := connector.Discovery{
		Tables:   []connector.Table{{Name: "orders", Columns: []connector.Column{{Name: "guess"}}}, {Name: "items"}},
		Settings: json.RawMessage(`{"region":"eu-west-2"}`),
	}
	rows := map[string][]string{"orders": {`{"id":1,"total":2}`, `{"id":2,"total":3}`}, "items": {`{"sku":"a"}`}}
	// A file source learns its exact columns and key while reading; they win over the test's guess.
	t.Run("stores the columns and key the kind wrote", func(t *testing.T) {
		kind := &fakeKind{discovery: discovery, rows: rows, written: map[string]connector.Table{"orders": {
			Name: "orders", Columns: []connector.Column{{Name: "id", Type: "integer"}, {Name: "total", Type: "float", Nullable: true}},
			PrimaryKey: []string{"id"},
		}}}
		f := newFakeFixture(t, kind, `{"region":""}`)
		res, err := f.syncer.Run(context.Background(), f.sync)
		if err != nil {
			t.Fatal(err)
		}
		total := res.Rows
		orders, items := f.store.tables["orders"], f.store.tables["items"]
		if total != 3 || string(orders.Columns) != `[{"name":"id","type":"integer"},{"name":"total","type":"float","nullable":true}]` ||
			string(orders.PrimaryKey) != `["id"]` || string(items.Columns) != `[]` {
			t.Fatalf("total = %d, orders = %s %s, items = %s", total, orders.Columns, orders.PrimaryKey, items.Columns)
		}
		// Discovery's corrected settings reach Sync but are not stored.
		for _, src := range kind.sources[1:] {
			if string(src.Settings) != `{"region":"eu-west-2"}` || !src.ForSync || src.WorkspaceID != "ws-1" {
				t.Fatalf("sync source = %+v", src)
			}
		}
		if !kind.sources[0].ForSync || string(f.store.connectors["conn-1"].Config) != `{"region":""}` {
			t.Fatalf("discover source = %+v, stored config = %s", kind.sources[0], f.store.connectors["conn-1"].Config)
		}
	})
	t.Run("skips only tables this sync wrote", func(t *testing.T) {
		kind := &fakeKind{discovery: discovery, rows: rows}
		f := newFakeFixture(t, kind, `{}`)
		f.store.tables["orders"] = storedTable("orders", "orders-key", "sync-1")
		read := time.Now()
		f.store.tables["orders"].ReconciledAt = &read // as every full read stores it
		f.store.tables["items"] = storedTable("items", "items-key", "sync-0")
		res, err := f.syncer.Run(context.Background(), f.sync)
		if err != nil {
			t.Fatal(err)
		}
		if total := res.Rows; !slices.Equal(kind.synced, []string{"items"}) || total != 5 || f.store.tables["orders"].S3Key != "orders-key" {
			t.Fatalf("synced = %v, total = %d, orders = %+v", kind.synced, res.Rows, f.store.tables["orders"])
		}
	})
	t.Run("fails a table over the byte limit alone", func(t *testing.T) {
		f := newFakeFixture(t, &fakeKind{discovery: discovery, rows: rows}, `{}`)
		f.syncer.MaxBytes = 12
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); fl.Permanent || !fl.TablesFailed ||
			fl.Message != "table orders holds more than 12 bytes, the most one table may hold; the other tables synced" {
			t.Fatalf("failure = %+v", fl)
		}
		if _, ok := f.store.tables["orders"]; ok || f.store.tables["items"] == nil {
			t.Fatalf("tables = %v", f.store.tables)
		}
	})
	// Nothing synced, and nothing will until the owner changes the source or the choice.
	t.Run("fails for good when every table is over a limit", func(t *testing.T) {
		f := newFakeFixture(t, &fakeKind{discovery: discovery, rows: rows}, `{}`)
		f.syncer.MaxBytes = 10
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); !fl.Permanent || fl.TablesFailed || fl.Message !=
			"table orders holds more than 10 bytes, the most one table may hold; table items holds more than 10 bytes, the most one table may hold" {
			t.Fatalf("failure = %+v", fl)
		}
	})
	t.Run("retries a failed read", func(t *testing.T) {
		f := newFakeFixture(t, &fakeKind{discovery: discovery, syncErr: errors.New("boom")}, `{}`)
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); fl.Permanent || fl.Message != "the sync failed; Helix will retry" {
			t.Fatalf("failure = %+v", fl)
		}
	})
}

// s3Bucket serves a path-style bucket of objects: listings and reads.
func s3Bucket(t *testing.T, objects map[string]string) string {
	t.Helper()
	return s3BucketCounting(t, objects, nil)
}

// s3BucketCounting is s3Bucket counting the objects it reads in gets, when set.
func s3BucketCounting(t *testing.T, objects map[string]string, gets *atomic.Int64) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/acme-exports/")
		if r.URL.Query().Get("list-type") == "2" {
			var keys []string
			for k := range objects {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<ListBucketResult><Name>acme-exports</Name>`))
			for _, k := range keys {
				fmt.Fprintf(w, `<Contents><Key>%s</Key><Size>%d</Size><ETag>"%d"</ETag></Contents>`, k, len(objects[k]), len(objects[k]))
			}
			_, _ = w.Write([]byte(`</ListBucketResult>`))
			return
		}
		if gets != nil {
			gets.Add(1)
		}
		body, ok := objects[key]
		if !ok || r.Header.Get("If-Match") != fmt.Sprintf(`"%d"`, len(body)) {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// TestSyncerS3 runs the s3 kind end to end against a fake bucket: tables
// from keys, a choice, exact columns, and a malformed file.
func TestSyncerS3(t *testing.T) {
	s3Fixture := func(t *testing.T, objects map[string]string, settings string) fixture {
		f := newFixture(t, "http://unused", "s3", settings, plan{code: "pro"})
		endpoints := connector.DefaultEndpoints()
		endpoints.S3 = s3Bucket(t, objects)
		f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{
			MaxSourceBytes: 1 << 20, MaxConnectorBytes: 1 << 20, MaxTableBytes: 1 << 20, TempDir: t.TempDir(),
		}, connector.EventsOptions{})
		return f
	}
	objects := map[string]string{
		"e2e/customers.csv":           "id,name\n1,Ada\n2,Grace\n",
		"e2e/events/2026-10-01.jsonl": "{\"id\":1,\"kind\":\"view\"}\n",
		"e2e/events/2026-10-02.jsonl": "{\"id\":2,\"page\":\"/p\"}\n",
	}
	settings := `{"bucket":"acme-exports","prefix":"e2e/","region":"eu-west-2","keys":{"access_key_id":"AKIAEXAMPLE"}%s}`
	t.Run("syncs the chosen tables with exact columns and drops the rest", func(t *testing.T) {
		f := s3Fixture(t, objects, fmt.Sprintf(settings, ""))
		f.store.tables["old"] = &model.ConnectorTable{TableName: "old", S3Key: "old-key", SyncID: "sync-0"}
		res, err := f.syncer.Run(context.Background(), f.sync)
		if err != nil {
			t.Fatal(err)
		}
		rows := res.Rows
		events := f.store.tables["events"]
		if rows != 4 || len(f.store.tables) != 2 ||
			string(events.Columns) != `[{"name":"id","type":"integer"},{"name":"kind","type":"string","nullable":true},{"name":"page","type":"string","nullable":true}]` ||
			string(events.PrimaryKey) != `["id"]` {
			t.Fatalf("rows = %d, tables = %v, events = %s %s", rows, f.store.tables, events.Columns, events.PrimaryKey)
		}
		if got := lines(t, f.snapshots.objects[events.S3Key]); len(got) != 2 || got[1] != `{"id":2,"kind":null,"page":"/p"}` {
			t.Fatalf("snapshot = %q", got)
		}
		f.store.connectors["conn-1"].Config = json.RawMessage(fmt.Sprintf(settings, `,"tables":["customers"]`))
		if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); err != nil {
			t.Fatal(err)
		}
		if _, ok := f.store.tables["events"]; ok || len(f.store.tables) != 1 {
			t.Fatalf("tables = %v", f.store.tables)
		}
	})
	// A stored table now over the source limit fails alone rather than vanishing.
	t.Run("fails a stored table that turned unavailable alone", func(t *testing.T) {
		f := s3Fixture(t, objects, fmt.Sprintf(settings, ""))
		f.syncer.Catalog = connector.NewCatalog(connector.Endpoints{S3: s3Bucket(t, objects)}, connector.Guard{AllowPrivate: true}, connector.S3Options{
			MaxSourceBytes: 30, MaxConnectorBytes: 1 << 20, MaxTableBytes: 1 << 20, TempDir: t.TempDir(),
		}, connector.EventsOptions{})
		f.store.tables["events"] = &model.ConnectorTable{TableName: "events", S3Key: "events-key", SyncID: "sync-0"}
		f.snapshots.objects["events-key"] = []byte("x")
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); fl.Permanent || !fl.TablesFailed ||
			fl.Message != "table events can't be synced: is 44 bytes, over the 30 bytes limit; the other tables synced" {
			t.Fatalf("failure = %+v", fl)
		}
		if f.store.tables["events"].S3Key != "events-key" || f.snapshots.objects["events-key"] == nil || f.store.tables["customers"] == nil {
			t.Fatalf("pruned: %v", f.store.tables)
		}
	})
	// A table without a unique id can't merge rows, but an unchanged one
	// needs no download: the kind Resets it whenever its files change. Its
	// first full read takes its file list, so the second sync follows it.
	t.Run("downloads a keyless table only when its files change", func(t *testing.T) {
		notes := map[string]string{"e2e/notes/2026-10-01.jsonl": "{\"text\":\"a\"}\n"}
		var gets atomic.Int64
		f := s3Fixture(t, nil, fmt.Sprintf(settings, ""))
		bucket := func(objects map[string]string) *connector.Catalog {
			endpoints := connector.DefaultEndpoints()
			endpoints.S3 = s3BucketCounting(t, objects, &gets)
			return connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{
				MaxSourceBytes: 1 << 20, MaxConnectorBytes: 1 << 20, MaxTableBytes: 1 << 20, TempDir: t.TempDir(),
			}, connector.EventsOptions{})
		}
		f.syncer.Catalog = bucket(notes)
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		key := f.store.tables["notes"].S3Key
		if string(f.store.tables["notes"].PrimaryKey) != `[]` || f.store.connectors["conn-1"].ChangeCursor == nil || gets.Load() != 1 {
			t.Fatalf("notes = %+v, cursor = %s, gets = %d", f.store.tables["notes"], f.store.connectors["conn-1"].ChangeCursor, gets.Load())
		}
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil || res.Mode != model.ConnectorSyncChanges || gets.Load() != 1 || f.store.tables["notes"].S3Key != key {
			t.Fatalf("unchanged: Run = (%+v, %v), gets = %d", res, err, gets.Load())
		}
		appended := maps.Clone(notes)
		appended["e2e/notes/2026-10-02.jsonl"] = "{\"text\":\"b\"}\n"
		f.syncer.Catalog = bucket(appended)
		res, err = f.syncer.Run(context.Background(), newSync("sync-3"))
		if err != nil || res.Mode != model.ConnectorSyncChanges || gets.Load() != 3 || f.store.tables["notes"].RowCount != 2 {
			t.Fatalf("appended: Run = (%+v, %v), gets = %d, notes = %+v", res, err, gets.Load(), f.store.tables["notes"])
		}
	})
	t.Run("fails for good on a malformed file", func(t *testing.T) {
		bad := maps.Clone(objects)
		bad["e2e/events/2026-10-02.jsonl"] = "{\"id\":2,\n"
		f := s3Fixture(t, bad, fmt.Sprintf(settings, ""))
		_, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); !fl.Permanent || fl.Message != "e2e/events/2026-10-02.jsonl record 1: the file ends inside a record" {
			t.Fatalf("failure = %+v", fl)
		}
	})
}

// changeKind is a fakeKind that can follow its tables: Start hands out
// cursor "c0", or start when set, and each Changes call applies the next scripted change.
type changeKind struct {
	fakeKind
	capture  connector.Capture
	start    json.RawMessage
	starts   int
	changes  []func(w connector.ChangeWriter) error
	cursors  []string
	released []string
	allowed  []connector.Capture
	// releasedWith is the credential the last Release ran with; releaseErr fails it.
	releasedWith string
	releaseErr   error
}

func (k *changeKind) Capture(src connector.Source, _ string) connector.Capture {
	k.allowed = src.Captures
	return k.capture
}

func (k *changeKind) Start(context.Context, connector.Source, []connector.Table) (connector.Start, error) {
	k.starts++
	if k.start != nil {
		return connector.Start{Cursor: k.start}, nil
	}
	return connector.Start{Cursor: json.RawMessage(`"c0"`)}, nil
}

func (k *changeKind) Changes(_ context.Context, _ connector.Source, _ []connector.Table, cursor json.RawMessage, w connector.ChangeWriter) (json.RawMessage, error) {
	k.cursors = append(k.cursors, string(cursor))
	if len(k.changes) == 0 {
		return cursor, nil
	}
	next := k.changes[0]
	k.changes = k.changes[1:]
	if err := next(w); err != nil {
		return nil, err
	}
	return json.RawMessage(fmt.Sprintf(`"c%d"`, len(k.cursors))), nil
}

func (k *changeKind) Release(_ context.Context, src connector.Source, cursor json.RawMessage) error {
	if k.releaseErr != nil {
		return k.releaseErr
	}
	k.released, k.releasedWith = append(k.released, string(cursor)), src.Secret
	return nil
}

func (k *changeKind) Name() string { return "fake" }

// behindKind is a changeKind that reads one read behind: Behind records the
// cursor each full read began from and the one stored before it, and
// hands back "b".
type behindKind struct {
	*changeKind
	behind []string
}

func (k *behindKind) Behind(next, prev json.RawMessage) json.RawMessage {
	k.behind = append(k.behind, string(next)+" after "+string(prev))
	return json.RawMessage(`"b"`)
}

// refreshes records the graph refreshes a sync owes, the sync that owed
// each and the spacing each asked for; fail refuses them.
type refreshes struct {
	tables [][]string
	syncs  []string
	every  []time.Duration
	fail   error
}

func (r *refreshes) OweFoundryRefreshes(_ context.Context, _, _, syncID string, tables []string, refreshEvery time.Duration) error {
	if r.fail != nil {
		return r.fail
	}
	r.tables, r.syncs, r.every = append(r.tables, tables), append(r.syncs, syncID), append(r.every, refreshEvery)
	return nil
}

func ordersKind(rows ...string) *changeKind {
	return &changeKind{capture: connector.CaptureCursor, fakeKind: fakeKind{
		discovery: connector.Discovery{Tables: []connector.Table{{Name: "orders", PrimaryKey: []string{"id"}}}},
		rows:      map[string][]string{"orders": rows},
	}}
}

// keylessKind is a changeKind that follows keyless tables too.
type keylessKind struct{ *changeKind }

func (keylessKind) FollowsKeyless() {}

// twoTablesKind follows orders and items, each with one row.
func twoTablesKind() *changeKind {
	kind := ordersKind(`{"id":1}`)
	kind.discovery.Tables = append(kind.discovery.Tables, connector.Table{Name: "items", PrimaryKey: []string{"id"}})
	kind.rows["items"] = []string{`{"id":1}`}
	return kind
}

func newChangeFixture(t *testing.T, kind connector.Kind, code string) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "fake", `{}`, plan{code: code})
	f.syncer.Catalog = connector.NewCatalogOf(kind)
	return f
}

// snapshotRows reads the rows connector_tables points at for table, sorted.
func (f fixture) snapshotRows(t *testing.T, table string) []string {
	t.Helper()
	rows := lines(t, f.snapshots.objects[f.store.tables[table].S3Key])
	slices.Sort(rows)
	return rows
}

func TestReconcileAfter(t *testing.T) {
	// Tables one full read reconciled come due at different syncs, each
	// always at the same point, never later than the plan's interval.
	every := 24 * time.Hour
	seen := map[time.Duration]bool{}
	for i := range 50 {
		table := fmt.Sprintf("table_%d", i)
		after := reconcileAfter(every, "conn-1", table)
		if after > every || after <= every*3/4 || after != reconcileAfter(every, "conn-1", table) {
			t.Fatalf("reconcileAfter(%s) = %s", table, after)
		}
		seen[after.Truncate(time.Hour)] = true
	}
	if len(seen) < 4 {
		t.Fatalf("50 tables come due in only %d hours of the last six", len(seen))
	}
	if reconcileAfter(every, "conn-1", "orders") == reconcileAfter(every, "conn-2", "orders") {
		t.Fatal("two connectors' tables of one name come due together")
	}
}

func TestSyncerChanges(t *testing.T) {
	// A full read compares with the previous snapshot; the batch is what an engine applying changes reads.
	t.Run("records a full read's changes as a batch", func(t *testing.T) {
		kind := ordersKind(`{"id":1,"n":"a"}`, `{"id":2,"n":"b"}`)
		f := newChangeFixture(t, kind, "free")
		res, err := f.syncer.Run(context.Background(), f.sync)
		if err != nil || !slices.Equal(res.Changed, []string{"orders"}) {
			t.Fatalf("Run = (%+v, %v)", res, err)
		}
		if b := f.store.batches["orders"]; len(b) != 1 || b[0].Kind != model.ConnectorReplaceBatch || b[0].Inserts != 2 {
			t.Fatalf("first batches = %+v", b)
		}
		kind.rows["orders"] = []string{`{"id":2,"n":"B"}`, `{"id":3,"n":"c"}`}
		res, err = f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil || !slices.Equal(res.Changed, []string{"orders"}) {
			t.Fatalf("Run = (%+v, %v)", res, err)
		}
		b := f.store.batches["orders"][1]
		if b.Kind != model.ConnectorChangesBatch || b.Inserts != 1 || b.Updates != 1 || b.Deletes != 1 || b.Seq != 2 || b.S3Key == nil {
			t.Fatalf("second batch = %+v", b)
		}
		got := lines(t, f.snapshots.objects[*b.S3Key])
		slices.Sort(got)
		want := []string{`{"op":"delete","key":{"id":1}}`, `{"op":"upsert","key":{"id":2},"row":{"id":2,"n":"B"}}`, `{"op":"upsert","key":{"id":3},"row":{"id":3,"n":"c"}}`}
		if !slices.Equal(got, want) {
			t.Fatalf("batch file = %v", got)
		}
		if len(f.store.replaced) != 1 {
			t.Fatalf("replaced = %v", f.store.replaced)
		}
	})
	// Free reads in full every time and keeps no cursor, even from a kind that could follow changes.
	t.Run("never follows changes on a plan without the capture method", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		f := newChangeFixture(t, kind, "free")
		for _, id := range []string{"sync-1", "sync-2"} {
			if _, err := f.syncer.Run(context.Background(), newSync(id)); err != nil {
				t.Fatal(err)
			}
		}
		if kind.starts != 0 || len(kind.cursors) != 0 || f.store.connectors["conn-1"].ChangeCursor != nil {
			t.Fatalf("starts = %d, cursors = %v", kind.starts, kind.cursors)
		}
	})
	// A database kind falls back from its log to a cursor column only if it knows the plan dropped the log.
	t.Run("tells the kind the capture methods the plan allows", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		want := []connector.Capture{connector.CaptureFull, connector.CaptureCursor, connector.CaptureEvents}
		if !slices.Equal(kind.allowed, want) {
			t.Fatalf("Captures = %v, want %v", kind.allowed, want)
		}
	})
	// The cursor is taken before the full read, so a change made during it is read again next time.
	// A first read's Start can take a slot; failing for good afterwards stores
	// no cursor the release tick could find it by.
	t.Run("gives back what a first read took when it fails for good", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		kind.syncErr = &connector.InvalidError{Message: "table orders is over the limit"}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err == nil {
			t.Fatal("the read succeeded")
		}
		if kind.starts != 1 || !slices.Equal(kind.released, []string{""}) {
			t.Fatalf("starts = %d, released = %q", kind.starts, kind.released)
		}
	})
	t.Run("keeps what a first read took while it may be retried", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		kind.syncErr = &connector.RefusedError{Message: "the database is restarting"}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err == nil {
			t.Fatal("the read succeeded")
		}
		if len(kind.released) != 0 {
			t.Fatalf("released = %q", kind.released)
		}
	})
	// A merge matches rows by the stored key; under a new key its deletes
	// would name the wrong fields, so the sync reads the table in full.
	t.Run("reads in full when a followed table's key changed", func(t *testing.T) {
		kind := ordersKind(`{"id":1,"n":"a"}`)
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		kind.discovery.Tables[0].PrimaryKey = []string{"id", "n"}
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil || res.Mode != model.ConnectorSyncFull || len(kind.cursors) != 0 {
			t.Fatalf("Run = (%+v, %v), change reads = %v", res, err, kind.cursors)
		}
		if got := prevKey(f.store.tables["orders"]); !slices.Equal(got, []string{"id", "n"}) {
			t.Fatalf("stored key = %v", got)
		}
	})
	// Widening a column leaves every row's bytes as they were; generation
	// must still see the new type.
	t.Run("records a new schema over unchanged rows", func(t *testing.T) {
		kind := ordersKind(`{"id":1,"n":"a"}`)
		kind.written = map[string]connector.Table{"orders": {Name: "orders", PrimaryKey: []string{"id"},
			Columns: []connector.Column{{Name: "id", Type: "integer"}, {Name: "n", Type: "text"}}}}
		f := newChangeFixture(t, kind, "free")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		key := f.store.tables["orders"].S3Key
		kind.written["orders"] = connector.Table{Name: "orders", PrimaryKey: []string{"id"},
			Columns: []connector.Column{{Name: "id", Type: "bigint"}, {Name: "n", Type: "text"}}}
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil || len(res.Changed) != 0 {
			t.Fatalf("Run = (%+v, %v)", res, err)
		}
		stored := f.store.tables["orders"]
		if stored.S3Key != key || !strings.Contains(string(stored.Columns), `"bigint"`) || len(f.store.batches["orders"]) != 1 {
			t.Fatalf("table = %+v, batches = %d", stored, len(f.store.batches["orders"]))
		}
	})
	// The kind names a version column; the merge must use it, or a replayed
	// export would undo newer rows.
	t.Run("keeps stored rows newer than a change read's", func(t *testing.T) {
		kind := ordersKind(`{"id":1,"n":"new","v":5}`, `{"id":2,"n":"b","v":1}`)
		kind.discovery.Tables[0].Version = "v"
		kind.changes = []func(connector.ChangeWriter) error{func(w connector.ChangeWriter) error {
			if err := w.UpsertJSON("orders", []byte(`{"id":1,"n":"stale","v":4}`)); err != nil {
				return err
			}
			return w.(connector.VersionedWriter).DeleteVersion("orders", map[string]any{"id": 2}, 2)
		}}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); err != nil {
			t.Fatal(err)
		}
		if got := f.snapshotRows(t, "orders"); !slices.Equal(got, []string{`{"id":1,"n":"new","v":5}`}) {
			t.Fatalf("rows = %v", got)
		}
	})
	t.Run("reads only changes once a cursor exists", func(t *testing.T) {
		kind := ordersKind(`{"id":1,"n":"a"}`, `{"id":2,"n":"b"}`)
		kind.changes = []func(connector.ChangeWriter) error{func(w connector.ChangeWriter) error {
			if err := w.UpsertJSON("orders", []byte(`{"id":2,"n":"B"}`)); err != nil {
				return err
			}
			return w.Delete("orders", map[string]any{"id": 1})
		}}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		if kind.starts != 1 || string(f.store.connectors["conn-1"].ChangeCursor) != `"c0"` {
			t.Fatalf("starts = %d, cursor = %s", kind.starts, f.store.connectors["conn-1"].ChangeCursor)
		}
		kind.synced = nil
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil {
			t.Fatal(err)
		}
		if res.Mode != model.ConnectorSyncChanges || len(kind.synced) != 0 || !slices.Equal(kind.cursors, []string{`"c0"`}) {
			t.Fatalf("mode = %s, synced = %v, cursors = %v", res.Mode, kind.synced, kind.cursors)
		}
		if got := f.snapshotRows(t, "orders"); !slices.Equal(got, []string{`{"id":2,"n":"B"}`}) {
			t.Fatalf("rows = %v", got)
		}
		b := f.store.batches["orders"][1]
		if b.Updates != 1 || b.Deletes != 1 || string(f.store.connectors["conn-1"].ChangeCursor) != `"c1"` {
			t.Fatalf("batch = %+v, cursor = %s", b, f.store.connectors["conn-1"].ChangeCursor)
		}
	})
	// An overlap re-read returns rows that did not change; it must not refresh a graph.
	t.Run("writes nothing when the changes change nothing", func(t *testing.T) {
		kind := ordersKind(`{"id":1,"n":"a"}`)
		kind.changes = []func(connector.ChangeWriter) error{func(w connector.ChangeWriter) error {
			return w.UpsertJSON("orders", []byte(`{"id":1,"n":"a"}`))
		}}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		key := f.store.tables["orders"].S3Key
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil || len(res.Changed) != 0 || f.store.tables["orders"].S3Key != key || len(f.store.batches["orders"]) != 1 {
			t.Fatalf("Run = (%+v, %v), batches = %v", res, err, f.store.batches["orders"])
		}
	})
	// The daily full read is what catches deletes a change read can't see.
	// It reads the table due after the change read, keeping the cursor
	// moving: the other tables take their changes as usual.
	t.Run("reads in full only the tables whose reconcile is due", func(t *testing.T) {
		kind := twoTablesKind()
		kind.changes = []func(connector.ChangeWriter) error{func(w connector.ChangeWriter) error {
			return w.UpsertJSON("items", []byte(`{"id":2}`))
		}}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-25 * time.Hour)
		f.store.tables["orders"].ReconciledAt = &old
		kind.synced, kind.rows["orders"] = nil, nil
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil || res.Mode != model.ConnectorSyncChanges || kind.starts != 1 || !slices.Equal(kind.cursors, []string{`"c0"`}) ||
			!slices.Equal(kind.synced, []string{"orders"}) || string(f.store.connectors["conn-1"].ChangeCursor) != `"c1"` {
			t.Fatalf("Run = (%+v, %v), starts = %d, cursors = %v, synced = %v", res, err, kind.starts, kind.cursors, kind.synced)
		}
		// The full read deleted orders' row; items merged its change.
		if got := f.store.tables["orders"]; got.RowCount != 0 || !got.ReconciledAt.After(old) {
			t.Fatalf("orders = %+v", got)
		}
		if got := f.snapshotRows(t, "items"); !slices.Equal(got, []string{`{"id":1}`, `{"id":2}`}) {
			t.Fatalf("items = %v", got)
		}
	})
	// Tables reconciled in one attempt are no longer due in the next, so a
	// reconcile longer than an attempt finishes rather than starting over.
	t.Run("finishes a reconcile that outlasts an attempt", func(t *testing.T) {
		kind := twoTablesKind()
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-25 * time.Hour)
		f.store.tables["orders"].ReconciledAt, f.store.tables["items"].ReconciledAt = &old, &old
		kind.synced, kind.failOnce = nil, map[string]error{"items": context.DeadlineExceeded}
		retried := newSync("sync-2")
		if _, err := f.syncer.Run(context.Background(), retried); err == nil || failure(t, err).Permanent {
			t.Fatalf("first attempt = %v, want a retried failure", err)
		}
		retried.Attempts = 2
		res, err := f.syncer.Run(context.Background(), retried)
		if err != nil || res.Mode != model.ConnectorSyncChanges || kind.starts != 1 {
			t.Fatalf("Run = (%+v, %v), starts = %d", res, err, kind.starts)
		}
		if !slices.Equal(kind.synced, []string{"orders", "items", "items"}) || !f.store.tables["items"].ReconciledAt.After(old) {
			t.Fatalf("synced = %v, items = %+v", kind.synced, f.store.tables["items"])
		}
	})
	// A table its database's log follows sees its deletes in the log: its
	// full read is a weekly safety net, not a daily one.
	t.Run("reconciles a table the log follows less often", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		kind.capture = connector.CaptureLog
		f := newChangeFixture(t, kind, "max")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		for i, c := range []struct {
			age  time.Duration
			full bool
		}{{25 * time.Hour, false}, {5 * 24 * time.Hour, false}, {7 * 24 * time.Hour, true}} {
			old := time.Now().Add(-c.age)
			f.store.tables["orders"].ReconciledAt = &old
			kind.synced = nil
			if _, err := f.syncer.Run(context.Background(), newSync(fmt.Sprintf("sync-%d", i+2))); err != nil {
				t.Fatal(err)
			}
			if got := len(kind.synced) == 1; got != c.full {
				t.Fatalf("reconciled %s ago: read in full = %t, want %t", c.age, got, c.full)
			}
		}
	})
	t.Run("reads in full when asked to", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		full := newSync("sync-2")
		full.Mode = model.ConnectorSyncFull
		if res, err := f.syncer.Run(context.Background(), full); err != nil || res.Mode != model.ConnectorSyncFull || kind.starts != 2 {
			t.Fatalf("Run = (%+v, %v)", res, err)
		}
	})
	// A kind that reads one read behind gives each full read's cursor the
	// bound of the one stored before it, so the read after a reconcile isn't
	// a second full scan; a change read's cursor is its own.
	t.Run("gives a full read's cursor the cursor before it", func(t *testing.T) {
		kind := &behindKind{changeKind: ordersKind(`{"id":1}`)}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		if res, err := f.syncer.Run(context.Background(), newSync("sync-2")); err != nil || res.Mode != model.ConnectorSyncChanges {
			t.Fatalf("Run = (%+v, %v)", res, err)
		}
		full := newSync("sync-3")
		full.Mode = model.ConnectorSyncFull
		if res, err := f.syncer.Run(context.Background(), full); err != nil || res.Mode != model.ConnectorSyncFull {
			t.Fatalf("Run = (%+v, %v)", res, err)
		}
		if want := []string{`"c0" after `, `"c0" after "b"`}; !slices.Equal(kind.behind, want) {
			t.Fatalf("Behind calls = %q, want %q", kind.behind, want)
		}
		if got := string(f.store.connectors["conn-1"].ChangeCursor); got != `"b"` {
			t.Fatalf("cursor = %s", got)
		}
	})
	// A source that no longer holds the changes after the cursor starts over from a full read.
	t.Run("starts over when the cursor expired", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		kind.changes = []func(connector.ChangeWriter) error{func(connector.ChangeWriter) error { return connector.ErrCursorExpired }}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil || res.Mode != model.ConnectorSyncFull || kind.starts != 2 || string(f.store.connectors["conn-1"].ChangeCursor) != `"c0"` {
			t.Fatalf("Run = (%+v, %v), starts = %d", res, err, kind.starts)
		}
	})
	// A purged binlog or a dropped slot is why every table was copied again,
	// so the connector's CDC status must say so after the full read.
	t.Run("shows a lost position as the last reset", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		kind.start = json.RawMessage(`{"cdc":{"position":"p0"}}`)
		kind.changes = []func(connector.ChangeWriter) error{func(connector.ChangeWriter) error {
			return &connector.PositionLostError{Reason: "the binlog was purged"}
		}}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); err != nil {
			t.Fatal(err)
		}
		var cursor struct {
			CDC struct {
				Position    string     `json:"position"`
				LastResetAt *time.Time `json:"last_reset_at"`
				LastReset   string     `json:"last_reset"`
			} `json:"cdc"`
		}
		stored := f.store.connectors["conn-1"].ChangeCursor
		if err := json.Unmarshal(stored, &cursor); err != nil || cursor.CDC.Position != "p0" ||
			cursor.CDC.LastReset != "the binlog was purged" || cursor.CDC.LastResetAt == nil {
			t.Fatalf("cursor = %s", stored)
		}
	})
	// A truncate or a schema change can't be followed row by row; that table is read whole.
	t.Run("reads a table in full when the reader resets it", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		kind.changes = []func(connector.ChangeWriter) error{func(w connector.ChangeWriter) error {
			w.Reset("orders", "truncated")
			return nil
		}}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		kind.synced, kind.rows["orders"] = nil, []string{`{"id":9}`}
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil || !slices.Equal(kind.synced, []string{"orders"}) || !slices.Equal(f.snapshotRows(t, "orders"), []string{`{"id":9}`}) {
			t.Fatalf("Run = (%+v, %v), synced = %v", res, err, kind.synced)
		}
		if res.Mode != model.ConnectorSyncChanges || string(f.store.connectors["conn-1"].ChangeCursor) != `"c1"` {
			t.Fatalf("mode = %s, cursor = %s", res.Mode, f.store.connectors["conn-1"].ChangeCursor)
		}
	})
	// A downgrade stops change reads; a replication slot left behind would fill the customer's disk.
	t.Run("gives back what the reader held when the plan stops allowing it", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		f.syncer.Plans = plan{code: "free"}
		if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(kind.released, []string{`"c0"`}) || f.store.connectors["conn-1"].ChangeCursor != nil {
			t.Fatalf("released = %v, cursor = %s", kind.released, f.store.connectors["conn-1"].ChangeCursor)
		}
	})
	// A deleted or paused connector's replication slot keeps WAL on the
	// customer's database until something drops it.
	t.Run("releases a stranded cursor with the stored credential and forgets it", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		if err := f.syncer.Release(context.Background(), f.store.connectors["conn-1"]); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(kind.released, []string{`"c0"`}) || kind.releasedWith != "sk_test_abc" || f.store.connectors["conn-1"].ChangeCursor != nil {
			t.Fatalf("released = %v with %q, cursor = %s", kind.released, kind.releasedWith, f.store.connectors["conn-1"].ChangeCursor)
		}
	})
	t.Run("keeps the cursor when the source refuses the release", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		kind.releaseErr = errors.New("connection refused")
		if err := f.syncer.Release(context.Background(), f.store.connectors["conn-1"]); err == nil {
			t.Fatal("Release succeeded against a refusing source")
		}
		if f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatal("the cursor was forgotten though its slot may still exist")
		}
	})
	t.Run("lists only kinds that hold something on their source", func(t *testing.T) {
		f := newChangeFixture(t, ordersKind(), "pro")
		if got := f.syncer.ReleaserKinds(); !slices.Equal(got, []string{"fake"}) {
			t.Fatalf("ReleaserKinds = %v", got)
		}
		f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
		if got := f.syncer.ReleaserKinds(); !slices.Equal(got, []string{"postgres"}) {
			t.Fatalf("default ReleaserKinds = %v, want [postgres]", got)
		}
	})
	// A retry reads past the first attempt's cursor, so a table that attempt
	// merged is merged again; skipping it would lose the changes in between.
	t.Run("merges a followed table again on a retry", func(t *testing.T) {
		kind := ordersKind(`{"id":1,"n":"a"}`)
		kind.changes = []func(connector.ChangeWriter) error{
			func(w connector.ChangeWriter) error { return w.UpsertJSON("orders", []byte(`{"id":2,"n":"b"}`)) },
			func(w connector.ChangeWriter) error {
				if err := w.UpsertJSON("orders", []byte(`{"id":2,"n":"b"}`)); err != nil {
					return err
				}
				return w.UpsertJSON("orders", []byte(`{"id":3,"n":"c"}`))
			},
		}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		retried := newSync("sync-2")
		f.store.failPrune = true
		if _, err := f.syncer.Run(context.Background(), retried); err == nil {
			t.Fatal("the first attempt succeeded, want it to fail after writing orders")
		}
		if _, err := f.syncer.Run(context.Background(), retried); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(kind.cursors, []string{`"c0"`, `"c0"`}) {
			t.Fatalf("cursors = %v, want the uncommitted cursor read twice", kind.cursors)
		}
		if got := f.snapshotRows(t, "orders"); !slices.Equal(got, []string{`{"id":1,"n":"a"}`, `{"id":2,"n":"b"}`, `{"id":3,"n":"c"}`}) {
			t.Fatalf("rows = %v", got)
		}
		if b := f.store.batches["orders"]; len(b) != 3 || b[2].Inserts != 1 || b[2].Updates != 0 || b[2].Seq != 3 {
			t.Fatalf("batches = %+v", b)
		}
	})
	// A table without a key can't take changes by key; it is read whole even from a kind that follows changes.
	t.Run("reads a keyless table in full every sync", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		kind.discovery.Tables[0].PrimaryKey = nil
		f := newChangeFixture(t, kind, "pro")
		for _, id := range []string{"sync-1", "sync-2"} {
			if _, err := f.syncer.Run(context.Background(), newSync(id)); err != nil {
				t.Fatal(err)
			}
		}
		if kind.starts != 0 || len(kind.cursors) != 0 || len(kind.synced) != 2 {
			t.Fatalf("starts = %d, cursors = %v, synced = %v", kind.starts, kind.cursors, kind.synced)
		}
	})
	// A kind that follows keyless tables only Resets them; a row it writes
	// anyway can't merge by key, so the table is read in full.
	t.Run("reads a keyless table in full when a keyless follower writes it a row", func(t *testing.T) {
		kind := ordersKind(`{"n":"a"}`)
		kind.discovery.Tables[0].PrimaryKey = nil
		kind.changes = []func(connector.ChangeWriter) error{func(w connector.ChangeWriter) error {
			return w.UpsertJSON("orders", []byte(`{"n":"b"}`))
		}}
		f := newChangeFixture(t, keylessKind{kind}, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		if kind.starts != 1 {
			t.Fatalf("starts = %d, want the keyless table followed", kind.starts)
		}
		kind.rows["orders"] = []string{`{"n":"c"}`}
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil || res.Mode != model.ConnectorSyncChanges || len(kind.synced) != 2 || !slices.Equal(f.snapshotRows(t, "orders"), []string{`{"n":"c"}`}) {
			t.Fatalf("Run = (%+v, %v), synced = %v", res, err, kind.synced)
		}
	})
	// A merge over the limit fails its table alone: the table keeps its
	// snapshot, the rest merge, and the cursor moves on, so the table owes
	// a full read, which the next sync makes.
	t.Run("fails a table whose changes go over the limit alone", func(t *testing.T) {
		kind := twoTablesKind()
		kind.changes = []func(connector.ChangeWriter) error{func(w connector.ChangeWriter) error {
			for _, row := range []string{`{"id":2}`, `{"id":3}`} {
				if err := w.UpsertJSON("orders", []byte(row)); err != nil {
					return err
				}
			}
			return w.UpsertJSON("items", []byte(`{"id":2}`))
		}}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		orders := f.store.tables["orders"].S3Key
		f.syncer.MaxRows, kind.synced = 2, nil
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if fl := failure(t, err); fl.Permanent || !fl.TablesFailed ||
			fl.Message != "table orders has more than 2 rows, the most one table may hold; the other tables synced" {
			t.Fatalf("failure = %+v", fl)
		}
		if res.Mode != model.ConnectorSyncChanges || f.store.tables["orders"].S3Key != orders || f.store.tables["orders"].ReconciledAt != nil ||
			!slices.Equal(f.snapshotRows(t, "items"), []string{`{"id":1}`, `{"id":2}`}) || string(f.store.connectors["conn-1"].ChangeCursor) != `"c1"` {
			t.Fatalf("mode = %s, tables = %v, cursor = %s", res.Mode, f.store.tables, f.store.connectors["conn-1"].ChangeCursor)
		}
		f.syncer.MaxRows, kind.rows["orders"] = 100, []string{`{"id":1}`, `{"id":2}`, `{"id":3}`}
		res, err = f.syncer.Run(context.Background(), newSync("sync-3"))
		if err != nil || res.Mode != model.ConnectorSyncChanges || !slices.Equal(kind.synced, []string{"orders"}) ||
			len(f.snapshotRows(t, "orders")) != 3 || f.store.tables["orders"].ReconciledAt == nil {
			t.Fatalf("Run = (%+v, %v), synced = %v", res, err, kind.synced)
		}
	})
	// Each full read of a table over a limit stops at the limit again, so
	// once one has, the table is read in full no more than once a
	// reconcile interval: changes that take it over the limit meanwhile owe
	// nothing, and its snapshot stays as it is.
	t.Run("reads a table over a limit in full once a reconcile interval", func(t *testing.T) {
		upsert := func(ids ...int) func(connector.ChangeWriter) error {
			return func(w connector.ChangeWriter) error {
				for _, id := range ids {
					if err := w.UpsertJSON("orders", []byte(fmt.Sprintf(`{"id":%d}`, id))); err != nil {
						return err
					}
				}
				return nil
			}
		}
		kind := twoTablesKind()
		kind.changes = []func(connector.ChangeWriter) error{upsert(2, 3), upsert(), upsert(4, 5), upsert()}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		orders := f.store.tables["orders"].S3Key
		f.syncer.MaxRows, kind.synced = 2, nil
		// Its changes take it over: it owes a reconcile, which says whether it still is.
		if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); !failure(t, err).TablesFailed ||
			f.store.tables["orders"].ReconciledAt != nil || !slices.Equal(f.store.reconciles, []string{"orders"}) {
			t.Fatalf("sync-2: err = %v, orders = %+v, owed = %v", err, f.store.tables["orders"], f.store.reconciles)
		}
		// The reconcile stops at the limit and records that read.
		kind.rows["orders"] = []string{`{"id":1}`, `{"id":2}`, `{"id":3}`}
		res, err := f.syncer.Run(context.Background(), newSync("sync-3"))
		if fl := failure(t, err); !fl.TablesFailed || res.Mode != model.ConnectorSyncChanges || !slices.Equal(kind.synced, []string{"orders"}) {
			t.Fatalf("sync-3: failure = %+v, mode = %s, synced = %v", fl, res.Mode, kind.synced)
		}
		stopped := f.store.tables["orders"]
		if !overLimit(stopped) || stopped.S3Key != orders || !slices.Equal(f.store.stopped, []string{"orders"}) {
			t.Fatalf("sync-3: orders = %+v, stopped = %v", stopped, f.store.stopped)
		}
		reconciled := *stopped.ReconciledAt
		// Changes that take it over again owe nothing, and nothing is read in full.
		kind.synced = nil
		res, err = f.syncer.Run(context.Background(), newSync("sync-4"))
		if fl := failure(t, err); !fl.TablesFailed || res.Mode != model.ConnectorSyncChanges || len(kind.synced) != 0 {
			t.Fatalf("sync-4: failure = %+v, mode = %s, synced = %v", fl, res.Mode, kind.synced)
		}
		if got := f.store.tables["orders"]; got.S3Key != orders || !got.ReconciledAt.Equal(reconciled) || len(f.store.reconciles) != 1 || len(f.store.stopped) != 1 ||
			!slices.Equal(f.snapshotRows(t, "items"), []string{`{"id":1}`}) {
			t.Fatalf("sync-4: orders = %+v, owed = %v, stopped = %v", got, f.store.reconciles, f.store.stopped)
		}
		// A reconcile interval later, it is read in full again, as items is.
		f.syncer.Now = func() time.Time { return time.Now().Add(25 * time.Hour) }
		res, err = f.syncer.Run(context.Background(), newSync("sync-5"))
		if fl := failure(t, err); !fl.TablesFailed || res.Mode != model.ConnectorSyncChanges || !slices.Contains(kind.synced, "orders") ||
			!slices.Equal(f.store.stopped, []string{"orders", "orders"}) {
			t.Fatalf("sync-5: failure = %+v, mode = %s, synced = %v, stopped = %v", fl, res.Mode, kind.synced, f.store.stopped)
		}
	})
	// With every table failed nothing is stored: the cursor stays where the
	// snapshots are, and the schedule pauses for the owner.
	t.Run("fails for good when every table's changes go over the limit", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		kind.changes = []func(connector.ChangeWriter) error{func(w connector.ChangeWriter) error {
			return w.UpsertJSON("orders", []byte(`{"id":2}`))
		}}
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		f.syncer.MaxRows = 1
		_, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if fl := failure(t, err); !fl.Permanent || fl.Message != "table orders has more than 1 rows, the most one table may hold" {
			t.Fatalf("failure = %+v", fl)
		}
		if string(f.store.connectors["conn-1"].ChangeCursor) != `"c0"` || f.store.tables["orders"].ReconciledAt != nil {
			t.Fatalf("cursor = %s, orders = %+v", f.store.connectors["conn-1"].ChangeCursor, f.store.tables["orders"])
		}
	})
	// A new table no change read follows needs no Start, so it is read in
	// full inside the change read, and failing it alone leaves the rest
	// following their changes on every later sync.
	t.Run("reads a new table it doesn't follow inside the change read, over a limit or not", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		kind.discovery.Tables = append(kind.discovery.Tables, connector.Table{Name: "visits"})
		kind.rows["visits"] = []string{`{"at":1}`, `{"at":2}`, `{"at":3}`}
		f.syncer.MaxRows = 2
		for _, id := range []string{"sync-2", "sync-3"} {
			kind.synced = nil
			res, err := f.syncer.Run(context.Background(), newSync(id))
			if fl := failure(t, err); !fl.TablesFailed {
				t.Fatalf("%s: failure = %+v", id, fl)
			}
			if res.Mode != model.ConnectorSyncChanges || !slices.Equal(kind.synced, []string{"visits"}) || kind.starts != 1 {
				t.Fatalf("%s: mode = %s, synced = %v, starts = %d", id, res.Mode, kind.synced, kind.starts)
			}
		}
	})
	// A new followed table over a limit has no row to say the cursor covers
	// it, so the cursor says it was tried: it is left out and the rest go on.
	t.Run("leaves out a new table it follows that goes over a limit", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		kind.start = json.RawMessage(`{"c":0}`)
		f := newChangeFixture(t, kind, "pro")
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		kind.discovery.Tables = append(kind.discovery.Tables, connector.Table{Name: "items", PrimaryKey: []string{"id"}})
		kind.rows["items"] = []string{`{"id":1}`, `{"id":2}`, `{"id":3}`}
		f.syncer.MaxRows = 2
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if fl := failure(t, err); fl.Permanent || !fl.TablesFailed ||
			fl.Message != "table items has more than 2 rows, the most one table may hold; the other tables synced" {
			t.Fatalf("failure = %+v", fl)
		}
		if res.Mode != model.ConnectorSyncFull || f.store.tables["items"] != nil || f.store.tables["orders"] == nil {
			t.Fatalf("mode = %s, tables = %v", res.Mode, f.store.tables)
		}
		kind.synced = nil
		res, err = f.syncer.Run(context.Background(), newSync("sync-3"))
		if fl := failure(t, err); !fl.TablesFailed || res.Mode != model.ConnectorSyncChanges || len(kind.synced) != 0 {
			t.Fatalf("sync-3: failure = %+v, mode = %s, synced = %v", fl, res.Mode, kind.synced)
		}
	})
	// A change read that follows nothing but a table left out holds nothing
	// on the source: a replication slot no one reads would fill its disk.
	t.Run("gives back what it held once the only table it follows is left out", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		kind.start = json.RawMessage(`{"c":0}`)
		kind.discovery.Tables = []connector.Table{{Name: "items", PrimaryKey: []string{"id"}}, {Name: "orders"}}
		kind.rows["items"] = []string{`{"id":1}`, `{"id":2}`, `{"id":3}`}
		f := newChangeFixture(t, kind, "pro")
		f.syncer.MaxRows = 2
		for i, released := range []int{0, 1, 1} {
			if _, err := f.syncer.Run(context.Background(), newSync(fmt.Sprintf("sync-%d", i+1))); !failure(t, err).TablesFailed || len(kind.released) != released {
				t.Fatalf("sync-%d: err = %v, released = %v", i+1, err, kind.released)
			}
		}
		if kind.starts != 1 || len(connector.FullReadTries(f.store.connectors["conn-1"].ChangeCursor)) != 1 {
			t.Fatalf("starts = %d, cursor = %s", kind.starts, f.store.connectors["conn-1"].ChangeCursor)
		}
		// Its next read, an interval later, holds it again.
		f.syncer.Now = func() time.Time { return time.Now().Add(25 * time.Hour) }
		kind.rows["items"] = kind.rows["items"][:1]
		if _, err := f.syncer.Run(context.Background(), newSync("sync-4")); err != nil || kind.starts != 2 || len(kind.released) != 1 ||
			string(f.store.connectors["conn-1"].ChangeCursor) != `{"c":0}` {
			t.Fatalf("err = %v, starts = %d, released = %v, cursor = %s", err, kind.starts, kind.released, f.store.connectors["conn-1"].ChangeCursor)
		}
	})
	// Only a table whose content moved makes the graphs that read it stale.
	t.Run("owes refreshes for the tables it changed", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		f := newChangeFixture(t, kind, "free")
		owed := &refreshes{}
		f.syncer.Refresh = owed
		for _, id := range []string{"sync-1", "sync-2"} {
			if _, err := f.syncer.Run(context.Background(), newSync(id)); err != nil {
				t.Fatal(err)
			}
		}
		if len(owed.tables) != 1 || !slices.Equal(owed.tables[0], []string{"orders"}) {
			t.Fatalf("owed = %v", owed.tables)
		}
		if !slices.Equal(owed.syncs, []string{"sync-1"}) {
			t.Fatalf("owed by %v, want the sync that changed them, whose cause the refresh takes", owed.syncs)
		}
	})
	// The retry keeps the table the first attempt wrote, so only that
	// attempt's batch says the graph is stale.
	t.Run("owes refreshes on a retry for the tables an earlier attempt changed", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		f := newChangeFixture(t, kind, "free")
		owed := &refreshes{fail: errors.New("database is down")}
		f.syncer.Refresh = owed
		if _, err := f.syncer.Run(context.Background(), f.sync); err == nil {
			t.Fatal("the first attempt succeeded without marking its refreshes")
		}
		owed.fail = nil
		f.sync.Attempts = 2
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		if len(owed.tables) != 1 || !slices.Equal(owed.tables[0], []string{"orders"}) {
			t.Fatalf("owed = %v", owed.tables)
		}
	})
}

// pushedKind is a changeKind whose rows Helix holds: it follows its tables
// by events whatever the plan allows, and reports backlog after each sync.
type pushedKind struct {
	changeKind
	backlog    connector.Backlog
	backlogErr error
	// asked are the cursors Backlog was asked about, and stored the cursor
	// the connector held at each ask, read through storedCursor.
	asked, stored []string
	storedCursor  func() json.RawMessage
}

func (k *pushedKind) Backlog(_ context.Context, _ connector.Source, cursor json.RawMessage) (connector.Backlog, error) {
	k.asked = append(k.asked, string(cursor))
	if k.storedCursor != nil {
		k.stored = append(k.stored, string(k.storedCursor()))
	}
	return k.backlog, k.backlogErr
}

// startSourceKind is a pushedKind whose full read takes the Source its
// Start returned, as an event source's does.
type startSourceKind struct{ *pushedKind }

func (k startSourceKind) Start(ctx context.Context, src connector.Source, tables []connector.Table) (connector.Start, error) {
	start, err := k.pushedKind.Start(ctx, src, tables)
	src.Secret = "started"
	start.Source = &src
	return start, err
}

func (k startSourceKind) Sync(ctx context.Context, src connector.Source, table connector.Table, w connector.RowWriter) (connector.Table, error) {
	if src.Secret != "started" {
		return connector.Table{}, errors.New("a full read takes the Source its Start returned")
	}
	return k.pushedKind.Sync(ctx, src, table, w)
}

// newPushedKind follows one table, events, whose first read holds rows; its
// change reads upsert a piece each, as many times as scripted.
func newPushedKind(changes int, rows ...string) *pushedKind {
	k := &pushedKind{changeKind: changeKind{capture: connector.CaptureEvents, fakeKind: fakeKind{
		discovery: connector.Discovery{Tables: []connector.Table{{Name: "events", PrimaryKey: []string{"id"}}}},
		rows:      map[string][]string{"events": rows},
	}}}
	for i := range changes {
		k.changes = append(k.changes, func(w connector.ChangeWriter) error {
			return w.UpsertJSON("events", []byte(fmt.Sprintf(`{"id":"p%d"}`, i)))
		})
	}
	return k
}

func TestSyncerPushed(t *testing.T) {
	// afterFirstSync is a pushed kind on plan code that has had its first,
	// full, sync and holds cursor "c0".
	afterFirstSync := func(t *testing.T, code string) (fixture, *pushedKind) {
		t.Helper()
		kind := newPushedKind(1, `{"id":"a"}`)
		f := newChangeFixture(t, kind, code)
		if res, err := f.syncer.Run(context.Background(), f.sync); err != nil || res.Mode != model.ConnectorSyncFull {
			t.Fatalf("first sync = (%+v, %v)", res, err)
		}
		return f, kind
	}
	// Free's only capture is full, and it reconciles never; rows that reach
	// Helix only through a change read must still be read on Free.
	t.Run("follows a pushed kind on Free", func(t *testing.T) {
		f, kind := afterFirstSync(t, "free")
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil || res.Mode != model.ConnectorSyncChanges || kind.starts != 1 || !slices.Equal(kind.cursors, []string{`"c0"`}) {
			t.Fatalf("Run = (%+v, %v), starts = %d, cursors = %v", res, err, kind.starts, kind.cursors)
		}
		if !slices.Equal(kind.allowed, []connector.Capture{connector.CaptureFull}) || !slices.Equal(f.snapshotRows(t, "events"), []string{`{"id":"a"}`, `{"id":"p0"}`}) {
			t.Fatalf("allowed = %v, rows = %v", kind.allowed, f.snapshotRows(t, "events"))
		}
	})
	// Nothing changes at a source behind Helix's back, so a full read would
	// only rewrite the table; the reconcile a plan schedules never runs.
	t.Run("never reconciles a pushed kind", func(t *testing.T) {
		f, kind := afterFirstSync(t, "max")
		kind.changes = append(kind.changes, kind.changes[0])
		old := time.Now().Add(-25 * time.Hour)
		f.store.tables["events"].ReconciledAt = &old
		if res, err := f.syncer.Run(context.Background(), newSync("sync-2")); err != nil || res.Mode != model.ConnectorSyncChanges {
			t.Fatalf("Run with a reconcile due = (%+v, %v)", res, err)
		}
	})
	// A pushed table a sync kept while its cursor moved on (failTable) is
	// owed a full read, which only a full sync can make: its full read takes
	// the Source Start returns, as an event source's does.
	// A pushed table is never reconciled, so the full read that says it
	// is over a limit is its last: later syncs merge its arrivals, which
	// fail it alone, rather than reading the whole connector in full.
	t.Run("reads a pushed table over a limit in full once", func(t *testing.T) {
		pieces := func(ids ...string) func(connector.ChangeWriter) error {
			return func(w connector.ChangeWriter) error {
				for _, id := range ids {
					if err := w.UpsertJSON("events", []byte(fmt.Sprintf(`{"id":%q}`, id))); err != nil {
						return err
					}
				}
				return nil
			}
		}
		kind := newPushedKind(0, `{"id":"a"}`)
		kind.discovery.Tables = append(kind.discovery.Tables, connector.Table{Name: "users", PrimaryKey: []string{"id"}})
		kind.rows["users"] = []string{`{"id":"u"}`}
		kind.changes = []func(connector.ChangeWriter) error{pieces("b", "c"), pieces("d", "e")}
		f := newChangeFixture(t, kind, "max")
		if res, err := f.syncer.Run(context.Background(), f.sync); err != nil || res.Mode != model.ConnectorSyncFull {
			t.Fatalf("first sync = (%+v, %v)", res, err)
		}
		f.syncer.MaxRows = 2
		// Arrivals take it over: it owes a full read, which says whether it still is.
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if fl := failure(t, err); !fl.TablesFailed || res.Mode != model.ConnectorSyncChanges || res.Pushed == nil ||
			f.store.tables["events"].ReconciledAt != nil {
			t.Fatalf("sync-2: failure = %+v, res = %+v, events = %+v", fl, res, f.store.tables["events"])
		}
		kind.rows["events"] = []string{`{"id":"a"}`, `{"id":"b"}`, `{"id":"c"}`}
		res, err = f.syncer.Run(context.Background(), newSync("sync-3"))
		if fl := failure(t, err); !fl.TablesFailed || res.Mode != model.ConnectorSyncFull || kind.starts != 2 || !overLimit(f.store.tables["events"]) {
			t.Fatalf("sync-3: failure = %+v, mode = %s, starts = %d, events = %+v", fl, res.Mode, kind.starts, f.store.tables["events"])
		}
		// More arrivals fail it alone again, read as changes.
		res, err = f.syncer.Run(context.Background(), newSync("sync-4"))
		if fl := failure(t, err); !fl.TablesFailed || res.Mode != model.ConnectorSyncChanges || kind.starts != 2 ||
			!slices.Equal(f.store.reconciles, []string{"events"}) || !slices.Equal(f.store.stopped, []string{"events"}) {
			t.Fatalf("sync-4: failure = %+v, mode = %s, starts = %d, owed = %v, stopped = %v", fl, res.Mode, kind.starts, f.store.reconciles, f.store.stopped)
		}
		// With nothing arriving, nothing fails and nothing is read in full.
		if res, err := f.syncer.Run(context.Background(), newSync("sync-5")); err != nil || res.Mode != model.ConnectorSyncChanges || kind.starts != 2 {
			t.Fatalf("sync-5 = (%+v, %v), starts = %d", res, err, kind.starts)
		}
	})
	// The arrivals a pushed table over a limit dropped are past the cursor,
	// and no reconcile reads them back: the first merge that fits again,
	// once the limit rises, owes the full read that does.
	t.Run("reads a pushed table back in full once a merge fits again", func(t *testing.T) {
		pieces := func(ids ...string) func(connector.ChangeWriter) error {
			return func(w connector.ChangeWriter) error {
				for _, id := range ids {
					if err := w.UpsertJSON("events", []byte(fmt.Sprintf(`{"id":%q}`, id))); err != nil {
						return err
					}
				}
				return nil
			}
		}
		kind := newPushedKind(0, `{"id":"a"}`)
		kind.discovery.Tables = append(kind.discovery.Tables, connector.Table{Name: "users", PrimaryKey: []string{"id"}})
		kind.rows["users"] = []string{`{"id":"u"}`}
		kind.changes = []func(connector.ChangeWriter) error{pieces("b", "c"), pieces("d", "e"), pieces("f")}
		f := newChangeFixture(t, kind, "max")
		if res, err := f.syncer.Run(context.Background(), f.sync); err != nil || res.Mode != model.ConnectorSyncFull {
			t.Fatalf("first sync = (%+v, %v)", res, err)
		}
		f.syncer.MaxRows = 2
		if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); !failure(t, err).TablesFailed {
			t.Fatalf("sync-2: err = %v", err)
		}
		kind.rows["events"] = []string{`{"id":"a"}`, `{"id":"b"}`, `{"id":"c"}`}
		if _, err := f.syncer.Run(context.Background(), newSync("sync-3")); !failure(t, err).TablesFailed || !overLimit(f.store.tables["events"]) {
			t.Fatalf("sync-3: err = %v, events = %+v", err, f.store.tables["events"])
		}
		// d and e go over the limit: dropped, owing nothing.
		if _, err := f.syncer.Run(context.Background(), newSync("sync-4")); !failure(t, err).TablesFailed ||
			!slices.Equal(f.store.reconciles, []string{"events"}) || !slices.Equal(f.snapshotRows(t, "events"), []string{`{"id":"a"}`}) {
			t.Fatalf("sync-4: err = %v, owed = %v, rows = %v", err, f.store.reconciles, f.snapshotRows(t, "events"))
		}
		// The limit rises: f merges onto the snapshot that lacks d and e,
		// and owes the full read that brings them back.
		f.syncer.MaxRows = 100
		kind.rows["events"] = []string{`{"id":"a"}`, `{"id":"b"}`, `{"id":"c"}`, `{"id":"d"}`, `{"id":"e"}`, `{"id":"f"}`}
		res, err := f.syncer.Run(context.Background(), newSync("sync-5"))
		if err != nil || res.Mode != model.ConnectorSyncChanges || kind.starts != 2 || f.store.tables["events"].ReconciledAt != nil ||
			!slices.Equal(f.store.reconciles, []string{"events", "events"}) ||
			!slices.Equal(f.snapshotRows(t, "events"), []string{`{"id":"a"}`, `{"id":"f"}`}) {
			t.Fatalf("sync-5 = (%+v, %v), starts = %d, events = %+v, owed = %v, rows = %v", res, err, kind.starts,
				f.store.tables["events"], f.store.reconciles, f.snapshotRows(t, "events"))
		}
		res, err = f.syncer.Run(context.Background(), newSync("sync-6"))
		if err != nil || res.Mode != model.ConnectorSyncFull || kind.starts != 3 || overLimit(f.store.tables["events"]) ||
			f.store.tables["events"].ReconciledAt == nil || !slices.Equal(f.snapshotRows(t, "events"), kind.rows["events"]) {
			t.Fatalf("sync-6 = (%+v, %v), starts = %d, events = %+v, rows = %v", res, err, kind.starts,
				f.store.tables["events"], f.snapshotRows(t, "events"))
		}
	})
	t.Run("reads a pushed table owed a reconcile in full, from Start's Source", func(t *testing.T) {
		kind := startSourceKind{newPushedKind(1, `{"id":"a"}`)}
		f := newChangeFixture(t, kind, "max")
		if res, err := f.syncer.Run(context.Background(), f.sync); err != nil || res.Mode != model.ConnectorSyncFull {
			t.Fatalf("first sync = (%+v, %v)", res, err)
		}
		f.store.tables["events"].ReconciledAt = nil
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil || res.Mode != model.ConnectorSyncFull || kind.starts != 2 || f.store.tables["events"].ReconciledAt == nil {
			t.Fatalf("Run = (%+v, %v), starts = %d", res, err, kind.starts)
		}
	})
	// The reads that need the whole table still happen: a full sync asked
	// for, a lost cursor, a table never synced, or one stored before digests.
	t.Run("reads a pushed kind in full when asked to", func(t *testing.T) {
		f, kind := afterFirstSync(t, "pro")
		full := newSync("sync-2")
		full.Mode = model.ConnectorSyncFull
		if res, err := f.syncer.Run(context.Background(), full); err != nil || res.Mode != model.ConnectorSyncFull || kind.starts != 2 {
			t.Fatalf("Run = (%+v, %v), starts = %d", res, err, kind.starts)
		}
	})
	t.Run("reads a pushed kind in full without a cursor", func(t *testing.T) {
		f, kind := afterFirstSync(t, "pro")
		f.store.connectors["conn-1"].ChangeCursor = nil
		if res, err := f.syncer.Run(context.Background(), newSync("sync-2")); err != nil || res.Mode != model.ConnectorSyncFull || kind.starts != 2 {
			t.Fatalf("Run = (%+v, %v), starts = %d", res, err, kind.starts)
		}
	})
	t.Run("reads a pushed kind in full when a table is new", func(t *testing.T) {
		f, kind := afterFirstSync(t, "pro")
		kind.discovery.Tables = append(kind.discovery.Tables, connector.Table{Name: "more", PrimaryKey: []string{"id"}})
		if res, err := f.syncer.Run(context.Background(), newSync("sync-2")); err != nil || res.Mode != model.ConnectorSyncFull || kind.starts != 2 {
			t.Fatalf("Run = (%+v, %v), starts = %d", res, err, kind.starts)
		}
	})
	t.Run("reads a pushed kind in full when its table has no digest", func(t *testing.T) {
		f, kind := afterFirstSync(t, "pro")
		f.store.tables["events"].ContentDigest = nil
		if res, err := f.syncer.Run(context.Background(), newSync("sync-2")); err != nil || res.Mode != model.ConnectorSyncFull || kind.starts != 2 {
			t.Fatalf("Run = (%+v, %v), starts = %d", res, err, kind.starts)
		}
	})
	// The worker schedules the next sync by what waits beyond the cursor this
	// one stored; asked before it is stored, the batches just merged would
	// count as waiting.
	t.Run("reports the backlog beyond the stored cursor", func(t *testing.T) {
		kind := newPushedKind(1, `{"id":"a"}`)
		kind.backlog = connector.BacklogMore
		f := newChangeFixture(t, kind, "pro")
		kind.storedCursor = func() json.RawMessage { return f.store.connectors["conn-1"].ChangeCursor }
		res, err := f.syncer.Run(context.Background(), f.sync)
		if err != nil || res.Pushed == nil || *res.Pushed != (PushedResult{Backlog: connector.BacklogMore, Rows: 1}) {
			t.Fatalf("first sync = (%+v, %v)", res, err)
		}
		kind.backlog = connector.BacklogNone
		res, err = f.syncer.Run(context.Background(), newSync("sync-2"))
		if err != nil || res.Pushed == nil || *res.Pushed != (PushedResult{Backlog: connector.BacklogNone, Rows: 2}) {
			t.Fatalf("second sync = (%+v, %v)", res, err)
		}
		if want := []string{`"c0"`, `"c1"`}; !slices.Equal(kind.asked, want) || !slices.Equal(kind.stored, want) {
			t.Fatalf("asked = %v, stored when asked = %v", kind.asked, kind.stored)
		}
	})
	t.Run("reports no backlog for a kind Helix does not hold", func(t *testing.T) {
		f := newChangeFixture(t, ordersKind(`{"id":1}`), "pro")
		for _, id := range []string{"sync-1", "sync-2"} {
			if res, err := f.syncer.Run(context.Background(), newSync(id)); err != nil || res.Pushed != nil {
				t.Fatalf("Run = (%+v, %v)", res, err)
			}
		}
	})
	// A failed backlog read is retried, but what the sync merged is in: the
	// cursor is stored and the refreshes owed, so a retry merges nothing twice
	// and no graph misses a refresh if the retries run out.
	t.Run("retries a failed backlog read once the sync is stored", func(t *testing.T) {
		kind := newPushedKind(0, `{"id":"a"}`)
		kind.backlogErr = errors.New("connection reset")
		f := newChangeFixture(t, kind, "pro")
		owed := &refreshes{}
		f.syncer.Refresh = owed
		res, err := f.syncer.Run(context.Background(), f.sync)
		if fl := failure(t, err); fl.Permanent || res.Pushed != nil {
			t.Fatalf("failure = %+v, pushed = %+v", fl, res.Pushed)
		}
		if string(f.store.connectors["conn-1"].ChangeCursor) != `"c0"` || len(owed.tables) != 1 {
			t.Fatalf("cursor = %s, owed = %v", f.store.connectors["conn-1"].ChangeCursor, owed.tables)
		}
	})
	// A sync that fails before it publishes its table counts no rows, though
	// its merge read them all: the worker spaces the source's next sync by
	// the rows its table held, so a merge that keeps failing runs no more
	// often than one that succeeds.
	t.Run("reports the rows its table held when it fails before publishing", func(t *testing.T) {
		f, _ := afterFirstSync(t, "pro")
		delete(f.snapshots.objects, f.store.tables["events"].S3Key)
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		if fl := failure(t, err); fl.Permanent || res.Rows != 0 || res.StoredRows != 1 {
			t.Fatalf("failure = %+v, rows = %d, stored rows = %d", fl, res.Rows, res.StoredRows)
		}
	})
	// A refresh applies only what changed, so a pushed source's table, however
	// large, is refreshed on its plan's spacing like any other kind's.
	t.Run("spaces every kind's refreshes by the plan alone", func(t *testing.T) {
		pushed := newChangeFixture(t, newPushedKind(0, `{"id":"a"}`, `{"id":"b"}`, `{"id":"c"}`, `{"id":"d"}`), "pro")
		other := newChangeFixture(t, ordersKind(`{"id":1}`, `{"id":2}`, `{"id":3}`, `{"id":4}`), "pro")
		for _, f := range []fixture{pushed, other} {
			f.syncer.Refresh = &refreshes{}
			if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
				t.Fatal(err)
			}
			if got := f.syncer.Refresh.(*refreshes).every; !slices.Equal(got, []time.Duration{time.Hour}) {
				t.Fatalf("spacing = %v", got)
			}
		}
	})
}

func TestSyncerDenseTables(t *testing.T) {
	var (
		id = connector.Column{Name: "id", Type: "string"}
		x  = connector.Column{Name: "x", Type: "number"}
	)
	// eventsKind follows one Dense table, events, whose first read holds
	// piece a with the typed columns id and x.
	eventsKind := func(changes ...func(connector.ChangeWriter) error) *changeKind {
		table := connector.Table{Name: "events", PrimaryKey: []string{"id"}, Dense: true}
		written := table
		written.Columns = []connector.Column{id, x}
		return &changeKind{capture: connector.CaptureEvents, changes: changes, fakeKind: fakeKind{
			discovery: connector.Discovery{Tables: []connector.Table{table}},
			rows:      map[string][]string{"events": {`{"id":"a","x":1}`}},
			written:   map[string]connector.Table{"events": written},
		}}
	}
	// declare is a change read that declares columns, then upserts rows.
	declare := func(columns []connector.Column, rows ...string) func(connector.ChangeWriter) error {
		return func(w connector.ChangeWriter) error {
			w.(connector.ColumnWriter).Columns("events", columns)
			for _, r := range rows {
				if err := w.UpsertJSON("events", []byte(r)); err != nil {
					return err
				}
			}
			return nil
		}
	}
	syncs := func(t *testing.T, f fixture, ids ...string) {
		t.Helper()
		for _, id := range ids {
			if _, err := f.syncer.Run(context.Background(), newSync(id)); err != nil {
				t.Fatalf("%s: %v", id, err)
			}
		}
	}
	// The engine catalogs a table from its first rows, which are its oldest:
	// a field first sent after them must reach them as null, and generation
	// reads its type from the stored columns.
	t.Run("pads old rows with a field added between change reads", func(t *testing.T) {
		y, z := connector.Column{Name: "y", Type: "string"}, connector.Column{Name: "z", Type: "boolean"}
		kind := eventsKind(
			declare([]connector.Column{id, x, y}, `{"id":"b","x":2,"y":"s"}`),
			declare([]connector.Column{id, x, y, z}, `{"id":"c","x":3,"y":null,"z":true}`),
		)
		f := newChangeFixture(t, kind, "pro")
		syncs(t, f, "sync-1", "sync-2")
		if got := f.snapshotRows(t, "events"); !slices.Equal(got, []string{`{"id":"a","x":1,"y":null}`, `{"id":"b","x":2,"y":"s"}`}) {
			t.Fatalf("rows after one change read = %v", got)
		}
		syncs(t, f, "sync-3")
		want := []string{`{"id":"a","x":1,"y":null,"z":null}`, `{"id":"b","x":2,"y":"s","z":null}`, `{"id":"c","x":3,"y":null,"z":true}`}
		if got := f.snapshotRows(t, "events"); !slices.Equal(got, want) {
			t.Fatalf("rows after two change reads = %v", got)
		}
		events := f.store.tables["events"]
		if string(events.Columns) != `[{"name":"id","type":"string"},{"name":"x","type":"number"},{"name":"y","type":"string"},{"name":"z","type":"boolean"}]` {
			t.Fatalf("columns = %s", events.Columns)
		}
		// Padding is not a change: the batch holds the one new piece.
		if b := f.store.batches["events"]; len(b) != 3 || b[2].Inserts != 1 || b[2].Updates != 0 || b[2].Deletes != 0 {
			t.Fatalf("batches = %+v", b)
		}
	})
	// A field sent only as null has no type yet; once a value locks it, the
	// stored column must say so, or generation maps it as untyped.
	t.Run("gives a column stored as null its locked type", func(t *testing.T) {
		kind := eventsKind(
			declare([]connector.Column{id, x, {Name: "y", Type: "null"}}, `{"id":"b","x":2,"y":null}`),
			declare([]connector.Column{id, x, {Name: "y", Type: "string"}}, `{"id":"c","x":3,"y":"s"}`),
		)
		f := newChangeFixture(t, kind, "pro")
		syncs(t, f, "sync-1", "sync-2")
		if got := string(f.store.tables["events"].Columns); !strings.Contains(got, `{"name":"y","type":"null"}`) {
			t.Fatalf("columns after the null = %s", got)
		}
		syncs(t, f, "sync-3")
		if got := string(f.store.tables["events"].Columns); got != `[{"name":"id","type":"string"},{"name":"x","type":"number"},{"name":"y","type":"string"}]` {
			t.Fatalf("columns after the value = %s", got)
		}
	})
	// Declared columns are a Dense table's contract; a table without it keeps
	// its rows as the source sent them and its columns as merged before.
	t.Run("leaves a table that is not Dense as merged before", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		kind.changes = []func(connector.ChangeWriter) error{func(w connector.ChangeWriter) error {
			w.(connector.ColumnWriter).Columns("orders", []connector.Column{{Name: "id", Type: "integer"}, {Name: "n", Type: "text"}, {Name: "m"}})
			return w.Upsert("orders", map[string]any{"id": 2, "n": "b"})
		}}
		f := newChangeFixture(t, kind, "pro")
		syncs(t, f, "sync-1", "sync-2")
		if got := f.snapshotRows(t, "orders"); !slices.Equal(got, []string{`{"id":1}`, `{"id":2,"n":"b"}`}) {
			t.Fatalf("rows = %v", got)
		}
		if got := string(f.store.tables["orders"].Columns); got != `[{"name":"id"},{"name":"n"}]` {
			t.Fatalf("columns = %s", got)
		}
	})
	// A read that declares nothing must not wipe the stored columns.
	t.Run("keeps a Dense table's columns when its read declares none", func(t *testing.T) {
		kind := eventsKind(func(w connector.ChangeWriter) error { return w.UpsertJSON("events", []byte(`{"id":"b","x":2}`)) })
		f := newChangeFixture(t, kind, "pro")
		syncs(t, f, "sync-1", "sync-2")
		if got := string(f.store.tables["events"].Columns); got != `[{"name":"id","type":"string"},{"name":"x","type":"number"}]` {
			t.Fatalf("columns = %s", got)
		}
		if got := f.snapshotRows(t, "events"); !slices.Equal(got, []string{`{"id":"a","x":1}`, `{"id":"b","x":2}`}) {
			t.Fatalf("rows = %v", got)
		}
	})
}

// eventLog is an event source's batches as the provider holds them, beside
// the syncer's store: the cursor and the snapshot key it reports are the
// store's, as one consistent read of connectors and connector_tables gives.
type eventLog struct {
	store   *memoryStore
	objects *memorySnapshots
	schema  events.Schema
	batches []events.Batch
}

func (l *eventLog) EventTable(_ context.Context, connectorID string) (events.Schema, int64, string, error) {
	var cursor struct{ Seq int64 }
	if c := l.store.connectors[connectorID].ChangeCursor; c != nil {
		if err := json.Unmarshal(c, &cursor); err != nil {
			return events.Schema{}, 0, "", err
		}
	}
	key := ""
	if t := l.store.tables["events"]; t != nil {
		key = t.S3Key
	}
	return l.schema, cursor.Seq, key, nil
}

func (l *eventLog) waiting(after int64, limit int) []events.Batch {
	var out []events.Batch
	for _, b := range l.batches {
		if b.Seq > after && len(out) < limit {
			out = append(out, b)
		}
	}
	return out
}

func (l *eventLog) EventBatchesAfter(_ context.Context, _ string, after int64, budget events.ReadBudget) (events.Schema, []events.Batch, error) {
	return l.schema, budget.Cut(l.schema, l.waiting(after, budget.Batches)), nil
}

func (l *eventLog) EventBacklog(_ context.Context, _ string, after int64, budget events.ReadBudget) (connector.Backlog, error) {
	return budget.Backlog(l.schema, l.waiting(after, budget.Batches+1)), nil
}

// send stores pieces, each "<id> <data>", as the next batch, received at
// 12:00:0<seq>, its fields merged into the schema as a send does.
func (l *eventLog) send(t *testing.T, pieces ...string) {
	t.Helper()
	var in []events.Piece
	for _, p := range pieces {
		id, data, _ := strings.Cut(p, " ")
		in = append(in, events.Piece{ID: id, Data: []byte(data)})
	}
	send, err := events.Validate(in, events.Limits{MaxPieces: 500, MaxBytes: 1 << 20, MaxPieceBytes: 256 << 10})
	if err != nil {
		t.Fatal(err)
	}
	merged, err := l.schema.Merge(send, 200)
	if err != nil {
		t.Fatal(err)
	}
	seq := int64(len(l.batches) + 1)
	obj, err := events.EncodeLines(send, time.Date(2026, 10, 24, 12, 0, int(seq), 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("ws/ws-1/events/conn-1/batch-%d.jsonl.gz", seq)
	l.objects.objects[key] = obj.Body
	l.batches = append(l.batches, events.Batch{ID: fmt.Sprintf("batch-%d", seq), Seq: seq, Key: key, Pieces: send.Pieces(), Bytes: send.Bytes()})
	l.schema = merged.Schema
}

func TestSyncerEventSource(t *testing.T) {
	ctx := context.Background()
	wide := events.ReadBudget{Batches: 1000, Pieces: 50000, Bytes: 128 << 20}
	// source is an event source on Free, whose only capture is full, synced
	// by the real events kind.
	source := func(t *testing.T, budget events.ReadBudget) (fixture, *eventLog) {
		t.Helper()
		f := newFixture(t, "http://unused", "events", `{"description":"orders"}`, plan{code: "free"})
		log := &eventLog{store: f.store, objects: f.snapshots}
		f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{},
			connector.EventsOptions{Batches: log, Objects: f.snapshots, Budget: budget})
		return f, log
	}
	run := func(t *testing.T, f fixture, sync *model.ConnectorSync) Result {
		t.Helper()
		res, err := f.syncer.Run(ctx, sync)
		if err != nil {
			t.Fatalf("%s: %v", sync.ID, err)
		}
		return res
	}
	// The first sync replays the batches into the table; the next merges a
	// later piece by id, pads the row it did not touch with the field the
	// piece added, and stores each column's type for generation. The table
	// a full read then builds is the same, row for row.
	t.Run("merges pieces by id and pads earlier rows with later fields", func(t *testing.T) {
		f, log := source(t, wide)
		log.send(t, `a {"x":1}`, `b {"x":2}`)
		res := run(t, f, newSync("sync-1"))
		if res.Mode != model.ConnectorSyncFull || res.Pushed == nil || *res.Pushed != (PushedResult{Backlog: connector.BacklogNone, Rows: 2}) {
			t.Fatalf("first sync = %+v", res)
		}
		log.send(t, `a {"x":3,"note":"late"}`)
		res = run(t, f, newSync("sync-2"))
		if res.Mode != model.ConnectorSyncChanges || *res.Pushed != (PushedResult{Backlog: connector.BacklogNone, Rows: 2}) ||
			string(f.store.connectors["conn-1"].ChangeCursor) != `{"seq":2}` {
			t.Fatalf("second sync = %+v, cursor %s", res, f.store.connectors["conn-1"].ChangeCursor)
		}
		want := []string{
			`{"id":"a","received_at":"2026-10-24T12:00:02.000000Z","occurred_at":null,"note":"late","x":3}`,
			`{"id":"b","received_at":"2026-10-24T12:00:01.000000Z","occurred_at":null,"x":2,"note":null}`,
		}
		if got := f.snapshotRows(t, "events"); !slices.Equal(got, want) {
			t.Fatalf("rows = %q", got)
		}
		columns := `[{"name":"id","type":"string"},{"name":"received_at","type":"string"},{"name":"occurred_at","type":"string","nullable":true},` +
			`{"name":"note","type":"string","nullable":true},{"name":"x","type":"number","nullable":true}]`
		if got := string(f.store.tables["events"].Columns); got != columns {
			t.Fatalf("columns = %s", got)
		}
		if b := f.store.batches["events"]; len(b) != 2 || b[1].Inserts != 0 || b[1].Updates != 1 || b[1].Deletes != 0 {
			t.Fatalf("batches = %+v", b)
		}
		full := newSync("sync-3")
		full.Mode = model.ConnectorSyncFull
		if res := run(t, f, full); res.Mode != model.ConnectorSyncFull || len(res.Changed) != 0 {
			t.Fatalf("full sync = %+v", res)
		}
		if got := f.snapshotRows(t, "events"); !slices.Equal(got, want) {
			t.Fatalf("rows after a full read = %q", got)
		}
	})
	// A backlog longer than one read is merged over several syncs, each
	// saying whether more waits, and no piece is lost on the way.
	t.Run("takes a backlog over several syncs", func(t *testing.T) {
		f, log := source(t, events.ReadBudget{Batches: 1, Pieces: wide.Pieces, Bytes: wide.Bytes})
		log.send(t, `a {"x":1}`)
		log.send(t, `b {"x":2}`)
		log.send(t, `c {"x":3}`)
		for i, want := range []connector.Backlog{connector.BacklogMore, connector.BacklogSome, connector.BacklogNone} {
			if res := run(t, f, newSync(fmt.Sprintf("sync-%d", i+1))); res.Pushed == nil || res.Pushed.Backlog != want {
				t.Fatalf("sync %d = %+v, want backlog %v", i+1, res, want)
			}
		}
		want := []string{
			`{"id":"a","received_at":"2026-10-24T12:00:01.000000Z","occurred_at":null,"x":1}`,
			`{"id":"b","received_at":"2026-10-24T12:00:02.000000Z","occurred_at":null,"x":2}`,
			`{"id":"c","received_at":"2026-10-24T12:00:03.000000Z","occurred_at":null,"x":3}`,
		}
		if got := f.snapshotRows(t, "events"); !slices.Equal(got, want) || string(f.store.connectors["conn-1"].ChangeCursor) != `{"seq":3}` {
			t.Fatalf("rows = %q, cursor %s", got, f.store.connectors["conn-1"].ChangeCursor)
		}
	})
}

// TestSyncerEventSourceDocuments runs an API source with a text field
// through the syncer and the real events kind, keeping its newest 2 pieces:
// they become Markdown documents of its Pieces set, each sync keeps the set
// to its window in the publish that adds past it, an identical resend moves
// in place, a spent allowance pauses the set and the next sync with room
// catches up in full, and clearing the text field empties the set.
func TestSyncerEventSourceDocuments(t *testing.T) {
	f := newFixture(t, "http://unused", "events", `{"description":"Replies","text_field":"reply"}`, plan{code: "free"})
	log := &eventLog{store: f.store, objects: f.snapshots}
	f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{
		Batches: log, Objects: f.snapshots, Budget: events.ReadBudget{Batches: 1000, Pieces: 50000, Bytes: 128 << 20}, Extracted: 2})
	f.syncer.Allowances = func(time.Time) map[string]model.FoundrySetAllowance {
		return map[string]model.FoundrySetAllowance{"events": {SetMicros: 5e6, WorkspaceMicros: 20e6}}
	}
	body := func(id, reply string) string { return fmt.Sprintf("# %s\n\n- Piece: %s\n\n%s", reply, id, reply) }
	at := func(seq int) time.Time { return time.Date(2026, 10, 24, 12, 0, seq, 0, time.UTC) }
	syncAs := func(id string, mode model.ConnectorSyncMode) {
		t.Helper()
		if res := f.run(t, id); res.Mode != mode {
			t.Fatalf("%s: mode = %s, want %s", id, res.Mode, mode)
		}
		f.within(t, 2)
	}

	// The first sync reads in full: each piece is a document at its
	// arrival, named by its text, versioned by its body's SHA-256, and fanned
	// out as work no person started.
	log.send(t, `a {"reply":"first"}`, `b {"reply":"second"}`)
	syncAs("sync-1", model.ConnectorSyncFull)
	set := f.store.setOf("pieces")
	if set == nil || set.Name != "Pieces" || set.Description != "Replies" || set.Owner.ConnectorID != "conn-1" {
		t.Fatalf("set = %+v", set)
	}
	if got := f.held(t, "pieces"); !maps.Equal(got, map[string]string{"a": body("a", "first"), "b": body("b", "second")}) {
		t.Fatalf("documents = %q", got)
	}
	for _, d := range f.store.live(set.ID) {
		sum := sha256.Sum256(f.documents.objects[d.S3Key])
		if d.Source.Version != hex.EncodeToString(sum[:]) || !d.Source.At.Equal(at(1)) || d.MediaType != "text/markdown" ||
			d.Name != map[string]string{"a": "first", "b": "second"}[d.Source.ExternalID] {
			t.Fatalf("document = %+v, source %+v", d, d.Source)
		}
	}
	if p := f.store.publishes[0]; !p.Fan.SystemOnly {
		t.Fatalf("publish = %+v", p)
	}

	// A third piece goes past the window: the change read adds it and
	// removes the oldest, b (a and b arrived together, and the lower id is
	// the newer), in the same publish, which owes a refresh.
	owed := f.store.owed
	log.send(t, `c {"reply":"third"}`)
	syncAs("sync-2", model.ConnectorSyncChanges)
	if got := slices.Sorted(maps.Keys(f.held(t, "pieces"))); !slices.Equal(got, []string{"a", "c"}) || f.store.owed != owed+1 {
		t.Fatalf("documents = %v, owed = %d", got, f.store.owed-owed)
	}

	// An identical resend of a moves its document to its new arrival in
	// place: no new document, nothing fanned out.
	a, fanned := f.liveID("pieces", "a"), len(f.store.fanned)
	log.send(t, `a {"reply":"first"}`)
	syncAs("sync-3", model.ConnectorSyncChanges)
	if f.liveID("pieces", "a") != a || !f.store.docs[a].Source.At.Equal(at(3)) || len(f.store.fanned) != fanned {
		t.Fatalf("a = %s (was %s), at %s, fanned %d", f.liveID("pieces", "a"), a, f.store.docs[a].Source.At, len(f.store.fanned)-fanned)
	}

	// The same id twice in one sync leaves its document with the later body.
	log.send(t, `c {"reply":"third, edited"}`)
	log.send(t, `c {"reply":"third, edited again"}`)
	syncAs("sync-4", model.ConnectorSyncChanges)
	if got := f.held(t, "pieces"); got["c"] != body("c", "third, edited again") || len(got) != 2 {
		t.Fatalf("documents = %q", got)
	}

	// Once the set's allowance is spent, a sync writes its rows but no
	// document: the set keeps what its graph last extracted, and is marked
	// skipped.
	f.store.spend[set.ID] = 5e6
	held, publishes := f.held(t, "pieces"), len(f.store.publishes)
	log.send(t, `d {"reply":"fourth"}`)
	syncAs("sync-5", model.ConnectorSyncChanges)
	if !maps.Equal(f.held(t, "pieces"), held) || len(f.store.publishes) != publishes || !f.store.skipped[set.ID] {
		t.Fatalf("documents = %q, publishes = %d, skipped = %v", f.held(t, "pieces"), len(f.store.publishes)-publishes, f.store.skipped)
	}

	// With room again, the next sync reads in full and keeps the newest 2,
	// d (sent while paused) among them, then clears the skip.
	f.store.spend[set.ID] = 0
	syncAs("sync-6", model.ConnectorSyncFull)
	if got := f.held(t, "pieces"); !maps.Equal(got, map[string]string{"c": body("c", "third, edited again"), "d": body("d", "fourth")}) ||
		f.store.skipped[set.ID] || f.store.clears != 1 {
		t.Fatalf("documents = %q, skipped = %v, clears = %d", got, f.store.skipped, f.store.clears)
	}

	// Clearing the text field empties the set at the next sync, which owes
	// the refresh; the set stays, and so does every piece's row.
	f.store.connectors["conn-1"].Config = json.RawMessage(`{"description":"Replies","text_field":""}`)
	owed = f.store.owed
	f.run(t, "sync-7")
	if got := f.held(t, "pieces"); len(got) != 0 || f.store.setOf("pieces") == nil || f.store.owed != owed+1 {
		t.Fatalf("documents = %q, owed = %d", got, f.store.owed-owed)
	}
	if rows := f.snapshotRows(t, "events"); len(rows) != 4 {
		t.Fatalf("rows = %q", rows)
	}
}

// TestSyncerEventSourceResend resends an API source's oldest held piece,
// identically, and then sends more new pieces than one flush publishes
// (flushDocuments): the change read moves the resent piece in place first,
// so no trim of an earlier flush removes it and its later Put never makes
// it a new document, extracted again. The window then trims the oldest of
// the rest.
func TestSyncerEventSourceResend(t *testing.T) {
	const window = 150
	f := newFixture(t, "http://unused", "events", `{"description":"Replies","text_field":"reply"}`, plan{code: "free"})
	log := &eventLog{store: f.store, objects: f.snapshots}
	f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{
		Batches: log, Objects: f.snapshots, Budget: events.ReadBudget{Batches: 1000, Pieces: 50000, Bytes: 128 << 20}, Extracted: window})
	f.syncer.Allowances = func(time.Time) map[string]model.FoundrySetAllowance {
		return map[string]model.FoundrySetAllowance{"events": {SetMicros: 5e6, WorkspaceMicros: 20e6}}
	}
	f.syncer.MaxRows = 2000
	pieces := func(prefix string, n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf(`%s%03d {"reply":"%s %d"}`, prefix, i, prefix, i)
		}
		return out
	}
	// p000 to p149 arrive together, so p149, the highest id, is the oldest.
	log.send(t, pieces("p", window)...)
	if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || len(f.held(t, "pieces")) != window {
		t.Fatalf("first sync = %+v, documents = %d", res, len(f.held(t, "pieces")))
	}
	resent, fanned := f.liveID("pieces", "p149"), len(f.store.fanned)
	log.send(t, `p149 {"reply":"p 149"}`)
	log.send(t, pieces("n", flushDocuments+1)...)
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("second sync = %+v", res)
	}
	f.within(t, window)
	if id := f.liveID("pieces", "p149"); id != resent || !f.store.docs[id].Source.At.Equal(time.Date(2026, 10, 24, 12, 0, 2, 0, time.UTC)) {
		t.Fatalf("p149 = %s (was %s)", id, resent)
	}
	if got := len(f.store.fanned) - fanned; got != flushDocuments+1 {
		t.Fatalf("fanned %d documents, want only the %d new pieces", got, flushDocuments+1)
	}
	var want []string
	for i := range window - flushDocuments - 2 {
		want = append(want, fmt.Sprintf("p%03d", i))
	}
	want = append(append(want, "p149"), pieces("n", flushDocuments+1)...)
	for i, p := range want {
		want[i], _, _ = strings.Cut(p, " ")
	}
	if got := slices.Sorted(maps.Keys(f.held(t, "pieces"))); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("documents = %v", got)
	}
}

// A source's table limit met where no one table's full read can fail
// alone (a change read) fails the sync with the kind's words, retried.
func TestClassifyTableLimit(t *testing.T) {
	err := classify(fmt.Errorf("read changes: %w", &connector.TableLimitError{Message: "table t keeps what it held"}))
	if fl := failure(t, err); fl.Message != "table t keeps what it held" || fl.Permanent || fl.TablesFailed {
		t.Fatalf("failure = %+v", fl)
	}
}
