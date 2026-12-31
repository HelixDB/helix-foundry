package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func (f agentFixture) gmailID(n int) string { return id26(fmt.Sprintf("GM-%s-%d-", f.tag, n)) }

// connection is Ada's sign-in n to the Google account sub.
func (f agentFixture) connection(n int, sub string) model.GmailConnection {
	return model.GmailConnection{NewID: f.gmailID(n), WorkspaceID: f.workspaceID, UserID: agentUser, GoogleSub: sub, Address: sub + "@example.com"}
}

func sealGmail(tag string) func(string) (model.GmailLive, error) {
	return func(id string) (model.GmailLive, error) {
		return model.GmailLive{Sealed: []byte(tag + ":" + id), KeyID: "k1"}, nil
	}
}

func (f agentFixture) connected(t *testing.T, n int, sub string) *model.GmailAccount {
	t.Helper()
	a, _, err := f.db.ConnectFoundryGmail(context.Background(), f.connection(n, sub), sealGmail(fmt.Sprintf("token-%d", n)))
	require.NoError(t, err)
	return a
}

// readMail is a thread numbered n that read mail through a: a settled turn
// with events, transcript, an action and page context.
func (f agentFixture) readMail(t *testing.T, n int, a *model.GmailAccount) string {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, f.send(n, 0))
	turn := f.claimed(t)
	require.Equal(t, f.turnID(n), turn.ID)
	require.NoError(t, f.db.AppendFoundryAgentEvents(ctx, turn.ID, "w1", []json.RawMessage{json.RawMessage(`{"type":"text","text":"secret"}`)}))
	require.NoError(t, f.db.AppendFoundryAgentMessages(ctx, turn.ID, "w1", []model.FoundryAgentMessage{
		{Seq: 1, TurnID: turn.ID, Role: model.FoundryAgentRoleUser, Content: json.RawMessage(`[{"text":"secret"}]`), EstTokens: 1},
	}, 10))
	_, err := f.prepare(turn, n, time.Now().Add(time.Hour))
	require.NoError(t, err)
	if a != nil {
		require.NoError(t, f.db.MarkFoundryAgentThreadMailRead(ctx, f.workspaceID, f.threadID(n), a.ID))
	}
	f.settle(t, turn)
	dbExec(t, `UPDATE foundry_agent_turns SET page_context='{"page":"x"}' WHERE id=?`, turn.ID)
	return f.threadID(n)
}

// A state is spent once, by the person who started it, in its workspace,
// before it runs out: anyone else's try leaves it for them.
func TestFoundryGmailStates(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmstates")
	state := func(hash string) *model.GmailState {
		return &model.GmailState{StateHash: hash, WorkspaceID: f.workspaceID, UserID: agentUser, Verifier: "verifier-" + hash[:8]}
	}
	for name, change := range map[string]func(*model.GmailState){
		"no workspace":    func(s *model.GmailState) { s.WorkspaceID = "" },
		"no person":       func(s *model.GmailState) { s.UserID = "" },
		"no hash":         func(s *model.GmailState) { s.StateHash = "state" },
		"no verifier":     func(s *model.GmailState) { s.Verifier = "" },
		"a long verifier": func(s *model.GmailState) { s.Verifier = string(make([]byte, 129)) },
	} {
		bad := state(sha("bad"))
		change(bad)
		assert.Error(t, f.db.CreateFoundryGmailState(ctx, bad, time.Minute), name)
	}
	assert.Error(t, f.db.CreateFoundryGmailState(ctx, state(sha("bad")), 0), "no lifetime")

	require.NoError(t, f.db.CreateFoundryGmailState(ctx, state(sha("a")), time.Minute))
	assert.ErrorIs(t, f.db.CreateFoundryGmailState(ctx, state(sha("a")), time.Minute), store.ErrConflict)
	for name, spend := range map[string][3]string{
		"another person's":    {f.workspaceID, "user-eve", sha("a")},
		"another workspace's": {id26("AWS-other"), agentUser, sha("a")},
		"unknown":             {f.workspaceID, agentUser, sha("b")},
	} {
		_, err := f.db.SpendFoundryGmailState(ctx, spend[0], spend[1], spend[2])
		assert.ErrorIs(t, err, store.ErrNotFound, name)
	}
	got, err := f.db.SpendFoundryGmailState(ctx, f.workspaceID, agentUser, sha("a"))
	require.NoError(t, err, "no wrong try spent it")
	assert.Equal(t, state(sha("a")), got)
	_, err = f.db.SpendFoundryGmailState(ctx, f.workspaceID, agentUser, sha("a"))
	assert.ErrorIs(t, err, store.ErrNotFound, "once")

	require.NoError(t, f.db.CreateFoundryGmailState(ctx, state(sha("c")), time.Minute))
	dbExec(t, `UPDATE foundry_gmail_states SET expires_at=NOW(6) - INTERVAL 1 SECOND WHERE state_hash=?`, sha("c"))
	_, err = f.db.SpendFoundryGmailState(ctx, f.workspaceID, agentUser, sha("c"))
	assert.ErrorIs(t, err, store.ErrNotFound, "expired")
	_, err = f.db.SweepFoundryGmail(ctx, 10)
	require.NoError(t, err)
	assert.True(t, dbTrue(t, `SELECT COUNT(*)=1 FROM foundry_gmail_states`), "the sweep deletes expired ones only")
}

