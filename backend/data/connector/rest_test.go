package connector

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func TestRESTRejectsPrivateOrigin(t *testing.T) {
	// Even a local catalog with private database access enabled must not
	// grant that exception to the generic HTTP connector.
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "rest")
	src := Source{
		Settings: json.RawMessage(`{"url":"https://127.0.0.1","auth":"bearer","root":{"name":"tickets","path":"/tickets","rows":"","key":["id"]}}`),
		Secret:   "synthetic-read-key",
	}
	if _, err := kind.Discover(t.Context(), src); err == nil || !strings.Contains(err.Error(), "not public") {
		t.Fatalf("private REST destination: %v", err)
	}
	src.Settings = json.RawMessage(strings.Replace(string(src.Settings), "https://", "http://", 1))
	if _, err := kind.Prepare(src); err == nil || !strings.Contains(err.Error(), "HTTPS origin") {
		t.Fatalf("plaintext REST destination: %v", err)
	}
}

func TestRESTRejectsUnsafeDefinitions(t *testing.T) {
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "rest")
	for _, tc := range []struct {
		with, want string
	}{
		{`,"request_limit":10001`, "request_limit"},
		{`,"window":{"column":"id","days":1,"timezone":"Local"}`, "IANA timezone"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"skip_missing":true}`, "only to child"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"columns":["id"],"project":{"id":"values.0"}}`, "cannot be used together"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"empty_keys":["id"]}`, "root.empty_keys"},
		{`,"root":{"name":"root","path":"/rows","key":["day","page"],"empty_keys":["visits"]}`, "root.empty_keys"},
		{`,"root":{"name":"root","path":"/rows","key":["day","page"],"empty_keys":["page","page"]}`, "root.empty_keys"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"pagination":{"cursor_params":{"c":"next"}}}`, "complete REST pagination"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"query":{"c":"fixed"},"pagination":{"cursor_params":{"c":"next"},"has_more":"more"}}`, "non-fixed query"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"query":{"p":"fixed"},"pagination":{"page_param":"p","page_path":"page","total_pages":"pages"}}`, "fixed query"},
		{`,"root":{"name":"Rows","path":"/rows","key":["id"]},"child":{"name":"rOWS","path":"/rows/{id}/x","key":["id"]}`, "different table names"},
		{`,"root":{"name":"` + strings.Repeat("a", 256) + `","path":"/rows","key":["id"]}`, "root.name"},
		{`,"root":{"name":"root","path":"/rows","key":["id","id"]}`, "root.key"},
		{`,"root":{"name":"root","path":"/rows","key":["id"]},"child":{"name":"items","path":"items","key":["id"]}`, "child.path"},
		{`,"root":{"name":"root","path":"/rows","key":["c0"],"columns":["c0"` + manyRESTColumns(`"c%"`) + `]}`, "more than 200 columns"},
		{`,"root":{"name":"root","path":"/rows","key":["c0"],"project":{"c0":"a"` + manyRESTColumns(`"c%":"a"`) + `}}`, "more than 200 columns"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"project":{"id":"a..b"}}`, "root.project.id"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"rows":"` + restSteps(17) + `"}`, "root.rows must be a path of at most 16 steps"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"total_rows":"` + restSteps(17) + `"}`, "root.total_rows must be a path of at most 16 steps"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"cursor_param":"c","cursor_path":"` + restSteps(17) + `"}`, "root.cursor_path must be a path of at most 16 steps"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"project":{"id":"` + restSteps(17) + `"}}`, "root.project.id must be a path of at most 16 steps"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"pagination":{"cursor_params":{"c":"next"},"has_more":"` + restSteps(17) + `"}}`, "root.pagination.has_more must be a path of at most 16 steps"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"pagination":{"page_param":"p","page_path":"` + restSteps(17) + `","total_pages":"pages"}}`, "root.pagination.page_path must be a path of at most 16 steps"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"pagination":{"page_param":"p","page_path":"page","total_pages":"` + restSteps(17) + `"}}`, "root.pagination.total_pages must be a path of at most 16 steps"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"pagination":{"cursor_params":{"c":"` + restSteps(17) + `"},"has_more":"more"}}`, "root.pagination.cursor_params must map each query name to a path of at most 16 steps"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"pagination":{"cursor_params":{` + restCursorParams(9, "next") + `},"has_more":"more"}}`, "root.pagination.cursor_params must name at most 8 query parameters"},
		{`,"root":{"name":"root","path":"/rows","key":["id"]},"child":{"name":"items","path":"/rows/{id}","key":["id"],"rows":"` + restSteps(17) + `"}`, "child.rows must be a path of at most 16 steps"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"rows":"` + strings.Repeat("a.", 200) + `a"}`, "root.rows"},
		{`,"root":{"name":"root","path":"/rows","key":["c0"` + strings.Repeat(manyRESTColumns(`"c%"`), 2) + `]}`, "root.key"},
		{`,"root":{"name":"root","path":"/rows","key":["c0"` + manyRESTColumns(`"c%"`) + `]}`, "more than 200 columns"},
		{`,"root":{"name":"root","path":"/rows","key":["id"],"query":{"q":"` + strings.Repeat("a", 64<<10) + `"}}`, "over 64 KiB"},
		{`,"root":{"name":"root","path":"/rows","key":[1` + strings.Repeat(",1", 8<<20) + `]}`, "over 64 KiB"},
		{`,"root":{"name":"root","path":"/rows","method":"REPORT_POST","key":["id"],"body":{"n":[1e400]}}`, "root.body holds a number too large"},
		{`,"root":{"name":"root","path":"/rows","method":"REPORT_POST","key":["id"],"body":{"n":-1e309}}`, "root.body holds a number too large"},
		{`,"root":{"name":"root","path":"/rows","method":"REPORT_POST","key":["id"],"body":{"n":1` + strings.Repeat("0", 309) + `}}`, "root.body holds a number too large"},
		{`,"root":{"name":"root","path":"/rows","method":"REPORT_POST","key":["id"],"body":{"n":` + strings.Repeat("[", 98) + strings.Repeat("]", 98) + `}}`, "root.body may nest"},
		{`,"root":{"name":"root","path":"/rows","method":"REPORT_POST","key":["id"],"body":` + strings.Repeat(`{"n":`, 99) + "1" + strings.Repeat("}", 99) + `}`, "root.body may nest"},
	} {
		definition := `{"url":"https://rows.example","auth":"bearer"` + tc.with + "}"
		if !strings.Contains(tc.with, `"root"`) {
			definition = strings.TrimSuffix(definition, "}") + `,"root":{"name":"root","path":"/rows","key":["id"]}}`
		}
		if _, err := kind.Prepare(Source{Settings: json.RawMessage(definition), Secret: "synthetic-read-key"}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("expected %q, got %v", tc.want, err)
		}
	}
}

// restSteps is a response path of n steps.
func restSteps(n int) string { return strings.TrimSuffix(strings.Repeat("a.", n), ".") }

// restCursorParams is n cursor_params, each of path.
func restCursorParams(n int, path string) string {
	params := make([]string, n)
	for i := range params {
		params[i] = `"c` + strconv.Itoa(i) + `":"` + path + `"`
	}
	return strings.Join(params, ",")
}

// The widest and deepest paths a definition may have are followed.
func TestRESTReadsPathsAtTheirLimits(t *testing.T) {
	deep := strings.Repeat(`{"a":`, 15) + `{"id":1,"a":"next"}` + strings.Repeat("}", 15)
	kind, src := restPageSource(t, `{"data":[`+deep+`],"more":true,"a":`+strings.TrimSuffix(strings.TrimPrefix(deep, `{"a":`), "}")+`}`,
		`"root":{"name":"rows","path":"/rows","rows":"data","key":["id"],"project":{"id":"`+restSteps(15)+`.id"},
		  "pagination":{"cursor_params":{`+restCursorParams(8, restSteps(16))+`},"has_more":"more"}}`)
	s, err := parseRESTSettings(src.Settings)
	if err != nil {
		t.Fatal(err)
	}
	r := kind.read(src, s)
	page, err := r.page(t.Context(), s.Root, s.Root.Path, 1, nil, func(restRow) error { return nil })
	if err != nil || page.rows != 1 || len(page.cursor) != 8 || page.cursor.Get("c7") != "next" {
		t.Fatalf("page = %+v, %v", page, err)
	}
}

// manyRESTColumns is 200 more columns, each as one with % its number.
func manyRESTColumns(one string) string {
	var out strings.Builder
	for i := range 200 {
		out.WriteString("," + strings.ReplaceAll(one, "%", strconv.Itoa(i+1)))
	}
	return out.String()
}

// A definition that doesn't read says which field to fix, never what it holds.
func TestRESTNamesTheFieldToFix(t *testing.T) {
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "rest")
	for definition, want := range map[string]string{
		`["pasted-secret"]`: "a REST definition must be an object",
		`{"url":"https://rows.example","auth":"bearer","root":{"name":"t","path":"/t","key":"pasted-secret"}}`:                           "field root.key must be a list",
		`{"url":"https://rows.example","auth":"bearer","request_limit":"pasted-secret"}`:                                                 "field request_limit must be a whole number",
		`{"url":"https://rows.example","auth":"bearer","request_limit":91.25}`:                                                           "field request_limit must be a whole number",
		`{"url":"https://rows.example","auth":"bearer","allow_empty":"pasted-secret"}`:                                                   "field allow_empty must be true or false",
		`{"url":"https://rows.example","auth":"bearer","root":"pasted-secret"}`:                                                          "field root must be an object",
		`{"url":"https://rows.example","auth":"bearer","root":{"name":91.25}}`:                                                           "field root.name must be text",
		`{"url":"https://rows.example","auth":"bearer","root":{"nmae":"pasted-secret"}}`:                                                 `unknown field "nmae"`,
		`{"url":"https://pasted-secret@rows.example"}`:                                                                                   "field url must be an HTTPS origin",
		`{"url":"https://rows.example","auth":"pasted-secret"}`:                                                                          "field auth must be bearer, basic, oauth2 or hmac_sha256",
		`{"url":"https://rows.example","auth":"bearer","root":{"name":"t","path":"/t","key":["id"],"pagination":{"page_param":"page"}}}`: "field root.pagination needs one complete",
	} {
		_, err := kind.Prepare(Source{Settings: json.RawMessage(definition), Secret: "synthetic-read-key"})
		var fix *InvalidError
		if !errors.As(err, &fix) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", definition, err, want)
		} else if strings.Contains(err.Error(), "pasted-secret") || strings.Contains(err.Error(), "91.25") {
			t.Errorf("the message repeats a value: %v", err)
		}
	}
}

func TestRESTIntervalFloor(t *testing.T) {
	floor, ok := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "rest").(IntervalFloor)
	if !ok || floor.MinInterval(Source{}) != time.Hour {
		t.Fatal("every REST sync reads the whole definition again, so no plan syncs one more than hourly")
	}
}

func TestRESTWindowChanged(t *testing.T) {
	const plain = `{"url":"https://rows.example","auth":"bearer","root":{"name":"t","path":"/t","key":["id"],"query":{"a":"{from}","b":"{to}"}}}`
	window := func(edit string) string {
		return strings.TrimSuffix(plain, "}") + `,"window":{"days":7,"column":"day"}` + edit + "}"
	}
	for _, tc := range []struct {
		name, current, next string
		want                bool
	}{
		{"no window", plain, strings.Replace(plain, `"/t"`, `"/u"`, 1), false},
		{"the same", window(""), window(""), false},
		{"request_limit", window(""), window(`,"request_limit":5000`), false},
		{"allow_empty", window(""), window(`,"allow_empty":true`), false},
		{"allow_empty taken away", window(`,"allow_empty":true`), window(""), false},
		{"the path beside allow_empty", window(""), strings.Replace(window(`,"allow_empty":true`), `"/t"`, `"/u"`, 1), true},
		{"days", window(""), strings.Replace(window(""), `"days":7`, `"days":30`, 1), false},
		{"both", window(`,"request_limit":2000`), strings.Replace(window(`,"request_limit":5000`), `"days":7`, `"days":1`, 1), false},
		{"a window added", plain, window(""), true},
		{"a window taken away", window(""), plain, true},
		{"the window's column", window(""), strings.Replace(window(""), `"day"`, `"at"`, 1), true},
		{"the window's timezone", window(""), strings.Replace(window(""), `"days":7`, `"days":7,"timezone":"Europe/Berlin"`, 1), true},
		{"the path", window(""), strings.Replace(window(""), `"/t"`, `"/u"`, 1), true},
		{"the path beside request_limit", window(""), strings.Replace(window(`,"request_limit":5000`), `"/t"`, `"/u"`, 1), true},
		{"the origin", window(""), strings.Replace(window(""), "rows.example", "other.example", 1), true},
	} {
		if got := RESTWindowChanged(json.RawMessage(tc.current), json.RawMessage(tc.next)); got != tc.want {
			t.Errorf("%s: changed = %t", tc.name, got)
		}
	}
}

// The docs' report, and the text MySQL gives back for its prepared settings:
// a JSON column keeps neither the order of an object's keys nor its spaces.
const (
	restReport = `{
	  "url": "https://analytics.example", "auth": "bearer",
	  "root": {
	    "name": "daily_visits", "path": "/api/v2/query", "method": "REPORT_POST", "rows": "results",
	    "project": {"date": "dimensions.0", "visits": "metrics.0"}, "key": ["date"], "total_rows": "meta.total_rows",
	    "body": {"site_id": "site.example", "dimensions": ["time:day"], "metrics": ["visits"], "date_range": ["{from}", "{through}"],
	      "include": {"total_rows": true}, "pagination": {"limit": 10000}, "filters": "a<b&c", "seed": 9007199254740993}},
	  "window": {"days": 7, "column": "date", "timezone": "Europe/Berlin", "completed_days": true}
	}`
	restReportStored = `{"url": "https://analytics.example", "auth": "bearer", "root": {"key": ["date"], "body": {"seed": 9007199254740993, "filters": "a<b&c", "include": {"total_rows": true}, "metrics": ["visits"], "site_id": "site.example", "date_range": ["{from}", "{through}"], "dimensions": ["time:day"], "pagination": {"limit": 10000}}, "name": "daily_visits", "path": "/api/v2/query", "rows": "results", "method": "REPORT_POST", "project": {"date": "dimensions.0", "visits": "metrics.0"}, "total_rows": "meta.total_rows"}, "window": {"days": 7, "column": "date", "timezone": "Europe/Berlin", "completed_days": true}}`
)

// Someone who pastes their own copy of a stored definition edits it by what
// it says, however the database wrote it.
func TestRESTWindowChangedComparesMeaning(t *testing.T) {
	for _, tc := range []struct {
		name, was, is string
		want          bool
	}{
		{"their own copy", "", "", false},
		{"with other days", `"days": 7`, `"days": 30`, false},
		{"with a request_limit", `"auth": "bearer"`, `"auth": "bearer", "request_limit": 5000`, false},
		{"with another body value", `"metrics": ["visits"]`, `"metrics": ["visitors"]`, true},
		{"with another large number", "9007199254740993", "9007199254740992", true},
		{"with a body key more", `"site_id"`, `"order_by": [], "site_id"`, true},
		{"with a list in another order", `["{from}", "{through}"]`, `["{through}", "{from}"]`, true},
	} {
		next, err := new(restKind).Prepare(Source{Settings: json.RawMessage(strings.Replace(restReport, tc.was, tc.is, 1)), Secret: "synthetic-read-key"})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := RESTWindowChanged(json.RawMessage(restReportStored), next); got != tc.want {
			t.Errorf("%s: changed = %t", tc.name, got)
		}
	}
}

// Stored settings are shown as a person writes them, and mean the same.
func TestRESTDefinitionReadsAsWritten(t *testing.T) {
	got, err := RESTDefinition(json.RawMessage(restReportStored))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{
  "url": "https://analytics.example",
  "auth": "bearer",
  "root": {
    "name": "daily_visits",
    "path": "/api/v2/query",
    "method": "REPORT_POST",
    "rows": "results",
    "key": [
      "date"
    ],
`
	if !strings.HasPrefix(got, want) || !strings.HasSuffix(got, "\n}") ||
		!strings.Contains(got, `"filters": "a<b&c"`) || !strings.Contains(got, `"seed": 9007199254740993`) {
		t.Fatalf("definition = %s", got)
	}
	if RESTWindowChanged(json.RawMessage(restReportStored), json.RawMessage(got)) {
		t.Fatal("the definition shown is another than the one stored")
	}
	if _, err := RESTDefinition(json.RawMessage(`[]`)); err == nil {
		t.Fatal("settings that are no definition were shown")
	}
}

// Whatever Prepare takes reads again once the database wrote it its own way:
// with spaces, sorted keys, plain text for escapes and numbers of its own.
func TestRESTDefinitionSurvivesTheDatabase(t *testing.T) {
	db, err := sql.Open("mysql", "root:helix@tcp("+testMySQLAddr+")/")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	prepare := func(definition string) (json.RawMessage, error) {
		return new(restKind).Prepare(Source{Settings: json.RawMessage(definition), Secret: "synthetic-read-key"})
	}
	for _, tc := range []struct{ name, body, want string }{
		{"a list of ids", `"ids":[1000000` + strings.Repeat(",1000000", 7000) + `]`, `[1000000,`},
		{"numbers written many ways", `"n":[0` + strings.Repeat(",1.50,0.10,1e14,1E+2,1.0,-0,-0.0,1e-7,12.5e3,1e-400,9007199254740993,-9223372036854775808,18446744073709551615,18446744073709551616", 200) + `]`,
			"[0,1.5,0.1,100000000000000.0,100.0,1.0,0,-0.0,1e-7,12500.0,0.0,9007199254740993,-9223372036854775808,18446744073709551615,18446744073709552000.0,"},
		{"text the encoder escapes", `"sql":"` + strings.Repeat("a<b && c>d é😀\u2028", 700) + `"`, `a\u003cb \u0026\u0026 c\u003ed é😀\u2028a`},
		{"text sent as escapes", `"text":"` + strings.Repeat(`\u0041\u00e9\ud83d\ude00\/\u0000`, 3000) + `"`, `Aé😀/\u0000Aé`},
		{"the largest numbers", `"n":[1.7976931348623157e308,-1.7976931348623157e308,1` + strings.Repeat("0", 308) + `]`, `[1.7976931348623157e+308,-1.7976931348623157e+308,1e+308]`},
		{"lists as deep as it keeps", `"n":[` + strings.Repeat("[", 96) + "1" + strings.Repeat("]", 96) + `,[]]`, strings.Repeat("[", 97) + "1]"},
		{"keys twice and in another order", `"zz":1,"b":{"y":1,"x":2},"a":[],"b":{"yy":1,"x":[{},null,true]}`, `"body":{"a":[],"b":{"x":[{},null,true],"yy":1},"pad":""`},
	} {
		for _, window := range []string{"", `,"window":{"days":7,"column":"day"}`} {
			definition := func(pad int) string {
				return `{"url":"https://ROWS.example/","auth":"bearer","root":{"name":"t","path":"/t","method":"REPORT_POST","key":["id"],` +
					`"body":{"range":["{from}","{to}"],` + tc.body + `,"pad":"` + strings.Repeat("x", pad) + `"}}` + window + `}`
			}
			prepared, err := prepare(definition(0))
			if err != nil || !strings.Contains(string(prepared), tc.want) {
				t.Errorf("%s: prepared without %s: %v", tc.name, tc.want, err)
				continue
			}
			pad := restConfigLimit - len(prepared)
			if prepared, err = prepare(definition(pad)); err != nil || len(prepared) != restConfigLimit {
				t.Errorf("%s: a definition of the most Helix takes, %d bytes: %v", tc.name, len(prepared), err)
				continue
			}
			var fix *InvalidError
			if _, err := prepare(definition(pad + 1)); !errors.As(err, &fix) || !strings.Contains(err.Error(), "64 KiB") {
				t.Errorf("%s: a definition a byte over: %v", tc.name, err)
			}

			var stored json.RawMessage
			if err := db.QueryRowContext(t.Context(), "SELECT CAST(? AS JSON)", string(prepared)).Scan(&stored); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if target, err := new(restKind).Target(stored); err != nil || target != "https://rows.example bearer" {
				t.Errorf("%s: stored in %d bytes, its target is %q: %v", tc.name, len(stored), target, err)
			}
			if d, err := new(restKind).Discover(t.Context(), Source{Settings: stored, ForSync: true}); err != nil || len(d.Tables) != 1 {
				t.Errorf("%s: stored in %d bytes, a sync finds tables %v: %v", tc.name, len(stored), d.Tables, err)
			}
			if RESTWindowChanged(stored, prepared) {
				t.Errorf("%s: the stored definition reads as another", tc.name)
			}
			shown, err := RESTDefinition(stored)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if again, err := prepare(shown); err != nil || !bytes.Equal(again, prepared) {
				t.Errorf("%s: saved again as it is shown, %d bytes: %v", tc.name, len(again), err)
			}
		}
	}
}

// restPageSource is a source whose every page is body, read by a definition
// of url, auth and more.
func restPageSource(t *testing.T, body, more string) (*restKind, Source) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return &restKind{http: server.Client()}, Source{
		Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"bearer",` + more + `}`), Secret: "synthetic-read-key"}
}

// A test reads a page in the shared API process, so what one page may cost
// it is bounded whatever the server and the definition say.
func TestRESTDiscoveryBoundsAPage(t *testing.T) {
	for _, tc := range []struct{ name, body, root, want string }{
		{"columns that share a path", `[{"id":1,"a":"` + strings.Repeat("a", 400<<10) + `"}]`,
			`"project":{"id":"id"` + strings.TrimSuffix(manyRESTColumns(`"c%":"a"`), `,"c200":"a"`) + `}`, "projects more than 64 MB"},
		{"fields without end", `[{"id":1` + manyRESTFields(1000) + `}]`, `"rows":""`, "more than 1000 different fields"},
		{"new fields in every row", `[{"id":1` + manyRESTFields(600) + `},{"id":2` + strings.ReplaceAll(manyRESTFields(600), `"f`, `"g`) + `}]`,
			`"rows":""`, "more than 1000 different fields"},
		{"an array longer than its columns", `[[1` + strings.Repeat(",1", 1000) + `]]`, `"columns":["id","a"]`, "not an array of its 2 columns"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind, src := restPageSource(t, tc.body, `"root":{"name":"rows","path":"/rows","key":["id"],`+tc.root+`}`)
			_, err := kind.Discover(t.Context(), src)
			var fix *InvalidError
			if !errors.As(err, &fix) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Discover = %v, want %q", err, tc.want)
			}
		})
	}
	// 200 columns, and a page of many rows, are read.
	kind, src := restPageSource(t, "["+strings.Repeat(`{"id":1},`, 200_000)+`{"id":2}]`, `"root":{"name":"rows","path":"/rows","key":["id"]}`)
	d, err := kind.Discover(t.Context(), src)
	if err != nil || len(d.Tables[0].Columns) != 1 {
		t.Fatalf("a page of small rows: %v, %v", d.Tables, err)
	}
}

// Someone who leaves a test, or a sync that stops, ends its work within a page.
func TestRESTPageStopsWhenCancelled(t *testing.T) {
	kind, src := restPageSource(t, `{"data":[{"id":1},{"id":2},{"id":3}],"next":null}`,
		`"root":{"name":"rows","path":"/rows","rows":"data","key":["id"],"cursor_path":"next","cursor_param":"c"}`)
	s, err := parseRESTSettings(src.Settings)
	if err != nil {
		t.Fatal(err)
	}
	r := kind.read(src, s)
	ctx, cancel := context.WithCancel(t.Context())
	rows := 0
	if _, err := r.page(ctx, s.Root, s.Root.Path, 1, nil, func(restRow) error {
		rows++
		cancel()
		return nil
	}); !errors.Is(err, context.Canceled) || rows != 1 {
		t.Fatalf("page = %v after %d rows, want it cancelled after 1", err, rows)
	}
	// Between the paths of an answer too.
	document := gjson.Parse(`{"a":{"b":1},"c":2}`)
	if at, err := restAt(ctx, document, "a.b", "c"); !errors.Is(err, context.Canceled) || at["c"].Exists() {
		t.Fatalf("restAt = %v, %v, want it cancelled", at, err)
	}
}

// Every path of an answer is found in one pass, each as if it were alone: the
// first of a field the answer repeats, whatever the later ones hold.
func TestRESTAtTakesTheFirstOfARepeatedField(t *testing.T) {
	document := gjson.Parse(`{"data":[{"id":1}],"next":{"id":"a","id":"b"},"next":{"id":"c","at":"d"},
		"more":false,"m\u006fre":true,"none":null,"text":"t","data":[]}`)
	want := map[string]string{
		"": document.Raw, "data": `[{"id":1}]`, "data.0": `{"id":1}`, "data.0.id": "1", "data.1": "", "next.id": `"a"`,
		"next.at": "", "more": "false", "none": "null", "none.x": "", "text.t": "", "missing": "", "missing.x": "",
	}
	at, err := restAt(t.Context(), document, slices.Collect(maps.Keys(want))...)
	if err != nil {
		t.Fatal(err)
	}
	for path, raw := range want {
		if at[path].Raw != raw {
			t.Errorf("%q = %s, want %s", path, at[path].Raw, raw)
		}
	}
	for _, document := range []string{`[1]`, `"text"`, `null`, `{}`} {
		if at, err := restAt(t.Context(), gjson.Parse(document), ""); err != nil || at[""].Raw != document {
			t.Errorf("the document itself = %s, %v, want %s", at[""].Raw, err, document)
		}
	}
}

func manyRESTFields(n int) string {
	var out strings.Builder
	for i := range n {
		out.WriteString(`,"f` + strconv.Itoa(i) + `":1`)
	}
	return out.String()
}

// A field's name counts as it is stored: in bytes, with its escapes decoded.
// One too long is refused before the read keeps it or looks at the rest of
// the row, in words that don't repeat it.
func TestRESTBoundsFieldNames(t *testing.T) {
	const root = `"root":{"name":"tickets","path":"/tickets","key":["id"]}`
	const child = `"child":{"name":"messages","path":"/tickets/{id}/messages","key":["id"]}`
	for _, tc := range []struct{ name, field, stored string }{
		{"255 letters", strings.Repeat("n", 255), strings.Repeat("n", 255)},
		{"256 letters", strings.Repeat("n", 256), ""},
		{"255 bytes of longer characters", strings.Repeat("é", 127) + "n", strings.Repeat("é", 127) + "n"},
		{"128 characters of 256 bytes", strings.Repeat("é", 128), ""},
		{"255 bytes once unescaped", strings.Repeat(`\u00e9`, 127) + "n", strings.Repeat("é", 127) + "n"},
		{"256 bytes once unescaped", strings.Repeat(`\u00e9`, 128), ""},
	} {
		row := `{"id":1,"` + tc.field + `":0,"after":0}`
		for at, table := range []string{"tickets", "messages"} {
			t.Run(tc.name+" in "+table, func(t *testing.T) {
				server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/"+table) {
						_, _ = io.WriteString(w, "["+row+"]")
						return
					}
					_, _ = io.WriteString(w, `[{"id":1}]`)
				}))
				defer server.Close()
				kind := &restKind{http: server.Client()}
				d, err := kind.Discover(t.Context(), Source{
					Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"bearer",` + root + `,` + child + `}`), Secret: "synthetic-read-key"})
				if tc.stored != "" {
					if err != nil || !slices.ContainsFunc(d.Tables[at].Columns, func(c Column) bool { return c.Name == tc.stored }) {
						t.Fatalf("Discover = %v, %v", d.Tables, err)
					}
					return
				}
				var fix *InvalidError
				if !errors.As(err, &fix) || !strings.Contains(err.Error(), "REST table "+table+" has a field name longer than 255 bytes; name the fields to keep with project") {
					t.Fatalf("Discover = %v", err)
				}
				if strings.Contains(err.Error(), "nn") || strings.Contains(err.Error(), "é") {
					t.Fatalf("the error repeats the field name: %v", err)
				}
			})
		}
		if tc.stored != "" {
			continue
		}
		t.Run(tc.name+" is not kept", func(t *testing.T) {
			r := (&restKind{}).read(Source{}, restSettings{})
			if _, err := r.row(restStream{Name: "tickets", Key: []string{"id"}}, nil, gjson.Parse(row), new(int)); err == nil {
				t.Fatal("the row was read")
			}
			if got := slices.Sorted(maps.Keys(r.fields["tickets"])); !slices.Equal(got, []string{"id"}) {
				t.Fatalf("kept %d fields, want id alone", len(got))
			}
		})
	}
	// project, which the error offers, reads such a row.
	kind, src := restPageSource(t, `[{"id":1,"`+strings.Repeat("n", 256)+`":0}]`, `"root":{"name":"tickets","path":"/tickets","key":["id"],"project":{"id":"id"}}`)
	if _, err := kind.Discover(t.Context(), src); err != nil {
		t.Fatalf("a projected row beside a long field name: %v", err)
	}
}

