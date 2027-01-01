package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

// coveredDays are the days a read covered: "<from>..<through>", then "after
// every day" or "after <day>" for the stored rows it left in place.
func coveredDays(from, through, kept time.Time) string {
	days := from.Format(time.DateOnly) + ".." + through.Format(time.DateOnly)
	switch {
	case kept.IsZero():
		return days + " after every day"
	case kept.Before(from):
		return days + " after " + kept.Format(time.DateOnly)
	}
	return days
}

// changeDays is a change read's writer that keeps the days each table covers.
type changeDays struct {
	*amazonChanges
	covered map[string]string
}

func newChangeDays() changeDays {
	return changeDays{newAmazonChanges(), map[string]string{}}
}

func (c changeDays) Covers(table string, from, through time.Time) {
	c.covered[table] = coveredDays(from, through, from)
}

// coveredAgo is the UTC date n days ago.
func coveredAgo(n int) string { return time.Now().UTC().AddDate(0, 0, -n).Format(time.DateOnly) }

// coveredBy reads each of tables of k in full on its own, and gives the days
// each covered.
func coveredBy(t *testing.T, k Kind, src Source, tables ...Table) map[string]string {
	t.Helper()
	covered := map[string]string{}
	for _, table := range tables {
		sink := &rowSink{}
		if _, err := k.Sync(context.Background(), src, table, sink); err != nil {
			t.Fatalf("%s: %v", table.Name, err)
		}
		covered[table.Name] = sink.covered
	}
	return covered
}

func wantCovered(t *testing.T, got, want map[string]string) {
	t.Helper()
	for _, table := range slices.Sorted(maps.Keys(want)) {
		if got[table] != want[table] {
			t.Errorf("%s covers %q, want %q", table, got[table], want[table])
		}
	}
	for table, days := range got {
		if _, ok := want[table]; !ok {
			t.Errorf("%s covers %q, want it left out", table, days)
		}
	}
}

// A writer that takes no days is told none, by either kind of read.
func TestCoversIsOptional(t *testing.T) {
	covers(&whaleRows{}, time.Time{}, time.Time{})
	coversChanges(newAmazonChanges(), "t", time.Time{}, time.Time{})
}

func TestGoogleAdsCovers(t *testing.T) {
	googleAdsPin(t)
	noBackoff(t)
	kind := googleAdsAgency(t).serve()
	src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), `{"login_customer_id":"1111111111","customer_ids":["2222222222","3333333333"],"history_start":"2023-06-10"}`)
	tables := func(names ...string) (out []Table) {
		for _, name := range names {
			table, _ := googleAdsTableOf(name)
			out = append(out, table.schema())
		}
		return out
	}
	// Google serves the days from 2023-11-16; those before it are kept from
	// the history start on. A day's budget is only as it stood when read.
	wantCovered(t, coveredBy(t, kind, src, tables("campaign_daily", "campaigns", "campaign_budgets")...), map[string]string{
		"campaign_daily": "2023-11-16..2026-12-14 after 2023-06-10", "campaigns": "", "campaign_budgets": ""})

	w := newChangeDays()
	cursor := json.RawMessage(`{"customers":["2222222222","3333333333"],"login":"1111111111","history_start":"2023-06-10",` +
		`"read":{"campaign_daily":"2026-12-10","campaign_budgets":"2026-12-13"}}`)
	if _, err := kind.Changes(t.Context(), src, tables("campaign_daily", "campaign_budgets"), cursor, w); err != nil {
		t.Fatal(err)
	}
	// It asks through tomorrow, for accounts a day ahead; the syncer covers
	// no day to come.
	wantCovered(t, w.covered, map[string]string{"campaign_daily": "2026-11-10..2026-12-15"})

	// A window covers what is left of it once Google's first day cuts it.
	w = newChangeDays()
	if err := kind.Window(t.Context(), src, tables("campaign_daily"), time.Date(2023, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 31, 0, 0, 0, 0, time.UTC), w); err != nil {
		t.Fatal(err)
	}
	wantCovered(t, w.covered, map[string]string{"campaign_daily": "2023-11-16..2024-01-31"})
}

