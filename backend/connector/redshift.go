package connector

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The redshift kind reads one schema of an Amazon Redshift database, a
// provisioned cluster's or a Serverless workgroup's, over Redshift's
// PostgreSQL wire protocol (pgx), dialed through the guard, always over TLS
// verified against Amazon's certificate authorities (redshift_ca.crt, the
// bundle Redshift's drivers ship): an endpoint is always Amazon's, so there
// is neither a CA to paste nor a way to turn verification off.
//
// It signs in as a database user with a password, or through the
// customer's IAM role (redshift_iam.go): Helix assumes it with the
// workspace's external ID as the s3 kind does, then asks Redshift for
// temporary database credentials.
//
// Redshift lacks most of PostgreSQL's catalog functions (row_to_json,
// unnest, format_type), so discovery reads its own system views
// (svv_tables, svv_columns) and constraint rows, and rows come back as
// text, each value mapped by its type (redshiftValue). A full read pages
// through a keyed table by its key, inside one read-only transaction, so
// its pages see one snapshot; a table with a cursor column is followed by
// change reads (redshift_changes.go), since Redshift has no logical
// replication.
var (
	_ Targeted     = (*redshiftKind)(nil)
	_ ChangeReader = (*redshiftKind)(nil)
	_ RoleSetup    = (*redshiftKind)(nil)
)

//go:embed redshift_ca.crt
var redshiftCAs []byte

// redshiftRoots are Amazon Root CA 1 to 4, which every Redshift endpoint's
// certificate (issued by ACM) chains to.
var redshiftRoots = sync.OnceValue(func() *x509.CertPool {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(redshiftCAs) {
		panic("connector: redshift_ca.crt holds no certificate")
	}
	return pool
})

// RedshiftSettings are a Redshift connector's stored settings. Exactly one
// of Password and Role is set; a password is the connector's secret, and a
// role has none.
type RedshiftSettings struct {
	// Host is the endpoint, lower case, without its port or database.
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	// Schema is the one schema read, as Redshift stores it (redshiftName).
	Schema   string            `json:"schema"`
	Password *RedshiftPassword `json:"password,omitempty"`
	Role     *RedshiftRole     `json:"role,omitempty"`
	// Tables limits the sync to these; empty means every table.
	Tables []string `json:"tables,omitempty"`
	// CursorColumns maps a table to the column its application updates on
	// every write; a change read reads only rows past its last value.
	CursorColumns map[string]string `json:"cursor_columns,omitempty"`
}

// RedshiftPassword signs in as a database user.
type RedshiftPassword struct {
	User string `json:"user"`
}

// RedshiftRole signs in through the customer's IAM role.
type RedshiftRole struct {
	ARN string `json:"arn"`
}

// redshiftPort is Redshift's default port.
const redshiftPort = 5439

// redshiftPageRows is how many rows one page of a keyed table's full read
// asks for. Rows stream through pgx one at a time, so it bounds the work
// each query asks of the cluster, not memory here.
const redshiftPageRows = 250_000

type redshiftKind struct {
	guard Guard
	// files is the s3 kind, whose chain into a customer's role a role
	// connection takes, with its options, timeouts and STS endpoint.
	files *s3Kind
	// roots replace Amazon's certificate authorities in tests.
	roots *x509.CertPool
	// redshift and serverless replace AWS's API endpoints in tests.
	redshift, serverless string
	// pageRows replaces redshiftPageRows in tests.
	pageRows int
	// clock is SQL for the read's transaction's start in UTC: empty is
	// Redshift's SYSDATE; tests on PostgreSQL give LOCALTIMESTAMP.
	clock string
}

func (k *redshiftKind) Name() string        { return "redshift" }
func (k *redshiftKind) DisplayName() string { return "Amazon Redshift" }

// Setup is the s3 kind's: the same connector role and external ID.
func (k *redshiftKind) Setup(workspaceID string) (string, string, bool) {
	return k.files.Setup(workspaceID)
}

// Hint names the access: a role has no secret.
func (k *redshiftKind) Hint(secret string) string {
	if secret == "" {
		return "IAM role"
	}
	return "password set"
}

