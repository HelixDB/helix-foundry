package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// begun is run n of automation, claimed by w1.
func (f automationFixture) begun(t *testing.T, n, automation int) *model.FoundryAutomationRun {
	t.Helper()
	ctx := context.Background()
	_, err := f.db.RunFoundryAutomationNow(ctx, f.run(n, automation, fmt.Sprint("manual:", n)), "start", nil, model.FoundryAutomationLimits{RunsPerDay: 100})
	require.NoError(t, err)
	run, err := f.db.ClaimFoundryAutomationRun(ctx, "w1", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, run)
	require.Equal(t, f.runID(n), run.ID)
	return run
}

// turnID is the turn asks gives run's step node.
func (automationFixture) turnID(run *model.FoundryAutomationRun, node string) string {
	return id26("TU" + node + run.ID[:18])
}

// asks starts run's Founder step node as w1 does, in a thread of its own, and
// returns its turn.
func (f automationFixture) asks(run *model.FoundryAutomationRun, node string) (*model.FoundryAgentTurn, error) {
	thread := &model.FoundryAgentThread{ID: id26("TH" + node + run.ID[:18]), WorkspaceID: f.workspaceID, Principal: model.AgentPerson{UserID: automationOwner},
		Kind: model.FoundryAgentThreadAutomation, Title: "Step", Runtime: model.FoundryAgentRuntimeAPI}
	turn := &model.FoundryAgentTurn{ID: f.turnID(run, node), WorkspaceID: f.workspaceID, ThreadID: thread.ID, Principal: thread.Principal,
		Kind: model.FoundryAgentTurnAutomation, Input: "Look", MaxUSDMicros: 500_000, AutomationRunID: &run.ID, AutomationNodeID: &node}
	return turn, f.db.StartFoundryAutomationAssistant(context.Background(), run.ID, "w1", node, thread, turn)
}

// steps are run's, by id.
func (f automationFixture) steps(t *testing.T, runID string) map[string]*model.FoundryAutomationRunNode {
	t.Helper()
	nodes, err := f.db.ListFoundryAutomationRunNodes(context.Background(), runID)
	require.NoError(t, err)
	out := map[string]*model.FoundryAutomationRunNode{}
	for _, n := range nodes {
		out[n.NodeID] = n
	}
	return out
}

// turn is what became of a turn.
func (f automationFixture) turn(t *testing.T, id string) *model.FoundryAgentTurn {
	t.Helper()
	turn, err := f.db.GetFoundryAgentTurn(context.Background(), f.workspaceID, id)
	require.NoError(t, err)
	return turn
}

// A run may wait for hours on one step, looking again and again. Each look
// that got as far as waiting says the ones that failed before it were
// passing: they count toward no end.
func TestFoundryAutomationRunOutlivesPassingFailures(t *testing.T) {
	ctx := context.Background()
	f := newAutomationFixture(t, "waits")
	f.active(t, 1, "manual", nil)
	run := f.begun(t, 1, 1)
	due := func() time.Time { return time.Now().Add(-time.Second) }
	claim := func() {
		t.Helper()
		var err error
		run, err = f.db.ClaimFoundryAutomationRun(ctx, "w1", time.Minute)
		require.NoError(t, err)
		require.NotNil(t, run)
	}
	for hour := range 5 {
		require.Equal(t, 1, run.Attempts, "hour %d", hour)
		require.NoError(t, f.db.RetryFoundryAutomationRun(ctx, run.ID, "w1", due(), "the store was busy"))
		claim()
		require.Equal(t, 2, run.Attempts, "a retry counts its attempt")
		require.NoError(t, f.db.YieldFoundryAutomationRun(ctx, run.ID, "w1", due(), ""))
		claim()
	}
}

