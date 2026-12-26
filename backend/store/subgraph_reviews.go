package store

import (
	"context"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// VerifySubgraph records that r.VerifiedByUserID verified the subgraph
// r.NameAt of version r.VersionID by its digest, r.Digest: the version must
// be one of r.WorkspaceID's ontology r.OntologyID's and declare a subgraph
// of that name whose digest it is (ErrNotFound otherwise). Verifying a
// digest again, by anyone and under any name, replaces the record, so the
// newest is kept. r.VerifiedAt is set to what is stored.
func (s *mysqlDB) VerifySubgraph(ctx context.Context, r *model.OntologySubgraphReview) error {
	if r.WorkspaceID == "" || r.OntologyID == "" || r.VersionID == "" || r.NameAt == "" || r.Digest == "" || r.VerifiedByUserID == "" {
		return fmt.Errorf("a subgraph review is a person's, of a version's subgraph and its digest")
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO foundry_ontology_subgraph_reviews (ontology_id, digest, workspace_id, name_at, version_id,
  verified_by_user_id)
SELECT v.ontology_id, ?, v.workspace_id, ?, v.id, ? FROM foundry_ontology_versions v
WHERE v.id=? AND v.ontology_id=? AND v.workspace_id=?
  AND JSON_CONTAINS(COALESCE(v.subgraphs, JSON_ARRAY()), JSON_OBJECT('name', ?, 'digest', ?))
ON DUPLICATE KEY UPDATE name_at=VALUES(name_at), version_id=VALUES(version_id), verified_by_user_id=VALUES(verified_by_user_id),
  verified_at=NOW(6)`,
		r.Digest, r.NameAt, r.VerifiedByUserID, r.VersionID, r.OntologyID, r.WorkspaceID, r.NameAt, r.Digest)
	if err != nil {
		return fmt.Errorf("verify subgraph: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return s.db.QueryRowContext(ctx, `SELECT verified_at FROM foundry_ontology_subgraph_reviews WHERE ontology_id=? AND digest=?`,
		r.OntologyID, r.Digest).Scan(&r.VerifiedAt)
}

// ListSubgraphReviews returns an ontology's subgraph reviews, by name, the
// newest of each name first: a version's subgraph is verified when a review
// has its digest, and changed since when the newest of its name has another.
func (s *mysqlDB) ListSubgraphReviews(ctx context.Context, ontologyID string) ([]model.OntologySubgraphReview, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ontology_id, workspace_id, digest, name_at, version_id, verified_by_user_id, verified_at
FROM foundry_ontology_subgraph_reviews WHERE ontology_id=? ORDER BY name_at, verified_at DESC, digest`, ontologyID)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, func(row rowScanner) (r model.OntologySubgraphReview, err error) {
		err = row.Scan(&r.OntologyID, &r.WorkspaceID, &r.Digest, &r.NameAt, &r.VersionID, &r.VerifiedByUserID, &r.VerifiedAt)
		return r, err
	})
}
