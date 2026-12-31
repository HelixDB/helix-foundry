package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

type whaleRows []map[string]any

func (w *whaleRows) Write(row map[string]any) error {
	*w = append(*w, row)
	return nil
}
func (w *whaleRows) WriteJSON([]byte) error { panic("expected typed rows") }

type whaleRequest struct {
	ShopID, Currency, Query string
	Period                  struct{ StartDate, EndDate string }
}

var (
	whaleModelRE = regexp.MustCompile(`model = '([^']+)'`)
	whalePageRE  = regexp.MustCompile(`LIMIT (\d+) OFFSET (\d+)$`)
)

func (r whaleRequest) control() bool { return strings.Contains(r.Query, "row_count") }

// report is the attribution model the query reads, or "" for spend.
func (r whaleRequest) report() string {
	for _, e := range tripleWhaleExtras {
		for _, report := range e.reports() {
			if strings.Contains(r.Query, report.query) {
				return e.name
			}
		}
	}
	if strings.Contains(r.Query, "products_info.") {
		return "order_costs"
	}
	if strings.Contains(r.Query, "ad_bid_amount") {
		return "ad_bids"
	}
	if strings.Contains(r.Query, "pixel_joined_tvf") {
		return ""
	}
	return whaleModelRE.FindStringSubmatch(r.Query)[1]
}

// fakeWhale answers as Triple Whale's SQL API over the rows it holds, by
// report ("" for spend, else the attribution model).
type fakeWhale struct {
	rows     map[string][]string
	replyCap int
	mu       sync.Mutex // guards requests while a query that timed out is asked again
	requests []whaleRequest
	// before, when set, may answer a request itself (true) or change the rows.
	before func(w http.ResponseWriter, r whaleRequest) bool
}

func (f *fakeWhale) kind(t *testing.T) *tripleWhaleKind {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req whaleRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.Method != http.MethodPost ||
			r.URL.Path != "/api/v2/orcabase/api/sql" || r.Header.Get("x-api-key") != "fake-key" {
			t.Errorf("unexpected request: %s %s %+v, %v", r.Method, r.URL.Path, req, err)
		}
		if strings.Contains(req.Query, "linear_weight") {
			t.Errorf("asked for a column Pixel Orders doesn't document: %s", req.Query)
		}
		if strings.Contains(req.Query, "cost_of_goods") && req.report() == "order_costs" {
			t.Error("order costs query requests an ambiguous order-level cost")
		}
		f.mu.Lock()
		f.requests = append(f.requests, req)
		f.mu.Unlock()
		if f.before != nil && f.before(w, req) {
			return
		}
		days := map[string]int{}
		var rows []string
		_, asset, ofAsset := strings.Cut(req.Query, "asset_type = '")
		asset, _, _ = strings.Cut(asset, "'")
		for _, row := range f.rows[req.report()] {
			if ofAsset && !strings.Contains(row, `"key_asset_type":"`+asset+`"`) {
				continue
			}
			var fields struct{ Day string }
			if err := json.Unmarshal([]byte(row), &fields); err != nil {
				t.Errorf("fixture %s: %v", row, err)
			}
			if fields.Day >= req.Period.StartDate && fields.Day <= req.Period.EndDate {
				days[fields.Day]++
				rows = append(rows, row)
			}
		}
		if req.control() {
			rows = nil
			for day, n := range days {
				rows = append(rows, fmt.Sprintf(`{"day":%q,"row_count":"%d"}`, day, n))
			}
		} else {
			page := whalePageRE.FindStringSubmatch(req.Query)
			if page == nil || !strings.Contains(req.Query, " ORDER BY 1, 2, ") {
				t.Errorf("a page without an order: %s", req.Query)
			}
			limit, _ := strconv.Atoi(page[1])
			offset, _ := strconv.Atoi(page[2])
			if f.replyCap > 0 {
				limit = min(limit, f.replyCap)
			}
			slices.Sort(rows)
			rows = rows[min(offset, len(rows)):min(offset+limit, len(rows))]
		}
		fmt.Fprintf(w, `{"success":true,"data":[%s]}`, strings.Join(rows, ","))
	}))
	t.Cleanup(server.Close)
	backoff, pace := retryBackoff, tripleWhalePace
	retryBackoff, tripleWhalePace = func(int, string) time.Duration { return 0 }, rate.Inf
	t.Cleanup(func() { retryBackoff, tripleWhalePace = backoff, pace })
	return &tripleWhaleKind{base: server.URL, http: server.Client()}
}

func whaleSource(history string) Source {
	return Source{Secret: "fake-key", Settings: json.RawMessage(
		fmt.Sprintf(`{"shop_id":"example.myshopify.com","currency":"JPY","timezone":"Asia/Tokyo","history_start":%q}`, history))}
}

func whaleSpend(day, channel, account, amount string) string {
	return fmt.Sprintf(`{"day":%q,"spend_channel":%q,"spend_account":%q,"amount":%s}`, day, channel, account, amount)
}

func whaleTouch(day, order, campaign, revenue, orders string) string {
	return fmt.Sprintf(`{"day":%q,"order_id":%q,"channel":"facebook-ads","campaign_id":null,"campaign_name":%q,"adset_id":null,"adset_name":null,`+
		`"ad_id":null,"ad_name":null,"click_ts":null,"is_new_customer":1,"order_currency":"USD","order_revenue":%s,"orders_quantity":%s}`,
		day, order, campaign, revenue, orders)
}

// read reads the days from history to 2026-01-31 (the shop's today is 2026-02-01).
func (k *tripleWhaleKind) testRead(src Source) (spend, attribution whaleRows, err error) {
	err = k.read(context.Background(), src, time.Date(2026, 1, 31, 16, 0, 0, 0, time.UTC), 0,
		map[string]RowWriter{"daily_spend": &spend, "order_attribution": &attribution})
	return spend, attribution, err
}

func whaleColumn(rows whaleRows, model, column string) []any {
	var out []any
	for _, row := range rows {
		if row["model"] == model {
			out = append(out, row[column])
		}
	}
	return out
}

// An order of 10 with two touches, as Triple Whale documents each model's
// rows: Linear All's are already each touch's share, Triple Attribution's
// each carry the whole order.
func TestTripleWhaleRevenueByModel(t *testing.T) {
	f := &fakeWhale{rows: map[string][]string{
		"First Click":        {whaleTouch("2026-01-31", "o1", "a", "10.00", "1")},
		"Last Click":         {whaleTouch("2026-01-31", "o1", "b", `"10.00"`, `"1"`)},
		"Linear All":         {whaleTouch("2026-01-31", "o1", "a", "5.00", "0.5"), whaleTouch("2026-01-31", "o1", "b", "5.00", "0.5")},
		"Triple Attribution": {whaleTouch("2026-01-31", "o1", "a", "10.00", "1"), whaleTouch("2026-01-31", "o1", "b", "10.00", "1")},
	}}
	k := f.kind(t)
	_, rows, err := k.testRead(whaleSource("2026-01-31"))
	if err != nil {
		t.Fatal(err)
	}
	type n = json.Number
	for model, want := range map[string][3][]any{ // attributed_revenue, attributed_orders, full_order_revenue
		"First Click":        {{n("10.00")}, {n("1")}, {nil}},
		"Last Click":         {{n("10.00")}, {n("1")}, {nil}},
		"Linear All":         {{n("5.00"), n("5.00")}, {n("0.5"), n("0.5")}, {nil, nil}},
		"Triple Attribution": {{nil, nil}, {nil, nil}, {n("10.00"), n("10.00")}},
	} {
		got := [3][]any{whaleColumn(rows, model, "attributed_revenue"), whaleColumn(rows, model, "attributed_orders"), whaleColumn(rows, model, "full_order_revenue")}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s revenue = %v, want %v", model, got, want)
		}
	}
	d, err := k.Discover(context.Background(), Source{ForSync: true})
	if err != nil {
		t.Fatal(err)
	}
	var columns []string
	for _, c := range d.Tables[1].Columns {
		columns = append(columns, c.Name)
	}
	for _, row := range rows {
		for name := range row {
			if !slices.Contains(columns, name) {
				t.Errorf("a row holds %s, which Discover doesn't list", name)
			}
		}
		if len(row) != len(columns) || row["is_new_customer"] != true || row["currency"] != "JPY" || row["timezone"] != "Asia/Tokyo" {
			t.Errorf("row = %v, want every column of %v", row, columns)
		}
	}
	if !slices.Equal(d.Tables[0].PrimaryKey, []string{"shop_id", "account_id", "channel", "day"}) ||
		!slices.Equal(d.Tables[1].PrimaryKey, []string{"shop_id", "day", "order_id", "model", "touch_key"}) {
		t.Errorf("keys = %v, %v", d.Tables[0].PrimaryKey, d.Tables[1].PrimaryKey)
	}
}

