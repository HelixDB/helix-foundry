package connector

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

func (k *mysqlKind) Capture(src Source, table string) Capture {
	var s DatabaseSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return CaptureFull
	}
	switch {
	case logsChanges(s, src):
		return CaptureLog
	case s.CursorColumns[table] != "" && src.Allows(CaptureCursor):
		return CaptureCursor
	}
	return CaptureFull
}

// logsChanges reports whether changes come from the server's log, its binlog
// or a Vitess VStream: CDC is on and the plan allows it.
func logsChanges(s DatabaseSettings, src Source) bool {
	return s.CDC != nil && src.Allows(CaptureLog)
}

func (k *mysqlKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	var s DatabaseSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return Start{}, invalid("database settings are malformed")
	}
	if logsChanges(s, src) {
		if gate := k.gate(s); gate != nil {
			return k.startVStream(ctx, gate, s, src)
		}
		return k.startBinlog(ctx, s, src)
	}
	cursor, err := k.cursorChanges(ctx, s, src, tables, mysqlCursors{}, nil)
	return Start{Cursor: cursor}, err
}

func (k *mysqlKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var s DatabaseSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return nil, invalid("database settings are malformed")
	}
	if logsChanges(s, src) {
		if gate := k.gate(s); gate != nil {
			return k.vstreamChanges(ctx, gate, s, src, tables, cursor, w)
		}
		return k.binlogChanges(ctx, s, src, tables, cursor, w)
	}
	var prev mysqlCursors
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, ErrCursorExpired
	}
	return k.cursorChanges(ctx, s, src, tables, prev, w)
}

// mysqlCursorVersion says how the rows a cursor follows hold their values: 1
// is a BIT column as true or false, or a number, and 2 is also a TIMESTAMP
// in UTC.
const mysqlCursorVersion = 2

// mysqlOldRows is why a table is read in full once, "" for one that isn't,
// and what its connector's log status says of it: a cursor of this version
// follows its rows as an earlier release read them, a BIT column as base64
// text or a TIMESTAMP in the server's own zone. A change merged into those
// would leave the others so and, with such a column in the key, store its
// row twice. An earlier release stores a cursor of its own version, or none,
// so the rows it read are replaced as well.
func mysqlOldRows(version int, columns []mysqlColumn) (reason, status string) {
	holds := func(typ string) bool {
		return slices.ContainsFunc(columns, func(c mysqlColumn) bool { return c.DataType == typ })
	}
	switch {
	case version < 1 && holds("bit"):
		return "bit values", "its BIT columns are now read as true or false, or as numbers"
	case version < 2 && holds("timestamp"):
		return "timestamps in UTC", "its TIMESTAMP columns are now read in UTC"
	}
	return "", ""
}

// mysqlCursors is a cursor-column connector's change cursor.
type mysqlCursors struct {
	Version int                          `json:"version,omitempty"`
	Tables  map[string]mysqlColumnCursor `json:"tables"`
}

type mysqlColumnCursor struct {
	Column string `json:"column"`
	// After is the value the next read starts past, as MySQL prints it; for
	// an integer column empty after a full read, or while it holds no
	// value, so the next read reads every row.
	After string `json:"after,omitempty"`
	// Highest is an integer column's highest value in the last read's
	// snapshot, which the read after next starts past: InnoDB takes an
	// AUTO_INCREMENT value at insert, not at commit, so a row committed after
	// a higher one is read by the next read instead of missed.
	Highest string `json:"highest,omitempty"`
}

