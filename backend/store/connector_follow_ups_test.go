package store_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A publisher asks for the one sync that reads the source no earlier than
// its request (EnqueueConnectorFollowUp): a new one, the live one while it has
// never started, or the follow-up that waits for the live one to end.
func TestConnectorFollowUps(t *testing.T) {
	ws, connectorID := id26("FU-WS"), id26("FU-CONN")
	ask := func(t *testing.T, db store.Store, tag string, mode model.ConnectorSyncMode) *model.ConnectorSync {
		t.Helper()
		got, err := db.EnqueueConnectorFollowUp(context.Background(), &model.ConnectorSync{ID: id26("FU-" + tag), ConnectorID: connectorID, WorkspaceID: ws, Mode: mode})
		require.NoError(t, err)
		return got
	}
	// fresh is an empty store holding the connector.
	fresh := func(t *testing.T) store.Store {
		t.Helper()
		db := newTestStore(t)
		connectorRow(t, db, ws, connectorID)
		return db
	}
	// running is a store whose connector has a sync running, and that sync.
	running := func(t *testing.T) (store.Store, *model.ConnectorSync) {
		t.Helper()
		db := fresh(t)
		require.NoError(t, db.EnqueueConnectorSync(context.Background(), &model.ConnectorSync{ID: id26("FU-LIVE"), ConnectorID: connectorID, WorkspaceID: ws}))
		claimed, err := db.ClaimConnectorSync(context.Background(), syncWorker, time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, claimed)
		return db, claimed
	}
	activeKey := func(t *testing.T, syncID string) *int {
		t.Helper()
		var key *int
		require.NoError(t, testDB.QueryRow(`SELECT active_key FROM connector_syncs WHERE id=?`, syncID).Scan(&key))
		return key
	}
	followUps := func(t *testing.T) int {
		t.Helper()
		var n int
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM connector_syncs WHERE connector_id=? AND active_key=2`, connectorID).Scan(&n))
		return n
	}

	t.Run("queues a new sync when none is live", func(t *testing.T) {
		db := fresh(t)
		got := ask(t, db, "A", model.ConnectorSyncFull)
		assert.Equal(t, id26("FU-A"), got.ID)
		assert.Equal(t, model.ConnectorSyncQueued, got.Status)
		assert.Equal(t, model.ConnectorSyncFull, got.Mode)
		assert.Equal(t, model.ConnectorSyncManual, got.Origin, "a manual sync unless it says otherwise")
		active, err := db.GetActiveConnectorSync(context.Background(), ws, connectorID)
		require.NoError(t, err)
		assert.Equal(t, got.ID, active.ID, "the live sync")
		assert.Equal(t, model.ConnectorSyncChanges, ask(t, fresh(t), "B", "").Mode, "changes unless it asks for full")
	})

	// A sync that has never started takes its snapshot after the request.
	t.Run("answers the live sync while it has never started, read in full once asked", func(t *testing.T) {
		db := fresh(t)
		require.NoError(t, db.EnqueueConnectorSync(context.Background(), &model.ConnectorSync{ID: id26("FU-SCHED"), ConnectorID: connectorID, WorkspaceID: ws,
			Origin: model.ConnectorSyncSchedule}))
		got := ask(t, db, "A", model.ConnectorSyncChanges)
		assert.Equal(t, id26("FU-SCHED"), got.ID)
		assert.Equal(t, model.ConnectorSyncChanges, got.Mode)
		got = ask(t, db, "B", model.ConnectorSyncFull)
		assert.Equal(t, id26("FU-SCHED"), got.ID)
		assert.Equal(t, model.ConnectorSyncFull, got.Mode, "upgraded to full")
		assert.Equal(t, model.ConnectorSyncSchedule, got.Origin, "its origin stays")
		got = ask(t, db, "C", model.ConnectorSyncChanges)
		assert.Equal(t, model.ConnectorSyncFull, got.Mode, "never downgraded")
		stored, err := db.GetConnectorSync(context.Background(), ws, id26("FU-SCHED"))
		require.NoError(t, err)
		assert.Equal(t, model.ConnectorSyncFull, stored.Mode)
		assert.Zero(t, followUps(t))
		var rows int
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM connector_syncs`).Scan(&rows))
		assert.Equal(t, 1, rows, "nothing else queued")
	})

	t.Run("a running sync gets one follow-up, shared and upgraded", func(t *testing.T) {
		db, live := running(t)
		first := ask(t, db, "A", model.ConnectorSyncChanges)
		assert.NotEqual(t, live.ID, first.ID)
		assert.Equal(t, model.ConnectorSyncQueued, first.Status)
		assert.Nil(t, first.StartedAt)
		assert.Equal(t, 2, *activeKey(t, first.ID))
		second := ask(t, db, "B", model.ConnectorSyncFull)
		assert.Equal(t, first.ID, second.ID, "every request shares it")
		assert.Equal(t, model.ConnectorSyncFull, second.Mode, "changes to full")
		assert.Equal(t, 1, followUps(t))
		active, err := db.GetActiveConnectorSync(context.Background(), ws, connectorID)
		require.NoError(t, err)
		assert.Equal(t, live.ID, active.ID, "the running sync stays the live one")
		assert.ErrorIs(t, db.EnqueueConnectorSync(context.Background(), &model.ConnectorSync{ID: id26("FU-X"), ConnectorID: connectorID, WorkspaceID: ws}),
			store.ErrConflict, "a plain request is still refused")
	})

	// A worker recording a table holds its sync's row, then waits for the
	// connector (withConnectorSyncLease, then shareLiveConnector): a request
	// that held the connector while it waited for that row deadlocked it.
	t.Run("never waits for a worker holding the running sync", func(t *testing.T) {
		db, live := running(t)
		worker, err := testDB.BeginTx(context.Background(), nil)
		require.NoError(t, err)
		defer func() { _ = worker.Rollback() }()
		var locked string
		require.NoError(t, worker.QueryRow(`SELECT id FROM connector_syncs WHERE id=? FOR UPDATE`, live.ID).Scan(&locked))
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		followUp, err := db.EnqueueConnectorFollowUp(ctx, &model.ConnectorSync{ID: id26("FU-HELD"), ConnectorID: connectorID, WorkspaceID: ws})
		require.NoError(t, err, "answered without the running sync's row")
		assert.Equal(t, id26("FU-HELD"), followUp.ID)
		require.NoError(t, worker.QueryRow(`SELECT id FROM connectors WHERE id=? FOR SHARE`, connectorID).Scan(&locked))
		require.NoError(t, worker.Commit(), "the worker records its table")
		require.NoError(t, db.FinishConnectorSync(context.Background(), live.ID, syncWorker,
			model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded, RowsSynced: ptr(int64(1))}))
		assert.Equal(t, 1, *activeKey(t, followUp.ID), "promoted once it ends")
	})

	// A started sync given back, or queued for a retry, keeps what it read.
	t.Run("a started sync queued again gets a follow-up", func(t *testing.T) {
		for name, requeue := range map[string]func(store.Store, string) error{
			"given back by a stopping worker": func(db store.Store, id string) error {
				return db.RequeueConnectorSync(context.Background(), id, syncWorker)
			},
			"waiting for its retry": func(db store.Store, id string) error {
				at := time.Now().Add(-time.Second)
				return db.FinishConnectorSync(context.Background(), id, syncWorker, model.ConnectorSyncOutcome{RetryAt: &at, Error: "stripe 500"})
			},
		} {
			db, live := running(t)
			require.NoError(t, requeue(db, live.ID), name)
			stored, err := db.GetConnectorSync(context.Background(), ws, live.ID)
			require.NoError(t, err)
			require.Equal(t, model.ConnectorSyncQueued, stored.Status, name)
			got := ask(t, db, "A", model.ConnectorSyncFull)
			assert.NotEqual(t, live.ID, got.ID, name)
			assert.Equal(t, 2, *activeKey(t, got.ID), name)
		}
	})

	t.Run("parallel requests share one follow-up", func(t *testing.T) {
		db, _ := running(t)
		answers := parallelAsks(t, db, ws, connectorID)
		for _, id := range answers {
			assert.Equal(t, answers[0], id)
		}
		assert.Equal(t, 1, followUps(t))
	})

	t.Run("parallel requests with none live share one new sync", func(t *testing.T) {
		db := fresh(t)
		answers := parallelAsks(t, db, ws, connectorID)
		for _, id := range answers {
			assert.Equal(t, answers[0], id)
		}
		var rows int
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM connector_syncs`).Scan(&rows))
		assert.Equal(t, 1, rows)
		assert.Zero(t, followUps(t))
	})

	// Without the claim's own check, the follow-up is due at once.
	t.Run("a follow-up is never claimed while the live sync waits", func(t *testing.T) {
		db, live := running(t)
		later := time.Now().Add(time.Hour)
		require.NoError(t, db.FinishConnectorSync(context.Background(), live.ID, syncWorker, model.ConnectorSyncOutcome{RetryAt: &later, Error: "stripe 500"}))
		ask(t, db, "A", model.ConnectorSyncFull)
		claimed, err := db.ClaimConnectorSync(context.Background(), syncWorker, time.Minute, 1)
		require.NoError(t, err)
		assert.Nil(t, claimed, "the live sync isn't due and the follow-up never is")
	})

	t.Run("the live sync's end makes the follow-up live, however it ends", func(t *testing.T) {
		rows := int64(3)
		for name, outcome := range map[string]model.ConnectorSyncOutcome{
			"succeeded": {Status: model.ConnectorSyncSucceeded, RowsSynced: &rows},
			"failed":    {Status: model.ConnectorSyncFailed, Error: "the table is gone"},
		} {
			db, live := running(t)
			followUp := ask(t, db, "A", model.ConnectorSyncFull)
			_, err := testDB.Exec(`UPDATE connector_syncs SET next_attempt_at = NOW(6) + INTERVAL 1 DAY WHERE id=?`, followUp.ID)
			require.NoError(t, err)
			require.NoError(t, db.FinishConnectorSync(context.Background(), live.ID, syncWorker, outcome), name)
			assert.Nil(t, activeKey(t, live.ID), name)
			assert.Equal(t, 1, *activeKey(t, followUp.ID), name)
			active, err := db.GetActiveConnectorSync(context.Background(), ws, connectorID)
			require.NoError(t, err)
			assert.Equal(t, followUp.ID, active.ID, name)
			// Due at once, and never started, so a request now answers it.
			assert.Equal(t, followUp.ID, ask(t, db, "B", model.ConnectorSyncChanges).ID, name)
			claimed, err := db.ClaimConnectorSync(context.Background(), syncWorker, time.Minute, 1)
			require.NoError(t, err)
			require.NotNil(t, claimed, name)
			assert.Equal(t, followUp.ID, claimed.ID, name)
			assert.Equal(t, model.ConnectorSyncFull, claimed.Mode, name)
			require.NoError(t, db.FinishConnectorSync(context.Background(), claimed.ID, syncWorker, outcome), name)
			_, err = db.GetActiveConnectorSync(context.Background(), ws, connectorID)
			assert.ErrorIs(t, err, store.ErrNotFound, "%s: nothing follows the follow-up", name)
		}
	})

	t.Run("a retry leaves the follow-up waiting", func(t *testing.T) {
		db, live := running(t)
		followUp := ask(t, db, "A", model.ConnectorSyncFull)
		at := time.Now().Add(-time.Second)
		require.NoError(t, db.FinishConnectorSync(context.Background(), live.ID, syncWorker, model.ConnectorSyncOutcome{RetryAt: &at, Error: "stripe 500"}))
		assert.Equal(t, 1, *activeKey(t, live.ID))
		assert.Equal(t, 2, *activeKey(t, followUp.ID))
		claimed, err := db.ClaimConnectorSync(context.Background(), syncWorker, time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, claimed)
		assert.Equal(t, live.ID, claimed.ID, "the retry runs first")
	})

	// A follow-up without a live sync would never run; the store says so
	// rather than answer it.
	t.Run("refuses a follow-up with no live sync", func(t *testing.T) {
		db := fresh(t)
		_, err := testDB.Exec(`INSERT INTO connector_syncs (id, connector_id, workspace_id, status, active_key, origin, mode)
VALUES (?, ?, ?, 'queued', 2, 'manual', 'full')`, id26("FU-ORPHAN"), connectorID, ws)
		require.NoError(t, err)
		_, err = db.EnqueueConnectorFollowUp(context.Background(), &model.ConnectorSync{ID: id26("FU-A"), ConnectorID: connectorID, WorkspaceID: ws})
		assert.ErrorContains(t, err, "no live sync")
	})

	t.Run("refuses a connector deleted or of another workspace", func(t *testing.T) {
		db := fresh(t)
		_, err := db.EnqueueConnectorFollowUp(context.Background(), &model.ConnectorSync{ID: id26("FU-A"), ConnectorID: connectorID, WorkspaceID: id26("FU-WS2")})
		assert.ErrorIs(t, err, store.ErrNotFound)
		require.NoError(t, db.DeleteConnector(context.Background(), ws, connectorID))
		_, err = db.EnqueueConnectorFollowUp(context.Background(), &model.ConnectorSync{ID: id26("FU-B"), ConnectorID: connectorID, WorkspaceID: ws})
		assert.ErrorIs(t, err, store.ErrNotFound)
	})

	// A broken account stops every queued sync of the connector, its
	// follow-up too; the running one goes on and nothing follows it.
	t.Run("breaking the account fails the follow-up", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		signedInConnector(t, db, ws, connectorID, "acct-1", id26("FU-ADA"))
		require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("FU-LIVE"), ConnectorID: connectorID, WorkspaceID: ws}))
		live, err := db.ClaimConnectorSync(ctx, syncWorker, time.Minute, 1)
		require.NoError(t, err)
		followUp := ask(t, db, "A", model.ConnectorSyncFull)
		require.NoError(t, db.BreakConnectorAccounts(ctx, ws, id26("FU-ADA"), "member_left"))
		stored, err := db.GetConnectorSync(ctx, ws, followUp.ID)
		require.NoError(t, err)
		assert.Equal(t, model.ConnectorSyncFailed, stored.Status)
		assert.Nil(t, activeKey(t, followUp.ID))
		stored, err = db.GetConnectorSync(ctx, ws, live.ID)
		require.NoError(t, err)
		assert.Equal(t, model.ConnectorSyncRunning, stored.Status, "the running sync goes on")
		require.NoError(t, db.FinishConnectorSync(ctx, live.ID, syncWorker, model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded}))
		_, err = db.GetActiveConnectorSync(ctx, ws, connectorID)
		assert.ErrorIs(t, err, store.ErrNotFound, "nothing follows it")
	})

	// A follow-up may write once it runs, so a workspace's connectors wait
	// for it as for the live sync; one standing alone, which the store never
	// makes, counts too.
	t.Run("a follow-up holds the workspace's connectors", func(t *testing.T) {
		ctx := context.Background()
		db, live := running(t)
		followUp := ask(t, db, "A", model.ConnectorSyncFull)
		require.NoError(t, db.FinishConnectorSync(ctx, live.ID, syncWorker, model.ConnectorSyncOutcome{Status: model.ConnectorSyncFailed, Error: "x"}))
		assert.ErrorIs(t, db.DeleteWorkspaceConnectors(ctx, ws), store.ErrConflict, "the follow-up took over")
		_, err := testDB.Exec(`UPDATE connector_syncs SET active_key=2 WHERE id=?`, followUp.ID)
		require.NoError(t, err)
		assert.ErrorIs(t, db.DeleteWorkspaceConnectors(ctx, ws), store.ErrConflict, "a follow-up alone")
		_, err = testDB.Exec(`UPDATE connector_syncs SET active_key=1 WHERE id=?`, followUp.ID)
		require.NoError(t, err)
		claimed, err := db.ClaimConnectorSync(ctx, syncWorker, time.Minute, 1)
		require.NoError(t, err)
		require.NoError(t, db.FinishConnectorSync(ctx, claimed.ID, syncWorker, model.ConnectorSyncOutcome{Status: model.ConnectorSyncFailed, Error: "x"}))
		require.NoError(t, db.DeleteWorkspaceConnectors(ctx, ws))
	})
}

// parallelAsks makes 20 follow-up requests of the connector at once and
// returns the ids they were answered with.
func parallelAsks(t *testing.T, db store.Store, ws, connectorID string) []string {
	t.Helper()
	answers := make([]string, 20)
	errs := make([]error, 20)
	var wg sync.WaitGroup
	for i := range answers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := db.EnqueueConnectorFollowUp(context.Background(), &model.ConnectorSync{ID: id26(fmt.Sprintf("FU-P%d", i)), ConnectorID: connectorID, WorkspaceID: ws})
			errs[i] = err
			if err == nil {
				answers[i] = got.ID
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	return answers
}
