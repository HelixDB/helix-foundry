package connector

import (
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/big"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	hdb "github.com/SAP/go-hdb/driver"
	"github.com/SAP/go-hdb/driver/dial"
)

// The sap_hana kind reads SAP HANA and SAP HANA Cloud tables over SQL (the
// hdb protocol, through go-hdb), as a database user with a password,
// dialed through the guard. It reads the column and row tables of the
// schemas chosen, or of every schema but SAP's own, and follows a table
// with a cursor column by change reads (sap_hana_changes.go).
var (
	_ Targeted     = (*sapHanaKind)(nil)
	_ ChangeReader = (*sapHanaKind)(nil)
)

// SAPHanaSettings are an SAP HANA connector's settings; the password is its
// secret.
type SAPHanaSettings struct {
	// Host is the SQL endpoint's host: SAP HANA Cloud's
	// <instance>.hana.<region>.hanacloud.ondemand.com, or a server's name.
	Host string `json:"host"`
	// Port is the SQL port: 443 on SAP HANA Cloud, 3<instance>15 or
	// 3<instance>41 for an on-premises tenant database.
	Port int    `json:"port"`
	User string `json:"user"`
	// Schemas are read; empty reads every schema with a table the user may
	// read, but SAP's own.
	Schemas []string `json:"schemas,omitempty"`
	// Tables limits the sync to these, as SCHEMA.TABLE; empty means every table.
	Tables     []string `json:"tables,omitempty"`
	DisableTLS bool     `json:"disable_tls,omitempty"`
	// CA is a PEM bundle trusted besides the system roots.
	CA string `json:"ca,omitempty"`
	// CursorColumns maps a SCHEMA.TABLE to the column its application
	// updates on every write; a change read reads only rows past its last value.
	CursorColumns map[string]string `json:"cursor_columns,omitempty"`
}

// sapHanaDefaultPort is SAP HANA Cloud's SQL port.
const sapHanaDefaultPort = 443

// sapHanaCloudHostRE is an SAP HANA Cloud instance's SQL endpoint, which
// takes TLS only.
var sapHanaCloudHostRE = regexp.MustCompile(`(?i)\.hanacloud\.ondemand\.com$`)

type sapHanaKind struct {
	guard Guard
}

func (k *sapHanaKind) Name() string        { return "sap_hana" }
func (k *sapHanaKind) DisplayName() string { return "SAP HANA" }

