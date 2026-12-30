package connector

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// The snowflake kind reads one Snowflake database's tables through the SQL
// API (/api/v2/statements), as a user with an RSA key pair: each request
// carries a JWT the kind signs with the private key, so no session or
// password is kept. It dials the account's host through the guard, as any
// customer host.
//
// Every statement runs on the customer's warehouse and spends its credits:
// a full read scans each table, so a connector that reads any table in full
// syncs at most every snowflakeMinInterval (MinInterval), and a table with a
// cursor column is followed by change reads (snowflake_changes.go).
var (
	_ Targeted      = (*snowflakeKind)(nil)
	_ IntervalFloor = (*snowflakeKind)(nil)
	_ ChangeReader  = (*snowflakeKind)(nil)
)

// snowflakeMinInterval is the least time between two scheduled syncs of a
// connector that reads any table in full: each wakes the warehouse and scans
// the table.
const snowflakeMinInterval = 6 * time.Hour

// SnowflakeSettings are a Snowflake connector's settings; the private key is
// its secret.
type SnowflakeSettings struct {
	// Account is the account identifier: orgname-accountname, or an account
	// locator with its region (xy12345.us-east-2.aws).
	Account string `json:"account"`
	User    string `json:"user"`
	// Role is the session's role; empty uses the user's default role.
	Role      string `json:"role,omitempty"`
	Warehouse string `json:"warehouse"`
	Database  string `json:"database"`
	// Schemas are read; empty reads every schema the role can see.
	Schemas []string `json:"schemas,omitempty"`
	// Tables limits the sync to these, as SCHEMA.TABLE; empty means every table.
	Tables []string `json:"tables,omitempty"`
	// CursorColumns maps a SCHEMA.TABLE to the column its application updates
	// on every write; a change read reads only rows past its last value.
	CursorColumns map[string]string `json:"cursor_columns,omitempty"`
}

// snowflakeAccountRE is an account identifier as Snowflake prints it: an
// organization and account name joined by a hyphen, or a locator with its
// region and cloud joined by dots.
var snowflakeAccountRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9_-]*[A-Za-z0-9])?(\.[A-Za-z0-9-]+)*$`)

type snowflakeKind struct {
	// base replaces https://<account>.snowflakecomputing.com in tests.
	base string
	http *http.Client
}

func (k *snowflakeKind) Name() string        { return "snowflake" }
func (k *snowflakeKind) DisplayName() string { return "Snowflake" }

// Prepare checks the settings and the key without dialing. The account may
// be pasted as its URL. The role, warehouse, database, schema, table and
// cursor column names are folded as Snowflake folds them (snowflakeName):
// every statement quotes them and binds them exactly, and the SQL API takes
// a request's role and warehouse exactly as sent, so foundry_wh names no
// warehouse that CREATE WAREHOUSE foundry_wh made.
func (k *snowflakeKind) Prepare(src Source) (json.RawMessage, error) {
	var s SnowflakeSettings
	if err := json.Unmarshal(orEmpty(src.Settings), &s); err != nil {
		return nil, invalid("Snowflake settings are malformed")
	}
	account := strings.ToLower(strings.TrimSpace(s.Account))
	account = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSuffix(account, "/"), "https://"), ".snowflakecomputing.com")
	s.Account, s.User, s.Role = account, strings.TrimSpace(s.User), snowflakeName(strings.TrimSpace(s.Role))
	s.Warehouse, s.Database = snowflakeName(strings.TrimSpace(s.Warehouse)), snowflakeName(strings.TrimSpace(s.Database))
	switch {
	case !snowflakeAccountRE.MatchString(s.Account):
		return nil, invalid("enter the account identifier, such as myorg-myaccount (Admin › Accounts in Snowsight)")
	case s.User == "":
		return nil, invalid("enter the Snowflake user")
	case s.Warehouse == "":
		return nil, invalid("enter the warehouse the reads run on")
	case s.Database == "":
		return nil, invalid("enter the database to read")
	}
	if _, err := snowflakeKey(src.Secret); err != nil {
		return nil, err
	}
	s.Schemas = trimmedSet(s.Schemas, snowflakeName)
	s.Tables = trimmedSet(s.Tables, snowflakeTable)
	for _, t := range s.Tables {
		schema, _, ok := strings.Cut(t, ".")
		switch {
		case !ok || schema == "" || strings.HasSuffix(t, "."):
			return nil, invalid("name table %s as SCHEMA.TABLE", t)
		case len(s.Schemas) > 0 && !slices.Contains(s.Schemas, schema):
			return nil, invalid("table %s is in schema %s, which is not chosen", t, schema)
		}
	}
	cursors := map[string]string{}
	for table, column := range s.CursorColumns {
		table, column = snowflakeTable(strings.TrimSpace(table)), snowflakeName(strings.TrimSpace(column))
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

// trimmedSet is names trimmed and folded, without blanks or repeats, in order.
func trimmedSet(names []string, fold func(string) string) []string {
	var out []string
	for _, n := range names {
		if n = fold(strings.TrimSpace(n)); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// snowflakeUnquotedRE is an identifier Snowflake reads unquoted, and so
// stores in upper case.
var snowflakeUnquotedRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]*$`)

