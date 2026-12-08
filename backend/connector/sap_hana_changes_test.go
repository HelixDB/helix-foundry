package connector

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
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

// Times and integers can be cursors; anything else is refused by name, as
// is a cursor on a table a change read couldn't merge.
func TestSAPHanaCursorColumn(t *testing.T) {
	for typ, want := range map[string]string{
		"TIMESTAMP": sapHanaCursorTime, "SECONDDATE": sapHanaCursorTime, "DATE": sapHanaCursorTime, "TINYINT": sapHanaCursorInt,
		"SMALLINT": sapHanaCursorInt, "INTEGER": sapHanaCursorInt, "BIGINT": sapHanaCursorInt, "TIME": "", "DECIMAL(10,0)": "", "NVARCHAR": "",
	} {
		if got := sapHanaCursorKind(typ); got != want {
			t.Errorf("sapHanaCursorKind(%s) = %q, want %q", typ, got, want)
		}
	}
	keyed := &Table{Name: "S.T", PrimaryKey: []string{"ID"}, Columns: []Column{{Name: "ID", Type: "INTEGER"}, {Name: "AT", Type: "TIMESTAMP"},
		{Name: "NAME", Type: "NVARCHAR"}}}
	keyless := &Table{Name: "S.E", Columns: keyed.Columns}
	for _, c := range []struct {
		table  *Table
		column string
		want   string
	}{
		{keyed, "AT", ""},
		{keyed, "ID", ""},
		{nil, "AT", "cursor column AT names table S.T, which is not in the schemas read"},
		{keyed, "GONE", "table S.T has no column GONE to use as its cursor"},
		{keyed, "NAME", "cursor column NAME of table S.T is NVARCHAR; choose a TIMESTAMP, SECONDDATE, DATE or integer column"},
		{keyless, "AT", "table S.T has no primary key"},
	} {
		err := checkSAPHanaCursorColumn(c.table, "S.T", c.column)
		var invalidErr *InvalidError
		if c.want == "" && err != nil || c.want != "" && (!errors.As(err, &invalidErr) || !strings.HasPrefix(invalidErr.Message, c.want)) {
			t.Errorf("check %s = %v, want %q", c.column, err, c.want)
		}
	}
}

// A time bound is cast to the column's own type; an integer reads past its
// value, or every non-null value while the table held none.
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
}