// Target is the endpoint and port: a password kept for one server is never
// sent to another.
func (k *redshiftKind) Target(settings json.RawMessage) (string, error) {
	var s RedshiftSettings
	if err := json.Unmarshal(settings, &s); err != nil {
		return "", err
	}
	target, err := json.Marshal([]any{s.Host, s.Port})
	return string(target), err
}

// redshiftEndpoint is what an Amazon endpoint names: a provisioned
// cluster, or a Serverless workgroup, and its region.
type redshiftEndpoint struct {
	Serverless bool
	// Name is the cluster identifier or the workgroup name.
	Name   string
	Region string
	// Account is a workgroup endpoint's AWS account; a cluster's names none.
	Account string
}

var (
	redshiftClusterRE   = regexp.MustCompile(`^([a-z][a-z0-9-]{0,62})\.[a-z0-9]+\.([a-z0-9-]+)\.redshift\.amazonaws\.com$`)
	redshiftWorkgroupRE = regexp.MustCompile(`^([a-z0-9-]{3,64})\.(\d{12})\.([a-z0-9-]+)\.redshift-serverless\.amazonaws\.com$`)
)

// redshiftEndpointOf reads a lower-case endpoint host; ok is false for any
// other host, such as a custom domain name.
//
//	redshiftEndpointOf("sales.c1abc2.us-west-2.redshift.amazonaws.com")
//	// {Name: "sales", Region: "us-west-2"}, true
//	redshiftEndpointOf("default.123456789012.eu-west-1.redshift-serverless.amazonaws.com")
//	// {Serverless: true, Name: "default", Region: "eu-west-1", Account: "123456789012"}, true
func redshiftEndpointOf(host string) (redshiftEndpoint, bool) {
	if m := redshiftClusterRE.FindStringSubmatch(host); m != nil && regionRE.MatchString(m[2]) {
		return redshiftEndpoint{Name: m[1], Region: m[2]}, true
	}
	if m := redshiftWorkgroupRE.FindStringSubmatch(host); m != nil && regionRE.MatchString(m[3]) {
		return redshiftEndpoint{Serverless: true, Name: m[1], Account: m[2], Region: m[3]}, true
	}
	return redshiftEndpoint{}, false
}

// redshiftSplitEndpoint reads a host as the console shows an endpoint,
// with its port and database (host:5439/dev), or as a JDBC URL
// (jdbc:redshift://host:5439/dev), into its parts: the host in lower case,
// port 0 and database "" when it names none.
//
//	redshiftSplitEndpoint("jdbc:redshift://Sales.c1abc2.us-west-2.redshift.amazonaws.com:5439/Dev?ssl=true")
//	// "sales.c1abc2.us-west-2.redshift.amazonaws.com", 5439, "Dev", nil
func redshiftSplitEndpoint(typed string) (host string, port int, database string, err error) {
	rest := strings.TrimSpace(typed)
	if _, after, ok := strings.Cut(rest, "://"); ok {
		rest = after
	}
	rest, _, _ = strings.Cut(rest, "?")
	rest, database, _ = strings.Cut(rest, "/")
	database = strings.TrimSpace(strings.TrimSuffix(database, "/"))
	if h, p, ok := strings.Cut(rest, ":"); ok {
		n, perr := strconv.Atoi(p)
		if perr != nil {
			return "", 0, "", invalid("the endpoint's port must be a number, like 5439")
		}
		rest, port = h, n
	}
	return strings.ToLower(strings.TrimSpace(rest)), port, database, nil
}

// redshiftUnquotedRE is an identifier Redshift reads unquoted, and so
// stores in lower case.
var redshiftUnquotedRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]*$`)

// redshiftName is a schema, table or column name as Redshift stores it,
// as SQL would read it typed: one in double quotes is exactly what they
// hold, one that reads unquoted is in lower case (Sales is sales), and any
// other is kept as typed. Every statement quotes the result.
//
//	redshiftName("Sales")     // "sales"
//	redshiftName(`"Sales"`)   // "Sales"
//	redshiftName("my-table")  // "my-table"
func redshiftName(name string) string {
	switch {
	case len(name) >= 2 && strings.HasPrefix(name, `"`) && strings.HasSuffix(name, `"`):
		return strings.ReplaceAll(name[1:len(name)-1], `""`, `"`)
	case redshiftUnquotedRE.MatchString(name):
		return strings.ToLower(name)
	}
	return name
}

