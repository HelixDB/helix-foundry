package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// agentFixture is a workspace whose user Ada talks to the Assistant, $0.50 a
// turn under a $1 month.
type agentFixture struct {
	db          store.Store
	workspaceID string
	tag         string
}

const agentUser = "user-ada"

// agentPerson is Ada as her rows' principal.
var agentPerson = model.AgentPerson{UserID: agentUser}

func newAgentFixture(t *testing.T, tag string) agentFixture {
	t.Helper()
	f := agentFixture{db: newTestStore(t), workspaceID: id26("AWS-" + tag), tag: tag}
	createWorkspace(t, f.workspaceID)
	return f
}

func (f agentFixture) limits() model.FoundryAgentLimits {
	now := time.Now().UTC()
	return model.FoundryAgentLimits{Since: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), CapMicros: 1_000_000, PerHour: 30, Running: 5}
}

func (f agentFixture) claim() model.FoundryAgentClaim {
	return model.FoundryAgentClaim{Runtime: model.FoundryAgentRuntimeAPI, Lease: time.Minute, Defer: time.Hour, Limits: f.limits(), Automations: f.limits()}
}

func (f agentFixture) turnID(n int) string   { return id26(fmt.Sprintf("AT-%s-%03d-", f.tag, n)) }
func (f agentFixture) threadID(n int) string { return id26(fmt.Sprintf("AH-%s-%03d-", f.tag, n)) }

// send queues message n in thread (a new thread numbered n when 0).
func (f agentFixture) send(n, thread int) error {
	token := fmt.Sprintf("send-%d", n)
	t := &model.FoundryAgentTurn{
		ID: f.turnID(n), WorkspaceID: f.workspaceID, Principal: agentPerson, Kind: model.FoundryAgentTurnMessage,
		Input: fmt.Sprintf("message %d", n), ClientToken: &token, MaxUSDMicros: 500_000,
	}
	var newThread *model.FoundryAgentThread
	if thread == 0 {
		t.ThreadID = f.threadID(n)
		newThread = &model.FoundryAgentThread{ID: t.ThreadID, WorkspaceID: f.workspaceID, Principal: agentPerson, Title: "Load it", Runtime: model.FoundryAgentRuntimeAPI}
	} else {
		t.ThreadID = f.threadID(thread)
	}
	return f.db.CreateFoundryAgentTurn(context.Background(), t, newThread, f.limits(), nil)
}

func (f agentFixture) claimed(t *testing.T) *model.FoundryAgentTurn {
	t.Helper()
	turn, err := f.db.ClaimFoundryAgentTurn(context.Background(), "w1", f.claim())
	require.NoError(t, err)
	require.NotNil(t, turn)
	return turn
}

func (f agentFixture) settle(t *testing.T, turn *model.FoundryAgentTurn) {
	t.Helper()
	require.NoError(t, f.db.SettleFoundryAgentTurn(context.Background(), turn.ID, "w1",
		model.FoundryAgentTurnOutcome{Status: model.FoundryAgentTurnDone, Spend: model.FoundryGraphJobSpend{USDMicros: 1000}, Steps: 2}))
}

// prepare records an action of turn, as its worker does.
func (f agentFixture) prepare(turn *model.FoundryAgentTurn, n int, expires time.Time) (*model.FoundryAgentAction, error) {
	a := &model.FoundryAgentAction{
		ID: id26(fmt.Sprintf("AA-%s-%03d-", f.tag, n)), TurnID: turn.ID, ThreadID: turn.ThreadID, WorkspaceID: f.workspaceID, Principal: agentPerson,
		Operation: "create_load", Target: "ontology:ws/o", Payload: json.RawMessage(`{"version_id":"v1"}`),
		PayloadHash: strings.Repeat(fmt.Sprint(n%10), 64), Display: json.RawMessage(`{}`), Approval: model.PersonApproval{ConfirmationID: "conf", TokenSealed: []byte("sealed"), KeyID: "k"},
		Status: model.FoundryAgentActionPrepared, ExpiresAt: expires,
	}
	return f.db.RecordFoundryAgentAction(context.Background(), "w1", a, 3, func(a *model.FoundryAgentAction) (json.RawMessage, error) {
		return json.Marshal(map[string]string{"type": "action_card", "action_id": a.ID})
	})
}

func refusal(t *testing.T, err error) model.FoundryAgentRefusalReason {
	t.Helper()
	var r model.FoundryAgentRefusal
	require.ErrorAs(t, err, &r)
	return r.Reason
}

func TestFoundryAgentSendAndClaim(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "send")
	require.NoError(t, f.send(1, 0))
	// One live turn a thread: the next message waits held.
	require.NoError(t, f.send(2, 1))
	held, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, f.turnID(2))
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentTurnHeld, held.Status)
	assert.Nil(t, held.FinishedAt)
	// Another user's thread isn't found.
	other := &model.FoundryAgentTurn{ID: f.turnID(9), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1), Principal: model.AgentPerson{UserID: "user-eve"},
		Kind: model.FoundryAgentTurnMessage, Input: "hi", MaxUSDMicros: 500_000}
	assert.ErrorIs(t, f.db.CreateFoundryAgentTurn(ctx, other, nil, f.limits(), nil), store.ErrNotFound)

	turn := f.claimed(t)
	assert.Equal(t, f.turnID(1), turn.ID)
	assert.Equal(t, model.FoundryAgentTurnRunning, turn.Status)
	assert.EqualValues(t, 500_000, turn.ReservedMicros)

	// Events and the transcript are written only under the lease.
	require.NoError(t, f.db.AppendFoundryAgentEvents(ctx, turn.ID, "w1", []json.RawMessage{json.RawMessage(`{"type":"started"}`)}))
	assert.ErrorIs(t, f.db.AppendFoundryAgentEvents(ctx, turn.ID, "w2", []json.RawMessage{json.RawMessage(`{}`)}), store.ErrNotFound)
	for i := range 3 {
		require.NoError(t, f.db.AppendFoundryAgentMessages(ctx, turn.ID, "w1", []model.FoundryAgentMessage{
			{Role: model.FoundryAgentRoleUser, Content: json.RawMessage(fmt.Sprintf(`[{"type":"text","text":"%d"}]`, i)), EstTokens: 1},
		}, 2))
	}
	messages, err := f.db.ListFoundryAgentMessages(ctx, f.threadID(1))
	require.NoError(t, err)
	require.Len(t, messages, 2, "only the newest are kept")
	assert.Equal(t, []int{2, 3}, []int{messages[0].Seq, messages[1].Seq})
	assert.ErrorIs(t, f.db.AppendFoundryAgentMessages(ctx, turn.ID, "w2", messages, 10), store.ErrNotFound)

	f.settle(t, turn)
	done, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, turn.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentTurnDone, done.Status)
	assert.EqualValues(t, 1000, done.Spend.USDMicros)
	assert.Equal(t, 2, done.Steps)
	assert.Equal(t, 1, done.LastSeq)
	assert.Zero(t, done.ReservedMicros)

	// The same client token is the same send.
	assert.ErrorIs(t, f.send(1, 1), store.ErrConflict)
	// The thread is free again: the held message is queued, after it.
	turns, err := f.db.ListFoundryAgentTurns(ctx, f.threadID(1), 10)
	require.NoError(t, err)
	require.Len(t, turns, 2)
	assert.Equal(t, f.turnID(1), turns[0].ID, "oldest first")
	assert.Equal(t, model.FoundryAgentTurnQueued, turns[1].Status)
	assert.Equal(t, f.turnID(2), f.claimed(t).ID, "the worker claims it")

	threads, next, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, nil, "", 10)
	require.NoError(t, err)
	assert.Empty(t, next)
	require.Len(t, threads, 1)
	none, _, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, model.AgentPerson{UserID: "user-eve"}, nil, "", 10)
	require.NoError(t, err)
	assert.Empty(t, none, "a thread is private to its user")
}

func TestFoundryAgentLimits(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "limits")
	limits := f.limits()
	limits.PerHour = 1
	t1 := &model.FoundryAgentTurn{ID: f.turnID(1), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1), Principal: agentPerson,
		Kind: model.FoundryAgentTurnMessage, Input: "one", MaxUSDMicros: 500_000}
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, t1, &model.FoundryAgentThread{ID: f.threadID(1), WorkspaceID: f.workspaceID, Principal: agentPerson,
		Title: "one", Runtime: model.FoundryAgentRuntimeAPI}, limits, nil))
	t2 := *t1
	t2.ID, t2.ThreadID = f.turnID(2), f.threadID(2)
	err := f.db.CreateFoundryAgentTurn(ctx, &t2, &model.FoundryAgentThread{ID: f.threadID(2), WorkspaceID: f.workspaceID, Principal: agentPerson,
		Title: "two", Runtime: model.FoundryAgentRuntimeAPI}, limits, nil)
	assert.Equal(t, model.FoundryAgentPerHour, refusal(t, err))

	// The month: one turn spent its whole cap and more.
	turn := f.claimed(t)
	require.NoError(t, f.db.SettleFoundryAgentTurn(ctx, turn.ID, "w1", model.FoundryAgentTurnOutcome{
		Status: model.FoundryAgentTurnDone, Spend: model.FoundryGraphJobSpend{USDMicros: 900_000}}))
	assert.Equal(t, model.FoundryAgentBudget, refusal(t, f.send(3, 0)))
}

