package connector

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The clickhouse kind reads tables of a ClickHouse server, self-hosted or
// ClickHouse Cloud, over its HTTP interface (8443 with TLS, 8123 without),
// dialed through the guard. Every query is a POST of SQL whose answer is
// JSONEachRow, which ClickHouse encodes itself under clickhouseOutput's
// settings and the kind streams a row at a time, so a table of any size
// holds one row in memory.
//
// ClickHouse enforces no key: a MergeTree table's ORDER BY sorts its rows
// and may repeat. A table whose engine merges rows by their sorting key
// (ReplacingMergeTree, CollapsingMergeTree, SummingMergeTree,
// AggregatingMergeTree and their Replicated and Shared forms) is read with
// FINAL, which merges what its background merges haven't yet, so each
// sorting key holds one row; its key is the columns of its sorting and
// partition keys. Any other table has a key only when the settings name
// its key columns (KeyColumns); without one, every sync reads it in full.
// A table is followed between full reads by a cursor column
// (clickhouse_changes.go).
var (
	_ Targeted     = (*clickhouseKind)(nil)
	_ ChangeReader = (*clickhouseKind)(nil)
)

// ClickHouseSettings are a ClickHouse connector's settings; the password
// is its secret.
type ClickHouseSettings struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	User string `json:"user"`
	// Databases are read; empty reads every database the user can see but
	// ClickHouse's own (system, INFORMATION_SCHEMA).
	Databases []string `json:"databases,omitempty"`
	// Tables limits the sync to these, as DATABASE.TABLE; empty means every table.
	Tables     []string `json:"tables,omitempty"`
	DisableTLS bool     `json:"disable_tls,omitempty"`
	// CA is a PEM bundle trusted besides the system roots.
	CA string `json:"ca,omitempty"`
	// CursorColumns maps a DATABASE.TABLE to the column its application
	// sets on every write (DateTime, DateTime64, Date or an integer); a
	// change read reads only rows past the column's last value.
	CursorColumns map[string]string `json:"cursor_columns,omitempty"`
	// KeyColumns maps a DATABASE.TABLE to the columns that tell its rows
	// apart, in place of the key the engine gives it (or none).
	KeyColumns map[string][]string `json:"key_columns,omitempty"`
}

// The ports ClickHouse's HTTP interface listens on by default.
const (
	clickhouseHTTPSPort = 8443
	clickhouseHTTPPort  = 8123
)

// clickhouseSystemDatabases are ClickHouse's own, never read.
var clickhouseSystemDatabases = []string{"system", "INFORMATION_SCHEMA", "information_schema"}

type clickhouseKind struct {
	guard Guard
}

func (k *clickhouseKind) Name() string        { return "clickhouse" }
func (k *clickhouseKind) DisplayName() string { return "ClickHouse" }
func (k *clickhouseKind) Hint(string) string  { return "password set" }

