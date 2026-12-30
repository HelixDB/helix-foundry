package connector

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
)

func (k *sapHanaKind) Capture(src Source, table string) Capture {
	var s SAPHanaSettings
	if err := json.Unmarshal(src.Settings, &s); err == nil && s.CursorColumns[table] != "" && src.Allows(CaptureCursor) {
		return CaptureCursor
	}
	return CaptureFull
}

func (k *sapHanaKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	cursor, err := k.cursorChanges(ctx, src, tables, sapHanaCursors{}, nil)
	return Start{Cursor: cursor}, err
}

func (k *sapHanaKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var prev sapHanaCursors
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("%w: unreadable cursor: %v", ErrCursorExpired, err)
	}
	return k.cursorChanges(ctx, src, tables, prev, w)
}

// sapHanaCursors is an SAP HANA connector's change cursor, by SCHEMA.TABLE.
type sapHanaCursors struct {
	Tables map[string]sapHanaColumnCursor `json:"tables"`
}

type sapHanaColumnCursor struct {
	Column string `json:"column"`
	// After is where the next read starts: a time as sapHanaTimeFormat
	// writes it, or a number as TO_VARCHAR prints it; empty while a number
	// column holds no value, or (a DECIMAL's) after a full read, so the next
	// read reads every row.
	After string `json:"after,omitempty"`
	// Highest is a DECIMAL column's highest value in the last read, which
	// the read after next starts from (sapHanaDecimalCursor).
	Highest string `json:"highest,omitempty"`
}

// How a cursor column is compared, by its type as Discover writes it.
const (
	// sapHanaCursorTime is a TIMESTAMP, SECONDDATE or DATE, which has no
	// zone and holds whichever clock the application wrote: read from
	// ChangeOverlap before the earlier of the server's local time and UTC.
	sapHanaCursorTime = "time"
	// sapHanaCursorInt is an integer column, read past its highest value
	// of the last read.
	sapHanaCursorInt = "int"
	// sapHanaCursorDecimal is a fixed-point DECIMAL(p,s), such as an ABAP
	// TIMESTAMP (DEC 15) or TIMESTAMPL (DEC 21,7) change stamp, read from
	// its highest value one read behind, compared exactly as a DECIMAL
	// (sapHanaDecimalCursor).
	sapHanaCursorDecimal = "decimal"
	// sapHanaCursorDats is an NVARCHAR(8) or VARCHAR(8) holding an ABAP DATS
	// date as YYYYMMDD, read from the day of sapHanaCursorTime's bound.
	sapHanaCursorDats = "dats"
)

// sapHanaFixedDecimalRE is a DECIMAL's type as Discover writes it with its
// precision and scale; a floating-point DECIMAL has none.
var sapHanaFixedDecimalRE = regexp.MustCompile(`^DECIMAL\(\d+,\d+\)$`)

func sapHanaCursorKind(typ string) string {
	switch {
	case typ == "TIMESTAMP", typ == "SECONDDATE", typ == "DATE":
		return sapHanaCursorTime
	case typ == "TINYINT", typ == "SMALLINT", typ == "INTEGER", typ == "BIGINT":
		return sapHanaCursorInt
	case sapHanaFixedDecimalRE.MatchString(typ):
		return sapHanaCursorDecimal
	case typ == "NVARCHAR(8)", typ == "VARCHAR(8)":
		return sapHanaCursorDats
	}
	return ""
}

// sapHanaCursorChoices names the columns sapHanaCursorKind takes, for a
// refusal.
const sapHanaCursorChoices = "choose a TIMESTAMP, SECONDDATE, DATE, integer or DECIMAL column, or an NVARCHAR(8) date (YYYYMMDD)"

// sapHanaTimeFormat is how a time cursor is written and read, to SAP
// HANA's 100 ns.
const sapHanaTimeFormat = "YYYY-MM-DD HH24:MI:SS.FF7"