func TestFoundryAgentClaimDefersAndCancels(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "defer")
	require.NoError(t, f.send(1, 0))
	require.NoError(t, f.send(2, 0))
	claim := f.claim()
	claim.Limits.Running = 1
	first, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
	require.NoError(t, err)
	require.NotNil(t, first)
	second, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
	require.NoError(t, err)
	assert.Nil(t, second, "the workspace runs one at a time")

	runningSpend(t, f.db, f.workspaceID, first.ID, model.AIWorkFounder, 30_000)
	cancelled, err := f.db.CancelFoundryAgentTurn(ctx, f.workspaceID, agentPerson, first.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentTurnCancelled, cancelled.Status)
	assert.EqualValues(t, 30_000, cancelled.Spend.USDMicros, "a cancelled run is charged what it reported")
	assert.False(t, holdsSpend(t, first.ID))
	assert.ErrorIs(t, f.db.RenewFoundryAgentTurnLease(ctx, first.ID, "w1", time.Minute), store.ErrNotFound)
	_, err = f.db.CancelFoundryAgentTurn(ctx, f.workspaceID, model.AgentPerson{UserID: "user-eve"}, f.turnID(2))
	assert.ErrorIs(t, err, store.ErrNotFound)

	// A deleted thread's queued turn is cancelled, not run.
	require.NoError(t, f.db.DeleteFoundryAgentThread(ctx, f.workspaceID, agentPerson, f.threadID(2)))
	gone, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, f.turnID(2))
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentTurnCancelled, gone.Status)
	_, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(2))
	assert.ErrorIs(t, err, store.ErrNotFound)
	assert.ErrorIs(t, f.db.DeleteFoundryAgentThread(ctx, f.workspaceID, agentPerson, f.threadID(2)), store.ErrNotFound)
}

func TestFoundryAgentActions(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "actions")
	require.NoError(t, f.send(1, 0))
	turn := f.claimed(t)
	a, err := f.prepare(turn, 1, time.Now().Add(5*time.Minute))
	require.NoError(t, err)
	// The same payload again in the turn is the same action, and no second card.
	again, err := f.prepare(turn, 1, time.Now().Add(5*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, a.ID, again.ID)
	found, err := f.db.GetFoundryAgentActionByPayload(ctx, turn.ID, a.PayloadHash)
	require.NoError(t, err)
	assert.Equal(t, a.ID, found.ID, "a turn's payload finds its action")
	_, err = f.db.GetFoundryAgentActionByPayload(ctx, turn.ID, strings.Repeat("e", 64))
	assert.ErrorIs(t, err, store.ErrNotFound)
	_, err = f.db.GetFoundryAgentActionByPayload(ctx, f.turnID(9), a.PayloadHash)
	assert.ErrorIs(t, err, store.ErrNotFound, "another turn's payload is its own")
	events, err := f.db.ListFoundryAgentEvents(ctx, turn.ID, 0, 10)
	require.NoError(t, err)
	assert.Len(t, events, 1)
	expired, err := f.prepare(turn, 2, time.Now().Add(-time.Second))
	require.NoError(t, err)
	for n := 3; n <= 4; n++ {
		_, err = f.prepare(turn, n, time.Now().Add(5*time.Minute))
		require.NoError(t, err)
	}
	_, err = f.prepare(turn, 5, time.Now().Add(5*time.Minute))
	assert.Equal(t, model.FoundryAgentTooManyCards, refusal(t, err), "three live cards at most")

	// A click waits for the turn to end.
	_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, a.PayloadHash)
	assert.Equal(t, model.FoundryAgentThreadBusy, refusal(t, err))
	f.settle(t, turn)

	_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, "user-eve", a.ID, a.PayloadHash)
	assert.ErrorIs(t, err, store.ErrNotFound, "only its person may run it")
	_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, strings.Repeat("f", 64))
	assert.Equal(t, model.FoundryAgentChanged, refusal(t, err))
	_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, expired.ID, expired.PayloadHash)
	assert.Equal(t, model.FoundryAgentExpired, refusal(t, err))
	marked, err := f.db.GetFoundryAgentAction(ctx, f.workspaceID, expired.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentActionExpired, marked.Status, "the expiry is kept")

	running, err := f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, a.PayloadHash)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentActionExecuting, running.Status)
	_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, a.PayloadHash)
	assert.Equal(t, model.FoundryAgentNotPrepared, refusal(t, err), "a double click runs once")
	// A send waits for the click, held.
	require.NoError(t, f.send(2, 1))

	next := &model.FoundryAgentTurn{ID: f.turnID(3), WorkspaceID: f.workspaceID, ThreadID: turn.ThreadID, Principal: agentPerson,
		Kind: model.FoundryAgentTurnActionResult, Input: a.ID, MaxUSDMicros: 500_000}
	require.NoError(t, f.db.FinishFoundryAgentAction(ctx, a.ID, model.FoundryAgentActionEnd{
		Status: model.FoundryAgentActionSucceeded, Result: json.RawMessage(`{"load":"l1"}`)}, next, json.RawMessage(`{"type":"action_result"}`)))
	assert.ErrorIs(t, f.db.FinishFoundryAgentAction(ctx, a.ID, model.FoundryAgentActionEnd{Status: model.FoundryAgentActionFailed, Error: "x"}, nil, nil),
		store.ErrNotFound, "it ends once")
	queued, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, next.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentTurnQueued, queued.Status)
	assert.Equal(t, 1, queued.LastSeq)
	// The held message waits for the action's result, then follows it.
	held, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, f.turnID(2))
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentTurnHeld, held.Status)
	f.settle(t, f.claimed(t))
	turns, err := f.db.ListFoundryAgentTurns(ctx, turn.ThreadID, 10)
	require.NoError(t, err)
	require.Len(t, turns, 3)
	assert.Equal(t, []string{turn.ID, next.ID, f.turnID(2)}, []string{turns[0].ID, turns[1].ID, turns[2].ID},
		"the held message takes its place once it is queued")
	assert.Equal(t, model.FoundryAgentTurnQueued, turns[2].Status)

	// Refresh and dismiss: the expired card comes back, then is dismissed.
	redrawn := json.RawMessage(`{"ontology":{"id":"o1","name":"Renamed"}}`)
	_, err = f.db.RefreshFoundryAgentAction(ctx, f.workspaceID, agentUser, expired.ID, strings.Repeat("f", 64), redrawn, "c2", []byte("s2"), "k",
		time.Now().Add(time.Minute))
	assert.Equal(t, model.FoundryAgentChanged, refusal(t, err))
	_, err = f.db.RefreshFoundryAgentAction(ctx, f.workspaceID, agentUser, expired.ID, expired.PayloadHash, json.RawMessage(`{`), "c2", []byte("s2"), "k",
		time.Now().Add(time.Minute))
	assert.Error(t, err, "a display that isn't JSON is never stored")
	refreshed, err := f.db.RefreshFoundryAgentAction(ctx, f.workspaceID, agentUser, expired.ID, expired.PayloadHash, redrawn, "c2", []byte("s2"), "k",
		time.Now().Add(time.Minute))
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentActionPrepared, refreshed.Status)
	assert.Equal(t, "c2", refreshed.Approval.(model.PersonApproval).ConfirmationID)
	assert.JSONEq(t, string(redrawn), string(refreshed.Display), "the card as drawn again")
	assert.Nil(t, refreshed.DecidedAt)
	dismissed, err := f.db.DismissFoundryAgentAction(ctx, f.workspaceID, agentUser, expired.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentActionDismissed, dismissed.Status)
	_, err = f.db.DismissFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID)
	assert.Equal(t, model.FoundryAgentNotPrepared, refusal(t, err))
	_, err = f.db.RefreshFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, a.PayloadHash, redrawn, "c3", []byte("s3"), "k", time.Now())
	assert.Equal(t, model.FoundryAgentNotPrepared, refusal(t, err), "a run action is never prepared again")

	actions, err := f.db.ListFoundryAgentActions(ctx, turn.ThreadID)
	require.NoError(t, err)
	assert.Len(t, actions, 4)
}

func TestFoundryAgentStaleClickReadsUnknown(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "stale")
	require.NoError(t, f.send(1, 0))
	turn := f.claimed(t)
	a, err := f.prepare(turn, 1, time.Now().Add(5*time.Minute))
	require.NoError(t, err)
	f.settle(t, turn)
	_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, a.PayloadHash)
	require.NoError(t, err)
	_, err = testDB.Exec(`UPDATE foundry_agent_actions SET decided_at = NOW(6) - INTERVAL 3 MINUTE WHERE id=?`, a.ID)
	require.NoError(t, err)
	stale, err := f.db.GetFoundryAgentAction(ctx, f.workspaceID, a.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentActionUnknown, stale.Shown(time.Now()))
	// A send ends the click that lost its process, and goes ahead.
	require.NoError(t, f.send(2, 1))
	ended, err := f.db.GetFoundryAgentAction(ctx, f.workspaceID, a.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentActionUnknown, ended.Status)
	// The click's process, back after all, records nothing over the unknown.
	assert.ErrorIs(t, f.db.FinishFoundryAgentAction(ctx, a.ID, model.FoundryAgentActionEnd{Status: model.FoundryAgentActionFailed, Error: "x"}, nil, nil),
		store.ErrNotFound)
}

