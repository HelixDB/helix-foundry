package connector

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	goora "github.com/sijms/go-ora/v2"
	"github.com/sijms/go-ora/v2/network"
)

// The oracle kind reads tables of an Oracle Database, 12c and later, on
// premises or Autonomous, over Oracle Net with go-ora, a pure-Go driver (no
// Instant Client, no wallet). It dials through the guard, the listener's
// redirects too, and signs in with a password, which Oracle's O5LOGON never
// sends: TCPS (TLS, verified against the system roots and the settings' CA,
// by host name or by the certificate's DN) guards the rows. Tables are
// SCHEMA.TABLE of the schemas named, or of every schema the user can read
// but Oracle's own; a table with a cursor column is followed by change
// reads (oracle_changes.go).
var (
	_ Targeted     = (*oracleKind)(nil)
	_ ChangeReader = (*oracleKind)(nil)
)

// OracleSettings are an Oracle connector's settings; the password is its secret.
type OracleSettings struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	// ServiceName is the database service the listener knows: a pluggable
	// database's, or an Autonomous Database's <name>_low.adb.oraclecloud.com.
	ServiceName string `json:"service_name"`
	User        string `json:"user"`
	// Schemas are read; empty reads every schema the user can read tables of
	// but Oracle's own (ALL_USERS.ORACLE_MAINTAINED).
	Schemas []string `json:"schemas,omitempty"`
	// Tables limits the sync to these, as SCHEMA.TABLE; empty means every table.
	Tables     []string `json:"tables,omitempty"`
	DisableTLS bool     `json:"disable_tls,omitempty"`
	// CA is a PEM bundle trusted besides the system roots.
	CA string `json:"ca,omitempty"`
	// ServerCertDN is the server certificate's subject, checked in place of
	// the host name (Oracle's SSL_SERVER_CERT_DN).
	ServerCertDN string `json:"server_cert_dn,omitempty"`
	// CursorColumns maps a SCHEMA.TABLE to the column its application
	// updates on every write; a change read reads only rows past its last value.
	CursorColumns map[string]string `json:"cursor_columns,omitempty"`
}

type oracleKind struct {
	guard Guard
}

func (k *oracleKind) Name() string        { return "oracle" }
func (k *oracleKind) DisplayName() string { return "Oracle" }

// oracleDefaultPort is the listener's port unless the settings name another:
// TCPS often listens on its own (2484, an Autonomous Database's 1522).
const oracleDefaultPort = 1521

var (
	// oracleHostRE is a host name; an IP address is parsed instead.
	oracleHostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	// oracleServiceRE is a service name as the listener registers one, a
	// domain-qualified one too. go-ora writes it into the connect
	// descriptor unquoted, so nothing else may reach it.
	oracleServiceRE = regexp.MustCompile(`^[A-Za-z0-9_$#][A-Za-z0-9_$#.-]*$`)
	// oracleUnquotedRE is an identifier Oracle reads unquoted, and so
	// stores in upper case.
	oracleUnquotedRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_$#]*$`)
)

// Prepare checks the settings without dialing. Schema, table and cursor
// column names are folded as Oracle folds them (oracleName), since every
// statement quotes them.
func (k *oracleKind) Prepare(src Source) (json.RawMessage, error) {
	var s OracleSettings
	if err := json.Unmarshal(orEmpty(src.Settings), &s); err != nil {
		return nil, invalid("Oracle settings are malformed")
	}
	s.Host, s.ServiceName, s.User = strings.TrimSpace(s.Host), strings.TrimSpace(s.ServiceName), strings.TrimSpace(s.User)
	s.ServerCertDN = strings.TrimSpace(s.ServerCertDN)
	if err := checkOracleHost(s.Host); err != nil {
		return nil, err
	}
	switch {
	case s.ServiceName == "":
		return nil, invalid("enter the database's service name, such as FREEPDB1")
	case !oracleServiceRE.MatchString(s.ServiceName):
		return nil, invalid("enter the service name alone (letters, digits and . _ - $ #), not a connect descriptor or EZConnect string")
	case s.User == "":
		return nil, invalid("enter the database user")
	case strings.EqualFold(strings.Trim(s.User, `"`), "SYS"):
		// go-ora signs SYS in AS SYSDBA.
		return nil, invalid("sign in as a user made for Helix, not SYS: the connection guide's user can only read")
	case src.Secret == "":
		return nil, invalid("enter the database password")
	}
	if s.Port == 0 {
		s.Port = oracleDefaultPort
	}
	if s.Port < 1 || s.Port > 65535 {
		return nil, invalid("the database port must be between 1 and 65535")
	}
	if s.DisableTLS {
		// They describe a certificate, which a connection without TLS never sees.
		s.CA, s.ServerCertDN = "", ""
	}
	if s.CA != "" && !x509.NewCertPool().AppendCertsFromPEM([]byte(s.CA)) {
		return nil, invalid("the CA certificate is not a PEM certificate")
	}
	if s.ServerCertDN != "" {
		if _, err := parseDN(s.ServerCertDN); err != nil {
			return nil, invalid("the server certificate DN must read as CN=…,O=…: %v", err)
		}
	}
	s.Schemas = trimmedSet(s.Schemas, oracleName)
	s.Tables = trimmedSet(s.Tables, oracleTable)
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
		table, column = oracleTable(strings.TrimSpace(table)), oracleName(strings.TrimSpace(column))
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

// checkOracleHost refuses a host that isn't a host name or an IP address: it
// goes into the connect descriptor as it is.
func checkOracleHost(host string) error {
	if _, err := netip.ParseAddr(host); err == nil || oracleHostRE.MatchString(host) {
		return nil
	}
	if h, _, err := net.SplitHostPort(host); err == nil && h != "" {
		return invalid("enter the host alone; its port has a field of its own")
	}
	return invalid("enter the database server's host name or IP address")
}

// oracleName is a name as Oracle stores it, as SQL would read it typed: one
// in double quotes is exactly what they hold, one that reads unquoted is in
// upper case (sales is SALES), and any other, which SQL would have to quote,
// is kept as typed. Every statement quotes the result.
//
//	oracleName("sales")     // "SALES"
//	oracleName(`"Sales"`)   // "Sales"
//	oracleName("my table")  // "my table"
func oracleName(name string) string {
	switch {
	case len(name) >= 2 && strings.HasPrefix(name, `"`) && strings.HasSuffix(name, `"`):
		return name[1 : len(name)-1]
	case oracleUnquotedRE.MatchString(name):
		return strings.ToUpper(name)
	}
	return name
}

// oracleTable folds SCHEMA.TABLE's two parts as oracleName does; a name
// without its dot is kept for Prepare to refuse.
func oracleTable(table string) string {
	schema, name, ok := strings.Cut(table, ".")
	if !ok {
		return table
	}
	return oracleName(schema) + "." + oracleName(name)
}

func (k *oracleKind) Hint(string) string { return "password set" }

// Target is the server and what the connection trusts as it: a password
// kept for one is never sent to another.
func (k *oracleKind) Target(settings json.RawMessage) (string, error) {
	var s OracleSettings
	if err := json.Unmarshal(settings, &s); err != nil {
		return "", err
	}
	target, err := json.Marshal([]any{s.Host, s.Port, s.DisableTLS, s.CA, s.ServerCertDN})
	return string(target), err
}

func oracleSettings(src Source) (OracleSettings, error) {
	var s OracleSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return s, invalid("Oracle settings are malformed")
	}
	return s, nil
}