// A test judges the definition: a first page without what it names is for a
// person to fix, and one page short of its total says so.
func TestRESTDiscoveryNamesWhatDoesNotFit(t *testing.T) {
	const paged = `"pagination":{"page_param":"page","page_path":"page","total_pages":"pages"}`
	for _, tc := range []struct {
		name, body, root, want string
		permanent              bool
	}{
		{"rows elsewhere", `{"items":[{"id":1}]}`, `"rows":"data"`, "without an array of rows where rows says", true},
		{"no total", `{"data":[{"id":1}]}`, `"rows":"data","total_rows":"total"`, "no whole number where total_rows says", true},
		{"no page number", `{"data":[{"id":1}],"pages":1}`, `"rows":"data",` + paged, "page_path and total_pages", true},
		{"no has_more", `{"data":[{"id":1}],"next":"2"}`, `"rows":"data","pagination":{"cursor_params":{"c":"next"},"has_more":"more"}`, "no true or false where has_more says", true},
		{"no cursor field", `{"data":[{"id":1}],"more":true}`, `"rows":"data","pagination":{"cursor_params":{"c":"next"},"has_more":"more"}`, "no valid cursor in every", true},
		{"no cursor", `{"data":[{"id":1}]}`, `"rows":"data","cursor_path":"next","cursor_param":"page"`, "valid cursor or explicit null", true},
		{"no pagination set", `{"data":[{"id":1},{"id":2}],"total":1001}`, `"rows":"data","total_rows":"total"`, "gave 2 of its 1001 rows and no further page; set or correct its pagination", false},
		{"a page short of its total", `{"data":[{"id":1}],"page":1,"pages":1,"total":3}`, `"rows":"data","total_rows":"total",` + paged, "gave 1 of its 3 rows and no further page", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind, src := restPageSource(t, tc.body, `"root":{"name":"rows","path":"/rows","key":["id"],`+tc.root+`}`)
			_, err := kind.Discover(t.Context(), src)
			var fix *InvalidError
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.As(err, &fix) != tc.permanent {
				t.Fatalf("Discover = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "changed while") || strings.Contains(err.Error(), "read it again") {
				t.Fatalf("one answer is said to have changed: %v", err)
			}
		})
	}
}

