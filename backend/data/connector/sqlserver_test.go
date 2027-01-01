package connector

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
)

// The SQL Server tests read the server compose.test.yaml runs, at the
// address HELIX_TEST_SQLSERVER names (127.0.0.1:1434), and skip without it.
const sqlserverTestPassword = "Helix-test-1"

// sqlserverFixture creates a database for one test and returns the address
// of its server and the database's name; seed fills it, as sa.
func sqlserverFixture(t *testing.T) (addr, database string) {
	t.Helper()
	addr = os.Getenv("HELIX_TEST_SQLSERVER")
	if addr == "" {
		t.Skip("HELIX_TEST_SQLSERVER is not set (compose.test.yaml's sqlserver: 127.0.0.1:1434)")
	}
	master := sqlserverAdmin(t, addr, "master")
	database = fmt.Sprintf("connector_test_%d", time.Now().UnixNano())
	if _, err := master.Exec("CREATE DATABASE " + database); err != nil {
		t.Fatalf("create test database (is compose.test.yaml's sqlserver up?): %v", err)
	}
	t.Cleanup(func() {
		_, _ = master.Exec("ALTER DATABASE " + database + " SET SINGLE_USER WITH ROLLBACK IMMEDIATE")
		_, _ = master.Exec("DROP DATABASE " + database)
	})
	return addr, database
}

