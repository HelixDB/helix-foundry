package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// googleAdsAccount is a Google Ads account a test edits between syncs: one
// campaign, its name and its clicks by day. It counts the reads of
// campaign_daily from the first day of history (full reads). With
// keywords, one keyword has a day of its own every day of the last year;
// keywordFirst is the earliest day a read of them asked for.
type googleAdsAccount struct {
	mu           sync.Mutex
	name         string
	clicks       map[string]int
	full         int
	keywords     bool
	keywordFirst string
	// shopping are the Shopping product rows of every query of them.
	shopping []string
	// spans are the date ranges of the queries asked.
	spans []string
	// refused is a selected field Google rejects in the campaign report.
	refused string
	// large is a selected field whose queries' answers are over 64 MB.
	large string
}

// googleAdsStart is the first day of history the syncer tests keep.
func googleAdsStart() string { return time.Now().UTC().AddDate(-1, 0, 0).Format(time.DateOnly) }

var googleAdsBetween = regexp.MustCompile(`segments\.date BETWEEN '([0-9-]+)' AND '([0-9-]+)'`)

func (a *googleAdsAccount) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/token":
			_, _ = io.WriteString(w, `{"access_token":"tok","token_type":"Bearer","expires_in":3599}`)
			return
		case r.Header.Get("Authorization") != "Bearer tok":
			w.WriteHeader(http.StatusUnauthorized)
			return
		case r.URL.Path == "/v26/customers:listAccessibleCustomers":
			_, _ = io.WriteString(w, `{"resourceNames":["customers/2222222222"]}`)
			return
		case r.URL.Path != "/v26/customers/2222222222/googleAds:searchStream" && r.URL.Path != "/v26/customers/2222222222/googleAds:search":
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		var rows []string
		days := googleAdsBetween.FindStringSubmatch(body.Query)
		if days != nil {
			a.spans = append(a.spans, days[1]+".."+days[2])
		}
		from := body.Query[strings.Index(body.Query, " FROM ")+6:]
		if a.refused != "" && strings.HasPrefix(from, "campaign WHERE") && strings.Contains(body.Query, a.refused) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `[{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"Request contains an invalid argument.",`+
				`"details":[{"@type":"type.googleapis.com/google.ads.googleads.v26.errors.GoogleAdsFailure",`+
				`"errors":[{"errorCode":{"queryError":"UNRECOGNIZED_FIELD"},"message":"Unrecognized field in the query."}]}]}}]`)
			return
		}
		if a.large != "" && strings.Contains(body.Query, a.large) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED"}}`)
			return
		}
		switch {
		case strings.HasPrefix(from, "customer"):
			rows = []string{`{"customer":{"id":"2222222222","descriptiveName":"Acme Shoes","status":"ENABLED"}}`}
		case strings.HasPrefix(from, "campaign WHERE") && strings.Contains(body.Query, "metrics.view_through_conversions"):
			// A full read of campaign_daily, not of its days by device.
			if days[1] == googleAdsStart() && !strings.Contains(body.Query, "segments.device") && strings.HasSuffix(r.URL.Path, "searchStream") {
				a.full++
			}
			for _, day := range slices.Sorted(maps.Keys(a.clicks)) {
				if day >= days[1] && day <= days[2] {
					audible := ""
					if strings.Contains(body.Query, "metrics.active_view_audible_impressions") {
						audible = fmt.Sprintf(`,"activeViewAudibleImpressions":"%d"`, 10*a.clicks[day])
					}
					rows = append(rows, fmt.Sprintf(`{"campaign":{"id":"9001"},"segments":{"date":%q,"device":"DESKTOP"},"metrics":{"clicks":"%d"%s}}`, day, a.clicks[day], audible))
				}
			}
		case strings.HasPrefix(from, "shopping_performance_view"):
			for _, row := range a.shopping {
				var r struct {
					Segments struct{ Date string } `json:"segments"`
				}
				_ = json.Unmarshal([]byte(row), &r)
				if r.Segments.Date >= days[1] && r.Segments.Date <= days[2] {
					rows = append(rows, row)
				}
			}
		case from == "campaign":
			guidelines := ""
			if strings.Contains(body.Query, "campaign.brand_guidelines_enabled") {
				guidelines = `,"brandGuidelinesEnabled":true`
			}
			rows = []string{fmt.Sprintf(`{"campaign":{"id":"9001","name":%q,"status":"ENABLED"%s}}`, a.name, guidelines)}
		case strings.HasPrefix(from, "keyword_view") && a.keywords:
			if a.keywordFirst == "" || days[1] < a.keywordFirst {
				a.keywordFirst = days[1]
			}
			for n := 365; n >= 0; n-- {
				if day := googleAdsDay(n); day >= days[1] && day <= days[2] {
					rows = append(rows, fmt.Sprintf(`{"campaign":{"id":"9001"},"adGroup":{"id":"501"},"adGroupCriterion":{"criterionId":"88"},`+
						`"segments":{"date":%q},"metrics":{"impressions":"10"}}`, day))
				}
			}
		}
		if strings.HasSuffix(r.URL.Path, ":search") { // a count
			_, _ = fmt.Fprintf(w, `{"totalResultsCount":"%d"}`, len(rows))
			return
		}
		_, _ = io.WriteString(w, `[{"results":[`+strings.Join(rows, ",")+`]}]`)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// googleAdsCatalog is a catalog whose Google Ads is account's.
