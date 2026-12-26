package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// unsyncedFixture is a connector with customers and orders synced, and
// f's ontology with refresh on and a current load whose version maps both.
func unsyncedFixture(t *testing.T, tag string) (connectorSync, string) {
	t.Helper()
	c := newConnectorSync(t, newFoundryFixture(t, tag), tag)
	ws := c.ontology.WorkspaceID
	connectorTable(t, ws, c.connector.ID, "customers", tag+"-customers")
	connectorTable(t, ws, c.connector.ID, "orders", tag+"-orders")
	current := c.currentReading(t, tag, []model.OntologyGenerationTable{
		{ConnectorID: c.connector.ID, Table: "customers"}, {ConnectorID: c.connector.ID, Table: "orders"},
	}, []string{generalSetID(c.ontology.ID)})
	def, err := json.Marshal(map[string]string{"format": "agent_bundle", "mappings_toml": fmt.Sprintf(
		"[mappings.customers]\nsource = %q\n[mappings.orders]\nsource = %q\n",
		model.TableSourceID(c.connector.ID, "customers"), model.TableSourceID(c.connector.ID, "orders"))})
	require.NoError(t, err)
	_, err = testDB.Exec(`UPDATE foundry_ontology_versions SET definition=? WHERE id=?`, string(def), id26("FV-"+tag))
	require.NoError(t, err)
	return c, current
}

