package connector

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type historySink struct {
	rowSink
	dates []string
	kept  bool
}

func (s *historySink) WriteJSON(data []byte) error {
	var row struct{ Date string }
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	s.dates = append(s.dates, row.Date)
	return nil
}

func (s *historySink) KeepUnwrittenBefore(time.Time, ...string) error { s.kept = true; return nil }
func (s *historySink) KeepUnwrittenOf(RowWriter, string) error        { s.kept = true; return nil }

// restHistory serves one row a day of each range asked for, but none of the
// slices answer says to leave out or fail.
func restHistory(t *testing.T, key string, answer func(slice int) int) (*restKind, Source, *int) {
	t.Helper()
	slice := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Range []string `json:"date_range"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Range) != 2 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		n := slice
		slice++
		rows := []string{}
		if status := answer(n); status == http.StatusOK {
			from, _ := time.Parse(time.DateOnly, body.Range[0])
			through, _ := time.Parse(time.DateOnly, body.Range[1])
			for day := from; !day.After(through); day = day.AddDate(0, 0, 1) {
				rows = append(rows, `{"date":"`+day.Format(time.DateOnly)+`"}`)
			}
		} else if status != http.StatusNoContent {
			w.WriteHeader(status)
			return
		}
		_, _ = io.WriteString(w, `{"results":[`+strings.Join(rows, ",")+`]}`)
	}))
	t.Cleanup(server.Close)
	start := time.Now().UTC().AddDate(0, 0, -70).Format(time.DateOnly)
	return &restKind{http: server.Client()}, Source{Secret: "synthetic-read-key", Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"bearer",
	  "root":{"name":"visits","path":"/query","method":"REPORT_POST","rows":"results","key":["` + key + `"],"body":{"date_range":["{from}","{through}"]}},
	  "window":{"days":30,"column":"date","completed_days":true,"history_start":"` + start + `"}}`)}, &slice
}

func TestRESTHistoryReadsEveryDayOnce(t *testing.T) {
	for _, empty := range []int{-1, 1} {
		kind, src, slices_ := restHistory(t, "date", func(n int) int {
			if n == empty {
				return http.StatusNoContent
			}
			return http.StatusOK
		})
		sink := &historySink{}
		if _, err := kind.SyncPass(context.Background(), src, []Table{{Name: "visits"}}, map[string]RowWriter{"visits": sink}, nil); err != nil {
			t.Fatal(err)
		}
		var days []string
		for i := range 70 {
			if empty < 0 || i < 30 || i >= 60 {
				days = append(days, time.Now().UTC().AddDate(0, 0, i-70).Format(time.DateOnly))
			}
		}
		if *slices_ != 3 || !slices.Equal(sink.dates, days) || sink.kept {
			t.Errorf("empty slice %d: %d requests, days %v, kept older rows %v", empty, *slices_, sink.dates, sink.kept)
		}
	}
}

func TestRESTHistoryFailsWhole(t *testing.T) {
	for name, answer := range map[string]func(int) int{
		"a later slice fails": func(n int) int {
			if n >= 2 { // retries too
				return http.StatusInternalServerError
			}
			return http.StatusOK
		},
		"no slice has a row": func(int) int { return http.StatusNoContent },
	} {
		kind, src, _ := restHistory(t, "date", answer)
		if _, err := kind.SyncPass(context.Background(), src, []Table{{Name: "visits"}}, map[string]RowWriter{"visits": &historySink{}}, nil); err == nil {
			t.Errorf("%s: published", name)
		}
	}
}

