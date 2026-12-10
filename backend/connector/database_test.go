package connector

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The test databases come from compose.test.yaml (docker compose -f compose.test.yaml up -d --wait).
const (
	testMySQLAddr = "127.0.0.1:3307"
	// testMySQLGTIDAddr runs with gtid_mode ON, for the binlog reader's GTID positions.
	testMySQLGTIDAddr = "127.0.0.1:3309"
	testPostgresHost  = "127.0.0.1"
	testPostgresPort  = 5433
)

const customersAndOrders = `
CREATE TABLE customers (id INT PRIMARY KEY, email VARCHAR(200) NOT NULL);
CREATE TABLE orders (id INT PRIMARY KEY, customer_id INT NULL, total DECIMAL(10,2),
  FOREIGN KEY (customer_id) REFERENCES customers (id));
CREATE TABLE notes (body TEXT);`

// mysqlFixture creates a database holding customersAndOrders and returns its name.
func mysqlFixture(t *testing.T) string {
	t.Helper()
	root, err := sql.Open("mysql", "root:helix@tcp("+testMySQLAddr+")/?multiStatements=true")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	name := fmt.Sprintf("connector_test_%d", time.Now().UnixNano())
	if _, err := root.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatalf("create test database (are the test databases up? compose.test.yaml): %v", err)
	}
	t.Cleanup(func() { _, _ = root.Exec("DROP DATABASE " + name) })
	if _, err := root.Exec("USE " + name + ";" + customersAndOrders); err != nil {
		t.Fatal(err)
	}
	return name
}

// postgresFixture creates a schema holding customersAndOrders and returns its name.
func postgresFixture(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, fmt.Sprintf("postgres://helix:helix@%s:%d/helix_connector_test?sslmode=disable", testPostgresHost, testPostgresPort))
	if err != nil {
		t.Fatalf("connect test postgres (are the test databases up? compose.test.yaml): %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	name := fmt.Sprintf("connector_test_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+name+"; SET search_path TO "+name+";"+customersAndOrders); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), "DROP SCHEMA "+name+" CASCADE") })
	return name
}

func seedMySQL(t *testing.T, database, statements string) {
	t.Helper()
	db, err := sql.Open("mysql", "root:helix@tcp("+testMySQLAddr+")/"+database+"?multiStatements=true")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(statements); err != nil {
		t.Fatal(err)
	}
}

func seedPostgres(t *testing.T, schema, statements string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, fmt.Sprintf("postgres://helix:helix@%s:%d/helix_connector_test?sslmode=disable", testPostgresHost, testPostgresPort))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "SET search_path TO "+schema+";"+statements); err != nil {
		t.Fatal(err)
	}
}

func discoverDatabase(t *testing.T, kind Kind, settings map[string]any, password string) (Discovery, error) {
	t.Helper()
	raw, _ := json.Marshal(settings)
	prepared, err := kind.Prepare(Source{Settings: raw, Secret: password})
	if err != nil {
		return Discovery{}, err
	}
	return kind.Discover(context.Background(), Source{Settings: prepared, Secret: password})
}

// assertCustomersAndOrders checks what both databases must report for the fixture.
func assertCustomersAndOrders(t *testing.T, d Discovery) {
	t.Helper()
	if names := tableNames(d); !slices.Equal(names, []string{"customers", "notes", "orders"}) {
		t.Fatalf("tables = %v", names)
	}
	orders := findTable(t, d, "orders")
	if !slices.Equal(orders.PrimaryKey, []string{"id"}) {
		t.Fatalf("orders primary key = %v", orders.PrimaryKey)
	}
	// The key's name is the database's own (orders_customer_id_fkey, orders_ibfk_1, FK__orders__…).
	if fks := orders.ForeignKeys; len(fks) != 1 || fks[0].Constraint == "" ||
		(ForeignKey{Constraint: fks[0].Constraint, Column: "customer_id", ReferencedTable: "customers", ReferencedColumn: "id"}) != fks[0] {
		t.Fatalf("orders foreign keys = %+v", orders.ForeignKeys)
	}
	if len(orders.Columns) != 3 || orders.Columns[1].Name != "customer_id" || !orders.Columns[1].Nullable ||
		!strings.Contains(orders.Columns[2].Type, "numeric") && !strings.Contains(orders.Columns[2].Type, "decimal") {
		t.Fatalf("orders columns = %+v", orders.Columns)
	}
	if notes := findTable(t, d, "notes"); len(notes.PrimaryKey) != 0 {
		t.Fatalf("notes primary key = %v", notes.PrimaryKey)
	}
}