func googleAdsCatalog(t *testing.T, account *googleAdsAccount) *connector.Catalog {
	t.Helper()
	endpoints := connector.DefaultEndpoints()
	endpoints.GoogleAds = account.serve(t)
	endpoints.GoogleToken = endpoints.GoogleAds + "/token"
	return connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
}

func googleAdsFixture(t *testing.T, code string, account *googleAdsAccount) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "google_ads", `{"customer_ids":["2222222222"],"history_start":"`+googleAdsStart()+`"}`, plan{code: code})
	f.syncer.Catalog = googleAdsCatalog(t, account)
	secret, _ := json.Marshal(map[string]string{"type": "authorized_user", "client_id": "48210-fake.apps.googleusercontent.com",
		"client_secret": "fake-client-" + "secret", "refresh_token": "fake-refresh-" + "token"})
	c := f.store.connectors["conn-1"]
	var err error
	if c.SecretCiphertext, c.SecretKeyID, err = f.syncer.Keys.Seal(secret, connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	return f
}

var googleAdsTableNames = []string{"ad_daily", "ad_group_daily", "ad_group_labels", "ad_groups", "ad_labels", "ads",
	"asset_groups", "assets", "bidding_strategies", "campaign_assets", "campaign_audience_daily", "campaign_audiences",
	"campaign_budgets", "campaign_daily", "campaign_device_daily", "campaign_labels", "campaigns", "change_events", "clicks",
	"conversion_actions", "conversions_daily", "customers", "geographic_daily", "keyword_daily", "keyword_labels", "keywords",
	"labels", "pmax_search_terms_daily", "recommendations", "search_terms_daily", "shopping_product_daily"}

// googleAdsDay is the UTC day n days before today.
func googleAdsDay(n int) string { return time.Now().UTC().AddDate(0, 0, -n).Format(time.DateOnly) }

