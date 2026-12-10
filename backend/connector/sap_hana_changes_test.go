package connector

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A table is followed by cursor only when it names a cursor column and the
// plan allows cursor capture.
func TestSAPHanaCapture(t *testing.T) {
	k := &sapHanaKind{}
	settings := json.RawMessage(`{"cursor_columns":{"S.T":"UPDATED_AT"}}`)
	for _, c := range []struct {
		src   Source
		table string
		want  Capture
	}{
		{Source{Settings: settings, Captures: everyCapture}, "S.T", CaptureCursor},
		{Source{Settings: settings, Captures: []Capture{CaptureFull}}, "S.T", CaptureFull},
		{Source{Settings: settings, Captures: everyCapture}, "S.U", CaptureFull},
		{Source{Settings: json.RawMessage(`[`), Captures: everyCapture}, "S.T", CaptureFull},
	} {
		if got := k.Capture(c.src, c.table); got != c.want {
			t.Errorf("Capture(%s, %s) = %s, want %s", c.src.Settings, c.table, got, c.want)
		}
	}
}

// Times, integers, fixed-point DECIMALs (an ABAP change stamp) and
// NVARCHAR(8) dates (an ABAP DATS) can be cursors; anything else is refused
// by name, as is (at a test) a cursor on a table a change read couldn't
// merge, which a sync reads in full instead.
func TestSAPHanaCursorColumn(t *testing.T) {
	for typ, want := range map[string]string{
		"TIMESTAMP": sapHanaCursorTime, "SECONDDATE": sapHanaCursorTime, "DATE": sapHanaCursorTime, "TINYINT": sapHanaCursorInt,
		"SMALLINT": sapHanaCursorInt, "INTEGER": sapHanaCursorInt, "BIGINT": sapHanaCursorInt, "TIME": "",
		"DECIMAL(10,0)": sapHanaCursorDecimal, "DECIMAL(21,7)": sapHanaCursorDecimal, "DECIMAL": "", "SMALLDECIMAL": "",
		"NVARCHAR(8)": sapHanaCursorDats, "VARCHAR(8)": sapHanaCursorDats, "NVARCHAR(10)": "", "NVARCHAR": "", "NCHAR(8)": "",
	} {
		if got := sapHanaCursorKind(typ); got != want {
			t.Errorf("sapHanaCursorKind(%s) = %q, want %q", typ, got, want)
		}
	}
	keyed := &Table{Name: "S.T", PrimaryKey: []string{"ID"}, Columns: []Column{{Name: "ID", Type: "INTEGER"}, {Name: "AT", Type: "TIMESTAMP"},
		{Name: "NAME", Type: "NVARCHAR(40)"}, {Name: "TIMESTAMPL", Type: "DECIMAL(21,7)"}, {Name: "AEDAT", Type: "NVARCHAR(8)"}}}
	keyless := &Table{Name: "S.E", Columns: keyed.Columns}
	for _, c := range []struct {
		table  *Table
		column string
		keyed  bool
		want   string
	}{
		{keyed, "AT", true, ""},
		{keyed, "ID", true, ""},
		{keyed, "TIMESTAMPL", true, ""},
		{keyed, "AEDAT", true, ""},
		{nil, "AT", true, "cursor column AT names table S.T, which is not in the schemas read"},
		{keyed, "GONE", true, "table S.T has no column GONE to use as its cursor"},
		{keyed, "NAME", true, "cursor column NAME of table S.T is NVARCHAR(40); choose a TIMESTAMP, SECONDDATE, DATE, integer or DECIMAL column, or an NVARCHAR(8) date (YYYYMMDD)"},
		{keyless, "AT", true, "table S.T has no primary key"},
		// A sync reads a table that lost its key in full, never failing
		// every other table's.
		{keyless, "AT", false, ""},
		{keyless, "NAME", false, "cursor column NAME of table S.T is NVARCHAR(40)"},
	} {
		err := checkSAPHanaCursorColumn(c.table, "S.T", c.column, c.keyed)
		var invalidErr *InvalidError
		if c.want == "" && err != nil || c.want != "" && (!errors.As(err, &invalidErr) || !strings.HasPrefix(invalidErr.Message, c.want)) {
			t.Errorf("check %s = %v, want %q", c.column, err, c.want)
		}
	}
}

