package connector

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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
	amounts := [2]string{"1", "2"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"total_items":2,"total_pages":1,"page":1,"transaction_details":[`+row+","+row+`]}`, amounts[0], amounts[1])
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	err := k.transactions(t.Context(), start, start.AddDate(0, 0, 1), &paypalAuth{}, &discardRows{})
	var table *TableLimitError
	if !errors.As(err, &table) || table.Message != "table transactions can't be synced: PayPal transactions page 1 repeated a transaction key" {
		t.Fatalf("a repeated key = %v", err)
	}
	amounts[1] = "1"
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

// One day of balances or one span of summaries PayPal refuses, or answers
// without what was asked, costs only that table, which says why. A spent rate
// limit or an outage is the sync's.
func TestPayPalFailsBalancesAndSummariesAlone(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	settings, _ := json.Marshal(PayPalSettings{ClientID: "id", StartDate: start.Format(time.RFC3339), EndDate: start.AddDate(0, 0, 40).Format(time.RFC3339)})
	for _, c := range []struct {
		table  string
		status int
		body   string
		want   string // "" for the sync's own failure
	}{
		{table: paypalBalances, status: 400, want: "table balances can't be synced: PayPal balances returned HTTP 400"},
		{table: paypalBalances, status: 403, want: "table balances can't be synced: enable PayPal balances read permission for the app"},
		{table: paypalBalances, status: 200, body: `{"as_of_time":"2026-01-03T00:00:00Z"}`, want: "table balances can't be synced: PayPal did not provide balances for 2026-01-03T00:00:00Z"},
		{table: paypalBalances, status: 429},
		{table: paypalBalances, status: 503},
		{table: paypalDailySummary, status: 400, want: "table daily_summary can't be synced: PayPal daily_summary returned HTTP 400"},
		{table: paypalBalanceSummary, status: 400, want: "table balance_net_summary can't be synced: PayPal balance_net_summary returned HTTP 400"},
		{table: paypalDailySummary, status: 429},
		{table: paypalBalanceSummary, status: 503},
	} {
		t.Run(fmt.Sprintf("%s %d %s", c.table, c.status, c.body), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				switch {
				case r.URL.Path == "/v1/oauth2/token":
					_, _ = io.WriteString(w, `{"access_token":"synthetic"}`)
				case q.Get("as_of_time") == "2026-01-03T00:00:00Z" || q.Get("from_date") == "2026-02-01":
					w.Header().Set("Retry-After", "3600")
					w.WriteHeader(c.status)
					_, _ = io.WriteString(w, c.body)
				case q.Get("as_of_time") != "":
					_, _ = fmt.Fprintf(w, `{"as_of_time":%q,"balances":[]}`, q.Get("as_of_time"))
				default:
					_, _ = io.WriteString(w, `{"currencies":[],"summaries":[],"balance_summary":{},"net_activity":{}}`)
				}
			}))
			defer server.Close()
			k := &paypalKind{base: server.URL, http: server.Client()}
			_, err := k.Sync(t.Context(), Source{Settings: settings, Secret: "s"}, Table{Name: c.table}, &discardRows{})
			var alone *TableLimitError
			switch errors.As(err, &alone); {
			case err == nil:
				t.Fatal("the read succeeded")
			case c.want == "" && alone != nil:
				t.Fatalf("the sync's failure is the table's: %v", err)
			case c.want != "" && (alone == nil || alone.Message != c.want || !alone.Passing):
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// A dispute listing PayPal garbles costs only the disputes table.
func TestPayPalFailsAGarbledDisputeListAlone(t *testing.T) {
	for _, listing := range []string{
		`{"items":[{"dispute_id":""}]}`,
		`{"items":[{"dispute_id":"D1"},{"dispute_id":"D1"}]}`,
		`{"items":[{"dispute_id":"D1"}],"links":[{"rel":"next","href":""}]}`,
		`{"items":[{"dispute_id":"D1"}],"links":[{"rel":"next","href":"https://elsewhere.example/v1/customer/disputes?page=2"}]}`,
		`{"items":[{"dispute_id":"D1"}],"links":[{"rel":"next","href":"/v1/customer/disputes?page=7"}]}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == paypalDisputePath {
				_, _ = io.WriteString(w, listing)
				return
			}
			_, _ = io.WriteString(w, `{"dispute_id":"D1","create_time":"2026-01-01T00:00:00Z","update_time":"2026-01-01T00:00:00Z","status":"OPEN","reason":"OTHER"}`)
		}))
		defer server.Close()
		k := &paypalKind{base: server.URL, http: server.Client()}
		var alone *TableLimitError
		if err := k.disputes(t.Context(), &paypalAuth{}, time.Now().AddDate(0, -1, 0), time.Now(), &discardRows{}); !errors.As(err, &alone) {
			t.Errorf("%s: err = %v", listing, err)
		}
	}
}