// snowflakeName is a name as Snowflake stores it, as SQL would read it
// typed: one in double quotes is exactly what they hold (a doubled quote
// one quote), one that reads unquoted is in upper case (sales is SALES), and
// any other, which SQL would have to quote, is kept as typed. Every
// statement quotes the result, so it matches the object exactly.
//
//	snowflakeName("sales")       // "SALES"
//	snowflakeName(`"Sales"`)     // "Sales"
//	snowflakeName("my-schema")   // "my-schema"
func snowflakeName(name string) string {
	switch {
	case len(name) >= 2 && strings.HasPrefix(name, `"`) && strings.HasSuffix(name, `"`):
		return strings.ReplaceAll(name[1:len(name)-1], `""`, `"`)
	case snowflakeUnquotedRE.MatchString(name):
		return strings.ToUpper(name)
	}
	return name
}

// snowflakeTable folds SCHEMA.TABLE's two parts as snowflakeName does; a
// name without its dot is kept for Prepare to refuse.
func snowflakeTable(table string) string {
	schema, name, ok := strings.Cut(table, ".")
	if !ok {
		return table
	}
	return snowflakeName(schema) + "." + snowflakeName(name)
}

// snowflakeKey reads the private key: unencrypted PKCS#8 PEM ("BEGIN
// PRIVATE KEY"), RSA of at least 2048 bits, as Snowflake's key-pair guide
// makes it (openssl pkcs8 -topk8 -nocrypt).
func snowflakeKey(secret string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(strings.TrimSpace(secret)))
	switch {
	case block == nil:
		return nil, invalid("paste the private key in PEM, from -----BEGIN PRIVATE KEY----- to -----END PRIVATE KEY-----")
	case block.Type == "ENCRYPTED PRIVATE KEY":
		return nil, invalid("the private key is encrypted; make an unencrypted one with openssl pkcs8 -topk8 -nocrypt")
	case block.Type != "PRIVATE KEY":
		return nil, invalid("the private key must be PKCS#8 (BEGIN PRIVATE KEY); convert it with openssl pkcs8 -topk8 -nocrypt")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, invalid("the private key can't be read; paste the whole PEM file")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	switch {
	case !ok:
		return nil, invalid("Snowflake key-pair sign-in takes an RSA key")
	case key.N.BitLen() < 2048:
		return nil, invalid("the RSA key must be at least 2048 bits")
	}
	return key, nil
}

// snowflakeFingerprint is the public key's fingerprint as Snowflake shows it
// (DESC USER's RSA_PUBLIC_KEY_FP): SHA256: and the base64 SHA-256 of its DER.
func snowflakeFingerprint(key *rsa.PrivateKey) string {
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		panic(err) // an RSA public key always encodes
	}
	sum := sha256.Sum256(der)
	return "SHA256:" + base64.StdEncoding.EncodeToString(sum[:])
}