// A root with no rows is refused, so an API that hides them from a
// credential empties nothing, unless the definition or its total says so.
func TestRESTDiscoveryRefusesAnEmptyRoot(t *testing.T) {
	const root = `"root":{"name":"rows","path":"/rows","rows":"data","key":["id"]`
	for _, tc := range []struct {
		name, body, definition string
		empty                  bool
	}{
		{"no word of it", `{"data":[]}`, root + `}`, false},
		{"a total of 0", `{"data":[],"total":0}`, root + `,"total_rows":"total"}`, true},
		{"allow_empty", `{"data":[]}`, `"allow_empty":true,` + root + `}`, true},
		{"more pages to read", `{"data":[],"next":"second"}`, root + `,"cursor_path":"next","cursor_param":"page"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind, src := restPageSource(t, tc.body, tc.definition)
			d, err := kind.Discover(t.Context(), src)
			if tc.empty {
				if err != nil || len(d.Tables) != 1 {
					t.Fatalf("Discover = %v, %v", d.Tables, err)
				}
				return
			}
			var again *RefusedError
			if !errors.As(err, &again) || !strings.Contains(err.Error(), "no rows") || !strings.Contains(err.Error(), "allow_empty") {
				t.Fatalf("Discover = %v", err)
			}
		})
	}
}

// A test lists what the sampled rows hold, the child's parent columns too.
func TestRESTDiscoveryLearnsColumns(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tickets" {
			_, _ = io.WriteString(w, `[{"subject":"a","id":1},{"id":2,"open":true}]`)
			return
		}
		_, _ = io.WriteString(w, `[{"id":1,"text":"b"}]`)
	}))
	defer server.Close()
	kind := &restKind{http: server.Client()}
	d, err := kind.Discover(t.Context(), Source{
		Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"bearer",
		  "root":{"name":"tickets","path":"/tickets","key":["id"]},
		  "child":{"name":"messages","path":"/tickets/{id}/messages","key":["id"]}}`),
		Secret: "synthetic-read-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range [][]string{{"id", "open", "subject"}, {"id", "parent_id", "text"}} {
		var got []string
		for _, c := range d.Tables[i].Columns {
			got = append(got, c.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s columns = %v, want %v", d.Tables[i].Name, got, want)
		}
	}
}

// engineReads fails unless line is one record the engine's serde_json reads:
// encoding/json lets through all it refuses.
func engineReads(t *testing.T, line string) {
	t.Helper()
	// A surrogate pair is fine, and so is an escaped backslash before a u.
	lone := regexp.MustCompile(`\\\\|\\ud[89ab][0-9a-f]{2}\\ud[c-f][0-9a-f]{2}`).ReplaceAllString(strings.ToLower(line), "")
	if strings.ToValidUTF8(line, "") != line || strings.Contains(lone, `\ud8`) || regexp.MustCompile(`\\ud[89a-f]`).MatchString(lone) {
		t.Errorf("the engine can't read the text of %q", line)
	}
	dec, depth := json.NewDecoder(strings.NewReader(line)), 0
	dec.UseNumber()
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		switch v := token.(type) {
		case json.Delim:
			if v == '{' || v == '[' {
				depth++
			} else {
				depth--
			}
			if depth > 127 {
				t.Fatalf("the engine can't read %d levels", depth)
			}
		case json.Number:
			if _, err := v.Float64(); err != nil {
				t.Errorf("the engine can't read the number %.20s", v)
			}
		}
	}
}

