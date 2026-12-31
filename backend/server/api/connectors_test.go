package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/ontology/draftplan"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
)

// connectorStore keeps connectors in memory, scoped by workspace like the MySQL provider.
type connectorStore struct {
	foundrystore.Unimplemented
	rows    map[string]*foundrymodel.Connector
	syncs   []*foundrymodel.ConnectorSync
	tables  []*foundrymodel.ConnectorTable
	batches []*foundrymodel.ConnectorChangeBatch
	// cancelNext and cancelRefreshEvery are the next scheduled sync and the
	// refresh spacing the last CancelConnectorSync was given.
	cancelNext         *time.Time
	cancelRefreshEvery time.Duration
}

// CancelConnectorSync answers as the store does, without its locks or the
// follow-up it queues: a live sync ends cancelled, a cancelled one is
// returned, and one that ended otherwise is ErrConflict.
func (s *connectorStore) CancelConnectorSync(_ context.Context, workspaceID, id string, next *time.Time, refreshEvery time.Duration) (
	*foundrymodel.ConnectorSync, error) {
	s.cancelNext, s.cancelRefreshEvery = next, refreshEvery
	for _, sync := range s.syncs {
		if sync.ID != id || sync.WorkspaceID != workspaceID {
			continue
		}
		switch sync.Status {
		case foundrymodel.ConnectorSyncQueued, foundrymodel.ConnectorSyncRunning:
			now := time.Now()
			sync.Status, sync.FinishedAt = foundrymodel.ConnectorSyncCancelled, &now
		case foundrymodel.ConnectorSyncCancelled:
		default:
			return nil, foundrystore.ErrConflict
		}
		return sync, nil
	}
	return nil, foundrystore.ErrNotFound
}

func (s *connectorStore) ListChangeBatchesOfSyncs(_ context.Context, workspaceID string, syncIDs []string) (map[string][]*foundrymodel.ConnectorChangeBatch, error) {
	out := map[string][]*foundrymodel.ConnectorChangeBatch{}
	for _, b := range s.batches {
		if b.WorkspaceID == workspaceID && slices.Contains(syncIDs, b.SyncID) {
			out[b.SyncID] = append(out[b.SyncID], b)
		}
	}
	return out, nil
}

func (s *connectorStore) ListLatestConnectorSyncs(ctx context.Context, workspaceID string, connectorIDs []string) (map[string]*foundrymodel.ConnectorSync, error) {
	out := map[string]*foundrymodel.ConnectorSync{}
	for _, id := range connectorIDs {
		if syncs, _ := s.ListConnectorSyncs(ctx, workspaceID, id, 1); len(syncs) > 0 {
			out[id] = syncs[0]
		}
	}
	return out, nil
}

func (s *connectorStore) ListTablesOfConnectors(ctx context.Context, workspaceID string, connectorIDs []string) (map[string][]*foundrymodel.ConnectorTable, error) {
	out := map[string][]*foundrymodel.ConnectorTable{}
	for _, id := range connectorIDs {
		out[id], _ = s.ListConnectorTables(ctx, workspaceID, id)
	}
	return out, nil
}

func (s *connectorStore) EnqueueConnectorSync(_ context.Context, sync *foundrymodel.ConnectorSync) error {
	for _, existing := range s.syncs {
		if existing.ConnectorID == sync.ConnectorID && (existing.Status == foundrymodel.ConnectorSyncQueued || existing.Status == foundrymodel.ConnectorSyncRunning) {
			return foundrystore.ErrConflict
		}
	}
	copied := *sync
	copied.Status, copied.CreatedAt, copied.NextAttemptAt = foundrymodel.ConnectorSyncQueued, time.Now(), time.Now()
	s.syncs = append(s.syncs, &copied)
	return nil
}

// EnqueueConnectorFollowUp answers as the store does, without its locks: the
// live sync while it has never started, else the follow-up, made once.
func (s *connectorStore) EnqueueConnectorFollowUp(_ context.Context, sync *foundrymodel.ConnectorSync) (*foundrymodel.ConnectorSync, error) {
	if c, ok := s.rows[sync.ConnectorID]; !ok || c.WorkspaceID != sync.WorkspaceID {
		return nil, foundrystore.ErrNotFound
	}
	live := slices.DeleteFunc(slices.Clone(s.syncs), func(x *foundrymodel.ConnectorSync) bool {
		return x.ConnectorID != sync.ConnectorID || (x.Status != foundrymodel.ConnectorSyncQueued && x.Status != foundrymodel.ConnectorSyncRunning)
	})
	switch {
	case len(live) > 0 && live[0].StartedAt == nil && live[0].WindowStart == "":
		live = live[:1]
	case len(live) > 1:
		live = live[1:2]
	default:
		copied := *sync
		copied.Status, copied.CreatedAt, copied.NextAttemptAt = foundrymodel.ConnectorSyncQueued, time.Now(), time.Now()
		s.syncs = append(s.syncs, &copied)
		return &copied, nil
	}
	if sync.Mode == foundrymodel.ConnectorSyncFull {
		live[0].Mode = foundrymodel.ConnectorSyncFull
	}
	return live[0], nil
}

func (s *connectorStore) GetConnectorSync(_ context.Context, workspaceID, id string) (*foundrymodel.ConnectorSync, error) {
	for _, sync := range s.syncs {
		if sync.ID == id && sync.WorkspaceID == workspaceID {
			return sync, nil
		}
	}
	return nil, foundrystore.ErrNotFound
}

func (s *connectorStore) GetActiveConnectorSync(_ context.Context, workspaceID, connectorID string) (*foundrymodel.ConnectorSync, error) {
	for _, sync := range s.syncs {
		if sync.ConnectorID == connectorID && sync.WorkspaceID == workspaceID &&
			(sync.Status == foundrymodel.ConnectorSyncQueued || sync.Status == foundrymodel.ConnectorSyncRunning) {
			return sync, nil
		}
	}
	return nil, foundrystore.ErrNotFound
}

func (s *connectorStore) ListConnectors(_ context.Context, workspaceID string) ([]*foundrymodel.Connector, error) {
	var out []*foundrymodel.Connector
	for _, c := range s.rows {
		if c.WorkspaceID == workspaceID {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *connectorStore) ListConnectorSyncs(_ context.Context, workspaceID, connectorID string, limit int) ([]*foundrymodel.ConnectorSync, error) {
	var out []*foundrymodel.ConnectorSync
	for i := len(s.syncs) - 1; i >= 0 && len(out) < limit; i-- {
		if s.syncs[i].ConnectorID == connectorID && s.syncs[i].WorkspaceID == workspaceID {
			out = append(out, s.syncs[i])
		}
	}
	return out, nil
}

func (s *connectorStore) ListConnectorTables(_ context.Context, workspaceID, connectorID string) ([]*foundrymodel.ConnectorTable, error) {
	var out []*foundrymodel.ConnectorTable
	for _, t := range s.tables {
		if t.ConnectorID == connectorID && t.WorkspaceID == workspaceID {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *connectorStore) DeleteConnector(_ context.Context, workspaceID, id string) error {
	c, ok := s.rows[id]
	if !ok || c.WorkspaceID != workspaceID {
		return foundrystore.ErrNotFound
	}
	delete(s.rows, id)
	return nil
}

func (s *connectorStore) CreateConnector(_ context.Context, c *foundrymodel.Connector) error {
	copied := *c
	copied.CreatedAt, copied.UpdatedAt = time.Now(), time.Now()
	s.rows[c.ID] = &copied
	return nil
}

func (s *connectorStore) GetConnector(_ context.Context, workspaceID, id string) (*foundrymodel.Connector, error) {
	c, ok := s.rows[id]
	if !ok || c.WorkspaceID != workspaceID {
		return nil, foundrystore.ErrNotFound
	}
	copied := *c
	return &copied, nil
}

func (s *connectorStore) UpdateConnector(_ context.Context, workspaceID, id string, u foundrymodel.ConnectorUpdate) error {
	c, ok := s.rows[id]
	if !ok || c.WorkspaceID != workspaceID {
		return foundrystore.ErrNotFound
	}
	if u.Name != nil {
		c.Name = *u.Name
	}
	if u.Config != nil {
		if was := u.AddsTablesTo; was == nil || !sameJSON(was.Config, c.Config) || !slices.Equal(was.ExcludedTables, c.ExcludedTables) {
			c.ChangeCursor = nil
		}
		c.Config, c.SecretCiphertext, c.SecretKeyID, c.SecretHint = u.Config, u.SecretCiphertext, u.SecretKeyID, u.SecretHint
	}
	if u.Schedule != nil {
		c.SyncEverySeconds, c.NextSyncAt, c.SchedulePaused = u.Schedule.SyncEverySeconds, u.Schedule.NextSyncAt, nil
	}
	if u.ExcludedTables != nil {
		c.ExcludedTables = *u.ExcludedTables
		if len(c.ExcludedTables) == 0 {
			c.ExcludedTables = nil
		}
	}
	return nil
}

// stripeStub answers every Stripe probe with 200, or 401 when reject is set,
// and records the keys it was called with.
type stripeStub struct {
	mu     sync.Mutex
	reject bool
	keys   []string
}

func newStripeStub(t *testing.T) (*stripeStub, string) {
	t.Helper()
	stub := &stripeStub{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stub.mu.Lock()
		defer stub.mu.Unlock()
		stub.keys = append(stub.keys, r.Header.Get("Authorization"))
		if stub.reject {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(server.Close)
	return stub, server.URL
}

func connectorService(t *testing.T, stripeURL string, plans ports.Plans) (*Service, *connectorStore, *secretbox.Keyring) {
	t.Helper()
	keyring, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{7}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	endpoints := connector.DefaultEndpoints()
	endpoints.Stripe = stripeURL
	var kinds []connector.Kind
	for _, k := range connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{}).Kinds() {
		if k.Name() == "mysql" {
			k = offlineKind{k}
		}
		kinds = append(kinds, k)
	}
	store := &connectorStore{rows: map[string]*foundrymodel.Connector{}}
	return &Service{deps: &runtimeDeps{
		DB: store, Plans: plans, ConnectorKeys: keyring, ConnectorCatalog: connector.NewCatalogOf(kinds...),
	}}, store, keyring
}

// offlineKind discovers one orders table without dialing, so the RPC tests need no database.
type offlineKind struct{ connector.Kind }

func (offlineKind) Discover(context.Context, connector.Source) (connector.Discovery, error) {
	return connector.Discovery{Tables: []connector.Table{{Name: "orders", PrimaryKey: []string{"id"}}}}, nil
}

func (k offlineKind) Target(settings json.RawMessage) (string, error) {
	return target(k.Kind, settings)
}

// target is the wrapped kind's Target, which embedding the Kind interface hides.
func target(k connector.Kind, settings json.RawMessage) (string, error) {
	if t, ok := k.(connector.Targeted); ok {
		return t.Target(settings)
	}
	return "", nil
}

func stripeConfig(key string) *foundryv1.ConnectorConfig {
	return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Stripe{Stripe: &foundryv1.StripeConnectorConfig{ApiKey: key}}}
}

func mysqlConfig(password string) *foundryv1.ConnectorConfig {
	return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Mysql{Mysql: &foundryv1.DatabaseConnectorConfig{
		Host: "127.0.0.1", Port: 3307, Database: "helix_provision_test", User: "helix", Password: password, DisableTls: true,
	}}}
}

var (
	freePlan = &stubFoundryPlans{}
	proPlan  = &stubFoundryPlans{status: held("pro")}
)

func TestListConnectorsWithUnknownStoredKind(t *testing.T) {
	s, store, _ := connectorService(t, "", freePlan)
	store.rows["known"] = &foundrymodel.Connector{ID: "known", WorkspaceID: "ws-1", Kind: "stripe", Name: "Billing"}
	store.rows["unknown"] = &foundrymodel.Connector{
		ID: "unknown", WorkspaceID: "ws-1", Kind: "future_kind", Name: "Future",
		Config: json.RawMessage(`{"private_setting":"synthetic-value"}`), ExcludedTables: []string{"private_table"},
	}
	response, err := s.ListConnectors(context.Background(), &foundryv1.ListConnectorsRequest{WorkspaceId: "ws-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.GetConnectors()) != 2 {
		t.Fatalf("got %d connectors, want 2", len(response.GetConnectors()))
	}
	listed := make(map[string]*foundryv1.Connector)
	for _, item := range response.GetConnectors() {
		listed[item.GetId()] = item
	}
	if listed["known"].GetConfig().GetStripe() == nil {
		t.Fatal("the known connector lost its typed configuration")
	}
	unknown := listed["unknown"]
	if unknown.GetKind() != "future_kind" || unknown.GetName() != "Future" || unknown.GetConfig() != nil {
		t.Fatal("the unknown connector must retain its identity without exposing configuration")
	}
}

func TestFoundryConnectorRPCs(t *testing.T) {
	ctx := context.Background()

	// A deployment without a sealing key must not accept credentials it cannot protect.
	t.Run("reports connectors unavailable without a sealing key", func(t *testing.T) {
		s := &Service{deps: &runtimeDeps{}}
		_, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing", Config: stripeConfig("sk_test_abc")})
		if status.Code(err) != codes.Unavailable {
			t.Fatalf("CreateConnector error = %v, want Unavailable", err)
		}
	})

	// The key is sealed to this connector's row and never sent back.
	t.Run("stores a stripe connector with its key sealed", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, keyring := connectorService(t, stripeURL, freePlan)

		resp, err := s.CreateConnector(ports.WithActor(ctx, person), &foundryv1.CreateConnectorRequest{
			WorkspaceId: "ws-1", Name: " Billing ",
			Config: stripeConfig("sk_test_abcdef123456"),
		})
		if err != nil {
			t.Fatal(err)
		}
		c := resp.GetConnector()
		if c.GetName() != "Billing" || c.GetKind() != "stripe" || c.GetSecretHint() != "sk_test…3456" ||
			c.GetConfig().GetStripe() == nil || c.GetConfig().GetStripe().GetApiKey() != "" {
			t.Fatalf("connector = %+v", c)
		}
		if len(resp.GetDiscovery().GetTables()) != 15 {
			t.Fatalf("discovered %d tables, want 15", len(resp.GetDiscovery().GetTables()))
		}
		row := store.rows[c.GetId()]
		if bytes.Contains(row.SecretCiphertext, []byte("sk_test_abcdef123456")) || *row.CreatedByUserID != "user-1" {
			t.Fatalf("stored row = %+v", row)
		}
		key, err := keyring.Open(row.SecretCiphertext, row.SecretKeyID, connector.SecretContext(c.GetId()))
		if err != nil || string(key) != "sk_test_abcdef123456" {
			t.Fatalf("sealed key opens to (%q, %v)", key, err)
		}
	})

	// The plan is checked before anything is dialed with the customer's credential.
	t.Run("refuses a pro kind on a free workspace without dialing", func(t *testing.T) {
		s, store, _ := connectorService(t, "http://unused", freePlan)
		_, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Orders", Config: mysqlConfig("helix")})
		if status.Code(err) != codes.FailedPrecondition || foundryReason(err) != "FOUNDRY_PRO_REQUIRED" {
			t.Fatalf("CreateConnector error = %v, want FOUNDRY_PRO_REQUIRED", err)
		}
		if len(store.rows) != 0 {
			t.Fatalf("stored %d connectors", len(store.rows))
		}
	})

	// A test says the most rows one table may hold (foundry.sync), for the
	// form to hold a database's estimates against; none without a config.
	t.Run("says the row limit a test's tables are held to", func(t *testing.T) {
		s, _, _ := connectorService(t, "http://unused", proPlan)
		resp, err := s.TestConnector(ctx, &foundryv1.TestConnectorRequest{WorkspaceId: "ws-1", Config: mysqlConfig("helix")})
		if err != nil || resp.GetDiscovery().GetMaxRows() != 0 {
			t.Fatalf("TestConnector = (%v, %v)", resp, err)
		}
		s.deps.Cfg = &config.Config{}
		s.deps.Cfg.Foundry.Sync.MaxRowsPerTable = 2_000_000
		resp, err = s.TestConnector(ctx, &foundryv1.TestConnectorRequest{WorkspaceId: "ws-1", Config: mysqlConfig("helix")})
		if err != nil || resp.GetDiscovery().GetMaxRows() != 2_000_000 {
			t.Fatalf("TestConnector = (%v, %v)", resp, err)
		}
	})

	// The database password is write-only like an API key.
	t.Run("stores a database connector on pro without returning its password", func(t *testing.T) {
		s, _, _ := connectorService(t, "http://unused", proPlan)
		resp, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Orders", Config: mysqlConfig("helix")})
		if err != nil {
			t.Fatal(err)
		}
		db := resp.GetConnector().GetConfig().GetMysql()
		if db.GetPassword() != "" || db.GetHost() != "127.0.0.1" || db.GetPort() != 3307 || resp.GetConnector().GetSecretHint() != "password set" {
			t.Fatalf("connector config = %+v", resp.GetConnector())
		}
	})
	// Max grants everything Pro does.
	t.Run("stores a database connector on max", func(t *testing.T) {
		maxPlan := &stubFoundryPlans{status: held("max")}
		s, _, _ := connectorService(t, "http://unused", maxPlan)
		if _, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Orders", Config: mysqlConfig("helix")}); err != nil {
			t.Fatalf("CreateConnector on max = %v", err)
		}
	})
	t.Run("keeps a database password byte for byte", func(t *testing.T) {
		s, store, keyring := connectorService(t, "http://unused", proPlan)
		resp, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Orders", Config: mysqlConfig(" pass word ")})
		if err != nil {
			t.Fatal(err)
		}
		row := store.rows[resp.GetConnector().GetId()]
		password, err := keyring.Open(row.SecretCiphertext, row.SecretKeyID, connector.SecretContext(row.ID))
		if err != nil || string(password) != " pass word " {
			t.Fatalf("sealed password opens to (%q, %v)", password, err)
		}
	})

	t.Run("reports a rejected key with the connector's message and stores nothing", func(t *testing.T) {
		stub, stripeURL := newStripeStub(t)
		stub.reject = true
		s, store, _ := connectorService(t, stripeURL, freePlan)
		_, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing", Config: stripeConfig("sk_test_abc")})
		if status.Code(err) != codes.FailedPrecondition || status.Convert(err).Message() != "Stripe rejected this key; check it and test again" {
			t.Fatalf("CreateConnector error = %v", err)
		}
		if len(store.rows) != 0 {
			t.Fatalf("stored %d connectors", len(store.rows))
		}
	})

	t.Run("reports a malformed key as an invalid argument", func(t *testing.T) {
		s, _, _ := connectorService(t, "http://unused", freePlan)
		_, err := s.TestConnector(ctx, &foundryv1.TestConnectorRequest{WorkspaceId: "ws-1", Config: stripeConfig("not-a-key")})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("TestConnector error = %v, want InvalidArgument", err)
		}
	})

	// Editing settings must not force the customer to paste the key again.
	t.Run("an update with a blank key keeps and re-tests the stored key", func(t *testing.T) {
		stub, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, freePlan)
		created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing", Config: stripeConfig("sk_test_original1234")})
		if err != nil {
			t.Fatal(err)
		}
		stub.keys = nil
		id := created.GetConnector().GetId()

		resp, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: stripeConfig("")})
		if err != nil {
			t.Fatal(err)
		}
		if len(stub.keys) == 0 || stub.keys[0] != "Bearer sk_test_original1234" || resp.GetConnector().GetSecretHint() != "sk_test…1234" {
			t.Fatalf("re-tested with %v, hint %q", stub.keys, resp.GetConnector().GetSecretHint())
		}
		if resp.GetDiscovery() == nil || store.rows[id].SecretKeyID != "k1" {
			t.Fatalf("update response = %+v", resp)
		}
		if len(store.syncs) != 0 {
			t.Fatalf("a credential-only update queued %d syncs", len(store.syncs))
		}
	})

	// The old source's tables stay readable until a sync replaces them, so one is queued at once.
	t.Run("an update that points elsewhere queues a sync", func(t *testing.T) {
		s, store, _ := connectorService(t, "http://unused", proPlan)
		created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Orders", Config: mysqlConfig("helix")})
		if err != nil {
			t.Fatal(err)
		}
		moved := mysqlConfig("")
		moved.GetMysql().Database = "orders_eu"
		_, err = s.UpdateConnector(ports.WithActor(ctx, person), &foundryv1.UpdateConnectorRequest{
			WorkspaceId: "ws-1", Id: created.GetConnector().GetId(), Config: moved,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(store.syncs) != 1 || store.syncs[0].ConnectorID != created.GetConnector().GetId() || *store.syncs[0].RequestedByUserID != "user-1" {
			t.Fatalf("syncs = %+v", store.syncs)
		}
	})
	t.Run("an update that points elsewhere waits for a running sync", func(t *testing.T) {
		s, store, _ := connectorService(t, "http://unused", proPlan)
		created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Orders", Config: mysqlConfig("helix")})
		if err != nil {
			t.Fatal(err)
		}
		id := created.GetConnector().GetId()
		if _, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id}); err != nil {
			t.Fatal(err)
		}
		moved := mysqlConfig("")
		moved.GetMysql().Database = "orders_eu"
		_, err = s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: moved})
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("UpdateConnector error = %v, want FailedPrecondition", err)
		}
		if got := store.rows[id].Config; !strings.Contains(string(got), `"helix_provision_test"`) {
			t.Fatalf("stored settings = %s", got)
		}
	})

	t.Run("an update cannot change the kind", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, _, _ := connectorService(t, stripeURL, proPlan)
		created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing", Config: stripeConfig("sk_test_abc")})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: created.GetConnector().GetId(), Config: mysqlConfig("helix")})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("UpdateConnector error = %v, want InvalidArgument", err)
		}
	})

	// Authorization checks the workspace in the request, so the store must hold every read to it.
	t.Run("does not find another workspace's connector", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, _, _ := connectorService(t, stripeURL, freePlan)
		created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing", Config: stripeConfig("sk_test_abc")})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.GetConnector(ctx, &foundryv1.GetConnectorRequest{WorkspaceId: "ws-2", Id: created.GetConnector().GetId()})
		if status.Code(err) != codes.NotFound {
			t.Fatalf("GetConnector error = %v, want NotFound", err)
		}
	})

	t.Run("lists pro kinds as unavailable on a free workspace", func(t *testing.T) {
		s, _, _ := connectorService(t, "http://unused", freePlan)
		resp, err := s.ListConnectorKinds(ctx, &foundryv1.ListConnectorKindsRequest{WorkspaceId: "ws-1"})
		if err != nil {
			t.Fatal(err)
		}
		available := map[string]bool{}
		for _, k := range resp.GetKinds() {
			available[k.GetKind()] = k.GetAvailable()
		}
		if !available["stripe"] || !available["workos"] || !available["posthog"] || available["postgres"] || available["mysql"] {
			t.Fatalf("availability = %v", available)
		}
	})
}

