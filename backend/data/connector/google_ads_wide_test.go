package connector

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// googleAdsWideAnswers are the answers that make a table be read again
// without its newer columns.
var googleAdsWideAnswers = map[string]struct {
	status int
	body   string
}{
	"an answer over 64 MB": {http.StatusTooManyRequests, `{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED"}}`},
	"a refused field": {http.StatusBadRequest, "[" + googleAdsFailureBody(400, "INVALID_ARGUMENT", "queryError", "UNRECOGNIZED_FIELD",
		"Unrecognized field in the query.") + "]"},
}

// googleAdsWideTables are tables with newer columns: one of them, and a
// field each table's query selected before it.
var googleAdsWideTables = []struct{ table, from, column, wide, narrow string }{
	{"campaigns", "campaign", "listing_type", "campaign.listing_type", "campaign.optimization_score"},
	{"assets", "asset", "source", "asset.source", "asset.image_asset.full_size.url"},
	{"keywords", "ad_group_criterion", "display_name", "ad_group_criterion.display_name", "ad_group_criterion.keyword.text"},
	{"campaign_budgets", "campaign_budget", "recommended_budget_estimated_change_weekly_cost_micros", "campaign_budget.recommended_budget_amount_micros", "campaign_budget.amount_micros"},
	{"campaign_daily", "campaign", "active_view_ctr", "metrics.active_view_ctr", "metrics.search_impression_share"},
	{"ad_group_daily", "ad_group", "active_view_ctr", "metrics.active_view_ctr", "metrics.clicks"},
	{"ad_daily", "ad_group_ad", "active_view_ctr", "metrics.active_view_ctr", "metrics.clicks"},
	{"keyword_daily", "keyword_view", "active_view_ctr", "metrics.active_view_ctr", "metrics.clicks"},
}

// A table synced before its newer columns were added keeps syncing when
// Google can't answer a query of them: it is read without them, in a full
// read as in a change read, and fails alone once that fails too.
func TestGoogleAdsReadsATableWithoutItsNewerColumns(t *testing.T) {
	googleAdsPin(t)
	noBackoff(t)
	const settings = `{"login_customer_id":"1111111111","customer_ids":["2222222222"],"history_start":"2026-10-01"}`
	for answer, refusal := range googleAdsWideAnswers {
		for _, tc := range googleAdsWideTables {
			t.Run(answer+": "+tc.table, func(t *testing.T) {
				table, _ := googleAdsTableOf(tc.table)
				f := googleAdsAgency(t)
				f.results["2222222222"]["ad_group"] = append(f.results["2222222222"]["ad_group"],
					`{"campaign":{"id":"9001"},"adGroup":{"id":"501"},"segments":{"date":"2026-12-01"},"metrics":{"clicks":"3"}}`)
				kind := f.serve()
				src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), settings)
				sink := &rowSink{}
				if _, err := kind.Sync(context.Background(), src, table.schema(), sink); err != nil {
					t.Fatal(err)
				}
				whole := sink.rows
				if len(whole) == 0 {
					t.Fatal("no rows")
				}

				field := tc.wide
				f.hook = func(_, query string) (int, string, bool) {
					return refusal.status, refusal.body, strings.Contains(query, field) && strings.Contains(query, " FROM "+tc.from)
				}
				sink = &rowSink{}
				if _, err := kind.Sync(context.Background(), src, table.schema(), sink); err != nil {
					t.Fatal(err)
				}
				if len(sink.rows) != len(whole) {
					t.Fatalf("%d rows; want %d", len(sink.rows), len(whole))
				}
				for i, row := range sink.rows {
					if v, ok := row[tc.column]; !ok || v != nil || len(row) != len(whole[i]) {
						t.Fatalf("%s = %v of %d columns; want null of %d", tc.column, v, len(row), len(whole[i]))
					}
					for _, key := range append([]string{"customer_id"}, table.key...) {
						if row[key] != whole[i][key] {
							t.Fatalf("%s = %v; was %v", key, row[key], whole[i][key])
						}
					}
				}
				cursor := json.RawMessage(`{"customers":["2222222222"],"login":"1111111111","history_start":"2026-10-01","read":{"` + tc.table + `":"2026-12-14"}}`)
				changes := func() *googleAdsChanges {
					t.Helper()
					w := &googleAdsChanges{}
					if _, err := kind.Changes(context.Background(), src, []Table{table.schema()}, cursor, w); err != nil {
						t.Fatal(err)
					}
					return w
				}
				if table.daily {
					w := changes()
					if len(w.resets) != 0 || !slices.ContainsFunc(w.ops, func(op string) bool { return strings.HasPrefix(op, "upsert "+tc.table) }) {
						t.Fatalf("resets = %v, changes = %v", w.resets, w.ops)
					}
				}

				field = tc.narrow
				_, err := kind.Sync(context.Background(), src, table.schema(), &rowSink{})
				var alone *TableLimitError
				if !errors.As(err, &alone) || !strings.Contains(err.Error(), "table "+tc.table+" keeps what it held") {
					t.Fatalf("err = %v", err)
				}
				if table.daily {
					if w := changes(); !slices.Equal(w.resets, []string{tc.table}) {
						t.Fatalf("resets = %v", w.resets)
					}
				}
			})
		}
	}
}