// Prepare checks the settings without dialing. The host may be pasted as
// SAP HANA Cloud Central's SQL endpoint, host:443. Schema, table and
// cursor column names are folded as SAP HANA folds them (sapHanaName):
// every statement quotes them, so they match the objects exactly.
func (k *sapHanaKind) Prepare(src Source) (json.RawMessage, error) {
	var s SAPHanaSettings
	if err := json.Unmarshal(orEmpty(src.Settings), &s); err != nil {
		return nil, invalid("SAP HANA settings are malformed")
	}
	s.Host, s.User = strings.TrimSpace(s.Host), strings.TrimSpace(s.User)
	if host, port, err := net.SplitHostPort(s.Host); err == nil {
		p, err := strconv.Atoi(port)
		switch {
		case err != nil:
			return nil, invalid("enter the SQL endpoint's host, without a scheme or path")
		case s.Port != 0 && s.Port != p:
			return nil, invalid("the host names port %d but the port is %d; give one", p, s.Port)
		}
		s.Host, s.Port = host, p
	}
	switch {
	case s.Host == "" || strings.ContainsAny(s.Host, "/ \t@") || strings.Contains(s.Host, ":") && net.ParseIP(s.Host) == nil:
		return nil, invalid("enter the SQL endpoint's host, such as the one SAP HANA Cloud Central's Copy SQL Endpoint gives")
	case s.User == "":
		return nil, invalid("enter the database user")
	case src.Secret == "":
		return nil, invalid("enter the database user's password")
	}
	if s.Port == 0 {
		s.Port = sapHanaDefaultPort
	}
	switch {
	case s.Port < 1 || s.Port > 65535:
		return nil, invalid("the SQL port must be between 1 and 65535")
	case s.DisableTLS && sapHanaCloudHostRE.MatchString(s.Host):
		return nil, invalid("SAP HANA Cloud takes TLS connections only; choose Require TLS")
	case s.CA != "" && !s.DisableTLS && !x509.NewCertPool().AppendCertsFromPEM([]byte(s.CA)):
		return nil, invalid("the CA certificate is not a PEM certificate")
	}
	if s.DisableTLS {
		s.CA = ""
	}
	s.Schemas = trimmedSet(s.Schemas, sapHanaName)
	s.Tables = trimmedSet(s.Tables, sapHanaTable)
	for _, t := range s.Tables {
		schema, name, ok := strings.Cut(t, ".")
		switch {
		case !ok || schema == "" || name == "":
			return nil, invalid("name table %s as SCHEMA.TABLE", t)
		case len(s.Schemas) > 0 && !slices.Contains(s.Schemas, schema):
			return nil, invalid("table %s is in schema %s, which is not chosen", t, schema)
		}
	}
	cursors := map[string]string{}
	for table, column := range s.CursorColumns {
		table, column = sapHanaTable(strings.TrimSpace(table)), sapHanaName(strings.TrimSpace(column))
		switch {
		case table == "" || column == "":
		case !strings.Contains(table, "."):
			return nil, invalid("name cursor column %s's table %s as SCHEMA.TABLE", column, table)
		case len(s.Tables) > 0 && !slices.Contains(s.Tables, table):
			return nil, invalid("cursor column %s names table %s, which is not chosen", column, table)
		default:
			cursors[table] = column
		}
	}
	s.CursorColumns = nil
	if len(cursors) > 0 {
		s.CursorColumns = cursors
	}
	return json.Marshal(s)
}

// sapHanaUnquotedRE is an identifier SAP HANA reads unquoted, and so
// stores in upper case.
var sapHanaUnquotedRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_#$]*$`)

// sapHanaName is a name as SAP HANA stores it, as SQL would read it
// typed: one in double quotes is exactly what they hold (a doubled quote
// one quote), one that reads unquoted is in upper case (sales is SALES),
// and any other, which SQL would have to quote, is kept as typed.
//
//	sapHanaName("sales")     // "SALES"
//	sapHanaName(`"Sales"`)   // "Sales"
//	sapHanaName("my-schema") // "my-schema"
func sapHanaName(name string) string {
	switch {
	case len(name) >= 2 && strings.HasPrefix(name, `"`) && strings.HasSuffix(name, `"`):
		return strings.ReplaceAll(name[1:len(name)-1], `""`, `"`)
	case sapHanaUnquotedRE.MatchString(name):
		return strings.ToUpper(name)
	}
	return name
}

// sapHanaTable folds SCHEMA.TABLE's two parts as sapHanaName does; a name
// without its dot is kept for Prepare to refuse.
func sapHanaTable(table string) string {
	schema, name, ok := strings.Cut(table, ".")
	if !ok {
		return table
	}
	return sapHanaName(schema) + "." + sapHanaName(name)
}

func (k *sapHanaKind) Hint(string) string { return "password set" }

// Target is the server and what the connection trusts as it: a password
// kept for one is never sent to another.
func (k *sapHanaKind) Target(settings json.RawMessage) (string, error) {
	var s SAPHanaSettings
	if err := json.Unmarshal(settings, &s); err != nil {
		return "", err
	}
	target, err := json.Marshal([]any{strings.ToLower(s.Host), s.Port, s.DisableTLS, s.CA})
	return string(target), err
}

// sapHanaDialer dials through the guard, which resolves the host itself.
type sapHanaDialer struct{ guard Guard }