// Behind starts a full read's integer cursors from prev's bounds
// (columnCursor.behind). A log cursor, or no table that changes, is next as
// it is.
func (k *mysqlKind) Behind(next, prev json.RawMessage) json.RawMessage {
	var n, p mysqlCursors
	if json.Unmarshal(next, &n) != nil || n.Tables == nil || json.Unmarshal(prev, &p) != nil {
		return next
	}
	changed := false
	for name, c := range n.Tables {
		old, seen := p.Tables[name]
		if b := mysqlColumnCursor(columnCursor(c).behind(columnCursor(old), seen)); b != c {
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

// cursorChanges reads every row whose cursor column moved past prev, in one
// read-only snapshot, and returns where the next read starts. With a nil w it
// only takes the cursor a full read starts from.
//  1. Take the time cutoff before the snapshot opens, so a row written in
//     between is read now and again next time.
//  2. Per table: an integer cursor moves to the column's highest value in the
//     last read's snapshot, one read behind, so a row whose transaction
//     committed after a higher value's is read once it has; a time cursor
//     to the cutoff. A full read is behind nothing: the read after it
//     reads every row once, which catches a row its snapshot missed. That
//     is a second scan of the table, so a full read with a cursor before it
//     (a reconcile) takes that cursor's bound instead (Behind), and only a
//     table new to the cursor, or whose column changed, is scanned twice.
//  3. A table that is new to the cursor, or whose column changed, is read in
//     full, as is one whose rows an earlier release read (mysqlOldRows).
func (k *mysqlKind) cursorChanges(ctx context.Context, s DatabaseSettings, src Source, tables []Table,
	prev mysqlCursors, w ChangeWriter) (json.RawMessage, error) {
	db := k.open(s, src.Secret)
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, connectFailure(err)
	}
	defer conn.Close()
	names := mysqlTableNames(tables)
	columns, err := mysqlColumnsOf(ctx, conn, s.Database, names)
	if err != nil {
		return nil, connectFailure(err)
	}
	// A TIMESTAMP is read in UTC. A DATETIME holds whatever zone the
	// application wrote, the server's or UTC, so its cutoff is the earlier of
	// the two; a row read twice changes nothing. The session's own zone is
	// UTC (open), so the server's is asked for; CONVERT_TZ is NULL for one
	// its zone tables lack.
	var utc, cutoff string
	overlap := fmt.Sprintf(" - INTERVAL %d MICROSECOND", ChangeOverlap.Microseconds())
	if err := conn.QueryRowContext(ctx, "SELECT UTC_TIMESTAMP(6)"+overlap+", LEAST(NOW(6), UTC_TIMESTAMP(6), "+
		"COALESCE(CONVERT_TZ(UTC_TIMESTAMP(6), '+00:00', @@global.time_zone), UTC_TIMESTAMP(6)))"+overlap).Scan(&utc, &cutoff); err != nil {
		return nil, connectFailure(err)
	}
	if _, err := conn.ExecContext(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ"); err != nil {
		return nil, connectFailure(err)
	}
	// Closing the connection ends the read-only snapshot.
	if _, err := conn.ExecContext(ctx, "START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY"); err != nil {
		return nil, connectFailure(err)
	}
	next := mysqlCursors{Version: mysqlCursorVersion, Tables: map[string]mysqlColumnCursor{}}
	for _, t := range tables {
		column := s.CursorColumns[t.Name]
		if column == "" {
			continue
		}
		var col mysqlColumn
		for _, c := range columns[t.Name] {
			if c.Name == column {
				col = c
			}
		}
		kind := mysqlCursorKind(col.DataType)
		if kind == "" {
			return nil, invalid("cursor column %s of table %s is missing or holds neither a time nor an integer", column, t.Name)
		}
		cursor := mysqlColumnCursor{Column: column, After: cutoff}
		if col.DataType == "timestamp" {
			cursor.After = utc
		}
		old, seen := prev.Tables[t.Name]
		oldRows, _ := mysqlOldRows(prev.Version, columns[t.Name])
		if kind == mysqlCursorInt {
			var highest sql.NullString
			if err := conn.QueryRowContext(ctx, "SELECT MAX("+mysqlIdentifier(column)+") FROM "+mysqlIdentifier(t.Name)).Scan(&highest); err != nil {
				return nil, fmt.Errorf("read the highest %s of %s: %w", column, t.Name, err)
			}
			// A table read in full from here starts past nothing next time,
			// so a row with a lower value that commits after the full read
			// is read then; one followed starts past the last read's (a
			// cursor from before Highest, its After), keeping the highest
			// while the table holds none.
			cursor.After, cursor.Highest = "", highest.String
			if seen && old.Column == column {
				cursor.After = cmp.Or(old.Highest, old.After)
				cursor.Highest = cmp.Or(highest.String, cursor.After)
			}
		}
		next.Tables[t.Name] = cursor
		switch {
		case w == nil || readsInFull(w, t.Name):
		case len(t.PrimaryKey) == 0:
			w.Reset(t.Name, "no primary key")
		case !seen || old.Column != column:
			w.Reset(t.Name, "cursor column changed")
		case oldRows != "":
			w.Reset(t.Name, oldRows)
		default:
			if err := mysqlReadPastCursor(ctx, conn, s.Database, t.Name, columns[t.Name], col, kind, old.After, w); err != nil {
				return nil, err
			}
		}
	}
	return json.Marshal(next)
}

// mysqlReadPastCursor reads the rows whose cursor column moved past after, in
// one streaming read as a MySQL server sends them. Vitess (PlanetScale) sends
// a transaction's result whole and refuses one over 64 MiB: the read is then
// done again a page at a time, in the order of the column and then the
// table's unique key. Pages are only for that case, since each page scans
// for its rows, which without an index on the column is the whole table.
// Rows the refused read handed on are upserted again: the last change wins.
func mysqlReadPastCursor(ctx context.Context, q queryer, database, table string, columns []mysqlColumn,
	cursor mysqlColumn, kind, after string, w ChangeWriter) error {
	where := mysqlIdentifier(cursor.Name)
	var args []any
	switch {
	case kind == mysqlCursorDate:
		where, args = where+" >= DATE(?)", []any{after}
	case kind == mysqlCursorTime:
		where, args = where+" > ?", []any{after}
	case after == "":
		where += " IS NOT NULL"
	default:
		// Integers bind as integers: MySQL compares an integer with a string as doubles, which lose large ids.
		if v, err := strconv.ParseInt(after, 10, 64); err == nil {
			args = []any{v}
		} else if v, err := strconv.ParseUint(after, 10, 64); err == nil {
			args = []any{v}
		} else {
			w.Reset(table, "cursor unreadable")
			return nil
		}
		where += " > ?"
	}
	upsert := func(row []byte) error { return w.UpsertJSON(table, row) }
	err := sqlRows(ctx, q, mysqlRowSelect(table, columns)+" WHERE "+where, args, func(r *sql.Rows) error {
		var row []byte
		if err := r.Scan(&row); err != nil {
			return err
		}
		return upsert(row)
	})
	if mysqlTooLarge(err) {
		key, keyErr := mysqlPageKey(ctx, q, database, table, columns)
		switch {
		case keyErr != nil:
			return connectFailure(keyErr)
		case key != nil:
			by := append([]mysqlColumn{cursor}, slices.DeleteFunc(key, func(c mysqlColumn) bool { return c.Name == cursor.Name })...)
			err = mysqlPages(ctx, q, table, columns, by, where, args, upsert)
		}
	}
	if err != nil {
		return fmt.Errorf("read changed rows of %s: %w", table, err)
	}
	return nil
}

const (
	mysqlCursorTime = "time"
	mysqlCursorDate = "date"
	mysqlCursorInt  = "int"
)

// mysqlCursorKind is how a cursor column of this type is compared, from
// DATA_TYPE or COLUMN_TYPE; empty for a type that can't be a cursor.
func mysqlCursorKind(typ string) string {
	base, _, _ := strings.Cut(strings.ToLower(typ), "(")
	base, _, _ = strings.Cut(base, " ")
	switch base {
	case "datetime", "timestamp":
		return mysqlCursorTime
	case "date":
		return mysqlCursorDate
	case "tinyint", "smallint", "mediumint", "int", "integer", "bigint":
		return mysqlCursorInt
	}
	return ""
}

// checkMySQLCursorColumn refuses a cursor column the table lacks or that holds
// neither a time nor an integer. A nil t is a table the database lacks.
func checkMySQLCursorColumn(t *Table, table, column string) error {
	if t == nil {
		return invalid("cursor column %s names table %s, which is not in this database", column, table)
	}
	for _, c := range t.Columns {
		if c.Name != column {
			continue
		}
		if mysqlCursorKind(c.Type) == "" {
			return invalid("cursor column %s of table %s is %s; choose a date, time or integer column", column, table, c.Type)
		}
		return nil
	}
	return invalid("table %s has no column %s to use as its cursor", table, column)
}

// mysqlColumn is one column as information_schema.COLUMNS describes it.
type mysqlColumn struct {
	Name     string
	DataType string
	Unsigned bool
	Charset  string
	// Octets is a character or binary column's length in bytes; MySQL pads a BINARY value to it.
	Octets int64
	// Bool is a BIT(1), a column that holds true or false.
	Bool bool
}

// mysqlColumnsOf reads the columns of tables, each in ordinal order.
func mysqlColumnsOf(ctx context.Context, q queryer, database string, tables []string) (map[string][]mysqlColumn, error) {
	out := map[string][]mysqlColumn{}
	if len(tables) == 0 {
		return out, nil
	}
	args := []any{database}
	for _, t := range tables {
		args = append(args, t)
	}
	err := sqlRows(ctx, q, `SELECT TABLE_NAME, COLUMN_NAME, DATA_TYPE, COLUMN_TYPE, CHARACTER_SET_NAME, CHARACTER_OCTET_LENGTH
FROM information_schema.COLUMNS
WHERE TABLE_SCHEMA=? AND TABLE_NAME IN (?`+strings.Repeat(",?", len(tables)-1)+`)
ORDER BY TABLE_NAME, ORDINAL_POSITION`, args, func(r *sql.Rows) error {
		var table, columnType string
		var c mysqlColumn
		var charset sql.NullString
		var octets sql.NullInt64
		if err := r.Scan(&table, &c.Name, &c.DataType, &columnType, &charset, &octets); err != nil {
			return err
		}
		c.DataType = strings.ToLower(c.DataType)
		c.Unsigned = strings.Contains(strings.ToLower(columnType), "unsigned")
		c.Charset, c.Octets = charset.String, octets.Int64
		c.Bool = strings.EqualFold(columnType, "bit(1)")
		out[table] = append(out[table], c)
		return nil
	})
	return out, err
}