func TestFoundryAgentClickEndsThoughATurnWentLive(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "raced")
	require.NoError(t, f.send(1, 0))
	turn := f.claimed(t)
	a, err := f.prepare(turn, 1, time.Now().Add(5*time.Minute))
	require.NoError(t, err)
	f.settle(t, turn)
	_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, a.PayloadHash)
	require.NoError(t, err)
	// Another writer queued a turn in the thread meanwhile.
	_, err = testDB.Exec(`INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros)
VALUES (?, ?, ?, ?, 'api', 'message', 'hi', 'queued', 1)`, f.turnID(7), f.workspaceID, turn.ThreadID, agentUser)
	require.NoError(t, err)
	next := &model.FoundryAgentTurn{ID: f.turnID(8), WorkspaceID: f.workspaceID, ThreadID: turn.ThreadID, Principal: agentPerson,
		Kind: model.FoundryAgentTurnActionResult, Input: a.ID, MaxUSDMicros: 500_000}
	require.NoError(t, f.db.FinishFoundryAgentAction(ctx, a.ID, model.FoundryAgentActionEnd{Status: model.FoundryAgentActionFailed, Error: "no"},
		next, json.RawMessage(`{"type":"action_result"}`)))
	ended, err := f.db.GetFoundryAgentAction(ctx, f.workspaceID, a.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentActionFailed, ended.Status, "the click's end stands")
	_, err = f.db.GetFoundryAgentTurn(ctx, f.workspaceID, next.ID)
	assert.ErrorIs(t, err, store.ErrNotFound)
}

// whileLocked holds turn's thread locked in a transaction of its own, runs
// call beside it, and runs change in the holder once call waits for the
// lock, then commits: what a send or click that committed while call waited
// must see.
func whileLocked(t *testing.T, threadID string, call func() error, change func(*sql.Tx) error) (callErr, changeErr error) {
	t.Helper()
	tx, err := testDB.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	var locked string
	require.NoError(t, tx.QueryRow(`SELECT id FROM foundry_agent_threads WHERE id=? FOR UPDATE`, threadID).Scan(&locked))
	done := make(chan error, 1)
	go func() { done <- call() }()
	var early error
	returned := false
	var seen []string
	waited := assert.Eventually(t, func() bool {
		select {
		case early = <-done:
			returned = true
			return true
		default:
		}
		rows, err := testDB.Query(`SELECT trx_state, COALESCE(trx_query, '') FROM information_schema.innodb_trx`)
		if err != nil {
			seen = []string{err.Error()}
			return false
		}
		defer rows.Close()
		seen = nil
		for rows.Next() {
			var state, query string
			_ = rows.Scan(&state, &query)
			seen = append(seen, state+": "+query)
			if state == "LOCK WAIT" && strings.Contains(query, "foundry_agent_threads") {
				return true
			}
		}
		return false
		// InnoDB refreshes innodb_trx only when it wasn't read for 100 ms.
	}, 10*time.Second, 200*time.Millisecond, "call waits for the thread's lock")
	require.True(t, waited, "transactions: %v", seen)
	require.False(t, returned, "call returned before it waited for the lock: %v (%v)", early, seen)
	changeErr = change(tx)
	if changeErr != nil {
		_ = tx.Rollback()
	} else {
		require.NoError(t, tx.Commit())
	}
	return <-done, changeErr
}

func TestFoundryAgentClickSeesWhatCommittedWhileItWaited(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "waited")
	require.NoError(t, f.send(1, 0))
	turn := f.claimed(t)
	a, err := f.prepare(turn, 1, time.Now().Add(5*time.Minute))
	require.NoError(t, err)
	b, err := f.prepare(turn, 2, time.Now().Add(5*time.Minute))
	require.NoError(t, err)
	f.settle(t, turn)
	click := func() error {
		_, err := f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, b.ID, b.PayloadHash)
		return err
	}

	// Another click started first.
	clicked, changed := whileLocked(t, turn.ThreadID, click, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE foundry_agent_actions SET status='executing', decided_by=?, decided_at=NOW(6) WHERE id=?`, agentUser, a.ID)
		return err
	})
	require.NoError(t, changed)
	assert.Equal(t, model.FoundryAgentThreadBusy, refusal(t, clicked), "two clicks of a thread never run at once")
	require.NoError(t, f.db.FinishFoundryAgentAction(ctx, a.ID, model.FoundryAgentActionEnd{Status: model.FoundryAgentActionFailed, Error: "x"}, nil, nil))

	// A message was sent first.
	clicked, changed = whileLocked(t, turn.ThreadID, click, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros)
VALUES (?, ?, ?, ?, 'api', 'message', 'hi', 'queued', 1)`, f.turnID(7), f.workspaceID, turn.ThreadID, agentUser)
		return err
	})
	require.NoError(t, changed)
	assert.Equal(t, model.FoundryAgentThreadBusy, refusal(t, clicked), "a click waits for the turn sent before it")
	still, err := f.db.GetFoundryAgentAction(ctx, f.workspaceID, b.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentActionPrepared, still.Status)
}

// A send's sweep of the thread's actions and a click's end take the thread's
// lock first, so neither deadlocks the other.
func TestFoundryAgentClickEndsBesideASend(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "order")
	require.NoError(t, f.send(1, 0))
	turn := f.claimed(t)
	a, err := f.prepare(turn, 1, time.Now().Add(5*time.Minute))
	require.NoError(t, err)
	f.settle(t, turn)
	_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, a.PayloadHash)
	require.NoError(t, err)
	next := &model.FoundryAgentTurn{ID: f.turnID(2), WorkspaceID: f.workspaceID, ThreadID: turn.ThreadID, Principal: agentPerson,
		Kind: model.FoundryAgentTurnActionResult, Input: a.ID, MaxUSDMicros: 500_000}
	finished, swept := whileLocked(t, turn.ThreadID, func() error {
		return f.db.FinishFoundryAgentAction(ctx, a.ID, model.FoundryAgentActionEnd{Status: model.FoundryAgentActionFailed, Error: "no"}, next,
			json.RawMessage(`{"type":"action_result"}`))
	}, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE foundry_agent_actions SET status='unknown', error='x'
WHERE thread_id=? AND status='executing' AND decided_at < NOW(6) - INTERVAL 1 HOUR`, turn.ThreadID)
		return err
	})
	require.NoError(t, swept)
	require.NoError(t, finished)
	queued, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, next.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentRuntimeAPI, queued.Runtime, "it takes its thread's runtime")
}

// A double click on Send in a thread is the same turn, not a busy thread.
func TestFoundryAgentDoubleSendInAThread(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "double")
	require.NoError(t, f.send(1, 0))
	f.settle(t, f.claimed(t))
	sent, changed := whileLocked(t, f.threadID(1), func() error { return f.send(2, 1) }, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, client_token, max_usd_micros)
VALUES (?, ?, ?, ?, 'api', 'message', 'message 2', 'queued', 'send-2', 1)`, f.turnID(9), f.workspaceID, f.threadID(1), agentUser)
		return err
	})
	require.NoError(t, changed)
	assert.ErrorIs(t, sent, store.ErrConflict)
	// Another message while the turn is live waits held.
	require.NoError(t, f.send(3, 1))
	third, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, f.turnID(3))
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentTurnHeld, third.Status)
	_, err = f.db.GetFoundryAgentTurnByClientToken(ctx, f.workspaceID, agentPerson, "send-2")
	require.NoError(t, err)
}

// A turn whose attempt died is claimed again, charged what the dead attempt
// last reported, which its cap counts.
func TestFoundryAgentReclaimChargesADeadAttempt(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "lapse")
	require.NoError(t, f.send(1, 0))
	first := f.claimed(t)
	runningSpend(t, f.db, f.workspaceID, first.ID, model.AIWorkFounder, 30_000)
	_, err := testDB.Exec(`UPDATE foundry_agent_turns SET lease_until = NOW(6) - INTERVAL 1 SECOND WHERE id=?`, first.ID)
	require.NoError(t, err)
	again := f.claimed(t)
	assert.Equal(t, first.ID, again.ID)
	assert.Equal(t, 2, again.Attempts)
	assert.EqualValues(t, 30_000, again.Spend.USDMicros)
	assert.False(t, holdsSpend(t, first.ID))
	assert.EqualValues(t, 500_000, again.ReservedMicros)
	f.settle(t, again)
	done, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, first.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 31_000, done.Spend.USDMicros)
}

// Deleting a thread charges its running turn what it reported, not its cap.
func TestFoundryAgentThreadDeletionChargesItsRunningTurn(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "delspend")
	require.NoError(t, f.send(1, 0))
	live := f.claimed(t)
	runningSpend(t, f.db, f.workspaceID, live.ID, model.AIWorkFounder, 30_000)
	require.NoError(t, f.send(2, 1))
	require.NoError(t, f.db.DeleteFoundryAgentThread(ctx, f.workspaceID, agentPerson, f.threadID(1)))
	for id, spent := range map[string]int64{live.ID: 30_000, f.turnID(2): 0} {
		turn, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, id)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryAgentTurnCancelled, turn.Status)
		assert.Equal(t, spent, turn.Spend.USDMicros)
		assert.Zero(t, turn.ReservedMicros)
		assert.False(t, holdsSpend(t, id))
	}
}

func TestFoundryAgentClaimTakesItsRuntimeOnly(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "runtime")
	turn := &model.FoundryAgentTurn{ID: f.turnID(1), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1), Principal: agentPerson,
		Kind: model.FoundryAgentTurnMessage, Input: "hi", MaxUSDMicros: 500_000}
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn, &model.FoundryAgentThread{ID: f.threadID(1), WorkspaceID: f.workspaceID,
		Principal: agentPerson, Title: "hi", Runtime: model.FoundryAgentRuntimeClaudeCode}, f.limits(), nil))
	none, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", f.claim())
	require.NoError(t, err)
	assert.Nil(t, none, "the API's worker leaves a helper's turns")
	// A helper runs no automation's turns: its claim names no automations' limits.
	claim := f.claim()
	claim.Runtime, claim.Automations = model.FoundryAgentRuntimeClaudeCode, model.FoundryAgentLimits{}
	got, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, model.FoundryAgentRuntimeClaudeCode, got.Runtime)
	claim.Runtime = ""
	_, err = f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
	assert.Error(t, err, "a claim names its runtime")
	claim.Runtime = model.FoundryAgentRuntimeAPI
	_, err = f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
	assert.Error(t, err, "the worker's claim bounds automations' turns")
}

