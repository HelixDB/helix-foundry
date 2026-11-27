package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Spend on the model work of findings: the swarm, hunts' hunters and a hunt
// draft share a workspace's month (monthly_usd, the owner's cap or the host's
// default), each call reserving the most it may cost, counting its retries,
// before it is made and settling what it cost after. Hunts may hold at most
// 60% of the month, and the swarm and drafts may not reserve into what the
// active hunts' remaining weekly runs need (each FoundryHuntRunMicros), up to
// that 60%, so neither starves the other.
//
// A reservation locks the workspace's settings row FOR UPDATE, after an upsert
// of it so the row is there to lock, so concurrent reservations of one
// workspace, from any replica, see each other's whole.

const (
	// FoundryHuntShare is the hunts' share of a month, in percent.
	FoundryHuntShare = 60
	// FoundryHuntRunMicros is what one hunt goal's weekly run may cost: the
	// hunter's $1.00 and its lead refuter's $0.25.
	FoundryHuntRunMicros = 1_250_000
)

// ReserveFoundryFindingSpend reserves r.Micros of r.Month's spend for a call
// of r.Component, or says what stopped it (FoundryFindingSpendFits when it
// made the reservation): the month's cap, the hunts' share, or the hunts'
// remaining runs. Settle it with SettleFoundryFindingSpend.
func (s *mysqlDB) ReserveFoundryFindingSpend(ctx context.Context, r model.FoundryFindingsSpendRequest) (model.FoundryFindingsSpendStop, error) {
	if r.Micros <= 0 {
		return "", fmt.Errorf("a reservation of nothing")
	}
	stop := model.FoundryFindingsSpendFits
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_findings_settings (workspace_id) VALUES (?) ON DUPLICATE KEY UPDATE workspace_id=workspace_id`, r.WorkspaceID); err != nil {
			return fmt.Errorf("make findings settings: %w", err)
		}
		var cap sql.NullInt64
		if err := tx.db.QueryRowContext(ctx, `SELECT monthly_usd_micros FROM foundry_findings_settings WHERE workspace_id=? FOR UPDATE`, r.WorkspaceID).Scan(&cap); err != nil {
			return fmt.Errorf("lock findings settings: %w", err)
		}
		monthCap := r.Cap
		if cap.Valid {
			monthCap = cap.Int64
		}
		month := r.Month.UTC().Format("2006-01")
		rows, err := tx.db.QueryContext(ctx, `SELECT component, CAST(SUM(settled_usd_micros + reserved_usd_micros) AS SIGNED) FROM foundry_finding_spend
WHERE workspace_id=? AND month=? GROUP BY component`, r.WorkspaceID, month)
		if err != nil {
			return err
		}
		var total, hunts int64
		for rows.Next() {
			var c string
			var n int64
			if err := rows.Scan(&c, &n); err != nil {
				_ = rows.Close()
				return err
			}
			total += n
			if c == string(model.FoundryFindingsHunts) {
				hunts = n
			}
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		huntCap := monthCap * FoundryHuntShare / 100
		switch {
		case total+r.Micros > monthCap:
			stop = model.FoundryFindingsSpendMonth
		case r.Component == model.FoundryFindingsHunts && hunts+r.Micros > huntCap:
			stop = model.FoundryFindingsSpendHuntShare
		case r.Component != model.FoundryFindingsHunts:
			end := time.Date(r.Month.Year(), r.Month.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			var runs int64
			if err := tx.db.QueryRowContext(ctx, `SELECT CAST(COALESCE(SUM(IF(hunt_due_at >= ?, 0,
  1 + FLOOR(TIMESTAMPDIFF(SECOND, GREATEST(hunt_due_at, NOW(6)), ?) / 604800))), 0) AS SIGNED) FROM foundry_goals
WHERE workspace_id=? AND status='active' AND kind='hunt' AND hunt_due_at IS NOT NULL`, end, end, r.WorkspaceID).Scan(&runs); err != nil {
				return fmt.Errorf("count the hunts' remaining runs: %w", err)
			}
			held := min(runs*FoundryHuntRunMicros, max(huntCap-hunts, 0))
			if total+r.Micros > monthCap-held {
				stop = model.FoundryFindingsSpendHuntsDue
			}
		}
		if stop != model.FoundryFindingsSpendFits {
			return nil
		}
		_, err = tx.db.ExecContext(ctx, `INSERT INTO foundry_finding_spend (workspace_id, month, ontology_id, component, reserved_usd_micros) VALUES (?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE reserved_usd_micros=reserved_usd_micros + VALUES(reserved_usd_micros)`, r.WorkspaceID, month, r.OntologyID, string(r.Component), r.Micros)
		return err
	})
	return stop, err
}

// SettleFoundryFindingSpend ends a reservation of reserved micros with what
// the call cost: the reservation is given back and used (never more than was
// reserved, or the month's cap could be passed) is spent. ErrNotFound when
// nothing was reserved there.
func (s *mysqlDB) SettleFoundryFindingSpend(ctx context.Context, workspaceID, ontologyID string, month time.Time, c model.FoundryFindingsComponent, reserved, used int64) error {
	if reserved < 0 || used < 0 || used > reserved {
		return fmt.Errorf("a call that cost %d of the %d it reserved", used, reserved)
	}
	err := execOrNotFound(ctx, s.db, `UPDATE foundry_finding_spend SET reserved_usd_micros=reserved_usd_micros - ?, settled_usd_micros=settled_usd_micros + ?
WHERE workspace_id=? AND month=? AND ontology_id=? AND component=? AND reserved_usd_micros >= ?`, reserved, used, workspaceID, month.UTC().Format("2006-01"), ontologyID, string(c), reserved)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("settle findings spend: %w", err)
	}
	return err
}

// FoundryFindingMonthSpend is a workspace's spend in a month, by ontology and
// component.
func (s *mysqlDB) FoundryFindingMonthSpend(ctx context.Context, workspaceID string, month time.Time) ([]model.FoundryFindingsSpend, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ontology_id, component, settled_usd_micros, reserved_usd_micros FROM foundry_finding_spend
WHERE workspace_id=? AND month=? ORDER BY ontology_id, component`, workspaceID, month.UTC().Format("2006-01"))
	if err != nil {
		return nil, fmt.Errorf("read findings spend: %w", err)
	}
	return scanAll(rows, func(r rowScanner) (model.FoundryFindingsSpend, error) {
		var sp model.FoundryFindingsSpend
		var c string
		err := r.Scan(&sp.OntologyID, &c, &sp.Settled, &sp.Reserved)
		sp.Component = model.FoundryFindingsComponent(c)
		return sp, err
	})
}