// Prepare checks the settings without dialing. The host may be pasted as
// a URL, such as ClickHouse Cloud's https://<id>.<region>.aws.clickhouse.cloud:8443:
// its scheme says whether TLS is on (http:// is off) and its port is the
// port unless one is set.
func (k *clickhouseKind) Prepare(src Source) (json.RawMessage, error) {
	var s ClickHouseSettings
	if err := json.Unmarshal(orEmpty(src.Settings), &s); err != nil {
		return nil, invalid("ClickHouse settings are malformed")
	}
	s.Host, s.User = strings.TrimSpace(s.Host), strings.TrimSpace(s.User)
	if strings.Contains(s.Host, "://") {
		u, err := url.Parse(s.Host)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
			return nil, invalid("enter the ClickHouse server's host name, or its https:// URL")
		}
		s.Host, s.DisableTLS = u.Hostname(), s.DisableTLS || u.Scheme == "http"
		if p, err := strconv.Atoi(u.Port()); err == nil && s.Port == 0 {
			s.Port = p
		}
	}
	if host, port, err := net.SplitHostPort(s.Host); err == nil && s.Port == 0 {
		// host:port typed in the host's field.
		if p, err := strconv.Atoi(port); err == nil {
			s.Host, s.Port = host, p
		}
	}
	if addr, err := netip.ParseAddr(strings.Trim(s.Host, "[]")); err == nil {
		s.Host = addr.String()
	}
	switch {
	case s.Host == "" || strings.ContainsAny(s.Host, "/ \t@?#[]") || strings.Contains(s.Host, ":") && !isIPv6(s.Host):
		return nil, invalid("enter the ClickHouse server's host name or IP address")
	case s.User == "":
		return nil, invalid("enter the ClickHouse user")
	case src.Secret == "":
		return nil, invalid("enter the ClickHouse user's password")
	}
	if s.Port == 0 {
		s.Port = clickhouseHTTPSPort
		if s.DisableTLS {
			s.Port = clickhouseHTTPPort
		}
	}
	if s.Port < 1 || s.Port > 65535 {
		return nil, invalid("the port must be between 1 and 65535")
	}
	if s.CA != "" && !x509.NewCertPool().AppendCertsFromPEM([]byte(s.CA)) {
		return nil, invalid("the CA certificate is not a PEM certificate")
	}
	s.Databases = trimmedSet(s.Databases, strings.TrimSpace)
	for _, db := range s.Databases {
		if slices.Contains(clickhouseSystemDatabases, db) {
			return nil, invalid("%s is ClickHouse's own database; choose the databases that hold your tables", db)
		}
	}
	s.Tables = trimmedSet(s.Tables, strings.TrimSpace)
	for _, t := range s.Tables {
		if err := s.checkTable(t); err != nil {
			return nil, err
		}
	}
	cursors := map[string]string{}
	for table, column := range s.CursorColumns {
		table, column = strings.TrimSpace(table), strings.TrimSpace(column)
		if table == "" || column == "" {
			continue
		}
		if err := s.checkNamed(table, "cursor column "+column); err != nil {
			return nil, err
		}
		cursors[table] = column
	}
	s.CursorColumns = nil
	if len(cursors) > 0 {
		s.CursorColumns = cursors
	}
	keys := map[string][]string{}
	for table, columns := range s.KeyColumns {
		table, columns = strings.TrimSpace(table), trimmedSet(columns, strings.TrimSpace)
		if table == "" || len(columns) == 0 {
			continue
		}
		if err := s.checkNamed(table, "key columns "+strings.Join(columns, ", ")); err != nil {
			return nil, err
		}
		keys[table] = columns
	}
	s.KeyColumns = nil
	if len(keys) > 0 {
		s.KeyColumns = keys
	}
	return json.Marshal(s)
}

// isIPv6 is an IPv6 address, the one host that holds colons.
func isIPv6(host string) bool {
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Is6()
}

// checkTable refuses a table not named DATABASE.TABLE, or in a database
// the settings don't read. A database's name may hold dots, so a table is
// in a chosen database whose name and a dot begin it.
func (s ClickHouseSettings) checkTable(t string) error {
	db, name, ok := strings.Cut(t, ".")
	for _, d := range s.Databases {
		if rest, in := strings.CutPrefix(t, d+"."); in {
			db, name = d, rest
		}
	}
	switch {
	case !ok || db == "" || name == "":
		return invalid("name table %s as DATABASE.TABLE", t)
	case len(s.Databases) > 0 && !slices.Contains(s.Databases, db):
		return invalid("table %s is in database %s, which is not chosen", t, db)
	}
	return nil
}

// checkNamed refuses a per-table setting (what) of a table not named
// DATABASE.TABLE or not chosen.
func (s ClickHouseSettings) checkNamed(table, what string) error {
	if err := s.checkTable(table); err != nil {
		return err
	}
	if len(s.Tables) > 0 && !slices.Contains(s.Tables, table) {
		return invalid("%s names table %s, which is not chosen", what, table)
	}
	return nil
}

// Target is the server and what the connection trusts as it: a password
// kept for one is never sent to another.
func (k *clickhouseKind) Target(settings json.RawMessage) (string, error) {
	var s ClickHouseSettings
	if err := json.Unmarshal(settings, &s); err != nil {
		return "", err
	}
	target, err := json.Marshal([]any{s.Host, s.Port, s.DisableTLS, s.CA})
	return string(target), err
}

// clickhouseClient runs one source's queries.
type clickhouseClient struct {
	settings ClickHouseSettings
	password string
	http     *http.Client
	base     string
}

// client is a client for src's settings: its connections go through the
// guard, verify the server against the system roots plus the settings' CA
// unless TLS is off, follow no redirect, and end with ctx, never by a
// clock, since a full read of a large table may stream for hours. Close
// releases its idle connections.
func (k *clickhouseKind) client(src Source) (*clickhouseClient, error) {
	var s ClickHouseSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return nil, invalid("ClickHouse settings are malformed")
	}
	transport := k.guard.Transport()
	scheme := "http"
	if !s.DisableTLS {
		scheme = "https"
		transport.TLSClientConfig = DatabaseSettings{Host: s.Host, CA: s.CA}.tlsConfig()
	}
	return &clickhouseClient{
		settings: s, password: src.Secret,
		http: &http.Client{Transport: transport, CheckRedirect: noRedirects},
		base: (&url.URL{Scheme: scheme, Host: net.JoinHostPort(s.Host, strconv.Itoa(s.Port)), Path: "/"}).String(),
	}, nil
}

