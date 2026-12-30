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

func (k *databricksKind) Capture(src Source, table string) Capture {
	var s DatabricksSettings
	if err := json.Unmarshal(src.Settings, &s); err == nil && s.CursorColumns[table] != "" && src.Allows(CaptureCursor) {
		return CaptureCursor
	}
	return CaptureFull
}

func (k *databricksKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	cursor, err := k.cursorChanges(ctx, src, tables, databricksCursors{}, nil)
	return Start{Cursor: cursor}, err
}

func (k *databricksKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var prev databricksCursors
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("%w: unreadable cursor: %v", ErrCursorExpired, err)
	}
	return k.cursorChanges(ctx, src, tables, prev, w)
}

// databricksCursors is a Databricks connector's change cursor, by CATALOG.SCHEMA.TABLE.
type databricksCursors struct {
	Tables map[string]databricksColumnCursor `json:"tables"`
}

type databricksColumnCursor struct {
	Column string `json:"column"`
	// After is where the next read starts: microseconds since the epoch for
	// an instant, a wall clock (databricksWallclockLayout) for a
	// TIMESTAMP_NTZ or DATE, or an integer; empty while an integer column
	// holds no value.
	After string `json:"after,omitempty"`
}

// How a cursor column is compared, by its type as Discover writes it.
const (
	// databricksCursorInstant is a TIMESTAMP, an instant, compared from
	// ChangeOverlap before the read by the warehouse's clock.
	databricksCursorInstant = "instant"
	// databricksCursorWallclock is a TIMESTAMP_NTZ or DATE, which holds
	// whichever clock the application wrote: compared from ChangeOverlap
	// before the earliest wall clock on Earth (UTC-12), so a row written in
	// any time zone after the read is never behind the cursor.
	databricksCursorWallclock = "wallclock"
	// databricksCursorInt is an integer, or a DECIMAL without a scale, read
	// past its highest value of the last read.
	databricksCursorInt = "int"
)

// databricksEarliestOffset is how far the earliest time zone's wall clock
// is behind UTC.
const databricksEarliestOffset = 12 * time.Hour

func databricksCursorKindOf(typ string) string {
	base, _, _ := strings.Cut(typ, "(")
	switch base = strings.TrimSpace(base); {
	case base == "TIMESTAMP" || base == "TIMESTAMP_LTZ":
		return databricksCursorInstant
	case base == "TIMESTAMP_NTZ" || base == "DATE":
		return databricksCursorWallclock
	case databricksEncodingOf(typ) == dbxInteger:
		return databricksCursorInt
	}
	return ""
}

// cursorChanges reads every row whose cursor column moved past prev and
// returns where the next read starts; with a nil w it only takes the cursor
// a full read starts from.
//  1. Take the warehouse's clock before any row is read, so a row written
//     meanwhile is read now and again next time.
//  2. Per table, an integer cursor moves to the column's highest value,
//     read before its rows; a time cursor to the bound of step 1.
//  3. A table new to the cursor, whose column changed, without a primary
//     key to merge by, or whose cursor can't be read, is read in full.
func (k *databricksKind) cursorChanges(ctx context.Context, src Source, tables []Table, prev databricksCursors, w ChangeWriter) (json.RawMessage, error) {
	c, err := k.client(src)
	if err != nil {
		return nil, err
	}
	var now int64
	nowRead := false
	if err := c.query(ctx, "SELECT unix_micros(current_timestamp())", nil, databricksInline, func(_ []databricksColumn, row []*string) error {
		v, parseErr := strconv.ParseInt(deref(row[0]), 10, 64)
		now, nowRead = v, parseErr == nil
		return parseErr
	}); err != nil {
		return nil, err
	}
	if !nowRead {
		return nil, fmt.Errorf("databricks answered no current time")
	}
	overlap := ChangeOverlap.Microseconds()
	bounds := map[string]string{
		databricksCursorInstant:   strconv.FormatInt(now-overlap, 10),
		databricksCursorWallclock: time.UnixMicro(now - overlap).UTC().Add(-databricksEarliestOffset).Format(databricksWallclockLayout),
	}
	next := databricksCursors{Tables: map[string]databricksColumnCursor{}}
	for _, t := range tables {
		column := c.settings.CursorColumns[t.Name]
		if column == "" {
			continue
		}
		col, found := databricksColumnOf(t, column)
		kind := databricksCursorKindOf(col.Type)
		if !found || kind == "" {
			return nil, invalid("cursor column %s of table %s is missing or can't be compared; choose a timestamp, date or integer column", column, t.Name)
		}
		cursor := databricksColumnCursor{Column: col.Name, After: bounds[kind]}
		old, seen := prev.Tables[t.Name]
		if kind == databricksCursorInt {
			cursor.After = old.After
			if err := c.query(ctx, "SELECT CAST(MAX("+databricksIdent(col.Name)+") AS STRING) FROM "+databricksTableName(t.Name), nil, databricksInline,
				func(_ []databricksColumn, row []*string) error {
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
		case !seen || !strings.EqualFold(old.Column, col.Name):
			w.Reset(t.Name, "cursor column changed")
		case !databricksCursorReadable(kind, old.After):
			w.Reset(t.Name, "cursor unreadable")
		default:
			statement, err := databricksSelect(t)
			if err != nil {
				return nil, err
			}
			statement += " WHERE " + databricksIdent(col.Name)
			params := []databricksParam{{Name: "after", Value: old.After}}
			switch {
			case kind == databricksCursorInstant:
				statement += " >= timestamp_micros(CAST(:after AS BIGINT))"
			case kind == databricksCursorWallclock && strings.HasPrefix(col.Type, "DATE"):
				statement += " >= CAST(CAST(:after AS TIMESTAMP_NTZ) AS DATE)"
			case kind == databricksCursorWallclock:
				statement += " >= CAST(:after AS TIMESTAMP_NTZ)"
			case old.After == "":
				statement, params = statement+" IS NOT NULL", nil
			default:
				statement += " > CAST(:after AS DECIMAL(38,0))"
			}
			if err := c.rows(ctx, t, statement, params, func(row []byte) error { return w.UpsertJSON(t.Name, row) }); err != nil {
				return nil, fmt.Errorf("read changed rows of %s: %w", t.Name, err)
			}
		}
	}
	return json.Marshal(next)
}

// databricksCursorReadable reports whether a stored cursor value can be
// compared as kind: one from another version, or edited, can't.
func databricksCursorReadable(kind, after string) bool {
	switch kind {
	case databricksCursorInstant:
		return databricksIntegerRE.MatchString(after)
	case databricksCursorWallclock:
		_, err := time.Parse(databricksWallclockLayout, after)
		return err == nil
	}
	return after == "" || databricksIntegerValueRE.MatchString(after)
}

// databricksIntegerValueRE is an integer that fits DECIMAL(38,0).
var databricksIntegerValueRE = regexp.MustCompile(`^-?\d{1,38}$`)
