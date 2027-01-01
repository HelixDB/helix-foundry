package syncer

import (
	"bytes"
	"cmp"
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
	// refused is a field Google refuses every query of, with refusal, a
	// status and a GoogleAdsError.
	refused string
	refusal googleAdsRefusal
	// lost are the accounts Google refuses to read at all.
	lost []string
}

type googleAdsRefusal struct {
	status int
	error  string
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
			_, _ = io.WriteString(w, `{"resourceNames":["customers/2222222222","customers/3333333333"]}`)
			return
		case r.URL.Path != "/v26/customers/2222222222/googleAds:searchStream" && r.URL.Path != "/v26/customers/3333333333/googleAds:searchStream":
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		customer := strings.Split(r.URL.Path, "/")[3]
		if slices.Contains(a.lost, customer) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":403,"details":[{"@type":"type.googleapis.com/google.ads.googleads.v26.errors.GoogleAdsFailure",`+
				`"errors":[{"errorCode":{"authorizationError":"CUSTOMER_NOT_ENABLED"}}]}]}}`)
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
		if a.refused != "" && strings.Contains(body.Query, a.refused) {
			w.WriteHeader(a.refusal.status)
			_, _ = fmt.Fprintf(w, `[{"error":{"code":%d,"details":[{"@type":"type.googleapis.com/google.ads.googleads.v26.errors.GoogleAdsFailure","errors":[%s]}]}}]`,
				a.refusal.status, a.refusal.error)
			return
		}
		switch from := body.Query[strings.Index(body.Query, " FROM ")+6:]; {
		case strings.HasPrefix(from, "customer"):
			rows = []string{`{"customer":{"id":"` + customer + `","descriptiveName":"` + cmp.Or(a.name, "Acme Shoes") + `","status":"ENABLED"}}`}
		case strings.HasPrefix(from, "campaign WHERE") && strings.Contains(body.Query, "metrics.view_through_conversions"):
			// A full read of campaign_daily, not of its days by device.
			if days[1] == googleAdsStart() && !strings.Contains(body.Query, "segments.device") {
				a.full++
			}
			for _, day := range slices.Sorted(maps.Keys(a.clicks)) {
				if day >= days[1] && day <= days[2] {
					rows = append(rows, fmt.Sprintf(`{"campaign":{"id":"9001"},"segments":{"date":%q,"device":"DESKTOP"},"metrics":{"clicks":"%d"}}`, day, a.clicks[day]))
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
		case from == "campaign_budget":
			rows = []string{fmt.Sprintf(`{"campaignBudget":{"id":"77","name":%q,"hasRecommendedBudget":true}}`, a.name)}
		case from == "conversion_action":
			rows = []string{fmt.Sprintf(`{"conversionAction":{"id":"321","name":%q,"viewThroughLookbackWindowDays":"1"}}`, a.name)}
		case from == "campaign":
			rows = []string{fmt.Sprintf(`{"campaign":{"id":"9001","name":%q,"status":"ENABLED"}}`, a.name)}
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
		answer := `[{"results":[` + strings.Join(rows, ",") + `]}]`
		if customer == "3333333333" { // ids are one account's alone
			answer = strings.NewReplacer(`"id":"9001"`, `"id":"9003"`, `"id":"77"`, `"id":"73"`, `"id":"321"`, `"id":"323"`).Replace(answer)
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func googleAdsFixture(t *testing.T, code string, account *googleAdsAccount) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "google_ads", `{"customer_ids":["2222222222"],"history_start":"`+googleAdsStart()+`"}`, plan{code: code})
	endpoints := connector.DefaultEndpoints()
	endpoints.GoogleAds = account.serve(t)
	endpoints.GoogleToken = endpoints.GoogleAds + "/token"
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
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

// TestGoogleAdsRefusedFieldFailsItsTableAlone has Google refuse a field of
// one table after a sync that stored it: that table keeps its rows while the
// others publish, on a full read and on a change read, and the next sync
// Google answers reads it again.
func TestGoogleAdsRefusedFieldFailsItsTableAlone(t *testing.T) {
	field := googleAdsRefusal{http.StatusBadRequest, `{"errorCode":{"queryError":"UNRECOGNIZED_FIELD"},"message":"Unrecognized field in the query."}`}
	metric := googleAdsRefusal{http.StatusForbidden, `{"errorCode":{"authorizationError":"METRIC_ACCESS_DENIED"},"message":"No access to the metrics queried."}`}
	for table, tc := range map[string]struct {
		refused string
		refusal googleAdsRefusal
	}{
		"campaign_budgets":   {"campaign_budget.recommended_budget_amount_micros", field},
		"conversion_actions": {"conversion_action.include_in_conversions_metric", field},
		"campaign_daily":     {"metrics.search_impression_share", metric},
	} {
		for _, plan := range []string{"free", "pro"} {
			t.Run(table+", "+plan, func(t *testing.T) {
				account := &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(3): 4}}
				f := googleAdsFixture(t, plan, account)
				edit := func(name string, clicks int, refused string) {
					account.mu.Lock()
					defer account.mu.Unlock()
					account.name, account.clicks[googleAdsDay(3)] = name, clicks
					account.refused, account.refusal = refused, tc.refusal
				}
				f.run(t, "sync-1")
				held := f.snapshotRows(t, table)
				if len(held) != 1 {
					t.Fatalf("%s = %v", table, held)
				}

				edit("Brand 2026", 6, tc.refused)
				_, err := f.syncer.Run(context.Background(), newSync("sync-2"))
				if fl := failure(t, err); fl.Permanent || !fl.TablesFailed || !strings.Contains(fl.Message, "table "+table+" keeps what it held") {
					t.Fatalf("failure = %+v", fl)
				}
				if f.store.tables[table].SyncID != "sync-1" || !slices.Equal(f.snapshotRows(t, table), held) {
					t.Fatalf("%s changed: %v", table, f.snapshotRows(t, table))
				}
				for _, other := range []string{"campaigns", "campaign_budgets", "conversion_actions", "campaign_daily", "campaign_device_daily"} {
					if other != table && f.store.tables[other].SyncID != "sync-2" {
						t.Fatalf("%s was not read", other)
					}
				}

				edit("Brand 2027", 8, "")
				f.run(t, "sync-3")
				if rows := f.snapshotRows(t, table); f.store.tables[table].SyncID != "sync-3" || len(rows) != 1 ||
					!strings.Contains(rows[0], `"name":"Brand 2027"`) && !strings.Contains(rows[0], `"clicks":8`) {
					t.Fatalf("%s after = %v", table, rows)
				}
			})
		}
	}
}

// A followed table refused before it was ever stored fails the whole sync
// (failTable), but never pauses the connector: the next sync stores it.
func TestGoogleAdsRefusedFieldOfATableNeverStored(t *testing.T) {
	account := &googleAdsAccount{name: "Brand", clicks: map[string]int{}, refused: "campaign_budget.has_recommended_budget",
		refusal: googleAdsRefusal{http.StatusBadRequest, `{"errorCode":{"queryError":"UNRECOGNIZED_FIELD"},"message":"x"}`}}
	f := googleAdsFixture(t, "pro", account)
	_, err := f.syncer.Run(context.Background(), newSync("sync-1"))
	if fl := failure(t, err); fl.Permanent || !strings.Contains(fl.Message, "table campaign_budgets ") {
		t.Fatalf("failure = %+v", fl)
	}
	account.mu.Lock()
	account.refused = ""
	account.mu.Unlock()
	f.run(t, "sync-2")
	if rows := f.snapshotRows(t, "campaign_budgets"); len(rows) != 1 || !strings.Contains(rows[0], `"has_recommended_budget":true`) {
		t.Fatalf("campaign_budgets = %v", rows)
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

// An account cancelled after a sync stored it: every other account goes on, in
// a change read, a full read and a window, its own rows stay byte for byte,
// and the sync says so in one line. The sync fails, changing nothing, once
// every account is, and reads the account again once it is back.
func TestGoogleAdsLostAccountKeepsItsRows(t *testing.T) {
	for _, lost := range []string{"2222222222", "3333333333"} {
		t.Run(lost, func(t *testing.T) {
			account := &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(60): 9, googleAdsDay(3): 4, googleAdsDay(2): 5}}
			f := googleAdsFixture(t, "pro", account)
			f.store.connectors["conn-1"].Config = json.RawMessage(`{"customer_ids":["2222222222","3333333333"],"history_start":"` + googleAdsStart() + `"}`)
			// rows are the stored rows of the lost account, or of the other.
			rows := func(ofLost bool) []string {
				var out []string
				for _, table := range googleAdsTableNames {
					for _, row := range f.snapshotRows(t, table) {
						if row != "" && strings.Contains(row, `"customer_id":"`+lost+`"`) == ofLost {
							out = append(out, table+" "+row)
						}
					}
				}
				return out
			}
			edit := func(name string, clicks map[string]int, gone ...string) {
				account.mu.Lock()
				defer account.mu.Unlock()
				account.name, account.clicks, account.lost = name, clicks, gone
			}
			if res := f.run(t, "sync-1"); res.Gaps != nil {
				t.Fatalf("gaps = %v", res.Gaps)
			}
			stored := rows(true)
			if len(stored) != 10 || len(rows(false)) != 10 {
				t.Fatalf("stored = %v, others = %v", stored, rows(false))
			}
			want := "ad_daily, ad_group_daily, ad_group_labels and 28 more: Google Ads account " + lost[:3] + "-" + lost[3:6] + "-" + lost[6:] +
				" is cancelled or not set up; remove it from the accounts (its stored rows stay as they were last read)"
			check := func(res Result, mode model.ConnectorSyncMode, want string, clicks int) {
				t.Helper()
				if res.Mode != mode || !slices.Equal(res.Gaps, []string{want}) {
					t.Fatalf("mode = %s, gaps = %q", res.Mode, res.Gaps)
				}
				if got := rows(true); !slices.Equal(got, stored) {
					t.Fatalf("the lost account's rows = %v, want %v", got, stored)
				}
				others := strings.Join(rows(false), "\n")
				if !strings.Contains(others, fmt.Sprintf(`"clicks":%d`, clicks)) || strings.Contains(others, `"clicks":4`) {
					t.Fatalf("the other account's rows = %s", others)
				}
			}

			edit("Brand 2026", map[string]int{googleAdsDay(60): 9, googleAdsDay(2): 6}, lost)
			check(f.run(t, "changes"), model.ConnectorSyncChanges, want, 6)

			long := time.Now().Add(-48 * time.Hour)
			for _, table := range f.store.tables {
				table.ReconciledAt = &long
			}
			edit("Brand 2027", map[string]int{googleAdsDay(2): 7}, lost)
			check(f.run(t, "reconcile"), model.ConnectorSyncChanges, want, 7)
			if account.full < 2 {
				t.Fatalf("full reads = %d", account.full)
			}

			edit("Brand 2027", map[string]int{googleAdsDay(2): 8}, lost)
			window := newSync("window")
			window.WindowStart, window.WindowEnd = googleAdsDay(3), googleAdsDay(2)
			res, err := f.syncer.Run(context.Background(), window)
			if err != nil {
				t.Fatal(err)
			}
			check(res, model.ConnectorSyncChanges, strings.Replace(want, "ad_daily, ad_group_daily, ad_group_labels and 28 more", "ad_daily, ad_group_daily, campaign_audience_daily and 10 more", 1), 8)

			edit("Brand 2028", nil, "2222222222", "3333333333")
			f.refuses(t, "all-lost", "222-222-2222 is cancelled", false)

			edit("Brand 2028", map[string]int{googleAdsDay(2): 11})
			if res := f.run(t, "back"); res.Gaps != nil || !strings.Contains(strings.Join(rows(true), "\n"), `"clicks":11`) {
				t.Fatalf("gaps = %v, rows = %v", res.Gaps, rows(true))
			}
		})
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
