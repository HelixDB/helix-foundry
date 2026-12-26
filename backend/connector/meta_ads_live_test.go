package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The live test reads real Meta ad accounts as Foundry does; it changes
// nothing in them. It runs only when FOUNDRY_LIVE_META_ADS holds the
// account as JSON (other fields are ignored):
//
//	{"token": "…", "ad_account_ids": ["act_123"], "history_start": "2026-09-01",
//	 "seeded": {"campaigns": 1, "ad_sets": 1, "ads": 2, "ad_creatives": 1},
//	 "seeded_details": {"campaign_ids": ["…"], "archived_ad_id": "…",
//	   "spend_day": "2026-11-20", "purchase_day": "2026-11-20",
//	   "product_day": "2026-12-01"}}
//
// token is a system user's token with ads_read, assigned the accounts;
// ad_account_ids the accounts to read (all it is assigned when empty);
// history_start the first day to read (90 days back when empty). seeded is
// the least rows each table holds; seeded_details what the accounts hold:
// campaigns every full read lists; an ad archived or deleted after it
// spent, whose days the insights must keep; a day with spend, on which
// the ads' daily spend must add up to the account's (archived and deleted
// ads included); and a day with an omni_purchase, whose action row must
// carry its windows; and a day, of this month or the one before, on which
// a catalog ad (Advantage+ catalog ads) delivered, whose product insights
// must hold that day's catalog ads by product. Each check of a detail is
// skipped when it is absent.
type metaAdsLiveAccount struct {
	Token        string         `json:"token"`
	AdAccountIDs []string       `json:"ad_account_ids"`
	HistoryStart string         `json:"history_start"`
	Seeded       map[string]int `json:"seeded"`
	Details      struct {
		CampaignIDs  []string `json:"campaign_ids"`
		ArchivedAdID string   `json:"archived_ad_id"`
		SpendDay     string   `json:"spend_day"`
		PurchaseDay  string   `json:"purchase_day"`
		ProductDay   string   `json:"product_day"`
	} `json:"seeded_details"`
}

func metaAdsLive(t *testing.T) (metaAdsLiveAccount, Kind, Source) {
	t.Helper()
	raw := os.Getenv("FOUNDRY_LIVE_META_ADS")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_META_ADS is not set")
	}
	var a metaAdsLiveAccount
	if err := json.Unmarshal([]byte(raw), &a); err != nil || a.Token == "" {
		t.Fatalf("FOUNDRY_LIVE_META_ADS is not the account's JSON: %v", err)
	}
	if a.HistoryStart == "" {
		a.HistoryStart = time.Now().UTC().AddDate(0, 0, -90).Format(time.DateOnly)
	}
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "meta_ads")
	settings, _ := json.Marshal(MetaAdsSettings{AdAccountIDs: a.AdAccountIDs, HistoryStart: a.HistoryStart})
	prepared, err := k.Prepare(Source{Settings: settings, Secret: a.Token})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	return a, k, Source{Settings: prepared, Secret: a.Token}
}

// metaAdsLiveRows reads a table in full.
func metaAdsLiveRows(t *testing.T, k Kind, src Source, table string) []map[string]any {
	t.Helper()
	var sink rowSink
	if _, err := k.Sync(context.Background(), src, Table{Name: table}, &sink); err != nil {
		t.Fatalf("sync %s: %v", table, err)
	}
	return sink.rows
}