// Whatever its layout, a row is stored as the engine can read it: one it
// can't read stops every load of the table.
func TestRESTStoresWhatTheEngineReads(t *testing.T) {
	deep := func(levels int) string { return strings.Repeat("[", levels) + strings.Repeat("]", levels) }
	for _, layout := range []struct{ name, row, root string }{
		{"objects", `{"id":1,"v":%}`, `"rows":""`},
		{"columns", `[1,%]`, `"columns":["id","v"]`},
		{"project", `{"id":1,"all":[{"v":%}]}`, `"project":{"id":"id","v":"all.0.v"}`},
	} {
		for _, tc := range []struct{ name, value, want string }{
			{"a cut emoji", `"Thanks \ud83d"`, `"Thanks �"`},
			{"the end of an emoji", `"\uDE00 thanks"`, `"� thanks"`},
			{"a cut emoji before another escape", `"\ud83d\u0041\ud83d\n"`, `"�\u0041�\n"`},
			{"a whole emoji", `"\ud83d\ude00 \\ud83d"`, `"\ud83d\ude00 \\ud83d"`},
			{"bytes that are no UTF-8", "\"a\xff\xc3(\"", `"a��("`},
			{"broken text and names further down", `{"\ud83d":["\udc00",{"\u00e9":"` + "\xff" + `"}]}`, `{"�":["�",{"\u00e9":"�"}]}`},
			{"a number past float64", `1e400`, `"1e400"`},
			{"a negative one further down", `[-1.5E+999, 1e308]`, `["-1.5E+999",1e308]`},
			{"an integer past float64", strings.Repeat("9", 400), `"` + strings.Repeat("9", 400) + `"`},
			{"integers past float64's digits", `[9007199254740993, -9223372036854775808, 18446744073709551616]`, `[9007199254740993,-9223372036854775808,18446744073709551616]`},
			{"the deepest value", deep(63), deep(63)},
			{"null", `null`, `null`},
		} {
			t.Run(layout.name+"/"+tc.name, func(t *testing.T) {
				kind, src := restPageSource(t, "[ "+strings.Replace(layout.row, "%", tc.value, 1)+" ]", `"root":{"name":"rows","path":"/rows","key":["id"],`+layout.root+`}`)
				var rows []string
				if _, err := kind.Sync(t.Context(), src, Table{Name: "rows"}, rowsInto(&rows)); err != nil {
					t.Fatal(err)
				}
				if want := `{"id":1,"v":` + tc.want + `}`; len(rows) != 1 || rows[0] != want {
					t.Fatalf("stored %.200q, want %.200q", rows, want)
				}
				engineReads(t, rows[0])
			})
		}
		// Only an edit of the definition gets such a table read.
		for _, levels := range []int{64, 200} {
			kind, src := restPageSource(t, "["+strings.Replace(layout.row, "%", deep(levels), 1)+"]", `"root":{"name":"rows","path":"/rows","key":["id"],`+layout.root+`}`)
			_, tested := kind.Discover(t.Context(), src)
			_, synced := kind.Sync(t.Context(), src, Table{Name: "rows"}, rowsInto(new([]string)))
			for _, err := range []error{tested, synced} {
				var fix *InvalidError
				if !errors.As(err, &fix) || !strings.Contains(err.Error(), "REST table rows has a value nested more than 64 levels deep in its field v;") {
					t.Errorf("%s, %d levels: %v", layout.name, levels, err)
				}
			}
		}
	}
}

