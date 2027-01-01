package connector

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// A foreign key's cascade changes the child's rows and logs only the
// parent's, so a change read must read in full each table one may have
// reached, and none it can't have. Whatever it does, each followed table
// must end as the source has it.
func TestMySQLCascades(t *testing.T) {
	ctx := context.Background()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mysql")
	reader := kind.(ChangeReader)
	// customers 1 and 2 each have an order, a note and a login; order 10 has
	// two lines, and its lines' parts reach shop 2. OTHER is a second database.
	const setup = `DROP TABLE notes, orders, customers;
CREATE TABLE customers (id INT PRIMARY KEY, code VARCHAR(10) UNIQUE, name VARCHAR(20));
CREATE TABLE orders (id INT PRIMARY KEY, customer_id INT, FOREIGN KEY (customer_id) REFERENCES customers (id) ON DELETE CASCADE);
CREATE TABLE order_lines (order_id INT, line INT, PRIMARY KEY (order_id, line), FOREIGN KEY (order_id) REFERENCES orders (id) ON DELETE CASCADE);
CREATE TABLE notes (id INT PRIMARY KEY, customer_id INT, FOREIGN KEY (customer_id) REFERENCES customers (id) ON DELETE SET NULL);
CREATE TABLE logins (id INT PRIMARY KEY, code VARCHAR(10) UNIQUE, FOREIGN KEY (code) REFERENCES customers (code) ON DELETE CASCADE ON UPDATE CASCADE);
CREATE TABLE sessions (id INT PRIMARY KEY, code VARCHAR(10), FOREIGN KEY (code) REFERENCES logins (code) ON DELETE SET NULL ON UPDATE CASCADE);
CREATE TABLE folders (id INT PRIMARY KEY, parent INT, FOREIGN KEY (parent) REFERENCES folders (id) ON DELETE CASCADE);
CREATE TABLE invoices (id INT PRIMARY KEY, customer_id INT, FOREIGN KEY (customer_id) REFERENCES customers (id) ON DELETE RESTRICT);
CREATE TABLE OTHER.regions (id INT PRIMARY KEY, name VARCHAR(20));
CREATE TABLE shops (id INT PRIMARY KEY, region INT, FOREIGN KEY (region) REFERENCES OTHER.regions (id) ON DELETE CASCADE ON UPDATE CASCADE);
CREATE TABLE OTHER.staff (id INT PRIMARY KEY, customer_id INT, FOREIGN KEY (customer_id) REFERENCES DB.customers (id) ON DELETE CASCADE);
CREATE TABLE shifts (id INT PRIMARY KEY, staff_id INT, FOREIGN KEY (staff_id) REFERENCES OTHER.staff (id) ON DELETE CASCADE);
INSERT INTO customers VALUES (1, 'a', 'Ada'), (2, 'b', 'Bob'), (3, 'c', 'Cy'); INSERT INTO orders VALUES (10, 1), (20, 2);
INSERT INTO order_lines VALUES (10, 1), (10, 2), (20, 1); INSERT INTO notes VALUES (1, 1), (2, 2);
INSERT INTO logins VALUES (1, 'a'), (2, 'b'); INSERT INTO sessions VALUES (1, 'a'), (2, 'b'); INSERT INTO folders VALUES (1, NULL), (2, 1), (3, 2), (4, NULL);
INSERT INTO invoices VALUES (1, 3); INSERT INTO OTHER.regions VALUES (1, 'north'), (2, 'south'); INSERT INTO shops VALUES (1, 1), (2, 2);
INSERT INTO OTHER.staff VALUES (1, 1), (2, 2); INSERT INTO shifts VALUES (1, 1), (2, 2);`
	tables := []Table{{Name: "customers", PrimaryKey: []string{"id"}}, {Name: "folders", PrimaryKey: []string{"id"}}, {Name: "invoices", PrimaryKey: []string{"id"}},
		{Name: "logins", PrimaryKey: []string{"id"}}, {Name: "notes", PrimaryKey: []string{"id"}}, {Name: "order_lines", PrimaryKey: []string{"order_id", "line"}},
		{Name: "orders", PrimaryKey: []string{"id"}}, {Name: "sessions", PrimaryKey: []string{"id"}}, {Name: "shifts", PrimaryKey: []string{"id"}}, {Name: "shops", PrimaryKey: []string{"id"}}}
	cases := []struct {
		name, change string
		// followed limits the tables read; empty reads every one.
		followed []string
		// reset are the tables read in full.
		reset []string
	}{
		{name: "a deleted parent, through every level below it, one of another database included", change: "DELETE FROM customers WHERE id = 1",
			reset: []string{"logins", "notes", "order_lines", "orders", "sessions", "shifts"}},
		{name: "a deleted parent the connection doesn't read", change: "DELETE FROM customers WHERE id = 1", followed: []string{"order_lines", "notes"},
			reset: []string{"notes", "order_lines"}},
		{name: "a deleted child, whose own children go", change: "DELETE FROM orders WHERE id = 10", reset: []string{"order_lines"}},
		{name: "a deleted row of a table that references itself", change: "DELETE FROM folders WHERE id = 1", reset: []string{"folders"}},
		{name: "a referenced column that changed, and the one that follows it", change: "UPDATE customers SET code = 'z' WHERE id = 1", reset: []string{"logins", "sessions"}},
		{name: "a parent of another database", change: "DELETE FROM OTHER.regions WHERE id = 1", reset: []string{"shops"}},
		{name: "a changed key of another database's parent", change: "UPDATE OTHER.regions SET id = 9 WHERE id = 1", reset: []string{"shops"}},
		{name: "a parent deleted with its rows written again", change: "DELETE FROM orders WHERE id = 10; INSERT INTO orders VALUES (10, 2); INSERT INTO order_lines VALUES (10, 7)",
			reset: []string{"order_lines"}},
		// What cascades to nothing costs nothing.
		{name: "a column no key references", change: "UPDATE customers SET name = 'Z'; UPDATE OTHER.regions SET name = 'east'"},
		{name: "new parents", change: "INSERT INTO customers VALUES (4, 'd', 'Di'); INSERT INTO OTHER.regions VALUES (3, 'west')"},
		{name: "a deleted row no key cascades from", change: "DELETE FROM sessions WHERE id = 1; DELETE FROM invoices WHERE id = 1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			database, other := mysqlFixture(t), fmt.Sprintf("connector_other_%d", time.Now().UnixNano())
			names := strings.NewReplacer("OTHER", other, "DB", database)
			seedMySQL(t, database, "CREATE DATABASE "+other)
			t.Cleanup(func() { seedMySQL(t, "mysql", "SET foreign_key_checks = 0; DROP DATABASE "+other) })
			seedMySQL(t, database, names.Replace(setup))
			var followed []Table
			for _, table := range tables {
				if len(tc.followed) == 0 || slices.Contains(tc.followed, table.Name) {
					followed = append(followed, table)
				}
			}
			src := mysqlSource(t, kind, map[string]any{"database": database, "cdc": map[string]any{"enabled": true}}, fmt.Sprintf("conn_%d", time.Now().UnixNano()))
			start, err := reader.Start(ctx, src, followed)
			if err != nil {
				t.Fatal(err)
			}
			copied := map[string]map[string]string{}
			for _, table := range followed {
				copied[table.Name] = mysqlFullRead(t, kind, src, table.Name, table.PrimaryKey...)
			}
			seedMySQL(t, database, names.Replace(tc.change))
			log := &mysqlChangeLog{}
			if _, err := reader.Changes(ctx, src, followed, start.Cursor, log); err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(maps.Keys(log.resets)); !slices.Equal(got, tc.reset) {
				t.Errorf("read in full = %v, want %v", log.resets, tc.reset)
			}
			for _, table := range followed {
				if _, reset := log.resets[table.Name]; reset {
					continue // the full read after the changes is the source's own
				}
				got, want := log.merge(t, table.Name, copied[table.Name], table.PrimaryKey...), mysqlFullRead(t, kind, src, table.Name, table.PrimaryKey...)
				if !maps.Equal(got, want) {
					t.Errorf("%s = %v, source has %v", table.Name, got, want)
				}
			}
		})
	}
}

