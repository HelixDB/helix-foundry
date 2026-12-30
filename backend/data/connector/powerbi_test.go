package connector

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	powerbiTestSecret = "pBi8Q~0123456789abcdefghijklmnopqrstuv"
	powerbiTestClient = "00000000-0000-0000-0000-0000000000b1"
	powerbiTestWS     = "aaaaaaaa-0000-0000-0000-000000000001"
	powerbiTestModel  = "11111111-2222-3333-4444-555555555555"
)

var powerbiTestSettings = json.RawMessage(`{"tenant_id":"contoso.onmicrosoft.com","client_id":"` + powerbiTestClient + `","workspaces":[]}`)

func powerbiSource() Source {
	return Source{Secret: powerbiTestSecret, Settings: powerbiTestSettings}
}

// pbiColumn is a fake model column: its name, INFO.VIEW.COLUMNS's DataType
// and whether it is the table's key.
type pbiColumn struct {
	name, typ string
	key       bool
}

type pbiTable struct {
	name    string
	private bool
	columns []pbiColumn
	rows    []map[string]any
}

type pbiRelationship struct{ from, fromColumn, to, toColumn, toCardinality string }

type pbiModel struct {
	id, name, created string
	rls               bool
	// noInfo refuses INFO.VIEW, as a model Power BI won't describe does.
	noInfo bool
	// status, when set, answers every query with it.
	status int
	// noCounts refuses the query that counts every table's rows, as a
	// DirectQuery source that is down does.
	noCounts bool
	// definition answers getDefinition: 0 is the operation's way, another
	// status that status; definitionFails fails the operation, and
	// definitionRuns never ends it.
	definition      int
	definitionFails bool
	definitionRuns  bool
	tables          []*pbiTable
	relationships   []pbiRelationship
	measures        []map[string]any
}

// powerbiFake plays Entra and the Power BI REST API: its token endpoint
// takes the test's client secret and answers numbered tokens; the API lists
// workspaces and models, and runs the DAX queries the kind sends over each
// model's tables.
type powerbiFake struct {
	t          *testing.T
	workspaces []powerbiWorkspace
	models     map[string][]*pbiModel // by workspace id

	mu sync.Mutex
	// maxRows cuts an answer of more rows, with Power BI's error.
	maxRows int
	// silentCut cuts an answer of more rows without a word, past a count.
	silentCut int
	// cutOnce cuts the next answer of more rows than it, with an error.
	cutOnce int
	// unauthorized answers the next requests 401.
	unauthorized int
	// limited answers the next requests 429 with Retry-After 1.
	limited int
	// onQuery runs before each DAX query, given how many ran before it.
	onQuery func(n int)
	tokens  int
	queries []string
	// lists counts the listings of workspaces and of their models.
	lists int
}

func newPowerBIFake(t *testing.T) (*powerbiFake, *powerbiKind) {
	t.Helper()
	savedQ, savedP, savedB := powerbiQueryInterval, powerbiInterval, retryBackoff
	powerbiQueryInterval, powerbiInterval = 0, 0
	retryBackoff = func(int, string) time.Duration { return 0 }
	t.Cleanup(func() { powerbiQueryInterval, powerbiInterval, retryBackoff = savedQ, savedP, savedB })
	savedPoll := powerbiOperationPoll
	powerbiOperationPoll = 0
	t.Cleanup(func() { powerbiOperationPoll = savedPoll })
	f := &powerbiFake{t: t, maxRows: 100_000, workspaces: []powerbiWorkspace{{ID: powerbiTestWS, Name: "Finance"}}, models: map[string][]*pbiModel{}}
	f.models[powerbiTestWS] = []*pbiModel{salesModel()}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, &powerbiKind{api: srv.URL + "/v1.0/myorg", fabric: srv.URL + "/fabric/v1", login: srv.URL + "/login", http: srv.Client()}
}

// salesModel is a small model: customers (keyed), orders referencing them
// with a fixed decimal amount, a private date table and two measures.
func salesModel() *pbiModel {
	return &pbiModel{id: powerbiTestModel, name: "Sales & Ops", created: "2026-01-01T00:00:00Z",
		tables: []*pbiTable{
			{name: "Customers", columns: []pbiColumn{{name: "CustomerID", typ: "Int64", key: true}, {name: "Name", typ: "String"}},
				rows: []map[string]any{{"CustomerID": 1, "Name": "Ada"}, {"CustomerID": 2, "Name": "Grace"}}},
			{name: "Orders", columns: []pbiColumn{{name: "OrderID", typ: "Int64"}, {name: "CustomerID", typ: "Int64"},
				{name: "Amount", typ: "Decimal"}, {name: "Placed", typ: "DateTime"}},
				rows: []map[string]any{
					{"OrderID": 9007199254740993, "CustomerID": 1, "Amount": json.Number("12.3400"), "Placed": "2026-03-01T10:00:00"},
					{"OrderID": 2, "CustomerID": 2, "Amount": nil, "Placed": nil},
				}},
			{name: "LocalDateTable_1234", private: true, columns: []pbiColumn{{name: "Date", typ: "DateTime"}}},
			{name: "Measures"},
		},
		relationships: []pbiRelationship{{from: "Orders", fromColumn: "CustomerID", to: "Customers", toColumn: "customerid", toCardinality: "One"}},
		// Through Execute Queries, INFO.VIEW leaves a measure's DAX out.
		measures: []map[string]any{
			{"[Table]": "Orders", "[Name]": "Revenue", "[Expression]": nil, "[FormatString]": "\\$#,0.00", "[IsHidden]": false, "[State]": "Ready"},
			{"[Table]": "Orders", "[Name]": "Big orders", "[Expression]": nil, "[IsHidden]": true, "[State]": "Ready"},
		},
	}
}

func (f *powerbiFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	status, body, header := f.serve(r)
	w.Header().Set("Content-Type", "application/json")
	for k, v := range header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (f *powerbiFake) serve(r *http.Request) (int, string, map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, "/login/") {
		if err := r.ParseForm(); err != nil || r.PostForm.Get("grant_type") != "client_credentials" ||
			r.PostForm.Get("scope") != powerbiScope && r.PostForm.Get("scope") != powerbiFabricScope ||
			r.PostForm.Get("client_id") != powerbiTestClient || r.URL.Path != "/login/contoso.onmicrosoft.com/oauth2/v2.0/token" {
			f.t.Errorf("token request %s = %v, %v", r.URL.Path, r.PostForm, err)
		}
		if scope := r.PostForm.Get("scope"); scope == powerbiFabricScope {
			f.tokens++
			return 200, `{"access_token":"tok-fabric","token_type":"Bearer","expires_in":3600}`, nil
		}
		if r.PostForm.Get("client_secret") != powerbiTestSecret {
			return 401, `{"error":"invalid_client","error_description":"AADSTS7000215: Invalid client secret provided."}`, nil
		}
		f.tokens++
		return 200, fmt.Sprintf(`{"access_token":"tok-%d","token_type":"Bearer","expires_in":3600}`, f.tokens), nil
	}
	if got := r.Header.Get("Authorization"); !strings.HasPrefix(got, "Bearer tok-") {
		f.t.Errorf("%s: Authorization = %q", r.URL, got)
	}
	if f.unauthorized > 0 {
		f.unauthorized--
		return 401, `{"error":{"code":"PowerBINotAuthorizedException","pbi.error":{"code":"PowerBINotAuthorizedException","details":[]}}}`, nil
	}
	if f.limited > 0 {
		f.limited--
		return 429, `{}`, map[string]string{"Retry-After": "1"}
	}
	if strings.HasPrefix(r.URL.Path, "/fabric/v1/") {
		return f.fabric(r, strings.TrimPrefix(r.URL.Path, "/fabric/v1"))
	}
	path := strings.TrimPrefix(r.URL.Path, "/v1.0/myorg")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && path == "/groups":
		f.lists++
		top, _ := strconv.Atoi(r.URL.Query().Get("$top"))
		skip, _ := strconv.Atoi(r.URL.Query().Get("$skip"))
		page := f.workspaces[min(skip, len(f.workspaces)):min(skip+top, len(f.workspaces))]
		b, _ := json.Marshal(map[string]any{"value": append([]powerbiWorkspace{}, page...)})
		return 200, string(b), nil
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "groups" && parts[2] == "datasets":
		f.lists++
		var list []map[string]any
		for _, m := range f.models[parts[1]] {
			list = append(list, map[string]any{"id": strings.ToUpper(m.id), "name": m.name, "createdDate": m.created, "isRefreshable": true,
				"isEffectiveIdentityRequired": m.rls, "configuredBy": "owner@example.com", "webUrl": "https://app.powerbi.com/x"})
		}
		b, _ := json.Marshal(map[string]any{"value": append([]map[string]any{}, list...)})
		return 200, string(b), nil
	case r.Method == http.MethodPost && len(parts) == 5 && parts[4] == "executeQueries":
		var m *pbiModel
		for _, candidate := range f.models[parts[1]] {
			if candidate.id == parts[3] {
				m = candidate
			}
		}
		if m == nil {
			return 404, `{"error":{"code":"PowerBIEntityNotFound"}}`, nil
		}
		var req struct {
			Queries    []struct{ Query string }
			Serializer struct {
				IncludeNulls bool `json:"includeNulls"`
			} `json:"serializerSettings"`
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &req); err != nil || len(req.Queries) != 1 || !req.Serializer.IncludeNulls {
			f.t.Errorf("executeQueries body %s", body)
		}
		if f.onQuery != nil {
			f.onQuery(len(f.queries))
		}
		f.queries = append(f.queries, req.Queries[0].Query)
		if m.status != 0 {
			return m.status, `{"error":{"code":"Forbidden","message":"the app has no Build permission"}}`, nil
		}
		return f.run(m, req.Queries[0].Query)
	}
	f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
	return 404, `{}`, nil
}