// A time bound is cast to the column's own type; an integer reads past its
// value and a DECIMAL from it, or every non-null value while the table held
// none.
func TestSAPHanaPastCursor(t *testing.T) {
	table := Table{Name: "S.T", Columns: []Column{{Name: "ID", Type: "INTEGER"}, {Name: "AT", Type: "DATE"}}}
	for _, c := range []struct {
		column, typ, after, want string
		args                     []any
	}{
		{"AT", "DATE", "2026-01-02 03:04:05.0000000",
			`SELECT "ID", "AT" FROM "S"."T" WHERE "AT" >= CAST(TO_TIMESTAMP(?, 'YYYY-MM-DD HH24:MI:SS.FF7') AS DATE)`, []any{"2026-01-02 03:04:05.0000000"}},
		{"AT", "TIMESTAMP", "x", `WHERE "AT" >= CAST(TO_TIMESTAMP(?, 'YYYY-MM-DD HH24:MI:SS.FF7') AS TIMESTAMP)`, []any{"x"}},
		{"ID", "BIGINT", "42", `WHERE "ID" > ?`, []any{int64(42)}},
		{"ID", "INTEGER", "", `WHERE "ID" IS NOT NULL`, nil},
		{"ID", "DECIMAL(21,7)", "20260102030405.1234567", `WHERE "ID" >= CAST(? AS DECIMAL(21,7))`, []any{"20260102030405.1234567"}},
		{"ID", "DECIMAL(15,0)", "", `WHERE "ID" IS NOT NULL`, nil},
		{"AT", "NVARCHAR(8)", "2026-01-02 03:04:05.0000000",
			`WHERE "AT" >= TO_NVARCHAR(TO_TIMESTAMP(?, 'YYYY-MM-DD HH24:MI:SS.FF7'), 'YYYYMMDD')`, []any{"2026-01-02 03:04:05.0000000"}},
	} {
		query, args := sapHanaPastCursor(table, c.column, c.typ, c.after)
		if !strings.HasSuffix(query, c.want) || !strings.HasPrefix(query, `SELECT "ID", "AT" FROM "S"."T" WHERE `) || !slices.Equal(args, c.args) {
			t.Errorf("sapHanaPastCursor(%s, %s) = %s, %v", c.typ, c.after, query, args)
		}
	}
}

// A cursor the kind can't read asks for a full read.
func TestSAPHanaUnreadableCursor(t *testing.T) {
	_, err := (&sapHanaKind{}).Changes(context.Background(), Source{Settings: json.RawMessage(`{}`)}, nil, json.RawMessage(`[`), &mysqlChangeLog{})
	if !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("Changes = %v, want ErrCursorExpired", err)
	}
	for after, ok := range map[string]bool{"2026-01-02 03:04:05.1234567": true, "2026-01-02 03:04:05": false, "42": false} {
		if sapHanaTimeRE.MatchString(after) != ok {
			t.Errorf("time cursor %q readable = %v", after, !ok)
		}
	}
	for after, ok := range map[string]bool{"42": true, "-7": true, "4.2": false, "": false} {
		if sapHanaIntegerRE.MatchString(after) != ok {
			t.Errorf("integer cursor %q readable = %v", after, !ok)
		}
	}
	for after, ok := range map[string]bool{"42": true, "-7.25": true, "20260102030405.1234567": true, ".5": true, "1E5": false, "": false, "x": false} {
		if sapHanaDecimalRE.MatchString(after) != ok {
			t.Errorf("decimal cursor %q readable = %v", after, !ok)
		}
	}
}

