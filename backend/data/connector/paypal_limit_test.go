package connector

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A long Retry-After reaches the worker, from the token and from a read.
func TestPayPalKeepsRetryAfter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	_, tokenErr := k.token(t.Context(), PayPalSettings{ClientID: "synthetic"}, "synthetic")
	_, pageErr := k.page(t.Context(), PayPalSettings{}, &paypalAuth{}, 1, 1)
	for _, err := range []error{tokenErr, pageErr} {
		var limit *RateLimitError
		if !errors.As(err, &limit) || time.Until(limit.Until) < 59*time.Minute {
			t.Fatalf("err = %v", err)
		}
	}
}

// A row repeated from an earlier page may hide a shifted-out one.
func TestPayPalFailsARowRepeatedAcrossPages(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		row := `{"transaction_info":{"transaction_id":"T","transaction_event_code":"E","transaction_updated_date":"2026-01-01T00:00:00Z","transaction_amount":{"value":"1","currency_code":"EUR"}}}`
		rows := strings.Repeat(row+",", paypalPageSize-1) + row
		if r.URL.Query().Get("page") == "2" {
			rows = row
		}
		_, _ = fmt.Fprintf(w, `{"total_items":%d,"total_pages":2,"page":%s,"transaction_details":[%s]}`, paypalPageSize+1, r.URL.Query().Get("page"), rows)
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	err := k.transactionWindow(t.Context(), PayPalSettings{}, &paypalAuth{}, (&discardRows{}).Write, nil, map[[2]string]string{})
	if err == nil || !strings.Contains(err.Error(), "repeated a transaction key") {
		t.Fatalf("err = %v", err)
	}
}

// Only balance-affecting entries are asked for: the others repeat one ID and
// event code with each update.
func TestPayPalReadsBalanceAffectingEntries(t *testing.T) {
	asked := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Query().Get("balance_affecting_records_only")
		_, _ = io.WriteString(w, `{"total_items":0,"total_pages":0,"page":1,"transaction_details":[]}`)
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	if _, err := k.page(t.Context(), PayPalSettings{}, &paypalAuth{}, 1, 1); err != nil || asked != "Y" {
		t.Fatalf("asked = %q, err = %v", asked, err)
	}
}

// The disputes list ends at 50 pages; a full last one is not the whole list.
func TestPayPalFailsAFullDisputeList(t *testing.T) {
	var page int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, paypalDisputePath+"/"); ok {
			_, _ = fmt.Fprintf(w, `{"dispute_id":%q,"create_time":"2026-01-01T00:00:00Z","update_time":"2026-01-01T00:00:00Z","status":"OPEN","reason":"OTHER"}`, id)
			return
		}
		page++
		items := make([]string, 50)
		for i := range items {
			items[i] = fmt.Sprintf(`{"dispute_id":"D%d-%d"}`, page, i)
		}
		next := ""
		if page < 50 {
			next = fmt.Sprintf(`{"rel":"next","href":"%s?page=%d"}`, paypalDisputePath, page+1)
		}
		_, _ = fmt.Fprintf(w, `{"items":[%s],"links":[%s]}`, strings.Join(items, ","), next)
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	var limit *TableLimitError
	if err := k.disputes(t.Context(), &paypalAuth{}, time.Now().AddDate(0, -1, 0), time.Now(), &discardRows{}); !errors.As(err, &limit) {
		t.Fatalf("page %d, err = %v", page, err)
	}
}

// A dispute list or detail PayPal refuses costs only the disputes table.
func TestPayPalFailsDisputesAlone(t *testing.T) {
	for _, refused := range []string{paypalDisputePath, paypalDisputePath + "/D1"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == refused {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, `{"items":[{"dispute_id":"D1"}],"links":[]}`)
		}))
		defer server.Close()
		k := &paypalKind{base: server.URL, http: server.Client()}
		var limit *TableLimitError
		if err := k.disputes(t.Context(), &paypalAuth{}, time.Now().AddDate(0, -1, 0), time.Now(), &discardRows{}); !errors.As(err, &limit) {
			t.Fatalf("%s: err = %v", refused, err)
		}
	}
}

