package syncer

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The test credential is built at runtime, so no fixture reads as one.
var (
	ebayAppID   = "Helix-Test-PRD-" + strings.Repeat("0a", 8)
	ebayCertID  = "PRD-" + strings.Repeat("1b", 10)
	ebayRefresh = "v^1.1#i^1#r^1#" + strings.Repeat("Zz09", 12)
)

// ebayShop is a seller's orders on a fake eBay that a test edits between
// syncs. The refresh token reads orders alone: every other API answers it
// as a scope it lacks.
type ebayShop struct {
	mu     sync.Mutex
	orders map[string]map[string]any
}

func ebayShopOrder(id string, created, modified time.Time, lines ...string) map[string]any {
	items := []any{}
	for _, line := range lines {
		items = append(items, map[string]any{"lineItemId": line, "title": "Mug", "quantity": 1,
			"total": map[string]any{"value": "9.99", "currency": "EUR"}})
	}
	return map[string]any{"orderId": id, "creationDate": created.UTC().Format("2006-01-02T15:04:05.000Z"),
		"lastModifiedDate": modified.UTC().Format("2006-01-02T15:04:05.000Z"), "orderFulfillmentStatus": "NOT_STARTED",
		"pricingSummary": map[string]any{"total": map[string]any{"value": "9.99", "currency": "EUR"}}, "lineItems": items}
}

func (s *ebayShop) put(order map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orders[order["orderId"].(string)] = order
}

func (s *ebayShop) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch r.URL.Path {
		case "/identity/v1/oauth2/token":
			_ = r.ParseForm()
			if id, secret, _ := r.BasicAuth(); id != ebayAppID || secret != ebayCertID || r.Form.Get("refresh_token") != ebayRefresh {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"invalid_grant"}`)
				return
			}
			fmt.Fprint(w, `{"access_token":"v^1.1#access","expires_in":7200}`)
		case "/commerce/identity/v1/user/":
			fmt.Fprint(w, `{"userId":"u-77","username":"acme-shop","registrationMarketplaceId":"EBAY_DE"}`)
		case "/graphql":
			fmt.Fprint(w, `{"errors":[{"message":"Insufficient permissions","extensions":{"code":"UNAUTHORIZED"}}],"data":null}`)
		case "/sell/fulfillment/v1/order":
			filter := r.URL.Query().Get("filter")
			field, bounds, _ := strings.Cut(filter, ":[")
			from, to, _ := strings.Cut(strings.TrimSuffix(bounds, "]"), "..")
			a, _ := time.Parse(time.RFC3339, from)
			b, _ := time.Parse(time.RFC3339, to)
			name := map[string]string{"creationdate": "creationDate", "lastmodifieddate": "lastModifiedDate"}[field]
			var rows []map[string]any
			for _, id := range slices.Sorted(maps.Keys(s.orders)) {
				at, _ := time.Parse(time.RFC3339, s.orders[id][name].(string))
				if !at.Before(a) && !at.After(b) {
					rows = append(rows, s.orders[id])
				}
			}
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			page := rows[min(offset, len(rows)):min(offset+limit, len(rows))]
			_ = json.NewEncoder(w).Encode(map[string]any{"total": len(rows), "orders": page})
		default:
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"errors":[{"errorId":1100,"message":"Access denied"}]}`)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func ebayFixture(t *testing.T, code string, shop *ebayShop) fixture {
	t.Helper()
	settings := fmt.Sprintf(`{"client_id":%q,"history_start":%q}`, ebayAppID, time.Now().UTC().AddDate(-2, 0, 0).Format(time.DateOnly))
	f := newFixture(t, "http://unused", "ebay", settings, plan{code: code})
	url := shop.serve(t)
	endpoints := connector.DefaultEndpoints()
	endpoints.Ebay, endpoints.EbayZ, endpoints.EbayGraphQL = url, url, url+"/graphql"
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	conn := f.store.connectors["conn-1"]
	var err error
	secret := connector.EbaySecret(ebayCertID, ebayRefresh, "", "")
	if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal([]byte(secret), connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestEbaySyncs runs eBay through the syncer. Free reads every table in
// full on every sync. Pro reads in full first, then follows orders by
// their last change: an edited order replaces its line items.
func TestEbaySyncs(t *testing.T) {
	long := time.Now().AddDate(0, -3, 0)
	shop := func() *ebayShop {
		s := &ebayShop{orders: map[string]map[string]any{}}
		s.put(ebayShopOrder("O1", long, long, "O1-1", "O1-2"))
		s.put(ebayShopOrder("O2", long, long, "O2-1"))
		return s
	}
	lines := func(t *testing.T, f fixture) []string {
		var out []string
		for _, line := range f.snapshotRows(t, "order_line_items") {
			var row map[string]any
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprint(row["line_item_id"], " ", row["order_id"]))
		}
		slices.Sort(out)
		return out
	}
	t.Run("free reads every table in full on every sync", func(t *testing.T) {
		f := ebayFixture(t, "free", shop())
		for _, id := range []string{"sync-1", "sync-2"} {
			if res := f.run(t, id); res.Mode != model.ConnectorSyncFull || res.MinEvery != time.Hour {
				t.Fatalf("%s: mode = %s, min every = %s", id, res.Mode, res.MinEvery)
			}
		}
		want := []string{"order_line_items", "orders", "shipping_fulfillment_line_items", "shipping_fulfillments"}
		if tables := slices.Sorted(maps.Keys(f.store.tables)); !slices.Equal(tables, want) {
			t.Fatalf("tables = %v", tables)
		}
		if got := lines(t, f); !slices.Equal(got, []string{"O1-1 O1", "O1-2 O1", "O2-1 O2"}) {
			t.Fatalf("line items = %v", got)
		}
	})
	t.Run("pro follows changed orders between full reads", func(t *testing.T) {
		s := shop()
		f := ebayFixture(t, "pro", s)
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatalf("mode = %s, cursor = %v", res.Mode, f.store.connectors["conn-1"].ChangeCursor)
		}
		s.put(ebayShopOrder("O1", long, time.Now(), "O1-1"))
		s.put(ebayShopOrder("O3", time.Now(), time.Now(), "O3-1"))
		res := f.run(t, "sync-2")
		if res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "order_line_items") {
			t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
		}
		if got := lines(t, f); !slices.Equal(got, []string{"O1-1 O1", "O2-1 O2", "O3-1 O3"}) {
			t.Fatalf("line items = %v", got)
		}
	})
}

