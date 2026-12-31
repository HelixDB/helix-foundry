package connector

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
)

// The databricks kind reads Unity Catalog tables through a Databricks SQL
// warehouse's Statement Execution API (/api/2.0/sql/statements): REST, no
// driver. It signs in as a service principal with OAuth machine-to-machine
// (its client ID and OAuth secret, exchanged at the workspace's
// /oidc/v1/token for an hour's token) or with a personal access token. The
// workspace's host and the presigned links its large results are downloaded
// from are dialed through the guard.
//
// Every statement runs on the customer's warehouse and spends its DBUs: a
// full read scans each table, so a connector that reads any table in full
// syncs at most every databricksMinInterval (MinInterval), and a table with
// a cursor column is followed by change reads (databricks_changes.go).
var (
	_ Targeted      = (*databricksKind)(nil)
	_ IntervalFloor = (*databricksKind)(nil)
	_ ChangeReader  = (*databricksKind)(nil)
)

// databricksMinInterval is the least time between two scheduled syncs of a
// connector that reads any table in full: each wakes the warehouse and
// scans the table.
const databricksMinInterval = 6 * time.Hour

// databricksMaxCatalogs bounds the catalogs one connector reads: Discover
// runs two statements per catalog.
const databricksMaxCatalogs = 10

// DatabricksSettings are a Databricks connector's settings; the OAuth secret
// or the personal access token is its secret. Names are Unity Catalog's, in
// lower case as it stores them: a schema is CATALOG.SCHEMA, a table
// CATALOG.SCHEMA.TABLE.
type DatabricksSettings struct {
	// Host is the workspace's host, such as dbc-a1b2c3d4-e5f6.cloud.databricks.com.
	Host        string `json:"host"`
	WarehouseID string `json:"warehouse_id"`
	// ClientID is the service principal's OAuth client ID (its application
	// ID), whose OAuth secret is the secret; empty, the secret is a personal
	// access token.
	ClientID string `json:"client_id,omitempty"`
	// Catalogs are read through their information_schema; at least one.
	Catalogs []string `json:"catalogs"`
	// Schemas limits the read of their catalogs to these; a catalog none
	// is chosen in is read whole.
	Schemas []string `json:"schemas,omitempty"`
	// Tables limits the sync to these; empty means every table. A metric
	// views' table (databricksMetricTables) goes by its own name.
	Tables []string `json:"tables,omitempty"`
	// CursorColumns maps a table to the column its application updates on
	// every write; a change read reads only rows past its last value.
	CursorColumns map[string]string `json:"cursor_columns,omitempty"`
}

// databricksDomains are the workspace domains of Databricks' clouds: AWS
// (and its GovCloud), Google Cloud, and Azure (and its government and China
// clouds). A secret is only ever sent to a host under one of them.
var databricksDomains = []string{
	".cloud.databricks.com", ".cloud.databricks.us", ".gcp.databricks.com",
	".azuredatabricks.net", ".databricks.azure.us", ".databricks.azure.cn",
}

// databricksHostRE is a host name of letters, digits and hyphens.
var databricksHostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// databricksWarehouseRE is a SQL warehouse's ID, as its HTTP path ends.
var databricksWarehouseRE = regexp.MustCompile(`^[A-Za-z0-9]{6,64}$`)

type databricksKind struct {
	// base replaces https://<host> in tests.
	base string
	// http sends the workspace's API calls; files downloads results from the
	// presigned links the API hands out. Both dial through the guard.
	http, files *http.Client

	mu     sync.Mutex
	tokens map[[32]byte]databricksToken
	// metrics are the metric views each sync under way described
	// (describedMetrics).
	metrics map[[sha256.Size]byte]*databricksMetrics
}

// newDatabricksKind dials the workspace and its result links through guard.
// A statement waits up to 50 seconds for its result before it is polled; a
// result chunk's download may take a while, but its first byte doesn't.
func newDatabricksKind(base string, guard Guard) *databricksKind {
	files := guard.Transport()
	files.ResponseHeaderTimeout = time.Minute
	return &databricksKind{
		tokens:  map[[32]byte]databricksToken{},
		metrics: map[[sha256.Size]byte]*databricksMetrics{},
		base:    base,
		http:    &http.Client{Transport: guard.Transport(), Timeout: 2 * time.Minute, CheckRedirect: noRedirects},
		files:   &http.Client{Transport: files, Timeout: 30 * time.Minute, CheckRedirect: noRedirects},
	}
}

func (k *databricksKind) Name() string        { return "databricks" }
func (k *databricksKind) DisplayName() string { return "Databricks" }

// Prepare checks the settings and the secret without dialing. The workspace
// may be pasted as its URL, and the warehouse as its HTTP path. Names are
// folded as Unity Catalog stores them, in lower case, a name in backticks
// as what they hold; with one catalog, a schema or table may leave it out.
func (k *databricksKind) Prepare(src Source) (json.RawMessage, error) {
	var s DatabricksSettings
	if err := json.Unmarshal(orEmpty(src.Settings), &s); err != nil {
		return nil, invalid("Databricks settings are malformed")
	}
	host, err := databricksHost(s.Host)
	if err != nil {
		return nil, err
	}
	s.Host = host
	warehouse := strings.TrimSpace(s.WarehouseID)
	if i := strings.LastIndex(warehouse, "/warehouses/"); i >= 0 {
		warehouse = strings.Trim(warehouse[i+len("/warehouses/"):], "/")
	}
	if !databricksWarehouseRE.MatchString(warehouse) {
		return nil, invalid("enter the SQL warehouse's ID, the end of its HTTP path (SQL Warehouses › the warehouse › Connection details)")
	}
	s.WarehouseID = warehouse
	if s.ClientID = strings.TrimSpace(s.ClientID); s.ClientID != "" {
		id, err := uuid.Parse(s.ClientID)
		if err != nil {
			return nil, invalid("enter the service principal's client ID, a UUID (Settings › Identity and access › Service principals)")
		}
		s.ClientID = id.String()
	}
	secret := strings.TrimSpace(src.Secret)
	switch {
	case secret == "" && s.ClientID != "":
		return nil, invalid("paste the service principal's OAuth secret")
	case secret == "":
		return nil, invalid("paste the personal access token")
	case len(secret) < 16 || strings.ContainsFunc(secret, unicode.IsSpace):
		return nil, invalid("the secret doesn't look like a Databricks OAuth secret or token; copy it again")
	}

	s.Catalogs, err = databricksNames(s.Catalogs, 1)
	if err != nil {
		return nil, err
	}
	switch {
	case len(s.Catalogs) == 0:
		return nil, invalid("enter at least one catalog to read")
	case len(s.Catalogs) > databricksMaxCatalogs:
		return nil, invalid("a connection reads at most %d catalogs", databricksMaxCatalogs)
	case slices.Contains(s.Catalogs, "hive_metastore"):
		return nil, invalid("hive_metastore has no information_schema to read; upgrade its tables to Unity Catalog, or choose a Unity Catalog catalog")
	}
	// With one catalog, a schema or table that leaves it out is in it.
	within := func(names []string, parts int) []string {
		if len(s.Catalogs) != 1 {
			return names
		}
		out := make([]string, len(names))
		for i, n := range names {
			if p, err := databricksPath(n); err == nil && len(p) == parts-1 {
				n = databricksIdent(s.Catalogs[0]) + "." + n
			}
			out[i] = n
		}
		return out
	}
	if s.Schemas, err = databricksNames(within(s.Schemas, 2), 2); err != nil {
		return nil, err
	}
	for _, schema := range s.Schemas {
		if catalog, _, _ := strings.Cut(schema, "."); !slices.Contains(s.Catalogs, catalog) {
			return nil, invalid("schema %s is in catalog %s, which is not chosen", schema, catalog)
		}
	}
	var metrics, tables []string
	for _, t := range s.Tables {
		if name := strings.ToLower(strings.TrimSpace(t)); databricksMetricTable(name) {
			metrics = append(metrics, name)
		} else {
			tables = append(tables, t)
		}
	}
	if s.Tables, err = databricksNames(within(tables, 3), 3); err != nil {
		return nil, err
	}
	for _, t := range s.Tables {
		if err := s.covers(t); err != nil {
			return nil, err
		}
	}
	slices.Sort(metrics)
	s.Tables = append(s.Tables, slices.Compact(metrics)...)
	cursors := map[string]string{}
	for _, table := range slices.Sorted(maps.Keys(s.CursorColumns)) {
		column := databricksColumnName(s.CursorColumns[table])
		if strings.TrimSpace(table) == "" || column == "" {
			continue
		}
		names, err := databricksNames(within([]string{table}, 3), 3)
		if err != nil {
			return nil, err
		}
		switch name := names[0]; {
		case len(s.Tables) > 0 && !slices.Contains(s.Tables, name):
			return nil, invalid("cursor column %s names table %s, which is not chosen", column, name)
		default:
			if err := s.covers(name); err != nil {
				return nil, err
			}
			cursors[name] = column
		}
	}
	s.CursorColumns = nil
	if len(cursors) > 0 {
		s.CursorColumns = cursors
	}
	return json.Marshal(s)
}

