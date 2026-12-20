package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// remapped is a version FV-<tag>-2 of reloadTOML reading the General set
// and scope's sets, made the ontology's current version, and a remap of
// billing from the fixture's load's version into it, RL-<tag>, claimed by
// the fixture's worker.
func (f reloadFixture) remapped(t *testing.T, tag string, scope ...string) (*model.OntologyVersion, *model.FoundryGraphJob) {
	t.Helper()
	to := f.draftVersion(t, tag+"-2", reloadTOML)
	if len(scope) > 0 {
		sets, err := json.Marshal(append([]string{generalSetID(f.ontology.ID)}, scope...))
		require.NoError(t, err)
		_, err = testDB.Exec(`UPDATE foundry_ontology_versions SET document_set_ids=? WHERE id=?`, string(sets), to.ID)
		require.NoError(t, err)
	}
	_, err := testDB.Exec(`UPDATE foundry_ontologies SET current_version_id=? WHERE id=?`, to.ID, f.ontology.ID)
	require.NoError(t, err)
	job, err := f.queue(t, tag, f.planOf(t, to.ID, &f.versionID, "billing"))
	require.NoError(t, err)
	return to, f.claimed(t, f.worker, job.ID)
}

// loadVersion is the version load loadID's row records.
func loadVersion(t *testing.T, loadID string) string {
	t.Helper()
	var v string
	require.NoError(t, testDB.QueryRow(`SELECT version_id FROM foundry_loads WHERE id=?`, loadID).Scan(&v))
	return v
}

// remapRows are load loadID's remap rows, by document: status/requests.
func remapRows(t *testing.T, loadID string) map[string]string {
	t.Helper()
	rows, err := testDB.Query(`SELECT document_id, status, requests FROM foundry_load_resends WHERE load_id=? AND reason=?`,
		loadID, string(model.FoundryResendRemap))
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var doc, status string
		var requests int
		require.NoError(t, rows.Scan(&doc, &status, &requests))
		out[doc] = fmt.Sprintf("%s/%d", status, requests)
	}
	require.NoError(t, rows.Err())
	return out
}

