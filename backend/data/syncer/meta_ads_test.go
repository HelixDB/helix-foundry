package syncer

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// metaAdsBusiness is a Meta ad account a test edits between syncs: one
// account (1) with one campaign, ad set, ad (a1) and creative, and a1's
// spend by day, each day's report rows built from it.
type metaAdsBusiness struct {
	mu    sync.Mutex
	spend map[string]string
	// products is how many catalog products an ad's day has, 2 when 0.
	products int
	pixels   map[string][]string
	// fail is the breakdowns of the reports that fail to start, "" none.
	fail              string
	denyAccountFields bool
	denyField         string // refused wherever a request asks for it
	badAccountToken   bool
	campaignName      string
	runs              []url.Values
	reports           []string // "<breakdowns>|<since>..<until>", as started
}

func (b *metaAdsBusiness) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer sk_test_abc" {
			t.Errorf("%s %s with %q", r.Method, r.URL, r.Header.Get("Authorization"))
		}
		_ = r.ParseForm()
		path := strings.TrimPrefix(r.URL.Path, "/v27.0")
		list := func(rows ...string) { _, _ = fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(rows, ",")) }
		switch {
		case path == "/me":
			_, _ = w.Write([]byte(`{"id":"42","name":"Foundry reader"}`))
		case path == "/me/permissions":
			list(`{"permission":"ads_read","status":"granted"}`)
		case path == "/act_1" && b.badAccountToken && strings.Contains(r.Form.Get("fields"), "is_personal"):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":190,"message":"Expired token"}}`))
		case b.denyField != "" && strings.Contains(r.Form.Get("fields"), b.denyField):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"error":{"code":100,"message":"Tried accessing nonexisting field (%s)"}}`, b.denyField)
		case (path == "/me/adaccounts" || path == "/act_1") && b.denyAccountFields && strings.Contains(r.Form.Get("fields"), "is_personal"):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":100,"message":"Tried accessing nonexisting field (is_personal) on node type (AdAccount)"}}`))
		case path == "/act_1":
			_, _ = w.Write([]byte(`{"account_id":"1","id":"act_1","name":"Shop","currency":"EUR","is_personal":1}`))
		case path == "/me/adaccounts":
			list(`{"account_id":"1","id":"act_1","name":"Shop","currency":"EUR"}`)
		case path == "/act_1/insights" && r.Method == http.MethodGet:
			list()
		case path == "/act_1/adspixels":
			var rows []string
			for _, pixel := range slices.Sorted(maps.Keys(b.pixels)) {
				rows = append(rows, fmt.Sprintf(`{"id":%q}`, pixel))
			}
			list(rows...)
		case strings.HasSuffix(path, "/stats"):
			list(b.pixels[strings.TrimSuffix(strings.TrimPrefix(path, "/"), "/stats")]...)
		case path == "/act_1/campaigns":
			list(fmt.Sprintf(`{"id":"c1","account_id":"1","name":%q,"effective_status":"ACTIVE"}`, cmp.Or(b.campaignName, "Spring")))
		case path == "/act_1/adsets":
			list(`{"id":"s1","campaign_id":"c1","account_id":"1","name":"Women"}`)
		case path == "/act_1/ads":
			list(`{"id":"a1","adset_id":"s1","campaign_id":"c1","account_id":"1","creative":{"id":"cr1"},"name":"Hero"}`)
		case path == "/":
			_, _ = w.Write([]byte(`{"cr1":{"id":"cr1","account_id":"1","name":"Hero","body":"Shop now"}}`))
		case path == "/act_1/insights" && b.fail != "" && r.PostForm.Get("breakdowns") == b.fail:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":100,"message":"no"}}`))
		case path == "/act_1/insights":
			b.runs = append(b.runs, r.PostForm)
			var span struct{ Since, Until string }
			_ = json.Unmarshal([]byte(r.PostForm.Get("time_range")), &span)
			b.reports = append(b.reports, r.PostForm.Get("breakdowns")+"|"+span.Since+".."+span.Until)
			_, _ = fmt.Fprintf(w, `{"report_run_id":"%d"}`, 7000+len(b.runs))
		case strings.HasSuffix(path, "/insights"):
			var n int
			_, _ = fmt.Sscanf(path, "/%d/insights", &n)
			form := b.runs[n-7001]
			var span struct{ Since, Until string }
			_ = json.Unmarshal([]byte(form.Get("time_range")), &span)
			var rows []string
			for _, day := range slices.Sorted(maps.Keys(b.spend)) {
				if day < span.Since || day > span.Until {
					continue
				}
				row := fmt.Sprintf(`"account_id":"1","campaign_id":"c1","adset_id":"s1","ad_id":"a1","date_start":%q,"date_stop":%q,`+
					`"spend":%q,"impressions":"100","actions":[{"action_type":"omni_purchase","value":"2","7d_click":"2"}]`, day, day, b.spend[day])
				switch form.Get("breakdowns") {
				case "age,gender":
					row += `,"age":"25-34","gender":"female"`
				case "country":
					row += `,"country":"DE"`
				case "region":
					for _, region := range []string{"Bavaria", "Hamburg"} {
						rows = append(rows, "{"+row+fmt.Sprintf(`,"region":%q}`, region))
					}
					row += `,"region":"Berlin"`
				case "publisher_platform,platform_position":
					row += `,"publisher_platform":"instagram","platform_position":"feed"`
				case "product_id":
					// The ad's day's catalog products, two unless set.
					for p := cmp.Or(b.products, 2); p > 1; p-- {
						rows = append(rows, "{"+row+fmt.Sprintf(`,"product_id":"sku-%d"}`, p))
					}
					row += `,"product_id":"sku-1"`
				}
				rows = append(rows, "{"+row+"}")
			}
			list(rows...)
		default:
			_, _ = w.Write([]byte(`{"id":"run","async_status":"Job Completed","async_percent_completion":100}`))
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// took are the reports started since the last call.
func (b *metaAdsBusiness) took() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	took := b.reports
	b.reports = nil
	return took
}