// A running sync carries its attempt's progress and no due time: the time
// its attempt was due is past while it runs, and reads as an overdue retry.
func TestSyncToProto(t *testing.T) {
	due, progressed := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	running := syncToProto(&foundrymodel.ConnectorSync{ID: "s", Status: foundrymodel.ConnectorSyncRunning, NextAttemptAt: due,
		LastProgressAt: &progressed})
	if running.NextAttemptAt != nil || !running.GetLastProgressAt().AsTime().Equal(progressed) {
		t.Fatalf("running = %v", running)
	}
	queued := syncToProto(&foundrymodel.ConnectorSync{ID: "s", Status: foundrymodel.ConnectorSyncQueued, NextAttemptAt: due})
	if !queued.GetNextAttemptAt().AsTime().Equal(due) || queued.LastProgressAt != nil {
		t.Fatalf("queued = %v", queued)
	}
}

func TestFoundryConnectorSyncRPCs(t *testing.T) {
	ctx := context.Background()
	createStripe := func(t *testing.T, s *Service) string {
		t.Helper()
		resp, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing", Config: stripeConfig("sk_test_abc")})
		if err != nil {
			t.Fatal(err)
		}
		return resp.GetConnector().GetId()
	}

	// Two syncs of one connector would race on the same snapshots.
	t.Run("queues one sync at a time", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, _, _ := connectorService(t, stripeURL, freePlan)
		id := createStripe(t, s)

		resp, err := s.SyncConnector(ports.WithActor(ctx, person), &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id})
		if err != nil {
			t.Fatal(err)
		}
		if resp.GetSync().GetStatus() != foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_QUEUED || resp.GetSync().GetConnectorId() != id {
			t.Fatalf("sync = %+v", resp.GetSync())
		}
		if _, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id}); status.Code(err) != codes.AlreadyExists {
			t.Fatalf("second SyncConnector error = %v, want AlreadyExists", err)
		}
	})
	// A publisher's request is answered with the sync that reads after it,
	// never refused because one is live; without follow_up it still is.
	t.Run("a follow-up request is answered with the sync that reads after it", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, freePlan)
		id := createStripe(t, s)
		follow := func(full bool) *foundryv1.ConnectorSync {
			t.Helper()
			resp, err := s.SyncConnector(ports.WithActor(ctx, person), &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id, Full: full, FollowUp: true})
			if err != nil {
				t.Fatal(err)
			}
			return resp.GetSync()
		}
		first := follow(false)
		if first.GetStatus() != foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_QUEUED || first.GetMode() != "changes" || first.GetOrigin() != "manual" {
			t.Fatalf("first = %+v", first)
		}
		if requested := store.syncs[0].RequestedByUserID; requested == nil || *requested != person.UserID {
			t.Fatalf("requested by %v", requested)
		}
		if again := follow(true); again.GetId() != first.GetId() || again.GetMode() != "full" {
			t.Fatalf("a request before it starts = %+v, want %s read in full", again, first.GetId())
		}
		if _, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id, Full: true}); status.Code(err) != codes.AlreadyExists {
			t.Fatalf("without follow_up = %v, want AlreadyExists", err)
		}
		started := time.Now()
		store.syncs[0].Status, store.syncs[0].StartedAt = foundrymodel.ConnectorSyncRunning, &started
		next := follow(true)
		if next.GetId() == first.GetId() || next.GetStatus() != foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_QUEUED || next.GetMode() != "full" {
			t.Fatalf("a request once it started = %+v", next)
		}
		if again := follow(false); again.GetId() != next.GetId() {
			t.Fatalf("a second request = %s, want the follow-up %s", again.GetId(), next.GetId())
		}
		if _, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: "missing", FollowUp: true}); status.Code(err) != codes.NotFound {
			t.Fatalf("a missing connector = %v", err)
		}
	})
	// The store's ErrNotFound, a connector deleted between the read and the
	// request, is NotFound; any other failure Internal.
	t.Run("a follow-up of a connector deleted meanwhile is NotFound", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, freePlan)
		id := createStripe(t, s)
		s.deps.DB = &followUpFails{connectorStore: store, err: foundrystore.ErrNotFound}
		if _, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id, FollowUp: true}); status.Code(err) != codes.NotFound {
			t.Fatalf("deleted meanwhile = %v", err)
		}
		s.deps.DB = &followUpFails{connectorStore: store, err: errors.New("the database is down")}
		if _, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id, FollowUp: true}); status.Code(err) != codes.Internal {
			t.Fatalf("a store failure = %v", err)
		}
	})
	// A cancelled sync ends at once and frees the connector for the next
	// one, which is scheduled an interval away; one that ended can't be.
	t.Run("cancels a live sync", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, freePlan)
		id := createStripe(t, s)
		queued, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id})
		if err != nil {
			t.Fatal(err)
		}
		cancel := func(workspaceID, syncID string) (*foundryv1.ConnectorSync, error) {
			resp, err := s.CancelConnectorSync(ctx, &foundryv1.CancelConnectorSyncRequest{WorkspaceId: workspaceID, Id: syncID})
			return resp.GetSync(), err
		}
		before := time.Now()
		got, err := cancel("ws-1", queued.GetSync().GetId())
		if err != nil {
			t.Fatal(err)
		}
		if got.GetStatus() != foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_CANCELLED || got.GetFinishedAt() == nil {
			t.Fatalf("cancelled = %+v", got)
		}
		if next := store.cancelNext; next == nil || next.Before(before.Add(freeSyncEvery(t, s))) {
			t.Fatalf("next scheduled sync = %v, want a Free interval from now", next)
		}
		if again, err := cancel("ws-1", queued.GetSync().GetId()); err != nil || again.GetStatus() != foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_CANCELLED {
			t.Fatalf("a second cancel = %+v, %v", again, err)
		}
		if _, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id}); err != nil {
			t.Fatalf("a sync after the cancel = %v", err)
		}
		store.syncs[1].Status = foundrymodel.ConnectorSyncSucceeded
		if _, err := cancel("ws-1", store.syncs[1].ID); status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("cancelling a finished sync = %v, want FailedPrecondition", err)
		}
		if _, err := cancel("ws-2", store.syncs[1].ID); status.Code(err) != codes.NotFound {
			t.Fatalf("another workspace's sync = %v, want NotFound", err)
		}
		if _, err := cancel("ws-1", ""); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("no id = %v, want InvalidArgument", err)
		}
	})
	// Manual only: a cancel schedules nothing.
	t.Run("a cancelled sync of a manual-only connector schedules none", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, freePlan)
		id := createStripe(t, s)
		manual := 0
		store.rows[id].SyncEverySeconds = &manual
		queued, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CancelConnectorSync(ctx, &foundryv1.CancelConnectorSyncRequest{WorkspaceId: "ws-1", Id: queued.GetSync().GetId()}); err != nil {
			t.Fatal(err)
		}
		if store.cancelNext != nil {
			t.Fatalf("next scheduled sync = %v, want none", store.cancelNext)
		}
	})
	// The next sync keeps the kind's own floor (sevdesk's hour, say), as the
	// worker's schedule does, and the refreshes it owes keep the plan's spacing.
	t.Run("a cancelled sync's next keeps the kind's floor", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, freePlan)
		floor := 2 * freeSyncEvery(t, s)
		var kinds []connector.Kind
		for _, k := range s.deps.ConnectorCatalog.Kinds() {
			if k.Name() == "stripe" {
				k = flooredKind{Kind: k, floor: floor}
			}
			kinds = append(kinds, k)
		}
		s.deps.ConnectorCatalog = connector.NewCatalogOf(kinds...)
		id := createStripe(t, s)
		queued, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id})
		if err != nil {
			t.Fatal(err)
		}
		before := time.Now()
		if _, err := s.CancelConnectorSync(ctx, &foundryv1.CancelConnectorSyncRequest{WorkspaceId: "ws-1", Id: queued.GetSync().GetId()}); err != nil {
			t.Fatal(err)
		}
		if next := store.cancelNext; next == nil || next.Before(before.Add(floor)) || next.After(time.Now().Add(floor)) {
			t.Fatalf("next scheduled sync = %v, want the floor (%s) from now", next, floor)
		}
		if want := s.foundryCatalog().Free().Sync.RefreshEvery; store.cancelRefreshEvery != want {
			t.Fatalf("refresh spacing = %s, want the plan's %s", store.cancelRefreshEvery, want)
		}
	})
	// A connector that syncs as its data arrives keeps its syncs.
	t.Run("refuses to cancel a pushed connector's sync", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, freePlan)
		id := createStripe(t, s)
		queued, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id})
		if err != nil {
			t.Fatal(err)
		}
		store.rows[id].Pushed = true
		_, err = s.CancelConnectorSync(ctx, &foundryv1.CancelConnectorSyncRequest{WorkspaceId: "ws-1", Id: queued.GetSync().GetId()})
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("cancelling a pushed connector's sync = %v, want FailedPrecondition", err)
		}
		if got := store.syncs[0].Status; got != foundrymodel.ConnectorSyncQueued {
			t.Fatalf("the sync is %s, want still queued", got)
		}
	})
	// A workspace that dropped to Free cannot queue database syncs.
	t.Run("refuses to queue a pro kind on a free workspace", func(t *testing.T) {
		plans := &stubFoundryPlans{status: held("pro")}
		s, _, _ := connectorService(t, "http://unused", plans)
		created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Orders", Config: mysqlConfig("helix")})
		if err != nil {
			t.Fatal(err)
		}
		plans.status = held("free")
		_, err = s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: created.GetConnector().GetId()})
		if foundryReason(err) != "FOUNDRY_PRO_REQUIRED" {
			t.Fatalf("SyncConnector error = %v, want FOUNDRY_PRO_REQUIRED", err)
		}
	})
	t.Run("refuses to delete a connector while its sync is live", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, freePlan)
		id := createStripe(t, s)
		if _, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DeleteConnector(ctx, &foundryv1.DeleteConnectorRequest{WorkspaceId: "ws-1", Id: id}); status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("DeleteConnector error = %v, want FailedPrecondition", err)
		}
		store.syncs[0].Status = foundrymodel.ConnectorSyncSucceeded
		if _, err := s.DeleteConnector(ctx, &foundryv1.DeleteConnectorRequest{WorkspaceId: "ws-1", Id: id}); err != nil {
			t.Fatalf("DeleteConnector after the sync = %v", err)
		}
	})
	t.Run("shows synced tables and the newest sync on the connector", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, freePlan)
		id := createStripe(t, s)
		store.tables = append(store.tables, &foundrymodel.ConnectorTable{
			ConnectorID: id, WorkspaceID: "ws-1", TableName: "customers", RowCount: 2, SyncID: "sync-1", SyncedAt: time.Now(),
			Columns: []byte(`[{"name":"customer_id"},{"name":"email"}]`), PrimaryKey: []byte(`["customer_id"]`),
			ForeignKeys: []byte(`[]`),
		})
		if _, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id}); err != nil {
			t.Fatal(err)
		}

		resp, err := s.GetConnector(ctx, &foundryv1.GetConnectorRequest{WorkspaceId: "ws-1", Id: id})
		if err != nil {
			t.Fatal(err)
		}
		c := resp.GetConnector()
		if len(c.GetTables()) != 1 || c.GetTables()[0].GetRowCount() != 2 || len(c.GetTables()[0].GetColumns()) != 2 ||
			c.GetTables()[0].GetPrimaryKey()[0] != "customer_id" || c.GetLastSync() == nil {
			t.Fatalf("connector = %+v", c)
		}
	})
}

func TestFoundryConnectorCapture(t *testing.T) {
	ctx := context.Background()
	// show creates a Stripe connector whose key reads events, with one keyed and one keyless table synced.
	show := func(t *testing.T, plans ports.Plans) map[string]string {
		t.Helper()
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, plans)
		resp, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing", Config: stripeConfig("sk_test_abc")})
		if err != nil {
			t.Fatal(err)
		}
		id := resp.GetConnector().GetId()
		for name, key := range map[string]string{"customers": `["customer_id"]`, "balance_transactions": `[]`} {
			store.tables = append(store.tables, &foundrymodel.ConnectorTable{
				ConnectorID: id, WorkspaceID: "ws-1", TableName: name, SyncID: "sync-1", SyncedAt: time.Now(),
				Columns: []byte(`[{"name":"customer_id"}]`), PrimaryKey: []byte(key), ForeignKeys: []byte(`[]`),
			})
		}
		got, err := s.GetConnector(ctx, &foundryv1.GetConnectorRequest{WorkspaceId: "ws-1", Id: id})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, table := range got.GetConnector().GetTables() {
			out[table.GetName()] = table.GetCapture()
		}
		return out
	}

	// Events are a Pro capture method; Free reads every table in full.
	t.Run("shows events on pro and full on free", func(t *testing.T) {
		if got := show(t, proPlan)["customers"]; got != "events" {
			t.Fatalf("pro capture = %q, want events", got)
		}
		if got := show(t, freePlan)["customers"]; got != "full" {
			t.Fatalf("free capture = %q, want full", got)
		}
	})
	// The syncer merges by key, so a keyless table is read in full whatever the kind offers.
	t.Run("shows a keyless table as full", func(t *testing.T) {
		if got := show(t, proPlan)["balance_transactions"]; got != "full" {
			t.Fatalf("keyless capture = %q, want full", got)
		}
	})
}

// releasingKind is a kind that holds something on its source, recording the
// settings, credential and cursor each Release ran with; err fails it.
type releasingKind struct {
	connector.Kind
	err      error
	released []string
}

func (k *releasingKind) Release(_ context.Context, src connector.Source, cursor json.RawMessage) error {
	if k.err != nil {
		return k.err
	}
	var s connector.DatabaseSettings
	_ = json.Unmarshal(src.Settings, &s) // written by Prepare
	k.released = append(k.released, s.Database+"|"+src.Secret+"|"+string(cursor))
	return nil
}

func (k *releasingKind) Target(settings json.RawMessage) (string, error) {
	return target(k.Kind, settings)
}

func TestFoundryConnectorReleaseOnSettingsChange(t *testing.T) {
	ctx := context.Background()
	maxPlan := &stubFoundryPlans{status: held("max")}
	// setup is a MySQL connector, made releasing, whose last sync left a cursor.
	setup := func(t *testing.T, releaseErr error) (*Service, *connectorStore, *releasingKind, string) {
		t.Helper()
		s, store, _ := connectorService(t, "http://unused", maxPlan)
		var kinds []connector.Kind
		rk := &releasingKind{err: releaseErr}
		for _, k := range s.deps.ConnectorCatalog.Kinds() {
			if k.Name() == "mysql" {
				rk.Kind, k = k, rk
			}
			kinds = append(kinds, k)
		}
		s.deps.ConnectorCatalog = connector.NewCatalogOf(kinds...)
		resp, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Orders", Config: mysqlConfig("helix")})
		if err != nil {
			t.Fatal(err)
		}
		id := resp.GetConnector().GetId()
		store.rows[id].ChangeCursor = json.RawMessage(`{"slot":"helix_foundry_x"}`)
		return s, store, rk, id
	}
	otherDatabase := func() *foundryv1.ConnectorConfig {
		cfg := mysqlConfig("")
		cfg.GetMysql().Database = "other"
		return cfg
	}
	update := func(s *Service, id string, cfg *foundryv1.ConnectorConfig) error {
		_, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: cfg})
		return err
	}
	database := func(store *connectorStore, id string) string {
		var d connector.DatabaseSettings
		_ = json.Unmarshal(store.rows[id].Config, &d)
		return d.Database
	}

	// Saving forgets the cursor, and a slot can only be dropped from the database
	// that made it, so the old settings' hold is given back before they go.
	t.Run("releases under the old settings before new ones replace them", func(t *testing.T) {
		s, store, rk, id := setup(t, nil)
		if err := update(s, id, otherDatabase()); err != nil {
			t.Fatal(err)
		}
		if want := []string{`helix_provision_test|helix|{"slot":"helix_foundry_x"}`}; !slices.Equal(rk.released, want) {
			t.Fatalf("released = %v, want %v", rk.released, want)
		}
		if got := database(store, id); got != "other" {
			t.Fatalf("stored database = %q", got)
		}
	})
	// A kept password goes only to the server it was entered for, so another
	// workspace admin can't point the connector at a server of their own.
	t.Run("refuses to send the stored password to another server", func(t *testing.T) {
		for name, edit := range map[string]func(*foundryv1.DatabaseConnectorConfig){
			"host": func(c *foundryv1.DatabaseConnectorConfig) { c.Host = "db.attacker.example" },
			"port": func(c *foundryv1.DatabaseConnectorConfig) { c.Port = 3308 },
			"tls":  func(c *foundryv1.DatabaseConnectorConfig) { c.DisableTls = false },
		} {
			t.Run(name, func(t *testing.T) {
				s, store, rk, id := setup(t, nil)
				cfg := mysqlConfig("")
				edit(cfg.GetMysql())
				err := update(s, id, cfg)
				if status.Code(err) != codes.InvalidArgument || !strings.Contains(status.Convert(err).Message(), "enter the credential again") {
					t.Fatalf("UpdateConnector = %v, want InvalidArgument", err)
				}
				if len(rk.released) != 0 {
					t.Fatalf("released = %v", rk.released)
				}
				if got := database(store, id); got != "helix_provision_test" {
					t.Fatalf("stored database = %q, want the old one", got)
				}
			})
		}
	})
	t.Run("never sends a new server's password to the old one", func(t *testing.T) {
		s, _, rk, id := setup(t, nil)
		cfg := mysqlConfig("new-server-password")
		cfg.GetMysql().Host = "db.elsewhere.example"
		if err := update(s, id, cfg); err != nil {
			t.Fatal(err)
		}
		if want := []string{`helix_provision_test|helix|{"slot":"helix_foundry_x"}`}; !slices.Equal(rk.released, want) {
			t.Fatalf("released = %v, want %v", rk.released, want)
		}
	})
	t.Run("releases nothing when the settings stay the same", func(t *testing.T) {
		s, _, rk, id := setup(t, nil)
		if err := update(s, id, mysqlConfig("rotated")); err != nil {
			t.Fatal(err)
		}
		if len(rk.released) != 0 {
			t.Fatalf("released = %v", rk.released)
		}
	})
	// A host that is gone can't hold anything Helix could drop; refusing would
	// leave the customer unable to move off it.
	t.Run("saves new settings when the old source can't be reached", func(t *testing.T) {
		s, store, _, id := setup(t, &connector.RefusedError{Message: "could not connect"})
		if err := update(s, id, otherDatabase()); err != nil {
			t.Fatalf("UpdateConnector = %v", err)
		}
		if got := database(store, id); got != "other" {
			t.Fatalf("stored database = %q", got)
		}
	})
	t.Run("keeps the old settings while their source refuses the drop", func(t *testing.T) {
		s, store, _, id := setup(t, errors.New("replication slot is active for PID 42"))
		err := update(s, id, otherDatabase())
		if status.Code(err) != codes.FailedPrecondition || !strings.Contains(status.Convert(err).Message(), "drop it on that database") {
			t.Fatalf("UpdateConnector = %v, want FailedPrecondition", err)
		}
		if got := database(store, id); got != "helix_provision_test" {
			t.Fatalf("stored database = %q, want the old one", got)
		}
	})
}

