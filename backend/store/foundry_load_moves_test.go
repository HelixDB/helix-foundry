package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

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
		require.NoError(t, setCurrent(f.db, f.ontology.WorkspaceID, f.ontology.ID, splitVersion.ID, f.ontologyNow(t).CurrentVersionID))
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

// splitTOML is customerTOML with its type in a subgraph, and recutTOML the
// same ontology cut otherwise: each differs from customerTOML, and from the
// other, in subgraph membership only.
const (
	splitTOML = "[subgraphs.core]\ndescription = \"Everything.\"\n\n[types.Customer]\nsubgraph = \"core\"\nprops = { name = \"string\", tier = \"string\" }"
	recutTOML = "[subgraphs.accounts]\ndescription = \"Customers.\"\n\n[types.Customer]\nsubgraph = \"accounts\"\nprops = { name = \"string\", tier = \"string\" }"
	// partitionChange and editsChange are what a revision's input holds
	// beside its parent: a split's plan, or an edit's edits.
	partitionChange = `"partition":{"subgraphs":{"core":{"description":"Everything."}},"homes":{"types":{"Customer":"core"}}}`
	editsChange     = `"edits":[{"put":{"item_id":"rule.vip","toml":"[rules.vip]"}}]`
)

// revision writes version FV-<tag> of ontologyTOML as a revision of version
// parent stored it: with a generation FG-<tag> that read what parent's read,
// whose input names parent and holds change (partitionChange for a split,
// editsChange for an edit), and whose result is the version.
func (f foundryFixture) revision(t *testing.T, tag, parent, ontologyTOML, change string) *model.OntologyVersion {
	t.Helper()
	v := f.draftVersion(t, tag, ontologyTOML)
	res, err := testDB.Exec(`INSERT INTO foundry_ontology_generations (id, workspace_id, ontology_id, status, input, result_version_id)
SELECT ?, v.workspace_id, v.ontology_id, 'succeeded', JSON_SET(g.input, '$.revise', CAST(? AS JSON)), ?
FROM foundry_ontology_versions v JOIN foundry_ontology_generations g ON g.id = v.generation_id WHERE v.id=?`,
		id26("FG-"+tag), `{"parent_version_id":"`+parent+`",`+change+`}`, v.ID, parent)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, n, "the parent has a generation to copy the sources of")
	_, err = testDB.Exec(`UPDATE foundry_ontology_versions SET generation_id=? WHERE id=?`, id26("FG-"+tag), v.ID)
	require.NoError(t, err)
	return v
}

// inPlace checks what holds of a load after every step of its ontology's
// set-currents: it is read at version at; it has a move row exactly while
// that is not written, the version its graph records, which the row then
// names and no move changes; the two are membership-equal; and its engine
// label stays that of written.
func (f foundryFixture) inPlace(t *testing.T, load, written, at string) {
	t.Helper()
	ctx := context.Background()
	l, err := f.db.GetFoundryLoad(ctx, f.ontology.ID, load)
	require.NoError(t, err)
	assert.Equal(t, at, l.VersionID)
	recorded, err := f.db.GetOntologyVersion(ctx, f.ontology.ID, written)
	require.NoError(t, err)
	assert.Equal(t, recorded.LoadLabel(), l.OntologyVersion(), "the label the engine is sent is the marker's")
	marker := markerOf(t, load)
	if at == written {
		assert.Empty(t, marker, "a load read where it was written has no move row")
		return
	}
	assert.Equal(t, written, marker, "the row keeps the version the graph records")
	same, err := f.db.SameFoundrySplitRoot(ctx, f.ontology.ID, marker, at)
	require.NoError(t, err)
	assert.True(t, same, "a load is read only at a version membership-equal to its marker's")
}

// setCurrentAs makes version current from whatever is current, for by, and
// returns what the store did with the current load.
func (f foundryFixture) setCurrentAs(t *testing.T, version string, by *string) *model.FoundryLoadMove {
	t.Helper()
	move, err := f.db.SetCurrentOntologyVersion(context.Background(), f.ontology.WorkspaceID, f.ontology.ID, version, f.ontologyNow(t).CurrentVersionID, by)
	require.NoError(t, err)
	require.Equal(t, version, *f.ontologyNow(t).CurrentVersionID, "the version is current whatever came of the load")
	return move
}

