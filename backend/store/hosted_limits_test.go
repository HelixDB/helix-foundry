package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// What a workspace may do under the limits a host runs with unless it sets
// its own (config.Defaults): the last one each allows, and the next one,
// which it doesn't.

func TestDefaultQuestionLimits(t *testing.T) {
	ctx := context.Background()
	ask := config.Defaults().Foundry.Ask
	limitsOf := func(f questionFixture) model.FoundryQuestionLimits {
		limits := f.limits()
		limits.CapMicros, limits.PerHour, limits.Running = ask.MonthlyMicros(), ask.PerHour, ask.MaxRunning
		return limits
	}

	t.Run("200 an hour", func(t *testing.T) {
		f := newQuestionFixture(t, "HL1")
		for n := 1; n <= 200; n++ {
			require.NoError(t, f.tryAsk(n, "", limitsOf(f)), "question %d", n)
		}
		var refusal model.FoundryQuestionRefusal
		require.ErrorAs(t, f.tryAsk(201, "", limitsOf(f)), &refusal)
		assert.Equal(t, model.FoundryQuestionRefusal{Reason: "the workspace has asked 200 questions in the last hour; try again later"}, refusal)
		// One of them an hour old makes room for one.
		_, err := testDB.Exec(`UPDATE foundry_questions SET created_at=NOW(6) - INTERVAL 61 MINUTE WHERE id=?`, f.id(1))
		require.NoError(t, err)
		require.NoError(t, f.tryAsk(201, "", limitsOf(f)))
		require.ErrorAs(t, f.tryAsk(202, "", limitsOf(f)), &refusal)
	})

	t.Run("4 at once", func(t *testing.T) {
		f := newQuestionFixture(t, "HL2")
		for n := 1; n <= 5; n++ {
			require.NoError(t, f.tryAsk(n, "", limitsOf(f)))
		}
		for n := 1; n <= 4; n++ {
			q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(limitsOf(f)))
			require.NoError(t, err)
			require.NotNil(t, q, "question %d", n)
		}
		held, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(limitsOf(f)))
		require.NoError(t, err)
		assert.Nil(t, held)
		waiting := f.get(t, f.id(5))
		require.NotNil(t, waiting.Error)
		assert.Equal(t, "waiting: 4 of the workspace's questions are running, the most at once", *waiting.Error)
		require.NoError(t, f.db.SettleFoundryQuestion(ctx, f.id(1), "w1", answered(1000)))
		f.due(t, f.id(5))
		next, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(limitsOf(f)))
		require.NoError(t, err)
		require.NotNil(t, next)
		assert.Equal(t, f.id(5), next.ID)
	})
}

// Founder answers 4 of a workspace's messages at once, in threads of their
// own: a thread runs one.
func TestDefaultAgentTurnsAtOnce(t *testing.T) {
	ctx := context.Background()
	agent := config.Defaults().Foundry.Agent
	f := newAgentFixture(t, "hl")
	claim := f.claim()
	claim.Limits.CapMicros, claim.Limits.Running = agent.MonthlyMicros(), agent.MaxRunning
	for n := 1; n <= 5; n++ {
		require.NoError(t, f.send(n, 0))
	}
	var running []*model.FoundryAgentTurn
	for n := 1; n <= 4; n++ {
		turn, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
		require.NoError(t, err)
		require.NotNil(t, turn, "message %d", n)
		running = append(running, turn)
	}
	held, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
	require.NoError(t, err)
	assert.Nil(t, held)
	f.settle(t, running[0])
	_, err = testDB.Exec(`UPDATE foundry_agent_turns SET next_attempt_at=NOW(6) - INTERVAL 1 SECOND WHERE id=?`, f.turnID(5))
	require.NoError(t, err)
	next, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
	require.NoError(t, err)
	require.NotNil(t, next)
	assert.Equal(t, f.turnID(5), next.ID)
}

func TestDefaultSyncsAtOnce(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	workspaceID := id26("HL-WS")
	createWorkspace(t, workspaceID)
	for n := range 3 {
		require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26(fmt.Sprintf("HL-%d", n)), ConnectorID: id26(fmt.Sprintf("HL-C%d", n)), WorkspaceID: workspaceID}))
	}
	for n := range 3 {
		sync, err := db.ClaimConnectorSync(ctx, "w1", time.Minute, config.Defaults().Foundry.Sync.MaxRunningPerWorkspace)
		require.NoError(t, err)
		assert.Equal(t, n < 2, sync != nil, "sync %d", n+1)
	}
}

func TestDefaultDocumentCap(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "HLD")
	limit := model.FoundryDocumentCap{Max: config.Defaults().Foundry.Documents.MaxPerWorkspace, PendingSince: time.Now().Add(-time.Hour)}
	tx, err := testDB.Begin()
	require.NoError(t, err)
	for n := range 1999 {
		id := id26(fmt.Sprintf("HLD-%05d", n))
		_, err := tx.Exec(`INSERT INTO foundry_documents (id, workspace_id, set_id, name, media_type, size_bytes, sha256, client_token, status, s3_key, uploaded_at)
VALUES (?, ?, ?, ?, 'text/markdown', 1, SHA2(?, 256), ?, 'uploaded', ?, NOW(6))`, id, f.ontology.WorkspaceID, generalSetID(f.ontology.ID), id+".md", id, id, "k/"+id)
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit())
	_, existing, err := f.db.CreateFoundryDocument(ctx, foundryDocument(f.ontology, "2000th"), limit)
	require.NoError(t, err)
	assert.False(t, existing)
	_, _, err = f.db.CreateFoundryDocument(ctx, foundryDocument(f.ontology, "2001st"), limit)
	assert.ErrorIs(t, err, store.ErrLimitExceeded)
}

func TestDefaultAgentRunsADay(t *testing.T) {
	ctx := context.Background()
	f := newAutomationFixture(t, "hl")
	f.active(t, 0, "manual", nil)
	limits := model.FoundryAutomationLimits{RunsPerDay: config.Defaults().Foundry.Automations.RunsPerDay}
	tx, err := testDB.Begin()
	require.NoError(t, err)
	for n := range 1999 {
		_, err := tx.Exec(`INSERT INTO foundry_automation_runs (id, automation_id, workspace_id, owner_user_id, spec, spec_revision, trigger_key, trigger_event, status, finished_at)
VALUES (?, ?, ?, ?, '{}', 1, ?, '{}', 'succeeded', NOW(6))`, id26(fmt.Sprintf("HLR-%05d", n)), f.id(0), f.workspaceID, automationOwner, fmt.Sprint("seed:", n))
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit())
	_, err = f.db.RunFoundryAutomationNow(ctx, f.run(1, 0, "manual:2000"), "start", nil, limits)
	require.NoError(t, err)
	_, err = f.db.CancelFoundryAutomationRun(ctx, f.workspaceID, f.runID(1), model.FoundryAutomationActor{UserID: automationOwner})
	require.NoError(t, err)
	_, err = f.db.RunFoundryAutomationNow(ctx, f.run(2, 0, "manual:2001"), "start", nil, limits)
	automationRefused(t, err, model.FoundryAutomationRunsPerDay)
}