// Prepare checks the settings without dialing: the endpoint (pasted whole,
// its port and database are taken from it), the database, exactly one of a
// password and a role, and the names, folded as Redshift folds them.
func (k *redshiftKind) Prepare(src Source) (json.RawMessage, error) {
	var s RedshiftSettings
	if err := json.Unmarshal(orEmpty(src.Settings), &s); err != nil {
		return nil, invalid("Redshift settings are malformed")
	}
	host, port, database, err := redshiftSplitEndpoint(s.Host)
	if err != nil {
		return nil, err
	}
	s.Database = strings.TrimSpace(s.Database)
	switch {
	case host == "" || strings.ContainsAny(host, " \t/"):
		return nil, invalid("enter the endpoint, like examplecluster.abc123xyz789.us-west-2.redshift.amazonaws.com")
	case port != 0 && s.Port != 0 && port != s.Port:
		return nil, invalid("the endpoint names port %d but the port is %d; keep one", port, s.Port)
	case database != "" && s.Database != "" && database != s.Database:
		return nil, invalid("the endpoint names database %s but the database is %s; keep one", database, s.Database)
	}
	s.Host = host
	if s.Port == 0 {
		s.Port = port
	}
	if s.Port == 0 {
		s.Port = redshiftPort
	}
	if s.Database == "" {
		s.Database = database
	}
	switch {
	case s.Port < 1 || s.Port > 65535:
		return nil, invalid("the port must be between 1 and 65535")
	case s.Database == "":
		return nil, invalid("enter the database name, like dev")
	}
	if s.Schema = redshiftName(strings.TrimSpace(s.Schema)); s.Schema == "" {
		s.Schema = "public"
	}
	switch {
	case (s.Password == nil) == (s.Role == nil):
		return nil, invalid("choose a database user with a password, or an IAM role")
	case s.Password != nil:
		if s.Password.User = strings.TrimSpace(s.Password.User); s.Password.User == "" {
			return nil, invalid("enter the database user")
		}
		if src.Secret == "" {
			return nil, invalid("enter the database user's password")
		}
	default:
		if err := k.prepareRole(&s, src.Secret); err != nil {
			return nil, err
		}
	}
	s.Tables = trimmedSet(s.Tables, redshiftName)
	cursors := map[string]string{}
	for table, column := range s.CursorColumns {
		table, column = redshiftName(strings.TrimSpace(table)), redshiftName(strings.TrimSpace(column))
		switch {
		case table == "" || column == "":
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

// prepareRole checks a role's settings: its ARN, an Amazon endpoint that
// names the cluster or workgroup and its region, and role access on here.
func (k *redshiftKind) prepareRole(s *RedshiftSettings, secret string) error {
	s.Role.ARN = strings.TrimSpace(s.Role.ARN)
	ep, ok := redshiftEndpointOf(s.Host)
	switch {
	case secret != "":
		return invalid("an IAM role signs in without a password; leave it blank")
	case !roleARNRE.MatchString(s.Role.ARN):
		return invalid(msgRoleARN)
	case !ok:
		return invalid("an IAM role needs the cluster's or workgroup's own endpoint, ending .redshift.amazonaws.com or .redshift-serverless.amazonaws.com, which names it and its region; a custom domain signs in with a password")
	case slices.ContainsFunc(noRegionFor, func(p string) bool { return strings.HasPrefix(ep.Region, p) }):
		return invalid("IAM role sign-in isn't available in %s; sign in with a password", ep.Region)
	case k.files == nil || k.files.hop1 == nil:
		return invalid(msgRedshiftNoRole)
	}
	return nil
}

const msgRedshiftNoRole = "IAM role sign-in is not available here; sign in with a database user and password"

// user is the database user the settings sign in as.
func (s RedshiftSettings) user() string {
	switch {
	case s.Password != nil:
		return s.Password.User
	case s.Role != nil:
		return redshiftRoleUser(s.Role.ARN)
	}
	return ""
}

func decodeRedshiftSettings(raw json.RawMessage) (RedshiftSettings, error) {
	var s RedshiftSettings
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, invalid("Redshift settings are malformed")
	}
	return s, nil
}

// connect signs in, through the role when the settings name one (probe:
// first proving its trust requires this workspace's external ID), and sets
// the session to UTC and ISO dates, which every value and cursor bound is
// read in.
func (k *redshiftKind) connect(ctx context.Context, src Source, s RedshiftSettings, probe bool) (*pgx.Conn, error) {
	user, password := "", src.Secret
	if s.Password != nil {
		user = s.Password.User
	} else {
		var err error
		if user, password, err = k.iamLogin(ctx, s, src.WorkspaceID, probe); err != nil {
			return nil, err
		}
	}
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return nil, err
	}
	roots := k.roots
	if roots == nil {
		roots = redshiftRoots()
	}
	cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password = s.Host, uint16(s.Port), s.Database, user, password
	cfg.TLSConfig = &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12, RootCAs: roots}
	cfg.Fallbacks = nil
	cfg.ConnectTimeout = 15 * time.Second
	cfg.RuntimeParams = map[string]string{"application_name": "helix-foundry"}
	// One round trip, text parameters the server types itself, and text
	// results: Redshift serves no binary formats for its own types.
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	cfg.LookupFunc = func(ctx context.Context, host string) ([]string, error) {
		addrs, err := k.guard.Resolve(ctx, host)
		if err != nil {
			return nil, err
		}
		out := make([]string, len(addrs))
		for i, a := range addrs {
			out[i] = a.String()
		}
		return out, nil
	}
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return k.guard.DialContext(ctx, network, addr)
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, redshiftFailure(err, s)
	}
	for _, set := range []string{"SET timezone TO 'UTC'", "SET datestyle TO 'ISO, MDY'"} {
		if _, err := conn.Exec(ctx, set); err != nil {
			_ = conn.Close(context.Background()) // the session is unusable
			return nil, redshiftFailure(err, s)
		}
	}
	return conn, nil
}

