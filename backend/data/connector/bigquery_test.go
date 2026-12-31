package connector

import (
	"cmp"
	"context"
	"encoding/base64"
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

// bqColumn is a column of the fake's tables: its type as INFORMATION_SCHEMA
// writes it and as a query's schema describes it.
type bqColumn struct {
	name, dataType string
	field          bigqueryField
}

func bqScalar(name, dataType, apiType string) bqColumn {
	return bqColumn{name: name, dataType: dataType, field: bigqueryField{Name: name, Type: apiType, Mode: "NULLABLE"}}
}

// bqTable is a table of the fake: its rows as the REST API encodes them.
type bqTable struct {
	columns   []bqColumn
	rows      [][]any
	key       []string
	partition string
	bytes     int64
}

// bqForeignKey is a declared reference, by constraint name.
type bqForeignKey struct {
	constraint, table string
	columns           []string
	references        []string // DATASET.TABLE.COLUMN each
}

// bqRequest is one jobs.query the fake took.
type bqRequest struct {
	Query           string            `json:"query"`
	UseLegacySQL    *bool             `json:"useLegacySql"`
	DryRun          bool              `json:"dryRun"`
	RequestID       string            `json:"requestId"`
	Labels          map[string]string `json:"labels"`
	ParameterMode   string            `json:"parameterMode"`
	JobTimeoutMs    string            `json:"jobTimeoutMs"`
	FormatOptions   map[string]bool   `json:"formatOptions"`
	QueryParameters []struct {
		Name          string            `json:"name"`
		ParameterType map[string]string `json:"parameterType"`
		ParamValue    map[string]string `json:"parameterValue"`
	} `json:"queryParameters"`
}

type bqJob struct {
	fields []bigqueryField
	rows   [][]any
	polls  int
}

// bigqueryFake plays BigQuery and Google's token endpoint for a test: it
// checks each token request's assertion and scope, every API request's
// token, and runs the statements the kind sends over its tables, a page of
// pageSize rows at a time, optionally after polls of a job still running.
type bigqueryFake struct {
	t        *testing.T
	mu       sync.Mutex
	datasets map[string]map[string]*bqTable // dataset, table
	fks      []bqForeignKey
	// pageSize rows a page; 0 is all in one.
	pageSize int
	// async answers each query as still running for that many polls.
	async int
	// tokenAnswer, when set, answers the token endpoint.
	tokenAnswer func() (int, string)
	// reject answers the first token's first request with 401.
	reject bool
	// failures answer a query (or a path) containing the key with the value.
	failures map[string]func() (int, string)
	now      time.Time

	exchanges int
	rejected  map[string]bool
	requests  []bqRequest
	jobs      map[string]*bqJob
	// totalRows, when set, misstates each result's count.
	totalRows string
	// stuckToken answers every page with the token it was asked for.
	stuckToken bool
}

func newBigQueryFake(t *testing.T) *bigqueryFake {
	return &bigqueryFake{t: t, datasets: map[string]map[string]*bqTable{}, failures: map[string]func() (int, string){},
		now: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC), rejected: map[string]bool{}, jobs: map[string]*bqJob{}}
}

func (f *bigqueryFake) serve() *bigqueryKind {
	server := httptest.NewServer(http.HandlerFunc(f.handle))
	f.t.Cleanup(server.Close)
	return kindOf(f.t, NewCatalog(Endpoints{BigQuery: server.URL, GoogleToken: server.URL + "/token"}, Guard{AllowPrivate: true},
		S3Options{}, EventsOptions{}), "bigquery").(*bigqueryKind)
}

func bqError(status int, reason, message string) func() (int, string) {
	return func() (int, string) {
		body, _ := json.Marshal(map[string]any{"error": map[string]any{"code": status, "message": message,
			"errors": []map[string]string{{"reason": reason, "message": message}}}})
		return status, string(body)
	}
}

func (f *bigqueryFake) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	status, body := f.answer(r)
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (f *bigqueryFake) answer(r *http.Request) (int, string) {
	if r.URL.Path == "/token" {
		if err := r.ParseForm(); err != nil || r.PostForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			f.t.Errorf("token request = %v, %v", r.PostForm, err)
		}
		parts := strings.Split(r.PostForm.Get("assertion"), ".")
		var claims struct{ Iss, Scope string }
		raw, _ := base64.RawURLEncoding.DecodeString(parts[min(1, len(parts)-1)])
		if json.Unmarshal(raw, &claims) != nil || claims.Iss != "foundry@acme.iam.gserviceaccount.com" || claims.Scope != bigqueryScope {
			f.t.Errorf("assertion claims = %s", raw)
		}
		if f.tokenAnswer != nil {
			return f.tokenAnswer()
		}
		f.exchanges++
		return http.StatusOK, fmt.Sprintf(`{"access_token":"tok-%d","token_type":"Bearer","expires_in":3599}`, f.exchanges)
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer tok-")
	if !ok {
		f.t.Errorf("%s: Authorization = %q", r.URL.Path, r.Header.Get("Authorization"))
		return http.StatusUnauthorized, `{}`
	}
	if f.reject && token == "1" && !f.rejected[token] {
		f.rejected[token] = true
		return http.StatusUnauthorized, `{"error":{"code":401,"message":"Request had invalid authentication credentials.","status":"UNAUTHENTICATED"}}`
	}
	for key, fail := range f.failures {
		if strings.Contains(r.URL.Path, key) {
			return fail()
		}
	}
	const root = "/bigquery/v2/projects/acme-foundry"
	switch {
	case r.Method == http.MethodGet && r.URL.Path == root+"/datasets":
		names := slices.Sorted(func(yield func(string) bool) {
			for name := range f.datasets {
				if !yield(name) {
					return
				}
			}
		})
		// One a page, to page the listing.
		at, _ := strconv.Atoi(r.URL.Query().Get("pageToken"))
		page := map[string]any{}
		if at < len(names) {
			page["datasets"] = []any{map[string]any{"datasetReference": map[string]string{"datasetId": names[at], "projectId": "acme-foundry"}, "location": "EU"}}
		}
		if at+1 < len(names) {
			page["nextPageToken"] = strconv.Itoa(at + 1)
		}
		body, _ := json.Marshal(page)
		return http.StatusOK, string(body)
	case r.Method == http.MethodPost && r.URL.Path == root+"/queries":
		var req bqRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			f.t.Errorf("query body: %v", err)
		}
		f.requests = append(f.requests, req)
		if req.UseLegacySQL == nil || *req.UseLegacySQL || req.RequestID == "" || req.Labels["source"] != "helix-foundry" ||
			!req.FormatOptions["useInt64Timestamp"] || req.JobTimeoutMs != "3600000" {
			f.t.Errorf("query request = %+v", req)
		}
		for key, fail := range f.failures {
			if strings.Contains(req.Query, key) {
				return fail()
			}
		}
		if req.DryRun {
			table := f.tableOf(req.Query)
			if table == nil {
				return bqError(http.StatusNotFound, "notFound", "Not found: Table")()
			}
			return http.StatusOK, fmt.Sprintf(`{"jobReference":{"projectId":"acme-foundry"},"jobComplete":true,"totalBytesProcessed":"%d"}`, table.bytes)
		}
		fields, rows, err := f.run(req)
		if err != nil {
			return bqError(http.StatusBadRequest, "invalidQuery", err.Error())()
		}
		id := fmt.Sprintf("job_%d", len(f.jobs)+1)
		f.jobs[id] = &bqJob{fields: fields, rows: rows, polls: f.async}
		return f.page(id, 0)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, root+"/queries/"):
		id := strings.TrimPrefix(r.URL.Path, root+"/queries/")
		q := r.URL.Query()
		if q.Get("location") != "EU" || q.Get("formatOptions.useInt64Timestamp") != "true" {
			f.t.Errorf("getQueryResults query = %s", r.URL.RawQuery)
		}
		at, _ := strconv.Atoi(q.Get("pageToken"))
		if f.stuckToken {
			return http.StatusOK, fmt.Sprintf(`{"jobReference":{"jobId":%q,"location":"EU"},"jobComplete":true,"rows":[],"pageToken":%q,"totalRows":"9"}`,
				id, q.Get("pageToken"))
		}
		return f.page(id, at)
	}
	f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
	return http.StatusNotFound, `{}`
}