// fabric plays Fabric's getDefinition, its operation and its result: a
// TMSL model.bim of the model's measures, one expression as an array of
// lines.
func (f *powerbiFake) fabric(r *http.Request, path string) (int, string, map[string]string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	var m *pbiModel
	switch {
	case r.Method == http.MethodPost && len(parts) == 5 && parts[4] == "getDefinition" && r.URL.Query().Get("format") == "TMSL":
		for _, candidate := range f.models[parts[1]] {
			if candidate.id == parts[3] {
				m = candidate
			}
		}
		switch {
		case m == nil:
			return 404, `{"errorCode":"ItemNotFound"}`, nil
		case m.definition == http.StatusBadRequest:
			return m.definition, `{"requestId":"r1","errorCode":"OperationNotSupportedForItem","message":"Operation not supported for requested item"}`, nil
		case m.definition != 0:
			return m.definition, `{"errorCode":"InsufficientPrivileges","message":"The caller does not have sufficient permissions"}`, nil
		}
		f.queries = append(f.queries, "getDefinition "+m.id)
		return 202, "", map[string]string{"x-ms-operation-id": "0000aaaa-0000-0000-0000-" + m.id[24:], "Location": "https://wabi-elsewhere.analysis.windows.net/op"}
	case r.Method == http.MethodGet && len(parts) >= 2 && parts[0] == "operations":
		for _, models := range f.models {
			for _, candidate := range models {
				if strings.HasSuffix(parts[1], candidate.id[24:]) {
					m = candidate
				}
			}
		}
		if len(parts) == 2 {
			if m.definitionFails {
				return 200, `{"status":"Failed","error":{"errorCode":"OperationFailed","message":"the model can't be exported"}}`, nil
			}
			if m.definitionRuns {
				return 200, `{"status":"Running","percentComplete":50}`, nil
			}
			return 200, `{"status":"Succeeded","percentComplete":100}`, nil
		}
		var tables []map[string]any
		for _, t := range m.tables {
			var measures []map[string]any
			for _, measure := range m.measures {
				if measure["[Table]"] == t.name {
					var expression any = "CALCULATE(SUM(Orders[Amount]), Orders[Amount] > 100)"
					if measure["[Name]"] == "Revenue" {
						expression = []string{"SUM(", "  Orders[Amount]", ")"}
					}
					measures = append(measures, map[string]any{"name": strings.ToLower(measure["[Name]"].(string)), "expression": expression})
				}
			}
			tables = append(tables, map[string]any{"name": t.name, "measures": measures})
		}
		bim, _ := json.Marshal(map[string]any{"compatibilityLevel": 1604, "model": map[string]any{"tables": tables}})
		body, _ := json.Marshal(map[string]any{"definition": map[string]any{"parts": []any{
			map[string]any{"path": "definition.pbism", "payload": base64.StdEncoding.EncodeToString([]byte("{}")), "payloadType": "InlineBase64"},
			map[string]any{"path": "model.bim", "payload": base64.StdEncoding.EncodeToString(bim), "payloadType": "InlineBase64"},
		}}})
		return 200, string(body), nil
	}
	f.t.Errorf("unexpected Fabric request %s %s", r.Method, r.URL)
	return 404, `{}`, nil
}

func daxError(message string) (int, string, map[string]string) {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"code": "DatasetExecuteQueriesError",
		"pbi.error": map[string]any{"code": "DatasetExecuteQueriesError", "details": []map[string]any{
			{"code": "DetailsMessage", "detail": map[string]any{"type": 1, "value": message}}}}}})
	return 400, string(b), nil
}

var (
	pbiCountRE    = regexp.MustCompile(`^EVALUATE ROW\("rows", COUNTROWS\('((?:[^']|'')*)'\)\)$`)
	pbiCountsRE   = regexp.MustCompile(`ROW\("table", "((?:[^"]|"")*)", "rows", COUNTROWS\('((?:[^']|'')*)'\)\)`)
	pbiDistinctRE = regexp.MustCompile(`"c(\d+)", DISTINCTCOUNTNOBLANK\('((?:[^']|'')*)'\[((?:[^\]]|\]\])*)\]\)`)
	pbiWholeRE    = regexp.MustCompile(`^EVALUATE '((?:[^']|'')*)'$`)
	pbiBlanksRE   = regexp.MustCompile(`^EVALUATE FILTER\('((?:[^']|'')*)', ISBLANK\('(?:[^']|'')*'\[((?:[^\]]|\]\])*)\]\)\)$`)
	pbiPageRE     = regexp.MustCompile(`^EVALUATE TOPN\((\d+), FILTER\('((?:[^']|'')*)', NOT ISBLANK\('(?:[^']|'')*'\[((?:[^\]]|\]\])*)\]\)(?: && '(?:[^']|'')*'\[(?:[^\]]|\]\])*\] > (.+))?\), '(?:[^']|'')*'\[(?:[^\]]|\]\])*\], ASC\) ORDER BY '(?:[^']|'')*'\[(?:[^\]]|\]\])*\] ASC$`)
)

func (m *pbiModel) table(name string) *pbiTable {
	for _, t := range m.tables {
		if strings.EqualFold(t.name, name) {
			return t
		}
	}
	return nil
}

// pbiCompare orders two values as DAX does: text case aside.
func pbiCompare(a, b any) int {
	if a, ok := a.(string); ok {
		return strings.Compare(strings.ToLower(a), strings.ToLower(fmt.Sprint(b)))
	}
	x, _ := strconv.ParseFloat(fmt.Sprint(a), 64)
	y, _ := strconv.ParseFloat(fmt.Sprint(b), 64)
	return cmp.Compare(x, y)
}