// TestGoogleAdsAnswersOneTableCannotRead has Google refuse a field, or give
// an answer over 64 MB, after a sync that stored the table. A field added to
// the table since it first synced leaves its rows syncing, the added columns
// null; any other fails the table alone, which keeps its rows. The other
// tables publish either way, on a full read and on a change read.
func TestGoogleAdsAnswersOneTableCannotRead(t *testing.T) {
	for name, tc := range map[string]struct {
		table, added, old string
		large             bool
	}{
		"a refused field of a report": {"campaign_daily", "metrics.active_view_audible_impressions", "metrics.search_impression_share", false},
		"a report's day over 64 MB":   {"campaign_daily", "metrics.active_view_audible_impressions", "metrics.search_impression_share", true},
		"an entity table over 64 MB":  {"campaigns", "campaign.brand_guidelines_enabled", "campaign.optimization_score", true},
	} {
		for _, plan := range []string{"free", "pro"} {
			t.Run(name+", "+plan, func(t *testing.T) {
				day, other := googleAdsDay(3), "campaigns"
				if tc.table == other {
					other = "campaign_daily"
				}
				account := &googleAdsAccount{name: "Brand", clicks: map[string]int{day: 4}}
				f := googleAdsFixture(t, plan, account)
				fail := func(field, name string, clicks int) {
					account.mu.Lock()
					defer account.mu.Unlock()
					if account.name, account.clicks = name, map[string]int{day: clicks}; tc.large {
						account.large = field
					} else {
						account.refused = field
					}
				}
				rows := func(id string, added string, clicks int, name string) {
					t.Helper()
					daily, campaigns := f.snapshotRows(t, "campaign_daily"), f.snapshotRows(t, "campaigns")
					if f.store.tables["campaign_daily"].SyncID != id || f.store.tables["campaigns"].SyncID != id || len(daily) != 1 || len(campaigns) != 1 ||
						!strings.Contains(daily[0], fmt.Sprintf(`"clicks":%d`, clicks)) || !strings.Contains(campaigns[0], fmt.Sprintf(`"name":%q`, name)) ||
						!strings.Contains(daily[0]+campaigns[0], added) {
						t.Fatalf("campaign_daily = %v, campaigns = %v", daily, campaigns)
					}
				}
				f.run(t, "sync-1")
				rows("sync-1", `"active_view_audible_impressions":40`, 4, "Brand")
				rows("sync-1", `"brand_guidelines_enabled":true`, 4, "Brand")

				fail(tc.added, "Brand 2026", 6)
				f.run(t, "sync-2")
				rows("sync-2", fmt.Sprintf(`%q:null`, tc.added[strings.Index(tc.added, ".")+1:]), 6, "Brand 2026")

				held := f.snapshotRows(t, tc.table)
				fail(tc.old, "Brand 2027", 8)
				_, err := f.syncer.Run(context.Background(), newSync("sync-3"))
				fl := failure(t, err)
				if fl.Permanent || !fl.TablesFailed || !strings.Contains(fl.Message, "table "+tc.table+" keeps what it held") {
					t.Fatalf("failure = %+v", fl)
				}
				if f.store.tables[tc.table].SyncID != "sync-2" || !slices.Equal(f.snapshotRows(t, tc.table), held) {
					t.Fatalf("%s changed: %v", tc.table, f.snapshotRows(t, tc.table))
				}
				if f.store.tables[other].SyncID != "sync-3" || f.store.tables["customers"].SyncID != "sync-3" {
					t.Fatal("another table was not read")
				}

				fail("", "Brand 2028", 9)
				f.run(t, "sync-4")
				rows("sync-4", `"active_view_audible_impressions":90`, 9, "Brand 2028")
				rows("sync-4", `"brand_guidelines_enabled":true`, 9, "Brand 2028")
			})
		}
	}
}

// A report whose rows fit what one table may hold only without the columns
// added to it syncs without them, on a full read and on a change read.
func TestGoogleAdsReportThatFitsWithoutItsNewerColumns(t *testing.T) {
	for _, plan := range []string{"free", "pro"} {
		t.Run(plan, func(t *testing.T) {
			account := &googleAdsAccount{name: "Brand", clicks: map[string]int{}}
			for n := range 300 {
				account.clicks[googleAdsDay(n)] = 1
			}
			f := googleAdsFixture(t, plan, account)
			f.syncer.MaxRows, f.syncer.MaxBytes = 1000, 1<<20
			for i, id := range []string{"sync-1", "sync-2"} {
				account.mu.Lock()
				account.clicks[googleAdsDay(3)] = 5 + i
				account.mu.Unlock()
				f.run(t, id)
				rows := f.snapshotRows(t, "campaign_daily")
				if len(rows) != 300 || strings.Contains(rows[0], "active_view_audible_impressions") ||
					!slices.ContainsFunc(rows, func(r string) bool { return strings.Contains(r, fmt.Sprintf(`"clicks":%d`, 5+i)) }) {
					t.Fatalf("%s: %d rows, the first %s", id, len(rows), rows[0])
				}
			}
		})
	}
}

// A followed report that outgrows its newer columns goes on following: the
// days read again leave them out, and the older days stay as they were read.
func TestGoogleAdsReportOutgrowsItsNewerColumns(t *testing.T) {
	account := &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(60): 1, googleAdsDay(3): 2}}
	f := googleAdsFixture(t, "pro", account)
	f.syncer.MaxRows, f.syncer.MaxBytes = 1000, 1<<19
	f.run(t, "sync-1")
	account.mu.Lock()
	for n := range 25 {
		account.clicks[googleAdsDay(n)] = 7
	}
	account.mu.Unlock()
	f.syncer.Catalog = googleAdsCatalog(t, account) // which has counted no rows today
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	rows := f.snapshotRows(t, "campaign_daily")
	if len(rows) != 26 {
		t.Fatalf("%d rows", len(rows))
	}
	for _, row := range rows {
		if old := strings.Contains(row, googleAdsDay(60)); old != strings.Contains(row, `"active_view_audible_impressions":10`) ||
			!old && !strings.Contains(row, `"clicks":7`) {
			t.Fatalf("row = %s", row)
		}
	}
}