// redshiftFailure words a driver error for the customer. Driver text can
// echo the host or user, so it stays in the wrapped error only; it never
// holds the password.
func redshiftFailure(err error, s RedshiftSettings) error {
	var pgErr *pgconn.PgError
	var unknownCA x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalidCert x509.CertificateInvalidError
	var netErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, ErrPrivateAddress):
		return invalid("that host is not on the public internet; Helix can only reach a publicly accessible cluster or workgroup")
	case errors.As(err, &pgErr):
		switch pgErr.Code {
		case "28000", "28P01":
			if s.Role != nil {
				return rejectedCredential("Amazon Redshift", err, "Redshift refused the role's temporary credentials; check the role's permissions, then test again")
			}
			return rejectedCredential("Amazon Redshift", err, "Redshift refused the sign-in; check the user and password, then test again")
		case "3D000":
			return refused(err, "database %s does not exist on this cluster or workgroup; check its name", s.Database)
		case "3F000":
			return refused(err, "schema %s does not exist in database %s; check its name", s.Schema, s.Database)
		case "42501":
			return refused(err, "%s may not read schema %s; grant it USAGE on the schema and SELECT on its tables", redshiftIdentifier(s.user()), s.Schema)
		case "53300":
			return refused(err, "Redshift has no connection free; Helix will retry")
		}
		return refused(err, "Redshift refused a query; check the settings and the user's permissions, then test again")
	case errors.As(err, &unknownCA), errors.As(err, &hostname), errors.As(err, &invalidCert), tlsFailureRE.MatchString(err.Error()) && !errors.As(err, &netErr):
		return refused(err, "TLS verification failed: %s didn't present a certificate Amazon issued for it; check the endpoint", s.Host)
	case errors.As(err, &netErr), errors.Is(err, context.DeadlineExceeded):
		return refused(err, "could not connect to %s:%d; check the endpoint and port, that the cluster or workgroup is publicly accessible, and that its security group allows Helix's address", s.Host, s.Port)
	}
	return refused(err, "could not read from Redshift; check the connection settings, then test again")
}