// covers refuses a table outside the chosen catalogs, or outside the
// chosen schemas of a catalog some are chosen in.
func (s DatabricksSettings) covers(table string) error {
	parts := strings.SplitN(table, ".", 3)
	switch schema := parts[0] + "." + parts[1]; {
	case !slices.Contains(s.Catalogs, parts[0]):
		return invalid("table %s is in catalog %s, which is not chosen", table, parts[0])
	case len(s.schemasOf(parts[0])) > 0 && !slices.Contains(s.Schemas, schema):
		return invalid("table %s is in schema %s, which is not chosen", table, schema)
	}
	return nil
}

// schemasOf is the names of catalog's chosen schemas; none reads them all.
func (s DatabricksSettings) schemasOf(catalog string) []string {
	var out []string
	for _, schema := range s.Schemas {
		if cat, name, _ := strings.Cut(schema, "."); cat == catalog {
			out = append(out, name)
		}
	}
	return out
}

// scope limits a read of catalog's information_schema, its relation named c,
// to the chosen schemas: a condition to append and its parameters.
func (s DatabricksSettings) scope(catalog string) (string, []databricksParam) {
	schemas := s.schemasOf(catalog)
	if len(schemas) == 0 {
		return "", nil
	}
	markers, params := make([]string, len(schemas)), make([]databricksParam, len(schemas))
	for i, name := range schemas {
		params[i] = databricksParam{Name: "s" + strconv.Itoa(i), Value: name}
		markers[i] = ":" + params[i].Name
	}
	return " AND c.table_schema IN (" + strings.Join(markers, ", ") + ")", params
}

// databricksHost is the workspace's host from its URL or the host alone:
// one under a Databricks domain, not the account console's.
func databricksHost(typed string) (string, error) {
	typed = strings.ToLower(strings.TrimSpace(typed))
	if typed == "" {
		return "", invalid("enter the workspace URL, such as https://dbc-a1b2c3d4-e5f6.cloud.databricks.com")
	}
	if !strings.Contains(typed, "://") {
		typed = "https://" + typed
	}
	u, err := url.Parse(typed)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" {
		return "", invalid("enter the workspace URL, such as https://dbc-a1b2c3d4-e5f6.cloud.databricks.com")
	}
	host := strings.TrimSuffix(u.Hostname(), ".")
	switch {
	case !databricksHostRE.MatchString(host) || !slices.ContainsFunc(databricksDomains, func(d string) bool { return strings.HasSuffix(host, d) }):
		return "", invalid("%s is no Databricks workspace URL: copy it from your browser's address bar in the workspace, such as "+
			"https://dbc-a1b2c3d4-e5f6.cloud.databricks.com or https://adb-1234567890123456.7.azuredatabricks.net", host)
	case strings.HasPrefix(host, "accounts."):
		return "", invalid("%s is the account console; enter the URL of the workspace whose SQL warehouse runs the reads", host)
	case u.Port() != "" && u.Port() != "443":
		return "", invalid("a Databricks workspace answers on port 443; leave the port out of its URL")
	}
	return host, nil
}

// databricksPath splits a dotted name into its parts, a part in backticks
// as what they hold (a doubled backtick one backtick), each part in lower
// case as Unity Catalog stores names. Unity Catalog names hold no period,
// slash or control character, so the parts join back unambiguously.
//
//	databricksPath("Main.Sales")         // ["main", "sales"]
//	databricksPath("`my-cat`.`a``b`.t")  // ["my-cat", "a`b", "t"]
func databricksPath(name string) ([]string, error) {
	var parts []string
	var part strings.Builder
	quoted, wasQuoted := false, false
	end := func() error {
		p := part.String()
		if !wasQuoted {
			p = strings.TrimSpace(p)
		}
		switch {
		case p == "":
			return invalid("%q has an empty name in it", name)
		case strings.ContainsAny(p, "./") || strings.ContainsFunc(p, unicode.IsControl):
			return invalid("%q: a Unity Catalog name holds no period, slash or control character", name)
		}
		parts = append(parts, strings.ToLower(p))
		part.Reset()
		wasQuoted = false
		return nil
	}
	for i := 0; i < len(name); i++ {
		switch c := name[i]; {
		case quoted && c == '`' && i+1 < len(name) && name[i+1] == '`':
			part.WriteByte('`')
			i++
		case c == '`':
			quoted = !quoted
			wasQuoted = true
		case c == '.' && !quoted:
			if err := end(); err != nil {
				return nil, err
			}
		default:
			part.WriteByte(c)
		}
	}
	if quoted {
		return nil, invalid("%q has an unclosed backtick", name)
	}
	if err := end(); err != nil {
		return nil, err
	}
	return parts, nil
}

// databricksNames folds each name of parts parts (databricksPath), joined
// by periods, without blanks or repeats, in order.
func databricksNames(names []string, parts int) ([]string, error) {
	var out []string
	for _, n := range names {
		if strings.TrimSpace(n) == "" {
			continue
		}
		p, err := databricksPath(n)
		if err != nil {
			return nil, err
		}
		if len(p) != parts {
			return nil, invalid("name %s as %s", strings.TrimSpace(n), []string{"", "CATALOG", "CATALOG.SCHEMA", "CATALOG.SCHEMA.TABLE"}[parts])
		}
		if joined := strings.Join(p, "."); !slices.Contains(out, joined) {
			out = append(out, joined)
		}
	}
	return out, nil
}