// TestGoogleAdsSyncs runs Google Ads through the syncer. Free includes the
// kind and reads every table in full on every sync. Pro reads in full,
// then follows the daily tables by reading their last 30 days again: a
// day restated changes, a day restated to zero (which Google leaves out)
// leaves, a new day joins, and a day older than 30 stays as it was read;
// the entity tables are read in full in the same sync. Every plan syncs
// at most hourly.
func TestGoogleAdsSyncs(t *testing.T) {
	t.Run("free reads every table in full on every sync", func(t *testing.T) {
		account := &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(3): 4}}
		f := googleAdsFixture(t, "free", account)
		for _, id := range []string{"sync-1", "sync-2"} {
			res := f.run(t, id)
			if res.Mode != model.ConnectorSyncFull || res.MinEvery != time.Hour ||
				!slices.Equal(slices.Sorted(maps.Keys(f.store.tables)), googleAdsTableNames) {
				t.Fatalf("%s: mode = %s, floor = %s, tables = %v", id, res.Mode, res.MinEvery, slices.Sorted(maps.Keys(f.store.tables)))
			}
		}
		if account.full != 2 {
			t.Fatalf("full reads of campaign_daily = %d", account.full)
		}
		if rows := f.snapshotRows(t, "campaigns"); len(rows) != 1 || !strings.Contains(rows[0], `"name":"Brand"`) {
			t.Fatalf("campaigns = %v", rows)
		}
	})

	t.Run("pro follows the daily tables between full reads", func(t *testing.T) {
		account := &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(60): 9, googleAdsDay(10): 1, googleAdsDay(3): 4}}
		f := googleAdsFixture(t, "pro", account)
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || account.full != 1 {
			t.Fatalf("mode = %s, full reads = %d", res.Mode, account.full)
		}
		if f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatal("the full read stored no change cursor")
		}
		// Day 10 restates, day 3 restates to zero, today joins, the campaign is
		// renamed; day 60, past the days read again, is gone from Google.
		account.mu.Lock()
		account.name = "Brand 2026"
		account.clicks = map[string]int{googleAdsDay(10): 2, googleAdsDay(0): 5}
		account.mu.Unlock()
		res := f.run(t, "sync-2")
		if res.Mode != model.ConnectorSyncChanges || account.full != 1 {
			t.Fatalf("mode = %s, full reads = %d", res.Mode, account.full)
		}
		var clicks []string
		for _, row := range f.snapshotRows(t, "campaign_daily") {
			var r struct {
				Date   string `json:"date"`
				Clicks int    `json:"clicks"`
			}
			if err := json.Unmarshal([]byte(row), &r); err != nil {
				t.Fatal(err)
			}
			clicks = append(clicks, fmt.Sprintf("%s=%d", r.Date, r.Clicks))
		}
		slices.Sort(clicks)
		want := []string{googleAdsDay(60) + "=9", googleAdsDay(10) + "=2", googleAdsDay(0) + "=5"}
		slices.Sort(want)
		if !slices.Equal(clicks, want) {
			t.Fatalf("campaign days = %v; want %v", clicks, want)
		}
		if rows := f.snapshotRows(t, "campaigns"); len(rows) != 1 || !strings.Contains(rows[0], `"name":"Brand 2026"`) {
			t.Fatalf("campaigns = %v", rows)
		}
		if !slices.Contains(res.Changed, "campaign_daily") || !slices.Contains(res.Changed, "campaigns") {
			t.Fatalf("changed = %v", res.Changed)
		}
	})

	// A followed table with no snapshot that goes over the row limit fails
	// the sync for good, pausing the connector: so the per-entity days, which
	// every existing connection reads in full once they appear, hold their
	// last 90 days only. A year of a keyword's days is over this limit; its
	// window isn't.
	t.Run("pro reads a keyword's days from their window, under a limit their history is over", func(t *testing.T) {
		account := &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(3): 4}, keywords: true}
		f := googleAdsFixture(t, "pro", account)
		f.syncer.MaxRows = 120
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull {
			t.Fatalf("mode = %s", res.Mode)
		}
		if account.keywordFirst != googleAdsDay(90) {
			t.Fatalf("keyword days read from %s; want %s", account.keywordFirst, googleAdsDay(90))
		}
		rows := f.snapshotRows(t, "keyword_daily")
		if len(rows) != 91 || slices.ContainsFunc(rows, func(r string) bool { return strings.Contains(r, googleAdsDay(91)) }) {
			t.Fatalf("keyword days = %d rows", len(rows))
		}
		if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || len(f.snapshotRows(t, "keyword_daily")) != 91 {
			t.Fatalf("mode = %s, keyword days = %d", res.Mode, len(f.snapshotRows(t, "keyword_daily")))
		}
	})
}