func TestMetaAdsCovers(t *testing.T) {
	metaClock(t)
	f := newMetaFake(t)
	k := f.serve()
	src := metaSource(`{"history_start":"2023-09-15","ad_account_ids":["1","2"],"monthly_invoices":true}`)
	none := metaReply{status: http.StatusOK, body: `{"data":[]}`}
	f.replies["GET /77/business_invoices"] = []metaReply{none, none}
	// Meta serves the whole months from 2023-12.
	wantCovered(t, coveredBy(t, k, src, Table{Name: "ad_insights_daily"}, Table{Name: "ad_invoices"}, Table{Name: "campaigns"}), map[string]string{
		"ad_insights_daily": "2023-12-01..2026-12-14 after 2023-09-15", "ad_invoices": "2023-09-15..2026-12-14", "campaigns": ""})

	b, _ := json.Marshal(metaAdsCursor{Accounts: []string{"1", "2"}, HistoryStart: "2023-09-15", Since: "2026-12-13", Tables: []string{"ad_insights_daily"}})
	w := newChangeDays()
	if _, err := k.(ChangeReader).Changes(t.Context(), src, []Table{{Name: "ad_insights_daily"}}, b, w); err != nil {
		t.Fatal(err)
	}
	wantCovered(t, w.covered, map[string]string{"ad_insights_daily": "2026-11-14..2026-12-14"})
}

