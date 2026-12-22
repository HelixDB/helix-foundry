package syncer

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/connector"
)

// Route the synthetic public HTTPS origin to the local TLS fixture, without
// changing the connector's Host, request construction, or redirect policy.
func restFixture(t *testing.T, handler http.HandlerFunc, definition string) fixture {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	original := http.DefaultTransport
	transport := original.(*http.Transport).Clone()
	transport.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "helpdesk.example:443" {
			return nil, fmt.Errorf("unexpected dial: %s", addr)
		}
		tlsConfig := server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
		dialer := tls.Dialer{Config: tlsConfig}
		return dialer.DialContext(ctx, network, server.Listener.Addr().String())
	}
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = original
		transport.CloseIdleConnections()
	})
	f := newFixture(t, "", "rest", definition, plan{code: "pro"})
	kind, err := f.syncer.Catalog.Kind("rest")
	if err != nil {
		t.Fatal(err)
	}
	cfg := f.store.connectors["conn-1"]
	cfg.Config, err = kind.Prepare(connector.Source{Settings: cfg.Config, Secret: "sk_test_abc"})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestRESTHelpdeskSync(t *testing.T) {
	var phase atomic.Int32
	f := restFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Host != "helpdesk.example" || r.Header.Get("Authorization") != "Bearer sk_test_abc" {
			t.Error("expected an authenticated GET to the configured host")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/tickets":
			switch r.URL.Query().Get("page") {
			case "":
				fmt.Fprint(w, `{"data":[{"id":1}],"next":"second"}`)
			case "second":
				fmt.Fprint(w, `{"data":[{"id":2}],"next":null}`)
			default:
				t.Error("unexpected ticket cursor")
				w.WriteHeader(http.StatusBadRequest)
			}
		case "/tickets/1/messages":
			if phase.Load() == 0 {
				fmt.Fprint(w, `{"data":[{"id":1},{"id":2}],"next":null}`)
			} else {
				fmt.Fprint(w, `{"data":[{"id":1}],"next":null}`)
			}
		case "/tickets/2/messages":
			if r.URL.Query().Get("page") == "" {
				fmt.Fprint(w, `{"data":[{"id":1}],"next":"second"}`)
			} else if phase.Load() == 1 {
				w.WriteHeader(http.StatusNotImplemented)
			} else if phase.Load() == 2 {
				fmt.Fprint(w, `{"data":[]}`) // a missing cursor is not end-of-stream
			} else if phase.Load() == 5 {
				fmt.Fprint(w, `{"data":[],"next":"second"}`)
			} else if phase.Load() == 6 {
				fmt.Fprint(w, `{"data":[{"id":1}],"next":null}`)
			} else if phase.Load() == 7 {
				w.WriteHeader(http.StatusNotFound)
			} else if phase.Load() == 4 {
				w.Header().Set("Location", "https://another.example/")
				w.WriteHeader(http.StatusTemporaryRedirect)
			} else {
				fmt.Fprint(w, `{"data":[],"next":null}`)
			}
		default:
			t.Error("unexpected helpdesk route")
			w.WriteHeader(http.StatusNotFound)
		}
	}, `{
	  "url":"https://helpdesk.example","auth":"bearer",
	  "root":{"name":"tickets","path":"/tickets","rows":"data","key":["id"],"cursor_path":"next","cursor_param":"page"},
	  "child":{"name":"messages","path":"/tickets/{id}/messages","rows":"data","key":["id"],"cursor_path":"next","cursor_param":"page","skip_missing":true}
	}`)
	ctx := context.Background()
	f.run(t, "sync-1")
	m := f.store.tables["messages"]
	if string(m.PrimaryKey) != `["parent_id","id"]` || !strings.Contains(string(m.ForeignKeys), `"referenced_table":"tickets"`) {
		t.Fatalf("message key or parent link missing: %s, %s", m.PrimaryKey, m.ForeignKeys)
	}
	want := []string{`{"id":1,"parent_id":1}`, `{"id":1,"parent_id":2}`, `{"id":2,"parent_id":1}`}
	if got := f.snapshotRows(t, "messages"); !reflect.DeepEqual(got, want) {
		t.Fatalf("messages = %v, want %v", got, want)
	}
	before := f.published()
	for _, failure := range []struct {
		phase int32
		want  string
	}{
		{1, "HTTP 501"},
		{2, "valid cursor or explicit null"},
		{5, "repeats a cursor"},
		{6, "repeats a row key"},
		{7, "HTTP 404"},
	} {
		phase.Store(failure.phase)
		if _, err := f.syncer.Run(ctx, newSync(fmt.Sprintf("failed-%d", failure.phase))); err == nil || !strings.Contains(err.Error(), failure.want) {
			t.Fatalf("page failure %d: %v", failure.phase, err)
		}
		if !reflect.DeepEqual(f.published(), before) {
			t.Fatal("incomplete page changed a published table")
		}
	}
	phase.Store(3)
	f.run(t, "retry")
	want = want[:2]
	if got := f.snapshotRows(t, "messages"); !reflect.DeepEqual(got, want) {
		t.Fatalf("retry messages = %v, want %v", got, want)
	}
	before = f.published()
	f.run(t, "replay")
	if !reflect.DeepEqual(f.published(), before) {
		t.Fatal("identical replay published new snapshots")
	}
	phase.Store(4)
	if _, err := f.syncer.Run(ctx, newSync("redirect")); err == nil || !strings.Contains(err.Error(), "HTTP 307") {
		t.Fatalf("REST must refuse, not follow, redirects: %v", err)
	}
	if !reflect.DeepEqual(f.published(), before) {
		t.Fatal("redirect changed a published table")
	}
}

