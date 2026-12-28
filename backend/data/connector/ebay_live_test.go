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
// runs only when FOUNDRY_LIVE_EBAY holds the seller's keyset and token as
// JSON (other fields are ignored):
//
//	{"client_id": "Name-App-PRD-…", "client_secret": "PRD-…",
//	 "refresh_token": "v^1.1#…", "signing_key": "MC4CAQAw…", "signing_jwe": "eyJ…",
//	 "history_start": "2025-01-01",
//	 "seeded": {"orders": 3, "transactions": 5, "feedback": 1},
//	 "seeded_details": {"unavailable": {"returns": "sell.return.read"}}}
//
// client_id and client_secret are the production keyset's App ID and Cert
// ID, refresh_token a user token's refresh token with the guide's scopes;
// signing_key and signing_jwe, optional, a Key Management signing key, for
// a seller in the EU or the UK; history_start, optional, the first day read
// (90 days back when empty). seeded is the least rows each table holds;
// seeded_details.unavailable the tables the token can't read, each with a
// word its reason holds.
type ebayLiveAccount struct {
	ClientID     string         `json:"client_id"`
	ClientSecret string         `json:"client_secret"`
	RefreshToken string         `json:"refresh_token"`
	SigningKey   string         `json:"signing_key"`
	SigningJWE   string         `json:"signing_jwe"`
	HistoryStart string         `json:"history_start"`
	Seeded       map[string]int `json:"seeded"`
	Details      struct {
		Unavailable map[string]string `json:"unavailable"`
	} `json:"seeded_details"`
}

// ebayBuyerColumns are columns no table may hold: a buyer's identity.
var ebayBuyerColumns = []string{"buyer", "username", "full_name", "email", "phone", "address", "buyer_checkout_notes", "requester_note", "return_note"}

func TestEbayLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_EBAY")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_EBAY is not set")
	}
	var account ebayLiveAccount
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.RefreshToken == "" {
		t.Fatalf("FOUNDRY_LIVE_EBAY: %v", err)
	}
	if account.HistoryStart == "" {
		account.HistoryStart = time.Now().UTC().AddDate(0, 0, -90).Format(time.DateOnly)
	}
	endpoints := DefaultEndpoints()
	k := newEbayKind(endpoints.Ebay, endpoints.EbayZ, endpoints.EbayGraphQL, &http.Client{Timeout: time.Minute})
	settings, _ := json.Marshal(EbaySettings{ClientID: account.ClientID, HistoryStart: account.HistoryStart})
	src := Source{Settings: settings, Secret: EbaySecret(account.ClientSecret, account.RefreshToken, account.SigningKey, account.SigningJWE)}
	prepared, err := k.Prepare(src)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	src.Settings = prepared
	ctx := context.Background()
	noCredential := func(t *testing.T, err error) {
		t.Helper()
		for _, s := range []string{account.ClientSecret, account.RefreshToken, account.SigningKey} {
			if err != nil && s != "" && strings.Contains(err.Error(), s) {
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

	rows := map[string]RowWriter{}
	sinks := map[string]*rowSink{}
	for _, table := range d.Tables {
		sinks[table.Name] = &rowSink{}
		rows[table.Name] = sinks[table.Name]
	}
	_, err = k.SyncPass(ctx, src, d.Tables, rows, noDocuments{})
	noCredential(t, err)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	var followed []Table
	for _, table := range d.Tables {
		got := sinks[table.Name].rows
		t.Logf("%s: %d rows", table.Name, len(got))
		if least := account.Seeded[table.Name]; len(got) < least {
			t.Errorf("%s: %d rows, want at least %d", table.Name, len(got), least)
		}
		for _, row := range got {
			for column := range row {
				for _, buyer := range ebayBuyerColumns {
					if column == buyer {
						t.Fatalf("%s holds %s", table.Name, column)
					}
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
	w := &ebayChanges{}
	if _, err := k.Changes(ctx, src, followed, start.Cursor, w); err != nil && !errors.Is(err, ErrCursorExpired) {
		noCredential(t, err)
		t.Fatalf("changes: %v", err)
	}
	t.Logf("changes: %d writes", len(w.ops))
}
