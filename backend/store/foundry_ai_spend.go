package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The ledger of what workspaces' AI work costs
// (migrations/20270210900000_foundry_ai_spend.sql), which only the meter
// (backend/workspace/allowance) opens, reports to and reads. Every admission
// under a limit holds the workspace's lock, so attempts in any process count
// each other; a report takes no lock but its own row's, and goes by the row's
// id, so a worker that lost its lease can still say what it spent.

var (
	// ErrAIUsedUp refuses an attempt whose workspace has spent its limit.
	ErrAIUsedUp = errors.New("store: the workspace's AI allowance is used up")
	// ErrAIHeld refuses an attempt while running ones hold what is left of
	// the limit: it may fit once they end.
	ErrAIHeld = errors.New("store: running work holds what is left of the workspace's AI allowance")
)

// aiSpendHold is how long an attempt that reports nothing holds what it asked:
// one whose process died holds it no longer.
const aiSpendHold = 10 * time.Minute

// OpenFoundryAISpend records an attempt about to call a model and returns what
// it may spend before it reports: what it asked or, for a Partial one, no more
// than limit has left. An attempt its subject left open at the same work is
// closed at what it last reported, as its process died.
//
// With a limit it holds the workspace's lock, admits while anything of the
// limit is left, and otherwise records nothing: ErrAIUsedUp once that much is
// spent, else ErrAIHeld; ErrNotFound when the workspace is gone. A nil limit
// admits all. ErrConflict is another attempt at the same work of its subject,
// opened at the same moment.
func (s *mysqlDB) OpenFoundryAISpend(ctx context.Context, a model.AISpend, limit *model.AILimit) (grantMicros int64, err error) {
	helix := a.Payer == model.AIPayerHelix
	switch {
	case a.ID == "" || a.WorkspaceID == "" || a.SubjectID == "":
		return 0, fmt.Errorf("AI work is of a workspace and a subject")
	case !a.Work.Valid() || !a.Payer.Valid():
		return 0, fmt.Errorf("unknown AI work %q or payer %q", a.Work, a.Payer)
	case a.AskMicros < 0 || helix && a.AskMicros == 0:
		return 0, fmt.Errorf("AI work on Helix's key holds something, not %d", a.AskMicros)
	}
	var refused error
	err = s.withTx(ctx, func(tx *mysqlDB) error {
		grantMicros, refused = a.AskMicros, nil
		if limit != nil {
			if err := tx.workspaces.Lock(ctx, tx.db, a.WorkspaceID); err != nil {
				return err
			}
		}
		// Found without a lock, then closed by id: an UPDATE that finds no
		// row locks the gap, over which two inserts would then deadlock.
		var left string
		switch err := tx.db.QueryRowContext(ctx, `SELECT id FROM foundry_ai_spend WHERE open_subject=? AND work=?`,
			a.SubjectID, string(a.Work)).Scan(&left); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_ai_spend SET hold_micros=0 WHERE id=?`, left); err != nil {
				return err
			}
		}
		if limit != nil {
			spent, err := tx.SumFoundryAISpend(ctx, a.WorkspaceID, limit.Since)
			if err != nil {
				return err
			}
			var all model.AISpent
			for _, w := range spent {
				all.Micros += w.Micros
				all.CountedMicros += w.CountedMicros
			}
			// A refusal commits all the same: the attempt closed above is over.
			switch {
			case all.Micros >= limit.Micros:
				refused = ErrAIUsedUp
				return nil
			case all.CountedMicros >= limit.Micros:
				refused = ErrAIHeld
				return nil
			case a.Partial:
				grantMicros = min(grantMicros, limit.Micros-all.CountedMicros)
			}
		}
		hold := grantMicros
		if !helix {
			hold = 0
		}
		_, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_ai_spend (id, workspace_id, work, subject_id, payer, hold_micros, hold_until)
VALUES (?, ?, ?, ?, ?, ?, NOW(6) + INTERVAL ? MICROSECOND)`,
			a.ID, a.WorkspaceID, string(a.Work), a.SubjectID, string(a.Payer), hold, aiSpendHold.Microseconds())
		if isDuplicateKey(err) {
			return ErrConflict
		}
		return err
	})
	if err == nil {
		err = refused
	}
	if err != nil {
		return 0, err
	}
	return grantMicros, nil
}

// RecordFoundryAISpend says attempt id has spent usdMicros so far, and holds
// what it asked for as long again. What it spent never goes down, and a report
// that comes after the attempt was closed still counts.
func (s *mysqlDB) RecordFoundryAISpend(ctx context.Context, id string, usdMicros int64) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_ai_spend
SET usd_micros=GREATEST(usd_micros, ?), hold_until=NOW(6) + INTERVAL ? MICROSECOND WHERE id=?`, usdMicros, aiSpendHold.Microseconds(), id)
}

// CloseFoundryAISpend ends attempt id, which spent usdMicros, or what it
// reported before if that was more: it holds nothing from now on.
func (s *mysqlDB) CloseFoundryAISpend(ctx context.Context, id string, usdMicros int64) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_ai_spend SET usd_micros=GREATEST(usd_micros, ?), hold_micros=0 WHERE id=?`, usdMicros, id)
}

// closeFoundryAISpendOf ends what subjectID left open, its attempt's worker
// having lost it, and returns what every attempt of it came to: what a
// subject ended by anyone but its worker is charged. A generation's title is
// written beside its attempts and is none of them. Read without a lock, as
// OpenFoundryAISpend finds the one before.
func (s *mysqlDB) closeFoundryAISpendOf(ctx context.Context, subjectID string) (usdMicros int64, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, usd_micros, hold_micros > 0 FROM foundry_ai_spend
WHERE subject_id=? AND work<>?`, subjectID, string(model.AIWorkDraftTitle))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var open []string
	for rows.Next() {
		var id string
		var spent int64
		var held bool
		if err := rows.Scan(&id, &spent, &held); err != nil {
			return 0, err
		}
		usdMicros += spent
		if held {
			open = append(open, id)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, id := range open {
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_ai_spend SET hold_micros=0 WHERE id=?`, id); err != nil {
			return 0, err
		}
	}
	return usdMicros, nil
}

// foundryAISpent is a workspace's spend on Helix's key by kind of work, all of
// it read from foundry_ai_spend_period_idx.
const foundryAISpent = `SELECT work, SUM(usd_micros), SUM(IF(hold_until > NOW(6), GREATEST(usd_micros, hold_micros), usd_micros))
FROM foundry_ai_spend WHERE workspace_id=? AND payer='helix' AND started_at >= ? GROUP BY work`

// SumFoundryAISpend is what the workspace's attempts that started at since or
// later came to on Helix's key, by kind of work; a kind with none is left out.
func (s *mysqlDB) SumFoundryAISpend(ctx context.Context, workspaceID string, since time.Time) (map[model.AIWork]model.AISpent, error) {
	rows, err := s.db.QueryContext(ctx, foundryAISpent, workspaceID, since.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[model.AIWork]model.AISpent{}
	for rows.Next() {
		var work model.AIWork
		var spent model.AISpent
		if err := rows.Scan(&work, &spent.Micros, &spent.CountedMicros); err != nil {
			return nil, err
		}
		out[work] = spent
	}
	return out, rows.Err()
}
