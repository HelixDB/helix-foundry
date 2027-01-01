package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// The changes workers make on their own are recorded in the audit log in
// the transaction that makes them, as a System actor: each test here drives
// one store method a worker calls and reads what it recorded.

// workspaceEvents is every event of the workspace's log, newest first.
func workspaceEvents(t *testing.T, st store.Store, ws string) []audit.Event {
	t.Helper()
	page, err := st.ListFoundryAuditEvents(context.Background(), audit.Query{WorkspaceID: ws, Limit: 100, Window: audit.DefaultWindow})
	require.NoError(t, err)
	return page.Events
}

// A scheduler pass records one event per workspace whose schedule queued
// syncs, counting them and naming up to audit.MaxIDs connectors in the
// order they were due; the syncs arrivals queue (an API source's, a
// pushed connector's) are not recorded, nor are connectors that already
// had a sync.
func TestQueueDueConnectorSyncsRecordsTheSchedule(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	busy, quiet, big := id26("AUD-SCHED-BUSY"), id26("AUD-SCHED-QUIET"), id26("AUD-SCHED-BIG")
	for _, ws := range []string{busy, quiet, big} {
		createWorkspace(t, ws)
	}
	due := func(ws, tag string, ago time.Duration, pushed bool) string {
		t.Helper()
		at := time.Now().Add(-ago)
		c := &model.Connector{ID: id26("AUD-C-" + tag), WorkspaceID: ws, Kind: "postgres", Name: "Shop " + tag,
			Config: json.RawMessage(`{}`), SecretCiphertext: []byte("sealed"), SecretKeyID: "k1", NextSyncAt: &at, Pushed: pushed}
		require.NoError(t, st.CreateConnector(ctx, c))
		return c.ID
	}
	first, second := due(busy, "B1", 3*time.Hour, false), due(busy, "B2", 2*time.Hour, false)
	due(busy, "PUSHED", 4*time.Hour, true)
	events := newEventSource(busy, "AUD")
	require.NoError(t, st.CreateEventSource(ctx, events, 20))
	dbExec(t, `UPDATE connectors SET next_sync_at=NOW(6) - INTERVAL 1 HOUR WHERE id=?`, events.ID)
	lone := due(quiet, "Q1", time.Hour, false)
	running := due(quiet, "Q2", time.Hour, false)
	require.NoError(t, st.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("AUD-SYNC-Q2"), ConnectorID: running, WorkspaceID: quiet,
		Origin: model.ConnectorSyncManual, Mode: model.ConnectorSyncChanges}))
	var many []string
	for i := range audit.MaxIDs + 1 {
		many = append(many, due(big, fmt.Sprintf("M%02d", i), time.Duration(audit.MaxIDs+1-i)*time.Minute, false))
	}

	queued, err := st.QueueDueConnectorSyncs(ctx, 100, time.Minute)
	require.NoError(t, err)
	require.Equal(t, 2+1+1+1+len(many), queued, "every due connector but the one with a sync")

	scheduled := func(ws string) audit.Event {
		t.Helper()
		got := workspaceEvents(t, st, ws)
		require.Len(t, got, 1, "one event for the workspace's pass")
		ev := got[0]
		assert.Equal(t, audit.ActionConnectorSyncsScheduled, ev.Action)
		assert.Equal(t, audit.System{Worker: audit.WorkerScheduler}, ev.Actor)
		assert.Equal(t, audit.Resource{Type: audit.ResourceTypeWorkspace, ID: ws}, ev.Resource)
		return ev
	}
	b := scheduled(busy)
	assert.Equal(t, 2, b.Details.Count, "the pushed connector's and the API source's syncs aren't the schedule's")
	assert.Equal(t, []string{first, second}, b.Details.IDs, "in the order they were due")
	q := scheduled(quiet)
	assert.Equal(t, 1, q.Details.Count, "a connector with a sync queued nothing")
	assert.Equal(t, []string{lone}, q.Details.IDs)
	m := scheduled(big)
	assert.Equal(t, len(many), m.Details.Count, "the count is every sync")
	assert.Equal(t, many[:audit.MaxIDs], m.Details.IDs, "the ids are the first audit.MaxIDs")

	_, err = st.QueueDueConnectorSyncs(ctx, 100, time.Minute)
	require.NoError(t, err)
	assert.Len(t, workspaceEvents(t, st, busy), 1, "a pass that queues nothing records nothing")
}

