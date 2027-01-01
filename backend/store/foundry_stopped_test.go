package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// syncTurns is connector syncs as a turnQueue: their claim takes turns by age
// alone, so TestClaimTurns leaves them out.
func syncTurns() turnQueue {
	ctx := context.Background()
	return turnQueue{
		name: "connector syncs", table: "connector_syncs",
		enqueue: func(t *testing.T, db store.Store, workspaceID, tag string) string {
			t.Helper()
			createWorkspace(t, workspaceID)
			c := scheduledConnector(t, db, workspaceID, tag, nil)
			sync := &model.ConnectorSync{ID: id26("CS-" + tag), ConnectorID: c.ID, WorkspaceID: workspaceID}
			require.NoError(t, db.EnqueueConnectorSync(ctx, sync))
			return sync.ID
		},
		claim: func(db store.Store, worker string, lease time.Duration, maxRunning int) (*turnRow, error) {
			sync, err := db.ClaimConnectorSync(ctx, worker, lease, maxRunning)
			if sync == nil {
				return nil, err
			}
			return &turnRow{sync.ID, sync.WorkspaceID}, err
		},
		end: func(t *testing.T, db store.Store, id, worker string) {
			t.Helper()
			require.NoError(t, db.FinishConnectorSync(ctx, id, worker, model.ConnectorSyncOutcome{
				Status: model.ConnectorSyncFailed, Error: "the sync failed"}))
		},
	}
}

// What a workspace whose plan ended has queued waits and holds no one else
// back; what it runs finishes; and all of it goes on once it may work again.
func TestStoppedTurns(t *testing.T) {
	ctx := context.Background()
	stopped, other := id26("STOP-WS"), id26("STOP-OTHER")
	for _, q := range append(turnQueues(), syncTurns()) {
		t.Run(q.name, func(t *testing.T) {
			db := newTestStore(t)
			running := q.enqueue(t, db, stopped, "SR")
			require.Equal(t, running, q.next(t, db, "w1", 2))
			queued := q.enqueue(t, db, stopped, "SQ")
			q.due(t, queued, time.Hour)
			late := q.enqueue(t, db, other, "SO")
			stopWork(t, stopped)

			assert.Equal(t, late, q.next(t, db, "w2", 2), "another workspace's goes past the held one, due an hour before")
			assert.Empty(t, q.next(t, db, "w3", 2), "the held one stays queued")
			switch q.table {
			case "connector_syncs":
				require.NoError(t, db.RenewConnectorSyncLease(ctx, running, "w1", time.Minute))
			case "foundry_load_jobs":
				require.NoError(t, db.RenewFoundryGraphJobLease(ctx, running, "w1", time.Minute))
			default:
				require.NoError(t, db.RenewOntologyGenerationLease(ctx, running, "w1", time.Minute))
			}
			q.end(t, db, running, "w1")
			assert.Empty(t, q.next(t, db, "w1", 2), "what ran has ended, and nothing new starts")

			startWork(t, stopped)
			assert.Equal(t, queued, q.next(t, db, "w1", 2), "it may work again, so the held one runs")
			// Its worker dies, and the plan ends before another takes it back.
			q.lapse(t, queued)
			stopWork(t, stopped)
			assert.Empty(t, q.next(t, db, "w3", 2), "a new attempt is new work")
			startWork(t, stopped)
			assert.Equal(t, queued, q.next(t, db, "w3", 2))
		})
	}
}

