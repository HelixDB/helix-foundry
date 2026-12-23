package connector

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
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
		`{"url":"https://rows.example","auth":"pasted-secret"}`:                                                                          "field auth must be bearer or basic",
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

func manyRESTFields(n int) string {
	var out strings.Builder
	for i := range n {
		out.WriteString(`,"f` + strconv.Itoa(i) + `":1`)
	}
	return out.String()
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
