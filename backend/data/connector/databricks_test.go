package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The fake workspace's credentials: a personal access token, and a
// service principal's client ID and OAuth secret.
const (
	dbxToken    = "dapi-fake-test-token-0000"
	dbxClientID = "6f1c2b0e-8d3a-4c5e-9f00-0123456789ab"
	dbxSecret   = "dose0123456789abcdef0123456789abcdef"
)

// dbxTable is a table of the fake workspace: its columns as
// information_schema describes them, and its rows as the kind's SELECT
// projects them (timestamps as unix_micros, binary as base64, nested
// values as to_json, NTZ times by its pattern).
type dbxTable struct {
	tableType string
	columns   []dbxColumn
	rows      [][]*string
	key       []string
	// cursor reads a row's cursor value for a change read's WHERE: an
	// integer, or microseconds since the epoch.
	cursor func(row []*string) int64
	// described is a metric view's DESCRIBE … AS JSON.
	described string
}

type dbxColumn struct{ name, typ string }

// dbxFake is a workspace's Statement Execution API and its cloud storage:
// it checks each request's bearer, signs in the service principal, runs the
// statements the kind sends over its tables, and answers inline or with
// links to its storage, in chunks, asynchronously, or with errors.
type dbxFake struct {
	t      *testing.T
	tables map[string]*dbxTable // by CATALOG.SCHEMA.TABLE
	fks    [][]string           // fk catalog.schema.table, column, pk catalog.schema.table, column
	// chunk is the rows of each chunk; 0 is all in one.
	chunk int
	// pending answers each statement PENDING for that many polls first.
	pending int
	// noLinks refuses EXTERNAL_LINKS as a workspace that turned them off.
	noLinks bool
	// expired hands out links that have expired; brokenLink answers each
	// link's first download 403; cutLink ends a chunk mid-array.
	expired, brokenLink, cutLink bool
	// truncated and shortCount make a result's manifest lie.
	truncated, shortCount bool
	// fail fails statements that contain its key with its message.
	fail map[string]string
	// refuse answers the request of a statement that contains its key with
	// its status and body.
	refuse map[string]dbxRefusal
	// status, with body, answers every statements request.
	status int
	body   string
	// tokenError answers the token endpoint with this OAuth error.
	tokenError string
	// grants is the scopes the secret grants, as Databricks answers a
	// token request for another: nil grants sql:read:restricted-query and
	// sql. scopes records each token request's scope.
	grants []string
	scopes []string
	// expireTokens refuses the next n service principal tokens with 401.
	expireTokens int

	mu         sync.Mutex
	storage    string
	statements []string
	bodies     []map[string]any
	requests   []string
	results    map[string]*dbxResult
	tokens     int
	downloads  int
	cancelled  []string
}

type dbxRefusal struct {
	status int
	body   string
}

type dbxResult struct {
	columns []map[string]any
	chunks  [][][]*string
	polls   int
	inline  bool
}

func newDbxFake(t *testing.T) *dbxFake {
	return &dbxFake{t: t, tables: map[string]*dbxTable{}, results: map[string]*dbxResult{}, fail: map[string]string{}}
}

func (f *dbxFake) serve() string {
	storage := httptest.NewServer(http.HandlerFunc(f.download))
	f.t.Cleanup(storage.Close)
	f.storage = storage.URL
	server := httptest.NewServer(http.HandlerFunc(f.handle))
	f.t.Cleanup(server.Close)
	return server.URL
}

func (f *dbxFake) reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *dbxFake) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	if r.URL.Path == "/oidc/v1/token" {
		id, secret, ok := r.BasicAuth()
		_ = r.ParseForm()
		grants := f.grants
		if grants == nil {
			grants = []string{"sql:read:restricted-query", "sql"}
		}
		switch {
		case f.tokenError != "":
			f.reply(w, http.StatusUnauthorized, map[string]string{"error": f.tokenError, "error_description": "Client authentication failed"})
		case !ok || id != dbxClientID || secret != dbxSecret:
			f.reply(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client", "error_description": "Client authentication failed"})
		case r.Form.Get("grant_type") != "client_credentials":
			f.reply(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		case !slices.Contains(grants, r.Form.Get("scope")):
			f.scopes = append(f.scopes, r.Form.Get("scope"))
			f.reply(w, http.StatusBadRequest, map[string]string{"error": "access_denied", "request_id": "r-1",
				"error_description": fmt.Sprintf("Scopes '%s' are not assigned to the client %s", r.Form.Get("scope"), id)})
		default:
			f.scopes = append(f.scopes, r.Form.Get("scope"))
			f.tokens++
			f.reply(w, http.StatusOK, map[string]any{"access_token": fmt.Sprintf("sp-token-%d", f.tokens), "token_type": "Bearer", "expires_in": 3600})
		}
		return
	}
	switch bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); {
	case strings.HasPrefix(bearer, "sp-token-") && f.expireTokens > 0:
		f.expireTokens--
		f.reply(w, http.StatusUnauthorized, map[string]string{"error_code": "UNAUTHENTICATED", "message": "Token expired"})
		return
	case bearer != dbxToken && !strings.HasPrefix(bearer, "sp-token-"):
		f.reply(w, http.StatusUnauthorized, map[string]string{"error_code": "UNAUTHENTICATED", "message": "Credential was not sent or was of an unsupported type"})
		return
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(f.body))
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/2.0/sql/statements")
	switch {
	case r.Method == http.MethodPost && path == "":
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			f.reply(w, http.StatusBadRequest, map[string]string{"error_code": "MALFORMED_REQUEST", "message": err.Error()})
			return
		}
		f.bodies = append(f.bodies, body)
		if body["warehouse_id"] != "abcdef0123456789" {
			f.reply(w, http.StatusNotFound, map[string]string{"error_code": "RESOURCE_DOES_NOT_EXIST", "message": "No SQL warehouse with ID " + fmt.Sprint(body["warehouse_id"])})
			return
		}
		if body["format"] != "JSON_ARRAY" || body["wait_timeout"] != "50s" {
			f.t.Errorf("statement request %v", body)
		}
		inline := body["disposition"] == "INLINE"
		if !inline && f.noLinks {
			f.reply(w, http.StatusBadRequest, map[string]string{"error_code": "INVALID_PARAMETER_VALUE",
				"message": "EXTERNAL_LINKS disposition is disabled for this workspace"})
			return
		}
		statement, _ := body["statement"].(string)
		f.statements = append(f.statements, statement)
		params := map[string]string{}
		if list, ok := body["parameters"].([]any); ok {
			for _, p := range list {
				m := p.(map[string]any)
				params[m["name"].(string)] = m["value"].(string)
			}
		}
		id := fmt.Sprintf("01ef-%d", len(f.statements))
		for key, message := range f.fail {
			if strings.Contains(statement, key) {
				f.reply(w, http.StatusOK, map[string]any{"statement_id": id, "status": map[string]any{"state": "FAILED",
					"error": map[string]string{"error_code": "BAD_REQUEST", "message": message}}})
				return
			}
		}
		for key, refusal := range f.refuse {
			if strings.Contains(statement, key) {
				w.WriteHeader(refusal.status)
				_, _ = w.Write([]byte(refusal.body))
				return
			}
		}
		columns, rows := f.run(statement, params)
		res := &dbxResult{columns: columns, inline: inline, polls: f.pending}
		size := f.chunk
		if size == 0 {
			size = max(len(rows), 1)
		}
		for i := 0; i < len(rows); i += size {
			res.chunks = append(res.chunks, rows[i:min(i+size, len(rows))])
		}
		f.results[id] = res
		f.reply(w, http.StatusOK, f.statement(id))
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/cancel"):
		f.cancelled = append(f.cancelled, strings.TrimSuffix(strings.TrimPrefix(path, "/"), "/cancel"))
		f.reply(w, http.StatusOK, map[string]any{})
	case r.Method == http.MethodGet && strings.Contains(path, "/result/chunks/"):
		id, index, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/result/chunks/")
		i, _ := strconv.Atoi(index)
		f.reply(w, http.StatusOK, f.chunkJSON(id, i))
	case r.Method == http.MethodGet:
		id := strings.TrimPrefix(path, "/")
		if f.results[id] == nil {
			f.reply(w, http.StatusNotFound, map[string]string{"error_code": "RESOURCE_DOES_NOT_EXIST", "message": "no statement " + id})
			return
		}
		f.reply(w, http.StatusOK, f.statement(id))
	default:
		f.reply(w, http.StatusNotFound, map[string]string{"error_code": "ENDPOINT_NOT_FOUND", "message": "unexpected " + r.URL.Path})
	}
}

// statement is a statement's answer: PENDING while it has polls left, else
// its manifest and first chunk.
func (f *dbxFake) statement(id string) map[string]any {
	res := f.results[id]
	if res.polls > 0 {
		res.polls--
		return map[string]any{"statement_id": id, "status": map[string]any{"state": "PENDING"}}
	}
	total := 0
	var chunks []map[string]any
	for i, c := range res.chunks {
		chunks = append(chunks, map[string]any{"chunk_index": i, "row_offset": total, "row_count": len(c)})
		total += len(c)
	}
	if f.shortCount {
		total++
	}
	answer := map[string]any{"statement_id": id, "status": map[string]any{"state": "SUCCEEDED"},
		"manifest": map[string]any{"format": "JSON_ARRAY", "schema": map[string]any{"column_count": len(res.columns), "columns": res.columns},
			"total_chunk_count": len(res.chunks), "chunks": chunks, "total_row_count": total, "truncated": f.truncated}}
	if len(res.chunks) > 0 {
		answer["result"] = f.chunkJSON(id, 0)
	}
	return answer
}

