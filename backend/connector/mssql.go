package connector

import (
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
)

type mssqlKind struct {
	guard Guard
}

func (k *mssqlKind) Name() string        { return "mssql" }
func (k *mssqlKind) DisplayName() string { return "SQL Server" }

func (k *mssqlKind) Prepare(src Source) (json.RawMessage, error) {
	s, err := prepareDatabase(src, 1433, "dbo")
	if err != nil {
		return nil, err
	}
	if s.CDC != nil || len(s.CursorColumns) > 0 {
		return nil, invalid("a SQL Server connection reads every table in full; remove the cursor columns and change capture")
	}
	return json.Marshal(s)
}

// mssqlGuard has the driver hand the guard the host's name, not addresses
// it resolved itself: the guard then refuses a name with any private answer.
type mssqlGuard struct{ Guard }

func (mssqlGuard) HostName() string { return "" }

func (k *mssqlKind) open(s DatabaseSettings, password string) (*sql.DB, error) {
	encrypt := "true"
	if s.DisableTLS {
		encrypt = "disable"
	}
	cfg, err := msdsn.Parse((&url.URL{
		Scheme: "sqlserver", User: url.UserPassword(s.User, password), Host: net.JoinHostPort(s.Host, strconv.Itoa(s.Port)),
		RawQuery: url.Values{"database": {s.Database}, "encrypt": {encrypt}, "app name": {"helix-foundry"},
			"dial timeout": {"10"}, "connection timeout": {"30"}}.Encode(),
	}).String())
	if err != nil {
		return nil, err
	}
	if !s.DisableTLS {
		cfg.TLSConfig = s.tlsConfig()
	}
	connector := mssql.NewConnectorConfig(cfg)
	connector.Dialer = mssqlGuard{k.guard}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	return db, nil
}

func (k *mssqlKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	var s DatabaseSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return Discovery{}, invalid("database settings are malformed")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db, err := k.open(s, src.Secret)
	if err != nil {
		return Discovery{}, connectFailure(err)
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		return Discovery{}, connectFailure(err)
	}

	tables := newTableSet()
	if err := sqlRows(ctx, db, `SELECT c.TABLE_NAME, c.COLUMN_NAME, c.DATA_TYPE, c.IS_NULLABLE
FROM INFORMATION_SCHEMA.COLUMNS c
JOIN INFORMATION_SCHEMA.TABLES t ON t.TABLE_SCHEMA=c.TABLE_SCHEMA AND t.TABLE_NAME=c.TABLE_NAME
WHERE c.TABLE_SCHEMA=@p1 AND t.TABLE_TYPE='BASE TABLE'
ORDER BY c.TABLE_NAME, c.ORDINAL_POSITION`, []any{s.Schema}, func(r *sql.Rows) error {
		var table, column, typ, nullable string
		if err := r.Scan(&table, &column, &typ, &nullable); err != nil {
			return err
		}
		t := tables.table(table)
		t.Columns = append(t.Columns, Column{Name: column, Type: typ, Nullable: nullable == "YES"})
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	if err := sqlRows(ctx, db, `SELECT t.name, c.name
FROM sys.indexes i
JOIN sys.tables t ON t.object_id=i.object_id
JOIN sys.index_columns ic ON ic.object_id=i.object_id AND ic.index_id=i.index_id
JOIN sys.columns c ON c.object_id=ic.object_id AND c.column_id=ic.column_id
WHERE i.is_primary_key=1 AND SCHEMA_NAME(t.schema_id)=@p1
ORDER BY t.name, ic.key_ordinal`, []any{s.Schema}, func(r *sql.Rows) error {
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
	// Foreign keys within the schema; a reference into another schema is dropped.
	if err := sqlRows(ctx, db, `SELECT t.name, c.name, rt.name, rc.name
FROM sys.foreign_key_columns fk
JOIN sys.tables t ON t.object_id=fk.parent_object_id
JOIN sys.columns c ON c.object_id=fk.parent_object_id AND c.column_id=fk.parent_column_id
JOIN sys.tables rt ON rt.object_id=fk.referenced_object_id
JOIN sys.columns rc ON rc.object_id=fk.referenced_object_id AND rc.column_id=fk.referenced_column_id
WHERE SCHEMA_NAME(t.schema_id)=@p1 AND SCHEMA_NAME(rt.schema_id)=@p1
ORDER BY t.name, fk.constraint_object_id, fk.constraint_column_id`, []any{s.Schema}, func(r *sql.Rows) error {
		var table, column, refTable, refColumn string
		if err := r.Scan(&table, &column, &refTable, &refColumn); err != nil {
			return err
		}
		if t, ok := tables.byName[table]; ok {
			t.ForeignKeys = append(t.ForeignKeys, ForeignKey{Column: column, ReferencedTable: refTable, ReferencedColumn: refColumn})
		}
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	return tables.discovery(s.Tables)
}

func (k *mssqlKind) Hint(string) string { return "password set" }

func (k *mssqlKind) Target(settings json.RawMessage) (string, error) { return databaseTarget(settings) }

// Sync copies one table in one statement, so at one moment, with SQL Server
// encoding each row as a JSON object. It reads the columns Discover listed.
func (k *mssqlKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	var s DatabaseSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return table, invalid("database settings are malformed")
	}
	if len(table.Columns) == 0 {
		return table, invalid("table %q is not in this database, or the user cannot read it", table.Name)
	}
	db, err := k.open(s, src.Secret)
	if err != nil {
		return table, connectFailure(err)
	}
	defer db.Close()
	return table, sqlRows(ctx, db, mssqlRowSelect(s.Schema, table), nil, func(r *sql.Rows) error {
		var row []byte
		if err := r.Scan(&row); err != nil {
			return err
		}
		return w.WriteJSON(row)
	})
}

// mssqlRowSelect reads each row of table in schema as SQL Server encodes it in
// JSON. FOR JSON AUTO over the row keeps a column whose name has a dot one
// key, where FOR JSON PATH would nest it. A type FOR JSON refuses (the CLR
// types and sql_variant) is read as its text.
func mssqlRowSelect(schema string, table Table) string {
	fields := make([]string, len(table.Columns))
	for i, c := range table.Columns {
		name := mssqlIdentifier(c.Name)
		field := "t." + name
		switch c.Type {
		case "geography", "geometry", "hierarchyid":
			field += ".ToString()"
		case "sql_variant":
			field = "CAST(" + field + " AS nvarchar(max))"
		}
		fields[i] = field + " AS " + name
	}
	return "SELECT (SELECT r.* FROM (SELECT " + strings.Join(fields, ", ") + ") r FOR JSON AUTO, WITHOUT_ARRAY_WRAPPER, INCLUDE_NULL_VALUES) FROM " +
		mssqlIdentifier(schema) + "." + mssqlIdentifier(table.Name) + " t"
}

func mssqlIdentifier(name string) string { return "[" + strings.ReplaceAll(name, "]", "]]") + "]" }
