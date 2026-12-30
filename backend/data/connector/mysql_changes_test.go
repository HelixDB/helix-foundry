package connector

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// mysqlChangeLog is a ChangeWriter that records one change read's writes in order.
type mysqlChangeLog struct {
	noDocuments
	changes []mysqlLogged
	resets  map[string]string
}

// mysqlLogged is one write: an upsert's row, or a delete's key.
type mysqlLogged struct {
	table string
	row   []byte
	key   map[string]any
}

func (l *mysqlChangeLog) Upsert(table string, row map[string]any) error {
	b, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return l.UpsertJSON(table, b)
}

func (l *mysqlChangeLog) UpsertJSON(table string, row []byte) error {
	l.changes = append(l.changes, mysqlLogged{table: table, row: slices.Clone(row)})
	return nil
}

func (l *mysqlChangeLog) Delete(table string, key map[string]any) error {
	l.changes = append(l.changes, mysqlLogged{table: table, key: key})
	return nil
}

func (l *mysqlChangeLog) DeleteWhere(table, column string, _ any) error {
	return fmt.Errorf("unexpected cascade on %s.%s", table, column)
}

func (l *mysqlChangeLog) Reset(table, reason string) {
	if l.resets == nil {
		l.resets = map[string]string{}
	}
	l.resets[table] = reason
}

// upserts are the rows written to table, by key.
func (l *mysqlChangeLog) upserts(t *testing.T, table string, key ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, c := range l.changes {
		if c.table == table && c.row != nil {
			out[mysqlKeyOf(t, c.row, key)] = string(c.row)
		}
	}
	return out
}

// deletes are the keys deleted from table.
func (l *mysqlChangeLog) deletes(t *testing.T, table string, key ...string) []string {
	t.Helper()
	var out []string
	for _, c := range l.changes {
		if c.table == table && c.row == nil {
			out = append(out, mysqlKeyOf(t, mustJSON(t, c.key), key))
		}
	}
	slices.Sort(out)
	return out
}

// merge applies the log to rows as the syncer's merge does: by key, the last change winning.
func (l *mysqlChangeLog) merge(t *testing.T, table string, rows map[string]string, key ...string) map[string]string {
	t.Helper()
	out := maps.Clone(rows)
	for _, c := range l.changes {
		switch {
		case c.table != table:
		case c.row != nil:
			out[mysqlKeyOf(t, c.row, key)] = string(c.row)
		default:
			delete(out, mysqlKeyOf(t, mustJSON(t, c.key), key))
		}
	}
	return out
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// mysqlKeyOf is a row's key values as a JSON array, the way a delete's key encodes them.
func mysqlKeyOf(t *testing.T, row []byte, key []string) string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(row))
	dec.UseNumber()
	var fields map[string]any
	if err := dec.Decode(&fields); err != nil {
		t.Fatalf("decode %s: %v", row, err)
	}
	values := make([]any, len(key))
	for i, k := range key {
		values[i] = fields[k]
	}
	return string(mustJSON(t, values))
}

// mysqlRawRows keeps a full read's rows as MySQL encoded them.
type mysqlRawRows struct{ rows [][]byte }

func (r *mysqlRawRows) Write(map[string]any) error { return errors.New("mysql rows arrive as JSON") }

func (r *mysqlRawRows) WriteJSON(row []byte) error {
	r.rows = append(r.rows, slices.Clone(row))
	return nil
}

// mysqlFullRead reads table as a full sync does, by key.
func mysqlFullRead(t *testing.T, kind Kind, src Source, table string, key ...string) map[string]string {
	t.Helper()
	w := &mysqlRawRows{}
	if _, err := kind.Sync(context.Background(), src, Table{Name: table}, w); err != nil {
		t.Fatalf("full read of %s: %v", table, err)
	}
	out := map[string]string{}
	for _, row := range w.rows {
		out[mysqlKeyOf(t, row, key)] = string(row)
	}
	return out
}

// mysqlSource prepares settings for the test database's root user.
func mysqlSource(t *testing.T, kind Kind, settings map[string]any, connectorID string) Source {
	t.Helper()
	settings = maps.Clone(settings)
	settings["host"], settings["port"], settings["user"], settings["disable_tls"] = "127.0.0.1", 3307, "root", true
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := kind.Prepare(Source{Settings: raw, Secret: "helix"})
	if err != nil {
		t.Fatal(err)
	}
	return Source{Settings: prepared, Secret: "helix", ConnectorID: connectorID, Captures: everyCapture}
}