func (c *clickhouseClient) Close() { c.http.CloseIdleConnections() }

// clickhouseOutput are the settings every query runs with, so its JSON is
// the same on any server whatever the user's profile says:
//   - 64-bit and wider integers and decimals as strings of their digits,
//     never a float, decimals with every digit of their scale;
//   - DateTime and DateTime64 in ISO 8601 in UTC (they hold instants; a
//     column's time zone is only how ClickHouse prints them);
//   - NaN and infinities as null, invalid UTF-8 replaced, named tuples as
//     objects;
//   - an error after the first rows as text, never a row (the stream is
//     then read as failed);
//   - a limit the profile sets (rows, bytes, time) failing the query
//     rather than cutting its answer short, which a full read would take
//     for deleted rows; and no limit or offset at all;
//   - a query that loses its client stopped, compressed answers, and
//     log_comment, which finds Helix's queries in system.query_log.
//
// A user with readonly = 1 can't set them; readonly = 2 can, and its
// grants still decide what it may do.
var clickhouseOutput = url.Values{
	"output_format_json_quote_64bit_integers":      {"1"},
	"output_format_json_quote_decimals":            {"1"},
	"output_format_decimal_trailing_zeros":         {"1"},
	"output_format_json_quote_denormals":           {"0"},
	"output_format_json_named_tuples_as_objects":   {"1"},
	"output_format_json_validate_utf8":             {"1"},
	"output_format_json_escape_forward_slashes":    {"0"},
	"date_time_output_format":                      {"iso"},
	"http_write_exception_in_output_format":        {"0"},
	"result_overflow_mode":                         {"throw"},
	"read_overflow_mode":                           {"throw"},
	"timeout_overflow_mode":                        {"throw"},
	"limit":                                        {"0"},
	"offset":                                       {"0"},
	"cancel_http_readonly_queries_on_client_close": {"1"},
	"enable_http_compression":                      {"1"},
	"log_comment":                                  {"helix-foundry"},
}

// clickhouseMaxRow bounds one row's JSON, the most the kind holds at
// once. Tests lower it.
var clickhouseMaxRow = 64 << 20

// query runs statement, which ends FORMAT JSONEachRow, binding params as
// ClickHouse's query parameters ({name:Type} in the statement), and calls
// each with every row in order: one JSON object, valid only until each
// returns. A connection dropped before the answer is asked again (resend);
// one dropped later isn't, as each has taken rows by then. A stream that
// stops short or carries an error after its first rows is an error, so a
// caller never takes part of a table for all of it.
func (c *clickhouseClient) query(ctx context.Context, statement string, params map[string]string, each func(row []byte) error) error {
	q := url.Values{}
	maps.Copy(q, clickhouseOutput)
	for name, value := range params {
		q.Set("param_"+name, value)
	}
	var res *http.Response
	for attempt := 0; res == nil; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"?"+q.Encode(), strings.NewReader(statement))
		if err != nil {
			return err
		}
		req.Header.Set("X-ClickHouse-User", c.settings.User)
		req.Header.Set("X-ClickHouse-Key", c.password)
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
		req.Header.Set("User-Agent", "helix-foundry")
		readOnly(req) // every statement here is a SELECT
		if res, err = c.http.Do(req); err != nil {
			if err = resend(ctx, req, attempt, err); err != nil {
				return clickhouseUnreachable(ctx, err)
			}
		}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 16<<10))
		return clickhouseRefusal(res.StatusCode, res.Header.Get("X-ClickHouse-Exception-Code"), string(body))
	}
	r := bufio.NewReaderSize(res.Body, 64<<10)
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		line = append(line, chunk...)
		switch {
		case len(line) > clickhouseMaxRow+1:
			return fmt.Errorf("a ClickHouse row is over %s of JSON", FormatBytes(int64(clickhouseMaxRow)))
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(line) == 0:
			return nil
		case errors.Is(err, io.EOF):
			return refused(fmt.Errorf("the answer ended mid-row"), "ClickHouse's answer stopped short; Helix will retry")
		case err != nil:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return refused(err, "ClickHouse's answer stopped short; Helix will retry")
		}
		row := bytes.TrimSuffix(line, []byte("\n"))
		if len(row) == 0 || row[0] != '{' || !json.Valid(row) {
			// ClickHouse writes an error that comes after the first rows
			// into the stream, after a blank line: its code says which.
			rest, _ := io.ReadAll(io.LimitReader(r, 16<<10))
			text := string(row) + "\n" + string(rest)
			code := ""
			if m := clickhouseCodeRE.FindStringSubmatch(text); m != nil {
				code = m[1]
			}
			return clickhouseRefusal(http.StatusOK, code, text)
		}
		if err := each(row); err != nil {
			return err
		}
		line = line[:0]
	}
}

