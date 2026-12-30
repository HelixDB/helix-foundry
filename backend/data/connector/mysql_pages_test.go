package connector

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// smallPages pages every read of the test by size rows.
func smallPages(t *testing.T, size int) {
	t.Helper()
	old := mysqlPageRows
	mysqlPageRows = size
	t.Cleanup(func() { mysqlPageRows = old })
}

// capped refuses any page asking for more than limit rows as Vitess refuses
// a result over its message cap, and counts the queries it passes on.
type capped struct {
	q     queryer
	limit int
	// refuse refuses this many queries first, whatever their size.
	refuse atomic.Int64
	// unpaged refuses every read of rows without a LIMIT, as Vitess refuses
	// a large one.
	unpaged bool
	queries atomic.Int64
	limits  []int
}

var limitRE = regexp.MustCompile(`LIMIT (\d+)$`)

func (c *capped) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if c.refuse.Add(-1) >= 0 || c.unpaged && strings.Contains(query, "JSON_OBJECT(") && !limitRE.MatchString(query) {
		return nil, errors.New("rpc error: code = ResourceExhausted desc = grpc: trying to send message larger than max (74385488 vs. 67108864)")
	}
	if m := limitRE.FindStringSubmatch(query); m != nil {
		n, _ := strconv.Atoi(m[1])
		c.limits = append(c.limits, n)
		if n > c.limit {
			return nil, errors.New("target: prod.-.primary: vttablet: rpc error: code = ResourceExhausted desc = grpc: trying to send message larger than max (74385488 vs. 67108864)")
		}
	}
	if strings.Contains(query, " IN (") && strings.Count(query, "?") > c.limit {
		return nil, errors.New("rpc error: code = ResourceExhausted desc = grpc: trying to send message larger than max (74385488 vs. 67108864)")
	}
	c.queries.Add(1)
	return c.q.QueryContext(ctx, query, args...)
}

