package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

// metaTestToken is a fake system user token: letters and digits, as Meta's
// are, but not Meta's own EAA… form.
var metaTestToken = "metaTestToken" + strings.Repeat("0", 24) + "WXYZ"

// metaTestNow is the day every test reads on: Meta then serves insights
// from 2023-11-14, so reads start on 2023-12-01 (metaAdsServedFrom).
var metaTestNow = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

// metaReply is one answer the fake gives before its usual one.
type metaReply struct {
	status int
	body   string
	header map[string]string
}

// metaRun is a report the fake started: its account and form, and how
// often it was polled.
type metaRun struct {
	account string
	form    url.Values
	polls   int
}

// metaFake is the Graph API for one system user: its ad accounts (account
// 1 and 2 unless set), each account's campaigns, ad sets and ads,
// creatives by id, and insights rows, each with an account_id, ad_id,
// date_start, the breakdowns' fields (breakdown, comma-joined, says which
// report holds it) and metrics. Pages hold pageSize objects.
type metaFake struct {
	t           *testing.T
	mu          sync.Mutex
	permissions []string
	accounts    []map[string]any
	objects     map[string][]map[string]any // "<account>/<edge>"
	creatives   map[string]map[string]any
	bare        map[string]bool // creatives an ads listing expands to their id alone
	// refuseGone refuses (100/33) an ads page that expands a creative not
	// in creatives, as Graph may, rather than expanding it to its id.
	refuseGone bool
	insights   []map[string]any
	// stats are each pixel's stats, by hour; catalogs each product
	// catalog by id, and items each catalog's items.
	stats     map[string][]map[string]any
	statsPage func(url.Values)
	catalogs  map[string]map[string]any
	items     map[string][]map[string]any
	pageSize  int
	// status says a run's state at each poll; nil completes it at the second.
	status func(run *metaRun) (state string, code, subcode int)
	// start answers a report's start instead of the fake, when it returns a status.
	start func(form url.Values) (int, string)
	// refuse answers a request instead of the fake, when it returns a status.
	refuse  func(path string, q url.Values) (int, string)
	replies map[string][]metaReply // "<method> <path>", taken in turn
	runs    []*metaRun
	calls   []string // "<method> <path>?<query>"
}

func newMetaFake(t *testing.T) *metaFake {
	return &metaFake{t: t, permissions: []string{"ads_read"}, pageSize: 2, objects: map[string][]map[string]any{},
		creatives: map[string]map[string]any{}, replies: map[string][]metaReply{}, stats: map[string][]map[string]any{},
		catalogs: map[string]map[string]any{}, items: map[string][]map[string]any{},
		accounts: []map[string]any{
			{"account_id": "1", "id": "act_1", "name": "Shop EU", "currency": "EUR", "timezone_name": "Pacific/Auckland",
				"timezone_offset_hours_utc": json.Number("13"), "account_status": json.Number("1"), "business": map[string]any{"id": "77", "name": "Shop"},
				"amount_spent": "123456", "created_time": "2022-01-01T00:00:00+0000"},
			{"account_id": "2", "id": "act_2", "name": "Shop US", "currency": "USD", "timezone_name": "Pacific/Honolulu",
				"timezone_offset_hours_utc": json.Number("-10"), "account_status": json.Number("1"), "created_time": "2022-02-01T00:00:00+0000"}}}
}

func metaError(code, subcode int, message string) string {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": "OAuthException", "code": code,
		"error_subcode": subcode, "fbtrace_id": "trace"}})
	return string(b)
}

// serve starts the fake; it is the kind's base.
func (f *metaFake) serve() Kind {
	f.t.Helper()
	noBackoff(f.t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(body))
		path := strings.TrimPrefix(r.URL.Path, "/"+metaAdsVersion)
		f.calls = append(f.calls, r.Method+" "+path+"?"+r.URL.RawQuery)
		if strings.Contains(r.URL.String(), metaTestToken) || strings.Contains(string(body), metaTestToken) {
			f.t.Errorf("the token is in %s %s", r.Method, r.URL)
		}
		reply := func(status int, body string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
		if r.Header.Get("Authorization") != "Bearer "+metaTestToken {
			reply(http.StatusBadRequest, metaError(190, 467, "Invalid OAuth access token - Cannot parse access token"))
			return
		}
		if queued := f.replies[r.Method+" "+path]; len(queued) > 0 {
			f.replies[r.Method+" "+path] = queued[1:]
			for k, v := range queued[0].header {
				w.Header().Set(k, v)
			}
			reply(queued[0].status, queued[0].body)
			return
		}
		if f.refuse != nil {
			if status, body := f.refuse(path, r.URL.Query()); status != 0 {
				reply(status, body)
				return
			}
		}
		status, out := f.answer(r.Method, path, r.URL.Query(), form)
		reply(status, out)
	}))
	f.t.Cleanup(server.Close)
	return kindOf(f.t, NewCatalog(Endpoints{Meta: server.URL}, Guard{}, S3Options{}, EventsOptions{}), "meta_ads")
}

// page is one page of rows from the after cursor (an index).
func (f *metaFake) page(rows []map[string]any, q url.Values) (int, string) {
	from, _ := strconv.Atoi(q.Get("after"))
	to := min(len(rows), from+f.pageSize)
	out := map[string]any{"data": rows[from:to]}
	if to < len(rows) {
		out["paging"] = map[string]any{"cursors": map[string]any{"before": "0", "after": strconv.Itoa(to)}, "next": "https://graph.facebook.com/next"}
	}
	b, _ := json.Marshal(out)
	return http.StatusOK, string(b)
}

func (f *metaFake) answer(method, path string, q, form url.Values) (int, string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case method == http.MethodGet && path == "/me":
		return http.StatusOK, `{"id":"42","name":"Foundry reader"}`
	case method == http.MethodGet && path == "/me/permissions":
		var data []map[string]string
		for _, p := range f.permissions {
			data = append(data, map[string]string{"permission": p, "status": "granted"})
		}
		data = append(data, map[string]string{"permission": "business_management", "status": "declined"})
		b, _ := json.Marshal(map[string]any{"data": data})
		return http.StatusOK, string(b)
	case method == http.MethodGet && path == "/me/adaccounts":
		return f.page(f.accounts, q)
	case method == http.MethodGet && path == "/" && q.Has("ids"):
		return http.StatusBadRequest, metaError(100, 0, "The ids parameter for Ad Creative is deprecated in v26.0")
	case method == http.MethodGet && len(parts) == 1 && strings.HasPrefix(parts[0], "cr"):
		c, ok := f.creatives[parts[0]]
		if !ok {
			return http.StatusBadRequest, metaError(100, 33, "Unsupported get request. Object with ID '"+parts[0]+"' does not exist")
		}
		b, _ := json.Marshal(c)
		return http.StatusOK, string(b)
	case len(parts) == 1 && strings.HasPrefix(parts[0], "act_") && method == http.MethodGet:
		for _, a := range f.accounts {
			if a["id"] == parts[0] {
				b, _ := json.Marshal(a)
				return http.StatusOK, string(b)
			}
		}
		return http.StatusBadRequest, metaError(100, 33, "Unsupported get request. Object with ID '"+parts[0]+"' does not exist")
	case len(parts) == 2 && parts[1] == "insights" && method == http.MethodGet && strings.HasPrefix(parts[0], "act_"):
		return http.StatusOK, `{"data":[{"impressions":"10","date_start":"2026-12-13","date_stop":"2026-12-13"}]}`
	case len(parts) == 2 && parts[1] == "insights" && method == http.MethodPost:
		if f.start != nil {
			if status, body := f.start(form); status != 0 {
				return status, body
			}
		}
		f.runs = append(f.runs, &metaRun{account: strings.TrimPrefix(parts[0], "act_"), form: form})
		return http.StatusOK, fmt.Sprintf(`{"report_run_id":"%d"}`, 9000+len(f.runs))
	case len(parts) == 2 && strings.HasPrefix(parts[0], "act_"):
		rows := f.objects[strings.TrimPrefix(parts[0], "act_")+"/"+parts[1]]
		if parts[1] == "ads" && strings.HasPrefix(q.Get("fields"), "creative{") {
			// Field expansion: each ad's creative whole, or its id alone
			// where Meta doesn't expand it or only the id is asked for.
			ids := q.Get("fields") == "creative{id}"
			from, _ := strconv.Atoi(q.Get("after"))
			expanded := make([]map[string]any, len(rows))
			for i, ad := range rows {
				expanded[i] = map[string]any{"id": ad["id"]}
				if cr, ok := ad["creative"].(map[string]any); ok {
					expanded[i]["creative"] = cr
					whole, ok := f.creatives[cr["id"].(string)]
					switch {
					case !ok && !ids && f.refuseGone && i >= from && i < from+f.pageSize:
						return http.StatusBadRequest, metaError(100, 33, "Unsupported get request. Object with ID '"+cr["id"].(string)+"' does not exist")
					case ok && !ids && !f.bare[cr["id"].(string)]:
						expanded[i]["creative"] = whole
					}
				}
			}
			rows = expanded
		}
		return f.page(rows, q)
	}
	switch {
	case method == http.MethodGet && len(parts) == 2 && parts[1] == "stats" && strings.HasPrefix(parts[0], "px"):
		if f.statsPage != nil {
			f.statsPage(q)
		}
		return f.page(f.stats[parts[0]], q)
	case method == http.MethodGet && len(parts) == 1 && f.catalogs[parts[0]] != nil:
		b, _ := json.Marshal(f.catalogs[parts[0]])
		return http.StatusOK, string(b)
	case method == http.MethodGet && len(parts) == 2 && parts[1] == "products" && f.catalogs[parts[0]] != nil:
		return f.page(f.items[parts[0]], q)
	case method == http.MethodGet && len(parts) <= 2 && strings.HasPrefix(parts[0], "55"):
		return http.StatusBadRequest, metaError(100, 33, "Unsupported get request. Object with ID '"+parts[0]+"' does not exist")
	}
	n, err := strconv.Atoi(parts[0])
	if err != nil || n <= 9000 || n > 9000+len(f.runs) {
		f.t.Errorf("unexpected request %s %s", method, path)
		return http.StatusNotFound, metaError(803, 0, "unknown path")
	}
	run := f.runs[n-9001]
	if len(parts) == 1 {
		run.polls++
		state, code, subcode := "Job Running", 0, 0
		switch {
		case f.status != nil:
			state, code, subcode = f.status(run)
		case run.polls > 1:
			state = "Job Completed"
		}
		percent := 50
		if state == "Job Completed" {
			percent = 100
		}
		b, _ := json.Marshal(map[string]any{"id": parts[0], "async_status": state, "async_percent_completion": percent,
			"error_code": code, "error_subcode": subcode, "error_message": map[bool]string{true: "the report failed"}[code != 0]})
		return http.StatusOK, string(b)
	}
	var span struct{ Since, Until string }
	_ = json.Unmarshal([]byte(run.form.Get("time_range")), &span)
	var rows []map[string]any
	for _, row := range f.insights {
		if row["account_id"] == run.account && row["breakdown"] == run.form.Get("breakdowns") &&
			row["date_start"].(string) >= span.Since && row["date_start"].(string) <= span.Until {
			rows = append(rows, row)
		}
	}
	return f.page(rows, q)
}

