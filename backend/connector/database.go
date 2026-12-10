package connector

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// DatabaseSettings are a Postgres or MySQL source's connection settings; the
// password is the connector's secret.
type DatabaseSettings struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	User     string `json:"user"`
	// Schema scopes a Postgres source; MySQL uses Database.
	Schema string `json:"schema,omitempty"`
	// Tables limits the sync to these tables; empty means every table.
	Tables     []string `json:"tables,omitempty"`
	DisableTLS bool     `json:"disable_tls,omitempty"`
	// CA is a PEM bundle trusted besides the system roots.
	CA string `json:"ca,omitempty"`
	// CursorColumns maps a table to the column its application updates on
	// every write; a change sync reads only rows past the column's last value.
	CursorColumns map[string]string `json:"cursor_columns,omitempty"`
	// CDC reads changes from the database's own log, on plans with log capture.
	CDC *DatabaseCDC `json:"cdc,omitempty"`
}

// DatabaseCDC is change data capture from a database's log.
type DatabaseCDC struct {
	Enabled bool `json:"enabled"`
	// Publication is the PostgreSQL publication the customer created.
	Publication string `json:"publication,omitempty"`
	// ServerID is the MySQL replica id; 0 derives one from the connector.
	ServerID uint32 `json:"server_id,omitempty"`
}

// defaultPublication is the publication PostgreSQL CDC reads when none is named.
const defaultPublication = "helix_foundry"

func prepareDatabase(src Source, defaultPort int, defaultSchema string) (DatabaseSettings, error) {
	var s DatabaseSettings
	if err := json.Unmarshal(orEmpty(src.Settings), &s); err != nil {
		return s, invalid("database settings are malformed")
	}
	s.Host, s.Database, s.User = strings.TrimSpace(s.Host), strings.TrimSpace(s.Database), strings.TrimSpace(s.User)
	switch {
	case s.Host == "" || strings.ContainsAny(s.Host, "/ \t"):
		return s, invalid("enter the database server's host name or IP address")
	case s.Database == "":
		return s, invalid("enter the database name")
	case s.User == "":
		return s, invalid("enter the database user")
	case src.Secret == "":
		return s, invalid("enter the database password")
	}
	if s.Port == 0 {
		s.Port = defaultPort
	}
	if s.Port < 1 || s.Port > 65535 {
		return s, invalid("the database port must be between 1 and 65535")
	}
	if defaultSchema != "" {
		s.Schema = strings.TrimSpace(s.Schema)
		if s.Schema == "" {
			s.Schema = defaultSchema
		}
	} else if s.Schema != "" {
		return s, invalid("this database has no schema setting; use the database name")
	}
	seen := map[string]bool{}
	tables := s.Tables[:0]
	for _, t := range s.Tables {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		tables = append(tables, t)
	}
	s.Tables = tables
	cursors := map[string]string{}
	for table, column := range s.CursorColumns {
		table, column = strings.TrimSpace(table), strings.TrimSpace(column)
		if table == "" || column == "" {
			continue
		}
		if len(s.Tables) > 0 && !slices.Contains(s.Tables, table) {
			return s, invalid("cursor column %s names table %s, which is not chosen", column, table)
		}
		cursors[table] = column
	}
	s.CursorColumns = nil
	if len(cursors) > 0 {
		s.CursorColumns = cursors
	}
	if s.CDC != nil && !s.CDC.Enabled {
		s.CDC = nil
	}
	if s.CDC != nil && defaultSchema != "" {
		s.CDC.Publication = strings.TrimSpace(s.CDC.Publication)
		if s.CDC.Publication == "" {
			s.CDC.Publication = defaultPublication
		}
	}
	if s.CA != "" && !x509.NewCertPool().AppendCertsFromPEM([]byte(s.CA)) {
		return s, invalid("the CA certificate is not a PEM certificate")
	}
	return s, nil
}

// databaseTarget is a Postgres or MySQL server and what the connection trusts
// as it: a password kept for one is never sent to another.
func databaseTarget(settings json.RawMessage) (string, error) {
	var s DatabaseSettings
	if err := json.Unmarshal(settings, &s); err != nil {
		return "", err
	}
	target, err := json.Marshal([]any{s.Host, s.Port, s.DisableTLS, s.CA})
	return string(target), err
}

// tlsConfig verifies the server against the system roots plus the settings' CA.
func (s DatabaseSettings) tlsConfig() *tls.Config {
	if s.DisableTLS {
		return nil
	}
	cfg := &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}
	if s.CA != "" {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		pool.AppendCertsFromPEM([]byte(s.CA))
		cfg.RootCAs = pool
	}
	return cfg
}

var (
	tlsFailureRE  = regexp.MustCompile(`(?i)certificate|tls|ssl|x509`)
	authFailureRE = regexp.MustCompile(`(?i)password|denied|auth`)
)