func TestRESTCompositeCursorSync(t *testing.T) {
	var phase atomic.Int32
	f := restFixture(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/api/v1/tickets":
			switch q.Get("cursor_id") {
			case "":
				if q.Has("cursor") || q.Get("limit") != "100" {
					t.Error("unexpected initial ticket query")
				}
				fmt.Fprint(w, `{"object":"list","data":[{"id":1}],"pagination":{"has_more":true,"next_cursor":{"cursor":"2026-04-01T10:00:00Z","cursor_id":1}}}`)
			case "1":
				if q.Get("cursor") != "2026-04-01T10:00:00Z" {
					t.Error("the ticket query lost one component of the cursor")
				}
				fmt.Fprint(w, `{"object":"list","data":[{"id":1},{"id":2}],"pagination":{"has_more":true,"next_cursor":{"cursor":"2026-04-01T10:00:00Z","cursor_id":2}}}`)
			case "2":
				switch phase.Load() {
				case 1:
					fmt.Fprint(w, `{"object":"list","data":[{"id":3}],"pagination":{"has_more":true,"next_cursor":{"cursor":"2026-04-01T10:00:00Z"}}}`)
				case 2:
					fmt.Fprint(w, `{"object":"list","data":[{"id":2,"subject":"changed"}],"pagination":{"has_more":false}}`)
				case 3:
					fmt.Fprint(w, `{"object":"list","data":[{"id":3}],"pagination":{"has_more":true,"next_cursor":{"cursor":"2026-04-01T10:00:00Z","cursor_id":1}}}`)
				case 4:
					fmt.Fprint(w, `{"object":"list","data":[{"id":3}],"pagination":{}}`)
				default:
					fmt.Fprint(w, `{"object":"list","data":[{"id":3}],"pagination":{"has_more":false}}`)
				}
			default:
				t.Error("unexpected ticket cursor")
				w.WriteHeader(http.StatusBadRequest)
			}
		case "/api/v1/tickets/1/messages":
			fmt.Fprint(w, `{"object":"list","ticket_id":1,"data":[{"id":7}]}`)
		case "/api/v1/tickets/2/messages":
			w.WriteHeader(http.StatusNotFound)
		case "/api/v1/tickets/3/messages":
			switch phase.Load() {
			case 5:
				w.WriteHeader(http.StatusUnauthorized)
			case 6:
				w.WriteHeader(http.StatusNotFound)
			default:
				fmt.Fprint(w, `{"object":"list","ticket_id":3,"data":[{"id":7}]}`)
			}
		default:
			t.Error("unexpected Resolvia route")
			w.WriteHeader(http.StatusBadRequest)
		}
	}, `{
	  "url":"https://helpdesk.example","auth":"bearer",
	  "root":{"name":"tickets","path":"/api/v1/tickets","rows":"data","key":["id"],"query":{"limit":"100"},
	    "pagination":{"cursor_params":{"cursor":"pagination.next_cursor.cursor","cursor_id":"pagination.next_cursor.cursor_id"},
	      "has_more":"pagination.has_more","allow_boundary_overlap":true}},
	  "child":{"name":"messages","path":"/api/v1/tickets/{id}/messages","rows":"data","key":["id"],"skip_missing":true}
	}`)
	f.run(t, "initial")
	if got := f.snapshotRows(t, "tickets"); len(got) != 3 {
		t.Fatalf("tickets = %v", got)
	}
	if got := f.snapshotRows(t, "messages"); !reflect.DeepEqual(got, []string{`{"id":7,"parent_id":1}`, `{"id":7,"parent_id":3}`}) {
		t.Fatalf("messages = %v", got)
	}
	before := f.published()
	f.run(t, "replay")
	if !reflect.DeepEqual(f.published(), before) {
		t.Fatal("identical replay published new snapshots")
	}
	for i, want := range []string{"valid cursor", "repeats a row key", "repeats a cursor", "has_more", "denied access"} {
		phase.Store(int32(i + 1))
		if _, err := f.syncer.Run(context.Background(), newSync(fmt.Sprintf("failed-%d", i))); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected %q, got %v", want, err)
		}
		if !reflect.DeepEqual(f.published(), before) {
			t.Fatal("incomplete read changed the previous snapshots")
		}
	}
	phase.Store(6)
	f.run(t, "missing")
	if got := f.snapshotRows(t, "messages"); !reflect.DeepEqual(got, []string{`{"id":7,"parent_id":1}`}) {
		t.Fatalf("missing child membership = %v", got)
	}
}

