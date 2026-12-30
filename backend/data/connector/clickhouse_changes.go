package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
)

func (k *clickhouseKind) Capture(src Source, table string) Capture {
	var s ClickHouseSettings
	if err := json.Unmarshal(src.Settings, &s); err == nil && s.CursorColumns[table] != "" && src.Allows(CaptureCursor) {
		return CaptureCursor
	}
	return CaptureFull
}

func (k *clickhouseKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	cursor, err := k.cursorChanges(ctx, src, tables, clickhouseCursors{}, nil)
	return Start{Cursor: cursor}, err
}

func (k *clickhouseKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var prev clickhouseCursors
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("%w: unreadable cursor: %v", ErrCursorExpired, err)
	}
	return k.cursorChanges(ctx, src, tables, prev, w)
}

// clickhouseCursors is a ClickHouse connector's change cursor, by DATABASE.TABLE.
type clickhouseCursors struct {
	Tables map[string]clickhouseColumnCursor `json:"tables"`
}

type clickhouseColumnCursor struct {
	Column string `json:"column"`
	// Kind is how the column was compared; a column whose kind changed is
	// read in full again.
	Kind string `json:"kind"`
	// After is where the next read starts: microseconds since the epoch for
	// a time, or an integer as ClickHouse prints it; empty while an integer
	// column holds no value.
	After string `json:"after,omitempty"`
}

// How a cursor column is compared, by its type without Nullable and
// LowCardinality.
const (
	// clickhouseCursorTime is a DateTime or DateTime64, which hold
	// instants: read from ChangeOverlap before the server's clock at the
	// last read.
	clickhouseCursorTime = "time"
	// clickhouseCursorDate is a Date or Date32, which holds the day the
	// application wrote in its own time zone: read from the day before the
	// last read's UTC day.
	clickhouseCursorDate = "date"
	// clickhouseCursorInt is an integer, read past its highest value of the
	// last read.
	clickhouseCursorInt = "int"
)

var (
	clickhouseIntegerTypeRE = regexp.MustCompile(`^U?Int(8|16|32|64|128|256)$`)
	clickhouseTimeTypeRE    = regexp.MustCompile(`^DateTime(64)?\(`)
)

func clickhouseCursorKind(typ string) string {
	base, _ := clickhouseBaseType(typ)
	switch {
	case base == "DateTime" || clickhouseTimeTypeRE.MatchString(base):
		return clickhouseCursorTime
	case base == "Date" || base == "Date32":
		return clickhouseCursorDate
	case clickhouseIntegerTypeRE.MatchString(base):
		return clickhouseCursorInt
	}
	return ""
}

// clickhouseIntegerValueRE is an integer as toString prints one; a time
// cursor's microseconds are one too.
var clickhouseIntegerValueRE = regexp.MustCompile(`^-?\d+$`)

