package syncer

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Route the synthetic public HTTPS origin to the local TLS fixture, without
// changing the connector's Host, request construction, or redirect policy.
func restFixture(t *testing.T, handler http.HandlerFunc, definition string) fixture {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	original := http.DefaultTransport
	transport := original.(*http.Transport).Clone()
	// A table's children are read several at once: at the default of two idle
	// connections most of those requests would make a TLS handshake each,
	// which is most of a test's time.
	transport.MaxIdleConnsPerHost = transport.MaxIdleConns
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

// refuses runs a sync that must fail saying want, for good (which pauses the
// connection) or to be retried, and leave every published table as it was.
func (f fixture) refuses(t *testing.T, id, want string, permanent bool) {
	t.Helper()
	before := f.published()
	_, err := f.syncer.Run(context.Background(), newSync(id))
	var failure *Failure
	if !errors.As(err, &failure) || !strings.Contains(failure.Message, want) {
		t.Fatalf("sync %s = %v, want %q", id, err, want)
	}
	if failure.Permanent != permanent {
		t.Fatalf("%q: permanent = %t, want %t", failure.Message, failure.Permanent, permanent)
	}
	if !reflect.DeepEqual(f.published(), before) {
		t.Fatalf("sync %s failed and changed a published table", id)
	}
}

// storedColumns are the names connector_tables keeps for a table.
func (f fixture) storedColumns(t *testing.T, table string) []string {
	t.Helper()
	var columns []connector.Column
	if err := json.Unmarshal(f.store.tables[table].Columns, &columns); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range columns {
		names = append(names, c.Name)
	}
	return names
}

// What the source answers may differ at the next read, so those failures are
// retried; what only an edit of the definition fixes pauses the connection.
func TestRESTFailuresRetryOrPause(t *testing.T) {
	const numbered = `"pagination":{"page_param":"page","page_path":"page","total_pages":"pages"},"total_rows":"total"`
	const cursor = `"cursor_path":"next","cursor_param":"page"`
	page := func(ids string, number, pages, total int) string {
		return fmt.Sprintf(`{"data":[%s],"page":%d,"pages":%d,"total":%d}`, ids, number, pages, total)
	}
	numberedPages := []string{page(`{"id":1}`, 1, 2, 2), page(`{"id":2}`, 2, 2, 2)}
	cursorPages := []string{`{"data":[{"id":1}],"next":"2"}`, `{"data":[{"id":2}],"next":null}`}
	const linked = `"pagination":{"next_link":"next"}`
	linkedPages := []string{`{"data":[{"id":1}],"next":"/tickets?page=2"}`, `{"data":[{"id":2}],"next":null}`}
	for _, tc := range []struct {
		name, root string
		good, bad  []string
		want       string
		permanent  bool
	}{
		{"a later linked page fails", linked, linkedPages, []string{linkedPages[0], `{"error":"busy"}`}, "without an array of rows", false},
		{"a row moves to the next page", numbered, numberedPages, []string{numberedPages[0], page(`{"id":1}`, 2, 2, 2)}, "changed while Helix read it (it repeats a row key)", false},
		{"the total changes", numbered, numberedPages, []string{numberedPages[0], page(`{"id":2}`, 2, 2, 3)}, "total row count changed", false},
		{"the page count changes", numbered, numberedPages, []string{numberedPages[0], page(`{"id":2}`, 2, 3, 2)}, "total page count changed", false},
		{"the total is not the rows'", numbered, numberedPages, []string{page(`{"id":1}`, 1, 2, 3), page(`{"id":2}`, 2, 2, 3)}, "total row count does not match", false},
		{"one page of more rows than the total", numbered, numberedPages, []string{page(`{"id":1},{"id":2}`, 1, 1, 1)}, "total row count does not match", false},
		{"the first page is another", numbered, numberedPages, []string{page(`{"id":1}`, 0, 2, 2)}, "requested page number", false},
		{"a later page is another", numbered, numberedPages, []string{numberedPages[0], page(`{"id":2}`, 1, 2, 2)}, "requested page number", false},
		{"a page past the last", numbered, numberedPages, []string{page(`{"id":1}`, 1, 0, 1)}, "requested page number", false},
		{"an empty page in the middle", numbered, numberedPages, []string{page(`{"id":1}`, 1, 3, 2), page("", 2, 3, 2)}, "requested page number", false},
		{"a maintenance page", numbered, numberedPages, []string{"<html>back soon</html>"}, "not complete JSON", false},
		{"a page cut short", numbered, numberedPages, []string{numberedPages[0], numberedPages[1][:20]}, "not complete JSON", false},
		{"a page over the limit", numbered, numberedPages, []string{numberedPages[0], strings.Repeat(" ", 64<<20)}, "a page over 64 MB", false},
		{"an error in place of a later page", numbered, numberedPages, []string{numberedPages[0], `{"error":"busy"}`}, "without an array of rows", false},
		{"a later page without its total", numbered, numberedPages, []string{numberedPages[0], `{"data":[{"id":2}],"page":2,"pages":2}`}, "no whole number where total_rows says", false},
		{"a cursor repeats", cursor, cursorPages, []string{cursorPages[0], `{"data":[{"id":2}],"next":"2"}`}, "repeats a cursor", false},
		{"a later page without its cursor", cursor, cursorPages, []string{cursorPages[0], `{"data":[{"id":2}]}`}, "valid cursor or explicit null", false},
		{"no rows", cursor, cursorPages, []string{`{"data":[],"next":null}`}, "came back with no rows", false},
		// The definition read well before, so the source answered badly.
		{"an error in place of the first page", numbered, numberedPages, []string{`{"error":"maintenance"}`}, "without an array of rows", false},
		{"one page of fewer rows than the total", numbered, numberedPages, []string{page(`{"id":1}`, 1, 1, 2)}, "gave 1 of its 2 rows and no further page", false},
		{"rows elsewhere", numbered, numberedPages, []string{`{"items":[{"id":1}],"page":1,"pages":1,"total":1}`}, "without an array of rows", false},
		{"no page number", numbered, numberedPages, []string{`{"data":[{"id":1}],"pages":1,"total":1}`}, "page_path and total_pages", false},
		{"no total", numbered, numberedPages, []string{`{"data":[{"id":1}],"page":1,"pages":1}`}, "no whole number where total_rows says", false},
		{"no cursor", cursor, cursorPages, []string{`{"data":[{"id":1}]}`}, "valid cursor or explicit null", false},
		{"a row without its key", numbered, numberedPages, []string{page(`{"name":"a"}`, 1, 1, 1)}, "without a usable key: id", true},
		{"a later page with a field name past the limit", cursor, cursorPages, []string{cursorPages[0], `{"data":[{"id":2,"` + strings.Repeat("n", 256) + `":0}],"next":null}`}, "a field name longer than 255 bytes", true},
		{"a row that is no object", numbered, numberedPages, []string{page(`[1]`, 1, 1, 1)}, "not a JSON object", true},
		{"keys that read alike", numbered, numberedPages, []string{page(`{"id":"a\ud83d"},{"id":"a\ud83e"}`, 1, 1, 2)}, "repeats a row key", false},
		{"a value nested too deep", numbered, numberedPages, []string{page(`{"id":1,"v":`+strings.Repeat("[", 64)+strings.Repeat("]", 64)+`}`, 1, 1, 1)}, "table tickets has a value nested more than 64 levels deep in its field v", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pages atomic.Pointer[[]string]
			pages.Store(&tc.good)
			f := restFixture(t, func(w http.ResponseWriter, r *http.Request) {
				number := 1
				if at := r.URL.Query().Get("page"); at != "" {
					if _, err := fmt.Sscan(at, &number); err != nil {
						t.Errorf("page = %q", at)
					}
				}
				if served := *pages.Load(); number <= len(served) {
					fmt.Fprint(w, served[number-1])
				} else {
					t.Errorf("page %d was asked for", number)
				}
			}, `{"url":"https://helpdesk.example","auth":"bearer","root":{"name":"tickets","path":"/tickets","rows":"data","key":["id"],`+tc.root+`}}`)
			f.run(t, "good")
			pages.Store(&tc.bad)
			f.refuses(t, "bad", tc.want, tc.permanent)
			pages.Store(&tc.good)
			f.run(t, "again")
			if got := f.snapshotRows(t, "tickets"); !reflect.DeepEqual(got, []string{`{"id":1}`, `{"id":2}`}) {
				t.Fatalf("tickets = %v", got)
			}
		})
	}
}

