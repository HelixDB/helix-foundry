package connector

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

func (k *sqlserverKind) Capture(src Source, table string) Capture {
	var s DatabaseSettings
	if err := json.Unmarshal(src.Settings, &s); err == nil && s.CursorColumns[table] != "" && src.Allows(CaptureCursor) {
		return CaptureCursor
	}
	return CaptureFull
}

func (k *sqlserverKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	cursor, err := k.cursorChanges(ctx, src, tables, sqlserverCursors{}, nil)
	return Start{Cursor: cursor}, err
}

func (k *sqlserverKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var prev sqlserverCursors
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("%w: unreadable cursor: %v", ErrCursorExpired, err)
	}
	return k.cursorChanges(ctx, src, tables, prev, w)
}

// sqlserverCursors is a SQL Server connector's change cursor.
type sqlserverCursors struct {
	Tables map[string]sqlserverColumnCursor `json:"tables"`
}

type sqlserverColumnCursor struct {
	Column string `json:"column"`
	// After is where the next read starts, as SQL Server prints it: a
	// datetime2 in ISO 8601 (UTC for a datetimeoffset column), an integer, or
	// a rowversion in hex; empty while an integer column holds no value.
	After string `json:"after,omitempty"`
}

// How a cursor column is compared, by its INFORMATION_SCHEMA type.
const (
	// sqlserverCursorTime is a datetime, datetime2, smalldatetime or date
	// column: read from a bound ChangeOverlap before the earlier of the
	// server's local and UTC clocks, since it holds whichever the
	// application wrote.
	sqlserverCursorTime = "time"
	// sqlserverCursorOffset is a datetimeoffset, compared as an instant.
	sqlserverCursorOffset = "offset"
	// sqlserverCursorInt reads past the highest value of the last read.
	sqlserverCursorInt = "int"
	// sqlserverCursorRowversion reads from MIN_ACTIVE_ROWVERSION() as the
	// last read took it: every row below it had committed, so no change is
	// missed and none is read twice.
	sqlserverCursorRowversion = "rowversion"
)

func sqlserverCursorKind(typ string) string {
	switch strings.ToLower(typ) {
	case "datetime", "datetime2", "smalldatetime", "date":
		return sqlserverCursorTime
	case "datetimeoffset":
		return sqlserverCursorOffset
	case "tinyint", "smallint", "int", "bigint":
		return sqlserverCursorInt
	case "timestamp", "rowversion":
		return sqlserverCursorRowversion
	}
	return ""
}

// checkSQLServerCursorColumn refuses a cursor column the table lacks or
// that a change read can't compare. A nil t is a table the schema lacks.
func checkSQLServerCursorColumn(t *Table, table, column string) error {
	if t == nil {
		return invalid("cursor column %s names table %s, which is not in this schema", column, table)
	}
	typ := cursorColumnType(*t, column)
	switch {
	case typ == "":
		return invalid("table %s has no column %s to use as its cursor", table, column)
	case sqlserverCursorKind(typ) == "":
		return invalid("cursor column %s of table %s is %s; choose a rowversion, date, time or integer column", column, table, typ)
	}
	return nil
}