// Rows alike in everything Triple Whale says of them are touches of their
// own: each keeps a key, the same at every read, across pages of a day too.
func TestTripleWhaleAlikeTouchesKeepTheirOwnKeys(t *testing.T) {
	saved := tripleWhalePage
	tripleWhalePage = 3
	defer func() { tripleWhalePage = saved }()
	alike := whaleTouch("2026-01-31", "o1", "a", "2.00", "0.2")
	f := &fakeWhale{rows: map[string][]string{"Linear All": {alike, alike, alike, alike, whaleTouch("2026-01-31", "o1", "a", "2.01", "0.2")}}}
	k := f.kind(t)
	_, first, err := k.testRead(whaleSource("2026-01-31"))
	if err != nil {
		t.Fatal(err)
	}
	keys := map[any]bool{}
	for _, row := range first {
		keys[row["touch_key"]] = true
	}
	if len(first) != 5 || len(keys) != 5 {
		t.Fatalf("%d rows with %d keys, want 5 of each: %v", len(first), len(keys), first)
	}
	slices.Reverse(f.rows["Linear All"])
	if _, again, err := k.testRead(whaleSource("2026-01-31")); err != nil || !reflect.DeepEqual(first, again) {
		t.Fatalf("a replay numbered its touches otherwise: %v, %v", again, err)
	}
}

// A window over a page is split to its days, and a day over a page is read
// in pages, also when Triple Whale sends fewer rows than a page asks for.
func TestTripleWhaleSplitsAndPages(t *testing.T) {
	saved := tripleWhalePage
	tripleWhalePage = 10
	defer func() { tripleWhalePage = saved }()
	for _, replyCap := range []int{0, 4} {
		f := &fakeWhale{replyCap: replyCap, rows: map[string][]string{}}
		for i := range 37 {
			f.rows["First Click"] = append(f.rows["First Click"], whaleTouch("2026-01-20", fmt.Sprintf("o%02d", i), "a", "1", "1"))
		}
		f.rows["First Click"] = append(f.rows["First Click"], whaleTouch("2026-01-03", "early", "a", "1", "1"), whaleTouch("2026-01-31", "late", "a", "1", "1"))
		_, rows, err := f.kind(t).testRead(whaleSource("2026-01-01"))
		orders := map[any]bool{}
		for _, row := range rows {
			orders[row["order_id"]] = true
		}
		if err != nil || len(rows) != 39 || len(orders) != 39 {
			t.Fatalf("cap %d: %d rows of %d orders, want 39: %v", replyCap, len(rows), len(orders), err)
		}
	}
}

// A day of a busy shop is over 1 MiB of rows, which is no failure.
func TestTripleWhaleReadsALargeDay(t *testing.T) {
	f := &fakeWhale{rows: map[string][]string{}}
	name := strings.Repeat("n", 400)
	for i := range 4_000 {
		f.rows["Linear All"] = append(f.rows["Linear All"], whaleTouch("2026-01-31", strconv.Itoa(i), name, "1", "1"))
	}
	if _, rows, err := f.kind(t).testRead(whaleSource("2026-01-31")); err != nil || len(rows) != 4_000 {
		t.Fatalf("%d rows: %v", len(rows), err)
	}
}

// Direct has no ad account and no spend; what a null account did spend is
// kept, and a null amount of an account is none.
func TestTripleWhaleRowsWithoutAnAccountOrChannel(t *testing.T) {
	f := &fakeWhale{rows: map[string][]string{
		"": {whaleSpend("2026-01-31", "Direct", "", "0"), whaleSpend("2026-01-31", "organic", "", "null"), whaleSpend("2026-01-31", "tiktok-ads", "", `"3.5"`),
			whaleSpend("2026-01-31", "", "act_2", "4"), whaleSpend("2026-01-31", "facebook-ads", "act_1", "null")},
		"First Click": {`{"day":"2026-01-31","order_id":"o1","channel":null,"order_revenue":null,"orders_quantity":1}`,
			`{"day":"2026-01-31","order_id":"o2","channel":"Direct","order_revenue":7,"orders_quantity":1,"is_new_customer":false}`},
	}}
	spend, attribution, err := f.kind(t).testRead(whaleSource("2026-01-31"))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	for _, row := range spend {
		got[fmt.Sprint(row["account_id"], " ", row["channel"])] = row["amount"]
	}
	if want := map[string]any{"(none) tiktok-ads": json.Number("3.5"), "act_2 (none)": json.Number("4"), "act_1 facebook-ads": json.Number("0")}; !reflect.DeepEqual(got, want) {
		t.Errorf("spend = %v, want %v", got, want)
	}
	if len(attribution) != 2 || attribution[0]["channel"] != "Direct" && attribution[1]["channel"] != "Direct" ||
		!slices.Contains(whaleColumn(attribution, "First Click", "channel"), any(tripleWhaleNone)) ||
		!slices.Contains(whaleColumn(attribution, "First Click", "attributed_revenue"), nil) {
		t.Errorf("attribution = %v", attribution)
	}
}

// A row that comes between a window's count and its rows, or between two
// pages, has the window read again; one that keeps moving fails the read,
// and nothing is written.
func TestTripleWhaleReadsAMovedWindowAgain(t *testing.T) {
	saved := tripleWhalePage
	tripleWhalePage = 3
	defer func() { tripleWhalePage = saved }()
	for _, moves := range []int{1, 100} {
		f := &fakeWhale{rows: map[string][]string{"": {whaleSpend("2026-01-31", "search", "a", "1")}}}
		for i := range 5 {
			f.rows["First Click"] = append(f.rows["First Click"], whaleTouch("2026-01-31", fmt.Sprintf("o%d", i), "a", "1", "1"))
		}
		f.before = func(_ http.ResponseWriter, r whaleRequest) bool {
			if r.report() == "First Click" && !r.control() && moves > 0 && !strings.HasSuffix(r.Query, "OFFSET 0") {
				moves--
				f.rows["First Click"] = append(f.rows["First Click"], whaleTouch("2026-01-31", fmt.Sprintf("n%d", moves), "a", "1", "1"))
			}
			return false
		}
		lasting := moves > 1
		spend, attribution, err := f.kind(t).testRead(whaleSource("2026-01-31"))
		if !lasting {
			if err != nil || len(spend) != 1 || len(attribution) != 6 {
				t.Fatalf("a window that moved once: %d and %d rows, %v", len(spend), len(attribution), err)
			}
			continue
		}
		var refusal *RefusedError
		if !errors.As(err, &refusal) || len(spend)+len(attribution) != 0 ||
			refusal.Message != "Triple Whale's order_attribution report (First Click) for 2026-01-31 kept changing while Helix read it, 4 times, so Helix kept what it had; Helix will retry" {
			t.Fatalf("a window that keeps moving: %d and %d rows, %v", len(spend), len(attribution), err)
		}
	}
}

func TestTripleWhaleRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
		auth   bool
	}{
		"rejected key": {401, `{"message":"Invalid API key fake-key"}`, "Triple Whale rejected the API key; check that it hasn't expired " +
			"(keys last 90 days unless made otherwise) or been revoked under Data › APIs, and enter a current one", true},
		"refused shop": {403, `{"message":"Access token is required"}`,
			`Triple Whale refused the shop ID "example.myshopify.com"; copy it from Triple Whale's address, after shop-id=, such as example.myshopify.com`, false},
		"unknown shop": {500, `{"message":"secret detail"}`, `Triple Whale failed its daily_spend report for 2026-01-31 (HTTP 500); check that the shop ID ` +
			`"example.myshopify.com" is a store this API key's account has connected, else Helix will retry`, false},
		"rate limit": {429, `[]`, "Triple Whale is limiting this account's requests; Helix will retry when the limit lifts", false},
		"unknown column": {400, `{"success":false,"message":"Code: 47. Unknown identifier; secret detail"}`,
			"Triple Whale refused Helix's query for its daily_spend report for 2026-01-31 (HTTP 400, code 47)", false},
		"another refusal": {400, `{"message":"Code: 123456. secret detail"}`, "Triple Whale refused Helix's query for its daily_spend report for 2026-01-31 (HTTP 400)", false},
		"unsuccessful":    {200, `{"success":false,"message":"secret detail"}`, "Triple Whale did not run its daily_spend report for 2026-01-31; Helix will retry", false},
		"null":            {200, `null`, "Triple Whale sent its daily_spend report for 2026-01-31 with an answer Helix can't read; Helix will retry", false},
		"null row":        {200, `[null]`, "Triple Whale sent its daily_spend report for 2026-01-31 with an answer Helix can't read; Helix will retry", false},
		"cut short":       {200, `[{"day":"2026-01-31"`, "Triple Whale sent its daily_spend report for 2026-01-31 with an answer Helix can't read; Helix will retry", false},
		"no count":        {200, `[{"day":"2026-01-31"}]`, "Triple Whale sent its daily_spend report for 2026-01-31 with a day's row count Helix can't read; Helix will retry", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeWhale{before: func(w http.ResponseWriter, _ whaleRequest) bool {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
				return true
			}}
			spend, attribution, err := f.kind(t).testRead(whaleSource("2026-01-31"))
			var refusal *RefusedError
			var auth *AuthError
			if !errors.As(err, &refusal) || refusal.Message != tc.want || errors.As(err, &auth) != tc.auth {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if len(spend)+len(attribution) != 0 {
				t.Errorf("a refused read wrote rows: %v %v", spend, attribution)
			}
		})
	}
	// A row that can't be read names what, never the value.
	for report, tc := range map[string][2]string{
		"":            {whaleSpend("2026-01-31", "search", "a", `"secret"`), "an amount"},
		"First Click": {whaleTouch("2026-01-31", "", "a", "1", "1"), "an order without its ID"},
		"Last Click":  {`{"day":"2026-01-31","order_id":"o1","orders_quantity":1}`, "an amount"},
	} {
		f := &fakeWhale{rows: map[string][]string{report: {tc[0]}}}
		_, _, err := f.kind(t).testRead(whaleSource("2026-01-31"))
		var refusal *RefusedError
		if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "with "+tc[1]+" Helix can't read") {
			t.Errorf("%q: %v, want a refusal naming %s", report, err, tc[1])
		}
	}
}

func TestTripleWhalePrepareAndInterval(t *testing.T) {
	k := &tripleWhaleKind{}
	if got := k.MinInterval(Source{}); got != time.Hour {
		t.Errorf("MinInterval = %v, want an hour", got)
	}
	settings, err := k.Prepare(Source{Secret: "key", Settings: json.RawMessage(`{"shop_id":" example.myshopify.com ","currency":"USD","timezone":"UTC"}`)})
	var s TripleWhaleSettings
	if err == nil {
		err = json.Unmarshal(settings, &s)
	}
	if want := time.Now().UTC().AddDate(-1, 0, 0).Format(time.DateOnly); err != nil || s.HistoryStart != want || s.ShopID != "example.myshopify.com" {
		t.Errorf("settings = %+v, %v; want a year of history from %s", s, err, want)
	}
	for settings, want := range map[string]string{
		`{"shop_id":"","currency":"USD","timezone":"UTC"}`:                                       "enter the shop ID as Triple Whale's address shows it after shop-id=, such as example.myshopify.com",
		`{"shop_id":"a/b","currency":"USD","timezone":"UTC"}`:                                    "enter the shop ID as Triple Whale's address shows it after shop-id=, such as example.myshopify.com",
		`{"shop_id":"a.example","currency":"usd","timezone":"UTC"}`:                              "enter the reporting currency as a three-letter uppercase code, such as USD",
		`{"shop_id":"a.example","currency":"USD","timezone":"Mars/Base"}`:                        "enter the shop's IANA time zone (for example America/New_York)",
		`{"shop_id":"a.example","currency":"USD","timezone":"UTC","history_start":"1999-12-31"}`: "enter a Triple Whale history start between 2000-01-01 and today (YYYY-MM-DD)",
		`{"shop_id":"a.example","currency":"USD","timezone":"UTC","history_start":"2999-01-01"}`: "enter a Triple Whale history start between 2000-01-01 and today (YYYY-MM-DD)",
		`{"shop":"a.example"}`: "Triple Whale takes a shop ID, currency, shop time zone and history start",
	} {
		var refusal *InvalidError
		if _, err := k.Prepare(Source{Secret: "key", Settings: json.RawMessage(settings)}); !errors.As(err, &refusal) || refusal.Message != want {
			t.Errorf("Prepare(%s) = %v, want %q", settings, err, want)
		}
	}
	for _, key := range []string{"", " ", "two keys"} {
		if _, err := k.Prepare(Source{Secret: key, Settings: settings}); err == nil {
			t.Errorf("took the key %q", key)
		}
	}
}