func sqlserverAdmin(t *testing.T, addr, database string) *sql.DB {
	t.Helper()
	dsn := url.URL{Scheme: "sqlserver", User: url.UserPassword("sa", sqlserverTestPassword), Host: addr,
		RawQuery: url.Values{"database": {database}, "encrypt": {"disable"}}.Encode()}
	db, err := sql.Open("sqlserver", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// seedSQLServer runs each batch in the database as sa.
func seedSQLServer(t *testing.T, addr, database string, batches ...string) {
	t.Helper()
	db := sqlserverAdmin(t, addr, database)
	for _, batch := range batches {
		if _, err := db.Exec(batch); err != nil {
			t.Fatalf("%s: %v", batch, err)
		}
	}
}

// sqlserverSource prepares settings for the test server, as sa unless they name a user.
func sqlserverSource(t *testing.T, kind Kind, addr string, settings map[string]any) Source {
	t.Helper()
	host, port, _ := strings.Cut(addr, ":")
	settings = maps.Clone(settings)
	settings["host"], settings["port"] = host, json.Number(port)
	if _, ok := settings["disable_tls"]; !ok {
		settings["disable_tls"] = true
	}
	password := sqlserverTestPassword
	if _, ok := settings["user"]; !ok {
		settings["user"] = "sa"
	}
	if p, ok := settings["password"]; ok {
		password = p.(string)
		delete(settings, "password")
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := kind.Prepare(Source{Settings: raw, Secret: password})
	if err != nil {
		t.Fatal(err)
	}
	return Source{Settings: prepared, Secret: password, Captures: everyCapture}
}

func sqlserverKindOf(t *testing.T) Kind {
	return kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "sqlserver")
}

const sqlserverCustomersAndOrders = `
CREATE TABLE customers (id INT PRIMARY KEY, email NVARCHAR(200) NOT NULL);
CREATE TABLE orders (id INT PRIMARY KEY, customer_id INT NULL REFERENCES customers (id), total DECIMAL(10,2));
CREATE TABLE notes (body NVARCHAR(MAX));
INSERT INTO customers VALUES (1, N'a@x'), (2, N'b@x');
INSERT INTO orders VALUES (1, 1, 5.10), (2, 2, 7.00), (3, 1, 9.99);`

func TestSQLServerConnector(t *testing.T) {
	ctx := context.Background()
	kind := sqlserverKindOf(t)

	t.Run("reports tables, keys, columns and row estimates", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		seedSQLServer(t, addr, database, sqlserverCustomersAndOrders)
		src := sqlserverSource(t, kind, addr, map[string]any{"database": database})
		d, err := kind.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		assertCustomersAndOrders(t, d)
		if orders := findTable(t, d, "orders"); orders.EstimatedRows == nil || *orders.EstimatedRows != 3 {
			t.Fatalf("orders estimate = %v", orders.EstimatedRows)
		}
		if len(d.Unavailable) != 0 || len(d.Warnings) != 0 {
			t.Fatalf("unavailable = %v, warnings = %v", d.Unavailable, d.Warnings)
		}
	})

	// A composite key, two keys into one table and a key into another schema
	// each come whole under their names. A key added WITH NOCHECK holds
	// nothing of the rows already there, a filtered unique index covers some
	// rows only, and an index's included columns are no part of its key.
	t.Run("reports each key whole, keys into other schemas and unique keys", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		seedSQLServer(t, addr, database, "CREATE SCHEMA billing", "CREATE TABLE billing.accounts (id INT PRIMARY KEY)",
			sqlserverCustomersAndOrders, fmt.Sprintf(declaredKeysTables, "billing"),
			`ALTER TABLE shipments WITH NOCHECK ADD CONSTRAINT shipments_unchecked_fk FOREIGN KEY (billed_to) REFERENCES customers (id);
CREATE UNIQUE INDEX regions_code_named ON regions (code) WHERE name IS NOT NULL;
CREATE UNIQUE INDEX regions_name_covering ON regions (name) INCLUDE (code);`)
		d, err := kind.Discover(ctx, sqlserverSource(t, kind, addr, map[string]any{"database": database}))
		if err != nil {
			t.Fatal(err)
		}
		assertDeclaredKeys(t, d, "billing")
	})

	t.Run("reads another schema", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		seedSQLServer(t, addr, database, "CREATE SCHEMA sales", "CREATE TABLE sales.deals (id INT PRIMARY KEY, name NVARCHAR(20)); INSERT INTO sales.deals VALUES (7, N'big')",
			sqlserverCustomersAndOrders)
		src := sqlserverSource(t, kind, addr, map[string]any{"database": database, "schema": "sales"})
		d, err := kind.Discover(ctx, src)
		if err != nil || !slices.Equal(tableNames(d), []string{"deals"}) {
			t.Fatalf("Discover = (%v, %v)", tableNames(d), err)
		}
		rows := &mysqlRawRows{}
		if _, err := kind.Sync(ctx, src, d.Tables[0], rows); err != nil || len(rows.rows) != 1 || string(rows.rows[0]) != `{"id":7,"name":"big"}` {
			t.Fatalf("Sync = (%q, %v)", rows.rows, err)
		}
	})

	// A reader that may see a table's definition but not SELECT from it
	// gets the table as unavailable, saying why; a table it can't see at all
	// isn't listed.
	t.Run("lists a table the user may not read as unavailable", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		login := "reader_" + database[len("connector_test_"):]
		master := sqlserverAdmin(t, addr, "master")
		if _, err := master.Exec("CREATE LOGIN " + login + " WITH PASSWORD = 'Reader-pass-1', CHECK_POLICY = OFF"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = master.Exec("DROP LOGIN " + login) })
		seedSQLServer(t, addr, database, sqlserverCustomersAndOrders,
			"CREATE USER "+login+" FOR LOGIN "+login,
			"GRANT SELECT ON dbo.customers TO "+login+"; GRANT VIEW DEFINITION ON dbo.orders TO "+login)
		src := sqlserverSource(t, kind, addr, map[string]any{"database": database, "user": login, "password": "Reader-pass-1"})
		d, err := kind.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(tableNames(d), []string{"customers"}) ||
			!slices.Equal(d.Unavailable, []Unavailable{{Name: "orders", Reason: "the user may not SELECT from it"}}) {
			t.Fatalf("tables = %v, unavailable = %v", tableNames(d), d.Unavailable)
		}
		src = sqlserverSource(t, kind, addr, map[string]any{"database": database, "user": login, "password": "Reader-pass-1", "tables": []string{"orders"}})
		var invalidErr *InvalidError
		if _, err := kind.Discover(ctx, src); !errors.As(err, &invalidErr) {
			t.Fatalf("Discover of an unreadable table = %v", err)
		}
	})

	// A refused login is the credential itself, so the connector pauses
	// until someone enters another; a database the login can't open is not.
	t.Run("words a refused login as a rejected credential", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		src := sqlserverSource(t, kind, addr, map[string]any{"database": database, "password": "wrong"})
		_, err := kind.Discover(ctx, src)
		var rejected *AuthError
		var refusedErr *RefusedError
		if !errors.As(err, &rejected) || !errors.As(err, &refusedErr) || strings.Contains(refusedErr.Message, "wrong") {
			t.Fatalf("Discover = %v", err)
		}
		src = sqlserverSource(t, kind, addr, map[string]any{"database": "no_such_database"})
		_, err = kind.Discover(ctx, src)
		if errors.As(err, &rejected) || !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "can't open database no_such_database") {
			t.Fatalf("Discover of a missing database = %v", err)
		}
	})

	// The test server's certificate is its own, self-signed: TLS verifies
	// the server and never trusts it unchecked.
	t.Run("verifies the server's certificate", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		src := sqlserverSource(t, kind, addr, map[string]any{"database": database, "disable_tls": false})
		var refusedErr *RefusedError
		if _, err := kind.Discover(ctx, src); !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "TLS verification failed") {
			t.Fatalf("Discover = %v", err)
		}
	})

	t.Run("refuses a private host in hosted", func(t *testing.T) {
		hosted := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "sqlserver")
		src := sqlserverSource(t, hosted, "127.0.0.1:1434", map[string]any{"database": "master"})
		var invalidErr *InvalidError
		if _, err := hosted.Discover(ctx, src); !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, "public internet") {
			t.Fatalf("Discover = %v", err)
		}
	})

	// Each type is read without loss: exact numbers as their digits, never
	// a float; times in ISO 8601 with an offset only where the column keeps
	// one; binary as base64; geography, geometry and hierarchyid as their
	// text (WKT, a path), null as null; the columns in the table's order.
	t.Run("maps every column type to JSON", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		seedSQLServer(t, addr, database, `CREATE TABLE kinds (id INT PRIMARY KEY, guid UNIQUEIDENTIFIER, dt DATETIME, dt2 DATETIME2(7),
  dto DATETIMEOFFSET(7), d DATE, tm TIME(7), sdt SMALLDATETIME, m MONEY, sm SMALLMONEY, dec DECIMAL(38,10), num NUMERIC(5,2),
  b BIT, vb VARBINARY(MAX), x XML, txt NVARCHAR(MAX), f FLOAT, r REAL, big BIGINT, tiny TINYINT, ch CHAR(3), nul NVARCHAR(10),
  geo GEOGRAPHY, geom GEOMETRY, h HIERARCHYID, geo_nul GEOGRAPHY, rv ROWVERSION);
INSERT INTO kinds (id, guid, dt, dt2, dto, d, tm, sdt, m, sm, dec, num, b, vb, x, txt, f, r, big, tiny, ch, nul, geo, geom, h, geo_nul) VALUES
 (1, '6F9619FF-8B86-D011-B42D-00C04FC964FF', '2024-01-02T03:04:05.123', '2024-01-02T03:04:05.1234567', '2024-01-02T03:04:05.1234567+05:30',
  '2024-01-02', '03:04:05.1234567', '2024-01-02T03:04:00', 922337203685477.5807, 214748.3647, 1234567890123456789012345678.0123456789,
  123.45, 1, 0x0102FF, '<a b="1">x</a>', N'héllo ☃', 1.5, 2.5, 9223372036854775807, 255, 'abc', NULL,
  geography::Point(47.65, -122.34, 4326), geometry::STGeomFromText('LINESTRING (0 0, 1 1)', 0), hierarchyid::Parse('/1/2/'), NULL)`)
		src := sqlserverSource(t, kind, addr, map[string]any{"database": database})
		d, err := kind.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		rows := &mysqlRawRows{}
		if _, err := kind.Sync(ctx, src, findTable(t, d, "kinds"), rows); err != nil || len(rows.rows) != 1 {
			t.Fatalf("Sync = (%q, %v)", rows.rows, err)
		}
		row := rows.rows[0]
		if !bytes.HasPrefix(row, []byte(`{"id":1,"guid":"6F9619FF-8B86-D011-B42D-00C04FC964FF","dt":"2024-01-02T03:04:05.123",`)) ||
			!bytes.Contains(row, []byte(`"nul":null,"geo":"POINT (-122.34 47.65)","geom":"LINESTRING (0 0, 1 1)","h":"/1/2/","geo_nul":null,"rv":"`)) {
			t.Fatalf("row = %s", row)
		}
		dec := json.NewDecoder(bytes.NewReader(row))
		dec.UseNumber()
		var got map[string]any
		if err := dec.Decode(&got); err != nil {
			t.Fatal(err)
		}
		rv, _ := got["rv"].(string)
		delete(got, "rv")
		want := map[string]any{
			"id": json.Number("1"), "guid": "6F9619FF-8B86-D011-B42D-00C04FC964FF", "dt": "2024-01-02T03:04:05.123",
			"dt2": "2024-01-02T03:04:05.1234567", "dto": "2024-01-02T03:04:05.1234567+05:30", "d": "2024-01-02", "tm": "03:04:05.1234567",
			"sdt": "2024-01-02T03:04:00", "m": "922337203685477.5807", "sm": "214748.3647", "dec": "1234567890123456789012345678.0123456789",
			"num": "123.45", "b": true, "vb": "AQL/", "x": `<a b="1">x</a>`, "txt": "héllo ☃", "f": json.Number("1.5"), "r": json.Number("2.5"),
			"big": json.Number("9223372036854775807"), "tiny": json.Number("255"), "ch": "abc", "nul": nil,
			"geo": "POINT (-122.34 47.65)", "geom": "LINESTRING (0 0, 1 1)", "h": "/1/2/", "geo_nul": nil,
		}
		if !maps.EqualFunc(got, want, func(a, b any) bool { return fmt.Sprint(a) == fmt.Sprint(b) }) || len(rv) != 12 {
			t.Fatalf("row = %v, rowversion = %q", got, rv)
		}
	})

	// Snapshot isolation, where the database allows it, reads the table at one moment.
	t.Run("reads at a snapshot where the database allows one", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		seedSQLServer(t, addr, database, "ALTER DATABASE "+database+" SET ALLOW_SNAPSHOT_ISOLATION ON", sqlserverCustomersAndOrders)
		src := sqlserverSource(t, kind, addr, map[string]any{"database": database})
		d, err := kind.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		rows := &mysqlRawRows{}
		if _, err := kind.Sync(ctx, src, findTable(t, d, "orders"), rows); err != nil || len(rows.rows) != 3 ||
			string(rows.rows[0]) != `{"id":1,"customer_id":1,"total":"5.10"}` {
			t.Fatalf("Sync = (%q, %v)", rows.rows, err)
		}
	})

	// Reads name their columns, so Discover lists what SELECT * reads: a
	// graph table's pseudo-columns ($node_id, $from_id, ...) but none of
	// the internal ids, which can't be named; a column set's XML without
	// its sparse columns (a table without one keeps them). A temporal
	// table's hidden period columns are listed and read, and one is a
	// cursor a change read follows.
	t.Run("lists and reads the columns SELECT * reads", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		seedSQLServer(t, addr, database,
			"CREATE TABLE person (id INT PRIMARY KEY, name NVARCHAR(50)) AS NODE",
			"CREATE TABLE knows (since INT) AS EDGE",
			"INSERT INTO person VALUES (1, N'ada'), (2, N'alan')",
			"INSERT INTO knows VALUES ((SELECT $node_id FROM person WHERE id = 1), (SELECT $node_id FROM person WHERE id = 2), 1936)",
			`CREATE TABLE prices (id INT PRIMARY KEY, amount INT NOT NULL,
  valid_from DATETIME2 GENERATED ALWAYS AS ROW START HIDDEN NOT NULL, valid_to DATETIME2 GENERATED ALWAYS AS ROW END HIDDEN NOT NULL,
  PERIOD FOR SYSTEM_TIME (valid_from, valid_to)) WITH (SYSTEM_VERSIONING = ON (HISTORY_TABLE = dbo.prices_history))`,
			"INSERT INTO prices (id, amount) VALUES (1, 5), (2, 7)",
			"CREATE TABLE wide (id INT PRIMARY KEY, color NVARCHAR(20) SPARSE NULL, size INT SPARSE NULL, attrs XML COLUMN_SET FOR ALL_SPARSE_COLUMNS)",
			"INSERT INTO wide (id, color) VALUES (1, N'red')",
			"CREATE TABLE thin (id INT PRIMARY KEY, note NVARCHAR(20) SPARSE NULL); INSERT INTO thin VALUES (1, N'hi')")
		src := sqlserverSource(t, kind, addr, map[string]any{"database": database, "cursor_columns": map[string]string{"prices": "valid_from"}})
		d, err := kind.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		// A graph column's name ends in a hex suffix of the table's.
		names := func(table Table) []string {
			var names []string
			for _, c := range table.Columns {
				name := c.Name
				if i := strings.LastIndex(name, "_"); strings.HasPrefix(name, "$") && i > 0 {
					name = name[:i]
				}
				names = append(names, name)
			}
			return names
		}
		read := func(table Table) map[string]any {
			t.Helper()
			rows := &mysqlRawRows{}
			if _, err := kind.Sync(ctx, src, table, rows); err != nil || len(rows.rows) == 0 {
				t.Fatalf("Sync %s = (%q, %v)", table.Name, rows.rows, err)
			}
			var row map[string]any
			if err := json.Unmarshal(rows.rows[0], &row); err != nil {
				t.Fatal(err)
			}
			return row
		}
		for _, c := range []struct {
			table string
			want  []string
		}{
			{"person", []string{"$node_id", "id", "name"}},
			{"knows", []string{"$edge_id", "$from_id", "$to_id", "since"}},
			{"prices", []string{"id", "amount", "valid_from", "valid_to"}},
			{"wide", []string{"id", "attrs"}},
			{"thin", []string{"id", "note"}},
		} {
			table := findTable(t, d, c.table)
			if got := names(table); !slices.Equal(got, c.want) {
				t.Fatalf("%s columns = %v, want %v", c.table, got, c.want)
			}
			if row := read(table); len(row) != len(c.want) {
				t.Fatalf("%s row = %v, want columns %v", c.table, row, c.want)
			}
		}
		if row := read(findTable(t, d, "wide")); row["id"] != float64(1) || !strings.Contains(fmt.Sprint(row["attrs"]), "red") {
			t.Fatalf("wide row = %v", row)
		}
		if row := read(findTable(t, d, "prices")); row["amount"] != float64(5) || row["valid_from"] == nil || row["valid_to"] == nil {
			t.Fatalf("prices row = %v", row)
		}

		prices := findTable(t, d, "prices")
		reader := kind.(ChangeReader)
		start, err := reader.Start(ctx, src, []Table{prices})
		if err != nil {
			t.Fatal(err)
		}
		seedSQLServer(t, addr, database, "UPDATE prices SET amount = 6 WHERE id = 2")
		log := &mysqlChangeLog{}
		if _, err := reader.Changes(ctx, src, []Table{prices}, start.Cursor, log); err != nil {
			t.Fatal(err)
		}
		if got := log.upserts(t, "prices", "id"); !strings.Contains(got["[2]"], `"amount":6,"valid_from":"`) || len(log.resets) != 0 {
			t.Fatalf("upserts = %v, resets = %v", got, log.resets)
		}
	})

	// A temporal table's history and an updatable ledger table's are not
	// read: they have no key and only grow. Their tables are.
	t.Run("leaves out temporal and ledger history tables", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		seedSQLServer(t, addr, database,
			`CREATE TABLE prices (id INT PRIMARY KEY, amount INT NOT NULL,
  valid_from DATETIME2 GENERATED ALWAYS AS ROW START NOT NULL, valid_to DATETIME2 GENERATED ALWAYS AS ROW END NOT NULL,
  PERIOD FOR SYSTEM_TIME (valid_from, valid_to)) WITH (SYSTEM_VERSIONING = ON (HISTORY_TABLE = dbo.prices_history))`,
			"CREATE TABLE accounts (id INT PRIMARY KEY, balance INT NOT NULL) WITH (SYSTEM_VERSIONING = ON, LEDGER = ON)",
			"INSERT INTO prices (id, amount) VALUES (1, 5)",
			"UPDATE prices SET amount = 6 WHERE id = 1")
		d, err := kind.Discover(ctx, sqlserverSource(t, kind, addr, map[string]any{"database": database}))
		if err != nil {
			t.Fatal(err)
		}
		if got := tableNames(d); !slices.Equal(got, []string{"accounts", "prices"}) {
			t.Fatalf("tables = %v", got)
		}
		var history []string
		for _, u := range d.Unavailable {
			if u.Reason == "a temporal or ledger table's history; Helix reads the table itself" {
				history = append(history, u.Name)
			}
		}
		if len(history) != 2 || !slices.Contains(history, "prices_history") || !slices.ContainsFunc(history, func(name string) bool {
			return strings.HasPrefix(name, "MSSQL_LedgerHistoryFor_")
		}) {
			t.Fatalf("unavailable = %+v", d.Unavailable)
		}
		// A sync leaves a history out quietly: one a connection read
		// before must not fail every later sync.
		sync := sqlserverSource(t, kind, addr, map[string]any{"database": database})
		sync.ForSync = true
		d, err = kind.Discover(ctx, sync)
		if err != nil {
			t.Fatal(err)
		}
		if got := tableNames(d); !slices.Equal(got, []string{"accounts", "prices"}) || len(d.Unavailable) != 0 {
			t.Fatalf("sync: tables = %v, unavailable = %+v", got, d.Unavailable)
		}
		// A history the settings name is read as chosen, so a connector
		// that chose one, or follows one by cursor, keeps discovering.
		for _, settings := range []map[string]any{
			{"database": database, "tables": []string{"prices_history"}},
			{"database": database, "cursor_columns": map[string]string{"prices_history": "valid_to"}},
		} {
			d, err := kind.Discover(ctx, sqlserverSource(t, kind, addr, settings))
			if err != nil {
				t.Fatalf("Discover with %v: %v", settings, err)
			}
			if !slices.Contains(tableNames(d), "prices_history") {
				t.Fatalf("Discover with %v: tables = %v", settings, tableNames(d))
			}
		}
	})

	t.Run("syncs an empty table", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		seedSQLServer(t, addr, database, "CREATE TABLE empty (id INT PRIMARY KEY)")
		src := sqlserverSource(t, kind, addr, map[string]any{"database": database})
		d, err := kind.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		rows := &mysqlRawRows{}
		if _, err := kind.Sync(ctx, src, findTable(t, d, "empty"), rows); err != nil || len(rows.rows) != 0 {
			t.Fatalf("Sync = (%q, %v)", rows.rows, err)
		}
	})
}

