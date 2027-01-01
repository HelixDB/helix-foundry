package connector

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
)

// sqlserverKind reads a SQL Server (or Azure SQL) schema's tables over TDS,
// dialed through the guard. It follows tables by cursor column only: SQL
// Server's own change data capture (cdc.* tables) is not read.
type sqlserverKind struct {
	guard Guard
}

func (k *sqlserverKind) Name() string        { return "sqlserver" }
func (k *sqlserverKind) DisplayName() string { return "SQL Server" }

func (k *sqlserverKind) Prepare(src Source) (json.RawMessage, error) {
	s, err := prepareDatabase(src, 1433, "dbo")
	switch {
	case err != nil:
		return nil, err
	case strings.Contains(s.Host, `\`):
		return nil, invalid(`enter the server's host name without an instance name (host\instance); give a named instance's TCP port instead`)
	case s.CDC != nil:
		return nil, invalid("SQL Server change data capture isn't supported; follow tables with cursor columns instead")
	}
	return json.Marshal(s)
}

func (k *sqlserverKind) Hint(string) string { return "password set" }

func (k *sqlserverKind) Target(settings json.RawMessage) (string, error) {
	return databaseTarget(settings)
}

// sqlserverDialer dials through the guard, which resolves the host itself:
// as a HostDialer, the driver hands it the name rather than its own lookup.
type sqlserverDialer struct {
	guard Guard
	host  string
}

func (d sqlserverDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return d.guard.DialContext(ctx, network, addr)
}

func (d sqlserverDialer) HostName() string { return d.host }

// sqlserverConfig is the driver's configuration for one connection. TLS on
// is encrypt=true with the settings' own verification (system roots plus the
// CA, never TrustServerCertificate). Off is encrypt=false: the session's
// data is not encrypted, as the other database kinds' disable_tls, but the
// login is, so its password never crosses the network in TDS's reversible
// obfuscation (encrypt=disable). That login's TLS can't verify the server,
// since the option is for a server without a certificate Helix can verify
// (a default install's self-signed fallback, made again at every restart),
// so it stops a passive listener, not an active one. Strict is TDS 8.0's
// encrypt=strict, TLS before anything else, with the same verification.
func sqlserverConfig(s DatabaseSettings, password string, strict bool) (msdsn.Config, error) {
	query := url.Values{"database": {s.Database}, "app name": {"helix-foundry"}, "encrypt": {"true"}, "dial timeout": {"10"}}
	switch {
	case s.DisableTLS:
		query.Set("encrypt", "false")
	case strict:
		query.Set("encrypt", "strict")
	}
	dsn := url.URL{Scheme: "sqlserver", User: url.UserPassword(s.User, password),
		Host: net.JoinHostPort(s.Host, strconv.Itoa(s.Port)), RawQuery: query.Encode()}
	cfg, err := msdsn.Parse(dsn.String())
	if err != nil {
		return msdsn.Config{}, invalid("the SQL Server settings are malformed")
	}
	cfg.TLSConfig, cfg.TrustServerCertificate = s.tlsConfig(), false
	if s.DisableTLS {
		cfg.TLSConfig = &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true} //nolint:gosec // the login's TLS only, for a server whose certificate can't be verified
	}
	return cfg, nil
}

// open is one connection to the server, as sqlserverConfig sets it up.
func (k *sqlserverKind) open(s DatabaseSettings, password string, strict bool) (*sql.DB, error) {
	cfg, err := sqlserverConfig(s, password, strict)
	if err != nil {
		return nil, err
	}
	connector := mssql.NewConnectorConfig(cfg)
	connector.Dialer = sqlserverDialer{guard: k.guard, host: s.Host}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	return db, nil
}

// conn is open's one connection, checked: a refusal is worded for the
// customer. With TLS, a server that takes only TDS 8.0 (Force Strict
// Encryption, or TLS 1.3 alone) refuses TDS 7's prelogin before any login,
// so a failure that is no server's answer and no failed dial is tried
// again with encrypt=strict. The strict answer stands when it connects or
// the server answered it; else the first failure is the one worded.
func (k *sqlserverKind) conn(ctx context.Context, s DatabaseSettings, password string) (*sql.DB, *sql.Conn, error) {
	db, conn, err := k.try(ctx, s, password, false)
	var server mssql.Error
	var dial *net.OpError
	if err != nil && !s.DisableTLS && ctx.Err() == nil && !errors.As(err, &server) && (!errors.As(err, &dial) || dial.Op != "dial") {
		if sdb, sconn, serr := k.try(ctx, s, password, true); serr == nil || errors.As(serr, &server) {
			db, conn, err = sdb, sconn, serr
		}
	}
	if err != nil {
		return nil, nil, sqlserverConnectFailure(err, s.Database)
	}
	return db, conn, nil
}

// try is one attempt at conn's connection, its failure as the driver gave it.
func (k *sqlserverKind) try(ctx context.Context, s DatabaseSettings, password string, strict bool) (*sql.DB, *sql.Conn, error) {
	db, err := k.open(s, password, strict)
	if err != nil {
		return nil, nil, err
	}
	conn, err := db.Conn(ctx)
	if err == nil {
		err = conn.PingContext(ctx)
	}
	if err == nil {
		return db, conn, nil
	}
	if conn != nil {
		_ = conn.Close()
	}
	_ = db.Close()
	return nil, nil, err
}

// sqlserverConnectFailure words a failed connection for the customer. A
// refused login sends every error it met, the last on top: a database the
// login can't open (4060, 4063) comes before the 18456 that ends any refused
// login (SQL Server says why only in its own log), so a database is looked
// for first. 40615 is Azure SQL's firewall refusing the address.
func sqlserverConnectFailure(err error, database string) error {
	var sqlErr mssql.Error
	if !errors.As(err, &sqlErr) {
		return connectFailure(err)
	}
	numbers := []int32{sqlErr.Number}
	for _, e := range sqlErr.All {
		numbers = append(numbers, e.Number)
	}
	switch {
	case slices.Contains(numbers, 40615):
		address := "Helix's address"
		if m := sqlserverFirewallAddressRE.FindStringSubmatch(sqlErr.Error()); m != nil {
			address = m[1]
		}
		return refused(err, "the server's firewall doesn't allow connections from %s; add a firewall rule for it, then test again", address)
	case slices.Contains(numbers, 4060) || slices.Contains(numbers, 4063):
		return refused(err, "the login can't open database %s; check its name and that the user is mapped to it", database)
	case slices.Contains(numbers, 18456):
		return rejectedCredential("SQL Server", err, "SQL Server refused the login; check the user and password, then test again")
	}
	return connectFailure(err)
}

// sqlserverFirewallAddressRE finds the address in Azure SQL's 40615.
var sqlserverFirewallAddressRE = regexp.MustCompile(`IP address '([0-9A-Fa-f.:]+)'`)

func (k *sqlserverKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	var s DatabaseSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return Discovery{}, invalid("database settings are malformed")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db, conn, err := k.conn(ctx, s, src.Secret)
	if err != nil {
		return Discovery{}, err
	}
	defer db.Close()
	defer conn.Close()
	schema := sql.Named("schema", s.Schema)

	// sys.partitions counts the rows of a table's heap or clustered index,
	// kept as rows change: an estimate, exact once nothing is in flight. A
	// user sees the catalog rows of the tables it holds any permission on;
	// one it may see but not SELECT is unavailable. A temporal or ledger
	// table's history (another table's history_table_id) has no key and
	// only grows, so a sync would read all of it every time: the table
	// itself is read instead, unless the settings name the history (a
	// chosen table or a cursor column's). A Test names it unavailable; a
	// sync leaves it out quietly, so a connection that read it before
	// drops it rather than failing every sync.
	tables := newTableSet()
	listed := map[string]bool{}
	var unavailable []Unavailable
	if err := sqlRows(ctx, conn, `SELECT t.name, (SELECT SUM(p.rows) FROM sys.partitions p
  WHERE p.object_id = t.object_id AND p.index_id IN (0, 1)),
  CAST(ISNULL(HAS_PERMS_BY_NAME(QUOTENAME(s.name) + '.' + QUOTENAME(t.name), 'OBJECT', 'SELECT'), 0) AS bit),
  CAST(CASE WHEN EXISTS (SELECT 1 FROM sys.tables h WHERE h.history_table_id = t.object_id) THEN 1 ELSE 0 END AS bit)
FROM sys.tables t JOIN sys.schemas s ON s.schema_id = t.schema_id
WHERE s.name = @schema AND t.is_ms_shipped = 0`, []any{schema}, func(r *sql.Rows) error {
		var name string
		var estimate sql.NullInt64
		var readable, history bool
		if err := r.Scan(&name, &estimate, &readable, &history); err != nil {
			return err
		}
		listed[name] = true
		switch {
		case history && !slices.Contains(s.Tables, name) && s.CursorColumns[name] == "":
			if !src.ForSync {
				unavailable = append(unavailable, Unavailable{Name: name, Reason: "a temporal or ledger table's history; Helix reads the table itself"})
			}
			return nil
		case !readable:
			unavailable = append(unavailable, Unavailable{Name: name, Reason: "the user may not SELECT from it"})
			return nil
		}
		t := tables.table(name)
		if estimate.Valid {
			t.EstimatedRows = &estimate.Int64
		}
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	// Never an empty source: a revoked grant or a renamed schema would read
	// as every table gone.
	if len(tables.byName) == 0 {
		return Discovery{}, refused(nil, "schema %[1]s has no table the user may SELECT from; check its name and grant the user SELECT on it "+
			"(GRANT SELECT ON SCHEMA::%[2]s TO %[3]s), then test again", s.Schema, sqlserverIdentifier(s.Schema), sqlserverIdentifier(s.User))
	}
	if len(s.Tables) == 0 { // a chosen table that isn't listed is refused below
		denied, err := sqlserverDenied(ctx, conn, s.Schema, slices.DeleteFunc(slices.Clone(src.Stored), func(name string) bool { return listed[name] }))
		if err != nil {
			return Discovery{}, err
		}
		unavailable = append(unavailable, denied...)
	}
	// Reads name every column listed here, so these are SELECT *'s: no
	// hidden column (a graph table's internal ids, which can't be named, a
	// ledger's), and a column set's XML without the sparse columns it
	// holds. A temporal table's hidden period columns are kept, since one
	// may be the table's cursor.
	if err := sqlRows(ctx, conn, `SELECT ic.TABLE_NAME, ic.COLUMN_NAME, ic.DATA_TYPE, ic.IS_NULLABLE FROM INFORMATION_SCHEMA.COLUMNS ic
JOIN sys.columns c ON c.object_id = OBJECT_ID(QUOTENAME(ic.TABLE_SCHEMA) + '.' + QUOTENAME(ic.TABLE_NAME)) AND c.name = ic.COLUMN_NAME
WHERE ic.TABLE_SCHEMA = @schema AND (c.is_hidden = 0 OR c.generated_always_type IN (1, 2))
  AND NOT (c.is_sparse = 1 AND EXISTS (SELECT 1 FROM sys.columns cs WHERE cs.object_id = c.object_id AND cs.is_column_set = 1))
ORDER BY ic.TABLE_NAME, ic.ORDINAL_POSITION`, []any{schema}, func(r *sql.Rows) error {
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
	if err := sqlRows(ctx, conn, `SELECT t.name, c.name FROM sys.indexes i
JOIN sys.tables t ON t.object_id = i.object_id
JOIN sys.schemas s ON s.schema_id = t.schema_id
JOIN sys.index_columns ic ON ic.object_id = i.object_id AND ic.index_id = i.index_id
JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
WHERE i.is_primary_key = 1 AND s.name = @schema
ORDER BY t.name, ic.key_ordinal`, []any{schema}, func(r *sql.Rows) error {
		var table, column string
		if err := r.Scan(&table, &column); err != nil {
			return err
		}
		if t, ok := tables.byName[table]; ok {
			t.PrimaryKey = append(t.PrimaryKey, column)
		}
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	// Foreign keys in key order under their names; a reference into another
	// schema names it. A disabled key checks nothing, and one not trusted
	// was added or re-enabled without checking the rows already there.
	if err := sqlRows(ctx, conn, `SELECT pt.name, fk.name, pc.name, rs.name, rt.name, rc.name FROM sys.foreign_key_columns f
JOIN sys.foreign_keys fk ON fk.object_id = f.constraint_object_id
JOIN sys.tables pt ON pt.object_id = f.parent_object_id
JOIN sys.schemas ps ON ps.schema_id = pt.schema_id
JOIN sys.columns pc ON pc.object_id = f.parent_object_id AND pc.column_id = f.parent_column_id
JOIN sys.tables rt ON rt.object_id = f.referenced_object_id
JOIN sys.schemas rs ON rs.schema_id = rt.schema_id
JOIN sys.columns rc ON rc.object_id = f.referenced_object_id AND rc.column_id = f.referenced_column_id
WHERE ps.name = @schema AND fk.is_disabled = 0 AND fk.is_not_trusted = 0
ORDER BY pt.name, fk.name, f.constraint_column_id`, []any{schema}, func(r *sql.Rows) error {
		var table, constraint, column, refSchema, refTable, refColumn string
		if err := r.Scan(&table, &constraint, &column, &refSchema, &refTable, &refColumn); err != nil {
			return err
		}
		if t, ok := tables.byName[table]; ok {
			fk := ForeignKey{Constraint: constraint, Column: column, ReferencedTable: refTable, ReferencedColumn: refColumn}
			if !strings.EqualFold(refSchema, s.Schema) { // schema names follow the server's usually case-blind collation
				fk.ReferencedSchema = refSchema
			}
			t.ForeignKeys = append(t.ForeignKeys, fk)
		}
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	// Unique keys: a UNIQUE constraint's index or a unique index of its own,
	// enabled and over every row (no filter), without its included columns.
	if err := sqlRows(ctx, conn, `SELECT t.name, i.name, c.name FROM sys.indexes i
JOIN sys.tables t ON t.object_id = i.object_id
JOIN sys.schemas s ON s.schema_id = t.schema_id
JOIN sys.index_columns ic ON ic.object_id = i.object_id AND ic.index_id = i.index_id
JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
WHERE i.is_unique = 1 AND i.is_primary_key = 0 AND i.is_disabled = 0 AND i.has_filter = 0 AND ic.key_ordinal > 0
  AND s.name = @schema
ORDER BY t.name, i.name, ic.key_ordinal`, []any{schema}, func(r *sql.Rows) error {
		var table, key, column string
		if err := r.Scan(&table, &key, &column); err != nil {
			return err
		}
		tables.unique(table, key, column)
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	for _, table := range slices.Sorted(maps.Keys(s.CursorColumns)) {
		if err := checkSQLServerCursorColumn(tables.byName[table], table, s.CursorColumns[table]); err != nil {
			return Discovery{}, err
		}
	}
	d, err := tables.discovery(s.Tables)
	slices.SortFunc(unavailable, func(a, b Unavailable) int { return strings.Compare(a.Name, b.Name) })
	d.Unavailable = unavailable
	if err != nil || len(s.CursorColumns) == 0 || src.ForSync {
		return d, err
	}
	indexed := map[string]bool{}
	if err := sqlRows(ctx, conn, `SELECT t.name, c.name FROM sys.index_columns ic
JOIN sys.tables t ON t.object_id = ic.object_id
JOIN sys.schemas s ON s.schema_id = t.schema_id
JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
WHERE ic.key_ordinal = 1 AND s.name = @schema`, []any{schema}, func(r *sql.Rows) error {
		var table, column string
		err := r.Scan(&table, &column)
		indexed[table+"."+column] = true
		return err
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	d.Warnings = unindexedCursorColumns(s.CursorColumns, indexed, func(table, column string) string {
		return fmt.Sprintf("CREATE INDEX helix_cursor_%s ON %s (%s)", column, sqlserverName(s.Schema, table), sqlserverIdentifier(column))
	})
	return d, nil
}

// sqlserverDenied is those of tables, which sys.tables doesn't list, that the
// user may no longer SELECT from: it lists a user only what the user holds a
// permission on, a dropped table or a revoked one alike. Reading one tells
// them apart: SQL Server finds the table before it checks the permission, so
// one it denies (229, or 230 on its columns) is there, and one that is gone
// is an invalid name (208). A name that reads is a table no longer: a view.
func sqlserverDenied(ctx context.Context, q queryer, schema string, tables []string) ([]Unavailable, error) {
	var out []Unavailable
	for _, name := range tables {
		err := sqlRows(ctx, q, "SELECT TOP (0) 1 FROM "+sqlserverName(schema, name), nil, func(*sql.Rows) error { return nil })
		var server mssql.Error
		switch {
		case err == nil:
		case !errors.As(err, &server):
			return nil, connectFailure(err)
		case server.Number == 229 || server.Number == 230:
			out = append(out, Unavailable{Name: name, Reason: "the user may no longer SELECT from it"})
		case server.Number != 208:
			return nil, connectFailure(err)
		}
	}
	return out, nil
}

// Sync copies one table, at one snapshot where the database allows snapshot
// isolation and otherwise at read committed, statement-consistent under
// READ_COMMITTED_SNAPSHOT.
func (k *sqlserverKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	var s DatabaseSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return table, invalid("database settings are malformed")
	}
	query, err := sqlserverSelect(s.Schema, table)
	if err != nil {
		return table, err
	}
	db, conn, err := k.conn(ctx, s, src.Secret)
	if err != nil {
		return table, err
	}
	defer db.Close()
	defer conn.Close()
	tx, err := sqlserverBegin(ctx, conn)
	if err != nil {
		return table, err
	}
	defer func() { _ = tx.Rollback() }() // the read changed nothing
	return table, sqlserverRows(ctx, tx, query, nil, w.WriteJSON)
}

// sqlserverSelect is the statement that reads table's columns, in the
// table's order, each as sqlserverValue reads it. The driver hands a CLR
// type over as its serialized bytes, so geography, geometry and hierarchyid
// are read as the text their ToString() writes: WKT for the spatial types
// (POINT (-122.34 47.65)), a path for hierarchyid (/1/2/). Full and change
// reads both select here, so a row's bytes match.
func sqlserverSelect(schema string, table Table) (string, error) {
	if len(table.Columns) == 0 {
		return "", invalid("table %s has no column Helix can read", table.Name)
	}
	list := make([]string, len(table.Columns))
	for i, c := range table.Columns {
		col := "t." + sqlserverIdentifier(c.Name)
		switch strings.ToLower(c.Type) {
		case "geography", "geometry", "hierarchyid":
			col += ".ToString() AS " + sqlserverIdentifier(c.Name)
		}
		list[i] = col
	}
	return "SELECT " + strings.Join(list, ", ") + " FROM " + sqlserverName(schema, table.Name) + " t", nil
}

// sqlserverBegin starts the read's transaction: snapshot isolation when the
// database allows it (ALLOW_SNAPSHOT_ISOLATION ON), so every statement of a
// change read sees one moment, else the database's default.
func sqlserverBegin(ctx context.Context, conn *sql.Conn) (*sql.Tx, error) {
	var snapshot bool
	if err := conn.QueryRowContext(ctx, "SELECT CAST(CASE WHEN snapshot_isolation_state = 1 THEN 1 ELSE 0 END AS bit) FROM sys.databases WHERE database_id = DB_ID()").
		Scan(&snapshot); err != nil {
		return nil, connectFailure(err)
	}
	level := sql.LevelDefault
	if snapshot {
		level = sql.LevelSnapshot
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: level})
	if err != nil {
		return nil, connectFailure(err)
	}
	return tx, nil
}

// sqlserverRows runs query and writes each row as one JSON object, its
// columns in the table's order and each value as sqlserverValue maps it.
// Full and change reads both encode here, so a row's bytes match.
func sqlserverRows(ctx context.Context, q queryer, query string, args []any, write func([]byte) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("read rows: %w", err)
	}
	defer rows.Close()
	types, err := rows.ColumnTypes()
	if err != nil {
		return err
	}
	names := make([]string, len(types))
	values := make([]any, len(types))
	scan := make([]any, len(types))
	for i, t := range types {
		names[i], scan[i] = t.Name(), &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(scan...); err != nil {
			return fmt.Errorf("read rows: %w", err)
		}
		mapped := make([]any, len(values))
		for i, v := range values {
			mapped[i] = sqlserverValue(types[i].DatabaseTypeName(), v)
		}
		row, err := jsonObject(names, mapped)
		if err != nil {
			return err
		}
		if err := write(row); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read rows: %w", err)
	}
	return nil
}

// sqlserverValue is the JSON value of one column the driver scanned, by
// the column's type: exact numbers (decimal, numeric, money) as their
// digits in a string, never a float; uniqueidentifier as its canonical
// text; times as ISO 8601, with an offset only for datetimeoffset; binary
// (varbinary, rowversion, and a CLR type sqlserverSelect doesn't read as
// text, such as a user-defined one) as base64; bit as a boolean; integers
// and floats as numbers; text, xml and the CLR types sqlserverSelect reads
// as text as strings.
func sqlserverValue(typ string, v any) any {
	switch v := v.(type) {
	case nil:
		return nil
	case []byte:
		switch typ {
		case "DECIMAL", "NUMERIC", "MONEY", "SMALLMONEY":
			return string(v)
		case "UNIQUEIDENTIFIER":
			var id mssql.UniqueIdentifier
			if id.Scan(v) == nil {
				return id.String()
			}
		}
		return base64.StdEncoding.EncodeToString(v)
	case time.Time:
		switch typ {
		case "DATE":
			return v.Format(time.DateOnly)
		case "TIME":
			return v.Format("15:04:05.9999999")
		case "DATETIMEOFFSET":
			return v.Format("2006-01-02T15:04:05.9999999Z07:00")
		}
		return v.Format("2006-01-02T15:04:05.9999999")
	}
	return v
}

// sqlserverIdentifier quotes a name in brackets, doubling any closing one.
func sqlserverIdentifier(name string) string { return "[" + strings.ReplaceAll(name, "]", "]]") + "]" }

func sqlserverName(schema, table string) string {
	return sqlserverIdentifier(schema) + "." + sqlserverIdentifier(table)
}
