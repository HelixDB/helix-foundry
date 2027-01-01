package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/store"
)

// questionFixture is a workspace with one ontology, whose questions are asked
// of load FL-<tag>, $0.50 each, under a $1 month.
type questionFixture struct {
	db          store.Store
	workspaceID string
	ontologyID  string
	tag         string
}

const questionCap = 500_000

func newQuestionFixture(t *testing.T, tag string) questionFixture {
	t.Helper()
	db := newTestStore(t)
	f := questionFixture{db: db, workspaceID: id26("QWS-" + tag), ontologyID: id26("QO-" + tag), tag: tag}
	createWorkspace(t, f.workspaceID)
	return f
}

func (f questionFixture) limits() model.FoundryQuestionLimits {
	now := time.Now().UTC()
	return model.FoundryQuestionLimits{
		Since: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), CapMicros: 1_000_000, PerHour: 30, Running: 5,
		GranteePerHour: 30, GranteeCapMicros: 1_000_000_000,
	}
}

func (f questionFixture) claim(limits model.FoundryQuestionLimits) model.FoundryQuestionClaim {
	return model.FoundryQuestionClaim{Lease: time.Minute, Limits: limits, Defer: time.Hour}
}

// ask queues question Q-<tag>-<n> in thread (its own when ""), and returns its id.
func (f questionFixture) ask(t *testing.T, n int, thread string) string {
	t.Helper()
	require.NoError(t, f.tryAsk(n, thread, f.limits()))
	return f.id(n)
}

// id is question n's id, its number fixed-width so that padding never makes two alike.
func (f questionFixture) id(n int) string { return id26(fmt.Sprintf("Q-%s-%03d-", f.tag, n)) }

func (f questionFixture) tryAsk(n int, thread string, limits model.FoundryQuestionLimits) error {
	id := f.id(n)
	if thread == "" {
		thread = id
	}
	token := fmt.Sprintf("ask-%d", n)
	return f.db.CreateFoundryQuestion(context.Background(), &model.FoundryQuestion{
		ID: id, WorkspaceID: f.workspaceID, OntologyID: f.ontologyID, LoadID: id26("FL-" + f.tag), VersionID: id26("FV-" + f.tag),
		ThreadID: thread, Question: fmt.Sprintf("question %d?", n), Focus: json.RawMessage(`{"type":"Customer"}`),
		ClientToken: &token, MaxUSDMicros: questionCap,
	}, limits)
}

func (f questionFixture) get(t *testing.T, id string) *model.FoundryQuestion {
	t.Helper()
	q, err := f.db.GetFoundryQuestion(context.Background(), f.ontologyID, id)
	require.NoError(t, err)
	return q
}

// due makes a deferred question due again.
func (f questionFixture) due(t *testing.T, id string) {
	t.Helper()
	_, err := testDB.Exec(`UPDATE foundry_questions SET next_attempt_at=NOW(6) - INTERVAL 1 SECOND WHERE id=?`, id)
	require.NoError(t, err)
}

func answered(usd int64) model.FoundryQuestionOutcome {
	return model.FoundryQuestionOutcome{
		Status: model.FoundryQuestionAnswered, Result: json.RawMessage(`{"status":"answered"}`),
		Spend: model.FoundryGraphJobSpend{USDMicros: usd, InputTokens: 10, OutputTokens: 2},
	}
}

func TestFoundryQuestionCreate(t *testing.T) {
	ctx := context.Background()

	t.Run("queues a question and finds it by its client token", func(t *testing.T) {
		f := newQuestionFixture(t, "C1")
		id := f.ask(t, 1, "")
		q := f.get(t, id)
		assert.Equal(t, model.FoundryQuestionQueued, q.Status)
		assert.Equal(t, id, q.ThreadID)
		assert.JSONEq(t, `{"type":"Customer"}`, string(q.Focus))
		assert.Equal(t, int64(questionCap), q.MaxUSDMicros)
		assert.Zero(t, q.ReservedMicros)
		assert.Nil(t, q.FinishedAt)
		byToken, err := f.db.GetFoundryQuestionByClientToken(ctx, f.ontologyID, "ask-1")
		require.NoError(t, err)
		assert.Equal(t, id, byToken.ID)
		assert.ErrorIs(t, f.tryAsk(1, "", f.limits()), store.ErrConflict, "the same client token is the same question")
	})

	// The day a question is answered as of round-trips as midnight UTC, read
	// one at a time, by its token and in lists, and stays nil when not given.
	t.Run("keeps the day it is answered as of", func(t *testing.T) {
		f := newQuestionFixture(t, "C9")
		day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
		token := "ask-dated"
		require.NoError(t, f.db.CreateFoundryQuestion(ctx, &model.FoundryQuestion{
			ID: f.id(2), WorkspaceID: f.workspaceID, OntologyID: f.ontologyID, LoadID: id26("FL-" + f.tag), VersionID: id26("FV-" + f.tag),
			ThreadID: f.id(2), Question: "question as of March?", ValidAt: &day, ClientToken: &token, MaxUSDMicros: questionCap,
		}, f.limits()))
		plain := f.ask(t, 1, "")
		dated := f.get(t, f.id(2))
		require.NotNil(t, dated.ValidAt)
		assert.True(t, day.Equal(*dated.ValidAt), "got %v", dated.ValidAt)
		assert.Equal(t, "2026-03-01", dated.ValidAt.UTC().Format(time.DateOnly))
		assert.Nil(t, f.get(t, plain).ValidAt)
		byToken, err := f.db.GetFoundryQuestionByClientToken(ctx, f.ontologyID, token)
		require.NoError(t, err)
		require.NotNil(t, byToken.ValidAt)
		assert.True(t, day.Equal(*byToken.ValidAt))
		page, _, err := f.db.ListFoundryQuestions(ctx, f.ontologyID, "", "", 10, nil)
		require.NoError(t, err)
		require.Len(t, page, 2)
		for _, q := range page {
			if q.ID == f.id(2) {
				require.NotNil(t, q.ValidAt)
				assert.True(t, day.Equal(*q.ValidAt))
			} else {
				assert.Nil(t, q.ValidAt, "a question without a day lists none")
			}
		}
	})

	t.Run("refuses past the hour's count", func(t *testing.T) {
		f := newQuestionFixture(t, "C2")
		limits := f.limits()
		limits.PerHour = 2
		require.NoError(t, f.tryAsk(1, "", limits))
		require.NoError(t, f.tryAsk(2, "", limits))
		var refusal model.FoundryQuestionRefusal
		require.ErrorAs(t, f.tryAsk(3, "", limits), &refusal)
		assert.False(t, refusal.Budget)
		_, err := testDB.Exec(`UPDATE foundry_questions SET created_at=NOW(6) - INTERVAL 2 HOUR`)
		require.NoError(t, err)
		require.NoError(t, f.tryAsk(3, "", limits), "an hour later the count starts again")
	})

	// What the month settled counts; a question charged to last month doesn't.
	t.Run("refuses a question the month's settled spend can't fit", func(t *testing.T) {
		f := newQuestionFixture(t, "C3")
		id := f.ask(t, 1, "")
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		require.Equal(t, id, q.ID)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, id, "w1", answered(600_000)))
		var refusal model.FoundryQuestionRefusal
		require.ErrorAs(t, f.tryAsk(2, "", f.limits()), &refusal)
		assert.True(t, refusal.Budget)
		assert.Equal(t, "the workspace has spent this month's budget for questions", refusal.Error())
		_, err = testDB.Exec(`UPDATE foundry_questions SET charged_at=? WHERE id=?`, f.limits().Since.Add(-time.Hour), id)
		require.NoError(t, err)
		require.NoError(t, f.tryAsk(2, "", f.limits()))
	})

	// A question asked last month but run this month spent this month's money,
	// so a new ask must see it.
	t.Run("refuses a question past what last month's questions spent this month", func(t *testing.T) {
		f := newQuestionFixture(t, "C5")
		id := f.ask(t, 1, "")
		_, err := testDB.Exec(`UPDATE foundry_questions SET created_at=? WHERE id=?`, f.limits().Since.Add(-time.Hour), id)
		require.NoError(t, err)
		_, err = f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, id, "w1", answered(600_000)))
		var refusal model.FoundryQuestionRefusal
		require.ErrorAs(t, f.tryAsk(2, "", f.limits()), &refusal)
		assert.True(t, refusal.Budget)
	})

	// Each origin is stored and read back, one at a time, by its token and in
	// lists; an origin past the set is refused before anything is written.
	t.Run("keeps where each question was asked", func(t *testing.T) {
		f := newQuestionFixture(t, "C10")
		var asked []model.FoundryQuestionOrigin
		for o := model.FoundryQuestionOriginUnknown; o <= model.FoundryQuestionOriginAutomation; o++ {
			n := int(o) + 1
			token := fmt.Sprintf("origin-%d", n)
			require.NoError(t, f.db.CreateFoundryQuestion(ctx, &model.FoundryQuestion{
				ID: f.id(n), WorkspaceID: f.workspaceID, OntologyID: f.ontologyID, LoadID: id26("FL-" + f.tag), VersionID: id26("FV-" + f.tag),
				ThreadID: f.id(n), Question: "where from?", ClientToken: &token, MaxUSDMicros: 1, Origin: o,
			}, f.limits()))
			assert.Equal(t, o, f.get(t, f.id(n)).Origin)
			byToken, err := f.db.GetFoundryQuestionByClientToken(ctx, f.ontologyID, token)
			require.NoError(t, err)
			assert.Equal(t, o, byToken.Origin)
			asked = append(asked, o)
		}
		page, _, err := f.db.ListFoundryQuestions(ctx, f.ontologyID, "", "", 10, nil)
		require.NoError(t, err)
		var listed []model.FoundryQuestionOrigin
		for _, q := range page {
			listed = append(listed, q.Origin)
		}
		assert.ElementsMatch(t, asked, listed)

		token := "origin-past"
		err = f.db.CreateFoundryQuestion(ctx, &model.FoundryQuestion{
			ID: f.id(99), WorkspaceID: f.workspaceID, OntologyID: f.ontologyID, LoadID: id26("FL-" + f.tag), VersionID: id26("FV-" + f.tag),
			ThreadID: f.id(99), Question: "where from?", ClientToken: &token, MaxUSDMicros: 1, Origin: model.FoundryQuestionOriginAutomation + 1,
		}, f.limits())
		require.Error(t, err)
		_, err = f.db.GetFoundryQuestion(ctx, f.ontologyID, f.id(99))
		assert.ErrorIs(t, err, store.ErrNotFound, "nothing was written")
	})

	// The column's check refuses any other value, whoever writes it, and a
	// row from before origins reads unknown.
	t.Run("checks the origin column", func(t *testing.T) {
		f := newQuestionFixture(t, "C11")
		id := f.ask(t, 1, "")
		assert.Equal(t, model.FoundryQuestionOriginUnknown, f.get(t, id).Origin, "a question asked with none is unknown")
		_, err := testDB.Exec(`UPDATE foundry_questions SET origin='slack' WHERE id=?`, id)
		require.Error(t, err, "the check refuses an origin outside the set")
		_, err = testDB.Exec(`INSERT INTO foundry_questions (id, workspace_id, ontology_id, load_id, version_id, thread_id, question, status, max_usd_micros)
VALUES (?, ?, ?, ?, ?, ?, 'before origins?', 'queued', 1)`, f.id(2), f.workspaceID, f.ontologyID, id26("FL-"+f.tag), id26("FV-"+f.tag), f.id(2))
		require.NoError(t, err)
		assert.Equal(t, model.FoundryQuestionOriginUnknown, f.get(t, f.id(2)).Origin, "an insert naming no origin takes the default")
	})

	t.Run("refuses a workspace that is gone", func(t *testing.T) {
		f := newQuestionFixture(t, "C4")
		f.workspaceID = id26("QWS-GONE")
		assert.ErrorIs(t, f.tryAsk(1, "", f.limits()), store.ErrNotFound)
	})
}