func TestRESTNumberedPagesAndChildBudget(t *testing.T) {
	var phase, children atomic.Int32
	f := restFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/items") {
			children.Add(1)
			fmt.Fprint(w, `{"object":"list","data":[{"id":1}]}`)
			return
		}
		if r.URL.Path != "/api/v1/returns" {
			t.Error("unexpected Resolvia route")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		page := 0
		if n, _ := fmt.Sscan(r.URL.Query().Get("page"), &page); n != 1 || page < 1 || page > 11 {
			t.Error("missing or unexpected one-based page number")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var data []map[string]int
		for i := (page-1)*100 + 1; i <= page*100 && i <= 1001; i++ {
			data = append(data, map[string]int{"id": i})
		}
		total := 1001
		if page == 11 && phase.Load() == 1 {
			total++
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list", "data": data,
			"pagination": map[string]any{"page": page, "limit": 100, "total_pages": 11, "total": total, "has_more": page < 11},
		})
	}, `{
	  "url":"https://helpdesk.example","auth":"bearer","request_limit":1012,
	  "root":{"name":"returns","path":"/api/v1/returns","rows":"data","key":["id"],"query":{"limit":"100"},
	    "pagination":{"page_param":"page","page_path":"pagination.page","total_pages":"pagination.total_pages"},
	    "total_rows":"pagination.total"},
	  "child":{"name":"return_items","path":"/api/v1/returns/{id}/items","rows":"data","key":["id"],"skip_missing":true}
	}`)
	f.syncer.MaxRows = 1100
	f.run(t, "initial")
	if got := f.snapshotRows(t, "return_items"); len(got) != 1001 || children.Load() != 1001 {
		t.Fatalf("items=%d child requests=%d", len(got), children.Load())
	}
	before := f.published()
	phase.Store(1)
	if _, err := f.syncer.Run(context.Background(), newSync("changed-total")); err == nil || !strings.Contains(err.Error(), "total row count changed") {
		t.Fatalf("changed count: %v", err)
	}
	phase.Store(0)
	cfg := f.store.connectors["conn-1"]
	cfg.Config = json.RawMessage(strings.Replace(string(cfg.Config), `"request_limit":1012`, `"request_limit":1011`, 1))
	children.Store(0)
	if _, err := f.syncer.Run(context.Background(), newSync("budget")); err == nil || !strings.Contains(err.Error(), "page budget exhausted") {
		t.Fatalf("exhausted budget: %v", err)
	}
	if children.Load() != 1000 || !reflect.DeepEqual(f.published(), before) {
		t.Fatal("budget did not bound the walk or a failed read replaced the previous snapshots")
	}
}