// Slack's uninstall of a live install records slack_uninstalled in the
// install's workspace, as the Slack worker's; an unknown team, a repeat of
// the event and a stale one record nothing.
func TestUninstallFoundrySlackTeamRecordsIt(t *testing.T) {
	ctx := context.Background()
	f := newSlackFixture(t, "AUDUN")
	i := f.installed(t)

	out, err := f.db.UninstallFoundrySlackTeam(ctx, "T9", id26("AUD-UN-0"), model.SlackEventDedupe("Ev0"), time.Now())
	require.NoError(t, err)
	require.Equal(t, model.SlackUninstallUnknownTeam, out)
	out, err = f.db.UninstallFoundrySlackTeam(ctx, "T1", id26("AUD-UN-1"), model.SlackEventDedupe("Ev1"), i.UpdatedAt.Add(-2*time.Second))
	require.NoError(t, err)
	require.Equal(t, model.SlackUninstallStale, out)
	assert.Empty(t, workspaceEvents(t, f.db, f.workspaceID), "nothing was uninstalled")

	out, err = f.db.UninstallFoundrySlackTeam(ctx, "T1", id26("AUD-UN-2"), model.SlackEventDedupe("Ev2"), time.Now())
	require.NoError(t, err)
	require.Equal(t, model.SlackUninstallDone, out)
	got := workspaceEvents(t, f.db, f.workspaceID)
	require.Len(t, got, 1)
	assert.Equal(t, audit.ActionSlackUninstalled, got[0].Action)
	assert.Equal(t, audit.System{Worker: audit.WorkerSlack}, got[0].Actor)
	assert.Equal(t, audit.Resource{Type: audit.ResourceTypeSlackInstall, ID: f.workspaceID}, got[0].Resource,
		"the install is named as the API's events name it: by its workspace")

	out, err = f.db.UninstallFoundrySlackTeam(ctx, "T1", id26("AUD-UN-3"), model.SlackEventDedupe("Ev2"), time.Now())
	require.NoError(t, err)
	require.Equal(t, model.SlackUninstallUnknownTeam, out, "the team has no live install any more")
	assert.Len(t, workspaceEvents(t, f.db, f.workspaceID), 1)
}

// systemAudit is every system event of the workspace, oldest first.
func systemAudit(t *testing.T, st store.Store, ws string) []audit.Event {
	t.Helper()
	page, err := st.ListFoundryAuditEvents(context.Background(), audit.Query{
		WorkspaceID: ws, ActorKind: audit.ActorKindSystem, Limit: 100, Window: audit.DefaultWindow,
	})
	require.NoError(t, err)
	require.Empty(t, page.Next, "every event on one page")
	slices.Reverse(page.Events)
	return page.Events
}

// requireSystemEvent checks got is want as the log reads it back, its id
// minted now.
func requireSystemEvent(t *testing.T, want, got audit.Event) {
	t.Helper()
	assert.WithinDuration(t, time.Now(), audit.Time(got.ID), time.Minute)
	want.ID = got.ID
	assert.Equal(t, want, got)
}