// clickhouseCodeRE is an error's code as ClickHouse writes it: "Code: 516. DB::Exception: …".
var clickhouseCodeRE = regexp.MustCompile(`Code: (\d+)\. `)

// clickhouseSaysRE is the message of ClickHouse's error, without its code,
// its error's name and the server's version.
var clickhouseSaysRE = regexp.MustCompile(`(?s)DB::Exception: (.*?)(?: \([A-Z_]+\))?(?: \(version .*\))?\s*$`)

// clickhouseSays is ClickHouse's own words for an error, one line at most.
func clickhouseSays(body string) string {
	if i := strings.Index(body, "Code: "); i >= 0 {
		body = body[i:]
		if j := strings.Index(body, "\n"); j >= 0 {
			body = body[:j]
		}
	}
	body = strings.TrimSpace(body)
	if m := clickhouseSaysRE.FindStringSubmatch(body); m != nil {
		body = m[1]
	}
	if len(body) > 300 {
		body = body[:300] + "…"
	}
	return strings.TrimSuffix(body, ".")
}

// clickhouseRefusal words an error ClickHouse answered with, by its code
// (the X-ClickHouse-Exception-Code header, or the code in its text). Only
// a refused login is the credential itself (an *AuthError): a user that
// can't read a table, or a server busy or waking, is not.
func clickhouseRefusal(status int, code, body string) error {
	says := clickhouseSays(body)
	cause := &clickhouseError{Status: status, Code: code, Says: says}
	switch code {
	case "516", "192", "193", "194":
		// AUTHENTICATION_FAILED, UNKNOWN_USER, WRONG_PASSWORD, REQUIRED_PASSWORD.
		return rejectedCredential("ClickHouse", cause, "ClickHouse rejected the user and password; check them, then test again")
	case "195":
		// IP_ADDRESS_NOT_ALLOWED: the user's HOST clause.
		return refused(cause, "ClickHouse doesn't let this user connect from Helix's address; allow it in the user's HOST setting, then test again")
	case "81":
		return refused(cause, "ClickHouse: %s; check the database's name and that the user may read it", says)
	case "60":
		return refused(cause, "ClickHouse: %s; check the table's name and that the user may read it", says)
	case "497":
		// ACCESS_DENIED names the grant it lacks.
		return refused(cause, "ClickHouse refused the read: %s", says)
	case "164":
		// READONLY: readonly = 1 refuses every setting a query sends.
		return refused(cause, "the ClickHouse user has readonly = 1, which refuses the output settings Helix sends; set it to 2 (ALTER USER … SETTINGS readonly = 2), then test again")
	case "452":
		return refused(cause, "the ClickHouse user's settings profile refuses a setting Helix sends: %s", says)
	case "115":
		return refused(cause, "this ClickHouse server is too old for Helix: it reads 23.8 and later")
	case "241", "159", "158", "396":
		// MEMORY_LIMIT_EXCEEDED, TIMEOUT_EXCEEDED, TOO_MANY_ROWS, TOO_MANY_ROWS_OR_BYTES.
		return refused(cause, "ClickHouse stopped the read at a limit of the user's settings profile: %s", says)
	}
	switch {
	case code == "" && status == http.StatusUnauthorized:
		return rejectedCredential("ClickHouse", cause, "ClickHouse rejected the user and password; check them, then test again")
	case code == "" && status >= 500:
		return refused(cause, "ClickHouse is unavailable (HTTP %d); an idle ClickHouse Cloud service takes a minute to wake. Helix will retry", status)
	case code == "" && status == http.StatusOK:
		return refused(cause, "ClickHouse's answer stopped short; Helix will retry")
	case code == "":
		return refused(cause, "ClickHouse refused the request (HTTP %d); check the host and port", status)
	}
	return refused(cause, "ClickHouse refused a query: %s", says)
}

// clickhouseError is an error ClickHouse answered with: its HTTP status,
// its code (empty when it sent none) and its words (clickhouseSays).
type clickhouseError struct {
	Status     int
	Code, Says string
}

func (e *clickhouseError) Error() string {
	return fmt.Sprintf("status %d, code %s: %s", e.Status, e.Code, e.Says)
}

