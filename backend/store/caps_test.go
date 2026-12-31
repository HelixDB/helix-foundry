package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// With no cap (model.NoCap) nothing a workspace asks for is refused or held
// back for how much of it there was, or what it spent, while what was spent
// is still counted and how much runs at once still holds. Each cap's own edge
// is its feature's test.

func TestFoundryQuestionsWithNoCap(t *testing.T) {
	ctx := context.Background()
	uncapped := func(f questionFixture) model.FoundryQuestionLimits {
		l := f.limits()
		l.CapMicros, l.PerHour, l.GranteePerHour, l.GranteeCapMicros = model.NoCap, model.NoCap, model.NoCap, model.NoCap
		return l
	}

	t.Run("asks past any hour and any month", func(t *testing.T) {
		f := newQuestionFixture(t, "NC1")
		for n := range 100 {
			require.NoError(t, f.tryAsk(n, "", uncapped(f)), "question %d", n)
		}
		_, err := testDB.Exec(`UPDATE foundry_questions SET status='answered', finished_at=NOW(6), charged_at=NOW(6), usd_micros=? WHERE workspace_id=?`,
			int64(1_000_000_000_000), f.workspaceID)
		require.NoError(t, err)
		require.NoError(t, f.tryAsk(100, "", uncapped(f)), "$100,000,000 spent")
		for n := 101; n < 111; n++ {
			require.NoError(t, f.db.CreateFoundryQuestion(ctx, &model.FoundryQuestion{
				ID: f.id(n), WorkspaceID: f.workspaceID, OntologyID: f.ontologyID, LoadID: id26("FL-" + f.tag), VersionID: id26("FV-" + f.tag),
				ThreadID: f.id(n), Question: "how many?", MaxUSDMicros: questionCap,
				Grantee: &access.Principal{Kind: access.PrincipalUser, ID: "user-grantee-nc1"},
			}, uncapped(f)), "a grantee's question %d", n)
		}
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(uncapped(f)))
		require.NoError(t, err)
		require.NotNil(t, q, "and claims it")
		assert.Equal(t, f.id(100), q.ID)

		// The same questions under a cap are refused.
		var refusal model.FoundryQuestionRefusal
		require.ErrorAs(t, f.tryAsk(200, "", f.limits()), &refusal)
	})

	t.Run("still reserves and settles what each spends, and still holds past those running", func(t *testing.T) {
		f := newQuestionFixture(t, "NC2")
		limits := uncapped(f)
		limits.Running = 1
		require.NoError(t, f.tryAsk(1, "", limits))
		require.NoError(t, f.tryAsk(2, "", limits))
		q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(limits))
		require.NoError(t, err)
		require.NotNil(t, q)
		assert.EqualValues(t, questionCap, q.ReservedMicros)
		held, err := f.db.ClaimFoundryQuestion(ctx, "w2", f.claim(limits))
		require.NoError(t, err)
		assert.Nil(t, held)
		waiting := f.get(t, f.id(2))
		require.NotNil(t, waiting.Error)
		assert.Equal(t, "waiting: 1 of the workspace's questions are running, the most at once", *waiting.Error)

		require.NoError(t, f.db.SettleFoundryQuestion(ctx, q.ID, "w1", answered(120_000)))
		spent, err := f.db.SumFoundryQuestionSpend(ctx, f.workspaceID, limits.Since)
		require.NoError(t, err)
		assert.EqualValues(t, 120_000, spent.SpentMicros)
		assert.Zero(t, spent.ReservedMicros)
		f.due(t, f.id(2))
		next, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(limits))
		require.NoError(t, err)
		require.NotNil(t, next)
	})

	t.Run("two workers claiming at once take a question each", func(t *testing.T) {
		f := newQuestionFixture(t, "NC3")
		require.NoError(t, f.tryAsk(1, "", uncapped(f)))
		require.NoError(t, f.tryAsk(2, "", uncapped(f)))
		claimed, errs := make([]*model.FoundryQuestion, 2), make([]error, 2)
		var wg sync.WaitGroup
		for i := range claimed {
			wg.Go(func() {
				claimed[i], errs[i] = f.db.ClaimFoundryQuestion(ctx, fmt.Sprintf("w%d", i), f.claim(uncapped(f)))
			})
		}
		wg.Wait()
		for i := range claimed {
			require.NoError(t, errs[i])
			require.NotNil(t, claimed[i])
		}
		assert.NotEqual(t, claimed[0].ID, claimed[1].ID)
	})

	t.Run("a count nobody set is an error, not no cap", func(t *testing.T) {
		f := newQuestionFixture(t, "NC4")
		unset := f.limits()
		unset.PerHour = 0
		require.Error(t, f.tryAsk(1, "", unset))
	})

	t.Run("a month of 0 spends nothing", func(t *testing.T) {
		f := newQuestionFixture(t, "NC5")
		nothing := f.limits()
		nothing.CapMicros = 0
		var refusal model.FoundryQuestionRefusal
		require.ErrorAs(t, f.tryAsk(1, "", nothing), &refusal)
		assert.True(t, refusal.Budget)
		// One asked before the month was set to 0 ends, never runs.
		require.NoError(t, f.tryAsk(1, "", f.limits()))
		claimed, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(nothing))
		require.NoError(t, err)
		assert.Nil(t, claimed)
	})
}