func TestMetaAdsLive(t *testing.T) {
	a, k, src := metaAdsLive(t)
	ctx := context.Background()

	t.Run("discovers every table", func(t *testing.T) {
		d, err := k.Discover(Interactive(ctx), src)
		if err != nil {
			t.Fatal(err)
		}
		// The account's own objects are listed, or unavailable with Meta's
		// reason where this token may not read them.
		got := tableNames(d)
		for _, u := range d.Unavailable {
			if o := metaAdsObjectOf(u.Name); o == nil || !o.probed || u.Reason == "" {
				t.Errorf("unavailable %+v", u)
			}
			got = append(got, u.Name)
		}
		want := []string{"ad_accounts", "campaigns", "ad_sets", "ads", "ad_creatives", "ad_images", "ad_videos", "ads_pixels", "ads_pixel_stats",
			"ad_labels", "promoted_pages", "instagram_accounts", "ad_insights_daily", "ad_insights_age_gender_daily",
			"ad_insights_country_daily", "ad_insights_placement_daily", "ad_actions_daily"}
		if slices.Sort(got); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
			t.Fatalf("tables %v, unavailable %v", tableNames(d), d.Unavailable)
		}
		if len(findTable(t, d, "ad_accounts").Preview) == 0 {
			t.Fatal("no account in the preview")
		}
	})

	t.Run("a wrong token reads nothing", func(t *testing.T) {
		wrong := src
		wrong.Secret = strings.Repeat("A", 40) + a.Token[len(a.Token)-8:]
		var auth *AuthError
		if _, err := k.Discover(ctx, wrong); !errors.As(err, &auth) || strings.Contains(err.Error(), a.Token) {
			t.Fatalf("err = %v", err)
		}
		var sink rowSink
		if _, err := k.Sync(ctx, wrong, Table{Name: "ad_insights_daily"}, &sink); err == nil || len(sink.rows) != 0 {
			t.Fatalf("a wrong token wrote %d rows: %v", len(sink.rows), err)
		}
	})

	t.Run("reads the seeded objects, page by page", func(t *testing.T) {
		saved := metaAdsPage
		metaAdsPage = 1
		t.Cleanup(func() { metaAdsPage = saved })
		for table, least := range a.Seeded {
			if _, ok := metaAdsReportOf(table); ok {
				continue
			}
			if rows := metaAdsLiveRows(t, k, src, table); len(rows) < least {
				t.Errorf("%s: %d rows, want at least %d", table, len(rows), least)
			}
		}
		if len(a.Details.CampaignIDs) > 0 {
			var got []string
			for _, row := range metaAdsLiveRows(t, k, src, "campaigns") {
				got = append(got, row["campaign_id"].(string))
			}
			for _, id := range a.Details.CampaignIDs {
				if !slices.Contains(got, id) {
					t.Errorf("campaign %s is not in %v", id, got)
				}
			}
		}
	})

	t.Run("insights hold archived and deleted ads, adding up to the account's spend", func(t *testing.T) {
		rows := metaAdsLiveRows(t, k, src, "ad_insights_daily")
		keys := map[string]bool{}
		for _, row := range rows {
			key := fmt.Sprint(row["ad_id"], " ", row["date"])
			if keys[key] {
				t.Fatalf("%s is written twice", key)
			}
			keys[key] = true
		}
		if id := a.Details.ArchivedAdID; id != "" && !slices.ContainsFunc(rows, func(r map[string]any) bool { return r["ad_id"] == id }) {
			t.Errorf("no day of the archived ad %s", id)
		}
		day := a.Details.SpendDay
		if day == "" {
			return
		}
		ads := map[string]float64{}
		for _, row := range rows {
			if row["date"] == day {
				spend, _ := row["spend"].(float64)
				ads[row["account_id"].(string)] += spend
			}
		}
		for account, spend := range ads {
			if want := metaAdsLiveAccountSpend(t, a.Token, account, day); fmt.Sprintf("%.2f", spend) != fmt.Sprintf("%.2f", want) {
				t.Errorf("act_%s on %s: the ads spent %.2f, the account %.2f", account, day, spend, want)
			}
		}
		if len(ads) == 0 {
			t.Errorf("no ad spent on %s", day)
		}
	})

	t.Run("breakdowns and actions", func(t *testing.T) {
		for _, table := range []string{"ad_insights_age_gender_daily", "ad_insights_country_daily", "ad_insights_placement_daily"} {
			if rows := metaAdsLiveRows(t, k, src, table); a.Details.SpendDay != "" && len(rows) == 0 {
				t.Errorf("%s holds no row", table)
			}
		}
		day := a.Details.PurchaseDay
		if day == "" {
			return
		}
		rows := metaAdsLiveRows(t, k, src, "ad_actions_daily")
		i := slices.IndexFunc(rows, func(r map[string]any) bool { return r["date"] == day && r["action_type"] == "omni_purchase" })
		if i < 0 {
			t.Fatalf("no omni_purchase on %s", day)
		}
		if rows[i]["count"] == nil || rows[i]["count_7d_click"] == nil && rows[i]["count_1d_view"] == nil {
			t.Fatalf("a purchase without its windows: %v", rows[i])
		}
	})

	t.Run("more breakdowns, when chosen, each row once", func(t *testing.T) {
		var settings MetaAdsSettings
		_ = json.Unmarshal(src.Settings, &settings)
		settings.Breakdowns = []string{"region", "device_platform", "impression_device", "hourly"}
		raw, _ := json.Marshal(settings)
		prepared, err := k.Prepare(Source{Settings: raw, Secret: a.Token})
		if err != nil {
			t.Fatal(err)
		}
		more := Source{Settings: prepared, Secret: a.Token}
		if _, err := k.Discover(Interactive(ctx), more); err != nil {
			t.Fatal(err)
		}
		for _, r := range metaAdsReports {
			if r.option == "" {
				continue
			}
			keys := map[string]bool{}
			for _, row := range metaAdsLiveRows(t, k, more, r.name) {
				var key []string
				for _, column := range r.key() {
					key = append(key, fmt.Sprint(row[column]))
				}
				if k := strings.Join(key, " "); keys[k] {
					t.Fatalf("%s: %s is written twice", r.name, k)
				} else {
					keys[k] = true
				}
			}
		}
	})

	t.Run("catalog product insights, when chosen", func(t *testing.T) {
		var settings MetaAdsSettings
		_ = json.Unmarshal(src.Settings, &settings)
		settings.ProductInsights = true
		raw, _ := json.Marshal(settings)
		prepared, err := k.Prepare(Source{Settings: raw, Secret: a.Token})
		if err != nil {
			t.Fatal(err)
		}
		products := Source{Settings: prepared, Secret: a.Token}
		d, err := k.Discover(Interactive(ctx), products)
		if err != nil {
			t.Fatal(err)
		}
		if got := tableNames(d); got[len(got)-1] != "ad_insights_product_daily" {
			t.Fatalf("tables %v", got)
		}
		rows := metaAdsLiveRows(t, k, products, "ad_insights_product_daily")
		keys := map[string]bool{}
		for _, row := range rows {
			key := fmt.Sprint(row["ad_id"], " ", row["date"], " ", row["product_id"])
			if keys[key] {
				t.Fatalf("%s is written twice", key)
			}
			keys[key] = true
		}
		day := a.Details.ProductDay
		if day == "" {
			return
		}
		ads := map[string]bool{}
		for _, row := range metaAdsLiveRows(t, k, src, "ad_insights_daily") {
			if row["date"] == day {
				ads[row["ad_id"].(string)] = true
			}
		}
		var named int
		for _, row := range rows {
			if row["date"] != day {
				continue
			}
			if !ads[row["ad_id"].(string)] {
				t.Errorf("product row of ad %s on %s, which ad_insights_daily doesn't hold", row["ad_id"], day)
			}
			if row["product_id"] != "" {
				named++
			}
		}
		if named == 0 {
			t.Fatalf("no product row on %s", day)
		}
	})

	t.Run("a change read reads the last 30 days again", func(t *testing.T) {
		reader := k.(ChangeReader)
		tables := []Table{{Name: "ad_insights_daily"}}
		start, err := reader.Start(ctx, src, tables)
		if err != nil {
			t.Fatal(err)
		}
		w := &metaChanges{}
		if _, err := reader.Changes(ctx, src, tables, start.Cursor, w); err != nil || w.resets != nil {
			t.Fatalf("changes: %v, resets %v", err, w.resets)
		}
		since := time.Now().UTC().AddDate(0, 0, -31).Format(time.DateOnly)
		for _, op := range w.ops {
			if day := op[strings.LastIndexByte(op, ' ')+1:]; day < since {
				t.Fatalf("%s is older than the last 30 days", op)
			}
		}
	})
}

// metaAdsLiveAccountSpend is an account's spend on day, as Meta totals it
// at the account level.
func metaAdsLiveAccountSpend(t *testing.T, token, account, day string) float64 {
	t.Helper()
	span, _ := json.Marshal(map[string]string{"since": day, "until": day})
	q := url.Values{"level": {"account"}, "fields": {"spend"}, "time_range": {string(span)}}
	req, _ := http.NewRequest(http.MethodGet, DefaultEndpoints().Meta+"/"+metaAdsVersion+"/act_"+account+"/insights?"+q.Encode(), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out struct {
		Data []struct {
			Spend string `json:"spend"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("account spend: HTTP %d, %v", res.StatusCode, err)
	}
	if len(out.Data) == 0 {
		return 0
	}
	spend, _ := strconv.ParseFloat(out.Data[0].Spend, 64)
	return spend
}
