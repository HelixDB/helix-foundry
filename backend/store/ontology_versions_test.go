package store_test

import (
	"context"
	"encoding/json"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"os"
	"testing"
	"time"
)

// setCurrent makes versionID the ontology's current version for no one, as
// SetCurrentOntologyVersion does, and returns its error alone: for a test
// whose ontology has no load to move.
func setCurrent(db store.Store, workspaceID, ontologyID, versionID string, expected *string) error {
	_, err := db.SetCurrentOntologyVersion(context.Background(), workspaceID, ontologyID, versionID, expected, nil)
	return err
}

func TestOntologyVersions(t *testing.T) {
	workspaceID := id26("ONT-WS")
	newVersion := func(ontologyID, suffix string) *model.OntologyVersion {
		return &model.OntologyVersion{
			ID: id26("ONT-" + suffix), WorkspaceID: workspaceID, OntologyID: ontologyID, Source: model.OntologySourceManual,
			Format: model.OntologyFormatFoundryV1, Definition: json.RawMessage(`{"entities":[]}`), DocumentSetIDs: &[]string{},
		}
	}

	// Each ontology counts its own versions from 1, even two of one workspace.
	t.Run("numbers versions per ontology", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		a, b := sampleOntology(t, db, workspaceID, "ONT-O-A").ID, sampleOntology(t, db, workspaceID, "ONT-O-B").ID
		first, second, other := newVersion(a, "A1"), newVersion(a, "A2"), newVersion(b, "B1")
		require.NoError(t, db.CreateOntologyVersion(ctx, first))
		require.NoError(t, db.CreateOntologyVersion(ctx, second))
		require.NoError(t, db.CreateOntologyVersion(ctx, other))
		assert.Equal(t, 1, first.Version)
		assert.Equal(t, 2, second.Version)
		assert.Equal(t, 1, other.Version)

		listed, err := db.ListOntologyVersions(ctx, a, 10)
		require.NoError(t, err)
		require.Len(t, listed, 2)
		assert.Equal(t, 2, listed[0].Version, "newest first")
		assert.Nil(t, listed[0].Definition, "lists leave the definition out")
		stored, err := db.GetOntologyVersion(ctx, a, first.ID)
		require.NoError(t, err)
		assert.JSONEq(t, `{"entities":[]}`, string(stored.Definition))
		_, err = db.GetOntologyVersion(ctx, b, first.ID)
		assert.ErrorIs(t, err, store.ErrNotFound, "versions are scoped to their ontology")
	})

	// An agent draft and a Definition v1 version live side by side; each reads back as its own format.
	t.Run("keeps each version's format", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		ontologyID := sampleOntology(t, db, workspaceID, "F").ID
		manual, agent := newVersion(ontologyID, "F1"), newVersion(ontologyID, "F2")
		agent.Format, agent.Source, agent.Definition = model.OntologyFormatAgentBundle, model.OntologySourceGenerated, json.RawMessage(`{"format":"agent_bundle"}`)
		require.NoError(t, db.CreateOntologyVersion(ctx, manual))
		require.NoError(t, db.CreateOntologyVersion(ctx, agent))
		require.NoError(t, setCurrent(db, workspaceID, ontologyID, agent.ID, nil), "an agent draft can be made current")

		listed, err := db.ListOntologyVersions(ctx, ontologyID, 10)
		require.NoError(t, err)
		require.Len(t, listed, 2)
		assert.Equal(t, model.OntologyFormatAgentBundle, listed[0].Format)
		assert.Equal(t, model.OntologyFormatFoundryV1, listed[1].Format)
		agentVersion, err := db.GetOntologyVersion(ctx, ontologyID, agent.ID)
		require.NoError(t, err)
		assert.JSONEq(t, `{"format":"agent_bundle"}`, string(agentVersion.Definition), "a single version keeps its definition")
		current, err := db.GetCurrentOntologyVersion(ctx, ontologyID)
		require.NoError(t, err)
		assert.Equal(t, model.OntologyFormatAgentBundle, current.Format)
		assert.JSONEq(t, `{"format":"agent_bundle"}`, string(current.Definition))

		unknown := newVersion(ontologyID, "F3")
		unknown.Format = ""
		assert.ErrorContains(t, db.CreateOntologyVersion(ctx, unknown), "format")
	})

	// Two editors choosing the current version cannot silently overwrite each other.
	t.Run("moves the current pointer only from the expected version", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		ontologyID := sampleOntology(t, db, workspaceID, "C").ID
		first, second := newVersion(ontologyID, "C1"), newVersion(ontologyID, "C2")
		require.NoError(t, db.CreateOntologyVersion(ctx, first))
		require.NoError(t, db.CreateOntologyVersion(ctx, second))

		_, err := db.GetCurrentOntologyVersion(ctx, ontologyID)
		assert.ErrorIs(t, err, store.ErrNotFound, "a new ontology has no current version")
		require.NoError(t, setCurrent(db, workspaceID, ontologyID, first.ID, nil))
		assert.ErrorIs(t, setCurrent(db, workspaceID, ontologyID, second.ID, nil), store.ErrConflict,
			"the pointer moved since the caller read it")
		require.NoError(t, setCurrent(db, workspaceID, ontologyID, second.ID, &first.ID))

		current, err := db.GetCurrentOntologyVersion(ctx, ontologyID)
		require.NoError(t, err)
		assert.Equal(t, second.ID, current.ID)

		require.NoError(t, db.DeleteFoundryOntology(ctx, workspaceID, ontologyID, id26("FN-D-ONT")))
		assert.ErrorIs(t, setCurrent(db, workspaceID, ontologyID, first.ID, &second.ID), store.ErrConflict,
			"a deleted ontology's pointer does not move")
	})

	// A version's subgraphs are stored with it, once, from its ontology.toml,
	// so its answers and lists say them without reading its definition:
	// whatever stored the version (a generation's finish included), and none
	// for a version that declares none, whose file doesn't read, or that is
	// no agent draft.
	t.Run("stores the subgraphs an agent draft declares", func(t *testing.T) {
		ctx := context.Background()
		db := newTestStore(t)
		ontologyID := sampleOntology(t, db, workspaceID, "SG").ID
		split, err := os.ReadFile("model/testdata/acme_split.toml")
		require.NoError(t, err)
		bundle := func(ontologyTOML string) json.RawMessage {
			raw, err := json.Marshal(map[string]string{"format": "agent_bundle", "ontology_toml": ontologyTOML, "mappings_toml": ""})
			require.NoError(t, err)
			return raw
		}
		agent := func(suffix string, definition json.RawMessage) *model.OntologyVersion {
			v := newVersion(ontologyID, suffix)
			v.Format, v.Source, v.Definition = model.OntologyFormatAgentBundle, model.OntologySourceGenerated, definition
			return v
		}
		want := []model.OntologyVersionSubgraph{
			{Name: "billing", Description: "Plans, subscriptions and invoices.", Types: 3},
			{Name: "core", Description: "Accounts, their contacts and tickets, and what was said and promised to them.", Types: 5},
			{Name: "usage", Description: "Each account's monthly product usage.", Types: 1},
		}

		whole := agent("SG1", bundle("version = \"draft\"\n[types.Account]\nkey = [\"id\"]\n"))
		require.NoError(t, db.CreateOntologyVersion(ctx, whole))
		assert.Nil(t, whole.Subgraphs, "a version that declares none")
		created := agent("SG2", bundle(string(split)))
		require.NoError(t, db.CreateOntologyVersion(ctx, created))
		assert.Equal(t, want, created.Subgraphs, "the insert says what it stored")
		// A file that does not read is the ontology agent's to refuse, not the store's.
		broken := agent("SG3", bundle("[subgraphs.core"))
		require.NoError(t, db.CreateOntologyVersion(ctx, broken))
		assert.Nil(t, broken.Subgraphs)
		bare := agent("SG4", json.RawMessage(`{"format":"agent_bundle"}`))
		require.NoError(t, db.CreateOntologyVersion(ctx, bare))
		// A Definition v1 is no TOML: whatever it holds, it declares none.
		manual := newVersion(ontologyID, "SG5")
		manual.Definition = bundle(string(split))
		require.NoError(t, db.CreateOntologyVersion(ctx, manual))
		assert.Nil(t, manual.Subgraphs)

		// A generation's finish stores them as any other writer does.
		genID := id26("ONT-SG-GEN")
		require.NoError(t, db.EnqueueOntologyGeneration(ctx, &model.OntologyGeneration{ID: genID, WorkspaceID: workspaceID, OntologyID: ontologyID}, 10))
		claimed, err := db.ClaimOntologyGeneration(ctx, "worker-1", time.Minute, model.OntologyAnyLane, 100)
		require.NoError(t, err)
		require.Equal(t, genID, claimed.ID)
		drafted := agent("SG6", bundle(string(split)))
		drafted.GenerationID = &genID
		require.NoError(t, db.FinishOntologyGeneration(ctx, genID, "worker-1", model.OntologyGenerationOutcome{
			Status: model.OntologyGenerationSucceeded, Result: drafted, Model: "claude-opus-5-5",
		}))
		assert.Equal(t, want, drafted.Subgraphs)

		for _, tc := range []struct {
			v    *model.OntologyVersion
			want []model.OntologyVersionSubgraph
		}{{whole, nil}, {created, want}, {broken, nil}, {bare, nil}, {manual, nil}, {drafted, want}} {
			stored, err := db.GetOntologyVersion(ctx, ontologyID, tc.v.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.want, stored.Subgraphs, "version %d", tc.v.Version)
			alone, err := db.GetOntologyVersionSubgraphs(ctx, ontologyID, tc.v.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.want, alone, "version %d read alone", tc.v.Version)
			var null bool
			require.NoError(t, testDB.QueryRow(`SELECT subgraphs IS NULL FROM foundry_ontology_versions WHERE id=?`, tc.v.ID).Scan(&null))
			assert.Equal(t, tc.want == nil, null, "version %d: NULL exactly when it declares none", tc.v.Version)
		}
		listed, err := db.ListOntologyVersions(ctx, ontologyID, 10)
		require.NoError(t, err)
		require.Len(t, listed, 6)
		assert.Equal(t, want, listed[0].Subgraphs, "a list says them")
		assert.Nil(t, listed[0].Definition, "without the definition")
		assert.Nil(t, listed[1].Subgraphs)
		assert.Equal(t, want, listed[4].Subgraphs)

		require.NoError(t, setCurrent(db, workspaceID, ontologyID, created.ID, nil))
		current, err := db.GetCurrentOntologyVersion(ctx, ontologyID)
		require.NoError(t, err)
		assert.Equal(t, want, current.Subgraphs)

		_, err = db.GetOntologyVersionSubgraphs(ctx, ontologyID, id26("ONT-SG-NONE"))
		assert.ErrorIs(t, err, store.ErrNotFound)
		other := sampleOntology(t, db, workspaceID, "SG-OTHER").ID
		_, err = db.GetOntologyVersionSubgraphs(ctx, other, created.ID)
		assert.ErrorIs(t, err, store.ErrNotFound, "versions are scoped to their ontology")
	})
}
