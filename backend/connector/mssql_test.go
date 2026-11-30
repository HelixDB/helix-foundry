package connector

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The test SQL Server comes from compose.test.yaml, as the other databases do.
const (
	testMSSQLPort     = 1434
	testMSSQLPassword = "Helix-test-1"
)

// mssqlFixture creates a database holding customersAndOrders and returns its
// name and a connection to it.
func mssqlFixture(t *testing.T) (string, *sql.DB) {
	t.Helper()
	open := func(database string) *sql.DB {
		db, err := sql.Open("sqlserver", fmt.Sprintf("sqlserver://sa:%s@127.0.0.1:%d?database=%s&encrypt=disable", testMSSQLPassword, testMSSQLPort, database))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	root := open("master")
	name := fmt.Sprintf("connector_test_%d", time.Now().UnixNano())
	if _, err := root.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatalf("create test database (are the test databases up? compose.test.yaml): %v", err)
	}
	t.Cleanup(func() {
		_, _ = root.Exec("ALTER DATABASE " + name + " SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE " + name)
	})
	db := open(name)
	if _, err := db.Exec(customersAndOrders); err != nil {
		t.Fatal(err)
	}
	return name, db
}

func TestMSSQLConnector(t *testing.T) {
	local := NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{})
	base := func(database string) map[string]any {
		return map[string]any{"host": "127.0.0.1", "port": testMSSQLPort, "database": database, "user": "sa", "disable_tls": true}
	}

	t.Run("reports tables, keys and columns of the schema", func(t *testing.T) {
		name, _ := mssqlFixture(t)
		d, err := discoverDatabase(t, kindOf(t, local, "mssql"), base(name), testMSSQLPassword)
		if err != nil {
			t.Fatal(err)
		}
		assertCustomersAndOrders(t, d)
	})
	t.Run("defaults to port 1433 and the dbo schema, and reads in full only", func(t *testing.T) {
		kind := kindOf(t, local, "mssql")
		prepared, err := kind.Prepare(Source{Settings: json.RawMessage(`{"host":"db.example.com","database":"app","user":"reader"}`), Secret: "p"})
		if err != nil {
			t.Fatal(err)
		}
		var s DatabaseSettings
		if err := json.Unmarshal(prepared, &s); err != nil || s.Port != 1433 || s.Schema != "dbo" {
			t.Fatalf("prepared = %s (%v)", prepared, err)
		}
		_, err = kind.Prepare(Source{Settings: json.RawMessage(`{"host":"h","database":"d","user":"u","cursor_columns":{"orders":"updated_at"}}`), Secret: "p"})
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) {
			t.Fatalf("Prepare error = %v, want InvalidError for cursor columns", err)
		}
	})
	t.Run("rejects a chosen table the database lacks", func(t *testing.T) {
		name, _ := mssqlFixture(t)
		settings := base(name)
		settings["tables"] = []string{"orders", "invoices"}
		_, err := discoverDatabase(t, kindOf(t, local, "mssql"), settings, testMSSQLPassword)
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, `"invoices"`) {
			t.Fatalf("Discover error = %v, want the missing table named", err)
		}
	})
	t.Run("reports a wrong password as an authentication failure", func(t *testing.T) {
		_, err := discoverDatabase(t, kindOf(t, local, "mssql"), base("master"), "wrong")
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.HasPrefix(refusedErr.Message, "authentication failed") {
			t.Fatalf("Discover error = %v, want an authentication failure", err)
		}
	})
	// The image's certificate is self-signed, so a verified connection must fail as TLS, not as a login.
	t.Run("reports an untrusted certificate as a TLS failure", func(t *testing.T) {
		settings := base("master")
		delete(settings, "disable_tls")
		_, err := discoverDatabase(t, kindOf(t, local, "mssql"), settings, testMSSQLPassword)
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.HasPrefix(refusedErr.Message, "TLS verification failed") {
			t.Fatalf("Discover error = %v, want a TLS failure", err)
		}
	})
	t.Run("refuses a database inside our network", func(t *testing.T) {
		catalog := NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{})
		for _, host := range []string{"127.0.0.1", "localhost"} {
			settings := base("master")
			settings["host"] = host
			_, err := discoverDatabase(t, kindOf(t, catalog, "mssql"), settings, testMSSQLPassword)
			var invalidErr *InvalidError
			if !errors.As(err, &invalidErr) {
				t.Fatalf("Discover of %s error = %v, want InvalidError", host, err)
			}
		}
	})
	t.Run("reads each row as one JSON object, whatever its columns", func(t *testing.T) {
		name, db := mssqlFixture(t)
		if _, err := db.Exec(`CREATE TABLE odd ([id] BIGINT PRIMARY KEY, [a.b] NVARCHAR(50), [say "hi"] BIT, [we]]ird] DATETIME2(3),
  at DATETIMEOFFSET(3), amount DECIMAL(10,2), place GEOGRAPHY, node HIERARCHYID, anything SQL_VARIANT, bytes VARBINARY(4),
  uid UNIQUEIDENTIFIER, missing INT, big NVARCHAR(MAX));
INSERT INTO odd VALUES (9007199254740993, N'dotted "é"', 1, '2024-03-01T12:30:00.123', '2024-03-01T12:30:00.123+02:00', 12.50,
  geography::Point(47.6, -122.3, 4326), '/1/2/', CAST(7 AS INT), 0x01020304, '6F9619FF-8B86-D011-B42D-00C04FC964FF', NULL,
  REPLICATE(CAST(N'x' AS NVARCHAR(MAX)), 10000))`); err != nil {
			t.Fatal(err)
		}
		kind, src := kindOf(t, local, "mssql"), Source{Secret: testMSSQLPassword}
		raw, _ := json.Marshal(base(name))
		var err error
		if src.Settings, err = kind.Prepare(Source{Settings: raw, Secret: src.Secret}); err != nil {
			t.Fatal(err)
		}
		d, err := kind.Discover(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		var rows postgresRawRows
		if _, err := kind.Sync(context.Background(), src, findTable(t, d, "odd"), &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows.rows) != 1 {
			t.Fatalf("rows = %v", rows.rows)
		}
		var row map[string]any
		dec := json.NewDecoder(strings.NewReader(rows.rows[0]))
		dec.UseNumber()
		if err := dec.Decode(&row); err != nil {
			t.Fatalf("row is not JSON: %v\n%s", err, rows.rows[0])
		}
		want := map[string]any{
			"id": json.Number("9007199254740993"), "a.b": `dotted "é"`, `say "hi"`: true, "we]ird": "2024-03-01T12:30:00.123",
			"at": "2024-03-01T12:30:00.123+02:00", "amount": json.Number("12.50"), "place": "POINT (-122.3 47.6)", "node": "/1/2/",
			"anything": "7", "bytes": "AQIDBA==", "uid": "6F9619FF-8B86-D011-B42D-00C04FC964FF", "missing": nil,
			"big": strings.Repeat("x", 10000),
		}
		if len(row) != len(want) {
			t.Fatalf("row = %s", rows.rows[0])
		}
		for column, value := range want {
			if row[column] != value {
				t.Errorf("%s = %#v, want %#v", column, row[column], value)
			}
		}
	})
}