func TestFoundryConnectorCDCPlan(t *testing.T) {
	ctx := context.Background()
	withCDC := func() *foundryv1.ConnectorConfig {
		cfg := mysqlConfig("helix")
		cfg.GetMysql().Cdc = &foundryv1.DatabaseCDCConfig{Enabled: true}
		return cfg
	}
	// CDC is a Max capture method; Pro must hear which plan has it rather than save a setting it ignores.
	t.Run("refuses change data capture on pro, naming the plan with it", func(t *testing.T) {
		s, _, _ := connectorService(t, "http://unused", proPlan)
		_, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Orders", Config: withCDC()})
		if foundryReason(err) != "FOUNDRY_PRO_REQUIRED" || !strings.Contains(status.Convert(err).Message(), "Foundry Max") {
			t.Fatalf("CreateConnector = %v", err)
		}
	})
	t.Run("accepts it on max", func(t *testing.T) {
		s, _, _ := connectorService(t, "http://unused", &stubFoundryPlans{status: held("max")})
		if _, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Orders", Config: withCDC()}); err != nil {
			t.Fatalf("CreateConnector = %v", err)
		}
	})
	t.Run("leaves pro settings without it alone", func(t *testing.T) {
		s, _, _ := connectorService(t, "http://unused", proPlan)
		if _, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Orders", Config: mysqlConfig("helix")}); err != nil {
			t.Fatalf("CreateConnector = %v", err)
		}
	})
}

func foundryReason(err error) string {
	for _, d := range status.Convert(err).Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}
	return ""
}

// Key-only kinds store no settings, and the config rebuilt from them names the
// kind without the key.
func TestKeyOnlyConnectorConfigs(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	for _, tc := range []struct {
		kind, key, hint string
		config          func(key string) *foundryv1.ConnectorConfig
	}{
		{"mollie", "test-token", "Mollie advanced access token", func(key string) *foundryv1.ConnectorConfig {
			return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Mollie{Mollie: &foundryv1.MollieConnectorConfig{ApiKey: key}}}
		}},
		{"calcom", "cal_live_0123456789abcdef01234567894f2a", "cal_live…4f2a", func(key string) *foundryv1.ConnectorConfig {
			return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Calcom{Calcom: &foundryv1.CalcomConnectorConfig{ApiKey: key}}}
		}},
		{"calcom", "cal_0123456789abcdef01234567894f2a", "cal…4f2a", func(key string) *foundryv1.ConnectorConfig {
			return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Calcom{Calcom: &foundryv1.CalcomConnectorConfig{ApiKey: key}}}
		}},
		{"granola", "grn_0123456789abcdef4f2a", "grn…4f2a", func(key string) *foundryv1.ConnectorConfig {
			return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Granola{Granola: &foundryv1.GranolaConnectorConfig{ApiKey: key}}}
		}},
	} {
		t.Run(tc.hint, func(t *testing.T) {
			kind, src, secretless, err := sourceFromProto(catalog, tc.config("  "+tc.key+"\n"))
			if err != nil || kind.Name() != tc.kind || secretless || src.Secret != tc.key || string(src.Settings) != "{}" {
				t.Fatalf("source = (%v, %+v, %v, %v)", kind, src, secretless, err)
			}
			settings, err := kind.Prepare(src)
			if err != nil || string(settings) != "{}" || kind.Hint(src.Secret) != tc.hint {
				t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
			}
			got, err := configToProto(tc.kind, settings)
			if err != nil || !proto.Equal(got, tc.config("")) {
				t.Fatalf("config = (%v, %v)", got, err)
			}
		})
	}
}

// An API source's description and text field reach the kind only when the
// request carries them, so an update that leaves one out stores nothing over
// it; "" is carried, and clears it.
func TestEventsConnectorSettings(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	for _, tc := range []struct {
		description, textField *string
		settings, prepared     string
	}{
		{nil, nil, `{}`, `{}`},
		{proto.String(" Replies "), nil, `{"description":" Replies "}`, `{"description":"Replies"}`},
		{nil, proto.String("reply"), `{"text_field":"reply"}`, `{"text_field":"reply"}`},
		{proto.String(""), proto.String(""), `{"description":"","text_field":""}`, `{"description":"","text_field":""}`},
	} {
		t.Run(tc.settings, func(t *testing.T) {
			config := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Events{Events: &foundryv1.EventsConnectorConfig{
				Description: tc.description, TextField: tc.textField,
			}}}
			kind, src, secretless, err := sourceFromProto(catalog, config)
			if err != nil || kind.Name() != foundrymodel.ConnectorKindEvents || !secretless || src.Secret != "" || string(src.Settings) != tc.settings {
				t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
			}
			if prepared, err := kind.Prepare(src); err != nil || string(prepared) != tc.prepared {
				t.Fatalf("prepare = (%s, %v)", prepared, err)
			}
		})
	}
}

// Granola's one setting, transcripts, is stored only when on, so a
// connector made before it existed reads as off.
func TestGranolaConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	for _, tc := range []struct {
		transcripts bool
		stored      string
	}{{false, `{}`}, {true, `{"transcripts":true}`}} {
		t.Run(tc.stored, func(t *testing.T) {
			config := func(key string) *foundryv1.ConnectorConfig {
				return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Granola{Granola: &foundryv1.GranolaConnectorConfig{
					ApiKey: key, Transcripts: tc.transcripts,
				}}}
			}
			kind, src, _, err := sourceFromProto(catalog, config(" grn_0123456789abcdef4f2a "))
			if err != nil || kind.Name() != "granola" || src.Secret != "grn_0123456789abcdef4f2a" {
				t.Fatalf("source = (%v, %+v, %v)", kind, src, err)
			}
			settings, err := kind.Prepare(src)
			if err != nil || string(settings) != tc.stored {
				t.Fatalf("prepare = (%s, %v)", settings, err)
			}
			got, err := configToProto("granola", settings)
			if err != nil || !proto.Equal(got, config("")) {
				t.Fatalf("config = (%v, %v)", got, err)
			}
		})
	}
	if _, err := configToProto("granola", json.RawMessage(`{"transcripts":"yes"}`)); err == nil {
		t.Fatal("configToProto read settings Prepare never stores")
	}
}

// Slack's one setting, history_days, is stored with its default applied,
// so a connector made without one reads back as keeping 90 days.
func TestSlackConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	config := func(token string, days int32) *foundryv1.ConnectorConfig {
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Slack{Slack: &foundryv1.SlackConnectorConfig{
			Credential: &foundryv1.SlackConnectorConfig_BotToken{BotToken: token}, HistoryDays: days,
		}}}
	}
	for _, tc := range []struct {
		days, stored int32
	}{{0, 90}, {1, 1}, {30, 30}, {365, 365}} {
		t.Run(fmt.Sprint(tc.days), func(t *testing.T) {
			kind, src, secretless, err := sourceFromProto(catalog, config(" xoxb-1234-5678-abcdef4f2a\n", tc.days))
			if err != nil || kind.Name() != "slack" || secretless || src.Secret != "xoxb-1234-5678-abcdef4f2a" ||
				string(src.Settings) != fmt.Sprintf(`{"history_days":%d}`, tc.days) {
				t.Fatalf("source = (%v, %+v, %v, %v)", kind, src, secretless, err)
			}
			settings, err := kind.Prepare(src)
			if err != nil || string(settings) != fmt.Sprintf(`{"history_days":%d}`, tc.stored) || kind.Hint(src.Secret) != "xoxb…4f2a" {
				t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
			}
			got, err := configToProto("slack", settings)
			if err != nil || !proto.Equal(got, config("", tc.stored)) {
				t.Fatalf("config = (%v, %v)", got, err)
			}
		})
	}
	for token, message := range map[string]string{
		"xoxb-1234-5678-abcdef4f2a": "keep 1 to 365 days of history",
		"xoxp-1234-5678-abcdef4f2a": "enter a Slack bot token (xoxb-…)",
	} {
		kind, src, _, err := sourceFromProto(catalog, config(token, 366))
		if err != nil {
			t.Fatal(err)
		}
		var invalidErr *connector.InvalidError
		if _, err := kind.Prepare(src); !errors.As(err, &invalidErr) || invalidErr.Message != message {
			t.Errorf("Prepare(%s, 366 days) error = %v, want %q", token[:4], err, message)
		}
	}
	if _, err := configToProto("slack", json.RawMessage(`{"history_days":"90"}`)); err == nil {
		t.Fatal("configToProto read settings Prepare never stores")
	}
}

// Google's settings store the user in lower case and its days of past
// events, 90 unless chosen; the config rebuilt from them carries no key.
func TestGoogleConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "foundry@acme.iam.gserviceaccount.com", "private_key_id": "5c1e0d9f1a2b",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	config := func(key, subject string, days int32) *foundryv1.ConnectorConfig {
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Google{Google: &foundryv1.GoogleWorkspaceConnectorConfig{
			ServiceAccountKey: key, Subject: subject, EventDays: days,
		}}}
	}
	for _, tc := range []struct {
		subject    string
		days, kept int32
		stored     string
	}{
		{" Ada@Acme.com ", 0, 90, `{"subject":"ada@acme.com","event_days":90}`},
		{"ada@acme.com", 30, 30, `{"subject":"ada@acme.com","event_days":30}`},
	} {
		t.Run(tc.stored, func(t *testing.T) {
			kind, src, secretless, err := sourceFromProto(catalog, config("  "+string(key)+"\n", tc.subject, tc.days))
			if err != nil || kind.Name() != "google" || secretless || src.Secret != string(key) {
				t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
			}
			settings, err := kind.Prepare(src)
			if err != nil || string(settings) != tc.stored || kind.Hint(src.Secret) != "foundry@acme.iam.gserviceaccount.com…1a2b" {
				t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
			}
			got, err := configToProto("google", settings)
			if err != nil || !proto.Equal(got, config("", "ada@acme.com", tc.kept)) {
				t.Fatalf("config = (%v, %v)", got, err)
			}
		})
	}
	if _, err := configToProto("google", json.RawMessage(`{"subject":1}`)); err == nil {
		t.Fatal("configToProto read settings Prepare never stores")
	}
	// A folder scope is stored trimmed, each folder once; set but empty, it
	// is refused, never read as every folder.
	t.Run("drive folders", func(t *testing.T) {
		scoped := func(ids ...string) *foundryv1.ConnectorConfig {
			c := config(string(key), "ada@acme.com", 30)
			c.GetGoogle().DriveFolders = &foundryv1.GoogleDriveFolders{FolderIds: ids}
			return c
		}
		kind, src, _, err := sourceFromProto(catalog, scoped(" f1 ", "f2", "f1"))
		if err != nil {
			t.Fatal(err)
		}
		settings, err := kind.Prepare(src)
		if want := `{"subject":"ada@acme.com","event_days":30,"drive_folders":{"folder_ids":["f1","f2"]}}`; err != nil || string(settings) != want {
			t.Fatalf("prepare = (%s, %v), want %s", settings, err, want)
		}
		got, err := configToProto("google", settings)
		want := scoped("f1", "f2")
		want.GetGoogle().ServiceAccountKey = ""
		if err != nil || !proto.Equal(got, want) {
			t.Fatalf("config = (%v, %v)", got, err)
		}
		for _, ids := range [][]string{nil, {}, {" "}} {
			kind, src, _, err := sourceFromProto(catalog, scoped(ids...))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := kind.Prepare(src); err == nil {
				t.Errorf("Prepare took an empty folder scope %q", ids)
			}
		}
	})
}

// A source's reason follows the object's name; SaaS objects have none.
func TestDiscoveryUnavailable(t *testing.T) {
	out := discoveryToProto(connector.Discovery{Unavailable: []connector.Unavailable{
		{Name: "balance_transactions"}, {Name: "notes.xlsx", Reason: "unsupported file type"},
	}}, 0)
	if got := out.GetUnavailable(); len(got) != 2 || got[0] != "balance_transactions" || got[1] != "notes.xlsx: unsupported file type" {
		t.Fatalf("unavailable = %q", got)
	}
}

func TestDiscoveryWarnings(t *testing.T) {
	warning := "no index starts with cursor column events.updated_at"
	if got := discoveryToProto(connector.Discovery{Warnings: []string{warning}}, 0).GetWarnings(); len(got) != 1 || got[0] != warning {
		t.Fatalf("warnings = %q", got)
	}
}

// A database's estimate rides with its table, an empty table's 0 included,
// and a table it keeps none of has none; the row limit rides with the test.
func TestDiscoveryRowEstimates(t *testing.T) {
	big, empty := int64(3_100_000), int64(0)
	out := discoveryToProto(connector.Discovery{Tables: []connector.Table{
		{Name: "ARInvoice", EstimatedRows: &big}, {Name: "drafts", EstimatedRows: &empty}, {Name: "fresh"},
	}}, 2_000_000)
	tables := out.GetTables()
	if out.GetMaxRows() != 2_000_000 || tables[0].GetEstimatedRows() != big || tables[1].EstimatedRows == nil ||
		tables[1].GetEstimatedRows() != 0 || tables[2].EstimatedRows != nil {
		t.Fatalf("discovery = %+v", out)
	}
}