// reports are the started reports of a table's breakdowns, as "<account>
// <since>..<until>".
func (f *metaFake) reports(breakdowns string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.runs {
		if r.form.Get("breakdowns") == breakdowns {
			var span struct{ Since, Until string }
			_ = json.Unmarshal([]byte(r.form.Get("time_range")), &span)
			out = append(out, r.account+" "+span.Since+".."+span.Until)
		}
	}
	return out
}

func metaSource(settings string) Source {
	return Source{Settings: json.RawMessage(settings), Secret: " " + metaTestToken + "\n"}
}

// metaClock fixes the day reads date by, and lifts the pace and polling.
func metaClock(t *testing.T) {
	t.Helper()
	savedNow, savedPace, savedPoll, savedChunk := metaAdsNow, metaAdsPace, metaAdsPoll, metaAdsChunkDays
	metaAdsNow, metaAdsPace, metaAdsPoll = func() time.Time { return metaTestNow }, rate.Inf, 0
	t.Cleanup(func() {
		metaAdsNow, metaAdsPace, metaAdsPoll, metaAdsChunkDays = savedNow, savedPace, savedPoll, savedChunk
	})
}

func metaRefusal(err error) string {
	var r *RefusedError
	var i *InvalidError
	switch {
	case errors.As(err, &r):
		return r.Message
	case errors.As(err, &i):
		return i.Message
	}
	return fmt.Sprint(err)
}