// Signing in again with the same Google account keeps the row and its
// threads; another account is refused while it is live, and once Google ended
// it replaces it and hides the old one's threads.
func TestFoundryGmailAccounts(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmaccounts")
	_, err := f.db.GetFoundryGmailAccount(ctx, f.workspaceID, agentUser)
	assert.ErrorIs(t, err, store.ErrNotFound)

	first, replaced, err := f.db.ConnectFoundryGmail(ctx, f.connection(1, "ada"), sealGmail("one"))
	require.NoError(t, err)
	assert.Nil(t, replaced)
	assert.Equal(t, &model.GmailAccount{ID: f.gmailID(1), WorkspaceID: f.workspaceID, UserID: agentUser, GoogleSub: "ada", Address: "ada@example.com",
		ConnectedAt: first.ConnectedAt, Status: model.GmailLive{Sealed: []byte("one:" + f.gmailID(1)), KeyID: "k1"}}, first)
	thread := f.readMail(t, 1, first)

	again, replaced, err := f.db.ConnectFoundryGmail(ctx, f.connection(2, "ada"), sealGmail("two"))
	require.NoError(t, err)
	assert.Nil(t, replaced)
	assert.Equal(t, first.ID, again.ID, "the same account keeps its row")
	assert.Equal(t, model.GmailLive{Sealed: []byte("two:" + first.ID), KeyID: "k1"}, again.Status, "sealed for the row it is kept in")
	_, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, thread)
	require.NoError(t, err, "and its threads")

	// What was read before the second sign-in changes nothing now.
	assert.ErrorIs(t, f.db.EndFoundryGmailAccount(ctx, first), store.ErrNotFound)

	require.NoError(t, f.db.EndFoundryGmailAccount(ctx, again))
	ended, err := f.db.GetFoundryGmailAccount(ctx, f.workspaceID, agentUser)
	require.NoError(t, err)
	require.IsType(t, model.GmailEnded{}, ended.Status)
	assert.WithinDuration(t, time.Now(), ended.Status.(model.GmailEnded).At, time.Minute)
	assert.Error(t, f.db.EndFoundryGmailAccount(ctx, ended), "an ended one has no token to end")
	assert.ErrorIs(t, f.db.EndFoundryGmailAccount(ctx, again), store.ErrNotFound)

	back, _, err := f.db.ConnectFoundryGmail(ctx, f.connection(3, "ada"), sealGmail("three"))
	require.NoError(t, err)
	assert.Equal(t, first.ID, back.ID)
	assert.IsType(t, model.GmailLive{}, back.Status)

	other, replaced, err := f.db.ConnectFoundryGmail(ctx, f.connection(4, "ada-home"), sealGmail("four"))
	assert.ErrorIs(t, err, store.ErrGmailOtherAccount)
	assert.Nil(t, other)
	assert.Nil(t, replaced)
	kept, err := f.db.GetFoundryGmailAccount(ctx, f.workspaceID, agentUser)
	require.NoError(t, err)
	assert.Equal(t, back, kept, "nothing changed")
	_, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, thread)
	require.NoError(t, err, "nor its threads")

	require.NoError(t, f.db.EndFoundryGmailAccount(ctx, back))
	sending := f.connection(4, "ada-home")
	sending.Sends = true
	other, replaced, err = f.db.ConnectFoundryGmail(ctx, sending, sealGmail("four"))
	require.NoError(t, err)
	assert.Equal(t, back.ID, replaced.ID)
	assert.True(t, other.Sends)
	assert.Equal(t, f.gmailID(4), other.ID, "a new row: the old threads aren't its")
	_, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, thread)
	assert.ErrorIs(t, err, store.ErrNotFound, "hidden at once")
	n, err := f.db.SweepFoundryGmail(ctx, 10)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.True(t, purged(t, thread), "then erased")

	// A seal that fails keeps what was there.
	_, _, err = f.db.ConnectFoundryGmail(ctx, f.connection(5, "ada-home"), func(string) (model.GmailLive, error) { return model.GmailLive{}, errors.New("no key") })
	assert.ErrorContains(t, err, "no key")
	_, _, err = f.db.ConnectFoundryGmail(ctx, f.connection(5, "ada-home"), func(string) (model.GmailLive, error) { return model.GmailLive{KeyID: "k1"}, nil })
	assert.Error(t, err, "nothing sealed")
	kept, err = f.db.GetFoundryGmailAccount(ctx, f.workspaceID, agentUser)
	require.NoError(t, err)
	assert.Equal(t, other, kept)
	_, _, err = f.db.ConnectFoundryGmail(ctx, model.GmailConnection{}, sealGmail("x"))
	assert.Error(t, err)

	reads, _, err := f.db.ConnectFoundryGmail(ctx, f.connection(5, "ada-home"), sealGmail("five"))
	require.NoError(t, err)
	assert.False(t, reads.Sends, "as Google's last answer said")

	// A row neither live nor ended is read as nothing.
	dbExec(t, `UPDATE foundry_gmail_accounts SET ended_at=NOW(6) WHERE id=?`, other.ID)
	_, err = f.db.GetFoundryGmailAccount(ctx, f.workspaceID, agentUser)
	assert.ErrorContains(t, err, "live with a token, or ended without one")
}