// Making a split of the current load's version current reads the load at
// it at once: the load's row and its live jobs move in one transaction,
// nothing is queued, deleted or pruned, and a row keeps the version the
// graph records. A re-cut moves it again, and the unsplit version back.
func TestSetCurrentMovesTheLoadBetweenSplits(t *testing.T) {
	ctx := context.Background()
	f := newResendFixture(t, "SPL")
	v1, _ := f.loadVersion(t)
	f.generated(t, v1, "customers")
	v2 := f.revision(t, "SPL-2", v1, splitTOML, partitionChange)
	v3 := f.revision(t, "SPL-3", v2.ID, recutTOML, partitionChange)
	ada, bob := id26("user-ada"), id26("user-bob")
	movedBy := func() (by string, at time.Time) {
		t.Helper()
		var user sql.NullString
		require.NoError(t, testDB.QueryRow(`SELECT moved_by_user_id, moved_at FROM foundry_load_moves WHERE load_id=?`, f.load).Scan(&user, &at))
		return user.String, at
	}
	jobs := func() (n int) {
		t.Helper()
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_load_jobs WHERE ontology_id=?`, f.ontology.ID).Scan(&n))
		return n
	}
	// A job of the load is queued when the load moves.
	require.True(t, f.approve(t, "1", f.held(f.a, 0, readA)))
	decisions, queued := f.decisionIDs(t), jobs()
	require.NotEmpty(t, decisions)

	move := f.setCurrentAs(t, v2.ID, &ada)
	require.NotNil(t, move)
	assert.Equal(t, model.FoundryLoadMove{LoadID: f.load, FromVersionID: v1, FromVersion: 1, Outcome: model.FoundryLoadMoved{MarkerVersion: 1}}, *move)
	f.inPlace(t, f.load, v1, v2.ID)
	_, live := f.loadVersion(t)
	assert.Equal(t, []string{v2.ID}, live, "its queued job moved with it")
	by, at := movedBy()
	assert.Equal(t, ada, by)
	assert.Equal(t, queued, jobs(), "no job is queued")
	assert.Equal(t, model.FoundryLoadReady, f.loadStatus(t, f.load), "the load is neither replaced nor deleted")
	loads, err := f.db.ListFoundryLoads(ctx, f.ontology.ID)
	require.NoError(t, err)
	assert.Len(t, loads, 1)
	assert.Equal(t, decisions, f.decisionIDs(t), "a split takes every decision its parent took")

	// Again, as a call whose answer was lost: the load is at the version,
	// so nothing is said and nothing is written.
	assert.Nil(t, f.setCurrentAs(t, v2.ID, &bob))
	f.inPlace(t, f.load, v1, v2.ID)
	againBy, againAt := movedBy()
	assert.Equal(t, ada, againBy)
	assert.Equal(t, at, againAt)

	// A re-cut, with the job now running: the marker's version stays.
	job := f.claim(t)
	move = f.setCurrentAs(t, v3.ID, &bob)
	require.NotNil(t, move)
	assert.Equal(t, model.FoundryLoadMove{LoadID: f.load, FromVersionID: v2.ID, FromVersion: 2, Outcome: model.FoundryLoadMoved{MarkerVersion: 1}}, *move)
	f.inPlace(t, f.load, v1, v3.ID)
	_, live = f.loadVersion(t)
	assert.Equal(t, []string{v3.ID}, live, "its running job moved with it")
	by, _ = movedBy()
	assert.Equal(t, bob, by, "the row says who moved the load last")

	// Back to the version the graph records: the row goes.
	move = f.setCurrentAs(t, v1, nil)
	require.NotNil(t, move)
	assert.Equal(t, model.FoundryLoadMove{LoadID: f.load, FromVersionID: v3.ID, FromVersion: 3, Outcome: model.FoundryLoadMoved{MarkerVersion: 1, Back: true}}, *move)
	f.inPlace(t, f.load, v1, v1)
	_, live = f.loadVersion(t)
	assert.Equal(t, []string{v1}, live)
	f.end(t, job, "spl", model.FoundryGraphJobFailed)

	// A move by no one records no user.
	require.NotNil(t, f.setCurrentAs(t, v2.ID, nil))
	by, _ = movedBy()
	assert.Empty(t, by)
	require.NotNil(t, f.setCurrentAs(t, v1, nil))

	// A stale tab: refused, with nothing moved and no row.
	_, err = f.db.SetCurrentOntologyVersion(ctx, f.ontology.WorkspaceID, f.ontology.ID, v2.ID, &v3.ID, &ada)
	assert.ErrorIs(t, err, store.ErrConflict)
	_, err = f.db.SetCurrentOntologyVersion(ctx, f.ontology.WorkspaceID, f.ontology.ID, v2.ID, nil, &ada)
	assert.ErrorIs(t, err, store.ErrConflict, "expecting no current version")
	assert.Equal(t, v1, *f.ontologyNow(t).CurrentVersionID)
	f.inPlace(t, f.load, v1, v1)
	// Another workspace's call finds no such ontology.
	_, err = f.db.SetCurrentOntologyVersion(ctx, id26("FWS-OTHER"), f.ontology.ID, v2.ID, &v1, &ada)
	assert.ErrorIs(t, err, store.ErrConflict)

	// Two people at once, from one start: one wins, and the load is where
	// the winner put it.
	require.NotNil(t, f.setCurrentAs(t, v2.ID, nil))
	for round := range 4 {
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, to := range []string{v1, v3.ID} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = f.db.SetCurrentOntologyVersion(ctx, f.ontology.WorkspaceID, f.ontology.ID, to, &v2.ID, nil)
			}()
		}
		wg.Wait()
		won := *f.ontologyNow(t).CurrentVersionID
		switch {
		case errs[0] == nil && errors.Is(errs[1], store.ErrConflict):
			assert.Equal(t, v1, won)
		case errs[1] == nil && errors.Is(errs[0], store.ErrConflict):
			assert.Equal(t, v3.ID, won)
		default:
			t.Fatalf("round %d: errors %v: want one to win and the other to conflict", round, errs)
		}
		f.inPlace(t, f.load, v1, won)
		f.setCurrentAs(t, v2.ID, nil)
		f.inPlace(t, f.load, v1, v2.ID)
	}
	require.NotNil(t, f.setCurrentAs(t, v1, nil))

	// A deleted ontology's pointer does not move, nor its load.
	require.NoError(t, f.db.DeleteFoundryOntology(ctx, f.ontology.WorkspaceID, f.ontology.ID, id26("FN-D-SPL")))
	_, err = f.db.SetCurrentOntologyVersion(ctx, f.ontology.WorkspaceID, f.ontology.ID, v2.ID, &v1, nil)
	assert.ErrorIs(t, err, store.ErrConflict)
	assert.Empty(t, markerOf(t, f.load))
}

// With nothing to move there is nothing to say: no current load, or an
// ontology none of whose versions involved declares subgraphs, whatever
// state its load is in. Its set-current writes what it always wrote.
func TestSetCurrentSaysNothingWithoutSubgraphs(t *testing.T) {
	bare := newFoundryFixture(t, "SPN")
	whole := bare.draftVersion(t, "SPN-1", customerTOML)
	split := bare.draftVersion(t, "SPN-2", splitTOML)
	assert.Nil(t, bare.setCurrentAs(t, whole.ID, nil), "no load")
	assert.Nil(t, bare.setCurrentAs(t, split.ID, nil), "no load, a version with subgraphs")

	f := newResendFixture(t, "SPE")
	v1, _ := f.loadVersion(t)
	f.generated(t, v1, "customers")
	edit := f.revision(t, "SPE-2", v1, customerTOML, editsChange)
	other := f.draftVersion(t, "SPE-3", customerTOML)
	unsaid := func(version, why string) {
		t.Helper()
		assert.Nil(t, f.setCurrentAs(t, version, nil), why)
		f.inPlace(t, f.load, v1, v1)
	}
	unsaid(edit.ID, "an edit of the load's version")
	unsaid(other.ID, "a draft of its own")
	unsaid(v1, "the load's own version")
	_, err := testDB.Exec(`UPDATE foundry_loads SET status='writing', finished_at=NULL WHERE id=?`, f.load)
	require.NoError(t, err)
	unsaid(edit.ID, "with the load writing")
	_, err = testDB.Exec(`UPDATE foundry_loads SET status='ready', finished_at=NOW(6) WHERE id=?`, f.load)
	require.NoError(t, err)
	f.moveRow(t, "SPE", v1, other.ID, model.FoundryFillMoving)
	unsaid(other.ID, "with a heal move under way")
	var rows int
	require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_load_moves`).Scan(&rows))
	assert.Zero(t, rows, "an ontology nobody split writes no move")
}