// databricksColumnName is a column as typed, trimmed, without the backticks
// around it. Columns keep their case: Databricks matches them ignoring it.
func databricksColumnName(typed string) string {
	c := strings.TrimSpace(typed)
	if len(c) >= 2 && strings.HasPrefix(c, "`") && strings.HasSuffix(c, "`") {
		c = strings.ReplaceAll(c[1:len(c)-1], "``", "`")
	}
	return c
}

// databricksIdent quotes one name in backticks.
func databricksIdent(name string) string { return "`" + strings.ReplaceAll(name, "`", "``") + "`" }

// databricksTableName is CATALOG.SCHEMA.TABLE quoted.
func databricksTableName(table string) string {
	parts := strings.SplitN(table, ".", 3)
	for i, p := range parts {
		parts[i] = databricksIdent(p)
	}
	return strings.Join(parts, ".")
}

// Hint is a token's type prefix (dapi for a personal access token, dose for
// an OAuth secret) and its last four characters.
func (k *databricksKind) Hint(secret string) string {
	secret = strings.TrimSpace(secret)
	if len(secret) >= 12 && (strings.HasPrefix(secret, "dapi") || strings.HasPrefix(secret, "dose")) {
		return secret[:4] + "…" + secret[len(secret)-4:]
	}
	return keyHint(secret, 0)
}

// Target is the workspace and who signs in to it: a secret kept for one
// workspace or service principal is never sent to another, nor a token
// used as a service principal's secret.
func (k *databricksKind) Target(settings json.RawMessage) (string, error) {
	var s DatabricksSettings
	if err := json.Unmarshal(settings, &s); err != nil {
		return "", err
	}
	return s.Host + " " + cmp.Or(s.ClientID, "token"), nil
}

// MinInterval holds a connector to one scheduled sync every
// databricksMinInterval unless it names its tables and gives each a cursor
// column, so no sync reads a table in full (but a reconcile). Discover
// refuses a cursor column on a table without a primary key, which a change
// read can't follow, so a cursor column here always names a keyed table.
// The metric views' tables scan nothing, so beside followed tables they
// don't hold the connector back; alone they don't need syncing more often.
func (k *databricksKind) MinInterval(src Source) time.Duration {
	var s DatabricksSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil || len(s.Tables) == 0 {
		return databricksMinInterval
	}
	if len(s.CursorColumns) == 0 || slices.ContainsFunc(s.Tables, func(t string) bool { return s.CursorColumns[t] == "" && !databricksMetricTable(t) }) {
		return databricksMinInterval
	}
	return 0
}

// databricksToken is a service principal's access token and when it expires.
type databricksToken struct {
	token   string
	expires time.Time
}

// databricksTokenKey names a service principal's token by its workspace,
// client ID and secret, hashed: a secret entered again is a new key, and
// the map holds no secret.
func databricksTokenKey(s DatabricksSettings, secret string) [32]byte {
	return sha256.Sum256([]byte(s.Host + "\x00" + s.ClientID + "\x00" + secret))
}

// databricksClient runs statements for one source.
type databricksClient struct {
	kind     *databricksKind
	settings DatabricksSettings
	secret   string

	mu sync.Mutex
	// inline is set once the workspace refuses EXTERNAL_LINKS results: every
	// later statement asks for its rows inline, at most 25 MiB.
	inline bool
}

func (k *databricksKind) client(src Source) (*databricksClient, error) {
	var s DatabricksSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil || s.Host == "" || s.WarehouseID == "" {
		return nil, invalid("Databricks settings are malformed; enter them again")
	}
	return &databricksClient{kind: k, settings: s, secret: strings.TrimSpace(src.Secret)}, nil
}

func (c *databricksClient) origin() string {
	if c.kind.base != "" {
		return c.kind.base
	}
	return "https://" + c.settings.Host
}

// bearer is the token to send: a personal access token as it is, else the
// service principal's token, a new one when it is about to expire or was
// refused (stale). The kind keeps each principal's token for every read of
// its connector, so a sync of many tables signs in once an hour, not once
// a table.
func (c *databricksClient) bearer(ctx context.Context, stale string) (string, error) {
	if c.settings.ClientID == "" {
		return c.secret, nil
	}
	key := databricksTokenKey(c.settings, c.secret)
	c.kind.mu.Lock()
	held := c.kind.tokens[key]
	c.kind.mu.Unlock()
	if held.token != "" && held.token != stale && time.Until(held.expires) > time.Minute {
		return held.token, nil
	}
	for _, scope := range databricksScopes {
		token, expiresIn, err := c.signIn(ctx, scope)
		if err == nil {
			held = databricksToken{token: token, expires: time.Now().Add(time.Duration(max(expiresIn, 120)) * time.Second)}
			c.kind.mu.Lock()
			// Expired tokens go as new ones come, so the map holds one per live principal.
			maps.DeleteFunc(c.kind.tokens, func(_ [32]byte, t databricksToken) bool { return time.Now().After(t.expires) })
			c.kind.tokens[key] = held
			c.kind.mu.Unlock()
			return held.token, nil
		}
		if !errors.Is(err, errDatabricksScope) {
			return "", err
		}
	}
	return "", rejectedCredential("Databricks", nil, "the service principal's OAuth secret doesn't grant the sql scope; "+
		"generate a secret with the sql scope (its default access, Read + Restricted query, is enough) or all APIs")
}

// databricksScopes are the OAuth scopes a service principal's token is
// asked for, in turn: sql:read:restricted-query first, a session that
// reads and can't write, which any secret with the sql scope (of any
// access level) or all APIs grants; then sql, for a workspace that doesn't
// know scopes that fine.
var databricksScopes = []string{"sql:read:restricted-query", "sql"}

// errDatabricksScope is a sign-in refused for the scope asked for.
var errDatabricksScope = errors.New("databricks: the secret doesn't grant the scope")

// signIn exchanges the service principal's client ID and secret for a
// token of scope, and its lifetime in seconds.
func (c *databricksClient) signIn(ctx context.Context, scope string) (string, int64, error) {
	form := url.Values{"grant_type": {"client_credentials"}, "scope": {scope}}.Encode()
	status, body, err := fetch(ctx, c.kind.http, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, c.origin()+"/oidc/v1/token", strings.NewReader(form))
		if err == nil {
			req.SetBasicAuth(c.settings.ClientID, c.secret)
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Accept", "application/json")
			req.Header.Set("User-Agent", "helix-foundry")
			readOnly(req) // a token exchange changes nothing
		}
		return req, err
	})
	if err != nil {
		return "", 0, databricksUnreachable(err, c.settings.Host)
	}
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	decodeErr := json.Unmarshal(body, &answer)
	switch {
	case status == http.StatusOK && answer.AccessToken != "":
		return answer.AccessToken, answer.ExpiresIn, nil
	case status == http.StatusOK:
		return "", 0, fmt.Errorf("databricks token: the answer holds no access token")
	// A secret without the scope: invalid_scope, or access_denied saying
	// "Scopes 'sql' are not assigned to the client".
	case answer.Error == "invalid_scope" || answer.Error == "access_denied" && strings.Contains(strings.ToLower(answer.Description), "scope"):
		return "", 0, errDatabricksScope
	case answer.Error == "invalid_client" || answer.Error == "unauthorized_client" || answer.Error == "access_denied" ||
		status == http.StatusUnauthorized:
		return "", 0, rejectedCredential("Databricks", nil, "Databricks rejected the client ID or OAuth secret; check both, and that the service principal is added to this workspace")
	case status == http.StatusNotFound && decodeErr != nil:
		return "", 0, refused(nil, "no Databricks workspace answers at %s; check the workspace URL", c.settings.Host)
	case status == http.StatusBadRequest:
		return "", 0, rejectedCredential("Databricks", nil, "Databricks refused to sign in the service principal (%s)",
			cmp.Or(strings.TrimSpace(answer.Description), cmp.Or(answer.Error, "no reason given")))
	}
	return "", 0, refused(fmt.Errorf("status %d", status), "Databricks's sign-in failed; Helix will retry")
}