// page answers a job: still running while it has polls left, else the
// page of rows from at, with the next page's token.
func (f *bigqueryFake) page(id string, at int) (int, string) {
	job, ok := f.jobs[id]
	if !ok {
		return bqError(http.StatusNotFound, "notFound", "Not found: Job "+id)()
	}
	ref := map[string]string{"projectId": "acme-foundry", "jobId": id, "location": "EU"}
	if job.polls > 0 {
		job.polls--
		body, _ := json.Marshal(map[string]any{"jobReference": ref, "jobComplete": false})
		return http.StatusOK, string(body)
	}
	end := len(job.rows)
	if f.pageSize > 0 {
		end = min(at+f.pageSize, len(job.rows))
	}
	rows := []any{}
	for _, row := range job.rows[at:end] {
		cells := make([]any, len(row))
		for i, v := range row {
			cells[i] = map[string]any{"v": v}
		}
		rows = append(rows, map[string]any{"f": cells})
	}
	answer := map[string]any{"jobReference": ref, "jobComplete": true, "schema": map[string]any{"fields": job.fields},
		"rows": rows, "totalRows": cmp.Or(f.totalRows, strconv.Itoa(len(job.rows)))}
	if end < len(job.rows) {
		answer["pageToken"] = strconv.Itoa(end)
	}
	body, _ := json.Marshal(answer)
	return http.StatusOK, string(body)
}

var bqTableRE = regexp.MustCompile("FROM `acme-foundry`\\.`([^`]+)`\\.`([^`]+)`")

func (f *bigqueryFake) tableOf(query string) *bqTable {
	m := bqTableRE.FindStringSubmatch(query)
	if m == nil {
		return nil
	}
	return f.datasets[m[1]][m[2]]
}

var bqDatasetRE = regexp.MustCompile("`acme-foundry`\\.`([^`]+)`\\.(INFORMATION_SCHEMA|`__TABLES__`)")

func text(names ...string) []bigqueryField {
	fields := make([]bigqueryField, len(names))
	for i, n := range names {
		fields[i] = bigqueryField{Name: n, Type: "STRING", Mode: "NULLABLE"}
	}
	return fields
}

// run answers the statements the kind sends.
func (f *bigqueryFake) run(req bqRequest) ([]bigqueryField, [][]any, error) {
	q := req.Query
	var dataset string
	if m := bqDatasetRE.FindStringSubmatch(q); m != nil {
		dataset = m[1]
	}
	tables := f.datasets[dataset]
	names := slices.Sorted(func(yield func(string) bool) {
		for name := range tables {
			if !yield(name) {
				return
			}
		}
	})
	switch {
	case strings.Contains(q, "INFORMATION_SCHEMA.COLUMNS"):
		var rows [][]any
		for _, name := range names {
			for _, c := range tables[name].columns {
				nullable, partition := "YES", "NO"
				if slices.Contains(tables[name].key, c.name) {
					nullable = "NO"
				}
				if tables[name].partition == c.name {
					partition = "YES"
				}
				rows = append(rows, []any{name, c.name, c.dataType, nullable, partition})
			}
		}
		return text("table_name", "column_name", "data_type", "is_nullable", "is_partitioning_column"), rows, nil
	case strings.Contains(q, "KEY_COLUMN_USAGE"):
		var rows [][]any
		for _, name := range names {
			for _, k := range tables[name].key {
				rows = append(rows, []any{name, name + ".pk$", "PRIMARY KEY", k, nil, nil, nil})
			}
		}
		for _, fk := range f.fks {
			if d, table, _ := strings.Cut(fk.table, "."); d == dataset {
				for _, col := range fk.columns {
					for _, ref := range fk.references {
						parts := strings.SplitN(ref, ".", 3)
						rows = append(rows, []any{table, fk.constraint, "FOREIGN KEY", col, parts[0], parts[1], parts[2]})
					}
				}
			}
		}
		return text("table_name", "constraint_name", "constraint_type", "column_name", "table_schema", "table_name", "column_name"), rows, nil
	case strings.Contains(q, "__TABLES__"):
		var rows [][]any
		for _, name := range names {
			rows = append(rows, []any{name, strconv.Itoa(len(tables[name].rows)), strconv.FormatInt(tables[name].bytes, 10)})
		}
		return text("table_id", "row_count", "size_bytes"), rows, nil
	case strings.Contains(q, "CURRENT_TIMESTAMP()"):
		return []bigqueryField{{Name: "instant", Type: "TIMESTAMP"}, {Name: "wallclock", Type: "DATETIME"}},
			[][]any{{strconv.FormatInt(f.now.Add(-ChangeOverlap).UnixMicro(), 10), f.now.Add(-ChangeOverlap - 12*time.Hour).Format("2006-01-02T15:04:05.999999")}}, nil
	case strings.HasPrefix(q, "SELECT CAST(MAX("):
		table := f.tableOf(q)
		column := strings.Trim(strings.TrimSuffix(strings.TrimPrefix(q, "SELECT CAST(MAX("), q[strings.Index(q, ") AS STRING)"):]), "`")
		i := slices.IndexFunc(table.columns, func(c bqColumn) bool { return c.name == column })
		var best any
		for _, row := range table.rows {
			if row[i] != nil && (best == nil || mustInt(row[i].(string)) > mustInt(best.(string))) {
				best = row[i]
			}
		}
		return text("max"), [][]any{{best}}, nil
	case strings.HasPrefix(q, "SELECT `"):
		if strings.Contains(q, "*") {
			return nil, nil, fmt.Errorf("SELECT * reads every column")
		}
		table := f.tableOf(q)
		if table == nil {
			return nil, nil, fmt.Errorf("no table in %s", q)
		}
		head, where, _ := strings.Cut(q, " WHERE ")
		var picked []int
		var fields []bigqueryField
		for _, name := range strings.Split(strings.TrimPrefix(strings.Split(head, " FROM ")[0], "SELECT "), ", ") {
			i := slices.IndexFunc(table.columns, func(c bqColumn) bool { return "`"+c.name+"`" == name })
			if i < 0 {
				return nil, nil, fmt.Errorf("Unrecognized name: %s", name)
			}
			picked, fields = append(picked, i), append(fields, table.columns[i].field)
		}
		var rows [][]any
		for _, row := range table.rows {
			if where != "" && !bqMatch(table, row, where, req) {
				continue
			}
			out := make([]any, len(picked))
			for j, i := range picked {
				out[j] = row[i]
			}
			rows = append(rows, out)
		}
		return fields, rows, nil
	}
	return nil, nil, fmt.Errorf("unexpected statement %s", q)
}