func (f *powerbiFake) run(m *pbiModel, dax string) (int, string, map[string]string) {
	unquote := func(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "''", "'"), "]]", "]") }
	info := strings.HasPrefix(dax, "EVALUATE INFO.VIEW.")
	if info && m.noInfo {
		return daxError("Query (1, 10) The function INFO.VIEW.TABLES isn't supported in this context.")
	}
	var rows []map[string]any
	keyed := func(t *pbiTable, row map[string]any) map[string]any {
		out := map[string]any{}
		for _, c := range t.columns {
			out[t.name+"["+c.name+"]"] = row[c.name]
		}
		return out
	}
	switch {
	case dax == "EVALUATE INFO.VIEW.TABLES()":
		for i, t := range m.tables {
			rows = append(rows, map[string]any{"[ID]": i, "[Name]": t.name, "[IsHidden]": false, "[IsPrivate]": t.private})
		}
	case dax == "EVALUATE INFO.VIEW.COLUMNS()":
		for _, t := range m.tables {
			rows = append(rows, map[string]any{"[Table]": t.name, "[Name]": "RowNumber-2662979B", "[DataType]": "Int64", "[DataCategory]": "RowNumber", "[Type]": "RowNumber"})
			for _, c := range t.columns {
				rows = append(rows, map[string]any{"[Table]": t.name, "[Name]": c.name, "[DataType]": c.typ, "[IsKey]": c.key, "[IsNullable]": !c.key, "[Type]": "Data"})
			}
		}
	case dax == "EVALUATE INFO.VIEW.RELATIONSHIPS()":
		for _, rel := range m.relationships {
			rows = append(rows, map[string]any{"[FromTable]": rel.from, "[FromColumn]": rel.fromColumn, "[FromCardinality]": "Many",
				"[ToTable]": rel.to, "[ToColumn]": rel.toColumn, "[ToCardinality]": rel.toCardinality})
		}
	case dax == "EVALUATE INFO.VIEW.MEASURES()":
		rows = m.measures
	case dax == "EVALUATE COLUMNSTATISTICS()":
		for _, t := range m.tables {
			rows = append(rows, map[string]any{"[Table Name]": t.name, "[Column Name]": "RowNumber-2662979B", "[Cardinality]": len(t.rows)})
			for _, c := range t.columns {
				rows = append(rows, map[string]any{"[Table Name]": t.name, "[Column Name]": c.name, "[Cardinality]": len(t.rows)})
			}
		}
	case pbiCountRE.MatchString(dax):
		t := m.table(unquote(pbiCountRE.FindStringSubmatch(dax)[1]))
		if t == nil {
			return daxError("Cannot find table")
		}
		count := any(len(t.rows))
		if len(t.rows) == 0 {
			count = nil // COUNTROWS of an empty table is BLANK
		}
		rows = append(rows, map[string]any{"[rows]": count})
	case strings.Contains(dax, `ROW("table", `) && m.noCounts:
		return daxError("OLE DB or ODBC error: the source is unreachable")
	case strings.Contains(dax, `ROW("table", `):
		for _, sub := range pbiCountsRE.FindAllStringSubmatch(dax, -1) {
			t := m.table(unquote(sub[2]))
			rows = append(rows, map[string]any{"[table]": strings.ReplaceAll(sub[1], `""`, `"`), "[rows]": len(t.rows)})
		}
	case strings.Contains(dax, "DISTINCTCOUNTNOBLANK"):
		row := map[string]any{}
		for _, sub := range pbiDistinctRE.FindAllStringSubmatch(dax, -1) {
			t, column := m.table(unquote(sub[2])), unquote(sub[3])
			seen := map[string]bool{}
			for _, r := range t.rows {
				if v := r[column]; v != nil {
					seen[strings.ToLower(fmt.Sprint(v))] = true
				}
			}
			row["[c"+sub[1]+"]"] = len(seen)
		}
		rows = append(rows, row)
	case pbiWholeRE.MatchString(dax):
		t := m.table(unquote(pbiWholeRE.FindStringSubmatch(dax)[1]))
		for _, r := range t.rows {
			rows = append(rows, keyed(t, r))
		}
	case pbiBlanksRE.MatchString(dax):
		sub := pbiBlanksRE.FindStringSubmatch(dax)
		t, column := m.table(unquote(sub[1])), unquote(sub[2])
		for _, r := range t.rows {
			if r[column] == nil {
				rows = append(rows, keyed(t, r))
			}
		}
	case pbiPageRE.MatchString(dax):
		sub := pbiPageRE.FindStringSubmatch(dax)
		n, _ := strconv.Atoi(sub[1])
		t, column, after := m.table(unquote(sub[2])), unquote(sub[3]), sub[4]
		var from any
		if after != "" {
			if strings.HasPrefix(after, `"`) {
				from = strings.ReplaceAll(after[1:len(after)-1], `""`, `"`)
			} else {
				from = json.Number(after)
			}
		}
		var match []map[string]any
		for _, r := range t.rows {
			if r[column] != nil && (from == nil || pbiCompare(r[column], from) > 0) {
				match = append(match, r)
			}
		}
		slices.SortStableFunc(match, func(a, b map[string]any) int { return pbiCompare(a[column], b[column]) })
		// TOPN keeps every row tied with its last.
		for i, r := range match {
			if i >= n && pbiCompare(r[column], match[n-1][column]) != 0 {
				break
			}
			rows = append(rows, keyed(t, r))
		}
	default:
		return daxError("the fake can't run " + dax)
	}
	var cut map[string]any
	switch {
	case f.cutOnce > 0 && len(rows) > f.cutOnce:
		rows, cut, f.cutOnce = rows[:f.cutOnce], map[string]any{"code": "Truncated", "message": "The query result exceeded 15 MB"}, 0
	case len(rows) > f.maxRows:
		rows, cut = rows[:f.maxRows], map[string]any{"code": "TooManyRows", "message": fmt.Sprintf("More than %d rows in a query result", f.maxRows)}
	case f.silentCut > 0 && len(rows) > f.silentCut && !info:
		rows = rows[:f.silentCut]
	}
	table := map[string]any{"rows": append([]map[string]any{}, rows...)}
	if cut != nil {
		table["error"] = cut
	}
	b, _ := json.Marshal(map[string]any{"results": []any{map[string]any{"tables": []any{table}}}})
	return 200, string(b), nil
}

// pbiRows records what a sync writes.
type pbiRows struct{ rows []string }

func (r *pbiRows) Write(row map[string]any) error {
	b, err := json.Marshal(row)
	r.rows = append(r.rows, string(b))
	return err
}

func (r *pbiRows) WriteJSON(row []byte) error {
	r.rows = append(r.rows, string(row))
	return nil
}