// Founder's worker marks the question its turn asked by its id, as
// Founder's or an automation's: again changes nothing, another workspace's,
// ontology's or question's is not found, and an origin the API stores is
// refused.
func TestFoundryQuestionSetOrigin(t *testing.T) {
	ctx := context.Background()
	f := newQuestionFixture(t, "O1")
	id := f.ask(t, 1, "")
	other := f.ask(t, 2, "")
	for _, o := range []model.FoundryQuestionOrigin{model.FoundryQuestionOriginUnknown, model.FoundryQuestionOriginWeb,
		model.FoundryQuestionOriginMCP, model.FoundryQuestionOriginGrantee, model.FoundryQuestionOriginAutomation + 1} {
		assert.Error(t, f.db.SetFoundryQuestionOrigin(ctx, f.workspaceID, f.ontologyID, id, o), "%s", o)
	}
	assert.Equal(t, model.FoundryQuestionOriginUnknown, f.get(t, id).Origin)

	require.NoError(t, f.db.SetFoundryQuestionOrigin(ctx, f.workspaceID, f.ontologyID, id, model.FoundryQuestionOriginFounder))
	assert.Equal(t, model.FoundryQuestionOriginFounder, f.get(t, id).Origin)
	require.NoError(t, f.db.SetFoundryQuestionOrigin(ctx, f.workspaceID, f.ontologyID, id, model.FoundryQuestionOriginFounder), "marking it again")
	require.NoError(t, f.db.SetFoundryQuestionOrigin(ctx, f.workspaceID, f.ontologyID, other, model.FoundryQuestionOriginAutomation))
	assert.Equal(t, model.FoundryQuestionOriginAutomation, f.get(t, other).Origin)
	assert.Equal(t, model.FoundryQuestionOriginFounder, f.get(t, id).Origin, "only that question")

	for name, args := range map[string][3]string{
		"another workspace": {id26("QWS-O2"), f.ontologyID, id},
		"another ontology":  {f.workspaceID, id26("QO-O2"), id},
		"another question":  {f.workspaceID, f.ontologyID, f.id(9)},
		"no question":       {f.workspaceID, f.ontologyID, ""},
	} {
		assert.ErrorIs(t, f.db.SetFoundryQuestionOrigin(ctx, args[0], args[1], args[2], model.FoundryQuestionOriginAutomation), store.ErrNotFound, name)
	}
	assert.Equal(t, model.FoundryQuestionOriginFounder, f.get(t, id).Origin)
}