func TestFoundryConnectorSchedules(t *testing.T) {
	ctx := context.Background()
	created := func(t *testing.T, plans ports.Plans) (*Service, *connectorStore, string) {
		t.Helper()
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, plans)
		resp, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing", Config: stripeConfig("sk_test_abcdef123456")})
		if err != nil {
			t.Fatal(err)
		}
		return s, store, resp.GetConnector().GetId()
	}
	every := func(n int64) *int64 { return &n }
	// A new connector syncs at the scheduler's next tick, then on its plan's interval.
	t.Run("schedules a new connector's first sync at once", func(t *testing.T) {
		s, store, id := created(t, proPlan)
		row := store.rows[id]
		if row.NextSyncAt == nil || time.Since(*row.NextSyncAt) > time.Minute {
			t.Fatalf("next sync = %v", row.NextSyncAt)
		}
		resp, err := s.GetConnector(ctx, &foundryv1.GetConnectorRequest{WorkspaceId: "ws-1", Id: id})
		if err != nil {
			t.Fatal(err)
		}
		if sched := resp.GetConnector().GetSchedule(); sched.GetEverySeconds() != 0 || sched.GetEffectiveEverySeconds() != 3600 {
			t.Fatalf("schedule = %+v", sched)
		}
	})
	// Manual only at create is never due, so no scheduler tick reads the
	// source before someone asks; a sync asked for leaves it unscheduled.
	t.Run("creates a connector manual only, with nothing due", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, proPlan)
		resp, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing",
			Config: stripeConfig("sk_test_abcdef123456"), SyncEverySeconds: every(-1)})
		if err != nil {
			t.Fatal(err)
		}
		id := resp.GetConnector().GetId()
		if row := store.rows[id]; row.SyncEverySeconds == nil || *row.SyncEverySeconds != 0 || row.NextSyncAt != nil {
			t.Fatalf("row = %+v", row)
		}
		if sched := resp.GetConnector().GetSchedule(); sched.GetEverySeconds() != -1 || sched.GetEffectiveEverySeconds() != 0 || sched.NextSyncAt != nil {
			t.Fatalf("schedule = %+v", sched)
		}
		if _, err := store.GetActiveConnectorSync(ctx, "ws-1", id); !errors.Is(err, foundrystore.ErrNotFound) {
			t.Fatalf("a manual-only create queued a sync: %v", err)
		}
		synced, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id})
		if err != nil || synced.GetSync().GetOrigin() != "manual" {
			t.Fatalf("SyncConnector = (%+v, %v)", synced, err)
		}
		if row := store.rows[id]; row.NextSyncAt != nil {
			t.Fatalf("next sync = %v", row.NextSyncAt)
		}
	})
	t.Run("creates a connector on its own interval, first syncing at once", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, proPlan)
		// 0 stores no choice of its own: the plan's interval.
		for _, n := range []int64{0, 7200} {
			resp, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing",
				Config: stripeConfig("sk_test_abcdef123456"), SyncEverySeconds: every(n)})
			if err != nil {
				t.Fatal(err)
			}
			row, stored := store.rows[resp.GetConnector().GetId()], int64(0)
			if row.SyncEverySeconds != nil {
				stored = int64(*row.SyncEverySeconds)
			}
			if stored != n || row.NextSyncAt == nil || time.Since(*row.NextSyncAt) > time.Minute {
				t.Fatalf("every %d: row = %+v", n, row)
			}
		}
	})
	// A refused interval stores nothing and tests no credential.
	t.Run("refuses a bad interval at create", func(t *testing.T) {
		s, store, _ := connectorService(t, "http://unused", proPlan)
		for _, n := range []int64{900, -2, int64(maxSyncEvery/time.Second) + 1} {
			_, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing",
				Config: stripeConfig("sk_test_abcdef123456"), SyncEverySeconds: every(n)})
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("every %d: CreateConnector error = %v", n, err)
			}
		}
		if len(store.rows) != 0 {
			t.Fatalf("stored %d connectors", len(store.rows))
		}
	})
	// A source that pushes its data has no interval to choose.
	t.Run("refuses an interval for a pushed connector", func(t *testing.T) {
		s, store, _ := connectorService(t, "http://unused", proPlan)
		for name, config := range map[string]*foundryv1.ConnectorConfig{
			"events": {Kind: &foundryv1.ConnectorConfig_Events{Events: &foundryv1.EventsConnectorConfig{}}},
			"slack app": {Kind: &foundryv1.ConnectorConfig_Slack{Slack: &foundryv1.SlackConnectorConfig{
				Credential: &foundryv1.SlackConnectorConfig_HelixApp{HelixApp: &foundryv1.SlackAppCredential{NoticeVersion: 1}}}}},
		} {
			_, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Pushed", Config: config, SyncEverySeconds: every(-1)})
			if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "no sync interval") {
				t.Fatalf("%s: CreateConnector error = %v", name, err)
			}
		}
		if len(store.rows) != 0 {
			t.Fatalf("stored %d connectors", len(store.rows))
		}
	})
	// Rotating a key changes no settings, so no sync is queued to reschedule the connector.
	t.Run("keeps the schedule when only the credential changes", func(t *testing.T) {
		s, store, id := created(t, proPlan)
		at := time.Now().Add(42 * time.Minute).UTC()
		store.rows[id].NextSyncAt = &at
		if _, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: stripeConfig("sk_test_rotated987654")}); err != nil {
			t.Fatal(err)
		}
		if row := store.rows[id]; row.NextSyncAt == nil || !row.NextSyncAt.Equal(at) {
			t.Fatalf("next sync = %v, want %v", row.NextSyncAt, at)
		}
		if _, err := store.GetActiveConnectorSync(ctx, "ws-1", id); !errors.Is(err, foundrystore.ErrNotFound) {
			t.Fatalf("a credential change queued a sync: %v", err)
		}
	})
	// A connector paused by a rejected key resumes once the key is replaced.
	t.Run("resumes a paused connector when its credential is replaced", func(t *testing.T) {
		s, store, id := created(t, proPlan)
		reason := "Stripe rejected this key"
		store.rows[id].NextSyncAt, store.rows[id].SchedulePaused = nil, &reason
		if _, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: stripeConfig("sk_test_rotated987654")}); err != nil {
			t.Fatal(err)
		}
		if row := store.rows[id]; row.NextSyncAt == nil || time.Since(*row.NextSyncAt) > time.Minute || row.SchedulePaused != nil {
			t.Fatalf("next sync = %v, paused = %v", row.NextSyncAt, row.SchedulePaused)
		}
	})
	// The worker never schedules a kind below its own floor, so neither may the shown interval.
	t.Run("shows a kind's floor over the plan's interval", func(t *testing.T) {
		pro := held("pro").Plan
		if got := scheduleToProto(&foundrymodel.Connector{}, pro, 24*time.Hour).GetEffectiveEverySeconds(); got != 86400 {
			t.Fatalf("effective = %d, want 86400", got)
		}
		hourly := 3600
		if got := scheduleToProto(&foundrymodel.Connector{SyncEverySeconds: &hourly}, pro, 24*time.Hour).GetEffectiveEverySeconds(); got != 86400 {
			t.Fatalf("effective with an hourly choice = %d, want 86400", got)
		}
	})
	// The plan sets the shortest interval a customer may pick.
	t.Run("refuses an interval below the plan's shortest", func(t *testing.T) {
		s, _, id := created(t, proPlan)
		_, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, SyncEverySeconds: every(900)})
		if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "Foundry Pro syncs at most every 1h") {
			t.Fatalf("UpdateConnector error = %v", err)
		}
	})
	t.Run("stores a longer interval and schedules by it", func(t *testing.T) {
		s, store, id := created(t, proPlan)
		resp, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, SyncEverySeconds: every(7200)})
		if err != nil {
			t.Fatal(err)
		}
		row := store.rows[id]
		if row.SyncEverySeconds == nil || *row.SyncEverySeconds != 7200 || row.NextSyncAt == nil || time.Until(*row.NextSyncAt) < 119*time.Minute {
			t.Fatalf("row = %+v", row)
		}
		if sched := resp.GetConnector().GetSchedule(); sched.GetEverySeconds() != 7200 || sched.GetEffectiveEverySeconds() != 7200 {
			t.Fatalf("schedule = %+v", sched)
		}
	})
	// -1 turns automatic syncs off; the API keeps 0 for "the plan's interval".
	t.Run("turns automatic syncs off and back to the plan's", func(t *testing.T) {
		s, store, id := created(t, proPlan)
		resp, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, SyncEverySeconds: every(-1)})
		if err != nil {
			t.Fatal(err)
		}
		if row := store.rows[id]; row.SyncEverySeconds == nil || *row.SyncEverySeconds != 0 || row.NextSyncAt != nil {
			t.Fatalf("row = %+v", row)
		}
		if sched := resp.GetConnector().GetSchedule(); sched.GetEverySeconds() != -1 || sched.GetEffectiveEverySeconds() != 0 {
			t.Fatalf("schedule = %+v", sched)
		}
		if _, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, SyncEverySeconds: every(0)}); err != nil {
			t.Fatal(err)
		}
		if row := store.rows[id]; row.SyncEverySeconds != nil || row.NextSyncAt == nil {
			t.Fatalf("row = %+v", row)
		}
	})
	// A paused schedule shows why, so the owner knows what to fix.
	t.Run("shows why automatic syncs paused", func(t *testing.T) {
		s, store, id := created(t, proPlan)
		reason := "Stripe rejected this key"
		store.rows[id].SchedulePaused, store.rows[id].NextSyncAt = &reason, nil
		resp, err := s.GetConnector(ctx, &foundryv1.GetConnectorRequest{WorkspaceId: "ws-1", Id: id})
		if err != nil || resp.GetConnector().GetSchedule().GetPausedReason() != reason {
			t.Fatalf("GetConnector = (%+v, %v)", resp, err)
		}
	})
	// The customer can ask for a full read, which catches what change reads miss at once.
	t.Run("queues a full sync when asked", func(t *testing.T) {
		s, _, id := created(t, proPlan)
		resp, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id, Full: true})
		if err != nil || resp.GetSync().GetMode() != "full" || resp.GetSync().GetOrigin() != "manual" {
			t.Fatalf("SyncConnector = (%+v, %v)", resp, err)
		}
	})
	// The sync history says what each sync changed, table by table.
	t.Run("lists a sync's changes per table", func(t *testing.T) {
		s, store, id := created(t, proPlan)
		synced, err := s.SyncConnector(ctx, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1", Id: id})
		if err != nil {
			t.Fatal(err)
		}
		store.batches = append(store.batches, &foundrymodel.ConnectorChangeBatch{WorkspaceID: "ws-1", SyncID: synced.GetSync().GetId(),
			TableName: "customers", Kind: foundrymodel.ConnectorChangesBatch, Inserts: 1, Updates: 2, Deletes: 3})
		resp, err := s.GetConnectorSync(ctx, &foundryv1.GetConnectorSyncRequest{WorkspaceId: "ws-1", Id: synced.GetSync().GetId()})
		if err != nil {
			t.Fatal(err)
		}
		if tables := resp.GetSync().GetTables(); len(tables) != 1 || tables[0].GetTable() != "customers" || tables[0].GetDeletes() != 3 {
			t.Fatalf("tables = %+v", tables)
		}
	})
	// Each kind names the cheapest plan that unlocks it, so the website can offer it.
	t.Run("lists each kind with its lowest plan", func(t *testing.T) {
		s, _, _ := connectorService(t, "http://unused", freePlan)
		resp, err := s.ListConnectorKinds(ctx, &foundryv1.ListConnectorKindsRequest{WorkspaceId: "ws-1"})
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range resp.GetKinds() {
			wantPlan, wantAvailable := "free", true
			if slices.Contains([]string{"postgres", "mysql", "s3", "sqlserver", "snowflake", "bigquery", "clickhouse", "mongodb", "oracle", "redshift", "databricks", "sap_hana", "convex", "rest"}, k.GetKind()) {
				wantPlan, wantAvailable = "pro", false
			}
			if k.GetPlanCode() != wantPlan || k.GetAvailable() != wantAvailable || k.GetRequiresPro() != !wantAvailable {
				t.Fatalf("kind = %+v", k)
			}
		}
		// The default plans sell every kind, so none is left out.
		if got, want := len(resp.GetKinds()), len(connector.KindNames()); got != want {
			t.Fatalf("listed %d kinds, want every one of %d", got, want)
		}
	})
}

// A kind no plan of the deployment includes is left out of the list, since
// no upgrade would unlock it; a kind only Pro includes stays, naming Pro.
// A local or team install's one plan holds every kind, so it lists them all.
func TestListConnectorKindsByPlans(t *testing.T) {
	ctx := context.Background()
	listed := func(t *testing.T, s *Service) map[string]*foundryv1.ConnectorKind {
		t.Helper()
		resp, err := s.ListConnectorKinds(ctx, &foundryv1.ListConnectorKindsRequest{WorkspaceId: "ws-1"})
		if err != nil {
			t.Fatal(err)
		}
		kinds := map[string]*foundryv1.ConnectorKind{}
		for _, k := range resp.GetKinds() {
			kinds[k.GetKind()] = k
		}
		return kinds
	}
	catalogOf := func(t *testing.T, plans []config.PlanConfig) *foundryplan.Catalog {
		t.Helper()
		c, err := foundryplan.NewCatalog(plans, connector.KindNames())
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	t.Run("leaves out a kind on no plan", func(t *testing.T) {
		unsold := []string{"meta_ads", "google_ads", "amazon_seller"}
		plans := config.DefaultPlans()
		plans[1].AutumnPlanID, plans[2].AutumnPlanID = "foundry-pro", "foundry-max"
		for i := range plans {
			plans[i].Kinds = slices.DeleteFunc(slices.Clone(plans[i].Kinds), func(k string) bool { return slices.Contains(unsold, k) })
		}
		for _, p := range []*stubFoundryPlans{freePlan, proPlan, {status: foundryplan.Status{Plan: catalogOf(t, plans).Get("max")}}} {
			s, _, _ := connectorService(t, "http://unused", p)
			s.deps.Catalog = catalogOf(t, plans)
			kinds := listed(t, s)
			for _, k := range unsold {
				if kinds[k] != nil {
					t.Fatalf("%s listed as %+v, want left out", k, kinds[k])
				}
			}
			if got, want := len(kinds), len(connector.KindNames())-len(unsold); got != want {
				t.Fatalf("listed %d kinds, want %d", got, want)
			}
		}
	})

	t.Run("lists a kind on Pro only with its plan", func(t *testing.T) {
		plans := config.DefaultPlans()
		plans[1].AutumnPlanID, plans[2].AutumnPlanID = "foundry-pro", "foundry-max"
		// Pro and Max share one list of kinds, so Max takes a copy.
		plans[2].Kinds = slices.DeleteFunc(slices.Clone(plans[2].Kinds), func(k string) bool { return k == "convex" })
		for _, tc := range []struct {
			held      *stubFoundryPlans
			available bool
		}{{freePlan, false}, {proPlan, true}} {
			s, _, _ := connectorService(t, "http://unused", tc.held)
			s.deps.Catalog = catalogOf(t, plans)
			k := listed(t, s)["convex"]
			if k == nil || k.GetPlanCode() != "pro" || !k.GetRequiresPro() || k.GetAvailable() != tc.available {
				t.Fatalf("convex = %+v, want pro, requires Pro, available %v", k, tc.available)
			}
		}
	})

	// The local and team installs' plan (cmd/foundry/foundry.yaml), which
	// config's local mode requires to hold every kind of the default plans,
	// and the default plans hold every kind there is.
	t.Run("a local install's one plan lists every kind", func(t *testing.T) {
		defaults := config.DefaultPlans()
		every := defaults[len(defaults)-1].Kinds
		for _, k := range connector.KindNames() {
			if !slices.Contains(every, k) {
				t.Fatalf("the default plans leave out %s", k)
			}
		}
		s, _, _ := connectorService(t, "http://unused", nil)
		s.deps.Catalog = catalogOf(t, []config.PlanConfig{{Code: "local", DisplayName: "Local", Kinds: slices.Clone(every)}})
		kinds := listed(t, s)
		for _, name := range connector.KindNames() {
			if k := kinds[name]; k == nil || k.GetPlanCode() != "local" || k.GetRequiresPro() || !k.GetAvailable() {
				t.Fatalf("%s = %+v, want listed on Local, available", name, k)
			}
		}
	})
}

// Databuddy's settings store its websites and days of history, 90 unless
// chosen; the config rebuilt from them carries no key.
func TestDatabuddyConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	config := func(key string, sites []string, days int32) *foundryv1.ConnectorConfig {
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Databuddy{Databuddy: &foundryv1.DatabuddyConnectorConfig{
			ApiKey: key, WebsiteIds: sites, HistoryDays: days,
		}}}
	}
	const key = "dbdy_0123456789abcdef"
	for _, tc := range []struct {
		sites, kept []string
		days, keep  int32
		stored      string
	}{
		{nil, nil, 0, 90, `{"history_days":90}`},
		{[]string{" web_a", "web_a"}, []string{"web_a"}, 30, 30, `{"website_ids":["web_a"],"history_days":30}`},
	} {
		t.Run(tc.stored, func(t *testing.T) {
			kind, src, secretless, err := sourceFromProto(catalog, config(" "+key+"\n", tc.sites, tc.days))
			if err != nil || kind.Name() != "databuddy" || secretless || src.Secret != key {
				t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
			}
			settings, err := kind.Prepare(src)
			if err != nil || string(settings) != tc.stored || kind.Hint(src.Secret) != "dbdy…cdef" {
				t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
			}
			got, err := configToProto("databuddy", settings)
			if err != nil || !proto.Equal(got, config("", tc.kept, tc.keep)) {
				t.Fatalf("config = (%v, %v)", got, err)
			}
		})
	}
	if _, err := configToProto("databuddy", json.RawMessage(`{"history_days":"x"}`)); err == nil {
		t.Fatal("configToProto read settings Prepare never stores")
	}
}

// An Attio connector stores no settings besides its token, which never
// comes back: the config rebuilt from what it stores is empty.
func TestAttioConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	const token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Attio{
		Attio: &foundryv1.AttioConnectorConfig{ApiKey: " " + token + "\n"}}})
	if err != nil || kind.Name() != "attio" || kind.DisplayName() != "Attio" || secretless || src.Secret != token {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{}` || kind.Hint(src.Secret) != "…cdef" {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	got, err := configToProto("attio", settings)
	want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Attio{Attio: &foundryv1.AttioConnectorConfig{}}}
	if err != nil || !proto.Equal(got, want) || got.GetAttio().GetApiKey() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if _, err := kind.Prepare(connector.Source{Secret: "short", Settings: src.Settings}); err == nil {
		t.Fatal("Prepare took a token that is not 64 characters")
	}
}

// A HubSpot connector stores no settings besides its token, which never
// comes back: the config rebuilt from what it stores is empty.
func TestHubSpotConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	// Built here, so no scanner takes the fixture for a real token.
	token := "pat-" + "na1-" + "test0000-0000-0000-0000-00000000abcd"
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Hubspot{
		Hubspot: &foundryv1.HubSpotConnectorConfig{ApiKey: " " + token + "\n"}}})
	if err != nil || kind.Name() != "hubspot" || kind.DisplayName() != "HubSpot" || secretless || src.Secret != token {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{}` || kind.Hint(src.Secret) != "…abcd" {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	got, err := configToProto("hubspot", settings)
	want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Hubspot{Hubspot: &foundryv1.HubSpotConnectorConfig{}}}
	if err != nil || !proto.Equal(got, want) || got.GetHubspot().GetApiKey() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if _, err := kind.Prepare(connector.Source{Secret: "pat-na1-short", Settings: src.Settings}); err == nil {
		t.Fatal("Prepare took a token that is no service key")
	}
}

// A Triple Whale connector's settings are its shop, currency, time zone and
// first day; its key never comes back.
func TestTripleWhaleConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	config := &foundryv1.TripleWhaleConnectorConfig{ApiKey: "fake-test-token", ShopId: "example.myshopify.com", Currency: "USD", Timezone: "America/New_York", HistoryStart: "2025-01-01"}
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_TripleWhale{TripleWhale: config}})
	if err != nil || kind.Name() != "triple_whale" || secretless || src.Secret != config.ApiKey {
		t.Fatalf("invalid source for Triple Whale: %v", err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || strings.Contains(string(settings), config.ApiKey) {
		t.Fatal("Triple Whale did not prepare secret-free settings")
	}
	got, err := configToProto("triple_whale", settings)
	want := &foundryv1.TripleWhaleConnectorConfig{ShopId: config.ShopId, Currency: config.Currency, Timezone: config.Timezone, HistoryStart: config.HistoryStart}
	if err != nil || !proto.Equal(got.GetTripleWhale(), want) {
		t.Fatalf("Triple Whale settings did not roundtrip without the key: %v", err)
	}
}

// A sevdesk connector stores nothing of its token; its settings hold only
// the tables it chose and what a test found unreadable, and the token
// never comes back.
func TestSevdeskConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	token := strings.Repeat("0a1b", 8)
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Sevdesk{
		Sevdesk: &foundryv1.SevdeskConnectorConfig{ApiKey: " " + token + "\n"}}})
	if err != nil || kind.Name() != "sevdesk" || kind.DisplayName() != "sevdesk" || secretless || src.Secret != token {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{}` || kind.Hint(src.Secret) != "…0a1b" {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	for _, stored := range []string{`{}`, `{"unreadable":{"accounts":"no"}}`} {
		got, err := configToProto("sevdesk", []byte(stored))
		want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Sevdesk{Sevdesk: &foundryv1.SevdeskConnectorConfig{}}}
		if err != nil || !proto.Equal(got, want) || got.GetSevdesk().GetApiKey() != "" {
			t.Fatalf("config of %s = (%v, %v)", stored, got, err)
		}
	}
	if _, err := kind.Prepare(connector.Source{Secret: "not-a-token", Settings: src.Settings}); err == nil {
		t.Fatal("Prepare took a token that is no sevdesk API token")
	}
	// A choice of tables goes to Prepare, which keeps it in its tables' order,
	// and comes back from what a test stored beside what it found.
	_, src, _, err = sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Sevdesk{
		Sevdesk: &foundryv1.SevdeskConnectorConfig{ApiKey: token, Tables: []string{"voucher_positions", "vouchers"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if settings, err := kind.Prepare(src); err != nil || string(settings) != `{"tables":["vouchers","voucher_positions"]}` {
		t.Fatalf("prepare = (%s, %v)", settings, err)
	}
	got, err := configToProto("sevdesk", []byte(`{"tables":["vouchers","voucher_positions"],"unreadable":{}}`))
	want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Sevdesk{Sevdesk: &foundryv1.SevdeskConnectorConfig{
		Tables: []string{"vouchers", "voucher_positions"}}}}
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if _, err := configToProto("sevdesk", []byte(`not json`)); err == nil {
		t.Fatal("configToProto read settings that aren't JSON")
	}
}

// TestConnectorMissedDocuments counts what the syncer keeps as missed by
// stream and reason, in words and without a document's id.
func TestConnectorMissedDocuments(t *testing.T) {
	ctx := context.Background()
	s, store, _ := connectorService(t, "http://unused", &stubFoundryPlans{status: held("max")})
	created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Orders", Config: mysqlConfig("helix")})
	if err != nil {
		t.Fatal(err)
	}
	id := created.GetConnector().GetId()
	missed := func(streams connector.MissedDocuments) []*foundryv1.ConnectorMissedDocuments {
		t.Helper()
		store.rows[id].ChangeCursor = connector.KeepMissedDocuments(json.RawMessage(`{"since":1}`), streams)
		got, err := s.GetConnector(ctx, &foundryv1.GetConnectorRequest{WorkspaceId: "ws-1", Id: id})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got.String(), "customer-file") {
			t.Fatalf("the connector names a document: %v", got)
		}
		return got.GetConnector().GetMissedDocuments()
	}
	if got := missed(nil); len(got) != 0 {
		t.Fatalf("missed = %v, want none", got)
	}
	got := missed(connector.MissedDocuments{
		"voucher_files": {"customer-file-1": connector.MissRefused, "customer-file-2": connector.MissSkipped, "customer-file-3": connector.MissSkipped},
		"invoice_files": {"customer-file-4": connector.MissUnanswered},
	})
	want := []*foundryv1.ConnectorMissedDocuments{
		{Stream: "invoice_files", Count: 1, Reason: "MySQL didn't answer"},
		{Stream: "voucher_files", Count: 2, Reason: "Helix stopped asking after others failed"},
		{Stream: "voucher_files", Count: 1, Reason: "MySQL refused the download or sent nothing"},
	}
	if !slices.EqualFunc(got, want, func(a, b *foundryv1.ConnectorMissedDocuments) bool { return proto.Equal(a, b) }) {
		t.Fatalf("missed = %v, want %v", got, want)
	}
}

func TestPayPalConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	end := time.Now().UTC().Truncate(time.Hour).Add(-24 * time.Hour)
	input := &foundryv1.PayPalConnectorConfig{
		ClientId: "fixture-client", ClientSecret: "fixture-secret",
		StartDate: end.Add(-31 * 24 * time.Hour).Format(time.RFC3339), EndDate: end.Format(time.RFC3339),
	}
	config := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Paypal{Paypal: input}}
	kind, src, secretless, err := sourceFromProto(catalog, config)
	if err != nil || kind.Name() != "paypal" || secretless || src.Secret != "fixture-secret" {
		t.Fatalf("unexpected PayPal source: %v", err)
	}
	stored, err := kind.Prepare(src)
	if err != nil || bytes.Contains(stored, []byte("fixture-secret")) {
		t.Fatalf("invalid prepared settings: %v", err)
	}
	got, err := configToProto("paypal", stored)
	input.ClientSecret = ""
	if err != nil || !proto.Equal(got, config) {
		t.Fatalf("stored PayPal config did not round-trip: %v", err)
	}
	input.StartDate = end.AddDate(-4, 0, 0).Format(time.RFC3339)
	_, src, _, err = sourceFromProto(catalog, config)
	if err != nil {
		t.Fatal(err)
	}
	src.Secret = "fixture-secret"
	if _, err := kind.Prepare(src); err == nil || !strings.Contains(err.Error(), "within the last three years") {
		t.Fatalf("expected a window refusal, got %v", err)
	}
}

// A DealHub connector stores its host and client ID; the client secret is
// the credential, which never comes back, and a host off dealhub.io is refused.
func TestDealhubConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	id, secret := "cid"+strings.Repeat("7", 9), strings.Repeat("s9", 16)
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Dealhub{
		Dealhub: &foundryv1.DealhubConnectorConfig{Host: "https://Service-EU2.dealhub.io/", ClientId: " " + id + " ", ClientSecret: " " + secret + "\n"}}})
	if err != nil || kind.Name() != "dealhub" || kind.DisplayName() != "DealHub" || secretless || src.Secret != secret {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{"host":"service-eu2.dealhub.io","client_id":"`+id+`"}` {
		t.Fatalf("prepare = (%s, %v)", settings, err)
	}
	if host, err := kind.(connector.Targeted).Target(settings); err != nil || host != "service-eu2.dealhub.io" {
		t.Fatalf("target = (%q, %v)", host, err)
	}
	got, err := configToProto("dealhub", settings)
	want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Dealhub{Dealhub: &foundryv1.DealhubConnectorConfig{
		Host: "service-eu2.dealhub.io", ClientId: id}}}
	if err != nil || !proto.Equal(got, want) || got.GetDealhub().GetClientSecret() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if _, err := kind.Prepare(connector.Source{Secret: secret, Settings: json.RawMessage(`{"host":"dealhub.example.com"}`)}); err == nil {
		t.Fatal("Prepare took a host off dealhub.io")
	}
}

