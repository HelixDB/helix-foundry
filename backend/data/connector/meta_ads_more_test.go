package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestMetaAdsMorePrepare: the more breakdowns are stored once each in the
// form's order, a catalog product insights depth only past two months and
// only with them, and catalogs sorted, once each.
func TestMetaAdsMorePrepare(t *testing.T) {
	metaClock(t)
	k := kindOf(t, NewCatalog(Endpoints{}, Guard{}, S3Options{}, EventsOptions{}), "meta_ads")
	prepare := func(settings string) (string, error) {
		out, err := k.Prepare(Source{Settings: json.RawMessage(settings), Secret: metaTestToken})
		return string(out), err
	}
	for settings, want := range map[string]string{
		`{"history_start":"2026-01-01","breakdowns":["hourly"," region","hourly"]}`:  `{"history_start":"2026-01-01","breakdowns":["region","hourly"]}`,
		`{"history_start":"2026-01-01","breakdowns":[]}`:                             `{"history_start":"2026-01-01"}`,
		`{"history_start":"2026-01-01","product_insights":true,"product_months":12}`: `{"history_start":"2026-01-01","product_insights":true,"product_months":12}`,
		`{"history_start":"2026-01-01","product_insights":true,"product_months":2}`:  `{"history_start":"2026-01-01","product_insights":true}`,
		`{"history_start":"2026-01-01","product_months":12}`:                         `{"history_start":"2026-01-01"}`,
		`{"history_start":"2026-01-01","catalog_ids":[" 5502","5501","5502"]}`:       `{"history_start":"2026-01-01","catalog_ids":["5501","5502"]}`,
	} {
		if got, err := prepare(settings); err != nil || got != want {
			t.Errorf("%s: got %s, %v, want %s", settings, got, err, want)
		}
	}
	for settings, want := range map[string]string{
		`{"breakdowns":["dma"]}`:                        `"dma" is no breakdown this connector reads: choose region, device_platform, impression_device or hourly`,
		`{"product_insights":true,"product_months":1}`:  "catalog product insights read 2 to 37 months",
		`{"product_insights":true,"product_months":38}`: "catalog product insights read 2 to 37 months",
		`{"catalog_ids":["Shop catalog"]}`:              `a product catalog id is its digits: "Shop catalog" isn't`,
	} {
		var inv *InvalidError
		if _, err := prepare(settings); !errors.As(err, &inv) || inv.Message != want {
			t.Errorf("%s: err = %v, want %q", settings, err, want)
		}
	}
}