// A plain object's names are the source's: they are stored, and listed as
// columns, as the engine reads them, and one that may hold data isn't repeated.
func TestRESTStoresNamesTheEngineReads(t *testing.T) {
	kind, src := restPageSource(t, `[{"id":1,"a\ud83d\u0042":1,"b`+"\xff\xff"+`":2,"c\ud83d":3,"c\ud83e":4,"\u00e9\ud83d\ude00":5}]`, `"root":{"name":"rows","path":"/rows","key":["id"]}`)
	var rows []string
	table, err := kind.Sync(t.Context(), src, Table{Name: "rows", PrimaryKey: []string{"id"}, Learned: true}, rowsInto(&rows))
	if err != nil {
		t.Fatal(err)
	}
	// Two names that read alike are one, whose last value stands.
	if want := "{\"a�B\":1,\"b��\":2,\"c�\":4,\"id\":1,\"é😀\":5}"; len(rows) != 1 || rows[0] != want {
		t.Fatalf("stored %q, want %q", rows, want)
	}
	engineReads(t, rows[0])
	if want := restColumns([]string{"a�B", "b��", "c�", "id", "é😀"}); !reflect.DeepEqual(table.Columns, want) {
		t.Errorf("columns = %+v, want %+v", table.Columns, want)
	}

	deep := strings.Repeat("[", 64) + strings.Repeat("]", 64)
	for _, name := range []string{"someone@pasted-secret", strings.Repeat("a", 256), ""} {
		kind, src := restPageSource(t, `[{"id":1,"`+name+`":`+deep+`}]`, `"root":{"name":"rows","path":"/rows","key":["id"]}`)
		if _, err := kind.Discover(t.Context(), src); err == nil || strings.Contains(err.Error(), "its field ") {
			t.Errorf("%.30q: %v", name, err)
		}
	}
}

// A key is judged as the source wrote it: text the engine reads in place of a
// number that is no key doesn't make it one.
func TestRESTRefusesNumbersThatAreNoKey(t *testing.T) {
	for _, key := range []string{`1e400`, `1.5`, `null`, `""`} {
		kind, src := restPageSource(t, `[{"id":`+key+`}]`, `"root":{"name":"rows","path":"/rows","key":["id"]}`)
		if _, err := kind.Discover(t.Context(), src); err == nil || !strings.Contains(err.Error(), "without a usable key: id") {
			t.Errorf("key %s: %v", key, err)
		}
	}
}

// empty_keys lets a named part of a composite key be the empty string, a
// bucket of its own, and nothing else that is no key.
func TestRESTEmptyKeyPart(t *testing.T) {
	const root = `"root":{"name":"rows","path":"/rows","key":["day","page"],"empty_keys":["page"]}`
	kind, src := restPageSource(t, `[{"day":"2026-01-01","page":""},{"day":"2026-01-01","page":"/"}]`, root)
	var rows []string
	if _, err := kind.Sync(t.Context(), src, Table{Name: "rows", PrimaryKey: []string{"day", "page"}, Learned: true}, rowsInto(&rows)); err != nil {
		t.Fatal(err)
	}
	if want := []string{`{"day":"2026-01-01","page":""}`, `{"day":"2026-01-01","page":"/"}`}; !reflect.DeepEqual(rows, want) {
		t.Fatalf("stored %q, want %q", rows, want)
	}

	for body, want := range map[string]string{
		`[{"day":"2026-01-01","page":null}]`:                              "without a usable key: page",
		`[{"day":"2026-01-01"}]`:                                          "without a usable key: page",
		`[{"day":"","page":""}]`:                                          "without a usable key: day",
		`[{"day":"2026-01-01","page":""},{"day":"2026-01-01","page":""}]`: "it repeats a row key",
	} {
		kind, src := restPageSource(t, body, root)
		if _, err := kind.Sync(t.Context(), src, Table{Name: "rows", PrimaryKey: []string{"day", "page"}, Learned: true}, rowsInto(new([]string))); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", body, err, want)
		}
	}
}