// Each other claim and scheduler leaves out what a workspace whose plan ended
// has due, keeps it as it is, and finds it once the workspace may work again.
func TestStoppedWorkWaits(t *testing.T) {
	ctx := context.Background()
	for name, setup := range map[string]func(t *testing.T) (workspaceID string, due func(t *testing.T) bool){
		"scheduled syncs": func(t *testing.T) (string, func(t *testing.T) bool) {
			db, ws := newTestStore(t), id26("STW-SCHED")
			createWorkspace(t, ws)
			scheduledConnector(t, db, ws, "STW", ptr(time.Now().Add(-time.Minute)))
			return ws, func(t *testing.T) bool {
				queued, err := db.QueueDueConnectorSyncs(ctx, 10, time.Minute)
				require.NoError(t, err)
				return queued > 0
			}
		},
		"refreshes": func(t *testing.T) (string, func(t *testing.T) bool) {
			f, connectorID, _ := refreshFixture(t, "STREF")
			require.NoError(t, f.db.OweFoundryRefreshes(ctx, f.ontology.WorkspaceID, connectorID, "", []string{"customers"}, time.Hour))
			return f.ontology.WorkspaceID, func(t *testing.T) bool {
				listed, err := f.db.ListDueFoundryRefreshes(ctx, time.Time{}, "", 10)
				require.NoError(t, err)
				return len(listed) > 0
			}
		},
		"re-reads": func(t *testing.T) (string, func(t *testing.T) bool) {
			f, _, _ := unreadLoad(t, "STRER", model.FoundryGraphJobBudgetExhausted, func(f foundryFixture, job *model.FoundryGraphJob, docs map[string]string) {
				for _, e := range []*model.FoundryDocumentExtraction{
					extracted(docs["a"]), extracted(docs["b"]), extracted(docs["c"]), modelFailed(docs["d"], "quota"),
				} {
					require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, "w1", e, false))
				}
			})
			return f.ontology.WorkspaceID, func(t *testing.T) bool {
				listed, err := f.db.ListFoundryRereads(ctx, rereadClasses, "", 10)
				require.NoError(t, err)
				return len(listed) > 0
			}
		},
		"file reads": func(t *testing.T) (string, func(t *testing.T) bool) {
			f := newFoundryFixture(t, "STREAD")
			f.uploadedAs(t, "STREAD", model.FoundryMediaPDF)
			return f.ontology.WorkspaceID, func(t *testing.T) bool {
				claim, err := f.db.ClaimFoundryFileRead(ctx, pdfTypes, id.New(), time.Minute, wake)
				require.NoError(t, err)
				return claim != nil
			}
		},
		"People enrichment lookups": func(t *testing.T) (string, func(t *testing.T) bool) {
			f := newFoundryFixture(t, "STENR")
			f.queuedStep(t, "STENR", time.Now().UTC().Add(time.Hour))
			return f.ontology.WorkspaceID, func(t *testing.T) bool {
				row, _, err := f.db.ClaimFoundryLoadEnrichment(ctx, "w1", enrichmentProvider, time.Minute, time.Hour, 2*time.Minute, 3)
				require.NoError(t, err)
				return row != nil
			}
		},
		"agents' schedules": func(t *testing.T) (string, func(t *testing.T) bool) {
			f := newAutomationFixture(t, "stsched")
			at := f.active(t, 1, "schedule", nil).NextFireAt
			return f.workspaceID, func(t *testing.T) bool {
				due, err := f.db.DueFoundryAutomationSchedules(ctx, 10)
				require.NoError(t, err)
				if len(due) > 0 {
					assert.Equal(t, at, due[0].NextFireAt, "the time it missed, which fires once")
				}
				return len(due) > 0
			}
		},
		"agents' event triggers": func(t *testing.T) (string, func(t *testing.T) bool) {
			f := newAutomationFixture(t, "stevent")
			f.active(t, 1, "sync_finished", ptr(id26("STCON")))
			return f.workspaceID, func(t *testing.T) bool {
				watched, err := f.db.WatchedFoundryAutomations(ctx, time.Minute, 10)
				require.NoError(t, err)
				return len(watched) > 0
			}
		},
		"audits": func(t *testing.T) (string, func(t *testing.T) bool) {
			f := newFoundryFixture(t, "STHEAL")
			f.currentLoad(t, "STHEAL-1", customerTOML)
			return f.ontology.WorkspaceID, func(t *testing.T) bool {
				due, err := f.db.DueFoundryHealOntologies(ctx, 24*time.Hour, time.Hour, 10)
				require.NoError(t, err)
				return len(due) > 0
			}
		},
		"suggestions' fills": func(t *testing.T) (string, func(t *testing.T) bool) {
			f := newResendFixture(t, "STFILL")
			f.moved(t, "STFILL")
			return f.ontology.WorkspaceID, func(t *testing.T) bool {
				due, err := f.db.DueFoundryHealFills(ctx, 10)
				require.NoError(t, err)
				return len(due) > 0
			}
		},
		"review suggestions": func(t *testing.T) (string, func(t *testing.T) bool) {
			f := newCardsFixture(t, "stadv")
			f.pass(t)
			f.adviceDue(t)
			return f.ontology.WorkspaceID, func(t *testing.T) bool { return f.adviceClaim(t, "w1") != nil }
		},
		"use case assessments": func(t *testing.T) (string, func(t *testing.T) bool) {
			f := newFoundryFixture(t, "STASS")
			w := f.workflow(t, "STASS")
			r := f.run(t, w, "STASS", ptr("who renews?"))
			_, err := testDB.Exec(`INSERT INTO foundry_workflow_run_assessments (run_id, workspace_id, ontology_id, workflow_id, status) VALUES (?, ?, ?, ?, 'queued')`,
				r.ID, w.WorkspaceID, w.OntologyID, w.ID)
			require.NoError(t, err)
			return f.ontology.WorkspaceID, func(t *testing.T) bool {
				claimed, err := f.db.ClaimFoundryWorkflowRunAssessment(ctx, "w1", time.Minute)
				if errors.Is(err, store.ErrNotFound) {
					return false
				}
				require.NoError(t, err)
				return claimed != nil
			}
		},
		"Founder's suggestions": func(t *testing.T) (string, func(t *testing.T) bool) {
			db, ws, ontology := newTestStore(t), id26("STW-SUGG"), id26("STO-SUGG")
			createWorkspace(t, ws)
			_, err := queueSuggestions(db, ws, ontology, 1)
			require.NoError(t, err)
			return ws, func(t *testing.T) bool {
				row, err := db.GetFoundryAutomationSuggestions(ctx, ontology, suggestionVersion(1))
				require.NoError(t, err)
				claimed, err := db.ClaimFoundryAutomationSuggestions(ctx, "w1", time.Minute)
				require.NoError(t, err)
				assert.Equal(t, claimed == nil, row.Held, "a read says it waits")
				return claimed != nil
			}
		},
		"Slack's history": func(t *testing.T) (string, func(t *testing.T) bool) {
			f := newSlackFixture(t, "sthist")
			f.bound(t, 1, f.feedInstall(t, 1, f.workspaceID, "T1", ""), "C1")
			return f.workspaceID, func(t *testing.T) bool { return len(dueWork(t, f.db, model.SlackSlotHistory)) > 0 }
		},
		"chat titles": func(t *testing.T) (string, func(t *testing.T) bool) {
			f := newAgentFixture(t, "sttitle")
			require.NoError(t, f.send(1, 0))
			f.settle(t, f.claimed(t))
			return f.workspaceID, func(t *testing.T) bool {
				_, err := f.db.FoundryAgentThreadToTitle(ctx, f.workspaceID, f.turnID(1))
				if !errors.Is(err, store.ErrNotFound) {
					require.NoError(t, err)
				}
				return err == nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			workspaceID, due := setup(t)
			stopWork(t, workspaceID)
			assert.False(t, due(t), "nothing starts once its plan ended")
			stopWork(t, id26("STW-ANOTHER"))
			startWork(t, workspaceID)
			assert.True(t, due(t), "it waited, whoever else's plan ended")
		})
	}
}