func TestRESTHistoryDefinition(t *testing.T) {
	_, src, _ := restHistory(t, "date", func(int) int { return http.StatusOK })
	// Yesterday is a completed day in every timezone, so also far east of UTC.
	for _, zone := range []string{"Pacific/Kiritimati", "Pacific/Pago_Pago"} {
		at, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		y := time.Now().In(at).AddDate(0, 0, -1).Format(time.DateOnly)
		settings := regexp.MustCompile(`"history_start":"[^"]*"`).ReplaceAllString(string(src.Settings), `"history_start":"`+y+`","timezone":"`+zone+`"`)
		if _, err := parseRESTSettings(json.RawMessage(settings)); err != nil {
			t.Errorf("%s: %v", zone, err)
		}
		settings = strings.Replace(settings, y, time.Now().In(at).Format(time.DateOnly), 1)
		if _, err := parseRESTSettings(json.RawMessage(settings)); err == nil {
			t.Errorf("%s: today was taken", zone)
		}
	}
	// Slices are told apart by the date, so the key must hold it.
	_, other, _ := restHistory(t, "id", func(int) int { return http.StatusOK })
	today := regexp.MustCompile(`"history_start":"[^"]*"`).ReplaceAllString(string(src.Settings), `"history_start":"`+time.Now().UTC().Format(time.DateOnly)+`"`)
	for _, settings := range []string{
		strings.Replace(today, `"completed_days":true`, `"completed_days":false`, 1),
		string(other.Settings),
		strings.Replace(string(src.Settings), `"history_start":"`, `"history_start":"x`, 1),
		strings.Replace(string(src.Settings), `"history_start":"2`, `"history_start":"9`, 1),
	} {
		if _, err := parseRESTSettings(json.RawMessage(settings)); err == nil || !strings.Contains(err.Error(), "history_start") {
			t.Errorf("accepted: %v", err)
		}
	}
}

// A history whose rows all lie before the last part is still one to connect.
func TestRESTHistoryDiscoversOlderRows(t *testing.T) {
	kind, src, _ := restHistory(t, "date", func(n int) int {
		if n < 2 {
			return http.StatusNoContent // the two newest parts, probed first
		}
		return http.StatusOK
	})
	if _, err := kind.Discover(t.Context(), src); err != nil {
		t.Fatal(err)
	}
	kind, src, asked := restHistory(t, "date", func(int) int { return http.StatusNoContent })
	if _, err := kind.Discover(t.Context(), src); err == nil || *asked != 3 {
		t.Fatalf("an empty history: %d requests, err = %v", *asked, err)
	}
}

// restDays is a history of days parts of a day each, whose one row lies on its
// first day. It counts the requests, each of which takes takes.
type restDays struct {
	days, asked int
	takes       time.Duration
	limit       int // the requests it takes before it answers 429; 0 for any
}

func (h *restDays) first() string {
	return time.Now().UTC().AddDate(0, 0, -h.days).Format(time.DateOnly)
}