// A remap's move, recorded as the engine says it: the load's row follows
// the marker, its move row goes, the documents of sets only the version it
// moves to reads join it, and the documents the routes read are owed a
// read again; told again (a retry's already), it moves nothing and owes
// what the job hasn't read again yet.
func TestRecordFoundryReloadRemap(t *testing.T) {
	ctx := context.Background()
	general := func(f reloadFixture) model.FoundryRemapReread {
		return model.FoundryRemapRereadSets([]string{generalSetID(f.ontology.ID)})
	}
	t.Run("moves the load and owes its reads", func(t *testing.T) {
		f := newReloadFixture(t, "MV")
		extra := f.documentSet("MV-calls")
		require.NoError(t, f.db.CreateFoundryDocumentSet(ctx, extra, 1000))
		joined := f.created(t, f.documentIn("MV-call", extra.ID))
		_, _, err := f.db.CompleteFoundryDocumentUpload(ctx, f.ontology.WorkspaceID, joined.ID, f.fan("MV-call"))
		require.NoError(t, err)
		require.NotContains(t, members(t, f.loadID), joined.ID, "the load's version doesn't read the calls set")
		f.movedInPlace(t, f.loadID, f.versionID) // a move row a set-current left
		to, job := f.remapped(t, "MV", extra.ID)

		require.NoError(t, f.db.RecordFoundryReloadRemap(ctx, job.ID, f.worker, to.ID, general(f)))
		assert.Equal(t, to.ID, loadVersion(t, f.loadID))
		assert.Empty(t, markerOf(t, f.loadID), "the marker records the row's version")
		assert.Contains(t, members(t, f.loadID), joined.ID, "the calls set's document joins with the version that reads it")
		assert.Equal(t, map[string]string{f.doc: "owed/1"}, remapRows(t, f.loadID), "the General set's document, not the joined one")
		// Its client token still names the remap as it was asked, which a
		// replay compares, though the load's row is at its target now.
		held, err := f.db.GetFoundryGraphJobByClientToken(ctx, f.ontology.ID, *job.ClientToken)
		require.NoError(t, err)
		from, remap := held.Reload.RemapFrom()
		assert.True(t, remap)
		assert.Equal(t, f.versionID, from)
		assert.Equal(t, to.ID, held.VersionID)

		// The move told again: nothing moves, the row is owed once more.
		require.NoError(t, f.db.RecordFoundryReloadRemap(ctx, job.ID, f.worker, to.ID, general(f)))
		assert.Equal(t, to.ID, loadVersion(t, f.loadID))
		assert.Equal(t, map[string]string{f.doc: "owed/2"}, remapRows(t, f.loadID))

		// Read again by this job, it is owed no more, whatever the engine says.
		require.NoError(t, f.db.EndFoundryLoadResend(ctx, job.ID, f.worker, model.FoundryResendEnd{
			DocumentID: f.doc, Reason: model.FoundryResendRemap, Requests: 2,
		}))
		require.NoError(t, f.db.RecordFoundryReloadRemap(ctx, job.ID, f.worker, to.ID, model.FoundryRemapRereadAll()))
		rows := remapRows(t, f.loadID)
		assert.Equal(t, "done/2", rows[f.doc], "a retry reads no document twice")
		assert.Equal(t, "owed/1", rows[joined.ID], "every document of the load, the joined one too")
	})
	t.Run("owes what reread names", func(t *testing.T) {
		for name, tc := range map[string]struct {
			reread func(f reloadFixture) model.FoundryRemapReread
			owed   bool
		}{
			"nothing": {func(reloadFixture) model.FoundryRemapReread { return model.FoundryRemapRereadSets(nil) }, false},
			"another set": {func(f reloadFixture) model.FoundryRemapReread {
				return model.FoundryRemapRereadSets([]string{id26("FS-none")})
			}, false},
			"its set":   {general, true},
			"every set": {func(reloadFixture) model.FoundryRemapReread { return model.FoundryRemapRereadAll() }, true},
		} {
			f := newReloadFixture(t, "OW"+name[:2])
			to, job := f.remapped(t, "OW"+name[:2])
			require.NoError(t, f.db.RecordFoundryReloadRemap(ctx, job.ID, f.worker, to.ID, tc.reread(f)), name)
			assert.Equal(t, to.ID, loadVersion(t, f.loadID), name)
			if tc.owed {
				assert.Equal(t, map[string]string{f.doc: "owed/1"}, remapRows(t, f.loadID), name)
			} else {
				assert.Empty(t, remapRows(t, f.loadID), name)
			}
		}
	})
	t.Run("a load at neither version", func(t *testing.T) {
		f := newReloadFixture(t, "EL")
		to, job := f.remapped(t, "EL")
		elsewhere := f.draftVersion(t, "EL-3", reloadTOML)
		_, err := testDB.Exec(`UPDATE foundry_loads SET version_id=? WHERE id=?`, elsewhere.ID, f.loadID)
		require.NoError(t, err)
		err = f.db.RecordFoundryReloadRemap(ctx, job.ID, f.worker, to.ID, general(f))
		assert.ErrorIs(t, err, store.ErrFoundryRemapElsewhere)
		assert.Equal(t, elsewhere.ID, loadVersion(t, f.loadID))
		assert.Empty(t, remapRows(t, f.loadID), "nothing is written")
	})
	t.Run("only the lease's holder records it", func(t *testing.T) {
		f := newReloadFixture(t, "LS")
		to, job := f.remapped(t, "LS")
		assert.ErrorIs(t, f.db.RecordFoundryReloadRemap(ctx, job.ID, "w-other", to.ID, general(f)), store.ErrNotFound)
		assert.ErrorIs(t, f.db.RecordFoundryReloadRemap(ctx, id26("RL-none"), f.worker, to.ID, general(f)), store.ErrNotFound)
		assert.Equal(t, f.versionID, loadVersion(t, f.loadID))
		assert.Empty(t, remapRows(t, f.loadID))
	})
	t.Run("only a remap, into its own version", func(t *testing.T) {
		f := newReloadFixture(t, "NR")
		job := f.queued(t, "NR", "billing")
		err := f.db.RecordFoundryReloadRemap(ctx, job.ID, f.worker, f.versionID, general(f))
		require.Error(t, err)
		assert.NotErrorIs(t, err, store.ErrNotFound)
		assert.NotErrorIs(t, err, store.ErrFoundryRemapElsewhere)

		g := newReloadFixture(t, "NV")
		_, remap := g.remapped(t, "NV")
		other := g.draftVersion(t, "NV-3", reloadTOML)
		assert.Error(t, g.db.RecordFoundryReloadRemap(ctx, remap.ID, g.worker, other.ID, general(g)))
		assert.Equal(t, g.versionID, loadVersion(t, g.loadID))
	})
}

