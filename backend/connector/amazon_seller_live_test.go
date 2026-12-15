package connector

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// The live test reads a real seller as Foundry does. It only reads, and
// runs only when FOUNDRY_LIVE_AMAZON_SELLER holds the seller's private app
// as JSON (other fields are ignored):
//
//	{"client_id": "amzn1.application-oa2-client.…", "client_secret": "amzn1.oa2-cs.v1.…",
//	 "refresh_token": "Atzr|…", "region": "eu", "marketplace_ids": ["A1PA6795UKMFR9"],
//	 "history_start": "2025-01-01",
//	 "seeded": {"order_items": 10, "transactions": 5, "listings": 3},
//	 "seeded_details": {"unavailable": {"sales_traffic_daily": "Brand Analytics"}}}
//
// client_id and client_secret are the app's LWA credentials and
// refresh_token its self-authorization; marketplace_ids, optional, the
// marketplaces to read (every one the seller sells in the region when
// empty); history_start, optional, the first day read (60 days back when
// empty: a longer one takes Amazon's report quota for hours). seeded is
// the least rows each table holds; seeded_details.unavailable the tables
// the app's roles don't read, each with a word its reason holds.
type amazonLiveAccount struct {
	ClientID       string         `json:"client_id"`
	ClientSecret   string         `json:"client_secret"`
	RefreshToken   string         `json:"refresh_token"`
	Region         string         `json:"region"`
	MarketplaceIDs []string       `json:"marketplace_ids"`
	HistoryStart   string         `json:"history_start"`
	Seeded         map[string]int `json:"seeded"`
	Details        struct {
		Unavailable map[string]string `json:"unavailable"`
	} `json:"seeded_details"`
}

func TestAmazonSellerLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_AMAZON_SELLER")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_AMAZON_SELLER is not set")
	}
	var account amazonLiveAccount
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.RefreshToken == "" {
		t.Fatalf("FOUNDRY_LIVE_AMAZON_SELLER: %v", err)
	}
	if account.HistoryStart == "" {
		account.HistoryStart = time.Now().UTC().AddDate(0, 0, -60).Format(time.DateOnly)
	}
	endpoints := DefaultEndpoints()
	k := newAmazonSellerKind(endpoints.AmazonSeller, endpoints.AmazonLWA, &http.Client{Timeout: time.Minute})
	settings, _ := json.Marshal(AmazonSellerSettings{Region: account.Region, MarketplaceIDs: account.MarketplaceIDs,
		ClientID: account.ClientID, HistoryStart: account.HistoryStart})
	src := Source{Settings: settings, Secret: AmazonSellerSecret(account.ClientSecret, account.RefreshToken)}
	prepared, err := k.Prepare(src)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	src.Settings = prepared
	ctx := context.Background()
	noCredential := func(t *testing.T, err error) {
		t.Helper()
		for _, s := range []string{account.ClientSecret, account.RefreshToken} {
			if err != nil && strings.Contains(err.Error(), s) {
				t.Fatal("an error holds the credential")
			}
		}
	}

	d, err := k.Discover(Interactive(ctx), src)
	noCredential(t, err)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	t.Logf("tables %v, warnings %v", tableNames(d), d.Warnings)
	reasons := map[string]string{}
	for _, u := range d.Unavailable {
		reasons[u.Name] = u.Reason
		t.Logf("unavailable %s: %s", u.Name, u.Reason)
	}
	for table, word := range account.Details.Unavailable {
		if !strings.Contains(reasons[table], word) {
			t.Errorf("%s: reason %q, want one naming %q", table, reasons[table], word)
		}
	}

	var followed []Table
	for _, table := range d.Tables {
		sink := &rowSink{}
		_, err := k.Sync(ctx, src, table, sink)
		noCredential(t, err)
		if err != nil {
			t.Errorf("sync %s: %v", table.Name, err)
			continue
		}
		t.Logf("%s: %d rows", table.Name, len(sink.rows))
		if least := account.Seeded[table.Name]; len(sink.rows) < least {
			t.Errorf("%s: %d rows, want at least %d", table.Name, len(sink.rows), least)
		}
		for _, row := range sink.rows {
			for column := range row {
				if amazonPersonal(column) {
					t.Fatalf("%s holds %s", table.Name, column)
				}
			}
		}
		if k.Capture(src, table.Name) == CaptureCursor {
			followed = append(followed, table)
		}
	}

	start, err := k.Start(ctx, src, followed)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	w := newAmazonChanges()
	if _, err := k.Changes(ctx, src, followed, start.Cursor, w); err != nil && !errors.Is(err, ErrCursorExpired) {
		noCredential(t, err)
		t.Fatalf("changes: %v", err)
	}
	for table, rows := range w.rows {
		t.Logf("changes %s: %d rows", table, len(rows))
	}
}
