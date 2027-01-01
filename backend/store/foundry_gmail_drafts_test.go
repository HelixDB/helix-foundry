package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// draftFixture is Ada's chat 1, whose turn 1 is running, with a Gmail sign-in.
type draftFixture struct {
	agentFixture
	account *model.GmailAccount
	turn    *model.FoundryAgentTurn
}

func newDraftFixture(t *testing.T, tag string) draftFixture {
	t.Helper()
	f := draftFixture{agentFixture: newAgentFixture(t, tag)}
	f.account = f.connected(t, 1, "ada")
	require.NoError(t, f.send(1, 0))
	f.turn = f.claimed(t)
	return f
}

func (f draftFixture) draftID(n int) string { return id26(fmt.Sprintf("GD-%s-%03d-", f.tag, n)) }

// says is an email in the clear: the store never opens what it keeps.
func says(text string) model.GmailSealed {
	return model.GmailSealed{Sealed: []byte(text), KeyID: "k1"}
}

func (f draftFixture) write(n int, turn *model.FoundryAgentTurn, text string) model.GmailDraftWrite {
	return model.GmailDraftWrite{ID: f.draftID(n), TurnID: turn.ID, AccountID: f.account.ID, Email: func(*model.GmailDraft) (model.GmailSealed, error) { return says(text), nil }}
}

func (f draftFixture) drafted(t *testing.T, n int, text string) *model.GmailDraft {
	t.Helper()
	d, err := f.db.CreateFoundryGmailDraft(context.Background(), "w1", f.write(n, f.turn, text))
	require.NoError(t, err)
	return d
}

func (f draftFixture) draft(t *testing.T, n int) *model.GmailDraft {
	t.Helper()
	d, err := f.db.GetFoundryGmailDraft(context.Background(), f.workspaceID, agentUser, f.draftID(n))
	require.NoError(t, err)
	return d
}

// pressed starts a Send of draft n as it stands, or as text when it isn't "".
func (f draftFixture) pressed(n int, text string) (held, sending *model.GmailDraft, err error) {
	return f.db.StartFoundryGmailSend(context.Background(), f.workspaceID, agentUser, f.draftID(n), func(held *model.GmailDraft) (model.GmailSealed, bool, error) {
		if text == "" {
			return held.Email, false, nil
		}
		return says(text), true, nil
	})
}

// next settles the chat's running turn and claims a message sent after it.
func (f *draftFixture) next(t *testing.T, n int) {
	t.Helper()
	f.settle(t, f.turn)
	require.NoError(t, f.send(n, 1))
	f.turn = f.claimed(t)
	require.Equal(t, f.turnID(n), f.turn.ID)
}

func TestFoundryGmailDraftIsWrittenByItsTurn(t *testing.T) {
	ctx := context.Background()
	f := newDraftFixture(t, "gdwrite")
	d := f.drafted(t, 1, "first")
	assert.Equal(t, &model.GmailDraft{ID: f.draftID(1), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1), TurnID: f.turnID(1), UserID: agentUser, AccountID: f.account.ID,
		Status: model.GmailDraftOpen, Revision: 1, Email: says("first"), UpdatedAt: d.UpdatedAt}, d)
	assert.Equal(t, d, f.draft(t, 1))
	for who, person := range map[string][2]string{"another person": {f.workspaceID, "user-eve"}, "another workspace": {id26("AWS-other"), agentUser}} {
		_, err := f.db.GetFoundryGmailDraft(ctx, person[0], person[1], d.ID)
		assert.ErrorIs(t, err, store.ErrNotFound, who)
	}

	_, err := f.db.CreateFoundryGmailDraft(ctx, "w1", f.write(1, f.turn, "again"))
	assert.ErrorIs(t, err, store.ErrGmailDraftWritten, "a resumed attempt finds the row it wrote")
	_, err = f.db.RedraftFoundryGmailDraft(ctx, "w1", f.write(1, f.turn, "again"))
	assert.ErrorIs(t, err, store.ErrGmailDraftWritten, "once a turn")
	_, err = f.db.CreateFoundryGmailDraft(ctx, "w2", f.write(2, f.turn, "x"))
	assert.ErrorIs(t, err, store.ErrNotFound, "not the lease's")
	other := f.write(2, f.turn, "x")
	other.AccountID = f.gmailID(9)
	_, err = f.db.CreateFoundryGmailDraft(ctx, "w1", other)
	assert.ErrorIs(t, err, store.ErrNotFound, "not their sign-in")
	bad := f.write(2, f.turn, "x")
	bad.Email = func(*model.GmailDraft) (model.GmailSealed, error) { return model.GmailSealed{}, nil }
	_, err = f.db.CreateFoundryGmailDraft(ctx, "w1", bad)
	assert.Error(t, err, "nothing sealed")
	bad.Email = func(*model.GmailDraft) (model.GmailSealed, error) { return model.GmailSealed{}, errors.New("no key") }
	_, err = f.db.CreateFoundryGmailDraft(ctx, "w1", bad)
	assert.ErrorContains(t, err, "no key")

	f.drafted(t, 2, "second")
	f.drafted(t, 3, "third")
	_, err = f.db.CreateFoundryGmailDraft(ctx, "w1", f.write(4, f.turn, "fourth"))
	assert.ErrorIs(t, err, store.ErrGmailDraftsOpen)
	_, err = f.db.CloseFoundryGmailDraft(ctx, f.workspaceID, agentUser, f.draftID(3), func(held *model.GmailDraft) (model.GmailSealed, error) { return held.Email, nil })
	require.NoError(t, err)
	f.drafted(t, 4, "fourth")
	drafts, err := f.db.ListFoundryGmailDrafts(ctx, f.threadID(1))
	require.NoError(t, err)
	assert.Len(t, drafts, 4)

	require.NoError(t, f.db.EndFoundryGmailAccount(ctx, f.account))
	f.next(t, 2)
	_, err = f.db.RedraftFoundryGmailDraft(ctx, "w1", f.write(1, f.turn, "x"))
	assert.ErrorIs(t, err, store.ErrNotFound, "a sign-in Google ended drafts nothing")
}