func (d sapHanaDialer) DialContext(ctx context.Context, address string, _ dial.DialerOptions) (net.Conn, error) {
	return d.guard.DialContext(ctx, "tcp", address)
}

// sapHanaFetchSize is the rows each round trip of a read brings: a read
// holds at most this many rows (and a LOB at a time) in memory.
const sapHanaFetchSize = 500

// open is one connection to the server: TLS verified against the system
// roots plus the CA, unless TLS is off (never for SAP HANA Cloud, which
// Prepare refuses); the password itself never crosses the network, as
// SAP HANA's SCRAM logins prove it without sending it. No routing: the
// connection stays on the host the settings name.
func (k *sapHanaKind) open(s SAPHanaSettings, password string) (*sql.DB, error) {
	cfg := hdb.NewConnectorConfig()
	cfg.Host = net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
	cfg.Username, cfg.Password = s.User, password
	cfg.TLSConfig = DatabaseSettings{Host: s.Host, DisableTLS: s.DisableTLS, CA: s.CA}.tlsConfig()
	cfg.Dialer = sapHanaDialer{guard: k.guard}
	cfg.DialTimeout = 10 * time.Second
	cfg.ApplicationName = "helix-foundry"
	cfg.FetchSize = sapHanaFetchSize
	cfg.EmptyDateAsNull = true
	cfg.ConnectionRouting = false
	cfg.Logger = slog.New(slog.DiscardHandler)
	connector, err := hdb.NewConfigConnector(cfg)
	if err != nil {
		return nil, invalid("the SAP HANA settings are malformed")
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	return db, nil
}

// conn is open's one connection, checked: a refusal is worded for the customer.
func (k *sapHanaKind) conn(ctx context.Context, s SAPHanaSettings, password string) (*sql.DB, *sql.Conn, error) {
	db, err := k.open(s, password)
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
	return nil, nil, sapHanaConnectFailure(err, s.Host)
}

// sapHanaCoded is an error SAP HANA sent, by its code (go-hdb's DBError).
type sapHanaCoded interface {
	error
	Code() int
}

// SAP HANA's error codes (M_ERROR_CODES) the kind words.
const (
	sapHanaAuthFailed     = 10  // ERR_AUTHENTICATION_FAILED: user or password
	sapHanaNoPrivilege    = 258 // ERR_SQL_INSUFF_PRIV
	sapHanaInvalidTable   = 259 // ERR_SQL_INV_TABLE
	sapHanaInvalidSchema  = 362 // ERR_SQL_INV_SCHEMA
	sapHanaPasswordChange = 414 // ERR_SQL_ALTER_PASSWORD_NEEDED
	sapHanaUserLocked     = 416 // ERR_SQL_USER_LOCKED
	sapHanaNotAllowed     = 663 // ERR_SQL_CONNECT_NOT_ALLOWED: a connect restriction
	sapHanaTLSRequired    = 4321
)

// sapHanaConnectFailure words a failed connection for the customer. SAP
// HANA says only "authentication failed" for a wrong user or password (why
// is in its own audit log), so both are named. A password SAP HANA wants
// changed (a new user's, or one past its lifetime) is a rejected credential
// too: syncs stop until a new one is entered. An SAP HANA Cloud instance
// whose allowed connections leave Helix out closes the connection before
// any answer, which reads as the network failing.
func sapHanaConnectFailure(err error, host string) error {
	var coded sapHanaCoded
	if errors.As(err, &coded) {
		switch coded.Code() {
		case sapHanaAuthFailed:
			return rejectedCredential("SAP HANA", err, "SAP HANA refused the login; check the user and password, then test again")
		case sapHanaUserLocked:
			return rejectedCredential("SAP HANA", err, "SAP HANA has locked the user, after too many failed logins or by an administrator; unlock it (ALTER USER … RESET CONNECT ATTEMPTS, or ACTIVATE USER NOW), then test again")
		case sapHanaPasswordChange:
			return rejectedCredential("SAP HANA", err, "SAP HANA wants the user's password changed first (a new user's, or one past its lifetime); set a new one with ALTER USER … PASSWORD … NO FORCE_FIRST_PASSWORD_CHANGE and DISABLE PASSWORD LIFETIME, then enter it here")
		case sapHanaNotAllowed:
			return refused(err, "SAP HANA doesn't allow the user to connect from Helix: its user group's connect restrictions leave Helix's address out")
		case sapHanaTLSRequired:
			return refused(err, "the server takes TLS connections only; choose Require TLS under Connection options, then test again")
		}
	}
	switch {
	case errors.Is(err, ErrPrivateAddress) || tlsFailureRE.MatchString(err.Error()):
		return connectFailure(err)
	case sapHanaCloudHostRE.MatchString(host):
		return refused(err, "could not connect to the SAP HANA Cloud instance; check that it is running and that its allowed connections include Helix's outbound address (SAP HANA Cloud Central › the instance › Manage Configuration › Connections), then test again")
	}
	return refused(err, "could not connect; check the host and the tenant database's SQL port, and that the server is running and reachable, then test again")
}

// sapHanaReadFailure words a refused statement: a privilege the user
// lacks, or an object gone since the test, else the connection failing.
func sapHanaReadFailure(err error, what string) error {
	var coded sapHanaCoded
	if errors.As(err, &coded) {
		switch coded.Code() {
		case sapHanaNoPrivilege:
			return refused(err, "SAP HANA refused to read %s: the user lacks a privilege; GRANT SELECT ON SCHEMA … TO the user, then test again", what)
		case sapHanaInvalidTable, sapHanaInvalidSchema:
			return refused(err, "SAP HANA has no %s any more, or the user may not see it; test the connection again", what)
		}
	}
	return refused(err, "could not read %s from SAP HANA", what)
}

func (k *sapHanaKind) settings(src Source) (SAPHanaSettings, error) {
	var s SAPHanaSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return s, invalid("SAP HANA settings are malformed")
	}
	return s, nil
}