// A question that waited as its workspace's plan ended ends with the reason
// and costs nothing; one that runs is answered.
func TestStoppedQuestionEnds(t *testing.T) {
	ctx := context.Background()
	f := newQuestionFixture(t, "STQ")
	running := f.ask(t, 1, "")
	q, err := f.db.ClaimFoundryQuestion(ctx, "w1", f.claim(f.limits()))
	require.NoError(t, err)
	require.Equal(t, running, q.ID)
	waiting := f.ask(t, 2, "")
	stopWork(t, f.workspaceID)

	q, err = f.db.ClaimFoundryQuestion(ctx, "w2", f.claim(f.limits()))
	require.NoError(t, err)
	assert.Nil(t, q)
	ended := f.get(t, waiting)
	assert.Equal(t, model.FoundryQuestionFailed, ended.Status)
	require.NotNil(t, ended.Error)
	assert.Equal(t, "the workspace's Foundry plan ended before this ran", *ended.Error)
	assert.Zero(t, ended.Spend.USDMicros)
	assert.Zero(t, ended.ReservedMicros)
	assert.Zero(t, ended.Attempts)
	assert.NotNil(t, ended.FinishedAt)

	require.NoError(t, f.db.RenewFoundryQuestionLease(ctx, running, "w1", time.Minute))
	require.NoError(t, f.db.SettleFoundryQuestion(ctx, running, "w1", answered(1000)))
	assert.Equal(t, model.FoundryQuestionAnswered, f.get(t, running).Status)

	startWork(t, f.workspaceID)
	again := f.ask(t, 3, "")
	q, err = f.db.ClaimFoundryQuestion(ctx, "w2", f.claim(f.limits()))
	require.NoError(t, err)
	require.NotNil(t, q)
	assert.Equal(t, again, q.ID)
}