// call sends one API request with the token, retrying 429 and 5xx answers
// (fetch), but a server error of a POST, which may have started the
// statement it submits: a resent one would run it twice. A token the workspace refuses is replaced once (a service
// principal's token may expire mid-read); a second refusal, or a refused
// personal access token, is a rejected credential.
func (c *databricksClient) call(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	stale := ""
	for {
		token, err := c.bearer(ctx, stale)
		if err != nil {
			return 0, nil, err
		}
		status, out, err := fetch(ctx, c.kind.http, func() (*http.Request, error) {
			var reader io.Reader
			if body != nil {
				reader = bytes.NewReader(body)
			}
			req, err := http.NewRequest(method, c.origin()+path, reader)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Accept", "application/json")
			req.Header.Set("User-Agent", "helix-foundry")
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			return req, nil
		})
		if err != nil {
			return 0, nil, databricksUnreachable(err, c.settings.Host)
		}
		if status == http.StatusUnauthorized && c.settings.ClientID != "" && stale == "" {
			stale = token
			continue
		}
		return status, out, nil
	}
}

// databricksUnreachable words a request that got no answer.
func databricksUnreachable(err error, host string) error {
	if errors.Is(err, ErrPrivateAddress) {
		return invalid("%s is not on the public internet; Helix can only reach public hosts", host)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return refused(err, "could not reach Databricks at %s; check the workspace URL, then test again", host)
}

// databricksAPIError is the API's refusal of a request: {"error_code",
// "message"}, whose error_code is a name ("NOT_FOUND") or, from the
// workspace's front door, the HTTP status as a number (403).
type databricksAPIError struct {
	Message string `json:"message"`
}

// databricksRefusal words an API call's refusal for the customer: 401 is
// the credential itself; 403 a principal the workspace won't let run the
// statement (the warehouse's Can use, the Databricks SQL access entitlement,
// a token's scopes, an IP access list); 404 without JSON no workspace at
// the host. Databricks' messages name only the customer's objects.
func databricksRefusal(status int, body []byte, token bool) error {
	var e databricksAPIError
	notJSON := json.Unmarshal(body, &e) != nil
	says := databricksSays(e.Message, body)
	warehouse := strings.Contains(strings.ToLower(e.Message), "warehouse")
	lower := strings.ToLower(says)
	switch {
	case status == http.StatusForbidden && (strings.Contains(lower, "invalid access token") || strings.Contains(lower, "token") && strings.Contains(lower, "expired")):
		// Databricks answers a bad personal access token 403 Invalid access token.
		return rejectedCredential("Databricks", nil, "Databricks rejected the token (%s); generate a new one", says)
	case status == http.StatusForbidden && strings.Contains(lower, "required scopes"):
		// "Provided access token does not have required scopes: sql".
		return rejectedCredential("Databricks", nil, "the token doesn't grant the sql scope (%s); generate one with the sql scope "+
			"(its default access, Read + Restricted query, is enough)", says)
	case status == http.StatusUnauthorized && token:
		return rejectedCredential("Databricks", nil, "Databricks rejected the personal access token; it may have expired or been revoked: generate a new one")
	case status == http.StatusUnauthorized:
		return rejectedCredential("Databricks", nil, "Databricks rejected the service principal's token; check that it is added to this workspace")
	case status == http.StatusForbidden && warehouse:
		// Databricks answers a warehouse ID it doesn't know the same way.
		return refused(nil, "Databricks refused the warehouse (%s); check the warehouse ID, and give the principal Can use on it "+
			"(SQL Warehouses › the warehouse › Permissions)", says)
	case status == http.StatusForbidden:
		return refused(nil, "Databricks refused the request (%s); give the principal the Databricks SQL access entitlement and Can use on the warehouse, "+
			"and check the workspace's IP access list", says)
	case status == http.StatusNotFound && notJSON:
		return refused(nil, "no Databricks workspace answers at this URL; check the workspace URL")
	case status == http.StatusBadRequest && warehouse:
		return refused(nil, "Databricks: %s; check the warehouse ID (SQL Warehouses › the warehouse › Connection details)", says)
	case status == http.StatusBadRequest || status == http.StatusNotFound:
		return refused(nil, "Databricks refused the request: %s", says)
	case status == http.StatusTooManyRequests:
		return refused(nil, "Databricks is limiting requests; Helix will retry")
	}
	return refused(fmt.Errorf("status %d: %s", status, says), "Databricks failed the request; Helix will retry")
}

// databricksSays is Databricks' message on one line, at most 400
// characters, or as much of the body as reads: its first line, and the
// lines after one that ends in a colon, which name its detail
// ("Insufficient privileges:\nPrincipal … does not have USE CATALOG on
// Catalog …"), up to a blank line or the statement's "== SQL ==". Other
// messages' later lines are advice for a person at a SQL prompt.
func databricksSays(message string, body []byte) string {
	s := strings.TrimSpace(message)
	if s == "" {
		s = strings.TrimSpace(string(body[:min(len(body), 200)]))
	}
	var lines []string
	for line := range strings.Lines(s) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "==") || len(lines) > 0 && !strings.HasSuffix(lines[len(lines)-1], ":") {
			break
		}
		lines = append(lines, line)
	}
	s = strings.Join(lines, " ")
	if len(s) > 400 {
		s = s[:400] + "…"
	}
	return strings.TrimSuffix(s, ".")
}

// databricksColumn is a result column as the manifest describes it.
type databricksColumn struct {
	Name     string `json:"name"`
	TypeName string `json:"type_name"`
}

// databricksLink is one chunk of an EXTERNAL_LINKS result: a presigned URL
// of the workspace's cloud storage, valid for a few minutes. It holds a
// credential, so it is never logged or put in an error.
type databricksLink struct {
	ChunkIndex int               `json:"chunk_index"`
	RowCount   int64             `json:"row_count"`
	URL        string            `json:"external_link"`
	Expiration time.Time         `json:"expiration"`
	Headers    map[string]string `json:"http_headers"`
}

// databricksChunk is one chunk of a result: its rows inline, or its link.
type databricksChunk struct {
	ChunkIndex    int              `json:"chunk_index"`
	RowCount      int64            `json:"row_count"`
	DataArray     [][]*string      `json:"data_array"`
	ExternalLinks []databricksLink `json:"external_links"`
}

