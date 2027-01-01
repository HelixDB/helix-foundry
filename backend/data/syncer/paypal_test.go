package syncer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
)

func TestPayPalSnapshot(t *testing.T) {
	var mode atomic.Int32
	end := time.Now().UTC().Truncate(time.Hour).Add(-24 * time.Hour)
	start := end.Add(-32 * 24 * time.Hour)
	boundary := start.Add(31 * 24 * time.Hour).Format(time.RFC3339)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/oauth2/token":
			id, secret, ok := r.BasicAuth()
			if r.Method != "POST" || !ok || id != "fixture" || secret != "sk_test_abc" || r.FormValue("grant_type") != "client_credentials" {
				t.Error("unexpected token exchange")
				w.WriteHeader(401)
				return
			}
			fmt.Fprint(w, `{"access_token":"fixture-token","token_type":"Bearer"}`)
		case "/v1/reporting/balances":
			fmt.Fprintf(w, `{"as_of_time":%q,"balances":[{"currency":"USD","total_balance":{"currency_code":"USD","value":"1.00"},"available_balance":{"currency_code":"USD","value":"0.75"},"withheld_balance":{"currency_code":"USD","value":"0.25"}},{"currency":"JPY","total_balance":{"currency_code":"JPY","value":"100"}}]}`, r.URL.Query().Get("as_of_time"))
		case "/v1/customer/disputes":
			q := r.URL.Query()
			if q.Get("page_size") != "1" && q.Get("page_size") != "50" {
				w.WriteHeader(400)
				return
			}
			if q.Get("page") == "2" {
				fmt.Fprint(w, `{"items":[{"dispute_id":"SYN-SECOND"}]}`)
			} else {
				fmt.Fprint(w, `{"items":[{"dispute_id":"SYN-DISPUTE"}],"links":[{"rel":"next","href":"/v1/customer/disputes?page=2","method":"GET"}]}`)
			}
		case "/v1/customer/disputes/SYN-DISPUTE", "/v1/customer/disputes/SYN-SECOND":
			status := "OPEN"
			if mode.Load() == 5 {
				status = "RESOLVED"
			}
			fmt.Fprintf(w, `{"dispute_id":%q,"create_time":"2026-03-01T10:00:00Z","update_time":"2026-03-01T11:00:00Z","status":%q,"reason":"UNAUTHORISED","dispute_amount":{"value":"0.25","currency_code":"USD"},"disputed_transactions":[{"seller_transaction_id":"SYN-0","buyer":{"email":"omit@example.invalid"}}]}`, strings.TrimPrefix(r.URL.Path, "/v1/customer/disputes/"), status)
		case "/v1/reporting/get-daily-summary":
			if mode.Load() == 3 {
				w.WriteHeader(403)
				return
			}
			fmt.Fprint(w, `{"currencies":["USD"],"summaries":[{"activity":[],"data":[]}]}`)
		case "/v1/reporting/get-balance-net-summary":
			fmt.Fprint(w, `{"reconciliation_passed":true,"balance_summary":{"columns":[],"data":[]},"net_activity":{"currencies":[],"columns":[],"activities":[]}}`)
		case "/v1/reporting/transactions":
			q := r.URL.Query()
			page, size := q.Get("page"), q.Get("page_size")
			if mode.Load() == 4 {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"name":"RESULTSET_TOO_LARGE"}`)
				return
			}
			if mode.Load() == 5 {
				fmt.Fprint(w, `{"total_items":0,"total_pages":0,"page":1}`)
				return
			}
			if mode.Load() == 2 {
				fmt.Fprint(w, `{"total_items":10001,"total_pages":10001,"page":1,"transaction_details":[]}`)
				return
			}
			if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer fixture-token" || q.Get("fields") != "transaction_info,cart_info,incentive_info" || q.Get("balance_affecting_records_only") != "Y" || (q.Get("start_date") != start.Format(time.RFC3339) || q.Get("end_date") != boundary) && (q.Get("start_date") != boundary || q.Get("end_date") != end.Format(time.RFC3339)) {
				t.Error("unexpected transaction search scope")
				w.WriteHeader(400)
				return
			}
			if size == "1" {
				fmt.Fprint(w, `{"total_items":501,"total_pages":501,"page":1,"transaction_details":[{}]}`)
				return
			}
			if q.Get("start_date") == boundary {
				fmt.Fprint(w, `{"total_items":1,"total_pages":1,"page":1,"transaction_details":[{"transaction_info":{"transaction_id":"SYN-0","transaction_event_code":"T1107","transaction_amount":{"value":"-10.25","currency_code":"USD"},"transaction_updated_date":"2026-01-01T01:02:03Z","paypal_reference_id":"SYN-PAY","paypal_reference_id_type":"TXN","invoice_id":"ORDER 7"}}]}`)
				return
			}
			if size != "500" || (page != "1" && page != "2") {
				t.Errorf("unexpected pagination: %v", q)
				w.WriteHeader(400)
				return
			}
			if page == "2" && mode.Load() == 1 {
				w.WriteHeader(400)
				return
			}
			var rows []string
			count, event, amount, currency, links := 500, "T0006", "100", "JPY", ""
			if page == "2" {
				count, event, amount, currency = 1, "T1107", "-10.25", "USD"
				links = `,"paypal_reference_id":"SYN-PAY","paypal_reference_id_type":"TXN","invoice_id":"ORDER 7"`
			}
			for i := range count {
				rows = append(rows, fmt.Sprintf(`{"transaction_info":{"transaction_id":"SYN-%d","transaction_event_code":%q,"transaction_amount":{"value":%q,"currency_code":%q},"transaction_updated_date":"2026-01-01T01:02:03Z"%s},"payer_info":{"email_address":"omit@example.invalid"}}`, i, event, amount, currency, links))
			}
			fmt.Fprintf(w, `{"total_items":501,"total_pages":2,"page":%s,"transaction_details":[%s]}`, page, strings.Join(rows, ","))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	f := newFixture(t, server.URL, "paypal", fmt.Sprintf(`{"clientId":"fixture","startDate":%q,"endDate":%q}`, start.Format(time.RFC3339), end.Format(time.RFC3339)), plan{code: "free"})
	f.syncer.MaxRows = 1000
	endpoints := connector.DefaultEndpoints()
	endpoints.PayPal = server.URL
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	f.run(t, "paypal-first")
	if key := string(f.store.tables["transactions"].PrimaryKey); key != `["transaction_id","transaction_event_code"]` {
		t.Fatalf("stored key = %s", key)
	}
	rows := f.snapshotRows(t, "transactions")
	all := strings.Join(rows, "\n")
	if len(rows) != 501 || !strings.Contains(all, `"amount":-10.25`) || !strings.Contains(all, `"amount":100`) || !strings.Contains(all, `"currency_code":"JPY"`) || !strings.Contains(all, `"currency_code":"USD"`) || strings.Contains(all, "example.invalid") {
		t.Fatalf("unexpected transaction snapshot: %d rows", len(rows))
	}
	if strings.Count(all, `"invoice_id":"ORDER 7"`) != 1 || strings.Count(all, `"paypal_reference_id":"SYN-PAY","paypal_reference_id_type":"TXN"`) != 1 || strings.Count(all, `"paypal_reference_id":null`) != 500 {
		t.Fatal("missing a refund's payment and invoice")
	}
	if strings.Count(all, `"discount_amount":null`) != len(rows) || strings.Count(all, `"cart_items":null`) != len(rows) {
		t.Fatal("transactions without optional reporting data did not store nulls")
	}
	balances := strings.Join(f.snapshotRows(t, "balances"), "\n")
	if !strings.Contains(balances, `"available_balance":0.75`) || !strings.Contains(balances, `"withheld_balance":0.25`) || !strings.Contains(balances, `"currency_code":"JPY"`) {
		t.Fatal("missing currency-specific balances")
	}
	disputes := f.snapshotRows(t, "disputes")
	if len(disputes) != 2 || strings.Contains(strings.Join(disputes, "\n"), "example.invalid") {
		t.Fatal("bad dispute snapshot")
	}
	f.run(t, "paypal-replay")
	if got := f.snapshotRows(t, "transactions"); !slices.Equal(got, rows) {
		t.Fatal("replay changed the snapshot")
	}
	daily := f.snapshotRows(t, "daily_summary")
	for i, why := range []string{"table transactions can't be synced", "10000", "read permission", "10000"} {
		mode.Store(int32(i + 1))
		_, err := f.syncer.Run(context.Background(), newSync(fmt.Sprintf("paypal-failure-%d", i)))
		if err == nil || !strings.Contains(err.Error(), why) {
			t.Fatalf("expected %q failure, got %v", why, err)
		}
		if !slices.Equal(f.snapshotRows(t, "transactions"), rows) {
			t.Fatalf("%s changed the last good transaction snapshot", why)
		}
		if why == "read permission" && !slices.Equal(f.snapshotRows(t, "daily_summary"), daily) {
			t.Fatal("403 changed the denied table's last good snapshot")
		}
	}
	mode.Store(5)
	f.run(t, "paypal-empty")
	if n := f.store.tables["transactions"].RowCount; n != 0 {
		t.Fatalf("empty snapshot has %d rows", n)
	}
	if got := f.snapshotRows(t, "disputes"); len(got) != 2 || !strings.Contains(got[0], `"status":"RESOLVED"`) {
		t.Fatal("dispute update didn't replace the existing row")
	}
}

// PayPal lists the disputes updated in its last 180 days: an older one stays
// as stored, and one updated since that it no longer lists goes, however long
// ago it was opened. A history start moved within those days keeps none.
func TestPayPalKeepsDisputesPastPayPalsWindow(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	day := func(days int) string { return now.AddDate(0, 0, -days).Format(time.RFC3339) }
	disputes := map[string][2]string{ // opened, updated
		"AGED":   {day(400), day(200)},
		"GONE":   {day(100), day(20)},
		"LISTED": {day(30), day(10)},
	}
	var later atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, detail := strings.CutPrefix(r.URL.Path, "/v1/customer/disputes/")
		switch {
		case r.URL.Path == "/v1/oauth2/token":
			fmt.Fprint(w, `{"access_token":"fixture-token"}`)
		case detail:
			fmt.Fprintf(w, `{"dispute_id":%q,"create_time":%q,"update_time":%q,"status":"RESOLVED","reason":"OTHER"}`, id, disputes[id][0], disputes[id][1])
		case r.URL.Path == "/v1/customer/disputes" && later.Load():
			fmt.Fprint(w, `{"items":[{"dispute_id":"LISTED"}]}`)
		case r.URL.Path == "/v1/customer/disputes":
			fmt.Fprint(w, `{"items":[{"dispute_id":"AGED"},{"dispute_id":"GONE"},{"dispute_id":"LISTED"}]}`)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	f := newFixture(t, "http://unused", "paypal", fmt.Sprintf(`{"clientId":"fixture","startDate":%q}`, day(900)), plan{code: "free"})
	endpoints := connector.DefaultEndpoints()
	endpoints.PayPal = server.URL
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	f.run(t, "paypal-first")
	first := f.snapshotRows(t, "disputes")
	if len(first) != 3 {
		t.Fatalf("disputes = %v", first)
	}
	later.Store(true)
	f.run(t, "paypal-later")
	got := f.snapshotRows(t, "disputes")
	if want := slices.DeleteFunc(first, func(row string) bool { return strings.Contains(row, "GONE") }); !slices.Equal(got, want) {
		t.Fatalf("disputes = %v, want %v", got, want)
	}
	f.store.connectors["conn-1"].Config = json.RawMessage(fmt.Sprintf(`{"clientId":"fixture","startDate":%q}`, day(60)))
	f.run(t, "paypal-shorter")
	if got := f.snapshotRows(t, "disputes"); len(got) != 1 || !strings.Contains(got[0], "LISTED") {
		t.Fatalf("a history start past the aged dispute kept it: %v", got)
	}
}

// A rate limit part way through a long history of balances doesn't send the
// retry back to the first day: what the attempt read is kept for it.
func TestPayPalBalancesGoOnAcrossAttempts(t *testing.T) {
	start := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -20)
	limited := start.AddDate(0, 0, 12).Format(time.RFC3339)
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at := r.URL.Query().Get("as_of_time")
		switch {
		case r.URL.Path == "/v1/oauth2/token":
			fmt.Fprint(w, `{"access_token":"fixture-token"}`)
		case r.URL.Path != "/v1/reporting/balances":
			w.WriteHeader(http.StatusForbidden)
		case at == limited:
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			asked = append(asked, at)
			fmt.Fprintf(w, `{"as_of_time":%q,"balances":[{"currency":"USD","total_balance":{"currency_code":"USD","value":"1"}}]}`, at)
		}
	}))
	defer server.Close()
	f := newFixture(t, "http://unused", "paypal", fmt.Sprintf(`{"clientId":"fixture","startDate":%q,"endDate":%q}`,
		start.Format(time.RFC3339), start.AddDate(0, 0, 19).Format(time.RFC3339)), plan{code: "free"})
	endpoints := connector.DefaultEndpoints()
	endpoints.PayPal = server.URL
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	sync := newSync("paypal-balances")
	if _, err := f.syncer.Run(context.Background(), sync); err == nil || !strings.Contains(err.Error(), "rate limited") {
		t.Fatalf("the first attempt = %v", err)
	}
	limited, asked = "", nil
	sync.Attempts++
	if _, err := f.syncer.Run(context.Background(), sync); err != nil {
		t.Fatal(err)
	}
	// The connection's probe of the last day, then the days left.
	if len(asked) != 9 || asked[1] != start.AddDate(0, 0, 12).Format(time.RFC3339) {
		t.Fatalf("the retry asked for %v", asked)
	}
	if n := len(f.snapshotRows(t, "balances")); n != 20 {
		t.Fatalf("balances hold %d days", n)
	}
	if left := connector.FullReadPartOf(f.store.connectors["conn-1"].ChangeCursor); left != nil {
		t.Fatalf("the finished sync left %+v", left)
	}
}