// A turn that waited as its workspace's plan ended ends with the reason and
// costs nothing, as do those held behind it; one that runs goes on.
func TestStoppedFounderTurnEnds(t *testing.T) {
	ctx := context.Background()
	f := newAgentFixture(t, "stturn")
	require.NoError(t, f.send(1, 0))
	running := f.claimed(t)
	require.NoError(t, f.send(2, 0))
	require.NoError(t, f.send(3, 2))
	require.Equal(t, model.FoundryAgentTurnHeld, f.status(t, 3))
	stopWork(t, f.workspaceID)

	none, err := f.db.ClaimFoundryAgentTurn(ctx, "w2", f.claim())
	require.NoError(t, err)
	assert.Nil(t, none)
	for _, n := range []int{2, 3} {
		ended, err := f.db.GetFoundryAgentTurn(ctx, f.workspaceID, f.turnID(n))
		require.NoError(t, err)
		assert.Equal(t, model.FoundryAgentTurnFailed, ended.Status)
		require.NotNil(t, ended.Error)
		assert.Equal(t, "the workspace's Foundry plan ended before this ran", *ended.Error)
		assert.Zero(t, ended.Spend.USDMicros)
	}
	require.NoError(t, f.db.RenewFoundryAgentTurnLease(ctx, running.ID, "w1", time.Minute))
	f.settle(t, running)
	assert.Equal(t, model.FoundryAgentTurnDone, f.status(t, 1))
}

// An agent's run in progress as its workspace's plan ends is cancelled with
// the reason at its next step, with the Founder turn that step waits on;
// another workspace's run goes on.
func TestStoppedAutomationRunIsCancelled(t *testing.T) {
	ctx := context.Background()
	f := newAutomationFixture(t, "strun")
	f.active(t, 1, "manual", nil)
	run := f.begun(t, 1, 1)
	turn, err := f.asks(run, "look")
	require.NoError(t, err)
	g := automationFixture{db: f.db, workspaceID: id26("UWS-stother"), tag: "stother"}
	createWorkspace(t, g.workspaceID)
	g.active(t, 1, "manual", nil)
	_, err = g.db.RunFoundryAutomationNow(ctx, g.run(1, 1, "manual:1"), "start", nil, automationLimits)
	require.NoError(t, err)
	stopWork(t, f.workspaceID)

	claimed, err := f.db.ClaimFoundryAutomationRun(ctx, "w2", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, g.runID(1), claimed.ID)
	stored, err := f.db.GetFoundryAutomationRun(ctx, f.workspaceID, run.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAutomationRunRunning, stored.Status, "its worker still holds it")

	_, err = testDB.Exec(`UPDATE foundry_automation_runs SET lease_until=NOW(6) - INTERVAL 1 SECOND WHERE id=?`, run.ID)
	require.NoError(t, err)
	claimed, err = f.db.ClaimFoundryAutomationRun(ctx, "w2", time.Minute)
	require.NoError(t, err)
	assert.Nil(t, claimed)
	stored, err = f.db.GetFoundryAutomationRun(ctx, f.workspaceID, run.ID)
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAutomationRunCancelled, stored.Status)
	require.NotNil(t, stored.Error)
	assert.Equal(t, "The workspace's Foundry plan ended.", *stored.Error)
	assert.Equal(t, model.FoundryAutomationNodeFailed, f.steps(t, run.ID)["look"].Status)
	assert.Equal(t, model.FoundryAgentTurnCancelled, f.turn(t, turn.ID).Status)
	a, err := f.db.GetFoundryAutomation(ctx, f.workspaceID, f.id(1))
	require.NoError(t, err)
	assert.Equal(t, model.FoundryAutomationActive, a.Status, "the agent runs again once its workspace may work")
}