// databricksStatement is a statement's status and, once it succeeded, its
// result's manifest and first chunk.
type databricksStatement struct {
	ID     string `json:"statement_id"`
	Status struct {
		State string `json:"state"`
		Error *struct {
			Code    string `json:"error_code"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"status"`
	Manifest *struct {
		Schema struct {
			Columns []databricksColumn `json:"columns"`
		} `json:"schema"`
		TotalChunkCount int   `json:"total_chunk_count"`
		TotalRowCount   int64 `json:"total_row_count"`
		Truncated       bool  `json:"truncated"`
	} `json:"manifest"`
	Result *databricksChunk `json:"result"`
}

// databricksParam is one :name marker of a statement, bound as a string.
type databricksParam struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// databricksPoll is the wait before the poll after attempt of a statement
// still pending or running, as a warehouse starts. Tests replace it.
var databricksPoll = func(attempt int) time.Duration {
	return min(500*time.Millisecond<<min(attempt, 4), 5*time.Second)
}

// databricksDisposition is how a statement's rows come back: INLINE in the
// API's answers (at most 25 MiB in all: discovery's and cursors' reads), or
// as EXTERNAL_LINKS to download chunk by chunk (a table's rows).
type databricksDisposition string

const (
	databricksInline   databricksDisposition = "INLINE"
	databricksExternal databricksDisposition = "EXTERNAL_LINKS"
)

// query runs statement on the warehouse and calls each for every row, in
// order, chunk by chunk, holding one chunk's rows at most (inline) or one
// row (a link's chunk, streamed). A statement still pending or running
// after the request's wait (a warehouse starting) is polled until it ends,
// and cancelled if ctx ends first. Every row the manifest counts is read,
// or it fails: a truncated or short result is never taken for the table.
func (c *databricksClient) query(ctx context.Context, statement string, params []databricksParam, disposition databricksDisposition,
	each func(columns []databricksColumn, row []*string) error) error {
	c.mu.Lock()
	if c.inline {
		disposition = databricksInline
	}
	c.mu.Unlock()
	request := map[string]any{
		"statement": statement, "warehouse_id": c.settings.WarehouseID, "format": "JSON_ARRAY", "disposition": disposition,
		"wait_timeout": "50s", "on_wait_timeout": "CONTINUE",
		// The tag lets the customer find Helix's statements and their cost
		// in system.query.history.
		"query_tags": []map[string]string{{"key": "helix-foundry"}},
	}
	if len(params) > 0 {
		request["parameters"] = params
	}
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	status, out, err := c.call(ctx, http.MethodPost, "/api/2.0/sql/statements", body)
	if err != nil {
		return err
	}
	if status == http.StatusBadRequest && disposition == databricksExternal && databricksNoLinks(databricksMessage(out)) {
		// The workspace was set to refuse external links: rows come inline.
		c.mu.Lock()
		c.inline = true
		c.mu.Unlock()
		return c.query(ctx, statement, params, databricksInline, each)
	}
	if status == http.StatusNotFound && databricksMessage(out) != "" {
		// A new statement names one resource, its warehouse, though Databricks
		// may only say "The resource you are trying to access was not found".
		return refused(nil, "Databricks: %s; check the warehouse ID (SQL Warehouses › the warehouse › Connection details)",
			databricksSays(databricksMessage(out), out))
	}
	if status != http.StatusOK {
		err := databricksRefusal(status, out, c.settings.ClientID == "")
		// A request refused as malformed, or for a scope the token leaves
		// out, is refused for its statement; any other 403 (a token, the
		// warehouse, an IP access list) is the connection's.
		if says := strings.ToLower(string(out)); status == http.StatusBadRequest && !strings.Contains(says, "warehouse") ||
			status == http.StatusForbidden && strings.Contains(says, "required scopes") {
			return &databricksStatementError{err}
		}
		return err
	}
	var st databricksStatement
	if err := json.Unmarshal(out, &st); err != nil {
		return fmt.Errorf("decode Databricks's answer: %w", err)
	}
	if st.ID == "" {
		return fmt.Errorf("databricks answered a statement without its id")
	}
	path := "/api/2.0/sql/statements/" + url.PathEscape(st.ID)
	done := false
	defer func() {
		// A statement left running when the read stops would spend DBUs for nothing.
		if !done && ctx.Err() != nil {
			stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _, _ = c.call(stop, http.MethodPost, path+"/cancel", []byte("{}")) // best effort
		}
	}()
	for attempt := 0; st.Status.State == "PENDING" || st.Status.State == "RUNNING"; attempt++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(databricksPoll(attempt)):
		}
		status, out, err := c.call(ctx, http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return databricksRefusal(status, out, c.settings.ClientID == "")
		}
		if err := json.Unmarshal(out, &st); err != nil {
			return fmt.Errorf("decode Databricks's answer: %w", err)
		}
	}
	done = true
	switch st.Status.State {
	case "SUCCEEDED":
	case "FAILED":
		message := ""
		if st.Status.Error != nil {
			message = st.Status.Error.Message
		}
		if disposition == databricksExternal && databricksNoLinks(message) {
			c.mu.Lock()
			c.inline = true
			c.mu.Unlock()
			return c.query(ctx, statement, params, databricksInline, each)
		}
		err := databricksFailed(message, disposition == databricksInline && c.inlineOnly())
		if databricksFinalRE.MatchString(message) {
			return &databricksStatementError{err}
		}
		return err
	case "CANCELED":
		return refused(nil, "Databricks cancelled the statement (an admin, or the warehouse's statement timeout); Helix will retry")
	default:
		return fmt.Errorf("databricks statement ended %q", st.Status.State)
	}
	m := st.Manifest
	switch {
	case m == nil:
		return refused(nil, "Databricks answered without a result; test again")
	case m.Truncated:
		return refused(nil, "Databricks cut the result short (over its 100 GiB limit of one result); give the table a cursor column so syncs read its changes")
	}
	columns := m.Schema.Columns
	var read int64
	for i := range m.TotalChunkCount {
		chunk := st.Result
		if i > 0 || chunk == nil || chunk.ChunkIndex != 0 {
			if chunk, err = c.chunk(ctx, st.ID, i); err != nil {
				return err
			}
		}
		n, err := c.chunkRows(ctx, st.ID, i, chunk, disposition, func(row []*string) error {
			if len(row) != len(columns) {
				return fmt.Errorf("databricks chunk %d: a row of %d values for %d columns", i, len(row), len(columns))
			}
			return each(columns, row)
		})
		if err != nil {
			return err
		}
		read += n
	}
	if read != m.TotalRowCount {
		return fmt.Errorf("databricks result: read %d rows of the %d it holds", read, m.TotalRowCount)
	}
	return nil
}

// databricksStatementError is a statement Databricks refused for what it
// asks, which it would refuse again: an object the principal may not read, a
// view that no longer resolves. An outage or a rate limit is never one.
type databricksStatementError struct{ err error }

func (e *databricksStatementError) Error() string { return e.err.Error() }
func (e *databricksStatementError) Unwrap() error { return e.err }

// databricksFinalRE is what a failed statement's message says when the
// statement itself was refused: an SQLSTATE of a syntax, name or access error
// (42) or of a feature the runtime lacks (0A), or, where Databricks leaves
// the SQLSTATE out, one of those errors' classes. Anything else may pass.
var databricksFinalRE = regexp.MustCompile(`SQLSTATE: ?(42|0A)|PERMISSION_DENIED|INSUFFICIENT_PERMISSIONS|(TABLE_OR_VIEW|SCHEMA|CATALOG)_NOT_FOUND|PARSE_SYNTAX_ERROR`)

