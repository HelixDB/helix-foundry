package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// The live test reads a real Shopify store as Foundry does, and tags one of
// its products to follow the change. It runs only when FOUNDRY_LIVE_SHOPIFY
// holds the store as JSON (other fields are ignored):
//
//	{"shop": "acme-dev.myshopify.com", "client_id": "…", "secret": "…",
//	 "writer_client_id": "…", "writer_secret": "…",
//	 "seeded": {"orders": 5, "order_lines": 5, "customers": 3, "products": 3},
//	 "seeded_details": {"unavailable": ["balance_transactions", "disputes", "payments_balance_history", "payments_balances", "payouts"],
//	   "warnings": 1, "product_id": "gid://shopify/Product/…", "customer_id": "gid://shopify/Customer/…"}}
//
// client_id and secret are a Dev Dashboard app's Client ID and secret, or,
// without client_id, secret is a custom app's Admin API access token: the
// app Foundry reads with, with the scopes the site's guide lists and
// protected customer data access. writer_client_id and writer_secret are
// another app of the store's with write_products and write_customers (the
// read app's own, when absent): this test tags product_id with it and
// untags it, and the syncer's TestShopifyLiveSyncs writes a note on
// customer_id and restores it. seeded is the least rows each table holds
// (and, for a table a read's nodes fill, that its preview holds some);
// seeded_details.unavailable the exact tables Discover lists as
// unavailable (a development store has no Shopify Payments), and warnings
// how many warnings a test gives (one, of 60 days of orders, for an app
// without read_all_orders). Each check of a detail is skipped when it is
// absent.
type shopifyLiveAccount struct {
	Shop           string         `json:"shop"`
	ClientID       string         `json:"client_id"`
	Secret         string         `json:"secret"`
	WriterClientID string         `json:"writer_client_id"`
	WriterSecret   string         `json:"writer_secret"`
	Seeded         map[string]int `json:"seeded"`
	Details        struct {
		Unavailable []string `json:"unavailable"`
		Warnings    *int     `json:"warnings"`
		ProductID   string   `json:"product_id"`
		CustomerID  string   `json:"customer_id"`
	} `json:"seeded_details"`
}

// writer is the account of the app the test edits the store with.
func (a shopifyLiveAccount) writer() shopifyLiveAccount {
	if a.WriterSecret == "" {
		return a
	}
	a.ClientID, a.Secret = a.WriterClientID, a.WriterSecret
	return a
}

// shopifyLiveSource is the account's source, prepared as the API stores it.
func shopifyLiveSource(t *testing.T, k *shopifyKind, account shopifyLiveAccount) Source {
	t.Helper()
	settings, _ := json.Marshal(ShopifySettings{Shop: account.Shop, ClientID: account.ClientID, Sales: true})
	prepared, err := k.Prepare(Source{Settings: settings, Secret: account.Secret})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return Source{Settings: prepared, Secret: account.Secret}
}

// shopifyLiveRows reads tables through SyncPass, by table.
func shopifyLiveRows(t *testing.T, k *shopifyKind, src Source, tables []Table) map[string][]map[string]any {
	t.Helper()
	sinks := map[string]*rowSink{}
	rows := map[string]RowWriter{}
	for _, table := range tables {
		sinks[table.Name] = &rowSink{}
		rows[table.Name] = sinks[table.Name]
	}
	if _, err := k.SyncPass(context.Background(), src, tables, rows, noDocuments{}); err != nil {
		t.Fatalf("SyncPass: %v", err)
	}
	out := map[string][]map[string]any{}
	for name, sink := range sinks {
		out[name] = sink.rows
	}
	return out
}

func TestShopifyLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_SHOPIFY")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_SHOPIFY is not set")
	}
	var account shopifyLiveAccount
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.Shop == "" || account.Secret == "" {
		t.Fatalf("FOUNDRY_LIVE_SHOPIFY: %v (a shop and secret are needed)", err)
	}
	ctx := context.Background()
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "shopify").(*shopifyKind)
	src := shopifyLiveSource(t, k, account)

	d, err := k.Discover(ctx, src)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	t.Run("lists every table, or why it can't be read", func(t *testing.T) {
		listed := append(tableNames(d), unavailableNames(d)...)
		if slices.Sort(listed); !slices.Equal(listed, slices.Sorted(slices.Values(append(shopifyAllTables(), shopifyReportTables()...)))) {
			t.Fatalf("tables = %v, unavailable = %v", tableNames(d), d.Unavailable)
		}
		unavailableObjects := slices.DeleteFunc(unavailableNames(d), func(name string) bool { return slices.Contains(shopifyReportTables(), name) })
		if want := account.Details.Unavailable; want != nil && !slices.Equal(slices.Sorted(slices.Values(unavailableObjects)), slices.Sorted(slices.Values(want))) {
			t.Fatalf("unavailable = %v, want %v", d.Unavailable, want)
		}
		// A preview reads a few of each read's nodes, so only the tables
		// those nodes fill (not their refunds or returns, say) must show one.
		roots := map[string]bool{"shop": true}
		for _, op := range shopifyOps {
			roots[op.root.table] = true
		}
		for name, least := range account.Seeded {
			if least > 0 && roots[name] && len(findTable(t, d, name).Preview) == 0 {
				t.Errorf("%s has no preview", name)
			}
		}
		if want := account.Details.Warnings; want != nil && len(d.Warnings) != *want {
			t.Errorf("warnings = %q, want %d", d.Warnings, *want)
		}
		if slices.ContainsFunc(d.Warnings, func(w string) bool { return strings.Contains(w, "withholds") }) {
			t.Errorf("warnings = %q: the app lacks protected customer data access", d.Warnings)
		}
	})

	full := shopifyLiveRows(t, k, src, d.Tables)
	t.Run("a full read holds every seeded row, linked", func(t *testing.T) {
		for name, least := range account.Seeded {
			if got := len(full[name]); got < least {
				t.Errorf("%s holds %d rows, want at least %d", name, got, least)
			}
		}
		ids := map[string]map[any]bool{}
		for name, rows := range full {
			if slices.Contains(shopifyReportTables(), name) {
				continue // aggregate rows are keyed by day or month, not object ID
			}
			ids[name] = map[any]bool{}
			if name == shopifyVariantComponents {
				continue // keyed by its two variants
			}
			for _, row := range rows {
				if id, _ := row["id"].(string); !strings.HasPrefix(id, "gid://shopify/") {
					t.Errorf("%s has a row without a global id: %v", name, row)
				}
				ids[name][row["id"]] = true
			}
		}
		// Each child read with its parent names a parent the read holds.
		for _, link := range [][3]string{{"order_lines", "order_id", "orders"}, {"shipping_lines", "order_id", "orders"},
			{"order_transactions", "order_id", "orders"}, {"refunds", "order_id", "orders"}, {"fulfillments", "order_id", "orders"},
			{"refund_lines", "order_id", "orders"}, {"returns", "order_id", "orders"}, {"return_lines", "return_id", "returns"},
			{"product_variants", "product_id", "products"}, {shopifyVariantComponents, "product_variant_id", "product_variants"},
			{shopifyVariantComponents, "component_variant_id", "product_variants"}, {"inventory_levels", "inventory_item_id", "inventory_items"},
			{shopifyGiftCardTransactions, "gift_card_id", "gift_cards"}} {
			for _, row := range full[link[0]] {
				if !ids[link[2]][row[link[1]]] {
					t.Errorf("%s.%s = %v names no row of %s", link[0], link[1], row[link[1]], link[2])
				}
			}
		}
	})

	t.Run("paged reads go on page after page", func(t *testing.T) {
		saved := slices.Clone(shopifyOps)
		t.Cleanup(func() { shopifyOps = saved })
		for i := range shopifyOps {
			if !shopifyOps[i].bulk {
				shopifyOps[i].page = 1
			}
		}
		paged := shopifyLiveRows(t, k, src, slices.DeleteFunc(slices.Clone(d.Tables), func(table Table) bool {
			op, ok := shopifyOpOf(table.Name)
			return !ok || op.bulk
		}))
		for name, rows := range paged {
			if len(rows) != len(full[name]) {
				t.Errorf("%s: %d rows a page at a time, %d at once", name, len(rows), len(full[name]))
			}
		}
	})

	t.Run("a change read follows a tagged product", func(t *testing.T) {
		if account.Details.ProductID == "" || !slices.Contains(tableNames(d), "products") {
			t.Skip("seeded_details.product_id is not set, or products can't be read")
		}
		start, err := k.Start(ctx, src, d.Tables)
		if err != nil {
			t.Fatal(err)
		}
		c, err := k.client(shopifyLiveSource(t, k, account.writer()))
		if err != nil {
			t.Fatal(err)
		}
		tag := fmt.Sprintf("foundry-live-%d", time.Now().UnixNano())
		edit := func(mutation string) {
			var out map[string]struct {
				UserErrors []shopifyGraphQLError `json:"userErrors"`
			}
			err := c.graphql(ctx, "mutation Tag($id: ID!, $tags: [String!]!) { "+mutation+"(id: $id, tags: $tags) { userErrors { message } } }",
				map[string]any{"id": account.Details.ProductID, "tags": []string{tag}}, &out)
			if err != nil || len(out[mutation].UserErrors) > 0 {
				t.Fatalf("%s: %v %v", mutation, err, out)
			}
		}
		edit("tagsAdd")
		t.Cleanup(func() { edit("tagsRemove") })
		deadline := time.Now().Add(3 * time.Minute)
		for {
			w := &shopifyChanges{}
			if _, err := k.Changes(ctx, src, d.Tables, start.Cursor, w); err != nil {
				t.Fatalf("Changes: %v", err)
			}
			if slices.ContainsFunc(w.rows["products"], func(row map[string]any) bool {
				return row["id"] == account.Details.ProductID && strings.Contains(fmt.Sprint(row["tags"]), tag)
			}) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the tagged product never came back: %q, resets %v", w.log, w.resets)
			}
			time.Sleep(10 * time.Second)
		}
	})

	t.Run("a wrong secret is refused and reads nothing", func(t *testing.T) {
		bad := src
		bad.Secret = "fake-wrong-secret-0000"
		if account.ClientID == "" {
			bad.Secret = "shp" + "at_fake-wrong-token-0000"
		}
		if _, err := k.Discover(ctx, bad); !errors.As(err, new(*AuthError)) {
			t.Fatalf("Discover = %v, want an AuthError", err)
		}
		sink := &rowSink{}
		if _, err := k.SyncPass(ctx, bad, d.Tables[:1], map[string]RowWriter{d.Tables[0].Name: sink}, noDocuments{}); err == nil || len(sink.rows) != 0 {
			t.Fatalf("SyncPass = %v, rows = %d", err, len(sink.rows))
		}
	})
}