// assertDeclaredKeys checks what every database reports for declaredKeys'
// tables: each foreign key whole under its name, cross-schema ones naming
// their schema, and unique keys other than the primary key, each over whole
// columns of every row in key order.
func assertDeclaredKeys(t *testing.T, d Discovery, other string) {
	t.Helper()
	shipments := findTable(t, d, "shipments")
	want := []ForeignKey{
		{Constraint: "shipments_billed_fk", Column: "billed_to", ReferencedTable: "accounts", ReferencedColumn: "id", ReferencedSchema: other},
		{Constraint: "shipments_customer_fk", Column: "customer_id", ReferencedTable: "customers", ReferencedColumn: "id"},
		{Constraint: "shipments_from_fk", Column: "from_country", ReferencedTable: "regions", ReferencedColumn: "country"},
		{Constraint: "shipments_from_fk", Column: "from_code", ReferencedTable: "regions", ReferencedColumn: "code"},
		{Constraint: "shipments_to_fk", Column: "to_country", ReferencedTable: "regions", ReferencedColumn: "country"},
		{Constraint: "shipments_to_fk", Column: "to_code", ReferencedTable: "regions", ReferencedColumn: "code"},
	}
	if !slices.Equal(shipments.ForeignKeys, want) {
		t.Fatalf("shipments foreign keys = %+v\nwant %+v", shipments.ForeignKeys, want)
	}
	if got := UniqueKeys(findTable(t, d, "regions").Columns); !reflect.DeepEqual(got, [][]string{{"code", "country"}, {"name"}}) {
		t.Fatalf("regions unique keys = %v", got)
	}
	if got := UniqueKeys(shipments.Columns); got != nil {
		t.Fatalf("shipments unique keys = %v", got)
	}
}

// declaredKeysTables are declared keys every database reports alike, beside
// customersAndOrders; %[1]s is another schema (a MySQL database) holding
// accounts.
const declaredKeysTables = `
CREATE TABLE regions (country CHAR(2) NOT NULL, code CHAR(3) NOT NULL, name VARCHAR(100), PRIMARY KEY (country, code),
  CONSTRAINT regions_name_key UNIQUE (name));
CREATE UNIQUE INDEX regions_code_country ON regions (code, country);
CREATE TABLE shipments (id INT PRIMARY KEY, from_country CHAR(2), from_code CHAR(3), to_country CHAR(2), to_code CHAR(3),
  customer_id INT, billed_to INT,
  CONSTRAINT shipments_from_fk FOREIGN KEY (from_country, from_code) REFERENCES regions (country, code),
  CONSTRAINT shipments_to_fk FOREIGN KEY (to_country, to_code) REFERENCES regions (country, code),
  CONSTRAINT shipments_customer_fk FOREIGN KEY (customer_id) REFERENCES customers (id),
  CONSTRAINT shipments_billed_fk FOREIGN KEY (billed_to) REFERENCES %[1]s.accounts (id));`

// everyCapture is a plan that allows every capture method.
var everyCapture = []Capture{CaptureFull, CaptureCursor, CaptureEvents, CaptureLog}