// sapHanaScope is the condition and arguments that keep a catalog view's
// rows to the settings' schemas, or with none to every schema but SAP's:
// SYS, the _SYS_ schemas, and those SYS or a _SYS_ user owns. Catalog views
// list only the objects the user holds a privilege on.
func sapHanaScope(schemas []string) (string, []any) {
	if len(schemas) == 0 {
		return `SCHEMA_NAME IN (SELECT SCHEMA_NAME FROM SYS.SCHEMAS WHERE SCHEMA_NAME <> 'SYS' AND SCHEMA_NAME NOT LIKE '\_SYS%' ESCAPE '\'
  AND SCHEMA_OWNER <> 'SYS' AND SCHEMA_OWNER NOT LIKE '\_SYS%' ESCAPE '\')`, nil
	}
	args := make([]any, len(schemas))
	for i, schema := range schemas {
		args[i] = schema
	}
	return "SCHEMA_NAME IN (?" + strings.Repeat(", ?", len(schemas)-1) + ")", args
}

func (k *sapHanaKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	s, err := k.settings(src)
	if err != nil {
		return Discovery{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	db, conn, err := k.conn(ctx, s, src.Secret)
	if err != nil {
		return Discovery{}, err
	}
	defer db.Close()
	defer conn.Close()
	scope, args := sapHanaScope(s.Schemas)

	// M_TABLES's RECORD_COUNT is the table's rows as SAP HANA keeps them
	// counted: exact for a column table, an estimate for a row table.
	tables := newTableSet()
	seen := map[string]bool{}
	if err := sqlRows(ctx, conn, `SELECT T.SCHEMA_NAME, T.TABLE_NAME, M.RECORD_COUNT FROM SYS.TABLES T
LEFT JOIN SYS.M_TABLES M ON M.SCHEMA_NAME = T.SCHEMA_NAME AND M.TABLE_NAME = T.TABLE_NAME
WHERE T.IS_SYSTEM_TABLE = 'FALSE' AND T.IS_TEMPORARY = 'FALSE' AND T.IS_USER_DEFINED_TYPE = 'FALSE' AND T.`+scope, args, func(r *sql.Rows) error {
		var schema, name string
		var count sql.NullInt64
		if err := r.Scan(&schema, &name, &count); err != nil {
			return err
		}
		seen[schema] = true
		t := tables.table(schema + "." + name)
		if count.Valid {
			t.EstimatedRows = &count.Int64
		}
		return nil
	}); err != nil {
		return Discovery{}, sapHanaReadFailure(err, "the catalog's tables")
	}
	// A DECIMAL's type carries its precision and scale, DECIMAL(12,4); a
	// floating-point DECIMAL has none. An NVARCHAR or VARCHAR carries its
	// length, NVARCHAR(8), which tells an ABAP DATS date from other text.
	if err := sqlRows(ctx, conn, `SELECT SCHEMA_NAME, TABLE_NAME, COLUMN_NAME, DATA_TYPE_NAME, LENGTH, SCALE, IS_NULLABLE
FROM SYS.TABLE_COLUMNS WHERE `+scope+` ORDER BY SCHEMA_NAME, TABLE_NAME, POSITION`, args, func(r *sql.Rows) error {
		var schema, table, column, typ, nullable string
		var length, scale sql.NullInt64
		if err := r.Scan(&schema, &table, &column, &typ, &length, &scale, &nullable); err != nil {
			return err
		}
		t, ok := tables.byName[schema+"."+table]
		if !ok {
			return nil
		}
		switch {
		case typ == "DECIMAL" && length.Valid && scale.Valid:
			typ = fmt.Sprintf("DECIMAL(%d,%d)", length.Int64, scale.Int64)
		case (typ == "NVARCHAR" || typ == "VARCHAR") && length.Valid:
			typ = fmt.Sprintf("%s(%d)", typ, length.Int64)
		}
		t.Columns = append(t.Columns, Column{Name: column, Type: typ, Nullable: nullable == "TRUE"})
		return nil
	}); err != nil {
		return Discovery{}, sapHanaReadFailure(err, "the catalog's columns")
	}
	if err := sqlRows(ctx, conn, `SELECT SCHEMA_NAME, TABLE_NAME, COLUMN_NAME FROM SYS.CONSTRAINTS
WHERE IS_PRIMARY_KEY = 'TRUE' AND `+scope+` ORDER BY SCHEMA_NAME, TABLE_NAME, POSITION`, args, func(r *sql.Rows) error {
		var schema, table, column string
		if err := r.Scan(&schema, &table, &column); err != nil {
			return err
		}
		if t, ok := tables.byName[schema+"."+table]; ok {
			t.PrimaryKey = append(t.PrimaryKey, column)
		}
		return nil
	}); err != nil {
		return Discovery{}, sapHanaReadFailure(err, "the catalog's primary keys")
	}
	// Foreign keys between the tables read; a reference to any other is dropped.
	if err := sqlRows(ctx, conn, `SELECT SCHEMA_NAME, TABLE_NAME, COLUMN_NAME, REFERENCED_SCHEMA_NAME, REFERENCED_TABLE_NAME, REFERENCED_COLUMN_NAME
FROM SYS.REFERENTIAL_CONSTRAINTS WHERE `+scope+` ORDER BY SCHEMA_NAME, TABLE_NAME, CONSTRAINT_NAME, POSITION`, args, func(r *sql.Rows) error {
		var schema, table, column, refSchema, refTable, refColumn string
		if err := r.Scan(&schema, &table, &column, &refSchema, &refTable, &refColumn); err != nil {
			return err
		}
		referenced := refSchema + "." + refTable
		if t, ok := tables.byName[schema+"."+table]; ok && tables.byName[referenced] != nil {
			t.ForeignKeys = append(t.ForeignKeys, ForeignKey{Column: column, ReferencedTable: referenced, ReferencedColumn: refColumn})
		}
		return nil
	}); err != nil {
		return Discovery{}, sapHanaReadFailure(err, "the catalog's foreign keys")
	}
	for _, table := range slices.Sorted(maps.Keys(s.CursorColumns)) {
		if err := checkSAPHanaCursorColumn(tables.byName[table], table, s.CursorColumns[table], !src.ForSync); err != nil {
			return Discovery{}, err
		}
	}
	// A user that may read nothing (its grants revoked, say) is refused,
	// never read as a database whose every table is gone.
	if len(tables.byName) == 0 {
		where := "the schemas chosen"
		if len(s.Schemas) == 0 {
			where = "any schema"
		}
		return Discovery{}, refused(nil, "the user can read no table in %s; GRANT SELECT ON SCHEMA … TO the user, then test again", where)
	}
	d, err := tables.discovery(s.Tables)
	if err != nil {
		return Discovery{}, err
	}
	for _, schema := range s.Schemas {
		if !seen[schema] {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: schema,
				Reason: "no table the user can read; GRANT SELECT ON SCHEMA " + sapHanaIdentifier(schema) + " TO the user, or check the name's case"})
		}
	}
	return d, nil
}