func TestFoundryAgentTurnsWithNoCap(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "nocap")
	limits := f.limits()
	limits.CapMicros, limits.PerHour = model.NoCap, model.NoCap
	send := func(n int) error {
		return f.db.CreateFoundryAgentTurn(ctx, &model.FoundryAgentTurn{ID: f.turnID(n), WorkspaceID: f.workspaceID, ThreadID: f.threadID(n), Principal: agentPerson,
			Kind: model.FoundryAgentTurnMessage, Input: "hello", MaxUSDMicros: 500_000},
			&model.FoundryAgentThread{ID: f.threadID(n), WorkspaceID: f.workspaceID, Principal: agentPerson, Title: "hello", Runtime: model.FoundryAgentRuntimeAPI}, limits, nil)
	}
	for n := range 60 {
		require.NoError(t, send(n), "message %d", n)
	}
	// Both pools, people's and agents', spent far past any month.
	_, err := testDB.Exec(`UPDATE foundry_agent_turns SET status='done', finished_at=NOW(6), charged_at=NOW(6), usd_micros=? WHERE workspace_id=?`,
		int64(1_000_000_000_000), f.workspaceID)
	require.NoError(t, err)
	require.NoError(t, send(60))
	assert.Equal(t, model.FoundryAgentPerHour, refusal(t, f.send(61, 0)), "the same hour under a cap")

	claim := f.claim()
	claim.Limits, claim.Automations = limits, model.FoundryAgentLimits{Since: limits.Since, CapMicros: model.NoCap, Running: 1}
	turn, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
	require.NoError(t, err)
	require.NotNil(t, turn)
	assert.Equal(t, f.turnID(60), turn.ID)
	assert.EqualValues(t, 500_000, turn.ReservedMicros)
	f.settle(t, turn)

	// An agent's steps draw on their own pool, as uncapped.
	runID := id26("NOCAPRUN")
	_, err = testDB.Exec(`INSERT INTO foundry_automation_runs (id, automation_id, workspace_id, owner_user_id, spec, spec_revision, trigger_key, trigger_event,
  status, lease_owner, lease_until) VALUES (?, ?, ?, ?, '{}', 1, 'manual:x', '{}', 'running', 'w1', NOW(6) + INTERVAL 1 HOUR)`,
		runID, id26("NOCAPAUTO"), f.workspaceID, agentUser)
	require.NoError(t, err)
	for i, node := range []string{"ask", "ask2"} {
		thread := &model.FoundryAgentThread{ID: id26("NOCAPTHREAD" + node), WorkspaceID: f.workspaceID, Principal: agentPerson, Kind: model.FoundryAgentThreadAutomation,
			Title: "Weekly", Runtime: model.FoundryAgentRuntimeAPI}
		step := &model.FoundryAgentTurn{ID: id26("NOCAPTURN" + node), WorkspaceID: f.workspaceID, ThreadID: thread.ID, Principal: agentPerson,
			Kind: model.FoundryAgentTurnAutomation, Input: "Look", MaxUSDMicros: 500_000, AutomationRunID: &runID, AutomationNodeID: &node}
		require.NoError(t, f.db.StartFoundryAutomationAssistant(ctx, runID, "w1", node, thread, step))
		claimed, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
		require.NoError(t, err)
		if i == 0 {
			require.NotNil(t, claimed)
			assert.Equal(t, step.ID, claimed.ID)
			_, err = testDB.Exec(`UPDATE foundry_agent_turns SET usd_micros=? WHERE id=?`, int64(1_000_000_000_000), step.ID)
			require.NoError(t, err)
			continue
		}
		require.Nil(t, claimed, "one at once still holds the second")
		f.settle(t, &model.FoundryAgentTurn{ID: id26("NOCAPTURN" + "ask")})
		_, err = testDB.Exec(`UPDATE foundry_agent_turns SET next_attempt_at=NOW(6) - INTERVAL 1 SECOND WHERE id=?`, step.ID)
		require.NoError(t, err)
		claimed, err = f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
		require.NoError(t, err)
		require.NotNil(t, claimed, "and lets it go once the first ended, whatever that spent")
	}
}

