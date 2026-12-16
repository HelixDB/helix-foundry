package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func (f agentFixture) groupID(n int) string { return id26(fmt.Sprintf("AG-%s-%03d-", f.tag, n)) }

// group makes Ada's group n called name.
func (f agentFixture) group(t *testing.T, n int, name string) *model.FoundryAgentThreadGroup {
	t.Helper()
	g, err := f.db.CreateFoundryAgentThreadGroup(context.Background(), &model.FoundryAgentThreadGroup{ID: f.groupID(n), WorkspaceID: f.workspaceID,
		UserID: agentUser, Name: name}, model.FoundryThreadGroupsMax)
	require.NoError(t, err)
	return g
}

// A person pins, groups and marks their own chat; none of it is activity.
func TestFoundryAgentThreadUpdate(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "keep")
	require.NoError(t, f.send(1, 0))
	before, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(1))
	require.NoError(t, err)
	assert.Nil(t, before.PinnedAt)
	assert.Empty(t, before.GroupID)
	assert.Nil(t, before.Mark)
	billing := f.group(t, 1, "Billing")

	settled, kept := model.FoundryThreadSettled, model.FoundryThreadKept
	yes, no, none := true, false, ""
	got, err := f.db.UpdateFoundryAgentThread(ctx, f.workspaceID, agentUser, f.threadID(1),
		model.FoundryAgentThreadChange{Settle: &model.FoundryThreadSettleChange{To: &settled}, GroupID: &billing.ID})
	require.NoError(t, err)
	require.NotNil(t, got.Mark)
	assert.Equal(t, settled, got.Mark.Settle)
	assert.WithinDuration(t, time.Now(), got.Mark.At, time.Minute)
	assert.Equal(t, billing.ID, got.GroupID)
	assert.Nil(t, got.PinnedAt)
	assert.Equal(t, before.UpdatedAt, got.UpdatedAt, "no activity")
	assert.True(t, got.Live, "read as GetFoundryAgentThread reads it")

	got, err = f.db.UpdateFoundryAgentThread(ctx, f.workspaceID, agentUser, f.threadID(1), model.FoundryAgentThreadChange{Pinned: &yes})
	require.NoError(t, err)
	require.NotNil(t, got.PinnedAt)
	pinned := *got.PinnedAt
	assert.Nil(t, got.Mark, "a pin takes off a settled mark")
	assert.Equal(t, billing.ID, got.GroupID, "what the change leaves out stays")

	got, err = f.db.UpdateFoundryAgentThread(ctx, f.workspaceID, agentUser, f.threadID(1),
		model.FoundryAgentThreadChange{Pinned: &yes, Settle: &model.FoundryThreadSettleChange{To: &kept}})
	require.NoError(t, err)
	assert.Equal(t, pinned, *got.PinnedAt, "pinned again, the first pin's time")
	require.NotNil(t, got.Mark)
	assert.Equal(t, kept, got.Mark.Settle, "a kept mark stays pinned")

	got, err = f.db.UpdateFoundryAgentThread(ctx, f.workspaceID, agentUser, f.threadID(1),
		model.FoundryAgentThreadChange{Pinned: &no, GroupID: &none, Settle: &model.FoundryThreadSettleChange{}})
	require.NoError(t, err)
	assert.Nil(t, got.PinnedAt)
	assert.Empty(t, got.GroupID)
	assert.Nil(t, got.Mark)
	listed, _, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, nil, "", 10)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, before.UpdatedAt, listed[0].UpdatedAt)

	t.Run("only the person's own live chat", func(t *testing.T) {
		pin := model.FoundryAgentThreadChange{Pinned: &yes}
		_, err := f.db.UpdateFoundryAgentThread(ctx, f.workspaceID, "user-eve", f.threadID(1), pin)
		assert.ErrorIs(t, err, store.ErrNotFound, "another person's")
		_, err = f.db.UpdateFoundryAgentThread(ctx, id26("AWS-other"), agentUser, f.threadID(1), pin)
		assert.ErrorIs(t, err, store.ErrNotFound, "another workspace's")

		bot := f.bot()
		require.NoError(t, f.sendAs(bot, 2, 0, f.limits()))
		_, err = f.db.UpdateFoundryAgentThread(ctx, f.workspaceID, bot.CredentialID, f.threadID(2), pin)
		assert.ErrorIs(t, err, store.ErrNotFound, "a bot's")

		_, err = testDB.Exec(`INSERT INTO foundry_agent_threads (id, workspace_id, user_id, kind, title, runtime) VALUES (?, ?, ?, 'automation', 'Run', 'api')`,
			f.threadID(3), f.workspaceID, agentUser)
		require.NoError(t, err)
		_, err = f.db.UpdateFoundryAgentThread(ctx, f.workspaceID, agentUser, f.threadID(3), pin)
		assert.ErrorIs(t, err, store.ErrNotFound, "an automation's")

		require.NoError(t, f.send(4, 0))
		require.NoError(t, f.db.DeleteFoundryAgentThread(ctx, f.workspaceID, agentPerson, f.threadID(4)))
		_, err = f.db.UpdateFoundryAgentThread(ctx, f.workspaceID, agentUser, f.threadID(4), pin)
		assert.ErrorIs(t, err, store.ErrNotFound, "a deleted one")

		var pinnedAny int
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_agent_threads WHERE pinned_at IS NOT NULL`).Scan(&pinnedAny))
		assert.Zero(t, pinnedAny)
	})

	t.Run("only into the person's own group", func(t *testing.T) {
		eves, err := f.db.CreateFoundryAgentThreadGroup(ctx, &model.FoundryAgentThreadGroup{ID: f.groupID(9), WorkspaceID: f.workspaceID, UserID: "user-eve",
			Name: "Eve's"}, model.FoundryThreadGroupsMax)
		require.NoError(t, err)
		for _, id := range []string{eves.ID, f.groupID(8)} {
			_, err = f.db.UpdateFoundryAgentThread(ctx, f.workspaceID, agentUser, f.threadID(1), model.FoundryAgentThreadChange{GroupID: &id, Pinned: &yes})
			assert.ErrorIs(t, err, store.ErrNoSuchThreadGroup)
		}
		got, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(1))
		require.NoError(t, err)
		assert.Nil(t, got.PinnedAt, "a refused change changes nothing")
	})
}

// A thread joins a group only while it is there: an update naming a group
// waits for a delete holding it, then finds it gone.
func TestFoundryAgentThreadJoinsNoDeletedGroup(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "race")
	require.NoError(t, f.send(1, 0))
	g := f.group(t, 1, "Ops")

	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	var locked string
	require.NoError(t, tx.QueryRow(`SELECT id FROM foundry_agent_thread_groups WHERE id=? FOR UPDATE`, g.ID).Scan(&locked))
	done := make(chan error, 1)
	go func() {
		_, err := f.db.UpdateFoundryAgentThread(ctx, f.workspaceID, agentUser, f.threadID(1), model.FoundryAgentThreadChange{GroupID: &g.ID})
		done <- err
	}()
	require.Eventually(t, func() bool {
		var waiting int
		_ = testDB.QueryRow(`SELECT COUNT(*) FROM information_schema.innodb_trx
WHERE trx_state='LOCK WAIT' AND trx_query LIKE '%foundry_agent_thread_groups%'`).Scan(&waiting)
		return waiting > 0
	}, 10*time.Second, 200*time.Millisecond, "the update waits for the group")
	_, err = tx.Exec(`UPDATE foundry_agent_threads SET group_id=NULL WHERE group_id=?`, g.ID)
	require.NoError(t, err)
	_, err = tx.Exec(`DELETE FROM foundry_agent_thread_groups WHERE id=?`, g.ID)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	assert.ErrorIs(t, <-done, store.ErrNoSuchThreadGroup)
	got, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(1))
	require.NoError(t, err)
	assert.Empty(t, got.GroupID)
}

// Groups: a person's own, in the order made, unique whatever their case, at
// most the limit, a retry the same row, a delete leaving its threads in none.
func TestFoundryAgentThreadGroups(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "groups")
	billing := f.group(t, 1, "Billing")
	assert.Equal(t, agentUser, billing.UserID)
	assert.WithinDuration(t, time.Now(), billing.CreatedAt, time.Minute)

	again, err := f.db.CreateFoundryAgentThreadGroup(ctx, &model.FoundryAgentThreadGroup{ID: billing.ID, WorkspaceID: f.workspaceID, UserID: agentUser,
		Name: "Renamed on the way"}, model.FoundryThreadGroupsMax)
	require.NoError(t, err)
	assert.Equal(t, *billing, *again, "a retry returns the row made")

	_, err = f.db.CreateFoundryAgentThreadGroup(ctx, &model.FoundryAgentThreadGroup{ID: f.groupID(2), WorkspaceID: f.workspaceID, UserID: agentUser,
		Name: "BILLING"}, model.FoundryThreadGroupsMax)
	assert.ErrorIs(t, err, store.ErrConflict, "whatever its case")
	_, err = f.db.CreateFoundryAgentThreadGroup(ctx, &model.FoundryAgentThreadGroup{ID: f.groupID(3), WorkspaceID: f.workspaceID, UserID: "user-eve",
		Name: "billing"}, model.FoundryThreadGroupsMax)
	require.NoError(t, err, "another person's names are theirs")
	_, err = f.db.CreateFoundryAgentThreadGroup(ctx, &model.FoundryAgentThreadGroup{ID: f.groupID(4), WorkspaceID: id26("AWS-none"), UserID: agentUser,
		Name: "Ops"}, model.FoundryThreadGroupsMax)
	assert.ErrorIs(t, err, store.ErrNotFound, "a workspace the host hasn't")
	ops := f.group(t, 5, "Ops")
	_, err = f.db.CreateFoundryAgentThreadGroup(ctx, &model.FoundryAgentThreadGroup{ID: f.groupID(6), WorkspaceID: f.workspaceID, UserID: agentUser,
		Name: "Sales"}, 2)
	assert.ErrorIs(t, err, store.ErrLimitExceeded)
	_, err = f.db.CreateFoundryAgentThreadGroup(ctx, &model.FoundryAgentThreadGroup{ID: ops.ID, WorkspaceID: f.workspaceID, UserID: agentUser,
		Name: "Ops"}, 2)
	require.NoError(t, err, "a retry at the limit is no new group")

	keeping, err := f.db.GetFoundryAgentThreadKeeping(ctx, f.workspaceID, agentUser)
	require.NoError(t, err)
	require.Len(t, keeping.Groups, 2)
	assert.Equal(t, []string{billing.ID, ops.ID}, []string{keeping.Groups[0].ID, keeping.Groups[1].ID}, "in the order made")
	assert.Nil(t, keeping.AutoSettle)

	t.Run("renames", func(t *testing.T) {
		got, err := f.db.RenameFoundryAgentThreadGroup(ctx, f.workspaceID, agentUser, billing.ID, "billing")
		require.NoError(t, err, "its own name, in another case")
		assert.Equal(t, "billing", got.Name)
		_, err = f.db.RenameFoundryAgentThreadGroup(ctx, f.workspaceID, agentUser, ops.ID, "Billing")
		assert.ErrorIs(t, err, store.ErrConflict)
		_, err = f.db.RenameFoundryAgentThreadGroup(ctx, f.workspaceID, "user-eve", billing.ID, "Mine")
		assert.ErrorIs(t, err, store.ErrNotFound)
		keeping, err := f.db.GetFoundryAgentThreadKeeping(ctx, f.workspaceID, agentUser)
		require.NoError(t, err)
		assert.Equal(t, "billing", keeping.Groups[0].Name)
		assert.Equal(t, "Ops", keeping.Groups[1].Name)
	})

	t.Run("deletes, its threads in none", func(t *testing.T) {
		require.NoError(t, f.send(1, 0))
		require.NoError(t, f.send(2, 0))
		require.NoError(t, f.send(3, 0))
		for n, g := range map[int]string{1: billing.ID, 2: billing.ID, 3: ops.ID} {
			_, err := f.db.UpdateFoundryAgentThread(ctx, f.workspaceID, agentUser, f.threadID(n), model.FoundryAgentThreadChange{GroupID: &g})
			require.NoError(t, err)
		}
		require.NoError(t, f.db.DeleteFoundryAgentThread(ctx, f.workspaceID, agentPerson, f.threadID(2)))
		assert.ErrorIs(t, f.db.DeleteFoundryAgentThreadGroup(ctx, f.workspaceID, "user-eve", billing.ID), store.ErrNotFound)
		require.NoError(t, f.db.DeleteFoundryAgentThreadGroup(ctx, f.workspaceID, agentUser, billing.ID))
		assert.ErrorIs(t, f.db.DeleteFoundryAgentThreadGroup(ctx, f.workspaceID, agentUser, billing.ID), store.ErrNotFound)
		var grouped []string
		rows, err := testDB.Query(`SELECT id FROM foundry_agent_threads WHERE group_id=? ORDER BY id`, billing.ID)
		require.NoError(t, err)
		for rows.Next() {
			var id string
			require.NoError(t, rows.Scan(&id))
			grouped = append(grouped, id)
		}
		require.NoError(t, rows.Close())
		assert.Empty(t, grouped, "deleted threads too")
		third, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(3))
		require.NoError(t, err)
		assert.Equal(t, ops.ID, third.GroupID, "another group's stay")
		keeping, err := f.db.GetFoundryAgentThreadKeeping(ctx, f.workspaceID, agentUser)
		require.NoError(t, err)
		require.Len(t, keeping.Groups, 1)
		assert.Equal(t, ops.ID, keeping.Groups[0].ID)
	})
}

// The auto-settle setting: none until chosen, then the last chosen, per
// person and workspace.
func TestFoundryAgentThreadAutoSettle(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "settle")
	for _, setting := range []model.FoundryThreadAutoSettle{model.FoundryThreadAutoSettleWeek, model.FoundryThreadAutoSettleOff} {
		require.NoError(t, f.db.SetFoundryAgentThreadAutoSettle(ctx, f.workspaceID, agentUser, setting))
		keeping, err := f.db.GetFoundryAgentThreadKeeping(ctx, f.workspaceID, agentUser)
		require.NoError(t, err)
		require.NotNil(t, keeping.AutoSettle)
		assert.Equal(t, setting, *keeping.AutoSettle)
	}
	eve, err := f.db.GetFoundryAgentThreadKeeping(ctx, f.workspaceID, "user-eve")
	require.NoError(t, err)
	assert.Nil(t, eve.AutoSettle, "another person's")
	assert.Error(t, f.db.SetFoundryAgentThreadAutoSettle(ctx, f.workspaceID, agentUser, "month"))

	// The table refuses a value Foundry doesn't know.
	_, err = testDB.Exec(`UPDATE foundry_agent_thread_settings SET auto_settle='month'`)
	assert.Error(t, err, "its CHECK")
}

// What the columns keep is read whole or refused: a mark has its time, and
// the table takes no mark Foundry doesn't know.
func TestFoundryAgentThreadMarkColumns(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "marks")
	require.NoError(t, f.send(1, 0))
	_, err := testDB.Exec(`UPDATE foundry_agent_threads SET settle_mark='closed', settle_marked_at=NOW(6) WHERE id=?`, f.threadID(1))
	assert.Error(t, err, "its CHECK")
	for _, set := range []string{`settle_mark='settled', settle_marked_at=NULL`, `settle_mark=NULL, settle_marked_at=NOW(6)`} {
		_, err = testDB.Exec(`UPDATE foundry_agent_threads SET `+set+` WHERE id=?`, f.threadID(1))
		require.NoError(t, err)
		_, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(1))
		assert.Error(t, err, set)
		assert.NotErrorIs(t, err, store.ErrNotFound)
	}
	_, err = testDB.Exec(`UPDATE foundry_agent_threads SET settle_mark=NULL, settle_marked_at=NULL WHERE id=?`, f.threadID(1))
	require.NoError(t, err)
	_, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(1))
	require.NoError(t, err)
}

// The list reads pinned threads first, last pinned first, then the rest by
// recency, and pages across the two in that one order: a pinned thread
// however old is on the first page.
func TestFoundryAgentThreadsListPinnedFirst(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "pinlist")
	for n := 1; n <= 5; n++ {
		require.NoError(t, f.send(n, 0))
		time.Sleep(2 * time.Millisecond)
	}
	yes := true
	for _, n := range []int{1, 3} {
		_, err := f.db.UpdateFoundryAgentThread(ctx, f.workspaceID, agentUser, f.threadID(n), model.FoundryAgentThreadChange{Pinned: &yes})
		require.NoError(t, err)
		time.Sleep(2 * time.Millisecond)
	}
	want := []string{f.threadID(3), f.threadID(1), f.threadID(5), f.threadID(4), f.threadID(2)}
	ids := func(ts []*model.FoundryAgentThread) []string {
		out := make([]string, len(ts))
		for i, th := range ts {
			out[i] = th.ID
		}
		return out
	}
	all, next, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, nil, "", 10)
	require.NoError(t, err)
	assert.Equal(t, want, ids(all))
	assert.Empty(t, next)

	for _, size := range []int{1, 2, 3} {
		for _, keep := range []func(*model.FoundryAgentThread) bool{nil, func(*model.FoundryAgentThread) bool { return true }} {
			if keep != nil {
				_, err := testDB.Exec(`UPDATE foundry_agent_threads SET granted_targets='[]' WHERE workspace_id=?`, f.workspaceID)
				require.NoError(t, err)
			}
			var got []string
			token := ""
			for range 10 {
				page, next, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, keep, token, size)
				require.NoError(t, err)
				assert.LessOrEqual(t, len(page), size)
				got = append(got, ids(page)...)
				if token = next; token == "" {
					break
				}
			}
			assert.Equal(t, want, got, "pages of %d, keep %v", size, keep != nil)
		}
	}

	_, _, err = f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, nil, "not-a-token", 2)
	assert.ErrorIs(t, err, store.ErrInvalidPageToken)
}