// A windowed sync reads only its days: they are replaced, every other row
// stays, as does the change cursor.
func TestGoogleAdsWindowSync(t *testing.T) {
	account := &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(4): 1, googleAdsDay(3): 2, googleAdsDay(2): 3, googleAdsDay(1): 4}}
	f := googleAdsFixture(t, "pro", account)
	f.run(t, "sync-1")
	cursor := string(f.store.connectors["conn-1"].ChangeCursor)
	clicks := func() []int {
		var got []int
		for _, row := range f.snapshotRows(t, "campaign_daily") {
			var r struct {
				Clicks int `json:"clicks"`
			}
			if err := json.Unmarshal([]byte(row), &r); err != nil {
				t.Fatal(err)
			}
			got = append(got, r.Clicks)
		}
		slices.Sort(got)
		return got
	}
	for i, edit := range []int{30, 31} {
		account.mu.Lock()
		account.clicks = map[string]int{googleAdsDay(4): 90, googleAdsDay(3): 20, googleAdsDay(2): edit, googleAdsDay(1): 91}
		account.spans = nil
		account.mu.Unlock()
		sync := newSync(fmt.Sprintf("window-%d", i))
		sync.WindowStart, sync.WindowEnd = googleAdsDay(3), googleAdsDay(2)
		if _, err := f.syncer.Run(context.Background(), sync); err != nil {
			t.Fatal(err)
		}
		if got, want := clicks(), []int{1, 4, 20, edit}; !slices.Equal(got, want) {
			t.Fatalf("clicks = %v, want %v", got, want)
		}
		account.mu.Lock()
		for _, span := range account.spans {
			if from, to, _ := strings.Cut(span, ".."); from < sync.WindowStart || to > sync.WindowEnd {
				t.Errorf("asked for %s", span)
			}
		}
		account.mu.Unlock()
		if now := string(f.store.connectors["conn-1"].ChangeCursor); now != cursor {
			t.Fatalf("cursor = %s, was %s", now, cursor)
		}
	}
}

// A window never merges into rows of another account: after an account change
// one report fails to read and keeps the old account's rows. It fails alone,
// named, while the others take the window's days.
func TestGoogleAdsWindowAfterAccountChange(t *testing.T) {
	account := &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(3): 4}}
	f := googleAdsFixture(t, "pro", account)
	f.run(t, "sync-1")
	// As a failed read of campaign_daily leaves it after the account changed.
	f.store.tables["campaign_daily"].SourceScope = "another account"
	before := f.snapshotRows(t, "campaign_daily")
	account.mu.Lock()
	account.clicks = map[string]int{googleAdsDay(3): 7}
	account.mu.Unlock()
	window := func(id string) *Failure {
		sync := newSync(id)
		sync.WindowStart, sync.WindowEnd = googleAdsDay(3), googleAdsDay(2)
		_, err := f.syncer.Run(context.Background(), sync)
		return failure(t, err)
	}
	if fl := window("window-1"); fl.Permanent || !fl.TablesFailed || fl.Message != "table campaign_daily wasn't updated: its stored days "+
		"may be of other settings, which only a sync in full replaces; the other tables synced" {
		t.Fatalf("failure = %+v", fl)
	}
	if !slices.Equal(f.snapshotRows(t, "campaign_daily"), before) {
		t.Fatalf("the window wrote %v", f.snapshotRows(t, "campaign_daily"))
	}
	if rows := f.snapshotRows(t, "campaign_device_daily"); len(rows) != 1 || !strings.Contains(rows[0], `"clicks":7`) {
		t.Fatalf("campaign days by device = %v", rows)
	}
	// With no report left to read, the window is refused for good.
	scopes := map[string]string{}
	for name, table := range f.store.tables {
		if scopes[name] = table.SourceScope; table.SourceScope != "" {
			table.SourceScope = "another account"
		}
	}
	account.mu.Lock()
	account.spans = nil
	account.mu.Unlock()
	if fl := window("window-2"); !fl.Permanent || !strings.Contains(fl.Message, "full first") || len(account.spans) != 0 {
		t.Fatalf("failure = %+v, read %v", fl, account.spans)
	}
	for name, table := range f.store.tables {
		if name != "campaign_daily" {
			table.SourceScope = scopes[name]
		}
	}
	// A change sync reads that table in full, never merging into it.
	f.run(t, "sync-2")
	if got := f.store.tables["campaign_daily"]; got.SourceScope == "another account" || got.SyncID != "sync-2" {
		t.Fatalf("table = %+v", got)
	}
}

