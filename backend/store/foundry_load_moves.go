package store

import (
	"context"
	"database/sql"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A version stored by a partition revision (a split) differs from its parent
// in subgraph membership only: the worker proved it before it stored the
// version. Two versions are membership-equal when following "a split of"
// upward from each ends at the same version, their root, and a load of one
// is read at the other as it is. Making such a version current therefore
// moves the ontology's current load to it in one transaction
// (moveCurrentFoundryLoad), with no engine call and nothing written to the
// graph: the load's marker keeps the label of the version it was written
// at, which a foundry_load_moves row records for as long as the load is read
// at another (model.FoundryLoad.MarkerVersion).

// foundrySplitRootSteps is how many steps the walk from a version to its
// root takes at most. A longer chain of splits is not followed: its
// versions are equal to none.
const foundrySplitRootSteps = 64

// foundrySplitRoot follows "a split of" upward from version versionID of the
// ontology to the first version that is not one: a version is a split of
// the parent its generation names when that generation is a revision whose
// input holds a partition and that stored the version (a dry run stores
// none). A version without such a generation is its own root. It reads no
// definition. bounded is false when the walk did not end within
// foundrySplitRootSteps.
func (s *mysqlDB) foundrySplitRoot(ctx context.Context, ontologyID, versionID string) (root string, bounded bool, err error) {
	root = versionID
	// One read more than the steps: the last finds the root is one.
	for range foundrySplitRootSteps + 1 {
		var parent sql.NullString
		err := s.db.QueryRowContext(ctx, `SELECT JSON_UNQUOTE(JSON_EXTRACT(g.input, '$.revise.parent_version_id'))
FROM foundry_ontology_versions v
JOIN foundry_ontology_generations g ON g.id = v.generation_id AND g.result_version_id = v.id
WHERE v.id = ? AND v.ontology_id = ? AND v.format = 'agent_bundle'
  AND JSON_CONTAINS_PATH(g.input, 'one', '$.revise.partition')`, root, ontologyID).Scan(&parent)
		if err == sql.ErrNoRows || err == nil && parent.String == "" {
			return root, true, nil
		}
		if err != nil {
			return "", false, err
		}
		root = parent.String
	}
	return "", false, nil
}

// SameFoundrySplitRoot reports whether versions a and b of the ontology are
// membership-equal: one version, or two that differ only in what subgraph
// each item belongs to, each a split, or a split of a split, of one version.
// A load of one is read at the other as it is. It never reads a definition.
// A version the ontology doesn't have is equal to no other.
func (s *mysqlDB) SameFoundrySplitRoot(ctx context.Context, ontologyID, a, b string) (bool, error) {
	if a == b {
		return true, nil
	}
	rootA, bounded, err := s.foundrySplitRoot(ctx, ontologyID, a)
	if err != nil || !bounded {
		return false, err
	}
	rootB, bounded, err := s.foundrySplitRoot(ctx, ontologyID, b)
	return bounded && rootA == rootB, err
}

// foundryMarkerVersion is the version load loadID's graph records it under:
// the one its foundry_load_moves row keeps, else at, the version the load's
// row names. The caller holds the ontology's lock.
func (s *mysqlDB) foundryMarkerVersion(ctx context.Context, loadID, at string) (string, error) {
	var marker string
	switch err := s.db.QueryRowContext(ctx, `SELECT marker_version_id FROM foundry_load_moves WHERE load_id=?`, loadID).Scan(&marker); err {
	case nil:
		return marker, nil
	case sql.ErrNoRows:
		return at, nil
	default:
		return "", err
	}
}

// recordFoundryLoadMove records that load, which moveFoundryLoadVersion just
// moved from its version to version to, is now read at to: its marker
// records the version it did before the move. Moved to that version, the
// load is read where it was written and its row goes (back); to any other,
// the row keeps the marker's version, which no later move changes, and says
// who moved the load last. The caller holds the ontology's lock.
func (s *mysqlDB) recordFoundryLoadMove(ctx context.Context, load *model.FoundryLoad, to string, by *string) (back bool, err error) {
	marker, err := s.foundryMarkerVersion(ctx, load.ID, load.VersionID)
	if err != nil {
		return false, err
	}
	if marker == to {
		_, err := s.db.ExecContext(ctx, `DELETE FROM foundry_load_moves WHERE load_id=?`, load.ID)
		return true, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO foundry_load_moves (load_id, workspace_id, ontology_id, marker_version_id, moved_by_user_id)
VALUES (?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE moved_by_user_id=VALUES(moved_by_user_id), moved_at=NOW(6)`, load.ID, load.WorkspaceID, load.OntologyID, marker, by)
	return false, err
}

// moveCurrentFoundryLoad is what SetCurrentOntologyVersion does with o's
// current load once versionID is o's current version: nil when there is
// nothing to say, else whether the load moved to the version in place or
// was kept at its own, and why. The caller holds o's lock.
//
// Nothing is said, and nothing is read but one column of two versions, when
// the ontology has no current load, when the load is at the version
// already (so a call repeated after its answer was lost says nothing: the
// load's version tells), and when neither the version nor the load's
// declares subgraphs: two different versions without subgraphs are never
// membership-equal, so nothing could move, and an ontology nobody split
// answers as it always did.
//
// Otherwise the load is kept, at the first of these that holds: a subgraph
// reload of it is queued or running (its job writes at the load's version);
// it is not ready or partial; a heal fill of it is moving (the engine is moving its
// marker, and RecordFoundryLoadMove, which holds a job's lease and not the
// ontology's lock, acts only on a moving fill, so with none nothing else
// writes the load's version); a heal fill from its version was given up
// after its fold was sent (the marker may be ahead of the row, which
// ReconcileFoundryLoadMarker repairs only while the load is at that fill's
// from version); the two versions are not membership-equal; or they read
// other document sets, tables or table files (foundryMoveRefusals).
//
// Else the load's row and its queued and running jobs move to the version
// (moveFoundryLoadVersion), and recordFoundryLoadMove keeps what its marker
// records. A job running on the load holds the old definition and the
// marker's label, and both stay right: the marker does not move, and the
// two definitions write the same graph.
func (s *mysqlDB) moveCurrentFoundryLoad(ctx context.Context, o *model.FoundryOntology, versionID string, by *string) (*model.FoundryLoadMove, error) {
	if o.CurrentLoadID == nil {
		return nil, nil
	}
	load, err := s.GetFoundryLoad(ctx, o.ID, *o.CurrentLoadID)
	if err != nil {
		return nil, err
	}
	if load.VersionID == versionID {
		return nil, nil
	}
	declared, err := s.GetOntologyVersionSubgraphs(ctx, o.ID, versionID)
	if err != nil {
		return nil, err
	}
	loaded, err := s.GetOntologyVersionSubgraphs(ctx, o.ID, load.VersionID)
	if err != nil {
		return nil, err
	}
	if len(declared) == 0 && len(loaded) == 0 {
		return nil, nil
	}
	move := &model.FoundryLoadMove{LoadID: load.ID, FromVersionID: load.VersionID, FromVersion: load.Version}
	kept := func(why model.FoundryLoadKeptWhy) (*model.FoundryLoadMove, error) {
		move.Outcome = model.FoundryLoadKept{Why: why, LoadStatus: load.Status}
		return move, nil
	}
	// A reload writes the load at the version its job names, which a move
	// would change under it (moveFoundryLoadVersion retargets live jobs).
	switch live, err := s.liveFoundryGraphJob(ctx, o.ID); {
	case err != nil:
		return nil, err
	case live != nil && live.Kind == model.FoundryGraphJobReload && live.LoadID == load.ID:
		return kept(model.FoundryLoadKeptReloading)
	}
	if load.Status != model.FoundryLoadReady && load.Status != model.FoundryLoadPartial {
		return kept(model.FoundryLoadKeptNotServable)
	}
	var moving, failed bool
	if err := s.db.QueryRowContext(ctx, `SELECT
  EXISTS (SELECT 1 FROM foundry_heal_fills WHERE load_id=? AND state='moving'),
  EXISTS (SELECT 1 FROM foundry_heal_fills WHERE load_id=? AND from_version_id=? AND state='needs_load' AND failures>0)`,
		load.ID, load.ID, load.VersionID).Scan(&moving, &failed); err != nil {
		return nil, err
	}
	switch {
	case moving:
		return kept(model.FoundryLoadKeptMoving)
	case failed:
		return kept(model.FoundryLoadKeptMoveFailed)
	}
	equal, err := s.SameFoundrySplitRoot(ctx, o.ID, load.VersionID, versionID)
	if err != nil {
		return nil, err
	}
	if !equal {
		return kept(model.FoundryLoadKeptDiffers)
	}
	refusals, err := s.foundryMoveRefusals(ctx, o.ID, load.VersionID, versionID, scopeLive)
	if err != nil {
		return nil, err
	}
	if len(refusals) > 0 {
		return kept(model.FoundryLoadKeptSources)
	}
	moved, err := s.moveFoundryLoadVersion(ctx, load.ID, load.VersionID, versionID)
	if err != nil {
		return nil, err
	}
	if !moved {
		// Under the lock, with no fill moving, nothing else moves the load.
		return kept(model.FoundryLoadKeptMoving)
	}
	back, err := s.recordFoundryLoadMove(ctx, load, versionID, by)
	if err != nil {
		return nil, err
	}
	move.Outcome = model.FoundryLoadMoved{MarkerVersion: load.MarkerVersion, Back: back}
	return move, nil
}