// The current load is kept at its version, the version made current all
// the same, when it can't be read there as it is: each case says why. The
// first that holds is the one said.
func TestSetCurrentKeepsALoadItCannotMove(t *testing.T) {
	ctx := context.Background()
	f := newResendFixture(t, "KEP")
	v1, _ := f.loadVersion(t)
	f.generated(t, v1, "customers")
	v2 := f.revision(t, "KEP-2", v1, splitTOML, partitionChange)
	// kept makes version current and checks the load stayed where it was, as why says.
	kept := func(version string, why model.FoundryLoadKeptWhy) {
		t.Helper()
		at, live := f.loadVersion(t)
		marker, status := markerOf(t, f.load), f.loadStatus(t, f.load)
		move := f.setCurrentAs(t, version, nil)
		require.NotNil(t, move, why)
		assert.Equal(t, model.FoundryLoadKept{Why: why, LoadStatus: status}, move.Outcome)
		assert.Equal(t, f.load, move.LoadID)
		assert.Equal(t, at, move.FromVersionID)
		now, liveNow := f.loadVersion(t)
		assert.Equal(t, at, now, "the load stayed")
		assert.Equal(t, live, liveNow)
		assert.Equal(t, marker, markerOf(t, f.load))
	}
	// moved makes version current and checks the load is read at it.
	moved := func(version, why string) {
		t.Helper()
		move := f.setCurrentAs(t, version, nil)
		require.NotNil(t, move, why)
		assert.IsType(t, model.FoundryLoadMoved{}, move.Outcome, why)
		f.inPlace(t, f.load, v1, version)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := testDB.Exec(query, args...)
		require.NoError(t, err)
	}

	// A load that serves no reads.
	for _, status := range []string{"writing", "failed", "deleting"} {
		exec(`UPDATE foundry_loads SET status=?, finished_at=IF(?='writing', NULL, NOW(6)) WHERE id=?`, status, status, f.load)
		kept(v2.ID, model.FoundryLoadKeptNotServable)
		assert.Nil(t, f.setCurrentAs(t, v1, nil))
	}
	exec(`UPDATE foundry_loads SET status='partial', finished_at=NOW(6) WHERE id=?`, f.load)
	moved(v2.ID, "a partial load serves reads")
	moved(v1, "and moves back")
	exec(`UPDATE foundry_loads SET status='ready' WHERE id=?`, f.load)

	// A heal move under way: the engine is moving the marker.
	target := f.draftVersion(t, "KEP-HEAL", customerTOML)
	f.moveRow(t, "KEP-M", v1, target.ID, model.FoundryFillMoving)
	kept(v2.ID, model.FoundryLoadKeptMoving)
	assert.Nil(t, f.setCurrentAs(t, v1, nil))
	// One given up after its fold was sent, from the load's version: the
	// marker may be ahead of the row, which is repaired only while the load
	// stays at that version.
	exec(`UPDATE foundry_heal_fills SET state='needs_load', why='[{"kind":"move_failed","item":"x"}]', failures=3 WHERE id=?`, id26("HF-KEP-M"))
	kept(v2.ID, model.FoundryLoadKeptMoveFailed)
	assert.Nil(t, f.setCurrentAs(t, v1, nil))
	// One refused before it was sent moved no marker.
	exec(`UPDATE foundry_heal_fills SET failures=0 WHERE id=?`, id26("HF-KEP-M"))
	moved(v2.ID, "a move refused before it was sent")
	// Nor does one that failed from another version than the load is at.
	exec(`UPDATE foundry_heal_fills SET failures=3 WHERE id=?`, id26("HF-KEP-M"))
	moved(v1, "a move that failed from another version")
	exec(`DELETE FROM foundry_heal_fills WHERE load_id=?`, f.load)

	// Versions that differ in more than membership.
	edit := f.revision(t, "KEP-2E", v1, customerTOML, editsChange)
	moved(v2.ID, "to the split")
	kept(edit.ID, model.FoundryLoadKeptDiffers) // an edit of the parent, with the load at the split
	assert.Nil(t, f.setCurrentAs(t, v2.ID, nil), "the load is at the split already")
	moved(v1, "back")
	kept(f.revision(t, "KEP-2X", v2.ID, splitTOML, editsChange).ID, model.FoundryLoadKeptDiffers)        // an edit of the split
	kept(f.revision(t, "KEP-2ES", edit.ID, splitTOML, partitionChange).ID, model.FoundryLoadKeptDiffers) // a split of an edit
	kept(f.draftVersion(t, "KEP-NEW", splitTOML).ID, model.FoundryLoadKeptDiffers)                       // a draft with subgraphs
	gone := f.revision(t, "KEP-2G", v1, splitTOML, partitionChange)
	exec(`DELETE FROM foundry_ontology_generations WHERE id=?`, id26("FG-KEP-2G"))
	kept(gone.ID, model.FoundryLoadKeptDiffers) // its generation is gone
	checked := f.revision(t, "KEP-2D", v1, splitTOML, partitionChange)
	exec(`UPDATE foundry_ontology_generations SET result_version_id=NULL WHERE id=?`, id26("FG-KEP-2D"))
	kept(checked.ID, model.FoundryLoadKeptDiffers) // a generation that stored no version, as a dry run

	// A split that reads other sources than the load.
	extra := &model.FoundryDocumentSet{ID: id26("FS-KEP-EXTRA"), WorkspaceID: f.ontology.WorkspaceID, Name: "Extra"}
	require.NoError(t, f.db.CreateFoundryDocumentSet(ctx, extra, 1000))
	wider := f.revision(t, "KEP-2S", v1, splitTOML, partitionChange)
	exec(`UPDATE foundry_ontology_versions SET document_set_ids=JSON_ARRAY(?, ?) WHERE id=?`, generalSetID(f.ontology.ID), extra.ID, wider.ID)
	kept(wider.ID, model.FoundryLoadKeptSources) // its scope gained a live set
	tables := f.revision(t, "KEP-2T", v1, splitTOML, partitionChange)
	exec(`UPDATE foundry_ontology_generations SET input=JSON_SET(input, '$.tables', JSON_ARRAY(JSON_OBJECT('connector_id', 'c', 'table', 'invoices', 'sync_id', ''))) WHERE id=?`,
		id26("FG-KEP-2T"))
	kept(tables.ID, model.FoundryLoadKeptSources) // its generation read another table
	assert.Nil(t, f.setCurrentAs(t, v1, nil))

	// A set of the parent's scope deleted since: the split, stored after,
	// keeps only the live ones, and reads what the parent now reads. Both ways.
	exec(`UPDATE foundry_ontology_versions SET document_set_ids=JSON_ARRAY(?, ?) WHERE id=?`, generalSetID(f.ontology.ID), extra.ID, v1)
	kept(v2.ID, model.FoundryLoadKeptSources) // while the set is live, the parent reads more
	assert.Nil(t, f.setCurrentAs(t, v1, nil))
	exec(`UPDATE foundry_document_sets SET deleted_at=NOW(6), live_key=NULL WHERE id=?`, extra.ID)
	moved(v2.ID, "a scope that lost a deleted set")
	moved(v1, "and back")
	// A legacy parent stores no scope and reads its ontology's live sets.
	exec(`UPDATE foundry_ontology_versions SET document_set_ids=NULL WHERE id=?`, v1)
	exec(`UPDATE foundry_document_sets SET ontology_id=? WHERE id=?`, f.ontology.ID, generalSetID(f.ontology.ID))
	moved(v2.ID, "a legacy parent")
	moved(v1, "and back")
	assert.Equal(t, 0, f.moveOwed(t), "no move is owed the engine")
}

