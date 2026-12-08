package store_test

import (
	"context"
	"testing"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// movedInPlace moves load to version to with its live jobs, as set-current
// does between versions that differ only in subgraph membership: nothing is
// written to the graph, so a foundry_load_moves row keeps the version its
// marker records, the one the load was at.
func (f foundryFixture) movedInPlace(t *testing.T, load, to string) {
	t.Helper()
	var at string
	require.NoError(t, testDB.QueryRow(`SELECT version_id FROM foundry_loads WHERE id=?`, load).Scan(&at))
	_, err := testDB.Exec(`INSERT INTO foundry_load_moves (load_id, workspace_id, ontology_id, marker_version_id) VALUES (?, ?, ?, ?)`,
		load, f.ontology.WorkspaceID, f.ontology.ID, at)
	require.NoError(t, err)
	_, err = testDB.Exec(`UPDATE foundry_loads SET version_id=? WHERE id=?`, to, load)
	require.NoError(t, err)
	_, err = testDB.Exec(`UPDATE foundry_load_jobs SET version_id=? WHERE load_id=? AND status IN ('queued', 'running')`, to, load)
	require.NoError(t, err)
}

// markerOf is the version a load's move row says its marker records; ""
// when the load has no row, its marker at the version it is read at.
func markerOf(t *testing.T, load string) string {
	t.Helper()
	var marker string
	rows, err := testDB.Query(`SELECT marker_version_id FROM foundry_load_moves WHERE load_id=?`, load)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		require.Empty(t, marker, "a load has at most one move row")
		require.NoError(t, rows.Scan(&marker))
	}
	require.NoError(t, rows.Err())
	return marker
}

// A load is read with two version numbers: the one it is read at, which
// people see, and the one its graph's marker records, which every engine
// call names. They are one until set-current moves the load in place, and
// every query that reads a load reads both.
func TestFoundryLoadReadsItsMarkerVersion(t *testing.T) {
	ctx := context.Background()
	f := newResendFixture(t, "MARK")
	at, _ := f.loadVersion(t)
	split := f.draftVersion(t, "MARK-2", customerTOML)
	reads := func() []*model.FoundryLoad {
		t.Helper()
		one, err := f.db.GetFoundryLoad(ctx, f.ontology.ID, f.load)
		require.NoError(t, err)
		listed, err := f.db.ListFoundryLoads(ctx, f.ontology.ID)
		require.NoError(t, err)
		require.Len(t, listed, 1)
		due, err := f.db.DueFoundryHealOntologies(ctx, 0, 0, 10)
		require.NoError(t, err)
		require.Len(t, due, 1, "the load is due an audit")
		return []*model.FoundryLoad{one, listed[0], due[0].Load}
	}
	for _, l := range reads() {
		assert.Equal(t, at, l.VersionID)
		assert.Equal(t, 1, l.Version)
		assert.Equal(t, 1, l.MarkerVersion, "a load no one moved: its marker's version is its own")
		assert.Equal(t, model.LoadLabel("foundry-v1"), l.OntologyVersion())
		assert.Equal(t, "foundry-v1", l.VersionLabel())
	}
	f.movedInPlace(t, f.load, split.ID)
	for _, l := range reads() {
		assert.Equal(t, split.ID, l.VersionID, "read at the version it moved to")
		assert.Equal(t, 2, l.Version)
		assert.Equal(t, 1, l.MarkerVersion, "its graph still records the version it was written at")
		assert.Equal(t, model.LoadLabel("foundry-v1"), l.OntologyVersion(), "which the engine is told")
		assert.Equal(t, "foundry-v2", l.VersionLabel(), "and people see the version it is read at")
	}
}