func TestMySQLCapture(t *testing.T) {
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mysql").(ChangeReader)
	capture := func(settings string, table string) Capture {
		return kind.Capture(Source{Settings: json.RawMessage(settings), Captures: everyCapture}, table)
	}

	// The binlog carries every table, so CDC follows each one, cursor column or not.
	t.Run("follows every table through the binlog when cdc is on", func(t *testing.T) {
		if got := capture(`{"cdc":{"enabled":true},"cursor_columns":{"orders":"updated_at"}}`, "customers"); got != CaptureLog {
			t.Fatalf("Capture = %s, want log", got)
		}
	})
	// Without CDC only a table whose application keeps a cursor column can be followed.
	t.Run("follows a table by its cursor column", func(t *testing.T) {
		settings := `{"cursor_columns":{"orders":"updated_at"}}`
		if got := capture(settings, "orders"); got != CaptureCursor {
			t.Fatalf("Capture(orders) = %s, want cursor", got)
		}
		if got := capture(settings, "customers"); got != CaptureFull {
			t.Fatalf("Capture(customers) = %s, want full", got)
		}
	})
	// A downgrade keeps the CDC setting, so the plan, not the settings, decides.
	t.Run("follows the cursor column when the plan leaves out the log", func(t *testing.T) {
		src := Source{Settings: json.RawMessage(`{"cdc":{"enabled":true},"cursor_columns":{"orders":"updated_at"}}`),
			Captures: []Capture{CaptureFull, CaptureCursor, CaptureEvents}}
		if got := kind.Capture(src, "orders"); got != CaptureCursor {
			t.Fatalf("Capture(orders) = %s, want cursor", got)
		}
		if got := kind.Capture(src, "customers"); got != CaptureFull {
			t.Fatalf("Capture(customers) = %s, want full", got)
		}
	})
}

// A full read's integer cursor starts from the cursor stored before it,
// one read behind as a followed read is, so a reconcile's next read isn't a
// second scan of every row; only what that bound can't hold reads them all.
func TestMySQLBehind(t *testing.T) {
	k := &mysqlKind{}
	// next is Start's cursor: orders by an integer id (behind nothing),
	// events by a time (the cutoff).
	next := `{"version":1,"tables":{"events":{"column":"at","after":"2026-12-09 10:00:00.000000"},"orders":{"column":"id","highest":"900"}}}`
	for _, tc := range []struct{ name, prev, want string }{
		{"a reconcile starts past the highest of the read before it",
			`{"tables":{"orders":{"column":"id","after":"700","highest":"800"}}}`,
			`{"version":1,"tables":{"events":{"column":"at","after":"2026-12-09 10:00:00.000000"},"orders":{"column":"id","after":"800","highest":"900"}}}`},
		{"a cursor whose table held no value keeps its bound",
			`{"tables":{"orders":{"column":"id","after":"800"}}}`,
			`{"version":1,"tables":{"events":{"column":"at","after":"2026-12-09 10:00:00.000000"},"orders":{"column":"id","after":"800","highest":"900"}}}`},
		{"a bound past the highest (a TRUNCATE) reads every row", `{"tables":{"orders":{"column":"id","highest":"18446744073709551615"}}}`, next},
		{"a changed column reads every row", `{"tables":{"orders":{"column":"seq","highest":"800"}}}`, next},
		{"a table new to the cursor reads every row", `{"tables":{"events":{"column":"at","after":"2026-12-08 10:00:00.000000"}}}`, next},
		{"a first full read reads every row", ``, next},
		{"a log cursor before it reads every row", `{"cdc":{"position":"p0"}}`, next},
		{"an unreadable bound reads every row", `{"tables":{"orders":{"column":"id","highest":"2026-12-08"}}}`, next},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var prev json.RawMessage
			if tc.prev != "" {
				prev = json.RawMessage(tc.prev)
			}
			if got := k.Behind(json.RawMessage(next), prev); string(got) != tc.want {
				t.Fatalf("Behind = %s, want %s", got, tc.want)
			}
		})
	}
	// A log cursor is not a cursor-column one: it is kept as it is.
	if log := `{"cdc":{"position":"p1"}}`; string(k.Behind(json.RawMessage(log), json.RawMessage(next))) != log {
		t.Fatal("Behind rewrote a log cursor")
	}
}

