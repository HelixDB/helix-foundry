package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Calls of a person that findings limit by their rate (migration
// 20261228000000, foundry_finding_calls): a row each, counted in a window
// under the workspace's settings row, so two replicas never both take the last
// call. Rows older than foundryFindingCallsKept are deleted by the next call of
// the workspace.

// foundryFindingCallsKept is how long a call is remembered: the longest window.
const foundryFindingCallsKept = 48 * time.Hour

// foundryFindingCallRule is one limit: at most max calls of a kind per value of
// the column by in window.
type foundryFindingCallRule struct {
	by     string
	window time.Duration
	max    int
}

var foundryFindingCallRules = map[model.FoundryFindingsCallKind][]foundryFindingCallRule{
	model.FoundryFindingsCallDraft:    {{"user_id", time.Hour, 5}, {"workspace_id", 24 * time.Hour, 20}},
	model.FoundryFindingsCallCheck:    {{"subject", 5 * time.Minute, 1}, {"ontology_id", time.Hour, 12}},
	model.FoundryFindingsCallDiscover: {{"subject", 24 * time.Hour, 1}},
	model.FoundryFindingsCallRun:      {{"ontology_id", time.Hour, 1}},
}

// FoundryFindingCallLimited is ErrLimitExceeded for a call over a rate limit,
// with how long until the oldest call in its window leaves it.
type FoundryFindingCallLimited struct {
	Kind  model.FoundryFindingsCallKind
	Retry time.Duration
}

func (e *FoundryFindingCallLimited) Error() string {
	return fmt.Sprintf("store: too many %s calls, try again in %s", e.Kind, e.Retry.Round(time.Second))
}

func (e *FoundryFindingCallLimited) Unwrap() error { return ErrLimitExceeded }

// ReserveFoundryFindingCall counts a call against its limits and records it, in
// one transaction under the workspace's lock: a *FoundryFindingCallLimited
// (which is ErrLimitExceeded) when a limit of its kind is reached, nothing
// recorded then.
func (s *mysqlDB) ReserveFoundryFindingCall(ctx context.Context, c model.FoundryFindingsCall) error {
	return s.WithTx(ctx, func(txDB Store) error { return txDB.(*mysqlDB).reserveFoundryFindingCall(ctx, c) })
}

func (s *mysqlDB) reserveFoundryFindingCall(ctx context.Context, c model.FoundryFindingsCall) error {
	rules, ok := foundryFindingCallRules[c.Kind]
	switch {
	case !ok:
		return fmt.Errorf("unknown findings call kind %q", c.Kind)
	case c.WorkspaceID == "" || c.OntologyID == "" || c.UserID == "":
		return fmt.Errorf("a findings call is a person's, of a workspace and an ontology")
	case (c.Kind == model.FoundryFindingsCallCheck || c.Kind == model.FoundryFindingsCallDiscover) == (c.Subject == ""):
		return fmt.Errorf("a %s call %s a subject", c.Kind, map[bool]string{true: "needs", false: "has no"}[c.Subject == ""])
	}
	// The settings row is the workspace's lock for its calls and spend.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_findings_settings (workspace_id) VALUES (?) ON DUPLICATE KEY UPDATE workspace_id=workspace_id`, c.WorkspaceID); err != nil {
		return fmt.Errorf("make findings settings: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `SELECT 1 FROM foundry_findings_settings WHERE workspace_id=? FOR UPDATE`, c.WorkspaceID); err != nil {
		return fmt.Errorf("lock findings settings: %w", err)
	}
	value := map[string]string{"user_id": c.UserID, "subject": c.Subject, "ontology_id": c.OntologyID, "workspace_id": c.WorkspaceID}
	for _, r := range rules {
		var n int
		var retry *int64
		// by is one of the four column names above, never input.
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), TIMESTAMPDIFF(MICROSECOND, NOW(6), MIN(at) + INTERVAL ? MICROSECOND) FROM foundry_finding_calls
WHERE workspace_id=? AND kind=? AND `+r.by+`=? AND at > NOW(6) - INTERVAL ? MICROSECOND`,
			r.window.Microseconds(), c.WorkspaceID, string(c.Kind), value[r.by], r.window.Microseconds()).Scan(&n, &retry); err != nil {
			return fmt.Errorf("count findings calls: %w", err)
		}
		if n >= r.max {
			wait := time.Second
			if retry != nil {
				wait = max(time.Duration(*retry)*time.Microsecond, time.Second)
			}
			return &FoundryFindingCallLimited{Kind: c.Kind, Retry: wait}
		}
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM foundry_finding_calls WHERE workspace_id=? AND at < NOW(6) - INTERVAL ? MICROSECOND`,
		c.WorkspaceID, foundryFindingCallsKept.Microseconds()); err != nil {
		return fmt.Errorf("prune findings calls: %w", err)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_finding_calls (workspace_id, ontology_id, kind, user_id, subject) VALUES (?, ?, ?, ?, ?)`,
		c.WorkspaceID, c.OntologyID, string(c.Kind), c.UserID, c.Subject)
	return err
}

// RequestFoundryFindingsRun is a person asking for the ontology's findings to
// be made now, in one transaction under the ontology's lock. With a goal id
// it is Hunt now: the active hunt goal's criteria pass and hunter are due now
// (at most one a day per goal; ErrNotFound for a goal that is no active hunt
// of the ontology). With none it owes a manual run now (at most one an hour per
// ontology). A *FoundryFindingCallLimited, which is ErrLimitExceeded, when the
// limit is reached; ErrNotFound when the ontology is not live. A run held by an
// enrichment purge waits for it.
func (s *mysqlDB) RequestFoundryFindingsRun(ctx context.Context, workspaceID, ontologyID, userID, goalID string) (model.FoundryFindingsRequested, error) {
	out := model.FoundryFindingsRequested{Reason: model.FoundryFindingsManual}
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if _, err := tx.lockLiveFoundryOntology(ctx, workspaceID, ontologyID); err != nil {
			return err
		}
		call := model.FoundryFindingsCall{Kind: model.FoundryFindingsCallRun, WorkspaceID: workspaceID, OntologyID: ontologyID, UserID: userID}
		if goalID != "" {
			var id string
			err := tx.db.QueryRowContext(ctx, `SELECT id FROM foundry_goals WHERE id=? AND ontology_id=? AND workspace_id=? AND status='active' AND kind='hunt' FOR UPDATE`,
				goalID, ontologyID, workspaceID).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			call.Kind, call.Subject = model.FoundryFindingsCallDiscover, goalID
			out.Reason = model.FoundryFindingsHunt
		}
		if err := tx.reserveFoundryFindingCall(ctx, call); err != nil {
			return err
		}
		if goalID != "" {
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_goals SET hunt_due_at=NOW(6), h1_due_at=NOW(6) WHERE id=?`, goalID); err != nil {
				return err
			}
		}
		if err := tx.oweFoundryFindings(ctx, workspaceID, ontologyID, out.Reason, 0, time0); err != nil {
			return err
		}
		// A person asking for a run is looking at the ontology: its hunter runs (it needs a look within 14 days).
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_finding_owed SET viewed_at=NOW(6) WHERE ontology_id=?`, ontologyID); err != nil {
			return err
		}
		return tx.db.QueryRowContext(ctx, `SELECT due_at FROM foundry_finding_owed WHERE ontology_id=?`, ontologyID).Scan(&out.Due)
	})
	return out, err
}