// A turn that isn't the person's own on the site drafts nothing, whatever
// asks for it.
func TestFoundryGmailDraftOnlyInAPersonsOwnTurn(t *testing.T) {
	for name, change := range map[string]string{
		"an agent's step": `kind='automation', automation_run_id='run', automation_node_id='node'`,
		"Slack's":         `surface='slack'`,
		"a key's":         `principal_kind='service_credential'`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newDraftFixture(t, "gdown"+strings.Map(func(r rune) rune {
				if r >= 'a' && r <= 'z' {
					return r
				}
				return -1
			}, strings.ToLower(name))[:4])
			dbExec(t, `UPDATE foundry_agent_turns SET `+change+` WHERE id=?`, f.turn.ID)
			_, err := f.db.CreateFoundryGmailDraft(context.Background(), "w1", f.write(1, f.turn, "x"))
			assert.ErrorIs(t, err, store.ErrNotFound)
		})
	}
}

// A redraft reads the draft as it stands, so of two one after the other the
// second still sees what the first kept of the person's own text.
func TestFoundryGmailDraftRedrafts(t *testing.T) {
	ctx := context.Background()
	f := newDraftFixture(t, "gdredraft")
	f.drafted(t, 1, "theirs")
	redraft := func(n int, text string) *model.GmailDraft {
		w := f.write(1, f.turn, "")
		w.Email = func(held *model.GmailDraft) (model.GmailSealed, error) {
			before := held.Email.Sealed
			if _, kept, ok := bytes.Cut(before, []byte("|before:")); ok {
				before = kept
			}
			return says(text + "|before:" + string(before)), nil
		}
		d, err := f.db.RedraftFoundryGmailDraft(ctx, "w1", w)
		require.NoError(t, err)
		assert.Equal(t, n, d.Revision)
		assert.Equal(t, f.turn.ID, d.TurnID)
		return d
	}
	f.next(t, 2)
	assert.Equal(t, says("one|before:theirs"), redraft(2, "one").Email)
	f.next(t, 3)
	assert.Equal(t, says("two|before:theirs"), redraft(3, "two").Email)

	f.next(t, 4)
	_, err := f.db.RedraftFoundryGmailDraft(ctx, "w1", f.write(9, f.turn, "x"))
	assert.ErrorIs(t, err, store.ErrGmailDraftClosed, "no such draft")
	f.settle(t, f.turn)
	require.NoError(t, f.send(5, 0))
	f.turn = f.claimed(t)
	_, err = f.db.RedraftFoundryGmailDraft(ctx, "w1", f.write(1, f.turn, "x"))
	assert.ErrorIs(t, err, store.ErrGmailDraftClosed, "another chat's")
}

