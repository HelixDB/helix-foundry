package connector

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// The live test reads real Google Ads accounts as Foundry does; it edits
// nothing. It runs only when FOUNDRY_LIVE_GOOGLE_ADS holds the account as
// JSON (other fields are ignored):
//
//	{"credentials_json": "{\"type\":\"service_account\",…}",
//	 "login_customer_id": "1234567890",
//	 "customer_ids": ["2345678901"],
//	 "seeded": {"campaigns": 2, "ad_groups": 2, "ads": 1, "keywords": 3},
//	 "seeded_details": {"campaign_ids": ["…"], "unreachable_customer_id": "…",
//	   "test_accounts": true, "editable_campaign_id": "…"}}
//
// credentials_json is the secret the form stores: a service account's key
// or authorized-user JSON, whose Cloud project has the Google Ads API
// enabled (Test access reaches test accounts; Explorer, production ones).
// login_customer_id is the manager the accounts are read through (empty
// when the credential is a user of each); customer_ids the accounts to
// read (empty takes every one the credential reaches). seeded is the
// least rows each table holds; seeded_details the campaigns a full read
// must hold, an account under no manager of the credential's (which must
// be refused by its id), whether the accounts are test accounts (which
// have no metrics, so the daily tables may be empty), and the campaign
// the syncer's live test renames and restores (this test never edits).
// Each check of a detail is skipped when it is absent.
type googleAdsLiveAccount struct {
	Credentials string         `json:"credentials_json"`
	Login       string         `json:"login_customer_id"`
	Customers   []string       `json:"customer_ids"`
	Seeded      map[string]int `json:"seeded"`
	Details     struct {
		CampaignIDs  []string `json:"campaign_ids"`
		Unreachable  string   `json:"unreachable_customer_id"`
		TestAccounts bool     `json:"test_accounts"`
		EditableID   string   `json:"editable_campaign_id"`
	} `json:"seeded_details"`
}

func googleAdsLive(t *testing.T) googleAdsLiveAccount {
	t.Helper()
	raw := os.Getenv("FOUNDRY_LIVE_GOOGLE_ADS")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_GOOGLE_ADS is not set")
	}
	var account googleAdsLiveAccount
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.Credentials == "" {
		t.Fatalf("FOUNDRY_LIVE_GOOGLE_ADS is not the account's JSON: %v", err)
	}
	return account
}

// googleAdsLiveSettings are the account's settings with ids, as JSON.
func googleAdsLiveSettings(login string, ids []string) string {
	raw, _ := json.Marshal(map[string]any{"login_customer_id": login, "customer_ids": ids})
	return string(raw)
}