// bqMatch is a change read's WHERE: a cursor column compared with @after,
// as its type compares.
func bqMatch(table *bqTable, row []any, where string, req bqRequest) bool {
	column, op, _ := strings.Cut(where, " ")
	i := slices.IndexFunc(table.columns, func(c bqColumn) bool { return "`"+c.name+"`" == column })
	if row[i] == nil {
		return false
	}
	if op == "IS NOT NULL" {
		return true
	}
	p := req.QueryParameters[0]
	if p.ParameterType["type"] != "STRING" {
		panic("a cursor parameter goes as a STRING")
	}
	value := row[i].(string)
	var cmp int
	switch typ := strings.TrimSuffix(strings.SplitN(where, "CAST(@after AS ", 2)[1], ")"); typ {
	case "INT64":
		cmp = int(mustInt(value) - mustInt(p.ParamValue["value"]))
	case "TIMESTAMP":
		at, err := time.Parse("2006-01-02 15:04:05.999999-07:00", p.ParamValue["value"])
		if err != nil {
			panic(err)
		}
		cmp = int(mustInt(value) - at.UnixMicro())
	default: // DATETIME and DATE compare as their text
		cmp = strings.Compare(strings.Replace(value, "T", " ", 1), p.ParamValue["value"])
	}
	if strings.HasPrefix(op, ">=") {
		return cmp >= 0
	}
	return cmp > 0
}

// bigqueryShop is the fake's sales dataset: customers partitioned by
// updated_at, orders referencing them, and events with no key; a second
// dataset, marketing, holds one table.
func bigqueryShop(f *bigqueryFake) {
	address := bigqueryField{Name: "address", Type: "RECORD", Mode: "NULLABLE", Fields: []bigqueryField{
		{Name: "city", Type: "STRING", Mode: "NULLABLE"}, {Name: "zip", Type: "STRING", Mode: "NULLABLE"}}}
	f.datasets["sales"] = map[string]*bqTable{
		"customers": {
			columns: []bqColumn{bqScalar("id", "INT64", "INTEGER"), bqScalar("name", "STRING", "STRING"),
				bqScalar("updated_at", "TIMESTAMP", "TIMESTAMP"),
				{name: "tags", dataType: "ARRAY<STRING>", field: bigqueryField{Name: "tags", Type: "STRING", Mode: "REPEATED"}},
				{name: "address", dataType: "STRUCT<city STRING, zip STRING>", field: address},
				bqScalar("balance", "NUMERIC(12, 2)", "NUMERIC")},
			rows: [][]any{
				{"1", "Ada", strconv.FormatInt(time.Date(2026, 12, 1, 9, 0, 0, 123456000, time.UTC).UnixMicro(), 10),
					[]any{map[string]any{"v": "vip"}}, map[string]any{"f": []any{map[string]any{"v": "London"}, map[string]any{"v": nil}}}, "12.50"},
				{"2", "Grace", strconv.FormatInt(time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC).UnixMicro(), 10), []any{}, nil, nil},
			},
			key: []string{"id"}, partition: "updated_at", bytes: 30 << 30,
		},
		"orders": {
			columns: []bqColumn{bqScalar("id", "INT64", "INTEGER"), bqScalar("customer_id", "INT64", "INTEGER"),
				bqScalar("total", "BIGNUMERIC", "BIGNUMERIC"), bqScalar("placed", "DATE", "DATE"), bqScalar("changed", "DATETIME", "DATETIME"),
				bqScalar("payload", "JSON", "JSON"), bqScalar("photo", "BYTES", "BYTES"), bqScalar("ratio", "FLOAT64", "FLOAT"),
				bqScalar("spot", "GEOGRAPHY", "GEOGRAPHY"), bqScalar("opens", "TIME", "TIME")},
			rows: [][]any{
				{"10", "1", "123456789012345678901234567890.123", "2026-12-01", "2026-12-01T10:00:00.5", `{"a":[1,2]}`, "AQI=", "0.25", "POINT(1 2)", "01:02:03.5"},
				{"11", "2", "7", "2026-12-02", "2026-12-02T10:00:00", nil, nil, "NaN", nil, nil},
				{"12", "1", "-0.5", "2026-12-03", "2026-12-03T10:00:00", "null", "", "Infinity", nil, nil},
			},
			key: []string{"id"}, bytes: 2 << 30,
		},
		"events": {
			columns: []bqColumn{bqScalar("id", "INT64", "INTEGER"), bqScalar("body", "STRING", "STRING")},
			rows:    [][]any{{"1", "signed up"}},
			bytes:   1 << 20,
		},
	}
	f.datasets["marketing"] = map[string]*bqTable{
		"campaigns": {columns: []bqColumn{bqScalar("id", "INT64", "INTEGER")}, rows: [][]any{{"1"}}, key: []string{"id"}},
	}
	f.fks = []bqForeignKey{
		{constraint: "fk_customer", table: "sales.orders", columns: []string{"customer_id"}, references: []string{"sales.customers.id"}},
		// A composite reference names no single column.
		{constraint: "fk_pair", table: "sales.orders", columns: []string{"id", "customer_id"}, references: []string{"sales.customers.id", "sales.customers.name"}},
	}
}

func bigquerySource(t *testing.T, kind Kind, settings string) Source {
	t.Helper()
	key, _ := googleTestKey()
	prepared, err := kind.Prepare(Source{Settings: json.RawMessage(settings), Secret: key})
	if err != nil {
		t.Fatal(err)
	}
	return Source{Settings: prepared, Secret: key, Captures: everyCapture}
}

func TestBigQueryPrepare(t *testing.T) {
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "bigquery")
	key, _ := googleTestKey()
	if kind.DisplayName() != "BigQuery" || kind.Hint(key) != "foundry@acme.iam.gserviceaccount.com…1a2b" || kind.Hint("nope") != "…" {
		t.Fatalf("display name %q, hint %q", kind.DisplayName(), kind.Hint(key))
	}
	for _, tc := range []struct{ name, settings, secret, want, err string }{
		{"takes the key's project", `{}`, key, `{"project":"acme-foundry"}`, ""},
		{"strips the project from pasted names, and trims and dedupes", ` {"project":" Acme-Foundry ","datasets":["acme-foundry.sales"," sales","acme-foundry:marketing"],
			"tables":["acme-foundry.sales.orders","sales.Line Items"],"cursor_columns":{"acme-foundry.sales.orders":" updated_at ","sales.Line Items":""}}`, key,
			`{"project":"acme-foundry","datasets":["sales","marketing"],"tables":["sales.orders","sales.Line Items"],"cursor_columns":{"sales.orders":"updated_at"}}`, ""},
		{"takes a domain-scoped project", `{"project":"example.com:analytics-1"}`, key, `{"project":"example.com:analytics-1"}`, ""},
		{"refuses a secret that is no key", `{}`, `{"type":"authorized_user"}`, "", "paste the service account's JSON key"},
		{"refuses a project that is no ID", `{"project":"My Project"}`, key, "", "enter the project ID"},
		{"refuses a dataset that is no ID", `{"datasets":["sales-eu"]}`, key, "", "dataset sales-eu: a dataset ID has only"},
		{"refuses a table without its dataset", `{"tables":["orders"]}`, key, "", "name table orders as DATASET.TABLE"},
		{"refuses a table with a backtick", "{\"tables\":[\"sales.or`ders\"]}", key, "", "as DATASET.TABLE"},
		{"refuses a table outside the datasets", `{"datasets":["sales"],"tables":["marketing.campaigns"]}`, key, "", "which is not chosen"},
		{"refuses a cursor on a table not chosen", `{"tables":["sales.orders"],"cursor_columns":{"sales.items":"id"}}`, key, "", "which is not chosen"},
		{"refuses a cursor that is no column", `{"cursor_columns":{"sales.orders":"a\nb"}}`, key, "", "is not a column name"},
		{"refuses unknown settings", `{"warehouse":"x"}`, key, "", "malformed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := kind.Prepare(Source{Settings: json.RawMessage(tc.settings), Secret: tc.secret})
			switch {
			case tc.err != "":
				var bad *InvalidError
				if !errors.As(err, &bad) || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("Prepare = %v, want %q", err, tc.err)
				}
			case err != nil || string(got) != tc.want:
				t.Fatalf("Prepare = (%s, %v), want %s", got, err, tc.want)
			}
		})
	}
}

