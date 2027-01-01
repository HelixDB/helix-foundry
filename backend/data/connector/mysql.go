package connector

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
)

// The MySQL driver looks dialers up by network name in a process-wide
// registry, so each guard policy gets one registered name.
const (
	mysqlGuardedNet = "helix-foundry-guarded"
	mysqlPrivateNet = "helix-foundry-private"
)

var registerMySQLDialers sync.Once

type mysqlKind struct {
	guard Guard
	// vtgate finds a Vitess server's VStream, which takes the binlog's place
	// for its change reads; nil finds PlanetScale's. Tests point it at a local Vitess.
	vtgate func(DatabaseSettings) *vtgateTarget
}

func (k *mysqlKind) Name() string        { return "mysql" }
func (k *mysqlKind) DisplayName() string { return "MySQL" }

func (k *mysqlKind) Prepare(src Source) (json.RawMessage, error) {
	s, err := prepareDatabase(src, 3306, "")
	if err != nil {
		return nil, err
	}
	return json.Marshal(s)
}

func (k *mysqlKind) open(s DatabaseSettings, password string) *sql.DB {
	registerMySQLDialers.Do(func() {
		mysql.RegisterDialContext(mysqlGuardedNet, func(ctx context.Context, addr string) (net.Conn, error) {
			return Guard{}.DialContext(ctx, "tcp", addr)
		})
		mysql.RegisterDialContext(mysqlPrivateNet, func(ctx context.Context, addr string) (net.Conn, error) {
			return Guard{AllowPrivate: true}.DialContext(ctx, "tcp", addr)
		})
	})
	cfg := mysql.NewConfig()
	cfg.Net = mysqlGuardedNet
	if k.guard.AllowPrivate {
		cfg.Net = mysqlPrivateNet
	}
	cfg.Addr = net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
	cfg.User, cfg.Passwd, cfg.DBName = s.User, password, s.Database
	if s.CDC != nil && k.gate(s) != nil {
		// The VStream follows the primary, so every read of a change-following
		// copy does too: a lagging replica would miss rows the stream reported.
		cfg.DBName = vitessKeyspace(s.Database) + "@primary"
	}
	if k.gate(s) == nil {
		// The server writes a TIMESTAMP, and reads one it compares with, in the
		// session's zone and without saying which. PlanetScale's is UTC, and
		// its vtgate holds a connection apart for each session that sets one.
		cfg.Params = map[string]string{"time_zone": "'+00:00'"}
	}
	cfg.TLS = s.tlsConfig()
	// No ReadTimeout: it bounds the silence before a statement's next byte,
	// and a scan or a wait for a lock says nothing for as long as it takes.
	// The context ends a read instead, closing its connection, and the
	// dialer's TCP keepalives (Go's own: a probe every 15 seconds, nine
	// unanswered) end one whose server is gone.
	cfg.Timeout, cfg.WriteTimeout = 10*time.Second, 30*time.Second
	// Arguments go into the query text: Vitess (PlanetScale) reads a bound
	// BIGINT UNSIGNED over 2^63 as negative, which finds no row by that key.
	cfg.InterpolateParams = true
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		// NewConnector only fails on an invalid config, which Prepare rules out.
		panic(err)
	}
	db := sql.OpenDB(mysqlConnector{Connector: connector, within: mysqlConnectWithin})
	db.SetMaxOpenConns(1)
	return db
}

// mysqlConnectWithin bounds a connection's dial, TLS and sign-in together.
const mysqlConnectWithin = 30 * time.Second

// mysqlConnector bounds how long a connection takes to sign in, which no
// statement's own slowness explains: a host that accepts the connection and
// says nothing is refused, not waited for as long as a read may take.
type mysqlConnector struct {
	driver.Connector
	within time.Duration
}

func (c mysqlConnector) Connect(ctx context.Context) (driver.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, c.within)
	defer cancel()
	return c.Connector.Connect(ctx)
}