// TestMetaAdsMoreBreakdowns: a chosen breakdown is a table of its own,
// keyed by its value after the ad's day, which a test asks a day of and a
// sync reads as the default reports are read.
func TestMetaAdsMoreBreakdowns(t *testing.T) {
	ctx := context.Background()
	all := `{"history_start":"2026-11-01","breakdowns":["region","device_platform","impression_device","hourly"]}`
	t.Run("are listed only when chosen, and a test asks Meta for a day of each", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		d, err := f.serve().Discover(ctx, metaSource(all))
		if err != nil {
			t.Fatal(err)
		}
		keys := map[string]string{}
		for _, table := range d.Tables {
			keys[table.Name] = strings.Join(table.PrimaryKey, ",")
		}
		for table, key := range map[string]string{
			"ad_insights_region_daily":            "ad_id,date,region",
			"ad_insights_device_platform_daily":   "ad_id,date,device_platform",
			"ad_insights_impression_device_daily": "ad_id,date,impression_device",
			"ad_insights_hourly":                  "ad_id,date,hourly_stats_aggregated_by_advertiser_time_zone",
		} {
			if keys[table] != key {
				t.Errorf("%s key = %q, want %q", table, keys[table], key)
			}
		}
		f.mu.Lock()
		var probed []string
		for _, call := range f.calls {
			if path, query, _ := strings.Cut(call, "?"); path == "GET /act_1/insights" {
				q, _ := url.ParseQuery(query)
				probed = append(probed, q.Get("breakdowns"))
			}
		}
		f.mu.Unlock()
		if !slices.Equal(probed, []string{"", "region", "device_platform", "impression_device", "hourly_stats_aggregated_by_advertiser_time_zone"}) {
			t.Fatalf("probes = %v", probed)
		}
		d, err = newMetaFake(t).serve().Discover(ctx, metaSource(`{"history_start":"2026-11-01","breakdowns":["region"]}`))
		if err != nil || slices.Contains(tableNames(d), "ad_insights_hourly") || !slices.Contains(tableNames(d), "ad_insights_region_daily") {
			t.Fatalf("region alone: %v, %v", tableNames(d), err)
		}
	})
	t.Run("a test refuses a breakdown Meta refuses, saying how to go on without it", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		f.replies["GET /act_1/insights"] = []metaReply{{status: 200, body: `{"data":[]}`},
			{status: 400, body: metaError(100, 0, "(#100) Current combination of data breakdown columns is invalid")}}
		_, err := f.serve().Discover(ctx, metaSource(`{"history_start":"2026-11-01","breakdowns":["hourly"]}`))
		if want := "Meta refused reading the insights by hour of day of ad account act_1: (#100) Current combination of data breakdown columns is invalid; " +
			"untick Hour of day under Breakdowns to read the rest without them"; metaRefusal(err) != want {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("reads each region of an ad's day, a report per 92 days", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		for _, day := range []string{"2026-12-01", "2026-12-02"} {
			for _, region := range []string{"Bavaria", "Berlin", "Hamburg"} {
				f.insights = append(f.insights, metaInsight(day, "region", map[string]any{"region": region, "spend": "1.25", "impressions": "50"}))
			}
		}
		var sink rowSink
		if _, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-11-01","breakdowns":["region"]}`), Table{Name: "ad_insights_region_daily"}, &sink); err != nil {
			t.Fatal(err)
		}
		r, _ := metaAdsReportOf("ad_insights_region_daily")
		seen := map[string]bool{}
		for _, row := range sink.rows {
			key := fmt.Sprint(row["ad_id"], "|", row["date"], "|", row["region"])
			if seen[key] || row["spend"] != 1.25 || len(row) != len(r.columns()) {
				t.Fatalf("row %v (%d columns of %d), seen %v", row, len(row), len(r.columns()), seen[key])
			}
			seen[key] = true
		}
		if len(seen) != 6 || !slices.Equal(f.reports("region"), []string{"1 2026-11-01..2026-12-14"}) {
			t.Fatalf("%d rows, reports %v", len(seen), f.reports("region"))
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if form := f.runs[0].form; !strings.Contains(form.Get("filtering"), "DELETED") || strings.Contains(form.Get("fields"), "reach") {
			t.Fatalf("form = %v", form)
		}
	})
	t.Run("a breakdown Meta refuses at a sync says how to go on without it", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		f.replies["POST /act_1/insights"] = []metaReply{{status: 400, body: metaError(100, 0, "(#100) region is not valid")}}
		_, err := f.serve().Sync(ctx, metaSource(`{"history_start":"2026-11-01","breakdowns":["region"]}`), Table{Name: "ad_insights_region_daily"}, &rowSink{})
		if !strings.HasSuffix(metaRefusal(err), "; untick Region under Breakdowns to read the rest without them") {
			t.Fatalf("err = %v", err)
		}
	})
}

