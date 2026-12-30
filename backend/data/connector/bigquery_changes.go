package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func (k *bigqueryKind) Capture(src Source, table string) Capture {
	var s BigQuerySettings
	if err := json.Unmarshal(src.Settings, &s); err == nil && s.CursorColumns[table] != "" && src.Allows(CaptureCursor) {
		return CaptureCursor
	}
	return CaptureFull
}

func (k *bigqueryKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	cursor, err := k.cursorChanges(ctx, src, tables, bigqueryCursors{}, nil)
	return Start{Cursor: cursor}, err
}

func (k *bigqueryKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var prev bigqueryCursors
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("%w: unreadable cursor: %v", ErrCursorExpired, err)
	}
	return k.cursorChanges(ctx, src, tables, prev, w)
}

// bigqueryCursors is a BigQuery connector's change cursor, by DATASET.TABLE.
type bigqueryCursors struct {
	Tables map[string]bigqueryColumnCursor `json:"tables"`
}

type bigqueryColumnCursor struct {
	Column string `json:"column"`
	// After is where the next read starts: a TIMESTAMP in RFC 3339 UTC, a
	// DATETIME as YYYY-MM-DDTHH:MM:SS.ffffff, a DATE, or an INT64; empty
	// while an INT64 column holds no value.
	After string `json:"after,omitempty"`
}

// How a cursor column is compared, by its type as Discover writes it.
const (
	// bigqueryCursorInstant is a TIMESTAMP, compared as an instant from
	// ChangeOverlap before the read.
	bigqueryCursorInstant = "instant"
	// bigqueryCursorWallclock is a DATETIME, which holds whichever clock the
	// application wrote and BigQuery has no zone for: read from ChangeOverlap
	// before the time in the zone furthest behind UTC (UTC−12), so a row
	// written in any zone is read.
	bigqueryCursorWallclock = "wallclock"
	// bigqueryCursorDate is a DATE, compared as a DATETIME's day.
	bigqueryCursorDate = "date"
	// bigqueryCursorInt is an INT64, read past its highest value of the last read.
	bigqueryCursorInt = "int"
)

// bigqueryWallclockLag is how far the clock furthest behind UTC is: a
// DATETIME cursor's bound lags UTC by it, so each change read reads again
// up to half a day of rows, which merge by key.
const bigqueryWallclockLag = 12 * time.Hour

func bigqueryCursorKind(typ string) string {
	switch strings.ToUpper(typ) {
	case "TIMESTAMP":
		return bigqueryCursorInstant
	case "DATETIME":
		return bigqueryCursorWallclock
	case "DATE":
		return bigqueryCursorDate
	case "INT64", "INTEGER":
		return bigqueryCursorInt
	}
	return ""
}

// bigqueryColumnType is the type of t's column, whose name BigQuery
// compares without case; "" when t has none.
func bigqueryColumnType(t Table, column string) string {
	for _, c := range t.Columns {
		if strings.EqualFold(c.Name, column) {
			return c.Type
		}
	}
	return ""
}

