package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// claimTurns is how workers claim a table's due rows in turn between
// workspaces, so one with much queued can't hold every worker. Its SQL names
// the row it is about by the table's own name, inside a subquery at least.
type claimTurns[T any] struct {
	// what names a row in errors, and columns are what scan reads of it.
	what, table, columns string
	scan                 func(rowScanner) (*T, error)
	// due is whether a row may be claimed now: its time has come or its
	// lease ran out, and its workspace has room for it and may start work
	// (Workspaces.Stopped). Its one argument is
	// how many of a workspace's rows may run at once. Every read of a claim
	// uses it, so whatever stops a row or a workspace belongs in it alone.
	due string
	// first orders the due rows by whose workspace goes next, and order a
	// workspace's own rows.
	first, order string
}

// claimCandidates is how many of a workspace's due rows, in their order, a
// claim tries to lock before it moves on to the next workspace.
const claimCandidates = 4

// workspace is the statement that picks the workspace whose turn it is, past
// those tried. It locks nothing.
func (c claimTurns[T]) workspace(tried int) string {
	query := `SELECT workspace_id FROM ` + c.table + ` WHERE ` + c.due
	if tried > 0 {
		query += ` AND workspace_id NOT IN (` + idPlaceholders(tried) + `)`
	}
	return query + ` ORDER BY ` + c.first + ` LIMIT 1`
}

// claim leases a due row to workerID (claimLease, whose claimed it takes),
// while its workspace runs fewer than maxRunning. Nil means none is due.
//
// Claims in one workspace take turns: each locks the workspace's row first,
// before its transaction reads anything, so its count reads what every claim
// before it committed, and maxRunning holds however many workers claim at
// once. The workspace comes from a read before the transaction, without a
// lock: claims at once read the same one, and each that finds it full (or its
// due rows taken) by the time it holds the lock reads again past the
// workspaces it tried, so workers claiming together still each get a row
// while any workspace has one due. A workspace that is gone has no row to
// lock: its rows, which only end, are claimed without taking turns.
func (c claimTurns[T]) claim(ctx context.Context, s *mysqlDB, workerID string, lease time.Duration, maxRunning int,
	claimed func(tx *sql.Tx, row *T, now, leaseUntil time.Time) error) (*T, error) {
	var tried []any
	for {
		var workspaceID string
		switch err := s.db.QueryRowContext(ctx, c.workspace(len(tried)), append([]any{maxRunning}, tried...)...).Scan(&workspaceID); {
		case errors.Is(err, sql.ErrNoRows):
			return nil, nil
		case err != nil:
			return nil, fmt.Errorf("select %s claim: %w", c.what, err)
		}
		row, err := claimLease(ctx, s.root, c.what, c.table, workerID, lease, func(tx *sql.Tx) (*T, string, error) {
			return c.lock(ctx, s, tx, workspaceID, maxRunning)
		}, claimed)
		if row != nil || err != nil {
			return row, err
		}
		tried = append(tried, workspaceID)
	}
}

// lock locks workspaceID, then the first of its due rows no other
// transaction holds: ErrNotFound when it has none by then, or others hold
// each of its first claimCandidates.
//
// The candidates come from a read that locks nothing, and each is then locked
// by its id alone. No index holds one workspace's due rows, so a locking read
// of them would go through every workspace's and lock those too (InnoDB locks
// the rows a locking read scans, not only those it returns), and claims in
// other workspaces would skip their own. That read is
// the transaction's first plain one, made once the workspace's lock is held,
// so it, and the counts the locking reads make (a locking clause locks only
// the outer query's rows; Vitess cannot parse FOR UPDATE OF), see every claim
// the workspace's earlier turns committed.
func (c claimTurns[T]) lock(ctx context.Context, s *mysqlDB, tx *sql.Tx, workspaceID string, maxRunning int) (*T, string, error) {
	if err := s.workspaces.Lock(ctx, tx, workspaceID); err != nil && !errors.Is(err, ErrNotFound) {
		return nil, "", fmt.Errorf("lock workspace %s: %w", workspaceID, err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM `+c.table+` WHERE workspace_id=? AND `+c.due+`
ORDER BY `+c.order+` LIMIT `+fmt.Sprint(claimCandidates), workspaceID, maxRunning)
	if err != nil {
		return nil, "", err
	}
	ids, err := scanAll(rows, func(r rowScanner) (id string, err error) { return id, r.Scan(&id) })
	if err != nil {
		return nil, "", err
	}
	for _, id := range ids {
		row, err := c.scan(tx.QueryRowContext(ctx, `SELECT `+c.columns+` FROM `+c.table+` WHERE id=? AND `+c.due+`
FOR UPDATE SKIP LOCKED`, id, maxRunning))
		if errors.Is(err, ErrNotFound) {
			continue // held by another transaction, or no longer due
		}
		return row, id, err
	}
	return nil, "", ErrNotFound
}
