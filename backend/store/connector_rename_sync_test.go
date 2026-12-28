package store_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/syncer"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// tableSyncs is a connection of kind on MySQL, for tests of the tables its
// syncs leave it holding.
type tableSyncs struct {
	db            store.Store
	ws, connector string
	sealed        []byte
	keyID         string
	bucket        *syncBucket
	syncer        *syncer.Syncer
}

func newTableSyncs(t *testing.T, kind string, settings json.RawMessage, secret string) tableSyncs {
	t.Helper()
	db := newTestStore(t)
	ws, connectorID := id26("RCR-WS"), id26("RCR-CONN")
	createWorkspace(t, ws)
	keys, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)})
	require.NoError(t, err)
	sealed, keyID, err := keys.Seal([]byte(secret), connector.SecretContext(connectorID))
	require.NoError(t, err)
	require.NoError(t, db.CreateConnector(context.Background(), &model.Connector{ID: connectorID, WorkspaceID: ws, Kind: kind, Name: "Helpdesk",
		Config: settings, SecretCiphertext: sealed, SecretKeyID: keyID, SecretHint: "…"}))
	plans := config.DefaultPlans()
	for i := range plans {
		plans[i].Kinds = append(plans[i].Kinds, kind)
	}
	planCatalog, err := foundryplan.NewCatalog(plans, nil)
	require.NoError(t, err)
	bucket := &syncBucket{objects: map[string][]byte{}}
	return tableSyncs{db: db, ws: ws, connector: connectorID, sealed: sealed, keyID: keyID, bucket: bucket, syncer: &syncer.Syncer{
		DB: db, Catalog: connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{}),
		Keys: keys, PlanCatalog: planCatalog, Refresh: db, Snapshots: bucket, MaxRows: 100, MaxBytes: 1 << 20, TempDir: t.TempDir(),
		Documents: bucket, MaxDocumentBytes: 1 << 20, MaxPDFBytes: 3 << 20, MaxPerStream: 1000, PurgeGrace: time.Hour,
		MonthBudget: func(time.Time) model.FoundryGraphBudget { return noBudget },
	}}
}

// run runs a sync to its end and returns the tables held after it, each with
// its rows, the tables it says it changed, and its error.
func (c tableSyncs) run(t *testing.T, tag string) (held map[string]int64, changed []string, err error) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, c.db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("RCR-" + tag), ConnectorID: c.connector, WorkspaceID: c.ws, Mode: model.ConnectorSyncFull}))
	claimed, err := c.db.ClaimConnectorSync(ctx, syncWorker, time.Minute, 1)
	require.NoError(t, err)
	require.NotNil(t, claimed)
	res, runErr := c.syncer.Run(ctx, claimed)
	require.NoError(t, c.db.FinishConnectorSync(ctx, claimed.ID, syncWorker, model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded, RowsSynced: &res.Rows}))
	replaced, _, err := c.db.ListReplacedSnapshots(ctx, time.Now().Add(time.Minute), model.ReplacedSnapshotCursor{}, 100)
	require.NoError(t, err)
	tables, err := c.db.ListConnectorTables(ctx, c.ws, c.connector)
	require.NoError(t, err)
	held = map[string]int64{}
	for _, tbl := range tables {
		held[tbl.TableName] = tbl.RowCount
		assert.Contains(t, c.bucket.objects, tbl.S3Key)
		for _, r := range replaced {
			assert.NotEqual(t, r.S3Key, tbl.S3Key, "the sweep would delete a snapshot %s holds", tbl.TableName)
		}
	}
	return held, res.Changed, runErr
}