func TestFoundryQuestionClaim(t *testing.T) {
	ctx := context.Background()

	// Two $0.50 reservations fill a $1 month; the third waits, behind
	// questions after it, until a settle frees enough.
	t.Run("reserves the cap and holds back what the month's reservations can't fit", func(t *testing.T) {
		f := newQuestionFixture(t, "L1")
		for n := 1; n <= 3; n++ {
			f.ask(t, n, "")
		}
		claim := f.claim(f.limits())
		for n := 1; n <= 2; n++ {
			q, err := f.db.ClaimFoundryQuestion(ctx, "w1", claim)
			require.NoError(t, err)
			require.NotNil(t, q)
			assert.Equal(t, f.id(n), q.ID)
			assert.Equal(t, model.FoundryQuestionRunning, q.Status)
			assert.Equal(t, int64(questionCap), q.ReservedMicros)
			assert.Equal(t, 1, q.Attempts)
			require.NotNil(t, q.StartedAt)
		}
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", claim)
		require.NoError(t, err)
		assert.Nil(t, q, "the third would pass the month with the two running")
		third := f.get(t, f.id(3))
		assert.Equal(t, model.FoundryQuestionQueued, third.Status)
		assert.True(t, third.NextAttemptAt.After(time.Now().Add(30*time.Minute)), "deferred by claim.Defer")
		require.NotNil(t, third.Error, "it says which limit holds it back")
		assert.Equal(t, "waiting: this month's question budget can't hold it until running questions settle", *third.Error)

		require.NoError(t, f.db.SettleFoundryQuestion(ctx, f.id(1), "w1", answered(100_000)))
		f.due(t, f.id(3))
		q, err = f.db.ClaimFoundryQuestion(ctx, "w1", claim)
		require.NoError(t, err)
		assert.Nil(t, q, "0.10 settled + 0.50 reserved + 0.50 is still over")
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, f.id(2), "w1", answered(100_000)))
		f.due(t, f.id(3))
		q, err = f.db.ClaimFoundryQuestion(ctx, "w1", claim)
		require.NoError(t, err)
		require.NotNil(t, q)
		assert.Equal(t, f.id(3), q.ID)
		assert.Nil(t, q.Error, "a claim from the queue clears why it waited")
	})

	// A question the month's settled spend alone can't fit would wait for
	// next month: it fails now, and holds nothing.
	t.Run("fails a question over the month's budget", func(t *testing.T) {
		f := newQuestionFixture(t, "L2")
		f.ask(t, 1, "")
		f.ask(t, 2, "")
		_, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, f.id(1), "w1", answered(900_000)))
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		assert.Nil(t, q)
		refused := f.get(t, f.id(2))
		assert.Equal(t, model.FoundryQuestionFailed, refused.Status)
		require.NotNil(t, refused.Error)
		assert.Contains(t, *refused.Error, "spent this month's budget for questions")
		assert.NotNil(t, refused.FinishedAt)
		assert.Zero(t, refused.ReservedMicros)
	})

	// A workspace at its running limit waits; another workspace's question,
	// queued after it, is not held up behind it.
	t.Run("holds a workspace to its running questions without blocking others", func(t *testing.T) {
		f := newQuestionFixture(t, "L3")
		other := questionFixture{db: f.db, workspaceID: id26("QWS-L3B"), ontologyID: id26("QO-L3B"), tag: "L3B"}
		createWorkspace(t, other.workspaceID)
		f.ask(t, 1, "")
		f.ask(t, 2, "")
		other.ask(t, 1, "")
		limits := f.limits()
		limits.Running = 1
		first, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(limits))
		require.NoError(t, err)
		assert.Equal(t, f.id(1), first.ID)
		next, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(limits))
		require.NoError(t, err)
		require.NotNil(t, next)
		assert.Equal(t, other.id(1), next.ID, "the held-back question went behind the other workspace's")
		assert.Equal(t, model.FoundryQuestionQueued, f.get(t, f.id(2)).Status)

		require.NoError(t, f.db.SettleFoundryQuestion(ctx, f.id(1), "w1", answered(1)))
		f.due(t, f.id(2))
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(limits))
		require.NoError(t, err)
		require.NotNil(t, q)
		assert.Equal(t, f.id(2), q.ID)
	})

	// A worker that died left its lease to lapse: another claims the
	// question, charged what its dead attempt last reported.
	t.Run("reclaims an expired lease and fences the old worker", func(t *testing.T) {
		f := newQuestionFixture(t, "L4")
		id := f.ask(t, 1, "")
		claim := f.claim(f.limits())
		claim.Lease = time.Millisecond
		_, err := f.db.ClaimFoundryQuestion(ctx, "w1", claim)
		require.NoError(t, err)
		runningSpend(t, f.db, f.workspaceID, id, model.AIWorkQuestion, 70_000)
		time.Sleep(20 * time.Millisecond)
		q, err := f.db.ClaimFoundryQuestion(ctx, "w2", f.claim(f.limits()))
		require.NoError(t, err)
		require.NotNil(t, q)
		assert.Equal(t, id, q.ID)
		assert.Equal(t, 2, q.Attempts)
		assert.Equal(t, int64(70_000), q.Spend.USDMicros, "the dead attempt is charged what it reported")
		assert.False(t, holdsSpend(t, id), "and holds nothing more, whatever this attempt does")
		assert.Equal(t, int64(questionCap), q.ReservedMicros)
		assert.ErrorIs(t, f.db.RenewFoundryQuestionLease(ctx, id, "w1", time.Minute), store.ErrNotFound)
		assert.ErrorIs(t, f.db.AppendFoundryQuestionEvents(ctx, id, "w1", []json.RawMessage{json.RawMessage(`{}`)}), store.ErrNotFound)
		assert.ErrorIs(t, f.db.SettleFoundryQuestion(ctx, id, "w1", answered(1)), store.ErrNotFound)
		require.NoError(t, f.db.RenewFoundryQuestionLease(ctx, id, "w2", time.Minute))
		assert.Zero(t, f.get(t, id).LastSeq, "the old worker stored no event")
	})

	// A retry's error says why the attempt before failed and that the
	// question waits: neither is true of the attempt a claim starts. The
	// attempt given back (a worker that was stopping) leaves attempts at 0.
	t.Run("a claim from the queue clears the retry's error", func(t *testing.T) {
		f := newQuestionFixture(t, "E1")
		id := f.ask(t, 1, "")
		_, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		due := time.Now().Add(-time.Minute)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, id, "w1", model.FoundryQuestionOutcome{
			Status: model.FoundryQuestionQueued, RetryAt: &due, Uncounted: true,
			Error: "the question stopped before an answer; Helix will retry",
		}))
		waiting := f.get(t, id)
		require.Equal(t, model.FoundryQuestionQueued, waiting.Status)
		require.NotNil(t, waiting.Error, "a queued retry says why it waits")
		assert.Zero(t, waiting.Attempts, "with no attempt counted")

		q, err := f.db.ClaimFoundryQuestion(ctx, "w2", f.claim(f.limits()))
		require.NoError(t, err)
		require.NotNil(t, q)
		require.Equal(t, id, q.ID)
		assert.Equal(t, model.FoundryQuestionRunning, q.Status)
		assert.Nil(t, q.Error, "the claimed question says what the row says")
		assert.Nil(t, f.get(t, id).Error, "a running attempt shows no earlier attempt's error")
	})

	// Only a row taken from the queue is cleared: what a running row holds
	// when its lease runs out is not a retry's, and the claim leaves it.
	t.Run("a running question claimed after its lease ran out keeps its error", func(t *testing.T) {
		f := newQuestionFixture(t, "E2")
		id := f.ask(t, 1, "")
		claim := f.claim(f.limits())
		claim.Lease = time.Millisecond
		_, err := f.db.ClaimFoundryQuestion(ctx, "w1", claim)
		require.NoError(t, err)
		_, err = testDB.ExecContext(ctx, `UPDATE foundry_questions SET error='written while it ran' WHERE id=?`, id)
		require.NoError(t, err)
		time.Sleep(20 * time.Millisecond)
		q, err := f.db.ClaimFoundryQuestion(ctx, "w2", f.claim(f.limits()))
		require.NoError(t, err)
		require.NotNil(t, q)
		require.NotNil(t, q.Error)
		assert.Equal(t, "written while it ran", *q.Error)
		stored := f.get(t, id)
		require.NotNil(t, stored.Error)
		assert.Equal(t, "written while it ran", *stored.Error)
	})

	// A retry held back at its claim (its workspace runs as many questions
	// as it may) still waits, now on that limit, which it says in place of
	// why its attempt before stopped.
	t.Run("a deferred question says which limit holds it back", func(t *testing.T) {
		f := newQuestionFixture(t, "E3")
		first, second := f.ask(t, 1, ""), f.ask(t, 2, "")
		limits := f.limits()
		limits.Running = 1
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(limits))
		require.NoError(t, err)
		require.Equal(t, first, q.ID)
		later := time.Now().Add(time.Hour)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, first, "w1", model.FoundryQuestionOutcome{
			Status: model.FoundryQuestionQueued, RetryAt: &later, Error: "the agent is unavailable",
		}))
		q, err = f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(limits))
		require.NoError(t, err)
		require.NotNil(t, q)
		require.Equal(t, second, q.ID)
		f.due(t, first)
		q, err = f.db.ClaimFoundryQuestion(ctx, "w2", f.claim(limits))
		require.NoError(t, err)
		assert.Nil(t, q, "the workspace runs its one question")
		held := f.get(t, first)
		assert.Equal(t, model.FoundryQuestionQueued, held.Status)
		assert.True(t, held.NextAttemptAt.After(time.Now().Add(30*time.Minute)), "deferred by claim.Defer")
		require.NotNil(t, held.Error, "it still waits to be tried again")
		assert.Equal(t, "waiting: 1 of the workspace's questions are running, the most at once", *held.Error)
		assert.Equal(t, 1, held.Attempts, "a deferral counts no attempt")
	})

	// A grantee waits on the workspace's running limit too, without being
	// told what the workspace runs.
	t.Run("a grantee's deferred question doesn't say what the workspace runs", func(t *testing.T) {
		f := newQuestionFixture(t, "E4")
		f.ask(t, 1, "")
		agent := access.Principal{Kind: access.PrincipalServiceCredential, ID: id26("SC-E4")}
		token := "ask-grantee"
		require.NoError(t, f.db.CreateFoundryQuestion(ctx, &model.FoundryQuestion{
			ID: f.id(2), WorkspaceID: f.workspaceID, OntologyID: f.ontologyID, LoadID: id26("FL-E4"), VersionID: id26("FV-E4"),
			ThreadID: f.id(2), Question: "how many?", ClientToken: &token, MaxUSDMicros: questionCap, Grantee: &agent,
		}, f.limits()))
		limits := f.limits()
		limits.Running = 1
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(limits))
		require.NoError(t, err)
		require.Equal(t, f.id(1), q.ID)
		q, err = f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(limits))
		require.NoError(t, err)
		assert.Nil(t, q)
		held := f.get(t, f.id(2))
		require.NotNil(t, held.Error)
		assert.Equal(t, "waiting: the workspace runs as many questions at once as it may", *held.Error)
	})

	// An attempt on a model priced free gives its reservation back as it
	// starts: only the lease holder's running question. Free attempts that
	// stop again and again spend none of the month, so the next question is
	// still asked.
	t.Run("gives a free attempt's reservation back", func(t *testing.T) {
		f := newQuestionFixture(t, "F1")
		id := f.ask(t, 1, "")
		assert.ErrorIs(t, f.db.ReleaseFoundryQuestionReservation(ctx, id, "w1"), store.ErrNotFound, "a queued question holds no lease")
		claim := f.claim(f.limits())
		claim.Lease = time.Millisecond
		_, err := f.db.ClaimFoundryQuestion(ctx, "w1", claim)
		require.NoError(t, err)
		assert.ErrorIs(t, f.db.ReleaseFoundryQuestionReservation(ctx, id, "w2"), store.ErrNotFound, "only the lease holder's")
		assert.Equal(t, int64(questionCap), f.get(t, id).ReservedMicros)
		require.NoError(t, f.db.ReleaseFoundryQuestionReservation(ctx, id, "w1"))
		assert.Zero(t, f.get(t, id).ReservedMicros)
		// Its worker dies: the next claim charges the lost lease nothing.
		time.Sleep(20 * time.Millisecond)
		q, err := f.db.ClaimFoundryQuestion(ctx, "w2", f.claim(f.limits()))
		require.NoError(t, err)
		require.NotNil(t, q)
		assert.Zero(t, q.Spend.USDMicros, "a free attempt's lost lease is charged nothing")
		assert.ErrorIs(t, f.db.ReleaseFoundryQuestionReservation(ctx, id, "w1"), store.ErrNotFound, "the old worker lost it")
		// A cancel after the release charges nothing either.
		require.NoError(t, f.db.ReleaseFoundryQuestionReservation(ctx, id, "w2"))
		cancelled, err := f.db.CancelFoundryQuestion(ctx, f.ontologyID, id)
		require.NoError(t, err)
		assert.Zero(t, cancelled.Spend.USDMicros)

		// Sixty free attempts that stopped before their results: none charged.
		limits := f.limits()
		limits.PerHour = 100
		for n := 2; n <= 61; n++ {
			require.NoError(t, f.tryAsk(n, "", limits))
			qid := f.id(n)
			_, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
			require.NoError(t, err)
			require.NoError(t, f.db.ReleaseFoundryQuestionReservation(ctx, qid, "w1"))
			require.NoError(t, f.db.SettleFoundryQuestion(ctx, qid, "w1", model.FoundryQuestionOutcome{
				Status: model.FoundryQuestionFailed, Error: "the question stopped before an answer",
			}))
		}
		spend, err := f.db.SumFoundryQuestionSpend(ctx, f.workspaceID, f.limits().Since)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryQuestionSpend{}, spend)
		require.NoError(t, f.tryAsk(62, "", limits), "the month still holds a question")
	})

	// A month spent on a priced model, then a switch to one priced free: the
	// money no longer holds a question back, at the ask or at the claim, and
	// only the counts do. Switched back, it binds again.
	t.Run("an unmetered workspace whose month is spent still asks and runs", func(t *testing.T) {
		f := newQuestionFixture(t, "F2")
		f.ask(t, 1, "")
		f.ask(t, 2, "") // asked while the month could hold it, claimed once it can't
		_, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, f.id(1), "w1", answered(900_000)))
		free, asked := true, 0
		unmetered := f.limits()
		unmetered.Unmetered = func(_ context.Context, ws string) (bool, error) {
			asked++
			assert.Equal(t, f.workspaceID, ws)
			return free, nil
		}
		unmetered.Running = 2
		require.NoError(t, f.tryAsk(3, "", unmetered), "the month's $1.00 is spent, but nothing is charged")
		require.NoError(t, f.tryAsk(4, "", unmetered))
		for _, n := range []int{2, 3} {
			q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(unmetered))
			require.NoError(t, err)
			require.NotNil(t, q, "question %d runs", n)
			assert.Equal(t, f.id(n), q.ID)
			require.NoError(t, f.db.ReleaseFoundryQuestionReservation(ctx, q.ID, "w1"))
		}
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(unmetered))
		require.NoError(t, err)
		assert.Nil(t, q, "the running count still holds")
		fourth := f.get(t, f.id(4))
		require.NotNil(t, fourth.Error)
		assert.Equal(t, "waiting: 2 of the workspace's questions are running, the most at once", *fourth.Error)
		assert.Positive(t, asked)

		// A grantee's own money binds no more than the workspace's.
		grantee := unmetered
		grantee.GranteeCapMicros = 1
		limitsAsked := asked
		require.NoError(t, f.db.CreateFoundryQuestion(ctx, &model.FoundryQuestion{
			ID: f.id(5), WorkspaceID: f.workspaceID, OntologyID: f.ontologyID, LoadID: id26("FL-" + f.tag), VersionID: id26("FV-" + f.tag),
			ThreadID: f.id(5), Question: "question 5?", MaxUSDMicros: questionCap,
			Grantee: &access.Principal{Kind: access.PrincipalUser, ID: "user-grantee-f2"},
		}, grantee))
		assert.Greater(t, asked, limitsAsked)

		// Priced again, the spent month refuses, and an error reads as priced.
		free = false
		var refusal model.FoundryQuestionRefusal
		require.ErrorAs(t, f.tryAsk(6, "", unmetered), &refusal)
		assert.True(t, refusal.Budget)
		unmetered.Unmetered = func(context.Context, string) (bool, error) { return true, errors.New("unreadable") }
		require.ErrorAs(t, f.tryAsk(6, "", unmetered), &refusal)
	})

	// The month's side of the budget: what its questions spent and what the
	// running ones reserve. A question charged before the month doesn't
	// count, nor does another workspace's.
	t.Run("sums the month's spend and reservations", func(t *testing.T) {
		f := newQuestionFixture(t, "L6")
		for n := 1; n <= 3; n++ {
			f.ask(t, n, "")
		}
		claim := f.claim(f.limits())
		_, err := f.db.ClaimFoundryQuestion(ctx, "w1", claim)
		require.NoError(t, err)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, f.id(1), "w1", answered(200_000)))
		running, err := f.db.ClaimFoundryQuestion(ctx, "w1", claim)
		require.NoError(t, err)
		require.Equal(t, f.id(2), running.ID)
		_, err = testDB.Exec(`UPDATE foundry_questions SET charged_at=?, usd_micros=900000 WHERE id=?`, f.limits().Since.Add(-time.Hour), f.id(3))
		require.NoError(t, err)

		spend, err := f.db.SumFoundryQuestionSpend(ctx, f.workspaceID, f.limits().Since)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryQuestionSpend{SpentMicros: 200_000, ReservedMicros: questionCap}, spend)
		none, err := f.db.SumFoundryQuestionSpend(ctx, id26("QWS-NONE"), f.limits().Since)
		require.NoError(t, err)
		assert.Zero(t, none)
	})

	// A question is charged to the month that claims it, not the one that
	// asked it: its reservation and spend count against this month, and the
	// list's "spent this month" shows them.
	t.Run("charges a question asked last month to the month that runs it", func(t *testing.T) {
		f := newQuestionFixture(t, "L9")
		id := f.ask(t, 1, "")
		_, err := testDB.Exec(`UPDATE foundry_questions SET created_at=? WHERE id=?`, f.limits().Since.Add(-time.Hour), id)
		require.NoError(t, err)
		before := time.Now()
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		require.Equal(t, id, q.ID)
		var chargedAt time.Time
		require.NoError(t, testDB.QueryRow(`SELECT charged_at FROM foundry_questions WHERE id=?`, id).Scan(&chargedAt))
		assert.WithinDuration(t, before, chargedAt, time.Minute)
		spend, err := f.db.SumFoundryQuestionSpend(ctx, f.workspaceID, f.limits().Since)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryQuestionSpend{ReservedMicros: questionCap}, spend)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, id, "w1", answered(300_000)))
		spend, err = f.db.SumFoundryQuestionSpend(ctx, f.workspaceID, f.limits().Since)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryQuestionSpend{SpentMicros: 300_000}, spend)
	})

	// After a worker outage across the month's start, every question queued
	// last month is due at once. Their reservations and spend count against
	// the month that runs them, so running them together, or one after
	// another, never passes its budget: two $0.50 questions fill the $1 month
	// and the rest wait, then fail once the month is spent.
	t.Run("holds a backlog asked last month to this month's budget", func(t *testing.T) {
		f := newQuestionFixture(t, "L10")
		const backlog = 6
		for n := 1; n <= backlog; n++ {
			f.ask(t, n, "")
		}
		_, err := testDB.Exec(`UPDATE foundry_questions SET created_at=? WHERE workspace_id=?`, f.limits().Since.Add(-time.Hour), f.workspaceID)
		require.NoError(t, err)
		claim := f.claim(f.limits())
		for n := 1; n <= 2; n++ {
			q, err := f.db.ClaimFoundryQuestion(ctx, "w1", claim)
			require.NoError(t, err)
			require.NotNil(t, q)
			assert.Equal(t, f.id(n), q.ID)
		}
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", claim)
		require.NoError(t, err)
		assert.Nil(t, q, "the two running reserve the whole month")
		for n := 3; n <= backlog; n++ {
			assert.Equal(t, model.FoundryQuestionQueued, f.get(t, f.id(n)).Status, "question %d waits", n)
		}

		for n := 1; n <= 2; n++ {
			require.NoError(t, f.db.SettleFoundryQuestion(ctx, f.id(n), "w1", answered(questionCap)))
		}
		for n := 3; n <= backlog; n++ {
			f.due(t, f.id(n))
		}
		q, err = f.db.ClaimFoundryQuestion(ctx, "w1", claim)
		require.NoError(t, err)
		assert.Nil(t, q, "the month is spent")
		for n := 3; n <= backlog; n++ {
			assert.Equal(t, model.FoundryQuestionFailed, f.get(t, f.id(n)).Status, "question %d fails", n)
		}
		spend, err := f.db.SumFoundryQuestionSpend(ctx, f.workspaceID, f.limits().Since)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryQuestionSpend{SpentMicros: 1_000_000}, spend)
	})

	// A retried question claimed last month and again this month carries what
	// its earlier attempt spent into this month: never less than it spends
	// here, so the month can't be passed.
	t.Run("carries an earlier month's attempt into the month that retries it", func(t *testing.T) {
		f := newQuestionFixture(t, "L11")
		id := f.ask(t, 1, "")
		claim := f.claim(f.limits())
		_, err := f.db.ClaimFoundryQuestion(ctx, "w1", claim)
		require.NoError(t, err)
		retry := time.Now().Add(-time.Second)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, id, "w1", model.FoundryQuestionOutcome{
			Status: model.FoundryQuestionQueued, RetryAt: &retry, Error: "busy", Spend: model.FoundryGraphJobSpend{USDMicros: 400_000},
		}))
		_, err = testDB.Exec(`UPDATE foundry_questions SET created_at=?, charged_at=? WHERE id=?`,
			f.limits().Since.Add(-time.Hour), f.limits().Since.Add(-time.Hour), id)
		require.NoError(t, err)
		spend, err := f.db.SumFoundryQuestionSpend(ctx, f.workspaceID, f.limits().Since)
		require.NoError(t, err)
		assert.Zero(t, spend, "last month's attempt is last month's")

		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", claim)
		require.NoError(t, err)
		require.NotNil(t, q)
		spend, err = f.db.SumFoundryQuestionSpend(ctx, f.workspaceID, f.limits().Since)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryQuestionSpend{SpentMicros: 400_000, ReservedMicros: questionCap}, spend)
	})

	t.Run("fails a question whose workspace was deleted", func(t *testing.T) {
		f := newQuestionFixture(t, "L7")
		id := f.ask(t, 1, "")
		_, err := testDB.Exec(`UPDATE workspaces SET deleted_at=NOW(6) WHERE id=?`, f.workspaceID)
		require.NoError(t, err)
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		assert.Nil(t, q)
		failed := f.get(t, id)
		assert.Equal(t, model.FoundryQuestionFailed, failed.Status)
		require.NotNil(t, failed.Error)
		assert.Equal(t, "the workspace was deleted", *failed.Error)
	})

	// Asks lock the workspace, then insert; a claim locks the workspace, then
	// the question. Asked and claimed at once in one workspace by three
	// workers, nothing deadlocks, every question is answered once, and no
	// claim ever sees more than the workspace's two running questions.
	t.Run("asks and claims at once without deadlocking", func(t *testing.T) {
		f := newQuestionFixture(t, "L8")
		roomy := f.limits()
		roomy.CapMicros, roomy.PerHour, roomy.Running = 1_000_000_000, 1_000, 2
		claim := f.claim(roomy)
		claim.Defer = time.Millisecond
		const asks = 40
		runCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		var settled, maxRunning atomic.Int64
		g, gctx := errgroup.WithContext(runCtx)
		g.Go(func() error {
			for n := range asks {
				if err := f.tryAsk(n, "", roomy); err != nil {
					return err
				}
			}
			return nil
		})
		for w := range 3 {
			worker := fmt.Sprintf("w%d", w)
			g.Go(func() error {
				for settled.Load() < asks {
					q, err := f.db.ClaimFoundryQuestion(gctx, worker, claim)
					switch {
					case err != nil:
						return err
					case q == nil:
						time.Sleep(2 * time.Millisecond)
						continue
					}
					var running int64
					if err := testDB.QueryRowContext(gctx, `SELECT COUNT(*) FROM foundry_questions WHERE workspace_id=? AND status='running'`,
						f.workspaceID).Scan(&running); err != nil {
						return err
					}
					for seen := maxRunning.Load(); running > seen; seen = maxRunning.Load() {
						if maxRunning.CompareAndSwap(seen, running) {
							break
						}
					}
					time.Sleep(5 * time.Millisecond)
					if err := f.db.SettleFoundryQuestion(gctx, q.ID, worker, answered(1)); err != nil {
						return fmt.Errorf("settle %s: %w", q.ID, err)
					}
					settled.Add(1)
				}
				return nil
			})
		}
		require.NoError(t, g.Wait())
		assert.Equal(t, int64(asks), settled.Load())
		assert.LessOrEqual(t, maxRunning.Load(), int64(2))
		var answeredCount int
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_questions WHERE workspace_id=? AND status='answered' AND attempts=1`,
			f.workspaceID).Scan(&answeredCount))
		assert.Equal(t, asks, answeredCount)
	})

	t.Run("finds nothing when nothing is due", func(t *testing.T) {
		f := newQuestionFixture(t, "L5")
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		assert.Nil(t, q)
		_, err = f.db.ClaimFoundryQuestion(ctx, "w1", model.FoundryQuestionClaim{})
		assert.Error(t, err, "a claim without limits is refused")
	})
}

func TestFoundryQuestionRun(t *testing.T) {
	ctx := context.Background()

	t.Run("numbers events in order, only for the lease holder", func(t *testing.T) {
		f := newQuestionFixture(t, "R1")
		id := f.ask(t, 1, "")
		_, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		require.NoError(t, f.db.AppendFoundryQuestionEvents(ctx, id, "w1",
			[]json.RawMessage{json.RawMessage(`{"event":"started","model":"m"}`), json.RawMessage(`{"event":"tool_call","call_id":"c1"}`)}))
		require.NoError(t, f.db.AppendFoundryQuestionEvents(ctx, id, "w1", nil))
		require.NoError(t, f.db.AppendFoundryQuestionEvents(ctx, id, "w1", []json.RawMessage{json.RawMessage(`{"event":"finished"}`)}))
		assert.ErrorIs(t, f.db.AppendFoundryQuestionEvents(ctx, id, "w2", []json.RawMessage{json.RawMessage(`{}`)}), store.ErrNotFound)
		assert.Equal(t, 3, f.get(t, id).LastSeq)

		events, err := f.db.ListFoundryQuestionEvents(ctx, id, 1, 10)
		require.NoError(t, err)
		require.Len(t, events, 2)
		assert.Equal(t, 2, events[0].Seq)
		assert.JSONEq(t, `{"event":"tool_call","call_id":"c1"}`, string(events[0].Event))
		assert.Equal(t, 3, events[1].Seq)
		page, err := f.db.ListFoundryQuestionEvents(ctx, id, 0, 1)
		require.NoError(t, err)
		require.Len(t, page, 1)
		assert.Equal(t, 1, page[0].Seq)
	})

	// An attempt given back did nothing and is charged nothing; one that is
	// charged is counted, so attempts and usd_micros say the same.
	t.Run("settles a retry, giving back the reservation and, when uncounted, the attempt", func(t *testing.T) {
		f := newQuestionFixture(t, "R2")
		id := f.ask(t, 1, "")
		_, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		retryAt := time.Now().Add(-time.Minute)
		require.ErrorContains(t, f.db.SettleFoundryQuestion(ctx, id, "w1", model.FoundryQuestionOutcome{
			Status: model.FoundryQuestionQueued, RetryAt: &retryAt, Uncounted: true, Error: "the agent is busy",
			Spend: model.FoundryGraphJobSpend{USDMicros: 7},
		}), "an attempt given back is charged nothing")
		require.Equal(t, model.FoundryQuestionRunning, f.get(t, id).Status, "the refused outcome recorded nothing")
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, id, "w1", model.FoundryQuestionOutcome{
			Status: model.FoundryQuestionQueued, RetryAt: &retryAt, Uncounted: true, Error: "the agent is busy",
		}))
		q := f.get(t, id)
		assert.Equal(t, model.FoundryQuestionQueued, q.Status)
		assert.Zero(t, q.Attempts)
		assert.Zero(t, q.ReservedMicros)
		assert.Zero(t, q.Spend.USDMicros)
		assert.Nil(t, q.LeaseOwner)
		assert.WithinDuration(t, retryAt, q.NextAttemptAt, time.Second)
		assert.ErrorIs(t, f.db.SettleFoundryQuestion(ctx, id, "w1", answered(1)), store.ErrNotFound, "the retry gave the lease up")

		// The attempt that follows began and stopped before its result: charged, and counted.
		_, err = f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		later := time.Now().Add(time.Minute)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, id, "w1", model.FoundryQuestionOutcome{
			Status: model.FoundryQuestionQueued, RetryAt: &later, Error: "the question stopped before an answer; Helix will retry",
			Spend: model.FoundryGraphJobSpend{USDMicros: 7},
		}))
		q = f.get(t, id)
		assert.Equal(t, model.FoundryQuestionQueued, q.Status)
		assert.Equal(t, 1, q.Attempts)
		assert.Zero(t, q.ReservedMicros)
		assert.Equal(t, int64(7), q.Spend.USDMicros)
		assert.WithinDuration(t, later, q.NextAttemptAt, time.Second)
	})

	t.Run("settles an answer with its result and spend", func(t *testing.T) {
		f := newQuestionFixture(t, "R3")
		id := f.ask(t, 1, "")
		_, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		require.Error(t, f.db.SettleFoundryQuestion(ctx, id, "w1", model.FoundryQuestionOutcome{Status: model.FoundryQuestionAnswered}),
			"an answer without its result is refused")
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, id, "w1", answered(123)))
		q := f.get(t, id)
		assert.Equal(t, model.FoundryQuestionAnswered, q.Status)
		assert.JSONEq(t, `{"status":"answered"}`, string(q.Result))
		assert.Equal(t, model.FoundryGraphJobSpend{USDMicros: 123, InputTokens: 10, OutputTokens: 2}, q.Spend)
		assert.Zero(t, q.ReservedMicros)
		assert.NotNil(t, q.FinishedAt)
		assert.Nil(t, q.Error)
	})

	// A cancel ends the question at once; the running attempt finds its
	// lease gone at its next write, and the question is charged what its
	// attempts reported, this one and those settled before.
	t.Run("cancels a queued or running question", func(t *testing.T) {
		f := newQuestionFixture(t, "R4")
		running := f.ask(t, 1, "")
		queued := f.ask(t, 2, "")
		_, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		runningSpend(t, f.db, f.workspaceID, running, model.AIWorkQuestion, 40_000)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, running, "w1", model.FoundryQuestionOutcome{Status: model.FoundryQuestionQueued,
			RetryAt: new(time.Now().Add(-time.Hour)), Error: "stopped", Spend: model.FoundryGraphJobSpend{USDMicros: 40_000}}))
		_, err = f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		runningSpend(t, f.db, f.workspaceID, running, model.AIWorkQuestion, 25_000)

		q, err := f.db.CancelFoundryQuestion(ctx, f.ontologyID, running)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryQuestionCancelled, q.Status)
		assert.Equal(t, int64(65_000), q.Spend.USDMicros)
		assert.Nil(t, q.Error, "a cancel says nothing of its own")
		assert.False(t, holdsSpend(t, running))
		assert.Zero(t, q.ReservedMicros)
		assert.NotNil(t, q.FinishedAt)
		assert.ErrorIs(t, f.db.AppendFoundryQuestionEvents(ctx, running, "w1", []json.RawMessage{json.RawMessage(`{}`)}), store.ErrNotFound)
		assert.ErrorIs(t, f.db.RenewFoundryQuestionLease(ctx, running, "w1", time.Minute), store.ErrNotFound)
		assert.ErrorIs(t, f.db.SettleFoundryQuestion(ctx, running, "w1", answered(1)), store.ErrNotFound)

		q, err = f.db.CancelFoundryQuestion(ctx, f.ontologyID, queued)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryQuestionCancelled, q.Status)
		assert.Zero(t, q.Spend.USDMicros)
		again, err := f.db.CancelFoundryQuestion(ctx, f.ontologyID, queued)
		require.NoError(t, err, "cancelling twice is the same cancel")
		assert.Equal(t, q.FinishedAt, again.FinishedAt)
		claimed, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		assert.Nil(t, claimed, "a cancelled question is never claimed")

		_, err = f.db.CancelFoundryQuestion(ctx, id26("QO-OTHER"), queued)
		assert.ErrorIs(t, err, store.ErrNotFound)
	})

	t.Run("refuses to cancel a question that ended", func(t *testing.T) {
		f := newQuestionFixture(t, "R5")
		id := f.ask(t, 1, "")
		_, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, id, "w1", answered(1)))
		_, err = f.db.CancelFoundryQuestion(ctx, f.ontologyID, id)
		assert.ErrorIs(t, err, store.ErrConflict)
	})
}

// A result is stored as the agent sent it, in a JSON column MySQL hands back
// with its keys reordered and spaced. A 3.11.0 result's visuals and outputs
// come through that: the question reads whole, a list leaves the outputs out,
// a thread's history is the text with a line for each visual. A 3.10.0
// result reads as it did.
func TestFoundryQuestionResults(t *testing.T) {
	ctx := context.Background()
	const usage = `"usage":{"input":10,"cache_read":0,"cache_write":0,"output":2,"usd":0.01}`
	const query = `{"start":{"type":"Customer","where":[],"ids":null,"text":null},"steps":[],"filters":[],"return":{"count":{"distinct_at":0}}}`
	old := `{"status":"answered","answer":{"blocks":[{"para":"Two customers [c1]."}]},` +
		`"citations":[{"marker":"c1","evidence_id":"e1","target":{"result":{"evidence_id":"e1"}}}],"queries":[{"evidence_id":"e1","query":` + query + `}],` + usage + `}`
	rows := `{"kind":"rows","rows":[{"cells":[{"type":"Customer","id":"acme","name":"Acme"},{"untrusted":"Gold… <b>"},1200.5,null],"edges":[]}],` +
		`"total":13,"cut":"12 rows left out"}`
	groups := `{"kind":"grouped_aggregate","groups":[{"value":{"untrusted":"2026-09"},"aggregate":5400.0,"values":4}],"total_groups":1}`
	visuals := `{"status":"answered","answer":{"blocks":[{"para":"Acme leads [c1]."},{"para":"By month:"}],` +
		`"visuals":[{"evidence_id":"e1","after":0,"kind":"table","title":"Top customers"},{"evidence_id":"e2","kind":"line"}]},` +
		`"citations":[{"marker":"c1","evidence_id":"e1","target":{"entity":{"type":"Customer","id":"acme"}}}],` +
		`"queries":[{"evidence_id":"e1","query":` + query + `,"output":` + rows + `},{"evidence_id":"e2","query":` + query + `,"output":` + groups + `},` +
		`{"evidence_id":"e3","query":` + query + `}],` + usage + `}`

	f := newQuestionFixture(t, "V1")
	thread := f.ask(t, 1, "")
	for n, result := range []string{old, visuals} {
		if n > 0 {
			f.ask(t, n+1, thread)
		}
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
		require.NoError(t, err)
		require.Equal(t, f.id(n+1), q.ID)
		outcome := answered(1)
		outcome.Result = json.RawMessage(result)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, q.ID, "w1", outcome))
	}
	f.ask(t, 3, thread)

	t.Run("reads a question's visuals and outputs whole", func(t *testing.T) {
		stored := f.get(t, f.id(2)).Result
		assert.JSONEq(t, visuals, string(stored))
		r, err := engine.DecodeAskResult(stored)
		require.NoError(t, err)
		require.Len(t, r.Answer.Visuals, 2)
		assert.Equal(t, "Top customers", r.Answer.Visuals[0].Title)
		assert.JSONEq(t, rows, string(r.Queries[0].Output))
		assert.JSONEq(t, groups, string(r.Queries[1].Output))
		assert.Nil(t, r.Queries[2].Output)
		earlier, err := engine.DecodeAskResult(f.get(t, f.id(1)).Result)
		require.NoError(t, err)
		assert.Nil(t, earlier.Answer.Visuals)
		assert.Nil(t, earlier.Queries[0].Output)
	})

	t.Run("lists them without their outputs", func(t *testing.T) {
		page, _, err := f.db.ListFoundryQuestions(ctx, f.ontologyID, thread, "", 10, nil)
		require.NoError(t, err)
		require.Len(t, page, 3)
		want := strings.NewReplacer(`,"output":`+rows, "", `,"output":`+groups, "").Replace(visuals)
		assert.JSONEq(t, want, string(engine.WithoutOutputs(page[1].Result)))
		assert.Equal(t, string(page[2].Result), string(engine.WithoutOutputs(page[2].Result)), "a 3.10.0 result lists as stored")
	})

	t.Run("tells a thread's history as text", func(t *testing.T) {
		history, err := f.db.ListFoundryQuestionHistory(ctx, f.get(t, f.id(3)), 5)
		require.NoError(t, err)
		require.Len(t, history, 2)
		assert.Equal(t, "Two customers [c1].", engine.AnswerText(history[0].Result))
		// MySQL keeps a JSON document's keys in its own order; the query comes back compact.
		const stored = `{"start":{"ids":null,"text":null,"type":"Customer","where":[]},"steps":[],"return":{"count":{"distinct_at":0}},"filters":[]}`
		assert.Equal(t, "Acme leads [c1].\n\n"+
			`[Shown here, not in the text: a table titled "Top customers", of the result of the query `+stored+"]\n\nBy month:\n\n"+
			"[Shown here, not in the text: a line chart of the result of the query "+stored+"]", engine.AnswerText(history[1].Result))
	})
}

func TestFoundryQuestionLists(t *testing.T) {
	ctx := context.Background()
	f := newQuestionFixture(t, "S1")
	thread := f.ask(t, 1, "")
	f.ask(t, 2, "")
	f.ask(t, 3, thread)
	f.ask(t, 4, thread)
	// 1 is answered and 3 cannot be; 2 runs, 4 waits.
	roomy := f.limits()
	roomy.CapMicros = 10_000_000
	for range 3 {
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(roomy))
		require.NoError(t, err)
		require.NotNil(t, q)
	}
	require.NoError(t, f.db.SettleFoundryQuestion(ctx, f.id(1), "w1", answered(1)))
	require.NoError(t, f.db.SettleFoundryQuestion(ctx, f.id(3), "w1", model.FoundryQuestionOutcome{
		Status: model.FoundryQuestionCannotAnswer, Result: json.RawMessage(`{"status":"cannot_answer"}`),
	}))

	t.Run("lists newest first, a page at a time", func(t *testing.T) {
		page, next, err := f.db.ListFoundryQuestions(ctx, f.ontologyID, "", "", 3, nil)
		require.NoError(t, err)
		require.Len(t, page, 3)
		assert.Equal(t, f.id(4), page[0].ID)
		require.NotEmpty(t, next)
		rest, next, err := f.db.ListFoundryQuestions(ctx, f.ontologyID, "", next, 3, nil)
		require.NoError(t, err)
		require.Len(t, rest, 1)
		assert.Equal(t, f.id(1), rest[0].ID)
		assert.Empty(t, next)
		_, _, err = f.db.ListFoundryQuestions(ctx, f.ontologyID, "", "not-a-token", 3, nil)
		assert.ErrorIs(t, err, store.ErrInvalidPageToken)
	})

	t.Run("lists one thread", func(t *testing.T) {
		page, _, err := f.db.ListFoundryQuestions(ctx, f.ontologyID, thread, "", 10, nil)
		require.NoError(t, err)
		ids := make([]string, 0, len(page))
		for _, q := range page {
			ids = append(ids, q.ID)
		}
		assert.Equal(t, []string{f.id(4), f.id(3), f.id(1)}, ids)
	})

	t.Run("history is the thread's answered questions before, oldest first", func(t *testing.T) {
		history, err := f.db.ListFoundryQuestionHistory(ctx, f.get(t, f.id(4)), 5)
		require.NoError(t, err)
		require.Len(t, history, 1)
		assert.Equal(t, f.id(1), history[0].ID)
		none, err := f.db.ListFoundryQuestionHistory(ctx, f.get(t, f.id(1)), 5)
		require.NoError(t, err)
		assert.Empty(t, none)
	})
}

func TestFoundryQuestionRatings(t *testing.T) {
	ctx := context.Background()
	f := newQuestionFixture(t, "RT")
	first, second := f.ask(t, 1, ""), f.ask(t, 2, "")
	grade := func(n int32) model.QuestionGrade {
		g, err := model.NewQuestionGrade(n)
		require.NoError(t, err)
		return g
	}
	ada, alan := "user-ada-"+f.tag, "user-alan-"+f.tag

	none, err := f.db.ListFoundryQuestionRatings(ctx, ada, []string{first, second})
	require.NoError(t, err)
	assert.Empty(t, none)

	before := time.Now().Add(-time.Second)
	rated, err := f.db.RateFoundryQuestion(ctx, model.FoundryQuestionRating{QuestionID: first, UserID: ada, Grade: grade(2), Note: "wrong total"})
	require.NoError(t, err)
	assert.Equal(t, int32(2), rated.Grade.Int())
	assert.Equal(t, "wrong total", rated.Note)
	assert.True(t, rated.RatedAt.After(before), rated.RatedAt)

	// Rating again replaces the person's rating, a note left out included.
	again, err := f.db.RateFoundryQuestion(ctx, model.FoundryQuestionRating{QuestionID: first, UserID: ada, Grade: grade(5)})
	require.NoError(t, err)
	assert.Equal(t, int32(5), again.Grade.Int())
	assert.Empty(t, again.Note)
	assert.False(t, again.RatedAt.Before(rated.RatedAt))

	// Another person's rating is theirs alone.
	_, err = f.db.RateFoundryQuestion(ctx, model.FoundryQuestionRating{QuestionID: first, UserID: alan, Grade: grade(1)})
	require.NoError(t, err)
	mine, err := f.db.ListFoundryQuestionRatings(ctx, ada, []string{first, second, "nope"})
	require.NoError(t, err)
	require.Len(t, mine, 1)
	assert.Equal(t, int32(5), mine[first].Grade.Int())
	theirs, err := f.db.ListFoundryQuestionRatings(ctx, alan, []string{first})
	require.NoError(t, err)
	assert.Equal(t, int32(1), theirs[first].Grade.Int())
	var count int
	require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_question_ratings WHERE question_id=?`, first).Scan(&count))
	assert.Equal(t, 2, count)

	// Nothing to look up is nothing found, and a rating without a grade or person is refused.
	empty, err := f.db.ListFoundryQuestionRatings(ctx, ada, nil)
	require.NoError(t, err)
	assert.Empty(t, empty)
	_, err = f.db.RateFoundryQuestion(ctx, model.FoundryQuestionRating{QuestionID: second, UserID: ada})
	assert.Error(t, err)
	_, err = f.db.RateFoundryQuestion(ctx, model.FoundryQuestionRating{QuestionID: second, Grade: grade(3)})
	assert.Error(t, err)
	// The table refuses a grade out of range, whoever writes it.
	_, err = testDB.Exec(`INSERT INTO foundry_question_ratings (question_id, user_id, rating) VALUES (?, ?, 6)`, second, ada)
	assert.Error(t, err)
}