// Sync reads every row of one table in one statement, streamed
// sapHanaFetchSize rows at a time.
func (k *sapHanaKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	s, err := k.settings(src)
	if err != nil {
		return table, err
	}
	db, conn, err := k.conn(ctx, s, src.Secret)
	if err != nil {
		return table, err
	}
	defer db.Close()
	defer conn.Close()
	return table, sapHanaRows(ctx, conn, table.Name, "SELECT "+sapHanaSelectList(table)+" FROM "+sapHanaTableName(table.Name), nil, w.WriteJSON)
}

// sapHanaSelectList names a table's columns in order, a spatial one as its
// well-known text (ST_AsWKT), so a row reads as JSON; a table Discover
// found no columns for reads them all.
func sapHanaSelectList(t Table) string {
	if len(t.Columns) == 0 {
		return "*"
	}
	columns := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		columns[i] = sapHanaIdentifier(c.Name)
		if c.Type == "ST_GEOMETRY" || c.Type == "ST_POINT" {
			columns[i] += ".ST_AsWKT() AS " + sapHanaIdentifier(c.Name)
		}
	}
	return strings.Join(columns, ", ")
}

// sapHanaRows runs query, a read of table, and writes each row as one JSON
// object, its columns in order, each value as sapHanaCell maps it. Full and
// change reads both encode here, so a row's bytes match. The read runs in a
// read-only transaction, as SAP HANA streams a LOB only outside auto-commit.
func sapHanaRows(ctx context.Context, conn *sql.Conn, table, query string, args []any, write func([]byte) error) error {
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return sapHanaReadFailure(err, table)
	}
	defer func() { _ = tx.Rollback() }() // the read changed nothing
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return sapHanaReadFailure(err, table)
	}
	defer rows.Close()
	types, err := rows.ColumnTypes()
	if err != nil {
		return err
	}
	names := make([]string, len(types))
	cells := make([]sapHanaCell, len(types))
	scan := make([]any, len(types))
	for i, t := range types {
		names[i], scan[i] = t.Name(), &cells[i]
		cells[i].typ = t.DatabaseTypeName()
	}
	values := make([]any, len(types))
	for rows.Next() {
		if err := rows.Scan(scan...); err != nil {
			return fmt.Errorf("read rows: %w", err)
		}
		for i := range cells {
			values[i] = cells[i].value
		}
		row, err := jsonObject(names, values)
		if err != nil {
			return err
		}
		if err := write(row); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return sapHanaReadFailure(err, table)
	}
	return nil
}