func TestBigQueryValue(t *testing.T) {
	field := func(typ string) bigqueryField { return bigqueryField{Name: "v", Type: typ, Mode: "NULLABLE"} }
	nested := bigqueryField{Name: "s", Type: "STRUCT", Fields: []bigqueryField{
		{Name: "a", Type: "INT64"}, {Name: "b", Type: "STRING", Mode: "REPEATED"},
		{Name: "c", Type: "RECORD", Fields: []bigqueryField{{Name: "at", Type: "TIMESTAMP"}}}}}
	for _, tc := range []struct {
		field     bigqueryField
		raw, want string
	}{
		{field("INTEGER"), `"-9223372036854775808"`, `-9223372036854775808`},
		{field("INT64"), `null`, `null`},
		{field("FLOAT"), `"0.1"`, `0.1`},
		{field("FLOAT64"), `"1e300"`, `1e+300`},
		{field("FLOAT"), `"NaN"`, `"NaN"`},
		{field("FLOAT"), `"-Infinity"`, `"-Infinity"`},
		{field("NUMERIC"), `"12.5"`, `"12.5"`},
		{field("BIGNUMERIC"), `"-123456789012345678901234567890.12345678901234567890123456789012345678"`, `"-123456789012345678901234567890.12345678901234567890123456789012345678"`},
		{field("BOOLEAN"), `"true"`, `true`},
		{field("BOOL"), `"false"`, `false`},
		{field("TIMESTAMP"), `"1796119200123456"`, `"2026-12-01T10:00:00.123456Z"`},
		{field("TIMESTAMP"), `"1.796119200123456E9"`, `"2026-12-01T10:00:00.123456Z"`},
		{field("TIMESTAMP"), `"-62135596800000000"`, `"0001-01-01T00:00:00Z"`},
		{field("DATETIME"), `"2026-12-01 10:00:00.5"`, `"2026-12-01T10:00:00.5"`},
		{field("DATE"), `"2026-12-01"`, `"2026-12-01"`},
		{field("TIME"), `"23:59:59.999999"`, `"23:59:59.999999"`},
		{field("GEOGRAPHY"), `"POINT(-0.12 51.5)"`, `"POINT(-0.12 51.5)"`},
		{field("INTERVAL"), `"0-0 3 0:0:0"`, `"0-0 3 0:0:0"`},
		{field("RANGE"), `"[2026-01-01, UNBOUNDED)"`, `"[2026-01-01, UNBOUNDED)"`},
		{field("BYTES"), `"AQL/"`, `"AQL/"`},
		{field("JSON"), `"{\"a\":[1,{\"b\":null}]}"`, `{"a":[1,{"b":null}]}`},
		{field("JSON"), `"null"`, `null`},
		{field("STRING"), `"Ada \"the first\""`, `"Ada \"the first\""`},
		{bigqueryField{Name: "v", Type: "INTEGER", Mode: "REPEATED"}, `[{"v":"1"},{"v":null}]`, `[1,null]`},
		{bigqueryField{Name: "v", Type: "INTEGER", Mode: "REPEATED"}, `[]`, `[]`},
		{nested, `{"f":[{"v":"7"},{"v":[{"v":"x"}]},{"v":{"f":[{"v":"0"}]}}]}`, `{"a":7,"b":["x"],"c":{"at":"1970-01-01T00:00:00Z"}}`},
		{nested, `null`, `null`},
	} {
		v, err := bigqueryValue(tc.field, json.RawMessage(tc.raw))
		got, _ := json.Marshal(v)
		if err != nil || string(got) != tc.want {
			t.Errorf("%s %s = (%s, %v), want %s", tc.field.Type, tc.raw, got, err, tc.want)
		}
	}
	for _, tc := range []struct {
		field bigqueryField
		raw   string
	}{
		{field("INTEGER"), `"1.5"`}, {field("INTEGER"), `7`}, {field("FLOAT"), `"x"`}, {field("NUMERIC"), `"1,5"`},
		{field("BOOL"), `"yes"`}, {field("TIMESTAMP"), `"soon"`}, {field("TIMESTAMP"), `"1.0000001"`}, {field("BYTES"), `"%%"`},
		{field("JSON"), `"{"`}, {nested, `{"f":[{"v":"1"}]}`}, {bigqueryField{Name: "v", Type: "STRING", Mode: "REPEATED"}, `"x"`},
	} {
		if v, err := bigqueryValue(tc.field, json.RawMessage(tc.raw)); err == nil {
			t.Errorf("%s %s = %v, want an error", tc.field.Type, tc.raw, v)
		}
	}
}

