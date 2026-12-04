package syncer

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
	_ "github.com/microsoft/go-mssqldb" // the sqlserver driver, to seed the test database
)

// sqlserverFixture is a syncer over a SQL Server connector reading a fresh
// database of compose.test.yaml's server (HELIX_TEST_SQLSERVER), as a login
// whose password is the fixture's sealed secret; exec runs SQL in it as sa.
func sqlserverFixture(t *testing.T, code, cursors string) (fixture, func(string)) {
	t.Helper()
	addr := os.Getenv("HELIX_TEST_SQLSERVER")
	if addr == "" {
		t.Skip("HELIX_TEST_SQLSERVER is not set (compose.test.yaml's sqlserver: 127.0.0.1:1434)")
	}
	open := func(database string) *sql.DB {
		dsn := url.URL{Scheme: "sqlserver", User: url.UserPassword("sa", "Helix-test-1"), Host: addr,
			RawQuery: url.Values{"database": {database}, "encrypt": {"disable"}}.Encode()}
		db, err := sql.Open("sqlserver", dsn.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	master := open("master")
	name := fmt.Sprintf("syncer_test_%d", time.Now().UnixNano())
	for _, stmt := range []string{"CREATE DATABASE " + name, "CREATE LOGIN " + name + " WITH PASSWORD = 'sk_test_abc', CHECK_POLICY = OFF"} {
		if _, err := master.Exec(stmt); err != nil {
			t.Fatalf("%s (is compose.test.yaml's sqlserver up?): %v", stmt, err)
		}
	}
	t.Cleanup(func() {
		_, _ = master.Exec("ALTER DATABASE " + name + " SET SINGLE_USER WITH ROLLBACK IMMEDIATE")
		_, _ = master.Exec("DROP DATABASE " + name)
		_, _ = master.Exec("DROP LOGIN " + name)
	})
	db := open(name)
	exec := func(batch string) {
		t.Helper()
		if _, err := db.Exec(batch); err != nil {
			t.Fatalf("%s: %v", batch, err)
		}
	}
	exec("CREATE USER " + name + " FOR LOGIN " + name + "; ALTER ROLE db_datareader ADD MEMBER " + name)
	host, port, _ := strings.Cut(addr, ":")
	settings := fmt.Sprintf(`{"host":%q,"port":%s,"database":%q,"user":%q,"schema":"dbo","disable_tls":true,"cursor_columns":%s}`,
		host, port, name, name, cursors)
	return newFixture(t, "http://unused", "sqlserver", settings, plan{code: code}), exec
}

// TestSQLServerSyncs runs SQL Server through the syncer: Pro reads every
// table in full, then follows the table with a rowversion cursor by change
// reads (a new and an updated row merge, the others stay) while the table
// without one is read in full again.
func TestSQLServerSyncs(t *testing.T) {
	f, exec := sqlserverFixture(t, "pro", `{"orders":"rv"}`)
	exec(`CREATE TABLE customers (id INT PRIMARY KEY, name NVARCHAR(50));
CREATE TABLE orders (id INT PRIMARY KEY, customer_id INT REFERENCES customers (id), total MONEY, rv ROWVERSION);
INSERT INTO customers VALUES (1, N'Ada'), (2, N'Grace');
INSERT INTO orders (id, customer_id, total) VALUES (1, 1, 10.50), (2, 2, 20.00);`)
	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || len(f.store.tables) != 2 {
		t.Fatalf("mode = %s, tables = %d", res.Mode, len(f.store.tables))
	}
	if f.store.connectors["conn-1"].ChangeCursor == nil {
		t.Fatal("the full read stored no change cursor")
	}
	if rows := f.snapshotRows(t, "customers"); !slices.Equal(rows, []string{`{"id":1,"name":"Ada"}`, `{"id":2,"name":"Grace"}`}) {
		t.Fatalf("customers = %v", rows)
	}
	exec(`UPDATE orders SET total = 11.25 WHERE id = 1; INSERT INTO orders (id, customer_id, total) VALUES (3, 2, 30.00);
UPDATE customers SET name = N'Ada L' WHERE id = 1`)
	res = f.run(t, "sync-2")
	if res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	orders := f.snapshotRows(t, "orders")
	for i, row := range orders {
		orders[i] = regexp.MustCompile(`,"rv":"[^"]+"`).ReplaceAllString(row, "")
	}
	if !slices.Equal(orders, []string{`{"id":1,"customer_id":1,"total":"11.2500"}`, `{"id":2,"customer_id":2,"total":"20.0000"}`,
		`{"id":3,"customer_id":2,"total":"30.0000"}`}) {
		t.Fatalf("orders = %v", orders)
	}
	if rows := f.snapshotRows(t, "customers"); !slices.Contains(rows, `{"id":1,"name":"Ada L"}`) {
		t.Fatalf("customers = %v", rows)
	}
}

// Free reads in full only: it allows no cursor capture, and SQL Server is a
// Pro kind, so a Free workspace's sync is refused.
func TestSQLServerNeedsPro(t *testing.T) {
	f, _ := sqlserverFixture(t, "free", `{}`)
	if _, err := f.syncer.Run(t.Context(), f.sync); err == nil {
		t.Fatal("a Free workspace synced SQL Server")
	}
}
