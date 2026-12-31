package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

var (
	gmailResults = []model.FoundryAgentMessage{{Role: model.FoundryAgentRoleUser, Content: json.RawMessage(`[{"text":"asked"}]`), EstTokens: 1}}
	gmailChoices = []model.GmailChoice{{CallID: "toolu_1", Value: "ALLOW_ONCE"}, {CallID: "toolu_2", Value: "DENY_ONCE"}}
)

func gmailApproval(turnID string) model.GmailApproval {
	return model.GmailApproval{TurnID: turnID, Sealed: []byte("sealed " + turnID), KeyID: "k1"}
}

// googleAsked is message n, in thread (a new one when 0), which read mail
// through a and ended with Google asking its person.
func (f agentFixture) googleAsked(t *testing.T, n, thread int, a *model.GmailAccount) *model.FoundryAgentTurn {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, f.send(n, thread))
	turn := f.claimed(t)
	require.Equal(t, f.turnID(n), turn.ID)
	require.NoError(t, f.db.MarkFoundryAgentThreadMailRead(ctx, f.workspaceID, turn.ThreadID, a.ID))
	require.NoError(t, f.db.AskFoundryGmail(ctx, "w1", gmailApproval(turn.ID), gmailResults, 10))
	f.settle(t, turn)
	return turn
}

// answerGoogle queues Ada's choices, turn n, for what Google asked in asked.
func (f agentFixture) answerGoogle(n, thread int, asked string, choices []model.GmailChoice) error {
	token := fmt.Sprintf("choice-%d", n)
	return f.db.CreateFoundryAgentTurn(context.Background(), &model.FoundryAgentTurn{ID: f.turnID(n), WorkspaceID: f.workspaceID, ThreadID: f.threadID(thread),
		Principal: agentPerson, Kind: model.FoundryAgentTurnAnswers, Input: asked, Answers: []agentquestion.Answer{}, GmailChoices: choices,
		ClientToken: &token, MaxUSDMicros: 500_000}, nil, f.limits(), json.RawMessage(`{"type":"answers"}`))
}