func TestPowerBIPrepare(t *testing.T) {
	k := &powerbiKind{}
	t.Run("normalizes the IDs and takes a workspace's address", func(t *testing.T) {
		got, err := k.Prepare(Source{Secret: " " + powerbiTestSecret + " ", Settings: json.RawMessage(`{"tenant_id":" Contoso.onmicrosoft.com ",
			"client_id":"` + strings.ToUpper(powerbiTestClient) + `","workspaces":["https://app.powerbi.com/groups/AAAAAAAA-0000-0000-0000-000000000001/list?experience=power-bi",
			"aaaaaaaa-0000-0000-0000-000000000001","bbbbbbbb-0000-0000-0000-000000000002"],"tables":[" semantic_models ","semantic_models",""]}`)})
		want := `{"tenant_id":"contoso.onmicrosoft.com","client_id":"` + powerbiTestClient + `","workspaces":["aaaaaaaa-0000-0000-0000-000000000001",` +
			`"bbbbbbbb-0000-0000-0000-000000000002"],"tables":["semantic_models"]}`
		if err != nil || string(got) != want {
			t.Fatalf("Prepare = %s, %v; want %s", got, err, want)
		}
	})
	t.Run("stores no workspaces as an empty list", func(t *testing.T) {
		got, err := k.Prepare(Source{Secret: powerbiTestSecret, Settings: json.RawMessage(`{"tenant_id":"d6947c02-e935-4227-984b-08c97e029b5d","client_id":"` + powerbiTestClient + `"}`)})
		if err != nil || !strings.Contains(string(got), `"workspaces":[]`) || strings.Contains(string(got), "tables") {
			t.Fatalf("Prepare = %s, %v", got, err)
		}
	})
	for name, c := range map[string]struct{ secret, settings, want string }{
		"a secret's ID":       {"5f3c2a1b-0000", `{"tenant_id":"contoso.com","client_id":"` + powerbiTestClient + `"}`, "client secret's value"},
		"a secret with space": {"abc def ghi jkl mno pqr", `{"tenant_id":"contoso.com","client_id":"` + powerbiTestClient + `"}`, "client secret's value"},
		"no tenant":           {powerbiTestSecret, `{"client_id":"` + powerbiTestClient + `"}`, "directory (tenant) ID"},
		"a tenant URL":        {powerbiTestSecret, `{"tenant_id":"https://contoso.com","client_id":"` + powerbiTestClient + `"}`, "directory (tenant) ID"},
		"a client name":       {powerbiTestSecret, `{"tenant_id":"contoso.com","client_id":"foundry"}`, "application (client) ID"},
		"an unknown field":    {powerbiTestSecret, `{"tenant_id":"contoso.com","client_id":"` + powerbiTestClient + `","sites":[]}`, "takes only"},
		"a workspace name":    {powerbiTestSecret, `{"tenant_id":"contoso.com","client_id":"` + powerbiTestClient + `","workspaces":["Finance"]}`, `"Finance" is neither`},
		"another site's URL":  {powerbiTestSecret, `{"tenant_id":"contoso.com","client_id":"` + powerbiTestClient + `","workspaces":["http://app.powerbi.com/groups/aaaaaaaa-0000-0000-0000-000000000001"]}`, "is neither"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := k.Prepare(Source{Secret: c.secret, Settings: json.RawMessage(c.settings)})
			var invalidErr *InvalidError
			if !errors.As(err, &invalidErr) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Prepare = %v, want an InvalidError saying %q", err, c.want)
			}
			if strings.Contains(err.Error(), c.secret) && c.secret != powerbiTestSecret {
				t.Fatalf("the error carries the secret: %v", err)
			}
		})
	}
	t.Run("refuses more workspaces than it reads", func(t *testing.T) {
		var ids []string
		for i := range powerbiMaxWorkspaces + 1 {
			ids = append(ids, fmt.Sprintf(`"aaaaaaaa-0000-0000-0000-%012d"`, i))
		}
		_, err := k.Prepare(Source{Secret: powerbiTestSecret, Settings: json.RawMessage(`{"tenant_id":"contoso.com","client_id":"` + powerbiTestClient +
			`","workspaces":[` + strings.Join(ids, ",") + `]}`)})
		if err == nil || !strings.Contains(err.Error(), "at most 100 workspaces") {
			t.Fatalf("Prepare = %v", err)
		}
	})
}

func TestPowerBIKind(t *testing.T) {
	k := &powerbiKind{}
	if target, err := k.Target(powerbiTestSettings); err != nil || target != "contoso.onmicrosoft.com/"+powerbiTestClient {
		t.Fatalf("Target = %q, %v", target, err)
	}
	if _, err := k.Target(json.RawMessage(`[]`)); err == nil {
		t.Fatal("Target of malformed settings succeeded")
	}
	if hint := k.Hint(powerbiTestSecret); hint != "pBi…" || k.Hint("short") != "…" {
		t.Fatalf("Hint = %q", hint)
	}
	if k.MinInterval(Source{}) != time.Hour {
		t.Fatalf("MinInterval = %s", k.MinInterval(Source{}))
	}
	kind, err := NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}).Kind("powerbi")
	if err != nil || kind.DisplayName() != "Power BI" || kind.(*powerbiKind).api != "https://api.powerbi.com/v1.0/myorg" {
		t.Fatalf("catalog's powerbi = %v, %v", kind, err)
	}
	if _, err := k.Discover(context.Background(), Source{Secret: powerbiTestSecret, Settings: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("Discover of settings without IDs succeeded")
	}
}

func TestPowerBIDiscover(t *testing.T) {
	t.Run("lists the models' tables with their columns, keys and relationships", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		d, err := k.Discover(context.Background(), powerbiSource())
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tbl := range d.Tables {
			names = append(names, tbl.Name)
		}
		want := []string{"semantic_models", "measures", "sales_ops__11111111.Customers", "sales_ops__11111111.Orders"}
		if !slices.Equal(names, want) {
			t.Fatalf("tables = %v, want %v", names, want)
		}
		customers, orders := d.Tables[2], d.Tables[3]
		if !slices.Equal(customers.PrimaryKey, []string{"CustomerID"}) || len(customers.Columns) != 2 || customers.Columns[0].Type != "Int64" ||
			customers.Columns[0].Nullable || customers.EstimatedRows == nil || *customers.EstimatedRows != 2 {
			t.Fatalf("customers = %+v", customers)
		}
		wantFK := []ForeignKey{{Column: "CustomerID", ReferencedTable: "sales_ops__11111111.Customers", ReferencedColumn: "CustomerID"}}
		if !slices.Equal(orders.ForeignKeys, wantFK) || len(orders.PrimaryKey) != 0 || orders.Columns[2].Type != "Decimal" {
			t.Fatalf("orders = %+v", orders)
		}
		if measures := d.Tables[1]; !slices.Equal(measures.ForeignKeys, []ForeignKey{{Column: "model_id", ReferencedTable: "semantic_models", ReferencedColumn: "id"}}) {
			t.Fatalf("measures = %+v", measures)
		}
		if len(d.Unavailable) != 0 || len(d.Warnings) != 0 {
			t.Fatalf("unavailable %v, warnings %v", d.Unavailable, d.Warnings)
		}
		if slices.Contains(f.queries, "EVALUATE INFO.VIEW.MEASURES()") {
			t.Fatalf("Discover evaluated the measures: %v", f.queries)
		}
	})
	t.Run("lists a model that won't count its rows, without counts", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.models[powerbiTestWS][0].noCounts = true
		d, err := k.Discover(context.Background(), powerbiSource())
		if err != nil || len(d.Tables) != 4 || d.Tables[2].EstimatedRows != nil {
			t.Fatalf("Discover = %+v, %v", d, err)
		}
	})
	t.Run("counts no rows for a sync", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		src := powerbiSource()
		src.ForSync = true
		d, err := k.Discover(context.Background(), src)
		if err != nil || d.Tables[2].EstimatedRows != nil || len(f.queries) != 3 {
			t.Fatalf("Discover = %v, queries %v", err, f.queries)
		}
	})
	t.Run("leaves out models with row-level security or that refuse the app, saying why", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.models[powerbiTestWS] = append(f.models[powerbiTestWS],
			&pbiModel{id: "22222222-0000-0000-0000-000000000000", name: "HR", created: "2026-02-01", rls: true},
			&pbiModel{id: "33333333-0000-0000-0000-000000000000", name: "Board", created: "2026-03-01", status: http.StatusForbidden})
		d, err := k.Discover(context.Background(), powerbiSource())
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Unavailable) != 2 || d.Unavailable[0].Name != "Finance / HR" || !strings.Contains(d.Unavailable[0].Reason, "row-level security") ||
			d.Unavailable[1].Name != "Finance / Board" || !strings.Contains(d.Unavailable[1].Reason, "Build permission") {
			t.Fatalf("unavailable = %+v", d.Unavailable)
		}
	})
	t.Run("reads a model INFO.VIEW won't describe through COLUMNSTATISTICS, and says what that leaves out", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.models[powerbiTestWS][0].noInfo = true
		d, err := k.Discover(context.Background(), powerbiSource())
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tbl := range d.Tables {
			names = append(names, tbl.Name)
		}
		// COLUMNSTATISTICS can't tell Power BI's own tables but by name.
		want := []string{"semantic_models", "sales_ops__11111111.Customers", "sales_ops__11111111.LocalDateTable_1234", "sales_ops__11111111.Orders"}
		if !slices.Equal(names[:2], want[:2]) || len(d.Tables[1].Columns) != 2 || d.Tables[1].Columns[0].Type != "" || len(d.Warnings) != 1 ||
			!strings.Contains(d.Warnings[0], "1 of 1 semantic models") {
			t.Fatalf("tables %v (%+v), warnings %v", names, d.Tables, d.Warnings)
		}
		if slices.Contains(names, want[2]) {
			t.Fatalf("a private date table is listed: %v", names)
		}
	})
	t.Run("names two models of one name apart, and keeps a model's names when another arrives", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		second := salesModel()
		second.id, second.created = "99999999-2222-3333-4444-555555555555", "2025-06-01"
		f.workspaces = append(f.workspaces, powerbiWorkspace{ID: "aaaaaaaa-0000-0000-0000-000000000002", Name: "Ops"})
		f.models["aaaaaaaa-0000-0000-0000-000000000002"] = []*pbiModel{second}
		d, err := k.Discover(context.Background(), powerbiSource())
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tbl := range d.Tables {
			names = append(names, tbl.Name)
		}
		if !slices.Contains(names, "sales_ops__11111111.Orders") || !slices.Contains(names, "sales_ops__99999999.Orders") || len(names) != 6 {
			t.Fatalf("tables = %v", names)
		}
	})
	t.Run("reads only the named workspaces", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.workspaces = append(f.workspaces, powerbiWorkspace{ID: "aaaaaaaa-0000-0000-0000-000000000002", Name: "Ops"})
		src := powerbiSource()
		src.Settings = json.RawMessage(`{"tenant_id":"contoso.onmicrosoft.com","client_id":"` + powerbiTestClient + `","workspaces":["aaaaaaaa-0000-0000-0000-000000000002"]}`)
		if _, err := k.Discover(context.Background(), src); err == nil || !strings.Contains(err.Error(), "no semantic model with a table") {
			t.Fatalf("Discover = %v", err)
		}
		src.Settings = json.RawMessage(`{"tenant_id":"contoso.onmicrosoft.com","client_id":"` + powerbiTestClient + `","workspaces":["aaaaaaaa-0000-0000-0000-000000000003"]}`)
		if _, err := k.Discover(context.Background(), src); err == nil || !strings.Contains(err.Error(), "isn't in workspace aaaaaaaa-0000-0000-0000-000000000003") {
			t.Fatalf("Discover = %v", err)
		}
	})
	t.Run("pages the workspaces", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		for i := range powerbiWorkspacePage {
			f.workspaces = append(f.workspaces, powerbiWorkspace{ID: fmt.Sprintf("cccccccc-0000-0000-0000-%012d", i), Name: "Empty"})
		}
		c, _ := k.client(powerbiSource())
		got, err := c.workspaces(context.Background())
		if err != nil || len(got) != powerbiWorkspacePage+1 {
			t.Fatalf("workspaces = %d, %v", len(got), err)
		}
	})
	t.Run("refuses an app in no workspace rather than publish nothing", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.workspaces = nil
		if _, err := k.Discover(context.Background(), powerbiSource()); err == nil || !strings.Contains(err.Error(), "in no Power BI workspace") {
			t.Fatalf("Discover = %v", err)
		}
	})
	t.Run("refuses when no model can be read, with the first one's reason", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.models[powerbiTestWS][0].status = http.StatusForbidden
		if _, err := k.Discover(context.Background(), powerbiSource()); err == nil || !strings.Contains(err.Error(), "can read no semantic model") ||
			!strings.Contains(err.Error(), "Contributor") {
			t.Fatalf("Discover = %v", err)
		}
	})
	t.Run("refuses a chosen table it doesn't have", func(t *testing.T) {
		_, k := newPowerBIFake(t)
		src := powerbiSource()
		src.Settings = json.RawMessage(`{"tenant_id":"contoso.onmicrosoft.com","client_id":"` + powerbiTestClient + `","workspaces":[],"tables":["sales.Nope"]}`)
		var invalidErr *InvalidError
		if _, err := k.Discover(context.Background(), src); !errors.As(err, &invalidErr) {
			t.Fatalf("Discover = %v", err)
		}
	})
	t.Run("lists past its table cap as unavailable", func(t *testing.T) {
		_, k := newPowerBIFake(t)
		saved := powerbiMaxTables
		powerbiMaxTables = 1
		t.Cleanup(func() { powerbiMaxTables = saved })
		d, err := k.Discover(context.Background(), powerbiSource())
		if err != nil || len(d.Tables) != 3 || len(d.Unavailable) != 1 || d.Unavailable[0].Name != "sales_ops__11111111.Orders" {
			t.Fatalf("Discover = %+v, %v", d, err)
		}
	})
}