func TestFoundryAgentClaimFailsADeletedWorkspacesTurn(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gone")
	require.NoError(t, f.send(1, 0))
	_, err := testDB.Exec(`UPDATE workspaces SET deleted_at=NOW(6) WHERE id=?`, f.workspaceID)
	require.NoError(t, err)
	none, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", f.claim())
	require.NoError(t, err)
	assert.Nil(t, none)
	failed, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, f.turnID(1))
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentTurnFailed, failed.Status)
	require.NotNil(t, failed.Error)
	assert.Equal(t, "the workspace was deleted", *failed.Error)
}

// A step's final text replaces its text_delta events in one transaction, and
// a poller past some of them reads on from the text.
func TestFoundryAgentTextSupersedesItsDeltas(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "text")
	require.NoError(t, f.send(1, 0))
	turn := f.claimed(t)
	ev := func(s string) json.RawMessage { return json.RawMessage(s) }
	require.NoError(t, f.db.AppendFoundryAgentEvents(ctx, turn.ID, "w1", []json.RawMessage{
		ev(`{"type":"started","model":"m","attempt":1}`),
		ev(`{"type":"text_delta","step":1,"text":"Hel"}`),
		ev(`{"type":"text_delta","step":1,"text":"lo"}`),
		ev(`{"type":"tool_call","tool_use_id":"a"}`),
		ev(`{"type":"text_delta","step":2,"text":"Still going"}`),
	}))
	seen, err := f.db.ListFoundryAgentEvents(ctx, turn.ID, 0, 2)
	require.NoError(t, err)
	require.Len(t, seen, 2, "a poller that read the first delta")

	assert.ErrorIs(t, f.db.FinishFoundryAgentText(ctx, turn.ID, "w2", 1, nil), store.ErrNotFound, "only under the lease")
	require.NoError(t, f.db.FinishFoundryAgentText(ctx, turn.ID, "w1", 1, []json.RawMessage{ev(`{"type":"text","step":1,"text":"Hello"}`)}))
	all, err := f.db.ListFoundryAgentEvents(ctx, turn.ID, 0, 100)
	require.NoError(t, err)
	var types []string
	for _, e := range all {
		var head struct {
			Type string
			Step int
		}
		require.NoError(t, json.Unmarshal(e.Event, &head))
		types = append(types, fmt.Sprintf("%s/%d", head.Type, head.Step))
	}
	assert.Equal(t, []string{"started/0", "tool_call/0", "text_delta/2", "text/1"}, types, "only step 1's deltas go")
	next, err := f.db.ListFoundryAgentEvents(ctx, turn.ID, seen[1].Seq, 100)
	require.NoError(t, err)
	require.Len(t, next, 3)
	assert.Equal(t, 6, next[2].Seq, "the text comes after every event before it")

	// A step that ended with no text (its words were blank) drops its deltas alone.
	require.NoError(t, f.db.FinishFoundryAgentText(ctx, turn.ID, "w1", 2, nil))
	all, err = f.db.ListFoundryAgentEvents(ctx, turn.ID, 0, 100)
	require.NoError(t, err)
	assert.Len(t, all, 3)
	f.settle(t, turn)
	done, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, turn.ID)
	require.NoError(t, err)
	assert.Equal(t, 6, done.LastSeq, "seq never goes back")
}

// A helper's thread runs on its owner's subscription: its turns are stored
// with a cap of 0, spend nothing of the month's budget (even one spent), are
// claimed by their runtime alone, and keep the CLI's session under the lease.
func TestFoundryAgentSubscriptionTurns(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "subs")
	limits := f.limits()
	limits.CapMicros = 1
	token := "sub-1"
	turn := &model.FoundryAgentTurn{ID: f.turnID(1), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1), Principal: agentPerson,
		Kind: model.FoundryAgentTurnMessage, Input: "load it", ClientToken: &token, MaxUSDMicros: 500_000}
	thread := &model.FoundryAgentThread{ID: f.threadID(1), WorkspaceID: f.workspaceID, Principal: agentPerson, Title: "Load it",
		Runtime: model.FoundryAgentRuntimeClaudeCode}
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn, thread, limits, nil), "a $0 turn fits any budget")
	stored, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, turn.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentRuntimeClaudeCode, stored.Runtime)
	assert.Zero(t, stored.MaxUSDMicros)

	// An 'api' claim never takes it; its own runtime's does.
	none, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", f.claim())
	require.NoError(t, err)
	assert.Nil(t, none)
	claim := f.claim()
	claim.Runtime = model.FoundryAgentRuntimeCodex
	none, err = f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
	require.NoError(t, err)
	assert.Nil(t, none)
	claim.Runtime = model.FoundryAgentRuntimeClaudeCode
	claimed, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Zero(t, claimed.ReservedMicros)

	// The session is kept only under the lease.
	assert.ErrorIs(t, f.db.SetFoundryAgentThreadSession(ctx, claimed.ID, "w2", "s-1"), store.ErrNotFound)
	require.NoError(t, f.db.SetFoundryAgentThreadSession(ctx, claimed.ID, "w1", "s-1"))
	got, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(1))
	require.NoError(t, err)
	assert.Equal(t, "s-1", got.RuntimeSessionID)
	assert.Error(t, f.db.SetFoundryAgentThreadSession(ctx, claimed.ID, "w1", strings.Repeat("s", 129)))

	// Its action's continuation is a $0 turn too.
	a, err := f.prepare(claimed, 1, time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.NoError(t, f.db.SettleFoundryAgentTurn(ctx, claimed.ID, "w1", model.FoundryAgentTurnOutcome{Status: model.FoundryAgentTurnDone, Steps: 1}))
	_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, a.PayloadHash)
	require.NoError(t, err)
	next := &model.FoundryAgentTurn{ID: f.turnID(2), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1), Principal: agentPerson,
		Kind: model.FoundryAgentTurnActionResult, Input: a.ID, MaxUSDMicros: 500_000}
	require.NoError(t, f.db.FinishFoundryAgentAction(ctx, a.ID, model.FoundryAgentActionEnd{Status: model.FoundryAgentActionSucceeded,
		Result: json.RawMessage(`{}`)}, next, json.RawMessage(`{"type":"action_result"}`)))
	queued, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, next.ID)
	require.NoError(t, err)
	assert.Zero(t, queued.MaxUSDMicros)
	assert.Equal(t, model.FoundryAgentRuntimeClaudeCode, queued.Runtime)

	// The table refuses an 'api' turn without a cap, and a helper's with one.
	_, err = testDB.Exec(`INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros)
VALUES (?, ?, ?, ?, 'api', 'message', 'x', 'queued', 0)`, f.turnID(3), f.workspaceID, f.threadID(7), agentUser)
	assert.Error(t, err)
	_, err = testDB.Exec(`INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros)
VALUES (?, ?, ?, ?, 'codex', 'message', 'x', 'queued', 5)`, f.turnID(4), f.workspaceID, f.threadID(8), agentUser)
	assert.Error(t, err)
}

