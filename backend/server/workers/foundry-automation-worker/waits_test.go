package foundryautomationworker

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/integration"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// refresh syncs Stripe, loads the Sales graph's current version, then
// publishes its dashboard again.
var refresh = spec(`[{"from":"start","to":"sync"},{"from":"sync","to":"load"},{"from":"load","to":"pub"}]`,
	node("start", "trigger", `{"kind":"manual"}`),
	node("sync", "action", `{"operation":"sync_connector","connector_id":"stripe"}`),
	node("load", "action", `{"operation":"create_load","ontology_id":"ont1"}`),
	node("pub", "action", `{"operation":"publish_dashboard","dashboard_id":"dash1"}`))

// publishing is a fixture whose owner may publish dashboard dash1, of the
// Sales graph (ont1), whose current version is ver7.
func publishing(t *testing.T) fixture {
	f := newFixture(t)
	f.host.service = (&integration.Service{Foundry: dashboardReads{}, Actions: f.actions, Confirmations: &confirmations{}, PublicDashboards: true}).ForAgent()
	current := "ver7"
	f.db.ontologies["ont1"] = &model.FoundryOntology{ID: "ont1", WorkspaceID: ws, Name: "Sales", CurrentVersionID: &current}
	f.db.dashboards["dash1"] = &model.FoundryDashboard{ID: "dash1", WorkspaceID: ws, Name: "Pipeline", Revision: 4,
		Share: &model.FoundryDashboardShare{SpecRevision: 4}}
	return f
}

// A sync, then a load, then a publish: each step waits for the work the one
// before started, so the dashboard is published from the load that's ready.
func TestASyncThenALoadThenAPublishWaitsForEach(t *testing.T) {
	f := publishing(t)
	run := f.queue(refresh)
	ctx := context.Background()
	f.task.advance(ctx, run)
	assert.Equal(t, 1, f.actions.syncs)
	assert.Equal(t, "Waiting for the sync…", f.output(t, run.ID, "sync").Summary)
	assert.Zero(t, f.actions.loads, "the load waits for the sync")

	// Still running, it waits on, and nothing after it starts.
	f.db.syncs["sync1"].Status = model.ConnectorSyncRunning
	f.task.advance(ctx, run)
	assert.Equal(t, model.FoundryAutomationNodeRunning, f.status(run.ID, "sync"))
	assert.Zero(t, f.actions.loads)

	f.endSync("sync1", model.ConnectorSyncSucceeded, 42)
	f.task.advance(ctx, run)
	assert.Equal(t, "Synced its connector: it wrote 42 rows.", f.output(t, run.ID, "sync").Summary)
	assert.Equal(t, 1, f.actions.loads, "the load starts once the sync succeeded")
	assert.Equal(t, model.FoundryAutomationNodeRunning, f.status(run.ID, "load"))
	assert.Equal(t, "Waiting for the load…", f.output(t, run.ID, "load").Summary)
	assert.Equal(t, ptr("load1"), f.db.nodes[run.ID]["load"].JobID)
	assert.Empty(t, f.actions.published, "nothing is published from a load still writing")

	f.task.advance(ctx, run)
	assert.Empty(t, f.actions.published)
	assert.NotContains(t, f.db.finished, run.ID)

	f.endLoad("load1", model.FoundryLoadReady)
	f.task.advance(ctx, run)
	assert.Equal(t, "Loaded its ontology's current version: the load is ready.", f.output(t, run.ID, "load").Summary)
	assert.Equal(t, []int64{4}, f.actions.published, "published once the load is ready")
	assert.Equal(t, model.FoundryAutomationRunSucceeded, f.db.finished[run.ID].Status)
	assert.Equal(t, 1, f.actions.syncs, "nothing ran twice")
	assert.Equal(t, 1, f.actions.loads)

	// The work is marked as the run's.
	assert.Equal(t, &model.FoundryAutomationCause{RunID: run.ID, AutomationID: "auto1", Depth: 1}, f.db.causes["sync1"])
	assert.Equal(t, &model.FoundryAutomationCause{RunID: run.ID, AutomationID: "auto1", Depth: 1}, f.db.causes["load1"])
}