// A person's sign-in is removed as it stands, live or ended, and answered as
// it was: the caller revokes what it held. No one else's goes.
func TestRemoveFoundryGmailAccount(t *testing.T) {
	ctx := context.Background()
	for name, end := range map[string]bool{"live": false, "ended": true} {
		t.Run(name, func(t *testing.T) {
			f := newAgentFixture(t, "gmremove"+name)
			held := f.connected(t, 1, "ada")
			thread := f.readMail(t, 1, held)
			if end {
				require.NoError(t, f.db.EndFoundryGmailAccount(ctx, held))
				ended, err := f.db.GetFoundryGmailAccount(ctx, f.workspaceID, agentUser)
				require.NoError(t, err)
				held = ended
			}
			for who, person := range map[string][2]string{"another person": {f.workspaceID, "user-eve"}, "another workspace": {id26("AWS-other"), agentUser}} {
				_, err := f.db.RemoveFoundryGmailAccount(ctx, person[0], person[1])
				assert.ErrorIs(t, err, store.ErrNotFound, who)
			}
			removed, err := f.db.RemoveFoundryGmailAccount(ctx, f.workspaceID, agentUser)
			require.NoError(t, err)
			assert.Equal(t, held, removed)
			_, err = f.db.GetFoundryGmailAccount(ctx, f.workspaceID, agentUser)
			assert.ErrorIs(t, err, store.ErrNotFound)
			_, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, thread)
			assert.ErrorIs(t, err, store.ErrNotFound, "its threads are hidden with it")
			_, err = f.db.RemoveFoundryGmailAccount(ctx, f.workspaceID, agentUser)
			assert.ErrorIs(t, err, store.ErrNotFound, "once")
		})
	}
}

// A grant at Google is one for every workspace: the count says whether any
// live sign-in still uses it.
func TestCountFoundryGmailSub(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmcount")
	count := func() int {
		n, err := f.db.CountFoundryGmailSub(ctx, "ada")
		require.NoError(t, err)
		return n
	}
	assert.Zero(t, count())
	f.connected(t, 1, "ada")
	assert.Equal(t, 1, count())
	elsewhere := f.connection(2, "ada")
	elsewhere.WorkspaceID = id26("AWS-gmcount-2")
	other, _, err := f.db.ConnectFoundryGmail(ctx, elsewhere, sealGmail("two"))
	require.NoError(t, err)
	assert.Equal(t, 2, count())
	require.NoError(t, f.db.EndFoundryGmailAccount(ctx, other))
	assert.Equal(t, 1, count(), "an ended one holds no token")
	_, err = f.db.RemoveFoundryGmailAccount(ctx, f.workspaceID, agentUser)
	require.NoError(t, err)
	assert.Zero(t, count())
	_, err = f.db.GetFoundryGmailAccount(ctx, elsewhere.WorkspaceID, agentUser)
	require.NoError(t, err, "another workspace's stays")
}