func (k *redshiftKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	s, err := decodeRedshiftSettings(src.Settings)
	if err != nil {
		return Discovery{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	conn, err := k.connect(ctx, src, s, true)
	if err != nil {
		return Discovery{}, err
	}
	defer func() { _ = conn.Close(context.Background()) }() // a read-only session
	tables, unavailable, err := redshiftCatalog(ctx, conn, s)
	if err != nil {
		return Discovery{}, err
	}
	if len(tables.byName) == 0 {
		// Never an empty source: a revoked grant or a renamed schema would
		// otherwise read as every table gone.
		user := redshiftIdentifier(s.user())
		if len(unavailable) > 0 {
			return Discovery{}, refused(nil, "%s may not SELECT from any table in schema %s; GRANT SELECT ON ALL TABLES IN SCHEMA %s TO %s",
				user, s.Schema, redshiftIdentifier(s.Schema), user)
		}
		return Discovery{}, refused(nil, "schema %s has no tables %s can see; check the schema's name, then GRANT USAGE ON SCHEMA %s TO %s",
			s.Schema, user, redshiftIdentifier(s.Schema), user)
	}
	for _, table := range slices.Sorted(maps.Keys(s.CursorColumns)) {
		if err := checkRedshiftCursorColumn(tables.byName[table], table, s.CursorColumns[table]); err != nil {
			return Discovery{}, err
		}
	}
	d, err := tables.discovery(s.Tables)
	if err != nil {
		return Discovery{}, err
	}
	d.Unavailable = unavailable
	return d, nil
}

// redshiftCatalog reads the schema's tables, the ones the user may not
// SELECT from, their columns with their types as Redshift writes them,
// their primary and foreign keys, and Redshift's row estimates.
func redshiftCatalog(ctx context.Context, conn *pgx.Conn, s RedshiftSettings) (*tableSet, []Unavailable, error) {
	tables := newTableSet()
	var unavailable []Unavailable
	if err := redshiftRowsOf(ctx, conn, `SELECT table_name, has_table_privilege(quote_ident(table_schema) || '.' || quote_ident(table_name), 'select')
FROM svv_tables WHERE table_catalog = current_database() AND table_schema = $1 AND table_type = 'BASE TABLE'`, []any{s.Schema}, func(raw [][]byte) {
		if !redshiftTrue(raw[1]) {
			unavailable = append(unavailable, Unavailable{Name: string(raw[0]), Reason: "the user may not SELECT from it"})
			return
		}
		tables.table(string(raw[0]))
	}); err != nil {
		return nil, nil, redshiftFailure(err, s)
	}
	if err := redshiftRowsOf(ctx, conn, `SELECT table_name, column_name, data_type, character_maximum_length, numeric_precision, numeric_scale, is_nullable
FROM svv_columns WHERE table_catalog = current_database() AND table_schema = $1 ORDER BY table_name, ordinal_position`, []any{s.Schema}, func(raw [][]byte) {
		if t, ok := tables.byName[string(raw[0])]; ok {
			t.Columns = append(t.Columns, Column{Name: string(raw[1]), Type: redshiftType(string(raw[2]), raw[3], raw[4], raw[5]),
				Nullable: strings.EqualFold(string(raw[6]), "YES")})
		}
	}); err != nil {
		return nil, nil, redshiftFailure(err, s)
	}
	if err := redshiftKeys(ctx, conn, s, tables); err != nil {
		return nil, nil, err
	}
	// Estimates only: a user who may not read svv_table_info gets none.
	_ = redshiftRowsOf(ctx, conn, `SELECT "table", tbl_rows FROM svv_table_info WHERE "schema" = $1`, []any{s.Schema}, func(raw [][]byte) {
		t, ok := tables.byName[string(raw[0])]
		if n, err := strconv.ParseInt(string(raw[1]), 10, 64); ok && err == nil {
			t.EstimatedRows = &n
		}
	})
	slices.SortFunc(unavailable, func(a, b Unavailable) int { return strings.Compare(a.Name, b.Name) })
	return tables, unavailable, nil
}

// redshiftKeys reads the schema's primary and foreign keys: Redshift keeps
// them as informational constraints, and has none of the array functions
// that would unnest a constraint's columns, so its column numbers come
// back as an array's text ({1,2}) and are named from pg_attribute here. A
// foreign key into another schema is dropped.
func redshiftKeys(ctx context.Context, conn *pgx.Conn, s RedshiftSettings, tables *tableSet) error {
	names := map[string]map[int]string{}
	if err := redshiftRowsOf(ctx, conn, `SELECT c.relname, a.attnum, a.attname FROM pg_attribute a
JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = $1 AND c.relkind = 'r' AND a.attnum > 0 AND NOT a.attisdropped`, []any{s.Schema}, func(raw [][]byte) {
		n, err := strconv.Atoi(string(raw[1]))
		if err != nil {
			return
		}
		if names[string(raw[0])] == nil {
			names[string(raw[0])] = map[int]string{}
		}
		names[string(raw[0])][n] = string(raw[2])
	}); err != nil {
		return redshiftFailure(err, s)
	}
	return redshiftRowsOf(ctx, conn, `SELECT c.relname, con.contype, con.conkey, con.confkey, rc.relname, rn.nspname FROM pg_constraint con
JOIN pg_class c ON c.oid = con.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_class rc ON rc.oid = con.confrelid LEFT JOIN pg_namespace rn ON rn.oid = rc.relnamespace
WHERE n.nspname = $1 AND con.contype IN ('p', 'f') ORDER BY c.relname, con.conname`, []any{s.Schema}, func(raw [][]byte) {
		table := string(raw[0])
		t, ok := tables.byName[table]
		if !ok {
			return
		}
		columns, ok := redshiftColumnNames(names[table], string(raw[2]))
		if !ok {
			return
		}
		switch string(raw[1]) {
		case "p":
			t.PrimaryKey = columns
		case "f":
			refTable := string(raw[4])
			if string(raw[5]) != s.Schema {
				return
			}
			refs, ok := redshiftColumnNames(names[refTable], string(raw[3]))
			if !ok || len(refs) != len(columns) {
				return
			}
			for i, c := range columns {
				t.ForeignKeys = append(t.ForeignKeys, ForeignKey{Column: c, ReferencedTable: refTable, ReferencedColumn: refs[i]})
			}
		}
	})
}

// redshiftColumnNames names the columns of an int2[] in its text form,
// {1,2}, in order; ok is false for any it can't read or name.
func redshiftColumnNames(byNumber map[int]string, array string) ([]string, bool) {
	inner, open := strings.CutPrefix(array, "{")
	inner, closed := strings.CutSuffix(inner, "}")
	if !open || !closed || inner == "" {
		return nil, false
	}
	var out []string
	for _, part := range strings.Split(inner, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		name, known := byNumber[n]
		if err != nil || !known {
			return nil, false
		}
		out = append(out, name)
	}
	return out, true
}

// redshiftType writes a column's type as Redshift declares it: its
// svv_columns data_type, with a string's length or a decimal's precision
// and scale. A cast to it holds any value of the column.
//
//	redshiftType("numeric", nil, []byte("18"), []byte("2"))               // "numeric(18,2)"
//	redshiftType("character varying", []byte("256"), nil, nil)            // "character varying(256)"
//	redshiftType("timestamp with time zone", nil, nil, nil)               // "timestamp with time zone"
func redshiftType(dataType string, length, precision, scale []byte) string {
	switch dataType {
	case "character varying", "character":
		if n, err := strconv.Atoi(string(length)); err == nil && n > 0 {
			return fmt.Sprintf("%s(%d)", dataType, n)
		}
	case "numeric":
		p, errP := strconv.Atoi(string(precision))
		sc, errS := strconv.Atoi(string(scale))
		if errP == nil && errS == nil && p > 0 {
			return fmt.Sprintf("numeric(%d,%d)", p, sc)
		}
	}
	return dataType
}

// redshiftTypeRE is a type as redshiftType writes one, which a cast takes.
var redshiftTypeRE = regexp.MustCompile(`^[a-z][a-z ]*(\(\d+(,\d+)?\))?$`)

// redshiftRowsOf runs a catalog query and hands each row's text values to each.
func redshiftRowsOf(ctx context.Context, conn *pgx.Conn, query string, args []any, each func(raw [][]byte)) error {
	rows, err := conn.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		each(rows.RawValues())
	}
	return rows.Err()
}

func redshiftTrue(raw []byte) bool {
	v := string(raw)
	return v == "t" || v == "true" || v == "1"
}

// Sync copies one table in one read-only transaction, so every page of it
// sees one snapshot. A keyed table is read in pages ordered by its key,
// each starting past the last page's last key; a table without a key in
// one streamed query.
func (k *redshiftKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	s, err := decodeRedshiftSettings(src.Settings)
	if err != nil {
		return table, err
	}
	conn, err := k.connect(ctx, src, s, false)
	if err != nil {
		return table, err
	}
	defer func() { _ = conn.Close(context.Background()) }() // a read-only session
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return table, redshiftFailure(err, s)
	}
	defer func() { _ = tx.Rollback(context.Background()) }() // the read changed nothing
	pageRows := k.pageRows
	if pageRows <= 0 {
		pageRows = redshiftPageRows
	}
	if err := redshiftCopy(ctx, tx, s, table, pageRows, w.WriteJSON); err != nil {
		return table, err
	}
	return table, nil
}