func TestPowerBIRefusals(t *testing.T) {
	t.Run("a rejected client secret is an AuthError and never echoes it", func(t *testing.T) {
		_, k := newPowerBIFake(t)
		src := powerbiSource()
		src.Secret = "wrong8Q~0123456789abcdefghijklmnopqrst"
		_, err := k.Discover(context.Background(), src)
		var rejected *AuthError
		if !errors.As(err, &rejected) || rejected.Provider != "Power BI" || strings.Contains(err.Error(), src.Secret) {
			t.Fatalf("Discover = %v", err)
		}
		if _, err := k.Sync(context.Background(), src, Table{Name: powerbiModelsTable}, &pbiRows{}); !errors.As(err, &rejected) {
			t.Fatalf("Sync = %v", err)
		}
	})
	t.Run("a 401 after a new token is the tenant setting, not the credential", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.unauthorized = 2
		_, err := k.Discover(context.Background(), powerbiSource())
		var rejected *AuthError
		if err == nil || errors.As(err, &rejected) || !strings.Contains(err.Error(), "Service principals can call Fabric public APIs") || f.tokens != 2 {
			t.Fatalf("Discover = %v after %d tokens", err, f.tokens)
		}
	})
	t.Run("a 401 a new token cures goes on", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.unauthorized = 1
		if _, err := k.Discover(context.Background(), powerbiSource()); err != nil || f.tokens != 2 {
			t.Fatalf("Discover = %v after %d tokens", err, f.tokens)
		}
	})
	t.Run("waits out a rate limit", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.limited = maxRetries
		if _, err := k.Discover(context.Background(), powerbiSource()); err != nil {
			t.Fatal(err)
		}
		f.limited = maxRetries + 1
		_, err := k.Discover(context.Background(), powerbiSource())
		if err == nil || !strings.Contains(err.Error(), "limiting this app's requests") {
			t.Fatalf("Discover = %v", err)
		}
		liftsIn(t, err, time.Second)
	})
	t.Run("a model gone since discovery fails its table's sync", func(t *testing.T) {
		_, k := newPowerBIFake(t)
		_, err := k.Sync(context.Background(), powerbiSource(), Table{Name: "gone__00000000.Orders"}, &pbiRows{})
		if err == nil || !strings.Contains(err.Error(), "no longer in a workspace the app reads") {
			t.Fatalf("Sync = %v", err)
		}
	})
}