func TestBigQueryDiscover(t *testing.T) {
	ctx := context.Background()
	noBackoff(t)

	t.Run("lists every dataset's tables with columns, keys, references and counts, and warns of what syncs cost", func(t *testing.T) {
		f := newBigQueryFake(t)
		bigqueryShop(f)
		kind := f.serve()
		d, err := kind.Discover(ctx, bigquerySource(t, kind, `{"cursor_columns":{"sales.orders":"changed"}}`))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tbl := range d.Tables {
			names = append(names, tbl.Name)
		}
		if !slices.Equal(names, []string{"marketing.campaigns", "sales.customers", "sales.events", "sales.orders"}) || len(d.Unavailable) != 0 {
			t.Fatalf("tables = %v, unavailable = %v", names, d.Unavailable)
		}
		customers, orders, events := d.Tables[1], d.Tables[3], d.Tables[2]
		if !reflect.DeepEqual(customers.Columns, []Column{{Name: "id", Type: "INT64"}, {Name: "name", Type: "STRING", Nullable: true},
			{Name: "updated_at", Type: "TIMESTAMP", Nullable: true}, {Name: "tags", Type: "ARRAY<STRING>", Nullable: true},
			{Name: "address", Type: "STRUCT<city STRING, zip STRING>", Nullable: true}, {Name: "balance", Type: "NUMERIC(12, 2)", Nullable: true}}) {
			t.Fatalf("customers columns = %+v", customers.Columns)
		}
		if !slices.Equal(customers.PrimaryKey, []string{"id"}) || *customers.EstimatedRows != 2 || len(events.PrimaryKey) != 0 ||
			len(orders.ForeignKeys) != 1 || orders.ForeignKeys[0] != (ForeignKey{Column: "customer_id", ReferencedTable: "sales.customers", ReferencedColumn: "id"}) {
			t.Fatalf("customers = %+v, orders = %+v", customers, orders)
		}
		if !slices.Equal(d.Warnings, []string{
			"3 tables have no cursor column, so every sync reads them in full, at most every 6h0m0s, and each full read scans about 30 GB in project acme-foundry " +
				"(on-demand: $6.25 per TiB): give the large ones a cursor column (a timestamp the application sets on every write) to read only their changes",
			"table sales.orders isn't partitioned by its cursor column changed, so each change read scans the whole table's columns (about 2 GB): " +
				"partition it by that column, so a change read scans only its recent partitions",
		}) {
			t.Fatalf("warnings = %q", d.Warnings)
		}
		// Every query is GoogleSQL, and only the test's dry runs are dry.
		dry := 0
		for _, r := range f.requests {
			if r.DryRun {
				dry++
				if strings.Contains(r.Query, "*") {
					t.Errorf("a dry run reads every column: %s", r.Query)
				}
			}
		}
		if dry != 4 {
			t.Fatalf("%d dry runs, want 4", dry)
		}
	})

	t.Run("reads only the chosen datasets and tables, and a sync's discovery spends no dry run", func(t *testing.T) {
		f := newBigQueryFake(t)
		bigqueryShop(f)
		kind := f.serve()
		src := bigquerySource(t, kind, `{"datasets":["sales"],"tables":["sales.customers"],"cursor_columns":{"sales.customers":"UPDATED_AT"}}`)
		src.ForSync = true
		d, err := kind.Discover(ctx, src)
		if err != nil || len(d.Tables) != 3 || len(d.Warnings) != 0 {
			t.Fatalf("Discover = (%+v, %v)", d, err)
		}
		for _, r := range f.requests {
			if r.DryRun || strings.Contains(r.Query, "marketing") {
				t.Fatalf("a sync's discovery asked %s", r.Query)
			}
		}
		src.ForSync = false
		// A cursor on the partitioning column is pruned: no warning but the
		// full reads'.
		if d, err = kind.Discover(ctx, src); err != nil || len(d.Warnings) != 0 {
			t.Fatalf("Discover = (%q, %v)", d.Warnings, err)
		}
	})

	t.Run("says which datasets the service account can't read", func(t *testing.T) {
		f := newBigQueryFake(t)
		bigqueryShop(f)
		f.failures["`secret`.INFORMATION_SCHEMA"] = bqError(http.StatusForbidden, "accessDenied",
			"Access Denied: Table acme-foundry:secret.INFORMATION_SCHEMA.COLUMNS: User does not have permission to query table acme-foundry:secret.INFORMATION_SCHEMA.COLUMNS.")
		f.failures["`gone`.INFORMATION_SCHEMA"] = bqError(http.StatusNotFound, "notFound", "Not found: Dataset acme-foundry:gone was not found in location EU")
		kind := f.serve()
		d, err := kind.Discover(ctx, bigquerySource(t, kind, `{"datasets":["sales","secret","gone"]}`))
		if err != nil || len(d.Unavailable) != 2 || d.Unavailable[0].Name != "secret" ||
			!strings.Contains(d.Unavailable[0].Reason, "grant the service account BigQuery Data Viewer (roles/bigquery.dataViewer) on the dataset") ||
			!strings.Contains(d.Unavailable[1].Reason, "Dataset acme-foundry:gone was not found in location EU; check the project ID") {
			t.Fatalf("Discover = (%+v, %v)", d.Unavailable, err)
		}
	})

	t.Run("fails rather than find no table", func(t *testing.T) {
		for settings, want := range map[string]string{
			`{}`:                      "the service account can read no table in project acme-foundry; it can see no dataset: grant it BigQuery Data Viewer",
			`{"datasets":["secret"]}`: "the service account can read no table in project acme-foundry; secret: BigQuery: Access Denied",
			`{"datasets":["empty"]}`:  "the service account can read no table in project acme-foundry; the datasets hold no table",
		} {
			f := newBigQueryFake(t)
			f.datasets["empty"] = map[string]*bqTable{}
			if settings == `{}` {
				delete(f.datasets, "empty")
			}
			f.failures["`secret`.INFORMATION_SCHEMA"] = bqError(http.StatusForbidden, "accessDenied", "Access Denied: Dataset acme-foundry:secret")
			kind := f.serve()
			src := bigquerySource(t, kind, settings)
			src.ForSync = true
			if _, err := kind.Discover(ctx, src); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Discover(%s) = %v, want %q", settings, err, want)
			}
		}
	})

	t.Run("words what the project, key or settings need", func(t *testing.T) {
		for name, tc := range map[string]struct {
			fail     func() (int, string)
			key      string
			settings string
			want     string
		}{
			"no Job User": {bqError(http.StatusForbidden, "accessDenied",
				"Access Denied: Project acme-foundry: User does not have bigquery.jobs.create permission in project acme-foundry."), "INFORMATION_SCHEMA", `{"datasets":["sales"]}`,
				"the service account may not run queries in project acme-foundry: grant it BigQuery Job User (roles/bigquery.jobUser) on the project"},
			"API off": {bqError(http.StatusForbidden, "accessNotConfigured",
				"BigQuery API has not been used in project 1234 before or it is disabled."), "/datasets", `{}`,
				"enable the BigQuery API in project acme-foundry"},
			"no billing": {bqError(http.StatusForbidden, "billingNotEnabled", "Billing has not been enabled for this project."), "INFORMATION_SCHEMA", `{"datasets":["sales"]}`,
				"enable billing on project acme-foundry"},
			"no project": {bqError(http.StatusNotFound, "notFound", "Not found: Project acme-foundry"), "/datasets", `{}`,
				"Not found: Project acme-foundry; check the project ID"},
			"outage": {bqError(http.StatusServiceUnavailable, "backendError", "Backend error"), "/datasets", `{}`, "BigQuery failed the request; Helix will retry"},
			"too large": {bqError(http.StatusForbidden, "responseTooLarge", "Response too large to return."), "INFORMATION_SCHEMA", `{"datasets":["sales"]}`,
				"Response too large to return; give the table a cursor column"},
			"no cursor table":  {nil, "", `{"datasets":["sales"],"cursor_columns":{"sales.items":"id"}}`, "names table sales.items, which is not in the datasets read"},
			"no cursor column": {nil, "", `{"cursor_columns":{"sales.orders":"nope"}}`, "table sales.orders has no column nope"},
			"wrong cursor type": {nil, "", `{"cursor_columns":{"sales.orders":"total"}}`,
				"cursor column total of table sales.orders is BIGNUMERIC; choose a TIMESTAMP, DATETIME, DATE or INT64 column"},
			"keyless cursor": {nil, "", `{"cursor_columns":{"sales.events":"id"}}`, "table sales.events has no primary key"},
			"missing table":  {nil, "", `{"tables":["sales.items"]}`, `table "sales.items" is not in this database`},
		} {
			t.Run(name, func(t *testing.T) {
				f := newBigQueryFake(t)
				bigqueryShop(f)
				if tc.fail != nil {
					f.failures[tc.key] = tc.fail
				}
				kind := f.serve()
				_, err := kind.Discover(ctx, bigquerySource(t, kind, tc.settings))
				var rejected *AuthError
				if err == nil || !strings.Contains(err.Error(), tc.want) || errors.As(err, &rejected) {
					t.Fatalf("Discover = %v, want %q", err, tc.want)
				}
			})
		}
	})

	t.Run("makes a refused dry run the table's problem", func(t *testing.T) {
		f := newBigQueryFake(t)
		bigqueryShop(f)
		f.failures["`sales`.`events`"] = bqError(http.StatusBadRequest, "invalidQuery",
			"Cannot query over table 'acme-foundry.sales.events' without a filter over column(s) 'day' that can be used for partition elimination")
		kind := f.serve()
		d, err := kind.Discover(ctx, bigquerySource(t, kind, `{"datasets":["sales"]}`))
		if err != nil || !strings.Contains(d.Tables[1].Problem, "a table that requires a partition filter can't be read in full") {
			t.Fatalf("Discover = (%+v, %v)", d.Tables, err)
		}
	})
}