// TestEbayLiveSyncs syncs a real seller twice on Pro, a full read and a
// change read, when FOUNDRY_LIVE_EBAY is set (connector/ebay_live_test.go
// says its shape).
func TestEbayLiveSyncs(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_EBAY")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_EBAY is not set")
	}
	var account struct {
		ClientID     string         `json:"client_id"`
		ClientSecret string         `json:"client_secret"`
		RefreshToken string         `json:"refresh_token"`
		SigningKey   string         `json:"signing_key"`
		SigningJWE   string         `json:"signing_jwe"`
		Seeded       map[string]int `json:"seeded"`
	}
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.RefreshToken == "" {
		t.Fatalf("FOUNDRY_LIVE_EBAY: %v", err)
	}
	settings := fmt.Sprintf(`{"client_id":%q,"history_start":%q}`, account.ClientID, time.Now().UTC().AddDate(0, 0, -90).Format(time.DateOnly))
	f := newFixture(t, "http://unused", "ebay", settings, plan{code: "pro"})
	f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	f.syncer.MaxRows, f.syncer.MaxBytes = 100_000, 256<<20
	conn := f.store.connectors["conn-1"]
	secret := connector.EbaySecret(account.ClientSecret, account.RefreshToken, account.SigningKey, account.SigningJWE)
	var err error
	if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal([]byte(secret), connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || f.store.connectors["conn-1"].ChangeCursor == nil {
		t.Fatalf("mode = %s, cursor = %v", res.Mode, f.store.connectors["conn-1"].ChangeCursor)
	}
	for table, least := range account.Seeded {
		if got := len(f.snapshotRows(t, table)); got < least {
			t.Errorf("%s holds %d rows, seeded %d", table, got, least)
		}
	}
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
}