// A month of 0 is a month nothing is spent in: a message is refused, and one
// sent before ends without running.
func TestFoundryAgentTurnsInAMonthOfNothing(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "nothing")
	claim := f.claim()
	claim.Limits.CapMicros, claim.Automations.CapMicros = 0, 0
	require.NoError(t, f.send(1, 0))
	turn, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", claim)
	require.NoError(t, err)
	assert.Nil(t, turn)
	assert.Equal(t, model.FoundryAgentTurnFailed, f.status(t, 1))
	limits := f.limits()
	limits.CapMicros = 0
	assert.Equal(t, model.FoundryAgentBudget, refusal(t, f.sendAs(agentPerson, 2, 0, limits)))
}

func TestFoundryAutomationsWithNoCap(t *testing.T) {
	ctx := context.Background()
	f := newAutomationFixture(t, "nocap")
	for n := range 60 {
		require.NoError(t, f.db.CreateFoundryAutomation(ctx, &model.FoundryAutomation{ID: f.id(n), WorkspaceID: f.workspaceID, OwnerUserID: automationOwner,
			Name: "Agent", Spec: json.RawMessage(automationSpec), TriggerKind: "manual"}, model.NoCap), "agent %d", n)
	}
	automationRefused(t, f.db.CreateFoundryAutomation(ctx, &model.FoundryAutomation{ID: f.id(60), WorkspaceID: f.workspaceID, OwnerUserID: automationOwner,
		Name: "Agent", Spec: json.RawMessage(automationSpec), TriggerKind: "manual"}, 60), model.FoundryAutomationLimit)

	first, err := f.db.GetFoundryAutomation(ctx, f.workspaceID, f.id(0))
	require.NoError(t, err)
	_, err = f.db.ApproveFoundryAutomation(ctx, f.workspaceID, first.ID, automationOwner, first.Revision, nil)
	require.NoError(t, err)
	uncapped := model.FoundryAutomationLimits{RunsPerDay: model.NoCap}
	for n := range 10 {
		run, err := f.db.RunFoundryAutomationNow(ctx, f.run(n, 0, fmt.Sprintf("manual:%d", n)), "start", nil, uncapped)
		require.NoError(t, err, "run %d", n)
		_, err = f.db.RunFoundryAutomationNow(ctx, f.run(100+n, 0, fmt.Sprintf("manual:busy-%d", n)), "start", nil, uncapped)
		automationRefused(t, err, model.FoundryAutomationBusy)
		_, err = f.db.CancelFoundryAutomationRun(ctx, f.workspaceID, run.ID, model.FoundryAutomationActor{UserID: automationOwner})
		require.NoError(t, err)
	}
	_, err = f.db.RunFoundryAutomationNow(ctx, f.run(50, 0, "manual:capped"), "start", nil, model.FoundryAutomationLimits{RunsPerDay: 10})
	automationRefused(t, err, model.FoundryAutomationRunsPerDay)
}