func TestRESTPageBoundaryOverlap(t *testing.T) {
	const a = `{"id":1,"value":"a"}`
	const b = `{"id":2,"value":"b"}`
	const c = `{"id":3,"value":"c"}`
	const d = `{"id":4,"value":"d"}`
	const e = `{"id":5,"value":"e"}`
	const f = `{"id":6,"value":"f"}`
	const first = a + "," + b + "," + c + "," + d + "," + e
	for _, tc := range []struct {
		name, second, third string
		disabled            bool
		want                []string
	}{
		{name: "four row suffix", second: b + "," + c + "," + d + "," + e + "," + f, want: []string{a, b, c, d, e, f}},
		{name: "one row suffix", second: e + "," + f, want: []string{a, b, c, d, e, f}},
		{name: "no overlap", second: f, want: []string{a, b, c, d, e, f}},
		{name: "changed row", second: b + `,{"id":3,"value":"changed"},` + d + "," + e + "," + f},
		{name: "repeat after new row", second: e + "," + f + "," + e},
		{name: "repeat inside the overlap", second: e + "," + e + "," + f},
		{name: "skipped end of suffix", second: b + "," + c + "," + f},
		{name: "partial suffix at end of read", second: b + "," + c},
		{name: "repeat from older page", second: e + "," + f, third: a},
		{name: "empty page before the overlap", third: d + "," + e + "," + f, want: []string{a, b, c, d, e, f}},
		{name: "overlap disabled", second: e + "," + f, disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch page := req.URL.Query().Get("cursor"); page {
				case "":
					_, _ = io.WriteString(w, `{"data":[`+first+`],"has_more":true,"next":"second"}`)
				case "second":
					if tc.third != "" {
						_, _ = io.WriteString(w, `{"data":[`+tc.second+`],"has_more":true,"next":"third"}`)
					} else {
						_, _ = io.WriteString(w, `{"data":[`+tc.second+`],"has_more":false}`)
					}
				case "third":
					_, _ = io.WriteString(w, `{"data":[`+tc.third+`],"has_more":false}`)
				default:
					t.Errorf("unexpected cursor %q", page)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			kind := &restKind{http: server.Client()}
			src := Source{Secret: "synthetic-read-key", Settings: json.RawMessage(`{"url":"` + server.URL +
				`","auth":"bearer","root":{"name":"rows","path":"/rows","rows":"data","key":["id"],
				"pagination":{"cursor_params":{"cursor":"next"},"has_more":"has_more",
				"allow_boundary_overlap":` + strconv.FormatBool(!tc.disabled) + `}}}`)}
			var rows []string
			_, err := kind.Sync(t.Context(), src, Table{Name: "rows", PrimaryKey: []string{"id"}, Learned: true}, rowsInto(&rows))
			if tc.want == nil {
				if err == nil || !strings.Contains(err.Error(), "it repeats a row key") {
					t.Fatalf("err = %v, want repeated key error", err)
				}
			} else if err != nil || !reflect.DeepEqual(rows, tc.want) {
				t.Fatalf("stored %q, err = %v, want %q", rows, err, tc.want)
			}
		})
	}
}

// A page may repeat rows of several times, which come before the last one read:
// a backfill of a start-only list must not take them for a list out of order.
func TestRESTPageBoundaryOverlapInABackfill(t *testing.T) {
	row := func(day int) string { return fmt.Sprintf(`{"day":"2026-01-%02d","id":%d}`, day, day) }
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("cursor") == "" {
			_, _ = io.WriteString(w, `{"data":[`+row(2)+`,`+row(3)+`,`+row(4)+`],"has_more":true,"next":"second"}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[`+row(3)+`,`+row(4)+`,`+row(5)+`],"has_more":false}`)
	}))
	defer server.Close()
	src := Source{Secret: "synthetic-read-key", Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"bearer",
		"root":{"name":"rows","path":"/rows","rows":"data","key":["id"],"query":{"since":"{from}"},
		"pagination":{"cursor_params":{"cursor":"next"},"has_more":"has_more","allow_boundary_overlap":true}},
		"window":{"days":7,"column":"day","backfill_from":"2026-01-01"}}`)}
	var rows []string
	_, _, _, err := (&restKind{http: server.Client()}).ResumePass(t.Context(), src,
		[]Table{{Name: "rows", PrimaryKey: []string{"id"}, Learned: true}}, map[string]RowWriter{"rows": rowsInto(&rows)}, nil, nil)
	if want := []string{row(2), row(3), row(4), row(5)}; err != nil || !slices.Equal(rows, want) {
		t.Fatalf("stored %q, err = %v, want %q", rows, err, want)
	}
}

func TestRESTDiscoveryIndexesTopLevelArray(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "\n  "+`[{"data":[{"values":[1]}]}]`)
	}))
	defer server.Close()
	kind := &restKind{http: server.Client()}
	src := Source{
		Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"bearer",
		  "root":{"name":"rows","path":"/rows","rows":"0.data","key":["id"],"project":{"id":"values.0"}}}`),
		Secret: "synthetic-read-key",
	}
	if _, err := kind.Discover(t.Context(), src); err != nil {
		t.Fatalf("valid array path rejected: %v", err)
	}
}

func TestRESTDiscoveryChecksChildRows(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tickets":
			_, _ = io.WriteString(w, `[{"id":1}]`)
		case "/tickets/1/messages":
			_, _ = io.WriteString(w, `[{"id":1,"parent_id":2}]`)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	kind := &restKind{http: server.Client()}
	src := Source{
		Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"bearer",
		  "root":{"name":"tickets","path":"/tickets","key":["id"]},
		  "child":{"name":"messages","path":"/tickets/{id}/messages","key":["id"]}}`),
		Secret: "synthetic-read-key",
	}
	if _, err := kind.Discover(t.Context(), src); err == nil || !strings.Contains(err.Error(), "reserved parent column") {
		t.Fatalf("child row uses an existing parent column: %v", err)
	}
}

// A windowed child asked for without its root, as once the root went over a
// table limit, fails alone before a page is read.
func TestRESTWindowedChildNeedsItsRoot(t *testing.T) {
	k := &restKind{} // no HTTP client: a request would panic
	src := Source{Secret: "synthetic-read-key", Settings: json.RawMessage(`{"url":"https://helpdesk.example","auth":"bearer",
	  "root":{"name":"tickets","path":"/tickets","key":["id"],"query":{"start":"{from}","end":"{to}"}},
	  "child":{"name":"messages","path":"/tickets/{id}/messages","key":["id"]},"window":{"days":1,"column":"date"}}`)}
	tables := []Table{{Name: "messages"}}
	const want = "table messages can't be synced without table tickets, whose window decides which older rows it keeps"
	sink := &failingSink{}
	if _, err := k.SyncPass(t.Context(), src, tables, map[string]RowWriter{"messages": sink}, nil); err != nil || sink.why == nil || sink.why.Message != want || sink.why.Passing {
		t.Errorf("a writer that fails alone: %v, %+v", err, sink.why)
	}
	var limit *TableLimitError
	if _, err := k.SyncPass(t.Context(), src, tables, map[string]RowWriter{"messages": &rowSink{}}, nil); !errors.As(err, &limit) || limit.Message != want {
		t.Errorf("a writer that can't: %v", err)
	}
}

// An API whose firewall refuses Go's default client reads as one that
// rejected the credential, so every read says it is Foundry's.
func TestRESTNamesItselfToTheAPI(t *testing.T) {
	var agents []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agents = append(agents, r.UserAgent())
		if strings.HasPrefix(r.UserAgent(), "Go-http-client") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, `[{"id":1}]`)
	}))
	defer server.Close()
	kind := &restKind{http: server.Client()}
	for _, request := range []string{`"path":"/tickets"`, `"path":"/tickets","method":"REPORT_POST","body":{}`} {
		_, err := kind.Discover(context.Background(), Source{
			Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"bearer","root":{"name":"tickets","rows":"","key":["id"],` + request + `},` +
				`"child":{"name":"notes","path":"/tickets/{id}/notes","rows":"","key":["id"]}}`),
			Secret: "token",
		})
		if err != nil {
			t.Fatalf("%s: %v", request, err)
		}
	}
	if want := slices.Repeat([]string{"Helix Foundry"}, 4); !slices.Equal(agents, want) {
		t.Fatalf("user agents = %q, want %q", agents, want)
	}
}