func (f *dbxFake) chunkJSON(id string, i int) map[string]any {
	res := f.results[id]
	chunk := map[string]any{"chunk_index": i, "row_count": len(res.chunks[i])}
	if i+1 < len(res.chunks) {
		chunk["next_chunk_index"] = i + 1
		chunk["next_chunk_internal_link"] = fmt.Sprintf("/api/2.0/sql/statements/%s/result/chunks/%d", id, i+1)
	}
	if res.inline {
		chunk["data_array"] = res.chunks[i]
		return chunk
	}
	expires := time.Now().Add(15 * time.Minute)
	if f.expired {
		f.expired = false // the chunk endpoint's fresh link works
		expires = time.Now().Add(-time.Minute)
	}
	chunk["external_links"] = []map[string]any{{"chunk_index": i, "row_count": len(res.chunks[i]),
		"external_link": fmt.Sprintf("%s/results/%s/%d?X-Amz-Signature=secret-signature", f.storage, id, i),
		"expiration":    expires.UTC().Format(time.RFC3339), "http_headers": map[string]string{"x-amz-server-side-encryption-customer-algorithm": "AES256"}}}
	return chunk
}

// download is the workspace's cloud storage: it answers a presigned link
// that carries no Authorization header but the headers the API named.
func (f *dbxFake) download(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.downloads++
	if r.Header.Get("Authorization") != "" {
		f.t.Errorf("a result download sent the workspace's Authorization")
	}
	if r.Header.Get("x-amz-server-side-encryption-customer-algorithm") != "AES256" || r.URL.Query().Get("X-Amz-Signature") == "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if f.brokenLink {
		f.brokenLink = false
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<Error><Code>AccessDenied</Code><Message>Request has expired</Message></Error>"))
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/results/")
	id, index, _ := strings.Cut(rest, "/")
	i, err := strconv.Atoi(index)
	if !ok || err != nil || f.results[id] == nil || i >= len(f.results[id].chunks) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	body, _ := json.Marshal(f.results[id].chunks[i])
	if f.cutLink {
		body = body[:len(body)/2+1]
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	}
	_, _ = w.Write(body)
}

var (
	dbxInfoCatalog = regexp.MustCompile("FROM `([^`]+)`\\.information_schema")
	dbxFrom        = regexp.MustCompile("FROM `([^`]+)`\\.`([^`]+)`\\.`([^`]+)`")
	dbxWhere       = regexp.MustCompile("WHERE `([^`]+)` (>=|>|IS NOT NULL)")
)

// dbxNow is the warehouse's clock, in microseconds since the epoch.
var dbxNow = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC).UnixMicro()

// run answers one statement: its result's columns and rows.
func (f *dbxFake) run(statement string, params map[string]string) ([]map[string]any, [][]*string) {
	text := func(names ...string) []map[string]any {
		out := make([]map[string]any, len(names))
		for i, n := range names {
			out[i] = map[string]any{"name": n, "type_name": "STRING", "type_text": "STRING", "position": i}
		}
		return out
	}
	tables := slices.Sorted(func(yield func(string) bool) {
		for name := range f.tables {
			if !yield(name) {
				return
			}
		}
	})
	var schemas []string
	for i := 0; params["s"+strconv.Itoa(i)] != ""; i++ {
		schemas = append(schemas, params["s"+strconv.Itoa(i)])
	}
	switch {
	case strings.Contains(statement, ".information_schema.columns"):
		catalog := dbxInfoCatalog.FindStringSubmatch(statement)[1]
		var rows [][]*string
		for _, name := range tables {
			parts := strings.Split(name, ".")
			t := f.tables[name]
			if parts[0] != catalog || len(schemas) > 0 && !slices.Contains(schemas, parts[1]) || !strings.Contains(statement, "'"+t.tableType+"'") {
				continue
			}
			for _, c := range t.columns {
				rows = append(rows, []*string{sv(parts[1]), sv(parts[2]), sv(c.name), sv(c.typ), sv("YES")})
			}
		}
		return text("table_schema", "table_name", "column_name", "full_data_type", "is_nullable"), rows
	case strings.Contains(statement, ".information_schema.tables"):
		catalog := dbxInfoCatalog.FindStringSubmatch(statement)[1]
		var rows [][]*string
		for _, name := range tables {
			parts := strings.Split(name, ".")
			if parts[0] == catalog && (len(schemas) == 0 || slices.Contains(schemas, parts[1])) && strings.Contains(statement, "'"+f.tables[name].tableType+"'") {
				rows = append(rows, []*string{sv(parts[1]), sv(parts[2]), sv("finance"), nil, sv("1796378400000000"), sv("ada@example.com")})
			}
		}
		return text("table_schema", "table_name", "table_owner", "comment", "last_altered", "last_altered_by"), rows
	case strings.HasPrefix(statement, "DESCRIBE TABLE EXTENDED "):
		name := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(statement, "DESCRIBE TABLE EXTENDED "), " AS JSON"), "`", "")
		return text("json_metadata"), [][]*string{{sv(f.tables[name].described)}}
	case strings.Contains(statement, ".information_schema.table_constraints"):
		catalog := dbxInfoCatalog.FindStringSubmatch(statement)[1]
		var rows [][]*string
		for _, name := range tables {
			parts := strings.Split(name, ".")
			for i, k := range f.tables[name].key {
				if parts[0] == catalog {
					rows = append(rows, []*string{sv("P"), sv(parts[1]), sv(parts[2]), sv(k), sv(strconv.Itoa(i + 1)), nil, nil, nil, nil})
				}
			}
		}
		for _, fk := range f.fks {
			from, to := strings.Split(fk[0], "."), strings.Split(fk[2], ".")
			if from[0] == catalog && to[0] == catalog {
				rows = append(rows, []*string{sv("F"), sv(from[1]), sv(from[2]), sv(fk[1]), sv("1"), sv(to[0]), sv(to[1]), sv(to[2]), sv(fk[3])})
			}
		}
		return text("kind", "table_schema", "table_name", "column_name", "ordinal_position", "c", "s", "t", "col"), rows
	case statement == "SELECT unix_micros(current_timestamp())":
		return text("now"), [][]*string{{sv(strconv.FormatInt(dbxNow, 10))}}
	}
	m := dbxFrom.FindStringSubmatch(statement)
	if m == nil {
		f.t.Errorf("unexpected statement %s", statement)
		return text(), nil
	}
	t := f.tables[m[1]+"."+m[2]+"."+m[3]]
	if t == nil {
		f.t.Errorf("statement on an unknown table: %s", statement)
		return text(), nil
	}
	if strings.HasPrefix(statement, "SELECT CAST(MAX(") {
		var highest *string
		for _, row := range t.rows {
			if v := t.cursor(row); highest == nil || v > mustInt(*highest) {
				highest = sv(strconv.FormatInt(v, 10))
			}
		}
		return text("max"), [][]*string{{highest}}
	}
	names := make([]string, len(t.columns))
	for i, c := range t.columns {
		names[i] = c.name
	}
	rows := t.rows
	if w := dbxWhere.FindStringSubmatch(statement); w != nil {
		rows = nil
		for _, row := range t.rows {
			v := t.cursor(row)
			switch {
			case w[2] == "IS NOT NULL":
				rows = append(rows, row)
			case w[2] == ">" && v > mustInt(params["after"]):
				rows = append(rows, row)
			case w[2] == ">=" && strings.Contains(statement, "timestamp_micros(") && v >= mustInt(params["after"]):
				rows = append(rows, row)
			case w[2] == ">=" && !strings.Contains(statement, "timestamp_micros("):
				bound, err := time.Parse(databricksWallclockLayout, params["after"])
				if err != nil {
					f.t.Errorf("bound %q: %v", params["after"], err)
				}
				if strings.Contains(statement, "AS DATE)") {
					bound = bound.Truncate(24 * time.Hour)
				}
				if v >= bound.UnixMicro() {
					rows = append(rows, row)
				}
			}
		}
	}
	return text(names...), rows
}