// A load that was being written at the old version when its split was made
// current is not touched; once it is the current load, making the split
// current again reads it there. Making another load current moves none.
func TestSetCurrentBringsALoadThatFellBehind(t *testing.T) {
	ctx := context.Background()
	f := newResendFixture(t, "BEH")
	v1, _ := f.loadVersion(t)
	f.generated(t, v1, "customers")
	v2 := f.revision(t, "BEH-2", v1, splitTOML, partitionChange)
	fresh := loadJob(f.ontology, "BEH-NEW")
	fresh.VersionID = v1
	require.NoError(t, f.db.CreateFoundryLoad(ctx, fresh))

	move := f.setCurrentAs(t, v2.ID, nil)
	require.NotNil(t, move)
	assert.Equal(t, f.load, move.LoadID, "the current load moves")
	f.inPlace(t, f.load, v1, v2.ID)
	f.inPlace(t, fresh.LoadID, v1, v1)
	var jobAt string
	require.NoError(t, testDB.QueryRow(`SELECT version_id FROM foundry_load_jobs WHERE id=?`, fresh.ID).Scan(&jobAt))
	assert.Equal(t, v1, jobAt, "a job writing another load runs on at its version")

	// It ends current, at the version it wrote.
	f.loaded(t, "w-BEH-NEW", f.a, f.b)
	require.Equal(t, fresh.LoadID, *f.ontologyNow(t).CurrentLoadID)
	f.inPlace(t, fresh.LoadID, v1, v1)
	// The split is current already: made current again, it takes the load.
	move = f.setCurrentAs(t, v2.ID, nil)
	require.NotNil(t, move)
	assert.Equal(t, model.FoundryLoadMove{LoadID: fresh.LoadID, FromVersionID: v1, FromVersion: 1, Outcome: model.FoundryLoadMoved{MarkerVersion: 1}}, *move)
	f.inPlace(t, fresh.LoadID, v1, v2.ID)
	f.inPlace(t, f.load, v1, v2.ID)

	// Making the other load current moves neither load.
	_, err := f.db.SetCurrentFoundryLoad(ctx, f.ontology.WorkspaceID, f.ontology.ID, f.load, extractJob("BEH"), resendJob("BEH"), noBudget)
	require.NoError(t, err)
	require.Equal(t, f.load, *f.ontologyNow(t).CurrentLoadID)
	f.inPlace(t, f.load, v1, v2.ID)
	f.inPlace(t, fresh.LoadID, v1, v2.ID)
	// The unsplit version moves the current load back, and only it.
	require.NotNil(t, f.setCurrentAs(t, v1, nil))
	f.inPlace(t, f.load, v1, v1)
	f.inPlace(t, fresh.LoadID, v1, v2.ID)
}