func (k *mysqlKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	var s DatabaseSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return Discovery{}, invalid("database settings are malformed")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db := k.open(s, src.Secret)
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		return Discovery{}, connectFailure(err)
	}

	// TABLE_ROWS is InnoDB's sampled estimate, often off by half and cached
	// for a day (information_schema_stats_expiry): a hint, never a count. A 0
	// may be a table filled since the cache was taken, so it is no estimate,
	// as Postgres's never-analyzed 0 is not.
	tables := newTableSet()
	if err := sqlRows(ctx, db, `SELECT TABLE_NAME, TABLE_ROWS FROM information_schema.TABLES
WHERE TABLE_SCHEMA=? AND TABLE_TYPE='BASE TABLE'`, []any{s.Database}, func(r *sql.Rows) error {
		var name string
		var estimate sql.NullInt64
		if err := r.Scan(&name, &estimate); err != nil {
			return err
		}
		t := tables.table(name)
		if estimate.Valid && estimate.Int64 > 0 {
			t.EstimatedRows = &estimate.Int64
		}
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	// Never an empty source: a revoked grant would read as every table gone.
	if len(tables.byName) == 0 {
		return Discovery{}, refused(nil, "database %s has no table the user can see; check its name and grant the user SELECT on it (GRANT SELECT ON %s.* TO …), then test again",
			s.Database, mysqlIdentifier(s.Database))
	}
	var unavailable []Unavailable
	if len(s.Tables) == 0 { // a chosen table that isn't listed is refused below
		var err error
		if unavailable, err = mysqlDenied(ctx, db, slices.DeleteFunc(slices.Clone(src.Stored), func(name string) bool { return tables.byName[name] != nil })); err != nil {
			return Discovery{}, err
		}
	}
	if err := sqlRows(ctx, db, `SELECT TABLE_NAME, COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE FROM information_schema.COLUMNS
WHERE TABLE_SCHEMA=? ORDER BY TABLE_NAME, ORDINAL_POSITION`, []any{s.Database}, func(r *sql.Rows) error {
		var table, column, typ, nullable string
		if err := r.Scan(&table, &column, &typ, &nullable); err != nil {
			return err
		}
		if t, ok := tables.byName[table]; ok {
			t.Columns = append(t.Columns, Column{Name: column, Type: typ, Nullable: nullable == "YES"})
		}
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	// Primary keys, and foreign keys in key order under their names; a
	// reference into another database names it.
	if err := sqlRows(ctx, db, `SELECT TABLE_NAME, COLUMN_NAME, CONSTRAINT_NAME, REFERENCED_TABLE_SCHEMA,
       REFERENCED_TABLE_NAME, REFERENCED_COLUMN_NAME
FROM information_schema.KEY_COLUMN_USAGE
WHERE TABLE_SCHEMA=? ORDER BY TABLE_NAME, CONSTRAINT_NAME, ORDINAL_POSITION`, []any{s.Database}, func(r *sql.Rows) error {
		var table, column, constraint string
		var refSchema, refTable, refColumn sql.NullString
		if err := r.Scan(&table, &column, &constraint, &refSchema, &refTable, &refColumn); err != nil {
			return err
		}
		t, ok := tables.byName[table]
		switch {
		case !ok:
		case constraint == "PRIMARY":
			t.PrimaryKey = append(t.PrimaryKey, column)
		case refTable.Valid:
			fk := ForeignKey{Constraint: constraint, Column: column, ReferencedTable: refTable.String, ReferencedColumn: refColumn.String}
			if refSchema.String != s.Database {
				fk.ReferencedSchema = refSchema.String
			}
			t.ForeignKeys = append(t.ForeignKeys, fk)
		}
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	// Unique keys: every unique index but the primary key (a UNIQUE
	// constraint is one). A part over an expression (no column) or a
	// column's prefix (SUB_PART) is no column's value, so its key is left out.
	if err := sqlRows(ctx, db, `SELECT TABLE_NAME, INDEX_NAME, COLUMN_NAME, SUB_PART FROM information_schema.STATISTICS
WHERE TABLE_SCHEMA=? AND NON_UNIQUE=0 AND INDEX_NAME<>'PRIMARY'
ORDER BY TABLE_NAME, INDEX_NAME, SEQ_IN_INDEX`, []any{s.Database}, func(r *sql.Rows) error {
		var table, key string
		var column sql.NullString
		var prefix sql.NullInt64
		if err := r.Scan(&table, &key, &column, &prefix); err != nil {
			return err
		}
		if prefix.Valid {
			column.String = ""
		}
		tables.unique(table, key, column.String)
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	for _, table := range slices.Sorted(maps.Keys(s.CursorColumns)) {
		if err := checkMySQLCursorColumn(tables.byName[table], table, s.CursorColumns[table]); err != nil {
			return Discovery{}, err
		}
	}
	// A sync needs only the tables; the change log is checked when the customer tests.
	if s.CDC != nil && !src.ForSync {
		check := func() error { return k.checkBinlog(ctx, db, s, src) }
		if gate := k.gate(s); gate != nil {
			check = func() error { return k.checkVStream(ctx, gate, s, src) }
		}
		if err := check(); err != nil {
			return Discovery{}, err
		}
	}
	d, err := tables.discovery(s.Tables)
	d.Unavailable = unavailable
	if err != nil || len(s.CursorColumns) == 0 || src.ForSync {
		return d, err
	}
	indexed := map[string]bool{}
	if err := sqlRows(ctx, db, `SELECT TABLE_NAME, COLUMN_NAME FROM information_schema.STATISTICS
WHERE TABLE_SCHEMA=? AND SEQ_IN_INDEX=1`, []any{s.Database}, func(r *sql.Rows) error {
		var table, column string
		err := r.Scan(&table, &column)
		indexed[table+"."+column] = true
		return err
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	d.Warnings = unindexedCursorColumns(s.CursorColumns, indexed, func(table, column string) string {
		return fmt.Sprintf("CREATE INDEX helix_cursor_%s ON `%s` (`%s`)", column, table, column)
	})
	return d, nil
}

// mysqlDenied is those of tables, which information_schema doesn't list, that
// the user may no longer SELECT from: it lists a user only what the user
// holds a privilege on, a dropped table or a revoked one alike. Reading one
// tells them apart. MySQL checks the grant before it looks for the table,
// and dropping a table leaves its grants, so only a missing grant is denied
// (1142 on the table, 1143 on its columns, 1044 on the database), and a
// table that is gone is one it doesn't know (1146; Vitess says 1109 too). A
// name that reads, or is a view that fails to (1356), is a table no longer.
func mysqlDenied(ctx context.Context, q queryer, tables []string) ([]Unavailable, error) {
	var out []Unavailable
	for _, name := range tables {
		err := sqlRows(ctx, q, "SELECT 1 FROM "+mysqlIdentifier(name)+" LIMIT 0", nil, func(*sql.Rows) error { return nil })
		var server *mysql.MySQLError
		switch {
		case err == nil:
		case !errors.As(err, &server):
			return nil, connectFailure(err)
		case slices.Contains([]uint16{1142, 1143, 1044}, server.Number):
			out = append(out, Unavailable{Name: name, Reason: "the user may no longer SELECT from it"})
		case !slices.Contains([]uint16{1146, 1109, 1356}, server.Number):
			return nil, connectFailure(err)
		}
	}
	return out, nil
}

// queryer is a *sql.DB or a *sql.Conn holding a transaction.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func sqlRows(ctx context.Context, q queryer, query string, args []any, each func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := each(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (k *mysqlKind) Hint(string) string { return "password set" }

func (k *mysqlKind) Target(settings json.RawMessage) (string, error) { return databaseTarget(settings) }

// Sync copies one table from a consistent snapshot, with MySQL encoding each
// row as a JSON object, a page at a time by the table's unique key.
func (k *mysqlKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return table, k.copyRows(ctx, src, table.Name, w)
}

func (k *mysqlKind) copyRows(ctx context.Context, src Source, table string, w RowWriter) error {
	var s DatabaseSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return invalid("database settings are malformed")
	}
	db := k.open(s, src.Secret)
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return connectFailure(err)
	}
	defer conn.Close()
	columns, err := mysqlColumnsOf(ctx, conn, s.Database, []string{table})
	if err != nil {
		return connectFailure(err)
	}
	if len(columns[table]) == 0 {
		return invalid("table %q is not in this database, or the user cannot read it", table)
	}
	key, err := mysqlPageKey(ctx, conn, s.Database, table, columns[table])
	if err != nil {
		return connectFailure(err)
	}
	readAll := func() error {
		return sqlRows(ctx, conn, mysqlRowSelect(table, columns[table]), nil, func(r *sql.Rows) error {
			var row []byte
			if err := r.Scan(&row); err != nil {
				return err
			}
			return w.WriteJSON(row)
		})
	}
	if key == nil && k.gate(s) != nil {
		// No unique key to page by, on Vitess (PlanetScale), which refuses a
		// result over 64 MiB or its row limit unless it streams it: its OLAP
		// workload streams one statement's result, which outside a
		// transaction is its own consistent read.
		if _, err := conn.ExecContext(ctx, "SET workload = 'olap'"); err != nil {
			return connectFailure(err)
		}
		return readAll()
	}
	if _, err := conn.ExecContext(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ"); err != nil {
		return connectFailure(err)
	}
	// Closing the connection ends the read-only snapshot.
	if _, err := conn.ExecContext(ctx, "START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY"); err != nil {
		return connectFailure(err)
	}
	if key == nil {
		// No unique key to page by: one read, which a server's result cap may refuse.
		return readAll()
	}
	return mysqlPages(ctx, conn, table, columns[table], key, "", nil, w.WriteJSON)
}

// mysqlRowSelect reads each row of table as MySQL encodes it in JSON. Change
// reads fetch rows with it too, so a row's bytes match its full read.
func mysqlRowSelect(table string, columns []mysqlColumn) string {
	return "SELECT " + mysqlRowObject(columns) + " FROM " + mysqlIdentifier(table)
}

func mysqlIdentifier(name string) string { return "`" + strings.ReplaceAll(name, "`", "``") + "`" }