// TestMetaAdsVideoDepth: ad_insights_daily carries a video's 95% watches,
// thruplays and average watch time beside its quartiles.
func TestMetaAdsVideoDepth(t *testing.T) {
	metaClock(t)
	f := newMetaFake(t)
	f.accounts = f.accounts[:1]
	watched := func(v string) []any { return []any{map[string]any{"action_type": "video_view", "value": v}} }
	f.insights = []map[string]any{
		metaInsight("2026-12-01", "", map[string]any{"video_p95_watched_actions": watched("12"), "video_thruplay_watched_actions": watched("30"),
			"video_avg_time_watched_actions": watched("6.5"), "video_p100_watched_actions": watched("10")}),
		metaInsight("2026-12-02", "", map[string]any{"impressions": "4"}),
	}
	var sink rowSink
	if _, err := f.serve().Sync(context.Background(), metaSource(`{"history_start":"2026-11-01"}`), Table{Name: "ad_insights_daily"}, &sink); err != nil {
		t.Fatal(err)
	}
	if len(sink.rows) != 2 || sink.rows[0]["video_p95_watched"] != 12.0 || sink.rows[0]["video_thruplay_watched"] != 30.0 ||
		sink.rows[0]["video_avg_time_watched"] != 6.5 || sink.rows[0]["video_p100_watched"] != 10.0 || sink.rows[1]["video_thruplay_watched"] != nil {
		t.Fatalf("rows = %v", sink.rows)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fields := f.runs[0].form.Get("fields")
	for _, want := range []string{"video_p95_watched_actions", "video_thruplay_watched_actions", "video_avg_time_watched_actions"} {
		if !strings.Contains(fields, want) {
			t.Errorf("fields %s lack %s", fields, want)
		}
	}
}

// metaAccountObjects gives the fake's accounts images, a video, a pixel
// both share, labels, a page and an Instagram account.
func metaAccountObjects(f *metaFake) {
	f.objects["1/adimages"] = []map[string]any{
		{"id": "1:h1", "account_id": "1", "hash": "h1", "name": "hero.jpg", "width": json.Number("1080"), "height": json.Number("1350"), "url_128": "https://img/1"},
		{"id": "1:h2", "account_id": "1", "hash": "h2", "name": "alt.jpg", "status": "DELETED"}}
	f.objects["2/adimages"] = []map[string]any{{"id": "2:h1", "account_id": "2", "hash": "h1", "name": "hero.jpg"}}
	f.objects["1/advideos"] = []map[string]any{{"id": "v1", "title": "Spring", "length": json.Number("15.2"), "status": map[string]any{"video_status": "ready"},
		"created_time": "2026-03-01T10:00:00+0000"}}
	f.objects["2/advideos"] = []map[string]any{{"id": "v1", "title": "Spring", "length": json.Number("15.2")}}
	pixel := map[string]any{"id": "px7", "name": "Shop pixel", "creation_time": "2024-01-01T00:00:00+0000", "last_fired_time": "2026-12-14T11:58:00+0000",
		"is_unavailable": false}
	f.objects["1/adspixels"] = []map[string]any{pixel}
	f.objects["2/adspixels"] = []map[string]any{pixel}
	f.stats["px7"] = []map[string]any{
		{"start_time": "2026-12-14T10:00:00+0000", "aggregation": "event", "data": []any{
			map[string]any{"value": "PageView", "count": json.Number("120")}, map[string]any{"value": "Purchase", "count": json.Number("3")}}},
		{"start_time": "2026-12-14T11:00:00+0000", "aggregation": "event", "data": []any{map[string]any{"value": "PageView", "count": json.Number("90")}}}}
	f.objects["1/adlabels"] = []map[string]any{{"id": "l1", "name": "Black Friday"}}
	f.objects["1/promote_pages"] = []map[string]any{{"id": "pg1", "name": "Shop", "category": "Clothing store", "is_published": true}}
	f.objects["1/instagram_accounts"] = []map[string]any{{"id": "ig1", "username": "shop", "is_published": true, "media_count": json.Number("412")}}
}

// pixelWindowSink captures the hour as well as rowSink's date and columns.
type pixelWindowSink struct {
	rowSink
	column  string
	scope   string
	cutoffs map[string]time.Time
}

func (s *pixelWindowSink) KeepUnwrittenBeforeFor(column, scope string, cutoffs map[string]time.Time) error {
	s.column, s.scope, s.cutoffs = column, scope, cutoffs
	return nil
}

// TestMetaAdsAccountObjects: each account's images, videos, pixels and
// their stats, labels, pages and Instagram accounts are object tables read
// in full; an edge the token may not read for an account makes its table
// unavailable, with Meta's reason, and the rest sync.
func TestMetaAdsAccountObjects(t *testing.T) {
	ctx := context.Background()
	settings := `{"history_start":"2026-11-01"}`
	sync := func(t *testing.T, f *metaFake, table string) []map[string]any {
		t.Helper()
		var sink rowSink
		if _, err := f.serve().Sync(ctx, metaSource(settings), Table{Name: table}, &sink); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		return sink.rows
	}
	t.Run("writes an account's images before the next account's are read", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		metaAccountObjects(f)
		var sink rowSink
		var before int
		f.refuse = func(path string, _ url.Values) (int, string) {
			if path == "/act_2/adimages" {
				before = len(sink.rows)
			}
			return 0, ""
		}
		if _, err := f.serve().Sync(ctx, metaSource(settings), Table{Name: "ad_images"}, &sink); err != nil || before == 0 || len(sink.rows) != before+1 {
			t.Fatalf("%d of %d images written before the second account, err %v", before, len(sink.rows), err)
		}
	})
	t.Run("writes each account's objects, a shared one once per account", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		metaAccountObjects(f)
		if rows := sync(t, f, "ad_images"); len(rows) != 3 || rows[0]["image_id"] != "1:h1" || rows[0]["width"] != 1080.0 || rows[1]["status"] != "DELETED" {
			t.Fatalf("images = %v", rows)
		}
		videos := sync(t, f, "ad_videos")
		if len(videos) != 2 || videos[0]["account_id"] != "1" || videos[1]["account_id"] != "2" || videos[0]["video_status"] != "ready" ||
			videos[0]["length"] != 15.2 || videos[1]["video_status"] != nil {
			t.Fatalf("videos = %v", videos)
		}
		if rows := sync(t, f, "ads_pixels"); len(rows) != 2 || rows[1]["account_id"] != "2" || rows[0]["pixel_id"] != "px7" || rows[0]["is_unavailable"] != false {
			t.Fatalf("pixels = %v", rows)
		}
		if rows := sync(t, f, "ad_labels"); len(rows) != 1 || rows[0]["label_id"] != "l1" || rows[0]["account_id"] != "1" {
			t.Fatalf("labels = %v", rows)
		}
		if rows := sync(t, f, "promoted_pages"); len(rows) != 1 || rows[0]["page_id"] != "pg1" || rows[0]["category"] != "Clothing store" {
			t.Fatalf("pages = %v", rows)
		}
		if rows := sync(t, f, "instagram_accounts"); len(rows) != 1 || rows[0]["instagram_account_id"] != "ig1" || rows[0]["media_count"] != 412.0 {
			t.Fatalf("instagram = %v", rows)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, call := range f.calls {
			if strings.HasPrefix(call, "GET /act_1/adimages?") && strings.Contains(call, "effective_status") {
				t.Fatalf("an edge without statuses was filtered on them: %s", call)
			}
		}
	})
	t.Run("reads each pixel's stats once, skipping the oldest partial hour", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		metaAccountObjects(f)
		rows := sync(t, f, "ads_pixel_stats")
		var got []string
		for _, row := range rows {
			got = append(got, fmt.Sprint(row["pixel_id"], " ", row["aggregation"], " ", row["start_time"], " ", row["value"], " ", row["count"]))
		}
		if !slices.Equal(got, []string{"px7 event 2026-12-14T10:00:00+0000 PageView 120", "px7 event 2026-12-14T10:00:00+0000 Purchase 3",
			"px7 event 2026-12-14T11:00:00+0000 PageView 90"}) {
			t.Fatalf("stats = %v", got)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		var stats []url.Values
		for _, call := range f.calls {
			if path, query, _ := strings.Cut(call, "?"); path == "GET /px7/stats" {
				q, _ := url.ParseQuery(query)
				stats = append(stats, q)
			}
		}
		// 2026-12-14 12:00 UTC, and seven days minus one hour before it.
		if len(stats) != 1 || stats[0].Get("aggregation") != "event" || stats[0].Get("start_time") != "1796648400" || stats[0].Get("end_time") != "1797249600" {
			t.Fatalf("stats reads = %v", stats)
		}
	})
	t.Run("keeps stored pixel hours strictly before the next read", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		metaAccountObjects(f)
		var first rowSink
		table := Table{Name: "ads_pixel_stats"}
		k, src := f.serve(), metaSource(settings)
		if _, err := k.Sync(ctx, src, table, &first); err != nil {
			t.Fatal(err)
		}
		// Seven days later at 10:30 UTC, the provider can omit the 10:00
		// hour. Keep it and ask for the 11:00 hour again.
		metaAdsNow = func() time.Time { return metaTestNow.AddDate(0, 0, 7).Add(-90 * time.Minute) }
		f.stats["px7"] = []map[string]any{
			{"start_time": "2026-12-14T11:00:00+0000", "aggregation": "event", "data": []any{
				map[string]any{"value": "PageView", "count": json.Number("91")}}},
		}
		var next pixelWindowSink
		if _, err := k.Sync(ctx, src, table, &next); err != nil {
			t.Fatal(err)
		}
		old, err := ParseRowTime(first.rows[0]["start_time"].(string))
		if err != nil {
			t.Fatal(err)
		}
		boundary, err := ParseRowTime(first.rows[2]["start_time"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if before := next.cutoffs["px7"]; !old.Before(before) || !boundary.Equal(before) || next.column != "start_time" {
			t.Fatalf("keep before %v (%s), want %v on start_time", before, next.column, boundary)
		}
		if next.scope != "pixel_id" || len(next.cutoffs) != 1 {
			t.Fatalf("retention scope = %s %v", next.scope, next.cutoffs)
		}
		if len(next.rows) != 1 || next.rows[0]["start_time"] != first.rows[2]["start_time"] || next.rows[0]["count"] != 91.0 {
			t.Fatalf("refreshed stats = %v", next.rows)
		}
	})
	t.Run("a stats cursor page crossing the rolling boundary cannot replace an old hour", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		metaAccountObjects(f)
		f.pageSize = 1
		cross := metaTestNow.AddDate(0, 0, 7).Add(-time.Hour)
		var crossed atomic.Bool
		metaAdsNow = func() time.Time {
			if crossed.Load() {
				return cross.Add(5 * time.Second)
			}
			return cross.Add(-10 * time.Second)
		}
		f.stats["px7"] = []map[string]any{
			{"start_time": "2026-12-14T12:00:00+0000"},
			{"start_time": "2026-12-14T11:00:00+0000", "data": []any{
				map[string]any{"value": "PageView", "count": json.Number("3595")}}},
		}
		f.statsPage = func(q url.Values) {
			if q.Get("after") != "" {
				crossed.Store(true)
			}
		}
		var sink pixelWindowSink
		if _, err := f.serve().Sync(ctx, metaSource(settings), Table{Name: "ads_pixel_stats"}, &sink); err != nil {
			t.Fatal(err)
		}
		want := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
		if len(sink.rows) != 0 || !sink.cutoffs["px7"].Equal(want) {
			t.Fatalf("rows = %v, cutoff = %v; want no partial row and cutoff %v", sink.rows, sink.cutoffs, want)
		}
	})
	t.Run("a stats hour without its start fails the table", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		metaAccountObjects(f)
		f.stats["px7"] = []map[string]any{{"aggregation": "event", "data": []any{}}}
		if _, err := f.serve().Sync(ctx, metaSource(settings), Table{Name: "ads_pixel_stats"}, &rowSink{}); err == nil {
			t.Fatal("no error")
		}
	})
	t.Run("an edge the token may not read for one account is unavailable, and the rest are listed", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		metaAccountObjects(f)
		f.replies["GET /act_2/adspixels"] = slices.Repeat([]metaReply{{status: 403, body: metaError(200, 0, "(#200) Requires business_management permission to manage the object")}}, 2)
		f.replies["GET /act_1/instagram_accounts"] = []metaReply{{status: 400, body: metaError(100, 0, "(#100) Tried accessing nonexisting field (is_published)")}}
		d, err := f.serve().Discover(ctx, metaSource(settings))
		if err != nil {
			t.Fatal(err)
		}
		want := []Unavailable{
			{Name: "instagram_accounts", Reason: "Meta refused reading the instagram accounts of ad account act_1: (#100) Tried accessing nonexisting field (is_published)"},
			{Name: "ads_pixels", Reason: "Meta refused reading the ads pixels of ad account act_2: (#200) Requires business_management permission to manage the object"},
			{Name: "ads_pixel_stats", Reason: "it reads the ads pixels: Meta refused reading the ads pixels of ad account act_2: (#200) Requires business_management permission to manage the object"},
		}
		if !slices.Equal(d.Unavailable, want) {
			t.Fatalf("unavailable = %q", d.Unavailable)
		}
		names := tableNames(d)
		if slices.Contains(names, "ads_pixels") || slices.Contains(names, "ads_pixel_stats") || slices.Contains(names, "instagram_accounts") ||
			!slices.Contains(names, "ad_images") || !slices.Contains(names, "ad_labels") {
			t.Fatalf("tables = %v", names)
		}
		if p := findTable(t, d, "ad_images").Preview; len(p) != 2 || !strings.Contains(string(p[0]), `"hash":"h1"`) {
			t.Fatalf("images preview = %s", p)
		}
	})
	t.Run("a pixel whose stats the token may not read leaves the pixels listed", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		metaAccountObjects(f)
		f.replies["GET /px7/stats"] = []metaReply{{status: 403, body: metaError(10, 0, "(#10) Application does not have permission for this action")}}
		d, err := f.serve().Discover(ctx, metaSource(settings))
		if err != nil || len(d.Unavailable) != 1 || d.Unavailable[0].Name != "ads_pixel_stats" || !slices.Contains(tableNames(d), "ads_pixels") {
			t.Fatalf("unavailable %v, err %v", d.Unavailable, err)
		}
	})
	t.Run("an edge Meta deprecated or the app lacks the capability for is unavailable", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		metaAccountObjects(f)
		f.refuse = func(path string, _ url.Values) (int, string) {
			switch path {
			case "/act_1/advideos":
				return http.StatusBadRequest, metaError(3, 0, "(#3) Application does not have the capability to make this API call.")
			case "/act_2/promote_pages":
				return http.StatusBadRequest, metaError(12, 0, "(#12) promote_pages is deprecated")
			}
			return 0, ""
		}
		k := f.serve()
		for _, sync := range []bool{false, true} {
			src := metaSource(settings)
			src.ForSync = sync
			d, err := k.Discover(ctx, src)
			if err != nil || !slices.Equal(d.Unavailable, []Unavailable{
				{Name: "ad_videos", Reason: "Meta refused reading the ad videos of ad account act_1: (#3) Application does not have the capability to make this API call."},
				{Name: "promoted_pages", Reason: "Meta refused reading the promoted pages of ad account act_2: (#12) promote_pages is deprecated"}}) {
				t.Fatalf("unavailable %q, err %v", d.Unavailable, err)
			}
			if names := tableNames(d); !slices.Contains(names, "ad_images") || !slices.Contains(names, "ads_pixels") {
				t.Fatalf("tables = %v", names)
			}
		}
	})
	t.Run("an edge refused otherwise fails the test", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.replies["GET /act_1/adlabels"] = []metaReply{{status: 400, body: metaError(368, 0, "Temporarily blocked for policies violations")}}
		if _, err := f.serve().Discover(ctx, metaSource(settings)); metaRefusal(err) != "Meta has blocked this app for now: Temporarily blocked for policies violations" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a listing that fails part way fails the table", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		f.accounts = f.accounts[:1]
		f.replies["GET /act_1/adlabels"] = []metaReply{
			{status: 200, body: `{"data":[{"id":"l1"}],"paging":{"cursors":{"after":"1"},"next":"https://graph.facebook.com/next"}}`},
			{status: 400, body: metaError(100, 0, "(#100) Invalid cursor")}}
		var sink rowSink
		if _, err := f.serve().Sync(ctx, metaSource(settings), Table{Name: "ad_labels"}, &sink); err == nil {
			t.Fatalf("no error, rows %v", sink.rows)
		}
	})
}