// A definition that takes no rows as an answer lets a root empty its table.
func TestRESTAllowsAnEmptyRoot(t *testing.T) {
	var empty atomic.Bool
	const definition = `{"url":"https://helpdesk.example","auth":"bearer","root":{"name":"tickets","path":"/tickets","key":["id"]},
	  "child":{"name":"messages","path":"/tickets/{id}/messages","key":["id"]}}`
	f := restFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		if empty.Load() {
			fmt.Fprint(w, `[]`)
		} else {
			fmt.Fprint(w, `[{"id":1}]`)
		}
	}, definition)
	f.run(t, "one")
	empty.Store(true)
	f.refuses(t, "none", "came back with no rows", false)
	cfg := f.store.connectors["conn-1"]
	cfg.Config = json.RawMessage(strings.Replace(definition, `"auth"`, `"allow_empty":true,"auth"`, 1))
	f.run(t, "allowed")
	for table, want := range map[string][]string{"tickets": {"id"}, "messages": {"id", "parent_id"}} {
		if got := f.snapshotRows(t, table); !reflect.DeepEqual(got, []string{""}) {
			t.Errorf("%s = %q", table, got)
		}
		if got := f.storedColumns(t, table); !reflect.DeepEqual(got, want) {
			t.Errorf("%s columns = %v, want %v", table, got, want)
		}
	}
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
				fmt.Fprint(w, `{"data":[{"id":1,"subject":"a"}],"next":"second"}`)
			case "second":
				fmt.Fprint(w, `{"data":[{"id":2,"open":true}],"next":null}`)
			default:
				t.Error("unexpected ticket cursor")
				w.WriteHeader(http.StatusBadRequest)
			}
		case "/tickets/1/messages":
			if phase.Load() == 8 {
				fmt.Fprint(w, `{"ok":false}`) // an error sent as HTTP 200
			} else if phase.Load() == 0 {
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
	for table, want := range map[string][]string{"tickets": {"id", "open", "subject"}, "messages": {"id", "parent_id"}} {
		if got := f.storedColumns(t, table); !reflect.DeepEqual(got, want) {
			t.Errorf("%s columns = %v, want %v", table, got, want)
		}
	}
	for _, failure := range []struct {
		phase int32
		want  string
	}{
		{1, "HTTP 501"},
		{2, "valid cursor or explicit null"},
		{5, "repeats a cursor"},
		{6, "repeats a row key"},
		{7, "HTTP 404"},
		{8, "without an array of rows"},
	} {
		phase.Store(failure.phase)
		f.refuses(t, fmt.Sprintf("failed-%d", failure.phase), failure.want, false)
	}
	phase.Store(3)
	f.run(t, "retry")
	want = want[:2]
	if got := f.snapshotRows(t, "messages"); !reflect.DeepEqual(got, want) {
		t.Fatalf("retry messages = %v, want %v", got, want)
	}
	before := f.published()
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
		f.refuses(t, fmt.Sprintf("failed-%d", i), want, want == "denied access")
	}
	phase.Store(6)
	f.run(t, "missing")
	if got := f.snapshotRows(t, "messages"); !reflect.DeepEqual(got, []string{`{"id":7,"parent_id":1}`}) {
		t.Fatalf("missing child membership = %v", got)
	}
}