func TestMySQLConnector(t *testing.T) {
	local := NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{})
	base := func(database string) map[string]any {
		return map[string]any{"host": "127.0.0.1", "port": 3307, "database": database, "user": "root", "disable_tls": true}
	}

	t.Run("reports tables, keys and columns", func(t *testing.T) {
		d, err := discoverDatabase(t, kindOf(t, local, "mysql"), base(mysqlFixture(t)), "helix")
		if err != nil {
			t.Fatal(err)
		}
		assertCustomersAndOrders(t, d)
	})
	// A composite key, two keys into one table and a key into another
	// database each come whole under their names; a unique key over a
	// column's prefix or an expression is no key of its values.
	t.Run("reports each key whole, keys into another database and unique keys", func(t *testing.T) {
		database := mysqlFixture(t)
		other := database + "_other"
		seedMySQL(t, database, "CREATE DATABASE "+other+"; CREATE TABLE "+other+".accounts (id INT PRIMARY KEY)")
		t.Cleanup(func() { seedMySQL(t, database, "SET FOREIGN_KEY_CHECKS=0; DROP DATABASE "+other) })
		seedMySQL(t, database, fmt.Sprintf(declaredKeysTables, other)+`
CREATE UNIQUE INDEX regions_name_prefix ON regions (name(10));
CREATE UNIQUE INDEX regions_name_lower ON regions ((lower(name)));`)
		d, err := discoverDatabase(t, kindOf(t, local, "mysql"), base(database), "helix")
		if err != nil {
			t.Fatal(err)
		}
		assertDeclaredKeys(t, d, other)
	})
	// InnoDB always estimates, 0 for an empty table; ANALYZE refreshes the
	// estimate information_schema caches. A 0 may be a cached estimate of a
	// table filled since, so it is no estimate.
	t.Run("reports each table's row estimate", func(t *testing.T) {
		database := mysqlFixture(t)
		seedMySQL(t, database, "INSERT INTO customers VALUES (1, 'a@x'), (2, 'b@x'); INSERT INTO orders VALUES (1, 1, 5), (2, 2, 7), (3, 1, 9); ANALYZE TABLE customers, orders, notes")
		d, err := discoverDatabase(t, kindOf(t, local, "mysql"), base(database), "helix")
		if err != nil {
			t.Fatal(err)
		}
		customers, orders, notes := findTable(t, d, "customers"), findTable(t, d, "orders"), findTable(t, d, "notes")
		if customers.EstimatedRows == nil || *customers.EstimatedRows < 1 || orders.EstimatedRows == nil || *orders.EstimatedRows < 1 ||
			notes.EstimatedRows != nil {
			t.Fatalf("estimates: customers %v, orders %v, notes %v", customers.EstimatedRows, orders.EstimatedRows, notes.EstimatedRows)
		}
	})
	// A chosen table must exist, so a typo fails at setup rather than at the first sync.
	t.Run("rejects a chosen table the database lacks", func(t *testing.T) {
		settings := base(mysqlFixture(t))
		settings["tables"] = []string{"orders", "invoices"}
		_, err := discoverDatabase(t, kindOf(t, local, "mysql"), settings, "helix")
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, `"invoices"`) {
			t.Fatalf("Discover error = %v, want the missing table named", err)
		}
	})
	t.Run("reports a wrong password as an authentication failure", func(t *testing.T) {
		_, err := discoverDatabase(t, kindOf(t, local, "mysql"), base("helix_provision_test"), "wrong")
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.HasPrefix(refusedErr.Message, "authentication failed") {
			t.Fatalf("Discover error = %v, want an authentication failure", err)
		}
	})
	// On a hosted deployment the guard is on, so a customer cannot point a connector at our network.
	t.Run("refuses a database inside our network", func(t *testing.T) {
		catalog := NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{})
		_, err := discoverDatabase(t, kindOf(t, catalog, "mysql"), base("helix_provision_test"), "helix")
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) {
			t.Fatalf("Discover error = %v, want InvalidError", err)
		}
	})
}

// postgresReader creates a login role that may only read schema and returns its name; its password is "reader".
func postgresReader(t *testing.T, schema string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, fmt.Sprintf("postgres://helix:helix@%s:%d/helix_connector_test?sslmode=disable", testPostgresHost, testPostgresPort))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	role := "reader_" + strings.TrimPrefix(schema, "connector_test_")
	if _, err := conn.Exec(ctx, fmt.Sprintf(`CREATE ROLE %[1]s LOGIN PASSWORD 'reader';
GRANT USAGE ON SCHEMA %[2]s TO %[1]s; GRANT SELECT ON ALL TABLES IN SCHEMA %[2]s TO %[1]s`, role, schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), fmt.Sprintf("DROP OWNED BY %[1]s; DROP ROLE %[1]s", role))
	})
	return role
}