// A turn that leaves its helper moves its helper's thread onto Foundry's
// worker as it is queued, in the same transaction: the thread forgets its CLI
// session, and the turn is an 'api' turn, with its cap. A turn the store
// refuses moves nothing, and so does a click's whose continuation another
// turn beat to the thread.
func TestFoundryAgentThreadLeavesItsHelper(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "leaves")
	// helperThread starts thread n on Claude Code, which kept session s-n,
	// and returns its done turn.
	helperThread := func(n int) *model.FoundryAgentTurn {
		first := &model.FoundryAgentTurn{ID: f.turnID(n), WorkspaceID: f.workspaceID, ThreadID: f.threadID(n), Principal: agentPerson,
			Kind: model.FoundryAgentTurnMessage, Input: "load it", MaxUSDMicros: 500_000}
		require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, first, &model.FoundryAgentThread{ID: f.threadID(n), WorkspaceID: f.workspaceID,
			Principal: agentPerson, Title: "Load it", Runtime: model.FoundryAgentRuntimeClaudeCode}, f.limits(), nil))
		claim := f.claim()
		claim.Runtime = model.FoundryAgentRuntimeClaudeCode
		claimed, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
		require.NoError(t, err)
		require.NotNil(t, claimed)
		require.NoError(t, f.db.SetFoundryAgentThreadSession(ctx, claimed.ID, "w1", fmt.Sprintf("s-%d", n)))
		return claimed
	}
	onHelper := func(n int) {
		t.Helper()
		got, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(n))
		require.NoError(t, err)
		assert.Equal(t, model.FoundryAgentRuntimeClaudeCode, got.Runtime)
		assert.Equal(t, fmt.Sprintf("s-%d", n), got.RuntimeSessionID)
	}
	moved := func(n int, turnID string) {
		t.Helper()
		got, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(n))
		require.NoError(t, err)
		assert.Equal(t, model.FoundryAgentRuntimeAPI, got.Runtime)
		assert.Empty(t, got.RuntimeSessionID, "the helper's session is forgotten")
		stored, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, turnID)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryAgentRuntimeAPI, stored.Runtime)
		assert.Equal(t, int64(500_000), stored.MaxUSDMicros)
		assert.False(t, stored.LeavesHelper, "a request, never stored")
	}

	// A message.
	f.settle(t, helperThread(1))
	next := func(n int) *model.FoundryAgentTurn {
		return &model.FoundryAgentTurn{ID: f.turnID(n), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1), Principal: agentPerson,
			Kind: model.FoundryAgentTurnMessage, Input: "and again", MaxUSDMicros: 500_000, LeavesHelper: true}
	}
	one := f.limits()
	one.PerHour = 1
	assert.Equal(t, model.FoundryAgentPerHour, refusal(t, f.db.CreateFoundryAgentTurn(ctx, next(2), nil, one, nil)))
	onHelper(1)
	broke := f.limits()
	broke.CapMicros = 400_000
	assert.Equal(t, model.FoundryAgentBudget, refusal(t, f.db.CreateFoundryAgentTurn(ctx, next(2), nil, broke, nil)),
		"leaving, it is capped as Foundry's worker's")
	onHelper(1)
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, next(2), nil, f.limits(), nil))
	moved(1, f.turnID(2))
	newThread := next(3)
	newThread.ThreadID = f.threadID(3)
	assert.Error(t, f.db.CreateFoundryAgentTurn(ctx, newThread, &model.FoundryAgentThread{ID: f.threadID(3), WorkspaceID: f.workspaceID,
		Principal: agentPerson, Title: "New", Runtime: model.FoundryAgentRuntimeAPI}, f.limits(), nil), "a new thread has no helper to leave")

	// A click's continuation.
	click := func(n int) (*model.FoundryAgentAction, *model.FoundryAgentTurn) {
		turn := helperThread(n)
		a, err := f.prepare(turn, n, time.Now().Add(5*time.Minute))
		require.NoError(t, err)
		require.NoError(t, f.db.SettleFoundryAgentTurn(ctx, turn.ID, "w1", model.FoundryAgentTurnOutcome{Status: model.FoundryAgentTurnDone, Steps: 1}))
		_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, a.PayloadHash)
		require.NoError(t, err)
		return a, &model.FoundryAgentTurn{ID: f.turnID(n + 1), WorkspaceID: f.workspaceID, ThreadID: f.threadID(n), Principal: agentPerson,
			Kind: model.FoundryAgentTurnActionResult, Input: a.ID, MaxUSDMicros: 500_000, LeavesHelper: true}
	}
	a, continuation := click(4)
	require.NoError(t, f.db.FinishFoundryAgentAction(ctx, a.ID, model.FoundryAgentActionEnd{Status: model.FoundryAgentActionFailed, Error: "no"},
		continuation, json.RawMessage(`{"type":"action_result"}`)))
	moved(4, continuation.ID)

	a, continuation = click(6)
	_, err := testDB.Exec(`INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros)
VALUES (?, ?, ?, ?, 'claude_code', 'message', 'hi', 'queued', 0)`, f.turnID(9), f.workspaceID, f.threadID(6), agentUser)
	require.NoError(t, err)
	require.NoError(t, f.db.FinishFoundryAgentAction(ctx, a.ID, model.FoundryAgentActionEnd{Status: model.FoundryAgentActionFailed, Error: "no"},
		continuation, json.RawMessage(`{"type":"action_result"}`)))
	onHelper(6)
	_, err = f.db.GetFoundryAgentTurn(ctx, f.workspaceID, continuation.ID)
	assert.ErrorIs(t, err, store.ErrNotFound, "another turn went live first")
}

func TestFoundryAgentUnclaimedHelperTurnsEnd(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "unclaimed")
	sendOn := func(n int, runtime model.FoundryAgentRuntime) {
		t.Helper()
		turn := &model.FoundryAgentTurn{ID: f.turnID(n), WorkspaceID: f.workspaceID, ThreadID: f.threadID(n), Principal: agentPerson,
			Kind: model.FoundryAgentTurnMessage, Input: "hi", MaxUSDMicros: 500_000}
		require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn, &model.FoundryAgentThread{ID: f.threadID(n), WorkspaceID: f.workspaceID,
			Principal: agentPerson, Title: "hi", Runtime: runtime}, f.limits(), nil))
	}
	// 1 waited long, 2 just now, 3 is Codex's, 4 the worker's; 5 ran, and
	// its helper stopped long ago; 6 runs under a live lease.
	for n, runtime := range map[int]model.FoundryAgentRuntime{1: model.FoundryAgentRuntimeClaudeCode, 2: model.FoundryAgentRuntimeClaudeCode,
		3: model.FoundryAgentRuntimeCodex, 4: model.FoundryAgentRuntimeAPI, 5: model.FoundryAgentRuntimeClaudeCode, 6: model.FoundryAgentRuntimeClaudeCode} {
		sendOn(n, runtime)
	}
	long := time.Now().UTC().Add(-10 * time.Minute)
	for _, n := range []int{1, 3, 4} {
		_, err := testDB.Exec(`UPDATE foundry_agent_turns SET next_attempt_at=? WHERE id=?`, long, f.turnID(n))
		require.NoError(t, err)
	}
	// Running as a claim leaves a turn: charged (nothing, on a helper's) and started.
	const running = `UPDATE foundry_agent_turns SET status='running', attempts=1, lease_owner=?, lease_until=?, charged_at=NOW(6), started_at=NOW(6)
WHERE id=?`
	_, err := testDB.Exec(running, "gone", long, f.turnID(5))
	require.NoError(t, err)
	_, err = testDB.Exec(running, "live", time.Now().UTC().Add(time.Minute), f.turnID(6))
	require.NoError(t, err)

	_, err = f.db.EndUnclaimedFoundryAgentTurns(ctx, model.FoundryAgentRuntimeAPI, time.Now(), "x")
	assert.Error(t, err, "the worker claims its own")
	_, err = f.db.EndUnclaimedFoundryAgentTurns(ctx, model.FoundryAgentRuntimeClaudeCode, time.Now(), "")
	assert.Error(t, err, "an end says why")

	ended, err := f.db.EndUnclaimedFoundryAgentTurns(ctx, model.FoundryAgentRuntimeClaudeCode, time.Now().Add(-3*time.Minute), "No helper picked this up.")
	require.NoError(t, err)
	assert.EqualValues(t, 2, ended)
	for n, want := range map[int]model.FoundryAgentTurnStatus{1: model.FoundryAgentTurnFailed, 2: model.FoundryAgentTurnQueued,
		3: model.FoundryAgentTurnQueued, 4: model.FoundryAgentTurnQueued, 5: model.FoundryAgentTurnFailed, 6: model.FoundryAgentTurnRunning} {
		got, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, f.turnID(n))
		require.NoError(t, err)
		assert.Equal(t, want, got.Status, "turn %d", n)
		if want == model.FoundryAgentTurnFailed {
			require.NotNil(t, got.Error)
			assert.Equal(t, "No helper picked this up.", *got.Error)
			assert.Nil(t, got.LeaseOwner)
			assert.NotNil(t, got.FinishedAt)
		}
	}
	// Its thread takes a message again.
	again := &model.FoundryAgentTurn{ID: f.turnID(7), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1), Principal: agentPerson,
		Kind: model.FoundryAgentTurnMessage, Input: "again", MaxUSDMicros: 500_000}
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, again, nil, f.limits(), nil))
}

// questions are what Ada's turn asks her.
var agentQuestions = &model.FoundryAgentAsked{Questions: []agentquestion.Question{
	{ID: "q1", Header: "Ontology", Text: "Which ontology?", Blocking: true,
		Choice: &agentquestion.Choice{Options: []agentquestion.Option{{Label: "Sales graph"}, {Label: "A new one"}}}, Recommended: "Sales graph"},
	{ID: "q2", Text: "What should it answer?"},
}}

// answer queues Ada's answers, n, to the questions turn asked in thread.
func (f agentFixture) answer(n, thread int, asked string, answers []agentquestion.Answer) error {
	token := fmt.Sprintf("answer-%d", n)
	t := &model.FoundryAgentTurn{ID: f.turnID(n), WorkspaceID: f.workspaceID, ThreadID: f.threadID(thread), Principal: agentPerson,
		Kind: model.FoundryAgentTurnAnswers, Input: asked, Answers: answers, ClientToken: &token, MaxUSDMicros: 500_000}
	first, _ := json.Marshal(map[string]any{"type": "answers", "turn_id": asked})
	return f.db.CreateFoundryAgentTurn(context.Background(), t, nil, f.limits(), first)
}