// What a remap owes a read again is listed to the job that holds the lease:
// a document no longer uploaded is ended by it, one whose PDF is still being
// read waits, unlisted.
func TestListFoundryRemapResends(t *testing.T) {
	ctx := context.Background()
	f := newReloadFixture(t, "LR")
	to, job := f.remapped(t, "LR")
	pdf := f.uploadedAs(t, "LR-pdf", model.FoundryMediaPDF)
	gone := f.uploaded(t, "LR-gone")
	require.NoError(t, f.db.RecordFoundryReloadRemap(ctx, job.ID, f.worker, to.ID, model.FoundryRemapRereadAll()))
	require.NoError(t, f.db.DeleteFoundryDocument(ctx, f.ontology.WorkspaceID, gone))

	_, err := f.db.ListFoundryRemapResends(ctx, job.ID, "w-other")
	assert.ErrorIs(t, err, store.ErrNotFound)
	owed, err := f.db.ListFoundryRemapResends(ctx, job.ID, f.worker)
	require.NoError(t, err)
	require.Len(t, owed, 1)
	assert.Equal(t, f.doc, owed[0].DocumentID)
	assert.Equal(t, model.FoundryResendRemap, owed[0].Reason)
	assert.Equal(t, 1, owed[0].Requests)
	require.NotNil(t, owed[0].Document)
	assert.Equal(t, f.doc, owed[0].Document.ID)
	assert.Equal(t, generalSetID(f.ontology.ID), owed[0].Document.SetID)
	rows := remapRows(t, f.loadID)
	assert.Equal(t, "done/1", rows[gone], "the deleted document's read again ends")
	assert.Equal(t, "owed/1", rows[pdf], "the PDF still being read waits for its read")
	var endedBy string
	require.NoError(t, testDB.QueryRow(`SELECT job_id FROM foundry_load_resends WHERE load_id=? AND document_id=? AND reason=?`,
		f.loadID, gone, string(model.FoundryResendRemap)).Scan(&endedBy))
	assert.Equal(t, job.ID, endedBy)
}

// Owed reads again count as waiting only where an extract can send them,
// and a document the load waits for anyway is counted once.
func TestFoundryRemapOwedCounts(t *testing.T) {
	t.Run("a document waiting anyway counts once", func(t *testing.T) {
		f := newReloadFixture(t, "CO")
		fresh := f.uploaded(t, "CO-new")
		for _, doc := range []string{f.doc, fresh} {
			_, err := testDB.Exec(`INSERT INTO foundry_load_resends (load_id, document_id, reason) VALUES (?, ?, ?)`,
				f.loadID, doc, model.FoundryResendRemap)
			require.NoError(t, err)
		}
		assert.Equal(t, 2, f.subgraphs(t, f.loadID, f.reads(f.versionID))["usage"].DocumentsWaiting)
	})
	t.Run("a row an extract can't send yet queues none", func(t *testing.T) {
		f := newReloadFixture(t, "CD")
		pdf := f.uploadedAs(t, "CD-pdf", model.FoundryMediaPDF)
		_, err := testDB.Exec(`INSERT INTO foundry_load_resends (load_id, document_id, reason) VALUES (?, ?, ?)`,
			f.loadID, pdf, model.FoundryResendRemap)
		require.NoError(t, err)
		_, err = testDB.Exec(`UPDATE foundry_ontologies SET extract_owed=TRUE WHERE id=?`, f.ontology.ID)
		require.NoError(t, err)
		job := f.queued(t, "CD", "billing")
		f.end(t, job, "CD", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, IngestDone: true})
		assert.Nil(t, f.liveJob(t), "a PDF still being read waits for its read's end, which wakes the load")
	})
}

