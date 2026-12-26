package connector

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

// klaviyoGroupPages answers metric aggregates by month over groups
// messages, each with a count a month, in pages of the size asked for, as
// Klaviyo does: a next page's link holds a cursor (of its own form, never a
// number a request could make up) and the request that follows it names the
// cursor beside the same query. With hidden, a page never says there is
// another.
func klaviyoGroupPages(t *testing.T, f *klaviyoFake, groups int, hidden bool) {
	f.reports["/api/metric-aggregates"] = func(attributes map[string]any) any {
		filters := attributes["filter"].([]any)
		bound := func(i int, op string) time.Time {
			at, err := time.Parse("2006-01-02T15:04:05", strings.TrimSuffix(strings.TrimPrefix(filters[i].(string), op+"(datetime,"), ")"))
			if err != nil {
				t.Errorf("filter %v", filters[i])
			}
			return at
		}
		from, to := bound(0, "greater-or-equal"), bound(1, "less-than")
		if to.Sub(from) > 365*24*time.Hour {
			t.Errorf("an aggregate of more than a year: %v", filters)
		}
		var dates []string
		var counts []any
		for m := from; m.Before(to); m = m.AddDate(0, 1, 0) {
			dates, counts = append(dates, m.Format("2006-01-02T15:04:05+00:00")), append(counts, float64(m.Month()))
		}
		size, first := int(attributes["page_size"].(float64)), 0
		if cursor, ok := attributes["page_cursor"]; ok {
			n, err := strconv.Atoi(strings.TrimPrefix(fmt.Sprint(cursor), "ey"))
			if err != nil {
				t.Errorf("page_cursor %v is no cursor", cursor)
			}
			first = n
		}
		data := []any{}
		for i := first; i < min(first+size, groups); i++ {
			data = append(data, map[string]any{"dimensions": []any{fmt.Sprintf("M%04d", i)},
				"measurements": map[string]any{"count": counts, "sum_value": counts, "unique": counts}})
		}
		links := map[string]any{"self": f.url + "/api/metric-aggregates/"}
		if first+size < groups && !hidden {
			links["next"] = f.url + "/api/metric-aggregates/?" + url.Values{"page[cursor]": {fmt.Sprint("ey", first+size)}}.Encode()
		}
		return map[string]any{"data": map[string]any{"attributes": map[string]any{"dates": dates, "data": data}}, "links": links}
	}
}