// Hint is the public key's fingerprint, which DESC USER shows beside the
// key it matches: public, and enough to tell two keys apart.
func (k *snowflakeKind) Hint(secret string) string {
	key, err := snowflakeKey(secret)
	if err != nil {
		return "…"
	}
	return snowflakeFingerprint(key)
}

// Target is the account's host: a key kept for one account is never sent to another.
func (k *snowflakeKind) Target(settings json.RawMessage) (string, error) {
	var s SnowflakeSettings
	if err := json.Unmarshal(settings, &s); err != nil {
		return "", err
	}
	return snowflakeHost(s.Account), nil
}

// snowflakeHost is the account's API host; an account name's underscores
// are hyphens in a host name.
func snowflakeHost(account string) string {
	return strings.ReplaceAll(account, "_", "-") + ".snowflakecomputing.com"
}

// MinInterval holds a connector to one scheduled sync every
// snowflakeMinInterval unless it names its tables and gives each a cursor
// column, so no sync reads a table in full (but a reconcile). Discover
// refuses a cursor column on a table without a primary key, which a change
// read can't follow, so a cursor column here always names a keyed table.
func (k *snowflakeKind) MinInterval(src Source) time.Duration {
	var s SnowflakeSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil || len(s.Tables) == 0 {
		return snowflakeMinInterval
	}
	for _, t := range s.Tables {
		if s.CursorColumns[t] == "" {
			return snowflakeMinInterval
		}
	}
	return 0
}

// snowflakeClient runs statements for one source.
type snowflakeClient struct {
	kind     *snowflakeKind
	settings SnowflakeSettings
	key      *rsa.PrivateKey
}

func (k *snowflakeKind) client(src Source) (*snowflakeClient, error) {
	var s SnowflakeSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return nil, invalid("Snowflake settings are malformed")
	}
	key, err := snowflakeKey(src.Secret)
	if err != nil {
		return nil, err
	}
	return &snowflakeClient{kind: k, settings: s, key: key}, nil
}

func (c *snowflakeClient) base() string {
	if c.kind.base != "" {
		return c.kind.base
	}
	return "https://" + snowflakeHost(c.settings.Account)
}