// connectFailure turns a driver error into a message the customer can act on;
// driver text can echo the host or user, so it stays in the wrapped error only.
// A PostgreSQL server's answer is told by its SQLSTATE, never its text,
// which names the host, user and whether the connection used TLS.
func connectFailure(err error) error {
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, ErrPrivateAddress):
		return invalid("that host is not on the public internet; Helix can only reach public database hosts")
	case errors.As(err, &pgErr):
		return pgFailure(err, pgErr)
	case tlsFailureRE.MatchString(err.Error()):
		return refused(err, "TLS verification failed; check the CA certificate and server name, then test again")
	case authFailureRE.MatchString(err.Error()):
		return refused(err, "authentication failed; check the username, password and read permissions, then test again")
	}
	return refused(err, "could not connect; check the host, port and connection settings, then test again")
}

// pgFailure words a PostgreSQL server's refusal by its SQLSTATE
// (https://www.postgresql.org/docs/current/errcodes-appendix.html).
func pgFailure(err error, pgErr *pgconn.PgError) error {
	switch pgErr.Code {
	case "28000":
		// pg_hba.conf has no entry, or a reject one, for this address, user,
		// database and encryption; "no encryption" (before 16: "SSL off")
		// is a connection without TLS that a hostssl line would take.
		if strings.HasSuffix(pgErr.Message, "no encryption") || strings.HasSuffix(pgErr.Message, "SSL off") {
			return refused(err, "the server refused a connection without TLS; require TLS, then test again")
		}
		// Any other 28000 is the role: it does not exist or may not log in.
		if strings.HasPrefix(pgErr.Message, "no pg_hba.conf entry") || strings.HasPrefix(pgErr.Message, "pg_hba.conf rejects") {
			return refused(err, "the server refused this user from Helix's address (pg_hba.conf or a firewall); allow Helix's outbound addresses for this user and database, then test again")
		}
		return refused(err, "authentication failed; check the username, password and that the role may log in, then test again")
	case "28P01":
		return refused(err, "authentication failed; check the username, password and read permissions, then test again")
	case "3D000":
		return refused(err, "the server has no such database; check the database name, then test again")
	case "42501":
		return refused(err, "the user lacks a privilege it needs: CONNECT on the database, USAGE on the schema and SELECT on its tables; grant them, then test again")
	case "53300":
		return refused(err, "the server has no connection free for this user (max_connections, or the role's CONNECTION LIMIT); free one, then test again")
	case "57014":
		return refused(err, "the server cancelled a read, as its statement_timeout does; raise the user's statement_timeout, then test again")
	}
	return refused(err, "could not connect; check the host, port and connection settings, then test again")
}

// tableSet accumulates catalog rows into tables in name order.
type tableSet struct {
	byName map[string]*Table
	// uniques are each table's unique keys, by key name, their columns in
	// key order as read; discovery places them on the columns.
	uniques map[string]map[string][]string
}

func newTableSet() *tableSet {
	return &tableSet{byName: map[string]*Table{}, uniques: map[string]map[string][]string{}}
}

// unique adds column to the unique key named key of table, after the columns
// already read for it: a discovery reads a key's columns in key order. An
// empty column is a part that is no column (an expression, a prefix): the
// key then names a column the table doesn't list, and is left out.
func (t *tableSet) unique(table, key, column string) {
	if t.uniques[table] == nil {
		t.uniques[table] = map[string][]string{}
	}
	t.uniques[table][key] = append(t.uniques[table][key], column)
}

func (t *tableSet) table(name string) *Table {
	if tbl, ok := t.byName[name]; ok {
		return tbl
	}
	tbl := &Table{Name: name}
	t.byName[name] = tbl
	return tbl
}

func (t *tableSet) discovery(selected []string) (Discovery, error) {
	for _, name := range selected {
		if _, ok := t.byName[name]; !ok {
			return Discovery{}, invalid("table %q is not in this database, or the user cannot read it", name)
		}
	}
	names := make([]string, 0, len(t.byName))
	for name := range t.byName {
		names = append(names, name)
	}
	slices.Sort(names)
	var d Discovery
	for _, name := range names {
		table := *t.byName[name]
		// A key over a column the table doesn't list (one the user may not
		// read) is left out whole: its other columns alone are no key.
		keys := t.uniques[name]
		for _, key := range slices.Sorted(maps.Keys(keys)) {
			at := make([]int, len(keys[key]))
			for i, column := range keys[key] {
				at[i] = slices.IndexFunc(table.Columns, func(c Column) bool { return c.Name == column })
			}
			if slices.Contains(at, -1) {
				continue
			}
			for i, c := range at {
				table.Columns[c].Unique = append(table.Columns[c].Unique, KeyPart{Key: key, Position: i + 1})
			}
		}
		d.Tables = append(d.Tables, table)
	}
	return d, nil
}

// jsonObject encodes one row as a JSON object with its columns in order, for
// the kinds whose database doesn't encode rows itself; values are what
// encoding/json makes of them.
func jsonObject(names []string, values []any) ([]byte, error) {
	row := []byte{'{'}
	for i, name := range names {
		key, err := json.Marshal(name)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(values[i])
		if err != nil {
			return nil, fmt.Errorf("encode column %s: %w", name, err)
		}
		if i > 0 {
			row = append(row, ',')
		}
		row = append(append(append(row, key...), ':'), value...)
	}
	return append(row, '}'), nil
}