func TestKlaviyoMessageMonthly(t *testing.T) {
	account := func(t *testing.T) *klaviyoFake {
		f := newKlaviyoFake(t)
		f.listings["/api/accounts"][0].Attributes["timezone"] = "UTC"
		f.listings["/api/metrics"] = []klaviyoResource{klaviyoRes("metric", "MRECV", map[string]any{"name": "Received Email",
			"integration": map[string]any{"name": "Klaviyo"}}, nil)}
		return f
	}
	klaviyoPin(t, time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))

	t.Run("reads every message past a page of 500", func(t *testing.T) {
		f := account(t)
		klaviyoGroupPages(t, f, 1200, false)
		rows, err := klaviyoSync(t, f, `{"history_start":"2026-05-01"}`, "metric_message_monthly")
		if err != nil {
			t.Fatal(err)
		}
		ids := klaviyoIDsOf(rows, "message_id", "month", "metric_month", "count")
		if len(ids) != 2400 || len(slices.Compact(ids)) != 2400 || !slices.Contains(ids, "M1199/2026-06/MRECV:2026-06/6") {
			t.Fatalf("%d rows, the last %v", len(ids), ids[len(ids)-1])
		}
		if posts := f.posts["/api/metric-aggregates"]; len(posts) != 3 || posts[1]["page_cursor"] != "ey500" || posts[2]["page_cursor"] != "ey1000" ||
			fmt.Sprint(posts[2]["filter"]) != fmt.Sprint(posts[0]["filter"]) {
			t.Fatalf("posts = %v", posts)
		}
	})
	t.Run("a full page that names no other is checked once, and refused if it hides groups", func(t *testing.T) {
		f := account(t)
		klaviyoGroupPages(t, f, 500, false)
		rows, err := klaviyoSync(t, f, `{"history_start":"2025-01-01"}`, "metric_message_monthly")
		if err != nil || len(rows) != 500*18 {
			t.Fatalf("%d rows, %v", len(rows), err)
		}
		// Two ranges of months, and the check.
		if posts := f.posts["/api/metric-aggregates"]; len(posts) != 3 || posts[1]["page_size"] != 499.0 {
			t.Fatalf("%d posts", len(posts))
		}
		f = account(t)
		klaviyoGroupPages(t, f, 700, true)
		if rows, err = klaviyoSync(t, f, `{"history_start":"2026-05-01"}`, "metric_message_monthly"); err == nil ||
			!strings.Contains(err.Error(), "didn't say whether it holds more") || len(rows) != 0 {
			t.Fatalf("%d rows, %v", len(rows), err)
		}
	})
	t.Run("a page link that leads nowhere new is refused", func(t *testing.T) {
		for link, want := range map[string]string{
			"?page%5Bcursor%5D=ey1": "named the same page of a metric twice",
			"?page%5Bsize%5D=1":     "a page link without a cursor",
		} {
			f := account(t)
			f.reports["/api/metric-aggregates"] = func(map[string]any) any {
				return map[string]any{"data": map[string]any{"attributes": map[string]any{"dates": []string{}, "data": []any{}}},
					"links": map[string]any{"next": f.url + "/api/metric-aggregates/" + link}}
			}
			if _, err := klaviyoSync(t, f, `{"history_start":"2026-05-01"}`, "metric_message_monthly"); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("%s: %v", link, err)
			}
		}
	})
	t.Run("a long history costs a few requests, and keeps the older months stored", func(t *testing.T) {
		f := account(t)
		klaviyoGroupPages(t, f, 1, false)
		sink := &rowSink{}
		if _, err := f.kind().Sync(context.Background(), klaviyoSource(`{"history_start":"2012-01-01"}`), Table{Name: "metric_message_monthly"}, sink); err != nil {
			t.Fatal(err)
		}
		months := klaviyoIDsOf(sink.rows, "month")
		if len(f.posts["/api/metric-aggregates"]) != 3 || len(months) != 25 || months[0] != "2024-06" || months[24] != "2026-06" {
			t.Fatalf("%d requests, months %v", len(f.posts["/api/metric-aggregates"]), months)
		}
		if len(sink.kept) != 12*12+5 || sink.kept[0] != "metric_month=MRECV:2012-01" || sink.kept[len(sink.kept)-1] != "metric_month=MRECV:2024-05" {
			t.Fatalf("kept %d: %v", len(sink.kept), sink.kept)
		}
	})
}

// failingSink is a rowSink that can fail its table alone (TableFailer).
type failingSink struct {
	rowSink
	why *TableLimitError
}

func (s *failingSink) FailTable(why *TableLimitError) error {
	s.why = why
	return nil
}

