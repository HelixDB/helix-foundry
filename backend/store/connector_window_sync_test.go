package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A windowed sync leaves the schedule alone: a next sync stays, one the
// scheduler cleared while it ran is due again, and a paused one stays paused.
func TestWindowSyncKeepsTheSchedule(t *testing.T) {
	ctx := context.Background()
	workspaceID := id26("WINDOW-WS")
	for _, tc := range []struct {
		name   string
		due    bool
		paused string
		manual bool
	}{{name: "a later sync stays"}, {name: "a due one cleared meanwhile", due: true}, {name: "paused stays paused", paused: "refused"},
		{name: "made manual meanwhile", due: true, manual: true}} {
		t.Run(tc.name, func(t *testing.T) {
			db := newTestStore(t)
			at := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
			if tc.due {
				at = time.Now().Add(-time.Minute)
			}
			c := scheduledConnector(t, db, workspaceID, "window", &at)
			if tc.paused != "" {
				require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("REFUSED"), ConnectorID: c.ID, WorkspaceID: workspaceID}))
				_, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
				require.NoError(t, err)
				require.NoError(t, db.FinishConnectorSync(ctx, id26("REFUSED"), "worker-1", model.ConnectorSyncOutcome{
					Status: model.ConnectorSyncFailed, Mode: model.ConnectorSyncChanges,
					Schedule: &model.ConnectorScheduleOutcome{Paused: tc.paused}}))
			}
			require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("WINDOW-SYNC"), ConnectorID: c.ID,
				WorkspaceID: workspaceID, WindowStart: "2026-01-01", WindowEnd: "2026-01-02"}))
			claimed, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
			require.NoError(t, err)
			require.Equal(t, "2026-01-01", claimed.WindowStart)
			_, err = db.QueueDueConnectorSyncs(ctx, 10, time.Minute)
			require.NoError(t, err)
			if tc.manual {
				manual := 0
				require.NoError(t, db.UpdateConnector(ctx, workspaceID, c.ID,
					model.ConnectorUpdate{Schedule: &model.ConnectorScheduleUpdate{SyncEverySeconds: &manual}}))
			}
			before, err := db.GetConnector(ctx, workspaceID, c.ID)
			require.NoError(t, err)
			require.NoError(t, db.FinishConnectorSync(ctx, claimed.ID, "worker-1", model.ConnectorSyncOutcome{
				Status: model.ConnectorSyncSucceeded, Mode: model.ConnectorSyncChanges,
				Schedule: &model.ConnectorScheduleOutcome{Pushed: model.ScheduleRestore{}}}))
			after, err := db.GetConnector(ctx, workspaceID, c.ID)
			require.NoError(t, err)
			switch {
			case tc.manual:
				require.Nil(t, after.NextSyncAt)
			case tc.due:
				require.Nil(t, before.NextSyncAt)
				require.NotNil(t, after.NextSyncAt)
			default:
				require.Equal(t, before.NextSyncAt, after.NextSyncAt)
			}
		})
	}
}

// Cancelling a windowed sync makes the run the scheduler skipped meanwhile due
// at once, not an interval from now.
func TestCancelledWindowSyncKeepsTheDueRun(t *testing.T) {
	ctx := context.Background()
	workspaceID := id26("WINDOW-CANCEL-WS")
	db := newTestStore(t)
	due := time.Now().Add(-time.Minute)
	c := scheduledConnector(t, db, workspaceID, "window", &due)
	require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("WINDOW-SYNC"), ConnectorID: c.ID,
		WorkspaceID: workspaceID, WindowStart: "2026-01-01", WindowEnd: "2026-01-02"}))
	_, err := db.QueueDueConnectorSyncs(ctx, 10, time.Minute)
	require.NoError(t, err)
	next := time.Now().Add(24 * time.Hour)
	_, err = db.CancelConnectorSync(ctx, workspaceID, id26("WINDOW-SYNC"), &next, time.Hour)
	require.NoError(t, err)
	after, err := db.GetConnector(ctx, workspaceID, c.ID)
	require.NoError(t, err)
	require.NotNil(t, after.NextSyncAt)
	require.WithinDuration(t, time.Now(), *after.NextSyncAt, time.Minute)
}