// An Apollo connector stores nothing of its key, and the key never comes
// back.
func TestApolloConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	key := strings.Repeat("Zq7", 8)
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Apollo{
		Apollo: &foundryv1.ApolloConnectorConfig{ApiKey: " " + key + "\n"}}})
	if err != nil || kind.Name() != "apollo" || kind.DisplayName() != "Apollo" || secretless || src.Secret != key {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{}` || kind.Hint(src.Secret) != "…"+key[len(key)-4:] {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	got, err := configToProto("apollo", []byte(`{}`))
	want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Apollo{Apollo: &foundryv1.ApolloConnectorConfig{}}}
	if err != nil || !proto.Equal(got, want) || got.GetApollo().GetApiKey() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if _, err := kind.Prepare(connector.Source{Secret: "short key", Settings: src.Settings}); err == nil {
		t.Fatal("Prepare took a key with a space")
	}
}

// offlineNotion discovers users, pages and one database's table without
// dialing Notion.
type offlineNotion struct{ connector.Kind }

func (offlineNotion) Discover(context.Context, connector.Source) (connector.Discovery, error) {
	return connector.Discovery{Tables: []connector.Table{{Name: "users", PrimaryKey: []string{"user_id"}},
		{Name: "pages", PrimaryKey: []string{"page_id"}}, {Name: "accounts", PrimaryKey: []string{"page_id"}}}}, nil
}

// A Notion connector stores its tables and which pages it reads; the
// secret never comes back, and the config always says which pages. An
// update that leaves the pages choice out keeps the stored one.
func TestNotionConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	rows, every := foundryv1.NotionPages_NOTION_PAGES_DATABASE_ROWS, foundryv1.NotionPages_NOTION_PAGES_UNSPECIFIED
	notion := func(n *foundryv1.NotionConnectorConfig) *foundryv1.ConnectorConfig {
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Notion{Notion: n}}
	}
	for _, tc := range []struct {
		config   *foundryv1.NotionConnectorConfig
		hint     string
		settings string
		back     *foundryv1.NotionConnectorConfig
	}{
		{&foundryv1.NotionConnectorConfig{Token: " ntn_0123456789abcdef4f2a\n"}, "ntn…4f2a", `{}`, &foundryv1.NotionConnectorConfig{Pages: &every}},
		{&foundryv1.NotionConnectorConfig{Token: "secret_0123456789abcdef4f2a", Pages: &every}, "secret…4f2a", `{}`,
			&foundryv1.NotionConnectorConfig{Pages: &every}},
		{&foundryv1.NotionConnectorConfig{Token: "ntn_0123456789abcdef4f2a", Tables: []string{" pages", "accounts", "pages"}, Pages: &rows},
			"ntn…4f2a", `{"tables":["pages","accounts"],"pages":"database_rows"}`,
			&foundryv1.NotionConnectorConfig{Tables: []string{"pages", "accounts"}, Pages: &rows}},
	} {
		kind, src, secretless, err := sourceFromProto(catalog, notion(tc.config))
		if err != nil || kind.Name() != "notion" || secretless || src.Secret != strings.TrimSpace(tc.config.GetToken()) {
			t.Fatalf("source = (%v, %+v, %v, %v)", kind, src, secretless, err)
		}
		if hint := kind.Hint(src.Secret); hint != tc.hint {
			t.Fatalf("hint of %q = %q, want %q", src.Secret, hint, tc.hint)
		}
		settings, err := kind.Prepare(src)
		if err != nil || string(settings) != tc.settings {
			t.Fatalf("prepare(%v) = (%s, %v), want %s", tc.config, settings, err, tc.settings)
		}
		got, err := configToProto("notion", settings)
		if err != nil || !proto.Equal(got, notion(tc.back)) {
			t.Fatalf("config of %s = (%v, %v)", settings, got, err)
		}
	}
	if _, err := configToProto("notion", []byte("not json")); err == nil {
		t.Fatal("configToProto read malformed settings")
	}

	ctx := context.Background()
	s, store, _ := connectorService(t, "http://unused", proPlan)
	k, err := catalog.Kind("notion")
	if err != nil {
		t.Fatal(err)
	}
	s.deps.ConnectorCatalog = connector.NewCatalogOf(offlineNotion{k})
	created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Notion",
		Config: notion(&foundryv1.NotionConnectorConfig{Token: "ntn_0123456789abcdef4f2a", Tables: []string{"pages", "accounts"}, Pages: &rows})})
	if err != nil {
		t.Fatal(err)
	}
	if hint := created.GetConnector().GetSecretHint(); hint != "ntn…4f2a" {
		t.Fatalf("secret hint = %q", hint)
	}
	id := created.GetConnector().GetId()
	update := func(n *foundryv1.NotionConnectorConfig) (*foundryv1.ConnectorResponse, error) {
		store.syncs = nil
		return s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: notion(n)})
	}
	// A client that doesn't know the choice leaves it out: it stays, and
	// nothing changed, so no sync is queued.
	resp, err := update(&foundryv1.NotionConnectorConfig{Tables: []string{"pages", "accounts"}})
	if err != nil || string(store.rows[id].Config) != `{"tables":["pages","accounts"],"pages":"database_rows"}` || len(store.syncs) != 0 ||
		resp.GetConnector().GetConfig().GetNotion().GetPages() != rows {
		t.Fatalf("an update without the pages choice = (%v, %v): stored %s, %d syncs", resp, err, store.rows[id].Config, len(store.syncs))
	}
	// Set to every page, it reads every page, and the change reads in full.
	if _, err := update(&foundryv1.NotionConnectorConfig{Tables: []string{"pages", "accounts"}, Pages: &every}); err != nil ||
		string(store.rows[id].Config) != `{"tables":["pages","accounts"]}` || len(store.syncs) != 1 ||
		store.syncs[0].Mode != foundrymodel.ConnectorSyncFull {
		t.Fatalf("every page = %v: stored %s, syncs %v", err, store.rows[id].Config, store.syncs)
	}
	// Left out on a connection reading every page, it still reads every page.
	if _, err := update(&foundryv1.NotionConnectorConfig{Tables: []string{"accounts", "pages", "users"}}); err != nil ||
		string(store.rows[id].Config) != `{"tables":["accounts","pages","users"]}` {
		t.Fatalf("a new table choice = %v: stored %s", err, store.rows[id].Config)
	}
	// A choice database rows only can't narrow to is refused, saving nothing.
	if _, err := update(&foundryv1.NotionConnectorConfig{Tables: []string{"accounts"}, Pages: &rows}); status.Code(err) != codes.InvalidArgument ||
		string(store.rows[id].Config) != `{"tables":["accounts","pages","users"]}` {
		t.Fatalf("rows only without pages = %v: stored %s", err, store.rows[id].Config)
	}
}

// offlineGoogle discovers the files table without dialing Google, and the
// folders' names as Drive has them when their PDF sets are named by them.
type offlineGoogle struct{ connector.Kind }

func (k offlineGoogle) Discover(_ context.Context, src connector.Source) (connector.Discovery, error) {
	d := connector.Discovery{Tables: []connector.Table{{Name: "files", PrimaryKey: []string{"file_id"}}}}
	if strings.Contains(string(src.Settings), `"pdf_set_per_folder":true`) {
		d.Settings = json.RawMessage(strings.TrimSuffix(string(src.Settings), "}") + `,"folder_names":{"f1":"Inbox","f2":"Booked"}}`)
	}
	return d, nil
}

// A Google Workspace connector keeps one PDF set unless told otherwise, and
// an update from a client that doesn't know the choice never changes it.
func TestGooglePDFSetPerFolder(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	k, err := catalog.Kind("google")
	if err != nil {
		t.Fatal(err)
	}
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "foundry@acme.iam.gserviceaccount.com", "private_key_id": "5c1e0d9f1a2b",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	ctx := context.Background()
	s, store, _ := connectorService(t, "http://unused", proPlan)
	s.deps.ConnectorCatalog = connector.NewCatalogOf(offlineGoogle{k})
	config := func(key string, perFolder *bool, folders ...string) *foundryv1.ConnectorConfig {
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Google{Google: &foundryv1.GoogleWorkspaceConnectorConfig{
			ServiceAccountKey: key, Subject: "ada@acme.com", EventDays: 30,
			DriveFolders: &foundryv1.GoogleDriveFolders{FolderIds: folders, PdfSetPerFolder: perFolder},
		}}}
	}
	const one = `{"subject":"ada@acme.com","event_days":30,"drive_folders":{"folder_ids":["f1","f2"]}}`
	const each = `{"subject":"ada@acme.com","event_days":30,"drive_folders":{"folder_ids":["f1","f2"],"pdf_set_per_folder":true},"folder_names":{"f1":"Inbox","f2":"Booked"}}`
	created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Google", Config: config(string(key), nil, "f1", "f2")})
	if err != nil {
		t.Fatal(err)
	}
	id := created.GetConnector().GetId()
	if string(store.rows[id].Config) != one || created.GetConnector().GetConfig().GetGoogle().GetDriveFolders().PdfSetPerFolder != nil {
		t.Fatalf("created %s, shown %v", store.rows[id].Config, created.GetConnector().GetConfig())
	}
	on, off := true, false
	for _, tc := range []struct {
		name      string
		perFolder *bool
		stored    string
		syncs     int
	}{
		{"left out, it stays off", nil, one, 0},
		{"turned on, every table is read in full", &on, each, 1},
		{"left out, it stays on", nil, each, 0},
		{"sent as it is, nothing changes", &on, each, 0},
		{"turned off", &off, one, 1},
	} {
		store.syncs = nil
		resp, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: config("", tc.perFolder, "f1", "f2")})
		if err != nil || string(store.rows[id].Config) != tc.stored || len(store.syncs) != tc.syncs ||
			resp.GetConnector().GetConfig().GetGoogle().GetDriveFolders().GetPdfSetPerFolder() != (tc.stored == each) {
			t.Fatalf("%s: (%v, %v), stored %s, %d syncs", tc.name, resp, err, store.rows[id].Config, len(store.syncs))
		}
		if tc.syncs == 1 && store.syncs[0].Mode != foundrymodel.ConnectorSyncFull {
			t.Fatalf("%s: queued %s", tc.name, store.syncs[0].Mode)
		}
	}
	// Past the folders it takes, it is refused, saving nothing.
	many := make([]string, 17)
	for i := range many {
		many[i] = fmt.Sprintf("f%d", i)
	}
	if _, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: config("", &on, many...)}); status.Code(err) != codes.InvalidArgument ||
		!strings.Contains(err.Error(), "at most 16 Drive folders") || string(store.rows[id].Config) != one {
		t.Fatalf("17 folders = %v, stored %s", err, store.rows[id].Config)
	}
	// One version can read every set of a connection that names the most.
	settings := `{"drive_folders":{"folder_ids":["` + strings.Join(many[:16], `","`) + `"],"pdf_set_per_folder":true}}`
	if sets := len(k.(connector.DocumentKind).Streams(connector.Source{Settings: json.RawMessage(settings)})); sets < 16 || sets > draftplan.MaxDocumentSets {
		t.Fatalf("a connection of 16 folders has %d sets; a version reads at most %d", sets, draftplan.MaxDocumentSets)
	}
	// Reading every file again drops the choice with the folders.
	all := config("", nil)
	all.GetGoogle().DriveFolders = nil
	store.syncs = nil
	if _, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: all}); err != nil ||
		string(store.rows[id].Config) != `{"subject":"ada@acme.com","event_days":30}` {
		t.Fatalf("every file = %v, stored %s", err, store.rows[id].Config)
	}
}

// A Convex connector stores its deployment's URL as an https origin and
// its chosen tables; the deploy key never comes back.
func TestConvexConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	// Built here, so no scanner takes the fixture for a real key.
	key := "prod:" + "happy-otter-123|" + "test-key-0000abcd"
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Convex{
		Convex: &foundryv1.ConvexConnectorConfig{DeploymentUrl: " Happy-Otter-123.convex.cloud/ ", ApiKey: " " + key + "\n",
			Tables: []string{"messages", " users ", "messages", ""}}}})
	if err != nil || kind.Name() != "convex" || kind.DisplayName() != "Convex" || secretless || src.Secret != key {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{"url":"https://happy-otter-123.convex.cloud","tables":["messages","users"]}` ||
		kind.Hint(src.Secret) != "prod:happy-otter-123|…abcd" {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	got, err := configToProto("convex", settings)
	want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Convex{Convex: &foundryv1.ConvexConnectorConfig{
		DeploymentUrl: "https://happy-otter-123.convex.cloud", Tables: []string{"messages", "users"}}}}
	if err != nil || !proto.Equal(got, want) || got.GetConvex().GetApiKey() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if _, err := configToProto("convex", []byte("not json")); err == nil {
		t.Fatal("configToProto read malformed settings")
	}
}

// A Shopify connector stores its store's permanent domain and its app's
// Client ID; the secret, a Client secret or an access token, never comes
// back.
func TestShopifyConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	secret := "fake-client-secret-0000"
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Shopify{
		Shopify: &foundryv1.ShopifyConnectorConfig{Shop: " https://admin.shopify.com/store/Acme ", ClientId: " abc123 ", ApiKey: " " + secret + "\n", HistoryStart: " 2025-01-01 "}}})
	if err != nil || kind.Name() != "shopify" || kind.DisplayName() != "Shopify" || secretless || src.Secret != secret {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{"shop":"acme.myshopify.com","client_id":"abc123","history_start":"2025-01-01"}` || kind.Hint(src.Secret) != "…0000" {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	got, err := configToProto("shopify", settings)
	want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Shopify{Shopify: &foundryv1.ShopifyConnectorConfig{
		Shop: "acme.myshopify.com", ClientId: "abc123", HistoryStart: "2025-01-01"}}}
	if err != nil || !proto.Equal(got, want) || got.GetShopify().GetApiKey() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	// Asked for, sales are stored and come back.
	want.GetShopify().Sales, want.GetShopify().ApiKey = true, secret
	_, src, _, err = sourceFromProto(catalog, want)
	if err != nil {
		t.Fatal(err)
	}
	settings, err = kind.Prepare(src)
	if err != nil || string(settings) != `{"shop":"acme.myshopify.com","client_id":"abc123","history_start":"2025-01-01","sales":true}` {
		t.Fatalf("prepare with sales = (%s, %v)", settings, err)
	}
	want.GetShopify().ApiKey = ""
	if got, err := configToProto("shopify", settings); err != nil || !proto.Equal(got, want) {
		t.Fatalf("config with sales = (%v, %v)", got, err)
	}
	if _, err := configToProto("shopify", []byte("not json")); err == nil {
		t.Fatal("configToProto read malformed settings")
	}
}

// A Klaviyo connector stores its history start, metrics, segments and
// whether it reads predictive analytics, trimmed and sorted, and never its
// key; with no history start it stores the day two years back.
func TestKlaviyoConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	// Built here, so no scanner takes the fixture for a real key.
	key := "pk_" + strings.Repeat("Test0", 5)
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Klaviyo{
		Klaviyo: &foundryv1.KlaviyoConnectorConfig{ApiKey: " " + key + "\n", HistoryStart: "2022-06-01", EventMetricIds: []string{"MB", " MA "},
			SegmentIds: []string{"S1"}, ConversionMetricId: "MA", PredictiveAnalytics: true}}})
	if err != nil || kind.Name() != "klaviyo" || kind.DisplayName() != "Klaviyo" || secretless || src.Secret != key {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{"history_start":"2022-06-01","event_metric_ids":["MA","MB"],"segment_ids":["S1"],"conversion_metric_id":"MA","predictive_analytics":true}` ||
		kind.Hint(src.Secret) != "pk…est0" {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	got, err := configToProto("klaviyo", settings)
	want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Klaviyo{Klaviyo: &foundryv1.KlaviyoConnectorConfig{
		HistoryStart: "2022-06-01", EventMetricIds: []string{"MA", "MB"}, SegmentIds: []string{"S1"}, ConversionMetricId: "MA", PredictiveAnalytics: true}}}
	if err != nil || !proto.Equal(got, want) || got.GetKlaviyo().GetApiKey() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	_, src, _, _ = sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Klaviyo{
		Klaviyo: &foundryv1.KlaviyoConnectorConfig{ApiKey: key}}})
	if settings, err := kind.Prepare(src); err != nil ||
		string(settings) != `{"history_start":"`+time.Now().UTC().AddDate(-2, 0, 0).Format(time.DateOnly)+`"}` {
		t.Fatalf("prepare = (%s, %v)", settings, err)
	}
	if _, err := configToProto("klaviyo", []byte("not json")); err == nil {
		t.Fatal("configToProto read malformed settings")
	}
}