// automationEnds are the ways a person ends run, automation 1's live one.
func automationEnds(f automationFixture) map[string]func(ctx context.Context, runID string) error {
	owner := model.FoundryAutomationActor{UserID: automationOwner}
	return map[string]func(ctx context.Context, runID string) error{
		"cancelled": func(ctx context.Context, runID string) error {
			_, err := f.db.CancelFoundryAutomationRun(ctx, f.workspaceID, runID, owner)
			return err
		},
		"its agent deleted": func(ctx context.Context, _ string) error {
			return f.db.DeleteFoundryAutomation(ctx, f.workspaceID, f.id(1), owner)
		},
		"its workspace deleted": func(ctx context.Context, _ string) error {
			return f.db.WithTx(ctx, func(tx store.Store) error { return tx.CancelWorkspaceFoundryWork(ctx, f.workspaceID) })
		},
	}
}

// busyAutomations are two workspaces of three agents each, every one with a
// live run waiting on a turn, and a history of ended runs, as MySQL plans
// their reads by. It returns the first one's runs, then the other's.
func busyAutomations(t *testing.T) (mine, others automationFixture, runs, othersRuns []*model.FoundryAutomationRun) {
	t.Helper()
	mine = newAutomationFixture(t, "mine")
	others = automationFixture{db: mine.db, workspaceID: id26("UWS-others"), tag: "others"}
	createWorkspace(t, others.workspaceID)
	begin := func(f automationFixture) (out []*model.FoundryAutomationRun) {
		for n := 1; n <= 3; n++ {
			f.active(t, n, "manual", nil)
			run := f.begun(t, n, n)
			_, err := f.asks(run, "ask")
			require.NoError(t, err)
			out = append(out, run)
		}
		f.endedRuns(t, f.id(1), 300, time.Now().Add(-48*time.Hour).UTC(), "E")
		return out
	}
	runs, othersRuns = begin(mine), begin(others)
	_, err := testDB.Exec(`ANALYZE TABLE foundry_automations, foundry_automation_runs, foundry_automation_run_nodes, foundry_agent_turns`)
	require.NoError(t, err)
	return mine, others, runs, othersRuns
}

// However a run ends, it ends its own turns and waits for no one else's
// work: another workspace's agents, runs, steps and turns may all be held.
func TestFoundryAutomationEndsLeaveOthersAlone(t *testing.T) {
	for name := range automationEnds(automationFixture{}) {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			f, others, runs, othersRuns := busyAutomations(t)
			writing, err := testDB.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = writing.Rollback() }()
			for n, run := range othersRuns {
				for where, id := range map[string]string{"foundry_automations WHERE id": others.id(n + 1), "foundry_automation_runs WHERE id": run.ID,
					"foundry_automation_run_nodes WHERE run_id": run.ID, "foundry_agent_turns WHERE id": others.turnID(run, "ask")} {
					_, err = writing.ExecContext(ctx, `SELECT 1 FROM `+where+`=? FOR UPDATE`, id)
					require.NoError(t, err)
				}
			}

			require.NoError(t, automationEnds(f)[name](ctx, runs[0].ID), "it waited for another workspace's work")
			assert.Equal(t, model.FoundryAgentTurnCancelled, f.turn(t, f.turnID(runs[0], "ask")).Status)
		})
	}
}

// While a workspace's deletion is still open, in its host's transaction,
// other workspaces run, step through and cancel their agents' runs.
func TestFoundryWorkspaceDeletionHoldsNoOneElseUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f, others, _, othersRuns := busyAutomations(t)
	others.active(t, 4, "manual", nil)
	deleting, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = deleting.Rollback() }()
	require.NoError(t, store.InTx(deleting, hostWorkspaces{}).CancelWorkspaceFoundryWork(ctx, f.workspaceID))

	_, err = others.db.RunFoundryAutomationNow(ctx, others.run(4, 4, "manual:4"), "start", nil, model.FoundryAutomationLimits{RunsPerDay: 100})
	require.NoError(t, err, "Run now waited")
	require.NoError(t, others.db.StartFoundryAutomationNode(ctx, othersRuns[1].ID, "w1", "acts", model.FoundryAutomationNodeExecuting), "a step's start waited")
	require.NoError(t, automationEnds(others)["cancelled"](ctx, othersRuns[0].ID), "a cancel waited")
	require.NoError(t, others.db.FinishFoundryAutomationRun(ctx, othersRuns[2].ID, "w1", model.FoundryAutomationRunEnd{Status: model.FoundryAutomationRunFailed,
		Error: "It failed.", Backoff: time.Minute, PauseAfter: 3, Answer: "The run failed."}), "a run's end waited")
}