// Prepare checks the settings without dialing: the database kinds' checks,
// SQL Server's defaults, and what SQL Server can't do.
// No TLS still encrypts the login, so the password never crosses the
// network in TDS's reversible obfuscation; TLS on verifies the server.
func TestSQLServerConfig(t *testing.T) {
	off, err := sqlserverConfig(DatabaseSettings{Host: "db.example.com", Port: 1433, Database: "app", User: "u", DisableTLS: true}, "pw", true)
	if err != nil || off.Encryption != msdsn.EncryptionOff || off.TLSConfig == nil || !off.TLSConfig.InsecureSkipVerify {
		t.Fatalf("No TLS = (encryption %v, tls %+v, %v), want the login encrypted", off.Encryption, off.TLSConfig, err)
	}
	for strict, want := range map[bool]msdsn.Encryption{false: msdsn.EncryptionRequired, true: msdsn.EncryptionStrict} {
		on, err := sqlserverConfig(DatabaseSettings{Host: "db.example.com", Port: 1433, Database: "app", User: "u"}, "pw", strict)
		if err != nil || on.Encryption != want || on.TLSConfig == nil || on.TLSConfig.InsecureSkipVerify ||
			on.TrustServerCertificate || on.TLSConfig.ServerName != "db.example.com" {
			t.Fatalf("TLS (strict %v) = (encryption %v, tls %+v, %v), want it verified", strict, on.Encryption, on.TLSConfig, err)
		}
	}
}