// Of any number of presses one holds the draft; Founder, a message and Done
// then change nothing, until that Send's own end, written once.
func TestFoundryGmailSendIsOnce(t *testing.T) {
	ctx := context.Background()
	f := newDraftFixture(t, "gdsend")
	f.drafted(t, 1, "hello")
	for who, person := range map[string][2]string{"another person": {f.workspaceID, "user-eve"}, "another workspace": {id26("AWS-other"), agentUser}} {
		_, _, err := f.db.StartFoundryGmailSend(ctx, person[0], person[1], f.draftID(1), func(held *model.GmailDraft) (model.GmailSealed, bool, error) { return held.Email, false, nil })
		assert.ErrorIs(t, err, store.ErrNotFound, who)
	}
	refused := errors.New("an older revision")
	_, _, err := f.db.StartFoundryGmailSend(ctx, f.workspaceID, agentUser, f.draftID(1), func(*model.GmailDraft) (model.GmailSealed, bool, error) { return model.GmailSealed{}, false, refused })
	assert.ErrorIs(t, err, refused)
	assert.Equal(t, model.GmailDraftOpen, f.draft(t, 1).Status, "a refused Send changes nothing")

	var wg sync.WaitGroup
	won := make(chan *model.GmailDraft, 8)
	for range 8 {
		wg.Go(func() {
			if _, sending, err := f.pressed(1, ""); err == nil {
				won <- sending
			} else {
				assert.ErrorIs(t, err, store.ErrConflict)
			}
		})
	}
	wg.Wait()
	close(won)
	require.Len(t, won, 1)
	sending := <-won
	require.NotNil(t, sending.SendingAt)
	assert.Equal(t, 1, sending.Revision, "the same email is the same revision")

	unchanged := func(step string) {
		f.next(t, map[string]int{"sending": 2, "sent": 3}[step])
		_, err := f.db.RedraftFoundryGmailDraft(ctx, "w1", f.write(1, f.turn, "x"))
		assert.ErrorIs(t, err, store.ErrGmailDraftClosed, step)
		_, _, err = f.pressed(1, "")
		assert.ErrorIs(t, err, store.ErrConflict, step)
		_, err = f.db.CloseFoundryGmailDraft(ctx, f.workspaceID, agentUser, f.draftID(1), func(held *model.GmailDraft) (model.GmailSealed, error) { return held.Email, nil })
		assert.ErrorIs(t, err, store.ErrConflict, step)
	}
	unchanged("sending")

	another := sending.SendingAt.Add(-time.Second)
	assert.ErrorIs(t, f.db.KeepFoundryGmailDraftID(ctx, f.draftID(1), another, "g1"), store.ErrNotFound, "another Send's")
	assert.Error(t, f.db.KeepFoundryGmailDraftID(ctx, f.draftID(1), *sending.SendingAt, "a b"), "no id")
	require.NoError(t, f.db.KeepFoundryGmailDraftID(ctx, f.draftID(1), *sending.SendingAt, "g1"))
	assert.ErrorIs(t, f.db.KeepFoundryGmailDraftID(ctx, f.draftID(1), *sending.SendingAt, "g2"), store.ErrNotFound, "one draft a revision")
	assert.ErrorIs(t, f.db.EndFoundryGmailSend(ctx, f.draftID(1), another, model.GmailSendDone{Email: says("to ada")}), store.ErrNotFound)
	require.NoError(t, f.db.EndFoundryGmailSend(ctx, f.draftID(1), *sending.SendingAt, model.GmailSendDone{Email: says("to ada")}))
	assert.ErrorIs(t, f.db.EndFoundryGmailSend(ctx, f.draftID(1), *sending.SendingAt, model.GmailSendNothing{Email: says("x"), Refusal: model.GmailRefusalAway}), store.ErrNotFound)
	sent := f.draft(t, 1)
	assert.Equal(t, model.GmailDraftSent, sent.Status)
	assert.Equal(t, says("to ada"), sent.Email, "what the row keeps is what the end brought")
	assert.Nil(t, sent.SendingAt)
	unchanged("sent")
	assert.Equal(t, sent, f.draft(t, 1))
}