// However a person ends a run, the steps it was running end with it, and an
// action whose call was in flight says it may have taken effect.
func TestFoundryAutomationEndsEndTheSteps(t *testing.T) {
	for name, why := range map[string]string{"cancelled": "The run was cancelled.", "its agent deleted": "The agent was deleted.",
		"its workspace deleted": "The workspace was deleted."} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			f := newAutomationFixture(t, "steps")
			f.active(t, 1, "manual", nil)
			run := f.begun(t, 1, 1)
			turn, err := f.asks(run, "ask")
			require.NoError(t, err)
			require.NoError(t, f.db.StartFoundryAutomationNode(ctx, run.ID, "w1", "acts", model.FoundryAutomationNodeExecuting))
			// Deleting an agent goes on to delete its runs, their threads first:
			// holding the thread keeps the run to be read as it ended.
			held, err := testDB.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = held.Rollback() }()
			_, err = held.ExecContext(ctx, `SELECT id FROM foundry_agent_threads WHERE id=? FOR UPDATE`, turn.ThreadID)
			require.NoError(t, err)
			ended := make(chan error, 1)
			go func() { ended <- automationEnds(f)[name](ctx, run.ID) }()
			require.Eventually(t, func() bool { return f.steps(t, run.ID)["ask"].FinishedAt != nil }, 10*time.Second, 10*time.Millisecond)

			steps := f.steps(t, run.ID)
			for id, want := range map[string]string{"ask": why, "acts": model.FoundryAutomationActionUnknown} {
				assert.Equal(t, model.FoundryAutomationNodeFailed, steps[id].Status, id)
				assert.NotNil(t, steps[id].FinishedAt, id)
				if assert.NotNil(t, steps[id].Error, id) {
					assert.Equal(t, want, *steps[id].Error, id)
				}
			}
			assert.Equal(t, model.FoundryAutomationNodeSucceeded, steps["start"].Status, "a step that ended stays as it did")
			require.NoError(t, held.Rollback())
			require.NoError(t, <-ended)
		})
	}
}

// A cancel that waited behind the write that started a step cancels what that
// write started: it acts on what is there once it holds the run, not on what
// was when it asked.
func TestFoundryAutomationCancelBehindAStepsStart(t *testing.T) {
	ctx := context.Background()
	f := newAutomationFixture(t, "behind")
	f.active(t, 1, "manual", nil)
	run := f.begun(t, 1, 1)
	// The start holds the run, and waits to insert its turn for another with
	// that id, never committed.
	turnID := f.turnID(run, "ask")
	held, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = held.Rollback() }()
	_, err = held.ExecContext(ctx, `INSERT INTO foundry_agent_turns (id, workspace_id, thread_id, user_id, runtime, kind, input, status, max_usd_micros)
VALUES (?, ?, 'other', 'u', 'api', 'message', 'x', 'queued', 1)`, turnID, f.workspaceID)
	require.NoError(t, err)
	var ended atomic.Int32
	started, cancelled := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := f.asks(run, "ask")
		ended.Add(1)
		started <- err
	}()
	waitsOnLock(t, "foundry_agent_turns", func() bool { return ended.Load() > 0 })
	go func() {
		err := automationEnds(f)["cancelled"](ctx, run.ID)
		ended.Add(1)
		cancelled <- err
	}()
	waitsOnLock(t, "foundry_automation_runs", func() bool { return ended.Load() > 0 })
	require.NoError(t, held.Rollback())
	require.NoError(t, <-started)
	require.NoError(t, <-cancelled)
	assert.Equal(t, model.FoundryAgentTurnCancelled, f.turn(t, turnID).Status)
	assert.Equal(t, model.FoundryAutomationNodeFailed, f.steps(t, run.ID)["ask"].Status)
}