// Reports stored before their settings were recorded are read in full by the
// next change sync, once.
func TestGoogleAdsScopeIsReadOnce(t *testing.T) {
	account := &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(3): 4}}
	f := googleAdsFixture(t, "pro", account)
	f.run(t, "sync-1")
	for _, table := range f.store.tables {
		table.SourceScope = ""
	}
	for i, id := range []string{"sync-2", "sync-3", "sync-4"} {
		if res := f.run(t, id); res.Mode != model.ConnectorSyncChanges || account.full != 2 {
			t.Fatalf("sync %d after: mode = %s, full reads = %d", i+1, res.Mode, account.full)
		}
	}
}

// A report of other settings whose full read fails isn't read in full again
// until its reconcile is due, and takes no changes meanwhile: each sync says
// so and goes on with the other tables.
func TestGoogleAdsScopeReadFails(t *testing.T) {
	account := &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(3): 4}, keywords: true}
	f := googleAdsFixture(t, "pro", account)
	f.run(t, "sync-1")
	stored := f.snapshotRows(t, "keyword_daily")
	f.store.tables["keyword_daily"].SourceScope = "another account"
	rows := f.syncer.MaxRows
	f.syncer.MaxRows = 60 // fewer than the report's 91 days
	full := 0
	run := func(id string) error {
		account.mu.Lock()
		account.keywordFirst = ""
		account.mu.Unlock()
		_, err := f.syncer.Run(context.Background(), newSync(id))
		if account.keywordFirst == googleAdsDay(90) {
			full++
		}
		return err
	}
	for _, id := range []string{"sync-2", "sync-3", "sync-4"} {
		fl := failure(t, run(id))
		if fl.Permanent || !fl.TablesFailed || !strings.Contains(fl.Message, "table keyword_daily ") || full != 1 {
			t.Fatalf("%s: failure = %+v, full reads = %d", id, fl, full)
		}
		if got := f.store.tables["keyword_daily"]; got.SyncID != "sync-1" || !slices.Equal(f.snapshotRows(t, "keyword_daily"), stored) {
			t.Fatalf("%s: table = %+v", id, got)
		}
		if f.store.tables["campaigns"].SyncID != id {
			t.Fatalf("%s left campaigns out", id)
		}
		f.syncer.MaxRows = rows // the changes that follow would fit
	}
	f.syncer.Now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if err := run("sync-5"); err != nil || full != 2 || f.store.tables["keyword_daily"].SyncID != "sync-5" {
		t.Fatalf("err = %v, full reads = %d, table = %+v", err, full, f.store.tables["keyword_daily"])
	}
	if err := run("sync-6"); err != nil || full != 2 {
		t.Fatalf("err = %v, full reads = %d", err, full)
	}
}

// A window works on a plan that follows no table.
func TestGoogleAdsWindowOnAPlanWithoutCursors(t *testing.T) {
	account := &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(3): 4}}
	f := googleAdsFixture(t, "free", account)
	f.run(t, "sync-1")
	sync := newSync("window")
	sync.WindowStart, sync.WindowEnd = googleAdsDay(3), googleAdsDay(2)
	if _, err := f.syncer.Run(context.Background(), sync); err != nil {
		t.Fatal(err)
	}
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncFull {
		t.Fatalf("mode = %s", res.Mode)
	}
}