func TestRESTBasicAndRateLimit(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			wantPassword := "synthetic:pass"
			if status == http.StatusOK {
				wantPassword = ""
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if name, password, ok := r.BasicAuth(); !ok || name != "reader" || password != wantPassword {
					t.Error("expected HTTP basic authentication")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "180")
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "[]")
			}))
			defer server.Close()
			kind := &restKind{http: server.Client()}
			src := Source{
				Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"basic","allow_empty":true,"root":{"name":"tickets","path":"/tickets","rows":"","key":["id"]}}`),
				Secret:   "reader:" + wantPassword,
			}
			var err error
			src.Settings, err = kind.Prepare(src)
			if err != nil {
				t.Fatal(err)
			}
			d, err := kind.Discover(context.Background(), src)
			switch status {
			case http.StatusOK:
				if err != nil || len(d.Tables) != 1 {
					t.Fatalf("empty rows must still discover the table: %v, %v", d.Tables, err)
				}
			case http.StatusUnauthorized:
				var auth *AuthError
				if !errors.As(err, &auth) {
					t.Fatalf("auth failure: %v", err)
				}
			case http.StatusTooManyRequests:
				var limit *RateLimitError
				if !errors.As(err, &limit) {
					t.Fatalf("rate limit: %v", err)
				}
			}
		})
	}
}

// Offset and linked pages are followed to their end, and a link elsewhere
// never gets the credential.
func TestRESTFollowsOffsetAndLinkedPages(t *testing.T) {
	for _, tc := range []struct {
		name, pagination string
		pages            map[string]string
		rows             int
		want             string
	}{
		{"offset", `"total_rows":"total","pagination":{"offset_param":"offset"}`,
			map[string]string{"": `{"data":[{"id":1},{"id":2}],"total":3}`, "offset=2": `{"data":[{"id":3}],"total":3}`}, 3, ""},
		{"offset runs dry", `"total_rows":"total","pagination":{"offset_param":"offset"}`,
			map[string]string{"": `{"data":[{"id":1}],"total":2}`, "offset=1": `{"data":[],"total":2}`}, 1, "ran out of rows"},
		{"next URL", `"pagination":{"next_link":"next"}`,
			map[string]string{"": `{"data":[{"id":1}],"next":"/rows?cursor=b"}`, "cursor=b": `{"data":[{"id":2}]}`}, 2, ""},
		{"link list", `"pagination":{"next_link":"links"}`,
			map[string]string{"": `{"data":[{"id":1}],"links":[{"rel":"self","href":"/rows"},{"rel":"next","href":"/rows?cursor=b"}]}`,
				"cursor=b": `{"data":[{"id":2}],"links":[]}`}, 2, ""},
		{"a list of relations", `"pagination":{"next_link":"links"}`,
			map[string]string{"": `{"data":[{"id":1}],"links":[{"rel":[],"href":"/"},{"rel":["self"],"href":"/rows"},{"rel":["page","next"],"href":"/rows?cursor=b"}]}`,
				"cursor=b": `{"data":[{"id":2}],"links":[{"rel":["prev"],"href":"/rows"}]}`}, 2, ""},
		{"a relation in another case", `"pagination":{"next_link":"links"}`,
			map[string]string{"": `{"data":[{"id":1}],"links":[{"rel":"Next","href":"/rows?cursor=b"}]}`,
				"cursor=b": `{"data":[{"id":2}],"links":[{"rel":["NEXT"],"href":"/rows?cursor=c"}]}`, "cursor=c": `{"data":[{"id":3}],"links":[]}`}, 3, ""},
		{"a relation that is a number", `"pagination":{"next_link":"links"}`,
			map[string]string{"": `{"data":[{"id":1}],"links":[{"rel":1,"href":"/rows?cursor=b"}]}`}, 1, "next_link"},
		{"a relation that is null", `"pagination":{"next_link":"links"}`,
			map[string]string{"": `{"data":[{"id":1}],"links":[{"rel":null,"href":"/rows?cursor=b"}]}`}, 1, "next_link"},
		{"a list of relations with an object", `"pagination":{"next_link":"links"}`,
			map[string]string{"": `{"data":[{"id":1}],"links":[{"rel":[{"name":"next"}],"href":"/rows?cursor=b"}]}`}, 1, "next_link"},
		{"other origin", `"pagination":{"next_link":"next"}`,
			map[string]string{"": `{"data":[{"id":1}],"next":"https://elsewhere.example/rows?cursor=b"}`}, 1, "next_link"},
		{"other path", `"pagination":{"next_link":"next"}`,
			map[string]string{"": `{"data":[{"id":1}],"next":"/admin?cursor=b"}`}, 1, "next_link"},
		{"next without href", `"pagination":{"next_link":"links"}`,
			map[string]string{"": `{"data":[{"id":1}],"links":[{"rel":"next","url":"/rows?cursor=b"}]}`}, 1, "next_link"},
		{"links without rel", `"pagination":{"next_link":"links"}`,
			map[string]string{"": `{"data":[{"id":1}],"links":["/rows?cursor=b"]}`}, 1, "next_link"},
		{"link changes a fixed filter", `"query":{"status":"open"},"pagination":{"next_link":"next"}`,
			map[string]string{"status=open": `{"data":[{"id":1}],"next":"/rows?status=closed&page=2"}`, "page=2&status=closed": `{"data":[{"id":9}]}`}, 1, "next_link"},
		{"link repeats a fixed filter", `"query":{"status":"open"},"pagination":{"next_link":"next"}`,
			map[string]string{"status=open": `{"data":[{"id":1}],"next":"/rows?status=open&page=2"}`, "page=2&status=open": `{"data":[{"id":2}]}`}, 2, ""},
		{"repeated link", `"pagination":{"next_link":"next"}`,
			map[string]string{"": `{"data":[{"id":1}],"next":"/rows?cursor=b"}`, "cursor=b": `{"data":[{"id":2}],"next":"/rows?cursor=b"}`}, 2, "repeats a cursor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page, ok := tc.pages[r.URL.RawQuery]
				if !ok {
					t.Errorf("unexpected query %q", r.URL.RawQuery)
				}
				_, _ = io.WriteString(w, page)
			}))
			defer server.Close()
			kind := &restKind{http: server.Client()}
			src := Source{Secret: "synthetic-read-key", Settings: json.RawMessage(`{"url":"` + server.URL +
				`","auth":"bearer","root":{"name":"rows","path":"/rows","rows":"data","key":["id"],` + tc.pagination + `}}`)}
			s, err := parseRESTSettings(src.Settings)
			if err != nil {
				t.Fatal(err)
			}
			r := kind.read(src, s)
			rows := 0
			err = r.walk(t.Context(), s.Root, s.Root.Path, func(restRow) error { rows++; return nil })
			if rows != tc.rows || (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("rows = %d, err = %v", rows, err)
			}
		})
	}
}

