package syncer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// mysqlDatabaseFixture is a syncer over a MySQL connector, on a plan that
// reads the binary log, reading a fresh database that statements made as a
// user of its own with grants on it (DB and USER in both stand for its
// database and its user); settings are added to the connector's. exec runs
// SQL in the database as root.
func mysqlDatabaseFixture(t *testing.T, settings, statements, grants string) (f fixture, database string, exec func(string)) {
	t.Helper()
	dsn := os.Getenv("HELIX_TEST_ROOT_DSN")
	if dsn == "" {
		t.Skip("no test MySQL: set HELIX_TEST_ROOT_DSN")
	}
	server, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(server.Addr)
	if err != nil {
		t.Fatal(err)
	}
	server.MultiStatements = true
	root, err := sql.Open("mysql", server.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	root.SetMaxOpenConns(1)
	suffix := time.Now().UnixNano()
	database, user := fmt.Sprintf("syncer_test_%d", suffix), fmt.Sprintf("reader_%d", suffix%1_000_000_000)
	exec = func(statements string) {
		t.Helper()
		if _, err := root.Exec("USE " + database + ";" + strings.NewReplacer("DB", database, "USER", "'"+user+"'@'%'").Replace(statements)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := root.Exec("CREATE DATABASE " + database + "; CREATE USER '" + user + "'@'%' IDENTIFIED BY 'reader'"); err != nil {
		t.Fatalf("create test database (are the test databases up? compose.test.yaml): %v", err)
	}
	t.Cleanup(func() {
		_, _ = root.Exec("DROP DATABASE " + database)
		_, _ = root.Exec("DROP USER '" + user + "'@'%'")
		_ = root.Close()
	})
	exec(statements)
	exec(grants)
	f = newFixture(t, "http://unused", "mysql", fmt.Sprintf(`{"host":%q,"port":%s,"database":%q,"user":%q,"disable_tls":true%s}`,
		host, port, database, user, settings), plan{code: "max"})
	c := f.store.connectors["conn-1"]
	if c.SecretCiphertext, c.SecretKeyID, err = f.syncer.Keys.Seal([]byte("reader"), connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	return f, database, exec
}

// A table whose grant is gone keeps the rows a sync stored, and the sync
// names it; one the source dropped goes, and losing every table is refused.
func TestSyncerMySQLLostGrant(t *testing.T) {
	ctx := context.Background()
	f, _, exec := mysqlDatabaseFixture(t, "", `CREATE TABLE a (id INT PRIMARY KEY); CREATE TABLE b (id INT PRIMARY KEY); CREATE TABLE c (id INT PRIMARY KEY);
INSERT INTO a VALUES (1); INSERT INTO b VALUES (1); INSERT INTO c VALUES (1)`, "GRANT SELECT ON a TO USER; GRANT SELECT ON b TO USER; GRANT SELECT ON c TO USER")
	tables := func(want ...string) {
		t.Helper()
		if got := slices.Sorted(maps.Keys(f.store.tables)); !slices.Equal(got, want) {
			t.Fatalf("stored tables = %v, want %v", got, want)
		}
	}
	if _, err := f.syncer.Run(ctx, newSync("sync-1")); err != nil {
		t.Fatal(err)
	}
	tables("a", "b", "c")
	exec("REVOKE SELECT ON a FROM USER; DROP TABLE b; INSERT INTO a VALUES (2); INSERT INTO c VALUES (2)")
	var failure *Failure
	if _, err := f.syncer.Run(ctx, newSync("sync-2")); !errors.As(err, &failure) || !failure.TablesFailed ||
		failure.Message != "table a can't be synced: the user may no longer SELECT from it; the other tables synced" {
		t.Fatalf("Run error = %v, want table a failed alone", err)
	}
	tables("a", "c")
	if a, c := f.snapshotRows(t, "a"), f.snapshotRows(t, "c"); len(a) != 1 || len(c) != 2 {
		t.Fatalf("a = %v, c = %v, want a as it was and c read", a, c)
	}
	exec("GRANT SELECT ON a TO USER")
	if _, err := f.syncer.Run(ctx, newSync("sync-3")); err != nil {
		t.Fatal(err)
	}
	if a := f.snapshotRows(t, "a"); len(a) != 2 {
		t.Fatalf("a = %v, want it read again", a)
	}
	// CREATE alone lets the user open the database and see no table of it.
	exec("REVOKE SELECT ON a FROM USER; REVOKE SELECT ON c FROM USER; GRANT CREATE ROUTINE ON DB.* TO USER")
	if _, err := f.syncer.Run(ctx, newSync("sync-4")); !errors.As(err, &failure) || failure.TablesFailed || failure.Permanent ||
		!strings.Contains(failure.Message, "has no table the user can see") {
		t.Fatalf("Run error = %v, want the sync refused", err)
	}
	tables("a", "c")
}

// Deleting a customer takes its orders with it, a cascade the binary log
// says nothing of: the sync that reads the log must still leave the orders
// stored as the source has them, and the next one reads changes again.
func TestSyncerMySQLCascade(t *testing.T) {
	f, _, exec := mysqlDatabaseFixture(t, fmt.Sprintf(`,"cdc":{"enabled":true,"server_id":%d}`, uint32(time.Now().UnixNano())|1),
		`CREATE TABLE customers (id INT PRIMARY KEY); CREATE TABLE orders (id INT PRIMARY KEY, customer_id INT, FOREIGN KEY (customer_id) REFERENCES customers (id) ON DELETE CASCADE);
INSERT INTO customers VALUES (1), (2); INSERT INTO orders VALUES (10, 1), (11, 1), (20, 2)`, "GRANT SELECT ON DB.* TO USER; GRANT REPLICATION SLAVE, REPLICATION CLIENT ON *.* TO USER")
	holds := func(id string, mode model.ConnectorSyncMode, customers, orders []string) {
		t.Helper()
		if res := f.run(t, id); res.Mode != mode {
			t.Fatalf("%s read in mode %s, want %s", id, res.Mode, mode)
		}
		if c, o := f.snapshotRows(t, "customers"), f.snapshotRows(t, "orders"); !slices.Equal(c, customers) || !slices.Equal(o, orders) {
			t.Fatalf("customers = %v, orders = %v; want %v and %v", c, o, customers, orders)
		}
	}
	holds("sync-1", model.ConnectorSyncFull, []string{`{"id": 1}`, `{"id": 2}`},
		[]string{`{"id": 10, "customer_id": 1}`, `{"id": 11, "customer_id": 1}`, `{"id": 20, "customer_id": 2}`})
	exec("DELETE FROM customers WHERE id = 1")
	holds("sync-2", model.ConnectorSyncChanges, []string{`{"id": 2}`}, []string{`{"id": 20, "customer_id": 2}`})
	exec("INSERT INTO orders VALUES (21, 2)")
	holds("sync-3", model.ConnectorSyncChanges, []string{`{"id": 2}`}, []string{`{"id": 20, "customer_id": 2}`, `{"id": 21, "customer_id": 2}`})
}