// replayConn reads what was read from its Conn already before the rest.
type replayConn struct {
	net.Conn
	r io.Reader
}

func (c replayConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// A server that takes only TDS 8.0 closes TDS 7's prelogin (packet 0x12),
// so with TLS conn asks again with encrypt=strict: TLS first, offering
// ALPN tds/8.0. Without TLS it doesn't.
func TestSQLServerStrictFallback(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	seen := make(chan string, 8)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				first := make([]byte, 1)
				if _, err := io.ReadFull(c, first); err != nil {
					return
				}
				if first[0] != 0x16 {
					seen <- fmt.Sprintf("packet %#x", first[0])
					return
				}
				_ = tls.Server(replayConn{Conn: c, r: io.MultiReader(bytes.NewReader(first), c)}, &tls.Config{
					GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
						seen <- "tls " + strings.Join(hello.SupportedProtos, ",")
						return nil, errors.New("no certificate")
					},
				}).Handshake()
			}()
		}
	}()
	k := &sqlserverKind{guard: Guard{AllowPrivate: true}}
	port := ln.Addr().(*net.TCPAddr).Port
	for _, tc := range []struct {
		disableTLS bool
		want       []string
	}{
		{false, []string{"packet 0x12", "tls tds/8.0"}},
		{true, []string{"packet 0x12"}},
	} {
		s := DatabaseSettings{Host: "127.0.0.1", Port: port, Database: "app", User: "u", DisableTLS: tc.disableTLS}
		if _, _, err := k.conn(t.Context(), s, "pw"); err == nil {
			t.Fatal("conn reached a server that closes every connection")
		}
		var got []string
		for len(seen) > 0 {
			got = append(got, <-seen)
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("no TLS %v: the server saw %v, want %v", tc.disableTLS, got, tc.want)
		}
	}
}

