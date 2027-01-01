package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sync"
	"testing"
	"time"
)

func TestOntologyGenerationQueue(t *testing.T) {
	workspaceID, ontologyID := id26("GEN-WS"), id26("GEN-ONT")
	goal, title := "customer billing health", "Customer billing health"
	newGeneration := func(suffix string) *model.OntologyGeneration {
		return &model.OntologyGeneration{
			ID: id26("GEN-" + suffix), WorkspaceID: workspaceID, OntologyID: ontologyID, Goal: &goal, Title: &title,
			Input: model.OntologyGenerationInput{
				Tables:        []model.OntologyGenerationTable{{ConnectorID: id26("GEN-CONN"), Table: "customers", SyncID: id26("GEN-SYNC")}},
				BaseVersionID: id26("GEN-BASE"),
			},
		}
	}
	draft := func(suffix string) *model.OntologyVersion {
		genID := id26("GEN-" + suffix)
		return &model.OntologyVersion{
			ID: id26("GEN-V-" + suffix), WorkspaceID: workspaceID, OntologyID: ontologyID, Source: model.OntologySourceGenerated,
			Format: model.OntologyFormatAgentBundle, GenerationID: &genID, Definition: json.RawMessage(`{"format":"agent_bundle"}`),
			DocumentSetIDs: &[]string{},
		}
	}
	// Every generation queues under the workspace's lock, so its workspace exists.
	const perHour = 10
	newStore := func(t *testing.T) store.Store {
		db := newTestStore(t)
		createWorkspace(t, workspaceID)
		return db
	}
	succeeded := func(suffix string) model.OntologyGenerationOutcome {
		return model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationSucceeded, Result: draft(suffix), Model: "claude-opus-5-5", InputTokens: 1000, OutputTokens: 100,
		}
	}

	// Two generations of one ontology would draft from the same base and race;
	// another ontology of the workspace drafts on its own.
	t.Run("keeps one live generation per ontology", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		ontologyID = sampleOntology(t, db, workspaceID, "GEN-ONT").ID
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, newGeneration("A"), perHour))
		assert.ErrorIs(t, db.EnqueueOntologyGeneration(ctx, newGeneration("B"), perHour), store.ErrConflict)

		other := newGeneration("O")
		other.OntologyID, other.Goal, other.Title = sampleOntology(t, db, workspaceID, "GEN-ONT-OTHER").ID, nil, nil
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, other, perHour))

		active, err := db.GetActiveOntologyGeneration(ctx, ontologyID)
		require.NoError(t, err)
		assert.Equal(t, id26("GEN-A"), active.ID)
		assert.Equal(t, goal, *active.Goal)
		assert.Equal(t, title, *active.Title)
		untitled, err := db.GetActiveOntologyGeneration(ctx, other.OntologyID)
		require.NoError(t, err)
		assert.Nil(t, untitled.Goal)
		assert.Nil(t, untitled.Title, "a generation without a goal has no title")
		assert.Equal(t, newGeneration("A").Input, active.Input)

		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		require.Equal(t, id26("GEN-A"), claimed.ID)
		require.NoError(t, db.FinishOntologyGeneration(ctx, claimed.ID, "worker-1", succeeded("A")))
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, newGeneration("B"), perHour), "a finished generation no longer blocks the next")
	})

	// Drafts and revisions wait apart in their lanes, or together in the one
	// lane, the one due longest first.
	t.Run("claims by lane", func(t *testing.T) {
		ctx := context.Background()
		for _, tc := range []struct {
			lanes []model.OntologyGenerationLane
			want  []string
		}{
			{[]model.OntologyGenerationLane{model.OntologyDraftLane, model.OntologyRevisionLane}, []string{"L2", "L1"}},
			{[]model.OntologyGenerationLane{model.OntologyAnyLane, model.OntologyAnyLane}, []string{"L1", "L2"}},
		} {
			db := newStore(t)
			revision := newGeneration("L1")
			revision.OntologyID = sampleOntology(t, db, workspaceID, "GEN-ONT-L1").ID
			revision.Input.BaseVersionID = ""
			revision.Input.Revise = &model.OntologyRevision{ParentVersionID: id26("GEN-PARENT"), DryRun: true,
				Change: model.OntologyEdits{model.OntologyRemove{ItemID: "rule.old"}}}
			require.NoError(t, db.EnqueueOntologyGeneration(ctx, revision, perHour))
			draft := newGeneration("L2")
			draft.OntologyID = sampleOntology(t, db, workspaceID, "GEN-ONT-L2").ID
			require.NoError(t, db.EnqueueOntologyGeneration(ctx, draft, perHour))
			for i, lane := range tc.lanes {
				claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, lane, 100)
				require.NoError(t, err)
				require.NotNil(t, claimed)
				assert.Equal(t, id26("GEN-"+tc.want[i]), claimed.ID)
			}
		}
	})

	// Generations spend on the model whatever becomes of them, so every one
	// started in the last hour counts, across the workspace's ontologies.
	t.Run("caps the generations a workspace starts in an hour", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		of := func(ontology string) *model.OntologyGeneration {
			gen := newGeneration(ontology)
			gen.OntologyID = sampleOntology(t, db, workspaceID, "GEN-ONT-"+ontology).ID
			return gen
		}
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, of("1"), 2))
		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		require.NoError(t, db.FinishOntologyGeneration(ctx, claimed.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationFailed, Error: "not valid",
		}))
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, of("2"), 2))
		third := of("3")
		assert.ErrorIs(t, db.EnqueueOntologyGeneration(ctx, third, 2), store.ErrLimitExceeded, "a failed generation still counts")
		_, err = db.GetActiveOntologyGeneration(ctx, third.OntologyID)
		assert.ErrorIs(t, err, store.ErrNotFound, "a refused generation is not queued")

		otherWorkspace := newGeneration("4")
		otherWorkspace.WorkspaceID = id26("GEN-WS-OTHER")
		createWorkspace(t, otherWorkspace.WorkspaceID)
		otherWorkspace.OntologyID = sampleOntology(t, db, otherWorkspace.WorkspaceID, "GEN-ONT-4").ID
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, otherWorkspace, 2), "another workspace has its own count")

		_, err = testDB.Exec(`UPDATE foundry_ontology_generations SET created_at=NOW(6) - INTERVAL 2 HOUR WHERE workspace_id=?`, workspaceID)
		require.NoError(t, err)
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, third, 2), "an hour later the count starts again")
	})

	// A revision runs the engine, not the model: it queues past the cap and
	// leaves the count alone.
	t.Run("leaves revisions outside the cap", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		of := func(suffix string, revise bool) *model.OntologyGeneration {
			gen := newGeneration(suffix)
			gen.OntologyID = sampleOntology(t, db, workspaceID, "GEN-ONT-"+suffix).ID
			if revise {
				gen.Input.Revise = &model.OntologyRevision{ParentVersionID: id26("GEN-PARENT"), Change: model.OntologyEdits{model.OntologyRemove{ItemID: "rule.old"}}}
			}
			return gen
		}
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, of("REV-1", true), 1))
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, of("1", false), 1), "a revision doesn't count")
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, of("REV-2", true), 1), "nor is it capped")
		assert.ErrorIs(t, db.EnqueueOntologyGeneration(ctx, of("2", false), 1), store.ErrLimitExceeded)
	})

	// The count and the insert share the workspace's lock, so racing requests
	// can't all see room under the cap.
	t.Run("holds the cap under concurrent requests", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		const requests, limit = 8, 3
		gens := make([]*model.OntologyGeneration, requests)
		for i := range gens {
			gens[i] = newGeneration(fmt.Sprintf("R%d", i))
			gens[i].OntologyID = sampleOntology(t, db, workspaceID, fmt.Sprintf("GEN-ONT-R%d", i)).ID
		}
		errs := make(chan error, requests)
		var wait sync.WaitGroup
		for _, gen := range gens {
			wait.Add(1)
			go func() {
				defer wait.Done()
				errs <- db.EnqueueOntologyGeneration(ctx, gen, limit)
			}()
		}
		wait.Wait()
		close(errs)
		queued := 0
		for err := range errs {
			if err == nil {
				queued++
				continue
			}
			assert.ErrorIs(t, err, store.ErrLimitExceeded)
		}
		assert.Equal(t, limit, queued)
	})

	t.Run("refuses a workspace that is gone and a cap below one", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		gone := newGeneration("A")
		gone.WorkspaceID = id26("GEN-WS-GONE")
		assert.ErrorIs(t, db.EnqueueOntologyGeneration(ctx, gone, perHour), store.ErrNotFound)
		assert.Error(t, db.EnqueueOntologyGeneration(ctx, newGeneration("A"), 0))
		_, err := db.GetActiveOntologyGeneration(ctx, ontologyID)
		assert.ErrorIs(t, err, store.ErrNotFound)
	})

	// GenerateOntology titles a generation once the cap has admitted it.
	t.Run("titles a queued generation", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		ontologyID = sampleOntology(t, db, workspaceID, "GEN-ONT").ID
		gen := newGeneration("A")
		gen.Title = nil
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, gen, perHour))
		require.NoError(t, db.SetOntologyGenerationTitle(ctx, gen.ID, "Billing health"))
		got, err := db.GetOntologyGeneration(ctx, ontologyID, gen.ID)
		require.NoError(t, err)
		assert.Equal(t, "Billing health", *got.Title)
		assert.ErrorIs(t, db.SetOntologyGenerationTitle(ctx, id26("GEN-NONE"), "Billing health"), store.ErrNotFound)
	})

	// The draft and the generation's result are written together, and the draft is not made current.
	t.Run("stores the draft with the result", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		ontologyID = sampleOntology(t, db, workspaceID, "GEN-ONT").ID
		ontology := sampleOntology(t, db, workspaceID, "GEN")
		gen := newGeneration("A")
		gen.OntologyID = ontology.ID
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, gen, perHour))
		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		result := succeeded("A")
		result.Result.OntologyID = ontology.ID
		require.NoError(t, db.FinishOntologyGeneration(ctx, claimed.ID, "worker-1", result))

		stored, err := db.GetOntologyGeneration(ctx, ontology.ID, claimed.ID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationSucceeded, stored.Status)
		assert.Equal(t, id26("GEN-V-A"), *stored.ResultVersionID)
		assert.Equal(t, "claude-opus-5-5", *stored.Model)
		assert.NotNil(t, stored.FinishedAt)
		version, err := db.GetOntologyVersion(ctx, ontology.ID, id26("GEN-V-A"))
		require.NoError(t, err)
		assert.Equal(t, 1, version.Version)
		assert.Equal(t, claimed.ID, *version.GenerationID)
		assert.Equal(t, model.OntologyFormatAgentBundle, version.Format, "the draft keeps the format its generator wrote")
		_, err = db.GetCurrentOntologyVersion(ctx, ontology.ID)
		assert.ErrorIs(t, err, store.ErrNotFound, "a draft is never made current")
	})

	t.Run("stores nothing for a worker that lost the lease", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		ontologyID = sampleOntology(t, db, workspaceID, "GEN-ONT").ID
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, newGeneration("A"), perHour))
		first, err := db.ClaimOntologyGeneration(ctx, "worker-1", -time.Second, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		second, err := db.ClaimOntologyGeneration(ctx, "worker-2", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		require.NotNil(t, second, "an expired lease is claimable")
		assert.Equal(t, 2, second.Attempts)

		assert.ErrorIs(t, db.FinishOntologyGeneration(ctx, first.ID, "worker-1", succeeded("A")), store.ErrNotFound)
		_, err = db.GetOntologyVersion(ctx, ontologyID, id26("GEN-V-A"))
		assert.ErrorIs(t, err, store.ErrNotFound, "the lost attempt's draft was rolled back")
		again, err := db.ClaimOntologyGeneration(ctx, "worker-3", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		assert.Nil(t, again, "a live lease is not claimable")
	})

	// A generation of an ontology deleted while it is queued or running can't
	// store its draft. Deleting ends it, so no worker claims it and pays for
	// its turn again; the one running loses its lease and stores nothing.
	t.Run("ends with its ontology's delete", func(t *testing.T) {
		for _, running := range []bool{false, true} {
			t.Run(map[bool]string{false: "queued", true: "running"}[running], func(t *testing.T) {
				ctx := context.Background()
				db := newStore(t)
				ontologyID = sampleOntology(t, db, workspaceID, "GEN-ONT").ID
				require.NoError(t, db.EnqueueOntologyGeneration(ctx, newGeneration("A"), perHour))
				if running {
					_, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
					require.NoError(t, err)
				}
				require.NoError(t, db.DeleteFoundryOntology(ctx, workspaceID, ontologyID, id26("GEN-DEL")))
				gen, err := db.GetOntologyGeneration(ctx, ontologyID, id26("GEN-A"))
				require.NoError(t, err)
				assert.Equal(t, model.OntologyGenerationFailed, gen.Status)
				assert.Equal(t, "the ontology was deleted", *gen.Error)
				assert.Nil(t, gen.LeaseOwner)
				_, err = db.GetActiveOntologyGeneration(ctx, ontologyID)
				assert.ErrorIs(t, err, store.ErrNotFound)
				assert.ErrorIs(t, db.RenewOntologyGenerationLease(ctx, gen.ID, "worker-1", time.Minute), store.ErrNotFound)
				assert.ErrorIs(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", succeeded("A")), store.ErrNotFound)
				_, err = db.GetOntologyVersion(ctx, ontologyID, id26("GEN-V-A"))
				assert.ErrorIs(t, err, store.ErrNotFound, "no draft for a deleted ontology")
				again, err := db.ClaimOntologyGeneration(ctx, "worker-2", -time.Second, model.OntologyDraftLane, 100)
				require.NoError(t, err)
				assert.Nil(t, again, "nothing left to run")
			})
		}
	})

	// A generation asked for as its ontology is deleted (GenerateOntology
	// reads it live, then the document sets and tables) can't be queued once
	// the delete went first: it could never store its draft, and workers
	// would claim it, and pay for its turn, forever. A revision skips the
	// workspace's lock, not the ontology's.
	t.Run("refuses an ontology deleted first", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		ontologyID = sampleOntology(t, db, workspaceID, "GEN-ONT").ID
		require.NoError(t, db.DeleteFoundryOntology(ctx, workspaceID, ontologyID, id26("GEN-DEL")))
		revision := newGeneration("R")
		revision.Input.Revise = &model.OntologyRevision{ParentVersionID: id26("GEN-PARENT"), Change: model.OntologyEdits{model.OntologyRemove{ItemID: "rule.old"}}}
		for _, gen := range []*model.OntologyGeneration{newGeneration("A"), revision} {
			assert.ErrorIs(t, db.EnqueueOntologyGeneration(ctx, gen, perHour), store.ErrNotFound)
			_, err := db.GetOntologyGeneration(ctx, ontologyID, gen.ID)
			assert.ErrorIs(t, err, store.ErrNotFound, "nothing queued")
		}
		elsewhere := newGeneration("B")
		elsewhere.OntologyID = sampleOntology(t, db, id26("GEN-WS-OTHER"), "GEN-ONT-ELSEWHERE").ID
		assert.ErrorIs(t, db.EnqueueOntologyGeneration(ctx, elsewhere, perHour), store.ErrNotFound, "another workspace's ontology")
		again, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		assert.Nil(t, again, "nothing to run")
	})

	// A retry's error says why the attempt before failed and that the
	// generation waits: neither is true of the attempt a claim starts.
	t.Run("a claim from the queue clears the retry's error", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		ontologyID = sampleOntology(t, db, workspaceID, "GEN-ONT").ID
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, newGeneration("A"), perHour))
		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyAnyLane, 100)
		require.NoError(t, err)
		due := time.Now().Add(-time.Minute)
		require.NoError(t, db.FinishOntologyGeneration(ctx, claimed.ID, "worker-1", model.OntologyGenerationOutcome{
			RetryAt: &due, Error: "Claude is unavailable",
		}))
		waiting, err := db.GetActiveOntologyGeneration(ctx, ontologyID)
		require.NoError(t, err)
		require.NotNil(t, waiting.Error, "a queued retry says why it waits")
		assert.Equal(t, "Claude is unavailable", *waiting.Error)

		retried, err := db.ClaimOntologyGeneration(ctx, "worker-2", time.Minute, model.OntologyAnyLane, 100)
		require.NoError(t, err)
		require.NotNil(t, retried)
		assert.Equal(t, model.OntologyGenerationRunning, retried.Status)
		assert.Nil(t, retried.Error, "the claimed generation says what the row says")
		stored, err := db.GetActiveOntologyGeneration(ctx, ontologyID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationRunning, stored.Status)
		assert.Nil(t, stored.Error, "a running attempt shows no earlier attempt's error")
	})

	// A running generation whose lease ran out recorded nothing of the
	// attempt before: its worker was killed, or the store refused what it
	// ended with. The claim that takes it back says so, so an agent reading
	// attempts rise never finds them rising with no word. Only this claim
	// writes it: one from the queue leaves a running attempt no error.
	t.Run("says so when it takes back a lapsed lease", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		ontologyID = sampleOntology(t, db, workspaceID, "GEN-ONT").ID
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, newGeneration("A"), perHour))
		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", -time.Second, model.OntologyAnyLane, 100)
		require.NoError(t, err)
		assert.Nil(t, claimed.Error, "a first attempt has nothing to say")
		again, err := db.ClaimOntologyGeneration(ctx, "worker-2", -time.Second, model.OntologyAnyLane, 100)
		require.NoError(t, err)
		require.NotNil(t, again)
		assert.Equal(t, 2, again.Attempts)
		require.NotNil(t, again.Error, "the claimed generation says what the row says")
		assert.Equal(t, model.OntologyGenerationLapsed, *again.Error)
		stored, err := db.GetActiveOntologyGeneration(ctx, ontologyID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationRunning, stored.Status)
		assert.Equal(t, 2, stored.Attempts)
		require.NotNil(t, stored.Error)
		assert.Equal(t, model.OntologyGenerationLapsed, *stored.Error)

		// Whatever the row held: the note is of the attempt before this one.
		_, err = testDB.ExecContext(ctx, `UPDATE foundry_ontology_generations SET error='written while it ran' WHERE id=?`, claimed.ID)
		require.NoError(t, err)
		third, err := db.ClaimOntologyGeneration(ctx, "worker-3", time.Minute, model.OntologyAnyLane, 100)
		require.NoError(t, err)
		require.NotNil(t, third)
		assert.Equal(t, 3, third.Attempts)
		assert.Equal(t, model.OntologyGenerationLapsed, *third.Error)

		// The attempt that then records an outcome replaces it.
		require.NoError(t, db.FinishOntologyGeneration(ctx, third.ID, "worker-3", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationFailed, Error: "not valid",
		}))
		ended, err := db.GetOntologyGeneration(ctx, ontologyID, third.ID)
		require.NoError(t, err)
		assert.Equal(t, "not valid", *ended.Error)
		assert.Equal(t, 3, ended.Attempts, "a failure that ran is counted")
	})

	// A worker that stops ends its attempt itself: that is no failure of the
	// generation's, so the attempt is given back, with the reason it waits.
	t.Run("gives an uncounted retry's attempt back", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		ontologyID = sampleOntology(t, db, workspaceID, "GEN-ONT").ID
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, newGeneration("A"), perHour))
		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyAnyLane, 100)
		require.NoError(t, err)
		require.Equal(t, 1, claimed.Attempts)
		due := time.Now().Add(-time.Minute)
		require.NoError(t, db.FinishOntologyGeneration(ctx, claimed.ID, "worker-1", model.OntologyGenerationOutcome{
			RetryAt: &due, Uncounted: true, Error: "Helix restarted during the attempt; Helix will retry", InputTokens: 300, OutputTokens: 30,
		}))
		waiting, err := db.GetActiveOntologyGeneration(ctx, ontologyID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationQueued, waiting.Status)
		assert.Equal(t, 0, waiting.Attempts, "the stopped attempt is given back")
		require.NotNil(t, waiting.Error)
		assert.Equal(t, "Helix restarted during the attempt; Helix will retry", *waiting.Error)
		assert.Equal(t, 300, *waiting.InputTokens, "what it spent is still recorded")

		retried, err := db.ClaimOntologyGeneration(ctx, "worker-2", time.Minute, model.OntologyAnyLane, 100)
		require.NoError(t, err)
		require.NotNil(t, retried)
		assert.Equal(t, 1, retried.Attempts)
		// A counted retry keeps its attempt, as before.
		require.NoError(t, db.FinishOntologyGeneration(ctx, retried.ID, "worker-2", model.OntologyGenerationOutcome{
			RetryAt: &due, Error: "Claude is unavailable",
		}))
		counted, err := db.GetActiveOntologyGeneration(ctx, ontologyID)
		require.NoError(t, err)
		assert.Equal(t, 1, counted.Attempts)

		// Never below none, whatever the row holds.
		third, err := db.ClaimOntologyGeneration(ctx, "worker-3", time.Minute, model.OntologyAnyLane, 100)
		require.NoError(t, err)
		require.NotNil(t, third)
		_, err = testDB.ExecContext(ctx, `UPDATE foundry_ontology_generations SET attempts=0 WHERE id=?`, third.ID)
		require.NoError(t, err)
		require.NoError(t, db.FinishOntologyGeneration(ctx, third.ID, "worker-3", model.OntologyGenerationOutcome{RetryAt: &due, Uncounted: true}))
		floor, err := db.GetActiveOntologyGeneration(ctx, ontologyID)
		require.NoError(t, err)
		assert.Equal(t, 0, floor.Attempts)
	})

	// The claim past max_attempts runs nothing and fails the generation: it
	// is given back, so attempts agrees with "gave up after N attempts".
	t.Run("an unrun failure reads the attempts that ran", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		ontologyID = sampleOntology(t, db, workspaceID, "GEN-ONT").ID
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, newGeneration("A"), perHour))
		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyAnyLane, 100)
		require.NoError(t, err)
		_, err = testDB.ExecContext(ctx, `UPDATE foundry_ontology_generations SET attempts=4 WHERE id=?`, claimed.ID)
		require.NoError(t, err)
		require.NoError(t, db.FinishOntologyGeneration(ctx, claimed.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationFailed, Unrun: true, Error: "the last attempt stopped without finishing; Helix gave up after 3 attempts",
		}))
		ended, err := db.GetOntologyGeneration(ctx, ontologyID, claimed.ID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationFailed, ended.Status)
		assert.Equal(t, 3, ended.Attempts)
		assert.Equal(t, "the last attempt stopped without finishing; Helix gave up after 3 attempts", *ended.Error)
	})

	// An attempt is given back only by a retry (the worker stopped it) or by
	// the failure of a claim that ran nothing. Whatever else says so, or any
	// outcome that doesn't hold together, is refused the same whenever it is
	// sent (ErrInvalidOutcome), and stores nothing.
	t.Run("refuses an outcome that doesn't hold together, for good", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		ontologyID = sampleOntology(t, db, workspaceID, "GEN-ONT").ID
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, newGeneration("A"), perHour))
		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyAnyLane, 100)
		require.NoError(t, err)
		due := time.Now().Add(time.Minute)
		uncounted, unrun := succeeded("A"), succeeded("A")
		uncounted.Uncounted, unrun.Unrun = true, true
		noScope, noFormat := succeeded("A"), succeeded("A")
		noScope.Result.DocumentSetIDs, noFormat.Result.Format = nil, "toml"
		for name, outcome := range map[string]model.OntologyGenerationOutcome{
			"an uncounted success":       uncounted,
			"an unrun success":           unrun,
			"an uncounted failure":       {Status: model.OntologyGenerationFailed, Uncounted: true},
			"an unrun retry":             {RetryAt: &due, Unrun: true},
			"needs input without asking": {Status: model.OntologyGenerationNeedsInput},
			"asking without state": {Status: model.OntologyGenerationNeedsInput, Asked: &model.OntologyGenerationAsked{
				Questions: []model.OntologyQuestion{{Question: agentquestion.Question{ID: "q1", Text: "?", Blocking: true}}}}},
			"no status":                        {},
			"a draft without a scope":          noScope,
			"a draft of no format Helix knows": noFormat,
		} {
			err := db.FinishOntologyGeneration(ctx, claimed.ID, "worker-1", outcome)
			assert.ErrorIs(t, err, store.ErrInvalidOutcome, name)
			assert.NotErrorIs(t, err, store.ErrNotFound, name)
		}
		stored, err := db.GetActiveOntologyGeneration(ctx, ontologyID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationRunning, stored.Status, "nothing was stored")
		assert.Equal(t, 1, stored.Attempts)
		_, err = db.GetOntologyVersion(ctx, ontologyID, id26("GEN-V-A"))
		assert.ErrorIs(t, err, store.ErrNotFound, "a refused draft is rolled back")
		// The same worker can still record what the attempt ended as.
		require.NoError(t, db.FinishOntologyGeneration(ctx, claimed.ID, "worker-1", succeeded("A")))
	})

	// While it was live its error said why its last attempt ended and that
	// Helix would run it again. Cancelled, it never is.
	t.Run("a cancel clears a retry's error", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		ontologyID = sampleOntology(t, db, workspaceID, "GEN-ONT").ID
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, newGeneration("A"), perHour))
		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyAnyLane, 100)
		require.NoError(t, err)
		due := time.Now().Add(time.Hour)
		require.NoError(t, db.FinishOntologyGeneration(ctx, claimed.ID, "worker-1", model.OntologyGenerationOutcome{
			RetryAt: &due, Error: "Claude is unavailable; Helix will retry",
		}))
		require.NoError(t, db.CancelOntologyGeneration(ctx, ontologyID, claimed.ID))
		ended, err := db.GetOntologyGeneration(ctx, ontologyID, claimed.ID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationCancelled, ended.Status)
		assert.Nil(t, ended.Error)
	})

	// Every attempt is billed, so retries add to the totals rather than replace them.
	t.Run("adds up tokens across a retry and a failure", func(t *testing.T) {
		ctx := context.Background()
		db := newStore(t)
		ontologyID = sampleOntology(t, db, workspaceID, "GEN-ONT").ID
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, newGeneration("A"), perHour))
		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		// Due a minute ago, so a test database whose clock lags the host's still finds it due.
		due := time.Now().Add(-time.Minute)
		require.NoError(t, db.FinishOntologyGeneration(ctx, claimed.ID, "worker-1", model.OntologyGenerationOutcome{
			RetryAt: &due, Error: "Claude is unavailable", Model: "claude-opus-5-5", ModelProvider: "anthropic", InputTokens: 300, OutputTokens: 30,
		}))
		retried, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		require.NotNil(t, retried)
		require.NoError(t, db.FinishOntologyGeneration(ctx, retried.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationFailed, Error: "not valid", InputTokens: 500, OutputTokens: 50,
		}))

		list, err := db.ListOntologyGenerations(ctx, ontologyID, 10)
		require.NoError(t, err)
		require.Len(t, list, 1)
		got := list[0]
		assert.Equal(t, model.OntologyGenerationFailed, got.Status)
		assert.Equal(t, "not valid", *got.Error)
		assert.Equal(t, 800, *got.InputTokens)
		assert.Equal(t, 80, *got.OutputTokens)
		assert.Equal(t, "claude-opus-5-5", *got.Model, "a failure without a model keeps the one recorded")
		var provider sql.NullString
		require.NoError(t, testDB.QueryRowContext(ctx, `SELECT model_provider FROM foundry_ontology_generations WHERE id=?`, got.ID).Scan(&provider))
		assert.Equal(t, "anthropic", provider.String, "and the provider kind that served it")
		other, err := db.ListOntologyGenerations(ctx, id26("GEN-OTHER"), 10)
		require.NoError(t, err)
		assert.Empty(t, other, "generations are scoped to their ontology")
	})
}

