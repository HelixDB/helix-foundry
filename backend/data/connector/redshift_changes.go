package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Redshift has no logical replication, so a table is followed by its
// cursor column alone: a timestamp, date or integer its application
// updates on every write. Deletes are seen only by the next full read.

func (k *redshiftKind) Capture(src Source, table string) Capture {
	s, err := decodeRedshiftSettings(src.Settings)
	if err == nil && s.CursorColumns[table] != "" && src.Allows(CaptureCursor) {
		return CaptureCursor
	}
	return CaptureFull
}

func (k *redshiftKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	cursor, err := k.cursorChanges(ctx, src, tables, redshiftCursors{}, nil)
	return Start{Cursor: cursor}, err
}

func (k *redshiftKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var prev redshiftCursors
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("%w: unreadable cursor: %v", ErrCursorExpired, err)
	}
	return k.cursorChanges(ctx, src, tables, prev, w)
}

// redshiftCursors is a Redshift connector's change cursor, by table.
type redshiftCursors struct {
	Tables map[string]redshiftColumnCursor `json:"tables"`
}

type redshiftColumnCursor struct {
	Column string `json:"column"`
	// After is where the next read starts: a UTC time as Redshift writes
	// one (2026-01-02 03:04:05.000006), or an integer; empty while an
	// integer column holds no value.
	After string `json:"after,omitempty"`
}

// How a cursor column is compared, by its type as Discover writes it.
const (
	// redshiftCursorTime is a timestamp (with or without a zone) or a date,
	// read from ChangeOverlap before the read's transaction began, in UTC,
	// the only zone a Redshift cluster's clock keeps.
	redshiftCursorTime = "time"
	// redshiftCursorInt reads past the highest value of the last read.
	redshiftCursorInt = "int"
)

func redshiftCursorKind(typ string) string {
	switch typ {
	case "timestamp without time zone", "timestamp with time zone", "date":
		return redshiftCursorTime
	case "smallint", "integer", "bigint":
		return redshiftCursorInt
	}
	return ""
}

// checkRedshiftCursorColumn refuses a cursor column the table lacks, that a
// change read can't compare, or on a table without a primary key to merge
// its rows by. A nil t is a table the schema lacks.
func checkRedshiftCursorColumn(t *Table, table, column string) error {
	if t == nil {
		return invalid("cursor column %s names table %s, which is not in this schema or the user can't read", column, table)
	}
	typ := cursorColumnType(*t, column)
	switch {
	case typ == "":
		return invalid("table %s has no column %s to use as its cursor", table, column)
	case redshiftCursorKind(typ) == "":
		return invalid("cursor column %s of table %s is %s; choose a timestamp, date or integer column", column, table, typ)
	case len(t.PrimaryKey) == 0:
		return invalid("table %s has no primary key to merge its changed rows by; declare one (ALTER TABLE %s ADD PRIMARY KEY (…)) or remove its cursor column",
			table, redshiftIdentifier(table))
	}
	return nil
}