func metaAdsFixture(t *testing.T, code, settings string, b *metaAdsBusiness) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "meta_ads", settings, plan{code: code})
	endpoints := connector.DefaultEndpoints()
	endpoints.Meta = b.serve(t)
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	return f
}

var metaAdsTableNames = []string{"ad_accounts", "ad_actions_daily", "ad_creatives", "ad_images", "ad_insights_age_gender_daily",
	"ad_insights_country_daily", "ad_insights_daily", "ad_insights_placement_daily", "ad_labels", "ad_sets", "ad_videos", "ads",
	"ads_pixel_stats", "ads_pixels", "campaigns", "instagram_accounts", "promoted_pages"}

// metaAdsDay is the UTC day days from today.
func metaAdsDay(days int) string { return time.Now().UTC().AddDate(0, 0, days).Format(time.DateOnly) }

func TestMetaAdsPixelStatsKeepOnlyVisiblePixels(t *testing.T) {
	old, recent := metaAdsDay(-8)+"T12:00:00+0000", metaAdsDay(-1)+"T12:00:00+0000"
	hour := func(at string, count int) string {
		return fmt.Sprintf(`{"start_time":%q,"aggregation":"event","data":[{"value":"PageView","count":%d}]}`, at, count)
	}
	b := &metaAdsBusiness{pixels: map[string][]string{
		"101": {hour(old, 1), hour(recent, 2)},
		"102": {hour(old, 9)},
	}}
	f := metaAdsFixture(t, "free", `{"history_start":"2020-01-01"}`, b)
	f.run(t, "sync-1")
	snapshot := func() []string {
		t.Helper()
		return lines(t, f.snapshots.objects[f.store.tables["ads_pixel_stats"].S3Key])
	}
	if got := snapshot(); len(got) != 3 {
		t.Fatalf("first snapshot = %v", got)
	}
	b.mu.Lock()
	b.pixels = map[string][]string{"101": {hour(recent, 3)}}
	b.mu.Unlock()
	f.run(t, "sync-2")
	byHour := map[string]int{}
	for _, line := range snapshot() {
		var row struct {
			Pixel string `json:"pixel_id"`
			Start string `json:"start_time"`
			Count int    `json:"count"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		if row.Pixel != "101" {
			t.Fatalf("retained invisible pixel %s", row.Pixel)
		}
		byHour[row.Start] = row.Count
	}
	if want := map[string]int{old: 1, recent: 3}; !maps.Equal(want, byHour) {
		t.Fatalf("hours = %v, want %v", byHour, want)
	}
}

// TestMetaAdsSyncs runs Meta Ads through the syncer on each plan. Free reads
// every table in full on every sync, and keeps the stored days of the
// months Meta no longer serves, from the history start's month on, of the
// accounts it reads. Pro reads every table in full first, then reads the
// last 30 days of insights again: an edited day is replaced and a new one
// joins, and the object tables are read in full in the same sync.
func TestMetaAdsSyncs(t *testing.T) {
	t.Run("free reads in full and keeps the months Meta no longer serves", func(t *testing.T) {
		b := &metaAdsBusiness{spend: map[string]string{metaAdsDay(-40): "4.00", metaAdsDay(-1): "1.50"}}
		f := metaAdsFixture(t, "free", `{"history_start":"2020-01-01"}`, b)
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || !slices.Equal(slices.Sorted(maps.Keys(f.store.tables)), metaAdsTableNames) {
			t.Fatalf("mode = %s, tables = %v", res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
		}
		// Every report is of a month Meta serves, none of the history start's.
		took := b.took()
		if joined := strings.Join(took, " "); len(took) < 5*12 || !strings.Contains(joined, ".."+metaAdsDay(0)) || strings.Contains(joined, "|2020-") {
			t.Fatalf("reports = %v", took)
		}
		// Days Foundry read years ago, which Meta no longer serves: one of a
		// month the history start's covers, one before it, and one of an
		// account the connector no longer reads.
		table := f.store.tables["ad_insights_daily"]
		var stored bytes.Buffer
		zw := gzip.NewWriter(&stored)
		for _, row := range append(lines(t, f.snapshots.objects[table.S3Key]),
			`{"account_id":"1","account_month":"1:2021-01","ad_id":"a0","date":"2021-01-15","spend":9}`,
			`{"account_id":"1","account_month":"1:2019-12","ad_id":"a0","date":"2019-12-15","spend":9}`,
			`{"account_id":"9","account_month":"9:2021-01","ad_id":"z0","date":"2021-01-15","spend":9}`) {
			_, _ = zw.Write([]byte(row + "\n"))
		}
		_ = zw.Close()
		f.snapshots.objects[table.S3Key] = stored.Bytes()

		b.mu.Lock()
		b.spend[metaAdsDay(-1)] = "2.50"
		b.mu.Unlock()
		if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncFull || !slices.Contains(res.Changed, "ad_insights_daily") {
			t.Fatalf("mode = %s, changed %v", res.Mode, res.Changed)
		}
		var got []string
		for _, line := range f.snapshotRows(t, "ad_insights_daily") {
			var row struct {
				AdID  string  `json:"ad_id"`
				Date  string  `json:"date"`
				Spend float64 `json:"spend"`
			}
			_ = json.Unmarshal([]byte(line), &row)
			got = append(got, fmt.Sprintf("%s %s %g", row.AdID, row.Date, row.Spend))
		}
		slices.Sort(got)
		if want := []string{"a0 2021-01-15 9", "a1 " + metaAdsDay(-40) + " 4", "a1 " + metaAdsDay(-1) + " 2.5"}; !slices.Equal(got, want) {
			t.Fatalf("rows = %v, want %v", got, want)
		}
		if rows := f.snapshotRows(t, "ad_actions_daily"); len(rows) != 2 || !strings.Contains(rows[0], `"action_type":"omni_purchase"`) {
			t.Fatalf("actions = %v", rows)
		}
	})

	t.Run("pro reads the last 30 days of insights again between full reads", func(t *testing.T) {
		b := &metaAdsBusiness{spend: map[string]string{metaAdsDay(-25): "3.00", metaAdsDay(-1): "1.50"}}
		f := metaAdsFixture(t, "pro", fmt.Sprintf(`{"history_start":%q}`, metaAdsDay(-60)), b)
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || len(f.store.tables) != len(metaAdsTableNames) {
			t.Fatalf("mode = %s, tables = %v", res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
		}
		b.took()
		if f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatal("the full read stored no change cursor")
		}
		b.mu.Lock()
		b.spend[metaAdsDay(-1)], b.spend[metaAdsDay(0)] = "2.50", "0.75"
		b.mu.Unlock()
		res := f.run(t, "sync-2")
		if res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "ad_insights_country_daily") {
			t.Fatalf("mode = %s, changed %v", res.Mode, res.Changed)
		}
		// Each insights table reads the last 30 days again, from the day before
		// the cursor's at the earliest.
		took := b.took()
		reread := "|" + metaAdsDay(-30) + ".." + metaAdsDay(0)
		if len(took) != 5 || !strings.HasSuffix(took[0], reread) {
			t.Fatalf("reports = %v, want each ending %s", took, reread)
		}
		rows := f.snapshotRows(t, "ad_insights_country_daily")
		if len(rows) != 3 || !strings.Contains(strings.Join(rows, "\n"), `"spend":2.5`) || strings.Contains(strings.Join(rows, "\n"), `"spend":1.5`) {
			t.Fatalf("country rows = %v", rows)
		}
	})
}

func TestMetaAdsAccountProjectionFailureKeepsSnapshot(t *testing.T) {
	day := metaAdsDay(-1)
	b := &metaAdsBusiness{spend: map[string]string{day: "1.50"}}
	f := metaAdsFixture(t, "free", fmt.Sprintf(`{"history_start":%q,"ad_account_ids":["1"]}`, day), b)
	f.run(t, "sync-1")
	old := f.store.tables["ad_accounts"].S3Key
	if rows := f.snapshotRows(t, "ad_accounts"); len(rows) != 1 || !strings.Contains(rows[0], `"is_personal":1`) {
		t.Fatalf("extended account projection missing: %v", rows)
	}
	b.mu.Lock()
	b.denyAccountFields, b.campaignName, b.spend[day] = true, "Updated", "2.25"
	b.mu.Unlock()
	_, err := f.syncer.Run(context.Background(), newSync("sync-2"))
	if fl := failure(t, err); !fl.TablesFailed {
		t.Fatalf("wanted table-only failure, got %+v", fl)
	}
	if a := f.store.tables["ad_accounts"]; a.S3Key != old || a.SyncID != "sync-1" {
		t.Fatalf("account snapshot replaced: %+v", a)
	}
	for table, want := range map[string]string{"campaigns": `"name":"Updated"`, "ad_insights_daily": `"spend":2.25`} {
		if f.store.tables[table].SyncID != "sync-2" || !strings.Contains(strings.Join(f.snapshotRows(t, table), "\n"), want) {
			t.Fatalf("%s did not publish fresh rows", table)
		}
	}
	campaigns := metaAdsFixture(t, "free", fmt.Sprintf(`{"history_start":%q,"ad_account_ids":["1"]}`, day), b)
	campaigns.store.connectors["conn-1"].ExcludedTables = slices.DeleteFunc(slices.Clone(metaAdsTableNames), func(name string) bool { return name == "campaigns" })
	campaigns.run(t, "campaigns-only")
	if len(campaigns.store.tables) != 1 || campaigns.store.tables["campaigns"].SyncID != "campaigns-only" {
		t.Fatal("campaigns-only run did not publish its selected table")
	}

	b.mu.Lock()
	b.badAccountToken = true
	b.mu.Unlock()
	_, err = f.syncer.Run(context.Background(), newSync("sync-3"))
	var auth *connector.AuthError
	if !errors.As(err, &auth) || failure(t, err).TablesFailed {
		t.Fatalf("expected a typed connector-wide auth error: %v", err)
	}
}

// TestMetaAdsRefusedFieldFailsItsTableAlone refuses one field of a table every
// other table is read after: the table keeps its snapshot, named with Meta's
// reason, and the others, the insights too, publish.
func TestMetaAdsRefusedFieldFailsItsTableAlone(t *testing.T) {
	for table, field := range map[string]string{"campaigns": "topline_id", "ad_sets": "value_rule_set_id", "ads": "display_sequence",
		"ad_creatives": "source_instagram_media_id"} {
		t.Run(table, func(t *testing.T) {
			day := metaAdsDay(-1)
			b := &metaAdsBusiness{spend: map[string]string{day: "1.50"}}
			f := metaAdsFixture(t, "free", fmt.Sprintf(`{"history_start":%q,"ad_account_ids":["1"]}`, day), b)
			f.run(t, "sync-1")
			old := f.store.tables[table].S3Key
			b.mu.Lock()
			b.denyField, b.spend[day] = field, "2.25"
			b.mu.Unlock()
			_, err := f.syncer.Run(context.Background(), newSync("sync-2"))
			if fl := failure(t, err); !fl.TablesFailed || !strings.Contains(err.Error(), "table "+table+" can't be synced") || !strings.Contains(err.Error(), field) {
				t.Fatalf("wanted a failure of %s naming %s, got %v", table, field, err)
			}
			if a := f.store.tables[table]; a.S3Key != old || a.SyncID != "sync-1" {
				t.Fatalf("snapshot replaced: %+v", a)
			}
			if f.store.tables["ad_insights_daily"].SyncID != "sync-2" || !strings.Contains(strings.Join(f.snapshotRows(t, "ad_insights_daily"), "\n"), `"spend":2.25`) {
				t.Fatal("ad_insights_daily did not publish fresh rows")
			}
		})
	}
}

// TestMetaAdsBreakdownSyncs runs a connector that chose the region
// breakdown on Pro: its table is read in full with the others, each
// region of an ad's day a row, and a change read reads its last 30 days
// again, replacing a day read again rather than adding to it.
func TestMetaAdsBreakdownSyncs(t *testing.T) {
	b := &metaAdsBusiness{spend: map[string]string{metaAdsDay(-25): "3.00", metaAdsDay(-1): "1.50"}}
	f := metaAdsFixture(t, "pro", fmt.Sprintf(`{"history_start":%q,"breakdowns":["region"]}`, metaAdsDay(-60)), b)
	want := append(slices.Clone(metaAdsTableNames), "ad_insights_region_daily")
	slices.Sort(want)
	if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || !slices.Equal(slices.Sorted(maps.Keys(f.store.tables)), want) {
		t.Fatalf("mode = %s, tables = %v", res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
	}
	if rows := f.snapshotRows(t, "ad_insights_region_daily"); len(rows) != 6 {
		t.Fatalf("region rows = %v", rows)
	}
	b.took()
	b.mu.Lock()
	b.spend[metaAdsDay(-1)] = "2.50"
	b.mu.Unlock()
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "ad_insights_region_daily") {
		t.Fatalf("mode = %s, changed %v", res.Mode, res.Changed)
	}
	if took := b.took(); len(took) != 6 || !slices.Contains(took, "region|"+metaAdsDay(-30)+".."+metaAdsDay(0)) {
		t.Fatalf("reports = %v", took)
	}
	rows := strings.Join(f.snapshotRows(t, "ad_insights_region_daily"), "\n")
	if strings.Count(rows, `"region":"Berlin"`) != 2 || strings.Count(rows, `"spend":2.5`) != 3 || strings.Contains(rows, `"spend":1.5`) {
		t.Fatalf("region rows = %s", rows)
	}
}

// TestMetaAdsFullReadResumes retries a full read that failed at a later
// table: the tables read in full are kept, the rest are read.
func TestMetaAdsFullReadResumes(t *testing.T) {
	b := &metaAdsBusiness{spend: map[string]string{metaAdsDay(-25): "3.00", metaAdsDay(-1): "1.50"}, fail: "country"}
	f := metaAdsFixture(t, "pro", fmt.Sprintf(`{"history_start":%q}`, metaAdsDay(-60)), b)
	if _, err := f.syncer.Run(context.Background(), newSync("sync-1")); err == nil {
		t.Fatal("the read did not fail")
	}
	b.took()
	b.mu.Lock()
	b.fail = ""
	b.mu.Unlock()
	// date the first attempt's cursor back, to tell it from the retry's
	c := f.store.connectors["conn-1"]
	since := `"since":"` + metaAdsDay(0) + `"`
	first := `"since":"` + metaAdsDay(-3) + `"`
	if !strings.Contains(string(c.ChangeCursor), since) {
		t.Fatalf("cursor = %s", c.ChangeCursor)
	}
	c.ChangeCursor = json.RawMessage(strings.Replace(string(c.ChangeCursor), since, first, 1))
	if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || len(f.store.tables) != len(metaAdsTableNames) {
		t.Fatalf("mode = %s, tables = %v", res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
	}
	took := strings.Join(b.took(), " ")
	// of the two reports without a breakdown only ad_actions_daily is left
	if !strings.Contains(took, "country|") || strings.Count(" "+took, " |") != 1 || strings.Contains(took, "age,gender|") {
		t.Fatalf("reports = %v", took)
	}
	if got := string(c.ChangeCursor); !strings.Contains(got, first) || connector.FullReadResumeOf(c.ChangeCursor) != nil {
		t.Fatalf("cursor = %s", got)
	}
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
}

// TestMetaAdsProductInsightsSyncs runs a connector that chose catalog
// product insights on Pro: the full read reads its table one day a report
// from the first of the month before today's, and a change read never
// reads it (the daily reconcile does), keeping its rows.
func TestMetaAdsProductInsightsSyncs(t *testing.T) {
	b := &metaAdsBusiness{spend: map[string]string{metaAdsDay(-25): "3.00", metaAdsDay(-1): "1.50"}}
	f := metaAdsFixture(t, "pro", fmt.Sprintf(`{"history_start":%q,"product_insights":true}`, metaAdsDay(-60)), b)
	want := append(slices.Clone(metaAdsTableNames), "ad_insights_product_daily")
	slices.Sort(want)
	if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || !slices.Equal(slices.Sorted(maps.Keys(f.store.tables)), want) {
		t.Fatalf("mode = %s, tables = %v", res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
	}
	now := time.Now().UTC()
	window := time.Date(now.Year(), now.Month()-1, 1, 0, 0, 0, 0, time.UTC)
	var products []string
	for _, r := range b.took() {
		if breakdowns, span, _ := strings.Cut(r, "|"); breakdowns == "product_id" {
			products = append(products, span)
		}
	}
	days := int(now.Truncate(24*time.Hour).Sub(window).Hours()/24) + 1
	if len(products) != days || products[0] != window.Format(time.DateOnly)+".."+window.Format(time.DateOnly) {
		t.Fatalf("%d product reports, want %d from %s: %v", len(products), days, window.Format(time.DateOnly), products)
	}
	rows := f.snapshotRows(t, "ad_insights_product_daily")
	joined := strings.Join(rows, "\n")
	if len(rows) != 4 || !strings.Contains(joined, `"product_id":"sku-1"`) || !strings.Contains(joined, `"product_id":"sku-2"`) {
		t.Fatalf("product rows = %v", rows)
	}
	res := f.run(t, "sync-2")
	if res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	took := b.took()
	if len(took) != 5 || slices.ContainsFunc(took, func(r string) bool { return strings.HasPrefix(r, "product_id|") }) {
		t.Fatalf("reports = %v", took)
	}
	if rows := f.snapshotRows(t, "ad_insights_product_daily"); len(rows) != 4 {
		t.Fatalf("product rows after a change read = %v", rows)
	}
}

// TestMetaAdsProductLimitSyncs: a day where an ad reaches the most catalog
// products Meta returns fails ad_insights_product_daily alone. The other
// tables sync and the cursor moves on; the product table keeps what it
// held, and is read in full again no sooner than its next reconcile.
func TestMetaAdsProductLimitSyncs(t *testing.T) {
	const capped = "table ad_insights_product_daily keeps what it held: Meta returned 1000 catalog products for ad a1 of ad account act_1 on "
	settings := fmt.Sprintf(`{"history_start":%q,"product_insights":true}`, metaAdsDay(-60))
	t.Run("pro: after a full read, a reconcile that meets the limit fails the table alone", func(t *testing.T) {
		b := &metaAdsBusiness{spend: map[string]string{metaAdsDay(-25): "3.00", metaAdsDay(-1): "1.50"}}
		f := metaAdsFixture(t, "pro", settings, b)
		f.syncer.MaxRows = 100_000
		f.run(t, "sync-1")
		b.took()
		b.mu.Lock()
		b.products, b.spend[metaAdsDay(-1)] = 1000, "2.25"
		b.mu.Unlock()
		// Its reconcile is due.
		long := time.Now().Add(-48 * time.Hour)
		f.store.tables["ad_insights_product_daily"].ReconciledAt = &long
		res, err := f.syncer.Run(context.Background(), newSync("sync-2"))
		fl := failure(t, err)
		if fl.Permanent || !fl.TablesFailed || !strings.HasPrefix(fl.Message, capped+metaAdsDay(-25)) ||
			!strings.HasSuffix(fl.Message, "or turn off Catalog product insights to stop reading it; the other tables synced") ||
			res.Mode != model.ConnectorSyncChanges {
			t.Fatalf("mode = %s, failure = %+v", res.Mode, fl)
		}
		products := f.store.tables["ad_insights_product_daily"]
		if daily := f.store.tables["ad_insights_daily"]; daily.SyncID != "sync-2" || products.SyncID != "sync-1" || !overLimit(products) ||
			!strings.Contains(strings.Join(f.snapshotRows(t, "ad_insights_daily"), "\n"), `"spend":2.25`) {
			t.Fatalf("daily %+v, products %+v", daily, products)
		}
		if rows := f.snapshotRows(t, "ad_insights_product_daily"); len(rows) != 4 {
			t.Fatalf("product rows = %d", len(rows))
		}
		// Not due again: the next change read reads no product report, and fails nothing.
		b.took()
		res, err = f.syncer.Run(context.Background(), newSync("sync-3"))
		if err != nil || res.Mode != model.ConnectorSyncChanges ||
			slices.ContainsFunc(b.took(), func(r string) bool { return strings.HasPrefix(r, "product_id|") }) {
			t.Fatalf("sync-3 = (%+v, %v)", res, err)
		}
	})
	// Nothing stored would say the cursor covers a followed table that never
	// synced, so its first full read meeting the limit fails the sync for
	// good, naming the way out; the tables read before it are kept.
	t.Run("pro: a first full read that meets the limit pauses the connector", func(t *testing.T) {
		b := &metaAdsBusiness{spend: map[string]string{metaAdsDay(-1): "1.50"}, products: 1000}
		f := metaAdsFixture(t, "pro", settings, b)
		f.syncer.MaxRows = 100_000
		_, err := f.syncer.Run(context.Background(), newSync("sync-1"))
		if fl := failure(t, err); !fl.Permanent || fl.TablesFailed || !strings.HasPrefix(fl.Message, capped+metaAdsDay(-1)) {
			t.Fatalf("failure = %+v", fl)
		}
		if f.store.tables["ad_insights_product_daily"] != nil || f.store.tables["ad_insights_daily"] == nil {
			t.Fatalf("tables = %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
	})
	t.Run("free: the other tables sync and the product table is left out", func(t *testing.T) {
		b := &metaAdsBusiness{spend: map[string]string{metaAdsDay(-1): "1.50"}, products: 1000}
		f := metaAdsFixture(t, "free", settings, b)
		f.syncer.MaxRows = 100_000
		_, err := f.syncer.Run(context.Background(), newSync("sync-1"))
		if fl := failure(t, err); fl.Permanent || !fl.TablesFailed || !strings.HasPrefix(fl.Message, capped+metaAdsDay(-1)) {
			t.Fatalf("failure = %+v", fl)
		}
		if !slices.Equal(slices.Sorted(maps.Keys(f.store.tables)), metaAdsTableNames) {
			t.Fatalf("tables = %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
	})
}

// TestMetaAdsLiveSyncs runs a real ad account through the syncer on Pro: a
// full read, then a change read of the last 30 days, which Meta answers
// with the same days. It runs only with FOUNDRY_LIVE_META_ADS, as the
// connector's live test (connector/meta_ads_live_test.go) describes, and
// edits nothing.
func TestMetaAdsLiveSyncs(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_META_ADS")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_META_ADS is not set")
	}
	var account struct {
		Token        string         `json:"token"`
		AdAccountIDs []string       `json:"ad_account_ids"`
		HistoryStart string         `json:"history_start"`
		Seeded       map[string]int `json:"seeded"`
	}
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.Token == "" {
		t.Fatalf("FOUNDRY_LIVE_META_ADS: %v", err)
	}
	settings, _ := json.Marshal(map[string]any{"ad_account_ids": account.AdAccountIDs,
		"history_start": cmp.Or(account.HistoryStart, metaAdsDay(-90))})
	f := newFixture(t, "http://unused", "meta_ads", string(settings), plan{code: "pro"})
	f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	f.syncer.MaxRows, f.syncer.MaxBytes = 2_000_000, 1<<30
	conn := f.store.connectors["conn-1"]
	var err error
	if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal([]byte(account.Token), connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || !slices.Equal(slices.Sorted(maps.Keys(f.store.tables)), metaAdsTableNames) {
		t.Fatalf("mode = %s, tables = %v", res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
	}
	for table, least := range account.Seeded {
		if got := f.store.tables[table]; got == nil || got.RowCount < int64(least) {
			t.Errorf("%s holds %v rows, want at least %d", table, got, least)
		}
	}
	before := f.store.tables["ad_insights_daily"].RowCount
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	if after := f.store.tables["ad_insights_daily"].RowCount; after < before {
		t.Fatalf("a change read left %d insights rows of %d", after, before)
	}
}