// A refresh of a version that maps a table no longer synced fails for good
// (the graph worker names the table): the removal that made it so owes it
// once, it fails once, and the current load serves on. Syncs of the
// version's other tables owe none, so it doesn't fail again every refresh
// interval, until the table syncs again.
func TestFoundryRefreshOfAnUnsyncedMappedTable(t *testing.T) {
	// With every mapped table synced, a sync owes a refresh as always.
	t.Run("owes a refresh while every mapped table is synced", func(t *testing.T) {
		ctx := context.Background()
		c, _ := unsyncedFixture(t, "UNSA")
		require.NoError(t, c.db.OweFoundryRefreshes(ctx, c.ontology.WorkspaceID, c.connector.ID, c.sync.ID, []string{"orders"}, time.Millisecond))
		assert.NotNil(t, c.ontologyNow(t).RefreshDueAt)
	})

	// The apply fails before its tables are in; the full load it would hand
	// over to would fail the same way, so none is queued.
	t.Run("a failed apply hands over to no full load", func(t *testing.T) {
		ctx := context.Background()
		c, current := unsyncedFixture(t, "UNSB")
		ws := c.ontology.WorkspaceID
		removed, err := c.db.DropExcludedConnectorTables(ctx, ws, c.connector.ID, []string{"customers"}, c.sync.ID, syncWorker)
		require.NoError(t, err)
		require.Equal(t, []string{"customers"}, removed)
		require.NotNil(t, c.ontologyNow(t).RefreshDueAt, "the removal owes the refresh that says why")

		queued, err := c.db.QueueFoundryRefresh(ctx, ws, c.ontology.ID, applyJob("UNSB"))
		require.NoError(t, err)
		require.True(t, queued)
		job := c.claimed(t, "w2", id26("AJ-UNSB"))
		handover := next("UNSB")
		handover.RefreshID = id26("AR-UNSB")
		_, err = c.db.FinishFoundryGraphJob(ctx, job.ID, "w2", model.FoundryGraphJobOutcome{
			Status: model.FoundryGraphJobFailed, Error: `the table "Granola UNSB / customers" this version maps is no longer synced`, Next: handover,
		})
		require.NoError(t, err)

		assert.Nil(t, c.liveJob(t), "no full refresh load follows")
		o := c.ontologyNow(t)
		require.NotNil(t, o.CurrentLoadID)
		assert.Equal(t, current, *o.CurrentLoadID, "the current load serves on")
		assert.Nil(t, o.RefreshDueAt)
		assert.Equal(t, model.FoundryLoadReady, c.loadStatus(t, current))
		loads, err := c.db.ListFoundryLoads(ctx, c.ontology.ID)
		require.NoError(t, err)
		assert.Len(t, loads, 1)

		require.NoError(t, c.db.OweFoundryRefreshes(ctx, ws, c.connector.ID, c.sync.ID, []string{"orders"}, time.Millisecond))
		assert.Nil(t, c.ontologyNow(t).RefreshDueAt, "a sync of another table owes no refresh that can't succeed")
	})

	// With apply off, the refresh is a full load: it fails once, the load it
	// refreshed stays current, and nothing is owed again until the table
	// syncs again.
	t.Run("a failed refresh load is owed again only once the table syncs", func(t *testing.T) {
		ctx := context.Background()
		c, current := unsyncedFixture(t, "UNSC")
		ws := c.ontology.WorkspaceID
		_, err := c.db.DropExcludedConnectorTables(ctx, ws, c.connector.ID, []string{"customers"}, c.sync.ID, syncWorker)
		require.NoError(t, err)
		queued, err := c.db.QueueFoundryRefresh(ctx, ws, c.ontology.ID, refreshJob("UNSC"))
		require.NoError(t, err)
		require.True(t, queued)
		c.claimed(t, "w2", id26("RJ-UNSC"))
		c.ended(t, "w2", id26("RJ-UNSC"), model.FoundryGraphJobFailed, next("UNSC"))

		o := c.ontologyNow(t)
		require.NotNil(t, o.CurrentLoadID)
		assert.Equal(t, current, *o.CurrentLoadID, "the current load serves on")
		assert.Equal(t, model.FoundryLoadFailed, c.loadStatus(t, id26("RJ-UNSC")))
		assert.Nil(t, o.RefreshDueAt)
		assert.Nil(t, c.liveJob(t))

		require.NoError(t, c.db.OweFoundryRefreshes(ctx, ws, c.connector.ID, c.sync.ID, []string{"orders"}, time.Millisecond))
		assert.Nil(t, c.ontologyNow(t).RefreshDueAt, "a sync of another table owes none")

		_, err = testDB.Exec(`INSERT INTO connector_tables (id, connector_id, workspace_id, table_name, columns, primary_key, foreign_keys,
  s3_key, row_count, sync_id, synced_at, change_seq) VALUES (?, ?, ?, 'customers', '[]', '[]', '[]', 'UNSC-customers-again', 1, ?, NOW(6), 2)`,
			id26("CT-UNSC-again"), c.connector.ID, ws, c.sync.ID)
		require.NoError(t, err)
		require.NoError(t, c.db.OweFoundryRefreshes(ctx, ws, c.connector.ID, c.sync.ID, []string{"customers"}, time.Millisecond))
		assert.NotNil(t, c.ontologyNow(t).RefreshDueAt, "synced again, the refresh can succeed")
	})

	// A version maps a table by its exact name, so one whose name changed by
	// case alone is as gone as any renamed one.
	t.Run("a table renamed by case alone is no longer synced", func(t *testing.T) {
		ctx := context.Background()
		c, _ := unsyncedFixture(t, "UNSE")
		ws := c.ontology.WorkspaceID
		require.NoError(t, c.db.UpsertConnectorTable(ctx, &model.ConnectorTable{ID: id26("CT-UNSE-renamed"), ConnectorID: c.connector.ID, WorkspaceID: ws,
			TableName: "Customers", Columns: json.RawMessage(`[]`), PrimaryKey: json.RawMessage(`[]`), ForeignKeys: json.RawMessage(`[]`),
			S3Key: "UNSE-Customers", SyncID: c.sync.ID, SyncedAt: time.Now()}, nil, syncWorker))
		require.NoError(t, c.db.OweFoundryRefreshes(ctx, ws, c.connector.ID, c.sync.ID, []string{"Customers", "orders"}, time.Millisecond))
		assert.Nil(t, c.ontologyNow(t).RefreshDueAt, "a sync of another table owes no refresh that can't succeed")
	})

	// Deleting the connector owes the refresh that says why, once.
	t.Run("a deleted connector owes the refresh once", func(t *testing.T) {
		ctx := context.Background()
		c, _ := unsyncedFixture(t, "UNSD")
		ws := c.ontology.WorkspaceID
		require.NoError(t, c.db.FinishConnectorSync(ctx, c.sync.ID, syncWorker, model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded}))
		require.NoError(t, c.db.DeleteConnector(ctx, ws, c.connector.ID))
		assert.NotNil(t, c.ontologyNow(t).RefreshDueAt)
	})
}