// cursorChanges reads every row whose cursor column moved past prev and
// returns where the next read starts; with a nil w it only takes the cursor
// a full read starts from.
//  1. Take the clocks and MIN_ACTIVE_ROWVERSION() before any row is read,
//     so a row written meanwhile is read now and again next time.
//  2. Per table, in one transaction (one snapshot where the database
//     allows it): an integer cursor moves to the column's highest value; a
//     time or rowversion cursor to the bound of step 1.
//  3. A table that is new to the cursor, whose column changed, or that has
//     no primary key to merge by, is read in full.
func (k *sqlserverKind) cursorChanges(ctx context.Context, src Source, tables []Table, prev sqlserverCursors, w ChangeWriter) (json.RawMessage, error) {
	var s DatabaseSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return nil, invalid("database settings are malformed")
	}
	db, conn, err := k.conn(ctx, s, src.Secret)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	defer conn.Close()
	overlap := sql.Named("overlap", int64(ChangeOverlap.Seconds()))
	bounds := map[string]string{}
	var local, utc, rowversion string
	if err := conn.QueryRowContext(ctx, `SELECT
  CONVERT(varchar(33), DATEADD(second, -@overlap, CASE WHEN SYSDATETIME() < SYSUTCDATETIME() THEN SYSDATETIME() ELSE SYSUTCDATETIME() END), 126),
  CONVERT(varchar(33), DATEADD(second, -@overlap, SYSUTCDATETIME()), 126),
  CONVERT(varchar(18), MIN_ACTIVE_ROWVERSION(), 1)`, overlap).Scan(&local, &utc, &rowversion); err != nil {
		return nil, connectFailure(err)
	}
	bounds[sqlserverCursorTime], bounds[sqlserverCursorOffset], bounds[sqlserverCursorRowversion] = local, utc, rowversion
	tx, err := sqlserverBegin(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }() // the read changed nothing
	next := sqlserverCursors{Tables: map[string]sqlserverColumnCursor{}}
	for _, t := range tables {
		column := s.CursorColumns[t.Name]
		if column == "" {
			continue
		}
		typ := cursorColumnType(t, column)
		kind := sqlserverCursorKind(typ)
		if kind == "" {
			return nil, invalid("cursor column %s of table %s is missing or can't be compared; choose a rowversion, date, time or integer column", column, t.Name)
		}
		name := sqlserverName(s.Schema, t.Name)
		cursor := sqlserverColumnCursor{Column: column, After: bounds[kind]}
		old, seen := prev.Tables[t.Name]
		if kind == sqlserverCursorInt {
			var highest sql.NullInt64
			if err := tx.QueryRowContext(ctx, "SELECT MAX(CAST("+sqlserverIdentifier(column)+" AS bigint)) FROM "+name).Scan(&highest); err != nil {
				return nil, fmt.Errorf("read the highest %s of %s: %w", column, t.Name, err)
			}
			cursor.After = old.After
			if highest.Valid {
				cursor.After = strconv.FormatInt(highest.Int64, 10)
			}
		}
		next.Tables[t.Name] = cursor
		_, unreadable := strconv.ParseInt(old.After, 10, 64)
		switch {
		case w == nil || readsInFull(w, t.Name):
		case len(t.PrimaryKey) == 0:
			w.Reset(t.Name, "no primary key")
		case !seen || old.Column != column:
			w.Reset(t.Name, "cursor column changed")
		case kind == sqlserverCursorInt && old.After != "" && unreadable != nil:
			w.Reset(t.Name, "cursor unreadable")
		default:
			query, err := sqlserverSelect(s.Schema, t)
			if err != nil {
				return nil, err
			}
			if err := sqlserverReadPastCursor(ctx, tx, query, column, typ, kind, old.After, func(row []byte) error {
				return w.UpsertJSON(t.Name, row)
			}); err != nil {
				return nil, fmt.Errorf("read changed rows of %s: %w", t.Name, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, connectFailure(err)
	}
	return json.Marshal(next)
}

// sqlserverReadPastCursor writes the rows that query (sqlserverSelect's)
// reads whose column reached after. A time bound is converted to the
// column's own type, so an index on the column can seek; rounding to a
// datetime's 3 ms or a smalldatetime's minute stays inside ChangeOverlap.
func sqlserverReadPastCursor(ctx context.Context, tx *sql.Tx, query, column, typ, kind, after string, write func([]byte) error) error {
	query += " WHERE t." + sqlserverIdentifier(column)
	var args []any
	switch kind {
	case sqlserverCursorTime:
		query += " >= CAST(CONVERT(datetime2(7), @after, 126) AS " + strings.ToLower(typ) + ")"
		args = []any{sql.Named("after", after)}
	case sqlserverCursorOffset:
		query += " >= TODATETIMEOFFSET(CONVERT(datetime2(7), @after, 126), '+00:00')"
		args = []any{sql.Named("after", after)}
	case sqlserverCursorRowversion:
		query += " >= CONVERT(binary(8), @after, 1)"
		args = []any{sql.Named("after", after)}
	default:
		if after == "" {
			query += " IS NOT NULL"
			break
		}
		v, _ := strconv.ParseInt(after, 10, 64) // cursorChanges resets a table whose bound isn't one
		query += " > @after"
		args = []any{sql.Named("after", v)}
	}
	return sqlserverRows(ctx, tx, query, args, write)
}