// A refused login is worded by every error the server sent, as Azure SQL
// sends them: a missing database before the 18456 that ends the login, and
// the firewall's refusal naming the address it refused.
func TestSQLServerConnectFailure(t *testing.T) {
	chain := func(errs ...mssql.Error) mssql.Error {
		last := errs[len(errs)-1]
		last.All = errs
		return last
	}
	missing := mssql.Error{Number: 4060, Message: `Cannot open database "sales" requested by the login. The login failed.`}
	login := mssql.Error{Number: 18456, Message: "Login failed for user 'reader'."}
	firewall := mssql.Error{Number: 40615, Message: "Cannot open server 'acme' requested by the login. Client with IP address '203.0.113.7' is not allowed to access the server."}
	for _, c := range []struct {
		name string
		err  error
		says string
		auth bool
	}{
		{"a wrong password", chain(login), "refused the login", true},
		{"a missing database", chain(missing, login), "can't open database sales", false},
		{"a database the login may not open", chain(mssql.Error{Number: 4063}, login), "can't open database sales", false},
		{"the firewall", chain(firewall), "firewall doesn't allow connections from 203.0.113.7", false},
		{"the firewall without an address", chain(mssql.Error{Number: 40615, Message: "Cannot open server"}), "connections from Helix's address", false},
		{"another server error", chain(mssql.Error{Number: 2, Message: "network"}), "could not connect", false},
		{"not the server's", errors.New("dial tcp: i/o timeout"), "could not connect", false},
	} {
		err := sqlserverConnectFailure(c.err, "sales")
		var authErr *AuthError
		if msg := refusedMessage(t, err); !strings.Contains(msg, c.says) || errors.As(err, &authErr) != c.auth {
			t.Errorf("%s: %v (auth %v), want it to say %q (auth %v)", c.name, err, errors.As(err, &authErr), c.says, c.auth)
		}
	}
}

