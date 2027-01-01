package syncer

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
	goora "github.com/sijms/go-ora/v2" // the oracle driver, to seed the test schema
)

// oracleFixture is a syncer over an Oracle connector reading a fresh schema
// of compose.test.yaml's Oracle Database Free (HELIX_TEST_ORACLE, its
// host:port/service; its profile is oracle), as that schema's user, whose
// password is the fixture's sealed secret; exec runs SQL in it as the user.
func oracleFixture(t *testing.T, code, cursors string) (fixture, func(string)) {
	t.Helper()
	f, _, exec := oracleReader(t, code, cursors, "$S")
	return f, exec
}

// oracleReader is oracleFixture's syncer reading schema as the fresh user $S,
// whom it also returns.
func oracleReader(t *testing.T, code, cursors, schema string) (fixture, string, func(string)) {
	t.Helper()
	addr := os.Getenv("HELIX_TEST_ORACLE")
	if addr == "" {
		t.Skip("HELIX_TEST_ORACLE is not set (compose.test.yaml's oracle, --profile oracle: 127.0.0.1:1523/FREEPDB1)")
	}
	hostPort, service, _ := strings.Cut(addr, "/")
	host, portText, _ := strings.Cut(hostPort, ":")
	port, _ := strconv.Atoi(portText)
	open := func(user, password string) *sql.DB {
		db, err := sql.Open("oracle", goora.BuildUrl(host, port, service, user, password, nil))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	system := open("system", "Helix-test-1")
	name := fmt.Sprintf("SYNCER_TEST_%d", time.Now().UnixNano()%1_000_000_000)
	for _, stmt := range []string{`CREATE USER ` + name + ` IDENTIFIED BY "sk_test_abc"`,
		"GRANT CREATE SESSION, CREATE TABLE, UNLIMITED TABLESPACE TO " + name} {
		if _, err := system.Exec(stmt); err != nil {
			t.Fatalf("%s (is compose.test.yaml's oracle up?): %v", stmt, err)
		}
	}
	t.Cleanup(func() { _, _ = system.Exec("DROP USER " + name + " CASCADE") })
	db := open(name, "sk_test_abc")
	exec := func(statement string) {
		t.Helper()
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		// A sync's read-only transaction can't read a table made in the last
		// few seconds (ORA-01466), so a new table is waited for.
		if rest, ok := strings.CutPrefix(statement, "CREATE TABLE "); ok {
			table, _, _ := strings.Cut(rest, " ")
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
				err := oracleReadOnly(t, db, table)
				if err == nil {
					break
				}
				if !strings.Contains(err.Error(), "ORA-01466") || time.Now().After(deadline) {
					t.Fatalf("read the new table %s: %v", table, err)
				}
			}
		}
	}
	settings := fmt.Sprintf(`{"host":%q,"port":%d,"service_name":%q,"user":%q,"disable_tls":true,"schemas":[%q],"cursor_columns":%s}`,
		host, port, service, name, schema, cursors)
	return newFixture(t, "http://unused", "oracle", strings.ReplaceAll(settings, "$S", name), plan{code: code}), name, exec
}

// oracleReadOnly reads table as a sync does, in a read-only transaction.
func oracleReadOnly(t *testing.T, db *sql.DB, table string) error {
	t.Helper()
	conn, err := db.Conn(t.Context())
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(t.Context(), "SET TRANSACTION READ ONLY"); err != nil {
		return err
	}
	var n int
	err = conn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&n)
	_, end := conn.ExecContext(t.Context(), "COMMIT")
	return errors.Join(err, end)
}