// jwt is a key-pair token for the next hour, as Snowflake's key-pair
// authentication takes it: RS256, issued by ACCOUNT.USER.<fingerprint> for
// ACCOUNT.USER, where ACCOUNT is the identifier in upper case without a
// locator's region.
func (c *snowflakeClient) jwt() (string, error) {
	account, _, _ := strings.Cut(strings.ToUpper(c.settings.Account), ".")
	subject := account + "." + strings.ToUpper(c.settings.User)
	now := time.Now()
	claims, err := json.Marshal(map[string]any{
		"iss": subject + "." + snowflakeFingerprint(c.key), "sub": subject,
		"iat": now.Unix(), "exp": now.Add(59 * time.Minute).Unix(),
	})
	if err != nil {
		return "", err
	}
	unsigned := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// call sends one SQL API request with a fresh token, retrying 429 and 5xx
// answers (fetch); every attempt after the first of a POST says it retries
// (retry=true), so Snowflake runs the statement its requestId names once,
// which makes it safe to resend (readOnly).
func (c *snowflakeClient) call(ctx context.Context, method, path string, query url.Values, body []byte) (int, []byte, error) {
	attempt := 0
	status, out, err := fetch(ctx, c.kind.http, func() (*http.Request, error) {
		token, err := c.jwt()
		if err != nil {
			return nil, err
		}
		q := url.Values{}
		maps.Copy(q, query)
		if attempt > 0 && method == http.MethodPost {
			q.Set("retry", "true")
		}
		attempt++
		target := c.base() + path
		if len(q) > 0 {
			target += "?" + q.Encode()
		}
		req, err := http.NewRequest(method, target, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Snowflake-Authorization-Token-Type", "KEYPAIR_JWT")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "helix-foundry")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		readOnly(req) // a resent statement says retry=true, and Snowflake runs it once
		return req, nil
	})
	if err != nil {
		return 0, nil, snowflakeUnreachable(err)
	}
	return status, out, nil
}

// snowflakeUnreachable words a request that got no answer.
func snowflakeUnreachable(err error) error {
	if errors.Is(err, ErrPrivateAddress) {
		return invalid("that Snowflake account's host is not on the public internet; Helix can only reach public hosts")
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return refused(err, "could not reach Snowflake; check the account identifier, then test again")
}

// snowflakeColumn is a result column as the SQL API's rowType describes it.
type snowflakeColumn struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Scale int    `json:"scale"`
}

// snowflakeAnswer is a statement's answer or one partition of its result.
type snowflakeAnswer struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Handle  string `json:"statementHandle"`
	Meta    *struct {
		RowType   []snowflakeColumn `json:"rowType"`
		Partition []struct {
			RowCount int64 `json:"rowCount"`
		} `json:"partitionInfo"`
	} `json:"resultSetMetaData"`
	Data [][]*string `json:"data"`
}

// snowflakeStatementTimeout bounds one statement, which Snowflake cancels
// past it: a full read of a large table may take a while on a small warehouse.
const snowflakeStatementTimeout = 2 * time.Hour

// snowflakePoll is the wait before the poll after attempt of a statement
// still running. Tests replace it.
var snowflakePoll = func(attempt int) time.Duration {
	return min(500*time.Millisecond<<min(attempt, 4), 5*time.Second)
}

// snowflakeBinding is one ? of a statement: a FIXED number or TEXT.
type snowflakeBinding struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

// query runs statement in the settings' warehouse, database and role, and
// calls each for every row of every partition, in order. A statement still
// running after the request's wait (202) is polled until it ends, and
// cancelled if ctx ends first.
func (c *snowflakeClient) query(ctx context.Context, statement string, bindings []snowflakeBinding, each func([]snowflakeColumn, []*string) error) error {
	request := map[string]any{
		"statement": statement, "timeout": int(snowflakeStatementTimeout.Seconds()),
		"warehouse": c.settings.Warehouse, "database": c.settings.Database,
		// Hex is the default, named so an account's own setting can't change
		// it; the tag lets the customer find Helix's queries and their cost
		// in QUERY_HISTORY.
		"parameters": map[string]string{"binary_output_format": "HEX", "query_tag": "helix-foundry"},
	}
	if c.settings.Role != "" {
		request["role"] = c.settings.Role
	}
	if len(bindings) > 0 {
		numbered := map[string]snowflakeBinding{}
		for i, b := range bindings {
			numbered[strconv.Itoa(i+1)] = b
		}
		request["bindings"] = numbered
	}
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	status, out, err := c.call(ctx, http.MethodPost, "/api/v2/statements", url.Values{"requestId": {uuid.NewString()}}, body)
	if err != nil {
		return err
	}
	answer, err := snowflakeDecode(status, out)
	handle := answer.Handle
	if err == nil && status == http.StatusAccepted {
		// A statement left running when the read stops would spend credits for nothing.
		defer func() {
			if ctx.Err() != nil {
				stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, _, _ = c.call(stop, http.MethodPost, "/api/v2/statements/"+url.PathEscape(handle)+"/cancel", nil, []byte("{}")) // best effort
			}
		}()
	}
	for attempt := 0; err == nil && status == http.StatusAccepted; attempt++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(snowflakePoll(attempt)):
		}
		if status, out, err = c.call(ctx, http.MethodGet, "/api/v2/statements/"+url.PathEscape(handle), nil, nil); err == nil {
			answer, err = snowflakeDecode(status, out)
		}
	}
	if err != nil {
		return err
	}
	if answer.Meta == nil {
		return refused(nil, "Snowflake answered without a result; test again")
	}
	columns := answer.Meta.RowType
	for i := range max(len(answer.Meta.Partition), 1) {
		if i > 0 {
			status, out, err := c.call(ctx, http.MethodGet, "/api/v2/statements/"+url.PathEscape(handle), url.Values{"partition": {strconv.Itoa(i)}}, nil)
			if err != nil {
				return err
			}
			if answer, err = snowflakeDecode(status, out); err != nil {
				return err
			}
		}
		for _, row := range answer.Data {
			if len(row) != len(columns) {
				return fmt.Errorf("snowflake partition %d: a row of %d values for %d columns", i, len(row), len(columns))
			}
			if err := each(columns, row); err != nil {
				return err
			}
		}
	}
	return nil
}