func TestSQLServerPrepare(t *testing.T) {
	kind := sqlserverKindOf(t)
	prepare := func(settings, secret string) (json.RawMessage, error) {
		return kind.Prepare(Source{Settings: json.RawMessage(settings), Secret: secret})
	}
	got, err := prepare(`{"host":" sql.example.com ","database":"Sales","user":"reader","tables":["a"," a",""]}`, "pw")
	if err != nil || string(got) != `{"host":"sql.example.com","port":1433,"database":"Sales","user":"reader","schema":"dbo","tables":["a"]}` {
		t.Fatalf("Prepare = (%s, %v)", got, err)
	}
	for _, c := range []struct{ settings, secret, says string }{
		{`{"database":"d","user":"u"}`, "p", "host"},
		{`{"host":"h","user":"u"}`, "p", "database name"},
		{`{"host":"h","database":"d"}`, "p", "user"},
		{`{"host":"h","database":"d","user":"u"}`, "", "password"},
		{`{"host":"h","database":"d","user":"u","port":70000}`, "p", "port"},
		{`{"host":"h\\SQLEXPRESS","database":"d","user":"u"}`, "p", "instance"},
		{`{"host":"h","database":"d","user":"u","cdc":{"enabled":true}}`, "p", "cursor columns"},
		{`{"host":"h","database":"d","user":"u","ca":"not pem"}`, "p", "CA"},
		{`{"host":"h","database":"d","user":"u","tables":["a"],"cursor_columns":{"b":"c"}}`, "p", "not chosen"},
		{`[]`, "p", "malformed"},
	} {
		_, err := prepare(c.settings, c.secret)
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, c.says) {
			t.Errorf("Prepare(%s) = %v, want it to say %q", c.settings, err, c.says)
		}
	}
	if got, err := prepare(`{"host":"h","database":"d","user":"u","cdc":{"enabled":false}}`, "p"); err != nil || strings.Contains(string(got), "cdc") {
		t.Fatalf("Prepare with cdc off = (%s, %v)", got, err)
	}
	if kind.Hint("anything") != "password set" {
		t.Fatal("hint shows the password")
	}
	a, _ := kind.(Targeted).Target(json.RawMessage(`{"host":"a","port":1433}`))
	b, _ := kind.(Targeted).Target(json.RawMessage(`{"host":"b","port":1433}`))
	if a == b {
		t.Fatal("two hosts share a target")
	}
}

func TestSQLServerCapture(t *testing.T) {
	kind := sqlserverKindOf(t).(ChangeReader)
	settings := json.RawMessage(`{"cursor_columns":{"orders":"rv"}}`)
	for _, c := range []struct {
		table    string
		captures []Capture
		want     Capture
	}{
		{"orders", everyCapture, CaptureCursor},
		{"customers", everyCapture, CaptureFull},
		{"orders", []Capture{CaptureFull}, CaptureFull},
	} {
		if got := kind.Capture(Source{Settings: settings, Captures: c.captures}, c.table); got != c.want {
			t.Errorf("Capture(%s, %v) = %s, want %s", c.table, c.captures, got, c.want)
		}
	}
	if got := kind.Capture(Source{Settings: json.RawMessage(`[]`), Captures: everyCapture}, "orders"); got != CaptureFull {
		t.Fatalf("Capture of malformed settings = %s", got)
	}
}