// failsByItself ends two runs as the worker ends one that can't go on (its
// owner lost access, its attempts ran out), each waiting on a running turn:
// it leaves nothing of its own going, as a cancel does.
func failsByItself(t *testing.T, f automationFixture) {
	t.Helper()
	ctx := context.Background()
	a := agentFixture(f)
	claimed := func() *model.FoundryAgentTurn {
		t.Helper()
		turn, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", a.claim())
		require.NoError(t, err)
		require.NotNil(t, turn)
		return turn
	}
	for n, end := range []model.FoundryAutomationRunEnd{
		{Status: model.FoundryAutomationRunFailed, Error: "Its owner can no longer act in this workspace, so it paused.", LostAccess: true},
		{Status: model.FoundryAutomationRunFailed, Error: "The run couldn't go on after 3 attempts.", Backoff: time.Minute},
	} {
		end.PauseAfter, end.Answer = 3, "The run failed."
		f.active(t, n+1, "manual", nil)
		run := f.begun(t, n+1, n+1)
		done, err := f.asks(run, "done")
		require.NoError(t, err)
		a.settle(t, claimed())
		require.NoError(t, f.db.EndFoundryAutomationNode(ctx, run.ID, "w1", "done", model.FoundryAutomationNodeEnd{Status: model.FoundryAutomationNodeSucceeded,
			Output: []byte(`{}`), USDMicros: 1000}))
		waits, err := f.asks(run, "waits")
		require.NoError(t, err)
		assert.Positive(t, claimed().ReservedMicros, "its worker calls the model")
		runningSpend(t, f.db, run.WorkspaceID, waits.ID, model.AIWorkAgentStep, 30_000)
		require.NoError(t, f.db.StartFoundryAutomationNode(ctx, run.ID, "w1", "acts", model.FoundryAutomationNodeExecuting))

		require.NoError(t, f.db.FinishFoundryAutomationRun(ctx, run.ID, "w1", end))
		assert.Equal(t, model.FoundryAgentTurnDone, f.turn(t, done.ID).Status, "a turn that ended stays as it did")
		ended := f.turn(t, waits.ID)
		assert.Equal(t, model.FoundryAgentTurnCancelled, ended.Status)
		assert.Zero(t, ended.ReservedMicros)
		assert.EqualValues(t, 30_000, ended.Spend.USDMicros, "what it reported")
		steps := f.steps(t, run.ID)
		assert.Equal(t, model.FoundryAutomationNodeSucceeded, steps["done"].Status)
		for id, why := range map[string]string{"waits": "The run ended before this step did.", "acts": model.FoundryAutomationActionUnknown} {
			assert.Equal(t, model.FoundryAutomationNodeFailed, steps[id].Status, id)
			if assert.NotNil(t, steps[id].Error, id) {
				assert.Equal(t, why, *steps[id].Error, id)
			}
			assert.NotNil(t, steps[id].FinishedAt, id)
		}
	}
}

func TestFoundryAutomationFailureEndsWhatItWaitedOn(t *testing.T) {
	failsByItself(t, newAutomationFixture(t, "failed"))
}