// TestMetaAdsCatalogs: the chosen product catalogs and their items are
// tables, which a product report row's product_item_id joins; a catalog
// the token can't read is refused.
func TestMetaAdsCatalogs(t *testing.T) {
	ctx := context.Background()
	settings := `{"history_start":"2026-12-01","product_insights":true,"catalog_ids":["5501"]}`
	shop := func(f *metaFake) {
		f.accounts = f.accounts[:1]
		f.catalogs["5501"] = map[string]any{"id": "5501", "name": "Shop catalog", "vertical": "commerce", "product_count": json.Number("2"),
			"business": map[string]any{"id": "77", "name": "Shop"}}
		f.items["5501"] = []map[string]any{
			{"id": "4410001", "retailer_id": "shop_1_1", "name": "Shirt S", "price": "€19.90", "currency": "EUR", "availability": "in stock"},
			{"id": "4410002", "retailer_id": "shop_1_2", "name": "Shirt M", "price": "€19.90", "currency": "EUR", "availability": "out of stock"}}
	}
	t.Run("lists the catalogs' tables only when named, and joins product insights to their items", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		shop(f)
		k := f.serve()
		d, err := k.Discover(ctx, metaSource(`{"history_start":"2026-12-01","product_insights":true}`))
		if err != nil || slices.Contains(tableNames(d), "product_items") || slices.Contains(tableNames(d), "product_catalogs") {
			t.Fatalf("without catalogs: %v, %v", tableNames(d), err)
		}
		d, err = k.Discover(ctx, metaSource(settings))
		if err != nil {
			t.Fatal(err)
		}
		items := findTable(t, d, "product_items")
		if strings.Join(items.PrimaryKey, ",") != "product_id" || items.ForeignKeys[0] != foreignKey("catalog_id", "product_catalogs", "catalog_id") {
			t.Fatalf("items key %v, foreign keys %v", items.PrimaryKey, items.ForeignKeys)
		}
		if p := items.Preview; len(p) != 2 || !strings.Contains(string(p[1]), `"retailer_id":"shop_1_2"`) || !strings.Contains(string(p[1]), `"catalog_id":"5501"`) {
			t.Fatalf("items preview = %s", p)
		}
		if p := findTable(t, d, "product_catalogs").Preview; len(p) != 1 || !strings.Contains(string(p[0]), `"vertical":"commerce"`) {
			t.Fatalf("catalogs preview = %s", p)
		}
		products := findTable(t, d, "ad_insights_product_daily")
		if !slices.Contains(products.ForeignKeys, foreignKey("product_item_id", "product_items", "product_id")) {
			t.Fatalf("product foreign keys = %v", products.ForeignKeys)
		}
	})
	t.Run("writes each catalog and its items, page by page", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		shop(f)
		f.pageSize = 1
		var catalogs, items rowSink
		k := f.serve()
		if _, err := k.Sync(ctx, metaSource(settings), Table{Name: "product_catalogs"}, &catalogs); err != nil {
			t.Fatal(err)
		}
		if _, err := k.Sync(ctx, metaSource(settings), Table{Name: "product_items"}, &items); err != nil {
			t.Fatal(err)
		}
		if len(catalogs.rows) != 1 || catalogs.rows[0]["business_id"] != "77" || catalogs.rows[0]["product_count"] != 2.0 {
			t.Fatalf("catalogs = %v", catalogs.rows)
		}
		if len(items.rows) != 2 || items.rows[1]["retailer_id"] != "shop_1_2" || items.rows[1]["catalog_id"] != "5501" || items.rows[1]["product_id"] != "4410002" {
			t.Fatalf("items = %v", items.rows)
		}
		// The product report's row of the item, whichever way Meta writes
		// product_id, joins it by product_item_id.
		f.insights = []map[string]any{metaProduct("2026-12-03", "a1", "4410002", nil), metaProduct("2026-12-04", "a1", "4410002, Shirt M", nil),
			metaProduct("2026-12-05", "a1", "shop_1_2", nil)}
		var report rowSink
		if _, err := k.Sync(ctx, metaSource(settings), Table{Name: "ad_insights_product_daily"}, &report); err != nil {
			t.Fatal(err)
		}
		var joined []any
		for _, row := range report.rows {
			joined = append(joined, row["product_item_id"])
		}
		if !slices.Equal(joined, []any{"4410002", "4410002", nil}) {
			t.Fatalf("product_item_id = %v", joined)
		}
	})
	t.Run("an items page that fails part way fails the table", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		shop(f)
		f.replies["GET /5501/products"] = []metaReply{
			{status: 200, body: `{"data":[{"id":"4410001"}],"paging":{"cursors":{"after":"1"},"next":"https://graph.facebook.com/next"}}`},
			{status: 400, body: metaError(100, 0, "(#100) Invalid cursor")}}
		if _, err := f.serve().Sync(ctx, metaSource(settings), Table{Name: "product_items"}, &rowSink{}); err == nil {
			t.Fatal("no error")
		}
	})
	for name, c := range map[string]struct {
		reply metaReply
		want  string
	}{
		"a catalog the system user isn't assigned": {metaReply{status: 400, body: metaError(100, 33, "Unsupported get request")},
			"the system user can't read product catalog 5501; assign it the catalog in Business settings › Data sources › Catalogs and generate " +
				"its token with the catalog_management permission, or remove the catalog from this connector"},
		"a token without catalog_management": {metaReply{status: 403, body: metaError(200, 0, "(#200) Requires catalog_management permission")},
			"the system user can't read product catalog 5501; assign it the catalog in Business settings › Data sources › Catalogs and generate " +
				"its token with the catalog_management permission, or remove the catalog from this connector"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			metaClock(t)
			f := newMetaFake(t)
			shop(f)
			f.replies["GET /5501"] = []metaReply{c.reply}
			if _, err := f.serve().Discover(ctx, metaSource(settings)); metaRefusal(err) != c.want {
				t.Fatalf("err = %v", err)
			}
		})
	}
	t.Run("an unknown catalog is refused", func(t *testing.T) {
		metaClock(t)
		f := newMetaFake(t)
		shop(f)
		if _, err := f.serve().Discover(ctx, metaSource(`{"history_start":"2026-12-01","catalog_ids":["5599"]}`)); !strings.HasPrefix(metaRefusal(err),
			"the system user can't read product catalog 5599;") {
			t.Fatalf("err = %v", err)
		}
	})
}