// Founder's redraft and the person's Send of the same revision: one goes
// first, and the other finds the draft as that one left it.
func TestFoundryGmailSendAgainstARedraft(t *testing.T) {
	ctx := context.Background()
	f := newDraftFixture(t, "gdrace")
	f.drafted(t, 1, "one")
	for n := 2; n < 12; n++ {
		f.next(t, n)
		revision := f.draft(t, 1).Revision
		stale := errors.New("changed since")
		var redraft, send error
		var sending *model.GmailDraft
		var wg sync.WaitGroup
		wg.Go(func() { _, redraft = f.db.RedraftFoundryGmailDraft(ctx, "w1", f.write(1, f.turn, "founder's")) })
		wg.Go(func() {
			_, sending, send = f.db.StartFoundryGmailSend(ctx, f.workspaceID, agentUser, f.draftID(1), func(held *model.GmailDraft) (model.GmailSealed, bool, error) {
				if held.Revision != revision {
					return model.GmailSealed{}, false, stale
				}
				return held.Email, false, nil
			})
		})
		wg.Wait()
		if send == nil {
			assert.ErrorIs(t, redraft, store.ErrGmailDraftClosed)
			require.NoError(t, f.db.EndFoundryGmailSend(ctx, f.draftID(1), *sending.SendingAt, model.GmailSendNothing{Email: sending.Email, Refusal: model.GmailRefusalAway}))
			continue
		}
		require.NoError(t, redraft)
		require.ErrorIs(t, send, stale)
	}
}

// Google's question is kept with the draft, answered by one press, and gone
// with every move out of asking.
func TestFoundryGmailDraftAsks(t *testing.T) {
	ctx := context.Background()
	f := newDraftFixture(t, "gdasks")
	f.drafted(t, 1, "hello")
	asks := func() *model.GmailDraft {
		_, sending, err := f.pressed(1, "")
		require.NoError(t, err)
		if sending.GoogleID == "" {
			require.NoError(t, f.db.KeepFoundryGmailDraftID(ctx, f.draftID(1), *sending.SendingAt, "g1"))
		}
		assert.Error(t, f.db.EndFoundryGmailSend(ctx, f.draftID(1), *sending.SendingAt, model.GmailSendAsks{Email: sending.Email}), "no question")
		require.NoError(t, f.db.EndFoundryGmailSend(ctx, f.draftID(1), *sending.SendingAt, model.GmailSendAsks{Email: sending.Email, Question: says("may I?")}))
		d := f.draft(t, 1)
		require.Equal(t, model.GmailDraftAsking, d.Status)
		require.NotNil(t, d.Question)
		assert.Equal(t, says("may I?"), d.Question.GmailSealed)
		assert.WithinDuration(t, time.Now().Add(model.GmailQuestionKept), d.Question.Until, time.Minute)
		return d
	}
	asks()
	held, sending, err := f.pressed(1, "")
	require.NoError(t, err)
	require.NotNil(t, held.Question, "the answer's own Send still has it")
	assert.Nil(t, sending.Question)
	assert.Equal(t, "g1", sending.GoogleID)
	_, _, err = f.pressed(1, "")
	assert.ErrorIs(t, err, store.ErrConflict, "answered once")
	require.NoError(t, f.db.EndFoundryGmailSend(ctx, f.draftID(1), *sending.SendingAt, model.GmailSendNothing{Email: sending.Email, Refusal: model.GmailRefusalDenied}))
	open := f.draft(t, 1)
	assert.Equal(t, []any{model.GmailDraftOpen, model.GmailRefusalDenied, "g1"}, []any{open.Status, open.Refusal, open.GoogleID}, "the same email goes by the same draft")

	asks()
	_, sending, err = f.pressed(1, "changed")
	require.NoError(t, err)
	assert.Equal(t, 2, sending.Revision)
	assert.Empty(t, sending.GoogleID, "another email, another draft")
	assert.Empty(t, sending.Refusal)
	require.NoError(t, f.db.KeepFoundryGmailDraftID(ctx, f.draftID(1), *sending.SendingAt, "g2"))
	require.NoError(t, f.db.EndFoundryGmailSend(ctx, f.draftID(1), *sending.SendingAt, model.GmailSendNothing{Email: sending.Email, Refusal: model.GmailRefusalDiffers, Forget: true}))
	assert.Empty(t, f.draft(t, 1).GoogleID)

	asks()
	f.next(t, 2)
	d, err := f.db.RedraftFoundryGmailDraft(ctx, "w1", f.write(1, f.turn, "founder's"))
	require.NoError(t, err, "redrafted while it asks, it opens again")
	assert.Equal(t, model.GmailDraftOpen, d.Status)
	assert.Nil(t, d.Question)
	assert.Empty(t, d.GoogleID)
	asks()
	f.settle(t, f.turn)
	bring := func(n int, text string, changed bool) *model.GmailDraft {
		held := f.draft(t, 1)
		require.NoError(t, f.db.CreateFoundryAgentTurn(ctx, &model.FoundryAgentTurn{ID: f.turnID(n), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1), Principal: agentPerson,
			Kind: model.FoundryAgentTurnMessage, Input: "shorter", MaxUSDMicros: 500_000, GmailDrafts: []model.GmailDraftEdit{{ID: held.ID, Revision: held.Revision,
				Email: func(*model.GmailDraft) (model.GmailSealed, bool, error) { return says(text), changed, nil }}}}, nil, f.limits(), nil))
		f.turn = f.claimed(t)
		f.settle(t, f.turn)
		return f.draft(t, 1)
	}
	d = bring(3, "founder's, about this", false)
	assert.Equal(t, []any{model.GmailDraftAsking, says("founder's, about this"), 3, "g1"}, []any{d.Status, d.Email, d.Revision, d.GoogleID})
	require.NotNil(t, d.Question, "a message that changes nothing of it leaves the question")
	d = bring(4, "theirs", true)
	assert.Equal(t, []any{model.GmailDraftOpen, says("theirs"), 4, ""}, []any{d.Status, d.Email, d.Revision, d.GoogleID})
	assert.Nil(t, d.Question)
	require.NoError(t, f.send(5, 1))
	f.turn = f.claimed(t)
	asks()
	d, err = f.db.CloseFoundryGmailDraft(ctx, f.workspaceID, agentUser, f.draftID(1), func(held *model.GmailDraft) (model.GmailSealed, error) {
		assert.Equal(t, "g1", held.GoogleID)
		return says("done"), nil
	})
	require.NoError(t, err)
	assert.Equal(t, []any{model.GmailDraftDone, says("done")}, []any{d.Status, d.Email})
	assert.Nil(t, d.Question)

	f.drafted(t, 2, "x")
	_, sending, err = f.pressed(2, "")
	require.NoError(t, err)
	assert.Error(t, f.db.EndFoundryGmailSend(ctx, f.draftID(2), *sending.SendingAt, model.GmailSendNothing{Email: sending.Email, Refusal: "because"}))
	assert.Error(t, f.db.EndFoundryGmailSend(ctx, f.draftID(2), *sending.SendingAt, model.GmailSendDone{}))
}