// tlsConfig is TCPS's: the server's chain verified against the system roots
// plus the settings' CA, and then its host name (go-ora sets ServerName to
// the host it dialed, a listener's redirect's too) or, with ServerCertDN,
// the certificate's subject in its place. Nil without TLS.
func (s OracleSettings) tlsConfig() *tls.Config {
	if s.DisableTLS {
		return nil
	}
	cfg := DatabaseSettings{CA: s.CA}.tlsConfig()
	if s.ServerCertDN != "" {
		want, _ := parseDN(s.ServerCertDN) // Prepare checked it
		roots := cfg.RootCAs
		cfg.InsecureSkipVerify = true //nolint:gosec // VerifyConnection verifies the chain and the DN in the host name's place
		cfg.VerifyConnection = func(cs tls.ConnectionState) error { return verifyByDN(cs.PeerCertificates, roots, want) }
	}
	return cfg
}

// verifyByDN verifies a server's chain against roots (nil: the system's)
// and that its leaf's subject is want, attribute by attribute.
func verifyByDN(certs []*x509.Certificate, roots *x509.CertPool, want []dnAttribute) error {
	if len(certs) == 0 {
		return errors.New("tls: the server sent no certificate")
	}
	intermediates := x509.NewCertPool()
	for _, c := range certs[1:] {
		intermediates.AddCert(c)
	}
	if _, err := certs[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates}); err != nil {
		return err
	}
	got, err := parseDN(certs[0].Subject.String())
	if err != nil || !sameDN(got, want) {
		return &dnMismatchError{subject: certs[0].Subject.String()}
	}
	return nil
}

// dnMismatchError is a server certificate whose subject isn't the DN given.
type dnMismatchError struct{ subject string }

func (e *dnMismatchError) Error() string {
	return "x509: certificate is for " + e.subject + ", not the server certificate DN given"
}

// dnAttribute is one TYPE=value of a distinguished name, its type in upper case.
type dnAttribute struct{ typ, value string }