// A key is hashed, followed to its children and stored as one and the same
// text, whatever the source made of it.
func TestRESTKeysAreStoredAsHashed(t *testing.T) {
	long := strings.Repeat("9", 400)
	f := restFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/tickets":
			if r.URL.Query().Get("after") == "" {
				fmt.Fprint(w, `{"data":[{"id":`+long+`},{"id":"a\ud83d","note":"b\ud83d","c\ud83d":1}],"next":2,"more":true}`)
			} else {
				fmt.Fprint(w, `{"data":[ {"id":"a\ud83d", "note":"b\ud83d", "c\ud83d":1} ],"more":false}`)
			}
		case "/tickets/" + long + "/messages":
			fmt.Fprint(w, `[]`)
		case "/tickets/a%EF%BF%BD/messages":
			fmt.Fprint(w, `[{"id":"\ud83d"}]`)
		default:
			t.Errorf("unexpected path %s", r.URL.EscapedPath())
			w.WriteHeader(http.StatusBadRequest)
		}
	}, `{
	  "url":"https://helpdesk.example","auth":"bearer",
	  "root":{"name":"tickets","path":"/tickets","rows":"data","key":["id"],
	    "pagination":{"cursor_params":{"after":"next"},"has_more":"more","allow_boundary_overlap":true}},
	  "child":{"name":"messages","path":"/tickets/{id}/messages","key":["id"]}
	}`)
	f.run(t, "first")
	for table, want := range map[string][]string{
		"tickets":  {"{\"c�\":1,\"id\":\"a�\",\"note\":\"b�\"}", `{"id":"` + long + `"}`},
		"messages": {"{\"id\":\"�\",\"parent_id\":\"a�\"}"},
	} {
		if got := f.snapshotRows(t, table); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %q, want %q", table, got, want)
		}
	}
	if got, want := f.storedColumns(t, "tickets"), []string{"c�", "id", "note"}; !reflect.DeepEqual(got, want) {
		t.Errorf("columns = %q, want %q", got, want)
	}
	before := f.published()
	f.run(t, "replay")
	if !reflect.DeepEqual(f.published(), before) {
		t.Fatal("identical replay published new snapshots")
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
		// Rows move between the root's pages the longer they stay open.
		if children.Load() != 0 {
			t.Error("a root page was read after a child")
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
	phase.Store(1)
	children.Store(0)
	f.refuses(t, "changed-total", "total row count changed", false)
	phase.Store(0)
	cfg := f.store.connectors["conn-1"]
	cfg.Config = json.RawMessage(strings.Replace(string(cfg.Config), `"request_limit":1012`, `"request_limit":1011`, 1))
	f.refuses(t, "budget", "page budget exhausted", true)
	if children.Load() != 0 {
		t.Fatal("a read whose parents outnumber its requests still read children")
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
	for i, want := range []string{"1 of its 2 rows", "projected column"} {
		phase.Store(int32(i + 1))
		f.refuses(t, fmt.Sprintf("failed-%d", i), want, want == "projected column")
	}
	phase.Store(3)
	f.run(t, "empty")
	if got := f.snapshotRows(t, "source_daily"); !reflect.DeepEqual(got, []string{""}) {
		t.Fatalf("a checked empty report retained in-window rows: %q", got)
	}
}

// A table over a limit keeps its last snapshot and names itself and the
// limit. The other table goes on, except a windowed root's child, which keeps
// its older rows by the root's: it fails with the root.
func TestRESTTableOverALimit(t *testing.T) {
	now := time.Now().UTC()
	today, yesterday := now.Format(time.DateOnly), now.AddDate(0, 0, -1).Format(time.DateOnly)
	ticket := func(id int, date, note string) string {
		return fmt.Sprintf(`{"date":%q,"id":%d,"note":%q}`, date, id, note)
	}
	message := func(parent int, note string) string {
		return fmt.Sprintf(`{"id":7,"note":%q,"parent_id":%d}`, note, parent)
	}
	long := strings.Repeat("x", 300)
	const (
		bytes = " holds more than 300 bytes, the most one table may hold"
		rows  = " has more than 2 rows, the most one table may hold"
		child = "; table messages can't be synced without table tickets, whose window decides which older rows it keeps"
	)
	old := map[string][]string{
		"tickets":  {ticket(1, yesterday, "old"), ticket(2, today, "old")},
		"messages": {message(1, "old"), message(2, "old")},
	}
	for _, tc := range []struct {
		name            string
		windowed, first bool // first is a connection's first sync
		// What the source answers next: its tickets, and the note of each message.
		tickets []string
		note    string
		// The whole failure, and the tables that published all the same.
		want      string
		published []string
	}{
		{"a windowed root over the byte limit", true, false, []string{ticket(2, today, long)}, "new", "table tickets" + bytes + child, nil},
		{"a windowed root over the row limit", true, false, []string{ticket(2, today, "new"), ticket(3, today, "new"), ticket(4, today, "new")}, "new", "table tickets" + rows + child, nil},
		{"a windowed root over the limit at its first sync", true, true, []string{ticket(2, today, long)}, "new", "table tickets" + bytes + child, nil},
		{"a windowed root's child over the limit", true, false, []string{ticket(2, today, "new")}, long, "table messages" + bytes, []string{"tickets"}},
		{"a root over the limit without a window", false, false, []string{ticket(2, today, long)}, "new", "table tickets" + bytes, []string{"messages"}},
		{"a child over the limit without a window", false, false, []string{ticket(2, today, "new")}, long, "table messages" + bytes, []string{"tickets"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var next atomic.Bool
			next.Store(tc.first)
			query, window := "", ""
			if tc.windowed {
				query, window = `,"query":{"start":"{from}","end":"{to}"}`, `,"window":{"days":2,"column":"date"}`
			}
			f := restFixture(t, func(w http.ResponseWriter, r *http.Request) {
				tickets, note := old["tickets"], "old"
				if next.Load() {
					tickets, note = tc.tickets, tc.note
				}
				if r.URL.Path == "/tickets" {
					fmt.Fprintf(w, "[%s]", strings.Join(tickets, ","))
				} else {
					fmt.Fprintf(w, `[{"id":7,"note":%q}]`, note)
				}
			}, `{"url":"https://helpdesk.example","auth":"bearer",
			  "root":{"name":"tickets","path":"/tickets","key":["id"]`+query+`},
			  "child":{"name":"messages","path":"/tickets/{id}/messages","key":["id"]}`+window+`}`)
			held := func() map[string][]string {
				tables := map[string][]string{}
				for table := range f.store.tables {
					tables[table] = f.snapshotRows(t, table)
				}
				return tables
			}
			want := map[string][]string{}
			if !tc.first {
				f.run(t, "good")
				want = maps.Clone(old)
			}
			// What the source answers next is of today alone, as is the window.
			next.Store(true)
			cfg := f.store.connectors["conn-1"]
			cfg.Config = json.RawMessage(strings.Replace(string(cfg.Config), `"days":2`, `"days":1`, 1))
			read := map[string][]string{"tickets": slices.Clone(tc.tickets)}
			for _, row := range tc.tickets {
				var parent struct{ ID int }
				if err := json.Unmarshal([]byte(row), &parent); err != nil {
					t.Fatal(err)
				}
				read["messages"] = append(read["messages"], message(parent.ID, tc.note))
			}
			for table := range read {
				if tc.windowed && !tc.first {
					read[table] = append(read[table], old[table][0])
				}
				slices.Sort(read[table])
			}
			for _, table := range tc.published {
				want[table] = read[table]
			}

			maxRows, maxBytes := f.syncer.MaxRows, f.syncer.MaxBytes
			f.syncer.MaxRows, f.syncer.MaxBytes = 2, 300
			_, err := f.syncer.Run(context.Background(), newSync("over"))
			fl := failure(t, err)
			if message, other := strings.CutSuffix(fl.Message, "; the other tables synced"); message != tc.want || other != (tc.published != nil) {
				t.Errorf("failure = %q, want %q", fl.Message, tc.want)
			}
			// A sync that published nothing pauses the connection.
			if fl.Permanent != (tc.published == nil) || fl.TablesFailed != (tc.published != nil) {
				t.Errorf("permanent = %t, tables failed = %t", fl.Permanent, fl.TablesFailed)
			}
			if got := held(); !reflect.DeepEqual(got, want) {
				t.Errorf("after the limit = %v, want %v", got, want)
			}
			f.syncer.MaxRows, f.syncer.MaxBytes = maxRows, maxBytes
			f.run(t, "under")
			if got := held(); !reflect.DeepEqual(got, read) {
				t.Errorf("once under the limit = %v, want %v", got, read)
			}
		})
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

// The ontology engine learns a file's columns, and which hold objects, from
// its first engine.CatalogRows records, so a table of plain objects
// starts with rows that hold the fields its first ones leave out.
func TestRESTSparseFields(t *testing.T) {
	var served []map[string]any
	for i := range engine.CatalogRows + 1 {
		served = append(served, map[string]any{"id": i + 1})
	}
	served[4]["closed"] = nil
	served[engine.CatalogRows]["closed"] = map[string]any{"reason": "fixed"}
	f := restFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(served)
	}, `{"url":"https://helpdesk.example","auth":"bearer","allow_empty":true,"root":{"name":"tickets","path":"/tickets","key":["id"]}}`)
	// The table is as large as one may be.
	f.syncer.MaxRows, f.syncer.MaxBytes = int64(len(served)), 0
	for _, row := range served {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		f.syncer.MaxBytes += int64(len(line)) + 1
	}
	rows := func() []string { return lines(t, f.snapshots.objects[f.store.tables["tickets"].S3Key]) }
	batches := func() []*model.ConnectorChangeBatch { return f.store.batches["tickets"] }

	f.run(t, "initial")
	if got, want := rows()[:3], []string{`{"id":1}`, `{"closed":{"reason":"fixed"},"id":1001}`, `{"id":2}`}; !slices.Equal(got, want) {
		t.Fatalf("first rows = %s, want %s", got, want)
	}
	if n := len(rows()); n != engine.CatalogRows+1 || f.store.tables["tickets"].RowCount != int64(n) {
		t.Fatalf("rows = %d, recorded as %d", n, f.store.tables["tickets"].RowCount)
	}

	// The same rows again, and in another order, are no change.
	before := f.published()
	f.run(t, "replay")
	slices.Reverse(served)
	f.run(t, "reordered")
	if !slices.Equal(f.published(), before) || len(batches()) != 1 {
		t.Fatal("unchanged rows published a new snapshot")
	}

	// A new field of the last row updates that row alone, as the snapshot
	// writes it.
	f.syncer.MaxBytes += int64(len(`,"owner":"ada"`))
	served[engine.CatalogRows]["owner"] = "ada"
	f.run(t, "new-field")
	if got, want := rows()[:3], []string{`{"closed":{"reason":"fixed"},"id":1001}`, `{"id":1,"owner":"ada"}`, `{"id":1000}`}; !slices.Equal(got, want) {
		t.Fatalf("first rows = %s, want %s", got, want)
	}
	b := batches()[1]
	if b.Kind != model.ConnectorChangesBatch || b.Inserts != 0 || b.Updates != 1 || b.Deletes != 0 {
		t.Fatalf("a new field's batch = %+v", b)
	}
	if got, want := lines(t, f.snapshots.objects[*b.S3Key]), []string{`{"op":"upsert","key":{"id":1},"row":{"id":1,"owner":"ada"}}`}; !slices.Equal(got, want) {
		t.Fatalf("a new field's changes = %v, want %v", got, want)
	}

	served = []map[string]any{}
	f.run(t, "emptied")
	if got := f.storedColumns(t, "tickets"); f.store.tables["tickets"].RowCount != 0 || !slices.Equal(got, []string{"id"}) {
		t.Fatalf("an emptied table = %+v, columns %v", f.store.tables["tickets"], got)
	}
}

// The stored rows a window keeps go last, and may alone hold a field.
func TestRESTSparseFieldsOfKeptRows(t *testing.T) {
	now := time.Now().UTC()
	today, yesterday := now.Format(time.DateOnly), now.AddDate(0, 0, -1).Format(time.DateOnly)
	f := restFixture(t, func(w http.ResponseWriter, r *http.Request) {
		served := []map[string]any{{"id": 0, "date": yesterday, "legacy": map[string]any{"code": 7}}}
		if r.URL.Query().Get("start") != yesterday {
			served = nil
			for i := range engine.CatalogRows {
				served = append(served, map[string]any{"id": i + 1, "date": today})
			}
		}
		_ = json.NewEncoder(w).Encode(served)
	}, `{"url":"https://helpdesk.example","auth":"bearer","window":{"days":2,"column":"date"},
	  "root":{"name":"tickets","path":"/tickets","key":["id"],"query":{"start":"{from}","end":"{to}"}}}`)
	f.syncer.MaxRows = engine.CatalogRows + 1
	f.run(t, "initial")
	cfg := f.store.connectors["conn-1"]
	cfg.Config = json.RawMessage(strings.Replace(string(cfg.Config), `"days":2`, `"days":1`, 1))
	f.run(t, "reread")
	rows := lines(t, f.snapshots.objects[f.store.tables["tickets"].S3Key])
	want := []string{fmt.Sprintf(`{"date":%q,"id":1}`, today), fmt.Sprintf(`{"date":%q,"id":0,"legacy":{"code":7}}`, yesterday)}
	if len(rows) != engine.CatalogRows+1 || !slices.Equal(rows[:2], want) {
		t.Fatalf("%d rows, the first %s, want %s", len(rows), rows[:2], want)
	}
	before := f.published()
	f.run(t, "replay")
	if !slices.Equal(f.published(), before) {
		t.Fatal("an identical read of the window published a new snapshot")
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
				fmt.Fprintf(w, `[{"id":1,"date":%q,"legacy":true},{"id":2,"date":%q}]`, yesterday, today)
			} else {
				fmt.Fprintf(w, `[{"id":2,"date":%q,"new":true}]`, today)
			}
		case "/tickets/1/messages":
			fmt.Fprint(w, `[{"id":1,"note":"a"}]`)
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
	want := []string{`{"id":1,"note":"a","parent_id":1}`}
	if got := f.snapshotRows(t, "messages"); !reflect.DeepEqual(got, want) {
		t.Fatalf("reread messages = %v, want %v", got, want)
	}
	// The columns are those of the rows read and of the older ones kept.
	for table, want := range map[string][]string{"tickets": {"date", "id", "legacy", "new"}, "messages": {"id", "note", "parent_id"}} {
		if got := f.storedColumns(t, table); !reflect.DeepEqual(got, want) {
			t.Errorf("%s columns = %v, want %v", table, got, want)
		}
	}
}

// A child that fails, or a cancelled sync, aborts the children still in
// flight and publishes none of the rows already read.
func TestRESTAbortsChildrenInFlight(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel bool
	}{{"a child fails", false}, {"the sync is cancelled", true}} {
		t.Run(tc.name, func(t *testing.T) {
			var bad atomic.Bool
			blocked, answered, aborted := make(chan struct{}), make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := restFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/tickets":
					fmt.Fprint(w, `[{"id":1},{"id":2},{"id":3}]`)
				case !bad.Load():
					fmt.Fprint(w, `[{"id":1}]`)
				case r.URL.Path == "/tickets/1/messages":
					fmt.Fprint(w, `[{"id":2}]`)
					close(answered)
				case r.URL.Path == "/tickets/2/messages":
					close(blocked)
					select {
					case <-r.Context().Done():
						close(aborted)
					case <-time.After(10 * time.Second):
					}
				default:
					<-blocked
					<-answered
					if tc.cancel {
						cancel()
						<-r.Context().Done()
						return
					}
					w.WriteHeader(http.StatusNotFound)
				}
			}, `{"url":"https://helpdesk.example","auth":"bearer",
			  "root":{"name":"tickets","path":"/tickets","key":["id"]},
			  "child":{"name":"messages","path":"/tickets/{id}/messages","key":["id"]}}`)
			f.run(t, "initial")
			before := f.published()
			bad.Store(true)
			if _, err := f.syncer.Run(ctx, newSync("bad")); err == nil {
				t.Fatal("the sync succeeded")
			}
			select {
			case <-aborted:
			case <-time.After(5 * time.Second):
				t.Fatal("the child in flight was not aborted")
			}
			if !reflect.DeepEqual(f.published(), before) {
				t.Fatal("a partial read changed a published table")
			}
		})
	}
}