// A test reads yesterday, shows its rows and counts the whole history three
// months a query. A count Triple Whale fails leaves its table without an
// estimate and fails no test.
func TestTripleWhaleDiscover(t *testing.T) {
	yesterday, old := whaleDaysAgo(t, 1), whaleDaysAgo(t, 150)
	f := &fakeWhale{rows: map[string][]string{
		"":            {whaleSpend(yesterday, "search", "a", "1"), whaleSpend(old, "search", "a", "1")},
		"Linear All":  {whaleTouch(yesterday, "o1", "a", "1", "1"), whaleTouch(old, "o2", "a", "1", "1"), whaleTouch(old, "o3", "a", "1", "1")},
		"First Click": {whaleTouch(yesterday, "o1", "a", "1", "1")},
	}}
	k := f.kind(t)
	for _, failing := range []bool{false, true} {
		f.before = func(w http.ResponseWriter, r whaleRequest) bool {
			first, _ := time.Parse(time.DateOnly, r.Period.StartDate)
			last, _ := time.Parse(time.DateOnly, r.Period.EndDate)
			if last.Sub(first) > 92*24*time.Hour {
				t.Errorf("a query over %s to %s", r.Period.StartDate, r.Period.EndDate)
			}
			if !failing || r.report() != "Linear All" || first.Equal(last) {
				return false
			}
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		d, err := k.Discover(context.Background(), whaleSource(whaleDaysAgo(t, 366)))
		if err != nil || len(d.Tables[0].Preview) != 1 || len(d.Tables[1].Preview) != 2 || d.Tables[0].EstimatedRows == nil || *d.Tables[0].EstimatedRows != 2 {
			t.Fatalf("tables = %+v, %v", d.Tables, err)
		}
		if rows := d.Tables[1].EstimatedRows; failing && rows != nil || !failing && (rows == nil || *rows != 4) {
			t.Errorf("failing counts %v: order_attribution's estimate = %v", failing, rows)
		}
	}
}

// Testing a connection asks for no optional report: a person waits on it,
// and one the account can't read fails its own table at the sync.
func TestTripleWhaleDiscoverLeavesReportsToTheSync(t *testing.T) {
	yesterday := whaleDaysAgo(t, 1)
	f := &fakeWhale{rows: map[string][]string{"": {whaleSpend(yesterday, "search", "a", "1")}}}
	f.before = func(w http.ResponseWriter, r whaleRequest) bool {
		if _, extra := tripleWhaleExtraOf(r.report()); !extra {
			return false
		}
		w.WriteHeader(http.StatusBadRequest)
		return true
	}
	src := whaleSource(yesterday)
	src.Settings = append(src.Settings[:len(src.Settings)-1], `,"reports":true}`...)
	d, err := f.kind(t).Discover(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range tripleWhaleExtras {
		if !slices.ContainsFunc(d.Tables, func(table Table) bool { return table.Name == e.name && len(table.Columns) > 0 }) {
			t.Errorf("no table %s", e.name)
		}
	}
	if len(d.Tables[0].Preview) != 1 {
		t.Errorf("daily_spend's preview = %s", d.Tables[0].Preview)
	}
	for _, r := range f.requests {
		if _, extra := tripleWhaleExtraOf(r.report()); extra {
			t.Errorf("asked for %s", r.report())
		}
	}
}

// whaleDaysAgo is a day of whaleSource's shop, which is in Tokyo.
func whaleDaysAgo(t *testing.T, days int) string {
	t.Helper()
	zone, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	return time.Now().In(zone).AddDate(0, 0, -days).Format(time.DateOnly)
}

// A table over a limit is asked for no further month: its writer gets the
// row that went over, and the other table is read whole.
func TestTripleWhaleStopsAtALimit(t *testing.T) {
	for want, limits := range map[int]Limits{4: {MaxRows: 3}, 1: {MaxBytes: 300}} {
		f := &fakeWhale{rows: map[string][]string{}}
		for month := time.Date(2025, 8, 1, 0, 0, 0, 0, time.UTC); month.Before(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)); month = month.AddDate(0, 1, 0) {
			day := month.Format(time.DateOnly)
			f.rows[""] = append(f.rows[""], whaleSpend(day, "search", "a", "1"))
			f.rows["First Click"] = append(f.rows["First Click"], whaleTouch(day, "o1", "a", "1", "1"), whaleTouch(day, "o2", "a", "1", "1"))
		}
		// The spend's 6 rows are over the limit too, so it is read apart.
		src := whaleSource("2025-08-01")
		k := f.kind(t)
		spend, _, err := k.testRead(src)
		if err != nil || len(spend) != 6 {
			t.Fatalf("%d spend rows: %v", len(spend), err)
		}
		f.requests, src.Limits = nil, limits
		_, attribution, err := k.testRead(src)
		if err != nil || len(attribution) != want {
			t.Errorf("limits %+v: %d rows, want %d: %v", limits, len(attribution), want, err)
		}
		for _, r := range f.requests {
			if r.report() != "" && r.Period.StartDate > "2025-09-01" {
				t.Errorf("limits %+v: asked for %s from %s, past the limit", limits, r.report(), r.Period.StartDate)
			}
		}
	}
}

// A table is followed only from a day it was sized and fits, from 90 days
// before that day, whatever was stored since; else it is sized or, known
// over a limit that day, read in full.
func TestTripleWhaleChanges(t *testing.T) {
	day := func(days int) string { return whaleDaysAgo(t, days) }
	src := whaleSource(day(200))
	settings, _, _, err := tripleWhaleDates(src, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		sized  tripleWhaleSized
		limits Limits
		want   tripleWhaleSized
		// upserts are the rows a change read gives; none for a table it resets.
		upserts int
		// asks is whether anything is asked of Triple Whale.
		asks bool
	}{
		"never sized":              {want: tripleWhaleSized{day(0), true}, asks: true},
		"sized today":              {sized: tripleWhaleSized{day(0), true}, want: tripleWhaleSized{day(0), true}, upserts: 1, asks: true},
		"sized 30 days ago":        {sized: tripleWhaleSized{day(30), true}, want: tripleWhaleSized{day(30), true}, upserts: 2, asks: true},
		"sized 31 days ago":        {sized: tripleWhaleSized{day(31), true}, want: tripleWhaleSized{day(0), true}, asks: true},
		"sized in days to come":    {sized: tripleWhaleSized{day(-2), true}, want: tripleWhaleSized{day(0), true}, asks: true},
		"over since today":         {sized: tripleWhaleSized{day(0), false}, want: tripleWhaleSized{day(0), false}},
		"over since yesterday":     {sized: tripleWhaleSized{day(1), false}, want: tripleWhaleSized{day(0), true}, asks: true},
		"over the rows":            {limits: Limits{MaxRows: 2, MaxBytes: 1 << 20}, want: tripleWhaleSized{day(0), false}, asks: true},
		"over the bytes":           {limits: Limits{MaxRows: 100, MaxBytes: 1_000}, want: tripleWhaleSized{day(0), false}, asks: true},
		"as many rows as may be":   {limits: Limits{MaxRows: 3, MaxBytes: 1 << 20}, want: tripleWhaleSized{day(0), true}, asks: true},
		"outgrown since it fitted": {sized: tripleWhaleSized{day(30), true}, limits: Limits{MaxRows: 2, MaxBytes: 1 << 20}, want: tripleWhaleSized{day(30), true}, upserts: 2, asks: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeWhale{rows: map[string][]string{"First Click": {whaleTouch(day(2), "new", "a", "1", "1"),
				whaleTouch(day(119), "between", "a", "1", "1"), whaleTouch(day(150), "old", "a", "1", "1")}}}
			prev := tripleWhaleCursorOf(settings)
			if tc.sized.Day != "" {
				prev.Sized = map[string]tripleWhaleSized{"order_attribution": tc.sized}
			}
			cursor, err := json.Marshal(prev)
			if err != nil {
				t.Fatal(err)
			}
			src := src
			src.Limits = tc.limits
			w := newAmazonChanges()
			raw, err := f.kind(t).Changes(context.Background(), src, []Table{{Name: "order_attribution"}}, cursor, w)
			var next tripleWhaleCursor
			if err == nil {
				err = json.Unmarshal(raw, &next)
			}
			if err != nil || next.Sized["order_attribution"] != tc.want {
				t.Fatalf("cursor = %s, %v; want %+v", raw, err, tc.want)
			}
			if got := len(w.rows["order_attribution"]); got != tc.upserts || slices.Equal(w.resets, []string{"order_attribution"}) != (tc.upserts == 0) {
				t.Errorf("%d upserts, resets = %v; want %d", got, w.resets, tc.upserts)
			}
			if tc.upserts > 0 {
				first, _ := time.Parse(time.DateOnly, tc.want.Day)
				if want := "order_attribution.day=" + first.AddDate(0, 0, -90).Format(time.DateOnly); w.deletes[0] != want ||
					w.deletes[len(w.deletes)-1] != "order_attribution.day="+day(1) {
					t.Errorf("replaced %s to %s, want from %s to yesterday", w.deletes[0], w.deletes[len(w.deletes)-1], want)
				}
			} else if len(w.deletes) > 0 {
				t.Errorf("a table read in full had days deleted: %v", w.deletes)
			}
			if (len(f.requests) > 0) != tc.asks {
				t.Errorf("%d requests, want any: %v", len(f.requests), tc.asks)
			}
		})
	}
	// A table its sync then reads in full is asked nothing once sized, and
	// keeps the day its next read starts from; one never sized is sized, or
	// the next change read would have it read in full once more.
	for name, tc := range map[string]struct{ sized, want tripleWhaleSized }{
		"sized 30 days ago": {sized: tripleWhaleSized{day(30), true}, want: tripleWhaleSized{day(30), true}},
		"never sized":       {want: tripleWhaleSized{day(0), true}},
	} {
		t.Run("read in full by its sync, "+name, func(t *testing.T) {
			f := &fakeWhale{rows: map[string][]string{"First Click": {whaleTouch(day(2), "new", "a", "1", "1")}}}
			prev := tripleWhaleCursorOf(settings)
			if tc.sized.Fits {
				prev.Sized = map[string]tripleWhaleSized{"order_attribution": tc.sized}
			}
			cursor, err := json.Marshal(prev)
			if err != nil {
				t.Fatal(err)
			}
			log := &mysqlChangeLog{}
			raw, err := f.kind(t).Changes(context.Background(), src, []Table{{Name: "order_attribution"}}, cursor, inFull{log})
			var next tripleWhaleCursor
			if err == nil {
				err = json.Unmarshal(raw, &next)
			}
			if err != nil || next.Sized["order_attribution"] != tc.want || len(log.changes) != 0 || (len(f.requests) == 0) != tc.sized.Fits {
				t.Fatalf("cursor = %s, %v, %d changes, %d requests; want %+v", raw, err, len(log.changes), len(f.requests), tc.want)
			}
		})
	}
	other := settings
	other.Currency = "USD"
	cursor, err := json.Marshal(tripleWhaleCursorOf(other))
	if err != nil {
		t.Fatal(err)
	}
	for _, cursor := range []string{string(cursor), `"unreadable"`} {
		if _, err := (&tripleWhaleKind{}).Changes(context.Background(), src, nil, json.RawMessage(cursor), newAmazonChanges()); !errors.Is(err, ErrCursorExpired) {
			t.Errorf("cursor %s: %v, want it expired", cursor, err)
		}
	}
}