// Deleting data works whatever the plan: a delete runs, goes ahead of the
// work that waits, and isn't made to give its slot to it.
func TestStoppedWorkspaceStillDeletes(t *testing.T) {
	ctx := context.Background()

	// deletes ends every delete f's ontology has queued, and is how many ran.
	deletes := func(t *testing.T, f foundryFixture, tag string) int {
		t.Helper()
		for n := 0; ; n++ {
			live := f.liveJob(t)
			if live == nil || live.Kind != model.FoundryGraphJobDelete {
				return n
			}
			job := f.claimedBy(t, "w-delete", model.FoundryGraphJobDelete)
			_, err := f.db.FinishFoundryGraphJob(ctx, job.ID, "w-delete", model.FoundryGraphJobOutcome{
				Status: model.FoundryGraphJobSucceeded, Next: next(tag + "-" + string(rune('a'+n)))})
			require.NoError(t, err)
		}
	}
	// loads is an ontology with two old loads and a current one.
	loads := func(t *testing.T, tag string) (f foundryFixture, old [2]string) {
		t.Helper()
		f = newFoundryFixture(t, tag)
		for i, n := range []string{"-1", "-2", "-3"} {
			load := f.load(t, tag+n)
			f.loaded(t, "w1")
			if i < 2 {
				old[i] = load
			}
		}
		return f, old
	}

	t.Run("a load goes, and a running delete never waits for held work", func(t *testing.T) {
		f, old := loads(t, "STD1")
		ws := f.ontology.WorkspaceID
		held := sampleOntology(t, f.db, ws, "STD1-held")
		heldJob := foundryFixture{db: f.db, ontology: held}.load(t, "STD1-held")
		backdate(t, "next_attempt_at", heldJob, time.Hour)
		waiting, err := f.db.FoundryGraphJobWaiting(ctx, time.Minute, 3)
		require.NoError(t, err)
		require.True(t, waiting)
		stopWork(t, ws)
		waiting, err = f.db.FoundryGraphJobWaiting(ctx, time.Minute, 3)
		require.NoError(t, err)
		assert.False(t, waiting, "a held job waits for no slot")

		require.NoError(t, f.db.DeleteFoundryLoad(ctx, ws, f.ontology.ID, old[0], id26("DEL-STD1")))
		assert.Equal(t, 1, deletes(t, f, "STD1"))
		assert.Equal(t, model.FoundryLoadDeleted, f.loadStatus(t, old[0]))
		assert.Equal(t, model.FoundryGraphJobQueued, foundryFixture{db: f.db, ontology: held}.liveJob(t).Status, "the held load keeps its place")
	})

	t.Run("an extract gives way, and is owed again", func(t *testing.T) {
		f, old := loads(t, "STD2")
		ws := f.ontology.WorkspaceID
		doc := f.uploaded(t, "STD2")
		require.Equal(t, model.FoundryGraphJobExtract, f.liveJob(t).Kind)
		stopWork(t, ws)
		require.NoError(t, f.db.DeleteFoundryLoad(ctx, ws, f.ontology.ID, old[0], id26("DEL-STD2a")))
		require.NoError(t, f.db.DeleteFoundryLoad(ctx, ws, f.ontology.ID, old[1], id26("DEL-STD2b")))
		assert.Equal(t, 2, deletes(t, f, "STD2"), "one delete's end queues the next, not the extract")
		for _, load := range old {
			assert.Equal(t, model.FoundryLoadDeleted, f.loadStatus(t, load))
		}
		extract := f.liveJob(t)
		require.NotNil(t, extract)
		assert.Equal(t, model.FoundryGraphJobExtract, extract.Kind)
		none, err := f.db.ClaimFoundryGraphJob(ctx, "w1", time.Minute, 3)
		require.NoError(t, err)
		assert.Nil(t, none, "it waits")
		startWork(t, ws)
		f.finish(t, "w1", "STD2-x", model.FoundryGraphJobSucceeded, doc)
	})

	t.Run("a resend gives way, and is owed again", func(t *testing.T) {
		f := newResendFixture(t, "STD3")
		ws := f.ontology.WorkspaceID
		newer := f.foundryFixture.load(t, "STD3-2")
		f.loaded(t, "w1", f.a, f.b)
		f.load, newer = newer, f.load
		require.True(t, f.approve(t, "STD3", f.held(f.a, 1, readA)))
		stopWork(t, ws)
		require.NoError(t, f.db.DeleteFoundryLoad(ctx, ws, f.ontology.ID, newer, id26("DEL-STD3")))
		assert.Equal(t, 1, deletes(t, f.foundryFixture, "STD3"))
		resend := f.liveJob(t)
		require.NotNil(t, resend)
		assert.Equal(t, model.FoundryGraphJobResend, resend.Kind)
	})

	t.Run("an apply and a refresh give way, and are owed again", func(t *testing.T) {
		for _, kind := range []model.FoundryGraphJobKind{model.FoundryGraphJobApply, model.FoundryGraphJobLoad} {
			tag := "STD4" + string(kind)[:2]
			f, connectorID, old := refreshFixture(t, tag)
			ws := f.ontology.WorkspaceID
			require.NoError(t, f.db.CreateFoundryLoad(ctx, withVersion(loadJob(f.ontology, tag+"-2"), id26("FV-R"+tag))))
			f.loaded(t, "w1")
			require.NoError(t, f.db.OweFoundryRefreshes(ctx, ws, connectorID, "", []string{"customers"}, time.Hour))
			queued, err := f.db.QueueFoundryRefresh(ctx, ws, f.ontology.ID, &model.FoundryGraphJob{ID: id26("RJ-" + tag), Kind: kind})
			require.NoError(t, err)
			require.True(t, queued)
			require.Nil(t, f.ontologyNow(t).RefreshDueAt)
			stopWork(t, ws)
			require.NoError(t, f.db.DeleteFoundryLoad(ctx, ws, f.ontology.ID, old, id26("DEL-"+tag)))
			deletes(t, f, tag)
			assert.Equal(t, model.FoundryLoadDeleted, f.loadStatus(t, old))
			assert.NotNil(t, f.ontologyNow(t).RefreshDueAt, "%s", kind)
		}
	})

	t.Run("a load a person asked for keeps its place until they cancel it", func(t *testing.T) {
		f, old := loads(t, "STD5")
		ws := f.ontology.WorkspaceID
		mine := f.load(t, "STD5-mine")
		stopWork(t, ws)
		require.NoError(t, f.db.DeleteFoundryLoad(ctx, ws, f.ontology.ID, old[0], id26("DEL-STD5")))
		assert.Equal(t, mine, f.liveJob(t).LoadID)
		assert.Equal(t, model.FoundryLoadDeleting, f.loadStatus(t, old[0]))
		require.NoError(t, f.db.CancelFoundryLoad(ctx, ws, f.ontology.ID, mine, id26("DEL-STD5b")))
		assert.Equal(t, 2, deletes(t, f, "STD5"))
		assert.Equal(t, model.FoundryLoadDeleted, f.loadStatus(t, old[0]))
		assert.Equal(t, model.FoundryLoadDeleted, f.loadStatus(t, mine))
	})

	t.Run("an ontology goes with its loads", func(t *testing.T) {
		f, old := loads(t, "STD6")
		f.uploaded(t, "STD6")
		stopWork(t, f.ontology.WorkspaceID)
		require.NoError(t, f.db.DeleteFoundryOntology(ctx, f.ontology.WorkspaceID, f.ontology.ID, id26("DEL-STD6")))
		for n := 0; ; n++ {
			job, err := f.db.ClaimFoundryGraphJob(ctx, "w1", time.Minute, 3)
			require.NoError(t, err)
			if job == nil {
				break
			}
			require.Equal(t, model.FoundryGraphJobDelete, job.Kind)
			_, err = f.db.FinishFoundryGraphJob(ctx, job.ID, "w1", model.FoundryGraphJobOutcome{
				Status: model.FoundryGraphJobSucceeded, Next: next("STD6-" + string(rune('a'+n)))})
			require.NoError(t, err)
		}
		for _, load := range old {
			var status string
			require.NoError(t, testDB.QueryRow(`SELECT status FROM foundry_loads WHERE id=?`, load).Scan(&status))
			assert.Equal(t, string(model.FoundryLoadDeleted), status)
		}
	})
}