// A sync discovers, then reads each table with Sync: they share the
// discovery's sign-in and its listing of the workspaces and their models,
// rather than each signing in and listing every workspace again.
func TestPowerBIReadListsOnce(t *testing.T) {
	f, k := newPowerBIFake(t)
	f.workspaces = append(f.workspaces, powerbiWorkspace{ID: "aaaaaaaa-0000-0000-0000-000000000002", Name: "Ops"})
	src := powerbiSource()
	src.ForSync, src.ConnectorID = true, "conn_1"
	d, err := k.Discover(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range d.Tables {
		if _, err := k.Sync(context.Background(), src, table, &pbiRows{}); err != nil {
			t.Fatalf("Sync %s = %v", table.Name, err)
		}
	}
	// One workspaces listing and one models listing per workspace; one
	// Power BI token and one Fabric token, for the measures' definition.
	if len(d.Tables) != 4 || f.lists != 3 || f.tokens != 2 {
		t.Fatalf("%d tables read with %d listings and %d tokens", len(d.Tables), f.lists, f.tokens)
	}
	// The next sync's Discover lists again, and so does another connector's read.
	if _, err := k.Discover(context.Background(), src); err != nil || f.lists != 6 {
		t.Fatalf("Discover = %v after %d listings", err, f.lists)
	}
	other := src
	other.ConnectorID = "conn_2"
	if _, err := k.Sync(context.Background(), other, Table{Name: powerbiModelsTable}, &pbiRows{}); err != nil || f.lists != 9 {
		t.Fatalf("Sync = %v after %d listings", err, f.lists)
	}
}

// A run holds the app's client and so its secret: a test of the connection
// (a Discover not ForSync) keeps none, since no Sync reads after it, and a
// sync's is dropped once its TTL is up, though nothing reads again.
func TestPowerBIRunsAreNotKept(t *testing.T) {
	f, k := newPowerBIFake(t)
	src := powerbiSource()
	src.ConnectorID = "conn_1"
	held := func() int {
		k.mu.Lock()
		defer k.mu.Unlock()
		return len(k.runs)
	}
	if _, err := k.Discover(context.Background(), src); err != nil || held() != 0 {
		t.Fatalf("a test's Discover = %v, keeping %d runs", err, held())
	}
	// A Sync after a test lists again, as a sync's own.
	lists := f.lists
	if _, err := k.Sync(context.Background(), src, Table{Name: powerbiModelsTable}, &pbiRows{}); err != nil || f.lists == lists {
		t.Fatalf("Sync = %v after %d listings", err, f.lists)
	}
	k.mu.Lock()
	k.runs = nil
	k.mu.Unlock()
	k.runTTL = 50 * time.Millisecond
	src.ForSync = true
	if _, err := k.Discover(context.Background(), src); err != nil || held() != 1 {
		t.Fatalf("a sync's Discover = %v, keeping %d runs", err, held())
	}
	for deadline := time.Now().Add(5 * time.Second); held() != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a sync's run outlived its TTL")
		}
	}
	// Past it, a Sync lists again.
	lists = f.lists
	if _, err := k.Sync(context.Background(), src, Table{Name: powerbiModelsTable}, &pbiRows{}); err != nil || f.lists == lists {
		t.Fatalf("Sync = %v after %d listings", err, f.lists)
	}
}

func powerbiDiscovered(t *testing.T, k *powerbiKind, name string) Table {
	t.Helper()
	d, err := k.Discover(context.Background(), powerbiSource())
	if err != nil {
		t.Fatal(err)
	}
	for _, tbl := range d.Tables {
		if tbl.Name == name {
			return tbl
		}
	}
	t.Fatalf("no table %s in %+v", name, d.Tables)
	return Table{}
}

func TestPowerBISync(t *testing.T) {
	t.Run("reads a small table in one query, its values as Power BI writes them", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		table := powerbiDiscovered(t, k, "sales_ops__11111111.Orders")
		f.queries = nil
		w := &pbiRows{}
		got, err := k.Sync(context.Background(), powerbiSource(), table, w)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			`{"OrderID":9007199254740993,"CustomerID":1,"Amount":"12.3400","Placed":"2026-03-01T10:00:00"}`,
			`{"OrderID":2,"CustomerID":2,"Amount":null,"Placed":null}`,
		}
		if !slices.Equal(w.rows, want) || len(got.Columns) != 4 || len(f.queries) != 2 {
			t.Fatalf("rows %v, columns %+v, queries %v", w.rows, got.Columns, f.queries)
		}
	})
	t.Run("an empty table counts BLANK and writes nothing", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.models[powerbiTestWS][0].tables[0].rows = nil
		table := powerbiDiscovered(t, k, "sales_ops__11111111.Customers")
		w := &pbiRows{}
		if _, err := k.Sync(context.Background(), powerbiSource(), table, w); err != nil || len(w.rows) != 0 {
			t.Fatalf("Sync = %v, rows %v", err, w.rows)
		}
	})
	t.Run("keeps a column added since discovery", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		table := powerbiDiscovered(t, k, "sales_ops__11111111.Customers")
		customers := f.models[powerbiTestWS][0].tables[0]
		customers.columns = append(customers.columns, pbiColumn{name: "Country", typ: "String"})
		customers.rows[0]["Country"] = "UK"
		w := &pbiRows{}
		got, err := k.Sync(context.Background(), powerbiSource(), table, w)
		if err != nil || w.rows[0] != `{"CustomerID":1,"Name":"Ada","Country":"UK"}` || len(got.Columns) != 3 || got.Columns[2].Name != "Country" {
			t.Fatalf("Sync = %v, rows %v, columns %+v", err, w.rows, got.Columns)
		}
	})
	t.Run("writes the models and their measures, never a measure's value", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.models[powerbiTestWS] = append(f.models[powerbiTestWS],
			&pbiModel{id: "22222222-0000-0000-0000-000000000000", name: "HR", created: "2026-02-01", rls: true},
			&pbiModel{id: "44444444-0000-0000-0000-000000000000", name: "Old", created: "2026-04-01", noInfo: true})
		models := &pbiRows{}
		if _, err := k.Sync(context.Background(), powerbiSource(), Table{Name: powerbiModelsTable}, models); err != nil || len(models.rows) != 3 ||
			!strings.Contains(models.rows[0], `"id":"11111111-2222-3333-4444-555555555555"`) || !strings.Contains(models.rows[0], `"table_prefix":"sales_ops__11111111"`) ||
			!strings.Contains(models.rows[1], `"row_level_security":true`) {
			t.Fatalf("Sync = %v, rows %v", err, models.rows)
		}
		f.queries = nil
		measures := &pbiRows{}
		if _, err := k.Sync(context.Background(), powerbiSource(), Table{Name: powerbiMeasuresTable}, measures); err != nil || len(measures.rows) != 2 ||
			!strings.Contains(measures.rows[0], `"expression":"SUM(\n  Orders[Amount]\n)"`) || !strings.Contains(measures.rows[0], `"model_id":"11111111-2222-3333-4444-555555555555"`) ||
			!strings.Contains(measures.rows[1], `"expression":"CALCULATE(`) {
			t.Fatalf("Sync = %v, rows %v", err, measures.rows)
		}
		// One INFO.VIEW query of each model but the one with row-level
		// security, and one definition, of the model that has measures.
		if len(f.queries) != 3 || f.queries[1] != "getDefinition "+powerbiTestModel {
			t.Fatalf("queries = %v", f.queries)
		}
	})
	t.Run("leaves a measure's DAX out where the app may not read the model's definition", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.models[powerbiTestWS][0].definition = http.StatusForbidden
		measures := &pbiRows{}
		if _, err := k.Sync(context.Background(), powerbiSource(), Table{Name: powerbiMeasuresTable}, measures); err != nil || len(measures.rows) != 2 ||
			!strings.Contains(measures.rows[0], `"expression":null`) {
			t.Fatalf("Sync = %v, rows %v", err, measures.rows)
		}
	})
	// One model whose definition Fabric refuses (a 400), fails or never
	// finishes can't hold back the measures, or the tables read after them:
	// its DAX is null, and every other model's is read.
	t.Run("leaves a measure's DAX out of a model whose definition Fabric won't give", func(t *testing.T) {
		for name, broken := range map[string]func(m *pbiModel){
			"refused":      func(m *pbiModel) { m.definition = http.StatusBadRequest },
			"failed":       func(m *pbiModel) { m.definitionFails = true },
			"never ending": func(m *pbiModel) { m.definitionRuns = true },
		} {
			f, k := newPowerBIFake(t)
			second := salesModel()
			second.id = "99999999-2222-3333-4444-999999999999"
			f.models[powerbiTestWS] = append(f.models[powerbiTestWS], second)
			broken(f.models[powerbiTestWS][0])
			measures := &pbiRows{}
			if _, err := k.Sync(context.Background(), powerbiSource(), Table{Name: powerbiMeasuresTable}, measures); err != nil || len(measures.rows) != 4 ||
				!strings.Contains(measures.rows[0], `"expression":null`) || !strings.Contains(measures.rows[0], `"model_id":"11111111-2222-3333-4444-555555555555"`) ||
				!strings.Contains(measures.rows[2], `"expression":"SUM(\n  Orders[Amount]\n)"`) {
				t.Fatalf("%s: Sync = %v, rows %v", name, err, measures.rows)
			}
		}
	})
	t.Run("says while it waits for Fabric to export a model's definition", func(t *testing.T) {
		for name, end := range map[string]func(m *pbiModel){
			"given":        func(*pbiModel) {},
			"failed":       func(m *pbiModel) { m.definitionFails = true },
			"never ending": func(m *pbiModel) { m.definitionRuns = true },
		} {
			f, k := newPowerBIFake(t)
			end(f.models[powerbiTestWS][0])
			var waits []bool
			ctx := WithReportWait(context.Background(), func(waiting bool) { waits = append(waits, waiting) })
			if _, err := k.Sync(ctx, powerbiSource(), Table{Name: powerbiMeasuresTable}, &pbiRows{}); err != nil || !slices.Equal(waits, []bool{true, false}) {
				t.Fatalf("%s: Sync = %v, waits %v", name, err, waits)
			}
		}
	})
	t.Run("fails the measures when Fabric fails the read itself", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.models[powerbiTestWS][0].definition = http.StatusServiceUnavailable
		if _, err := k.Sync(context.Background(), powerbiSource(), Table{Name: powerbiMeasuresTable}, &pbiRows{}); err == nil ||
			errors.Is(err, errPowerBIDefinition) {
			t.Fatalf("Sync = %v", err)
		}
	})
	t.Run("says what Fabric's refusal says", func(t *testing.T) {
		_, k := newPowerBIFake(t)
		c, _ := k.client(powerbiSource())
		err := c.status(http.StatusBadRequest, []byte(`{"requestId":"r1","errorCode":"OperationNotSupportedForItem","message":"Operation not supported for requested item"}`), "x")
		if !strings.Contains(err.Error(), "Operation not supported for requested item") {
			t.Fatalf("status = %v", err)
		}
		if err := c.status(http.StatusBadRequest, []byte(`{"errorCode":"OperationNotSupportedForItem"}`), "x"); !strings.Contains(err.Error(), "OperationNotSupportedForItem") {
			t.Fatalf("status = %v", err)
		}
	})
	t.Run("reads no definition when INFO.VIEW gives the DAX", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.models[powerbiTestWS][0].measures[0]["[Expression]"] = "SUM(Orders[Amount])"
		f.queries = nil
		measures := &pbiRows{}
		if _, err := k.Sync(context.Background(), powerbiSource(), Table{Name: powerbiMeasuresTable}, measures); err != nil || len(f.queries) != 1 ||
			!strings.Contains(measures.rows[0], `"expression":"SUM(Orders[Amount])"`) {
			t.Fatalf("Sync = %v, rows %v, queries %v", err, measures.rows, f.queries)
		}
	})
	t.Run("fails the measures of a model that lists one without a name", func(t *testing.T) {
		f, k := newPowerBIFake(t)
		f.models[powerbiTestWS][0].measures = []map[string]any{{"[Table]": "Orders"}}
		if _, err := k.Sync(context.Background(), powerbiSource(), Table{Name: powerbiMeasuresTable}, &pbiRows{}); err == nil {
			t.Fatal("Sync succeeded")
		}
	})
}

