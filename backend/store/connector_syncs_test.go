package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	gomysql "github.com/go-sql-driver/mysql"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"os"
	"sync"
	"testing"
	"time"
)

func TestConnectorSyncQueue(t *testing.T) {
	workspaceID, connectorID := id26("SYNC-WS"), id26("SYNC-CONN")
	newSync := func(suffix string) *model.ConnectorSync {
		return &model.ConnectorSync{ID: id26("SYNC-" + suffix), ConnectorID: connectorID, WorkspaceID: workspaceID}
	}
	succeeded := func(rows int64) model.ConnectorSyncOutcome {
		return model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded, RowsSynced: &rows}
	}

	// Two syncs of one connector would race to overwrite the same snapshots.
	t.Run("keeps one live sync per connector", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		require.NoError(t, db.EnqueueConnectorSync(ctx, newSync("A")))
		assert.ErrorIs(t, db.EnqueueConnectorSync(ctx, newSync("B")), store.ErrConflict)

		active, err := db.GetActiveConnectorSync(ctx, workspaceID, connectorID)
		require.NoError(t, err)
		assert.Equal(t, id26("SYNC-A"), active.ID)

		claimed, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		require.NoError(t, db.FinishConnectorSync(ctx, claimed.ID, "worker-1", succeeded(7)))
		require.NoError(t, db.EnqueueConnectorSync(ctx, newSync("B")), "a finished sync no longer blocks the next")
	})

	t.Run("claims a due sync once and reclaims it when the lease expires", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		none, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		assert.Nil(t, none)
		require.NoError(t, db.EnqueueConnectorSync(ctx, newSync("A")))

		first, err := db.ClaimConnectorSync(ctx, "worker-1", -time.Second, 1)
		require.NoError(t, err)
		require.NotNil(t, first)
		assert.Equal(t, model.ConnectorSyncRunning, first.Status)
		assert.Equal(t, 1, first.Attempts)

		second, err := db.ClaimConnectorSync(ctx, "worker-2", time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, second, "an expired lease is claimable")
		assert.Equal(t, 2, second.Attempts)
		assert.ErrorIs(t, db.FinishConnectorSync(ctx, first.ID, "worker-1", succeeded(1)), store.ErrNotFound,
			"the worker that lost the lease cannot finish the sync")

		again, err := db.ClaimConnectorSync(ctx, "worker-3", time.Minute, 1)
		require.NoError(t, err)
		assert.Nil(t, again, "a live lease is not claimable")
	})

	// A failed attempt waits for its backoff, then runs again.
	t.Run("requeues an attempt for its retry time", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		require.NoError(t, db.EnqueueConnectorSync(ctx, newSync("A")))
		claimed, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)

		later := time.Now().Add(time.Hour)
		require.NoError(t, db.FinishConnectorSync(ctx, claimed.ID, "worker-1", model.ConnectorSyncOutcome{RetryAt: &later, Error: "stripe 500"}))
		notYet, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		assert.Nil(t, notYet)

		stored, err := db.GetConnectorSync(ctx, workspaceID, claimed.ID)
		require.NoError(t, err)
		assert.Equal(t, model.ConnectorSyncQueued, stored.Status)
		assert.Equal(t, "stripe 500", *stored.Error)
		_, err = db.GetActiveConnectorSync(ctx, workspaceID, connectorID)
		assert.NoError(t, err, "a requeued sync is still live")
	})

	// A worker that stops mid-attempt gives the sync back at once and
	// uncounted, rather than leave it to its lease, whose expiry would count
	// the attempt; only the worker holding the lease may.
	t.Run("gives back a stopped attempt uncounted, for its holder only", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		require.NoError(t, db.EnqueueConnectorSync(ctx, newSync("A")))
		claimed, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		assert.ErrorIs(t, db.RequeueConnectorSync(ctx, claimed.ID, "worker-2"), store.ErrNotFound)

		require.NoError(t, db.RequeueConnectorSync(ctx, claimed.ID, "worker-1"))
		stored, err := db.GetConnectorSync(ctx, workspaceID, claimed.ID)
		require.NoError(t, err)
		assert.Equal(t, model.ConnectorSyncQueued, stored.Status)
		assert.Equal(t, 0, stored.Attempts)
		assert.Nil(t, stored.LeaseOwner)
		assert.Nil(t, stored.LeaseUntil)
		assert.ErrorIs(t, db.RequeueConnectorSync(ctx, claimed.ID, "worker-1"), store.ErrNotFound, "a queued sync is given back once")

		again, err := db.ClaimConnectorSync(ctx, "worker-2", time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, again, "it is due at once")
		assert.Equal(t, 1, again.Attempts, "the stopped attempt is not counted")
		assert.False(t, claimed.Reclaimed)
		assert.True(t, again.Reclaimed, "though it began the sync")
	})

	// A retry's error says why the attempt before failed and that the sync
	// waits: neither is true of the attempt a claim starts, nor of a sync its
	// worker then gives back.
	t.Run("a claim from the queue clears the retry's error", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		require.NoError(t, db.EnqueueConnectorSync(ctx, newSync("A")))
		claimed, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		due := time.Now().Add(-time.Minute)
		require.NoError(t, db.FinishConnectorSync(ctx, claimed.ID, "worker-1", model.ConnectorSyncOutcome{RetryAt: &due, Error: "stripe 500"}))

		retried, err := db.ClaimConnectorSync(ctx, "worker-2", time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, retried)
		assert.Equal(t, model.ConnectorSyncRunning, retried.Status)
		assert.Nil(t, retried.Error, "the claimed sync says what the row says")
		stored, err := db.GetConnectorSync(ctx, workspaceID, claimed.ID)
		require.NoError(t, err)
		assert.Equal(t, model.ConnectorSyncRunning, stored.Status)
		assert.Nil(t, stored.Error, "a running attempt shows no earlier attempt's error")

		require.NoError(t, db.RequeueConnectorSync(ctx, claimed.ID, "worker-2"))
		stored, err = db.GetConnectorSync(ctx, workspaceID, claimed.ID)
		require.NoError(t, err)
		assert.Equal(t, model.ConnectorSyncQueued, stored.Status)
		assert.Nil(t, stored.Error, "given back, it waits for no failure")
	})

	// Only a row taken from the queue is cleared: what a running row holds
	// when its lease runs out is not a retry's, and the claim leaves it.
	t.Run("a running sync claimed after its lease ran out keeps its error", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		require.NoError(t, db.EnqueueConnectorSync(ctx, newSync("A")))
		claimed, err := db.ClaimConnectorSync(ctx, "worker-1", -time.Second, 1)
		require.NoError(t, err)
		_, err = testDB.ExecContext(ctx, `UPDATE connector_syncs SET error='written while it ran' WHERE id=?`, claimed.ID)
		require.NoError(t, err)
		again, err := db.ClaimConnectorSync(ctx, "worker-2", time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, again)
		require.NotNil(t, again.Error)
		assert.Equal(t, "written while it ran", *again.Error)
		stored, err := db.GetConnectorSync(ctx, workspaceID, claimed.ID)
		require.NoError(t, err)
		require.NotNil(t, stored.Error)
		assert.Equal(t, "written while it ran", *stored.Error)
	})

	// Progress is the running attempt's alone: its holder writes it, each
	// claim (from the queue or after a lapsed lease) and each retry or
	// give-back clears it, and the end of the sync keeps its last.
	t.Run("keeps the running attempt's progress", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		require.NoError(t, db.EnqueueConnectorSync(ctx, newSync("A")))
		syncID := id26("SYNC-A")
		assert.ErrorIs(t, db.MarkConnectorSyncProgress(ctx, syncID, "worker-1", model.ConnectorSyncState{}, true), store.ErrNotFound, "a queued sync reads nothing")
		progressOf := func() *time.Time {
			t.Helper()
			stored, err := db.GetConnectorSync(ctx, workspaceID, syncID)
			require.NoError(t, err)
			return stored.LastProgressAt
		}
		marked := func(worker string) {
			t.Helper()
			require.NoError(t, db.MarkConnectorSyncProgress(ctx, syncID, worker, model.ConnectorSyncState{TablesTotal: 2, CurrentTable: "orders"}, true))
			require.NotNil(t, progressOf())
		}

		claimed, err := db.ClaimConnectorSync(ctx, "worker-1", -time.Second, 1)
		require.NoError(t, err)
		assert.Nil(t, claimed.LastProgressAt)
		require.NoError(t, db.MarkConnectorSyncProgress(ctx, syncID, "worker-1", model.ConnectorSyncState{WaitingOnReport: true}, false))
		assert.Nil(t, progressOf(), "a state write alone reads no row")
		stored, err := db.GetConnectorSync(ctx, workspaceID, syncID)
		require.NoError(t, err)
		assert.True(t, stored.State.WaitingOnReport)
		assert.Nil(t, progressOf(), "an attempt has read nothing when it is claimed")
		marked("worker-1")

		// Its lease lapsed: another worker's attempt starts afresh.
		again, err := db.ClaimConnectorSync(ctx, "worker-2", time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, again)
		assert.Nil(t, again.LastProgressAt)
		assert.Zero(t, again.State)
		reclaimed, err := db.GetConnectorSync(ctx, workspaceID, syncID)
		require.NoError(t, err)
		assert.Zero(t, reclaimed.State, "the claim clears the attempt before's state")
		assert.Nil(t, progressOf(), "a claim after a lapsed lease clears the attempt before's progress")
		assert.ErrorIs(t, db.MarkConnectorSyncProgress(ctx, syncID, "worker-1", model.ConnectorSyncState{}, true), store.ErrNotFound, "the worker that lost the lease writes none")
		marked("worker-2")

		due := time.Now().Add(-time.Minute)
		require.NoError(t, db.FinishConnectorSync(ctx, syncID, "worker-2", model.ConnectorSyncOutcome{RetryAt: &due, Error: "stripe 500"}))
		assert.Nil(t, progressOf(), "a retry waits with no progress")

		_, err = db.ClaimConnectorSync(ctx, "worker-3", time.Minute, 1)
		require.NoError(t, err)
		marked("worker-3")
		require.NoError(t, db.RequeueConnectorSync(ctx, syncID, "worker-3"))
		assert.Nil(t, progressOf(), "a sync given back waits with no progress")

		_, err = db.ClaimConnectorSync(ctx, "worker-3", time.Minute, 1)
		require.NoError(t, err)
		marked("worker-3")
		last := progressOf()
		require.NoError(t, db.FinishConnectorSync(ctx, syncID, "worker-3", succeeded(3)))
		assert.Equal(t, last, progressOf(), "the end keeps the last attempt's progress")
		assert.ErrorIs(t, db.MarkConnectorSyncProgress(ctx, syncID, "worker-3", model.ConnectorSyncState{}, true), store.ErrNotFound, "an ended sync reads nothing")
	})

	// A workspace with many connectors must not hold every worker while others wait.
	t.Run("runs one sync per workspace at a time", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		sync := func(ws, conn, suffix string) *model.ConnectorSync {
			return &model.ConnectorSync{ID: id26("FAIR-" + suffix), ConnectorID: id26(conn), WorkspaceID: id26(ws)}
		}
		for _, s := range []*model.ConnectorSync{sync("FAIR-WS1", "FAIR-C1", "A"), sync("FAIR-WS1", "FAIR-C2", "B"), sync("FAIR-WS2", "FAIR-C3", "C")} {
			require.NoError(t, db.EnqueueConnectorSync(ctx, s))
			time.Sleep(2 * time.Millisecond)
		}
		first, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		assert.Equal(t, id26("FAIR-A"), first.ID)
		second, err := db.ClaimConnectorSync(ctx, "worker-2", time.Minute, 1)
		require.NoError(t, err)
		assert.Equal(t, id26("FAIR-C"), second.ID, "the busy workspace's next sync waits")
		none, err := db.ClaimConnectorSync(ctx, "worker-3", time.Minute, 1)
		require.NoError(t, err)
		assert.Nil(t, none)

		require.NoError(t, db.FinishConnectorSync(ctx, first.ID, "worker-1", succeeded(1)))
		third, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		assert.Equal(t, id26("FAIR-B"), third.ID, "the workspace's next sync runs once its last ends")
	})

	// A deployment may let a workspace run more syncs at once: up to the cap,
	// in each class, and no more.
	t.Run("runs up to max_running syncs per workspace", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		ws := id26("CAP-WS")
		createWorkspace(t, ws)
		for _, suffix := range []string{"A", "B", "C", "D"} {
			require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("CAP-" + suffix), ConnectorID: id26("CAP-C" + suffix), WorkspaceID: ws}))
			time.Sleep(2 * time.Millisecond)
		}
		require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("CAP-E"), ConnectorID: id26("CAP-CE"), WorkspaceID: ws,
			Origin: model.ConnectorSyncEvents}))
		var claimed []string
		for range 4 {
			sync, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 3)
			require.NoError(t, err)
			require.NotNil(t, sync)
			claimed = append(claimed, sync.ID)
		}
		assert.Equal(t, []string{id26("CAP-A"), id26("CAP-B"), id26("CAP-C"), id26("CAP-E")}, claimed, "three of the class, and the event source's beside them")
		none, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 3)
		require.NoError(t, err)
		assert.Nil(t, none, "the fourth waits")
	})

	// Workers claiming at once each count what the claims before them
	// committed: the workspace's cap holds, and every sync due is claimed by
	// one worker at most.
	t.Run("holds the cap under claims at once", func(t *testing.T) {
		for _, maxRunning := range []int{1, 2, 3} {
			t.Run(fmt.Sprint(maxRunning), func(t *testing.T) {
				ctx := context.Background()
				db := newTestStore(t)
				ws, other := id26("RACE-WS"), id26("RACE-OTHER")
				createWorkspace(t, ws)
				createWorkspace(t, other)
				for i := range 8 {
					require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26(fmt.Sprintf("RACE-%d", i)),
						ConnectorID: id26(fmt.Sprintf("RACE-C%d", i)), WorkspaceID: ws}))
				}
				var wg sync.WaitGroup
				got := make(chan *model.ConnectorSync, 16)
				for i := range 16 {
					wg.Go(func() {
						sync, err := db.ClaimConnectorSync(ctx, fmt.Sprintf("worker-%d", i), time.Minute, maxRunning)
						assert.NoError(t, err)
						if sync != nil {
							got <- sync
						}
					})
				}
				wg.Wait()
				close(got)
				ids := map[string]bool{}
				for sync := range got {
					assert.False(t, ids[sync.ID], "%s claimed twice", sync.ID)
					ids[sync.ID] = true
				}
				assert.NotEmpty(t, ids)
				assert.LessOrEqual(t, len(ids), maxRunning, "the workspace runs at most its cap")
				// A claimer that lost the turn gave nil; the next polls fill the cap.
				for len(ids) < maxRunning {
					sync, err := db.ClaimConnectorSync(ctx, "worker-late", time.Minute, maxRunning)
					require.NoError(t, err)
					require.NotNil(t, sync)
					ids[sync.ID] = true
				}
				none, err := db.ClaimConnectorSync(ctx, "worker-late", time.Minute, maxRunning)
				require.NoError(t, err)
				assert.Nil(t, none)
				var running int
				require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM connector_syncs WHERE workspace_id=? AND status='running'`, ws).Scan(&running))
				assert.Equal(t, maxRunning, running)
				require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("RACE-O"), ConnectorID: id26("RACE-CO"), WorkspaceID: other}))
				next, err := db.ClaimConnectorSync(ctx, "worker-x", time.Minute, maxRunning)
				require.NoError(t, err)
				require.NotNil(t, next, "another workspace's sync runs beside them")
				assert.Equal(t, id26("RACE-O"), next.ID)
			})
		}
	})

	// Claims at once all read the oldest due sync's workspace first: each
	// that finds it filled by the time it holds its turn goes on to the next
	// workspace, so every worker gets a sync while any workspace has one due,
	// as when claims skipped each other's rows, never waiting for its next
	// poll.
	t.Run("claims at once spread over the workspaces due", func(t *testing.T) {
		const workspaces = 4
		for round := range 5 {
			t.Run(fmt.Sprint(round), func(t *testing.T) {
				ctx := context.Background()
				db := newTestStore(t)
				for w := range workspaces {
					ws := id26(fmt.Sprintf("SPREAD-WS%d", w))
					createWorkspace(t, ws)
					for i := range 2 {
						require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26(fmt.Sprintf("SPREAD-%d-%d", w, i)),
							ConnectorID: id26(fmt.Sprintf("SPREAD-C%d-%d", w, i)), WorkspaceID: ws}))
					}
				}
				var wg sync.WaitGroup
				got := make(chan *model.ConnectorSync, workspaces)
				for i := range workspaces {
					wg.Go(func() {
						sync, err := db.ClaimConnectorSync(ctx, fmt.Sprintf("worker-%d", i), time.Minute, 1)
						assert.NoError(t, err)
						got <- sync
					})
				}
				wg.Wait()
				close(got)
				per := map[string]int{}
				for sync := range got {
					require.NotNil(t, sync, "a worker got nothing while a workspace had a sync due")
					per[sync.WorkspaceID]++
				}
				assert.Len(t, per, workspaces, "one sync of each workspace")
				none, err := db.ClaimConnectorSync(ctx, "worker-late", time.Minute, 1)
				require.NoError(t, err)
				assert.Nil(t, none, "every workspace is at its cap")
			})
		}
	})

	// A workspace that is gone has no row to take turns on: its syncs are
	// still claimed, to end at once.
	t.Run("claims a deleted workspace's sync", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		ws := id26("GONE-WS")
		createWorkspace(t, ws)
		deleteWorkspace(t, ws)
		require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("GONE-A"), ConnectorID: id26("GONE-C"), WorkspaceID: ws}))
		sync, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, sync)
		assert.Equal(t, id26("GONE-A"), sync.ID)
	})

	// A dead worker's sync must not block its workspace until the lease is reclaimed.
	t.Run("ignores a running sync whose lease lapsed", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		ws := id26("LAPSE-WS")
		for _, suffix := range []string{"A", "B"} {
			require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("LAPSE-" + suffix), ConnectorID: id26("LAPSE-C" + suffix), WorkspaceID: ws}))
			time.Sleep(2 * time.Millisecond)
		}
		dead, err := db.ClaimConnectorSync(ctx, "worker-1", -time.Second, 1)
		require.NoError(t, err)
		assert.Equal(t, id26("LAPSE-A"), dead.ID)
		// Another claim holding the lapsed row makes this one look past it.
		tx, err := testDB.BeginTx(ctx, nil)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, "SELECT id FROM connector_syncs WHERE id=? FOR UPDATE", dead.ID)
		require.NoError(t, err)
		next, err := db.ClaimConnectorSync(ctx, "worker-2", time.Minute, 1)
		require.NoError(t, tx.Rollback())
		require.NoError(t, err)
		require.NotNil(t, next, "a lapsed lease does not hold the workspace")
		assert.Equal(t, id26("LAPSE-B"), next.ID)
		blocked, err := db.ClaimConnectorSync(ctx, "worker-3", time.Minute, 1)
		require.NoError(t, err)
		assert.Nil(t, blocked, "B is live now, so the lapsed A waits")
	})

	// The claim locks only the row it takes: the busy check must see a
	// running sync another transaction holds, neither skipping it (two
	// syncs of a workspace) nor waiting on it.
	t.Run("sees a locked running sync of the workspace", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		ws := id26("HELD-WS")
		for _, suffix := range []string{"A", "B"} {
			require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("HELD-" + suffix), ConnectorID: id26("HELD-C" + suffix), WorkspaceID: ws}))
			time.Sleep(2 * time.Millisecond)
		}
		running, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		assert.Equal(t, id26("HELD-A"), running.ID)
		tx, err := testDB.BeginTx(ctx, nil)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, "SELECT id FROM connector_syncs WHERE id=? FOR UPDATE", running.ID)
		require.NoError(t, err)
		claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		next, err := db.ClaimConnectorSync(claimCtx, "worker-2", time.Minute, 1)
		cancel()
		require.NoError(t, tx.Rollback())
		require.NoError(t, err)
		assert.Nil(t, next, "B waits for the workspace's running A")
	})

	// An event source's sync takes seconds and a database's hours: a
	// workspace runs one sync of each class at a time, so neither waits
	// behind the other, and two of one class never run together.
	t.Run("runs one event source sync per workspace beside one other sync", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		ws := id26("CLASS-WS")
		for _, s := range []struct {
			tag    string
			origin model.ConnectorSyncOrigin
		}{{"E1", model.ConnectorSyncEvents}, {"DB", model.ConnectorSyncSchedule}, {"E2", model.ConnectorSyncEvents}, {"M", model.ConnectorSyncManual}} {
			require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("CLASS-" + s.tag), ConnectorID: id26("CLASS-C" + s.tag),
				WorkspaceID: ws, Origin: s.origin}))
			time.Sleep(2 * time.Millisecond)
		}
		events, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		assert.Equal(t, id26("CLASS-E1"), events.ID)
		database, err := db.ClaimConnectorSync(ctx, "worker-2", time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, database, "a database's sync runs beside an event source's")
		assert.Equal(t, id26("CLASS-DB"), database.ID)
		none, err := db.ClaimConnectorSync(ctx, "worker-3", time.Minute, 1)
		require.NoError(t, err)
		assert.Nil(t, none, "the second event source sync and the manual sync wait for their class")

		require.NoError(t, db.FinishConnectorSync(ctx, events.ID, "worker-1", succeeded(1)))
		next, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, next, "an event source's sync runs beside the database's")
		assert.Equal(t, id26("CLASS-E2"), next.ID)
		none, err = db.ClaimConnectorSync(ctx, "worker-3", time.Minute, 1)
		require.NoError(t, err)
		assert.Nil(t, none, "the manual sync still waits for the database's")

		require.NoError(t, db.FinishConnectorSync(ctx, database.ID, "worker-2", succeeded(1)))
		manual, err := db.ClaimConnectorSync(ctx, "worker-2", time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, manual)
		assert.Equal(t, id26("CLASS-M"), manual.ID, "the workspace's next other sync runs once the database's ends")
	})

	t.Run("records the outcome and lists newest first", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		require.NoError(t, db.EnqueueConnectorSync(ctx, newSync("A")))
		first, err := db.ClaimConnectorSync(ctx, "worker-1", time.Minute, 1)
		require.NoError(t, err)
		require.NoError(t, db.FinishConnectorSync(ctx, first.ID, "worker-1", model.ConnectorSyncOutcome{Status: model.ConnectorSyncFailed, Error: "key revoked"}))
		time.Sleep(2 * time.Millisecond)
		require.NoError(t, db.EnqueueConnectorSync(ctx, newSync("B")))

		list, err := db.ListConnectorSyncs(ctx, workspaceID, connectorID, 10)
		require.NoError(t, err)
		require.Len(t, list, 2)
		assert.Equal(t, id26("SYNC-B"), list[0].ID)
		assert.Equal(t, model.ConnectorSyncFailed, list[1].Status)
		assert.NotNil(t, list[1].FinishedAt)
		other, err := db.ListConnectorSyncs(ctx, id26("SYNC-OTHER"), connectorID, 10)
		require.NoError(t, err)
		assert.Empty(t, other, "syncs are scoped to their workspace")
	})
}

// connectorRow writes live connector id of the workspace, which a sync's
// table writes lock.
func connectorRow(t *testing.T, db store.Store, workspaceID, id string) {
	t.Helper()
	require.NoError(t, db.CreateConnector(context.Background(), &model.Connector{
		ID: id, WorkspaceID: workspaceID, Kind: "stripe", Name: "Stripe", Config: json.RawMessage(`{}`),
		SecretCiphertext: []byte("sealed"), SecretKeyID: "k1", SecretHint: "sk_test…1234",
	}))
}

func TestConnectorTables(t *testing.T) {
	workspaceID, connectorID := id26("TBL-WS"), id26("TBL-CONN")
	// store is an empty store holding the connector.
	newStore := func(t *testing.T) store.Store {
		t.Helper()
		db := newTestStore(t)
		connectorRow(t, db, workspaceID, connectorID)
		return db
	}
	// claim queues a sync and leases it to workerID.
	claim := func(t *testing.T, db store.Store, suffix, workerID string, lease time.Duration) *model.ConnectorSync {
		t.Helper()
		ctx := context.Background()
		require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("TBL-SYNC-" + suffix), ConnectorID: connectorID, WorkspaceID: workspaceID}))
		sync, err := db.ClaimConnectorSync(ctx, workerID, lease, 1)
		require.NoError(t, err)
		require.NotNil(t, sync)
		return sync
	}
	table := func(name, key string, sync *model.ConnectorSync) *model.ConnectorTable {
		return &model.ConnectorTable{
			ID: id26("TBL-" + name + "-" + key), ConnectorID: sync.ConnectorID, WorkspaceID: workspaceID, TableName: name,
			Columns: json.RawMessage(`[{"Name":"customer_id"}]`), PrimaryKey: json.RawMessage(`["customer_id"]`),
			ForeignKeys: json.RawMessage(`[]`), S3Key: "ws/" + name + "/" + key + ".jsonl.gz", RowCount: 3, SyncID: sync.ID,
			SyncedAt: time.Now(),
		}
	}

	// A table published owing a full read owes it until the sync's end settles it.
	t.Run("settles a table only with the sync's end", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		reconciled := func() *time.Time {
			t.Helper()
			tables, err := db.ListConnectorTables(ctx, workspaceID, connectorID)
			require.NoError(t, err)
			require.Len(t, tables, 1)
			return tables[0].ReconciledAt
		}
		first := claim(t, db, "1", "worker-1", time.Minute)
		full := table("customers", "1", first)
		full.ReconciledAt = &full.SyncedAt
		require.NoError(t, db.UpsertConnectorTable(ctx, full, nil, "worker-1"))
		require.NotNil(t, reconciled())
		short := table("customers", "2", first)
		require.NoError(t, db.UpsertConnectorTable(ctx, short, nil, "worker-1"))
		require.Nil(t, reconciled(), "the write that publishes it owes the read")

		ended := model.ConnectorSyncOutcome{Status: model.ConnectorSyncFailed, Error: "incomplete", Settled: []string{"customers"}}
		require.ErrorIs(t, db.FinishConnectorSync(ctx, first.ID, "worker-2", ended), store.ErrNotFound)
		require.Nil(t, reconciled(), "a lost lease settles nothing")
		require.NoError(t, db.FinishConnectorSync(ctx, first.ID, "worker-1", ended))
		require.NotNil(t, reconciled())
	})

	// A new sync replaces the table's snapshot pointer rather than adding a row.
	t.Run("upserts the latest snapshot per table", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		first := claim(t, db, "1", "worker-1", time.Minute)
		require.NoError(t, db.UpsertConnectorTable(ctx, table("customers", "1", first), nil, "worker-1"))
		rows := int64(3)
		require.NoError(t, db.FinishConnectorSync(ctx, first.ID, "worker-1", model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded, RowsSynced: &rows}))
		second := claim(t, db, "2", "worker-1", time.Minute)
		next := table("customers", "2", second)
		next.RowCount = 5
		require.NoError(t, db.UpsertConnectorTable(ctx, next, nil, "worker-1"))

		tables, err := db.ListConnectorTables(ctx, workspaceID, connectorID)
		require.NoError(t, err)
		require.Len(t, tables, 1)
		assert.Equal(t, id26("TBL-customers-1"), tables[0].ID, "the row keeps its id")
		assert.Equal(t, "ws/customers/2.jsonl.gz", tables[0].S3Key)
		assert.Equal(t, int64(5), tables[0].RowCount)
		assert.JSONEq(t, `["customer_id"]`, string(tables[0].PrimaryKey))
	})

	// What is known of the days a snapshot covers goes with that snapshot
	// alone: a row nothing is known of reads as unknown, and so does one an
	// older binary, which knows no coverage, pointed at another snapshot.
	t.Run("keeps each snapshot's coverage", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		coverage := func() model.TableCoverage {
			t.Helper()
			tables, err := db.ListConnectorTables(ctx, workspaceID, connectorID)
			require.NoError(t, err)
			require.Len(t, tables, 1)
			return tables[0].Coverage
		}
		sync := claim(t, db, "1", "worker-1", time.Minute)
		require.NoError(t, db.UpsertConnectorTable(ctx, table("customers", "1", sync), nil, "worker-1"))
		require.Equal(t, model.TableCoverage{}, coverage())

		covered := table("customers", "2", sync)
		covered.Coverage = model.TableCoverage{
			Days:  &model.CoveredDays{From: "2026-10-01", Through: "2026-10-31", Settings: "a1"},
			Short: []model.TableShortfall{{Of: "orders", Period: "2026-10", Counted: 412, Read: 380}},
		}
		require.NoError(t, db.UpsertConnectorTable(ctx, covered, nil, "worker-1"))
		require.Equal(t, covered.Coverage, coverage())

		longer := *covered
		longer.Coverage.Days = &model.CoveredDays{From: "2026-10-01", Through: "2026-11-01", Settings: "a1"}
		require.ErrorIs(t, db.SetConnectorTableCoverage(ctx, &longer, sync.ID, "worker-2"), store.ErrNotFound)
		require.Equal(t, covered.Coverage, coverage(), "a lost lease changes nothing")
		require.NoError(t, db.SetConnectorTableCoverage(ctx, &longer, sync.ID, "worker-1"))
		require.Equal(t, longer.Coverage, coverage())
		require.NoError(t, db.SetConnectorTableCoverage(ctx, table("customers", "1", sync), sync.ID, "worker-1"))
		require.Equal(t, longer.Coverage, coverage(), "another snapshot's coverage is not this one's")

		_, err := testDB.ExecContext(ctx, `UPDATE connector_tables SET s3_key='ws/customers/older-binary.jsonl.gz' WHERE connector_id=?`, connectorID)
		require.NoError(t, err)
		require.Equal(t, model.TableCoverage{}, coverage(), "a snapshot written without its coverage has none")

		require.NoError(t, db.UpsertConnectorTable(ctx, table("customers", "3", sync), nil, "worker-1"))
		require.Equal(t, model.TableCoverage{}, coverage())
	})

	// A paused worker that resumes after a takeover must not overwrite the new owner's result.
	t.Run("refuses writes from a worker that lost the lease", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		stale := claim(t, db, "1", "worker-1", -time.Second)
		taken, err := db.ClaimConnectorSync(ctx, "worker-2", time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, taken)
		require.NoError(t, db.UpsertConnectorTable(ctx, table("customers", "new", taken), nil, "worker-2"))

		assert.ErrorIs(t, db.UpsertConnectorTable(ctx, table("customers", "old", stale), nil, "worker-1"), store.ErrNotFound)
		_, err = db.PruneConnectorTables(ctx, workspaceID, connectorID, nil, stale.ID, "worker-1")
		assert.ErrorIs(t, err, store.ErrNotFound)
		tables, err := db.ListConnectorTables(ctx, workspaceID, connectorID)
		require.NoError(t, err)
		require.Len(t, tables, 1)
		assert.Equal(t, "ws/customers/new.jsonl.gz", tables[0].S3Key)
	})

	// A sync that a delete of its connector overtook writes no table after
	// it: the delete took the connector's tables, and nothing would take one
	// written later.
	t.Run("refuses writes to a deleted connector", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		sync := claim(t, db, "1", "worker-1", time.Minute)
		require.NoError(t, db.DeleteConnector(ctx, workspaceID, connectorID))
		assert.ErrorIs(t, db.UpsertConnectorTable(ctx, table("customers", "1", sync), nil, "worker-1"), store.ErrNotFound)
		_, err := db.PruneConnectorTables(ctx, workspaceID, connectorID, nil, sync.ID, "worker-1")
		assert.ErrorIs(t, err, store.ErrNotFound)
		tables, err := db.ListConnectorTables(ctx, workspaceID, connectorID)
		require.NoError(t, err)
		assert.Empty(t, tables)
	})

	t.Run("prunes the connector's tables that were not kept", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		sync := claim(t, db, "1", "worker-1", time.Minute)
		require.NoError(t, db.UpsertConnectorTable(ctx, table("customers", "1", sync), nil, "worker-1"))
		require.NoError(t, db.UpsertConnectorTable(ctx, table("charges", "1", sync), nil, "worker-1"))
		other := *sync
		other.ConnectorID = id26("TBL-OTHER")
		connectorRow(t, db, workspaceID, other.ConnectorID)
		require.NoError(t, db.UpsertConnectorTable(ctx, table("refunds", "1", &other), nil, "worker-1"))

		removed, err := db.PruneConnectorTables(ctx, workspaceID, connectorID, []string{"charges"}, sync.ID, "worker-1")
		require.NoError(t, err)
		assert.Equal(t, []string{"customers"}, removed)
		replaced, _, err := db.ListReplacedSnapshots(ctx, time.Now().Add(time.Minute), model.ReplacedSnapshotCursor{}, 10)
		require.NoError(t, err)
		require.Len(t, replaced, 1, "the dropped table's snapshot waits for the sweep")
		assert.Equal(t, "ws/customers/1.jsonl.gz", replaced[0].S3Key)
		batches, err := db.ListConnectorChangeBatches(ctx, workspaceID, sync.ID)
		require.NoError(t, err)
		require.Len(t, batches, 1)
		assert.Equal(t, model.ConnectorDropBatch, batches[0].Kind)
		tables, err := db.ListConnectorTables(ctx, workspaceID, connectorID)
		require.NoError(t, err)
		require.Len(t, tables, 1)
		assert.Equal(t, "charges", tables[0].TableName)
		others, err := db.ListConnectorTables(ctx, workspaceID, id26("TBL-OTHER"))
		require.NoError(t, err)
		assert.Len(t, others, 1, "another connector's tables are left alone")
	})

	// The pairs either collation takes as one (utf8mb4_unicode_ci here,
	// utf8mb4_0900_ai_ci where that is the database's), and none it holds apart.
	t.Run("tells the names it can't hold together", func(t *testing.T) {
		db := newStore(t)
		names := []string{"Users", "cafe", "strasse", "orders", "order_items", "orderitems", "café", "users", "straße", "USERS", "orders", `it's "?" \\`}
		twins, err := db.ConnectorTableTwins(context.Background(), names)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"café": "cafe", "users": "Users", "USERS": "Users", "straße": "strasse"}, twins)
		for _, names := range [][]string{nil, {"orders"}} {
			twins, err := db.ConnectorTableTwins(context.Background(), names)
			require.NoError(t, err)
			assert.Empty(t, twins)
		}
	})

	// Production's DSN sends arguments inline (cmd/foundry); a prepared
	// statement carries as many here.
	t.Run("tells them among 20,000 on MySQL and on Vitess", func(t *testing.T) {
		names := make([]string, 20_000)
		for i := range names {
			names[i] = fmt.Sprintf("public.table_%d", i)
		}
		names[19_999] = "PUBLIC.table_7"
		dbs := map[string]store.Store{"MySQL": newStore(t)}
		// compose.test.yaml's vttestserver, as PlanetScale runs it.
		if host := os.Getenv("HELIX_TEST_VITESS"); host != "" {
			for _, inline := range []bool{true, false} {
				mc := gomysql.NewConfig()
				mc.User, mc.Net, mc.Addr, mc.DBName, mc.InterpolateParams = "root", "tcp", host+":33577", "foundry_vt", inline
				vdb, err := sql.Open("mysql", mc.FormatDSN())
				require.NoError(t, err)
				t.Cleanup(func() { _ = vdb.Close() })
				_, err = vdb.Exec(`CREATE TABLE IF NOT EXISTS connector_tables (id CHAR(26) PRIMARY KEY, table_name VARCHAR(255) NOT NULL)`)
				require.NoError(t, err)
				t.Cleanup(func() { _, _ = vdb.Exec(`DROP TABLE IF EXISTS connector_tables`) })
				dbs[fmt.Sprintf("Vitess, inline %t", inline)] = store.NewMySQL(vdb, hostWorkspaces{})
			}
		}
		for name, db := range dbs {
			twins, err := db.ConnectorTableTwins(context.Background(), names)
			require.NoError(t, err, name)
			assert.Equal(t, map[string]string{"PUBLIC.table_7": "public.table_7"}, twins, name)
		}
	})

	// MySQL matches table names whatever their case and accents, so a table
	// under another spelling meets the old one's row. It is a rename all the
	// same: a load finds a table by its exact name (model.TableSourceID).
	for _, tc := range []struct{ name, from, to string }{
		{"case", "Tickets", "tickets"},
		{"an accent", "resume", "résumé"},
	} {
		t.Run("renames a table by "+tc.name+" alone as by any other change", func(t *testing.T) {
			ctx := context.Background()
			db := newStore(t)
			replace := func(name, key string, sync *model.ConnectorSync) *model.ConnectorChangeBatch {
				return &model.ConnectorChangeBatch{ID: id26("TBL-B-" + key), WorkspaceID: workspaceID, ConnectorID: connectorID, TableName: name,
					SyncID: sync.ID, Kind: model.ConnectorReplaceBatch, Inserts: 3}
			}
			stored := func() []string {
				t.Helper()
				tables, err := db.ListConnectorTables(ctx, workspaceID, connectorID)
				require.NoError(t, err)
				var out []string
				for _, tbl := range tables {
					out = append(out, fmt.Sprintf("%s %s %d", tbl.TableName, tbl.S3Key, tbl.ChangeSeq))
				}
				return out
			}
			first := claim(t, db, "1", "worker-1", time.Minute)
			old := table(tc.from, "1", first)
			reconciled := time.Now()
			old.ReconciledAt = &reconciled
			require.NoError(t, db.UpsertConnectorTable(ctx, old, replace(tc.from, "1", first), "worker-1"))
			require.NoError(t, db.UpsertConnectorTable(ctx, table("messages", "1", first), nil, "worker-1"))
			require.NoError(t, db.FinishConnectorSync(ctx, first.ID, "worker-1", model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded}))

			second := claim(t, db, "2", "worker-1", time.Minute)
			renamed := table(tc.to, "2", second)
			require.ErrorIs(t, db.UpsertConnectorTable(ctx, renamed, replace(tc.to, "2", second), "worker-2"), store.ErrNotFound)
			messages := "messages ws/messages/1.jsonl.gz 0"
			assert.ElementsMatch(t, []string{tc.from + " ws/" + tc.from + "/1.jsonl.gz 1", messages}, stored(), "a refused rename drops nothing")

			require.NoError(t, db.UpsertConnectorTable(ctx, renamed, replace(tc.to, "2", second), "worker-1"))
			assert.Equal(t, int64(3), renamed.ChangeSeq)
			removed, err := db.PruneConnectorTables(ctx, workspaceID, connectorID, []string{tc.to, "messages"}, second.ID, "worker-1")
			require.NoError(t, err)
			assert.Empty(t, removed, "the old name went with the new one's write")
			assert.ElementsMatch(t, []string{tc.to + " ws/" + tc.to + "/2.jsonl.gz 3", messages}, stored())
			tables, err := db.ListConnectorTables(ctx, workspaceID, connectorID)
			require.NoError(t, err)
			for _, tbl := range tables {
				assert.Nil(t, tbl.ReconciledAt, "the new table takes nothing of the old one's")
			}
			replaced, _, err := db.ListReplacedSnapshots(ctx, time.Now().Add(time.Minute), model.ReplacedSnapshotCursor{}, 10)
			require.NoError(t, err)
			require.Len(t, replaced, 1, "the old name's snapshot waits for the sweep")
			assert.Equal(t, old.S3Key, replaced[0].S3Key)
			// Both spellings share one numbering, as the batches' unique key does.
			batches, err := db.ListConnectorChangeBatchesAfter(ctx, workspaceID, connectorID, tc.to, 0, 9)
			require.NoError(t, err)
			var log []string
			for _, b := range batches {
				log = append(log, fmt.Sprintf("%d %s %s", b.Seq, b.Kind, b.TableName))
			}
			assert.Equal(t, []string{"1 replace " + tc.from, "2 drop " + tc.from, "3 replace " + tc.to}, log)

			// A retry of the sync writes the new name again: no second rename.
			again := table(tc.to, "3", second)
			require.NoError(t, db.UpsertConnectorTable(ctx, again, replace(tc.to, "3", second), "worker-1"))
			assert.ElementsMatch(t, []string{tc.to + " ws/" + tc.to + "/3.jsonl.gz 4", messages}, stored())
		})
	}
}

