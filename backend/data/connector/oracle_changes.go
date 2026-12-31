package connector

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
)

func (k *oracleKind) Capture(src Source, table string) Capture {
	s, err := oracleSettings(src)
	if err == nil && s.CursorColumns[table] != "" && src.Allows(CaptureCursor) {
		return CaptureCursor
	}
	return CaptureFull
}

func (k *oracleKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	cursor, err := k.cursorChanges(ctx, src, tables, oracleCursors{}, nil)
	return Start{Cursor: cursor}, err
}

func (k *oracleKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var prev oracleCursors
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("%w: unreadable cursor: %v", ErrCursorExpired, err)
	}
	return k.cursorChanges(ctx, src, tables, prev, w)
}

// oracleCursors is an Oracle connector's change cursor, by SCHEMA.TABLE.
type oracleCursors struct {
	Tables map[string]oracleColumnCursor `json:"tables"`
}

type oracleColumnCursor struct {
	Column string `json:"column"`
	// After is where the next read starts: a time as oracleWallclockFormat
	// writes it (UTC for an instant), or a number as TO_CHAR's TM9 writes
	// it; empty while a number column holds no value.
	After string `json:"after,omitempty"`
}

// How a cursor column is compared, by its type as Discover writes it.
type oracleCursorKind int

const (
	oracleCursorNone oracleCursorKind = iota
	// oracleCursorInstant is a TIMESTAMP WITH (LOCAL) TIME ZONE, compared as
	// an instant from ChangeOverlap before the read.
	oracleCursorInstant
	// oracleCursorWallclock is a DATE or TIMESTAMP, which holds whichever
	// clock the application wrote: read from ChangeOverlap before the
	// earlier of the database server's clock and UTC.
	oracleCursorWallclock
	// oracleCursorNumber is a NUMBER (or FLOAT), read past its highest value
	// of the last read, compared exactly as Oracle compares numbers.
	oracleCursorNumber
)

func oracleCursorKindOf(typ string) oracleCursorKind {
	switch t, _ := oracleTypeOf(typ); t {
	case oracleTimestampTZ, oracleTimestampLTZ:
		return oracleCursorInstant
	case oracleDate, oracleTimestamp:
		return oracleCursorWallclock
	case oracleNumber, oracleDecimal:
		return oracleCursorNumber
	}
	return oracleCursorNone
}

// oracleNumberValueRE is a number as TO_CHAR(…, 'TM9') writes one.
var oracleNumberValueRE = regexp.MustCompile(`^-?(\d+\.?\d*|\.\d+)(E[+-]?\d+)?$`)

// checkOracleCursorColumn refuses a cursor column the table lacks or that a
// change read can't compare, and (when keyed, for a test) one on a table
// without a primary key, whose changes can't be merged: a sync reads such a
// table in full instead. A nil t is a table not read.
func checkOracleCursorColumn(t *Table, table, column string, keyed bool) error {
	if t == nil {
		return invalid("cursor column %s names table %s, which is not in the schemas read", column, table)
	}
	switch typ := cursorColumnType(*t, column); {
	case typ == "":
		return invalid("table %s has no column %s to use as its cursor", table, column)
	case oracleCursorKindOf(typ) == oracleCursorNone:
		return invalid("cursor column %s of table %s is %s; choose a DATE, TIMESTAMP or NUMBER column", column, table, typ)
	case keyed && len(t.PrimaryKey) == 0:
		return invalid("table %s has no primary key, so its changes can't be followed: add one (ALTER TABLE … ADD PRIMARY KEY) or remove its cursor column", table)
	}
	return nil
}