// MySQL writes a BIT into JSON as base64 of its bytes, so the reader asks for
// its value: true or false for a BIT(1), a number for a wider one.
func TestMySQLBitColumns(t *testing.T) {
	ctx := context.Background()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mysql")
	reader := kind.(ChangeReader)
	database := mysqlFixture(t)
	seedMySQL(t, database, `CREATE TABLE users (id INT PRIMARY KEY, active BIT(1), plain BIT, flags BIT(8), wide BIT(64), updated_at DATETIME(6) NOT NULL);
CREATE TABLE keyless (id INT, active BIT(1));
INSERT INTO users VALUES (1, b'1', b'1', b'101', ~0, '2026-01-01'), (2, b'0', b'0', b'0', 0, '2026-01-01'), (3, NULL, NULL, NULL, NULL, '2026-01-01');
INSERT INTO keyless VALUES (1, b'1'), (2, b'0');`)
	src := mysqlSource(t, kind, map[string]any{"database": database, "cursor_columns": map[string]string{"users": "updated_at"}}, "")
	users := Table{Name: "users", PrimaryKey: []string{"id"}}
	start, err := reader.Start(ctx, src, []Table{users})
	if err != nil {
		t.Fatal(err)
	}
	values := []string{"active", "plain", "flags", "wide"}
	for key, want := range map[string]string{"[1]": "[true,true,5,18446744073709551615]", "[2]": "[false,false,0,0]", "[3]": "[null,null,null,null]"} {
		if got := mysqlKeyOf(t, []byte(mysqlFullRead(t, kind, src, "users", "id")[key]), values); got != want {
			t.Errorf("users %s = %s, want %s", key, got, want)
		}
	}
	keyless := slices.Sorted(maps.Keys(mysqlFullRead(t, kind, src, "keyless", "id", "active")))
	if want := []string{"[1,true]", "[2,false]"}; !slices.Equal(keyless, want) {
		t.Errorf("keyless = %v, want %v", keyless, want)
	}
	seedMySQL(t, database, `UPDATE users SET active = b'0', updated_at = NOW(6) WHERE id = 1`)
	log := &mysqlChangeLog{}
	if _, err := reader.Changes(ctx, src, []Table{users}, start.Cursor, log); err != nil {
		t.Fatal(err)
	}
	if got, want := log.upserts(t, "users", "id")["[1]"], mysqlFullRead(t, kind, src, "users", "id")["[1]"]; got != want {
		t.Errorf("changed row = %s, full read has %s", got, want)
	}
}

// A cursor from before BIT columns were read as values follows rows that hold
// them as base64 text: each way of following reads the tables with one in
// full, once, and goes on following the others.
func TestMySQLCursorBeforeBitValues(t *testing.T) {
	ctx := context.Background()
	database := mysqlFixture(t)
	seedMySQL(t, database, `CREATE TABLE users (id INT PRIMARY KEY, active BIT(1), updated_at DATETIME(6) NOT NULL);
CREATE TABLE seats (taken BIT(1) PRIMARY KEY, updated_at DATETIME(6) NOT NULL);
CREATE TABLE plain (id INT PRIMARY KEY, flag TINYINT(1), updated_at DATETIME(6) NOT NULL);
INSERT INTO users VALUES (1, b'1', '2026-01-01');
INSERT INTO seats VALUES (b'1', '2026-01-01');
INSERT INTO plain VALUES (1, 1, '2026-01-01');`)
	// A change-following read of Vitess connects to the keyspace's primary by name.
	mysqlRoot(t, "CREATE DATABASE `"+database+"@primary`")
	t.Cleanup(func() { mysqlRoot(t, "DROP DATABASE `"+database+"@primary`") })
	tables := []Table{{Name: "users", PrimaryKey: []string{"id"}}, {Name: "seats", PrimaryKey: []string{"taken"}}, {Name: "plain", PrimaryKey: []string{"id"}}}
	cdc := map[string]any{"database": database, "cdc": map[string]any{"enabled": true}}
	for _, tc := range []struct {
		name     string
		settings map[string]any
		vtgate   func(DatabaseSettings) *vtgateTarget
	}{
		{"cursor column", map[string]any{"database": database,
			"cursor_columns": map[string]string{"users": "updated_at", "seats": "updated_at", "plain": "updated_at"}}, nil},
		{"binlog", cdc, nil},
		{"VStream", cdc, stillVTGate(t, database)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mysql").(*mysqlKind)
			k.vtgate = tc.vtgate
			src := mysqlSource(t, k, tc.settings, fmt.Sprintf("conn_%d", time.Now().UnixNano()))
			start, err := k.Start(ctx, src, tables)
			if err != nil {
				t.Fatal(err)
			}
			var old map[string]json.RawMessage
			if err := json.Unmarshal(start.Cursor, &old); err != nil {
				t.Fatal(err)
			}
			delete(old, "version")
			log := &mysqlChangeLog{}
			next, err := k.Changes(ctx, src, tables, mustJSON(t, old), log)
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(maps.Keys(log.resets)); !slices.Equal(got, []string{"seats", "users"}) {
				t.Fatalf("read in full = %v, want seats and users", log.resets)
			}
			if len(log.upserts(t, "users", "id")) != 0 {
				t.Fatal("wrote changes to a table it reads in full")
			}
			var status struct{ CDC mysqlCDCStatus }
			if err := json.Unmarshal(next, &status); err != nil || (tc.name != "cursor column") != strings.Contains(status.CDC.LastReset, "table users was read in full") {
				t.Fatalf("cursor = %s, want a log's status to say why users was read in full", next)
			}
			for _, cursor := range []json.RawMessage{next, start.Cursor} {
				log := &mysqlChangeLog{}
				if _, err := k.Changes(ctx, src, tables, cursor, log); err != nil {
					t.Fatal(err)
				}
				// A log read can't turn a BIT key into its row's: seats is always read in full.
				if len(log.resets) > 1 || len(log.resets) == 1 && log.resets["seats"] != "key type" {
					t.Fatalf("read in full again = %v from %s", log.resets, cursor)
				}
			}
		})
	}
}