// redshiftCopy writes every row of table: by key in pages of pageRows, then
// the rows whose key holds a null (a key Redshift doesn't enforce), or, for
// a table without a key, all in one query.
func redshiftCopy(ctx context.Context, tx pgx.Tx, s RedshiftSettings, table Table, pageRows int, write func([]byte) error) error {
	name := redshiftTableName(s.Schema, table.Name)
	if len(table.PrimaryKey) == 0 {
		_, err := redshiftRows(ctx, tx, s, "SELECT * FROM "+name, nil, nil, write)
		return err
	}
	types := make([]string, len(table.PrimaryKey))
	nullable := false
	for i, column := range table.PrimaryKey {
		// A type goes into the query's casts, so it must read as one.
		if types[i] = cursorColumnType(table, column); !redshiftTypeRE.MatchString(types[i]) {
			return fmt.Errorf("key column %s of %s has type %q, which a query can't cast to", column, table.Name, types[i])
		}
		nullable = nullable || slices.ContainsFunc(table.Columns, func(c Column) bool { return c.Name == column && c.Nullable })
	}
	var after []string
	for {
		query, args := redshiftPageQuery(name, table.PrimaryKey, types, after, pageRows)
		last, err := redshiftRows(ctx, tx, s, query, args, table.PrimaryKey, write)
		if err != nil {
			return err
		}
		if last.rows < pageRows {
			break
		}
		after = last.key
	}
	if !nullable {
		return nil
	}
	var anyNull []string
	for _, column := range table.PrimaryKey {
		anyNull = append(anyNull, redshiftIdentifier(column)+" IS NULL")
	}
	_, err := redshiftRows(ctx, tx, s, "SELECT * FROM "+name+" WHERE "+strings.Join(anyNull, " OR "), nil, nil, write)
	return err
}