// The mark names the sign-in and keeps its first time; it refuses a thread
// that is gone, another workspace's or read through another sign-in, and a
// sign-in that is another person's, ended or gone.
func TestMarkFoundryAgentThreadMailRead(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmmark")
	a := f.connected(t, 1, "ada")
	require.NoError(t, f.send(1, 0))
	thread := f.threadID(1)
	read := func() *model.FoundryAgentThread {
		th, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, thread)
		require.NoError(t, err)
		return th
	}
	assert.Nil(t, read().MailRead)

	theirs := f.connection(2, "eve")
	theirs.UserID = "user-eve"
	eve, _, err := f.db.ConnectFoundryGmail(ctx, theirs, sealGmail("eve"))
	require.NoError(t, err)
	for name, args := range map[string][3]string{
		"another workspace's": {id26("AWS-other"), thread, a.ID},
		"no such thread":      {f.workspaceID, f.threadID(9), a.ID},
		"another person's":    {f.workspaceID, thread, eve.ID},
		"no such sign-in":     {f.workspaceID, thread, f.gmailID(9)},
	} {
		assert.ErrorIs(t, f.db.MarkFoundryAgentThreadMailRead(ctx, args[0], args[1], args[2]), store.ErrNotFound, name)
	}
	dbExec(t, `UPDATE foundry_agent_threads SET kind='automation' WHERE id=?`, thread)
	assert.ErrorIs(t, f.db.MarkFoundryAgentThreadMailRead(ctx, f.workspaceID, thread, a.ID), store.ErrNotFound, "an automation run's")
	assert.Nil(t, read().MailRead)
	dbExec(t, `UPDATE foundry_agent_threads SET kind='chat' WHERE id=?`, thread)

	require.NoError(t, f.db.MarkFoundryAgentThreadMailRead(ctx, f.workspaceID, thread, a.ID))
	dbExec(t, `UPDATE foundry_agent_threads SET gmail_read_at=gmail_read_at - INTERVAL 2 DAY WHERE id=?`, thread)
	first := read().MailRead
	require.NotNil(t, first)
	assert.Equal(t, a.ID, first.AccountID)
	assert.Equal(t, first.At.Add(30*24*time.Hour), first.DeletesAt())
	require.NoError(t, f.db.MarkFoundryAgentThreadMailRead(ctx, f.workspaceID, thread, a.ID))
	assert.Equal(t, first, read().MailRead, "the first read's time stays")
	threads, _, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, nil, "", 10)
	require.NoError(t, err)
	require.Len(t, threads, 1)
	assert.Equal(t, first, threads[0].MailRead)

	dbExec(t, `UPDATE foundry_agent_threads SET gmail_account_id=? WHERE id=?`, f.gmailID(8), thread)
	assert.ErrorIs(t, f.db.MarkFoundryAgentThreadMailRead(ctx, f.workspaceID, thread, a.ID), store.ErrNotFound, "read through another sign-in")
	dbExec(t, `UPDATE foundry_agent_threads SET gmail_account_id=?, deleted_at=NOW(6) WHERE id=?`, a.ID, thread)
	assert.ErrorIs(t, f.db.MarkFoundryAgentThreadMailRead(ctx, f.workspaceID, thread, a.ID), store.ErrNotFound, "deleted")
	dbExec(t, `UPDATE foundry_agent_threads SET deleted_at=NULL, gmail_read_at=NULL WHERE id=?`, thread)
	_, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, thread)
	assert.ErrorContains(t, err, "has the sign-in and the time")
	dbExec(t, `UPDATE foundry_agent_threads SET gmail_account_id=NULL WHERE id=?`, thread)
	require.NoError(t, f.db.EndFoundryGmailAccount(ctx, a))
	assert.ErrorIs(t, f.db.MarkFoundryAgentThreadMailRead(ctx, f.workspaceID, thread, a.ID), store.ErrNotFound, "an ended sign-in")
}