// A rejected token, a spent rate limit or an outage is not the disputes
// table's alone.
func TestPayPalDisputesFailTheSync(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(status)
		}))
		defer server.Close()
		k := &paypalKind{base: server.URL, http: server.Client()}
		err := k.disputes(t.Context(), &paypalAuth{}, time.Now().AddDate(0, -1, 0), time.Now(), &discardRows{})
		var limit *TableLimitError
		if err == nil || errors.As(err, &limit) {
			t.Fatalf("HTTP %d: err = %v", status, err)
		}
	}
}

// A window over the row limit is halved until each part fits.
func TestPayPalHalvesAFullWindow(t *testing.T) {
	var reads int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		from, _ := time.Parse(time.RFC3339, r.URL.Query().Get("start_date"))
		to, _ := time.Parse(time.RFC3339, r.URL.Query().Get("end_date"))
		if to.Sub(from) > 10*24*time.Hour {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"name":"RESULTSET_TOO_LARGE"}`)
			return
		}
		reads++
		_, _ = io.WriteString(w, `{"total_items":0,"total_pages":0,"page":1}`)
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := k.transactions(t.Context(), start, start.AddDate(0, 0, 31), &paypalAuth{}, nil); err != nil || reads != 4 {
		t.Fatalf("reads = %d, err = %v", reads, err)
	}
}

// A spent rate limit or an outage fails the sync; a refused transactions read
// costs its table, and none halves the window.
func TestPayPalTransactionsFailures(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		var reads int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			reads++
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(status)
		}))
		defer server.Close()
		k := &paypalKind{base: server.URL, http: server.Client()}
		start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		err := k.transactions(t.Context(), start, start.AddDate(0, 0, 31), &paypalAuth{}, &discardRows{})
		var table *TableLimitError
		if err == nil || errors.As(err, &table) != (status == http.StatusBadRequest || status == http.StatusForbidden) || reads != 1 {
			t.Fatalf("HTTP %d: reads = %d, err = %v", status, reads, err)
		}
	}
}

// An outage while one dispute is read, or a connection that drops, is the
// sync's too.
func TestPayPalOutagesFailTheSync(t *testing.T) {
	var limit *TableLimitError
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != paypalDisputePath {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, `{"items":[{"dispute_id":"D1"}],"links":[]}`)
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	if err := k.disputes(t.Context(), &paypalAuth{}, time.Now().AddDate(0, -1, 0), time.Now(), &discardRows{}); err == nil || errors.As(err, &limit) {
		t.Fatalf("a dispute's outage = %v", err)
	}
	down := errors.New("connection refused")
	k.http = &http.Client{Transport: failingTransport{down}}
	start := time.Now().AddDate(0, -1, 0)
	if err := k.transactions(t.Context(), start, time.Now(), &paypalAuth{}, &discardRows{}); !errors.Is(err, down) || errors.As(err, &limit) {
		t.Fatalf("no connection = %v", err)
	}
}

type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

// What PayPal answers that can't be read fails its table, saying why; what
// Foundry's own writer refuses stays the writer's.
func TestPayPalSaysWhyTransactionsFail(t *testing.T) {
	row := `{"transaction_info":{"transaction_id":"T","transaction_event_code":"E","transaction_updated_date":"2026-01-01T00:00:00Z","transaction_amount":{"value":%q,"currency_code":"EUR"}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"total_items":2,"total_pages":1,"page":1,"transaction_details":[`+row+","+row+`]}`, "1", "2")
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	err := k.transactions(t.Context(), start, start.AddDate(0, 0, 1), &paypalAuth{}, &discardRows{})
	var table *TableLimitError
	if !errors.As(err, &table) || table.Message != "table transactions can't be synced: PayPal transactions page 1 repeated a transaction key" {
		t.Fatalf("a repeated key = %v", err)
	}
	full := errors.New("the table is full")
	table = nil
	if err = k.transactions(t.Context(), start, start.AddDate(0, 0, 1), &paypalAuth{}, &refusingRows{err: full}); !errors.Is(err, full) || errors.As(err, &table) {
		t.Fatalf("the writer's error = %v", err)
	}
}

type refusingRows struct {
	discardRows
	err error
}

func (r *refusingRows) Write(map[string]any) error { return r.err }