// TestMetaAdsProductMonths: a deeper product window reads one day a
// report from its first month's first day, and says what it costs.
func TestMetaAdsProductMonths(t *testing.T) {
	ctx := context.Background()
	metaClock(t)
	f := newMetaFake(t)
	f.accounts = f.accounts[:1]
	settings := `{"history_start":"2024-12-14","product_insights":true,"product_months":6}`
	var sink rowSink
	if _, err := f.serve().Sync(ctx, metaSource(settings), Table{Name: "ad_insights_product_daily"}, &sink); err != nil {
		t.Fatal(err)
	}
	reports := f.reports("product_id")
	if len(reports) != 167 || reports[0] != "1 2026-07-01..2026-07-01" || reports[166] != "1 2026-12-14..2026-12-14" {
		t.Fatalf("%d reports: %v ... %v", len(reports), reports[:1], reports[len(reports)-1:])
	}
	if len(sink.kept) != 19 || sink.kept[18] != "account_month=1:2026-06" {
		t.Fatalf("kept = %v", sink.kept)
	}
	d, err := f.serve().Discover(ctx, metaSource(settings))
	if err != nil || !slices.Contains(d.Warnings, "catalog product insights read 6 months, one report a day: every daily full read builds 167 reports "+
		"for each ad account again, which can take hours; fewer months read faster") {
		t.Fatalf("warnings %q, err %v", d.Warnings, err)
	}
}