func (h *restDays) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	h.asked++
	select {
	case <-r.Context().Done():
		return nil, r.Context().Err()
	case <-time.After(h.takes):
	}
	if h.limit > 0 && h.asked > h.limit {
		return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"60"}}, Body: http.NoBody, Request: r}, nil
	}
	body := `[]`
	if r.URL.Query().Get("from") == h.first() {
		body = `[{"date":"` + h.first() + `"}]`
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func (h *restDays) source(more string) (*restKind, Source) {
	return &restKind{http: &http.Client{Transport: h}}, Source{Secret: "synthetic-read-key", Settings: json.RawMessage(`{"url":"https://rows.example","auth":"bearer",` + more + `
	  "root":{"name":"visits","path":"/visits","key":["date"],"query":{"from":"{from}","to":"{to}"}},
	  "window":{"days":1,"column":"date","completed_days":true,"history_start":"` + h.first() + `"}}`)}
}

// A person waits on a test, so it looks back over a history's parts only so
// often and so long. What it didn't see is no word on whether the history is
// empty: it is taken with a warning, and a sync reads every part.
func TestRESTHistoryDiscoveryIsBounded(t *testing.T) {
	for _, tc := range []struct {
		name        string
		days, asked int
		takes, took time.Duration
		more        string
		warned      bool
	}{
		{"the last part a test asks for", 24, 24, time.Second, 24 * time.Second, "", false},
		{"more parts than a test asks for", 25, 24, time.Second, 24 * time.Second, "", true},
		{"which allow_empty changes nothing of", 25, 24, time.Second, 24 * time.Second, `"allow_empty":true,`, true},
		{"parts that take too long", 10, 4, 9 * time.Second, 30 * time.Second, "", true},
		{"a first part that takes it all", 10, 1, 35 * time.Second, 35 * time.Second, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := &restDays{days: tc.days, takes: tc.takes}
				kind, src := h.source(tc.more)
				began := time.Now()
				d, err := kind.Discover(t.Context(), src)
				if err != nil || len(d.Tables) != 1 {
					t.Fatalf("Discover = %v, %v", d.Tables, err)
				}
				if took := time.Since(began); h.asked != tc.asked || took != tc.took {
					t.Errorf("%d requests in %s, want %d in %s", h.asked, took, tc.asked, tc.took)
				}
				if warned := len(d.Warnings) == 1 && strings.Contains(d.Warnings[0], "no rows in the newest part of its history"); warned != tc.warned || !tc.warned && len(d.Warnings) != 0 {
					t.Errorf("warnings = %q", d.Warnings)
				}
				h.asked = 0
				sink := &historySink{}
				if _, err := kind.SyncPass(t.Context(), src, []Table{{Name: "visits"}}, map[string]RowWriter{"visits": sink}, nil); err != nil {
					t.Fatal(err)
				}
				if h.asked != tc.days || len(sink.dates) != 1 {
					t.Errorf("a sync made %d requests for %d parts and read %v", h.asked, tc.days, sink.dates)
				}
			})
		})
	}
}

// A history of more parts than request_limit can't be synced, whether or not
// the test would have come that far.
func TestRESTHistoryNeedsARequestAPart(t *testing.T) {
	for limit, fails := range map[string]bool{"49": true, "50": false} {
		h := &restDays{days: 50}
		kind, src := h.source(`"request_limit":` + limit + `,`)
		var fix *InvalidError
		if _, err := kind.Discover(t.Context(), src); errors.As(err, &fix) != fails || (err != nil) != fails || fails && h.asked != 0 {
			t.Errorf("request_limit %s: %d requests, err = %v", limit, h.asked, err)
		}
		if _, err := kind.SyncPass(t.Context(), src, []Table{{Name: "visits"}}, map[string]RowWriter{"visits": &historySink{}}, nil); errors.As(err, &fix) != fails || (err != nil) != fails {
			t.Errorf("request_limit %s: a sync = %v", limit, err)
		}
	}
}

// A source that limits its rate part way through a look back is not refused
// for it, as one that takes no request at all is.
func TestRESTHistoryDiscoveryMeetsARateLimit(t *testing.T) {
	for _, limit := range []int{10, 1} {
		synctest.Test(t, func(t *testing.T) {
			kind, src := (&restDays{days: 20, limit: limit}).source("")
			d, err := kind.Discover(Interactive(t.Context()), src)
			if err != nil || len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "no rows in the newest part of its history") {
				t.Fatalf("limit %d: Discover = %q, %v", limit, d.Warnings, err)
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		h := &restDays{days: 20, limit: 1, asked: 1}
		kind, src := h.source("")
		var limited *RateLimitError
		if _, err := kind.Discover(Interactive(t.Context()), src); !errors.As(err, &limited) {
			t.Fatalf("Discover = %v, want the rate limit", err)
		}
	})
}

// A test its caller gave up on, or ran out of time for, is not one that saw
// too little.
func TestRESTHistoryDiscoveryEndsWithItsCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kind, src := (&restDays{days: 10, takes: 9 * time.Second}).source("")
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		if _, err := kind.Discover(ctx, src); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Discover = %v", err)
		}
	})
}