// A turn asks once, under its lease; its answers are the thread's next
// turn, while it is the newest, and only once.
func TestFoundryAgentQuestionsAndAnswers(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "ask")
	require.NoError(t, f.send(1, 0))
	turn := f.claimed(t)
	event := json.RawMessage(`{"type":"questions"}`)
	assert.ErrorIs(t, f.db.AskFoundryAgentQuestions(ctx, turn.ID, "w2", agentQuestions, event), store.ErrNotFound, "another's lease")
	assert.Error(t, f.db.AskFoundryAgentQuestions(ctx, turn.ID, "w1", &model.FoundryAgentAsked{}, event), "no questions")
	require.NoError(t, f.db.AskFoundryAgentQuestions(ctx, turn.ID, "w1", agentQuestions, event))
	require.NoError(t, f.db.AskFoundryAgentQuestions(ctx, turn.ID, "w1", agentQuestions, event), "a replay asks the same again")
	other := &model.FoundryAgentAsked{Questions: agentQuestions.Questions[1:]}
	assert.ErrorIs(t, f.db.AskFoundryAgentQuestions(ctx, turn.ID, "w1", other, event), store.ErrConflict, "a turn asks once")
	events, err := f.db.ListFoundryAgentEvents(ctx, turn.ID, 0, 10)
	require.NoError(t, err)
	assert.Len(t, events, 1, "the replay showed nothing more")

	// Not yet ended, its questions are not open.
	answers := []agentquestion.Answer{{QuestionID: "q1", Options: []string{"Sales graph"}}}
	assert.Equal(t, model.FoundryAgentThreadBusy, refusal(t, f.answer(2, 1, turn.ID, answers)))
	f.settle(t, turn)
	stored, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, turn.ID)
	require.NoError(t, err)
	assert.Equal(t, agentQuestions, stored.Asked)
	assert.Nil(t, stored.Answers)

	require.NoError(t, f.answer(2, 1, turn.ID, answers))
	answering, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, f.turnID(2))
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentTurnAnswers, answering.Kind)
	assert.Equal(t, turn.ID, answering.Input)
	assert.Equal(t, answers, answering.Answers)
	assert.Nil(t, answering.Asked)
	assert.Equal(t, 1, answering.LastSeq, "opened by its answers event")
	events, err = f.db.ListFoundryAgentEvents(ctx, answering.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.JSONEq(t, `{"type":"answers","turn_id":"`+turn.ID+`"}`, string(events[0].Event))

	// Answered once: the same click finds its turn, another is refused.
	assert.ErrorIs(t, f.answer(2, 1, turn.ID, answers), store.ErrConflict)
	next := f.claimed(t)
	f.settle(t, next)
	assert.Equal(t, model.FoundryAgentQuestionsClosed, refusal(t, f.answer(3, 1, turn.ID, answers)))

	// A thread that went on since closes them, as does a turn that asked
	// nothing, or one that failed.
	require.NoError(t, f.send(4, 0))
	asking := f.claimed(t)
	require.NoError(t, f.db.AskFoundryAgentQuestions(ctx, asking.ID, "w1", agentQuestions, event))
	f.settle(t, asking)
	require.NoError(t, f.send(5, 4))
	f.settle(t, f.claimed(t))
	assert.Equal(t, model.FoundryAgentQuestionsClosed, refusal(t, f.answer(6, 4, asking.ID, answers)), "the person wrote since")
	assert.Equal(t, model.FoundryAgentQuestionsClosed, refusal(t, f.answer(7, 4, f.turnID(5), answers)), "it asked nothing")
	require.NoError(t, f.send(8, 0))
	failing := f.claimed(t)
	require.NoError(t, f.db.AskFoundryAgentQuestions(ctx, failing.ID, "w1", agentQuestions, event))
	require.NoError(t, f.db.SettleFoundryAgentTurn(ctx, failing.ID, "w1", model.FoundryAgentTurnOutcome{Status: model.FoundryAgentTurnFailed, Error: "x"}))
	assert.Equal(t, model.FoundryAgentQuestionsClosed, refusal(t, f.answer(9, 8, failing.ID, answers)), "it failed")

	// Answers count toward the hour's messages.
	var counted int
	require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_agent_turns WHERE workspace_id=? AND kind='answers'`, f.workspaceID).Scan(&counted))
	assert.Equal(t, 1, counted)
	limits := f.limits()
	limits.PerHour = 6
	token := "answer-limited"
	require.NoError(t, f.send(10, 0))
	limited := f.claimed(t)
	require.NoError(t, f.db.AskFoundryAgentQuestions(ctx, limited.ID, "w1", agentQuestions, event))
	f.settle(t, limited)
	over := &model.FoundryAgentTurn{ID: f.turnID(11), WorkspaceID: f.workspaceID, ThreadID: f.threadID(10), Principal: agentPerson,
		Kind: model.FoundryAgentTurnAnswers, Input: limited.ID, Answers: answers, ClientToken: &token, MaxUSDMicros: 500_000}
	assert.Equal(t, model.FoundryAgentPerHour, refusal(t, f.db.CreateFoundryAgentTurn(ctx, over, nil, limits, nil)), "five messages and an answer")
}

// The store refuses what its checks can't hold: answers without an answers
// turn, an answers turn without answers, a new thread's answers.
func TestFoundryAgentAnswersShape(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "ashape")
	answers := []agentquestion.Answer{}
	bad := &model.FoundryAgentTurn{ID: f.turnID(1), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1), Principal: agentPerson,
		Kind: model.FoundryAgentTurnMessage, Input: "hi", Answers: answers, MaxUSDMicros: 500_000}
	assert.Error(t, f.db.CreateFoundryAgentTurn(ctx, bad, nil, f.limits(), nil), "a message with answers")
	bad.Kind, bad.Answers = model.FoundryAgentTurnAnswers, nil
	assert.Error(t, f.db.CreateFoundryAgentTurn(ctx, bad, nil, f.limits(), nil), "answers without any")
	bad.Answers = answers
	thread := &model.FoundryAgentThread{ID: f.threadID(1), WorkspaceID: f.workspaceID, Principal: agentPerson, Title: "x", Runtime: model.FoundryAgentRuntimeAPI}
	assert.Error(t, f.db.CreateFoundryAgentTurn(ctx, bad, thread, f.limits(), nil), "a new thread's answers")
	_, err := testDB.Exec(`INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros, answers)
VALUES (?, ?, ?, ?, 'api', 'message', 'hi', 'done', 1, '[]')`, f.turnID(2), f.workspaceID, f.threadID(2), agentUser)
	assert.Error(t, err, "the check refuses a message's answers")
}

// A thread a restricted member made keeps the grant targets its turns ran
// under: a list with keep leaves out every other, in SQL; a whole view's run makes it theirs no more, for good; a
// grantee's run adds what it held; and a thread made with the workspace's
// whole view stays one.
func TestFoundryAgentThreadGrants(t *testing.T) {
	ctx := context.Background()
	keepAll := func(*model.FoundryAgentThread) bool { return true }
	f := newAgentFixture(t, "granted")
	stripe, general := access.ConnectorTarget("conn-stripe"), access.DocumentSetTarget("set-general")
	invoices := access.TableTarget("conn-crm", "invoices")
	require.NoError(t, f.send(1, 0))
	token := "send-2"
	granted := &model.FoundryAgentTurn{ID: f.turnID(2), WorkspaceID: f.workspaceID, ThreadID: f.threadID(2), Principal: agentPerson,
		Kind: model.FoundryAgentTurnMessage, Input: "message 2", ClientToken: &token, MaxUSDMicros: 500_000}
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, granted, &model.FoundryAgentThread{ID: granted.ThreadID, WorkspaceID: f.workspaceID,
		Principal: agentPerson, Title: "Invoices", Runtime: model.FoundryAgentRuntimeAPI,
		Granted: &model.FoundryAgentThreadGrants{Targets: []access.Target{stripe, invoices},
			Items: []access.ItemRef{{ConnectorID: "conn-slack", Item: "C2"}}}}, f.limits(), nil))
	token3 := "send-3"
	empty := &model.FoundryAgentTurn{ID: f.turnID(3), WorkspaceID: f.workspaceID, ThreadID: f.threadID(3), Principal: agentPerson,
		Kind: model.FoundryAgentTurnMessage, Input: "message 3", ClientToken: &token3, MaxUSDMicros: 500_000}
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, empty, &model.FoundryAgentThread{ID: empty.ThreadID, WorkspaceID: f.workspaceID,
		Principal: agentPerson, Title: "Nothing", Runtime: model.FoundryAgentRuntimeAPI, Granted: &model.FoundryAgentThreadGrants{}}, f.limits(), nil))

	whole, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(1))
	require.NoError(t, err)
	assert.Nil(t, whole.Granted, "a thread made with the whole view")
	got, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(2))
	require.NoError(t, err)
	require.NotNil(t, got.Granted)
	assert.Equal(t, []access.Target{stripe, invoices}, got.Granted.Targets)
	assert.Equal(t, []access.ItemRef{{ConnectorID: "conn-slack", Item: "C2"}}, got.Granted.Items, "the channels it ran under")
	none, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(3))
	require.NoError(t, err)
	require.NotNil(t, none.Granted, "holding nothing is still a grantee's")
	assert.Empty(t, none.Granted.Targets)
	assert.Empty(t, none.Granted.Items)

	all, _, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, nil, "", 10)
	require.NoError(t, err)
	assert.Len(t, all, 3)
	page, next, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, keepAll, "", 1)
	require.NoError(t, err)
	require.Len(t, page, 1)
	assert.Equal(t, f.threadID(3), page[0].ID, "newest first")
	require.NotEmpty(t, next)
	rest, next, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, keepAll, next, 1)
	require.NoError(t, err)
	require.Len(t, rest, 1)
	assert.Equal(t, f.threadID(2), rest[0].ID)
	assert.Empty(t, next, "the whole view's thread isn't a page of its own")

	// A grantee's run adds what it holds, once, and the channels shared with
	// it, though its targets added nothing.
	require.NoError(t, f.db.RecordFoundryAgentThreadGrants(ctx, f.workspaceID, f.threadID(2),
		&model.FoundryAgentThreadGrants{Targets: []access.Target{invoices, general}}))
	require.NoError(t, f.db.RecordFoundryAgentThreadGrants(ctx, f.workspaceID, f.threadID(2),
		&model.FoundryAgentThreadGrants{Targets: []access.Target{stripe}, Items: []access.ItemRef{{ConnectorID: "conn-slack", Item: "C1"},
			{ConnectorID: "conn-slack", Item: "C2"}}}))
	got, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(2))
	require.NoError(t, err)
	assert.Equal(t, []access.Target{stripe, invoices, general}, got.Granted.Targets)
	assert.Equal(t, []access.ItemRef{{ConnectorID: "conn-slack", Item: "C1"}, {ConnectorID: "conn-slack", Item: "C2"}}, got.Granted.Items)
	listed, _, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, keepAll, "", 10)
	require.NoError(t, err)
	at := slices.IndexFunc(listed, func(x *model.FoundryAgentThread) bool { return x.ID == f.threadID(2) })
	require.GreaterOrEqual(t, at, 0)
	assert.Len(t, listed[at].Granted.Items, 2, "a list reads them too")
	// A whole view's run takes it away, and a grantee's run never gives it back.
	require.NoError(t, f.db.RecordFoundryAgentThreadGrants(ctx, f.workspaceID, f.threadID(2), nil))
	require.NoError(t, f.db.RecordFoundryAgentThreadGrants(ctx, f.workspaceID, f.threadID(2),
		&model.FoundryAgentThreadGrants{Targets: []access.Target{stripe}}))
	got, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(2))
	require.NoError(t, err)
	assert.Nil(t, got.Granted)
	var items int
	require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_agent_thread_source_items WHERE thread_id=?`, f.threadID(2)).Scan(&items))
	assert.Zero(t, items, "a whole view's thread keeps no channels")
	require.NoError(t, f.db.RecordFoundryAgentThreadGrants(ctx, f.workspaceID, f.threadID(1),
		&model.FoundryAgentThreadGrants{Targets: []access.Target{stripe}}))
	whole, err = f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(1))
	require.NoError(t, err)
	assert.Nil(t, whole.Granted, "a whole view's thread stays one")
	only, _, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, keepAll, "", 10)
	require.NoError(t, err)
	require.Len(t, only, 1)
	assert.Equal(t, f.threadID(3), only[0].ID)

	assert.ErrorIs(t, f.db.RecordFoundryAgentThreadGrants(ctx, id26("AWS-OTHER"), f.threadID(3), nil), store.ErrNotFound,
		"another workspace's thread")
}