// A parent the user may not read is named by its child's key, but its
// columns aren't: any update of it may be one that cascades.
func TestMySQLCascadeFromHiddenParent(t *testing.T) {
	ctx := context.Background()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mysql")
	reader := kind.(ChangeReader)
	database := mysqlFixture(t)
	user := fmt.Sprintf("reader_%d", time.Now().UnixNano()%1_000_000_000)
	seedMySQL(t, database, fmt.Sprintf(`CREATE TABLE logins (id INT PRIMARY KEY, customer_id INT, FOREIGN KEY (customer_id) REFERENCES customers (id) ON UPDATE CASCADE ON DELETE CASCADE);
INSERT INTO customers VALUES (1, 'a@b.c'); INSERT INTO logins VALUES (1, 1); CREATE USER '%[1]s'@'%%' IDENTIFIED BY 'reader';
GRANT SELECT ON logins TO '%[1]s'@'%%'; GRANT REPLICATION SLAVE, REPLICATION CLIENT ON *.* TO '%[1]s'@'%%'`, user))
	t.Cleanup(func() { seedMySQL(t, "mysql", "DROP USER '"+user+"'@'%'") })
	src := Source{Secret: "reader", ConnectorID: "conn_" + user, Captures: everyCapture, Settings: mustJSON(t, map[string]any{"host": "127.0.0.1", "port": 3307,
		"database": database, "user": user, "disable_tls": true, "cdc": map[string]any{"enabled": true}})}
	logins := []Table{{Name: "logins", PrimaryKey: []string{"id"}}}
	for _, change := range []string{"UPDATE customers SET id = 2", "DELETE FROM customers"} {
		start, err := reader.Start(ctx, src, logins)
		if err != nil {
			t.Fatal(err)
		}
		seedMySQL(t, database, change)
		log := &mysqlChangeLog{}
		next, err := reader.Changes(ctx, src, logins, start.Cursor, log)
		if err != nil {
			t.Fatal(err)
		}
		if log.resets["logins"] != "cascade" || !strings.Contains(string(next), "table logins was read in full: a change to customers may have cascaded to its rows") {
			t.Fatalf("%s: read in full = %v, cursor %s", change, log.resets, next)
		}
	}
}

