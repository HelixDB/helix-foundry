package connector

import (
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
	// writes it, or an integer; empty while an integer column holds no value.
	After string `json:"after,omitempty"`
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
)

func sapHanaCursorKind(typ string) string {
	switch typ {
	case "TIMESTAMP", "SECONDDATE", "DATE":
		return sapHanaCursorTime
	case "TINYINT", "SMALLINT", "INTEGER", "BIGINT":
		return sapHanaCursorInt
	}
	return ""
}

// sapHanaTimeFormat is how a time cursor is written and read, to SAP
// HANA's 100 ns.
const sapHanaTimeFormat = "YYYY-MM-DD HH24:MI:SS.FF7"

// sapHanaIntegerRE is an integer as TO_VARCHAR prints one, and
// sapHanaTimeRE a time as sapHanaTimeFormat writes it.
var (
	sapHanaIntegerRE = regexp.MustCompile(`^-?\d+$`)
	sapHanaTimeRE    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\.\d{7}$`)
)

// checkSAPHanaCursorColumn refuses a cursor column the table lacks, that a
// change read can't compare, or on a table without a primary key, whose
// changes can't be merged. A nil t is a table the schemas read lack.
func checkSAPHanaCursorColumn(t *Table, table, column string) error {
	if t == nil {
		return invalid("cursor column %s names table %s, which is not in the schemas read", column, table)
	}
	switch typ := cursorColumnType(*t, column); {
	case typ == "":
		return invalid("table %s has no column %s to use as its cursor", table, column)
	case sapHanaCursorKind(typ) == "":
		return invalid("cursor column %s of table %s is %s; choose a TIMESTAMP, SECONDDATE, DATE or integer column", column, table, typ)
	case len(t.PrimaryKey) == 0:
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
//     read before its rows; a time cursor to the bound of step 1.
//  3. A table new to the cursor, whose column changed, or without a primary
//     key to merge by, is read in full.
//
// A row is missed only when its transaction commits more than
// ChangeOverlap after the time its application wrote in it, or, for an
// integer cursor, after a row with a higher value committed: SAP HANA keeps
// no record of commits that a cursor column could read past instead.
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
			return nil, invalid("cursor column %s of table %s is missing or can't be compared; choose a TIMESTAMP, SECONDDATE, DATE or integer column", column, t.Name)
		}
		name := sapHanaTableName(t.Name)
		cursor := sapHanaColumnCursor{Column: column, After: bound}
		old, seen := prev.Tables[t.Name]
		if kind == sapHanaCursorInt {
			var highest sql.NullString
			if err := conn.QueryRowContext(ctx, "SELECT TO_VARCHAR(MAX("+sapHanaIdentifier(column)+")) FROM "+name).Scan(&highest); err != nil {
				return nil, sapHanaReadFailure(err, "the highest "+column+" of "+t.Name)
			}
			cursor.After = old.After
			if highest.Valid {
				cursor.After = highest.String
			}
		}
		next.Tables[t.Name] = cursor
		switch {
		case w == nil:
		case len(t.PrimaryKey) == 0:
			w.Reset(t.Name, "no primary key")
		case !seen || old.Column != column:
			w.Reset(t.Name, "cursor column changed")
		case kind == sapHanaCursorInt && old.After != "" && !sapHanaIntegerRE.MatchString(old.After),
			kind == sapHanaCursorTime && !sapHanaTimeRE.MatchString(old.After):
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

// sapHanaPastCursor is the read of t's rows whose column reached after. A
// time bound is cast to the column's own type, which only moves it earlier
// (a DATE to its day), so a read never starts late.
//
//	sapHanaPastCursor(t, "UPDATED_AT", "TIMESTAMP", "2026-01-02 03:04:05.0000000")
//	// SELECT … WHERE "UPDATED_AT" >= CAST(TO_TIMESTAMP(?, 'YYYY-MM-DD HH24:MI:SS.FF7') AS TIMESTAMP)
func sapHanaPastCursor(t Table, column, typ, after string) (string, []any) {
	query := "SELECT " + sapHanaSelectList(t) + " FROM " + sapHanaTableName(t.Name) + " WHERE " + sapHanaIdentifier(column)
	switch {
	case sapHanaCursorKind(typ) == sapHanaCursorTime:
		return query + " >= CAST(TO_TIMESTAMP(?, '" + sapHanaTimeFormat + "') AS " + typ + ")", []any{after}
	case after == "":
		return query + " IS NOT NULL", nil
	}
	v, _ := strconv.ParseInt(after, 10, 64) // cursorChanges resets a table whose bound isn't one
	return query + " > ?", []any{v}
}