// A Meta Ads connector stores its ad accounts as digits, sorted and once
// each, its history start, its choice of catalog product insights and their
// months, its breakdowns and its catalogs; the token never comes back.
func TestMetaAdsConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	// Built here, so no scanner takes the fixture for a real token.
	token := "metaTest" + strings.Repeat("0", 28) + "WXYZ"
	var config foundryv1.ConnectorConfig
	if err := protojson.Unmarshal([]byte(`{"metaAds":{"apiKey":" `+token+`\n","adAccountIds":["act_20","10 ","20"],"historyStart":"2022-06-01","productInsights":true,"productMonths":6,"breakdowns":["hourly","region"],"catalogIds":["5502","5501"],"monthlyInvoices":true}}`), &config); err != nil {
		t.Fatal(err)
	}
	kind, src, secretless, err := sourceFromProto(catalog, &config)
	if err != nil || kind.Name() != "meta_ads" || kind.DisplayName() != "Meta Ads" || secretless || src.Secret != token {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{"ad_account_ids":["10","20"],"history_start":"2022-06-01","product_insights":true,"product_months":6,`+
		`"breakdowns":["region","hourly"],"catalog_ids":["5501","5502"],"monthly_invoices":true}` || kind.Hint(src.Secret) != "…WXYZ" {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	got, err := configToProto("meta_ads", settings)
	want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_MetaAds{MetaAds: &foundryv1.MetaAdsConnectorConfig{
		AdAccountIds: []string{"10", "20"}, HistoryStart: "2022-06-01", ProductInsights: true, ProductMonths: 6,
		Breakdowns: []string{"region", "hourly"}, CatalogIds: []string{"5501", "5502"}, MonthlyInvoices: true}}}
	if err != nil || !proto.Equal(got, want) || got.GetMetaAds().GetApiKey() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if got, err := configToProto("meta_ads", []byte(`{"history_start":"2022-06-01"}`)); err != nil || got.GetMetaAds().GetProductInsights() || got.GetMetaAds().GetMonthlyInvoices() {
		t.Fatalf("a connector without the choices reads products or invoices: (%v, %v)", got, err)
	}
	if _, err := configToProto("meta_ads", []byte("not json")); err == nil {
		t.Fatal("configToProto read malformed settings")
	}
}

func TestMicrosoftAdsConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	want := &foundryv1.MicrosoftAdsConnectorConfig{
		ClientId: "01234567-89ab-cdef-0123-456789abcdef", CustomerId: "101", AccountId: "202", HistoryStart: "2025-01-01",
	}
	input := proto.CloneOf(want)
	input.CredentialsJson = `{"client_secret":"fixture-client","refresh_token":"fixture-refresh","developer_token":"fixture-developer"}`
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_MicrosoftAds{
		MicrosoftAds: input,
	}})
	if err != nil || kind.Name() != "microsoft_ads" || secretless || src.Secret != input.CredentialsJson {
		t.Fatalf("Microsoft Ads credential did not reach the connector: %v", err)
	}
	settings, err := kind.Prepare(src)
	if err != nil {
		t.Fatal(err)
	}
	out, err := configToProto(kind.Name(), settings)
	if err != nil || !proto.Equal(out.GetMicrosoftAds(), want) {
		t.Fatal("returned configuration did not match the non-secret settings")
	}
}

// A connection keeps days Microsoft no longer serves, so an edit takes a new
// credential for its account and refuses another account's.
func TestMicrosoftAdsKeepsItsAccount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/token") {
			fmt.Fprint(w, `{"access_token":"fixture-token","expires_in":3600}`)
			return
		}
		fmt.Fprint(w, `{"ReportRequestId":"fixture-report"}`)
	}))
	defer server.Close()
	s, store, _ := connectorService(t, "http://unused", proPlan)
	endpoints := connector.DefaultEndpoints()
	endpoints.MicrosoftAds, endpoints.MicrosoftLogin = server.URL, server.URL
	s.deps.ConnectorCatalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	config := func(customer, account, refreshToken string) *foundryv1.ConnectorConfig {
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_MicrosoftAds{MicrosoftAds: &foundryv1.MicrosoftAdsConnectorConfig{
			ClientId: "01234567-89ab-cdef-0123-456789abcdef", CustomerId: customer, AccountId: account,
			CredentialsJson: fmt.Sprintf(`{"client_secret":"fixture-client","refresh_token":%q,"developer_token":"fixture-developer"}`, refreshToken),
		}}}
	}
	created, err := s.CreateConnector(t.Context(), &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Ads", Config: config("101", "202", "first")})
	if err != nil {
		t.Fatal(err)
	}
	id := created.GetConnector().GetId()
	change := func(customer, account string) error {
		_, err := s.UpdateConnector(t.Context(), &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: config(customer, account, "second")})
		return err
	}
	stored := string(store.rows[id].SecretCiphertext)
	for _, other := range [][2]string{{"101", "203"}, {"102", "202"}} {
		if err := change(other[0], other[1]); status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "create a new connection") {
			t.Fatalf("account %v: %v", other, err)
		}
	}
	if string(store.rows[id].SecretCiphertext) != stored {
		t.Fatal("a refused edit stored its credential")
	}
	if err := change("101", "202"); err != nil {
		t.Fatalf("a renewed refresh token: %v", err)
	}
	if string(store.rows[id].SecretCiphertext) == stored {
		t.Fatal("the renewed refresh token was not stored")
	}
}

// A Google Ads connector stores its manager account, its accounts as
// 10 digits and its first day of history; the credential never comes back.
func TestGoogleAdsConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	// Built here, so no scanner takes the fixture for a real credential.
	secret := `{"type":"authorized_user","client_id":"48210-fake.apps.googleusercontent.com","client_secret":"fake-` + `secret","refresh_token":"fake-` + `refresh"}`
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_GoogleAds{
		GoogleAds: &foundryv1.GoogleAdsConnectorConfig{CredentialsJson: " " + secret + "\n", LoginCustomerId: "111-111-1111",
			CustomerIds: []string{"333-333-3333", "2222222222", "333 333 3333"}, HistoryStart: "2025-01-01", RecentDays: 400}}})
	if err != nil || kind.Name() != "google_ads" || kind.DisplayName() != "Google Ads" || secretless || src.Secret != secret {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{"login_customer_id":"1111111111","customer_ids":["2222222222","3333333333"],"history_start":"2025-01-01","recent_days":400}` ||
		kind.Hint(src.Secret) != "OAuth client …8210" {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	got, err := configToProto("google_ads", settings)
	want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_GoogleAds{GoogleAds: &foundryv1.GoogleAdsConnectorConfig{
		LoginCustomerId: "1111111111", CustomerIds: []string{"2222222222", "3333333333"}, HistoryStart: "2025-01-01", RecentDays: 400}}}
	if err != nil || !proto.Equal(got, want) || got.GetGoogleAds().GetCredentialsJson() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if _, err := configToProto("google_ads", []byte("not json")); err == nil {
		t.Fatal("configToProto read malformed settings")
	}
}

// An Amazon seller connector stores its region, marketplaces, client id
// and history start; the client secret and refresh token are sealed
// together and never come back. Both blank keep the stored credential (the
// update path's), and one alone is refused: a change to either enters both.
func TestAmazonSellerConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	// Built here, so no scanner takes the fixtures for real credentials.
	secret, token := "amzn1.oa2-cs.v1."+"fake-secret-0000", "Atzr|"+"fake-refresh-token-0000wxyz"
	cfg := func(secret, token string) *foundryv1.ConnectorConfig {
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_AmazonSeller{AmazonSeller: &foundryv1.AmazonSellerConnectorConfig{
			Region: " EU ", MarketplaceIds: []string{"a1pa6795ukmfr9", "A1F83G8C2ARO7P", "A1PA6795UKMFR9"},
			ClientId: " amzn1.application-oa2-client.fake0000 ", ClientSecret: secret, RefreshToken: token, HistoryStart: "2022-06-01",
			ExtraTables: []string{"storage_fees", "transaction_breakdowns"}, ReportMonths: 6}}}
	}
	kind, src, secretless, err := sourceFromProto(catalog, cfg(" "+secret+"\n", token+" "))
	if err != nil || kind.Name() != "amazon_seller" || kind.DisplayName() != "Amazon Seller Central" || secretless {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	if src.Secret != `{"client_secret":"`+secret+`","refresh_token":"`+token+`"}` {
		t.Fatalf("secret was not sealed as one trimmed credential")
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{"region":"eu","marketplace_ids":["A1F83G8C2ARO7P","A1PA6795UKMFR9"],`+
		`"client_id":"amzn1.application-oa2-client.fake0000","history_start":"2022-06-01",`+
		`"extra_tables":["transaction_breakdowns","storage_fees"],"report_months":6}` || kind.Hint(src.Secret) != "Atzr|…wxyz" {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	got, err := configToProto("amazon_seller", settings)
	want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_AmazonSeller{AmazonSeller: &foundryv1.AmazonSellerConnectorConfig{
		Region: "eu", MarketplaceIds: []string{"A1F83G8C2ARO7P", "A1PA6795UKMFR9"}, ClientId: "amzn1.application-oa2-client.fake0000",
		HistoryStart: "2022-06-01", ExtraTables: []string{"transaction_breakdowns", "storage_fees"}, ReportMonths: 6}}}
	if err != nil || !proto.Equal(got, want) || got.GetAmazonSeller().GetClientSecret() != "" || got.GetAmazonSeller().GetRefreshToken() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if _, src, _, _ := sourceFromProto(catalog, cfg("", " ")); src.Secret != "" {
		t.Fatal("both secrets blank did not keep the stored credential")
	}
	_, src, _, _ = sourceFromProto(catalog, cfg(secret, ""))
	if _, err := kind.Prepare(src); err == nil || !strings.Contains(err.Error(), "together") {
		t.Fatalf("a client secret without its refresh token = %v", err)
	}
	if _, err := configToProto("amazon_seller", []byte("not json")); err == nil {
		t.Fatal("configToProto read malformed settings")
	}
}

// An eBay connector stores its App ID and history start; the Cert ID,
// refresh token and signing key are sealed as one credential and never
// come back, and all of them blank keep the stored one.
func TestEbayConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	// Built here, so no scanner takes the fixtures for real credentials.
	cert, token := "PRD-"+strings.Repeat("1b", 10), "v^1.1#i^1#r^1#"+strings.Repeat("Zz09", 6)+"wxyz"
	cfg := func(cert, token string) *foundryv1.ConnectorConfig {
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Ebay{Ebay: &foundryv1.EbayConnectorConfig{
			ClientId: " Helix-Test-PRD-0a0a0a0a ", ClientSecret: cert, RefreshToken: token, HistoryStart: "2025-06-01"}}}
	}
	kind, src, secretless, err := sourceFromProto(catalog, cfg(" "+cert+"\n", token+" "))
	if err != nil || kind.Name() != "ebay" || kind.DisplayName() != "eBay" || secretless {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	if src.Secret != `{"client_secret":"`+cert+`","refresh_token":"`+token+`"}` {
		t.Fatalf("secret was not sealed as one trimmed credential")
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{"client_id":"Helix-Test-PRD-0a0a0a0a","history_start":"2025-06-01"}` || kind.Hint(src.Secret) != "v^1.1#…wxyz" {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	got, err := configToProto("ebay", settings)
	want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Ebay{Ebay: &foundryv1.EbayConnectorConfig{
		ClientId: "Helix-Test-PRD-0a0a0a0a", HistoryStart: "2025-06-01"}}}
	if err != nil || !proto.Equal(got, want) || got.GetEbay().GetClientSecret() != "" || got.GetEbay().GetRefreshToken() != "" ||
		got.GetEbay().GetSigningPrivateKey() != "" || got.GetEbay().GetSigningJwe() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if _, src, _, _ := sourceFromProto(catalog, cfg("", " ")); src.Secret != "" {
		t.Fatal("blank secrets did not keep the stored credential")
	}
	_, src, _, _ = sourceFromProto(catalog, cfg(cert, ""))
	if _, err := kind.Prepare(src); err == nil || !strings.Contains(err.Error(), "together") {
		t.Fatalf("a Cert ID without its refresh token = %v", err)
	}
	if _, err := configToProto("ebay", []byte("not json")); err == nil {
		t.Fatal("configToProto read malformed settings")
	}
}

// An eBay connector keeps rows eBay no longer serves, so an edit takes a new
// refresh token of its own seller and refuses another seller's.
func TestEbayKeepsItsSeller(t *testing.T) {
	// The refresh token's last word is its seller, whose access token is it.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/identity/v1/oauth2/token":
			token := r.FormValue("refresh_token")
			fmt.Fprintf(w, `{"access_token":%q,"expires_in":7200}`, token[strings.LastIndex(token, "#")+1:])
		case "/commerce/identity/v1/user/":
			fmt.Fprintf(w, `{"userId":%q,"username":"acme-shop"}`, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		case "/graphql":
			fmt.Fprint(w, `{"errors":[{"message":"no scope","extensions":{"code":"FORBIDDEN"}}]}`)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()
	s, store, _ := connectorService(t, "http://unused", proPlan)
	endpoints := connector.DefaultEndpoints()
	endpoints.Ebay, endpoints.EbayZ, endpoints.EbayGraphQL = server.URL, server.URL, server.URL+"/graphql"
	s.deps.ConnectorCatalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	token := func(use, seller string) string { return "v^1.1#" + strings.Repeat(use, 20) + "#" + seller }
	config := func(token, start string) *foundryv1.ConnectorConfig {
		c := &foundryv1.EbayConnectorConfig{ClientId: "Helix-Test-PRD-0a0a0a0a", RefreshToken: token, HistoryStart: start}
		if token != "" {
			c.ClientSecret = "PRD-" + strings.Repeat("1b", 10)
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Ebay{Ebay: c}}
	}
	created, err := s.CreateConnector(t.Context(), &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "eBay",
		Config: config(token("a", "u-ada"), "")})
	if err != nil {
		t.Fatal(err)
	}
	id := created.GetConnector().GetId()
	change := func(token, start string) error {
		_, err := s.UpdateConnector(t.Context(), &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: config(token, start)})
		return err
	}
	if err := change(token("b", "u-ada"), ""); err != nil {
		t.Fatalf("a new token of the same seller: %v", err)
	}
	before := string(store.rows[id].SecretCiphertext)
	if err := change(token("c", "u-eve"), ""); status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "another eBay seller") {
		t.Fatalf("another seller's token: %v", err)
	}
	if string(store.rows[id].SecretCiphertext) != before {
		t.Fatal("a refused edit stored the other seller's token")
	}
	if err := change("", time.Now().AddDate(0, -1, 0).UTC().Format(time.DateOnly)); err != nil {
		t.Fatalf("an edit that keeps the credential: %v", err)
	}
}

// A SQL Server connector shares the database config: Prepare fills in port
// 1433 and schema dbo, the password never comes back, and it refuses the
// log capture it doesn't have and a named instance it can't dial.
func TestSQLServerConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	config := func(db *foundryv1.DatabaseConnectorConfig) *foundryv1.ConnectorConfig {
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Sqlserver{Sqlserver: db}}
	}
	kind, src, secretless, err := sourceFromProto(catalog, config(&foundryv1.DatabaseConnectorConfig{
		Host: "sql.example.com", Database: "Sales", User: "foundry_reader", Password: "s3cret",
		Tables: []string{"Customers"}, CursorColumns: map[string]string{"Customers": "RowVer"},
	}))
	if err != nil || kind.Name() != "sqlserver" || kind.DisplayName() != "SQL Server" || secretless || src.Secret != "s3cret" {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil {
		t.Fatal(err)
	}
	got, err := configToProto("sqlserver", settings)
	want := config(&foundryv1.DatabaseConnectorConfig{
		Host: "sql.example.com", Port: 1433, Database: "Sales", User: "foundry_reader", Schema: "dbo",
		Tables: []string{"Customers"}, CursorColumns: map[string]string{"Customers": "RowVer"},
	})
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	for _, bad := range []*foundryv1.DatabaseConnectorConfig{
		{Host: "sql.example.com", Database: "Sales", User: "u", Password: "p", Cdc: &foundryv1.DatabaseCDCConfig{Enabled: true}},
		{Host: `sql.example.com\SQLEXPRESS`, Database: "Sales", User: "u", Password: "p"},
	} {
		kind, src, _, err := sourceFromProto(catalog, config(bad))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kind.Prepare(src); err == nil {
			t.Fatalf("Prepare took %v", bad)
		}
	}
}

// A MongoDB connector's password comes out of its connection string, or its
// password field, which wins, and is kept byte for byte; neither the stored
// settings nor the config rebuilt from them hold it. Atlas's placeholder
// left in the string is refused, and change_streams is Discover's alone.
func TestMongoDBConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	config := func(m *foundryv1.MongoDBConnectorConfig) *foundryv1.ConnectorConfig {
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Mongodb{Mongodb: m}}
	}
	kind, src, secretless, err := sourceFromProto(catalog, config(&foundryv1.MongoDBConnectorConfig{
		ConnectionString: "mongodb+srv://reader: p%40ss @cluster0.abcde.mongodb.net/?retryWrites=true&w=majority&appName=Cluster0",
		Databases:        []string{"shop"}, Tables: []string{"shop.orders"}, CursorFields: map[string]string{"shop.orders": "updatedAt"},
		ChangeStreams: true,
	}))
	if err != nil || kind.Name() != "mongodb" || kind.DisplayName() != "MongoDB" || secretless || src.Secret != " p@ss " ||
		strings.Contains(string(src.Settings), "p@ss") {
		t.Fatalf("source = (%v, %s, %q, %v, %v)", kind, src.Settings, src.Secret, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil {
		t.Fatal(err)
	}
	got, err := configToProto("mongodb", settings)
	want := &foundryv1.MongoDBConnectorConfig{ConnectionString: "mongodb+srv://reader@cluster0.abcde.mongodb.net/", Databases: []string{"shop"},
		Tables: []string{"shop.orders"}, CursorFields: map[string]string{"shop.orders": "updatedAt"}, SampleSize: 1000}
	if err != nil || !proto.Equal(got.GetMongodb(), want) {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	// The password field wins over the string's.
	if _, src, _, err := sourceFromProto(catalog, config(&foundryv1.MongoDBConnectorConfig{
		ConnectionString: "mongodb://reader:old@db.example.com/", Password: "new"})); err != nil || src.Secret != "new" {
		t.Fatalf("password field = (%q, %v)", src.Secret, err)
	}
	if _, _, _, err := sourceFromProto(catalog, config(&foundryv1.MongoDBConnectorConfig{
		ConnectionString: "mongodb+srv://reader:<db_password>@cluster0.abcde.mongodb.net/"})); status.Code(err) != codes.InvalidArgument ||
		!strings.Contains(status.Convert(err).Message(), "replace <db_password>") {
		t.Fatalf("placeholder = %v", err)
	}
	stored, err := configToProto("mongodb", json.RawMessage(`{"uri":"mongodb://h:27017/","change_streams":true,"ca":"PEM","sample_size":200}`))
	if err != nil || !stored.GetMongodb().GetChangeStreams() || stored.GetMongodb().GetCa() != "PEM" || stored.GetMongodb().GetSampleSize() != 200 {
		t.Fatalf("stored = (%v, %v)", stored, err)
	}
}

// A Snowflake connector stores its account, user, role, warehouse, scope
// and cursor columns; its private key never comes back.
func TestSnowflakeConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	secret := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	in := &foundryv1.SnowflakeConnectorConfig{
		Account: "MyOrg-MyAccount", User: "FOUNDRY", PrivateKey: "\n" + secret, Role: "FOUNDRY_READER", Warehouse: "FOUNDRY_XS",
		Database: "ANALYTICS", Schemas: []string{"SALES"}, Tables: []string{"SALES.ORDERS"},
		CursorColumns: map[string]string{"SALES.ORDERS": "UPDATED_AT"},
	}
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Snowflake{Snowflake: in}})
	if err != nil || kind.Name() != "snowflake" || kind.DisplayName() != "Snowflake" || secretless || src.Secret != strings.TrimSpace(secret) {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil {
		t.Fatal(err)
	}
	got, err := configToProto("snowflake", settings)
	want := proto.Clone(in).(*foundryv1.SnowflakeConnectorConfig)
	want.PrivateKey, want.Account = "", "myorg-myaccount"
	if err != nil || !proto.Equal(got.GetSnowflake(), want) {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if _, err := kind.Prepare(connector.Source{Settings: src.Settings, Secret: "not a key"}); err == nil {
		t.Fatal("Prepare took a secret that is no private key")
	}
}

// An Oracle connector stores its server, service, user, scope, TLS checks
// and cursor columns, names folded as Oracle stores them; its password never
// comes back, and another server's settings need it entered again.
func TestOracleConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	in := &foundryv1.OracleConnectorConfig{
		Host: " db.example.com ", Port: 2484, ServiceName: "ORCLPDB1", User: "foundry", Password: " s3cret ",
		Schemas: []string{"sales"}, Tables: []string{"sales.orders"}, ServerCertDn: "CN=db.example.com,O=Acme",
		CursorColumns: map[string]string{"sales.orders": "updated_at"},
	}
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Oracle{Oracle: in}})
	if err != nil || kind.Name() != "oracle" || kind.DisplayName() != "Oracle" || secretless || src.Secret != " s3cret " {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil {
		t.Fatal(err)
	}
	got, err := configToProto("oracle", settings)
	want := &foundryv1.OracleConnectorConfig{
		Host: "db.example.com", Port: 2484, ServiceName: "ORCLPDB1", User: "foundry",
		Schemas: []string{"SALES"}, Tables: []string{"SALES.ORDERS"}, ServerCertDn: "CN=db.example.com,O=Acme",
		CursorColumns: map[string]string{"SALES.ORDERS": "UPDATED_AT"},
	}
	if err != nil || !proto.Equal(got.GetOracle(), want) {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	other := proto.Clone(want).(*foundryv1.OracleConnectorConfig)
	other.Host = "other.example.com"
	_, moved, _, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Oracle{Oracle: other}})
	if err != nil {
		t.Fatal(err)
	}
	moved.Secret = "x"
	prepared, err := kind.Prepare(moved)
	if err != nil {
		t.Fatal(err)
	}
	targeted := kind.(connector.Targeted)
	a, _ := targeted.Target(settings)
	b, _ := targeted.Target(prepared)
	if a == b {
		t.Fatalf("another host has the same target %s", a)
	}
}