func TestRESTProjectedCalendarReportSync(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	beforeRead := time.Now().In(berlin)
	var phase atomic.Int32
	var day atomic.Value
	f := restFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var report struct {
			Site       string   `json:"site_id"`
			Range      []string `json:"date_range"`
			Dimensions []string `json:"dimensions"`
			Metrics    []string `json:"metrics"`
			Include    struct {
				Total bool `json:"total_rows"`
			} `json:"include"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/query" ||
			json.NewDecoder(r.Body).Decode(&report) != nil || len(report.Range) != 2 || !report.Include.Total ||
			report.Site != "site.example" || !reflect.DeepEqual(report.Dimensions, []string{"time:day", "visit:source"}) ||
			!reflect.DeepEqual(report.Metrics, []string{"visits", "visit_duration"}) {
			t.Error("expected a read-only Stats API v2 request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		matches := func(now time.Time) bool {
			return reflect.DeepEqual(report.Range, []string{now.AddDate(0, 0, -2).Format(time.DateOnly), now.AddDate(0, 0, -1).Format(time.DateOnly)})
		}
		if !matches(beforeRead) && !matches(time.Now().In(berlin)) {
			t.Errorf("expected two completed Berlin dates, with an inclusive end; got %v", report.Range)
		}
		day.Store(report.Range[1])
		switch phase.Load() {
		case 1:
			fmt.Fprintf(w, `{"results":[{"dimensions":[%q,"Search"],"metrics":[3,null]}],"meta":{"total_rows":2}}`, report.Range[1])
		case 2:
			fmt.Fprintf(w, `{"results":[{"dimensions":[%q,"Search"],"metrics":[3]}],"meta":{"total_rows":1}}`, report.Range[1])
		case 3:
			fmt.Fprint(w, `{"results":[],"meta":{"total_rows":0}}`)
		default:
			fmt.Fprintf(w, `{"results":[{"dimensions":[%q,"Search"],"metrics":[3,null]}],"meta":{"total_rows":1}}`, report.Range[1])
		}
	}, `{
	  "url":"https://helpdesk.example","auth":"bearer",
	  "root":{"name":"source_daily","path":"/api/v2/query","method":"REPORT_POST","rows":"results",
	    "project":{"date":"dimensions.0","source":"dimensions.1","visits":"metrics.0","visit_duration":"metrics.1"},
	    "key":["date","source"],"total_rows":"meta.total_rows",
	    "body":{"site_id":"site.example","date_range":["{from}","{through}"],"dimensions":["time:day","visit:source"],
	      "metrics":["visits","visit_duration"],"include":{"total_rows":true}}},
	  "window":{"days":2,"column":"date","timezone":"Europe/Berlin","completed_days":true}
	}`)
	f.run(t, "initial")
	want := fmt.Sprintf(`{"date":%q,"source":"Search","visit_duration":null,"visits":3}`, day.Load())
	if got := f.snapshotRows(t, "source_daily"); !reflect.DeepEqual(got, []string{want}) {
		t.Fatalf("projected report = %v, want %s", got, want)
	}
	before := f.published()
	for i, want := range []string{"total row count", "projected column"} {
		phase.Store(int32(i + 1))
		if _, err := f.syncer.Run(context.Background(), newSync(fmt.Sprintf("failed-%d", i))); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected %q, got %v", want, err)
		}
		if !reflect.DeepEqual(f.published(), before) {
			t.Fatal("incomplete report changed the previous snapshot")
		}
	}
	phase.Store(3)
	f.run(t, "empty")
	if got := f.snapshotRows(t, "source_daily"); !reflect.DeepEqual(got, []string{""}) {
		t.Fatalf("a checked empty report retained in-window rows: %q", got)
	}
}

func TestRESTReportSync(t *testing.T) {
	now := time.Now().UTC()
	today, yesterday := now.Format(time.DateOnly), now.AddDate(0, 0, -1).Format(time.DateOnly)
	tomorrow := now.AddDate(0, 0, 1).Format(time.DateOnly)
	var phase atomic.Int32
	f := restFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var report struct {
			Metrics []string `json:"metrics"`
			Range   []string `json:"range"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/items:report/" ||
			r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != "Bearer sk_test_abc" ||
			json.NewDecoder(r.Body).Decode(&report) != nil || !reflect.DeepEqual(report.Metrics, []string{"visits"}) {
			t.Error("expected the configured authenticated read-only POST")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		from := yesterday
		if phase.Load() != 0 {
			from = today
		}
		if !reflect.DeepEqual(report.Range, []string{from, tomorrow}) {
			t.Errorf("window = %v, want %s through %s (exclusive)", report.Range, from, tomorrow)
		}
		if phase.Load() == 0 {
			fmt.Fprintf(w, `{"results":[[%q,"web",3],[%q,"web",4]]}`, yesterday, today)
		} else {
			fmt.Fprintf(w, `{"results":[[%q,"web",5]]}`, today)
		}
	}, `{
	  "url":"https://helpdesk.example","auth":"bearer",
	  "root":{"name":"daily","path":"/v1/items:report/","method":"REPORT_POST","rows":"results",
	    "columns":["date","source","visits"],"key":["date","source"],
	    "body":{"metrics":["visits"],"range":["{from}","{to}"]}},
	  "window":{"days":2,"column":"date"}
	}`)
	f.run(t, "report")
	phase.Store(1)
	// Advance the lower bound without waiting for the UTC day to change.
	cfg := f.store.connectors["conn-1"]
	cfg.Config = json.RawMessage(strings.Replace(string(cfg.Config), `"days":2`, `"days":1`, 1))
	f.run(t, "reread")
	want := []string{
		fmt.Sprintf(`{"date":%q,"source":"web","visits":3}`, yesterday),
		fmt.Sprintf(`{"date":%q,"source":"web","visits":5}`, today),
	}
	if got := f.snapshotRows(t, "daily"); !reflect.DeepEqual(got, want) {
		t.Fatalf("report = %v, want %v", got, want)
	}
}