// The step's outcome is its work's: a load or a sync that failed fails it,
// saying why, and the run with it.
func TestFailedWorkFailsItsStepAndTheRun(t *testing.T) {
	f := publishing(t)
	run := f.queue(refresh)
	ctx := context.Background()
	f.task.advance(ctx, run)
	f.endSync("sync1", model.ConnectorSyncSucceeded, 0)
	f.task.advance(ctx, run)
	why := "the workspace has spent this month's budget for loads"
	f.db.loadJobs["load1"] = model.FoundryLoadJobs{Newest: []*model.FoundryGraphJob{{ID: "load1", Error: &why}}, Count: 1}
	f.endLoad("load1", model.FoundryLoadFailed)
	f.task.advance(ctx, run)
	assert.Equal(t, "The load failed: The workspace has spent this month's budget for loads.", *f.db.nodes[run.ID]["load"].Error)
	assert.Equal(t, model.FoundryAutomationNodeBlocked, f.status(run.ID, "pub"))
	assert.Empty(t, f.actions.published)
	end := f.db.finished[run.ID]
	assert.Equal(t, model.FoundryAutomationRunFailed, end.Status)
	assert.Equal(t, `The action step "load" failed: The load failed: The workspace has spent this month's budget for loads.`, end.Error)

	// A load whose jobs say nothing, a sync, and work gone or deleted.
	for name, c := range map[string]struct {
		end  func(f fixture)
		node string
		want string
	}{
		"a load that says nothing":      {func(f fixture) { f.endLoad("load1", model.FoundryLoadFailed) }, "load", "The load failed."},
		"a load deleted":                {func(f fixture) { f.endLoad("load1", model.FoundryLoadDeleted) }, "load", "Its load was deleted before the step saw it end."},
		"a load gone":                   {func(f fixture) { delete(f.db.loads, "load1") }, "load", "Its load is gone."},
		"a sync that failed":            {nil, "sync", "The sync failed: The connector's password was refused."},
		"a sync that failed, no reason": {nil, "sync", "The sync failed."},
		"a sync gone":                   {nil, "sync", "Its sync is gone."},
		"a sync cancelled":              {nil, "sync", "Its sync was cancelled."},
	} {
		f := publishing(t)
		run := f.queue(refresh)
		f.task.advance(ctx, run)
		switch {
		case c.node == "load":
			f.endSync("sync1", model.ConnectorSyncSucceeded, 0)
			f.task.advance(ctx, run)
			c.end(f)
		case name == "a sync gone":
			delete(f.db.syncs, "sync1")
		case name == "a sync cancelled":
			f.db.syncs["sync1"].Status = model.ConnectorSyncCancelled
		default:
			f.db.syncs["sync1"].Status = model.ConnectorSyncFailed
			if name == "a sync that failed" {
				f.db.syncs["sync1"].Error = ptr("the connector's password was refused")
			}
		}
		f.task.advance(ctx, run)
		assert.Equal(t, model.FoundryAutomationNodeFailed, f.status(run.ID, c.node), name)
		assert.Equal(t, c.want, *f.db.nodes[run.ID][c.node].Error, name)
		assert.Equal(t, model.FoundryAutomationRunFailed, f.db.finished[run.ID].Status, name)
		assert.Empty(t, f.actions.published, name)
	}
}

// A worker that stopped while a step waited leaves it waiting on its work:
// the run picked up again, by another worker, waits on, never starting a
// second load.
func TestAWorkerRestartResumesTheWait(t *testing.T) {
	f := publishing(t)
	run := f.queue(spec(`[{"from":"start","to":"load"},{"from":"load","to":"pub"}]`, node("start", "trigger", `{"kind":"manual"}`),
		node("load", "action", `{"operation":"create_load","ontology_id":"ont1"}`),
		node("pub", "action", `{"operation":"publish_dashboard","dashboard_id":"dash1"}`)))
	ctx := context.Background()
	f.task.advance(ctx, run)
	require.Equal(t, 1, f.actions.loads)

	// Another worker, with nothing of the first's in memory.
	restarted := &Task{cfg: f.task.cfg, db: f.db, sessions: f.host, assistant: true, email: true, workerID: "w2", now: f.task.now}
	run.Attempts++
	restarted.advance(ctx, run)
	assert.Equal(t, 1, f.actions.loads, "it waits on the load it started")
	assert.Equal(t, model.FoundryAutomationNodeRunning, f.status(run.ID, "load"))
	assert.Contains(t, f.db.yielded, run.ID)

	f.endLoad("load1", model.FoundryLoadReady)
	restarted.advance(ctx, run)
	assert.Equal(t, 1, f.actions.loads, "never a second load")
	assert.Equal(t, []int64{4}, f.actions.published)
	assert.Equal(t, model.FoundryAutomationRunSucceeded, f.db.finished[run.ID].Status)
	assert.Equal(t, "Loaded its ontology's current version: the load is ready.", f.output(t, run.ID, "load").Summary)
	assert.Contains(t, string(f.output(t, run.ID, "load").Result), `"id":"load1"`, "what the load's call returned, kept across the restart")
}