func TestFoundryCompanyResearchWithNoCap(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	ws := id26("CW-nocap")
	createWorkspace(t, ws)
	uncapped := researchLimits()
	uncapped.PerUserPerHour, uncapped.MonthlyMicros = model.NoCap, model.NoCap
	for n := range 30 {
		row := researchRow(100+n, ws, "user-nocap", model.FoundryCompanyResearchOfSite)
		require.NoError(t, db.StartFoundryCompanyResearch(ctx, row, uncapped), "call %d", n)
		require.NoError(t, db.FinishFoundryCompanyResearch(ctx, ws, row.ID, nil, spend(5_000_000)))
	}
	require.NoError(t, db.CheckFoundryCompanyResearchHour(ctx, "user-nocap", model.NoCap))
	require.NoError(t, db.CheckFoundryCompanyResearchHour(ctx, "user-nocap", 31))
	require.ErrorIs(t, db.CheckFoundryCompanyResearchHour(ctx, "user-nocap", 30), store.ErrLimitExceeded)
	hourly := uncapped
	hourly.PerUserPerHour = 30
	require.ErrorIs(t, db.StartFoundryCompanyResearch(ctx, researchRow(140, ws, "user-nocap", model.FoundryCompanyResearchGoal), hourly), store.ErrLimitExceeded)
	monthly := uncapped
	monthly.MonthlyMicros = 150_099_999
	require.ErrorIs(t, db.StartFoundryCompanyResearch(ctx, researchRow(140, ws, "user-nocap", model.FoundryCompanyResearchGoal), monthly), store.ErrBudgetSpent,
		"$150 spent and a $0.10 worst case are a millionth past it")
	monthly.MonthlyMicros++
	require.NoError(t, db.StartFoundryCompanyResearch(ctx, researchRow(140, ws, "user-nocap", model.FoundryCompanyResearchGoal), monthly), "exactly at it")
	unset := uncapped
	unset.MonthlyMicros = 0
	require.Error(t, db.StartFoundryCompanyResearch(ctx, researchRow(141, ws, "user-nocap", model.FoundryCompanyResearchGoal), unset))
}

func TestFoundryDocumentsWithNoCap(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "NCD")
	ws := f.ontology.WorkspaceID
	uncapped := model.FoundryDocumentCap{Max: model.NoCap, PendingSince: time.Unix(0, 0)}
	for n := range 250 {
		_, existing, err := f.db.CreateFoundryDocument(ctx, foundryDocument(f.ontology, fmt.Sprintf("nc%03dx", n)), uncapped)
		require.NoError(t, err, "upload %d", n)
		require.False(t, existing)
	}
	_, _, err := f.db.CreateFoundryDocument(ctx, foundryDocument(f.ontology, "nc-past"), model.FoundryDocumentCap{Max: 250, PendingSince: time.Unix(0, 0)})
	require.ErrorIs(t, err, store.ErrLimitExceeded)

	// Deep reads: a month of any spend takes another scan, whose spend counts.
	first, second := f.scannedPDF(t, "ncd-first", 20), f.scannedPDF(t, "ncd-second", 20)
	_, err = f.db.RequestFoundryDeepRead(ctx, ws, first, "user-ada", deepBudget(model.NoCap))
	require.NoError(t, err)
	_, err = testDB.Exec(`UPDATE foundry_document_reads SET usd_micros=? WHERE document_id=? AND mode='deep'`, int64(1_000_000_000_000), first)
	require.NoError(t, err)
	_, err = f.db.RequestFoundryDeepRead(ctx, ws, second, "user-ada", deepBudget(10_000_000))
	require.ErrorIs(t, err, store.ErrLimitExceeded)
	_, err = f.db.RequestFoundryDeepRead(ctx, ws, second, "user-ada", deepBudget(model.NoCap))
	require.NoError(t, err)
	spent, err := f.db.SumFoundryDeepReadSpend(ctx, ws, deepBudget(model.NoCap))
	require.NoError(t, err)
	assert.EqualValues(t, 1_000_000_000_000, spent.SpentMicros)
}