// clickhouseUnreachable words a request that got no answer.
func clickhouseUnreachable(ctx context.Context, err error) error {
	var cert *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, ErrPrivateAddress):
		return invalid("that host is not on the public internet; Helix can only reach public database hosts")
	case errors.As(err, &record) || strings.Contains(err.Error(), "server gave HTTP response to HTTPS client"):
		return refused(err, "that port answers without TLS: use ClickHouse's HTTPS port (8443), or choose No TLS for its HTTP port (8123), then test again")
	case strings.Contains(err.Error(), "malformed HTTP response"):
		return refused(err, "that port doesn't answer HTTP: use ClickHouse's HTTPS port (8443), or its HTTP port (8123) with No TLS, then test again")
	case errors.As(err, &cert) || tlsFailureRE.MatchString(err.Error()):
		return refused(err, "TLS verification failed; check the CA certificate and server name, then test again")
	}
	return refused(err, "could not connect; check the host, port and connection settings, then test again")
}

// clickhouseRow decodes one row of a JSONEachRow answer.
func clickhouseRow[T any](row []byte) (T, error) {
	var v T
	err := json.Unmarshal(row, &v)
	return v, err
}

// clickhouseIdentifier quotes a name in backticks, escaping backslashes
// and backticks.
func clickhouseIdentifier(name string) string {
	return "`" + strings.NewReplacer(`\`, `\\`, "`", "\\`").Replace(name) + "`"
}

func clickhouseName(database, table string) string {
	return clickhouseIdentifier(database) + "." + clickhouseIdentifier(table)
}

// clickhouseEscape writes a query parameter's value in ClickHouse's
// escaped text format, which reads backslash sequences.
var clickhouseEscape = strings.NewReplacer(`\`, `\\`, "'", `\'`, "\t", `\t`, "\n", `\n`, "\r", `\r`, "\x00", `\0`)

// clickhouseArray is an Array(String) query parameter's value.
func clickhouseArray(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = "'" + clickhouseEscape.Replace(v) + "'"
	}
	return "[" + strings.Join(quoted, ",") + "]"
}

// clickhouseTable is a table as system.tables lists it.
type clickhouseTable struct {
	Database  string  `json:"database"`
	Name      string  `json:"name"`
	Engine    string  `json:"engine"`
	TotalRows *string `json:"total_rows"`
	UUID      string  `json:"uuid"`
	// Inner is a materialized view's inner table, DATABASE.NAME, which
	// holds its rows and its keys (clickhouseViews); empty for any other.
	Inner string `json:"-"`
}

// clickhouseViews leaves out the inner tables of materialized views and
// gives a materialized view without a TO table its inner table's engine
// and name, so it reads as that table does (FINAL where it merges rows)
// and is keyed by that table's keys. Its inner table is .inner_id.<uuid> in
// an Atomic or Replicated database and .inner.<view> in an Ordinary one. A
// materialized view with a TO table, or whose inner table the user can't
// see, keeps its engine: a TO table holds its rows and is read on its own.
func clickhouseViews(rows []clickhouseTable) []clickhouseTable {
	inner := map[string]string{}
	for _, t := range rows {
		if strings.HasPrefix(t.Name, ".inner") {
			inner[t.fullName()] = t.Engine
		}
	}
	var out []clickhouseTable
	for _, t := range rows {
		if strings.HasPrefix(t.Name, ".inner") {
			continue
		}
		if t.Engine == "MaterializedView" {
			for _, name := range []string{t.Database + "..inner_id." + t.UUID, t.Database + "..inner." + t.Name} {
				if engine, ok := inner[name]; ok {
					t.Engine, t.Inner = engine, name
					break
				}
			}
		}
		out = append(out, t)
	}
	return out
}

func (t clickhouseTable) fullName() string { return t.Database + "." + t.Name }

// clickhouseReads is how the kind reads a table of engine: "final" with
// FINAL, which merges the rows a merge would; "plain" as it is; "" not at
// all, with why. A view reads as its SELECT gives it, in full unless key
// columns name a key; a materialized view without a TO table reads as its
// inner table (clickhouseViews).
func clickhouseReads(engine string) (string, string) {
	switch {
	case strings.HasSuffix(engine, "MergeTree") && slices.ContainsFunc([]string{"Replacing", "Collapsing", "Summing", "Aggregating", "Coalescing"},
		func(merge string) bool { return strings.Contains(engine, merge) }):
		return "final", ""
	case strings.HasSuffix(engine, "MergeTree"), slices.Contains([]string{"Log", "TinyLog", "StripeLog", "Memory", "Distributed", "View"}, engine):
		return "plain", ""
	case engine == "MaterializedView":
		// clickhouseViews can't tell a TO table from an inner table the
		// user can't see: neither is listed.
		return "", "a materialized view whose rows are in its TO table, which Helix reads, or in an inner table this user can't see"
	}
	return "", "a " + engine + " table, which Helix doesn't read"
}

// clickhouseColumn is a column as system.columns lists it.
type clickhouseColumn struct {
	Database    string `json:"database"`
	Table       string `json:"table"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	DefaultKind string `json:"default_kind"`
	Sorting     int    `json:"is_in_sorting_key"`
	Partition   int    `json:"is_in_partition_key"`
}

// clickhouseBaseType is a type without its Nullable and LowCardinality
// wrappers, and whether Nullable was one.
func clickhouseBaseType(typ string) (string, bool) {
	nullable := false
	for {
		switch {
		case strings.HasPrefix(typ, "LowCardinality(") && strings.HasSuffix(typ, ")"):
			typ = typ[len("LowCardinality(") : len(typ)-1]
		case strings.HasPrefix(typ, "Nullable(") && strings.HasSuffix(typ, ")"):
			typ, nullable = typ[len("Nullable("):len(typ)-1], true
		default:
			return typ, nullable
		}
	}
}

// clickhouseScope is the WHERE of a system table's query by its database
// column (named column), and its parameters.
func (s ClickHouseSettings) clickhouseScope(column string) (string, map[string]string) {
	params := map[string]string{"system": clickhouseArray(clickhouseSystemDatabases)}
	where := column + " NOT IN {system:Array(String)}"
	if len(s.Databases) > 0 {
		where += " AND " + column + " IN {databases:Array(String)}"
		params["databases"] = clickhouseArray(s.Databases)
	}
	return where, params
}

// clickhouseProbes is the most tables a test checks the user may SELECT.
const clickhouseProbes = 100

// clickhouseSyncProbeTime bounds the view probes of a sync's discovery,
// inside Discover's minute: once it is spent the views left are not probed,
// and their own reads say whether they read. Tests lower it.
var clickhouseSyncProbeTime = 20 * time.Second

// clickhouseViewBroken are the codes of a view whose definition can't run:
// what it reads is gone or renamed (UNKNOWN_TABLE, UNKNOWN_DATABASE,
// UNKNOWN_IDENTIFIER, NO_SUCH_COLUMN_IN_TABLE, THERE_IS_NO_COLUMN,
// NOT_FOUND_COLUMN_IN_BLOCK, UNKNOWN_FUNCTION), its types no longer agree
// (ILLEGAL_TYPE_OF_ARGUMENT, TYPE_MISMATCH), or it takes parameters
// (UNKNOWN_QUERY_PARAMETER). Every other refusal, a busy server or a limit
// among them, may pass, so it fails the discovery and is retried.
var clickhouseViewBroken = []string{"60", "81", "47", "16", "8", "10", "46", "43", "53", "456"}

func (k *clickhouseKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c, err := k.client(src)
	if err != nil {
		return Discovery{}, err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	s := c.settings

	// system.tables lists the tables the user holds any grant on;
	// total_rows is the rows a MergeTree table's parts hold, before FINAL.
	// A materialized view's inner table is never listed: the view reads it.
	scope, params := s.clickhouseScope("database")
	listed := map[string]clickhouseTable{}
	var unavailable []Unavailable
	seen := map[string]bool{}
	var rows []clickhouseTable
	if err := c.query(ctx, `SELECT database, name, engine, toString(total_rows) AS total_rows, toString(uuid) AS uuid FROM system.tables
WHERE `+scope+` AND NOT is_temporary
ORDER BY database, name FORMAT JSONEachRow`, params, func(row []byte) error {
		t, err := clickhouseRow[clickhouseTable](row)
		rows = append(rows, t)
		return err
	}); err != nil {
		return Discovery{}, clickhouseSystemRefusal(err)
	}
	for _, t := range clickhouseViews(rows) {
		seen[t.Database] = true
		if reads, why := clickhouseReads(t.Engine); reads == "" {
			unavailable = append(unavailable, Unavailable{Name: t.fullName(), Reason: why})
			continue
		}
		listed[t.fullName()] = t
	}
	// A table's key under FINAL is the columns its sorting and partition
	// keys read: rows that agree on them agree on the keys' expressions, so
	// FINAL merged them into one. An ALIAS or EPHEMERAL column stores
	// nothing, and an AggregateFunction column holds a state, not a value.
	// A materialized view's own columns are in neither key: its inner
	// table's are, under the same names.
	tables := newTableSet()
	keyed := map[string][]string{}
	sorted := map[string]bool{}
	innerOf := map[string]string{}
	innerKeys := map[string][]string{}
	for name, lt := range listed {
		if lt.Inner != "" {
			innerOf[lt.Inner] = name
		}
	}
	if err := c.query(ctx, `SELECT database, table, name, type, default_kind, is_in_sorting_key, is_in_partition_key FROM system.columns
WHERE `+scope+` ORDER BY database, table, position FORMAT JSONEachRow`, params, func(row []byte) error {
		col, err := clickhouseRow[clickhouseColumn](row)
		if err != nil {
			return err
		}
		name := col.Database + "." + col.Table
		if view, ok := innerOf[name]; ok {
			if col.Sorting == 1 || col.Partition == 1 {
				innerKeys[view] = append(innerKeys[view], col.Name)
			}
			return nil
		}
		lt, ok := listed[name]
		switch {
		case !ok, col.DefaultKind == "ALIAS", col.DefaultKind == "EPHEMERAL":
			return nil
		case strings.HasPrefix(col.Type, "AggregateFunction("):
			unavailable = append(unavailable, Unavailable{Name: name + "." + col.Name, Reason: "an aggregate function's state, which holds no value until merged"})
			return nil
		}
		_, nullable := clickhouseBaseType(col.Type)
		t := tables.table(name)
		t.Columns = append(t.Columns, Column{Name: col.Name, Type: col.Type, Nullable: nullable})
		if col.Sorting == 1 || col.Partition == 1 {
			sorted[name+"\x00"+col.Name] = true
			if reads, _ := clickhouseReads(lt.Engine); reads == "final" {
				keyed[name] = append(keyed[name], col.Name)
			}
		}
		return nil
	}); err != nil {
		return Discovery{}, clickhouseSystemRefusal(err)
	}
	// A key the view lacks a column of is no key.
	for view, columns := range innerKeys {
		t, ok := tables.byName[view]
		if !ok || slices.ContainsFunc(columns, func(column string) bool { return cursorColumnType(*t, column) == "" }) {
			continue
		}
		for _, column := range columns {
			sorted[view+"\x00"+column] = true
		}
		if reads, _ := clickhouseReads(listed[view].Engine); reads == "final" {
			keyed[view] = columns
		}
	}
	for name, lt := range listed {
		t, ok := tables.byName[name]
		if !ok {
			unavailable = append(unavailable, Unavailable{Name: name, Reason: "no column the user can read"})
			continue
		}
		if lt.TotalRows != nil {
			if n, err := strconv.ParseInt(*lt.TotalRows, 10, 64); err == nil {
				t.EstimatedRows = &n
			}
		}
		t.PrimaryKey = keyed[name]
	}
	for _, table := range slices.Sorted(maps.Keys(s.KeyColumns)) {
		t, ok := tables.byName[table]
		if !ok {
			return Discovery{}, invalid("key columns name table %s, which is not in the databases read, or the user can't read it", table)
		}
		for _, column := range s.KeyColumns[table] {
			if cursorColumnType(*t, column) == "" {
				return Discovery{}, invalid("table %s has no column %s to use in its key", table, column)
			}
		}
		t.PrimaryKey = s.KeyColumns[table]
	}
	for _, table := range slices.Sorted(maps.Keys(s.CursorColumns)) {
		column := s.CursorColumns[table]
		t, ok := tables.byName[table]
		if !ok {
			return Discovery{}, invalid("cursor column %s names table %s, which is not in the databases read, or the user can't read it", column, table)
		}
		switch typ := cursorColumnType(*t, column); {
		case typ == "":
			return Discovery{}, invalid("table %s has no column %s to use as its cursor", table, column)
		case clickhouseCursorKind(typ) == "":
			return Discovery{}, invalid("cursor column %s of table %s is %s; choose a DateTime, DateTime64, Date or integer column", column, table, typ)
		case len(t.PrimaryKey) == 0:
			// Changes merge by key, so a keyless table is read in full on
			// every sync whatever its cursor.
			return Discovery{}, invalid("table %s has no key ClickHouse keeps unique, so its changes can't be followed: name its key columns, or remove its cursor column", table)
		}
	}
	// A test reads no row of each table the sync would read, which fails
	// as a sync's read would for a user without SELECT on it (or on one of
	// its columns). A view's SELECT may fail where its catalog rows don't:
	// one over a table since dropped, or a parameterized view, which takes
	// arguments Helix doesn't send. Such a view is unavailable, never a
	// failed test or sync, so a sync's discovery reads no row of its views
	// too.
	// A sync's view probes share clickhouseSyncProbeTime, so views slow to
	// plan never fail its discovery: the ones left unprobed are read as
	// chosen. A test probes within Discover's minute, and says so if not.
	probeCtx := ctx
	if src.ForSync {
		var cancelProbes context.CancelFunc
		probeCtx, cancelProbes = context.WithTimeout(ctx, clickhouseSyncProbeTime)
		defer cancelProbes()
	}
	probed := 0
probes:
	for _, name := range slices.Sorted(maps.Keys(tables.byName)) {
		lt := listed[name]
		view := lt.Engine == "View"
		if len(s.Tables) > 0 && !slices.Contains(s.Tables, name) || src.ForSync && !view || probed == clickhouseProbes {
			continue
		}
		probed++
		err := c.query(probeCtx, clickhouseSelect(lt, tables.byName[name].Columns)+" LIMIT 0 FORMAT JSONEachRow", nil, func([]byte) error { return nil })
		var refusal *RefusedError
		var server *clickhouseError
		switch {
		case err == nil:
		case src.ForSync && probeCtx.Err() != nil && ctx.Err() == nil:
			break probes
		case errors.As(err, &refusal) && strings.HasPrefix(refusal.Message, "ClickHouse refused the read"):
			delete(tables.byName, name)
			unavailable = append(unavailable, Unavailable{Name: name, Reason: "the user may not SELECT from it"})
		case view && errors.As(err, &server) && slices.Contains(clickhouseViewBroken, server.Code):
			delete(tables.byName, name)
			unavailable = append(unavailable, Unavailable{Name: name, Reason: "a view ClickHouse can't read: " + server.Says})
		default:
			return Discovery{}, err
		}
	}
	d, err := tables.discovery(s.Tables)
	if err != nil {
		return Discovery{}, err
	}
	for _, db := range s.Databases {
		if !seen[db] {
			unavailable = append(unavailable, Unavailable{Name: db, Reason: "no table the user can see; check its name and grant the user SELECT on it (GRANT SELECT ON " + clickhouseIdentifier(db) + ".* TO …)"})
		}
	}
	slices.SortFunc(unavailable, func(a, b Unavailable) int { return strings.Compare(a.Name, b.Name) })
	d.Unavailable = unavailable
	if !src.ForSync {
		for _, table := range slices.Sorted(maps.Keys(s.CursorColumns)) {
			if column := s.CursorColumns[table]; !sorted[table+"\x00"+column] {
				d.Warnings = append(d.Warnings, fmt.Sprintf("cursor column %s of table %s is in neither its sorting key nor its partition key, so each change read scans the whole table", column, table))
			}
		}
	}
	return d, nil
}

// clickhouseSystemRefusal words a refused read of the system tables, which
// a server may hold behind a grant of their own.
func clickhouseSystemRefusal(err error) error {
	var refusal *RefusedError
	if errors.As(err, &refusal) && strings.HasPrefix(refusal.Message, "ClickHouse refused the read") {
		return refused(refusal.Err, "%s; Helix lists tables from system.tables and system.columns, so grant the user SELECT on them", refusal.Message)
	}
	return err
}

// clickhouseSelect is the SELECT of a table's columns, with FINAL where
// its engine merges rows by key.
func clickhouseSelect(t clickhouseTable, columns []Column) string {
	names := make([]string, len(columns))
	for i, c := range columns {
		names[i] = clickhouseIdentifier(c.Name)
	}
	query := "SELECT " + strings.Join(names, ", ") + " FROM " + clickhouseName(t.Database, t.Name)
	if reads, _ := clickhouseReads(t.Engine); reads == "final" {
		query += " FINAL"
	}
	return query
}

// tablesNamed reads system.tables for the tables named DATABASE.TABLE: a
// database's name may hold dots, so ClickHouse matches the whole name. It
// reads their databases' inner tables too, for clickhouseViews.
func (c *clickhouseClient) tablesNamed(ctx context.Context, names []string) (map[string]clickhouseTable, error) {
	var rows []clickhouseTable
	err := c.query(ctx, `SELECT database, name, engine, toString(uuid) AS uuid FROM system.tables
WHERE NOT is_temporary AND (concat(database, '.', name) IN {names:Array(String)} OR startsWith(name, '.inner')
  AND database IN (SELECT database FROM system.tables WHERE concat(database, '.', name) IN {names:Array(String)})) FORMAT JSONEachRow`,
		map[string]string{"names": clickhouseArray(names)}, func(row []byte) error {
			t, err := clickhouseRow[clickhouseTable](row)
			rows = append(rows, t)
			return err
		})
	out := map[string]clickhouseTable{}
	for _, t := range clickhouseViews(rows) {
		out[t.fullName()] = t
	}
	return out, clickhouseSystemRefusal(err)
}

// Sync reads every row of one table in one query, streamed: FINAL where
// its engine merges rows by key, so each key is read once.
func (k *clickhouseKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	c, err := k.client(src)
	if err != nil {
		return table, err
	}
	defer c.Close()
	found, err := c.tablesNamed(ctx, []string{table.Name})
	if err != nil {
		return table, err
	}
	t, ok := found[table.Name]
	if !ok {
		return table, refused(nil, "table %s is no longer in ClickHouse, or the user can't see it", table.Name)
	}
	return table, c.query(ctx, clickhouseSelect(t, table.Columns)+" FORMAT JSONEachRow", nil, func(row []byte) error {
		return w.WriteJSON(bytes.Clone(row))
	})
}