// A thread that read mail takes no Slack turn, its person's own direct message
// neither: Slack would keep the answer once Foundry erases the thread.
func TestFoundryAgentMailThreadStaysPrivate(t *testing.T) {
	f := newSlackFixture(t, "gmchannel")
	f.readMail(t, 1, f.connected(t, 1, "ada"))
	send := func(n int, private bool) error {
		token := fmt.Sprintf("slack-%d", n)
		return f.db.CreateFoundryAgentTurn(context.Background(), &model.FoundryAgentTurn{ID: f.turnID(n), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1),
			Principal: agentPerson, Kind: model.FoundryAgentTurnMessage, Surface: model.FoundryAgentSurfaceSlack, Input: "and now?", ClientToken: &token,
			Slack: &model.FoundryAgentTurnSlack{UserID: "UADA", Private: private}, MaxUSDMicros: 500_000}, nil, f.limits(), nil)
	}
	assert.Equal(t, model.FoundryAgentMailRead, refusal(t, send(2, false)))
	assert.Equal(t, model.FoundryAgentMailRead, refusal(t, send(3, true)))
	require.NoError(t, f.send(4, 1), "it goes on where it was started")
}

// Disconnecting hides the threads that read through the sign-in and stops
// their turns; the sweep erases them, and those 30 days past their first
// read, once each, and leaves every other thread.
func TestSweepFoundryGmail(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmsweep")
	_, err := f.db.SweepFoundryGmail(ctx, 0)
	assert.Error(t, err)
	a := f.connected(t, 1, "ada")
	gone, old, unread := f.readMail(t, 1, a), f.readMail(t, 2, a), f.readMail(t, 3, nil)
	n, err := f.db.SweepFoundryGmail(ctx, 10)
	require.NoError(t, err)
	assert.Zero(t, n, "a live sign-in's fresh threads stay")

	dbExec(t, `UPDATE foundry_agent_threads SET gmail_read_at=NOW(6) - INTERVAL 29 DAY WHERE id=?`, old)
	n, err = f.db.SweepFoundryGmail(ctx, 10)
	require.NoError(t, err)
	assert.Zero(t, n)
	dbExec(t, `UPDATE foundry_agent_threads SET gmail_read_at=NOW(6) - INTERVAL 31 DAY WHERE id=?`, old)
	n, err = f.db.SweepFoundryGmail(ctx, 10)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "30 days after its first read")
	assert.True(t, purged(t, old))

	require.NoError(t, f.send(4, 1))
	live := f.claimed(t)
	require.NoError(t, f.send(5, 1), "held behind it")
	_, err = f.db.RemoveFoundryGmailAccount(ctx, f.workspaceID, agentUser)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentTurnCancelled, f.status(t, 4))
	assert.Equal(t, model.FoundryAgentTurnCancelled, f.status(t, 5))
	assert.ErrorIs(t, f.db.AppendFoundryAgentEvents(ctx, live.ID, "w1", []json.RawMessage{json.RawMessage(`{}`)}), store.ErrNotFound, "its worker lost it")
	_, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, gone)
	assert.ErrorIs(t, err, store.ErrNotFound, "hidden with the sign-in")
	assert.False(t, purged(t, gone), "and still to erase")

	n, err = f.db.SweepFoundryGmail(ctx, 10)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.True(t, purged(t, gone))
	assert.True(t, dbTrue(t, `SELECT COUNT(*)=0 FROM foundry_agent_threads WHERE gmail_account_id IS NOT NULL OR gmail_read_at IS NOT NULL`))
	n, err = f.db.SweepFoundryGmail(ctx, 10)
	require.NoError(t, err)
	assert.Zero(t, n, "nothing is erased twice")
	th, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, unread)
	require.NoError(t, err, "a thread that read no mail stays")
	assert.Equal(t, "Load it", th.Title)
}

// A pass erases at most its limit; the next takes the rest.
func TestSweepFoundryGmailLimit(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmlimit")
	for n := 1; n <= 101; n++ {
		dbExec(t, `INSERT INTO foundry_agent_threads (id, workspace_id, user_id, title, gmail_account_id, gmail_read_at)
VALUES (?, ?, ?, 'secret', ?, NOW(6))`, f.threadID(n), f.workspaceID, agentUser, f.gmailID(9))
	}
	n, err := f.db.SweepFoundryGmail(ctx, 100)
	require.NoError(t, err)
	assert.Equal(t, 100, n)
	n, err = f.db.SweepFoundryGmail(ctx, 100)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.True(t, dbTrue(t, `SELECT COUNT(*)=101 AND SUM(title<>'' OR deleted_at IS NULL)=0 FROM foundry_agent_threads WHERE workspace_id=?`, f.workspaceID))
}