// snowflakeDecode reads a SQL API answer, wording a refusal for the
// customer: 401 is the key pair itself (an unknown user too); 400 a session
// Snowflake won't open, such as a role not granted to the user; 404 with a
// page, not JSON, an account the host doesn't have; 422 a statement
// Snowflake refused, in its own words, which name only the customer's
// objects.
func snowflakeDecode(status int, body []byte) (snowflakeAnswer, error) {
	var answer snowflakeAnswer
	decodeErr := json.Unmarshal(body, &answer)
	switch {
	case status == http.StatusUnauthorized:
		return answer, rejectedCredential("Snowflake", nil,
			"Snowflake rejected the key pair; check the account identifier, the user, and that the user's RSA_PUBLIC_KEY matches this private key")
	case status == http.StatusBadRequest && (answer.Code == "390186" || answer.Code == "390189"):
		// "Role 'X' specified in the connect string is not granted to this
		// user…": its first sentence names the role.
		said, _, _ := strings.Cut(snowflakeSays(answer, body), ". ")
		return answer, refused(nil, "Snowflake refused the role: %s; grant it to the user (GRANT ROLE … TO USER …) and check its name, or leave the role empty to use the user's default role", said)
	case status == http.StatusBadRequest:
		return answer, refused(nil, "Snowflake refused the request: %s", snowflakeSays(answer, body))
	case status == http.StatusNotFound && decodeErr != nil:
		return answer, refused(nil, "Snowflake has no account with this identifier; check the account identifier (Admin › Accounts in Snowsight)")
	case status == http.StatusForbidden:
		return answer, refused(nil, "Snowflake refused the request (%s); check the role's grants and the account's network policy", snowflakeSays(answer, body))
	case status == http.StatusUnprocessableEntity && answer.Code == "002003":
		return answer, refused(nil, "Snowflake: %s; grant the role USAGE on the database and schemas and SELECT on the tables", snowflakeSays(answer, body))
	case status == http.StatusUnprocessableEntity && answer.Code == "391920":
		// Snowflake asks for a warehouse even when the request names one
		// that doesn't exist or the role can't use.
		return answer, refused(nil, "Snowflake has no warehouse to run on: check the warehouse's name, and grant the role USAGE on it (GRANT USAGE ON WAREHOUSE … TO ROLE …)")
	case status == http.StatusUnprocessableEntity:
		return answer, refused(nil, "Snowflake refused a statement: %s", snowflakeSays(answer, body))
	case status == http.StatusTooManyRequests:
		return answer, refused(nil, "Snowflake is limiting requests; Helix will retry")
	case status != http.StatusOK && status != http.StatusAccepted:
		return answer, refused(fmt.Errorf("status %d: %s", status, snowflakeSays(answer, body)), "Snowflake failed the request; Helix will retry")
	case decodeErr != nil:
		return answer, fmt.Errorf("decode Snowflake's answer: %w", decodeErr)
	case status == http.StatusAccepted && answer.Handle == "":
		return answer, fmt.Errorf("snowflake ran the statement asynchronously but named no handle")
	}
	return answer, nil
}

// snowflakeSays is Snowflake's message, or as much of the body as reads.
func snowflakeSays(answer snowflakeAnswer, body []byte) string {
	if answer.Message != "" {
		return strings.TrimSuffix(answer.Message, ".")
	}
	return strings.TrimSpace(string(body[:min(len(body), 200)]))
}