// inlineOnly reports whether the workspace refused external links.
func (c *databricksClient) inlineOnly() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inline
}

// databricksNoLinks is a refusal of the EXTERNAL_LINKS disposition, which
// an admin can have Databricks turn off for a workspace.
func databricksNoLinks(message string) bool {
	m := strings.ToLower(message)
	return strings.Contains(m, "external_links") || strings.Contains(m, "external links")
}

// databricksMessage is an API refusal's message.
func databricksMessage(body []byte) string {
	var e databricksAPIError
	_ = json.Unmarshal(body, &e)
	return e.Message
}

// databricksFailed words a statement Databricks ran and failed, in its own
// words (which name only the customer's objects), with what to do about
// its error class.
func databricksFailed(message string, inlineOnly bool) error {
	says := databricksSays(message, nil)
	switch {
	case strings.Contains(message, "INSUFFICIENT_PERMISSIONS") || strings.Contains(message, "PERMISSION_DENIED"):
		return refused(nil, "Databricks: %s; grant the principal USE CATALOG on the catalog, USE SCHEMA on its schemas and SELECT on the tables", says)
	case strings.Contains(message, "NO_SUCH_CATALOG") || strings.Contains(message, "CATALOG_NOT_FOUND") ||
		// A catalog that doesn't exist, or the principal can't see, has no
		// information_schema to read.
		strings.Contains(message, "TABLE_OR_VIEW_NOT_FOUND") && strings.Contains(message, "`information_schema`"):
		return refused(nil, "Databricks: %s; check the catalog's name (Catalog in the workspace's sidebar), and grant the principal USE CATALOG on it", says)
	case strings.Contains(message, "SCHEMA_NOT_FOUND") || strings.Contains(message, "TABLE_OR_VIEW_NOT_FOUND"):
		return refused(nil, "Databricks: %s; check the name, and grant the principal USE SCHEMA on the schema and SELECT on the table", says)
	case inlineOnly:
		return refused(nil, "Databricks refused a statement: %s; this workspace doesn't allow EXTERNAL_LINKS results, so a result is at most 25 MiB: "+
			"ask Databricks support to allow them, or give large tables a cursor column", says)
	}
	return refused(nil, "Databricks refused a statement: %s", says)
}

// chunk reads chunk i of a statement's result: its rows, or a fresh link to them.
func (c *databricksClient) chunk(ctx context.Context, id string, i int) (*databricksChunk, error) {
	status, out, err := c.call(ctx, http.MethodGet, "/api/2.0/sql/statements/"+url.PathEscape(id)+"/result/chunks/"+strconv.Itoa(i), nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, databricksRefusal(status, out, c.settings.ClientID == "")
	}
	var chunk databricksChunk
	if err := json.Unmarshal(out, &chunk); err != nil {
		return nil, fmt.Errorf("decode Databricks's chunk %d: %w", i, err)
	}
	return &chunk, nil
}

// databricksDownloadTries bounds the downloads of one chunk's link: a link
// that expired or failed before its first row is fetched again.
const databricksDownloadTries = 3

// chunkRows calls each for chunk i's rows and returns how many it read,
// which must be the chunk's own count.
func (c *databricksClient) chunkRows(ctx context.Context, id string, i int, chunk *databricksChunk, disposition databricksDisposition,
	each func([]*string) error) (int64, error) {
	if disposition == databricksInline {
		for _, row := range chunk.DataArray {
			if err := each(row); err != nil {
				return 0, err
			}
		}
		if n := int64(len(chunk.DataArray)); n != chunk.RowCount && chunk.RowCount != 0 {
			return 0, fmt.Errorf("databricks chunk %d: %d rows of the %d it counts", i, n, chunk.RowCount)
		}
		return int64(len(chunk.DataArray)), nil
	}
	for try := 0; ; try++ {
		link, ok := databricksLinkOf(chunk, i)
		if !ok || time.Until(link.Expiration) < 30*time.Second && !link.Expiration.IsZero() {
			// The first answer's links may be for other chunks, or old.
			var err error
			if chunk, err = c.chunk(ctx, id, i); err != nil {
				return 0, err
			}
			if link, ok = databricksLinkOf(chunk, i); !ok {
				return 0, fmt.Errorf("databricks chunk %d came without its link", i)
			}
		}
		n, started, err := c.download(ctx, link, each)
		switch {
		case err == nil && link.RowCount != 0 && n != link.RowCount:
			return 0, fmt.Errorf("databricks chunk %d: %d rows of the %d it counts", i, n, link.RowCount)
		case err == nil:
			return n, nil
		case started || try+1 >= databricksDownloadTries || ctx.Err() != nil:
			// Rows already written can't be taken back: the read fails, and
			// the sync's retry reads the table again.
			return 0, err
		}
		chunk = nil // fetch a fresh link
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(retryBackoff(try, "")):
		}
	}
}

// databricksLinkOf is chunk i's link among a chunk answer's.
func databricksLinkOf(chunk *databricksChunk, i int) (databricksLink, bool) {
	if chunk == nil {
		return databricksLink{}, false
	}
	for _, l := range chunk.ExternalLinks {
		if l.ChunkIndex == i && l.URL != "" {
			return l, true
		}
	}
	return databricksLink{}, false
}

// download streams one link's chunk, a JSON array of rows, row by row,
// with the headers the API named and never the workspace's token. started
// says whether any row was handed on. Its errors never hold the link.
func (c *databricksClient) download(ctx context.Context, link databricksLink, each func([]*string) error) (n int64, started bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link.URL, nil)
	if err != nil {
		return 0, false, errors.New("databricks gave a result link that isn't a URL")
	}
	for k, v := range link.Headers {
		req.Header.Set(k, v)
	}
	res, err := c.kind.files.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err // the link carries a credential
		}
		if errors.Is(err, ErrPrivateAddress) {
			return 0, false, refused(nil, "the result's storage is not on the public internet; Helix can only reach public hosts")
		}
		if ctx.Err() != nil {
			return 0, false, ctx.Err()
		}
		return 0, false, refused(err, "could not download a result from the workspace's cloud storage; check that the storage accepts requests from Helix")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
		return 0, false, refused(nil, "the workspace's cloud storage refused a result download (HTTP %d); check that the storage accepts requests from Helix", res.StatusCode)
	}
	dec := json.NewDecoder(res.Body)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return 0, false, fmt.Errorf("databricks result chunk is not a JSON array")
	}
	for dec.More() {
		var row []*string
		if err := dec.Decode(&row); err != nil {
			return n, n > 0, fmt.Errorf("decode a Databricks result row: %w", err)
		}
		if err := each(row); err != nil {
			return n, true, err
		}
		n++
	}
	if _, err := dec.Token(); err != nil {
		return n, n > 0, fmt.Errorf("databricks result chunk ends early: %w", err)
	}
	return n, n > 0, nil
}

// databricksEncoding is how a column is selected and its value written.
type databricksEncoding int