func TestMySQLCursorColumns(t *testing.T) {
	ctx := context.Background()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mysql")
	reader := kind.(ChangeReader)
	events := Table{Name: "events", PrimaryKey: []string{"id"}}
	const eventsTable = `CREATE TABLE events (id INT PRIMARY KEY, name VARCHAR(50), amount DECIMAL(10,2),
  version BIGINT UNSIGNED NOT NULL, updated_at DATETIME(6) NOT NULL);
INSERT INTO events VALUES (1, 'first', 1.00, 1, NOW(6) - INTERVAL 1 DAY), (2, 'second', 2.00, 2, NOW(6) - INTERVAL 1 DAY);`

	// The merge compares rows by their bytes, so a changed row must arrive exactly as a full read encodes it.
	t.Run("reads rows past a time cursor as a full read encodes them", func(t *testing.T) {
		database := mysqlFixture(t)
		seedMySQL(t, database, eventsTable)
		src := mysqlSource(t, kind, map[string]any{"database": database, "cursor_columns": map[string]string{"events": "updated_at"}}, "")
		start, err := reader.Start(ctx, src, []Table{events})
		if err != nil {
			t.Fatal(err)
		}
		seedMySQL(t, database, `UPDATE events SET name = 'renamed', updated_at = NOW(6) WHERE id = 1;
INSERT INTO events VALUES (3, 'third', 3.50, 3, NOW(6));`)
		log := &mysqlChangeLog{}
		if _, err := reader.Changes(ctx, src, []Table{events}, start.Cursor, log); err != nil {
			t.Fatal(err)
		}
		full := mysqlFullRead(t, kind, src, "events", "id")
		got := log.upserts(t, "events", "id")
		if !slices.Equal(slices.Sorted(maps.Keys(got)), []string{"[1]", "[3]"}) {
			t.Fatalf("upserted keys = %v, want [1] and [3]", slices.Sorted(maps.Keys(got)))
		}
		for key, row := range got {
			if row != full[key] {
				t.Fatalf("upsert %s = %s, full read has %s", key, row, full[key])
			}
		}
	})
	// A version or sequence column moves only forward, so the cursor is the
	// highest value read, one read behind: the read after a full read reads
	// every row once, the next the last read's rows again, and the one
	// after that nothing.
	t.Run("reads rows above an integer cursor", func(t *testing.T) {
		database := mysqlFixture(t)
		seedMySQL(t, database, eventsTable)
		src := mysqlSource(t, kind, map[string]any{"database": database, "cursor_columns": map[string]string{"events": "version"}}, "")
		start, err := reader.Start(ctx, src, []Table{events})
		if err != nil {
			t.Fatal(err)
		}
		seedMySQL(t, database, `UPDATE events SET name = 'bumped', version = 18446744073709551000 WHERE id = 2`)
		log := &mysqlChangeLog{}
		next, err := reader.Changes(ctx, src, []Table{events}, start.Cursor, log)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Sorted(maps.Keys(log.upserts(t, "events", "id"))); !slices.Equal(got, []string{"[1]", "[2]"}) {
			t.Fatalf("upserted keys = %v, want every row once after the full read", got)
		}
		// A table the sync then reads in full is asked nothing, and its next read
		// starts where this one's does.
		if got := nextReadInFull(t, reader, src, []Table{events}, start.Cursor); got != string(next) {
			t.Fatalf("read in full: next = %s, want %s", got, next)
		}
		again := &mysqlChangeLog{}
		next, err = reader.Changes(ctx, src, []Table{events}, next, again)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Sorted(maps.Keys(again.upserts(t, "events", "id"))); !slices.Equal(got, []string{"[2]"}) {
			t.Fatalf("the read after upserted keys %v, want the last read's [2] again", got)
		}
		idle := &mysqlChangeLog{}
		if _, err := reader.Changes(ctx, src, []Table{events}, next, idle); err != nil {
			t.Fatal(err)
		}
		if len(idle.changes) != 0 {
			t.Fatalf("a read past the highest version of the last two wrote %d changes", len(idle.changes))
		}
	})
	// InnoDB takes an AUTO_INCREMENT value at insert, not at commit: a row
	// whose transaction commits after a higher id's is read by the next read.
	t.Run("reads a row committed after a higher id", func(t *testing.T) {
		database := mysqlFixture(t)
		seedMySQL(t, database, `CREATE TABLE ledger (id BIGINT AUTO_INCREMENT PRIMARY KEY, note VARCHAR(50));
INSERT INTO ledger (note) VALUES ('first')`)
		ledger := Table{Name: "ledger", PrimaryKey: []string{"id"}}
		src := mysqlSource(t, kind, map[string]any{"database": database, "cursor_columns": map[string]string{"ledger": "id"}}, "")
		start, err := reader.Start(ctx, src, []Table{ledger})
		if err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("mysql", "root:helix@tcp("+testMySQLAddr+")/"+database)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		late, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = late.Rollback() }()
		if _, err := late.ExecContext(ctx, "INSERT INTO ledger (note) VALUES ('late')"); err != nil {
			t.Fatal(err)
		}
		seedMySQL(t, database, `INSERT INTO ledger (note) VALUES ('early')`)
		log := &mysqlChangeLog{}
		next, err := reader.Changes(ctx, src, []Table{ledger}, start.Cursor, log)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Sorted(maps.Keys(log.upserts(t, "ledger", "id"))); !slices.Equal(got, []string{"[1]", "[3]"}) {
			t.Fatalf("upserted keys = %v, want [1] and [3], the committed rows", got)
		}
		if err := late.Commit(); err != nil {
			t.Fatal(err)
		}
		log = &mysqlChangeLog{}
		if _, err := reader.Changes(ctx, src, []Table{ledger}, next, log); err != nil {
			t.Fatal(err)
		}
		if got := log.upserts(t, "ledger", "id"); !strings.Contains(got["[2]"], `"late"`) {
			t.Fatalf("upserts = %v, want [2], the row committed after [3]", got)
		}
	})
	// A full read's snapshot misses a row whose transaction is open while
	// a higher id commits: the read after it reads every row, so the row
	// is read once it commits.
	t.Run("reads a row its full read missed", func(t *testing.T) {
		database := mysqlFixture(t)
		seedMySQL(t, database, `CREATE TABLE ledger (id BIGINT AUTO_INCREMENT PRIMARY KEY, note VARCHAR(50));
INSERT INTO ledger (note) VALUES ('first')`)
		ledger := Table{Name: "ledger", PrimaryKey: []string{"id"}}
		src := mysqlSource(t, kind, map[string]any{"database": database, "cursor_columns": map[string]string{"ledger": "id"}}, "")
		db, err := sql.Open("mysql", "root:helix@tcp("+testMySQLAddr+")/"+database)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		late, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = late.Rollback() }()
		if _, err := late.ExecContext(ctx, "INSERT INTO ledger (note) VALUES ('late')"); err != nil {
			t.Fatal(err)
		}
		seedMySQL(t, database, `INSERT INTO ledger (note) VALUES ('early')`)
		start, err := reader.Start(ctx, src, []Table{ledger})
		if err != nil {
			t.Fatal(err)
		}
		if full := mysqlFullRead(t, kind, src, "ledger", "id"); len(full) != 2 {
			t.Fatalf("full read = %v, want [1] and [3]", full)
		}
		if err := late.Commit(); err != nil {
			t.Fatal(err)
		}
		log := &mysqlChangeLog{}
		if _, err := reader.Changes(ctx, src, []Table{ledger}, start.Cursor, log); err != nil {
			t.Fatal(err)
		}
		if got := log.upserts(t, "ledger", "id"); !strings.Contains(got["[2]"], `"late"`) {
			t.Fatalf("upserts = %v, want [2], the row the full read missed", got)
		}
	})
	// The old cursor holds another column's values, which say nothing about the new one.
	t.Run("reads a table in full when its cursor column changed", func(t *testing.T) {
		database := mysqlFixture(t)
		seedMySQL(t, database, eventsTable)
		before := mysqlSource(t, kind, map[string]any{"database": database, "cursor_columns": map[string]string{"events": "version"}}, "")
		start, err := reader.Start(ctx, before, []Table{events})
		if err != nil {
			t.Fatal(err)
		}
		after := mysqlSource(t, kind, map[string]any{"database": database, "cursor_columns": map[string]string{"events": "updated_at"}}, "")
		log := &mysqlChangeLog{}
		if _, err := reader.Changes(ctx, after, []Table{events}, start.Cursor, log); err != nil {
			t.Fatal(err)
		}
		if _, ok := log.resets["events"]; !ok || len(log.changes) != 0 {
			t.Fatalf("resets = %v, changes = %d; want events read in full", log.resets, len(log.changes))
		}
	})
	// A change merges into the snapshot by key; without one the table can only be read whole.
	t.Run("reads a keyless table in full", func(t *testing.T) {
		database := mysqlFixture(t)
		seedMySQL(t, database, `CREATE TABLE audit (body TEXT, at DATETIME(6) NOT NULL)`)
		src := mysqlSource(t, kind, map[string]any{"database": database, "cursor_columns": map[string]string{"audit": "at"}}, "")
		audit := Table{Name: "audit"}
		start, err := reader.Start(ctx, src, []Table{audit})
		if err != nil {
			t.Fatal(err)
		}
		log := &mysqlChangeLog{}
		if _, err := reader.Changes(ctx, src, []Table{audit}, start.Cursor, log); err != nil {
			t.Fatal(err)
		}
		if _, ok := log.resets["audit"]; !ok {
			t.Fatalf("resets = %v, want audit read in full", log.resets)
		}
	})
	// Test checks the column, so a typo or a text column fails at setup rather than at the first sync.
	for _, column := range []string{"email", "updated_at"} {
		t.Run("rejects cursor column "+column, func(t *testing.T) {
			settings := map[string]any{"host": "127.0.0.1", "port": 3307, "database": mysqlFixture(t), "user": "root", "disable_tls": true,
				"cursor_columns": map[string]string{"customers": column}}
			_, err := discoverDatabase(t, kind, settings, "helix")
			var invalidErr *InvalidError
			if !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, column) {
				t.Fatalf("Discover error = %v, want the column named", err)
			}
		})
	}
	// Without an index each change read scans the table, so Test shows the DDL that adds one.
	t.Run("warns of a cursor column no index starts with", func(t *testing.T) {
		database := mysqlFixture(t)
		seedMySQL(t, database, eventsTable)
		settings := map[string]any{"host": "127.0.0.1", "port": 3307, "database": database, "user": "root", "disable_tls": true,
			"cursor_columns": map[string]string{"events": "updated_at"}}
		d, err := discoverDatabase(t, kind, settings, "helix")
		if err != nil || len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "events.updated_at") {
			t.Fatalf("Discover = (%v, %v), want one warning naming events.updated_at", d.Warnings, err)
		}
		seedMySQL(t, database, d.Warnings[0][strings.Index(d.Warnings[0], "CREATE INDEX"):])
		if d, err = discoverDatabase(t, kind, settings, "helix"); err != nil || len(d.Warnings) != 0 {
			t.Fatalf("Discover after the suggested index = (%v, %v), want no warnings", d.Warnings, err)
		}
	})
}