// Two years start at two queries a report and month: 240.
func TestTripleWhaleFullHistoryBudget(t *testing.T) {
	f := &fakeWhale{rows: map[string][]string{}}
	for month := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC); month.Year() < 2026; month = month.AddDate(0, 1, 0) {
		day := month.Format(time.DateOnly)
		f.rows[""] = append(f.rows[""], whaleSpend(day, "search", "a", "42.125"))
		for _, r := range tripleWhaleReports[1:] {
			f.rows[r.model] = append(f.rows[r.model], whaleTouch(day, "o1", "a", "10", "1"))
		}
	}
	var spend, attribution whaleRows
	err := f.kind(t).read(context.Background(), whaleSource("2024-01-01"), time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC), 0,
		map[string]RowWriter{"daily_spend": &spend, "order_attribution": &attribution})
	if err != nil || len(spend) != 24 || len(attribution) != 96 || len(f.requests) != 240 {
		t.Fatalf("%d requests, %d spend and %d attribution rows: %v", len(f.requests), len(spend), len(attribution), err)
	}
	for _, r := range f.requests {
		if day := r.Period.StartDate; !strings.HasSuffix(day, "-01") || day[:7] != r.Period.EndDate[:7] {
			t.Errorf("not a calendar month: %+v", r.Period)
		}
	}
}

func TestTripleWhaleFinanceReports(t *testing.T) {
	const day = "2026-01-31"
	const cost = `{"day":"2026-01-31","order_id":"o1","discount_amount":2.5,"discount_amount_for_shipping":0,"discount_amount_for_product":2.5,"fees":"1","handling_fees":null,"refund_money":"12.50","products_discount_amount_for_product":[1,1.5],"products_net_discount_amount_for_product":["1",1.5,null],"products_product_name_quantity_sold":[2,"1"],"products_single_product_cost":["12.50",3]}`
	const bid = `{"day":"2026-01-31","spend_channel":"search","spend_account":"a","bid_adset":"s","bid_ad":"x","ad_bid":"15","adset_bid":null}`
	for _, variant := range []string{"default", "enabled", "bad discount", "object discount", "bad refund", "no refund", "refused refund", "missing bids", "invalid bid", "absent bid", "no bid",
		"no account in bid", "no channel in bid", "null ad set in bid", "colliding bid", "hidden bid", "hidden ad set bid", "padded bid", "padded ad set bid", "empty account"} {
		t.Run(variant, func(t *testing.T) {
			f := &fakeWhale{rows: map[string][]string{
				"First Click": {whaleTouch(day, "o1", "a", "10", "1")},
				"order_costs": {cost}, "ad_bids": {bid},
			}}
			if variant == "bad discount" {
				f.rows["order_costs"][0] = strings.Replace(cost, "[1,1.5]", "1", 1)
			}
			switch variant {
			case "object discount":
				f.rows["order_costs"][0] = strings.Replace(cost, "[1,1.5]", `[1,{"email":"x"}]`, 1)
			case "bad refund":
				f.rows["order_costs"][0] = strings.Replace(cost, `"12.50"`, "false", 1)
			case "no refund":
				f.rows["order_costs"][0] = strings.Replace(cost, `"refund_money":"12.50",`, "", 1)
			case "refused refund":
				f.rows["order_costs"][0] = strings.Replace(cost, `"refund_money":"12.50",`, "", 1)
			case "no account in bid":
				f.rows["ad_bids"][0] = strings.Replace(bid, `"spend_account":"a",`, "", 1)
			case "no channel in bid":
				f.rows["ad_bids"][0] = strings.Replace(bid, `"spend_channel":"search",`, "", 1)
			case "null ad set in bid":
				f.rows["ad_bids"][0] = strings.Replace(bid, `"bid_adset":"s"`, `"bid_adset":null`, 1)
			case "colliding bid":
				f.rows["ad_bids"] = []string{strings.Replace(bid, `"spend_account":"a"`, `"spend_account":""`, 1),
					strings.Replace(bid, `"spend_account":"a"`, `"spend_account":"(none)"`, 1)}
			case "empty account":
				f.rows["ad_bids"][0] = strings.Replace(bid, `"spend_account":"a"`, `"spend_account":""`, 1)
			case "invalid bid":
				f.rows["ad_bids"][0] = strings.Replace(bid, `"15"`, "false", 1)
			case "absent bid":
				f.rows["ad_bids"][0] = strings.Replace(bid, `,"adset_bid":null`, "", 1)
			case "no bid":
				f.rows["ad_bids"][0] = strings.Replace(bid, `"15"`, "null", 1)
			}
			f.before = func(w http.ResponseWriter, r whaleRequest) bool {
				if variant == "refused refund" && strings.Contains(r.Query, "refund_money") {
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprint(w, `{"message":"Bad request"}`)
					return true
				}
				if r.report() != "ad_bids" {
					return false
				}
				if variant == "missing bids" {
					w.WriteHeader(http.StatusBadRequest)
					return true
				}
				if r.control() {
					return false
				}
				unread := "bad"
				if strings.HasPrefix(variant, "padded ") {
					unread = "\t9"
				}
				for column, hidden := range map[string]bool{"ad_bid_amount": variant == "hidden bid" || variant == "padded bid",
					"adset_bid_amount": variant == "hidden ad set bid" || variant == "padded ad set bid"} {
					if got := whaleHighest(t, r.Query, column, "9", "15"); got != "15" {
						t.Errorf("%s: 9 and 15 answer %s", column, got)
					}
					if hidden {
						answer := strings.Replace(bid, `"adset_bid":null`, `"adset_bid":"15"`, 1)
						field := strings.TrimSuffix(column, "_amount")
						fmt.Fprintf(w, "[%s]", strings.Replace(answer, fmt.Sprintf(`"%s":"15"`, field),
							fmt.Sprintf(`"%s":%q`, field, whaleHighest(t, r.Query, column, unread, "15")), 1))
						return true
					}
				}
				return false
			}
			k := f.kind(t)
			src := whaleSource(day)
			src.ForSync = true
			if variant != "default" {
				src.Settings = append(src.Settings[:len(src.Settings)-1], `,"order_costs":true,"ad_bids":true}`...)
			}
			discovery, err := k.Discover(context.Background(), src)
			if err != nil {
				t.Fatal(err)
			}
			var attribution whaleRows
			var costs, bids failedWhaleRows
			writers := map[string]RowWriter{"order_attribution": &attribution}
			for _, table := range discovery.Tables {
				switch table.Name {
				case "order_costs":
					writers[table.Name] = &costs
				case "ad_bids":
					writers[table.Name] = &bids
				}
			}
			if err := k.read(context.Background(), src, time.Date(2026, 1, 31, 16, 0, 0, 0, time.UTC), 0, writers); err != nil {
				t.Fatal(err)
			}
			if len(attribution) != 1 || attribution[0]["discount_amount"] != nil {
				t.Fatalf("attribution changed: %v", attribution)
			}
			var optional bool
			for _, req := range f.requests {
				switch req.report() {
				case "order_costs", "ad_bids":
					optional = true
				default:
					if optional {
						t.Fatal("base query after optional reports")
					}
				}
			}
			if variant == "default" {
				if optional || len(discovery.Tables) != 2 {
					t.Fatal("optional tables on by default")
				}
				return
			}
			if strings.HasSuffix(variant, " discount") || variant == "bad refund" || variant == "no refund" {
				if costs.why == nil || len(costs.whaleRows) != 0 {
					t.Fatalf("invalid discount published: %+v", costs)
				}
			} else if costs.why != nil || len(costs.whaleRows) != 1 || costs.whaleRows[0]["discount_amount"] != json.Number("2.5") ||
				!reflect.DeepEqual(costs.whaleRows[0]["products_net_discount_amount_for_product"], []any{json.Number("1"), json.Number("1.5"), nil}) {
				t.Fatalf("costs not published: %+v", costs)
			}
			if len(costs.whaleRows) == 1 {
				var want any = json.Number("12.50")
				if variant == "refused refund" {
					want = nil
				}
				if actual, exists := costs.whaleRows[0]["refund_money"]; !exists || actual != want {
					t.Fatalf("refund_money = %v (present %v), want %v", actual, exists, want)
				}
				want = json.Number("28")
				if variant == "refused refund" {
					want = nil
				}
				if actual, exists := costs.whaleRows[0]["cost_of_goods"]; !exists || actual != want {
					t.Fatalf("cost_of_goods = %v (present %v), want %v", actual, exists, want)
				}
				for _, field := range tripleWhaleItemFields {
					if _, stored := costs.whaleRows[0]["products_"+field]; stored {
						t.Fatalf("an order's items are stored: %v", costs.whaleRows[0])
					}
				}
			}
			if strings.HasSuffix(variant, " bid") || variant == "missing bids" {
				if bids.why == nil || len(bids.whaleRows) != 0 {
					t.Fatalf("%s published: %+v", variant, bids)
				}
			} else if bids.why != nil || len(bids.whaleRows) != 1 || bids.whaleRows[0]["ad_bid_amount"] != "15" {
				t.Fatalf("bids not published: %+v", bids)
			}
		})
	}
}