func (k *snowflakeKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c, err := k.client(src)
	if err != nil {
		return Discovery{}, err
	}
	s := c.settings
	db := snowflakeIdentifier(s.Database)
	scope, bindings := "TABLE_SCHEMA <> 'INFORMATION_SCHEMA'", []snowflakeBinding(nil)
	if len(s.Schemas) > 0 {
		scope = "TABLE_SCHEMA IN (?" + strings.Repeat(", ?", len(s.Schemas)-1) + ")"
		for _, schema := range s.Schemas {
			bindings = append(bindings, snowflakeBinding{Type: "TEXT", Value: schema})
		}
	}
	// INFORMATION_SCHEMA lists the tables the role holds a privilege on;
	// ROW_COUNT is the table's own count, kept as it changes.
	tables := newTableSet()
	seen := map[string]bool{}
	if err := c.query(ctx, `SELECT TABLE_SCHEMA, TABLE_NAME, ROW_COUNT FROM `+db+`.INFORMATION_SCHEMA.TABLES
WHERE TABLE_TYPE = 'BASE TABLE' AND `+scope, bindings, func(_ []snowflakeColumn, row []*string) error {
		t := tables.table(deref(row[0]) + "." + deref(row[1]))
		seen[deref(row[0])] = true
		if n, err := strconv.ParseInt(deref(row[2]), 10, 64); err == nil {
			t.EstimatedRows = &n
		}
		return nil
	}); err != nil {
		return Discovery{}, err
	}
	// A NUMBER's type carries its precision and scale, NUMBER(38,0), as a
	// change read tells an integer cursor by it.
	if err := c.query(ctx, `SELECT TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, DATA_TYPE, IS_NULLABLE, NUMERIC_PRECISION, NUMERIC_SCALE
FROM `+db+`.INFORMATION_SCHEMA.COLUMNS WHERE `+scope+` ORDER BY TABLE_SCHEMA, TABLE_NAME, ORDINAL_POSITION`, bindings,
		func(_ []snowflakeColumn, row []*string) error {
			t, ok := tables.byName[deref(row[0])+"."+deref(row[1])]
			if !ok {
				return nil
			}
			typ := deref(row[3])
			if typ == "NUMBER" && row[5] != nil {
				typ += "(" + deref(row[5]) + "," + deref(row[6]) + ")"
			}
			t.Columns = append(t.Columns, Column{Name: deref(row[2]), Type: typ, Nullable: deref(row[4]) == "YES"})
			return nil
		}); err != nil {
		return Discovery{}, err
	}
	// Keys are declared, not enforced, in Snowflake: those a table has are its key.
	if err := c.query(ctx, "SHOW PRIMARY KEYS IN DATABASE "+db, nil, func(columns []snowflakeColumn, row []*string) error {
		v := snowflakeRow(columns, row)
		if t, ok := tables.byName[v["schema_name"]+"."+v["table_name"]]; ok {
			t.PrimaryKey = append(t.PrimaryKey, v["column_name"])
		}
		return nil
	}); err != nil {
		return Discovery{}, err
	}
	// SHOW lists a key's columns with their place in it (key_sequence), in
	// no promised order, so each table's keys are put in key order here.
	type keyPart struct {
		table, constraint string
		sequence          int
		column            string
		fk                ForeignKey
	}
	inKeyOrder := func(parts []keyPart) []keyPart {
		slices.SortStableFunc(parts, func(a, b keyPart) int {
			return cmp.Or(strings.Compare(a.table, b.table), strings.Compare(a.constraint, b.constraint), a.sequence-b.sequence)
		})
		return parts
	}
	var imported []keyPart
	if err := c.query(ctx, "SHOW IMPORTED KEYS IN DATABASE "+db, nil, func(columns []snowflakeColumn, row []*string) error {
		v := snowflakeRow(columns, row)
		referenced := v["pk_schema_name"] + "." + v["pk_table_name"]
		table := v["fk_schema_name"] + "." + v["fk_table_name"]
		sequence, _ := strconv.Atoi(v["key_sequence"])
		if tables.byName[table] != nil && tables.byName[referenced] != nil {
			imported = append(imported, keyPart{table: table, constraint: v["fk_name"], sequence: sequence,
				fk: ForeignKey{Constraint: v["fk_name"], Column: v["fk_column_name"], ReferencedTable: referenced, ReferencedColumn: v["pk_column_name"]}})
		}
		return nil
	}); err != nil {
		return Discovery{}, err
	}
	for _, p := range inKeyOrder(imported) {
		tables.byName[p.table].ForeignKeys = append(tables.byName[p.table].ForeignKeys, p.fk)
	}
	var unique []keyPart
	if err := c.query(ctx, "SHOW UNIQUE KEYS IN DATABASE "+db, nil, func(columns []snowflakeColumn, row []*string) error {
		v := snowflakeRow(columns, row)
		sequence, _ := strconv.Atoi(v["key_sequence"])
		unique = append(unique, keyPart{table: v["schema_name"] + "." + v["table_name"], constraint: v["constraint_name"], sequence: sequence, column: v["column_name"]})
		return nil
	}); err != nil {
		return Discovery{}, err
	}
	for _, p := range inKeyOrder(unique) {
		tables.unique(p.table, p.constraint, p.column)
	}
	for _, table := range slices.Sorted(maps.Keys(s.CursorColumns)) {
		column := s.CursorColumns[table]
		t, ok := tables.byName[table]
		if !ok {
			return Discovery{}, invalid("cursor column %s names table %s, which is not in the schemas read", column, table)
		}
		switch typ := cursorColumnType(*t, column); {
		case typ == "":
			return Discovery{}, invalid("table %s has no column %s to use as its cursor", table, column)
		case snowflakeCursorKind(typ) == "":
			return Discovery{}, invalid("cursor column %s of table %s is %s; choose a timestamp, date or integer column", column, table, typ)
		case len(t.PrimaryKey) == 0:
			// Changes merge by key, so a keyless table is read in full on
			// every sync whatever its cursor; MinInterval lifts the floor on
			// cursor columns alone, so a keyless one is refused here.
			return Discovery{}, invalid("table %s has no primary key, so its changes can't be followed: declare one (ALTER TABLE … ADD PRIMARY KEY) or remove its cursor column", table)
		}
	}
	d, err := tables.discovery(s.Tables)
	if err != nil {
		return Discovery{}, err
	}
	for _, schema := range s.Schemas {
		if !seen[schema] {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: schema, Reason: "no table the role can read; grant it USAGE on the schema and SELECT on its tables"})
		}
	}
	if !src.ForSync {
		var full []string
		for _, t := range d.Tables {
			if (len(s.Tables) == 0 || slices.Contains(s.Tables, t.Name)) && s.CursorColumns[t.Name] == "" {
				full = append(full, t.Name)
			}
		}
		switch len(full) {
		case 0:
		case 1:
			d.Warnings = append(d.Warnings, fmt.Sprintf("table %s has no cursor column, so every sync reads it in full on the warehouse, at most every %d hours: "+
				"give it a cursor column (a timestamp the application sets on every write) to read only its changes", full[0], snowflakeMinInterval/time.Hour))
		default:
			d.Warnings = append(d.Warnings, fmt.Sprintf("%d tables have no cursor column, so every sync reads them in full on the warehouse, at most every %d hours: "+
				"give the large ones a cursor column (a timestamp the application sets on every write) to read only their changes", len(full), snowflakeMinInterval/time.Hour))
		}
	}
	return d, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// snowflakeRow is a SHOW command's row by its column names.
