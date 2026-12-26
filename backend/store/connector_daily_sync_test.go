package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A daily time the owner changes during a sync stays, though every daily time
// has the same interval.
func TestChangedDailyTimeOutlastsARunningSync(t *testing.T) {
	ctx := context.Background()
	workspaceID := id26("DAILY-WS")
	db := newTestStore(t)
	due := time.Now().Add(-time.Minute)
	c := scheduledConnector(t, db, workspaceID, "daily", &due)
	day := 86400
	chosen := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	update := func(at string, next time.Time) {
		require.NoError(t, db.UpdateConnector(ctx, workspaceID, c.ID, model.ConnectorUpdate{
			Schedule: &model.ConnectorScheduleUpdate{SyncEverySeconds: &day, SyncDailyAt: at, NextSyncAt: &next}}))
	}
	update("02:00 UTC", due)
	require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("DAILY-SYNC"), ConnectorID: c.ID, WorkspaceID: workspaceID}))
	claimed, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
	require.NoError(t, err)
	update("06:00 UTC", chosen)
	stale := time.Now().Add(24 * time.Hour)
	require.NoError(t, db.FinishConnectorSync(ctx, claimed.ID, "worker-1", model.ConnectorSyncOutcome{
		Status: model.ConnectorSyncSucceeded, Mode: model.ConnectorSyncChanges,
		Schedule: &model.ConnectorScheduleOutcome{NextSyncAt: &stale, Every: &day, DailyAt: "02:00 UTC"}}))
	after, err := db.GetConnector(ctx, workspaceID, c.ID)
	require.NoError(t, err)
	require.Equal(t, chosen, after.NextSyncAt.UTC())
}

// A time changed during a run and already due stays scheduled while the run
// holds the connector's slot.
func TestDueTimeOutlastsARunningSync(t *testing.T) {
	ctx := context.Background()
	workspaceID := id26("DAILY-DUE-WS")
	db := newTestStore(t)
	due := time.Now().Add(-time.Minute)
	c := scheduledConnector(t, db, workspaceID, "due", &due)
	require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("DUE-SYNC"), ConnectorID: c.ID, WorkspaceID: workspaceID}))
	_, err := db.QueueDueConnectorSyncs(ctx, 100, time.Minute)
	require.NoError(t, err)
	after, err := db.GetConnector(ctx, workspaceID, c.ID)
	require.NoError(t, err)
	require.NotNil(t, after.NextSyncAt)
}
