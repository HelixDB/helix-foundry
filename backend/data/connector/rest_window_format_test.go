package connector

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type keptSink struct {
	historySink
	before time.Time
}

func (s *keptSink) KeepUnwrittenBefore(at time.Time, _ ...string) error { s.before = at; return nil }

// A rolling window keeps the stored rows older than its first midnight.
func TestRESTWindowDateTimeKeepsOlderRows(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"results":[{"date":"`+r.URL.Query().Get("start")+`"}]}`)
	}))
	t.Cleanup(server.Close)
	settings := `{"url":"` + server.URL + `","auth":"bearer",
	  "root":{"name":"visits","path":"/query","rows":"results","key":["date"],"query":{"start":"{from}","end":"{to}"}},
	  "window":{"days":7,"column":"date","timezone":"Europe/Berlin","format":"rfc3339"}}`
	sink := &keptSink{}
	src := Source{Secret: "synthetic-read-key", Settings: json.RawMessage(settings)}
	if _, err := (&restKind{http: server.Client()}).SyncPass(context.Background(), src, []Table{{Name: "visits"}}, map[string]RowWriter{"visits": sink}, nil); err != nil {
		t.Fatal(err)
	}
	if len(sink.dates) != 1 || sink.before.Format(time.RFC3339) != sink.dates[0] {
		t.Errorf("keeps rows before %v, asked from %v", sink.before, sink.dates)
	}
}

// An API that refuses bare dates is read in parts with date-time bounds, its
// rows dated at both ends of each part with an offset without a colon.
func TestRESTWindowDateTimeBounds(t *testing.T) {
	const offset = "2006-01-02T15:04:05Z0700"
	parts := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		from, errFrom := time.Parse(time.RFC3339, r.URL.Query().Get("start"))
		through, errThrough := time.Parse(time.RFC3339, r.URL.Query().Get("end"))
		if errFrom != nil || errThrough != nil || from.Hour() != 0 || through.Second() != 59 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		parts++
		_, _ = io.WriteString(w, `{"results":[{"date":"`+from.UTC().Format(offset)+`"},{"date":"`+through.Format(offset)+`"}]}`)
	}))
	t.Cleanup(server.Close)
	start := time.Now().UTC().AddDate(0, 0, -70).Format(time.DateOnly)
	settings := `{"url":"` + server.URL + `","auth":"bearer",
	  "root":{"name":"visits","path":"/query","rows":"results","key":["date"],"query":{"start":"{from}","end":"{through}"}},
	  "window":{"days":30,"column":"date","completed_days":true,"timezone":"Europe/Berlin","format":"rfc3339","history_start":"` + start + `"}}`
	kind := &restKind{http: server.Client()}
	sink := &historySink{}
	src := Source{Secret: "synthetic-read-key", Settings: json.RawMessage(settings)}
	if _, err := kind.SyncPass(context.Background(), src, []Table{{Name: "visits"}}, map[string]RowWriter{"visits": sink}, nil); err != nil {
		t.Fatal(err)
	}
	if parts < 3 || len(sink.dates) != 2*parts {
		t.Errorf("%d parts, %d rows", parts, len(sink.dates))
	}
	if _, err := parseRESTSettings(json.RawMessage(`{"url":"https://api.example","auth":"bearer","root":{"name":"a","path":"/a","rows":"r","key":["date"],"query":{"s":"{from}","e":"{to}"}},"window":{"days":1,"column":"date","format":"unix"}}`)); err == nil {
		t.Error("an unknown format was taken")
	}
}