// What hosted holds to a constant (config.Host.Hold) an install doesn't:
// each past its hosted number.
func TestFoundryConstantsWithNoCap(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "NCK")
	ws := f.ontology.WorkspaceID
	for n := range 25 {
		require.NoError(t, f.db.CreateFoundryDocumentSet(ctx, f.documentSet(fmt.Sprintf("NCK%02dx", n)), model.NoCap), "set %d", n)
	}
	require.ErrorIs(t, f.db.CreateFoundryDocumentSet(ctx, f.documentSet("NCK-over"), 25), store.ErrLimitExceeded)

	for n := range 25 {
		d := newDashboard(ws, 1000+n, dashAda)
		require.NoError(t, f.db.CreateFoundryDashboard(ctx, d, model.NoCap), "dashboard %d", n)
		require.NoError(t, f.db.SetFoundryDashboardPinned(ctx, ws, d.ID, dashAda, 1, true, model.NoCap), "pin %d", n)
	}
	assert.Equal(t, model.FoundryDashboardLimit, dashboardRefusal(t, f.db.CreateFoundryDashboard(ctx, newDashboard(ws, 1025, dashAda), 25)))

	for n := range 55 {
		_, err := f.db.CreateFoundryAgentThreadGroup(ctx, &model.FoundryAgentThreadGroup{ID: id26(fmt.Sprintf("NCKG-%02dx", n)), WorkspaceID: ws,
			UserID: dashAda, Name: fmt.Sprintf("Group %d", n)}, model.NoCap)
		require.NoError(t, err, "group %d", n)
	}
	_, err := f.db.CreateFoundryAgentThreadGroup(ctx, &model.FoundryAgentThreadGroup{ID: id26("NCKG-over"), WorkspaceID: ws, UserID: dashAda, Name: "Over"}, 55)
	require.ErrorIs(t, err, store.ErrLimitExceeded)

	for n := range 25 {
		_, err := f.db.QueueFoundryAutomationSuggestions(ctx, ws, f.ontology.ID, id26(fmt.Sprintf("NCKV-%02dx", n)), nil, model.NoCap, time.Hour)
		require.NoError(t, err, "suggestions %d", n)
	}
	_, err = f.db.QueueFoundryAutomationSuggestions(ctx, ws, f.ontology.ID, id26("NCKV-over"), nil, 25, time.Hour)
	require.ErrorIs(t, err, store.ErrLimitExceeded)
}

func TestFoundryGenerationsAndAISavesWithNoCap(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	ws := id26("NCG-WS")
	for n := range 15 {
		o := sampleOntology(t, db, ws, fmt.Sprintf("NCG-%02d", n))
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, &model.OntologyGeneration{ID: id26(fmt.Sprintf("NCG-%02d", n)), WorkspaceID: ws, OntologyID: o.ID},
			model.NoCap), "draft %d", n)
	}
	last := sampleOntology(t, db, ws, "NCG-last")
	require.ErrorIs(t, db.EnqueueOntologyGeneration(ctx, &model.OntologyGeneration{ID: id26("NCG-last"), WorkspaceID: ws, OntologyID: last.ID}, 15), store.ErrLimitExceeded)

	aiWS := aiWorkspace(t, db, "NC")
	save := func(n int) *model.FoundryAIConfig {
		return &model.FoundryAIConfig{ID: id26(fmt.Sprintf("AINC-%03d", n)), WorkspaceID: aiWS, Kind: "anthropic", Settings: json.RawMessage(`{}`), CreatedBy: "u"}
	}
	for n := range 130 {
		require.NoError(t, db.CreateFoundryAIConfig(ctx, save(n), model.NoCap), "save %d", n)
	}
	require.ErrorIs(t, db.CreateFoundryAIConfig(ctx, save(130), 130), store.ErrLimitExceeded)
}

// Work no person started, held back at a month's end by a cap, is queued with
// none: an install's automatic extracts and refreshes never stop.
func TestFoundryAutomaticExtractWithNoCap(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		cap  model.Cap
		want model.FoundryDocumentReadOutcome
	}{{model.NoCap, model.FoundryDocumentReadQueued}, {50_000_000, model.FoundryDocumentReadNoBudget}} {
		f := newFoundryFixture(t, fmt.Sprintf("NCE%d", tc.cap))
		load := f.load(t, "L1")
		f.loaded(t, "w1")
		_, err := testDB.ExecContext(ctx, `UPDATE foundry_load_jobs SET usd_micros=? WHERE id=?`, int64(1_000_000_000_000), load)
		require.NoError(t, err)
		f.created(t, foundryDocument(f.ontology, "a"))
		fan := f.fan("a")
		fan.Budget, fan.RequestedByUserID = model.FoundryGraphBudget{Since: time.Now().Add(-time.Hour), CapMicros: tc.cap, ReserveMicros: 10_000_000}, nil
		_, reads, err := f.db.CompleteFoundryDocumentUpload(ctx, f.ontology.WorkspaceID, id26("FD-a"), fan)
		require.NoError(t, err)
		assert.Equal(t, []model.FoundryDocumentRead{{OntologyID: f.ontology.ID, Outcome: tc.want}}, reads)
	}
}