const (
	dbxText      databricksEncoding = iota // its text
	dbxInteger                             // a JSON number of its exact digits
	dbxDecimal                             // a DECIMAL with a scale: its digits in a string, never a float
	dbxFloat                               // a JSON number; NaN and the infinities as strings
	dbxBoolean                             // true or false
	dbxInstant                             // a TIMESTAMP, read as unix_micros: ISO 8601 in UTC
	dbxWallclock                           // a TIMESTAMP_NTZ: ISO 8601 without an offset
	dbxBinary                              // base64
	dbxJSON                                // an ARRAY, MAP, STRUCT or VARIANT: the JSON to_json makes of it
)

// databricksDecimalRE is a DECIMAL's type with its precision and scale.
var databricksDecimalRE = regexp.MustCompile(`^(?:DECIMAL|DEC|NUMERIC)\(\s*(\d+)\s*,\s*(\d+)\s*\)$`)

// databricksEncodingOf is how a column of type typ (information_schema's
// full_data_type, in upper case) is read. A type the kind doesn't know is
// read as its text.
func databricksEncodingOf(typ string) databricksEncoding {
	base, _, _ := strings.Cut(typ, "(")
	base, _, _ = strings.Cut(base, "<")
	switch strings.TrimSpace(base) {
	case "BOOLEAN":
		return dbxBoolean
	case "TINYINT", "BYTE", "SMALLINT", "SHORT", "INT", "INTEGER", "BIGINT", "LONG":
		return dbxInteger
	case "FLOAT", "REAL", "DOUBLE":
		return dbxFloat
	case "DECIMAL", "DEC", "NUMERIC":
		// DECIMAL alone is DECIMAL(10,0).
		if m := databricksDecimalRE.FindStringSubmatch(typ); m != nil && m[2] != "0" {
			return dbxDecimal
		}
		return dbxInteger
	case "TIMESTAMP", "TIMESTAMP_LTZ":
		return dbxInstant
	case "TIMESTAMP_NTZ":
		return dbxWallclock
	case "BINARY":
		return dbxBinary
	case "ARRAY", "MAP", "STRUCT", "VARIANT", "OBJECT":
		return dbxJSON
	}
	return dbxText
}

// databricksWallclockFormat is how a TIMESTAMP_NTZ is selected (Spark's
// pattern) and read (Go's).
const (
	databricksWallclockPattern = "yyyy-MM-dd HH:mm:ss.SSSSSS"
	databricksWallclockLayout  = "2006-01-02 15:04:05.000000"
)

// databricksSelect is a SELECT of table's columns, each as its encoding
// reads it and named as it is: a type whose text Databricks renders in a
// session's own way (a timestamp in the session's time zone, binary,
// nested values) is selected as an exact form of it instead.
func databricksSelect(table Table) (string, error) {
	if len(table.Columns) == 0 {
		return "", fmt.Errorf("table %s has no columns to read", table.Name)
	}
	exprs := make([]string, len(table.Columns))
	for i, col := range table.Columns {
		c := databricksIdent(col.Name)
		switch databricksEncodingOf(col.Type) {
		case dbxInstant:
			c = "unix_micros(" + c + ")"
		case dbxWallclock:
			c = "date_format(" + c + ", '" + databricksWallclockPattern + "')"
		case dbxBinary:
			c = "base64(" + c + ")"
		case dbxJSON:
			c = "to_json(" + c + ")"
		}
		exprs[i] = c + " AS " + databricksIdent(col.Name)
	}
	return "SELECT " + strings.Join(exprs, ", ") + " FROM " + databricksTableName(table.Name), nil
}

// databricksValue is the JSON value of one value of a column read by
// databricksSelect, which the API sends as a string or null.
func databricksValue(col Column, v *string) (any, error) {
	if v == nil {
		return nil, nil
	}
	s := *v
	switch databricksEncodingOf(col.Type) {
	case dbxInteger:
		if !databricksIntegerRE.MatchString(s) {
			return nil, fmt.Errorf("integer %q", s)
		}
		return json.Number(s), nil
	case dbxFloat:
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, fmt.Errorf("number %q", s)
		}
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return s, nil
		}
		return json.Number(strconv.FormatFloat(f, 'g', -1, 64)), nil
	case dbxBoolean:
		return strconv.ParseBool(s)
	case dbxInstant:
		micros, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("timestamp %q", s)
		}
		return time.UnixMicro(micros).UTC().Format(time.RFC3339Nano), nil
	case dbxWallclock:
		at, err := time.Parse(databricksWallclockLayout, s)
		if err != nil {
			return nil, fmt.Errorf("timestamp %q", s)
		}
		return at.Format("2006-01-02T15:04:05.999999999"), nil
	case dbxJSON:
		if json.Valid([]byte(s)) {
			return json.RawMessage(s), nil
		}
	}
	return s, nil
}

// databricksIntegerRE is an integer as Databricks prints one.
var databricksIntegerRE = regexp.MustCompile(`^-?\d+$`)

// databricksTableTypes are the information_schema table types a SELECT
// reads. A METRIC_VIEW isn't one: its measures have no value until a query
// groups them, so only its definition is read (databricks_metrics.go).
const databricksTableTypes = "'MANAGED', 'EXTERNAL', 'VIEW', 'MATERIALIZED_VIEW', 'STREAMING_TABLE', 'FOREIGN', 'MANAGED_SHALLOW_CLONE', 'EXTERNAL_SHALLOW_CLONE'"