// An order's costs are one row, so an order in two months, or more orders than
// a table may hold, fails order_costs alone.
func TestTripleWhaleOrderCostsRefused(t *testing.T) {
	cost := func(day, order string) string {
		return fmt.Sprintf(`{"day":%q,"order_id":%q,"discount_amount":1,"discount_amount_for_shipping":0,"discount_amount_for_product":1,"fees":0,"handling_fees":0,"refund_money":null,"products_discount_amount_for_product":[1],"products_net_discount_amount_for_product":[1],"products_product_name_quantity_sold":[1],"products_single_product_cost":[4]}`, day, order)
	}
	for _, tc := range []struct {
		name, second string
		maxRows      int64
		passing      bool
	}{
		{"an order in two months", "o1", 0, true},
		{"over the table's limit", "o2", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeWhale{rows: map[string][]string{
				"First Click": {whaleTouch("2026-01-31", "o1", "a", "10", "1")},
				"order_costs": {cost("2026-01-31", "o1"), cost("2026-02-01", tc.second)},
			}}
			src := whaleSource("2026-01-31")
			src.Settings = append(src.Settings[:len(src.Settings)-1], `,"order_costs":true}`...)
			src.Limits.MaxRows = tc.maxRows
			var attribution whaleRows
			var costs failedWhaleRows
			if err := f.kind(t).read(context.Background(), src, time.Date(2026, 2, 1, 16, 0, 0, 0, time.UTC), 0,
				map[string]RowWriter{"order_attribution": &attribution, "order_costs": &costs}); err != nil {
				t.Fatal(err)
			}
			if len(attribution) != 1 || costs.why == nil || costs.why.Passing != tc.passing || len(costs.whaleRows) != 0 {
				t.Fatalf("%d attribution rows, costs %+v", len(attribution), costs)
			}
		})
	}
}

// An order costs what its items do, or nothing is known of it; items that
// can't be read cost neither the order its other columns nor another order.
func TestTripleWhaleGoodsCost(t *testing.T) {
	const day = "2026-01-31"
	number := func(n string) any { return json.Number(n) }
	for _, tc := range []struct {
		name, quantities, costs string
		want                    any
	}{
		{"one item", "[1]", "[9.99]", number("9.99")},
		{"several, as text or numbers", `[2,"1"]`, `["12.50",3]`, number("28")},
		{"cents add up exactly", "[3,1]", "[0.1,0.2]", number("0.5")},
		{"free items", "[2]", "[0]", number("0")},
		{"an item without a cost", "[1,1]", "[5,null]", nil},
		{"an item without a quantity", "[null,1]", "[5,6]", nil},
		{"no items", "[]", "[]", nil},
		{"an item short", "[1,1]", "[5]", nil},
		{"no list", "[1]", "5", nil},
		{"not a number", "[1]", `["free"]`, nil},
		{"past what a number holds", "[1e308]", "[1e308]", nil},
		{"past what a number holds once rounded", "[1]", "[1e303]", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const whole = `{"day":"2026-01-31","order_id":"o1","discount_amount":1,"discount_amount_for_shipping":0,"discount_amount_for_product":1,"fees":2,"handling_fees":0,"refund_money":3,"products_discount_amount_for_product":[1],"products_net_discount_amount_for_product":[1],"products_product_name_quantity_sold":[1],"products_single_product_cost":[7]}`
			f := &fakeWhale{rows: map[string][]string{"order_costs": {whole, fmt.Sprintf(`{"day":%q,"order_id":"o2","discount_amount":1,"discount_amount_for_shipping":0,"discount_amount_for_product":1,"fees":2,"handling_fees":0,"refund_money":3,"products_discount_amount_for_product":[1],"products_net_discount_amount_for_product":[1],"products_product_name_quantity_sold":%s,"products_single_product_cost":%s}`, day, tc.quantities, tc.costs)}}}
			src := whaleSource(day)
			src.Settings = append(src.Settings[:len(src.Settings)-1], `,"order_costs":true}`...)
			var costs failedWhaleRows
			if err := f.kind(t).read(context.Background(), src, time.Date(2026, 1, 31, 16, 0, 0, 0, time.UTC), 0,
				map[string]RowWriter{"order_costs": &costs}); err != nil {
				t.Fatal(err)
			}
			if costs.why != nil || len(costs.whaleRows) != 2 {
				t.Fatalf("not published: %+v", costs)
			}
			row := costs.whaleRows[1]
			if got, exists := row["cost_of_goods"]; !exists || got != tc.want {
				t.Fatalf("cost_of_goods = %v (present %v), want %v", got, exists, tc.want)
			}
			if row["refund_money"] != json.Number("3") || row["fees"] != json.Number("2") {
				t.Fatalf("the other columns changed: %v", row)
			}
			if costs.whaleRows[0]["cost_of_goods"] != json.Number("7") {
				t.Fatalf("another order's cost changed: %v", costs.whaleRows[0])
			}
		})
	}
}

// Triple Whale refusing the items costs an order_costs only its goods cost.
func TestTripleWhaleOrderCostsWithoutGoods(t *testing.T) {
	const day = "2026-01-31"
	f := &fakeWhale{rows: map[string][]string{"order_costs": {`{"day":"2026-01-31","order_id":"o1","discount_amount":1,"discount_amount_for_shipping":0,"discount_amount_for_product":1,"fees":2,"handling_fees":0,"refund_money":3,"products_discount_amount_for_product":[1],"products_net_discount_amount_for_product":[1]}`}}}
	refused := 0
	f.before = func(w http.ResponseWriter, r whaleRequest) bool {
		if !strings.Contains(r.Query, "single_product_cost") {
			return false
		}
		refused++
		w.WriteHeader(http.StatusBadRequest)
		return true
	}
	src := whaleSource(day)
	src.Settings = append(src.Settings[:len(src.Settings)-1], `,"order_costs":true}`...)
	var costs failedWhaleRows
	if err := f.kind(t).read(context.Background(), src, time.Date(2026, 1, 31, 16, 0, 0, 0, time.UTC), 0,
		map[string]RowWriter{"order_costs": &costs}); err != nil {
		t.Fatal(err)
	}
	if costs.why != nil || len(costs.whaleRows) != 1 || refused != 1 {
		t.Fatalf("not published, or asked %d times: %+v", refused, costs)
	}
	if row := costs.whaleRows[0]; row["cost_of_goods"] != nil || row["refund_money"] != json.Number("3") {
		t.Fatalf("wrong columns: %v", row)
	}
}