func TestMicrosoftAdsCovers(t *testing.T) {
	for start, want := range map[string]string{
		"":             coveredAgo(91) + ".." + coveredAgo(2) + " after every day",
		coveredAgo(30): coveredAgo(30) + ".." + coveredAgo(2),
	} {
		k, src := microsoftAdsAnswers(t, nil, nil, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"ReportRequestStatus":{"Status":"Success"}}`)
		})
		src.Settings = json.RawMessage(fmt.Sprintf(`{"client_id":"01234567-89ab-cdef-0123-456789abcdef","customer_id":"101","account_id":"202","history_start":%q}`, start))
		wantCovered(t, coveredBy(t, k, src, microsoftAdsTable()), map[string]string{microsoftAdsTable().Name: want})
	}
}

func TestTripleWhaleCovers(t *testing.T) {
	f := &fakeWhale{}
	k := f.kind(t)
	src := whaleSource("2026-01-10")
	src.Settings = append(src.Settings[:len(src.Settings)-1], `,"order_costs":true,"ad_bids":true,"reports":true}`...)
	sinks, writers, covered, want := map[string]*rowSink{}, map[string]RowWriter{}, map[string]string{}, map[string]string{}
	for _, table := range append(tripleWhaleFinanceTables(TripleWhaleSettings{OrderCosts: true, AdBids: true, Reports: true}),
		Table{Name: "daily_spend"}, Table{Name: "order_attribution"}) {
		sinks[table.Name] = &rowSink{}
		writers[table.Name] = sinks[table.Name]
		// Today is 2026-02-01 at the shop, and a day is read once it is over.
		// An optional table keeps its rows of the days before.
		want[table.Name] = "2026-01-10..2026-01-31 after every day"
	}
	want["daily_spend"], want["order_attribution"] = "2026-01-10..2026-01-31", "2026-01-10..2026-01-31"
	if err := k.read(t.Context(), src, time.Date(2026, 1, 31, 16, 0, 0, 0, time.UTC), 0, writers); err != nil {
		t.Fatal(err)
	}
	for name, sink := range sinks {
		covered[name] = sink.covered
	}
	wantCovered(t, covered, want)

	src = whaleSource(whaleDaysAgo(t, 200))
	settings, _, _, err := tripleWhaleDates(src, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	prev := tripleWhaleCursorOf(settings)
	prev.Sized = map[string]tripleWhaleSized{"order_attribution": {whaleDaysAgo(t, 0), true}}
	w := newChangeDays()
	// daily_spend, never sized, is read in full instead: it covers nothing here.
	if _, err := k.Changes(t.Context(), src, []Table{{Name: "order_attribution"}}, encodeJSON(prev), w); err != nil {
		t.Fatal(err)
	}
	wantCovered(t, w.covered, map[string]string{"order_attribution": whaleDaysAgo(t, 90) + ".." + whaleDaysAgo(t, 1)})
}

func TestKlaviyoCovers(t *testing.T) {
	klaviyoPin(t, time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	fake := func(t *testing.T) *klaviyoFake {
		f := newKlaviyoFake(t)
		f.seed()
		f.listings["/api/accounts"][0].Attributes["timezone"] = "UTC"
		klaviyoGroupPages(t, f, 1, false)
		for _, path := range []string{"/api/campaign-values-reports", "/api/flow-values-reports", "/api/flow-series-reports",
			"/api/segment-series-reports", "/api/form-series-reports"} {
			f.reports[path] = func(map[string]any) any {
				return map[string]any{"data": map[string]any{"attributes": map[string]any{"results": []any{}, "date_times": []any{}}}}
			}
		}
		return f
	}
	src := klaviyoSource(`{"history_start":"2012-01-10","event_metric_ids":["MSHOP"],"segment_ids":["S1"],"conversion_metric_id":"MSHOP"}`)
	// Each report goes back as far as Klaviyo or its table's months do; only a
	// message's months from before are kept. Who is on a list and what a
	// campaign is are asked for as they stand.
	wantCovered(t, coveredBy(t, fake(t).kind(), src, Table{Name: "events"}, Table{Name: "metric_channel_daily"}, Table{Name: "metric_message_monthly"},
		Table{Name: "campaign_message_stats"}, Table{Name: "flow_message_monthly"}, Table{Name: "flow_message_daily"}, Table{Name: "segment_daily"},
		Table{Name: "form_daily"}, Table{Name: "forms"}, Table{Name: "lists"}, Table{Name: "campaigns"}, Table{Name: "profiles"}), map[string]string{
		"events": "2012-01-10..2026-06-15", "metric_channel_daily": "2012-01-10..2026-06-15",
		"metric_message_monthly": "2024-06-01..2026-06-15 after 2012-02-01",
		"campaign_message_stats": "2012-01-10..2026-06-15", "flow_message_daily": "2012-01-10..2026-06-15",
		"flow_message_monthly": "2023-07-01..2026-06-15", "segment_daily": "2023-06-01..2026-06-15",
		"form_daily": "2023-06-15..2026-06-15", "forms": "", "lists": "", "campaigns": "", "profiles": ""})

	s, err := klaviyoSettingsOf(src.Settings)
	if err != nil {
		t.Fatal(err)
	}
	c := klaviyoCursorOf("ACCT1", s)
	at := time.Date(2026, 6, 14, 9, 0, 0, 0, time.UTC)
	c.Tables = map[string]time.Time{"events": at, "metric_daily": at, "lists": at}
	w := newChangeDays()
	if _, err := fake(t).kind().Changes(t.Context(), src, []Table{{Name: "events"}, {Name: "metric_daily"}, {Name: "lists"}}, encodeJSON(c), w); err != nil {
		t.Fatal(err)
	}
	for table, days := range w.covered {
		if days[len(days)-len("..2026-06-15"):] != "..2026-06-15" || days < "2026-05" || days > "2026-06-15" {
			t.Errorf("%s covers %s by a change read", table, days)
		}
	}
	if len(w.covered) != 2 || w.covered["lists"] != "" {
		t.Errorf("a change read covers %v; want events and metric_daily", w.covered)
	}
}

func TestDatabuddyCovers(t *testing.T) {
	k, _ := databuddyServer(t, databuddySites, func(q databuddyQuery) (int, string) {
		return http.StatusOK, databuddyAnswer(q, func(string) []map[string]any { return nil })
	})
	src := databuddySource(`{"history_days":30}`)
	want := coveredAgo(30) + ".." + coveredAgo(0)
	got := coveredBy(t, k, src, Table{Name: "daily_metrics"}, Table{Name: "pages"}, Table{Name: "websites"}, Table{Name: databuddyOccurrences})
	if first := cmp.Or(got["daily_metrics"], "none"); first != want && first != coveredAgo(29)+".."+coveredAgo(0) {
		t.Errorf("daily_metrics covers %s, want its 30 days", first)
	}
	wantCovered(t, got, map[string]string{"daily_metrics": got["daily_metrics"], "pages": got["daily_metrics"], "websites": "",
		databuddyOccurrences: got["daily_metrics"]})

	at := time.Now().UTC().Add(-3 * time.Hour)
	cursor := encodeJSON(databuddyCursor{Tables: map[string]time.Time{"daily_metrics": at, "sessions": at}, HistoryDays: 30, Sites: []string{"web_a", "web_b"}})
	w := newChangeDays()
	if _, err := k.(ChangeReader).Changes(t.Context(), src, []Table{{Name: "daily_metrics"}, {Name: "sessions"}}, cursor, w); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"daily_metrics", "sessions"} {
		if days := w.covered[table]; len(days) != len(want) || days[12:] != coveredAgo(0) || days < want {
			t.Errorf("%s covers %q by a change read", table, days)
		}
	}
}

func TestPostHogCovers(t *testing.T) {
	url := routeServer(t, map[string]func(*http.Request) (int, string){
		"/api/projects/7/query/":        func(*http.Request) (int, string) { return http.StatusOK, `{"results":[]}` },
		"/api/projects/7/groups_types/": func(*http.Request) (int, string) { return http.StatusOK, `[]` },
	})
	src := Source{Secret: "phx_abc", Settings: json.RawMessage(`{"region":"us","project_id":"7","event_days":3}`)}
	wantCovered(t, coveredBy(t, kindOf(t, catalogFor(url), "posthog"), src, Table{Name: "events"}, Table{Name: "daily_event_counts"}, Table{Name: "persons"}, Table{Name: "groups"}),
		map[string]string{"events": day(2) + ".." + day(0), "daily_event_counts": day(2) + ".." + day(0), "persons": "", "groups": ""})
}

// A connection by export covers its window of exported days, and a change
// read covers them only once it reads new files of events.
func TestPostHogExportsCover(t *testing.T) {
	kind, h, _, src := postHogExports(t)
	putPostHogExports(t, h.s3)
	src.ForSync = true
	d, err := kind.Discover(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	window := day(29) + ".." + day(0)
	wantCovered(t, coveredBy(t, kind, src, d.Tables...), map[string]string{
		"events": window, "daily_event_counts": window, "persons": "", "person_distinct_ids": "", "groups": ""})

	start, err := kind.Start(t.Context(), src, d.Tables)
	if err != nil {
		t.Fatal(err)
	}
	var followed []Table
	for _, table := range d.Tables {
		if kind.Capture(src, table.Name) != CaptureFull {
			followed = append(followed, table)
		}
	}
	w := newChangeDays()
	next, err := kind.Changes(t.Context(), src, followed, start.Cursor, w)
	if err != nil {
		t.Fatal(err)
	}
	wantCovered(t, w.covered, map[string]string{})
	h.s3.put("posthog/events/"+day(0)+"/c.jsonl", `{"uuid":"e9","event":"x","timestamp":"`+day(0)+`T00:00:00Z"}`+"\n")
	if d, err = kind.Discover(t.Context(), src); err != nil {
		t.Fatal(err)
	}
	followed = slices.DeleteFunc(slices.Clone(d.Tables), func(table Table) bool { return kind.Capture(src, table.Name) == CaptureFull })
	if _, err := kind.Changes(t.Context(), src, followed, next, w); err != nil {
		t.Fatal(err)
	}
	wantCovered(t, w.covered, map[string]string{"events": window})
}

func TestAmazonSellerCovers(t *testing.T) {
	amazonNoPace(t)
	k := newAmazonFake(t).kind()
	src := amazonTestSource(k, t, `,"history_start":"`+coveredAgo(100)+`"`)
	r, err := k.read(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	old, late := time.Date(2020, 5, 20, 0, 0, 0, 0, time.UTC), time.Date(2026, 2, 5, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		table string
		from  time.Time
		want  string
	}{
		{"order_items", late, "2026-02-05..2026-03-10"},
		{"transactions", late, "2026-02-05..2026-03-10"},
		{"transactions", old, amazonFinanceFloor(now).Format(time.DateOnly) + "..2026-03-10"},
		{"financial_event_groups", late, "2026-02-05..2026-03-10"},
		{"sales_traffic_daily", late, "2026-02-05..2026-03-09"},
		{"sales_traffic_daily", old, "2024-03-11..2026-03-09"},
		{"fba_returns", late, "2026-02-05..2026-03-10"},
		{"merchant_returns", late, "2026-02-05..2026-03-10"},
		{"settlement_lines", late, ""},
		{"listings", late, ""},
		{"fba_inventory", late, ""},
		{"marketplaces", late, ""},
	} {
		table, ok := amazonTableOf(tc.table)
		if !ok {
			t.Fatalf("no table %s", tc.table)
		}
		got := ""
		if first, last, ok := r.asked(table, tc.from, now); ok {
			got = coveredDays(first, last, first)
		}
		if got != tc.want {
			t.Errorf("%s from %s asks for %q, want %q", tc.table, tc.from.Format(time.DateOnly), got, tc.want)
		}
	}
	// A ledger is asked for by month, from no day before the history start,
	// to yesterday.
	ledger, _ := amazonTableOf("fba_inventory_ledger")
	r.historyStart = late
	if first, last, ok := r.asked(ledger, late, now); !ok || coveredDays(first, last, first) != "2026-02-05..2026-03-09" {
		t.Errorf("the ledger asks for %s to %s, %t", first, last, ok)
	}
	// VAT transactions are asked for to the day Amazon gives them to.
	vat, _ := amazonTableOf("vat_transactions")
	if first, last, ok := r.asked(vat, r.streamFloor(vat, now), now); !ok || coveredDays(first, last, first) != "2026-02-01..2026-03-06" {
		t.Errorf("the VAT transactions ask for %s to %s, %t", first, last, ok)
	}

	wantCovered(t, coveredBy(t, k, src, amazonTablesNamed("order_items", "transactions", "marketplaces")...), map[string]string{
		"order_items": coveredAgo(100) + ".." + coveredAgo(0), "transactions": coveredAgo(100) + ".." + coveredAgo(0), "marketplaces": ""})
	src = amazonTestSource(k, t, `,"history_start":"2020-05-20"`)
	finance := amazonFinanceFloor(time.Now().UTC()).Format(time.DateOnly)
	wantCovered(t, coveredBy(t, k, src, amazonTablesNamed("transactions")...), map[string]string{
		"transactions": finance + ".." + coveredAgo(0) + " after every day"})

	at := time.Now().UTC().Add(-time.Hour)
	c := amazonCursorOf(t, src, map[string]amazonTableCursor{"transactions": {At: at}, "listings": {At: at}, "order_items": {At: at}})
	w := newChangeDays()
	if _, err := k.Changes(t.Context(), src, amazonTablesNamed("transactions", "listings", "order_items"), encodeJSON(c), w); err != nil {
		t.Fatal(err)
	}
	for table, days := range w.covered {
		if table == "listings" || days[12:] != coveredAgo(0) || days < finance {
			t.Errorf("%s covers %s by a change read", table, days)
		}
	}
	if w.covered["transactions"] == "" || w.covered["order_items"] == "" {
		t.Errorf("a change read covers %v; want transactions and order_items", w.covered)
	}
}

func TestShopifyReportsCover(t *testing.T) {
	last := shopifyLastCompleteDay(time.Now(), shopifyFakeZone)
	first := last.AddDate(0, 0, -70)
	month := func(day time.Time) time.Time { return day.AddDate(0, 0, 1-day.Day()) }
	next := last.AddDate(0, 0, 1)
	for name, c := range map[string]struct {
		row  map[string]string
		want string
	}{
		"daily_sales": {map[string]string{"sales_channel": "Online Store", "total_sales": "1.00"}, coveredDays(first, last, first)},
		"monthly_inventory": {map[string]string{"inventory_item_id": "41", "ending_inventory_units": "3"},
			coveredDays(month(first), month(next).AddDate(0, 0, -1), month(first))},
	} {
		var from string
		for _, r := range shopifyReports {
			if r.name == name {
				from = r.from
			}
		}
		s := shopifyReportStore(t, from, func(first, _ string, _ int) []map[string]string {
			row := maps.Clone(c.row)
			row["day"], row["month"] = first, first
			return []map[string]string{row}
		})
		src := shopifySource(s)
		src.Settings = json.RawMessage(fmt.Sprintf(`{"shop":"acme.myshopify.com","history_start":%q}`, first.Format(time.DateOnly)))
		sink := &rowSink{}
		i := slices.IndexFunc(shopifyReportDefs(), func(d Table) bool { return d.Name == name })
		if _, err := shopifyTestKind(t, s).SyncPass(t.Context(), src, shopifyReportDefs()[i:i+1], map[string]RowWriter{name: sink}, noDocuments{}); err != nil {
			t.Fatal(err)
		}
		if sink.covered != c.want {
			t.Errorf("%s covers %q, want %q", name, sink.covered, c.want)
		}
	}

	// Orders are read as Shopify holds them, by no date asked for.
	s := shopifyFullStore(t)
	sink := &rowSink{}
	if _, err := shopifyTestKind(t, s).SyncPass(t.Context(), shopifySource(s), []Table{shopifyTableNamed("orders").table()}, map[string]RowWriter{"orders": sink}, noDocuments{}); err != nil {
		t.Fatal(err)
	}
	if sink.covered != "" {
		t.Errorf("orders cover %q", sink.covered)
	}
}

func TestRESTCovers(t *testing.T) {
	read := func(t *testing.T, kind *restKind, src Source) string {
		t.Helper()
		sink := &rowSink{}
		if _, err := kind.SyncPass(t.Context(), src, []Table{{Name: "visits"}}, map[string]RowWriter{"visits": sink}, nil); err != nil {
			t.Fatal(err)
		}
		return sink.covered
	}
	kind, src, _ := restHistory(t, "date", func(int) int { return http.StatusOK })
	if got, want := read(t, kind, src), coveredAgo(70)+".."+coveredAgo(1); got != want {
		t.Errorf("a history covers %q, want %q", got, want)
	}

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"results":[]}`) }))
	t.Cleanup(server.Close)
	kind = &restKind{http: server.Client()}
	source := func(query, window string) Source {
		return Source{Secret: "synthetic-read-key", Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"bearer","allow_empty":true,
		  "root":{"name":"visits","path":"/query","rows":"results","key":["date"]` + query + `}` + window + `}`)}
	}
	const bounds = `,"query":{"start":"{from}","end":"{to}"}`
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	today := time.Now().In(berlin)
	if got, want := read(t, kind, source(bounds, `,"window":{"days":7,"column":"date","timezone":"Europe/Berlin"}`)),
		today.AddDate(0, 0, -6).Format(time.DateOnly)+".."+today.Format(time.DateOnly)+" after every day"; got != want {
		t.Errorf("a rolling window covers %q, want %q", got, want)
	}
	if got := read(t, kind, source("", "")); got != "" {
		t.Errorf("an API read without a window covers %q", got)
	}

	// A backfill covers down to the part it reached.
	backfill := source(bounds, `,"window":{"days":7,"column":"date","backfill_from":"2024-01-01"}`)
	sink := &rowSink{}
	_, _, next, err := kind.ResumePass(t.Context(), backfill, []Table{{Name: "visits"}}, map[string]RowWriter{"visits": sink}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var state restBackfillCursor
	if err := json.Unmarshal(next, &state); err != nil {
		t.Fatal(err)
	}
	if want := state.Lower.Format(time.DateOnly) + ".." + coveredAgo(0) + " after every day"; state.Lower.IsZero() || sink.covered != want {
		t.Errorf("a backfill covers %q, want %q", sink.covered, want)
	}
}