func TestPostgresConnector(t *testing.T) {
	local := NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{})
	base := func(schema string) map[string]any {
		return map[string]any{
			"host": testPostgresHost, "port": testPostgresPort, "database": "helix_connector_test",
			"user": "helix", "schema": schema, "disable_tls": true,
		}
	}

	t.Run("reports tables, keys and columns of the schema", func(t *testing.T) {
		d, err := discoverDatabase(t, kindOf(t, local, "postgres"), base(postgresFixture(t)), "helix")
		if err != nil {
			t.Fatal(err)
		}
		assertCustomersAndOrders(t, d)
	})
	// information_schema hides constraints from a user with only SELECT; customers connect such users.
	t.Run("reports keys to a user that can only read", func(t *testing.T) {
		schema := postgresFixture(t)
		settings := base(schema)
		settings["user"] = postgresReader(t, schema)
		d, err := discoverDatabase(t, kindOf(t, local, "postgres"), settings, "reader")
		if err != nil {
			t.Fatal(err)
		}
		assertCustomersAndOrders(t, d)
	})
	// A composite key, two keys into one table and a key into another schema
	// each come whole under their names, to a user that can only read. A key
	// into a partitioned table is the parent's alone, never one per
	// partition, a partition's copy of its parent's key is the parent's, and
	// a NOT VALID key holds nothing of the rows already there. A unique index
	// over an expression or some rows only is no key of its values, and its
	// INCLUDE columns are no part of one.
	t.Run("reports each key whole, keys into other schemas and unique keys", func(t *testing.T) {
		schema := postgresFixture(t)
		other := schema + "_other"
		seedPostgres(t, schema, "CREATE SCHEMA "+other+"; CREATE TABLE "+other+".accounts (id INT PRIMARY KEY)")
		t.Cleanup(func() { seedPostgres(t, schema, "DROP SCHEMA "+other+" CASCADE") })
		seedPostgres(t, schema, fmt.Sprintf(declaredKeysTables, other)+`
ALTER TABLE shipments ADD CONSTRAINT shipments_unchecked_fk FOREIGN KEY (billed_to) REFERENCES customers (id) NOT VALID;
CREATE UNIQUE INDEX regions_name_lower ON regions (lower(name));
CREATE UNIQUE INDEX regions_code_named ON regions (code) WHERE name IS NOT NULL;
CREATE UNIQUE INDEX regions_name_covering ON regions (name) INCLUDE (code);
CREATE TABLE events (id INT, at INT, PRIMARY KEY (id, at)) PARTITION BY RANGE (at);
CREATE TABLE events_a PARTITION OF events FOR VALUES FROM (0) TO (10);
CREATE TABLE events_b PARTITION OF events FOR VALUES FROM (10) TO (20);
CREATE TABLE marks (id INT PRIMARY KEY, event_id INT, event_at INT,
  CONSTRAINT marks_event_fk FOREIGN KEY (event_id, event_at) REFERENCES events (id, at));
CREATE TABLE logs (id INT, at INT, customer_id INT, CONSTRAINT logs_customer_fk FOREIGN KEY (customer_id) REFERENCES customers (id))
  PARTITION BY RANGE (at);
CREATE TABLE logs_a PARTITION OF logs FOR VALUES FROM (0) TO (10);`)
		settings := base(schema)
		settings["user"] = postgresReader(t, schema)
		d, err := discoverDatabase(t, kindOf(t, local, "postgres"), settings, "reader")
		if err != nil {
			t.Fatal(err)
		}
		assertDeclaredKeys(t, d, other)
		wantMarks := []ForeignKey{
			{Constraint: "marks_event_fk", Column: "event_id", ReferencedTable: "events", ReferencedColumn: "id"},
			{Constraint: "marks_event_fk", Column: "event_at", ReferencedTable: "events", ReferencedColumn: "at"},
		}
		if marks := findTable(t, d, "marks"); !slices.Equal(marks.ForeignKeys, wantMarks) {
			t.Fatalf("marks foreign keys = %+v", marks.ForeignKeys)
		}
		if logs := findTable(t, d, "logs"); !slices.Equal(logs.ForeignKeys, []ForeignKey{
			{Constraint: "logs_customer_fk", Column: "customer_id", ReferencedTable: "customers", ReferencedColumn: "id"},
		}) {
			t.Fatalf("logs foreign keys = %+v", logs.ForeignKeys)
		}
		if slices.Contains(tableNames(d), "logs_a") {
			t.Fatalf("tables = %v, want no partitions unless chosen", tableNames(d))
		}
		// A partition is listed once chosen, without its parent's key.
		settings["tables"] = []string{"logs", "logs_a"}
		d, err = discoverDatabase(t, kindOf(t, local, "postgres"), settings, "reader")
		if err != nil {
			t.Fatal(err)
		}
		if part := findTable(t, d, "logs_a"); len(part.ForeignKeys) != 0 {
			t.Fatalf("a partition's foreign keys = %+v", part.ForeignKeys)
		}
	})
	// A table never analyzed has no estimate (reltuples -1), not an estimate
	// of none; once analyzed, a reader sees what the planner counted.
	t.Run("reports a row estimate only once the table is analyzed", func(t *testing.T) {
		schema := postgresFixture(t)
		seedPostgres(t, schema, "INSERT INTO customers VALUES (1, 'a@x'), (2, 'b@x'); INSERT INTO orders VALUES (1, 1, 5), (2, 2, 7), (3, 1, 9); ANALYZE customers; ANALYZE orders")
		settings := base(schema)
		settings["user"] = postgresReader(t, schema)
		d, err := discoverDatabase(t, kindOf(t, local, "postgres"), settings, "reader")
		if err != nil {
			t.Fatal(err)
		}
		customers, orders, notes := findTable(t, d, "customers"), findTable(t, d, "orders"), findTable(t, d, "notes")
		if customers.EstimatedRows == nil || *customers.EstimatedRows != 2 || orders.EstimatedRows == nil || *orders.EstimatedRows != 3 ||
			notes.EstimatedRows != nil {
			t.Fatalf("estimates: customers %v, orders %v, notes %v", customers.EstimatedRows, orders.EstimatedRows, notes.EstimatedRows)
		}
	})
	// An analyzed empty table reads 0 over no pages, as a never-analyzed one
	// did before PostgreSQL 14: unknown, never "about 0 rows". A partitioned
	// table sums its leaf partitions' estimates, at any depth, leaving out
	// the ones never analyzed, and is unknown while none is known. Its
	// partitions, whose rows it reads, are listed only when the settings name them.
	t.Run("estimates partitioned tables from their partitions, and no pages as unknown", func(t *testing.T) {
		schema := postgresFixture(t)
		seedPostgres(t, schema, `CREATE TABLE events (id INT PRIMARY KEY) PARTITION BY RANGE (id);
CREATE TABLE events_low PARTITION OF events FOR VALUES FROM (0) TO (100);
CREATE TABLE events_high PARTITION OF events FOR VALUES FROM (100) TO (1000) PARTITION BY RANGE (id);
CREATE TABLE events_high_a PARTITION OF events_high FOR VALUES FROM (100) TO (500);
CREATE TABLE events_high_b PARTITION OF events_high FOR VALUES FROM (500) TO (1000);
CREATE TABLE events_later PARTITION OF events FOR VALUES FROM (1000) TO (2000);
CREATE TABLE fresh (id INT PRIMARY KEY) PARTITION BY RANGE (id);
CREATE TABLE fresh_all PARTITION OF fresh FOR VALUES FROM (0) TO (100);
INSERT INTO events SELECT generate_series(0, 99); INSERT INTO events SELECT generate_series(100, 149); INSERT INTO events SELECT generate_series(500, 524);
INSERT INTO fresh VALUES (1);
ANALYZE events_low; ANALYZE events_high_a; ANALYZE events_high_b; ANALYZE customers`)
		d, err := discoverDatabase(t, kindOf(t, local, "postgres"), base(schema), "helix")
		if err != nil {
			t.Fatal(err)
		}
		if got := tableNames(d); !slices.Equal(got, []string{"customers", "events", "fresh", "notes", "orders"}) {
			t.Fatalf("tables = %v, want no partitions", got)
		}
		// A test names the partitions it leaves out, which a connection
		// that read them before no longer reads.
		left := "partitions aren't read as tables of their own, since their partitioned tables read their rows: " +
			"events_high, events_high_a, events_high_b, events_later, events_low, and 1 more. One a connection read before is read no longer; choose it by name to keep it"
		if !slices.Equal(d.Warnings, []string{left}) {
			t.Fatalf("warnings = %q", d.Warnings)
		}
		events, fresh, customers := findTable(t, d, "events"), findTable(t, d, "fresh"), findTable(t, d, "customers")
		if events.EstimatedRows == nil || *events.EstimatedRows != 175 || fresh.EstimatedRows != nil || customers.EstimatedRows != nil {
			t.Fatalf("estimates: events %v, fresh %v, customers %v", events.EstimatedRows, fresh.EstimatedRows, customers.EstimatedRows)
		}
		settings := base(schema)
		settings["tables"] = []string{"events_high", "events_later"}
		d, err = discoverDatabase(t, kindOf(t, local, "postgres"), settings, "helix")
		if err != nil {
			t.Fatal(err)
		}
		high, later := findTable(t, d, "events_high"), findTable(t, d, "events_later")
		if high.EstimatedRows == nil || *high.EstimatedRows != 75 || later.EstimatedRows != nil || slices.Contains(tableNames(d), "events_low") || len(d.Warnings) != 0 {
			t.Fatalf("chosen partitions: %v, events_high %v, events_later %v", tableNames(d), high.EstimatedRows, later.EstimatedRows)
		}
		// A partition a cursor column names is listed under every table, so
		// a connector that follows one keeps discovering.
		settings = base(schema)
		settings["cursor_columns"] = map[string]string{"events_later": "id"}
		d, err = discoverDatabase(t, kindOf(t, local, "postgres"), settings, "helix")
		if err != nil {
			t.Fatal(err)
		}
		if got := tableNames(d); !slices.Equal(got, []string{"customers", "events", "events_later", "fresh", "notes", "orders"}) {
			t.Fatalf("tables with a partition's cursor column = %v", got)
		}
		left = "partitions aren't read as tables of their own, since their partitioned tables read their rows: " +
			"events_high, events_high_a, events_high_b, events_low, fresh_all. One a connection read before is read no longer; choose it by name to keep it"
		if !slices.Equal(d.Warnings, []string{left}) {
			t.Fatalf("warnings with a partition's cursor column = %q", d.Warnings)
		}
	})
	// The server's own refusal is worded by its SQLSTATE.
	t.Run("words a database the server lacks", func(t *testing.T) {
		settings := base(postgresFixture(t))
		settings["database"] = "no_such_database"
		_, err := discoverDatabase(t, kindOf(t, local, "postgres"), settings, "helix")
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || refusedErr.Message != "the server has no such database; check the database name, then test again" {
			t.Fatalf("Discover error = %v", err)
		}
	})
	// TLS is on unless turned off; a server without it must fail, never fall back to plaintext.
	t.Run("does not fall back to plaintext when tls is on", func(t *testing.T) {
		settings := base(postgresFixture(t))
		delete(settings, "disable_tls")
		_, err := discoverDatabase(t, kindOf(t, local, "postgres"), settings, "helix")
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) {
			t.Fatalf("Discover error = %v, want RefusedError", err)
		}
	})
	t.Run("refuses a database inside our network", func(t *testing.T) {
		catalog := NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{})
		_, err := discoverDatabase(t, kindOf(t, catalog, "postgres"), base("public"), "helix")
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) {
			t.Fatalf("Discover error = %v, want InvalidError", err)
		}
	})
}