// A suggestion's "Add this link" pressed on a load read at a split moves it
// from there: the engine moves the marker to the new version, the load's row
// follows, and the set-current move's row goes.
func TestHealMoveOfALoadSetCurrentMoved(t *testing.T) {
	ctx := context.Background()
	f := newResendFixture(t, "HSP")
	v1, _ := f.loadVersion(t)
	f.generated(t, v1, "customers")
	v2 := f.revision(t, "HSP-2", v1, splitTOML, partitionChange)
	require.NotNil(t, f.setCurrentAs(t, v2.ID, nil))
	adds := f.draftVersion(t, "HSP-3", splitTOML)
	f.generated(t, adds.ID, "customers")
	fill, err := f.press(t, "1", adds.ID, &v2.ID, fingerprint("HSP"))
	require.NoError(t, err)
	require.NotNil(t, fill)
	require.Equal(t, model.FoundryFillMoving, fill.State)
	assert.Equal(t, v2.ID, fill.FromVersionID)
	f.inPlace(t, f.load, v1, v2.ID)
	// While the engine may be moving the marker, set-current moves nothing.
	back, err := f.db.SetCurrentOntologyVersion(ctx, f.ontology.WorkspaceID, f.ontology.ID, v1, &adds.ID, nil)
	require.NoError(t, err)
	require.NotNil(t, back)
	assert.Equal(t, model.FoundryLoadKept{Why: model.FoundryLoadKeptMoving, LoadStatus: model.FoundryLoadReady}, back.Outcome)
	f.inPlace(t, f.load, v1, v2.ID)

	job := f.claim(t)
	require.NoError(t, f.db.RecordFoundryLoadMove(ctx, job.ID, f.worker, fill,
		model.FoundryFoldOutcome{State: model.FoundryFillMoved, LinksAdded: []string{"ceo_of"}}))
	f.inPlace(t, f.load, adds.ID, adds.ID)
	_, live := f.loadVersion(t)
	assert.Equal(t, []string{adds.ID}, live)
}