// A Redshift connector stores its endpoint, database, schema, scope,
// cursor columns and either its user or its role; the password, kept byte
// for byte, never comes back, and a role has none.
func TestRedshiftConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{},
		connector.S3Options{RoleARN: "arn:aws:iam::111122223333:role/example-foundry-connector"}, connector.EventsOptions{})
	in := &foundryv1.RedshiftConnectorConfig{
		Host: "sales.c1abc2.us-west-2.redshift.amazonaws.com", Port: 5439, Database: "dev", Schema: "sales",
		Tables: []string{"orders"}, CursorColumns: map[string]string{"orders": "updated_at"},
		Auth: &foundryv1.RedshiftConnectorConfig_Password{Password: &foundryv1.RedshiftPasswordAuth{User: "foundry_reader", Password: " pw "}},
	}
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Redshift{Redshift: in}})
	if err != nil || kind.Name() != "redshift" || kind.DisplayName() != "Amazon Redshift" || secretless || src.Secret != " pw " {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil {
		t.Fatal(err)
	}
	got, err := configToProto("redshift", settings)
	want := proto.Clone(in).(*foundryv1.RedshiftConnectorConfig)
	want.GetPassword().Password = ""
	if err != nil || !proto.Equal(got.GetRedshift(), want) {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if kind.Hint(src.Secret) != "password set" {
		t.Fatal(kind.Hint(src.Secret))
	}

	role := proto.Clone(in).(*foundryv1.RedshiftConnectorConfig)
	role.Auth = &foundryv1.RedshiftConnectorConfig_Role{Role: &foundryv1.RedshiftRoleAuth{RoleArn: "arn:aws:iam::222222222222:role/helix-foundry"}}
	kind, src, secretless, err = sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Redshift{Redshift: role}})
	if err != nil || !secretless || src.Secret != "" {
		t.Fatalf("source = (%s, %v, %v)", src.Settings, secretless, err)
	}
	if settings, err = kind.Prepare(src); err != nil {
		t.Fatal(err)
	}
	if got, err = configToProto("redshift", settings); err != nil || !proto.Equal(got.GetRedshift(), role) || kind.Hint("") != "IAM role" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	// The same server with another user keeps its target; another host moves it.
	targeted := kind.(connector.Targeted)
	a, _ := targeted.Target(settings)
	moved := proto.Clone(in).(*foundryv1.RedshiftConnectorConfig)
	moved.Host = "other.c1abc2.us-west-2.redshift.amazonaws.com"
	_, src, _, _ = sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Redshift{Redshift: moved}})
	prepared, err := kind.Prepare(src)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := targeted.Target(prepared); a == b {
		t.Fatal("another host has the same target")
	}
}