// firstDraftUser asks for the tests' first drafts.
var firstDraftUser = id26("FDL-USER")

// firstDraft is a first draft's generation of f's ontology, FDL-GEN-<tag>,
// asked for by firstDraftUser.
func firstDraft(f foundryFixture, tag string) *model.OntologyGeneration {
	return &model.OntologyGeneration{ID: id26("FDL-GEN-" + tag), WorkspaceID: f.ontology.WorkspaceID, OntologyID: f.ontology.ID,
		RequestedByUserID: &firstDraftUser, Input: model.OntologyGenerationInput{LoadWhenReady: true}}
}

// startedGeneration queues gen and claims it as worker-1.
func startedGeneration(t *testing.T, db store.Store, gen *model.OntologyGeneration) *model.OntologyGeneration {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, db.EnqueueOntologyGeneration(ctx, gen, 10))
	claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
	require.NoError(t, err)
	require.Equal(t, gen.ID, claimed.ID)
	return claimed
}

// firstDraftOutcome is what the worker hands gen, a first draft of f's
// ontology that loads: its draft FDL-V-<tag> and its load FDL-L-<tag>.
func firstDraftOutcome(f foundryFixture, gen *model.OntologyGeneration, tag string) model.OntologyGenerationOutcome {
	v := &model.OntologyVersion{
		ID: id26("FDL-V-" + tag), WorkspaceID: gen.WorkspaceID, OntologyID: gen.OntologyID, Source: model.OntologySourceGenerated,
		Format: model.OntologyFormatAgentBundle, GenerationID: &gen.ID, Definition: json.RawMessage(`{"format":"agent_bundle"}`),
		DocumentSetIDs: &[]string{generalSetID(f.ontology.ID)}, CreatedByUserID: gen.RequestedByUserID,
	}
	token := model.FirstDraftLoadTokenPrefix + gen.ID
	return model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded, Result: v, Load: &model.FoundryGraphJob{
		ID: id26("FDL-L-" + tag), LoadID: id26("FDL-L-" + tag), WorkspaceID: gen.WorkspaceID, OntologyID: gen.OntologyID, VersionID: v.ID,
		Kind: model.FoundryGraphJobLoad, Phase: model.FoundryGraphJobProvisioning, ClientToken: &token, RequestedByUserID: gen.RequestedByUserID,
	}}
}

