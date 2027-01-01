package connector

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
)

// answeredDB is a database that answers each query with what answer returns:
// its rows, or an error. It stands for the servers these tests have none of.
type answeredDB func(query string, args []any) ([][]driver.Value, error)

func (a answeredDB) open(t *testing.T) *sql.DB {
	db := sql.OpenDB(a)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func (a answeredDB) Connect(context.Context) (driver.Conn, error) { return answeredConn{a}, nil }
func (a answeredDB) Driver() driver.Driver                        { return nil }

type answeredConn struct{ answer answeredDB }

func (c answeredConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not prepared") }
func (c answeredConn) Close() error                        { return nil }
func (c answeredConn) Begin() (driver.Tx, error)           { return nil, errors.New("no transaction") }

func (c answeredConn) QueryContext(_ context.Context, query string, named []driver.NamedValue) (driver.Rows, error) {
	args := make([]any, len(named))
	for i, a := range named {
		args[i] = a.Value
	}
	rows, err := c.answer(query, args)
	if err != nil {
		return nil, err
	}
	return &answeredRows{rows}, nil
}

type answeredRows struct{ rows [][]driver.Value }

func (r *answeredRows) Columns() []string {
	if len(r.rows) == 0 {
		return []string{"1"}
	}
	return make([]string, len(r.rows[0]))
}

func (r *answeredRows) Close() error { return nil }

func (r *answeredRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

// SQL Server's own numbers say which of two tables its catalog doesn't show
// is there; anything else it says is no answer, and no table goes on it.
func TestSQLServerDenied(t *testing.T) {
	var asked []string
	db := answeredDB(func(query string, _ []any) ([][]driver.Value, error) {
		asked = append(asked, query)
		switch {
		case strings.Contains(query, "revoked"):
			return nil, mssql.Error{Number: 229, Message: "The SELECT permission was denied on the object 'revoked'"}
		case strings.Contains(query, "columns"):
			return nil, mssql.Error{Number: 230, Message: "The SELECT permission was denied on the column 'id'"}
		case strings.Contains(query, "dropped"):
			return nil, mssql.Error{Number: 208, Message: "Invalid object name 'sales.dropped'."}
		case strings.Contains(query, "locked"):
			return nil, mssql.Error{Number: 1222, Message: "Lock request time out period exceeded."}
		}
		return nil, nil
	}).open(t)
	got, err := sqlserverDenied(context.Background(), db, "sales", []string{"revoked", "columns", "dropped", "now_a_view"})
	want := []Unavailable{{"revoked", "the user may no longer SELECT from it"}, {"columns", "the user may no longer SELECT from it"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("denied = %+v, %v; want %+v", got, err, want)
	}
	if asked[0] != "SELECT TOP (0) 1 FROM [sales].[revoked]" {
		t.Fatalf("asked %q", asked[0])
	}
	var refusedErr *RefusedError
	if _, err := sqlserverDenied(context.Background(), db, "sales", []string{"locked"}); !errors.As(err, &refusedErr) {
		t.Fatalf("error = %v, want the discovery refused", err)
	}
}

// Oracle answers for a table that is gone as for one the user may not read,
// so one it can't clear keeps its rows, and the sync says both could be.
func TestOracleUnsure(t *testing.T) {
	db := answeredDB(func(query string, args []any) ([][]driver.Value, error) {
		switch {
		case !strings.Contains(query, "AND NOT (ANY_TABLE)"):
			return nil, fmt.Errorf("query %q leaves out the privilege on any table", query)
		case args[0] == "DOWN":
			return nil, errors.New("ORA-03113: end-of-file on communication channel")
		case args[0] == "SALES" && args[1] == "ORDERS.2026":
			return [][]driver.Value{{int64(1)}}, nil
		}
		return nil, nil // Oracle itself says it is gone
	}).open(t)
	got, err := oracleUnsure(context.Background(), db, "ANY_TABLE", []string{"SALES.ORDERS.2026", "OWN.DROPPED"})
	if err != nil || len(got) != 1 || got[0].Name != "SALES.ORDERS.2026" ||
		!strings.Contains(got[0].Reason, "doesn't say whether it was dropped or the user's SELECT on it revoked") {
		t.Fatalf("unsure = %+v, %v", got, err)
	}
	if _, err := oracleUnsure(context.Background(), db, "ANY_TABLE", []string{"DOWN.T"}); err == nil {
		t.Fatal("a query Oracle didn't answer cleared the table")
	}
}

// information_schema shows a user only what it holds a privilege on, so
// MySQL is asked about each stored table it leaves out.
func TestMySQLLostGrant(t *testing.T) {
	ctx := context.Background()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mysql")
	database := mysqlFixture(t)
	user := fmt.Sprintf("reader_%d", time.Now().UnixNano()%1_000_000_000)
	seedMySQL(t, database, fmt.Sprintf("CREATE USER '%[1]s'@'%%' IDENTIFIED BY 'reader'; GRANT SELECT ON customers TO '%[1]s'@'%%'; GRANT SELECT ON orders TO '%[1]s'@'%%'; GRANT SELECT ON notes TO '%[1]s'@'%%'", user))
	t.Cleanup(func() { seedMySQL(t, "mysql", "DROP USER '"+user+"'@'%'") })
	src := Source{Secret: "reader", ForSync: true, Stored: []string{"customers", "notes", "orders"}, Settings: mustJSON(t, map[string]any{
		"host": "127.0.0.1", "port": 3307, "database": database, "user": user, "disable_tls": true})}
	discover := func(tables []string, unavailable ...Unavailable) {
		t.Helper()
		d, err := kind.Discover(ctx, src)
		if err != nil || !slices.Equal(tableNames(d), tables) || !slices.Equal(d.Unavailable, unavailable) {
			t.Fatalf("Discover = tables %v, unavailable %+v, %v; want %v and %+v", tableNames(d), d.Unavailable, err, tables, unavailable)
		}
	}
	discover([]string{"customers", "notes", "orders"})
	// Dropping a table leaves its grant, so the server says it is gone; one
	// that is a view now is no table to keep either.
	seedMySQL(t, database, fmt.Sprintf("REVOKE SELECT ON orders FROM '%s'@'%%'; DROP TABLE notes", user))
	discover([]string{"customers"}, Unavailable{"orders", "the user may no longer SELECT from it"})
	seedMySQL(t, database, "CREATE VIEW notes AS SELECT 1 AS n")
	discover([]string{"customers"}, Unavailable{"orders", "the user may no longer SELECT from it"})
	// A new connector holds nothing of a table it can't see, so says nothing of it.
	src.Stored = nil
	discover([]string{"customers"})

	src.Stored = []string{"customers", "orders"}
	seedMySQL(t, database, fmt.Sprintf("REVOKE SELECT ON customers FROM '%[1]s'@'%%'; DROP VIEW notes; GRANT CREATE ON %[2]s.* TO '%[1]s'@'%%'; DROP TABLE orders, customers", user, database))
	var refusedErr *RefusedError
	if d, err := kind.Discover(ctx, src); !errors.As(err, &refusedErr) || !strings.Contains(err.Error(), "has no table the user can see") {
		t.Fatalf("Discover with nothing left = (%v, %v), want a refusal", tableNames(d), err)
	}
}