// Two versions are membership-equal when the splits each came by lead back
// to one version; nothing else is, and no definition is read to tell.
func TestSameFoundrySplitRoot(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "ROOT")
	v1 := f.draftVersion(t, "ROOT-1", customerTOML)
	_, err := testDB.Exec(`INSERT INTO foundry_ontology_generations (id, workspace_id, ontology_id, status, input) VALUES (?, ?, ?, 'succeeded', '{"tables":[]}')`,
		id26("FG-ROOT-1"), f.ontology.WorkspaceID, f.ontology.ID)
	require.NoError(t, err)
	_, err = testDB.Exec(`UPDATE foundry_ontology_versions SET generation_id=? WHERE id=?`, id26("FG-ROOT-1"), v1.ID)
	require.NoError(t, err)
	split := f.revision(t, "ROOT-2", v1.ID, splitTOML, partitionChange)
	recut := f.revision(t, "ROOT-3", split.ID, recutTOML, partitionChange)
	sibling := f.revision(t, "ROOT-4", v1.ID, recutTOML, partitionChange)
	edit := f.revision(t, "ROOT-5", v1.ID, customerTOML, editsChange)
	editSplit := f.revision(t, "ROOT-6", edit.ID, splitTOML, partitionChange)
	orphan := f.revision(t, "ROOT-7", v1.ID, splitTOML, partitionChange)
	_, err = testDB.Exec(`DELETE FROM foundry_ontology_generations WHERE id=?`, id26("FG-ROOT-7"))
	require.NoError(t, err)
	manual := f.revision(t, "ROOT-8", v1.ID, splitTOML, partitionChange)
	_, err = testDB.Exec(`UPDATE foundry_ontology_versions SET format='foundry_v1' WHERE id=?`, manual.ID)
	require.NoError(t, err)
	elsewhere := foundryFixture{db: f.db, ontology: sampleOntology(t, f.db, f.ontology.WorkspaceID, "ROOT-B")}
	theirs := elsewhere.draftVersion(t, "ROOT-B1", customerTOML)

	for _, tc := range []struct {
		name string
		a, b string
		want bool
	}{
		{"a version and itself", v1.ID, v1.ID, true},
		{"a split and its parent", split.ID, v1.ID, true},
		{"the parent and its split", v1.ID, split.ID, true},
		{"a re-cut and the unsplit version", recut.ID, v1.ID, true},
		{"two re-cuts of one version", recut.ID, sibling.ID, true},
		{"an edit and its parent", edit.ID, v1.ID, false},
		{"an edit and a split of one parent", edit.ID, split.ID, false},
		{"a split of an edit and the edit", editSplit.ID, edit.ID, true},
		{"a split of an edit and a split of its parent", editSplit.ID, split.ID, false},
		{"a split whose generation is gone", orphan.ID, v1.ID, false},
		{"a version that is no agent draft", manual.ID, v1.ID, false},
		{"another ontology's version", theirs.ID, v1.ID, false},
		{"a version the ontology doesn't have", id26("FV-ROOT-NONE"), v1.ID, false},
	} {
		got, err := f.db.SameFoundrySplitRoot(ctx, f.ontology.ID, tc.a, tc.b)
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.want, got, tc.name)
	}
	// Asked of the wrong ontology, a split is no split.
	got, err := f.db.SameFoundrySplitRoot(ctx, elsewhere.ontology.ID, split.ID, v1.ID)
	require.NoError(t, err)
	assert.False(t, got)

	// The walk takes 64 steps at most: a longer chain's versions equal none.
	at := v1.ID
	chain := []string{at}
	for i := range 65 {
		at = f.revision(t, fmt.Sprintf("ROOT-C%02d", i), at, splitTOML, partitionChange).ID
		chain = append(chain, at)
	}
	got, err = f.db.SameFoundrySplitRoot(ctx, f.ontology.ID, chain[64], v1.ID)
	require.NoError(t, err)
	assert.True(t, got, "64 splits from its root")
	got, err = f.db.SameFoundrySplitRoot(ctx, f.ontology.ID, chain[65], v1.ID)
	require.NoError(t, err)
	assert.False(t, got, "65 splits from its root")
	got, err = f.db.SameFoundrySplitRoot(ctx, f.ontology.ID, chain[65], chain[64])
	require.NoError(t, err)
	assert.False(t, got, "a version past the walk equals none, its own parent included")
}