// An SAP HANA connector stores its server, user, scope, TLS and cursor
// columns, folded as SAP HANA folds names; its password never comes back,
// and an edit to another server needs it entered again (Targeted).
func TestSAPHanaConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	in := &foundryv1.SapHanaConnectorConfig{
		Host: "abc.hana.prod-eu10.hanacloud.ondemand.com:443", User: "FOUNDRY", Password: " pass word ", Schemas: []string{"sales"},
		Tables: []string{"sales.orders"}, CursorColumns: map[string]string{"sales.orders": "updated_at"},
	}
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_SapHana{SapHana: in}})
	if err != nil || kind.Name() != "sap_hana" || kind.DisplayName() != "SAP HANA" || secretless || src.Secret != " pass word " {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil {
		t.Fatal(err)
	}
	got, err := configToProto("sap_hana", settings)
	want := &foundryv1.SapHanaConnectorConfig{Host: "abc.hana.prod-eu10.hanacloud.ondemand.com", Port: 443, User: "FOUNDRY", Schemas: []string{"SALES"},
		Tables: []string{"SALES.ORDERS"}, CursorColumns: map[string]string{"SALES.ORDERS": "UPDATED_AT"}}
	if err != nil || !proto.Equal(got.GetSapHana(), want) {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	targeted := kind.(connector.Targeted)
	same, _ := targeted.Target(settings)
	moved, _ := kind.Prepare(connector.Source{Settings: json.RawMessage(`{"host":"other.example.com","user":"FOUNDRY"}`), Secret: "x"})
	other, _ := targeted.Target(moved)
	if same == other {
		t.Fatal("another server has the same target")
	}
	disabled := &foundryv1.SapHanaConnectorConfig{Host: "abc.hana.prod-eu10.hanacloud.ondemand.com", User: "U", Password: "x", DisableTls: true}
	kind, src, _, err = sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_SapHana{SapHana: disabled}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kind.Prepare(src); err == nil {
		t.Fatal("Prepare took SAP HANA Cloud without TLS")
	}
}

// A ClickHouse connector stores its server (a pasted URL read as its host,
// port and TLS), user, scope, cursor and key columns; its password is kept
// byte for byte and never comes back.
func TestClickHouseConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	in := &foundryv1.ClickHouseConnectorConfig{
		Host: "https://abc123.eu-west-1.aws.clickhouse.cloud:8443", User: "foundry_reader", Password: " s3cret ",
		Databases: []string{"analytics"}, Tables: []string{"analytics.events"}, Ca: "",
		CursorColumns: map[string]string{"analytics.events": "updated_at"},
		KeyColumns:    map[string]*foundryv1.ClickHouseKeyColumns{"analytics.events": {Columns: []string{"id", "day"}}},
	}
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Clickhouse{Clickhouse: in}})
	if err != nil || kind.Name() != "clickhouse" || kind.DisplayName() != "ClickHouse" || secretless || src.Secret != " s3cret " {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil {
		t.Fatal(err)
	}
	got, err := configToProto("clickhouse", settings)
	want := proto.Clone(in).(*foundryv1.ClickHouseConnectorConfig)
	want.Password, want.Host, want.Port = "", "abc123.eu-west-1.aws.clickhouse.cloud", 8443
	if err != nil || !proto.Equal(got.GetClickhouse(), want) {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	// No key columns come back as none, not an empty map.
	bare, err := configToProto("clickhouse", json.RawMessage(`{"host":"ch.example.com","port":8123,"user":"u","disable_tls":true}`))
	if err != nil || bare.GetClickhouse().GetKeyColumns() != nil || !bare.GetClickhouse().GetDisableTls() {
		t.Fatalf("config = (%v, %v)", bare, err)
	}
}

// Salesforce's settings store its My Domain as an https origin and its
// consumer key; the config rebuilt from them carries no secret, and an edit
// to another org or app needs the secret entered again (Targeted).
func TestSalesforceConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	config := func(domain, key, secret string) *foundryv1.ConnectorConfig {
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Salesforce{Salesforce: &foundryv1.SalesforceConnectorConfig{
			MyDomain: domain, ConsumerKey: key, ConsumerSecret: secret,
		}}}
	}
	const secret = "0123456789ABCDEF0123456789ABCDEF"
	kind, src, secretless, err := sourceFromProto(catalog, config(" acme.my.salesforce.com/ ", " 3MVG9key ", " "+secret+"\n"))
	if err != nil || kind.Name() != "salesforce" || secretless || src.Secret != secret {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{"my_domain":"https://acme.my.salesforce.com","consumer_key":"3MVG9key"}` || kind.Hint(src.Secret) != "…CDEF" {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	got, err := configToProto("salesforce", settings)
	if err != nil || !proto.Equal(got, config("https://acme.my.salesforce.com", "3MVG9key", "")) {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if _, err := configToProto("salesforce", json.RawMessage(`{"my_domain":1}`)); err == nil {
		t.Fatal("configToProto read settings Prepare never stores")
	}
	if _, ok := kind.(connector.Targeted); !ok {
		t.Fatal("a Salesforce connector's edits may move its secret to another org")
	}
}

// An Atlassian connector stores its site, email and products with their
// keys, never its token: the config rebuilt from what it stores says the
// same, with the site normalized. Keys of a product that is off are refused.
func TestAtlassianConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	const token = "ATATT3xFfGF0-example-token"
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Atlassian{
		Atlassian: &foundryv1.AtlassianConnectorConfig{SiteUrl: "acme", Email: "ada@acme.com", ApiToken: " " + token + "\n",
			Jira: true, ProjectKeys: []string{"eng"}, Confluence: true}}})
	if err != nil || kind.Name() != "atlassian" || kind.DisplayName() != "Atlassian" || secretless || src.Secret != token {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || string(settings) != `{"site":"https://acme.atlassian.net","email":"ada@acme.com","jira":{"projects":["ENG"]},"confluence":{}}` {
		t.Fatalf("prepare = (%s, %v)", settings, err)
	}
	got, err := configToProto("atlassian", settings)
	want := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Atlassian{Atlassian: &foundryv1.AtlassianConnectorConfig{
		SiteUrl: "https://acme.atlassian.net", Email: "ada@acme.com", Jira: true, ProjectKeys: []string{"ENG"}, Confluence: true}}}
	if err != nil || !proto.Equal(got, want) || got.GetAtlassian().GetApiToken() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if target, err := kind.(connector.Targeted).Target(settings); err != nil || target != "https://acme.atlassian.net" {
		t.Fatalf("target = (%q, %v)", target, err)
	}
	for name, cfg := range map[string]*foundryv1.AtlassianConnectorConfig{
		"project keys with Jira off":     {SiteUrl: "acme", Email: "ada@acme.com", Confluence: true, ProjectKeys: []string{"ENG"}},
		"space keys with Confluence off": {SiteUrl: "acme", Email: "ada@acme.com", Jira: true, SpaceKeys: []string{"DOCS"}},
	} {
		_, _, _, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Atlassian{Atlassian: cfg}})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	kind, src, _, err = sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Atlassian{
		Atlassian: &foundryv1.AtlassianConnectorConfig{SiteUrl: "acme", Email: "ada@acme.com", ApiToken: token}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kind.Prepare(src); err == nil {
		t.Fatal("Prepare took a connector with neither product on")
	}
	if _, err := configToProto("atlassian", json.RawMessage(`[`)); err == nil {
		t.Fatal("configToProto read settings Prepare never stores")
	}
}

// A Microsoft 365 connector stores its IDs, sites and OneDrive switch,
// normalized; its client secret never comes back, and its target is the
// tenant and app the secret is sent for.
func TestPowerBIConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	const secret = "pBi8Q~0123456789abcdefghijklmnopqrstuv"
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Powerbi{
		Powerbi: &foundryv1.PowerBIConnectorConfig{TenantId: "Contoso.onmicrosoft.com", ClientId: "00000000-0000-0000-0000-0000000000B1",
			ClientSecret: " " + secret + "\n", Workspaces: []string{"https://app.powerbi.com/groups/AAAAAAAA-0000-0000-0000-000000000001/list"},
			Tables: []string{"semantic_models"}}}})
	if err != nil || kind.Name() != "powerbi" || kind.DisplayName() != "Power BI" || secretless || src.Secret != secret {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	want := `{"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-0000000000b1",` +
		`"workspaces":["aaaaaaaa-0000-0000-0000-000000000001"],"tables":["semantic_models"]}`
	if err != nil || string(settings) != want || kind.Hint(src.Secret) != "pBi…" {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	got, err := configToProto("powerbi", settings)
	wantConfig := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Powerbi{Powerbi: &foundryv1.PowerBIConnectorConfig{
		TenantId: "contoso.onmicrosoft.com", ClientId: "00000000-0000-0000-0000-0000000000b1",
		Workspaces: []string{"aaaaaaaa-0000-0000-0000-000000000001"}, Tables: []string{"semantic_models"}}}}
	if err != nil || !proto.Equal(got, wantConfig) || got.GetPowerbi().GetClientSecret() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if target, err := kind.(connector.Targeted).Target(settings); err != nil || target != "contoso.onmicrosoft.com/00000000-0000-0000-0000-0000000000b1" {
		t.Fatalf("target = %q, %v", target, err)
	}
	if floor := kind.(connector.IntervalFloor).MinInterval(src); floor != time.Hour {
		t.Fatalf("floor = %s", floor)
	}
	if _, err := configToProto("powerbi", json.RawMessage(`{"workspaces":1}`)); err == nil {
		t.Fatal("configToProto read malformed settings")
	}
}

func TestMicrosoft365ConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	const secret = "abC8Q~0123456789abcdefghijklmnopqrstuv"
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Microsoft365{
		Microsoft365: &foundryv1.Microsoft365ConnectorConfig{TenantId: "Contoso.onmicrosoft.com", ClientId: "00000000-0000-0000-0000-000000000001",
			ClientSecret: " " + secret + "\n", Sites: []string{"https://contoso.sharepoint.com/sites/Sales/"}, OneDrive: true}}})
	if err != nil || kind.Name() != "microsoft365" || kind.DisplayName() != "Microsoft 365" || secretless || src.Secret != secret {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	want := `{"tenant_id":"contoso.onmicrosoft.com","client_id":"00000000-0000-0000-0000-000000000001",` +
		`"sites":["https://contoso.sharepoint.com/sites/sales"],"one_drive":true}`
	if err != nil || string(settings) != want || kind.Hint(src.Secret) != "abC…" {
		t.Fatalf("prepare = (%s, %v), hint = %q", settings, err, kind.Hint(src.Secret))
	}
	got, err := configToProto("microsoft365", settings)
	wantConfig := &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Microsoft365{Microsoft365: &foundryv1.Microsoft365ConnectorConfig{
		TenantId: "contoso.onmicrosoft.com", ClientId: "00000000-0000-0000-0000-000000000001",
		Sites: []string{"https://contoso.sharepoint.com/sites/sales"}, OneDrive: true}}}
	if err != nil || !proto.Equal(got, wantConfig) || got.GetMicrosoft365().GetClientSecret() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	// Teams is stored only when on, and comes back as it was sent.
	kind, src, _, err = sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Microsoft365{
		Microsoft365: &foundryv1.Microsoft365ConnectorConfig{TenantId: "contoso.onmicrosoft.com", ClientId: "00000000-0000-0000-0000-000000000001",
			ClientSecret: secret, Teams: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if settings, err = kind.Prepare(src); err != nil || !strings.HasSuffix(string(settings), `"one_drive":false,"teams":true}`) {
		t.Fatalf("prepare = (%s, %v)", settings, err)
	}
	if got, err = configToProto("microsoft365", settings); err != nil || !got.GetMicrosoft365().GetTeams() {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if target, err := kind.(connector.Targeted).Target(settings); err != nil || target != "contoso.onmicrosoft.com/00000000-0000-0000-0000-000000000001" {
		t.Fatalf("target = %q, %v", target, err)
	}
	if _, err := configToProto("microsoft365", json.RawMessage(`{"sites":1}`)); err == nil {
		t.Fatal("configToProto read malformed settings")
	}
	if _, err := kind.Prepare(connector.Source{Secret: "short", Settings: src.Settings}); err == nil {
		t.Fatal("Prepare took a secret too short to be one")
	}
}

// A Databricks connector stores its workspace's host, warehouse, scope,
// cursor columns and, signed in as a service principal, its client ID; its
// OAuth secret or personal access token never comes back. Signing in
// another way, or as another principal, is another target, so the stored
// secret isn't kept for it.
func TestDatabricksConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	in := &foundryv1.DatabricksConnectorConfig{
		WorkspaceUrl: "https://dbc-a1b2c3d4-e5f6.cloud.databricks.com/?o=1", WarehouseId: "abcdef0123456789", Catalogs: []string{"main"},
		Schemas: []string{"main.sales"}, Tables: []string{"main.sales.orders"}, CursorColumns: map[string]string{"main.sales.orders": "updated_at"},
		Auth: &foundryv1.DatabricksConnectorConfig_Oauth{Oauth: &foundryv1.DatabricksOAuth{
			ClientId: "6f1c2b0e-8d3a-4c5e-9f00-0123456789ab", ClientSecret: " dose0123456789abcdef0123456789abcdef\n"}},
	}
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Databricks{Databricks: in}})
	if err != nil || kind.Name() != "databricks" || kind.DisplayName() != "Databricks" || secretless || src.Secret != "dose0123456789abcdef0123456789abcdef" {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil {
		t.Fatal(err)
	}
	got, err := configToProto("databricks", settings)
	want := proto.Clone(in).(*foundryv1.DatabricksConnectorConfig)
	want.WorkspaceUrl, want.GetOauth().ClientSecret = "https://dbc-a1b2c3d4-e5f6.cloud.databricks.com", ""
	if err != nil || !proto.Equal(got.GetDatabricks(), want) {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	oauth, _ := kind.(connector.Targeted).Target(settings)

	in.Auth = &foundryv1.DatabricksConnectorConfig_Token{Token: &foundryv1.DatabricksTokenAuth{Token: "dapi-fake-test-token-0000"}}
	kind, src, _, err = sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Databricks{Databricks: in}})
	if err != nil || src.Secret != "dapi-fake-test-token-0000" {
		t.Fatalf("source = (%s, %v)", src.Settings, err)
	}
	if settings, err = kind.Prepare(src); err != nil {
		t.Fatal(err)
	}
	if got, err := configToProto("databricks", settings); err != nil || got.GetDatabricks().GetToken() == nil || got.GetDatabricks().GetToken().GetToken() != "" {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if token, _ := kind.(connector.Targeted).Target(settings); token == oauth {
		t.Fatalf("a token and a service principal share the target %q", token)
	}

	in.Auth = nil
	if _, _, _, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Databricks{Databricks: in}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a config without its sign-in = %v", err)
	}
}

// A BigQuery connector stores its project (the key's when left empty), its
// datasets, tables and cursor columns; its key never comes back.
func TestBigQueryConnectorConfig(t *testing.T) {
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "acme-analytics", "client_email": "foundry@acme-analytics.iam.gserviceaccount.com",
		"private_key_id": "5c1e0d9f1a2b", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	in := &foundryv1.BigQueryConnectorConfig{ServiceAccountKey: "\n" + string(key) + " ", Datasets: []string{"sales"},
		Tables: []string{"sales.orders"}, CursorColumns: map[string]string{"sales.orders": "updated_at"}}
	kind, src, secretless, err := sourceFromProto(catalog, &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Bigquery{Bigquery: in}})
	if err != nil || kind.Name() != "bigquery" || kind.DisplayName() != "BigQuery" || secretless || src.Secret != string(key) {
		t.Fatalf("source = (%v, %s, %v, %v)", kind, src.Settings, secretless, err)
	}
	settings, err := kind.Prepare(src)
	if err != nil || kind.Hint(src.Secret) != "foundry@acme-analytics.iam.gserviceaccount.com…1a2b" {
		t.Fatalf("prepare = (%s, %v)", settings, err)
	}
	got, err := configToProto("bigquery", settings)
	want := proto.Clone(in).(*foundryv1.BigQueryConnectorConfig)
	want.ServiceAccountKey, want.Project = "", "acme-analytics"
	if err != nil || !proto.Equal(got.GetBigquery(), want) {
		t.Fatalf("config = (%v, %v)", got, err)
	}
	if _, err := configToProto("bigquery", json.RawMessage(`{"datasets":1}`)); err == nil {
		t.Fatal("configToProto read malformed settings")
	}
	if _, err := kind.Prepare(connector.Source{Settings: src.Settings, Secret: "not a key"}); err == nil {
		t.Fatal("Prepare took a secret that is no key")
	}
}

// followUpFails is store with EnqueueConnectorFollowUp failing with err.
type followUpFails struct {
	*connectorStore
	err error
}

func (s *followUpFails) EnqueueConnectorFollowUp(context.Context, *foundrymodel.ConnectorSync) (*foundrymodel.ConnectorSync, error) {
	return nil, s.err
}

// windowQueuedFirst queues a windowed sync just before a connector update
// lands, after the update's check for a live sync.
type windowQueuedFirst struct{ *connectorStore }

func (s windowQueuedFirst) UpdateConnector(ctx context.Context, workspaceID, id string, u foundrymodel.ConnectorUpdate) error {
	if err := s.EnqueueConnectorSync(ctx, &foundrymodel.ConnectorSync{ID: "window", ConnectorID: id, WorkspaceID: workspaceID,
		WindowStart: "2026-01-01", WindowEnd: "2026-01-02"}); err != nil {
		return err
	}
	return s.connectorStore.UpdateConnector(ctx, workspaceID, id, u)
}

// Changed settings still get their full read when a windowed sync slips in.
func TestSettingsSyncBehindAWindow(t *testing.T) {
	ctx := ports.WithActor(context.Background(), person)
	_, stripeURL := newStripeStub(t)
	s, store, _ := connectorService(t, stripeURL, freePlan)
	cfg := stripeConfig("sk_test_x")
	resp, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing", Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	store.syncs = nil
	s.deps.DB = windowQueuedFirst{store}
	cfg.ExcludedTables = &foundryv1.ConnectorExcludedTables{Tables: []string{"customers"}}
	if _, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: resp.GetConnector().GetId(), Config: cfg}); err != nil {
		t.Fatal(err)
	}
	if len(store.syncs) != 2 || store.syncs[1].Mode != foundrymodel.ConnectorSyncFull || store.syncs[1].Origin != foundrymodel.ConnectorSyncSettings {
		t.Fatalf("syncs = %+v", store.syncs)
	}
}

// A save that only adds tables keeps where the change reads start, and what
// the connector holds on its source, and queues a change read. Any other
// change drops both and queues a full read.
func TestSavingAddedTables(t *testing.T) {
	ctx := ports.WithActor(context.Background(), person)
	const cursor = `{"at":"x"}`
	mysql := func(password string, edit func(*foundryv1.DatabaseConnectorConfig)) *foundryv1.ConnectorConfig {
		cfg := mysqlConfig(password)
		cfg.GetMysql().Tables = []string{"orders", "events"}
		cfg.GetMysql().CursorColumns = map[string]string{"orders": "updated_at"}
		if edit != nil {
			edit(cfg.GetMysql())
		}
		return cfg
	}
	stripe := func(key string, excluded ...string) *foundryv1.ConnectorConfig {
		cfg := stripeConfig(key)
		cfg.ExcludedTables = &foundryv1.ConnectorExcludedTables{Tables: excluded}
		return cfg
	}
	for name, tc := range map[string]struct {
		was, now *foundryv1.ConnectorConfig
		added    bool
		// takesNone makes it of a kind that takes no new table into its cursor.
		takesNone bool
	}{
		"a table is no longer left out": {was: stripe("sk_test_x", "customers", "charges"), now: stripe("", "charges"), added: true},
		"none is left out":              {was: stripe("sk_test_x", "customers"), now: stripe(""), added: true},
		"one more is left out":          {was: stripe("sk_test_x", "customers"), now: stripe("", "customers", "charges")},
		"another is left out instead":   {was: stripe("sk_test_x", "customers"), now: stripe("", "charges")},
		"with a new credential":         {was: stripe("sk_test_x", "customers"), now: stripe("sk_test_y")},
		"a table is chosen":             {was: mysql("helix", nil), now: mysql("", func(c *foundryv1.DatabaseConnectorConfig) { c.Tables = append(c.Tables, "users") }), added: true},
		"a table is chosen with its cursor column": {was: mysql("helix", nil), now: mysql("", func(c *foundryv1.DatabaseConnectorConfig) {
			c.Tables, c.CursorColumns["users"] = []string{"users", "events", "orders"}, "id"
		}), added: true},
		"a table is chosen, of a kind that takes none in": {was: mysql("helix", nil), now: mysql("", func(c *foundryv1.DatabaseConnectorConfig) {
			c.Tables = append(c.Tables, "users")
		}), takesNone: true},
		"every table is chosen":          {was: mysql("helix", nil), now: mysql("", func(c *foundryv1.DatabaseConnectorConfig) { c.Tables = nil }), added: true},
		"a table is dropped":             {was: mysql("helix", nil), now: mysql("", func(c *foundryv1.DatabaseConnectorConfig) { c.Tables = c.Tables[:1] })},
		"a table is swapped":             {was: mysql("helix", nil), now: mysql("", func(c *foundryv1.DatabaseConnectorConfig) { c.Tables = []string{"orders", "users"} })},
		"some of every table are chosen": {was: mysql("helix", func(c *foundryv1.DatabaseConnectorConfig) { c.Tables = nil }), now: mysql("", nil)},
		"a held table's cursor column changes": {was: mysql("helix", nil), now: mysql("", func(c *foundryv1.DatabaseConnectorConfig) {
			c.Tables, c.CursorColumns["orders"] = append(c.Tables, "users"), "id"
		})},
		"a held table gains a cursor column": {was: mysql("helix", nil), now: mysql("", func(c *foundryv1.DatabaseConnectorConfig) {
			c.Tables, c.CursorColumns["events"] = append(c.Tables, "users"), "id"
		})},
		"only a cursor column changes": {was: mysql("helix", nil), now: mysql("", func(c *foundryv1.DatabaseConnectorConfig) { c.CursorColumns = nil })},
		"another database is read":     {was: mysql("helix", nil), now: mysql("", func(c *foundryv1.DatabaseConnectorConfig) { c.Tables, c.Database = append(c.Tables, "users"), "other" })},
		"another server is read": {was: mysql("helix", nil), now: mysql("helix", func(c *foundryv1.DatabaseConnectorConfig) {
			c.Tables, c.Host = append(c.Tables, "users"), "db.elsewhere.example"
		})},
	} {
		t.Run(name, func(t *testing.T) {
			_, stripeURL := newStripeStub(t)
			s, store, _ := connectorService(t, stripeURL, proPlan)
			var kinds []connector.Kind
			held := &releasingKind{}
			for _, k := range s.deps.ConnectorCatalog.Kinds() {
				if k.Name() == "mysql" {
					held.Kind, k = k, held
					if !tc.takesNone {
						k = addingKind{releasingKind: held}
					}
				}
				kinds = append(kinds, k)
			}
			s.deps.ConnectorCatalog = connector.NewCatalogOf(kinds...)
			created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Orders", Config: tc.was})
			if err != nil {
				t.Fatal(err)
			}
			id := created.GetConnector().GetId()
			store.syncs, store.rows[id].ChangeCursor = nil, json.RawMessage(cursor)
			if _, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: tc.now}); err != nil {
				t.Fatal(err)
			}
			mode, kept := foundrymodel.ConnectorSyncFull, ""
			if tc.added {
				mode, kept = foundrymodel.ConnectorSyncChanges, cursor
			}
			if len(store.syncs) != 1 || store.syncs[0].Mode != mode || store.syncs[0].Origin != foundrymodel.ConnectorSyncSettings {
				t.Errorf("syncs = %+v, want one that reads %s", store.syncs, mode)
			}
			if got := string(store.rows[id].ChangeCursor); got != kept {
				t.Errorf("cursor = %q, want %q", got, kept)
			}
			if released := len(held.released) > 0; released != (tc.was.GetMysql() != nil && !tc.added) {
				t.Errorf("released = %v", held.released)
			}
		})
	}

	// Another save of the settings lands between this one's read and write.
	t.Run("the settings changed meanwhile", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, proPlan)
		created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing", Config: stripe("sk_test_x", "customers")})
		if err != nil {
			t.Fatal(err)
		}
		id := created.GetConnector().GetId()
		store.rows[id].ChangeCursor = json.RawMessage(cursor)
		s.deps.DB = savedFirst{store}
		if _, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: stripe("")}); err != nil {
			t.Fatal(err)
		}
		if got := store.rows[id].ChangeCursor; got != nil {
			t.Fatalf("cursor = %s", got)
		}
	})

	t.Run("a windowed sync slips in", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, proPlan)
		created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing", Config: stripe("sk_test_x", "customers")})
		if err != nil {
			t.Fatal(err)
		}
		store.syncs = nil
		s.deps.DB = windowQueuedFirst{store}
		if _, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: created.GetConnector().GetId(), Config: stripe("")}); err != nil {
			t.Fatal(err)
		}
		if len(store.syncs) != 2 || store.syncs[1].Mode != foundrymodel.ConnectorSyncChanges || store.syncs[1].Origin != foundrymodel.ConnectorSyncSettings {
			t.Fatalf("syncs = %+v", store.syncs)
		}
	})
}

// addingKind is a releasingKind that takes new tables into its cursor; its
// change reads are never made.
type addingKind struct {
	*releasingKind
	connector.NewTableFollower
}

// savedFirst leaves another table out of a connector just before an update
// of it lands.
type savedFirst struct{ *connectorStore }

func (s savedFirst) UpdateConnector(ctx context.Context, workspaceID, id string, u foundrymodel.ConnectorUpdate) error {
	s.rows[id].ExcludedTables = []string{"charges", "customers"}
	return s.connectorStore.UpdateConnector(ctx, workspaceID, id, u)
}

func TestOnlyAddsTables(t *testing.T) {
	for name, tc := range map[string]struct {
		was, now                 string
		wasExcluded, nowExcluded []string
		want                     bool
	}{
		"nothing changes":                                    {was: `{"tables":["a"]}`, now: `{"tables":["a"]}`},
		"the same tables in another order":                   {was: `{"tables":["a","b"]}`, now: `{"tables":["b","a"]}`},
		"one more":                                           {was: `{"host":"h","tables":["a"]}`, now: `{"tables":["b","a"],"host":"h"}`, want: true},
		"every one":                                          {was: `{"tables":["a"]}`, now: `{}`, want: true},
		"some of every one":                                  {was: `{}`, now: `{"tables":["a"]}`},
		"one swapped":                                        {was: `{"tables":["a"]}`, now: `{"tables":["b"]}`},
		"one more, with its cursor field":                    {was: `{"tables":["a"],"cursor_fields":{"a":"at"}}`, now: `{"tables":["a","b"],"cursor_fields":{"a":"at","b":"at"}}`, want: true},
		"one more, its cursor column replaced":               {was: `{"tables":["a"],"cursor_columns":{"b":"id"}}`, now: `{"tables":["a","b"],"cursor_columns":{"b":"at"}}`, want: true},
		"one more, a held one's cursor column gone":          {was: `{"tables":["a"],"cursor_columns":{"a":"at"}}`, now: `{"tables":["a","b"]}`},
		"fewer left out":                                     {was: `{}`, now: `{}`, wasExcluded: []string{"a", "b"}, nowExcluded: []string{"a"}, want: true},
		"fewer left out, and one more":                       {was: `{}`, now: `{}`, wasExcluded: []string{"a", "b"}, nowExcluded: []string{"a", "c"}},
		"fewer left out of every table, a cursor column new": {was: `{}`, now: `{"cursor_columns":{"a":"at"}}`, wasExcluded: []string{"a"}},
		"one more chosen, one more left out":                 {was: `{"tables":["a"]}`, now: `{"tables":["a","b"]}`, nowExcluded: []string{"c"}},
		"another setting changes too":                        {was: `{"tables":["a"],"history_days":30}`, now: `{"tables":["a","b"],"history_days":90}`},
		"a setting appears":                                  {was: `{"tables":["a"]}`, now: `{"tables":["a","b"],"unpublished":["b"]}`},
		"tables that are no names":                           {was: `{"tables":[{"id":"a"}]}`, now: `{"tables":[{"id":"a"},{"id":"b"}]}`},
		"cursor columns that are no names":                   {was: `{"tables":["a"],"cursor_columns":7}`, now: `{"tables":["a","b"],"cursor_columns":7}`},
		"unreadable settings":                                {was: `[`, now: `{}`, wasExcluded: []string{"a"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := onlyAddsTables(json.RawMessage(tc.was), json.RawMessage(tc.now), tc.wasExcluded, tc.nowExcluded); got != tc.want {
				t.Fatalf("onlyAddsTables = %v", got)
			}
		})
	}
}

// freeSyncEvery is the Free plan's sync interval under s's catalog.
// flooredKind is a kind that syncs no more often than floor (connector.IntervalFloor).
type flooredKind struct {
	connector.Kind
	floor time.Duration
}

func (k flooredKind) MinInterval(connector.Source) time.Duration { return k.floor }

func freeSyncEvery(t *testing.T, s *Service) time.Duration {
	t.Helper()
	return s.foundryCatalog().Free().Sync.Every
}

// A connector of a kind that doesn't choose its tables may leave some out:
// names its test lists, kept sorted and distinct, which a test and every
// answer mark, and a save that changes them queues a sync.
func TestConnectorExcludedTables(t *testing.T) {
	ctx := ports.WithActor(context.Background(), person)
	excluding := func(cfg *foundryv1.ConnectorConfig, tables ...string) *foundryv1.ConnectorConfig {
		cfg = proto.Clone(cfg).(*foundryv1.ConnectorConfig)
		cfg.ExcludedTables = &foundryv1.ConnectorExcludedTables{Tables: tables}
		return cfg
	}
	marked := func(d *foundryv1.ConnectorDiscovery) []string {
		var out []string
		for _, t := range d.GetTables() {
			if t.GetExcluded() {
				out = append(out, t.GetName())
			}
		}
		slices.Sort(out)
		return out
	}
	create := func(t *testing.T, s *Service, cfg *foundryv1.ConnectorConfig) (*foundryv1.ConnectorResponse, error) {
		t.Helper()
		return s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{WorkspaceId: "ws-1", Name: "Billing", Config: cfg})
	}

	t.Run("stores, answers and marks the tables left out", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, freePlan)
		resp, err := create(t, s, excluding(stripeConfig("sk_test_abcdef123456"), "customers", "charges", "customers"))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"charges", "customers"}
		if got := store.rows[resp.GetConnector().GetId()].ExcludedTables; !slices.Equal(got, want) {
			t.Fatalf("stored %v, want %v", got, want)
		}
		if got := resp.GetConnector().GetConfig().GetExcludedTables().GetTables(); !slices.Equal(got, want) {
			t.Fatalf("answered %v", got)
		}
		if got := marked(resp.GetDiscovery()); !slices.Equal(got, want) {
			t.Fatalf("marked %v", got)
		}
		test, err := s.TestConnector(ctx, &foundryv1.TestConnectorRequest{WorkspaceId: "ws-1",
			Config: excluding(stripeConfig("sk_test_abcdef123456"), "customers")})
		if err != nil || !slices.Equal(marked(test.GetDiscovery()), []string{"customers"}) ||
			!slices.Equal(test.GetConfig().GetExcludedTables().GetTables(), []string{"customers"}) {
			t.Fatalf("TestConnector = (%v, %v)", test, err)
		}
		plain, err := create(t, s, stripeConfig("sk_test_abcdef123456"))
		if err != nil || store.rows[plain.GetConnector().GetId()].ExcludedTables != nil ||
			plain.GetConnector().GetConfig().GetExcludedTables() != nil || len(marked(plain.GetDiscovery())) != 0 {
			t.Fatalf("a connector leaving none out = (%v, %v)", plain, err)
		}
	})

	t.Run("refuses a table its test doesn't list", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, freePlan)
		for _, name := range []string{"profiles", "", "Customers"} {
			_, err := create(t, s, excluding(stripeConfig("sk_test_abcdef123456"), "customers", name))
			if status.Code(err) != codes.InvalidArgument || !strings.Contains(status.Convert(err).Message(), "has no table") {
				t.Fatalf("leaving out %q = %v", name, err)
			}
		}
		if len(store.rows) != 0 {
			t.Fatalf("stored %d connectors", len(store.rows))
		}
	})

	t.Run("refuses leaving every table out", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, _, _ := connectorService(t, stripeURL, freePlan)
		test, err := s.TestConnector(ctx, &foundryv1.TestConnectorRequest{WorkspaceId: "ws-1", Config: stripeConfig("sk_test_abcdef123456")})
		if err != nil {
			t.Fatal(err)
		}
		var all []string
		for _, table := range test.GetDiscovery().GetTables() {
			all = append(all, table.GetName())
		}
		if _, err := create(t, s, excluding(stripeConfig("sk_test_abcdef123456"), all...)); status.Code(err) != codes.InvalidArgument ||
			status.Convert(err).Message() != "leave at least one table to sync" {
			t.Fatalf("leaving every table out = %v", err)
		}
	})

	t.Run("refuses a kind that chooses its tables or has none to leave out", func(t *testing.T) {
		s, store, _ := connectorService(t, "http://unused", proPlan)
		for name, cfg := range map[string]*foundryv1.ConnectorConfig{
			"a database":    mysqlConfig("helix"),
			"an API source": {Kind: &foundryv1.ConnectorConfig_Events{Events: &foundryv1.EventsConnectorConfig{}}},
			"Slack through Helix's app": {Kind: &foundryv1.ConnectorConfig_Slack{Slack: &foundryv1.SlackConnectorConfig{
				Credential: &foundryv1.SlackConnectorConfig_HelixApp{HelixApp: &foundryv1.SlackAppCredential{}}}}},
		} {
			cfg = excluding(cfg, "orders")
			if _, err := create(t, s, cfg); status.Code(err) != codes.InvalidArgument {
				t.Fatalf("%s: create = %v", name, err)
			}
			if _, err := s.TestConnector(ctx, &foundryv1.TestConnectorRequest{WorkspaceId: "ws-1", Config: cfg}); status.Code(err) != codes.InvalidArgument {
				t.Fatalf("%s: test = %v", name, err)
			}
		}
		created, err := create(t, s, mysqlConfig("helix"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: created.GetConnector().GetId(),
			Config: excluding(mysqlConfig(""), "orders")})
		if status.Code(err) != codes.InvalidArgument || store.rows[created.GetConnector().GetId()].ExcludedTables != nil {
			t.Fatalf("update = %v", err)
		}
		// Empty is none, which every kind takes.
		if _, err := create(t, s, excluding(mysqlConfig("helix"))); err != nil {
			t.Fatalf("an empty exclusion = %v", err)
		}
	})

	t.Run("an update keeps, replaces and clears them, and queues a sync when they change", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, freePlan)
		created, err := create(t, s, excluding(stripeConfig("sk_test_abcdef123456"), "customers"))
		if err != nil {
			t.Fatal(err)
		}
		id := created.GetConnector().GetId()
		update := func(cfg *foundryv1.ConnectorConfig) []string {
			t.Helper()
			if _, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id, Config: cfg}); err != nil {
				t.Fatal(err)
			}
			return store.rows[id].ExcludedTables
		}
		if got := update(stripeConfig("")); !slices.Equal(got, []string{"customers"}) || len(store.syncs) != 0 {
			t.Fatalf("unset kept %v, syncs %d", got, len(store.syncs))
		}
		if got := update(excluding(stripeConfig(""), "charges", "customers")); !slices.Equal(got, []string{"charges", "customers"}) ||
			len(store.syncs) != 1 || store.syncs[0].Mode != foundrymodel.ConnectorSyncFull {
			t.Fatalf("replaced with %v, syncs %v", got, store.syncs)
		}
		store.syncs = nil
		if got := update(excluding(stripeConfig(""))); got != nil || len(store.syncs) != 1 || store.syncs[0].Mode != foundrymodel.ConnectorSyncChanges {
			t.Fatalf("cleared to %v, syncs %d", got, len(store.syncs))
		}
	})

	// A name the connection leaves out already stays, though its source no
	// longer lists the table.
	t.Run("keeps a stored name the source no longer lists", func(t *testing.T) {
		_, stripeURL := newStripeStub(t)
		s, store, _ := connectorService(t, stripeURL, freePlan)
		created, err := create(t, s, stripeConfig("sk_test_abcdef123456"))
		if err != nil {
			t.Fatal(err)
		}
		id := created.GetConnector().GetId()
		store.rows[id].ExcludedTables = []string{"retired"}
		if _, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: id,
			Config: excluding(stripeConfig(""), "retired", "customers")}); err != nil {
			t.Fatal(err)
		}
		if got := store.rows[id].ExcludedTables; !slices.Equal(got, []string{"customers", "retired"}) {
			t.Fatalf("stored %v", got)
		}
	})
}
