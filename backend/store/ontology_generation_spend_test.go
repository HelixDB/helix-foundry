package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A generation ended, or taken back, while an attempt of it ran is charged
// what that attempt had spent by its last report, beside what the attempts
// before it came to, and the attempt holds nothing more. Its title, written
// beside it, is its own spend.
func TestOntologyGenerationChargesALostAttempt(t *testing.T) {
	for name, lose := range map[string]func(t *testing.T, db store.Store, gen *model.OntologyGeneration){
		"cancelled": func(t *testing.T, db store.Store, gen *model.OntologyGeneration) {
			require.NoError(t, db.CancelOntologyGeneration(context.Background(), gen.OntologyID, gen.ID))
		},
		"its ontology deleted": func(t *testing.T, db store.Store, gen *model.OntologyGeneration) {
			require.NoError(t, db.DeleteFoundryOntology(context.Background(), gen.WorkspaceID, gen.OntologyID, ""))
		},
		"its worker killed": func(t *testing.T, db store.Store, gen *model.OntologyGeneration) {
			dbExec(t, `UPDATE foundry_ontology_generations SET lease_until=NOW(6) - INTERVAL 1 SECOND WHERE id=?`, gen.ID)
			again, err := db.ClaimOntologyGeneration(context.Background(), "w2", time.Minute, model.OntologyAnyLane, 100)
			require.NoError(t, err)
			require.NotNil(t, again)
			assert.Equal(t, gen.ID, again.ID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			db := newTestStore(t)
			workspaceID := id26("GSP-WS")
			createWorkspace(t, workspaceID)
			gen := &model.OntologyGeneration{ID: id26("GSP-GEN"), WorkspaceID: workspaceID, OntologyID: sampleOntology(t, db, workspaceID, "GSP-ONT").ID,
				Input: model.OntologyGenerationInput{Tables: []model.OntologyGenerationTable{{ConnectorID: id26("GSP-C"), Table: "customers"}}}}
			require.NoError(t, db.EnqueueOntologyGeneration(ctx, gen, 10))
			claim := func() {
				t.Helper()
				claimed, err := db.ClaimOntologyGeneration(ctx, "w1", time.Minute, model.OntologyAnyLane, 100)
				require.NoError(t, err)
				require.NotNil(t, claimed)
			}
			// A first attempt spent 300,000 and failed.
			claim()
			runningSpend(t, db, workspaceID, gen.ID, model.AIWorkDraft, 300_000)
			require.NoError(t, db.FinishOntologyGeneration(ctx, gen.ID, "w1", model.OntologyGenerationOutcome{
				RetryAt: new(time.Now().Add(-time.Hour)), Error: "Claude is unavailable", SpentUSDMicros: 300_000}))
			// The second has spent 200,000 when it is lost.
			claim()
			runningSpend(t, db, workspaceID, gen.ID, model.AIWorkDraft, 200_000)
			runningSpend(t, db, workspaceID, gen.ID, model.AIWorkDraftTitle, 1_000)

			lose(t, db, gen)
			var spent, drafting, titling int64
			require.NoError(t, testDB.QueryRow(`SELECT spent_usd_micros,
  (SELECT COUNT(*) FROM foundry_ai_spend WHERE open_subject=g.id AND work='draft'), (SELECT COUNT(*) FROM foundry_ai_spend WHERE open_subject=g.id AND work='draft_title')
FROM foundry_ontology_generations g WHERE id=?`, gen.ID).Scan(&spent, &drafting, &titling))
			assert.EqualValues(t, 500_000, spent)
			assert.Zero(t, drafting, "the lost attempt holds nothing")
			assert.EqualValues(t, 1, titling, "its title goes on")
		})
	}
}
