package syncer

import (
	"database/sql"
	"fmt"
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
	}
	settings := fmt.Sprintf(`{"host":%q,"port":%d,"service_name":%q,"user":%q,"disable_tls":true,"schemas":[%q],"cursor_columns":%s}`,
		host, port, service, name, name, strings.ReplaceAll(cursors, "$S", name))
	return newFixture(t, "http://unused", "oracle", settings, plan{code: code}), exec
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

// Oracle is a Pro kind, so a Free workspace's sync is refused.
func TestOracleNeedsPro(t *testing.T) {
	f, _ := oracleFixture(t, "free", `{}`)
	if _, err := f.syncer.Run(t.Context(), f.sync); err == nil {
		t.Fatal("a Free workspace synced Oracle")
	}
}