// A step waits for its work for so long, reading it less often as it takes
// longer, then fails saying so; the work goes on.
func TestAWaitTimesOut(t *testing.T) {
	f := publishing(t)
	run := f.queue(spec(`[{"from":"start","to":"load"},{"from":"load","to":"pub"}]`, node("start", "trigger", `{"kind":"manual"}`),
		node("load", "action", `{"operation":"create_load","ontology_id":"ont1"}`),
		node("pub", "action", `{"operation":"publish_dashboard","dashboard_id":"dash1"}`)))
	ctx := context.Background()
	started := f.task.now()
	f.task.advance(ctx, run)
	assert.Equal(t, started.Add(f.task.cfg.StepWait), f.db.yielded[run.ID], "read again soon after it starts")

	for took, wait := range map[time.Duration]time.Duration{
		10 * time.Second:           f.task.cfg.StepWait,
		5 * time.Minute:            30 * time.Second,
		3 * time.Hour:              jobPollMax,
		loadWait - time.Nanosecond: jobPollMax,
	} {
		now := started.Add(took)
		f.task.now = func() time.Time { return now }
		f.task.advance(ctx, run)
		assert.Equal(t, now.Add(wait), f.db.yielded[run.ID], "after %s", took)
		assert.Equal(t, model.FoundryAutomationNodeRunning, f.status(run.ID, "load"))
	}

	f.task.now = func() time.Time { return started.Add(loadWait) }
	f.task.advance(ctx, run)
	assert.Equal(t, "Its load didn't end within 6 hours, so the step stopped waiting; the load may still finish.", *f.db.nodes[run.ID]["load"].Error)
	assert.Equal(t, model.FoundryAutomationRunFailed, f.db.finished[run.ID].Status)
	assert.Empty(t, f.actions.published)
	assert.Equal(t, 1, f.actions.loads)

	// A sync that never starts is waited for as long as its attempts could take.
	f = publishing(t)
	run = f.queue(refresh)
	f.task.advance(ctx, run)
	f.task.now = func() time.Time { return started.Add(f.task.syncWait - time.Second) }
	f.task.advance(ctx, run)
	assert.Equal(t, model.FoundryAutomationNodeRunning, f.status(run.ID, "sync"))
	f.task.now = func() time.Time { return started.Add(f.task.syncWait) }
	f.task.advance(ctx, run)
	assert.Equal(t, "Its sync didn't end within 6 hours, so the step stopped waiting; the sync may still finish.", *f.db.nodes[run.ID]["sync"].Error)
	assert.Zero(t, f.actions.loads)
}