// A transaction posted while a window's pages are read changes PayPal's count
// of it, or moves a row onto the next page: the window is read again, and its
// rows are written once, whole. One that never holds still fails its table.
func TestPayPalReadsAMovedWindowAgain(t *testing.T) {
	for _, c := range []struct {
		name  string
		moves int // the reads the window moves during
		fixed bool
		want  string
	}{
		{name: "the count changes once", moves: 1},
		{name: "a row moves pages once", moves: 1, fixed: true},
		{name: "the count changes at every read", moves: paypalReads, want: "changed the reported result size"},
		{name: "a row moves pages at every read", moves: paypalReads, fixed: true, want: "repeated a transaction key"},
	} {
		t.Run(c.name, func(t *testing.T) {
			reads := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page := r.URL.Query().Get("page")
				if page == "1" {
					reads++
				}
				first, count, total := 0, paypalPageSize, paypalPageSize+1
				if page == "2" {
					first, count = paypalPageSize, 1
					if reads <= c.moves && c.fixed {
						first--
					} else if reads <= c.moves {
						count, total = 2, total+1
					}
				}
				var rows []string
				for i := range count {
					rows = append(rows, fmt.Sprintf(`{"transaction_info":{"transaction_id":"T%d","transaction_event_code":"E","transaction_updated_date":"2026-01-01T00:00:00Z","transaction_amount":{"value":"1","currency_code":"EUR"}}}`, first+i))
				}
				_, _ = fmt.Fprintf(w, `{"total_items":%d,"total_pages":2,"page":%s,"transaction_details":[%s]}`, total, page, strings.Join(rows, ","))
			}))
			defer server.Close()
			k := &paypalKind{base: server.URL, http: server.Client()}
			start, sink := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), &rowSink{}
			err := k.transactions(t.Context(), start, start.AddDate(0, 0, 1), &paypalAuth{}, sink)
			if c.want == "" {
				if err != nil || reads != 2 || len(sink.rows) != paypalPageSize+1 {
					t.Fatalf("reads = %d, rows = %d, err = %v", reads, len(sink.rows), err)
				}
				return
			}
			var alone *TableLimitError
			if !errors.As(err, &alone) || !strings.Contains(alone.Message, c.want) || reads != paypalReads || len(sink.rows) != 0 {
				t.Fatalf("reads = %d, rows = %d, err = %v", reads, len(sink.rows), err)
			}
		})
	}
}

// A retry of a sync whose read of the balances PayPal stopped asks only for
// the days left, and ends with the rows of a read in one go.
func TestPayPalBalancesGoOn(t *testing.T) {
	var asked []string
	limited := "" // the day PayPal refuses more reads
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at := r.URL.Query().Get("as_of_time")
		asked = append(asked, at[:10])
		if at[:10] == limited {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		// PayPal has nothing past the 8th yet.
		if at > "2026-01-08T00:00:00Z" {
			at = "2026-01-08T00:00:00Z"
		}
		_, _ = fmt.Fprintf(w, `{"as_of_time":%q,"balances":[{"currency":"EUR","total_balance":{"currency_code":"EUR","value":"1.10"}},{"currency":"USD","total_balance":{"currency_code":"USD","value":"2"}}]}`, at)
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	auth := &paypalAuth{settings: PayPalSettings{ClientID: "one"}}
	read := func(t *testing.T, auth *paypalAuth, start time.Time, w *partSink) (int, error) {
		t.Helper()
		asked = nil
		err := k.balances(t.Context(), auth, start, time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC), w)
		return len(asked), err
	}
	whole := &partSink{}
	if n, err := read(t, auth, start, whole); err != nil || n != 10 || len(whole.rows) != 16 {
		t.Fatalf("a read in one go: %d requests, %d rows, %v", n, len(whole.rows), err)
	}
	stopped := func(t *testing.T, day string) *partSink {
		t.Helper()
		limited = day
		defer func() { limited = "" }()
		w := &partSink{}
		var limit *RateLimitError
		if _, err := read(t, auth, start, w); !errors.As(err, &limit) {
			t.Fatalf("err = %v", err)
		}
		return w
	}
	for _, c := range []struct {
		name  string
		day   string
		auth  *paypalAuth
		start time.Time
		left  func(w *partSink)
		asks  int
	}{
		{name: "goes on", day: "2026-01-06", asks: 5},
		{name: "goes on within the days PayPal lags", day: "2026-01-10", asks: 1},
		{name: "leaves out a day half written", day: "2026-01-06", left: func(w *partSink) { w.before = append(w.before, `{"as_of_time":"2026-01-06T00:00:00Z"}`) }, asks: 5},
		{name: "starts over without its rows", day: "2026-01-06", left: func(w *partSink) { w.before = w.before[:3] }, asks: 10},
		{name: "starts over for another app", day: "2026-01-06", auth: &paypalAuth{settings: PayPalSettings{ClientID: "two"}}, asks: 10},
		{name: "starts over for another start", day: "2026-01-06", start: start.AddDate(0, 0, 1), asks: 9},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := stopped(t, c.day).again()
			if c.left != nil {
				c.left(w)
			}
			from := start
			want := whole.rows
			if !c.start.IsZero() {
				from, want = c.start, want[2:]
			}
			n, err := read(t, cmp.Or(c.auth, auth), from, w)
			if err != nil || n != c.asks || !slices.Equal(w.rows, want) {
				t.Fatalf("%d requests, want %d, err = %v, rows = %v, want %v", n, c.asks, err, w.rows, want)
			}
		})
	}
}