// dbxShop is the fake workspace's main.sales schema: customers keyed by id
// with every type the kind maps, orders referencing them, and a keyless
// audit table; and a view in main.reports.
func dbxShop(f *dbxFake) {
	f.tables["main.sales.customers"] = &dbxTable{
		tableType: "MANAGED",
		columns: []dbxColumn{{"id", "bigint"}, {"balance", "decimal(12,2)"}, {"big", "decimal(38,0)"}, {"ratio", "double"},
			{"odd", "float"}, {"name", "string"}, {"active", "boolean"}, {"born", "date"}, {"seen_ntz", "timestamp_ntz"},
			{"updated_at", "timestamp"}, {"tags", "array<string>"}, {"profile", "struct<a:array<int>>"}, {"photo", "binary"},
			{"span", "interval day to second"}, {"note", "string"}},
		key: []string{"id"},
		rows: [][]*string{{sv("1"), sv("12.50"), sv("12345678901234567890123"), sv("0.25"), sv("NaN"), sv("Ada"), sv("true"),
			sv("2020-01-01"), sv("2020-01-01 00:00:00.123456"), sv("1577836800000000"), sv(`["x"]`), sv(`{"a":[1,2]}`), sv("AQL/"),
			sv("INTERVAL '1 02:03:04' DAY TO SECOND"), nil}},
		cursor: func(row []*string) int64 { return mustInt(*row[9]) },
	}
	f.tables["main.sales.orders"] = &dbxTable{
		tableType: "EXTERNAL",
		columns:   []dbxColumn{{"id", "int"}, {"customer_id", "bigint"}, {"total", "decimal(10,2)"}},
		key:       []string{"id"},
		rows:      [][]*string{{sv("1"), sv("1"), sv("5.10")}, {sv("2"), sv("1"), sv("7.00")}, {sv("3"), sv("1"), sv("9.99")}},
		cursor:    func(row []*string) int64 { return mustInt(*row[0]) },
	}
	f.tables["main.sales.audit"] = &dbxTable{
		tableType: "MANAGED",
		columns:   []dbxColumn{{"at", "timestamp"}, {"body", "string"}},
		rows:      [][]*string{{sv("1577836800000000"), sv("x")}},
		cursor:    func(row []*string) int64 { return mustInt(*row[0]) },
	}
	f.tables["main.reports.revenue"] = &dbxTable{
		tableType: "VIEW",
		columns:   []dbxColumn{{"day", "date"}, {"total", "decimal(38,2)"}},
		rows:      [][]*string{{sv("2026-12-01"), sv("22.09")}},
	}
	f.tables["main.reports.kpis"] = &dbxTable{tableType: "METRIC_VIEW", columns: []dbxColumn{{"m", "double"}}, described: dbxKPIs}
	f.fks = [][]string{{"main.sales.orders", "customer_id", "main.sales.customers", "id"}}
}

func dbxKindFor(t *testing.T, base string, guard Guard) Kind {
	t.Helper()
	return kindOf(t, NewCatalog(Endpoints{Databricks: base}, guard, S3Options{}, EventsOptions{}), "databricks")
}

// dbxSettings is the fake workspace with a personal access token; its
// closing brace is left for the test's own settings.
const dbxSettings = `{"host":"dbc-a1b2c3d4-e5f6.cloud.databricks.com","warehouse_id":"abcdef0123456789","catalogs":["main"]`