// redshiftPageQuery is one page of a keyed table's rows in key order,
// those with a null key column left for the last query: past after, the
// last page's last key, when there is one. Redshift compares no row
// values, so (a, b) > (x, y) is spelt a > x OR (a = x AND b > y), each
// bound cast to its column's type.
//
//	redshiftPageQuery(`"s"."t"`, []string{"a", "b"}, []string{"integer", "date"}, []string{"1", "2026-01-02"}, 100)
//	// SELECT * FROM "s"."t" WHERE "a" IS NOT NULL AND "b" IS NOT NULL AND ("a" > CAST($1 AS integer)
//	//   OR "a" = CAST($1 AS integer) AND "b" > CAST($2 AS date)) ORDER BY "a", "b" LIMIT 100
func redshiftPageQuery(name string, key, types, after []string, limit int) (string, []any) {
	var where, order []string
	for _, column := range key {
		where = append(where, redshiftIdentifier(column)+" IS NOT NULL")
		order = append(order, redshiftIdentifier(column))
	}
	var args []any
	if after != nil {
		var terms []string
		for i := range key {
			var parts []string
			for j := 0; j < i; j++ {
				parts = append(parts, fmt.Sprintf("%s = CAST($%d AS %s)", redshiftIdentifier(key[j]), j+1, types[j]))
			}
			parts = append(parts, fmt.Sprintf("%s > CAST($%d AS %s)", redshiftIdentifier(key[i]), i+1, types[i]))
			terms = append(terms, strings.Join(parts, " AND "))
		}
		where = append(where, "("+strings.Join(terms, " OR ")+")")
		for _, v := range after {
			args = append(args, v)
		}
	}
	return fmt.Sprintf("SELECT * FROM %s WHERE %s ORDER BY %s LIMIT %d", name, strings.Join(where, " AND "), strings.Join(order, ", "), limit), args
}

// redshiftLast is what a query read: its rows, and the last row's key as
// the server wrote it.
type redshiftLast struct {
	rows int
	key  []string
}