// An end its person must read before another Send is another revision; no
// other end is, and neither they nor a Send that changed nothing keep the
// draft any longer.
func TestFoundryGmailSendEndsMoveTheDraft(t *testing.T) {
	ctx := context.Background()
	f := newDraftFixture(t, "gdends")
	f.drafted(t, 1, "hello")
	const old = `updated_at BETWEEN NOW(6) - INTERVAL 11 DAY AND NOW(6) - INTERVAL 9 DAY`
	aged := func() {
		dbExec(t, `UPDATE foundry_gmail_drafts SET updated_at=NOW(6) - INTERVAL 10 DAY WHERE id=?`, f.draftID(1))
	}
	still := func() bool {
		return dbTrue(t, `SELECT COUNT(*)=1 FROM foundry_gmail_drafts WHERE id=? AND `+old, f.draftID(1))
	}
	revision := 1
	for _, refusal := range model.GmailRefusals {
		aged()
		_, sending, err := f.pressed(1, "")
		require.NoError(t, err)
		require.NoError(t, f.db.KeepFoundryGmailDraftID(ctx, f.draftID(1), *sending.SendingAt, "g1"))
		assert.True(t, still(), "a Send that starts changes nothing of it")
		require.NoError(t, f.db.EndFoundryGmailSend(ctx, f.draftID(1), *sending.SendingAt, model.GmailSendNothing{Email: sending.Email, Refusal: refusal, Forget: true}))
		if refusal == model.GmailRefusalBelow || refusal == model.GmailRefusalGone {
			revision++
		}
		assert.Equal(t, revision, f.draft(t, 1).Revision, refusal)
		assert.Equal(t, refusal != model.GmailRefusalBelow, still(), refusal)
	}
	aged()
	_, sending, err := f.pressed(1, "")
	require.NoError(t, err)
	require.NoError(t, f.db.EndFoundryGmailSend(ctx, f.draftID(1), *sending.SendingAt, model.GmailSendAsks{Email: sending.Email, Question: says("?")}))
	assert.True(t, still())
	dbExec(t, `UPDATE foundry_gmail_drafts SET question_until=NOW(6) - INTERVAL 1 SECOND WHERE id=?`, f.draftID(1))
	_, err = f.db.SweepFoundryGmail(ctx, 10)
	require.NoError(t, err)
	assert.Equal(t, model.GmailDraftOpen, f.draft(t, 1).Status)
	assert.True(t, still(), "nor does a question no one answered")
	_, _, err = f.pressed(1, "changed")
	require.NoError(t, err)
	assert.False(t, still(), "what they changed does")
}