// A remap whose marker moved and whose job never recorded it: a reader that
// finds the marker at the remap's version moves the row as the record would,
// leaving the reads again to the job's next attempt.
func TestReconcileFoundryLoadMarkerAdoptsARemap(t *testing.T) {
	ctx := context.Background()
	f := newReloadFixture(t, "RA")
	f.movedInPlace(t, f.loadID, f.versionID)
	to, _ := f.remapped(t, "RA")
	other := f.draftVersion(t, "RA-3", reloadTOML)
	label, err := f.db.FoundryLoadRemapLabel(ctx, f.loadID)
	require.NoError(t, err)
	assert.Equal(t, string(to.LoadLabel()), label, "a reader with no version to go by finds the remap's")
	reconciled, err := f.db.ReconcileFoundryLoadMarker(ctx, f.loadID, string(other.LoadLabel()))
	require.NoError(t, err)
	assert.False(t, reconciled, "a label no remap of the load moves to")
	assert.Equal(t, f.versionID, loadVersion(t, f.loadID))

	reconciled, err = f.db.ReconcileFoundryLoadMarker(ctx, f.loadID, string(to.LoadLabel()))
	require.NoError(t, err)
	assert.True(t, reconciled)
	assert.Equal(t, to.ID, loadVersion(t, f.loadID))
	assert.Empty(t, markerOf(t, f.loadID))
	assert.Empty(t, remapRows(t, f.loadID), "the job's next attempt owes the reads")
	assert.Contains(t, members(t, f.loadID), f.doc)

	reconciled, err = f.db.ReconcileFoundryLoadMarker(ctx, f.loadID, string(to.LoadLabel()))
	require.NoError(t, err)
	assert.False(t, reconciled, "done once: the row is where the marker is")
	label, err = f.db.FoundryLoadRemapLabel(ctx, f.loadID)
	require.NoError(t, err)
	assert.Empty(t, label, "no remap moves the load from where it is now")
}

// A remap that ended may still have moved the marker unrecorded (its
// marker_moved lost to a crash on its last attempt), so a reader with no
// version to go by finds it; while a fill of the load moves it from the same
// version, either move may be the marker's, so it finds none.
func TestFoundryLoadRemapLabelIsTheOneMove(t *testing.T) {
	ctx := context.Background()
	f := newReloadFixture(t, "RE")
	to, job := f.remapped(t, "RE")
	label, err := f.db.FoundryLoadRemapLabel(ctx, f.loadID)
	require.NoError(t, err)
	assert.Equal(t, string(to.LoadLabel()), label, "a running remap")

	assert.Equal(t, model.FoundryGraphJobEnded, f.end(t, job, "RE", model.FoundryGraphJobOutcome{
		Status: model.FoundryGraphJobFailed, GraphUntouched: true, Error: "the agent stopped: gave up after 3 attempts",
	}))
	label, err = f.db.FoundryLoadRemapLabel(ctx, f.loadID)
	require.NoError(t, err)
	assert.Equal(t, string(to.LoadLabel()), label, "an ended remap may have moved the marker")
	assert.Equal(t, f.versionID, loadVersion(t, f.loadID))

	_, err = testDB.Exec(`INSERT INTO foundry_heal_fills (id, ontology_id, load_id, fingerprint, from_version_id, to_version_id, state)
VALUES (?, ?, ?, ?, ?, ?, 'moving')`, id26("HF-RE"), f.ontology.ID, f.loadID, fingerprint("RE"), f.versionID, f.draftVersion(t, "RE-3", reloadTOML).ID)
	require.NoError(t, err)
	label, err = f.db.FoundryLoadRemapLabel(ctx, f.loadID)
	require.NoError(t, err)
	assert.Empty(t, label, "a fill from the load's version may have moved the marker instead")
	assert.Equal(t, f.versionID, loadVersion(t, f.loadID))
}