// cursorChanges reads every row whose cursor column moved past prev and
// returns where the next read starts; with a nil w it only takes the cursor
// a full read starts from. It reads in one read-only transaction:
//  1. The time bound is SYSDATE, the transaction's start in UTC, less
//     ChangeOverlap: a row committed after the transaction began isn't in
//     its snapshot, and its cursor value is past the bound, so the next
//     read has it.
//  2. Per table, an integer cursor moves to the column's highest value,
//     read in the same snapshot before its rows; a time cursor to step 1's
//     bound.
//  3. A table new to the cursor, whose column changed, or without a
//     primary key to merge by, is read in full.
func (k *redshiftKind) cursorChanges(ctx context.Context, src Source, tables []Table, prev redshiftCursors, w ChangeWriter) (json.RawMessage, error) {
	s, err := decodeRedshiftSettings(src.Settings)
	if err != nil {
		return nil, err
	}
	conn, err := k.connect(ctx, src, s, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.Background()) }() // a read-only session
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, redshiftFailure(err, s)
	}
	defer func() { _ = tx.Rollback(context.Background()) }() // the read changed nothing
	var bound string
	clock := k.clock
	if clock == "" {
		clock = "SYSDATE"
	}
	if err := tx.QueryRow(ctx, fmt.Sprintf("SELECT to_char(%s - INTERVAL '%d seconds', 'YYYY-MM-DD HH24:MI:SS.US')",
		clock, int64(ChangeOverlap.Seconds()))).Scan(&bound); err != nil {
		return nil, redshiftFailure(err, s)
	}
	next := redshiftCursors{Tables: map[string]redshiftColumnCursor{}}
	for _, t := range tables {
		column := s.CursorColumns[t.Name]
		if column == "" {
			continue
		}
		typ := cursorColumnType(t, column)
		kind := redshiftCursorKind(typ)
		if kind == "" {
			return nil, invalid("cursor column %s of table %s is missing or can't be compared; choose a timestamp, date or integer column", column, t.Name)
		}
		name := redshiftTableName(s.Schema, t.Name)
		cursor := redshiftColumnCursor{Column: column, After: bound}
		old, seen := prev.Tables[t.Name]
		if kind == redshiftCursorInt {
			var highest *string
			if err := tx.QueryRow(ctx, "SELECT CAST(MAX("+redshiftIdentifier(column)+") AS varchar) FROM "+name).Scan(&highest); err != nil {
				return nil, redshiftFailure(err, s)
			}
			cursor.After = old.After
			if highest != nil {
				cursor.After = *highest
			}
		}
		next.Tables[t.Name] = cursor
		switch {
		case w == nil || readsInFull(w, t.Name):
		case len(t.PrimaryKey) == 0:
			w.Reset(t.Name, "no primary key")
		case !seen || old.Column != column:
			w.Reset(t.Name, "cursor column changed")
		case kind == redshiftCursorInt && old.After != "" && !redshiftIntegerRE.MatchString(old.After):
			w.Reset(t.Name, "cursor unreadable")
		case kind == redshiftCursorTime && !redshiftTimeRE.MatchString(old.After):
			w.Reset(t.Name, "cursor unreadable")
		default:
			query, args := redshiftPastCursor(name, column, typ, kind, old.After)
			if _, err := redshiftRows(ctx, tx, s, query, args, nil, func(row []byte) error { return w.UpsertJSON(t.Name, row) }); err != nil {
				return nil, fmt.Errorf("read changed rows of %s: %w", t.Name, err)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, redshiftFailure(err, s)
	}
	return json.Marshal(next)
}

// redshiftTimeRE is a time bound as cursorChanges writes one.
var redshiftTimeRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\.\d{6}$`)

// redshiftPastCursor is the query for the rows of name whose column
// reached after. A time bound is UTC: a timestamptz compares it as that
// instant, a date as its day, so a row stamped earlier that day is read.
//
//	redshiftPastCursor(`"s"."t"`, "at", "date", redshiftCursorTime, "2026-01-02 03:04:05.000000")
//	// SELECT * FROM "s"."t" WHERE "at" >= CAST(CAST($1 AS timestamp) AS date)
func redshiftPastCursor(name, column, typ, kind, after string) (string, []any) {
	query := "SELECT * FROM " + name + " WHERE " + redshiftIdentifier(column)
	switch {
	case kind == redshiftCursorTime && typ == "timestamp with time zone":
		return query + " >= CAST($1 AS timestamptz)", []any{after + "+00"}
	case kind == redshiftCursorTime && typ == "date":
		return query + " >= CAST(CAST($1 AS timestamp) AS date)", []any{after}
	case kind == redshiftCursorTime:
		return query + " >= CAST($1 AS timestamp)", []any{after}
	case after == "":
		return query + " IS NOT NULL", nil
	}
	return query + " > CAST($1 AS bigint)", []any{strings.TrimSpace(after)}
}