// A PostgreSQL refusal is worded by its SQLSTATE, never by its text, which
// names the host and user and says whether the connection used TLS: a
// pg_hba.conf rejection of a TLS connection is the address, not the CA.
func TestPostgresConnectFailure(t *testing.T) {
	for _, c := range []struct {
		code, message, want string
	}{
		{"28000", `no pg_hba.conf entry for host "203.0.113.9", user "auth_ssl_reader", database "shop", SSL encryption`,
			"the server refused this user from Helix's address (pg_hba.conf or a firewall)"},
		{"28000", `no pg_hba.conf entry for host "203.0.113.9", user "reader", database "shop", SSL on`, "allow Helix's outbound addresses"},
		{"28000", `no pg_hba.conf entry for host "203.0.113.9", user "reader", database "shop", no encryption`,
			"the server refused a connection without TLS; require TLS"},
		{"28000", `no pg_hba.conf entry for host "203.0.113.9", user "reader", database "shop", SSL off`, "a connection without TLS"},
		{"28000", `pg_hba.conf rejects connection for host "203.0.113.9", user "reader", database "shop", SSL encryption`,
			"allow Helix's outbound addresses"},
		{"28000", `role "raeder" does not exist`, "authentication failed; check the username, password and that the role may log in"},
		{"28000", `role "reader" is not permitted to log in`, "that the role may log in"},
		{"28P01", `password authentication failed for user "tls_user"`, "authentication failed; check the username, password"},
		{"3D000", `database "ssl_db" does not exist`, "the server has no such database"},
		{"42501", `permission denied for table orders`, "the user lacks a privilege it needs"},
		{"53300", `too many connections for role "reader"`, "no connection free for this user"},
		{"57014", `canceling statement due to statement timeout`, "as its statement_timeout does"},
		{"XX000", `Tenant or user not found`, "could not connect; check the host, port and connection settings"},
	} {
		err := connectFailure(fmt.Errorf("connect: %w", &pgconn.PgError{Severity: "FATAL", Code: c.code, Message: c.message}))
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, c.want) {
			t.Errorf("%s %q = %v, want %q", c.code, c.message, err, c.want)
		}
	}
	// Errors before the server answers keep their words.
	if err := connectFailure(errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority")); !strings.Contains(err.Error(), "TLS verification failed") {
		t.Errorf("x509 = %v", err)
	}
}