// A window wholly before the history start reads nothing, and says so.
func TestGoogleAdsWindowBeforeHistory(t *testing.T) {
	account := &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(3): 4}}
	f := googleAdsFixture(t, "pro", account)
	f.run(t, "sync-1")
	sync := newSync("window")
	sync.WindowStart, sync.WindowEnd = googleAdsDay(800), googleAdsDay(799)
	_, err := f.syncer.Run(context.Background(), sync)
	if fl := failure(t, err); !fl.Permanent || !strings.Contains(fl.Message, "window") {
		t.Fatalf("failure = %+v", fl)
	}
}

// Clicks are read a day at a time and have none after today.
func TestGoogleAdsWindowOfTomorrowsClicks(t *testing.T) {
	account := &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(3): 4}}
	f := googleAdsFixture(t, "pro", account)
	f.run(t, "sync-1")
	for name := range f.store.tables {
		if name != "clicks" {
			delete(f.store.tables, name)
		}
	}
	sync := newSync("window")
	sync.WindowStart, sync.WindowEnd = googleAdsDay(-1), googleAdsDay(-1)
	_, err := f.syncer.Run(context.Background(), sync)
	if fl := failure(t, err); !fl.Permanent || !strings.Contains(fl.Message, "window") {
		t.Fatalf("failure = %+v", fl)
	}
}

// TestGoogleAdsShoppingRows syncs Shopping product days with a row Google
// attributes to no product, which is kept under its own key, then with a
// row Helix can't read, which fails that table alone: it keeps what it
// held, every other table syncs, and the sync isn't retried.
func TestGoogleAdsShoppingRows(t *testing.T) {
	day := googleAdsDay(3)
	account := &googleAdsAccount{name: "Brand", clicks: map[string]int{day: 4}, shopping: []string{
		fmt.Sprintf(`{"campaign":{"id":"9003"},"adGroup":{"resourceName":"customers/2222222222/adGroups/502"},"segments":{"date":%q,"productItemId":"sku-red-9"},"metrics":{"clicks":"3","costMicros":"900000"}}`, day),
		fmt.Sprintf(`{"campaign":{"id":"9003"},"adGroup":{"resourceName":"customers/2222222222/adGroups/502"},"segments":{"date":%q},"metrics":{"clicks":"1","costMicros":"100000"}}`, day),
	}}
	f := googleAdsFixture(t, "free", account)
	f.run(t, "sync-1")
	rows := f.snapshotRows(t, "shopping_product_daily")
	if len(rows) != 2 || !slices.ContainsFunc(rows, func(r string) bool {
		return strings.Contains(r, `"product_item_id":""`) && strings.Contains(r, `"clicks":1`)
	}) || !slices.ContainsFunc(rows, func(r string) bool { return strings.Contains(r, `"product_item_id":"sku-red-9"`) }) {
		t.Fatalf("product days = %v", rows)
	}

	account.mu.Lock()
	account.name, account.shopping = "Brand 2026", append(account.shopping, fmt.Sprintf(`{"segments":{"date":%q},"metrics":{"clicks":"1"}}`, day))
	account.mu.Unlock()
	_, err := f.syncer.Run(context.Background(), newSync("sync-2"))
	fl := failure(t, err)
	if fl.Permanent || !fl.TablesFailed || fl.Message != "table shopping_product_daily keeps what it held: Google Ads returned a row of account "+
		"222-222-2222 that Helix can't read (a row has no campaign.id); it is read again at the next full read; the other tables synced" {
		t.Fatalf("failure = %+v", fl)
	}
	if products := f.store.tables["shopping_product_daily"]; products.SyncID != "sync-1" || len(f.snapshotRows(t, "shopping_product_daily")) != 2 {
		t.Fatalf("products = %+v", products)
	}
	if rows := f.snapshotRows(t, "campaigns"); f.store.tables["campaigns"].SyncID != "sync-2" || len(rows) != 1 || !strings.Contains(rows[0], `"name":"Brand 2026"`) {
		t.Fatalf("campaigns = %v", rows)
	}
}