// The engine moving the marker (a heal move in place) ends a set-current
// move: the load's row then names the version the marker records, so the
// move row goes in the same transaction, whether the move was recorded by
// the job that sent it or by a reconcile. A move the engine refused moved no
// marker, and keeps the row.
func TestFoundryLoadMoveRowEndsWhenTheEngineMovesTheMarker(t *testing.T) {
	ctx := context.Background()
	// start is a load written at version 1 and moved in place to a split of
	// it, with a heal move pressed from the split to a version that adds a
	// link: the fill, and the resend job that owes the move.
	start := func(t *testing.T, tag string) (f resendFixture, written, split string, to *model.OntologyVersion, fill *model.FoundryHealFill) {
		f = newResendFixture(t, tag)
		written, _ = f.loadVersion(t)
		f.generated(t, written, "customers")
		splitVersion := f.draftVersion(t, tag+"-2", customerTOML)
		f.generated(t, splitVersion.ID, "customers")
		require.NoError(t, f.db.SetCurrentOntologyVersion(ctx, f.ontology.ID, splitVersion.ID, f.ontologyNow(t).CurrentVersionID))
		f.movedInPlace(t, f.load, splitVersion.ID)
		to = f.draftVersion(t, tag+"-3", customerTOML)
		f.generated(t, to.ID, "customers")
		fill, err := f.press(t, "1", to.ID, &splitVersion.ID, fingerprint(tag))
		require.NoError(t, err)
		require.NotNil(t, fill)
		require.Equal(t, model.FoundryFillMoving, fill.State)
		require.Equal(t, splitVersion.ID, fill.FromVersionID, "the fill moves from the version the load is read at")
		require.Equal(t, written, markerOf(t, f.load))
		return f, written, splitVersion.ID, to, fill
	}
	label := func(f resendFixture) model.LoadLabel {
		load, err := f.db.GetFoundryLoad(ctx, f.ontology.ID, f.load)
		require.NoError(t, err)
		return load.OntologyVersion()
	}

	t.Run("recorded moved", func(t *testing.T) {
		f, _, _, to, fill := start(t, "MVREC")
		assert.Equal(t, model.LoadLabel("foundry-v1"), label(f), "until the engine moves it, the marker's label")
		job := f.claim(t)
		require.NoError(t, f.db.RecordFoundryLoadMove(ctx, job.ID, f.worker, fill,
			model.FoundryFoldOutcome{State: model.FoundryFillMoved, LinksAdded: []string{"ceo_of"}}))
		load, jobs := f.loadVersion(t)
		assert.Equal(t, to.ID, load)
		assert.Equal(t, []string{to.ID}, jobs)
		assert.Empty(t, markerOf(t, f.load), "the marker is at the version the load's row names")
		assert.Equal(t, model.LoadLabel("foundry-v3"), label(f))
		assert.Equal(t, []string{"ceo_of"}, f.fill(t, "MVREC").LinksAdded)
	})
	t.Run("refused by the engine", func(t *testing.T) {
		f, written, split, _, fill := start(t, "MVREF")
		job := f.claim(t)
		require.NoError(t, f.db.RecordFoundryLoadMove(ctx, job.ID, f.worker, fill, model.FoundryFoldOutcome{
			State: model.FoundryFillNeedsLoad, Why: []model.FoundryFoldWhy{{Kind: "type_added", Item: "types.Deal"}}}))
		load, _ := f.loadVersion(t)
		assert.Equal(t, split, load, "nothing moved")
		assert.Equal(t, written, markerOf(t, f.load), "nor did the marker: the row stays")
		assert.Equal(t, model.LoadLabel("foundry-v1"), label(f))
	})
	// The fold moved the marker and its record was lost: another call meets
	// the mismatch and the load is put right from the fill's row.
	t.Run("reconciled", func(t *testing.T) {
		f, written, split, to, _ := start(t, "MVCON")
		reconciled, err := f.db.ReconcileFoundryLoadMarker(ctx, f.load, "foundry-v9")
		require.NoError(t, err)
		assert.False(t, reconciled, "a marker no move records")
		assert.Equal(t, written, markerOf(t, f.load))
		reconciled, err = f.db.ReconcileFoundryLoadMarker(ctx, f.load, string(to.LoadLabel()))
		require.NoError(t, err)
		assert.True(t, reconciled)
		load, jobs := f.loadVersion(t)
		assert.Equal(t, to.ID, load)
		assert.Equal(t, []string{to.ID}, jobs)
		assert.NotEqual(t, split, load)
		assert.Empty(t, markerOf(t, f.load))
		assert.Equal(t, to.LoadLabel(), label(f), "the fold sent again names the target by the load's own label")
		assert.Equal(t, model.FoundryFillMoving, f.fill(t, "MVCON").State, "the move is still owed its record")
	})
}

// A deleted load keeps no move row, as it keeps no heal fill.
func TestFoundryLoadMoveRowGoesWithItsLoad(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "MVDEL")
	old := f.load(t, "L1")
	f.loaded(t, "w1")
	kept := f.load(t, "L2")
	f.loaded(t, "w2")
	split := f.version(t, "L3")
	f.movedInPlace(t, old, split)
	f.movedInPlace(t, kept, split)
	require.NoError(t, f.db.DeleteFoundryLoad(ctx, f.ontology.WorkspaceID, f.ontology.ID, old, id26("FN-D-mvdel")))
	assert.NotEmpty(t, markerOf(t, old), "until the load is gone from the database")
	f.ended(t, "w1", f.claimed(t, "w1", id26("FN-D-mvdel")).ID, model.FoundryGraphJobSucceeded, next("a"))
	assert.Equal(t, model.FoundryLoadDeleted, f.loadStatus(t, old))
	assert.Empty(t, markerOf(t, old))
	assert.Equal(t, id26("FV-L2"), markerOf(t, kept), "another load's row stays")
}