// A first draft's success (outcome.Load) makes the draft current and queues
// its load in the transaction that stores it, as set-current then
// create-load would. Whatever stops either, the generation still succeeds.
func TestFirstDraftLoad(t *testing.T) {
	user := firstDraftUser
	started := func(t *testing.T, f foundryFixture, tag string) *model.OntologyGeneration {
		t.Helper()
		return startedGeneration(t, f.db, firstDraft(f, tag))
	}
	drafted := firstDraftOutcome
	// succeeded checks the generation succeeded with its draft stored.
	succeeded := func(t *testing.T, f foundryFixture, gen *model.OntologyGeneration, versionID string) {
		t.Helper()
		ctx := context.Background()
		got, err := f.db.GetOntologyGeneration(ctx, f.ontology.ID, gen.ID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationSucceeded, got.Status)
		require.NotNil(t, got.ResultVersionID)
		assert.Equal(t, versionID, *got.ResultVersionID)
		_, err = f.db.GetOntologyVersion(ctx, f.ontology.ID, versionID)
		require.NoError(t, err, "the draft is stored")
	}

	t.Run("makes the draft current and queues its load", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "FDL1")
		gen := started(t, f, "1")
		outcome := drafted(f, gen, "1")
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", outcome))
		succeeded(t, f, gen, outcome.Result.ID)
		o := f.ontologyNow(t)
		require.NotNil(t, o.CurrentVersionID)
		assert.Equal(t, outcome.Result.ID, *o.CurrentVersionID)
		job := f.liveJob(t)
		require.NotNil(t, job)
		assert.Equal(t, outcome.Load.ID, job.ID)
		assert.Equal(t, job.ID, job.LoadID)
		assert.Equal(t, model.FoundryGraphJobLoad, job.Kind)
		assert.Equal(t, model.FoundryGraphJobQueued, job.Status)
		assert.Equal(t, model.FoundryGraphJobProvisioning, job.Phase)
		assert.Equal(t, outcome.Result.ID, job.VersionID)
		require.NotNil(t, job.RequestedByUserID)
		assert.Equal(t, user, *job.RequestedByUserID)
		byToken, err := f.db.GetFoundryGraphJobByClientToken(ctx, f.ontology.ID, "first-draft:"+gen.ID)
		require.NoError(t, err)
		assert.Equal(t, job.ID, byToken.ID, "the load is found by its generation's token")
		assert.Equal(t, model.FoundryLoadWriting, f.loadStatus(t, job.LoadID))

		f.loaded(t, "w1")
		assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, job.LoadID))
		require.NotNil(t, f.ontologyNow(t).CurrentLoadID)
		assert.Equal(t, job.LoadID, *f.ontologyNow(t).CurrentLoadID, "the first load serves reads once it ends")
	})

	// A version made current since the request is the user's choice: the
	// draft is stored for review, and nothing is loaded.
	t.Run("leaves a version made current meanwhile", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "FDL2")
		gen := started(t, f, "2")
		chosen := f.version(t, "CHOSEN")
		require.NoError(t, setCurrent(f.db, f.ontology.WorkspaceID, f.ontology.ID, chosen, nil))
		outcome := drafted(f, gen, "2")
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", outcome))
		succeeded(t, f, gen, outcome.Result.ID)
		assert.Equal(t, chosen, *f.ontologyNow(t).CurrentVersionID)
		assert.Nil(t, f.liveJob(t), "no load is queued")
		_, err := f.db.GetFoundryLoad(ctx, f.ontology.ID, outcome.Load.ID)
		assert.ErrorIs(t, err, store.ErrNotFound)
	})

	// One writer per database: the live job keeps it, and the draft is left
	// current for the user to load once it ends.
	t.Run("leaves the draft current, unloaded, while a load is live", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "FDL3")
		live := f.load(t, "LIVE")
		gen := started(t, f, "3")
		outcome := drafted(f, gen, "3")
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", outcome))
		succeeded(t, f, gen, outcome.Result.ID)
		assert.Equal(t, outcome.Result.ID, *f.ontologyNow(t).CurrentVersionID)
		job := f.liveJob(t)
		require.NotNil(t, job)
		assert.Equal(t, live, job.ID, "the live load keeps the database")
		_, err := f.db.GetFoundryLoad(ctx, f.ontology.ID, outcome.Load.ID)
		assert.ErrorIs(t, err, store.ErrNotFound, "no load of the draft is written")
		_, err = f.db.GetFoundryGraphJobByClientToken(ctx, f.ontology.ID, "first-draft:"+gen.ID)
		assert.ErrorIs(t, err, store.ErrNotFound)
	})

	// A token is the user's to send, so a load already holding the draft's
	// is left alone, and no half-written load of the draft is kept.
	t.Run("leaves a load that took the draft's token", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "FDL4")
		gen := started(t, f, "4")
		f.version(t, "TOKEN")
		taken := loadJob(f.ontology, "TOKEN")
		token := "first-draft:" + gen.ID
		taken.ClientToken = &token
		require.NoError(t, f.db.CreateFoundryLoad(ctx, taken))
		f.finish(t, "w1", "token", model.FoundryGraphJobFailed)
		outcome := drafted(f, gen, "4")
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", outcome))
		succeeded(t, f, gen, outcome.Result.ID)
		assert.Equal(t, outcome.Result.ID, *f.ontologyNow(t).CurrentVersionID)
		assert.Nil(t, f.liveJob(t))
		_, err := f.db.GetFoundryLoad(ctx, f.ontology.ID, outcome.Load.ID)
		assert.ErrorIs(t, err, store.ErrNotFound, "no load of the draft is written")
		var loads int
		require.NoError(t, testDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_loads WHERE ontology_id=?`, f.ontology.ID).Scan(&loads))
		assert.Equal(t, 1, loads, "only the user's load")
	})

	// A draft the worker didn't load waits for review, as before.
	t.Run("stores a draft without a load as before", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "FDL5")
		gen := started(t, f, "5")
		outcome := drafted(f, gen, "5")
		outcome.Load = nil
		require.NoError(t, f.db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", outcome))
		succeeded(t, f, gen, outcome.Result.ID)
		assert.Nil(t, f.ontologyNow(t).CurrentVersionID)
		assert.Nil(t, f.liveJob(t))
	})

	// A load that isn't the draft's, or one beside no draft, is the worker's
	// mistake: nothing is stored, and the attempt keeps its lease.
	t.Run("refuses a load that is not the draft's", func(t *testing.T) {
		ctx := context.Background()
		f := newFoundryFixture(t, "FDL6")
		gen := started(t, f, "6")
		for name, change := range map[string]func(*model.OntologyGenerationOutcome){
			"another version":      func(o *model.OntologyGenerationOutcome) { o.Load.VersionID = id26("FDL-OTHER") },
			"another ontology":     func(o *model.OntologyGenerationOutcome) { o.Load.OntologyID = id26("FDL-OTHER") },
			"an extract":           func(o *model.OntologyGenerationOutcome) { o.Load.Kind = model.FoundryGraphJobExtract },
			"a load of another id": func(o *model.OntologyGenerationOutcome) { o.Load.LoadID = id26("FDL-OTHER") },
			"no token":             func(o *model.OntologyGenerationOutcome) { o.Load.ClientToken = nil },
			"a failure":            func(o *model.OntologyGenerationOutcome) { o.Status, o.Result = model.OntologyGenerationFailed, nil },
			"a retry": func(o *model.OntologyGenerationOutcome) {
				at := time.Now()
				o.RetryAt = &at
			},
		} {
			outcome := drafted(f, gen, "6")
			change(&outcome)
			assert.Error(t, f.db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", outcome), name)
		}
		got, err := f.db.GetOntologyGeneration(ctx, f.ontology.ID, gen.ID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationRunning, got.Status)
		assert.Nil(t, f.ontologyNow(t).CurrentVersionID)
		assert.Nil(t, f.liveJob(t))
	})
}

// A queued generation is told how many of its workspace's the claim takes
// before it: those running, and each queued one whose turn comes earlier in
// the workspace's own order.
func TestOntologyGenerationsAhead(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	workspaceID := id26("QA-WS")
	// One live generation an ontology: each has an ontology of its own.
	queueIn := func(workspaceID, tag string) *model.OntologyGeneration {
		t.Helper()
		o := sampleOntology(t, db, workspaceID, "QA-"+tag)
		gen := &model.OntologyGeneration{ID: id26("QA-GEN-" + tag), WorkspaceID: o.WorkspaceID, OntologyID: o.ID}
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, gen, 100))
		return gen
	}
	queue := func(tag string) *model.OntologyGeneration {
		t.Helper()
		return queueIn(workspaceID, tag)
	}
	// due sets when gen is due, seconds from a fixed time in the past.
	due := func(gen *model.OntologyGeneration, seconds int) {
		t.Helper()
		_, err := testDB.ExecContext(ctx, `UPDATE foundry_ontology_generations
SET next_attempt_at=TIMESTAMP('2026-01-01 00:00:00') + INTERVAL ? SECOND WHERE id=?`, seconds, gen.ID)
		require.NoError(t, err)
	}
	ahead := func(gen *model.OntologyGeneration) int {
		t.Helper()
		stored, err := db.GetOntologyGeneration(ctx, gen.OntologyID, gen.ID)
		require.NoError(t, err)
		n, err := db.CountOntologyGenerationsAhead(ctx, stored, model.OntologyAnyLane)
		require.NoError(t, err)
		return n
	}
	// ended queues tag's generation, claims it and ends its attempt with outcome.
	ended := func(tag string, outcome model.OntologyGenerationOutcome) *model.OntologyGeneration {
		t.Helper()
		gen := queue(tag)
		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-0", time.Minute, model.OntologyAnyLane, 100)
		require.NoError(t, err)
		require.Equal(t, gen.ID, claimed.ID)
		if outcome.Result != nil {
			outcome.Result.ID, outcome.Result.WorkspaceID, outcome.Result.OntologyID, outcome.Result.GenerationID = id26("QA-V-"+tag), gen.WorkspaceID, gen.OntologyID, &gen.ID
		}
		require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-0", outcome))
		return gen
	}

	// Those that never start ahead of anyone: one waiting for answers, and
	// the ended. Each would be due before every other.
	asking := ended("ASKING", model.OntologyGenerationOutcome{Status: model.OntologyGenerationNeedsInput, Asked: &model.OntologyGenerationAsked{
		State: json.RawMessage(`{"draft":{"rev":1}}`), DraftRev: 1,
		Questions: []model.OntologyQuestion{{Question: agentquestion.Question{ID: "q1", Text: "Is a customer an account?", Blocking: true}, Items: []string{}}}}})
	done := ended("DONE", model.OntologyGenerationOutcome{Status: model.OntologyGenerationSucceeded, Result: &model.OntologyVersion{
		Source: model.OntologySourceGenerated, Format: model.OntologyFormatAgentBundle, Definition: json.RawMessage(`{"format":"agent_bundle"}`), DocumentSetIDs: &[]string{}}})
	failed := ended("FAILED", model.OntologyGenerationOutcome{Status: model.OntologyGenerationFailed, Error: "the draft failed"})
	cancelled := queue("CANCELLED")
	require.NoError(t, db.CancelOntologyGeneration(ctx, cancelled.OntologyID, cancelled.ID))
	for _, gen := range []*model.OntologyGeneration{asking, done, failed, cancelled} {
		due(gen, 1)
	}

	first, tieA, tieB, last := queue("FIRST"), queue("TIE-A"), queue("TIE-B"), queue("LAST")
	due(first, 10)
	due(tieA, 20)
	due(tieB, 20)
	// Not due for two hours: a retry's wait.
	_, err := testDB.ExecContext(ctx, `UPDATE foundry_ontology_generations SET next_attempt_at=NOW(6) + INTERVAL 2 HOUR WHERE id=?`, last.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, ahead(first), "nothing is ahead of the oldest")
	assert.Equal(t, 1, ahead(tieA))
	assert.Equal(t, 2, ahead(tieB), "the same time: the smaller id goes first")
	assert.Equal(t, 3, ahead(last))

	// One waiting to retry later than now is still ahead of those due after it.
	retrying := queue("RETRYING")
	_, err = testDB.ExecContext(ctx, `UPDATE foundry_ontology_generations SET next_attempt_at=NOW(6) + INTERVAL 1 HOUR WHERE id=?`, retrying.ID)
	require.NoError(t, err)
	assert.Equal(t, 2, ahead(tieB))
	assert.Equal(t, 4, ahead(last))

	// The claim takes them in the order the count says.
	for want, gen := range []*model.OntologyGeneration{first, tieA, tieB, retrying, last} {
		assert.Equal(t, want, ahead(gen), gen.ID)
	}
	claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyAnyLane, 100)
	require.NoError(t, err)
	require.Equal(t, first.ID, claimed.ID)
	// A running one is ahead of every queued one, whenever it was due.
	assert.Equal(t, 1, ahead(tieA), "the running one")
	assert.Equal(t, 4, ahead(last))
	assert.Equal(t, 0, ahead(first), "a running one is not ahead of itself")
	// Read as queued, then claimed before the count: still not ahead of itself.
	stale, err := db.GetOntologyGeneration(ctx, tieA.OntologyID, tieA.ID)
	require.NoError(t, err)
	claimed, err = db.ClaimOntologyGeneration(ctx, "worker-2", time.Minute, model.OntologyAnyLane, 100)
	require.NoError(t, err)
	require.Equal(t, tieA.ID, claimed.ID, "the claim's order is the count's")
	n, err := db.CountOntologyGenerationsAhead(ctx, stale, model.OntologyAnyLane)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "the other running one, not itself")

	// One whose worker died is not running: the claim takes it again in its
	// turn.
	_, err = testDB.ExecContext(ctx, `UPDATE foundry_ontology_generations SET lease_until=NOW(6) - INTERVAL 1 SECOND WHERE id=?`, first.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, ahead(tieB), "the one whose lease lives")
	_, err = testDB.ExecContext(ctx, `UPDATE foundry_ontology_generations SET lease_until=NOW(6) + INTERVAL 1 MINUTE WHERE id=?`, first.ID)
	require.NoError(t, err)

	// Another workspace takes its own turns: nothing of it is ahead, however
	// much it runs or queued earlier, nor is anything here ahead of its own.
	elsewhere := queueIn(id26("QA-WS-OTHER"), "ELSEWHERE")
	due(elsewhere, 2)
	assert.Equal(t, 2, ahead(tieB))
	assert.Equal(t, 0, ahead(elsewhere))
	claimed, err = db.ClaimOntologyGeneration(ctx, "worker-3", time.Minute, model.OntologyAnyLane, 100)
	require.NoError(t, err)
	require.Equal(t, elsewhere.ID, claimed.ID)
	assert.Equal(t, 2, ahead(tieB))

	// Its turn comes as the ones ahead end.
	require.NoError(t, db.FinishOntologyGeneration(ctx, first.ID, "worker-1", model.OntologyGenerationOutcome{
		Status: model.OntologyGenerationFailed, Error: "the draft failed"}))
	assert.Equal(t, 1, ahead(tieB), "one still runs")

	// With a lane for revisions, only those of its own lane are ahead: the
	// running draft and the queued revision are not ahead of each other.
	revision := queue("REVISION")
	_, err = testDB.ExecContext(ctx, `UPDATE foundry_ontology_generations
SET input=JSON_SET(input, '$.revise', JSON_OBJECT()), next_attempt_at=TIMESTAMP('2026-01-01 00:00:00') WHERE id=?`, revision.ID)
	require.NoError(t, err)
	inLane := func(gen *model.OntologyGeneration, lane model.OntologyGenerationLane) int {
		t.Helper()
		stored, err := db.GetOntologyGeneration(ctx, gen.OntologyID, gen.ID)
		require.NoError(t, err)
		n, err := db.CountOntologyGenerationsAhead(ctx, stored, lane)
		require.NoError(t, err)
		return n
	}
	assert.Equal(t, 2, inLane(tieB, model.OntologyAnyLane), "one lane: the running draft and the revision due first")
	assert.Equal(t, 1, inLane(tieB, model.OntologyDraftLane), "the running draft, not the revision")
	assert.Equal(t, 0, inLane(revision, model.OntologyRevisionLane), "no draft is ahead of a revision")
	assert.Equal(t, 1, inLane(revision, model.OntologyAnyLane), "one lane: the running draft")
}
