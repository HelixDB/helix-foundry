package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// isDeadlock reports MySQL error 1213: InnoDB rolled the transaction back
// to break a deadlock, so running it again from the start may succeed.
func isDeadlock(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1213
}

// isDuplicateKey reports MySQL error 1062: a unique key refused the write.
func isDuplicateKey(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1062
}

// rowScanner is the *sql.Row / *sql.Rows shared interface used by scan helpers.
type rowScanner interface {
	Scan(dest ...any) error
}

// scanAll scans every row of rows with scan, then closes rows.
func scanAll[T any](rows *sql.Rows, scan func(rowScanner) (T, error)) ([]T, error) {
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// execOrNotFound runs an exec statement and returns ErrNotFound when it affected no rows.
// Callers use it for guarded writes (e.g. `UPDATE … WHERE id=? AND status='pending'`) where a
// 0-row result means the target row was absent or its WHERE guard didn't hold.
func execOrNotFound(ctx context.Context, db Executor, q string, args ...any) error {
	res, err := db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func nullJSON(j json.RawMessage) any {
	if len(j) == 0 {
		return nil
	}
	return string(j)
}

func joinComma(parts []string) string {
	return strings.Join(parts, ", ")
}

// whereClause renders AND conditions as " WHERE a AND b", or "" when there are none.
func whereClause(conds []string) string {
	if len(conds) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(conds, " AND ")
}

// idPlaceholders is n comma-separated placeholders, for an IN list.
func idPlaceholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// mapRows scans every row of rows with scan into a map by the key scan
// returns, then closes rows.
func mapRows[T any](rows *sql.Rows, scan func(rowScanner) (string, T, error)) (map[string]T, error) {
	defer rows.Close()
	out := map[string]T{}
	for rows.Next() {
		key, v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out[key] = v
	}
	return out, rows.Err()
}

func toAnySlice(ids []string) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// lockByID locks table's rows that match which (with args), in id order,
// until the transaction ends, and returns their ids. It finds them without
// a lock, then locks them by primary key: a locking scan of another index
// locks that index's entry before the row, where a write that holds the row
// takes them the other way round, and locks the entries beside those it
// wants, other workspaces' among them. A row that no longer matches once
// locked is left out; one that came to match since the transaction first
// read is missed, so the caller holds a lock that keeps any from doing so.
func (s *mysqlDB) lockByID(ctx context.Context, table, which string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM `+table+` WHERE `+which, args...)
	if err != nil {
		return nil, err
	}
	ids, err := scanStrings(rows)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	rows, err = s.db.QueryContext(ctx, `SELECT id FROM `+table+` FORCE INDEX (PRIMARY)
WHERE id IN (`+idPlaceholders(len(ids))+`) AND `+which+` ORDER BY id FOR UPDATE`, append(toAnySlice(ids), args...)...)
	if err != nil {
		return nil, err
	}
	return scanStrings(rows)
}

type timeIDCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        string    `json:"id"`
}

func encodeTimeIDCursor(createdAt time.Time, id string) (string, error) {
	raw, err := json.Marshal(timeIDCursor{CreatedAt: createdAt.UTC(), ID: id})
	if err != nil {
		return "", fmt.Errorf("encode page token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// decodeTimeIDCursor reads a token encodeTimeIDCursor made; any other is
// ErrInvalidPageToken.
func decodeTimeIDCursor(token string) (timeIDCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return timeIDCursor{}, fmt.Errorf("%w: %v", ErrInvalidPageToken, err)
	}
	var cursor timeIDCursor
	if err := json.Unmarshal(raw, &cursor); err != nil {
		return timeIDCursor{}, fmt.Errorf("%w: %v", ErrInvalidPageToken, err)
	}
	if cursor.CreatedAt.IsZero() || strings.TrimSpace(cursor.ID) == "" {
		return timeIDCursor{}, fmt.Errorf("%w: missing cursor fields", ErrInvalidPageToken)
	}
	return cursor, nil
}

// inTx runs fn in a transaction of its own, or, inside a host's (InTx), in
// that one.
func (s *mysqlDB) inTx(ctx context.Context, fn func(*mysqlDB) error) error {
	if s.root == nil {
		return fn(s)
	}
	return s.WithTx(ctx, func(txDB Store) error { return fn(txDB.(*mysqlDB)) })
}

func stringPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

func timePtr(v sql.NullTime) *time.Time {
	if !v.Valid {
		return nil
	}
	return &v.Time
}

// scanStrings reads one string column of every row and closes rows.
func scanStrings(rows *sql.Rows) ([]string, error) {
	return scanAll(rows, func(row rowScanner) (v string, err error) {
		err = row.Scan(&v)
		return v, err
	})
}

// nullString is s as a nullable column's value: NULL when empty.
func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// marshalOrNil is v's JSON as a query argument, nil for a nil v.
func marshalOrNil[T any](v *T) (any, error) {
	if v == nil {
		return nil, nil
	}
	raw, err := json.Marshal(*v)
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}

// placeholderRows is n rows of width placeholders: "(?, ?), (?, ?)".
func placeholderRows(n, width int) string {
	row := "(" + strings.TrimSuffix(strings.Repeat("?, ", width), ", ") + ")"
	return strings.TrimSuffix(strings.Repeat(row+", ", n), ", ")
}