// A message brings the person's own version of its chat's open drafts, saved
// with its turn or not at all.
func TestFoundryAgentMessageBringsItsDrafts(t *testing.T) {
	ctx := context.Background()
	f := newDraftFixture(t, "gdmessage")
	f.drafted(t, 1, "founder's")
	f.drafted(t, 2, "another")
	f.drafted(t, 3, "a third")
	message := func(n int, edits ...model.GmailDraftEdit) error {
		return f.db.CreateFoundryAgentTurn(ctx, &model.FoundryAgentTurn{ID: f.turnID(n), WorkspaceID: f.workspaceID, ThreadID: f.threadID(1), Principal: agentPerson,
			Kind: model.FoundryAgentTurnMessage, Input: "make it shorter", GmailDrafts: edits, MaxUSDMicros: 500_000}, nil, f.limits(), nil)
	}
	edit := func(n, revision int, text string, changed bool) model.GmailDraftEdit {
		return model.GmailDraftEdit{ID: f.draftID(n), Revision: revision, Email: func(*model.GmailDraft) (model.GmailSealed, bool, error) { return says(text), changed, nil }}
	}
	assert.Equal(t, model.FoundryAgentThreadBusy, refusal(t, message(2, edit(1, 1, "theirs", true))), "one that would wait brings none")
	f.settle(t, f.turn)

	assert.Equal(t, model.FoundryAgentDraftChanged, refusal(t, message(2, edit(2, 1, "x", true), edit(1, 7, "x", true))))
	assert.Equal(t, says("another"), f.draft(t, 2).Email, "all or nothing")
	assert.ErrorIs(t, message(2, edit(9, 1, "x", true)), store.ErrNotFound)

	_, sending, err := f.pressed(3, "")
	require.NoError(t, err)
	require.NoError(t, message(2, edit(3, 1, "too late", true), edit(2, 1, "another, seen", false), edit(1, 1, "theirs", true)))
	assert.Equal(t, []any{says("theirs"), 2}, []any{f.draft(t, 1).Email, f.draft(t, 1).Revision})
	assert.Equal(t, []any{says("another, seen"), 1}, []any{f.draft(t, 2).Email, f.draft(t, 2).Revision}, "as it was, it is the same revision")
	assert.Equal(t, sending, f.draft(t, 3), "one being sent keeps what it says")

	f.turn = f.claimed(t)
	f.settle(t, f.turn)
	require.NoError(t, f.send(3, 0))
	f.settle(t, f.claimed(t))
	assert.ErrorIs(t, f.db.CreateFoundryAgentTurn(ctx, &model.FoundryAgentTurn{ID: f.turnID(4), WorkspaceID: f.workspaceID, ThreadID: f.threadID(3), Principal: agentPerson,
		Kind: model.FoundryAgentTurnMessage, Input: "hi", GmailDrafts: []model.GmailDraftEdit{edit(1, 2, "x", true)}, MaxUSDMicros: 500_000}, nil, f.limits(), nil), store.ErrNotFound,
		"another chat's")
}