// cursorChanges reads every row whose cursor column moved past prev and
// returns where the next read starts; with a nil w it only takes the
// cursor a full read starts from. ClickHouse has no snapshot across
// queries, so:
//  1. Take the server's clock, less ChangeOverlap, before any row is
//     read: a row written meanwhile is read now and again next time.
//  2. Per table, an integer cursor moves to the column's highest value,
//     read before its rows (rows past it are read now and again next
//     time); a time or date cursor to the bound of step 1.
//  3. A table new to the cursor, whose column or its type changed, or
//     without a key to merge by, is read in full.
//
// A table whose engine merges rows by key is read with FINAL, as its full
// read is, so a row a merge replaced comes as its newest version.
func (k *clickhouseKind) cursorChanges(ctx context.Context, src Source, tables []Table, prev clickhouseCursors, w ChangeWriter) (json.RawMessage, error) {
	c, err := k.client(src)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	var names []string
	for _, t := range tables {
		if c.settings.CursorColumns[t.Name] != "" {
			names = append(names, t.Name)
		}
	}
	next := clickhouseCursors{Tables: map[string]clickhouseColumnCursor{}}
	if len(names) == 0 {
		return json.Marshal(next)
	}
	var bound string
	if err := c.query(ctx, "SELECT toString(toUnixTimestamp64Micro(now64(6)) - {overlap:Int64}) AS bound FORMAT JSONEachRow",
		map[string]string{"overlap": strconv.FormatInt(ChangeOverlap.Microseconds(), 10)}, func(row []byte) error {
			v, err := clickhouseRow[struct {
				Bound string `json:"bound"`
			}](row)
			bound = v.Bound
			return err
		}); err != nil {
		return nil, err
	}
	if !clickhouseIntegerValueRE.MatchString(bound) {
		return nil, fmt.Errorf("the ClickHouse clock read as %q", bound)
	}
	found, err := c.tablesNamed(ctx, names)
	if err != nil {
		return nil, err
	}
	for _, t := range tables {
		column := c.settings.CursorColumns[t.Name]
		if column == "" {
			continue
		}
		typ := cursorColumnType(t, column)
		kind := clickhouseCursorKind(typ)
		meta, ok := found[t.Name]
		switch {
		case kind == "":
			return nil, invalid("cursor column %s of table %s is missing or can't be compared; choose a DateTime, DateTime64, Date or integer column", column, t.Name)
		case !ok:
			return nil, refused(nil, "table %s is no longer in ClickHouse, or the user can't see it", t.Name)
		}
		name := clickhouseName(meta.Database, meta.Name)
		cursor := clickhouseColumnCursor{Column: column, Kind: kind, After: bound}
		old, seen := prev.Tables[t.Name]
		if kind == clickhouseCursorInt {
			cursor.After = old.After
			if old.Kind != kind || !clickhouseIntegerValueRE.MatchString(old.After) {
				cursor.After = ""
			}
			if err := c.query(ctx, "SELECT toString(maxOrNull("+clickhouseIdentifier(column)+")) AS highest FROM "+name+" FORMAT JSONEachRow", nil,
				func(row []byte) error {
					v, err := clickhouseRow[struct {
						Highest *string `json:"highest"`
					}](row)
					if v.Highest != nil {
						cursor.After = *v.Highest
					}
					return err
				}); err != nil {
				return nil, err
			}
		}
		next.Tables[t.Name] = cursor
		switch {
		case w == nil || readsInFull(w, t.Name):
		case len(t.PrimaryKey) == 0:
			w.Reset(t.Name, "no primary key")
		case !seen || old.Column != column || old.Kind != kind:
			w.Reset(t.Name, "cursor column changed")
		case old.After != "" && !clickhouseIntegerValueRE.MatchString(old.After), kind != clickhouseCursorInt && old.After == "":
			w.Reset(t.Name, "cursor unreadable")
		default:
			query, params := clickhouseSelect(meta, t.Columns)+" WHERE "+clickhouseIdentifier(column), map[string]string{"after": old.After}
			base, _ := clickhouseBaseType(typ)
			switch {
			case kind == clickhouseCursorTime:
				// fromUnixTimestamp64Micro is an instant; a DateTime
				// compares with it to the second it holds.
				query += " >= fromUnixTimestamp64Micro({after:Int64})"
			case kind == clickhouseCursorDate:
				query += " >= subtractDays(toDate(fromUnixTimestamp64Micro({after:Int64}, 'UTC'), 'UTC'), 1)"
			case old.After == "":
				query, params = query+" IS NOT NULL", nil
			default:
				// base is one of clickhouseIntegerTypeRE's names.
				query += " > {after:" + base + "}"
			}
			if err := c.query(ctx, query+" FORMAT JSONEachRow", params, func(row []byte) error {
				return w.UpsertJSON(t.Name, append([]byte(nil), row...))
			}); err != nil {
				return nil, fmt.Errorf("read changed rows of %s: %w", t.Name, err)
			}
		}
	}
	return json.Marshal(next)
}