func gmailApprovals(t *testing.T, where string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_gmail_approvals WHERE `+where, args...).Scan(&n))
	return n
}

// Google asks in one write with the reply's results, under the lease, once;
// the answers go with the turn that brings them, and the worker takes both
// once. None of it is on a turn.
func TestFoundryGmailApprovalIsAskedAnsweredAndTaken(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmask")
	a := f.connected(t, 1, "ada")
	require.NoError(t, f.send(1, 0))
	turn := f.claimed(t)
	assert.ErrorIs(t, f.db.AskFoundryGmail(ctx, "w2", gmailApproval(turn.ID), gmailResults, 10), store.ErrNotFound, "another's lease")
	for name, bad := range map[string]func(*model.GmailApproval){
		"no turn":          func(g *model.GmailApproval) { g.TurnID = "" },
		"nothing sealed":   func(g *model.GmailApproval) { g.Sealed = nil },
		"no key":           func(g *model.GmailApproval) { g.KeyID = "" },
		"answered already": func(g *model.GmailApproval) { g.Choices = gmailChoices },
	} {
		approval := gmailApproval(turn.ID)
		bad(&approval)
		assert.Error(t, f.db.AskFoundryGmail(ctx, "w1", approval, gmailResults, 10), name)
	}
	assert.Error(t, f.db.AskFoundryGmail(ctx, "w1", gmailApproval(turn.ID), nil, 10), "no results")
	require.NoError(t, f.db.MarkFoundryAgentThreadMailRead(ctx, f.workspaceID, turn.ThreadID, a.ID))
	require.NoError(t, f.db.AskFoundryGmail(ctx, "w1", gmailApproval(turn.ID), gmailResults, 10))
	assert.ErrorIs(t, f.db.AskFoundryGmail(ctx, "w1", gmailApproval(turn.ID), gmailResults, 10), store.ErrConflict, "once")
	messages, err := f.db.ListFoundryAgentMessages(ctx, turn.ThreadID)
	require.NoError(t, err)
	assert.Len(t, messages, 1, "and its results with it")
	assert.Equal(t, 1, gmailApprovals(t, `turn_id=? AND expires_at BETWEEN NOW(6) + INTERVAL 23 HOUR AND NOW(6) + INTERVAL 24 HOUR`, turn.ID))

	assert.Equal(t, model.FoundryAgentThreadBusy, refusal(t, f.answerGoogle(2, 1, turn.ID, gmailChoices)), "the turn runs still")
	f.settle(t, turn)
	asked, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, turn.ID)
	require.NoError(t, err)
	assert.Equal(t, model.GmailAsked(), asked.Asked)
	assert.True(t, dbTrue(t, `SELECT CAST(asked AS CHAR)='{"gmail": true, "questions": []}' FROM foundry_agent_turns WHERE id=?`, turn.ID))
	open, err := f.db.GetFoundryGmailApproval(ctx, turn.ID)
	require.NoError(t, err)
	assert.Equal(t, gmailApproval(turn.ID), *open)

	// Answers of the other kind answer nothing here, and change nothing.
	assert.Error(t, f.answerGoogle(2, 1, turn.ID, nil), "no choices")
	require.NoError(t, f.answerGoogle(2, 1, turn.ID, gmailChoices))
	assert.Equal(t, 1, gmailApprovals(t, `turn_id=? AND choices IS NOT NULL AND expires_at BETWEEN NOW(6) + INTERVAL 14 MINUTE AND NOW(6) + INTERVAL 15 MINUTE`, turn.ID),
		"a Send shortens it")
	_, err = f.db.GetFoundryGmailApproval(ctx, turn.ID)
	assert.ErrorIs(t, err, store.ErrNotFound, "answered, it is no one's to see")
	stored, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, f.turnID(2))
	require.NoError(t, err)
	assert.Nil(t, stored.GmailChoices)
	assert.Empty(t, stored.Answers)
	assert.True(t, dbTrue(t, `SELECT COUNT(*)=0 FROM foundry_agent_turns WHERE CONCAT_WS(' ', input, answers, asked, page_context, error) LIKE '%_ONCE%'`))

	_, err = f.db.TakeFoundryGmailApproval(ctx, f.turnID(2), "w1")
	assert.ErrorIs(t, err, store.ErrNotFound, "not claimed yet")
	answering := f.claimed(t)
	require.Equal(t, f.turnID(2), answering.ID)
	_, err = f.db.TakeFoundryGmailApproval(ctx, answering.ID, "w2")
	assert.ErrorIs(t, err, store.ErrNotFound, "another's lease")
	taken, err := f.db.TakeFoundryGmailApproval(ctx, answering.ID, "w1")
	require.NoError(t, err)
	want := gmailApproval(turn.ID)
	want.Choices = gmailChoices
	assert.Equal(t, want, *taken)
	_, err = f.db.TakeFoundryGmailApproval(ctx, answering.ID, "w1")
	assert.ErrorIs(t, err, store.ErrConflict, "once")
	assert.Zero(t, gmailApprovals(t, `TRUE`))
}

// A turn that answers nothing takes nothing, and choices go to Google's
// questions alone.
func TestFoundryGmailApprovalIsGooglesAlone(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmalone")
	require.NoError(t, f.send(1, 0))
	turn := f.claimed(t)
	_, err := f.db.TakeFoundryGmailApproval(ctx, turn.ID, "w1")
	assert.ErrorContains(t, err, "answers nothing")
	require.NoError(t, f.db.AskFoundryAgentQuestions(ctx, turn.ID, "w1", agentQuestions, json.RawMessage(`{"type":"questions"}`)))
	assert.ErrorIs(t, f.db.AskFoundryGmail(ctx, "w1", gmailApproval(turn.ID), gmailResults, 10), store.ErrConflict, "it asked them itself")
	f.settle(t, turn)
	assert.Error(t, f.answerGoogle(2, 1, turn.ID, gmailChoices))
	_, err = f.db.GetFoundryAgentTurn(ctx, f.workspaceID, f.turnID(2))
	assert.ErrorIs(t, err, store.ErrNotFound)
	message := &model.FoundryAgentTurn{ID: f.turnID(3), WorkspaceID: f.workspaceID, ThreadID: turn.ThreadID, Principal: agentPerson,
		Kind: model.FoundryAgentTurnMessage, Input: "hi", GmailChoices: gmailChoices, MaxUSDMicros: 500_000}
	assert.Error(t, f.db.CreateFoundryAgentTurn(ctx, message, nil, f.limits(), nil), "a message has none")

	for name, asked := range map[string]*model.FoundryAgentAsked{
		"with questions":    {Questions: agentQuestions.Questions, Gmail: true},
		"with a generation": {Generation: &model.FoundryAgentAskedGeneration{OntologyID: "o", GenerationID: "g", Round: 1}, Gmail: true},
	} {
		assert.Error(t, asked.Validate(), name)
	}
	assert.NoError(t, model.GmailAsked().Validate())
}

// An expired question can't be answered, nor an answer that waited too long
// taken; a Send the hour's limit refuses leaves the question open.
func TestFoundryGmailApprovalExpires(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmexpire")
	a := f.connected(t, 1, "ada")
	turn := f.googleAsked(t, 1, 0, a)

	limits := f.limits()
	limits.PerHour = 1
	err := f.db.CreateFoundryAgentTurn(ctx, &model.FoundryAgentTurn{ID: f.turnID(9), WorkspaceID: f.workspaceID, ThreadID: turn.ThreadID, Principal: agentPerson,
		Kind: model.FoundryAgentTurnAnswers, Input: turn.ID, Answers: []agentquestion.Answer{}, GmailChoices: gmailChoices, MaxUSDMicros: 500_000}, nil, limits, nil)
	assert.Equal(t, model.FoundryAgentPerHour, refusal(t, err))
	_, err = f.db.GetFoundryGmailApproval(ctx, turn.ID)
	require.NoError(t, err, "open still")

	dbExec(t, `UPDATE foundry_gmail_approvals SET expires_at=NOW(6) - INTERVAL 1 SECOND`)
	_, err = f.db.GetFoundryGmailApproval(ctx, turn.ID)
	assert.ErrorIs(t, err, store.ErrNotFound)
	assert.Equal(t, model.FoundryAgentQuestionsClosed, refusal(t, f.answerGoogle(2, 1, turn.ID, gmailChoices)))
	_, err = f.db.GetFoundryAgentTurn(ctx, f.workspaceID, f.turnID(2))
	assert.ErrorIs(t, err, store.ErrNotFound, "no turn is made")

	// One about to expire keeps its own end.
	dbExec(t, `UPDATE foundry_gmail_approvals SET expires_at=NOW(6) + INTERVAL 1 MINUTE`)
	require.NoError(t, f.answerGoogle(2, 1, turn.ID, gmailChoices))
	assert.Equal(t, 1, gmailApprovals(t, `expires_at <= NOW(6) + INTERVAL 1 MINUTE`))
	dbExec(t, `UPDATE foundry_gmail_approvals SET expires_at=NOW(6) - INTERVAL 1 SECOND`)
	_, err = f.db.TakeFoundryGmailApproval(ctx, f.claimed(t).ID, "w1")
	assert.ErrorIs(t, err, store.ErrConflict)
	_, err = f.db.SweepFoundryGmail(ctx, 10)
	require.NoError(t, err)
	assert.Zero(t, gmailApprovals(t, `TRUE`))
}

// Of two Sends at once, one answers.
func TestTwoSendsAnswerGoogleOnce(t *testing.T) {
	f := newAgentFixture(t, "gmtwice")
	turn := f.googleAsked(t, 1, 0, f.connected(t, 1, "ada"))
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = f.answerGoogle(2+i, 1, turn.ID, gmailChoices[i:i+1]) })
	}
	wg.Wait()
	won := 0
	if errs[0] != nil {
		won = 1
	}
	require.NoError(t, errs[won])
	var refused model.FoundryAgentRefusal
	require.ErrorAs(t, errs[1-won], &refused)
	assert.Contains(t, []model.FoundryAgentRefusalReason{model.FoundryAgentQuestionsClosed, model.FoundryAgentThreadBusy}, refused.Reason)
	taken, err := f.db.TakeFoundryGmailApproval(context.Background(), f.claimed(t).ID, "w1")
	require.NoError(t, err)
	assert.Equal(t, gmailChoices[won:won+1], taken.Choices, "the one that won")
}

// A message closes the question by running, not by waiting: the sweep then
// deletes it, and never one that can still be answered or whose answer waits
// for the worker.
func TestSweepFoundryGmailApprovals(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmpassed")
	a := f.connected(t, 1, "ada")
	sweep := func() {
		_, err := f.db.SweepFoundryGmail(ctx, 10)
		require.NoError(t, err)
	}
	open, answered, passed := f.googleAsked(t, 1, 0, a), f.googleAsked(t, 2, 0, a), f.googleAsked(t, 3, 0, a)
	require.NoError(t, f.answerGoogle(12, 2, answered.ID, gmailChoices))
	require.NoError(t, f.send(22, 2), "held behind the answers")
	sweep()
	assert.Equal(t, 3, gmailApprovals(t, `TRUE`))

	require.NoError(t, f.send(13, 3))
	assert.Equal(t, model.FoundryAgentThreadBusy, refusal(t, f.answerGoogle(23, 3, passed.ID, gmailChoices)))
	sweep()
	assert.Equal(t, 2, gmailApprovals(t, `turn_id IN (?, ?)`, open.ID, answered.ID))
	assert.Equal(t, 2, gmailApprovals(t, `TRUE`))
	_, err := f.db.CancelFoundryAgentTurn(ctx, f.workspaceID, agentPerson, f.turnID(13))
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentQuestionsClosed, refusal(t, f.answerGoogle(33, 3, passed.ID, gmailChoices)), "gone, though that message never ran")

	// Answers cancelled before they ran don't open it again.
	_, err = f.db.CancelFoundryAgentTurn(ctx, f.workspaceID, agentPerson, f.turnID(12))
	require.NoError(t, err)
	_, err = f.db.CancelFoundryAgentTurn(ctx, f.workspaceID, agentPerson, f.turnID(22))
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAgentQuestionsClosed, refusal(t, f.answerGoogle(32, 2, answered.ID, gmailChoices)))
	_, err = f.db.GetFoundryGmailApproval(ctx, answered.ID)
	assert.ErrorIs(t, err, store.ErrNotFound)
	dbExec(t, `UPDATE foundry_gmail_approvals SET expires_at=NOW(6) - INTERVAL 1 SECOND WHERE turn_id=?`, answered.ID)
	sweep()
	assert.Equal(t, 1, gmailApprovals(t, `TRUE`))
	require.NoError(t, f.answerGoogle(11, 1, open.ID, gmailChoices))
}

// A message held as Google asked wakes when that turn ends, and closes the
// question, as it closes the turn's own.
func TestAHeldMessageClosesGooglesQuestion(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "gmheld")
	a := f.connected(t, 1, "ada")
	require.NoError(t, f.send(1, 0))
	turn := f.claimed(t)
	require.NoError(t, f.send(2, 1), "held")
	require.NoError(t, f.db.MarkFoundryAgentThreadMailRead(ctx, f.workspaceID, turn.ThreadID, a.ID))
	require.NoError(t, f.db.AskFoundryGmail(ctx, "w1", gmailApproval(turn.ID), gmailResults, 10))
	f.settle(t, turn)
	assert.Equal(t, model.FoundryAgentTurnQueued, f.status(t, 2))
	assert.Equal(t, model.FoundryAgentThreadBusy, refusal(t, f.answerGoogle(3, 1, turn.ID, gmailChoices)))
	f.settle(t, f.claimed(t))
	assert.Equal(t, model.FoundryAgentQuestionsClosed, refusal(t, f.answerGoogle(3, 1, turn.ID, gmailChoices)))
	_, err := f.db.SweepFoundryGmail(ctx, 10)
	require.NoError(t, err)
	assert.Zero(t, gmailApprovals(t, `TRUE`))

	// One sent after the answers waits for the turn they made.
	asked := f.googleAsked(t, 4, 0, a)
	require.NoError(t, f.answerGoogle(5, 4, asked.ID, gmailChoices))
	require.NoError(t, f.send(6, 4))
	assert.Equal(t, model.FoundryAgentTurnHeld, f.status(t, 6))
	answering := f.claimed(t)
	require.Equal(t, f.turnID(5), answering.ID)
	_, err = f.db.TakeFoundryGmailApproval(ctx, answering.ID, "w1")
	require.NoError(t, err)
	f.settle(t, answering)
	assert.Equal(t, model.FoundryAgentTurnQueued, f.status(t, 6))
}

// What Google asked goes with its thread's text: a thread its person deletes,
// one whose sign-in ended, and one 30 days past its first read.
func TestFoundryGmailApprovalsGoWithTheirThread(t *testing.T) {
	ctx := context.Background()
	for name, end := range map[string]func(agentFixture, string) error{
		"deleted": func(f agentFixture, thread string) error {
			return f.db.DeleteFoundryAgentThread(ctx, f.workspaceID, agentPerson, thread)
		},
		"disconnected": func(f agentFixture, _ string) error {
			_, err := f.db.RemoveFoundryGmailAccount(ctx, f.workspaceID, agentUser)
			return err
		},
		"old": func(_ agentFixture, thread string) error {
			_, err := testDB.Exec(`UPDATE foundry_agent_threads SET gmail_read_at=NOW(6) - INTERVAL 31 DAY WHERE id=?`, thread)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAgentFixture(t, "gmgo"+name[:3])
			turn := f.googleAsked(t, 1, 0, f.connected(t, 1, "ada"))
			require.NoError(t, end(f, turn.ThreadID))
			_, err := f.db.SweepFoundryGmail(ctx, 10)
			require.NoError(t, err)
			assert.True(t, purged(t, turn.ThreadID))
			assert.Zero(t, gmailApprovals(t, `TRUE`))
			assert.Error(t, f.answerGoogle(2, 1, turn.ID, gmailChoices))
		})
	}
}