// The sweep opens what stopped before it had a draft in Gmail and a question
// past its day, leaves a Send only Google can settle, and deletes a draft 30
// days after its last change.
func TestSweepFoundryGmailDrafts(t *testing.T) {
	ctx := context.Background()
	f := newDraftFixture(t, "gdsweep")
	sweep := func() {
		_, err := f.db.SweepFoundryGmail(ctx, 10)
		require.NoError(t, err)
	}
	for n := 1; n <= 3; n++ {
		f.drafted(t, n, fmt.Sprint("draft ", n))
		_, sending, err := f.pressed(n, "")
		require.NoError(t, err)
		switch n {
		case 2:
			require.NoError(t, f.db.KeepFoundryGmailDraftID(ctx, sending.ID, *sending.SendingAt, "g2"))
		case 3:
			require.NoError(t, f.db.EndFoundryGmailSend(ctx, sending.ID, *sending.SendingAt, model.GmailSendAsks{Email: sending.Email, Question: says("?")}))
		}
	}
	sweep()
	assert.Equal(t, model.GmailDraftSending, f.draft(t, 1).Status, "a Send may still be under way")
	assert.Equal(t, model.GmailDraftAsking, f.draft(t, 3).Status)

	dbExec(t, `UPDATE foundry_gmail_drafts SET sending_at=NOW(6) - INTERVAL 121 SECOND WHERE status='sending'`)
	dbExec(t, `UPDATE foundry_gmail_drafts SET question_until=NOW(6) - INTERVAL 1 SECOND WHERE status='asking'`)
	sweep()
	stopped, asked := f.draft(t, 1), f.draft(t, 3)
	assert.Equal(t, []any{model.GmailDraftOpen, model.GmailRefusalAwayCopied}, []any{stopped.Status, stopped.Refusal})
	assert.Equal(t, model.GmailDraftSending, f.draft(t, 2).Status, "only Google knows")
	assert.Equal(t, []any{model.GmailDraftOpen, model.GmailRefusalApproval}, []any{asked.Status, asked.Refusal})
	assert.Nil(t, asked.Question)

	dbExec(t, `UPDATE foundry_gmail_drafts SET updated_at=NOW(6) - INTERVAL 29 DAY WHERE id=?`, f.draftID(1))
	dbExec(t, `UPDATE foundry_gmail_drafts SET updated_at=NOW(6) - INTERVAL 31 DAY WHERE id=?`, f.draftID(3))
	// Pressed at the last moment: the Send keeps it until it ends.
	_, _, err := f.pressed(3, "")
	require.NoError(t, err)
	dbExec(t, `UPDATE foundry_gmail_drafts SET updated_at=NOW(6) - INTERVAL 31 DAY WHERE id=?`, f.draftID(3))
	sweep()
	f.draft(t, 1)
	assert.Equal(t, model.GmailDraftSending, f.draft(t, 3).Status)
	dbExec(t, `UPDATE foundry_gmail_drafts SET sending_at=NOW(6) - INTERVAL 121 SECOND WHERE id=?`, f.draftID(3))
	sweep()
	_, err = f.db.GetFoundryGmailDraft(ctx, f.workspaceID, agentUser, f.draftID(3))
	assert.ErrorIs(t, err, store.ErrNotFound)

	dbExec(t, `DELETE FROM foundry_gmail_accounts WHERE id=?`, f.account.ID)
	sweep()
	assert.True(t, dbTrue(t, `SELECT COUNT(*)=0 FROM foundry_gmail_drafts WHERE workspace_id=?`, f.workspaceID), "nor outlives its sign-in")
}

// A binary before the drafts deletes a chat and leaves them: the sweep takes
// those too, and no other chat's.
func TestSweepFoundryGmailDraftsOfDeletedChats(t *testing.T) {
	ctx := context.Background()
	f := newDraftFixture(t, "gdorphan")
	f.drafted(t, 1, "hello")
	gone := func() bool { return dbTrue(t, `SELECT COUNT(*)=0 FROM foundry_gmail_drafts WHERE id=?`, f.draftID(1)) }
	sweep := func() {
		_, err := f.db.SweepFoundryGmail(ctx, 10)
		require.NoError(t, err)
	}
	sweep()
	assert.False(t, gone())
	dbExec(t, `UPDATE foundry_agent_threads SET deleted_at=NOW(6) WHERE id=?`, f.threadID(1))
	sweep()
	assert.True(t, gone())
}

