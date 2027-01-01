package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestOntologyGenerationProgress(t *testing.T) {
	workspaceID := id26("GP-WS")
	newStore := func(t *testing.T) (store.Store, string) {
		db := newTestStore(t)
		createWorkspace(t, workspaceID)
		return db, sampleOntology(t, db, workspaceID, "GP-ONT").ID
	}
	draft := func(ontologyID, suffix string) *model.OntologyGeneration {
		return &model.OntologyGeneration{ID: id26("GP-GEN-" + suffix), WorkspaceID: workspaceID, OntologyID: ontologyID,
			Input: model.OntologyGenerationInput{Tables: []model.OntologyGenerationTable{{ConnectorID: id26("GP-CONN"), Table: "customers"}}}}
	}
	version := func(ontologyID, genID, suffix string) *model.OntologyVersion {
		return &model.OntologyVersion{ID: id26("GP-V-" + suffix), WorkspaceID: workspaceID, OntologyID: ontologyID, Source: model.OntologySourceGenerated,
			Format: model.OntologyFormatAgentBundle, GenerationID: &genID, Definition: json.RawMessage(`{"format":"agent_bundle"}`), DocumentSetIDs: &[]string{}}
	}
	storedState := func(t *testing.T, id string) []byte {
		var raw []byte
		require.NoError(t, testDB.QueryRow(`SELECT turn_state FROM foundry_ontology_generations WHERE id=?`, id).Scan(&raw))
		return raw
	}
	state := json.RawMessage(`{"draft":{"rev":7},"excerpt":"Acme Corp"}`)
	resume := &model.OntologyGenerationResume{DraftRev: 7, Steps: 40, USD: 2.5, Read: []string{"src_a", "src_b"}}
	stopped := model.OntologyGenerationProgress{Phase: model.GenerationChecking, Steps: 40, MaxSteps: 200, USD: 2.5, MaxUSD: 10, ElapsedSecs: 2400,
		MaxWallSecs: 2400, TablesRead: 2, Tables: 3, MaxContinues: 2, Stopped: model.GenerationStopWall, Resume: resume}
	now := time.Now().Add(-time.Second)

	// A running attempt's progress is written by its owner alone, read by
	// gets with where it resumes and by lists without.
	t.Run("writes progress while running", func(t *testing.T) {
		ctx := context.Background()
		db, ontologyID := newStore(t)
		gen := startedGeneration(t, db, draft(ontologyID, "A"))
		live := model.OntologyGenerationProgress{Phase: model.GenerationReading, Steps: 3, MaxSteps: 200, USD: 0.4, MaxUSD: 10, TablesRead: 1, Tables: 3,
			MaxContinues: 2, UpdatedAt: now.UTC().Truncate(time.Second)}
		require.NoError(t, db.SetOntologyGenerationProgress(ctx, gen.ID, "worker-1", live))
		assert.ErrorIs(t, db.SetOntologyGenerationProgress(ctx, gen.ID, "worker-2", live), store.ErrNotFound, "another worker's attempt")
		got, err := db.GetOntologyGeneration(ctx, ontologyID, gen.ID)
		require.NoError(t, err)
		require.NotNil(t, got.Progress)
		assert.Equal(t, live, *got.Progress)
		assert.False(t, got.Continuable)

		withResume := live
		withResume.Resume = resume
		assert.Error(t, db.SetOntologyGenerationProgress(ctx, gen.ID, "worker-1", withResume), "only an attempt's end says where to resume")

		// An attempt continuing a turn keeps where it resumes from as it
		// writes, and lists leave that out.
		due := time.Now().Add(-time.Minute)
		require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", model.OntologyGenerationOutcome{RetryAt: &due, State: state, Progress: &stopped}))
		_, err = db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		require.NoError(t, db.SetOntologyGenerationProgress(ctx, gen.ID, "worker-1", live))
		got, err = db.GetOntologyGeneration(ctx, ontologyID, gen.ID)
		require.NoError(t, err)
		assert.Equal(t, resume, got.Progress.Resume)
		assert.Equal(t, model.GenerationReading, got.Progress.Phase)
		listed, err := db.ListOntologyGenerations(ctx, ontologyID, 10)
		require.NoError(t, err)
		require.Len(t, listed, 1)
		assert.Nil(t, listed[0].Progress.Resume, "lists leave out what a held turn read")
		assert.Equal(t, 3, int(listed[0].Progress.Steps))
	})

	// A turn that stopped short continues: queued again with its state and
	// where to resume, its attempts starting again; the success that ends it
	// drops both and keeps the progress.
	t.Run("continues a turn, then drops its state", func(t *testing.T) {
		ctx := context.Background()
		db, ontologyID := newStore(t)
		gen := startedGeneration(t, db, draft(ontologyID, "A"))
		due := time.Now().Add(-time.Minute)
		require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", model.OntologyGenerationOutcome{
			RetryAt: &due, State: state, Progress: &stopped, InputTokens: 100}))
		queued, err := db.GetOntologyGeneration(ctx, ontologyID, gen.ID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationQueued, queued.Status)
		assert.Equal(t, 0, queued.Attempts, "a continue is a new turn")
		assert.Nil(t, queued.Error)
		assert.False(t, queued.Continuable, "a live generation is no stopped-early draft")

		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-2", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		require.NotNil(t, claimed)
		assert.JSONEq(t, string(state), string(claimed.TurnState))
		assert.Equal(t, resume, claimed.Progress.Resume)
		assert.Equal(t, 1, claimed.Attempts)

		// A retry of the continuing turn keeps its state and where it resumes.
		retrying := stopped
		retrying.Resume, retrying.Steps = nil, 55
		require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-2", model.OntologyGenerationOutcome{RetryAt: &due, Error: "unavailable",
			Progress: &retrying}))
		claimed, err = db.ClaimOntologyGeneration(ctx, "worker-2", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		assert.JSONEq(t, string(state), string(claimed.TurnState))
		assert.Equal(t, resume, claimed.Progress.Resume)
		assert.Equal(t, uint32(55), claimed.Progress.Steps)
		assert.Equal(t, 2, claimed.Attempts)

		finished := stopped
		finished.Stopped, finished.Resume = "", nil
		require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-2", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationSucceeded, Result: version(ontologyID, gen.ID, "A"), Progress: &finished, InputTokens: 50}))
		done, err := db.GetOntologyGeneration(ctx, ontologyID, gen.ID)
		require.NoError(t, err)
		assert.Equal(t, finished, *done.Progress, "the progress stays")
		assert.False(t, done.Continuable)
		assert.Equal(t, 150, *done.InputTokens)
		assert.Nil(t, storedState(t, gen.ID))
	})

	// A busy agent gives the attempt back; a failure for good drops a held
	// state and where it resumed, keeping the rest.
	t.Run("gives a busy attempt back and drops a state at a failure", func(t *testing.T) {
		ctx := context.Background()
		db, ontologyID := newStore(t)
		gen := startedGeneration(t, db, draft(ontologyID, "A"))
		due := time.Now().Add(-time.Minute)
		require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", model.OntologyGenerationOutcome{RetryAt: &due, Uncounted: true,
			Error: "the ontology agent is busy; Helix will retry"}))
		again, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		assert.Equal(t, 1, again.Attempts, "the busy attempt was given back")
		require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", model.OntologyGenerationOutcome{RetryAt: &due, State: state, Progress: &stopped}))
		_, err = db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationFailed, Error: "refused"}))
		failed, err := db.GetOntologyGeneration(ctx, ontologyID, gen.ID)
		require.NoError(t, err)
		assert.Nil(t, failed.Progress.Resume)
		assert.Equal(t, model.GenerationStopWall, failed.Progress.Stopped, "the last progress stays")
		assert.Nil(t, storedState(t, gen.ID))
	})

	// A turn that continued and then asked waits on the asking turn's state;
	// where the continue resumed goes.
	t.Run("asks after a continue", func(t *testing.T) {
		ctx := context.Background()
		db, ontologyID := newStore(t)
		gen := startedGeneration(t, db, draft(ontologyID, "A"))
		due := time.Now().Add(-time.Minute)
		require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", model.OntologyGenerationOutcome{RetryAt: &due, State: state, Progress: &stopped}))
		_, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		asking := stopped
		asking.Resume, asking.Stopped = nil, ""
		require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationNeedsInput, Progress: &asking, Asked: &model.OntologyGenerationAsked{State: json.RawMessage(`{"draft":{"rev":9}}`),
				DraftRev: 9, Questions: []model.OntologyQuestion{{Question: agentquestion.Question{ID: "q1", Text: "Which?", Blocking: true}, Items: []string{}}}}}))
		waiting, err := db.GetOntologyGeneration(ctx, ontologyID, gen.ID)
		require.NoError(t, err)
		assert.Nil(t, waiting.Progress.Resume)
		assert.JSONEq(t, `{"draft":{"rev":9}}`, string(storedState(t, gen.ID)))
	})

	// A draft that stopped early keeps its turn's state; a new generation
	// continuing it takes the state with caps of its own, once.
	t.Run("continues a stopped-early draft", func(t *testing.T) {
		ctx := context.Background()
		db, ontologyID := newStore(t)
		gen := startedGeneration(t, db, draft(ontologyID, "A"))
		require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationSucceeded, Result: version(ontologyID, gen.ID, "A"), State: state, Progress: &stopped}))
		kept, err := db.GetOntologyGeneration(ctx, ontologyID, gen.ID)
		require.NoError(t, err)
		assert.True(t, kept.Continuable)
		assert.Equal(t, resume, kept.Progress.Resume)
		listed, err := db.ListOntologyGenerations(ctx, ontologyID, 10)
		require.NoError(t, err)
		assert.True(t, listed[0].Continuable)

		next := draft(ontologyID, "B")
		next.Input.ContinueFrom = gen.ID
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, next, 10))
		taken, err := db.GetOntologyGeneration(ctx, ontologyID, gen.ID)
		require.NoError(t, err)
		assert.False(t, taken.Continuable, "the state moved")
		assert.Nil(t, taken.Progress.Resume)
		assert.Nil(t, storedState(t, gen.ID))

		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		require.Equal(t, next.ID, claimed.ID)
		assert.JSONEq(t, string(state), string(claimed.TurnState))
		require.NotNil(t, claimed.Progress.Resume)
		assert.Equal(t, model.OntologyGenerationResume{DraftRev: 7, Read: []string{"src_a", "src_b"}}, *claimed.Progress.Resume,
			"a continue's caps are its own")
		assert.Equal(t, model.GenerationPreparing, claimed.Progress.Phase)
		assert.Equal(t, 2, claimed.Progress.TablesRead)
		assert.Equal(t, gen.ID, claimed.Input.ContinueFrom)
		require.NoError(t, db.FinishOntologyGeneration(ctx, next.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationFailed, Error: "x"}))

		again := draft(ontologyID, "C")
		again.Input.ContinueFrom = gen.ID
		assert.ErrorIs(t, db.EnqueueOntologyGeneration(ctx, again, 10), store.ErrNotContinuable, "taken once")
		running := draft(ontologyID, "D")
		running.Input.ContinueFrom = next.ID
		assert.ErrorIs(t, db.EnqueueOntologyGeneration(ctx, running, 10), store.ErrNotContinuable, "a failed generation holds none")
	})

	// Queuing any other draft drops the states the ontology's stopped-early
	// drafts kept; a revision doesn't, and an ontology's delete does.
	t.Run("drops kept states", func(t *testing.T) {
		ctx := context.Background()
		db, ontologyID := newStore(t)
		stopEarly := func(suffix string) string {
			gen := startedGeneration(t, db, draft(ontologyID, suffix))
			require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", model.OntologyGenerationOutcome{
				Status: model.OntologyGenerationSucceeded, Result: version(ontologyID, gen.ID, suffix), State: state, Progress: &stopped}))
			return gen.ID
		}
		first := stopEarly("A")
		revision := draft(ontologyID, "R")
		revision.Input.Revise = &model.OntologyRevision{ParentVersionID: id26("GP-V-A"), DryRun: true,
			Change: model.OntologyEdits{model.OntologyRemove{ItemID: "rule.old"}}}
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, revision, 10))
		assert.NotNil(t, storedState(t, first), "a revision keeps it")
		require.NoError(t, db.CancelOntologyGeneration(ctx, ontologyID, revision.ID))

		second := startedGeneration(t, db, draft(ontologyID, "B"))
		assert.Nil(t, storedState(t, first), "a new draft drops it")
		require.NoError(t, db.FinishOntologyGeneration(ctx, second.ID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationSucceeded, Result: version(ontologyID, second.ID, "B"), State: state, Progress: &stopped}))
		require.NoError(t, db.DeleteFoundryOntology(ctx, workspaceID, ontologyID, id26("GP-DEL")))
		assert.Nil(t, storedState(t, second.ID), "a delete drops it")
	})

	// A cancel drops a held state and where it resumes.
	t.Run("cancel drops a held state", func(t *testing.T) {
		ctx := context.Background()
		db, ontologyID := newStore(t)
		gen := startedGeneration(t, db, draft(ontologyID, "A"))
		due := time.Now().Add(time.Hour)
		require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", model.OntologyGenerationOutcome{RetryAt: &due, State: state, Progress: &stopped}))
		require.NoError(t, db.CancelOntologyGeneration(ctx, ontologyID, gen.ID))
		cancelled, err := db.GetOntologyGeneration(ctx, ontologyID, gen.ID)
		require.NoError(t, err)
		assert.Nil(t, cancelled.Progress.Resume)
		assert.Nil(t, storedState(t, gen.ID))
	})

	// Drafts and revisions are claimed from lanes of their own.
	t.Run("claims by lane", func(t *testing.T) {
		ctx := context.Background()
		db, ontologyID := newStore(t)
		other := sampleOntology(t, db, workspaceID, "GP-ONT2").ID
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, draft(ontologyID, "A"), 10))
		revision := draft(other, "R")
		revision.Input.Revise = &model.OntologyRevision{ParentVersionID: id26("GP-V-X"), Change: model.OntologyEdits{model.OntologyRemove{ItemID: "rule.old"}}}
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, revision, 10))
		got, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyRevisionLane, 100)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, revision.ID, got.ID)
		none, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyRevisionLane, 100)
		require.NoError(t, err)
		assert.Nil(t, none)
		got, err = db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyDraftLane, 100)
		require.NoError(t, err)
		assert.Equal(t, id26("GP-GEN-A"), got.ID)
	})

	// Outcomes that would hold a state without where to resume it, or keep
	// one where nothing continues it, are refused before anything is written.
	t.Run("refuses inconsistent outcomes", func(t *testing.T) {
		ctx := context.Background()
		db, ontologyID := newStore(t)
		gen := startedGeneration(t, db, draft(ontologyID, "A"))
		due := time.Now()
		noResume := stopped
		noResume.Resume = nil
		for name, outcome := range map[string]model.OntologyGenerationOutcome{
			"state without resume":    {RetryAt: &due, State: state, Progress: &noResume},
			"resume without state":    {RetryAt: &due, Progress: &stopped},
			"state with a failure":    {Status: model.OntologyGenerationFailed, State: state, Progress: &stopped},
			"uncounted continue":      {RetryAt: &due, Uncounted: true, State: state, Progress: &stopped},
			"uncounted without retry": {Status: model.OntologyGenerationFailed, Uncounted: true},
		} {
			assert.Error(t, db.FinishOntologyGeneration(ctx, gen.ID, "worker-1", outcome), name)
		}
		still, err := db.GetOntologyGeneration(ctx, ontologyID, gen.ID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyGenerationRunning, still.Status)
	})
}