// A list with keep fills its page past the threads keep leaves out, and,
// past foundryAgentThreadScans reads that keep nothing, ends the page early
// with a token that goes on from the rows read.
func TestFoundryAgentThreadsKeepFillsAPage(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "keep")
	for n := 1; n <= 23; n++ {
		token := fmt.Sprintf("keep-%d", n)
		turn := &model.FoundryAgentTurn{ID: f.turnID(n), WorkspaceID: f.workspaceID, ThreadID: f.threadID(n), Principal: agentPerson,
			Kind: model.FoundryAgentTurnMessage, Input: "hi", ClientToken: &token, MaxUSDMicros: 500_000}
		require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, turn, &model.FoundryAgentThread{ID: turn.ThreadID, WorkspaceID: f.workspaceID,
			Principal: agentPerson, Title: "hi", Runtime: model.FoundryAgentRuntimeAPI, Granted: &model.FoundryAgentThreadGrants{}}, f.limits(), nil))
		time.Sleep(2 * time.Millisecond)
	}
	// Keep threads 1, 2 and 3: the twenty newest are read and left out first.
	old := func(t *model.FoundryAgentThread) bool {
		return t.ID == f.threadID(1) || t.ID == f.threadID(2) || t.ID == f.threadID(3)
	}
	page, next, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, old, "", 2)
	require.NoError(t, err)
	require.Len(t, page, 2)
	assert.Equal(t, []string{f.threadID(3), f.threadID(2)}, []string{page[0].ID, page[1].ID})
	require.NotEmpty(t, next)
	rest, next, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, old, next, 2)
	require.NoError(t, err)
	require.Len(t, rest, 1)
	assert.Equal(t, f.threadID(1), rest[0].ID)
	assert.Empty(t, next)

	// Keeping none, a page of 1 reads two rows at a time: ten reads (the
	// pinned threads, none, then 18 rows) end it with nothing and a token,
	// which reads the last 5 and ends.
	nothing := func(*model.FoundryAgentThread) bool { return false }
	none, next, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, nothing, "", 1)
	require.NoError(t, err)
	assert.Empty(t, none)
	require.NotEmpty(t, next, "past ten reads")
	none, next, err = f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, nothing, next, 1)
	require.NoError(t, err)
	assert.Empty(t, none)
	assert.Empty(t, next, "every row read")
}

// status reads turn n's status.
func (f agentFixture) status(t *testing.T, n int) model.FoundryAgentTurnStatus {
	t.Helper()
	turn, err := f.db.GetFoundryAgentTurn(context.Background(), f.workspaceID, f.turnID(n))
	require.NoError(t, err)
	return turn.Status
}

// A site message to a busy thread waits held, at most 5 of them; each can be
// edited and cancelled while held, the oldest is queued once the thread is
// free, the thread reads live while a turn is queued or running, and every
// end is its last activity.
func TestFoundryAgentHeldTurns(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "held")
	require.NoError(t, f.send(1, 0))
	thread := func() *model.FoundryAgentThread {
		t.Helper()
		th, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, f.threadID(1))
		require.NoError(t, err)
		return th
	}
	assert.True(t, thread().Live, "a queued turn is live")
	first := f.claimed(t)
	for n := 2; n <= 6; n++ {
		require.NoError(t, f.send(n, 1))
		assert.Equal(t, model.FoundryAgentTurnHeld, f.status(t, n))
	}
	assert.Equal(t, model.FoundryAgentQueueFull, refusal(t, f.send(7, 1)))
	// A Slack message and answers wait for the thread themselves.
	slack := &model.FoundryAgentTurn{ID: f.turnID(8), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1), Principal: agentPerson,
		Kind: model.FoundryAgentTurnMessage, Surface: model.FoundryAgentSurfaceSlack, Input: "from Slack", MaxUSDMicros: 500_000}
	assert.Equal(t, model.FoundryAgentThreadBusy, refusal(t, f.db.CreateFoundryAgentTurn(ctx, slack, nil, f.limits(), nil)))

	// Edits: a held turn only, and only its principal's.
	edited, err := f.db.EditFoundryAgentTurn(ctx, f.workspaceID, agentPerson, f.turnID(2), "message 2, edited")
	require.NoError(t, err)
	assert.Equal(t, "message 2, edited", edited.Input)
	assert.Equal(t, model.FoundryAgentTurnHeld, edited.Status)
	_, err = f.db.EditFoundryAgentTurn(ctx, f.workspaceID, agentPerson, first.ID, "too late")
	assert.Equal(t, model.FoundryAgentTurnNotHeld, refusal(t, err))
	_, err = f.db.EditFoundryAgentTurn(ctx, f.workspaceID, model.AgentPerson{UserID: "user-eve"}, f.turnID(2), "mine")
	assert.ErrorIs(t, err, store.ErrNotFound)
	_, err = f.db.EditFoundryAgentTurn(ctx, f.workspaceID, agentPerson, f.turnID(2), "  ")
	assert.Error(t, err)

	// Cancelling a held turn leaves the live one running.
	cancelled, err := f.db.CancelFoundryAgentTurn(ctx, f.workspaceID, agentPerson, f.turnID(3))
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentTurnCancelled, cancelled.Status)
	assert.NotNil(t, cancelled.FinishedAt)
	assert.Zero(t, cancelled.Spend.USDMicros)
	require.NoError(t, f.db.RenewFoundryAgentTurnLease(ctx, first.ID, "w1", time.Minute), "the live turn runs on")
	_, err = f.db.EditFoundryAgentTurn(ctx, f.workspaceID, agentPerson, f.turnID(3), "back")
	assert.Equal(t, model.FoundryAgentTurnNotHeld, refusal(t, err))
	require.NoError(t, f.send(7, 1), "a cancelled one makes room")

	// The live turn ends: the oldest held turn is queued, the others wait.
	before := thread().UpdatedAt
	f.settle(t, first)
	after := thread()
	assert.True(t, after.UpdatedAt.After(before), "an end is the thread's last activity")
	assert.True(t, after.Live, "the held turn queued is live")
	for n, want := range map[int]model.FoundryAgentTurnStatus{2: model.FoundryAgentTurnQueued, 3: model.FoundryAgentTurnCancelled,
		4: model.FoundryAgentTurnHeld, 5: model.FoundryAgentTurnHeld, 6: model.FoundryAgentTurnHeld, 7: model.FoundryAgentTurnHeld} {
		assert.Equal(t, want, f.status(t, n), "turn %d", n)
	}
	listed, _, err := f.db.ListFoundryAgentThreads(ctx, f.workspaceID, agentPerson, nil, "", 10)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.True(t, listed[0].Live)
	assert.Equal(t, after.UpdatedAt, listed[0].UpdatedAt)

	// Cancelling the live turn queues the next held one.
	_, err = f.db.CancelFoundryAgentTurn(ctx, f.workspaceID, agentPerson, f.turnID(2))
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentTurnQueued, f.status(t, 4))
	// A turn the month can't fit fails at its claim and queues the next,
	// which the same claim finds and fails in turn, until none waits.
	claim := f.claim()
	claim.Limits.CapMicros = 1
	failed, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
	require.NoError(t, err)
	assert.Nil(t, failed)
	for n := 4; n <= 7; n++ {
		assert.Equal(t, model.FoundryAgentTurnFailed, f.status(t, n), "turn %d", n)
	}
	assert.False(t, thread().Live)

	// Deleting a thread cancels its held turns with it.
	require.NoError(t, f.send(9, 1))
	require.NoError(t, f.send(10, 1))
	assert.Equal(t, model.FoundryAgentTurnHeld, f.status(t, 10))
	require.NoError(t, f.db.DeleteFoundryAgentThread(ctx, f.workspaceID, agentPerson, f.threadID(1)))
	assert.Equal(t, model.FoundryAgentTurnCancelled, f.status(t, 9))
	assert.Equal(t, model.FoundryAgentTurnCancelled, f.status(t, 10))
}