// TestOracleSyncs runs Oracle through the syncer: Pro reads every table in
// full, then follows the table with a NUMBER cursor by change reads (a new
// and an updated row merge, the others stay) while the table without one
// is read in full again.
func TestOracleSyncs(t *testing.T) {
	f, exec := oracleFixture(t, "pro", `{"$S.ORDERS":"VERSION"}`)
	exec("CREATE TABLE customers (id NUMBER(10) PRIMARY KEY, name VARCHAR2(50))")
	exec("CREATE TABLE orders (id NUMBER(10) PRIMARY KEY, customer_id NUMBER(10) REFERENCES customers (id), total NUMBER(12,2), version NUMBER NOT NULL)")
	exec("INSERT INTO customers VALUES (1, 'Ada')")
	exec("INSERT INTO customers VALUES (2, 'Grace')")
	exec("INSERT INTO orders VALUES (1, 1, 10.5, 1)")
	exec("INSERT INTO orders VALUES (2, 2, 20, 1)")
	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || len(f.store.tables) != 2 {
		t.Fatalf("mode = %s, tables = %d", res.Mode, len(f.store.tables))
	}
	if f.store.connectors["conn-1"].ChangeCursor == nil {
		t.Fatal("the full read stored no change cursor")
	}
	customers := func() []string {
		for name := range f.store.tables {
			if strings.HasSuffix(name, ".CUSTOMERS") {
				return f.snapshotRows(t, name)
			}
		}
		t.Fatal("no CUSTOMERS table")
		return nil
	}
	orders := func() []string {
		for name := range f.store.tables {
			if strings.HasSuffix(name, ".ORDERS") {
				return f.snapshotRows(t, name)
			}
		}
		t.Fatal("no ORDERS table")
		return nil
	}
	if rows := customers(); !slices.Equal(rows, []string{`{"ID":1,"NAME":"Ada"}`, `{"ID":2,"NAME":"Grace"}`}) {
		t.Fatalf("customers = %v", rows)
	}
	exec("UPDATE orders SET total = 11.25, version = 2 WHERE id = 1")
	exec("INSERT INTO orders VALUES (3, 2, 30, 2)")
	exec("UPDATE customers SET name = 'Ada L' WHERE id = 1")
	res = f.run(t, "sync-2")
	if res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	if rows := orders(); !slices.Equal(rows, []string{`{"ID":1,"CUSTOMER_ID":1,"TOTAL":"11.25","VERSION":2}`,
		`{"ID":2,"CUSTOMER_ID":2,"TOTAL":"20","VERSION":1}`, `{"ID":3,"CUSTOMER_ID":2,"TOTAL":"30","VERSION":2}`}) {
		t.Fatalf("orders = %v", rows)
	}
	if rows := customers(); !slices.Contains(rows, `{"ID":1,"NAME":"Ada L"}`) {
		t.Fatalf("customers = %v", rows)
	}
}

// TestOracleLostGrant runs syncs past a revoked grant, which hides another
// schema's table from the user as a DROP does, and Oracle doesn't say which
// it was: both tables keep their rows and are named, a table dropped while
// the user may read any of the schema's goes, and losing every table is
// refused.
func TestOracleLostGrant(t *testing.T) {
	_, owner, exec := oracleReader(t, "pro", "{}", "$S")
	f, user, _ := oracleReader(t, "pro", "{}", owner)
	for _, table := range []string{"a", "b", "c"} {
		exec("CREATE TABLE " + table + " (id NUMBER(10) PRIMARY KEY)")
		exec("INSERT INTO " + table + " VALUES (1)")
		exec("GRANT SELECT ON " + table + " TO " + user)
	}
	stored := func(want ...string) {
		t.Helper()
		for i := range want {
			want[i] = owner + "." + want[i]
		}
		if got := slices.Sorted(maps.Keys(f.store.tables)); !slices.Equal(got, want) {
			t.Fatalf("stored tables = %v, want %v", got, want)
		}
		for _, table := range want {
			if rows := f.snapshotRows(t, table); !slices.Equal(rows, []string{`{"ID":1}`}) {
				t.Fatalf("%s = %v, want its row kept", table, rows)
			}
		}
	}
	f.run(t, "sync-1")
	stored("A", "B", "C")

	exec("REVOKE SELECT ON a FROM " + user)
	exec("DROP TABLE b PURGE")
	var failure *Failure
	_, err := f.syncer.Run(t.Context(), newSync("sync-2"))
	if !errors.As(err, &failure) || !failure.TablesFailed {
		t.Fatalf("Run error = %v, want tables a and b failed alone", err)
	}
	for _, want := range []string{owner + ".A", owner + ".B", "doesn't say whether it was dropped or the user's SELECT on it revoked"} {
		if !strings.Contains(failure.Message, want) {
			t.Fatalf("Run error = %q, want %q in it", failure.Message, want)
		}
	}
	stored("A", "B", "C")

	// A privilege on the whole schema shows every table it has.
	exec("GRANT SELECT ANY TABLE ON SCHEMA " + owner + " TO " + user)
	f.run(t, "sync-3")
	stored("A", "C")

	exec("REVOKE SELECT ANY TABLE ON SCHEMA " + owner + " FROM " + user)
	exec("REVOKE SELECT ON c FROM " + user)
	if _, err := f.syncer.Run(t.Context(), newSync("sync-4")); !errors.As(err, &failure) || failure.TablesFailed {
		t.Fatalf("Run error = %v, want the sync refused", err)
	}
	stored("A", "C")
}