// Withdrawn People enrichment leaves the graph whatever the plan: the clean
// load a purge queues runs, and the loads holding the profiles go before
// whatever waits.
func TestStoppedWorkspaceStillPurges(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "STP")
	ws := f.ontology.WorkspaceID
	dirty := f.claimedLoad(t, "STP-1")
	_, err := f.db.StartFoundryLoadEnrichment(ctx, "graph", dirty)
	require.NoError(t, err)
	require.NoError(t, f.db.EndPreparedFoundryLoadEnrichment(ctx, dirty.LoadID, "graph", model.FoundryEnrichmentPrepared{
		End: model.EndFoundryEnrichment(model.FoundryEnrichmentDone), CarriedKey: "carried", ResultsKey: "results",
		Applied: model.FoundryEnrichmentApplied{Key: "carried", SHA256: "cc"},
	}))
	_, err = f.db.FinishFoundryGraphJob(ctx, dirty.ID, "graph", model.FoundryGraphJobOutcome{
		Status: model.FoundryGraphJobSucceeded, IngestDone: true, Next: next("STP-1")})
	require.NoError(t, err)
	stopWork(t, ws)
	require.NoError(t, f.db.SetFoundryEnrichmentConsent(ctx, consent(ws, "off", false, 0)))

	advance := func(n string) model.FoundryEnrichmentPurgeStep {
		t.Helper()
		step, err := f.db.AdvanceFoundryEnrichmentPurge(ctx, f.ontology.ID, &model.FoundryGraphJob{ID: id26("FJ-STP-" + n)}, id26("FN-STP-"+n), 24*time.Hour, 3)
		require.NoError(t, err)
		return step
	}
	require.Equal(t, model.FoundryEnrichmentPurgeQueued, advance("clean"))
	clean := f.claimedBy(t, "graph", model.FoundryGraphJobLoad)
	_, err = f.db.StartFoundryLoadEnrichment(ctx, "graph", clean)
	require.NoError(t, err)
	require.NoError(t, f.db.EndPreparedFoundryLoadEnrichment(ctx, clean.LoadID, "graph", model.FoundryEnrichmentPrepared{
		End: model.EndFoundryEnrichment(model.FoundryEnrichmentOff), Applied: model.FoundryEnrichmentNone}))
	_, err = f.db.FinishFoundryGraphJob(ctx, clean.ID, "graph", model.FoundryGraphJobOutcome{
		Status: model.FoundryGraphJobSucceeded, IngestDone: true, Next: next("STP-2")})
	require.NoError(t, err)
	require.Equal(t, model.FoundryEnrichmentPurgeDone, advance("done"))
	job := f.claimedBy(t, "graph", model.FoundryGraphJobDelete)
	assert.Equal(t, dirty.LoadID, job.LoadID)
}