// A metric the credential's project may not read, or a ratio that is no
// number, costs a report its value, never the sync.
func TestGoogleAdsNewerMetricsNeverFailASync(t *testing.T) {
	googleAdsPin(t)
	noBackoff(t)
	table, _ := googleAdsTableOf("campaign_daily")
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"a denied metric": {http.StatusForbidden, "[" + googleAdsFailureBody(403, "PERMISSION_DENIED", "authorizationError", "METRIC_ACCESS_DENIED",
			"The developer does not have access to the metrics queried.") + "]"},
		"a ratio of nothing": {http.StatusOK, `[{"results":[{"campaign":{"id":"9001"},"segments":{"date":"2026-12-01"},"metrics":{"clicks":"3","activeViewCtr":"NaN","allGrossProfitMargin":"-Infinity"}}]}]`},
	} {
		t.Run(name, func(t *testing.T) {
			f := googleAdsAgency(t)
			f.hook = func(_, query string) (int, string, bool) {
				return tc.status, tc.body, strings.Contains(query, "metrics.active_view_ctr")
			}
			kind := f.serve()
			sink := &rowSink{}
			src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), `{"customer_ids":["2222222222"],"history_start":"2026-10-01"}`)
			if _, err := kind.Sync(context.Background(), src, table.schema(), sink); err != nil || len(sink.rows) == 0 {
				t.Fatalf("%d rows, %v", len(sink.rows), err)
			}
			for _, row := range sink.rows {
				if row["active_view_ctr"] != nil || row["all_gross_profit_margin"] != nil || row["clicks"] == int64(0) {
					t.Fatalf("row = %v", row)
				}
			}
		})
	}
}

// Rows already passed on can't be taken back, so a read that breaks off
// after them is never read again without the newer columns.
func TestGoogleAdsReadsNoRowTwice(t *testing.T) {
	googleAdsPin(t)
	noBackoff(t)
	f := googleAdsAgency(t)
	refused := googleAdsFailureBody(400, "INVALID_ARGUMENT", "queryError", "UNRECOGNIZED_FIELD", "x")
	f.hook = func(string, string) (int, string, bool) {
		return http.StatusOK, `[{"results":[{"campaign":{"id":"9001"}}]},` + refused + `]`, true
	}
	kind := f.serve()
	table, _ := googleAdsTableOf("campaigns")
	sink := &rowSink{}
	src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), `{"customer_ids":["2222222222"]}`)
	if _, err := kind.Sync(context.Background(), src, table.schema(), sink); err == nil || len(f.took()) != 1 || len(sink.rows) != 1 {
		t.Fatalf("err = %v, rows = %d", err, len(sink.rows))
	}
}