func TestAuditConnectorAccountBroken(t *testing.T) {
	ws, ada, grace := id26("AUA-WS"), id26("AUA-ADA"), id26("AUA-GRACE")
	accounts := audit.System{Worker: audit.WorkerAccounts}

	// A member's leaving breaks their connectors in one event, listing
	// them; a second break finds none left to break and records nothing.
	t.Run("records a member's broken connectors once", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		signedInConnector(t, db, ws, id26("AUA-C2"), "acct-2", ada)
		signedInConnector(t, db, ws, id26("AUA-C1"), "acct-1", ada)
		signedInConnector(t, db, ws, id26("AUA-C3"), "acct-3", grace)
		require.NoError(t, db.BreakConnectorAccounts(ctx, ws, grace+"-none", "member_left"))
		assert.Empty(t, systemAudit(t, db, ws), "nothing broke")

		require.NoError(t, db.BreakConnectorAccounts(ctx, ws, ada, "member_left"))
		require.NoError(t, db.BreakConnectorAccounts(ctx, ws, ada, "access_revoked"))
		events := systemAudit(t, db, ws)
		require.Len(t, events, 1)
		requireSystemEvent(t, audit.Event{
			WorkspaceID: ws, Action: audit.ActionConnectorAccountBroken, Actor: accounts,
			Resource: audit.Resource{Type: audit.ResourceTypeWorkspace, ID: ws},
			Details:  audit.Details{Fields: map[string]string{"reason": "member_left"}, Count: 2, IDs: []string{id26("AUA-C1"), id26("AUA-C2")}},
		}, events[0])
	})

	// A host breaks them in its own transaction: the event rolls back with it.
	t.Run("rolls back with the host's transaction", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		signedInConnector(t, db, ws, id26("AUA-TX"), "acct-1", ada)
		tx, err := testDB.BeginTx(ctx, nil)
		require.NoError(t, err)
		require.NoError(t, store.InTx(tx, hostWorkspaces{}).BreakConnectorAccounts(ctx, ws, ada, "member_left"))
		require.NoError(t, tx.Rollback())
		assert.Empty(t, systemAudit(t, db, ws))

		tx, err = testDB.BeginTx(ctx, nil)
		require.NoError(t, err)
		require.NoError(t, store.InTx(tx, hostWorkspaces{}).BreakConnectorAccounts(ctx, ws, ada, "member_left"))
		require.NoError(t, tx.Commit())
		assert.Len(t, systemAudit(t, db, ws), 1)
	})

	// A connector's own break names it; one that breaks nothing records
	// nothing.
	t.Run("records one connector's break", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		signedInConnector(t, db, ws, id26("AUA-ONE"), "acct-1", ada)
		broke, err := db.BreakConnectorAccount(ctx, ws, id26("AUA-ONE"), 0, "access_revoked")
		require.NoError(t, err)
		require.False(t, broke)
		assert.Empty(t, systemAudit(t, db, ws), "an older generation breaks nothing")

		broke, err = db.BreakConnectorAccount(ctx, ws, id26("AUA-ONE"), 1, "access_revoked")
		require.NoError(t, err)
		require.True(t, broke)
		broke, err = db.BreakConnectorAccount(ctx, ws, id26("AUA-ONE"), 1, "expired")
		require.NoError(t, err)
		require.False(t, broke)
		events := systemAudit(t, db, ws)
		require.Len(t, events, 1)
		requireSystemEvent(t, audit.Event{
			WorkspaceID: ws, Action: audit.ActionConnectorAccountBroken, Actor: accounts,
			Resource: audit.Resource{Type: audit.ResourceTypeConnector, ID: id26("AUA-ONE"), Name: "GitHub"},
			Details:  audit.Details{Fields: map[string]string{"reason": "access_revoked"}},
		}, events[0])
	})
}

