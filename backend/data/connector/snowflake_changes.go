package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
)

func (k *snowflakeKind) Capture(src Source, table string) Capture {
	var s SnowflakeSettings
	if err := json.Unmarshal(src.Settings, &s); err == nil && s.CursorColumns[table] != "" && src.Allows(CaptureCursor) {
		return CaptureCursor
	}
	return CaptureFull
}

func (k *snowflakeKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	cursor, err := k.cursorChanges(ctx, src, tables, snowflakeCursors{}, nil)
	return Start{Cursor: cursor}, err
}

func (k *snowflakeKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var prev snowflakeCursors
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("%w: unreadable cursor: %v", ErrCursorExpired, err)
	}
	return k.cursorChanges(ctx, src, tables, prev, w)
}

// snowflakeCursors is a Snowflake connector's change cursor, by SCHEMA.TABLE.
type snowflakeCursors struct {
	Tables map[string]snowflakeColumnCursor `json:"tables"`
}

type snowflakeColumnCursor struct {
	Column string `json:"column"`
	// After is where the next read starts: a time in ISO 8601 (with an
	// offset for an instant), or an integer; empty while an integer column
	// holds no value.
	After string `json:"after,omitempty"`
}

// How a cursor column is compared, by its type as Discover writes it.
const (
	// snowflakeCursorInstant is a TIMESTAMP_LTZ or TIMESTAMP_TZ, compared
	// as an instant from ChangeOverlap before the read.
	snowflakeCursorInstant = "instant"
	// snowflakeCursorWallclock is a TIMESTAMP_NTZ or DATE, which holds
	// whichever clock the application wrote: read from ChangeOverlap before
	// the earlier of the account's local time and UTC.
	snowflakeCursorWallclock = "wallclock"
	// snowflakeCursorInt is a NUMBER without a scale, read past its highest
	// value of the last read.
	snowflakeCursorInt = "int"
)

var snowflakeIntegerRE = regexp.MustCompile(`^NUMBER\(\d+,0\)$`)

func snowflakeCursorKind(typ string) string {
	switch {
	case typ == "TIMESTAMP_LTZ" || typ == "TIMESTAMP_TZ":
		return snowflakeCursorInstant
	case typ == "TIMESTAMP_NTZ" || typ == "DATE":
		return snowflakeCursorWallclock
	case snowflakeIntegerRE.MatchString(typ):
		return snowflakeCursorInt
	}
	return ""
}

// The formats a cursor's times are written and read in.
const (
	snowflakeInstantFormat   = `YYYY-MM-DD"T"HH24:MI:SS.FF9TZH:TZM`
	snowflakeWallclockFormat = `YYYY-MM-DD"T"HH24:MI:SS.FF9`
)

// cursorChanges reads every row whose cursor column moved past prev and
// returns where the next read starts; with a nil w it only takes the cursor
// a full read starts from.
//  1. Take the time bounds before any row is read, so a row written
//     meanwhile is read now and again next time.
//  2. Per table, an integer cursor moves to the column's highest value,
//     read before its rows (Snowflake answers MAX from its metadata); a time
//     cursor to the bound of step 1.
//  3. A table new to the cursor, whose column changed, or without a primary
//     key to merge by, is read in full.
func (k *snowflakeKind) cursorChanges(ctx context.Context, src Source, tables []Table, prev snowflakeCursors, w ChangeWriter) (json.RawMessage, error) {
	c, err := k.client(src)
	if err != nil {
		return nil, err
	}
	overlap := snowflakeBinding{Type: "FIXED", Value: strconv.FormatInt(int64(ChangeOverlap.Seconds()), 10)}
	bounds := map[string]string{}
	if err := c.query(ctx, `SELECT TO_VARCHAR(DATEADD(second, -?, CURRENT_TIMESTAMP()), '`+snowflakeInstantFormat+`'),
  TO_VARCHAR(DATEADD(second, -?, LEAST(CURRENT_TIMESTAMP()::TIMESTAMP_NTZ, SYSDATE())), '`+snowflakeWallclockFormat+`')`,
		[]snowflakeBinding{overlap, overlap}, func(_ []snowflakeColumn, row []*string) error {
			bounds[snowflakeCursorInstant], bounds[snowflakeCursorWallclock] = deref(row[0]), deref(row[1])
			return nil
		}); err != nil {
		return nil, err
	}
	next := snowflakeCursors{Tables: map[string]snowflakeColumnCursor{}}
	for _, t := range tables {
		column := c.settings.CursorColumns[t.Name]
		if column == "" {
			continue
		}
		typ := cursorColumnType(t, column)
		kind := snowflakeCursorKind(typ)
		if kind == "" {
			return nil, invalid("cursor column %s of table %s is missing or can't be compared; choose a timestamp, date or integer column", column, t.Name)
		}
		name := snowflakeTableName(c.settings.Database, t.Name)
		cursor := snowflakeColumnCursor{Column: column, After: bounds[kind]}
		old, seen := prev.Tables[t.Name]
		if kind == snowflakeCursorInt {
			cursor.After = old.After
			if err := c.query(ctx, "SELECT TO_VARCHAR(MAX("+snowflakeIdentifier(column)+")) FROM "+name, nil, func(_ []snowflakeColumn, row []*string) error {
				if row[0] != nil {
					cursor.After = *row[0]
				}
				return nil
			}); err != nil {
				return nil, err
			}
		}
		next.Tables[t.Name] = cursor
		switch {
		case w == nil || readsInFull(w, t.Name):
		case len(t.PrimaryKey) == 0:
			w.Reset(t.Name, "no primary key")
		case !seen || old.Column != column:
			w.Reset(t.Name, "cursor column changed")
		case kind == snowflakeCursorInt && old.After != "" && !snowflakeIntegerValueRE.MatchString(old.After):
			w.Reset(t.Name, "cursor unreadable")
		default:
			query, bindings := "SELECT * FROM "+name+" WHERE "+snowflakeIdentifier(column), []snowflakeBinding{{Type: "TEXT", Value: old.After}}
			switch {
			case kind == snowflakeCursorInstant:
				query += " >= TO_TIMESTAMP_TZ(?, '" + snowflakeInstantFormat + "')"
			case kind == snowflakeCursorWallclock && typ == "DATE":
				query += " >= TO_DATE(?, '" + snowflakeWallclockFormat + "')"
			case kind == snowflakeCursorWallclock:
				query += " >= TO_TIMESTAMP_NTZ(?, '" + snowflakeWallclockFormat + "')"
			case old.After == "":
				query, bindings = query+" IS NOT NULL", nil
			default:
				query, bindings[0].Type = query+" > ?", "FIXED"
			}
			if err := c.rows(ctx, query, bindings, func(row []byte) error { return w.UpsertJSON(t.Name, row) }); err != nil {
				return nil, fmt.Errorf("read changed rows of %s: %w", t.Name, err)
			}
		}
	}
	return json.Marshal(next)
}

// snowflakeIntegerValueRE is an integer as TO_VARCHAR prints one.
var snowflakeIntegerValueRE = regexp.MustCompile(`^-?\d+$`)