// TestGoogleAdsLiveSyncs reads the real account of FOUNDRY_LIVE_GOOGLE_ADS
// (connector/google_ads_live_test.go) through the syncer on Pro: a full
// read, then a change read. With seeded_details.editable_campaign_id it
// renames that campaign between them, restoring it after, and the change
// sync's full read of campaigns holds the new name (the connector's live
// test edits nothing).
func TestGoogleAdsLiveSyncs(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_GOOGLE_ADS")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_GOOGLE_ADS is not set")
	}
	var account struct {
		Credentials string         `json:"credentials_json"`
		Login       string         `json:"login_customer_id"`
		Customers   []string       `json:"customer_ids"`
		Seeded      map[string]int `json:"seeded"`
		Details     struct {
			EditableID string `json:"editable_campaign_id"`
		} `json:"seeded_details"`
	}
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.Credentials == "" || len(account.Customers) == 0 {
		t.Fatalf("FOUNDRY_LIVE_GOOGLE_ADS needs credentials_json and customer_ids: %v", err)
	}
	settings, _ := json.Marshal(map[string]any{"login_customer_id": account.Login, "customer_ids": account.Customers,
		"history_start": time.Now().UTC().AddDate(-1, 0, 0).Format(time.DateOnly)})
	f := newFixture(t, "http://unused", "google_ads", string(settings), plan{code: "pro"})
	f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	f.syncer.MaxRows, f.syncer.MaxBytes = 1_000_000, 1<<30
	conn := f.store.connectors["conn-1"]
	var err error
	if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal([]byte(account.Credentials), connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || res.MinEvery != time.Hour {
		t.Fatalf("mode = %s, floor = %s", res.Mode, res.MinEvery)
	}
	for table, least := range account.Seeded {
		if got := len(f.snapshotRows(t, table)); got < least {
			t.Errorf("%s: %d rows; seeded at least %d", table, got, least)
		}
	}
	renamed := ""
	if id := account.Details.EditableID; id != "" {
		customer, name := googleAdsLiveCampaign(t, f, id)
		renamed = name + " (Foundry live test)"
		googleAdsLiveRename(t, account.Credentials, account.Login, customer, id, renamed)
		t.Cleanup(func() { googleAdsLiveRename(t, account.Credentials, account.Login, customer, id, name) })
	}
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	if renamed != "" {
		if rows := f.snapshotRows(t, "campaigns"); !slices.ContainsFunc(rows, func(r string) bool {
			return strings.Contains(r, fmt.Sprintf(`"name":%q`, renamed))
		}) {
			t.Fatalf("the renamed campaign is not among %d campaigns", len(rows))
		}
	}
}

// googleAdsLiveCampaign is the account and name of the campaign id holds
// in the fixture's campaigns.
func googleAdsLiveCampaign(t *testing.T, f fixture, id string) (customer, name string) {
	t.Helper()
	for _, row := range f.snapshotRows(t, "campaigns") {
		var c struct {
			Customer string `json:"customer_id"`
			ID       string `json:"campaign_id"`
			Name     string `json:"name"`
		}
		if err := json.Unmarshal([]byte(row), &c); err == nil && c.ID == id {
			return c.Customer, c.Name
		}
	}
	t.Fatalf("campaign %s is not in the full read", id)
	return "", ""
}

// googleAdsLiveRename renames a campaign through the API's mutate, as the
// credential, with a token of its own.
func googleAdsLiveRename(t *testing.T, credentials, login, customer, id, name string) {
	t.Helper()
	var user struct {
		Type, ClientID, ClientSecret, RefreshToken string
	}
	var parsed map[string]string
	_ = json.Unmarshal([]byte(credentials), &parsed)
	user.Type, user.ClientID, user.ClientSecret, user.RefreshToken = parsed["type"], parsed["client_id"], parsed["client_secret"], parsed["refresh_token"]
	if user.Type != "authorized_user" {
		t.Skip("renaming a campaign needs an authorized-user credential")
	}
	form := strings.NewReader("grant_type=refresh_token&client_id=" + user.ClientID + "&client_secret=" + user.ClientSecret + "&refresh_token=" + user.RefreshToken)
	res, err := http.Post(connector.DefaultEndpoints().GoogleToken, "application/x-www-form-urlencoded", form)
	if err != nil {
		t.Fatal(err)
	}
	var token struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(res.Body).Decode(&token)
	res.Body.Close()
	body, _ := json.Marshal(map[string]any{"operations": []any{map[string]any{"updateMask": "name",
		"update": map[string]string{"resourceName": "customers/" + customer + "/campaigns/" + id, "name": name}}}})
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost,
		connector.DefaultEndpoints().GoogleAds+"/v26/customers/"+customer+"/campaigns:mutate", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	if login != "" {
		req.Header.Set("login-customer-id", login)
	}
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		out, _ := io.ReadAll(res.Body)
		t.Fatalf("rename campaign %s: HTTP %d: %s", id, res.StatusCode, out)
	}
}