// sapHanaCell scans one column of a row into its JSON value, by the
// column's type as go-hdb names it on the wire: integers as numbers;
// DECIMAL and SMALLDECIMAL as their exact digits in a string, never a
// float, a fixed DECIMAL(p,s) with its s places; REAL and DOUBLE as numbers
// (NaN and infinities as strings); BOOLEAN as a boolean; DATE, TIME,
// SECONDDATE and TIMESTAMP in ISO 8601 without an offset, as SAP HANA keeps
// them; character types, CLOB and NCLOB (a spatial column's well-known
// text too) as strings; BINARY, VARBINARY and BLOB as base64.
type sapHanaCell struct {
	typ   string
	value any
}

// sapHanaDecimal is a decimal value as go-hdb hands it over: its
// coefficient and exponent (database/sql's decimal decomposer).
type sapHanaDecimal interface {
	Decompose(buf []byte) (form byte, negative bool, coefficient []byte, exponent int32)
}

func (c *sapHanaCell) Scan(src any) error {
	c.value = nil
	switch v := src.(type) {
	case nil:
	case bool, int64, string:
		c.value = v
	case float64:
		c.value = v
		if math.IsNaN(v) || math.IsInf(v, 0) {
			c.value = strconv.FormatFloat(v, 'g', -1, 64)
		}
	case sapHanaDecimal:
		c.value = decimalDigits(v.Decompose(nil))
	case []byte:
		switch c.typ {
		case "BINARY", "VARBINARY", "BSTRING":
			c.value = base64.StdEncoding.EncodeToString(v)
		default:
			c.value = string(v)
		}
	case time.Time:
		switch c.typ {
		case "DATE", "DAYDATE":
			c.value = v.Format(time.DateOnly)
		case "TIME", "SECONDTIME":
			c.value = v.Format(time.TimeOnly)
		case "SECONDDATE":
			c.value = v.Format("2006-01-02T15:04:05")
		default:
			c.value = v.Format("2006-01-02T15:04:05.9999999")
		}
	default:
		// A LOB arrives as its locator, read whole through it.
		var b []byte
		if err := hdb.ScanLobBytes(src, &b); err != nil {
			return fmt.Errorf("read a %s value: %w", c.typ, err)
		}
		c.value = string(b)
		if c.typ == "BLOB" {
			c.value = base64.StdEncoding.EncodeToString(b)
		}
	}
	return nil
}