func TestMetaAdsPrepare(t *testing.T) {
	metaClock(t)
	k := kindOf(t, NewCatalog(Endpoints{}, Guard{}, S3Options{}, EventsOptions{}), "meta_ads")
	prepare := func(settings, secret string) (string, error) {
		out, err := k.Prepare(Source{Settings: json.RawMessage(settings), Secret: secret})
		return string(out), err
	}
	t.Run("takes the token and stores the settings", func(t *testing.T) {
		got, err := prepare(`{"ad_account_ids":[" act_20 ","10","act_10"],"history_start":" 2022-06-01 "}`, " "+metaTestToken+" ")
		if err != nil || got != `{"ad_account_ids":["10","20"],"history_start":"2022-06-01"}` {
			t.Fatalf("got %s, %v", got, err)
		}
	})
	t.Run("stores the choice of catalog product insights only when made", func(t *testing.T) {
		if got, err := prepare(`{"history_start":"2026-01-01","product_insights":true}`, metaTestToken); err != nil ||
			got != `{"history_start":"2026-01-01","product_insights":true}` {
			t.Fatalf("got %s, %v", got, err)
		}
		if got, err := prepare(`{"history_start":"2026-01-01","product_insights":false}`, metaTestToken); err != nil || got != `{"history_start":"2026-01-01"}` {
			t.Fatalf("got %s, %v", got, err)
		}
	})
	t.Run("an empty history start is two years back", func(t *testing.T) {
		for _, settings := range []string{``, `{}`, `{"history_start":""}`} {
			if got, err := prepare(settings, metaTestToken); err != nil || got != `{"history_start":"2024-12-14"}` {
				t.Fatalf("%q: got %s, %v", settings, got, err)
			}
		}
	})
	for _, c := range []struct{ name, settings, secret, want string }{
		{"an empty token", `{}`, "", "enter a Meta system user access token"},
		{"a short token", `{}`, "abc123", "enter a Meta system user access token"},
		{"a token with other characters", `{}`, metaTestToken + "|x", "enter a Meta system user access token"},
		{"another setting", `{"history_days":90}`, metaTestToken, "this connector takes only its token, its ad accounts, its history start, its breakdowns, whether it reads catalog product insights and how many months, its product catalogs, and whether it reads monthly invoices"},
		{"a product choice that isn't a choice", `{"product_insights":"yes"}`, metaTestToken, "this connector takes only its token, its ad accounts, its history start, its breakdowns, whether it reads catalog product insights and how many months, its product catalogs, and whether it reads monthly invoices"},
		{"an ad account by name", `{"ad_account_ids":["Shop EU"]}`, metaTestToken, `an ad account id is act_ and its digits, or the digits alone: "Shop EU" is neither`},
		{"an empty ad account", `{"ad_account_ids":["act_"]}`, metaTestToken, `an ad account id is act_ and its digits, or the digits alone: "act_" is neither`},
		{"a history start that isn't a date", `{"history_start":"June 2022"}`, metaTestToken, "the history start is a date, YYYY-MM-DD"},
		{"a history start before 2010", `{"history_start":"2009-12-31"}`, metaTestToken, "the history start is a day from 2010-01-01 to today"},
		{"a history start after today", `{"history_start":"2026-12-15"}`, metaTestToken, "the history start is a day from 2010-01-01 to today"},
	} {
		t.Run("refuses "+c.name, func(t *testing.T) {
			var inv *InvalidError
			if _, err := prepare(c.settings, c.secret); !errors.As(err, &inv) || inv.Message != c.want {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	if _, err := prepare(`{"history_start":"2010-01-01"}`, metaTestToken); err != nil {
		t.Fatalf("2010-01-01: %v", err)
	}
	if _, err := prepare(`{"history_start":"2026-12-14"}`, metaTestToken); err != nil {
		t.Fatalf("today: %v", err)
	}
	if got := k.Hint(" " + metaTestToken + " "); got != "…WXYZ" {
		t.Fatalf("hint = %q", got)
	}
}

func TestMetaAdsServedMonths(t *testing.T) {
	day := func(s string) time.Time { d, _ := time.Parse(time.DateOnly, s); return d }
	for today, want := range map[string]string{
		"2026-12-14": "2023-12-01", // Meta serves from 2023-11-14, +3 days of margin
		"2026-12-01": "2023-12-01", // from 2023-11-01: the margin puts the first of the month out
		"2026-11-28": "2023-11-01", // from 2023-10-28 + 3 = 2023-10-31
		"2026-11-29": "2023-11-01", // from 2023-10-29 + 3 = 2023-11-01: a whole month
	} {
		if got := metaAdsServedFrom(day(today), metaAdsServedMonths).Format(time.DateOnly); got != want {
			t.Errorf("served from %s = %s, want %s", today, got, want)
		}
	}
	hourly, _ := metaAdsReportOf("ad_insights_hourly")
	if got := hourly.servedFrom(day("2026-12-14"), MetaAdsSettings{}).Format(time.DateOnly); got != "2025-12-01" {
		t.Errorf("hours served from %s, want 2025-12-01: Meta serves them from 2025-11-14", got)
	}
	if got := metaAdsKeptMonths(day("2023-06-15"), day("2023-12-01")); !slices.Equal(got,
		[]string{"2023-06", "2023-07", "2023-08", "2023-09", "2023-10", "2023-11"}) {
		t.Fatalf("kept = %v", got)
	}
	if got := metaAdsKeptMonths(day("2024-12-14"), day("2023-12-01")); got != nil {
		t.Fatalf("kept after served = %v", got)
	}
}

// TestMetaAdsMoney: budgets, caps and amounts spent, which Meta sends in
// the currency's minor unit, are stored in its major unit, as spend is.
func TestMetaAdsMoney(t *testing.T) {
	for _, c := range []struct {
		v        any
		currency string
		want     any
	}{
		{"5000", "USD", json.Number("50.00")},
		{"123456", "eur", json.Number("1234.56")},
		{"7", "GBP", json.Number("0.07")},
		{"0", "USD", json.Number("0.00")},
		{"5000", "JPY", json.Number("5000")},
		{"5000", "KRW", json.Number("5000")},
		{json.Number("5000.5"), "USD", json.Number("50.005")},
		{"", "USD", nil},
		{nil, "USD", nil},
		{"none", "USD", nil},
	} {
		if got := metaAdsMoney(c.v, c.currency); got != c.want {
			t.Errorf("metaAdsMoney(%v, %s) = %v, want %v", c.v, c.currency, got, c.want)
		}
	}
}

func TestMetaAdsDiscover(t *testing.T) {
	ctx := context.Background()
	t.Run("lists every table, with previews for a test", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.objects["1/campaigns"] = []map[string]any{{"id": "c1", "account_id": "1", "name": "Spring"}}
		f.objects["1/adsets"] = []map[string]any{{"id": "s1", "campaign_id": "c1", "account_id": "1", "name": "Women 25-34"}}
		f.objects["1/ads"] = []map[string]any{{"id": "a1", "adset_id": "s1", "campaign_id": "c1", "account_id": "1", "creative": map[string]any{"id": "cr1"}}}
		k := f.serve()
		d, err := k.Discover(ctx, metaSource(`{"history_start":"2024-12-14"}`))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"ad_accounts", "campaigns", "ad_sets", "ads", "ad_creatives", "ad_images", "ad_videos", "ads_pixels",
			"ads_pixel_stats", "ad_labels", "promoted_pages", "instagram_accounts", "ad_insights_daily", "ad_insights_age_gender_daily",
			"ad_insights_country_daily", "ad_insights_placement_daily", "ad_actions_daily"}
		if got := tableNames(d); !slices.Equal(got, want) || len(d.Unavailable) != 0 || len(d.Warnings) != 0 {
			t.Fatalf("tables %v, unavailable %v, warnings %v", got, d.Unavailable, d.Warnings)
		}
		keys := map[string]string{}
		for _, table := range d.Tables {
			keys[table.Name] = strings.Join(table.PrimaryKey, ",")
			if !table.Dense || table.Windowed || table.Columns[0].Name == "" {
				t.Errorf("%s: dense %v windowed %v", table.Name, table.Dense, table.Windowed)
			}
		}
		if keys["ads"] != "ad_id" || keys["ad_insights_daily"] != "ad_id,date" || keys["ad_insights_age_gender_daily"] != "ad_id,date,age,gender" ||
			keys["ad_insights_placement_daily"] != "ad_id,date,publisher_platform,platform_position" || keys["ad_actions_daily"] != "ad_id,date,action_type" {
			t.Fatalf("keys = %v", keys)
		}
		ads := findTable(t, d, "ads")
		if len(ads.ForeignKeys) != 4 || ads.ForeignKeys[2] != foreignKey("creative_id", "ad_creatives", "creative_id") {
			t.Fatalf("ads foreign keys = %v", ads.ForeignKeys)
		}
		if p := findTable(t, d, "ad_accounts").Preview; len(p) != 2 || !strings.Contains(string(p[0]), `"business_name":"Shop"`) {
			t.Fatalf("accounts preview = %s", p)
		}
		if p := findTable(t, d, "ads").Preview; len(p) != 1 || !strings.Contains(string(p[0]), `"creative_id":"cr1"`) {
			t.Fatalf("ads preview = %s", p)
		}
		if p := findTable(t, d, "ad_insights_daily").Preview; p != nil {
			t.Fatalf("insights preview = %s", p)
		}
		f.mu.Lock()
		for _, call := range f.calls {
			if strings.HasPrefix(call, "GET /act_1/campaigns?") && strings.Contains(call, "bid_constraints") {
				f.mu.Unlock()
				t.Fatal("campaign discovery requested the Meta-rejected bid_constraints field")
			}
		}
		calls := len(f.calls)
		f.mu.Unlock()
		src := metaSource(`{"history_start":"2024-12-14"}`)
		src.ForSync = true
		if d, err := k.Discover(ctx, src); err != nil || findTable(t, d, "ads").Preview != nil {
			t.Fatalf("for a sync: %v", err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		// /me, permissions, accounts, two insights probes and six objects'
		// probes of each account: no listing.
		if len(f.calls)-calls != 17 {
			t.Fatalf("a sync's discovery made %v", f.calls[calls:])
		}
	})
	t.Run("warns of days Meta no longer serves and a development tier", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.replies["GET /me"] = []metaReply{{status: 200, body: `{"id":"42","name":"r"}`,
			header: map[string]string{"X-Business-Use-Case-Usage": `{"77":[{"type":"ads_management","call_count":3,"total_cputime":1,"total_time":1,"estimated_time_to_regain_access":0,"ads_api_access_tier":"development_access"}]}`}}}
		d, err := f.serve().Discover(ctx, metaSource(`{"history_start":"2022-06-01","ad_account_ids":["1"]}`))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"Meta serves insights only from 2023-12-01 on, so Foundry never reads the days before it; each day Foundry reads stays once Meta no longer serves it",
			"this app has Meta's development access tier, whose low rate limit makes large accounts sync slowly; ask for standard access in the app's Marketing API settings"}
		if !slices.Equal(d.Warnings, want) {
			t.Fatalf("warnings = %q", d.Warnings)
		}
	})
	for _, c := range []struct {
		name, settings string
		edit           func(f *metaFake)
		want           string
		auth           bool
	}{
		{"a token Meta rejects", `{"history_start":"2024-12-14"}`, func(f *metaFake) {
			f.replies["GET /me"] = []metaReply{{status: 400, body: metaError(190, 463, "Error validating access token: Session has expired")}}
		}, "Meta rejected this access token (expired, revoked, or its system user was removed); generate a new one and enter it again", true},
		{"a token without ads_read", `{"history_start":"2024-12-14"}`, func(f *metaFake) { f.permissions = []string{"pages_show_list"} },
			"this access token lacks the ads_read permission; generate a new system user token with ads_read", false},
		{"a system user with no ad account", `{"history_start":"2024-12-14"}`, func(f *metaFake) { f.accounts = nil },
			"the system user is assigned no ad account; assign one in Business settings › Accounts › Ad accounts", false},
		{"an ad account the system user isn't assigned", `{"ad_account_ids":["1","3"],"history_start":"2024-12-14"}`, nil,
			"the system user can't read ad account act_3; assign it the account with View performance or Full control in Business settings › Accounts › Ad accounts", false},
		{"an account's insights", `{"history_start":"2024-12-14"}`, func(f *metaFake) {
			f.replies["GET /act_2/insights"] = []metaReply{{status: 400, body: metaError(100, 3191001, "Ads Insights permission required")}}
		}, "the system user can't read the insights of ad account act_2; assign it the account with View performance or Full control in Business settings › Accounts › Ad accounts", false},
		{"an app Meta blocked", `{"history_start":"2024-12-14"}`, func(f *metaFake) {
			f.replies["GET /me/adaccounts"] = []metaReply{{status: 400, body: metaError(368, 0, "Temporarily blocked for policies violations")}}
		}, "Meta has blocked this app for now: Temporarily blocked for policies violations", false},
	} {
		t.Run("refuses "+c.name, func(t *testing.T) {
			metaClock(t)
			f := newMetaFake(t)
			if c.edit != nil {
				c.edit(f)
			}
			_, err := f.serve().Discover(ctx, metaSource(c.settings))
			var auth *AuthError
			if metaRefusal(err) != c.want || errors.As(err, &auth) != c.auth || strings.Contains(err.Error(), metaTestToken) {
				t.Fatalf("err = %v (auth %v)", err, errors.As(err, &auth))
			}
		})
	}
	t.Run("a wrong token reads nothing", func(t *testing.T) {
		metaClock(t)
		k := newMetaFake(t).serve()
		src := metaSource(`{"history_start":"2024-12-14"}`)
		src.Secret = strings.Repeat("a", 40)
		var auth *AuthError
		if _, err := k.Discover(ctx, src); !errors.As(err, &auth) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestMetaAdsOmitsRefusedProjections(t *testing.T) {
	for table, fields := range map[string][]string{
		"ad_sets": {"full_funnel_exploration_mode", "special_ad_categories"},
		"ads":     {"placement", "special_ad_categories"},
	} {
		obj := metaAdsObjectOf(table)
		for _, field := range fields {
			if slices.Contains(strings.Split(obj.query(1).Get("fields"), ","), field) ||
				slices.ContainsFunc(obj.columns, func(c metaAdsColumn) bool { return c.name == field }) {
				t.Errorf("%s still projects or exposes %s", table, field)
			}
		}
	}
}

func TestMetaAdsSyncObjects(t *testing.T) {
	metaClock(t)
	ctx := context.Background()
	f := newMetaFake(t)
	f.objects["1/campaigns"] = []map[string]any{
		{"id": "c1", "account_id": "1", "name": "Spring", "is_budget_schedule_enabled": false, "daily_budget": "5000", "special_ad_categories": []any{}, "effective_status": "ACTIVE"},
		{"id": "c2", "account_id": "1", "name": "Winter", "effective_status": "ARCHIVED"},
		{"id": "c3", "account_id": "1", "name": "Summer", "lifetime_budget": "100000"}}
	f.objects["2/campaigns"] = []map[string]any{{"id": "c4", "account_id": "2", "name": "Launch"}}
	f.objects["1/ads"] = []map[string]any{
		{"id": "a1", "adset_id": "s1", "campaign_id": "c1", "account_id": "1", "creative": map[string]any{"id": "cr1"}},
		{"id": "a2", "adset_id": "s1", "campaign_id": "c1", "account_id": "1", "creative": map[string]any{"id": "cr2"}},
		{"id": "a3", "adset_id": "s1", "campaign_id": "c1", "account_id": "1", "creative": map[string]any{"id": "cr1"}},
		{"id": "a4", "adset_id": "s1", "campaign_id": "c1", "account_id": "1", "creative": map[string]any{"id": "cr3"}},
		{"id": "a5", "adset_id": "s1", "campaign_id": "c1", "account_id": "1"},
		{"id": "a6", "adset_id": "s1", "campaign_id": "c1", "account_id": "1", "creative": map[string]any{"id": "cr5"}}}
	f.creatives["cr1"] = map[string]any{"id": "cr1", "account_id": "1", "name": "Hero", "body": "Shop now", "image_hash": "synthetic-hash", "product_set_id": "1001", "object_story_spec": map[string]any{"page_id": "9"}}
	f.creatives["cr3"] = map[string]any{"id": "cr3", "account_id": "1", "name": "Launch"}
	f.creatives["cr5"] = map[string]any{"id": "cr5", "account_id": "1", "name": "Solo"}
	f.bare = map[string]bool{"cr5": true}
	k := f.serve()
	src := metaSource(`{"history_start":"2024-12-14"}`)

	t.Run("reads balances and caps in the account's own money", func(t *testing.T) {
		f := newMetaFake(t)
		f.accounts[0]["balance"], f.accounts[1]["currency"], f.accounts[1]["balance"] = "12345", "JPY", "12345"
		f.accounts[0]["min_campaign_group_spend_cap"], f.accounts[1]["min_campaign_group_spend_cap"] = "10000", "10000"
		issues := []any{map[string]any{"error_summary": "Disapproved"}}
		f.objects["1/adsets"] = []map[string]any{{"id": "s1", "account_id": "1", "daily_spend_cap": "5000", "issues_info": issues}}
		f.objects["2/adsets"] = []map[string]any{{"id": "s2", "account_id": "2", "daily_spend_cap": "5000"}}
		k := f.serve()
		var accounts, sets rowSink
		if _, err := k.Sync(ctx, src, Table{Name: "ad_accounts"}, &accounts); err != nil {
			t.Fatal(err)
		}
		if _, err := k.Sync(ctx, src, Table{Name: "ad_sets"}, &sets); err != nil {
			t.Fatal(err)
		}
		if accounts.rows[0]["balance"] != 123.45 || accounts.rows[1]["balance"] != 12345.0 || accounts.rows[0]["min_daily_budget"] != nil ||
			accounts.rows[0]["min_campaign_group_spend_cap"] != 100.0 || accounts.rows[1]["min_campaign_group_spend_cap"] != 10000.0 {
			t.Errorf("accounts = %v", accounts.rows)
		}
		if sets.rows[0]["daily_spend_cap"] != 50.0 || sets.rows[1]["daily_spend_cap"] != 5000.0 || fmt.Sprint(sets.rows[0]["issues_info"]) != fmt.Sprint(issues) {
			t.Errorf("ad sets = %v", sets.rows)
		}
	})
	t.Run("lists each account's campaigns, archived ones too, page by page", func(t *testing.T) {
		var sink rowSink
		if _, err := k.Sync(ctx, src, Table{Name: "campaigns"}, &sink); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, row := range sink.rows {
			ids = append(ids, row["campaign_id"].(string))
		}
		if !slices.Equal(ids, []string{"c1", "c2", "c3", "c4"}) || sink.rows[0]["daily_budget"] != 50.0 ||
			sink.rows[2]["daily_budget"] != nil || sink.rows[1]["effective_status"] != "ARCHIVED" ||
			sink.rows[0]["is_budget_schedule_enabled"] != false || sink.rows[1]["is_budget_schedule_enabled"] != nil {
			t.Fatalf("rows = %v", sink.rows)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		var listed []string
		for _, call := range f.calls {
			if strings.HasPrefix(call, "GET /act_1/campaigns?") {
				q, _ := url.ParseQuery(strings.SplitN(call, "?", 2)[1])
				if !slices.Contains(strings.Split(q.Get("fields"), ","), "is_budget_schedule_enabled") {
					t.Fatal("campaign projection was not requested")
				}
				listed = append(listed, q.Get("after")+"|"+q.Get("effective_status"))
			}
		}
		if !slices.Equal(listed, []string{`|["ACTIVE","PAUSED","ARCHIVED","IN_PROCESS","WITH_ISSUES"]`, `2|["ACTIVE","PAUSED","ARCHIVED","IN_PROCESS","WITH_ISSUES"]`}) {
			t.Fatalf("listed = %v", listed)
		}
	})
	t.Run("reads each ad's creative once with its ads, by itself only when it comes back as its id, leaving out one Meta no longer has", func(t *testing.T) {
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		var sink rowSink
		if _, err := k.Sync(ctx, src, Table{Name: "ad_creatives"}, &sink); err != nil {
			t.Fatal(err)
		}
		if len(sink.rows) != 3 || sink.rows[0]["creative_id"] != "cr1" || sink.rows[0]["body"] != "Shop now" ||
			sink.rows[0]["title"] != nil || sink.rows[1]["creative_id"] != "cr3" || sink.rows[1]["name"] != "Launch" ||
			sink.rows[0]["image_hash"] != "synthetic-hash" || sink.rows[0]["product_set_id"] != "1001" || sink.rows[1]["image_hash"] != nil || sink.rows[1]["product_set_id"] != nil ||
			sink.rows[2]["creative_id"] != "cr5" || sink.rows[2]["name"] != "Solo" {
			t.Fatalf("rows = %v", sink.rows)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		creative := metaAdsObjectOf("ad_creatives").query(1).Get("fields")
		var reads []string
		for _, call := range f.calls {
			path, query, _ := strings.Cut(call, "?")
			q, _ := url.ParseQuery(query)
			switch {
			case path == "GET /act_1/ads" || path == "GET /act_2/ads":
				if q.Get("fields") != "creative{"+creative+"}" || q.Get("limit") != "50" ||
					q.Get("effective_status") != metaAdsObjectOf("ads").query(0).Get("effective_status") {
					t.Fatalf("listed %s", call)
				}
				reads = append(reads, path+"@"+q.Get("after"))
			case path == "GET /" || strings.HasPrefix(path, "GET /cr"):
				if path != "GET /" && q.Get("fields") != creative && path != "GET /cr2" {
					t.Fatalf("read %s", call)
				}
				reads = append(reads, path)
			}
		}
		if !slices.Equal(reads, []string{"GET /act_1/ads@", "GET /cr2", "GET /cr2", "GET /act_1/ads@2", "GET /act_1/ads@4", "GET /cr5", "GET /act_2/ads@"}) {
			t.Fatalf("reads = %v", reads)
		}
	})
	t.Run("reads a page Meta refuses to expand again by its creatives' ids, each creative by itself", func(t *testing.T) {
		f.mu.Lock()
		f.calls, f.refuseGone = nil, true
		f.mu.Unlock()
		t.Cleanup(func() { f.mu.Lock(); f.refuseGone = false; f.mu.Unlock() })
		var sink rowSink
		if _, err := k.Sync(ctx, src, Table{Name: "ad_creatives"}, &sink); err != nil {
			t.Fatal(err)
		}
		if len(sink.rows) != 3 || sink.rows[0]["creative_id"] != "cr1" || sink.rows[0]["body"] != "Shop now" ||
			sink.rows[1]["creative_id"] != "cr3" || sink.rows[2]["creative_id"] != "cr5" {
			t.Fatalf("rows = %v", sink.rows)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		var reads []string
		for _, call := range f.calls {
			path, query, _ := strings.Cut(call, "?")
			q, _ := url.ParseQuery(query)
			switch {
			case path == "GET /act_1/ads" || path == "GET /act_2/ads":
				what := q.Get("fields")
				switch {
				case strings.Contains(what, ",template_url,"):
					what = "whole"
				case strings.HasSuffix(what, ",asset_feed_spec}"):
					what = "before"
				}
				reads = append(reads, path+"@"+q.Get("after")+" "+what)
			case strings.HasPrefix(path, "GET /cr"):
				reads = append(reads, path)
			}
		}
		if !slices.Equal(reads, []string{"GET /act_1/ads@ whole", "GET /act_1/ads@ before", "GET /act_1/ads@ creative{id}", "GET /cr1", "GET /cr2", "GET /cr2",
			"GET /act_1/ads@2 whole", "GET /act_1/ads@4 whole", "GET /cr5", "GET /act_2/ads@ whole"}) {
			t.Fatalf("reads = %v", reads)
		}
	})
	t.Run("a page Meta refuses for another reason fails the table without a read by ids", func(t *testing.T) {
		f.mu.Lock()
		f.calls = nil
		f.replies["GET /act_1/ads"] = slices.Repeat([]metaReply{{status: 400, body: metaError(200, 0, "Permissions error")}}, 2)
		f.mu.Unlock()
		_, err := k.Sync(ctx, src, Table{Name: "ad_creatives"}, &rowSink{})
		if !strings.HasPrefix(metaRefusal(err), "the system user can't read the ad creatives of ad account act_1") {
			t.Fatalf("err = %v", err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if n := len(slices.DeleteFunc(slices.Clone(f.calls), func(c string) bool { return !strings.HasPrefix(c, "GET /act_1/ads?") })); n != 2 {
			t.Fatalf("calls = %v", f.calls)
		}
	})
	t.Run("a page refused again by its ids fails the table", func(t *testing.T) {
		f.mu.Lock()
		f.replies["GET /act_1/ads"] = []metaReply{{status: 400, body: metaError(100, 33, "Object does not exist")},
			{status: 400, body: metaError(100, 33, "Object does not exist")}, {status: 400, body: metaError(100, 0, "Invalid parameter")}}
		f.mu.Unlock()
		_, err := k.Sync(ctx, src, Table{Name: "ad_creatives"}, &rowSink{})
		if metaRefusal(err) != "Meta refused reading the ad creatives of ad account act_1: Invalid parameter" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a creative read by itself that fails otherwise fails the table", func(t *testing.T) {
		f.mu.Lock()
		f.replies["GET /cr2"] = slices.Repeat([]metaReply{{status: 400, body: metaError(100, 0, "Invalid parameter")}}, 2)
		f.mu.Unlock()
		_, err := k.Sync(ctx, src, Table{Name: "ad_creatives"}, &rowSink{})
		if metaRefusal(err) != "Meta refused reading the ad creatives of ad account act_1: Invalid parameter" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("writes the accounts with their business", func(t *testing.T) {
		var sink rowSink
		if _, err := k.Sync(ctx, src, Table{Name: "ad_accounts"}, &sink); err != nil {
			t.Fatal(err)
		}
		if len(sink.rows) != 2 || sink.rows[0]["business_id"] != "77" || sink.rows[1]["business_id"] != nil ||
			sink.rows[0]["timezone_offset_hours_utc"] != 13.0 || sink.rows[0]["amount_spent"] != 1234.56 {
			t.Fatalf("rows = %v", sink.rows)
		}
	})
	t.Run("a listing that fails part way fails the table", func(t *testing.T) {
		f.mu.Lock()
		f.replies["GET /act_1/campaigns"] = []metaReply{{status: 200, body: `{"data":[{"id":"c1"}],"paging":{"cursors":{"after":"1"},"next":"https://x"}}`},
			{status: 400, body: metaError(100, 0, "Invalid parameter")}, {status: 400, body: metaError(100, 0, "Invalid parameter")}}
		f.mu.Unlock()
		_, err := k.Sync(ctx, src, Table{Name: "campaigns"}, &rowSink{})
		if metaRefusal(err) != "Meta refused reading the campaigns of ad account act_1: Invalid parameter" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a page naming a next page without a new cursor fails", func(t *testing.T) {
		f.mu.Lock()
		f.replies["GET /act_1/campaigns"] = []metaReply{{status: 200, body: `{"data":[{"id":"c1"}],"paging":{"cursors":{},"next":"https://x"}}`}}
		f.mu.Unlock()
		if _, err := k.Sync(ctx, src, Table{Name: "campaigns"}, &rowSink{}); err == nil || !strings.Contains(err.Error(), "no new cursor") {
			t.Fatalf("err = %v", err)
		}
	})
	if _, err := k.Sync(ctx, src, Table{Name: "pixels"}, &rowSink{}); metaRefusal(err) != `Meta Ads has no table "pixels"` {
		t.Fatalf("unknown table: %v", err)
	}
}

// metaInsight is an insights row of Meta's for account 1's ad a1.
func metaInsight(date, breakdown string, extra map[string]any) map[string]any {
	row := map[string]any{"account_id": "1", "campaign_id": "c1", "adset_id": "s1", "ad_id": "a1", "date_start": date, "date_stop": date,
		"breakdown": breakdown, "impressions": "1"}
	for k, v := range extra {
		row[k] = v
	}
	return row
}

// Every breakdown carries each action metric by attribution window, as the
// product report does; a window Meta left out stays null.
func TestMetaAdsBreakdownWindows(t *testing.T) {
	ctx := context.Background()
	actions := []any{map[string]any{"action_type": "omni_purchase", "value": "4", "7d_click": "3"}}
	values := []any{map[string]any{"action_type": "omni_purchase", "value": "80", "7d_click": "60"}}
	for name, breakdowns := range map[string]map[string]any{
		"ad_insights_age_gender_daily": {"age": "25-34", "gender": "female"},
		"ad_insights_country_daily":    {"country": "DE"},
		"ad_insights_placement_daily":  {"publisher_platform": "facebook", "platform_position": "feed"},
		"ad_insights_region_daily":     {"region": "Bavaria"},
	} {
		t.Run(name, func(t *testing.T) {
			metaClock(t)
			f := newMetaFake(t)
			f.accounts = f.accounts[:1]
			report, _ := metaAdsReportOf(name)
			row := metaInsight("2026-12-01", strings.Join(report.breakdowns, ","), map[string]any{"actions": actions, "action_values": values})
			maps.Copy(row, breakdowns)
			f.insights = []map[string]any{row}
			var sink rowSink
			_, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-11-01","breakdowns":["region"]}`), Table{Name: name}, &sink)
			if err != nil || len(sink.rows) != 1 {
				t.Fatalf("rows %v, err %v", sink.rows, err)
			}
			got := sink.rows[0]
			for column, want := range map[string]any{"purchases": 4.0, "purchases_7d_click": 3.0, "purchase_value": 80.0,
				"purchase_value_7d_click": 60.0, "purchases_1d_view": nil, "purchase_value_28d_click": nil} {
				if v, ok := got[column]; !ok || v != want {
					t.Errorf("%s = %v (present %v), want %v", column, v, ok, want)
				}
			}
			var declared []string
			for _, c := range report.columns() {
				declared = append(declared, c.Name)
			}
			slices.Sort(declared)
			if written := slices.Sorted(maps.Keys(got)); !slices.Equal(written, declared) {
				t.Errorf("row writes %v, the table declares %v", written, declared)
			}
		})
	}
}

func TestMetaAdsSyncReports(t *testing.T) {
	ctx := context.Background()
	actions := []any{
		map[string]any{"action_type": "omni_purchase", "value": "3", "1d_click": "2", "7d_click": "3", "28d_click": "4", "1d_view": "1"},
		map[string]any{"action_type": "landing_page_view", "value": "40"},
		map[string]any{"action_type": "omni_add_to_cart", "value": "9"}}
	values := []any{map[string]any{"action_type": "omni_purchase", "value": "120.50", "7d_click": "100"}}

	t.Run("reads every day from the first whole month Meta serves and keeps the months before it", func(t *testing.T) {
		metaClock(t)
		metaAdsChunkDays = 400
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		f.insights = []map[string]any{
			metaInsight("2023-12-01", "", map[string]any{"impressions": "1000", "reach": "800", "frequency": "1.25", "spend": "12.34",
				"quality_ranking": "ABOVE_AVERAGE", "unique_clicks": "7", "social_spend": "1.5",
				"account_currency": "EUR", "ad_name": "Hero", "adset_name": "Women", "campaign_name": "Spring", "attribution_setting": "7d_click_1d_view",
				"actions": actions, "action_values": values, "outbound_clicks": []any{map[string]any{"action_type": "outbound_click", "value": "17"}},
				"video_p25_watched_actions": []any{map[string]any{"action_type": "video_view", "value": "5"}}}),
			metaInsight("2026-12-14", "", map[string]any{"impressions": "10", "spend": "0"}),
		}
		var sink rowSink
		if _, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2023-09-15"}`), Table{Name: "ad_insights_daily"}, &sink); err != nil {
			t.Fatal(err)
		}
		if got := f.reports(""); !slices.Equal(got, []string{"1 2023-12-01..2025-01-03", "1 2025-01-04..2026-02-07", "1 2026-02-08..2026-12-14"}) {
			t.Fatalf("reports = %v", got)
		}
		if !slices.Equal(sink.kept, []string{"account_month=1:2023-09", "account_month=1:2023-10", "account_month=1:2023-11"}) {
			t.Fatalf("kept = %v", sink.kept)
		}
		row := sink.rows[0]
		want := map[string]any{"account_id": "1", "account_month": "1:2023-12", "date": "2023-12-01", "ad_id": "a1", "ad_set_id": "s1",
			"campaign_id": "c1", "ad_name": "Hero", "ad_set_name": "Women", "campaign_name": "Spring", "account_currency": "EUR",
			"impressions": 1000.0, "reach": 800.0, "frequency": 1.25, "spend": 12.34, "purchases": 3.0, "purchase_value": 120.5,
			"add_to_cart": 9.0, "landing_page_views": 40.0, "initiate_checkout": nil, "outbound_clicks": 17.0, "video_p25_watched": 5.0,
			"quality_ranking": "ABOVE_AVERAGE", "conversion_rate_ranking": nil, "unique_clicks": 7.0, "social_spend": 1.5,
			"video_p50_watched": nil, "attribution_setting": "7d_click_1d_view", "objective": nil, "clicks": nil}
		for column, v := range want {
			if row[column] != v {
				t.Errorf("%s = %v, want %v", column, row[column], v)
			}
		}
		var columns []string
		for _, c := range (metaAdsReport{name: "ad_insights_daily"}).columns() {
			columns = append(columns, c.Name)
		}
		if len(row) != len(columns) || len(sink.rows) != 2 {
			t.Fatalf("row has %d columns, the table %d (%v); %d rows", len(row), len(columns), columns, len(sink.rows))
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		form := f.runs[0].form
		var filter []struct {
			Field, Operator string
			Value           []string
		}
		_ = json.Unmarshal([]byte(form.Get("filtering")), &filter)
		if len(filter) != 1 || filter[0].Field != "ad.effective_status" || filter[0].Operator != "IN" ||
			!slices.Contains(filter[0].Value, "DELETED") || !slices.Contains(filter[0].Value, "ARCHIVED") || len(filter[0].Value) != 12 {
			t.Fatalf("filtering = %s", form.Get("filtering"))
		}
		if form.Get("level") != "ad" || form.Get("time_increment") != "1" || form.Get("breakdowns") != "" ||
			form.Get("action_attribution_windows") != `["1d_click","7d_click","28d_click","1d_view"]` || form.Has("use_unified_attribution_setting") ||
			!strings.Contains(form.Get("fields"), "video_p100_watched_actions") {
			t.Fatalf("form = %v", form)
		}
	})
	t.Run("asks for hours no earlier than Meta serves them and keeps the months before", func(t *testing.T) {
		const hour = "hourly_stats_aggregated_by_advertiser_time_zone"
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		f.insights = []map[string]any{metaInsight("2026-12-13", hour, map[string]any{hour: "09:00:00 - 09:59:59"})}
		// Meta answers a report of hours that starts over 13 months ago with
		// no row at all, its recent days' included.
		f.status = func(run *metaRun) (string, int, int) {
			var span struct{ Since string }
			_ = json.Unmarshal([]byte(run.form.Get("time_range")), &span)
			if span.Since < "2025-11-14" {
				f.insights = nil
			}
			return "Job Completed", 0, 0
		}
		k, src := f.serve(), metaSource(`{"history_start":"2025-09-15","breakdowns":["hourly"]}`)
		var sink rowSink
		if _, err := k.Sync(ctx, src, Table{Name: "ad_insights_hourly"}, &sink); err != nil {
			t.Fatal(err)
		}
		if got := f.reports(hour); len(got) != 5 || !strings.HasPrefix(got[0], "1 2025-12-01..") || len(sink.rows) != 1 {
			t.Fatalf("reports %v, rows %v", got, sink.rows)
		}
		if !slices.Equal(sink.kept, []string{"account_month=1:2025-09", "account_month=1:2025-10", "account_month=1:2025-11"}) {
			t.Fatalf("kept = %v", sink.kept)
		}
		d, err := k.Discover(ctx, src)
		if err != nil || !slices.Equal(d.Warnings, []string{"Meta serves insights by hour of day only from 2025-12-01 on, so ad_insights_hourly " +
			"never reads the days before it; each day Foundry reads stays once Meta no longer serves it"}) {
			t.Fatalf("warnings %q, err %v", d.Warnings, err)
		}
	})
	t.Run("keeps nothing while the history start is served", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		var sink rowSink
		if _, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-11-02"}`), Table{Name: "ad_insights_country_daily"}, &sink); err != nil {
			t.Fatal(err)
		}
		if sink.kept != nil || !slices.Equal(f.reports("country"), []string{"1 2026-11-02..2026-12-14", "2 2026-11-02..2026-12-14"}) {
			t.Fatalf("kept %v, reports %v", sink.kept, f.reports("country"))
		}
	})
	t.Run("writes a breakdown's rows without reach", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.insights = []map[string]any{
			metaInsight("2026-12-01", "age,gender", map[string]any{"age": "25-34", "gender": "female", "impressions": "7", "reach": "5", "actions": actions}),
			metaInsight("2026-12-01", "age,gender", map[string]any{"age": "25-34", "gender": "male", "impressions": "3"}),
			metaInsight("2026-12-01", "", map[string]any{"impressions": "10"})}
		var sink rowSink
		if _, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-11-01"}`), Table{Name: "ad_insights_age_gender_daily"}, &sink); err != nil {
			t.Fatal(err)
		}
		if len(sink.rows) != 2 || sink.rows[0]["gender"] != "female" || sink.rows[0]["purchases"] != 3.0 || sink.rows[0]["impressions"] != 7.0 {
			t.Fatalf("rows = %v", sink.rows)
		}
		if _, ok := sink.rows[0]["reach"]; ok {
			t.Fatalf("a breakdown row has reach: %v", sink.rows[0])
		}
	})
	t.Run("writes a row per action type", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		f.insights = []map[string]any{metaInsight("2026-12-01", "", map[string]any{"actions": actions, "action_values": values}),
			metaInsight("2026-12-02", "", map[string]any{})}
		var sink rowSink
		if _, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-11-01"}`), Table{Name: "ad_actions_daily"}, &sink); err != nil {
			t.Fatal(err)
		}
		var types []string
		for _, row := range sink.rows {
			types = append(types, row["action_type"].(string))
		}
		purchase := sink.rows[2]
		if !slices.Equal(types, []string{"landing_page_view", "omni_add_to_cart", "omni_purchase"}) || purchase["count"] != 3.0 ||
			purchase["value"] != 120.5 || purchase["count_28d_click"] != 4.0 || purchase["value_7d_click"] != 100.0 ||
			purchase["value_1d_view"] != nil || purchase["account_month"] != "1:2026-12" || len(purchase) != len((metaAdsReport{actions: true}).columns()) {
			t.Fatalf("rows = %v", sink.rows)
		}
	})
	t.Run("splits a report Meta finds too large and starts a failed one again once", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		tooLarge := 0
		f.start = func(form url.Values) (int, string) {
			if strings.Contains(form.Get("time_range"), `"since":"2026-11-01","until":"2026-12-14"`) && tooLarge == 0 {
				tooLarge++
				return http.StatusBadRequest, metaError(-3, 1504045, "Please reduce the amount of data you're asking for")
			}
			return 0, ""
		}
		failed := map[string]bool{}
		f.status = func(run *metaRun) (string, int, int) {
			if span := run.form.Get("time_range"); strings.Contains(span, `"since":"2026-11-23"`) && !failed[span] {
				failed[span] = true
				return "Job Failed", 2, 1504043
			}
			return "Job Completed", 0, 0
		}
		f.insights = []map[string]any{metaInsight("2026-11-05", "", nil), metaInsight("2026-12-10", "", nil)}
		var sink rowSink
		if _, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-11-01"}`), Table{Name: "ad_insights_daily"}, &sink); err != nil {
			t.Fatal(err)
		}
		if got := f.reports(""); !slices.Equal(got, []string{"1 2026-11-01..2026-11-22", "1 2026-11-23..2026-12-14", "1 2026-11-23..2026-12-14"}) || len(sink.rows) != 2 {
			t.Fatalf("reports %v, rows %v", got, sink.rows)
		}
	})
	span := func(run *metaRun) (since, until string, days int) {
		var s struct{ Since, Until string }
		_ = json.Unmarshal([]byte(run.form.Get("time_range")), &s)
		from, _ := time.Parse(time.DateOnly, s.Since)
		to, _ := time.Parse(time.DateOnly, s.Until)
		return s.Since, s.Until, int(to.Sub(from).Hours()/24) + 1
	}
	for _, c := range []struct {
		name  string
		state string // a report of over 7 days, with code as Meta's only word of why
		code  int
		want  []string
	}{
		{"halves a report Meta fails to build twice", "Job Failed", 1, []string{"1 2026-12-01..2026-12-14", "1 2026-12-01..2026-12-14",
			"1 2026-12-01..2026-12-07", "1 2026-12-08..2026-12-14"}},
		{"halves a report Meta doesn't finish, without waiting for it again", "Job Running", 0, []string{"1 2026-12-01..2026-12-14",
			"1 2026-12-01..2026-12-07", "1 2026-12-08..2026-12-14"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			metaClock(t)
			saved := metaAdsReportWait
			metaAdsReportWait = 50 * time.Millisecond
			t.Cleanup(func() { metaAdsReportWait = saved })
			f := newMetaFake(t)
			f.accounts = f.accounts[:1]
			f.status = func(run *metaRun) (string, int, int) {
				if _, _, days := span(run); days > 7 {
					return c.state, c.code, 0
				}
				return "Job Completed", 0, 0
			}
			f.insights = []map[string]any{metaInsight("2026-12-01", "", nil), metaInsight("2026-12-07", "", nil), metaInsight("2026-12-08", "", nil)}
			var sink rowSink
			if _, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-01"}`), Table{Name: "ad_insights_daily"}, &sink); err != nil || len(sink.rows) != 3 {
				t.Fatalf("rows %v, err %v", sink.rows, err)
			}
			if got := f.reports(""); !slices.Equal(got, c.want) {
				t.Fatalf("reports %v", got)
			}
		})
	}
	t.Run("refuses a day Meta fails to build twice", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.status = func(run *metaRun) (string, int, int) {
			if since, until, _ := span(run); since <= "2026-12-05" && until >= "2026-12-05" {
				return "Job Failed", 1, 0
			}
			return "Job Completed", 0, 0
		}
		_, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-01"}`), Table{Name: "ad_insights_daily"}, &rowSink{})
		got := f.reports("")
		if metaRefusal(err) != "Meta could not build the report of ad_insights_daily of ad account act_1, 2026-12-05 to 2026-12-05: the report failed" ||
			!slices.Equal(got[len(got)-2:], []string{"1 2026-12-05..2026-12-05", "1 2026-12-05..2026-12-05"}) {
			t.Fatalf("err = %v, reports %v", err, got)
		}
	})
	t.Run("never halves a report Meta refuses", func(t *testing.T) {
		metaClock(t)
		for _, code := range []int{100, 200, 12} {
			f := newMetaFake(t)
			f.status = func(*metaRun) (string, int, int) { return "Job Failed", code, 0 }
			_, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-01"}`), Table{Name: "ad_insights_daily"}, &rowSink{})
			if err == nil || len(f.reports("")) != 2 {
				t.Fatalf("%d: err = %v, reports %v", code, err, f.reports(""))
			}
		}
	})
	t.Run("an outage isn't halved", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		starts := 0
		f.start = func(url.Values) (int, string) {
			starts++
			return http.StatusServiceUnavailable, metaError(2, 0, "service temporarily unavailable")
		}
		_, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-01"}`), Table{Name: "ad_insights_daily"}, &rowSink{})
		if err == nil || starts != 2*(maxRetries+1) {
			t.Fatalf("err = %v after %d starts", err, starts)
		}
	})
	t.Run("says while it waits for a report", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		var waits []bool
		noted := WithReportWait(ctx, func(waiting bool) { waits = append(waits, waiting) })
		_, err := f.serve().Sync(noted, metaSource(`{"history_start":"2026-12-01"}`), Table{Name: "ad_insights_daily"}, &rowSink{})
		if err != nil || !slices.Equal(waits, []bool{true, false}) {
			t.Fatalf("err = %v, waits %v", err, waits)
		}
	})
	t.Run("starts an expired report again", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		f.status = func(run *metaRun) (string, int, int) {
			if len(f.runs) == 1 {
				return "Job Skipped", 0, 0
			}
			return "Job Completed", 0, 0
		}
		if _, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-01"}`), Table{Name: "ad_insights_daily"}, &rowSink{}); err != nil || len(f.reports("")) != 2 {
			t.Fatalf("err = %v, reports %v", err, f.reports(""))
		}
	})
	t.Run("fails on a day outside the report's", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.insights = []map[string]any{metaInsight("2026-12-01", "", nil)}
		f.replies["GET /9001/insights"] = []metaReply{{status: 200, body: `{"data":[{"account_id":"1","ad_id":"a1","date_start":"2026-11-30"}]}`}}
		_, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-01"}`), Table{Name: "ad_insights_daily"}, &rowSink{})
		if err == nil || !strings.Contains(err.Error(), "a row of 2026-11-30 is outside the days asked for, 2026-12-01 to 2026-12-14") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("fails on a row without its ad", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.replies["GET /9001/insights"] = []metaReply{{status: 200, body: `{"data":[{"account_id":"1","date_start":"2026-12-02"}]}`}}
		_, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-01"}`), Table{Name: "ad_insights_daily"}, &rowSink{})
		if err == nil || !strings.Contains(err.Error(), "a row has no day, account or ad") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestMetaAdsRetries(t *testing.T) {
	ctx := context.Background()
	src := metaSource(`{"history_start":"2026-12-01"}`)
	t.Run("waits out a throttle as long as Meta asks, and a passing error", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		k := f.serve()
		waits := recordWaits(t)
		f.replies["GET /me/adaccounts"] = []metaReply{
			{status: 400, body: metaError(80004, 2446079, "There have been too many calls to this ad-account"),
				header: map[string]string{"X-Business-Use-Case-Usage": `{"77":[{"type":"ads_management","call_count":100,"total_cputime":10,"total_time":10,"estimated_time_to_regain_access":1}]}`}},
			{status: 400, body: metaError(17, 0, "User request limit reached")},
			{status: 500, body: metaError(2, 0, "An unexpected error has occurred. Please retry your request later.")},
			{status: 502, body: `<html>bad gateway</html>`}}
		var sink rowSink
		if _, err := k.Sync(ctx, src, Table{Name: "ad_accounts"}, &sink); err != nil || len(sink.rows) != 2 {
			t.Fatalf("err = %v, rows %v", err, sink.rows)
		}
		if !slices.Equal(*waits, []string{"60", "60", "", ""}) {
			t.Fatalf("waits = %q", *waits)
		}
	})
	t.Run("refuses a throttle longer than a retry sleeps, saying when it lifts", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		k := f.serve()
		waits := recordWaits(t)
		f.replies["GET /me/adaccounts"] = []metaReply{{status: 400, body: metaError(80004, 2446079, "too many calls"),
			header: map[string]string{"X-Business-Use-Case-Usage": `{"77":[{"type":"ads_management","call_count":100,"estimated_time_to_regain_access":10}]}`}}}
		_, err := k.Sync(ctx, src, Table{Name: "ad_accounts"}, &rowSink{})
		if metaRefusal(err) != "Meta is rate limiting this app's reads of the ad account; Helix will retry" || len(*waits) != 0 {
			t.Fatalf("err = %v, waits %v", err, *waits)
		}
		liftsIn(t, err, 10*time.Minute)
	})
	t.Run("a test doesn't wait a minute", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.replies["GET /me"] = []metaReply{{status: 400, body: metaError(4, 1504022, "Application request limit reached")}}
		_, err := f.serve().Discover(Interactive(ctx), src)
		liftsIn(t, err, time.Minute)
	})
	t.Run("asks for a page Meta finds too heavy again, half as long", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		f.objects["1/ads"] = []map[string]any{{"id": "a1", "account_id": "1"}, {"id": "a2", "account_id": "1"}, {"id": "a3", "account_id": "1"}}
		k := f.serve()
		heavy := metaReply{status: 500, body: metaError(1, 0, "Please reduce the amount of data you're asking for, then retry your request")}
		f.replies["GET /act_1/ads"] = slices.Repeat([]metaReply{heavy}, 2*(maxRetries+1))
		var sink rowSink
		if _, err := k.Sync(ctx, src, Table{Name: "ads"}, &sink); err != nil || len(sink.rows) != 3 {
			t.Fatalf("err = %v, rows %v", err, sink.rows)
		}
		var limits []string
		for _, call := range f.calls {
			if path, query, _ := strings.Cut(call, "?"); path == "GET /act_1/ads" {
				q, _ := url.ParseQuery(query)
				limits = append(limits, q.Get("limit")+"@"+q.Get("after"))
			}
		}
		if got := slices.Compact(limits); !slices.Equal(got, []string{"500@", "250@", "125@", "125@2"}) {
			t.Fatalf("pages = %q", got)
		}
		f.replies["GET /act_1/ads"] = slices.Repeat([]metaReply{heavy}, 100)
		if _, err := k.Sync(ctx, src, Table{Name: "ads"}, &rowSink{}); err == nil {
			t.Fatal("a page Meta never answers was read")
		}
	})
	t.Run("a rejected token pauses the sync", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.replies["POST /act_1/insights"] = []metaReply{{status: 400, body: metaError(190, 460, "The session has been invalidated because the user changed their password")}}
		_, err := f.serve().Sync(ctx, src, Table{Name: "ad_insights_daily"}, &rowSink{})
		var auth *AuthError
		if !errors.As(err, &auth) || strings.Contains(err.Error(), metaTestToken) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("an unreachable Meta is refused", func(t *testing.T) {
		metaClock(t)
		k := kindOf(t, NewCatalog(Endpoints{Meta: "http://127.0.0.1:1"}, Guard{}, S3Options{}, EventsOptions{}), "meta_ads")
		_, err := k.Sync(ctx, src, Table{Name: "ad_accounts"}, &rowSink{})
		if metaRefusal(err) != "could not reach Meta; try again" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("slows down as the app's limits fill", func(t *testing.T) {
		if metaAdsPaceOf(10) != metaAdsPace || metaAdsPaceOf(75) != metaAdsPace/2 || metaAdsPaceOf(95) != metaAdsPace/8 {
			t.Fatal("pace")
		}
		c := (&metaAdsKind{}).client(Source{})
		h := http.Header{"X-Fb-Ads-Insights-Throttle": {`{"app_id_util_pct":20,"acc_id_util_pct":91,"ads_api_access_tier":"standard_access"}`}}
		if c.observe(h) != 0 || c.pace.Limit() != metaAdsPace/8 || c.tier != "standard_access" {
			t.Fatalf("limit %v tier %q", c.pace.Limit(), c.tier)
		}
		if c.observe(http.Header{}); c.pace.Limit() != metaAdsPace {
			t.Fatalf("limit %v", c.pace.Limit())
		}
	})
}

// metaProduct is a catalog product insights row of Meta's for account 1's
// ad: product names the product, "" for a row Meta ties to none.
func metaProduct(date, ad, product string, extra map[string]any) map[string]any {
	row := metaInsight(date, "product_id", extra)
	row["ad_id"] = ad
	if product != "" {
		row["product_id"] = product
	}
	return row
}

// TestMetaAdsProductInsights: catalog product insights are a connector's
// choice, read one day a report for this month and the one before, each
// product of an ad's day a row as Meta writes it, paged whole, and a day
// Meta may have capped fails the read.
func TestMetaAdsProductInsights(t *testing.T) {
	ctx := context.Background()
	on := `{"history_start":"2024-12-14","product_insights":true}`
	t.Run("are listed only when chosen, and a test asks Meta for a day of them", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		k := f.serve()
		d, err := k.Discover(ctx, metaSource(`{"history_start":"2024-12-14"}`))
		if err != nil || slices.Contains(tableNames(d), "ad_insights_product_daily") {
			t.Fatalf("without the choice: %v, %v", tableNames(d), err)
		}
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		d, err = k.Discover(ctx, metaSource(on))
		if err != nil {
			t.Fatal(err)
		}
		products := findTable(t, d, "ad_insights_product_daily")
		var columns []string
		for _, c := range products.Columns {
			columns = append(columns, c.Name)
		}
		for _, want := range []string{"product_id", "attribution_setting", "account_currency", "spend", "purchases", "purchase_value",
			"purchases_1d_click", "purchases_28d_click", "purchase_value_1d_view", "add_to_cart_7d_click", "account_month"} {
			if !slices.Contains(columns, want) {
				t.Errorf("no column %s in %v", want, columns)
			}
		}
		if slices.Contains(columns, "reach") || slices.Contains(columns, "ad_name") || strings.Join(products.PrimaryKey, ",") != "ad_id,date,product_id" || !products.Dense {
			t.Fatalf("columns %v, key %v", columns, products.PrimaryKey)
		}
		for _, fk := range products.ForeignKeys {
			if fk.Column == "product_id" {
				t.Fatalf("product_id joins %v", fk)
			}
		}
		if len(products.ForeignKeys) != 4 {
			t.Fatalf("foreign keys = %v", products.ForeignKeys)
		}
		f.mu.Lock()
		var probes []url.Values
		for _, call := range f.calls {
			if path, query, _ := strings.Cut(call, "?"); path == "GET /act_1/insights" {
				q, _ := url.ParseQuery(query)
				probes = append(probes, q)
			}
		}
		f.calls = nil
		f.mu.Unlock()
		if len(probes) != 2 || probes[1].Get("breakdowns") != "product_id" || probes[1].Get("product_id_limit") != "1000" ||
			probes[1].Get("date_preset") != "yesterday" || probes[1].Get("limit") != "1" || probes[1].Get("level") != "ad" ||
			!strings.Contains(probes[1].Get("fields"), "attribution_setting") || probes[1].Has("time_range") {
			t.Fatalf("probes = %v", probes)
		}
		src := metaSource(on)
		src.ForSync = true
		if d, err := k.Discover(ctx, src); err != nil || !slices.Contains(tableNames(d), "ad_insights_product_daily") {
			t.Fatalf("for a sync: %v, %v", tableNames(d), err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if n := slices.IndexFunc(f.calls, func(c string) bool { return strings.Contains(c, "product_id") }); n >= 0 {
			t.Fatalf("a sync's discovery probed products: %s", f.calls[n])
		}
	})
	t.Run("a test refuses a product report Meta refuses, saying how to go on without it", func(t *testing.T) {
		for name, c := range map[string]struct {
			reply metaReply
			want  string
		}{
			"a parameter": {metaReply{status: 400, body: metaError(100, 0, "(#100) product_id_limit must be between 1 and 500")},
				"Meta refused reading the catalog product insights of ad account act_1: (#100) product_id_limit must be between 1 and 500; " +
					"turn off Catalog product insights to read the rest without them"},
			// The plain insights of the account passed: the account is
			// assigned, so this is no advice to assign it.
			"a permission": {metaReply{status: 403, body: metaError(10, 0, "(#10) Application does not have permission for this action")},
				"Meta refused reading the catalog product insights of ad account act_1: (#10) Application does not have permission for this action; " +
					"turn off Catalog product insights to read the rest without them"},
			"a rejected token": {metaReply{status: 400, body: metaError(190, 460, "Error validating access token")},
				"Meta rejected this access token (expired, revoked, or its system user was removed); generate a new one and enter it again"},
		} {
			t.Run(name, func(t *testing.T) {
				metaClock(t)
				f := newMetaFake(t)
				f.accounts = f.accounts[:1]
				f.replies["GET /act_1/insights"] = []metaReply{{status: 200, body: `{"data":[]}`}, c.reply}
				_, err := f.serve().Discover(ctx, metaSource(on))
				if metaRefusal(err) != c.want {
					t.Fatalf("err = %v", err)
				}
			})
		}
	})
	// Meta builds a synchronous answer whole before paging it, so a large
	// catalog's day may be too much to answer at once: it accepted the
	// breakdown and fields, and the sync's one-day reports build it.
	t.Run("a test passes a product report too large to answer at once", func(t *testing.T) {
		for name, reply := range map[string]metaReply{
			"too much data":     {status: 400, body: metaError(100, 1487534, "Please reduce the amount of data you're asking for, then retry your request")},
			"an unknown error":  {status: 500, body: metaError(1, 0, "Please reduce the amount of data you're asking for, then retry your request")},
			"too large a range": {status: 400, body: metaError(100, 1504018, "The request took too long and has been timed out")},
		} {
			t.Run(name, func(t *testing.T) {
				metaClock(t)
				f := newMetaFake(t)
				f.accounts = f.accounts[:1]
				queued := []metaReply{{status: 200, body: `{"data":[]}`}}
				// An unknown error is retried first, as any read's.
				for range maxRetries + 1 {
					queued = append(queued, reply)
				}
				f.replies["GET /act_1/insights"] = queued
				d, err := f.serve().Discover(ctx, metaSource(on))
				if err != nil || !slices.Contains(tableNames(d), "ad_insights_product_daily") {
					t.Fatalf("tables %v, err %v", tableNames(d), err)
				}
			})
		}
	})
	t.Run("reads one day a report from the month before today's and keeps the months before it", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		actions := []any{map[string]any{"action_type": "omni_purchase", "value": "2", "1d_click": "1", "7d_click": "2", "28d_click": "2", "1d_view": "1"}}
		values := []any{map[string]any{"action_type": "omni_purchase", "value": "59.90", "7d_click": "59.90", "1d_view": "29.95"}}
		// Two products of one ad and day, then a row Meta ties to no
		// product, across two pages; and an older day of each.
		f.insights = []map[string]any{
			metaProduct("2026-12-03", "a1", "4410001", map[string]any{"impressions": "300", "spend": "4.20", "account_currency": "EUR",
				"attribution_setting": "7d_click_1d_view", "actions": actions, "action_values": values}),
			metaProduct("2026-12-03", "a1", "4410002", map[string]any{"impressions": "120", "spend": "1.10"}),
			metaProduct("2026-12-03", "a1", "", map[string]any{"actions": actions}),
			metaProduct("2026-11-01", "a1", "4410001", nil),
		}
		var sink rowSink
		if _, err := f.serve().Sync(ctx, metaSource(on), Table{Name: "ad_insights_product_daily"}, &sink); err != nil {
			t.Fatal(err)
		}
		reports := f.reports("product_id")
		if len(reports) != 44 || reports[0] != "1 2026-11-01..2026-11-01" || reports[43] != "1 2026-12-14..2026-12-14" {
			t.Fatalf("%d reports: %v", len(reports), reports)
		}
		if len(sink.kept) != 23 || sink.kept[0] != "account_month=1:2024-12" || sink.kept[22] != "account_month=1:2026-10" {
			t.Fatalf("kept = %v", sink.kept)
		}
		var got []string
		for _, row := range sink.rows {
			got = append(got, fmt.Sprint(row["date"], " ", row["ad_id"], " ", row["product_id"]))
		}
		if !slices.Equal(got, []string{"2026-11-01 a1 4410001", "2026-12-03 a1 4410001", "2026-12-03 a1 4410002", "2026-12-03 a1 "}) {
			t.Fatalf("rows = %v", got)
		}
		row := sink.rows[1]
		want := map[string]any{"account_id": "1", "account_month": "1:2026-12", "ad_set_id": "s1", "campaign_id": "c1",
			"attribution_setting": "7d_click_1d_view", "account_currency": "EUR", "impressions": 300.0, "spend": 4.2,
			"purchases": 2.0, "purchases_1d_click": 1.0, "purchases_28d_click": 2.0, "purchase_value": 59.9,
			"purchase_value_1d_view": 29.95, "purchase_value_28d_click": nil, "add_to_cart_7d_click": nil}
		for column, v := range want {
			if row[column] != v {
				t.Errorf("%s = %v, want %v", column, row[column], v)
			}
		}
		if len(row) != len(products(t).columns()) {
			t.Fatalf("row has %d columns, the table %d", len(row), len(products(t).columns()))
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		form := f.runs[0].form
		if form.Get("breakdowns") != "product_id" || form.Get("product_id_limit") != "1000" || form.Get("level") != "ad" ||
			form.Get("time_increment") != "1" || form.Get("action_attribution_windows") != `["1d_click","7d_click","28d_click","1d_view"]` ||
			!strings.Contains(form.Get("fields"), "attribution_setting") || !strings.Contains(form.Get("filtering"), "DELETED") {
			t.Fatalf("form = %v", form)
		}
	})
	t.Run("never reads before the history start", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		var sink rowSink
		if _, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-12","product_insights":true}`), Table{Name: "ad_insights_product_daily"}, &sink); err != nil {
			t.Fatal(err)
		}
		if got := f.reports("product_id"); sink.kept != nil || !slices.Equal(got, []string{"1 2026-12-12..2026-12-12", "1 2026-12-13..2026-12-13",
			"1 2026-12-14..2026-12-14", "2 2026-12-12..2026-12-12", "2 2026-12-13..2026-12-13", "2 2026-12-14..2026-12-14"}) {
			t.Fatalf("kept %v, reports %v", sink.kept, got)
		}
	})
	t.Run("fails the table alone on a day where an ad reaches the most products Meta returns", func(t *testing.T) {
		metaClock(t)
		saved := metaAdsProductLimit
		metaAdsProductLimit = 3
		t.Cleanup(func() { metaAdsProductLimit = saved })
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		// a2 has two products and a row of none on 12-13: under the limit.
		f.insights = []map[string]any{metaProduct("2026-12-13", "a2", "p1", nil), metaProduct("2026-12-13", "a2", "p2", nil),
			metaProduct("2026-12-13", "a2", "", nil), metaProduct("2026-12-13", "a1", "p1", nil),
			metaProduct("2026-12-14", "a1", "p1", nil), metaProduct("2026-12-14", "a1", "p2", nil), metaProduct("2026-12-14", "a1", "p3", nil)}
		var sink rowSink
		_, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-13","product_insights":true}`), Table{Name: "ad_insights_product_daily"}, &sink)
		var limit *TableLimitError
		if !errors.As(err, &limit) || limit.Message != "table ad_insights_product_daily keeps what it held: Meta returned 3 catalog products for ad a1 "+
			"of ad account act_1 on 2026-12-14, the most it returns for one ad, so that day may be missing some; it is read again at the next "+
			"daily full read, or turn off Catalog product insights to stop reading it" {
			t.Fatalf("err = %v", err)
		}
		// Under the limit, a day reads whole: a2's three rows hold two products.
		metaAdsProductLimit = 4
		sink = rowSink{}
		if _, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-13","product_insights":true}`), Table{Name: "ad_insights_product_daily"}, &sink); err != nil ||
			len(sink.rows) != 7 {
			t.Fatalf("err %v, %d rows", err, len(sink.rows))
		}
	})
	t.Run("fails the table alone on a day Meta finds too large to build", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		f.start = func(form url.Values) (int, string) {
			if strings.Contains(form.Get("time_range"), "2026-12-14") {
				return http.StatusBadRequest, metaError(100, 1487534, "Please reduce the amount of data you're asking for, then retry your request")
			}
			return 0, ""
		}
		_, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-13","product_insights":true}`), Table{Name: "ad_insights_product_daily"}, &rowSink{})
		var limit *TableLimitError
		if !errors.As(err, &limit) || limit.Message != "table ad_insights_product_daily keeps what it held: Meta found ad account act_1's catalog "+
			"product insights of 2026-12-14 too large to build; it is read again at the next daily full read, or turn off Catalog product insights to stop reading it" {
			t.Fatalf("err = %v", err)
		}
		// The same answer to a report of the other tables is split, not a limit.
		f.mu.Lock()
		f.start = func(form url.Values) (int, string) {
			if form.Get("time_range") == `{"since":"2026-12-13","until":"2026-12-14"}` {
				return http.StatusBadRequest, metaError(100, 1487534, "Please reduce the amount of data you're asking for, then retry your request")
			}
			return 0, ""
		}
		f.runs = nil
		f.mu.Unlock()
		if _, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-13"}`), Table{Name: "ad_insights_daily"}, &rowSink{}); err != nil ||
			!slices.Equal(f.reports(""), []string{"1 2026-12-13..2026-12-13", "1 2026-12-14..2026-12-14"}) {
			t.Fatalf("err %v, reports %v", err, f.reports(""))
		}
	})
	t.Run("words a product report Meta refuses at a sync, saying how to go on without it", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		f.start = func(url.Values) (int, string) {
			return http.StatusBadRequest, metaError(100, 0, "(#100) breakdowns[0] must be one of the following values")
		}
		_, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-14","product_insights":true}`), Table{Name: "ad_insights_product_daily"}, &rowSink{})
		if metaRefusal(err) != "Meta refused reading the catalog product insights of ad account act_1: (#100) breakdowns[0] must be one of the following values; "+
			"turn off Catalog product insights to read the rest without them" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("fails a page that names a next page but no cursor to it", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		f.replies["GET /9001/insights"] = []metaReply{{status: 200, body: `{"data":[{"account_id":"1","ad_id":"a1","date_start":"2026-12-14","product_id":"p1"}],` +
			`"paging":{"cursors":{},"next":"https://graph.facebook.com/next"}}`}}
		_, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-12-14","product_insights":true}`), Table{Name: "ad_insights_product_daily"}, &rowSink{})
		if err == nil || !strings.Contains(err.Error(), "a page names a next page but no new cursor to it") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("retries a throttled report start", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		k := f.serve()
		waits := recordWaits(t)
		f.replies["POST /act_1/insights"] = []metaReply{{status: 400, body: metaError(80000, 2446079, "There have been too many calls from this ad-account")}}
		f.insights = []map[string]any{metaProduct("2026-12-14", "a1", "p1", nil)}
		var sink rowSink
		if _, err := k.Sync(ctx, metaSource(`{"history_start":"2026-12-14","product_insights":true}`), Table{Name: "ad_insights_product_daily"}, &sink); err != nil ||
			len(sink.rows) != 1 || !slices.Equal(*waits, []string{"60"}) {
			t.Fatalf("err %v, rows %v, waits %v", err, sink.rows, *waits)
		}
	})
}

// products is the catalog product insights report.
func products(t *testing.T) metaAdsReport {
	t.Helper()
	r, ok := metaAdsReportOf("ad_insights_product_daily")
	if !ok || !r.products {
		t.Fatal("no product report")
	}
	return r
}

func TestMetaAdsReportWait(t *testing.T) {
	metaClock(t)
	saved := metaAdsReportWait
	metaAdsReportWait = 0
	t.Cleanup(func() { metaAdsReportWait = saved })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"async_status":"Job Running","async_percent_completion":40}`))
	}))
	t.Cleanup(server.Close)
	k := &metaAdsKind{base: server.URL, http: server.Client()}
	day := metaTestNow.Truncate(24 * time.Hour)
	err := k.client(metaSource(`{}`)).await(context.Background(), "1", metaAdsReports[0], &metaAdsJob{from: day.AddDate(0, 0, -3), to: day, run: "7001"})
	if got, want := metaRefusal(err), "Meta did not finish the report of ad_insights_daily of ad account act_1, 2026-12-11 to 2026-12-14, within 0s "+
		"(Job Running, 40%); Helix will retry"; got != want {
		t.Fatalf("error = %q", got)
	}
}

func TestMetaAdsKeepsFullRead(t *testing.T) {
	cursor := func(history, account string, tables ...string) json.RawMessage {
		return encodeJSON(metaAdsCursor{Accounts: []string{account}, HistoryStart: history, Since: "2026-01-01", Tables: tables})
	}
	const daily, country = "ad_insights_daily", "ad_insights_country_daily"
	saved := cursor("2020-01-01", "1", daily)
	for name, c := range map[string]struct {
		fresh json.RawMessage
		want  bool
	}{
		"same":          {cursor("2020-01-01", "1", daily), true},
		"history start": {cursor("2021-01-01", "1", daily), false},
		"account":       {cursor("2020-01-01", "2", daily), false},
		"added table":   {cursor("2020-01-01", "1", daily, country), false},
	} {
		if got := (&metaAdsKind{}).KeepsFullRead(saved, c.fresh, daily); got != c.want {
			t.Errorf("%s: keeps = %v", name, got)
		}
	}
}