// An email drafted goes with its chat, whether or not that read mail, with
// its sign-in, its person and its workspace; nobody else's does.
func TestFoundryGmailDraftsAreErased(t *testing.T) {
	ctx := context.Background()
	for name, erase := range map[string]func(f draftFixture) error{
		"delete": func(f draftFixture) error {
			return f.db.DeleteFoundryAgentThread(ctx, f.workspaceID, agentPerson, f.threadID(1))
		},
		"disconnect": func(f draftFixture) error {
			_, err := f.db.RemoveFoundryGmailAccount(ctx, f.workspaceID, agentUser)
			return err
		},
		"member":    func(f draftFixture) error { return f.db.RemoveFoundryAccessMember(ctx, f.workspaceID, agentUser) },
		"workspace": func(f draftFixture) error { return f.db.PurgeFoundryGmail(ctx, f.workspaceID) },
		"thirtydays": func(f draftFixture) error {
			dbExec(t, `UPDATE foundry_agent_threads SET gmail_account_id=?, gmail_read_at=NOW(6) - INTERVAL 31 DAY WHERE id=?`, f.account.ID, f.threadID(1))
			_, err := f.db.SweepFoundryGmail(ctx, 10)
			return err
		},
	} {
		for _, marked := range []bool{false, true} {
			t.Run(fmt.Sprint(name, " marked ", marked), func(t *testing.T) {
				f := newDraftFixture(t, fmt.Sprintf("gde%s%t", name[:3], marked)[:9])
				if marked {
					require.NoError(t, f.db.MarkFoundryAgentThreadMailRead(ctx, f.workspaceID, f.threadID(1), f.account.ID))
				}
				f.drafted(t, 1, "hello")
				dbExec(t, `INSERT INTO foundry_gmail_drafts (id, workspace_id, thread_id, turn_id, user_id, gmail_account_id, status, revision, sealed, key_id, updated_at)
VALUES (?, 'ws-other', 'th-other', 'tu-other', 'user-eve', 'ac-other', 'open', 1, 'theirs', 'k1', NOW(6))`, f.draftID(8))
				t.Cleanup(func() { dbExec(t, `DELETE FROM foundry_gmail_drafts WHERE id=?`, f.draftID(8)) })
				require.NoError(t, erase(f))
				assert.True(t, dbTrue(t, `SELECT COUNT(*)=0 FROM foundry_gmail_drafts WHERE id=?`, f.draftID(1)))
				if name != "thirtydays" { // Eve's has no sign-in, which the sweep reads as gone.
					assert.True(t, dbTrue(t, `SELECT COUNT(*)=1 FROM foundry_gmail_drafts WHERE id=?`, f.draftID(8)))
				}
			})
		}
	}
}

// What the person wrote themselves, and every tool the chat's turns called,
// past what the transcript keeps.
func TestFoundryAgentPersonWordsAndCalls(t *testing.T) {
	ctx := context.Background()
	f := newDraftFixture(t, "gdwords")
	require.NoError(t, f.db.AppendFoundryAgentEvents(ctx, f.turn.ID, "w1", []json.RawMessage{
		json.RawMessage(`{"type":"tool_call","tool_use_id":"1","name":"helix_foundry_gmail_thread","input":{"thread_id":"m1"}}`),
		json.RawMessage(`{"type":"tool_result","tool_use_id":"1","name":"helix_foundry_gmail_thread","is_error":true}`),
		json.RawMessage(`{"type":"tool_call","tool_use_id":"1","name":"helix_foundry_gmail_thread","input":{"thread_id":"m1"}}`),
		json.RawMessage(`{"type":"tool_result","tool_use_id":"1","name":"helix_foundry_gmail_thread","is_error":false}`),
		json.RawMessage(`{"type":"tool_call","tool_use_id":"2","name":"helix_foundry_gmail_thread","input":{"thread_id":"m2"}}`),
		json.RawMessage(`{"type":"tool_call","tool_use_id":"3","name":"helix_foundry_gmail_thread","input":{"thread_id":"m3"}}`),
		json.RawMessage(`{"type":"tool_result","tool_use_id":"3","name":"helix_foundry_gmail_thread","is_error":true,"not_run":"mail_calls"}`),
		json.RawMessage(`{"type":"tool_call","tool_use_id":"4","name":"helix_foundry_list_ontologies","input":"cut {"}`),
		json.RawMessage(`{"type":"text","name":"no call"}`),
	}))
	f.next(t, 2)
	dbExec(t, `UPDATE foundry_agent_turns SET kind='answers', input=?, answers=? WHERE id=?`, f.turnID(1),
		`[{"question_id":"q1","options":["maya@example.com"]},{"question_id":"q2","text":"write to bo@example.com"},{"question_id":"q3","options":["x"],"text":"and cy@example.com"}]`, f.turnID(2))
	require.NoError(t, f.send(3, 1))
	words, err := f.db.ListFoundryAgentPersonWords(ctx, f.threadID(1))
	require.NoError(t, err)
	assert.Equal(t, []string{"message 1", "write to bo@example.com", "and cy@example.com"}, words, "never an option, an asking turn's id or a message that waits")
	calls, err := f.db.ListFoundryAgentToolCalls(ctx, f.threadID(1))
	require.NoError(t, err)
	assert.ElementsMatch(t, []model.FoundryAgentToolCall{{Name: "helix_foundry_gmail_thread", MailThreadID: "m1"}, {Name: "helix_foundry_gmail_thread", MailThreadID: "m2"},
		{Name: "helix_foundry_list_ontologies"}}, calls, "m2 may have been read; m3 never was")
}