func TestSQLServerCursorColumns(t *testing.T) {
	ctx := context.Background()
	kind := sqlserverKindOf(t)
	reader := kind.(ChangeReader)
	const eventsTable = `CREATE TABLE events (id INT PRIMARY KEY, name NVARCHAR(50), amount DECIMAL(10,2), version BIGINT NOT NULL,
  updated_at DATETIME2 NOT NULL, updated_dt DATETIME NOT NULL, changed_at DATETIMEOFFSET NOT NULL, place GEOGRAPHY, node HIERARCHYID, rv ROWVERSION);
INSERT INTO events (id, name, amount, version, updated_at, updated_dt, changed_at) VALUES
  (1, N'first', 1.00, 1, DATEADD(day, -1, SYSUTCDATETIME()), DATEADD(day, -1, GETUTCDATE()), DATEADD(day, -1, SYSDATETIMEOFFSET())),
  (2, N'second', 2.00, 2, DATEADD(day, -1, SYSUTCDATETIME()), DATEADD(day, -1, GETUTCDATE()), DATEADD(day, -1, SYSDATETIMEOFFSET()));`
	discover := func(t *testing.T, src Source) Table {
		t.Helper()
		d, err := kind.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		return findTable(t, d, "events")
	}

	// Each cursor type reads the changed rows as a full read encodes them,
	// geography and hierarchyid as their text, and a second read from the
	// new cursor finds nothing the first missed.
	for _, column := range []string{"rv", "version", "updated_at", "updated_dt", "changed_at"} {
		t.Run("reads rows past a "+column+" cursor as a full read encodes them", func(t *testing.T) {
			addr, database := sqlserverFixture(t)
			seedSQLServer(t, addr, database, eventsTable)
			src := sqlserverSource(t, kind, addr, map[string]any{"database": database, "cursor_columns": map[string]string{"events": column}})
			events := discover(t, src)
			start, err := reader.Start(ctx, src, []Table{events})
			if err != nil {
				t.Fatal(err)
			}
			seedSQLServer(t, addr, database, `UPDATE events SET name = N'renamed', version = 10, updated_at = SYSUTCDATETIME(),
  updated_dt = GETUTCDATE(), changed_at = SYSDATETIMEOFFSET() WHERE id = 1;
INSERT INTO events (id, name, amount, version, updated_at, updated_dt, changed_at, place, node) VALUES
  (3, N'third', 3.50, 11, SYSUTCDATETIME(), GETUTCDATE(), SYSDATETIMEOFFSET(), geography::Point(51.5, -0.12, 4326), hierarchyid::Parse('/1/2/'))`)
			log := &mysqlChangeLog{}
			next, err := reader.Changes(ctx, src, []Table{events}, start.Cursor, log)
			if err != nil {
				t.Fatal(err)
			}
			full := map[string]string{}
			rows := &mysqlRawRows{}
			if _, err := kind.Sync(ctx, src, events, rows); err != nil {
				t.Fatal(err)
			}
			for _, row := range rows.rows {
				full[mysqlKeyOf(t, row, []string{"id"})] = string(row)
			}
			got := log.upserts(t, "events", "id")
			if !slices.Equal(slices.Sorted(maps.Keys(got)), []string{"[1]", "[3]"}) || len(log.resets) != 0 {
				t.Fatalf("upserted keys = %v, resets = %v", slices.Sorted(maps.Keys(got)), log.resets)
			}
			for key, row := range got {
				if row != full[key] {
					t.Fatalf("upsert %s = %s, full read has %s", key, row, full[key])
				}
			}
			if !strings.Contains(got["[3]"], `"place":"POINT (-0.12 51.5)","node":"/1/2/"`) || !strings.Contains(got["[1]"], `"place":null,"node":null`) {
				t.Fatalf("upserts 1 and 3 = %s, %s", got["[1]"], got["[3]"])
			}
			// A table the sync then reads in full is asked nothing, and its next read
			// starts where this one's does.
			if got := nextReadInFull(t, reader, src, []Table{events}, start.Cursor); column == "version" && got != string(next) {
				t.Fatalf("read in full: next = %s, want %s", got, next)
			}
			// Rowversion and integer cursors are exact; a time cursor
			// reads back over its overlap.
			again := &mysqlChangeLog{}
			if _, err := reader.Changes(ctx, src, []Table{events}, next, again); err != nil {
				t.Fatal(err)
			}
			if exact := column == "rv" || column == "version"; exact && len(again.changes) != 0 {
				t.Fatalf("a second read wrote %d changes", len(again.changes))
			}
		})
	}

	t.Run("keeps an integer cursor while the table is empty", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		seedSQLServer(t, addr, database, eventsTable, "DELETE FROM events")
		src := sqlserverSource(t, kind, addr, map[string]any{"database": database, "cursor_columns": map[string]string{"events": "version"}})
		events := discover(t, src)
		start, err := reader.Start(ctx, src, []Table{events})
		if err != nil || !strings.Contains(string(start.Cursor), `"events":{"column":"version"}`) {
			t.Fatalf("Start = (%s, %v)", start.Cursor, err)
		}
		seedSQLServer(t, addr, database, `INSERT INTO events (id, name, amount, version, updated_at, updated_dt, changed_at)
  VALUES (5, N'fifth', 5, 5, SYSUTCDATETIME(), GETUTCDATE(), SYSDATETIMEOFFSET())`)
		log := &mysqlChangeLog{}
		next, err := reader.Changes(ctx, src, []Table{events}, start.Cursor, log)
		if err != nil || len(log.upserts(t, "events", "id")) != 1 || !strings.Contains(string(next), `"after":"5"`) {
			t.Fatalf("Changes = (%s, %v), upserts = %v", next, err, log.upserts(t, "events", "id"))
		}
	})

	t.Run("reads a table in full when its cursor column changed, is new or unreadable", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		seedSQLServer(t, addr, database, eventsTable)
		before := sqlserverSource(t, kind, addr, map[string]any{"database": database, "cursor_columns": map[string]string{"events": "version"}})
		events := discover(t, before)
		start, err := reader.Start(ctx, before, []Table{events})
		if err != nil {
			t.Fatal(err)
		}
		after := sqlserverSource(t, kind, addr, map[string]any{"database": database, "cursor_columns": map[string]string{"events": "rv"}})
		for name, cursor := range map[string]json.RawMessage{
			"changed column":   start.Cursor,
			"new table":        json.RawMessage(`{"tables":{}}`),
			"unreadable bound": json.RawMessage(`{"tables":{"events":{"column":"version","after":"x"}}}`),
		} {
			src := after
			if name == "unreadable bound" {
				src = before
			}
			log := &mysqlChangeLog{}
			if _, err := reader.Changes(ctx, src, []Table{events}, cursor, log); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if _, ok := log.resets["events"]; !ok || len(log.changes) != 0 {
				t.Fatalf("%s: resets = %v, changes = %d", name, log.resets, len(log.changes))
			}
		}
		if _, err := reader.Changes(ctx, before, []Table{events}, json.RawMessage(`not json`), &mysqlChangeLog{}); !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("Changes of an unreadable cursor = %v", err)
		}
	})

	t.Run("reads a keyless table in full", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		seedSQLServer(t, addr, database, "CREATE TABLE audit (body NVARCHAR(MAX), at DATETIME2 NOT NULL)")
		src := sqlserverSource(t, kind, addr, map[string]any{"database": database, "cursor_columns": map[string]string{"audit": "at"}})
		d, err := kind.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		audit := findTable(t, d, "audit")
		start, err := reader.Start(ctx, src, []Table{audit})
		if err != nil {
			t.Fatal(err)
		}
		log := &mysqlChangeLog{}
		if _, err := reader.Changes(ctx, src, []Table{audit}, start.Cursor, log); err != nil {
			t.Fatal(err)
		}
		if _, ok := log.resets["audit"]; !ok {
			t.Fatalf("resets = %v", log.resets)
		}
	})

	// Test checks the column, so a typo or a text column fails at setup rather than at the first sync.
	for column, says := range map[string]string{"name": "choose a rowversion", "missing": "has no column missing"} {
		t.Run("rejects cursor column "+column, func(t *testing.T) {
			addr, database := sqlserverFixture(t)
			seedSQLServer(t, addr, database, eventsTable)
			src := sqlserverSource(t, kind, addr, map[string]any{"database": database, "cursor_columns": map[string]string{"events": column}})
			var invalidErr *InvalidError
			if _, err := kind.Discover(ctx, src); !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, says) {
				t.Fatalf("Discover = %v, want it to say %q", err, says)
			}
		})
	}
	t.Run("rejects a cursor column of a table the schema lacks", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		seedSQLServer(t, addr, database, eventsTable)
		src := sqlserverSource(t, kind, addr, map[string]any{"database": database, "cursor_columns": map[string]string{"nope": "id"}})
		var invalidErr *InvalidError
		if _, err := kind.Discover(ctx, src); !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, "not in this schema") {
			t.Fatalf("Discover = %v", err)
		}
	})

	// Without an index each change read scans the table, so Test shows the DDL that adds one.
	t.Run("warns of a cursor column no index starts with", func(t *testing.T) {
		addr, database := sqlserverFixture(t)
		seedSQLServer(t, addr, database, eventsTable)
		src := sqlserverSource(t, kind, addr, map[string]any{"database": database, "cursor_columns": map[string]string{"events": "rv"}})
		d, err := kind.Discover(ctx, src)
		if err != nil || len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "events.rv") {
			t.Fatalf("Discover = (%v, %v)", d.Warnings, err)
		}
		seedSQLServer(t, addr, database, d.Warnings[0][strings.Index(d.Warnings[0], "CREATE INDEX"):])
		if d, err = kind.Discover(ctx, src); err != nil || len(d.Warnings) != 0 {
			t.Fatalf("Discover after the suggested index = (%v, %v)", d.Warnings, err)
		}
		src.ForSync = true
		seedSQLServer(t, addr, database, "DROP INDEX helix_cursor_rv ON dbo.events")
		if d, err = kind.Discover(ctx, src); err != nil || len(d.Warnings) != 0 {
			t.Fatalf("a sync's Discover = (%v, %v), want no warnings", d.Warnings, err)
		}
	})
}

