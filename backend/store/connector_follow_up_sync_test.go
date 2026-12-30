package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The issue's publisher (#518), end to end against PostgreSQL
// (compose.test.yaml's, on 5433; skipped without it) and MySQL: a sync is
// reading the warehouse when a publication commits to both of its tables,
// and the publisher then asks for a follow-up. The running sync reads both
// tables as they were before the commit (its one snapshot), and the
// follow-up, which no worker may claim until that sync ends, reads both as
// the publication left them.
func TestFollowUpReadsThePublication(t *testing.T) {
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, "postgres://helix:helix@127.0.0.1:5433/postgres?sslmode=disable")
	if err != nil {
		t.Skipf("no test PostgreSQL (%v); run `docker compose -f compose.test.yaml up -d --wait`", err)
	}
	t.Cleanup(func() { admin.Close(context.Background()) })
	database := fmt.Sprintf("follow_up_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE DATABASE "+database)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP DATABASE "+database+" WITH (FORCE)") })
	warehouse, err := pgx.Connect(ctx, fmt.Sprintf("postgres://helix:helix@127.0.0.1:5433/%s?sslmode=disable", database))
	require.NoError(t, err)
	t.Cleanup(func() { warehouse.Close(context.Background()) })
	_, err = warehouse.Exec(ctx, `CREATE TABLE a_orders (id int PRIMARY KEY, publication int NOT NULL);
CREATE TABLE b_lines (id int PRIMARY KEY, publication int NOT NULL);
INSERT INTO a_orders VALUES (1, 1); INSERT INTO b_lines VALUES (1, 1);`)
	require.NoError(t, err)

	db := newTestStore(t)
	ws, connectorID := id26("FUP-WS"), id26("FUP-CONN")
	createWorkspace(t, ws)
	keys, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)})
	require.NoError(t, err)
	sealed, keyID, err := keys.Seal([]byte("helix"), connector.SecretContext(connectorID))
	require.NoError(t, err)
	settings, err := json.Marshal(connector.DatabaseSettings{Host: "127.0.0.1", Port: 5433, Database: database, User: "helix", Schema: "public",
		DisableTLS: true})
	require.NoError(t, err)
	require.NoError(t, db.CreateConnector(ctx, &model.Connector{ID: connectorID, WorkspaceID: ws, Kind: "postgres", Name: "Warehouse",
		Config: settings, SecretCiphertext: sealed, SecretKeyID: keyID, SecretHint: "…"}))
	plans := config.DefaultPlans()
	for i := range plans {
		plans[i].Kinds = append(plans[i].Kinds, "postgres")
	}
	planCatalog, err := foundryplan.NewCatalog(plans, nil)
	require.NoError(t, err)
	bucket := &syncBucket{objects: map[string][]byte{}}
	s := &syncer.Syncer{
		DB: db, Catalog: connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{}),
		Keys: keys, PlanCatalog: planCatalog, Refresh: db, Snapshots: bucket, MaxRows: 100, MaxBytes: 1 << 20, TempDir: t.TempDir(),
		Documents: bucket, MaxDocumentBytes: 1 << 20, MaxPDFBytes: 3 << 20, MaxPerStream: 1000, PurgeGrace: time.Hour,
		MonthBudget: func(time.Time) model.FoundryGraphBudget { return noBudget },
	}
	// rowsRead are the rows each table's snapshot holds now.
	rowsRead := func() map[string]int64 {
		t.Helper()
		tables, err := db.ListConnectorTables(ctx, ws, connectorID)
		require.NoError(t, err)
		out := map[string]int64{}
		for _, tbl := range tables {
			out[tbl.TableName] = tbl.RowCount
		}
		return out
	}
	// finish runs a claimed sync to its end, succeeded.
	finish := func(claimed *model.ConnectorSync, run func() (syncer.Result, error)) {
		t.Helper()
		res, err := run()
		require.NoError(t, err)
		rows := res.Rows
		require.NoError(t, db.FinishConnectorSync(ctx, claimed.ID, syncWorker, model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded, RowsSynced: &rows}))
	}

	live, err := db.EnqueueConnectorFollowUp(ctx, &model.ConnectorSync{ID: id26("FUP-LIVE"), ConnectorID: connectorID, WorkspaceID: ws, Mode: model.ConnectorSyncFull})
	require.NoError(t, err)
	claimed, err := db.ClaimConnectorSync(ctx, syncWorker, time.Minute, 1)
	require.NoError(t, err)
	require.Equal(t, live.ID, claimed.ID)

	// The publisher's transaction holds b_lines, so the sync reads a_orders
	// (taking its snapshot) and waits on b_lines.
	publication, err := warehouse.Begin(ctx)
	require.NoError(t, err)
	_, err = publication.Exec(ctx, "LOCK TABLE b_lines IN ACCESS EXCLUSIVE MODE")
	require.NoError(t, err)
	type ran struct {
		res syncer.Result
		err error
	}
	done := make(chan ran, 1)
	go func() {
		res, err := s.Run(ctx, claimed)
		done <- ran{res, err}
	}()
	var early *ran
	require.Eventually(t, func() bool {
		select {
		case r := <-done:
			early = &r
			return true
		default:
		}
		var waiting int
		err := admin.QueryRow(ctx, `SELECT COUNT(*) FROM pg_stat_activity WHERE datname=$1 AND wait_event_type='Lock'`, database).Scan(&waiting)
		return err == nil && waiting == 1
	}, 30*time.Second, 50*time.Millisecond, "the sync waits on b_lines")
	if early != nil {
		t.Fatalf("the sync ended before it reached b_lines: %v", early.err)
	}
	_, err = publication.Exec(ctx, "INSERT INTO a_orders VALUES (2, 2); INSERT INTO b_lines VALUES (2, 2)")
	require.NoError(t, err)
	require.NoError(t, publication.Commit(ctx))

	// The publisher's last step, once its transaction committed.
	followUp, err := db.EnqueueConnectorFollowUp(ctx, &model.ConnectorSync{ID: id26("FUP-NEXT"), ConnectorID: connectorID, WorkspaceID: ws, Mode: model.ConnectorSyncFull})
	require.NoError(t, err)
	assert.NotEqual(t, live.ID, followUp.ID, "the running sync may have read the old state")
	none, err := db.ClaimConnectorSync(ctx, "another-worker", time.Minute, 1)
	require.NoError(t, err)
	assert.Nil(t, none, "the follow-up waits for the running sync")

	finish(claimed, func() (syncer.Result, error) { r := <-done; return r.res, r.err })
	assert.Equal(t, map[string]int64{"a_orders": 1, "b_lines": 1}, rowsRead(), "the running sync read both tables before the publication")

	next, err := db.ClaimConnectorSync(ctx, syncWorker, time.Minute, 1)
	require.NoError(t, err)
	require.NotNil(t, next)
	require.Equal(t, followUp.ID, next.ID)
	finish(next, func() (syncer.Result, error) { return s.Run(ctx, next) })
	assert.Equal(t, map[string]int64{"a_orders": 2, "b_lines": 2}, rowsRead(), "the follow-up read the whole publication")
	_, err = db.GetActiveConnectorSync(ctx, ws, connectorID)
	assert.Error(t, err, "nothing is live once it ends")
}
