package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A cancelled sync ends at once: its worker loses the lease and writes
// nothing more, the connector is free for its next sync, and the schedule
// the scheduler cleared when it queued the sync comes back.
func TestCancelConnectorSync(t *testing.T) {
	workspaceID := id26("CANCEL-WS")

	t.Run("a running sync ends cancelled and its worker loses the lease", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		past := time.Now().Add(-time.Minute)
		c := scheduledConnector(t, db, workspaceID, "run", &past)
		n, err := db.QueueDueConnectorSyncs(ctx, 10, time.Minute)
		require.NoError(t, err)
		require.Equal(t, 1, n)
		claimed, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, claimed)

		// What the attempt wrote before the cancel: one table's snapshot.
		require.NoError(t, db.UpsertConnectorTable(ctx, cancelTable(c, claimed, "customers", "before"), nil, "worker-1"))
		tablesBefore, err := db.ListConnectorTables(ctx, workspaceID, c.ID)
		require.NoError(t, err)
		require.Len(t, tablesBefore, 1)

		next := time.Now().Add(time.Hour)
		cancelled, err := db.CancelConnectorSync(ctx, workspaceID, claimed.ID, &next, time.Hour)
		require.NoError(t, err)
		assert.Equal(t, model.ConnectorSyncCancelled, cancelled.Status)
		assert.NotNil(t, cancelled.FinishedAt)
		assert.Nil(t, cancelled.LeaseOwner)

		assert.ErrorIs(t, db.RenewConnectorSyncLease(ctx, claimed.ID, "worker-1", time.Minute), store.ErrNotFound)
		assert.ErrorIs(t, db.TouchConnectorTable(ctx, c.ID, "charges", claimed.ID, true, "worker-1"), store.ErrNotFound,
			"a write after the cancel is refused")
		assert.ErrorIs(t, db.UpsertConnectorTable(ctx, cancelTable(c, claimed, "customers", "after"), nil, "worker-1"), store.ErrNotFound,
			"no snapshot moves after the cancel")
		assert.ErrorIs(t, db.UpsertConnectorTable(ctx, cancelTable(c, claimed, "invoices", "after"), nil, "worker-1"), store.ErrNotFound,
			"no table is added after the cancel")
		assert.ErrorIs(t, db.UpdateConnectorCursor(ctx, c.ID, 0, json.RawMessage(`{"at":"after"}`), claimed.ID, "worker-1"), store.ErrNotFound,
			"the cursor stays where the last sync left it")
		tablesAfter, err := db.ListConnectorTables(ctx, workspaceID, c.ID)
		require.NoError(t, err)
		require.Len(t, tablesAfter, 1)
		assert.Equal(t, tablesBefore[0].S3Key, tablesAfter[0].S3Key)
		assert.Equal(t, tablesBefore[0].SyncID, tablesAfter[0].SyncID)
		rows := int64(3)
		assert.ErrorIs(t, db.FinishConnectorSync(ctx, claimed.ID, "worker-1",
			model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded, RowsSynced: &rows}), store.ErrNotFound)

		stored, err := db.GetConnector(ctx, workspaceID, c.ID)
		require.NoError(t, err)
		assert.Nil(t, stored.ChangeCursor, "the cursor never moved")
		require.NotNil(t, stored.NextSyncAt, "the scheduler's cleared schedule comes back")
		assert.WithinDuration(t, next, *stored.NextSyncAt, time.Second)
		_, err = db.GetActiveConnectorSync(ctx, workspaceID, c.ID)
		assert.ErrorIs(t, err, store.ErrNotFound, "no sync is live")
		again, err := db.ClaimConnectorSync(ctx, "worker-2", time.Minute, 1)
		require.NoError(t, err)
		assert.Nil(t, again, "a cancelled sync is never claimed")

		second, err := db.CancelConnectorSync(ctx, workspaceID, claimed.ID, nil, time.Hour)
		require.NoError(t, err, "a second cancel returns it")
		assert.Equal(t, model.ConnectorSyncCancelled, second.Status)
		require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("CANCEL-NEXT"), ConnectorID: c.ID, WorkspaceID: workspaceID}),
			"the connector syncs again")
	})

	t.Run("a queued sync's cancel leaves a schedule the owner kept", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		later := time.Now().Add(2 * time.Hour)
		c := scheduledConnector(t, db, workspaceID, "queued", &later)
		require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("CANCEL-Q"), ConnectorID: c.ID, WorkspaceID: workspaceID}))
		next := time.Now().Add(time.Hour)
		cancelled, err := db.CancelConnectorSync(ctx, workspaceID, id26("CANCEL-Q"), &next, time.Hour)
		require.NoError(t, err)
		assert.Equal(t, model.ConnectorSyncCancelled, cancelled.Status)
		stored, err := db.GetConnector(ctx, workspaceID, c.ID)
		require.NoError(t, err)
		require.NotNil(t, stored.NextSyncAt)
		assert.WithinDuration(t, later, *stored.NextSyncAt, time.Second, "a manual sync never cleared the schedule")
	})

	t.Run("cancelling the live sync queues its follow-up instead of a schedule", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		c := scheduledConnector(t, db, workspaceID, "follow", nil)
		live, err := db.EnqueueConnectorFollowUp(ctx, &model.ConnectorSync{ID: id26("CANCEL-LIVE"), ConnectorID: c.ID, WorkspaceID: workspaceID})
		require.NoError(t, err)
		claimed, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		require.Equal(t, live.ID, claimed.ID)
		followUp, err := db.EnqueueConnectorFollowUp(ctx, &model.ConnectorSync{ID: id26("CANCEL-FOLLOW"), ConnectorID: c.ID, WorkspaceID: workspaceID})
		require.NoError(t, err)
		require.NotEqual(t, live.ID, followUp.ID)

		next := time.Now().Add(time.Hour)
		_, err = db.CancelConnectorSync(ctx, workspaceID, live.ID, &next, time.Hour)
		require.NoError(t, err)
		active, err := db.GetActiveConnectorSync(ctx, workspaceID, c.ID)
		require.NoError(t, err)
		assert.Equal(t, followUp.ID, active.ID, "the follow-up is the live sync")
		stored, err := db.GetConnector(ctx, workspaceID, c.ID)
		require.NoError(t, err)
		assert.Nil(t, stored.NextSyncAt, "the follow-up runs now; nothing else is scheduled")
		next2, err := db.ClaimConnectorSync(ctx, "worker-2", time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, next2)
		assert.Equal(t, followUp.ID, next2.ID)
	})

	t.Run("cancelling a follow-up leaves the live sync", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		c := scheduledConnector(t, db, workspaceID, "follow-only", nil)
		live, err := db.EnqueueConnectorFollowUp(ctx, &model.ConnectorSync{ID: id26("CANCEL-L2"), ConnectorID: c.ID, WorkspaceID: workspaceID})
		require.NoError(t, err)
		_, err = db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		followUp, err := db.EnqueueConnectorFollowUp(ctx, &model.ConnectorSync{ID: id26("CANCEL-F2"), ConnectorID: c.ID, WorkspaceID: workspaceID})
		require.NoError(t, err)

		_, err = db.CancelConnectorSync(ctx, workspaceID, followUp.ID, nil, time.Hour)
		require.NoError(t, err)
		active, err := db.GetActiveConnectorSync(ctx, workspaceID, c.ID)
		require.NoError(t, err)
		assert.Equal(t, live.ID, active.ID)
		assert.Equal(t, model.ConnectorSyncRunning, active.Status)
		again, err := db.EnqueueConnectorFollowUp(ctx, &model.ConnectorSync{ID: id26("CANCEL-F3"), ConnectorID: c.ID, WorkspaceID: workspaceID})
		require.NoError(t, err)
		assert.Equal(t, id26("CANCEL-F3"), again.ID, "a new follow-up can be asked for")
	})

	// A table the cancelled sync changed is never compared again: the next
	// sync reads it against the snapshot the cancelled one wrote. So the
	// cancel owes its ontologies the refresh the sync would have at its end.
	t.Run("owes the refreshes of the tables it changed, not those it only read", func(t *testing.T) {
		ctx := context.Background()
		f, connectorID, _ := refreshFixture(t, "CXR")
		c := &model.Connector{
			ID: connectorID, WorkspaceID: f.ontology.WorkspaceID, Kind: "stripe", Name: "Stripe", Config: json.RawMessage(`{}`),
			SecretCiphertext: []byte("sealed"), SecretKeyID: "k1", SecretHint: "sk_test…1234",
		}
		require.NoError(t, f.db.CreateConnector(ctx, c))
		sync := func(tag string) *model.ConnectorSync {
			require.NoError(t, f.db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("CXR-" + tag), ConnectorID: c.ID, WorkspaceID: c.WorkspaceID}))
			claimed, err := f.db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
			require.NoError(t, err)
			require.NotNil(t, claimed)
			return claimed
		}

		read := sync("read")
		require.NoError(t, f.db.UpsertConnectorTable(ctx, cancelTable(c, read, "customers", "read"), nil, "worker-1"))
		_, err := f.db.CancelConnectorSync(ctx, c.WorkspaceID, read.ID, nil, time.Hour)
		require.NoError(t, err)
		assert.Nil(t, f.ontologyNow(t).RefreshDueAt, "a table written with no change batch changed nothing")

		changed := sync("changed")
		key := "ws/customers/changes/cxr"
		require.NoError(t, f.db.UpsertConnectorTable(ctx, cancelTable(c, changed, "customers", "changed"), &model.ConnectorChangeBatch{
			ID: id26("CXR-B"), WorkspaceID: c.WorkspaceID, ConnectorID: c.ID, TableName: "customers", SyncID: changed.ID,
			Kind: model.ConnectorChangesBatch, S3Key: &key, Inserts: 1,
		}, "worker-1"))
		_, err = f.db.CancelConnectorSync(ctx, c.WorkspaceID, changed.ID, nil, time.Hour)
		require.NoError(t, err)
		due := f.ontologyNow(t).RefreshDueAt
		require.NotNil(t, due, "the ontology that reads customers owes a refresh")
		assert.WithinDuration(t, time.Now(), *due, 5*time.Second, "a first refresh is due at once")
	})

	t.Run("a sync that ended, another workspace's or none is refused", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		c := scheduledConnector(t, db, workspaceID, "ended", nil)
		require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("CANCEL-DONE"), ConnectorID: c.ID, WorkspaceID: workspaceID}))
		claimed, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		rows := int64(1)
		require.NoError(t, db.FinishConnectorSync(ctx, claimed.ID, "worker-1", model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded, RowsSynced: &rows}))

		_, err = db.CancelConnectorSync(ctx, workspaceID, claimed.ID, nil, time.Hour)
		assert.ErrorIs(t, err, store.ErrConflict)
		_, err = db.CancelConnectorSync(ctx, id26("CANCEL-OTHER"), claimed.ID, nil, time.Hour)
		assert.ErrorIs(t, err, store.ErrNotFound)
		_, err = db.CancelConnectorSync(ctx, workspaceID, id26("CANCEL-NONE"), nil, time.Hour)
		assert.ErrorIs(t, err, store.ErrNotFound)
	})
}

// cancelTable is a table snapshot sync wrote under key.
func cancelTable(c *model.Connector, sync *model.ConnectorSync, name, key string) *model.ConnectorTable {
	return &model.ConnectorTable{
		ID: id26("CANCEL-TBL-" + name + "-" + key), ConnectorID: c.ID, WorkspaceID: c.WorkspaceID, TableName: name,
		Columns: json.RawMessage(`[{"Name":"id"}]`), PrimaryKey: json.RawMessage(`["id"]`), ForeignKeys: json.RawMessage(`[]`),
		S3Key: "ws/" + name + "/" + key + ".jsonl.gz", RowCount: 3, SyncID: sync.ID, SyncedAt: time.Now(),
	}
}
