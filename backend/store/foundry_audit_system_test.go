package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/audit"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The events workers write on their own, in the transaction of the change
// they record: the scheduler's queued syncs and Slack's uninstall.

// workspaceEvents is every event of the workspace's log, newest first.
func workspaceEvents(t *testing.T, st store.Store, ws string) []audit.Event {
	t.Helper()
	page, err := st.ListFoundryAuditEvents(context.Background(), audit.Query{WorkspaceID: ws, Limit: 100, Window: audit.DefaultWindow})
	require.NoError(t, err)
	return page.Events
}

// A scheduler pass records one event per workspace whose schedule queued
// syncs, counting them and naming up to audit.MaxIDs connectors in the
// order they were due; the syncs arrivals queue (an API source's, a
// pushed connector's) are not recorded, nor are connectors that already
// had a sync.
func TestQueueDueConnectorSyncsRecordsTheSchedule(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	busy, quiet, big := id26("AUD-SCHED-BUSY"), id26("AUD-SCHED-QUIET"), id26("AUD-SCHED-BIG")
	for _, ws := range []string{busy, quiet, big} {
		createWorkspace(t, ws)
	}
	due := func(ws, tag string, ago time.Duration, pushed bool) string {
		t.Helper()
		at := time.Now().Add(-ago)
		c := &model.Connector{ID: id26("AUD-C-" + tag), WorkspaceID: ws, Kind: "postgres", Name: "Shop " + tag,
			Config: json.RawMessage(`{}`), SecretCiphertext: []byte("sealed"), SecretKeyID: "k1", NextSyncAt: &at, Pushed: pushed}
		require.NoError(t, st.CreateConnector(ctx, c))
		return c.ID
	}
	first, second := due(busy, "B1", 3*time.Hour, false), due(busy, "B2", 2*time.Hour, false)
	due(busy, "PUSHED", 4*time.Hour, true)
	events := newEventSource(busy, "AUD")
	require.NoError(t, st.CreateEventSource(ctx, events, 20))
	dbExec(t, `UPDATE connectors SET next_sync_at=NOW(6) - INTERVAL 1 HOUR WHERE id=?`, events.ID)
	lone := due(quiet, "Q1", time.Hour, false)
	running := due(quiet, "Q2", time.Hour, false)
	require.NoError(t, st.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("AUD-SYNC-Q2"), ConnectorID: running, WorkspaceID: quiet,
		Origin: model.ConnectorSyncManual, Mode: model.ConnectorSyncChanges}))
	var many []string
	for i := range audit.MaxIDs + 1 {
		many = append(many, due(big, fmt.Sprintf("M%02d", i), time.Duration(audit.MaxIDs+1-i)*time.Minute, false))
	}

	queued, err := st.QueueDueConnectorSyncs(ctx, 100, time.Minute)
	require.NoError(t, err)
	require.Equal(t, 2+1+1+1+len(many), queued, "every due connector but the one with a sync")

	scheduled := func(ws string) audit.Event {
		t.Helper()
		got := workspaceEvents(t, st, ws)
		require.Len(t, got, 1, "one event for the workspace's pass")
		ev := got[0]
		assert.Equal(t, audit.ActionConnectorSyncsScheduled, ev.Action)
		assert.Equal(t, audit.System{Worker: audit.WorkerScheduler}, ev.Actor)
		assert.Equal(t, audit.Resource{Type: audit.ResourceTypeWorkspace, ID: ws}, ev.Resource)
		return ev
	}
	b := scheduled(busy)
	assert.Equal(t, 2, b.Details.Count, "the pushed connector's and the API source's syncs aren't the schedule's")
	assert.Equal(t, []string{first, second}, b.Details.IDs, "in the order they were due")
	q := scheduled(quiet)
	assert.Equal(t, 1, q.Details.Count, "a connector with a sync queued nothing")
	assert.Equal(t, []string{lone}, q.Details.IDs)
	m := scheduled(big)
	assert.Equal(t, len(many), m.Details.Count, "the count is every sync")
	assert.Equal(t, many[:audit.MaxIDs], m.Details.IDs, "the ids are the first audit.MaxIDs")

	_, err = st.QueueDueConnectorSyncs(ctx, 100, time.Minute)
	require.NoError(t, err)
	assert.Len(t, workspaceEvents(t, st, busy), 1, "a pass that queues nothing records nothing")
}

// Slack's uninstall of a live install records slack_uninstalled in the
// install's workspace, as the Slack worker's; an unknown team, a repeat of
// the event and a stale one record nothing.
func TestUninstallFoundrySlackTeamRecordsIt(t *testing.T) {
	ctx := context.Background()
	f := newSlackFixture(t, "AUDUN")
	i := f.installed(t)

	out, err := f.db.UninstallFoundrySlackTeam(ctx, "T9", id26("AUD-UN-0"), model.SlackEventDedupe("Ev0"), time.Now())
	require.NoError(t, err)
	require.Equal(t, model.SlackUninstallUnknownTeam, out)
	out, err = f.db.UninstallFoundrySlackTeam(ctx, "T1", id26("AUD-UN-1"), model.SlackEventDedupe("Ev1"), i.UpdatedAt.Add(-2*time.Second))
	require.NoError(t, err)
	require.Equal(t, model.SlackUninstallStale, out)
	assert.Empty(t, workspaceEvents(t, f.db, f.workspaceID), "nothing was uninstalled")

	out, err = f.db.UninstallFoundrySlackTeam(ctx, "T1", id26("AUD-UN-2"), model.SlackEventDedupe("Ev2"), time.Now())
	require.NoError(t, err)
	require.Equal(t, model.SlackUninstallDone, out)
	got := workspaceEvents(t, f.db, f.workspaceID)
	require.Len(t, got, 1)
	assert.Equal(t, audit.ActionSlackUninstalled, got[0].Action)
	assert.Equal(t, audit.System{Worker: audit.WorkerSlack}, got[0].Actor)
	assert.Equal(t, audit.Resource{Type: audit.ResourceTypeSlackInstall, ID: f.workspaceID}, got[0].Resource,
		"the install is named as the API's events name it: by its workspace")

	out, err = f.db.UninstallFoundrySlackTeam(ctx, "T1", id26("AUD-UN-3"), model.SlackEventDedupe("Ev2"), time.Now())
	require.NoError(t, err)
	require.Equal(t, model.SlackUninstallUnknownTeam, out, "the team has no live install any more")
	assert.Len(t, workspaceEvents(t, f.db, f.workspaceID), 1)
}