// cursorChanges reads every row whose cursor column moved past prev and
// returns where the next read starts; with a nil w it only takes the cursor
// a full read starts from.
//  1. Take the time bounds before any row is read, so a row written
//     meanwhile is read now and again next time.
//  2. In one read-only transaction (one moment of the database for every
//     table): a number cursor moves to the column's highest value, read
//     before its rows; a time cursor to the bound of step 1.
//  3. A table new to the cursor, whose column changed, or without a primary
//     key to merge by, is read in full.
func (k *oracleKind) cursorChanges(ctx context.Context, src Source, tables []Table, prev oracleCursors, w ChangeWriter) (json.RawMessage, error) {
	s, err := oracleSettings(src)
	if err != nil {
		return nil, err
	}
	db, conn, err := k.conn(ctx, s, src.Secret, oraclePrefetch)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	defer conn.Close()
	overlap := int64(ChangeOverlap.Seconds())
	bounds := map[oracleCursorKind]string{}
	var instant, wallclock string
	// SYSTIMESTAMP is the server's clock in its own zone: cast to TIMESTAMP,
	// its local time, which SYSDATE and an application's DATEs are in.
	if err := conn.QueryRowContext(ctx, `SELECT
  TO_CHAR(SYS_EXTRACT_UTC(SYSTIMESTAMP) - NUMTODSINTERVAL(:1, 'SECOND'), '`+oracleWallclockFormat+`'),
  TO_CHAR(LEAST(CAST(SYSTIMESTAMP AS TIMESTAMP), SYS_EXTRACT_UTC(SYSTIMESTAMP)) - NUMTODSINTERVAL(:2, 'SECOND'), '`+oracleWallclockFormat+`')
FROM dual`, overlap, overlap).Scan(&instant, &wallclock); err != nil {
		return nil, oracleConnectFailure(err, s)
	}
	bounds[oracleCursorInstant], bounds[oracleCursorWallclock] = instant, wallclock
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, oracleConnectFailure(err, s)
	}
	defer func() { _ = tx.Rollback() }() // the read changed nothing
	// Every statement after it reads the database as it was when it ran.
	if _, err := tx.ExecContext(ctx, "SET TRANSACTION READ ONLY"); err != nil {
		return nil, oracleConnectFailure(err, s)
	}
	next := oracleCursors{Tables: map[string]oracleColumnCursor{}}
	for _, t := range tables {
		column := s.CursorColumns[t.Name]
		if column == "" {
			continue
		}
		typ := cursorColumnType(t, column)
		kind := oracleCursorKindOf(typ)
		if kind == oracleCursorNone {
			return nil, invalid("cursor column %s of table %s is missing or can't be compared; choose a DATE, TIMESTAMP or NUMBER column", column, t.Name)
		}
		name := oracleTableName(t.Name)
		col := "t." + oracleIdentifier(column)
		cursor := oracleColumnCursor{Column: column, After: bounds[kind]}
		old, seen := prev.Tables[t.Name]
		if kind == oracleCursorNumber {
			var highest sql.NullString
			if err := tx.QueryRowContext(ctx, "SELECT TO_CHAR(MAX("+col+"), 'TM9') FROM "+name+" t").Scan(&highest); err != nil {
				return nil, oracleReadFailure(err, t.Name)
			}
			cursor.After = old.After
			if highest.Valid {
				cursor.After = highest.String
			}
		}
		next.Tables[t.Name] = cursor
		switch {
		case w == nil || readsInFull(w, t.Name):
		case len(t.PrimaryKey) == 0:
			w.Reset(t.Name, "no primary key")
		case !seen || old.Column != column:
			w.Reset(t.Name, "cursor column changed")
		case kind == oracleCursorNumber && old.After != "" && !oracleNumberValueRE.MatchString(old.After):
			w.Reset(t.Name, "cursor unreadable")
		default:
			query, err := oracleSelect(t)
			if err != nil {
				return nil, err
			}
			query += " WHERE " + oraclePastCursor(col, typ, kind, old.After)
			var args []any
			if old.After != "" {
				args = []any{old.After}
			}
			if err := oracleRows(ctx, tx, t, query, args, func(row []byte) error { return w.UpsertJSON(t.Name, row) }); err != nil {
				return nil, fmt.Errorf("read changed rows of %s: %w", t.Name, err)
			}
		}
	}
	return json.Marshal(next)
}

// oraclePastCursor is the condition on col for rows at or past after, its
// one bind (:1) after itself (none when after is empty, a number column that
// held no value). The bound is converted to the column's own type, so an
// index on the column can serve it: a DATE's bound loses its fraction of a
// second, inside ChangeOverlap.
func oraclePastCursor(col, typ string, kind oracleCursorKind, after string) string {
	switch {
	case kind == oracleCursorInstant && oracleCursorTSLTZ(typ):
		return col + " >= CAST(FROM_TZ(TO_TIMESTAMP(:1, '" + oracleWallclockFormat + "'), '+00:00') AS TIMESTAMP WITH LOCAL TIME ZONE)"
	case kind == oracleCursorInstant:
		return col + " >= FROM_TZ(TO_TIMESTAMP(:1, '" + oracleWallclockFormat + "'), '+00:00')"
	case kind == oracleCursorWallclock && typ == "DATE":
		return col + " >= CAST(TO_TIMESTAMP(:1, '" + oracleWallclockFormat + "') AS DATE)"
	case kind == oracleCursorWallclock:
		return col + " >= TO_TIMESTAMP(:1, '" + oracleWallclockFormat + "')"
	case after == "":
		return col + " IS NOT NULL"
	}
	return col + " > TO_NUMBER(:1)"
}

func oracleCursorTSLTZ(typ string) bool {
	t, _ := oracleTypeOf(typ)
	return t == oracleTimestampLTZ
}