// A REST definition whose tables' names change by case alone, end to end on
// MySQL, which matches names whatever their case: the next sync holds both
// tables under their new names with what it read, and the one after keeps them.
func TestRESTRenameByCaseKeepsTheTables(t *testing.T) {
	rows := `{"id":1},{"id":2}`
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tickets" {
			fmt.Fprintf(w, `{"data":[%s]}`, rows)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":7}]}`)
	}))
	t.Cleanup(server.Close)
	original := http.DefaultTransport
	transport := original.(*http.Transport).Clone()
	transport.DialTLSContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&tls.Dialer{Config: server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = original
		transport.CloseIdleConnections()
	})

	kind, err := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{}).Kind("rest")
	require.NoError(t, err)
	const definition = `{"url":"https://helpdesk.example","auth":"bearer",
"root":{"name":"Tickets","path":"/tickets","rows":"data","key":["id"]},
"child":{"name":"Messages","path":"/tickets/{id}/messages","rows":"data","key":["id"]}}`
	settings, err := kind.Prepare(connector.Source{Settings: json.RawMessage(definition), Secret: "token"})
	require.NoError(t, err)
	c := newTableSyncs(t, "rest", settings, "token")

	held, changed, err := c.run(t, "FIRST")
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"Tickets": 2, "Messages": 2}, held)
	assert.ElementsMatch(t, []string{"Tickets", "Messages"}, changed)

	settings, err = kind.Prepare(connector.Source{Settings: json.RawMessage(strings.NewReplacer("Tickets", "tickets", "Messages", "messages").Replace(definition)), Secret: "token"})
	require.NoError(t, err)
	require.NoError(t, c.db.UpdateConnector(context.Background(), c.ws, c.connector, model.ConnectorUpdate{Config: settings,
		SecretCiphertext: c.sealed, SecretKeyID: c.keyID, SecretHint: "…"}))
	rows += `,{"id":3}`
	held, changed, err = c.run(t, "RENAMED")
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"tickets": 3, "messages": 3}, held)
	assert.ElementsMatch(t, []string{"tickets", "messages"}, changed)

	held, changed, err = c.run(t, "AGAIN")
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"tickets": 3, "messages": 3}, held)
	assert.Empty(t, changed, "nothing changed since")
}

// PostgreSQL tables whose names MySQL takes as one, by more than case: the
// connection holds the same one after every sync, whose rows and snapshot
// are its own, and the other fails alone until the source drops the one held.
func TestSyncHoldsOneOfTablesMySQLTakesAsOne(t *testing.T) {
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, "postgres://helix:helix@127.0.0.1:5433/postgres?sslmode=disable")
	if err != nil {
		t.Skipf("no test PostgreSQL (%v); run `docker compose -f compose.test.yaml up -d --wait`", err)
	}
	t.Cleanup(func() { admin.Close(context.Background()) })
	database := fmt.Sprintf("table_twins_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE DATABASE "+database)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP DATABASE "+database+" WITH (FORCE)") })
	source, err := pgx.Connect(ctx, fmt.Sprintf("postgres://helix:helix@127.0.0.1:5433/%s?sslmode=disable", database))
	require.NoError(t, err)
	t.Cleanup(func() { source.Close(context.Background()) })
	_, err = source.Exec(ctx, `CREATE TABLE cafe (id int PRIMARY KEY); INSERT INTO cafe VALUES (1);
CREATE TABLE "café" (id int PRIMARY KEY); INSERT INTO "café" VALUES (1), (2);
CREATE TABLE orders (id int PRIMARY KEY); INSERT INTO orders VALUES (1), (2), (3);`)
	require.NoError(t, err)
	settings, err := json.Marshal(connector.DatabaseSettings{Host: "127.0.0.1", Port: 5433, Database: database, User: "helix", Schema: "public",
		DisableTLS: true})
	require.NoError(t, err)
	c := newTableSyncs(t, "postgres", settings, "helix")

	for _, tag := range []string{"FIRST", "SECOND", "THIRD", "WIDENED"} {
		if tag == "WIDENED" {
			_, err = source.Exec(ctx, `ALTER TABLE cafe ALTER id TYPE bigint; ALTER TABLE "café" ALTER id TYPE bigint`)
			require.NoError(t, err)
		}
		held, _, err := c.run(t, tag)
		assert.Equal(t, map[string]int64{"cafe": 1, "orders": 3}, held, tag)
		var failed *syncer.Failure
		if assert.ErrorAs(t, err, &failed, tag) {
			assert.True(t, failed.TablesFailed, tag)
			assert.Equal(t, "table café can't be synced: its name differs from table cafe's by no more than case, accents or symbols, "+
				"and a connection holds only one of them; leave one out; the other tables synced", failed.Message, tag)
		}
	}

	_, err = source.Exec(ctx, `DROP TABLE cafe`)
	require.NoError(t, err)
	held, _, err := c.run(t, "ALONE")
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"café": 2, "orders": 3}, held)
}