// A moved fill's documents are collected while the graph holds its link:
// what says so is the version the marker records, not the one the load is
// read at. A load moved in place to a split of the version the fill reached
// still holds the link, though its row names neither version of the fill.
func TestFoundryFillDueByTheMarkersVersion(t *testing.T) {
	f := newResendFixture(t, "FILLMK")
	f.moved(t, "FILLMK")
	reached, _ := f.loadVersion(t)
	_, listed := f.dueLoads(t)[f.load]
	require.True(t, listed)
	split := f.draftVersion(t, "FILLMK-2", customerTOML)
	f.movedInPlace(t, f.load, split.ID)
	require.Equal(t, reached, markerOf(t, f.load))
	_, listed = f.dueLoads(t)[f.load]
	assert.True(t, listed, "read at a split of the version the fill reached: the graph holds the link")
	// The marker at another version than the fill reached, whatever the
	// load's row says: nothing says the graph holds the link.
	other := f.draftVersion(t, "FILLMK-3", customerTOML)
	_, err := testDB.Exec(`UPDATE foundry_load_moves SET marker_version_id=? WHERE load_id=?`, other.ID, f.load)
	require.NoError(t, err)
	_, err = testDB.Exec(`UPDATE foundry_loads SET version_id=? WHERE id=?`, reached, f.load)
	require.NoError(t, err)
	_, listed = f.dueLoads(t)[f.load]
	assert.False(t, listed, "the load's row names the fill's version, its marker another")
	// A later move in place by the engine reached the marker's version.
	f.moveRow(t, "FILLMK-B", reached, other.ID, model.FoundryFillFilled)
	_, err = testDB.Exec(`UPDATE foundry_heal_fills SET links_added='["advises"]' WHERE id=?`, id26("HF-FILLMK-B"))
	require.NoError(t, err)
	_, listed = f.dueLoads(t)[f.load]
	assert.True(t, listed, "a move that gained links reached the marker's version")
}

// A sample's load is never rebuilt, and it is told by the version it was
// written at: moved in place to a split of the sample's draft, a revision
// that names no sample, it is the sample's load still.
func TestFoundryRebuildSkipsASamplesMovedLoad(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	f := earlierLoad(t, db, id26("FWS-RBSM"), "RBSM", true)
	current := *f.ontologyNow(t).CurrentLoadID
	split := f.draftVersion(t, "RBSM-SPLIT", customerTOML)
	_, err := testDB.Exec(`INSERT INTO foundry_ontology_generations (id, workspace_id, ontology_id, status, input) VALUES (?, ?, ?, 'succeeded', ?)`,
		id26("RG-RBSM-SPLIT"), f.ontology.WorkspaceID, f.ontology.ID, `{"revise":{"parent_version_id":"`+id26("FV-RRBSM")+`"}}`)
	require.NoError(t, err)
	_, err = testDB.Exec(`UPDATE foundry_ontology_versions SET generation_id=? WHERE id=?`, id26("RG-RBSM-SPLIT"), split.ID)
	require.NoError(t, err)
	f.movedInPlace(t, current, split.ID)

	done, err := db.QueueFoundryRebuild(ctx, f.ontology.WorkspaceID, f.ontology.ID, cutover, rebuildJob("sm"))
	require.NoError(t, err)
	assert.Equal(t, store.FoundryRebuildSample, done, "a split of a sample's draft is read by the sample's load")
	assert.Nil(t, f.liveJob(t), "nothing is queued")

	// A load written at the split is no sample's, as a load of an edited
	// sample is not: the engine's marker for it names a revision.
	_, err = testDB.Exec(`DELETE FROM foundry_load_moves WHERE load_id=?`, current)
	require.NoError(t, err)
	done, err = db.QueueFoundryRebuild(ctx, f.ontology.WorkspaceID, f.ontology.ID, cutover, rebuildJob("sm2"))
	require.NoError(t, err)
	assert.Equal(t, store.FoundryRebuildQueued, done)
	rebuild := f.liveJob(t)
	require.NotNil(t, rebuild)
	assert.Equal(t, split.ID, rebuild.VersionID, "the rebuild writes the version the load is read at")
}