func TestPushedConnectorSchedules(t *testing.T) {
	workspaceID := id26("PUSH-WS")
	// setNext stores c's next sync at next, none for nil.
	setNext := func(t *testing.T, c *model.Connector, next *time.Time) {
		t.Helper()
		var at any
		if next != nil {
			at = next.UTC()
		}
		_, err := testDB.Exec(`UPDATE connectors SET next_sync_at=? WHERE id=?`, at, c.ID)
		require.NoError(t, err)
	}
	// claimed queues a sync of event source c, as every sync of one is, and
	// leases it to w1.
	claimed := func(t *testing.T, db store.Store, c *model.Connector) *model.ConnectorSync {
		t.Helper()
		ctx := context.Background()
		require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id.New(), ConnectorID: c.ID, WorkspaceID: c.WorkspaceID,
			Origin: model.ConnectorSyncEvents}))
		sync, err := db.ClaimConnectorSync(ctx, "w1", time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, sync)
		require.Equal(t, c.ID, sync.ConnectorID)
		return sync
	}
	pushed := func(next model.PushedNext, paused string) model.ConnectorSyncOutcome {
		rows := int64(1)
		return model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded, RowsSynced: &rows,
			Schedule: &model.ConnectorScheduleOutcome{Pushed: next, Paused: paused}}
	}

	// The claim keeps a workspace to one event source sync at a time, which
	// it tells by origin: an event source's scheduled sync must say so.
	t.Run("queues an event source's sync as origin events", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		past := time.Now().Add(-time.Minute)
		source := eventSource(t, db, workspaceID, "due")
		setNext(t, source, &past)
		database := scheduledConnector(t, db, workspaceID, "due-db", &past)

		n, err := db.QueueDueConnectorSyncs(ctx, 10, time.Minute)
		require.NoError(t, err)
		assert.Equal(t, 2, n)
		for c, origin := range map[*model.Connector]model.ConnectorSyncOrigin{source: model.ConnectorSyncEvents, database: model.ConnectorSyncSchedule} {
			active, err := db.GetActiveConnectorSync(ctx, workspaceID, c.ID)
			require.NoError(t, err)
			assert.Equal(t, origin, active.Origin, c.Kind)
			stored, err := db.GetConnector(ctx, workspaceID, c.ID)
			require.NoError(t, err)
			assert.Nil(t, stored.NextSyncAt, "%s waits for its sync to end", c.Kind)
		}
	})

	// The pieces that made a source due may have come after the live sync
	// read what waits, and a send schedules a sync only when none is: left
	// unscheduled, they would wait for the next send, however long.
	t.Run("schedules an event source with a live sync again after sync_after", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		past := time.Now().Add(-time.Minute)
		source := eventSource(t, db, workspaceID, "busy")
		setNext(t, source, &past)
		live := claimed(t, db, source)
		database := scheduledConnector(t, db, workspaceID, "busy-db", &past)
		require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id.New(), ConnectorID: database.ID, WorkspaceID: workspaceID}))

		start := time.Now()
		n, err := db.QueueDueConnectorSyncs(ctx, 10, 5*time.Minute)
		require.NoError(t, err)
		assert.Equal(t, 0, n, "each keeps its live sync")
		stored, err := db.GetConnector(ctx, workspaceID, source.ID)
		require.NoError(t, err)
		require.NotNil(t, stored.NextSyncAt)
		assert.WithinDuration(t, start.Add(5*time.Minute), *stored.NextSyncAt, 10*time.Second)
		other, err := db.GetConnector(ctx, workspaceID, database.ID)
		require.NoError(t, err)
		assert.Nil(t, other.NextSyncAt, "a kind with an interval is scheduled as its sync ends")

		require.NoError(t, db.FinishConnectorSync(ctx, live.ID, "w1", pushed(model.PushedKeep{}, "")))
		after, err := db.GetConnector(ctx, workspaceID, source.ID)
		require.NoError(t, err)
		require.NotNil(t, after.NextSyncAt, "the live sync's end keeps the sync queued after it")
		assert.True(t, stored.NextSyncAt.Equal(*after.NextSyncAt))
	})

	// A send schedules a sync while one runs; the finish says what becomes
	// of it. NotBefore never pulls a send's later sync earlier, nor lets the
	// spacing be cut short; only At, for a backlog over one read, moves it.
	base := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	at := func(d time.Duration) *time.Time {
		t := base.Add(d)
		return &t
	}
	for _, c := range []struct {
		name         string
		stored, want *time.Time
		next         model.PushedNext
	}{
		{"keeps no sync when nothing waits", nil, nil, model.PushedKeep{}},
		{"keeps the sync a send scheduled", at(time.Minute), at(time.Minute), model.PushedKeep{}},
		{"schedules the spacing when no sync is", nil, at(0), model.PushedNotBefore{At: base}},
		{"moves an earlier sync out to the spacing", at(-time.Minute), at(0), model.PushedNotBefore{At: base}},
		{"keeps a later sync a send scheduled", at(time.Minute), at(time.Minute), model.PushedNotBefore{At: base}},
		{"syncs at once before a later sync", at(time.Minute), at(0), model.PushedAt{At: base}},
		{"syncs at once when no sync is", nil, at(0), model.PushedAt{At: base}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			db := newTestStore(t)
			source := eventSource(t, db, workspaceID, "next")
			sync := claimed(t, db, source)
			setNext(t, source, c.stored)
			require.NoError(t, db.FinishConnectorSync(ctx, sync.ID, "w1", pushed(c.next, "")))
			stored, err := db.GetConnector(ctx, workspaceID, source.ID)
			require.NoError(t, err)
			if c.want == nil {
				assert.Nil(t, stored.NextSyncAt)
				return
			}
			require.NotNil(t, stored.NextSyncAt)
			assert.True(t, c.want.Equal(*stored.NextSyncAt), "next sync %v, want %v", *stored.NextSyncAt, *c.want)
		})
	}

	// An event source has no interval of its own to guard the schedule
	// with: an interval stored on one is not the finish's to honour.
	t.Run("writes the pause and the next sync whatever interval is stored", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		source := eventSource(t, db, workspaceID, "guard")
		_, err := testDB.Exec(`UPDATE connectors SET sync_every_seconds=3600 WHERE id=?`, source.ID)
		require.NoError(t, err)
		sync := claimed(t, db, source)
		require.NoError(t, db.FinishConnectorSync(ctx, sync.ID, "w1", pushed(model.PushedAt{At: base}, "batch 3 of this event source is missing")))
		stored, err := db.GetConnector(ctx, workspaceID, source.ID)
		require.NoError(t, err)
		require.NotNil(t, stored.NextSyncAt)
		assert.True(t, base.Equal(*stored.NextSyncAt))
		require.NotNil(t, stored.SchedulePaused)
		assert.Equal(t, "batch 3 of this event source is missing", *stored.SchedulePaused)

		sync = claimed(t, db, source)
		require.NoError(t, db.FinishConnectorSync(ctx, sync.ID, "w1", pushed(model.PushedKeep{}, "")))
		stored, err = db.GetConnector(ctx, workspaceID, source.ID)
		require.NoError(t, err)
		assert.Nil(t, stored.SchedulePaused, "a sync that succeeds clears the pause")
		require.NotNil(t, stored.NextSyncAt)
		assert.True(t, base.Equal(*stored.NextSyncAt))
	})

	// A deleted source must never be queued again.
	t.Run("leaves a deleted source unscheduled", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		source := eventSource(t, db, workspaceID, "gone")
		sync := claimed(t, db, source)
		require.NoError(t, db.DeleteConnector(ctx, workspaceID, source.ID))
		require.NoError(t, db.FinishConnectorSync(ctx, sync.ID, "w1", pushed(model.PushedAt{At: base}, "")))
		_, next, _, _ := storedEventSource(t, source)
		assert.Nil(t, next)
	})

	// A pushed schedule replaces the time and the interval; one that also
	// names either says two things, and neither is written. Nor is a
	// PushedNext the finish does not know, such as a pointer to one.
	t.Run("refuses a pushed schedule with a time, an interval or an unknown next", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		source := eventSource(t, db, workspaceID, "both")
		sync := claimed(t, db, source)
		hour := 3600
		for _, schedule := range []model.ConnectorScheduleOutcome{
			{Pushed: model.PushedKeep{}, NextSyncAt: at(0)},
			{Pushed: model.PushedNotBefore{At: base}, Every: &hour},
			{Pushed: &model.PushedAt{At: base}},
		} {
			outcome := pushed(nil, "")
			outcome.Schedule = &schedule
			assert.Error(t, db.FinishConnectorSync(ctx, sync.ID, "w1", outcome))
		}
		active, err := db.GetActiveConnectorSync(ctx, workspaceID, source.ID)
		require.NoError(t, err)
		assert.Equal(t, model.ConnectorSyncRunning, active.Status, "the sync is still running")
	})
}