// A sync lists a table's newer columns only where a count of its rows says
// they fit what the sync stores of a table, and reads what it lists.
func TestGoogleAdsListsNewerColumnsThatFit(t *testing.T) {
	googleAdsPin(t)
	noBackoff(t)
	const settings = `{"login_customer_id":"1111111111","customer_ids":["2222222222","3333333333"],"history_start":"2026-01-01"}`
	wide := []string{"ad_daily", "ad_group_daily", "ad_groups", "assets", "campaign_daily", "campaigns", "keyword_daily"}
	discover := func(t *testing.T, count func(customer, query string) (int, string)) (*googleAdsFake, *googleAdsKind, Source, []Table, []string) {
		t.Helper()
		f := googleAdsAgency(t)
		f.count = count
		kind := f.serve()
		src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), settings)
		src.ForSync, src.Limits = true, Limits{MaxRows: 2_000_000, MaxBytes: 2 << 30}
		d, err := kind.Discover(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		var narrow []string
		for _, listed := range d.Tables {
			if table, _ := googleAdsTableOf(listed.Name); len(listed.Columns) < len(table.schema().Columns) {
				narrow = append(narrow, listed.Name)
			}
		}
		slices.Sort(narrow)
		return f, kind, src, d.Tables, narrow
	}

	t.Run("an account whose rows fit lists every column", func(t *testing.T) {
		googleAdsPin(t)
		f, kind, src, _, narrow := discover(t, func(string, string) (int, string) { return http.StatusOK, `{"totalResultsCount":"30000"}` })
		if len(narrow) != 0 {
			t.Fatalf("listed without their newer columns: %v", narrow)
		}
		if len(f.counted) != 2*len(wide) || !slices.ContainsFunc(f.counted, func(q string) bool {
			// The days a full read reads of a recent table, without the newer columns.
			return strings.HasPrefix(q, "3333333333 1111111111: ") && strings.Contains(q, " FROM keyword_view WHERE segments.date BETWEEN '2026-09-15' AND '2026-12-15'") &&
				!strings.Contains(q, "active_view")
		}) {
			t.Fatalf("counted = %v", f.counted)
		}
		// Counted once a day.
		for days, want := range []int{2 * len(wide), 4 * len(wide)} {
			googleAdsNow = func() time.Time { return googleAdsToday.AddDate(0, 0, days) }
			if _, err := kind.Discover(context.Background(), src); err != nil || len(f.counted) != want {
				t.Fatalf("%d days later: %d counts, want %d, %v", days, len(f.counted), want, err)
			}
		}
	})

	t.Run("an answer without a count is no rows", func(t *testing.T) {
		if _, _, _, _, narrow := discover(t, func(string, string) (int, string) { return http.StatusOK, `{}` }); len(narrow) != 0 {
			t.Fatalf("listed without their newer columns: %v", narrow)
		}
	})

	for name, count := range map[string]func(string, string) (int, string){
		"too many rows over the accounts": func(string, string) (int, string) { return http.StatusOK, `{"totalResultsCount":"200000"}` },
		"a refused count": func(string, string) (int, string) {
			return googleAdsWideAnswers["a refused field"].status, googleAdsWideAnswers["a refused field"].body
		},
		"a count that can't be read": func(string, string) (int, string) { return http.StatusOK, `{"totalResultsCount":"many"}` },
	} {
		t.Run(name+" lists none", func(t *testing.T) {
			f, kind, src, tables, narrow := discover(t, count)
			if !slices.Equal(narrow, wide) {
				t.Fatalf("listed without their newer columns: %v", narrow)
			}
			// A count that said no holds for the day; one that failed is asked again.
			asked := len(f.counted)
			if _, err := kind.Discover(context.Background(), src); err != nil || (len(f.counted) == asked) != (name == "too many rows over the accounts") {
				t.Fatalf("%d counts, then %d, %v", asked, len(f.counted), err)
			}
			f.took()
			cursor := json.RawMessage(`{"customers":["2222222222","3333333333"],"login":"1111111111","history_start":"2026-01-01","read":{"campaign_daily":"2026-12-14"}}`)
			for _, listed := range tables {
				if listed.Name != "campaigns" && listed.Name != "campaign_daily" {
					continue
				}
				sink := &rowSink{}
				if _, err := kind.Sync(context.Background(), src, listed, sink); err != nil || len(sink.rows) == 0 || len(sink.rows[0]) != len(listed.Columns) {
					t.Fatalf("%s: %d rows of %d columns, %v", listed.Name, len(sink.rows), len(listed.Columns), err)
				}
				if listed.Name == "campaign_daily" {
					w := &googleAdsChanges{}
					if _, err := kind.Changes(context.Background(), src, []Table{listed}, cursor, w); err != nil || len(w.ops) == 0 {
						t.Fatalf("changes = %v, %v", w.ops, err)
					}
					if err := kind.Window(context.Background(), src, []Table{listed}, googleAdsToday.AddDate(0, 0, -9), googleAdsToday, w); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, q := range f.took() {
				if strings.Contains(q, "active_view") || strings.Contains(q, "listing_type") {
					t.Fatalf("a newer column was read: %s", q)
				}
			}
		})
	}
}