func TestAuditFoundryAutomations(t *testing.T) {
	automations := audit.System{Worker: audit.WorkerAutomations, OnBehalfOf: automationOwner}

	// Every run a trigger stores is recorded for the automation's owner,
	// queued or skipped; a fire that moves it on without a run, or a run
	// started by hand (the API records that), records nothing here.
	t.Run("records each run a trigger stores", func(t *testing.T) {
		ctx := context.Background()
		f := newAutomationFixture(t, "audit")
		a := f.active(t, 1, "schedule", nil)
		due, err := f.db.DueFoundryAutomationSchedules(ctx, 10)
		require.NoError(t, err)
		require.Len(t, due, 1)
		at := *due[0].NextFireAt
		fire := func(n int, dueAt, nextAt time.Time) model.FoundryAutomationFired {
			fired, err := f.db.FireFoundryAutomation(ctx, model.FoundryAutomationFire{AutomationID: a.ID, WorkspaceID: f.workspaceID,
				Advance: model.FoundryScheduleAdvance{Due: dueAt, Next: nextAt}, Run: f.run(n, 1, "schedule:"+dueAt.UTC().Format(time.RFC3339Nano)),
				TriggerNodeID: "start"}, automationLimits)
			require.NoError(t, err)
			return fired
		}
		next := at.Add(time.Hour)
		require.Equal(t, model.FoundryAutomationFiredLost, fire(1, at.Add(time.Second), next))
		require.Equal(t, model.FoundryAutomationFiredQueued, fire(1, at, next))
		require.Equal(t, model.FoundryAutomationFiredSkipped, fire(2, next, next.Add(time.Hour)), "its run is live")

		manual := f.create(t, 2, "manual", nil)
		_, err = f.db.ApproveFoundryAutomation(ctx, f.workspaceID, manual.ID, automationOwner, manual.Revision, nil)
		require.NoError(t, err)
		_, err = f.db.RunFoundryAutomationNow(ctx, f.run(3, 2, "manual:a"), "start", nil, automationLimits)
		require.NoError(t, err)

		events := systemAudit(t, f.db, f.workspaceID)
		require.Len(t, events, 2)
		for i, status := range []model.FoundryAutomationRunStatus{model.FoundryAutomationRunQueued, model.FoundryAutomationRunSkipped} {
			requireSystemEvent(t, audit.Event{
				WorkspaceID: f.workspaceID, Action: audit.ActionAutomationRunTriggered, Actor: automations,
				Resource: audit.Resource{Type: audit.ResourceTypeAutomation, ID: a.ID, Name: "Automation 1"},
				Details: audit.Details{Fields: map[string]string{
					"trigger_kind": "schedule", "status": string(status), "run_id": f.runID(i + 1),
				}},
			}, events[i])
		}
	})

	// Work an event trigger found that would loop is skipped at once, and
	// recorded with why it never ran left out.
	t.Run("records a looping fire skipped", func(t *testing.T) {
		ctx := context.Background()
		f := newAutomationFixture(t, "auditloop")
		a := f.active(t, 1, "load_ready", ptr(id26("AULOOP-ONT")))
		require.NotNil(t, a.Cursor)
		r := f.run(1, 1, "load_ready:"+id26("AULOOP-LOAD"))
		fired, err := f.db.FireFoundryAutomation(ctx, model.FoundryAutomationFire{AutomationID: a.ID, WorkspaceID: f.workspaceID,
			Advance: model.FoundryCursorAdvance{From: *a.Cursor, To: model.FoundryAutomationCursor{At: a.Cursor.At.Add(time.Second), ID: id26("AULOOP-LOAD")}},
			Run:     r, TriggerNodeID: "start", Skip: "Skipped: the load was started by this agent itself; running on it would loop."}, automationLimits)
		require.NoError(t, err)
		require.Equal(t, model.FoundryAutomationFiredSkipped, fired)
		events := systemAudit(t, f.db, f.workspaceID)
		require.Len(t, events, 1)
		assert.Equal(t, map[string]string{"trigger_kind": "load_ready", "status": "skipped", "run_id": r.ID}, events[0].Details.Fields)
	})

	// An owner who left has their active automations paused in one event,
	// on them as a member; nothing to pause records nothing.
	t.Run("records the automations paused when their owner left", func(t *testing.T) {
		ctx := context.Background()
		f := newAutomationFixture(t, "auditleft")
		f.active(t, 1, "manual", nil)
		f.active(t, 2, "manual", nil)
		f.create(t, 3, "manual", nil) // waiting for approval: not active
		require.NoError(t, f.db.PauseFoundryAutomationsOf(ctx, f.workspaceID, automationOther))
		assert.Empty(t, systemAudit(t, f.db, f.workspaceID), "Alan owns none")

		require.NoError(t, f.db.PauseFoundryAutomationsOf(ctx, f.workspaceID, automationOwner))
		require.NoError(t, f.db.PauseFoundryAutomationsOf(ctx, f.workspaceID, automationOwner))
		events := systemAudit(t, f.db, f.workspaceID)
		require.Len(t, events, 1)
		requireSystemEvent(t, audit.Event{
			WorkspaceID: f.workspaceID, Action: audit.ActionAutomationsPausedOwnerLeft, Actor: audit.System{Worker: audit.WorkerAutomations},
			Resource: audit.Resource{Type: audit.ResourceTypeMember, ID: automationOwner},
			Details:  audit.Details{Count: 2},
		}, events[0])

		// A host pauses them in its own transaction: the event rolls back with it.
		f.active(t, 4, "manual", nil)
		tx, err := testDB.BeginTx(ctx, nil)
		require.NoError(t, err)
		require.NoError(t, store.InTx(tx, hostWorkspaces{}).PauseFoundryAutomationsOf(ctx, f.workspaceID, automationOwner))
		require.NoError(t, tx.Rollback())
		assert.Len(t, systemAudit(t, f.db, f.workspaceID), 1)
		a, err := f.db.GetFoundryAutomation(ctx, f.workspaceID, f.id(4))
		require.NoError(t, err)
		assert.Equal(t, model.FoundryAutomationActive, a.Status)
	})
}