// From 9.6 the server logs the rows it cascades to, unless it runs InnoDB's
// own foreign keys: only where it doesn't log them are the keys read.
func TestMySQLUnloggedCascades(t *testing.T) {
	for name, tc := range map[string]struct {
		variable [][]driver.Value
		want     map[mysqlTable][]mysqlCascade
	}{
		"before 9.6, and MariaDB":      {nil, map[mysqlTable][]mysqlCascade{{"db", "p"}: {{mysqlTable{"db", "c"}, []string{"a", "b"}, []string{"x", "y"}, "CASCADE", "RESTRICT"}}}},
		"9.6 with InnoDB's own keys":   {[][]driver.Value{{"innodb_native_foreign_keys", "ON"}}, map[mysqlTable][]mysqlCascade{{"db", "p"}: {{mysqlTable{"db", "c"}, []string{"a", "b"}, []string{"x", "y"}, "CASCADE", "RESTRICT"}}}},
		"9.6, which logs its cascades": {[][]driver.Value{{"innodb_native_foreign_keys", "OFF"}}, map[mysqlTable][]mysqlCascade{}},
	} {
		t.Run(name, func(t *testing.T) {
			db := answeredDB(func(query string, _ []any) ([][]driver.Value, error) {
				switch {
				case strings.Contains(query, "innodb_native_foreign_keys"):
					return tc.variable, nil
				case strings.Contains(query, "REFERENTIAL_CONSTRAINTS"):
					return [][]driver.Value{{"db", "c", "fk", "a", "db", "p", "x", "CASCADE", "RESTRICT"}, {"db", "c", "fk", "b", "db", "p", "y", "CASCADE", "RESTRICT"}}, nil
				}
				return nil, nil
			}).open(t)
			if got, err := mysqlUnloggedCascades(context.Background(), db); err != nil || !reflect.DeepEqual(got.byParent, tc.want) {
				t.Fatalf("cascades = %+v, %v; want %+v", got.byParent, err, tc.want)
			}
		})
	}
	t.Run("a server that doesn't say is no server without them", func(t *testing.T) {
		db := answeredDB(func(string, []any) ([][]driver.Value, error) { return nil, errors.New("no answer") }).open(t)
		if _, err := mysqlUnloggedCascades(context.Background(), db); err == nil {
			t.Fatal("a failed query read as no cascades")
		}
	})
}