// A question keeps the scope it was sent as a value: read one at a time, by
// its token, in lists and in a thread's history, nil when it sent none. A
// scope that is none of the three is never stored, and one stored by hand
// that the model can't read fails the read rather than reading as none.
func TestFoundryQuestionScope(t *testing.T) {
	ctx := context.Background()
	f := newQuestionFixture(t, "SC1")
	pick, err := model.NewScopePick([]string{"usage", "billing"})
	require.NoError(t, err)
	ask := func(n int, scope model.QuestionScope) error {
		token := fmt.Sprintf("ask-%d", n)
		return f.db.CreateFoundryQuestion(ctx, &model.FoundryQuestion{
			ID: f.id(n), WorkspaceID: f.workspaceID, OntologyID: f.ontologyID, LoadID: id26("FL-" + f.tag), VersionID: id26("FV-" + f.tag),
			ThreadID: f.id(n), Question: "where?", Scope: scope, ClientToken: &token, MaxUSDMicros: questionCap,
		}, f.limits())
	}
	sent := map[int]model.QuestionScope{1: nil, 2: model.ScopeAuto{}, 3: pick, 4: model.ScopeAll{}}
	for n, scope := range sent {
		require.NoError(t, ask(n, scope))
	}
	for n, scope := range sent {
		q := f.get(t, f.id(n))
		assert.True(t, model.SameQuestionScope(scope, q.Scope), "question %d reads %#v, sent %#v", n, q.Scope, scope)
		byToken, err := f.db.GetFoundryQuestionByClientToken(ctx, f.ontologyID, fmt.Sprintf("ask-%d", n))
		require.NoError(t, err)
		assert.True(t, model.SameQuestionScope(scope, byToken.Scope))
	}
	page, _, err := f.db.ListFoundryQuestions(ctx, f.ontologyID, "", "", 10, nil)
	require.NoError(t, err)
	require.Len(t, page, len(sent))
	for _, q := range page {
		var n int
		_, err := fmt.Sscanf(*q.ClientToken, "ask-%d", &n)
		require.NoError(t, err)
		assert.True(t, model.SameQuestionScope(sent[n], q.Scope), "listed %s reads %#v", q.ID, q.Scope)
	}
	var stored string
	require.NoError(t, testDB.QueryRow(`SELECT scope FROM foundry_questions WHERE id=?`, f.id(3)).Scan(&stored))
	assert.JSONEq(t, `{"pick":["billing","usage"]}`, stored)
	var none sql.NullString
	require.NoError(t, testDB.QueryRow(`SELECT scope FROM foundry_questions WHERE id=?`, f.id(1)).Scan(&none))
	assert.False(t, none.Valid, "a question that sent none stores NULL")

	require.Error(t, ask(5, model.ScopePick{}), "the zero pick is no scope")
	_, err = f.db.GetFoundryQuestion(ctx, f.ontologyID, f.id(5))
	assert.ErrorIs(t, err, store.ErrNotFound, "nothing was stored for it")

	_, err = testDB.Exec(`UPDATE foundry_questions SET scope='{"route":{"start":[]}}' WHERE id=?`, f.id(4))
	require.NoError(t, err)
	_, err = f.db.GetFoundryQuestion(ctx, f.ontologyID, f.id(4))
	assert.ErrorContains(t, err, "read its scope")
}