// The select list names the table's columns in its order, brackets doubled,
// and reads the three CLR types the driver can't decode as their text; any
// other type, a user-defined CLR one included, is read as it is.
func TestSQLServerSelect(t *testing.T) {
	got, err := sqlserverSelect("sa]les", Table{Name: "or]ders", Columns: []Column{
		{Name: "id", Type: "int"}, {Name: "place", Type: "geography"}, {Name: "sha]pe", Type: "geometry"},
		{Name: "node", Type: "hierarchyid"}, {Name: "bytes", Type: "varbinary"}, {Name: "rv", Type: "timestamp"},
		{Name: "own", Type: "my_udt"}, {Name: "upper", Type: "GEOGRAPHY"},
	}})
	want := "SELECT t.[id], t.[place].ToString() AS [place], t.[sha]]pe].ToString() AS [sha]]pe], t.[node].ToString() AS [node], " +
		"t.[bytes], t.[rv], t.[own], t.[upper].ToString() AS [upper] FROM [sa]]les].[or]]ders] t"
	if err != nil || got != want {
		t.Fatalf("sqlserverSelect = (%s, %v), want %s", got, err, want)
	}
	// A table listed without its columns (one Discover didn't describe)
	// is refused, never read with SELECT *.
	var invalidErr *InvalidError
	if _, err := sqlserverSelect("dbo", Table{Name: "bare"}); !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, "table bare has no column") {
		t.Fatalf("sqlserverSelect of no columns = %v", err)
	}
	if _, err := sqlserverKindOf(t).Sync(context.Background(), Source{Settings: json.RawMessage(`{"host":"db.example.com"}`)}, Table{Name: "bare"}, &mysqlRawRows{}); !errors.As(err, &invalidErr) {
		t.Fatalf("Sync of no columns = %v, want it refused before dialing", err)
	}
}