// mysqlOneRead reads table as one query, as the reader did before it paged.
func mysqlOneRead(t *testing.T, database, table string, key ...string) map[string]string {
	t.Helper()
	db, err := sql.Open("mysql", "root:helix@tcp("+testMySQLAddr+")/"+database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	columns, err := mysqlColumnsOf(context.Background(), db, database, []string{table})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	if err := sqlRows(context.Background(), db, mysqlRowSelect(table, columns[table]), nil, func(r *sql.Rows) error {
		var row []byte
		if err := r.Scan(&row); err != nil {
			return err
		}
		out[mysqlKeyOf(t, row, key)] = string(row)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// mysqlPagedRead reads table through the kind's full read, failing on a row read twice.
func mysqlPagedRead(t *testing.T, kind Kind, src Source, table string, key ...string) map[string]string {
	t.Helper()
	w := &mysqlRawRows{}
	if _, err := kind.Sync(context.Background(), src, Table{Name: table}, w); err != nil {
		t.Fatalf("full read of %s: %v", table, err)
	}
	out := map[string]string{}
	for _, row := range w.rows {
		k := mysqlKeyOf(t, row, key)
		if _, twice := out[k]; twice {
			t.Fatalf("full read of %s handed on %s twice", table, k)
		}
		out[k] = string(row)
	}
	return out
}

func TestMySQLPagedFullRead(t *testing.T) {
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mysql")
	smallPages(t, 4)

	// Every key type that pages must come back whole, each row once, with the
	// bytes one unpaged read gives: the merge compares rows by their bytes.
	cases := []struct {
		name, table string
		key         []string
	}{
		{"composite integer and string key", `CREATE TABLE t (tenant INT NOT NULL, name VARCHAR(20) NOT NULL, v TEXT, PRIMARY KEY (tenant, name));
INSERT INTO t SELECT n % 3, CONCAT('n', n), REPEAT('x', n) FROM (` + mysqlNumbers(25) + `) s;`, []string{"tenant", "name"}},
		{"unsigned bigint key at both ends of its range", `CREATE TABLE t (id BIGINT UNSIGNED PRIMARY KEY, v INT);
INSERT INTO t VALUES (0, 1), (1, 2), (9223372036854775807, 3), (9223372036854775808, 4), (18446744073709551614, 5), (18446744073709551615, 6);`, []string{"id"}},
		{"signed key with negatives", `CREATE TABLE t (id BIGINT PRIMARY KEY, v INT);
INSERT INTO t SELECT n - 12, n FROM (` + mysqlNumbers(25) + `) s;`, []string{"id"}},
		{"binary key with trailing zero bytes", `CREATE TABLE t (id BINARY(4) PRIMARY KEY, v INT);
INSERT INTO t VALUES (0x00000000, 1), (0x01000000, 2), (0x02, 3), (0xff000000, 4), (0xffffffff, 5), (0x7f7f0000, 6);`, []string{"id"}},
		{"case-insensitive string key", `CREATE TABLE t (id VARCHAR(10) COLLATE utf8mb4_0900_ai_ci PRIMARY KEY, v INT);
INSERT INTO t VALUES ('a', 1), ('B', 2), ('c', 3), ('D', 4), ('é', 5), ('f ', 6), ('Z', 7);`, []string{"id"}},
		{"timestamp key, read in one query", `CREATE TABLE t (at TIMESTAMP(6) PRIMARY KEY, v INT);
INSERT INTO t SELECT TIMESTAMP('2026-01-01 00:00:00') + INTERVAL n SECOND, n FROM (` + mysqlNumbers(9) + `) s;`, []string{"at"}},
		{"datetime key", `CREATE TABLE t (at DATETIME(6) PRIMARY KEY, v INT);
INSERT INTO t SELECT TIMESTAMP('2026-01-01 00:00:00') + INTERVAL n MICROSECOND, n FROM (` + mysqlNumbers(13) + `) s;`, []string{"at"}},
		{"unique NOT NULL index when there is no primary key", `CREATE TABLE t (code VARCHAR(10) NOT NULL, v INT, UNIQUE KEY (code));
INSERT INTO t SELECT CONCAT('c', n), n FROM (` + mysqlNumbers(11) + `) s;`, []string{"code"}},
		{"no unique key, read in one query", `CREATE TABLE t (v INT, w INT);
INSERT INTO t SELECT n, n FROM (` + mysqlNumbers(11) + `) s;`, []string{"v"}},
		{"decimal key, read in one query", `CREATE TABLE t (id DECIMAL(30,10) PRIMARY KEY, v INT);
INSERT INTO t SELECT n / 7, n FROM (` + mysqlNumbers(11) + `) s;`, []string{"id"}},
		{"empty table", `CREATE TABLE t (id INT PRIMARY KEY);`, []string{"id"}},
		{"exactly one page", `CREATE TABLE t (id INT PRIMARY KEY);
INSERT INTO t VALUES (1), (2), (3), (4);`, []string{"id"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			database := mysqlFixture(t)
			seedMySQL(t, database, c.table)
			src := mysqlSource(t, kind, map[string]any{"database": database}, "")
			got, want := mysqlPagedRead(t, kind, src, "t", c.key...), mysqlOneRead(t, database, "t", c.key...)
			if !maps.Equal(got, want) {
				t.Fatalf("paged read = %v\nwant %v", got, want)
			}
		})
	}

	t.Run("refuses a table the database lacks", func(t *testing.T) {
		database := mysqlFixture(t)
		src := mysqlSource(t, kind, map[string]any{"database": database}, "")
		if _, err := kind.Sync(context.Background(), src, Table{Name: "missing"}, &mysqlRawRows{}); err == nil || !strings.Contains(err.Error(), "not in this database") {
			t.Fatalf("err = %v, want the table refused", err)
		}
	})
}

// mysqlNumbers is a derived table of n rows numbered 1 to n.
func mysqlNumbers(n int) string {
	return "WITH RECURSIVE s (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM s WHERE n < " + strconv.Itoa(n) + ") SELECT n FROM s"
}

func TestMySQLPageKey(t *testing.T) {
	ctx := context.Background()
	database := mysqlFixture(t)
	seedMySQL(t, database, `
CREATE TABLE primary_and_unique (id INT PRIMARY KEY, code VARCHAR(10) NOT NULL UNIQUE);
CREATE TABLE nullable_unique (code VARCHAR(10) NULL UNIQUE, other INT NOT NULL, UNIQUE KEY z_other (other));
CREATE TABLE prefix_unique (body VARCHAR(100) NOT NULL, UNIQUE KEY (body(10)));
CREATE TABLE decimal_primary (id DECIMAL(10,2) PRIMARY KEY, code CHAR(3) NOT NULL UNIQUE);
CREATE TABLE functional_unique (v INT NOT NULL, UNIQUE KEY ((v + 1)));
CREATE TABLE timestamp_primary (at TIMESTAMP PRIMARY KEY);`)
	db, err := sql.Open("mysql", "root:helix@tcp("+testMySQLAddr+")/"+database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	keyOf := func(table string) []string {
		columns, err := mysqlColumnsOf(ctx, db, database, []string{table})
		if err != nil {
			t.Fatal(err)
		}
		key, err := mysqlPageKey(ctx, db, database, table, columns[table])
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, c := range key {
			names = append(names, c.Name)
		}
		return names
	}
	for table, want := range map[string][]string{
		"primary_and_unique": {"id"},
		"nullable_unique":    {"other"},
		"prefix_unique":      nil,
		"decimal_primary":    {"code"},
		"functional_unique":  nil,
		"timestamp_primary":  nil,
		"notes":              nil,
	} {
		if got := keyOf(table); !slices.Equal(got, want) {
			t.Errorf("page key of %s = %v, want %v", table, got, want)
		}
	}
}

func TestMySQLPagesTooLarge(t *testing.T) {
	ctx := context.Background()
	database := mysqlFixture(t)
	seedMySQL(t, database, `INSERT INTO customers SELECT n, CONCAT(n, '@example.com') FROM (`+mysqlNumbers(40)+`) s;`)
	db, err := sql.Open("mysql", "root:helix@tcp("+testMySQLAddr+")/"+database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	key := []mysqlColumn{{Name: "id", DataType: "int"}}
	read := func(q queryer) ([]string, error) {
		var keys []string
		err := mysqlPages(ctx, q, "customers", []mysqlColumn{{Name: "id"}, {Name: "email"}}, key, "", nil, func(row []byte) error {
			keys = append(keys, mysqlKeyOf(t, row, []string{"id"}))
			return nil
		})
		return keys, err
	}

	// The prod failure: a page over Vitess's 64 MiB cap is read again smaller, from where it was refused.
	t.Run("halves a page Vitess refuses as too large", func(t *testing.T) {
		smallPages(t, 16)
		keys, err := read(&capped{q: db, limit: 3})
		if err != nil {
			t.Fatal(err)
		}
		if len(keys) != 40 || len(slices.Compact(slices.Clone(keys))) != 40 {
			t.Fatalf("read %d keys (%d distinct), want each of 40 once", len(keys), len(slices.Compact(slices.Clone(keys))))
		}
	})
	// One large page halves only itself: the pages after it grow back.
	t.Run("grows the page back after a refusal", func(t *testing.T) {
		smallPages(t, 8)
		q := &capped{q: db, limit: 1 << 30}
		q.refuse.Store(1)
		keys, err := read(q)
		if err != nil || len(keys) != 40 {
			t.Fatalf("read %d keys, err %v", len(keys), err)
		}
		if !slices.Equal(q.limits[:3], []int{4, 8, 8}) {
			t.Fatalf("page sizes = %v, want 4 after the refusal, then 8 again", q.limits)
		}
	})
	t.Run("fails when one row alone is too large", func(t *testing.T) {
		smallPages(t, 16)
		if _, err := read(&capped{q: db, limit: 0}); !mysqlTooLarge(err) {
			t.Fatalf("err = %v, want the too-large refusal", err)
		}
	})
	t.Run("filters with where and its arguments", func(t *testing.T) {
		smallPages(t, 3)
		var keys []string
		err := mysqlPages(ctx, db, "customers", key, key, "`id` % ? = 0", []any{5}, func(row []byte) error {
			keys = append(keys, mysqlKeyOf(t, row, []string{"id"}))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"[5]", "[10]", "[15]", "[20]", "[25]", "[30]", "[35]", "[40]"}; !slices.Equal(keys, want) {
			t.Fatalf("keys = %v, want %v", keys, want)
		}
	})
	t.Run("stops at the writer's error", func(t *testing.T) {
		smallPages(t, 3)
		stop := errors.New("writer full")
		if err := mysqlPages(ctx, db, "customers", key, key, "", nil, func([]byte) error { return stop }); !errors.Is(err, stop) {
			t.Fatalf("err = %v, want the writer's", err)
		}
	})
	t.Run("refuses a read without a key", func(t *testing.T) {
		if err := mysqlPages(ctx, db, "customers", key, nil, "", nil, func([]byte) error { return nil }); err == nil {
			t.Fatal("paged a read without a key")
		}
	})
}

func TestMySQLTooLarge(t *testing.T) {
	for msg, want := range map[string]bool{
		"vttablet: rpc error: code = ResourceExhausted desc = grpc: trying to send message larger than max (74385488 vs. 67108864)": true,
		"Row count exceeded 100000":                           true,
		"Got a packet bigger than 'max_allowed_packet' bytes": true,
		"connection refused":                                  false,
	} {
		if got := mysqlTooLarge(errors.New(msg)); got != want {
			t.Errorf("mysqlTooLarge(%q) = %v, want %v", msg, got, want)
		}
	}
	if mysqlTooLarge(nil) {
		t.Error("mysqlTooLarge(nil) = true")
	}
}

// A cursor read streams as MySQL sends it; where Vitess refuses the whole
// result as too large it pages by the cursor column, then the key: rows that
// share a cursor value straddle pages, and every one must still arrive.
func TestMySQLPagedCursorRead(t *testing.T) {
	ctx := context.Background()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mysql")
	reader := kind.(ChangeReader)
	smallPages(t, 3)
	const events = `CREATE TABLE events (id INT PRIMARY KEY, name VARCHAR(50), version BIGINT UNSIGNED NOT NULL,
  updated_at DATETIME(6) NOT NULL);
INSERT INTO events SELECT n, CONCAT('e', n), n, NOW(6) - INTERVAL 1 DAY FROM (`
	// An integer cursor's Start is behind nothing (a row whose transaction
	// commits after it may hold a lower value), so the read after it reads
	// every row once; the syncer narrows that to one read behind where a
	// cursor came before (BehindReader).
	for _, c := range []struct {
		name, column, update string
		want                 int
	}{
		{"time cursor with ties", "updated_at", "UPDATE events SET name = CONCAT(name, '!'), updated_at = TIMESTAMP(NOW(6)) WHERE id <= 20", 20},
		{"integer cursor", "version", "UPDATE events SET name = CONCAT(name, '!'), version = version + 100 WHERE id <= 20", 30},
	} {
		t.Run(c.name, func(t *testing.T) {
			database := mysqlFixture(t)
			seedMySQL(t, database, events+mysqlNumbers(30)+`) s;`)
			table := Table{Name: "events", PrimaryKey: []string{"id"}}
			src := mysqlSource(t, kind, map[string]any{"database": database, "cursor_columns": map[string]string{"events": c.column}}, "")
			start, err := reader.Start(ctx, src, []Table{table})
			if err != nil {
				t.Fatal(err)
			}
			seedMySQL(t, database, c.update)
			full := func(log *mysqlChangeLog) {
				t.Helper()
				got := log.upserts(t, "events", "id")
				if len(got) != c.want || len(log.changes) != c.want {
					t.Fatalf("upserted %d keys in %d changes, want each of %d once", len(got), len(log.changes), c.want)
				}
				rows := mysqlFullRead(t, kind, src, "events", "id")
				for key, row := range got {
					if row != rows[key] {
						t.Fatalf("upsert %s = %s, full read has %s", key, row, rows[key])
					}
				}
			}
			// MySQL streams the read whole.
			streamed := &mysqlChangeLog{}
			if _, err := reader.Changes(ctx, src, []Table{table}, start.Cursor, streamed); err != nil {
				t.Fatal(err)
			}
			full(streamed)

			// Vitess refuses it: the read pages.
			db, err := sql.Open("mysql", "root:helix@tcp("+testMySQLAddr+")/"+database)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			columns, err := mysqlColumnsOf(ctx, db, database, []string{"events"})
			if err != nil {
				t.Fatal(err)
			}
			var cursor mysqlColumn
			for _, col := range columns["events"] {
				if col.Name == c.column {
					cursor = col
				}
			}
			var prev mysqlCursors
			if err := json.Unmarshal(start.Cursor, &prev); err != nil {
				t.Fatal(err)
			}
			q := &capped{q: db, limit: 3, unpaged: true}
			paged := &mysqlChangeLog{}
			if err := mysqlReadPastCursor(ctx, q, database, "events", columns["events"], cursor, mysqlCursorKind(cursor.DataType),
				prev.Tables["events"].After, paged); err != nil {
				t.Fatal(err)
			}
			full(paged)
			if q.queries.Load() < 7 {
				t.Fatalf("ran %d queries, want the rows paged 3 at a time", q.queries.Load())
			}
		})
	}
}

// A key that can't page (a DECIMAL) leaves the cursor read as one query.
func TestMySQLCursorReadWithoutPageKey(t *testing.T) {
	ctx := context.Background()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mysql")
	reader := kind.(ChangeReader)
	smallPages(t, 2)
	database := mysqlFixture(t)
	seedMySQL(t, database, `CREATE TABLE prices (id DECIMAL(10,2) PRIMARY KEY, version INT NOT NULL);
INSERT INTO prices SELECT n / 4, n FROM (`+mysqlNumbers(9)+`) s;`)
	prices := Table{Name: "prices", PrimaryKey: []string{"id"}}
	src := mysqlSource(t, kind, map[string]any{"database": database, "cursor_columns": map[string]string{"prices": "version"}}, "")
	start, err := reader.Start(ctx, src, []Table{prices})
	if err != nil {
		t.Fatal(err)
	}
	seedMySQL(t, database, "UPDATE prices SET version = version + 100")
	log := &mysqlChangeLog{}
	if _, err := reader.Changes(ctx, src, []Table{prices}, start.Cursor, log); err != nil {
		t.Fatal(err)
	}
	if len(log.changes) != 9 {
		t.Fatalf("upserted %d rows, want all 9 once", len(log.changes))
	}

	// Without a key to page by, a read Vitess refuses stays refused.
	db, err := sql.Open("mysql", "root:helix@tcp("+testMySQLAddr+")/"+database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	columns, err := mysqlColumnsOf(ctx, db, database, []string{"prices"})
	if err != nil {
		t.Fatal(err)
	}
	err = mysqlReadPastCursor(ctx, &capped{q: db, limit: 1000, unpaged: true}, database, "prices", columns["prices"], columns["prices"][1],
		mysqlCursorInt, "0", &mysqlChangeLog{})
	if !mysqlTooLarge(err) {
		t.Fatalf("err = %v, want the refusal", err)
	}
}

// The binlog reader fetches changed keys in chunks; a chunk Vitess refuses
// as too large is fetched in halves, and keys it no longer finds are deletes.
func TestMySQLFetchHalvesTooLarge(t *testing.T) {
	ctx := context.Background()
	database := mysqlFixture(t)
	seedMySQL(t, database, `INSERT INTO customers SELECT n, CONCAT(n, '@example.com') FROM (`+mysqlNumbers(9)+`) s;`)
	db, err := sql.Open("mysql", "root:helix@tcp("+testMySQLAddr+")/"+database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	columns, err := mysqlColumnsOf(ctx, db, database, []string{"customers"})
	if err != nil {
		t.Fatal(err)
	}
	log := &mysqlChangeLog{}
	f := &mysqlFollowed{name: "customers", columns: columns["customers"], key: columns["customers"][:1], pending: map[string]mysqlChangedKey{}}
	for id := int64(1); id <= 12; id++ { // 10 to 12 are gone: deletes
		f.pending["["+strconv.FormatInt(id, 10)+"]"] = mysqlChangedKey{args: []any{id}, key: map[string]any{"id": id}}
	}
	r := &mysqlBinlogRead{db: &capped{q: db, limit: 2}, database: database, w: log, tables: map[string]*mysqlFollowed{"customers": f}}
	if err := r.flush(ctx, f); err != nil {
		t.Fatal(err)
	}
	if got := log.upserts(t, "customers", "id"); len(got) != 9 {
		t.Fatalf("upserted %v, want the 9 rows still there", slices.Sorted(maps.Keys(got)))
	}
	if got := log.deletes(t, "customers", "id"); len(got) != 3 {
		t.Fatalf("deleted %v, want the 3 keys gone", got)
	}
}