// A first page without the field next_link names may be the last or the path
// mistyped, so a test takes it and says so, for either table.
func TestRESTDiscoveryWarnsOfNoNextLink(t *testing.T) {
	const linked = `"pagination":{"next_link":"links.next"}`
	for _, tc := range []struct {
		name, body, root, child string
		want                    []string
	}{
		{"no field", `{"data":[{"id":1}],"links":{"nxt":"/rows?page=2"}}`, linked, "", []string{"table rows has no field where next_link says"}},
		{"nor what holds it", `{"data":[{"id":1}]}`, linked, "", []string{"table rows has no field where next_link says"}},
		{"in either table", `{"data":[{"id":1}]}`, linked, linked, []string{"table rows has", "table lines has"}},
		{"in the child alone", `{"data":[{"id":1}]}`, `"query":{}`, linked, []string{"table lines has"}},
		{"null", `{"data":[{"id":1}],"links":{"next":null}}`, linked, linked, nil},
		{"empty", `{"data":[{"id":1}],"links":{"next":""}}`, linked, "", nil},
		{"a list without a next", `{"data":[{"id":1}],"links":{"next":[{"rel":"self","href":"/rows"}]}}`, linked, "", nil},
		{"a link", `{"data":[{"id":1}],"links":{"next":"/rows?page=2"}}`, linked, "", nil},
		{"a total that says it is all", `{"data":[{"id":1}],"total":1}`, linked + `,"total_rows":"total"`, "", nil},
		{"no linked pages", `{"data":[{"id":1}]}`, `"query":{}`, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			definition := `"root":{"name":"rows","path":"/rows","rows":"data","key":["id"],` + tc.root + `}`
			if tc.child != "" {
				definition += `,"child":{"name":"lines","path":"/rows/{id}/lines","rows":"data","key":["id"],` + tc.child + `}`
			}
			kind, src := restPageSource(t, tc.body, definition)
			d, err := kind.Discover(t.Context(), src)
			if err != nil || len(d.Warnings) != len(tc.want) {
				t.Fatalf("Discover = %q, %v, want %q", d.Warnings, err, tc.want)
			}
			for i, want := range tc.want {
				if !strings.Contains(d.Warnings[i], want) || strings.Contains(d.Warnings[i], "nxt") {
					t.Errorf("warning %q, want %q", d.Warnings[i], want)
				}
			}
		})
	}
}

// A page without rows says nothing of its next link.
func TestRESTDiscoveryOfNoRowsWarnsOfNoLink(t *testing.T) {
	kind, src := restPageSource(t, `{"data":[]}`, `"allow_empty":true,"root":{"name":"rows","path":"/rows","rows":"data","key":["id"],"pagination":{"next_link":"next"}}`)
	if d, err := kind.Discover(t.Context(), src); err != nil || len(d.Warnings) != 0 {
		t.Fatalf("Discover = %q, %v", d.Warnings, err)
	}
}

func TestRESTRefusesHalfAPaginationMode(t *testing.T) {
	for _, extra := range []string{
		`"pagination":{"offset_param":"offset"}`,
		`"total_rows":"total","query":{"offset":"0"},"pagination":{"offset_param":"offset"}`,
		`"total_rows":"total","pagination":{"offset_param":"offset","next_link":"next"}`,
	} {
		settings := `{"url":"https://source.example","auth":"bearer","root":{"name":"rows","path":"/rows","rows":"data","key":["id"],` + extra + `}}`
		if _, err := parseRESTSettings(json.RawMessage(settings)); err == nil {
			t.Errorf("accepted %s", extra)
		}
	}
}

func TestRESTBackfillSettings(t *testing.T) {
	definition := func(window, child string) json.RawMessage {
		return json.RawMessage(`{"url":"https://helpdesk.example","auth":"bearer",
		  "root":{"name":"returns","path":"/returns","rows":"data","key":["date"],"query":{"from":"{from}","to":"{to}"}},
		  "child":{"name":"items","path":"/returns/{date}/items","rows":"data","key":["id"]` + child + `},
		  "window":{"column":"date",` + window + `}}`)
	}
	tomorrow := time.Now().UTC().AddDate(0, 0, 1).Format(time.DateOnly)
	for name, c := range map[string]struct{ window, child, want string }{
		"two days":               {`"days":2,"backfill_from":"2024-01-01"`, "", ""},
		"one completed day":      {`"days":1,"completed_days":true,"backfill_from":"2024-01-01"`, "", ""},
		"only today":             {`"days":1,"backfill_from":"2024-01-01"`, "", "at least 2"},
		"a date to come":         {`"days":30,"backfill_from":"` + tomorrow + `"`, "", "past date"},
		"no date":                {`"days":30,"backfill_from":"2024"`, "", "past date"},
		"with a history":         {`"days":30,"backfill_from":"2024-01-01","history_start":"2024-01-01"`, "", "without history_start"},
		"a child with one bound": {`"days":30,"backfill_from":"2024-01-01"`, `,"query":{"since":"{from}"}`, "past date"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseRESTSettings(definition(c.window, c.child))
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
	// A root may take {from} alone, where its rows can say how far a sync got.
	for name, c := range map[string]struct{ window, root, want string }{
		"from alone":               {`"days":30,"backfill_from":"2024-01-01"`, "", ""},
		"from alone, by links":     {`"days":30,"backfill_from":"2024-01-01"`, `,"pagination":{"next_link":"next"}`, ""},
		"from alone, no backfill":  {`"days":30`, "", "{from} alone needs window.backfill_from"},
		"from alone, a history":    {`"days":30,"history_start":"2024-01-01"`, "", "needs {from} and {to}"},
		"from alone, two starts":   {`"days":30,"backfill_from":"2024-01-01","history_start":"2024-01-01"`, "", "without history_start"},
		"from alone, today left":   {`"days":30,"completed_days":true,"backfill_from":"2024-01-01"`, "", "completed_days needs a {to}"},
		"from alone, today only":   {`"days":1,"backfill_from":"2024-01-01"`, "", "at least 2"},
		"from alone, by numbers":   {`"days":30,"backfill_from":"2024-01-01"`, `,"pagination":{"page_param":"page","page_path":"page","total_pages":"pages"}`, "needs cursor or next_link pagination"},
		"from alone, by an offset": {`"days":30,"backfill_from":"2024-01-01"`, `,"total_rows":"total","pagination":{"offset_param":"skip"}`, "needs cursor or next_link pagination"},
	} {
		t.Run(name, func(t *testing.T) {
			raw := strings.NewReplacer(`,"to":"{to}"}`, "}"+c.root).Replace(string(definition(c.window, "")))
			_, err := parseRESTSettings(json.RawMessage(raw))
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
	toOnly := strings.Replace(string(definition(`"days":30,"backfill_from":"2024-01-01"`, "")), `"from":"{from}",`, "", 1)
	if _, err := parseRESTSettings(json.RawMessage(toOnly)); err == nil || !strings.Contains(err.Error(), "needs {from} and {to}") {
		t.Fatalf("a root with an end alone: %v", err)
	}
	tables := []Table{{Name: "returns"}}
	_, _, _, err := (&restKind{}).ResumePass(context.Background(), Source{Settings: definition(`"days":2,"backfill_from":"2024-01-01"`, "")},
		tables, map[string]RowWriter{"returns": &rowSink{}}, noDocuments{}, nil)
	if err == nil || !strings.Contains(err.Error(), "all of its tables") {
		t.Fatalf("a backfill without its child table: %v", err)
	}
}

// A test of a root that takes {from} alone reads the page its first sync does,
// the oldest, and refuses one that isn't in order or has no rows.
func TestRESTEndlessRootDiscover(t *testing.T) {
	for name, c := range map[string]struct{ rows, more, want string }{
		"oldest first":   {`{"id":1,"changed":"2024-01-01T00:00:00Z"},{"id":2,"changed":"2024-01-01T00:00:00Z"},{"id":3,"changed":"2025-06-01T10:00:00+0200"}`, "", ""},
		"newest first":   {`{"id":3,"changed":"2025-06-01T10:00:00Z"},{"id":1,"changed":"2024-01-01T00:00:00Z"}`, "", "isn't ordered by its window column changed, oldest first"},
		"bound ignored":  {`{"id":1,"changed":"2023-12-31T22:59:59Z"}`, "", "dated outside the window"},
		"no rows":        {"", "", "came back with no rows"},
		"no rows is all": {"", `"allow_empty":true,`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Since string }
				_ = json.NewDecoder(r.Body).Decode(&body)
				asked = append(asked, body.Since)
				_, _ = io.WriteString(w, `{"data":[`+c.rows+`]}`)
			}))
			t.Cleanup(server.Close)
			_, err := (&restKind{http: server.Client()}).Discover(context.Background(), Source{Secret: "synthetic-read-key", Settings: json.RawMessage(
				`{"url":"` + server.URL + `","auth":"bearer",` + c.more + `"root":{"name":"tickets","path":"/tickets","method":"REPORT_POST","rows":"data","key":["id"],"body":{"since":"{from}"}},
				  "window":{"days":30,"column":"changed","timezone":"Europe/Berlin","format":"rfc3339","backfill_from":"2024-01-01"}}`)})
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if !slices.Equal(asked, []string{"2024-01-01T00:00:00+01:00"}) {
				t.Fatalf("asked from %v", asked)
			}
		})
	}
}
