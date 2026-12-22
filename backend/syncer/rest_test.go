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
	  "child":{"name":"messages","path":"/tickets/{id}/messages","rows":"data","key":["id"],"cursor_path":"next","cursor_param":"page"}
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