// dbxSource prepares settings for the fake workspace with secret.
func dbxSource(t *testing.T, kind Kind, settings, secret string) Source {
	t.Helper()
	prepared, err := kind.Prepare(Source{Settings: json.RawMessage(settings), Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	return Source{Settings: prepared, Secret: secret, Captures: everyCapture}
}

func noDbxWaits(t *testing.T) {
	t.Helper()
	savedRetry, savedPoll := retryBackoff, databricksPoll
	retryBackoff = func(int, string) time.Duration { return 0 }
	databricksPoll = func(int) time.Duration { return 0 }
	t.Cleanup(func() { retryBackoff, databricksPoll = savedRetry, savedPoll })
}

func TestDatabricksPrepare(t *testing.T) {
	kind := dbxKindFor(t, "", Guard{})
	got, err := kind.Prepare(Source{Secret: " " + dbxSecret + "\n", Settings: json.RawMessage(
		`{"host":" https://DBC-A1B2C3D4-E5F6.cloud.databricks.com/?o=1234#notebook ","warehouse_id":"/sql/1.0/warehouses/abcdef0123456789",` +
			`"client_id":" 6F1C2B0E-8D3A-4C5E-9F00-0123456789AB ","catalogs":["Main"," main",""],"schemas":["Sales","main.sales"],` +
			`"tables":["sales.Orders","main.sales.customers"],"cursor_columns":{"Sales.Orders":"Updated_At"," ":"x","main.sales.customers":" "}}`)})
	want := `{"host":"dbc-a1b2c3d4-e5f6.cloud.databricks.com","warehouse_id":"abcdef0123456789","client_id":"6f1c2b0e-8d3a-4c5e-9f00-0123456789ab",` +
		`"catalogs":["main"],"schemas":["main.sales"],"tables":["main.sales.orders","main.sales.customers"],"cursor_columns":{"main.sales.orders":"Updated_At"}}`
	if err != nil || string(got) != want {
		t.Fatalf("Prepare = (%s, %v)", got, err)
	}
	// Backticks hold a name as it is, lower-cased as Unity Catalog stores
	// it; with several catalogs every name says its catalog, and a catalog
	// without a chosen schema is read whole.
	got, err = kind.Prepare(Source{Secret: dbxToken, Settings: json.RawMessage(
		"{\"host\":\"adb-1234567890123456.7.azuredatabricks.net\",\"warehouse_id\":\"abcdef0123456789\",\"catalogs\":[\"`My-Cat`\",\"other\"]," +
			"\"schemas\":[\"`my-cat`.`a``b`\"],\"tables\":[\"other.x.y\",\"`my-cat`.`a``b`.t\"],\"cursor_columns\":{\"other.x.y\":\"`Weird``Col`\"}}")})
	want = "{\"host\":\"adb-1234567890123456.7.azuredatabricks.net\",\"warehouse_id\":\"abcdef0123456789\",\"catalogs\":[\"my-cat\",\"other\"]," +
		"\"schemas\":[\"my-cat.a`b\"],\"tables\":[\"other.x.y\",\"my-cat.a`b.t\"],\"cursor_columns\":{\"other.x.y\":\"Weird`Col\"}}"
	if err != nil || string(got) != want {
		t.Fatalf("Prepare = (%s, %v)", got, err)
	}
	good := `{"host":"dbc-1.cloud.databricks.com","warehouse_id":"abcdef0123456789"`
	for _, c := range []struct{ settings, secret, says string }{
		{`{"warehouse_id":"abcdef0123456789","catalogs":["main"]}`, dbxToken, "workspace URL"},
		{`{"host":"example.com","warehouse_id":"abcdef0123456789","catalogs":["main"]}`, dbxToken, "no Databricks workspace URL"},
		{`{"host":"evil.cloud.databricks.com.example.com","warehouse_id":"w","catalogs":["main"]}`, dbxToken, "no Databricks workspace URL"},
		{`{"host":"https://accounts.cloud.databricks.com","warehouse_id":"abcdef0123456789","catalogs":["main"]}`, dbxToken, "account console"},
		{`{"host":"ftp://dbc-1.cloud.databricks.com","warehouse_id":"abcdef0123456789","catalogs":["main"]}`, dbxToken, "workspace URL"},
		{`{"host":"https://dbc-1.cloud.databricks.com:8443","warehouse_id":"abcdef0123456789","catalogs":["main"]}`, dbxToken, "port 443"},
		{good + `,"warehouse_id":"no such id!","catalogs":["main"]}`, dbxToken, "warehouse's ID"},
		{`{"host":"dbc-1.cloud.databricks.com","catalogs":["main"]}`, dbxToken, "warehouse's ID"},
		{good + `,"client_id":"not-a-uuid","catalogs":["main"]}`, dbxSecret, "client ID"},
		{good + `,"client_id":"` + dbxClientID + `","catalogs":["main"]}`, "", "OAuth secret"},
		{good + `,"catalogs":["main"]}`, "  ", "personal access token"},
		{good + `,"catalogs":["main"]}`, "short", "doesn't look like"},
		{good + `,"catalogs":["main"]}`, "dapi with spaces in the middle", "doesn't look like"},
		{good + `}`, dbxToken, "at least one catalog"},
		{good + `,"catalogs":["a","b","c","d","e","f","g","h","i","j","k"]}`, dbxToken, "at most 10"},
		{good + `,"catalogs":["hive_metastore"]}`, dbxToken, "hive_metastore"},
		{good + `,"catalogs":["main.sales"]}`, dbxToken, "name main.sales as CATALOG"},
		{good + `,"catalogs":["main","other"],"schemas":["sales"]}`, dbxToken, "CATALOG.SCHEMA"},
		{good + `,"catalogs":["main"],"schemas":["other.sales"]}`, dbxToken, "not chosen"},
		{good + `,"catalogs":["main"],"tables":["orders"]}`, dbxToken, "CATALOG.SCHEMA.TABLE"},
		{good + `,"catalogs":["main"],"tables":["other.sales.orders"]}`, dbxToken, "catalog other, which is not chosen"},
		{good + `,"catalogs":["main"],"schemas":["sales"],"tables":["hr.people"]}`, dbxToken, "schema main.hr, which is not chosen"},
		{good + `,"catalogs":["main"],"tables":["sales.a"],"cursor_columns":{"sales.b":"x"}}`, dbxToken, "not chosen"},
		{good + `,"catalogs":["main"],"schemas":["sales"],"cursor_columns":{"hr.b":"x"}}`, dbxToken, "not chosen"},
		{good + `,"catalogs":["main"],"cursor_columns":{"b":"x"}}`, dbxToken, "CATALOG.SCHEMA.TABLE"},
		{good + ",\"catalogs\":[\"`main\"]}", dbxToken, "unclosed backtick"},
		{good + ",\"catalogs\":[\"`a/b`\"]}", dbxToken, "no period, slash"},
		{good + ",\"catalogs\":[\"main\"],\"tables\":[\"sales..x\"]}", dbxToken, "empty name"},
		{`[]`, dbxToken, "malformed"},
	} {
		_, err := kind.Prepare(Source{Settings: json.RawMessage(c.settings), Secret: c.secret})
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, c.says) {
			t.Errorf("Prepare(%s) = %v, want it to say %q", c.settings, err, c.says)
		}
	}
	// The hint keeps the token's type and last four characters.
	if kind.Hint(dbxToken) != "dapi…0000" || kind.Hint(dbxSecret) != "dose…cdef" || kind.Hint("x") != "…" || kind.Hint("abcdefghijklmnop") != "…mnop" {
		t.Fatalf("hints = %q, %q, %q", kind.Hint(dbxToken), kind.Hint(dbxSecret), kind.Hint("x"))
	}
	// A secret kept for one workspace, or one way of signing in, is never
	// sent to another.
	targeted := kind.(Targeted)
	token, _ := targeted.Target(json.RawMessage(`{"host":"dbc-1.cloud.databricks.com"}`))
	oauth, _ := targeted.Target(json.RawMessage(`{"host":"dbc-1.cloud.databricks.com","client_id":"` + dbxClientID + `"}`))
	other, _ := targeted.Target(json.RawMessage(`{"host":"dbc-2.cloud.databricks.com"}`))
	if token != "dbc-1.cloud.databricks.com token" || oauth != "dbc-1.cloud.databricks.com "+dbxClientID || token == other {
		t.Fatalf("targets = %q, %q, %q", token, oauth, other)
	}
	if _, err := targeted.Target(json.RawMessage(`[`)); err == nil {
		t.Fatal("Target took malformed settings")
	}
}

// Every Databricks cloud's workspace host is taken, from its URL or alone.
func TestDatabricksHost(t *testing.T) {
	for typed, want := range map[string]string{
		"https://dbc-a1b2c3d4-e5f6.cloud.databricks.com/":                   "dbc-a1b2c3d4-e5f6.cloud.databricks.com",
		"adb-1234567890123456.7.azuredatabricks.net":                        "adb-1234567890123456.7.azuredatabricks.net",
		"https://1234567890123456.7.gcp.databricks.com/?o=1234567890123456": "1234567890123456.7.gcp.databricks.com",
		"http://dbc-1.cloud.databricks.us:443/sql/editor":                   "dbc-1.cloud.databricks.us",
		"adb-1.2.databricks.azure.cn.":                                      "adb-1.2.databricks.azure.cn",
		"adb-1.2.databricks.azure.us":                                       "adb-1.2.databricks.azure.us",
	} {
		if got, err := databricksHost(typed); err != nil || got != want {
			t.Errorf("databricksHost(%q) = (%q, %v), want %q", typed, got, err, want)
		}
	}
}

// A dotted name splits outside backticks, a doubled backtick is one, and
// each part is in lower case as Unity Catalog stores it.
func TestDatabricksPath(t *testing.T) {
	for typed, want := range map[string][]string{
		"Main.Sales":            {"main", "sales"},
		"`my-cat`.`a``b`.t":     {"my-cat", "a`b", "t"},
		" main . sales ":        {"main", "sales"},
		"`with space`.x":        {"with space", "x"},
		"`a``b c`.x":            {"a`b c", "x"},
		"`Ünïcode`":             {"ünïcode"},
		"main.`sales`.`orders`": {"main", "sales", "orders"},
	} {
		if got, err := databricksPath(typed); err != nil || !slices.Equal(got, want) {
			t.Errorf("databricksPath(%q) = (%q, %v), want %q", typed, got, err, want)
		}
	}
	for _, typed := range []string{"", ".", "a.", "`a.b`", "a/b", "`a", "a\tb\x01", "``"} {
		if got, err := databricksPath(typed); err == nil {
			t.Errorf("databricksPath(%q) = %q, want an error", typed, got)
		}
	}
	if databricksTableName("my-cat.a`b.t") != "`my-cat`.`a``b`.`t`" || databricksColumnName(" `a``b` ") != "a`b" || databricksColumnName("Plain") != "Plain" {
		t.Fatal("quoting")
	}
}

// A connector that reads any table in full syncs at most every six hours;
// one that names its tables and follows each by a cursor column takes the
// plan's interval.
func TestDatabricksIntervalFloor(t *testing.T) {
	floor := dbxKindFor(t, "", Guard{}).(IntervalFloor)
	for settings, want := range map[string]time.Duration{
		`{}`:                                databricksMinInterval,
		`{"cursor_columns":{"c.s.a":"at"}}`: databricksMinInterval,
		`{"tables":["c.s.a","c.s.b"],"cursor_columns":{"c.s.a":"at"}}`:               databricksMinInterval,
		`{"tables":["c.s.a","c.s.b"],"cursor_columns":{"c.s.a":"at","c.s.b":"seq"}}`: 0,
		// The metric views' tables scan nothing: they don't hold followed
		// tables back, and alone they sync no more often.
		`{"tables":["c.s.a","metric_views"],"cursor_columns":{"c.s.a":"at"}}`:         0,
		`{"tables":["c.s.a","c.s.b","metric_views"],"cursor_columns":{"c.s.a":"at"}}`: databricksMinInterval,
		`{"tables":["metric_views"]}`: databricksMinInterval,
		`[]`:                          databricksMinInterval,
	} {
		if got := floor.MinInterval(Source{Settings: json.RawMessage(settings)}); got != want {
			t.Errorf("MinInterval(%s) = %s, want %s", settings, got, want)
		}
	}
}

func TestDatabricksDiscover(t *testing.T) {
	ctx := context.Background()
	noDbxWaits(t)

	t.Run("lists tables and views with columns, keys and references", func(t *testing.T) {
		f := newDbxFake(t)
		dbxShop(f)
		kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
		d, err := kind.Discover(ctx, dbxSource(t, kind, dbxSettings+`,"cursor_columns":{"sales.orders":"ID"}}`, dbxToken))
		if err != nil {
			t.Fatal(err)
		}
		if names := tableNames(d); !slices.Equal(names, []string{"main.reports.revenue", "main.sales.audit", "main.sales.customers", "main.sales.orders",
			"metric_views", "metric_view_measures", "metric_view_dimensions"}) {
			t.Fatalf("tables = %v", names)
		}
		orders := findTable(t, d, "main.sales.orders")
		if !slices.Equal(orders.PrimaryKey, []string{"id"}) || len(orders.ForeignKeys) != 1 ||
			orders.ForeignKeys[0] != (ForeignKey{Column: "customer_id", ReferencedTable: "main.sales.customers", ReferencedColumn: "id"}) ||
			!reflect.DeepEqual(orders.Columns[2], Column{Name: "total", Type: "DECIMAL(10,2)", Nullable: true}) {
			t.Fatalf("orders = %+v", orders)
		}
		if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "3 tables have no cursor column") {
			t.Fatalf("warnings = %v", d.Warnings)
		}
		// Discovery's reads come inline, bound: three per catalog, and
		// one metric view's definition to try.
		for _, body := range f.bodies {
			if body["disposition"] != "INLINE" {
				t.Fatalf("discovery asked for %v", body["disposition"])
			}
		}
		if len(f.statements) != 4 {
			t.Fatalf("statements = %d", len(f.statements))
		}
		synced, err := kind.Discover(ctx, Source{Settings: dbxSource(t, kind, dbxSettings+`}`, dbxToken).Settings, Secret: dbxToken, ForSync: true})
		if err != nil || len(synced.Warnings) != 0 {
			t.Fatalf("a sync's discovery = (%v, %v)", synced.Warnings, err)
		}
	})

	t.Run("reads the chosen schemas, and says which hold nothing to read", func(t *testing.T) {
		f := newDbxFake(t)
		dbxShop(f)
		f.tables["other.x.y"] = &dbxTable{tableType: "MANAGED", columns: []dbxColumn{{"a", "int"}}}
		kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
		d, err := kind.Discover(ctx, dbxSource(t, kind, `{"host":"dbc-1.cloud.databricks.com","warehouse_id":"abcdef0123456789",`+
			`"catalogs":["main","other","empty"],"schemas":["main.reports","main.hr"]}`, dbxToken))
		if err != nil {
			t.Fatal(err)
		}
		if names := tableNames(d); !slices.Equal(names, []string{"main.reports.revenue", "other.x.y", "metric_views", "metric_view_measures", "metric_view_dimensions"}) {
			t.Fatalf("tables = %v", names)
		}
		if len(d.Unavailable) != 2 || d.Unavailable[0].Name != "main.hr" || d.Unavailable[1].Name != "empty" {
			t.Fatalf("unavailable = %+v", d.Unavailable)
		}
		if params := f.bodies[0]["parameters"].([]any); len(params) != 2 || !strings.Contains(f.statements[0], "c.table_schema IN (:s0, :s1)") {
			t.Fatalf("schemas bound as %v in %s", params, f.statements[0])
		}
		if strings.Contains(f.statements[2], "table_schema IN") {
			t.Fatalf("a catalog without chosen schemas was limited: %s", f.statements[2])
		}
	})

	t.Run("signs in a service principal, once, and again when its token is refused", func(t *testing.T) {
		f := newDbxFake(t)
		dbxShop(f)
		f.expireTokens = 1
		kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
		src := dbxSource(t, kind, dbxSettings+`,"client_id":"`+dbxClientID+`"}`, dbxSecret)
		if _, err := kind.Discover(ctx, src); err != nil {
			t.Fatal(err)
		}
		// Every later read of the connector, a client of its own, reuses
		// the token; a secret entered again signs in again.
		if _, err := kind.Discover(ctx, src); err != nil {
			t.Fatal(err)
		}
		if f.tokens != 2 {
			t.Fatalf("tokens = %d, want 2 (one refused, one more)", f.tokens)
		}
		// The read-only scope, which any secret with the sql scope grants.
		if !slices.Equal(f.scopes, []string{"sql:read:restricted-query", "sql:read:restricted-query"}) {
			t.Fatalf("scopes asked for %v", f.scopes)
		}
		f.mu.Lock()
		f.tokenError = "invalid_client"
		f.mu.Unlock()
		var rejected *AuthError
		if _, err := kind.Discover(ctx, Source{Settings: src.Settings, Secret: dbxSecret + "-rotated"}); !errors.As(err, &rejected) {
			t.Fatalf("Discover with another secret = %v, want it to sign in again and be rejected", err)
		}
	})

	t.Run("asks for sql where a workspace doesn't grant the read-only scope", func(t *testing.T) {
		f := newDbxFake(t)
		dbxShop(f)
		f.grants = []string{"sql"}
		kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
		if _, err := kind.Discover(ctx, dbxSource(t, kind, dbxSettings+`,"client_id":"`+dbxClientID+`"}`, dbxSecret)); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(f.scopes, []string{"sql:read:restricted-query", "sql"}) || f.tokens != 1 {
			t.Fatalf("scopes asked for %v, tokens %d", f.scopes, f.tokens)
		}
	})

	for name, c := range map[string]struct {
		settings, secret string
		prepare          func(*dbxFake)
		says             string
		rejected         bool
	}{
		"a token Databricks refuses": {settings: dbxSettings + `}`, secret: "dapi" + strings.Repeat("0", 32), says: "rejected the personal access token", rejected: true},
		"an invalid access token": {settings: dbxSettings + `}`, secret: dbxToken, says: "rejected the token", rejected: true,
			prepare: func(f *dbxFake) {
				f.status, f.body = http.StatusForbidden, "<html>Error 403 Invalid access token.</html>"
			}},
		"a wrong OAuth secret": {settings: dbxSettings + `,"client_id":"` + dbxClientID + `"}`, secret: "dose" + strings.Repeat("1", 32),
			says: "client ID or OAuth secret", rejected: true},
		"a secret without the sql scope": {settings: dbxSettings + `,"client_id":"` + dbxClientID + `"}`, secret: dbxSecret,
			says: "sql scope", rejected: true, prepare: func(f *dbxFake) { f.grants = []string{"unity-catalog"} }},
		"a sign-in refused for its scope": {settings: dbxSettings + `,"client_id":"` + dbxClientID + `"}`, secret: dbxSecret,
			says: "sql scope", rejected: true, prepare: func(f *dbxFake) { f.tokenError = "invalid_scope" }},
		"a token without the sql scope": {settings: dbxSettings + `}`, secret: dbxToken, says: "sql scope", rejected: true, prepare: func(f *dbxFake) {
			f.status, f.body = http.StatusForbidden, `{"error_code":403,"message":"Provided access token does not have required scopes: sql [ReqId: r-1]"}`
		}},
		"a warehouse not found, its error code a number": {settings: dbxSettings + `}`, secret: dbxToken, says: "check the warehouse ID", prepare: func(f *dbxFake) {
			f.status, f.body = http.StatusNotFound, `{"error_code":404,"message":"The warehouse abcdef0123456789 was not found."}`
		}},
		"a token refused twice": {settings: dbxSettings + `,"client_id":"` + dbxClientID + `"}`, secret: dbxSecret,
			says: "service principal's token", rejected: true, prepare: func(f *dbxFake) { f.expireTokens = 2 }},
		"a warehouse not found, unnamed": {settings: dbxSettings + `}`, secret: dbxToken, says: "check the warehouse ID", prepare: func(f *dbxFake) {
			f.status, f.body = http.StatusNotFound, `{"error_code":"NOT_FOUND","message":"The resource you are trying to access was not found."}`
		}},
		"a warehouse that doesn't exist": {settings: `{"host":"dbc-1.cloud.databricks.com","warehouse_id":"fedcba9876543210","catalogs":["main"]}`,
			secret: dbxToken, says: "check the warehouse ID"},
		"a warehouse the principal can't use": {settings: dbxSettings + `}`, secret: dbxToken, says: "Can use on it", prepare: func(f *dbxFake) {
			f.status, f.body = http.StatusForbidden, `{"error_code":"PERMISSION_DENIED","message":"You do not have permission to use the SQL warehouse."}`
		}},
		"a principal without SQL access": {settings: dbxSettings + `}`, secret: dbxToken, says: "Databricks SQL access entitlement", prepare: func(f *dbxFake) {
			f.status, f.body = http.StatusForbidden, `{"error_code":"PERMISSION_DENIED","message":"User is not entitled to this action."}`
		}},
		"a host that isn't a workspace": {settings: dbxSettings + `}`, secret: dbxToken, says: "no Databricks workspace answers", prepare: func(f *dbxFake) {
			f.status, f.body = http.StatusNotFound, "<html>not here</html>"
		}},
		"a catalog that doesn't exist": {settings: dbxSettings + `}`, secret: dbxToken, says: "grant the principal USE CATALOG", prepare: func(f *dbxFake) {
			f.fail["`main`.information_schema"] = "[NO_SUCH_CATALOG_EXCEPTION] Catalog 'main' was not found. Please verify the catalog name. SQLSTATE: 42704"
		}},
		"a catalog the principal can't use": {settings: dbxSettings + `}`, secret: dbxToken, says: "SELECT on the tables", prepare: func(f *dbxFake) {
			f.fail["`main`.information_schema"] = "[INSUFFICIENT_PERMISSIONS] Insufficient privileges:\nUser does not have USE CATALOG on Catalog 'main'."
		}},
		"a catalog that doesn't exist, read through its information_schema": {settings: dbxSettings + `}`, secret: dbxToken, says: "check the catalog's name",
			prepare: func(f *dbxFake) {
				f.fail["`main`.information_schema"] = "[TABLE_OR_VIEW_NOT_FOUND] The table or view `main`.`information_schema`.`columns` cannot be found. " +
					"Verify the spelling and correctness of the schema and catalog.\nIf you did not qualify the name with a schema, verify the current_schema() output. " +
					"SQLSTATE: 42P01; line 2 pos 5"
			}},
		"a grant the principal lacks, named on the message's next line": {settings: dbxSettings + `}`, secret: dbxToken,
			says: "Insufficient privileges: Principal 'Helix Foundry' does not have USE CATALOG on Catalog 'main'", prepare: func(f *dbxFake) {
				f.fail["`main`.information_schema"] = "[INSUFFICIENT_PERMISSIONS] Insufficient privileges:\nPrincipal 'Helix Foundry' does not have USE CATALOG on Catalog 'main'. SQLSTATE: 42501"
			}},
		"an outage that doesn't lift": {settings: dbxSettings + `}`, secret: dbxToken, says: "Helix will retry", prepare: func(f *dbxFake) {
			f.status, f.body = http.StatusServiceUnavailable, `{"error_code":"TEMPORARILY_UNAVAILABLE","message":"try later"}`
		}},
		"a rate limit that doesn't lift": {settings: dbxSettings + `}`, secret: dbxToken, says: "limiting requests", prepare: func(f *dbxFake) {
			f.status, f.body = http.StatusTooManyRequests, `{"error_code":"REQUEST_LIMIT_EXCEEDED","message":"slow down"}`
		}},
	} {
		t.Run("says what to fix for "+name, func(t *testing.T) {
			f := newDbxFake(t)
			dbxShop(f)
			if c.prepare != nil {
				c.prepare(f)
			}
			kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
			_, err := kind.Discover(ctx, dbxSource(t, kind, c.settings, c.secret))
			var refusedErr *RefusedError
			var rejected *AuthError
			if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, c.says) || errors.As(err, &rejected) != c.rejected {
				t.Fatalf("Discover = %v, want it to say %q (rejected credential: %v)", err, c.says, c.rejected)
			}
			if strings.Contains(err.Error(), dbxToken) || strings.Contains(err.Error(), dbxSecret) {
				t.Fatalf("the error holds the secret: %v", err)
			}
		})
	}

	t.Run("never dials a private address", func(t *testing.T) {
		f := newDbxFake(t)
		kind := dbxKindFor(t, f.serve(), Guard{})
		var invalidErr *InvalidError
		if _, err := kind.Discover(ctx, dbxSource(t, kind, dbxSettings+`}`, dbxToken)); !errors.As(err, &invalidErr) ||
			!strings.Contains(invalidErr.Message, "public internet") || len(f.requests) != 0 {
			t.Fatalf("Discover = %v after %d requests", err, len(f.requests))
		}
	})

	for name, c := range map[string]struct{ cursors, says string }{
		"a table it doesn't read":   {`{"sales.missing":"id"}`, "not in the catalogs and schemas read"},
		"a column the table lacks":  {`{"sales.orders":"updated_at"}`, "has no column updated_at"},
		"a column of no order":      {`{"sales.customers":"name"}`, "is STRING; choose a timestamp"},
		"a table without a key":     {`{"sales.audit":"at"}`, "no primary key"},
		"a decimal with a fraction": {`{"sales.orders":"total"}`, "is DECIMAL(10,2)"},
	} {
		t.Run("refuses a cursor column on "+name, func(t *testing.T) {
			f := newDbxFake(t)
			dbxShop(f)
			kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
			_, err := kind.Discover(ctx, dbxSource(t, kind, dbxSettings+`,"cursor_columns":`+c.cursors+`}`, dbxToken))
			var invalidErr *InvalidError
			if !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, c.says) {
				t.Fatalf("Discover = %v, want it to say %q", err, c.says)
			}
		})
	}
}