// decimalDigits writes a decimal (a coefficient's big-endian bytes times
// ten to exponent) as its exact digits: -0.0125 for 125 and -4, 1200 for
// 12 and 2. form 1 is an infinity and 2 NaN, which SAP HANA never stores.
//
//	decimalDigits(0, false, []byte{0x04, 0x65}, -4) // "0.1125"
func decimalDigits(form byte, negative bool, coefficient []byte, exponent int32) string {
	switch form {
	case 1:
		if negative {
			return "-Infinity"
		}
		return "Infinity"
	case 2:
		return "NaN"
	}
	digits := new(big.Int).SetBytes(coefficient).String()
	switch {
	case exponent > 0:
		digits += strings.Repeat("0", int(exponent))
	case exponent < 0:
		places := int(-exponent)
		if len(digits) <= places {
			digits = strings.Repeat("0", places-len(digits)+1) + digits
		}
		digits = digits[:len(digits)-places] + "." + digits[len(digits)-places:]
	}
	if negative && strings.Trim(digits, "0.") != "" {
		digits = "-" + digits
	}
	return digits
}

// sapHanaIdentifier quotes a name exactly as SAP HANA reports it.
func sapHanaIdentifier(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// sapHanaTableName is SCHEMA.TABLE quoted.
func sapHanaTableName(table string) string {
	schema, name, _ := strings.Cut(table, ".")
	return sapHanaIdentifier(schema) + "." + sapHanaIdentifier(name)
}