// A child that filters by the window is asked for every part of the history.
func TestRESTHistoryReadsChildrenOfEveryPart(t *testing.T) {
	start := time.Now().UTC().AddDate(0, 0, -70)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		from, to := r.URL.Query().Get("from"), r.URL.Query().Get("through")
		rows := []string{}
		// One parent on the first day, with one child row forty days later.
		if r.URL.Path == "/orders" {
			if day := start.Format(time.DateOnly); day >= from && day <= to {
				rows = append(rows, `{"date":"`+day+`","id":"a"}`)
			}
		} else if day := start.AddDate(0, 0, 40).Format(time.DateOnly); day >= from && day <= to {
			rows = append(rows, `{"line":1}`)
		}
		_, _ = io.WriteString(w, `[`+strings.Join(rows, ",")+`]`)
	}))
	defer server.Close()
	kind := &restKind{http: server.Client()}
	src := Source{Secret: "synthetic-read-key", Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"bearer",
	  "root":{"name":"orders","path":"/orders","key":["date"],"query":{"from":"{from}","through":"{through}"}},
	  "child":{"name":"lines","path":"/orders/{date}/lines","key":["line"],"query":{"from":"{from}","through":"{through}"}},
	  "window":{"days":30,"column":"date","completed_days":true,"history_start":"` + start.Format(time.DateOnly) + `"}}`)}
	lines := &rowSink{}
	if _, err := kind.SyncPass(t.Context(), src, []Table{{Name: "orders"}, {Name: "lines"}}, map[string]RowWriter{"orders": &rowSink{}, "lines": lines}, nil); err != nil {
		t.Fatal(err)
	}
	if len(lines.rows) != 1 {
		t.Fatalf("child rows = %d, want 1", len(lines.rows))
	}
}

// A test asks for nothing before history_start, which the API may refuse.
func TestRESTHistoryDiscoveryStartsAtHistoryStart(t *testing.T) {
	start := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("from") < start {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `[{"date":"`+start+`"}]`)
	}))
	defer server.Close()
	kind := &restKind{http: server.Client()}
	src := Source{Secret: "synthetic-read-key", Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"bearer",
	  "root":{"name":"orders","path":"/orders","key":["date"],"query":{"from":"{from}","through":"{through}"}},
	  "window":{"days":30,"column":"date","completed_days":true,"history_start":"` + start + `"}}`)}
	if _, err := kind.Discover(t.Context(), src); err != nil {
		t.Fatal(err)
	}
}

// A child endpoint may give a row again in a later part of a history.
func TestRESTHistoryWritesAChildRowOnce(t *testing.T) {
	start := time.Now().UTC().AddDate(0, 0, -70).Format(time.DateOnly)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/orders":
			_, _ = io.WriteString(w, `[{"line":1}]`)
		case r.URL.Query().Get("from") == start:
			_, _ = io.WriteString(w, `[{"date":"`+start+`"}]`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
	defer server.Close()
	kind := &restKind{http: server.Client()}
	for name, tc := range map[string]struct {
		query string
		fails bool
	}{
		"one upper bound": {`{"through":"{through}"}`, false},
		"one lower bound": {`{"from":"{from}"}`, false},
		"both bounds":     {`{"from":"{from}","through":"{through}"}`, true},
	} {
		src := Source{Secret: "synthetic-read-key", Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"bearer",
		  "root":{"name":"orders","path":"/orders","key":["date"],"query":{"from":"{from}","through":"{through}"}},
		  "child":{"name":"lines","path":"/orders/{date}/lines","key":["line"],"query":` + tc.query + `},
		  "window":{"days":30,"column":"date","completed_days":true,"history_start":"` + start + `"}}`)}
		lines := &rowSink{}
		_, err := kind.SyncPass(t.Context(), src, []Table{{Name: "orders"}, {Name: "lines"}}, map[string]RowWriter{"orders": &rowSink{}, "lines": lines}, nil)
		if (err != nil) != tc.fails || !tc.fails && len(lines.rows) != 1 {
			t.Errorf("%s: rows = %d, err = %v", name, len(lines.rows), err)
		}
	}
}
