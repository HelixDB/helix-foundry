package connector

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// The live test reads a real DealHub instance as Foundry does. It only
// reads: DealHub's Open API GETs, never a quote, version or user made or
// changed. It runs only when FOUNDRY_LIVE_DEALHUB holds the instance as
// JSON (other fields are ignored):
//
//	{"host": "<name>.dealhub.io", "client_id": "…", "client_secret": "…",
//	 "seeded": {"quotes": 3, "quote_line_items": 3, "users": 1, "versions": 1, "products": 1},
//	 "documents": 1}
//
// host is the instance's (a sandbox's, ideally), client_id and
// client_secret an API token an administrator made in Control Panel ›
// System Settings › API Settings (client_id empty for a token that is one
// secret). seeded is the least rows each table holds, and documents the
// least submitted quotes with a PDF; each check is skipped when absent.
type dealhubLiveInstance struct {
	Host         string         `json:"host"`
	ClientID     string         `json:"client_id"`
	ClientSecret string         `json:"client_secret"`
	Seeded       map[string]int `json:"seeded"`
	Documents    int            `json:"documents"`
}

// dealhubFirst is a DocumentWriter that takes the first n documents
// offered and no more, so the live test fetches few PDFs.
type dealhubFirst struct {
	n      int
	offers []string
	puts   []Document
}

func (d *dealhubFirst) Want(_, id, _ string) bool {
	d.offers = append(d.offers, id)
	return len(d.offers) <= d.n
}

func (d *dealhubFirst) Put(_ context.Context, _ string, doc Document) error {
	d.puts = append(d.puts, doc)
	return nil
}

func (d *dealhubFirst) Drop(string, string) error               { return nil }
func (d *dealhubFirst) Missed(string, string, MissReason) error { return nil }
func (d *dealhubFirst) Held(string, string) (string, bool)      { return "", false }
func (d *dealhubFirst) Paused(string) bool                      { return false }

func TestDealhubLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_DEALHUB")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_DEALHUB is not set")
	}
	var instance dealhubLiveInstance
	if err := json.Unmarshal([]byte(raw), &instance); err != nil || instance.ClientSecret == "" {
		t.Fatalf("FOUNDRY_LIVE_DEALHUB is not an instance: %v", err)
	}
	ctx := context.Background()
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "dealhub").(*dealhubKind)
	typed, _ := json.Marshal(DealhubSettings{Host: instance.Host, ClientID: instance.ClientID})
	settings, err := k.Prepare(Source{Secret: instance.ClientSecret, Settings: typed})
	if err != nil {
		t.Fatal(err)
	}
	src := Source{Secret: instance.ClientSecret, Settings: settings}

	t.Run("a wrong secret is the credential rejected", func(t *testing.T) {
		wrong := make([]byte, 16)
		_, _ = rand.Read(wrong)
		_, err := k.Discover(ctx, Source{Secret: hex.EncodeToString(wrong), Settings: settings, ForSync: true})
		var auth *AuthError
		if !errors.As(err, &auth) {
			t.Fatalf("a wrong secret: %v", err)
		}
	})

	var d Discovery
	t.Run("a test lists the tables the token reads, with previews", func(t *testing.T) {
		if d, err = k.Discover(Interactive(ctx), src); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, table := range d.Tables {
			names = append(names, table.Name)
		}
		if !slices.Contains(names, "quotes") {
			t.Fatalf("tables %v, unavailable %+v", names, d.Unavailable)
		}
		for table, least := range instance.Seeded {
			if least > 0 && !slices.Contains(names, table) {
				t.Errorf("%s is seeded but unavailable: %+v", table, d.Unavailable)
			}
		}
	})

	t.Run("a sync reads every table the token reads, and the first PDFs", func(t *testing.T) {
		writers, sinks := map[string]RowWriter{}, map[string]*rowSink{}
		for _, table := range d.Tables {
			sinks[table.Name] = &rowSink{}
			writers[table.Name] = sinks[table.Name]
		}
		docs := &dealhubFirst{n: max(instance.Documents, 1)}
		if _, err := k.SyncPass(ctx, src, d.Tables, writers, docs); err != nil {
			t.Fatal(err)
		}
		for table, least := range instance.Seeded {
			if sink := sinks[table]; sink != nil && len(sink.rows) < least {
				t.Errorf("%s: %d rows, seeded %d", table, len(sink.rows), least)
			}
		}
		ids := dealhubColumn(sinks["quotes"].rows, "dealhub_quote_id")
		if len(slices.Compact(slices.Sorted(slices.Values(ids)))) != len(ids) {
			t.Errorf("a quote read twice: %v", ids)
		}
		// Every date DealHub writes reads as an instant.
		for _, row := range sinks["quotes"].rows {
			for _, column := range []string{"creation_date", "submission_date", "won_date"} {
				if v, ok := row[column].(string); ok {
					if _, err := time.Parse(time.RFC3339, v); err != nil {
						t.Errorf("quote %s's %s = %q", row["dealhub_quote_id"], column, v)
					}
				}
			}
		}
		if len(docs.puts) < min(instance.Documents, 1) {
			t.Errorf("%d documents of %d offered", len(docs.puts), len(docs.offers))
		}
		for _, doc := range docs.puts {
			if !strings.HasPrefix(string(doc.Text), "%PDF-") || doc.At.IsZero() || !strings.HasPrefix(doc.Version, "1|") {
				t.Errorf("document %s: %d bytes at %v, version %s", doc.ExternalID, len(doc.Text), doc.At, doc.Version)
			}
		}
	})
}