// Discover lists the tables of the chosen catalogs (and schemas) the
// principal may read, from each catalog's information_schema, which lists
// only what it holds a privilege on: their columns, in order, and their
// declared primary and foreign keys (informational in Unity Catalog).
func (k *databricksKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c, err := k.client(src)
	if err != nil {
		return Discovery{}, err
	}
	s := c.settings
	tables := newTableSet()
	seenSchemas, seenCatalogs := map[string]bool{}, map[string]bool{}
	for _, catalog := range s.Catalogs {
		scope, params := s.scope(catalog)
		schema := databricksIdent(catalog) + ".information_schema"
		if err := c.query(ctx, `SELECT c.table_schema, c.table_name, c.column_name, c.full_data_type, c.is_nullable
FROM `+schema+`.columns c JOIN `+schema+`.tables t
  ON t.table_catalog = c.table_catalog AND t.table_schema = c.table_schema AND t.table_name = c.table_name
WHERE c.table_schema <> 'information_schema' AND t.table_type IN (`+databricksTableTypes+`)`+scope+`
ORDER BY c.table_schema, c.table_name, c.ordinal_position`, params, databricksInline, func(_ []databricksColumn, row []*string) error {
			t := tables.table(catalog + "." + deref(row[0]) + "." + deref(row[1]))
			seenSchemas[catalog+"."+deref(row[0])], seenCatalogs[catalog] = true, true
			t.Columns = append(t.Columns, Column{Name: deref(row[2]), Type: strings.ToUpper(deref(row[3])), Nullable: deref(row[4]) == "YES"})
			return nil
		}); err != nil {
			return Discovery{}, err
		}
		// A foreign key's columns pair with its parent key's by position;
		// a parent in another catalog is in that catalog's schema, and left out.
		if err := c.query(ctx, `SELECT 'P', k.table_schema, k.table_name, k.column_name, k.ordinal_position, NULL, NULL, NULL, NULL
FROM `+schema+`.table_constraints tc JOIN `+schema+`.key_column_usage k
  ON k.constraint_catalog = tc.constraint_catalog AND k.constraint_schema = tc.constraint_schema AND k.constraint_name = tc.constraint_name
WHERE tc.constraint_type = 'PRIMARY KEY'
UNION ALL
SELECT 'F', k.table_schema, k.table_name, k.column_name, k.ordinal_position, p.table_catalog, p.table_schema, p.table_name, p.column_name
FROM `+schema+`.referential_constraints r JOIN `+schema+`.key_column_usage k
  ON k.constraint_catalog = r.constraint_catalog AND k.constraint_schema = r.constraint_schema AND k.constraint_name = r.constraint_name
JOIN `+schema+`.key_column_usage p
  ON p.constraint_catalog = r.unique_constraint_catalog AND p.constraint_schema = r.unique_constraint_schema
  AND p.constraint_name = r.unique_constraint_name AND p.ordinal_position = k.position_in_unique_constraint
ORDER BY 1, 2, 3, 5`, nil, databricksInline, func(_ []databricksColumn, row []*string) error {
			t, ok := tables.byName[catalog+"."+deref(row[1])+"."+deref(row[2])]
			if !ok {
				return nil
			}
			if deref(row[0]) == "P" {
				t.PrimaryKey = append(t.PrimaryKey, deref(row[3]))
				return nil
			}
			if referenced := deref(row[5]) + "." + deref(row[6]) + "." + deref(row[7]); tables.byName[referenced] != nil {
				t.ForeignKeys = append(t.ForeignKeys, ForeignKey{Column: deref(row[3]), ReferencedTable: referenced, ReferencedColumn: deref(row[8])})
			}
			return nil
		}); err != nil {
			return Discovery{}, err
		}
	}
	for _, table := range slices.Sorted(maps.Keys(s.CursorColumns)) {
		column := s.CursorColumns[table]
		t, ok := tables.byName[table]
		if !ok {
			return Discovery{}, invalid("cursor column %s names table %s, which is not in the catalogs and schemas read, or the principal can't read it", column, table)
		}
		col, found := databricksColumnOf(*t, column)
		switch {
		case !found:
			return Discovery{}, invalid("table %s has no column %s to use as its cursor", table, column)
		case databricksCursorKindOf(col.Type) == "":
			return Discovery{}, invalid("cursor column %s of table %s is %s; choose a timestamp, date or integer column", column, table, col.Type)
		case len(t.PrimaryKey) == 0:
			// Changes merge by key, so a keyless table is read in full on
			// every sync whatever its cursor; MinInterval lifts the floor on
			// cursor columns alone, so a keyless one is refused here.
			return Discovery{}, invalid("table %s has no primary key, so its changes can't be followed: declare one "+
				"(ALTER TABLE … ADD CONSTRAINT … PRIMARY KEY, on NOT NULL columns) or remove its cursor column", table)
		}
	}
	d, err := tables.discovery(slices.DeleteFunc(slices.Clone(s.Tables), databricksMetricTable))
	if err != nil {
		return Discovery{}, err
	}
	// A sync that reads none of the metric views' tables doesn't look for any.
	if chosen := slices.ContainsFunc(s.Tables, databricksMetricTable); chosen || len(s.Tables) == 0 || !src.ForSync {
		if src.ForSync {
			k.forgetMetrics(src)
		}
		views, err := c.metricViews(ctx)
		if err != nil {
			return Discovery{}, err
		}
		for _, v := range views {
			catalog, rest, _ := strings.Cut(v.name, ".")
			schema, _, _ := strings.Cut(rest, ".")
			seenSchemas[catalog+"."+schema], seenCatalogs[catalog] = true, true
		}
		// Chosen tables stay listed, empty, once the last metric view goes.
		if len(views) > 0 || chosen {
			d.Tables = append(d.Tables, databricksMetricTables...)
		}
		if len(views) > 0 && !src.ForSync {
			// A test says so when a definition can't be read; one stands for
			// all, and never keeps the other tables from connecting.
			v := views[0]
			if err := c.describe(ctx, v); err != nil {
				why, alone := oneTables(ctx, err)
				if !alone {
					return Discovery{}, err
				}
				v.problem = why
			}
			if v.problem != "" {
				d.Warnings = append(d.Warnings, fmt.Sprintf("Helix couldn't read the definition of metric view %s: %s", v.name, v.problem))
			}
		}
	}
	for _, schema := range s.Schemas {
		if !seenSchemas[schema] {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: schema, Reason: "no table the principal can read; grant it USE SCHEMA on the schema and SELECT on its tables"})
		}
	}
	for _, catalog := range s.Catalogs {
		if len(s.schemasOf(catalog)) == 0 && !seenCatalogs[catalog] {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: catalog, Reason: "no table the principal can read; grant it USE CATALOG, USE SCHEMA and SELECT"})
		}
	}
	if !src.ForSync {
		var full []string
		for _, t := range d.Tables {
			if (len(s.Tables) == 0 || slices.Contains(s.Tables, t.Name)) && s.CursorColumns[t.Name] == "" && !databricksMetricTable(t.Name) {
				full = append(full, t.Name)
			}
		}
		if len(full) > 0 {
			d.Warnings = append(d.Warnings, fmt.Sprintf("%d tables have no cursor column, so every sync reads them in full on the warehouse, at most every %s: "+
				"give the large ones a cursor column (a timestamp the application sets on every write) to read only their changes", len(full), databricksMinInterval))
		}
	}
	return d, nil
}

// databricksColumnOf is table's column named name, matched ignoring case
// as Databricks matches columns.
func databricksColumnOf(t Table, name string) (Column, bool) {
	i := slices.IndexFunc(t.Columns, func(c Column) bool { return strings.EqualFold(c.Name, name) })
	if i < 0 {
		return Column{}, false
	}
	return t.Columns[i], true
}

// Sync reads every row of one table in one statement, its result's chunks
// downloaded in order; a metric views' table comes from their definitions.
func (k *databricksKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	if databricksMetricTable(table.Name) {
		// The connection's own tables never wait on a metric view.
		return table, tableAlone(ctx, table.Name, k.syncMetrics(ctx, src, table.Name, w))
	}
	c, err := k.client(src)
	if err != nil {
		return table, err
	}
	statement, err := databricksSelect(table)
	if err != nil {
		return table, err
	}
	return table, c.rows(ctx, table, statement, nil, w.WriteJSON)
}

// rows runs a SELECT of databricksSelect and writes each row as one JSON
// object, table's columns in order, as databricksValue maps them: full and
// change reads both encode here, so a row's bytes match.
func (c *databricksClient) rows(ctx context.Context, table Table, statement string, params []databricksParam, write func([]byte) error) error {
	names := make([]string, len(table.Columns))
	for i, col := range table.Columns {
		names[i] = col.Name
	}
	return c.query(ctx, statement, params, databricksExternal, func(columns []databricksColumn, row []*string) error {
		if len(row) != len(names) {
			return fmt.Errorf("table %s: a row of %d values for %d columns", table.Name, len(row), len(names))
		}
		values := make([]any, len(row))
		for i, v := range row {
			var err error
			if values[i], err = databricksValue(table.Columns[i], v); err != nil {
				return fmt.Errorf("column %s: %w", names[i], err)
			}
		}
		encoded, err := jsonObject(names, values)
		if err != nil {
			return err
		}
		return write(encoded)
	})
}