// An order_costs that Triple Whale answers only without refunds is read
// without them, from the window it failed on.
func TestTripleWhaleOrderCostsWithoutRefunds(t *testing.T) {
	const old = `{"day":%q,"order_id":%q,"discount_amount":1,"discount_amount_for_shipping":0,"discount_amount_for_product":1,"fees":2,"handling_fees":0,"products_discount_amount_for_product":[1],"products_net_discount_amount_for_product":[1],"products_product_name_quantity_sold":[2],"products_single_product_cost":[4]`
	for _, tc := range []struct {
		name      string
		status    int
		published bool
	}{
		{"refused", http.StatusBadRequest, true},
		{"failed", http.StatusBadGateway, false},
		{"forbidden", http.StatusForbidden, false},
		{"answered twice", 0, true},
		{"rate limited", http.StatusTooManyRequests, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeWhale{rows: map[string][]string{}}
			f.before = func(w http.ResponseWriter, r whaleRequest) bool {
				if r.report() != "order_costs" {
					return false
				}
				asked, second := strings.Contains(r.Query, "refund_money"), strings.HasPrefix(r.Period.StartDate, "2026-02")
				if !asked && !second {
					t.Error("asked for the first month again")
				}
				if asked && second && tc.status != 0 {
					w.WriteHeader(tc.status)
					return true
				}
				day, order, rows := "2026-01-31", "o1", 1
				if second {
					day, order = "2026-02-01", "o2"
					if asked {
						rows = 2
					}
				}
				if r.control() {
					fmt.Fprintf(w, `[{"day":%q,"row_count":%d}]`, day, rows)
					return true
				}
				var reply []string
				for i := range rows {
					row := fmt.Sprintf(old, day, order) + "}"
					if asked {
						row = fmt.Sprintf(old+`,"refund_money":%d}`, day, order, i)
					}
					reply = append(reply, row)
				}
				fmt.Fprintf(w, "[%s]", strings.Join(reply, ","))
				return true
			}
			src := whaleSource("2026-01-31")
			src.Settings = append(src.Settings[:len(src.Settings)-1], `,"order_costs":true}`...)
			var costs failedWhaleRows
			if err := f.kind(t).read(context.Background(), src, time.Date(2026, 2, 1, 16, 0, 0, 0, time.UTC), 0,
				map[string]RowWriter{"order_costs": &costs}); err != nil {
				t.Fatal(err)
			}
			if !tc.published {
				if costs.why == nil || len(costs.whaleRows) != 0 {
					t.Fatalf("published: %+v", costs)
				}
				return
			}
			if costs.why != nil || len(costs.whaleRows) != 2 {
				t.Fatalf("not published: %+v", costs)
			}
			first, second := costs.whaleRows[0], costs.whaleRows[1]
			if first["refund_money"] != json.Number("0") || second["refund_money"] != nil ||
				first["cost_of_goods"] != json.Number("8") || second["cost_of_goods"] != nil || second["fees"] != json.Number("2") {
				t.Fatalf("wrong columns: %v, %v", first, second)
			}
		})
	}
}

// Slow reports share one part of the sync's time, however many there are.
func TestTripleWhaleSlowReportsLeaveTime(t *testing.T) {
	c := (&fakeWhale{rows: map[string][]string{}}).kind(t).client(whaleSource("2026-01-31"), TripleWhaleSettings{Reports: true, Timezone: "Asia/Tokyo"})
	c.http = &http.Client{Transport: whaleWait{}}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	day := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)
	if err := c.readFinance(ctx, day, day.AddDate(0, 0, 1), func(string, map[string]any) error { return nil }, func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	deadline, _ := ctx.Deadline()
	if left := time.Until(deadline); left < 1800*time.Millisecond || len(c.financeErrors) != len(tripleWhaleExtras) {
		t.Fatalf("%s of 4s left, %d of %d tables failed", left, len(c.financeErrors), len(tripleWhaleExtras))
	}
}

// A report that fails alone says which table and why, in words that hold
// nothing of the error under them, and what to do where trying again won't help.
func TestTripleWhaleReportFailureWords(t *testing.T) {
	const smaller = "; start the connection's history later, or leave the table out in its settings if you don't need it"
	for _, tc := range []struct {
		name, want string
		passing    bool
	}{
		{"over", "table keywords can't be synced: it holds more rows or bytes than one table may" + smaller, false},
		{"slow", "table keywords can't be synced: it took longer to read than a sync may spend on it" + smaller, true},
		{"refused", "table keywords can't be synced: Triple Whale refused Helix's query for its keywords report for 2026-01-31 (HTTP 400)", true},
	} {
		f := &fakeWhale{rows: map[string][]string{"keywords": {
			whaleExtraRow(t, "keywords", `{"key_keyword_id":"a"}`), whaleExtraRow(t, "keywords", `{"key_keyword_id":"b"}`)}}}
		f.before = func(w http.ResponseWriter, _ whaleRequest) bool {
			if tc.name == "refused" {
				w.WriteHeader(http.StatusBadRequest)
			}
			return tc.name == "refused"
		}
		k, src := f.kind(t), whaleSource("2026-01-31")
		src.Settings = append(src.Settings[:len(src.Settings)-1], `,"reports":true}`...)
		ctx := t.Context()
		switch tc.name {
		case "over":
			src.Limits.MaxRows = 1
		case "slow":
			k.http = &http.Client{Transport: whaleWait{}}
			short, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			ctx = short
		}
		var keywords failedWhaleRows
		if err := k.read(ctx, src, time.Date(2026, 1, 31, 16, 0, 0, 0, time.UTC), 0, map[string]RowWriter{"keywords": &keywords}); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if keywords.why == nil || keywords.why.Message != tc.want || keywords.why.Passing != tc.passing {
			t.Errorf("%s: %+v, want %q", tc.name, keywords.why, tc.want)
		}
	}
}

// whaleWait answers no request before its context ends.
type whaleWait struct{}

func (whaleWait) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

// A grouped report's sums may round otherwise on the next page; a changed key
// or name still means the rows moved.
func TestTripleWhalePagesOfSums(t *testing.T) {
	row := func(id, name, revenue string) map[string]any {
		return map[string]any{"day": "2026-01-31", "key_id": id, "max_name": name, "sum_revenue": json.Number(revenue)}
	}
	products, _ := tripleWhaleExtraOf("product_analytics")
	r, last := products.reports()[0], row("a", "Mug", "1.1")
	if !r.sameRow(row("a", "Mug", "1.1000000000000001"), last) || r.sameRow(row("b", "Mug", "1.1"), last) || r.sameRow(row("a", "Cup", "1.1"), last) {
		t.Error("wrong page start")
	}
}