// sapHanaIntegerRE is an integer as TO_VARCHAR prints one,
// sapHanaDecimalRE a fixed-point DECIMAL, and sapHanaTimeRE a time as
// sapHanaTimeFormat writes it.
var (
	sapHanaIntegerRE = regexp.MustCompile(`^-?\d+$`)
	sapHanaDecimalRE = regexp.MustCompile(`^-?(\d+\.?\d*|\.\d+)$`)
	sapHanaTimeRE    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\.\d{7}$`)
)

// checkSAPHanaCursorColumn refuses a cursor column the table lacks or that
// a change read can't compare, and (when keyed, for a test) one on a table
// without a primary key, whose changes can't be merged: a sync reads such a
// table in full instead. A nil t is a table the schemas read lack.
func checkSAPHanaCursorColumn(t *Table, table, column string, keyed bool) error {
	if t == nil {
		return invalid("cursor column %s names table %s, which is not in the schemas read", column, table)
	}
	switch typ := cursorColumnType(*t, column); {
	case typ == "":
		return invalid("table %s has no column %s to use as its cursor", table, column)
	case sapHanaCursorKind(typ) == "":
		return invalid("cursor column %s of table %s is %s; "+sapHanaCursorChoices, column, table, typ)
	case keyed && len(t.PrimaryKey) == 0:
		return invalid("table %s has no primary key, so its changes can't be followed: add one (ALTER TABLE … ADD PRIMARY KEY) or remove its cursor column", table)
	}
	return nil
}

// cursorChanges reads every row whose cursor column moved past prev and
// returns where the next read starts; with a nil w it only takes the cursor
// a full read starts from.
//  1. Take the time bound before any row is read, so a row written
//     meanwhile is read now and again next time.
//  2. Per table, an integer cursor moves to the column's highest value,
//     read before its rows; a DECIMAL cursor to it one read behind
//     (sapHanaDecimalCursor); a time cursor to the bound of step 1.
//  3. A table new to the cursor, whose column changed, or without a primary
//     key to merge by, is read in full.
//
// A row is missed only when its transaction commits more than
// ChangeOverlap after the time its application wrote in it, or, for an
// integer cursor, after a row with a higher value committed (for a DECIMAL
// one, more than a read after a higher value was read): SAP HANA keeps no
// record of commits that a cursor column could read past instead.
func (k *sapHanaKind) cursorChanges(ctx context.Context, src Source, tables []Table, prev sapHanaCursors, w ChangeWriter) (json.RawMessage, error) {
	s, err := k.settings(src)
	if err != nil {
		return nil, err
	}
	db, conn, err := k.conn(ctx, s, src.Secret)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	defer conn.Close()
	var bound string
	if err := conn.QueryRowContext(ctx, `SELECT TO_VARCHAR(ADD_SECONDS(LEAST(CURRENT_TIMESTAMP, CURRENT_UTCTIMESTAMP), ?), '`+sapHanaTimeFormat+`') FROM DUMMY`,
		-int64(ChangeOverlap.Seconds())).Scan(&bound); err != nil {
		return nil, sapHanaReadFailure(err, "the server's clock")
	}
	next := sapHanaCursors{Tables: map[string]sapHanaColumnCursor{}}
	for _, t := range tables {
		column := s.CursorColumns[t.Name]
		if column == "" {
			continue
		}
		typ := cursorColumnType(t, column)
		kind := sapHanaCursorKind(typ)
		if kind == "" {
			return nil, invalid("cursor column %s of table %s is missing or can't be compared; "+sapHanaCursorChoices, column, t.Name)
		}
		name := sapHanaTableName(t.Name)
		cursor := sapHanaColumnCursor{Column: column, After: bound}
		old, seen := prev.Tables[t.Name]
		if kind == sapHanaCursorInt || kind == sapHanaCursorDecimal {
			var highest sql.NullString
			if err := conn.QueryRowContext(ctx, "SELECT TO_VARCHAR(MAX("+sapHanaIdentifier(column)+")) FROM "+name).Scan(&highest); err != nil {
				return nil, sapHanaReadFailure(err, "the highest "+column+" of "+t.Name)
			}
			switch {
			case kind == sapHanaCursorDecimal:
				cursor = sapHanaDecimalCursor(old, seen && old.Column == column, column, highest.String)
			case highest.Valid:
				cursor.After = highest.String
			default:
				cursor.After = old.After
			}
		}
		next.Tables[t.Name] = cursor
		switch {
		case w == nil || readsInFull(w, t.Name):
		case len(t.PrimaryKey) == 0:
			w.Reset(t.Name, "no primary key")
		case !seen || old.Column != column:
			w.Reset(t.Name, "cursor column changed")
		case kind == sapHanaCursorInt && old.After != "" && !sapHanaIntegerRE.MatchString(old.After),
			kind == sapHanaCursorDecimal && old.After != "" && !sapHanaDecimalRE.MatchString(old.After),
			(kind == sapHanaCursorTime || kind == sapHanaCursorDats) && !sapHanaTimeRE.MatchString(old.After):
			w.Reset(t.Name, "cursor unreadable")
		default:
			query, args := sapHanaPastCursor(t, column, typ, old.After)
			if err := sapHanaRows(ctx, conn, t.Name, query, args, func(row []byte) error { return w.UpsertJSON(t.Name, row) }); err != nil {
				return nil, fmt.Errorf("read changed rows of %s: %w", t.Name, err)
			}
		}
	}
	return json.Marshal(next)
}

// Behind starts a full read's DECIMAL cursors from prev's bounds
// (columnCursor.behind); a time or integer cursor starts where it is.
func (k *sapHanaKind) Behind(next, prev json.RawMessage) json.RawMessage {
	var n, p sapHanaCursors
	if json.Unmarshal(next, &n) != nil || n.Tables == nil || json.Unmarshal(prev, &p) != nil {
		return next
	}
	changed := false
	for name, c := range n.Tables {
		old, seen := p.Tables[name]
		if b := sapHanaColumnCursor(columnCursor(c).behind(columnCursor(old), seen)); b != c {
			n.Tables[name], changed = b, true
		}
	}
	if !changed {
		return next
	}
	b, err := json.Marshal(n)
	if err != nil {
		return next
	}
	return b
}

// sapHanaDecimalCursor is where a DECIMAL cursor's next read starts. An
// ABAP change stamp is a time to the second (DEC 15) or 100 ns (DEC 21,7):
// many rows share one, and an update task commits seconds after it stamps
// a row. So a read starts at, not past, the highest value of the read
// before the last: a row sharing the last read's highest stamp, or stamped
// between the two, that commits after the last read is read by the next.
// Rows read twice merge as no change. A full read is behind nothing: the
// read after a table's full read reads every row once, so a row stamped
// below its highest that commits after it is read then; a full read with a
// cursor before it takes that cursor's bound instead (Behind), so only a
// table new to the cursor is scanned twice. One followed keeps its bound
// while it holds none.
func sapHanaDecimalCursor(old sapHanaColumnCursor, followed bool, column, highest string) sapHanaColumnCursor {
	if !followed {
		return sapHanaColumnCursor{Column: column, Highest: highest}
	}
	after := cmp.Or(old.Highest, old.After)
	return sapHanaColumnCursor{Column: column, After: after, Highest: cmp.Or(highest, after)}
}

// sapHanaPastCursor is the read of t's rows whose column reached after. A
// time bound is cast to the column's own type, which only moves it earlier
// (a DATE to its day, a DATS to YYYYMMDD of its day), so a read never starts
// late; a DECIMAL bound is cast to the column's DECIMAL(p,s), compared
// exactly.
//
//	sapHanaPastCursor(t, "UPDATED_AT", "TIMESTAMP", "2026-01-02 03:04:05.0000000")
//	// SELECT … WHERE "UPDATED_AT" >= CAST(TO_TIMESTAMP(?, 'YYYY-MM-DD HH24:MI:SS.FF7') AS TIMESTAMP)
func sapHanaPastCursor(t Table, column, typ, after string) (string, []any) {
	query := "SELECT " + sapHanaSelectList(t) + " FROM " + sapHanaTableName(t.Name) + " WHERE " + sapHanaIdentifier(column)
	switch kind := sapHanaCursorKind(typ); {
	case kind == sapHanaCursorTime:
		return query + " >= CAST(TO_TIMESTAMP(?, '" + sapHanaTimeFormat + "') AS " + typ + ")", []any{after}
	case kind == sapHanaCursorDats:
		return query + " >= TO_NVARCHAR(TO_TIMESTAMP(?, '" + sapHanaTimeFormat + "'), 'YYYYMMDD')", []any{after}
	case after == "":
		return query + " IS NOT NULL", nil
	case kind == sapHanaCursorDecimal:
		return query + " >= CAST(? AS " + typ + ")", []any{after}
	}
	v, _ := strconv.ParseInt(after, 10, 64) // cursorChanges resets a table whose bound isn't one
	return query + " > ?", []any{v}
}