func TestGoogleAdsLive(t *testing.T) {
	account := googleAdsLive(t)
	ctx := context.Background()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "google_ads")
	src := googleAdsSourceOf(t, kind, account.Credentials, googleAdsLiveSettings(account.Login, account.Customers))

	d, err := kind.Discover(Interactive(ctx), src)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	want := []string{"customers", "campaigns", "ad_groups", "asset_groups", "ads", "keywords", "conversion_actions", "labels",
		"campaign_labels", "ad_group_labels", "ad_labels", "keyword_labels", "assets", "campaign_assets", "bidding_strategies",
		"campaign_audiences", "recommendations", "campaign_budgets", "campaign_daily", "campaign_device_daily", "geographic_daily",
		"campaign_audience_daily", "ad_group_daily", "ad_daily", "keyword_daily", "search_terms_daily", "pmax_search_terms_daily",
		"shopping_product_daily", "conversions_daily", "clicks", "change_events"}
	if !slices.Equal(tableNames(d), want) || len(d.Unavailable) != 0 {
		t.Fatalf("tables = %v, unavailable = %v", tableNames(d), d.Unavailable)
	}
	for _, table := range d.Tables {
		if table.Problem != "" {
			t.Errorf("%s: Google refused its query: %s", table.Name, table.Problem)
		}
	}
	if len(account.Customers) == 0 {
		var s GoogleAdsSettings
		if err := json.Unmarshal(d.Settings, &s); err != nil || len(s.CustomerIDs) == 0 {
			t.Fatalf("a connection with no accounts chosen stored none: %s, %v", d.Settings, err)
		}
		src.Settings = d.Settings
	}
	if account.Details.TestAccounts && !slices.Contains(d.Warnings, "Google Ads test accounts serve no ads, so their reports have no metrics") {
		t.Errorf("warnings = %q", d.Warnings)
	}

	t.Run("reads every table", func(t *testing.T) {
		src := src
		src.ForSync = true
		if _, err := kind.Discover(ctx, src); err != nil {
			t.Fatalf("a sync's Discover: %v", err)
		}
		for _, table := range d.Tables {
			sink := &rowSink{}
			if _, err := kind.Sync(ctx, src, table, sink); err != nil {
				t.Fatalf("%s: %v", table.Name, err)
			}
			if least := account.Seeded[table.Name]; len(sink.rows) < least {
				t.Errorf("%s: %d rows; seeded at least %d", table.Name, len(sink.rows), least)
			}
			for _, row := range sink.rows {
				for _, column := range table.Columns {
					if _, ok := row[column.Name]; !ok {
						t.Fatalf("%s: a row without %s: %v", table.Name, column.Name, row)
					}
				}
			}
			if table.Name != "campaigns" {
				continue
			}
			var ids []string
			for _, row := range sink.rows {
				ids = append(ids, row["campaign_id"].(string))
			}
			for _, id := range account.Details.CampaignIDs {
				if !slices.Contains(ids, id) {
					t.Errorf("campaign %s is not among %v", id, ids)
				}
			}
		}
	})

	t.Run("follows the daily tables from the last 30 days", func(t *testing.T) {
		reader := kind.(ChangeReader)
		tables := []Table{findTable(t, d, "campaign_daily"), findTable(t, d, "search_terms_daily")}
		start, err := reader.Start(ctx, src, tables)
		if err != nil {
			t.Fatal(err)
		}
		w := &googleAdsChanges{}
		if _, err := reader.Changes(ctx, src, tables, start.Cursor, w); err != nil {
			t.Fatalf("Changes: %v", err)
		}
		if len(w.resets) != 0 || len(w.ops) < 2*31 || !strings.HasPrefix(w.ops[0], "delete campaign_daily where date = ") {
			t.Fatalf("ops = %d (%v…), resets = %v", len(w.ops), w.ops[:min(len(w.ops), 3)], w.resets)
		}
	})

	t.Run("an account the credential can't reach is refused by its id", func(t *testing.T) {
		id := account.Details.Unreachable
		if id == "" {
			t.Skip("seeded_details.unreachable_customer_id is not set")
		}
		bad := googleAdsSourceOf(t, kind, account.Credentials, googleAdsLiveSettings(account.Login, []string{id}))
		_, err := kind.Discover(ctx, bad)
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(err.Error(), googleAdsShown(id)) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a credential Google rejects reads nothing", func(t *testing.T) {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(account.Credentials), &parsed); err != nil {
			t.Fatal(err)
		}
		switch parsed["type"] {
		case "authorized_user":
			parsed["refresh_token"] = "revoked-" + "for-the-test"
		default:
			parsed["private_key_id"] = "0000000000000000000000000000000000000000"
			key, _ := googleTestKey() // a key Google never saw
			var other map[string]any
			_ = json.Unmarshal([]byte(key), &other)
			parsed["private_key"] = other["private_key"]
		}
		wrong, _ := json.Marshal(parsed)
		bad := googleAdsSourceOf(t, kind, string(wrong), string(src.Settings))
		sink := &rowSink{}
		_, err := kind.Discover(ctx, bad)
		if err == nil {
			_, err = kind.Sync(ctx, bad, findTable(t, d, "campaigns"), sink)
		}
		var rejected *AuthError
		if !errors.As(err, &rejected) || len(sink.rows) != 0 {
			t.Fatalf("err = %v, rows = %d", err, len(sink.rows))
		}
		for _, secret := range []string{account.Credentials, "revoked-for-the-test"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatal("the error holds the credential")
			}
		}
	})
}