// bigTable is n rows keyed by id, with a text column and a group column
// that repeats.
func bigTable(n int) *pbiTable {
	t := &pbiTable{name: "Events", columns: []pbiColumn{{name: "id", typ: "Int64"}, {name: "label", typ: "String"}, {name: "group", typ: "Int64"},
		{name: "score", typ: "Double"}}}
	for i := range n {
		t.rows = append(t.rows, map[string]any{"id": i + 1, "label": fmt.Sprintf("row %04d", i), "group": i % 3, "score": float64(i) / 4})
	}
	return t
}

func powerbiPaged(t *testing.T, table *pbiTable) (*powerbiFake, *powerbiKind, Table) {
	t.Helper()
	f, k := newPowerBIFake(t)
	f.models[powerbiTestWS][0].tables = []*pbiTable{table}
	savedRows, savedMin := powerbiMaxRows, powerbiMinPage
	powerbiMaxRows, powerbiMinPage = 10, 2
	t.Cleanup(func() { powerbiMaxRows, powerbiMinPage = savedRows, savedMin })
	return f, k, powerbiDiscovered(t, k, "sales_ops__11111111."+table.name)
}

func pbiIDs(t *testing.T, rows []string, column string) []string {
	t.Helper()
	var ids []string
	for _, r := range rows {
		var row map[string]json.RawMessage
		if err := json.Unmarshal([]byte(r), &row); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, string(row[column]))
	}
	return ids
}

func TestPowerBIPages(t *testing.T) {
	t.Run("reads a table past one query in pages of its most distinct column", func(t *testing.T) {
		f, k, table := powerbiPaged(t, bigTable(35))
		f.queries = nil
		w := &pbiRows{}
		if _, err := k.Sync(context.Background(), powerbiSource(), table, w); err != nil {
			t.Fatal(err)
		}
		ids := pbiIDs(t, w.rows, "id")
		if len(ids) != 35 || ids[0] != "1" || ids[34] != "35" {
			t.Fatalf("ids = %v", ids)
		}
		// The count, the distinct counts, the blanks, four pages and the empty one after them.
		if len(f.queries) != 8 || !strings.Contains(f.queries[1], "DISTINCTCOUNTNOBLANK") ||
			f.queries[3] != `EVALUATE TOPN(10, FILTER('Events', NOT ISBLANK('Events'[id])), 'Events'[id], ASC) ORDER BY 'Events'[id] ASC` ||
			f.queries[4] != `EVALUATE TOPN(10, FILTER('Events', NOT ISBLANK('Events'[id]) && 'Events'[id] > 10), 'Events'[id], ASC) ORDER BY 'Events'[id] ASC` {
			t.Fatalf("queries = %q", f.queries)
		}
	})
	t.Run("reads blank keys first and every row tied with a page's last", func(t *testing.T) {
		table := bigTable(30)
		table.columns = []pbiColumn{{name: "id", typ: "Int64"}, {name: "label", typ: "DateTime"}}
		for i, r := range table.rows {
			r["id"] = i / 4 // four rows a value: ties at every page's end
			if i%7 == 0 {
				r["id"] = nil
			}
		}
		_, k, synced := powerbiPaged(t, table)
		w := &pbiRows{}
		if _, err := k.Sync(context.Background(), powerbiSource(), synced, w); err != nil {
			t.Fatal(err)
		}
		labels := pbiIDs(t, w.rows, "label")
		slices.Sort(labels)
		if len(labels) != 30 || slices.Compact(labels)[29] != `"row 0029"` {
			t.Fatalf("labels = %v", labels)
		}
	})
	t.Run("pages text as DAX compares it, case aside", func(t *testing.T) {
		table := &pbiTable{name: "People", columns: []pbiColumn{{name: "email", typ: "String"}, {name: "n", typ: "Double"}}}
		for i := range 25 {
			email := fmt.Sprintf("p%02d@example.com", i)
			if i%2 == 1 {
				email = strings.ToUpper(email)
			}
			table.rows = append(table.rows, map[string]any{"email": email, "n": 1.5})
		}
		// One text DAX holds as the first's, and one with a quote.
		table.rows = append(table.rows, map[string]any{"email": "P08@EXAMPLE.COM", "n": 2}, map[string]any{"email": `o"brien@example.com`, "n": 2})
		f, k, synced := powerbiPaged(t, table)
		w := &pbiRows{}
		if _, err := k.Sync(context.Background(), powerbiSource(), synced, w); err != nil || len(w.rows) != 27 {
			t.Fatalf("Sync = %v, %d rows", err, len(w.rows))
		}
		if !slices.ContainsFunc(f.queries, func(q string) bool { return strings.Contains(q, `'People'[email] > "`) }) {
			t.Fatalf("queries = %q", f.queries)
		}
	})
	t.Run("halves a page Power BI cuts short", func(t *testing.T) {
		f, k, table := powerbiPaged(t, bigTable(35))
		f.cutOnce = 6
		w := &pbiRows{}
		if _, err := k.Sync(context.Background(), powerbiSource(), table, w); err != nil || len(w.rows) != 35 {
			t.Fatalf("Sync = %v, %d rows", err, len(w.rows))
		}
		if !slices.ContainsFunc(f.queries, func(q string) bool { return strings.HasPrefix(q, "EVALUATE TOPN(5,") }) {
			t.Fatalf("queries = %q", f.queries)
		}
	})
	t.Run("pages a small table Power BI cuts short", func(t *testing.T) {
		f, k, table := powerbiPaged(t, bigTable(8))
		f.cutOnce = 4
		w := &pbiRows{}
		if _, err := k.Sync(context.Background(), powerbiSource(), table, w); err != nil || len(w.rows) != 8 {
			t.Fatalf("Sync = %v, %d rows", err, len(w.rows))
		}
		if f.queries[len(f.queries)-1] == `EVALUATE 'Events'` {
			t.Fatalf("queries = %q", f.queries)
		}
	})
	t.Run("fails a page that won't fit at its smallest", func(t *testing.T) {
		f, k, table := powerbiPaged(t, bigTable(35))
		powerbiMaxRows = powerbiMinPage
		f.maxRows = 1
		if _, err := k.Sync(context.Background(), powerbiSource(), table, &pbiRows{}); err == nil || !strings.Contains(err.Error(), "more than one Power BI query can read") {
			t.Fatalf("Sync = %v", err)
		}
	})
	t.Run("reads on past pages Power BI cuts short without a word", func(t *testing.T) {
		f, k, table := powerbiPaged(t, bigTable(35))
		f.silentCut = 3
		w := &pbiRows{}
		if _, err := k.Sync(context.Background(), powerbiSource(), table, w); err != nil || len(w.rows) != 35 {
			t.Fatalf("Sync = %v, %d rows", err, len(w.rows))
		}
	})
	t.Run("fails a read whose rows aren't the rows counted", func(t *testing.T) {
		f, k, table := powerbiPaged(t, bigTable(8))
		events := f.models[powerbiTestWS][0].tables[0]
		f.queries = nil
		f.onQuery = func(n int) {
			if n == 1 { // a refresh between the count and the rows
				events.rows = append(events.rows, map[string]any{"id": 100, "label": "late", "group": 0, "score": 0})
			}
		}
		_, err := k.Sync(context.Background(), powerbiSource(), table, &pbiRows{})
		var refusal *RefusedError
		if !errors.As(err, &refusal) || !strings.Contains(err.Error(), "Power BI gave 9 rows") || !strings.Contains(err.Error(), "which counted 8") {
			t.Fatalf("Sync = %v", err)
		}
	})
	t.Run("fails a large table with nothing to page by", func(t *testing.T) {
		table := &pbiTable{name: "Dates", columns: []pbiColumn{{name: "day", typ: "DateTime"}}}
		for i := range 15 {
			table.rows = append(table.rows, map[string]any{"day": fmt.Sprintf("2026-01-%02dT00:00:00", i+1)})
		}
		_, k, synced := powerbiPaged(t, table)
		if _, err := k.Sync(context.Background(), powerbiSource(), synced, &pbiRows{}); err == nil || !strings.Contains(err.Error(), "no whole number, text or decimal column") {
			t.Fatalf("Sync = %v", err)
		}
	})
	t.Run("fails blank keys past one query", func(t *testing.T) {
		table := bigTable(30)
		for _, r := range table.rows {
			r["id"], r["label"], r["group"], r["score"] = nil, nil, nil, nil
		}
		f, k, synced := powerbiPaged(t, table)
		f.maxRows = 20
		if _, err := k.Sync(context.Background(), powerbiSource(), synced, &pbiRows{}); err == nil || !strings.Contains(err.Error(), "more rows with no") {
			t.Fatalf("Sync = %v", err)
		}
	})
}