// parseDN reads a distinguished name as Oracle and RFC 4514 write it:
// TYPE=value pairs apart by commas (or semicolons), a backslash escaping
// the character after it.
//
//	parseDN(`CN=db.example.com, O=Acme\, Inc., C=US`)
//	// [{CN db.example.com} {O Acme, Inc.} {C US}]
func parseDN(dn string) ([]dnAttribute, error) {
	var out []dnAttribute
	var part strings.Builder
	flush := func() error {
		typ, value, ok := strings.Cut(part.String(), "=")
		typ, value = strings.ToUpper(strings.TrimSpace(typ)), strings.TrimSpace(value)
		part.Reset()
		if !ok || typ == "" || value == "" {
			return errors.New("each part is TYPE=value")
		}
		out = append(out, dnAttribute{typ: typ, value: value})
		return nil
	}
	escaped := false
	for _, r := range dn {
		switch {
		case escaped:
			part.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case r == ',' || r == ';':
			if err := flush(); err != nil {
				return nil, err
			}
		default:
			part.WriteRune(r)
		}
	}
	if escaped {
		return nil, errors.New("it ends in a backslash")
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}

// sameDN reports whether two names hold the same attributes, in any order,
// values compared without regard to case as most DN attributes match.
func sameDN(a, b []dnAttribute) bool {
	key := func(d []dnAttribute) []string {
		out := make([]string, len(d))
		for i, x := range d {
			out[i] = x.typ + "=" + strings.ToLower(x.value)
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(key(a), key(b))
}

// oracleURL is go-ora's connection string: the user and password escaped as
// URL user info, the service as the path, TLS asked for with SSL (go-ora
// then uses the connector's own TLS configuration). Without TLS it requests
// Oracle's Native Network Encryption and its integrity checks, which every
// server that doesn't reject them then turns on.
func oracleURL(s OracleSettings, password string, prefetch int) string {
	query := url.Values{"PROGRAM": {"helix-foundry"}, "PREFETCH_ROWS": {strconv.Itoa(prefetch)}}
	if s.DisableTLS {
		query.Set("ENCRYPTION", "REQUESTED")
		query.Set("DATA INTEGRITY", "REQUESTED")
	} else {
		query.Set("SSL", "true")
	}
	u := url.URL{Scheme: "oracle", User: url.UserPassword(s.User, password),
		Host: net.JoinHostPort(s.Host, strconv.Itoa(s.Port)), Path: "/" + s.ServiceName, RawQuery: query.Encode()}
	return u.String()
}

// Rows fetched a round trip: many for narrow tables, few for those with
// LOBs, which go-ora fetches whole with their rows.
const (
	oraclePrefetch    = 1000
	oracleLOBPrefetch = 20
)

// prefetchFor is how many rows of table a round trip fetches.
func prefetchFor(table Table) int {
	for _, c := range table.Columns {
		if _, lob := oracleTypeOf(c.Type); lob {
			return oracleLOBPrefetch
		}
	}
	return oraclePrefetch
}

// conn is one connection to the database, dialed through the guard and
// checked, its session in UTC with '.' as the decimal point, so times and
// numbers read and written as text don't depend on the database's
// defaults. A refusal is worded for the customer.
func (k *oracleKind) conn(ctx context.Context, s OracleSettings, password string, prefetch int) (*sql.DB, *sql.Conn, error) {
	connector, ok := goora.NewConnector(oracleURL(s, password, prefetch)).(*goora.OracleConnector)
	if !ok {
		return nil, nil, errors.New("go-ora: unexpected connector")
	}
	connector.Dialer(k.guard)
	if cfg := s.tlsConfig(); cfg != nil {
		connector.WithTLSConfig(cfg)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err == nil {
		_, err = conn.ExecContext(ctx, `ALTER SESSION SET TIME_ZONE = '+00:00' NLS_NUMERIC_CHARACTERS = '.,'`)
	}
	if err == nil {
		return db, conn, nil
	}
	if conn != nil {
		_ = conn.Close()
	}
	_ = db.Close()
	return nil, nil, oracleConnectFailure(err, s)
}

// oracleConnectFailure words a failed connection for the customer by its
// ORA- code: the listener's refusals (a service it doesn't know, an
// Autonomous Database's access control list) and the database's (a wrong
// password, a locked account or an expired password, which are the
// credential's: an *AuthError).
func oracleConnectFailure(err error, s OracleSettings) error {
	var oe *network.OracleError
	if errors.As(err, &oe) {
		switch oe.ErrCode {
		case 1017:
			return rejectedCredential("Oracle", err, "Oracle refused the user name or password (ORA-01017); check them, then test again")
		case 28000:
			return rejectedCredential("Oracle", err, "the account %s is locked (ORA-28000); unlock it with ALTER USER %s ACCOUNT UNLOCK, then test again", s.User, s.User)
		case 28001:
			return rejectedCredential("Oracle", err, "the password of %s has expired (ORA-28001); set a new one with ALTER USER %s IDENTIFIED BY …, then enter it here", s.User, s.User)
		case 1045:
			return refused(err, "the user can't sign in (ORA-01045); GRANT CREATE SESSION TO %s, then test again", s.User)
		case 12514, 12505:
			return refused(err, "the listener doesn't know service %s (ORA-%05d); check the service name (lsnrctl services lists them, an Autonomous Database's are under Database connection), then test again", s.ServiceName, oe.ErrCode)
		case 12506:
			return refused(err, "the listener refused the connection (ORA-12506); an Autonomous Database's access control list must allow Helix's address, then test again")
		case 12516, 12518, 12519, 12520:
			return refused(err, "the listener has no free connection for the service (ORA-%05d); try again later, or raise the database's PROCESSES", oe.ErrCode)
		case 28040:
			return refused(err, "the database accepts no sign-in Helix speaks (ORA-28040); allow 12c password verifiers (SQLNET.ALLOWED_LOGON_VERSION_SERVER = 12), then test again")
		}
	}
	var record tls.RecordHeaderError
	var mismatch *dnMismatchError
	var host x509.HostnameError
	var authority x509.UnknownAuthorityError
	switch {
	case errors.As(err, &record):
		return refused(err, "the server didn't answer TLS on port %d; TCPS listens on a port of its own (often 2484, an Autonomous Database's 1522): give that port, or choose No TLS", s.Port)
	case !s.DisableTLS && errors.Is(err, io.EOF):
		// A plain listener hangs up on a TLS hello.
		return refused(err, "the server closed the connection as TLS began; port %d may be the listener's plain TCP port: give its TCPS port (often 2484, an Autonomous Database's 1522), or choose No TLS", s.Port)
	case errors.Is(err, io.EOF):
		// And a TCPS one on a session that doesn't begin with TLS.
		return refused(err, "the server closed the connection as the session began; if port %d is the listener's TCPS port, choose TLS, or give its plain TCP port", s.Port)
	case errors.As(err, &mismatch):
		return refused(err, "TLS verification failed: the server's certificate is for %s, not the DN given; check Server certificate DN, then test again", mismatch.subject)
	case errors.As(err, &host):
		return refused(err, "TLS verification failed: the server's certificate isn't for host %s; enter the host name it names, or, for one that names no host (as orapki makes them), its DN as Server certificate DN", host.Host)
	case errors.As(err, &authority):
		return refused(err, "TLS verification failed: the server's certificate isn't signed by a CA Helix trusts; paste its CA certificate (a self-signed certificate itself), then test again")
	}
	return connectFailure(err)
}

// oracleReadFailure words a read that failed after the connection was made.
func oracleReadFailure(err error, table string) error {
	var oe *network.OracleError
	if errors.As(err, &oe) {
		switch oe.ErrCode {
		case 942:
			return refused(err, "table %s no longer exists or the user can no longer read it (ORA-00942); test the connection again", table)
		case 1031:
			return refused(err, "the user may not read table %s (ORA-01031); GRANT SELECT ON %s to it, then sync again", table, table)
		case 1555:
			return refused(err, "reading table %s took longer than the database keeps undo (ORA-01555 snapshot too old); raise UNDO_RETENTION, then sync again", table)
		}
	}
	return fmt.Errorf("read rows of %s: %w", table, err)
}

// oracleType is how a column is selected and its value written in JSON.
type oracleType int

const (
	oracleUnsupported oracleType = iota
	// oracleText is VARCHAR2, NVARCHAR2, CHAR, NCHAR, CLOB, NCLOB or LONG: a string.
	oracleText
	// oracleNumber is a NUMBER without a positive scale, or FLOAT: its exact
	// digits as a JSON number.
	oracleNumber
	// oracleDecimal is a NUMBER with a positive scale: its exact digits in a
	// string, never a float.
	oracleDecimal
	// oracleBinaryFloat is BINARY_FLOAT or BINARY_DOUBLE: a number, NaN and
	// the infinities as strings.
	oracleBinaryFloat
	// oracleDate is a DATE, which holds a time to the second: ISO 8601
	// without an offset.
	oracleDate
	// oracleTimestamp is a TIMESTAMP: ISO 8601 to the nanosecond, without an offset.
	oracleTimestamp
	// oracleTimestampTZ is a TIMESTAMP WITH TIME ZONE: ISO 8601 with its offset.
	oracleTimestampTZ
	// oracleTimestampLTZ is a TIMESTAMP WITH LOCAL TIME ZONE: an instant, in UTC.
	oracleTimestampLTZ
	// oracleIntervalYM and oracleIntervalDS are intervals: ISO 8601 durations.
	oracleIntervalYM
	oracleIntervalDS
	// oracleBinary is RAW, LONG RAW or BLOB: base64.
	oracleBinary
	// oracleRowID is a ROWID or UROWID: its text.
	oracleRowID
	// oracleJSON is 21c's JSON and 23ai's VECTOR: the JSON they hold.
	oracleJSON
	// oracleXML is an XMLTYPE: its document as a string.
	oracleXML
	// oracleBoolean is 23ai's BOOLEAN.
	oracleBoolean
)

var (
	oracleNumberTypeRE = regexp.MustCompile(`^NUMBER(\((\d+|\*),(-?\d+)\))?$`)
	oracleTimestampRE  = regexp.MustCompile(`^TIMESTAMP(\(\d\))?( WITH (LOCAL )?TIME ZONE)?$`)
)

// oracleTypeOf is how a column of type typ, as Discover writes it, is read;
// false for a type the kind leaves out (BFILE, object and collection types,
// SDO_GEOMETRY, ANYDATA). Text and binary types are LOBs only when they are:
// VARCHAR2 and RAW are fetched as rows are.
func oracleTypeOf(typ string) (t oracleType, lob bool) {
	switch {
	case typ == "VARCHAR2" || typ == "NVARCHAR2" || typ == "CHAR" || typ == "NCHAR":
		return oracleText, false
	case typ == "CLOB" || typ == "NCLOB" || typ == "LONG":
		return oracleText, true
	case typ == "RAW":
		return oracleBinary, false
	case typ == "BLOB" || typ == "LONG RAW":
		return oracleBinary, true
	case strings.HasPrefix(typ, "FLOAT"):
		return oracleNumber, false
	case oracleNumberTypeRE.MatchString(typ):
		if m := oracleNumberTypeRE.FindStringSubmatch(typ); m[3] != "" && m[3] != "0" && !strings.HasPrefix(m[3], "-") {
			return oracleDecimal, false
		}
		return oracleNumber, false
	case typ == "BINARY_FLOAT" || typ == "BINARY_DOUBLE":
		return oracleBinaryFloat, false
	case typ == "DATE":
		return oracleDate, false
	case oracleTimestampRE.MatchString(typ):
		switch {
		case strings.HasSuffix(typ, "WITH LOCAL TIME ZONE"):
			return oracleTimestampLTZ, false
		case strings.HasSuffix(typ, "WITH TIME ZONE"):
			return oracleTimestampTZ, false
		}
		return oracleTimestamp, false
	case strings.HasPrefix(typ, "INTERVAL YEAR"):
		return oracleIntervalYM, false
	case strings.HasPrefix(typ, "INTERVAL DAY"):
		return oracleIntervalDS, false
	case typ == "ROWID" || typ == "UROWID":
		return oracleRowID, false
	case typ == "JSON" || typ == "VECTOR":
		return oracleJSON, true
	case typ == "XMLTYPE":
		return oracleXML, true
	case typ == "BOOLEAN":
		return oracleBoolean, false
	}
	return oracleUnsupported, false
}

// oracleColumnType is a column's type as Discover writes it: a NUMBER with
// its precision and scale (NUMBER(10,2); INTEGER is NUMBER(*,0)), a FLOAT
// with its precision, and the rest as ALL_TAB_COLUMNS names them. A type
// owned by a schema (an object type) keeps its owner, so it never passes
// for a built-in one.
func oracleColumnType(dataType string, precision, scale sql.NullInt64, typeOwner string) string {
	switch {
	case typeOwner != "" && typeOwner != "SYS" && typeOwner != "PUBLIC":
		return typeOwner + "." + dataType
	case dataType == "NUMBER" && (precision.Valid || scale.Valid):
		p := "*"
		if precision.Valid {
			p = strconv.FormatInt(precision.Int64, 10)
		}
		return fmt.Sprintf("NUMBER(%s,%d)", p, scale.Int64)
	case dataType == "FLOAT" && precision.Valid:
		return fmt.Sprintf("FLOAT(%d)", precision.Int64)
	}
	return dataType
}

// oracleIdentifier quotes a name exactly as Oracle stores it.
func oracleIdentifier(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// oracleTableName is SCHEMA.TABLE quoted.
func oracleTableName(table string) string {
	schema, name, _ := strings.Cut(table, ".")
	return oracleIdentifier(schema) + "." + oracleIdentifier(name)
}

// Formats a time is written in as text and read back from.
const (
	oracleWallclockFormat = `YYYY-MM-DD"T"HH24:MI:SS.FF9`
	oracleInstantFormat   = oracleWallclockFormat + `TZH:TZM`
)

// oracleSelect is the statement that reads table's columns, in order, each
// as oracleValue reads it: what the driver can't decode exactly (times with
// zones, intervals, ROWIDs, JSON, VECTOR, XML) as text the database writes.
func oracleSelect(table Table) (string, error) {
	if len(table.Columns) == 0 {
		return "", invalid("table %s has no column Helix can read", table.Name)
	}
	list := make([]string, len(table.Columns))
	for i, c := range table.Columns {
		col := "t." + oracleIdentifier(c.Name)
		typ, _ := oracleTypeOf(c.Type)
		switch typ {
		case oracleUnsupported:
			return "", invalid("column %s of table %s is %s, which Helix doesn't read", c.Name, table.Name, c.Type)
		case oracleTimestampTZ:
			col = "TO_CHAR(" + col + ", '" + oracleInstantFormat + "')"
		case oracleTimestampLTZ:
			col = "TO_CHAR(CAST(" + col + " AS TIMESTAMP WITH TIME ZONE), '" + oracleInstantFormat + "')"
		case oracleIntervalYM, oracleIntervalDS:
			col = "TO_CHAR(" + col + ")"
		case oracleRowID:
			col = "CAST(" + col + " AS VARCHAR2(4000))"
		case oracleJSON:
			if c.Type == "VECTOR" {
				col = "FROM_VECTOR(" + col + " RETURNING CLOB)"
			} else {
				col = "JSON_SERIALIZE(" + col + " RETURNING CLOB)"
			}
		case oracleXML:
			col = "XMLSERIALIZE(CONTENT " + col + " AS CLOB)"
		}
		list[i] = col + " AS " + oracleIdentifier(c.Name)
	}
	return "SELECT " + strings.Join(list, ", ") + " FROM " + oracleTableName(table.Name) + " t", nil
}

// oracleRows runs query and writes each row as one JSON object, its columns
// as table's, each value as oracleValue maps it. Full and change reads both
// encode here, so a row's bytes match. Rows stream: the driver holds a
// round trip's (prefetchFor) at a time.
func oracleRows(ctx context.Context, q queryer, table Table, query string, args []any, write func([]byte) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return oracleReadFailure(err, table.Name)
	}
	defer rows.Close()
	names := make([]string, len(table.Columns))
	types := make([]oracleType, len(table.Columns))
	for i, c := range table.Columns {
		names[i] = c.Name
		types[i], _ = oracleTypeOf(c.Type)
	}
	values := make([]any, len(names))
	scan := make([]any, len(names))
	for i := range values {
		scan[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(scan...); err != nil {
			return oracleReadFailure(err, table.Name)
		}
		mapped := make([]any, len(values))
		for i, v := range values {
			if mapped[i], err = oracleValue(types[i], v); err != nil {
				return fmt.Errorf("table %s, column %s: %w", table.Name, names[i], err)
			}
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
		return oracleReadFailure(err, table.Name)
	}
	return nil
}

// oracleValue is the JSON value of one column as oracleSelect reads it and
// go-ora decodes it.
func oracleValue(t oracleType, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	switch t {
	case oracleText, oracleRowID, oracleXML:
		switch v := v.(type) {
		case string:
			return v, nil
		case []byte:
			return string(v), nil
		}
	case oracleNumber, oracleDecimal:
		s, ok := v.(string)
		if !ok {
			break
		}
		s = oracleDecimalText(s)
		if t == oracleNumber && json.Valid([]byte(s)) {
			return json.Number(s), nil
		}
		return s, nil
	case oracleBinaryFloat:
		var f float64
		bits := 64
		switch v := v.(type) {
		case float32:
			f, bits = float64(v), 32
		case float64:
			f = v
		default:
			return nil, fmt.Errorf("unexpected %T for a binary float", v)
		}
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return strconv.FormatFloat(f, 'g', -1, bits), nil
		}
		return json.Number(strconv.FormatFloat(f, 'g', -1, bits)), nil
	case oracleDate, oracleTimestamp:
		at, ok := v.(time.Time)
		if !ok {
			break
		}
		if t == oracleDate {
			return at.Format("2006-01-02T15:04:05"), nil
		}
		return at.Format("2006-01-02T15:04:05.999999999"), nil
	case oracleTimestampTZ, oracleTimestampLTZ:
		s, ok := v.(string)
		if !ok {
			break
		}
		at, err := time.Parse("2006-01-02T15:04:05.999999999-07:00", s)
		if err != nil {
			return nil, fmt.Errorf("timestamp %q", s)
		}
		if t == oracleTimestampLTZ {
			at = at.UTC()
		}
		return at.Format(time.RFC3339Nano), nil
	case oracleIntervalYM, oracleIntervalDS:
		s, ok := v.(string)
		if !ok {
			break
		}
		return oracleDuration(s)
	case oracleBinary:
		if b, ok := v.([]byte); ok {
			return base64.StdEncoding.EncodeToString(b), nil
		}
	case oracleJSON:
		var s string
		switch v := v.(type) {
		case string:
			s = v
		case []byte:
			s = string(v)
		default:
			return nil, fmt.Errorf("unexpected %T for JSON", v)
		}
		if json.Valid([]byte(s)) {
			return json.RawMessage(s), nil
		}
		return s, nil
	case oracleBoolean:
		// go-ora reads a BOOLEAN as the NUMBER Oracle Net carries: 1 or 0.
		switch v := v.(type) {
		case bool:
			return v, nil
		case string:
			if v == "0" || v == "1" {
				return v == "1", nil
			}
		}
	}
	return nil, fmt.Errorf("unexpected %T", v)
}

// oracleDecimalText is a number's digits as JSON writes a number: a zero
// before a bare decimal point (Oracle's TO_CHAR writes .5).
func oracleDecimalText(s string) string {
	switch {
	case strings.HasPrefix(s, "."):
		return "0" + s
	case strings.HasPrefix(s, "-."):
		return "-0" + s[1:]
	}
	return s
}

var (
	oracleIntervalYMRE = regexp.MustCompile(`^([+-])(\d+)-(\d+)$`)
	oracleIntervalDSRE = regexp.MustCompile(`^([+-])(\d+) (\d+):(\d+):(\d+)(?:\.(\d+))?$`)
)

// oracleDuration is an interval as TO_CHAR writes it (+02-03,
// -01 02:03:04.500000) in ISO 8601 (P2Y3M, -P1DT2H3M4.5S), a zero part left out.
func oracleDuration(s string) (string, error) {
	n := func(v string) int64 { x, _ := strconv.ParseInt(v, 10, 64); return x }
	var sign, out string
	if m := oracleIntervalYMRE.FindStringSubmatch(s); m != nil {
		sign = m[1]
		if y := n(m[2]); y != 0 {
			out += strconv.FormatInt(y, 10) + "Y"
		}
		if mo := n(m[3]); mo != 0 || out == "" {
			out += strconv.FormatInt(mo, 10) + "M"
		}
		out = "P" + out
	} else if m := oracleIntervalDSRE.FindStringSubmatch(s); m != nil {
		sign = m[1]
		if d := n(m[2]); d != 0 {
			out += strconv.FormatInt(d, 10) + "D"
		}
		var clock string
		if h := n(m[3]); h != 0 {
			clock += strconv.FormatInt(h, 10) + "H"
		}
		if mi := n(m[4]); mi != 0 {
			clock += strconv.FormatInt(mi, 10) + "M"
		}
		seconds := strconv.FormatInt(n(m[5]), 10)
		if fraction := strings.TrimRight(m[6], "0"); fraction != "" {
			seconds += "." + fraction
		}
		if seconds != "0" || (out == "" && clock == "") {
			clock += seconds + "S"
		}
		if clock != "" {
			clock = "T" + clock
		}
		out = "P" + out + clock
	} else {
		return "", fmt.Errorf("interval %q", s)
	}
	if sign == "-" && out != "P0M" && out != "PT0S" {
		out = "-" + out
	}
	return out, nil
}

// oracleScope is the condition on column owner that keeps the settings'
// schemas, or every schema but Oracle's own, with its binds from :first.
func oracleScope(owner string, schemas []string, first int) (string, []any) {
	if len(schemas) == 0 {
		return owner + " NOT IN (SELECT username FROM all_users WHERE oracle_maintained = 'Y')", nil
	}
	binds := make([]string, len(schemas))
	args := make([]any, len(schemas))
	for i, schema := range schemas {
		binds[i], args[i] = ":"+strconv.Itoa(first+i), schema
	}
	return owner + " IN (" + strings.Join(binds, ", ") + ")", args
}

// oracleUnsure is those of tables, as SCHEMA.TABLE, that Discover doesn't
// list and Oracle won't say were dropped: ALL_TABLES lists a user only what
// the user holds a privilege on, and reading one that is gone or one the
// user may not read is the same ORA-00942. A table is surely no longer one
// Helix reads when ALL_TABLES still shows it (as a temporary table, say),
// when the user sees every table of its schema, as the schema's owner or by
// anyTable, the SQL of a privilege on any table of t.owner, or when its
// schema is gone: ALL_USERS lists every one.
func oracleUnsure(ctx context.Context, q queryer, anyTable string, tables []string) ([]Unavailable, error) {
	var out []Unavailable
	for _, name := range tables {
		schema, table, _ := strings.Cut(name, ".")
		if err := sqlRows(ctx, q, `SELECT 1 FROM (SELECT :1 AS owner, :2 AS table_name FROM dual) t
WHERE t.owner <> USER AND EXISTS (SELECT 1 FROM all_users u WHERE u.username = t.owner)
  AND NOT EXISTS (SELECT 1 FROM all_tables a WHERE a.owner = t.owner AND a.table_name = t.table_name)
  AND NOT (`+anyTable+`)`, []any{schema, table}, func(*sql.Rows) error {
			out = append(out, Unavailable{Name: name, Reason: "Oracle no longer lists it for the user, and doesn't say whether it was dropped or " +
				"the user's SELECT on it revoked; grant SELECT on it again, or choose the tables to sync without it"})
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (k *oracleKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	s, err := oracleSettings(src)
	if err != nil {
		return Discovery{}, err
	}
	// The dictionary views are slow on a large database: ALL_CONSTRAINTS above all.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	db, conn, err := k.conn(ctx, s, src.Secret, oraclePrefetch)
	if err != nil {
		return Discovery{}, err
	}
	defer db.Close()
	defer conn.Close()

	// 23ai grants a privilege on a whole schema (GRANT SELECT ANY TABLE ON
	// SCHEMA), which only its own view, SESSION_SCHEMA_PRIVS, lists.
	var major int
	if err := conn.QueryRowContext(ctx, `SELECT TO_NUMBER(REGEXP_SUBSTR(version, '^[0-9]+')) FROM product_component_version WHERE ROWNUM = 1`).Scan(&major); err != nil {
		return Discovery{}, oracleConnectFailure(err, s)
	}
	anyTable := `EXISTS (SELECT 1 FROM session_privs WHERE privilege IN ('SELECT ANY TABLE', 'READ ANY TABLE'))`
	if major >= 23 {
		anyTable += `
    OR EXISTS (SELECT 1 FROM session_schema_privs g WHERE g.schema = t.owner AND g.privilege IN ('SELECT ANY TABLE', 'READ ANY TABLE'))`
	}
	// ALL_TABLES lists the tables the user holds any privilege on: one it
	// may see but not SELECT (or READ) is unavailable. Dropped (recycle
	// bin), temporary, nested, IOT overflow and secondary (a domain index's)
	// tables, and external tables, are no data of their own to read.
	tables := newTableSet()
	seen := map[string]bool{}
	var unavailable []Unavailable
	scope, args := oracleScope("t.owner", s.Schemas, 1)
	if err := sqlRows(ctx, conn, `SELECT t.owner, t.table_name, t.num_rows,
  CASE WHEN t.owner = USER
    OR EXISTS (SELECT 1 FROM all_tab_privs p WHERE p.table_schema = t.owner AND p.table_name = t.table_name AND p.privilege IN ('SELECT', 'READ'))
    OR `+anyTable+`
  THEN 1 ELSE 0 END
FROM all_tables t
WHERE `+scope+` AND t.dropped = 'NO' AND t.temporary = 'N' AND t.secondary = 'N' AND t.nested = 'NO'
  AND (t.iot_type IS NULL OR t.iot_type = 'IOT')
  AND NOT EXISTS (SELECT 1 FROM all_external_tables e WHERE e.owner = t.owner AND e.table_name = t.table_name)`, args, func(r *sql.Rows) error {
		var owner, name string
		var estimate sql.NullInt64
		var readable int
		if err := r.Scan(&owner, &name, &estimate, &readable); err != nil {
			return err
		}
		full := owner + "." + name
		switch {
		case strings.Contains(owner, "."):
			unavailable = append(unavailable, Unavailable{Name: full, Reason: "its schema's name holds a dot, which SCHEMA.TABLE can't name"})
		case readable == 0:
			unavailable = append(unavailable, Unavailable{Name: full, Reason: "the user may not SELECT from it"})
		default:
			seen[owner] = true
			t := tables.table(full)
			if estimate.Valid {
				t.EstimatedRows = &estimate.Int64
			}
		}
		return nil
	}); err != nil {
		return Discovery{}, oracleConnectFailure(err, s)
	}
	scope, args = oracleScope("c.owner", s.Schemas, 1)
	if err := sqlRows(ctx, conn, `SELECT c.owner, c.table_name, c.column_name, c.data_type, c.data_precision, c.data_scale, c.nullable, c.data_type_owner
FROM all_tab_columns c WHERE `+scope+` ORDER BY c.owner, c.table_name, c.column_id`, args, func(r *sql.Rows) error {
		var owner, table, column, dataType, nullable string
		var typeOwner sql.NullString
		var precision, scale sql.NullInt64
		if err := r.Scan(&owner, &table, &column, &dataType, &precision, &scale, &nullable, &typeOwner); err != nil {
			return err
		}
		t, ok := tables.byName[owner+"."+table]
		if !ok {
			return nil
		}
		typ := oracleColumnType(dataType, precision, scale, typeOwner.String)
		if kind, _ := oracleTypeOf(typ); kind == oracleUnsupported {
			unavailable = append(unavailable, Unavailable{Name: t.Name + "." + column, Reason: "a " + typ + " column, which Helix doesn't read"})
			return nil
		}
		t.Columns = append(t.Columns, Column{Name: column, Type: typ, Nullable: nullable == "Y"})
		return nil
	}); err != nil {
		return Discovery{}, oracleConnectFailure(err, s)
	}
	scope, args = oracleScope("c.owner", s.Schemas, 1)
	if err := sqlRows(ctx, conn, `SELECT c.owner, c.table_name, cc.column_name FROM all_constraints c
JOIN all_cons_columns cc ON cc.owner = c.owner AND cc.constraint_name = c.constraint_name AND cc.table_name = c.table_name
WHERE c.constraint_type = 'P' AND `+scope+`
ORDER BY c.owner, c.table_name, cc.position`, args, func(r *sql.Rows) error {
		var owner, table, column string
		if err := r.Scan(&owner, &table, &column); err != nil {
			return err
		}
		if t, ok := tables.byName[owner+"."+table]; ok {
			t.PrimaryKey = append(t.PrimaryKey, column)
		}
		return nil
	}); err != nil {
		return Discovery{}, oracleConnectFailure(err, s)
	}
	// Foreign keys between tables read; one into a table not read is dropped.
	if err := sqlRows(ctx, conn, `SELECT c.owner, c.table_name, cc.column_name, r.owner, r.table_name, rc.column_name
FROM all_constraints c
JOIN all_cons_columns cc ON cc.owner = c.owner AND cc.constraint_name = c.constraint_name AND cc.table_name = c.table_name
JOIN all_constraints r ON r.owner = c.r_owner AND r.constraint_name = c.r_constraint_name
JOIN all_cons_columns rc ON rc.owner = r.owner AND rc.constraint_name = r.constraint_name AND rc.table_name = r.table_name AND rc.position = cc.position
WHERE c.constraint_type = 'R' AND `+scope+`
ORDER BY c.owner, c.table_name, c.constraint_name, cc.position`, args, func(r *sql.Rows) error {
		var owner, table, column, refOwner, refTable, refColumn string
		if err := r.Scan(&owner, &table, &column, &refOwner, &refTable, &refColumn); err != nil {
			return err
		}
		referenced := refOwner + "." + refTable
		if t, ok := tables.byName[owner+"."+table]; ok && tables.byName[referenced] != nil {
			t.ForeignKeys = append(t.ForeignKeys, ForeignKey{Column: column, ReferencedTable: referenced, ReferencedColumn: refColumn})
		}
		return nil
	}); err != nil {
		return Discovery{}, oracleConnectFailure(err, s)
	}
	for name, t := range tables.byName {
		if len(t.Columns) == 0 {
			delete(tables.byName, name)
			unavailable = append(unavailable, Unavailable{Name: name, Reason: "no column of a type Helix reads"})
		}
	}
	// Never an empty source: a revoked grant or a renamed schema would read
	// as every table gone.
	if len(tables.byName) == 0 {
		return Discovery{}, refused(nil, "%s can read no table Helix syncs; check the schemas' names, and grant the user SELECT on their tables, then test again", s.User)
	}
	for _, table := range slices.Sorted(maps.Keys(s.CursorColumns)) {
		if err := checkOracleCursorColumn(tables.byName[table], table, s.CursorColumns[table], !src.ForSync); err != nil {
			return Discovery{}, err
		}
	}
	d, err := tables.discovery(s.Tables)
	if err != nil {
		return Discovery{}, err
	}
	if len(s.Tables) == 0 { // a chosen table that isn't listed was refused above
		unlisted := slices.DeleteFunc(slices.Clone(src.Stored), func(name string) bool {
			schema, _, _ := strings.Cut(name, ".")
			return tables.byName[name] != nil || slices.ContainsFunc(unavailable, func(u Unavailable) bool { return u.Name == name }) ||
				len(s.Schemas) > 0 && !slices.Contains(s.Schemas, schema)
		})
		unsure, err := oracleUnsure(ctx, conn, anyTable, unlisted)
		if err != nil {
			return Discovery{}, oracleConnectFailure(err, s)
		}
		unavailable = append(unavailable, unsure...)
	}
	for _, schema := range s.Schemas {
		if !seen[schema] {
			unavailable = append(unavailable, Unavailable{Name: schema,
				Reason: "no table the user can read; check the schema's name, and grant the user SELECT on its tables"})
		}
	}
	slices.SortFunc(unavailable, func(a, b Unavailable) int { return strings.Compare(a.Name, b.Name) })
	d.Unavailable = unavailable
	if len(s.CursorColumns) == 0 || src.ForSync {
		return d, nil
	}
	indexed := map[string]bool{}
	scope, args = oracleScope("table_owner", s.Schemas, 1)
	if err := sqlRows(ctx, conn, `SELECT table_owner, table_name, column_name FROM all_ind_columns
WHERE column_position = 1 AND `+scope, args, func(r *sql.Rows) error {
		var owner, table, column string
		err := r.Scan(&owner, &table, &column)
		indexed[owner+"."+table+"."+column] = true
		return err
	}); err != nil {
		return Discovery{}, oracleConnectFailure(err, s)
	}
	d.Warnings = unindexedCursorColumns(s.CursorColumns, indexed, func(table, column string) string {
		_, name, _ := strings.Cut(table, ".")
		index := name + "_" + column + "_HELIX"
		if len(index) > 128 {
			index = index[:128]
		}
		return fmt.Sprintf("CREATE INDEX %s ON %s (%s)", oracleIdentifier(index), oracleTableName(table), oracleIdentifier(column))
	})
	return d, nil
}

// Sync reads every row of one table in one statement, which Oracle reads
// at one moment, its rows streamed.
func (k *oracleKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	s, err := oracleSettings(src)
	if err != nil {
		return table, err
	}
	query, err := oracleSelect(table)
	if err != nil {
		return table, err
	}
	db, conn, err := k.conn(ctx, s, src.Secret, prefetchFor(table))
	if err != nil {
		return table, err
	}
	defer db.Close()
	defer conn.Close()
	return table, oracleRows(ctx, conn, table, query, nil, w.WriteJSON)
}
