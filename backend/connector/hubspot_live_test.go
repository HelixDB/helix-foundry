package connector

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// The live test reads a real HubSpot account as Foundry does. It runs only
// when FOUNDRY_LIVE_HUBSPOT holds the account as JSON (other fields are
// ignored):
//
//	{"portal_id": "12345678", "token": "pat-na1-…", "limited_token": "pat-na1-…",
//	 "seeded": {"contacts": 20, "companies": 5, "notes": 10}}
//
// token is a service key (or private app token) with every read scope the
// site's guide lists; limited_token one with crm.objects.contacts.read
// alone. seeded is the least rows each table holds. The test only reads.
type hubspotLiveAccount struct {
	PortalID     string         `json:"portal_id"`
	Token        string         `json:"token"`
	LimitedToken string         `json:"limited_token"`
	Seeded       map[string]int `json:"seeded"`
}

// hubspotLiveDocs is a DocumentWriter that wants every document and keeps them.
type hubspotLiveDocs struct{ puts []Document }

func (d *hubspotLiveDocs) Want(string, string, string) bool { return true }
func (d *hubspotLiveDocs) Put(_ context.Context, _ string, doc Document) error {
	d.puts = append(d.puts, doc)
	return nil
}
func (d *hubspotLiveDocs) Drop(string, string) error          { return nil }
func (d *hubspotLiveDocs) Held(string, string) (string, bool) { return "", false }
func (d *hubspotLiveDocs) Paused(string) bool                 { return false }

func TestHubSpotLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_HUBSPOT")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_HUBSPOT is not set")
	}
	var account hubspotLiveAccount
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.Token == "" {
		t.Fatalf("FOUNDRY_LIVE_HUBSPOT: %v", err)
	}
	ctx := context.Background()
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "hubspot").(*hubspotKind)
	src := Source{Secret: account.Token, Settings: json.RawMessage(`{}`)}
	if _, err := k.Prepare(src); err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	t.Run("names the account", func(t *testing.T) {
		label, id, err := k.Identity(ctx, src)
		if err != nil || id != account.PortalID || !strings.Contains(label, account.PortalID) {
			t.Fatalf("Identity = %q, %q, %v", label, id, err)
		}
	})
	t.Run("tests and discovers, previewing rows", func(t *testing.T) {
		d, err := k.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("tables %v, unavailable %v", tableNames(d), d.Unavailable)
		if contacts := findTable(t, d, "contacts"); account.Seeded["contacts"] > 0 && len(contacts.Preview) == 0 {
			t.Fatal("no preview of contacts")
		}
	})
	sync := src
	sync.ForSync = true
	d, err := k.Discover(ctx, sync)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("reads each seeded table in full", func(t *testing.T) {
		for table, least := range account.Seeded {
			sink := &rowSink{}
			if _, err := k.Sync(ctx, sync, findTable(t, d, table), sink); err != nil {
				t.Fatalf("%s: %v", table, err)
			}
			if len(sink.rows) < least {
				t.Fatalf("%s: %d rows, want at least %d", table, len(sink.rows), least)
			}
		}
		for _, table := range []string{"owners", "pipelines", "pipeline_stages", "contact_companies"} {
			if _, err := k.Sync(ctx, sync, findTable(t, d, table), &rowSink{}); err != nil {
				t.Fatalf("%s: %v", table, err)
			}
		}
	})
	t.Run("writes notes as documents", func(t *testing.T) {
		docs := &hubspotLiveDocs{}
		if _, err := k.SyncDocuments(ctx, sync, findTable(t, d, "notes"), &rowSink{}, docs); err != nil {
			t.Fatal(err)
		}
		if account.Seeded["notes"] > 0 && len(docs.puts) == 0 {
			t.Fatal("no note documents")
		}
		for _, doc := range docs.puts {
			if doc.At.IsZero() || !strings.HasPrefix(doc.Version, "1|") || len(doc.Text) == 0 ||
				doc.URL != "" && !strings.HasPrefix(doc.URL, "https://") {
				t.Fatalf("document = %+v", doc)
			}
		}
	})
	t.Run("reads changes since a day ago", func(t *testing.T) {
		tables := []Table{findTable(t, d, "contacts"), findTable(t, d, "contact_companies")}
		start, err := k.Start(ctx, sync, tables)
		if err != nil {
			t.Fatal(err)
		}
		var cursor hubspotCursor
		if err := json.Unmarshal(start.Cursor, &cursor); err != nil || cursor.Portal != account.PortalID {
			t.Fatalf("cursor = %s", start.Cursor)
		}
		for name := range cursor.Tables {
			cursor.Tables[name] = time.Now().Add(-24 * time.Hour)
		}
		changes := newHSChanges()
		if _, err := k.Changes(ctx, sync, tables, json.RawMessage(encode(t, cursor)), changes); err != nil {
			t.Fatal(err)
		}
		t.Logf("%d changes, resets %v", len(changes.ops), changes.resets)
	})
	t.Run("names the scopes a limited token lacks", func(t *testing.T) {
		if account.LimitedToken == "" {
			t.Skip("no limited_token")
		}
		d, err := k.Discover(ctx, Source{Secret: account.LimitedToken, Settings: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Unavailable) == 0 || !strings.Contains(d.Unavailable[0].Reason, "scope") {
			t.Fatalf("unavailable = %v", d.Unavailable)
		}
	})
	t.Run("rejects a revoked token", func(t *testing.T) {
		bad := Source{Secret: account.Token[:len(account.Token)-4] + "0000", Settings: json.RawMessage(`{}`)}
		_, err := k.Discover(ctx, bad)
		var authErr *AuthError
		if !errors.As(err, &authErr) {
			t.Fatalf("Discover = %v", err)
		}
	})
}
