package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// GetLastPublishedFoundryFindingRun is the ontology's newest published run:
// the run its visibility counts are cached against. ErrNotFound for none.
func (s *mysqlDB) GetLastPublishedFoundryFindingRun(ctx context.Context, ontologyID string) (*model.FoundryFindingsRun, error) {
	return scanFoundryFindingRun(s.db.QueryRowContext(ctx, `SELECT `+foundryFindingRunColumns+` FROM foundry_finding_runs
WHERE ontology_id=? AND status='published' ORDER BY started_at DESC, id DESC LIMIT 1`, ontologyID))
}

// FoundryFindingHelixRequestsSince is how many background Helix requests the
// workspace's findings runs made since a time, running ones included (a run
// records its count at each renewal of its lease): the day's bound on
// scheduled work holds across restarts and replicas.
func (s *mysqlDB) FoundryFindingHelixRequestsSince(ctx context.Context, workspaceID string, since time.Time) (uint64, error) {
	var n sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT SUM(helix_requests) FROM foundry_finding_runs WHERE workspace_id=? AND started_at >= ?`,
		workspaceID, since.UTC()).Scan(&n); err != nil {
		return 0, fmt.Errorf("count findings requests: %w", err)
	}
	return uint64(max(n.Int64, 0)), nil
}

// FoundryFindingRecheckRequestsSince is the same for the ontology's recheck
// runs alone: what the ontology's daily recheck allowance has spent.
func (s *mysqlDB) FoundryFindingRecheckRequestsSince(ctx context.Context, ontologyID string, since time.Time) (uint64, error) {
	var n sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT SUM(helix_requests) FROM foundry_finding_runs WHERE ontology_id=? AND reason='recheck' AND started_at >= ?`,
		ontologyID, since.UTC()).Scan(&n); err != nil {
		return 0, fmt.Errorf("count recheck requests: %w", err)
	}
	return uint64(max(n.Int64, 0)), nil
}

// FoundryFindingAgentRanSince says the ontology's swarm ran in a run that
// started since a time: it runs at most once a day.
func (s *mysqlDB) FoundryFindingAgentRanSince(ctx context.Context, ontologyID string, since time.Time) (bool, error) {
	var ran bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_finding_runs WHERE ontology_id=? AND agent='ran' AND started_at >= ?)`,
		ontologyID, since.UTC()).Scan(&ran); err != nil {
		return false, fmt.Errorf("find the swarm's last run: %w", err)
	}
	return ran, nil
}

// StaleFoundryFinding ends an open finding a person's re-check found no longer
// holds, for reason, as findings.Next makes of Lost, in one transaction under
// the finding's lock. It returns the finding as it is then (with its proof and
// context); a finding that is not open is returned unchanged. ErrNotFound for
// none.
func (s *mysqlDB) StaleFoundryFinding(ctx context.Context, ontologyID, fingerprint string, reason model.FindingStaleReason) (*model.FoundryFinding, error) {
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		f, err := tx.lockFoundryFinding(ctx, ontologyID, fingerprint)
		if err != nil {
			return err
		}
		if _, open := f.Status.(model.FindingOpen); !open {
			return nil
		}
		return tx.staleFoundryFinding(ctx, ontologyID, fingerprint, reason)
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return s.GetFoundryFinding(ctx, ontologyID, fingerprint)
}