// A click that ends with no continuation frees its thread: the held
// message is queued.
func TestFoundryAgentHeldTurnFollowsAClick(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "heldclick")
	require.NoError(t, f.send(1, 0))
	turn := f.claimed(t)
	a, err := f.prepare(turn, 1, time.Now().Add(5*time.Minute))
	require.NoError(t, err)
	f.settle(t, turn)
	_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, a.PayloadHash)
	require.NoError(t, err)
	require.NoError(t, f.send(2, 1))
	assert.Equal(t, model.FoundryAgentTurnHeld, f.status(t, 2))
	require.NoError(t, f.db.FinishFoundryAgentAction(ctx, a.ID, model.FoundryAgentActionEnd{Status: model.FoundryAgentActionFailed, Error: "no"}, nil, nil))
	assert.Equal(t, model.FoundryAgentTurnQueued, f.status(t, 2))
}

// A click whose run stopped without finishing (a restart) leaves its
// held message waiting until the sweep, once the click has run too long,
// ends it unknown and queues the message; a click still running keeps it.
func TestFoundryAgentSweepWakesHeldBehindAStoppedClick(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "heldsweep")
	require.NoError(t, f.send(1, 0))
	turn := f.claimed(t)
	a, err := f.prepare(turn, 1, time.Now().Add(5*time.Minute))
	require.NoError(t, err)
	f.settle(t, turn)
	_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, a.PayloadHash)
	require.NoError(t, err)
	require.NoError(t, f.send(2, 1))
	require.Equal(t, model.FoundryAgentTurnHeld, f.status(t, 2))
	sweep := func() int64 {
		t.Helper()
		n, err := f.db.WakeHeldFoundryAgentThreads(ctx, time.Now().Add(-model.FoundryAgentExecutingFor))
		require.NoError(t, err)
		return n
	}
	assert.Zero(t, sweep(), "a message held just now waits")
	_, err = testDB.Exec(`UPDATE foundry_agent_turns SET created_at = NOW(6) - INTERVAL 3 MINUTE WHERE id=?`, f.turnID(2))
	require.NoError(t, err)
	assert.Zero(t, sweep(), "the click may still be running")
	assert.Equal(t, model.FoundryAgentTurnHeld, f.status(t, 2))
	_, err = testDB.Exec(`UPDATE foundry_agent_actions SET decided_at = NOW(6) - INTERVAL 3 MINUTE WHERE id=?`, a.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 1, sweep())
	assert.Equal(t, model.FoundryAgentTurnQueued, f.status(t, 2))
	ended, err := f.db.GetFoundryAgentAction(ctx, f.workspaceID, a.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentActionUnknown, ended.Status)
	assert.Zero(t, sweep(), "a thread with a live turn is left alone")
}

// A message queued behind the asking turn and removed before it started
// never went on from the questions: they stay open.
func TestFoundryAgentRemovedHeldTurnLeavesQuestionsOpen(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "heldask")
	require.NoError(t, f.send(1, 0))
	asking := f.claimed(t)
	require.NoError(t, f.db.AskFoundryAgentQuestions(ctx, asking.ID, "w1", agentQuestions, json.RawMessage(`{"type":"questions"}`)))
	require.NoError(t, f.send(2, 1))
	require.Equal(t, model.FoundryAgentTurnHeld, f.status(t, 2))
	_, err := f.db.CancelFoundryAgentTurn(ctx, f.workspaceID, agentPerson, f.turnID(2))
	require.NoError(t, err)
	f.settle(t, asking)
	answers := []agentquestion.Answer{{QuestionID: "q1", Options: []string{"Sales graph"}}}
	require.NoError(t, f.answer(3, 1, asking.ID, answers))
}

// A held message counts toward the hour from when it was sent, not again
// from when it was queued.
func TestFoundryAgentHeldTurnCountsFromItsSend(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "heldhour")
	require.NoError(t, f.send(1, 0))
	first := f.claimed(t)
	require.NoError(t, f.send(2, 1))
	_, err := testDB.Exec(`UPDATE foundry_agent_turns SET created_at = NOW(6) - INTERVAL 2 HOUR, sent_at = NOW(6) - INTERVAL 2 HOUR
WHERE workspace_id=?`, f.workspaceID)
	require.NoError(t, err)
	f.settle(t, first)
	require.Equal(t, model.FoundryAgentTurnQueued, f.status(t, 2))
	limits := f.limits()
	limits.PerHour = 1
	token := "send-3"
	t3 := &model.FoundryAgentTurn{ID: f.turnID(3), WorkspaceID: f.workspaceID, ThreadID: f.threadID(3), Principal: agentPerson,
		Kind: model.FoundryAgentTurnMessage, Input: "three", ClientToken: &token, MaxUSDMicros: 500_000}
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, t3, &model.FoundryAgentThread{ID: f.threadID(3), WorkspaceID: f.workspaceID,
		Principal: agentPerson, Title: "three", Runtime: model.FoundryAgentRuntimeAPI}, limits, nil))
}

// A chat is titled by its first turn only, while its title is the one it
// started with.
func TestFoundryAgentThreadTitle(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "title")
	require.NoError(t, f.send(1, 0))
	f.settle(t, f.claimed(t))
	require.NoError(t, f.send(2, 1))

	th, err := f.db.FoundryAgentThreadToTitle(ctx, f.workspaceID, f.turnID(1))
	require.NoError(t, err)
	assert.Equal(t, f.threadID(1), th.ID)
	_, err = f.db.FoundryAgentThreadToTitle(ctx, f.workspaceID, f.turnID(2))
	assert.ErrorIs(t, err, store.ErrNotFound, "not its first turn")
	_, err = f.db.FoundryAgentThreadToTitle(ctx, id26("AWS-other"), f.turnID(1))
	assert.ErrorIs(t, err, store.ErrNotFound, "another workspace's")

	before := th.UpdatedAt
	wrote, err := f.db.TitleFoundryAgentThread(ctx, f.workspaceID, th.ID, "Not its title", "Loads this week")
	require.NoError(t, err)
	assert.False(t, wrote, "a title changed meanwhile stays")
	wrote, err = f.db.TitleFoundryAgentThread(ctx, f.workspaceID, th.ID, "Load it", "Loads this week")
	require.NoError(t, err)
	assert.True(t, wrote)
	got, err := f.db.GetFoundryAgentThread(ctx, f.workspaceID, th.ID)
	require.NoError(t, err)
	assert.Equal(t, "Loads this week", got.Title)
	assert.Equal(t, before, got.UpdatedAt, "a title isn't activity")
	_, err = f.db.TitleFoundryAgentThread(ctx, f.workspaceID, th.ID, "Loads this week", " ")
	assert.Error(t, err)

	require.NoError(t, f.db.DeleteFoundryAgentThread(ctx, f.workspaceID, agentPerson, th.ID))
	_, err = f.db.FoundryAgentThreadToTitle(ctx, f.workspaceID, f.turnID(1))
	assert.ErrorIs(t, err, store.ErrNotFound, "a deleted thread is titled no more")
}

// A turn keeps the model and effort its person picked, a turn with none keeps
// none, and an action's continuation goes on in its turn's pick, whatever
// the continuation was built with; the claim reads the pick too.
func TestFoundryAgentTurnPick(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "pick")
	token := "pick-1"
	picked := &model.FoundryAgentTurn{ID: f.turnID(1), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1), Principal: agentPerson,
		Kind: model.FoundryAgentTurnMessage, Input: "think hard", Model: "claude-opus-5-5", Effort: model.FoundryAgentEffortHigh, ClientToken: &token,
		MaxUSDMicros: 500_000}
	require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, picked, &model.FoundryAgentThread{ID: f.threadID(1), WorkspaceID: f.workspaceID,
		Principal: agentPerson, Title: "Pick", Runtime: model.FoundryAgentRuntimeAPI}, f.limits(), nil))
	read, err := f.db.GetFoundryAgentTurnByClientToken(ctx, f.workspaceID, agentPerson, token)
	require.NoError(t, err)
	assert.Equal(t, "claude-opus-5-5", read.Model)
	assert.Equal(t, model.FoundryAgentEffortHigh, read.Effort)

	turn := f.claimed(t)
	assert.Equal(t, "claude-opus-5-5", turn.Model, "the worker reads the pick")
	assert.Equal(t, model.FoundryAgentEffortHigh, turn.Effort)
	a, err := f.prepare(turn, 1, time.Now().Add(5*time.Minute))
	require.NoError(t, err)
	f.settle(t, turn)
	_, err = f.db.ClaimFoundryAgentAction(ctx, f.workspaceID, agentUser, a.ID, a.PayloadHash)
	require.NoError(t, err)
	next := &model.FoundryAgentTurn{ID: f.turnID(2), WorkspaceID: f.workspaceID, ThreadID: turn.ThreadID, Principal: agentPerson,
		Kind: model.FoundryAgentTurnActionResult, Input: a.ID, MaxUSDMicros: 500_000}
	require.NoError(t, f.db.FinishFoundryAgentAction(ctx, a.ID, model.FoundryAgentActionEnd{Status: model.FoundryAgentActionSucceeded,
		Result: json.RawMessage(`{}`)}, next, json.RawMessage(`{"type":"action_result"}`)))
	assert.Equal(t, "claude-opus-5-5", next.Model, "the continuation as queued")
	assert.Equal(t, model.FoundryAgentEffortHigh, next.Effort)
	queued, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, next.ID)
	require.NoError(t, err)
	assert.Equal(t, "claude-opus-5-5", queued.Model, "the continuation as stored")
	assert.Equal(t, model.FoundryAgentEffortHigh, queued.Effort)
	f.settle(t, f.claimed(t))

	// A message with no pick keeps none.
	require.NoError(t, f.send(3, 1))
	plain, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, f.turnID(3))
	require.NoError(t, err)
	assert.Empty(t, plain.Model)
	assert.Equal(t, model.FoundryAgentEffortDefault, plain.Effort)
}