func TestRESTWindowKeepsChildrenOfOlderParents(t *testing.T) {
	now := time.Now().UTC()
	today, yesterday := now.Format(time.DateOnly), now.AddDate(0, 0, -1).Format(time.DateOnly)
	tomorrow := now.AddDate(0, 0, 1).Format(time.DateOnly)
	f := restFixture(t, func(w http.ResponseWriter, r *http.Request) {
		from := r.URL.Query().Get("start")
		switch r.URL.Path {
		case "/tickets":
			if r.URL.Query().Get("end") != tomorrow || (from != today && from != yesterday) {
				t.Error("unexpected query window")
				w.WriteHeader(http.StatusBadRequest)
			} else if from == yesterday {
				fmt.Fprintf(w, `[{"id":1,"date":%q},{"id":2,"date":%q}]`, yesterday, today)
			} else {
				fmt.Fprintf(w, `[{"id":2,"date":%q}]`, today)
			}
		case "/tickets/1/messages":
			fmt.Fprint(w, `[{"id":1}]`)
		case "/tickets/2/messages":
			// The second scan removes the current parent's message.
			if r.URL.Query().Get("start") == yesterday {
				fmt.Fprint(w, `[{"id":1}]`)
			} else {
				fmt.Fprint(w, `[]`)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}, `{
	  "url":"https://helpdesk.example","auth":"bearer",
	  "root":{"name":"tickets","path":"/tickets","key":["id"],"query":{"start":"{from}","end":"{to}"}},
	  "child":{"name":"messages","path":"/tickets/{id}/messages","key":["id"],"query":{"start":"{from}"}},
	  "window":{"days":2,"column":"date"}
	}`)
	f.run(t, "initial")
	if got := f.snapshotRows(t, "messages"); len(got) != 2 {
		t.Fatalf("initial messages = %v", got)
	}
	cfg := f.store.connectors["conn-1"]
	cfg.Config = json.RawMessage(strings.Replace(string(cfg.Config), `"days":2`, `"days":1`, 1))
	f.run(t, "reread")
	want := []string{`{"id":1,"parent_id":1}`}
	if got := f.snapshotRows(t, "messages"); !reflect.DeepEqual(got, want) {
		t.Fatalf("reread messages = %v, want %v", got, want)
	}
}