// What a sync holds on the source is given back once its workspace's plan
// ended: a replication slot no sync reads keeps the log until the customer's
// disk fills.
func TestStoppedWorkspaceGivesBackSlots(t *testing.T) {
	ctx := context.Background()
	const slot = `{"slot":"helix_foundry_x","lsn":"0/16B3748"}`
	rows := int64(1)
	synced := model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded, RowsSynced: &rows}
	db, ws := newTestStore(t), id26("STSLOT")
	createWorkspace(t, ws)
	followed := cdcConnector(t, db, ws, "stslot", "postgres", slot, synced)
	names := func(list []*model.Connector, err error) []string {
		t.Helper()
		require.NoError(t, err)
		ids := []string{}
		for _, c := range list {
			ids = append(ids, c.ID)
		}
		return ids
	}
	stranded := func() []string { return names(db.ListStrandedConnectorCursors(ctx, []string{"postgres"}, 10)) }
	first := func() []string { return names(db.ListCancelledFirstReads(ctx, []string{"postgres"}, time.Hour, 10)) }
	cursor := func() json.RawMessage {
		t.Helper()
		c, err := db.GetConnector(ctx, ws, followed.ID)
		require.NoError(t, err)
		return c.ChangeCursor
	}

	// A sync running as the plan ends finishes with the slot.
	require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("STS-2"), ConnectorID: followed.ID, WorkspaceID: ws}))
	assert.Empty(t, stranded())
	_, err := db.ClaimConnectorSync(ctx, "w1", time.Minute, 1)
	require.NoError(t, err)
	stopWork(t, ws)
	assert.Empty(t, stranded(), "the running sync reads it")
	require.NoError(t, db.ClearConnectorCursor(ctx, followed.ID, json.RawMessage(slot)))
	require.NotNil(t, cursor())
	require.NoError(t, db.FinishConnectorSync(ctx, id26("STS-2"), "w1", synced))
	assert.Equal(t, []string{followed.ID}, stranded())

	// One queued since only waits, so the slot goes and it will read in full.
	require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("STS-3"), ConnectorID: followed.ID, WorkspaceID: ws}))
	assert.Equal(t, []string{followed.ID}, stranded(), "a held sync may never read it")
	require.NoError(t, db.ClearConnectorCursor(ctx, followed.ID, json.RawMessage(slot)))
	assert.Nil(t, cursor())
	assert.Empty(t, stranded())

	// A first read that failed once took a slot no cursor names, and waits
	// for a retry that is held.
	startWork(t, ws)
	require.NoError(t, db.DeleteConnector(ctx, ws, followed.ID))
	_, err = testDB.Exec(`DELETE FROM connector_syncs WHERE id=?`, id26("STS-3"))
	require.NoError(t, err)
	fresh := &model.Connector{ID: id26("STS-first"), WorkspaceID: ws, Kind: "postgres", Name: "First read", Config: json.RawMessage(`{}`),
		SecretCiphertext: []byte("sealed"), SecretKeyID: "k1", SecretHint: "h"}
	require.NoError(t, db.CreateConnector(ctx, fresh))
	require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("STS-4"), ConnectorID: fresh.ID, WorkspaceID: ws}))
	stopWork(t, ws)
	assert.Empty(t, first(), "no attempt of it began, so it holds nothing")
	startWork(t, ws)
	_, err = db.ClaimConnectorSync(ctx, "w1", time.Minute, 1)
	require.NoError(t, err)
	stopWork(t, ws)
	assert.Empty(t, first(), "its attempt runs")
	retry := time.Now().Add(time.Minute)
	require.NoError(t, db.FinishConnectorSync(ctx, id26("STS-4"), "w1", model.ConnectorSyncOutcome{RetryAt: &retry, Error: "timed out"}))
	assert.Equal(t, []string{fresh.ID}, first())
	_, err = testDB.Exec(`UPDATE connector_syncs SET next_attempt_at=NOW(6) - INTERVAL 2 HOUR WHERE id=?`, id26("STS-4"))
	require.NoError(t, err)
	assert.Empty(t, first(), "once is enough")
	startWork(t, ws)
	_, err = testDB.Exec(`UPDATE connector_syncs SET next_attempt_at=NOW(6) WHERE id=?`, id26("STS-4"))
	require.NoError(t, err)
	assert.Empty(t, first(), "its retry takes the slot up again")
}

// withVersion is job, a load of version.
func withVersion(job *model.FoundryGraphJob, version string) *model.FoundryGraphJob {
	job.VersionID = version
	return job
}