// redshiftRows runs query and writes each row as one JSON object, its
// columns in the table's order and each value as redshiftValue maps it, so
// a row's bytes are the same from a full or a change read. It returns how
// many rows it read and the last one's key columns' text.
func redshiftRows(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, s RedshiftSettings, query string, args []any, key []string, write func([]byte) error) (redshiftLast, error) {
	var last redshiftLast
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return last, redshiftFailure(err, s)
	}
	defer rows.Close()
	fields := rows.FieldDescriptions()
	names := make([]string, len(fields))
	for i, f := range fields {
		names[i] = f.Name
	}
	// A query the server refused has no fields: its error comes with Next.
	keyAt := make([]int, len(key))
	var missing error
	for i, column := range key {
		if keyAt[i] = slices.Index(names, column); keyAt[i] < 0 && missing == nil {
			missing = fmt.Errorf("key column %s is not in the table any more", column)
		}
	}
	values := make([]any, len(fields))
	for rows.Next() {
		if missing != nil {
			return last, missing
		}
		raw := rows.RawValues()
		for i, f := range fields {
			values[i] = redshiftValue(f.DataTypeOID, raw[i])
		}
		row, err := jsonObject(names, values)
		if err != nil {
			return last, err
		}
		if err := write(row); err != nil {
			return last, err
		}
		last.rows++
		if len(key) > 0 {
			last.key = make([]string, len(key))
			for i, at := range keyAt {
				last.key[i] = string(raw[at])
			}
		}
	}
	if err := rows.Err(); err != nil {
		return last, redshiftFailure(err, s)
	}
	return last, nil
}

// Redshift's type OIDs as its wire protocol sends them.
const (
	redshiftBool        = 16
	redshiftInt8        = 20
	redshiftInt2        = 21
	redshiftInt4        = 23
	redshiftOID         = 26
	redshiftFloat4      = 700
	redshiftFloat8      = 701
	redshiftNumeric     = 1700
	redshiftTimestamp   = 1114
	redshiftTimestampTZ = 1184
	redshiftSuper       = 4000
	redshiftVarbyte     = 6551
)

var (
	redshiftIntegerRE = regexp.MustCompile(`^-?\d+$`)
	redshiftNumberRE  = regexp.MustCompile(`^-?(0|[1-9]\d*)(\.\d+)?([eE][+-]?\d+)?$`)
)

// redshiftValue is the JSON value of one column's text, by its type:
// integers and finite floats as numbers (NaN and infinities as text),
// decimals as their digits in a string, never a float; booleans as
// booleans; a timestamp in ISO 8601, a timestamptz as an instant in UTC
// (the session's zone); SUPER as the JSON it holds; VARBYTE (hex) as
// base64; everything else (dates, times, intervals, geometry, strings) as
// the text Redshift wrote. Null is null.
func redshiftValue(oid uint32, raw []byte) any {
	if raw == nil {
		return nil
	}
	text := string(raw)
	switch oid {
	case redshiftBool:
		switch text {
		case "t", "true":
			return true
		case "f", "false":
			return false
		}
	case redshiftInt2, redshiftInt4, redshiftInt8, redshiftOID:
		if redshiftIntegerRE.MatchString(text) {
			return json.RawMessage(text)
		}
	case redshiftFloat4, redshiftFloat8:
		if redshiftNumberRE.MatchString(text) {
			return json.RawMessage(text)
		}
	case redshiftTimestamp:
		if !strings.HasSuffix(text, " BC") {
			return strings.Replace(text, " ", "T", 1)
		}
	case redshiftTimestampTZ:
		for _, layout := range []string{"2006-01-02 15:04:05.999999999-07", "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05.999999999-07:00:00"} {
			if t, err := time.Parse(layout, text); err == nil {
				return t.UTC().Format("2006-01-02T15:04:05.999999Z07:00")
			}
		}
	case redshiftSuper:
		if json.Valid(raw) {
			return json.RawMessage(slices.Clone(raw))
		}
	case redshiftVarbyte:
		if b, err := hex.DecodeString(text); err == nil {
			return base64.StdEncoding.EncodeToString(b)
		}
	}
	return text
}

// redshiftIdentifier quotes a name in double quotes, doubling any it holds.
func redshiftIdentifier(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func redshiftTableName(schema, table string) string {
	return redshiftIdentifier(schema) + "." + redshiftIdentifier(table)
}