// A sync_connector step waits for a sync through every attempt it gets, from
// when it started; its failure, its cancellation and the cutoff fail the step.
func TestSyncWait(t *testing.T) {
	ctx := context.Background()

	t.Run("live sync past one hour stays pending and succeeds within configured timeout", func(t *testing.T) {
		f := publishing(t)
		f.task.syncWait = 90 * time.Minute
		started := f.task.now()
		run := f.queue(refresh)
		f.task.advance(ctx, run)

		f.db.syncs["sync1"].Status = model.ConnectorSyncRunning
		f.task.now = func() time.Time { return started.Add(75 * time.Minute) }
		f.task.advance(ctx, run)
		assert.Equal(t, model.FoundryAutomationNodeRunning, f.status(run.ID, "sync"))
		assert.Zero(t, f.actions.loads)

		f.task.now = func() time.Time { return started.Add(80 * time.Minute) }
		f.endSync("sync1", model.ConnectorSyncSucceeded, 12)
		f.task.advance(ctx, run)
		assert.Equal(t, model.FoundryAutomationNodeSucceeded, f.status(run.ID, "sync"))
		assert.Equal(t, "Synced its connector: it wrote 12 rows.", f.output(t, run.ID, "sync").Summary)
		assert.Equal(t, 1, f.actions.loads)
	})

	t.Run("terminal failure and cancellation past one hour still fail the step", func(t *testing.T) {
		for name, tc := range map[string]struct {
			status model.ConnectorSyncStatus
			errMsg *string
			want   string
		}{
			"failed":    {model.ConnectorSyncFailed, ptr("upstream quota exhausted"), "The sync failed: Upstream quota exhausted."},
			"cancelled": {model.ConnectorSyncCancelled, nil, "Its sync was cancelled."},
		} {
			f := publishing(t)
			f.task.syncWait = 90 * time.Minute
			started := f.task.now()
			run := f.queue(refresh)
			f.task.advance(ctx, run)

			f.task.now = func() time.Time { return started.Add(75 * time.Minute) }
			f.db.syncs["sync1"].Status = tc.status
			f.db.syncs["sync1"].Error = tc.errMsg
			f.task.advance(ctx, run)
			assert.Equal(t, model.FoundryAutomationNodeFailed, f.status(run.ID, "sync"), name)
			assert.Equal(t, tc.want, *f.db.nodes[run.ID]["sync"].Error, name)
			assert.Equal(t, model.FoundryAutomationRunFailed, f.db.finished[run.ID].Status, name)
			assert.Zero(t, f.actions.loads, name)
		}
	})

	t.Run("stops waiting at the configured cutoff", func(t *testing.T) {
		f := publishing(t)
		f.task.syncWait = 90 * time.Minute
		started := f.task.now()
		run := f.queue(refresh)
		f.task.advance(ctx, run)

		f.task.now = func() time.Time { return started.Add(90*time.Minute - time.Second) }
		f.task.advance(ctx, run)
		assert.Equal(t, model.FoundryAutomationNodeRunning, f.status(run.ID, "sync"))

		f.task.now = func() time.Time { return started.Add(90 * time.Minute) }
		f.task.advance(ctx, run)
		assert.Equal(t, model.FoundryAutomationNodeFailed, f.status(run.ID, "sync"))
		assert.Equal(t, "Its sync didn't end within 90 minutes, so the step stopped waiting; the sync may still finish.", *f.db.nodes[run.ID]["sync"].Error)
		assert.Equal(t, model.FoundryAutomationRunFailed, f.db.finished[run.ID].Status)
		assert.Zero(t, f.actions.loads)
	})

	t.Run("counts from the start of a sync that was queued behind another", func(t *testing.T) {
		f := publishing(t)
		queued := f.task.now()
		run := f.queue(refresh)
		f.task.advance(ctx, run)

		started := queued.Add(f.task.syncWait - time.Minute)
		f.db.syncs["sync1"].Status, f.db.syncs["sync1"].StartedAt = model.ConnectorSyncRunning, &started
		f.task.now = func() time.Time { return started.Add(f.task.syncWait - time.Second) }
		f.task.advance(ctx, run)
		assert.Equal(t, model.FoundryAutomationNodeRunning, f.status(run.ID, "sync"))

		f.task.now = func() time.Time { return started.Add(f.task.syncWait) }
		f.task.advance(ctx, run)
		assert.Equal(t, model.FoundryAutomationNodeFailed, f.status(run.ID, "sync"))
	})

	t.Run("is every attempt's timeout together", func(t *testing.T) {
		cfg := config.Defaults()
		cfg.Foundry.Automations.Enabled = true
		cfg.Foundry.Sync.MaxAttempts, cfg.Foundry.Sync.Timeout = 2, 45*time.Minute
		task, err := New(Deps{Cfg: &cfg, DB: struct{ foundrystore.Unimplemented }{}, Sessions: &sessions{}})
		require.NoError(t, err)
		assert.Equal(t, 90*time.Minute, task.syncWait)
	})
}

// An action whose answer names no work fails its step: it can't be waited
// for. One whose step was ended meanwhile is no longer this attempt's.
func TestAnActionWhoseWorkCantBeToldFails(t *testing.T) {
	f := publishing(t)
	f.actions.noID = true
	run := f.queue(refresh)
	f.task.advance(context.Background(), run)
	assert.Equal(t, "It started its sync, and Foundry can't tell which one to wait for.", *f.db.nodes[run.ID]["sync"].Error)
	assert.Equal(t, model.FoundryAutomationRunFailed, f.db.finished[run.ID].Status)

	f = publishing(t)
	run = f.queue(refresh)
	f.db.lost = false
	f.actions.onSync = func() { f.db.lost = true }
	f.task.advance(context.Background(), run)
	assert.NotContains(t, f.db.finished, run.ID, "the lease lost, nothing more is recorded")
	assert.NotContains(t, f.db.retried, run.ID)
	assert.Equal(t, model.FoundryAutomationNodeExecuting, f.status(run.ID, "sync"), "found so, it ends unknown")
}