// An ABAP change stamp ties and commits late: many rows share one second,
// and an update task commits after it stamped the row. A row sharing a
// read's highest stamp, or stamped below it, that commits after that read
// is read by the next one, and one that commits after a full read by the
// read after it.
// A full read's DECIMAL cursor starts from the cursor stored before it,
// as the read after a followed one would; a time or integer cursor already
// starts at its own bound.
func TestSAPHanaBehind(t *testing.T) {
	k := &sapHanaKind{}
	next := `{"tables":{"S.N":{"column":"ID","after":"42"},"S.T":{"column":"STAMP","highest":"20261209101500.1234567"},"S.W":{"column":"AT","after":"2026-12-09 10:00:00"}}}`
	prev := `{"tables":{"S.N":{"column":"ID","after":"40"},"S.T":{"column":"STAMP","after":"20261208101500","highest":"20261209091500.5"},"S.W":{"column":"AT","after":"2026-12-08 10:00:00"}}}`
	want := `{"tables":{"S.N":{"column":"ID","after":"42"},"S.T":{"column":"STAMP","after":"20261209091500.5","highest":"20261209101500.1234567"},"S.W":{"column":"AT","after":"2026-12-09 10:00:00"}}}`
	if got := k.Behind(json.RawMessage(next), json.RawMessage(prev)); string(got) != want {
		t.Fatalf("Behind = %s, want %s", got, want)
	}
	// A stamp past the highest now, or no cursor before, reads every row.
	for _, before := range []string{`{"tables":{"S.T":{"column":"STAMP","highest":"20261209101500.2"}}}`, ``} {
		var p json.RawMessage
		if before != "" {
			p = json.RawMessage(before)
		}
		if got := k.Behind(json.RawMessage(next), p); string(got) != next {
			t.Fatalf("Behind after %s = %s", before, got)
		}
	}
}

func TestSAPHanaDecimalCursorReadsLateCommits(t *testing.T) {
	const typ = "DECIMAL(15,0)"
	table := Table{Name: "S.T", PrimaryKey: []string{"ID"}, Columns: []Column{{Name: "ID", Type: "NVARCHAR(10)"}, {Name: "STAMP", Type: typ}}}
	committed := map[string]int64{}
	// read is cursorChanges on one table: the highest stamp committed, then
	// the rows sapHanaPastCursor's comparison selects past the old cursor.
	read := func(old sapHanaColumnCursor, followed bool) (sapHanaColumnCursor, []string) {
		var highest string
		var top int64
		for _, stamp := range committed {
			if highest == "" || stamp > top {
				top, highest = stamp, strconv.FormatInt(stamp, 10)
			}
		}
		next := sapHanaDecimalCursor(old, followed, "STAMP", highest)
		if !followed {
			return next, nil
		}
		query, args := sapHanaPastCursor(table, "STAMP", typ, old.After)
		var from int64
		if len(args) == 1 {
			from, _ = strconv.ParseInt(args[0].(string), 10, 64)
		}
		var rows []string
		for id, stamp := range committed {
			switch {
			case strings.HasSuffix(query, `"STAMP" >= CAST(? AS `+typ+`)`) && stamp >= from,
				strings.HasSuffix(query, `"STAMP" > CAST(? AS `+typ+`)`) && stamp > from,
				strings.HasSuffix(query, `"STAMP" IS NOT NULL`):
				rows = append(rows, id)
			}
		}
		slices.Sort(rows)
		return next, rows
	}
	committed["a"] = 20260102030405
	cursor, _ := read(sapHanaColumnCursor{}, false)
	if cursor != (sapHanaColumnCursor{Column: "STAMP", Highest: "20260102030405"}) {
		t.Fatalf("start cursor = %+v", cursor)
	}
	// z was stamped before a and commits after the full read; b shares
	// a's second and commits after it too; c is later.
	committed["z"], committed["b"], committed["c"] = 20260102030401, 20260102030405, 20260102030409
	cursor, rows := read(cursor, true)
	if !slices.Contains(rows, "z") || !slices.Contains(rows, "b") || !slices.Contains(rows, "c") {
		t.Fatalf("read after the full read = %v, want z, b and c", rows)
	}
	// d is stamped below c, the last read's highest, and commits after it.
	committed["d"] = 20260102030407
	cursor, rows = read(cursor, true)
	if !slices.Contains(rows, "d") {
		t.Fatalf("read after a lower stamp committed late = %v, want d", rows)
	}
	// With nothing new the bound catches up, and a table that empties keeps it.
	cursor, _ = read(cursor, true)
	if cursor.After != "20260102030409" || cursor.Highest != "20260102030409" {
		t.Fatalf("idle cursor = %+v", cursor)
	}
	clear(committed)
	if cursor, _ = read(cursor, true); cursor.After != "20260102030409" || cursor.Highest != "20260102030409" {
		t.Fatalf("emptied cursor = %+v", cursor)
	}
}