// Deleting a workspace takes its agents' locks in the order every other write
// does: an agent before its run, a run before an ontology. Waiting for an
// agent a run's end holds, it holds neither the run that end goes on to lock,
// nor an ontology, nor the agent's place in an index, which that end moves.
func TestFoundryWorkspaceDeletionLocksAgentsFirst(t *testing.T) {
	ctx := context.Background()
	f := newAutomationFixture(t, "order")
	for n := 1; n <= 3; n++ {
		f.active(t, n, "manual", nil)
	}
	// Agents enough that MySQL would lock the workspace's by the index of its list.
	var values []string
	var args []any
	for n := range 300 {
		values = append(values, `(?, ?, ?, 'Other', '', '{}', 'manual', 'needs_approval')`)
		args = append(args, id26(fmt.Sprintf("OTHER%03d", n)), id26(fmt.Sprintf("OTHERWS%03d", n)), automationOther)
	}
	_, err := testDB.Exec(`INSERT INTO foundry_automations (id, workspace_id, owner_user_id, name, description, spec, trigger_kind, status) VALUES `+
		strings.Join(values, ", "), args...)
	require.NoError(t, err)
	_, err = testDB.Exec(`ANALYZE TABLE foundry_automations`)
	require.NoError(t, err)
	run := f.begun(t, 1, 1)
	ontologyID := id26("O-order")
	_, err = testDB.Exec(`INSERT INTO foundry_ontologies (id, workspace_id, name, project_id, tenant_id, client_token, live_key)
VALUES (?, ?, 'Orders', 'p', 't', 'made', 1)`, ontologyID, f.workspaceID)
	require.NoError(t, err)
	end, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = end.Rollback() }()
	var id string
	require.NoError(t, end.QueryRow(`SELECT id FROM foundry_automations WHERE id=? FOR UPDATE`, f.id(1)).Scan(&id))
	var ended atomic.Bool
	deleted := make(chan error, 1)
	go func() {
		err := automationEnds(f)["its workspace deleted"](ctx, run.ID)
		ended.Store(true)
		deleted <- err
	}()
	waitsOnLock(t, "foundry_automations", ended.Load)
	assert.NoError(t, end.QueryRow(`SELECT id FROM foundry_automation_runs WHERE id=? FOR UPDATE NOWAIT`, run.ID).Scan(&id))
	assert.NoError(t, end.QueryRow(`SELECT id FROM foundry_ontologies WHERE id=? FOR UPDATE NOWAIT`, ontologyID).Scan(&id))
	_, err = end.Exec(`UPDATE foundry_automations SET failures=failures+1, updated_at=NOW(6) WHERE id=?`, f.id(1))
	assert.NoError(t, err)
	require.NoError(t, end.Rollback())
	require.NoError(t, <-deleted)
}

// Vitess, as PlanetScale runs, takes every statement that ends a run.
func TestFoundryAutomationEndsOnVitess(t *testing.T) {
	host := os.Getenv("HELIX_TEST_VITESS")
	if host == "" {
		t.Skip("HELIX_TEST_VITESS is not set (compose.test.yaml's vitess: 127.0.0.1)")
	}
	ctx := context.Background()
	mc := gomysql.NewConfig()
	mc.User, mc.Net, mc.Addr, mc.DBName, mc.ParseTime, mc.ClientFoundRows = "root", "tcp", host+":33577", "foundry_vt", true, true
	vdb, err := sql.Open("mysql", mc.FormatDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = vdb.Close() })
	tables := queryNames(t, `SELECT table_name FROM information_schema.tables
WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE' AND table_name <> 'goose_db_version'`)
	drop := func() {
		for _, table := range tables {
			_, err := vdb.Exec("DROP TABLE IF EXISTS " + table)
			require.NoError(t, err)
		}
	}
	drop()
	t.Cleanup(drop)
	for _, table := range tables {
		var name, ddl string
		require.NoError(t, testDB.QueryRow("SHOW CREATE TABLE "+table).Scan(&name, &ddl))
		_, err := vdb.Exec(ddl)
		require.NoError(t, err, table)
	}
	fixture := func(tag string) automationFixture {
		f := automationFixture{db: store.NewMySQL(vdb, hostWorkspaces{}), workspaceID: id26("UWS-" + tag), tag: tag}
		_, err := vdb.Exec(`INSERT INTO workspaces (id) VALUES (?)`, f.workspaceID)
		require.NoError(t, err)
		return f
	}
	failsByItself(t, fixture("vtfail"))
	for name, tag := range map[string]string{"cancelled": "vtcancel", "its agent deleted": "vtagent", "its workspace deleted": "vtworkspace"} {
		f := fixture(tag)
		var run *model.FoundryAutomationRun
		for n := 2; n > 0; n-- {
			f.active(t, n, "manual", nil)
			run = f.begun(t, n, n)
			_, err := f.asks(run, "ask")
			require.NoError(t, err)
		}
		require.NoError(t, automationEnds(f)[name](ctx, run.ID), name)
		assert.Equal(t, model.FoundryAgentTurnCancelled, f.turn(t, f.turnID(run, "ask")).Status, name)
	}
}