// whaleExtraRow is a reply row of an extra report, every value null but set.
func whaleExtraRow(t *testing.T, name, set string) string {
	t.Helper()
	e, ok := tripleWhaleExtraOf(name)
	if !ok {
		t.Fatalf("no report %s", name)
	}
	row := map[string]any{"day": "2026-01-31"}
	for _, key := range strings.Fields(e.keys) {
		row["key_"+key] = ""
	}
	for _, field := range strings.Fields(e.text) {
		row["max_"+field] = nil
	}
	for _, field := range strings.Fields(e.numbers) {
		row["sum_"+field] = nil
	}
	if err := json.Unmarshal([]byte(set), &row); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Each extra table is asked for its question's columns alone, at its own
// grain, and holds what came back; one that fails leaves the others.
func TestTripleWhaleExtraReports(t *testing.T) {
	key := func(columns string) string { return "shop_id day " + columns }
	tables := map[string]struct {
		key, asks string // asks is what its query sums and names, and how it filters
		reply     string
		want      map[string]any
	}{
		"ad_delivery": {key("channel account_id campaign_id adset_id ad_id"),
			"MAX(campaign_name) AS max_campaign_name, MAX(adset_name) AS max_adset_name, MAX(ad_name) AS max_ad_name, SUM(impressions) AS sum_impressions, SUM(clicks) AS sum_clicks" +
				" FROM pixel_joined_tvf WHERE event_date BETWEEN @startDate AND @endDate AND model = 'First Click' AND attribution_window = '1_day' AND COALESCE(ad_id, '') <> ''",
			`{"key_campaign_id":"c","key_ad_id":"ad","max_ad_name":"Ad","sum_impressions":"900","sum_clicks":24}`,
			map[string]any{"campaign_id": "c", "adset_id": tripleWhaleNone, "ad_id": "ad", "ad_name": "Ad", "campaign_name": nil, "impressions": json.Number("900"), "clicks": json.Number("24")}},
		"creatives": {key("asset_type channel ad_id asset_id"),
			"MAX(ad_title) AS max_ad_title, SUM(spend) AS sum_spend, SUM(orders_quantity) AS sum_orders_quantity" +
				" FROM creatives_table WHERE event_date BETWEEN @startDate AND @endDate AND model = 'Triple Attribution' AND attribution_window = 'lifetime' AND asset_type = 'image'",
			`{"key_asset_type":"image","key_asset_id":"x","sum_spend":5.5,"sum_orders_quantity":2}`,
			map[string]any{"asset_type": "image", "asset_id": "x", "spend": json.Number("5.5"), "orders_quantity": json.Number("2")}},
		"keywords": {key("channel account_id adset_id keyword_id"),
			"MAX(keyword_text) AS max_keyword_text, SUM(spend) AS sum_spend, SUM(all_conversions) AS sum_all_conversions, SUM(conversion_value) AS sum_conversion_value" +
				" FROM keywords_table WHERE event_date BETWEEN @startDate AND @endDate GROUP BY",
			`{"key_keyword_id":"k","max_keyword_text":"mugs","sum_spend":"3","sum_all_conversions":0}`,
			map[string]any{"keyword_id": "k", "keyword_text": "mugs", "spend": json.Number("3"), "all_conversions": json.Number("0"), "conversion_value": nil}},
		"custom_spend": {key("channel category title is_ad_spend"),
			"SUM(amount) AS sum_amount FROM custom_spend_table WHERE event_date BETWEEN @startDate AND @endDate GROUP BY",
			`{"key_title":"Rent","key_is_ad_spend":"false","sum_amount":12.5}`,
			map[string]any{"title": "Rent", "is_ad_spend": "false", "amount": json.Number("12.5")}},
		"summary_metrics": {key("platform"),
			"SUM(spend) AS sum_spend, SUM(gross_product_sales) AS sum_gross_product_sales, SUM(discount_amount_for_product) AS sum_discount_amount_for_product, SUM(total_refunded_price) AS sum_total_refunded_price" +
				" FROM summary_metrics_tvf WHERE event_date BETWEEN @startDate AND @endDate GROUP BY",
			`{"key_platform":"shopify","sum_gross_product_sales":90,"sum_discount_amount_for_product":10,"sum_total_refunded_price":5}`,
			map[string]any{"platform": "shopify", "gross_product_sales": json.Number("90"), "discount_amount_for_product": json.Number("10"), "total_refunded_price": json.Number("5"), "spend": nil}},
		"product_analytics": {key("entity id"),
			"MAX(name) AS max_name, SUM(revenue) AS sum_revenue FROM product_analytics_tvf WHERE event_date BETWEEN @startDate AND @endDate GROUP BY",
			`{"key_entity":"product","key_id":"p","max_name":"Mug","sum_revenue":7}`,
			map[string]any{"entity": "product", "id": "p", "name": "Mug", "revenue": json.Number("7")}},
	}
	src := whaleSource("2026-01-31")
	src.Settings = append(src.Settings[:len(src.Settings)-1], `,"reports":true}`...)
	for _, broken := range []string{"", "no key", "no name", "bad name", "no number", "bad number", "same key twice"} {
		f := &fakeWhale{rows: map[string][]string{}}
		writers, got := map[string]RowWriter{}, map[string]*failedWhaleRows{}
		for _, table := range tripleWhaleFinanceTables(TripleWhaleSettings{Reports: true}) {
			want, ok := tables[table.Name]
			if !ok || strings.Join(table.PrimaryKey, " ") != want.key {
				t.Fatalf("%s is keyed by %v", table.Name, table.PrimaryKey)
			}
			e, _ := tripleWhaleExtraOf(table.Name)
			if query := e.reports()[0].query; !strings.Contains(query, want.asks) || !strings.Contains(query, " GROUP BY event_date, COALESCE(toString(") {
				t.Errorf("%s asks %s", table.Name, query)
			}
			f.rows[table.Name] = []string{whaleExtraRow(t, table.Name, want.reply)}
			got[table.Name] = &failedWhaleRows{}
			writers[table.Name] = got[table.Name]
		}
		if len(got) != len(tables) {
			t.Fatalf("%d tables, want %d", len(got), len(tables))
		}
		product := &f.rows["product_analytics"][0]
		switch broken {
		case "no key":
			*product = strings.Replace(*product, `"key_id":"p",`, "", 1)
		case "no name":
			*product = strings.Replace(*product, `"max_name":"Mug",`, "", 1)
		case "bad name":
			*product = strings.Replace(*product, `"Mug"`, "true", 1)
		case "no number":
			*product = strings.Replace(*product, `,"sum_revenue":7`, "", 1)
		case "bad number":
			*product = strings.Replace(*product, `"sum_revenue":7`, `"sum_revenue":"n/a"`, 1)
		case "same key twice":
			f.rows["product_analytics"] = append(f.rows["product_analytics"], *product)
		}
		if err := f.kind(t).read(context.Background(), src, time.Date(2026, 2, 1, 16, 0, 0, 0, time.UTC), 0, writers); err != nil {
			t.Fatal(err)
		}
		for name, rows := range got {
			if broken != "" && name == "product_analytics" {
				if rows.why == nil || len(rows.whaleRows) != 0 {
					t.Errorf("%s: published %+v", broken, rows)
				}
				continue
			}
			if rows.why != nil || len(rows.whaleRows) != 1 {
				t.Fatalf("%s: %+v", name, rows)
			}
			for column, want := range tables[name].want {
				if value, ok := rows.whaleRows[0][column]; !ok || value != want {
					t.Errorf("%s.%s = %v, want %v", name, column, value, want)
				}
			}
		}
	}
}

// Triple Whale answers for one asset type at a time: creatives holds all
// three, or keeps what it had when one is refused.
func TestTripleWhaleCreativesByAssetType(t *testing.T) {
	src := whaleSource("2026-01-31")
	src.Settings = append(src.Settings[:len(src.Settings)-1], `,"reports":true}`...)
	for _, refused := range []bool{false, true} {
		f := &fakeWhale{rows: map[string][]string{}}
		for _, asset := range []string{"image", "video", "copy"} {
			f.rows["creatives"] = append(f.rows["creatives"], whaleExtraRow(t, "creatives", `{"key_asset_type":"`+asset+`"}`))
		}
		f.before = func(w http.ResponseWriter, r whaleRequest) bool {
			if !refused || !strings.Contains(r.Query, "asset_type = 'video'") {
				return false
			}
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		creatives, spend := &failedWhaleRows{}, &failedWhaleRows{}
		if err := f.kind(t).read(context.Background(), src, time.Date(2026, 2, 1, 16, 0, 0, 0, time.UTC), 0,
			map[string]RowWriter{"creatives": creatives, "custom_spend": spend}); err != nil {
			t.Fatal(err)
		}
		if refused && (creatives.why == nil || len(creatives.whaleRows) != 0) || !refused && (creatives.why != nil || len(creatives.whaleRows) != 3) {
			t.Errorf("refused %v: %d rows, %v", refused, len(creatives.whaleRows), creatives.why)
		}
		if spend.why != nil {
			t.Errorf("refused %v: custom_spend failed too: %v", refused, spend.why)
		}
	}
}

// whaleHighest is the value a bids query's argMax picks for column, ranked as
// Triple Whale's SQL ranks it: text that is no number is 0, or first of all
// where the query checks it.
func whaleHighest(t *testing.T, query, column string, values ...string) string {
	t.Helper()
	i := strings.Index(query, "argMax("+column+",")
	if i < 0 || !strings.Contains(query[i:], "toFloat64OrZero(") {
		t.Fatalf("%s must compare numerically: %s", column, query)
	}
	rank, _, _ := strings.Cut(query[i:], " AS ")
	checked := regexp.MustCompile(`^argMax\(\w+, if\(match\(.*, '([^']+)'\), toFloat64OrZero\(.*\), inf\)\)$`).FindStringSubmatch(rank)
	best, top := "", math.Inf(-1)
	for _, value := range values {
		n, err := strconv.ParseFloat(value, 64)
		if err != nil {
			n = 0
		}
		text := value
		if strings.Contains(rank, "trimBoth(") {
			text = strings.Trim(value, " ") // ClickHouse trims spaces alone
		}
		if checked != nil && !regexp.MustCompile(checked[1]).MatchString(text) {
			n = math.Inf(1)
		}
		if n > top {
			best, top = value, n
		}
	}
	return best
}

// Every bid the row check refuses outranks a readable one, so none is hidden.
func TestTripleWhaleUnreadableBidsRankFirst(t *testing.T) {
	for _, value := range []string{"", "bad", "nan", "inf", "-inf", "\t9", " 9", "9\n", "1e999", "0x20", "1.", ".5", "1_000", "1,5", "15 EUR", "+1"} {
		if tripleWhaleCampaignMoney.MatchString(value) {
			t.Errorf("%q reads as a bid", value)
		}
		for _, column := range []string{"ad_bid_amount", "adset_bid_amount"} {
			if got := whaleHighest(t, tripleWhaleAdBids.query, column, value, "15"); got != value {
				t.Errorf("%s: %q hidden by %s", column, value, got)
			}
		}
	}
	for _, value := range []string{"0", "-1", "14.5", "1e1"} {
		if got := whaleHighest(t, tripleWhaleAdBids.query, "ad_bid_amount", value, "15"); got != "15" {
			t.Errorf("%q outranks 15", value)
		}
	}
}