var (
	bigqueryIntegerRE   = regexp.MustCompile(`^-?\d{1,19}$`)
	bigqueryWallclockRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,6})?$`)
	bigqueryDateRE      = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

// bigqueryParamOf is a cursor's After as the query parameter its column
// is compared with, in the forms BigQuery's own clients send, of the type
// the column is; ok is false for a value no cursor of kind holds. The
// parameter goes as a STRING the query casts to that type (bigqueryAfter),
// which BigQuery folds to a constant, so it still prunes partitions.
func bigqueryParamOf(kind, after string) (bigqueryParam, bool) {
	switch kind {
	case bigqueryCursorInstant:
		at, err := time.Parse(time.RFC3339Nano, after)
		return bigqueryParam{Name: "after", Type: "TIMESTAMP", Value: at.UTC().Format("2006-01-02 15:04:05.999999-07:00")}, err == nil
	case bigqueryCursorWallclock:
		return bigqueryParam{Name: "after", Type: "DATETIME", Value: strings.Replace(after, "T", " ", 1)}, bigqueryWallclockRE.MatchString(after)
	case bigqueryCursorDate:
		return bigqueryParam{Name: "after", Type: "DATE", Value: after}, bigqueryDateRE.MatchString(after)
	case bigqueryCursorInt:
		return bigqueryParam{Name: "after", Type: "INT64", Value: after}, bigqueryIntegerRE.MatchString(after)
	}
	return bigqueryParam{}, false
}

// cursorChanges reads every row whose cursor column moved past prev and
// returns where the next read starts; with a nil w it only takes the cursor
// a full read starts from.
//  1. Take the time bounds from BigQuery's clock before any row is read, so
//     a row written meanwhile is read now and again next time.
//  2. Per table, an INT64 cursor moves to the column's highest value, read
//     before its rows; a time cursor to the bound of step 1 (a DATE to the
//     DATETIME bound's day).
//  3. A table new to the cursor, whose column changed, or without a primary
//     key to merge by, is read in full.
//
// The WHERE compares the column with a parameter, so a table partitioned by
// it is pruned to the partitions from the bound on.
func (k *bigqueryKind) cursorChanges(ctx context.Context, src Source, tables []Table, prev bigqueryCursors, w ChangeWriter) (json.RawMessage, error) {
	c, err := k.client(src)
	if err != nil {
		return nil, err
	}
	bounds := map[string]string{}
	overlap := strconv.FormatInt(int64(ChangeOverlap.Seconds()), 10)
	lag := strconv.FormatInt(int64((ChangeOverlap + bigqueryWallclockLag).Seconds()), 10)
	if err := c.query(ctx, "SELECT TIMESTAMP_SUB(CURRENT_TIMESTAMP(), INTERVAL "+overlap+" SECOND) AS instant, "+
		"DATETIME_SUB(CURRENT_DATETIME('UTC'), INTERVAL "+lag+" SECOND) AS wallclock", nil,
		func(fields []bigqueryField, row []json.RawMessage) error {
			for i, f := range fields {
				v, err := bigqueryValue(f, row[i])
				text, ok := v.(string)
				if err != nil || !ok {
					return fmt.Errorf("bigquery's clock: %s", row[i])
				}
				bounds[f.Name] = text
			}
			return nil
		}); err != nil {
		return nil, err
	}
	if _, ok := bigqueryParamOf(bigqueryCursorInstant, bounds[bigqueryCursorInstant]); !ok {
		return nil, fmt.Errorf("bigquery's clock: %q", bounds[bigqueryCursorInstant])
	}
	if _, ok := bigqueryParamOf(bigqueryCursorWallclock, bounds[bigqueryCursorWallclock]); !ok {
		return nil, fmt.Errorf("bigquery's clock: %q", bounds[bigqueryCursorWallclock])
	}
	bounds[bigqueryCursorDate] = bounds[bigqueryCursorWallclock][:len("2006-01-02")]
	next := bigqueryCursors{Tables: map[string]bigqueryColumnCursor{}}
	for _, t := range tables {
		column := c.settings.CursorColumns[t.Name]
		if column == "" {
			continue
		}
		kind := bigqueryCursorKind(bigqueryColumnType(t, column))
		if kind == "" {
			return nil, invalid("cursor column %s of table %s is missing or can't be compared; choose a TIMESTAMP, DATETIME, DATE or INT64 column", column, t.Name)
		}
		name := bigqueryTableName(c.settings.Project, t.Name)
		cursor := bigqueryColumnCursor{Column: column, After: bounds[kind]}
		old, seen := prev.Tables[t.Name]
		if kind == bigqueryCursorInt {
			cursor.After = old.After
			if err := c.texts(ctx, "SELECT CAST(MAX("+bigqueryIdentifier(column)+") AS STRING) FROM "+name, nil, func(row []string) error {
				if row[0] != "" {
					cursor.After = row[0]
				}
				return nil
			}); err != nil {
				return nil, err
			}
		}
		next.Tables[t.Name] = cursor
		param, readable := bigqueryParamOf(kind, old.After)
		switch {
		case w == nil || readsInFull(w, t.Name):
		case len(t.PrimaryKey) == 0:
			w.Reset(t.Name, "no primary key")
		case !seen || old.Column != column:
			w.Reset(t.Name, "cursor column changed")
		case kind == bigqueryCursorInt && old.After == "":
			// The column held no value at the last read: every row is new.
			if err := c.rows(ctx, bigquerySelect(c.settings.Project, t)+" WHERE "+bigqueryIdentifier(column)+" IS NOT NULL", nil,
				func(row []byte) error { return w.UpsertJSON(t.Name, row) }); err != nil {
				return nil, fmt.Errorf("read changed rows of %s: %w", t.Name, err)
			}
		case !readable:
			w.Reset(t.Name, "cursor unreadable")
		default:
			op := " >= "
			if kind == bigqueryCursorInt {
				op = " > "
			}
			after := "CAST(@after AS " + param.Type + ")"
			param.Type = "STRING"
			if err := c.rows(ctx, bigquerySelect(c.settings.Project, t)+" WHERE "+bigqueryIdentifier(column)+op+after, []bigqueryParam{param},
				func(row []byte) error { return w.UpsertJSON(t.Name, row) }); err != nil {
				return nil, fmt.Errorf("read changed rows of %s: %w", t.Name, err)
			}
		}
	}
	return json.Marshal(next)
}