func TestAuditFoundryLoads(t *testing.T) {
	graph := func(requester string) audit.System {
		return audit.System{Worker: audit.WorkerGraph, OnBehalfOf: requester}
	}

	// A load that ends ready records nothing; one that doesn't records its
	// end for whoever started it, once, however its job ends after.
	t.Run("records a load that didn't end ready", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "AUL1")
		ws, o := f.ontology.WorkspaceID, f.ontology.ID
		f.load(t, "OK")
		f.loaded(t, "w1")
		assert.Empty(t, systemAudit(t, f.db, ws), "a ready load")

		f.version(t, "FAIL")
		job := loadJob(f.ontology, "FAIL")
		job.RequestedByUserID = ptr("user-ada")
		require.NoError(t, f.db.CreateFoundryLoad(ctx, job))
		f.finish(t, "w1", "FAIL", model.FoundryGraphJobFailed)
		f.version(t, "PART")
		require.NoError(t, f.db.CreateFoundryLoad(ctx, loadJob(f.ontology, "PART")))
		f.finish(t, "w1", "PART", model.FoundryGraphJobBudgetExhausted)

		events := systemAudit(t, f.db, ws)
		require.Len(t, events, 2)
		requireSystemEvent(t, audit.Event{
			WorkspaceID: ws, Action: audit.ActionLoadEnded, Actor: graph("user-ada"),
			Resource: audit.Resource{Type: audit.ResourceTypeLoad, ID: id26("FJ-FAIL")}, OntologyID: o,
			Details: audit.Details{Fields: map[string]string{"status": "failed", "origin": "user"}},
		}, events[0])
		requireSystemEvent(t, audit.Event{
			WorkspaceID: ws, Action: audit.ActionLoadEnded, Actor: graph(""),
			Resource: audit.Resource{Type: audit.ResourceTypeLoad, ID: id26("FJ-PART")}, OntologyID: o,
			Details: audit.Details{Fields: map[string]string{"status": "partial", "origin": "user"}},
		}, events[1])
	})

	// A refresh no person asked for is recorded when it is queued and when
	// it ends, ready or not.
	t.Run("records a refresh queued and ended", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "AUL2")
		ws, o := f.ontology.WorkspaceID, f.ontology.ID
		f.load(t, "L0")
		f.loaded(t, "w1")
		require.NoError(t, f.db.SetFoundryOntologyAutoRefresh(ctx, ws, o, true))
		_, err := testDB.ExecContext(ctx, `UPDATE foundry_ontologies SET refresh_due_at=NOW(6) - INTERVAL 1 HOUR WHERE id=?`, o)
		require.NoError(t, err)
		queued, err := f.db.QueueFoundryRefresh(ctx, ws, o, refreshJob("AUL2"))
		require.NoError(t, err)
		require.True(t, queued)
		f.loaded(t, "w1")

		events := systemAudit(t, f.db, ws)
		require.Len(t, events, 2, "the first load ended ready")
		requireSystemEvent(t, audit.Event{
			WorkspaceID: ws, Action: audit.ActionOntologyRefreshQueued, Actor: audit.System{Worker: audit.WorkerOntology},
			Resource: audit.Resource{Type: audit.ResourceTypeLoad, ID: id26("RJ-AUL2")}, OntologyID: o,
			Details: audit.Details{Fields: map[string]string{"kind": "load"}},
		}, events[0])
		requireSystemEvent(t, audit.Event{
			WorkspaceID: ws, Action: audit.ActionLoadEnded, Actor: graph(""),
			Resource: audit.Resource{Type: audit.ResourceTypeLoad, ID: id26("RJ-AUL2")}, OntologyID: o,
			Details: audit.Details{Fields: map[string]string{"status": "ready", "origin": "refresh"}},
		}, events[1])
	})

	// Each load past the ones kept is let go with its version, as kept
	// out.
	t.Run("records each load retention lets go", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "AUL3")
		ws, o := f.ontology.WorkspaceID, f.ontology.ID
		var loads []string
		for _, tag := range []string{"L0", "L1", "L2", "L3", "L4", "L5", "L6"} {
			loads = append(loads, f.load(t, tag))
			f.finish(t, "w1", tag, model.FoundryGraphJobSucceeded)
			if live := f.liveJob(t); live != nil {
				f.ended(t, "w1", f.claimed(t, "w1", live.ID).ID, model.FoundryGraphJobSucceeded, next("d"+tag))
			}
		}
		var let []audit.Event
		for _, ev := range systemAudit(t, f.db, ws) {
			if ev.Action == audit.ActionLoadRetentionDeleted {
				let = append(let, ev)
			}
		}
		require.Len(t, let, 2, "five of seven loads are kept")
		for i, ev := range let {
			l, err := f.db.GetFoundryLoad(ctx, o, loads[i])
			require.NoError(t, err)
			requireSystemEvent(t, audit.Event{
				WorkspaceID: ws, Action: audit.ActionLoadRetentionDeleted, Actor: graph(""),
				Resource: audit.Resource{Type: audit.ResourceTypeLoad, ID: loads[i]}, OntologyID: o,
				Details: audit.Details{Fields: map[string]string{"version": l.VersionLabel(), "reason": "keep"}},
			}, ev)
		}
	})
}