// A thread's scopes are its questions before the one asked, newest first,
// each with the scope it was sent and its result's scope record: a question
// that says neither (queued, a whole version's answer, a result whose scope
// is null) takes none of the limit's places. Questions after it, and of
// other threads, are left out, and a grantee's question sees only its
// grantee's, with what that grantee held of the load.
func TestFoundryQuestionThreadScopes(t *testing.T) {
	ctx := context.Background()
	f := newQuestionFixture(t, "TS1")
	agent := access.Principal{Kind: access.PrincipalServiceCredential, ID: id26("SC-TS1")}
	pick, err := model.NewScopePick([]string{"billing"})
	require.NoError(t, err)
	thread := f.id(1)
	ask := func(n int, thread string, scope model.QuestionScope, grantee *access.Principal) {
		t.Helper()
		token := fmt.Sprintf("ask-%d", n)
		require.NoError(t, f.db.CreateFoundryQuestion(ctx, &model.FoundryQuestion{
			ID: f.id(n), WorkspaceID: f.workspaceID, OntologyID: f.ontologyID, LoadID: id26(fmt.Sprintf("FL-%s-%d", f.tag, n%2)),
			VersionID: id26("FV-" + f.tag), ThreadID: thread, Question: "where?", Scope: scope, ClientToken: &token,
			MaxUSDMicros: questionCap, Grantee: grantee,
		}, f.limits()))
	}
	end := func(n int, status, result string) {
		t.Helper()
		_, err := testDB.Exec(`UPDATE foundry_questions SET status=?, result=?, finished_at=NOW(6) WHERE id=?`, status, result, f.id(n))
		require.NoError(t, err)
	}
	const only = `{"mode":"only","opened":[{"subgraph":"core","by":"base"},{"subgraph":"billing","by":"pinned"}],"unopened":["usage"]}`
	const route = `{"mode":"route","opened":[{"subgraph":"core","by":"base"},{"subgraph":"usage","by":"route"}],"unopened":["billing"],"ignored":[]}`
	ask(1, thread, pick, nil)
	end(1, "answered", `{"status":"answered","scope":`+only+`}`)
	ask(2, thread, nil, nil) // still queued: says nothing
	ask(3, thread, nil, nil)
	end(3, "cannot_answer", `{"status":"cannot_answer","kind":"not_opened","scope":`+route+`}`)
	ask(4, thread, nil, nil)
	end(4, "answered", `{"status":"answered"}`) // a whole version's answer
	ask(5, thread, nil, nil)
	end(5, "answered", `{"status":"answered","scope":null}`)
	ask(6, thread, model.ScopeAll{}, nil)
	end(6, "failed", `{"status":"failed"}`)
	ask(7, thread, model.ScopeAuto{}, &agent)
	seen := access.Inputs{Sets: []access.SetRef{{SetID: "set-1"}}}
	items := []access.ItemRef{{ConnectorID: "conn-slack", Item: "C2"}, {ConnectorID: "conn-slack", Item: "C1"}}
	require.NoError(t, f.db.SetFoundryQuestionSeen(ctx, f.id(7), &seen, items))
	ask(8, thread, nil, nil)
	ask(9, thread, nil, &agent)
	ask(10, thread, model.ScopeAll{}, nil)   // after both
	ask(11, f.id(11), model.ScopeAll{}, nil) // another thread

	scopes := func(n, limit int) []model.ThreadScopeRow {
		t.Helper()
		rows, err := f.db.ListFoundryQuestionThreadScopes(ctx, f.get(t, f.id(n)), limit)
		require.NoError(t, err)
		return rows
	}
	ids := func(rows []model.ThreadScopeRow) []string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.ID
		}
		return out
	}

	t.Run("lists what the thread says before the question, newest first", func(t *testing.T) {
		rows := scopes(8, 10)
		require.Equal(t, []string{f.id(7), f.id(6), f.id(3), f.id(1)}, ids(rows))
		byID := map[string]model.ThreadScopeRow{}
		for _, r := range rows {
			byID[r.ID] = r
		}
		auto, all, routed, picked := byID[f.id(7)], byID[f.id(6)], byID[f.id(3)], byID[f.id(1)]
		assert.Equal(t, model.ScopeAuto{}, auto.Scope)
		assert.Nil(t, auto.Record, "it has no result yet")
		assert.Equal(t, model.ScopeAll{}, all.Scope)
		assert.Nil(t, all.Record, "its result has no scope")
		assert.Nil(t, routed.Scope, "it sent none")
		assert.JSONEq(t, route, string(routed.Record))
		assert.True(t, model.SameQuestionScope(pick, picked.Scope))
		assert.JSONEq(t, only, string(picked.Record))
		record, err := engine.DecodeAskScopeRecord(routed.Record)
		require.NoError(t, err, "the worker reads the record as stored")
		assert.Equal(t, engine.AskScopeRoute, record.Mode)
		assert.Equal(t, id26("FL-TS1-1"), routed.LoadID)
		assert.Equal(t, id26("FL-TS1-0"), all.LoadID)
		assert.Equal(t, &seen, auto.Seen, "what its grantee held")
		assert.Equal(t, access.SortItems(items), auto.SeenItems)
		assert.Nil(t, routed.Seen)
		assert.Nil(t, routed.SeenItems)
	})

	t.Run("at most limit of them", func(t *testing.T) {
		assert.Equal(t, []string{f.id(7), f.id(6)}, ids(scopes(8, 2)))
	})

	t.Run("none before a thread's first question, or in a thread of one", func(t *testing.T) {
		assert.Empty(t, scopes(1, 10))
		assert.Empty(t, scopes(11, 10))
		assert.Equal(t, []string{f.id(1)}, ids(scopes(3, 10)), "a question sees only those before it")
	})

	t.Run("a grantee's question sees only its grantee's", func(t *testing.T) {
		assert.Equal(t, []string{f.id(7)}, ids(scopes(9, 10)))
		q := f.get(t, f.id(9))
		q.Grantee = nil
		rows, err := f.db.ListFoundryQuestionThreadScopes(ctx, q, 10)
		require.NoError(t, err)
		assert.Equal(t, []string{f.id(7), f.id(6), f.id(3), f.id(1)}, ids(rows), "the host's caller sees the thread")
	})

	t.Run("a stored scope it can't read fails the read", func(t *testing.T) {
		_, err := testDB.Exec(`UPDATE foundry_questions SET scope='{"pick":[]}' WHERE id=?`, f.id(6))
		require.NoError(t, err)
		_, err = f.db.ListFoundryQuestionThreadScopes(ctx, f.get(t, f.id(8)), 10)
		assert.ErrorContains(t, err, "read its scope")
	})
}