func TestPowerBIHelpers(t *testing.T) {
	for key, want := range map[string]string{"Sales[Amount]": "Amount", "[Name]": "Name", "T[a]]b]": "a]b", "plain": "plain", "'My T'[x y]": "x y"} {
		if got := powerbiColumnOf(key); got != want {
			t.Errorf("powerbiColumnOf(%q) = %q, want %q", key, got, want)
		}
	}
	if got := powerbiColumn("O'Brien", "a]b"); got != `'O''Brien'[a]]b]` {
		t.Errorf("powerbiColumn = %s", got)
	}
	if got := powerbiString(`say "hi"`); got != `"say ""hi"""` {
		t.Errorf("powerbiString = %s", got)
	}
	for _, c := range []struct {
		typ  string
		v    any
		want string
	}{
		{"Int64", json.Number("42"), "42"}, {"Int64", json.Number("-9007199254740993"), "-9007199254740993"},
		{"Decimal", json.Number("12.3400"), "12.3400"}, {"Double", json.Number("0.25"), "0.25"},
		{"String", "x\"y", `"x""y"`}, {"", "free", `"free"`}, {"", json.Number("7"), "7"},
		{"Int64", json.Number("4.5"), ""}, {"Double", json.Number("1E-05"), ""}, {"String", json.Number("1"), ""},
		{"Int64", "1", ""}, {"Boolean", true, ""}, {"Int64", nil, ""},
	} {
		got, err := powerbiLiteral(c.typ, c.v)
		if got != c.want || (err != nil) != (c.want == "") {
			t.Errorf("powerbiLiteral(%s, %v) = %q, %v; want %q", c.typ, c.v, got, err, c.want)
		}
	}
	if _, err := powerbiRow(json.RawMessage(`[1]`)); err == nil {
		t.Error("powerbiRow of an array succeeded")
	}
	if says := powerbiSays([]byte(`{"error":{"code":"X","pbi.error":{"details":[{"code":"DetailsMessage","detail":{"value":"Query (1,1) bad."}}]}}}`)); says != "Query (1,1) bad" {
		t.Errorf("powerbiSays = %q", says)
	}
	if says := powerbiSays([]byte(`not json`)); says != "" {
		t.Errorf("powerbiSays = %q", says)
	}
	if id, err := powerbiWorkspaceSetting("https://app.fabric.microsoft.com/groups/AAAAAAAA-0000-0000-0000-000000000001?experience=fabric"); err != nil ||
		id != "aaaaaaaa-0000-0000-0000-000000000001" {
		t.Errorf("powerbiWorkspaceSetting = %q, %v", id, err)
	}
	c := &powerbiClient{}
	for status, want := range map[int]string{
		http.StatusUnauthorized: "Service principals can call Fabric public APIs", http.StatusForbidden: "Contributor",
		http.StatusNotFound: "still in its workspace", http.StatusBadRequest: "refused a query", http.StatusBadGateway: "try again",
		http.StatusConflict: "HTTP 409",
	} {
		if err := c.status(status, []byte(`{}`), "x"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("status(%d) = %v, want %q", status, err, want)
		}
	}
	part := func(path, payload string) []byte {
		b, _ := json.Marshal(map[string]any{"definition": map[string]any{"parts": []any{map[string]any{"path": path, "payload": payload}}}})
		return b
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	for name, body := range map[string][]byte{
		"not JSON":        []byte("nope"),
		"no model.bim":    part("definition.pbism", b64("{}")),
		"not base64":      part("model.bim", "%%%"),
		"not TMSL":        part("model.bim", b64("[]")),
		"no expression":   part("model.bim", b64(`{"model":{"tables":[{"name":"T","measures":[{"name":"m","expression":7}]}]}}`)),
		"null expression": part("model.bim", b64(`{"model":{"tables":[{"name":"T","measures":[{"name":"m"}]}]}}`)),
	} {
		if _, err := powerbiDefinitionMeasures(body); err == nil {
			t.Errorf("powerbiDefinitionMeasures of %s succeeded", name)
		}
	}
	if got, err := powerbiDefinitionMeasures(part("model.bim", b64(`{"model":{"tables":[{"name":"Sales","measures":[{"name":"Total","expression":["SUM(","x)"]}]}]}}`))); err != nil ||
		got[powerbiMeasureKey("sales", "TOTAL")] != "SUM(\nx)" {
		t.Errorf("powerbiDefinitionMeasures = %v, %v", got, err)
	}
	if (&powerbiClient{}).status(200, nil, "x") != nil {
		t.Error("status(200) is an error")
	}
}