// A generation that fails is recorded for whoever asked for it, with its
// title; one that succeeds, or is retried, records nothing.
func TestAuditGenerationEnded(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	ws := id26("AUG-WS")
	createWorkspace(t, ws)
	title := "Customer billing health"
	generation := func(tag string) *model.OntologyGeneration {
		goal := "customer billing health"
		return &model.OntologyGeneration{
			ID: id26("AUG-" + tag), WorkspaceID: ws, OntologyID: sampleOntology(t, db, ws, "AUG-ONT-"+tag).ID, Goal: &goal, Title: &title,
			RequestedByUserID: ptr("user-ada"),
			Input: model.OntologyGenerationInput{
				Tables: []model.OntologyGenerationTable{{ConnectorID: id26("AUG-CONN"), Table: "customers", SyncID: id26("AUG-SYNC")}},
			},
		}
	}
	claim := func(gen *model.OntologyGeneration) {
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, gen, 10))
		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		require.Equal(t, gen.ID, claimed.ID)
	}

	failed := generation("F")
	claim(failed)
	require.NoError(t, db.FinishOntologyGeneration(ctx, failed.ID, "worker-1", model.OntologyGenerationOutcome{
		Status: model.OntologyGenerationFailed, RetryAt: ptr(time.Now().Add(-time.Second)), Error: "busy",
	}), "a retry")
	assert.Empty(t, systemAudit(t, db, ws), "a retry is no end")
	claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
	require.NoError(t, err)
	require.Equal(t, failed.ID, claimed.ID)
	require.NoError(t, db.FinishOntologyGeneration(ctx, failed.ID, "worker-1", model.OntologyGenerationOutcome{
		Status: model.OntologyGenerationFailed, Error: "not valid",
	}))
	assert.ErrorIs(t, db.FinishOntologyGeneration(ctx, failed.ID, "worker-1", model.OntologyGenerationOutcome{
		Status: model.OntologyGenerationFailed, Error: "again",
	}), store.ErrNotFound, "the lease is gone: nothing more is stored")

	events := systemAudit(t, db, ws)
	require.Len(t, events, 1)
	requireSystemEvent(t, audit.Event{
		WorkspaceID: ws, Action: audit.ActionGenerationEnded, Actor: audit.System{Worker: audit.WorkerOntology, OnBehalfOf: "user-ada"},
		Resource: audit.Resource{Type: audit.ResourceTypeOntologyGeneration, ID: failed.ID, Name: title}, OntologyID: failed.OntologyID,
		Details: audit.Details{Fields: map[string]string{"status": "failed"}},
	}, events[0])

	// A host finishing it in its own transaction rolls the event back with
	// the failure.
	held := generation("H")
	held.Title, held.RequestedByUserID = nil, nil
	claim(held)
	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, store.InTx(tx, hostWorkspaces{}).FinishOntologyGeneration(ctx, held.ID, "worker-1", model.OntologyGenerationOutcome{
		Status: model.OntologyGenerationFailed, Error: "not valid",
	}))
	require.NoError(t, tx.Rollback())
	assert.Len(t, systemAudit(t, db, ws), 1)
	require.NoError(t, db.FinishOntologyGeneration(ctx, held.ID, "worker-1", model.OntologyGenerationOutcome{
		Status: model.OntologyGenerationFailed, Error: "not valid",
	}))
	events = systemAudit(t, db, ws)
	require.Len(t, events, 2)
	assert.Equal(t, audit.System{Worker: audit.WorkerOntology}, events[1].Actor, "no one asked for it")
	assert.Empty(t, events[1].Resource.Name, "it has no title")
}