func TestKlaviyoFlowMonthly(t *testing.T) {
	klaviyoPin(t, time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	const settings = `{"history_start":"2026-05-20","conversion_metric_id":"MSHOP"}`
	// One profile opens on two days of June: the window counts it once.
	account := func(t *testing.T) *klaviyoFake {
		f := newKlaviyoFake(t)
		f.listings["/api/accounts"][0].Attributes["timezone"] = "UTC"
		f.reports["/api/flow-values-reports"] = func(map[string]any) any {
			return map[string]any{"data": map[string]any{"attributes": map[string]any{"results": []any{
				map[string]any{"groupings": map[string]any{"flow_id": "F1", "flow_message_id": "FM1", "send_channel": "email"},
					"statistics": map[string]any{"opens": 2.0, "opens_unique": 1.0}}}}}}
		}
		return f
	}

	t.Run("a report a month, the provider's values with their window", func(t *testing.T) {
		f := account(t)
		rows, err := klaviyoSync(t, f, settings, "flow_message_monthly")
		if err != nil {
			t.Fatal(err)
		}
		if got := klaviyoIDsOf(rows, "month", "window_start", "window_end"); !slices.Equal(got, []string{
			"2026-05/2026-05-20T00:00:00/2026-05-31T23:59:59", "2026-06/2026-06-01T00:00:00/2026-06-16T23:59:59"}) {
			t.Fatalf("rows = %v", got)
		}
		if rows[1]["opens_unique"] != 1.0 || rows[1]["flow_id"] != "F1" || rows[1]["conversion_metric_id"] != "MSHOP" {
			t.Fatalf("row = %v", rows[1])
		}
		if f.posts["/api/flow-series-reports"] != nil || len(f.posts["/api/flow-values-reports"]) != 2 {
			t.Fatalf("posts = %v", f.posts)
		}
		// A window ends in its own month's last hour, never the next month's first.
		if got := fmt.Sprint(f.posts["/api/flow-values-reports"][0]["timeframe"]); got != "map[end:2026-05-31T23:59:59 start:2026-05-20T00:00:00]" {
			t.Fatalf("timeframe = %s", got)
		}
	})
	t.Run("a long history reads its latest 36 months", func(t *testing.T) {
		klaviyoPin(t, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
		f := account(t)
		rows, err := klaviyoSync(t, f, `{"history_start":"2018-01-01","conversion_metric_id":"MSHOP"}`, "flow_message_monthly")
		if err != nil || len(rows) != 36 || rows[0]["month"] != "2024-01" || rows[0]["window_start"] != "2024-01-01T00:00:00" {
			t.Fatalf("%d rows, %v", len(rows), err)
		}
	})
	t.Run("more reports than its share fail the read", func(t *testing.T) {
		saved := slices.Clone(klaviyoExtras)
		t.Cleanup(func() { klaviyoExtras = saved })
		klaviyoExtras[slices.IndexFunc(klaviyoExtras, func(e klaviyoExtra) bool { return e.name == "flow_message_monthly" })].requests = 1
		sink := &failingSink{}
		_, err := account(t).kind().SyncPass(context.Background(), klaviyoSource(settings), []Table{{Name: "flow_message_monthly"}},
			map[string]RowWriter{"flow_message_monthly": sink}, noDocuments{})
		if err != nil || sink.why == nil || !strings.Contains(sink.why.Message, "takes more than 1 requests") {
			t.Fatalf("failed with %v, %v", sink.why, err)
		}
	})
}

func TestKlaviyoExtras(t *testing.T) {
	ctx := context.Background()
	klaviyoPin(t, time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	// pass reads every table of f in one pass and says which failed alone.
	pass := func(t *testing.T, ctx context.Context, f *klaviyoFake) (map[string]*failingSink, error) {
		t.Helper()
		sinks, rows, tables := map[string]*failingSink{}, map[string]RowWriter{}, []Table{}
		for _, name := range []string{"coupon_codes", "coupons", "metric_message_monthly", "metric_channel_daily", "account", "lists", "metric_daily"} {
			sinks[name] = &failingSink{}
			rows[name], tables = sinks[name], append(tables, Table{Name: name})
		}
		_, err := f.kind().SyncPass(ctx, klaviyoSource(`{"history_start":"2026-05-01","conversion_metric_id":"MSHOP"}`), tables, rows, noDocuments{})
		return sinks, err
	}
	account := func(t *testing.T) *klaviyoFake {
		f := newKlaviyoFake(t)
		f.seed()
		klaviyoGroupPages(t, f, 1, false)
		f.listings["/api/coupons"] = []klaviyoResource{klaviyoRes("coupon", "SPRING", nil, nil)}
		var codes []klaviyoResource
		for i := range 250 {
			codes = append(codes, klaviyoRes("coupon-code", fmt.Sprint("C", i, "-SPRING"), map[string]any{"unique_code": fmt.Sprint("C", i)}, nil))
		}
		f.listings["/api/coupons/SPRING/coupon-codes"] = codes
		return f
	}
	allow := func(t *testing.T, table string, requests int) {
		saved := slices.Clone(klaviyoExtras)
		t.Cleanup(func() { klaviyoExtras = saved })
		klaviyoExtras = slices.Clone(saved)
		klaviyoExtras[slices.IndexFunc(klaviyoExtras, func(e klaviyoExtra) bool { return e.name == table })].requests = requests
	}
	onlyFailed := func(t *testing.T, sinks map[string]*failingSink, table, want string) {
		t.Helper()
		for name, sink := range sinks {
			switch {
			case name == table && (sink.why == nil || !strings.Contains(sink.why.Message, want) || !strings.HasPrefix(sink.why.Message, "table "+table+" ")):
				t.Fatalf("%s failed with %v, want %q", name, sink.why, want)
			case name != table && (sink.why != nil || len(sink.rows) == 0):
				t.Fatalf("%s: %d rows, %v", name, len(sink.rows), sink.why)
			}
		}
	}

	t.Run("more codes than a sync's share fail their table alone", func(t *testing.T) {
		f := account(t)
		allow(t, "coupon_codes", 3) // the coupons' page, and two of the three of codes
		sinks, err := pass(t, ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		onlyFailed(t, sinks, "coupon_codes", "takes more than 3 requests to Klaviyo")
		if sinks["coupon_codes"].why.Passing {
			t.Fatal("a limit the next read meets again may not pass")
		}
		allow(t, "coupon_codes", 4)
		if sinks, err = pass(t, ctx, f); err != nil || sinks["coupon_codes"].why != nil || len(sinks["coupon_codes"].rows) != 250 {
			t.Fatalf("%d codes, %v, %v", len(sinks["coupon_codes"].rows), sinks["coupon_codes"].why, err)
		}
	})
	t.Run("more aggregates than a sync's share fail their table alone", func(t *testing.T) {
		f := account(t)
		allow(t, "metric_message_monthly", 0)
		sinks, err := pass(t, ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		onlyFailed(t, sinks, "metric_message_monthly", "takes more than 0 requests to Klaviyo")
	})
	t.Run("one Klaviyo refuses fails alone, after the tables that matter", func(t *testing.T) {
		f := account(t)
		f.statuses["/api/coupons/SPRING/coupon-codes"] = []int{http.StatusConflict}
		sinks, err := pass(t, ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		onlyFailed(t, sinks, "coupon_codes", "Klaviyo returned HTTP 409")
		if !sinks["coupon_codes"].why.Passing {
			t.Fatal("a refusal of one read is the table's for good")
		}
		if i := slices.IndexFunc(f.gets, func(g string) bool { return strings.HasPrefix(g, "/api/coupons") }); i < 0 ||
			slices.ContainsFunc(f.gets[i:], func(g string) bool { return strings.HasPrefix(g, "/api/lists") }) {
			t.Fatalf("gets = %v", f.gets)
		}
	})
	t.Run("a table the rest needs still fails the read, as does a writer that can't fail alone", func(t *testing.T) {
		f := account(t)
		f.statuses["/api/lists"] = []int{http.StatusConflict}
		if _, err := pass(t, ctx, f); err == nil {
			t.Fatal("the lists' failure passed")
		}
		f.statuses["/api/coupons"] = []int{http.StatusConflict}
		var limit *TableLimitError
		if _, err := klaviyoSync(t, f, `{}`, "coupons"); !errors.As(err, &limit) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a rejected key and an attempt that ended are every table's", func(t *testing.T) {
		f := account(t)
		f.statuses["/api/coupons"] = []int{http.StatusUnauthorized}
		var auth *AuthError
		if _, err := pass(t, ctx, f); !errors.As(err, &auth) {
			t.Fatalf("err = %v", err)
		}
		ended, cancel := context.WithCancel(ctx)
		f = account(t)
		f.reports["/api/metric-aggregates"] = func(map[string]any) any { cancel(); return map[string]any{} }
		if _, err := pass(t, ended, f); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("they end while half the attempt's time is left", func(t *testing.T) {
		f := account(t)
		answer := f.reports["/api/metric-aggregates"]
		f.reports["/api/metric-aggregates"] = func(attributes map[string]any) any {
			if attributes["interval"] == "month" {
				time.Sleep(1500 * time.Millisecond)
			}
			return answer(attributes)
		}
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		sinks, err := pass(t, short, f)
		if err != nil || short.Err() != nil {
			t.Fatal(err, short.Err())
		}
		for _, name := range []string{"metric_message_monthly", "coupons", "coupon_codes"} {
			if why := sinks[name].why; why == nil || !why.Passing || !strings.Contains(why.Message, "takes longer than a sync has left") {
				t.Fatalf("%s: %v", name, why)
			}
		}
		if len(sinks["lists"].rows) == 0 || sinks["metric_channel_daily"].why != nil {
			t.Fatalf("lists = %v, channels = %v", sinks["lists"].rows, sinks["metric_channel_daily"].why)
		}
	})
	t.Run("a request whose turn comes after their time is up says so, not that Klaviyo is out of reach", func(t *testing.T) {
		f := account(t)
		k := f.kind()
		saved := klaviyoPaces
		t.Cleanup(func() { klaviyoPaces = saved })
		klaviyoPaces[klaviyoCouponCalls] = rate.Every(time.Hour) // the coupons' page, then none
		long, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		sinks, rows, tables := map[string]*failingSink{}, map[string]RowWriter{}, []Table{}
		for _, name := range []string{"lists", "coupon_codes"} {
			sinks[name] = &failingSink{}
			rows[name], tables = sinks[name], append(tables, Table{Name: name})
		}
		if _, err := k.SyncPass(long, klaviyoSource(`{"history_start":"2026-05-01"}`), tables, rows, noDocuments{}); err != nil {
			t.Fatal(err)
		}
		onlyFailed(t, sinks, "coupon_codes", "takes longer than a sync has left")
		if !sinks["coupon_codes"].why.Passing {
			t.Fatal("too little time left is the table's own limit")
		}
		// A table every sync waits for: the attempt's time ran out.
		klaviyoPaces[klaviyoObjectCalls] = rate.Every(time.Hour)
		tables, rows = []Table{{Name: "profiles"}, {Name: "lists"}}, map[string]RowWriter{"profiles": &rowSink{}, "lists": &rowSink{}}
		if _, err := k.SyncPass(long, klaviyoSource(`{"history_start":"2026-05-01"}`), tables, rows, noDocuments{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a coupon listing that gives no answer leaves the test and the sync the rest", func(t *testing.T) {
		f := account(t)
		f.statuses["/api/coupons"] = []int{http.StatusConflict}
		d, err := f.kind().Discover(ctx, klaviyoSource(`{"segment_ids":["S1"]}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Unavailable) != 2 || d.Unavailable[0].Name != "coupons" || d.Unavailable[1].Name != "coupon_codes" ||
			!strings.Contains(d.Unavailable[1].Reason, "Klaviyo returned HTTP 409") || !slices.Equal(d.Passing, []string{"coupons", "coupon_codes"}) {
			t.Fatalf("unavailable = %v, passing %v", d.Unavailable, d.Passing)
		}
		f.statuses["/api/lists"] = []int{http.StatusConflict}
		if _, err := f.kind().Discover(ctx, klaviyoSource(`{"segment_ids":["S1"]}`)); err == nil {
			t.Fatal("the lists' failure passed")
		}
	})
}