func TestBigQueryAuth(t *testing.T) {
	ctx := context.Background()
	noBackoff(t)
	for name, tc := range map[string]struct {
		status   int
		body     string
		rejected bool
	}{
		"a deleted key":             {http.StatusBadRequest, `{"error":"invalid_grant","error_description":"Invalid JWT Signature."}`, true},
		"a deleted service account": {http.StatusBadRequest, `{"error":"invalid_grant","error_description":"Invalid grant: account not found"}`, true},
		"a disabled client":         {http.StatusUnauthorized, `{"error":"invalid_client","error_description":"The OAuth client was disabled."}`, true},
		"a clock out of step":       {http.StatusBadRequest, `{"error":"invalid_grant","error_description":"Invalid JWT: Token must be a short-lived token (60 minutes) and in a reasonable timeframe."}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBigQueryFake(t)
			bigqueryShop(f)
			f.tokenAnswer = func() (int, string) { return tc.status, tc.body }
			kind := f.serve()
			_, err := kind.Discover(ctx, bigquerySource(t, kind, `{}`))
			var rejected *AuthError
			if err == nil || errors.As(err, &rejected) != tc.rejected || strings.Contains(err.Error(), "PRIVATE KEY") {
				t.Fatalf("Discover = %v, rejected %v", err, tc.rejected)
			}
		})
	}

	t.Run("takes a new token once when BigQuery refuses one, and retries a rate limit", func(t *testing.T) {
		f := newBigQueryFake(t)
		bigqueryShop(f)
		f.reject = true
		limited := 2
		f.failures["`marketing`.INFORMATION_SCHEMA.COLUMNS"] = func() (int, string) {
			if limited == 0 {
				delete(f.failures, "`marketing`.INFORMATION_SCHEMA.COLUMNS")
				_, rows, _ := f.run(bqRequest{Query: "`acme-foundry`.`marketing`.INFORMATION_SCHEMA.COLUMNS"})
				body, _ := json.Marshal(map[string]any{"jobComplete": true, "jobReference": map[string]string{"jobId": "j", "location": "EU"},
					"schema": map[string]any{"fields": text("table_name", "column_name", "data_type", "is_nullable", "is_partitioning_column")},
					"rows": []any{map[string]any{"f": []any{map[string]any{"v": rows[0][0]}, map[string]any{"v": rows[0][1]},
						map[string]any{"v": rows[0][2]}, map[string]any{"v": rows[0][3]}, map[string]any{"v": rows[0][4]}}}}, "totalRows": "1"})
				return http.StatusOK, string(body)
			}
			limited--
			return bqError(http.StatusForbidden, "rateLimitExceeded", "Exceeded rate limits")()
		}
		kind := f.serve()
		d, err := kind.Discover(ctx, bigquerySource(t, kind, `{"datasets":["marketing"]}`))
		if err != nil || len(d.Tables) != 1 || f.exchanges != 2 {
			t.Fatalf("Discover = (%+v, %v), %d exchanges", d.Tables, err, f.exchanges)
		}
	})

	// jobs.query carries a requestId, so a query BigQuery failed is resent and runs once.
	t.Run("resends a query BigQuery failed with its requestId", func(t *testing.T) {
		f := newBigQueryFake(t)
		bigqueryShop(f)
		failed := false
		f.failures["`marketing`.INFORMATION_SCHEMA.COLUMNS"] = func() (int, string) {
			failed = true
			delete(f.failures, "`marketing`.INFORMATION_SCHEMA.COLUMNS")
			return bqError(http.StatusServiceUnavailable, "backendError", "Backend error")()
		}
		kind := f.serve()
		d, err := kind.Discover(ctx, bigquerySource(t, kind, `{"datasets":["marketing"]}`))
		if err != nil || len(d.Tables) != 1 || !failed {
			t.Fatalf("Discover = (%+v, %v), failed once %v", d.Tables, err, failed)
		}
		var ids []string
		for _, r := range f.requests {
			if strings.Contains(r.Query, "`marketing`.INFORMATION_SCHEMA.COLUMNS") {
				ids = append(ids, r.RequestID)
			}
		}
		if len(ids) != 2 || ids[0] != ids[1] {
			t.Fatalf("requestIds = %v, want the failed query resent with its own", ids)
		}
	})

	t.Run("refuses, but doesn't reject, a token BigQuery refuses twice", func(t *testing.T) {
		f := newBigQueryFake(t)
		f.failures["/datasets"] = func() (int, string) {
			return http.StatusUnauthorized, `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`
		}
		kind := f.serve()
		_, err := kind.Discover(ctx, bigquerySource(t, kind, `{}`))
		var rejected *AuthError
		if err == nil || !strings.Contains(err.Error(), "refused the service account's access token") || errors.As(err, &rejected) || f.exchanges != 2 {
			t.Fatalf("Discover = %v after %d exchanges", err, f.exchanges)
		}
	})
}

func TestBigQuerySync(t *testing.T) {
	ctx := context.Background()
	noBackoff(t)
	discover := func(t *testing.T, kind Kind, src Source) map[string]Table {
		t.Helper()
		src.ForSync = true
		d, err := kind.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]Table{}
		for _, tbl := range d.Tables {
			out[tbl.Name] = tbl
		}
		return out
	}

	t.Run("reads every row of a job that runs on, page by page, naming the columns", func(t *testing.T) {
		f := newBigQueryFake(t)
		bigqueryShop(f)
		f.pageSize, f.async = 1, 2
		kind := f.serve()
		src := bigquerySource(t, kind, `{"datasets":["sales"]}`)
		tables := discover(t, kind, src)
		var rows []string
		if _, err := kind.Sync(ctx, src, tables["sales.orders"], rowsInto(&rows)); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(rows, []string{
			`{"id":10,"customer_id":1,"total":"123456789012345678901234567890.123","placed":"2026-12-01","changed":"2026-12-01T10:00:00.5",` +
				`"payload":{"a":[1,2]},"photo":"AQI=","ratio":0.25,"spot":"POINT(1 2)","opens":"01:02:03.5"}`,
			`{"id":11,"customer_id":2,"total":"7","placed":"2026-12-02","changed":"2026-12-02T10:00:00","payload":null,"photo":null,"ratio":"NaN","spot":null,"opens":null}`,
			`{"id":12,"customer_id":1,"total":"-0.5","placed":"2026-12-03","changed":"2026-12-03T10:00:00","payload":null,"photo":"","ratio":"Infinity","spot":null,"opens":null}`,
		}) {
			t.Fatalf("rows = %s", rows)
		}
		rows = nil
		if _, err := kind.Sync(ctx, src, tables["sales.customers"], rowsInto(&rows)); err != nil || !slices.Equal(rows, []string{
			`{"id":1,"name":"Ada","updated_at":"2026-12-01T09:00:00.123456Z","tags":["vip"],"address":{"city":"London","zip":null},"balance":"12.50"}`,
			`{"id":2,"name":"Grace","updated_at":"2026-12-02T09:00:00Z","tags":[],"address":null,"balance":null}`,
		}) {
			t.Fatalf("rows = (%s, %v)", rows, err)
		}
		last := f.requests[len(f.requests)-1].Query
		if last != "SELECT `id`, `name`, `updated_at`, `tags`, `address`, `balance` FROM `acme-foundry`.`sales`.`customers`" {
			t.Fatalf("query = %s", last)
		}
	})

	t.Run("fails a read that can't be whole rather than publish part of the table", func(t *testing.T) {
		for name, fake := range map[string]func(*bigqueryFake){
			"rows short of the total":   func(f *bigqueryFake) { f.totalRows = "99" },
			"a page token that repeats": func(f *bigqueryFake) { f.pageSize, f.stuckToken = 1, true },
			"a refused page": func(f *bigqueryFake) {
				f.pageSize = 1
				f.failures["/queries/job_"] = bqError(http.StatusForbidden, "accessDenied", "Access Denied: Table acme-foundry:sales.orders")
			},
			"a value that isn't its type": func(f *bigqueryFake) { f.datasets["sales"]["orders"].rows[0][0] = "ten" },
		} {
			t.Run(name, func(t *testing.T) {
				f := newBigQueryFake(t)
				bigqueryShop(f)
				kind := f.serve()
				src := bigquerySource(t, kind, `{"datasets":["sales"]}`)
				tables := discover(t, kind, src)
				fake(f)
				var rows []string
				if _, err := kind.Sync(ctx, src, tables["sales.orders"], rowsInto(&rows)); err == nil {
					t.Fatalf("Sync wrote %d rows and no error", len(rows))
				}
			})
		}
	})

	t.Run("refuses a table without columns", func(t *testing.T) {
		kind := newBigQueryFake(t).serve()
		if _, err := kind.Sync(ctx, bigquerySource(t, kind, `{}`), Table{Name: "sales.x"}, rowsInto(new([]string))); err == nil {
			t.Fatal("Sync read a table without columns")
		}
	})
}

// rowsInto is a RowWriter that keeps each row's JSON as written.
func rowsInto(rows *[]string) RowWriter { return &jsonRows{rows: rows} }

type jsonRows struct{ rows *[]string }

func (j *jsonRows) Write(row map[string]any) error {
	b, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return j.WriteJSON(b)
}

func (j *jsonRows) WriteJSON(row []byte) error {
	*j.rows = append(*j.rows, string(row))
	return nil
}

func TestBigQueryIntervalFloor(t *testing.T) {
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "bigquery").(IntervalFloor)
	for settings, want := range map[string]time.Duration{
		`{}`: bigqueryMinInterval,
		`{"tables":["sales.orders","sales.items"],"cursor_columns":{"sales.orders":"id"}}`:                    bigqueryMinInterval,
		`{"tables":["sales.orders","sales.items"],"cursor_columns":{"sales.orders":"id","sales.items":"at"}}`: 0,
		`[`: bigqueryMinInterval,
	} {
		if got := kind.MinInterval(Source{Settings: json.RawMessage(settings)}); got != want {
			t.Errorf("MinInterval(%s) = %s, want %s", settings, got, want)
		}
	}
}

func TestBigQueryChanges(t *testing.T) {
	ctx := context.Background()
	noBackoff(t)
	setup := func(t *testing.T, settings string) (*bigqueryFake, ChangeReader, Source, []Table) {
		t.Helper()
		f := newBigQueryFake(t)
		bigqueryShop(f)
		kind := f.serve()
		src := bigquerySource(t, kind, settings)
		sync := src
		sync.ForSync = true
		d, err := kind.Discover(ctx, sync)
		if err != nil {
			t.Fatal(err)
		}
		return f, kind, src, d.Tables
	}

	t.Run("follows a table by its cursor column only where the plan allows", func(t *testing.T) {
		_, r, _, _ := setup(t, `{}`)
		settings := json.RawMessage(`{"cursor_columns":{"sales.orders":"id"}}`)
		if r.Capture(Source{Settings: settings, Captures: everyCapture}, "sales.orders") != CaptureCursor ||
			r.Capture(Source{Settings: settings, Captures: everyCapture}, "sales.events") != CaptureFull ||
			r.Capture(Source{Settings: settings, Captures: []Capture{CaptureFull}}, "sales.orders") != CaptureFull {
			t.Fatal("Capture follows the wrong tables")
		}
	})

	t.Run("reads rows past an INT64 cursor", func(t *testing.T) {
		f, r, src, tables := setup(t, `{"datasets":["sales"],"cursor_columns":{"sales.orders":"id"}}`)
		start, err := r.Start(ctx, src, tables)
		if err != nil || string(start.Cursor) != `{"tables":{"sales.orders":{"column":"id","after":"12"}}}` {
			t.Fatalf("Start = (%s, %v)", start.Cursor, err)
		}
		f.mu.Lock()
		f.datasets["sales"]["orders"].rows = append(f.datasets["sales"]["orders"].rows,
			[]any{"13", "2", "1", "2026-12-07", "2026-12-07T09:00:00", nil, nil, "1", nil, nil})
		f.mu.Unlock()
		log := &mysqlChangeLog{}
		next, err := r.Changes(ctx, src, tables, start.Cursor, log)
		if err != nil || string(next) != `{"tables":{"sales.orders":{"column":"id","after":"13"}}}` {
			t.Fatalf("Changes = (%s, %v)", next, err)
		}
		if got := log.upserts(t, "sales.orders", "id"); len(got) != 1 || !strings.HasPrefix(got["[13]"], `{"id":13,"customer_id":2,`) {
			t.Fatalf("upserts = %v", got)
		}
		if p := f.requests[len(f.requests)-1]; !strings.HasSuffix(p.Query, "WHERE `id` > CAST(@after AS INT64)") || p.QueryParameters[0].ParamValue["value"] != "12" ||
			p.QueryParameters[0].ParameterType["type"] != "STRING" || p.ParameterMode != "NAMED" {
			t.Fatalf("change query = %+v", p)
		}
		// A table the sync then reads in full is asked nothing, and its next read
		// starts where this one's does.
		asked := len(f.requests)
		if got := nextReadInFull(t, r, src, tables, start.Cursor); got != string(next) ||
			slices.ContainsFunc(f.requests[asked:], func(q bqRequest) bool { return strings.Contains(q.Query, "@after") }) {
			t.Fatalf("read in full: next = %s, asked %+v", got, f.requests[asked:])
		}
		again := &mysqlChangeLog{}
		if _, err := r.Changes(ctx, src, tables, next, again); err != nil || len(again.changes) != 0 {
			t.Fatalf("a second read = (%d changes, %v)", len(again.changes), err)
		}
	})

	t.Run("reads every row of an INT64 cursor that held no value", func(t *testing.T) {
		_, r, src, tables := setup(t, `{"datasets":["sales"],"cursor_columns":{"sales.orders":"id"}}`)
		log := &mysqlChangeLog{}
		if _, err := r.Changes(ctx, src, tables, json.RawMessage(`{"tables":{"sales.orders":{"column":"id"}}}`), log); err != nil ||
			len(log.upserts(t, "sales.orders", "id")) != 3 {
			t.Fatalf("Changes = (%d, %v)", len(log.changes), err)
		}
	})

	// A TIMESTAMP cursor starts ChangeOverlap before the read, a DATETIME
	// one twelve hours more, and a DATE one at that time's day.
	t.Run("reads rows past a time cursor", func(t *testing.T) {
		f, r, src, tables := setup(t, `{"datasets":["sales"],"cursor_columns":{"sales.customers":"updated_at","sales.orders":"changed"}}`)
		start, err := r.Start(ctx, src, tables)
		if err != nil || string(start.Cursor) != `{"tables":{"sales.customers":{"column":"updated_at","after":"2026-12-07T09:58:00Z"},`+
			`"sales.orders":{"column":"changed","after":"2026-12-06T21:58:00"}}}` {
			t.Fatalf("Start = (%s, %v)", start.Cursor, err)
		}
		f.mu.Lock()
		f.datasets["sales"]["customers"].rows = append(f.datasets["sales"]["customers"].rows,
			[]any{"3", "Alan", strconv.FormatInt(time.Date(2026, 12, 7, 9, 59, 0, 0, time.UTC).UnixMicro(), 10), []any{}, nil, nil})
		f.datasets["sales"]["orders"].rows = append(f.datasets["sales"]["orders"].rows,
			[]any{"14", "3", "1", "2026-12-06", "2026-12-06T22:00:00", nil, nil, "1", nil, nil})
		f.now = f.now.Add(time.Hour)
		f.mu.Unlock()
		log := &mysqlChangeLog{}
		next, err := r.Changes(ctx, src, tables, start.Cursor, log)
		if err != nil || len(log.upserts(t, "sales.customers", "id")) != 1 || len(log.upserts(t, "sales.orders", "id")) != 1 {
			t.Fatalf("Changes = (%v, %v)", log.changes, err)
		}
		var params []string
		for _, req := range f.requests {
			for _, p := range req.QueryParameters {
				_, cast, _ := strings.Cut(req.Query, "CAST(@after AS ")
				params = append(params, strings.TrimSuffix(cast, ")")+" "+p.ParamValue["value"])
			}
		}
		if !slices.Equal(params, []string{"TIMESTAMP 2026-12-07 09:58:00+00:00", "DATETIME 2026-12-06 21:58:00"}) {
			t.Fatalf("params = %q", params)
		}
		if string(next) != `{"tables":{"sales.customers":{"column":"updated_at","after":"2026-12-07T10:58:00Z"},`+
			`"sales.orders":{"column":"changed","after":"2026-12-06T22:58:00"}}}` {
			t.Fatalf("next = %s", next)
		}
	})

	t.Run("compares a DATE cursor by day", func(t *testing.T) {
		f, r, src, tables := setup(t, `{"datasets":["sales"],"cursor_columns":{"sales.orders":"placed"}}`)
		log := &mysqlChangeLog{}
		next, err := r.Changes(ctx, src, tables, json.RawMessage(`{"tables":{"sales.orders":{"column":"placed","after":"2026-12-02"}}}`), log)
		if err != nil || len(log.upserts(t, "sales.orders", "id")) != 2 || string(next) != `{"tables":{"sales.orders":{"column":"placed","after":"2026-12-06"}}}` {
			t.Fatalf("Changes = (%s, %d, %v)", next, len(log.changes), err)
		}
		if r := f.requests[len(f.requests)-1]; !strings.HasSuffix(r.Query, "WHERE `placed` >= CAST(@after AS DATE)") || r.QueryParameters[0].ParamValue["value"] != "2026-12-02" {
			t.Fatalf("change query = %+v", r)
		}
	})

	t.Run("reads a table in full when its cursor is new, changed or unreadable, or it has no key", func(t *testing.T) {
		_, r, src, tables := setup(t, `{"datasets":["sales"],"cursor_columns":{"sales.orders":"id"}}`)
		// Discover refuses events' cursor, as it has no key; a key dropped
		// after setup still reads it in full.
		var s BigQuerySettings
		_ = json.Unmarshal(src.Settings, &s)
		s.CursorColumns["sales.events"] = "id"
		src.Settings, _ = json.Marshal(s)
		for name, cursor := range map[string]string{
			"new":        `{"tables":{}}`,
			"changed":    `{"tables":{"sales.orders":{"column":"customer_id","after":"1"},"sales.events":{"column":"body"}}}`,
			"unreadable": `{"tables":{"sales.orders":{"column":"id","after":"x"},"sales.events":{"column":"id","after":"1"}}}`,
		} {
			log := &mysqlChangeLog{}
			if _, err := r.Changes(ctx, src, tables, json.RawMessage(cursor), log); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if log.resets["sales.orders"] == "" || log.resets["sales.events"] == "" || len(log.changes) != 0 {
				t.Fatalf("%s: resets = %v, changes = %d", name, log.resets, len(log.changes))
			}
		}
		if _, err := r.Changes(ctx, src, tables, json.RawMessage(`[`), &mysqlChangeLog{}); !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("Changes of an unreadable cursor = %v", err)
		}
	})

	t.Run("refuses a cursor column that is gone or can't be compared", func(t *testing.T) {
		_, r, src, tables := setup(t, `{"datasets":["sales"]}`)
		src.Settings = json.RawMessage(`{"project":"acme-foundry","cursor_columns":{"sales.orders":"ratio"}}`)
		if _, err := r.Start(ctx, src, tables); err == nil || !strings.Contains(err.Error(), "choose a TIMESTAMP, DATETIME, DATE or INT64 column") {
			t.Fatalf("Start = %v", err)
		}
	})
}

func TestBigQueryParam(t *testing.T) {
	for _, tc := range []struct{ kind, after, typ, value string }{
		{bigqueryCursorInstant, "2026-12-07T09:58:00.5+02:00", "TIMESTAMP", "2026-12-07 07:58:00.5+00:00"},
		{bigqueryCursorWallclock, "2026-12-07T09:58:00.123456", "DATETIME", "2026-12-07 09:58:00.123456"},
		{bigqueryCursorDate, "2026-12-07", "DATE", "2026-12-07"},
		{bigqueryCursorInt, "-9223372036854775808", "INT64", "-9223372036854775808"},
	} {
		p, ok := bigqueryParamOf(tc.kind, tc.after)
		if !ok || p.Type != tc.typ || p.Value != tc.value {
			t.Errorf("%s %s = (%+v, %v)", tc.kind, tc.after, p, ok)
		}
	}
	for kind, after := range map[string]string{bigqueryCursorInstant: "2026-12-07", bigqueryCursorWallclock: "2026-12-07 09:00:00",
		bigqueryCursorDate: "2026-12-07T00:00:00", bigqueryCursorInt: "1.5", "other": "1"} {
		if _, ok := bigqueryParamOf(kind, after); ok {
			t.Errorf("%s %s reads as a cursor", kind, after)
		}
	}
}