// dbxDiscovered is the fake shop's tables as Discover lists them.
func dbxDiscovered(t *testing.T, kind Kind, src Source) map[string]Table {
	t.Helper()
	d, err := kind.Discover(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Table{}
	for _, table := range d.Tables {
		out[table.Name] = table
	}
	return out
}

func dbxRows(rows *mysqlRawRows) []string {
	out := make([]string, len(rows.rows))
	for i, r := range rows.rows {
		out[i] = string(r)
	}
	return out
}

func TestDatabricksSync(t *testing.T) {
	ctx := context.Background()
	noDbxWaits(t)
	orders := []string{`{"id":1,"customer_id":1,"total":"5.10"}`, `{"id":2,"customer_id":1,"total":"7.00"}`, `{"id":3,"customer_id":1,"total":"9.99"}`}

	// Every type is read without loss: exact numbers as their digits, times
	// in ISO 8601 (an instant in UTC), binary as base64, nested values as
	// their JSON, in the table's column order; and each is selected so its
	// text can't depend on the session.
	t.Run("maps every column type", func(t *testing.T) {
		f := newDbxFake(t)
		dbxShop(f)
		kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
		src := dbxSource(t, kind, dbxSettings+`}`, dbxToken)
		tables := dbxDiscovered(t, kind, src)
		rows := &mysqlRawRows{}
		if _, err := kind.Sync(ctx, src, tables["main.sales.customers"], rows); err != nil {
			t.Fatal(err)
		}
		want := `{"id":1,"balance":"12.50","big":12345678901234567890123,"ratio":0.25,"odd":"NaN","name":"Ada","active":true,` +
			`"born":"2020-01-01","seen_ntz":"2020-01-01T00:00:00.123456","updated_at":"2020-01-01T00:00:00Z","tags":["x"],"profile":{"a":[1,2]},` +
			`"photo":"AQL/","span":"INTERVAL '1 02:03:04' DAY TO SECOND","note":null}`
		if got := dbxRows(rows); len(got) != 1 || got[0] != want {
			t.Fatalf("rows = %s", got)
		}
		read := f.statements[len(f.statements)-1]
		for _, expr := range []string{"unix_micros(`updated_at`) AS `updated_at`", "date_format(`seen_ntz`, 'yyyy-MM-dd HH:mm:ss.SSSSSS') AS `seen_ntz`",
			"base64(`photo`) AS `photo`", "to_json(`tags`) AS `tags`", "to_json(`profile`) AS `profile`", "`id` AS `id`",
			"FROM `main`.`sales`.`customers`"} {
			if !strings.Contains(read, expr) {
				t.Fatalf("statement %s lacks %s", read, expr)
			}
		}
		if body := f.bodies[len(f.bodies)-1]; body["disposition"] != "EXTERNAL_LINKS" || body["query_tags"] == nil {
			t.Fatalf("a table's read asked %v", body)
		}
	})

	// A statement still pending (a warehouse starting) is polled until it
	// ends, and its result's chunks are downloaded in order from their
	// links, with no Authorization but the headers the API names.
	t.Run("waits for the warehouse and downloads every chunk", func(t *testing.T) {
		f := newDbxFake(t)
		dbxShop(f)
		f.pending, f.chunk = 3, 2
		kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
		src := dbxSource(t, kind, dbxSettings+`}`, dbxToken)
		tables := dbxDiscovered(t, kind, src)
		f.mu.Lock()
		f.requests = nil
		f.mu.Unlock()
		rows := &mysqlRawRows{}
		if _, err := kind.Sync(ctx, src, tables["main.sales.orders"], rows); err != nil {
			t.Fatal(err)
		}
		if got := dbxRows(rows); !slices.Equal(got, orders) {
			t.Fatalf("rows = %v", got)
		}
		want := []string{"POST /api/2.0/sql/statements", "GET /api/2.0/sql/statements/01ef-5", "GET /api/2.0/sql/statements/01ef-5",
			"GET /api/2.0/sql/statements/01ef-5", "GET /api/2.0/sql/statements/01ef-5/result/chunks/1"}
		if !slices.Equal(f.requests, want) || f.downloads != 2 {
			t.Fatalf("requests = %v, downloads = %d", f.requests, f.downloads)
		}
	})

	t.Run("fetches a fresh link for one that expired or failed before its first row", func(t *testing.T) {
		for _, broken := range []func(*dbxFake){func(f *dbxFake) { f.expired = true }, func(f *dbxFake) { f.brokenLink = true }} {
			f := newDbxFake(t)
			dbxShop(f)
			kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
			src := dbxSource(t, kind, dbxSettings+`}`, dbxToken)
			tables := dbxDiscovered(t, kind, src)
			broken(f)
			rows := &mysqlRawRows{}
			if _, err := kind.Sync(ctx, src, tables["main.sales.orders"], rows); err != nil || !slices.Equal(dbxRows(rows), orders) {
				t.Fatalf("Sync = (%v, %v)", dbxRows(rows), err)
			}
			if !slices.Contains(f.requests, "GET /api/2.0/sql/statements/01ef-5/result/chunks/0") {
				t.Fatalf("requests = %v", f.requests)
			}
		}
	})

	t.Run("cancels a pending statement when the sync stops", func(t *testing.T) {
		f := newDbxFake(t)
		dbxShop(f)
		kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
		src := dbxSource(t, kind, dbxSettings+`}`, dbxToken)
		tables := dbxDiscovered(t, kind, src)
		f.mu.Lock()
		f.pending = 1_000_000
		f.mu.Unlock()
		databricksPoll = func(int) time.Duration { return 10 * time.Millisecond }
		stop, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if _, err := kind.Sync(stop, src, tables["main.sales.orders"], &mysqlRawRows{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Sync = %v", err)
		}
		databricksPoll = func(int) time.Duration { return 0 }
		f.mu.Lock()
		defer f.mu.Unlock()
		if !slices.Equal(f.cancelled, []string{"01ef-5"}) {
			t.Fatalf("cancelled = %v", f.cancelled)
		}
	})

	// A workspace whose external links are off answers inline: the read
	// asks for that from then on.
	t.Run("reads inline where external links are off", func(t *testing.T) {
		f := newDbxFake(t)
		dbxShop(f)
		f.noLinks, f.chunk = true, 2
		kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
		src := dbxSource(t, kind, dbxSettings+`}`, dbxToken)
		tables := dbxDiscovered(t, kind, src)
		rows := &mysqlRawRows{}
		if _, err := kind.Sync(ctx, src, tables["main.sales.orders"], rows); err != nil || !slices.Equal(dbxRows(rows), orders) {
			t.Fatalf("Sync = (%v, %v)", dbxRows(rows), err)
		}
		if f.downloads != 0 || f.bodies[len(f.bodies)-1]["disposition"] != "INLINE" {
			t.Fatalf("downloads = %d, last request %v", f.downloads, f.bodies[len(f.bodies)-1])
		}
		f.fail["FROM `main`.`sales`.`orders`"] = "[INLINE_RESULT_TOO_LARGE] The result is larger than 25 MiB"
		var refusedErr *RefusedError
		if _, err := kind.Sync(ctx, src, tables["main.sales.orders"], &mysqlRawRows{}); !errors.As(err, &refusedErr) ||
			!strings.Contains(refusedErr.Message, "doesn't allow EXTERNAL_LINKS") {
			t.Fatalf("Sync of a large result = %v", err)
		}
	})

	t.Run("says what to grant for a table the principal can't read", func(t *testing.T) {
		f := newDbxFake(t)
		dbxShop(f)
		kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
		src := dbxSource(t, kind, dbxSettings+`}`, dbxToken)
		tables := dbxDiscovered(t, kind, src)
		f.fail["FROM `main`.`sales`.`orders`"] = "[INSUFFICIENT_PERMISSIONS] Insufficient privileges: User does not have SELECT on Table 'main.sales.orders'."
		var refusedErr *RefusedError
		var rejected *AuthError
		_, err := kind.Sync(ctx, src, tables["main.sales.orders"], &mysqlRawRows{})
		if !errors.As(err, &refusedErr) || errors.As(err, &rejected) || !strings.Contains(refusedErr.Message, "does not have SELECT") ||
			!strings.Contains(refusedErr.Message, "SELECT on the tables") {
			t.Fatalf("Sync = %v", err)
		}
	})

	// Nothing is taken for the table unless every row it holds was read:
	// a revoked token, a cut result, a chunk cut mid-way, a count short.
	for name, c := range map[string]struct {
		prepare func(*dbxFake)
		says    string
	}{
		"a token revoked mid-read":   {func(f *dbxFake) { f.status, f.body = http.StatusUnauthorized, `{"error_code":"UNAUTHENTICATED"}` }, "rejected"},
		"a truncated result":         {func(f *dbxFake) { f.truncated = true }, "cut the result short"},
		"a chunk that ends mid-way":  {func(f *dbxFake) { f.cutLink = true }, "decode a Databricks result row"},
		"a result short of its rows": {func(f *dbxFake) { f.shortCount = true }, "read 3 rows of the 4"},
		"a link that always fails":   {func(f *dbxFake) { f.storage += "/nowhere" }, "refused a result download"},
	} {
		t.Run("fails on "+name, func(t *testing.T) {
			f := newDbxFake(t)
			dbxShop(f)
			kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
			src := dbxSource(t, kind, dbxSettings+`}`, dbxToken)
			tables := dbxDiscovered(t, kind, src)
			f.mu.Lock()
			c.prepare(f)
			f.mu.Unlock()
			_, err := kind.Sync(ctx, src, tables["main.sales.orders"], &mysqlRawRows{})
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("Sync = %v, want it to say %q", err, c.says)
			}
			if strings.Contains(err.Error(), "secret-signature") {
				t.Fatalf("the error holds the link's signature: %v", err)
			}
		})
	}

	t.Run("refuses a table without columns", func(t *testing.T) {
		kind := dbxKindFor(t, "http://unused", Guard{AllowPrivate: true})
		if _, err := kind.Sync(ctx, dbxSource(t, kind, dbxSettings+`}`, dbxToken), Table{Name: "main.sales.x"}, &mysqlRawRows{}); err == nil {
			t.Fatal("Sync read a table without columns")
		}
	})
}

// Each malformed value is an error naming its type, never a guess.
func TestDatabricksSays(t *testing.T) {
	for _, c := range []struct{ message, body, want string }{
		{"[INSUFFICIENT_PERMISSIONS] Insufficient privileges:\nPrincipal 'p' does not have SELECT on Table 'a.b.c'. SQLSTATE: 42501", "",
			"[INSUFFICIENT_PERMISSIONS] Insufficient privileges: Principal 'p' does not have SELECT on Table 'a.b.c'. SQLSTATE: 42501"},
		{"[PARSE_SYNTAX_ERROR] Syntax error at or near 'x'. SQLSTATE: 42601 (line 1, pos 7)\n\n== SQL ==\nSELECT x x x\n-------^^^", "",
			"[PARSE_SYNTAX_ERROR] Syntax error at or near 'x'. SQLSTATE: 42601 (line 1, pos 7)"},
		{"Line one\n== SQL ==\nSELECT 1", "", "Line one"},
		{"[TABLE_OR_VIEW_NOT_FOUND] The table or view `a`.`b`.`c` cannot be found.\nSearch path: [`system`.`session`].\nIf you did not qualify the name, verify current_schema(). SQLSTATE: 42P01", "",
			"[TABLE_OR_VIEW_NOT_FOUND] The table or view `a`.`b`.`c` cannot be found"},
		{"Ends with a period.", "", "Ends with a period"},
		{"", "<html>Bad gateway</html>", "<html>Bad gateway</html>"},
		{strings.Repeat("x", 500), "", strings.Repeat("x", 400) + "…"},
	} {
		if got := databricksSays(c.message, []byte(c.body)); got != c.want {
			t.Errorf("databricksSays(%q) = %q, want %q", c.message, got, c.want)
		}
	}
}

func TestDatabricksValue(t *testing.T) {
	for _, c := range []struct{ typ, in, want string }{
		{"BIGINT", "-42", "-42"},
		{"DECIMAL", "7", "7"},
		{"DECIMAL(38,0)", "12345678901234567890123", "12345678901234567890123"},
		{"DECIMAL(10,3)", "-0.500", `"-0.500"`},
		{"NUMERIC(5, 2)", "1.50", `"1.50"`},
		{"DOUBLE", "1.0E300", "1e+300"},
		{"FLOAT", "Infinity", `"Infinity"`},
		{"FLOAT", "-Infinity", `"-Infinity"`},
		{"BOOLEAN", "false", "false"},
		{"TIMESTAMP", "-1500000", `"1969-12-31T23:59:58.5Z"`},
		{"TIMESTAMP_NTZ", "2026-01-02 03:04:05.000000", `"2026-01-02T03:04:05"`},
		{"VARIANT", `"text"`, `"text"`},
		{"MAP<STRING,INT>", `not json`, `"not json"`},
		{"GEOGRAPHY(4326)", `POINT(1 2)`, `"POINT(1 2)"`},
		{"VARCHAR(10)", `abc`, `"abc"`},
	} {
		v, err := databricksValue(Column{Type: c.typ}, sv(c.in))
		got, _ := json.Marshal(v)
		if err != nil || string(got) != c.want {
			t.Errorf("databricksValue(%s, %q) = (%s, %v), want %s", c.typ, c.in, got, err, c.want)
		}
	}
	for _, c := range []struct{ typ, in string }{
		{"INT", "12x"}, {"INT", "1.5"}, {"DOUBLE", "x"}, {"BOOLEAN", "yes"}, {"TIMESTAMP", "2026-01-01"}, {"TIMESTAMP_NTZ", "x"},
	} {
		if _, err := databricksValue(Column{Type: c.typ}, sv(c.in)); err == nil {
			t.Errorf("databricksValue(%s, %q) took it", c.typ, c.in)
		}
	}
	if v, err := databricksValue(Column{Type: "INT"}, nil); v != nil || err != nil {
		t.Fatalf("null = (%v, %v)", v, err)
	}
}

func TestDatabricksChanges(t *testing.T) {
	ctx := context.Background()
	noDbxWaits(t)
	reader := func(t *testing.T, f *dbxFake) (Kind, ChangeReader) {
		kind := dbxKindFor(t, f.serve(), Guard{AllowPrivate: true})
		return kind, kind.(ChangeReader)
	}
	list := func(tables map[string]Table, names ...string) []Table {
		var out []Table
		for _, n := range names {
			out = append(out, tables[n])
		}
		return out
	}

	t.Run("follows a table by its cursor column only where the plan allows", func(t *testing.T) {
		_, r := reader(t, newDbxFake(t))
		settings := json.RawMessage(`{"cursor_columns":{"main.sales.orders":"id"}}`)
		if r.Capture(Source{Settings: settings, Captures: everyCapture}, "main.sales.orders") != CaptureCursor ||
			r.Capture(Source{Settings: settings, Captures: everyCapture}, "main.sales.customers") != CaptureFull ||
			r.Capture(Source{Settings: settings, Captures: []Capture{CaptureFull}}, "main.sales.orders") != CaptureFull {
			t.Fatal("Capture follows the wrong tables")
		}
	})

	// An integer cursor reads past the highest value it saw, and a second
	// read from there finds nothing; the column is matched ignoring case.
	t.Run("reads rows past an integer cursor", func(t *testing.T) {
		f := newDbxFake(t)
		dbxShop(f)
		kind, r := reader(t, f)
		src := dbxSource(t, kind, dbxSettings+`,"tables":["sales.orders"],"cursor_columns":{"sales.orders":"ID"}}`, dbxToken)
		tables := list(dbxDiscovered(t, kind, src), "main.sales.orders")
		start, err := r.Start(ctx, src, tables)
		if err != nil || string(start.Cursor) != `{"tables":{"main.sales.orders":{"column":"id","after":"3"}}}` {
			t.Fatalf("Start = (%s, %v)", start.Cursor, err)
		}
		f.mu.Lock()
		f.tables["main.sales.orders"].rows = append(f.tables["main.sales.orders"].rows, []*string{sv("4"), sv("1"), sv("1.00")})
		f.mu.Unlock()
		log := &mysqlChangeLog{}
		next, err := r.Changes(ctx, src, tables, start.Cursor, log)
		if err != nil || string(next) != `{"tables":{"main.sales.orders":{"column":"id","after":"4"}}}` {
			t.Fatalf("Changes = (%s, %v)", next, err)
		}
		if got := log.upserts(t, "main.sales.orders", "id"); len(got) != 1 || got["[4]"] != `{"id":4,"customer_id":1,"total":"1.00"}` {
			t.Fatalf("upserts = %v", got)
		}
		if read := f.statements[len(f.statements)-1]; !strings.Contains(read, "WHERE `id` > CAST(:after AS DECIMAL(38,0))") {
			t.Fatalf("change read = %s", read)
		}
		// A table the sync then reads in full is asked nothing, and its next read
		// starts where this one's does.
		asked := len(f.statements)
		if got := nextReadInFull(t, r, src, tables, start.Cursor); got != string(next) ||
			slices.ContainsFunc(f.statements[asked:], func(q string) bool { return strings.Contains(q, ":after") }) {
			t.Fatalf("read in full: next = %s, asked %v", got, f.statements[asked:])
		}
		again := &mysqlChangeLog{}
		if _, err := r.Changes(ctx, src, tables, next, again); err != nil || len(again.changes) != 0 {
			t.Fatalf("a second read = (%d changes, %v)", len(again.changes), err)
		}
	})

	t.Run("reads every row of an integer cursor that saw none", func(t *testing.T) {
		f := newDbxFake(t)
		dbxShop(f)
		f.tables["main.sales.orders"].rows = nil
		kind, r := reader(t, f)
		src := dbxSource(t, kind, dbxSettings+`,"cursor_columns":{"sales.orders":"id"}}`, dbxToken)
		tables := list(dbxDiscovered(t, kind, src), "main.sales.orders")
		start, err := r.Start(ctx, src, tables)
		if err != nil || string(start.Cursor) != `{"tables":{"main.sales.orders":{"column":"id"}}}` {
			t.Fatalf("Start = (%s, %v)", start.Cursor, err)
		}
		f.mu.Lock()
		f.tables["main.sales.orders"].rows = [][]*string{{sv("1"), sv("1"), sv("1.00")}}
		f.mu.Unlock()
		log := &mysqlChangeLog{}
		if _, err := r.Changes(ctx, src, tables, start.Cursor, log); err != nil || len(log.upserts(t, "main.sales.orders", "id")) != 1 {
			t.Fatalf("Changes = (%v, %v)", log.changes, err)
		}
		if read := f.statements[len(f.statements)-1]; !strings.HasSuffix(read, "WHERE `id` IS NOT NULL") {
			t.Fatalf("change read = %s", read)
		}
	})

	// An instant cursor starts ChangeOverlap before the warehouse's clock:
	// rows changed since arrive, older ones don't.
	t.Run("reads rows past an instant cursor", func(t *testing.T) {
		f := newDbxFake(t)
		dbxShop(f)
		kind, r := reader(t, f)
		src := dbxSource(t, kind, dbxSettings+`,"cursor_columns":{"sales.customers":"updated_at"}}`, dbxToken)
		tables := list(dbxDiscovered(t, kind, src), "main.sales.customers")
		start, err := r.Start(ctx, src, tables)
		after := strconv.FormatInt(dbxNow-ChangeOverlap.Microseconds(), 10)
		if err != nil || string(start.Cursor) != `{"tables":{"main.sales.customers":{"column":"updated_at","after":"`+after+`"}}}` {
			t.Fatalf("Start = (%s, %v)", start.Cursor, err)
		}
		f.mu.Lock()
		changed := slices.Clone(f.tables["main.sales.customers"].rows[0])
		changed[0], changed[5], changed[9] = sv("2"), sv("Grace"), sv(strconv.FormatInt(dbxNow+1, 10))
		f.tables["main.sales.customers"].rows = append(f.tables["main.sales.customers"].rows, changed)
		f.mu.Unlock()
		log := &mysqlChangeLog{}
		if _, err := r.Changes(ctx, src, tables, start.Cursor, log); err != nil {
			t.Fatal(err)
		}
		if got := log.upserts(t, "main.sales.customers", "id"); len(got) != 1 || !strings.Contains(got["[2]"], `"name":"Grace"`) {
			t.Fatalf("upserts = %v", got)
		}
	})

	// A wall clock may be any time zone's: its cursor starts at the
	// earliest zone's clock, so a row written at UTC-11 after the read is
	// never missed; a DATE compares by its day.
	t.Run("reads rows past a wall clock cursor in any time zone", func(t *testing.T) {
		f := newDbxFake(t)
		f.tables["main.ops.events"] = &dbxTable{
			tableType: "MANAGED", key: []string{"id"},
			columns: []dbxColumn{{"id", "bigint"}, {"at", "timestamp_ntz"}, {"day", "date"}},
			cursor: func(row []*string) int64 {
				at, _ := time.Parse(databricksWallclockLayout, *row[1])
				return at.UnixMicro()
			},
		}
		f.tables["main.ops.days"] = &dbxTable{
			tableType: "MANAGED", key: []string{"id"},
			columns: []dbxColumn{{"id", "bigint"}, {"at", "timestamp_ntz"}, {"day", "date"}},
			cursor: func(row []*string) int64 {
				day, _ := time.Parse(time.DateOnly, *row[2])
				return day.UnixMicro()
			},
		}
		kind, r := reader(t, f)
		src := dbxSource(t, kind, dbxSettings+`,"cursor_columns":{"ops.events":"at","ops.days":"day"}}`, dbxToken)
		tables := list(dbxDiscovered(t, kind, src), "main.ops.events", "main.ops.days")
		start, err := r.Start(ctx, src, tables)
		bound := time.UnixMicro(dbxNow).UTC().Add(-ChangeOverlap - 12*time.Hour).Format(databricksWallclockLayout)
		if err != nil || !strings.Contains(string(start.Cursor), `"after":"`+bound+`"`) || bound != "2026-12-03 21:58:00.000000" {
			t.Fatalf("Start = (%s, %v), bound %s", start.Cursor, err, bound)
		}
		// Written at UTC-11 a minute after the read: its clock is 22:59 the day before.
		utcMinus11 := time.UnixMicro(dbxNow).UTC().Add(time.Minute - 11*time.Hour)
		row := []*string{sv("1"), sv(utcMinus11.Format(databricksWallclockLayout)), sv(utcMinus11.Format(time.DateOnly))}
		f.mu.Lock()
		f.tables["main.ops.events"].rows = append(f.tables["main.ops.events"].rows, row)
		f.tables["main.ops.days"].rows = append(f.tables["main.ops.days"].rows, row)
		f.mu.Unlock()
		log := &mysqlChangeLog{}
		if _, err := r.Changes(ctx, src, tables, start.Cursor, log); err != nil {
			t.Fatal(err)
		}
		if len(log.upserts(t, "main.ops.events", "id")) != 1 || len(log.upserts(t, "main.ops.days", "id")) != 1 {
			t.Fatalf("changes = %v", log.changes)
		}
		if !slices.ContainsFunc(f.statements, func(s string) bool {
			return strings.Contains(s, "WHERE `day` >= CAST(CAST(:after AS TIMESTAMP_NTZ) AS DATE)")
		}) {
			t.Fatalf("statements = %v", f.statements)
		}
	})

	t.Run("reads a table in full when its cursor is new, changed or unreadable, or it has no key", func(t *testing.T) {
		f := newDbxFake(t)
		dbxShop(f)
		kind, r := reader(t, f)
		src := dbxSource(t, kind, dbxSettings+`,"cursor_columns":{"sales.orders":"id","sales.customers":"updated_at","sales.audit":"at"}}`, dbxToken)
		// Discover refuses audit's cursor, as it has no key; a key dropped
		// after setup still reads it in full.
		all := dbxDiscovered(t, kind, dbxSource(t, kind, dbxSettings+`}`, dbxToken))
		tables := list(all, "main.sales.orders", "main.sales.customers", "main.sales.audit")
		for name, cursor := range map[string]string{
			"new": `{"tables":{}}`,
			"changed": `{"tables":{"main.sales.orders":{"column":"customer_id","after":"1"},"main.sales.customers":{"column":"born","after":"1"},` +
				`"main.sales.audit":{"column":"body"}}}`,
			"unreadable": `{"tables":{"main.sales.orders":{"column":"id","after":"x"},"main.sales.customers":{"column":"updated_at","after":"2026-01-01"},` +
				`"main.sales.audit":{"column":"at","after":"1"}}}`,
		} {
			log := &mysqlChangeLog{}
			if _, err := r.Changes(ctx, src, tables, json.RawMessage(cursor), log); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if len(log.resets) != 3 || len(log.changes) != 0 {
				t.Fatalf("%s: resets = %v, changes = %d", name, log.resets, len(log.changes))
			}
		}
		if _, err := r.Changes(ctx, src, tables, json.RawMessage(`[`), &mysqlChangeLog{}); !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("Changes of an unreadable cursor = %v", err)
		}
		// A cursor column the table lost is refused, not guessed at.
		lost := tables[0]
		lost.Columns = lost.Columns[1:]
		if _, err := r.Changes(ctx, src, []Table{lost}, json.RawMessage(`{"tables":{}}`), &mysqlChangeLog{}); err == nil {
			t.Fatal("Changes followed a column the table lost")
		}
	})

	for name, cursor := range map[string]string{
		"an integer": "", "a huge integer": strings.Repeat("9", 39), "an instant": "-1", "a wall clock": "2026-01-01 00:00:00.000000",
	} {
		kind := map[string]string{"an integer": databricksCursorInt, "a huge integer": databricksCursorInt, "an instant": databricksCursorInstant,
			"a wall clock": databricksCursorWallclock}[name]
		if got := databricksCursorReadable(kind, cursor); got != (name != "a huge integer") {
			t.Errorf("databricksCursorReadable(%s, %q) = %v", kind, cursor, got)
		}
	}
	for typ, want := range map[string]string{
		"TIMESTAMP": databricksCursorInstant, "TIMESTAMP_NTZ": databricksCursorWallclock, "DATE": databricksCursorWallclock,
		"INT": databricksCursorInt, "DECIMAL(38,0)": databricksCursorInt, "DECIMAL(10,2)": "", "STRING": "", "DOUBLE": "",
	} {
		if got := databricksCursorKindOf(typ); got != want {
			t.Errorf("databricksCursorKindOf(%s) = %q, want %q", typ, got, want)
		}
	}
}
