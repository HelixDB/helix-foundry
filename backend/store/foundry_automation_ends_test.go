package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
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
		require.NoError(t, f.db.YieldFoundryAutomationRun(ctx, run.ID, "w1", due()))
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

// However a run ends, it ends its own turns and touches no one else's: a turn
// another write holds never holds the end up.
func TestFoundryAutomationEndsLeaveOthersTurnsAlone(t *testing.T) {
	for name := range automationEnds(automationFixture{}) {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			f := newAutomationFixture(t, "own")
			f.active(t, 1, "manual", nil)
			run := f.begun(t, 1, 1)
			turn, err := f.asks(run, "ask")
			require.NoError(t, err)
			other := agentFixture{db: f.db, workspaceID: id26("AWS-others"), tag: "others"}
			createWorkspace(t, other.workspaceID)
			require.NoError(t, other.send(1, 0))
			writing, err := testDB.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = writing.Rollback() }()
			_, err = writing.ExecContext(ctx, `UPDATE foundry_agent_turns SET steps=steps+1 WHERE id=?`, other.turnID(1))
			require.NoError(t, err)

			require.NoError(t, automationEnds(f)[name](ctx, run.ID), "it waited for another workspace's turn")
			assert.Equal(t, model.FoundryAgentTurnCancelled, f.turn(t, turn.ID).Status)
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
		c := a.claim()
		c.Automations.CapMicros = 10_000_000 // Each cancelled turn is charged what it reserved.
		turn, err := f.db.ClaimFoundryAgentTurn(ctx, "w1", c)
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
		require.NoError(t, f.db.StartFoundryAutomationNode(ctx, run.ID, "w1", "acts", model.FoundryAutomationNodeExecuting))

		require.NoError(t, f.db.FinishFoundryAutomationRun(ctx, run.ID, "w1", end))
		assert.Equal(t, model.FoundryAgentTurnDone, f.turn(t, done.ID).Status, "a turn that ended stays as it did")
		ended := f.turn(t, waits.ID)
		assert.Equal(t, model.FoundryAgentTurnCancelled, ended.Status)
		assert.Zero(t, ended.ReservedMicros)
		steps := f.steps(t, run.ID)
		assert.Equal(t, model.FoundryAutomationNodeSucceeded, steps["done"].Status)
		for _, id := range []string{"waits", "acts"} {
			assert.Equal(t, model.FoundryAutomationNodeFailed, steps[id].Status, id)
			if assert.NotNil(t, steps[id].Error, id) {
				assert.Equal(t, "The run ended before this step did.", *steps[id].Error)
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
// nor an ontology.
func TestFoundryWorkspaceDeletionLocksAgentsFirst(t *testing.T) {
	ctx := context.Background()
	f := newAutomationFixture(t, "order")
	f.active(t, 1, "manual", nil)
	run := f.begun(t, 1, 1)
	ontologyID := id26("O-order")
	_, err := testDB.Exec(`INSERT INTO foundry_ontologies (id, workspace_id, name, project_id, tenant_id, client_token, live_key)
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
		f.active(t, 1, "manual", nil)
		run := f.begun(t, 1, 1)
		turn, err := f.asks(run, "ask")
		require.NoError(t, err)
		require.NoError(t, automationEnds(f)[name](ctx, run.ID), name)
		assert.Equal(t, model.FoundryAgentTurnCancelled, f.turn(t, turn.ID).Status, name)
	}
}