// A sign-in Google ended waits 7 days for its person, then goes with its threads.
func TestSweepFoundryGmailEnded(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmended")
	a := f.connected(t, 1, "ada")
	thread := f.readMail(t, 1, a)
	require.NoError(t, f.db.EndFoundryGmailAccount(ctx, a))
	dbExec(t, `UPDATE foundry_gmail_accounts SET ended_at=NOW(6) - INTERVAL 6 DAY`)
	n, err := f.db.SweepFoundryGmail(ctx, 10)
	require.NoError(t, err)
	assert.Zero(t, n)
	dbExec(t, `UPDATE foundry_gmail_accounts SET ended_at=NOW(6) - INTERVAL 8 DAY`)
	n, err = f.db.SweepFoundryGmail(ctx, 10)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.True(t, purged(t, thread))
	_, err = f.db.GetFoundryGmailAccount(ctx, f.workspaceID, agentUser)
	assert.ErrorIs(t, err, store.ErrNotFound)
}

// A thread that read mail is erased as its person deletes it; any other is hidden, as before.
func TestDeleteFoundryAgentMailThread(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmdelete")
	marked, plain := f.readMail(t, 1, f.connected(t, 1, "ada")), f.readMail(t, 2, nil)
	for _, id := range []string{marked, plain} {
		require.NoError(t, f.db.DeleteFoundryAgentThread(ctx, f.workspaceID, agentPerson, id))
	}
	assert.True(t, purged(t, marked))
	assert.False(t, purged(t, plain))
}

// A member who leaves has the threads that read their mail out of sight, and
// a turn reading it stopped, as they are removed: no sweep comes between.
func TestAMemberWhoLeavesStopsReadingAtOnce(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmleave")
	thread := f.readMail(t, 1, f.connected(t, 1, "ada"))
	other := f.readMail(t, 2, nil)
	require.NoError(t, f.send(3, 1))
	live := f.claimed(t)
	require.Equal(t, f.turnID(3), live.ID)
	require.NoError(t, f.db.RemoveFoundryAccessMember(ctx, f.workspaceID, agentUser))
	assert.Equal(t, model.FoundryAgentTurnCancelled, f.status(t, 3))
	assert.ErrorIs(t, f.db.AppendFoundryAgentEvents(ctx, live.ID, "w1", []json.RawMessage{json.RawMessage(`{}`)}), store.ErrNotFound, "its worker lost it")
	_, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, thread)
	assert.ErrorIs(t, err, store.ErrNotFound)
	_, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, other)
	require.NoError(t, err, "one that read no mail stays")
}

// A member who leaves, and a deleted workspace, take their sign-ins and
// states with them, and nobody else's; the sweep then erases the threads.
func TestFoundryGmailGoesWithItsPersonAndWorkspace(t *testing.T) {
	ctx := context.Background()
	for name, leave := range map[string]func(f agentFixture) error{
		"member":    func(f agentFixture) error { return f.db.RemoveFoundryAccessMember(ctx, f.workspaceID, agentUser) },
		"workspace": func(f agentFixture) error { return f.db.PurgeFoundryGmail(ctx, f.workspaceID) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newAgentFixture(t, "gm"+name)
			elsewhere := f.connection(2, "ada")
			elsewhere.WorkspaceID = id26("AWS-gmelsewhere")
			_, _, err := f.db.ConnectFoundryGmail(ctx, elsewhere, sealGmail("two"))
			require.NoError(t, err)
			thread := f.readMail(t, 1, f.connected(t, 1, "ada"))
			for i, ws := range []string{f.workspaceID, elsewhere.WorkspaceID} {
				require.NoError(t, f.db.CreateFoundryGmailState(ctx, &model.GmailState{StateHash: sha(fmt.Sprint(i)), WorkspaceID: ws, UserID: agentUser, Verifier: "v"}, time.Minute))
			}
			require.NoError(t, leave(f))
			require.NoError(t, leave(f), "again changes nothing")
			for _, table := range []string{"foundry_gmail_accounts", "foundry_gmail_states"} {
				assert.True(t, dbTrue(t, `SELECT COUNT(*)=1 AND SUM(workspace_id=?)=1 FROM `+table, elsewhere.WorkspaceID), table)
			}
			n, err := f.db.SweepFoundryGmail(ctx, 10)
			require.NoError(t, err)
			assert.Equal(t, 1, n)
			assert.True(t, purged(t, thread))
		})
	}
}