func snowflakeRow(columns []snowflakeColumn, row []*string) map[string]string {
	v := map[string]string{}
	for i, c := range columns {
		v[c.Name] = deref(row[i])
	}
	return v
}

// snowflakeIdentifier quotes a name exactly as Snowflake reports it.
func snowflakeIdentifier(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// snowflakeTableName is SCHEMA.TABLE quoted, in the settings' database.
func snowflakeTableName(database, table string) string {
	schema, name, _ := strings.Cut(table, ".")
	return snowflakeIdentifier(database) + "." + snowflakeIdentifier(schema) + "." + snowflakeIdentifier(name)
}

// Sync reads every row of one table in one statement, its result's
// partitions in order.
func (k *snowflakeKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	c, err := k.client(src)
	if err != nil {
		return table, err
	}
	return table, c.rows(ctx, "SELECT * FROM "+snowflakeTableName(c.settings.Database, table.Name), nil, w.WriteJSON)
}

// rows runs a SELECT and writes each row as one JSON object, its columns in
// order, as snowflakeValue maps them: full and change reads both encode
// here, so a row's bytes match.
func (c *snowflakeClient) rows(ctx context.Context, statement string, bindings []snowflakeBinding, write func([]byte) error) error {
	var names []string
	return c.query(ctx, statement, bindings, func(columns []snowflakeColumn, row []*string) error {
		if names == nil {
			names = make([]string, len(columns))
			for i, col := range columns {
				names[i] = col.Name
			}
		}
		values := make([]any, len(row))
		for i, v := range row {
			var err error
			if values[i], err = snowflakeValue(columns[i], v); err != nil {
				return fmt.Errorf("column %s: %w", columns[i].Name, err)
			}
		}
		encoded, err := jsonObject(names, values)
		if err != nil {
			return err
		}
		return write(encoded)
	})
}

// snowflakeValue is the JSON value of one SQL API result value, which comes
// as a string in the jsonv2 format: NUMBER with a scale as its digits in a
// string (never a float), and without one as a JSON number of its exact
// digits; FLOAT as a number (NaN and infinities as strings); dates and
// times, which arrive as days or seconds since the epoch or midnight, in
// ISO 8601, with an offset for TIMESTAMP_TZ and in UTC for TIMESTAMP_LTZ;
// BINARY, which arrives in hex, as base64; VARIANT, OBJECT and ARRAY as the
// JSON they hold; anything else as its text.
func snowflakeValue(col snowflakeColumn, v *string) (any, error) {
	if v == nil {
		return nil, nil
	}
	s := *v
	switch strings.ToLower(col.Type) {
	case "fixed":
		if col.Scale > 0 {
			return s, nil
		}
		if !json.Valid([]byte(s)) {
			return nil, fmt.Errorf("number %q", s)
		}
		return json.Number(s), nil
	case "real":
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return s, nil
		}
		return json.Number(strconv.FormatFloat(f, 'g', -1, 64)), nil
	case "boolean":
		return strconv.ParseBool(s)
	case "date":
		days, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("date %q", s)
		}
		return time.Unix(days*86400, 0).UTC().Format(time.DateOnly), nil
	case "time":
		at, err := snowflakeSeconds(s)
		if err != nil {
			return nil, err
		}
		return at.Format("15:04:05.999999999"), nil
	case "timestamp_ntz":
		at, err := snowflakeSeconds(s)
		if err != nil {
			return nil, err
		}
		return at.Format("2006-01-02T15:04:05.999999999"), nil
	case "timestamp_ltz":
		at, err := snowflakeSeconds(s)
		if err != nil {
			return nil, err
		}
		return at.Format(time.RFC3339Nano), nil
	case "timestamp_tz":
		seconds, offset, ok := strings.Cut(s, " ")
		at, err := snowflakeSeconds(seconds)
		minutes, offErr := strconv.Atoi(offset)
		if !ok || err != nil || offErr != nil {
			return nil, fmt.Errorf("timestamp %q", s)
		}
		return at.In(time.FixedZone("", (minutes-1440)*60)).Format(time.RFC3339Nano), nil
	case "binary":
		b, err := hex.DecodeString(s)
		if err != nil {
			return nil, fmt.Errorf("binary %q", s)
		}
		return base64.StdEncoding.EncodeToString(b), nil
	case "variant", "object", "array":
		if json.Valid([]byte(s)) {
			return json.RawMessage(s), nil
		}
	}
	return s, nil
}

// snowflakeSeconds reads seconds since the epoch (or midnight) with up to
// nine decimals, exactly, as a UTC time.
func snowflakeSeconds(s string) (time.Time, error) {
	whole, fraction, _ := strings.Cut(s, ".")
	seconds, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || len(fraction) > 9 {
		return time.Time{}, fmt.Errorf("time %q", s)
	}
	nanos := 0
	if fraction != "" {
		if nanos, err = strconv.Atoi(fraction + strings.Repeat("0", 9-len(fraction))); err != nil {
			return time.Time{}, fmt.Errorf("time %q", s)
		}
	}
	if strings.HasPrefix(whole, "-") && nanos > 0 {
		nanos = -nanos
	}
	return time.Unix(seconds, int64(nanos)).UTC(), nil
}
