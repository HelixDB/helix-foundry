package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestShopifyPrepare(t *testing.T) {
	k := newShopifyKind(DefaultEndpoints().Shopify, Guard{})
	secret := "fake-client-secret-0000"
	defaultStart := time.Now().UTC().AddDate(-2, 0, 0).Format(time.DateOnly)
	for _, c := range []struct {
		name, settings, secret, want, err string
	}{
		{name: "a bare name", settings: `{"shop":" Acme "}`, secret: shopifyTestToken, want: `{"shop":"acme.myshopify.com"}`},
		{name: "a URL of the store", settings: `{"shop":"https://Acme.myshopify.com/admin"}`, secret: shopifyTestToken,
			want: `{"shop":"acme.myshopify.com"}`},
		{name: "the domain", settings: `{"shop":"acme-2.myshopify.com/"}`, secret: shopifyTestToken, want: `{"shop":"acme-2.myshopify.com"}`},
		{name: "the admin's URL", settings: `{"shop":"admin.shopify.com/store/acme/orders"}`, secret: shopifyTestToken,
			want: `{"shop":"acme.myshopify.com"}`},
		{name: "a Dev Dashboard app", settings: `{"shop":"acme","client_id":" abc123 "}`, secret: " " + secret + " ",
			want: `{"shop":"acme.myshopify.com","client_id":"abc123"}`},
		{name: "an explicit history start", settings: `{"shop":"acme","history_start":" 2025-01-01 "}`, secret: shopifyTestToken,
			want: `{"shop":"acme.myshopify.com","history_start":"2025-01-01"}`},
		{name: "an invalid history start", settings: `{"shop":"acme","history_start":"2024-02-30"}`, secret: shopifyTestToken,
			err: "the Shopify reports history start must be a date"},
		{name: "before Shopify retains sessions", settings: `{"shop":"acme","history_start":"2022-09-30"}`, secret: shopifyTestToken,
			err: "the Shopify reports history start must be a date"},
		{name: "a future history start", settings: `{"shop":"acme","history_start":"9999-12-31"}`, secret: shopifyTestToken,
			err: "the Shopify reports history start must be a date"},
		{name: "a custom domain", settings: `{"shop":"shop.acme.com"}`, secret: shopifyTestToken, err: "not a custom domain"},
		{name: "http", settings: `{"shop":"http://acme.myshopify.com"}`, secret: shopifyTestToken, err: "not a custom domain"},
		{name: "a port", settings: `{"shop":"https://acme.myshopify.com:8443"}`, secret: shopifyTestToken, err: "not a custom domain"},
		{name: "a user", settings: `{"shop":"https://ada@acme.myshopify.com"}`, secret: shopifyTestToken, err: "not a custom domain"},
		{name: "another admin page", settings: `{"shop":"https://admin.shopify.com/apps"}`, secret: shopifyTestToken, err: "not a custom domain"},
		{name: "no store", settings: `{}`, secret: shopifyTestToken, err: "not a custom domain"},
		{name: "a Client ID with a space", settings: `{"shop":"acme","client_id":"ab c"}`, secret: secret,
			err: "the Client ID has a space in it: copy it again from the app's Settings in the Dev Dashboard"},
		{name: "a Client ID without its secret", settings: `{"shop":"acme","client_id":"abc"}`, secret: "  ", err: "enter the app's Client secret"},
		{name: "nothing", settings: `{"shop":"acme"}`, err: "enter the app's Client ID and secret, or a custom app's Admin API access token"},
		{name: "a secret with a space", settings: `{"shop":"acme"}`, secret: "abc def", err: "the key has a space in it: copy it again"},
		{name: "an access token as a Client secret", settings: `{"shop":"acme","client_id":"abc"}`, secret: shopifyTestToken,
			err: "this is an Admin API access token: leave Client ID empty, or enter the app's Client secret"},
		{name: "a Client secret alone", settings: `{"shop":"acme"}`, secret: shopifyTestSecret,
			err: "this is an app's Client secret: also enter the app's Client ID"},
		{name: "an unknown field", settings: `{"shop":"acme","store":"acme"}`, secret: shopifyTestToken,
			err: "this connector takes a store and, for a Dev Dashboard app, its Client ID"},
		{name: "not JSON", settings: `[`, secret: shopifyTestToken, err: "this connector takes a store"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := k.Prepare(Source{Settings: json.RawMessage(c.settings), Secret: c.secret})
			if c.err != "" {
				if msg := invalidMessage(t, err); !strings.Contains(msg, c.err) {
					t.Fatalf("message = %q, want %q", msg, c.err)
				}
				if strings.TrimSpace(c.secret) != "" && strings.Contains(err.Error(), strings.TrimSpace(c.secret)) {
					t.Fatalf("the error names the secret: %v", err)
				}
				return
			}
			if !strings.Contains(c.want, `"history_start"`) {
				c.want = strings.TrimSuffix(c.want, "}") + fmt.Sprintf(`,"history_start":%q}`, defaultStart)
			}
			if err != nil || string(got) != c.want {
				t.Fatalf("Prepare = %s, %v; want %s", got, err, c.want)
			}
		})
	}
	t.Run("hint and target", func(t *testing.T) {
		if got := k.Hint(" " + shopifyTestToken + " "); got != "shpat…0000" {
			t.Fatalf("Hint = %q", got)
		}
		if got := k.Hint("short"); got != "…" {
			t.Fatalf("Hint of a short secret = %q", got)
		}
		target, err := k.Target(json.RawMessage(`{"shop":"acme.myshopify.com","client_id":"abc"}`))
		if err != nil || target != "acme.myshopify.com abc" {
			t.Fatalf("Target = %q, %v", target, err)
		}
		if _, err := k.Target(json.RawMessage(`{"shop":"acme.com"}`)); err == nil {
			t.Fatal("Target of unreadable settings has no error")
		}
		if streams := k.Streams(Source{}); streams != nil {
			t.Fatalf("Streams = %v", streams)
		}
	})
}

func TestShopifyTablesAndQueries(t *testing.T) {
	all := func(string) bool { return true }
	t.Run("every table is filled by one read, and its columns are whole", func(t *testing.T) {
		// The store itself and its balances come from non-connection queries.
		filled := map[string]int{"shop": 1, "payments_balances": 1, "payments_balance_history": 1}
		for _, op := range shopifyOps {
			for _, table := range op.tables() {
				filled[table]++
			}
		}
		for _, table := range shopifyTables {
			if filled[table.name] != 1 {
				t.Errorf("%s is filled by %d reads", table.name, filled[table.name])
			}
			names := map[string]bool{}
			for _, c := range table.columns {
				if names[c.name] {
					t.Errorf("%s.%s is listed twice", table.name, c.name)
				}
				names[c.name] = true
			}
			for _, fk := range table.fks {
				if !names[fk.Column] {
					t.Errorf("%s's foreign key names no column %s", table.name, fk.Column)
				}
				shopifyTableNamed(fk.ReferencedTable) // panics on a table that isn't one
			}
		}
		if len(filled) != len(shopifyTables) {
			t.Errorf("the reads fill %d tables, want %d", len(filled), len(shopifyTables))
		}
	})
	t.Run("every query is balanced and the same each time", func(t *testing.T) {
		for _, op := range shopifyOps {
			for _, page := range []int{0, 5} {
				q := op.query("updated_at:>='2026-12-01'", page, all)
				if strings.Count(q, "{") != strings.Count(q, "}") || strings.Count(q, "(") != strings.Count(q, ")") {
					t.Errorf("%s's query is unbalanced: %s", op.name, q)
				}
				if q != op.query("updated_at:>='2026-12-01'", page, all) {
					t.Errorf("%s's query changes between calls", op.name)
				}
			}
		}
	})
	op := func(name string) shopifyOp {
		return shopifyOps[slices.IndexFunc(shopifyOps, func(op shopifyOp) bool { return op.name == name })]
	}
	t.Run("a bulk read", func(t *testing.T) {
		q := op("orders").query("", 0, all)
		for _, want := range []string{"{ orders { edges { node { __typename id ", "transactions { id ",
			"lineItems { edges { node { __typename id ", "shippingLines(includeRemovals: true) { edges { node { __typename id ",
			"taxLines { title rate priceSet { shopMoney { amount } } }", "totalPriceSet { presentmentMoney { amount } shopMoney { amount } }"} {
			if !strings.Contains(q, want) {
				t.Errorf("the orders read lacks %q: %s", want, q)
			}
		}
		if strings.Contains(q, "pageInfo") || strings.Contains(q, "first:") || strings.Contains(q, "__parentId") {
			t.Errorf("a bulk read pages: %s", q)
		}
		filtered := op("orders").query(shopifyRead{op: op("orders"), since: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}.filter(), 0, all)
		if !strings.HasPrefix(filtered, `{ orders(query: "updated_at:>='2026-12-01T00:00:00Z'") { edges`) {
			t.Errorf("the changed orders' read = %s", filtered)
		}
	})
	t.Run("a paged read", func(t *testing.T) {
		q := op("payouts").query("issued_at:>='2026-11-01'", 50, all)
		if !strings.HasPrefix(q, `query Page($after: String) { shopifyPaymentsAccount { payouts(first: 50, after: $after, query: "issued_at:>='2026-11-01'") { edges`) ||
			!strings.HasSuffix(q, " pageInfo { hasNextPage endCursor } } } }") {
			t.Errorf("the payouts read = %s", q)
		}
		if !strings.Contains(q, "bankAccount { accountNumberLastDigits }") {
			t.Errorf("the payouts read leaves out the bank account the app may read: %s", q)
		}
		if q := op("payouts").query("", 50, func(scope string) bool { return scope != "read_shopify_payments_bank_accounts" }); strings.Contains(q, "bankAccount") {
			t.Errorf("the payouts read asks for a bank account the app may not read: %s", q)
		}
		if q := op("locations").query("", 100, all); !strings.Contains(q, "locations(first: 100, after: $after, includeInactive: true, includeLegacy: true)") {
			t.Errorf("the locations read = %s", q)
		}
		if q := op("orders").query("", 5, all); !strings.Contains(q, "lineItems(first: 2)") || !strings.Contains(q, "transactions(first: 2) { id") {
			t.Errorf("a preview of orders doesn't bound what it nests: %s", q)
		}
	})
	t.Run("change filters", func(t *testing.T) {
		at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.FixedZone("CET", 3600))
		for name, want := range map[string]string{
			"orders":               "updated_at:>='2026-12-01T09:00:00Z'",
			"adjustments":          "updated_at:>='2026-12-01T09:00:00Z'",
			"customers":            "updated_at:>='2026-11-30'",
			"products":             "updated_at:>='2026-12-01T09:00:00Z'",
			"payouts":              "issued_at:>='2026-11-01T09:00:00Z'",
			"balance_transactions": "processed_at:>='2026-11-01T09:00:00Z'",
			"inventory":            "",
			"locations":            "",
			"discounts":            "",
			// Read in full: its own filter isn't one of when it changed.
			"product_variant_components": "",
			"disputes":                   "",
		} {
			if got := (shopifyRead{op: op(name), since: at}).filter(); got != want {
				t.Errorf("%s's filter = %q, want %q", name, got, want)
			}
			if got := (shopifyRead{op: op(name)}).filter(); got != "" {
				t.Errorf("%s's full read filters %q", name, got)
			}
		}
	})
	t.Run("rows", func(t *testing.T) {
		row := shopifyTableNamed("order_lines").row(shopifyNode{"id": "gid://shopify/LineItem/1", "quantity": "3",
			"taxLines": []any{map[string]any{"priceSet": map[string]any{"shopMoney": map[string]any{"amount": "0.1"}}},
				map[string]any{"priceSet": map[string]any{"shopMoney": map[string]any{"amount": "0.205"}}},
				map[string]any{"priceSet": map[string]any{"shopMoney": map[string]any{"amount": "x"}}}}})
		if row["quantity"] != json.Number("3") || row["tax_total"] != "0.305" || row["current_quantity"] != nil {
			t.Errorf("row = %v", row)
		}
		if row := shopifyTableNamed("shipping_lines").row(shopifyNode{"id": "x"}); row["tax_total"] != nil || fmt.Sprint(row["id"]) != "x" {
			t.Errorf("a line with no tax lines = %v", row)
		}
		for gid, want := range map[string]any{"gid://shopify/Order/123": "123", "gid://shopify/Order/123?x=1": "123",
			"gid://shopify/Order/": nil, "123": nil} {
			if got := shopifyLegacy(gid); got != want {
				t.Errorf("shopifyLegacy(%q) = %v, want %v", gid, got, want)
			}
		}
		if shopifyNumber(json.Number("7")) != 7 || shopifyNumber("8") != 8 || shopifyNumber(nil) != 0 || shopifyNumber("x") != 0 {
			t.Error("shopifyNumber reads a count wrong")
		}
		if _, ok := shopifyOpOf("shop"); ok {
			t.Error("the store's row has a read of its own")
		}
	})
}

// shopifySync reads names through SyncPass, each table to a sink of its own.
func shopifySync(t *testing.T, k *shopifyKind, src Source, names ...string) (map[string][]map[string]any, error) {
	t.Helper()
	var tables []Table
	sinks := map[string]*rowSink{}
	rows := map[string]RowWriter{}
	for _, name := range names {
		tables = append(tables, shopifyTableNamed(name).table())
		sinks[name] = &rowSink{}
		rows[name] = sinks[name]
	}
	_, err := k.SyncPass(context.Background(), src, tables, rows, noDocuments{})
	out := map[string][]map[string]any{}
	for name, sink := range sinks {
		out[name] = sink.rows
	}
	return out, err
}

// shopifyAllTables are every table's name.
func shopifyAllTables() []string {
	var names []string
	for _, t := range shopifyTables {
		names = append(names, t.name)
	}
	return names
}

func TestShopifyDiscover(t *testing.T) {
	ctx := context.Background()
	without := func(scopes ...string) []string {
		return slices.DeleteFunc(slices.Clone(shopifyAllScopes), func(s string) bool { return slices.Contains(scopes, s) })
	}
	reasons := func(d Discovery) map[string]string {
		out := map[string]string{}
		for _, u := range d.Unavailable {
			out[u.Name] = u.Reason
		}
		return out
	}
	// Off, the sales table isn't there at all, whatever the app may read, and
	// the store is asked for nothing more; on, it is as any order table.
	t.Run("sales only when asked for", func(t *testing.T) {
		for _, approved := range []bool{true, false} {
			s := shopifyFullStore(t)
			s.notApproved["orders"] = !approved
			off, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s))
			if err != nil {
				t.Fatal(err)
			}
			asked := len(s.queries)
			on, err := shopifyTestKind(t, s).Discover(ctx, shopifySalesSource(s))
			if err != nil {
				t.Fatal(err)
			}
			if _, why := reasons(off)["sales"]; why || slices.Contains(tableNames(off), "sales") {
				t.Errorf("off: tables = %v, unavailable = %v", tableNames(off), off.Unavailable)
			}
			if _, why := reasons(on)["sales"]; why == approved || slices.Contains(tableNames(on), "sales") != approved {
				t.Errorf("on: tables = %v, unavailable = %v", tableNames(on), on.Unavailable)
			}
			if len(s.queries) != 2*asked {
				t.Errorf("%d queries off, %d on", asked, len(s.queries)-asked)
			}
			if without := slices.DeleteFunc(tableNames(on), func(n string) bool { return n == "sales" }); !slices.Equal(tableNames(off), without) {
				t.Errorf("off: tables = %v, want %v", tableNames(off), without)
			}
		}
	})
	t.Run("every table, with previews", func(t *testing.T) {
		s := shopifyFullStore(t)
		d, err := shopifyTestKind(t, s).Discover(ctx, shopifySalesSource(s))
		if err != nil {
			t.Fatal(err)
		}
		if got := tableNames(d); !slices.Equal(got, shopifyAllTables()) || !slices.Equal(unavailableNames(d), shopifyReportTables()) || reasons(d)["daily_sessions"] != shopifyLacks("read_reports") || d.Warnings != nil {
			t.Fatalf("tables = %v, unavailable = %v, warnings = %v", got, d.Unavailable, d.Warnings)
		}
		for name, want := range map[string]int{"shop": 1, "orders": 1, "order_lines": 1, "order_transactions": 1, "locations": 1,
			"discounts": 1, "payments_balances": 2, "payments_balance_history": 2, "payouts": 1, "disputes": 1, "customers": 0, "shipping_lines": 0} {
			if got := len(findTable(t, d, name).Preview); got != want {
				t.Errorf("%s's preview has %d rows, want %d", name, got, want)
			}
		}
		var line map[string]any
		_ = json.Unmarshal(findTable(t, d, "order_lines").Preview[0], &line)
		if line["order_id"] != "gid://shopify/Order/1" || line["sku"] != "MUG" {
			t.Errorf("an order line's preview = %v", line)
		}
		if fks := findTable(t, d, "balance_transactions").ForeignKeys; len(fks) != 3 {
			t.Errorf("balance_transactions' foreign keys = %v", fks)
		}
		if !slices.ContainsFunc(s.queries, func(q string) bool { return strings.Contains(q, "customer { id }") }) {
			t.Error("Discover didn't ask for an order's customer")
		}
	})
	t.Run("sessions preview requires report access", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.scopes = append(slices.Clone(s.scopes), "read_reports")
		k, src := shopifyTestKind(t, s), shopifySource(s)
		d, err := k.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		report := findTable(t, d, "daily_sessions")
		if len(report.Preview) != 2 || !slices.Equal(report.PrimaryKey, []string{"day"}) {
			t.Fatalf("report discovery = %+v", report)
		}
		s.notApproved["daily_sessions"] = true
		d, err = k.Discover(ctx, src)
		if err != nil || !strings.Contains(reasons(d)["daily_sessions"], "Level 2 protected customer data") {
			t.Fatalf("denied report: unavailable = %v, error = %v", d.Unavailable, err)
		}
		s.reportParseError = true
		d, err = k.Discover(ctx, src)
		if err != nil || !strings.Contains(reasons(d)["daily_sessions"], "could not parse") || len(findTable(t, d, "shop").Preview) != 1 {
			t.Fatalf("invalid report: unavailable = %v, error = %v", d.Unavailable, err)
		}
		s.reportParseError = false
		s.scopes = []string{"read_reports"}
		if _, err := k.Discover(ctx, src); err == nil || !strings.Contains(err.Error(), "Level 2 protected customer data") {
			t.Fatalf("report-only app without approval: %v", err)
		}
	})
	t.Run("a sync's discovery probes protected data and shows nothing", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.notApproved["orders"] = true
		src := shopifySalesSource(s)
		src.ForSync = true
		d, err := shopifyTestKind(t, s).Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		if got := reasons(d); len(got) != len(shopifyOrderTables)+len(shopifyReportTables()) || got["refund_lines"] != shopifyProtected {
			t.Fatalf("unavailable = %v", got)
		}
		if slices.ContainsFunc(s.queries, func(q string) bool { return strings.HasPrefix(q, "query Page") && !strings.Contains(q, "(first: 1, ") }) {
			t.Error("a sync's discovery read previews") // the access probes ask for one node
		}
		if fks := findTable(t, d, "disputes").ForeignKeys; len(fks) != 0 {
			t.Errorf("disputes keep a foreign key to unavailable orders: %v", fks)
		}
	})
	t.Run("customers Shopify withholds", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.notApproved["customers"] = true
		d, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s))
		if err != nil {
			t.Fatal(err)
		}
		if got := reasons(d); len(got) != 1+len(shopifyReportTables()) || got["customers"] != shopifyProtected {
			t.Fatalf("unavailable = %v", got)
		}
		if fks := findTable(t, d, "orders").ForeignKeys; len(fks) != 0 {
			t.Errorf("orders keep a foreign key to unavailable customers: %v", fks)
		}
	})
	t.Run("scopes", func(t *testing.T) {
		for _, c := range []struct {
			name        string
			scopes      []string
			unavailable map[string]string
		}{
			// Without read_all_orders the order tables are read: Shopify gives
			// the last 60 days of them, and the test warns (TestShopifyRecentOrders).
			{name: "no read_all_orders", scopes: without("read_all_orders")},
			{name: "no read_orders", scopes: without("read_orders", "read_all_orders"), unavailable: map[string]string{
				"orders": shopifyLacks("read_orders"), "refunds": shopifyLacks("read_orders")}},
			{name: "no read_returns", scopes: without("read_returns"), unavailable: map[string]string{
				"returns": shopifyLacks("read_returns"), "return_lines": shopifyLacks("read_returns")}},
			{name: "no payments account", scopes: without("read_shopify_payments_accounts"), unavailable: map[string]string{
				"payouts": shopifyLacks("read_shopify_payments_accounts"), "balance_transactions": "read_shopify_payments_accounts",
				"disputes": "read_shopify_payments_accounts", "payments_balances": "read_shopify_payments_accounts",
				"payments_balance_history": "read_shopify_payments_accounts"}},
			{name: "the older payments scope", scopes: append(without("read_shopify_payments_accounts"), "read_shopify_payments")},
			{name: "no payouts", scopes: without("read_shopify_payments_payouts"), unavailable: map[string]string{
				"payouts": shopifyLacks("read_shopify_payments_payouts"), "balance_transactions": "read_shopify_payments_payouts"}},
			{name: "no disputes", scopes: without("read_shopify_payments_disputes"), unavailable: map[string]string{
				"disputes": shopifyLacks("read_shopify_payments_disputes")}},
			{name: "read_products alone", scopes: append(without("write_products"), "read_products")},
			{name: "no products", scopes: without("write_products"), unavailable: map[string]string{
				"products": shopifyLacks("read_products"), "product_variants": shopifyLacks("read_products"),
				"product_variant_components": shopifyLacks("read_products")}},
			{name: "no inventory, locations or discounts", scopes: without("read_inventory", "read_locations", "read_discounts"),
				unavailable: map[string]string{"inventory_items": "read_inventory", "inventory_levels": "read_inventory",
					"locations": shopifyLacks("read_locations"), "discounts": shopifyLacks("read_discounts")}},
		} {
			t.Run(c.name, func(t *testing.T) {
				s := shopifyFullStore(t)
				s.scopes = c.scopes
				d, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s))
				if err != nil {
					t.Fatal(err)
				}
				got := reasons(d)
				for _, report := range shopifyReportTables() { // covered by the missing read_reports check above
					delete(got, report)
				}
				if len(got) < len(c.unavailable) || len(c.unavailable) == 0 && len(got) != 0 {
					t.Fatalf("unavailable = %v, want %v", got, c.unavailable)
				}
				for table, want := range c.unavailable {
					if !strings.Contains(got[table], want) {
						t.Errorf("%s's reason = %q, want %q", table, got[table], want)
					}
				}
			})
		}
	})
	t.Run("payments", func(t *testing.T) {
		for name, set := range map[string]func(*shopifyStore){
			shopifyLacks("read_shopify_payments_accounts"): func(s *shopifyStore) { s.deniedPayments = true },
			"the store doesn't use Shopify Payments":       func(s *shopifyStore) { s.noPayments = true },
		} {
			s := shopifyFullStore(t)
			set(s)
			d, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s))
			if err != nil {
				t.Fatal(err)
			}
			if got := reasons(d); len(got) != 5+len(shopifyReportTables()) || got["payments_balances"] != name || got["payments_balance_history"] != name || got["payouts"] != name || got["balance_transactions"] != name || got["disputes"] != name {
				t.Errorf("unavailable = %v, want the payments tables: %s", got, name)
			}
		}
	})
	t.Run("an app that reads nothing", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.scopes = nil
		_, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s))
		if msg := refusedMessage(t, err); !strings.Contains(msg, "none of the access scopes Helix reads with") {
			t.Fatalf("message = %q", msg)
		}
	})
	t.Run("warnings", func(t *testing.T) {
		hidden := `{"id":"gid://shopify/Customer/7","numberOfOrders":"3","firstName":null,"lastName":null,"defaultEmailAddress":null,"defaultPhoneNumber":null}`
		for _, c := range []struct {
			name, customer, want string
			app                  bool
		}{
			{name: "a custom app", customer: hidden, want: "a custom app made in the Shopify admin reads them only on stores whose plan includes them"},
			{name: "a Dev Dashboard app", customer: hidden, app: true, want: "until it is approved for them"},
			{name: "a customer with a name", customer: `{"id":"gid://shopify/Customer/7","numberOfOrders":3,"firstName":"Ada"}`},
			{name: "a customer who never ordered", customer: `{"id":"gid://shopify/Customer/7","numberOfOrders":"0"}`},
		} {
			t.Run(c.name, func(t *testing.T) {
				s := shopifyFullStore(t)
				if c.app {
					s.clientCredentials()
				}
				s.customer = c.customer
				d, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s))
				if err != nil {
					t.Fatal(err)
				}
				if c.want == "" && d.Warnings != nil || c.want != "" && (len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], c.want)) {
					t.Fatalf("warnings = %q, want %q", d.Warnings, c.want)
				}
			})
		}
	})
	t.Run("unreadable settings", func(t *testing.T) {
		s := shopifyFullStore(t)
		_, err := shopifyTestKind(t, s).Discover(ctx, Source{Settings: json.RawMessage(`{"shop":"acme"}`), Secret: shopifyTestToken})
		if msg := invalidMessage(t, err); !strings.Contains(msg, "settings are not readable") {
			t.Fatalf("message = %q", msg)
		}
	})
}

func TestShopifyCredentials(t *testing.T) {
	ctx := context.Background()
	authError := func(t *testing.T, err error, want string) {
		t.Helper()
		var auth *AuthError
		if !errors.As(err, &auth) || auth.Provider != "Shopify" {
			t.Fatalf("error = %v, want an AuthError", err)
		}
		if msg := refusedMessage(t, err); !strings.Contains(msg, want) {
			t.Fatalf("message = %q, want %q", msg, want)
		}
	}
	noSecret := func(t *testing.T, err error) {
		t.Helper()
		for _, secret := range []string{shopifyTestSecret, shopifyTestToken, "fake-client-credentials-token"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("the error names a secret: %v", err)
			}
		}
	}
	t.Run("a client credentials token is held and asked for again once refused", func(t *testing.T) {
		s := shopifyFullStore(t).clientCredentials()
		k := shopifyTestKind(t, s)
		if _, err := k.Discover(ctx, shopifySource(s)); err != nil {
			t.Fatal(err)
		}
		if _, err := shopifySync(t, k, shopifySource(s), "shop"); err != nil {
			t.Fatal(err)
		}
		if s.tokenRequests != 1 {
			t.Fatalf("token requests = %d, want 1", s.tokenRequests)
		}
		s.unauthorized = 1
		if _, err := shopifySync(t, k, shopifySource(s), "shop"); err != nil {
			t.Fatal(err)
		}
		if s.tokenRequests != 2 {
			t.Fatalf("token requests after a refusal = %d, want 2", s.tokenRequests)
		}
		s.unauthorized = 2
		_, err := shopifySync(t, k, shopifySource(s), "shop")
		authError(t, err, "Shopify refused the app's token: the app was uninstalled from acme.myshopify.com, or its secret was rotated")
		noSecret(t, err)
	})
	t.Run("another secret is another token", func(t *testing.T) {
		s := shopifyFullStore(t).clientCredentials()
		k := shopifyTestKind(t, s)
		if _, err := shopifySync(t, k, shopifySource(s), "shop"); err != nil {
			t.Fatal(err)
		}
		src := shopifySource(s)
		src.Secret = "fake-other-secret-0000"
		_, err := shopifySync(t, k, src, "shop")
		authError(t, err, "Shopify refused the Client ID or secret")
		if s.tokenRequests != 2 || len(k.tokens.held) != 1 {
			t.Fatalf("token requests = %d, held = %d", s.tokenRequests, len(k.tokens.held))
		}
		for key := range k.tokens.held {
			if strings.Contains(key, shopifyTestSecret) {
				t.Fatal("a token is held by its secret")
			}
		}
	})
	t.Run("the token endpoint's refusals", func(t *testing.T) {
		for _, c := range []struct {
			status     int
			body, want string
			auth       bool
		}{
			{status: 400, body: `{"error":"invalid_client"}`, want: "Shopify refused the Client ID or secret", auth: true},
			{status: 400, body: `{"error":"application_cannot_be_found"}`, want: "Shopify refused the Client ID or secret", auth: true},
			{status: 400, body: `<title>400 - Oauth error invalid_request</title><p>Oauth error invalid_request: Missing or invalid client secret</p>`,
				want: "Shopify refused the Client ID or secret", auth: true},
			{status: 401, want: "Shopify refused the Client ID or secret", auth: true},
			{status: 400, body: `{"error":"shop_not_permitted"}`, want: "the app must belong to the same Shopify organization as acme.myshopify.com"},
			{status: 400, body: `{"error":"app_not_installed"}`, want: "install the app on acme.myshopify.com from the Dev Dashboard"},
			{status: 404, want: "there is no Shopify store at acme.myshopify.com"},
			{status: 503, want: "Shopify could not give the app a token (HTTP 503); Helix will retry"},
			{status: 429, want: "Shopify could not give the app a token (HTTP 429)"},
			{status: 400, body: `{"error":"other"}`, want: "Shopify refused the app a token (HTTP 400): check the Client ID and secret"},
			{status: 200, body: `{"access_token":""}`, want: "Shopify refused the app a token (HTTP 200)"},
		} {
			t.Run(fmt.Sprint(c.status, c.body), func(t *testing.T) {
				s := shopifyFullStore(t).clientCredentials()
				s.tokenStatus, s.tokenBody = c.status, c.body
				_, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s))
				if c.auth {
					authError(t, err, c.want)
				} else if msg := refusedMessage(t, err); !strings.Contains(msg, c.want) || errors.As(err, new(*AuthError)) {
					t.Fatalf("error = %v, want %q and no AuthError", err, c.want)
				}
				noSecret(t, err)
			})
		}
	})
	t.Run("a custom app's token refused", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.unauthorized = 1
		_, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s))
		authError(t, err, "Shopify rejected the Admin API access token: it was revoked or the app was uninstalled")
		noSecret(t, err)
		if s.tokenRequests != 0 {
			t.Fatal("a custom app's token was exchanged")
		}
	})
}

func TestShopifyAnswers(t *testing.T) {
	ctx := context.Background()
	identity := func(t *testing.T, s *shopifyStore) error {
		t.Helper()
		c, err := shopifyTestKind(t, s).client(shopifySource(s))
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.identity(ctx)
		return err
	}
	for _, c := range []struct {
		statuses []int
		want     string
	}{
		{statuses: []int{402}, want: "the store acme.myshopify.com is frozen until its Shopify bill is paid"},
		{statuses: []int{403}, want: "Shopify refuses API access to acme.myshopify.com (marked fraudulent)"},
		{statuses: []int{404}, want: "there is no Shopify store at acme.myshopify.com"},
		{statuses: []int{423}, want: "Shopify locked acme.myshopify.com for going over its API limits"},
		{statuses: []int{503, 503, 503, 503, 503, 503, 503}, want: "Shopify answered HTTP 503; Helix will retry"},
		{statuses: []int{429, 429, 429, 429, 429, 429, 429}, want: "Shopify's API rate limit for this app is spent; Helix will retry"},
		{statuses: []int{400}, want: "Shopify answered HTTP 400; Helix will retry"},
		{statuses: []int{503, 429, 500}},
	} {
		t.Run(fmt.Sprint(c.statuses), func(t *testing.T) {
			s := shopifyFullStore(t)
			s.statuses = c.statuses
			err := identity(t, s)
			if c.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if msg := refusedMessage(t, err); msg != c.want && !strings.HasPrefix(msg, c.want) {
				t.Fatalf("message = %q, want %q", msg, c.want)
			}
		})
	}
	t.Run("a throttled query waits for its cost", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.throttled = 2
		if err := identity(t, s); err != nil {
			t.Fatal(err)
		}
		if len(s.queries) != 3 {
			t.Fatalf("queries = %d, want 3", len(s.queries))
		}
	})
	t.Run("a throttle too long to wait for", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.throttled, s.restore = 1, 0.0001
		err := identity(t, s)
		var limit *RateLimitError
		if !errors.As(err, &limit) || time.Until(limit.Until) < time.Hour {
			t.Fatalf("error = %v, want a RateLimitError hours away", err)
		}
	})
	t.Run("ShopifyQL throttle uses its own retry interval", func(t *testing.T) {
		s := shopifyFullStore(t)
		c, err := shopifyTestKind(t, s).client(shopifySource(s))
		if err != nil {
			t.Fatal(err)
		}
		c.scopes = []string{"read_reports"}
		s.throttled, s.retryAfterSeconds = 1, 180
		last := shopifyLastCompleteDay(time.Now(), shopifyFakeZone)
		err = c.sessions(ctx, shopifyFakeZone, last, last, func(string, map[string]any) error { return nil })
		var limit *RateLimitError
		if !errors.As(err, &limit) || time.Until(limit.Until) < 179*time.Second || len(s.queries) != 1 {
			t.Fatalf("error = %v, calls = %d, want a RateLimitError three minutes away after one call", err, len(s.queries))
		}
	})
	t.Run("a sessions report that stays throttled fails alone", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.reportThrottled, s.scopes = true, append(s.scopes, "read_reports")
		for _, forSync := range []bool{false, true} {
			src := shopifySource(s)
			src.ForSync = forSync
			d, err := shopifyTestKind(t, s).Discover(ctx, src)
			// A sync still reads the table, to report its failure.
			if err != nil || !slices.Contains(tableNames(d), "orders") || slices.Contains(tableNames(d), "daily_sessions") != forSync {
				t.Fatalf("ForSync=%t: %v, %v", forSync, tableNames(d), err)
			}
		}
	})
	t.Run("a sessions report Shopify gives no answer for fails alone", func(t *testing.T) {
		noBackoff(t)
		for _, fails := range []string{"502", `[{"message":"Internal error","extensions":{"code":"INTERNAL_SERVER_ERROR"}}]`, `"unavailable"`} {
			s := shopifyFullStore(t)
			s.reportFails, s.scopes = fails, append(slices.Clone(s.scopes), "read_reports")
			for _, forSync := range []bool{false, true} {
				src := shopifySource(s)
				src.ForSync = forSync
				d, err := shopifyTestKind(t, s).Discover(ctx, src)
				if err != nil || !slices.Contains(tableNames(d), "orders") || slices.Contains(tableNames(d), "daily_sessions") != forSync ||
					!forSync && !slices.ContainsFunc(d.Unavailable, func(u Unavailable) bool {
						return u.Name == "daily_sessions" && strings.HasPrefix(u.Reason, "Shopify ")
					}) {
					t.Fatalf("%s, ForSync=%t: %v, %v, %v", fails, forSync, tableNames(d), d.Unavailable, err)
				}
			}
		}
	})
	t.Run("a sessions report's writer that fails, or a token refused, is not the report's alone", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.scopes = append(slices.Clone(s.scopes), "read_reports")
		c, err := shopifyTestKind(t, s).client(shopifySource(s))
		if err != nil {
			t.Fatal(err)
		}
		c.scopes = s.scopes
		last := shopifyLastCompleteDay(time.Now(), shopifyFakeZone)
		var alone *TableLimitError
		full := errors.New("disk full")
		if err := c.sessions(ctx, shopifyFakeZone, last.AddDate(0, 0, -1), last, func(string, map[string]any) error { return full }); !errors.Is(err, full) || errors.As(err, &alone) {
			t.Fatalf("a failed write = %v", err)
		}
		s.unauthorized = 1
		var auth *AuthError
		if err := c.sessions(ctx, shopifyFakeZone, last.AddDate(0, 0, -1), last, func(string, map[string]any) error { return nil }); !errors.As(err, &auth) || errors.As(err, &alone) {
			t.Fatalf("a refused token = %v", err)
		}
	})
	t.Run("a store that can't be reached", func(t *testing.T) {
		for _, s := range []*shopifyStore{shopifyFullStore(t), shopifyFullStore(t).clientCredentials()} {
			k := shopifyTestKind(t, s)
			k.stores = "http://127.0.0.1:1"
			_, err := k.Discover(ctx, shopifySource(s))
			if msg := refusedMessage(t, err); msg != "could not reach Shopify at acme.myshopify.com; check the store and try again" ||
				strings.Contains(err.Error(), "/admin/") {
				t.Fatalf("error = %v", err)
			}
		}
	})
	t.Run("another error", func(t *testing.T) {
		s := shopifyFullStore(t)
		c, err := shopifyTestKind(t, s).client(shopifySource(s))
		if err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		s.unexpected = true
		s.mu.Unlock()
		err = c.graphql(ctx, "query Unknown { x }", nil, nil)
		if msg := refusedMessage(t, err); msg != "Shopify refused the query: unexpected query" {
			t.Fatalf("message = %q", msg)
		}
	})
}

func TestShopifyRefundRestockItems(t *testing.T) {
	s := shopifyFullStore(t)
	s.refundLines = map[string][]string{"gid://shopify/Refund/31": {
		`{"nodes":[{"id":"gid://shopify/RefundLineItem/81","lineItem":{"id":"gid://shopify/LineItem/21"},"quantity":2,"restockType":"RETURN","restocked":true,"location":{"id":"gid://shopify/Location/5"},"subtotalSet":{"shopMoney":{"amount":"10.00","currencyCode":"USD"}},"totalTaxSet":{"shopMoney":{"amount":"2.00","currencyCode":"USD"}}}],"pageInfo":{"hasNextPage":true,"endCursor":"1"}}`,
		`{"nodes":[{"id":"gid://shopify/RefundLineItem/82","lineItem":{"id":"gid://shopify/LineItem/21"},"quantity":1,"restockType":"NO_RESTOCK","restocked":false,"location":null}],"pageInfo":{"hasNextPage":false}}`,
	}}
	got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), shopifyRefundRestockItems)
	if err != nil {
		t.Fatal(err)
	}
	items := map[string]string{}
	for _, row := range got["refund_restock_items"] {
		if row["refund_id"] != "gid://shopify/Refund/31" {
			t.Fatalf("wrong refund link: %v", row["refund_id"])
		}
		items[fmt.Sprint(row["restock_type"])] = fmt.Sprint(row["quantity"])
	}
	want := map[string]string{"RETURN": "2", "NO_RESTOCK": "1"}
	if !maps.Equal(items, want) || len(got[shopifyRefundRestockItems]) != 2 {
		t.Fatalf("restock quantities = %v, want %v", items, want)
	}
	rows := got[shopifyRefundRestockItems]
	for k, want := range map[string]any{"id": "gid://shopify/RefundLineItem/81", "order_id": "gid://shopify/Order/1", "line_item_id": "gid://shopify/LineItem/21", "restocked": true, "location_id": "gid://shopify/Location/5", "subtotal": "10.00", "subtotal_currency": "USD", "total_tax": "2.00", "total_tax_currency": "USD"} {
		if rows[0][k] != want {
			t.Errorf("%s = %v, want %v", k, rows[0][k], want)
		}
	}
	if rows[1]["location_id"] != nil || rows[1]["restocked"] != false {
		t.Errorf("nullable location and restocked: %v", rows[1])
	}
	s.changed["orders"] = s.bulk["orders"]
	at := time.Now().Add(-time.Hour)
	tables := shopifyTablesOf("orders", shopifyRefundRestockItems)
	cursor, _ := json.Marshal(shopifyCursor{Shop: "gid://shopify/Shop/1", AllOrders: true, Tables: map[string]time.Time{"orders": at, shopifyRefundRestockItems: at}})
	k, src := shopifyTestKind(t, s), shopifySource(s)
	w := &shopifyChanges{}
	_, err = k.Changes(context.Background(), src, tables, cursor, w)
	if err != nil || len(w.resets) != 0 || fmt.Sprint(rows) != fmt.Sprint(w.rows[shopifyRefundRestockItems]) {
		t.Fatalf("replay: %v, resets %v, err %v", w.rows, w.resets, err)
	}
	s.refundLines["gid://shopify/Refund/31"][1] = ""
	w = &shopifyChanges{}
	_, err = k.Changes(context.Background(), src, tables, cursor, w)
	if err != nil || len(w.resets) != 1 || w.resets[shopifyRefundRestockItems] == "" || len(w.rows["orders"]) != 2 {
		t.Fatalf("incomplete page was not isolated: %v, resets %v", err, w.resets)
	}
	s.goneRefunds = map[string]bool{"gid://shopify/Refund/31": true}
	if got, err = shopifySync(t, k, src, shopifyRefundRestockItems); err != nil || len(got[shopifyRefundRestockItems]) != 0 {
		t.Fatalf("a refund deleted since its order was read: %v, %v", got, err)
	}
	s.goneRefunds, s.refundLines = nil, nil
	got, err = shopifySync(t, k, src, shopifyRefundRestockItems)
	if err != nil || len(got[shopifyRefundRestockItems]) != 0 {
		t.Fatalf("explicit empty page: %v, %v", got, err)
	}
	s.deniedRefundLines = true
	d, err := k.Discover(context.Background(), src)
	if err != nil || !slices.Contains(tableNames(d), "orders") || !slices.ContainsFunc(d.Unavailable, func(u Unavailable) bool {
		return u.Name == shopifyRefundRestockItems
	}) {
		t.Fatalf("refund scope discovery: %v, %v", d.Unavailable, err)
	}
	_, err = shopifySync(t, k, src, shopifyRefundRestockItems)
	if alone := (*TableLimitError)(nil); !errors.As(err, &alone) {
		t.Fatalf("missing refund access must not publish an empty table: %v", err)
	}
}

func TestShopifySync(t *testing.T) {
	t.Run("every table", func(t *testing.T) {
		s := shopifyFullStore(t)
		got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), shopifyAllTables()...)
		if err != nil {
			t.Fatal(err)
		}
		counts := map[string]int{}
		for name, rows := range got {
			counts[name] = len(rows)
		}
		want := map[string]int{"shop": 1, "orders": 2, "order_lines": 1, "shipping_lines": 1, "order_transactions": 1, "refunds": 1,
			"fulfillments": 1, "fulfillment_lines": 1, "refund_restock_items": 0, "refund_lines": 1, "sales": 2, "returns": 1, "return_lines": 1, "customers": 2, "products": 1, "product_variants": 1, "product_variant_components": 1,
			"inventory_items": 1, "inventory_levels": 1, "locations": 2, "discounts": 1, "gift_cards": 1, "gift_card_transactions": 2, "payments_balances": 2, "payments_balance_history": 2, "payouts": 1, "balance_transactions": 1, "disputes": 1,
			"abandoned_checkouts": 1, "abandoned_checkout_lines": 2,
			"order_journeys":  2,
			"purchase_orders": 2, "purchase_order_lines": 3,
			"inventory_transfers": 1, "inventory_transfer_lines": 1, "inventory_shipment_lines": 1}
		if fmt.Sprint(counts) != fmt.Sprint(want) {
			t.Fatalf("rows = %v, want %v", counts, want)
		}
		check := func(table string, i int, wants map[string]any) {
			t.Helper()
			row := got[table][i]
			for column, want := range wants {
				if fmt.Sprint(row[column]) != fmt.Sprint(want) {
					t.Errorf("%s[%d].%s = %v, want %v", table, i, column, row[column], want)
				}
			}
			if len(row) != len(shopifyTableNamed(table).columns) {
				t.Errorf("%s's row has %d columns, want %d", table, len(row), len(shopifyTableNamed(table).columns))
			}
		}
		check("shop", 0, map[string]any{"id": "gid://shopify/Shop/1", "name": "Acme", "primary_domain": "acme.example", "iana_timezone": "America/New_York"})
		check("orders", 0, map[string]any{"id": "gid://shopify/Order/1", "legacy_id": "1", "name": "#1001", "customer_id": "gid://shopify/Customer/7",
			"total_price": "30.00", "presentment_total_price": "27.50", "tags": []any{"vip"}, "test": false, "cancelled_at": nil, "taxes_included": true})
		check("order_journeys", 0, map[string]any{"order_id": "gid://shopify/Order/1", "ready": true,
			"first_visit_utm_source": "newsletter", "first_visit_utm_campaign": "autumn", "first_visit_utm_term": nil,
			"first_visit_at": "2026-10-30T00:00:00Z", "last_visit_at": "2026-10-31T00:00:00Z", "last_visit_utm_source": "google"})
		check("order_journeys", 1, map[string]any{"ready": false, "first_visit_at": nil, "last_visit_utm_source": nil})
		check("order_lines", 0, map[string]any{"order_id": "gid://shopify/Order/1", "quantity": 2, "current_quantity": 1, "tax_total": "1.75",
			"tax_lines":            []any{map[string]any{"title": "VAT", "rate": 0.2, "amount": "1.5"}, map[string]any{"title": "City", "rate": 0.01, "amount": "0.25"}},
			"discount_allocations": []any{map[string]any{"amount": "2.00", "type": "DiscountCodeApplication", "code": "WELCOME", "title": nil}}})
		check("shipping_lines", 0, map[string]any{"order_id": "gid://shopify/Order/1", "tax_total": "1.75", "is_removed": false,
			"tax_lines": []any{map[string]any{"title": "VAT", "rate": 0.2, "amount": "1.50"}, map[string]any{"title": "City", "rate": 0.05, "amount": "0.25"}}})
		check("order_transactions", 0, map[string]any{"id": "gid://shopify/OrderTransaction/11", "order_id": "gid://shopify/Order/1",
			"legacy_id": "11", "amount": "30.00", "currency_code": "USD", "kind": "SALE", "payment_id": "pay-11", "authorization_code": "AUTH-11"})
		check("refunds", 0, map[string]any{"order_id": "gid://shopify/Order/1", "total_refunded": "10.00", "return_id": nil})
		check("fulfillments", 0, map[string]any{"order_id": "gid://shopify/Order/1", "location_id": "gid://shopify/Location/5",
			"tracking": []any{map[string]any{"company": "UPS", "number": "1Z", "url": "https://ups.example/1Z"}}})
		check("refund_lines", 0, map[string]any{"id": "gid://shopify/Sale/72", "order_id": "gid://shopify/Order/1", "refund_id": "gid://shopify/Refund/31",
			"return_id": nil, "agreement_id": "gid://shopify/SalesAgreement/62", "agreement_reason": "REFUND", "happened_at": "2026-11-03T00:00:00Z",
			"line_item_id": "gid://shopify/LineItem/21", "quantity": -1, "total_amount": "-10.00", "action_type": "RETURN"})
		check("sales", 0, map[string]any{"id": "gid://shopify/Sale/71", "order_id": "gid://shopify/Order/1", "refund_id": nil,
			"agreement_id": "gid://shopify/SalesAgreement/61", "agreement_reason": "ORDER", "happened_at": "2026-11-01T00:00:00Z",
			"line_type": "PRODUCT", "quantity": 2, "total_amount": "30.00"})
		check("sales", 1, map[string]any{"id": "gid://shopify/Sale/72", "refund_id": "gid://shopify/Refund/31",
			"happened_at": "2026-11-03T00:00:00Z", "total_amount": "-10.00"})
		// Each day's total is what was sold and given back that day.
		days := map[string]float64{}
		for _, r := range got["sales"] {
			amount, err := strconv.ParseFloat(r["total_amount"].(string), 64)
			if err != nil {
				t.Fatal(err)
			}
			days[r["happened_at"].(string)[:len(time.DateOnly)]] += amount
		}
		if want := map[string]float64{"2026-11-01": 30, "2026-11-03": -10}; !maps.Equal(days, want) {
			t.Errorf("sales by day = %v, want %v", days, want)
		}
		check("abandoned_checkouts", 0, map[string]any{"id": "gid://shopify/AbandonedCheckout/71", "completed_at": nil,
			"total_price": "24.00", "currency_code": "USD"})
		check("abandoned_checkout_lines", 0, map[string]any{"checkout_id": "gid://shopify/AbandonedCheckout/71",
			"variant_id": "gid://shopify/ProductVariant/101", "quantity": 2})
		// Neither contact details nor the recovery URL are read into the checkouts.
		for table, want := range map[string]string{
			"abandoned_checkouts":      "[completed_at created_at currency_code id name total_price updated_at]",
			"abandoned_checkout_lines": "[checkout_id id original_unit_price product_id quantity sku title variant_id variant_title]",
		} {
			if columns := fmt.Sprint(slices.Sorted(maps.Keys(got[table][0]))); columns != want {
				t.Errorf("%s's columns = %s, want %s", table, columns, want)
			}
		}
		check("purchase_orders", 0, map[string]any{"id": "gid://shopify/InventoryPurchaseOrder/801", "status": "ORDERED",
			"estimated_arrival": "2026-12-01", "location_id": "gid://shopify/Location/5", "supplier_name": nil})
		check("purchase_order_lines", 1, map[string]any{"purchase_order_id": "gid://shopify/InventoryPurchaseOrder/801",
			"inventory_item_id": "gid://shopify/InventoryItem/201", "quantity": 5, "unit_cost": nil})
		check("purchase_order_lines", 2, map[string]any{"purchase_order_id": "gid://shopify/InventoryPurchaseOrder/802", "quantity": 6})
		check("returns", 0, map[string]any{"order_id": "gid://shopify/Order/1", "name": "#1001-R1", "total_quantity": 1})
		check("return_lines", 0, map[string]any{"return_id": "gid://shopify/Return/81", "line_item_id": "gid://shopify/LineItem/21",
			"return_reason": "size-too-small", "return_reason_name": "Size too small"})
		check("customers", 0, map[string]any{"legacy_id": "7", "email": "ada@example.com", "email_marketing_state": "SUBSCRIBED",
			"number_of_orders": 3, "amount_spent": "90.00"})
		check("product_variants", 0, map[string]any{"product_id": "gid://shopify/Product/100", "inventory_item_id": "gid://shopify/InventoryItem/200",
			"unit_cost": "4.00", "price": "15.00", "requires_components": true})
		check("product_variant_components", 0, map[string]any{"id": "gid://shopify/ProductVariantComponent/103", "product_variant_id": "gid://shopify/ProductVariant/101",
			"component_variant_id": "gid://shopify/ProductVariant/102", "quantity": 2})
		check("inventory_levels", 0, map[string]any{"inventory_item_id": "gid://shopify/InventoryItem/200", "location_id": "gid://shopify/Location/5",
			"available": 7, "on_hand": 9, "committed": nil})
		check("locations", 1, map[string]any{"id": "gid://shopify/Location/6", "is_active": false, "is_fulfillment_service": true})
		check("gift_cards", 0, map[string]any{"balance": "20.00", "initial_value": "50.00", "currency_code": "USD", "enabled": true,
			"order_id": "gid://shopify/Order/2"})
		check("discounts", 0, map[string]any{"type": "DiscountCodeBasic", "title": "Welcome", "codes_count": 1, "async_usage_count": 4, "summary": nil})
		check("payouts", 0, map[string]any{"legacy_id": "401", "net": "28.83", "bank_last_digits": "6789", "charges_gross": "30.00"})
		check("balance_transactions", 0, map[string]any{"order_transaction_id": "gid://shopify/OrderTransaction/11", "order_id": "gid://shopify/Order/1",
			"payout_id": "gid://shopify/ShopifyPaymentsPayout/401", "payout_status": "PAID", "fee": "1.17"})
		check("disputes", 0, map[string]any{"order_id": "gid://shopify/Order/2", "reason": "FRAUDULENT", "amount": "12.00"})
		var started []string
		for _, op := range s.started {
			started = append(started, fmt.Sprint(op.name, " ", op.group))
		}
		slices.Sort(started)
		if want := []string{"abandoned_checkouts false", "adjustments true", "balance_transactions false", "customers false", "gift_card_transactions false", "gift_cards false", "inventory false", "inventory_shipment_lines true", "inventory_transfers false", "order_journeys false", "orders false",
			"product_variant_components false", "products false"}; !slices.Equal(started, want) {
			t.Fatalf("bulk reads = %v, want %v", started, want)
		}
	})
	t.Run("only the reads the tables asked for need", func(t *testing.T) {
		s := shopifyFullStore(t)
		got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), "order_lines", "locations")
		if err != nil {
			t.Fatal(err)
		}
		if len(got["order_lines"]) != 1 || len(got["locations"]) != 2 || len(s.started) != 1 || s.started[0].name != "orders" {
			t.Fatalf("rows = %v, bulk reads = %v", got, s.started)
		}
	})
	t.Run("a single table's Sync", func(t *testing.T) {
		s := shopifyFullStore(t)
		sink := &rowSink{}
		if _, err := shopifyTestKind(t, s).Sync(context.Background(), shopifySource(s), shopifyTableNamed("customers").table(), sink); err != nil {
			t.Fatal(err)
		}
		if len(sink.rows) != 2 {
			t.Fatalf("customers = %v", sink.rows)
		}
	})
}

func TestShopifyBulkReads(t *testing.T) {
	queryOf := func(name string) string {
		op, _ := shopifyOpOf(name)
		return op.query("", 0, func(string) bool { return true })
	}
	for _, c := range []struct {
		name  string
		set   func(s *shopifyStore)
		table string
		want  string // "" for no error
		check func(t *testing.T, s *shopifyStore, rows []map[string]any)
	}{
		{name: "a last line with no end", set: func(s *shopifyStore) { s.bulk["customers"] = strings.TrimSuffix(s.bulk["customers"], "\n") },
			want: "the file of Shopify's bulk read of the store's customers was cut short: its last line has no end; Helix will retry"},
		{name: "a file shorter than Shopify said", set: func(s *shopifyStore) { s.size["customers"] = 99999 },
			want: "of its 99999 bytes; Helix will retry"},
		{name: "fewer root objects than Shopify read", set: func(s *shopifyStore) { s.roots["customers"] = 3 },
			want: "Shopify's bulk read of the store's customers holds 2 of its 3 objects; Helix will retry"},
		{name: "a malformed line", set: func(s *shopifyStore) { s.bulk["customers"] = shopifyLines(`{"id":`) },
			want: "the file of Shopify's bulk read of the store's customers was malformed; Helix will retry"},
		{name: "no file for what it read", set: func(s *shopifyStore) { s.noURL["customers"] = true },
			want: "Shopify's bulk read of the store's customers gave no file for its 2 objects; Helix will retry"},
		{name: "none read while the store has some", set: func(s *shopifyStore) { s.bulk["customers"], s.firstNode["customers"] = "", true },
			want: "Shopify's bulk read of the store's customers found none while the store has some; Helix will retry"},
		{name: "an empty store", set: func(s *shopifyStore) { s.bulk["customers"] = "" },
			check: func(t *testing.T, _ *shopifyStore, rows []map[string]any) {
				if len(rows) != 0 {
					t.Fatalf("rows = %v", rows)
				}
			}},
		{name: "a read Shopify failed is started again", set: func(s *shopifyStore) { s.ends["customers"] = []string{"FAILED:INTERNAL_SERVER_ERROR"} },
			check: func(t *testing.T, s *shopifyStore, rows []map[string]any) {
				if len(rows) != 2 || len(s.started) != 2 {
					t.Fatalf("rows = %d, reads = %d", len(rows), len(s.started))
				}
			}},
		{name: "a read Shopify fails each time", set: func(s *shopifyStore) { s.ends["customers"] = []string{"CANCELED", "EXPIRED", "FAILED:TIMEOUT"} },
			want: "Shopify's bulk read of the store's customers failed (TIMEOUT); Helix will retry"},
		{name: "a read Shopify denies", set: func(s *shopifyStore) { s.ends["customers"] = []string{"FAILED:ACCESS_DENIED"} },
			want: "Shopify refused the app the bulk read of the store's customers: check the app's access scopes and its protected customer data access"},
		{name: "a slot frees up", set: func(s *shopifyStore) { s.busy = 3 },
			check: func(t *testing.T, s *shopifyStore, rows []map[string]any) {
				if len(rows) != 2 {
					t.Fatalf("rows = %d", len(rows))
				}
			}},
		{name: "no slot frees up", set: func(s *shopifyStore) { s.busy = shopifyBusyTries },
			want: "the app runs as many bulk reads of the store as Shopify allows; Helix will retry"},
		{name: "a query Shopify refuses", set: func(s *shopifyStore) { s.refuseRun = "Invalid bulk query: no connection" },
			want: "Shopify refused the bulk read of the store's customers: Invalid bulk query: no connection"},
		{name: "an earlier attempt's read is taken up", set: func(s *shopifyStore) {
			s.running = []shopifyFakeOp{{id: "gid://shopify/BulkOperation/77", name: "customers", query: queryOf("customers")}}
		}, check: func(t *testing.T, s *shopifyStore, rows []map[string]any) {
			if len(rows) != 2 || slices.ContainsFunc(s.queries, func(q string) bool { return strings.HasPrefix(q, "mutation Run") }) {
				t.Fatalf("rows = %d, queries = %v", len(rows), s.queries)
			}
		}},
		{name: "a start Shopify answers with a server error is taken up, not started twice", set: func(s *shopifyStore) { s.unsure = 1 },
			check: func(t *testing.T, s *shopifyStore, rows []map[string]any) {
				starts := 0
				for _, q := range s.queries {
					if strings.HasPrefix(q, "mutation Run") {
						starts++
					}
				}
				if len(rows) != 2 || starts != 1 || len(s.started) != 1 {
					t.Fatalf("rows = %d, starts = %d, reads = %d", len(rows), starts, len(s.started))
				}
			}},
		{name: "a download cut off resumes", set: func(s *shopifyStore) { s.cut["customers"] = true },
			check: func(t *testing.T, s *shopifyStore, rows []map[string]any) {
				first := strings.IndexByte(s.bulk["customers"], '\n') + 1
				if len(rows) != 2 || !slices.Equal(s.downloads, []string{"", fmt.Sprintf("bytes=%d-", first)}) {
					t.Fatalf("rows = %d, downloads = %q", len(rows), s.downloads)
				}
			}},
		{name: "a file at another scheme", set: func(s *shopifyStore) { s.fileScheme = "ftp" },
			want: "Shopify's bulk read of the store's customers gave a file at an address Helix doesn't read; Helix will retry"},
		{name: "a file the storage refuses", set: func(s *shopifyStore) { s.fileStatus = 403 },
			want: "the file of Shopify's bulk read of the store's customers was refused (HTTP 403); Helix will retry"},
		{name: "a read Shopify loses", set: func(s *shopifyStore) { s.lost = true },
			want: "Shopify lost the bulk read of the store's customers; Helix will retry"},
		{name: "an object of no table", set: func(s *shopifyStore) { s.bulk["customers"] = shopifyLines(`{"__typename":"Draft","id":"x"}`) },
			want: `Shopify's read of the store's customers held a "Draft", which Helix doesn't read`},
		{name: "adjustments out of order", table: "refund_lines", set: func(s *shopifyStore) {
			s.bulk["adjustments"] = shopifyLines(`{"__typename":"Order","id":"gid://shopify/Order/1"}`,
				`{"__typename":"ProductSale","id":"gid://shopify/Sale/72","__parentId":"gid://shopify/SalesAgreement/62"}`)
		}, want: "Shopify's bulk read of the store's order adjustments came out of order; Helix will retry"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := shopifyFullStore(t)
			k := shopifyTestKind(t, s)
			c.set(s)
			table := cmp.Or(c.table, "customers")
			got, err := shopifySync(t, k, shopifySource(s), table)
			if c.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				c.check(t, s, got[table])
				return
			}
			if msg := refusedMessage(t, err); !strings.Contains(msg, c.want) {
				t.Fatalf("message = %q, want %q", msg, c.want)
			}
			if strings.Contains(err.Error(), "fake-signature") || strings.Contains(err.Error(), s.url) {
				t.Fatalf("the error names the file's address: %v", err)
			}
		})
	}
}

// arriving is a rowSink that calls on before each row.
type arriving struct {
	*rowSink
	on func()
}

func (a arriving) Write(row map[string]any) error {
	a.on()
	return a.rowSink.Write(row)
}

// A bulk read says it waits only while Shopify prepares every read left, so
// one that is ready first never hides that the rest are not.
func TestShopifyBulkWait(t *testing.T) {
	read := func(t *testing.T, s *shopifyStore) ([]bool, error) {
		t.Helper()
		k := shopifyTestKind(t, s)
		var waits []bool
		ctx := WithReportWait(context.Background(), func(waiting bool) {
			waits = append(waits, waiting)
		})
		var tables []Table
		rows := map[string]RowWriter{}
		for _, name := range []string{"customers", "products"} {
			tables = append(tables, shopifyTableNamed(name).table())
			rows[name] = arriving{rowSink: &rowSink{}, on: func() {
				if len(waits) == 0 || waits[len(waits)-1] {
					t.Errorf("a row arrived while it waited: %v", waits)
				}
			}}
		}
		_, err := k.SyncPass(ctx, shopifySource(s), tables, rows, noDocuments{})
		return waits, err
	}
	t.Run("until each read's rows arrive", func(t *testing.T) {
		if waits, err := read(t, shopifyFullStore(t)); err != nil || !slices.Equal(waits, []bool{true, false, true, false}) {
			t.Fatalf("err = %v, waits = %v", err, waits)
		}
	})
	t.Run("until a read fails", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.ends["customers"], s.ends["products"] = []string{"FAILED:ACCESS_DENIED"}, []string{"FAILED:ACCESS_DENIED"}
		if waits, err := read(t, s); err == nil || !slices.Equal(waits, []bool{true, false}) {
			t.Fatalf("err = %v, waits = %v", err, waits)
		}
	})
	t.Run("until it is cancelled", func(t *testing.T) {
		s := shopifyFullStore(t)
		k := shopifyTestKind(t, s)
		shopifyPollFast, shopifyPollSlow = time.Hour, time.Hour // Shopify never finishes; restored with the kind's
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var waits []bool
		ctx = WithReportWait(ctx, func(waiting bool) {
			waits = append(waits, waiting)
			cancel()
		})
		_, err := k.SyncPass(ctx, shopifySource(s), []Table{shopifyTableNamed("customers").table()},
			map[string]RowWriter{"customers": &rowSink{}}, noDocuments{})
		if !errors.Is(err, context.Canceled) || !slices.Equal(waits, []bool{true, false}) {
			t.Fatalf("err = %v, waits = %v", err, waits)
		}
	})
}

// shopifyChanges is a ChangeWriter that logs what a change read writes.
type shopifyChanges struct {
	noDocuments
	log    []string
	rows   map[string][]map[string]any
	resets map[string]string
}

func (c *shopifyChanges) Upsert(table string, row map[string]any) error {
	c.log = append(c.log, fmt.Sprint("upsert ", table, " ", row["id"]))
	if c.rows == nil {
		c.rows = map[string][]map[string]any{}
	}
	c.rows[table] = append(c.rows[table], row)
	return nil
}

func (c *shopifyChanges) UpsertJSON(table string, row []byte) error {
	var m map[string]any
	if err := json.Unmarshal(row, &m); err != nil {
		return err
	}
	return c.Upsert(table, m)
}

func (c *shopifyChanges) Delete(table string, key map[string]any) error {
	c.log = append(c.log, fmt.Sprint("delete ", table, " ", key["id"]))
	return nil
}

func (c *shopifyChanges) DeleteWhere(table, column string, value any) error {
	c.log = append(c.log, fmt.Sprintf("cascade %s %s=%v", table, column, value))
	return nil
}

func (c *shopifyChanges) Reset(table, reason string) {
	if c.resets == nil {
		c.resets = map[string]string{}
	}
	c.resets[table] = reason
}

// shopifyChangedStore is a full store whose orders, customers, products
// and balance transactions changed, and which deleted a product, an order
// and a customer.
func shopifyChangedStore(t *testing.T) *shopifyStore {
	s := shopifyFullStore(t)
	s.changed["orders"] = shopifyLines(`{"__typename":"Order","id":"gid://shopify/Order/1","name":"#1001","fulfillments":[{"id":"gid://shopify/Fulfillment/41"}]}`,
		`{"__typename":"LineItem","id":"gid://shopify/LineItem/21","__parentId":"gid://shopify/Order/1"}`)
	s.changed["order_journeys"] = shopifyLines(`{"__typename":"Order","id":"gid://shopify/Order/1","customerJourneySummary":{"ready":true}}`)
	s.changed["customers"] = shopifyLines(`{"__typename":"Customer","id":"gid://shopify/Customer/7"}`)
	s.changed["products"] = shopifyLines(`{"__typename":"Product","id":"gid://shopify/Product/100"}`,
		`{"__typename":"ProductVariant","id":"gid://shopify/ProductVariant/101","__parentId":"gid://shopify/Product/100"}`)
	s.changed["balance_transactions"] = s.bulk["balance_transactions"]
	s.events = []string{"PRODUCT gid://shopify/Product/99", "COLLECTION gid://shopify/Collection/1", "ORDER gid://shopify/Order/3",
		"CUSTOMER gid://shopify/Customer/9"}
	return s
}

// shopifyTablesOf are the tables of names, as a change read is given them.
func shopifyTablesOf(names ...string) []Table {
	var tables []Table
	for _, name := range names {
		tables = append(tables, shopifyTableNamed(name).table())
	}
	return tables
}

func TestShopifyChanges(t *testing.T) {
	ctx := context.Background()
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	cursorOf := func(shop string, at time.Time, names ...string) json.RawMessage {
		c := shopifyCursor{Shop: shop, Tables: map[string]time.Time{}, AllOrders: true}
		for _, name := range names {
			c.Tables[name] = at
		}
		raw, _ := json.Marshal(c)
		return raw
	}
	all := shopifyAllTables()
	t.Run("capture", func(t *testing.T) {
		k := newShopifyKind(DefaultEndpoints().Shopify, Guard{})
		for _, table := range all {
			want := CaptureFull
			if slices.Contains([]string{"orders", "order_journeys", "order_lines", "shipping_lines", "order_transactions", "refunds", "fulfillments",
				"fulfillment_lines", "refund_lines", "refund_restock_items", "sales", "returns", "return_lines", "customers", "products", "product_variants", "payouts",
				"balance_transactions"}, table) {
				want = CaptureCursor
			}
			if got := k.Capture(Source{}, table); got != want {
				t.Errorf("%s is captured by %s, want %s", table, got, want)
			}
		}
	})
	t.Run("start", func(t *testing.T) {
		s := shopifyFullStore(t)
		start, err := shopifyTestKind(t, s).Start(ctx, shopifySource(s), shopifyTablesOf("orders", "shop"))
		if err != nil {
			t.Fatal(err)
		}
		var c shopifyCursor
		if err := json.Unmarshal(start.Cursor, &c); err != nil || c.Shop != "gid://shopify/Shop/1" ||
			!slices.Equal(slices.Sorted(maps.Keys(c.Tables)), []string{"fulfillment_lines", "orders", "refund_restock_items", "shop"}) {
			t.Fatalf("cursor = %s, %v", start.Cursor, err)
		}
		if age := time.Since(c.Tables["orders"]); age < shopifyOverlap || age > shopifyOverlap+time.Minute {
			t.Fatalf("the cursor is %s old", age)
		}
	})
	// An attempt may take up a bulk read an earlier one started, whose rows
	// are as old as it: the next change read begins before it.
	t.Run("a bulk read still underway holds the cursor back", func(t *testing.T) {
		began := time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Second)
		op, _ := shopifyOpOf("customers")
		s := shopifyChangedStore(t)
		s.running = []shopifyFakeOp{{id: "gid://shopify/BulkOperation/78", name: "products", query: "{ products }"},
			{id: "gid://shopify/BulkOperation/77", name: "customers", query: op.query("", 0, func(string) bool { return true }), created: began}}
		k, src := shopifyTestKind(t, s), shopifySource(s)
		start, err := k.Start(ctx, src, shopifyTablesOf("customers"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := shopifySync(t, k, src, "customers")
		if err != nil || len(got["customers"]) != 2 || slices.ContainsFunc(s.queries, func(q string) bool { return strings.HasPrefix(q, "mutation Run") }) {
			t.Fatalf("customers = %v, %v: the read underway wasn't taken up", got["customers"], err)
		}
		// A change read's cursor covers the tables it resets, read in full after it.
		next, err := k.Changes(ctx, src, shopifyTablesOf("customers"), cursorOf("gid://shopify/Shop/1", at, "customers"), &shopifyChanges{})
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range []json.RawMessage{start.Cursor, next} {
			var c shopifyCursor
			if err := json.Unmarshal(raw, &c); err != nil || !c.Tables["customers"].Equal(began.Add(-shopifyOverlap)) {
				t.Errorf("cursor = %s, %v, want customers at %s", raw, err, began.Add(-shopifyOverlap))
			}
		}
	})
	// Sales join the cursor before a full read has stored them, and only
	// where the settings ask for them.
	t.Run("sales in the cursor", func(t *testing.T) {
		s := shopifyChangedStore(t)
		k, src := shopifyTestKind(t, s), shopifySalesSource(s)
		start, err := k.Start(ctx, src, shopifyTablesOf("orders"))
		if err != nil {
			t.Fatal(err)
		}
		next, err := k.Changes(ctx, src, shopifyTablesOf("orders"), cursorOf("gid://shopify/Shop/1", at, "orders"), &shopifyChanges{})
		if err != nil {
			t.Fatal(err)
		}
		without, err := k.Changes(ctx, shopifySource(s), shopifyTablesOf("orders"), cursorOf("gid://shopify/Shop/1", at, "orders"), &shopifyChanges{})
		if err != nil {
			t.Fatal(err)
		}
		for _, cursor := range []struct {
			raw  json.RawMessage
			want []string
		}{{start.Cursor, []string{"fulfillment_lines", "orders", "refund_restock_items", "sales"}}, {next, []string{"fulfillment_lines", "orders", "refund_restock_items", "sales"}},
			{without, []string{"fulfillment_lines", "orders", "refund_restock_items"}}} {
			var c shopifyCursor
			if err := json.Unmarshal(cursor.raw, &c); err != nil || !slices.Equal(slices.Sorted(maps.Keys(c.Tables)), cursor.want) {
				t.Errorf("cursor = %s, %v, want tables %v", cursor.raw, err, cursor.want)
			}
		}
	})
	// The lines alone are reset, and their time stays so the next change read
	// takes in what this one missed, unless their own full read is due by then.
	t.Run("lines that can't be read", func(t *testing.T) {
		for _, age := range []time.Duration{time.Hour, 25 * time.Hour} {
			s := shopifyChangedStore(t)
			s.fulfillmentLines = map[string][]string{"gid://shopify/Fulfillment/41": {`{"nodes":1}`}}
			w, from := &shopifyChanges{}, time.Now().Add(-age).UTC().Truncate(time.Second)
			next, err := shopifyTestKind(t, s).Changes(ctx, shopifySource(s), shopifyTablesOf("orders", "fulfillments", "fulfillment_lines"),
				cursorOf("gid://shopify/Shop/1", from, "orders", "fulfillments", "fulfillment_lines"), w)
			if err != nil {
				t.Fatal(err)
			}
			var c shopifyCursor
			if err := json.Unmarshal(next, &c); err != nil {
				t.Fatal(err)
			}
			if len(w.resets) != 1 || w.resets["fulfillment_lines"] == "" || len(w.rows["orders"]) != 1 || len(w.rows["fulfillments"]) != 1 {
				t.Fatalf("resets = %v, rows = %v", w.resets, w.rows)
			}
			if lines := c.Tables["fulfillment_lines"]; !c.Tables["orders"].After(from) || lines.Equal(from) != (age < 24*time.Hour) {
				t.Fatalf("from %s, the cursor is %s", from, next)
			}
		}
	})
	t.Run("deletes, then what changed", func(t *testing.T) {
		s := shopifyChangedStore(t)
		w := &shopifyChanges{}
		next, err := shopifyTestKind(t, s).Changes(ctx, shopifySource(s), shopifyTablesOf(all...), cursorOf("gid://shopify/Shop/1", at, all...), w)
		if err != nil {
			t.Fatal(err)
		}
		// A deleted order's rows of every order table go with it.
		deletes := []string{"delete products gid://shopify/Product/99", "cascade product_variants product_id=gid://shopify/Product/99",
			"delete orders gid://shopify/Order/3", "cascade order_journeys order_id=gid://shopify/Order/3", "cascade order_lines order_id=gid://shopify/Order/3",
			"cascade shipping_lines order_id=gid://shopify/Order/3", "cascade order_transactions order_id=gid://shopify/Order/3",
			"cascade refunds order_id=gid://shopify/Order/3", "cascade fulfillments order_id=gid://shopify/Order/3",
			"cascade fulfillment_lines order_id=gid://shopify/Order/3", "cascade refund_restock_items order_id=gid://shopify/Order/3",
			"cascade refund_lines order_id=gid://shopify/Order/3", "cascade sales order_id=gid://shopify/Order/3", "cascade returns order_id=gid://shopify/Order/3",
			"delete customers gid://shopify/Customer/9"}
		if len(w.log) < len(deletes) || !slices.Equal(w.log[:len(deletes)], deletes) {
			t.Fatalf("log = %q", w.log)
		}
		upserts := slices.Sorted(slices.Values(w.log[len(deletes):]))
		if want := []string{
			"cascade fulfillment_lines order_id=gid://shopify/Order/1",
			"cascade fulfillments order_id=gid://shopify/Order/1", "cascade order_lines order_id=gid://shopify/Order/1",
			"cascade order_transactions order_id=gid://shopify/Order/1", "cascade product_variants product_id=gid://shopify/Product/100",
			"cascade refund_restock_items order_id=gid://shopify/Order/1", "cascade refunds order_id=gid://shopify/Order/1", "cascade shipping_lines order_id=gid://shopify/Order/1",
			"upsert balance_transactions gid://shopify/ShopifyPaymentsBalanceTransaction/301",
			"upsert customers gid://shopify/Customer/7",
			"upsert fulfillment_lines gid://shopify/FulfillmentLineItem/45", "upsert fulfillments gid://shopify/Fulfillment/41", "upsert order_journeys gid://shopify/Order/1", "upsert order_lines gid://shopify/LineItem/21", "upsert orders gid://shopify/Order/1",
			"upsert payouts gid://shopify/ShopifyPaymentsPayout/401", "upsert product_variants gid://shopify/ProductVariant/101",
			"upsert products gid://shopify/Product/100"}; !slices.Equal(upserts, want) {
			t.Fatalf("upserts = %q, want %q", upserts, want)
		}
		// A changed order's or product's stored rows go before it comes back with those it has now.
		for _, pair := range [][2]string{{"cascade order_lines order_id=gid://shopify/Order/1", "upsert order_lines gid://shopify/LineItem/21"},
			{"cascade product_variants product_id=gid://shopify/Product/100", "upsert product_variants gid://shopify/ProductVariant/101"},
			{"cascade fulfillment_lines order_id=gid://shopify/Order/1", "upsert fulfillment_lines gid://shopify/FulfillmentLineItem/45"}} {
			if slices.Index(w.log, pair[0]) > slices.Index(w.log, pair[1]) {
				t.Fatalf("log = %q: %s after %s", w.log, pair[0], pair[1])
			}
		}
		if got := slices.Sorted(func(yield func(string) bool) {
			for table, reason := range w.resets {
				if !yield(table + ": " + reason) {
					return
				}
			}
		}); !slices.Equal(got, []string{"abandoned_checkout_lines: the table is read in full",
			"abandoned_checkouts: the table is read in full", "discounts: the table is read in full", "disputes: the table is read in full", "gift_card_transactions: the table is read in full", "gift_cards: the table is read in full",
			"inventory_items: the table is read in full", "inventory_levels: the table is read in full", "inventory_shipment_lines: the table is read in full",
			"inventory_transfer_lines: the table is read in full", "inventory_transfers: the table is read in full",
			"locations: the table is read in full", "payments_balance_history: the table is read in full", "payments_balances: the table is read in full",
			"product_variant_components: the table is read in full",
			"purchase_order_lines: the table is read in full", "purchase_orders: the table is read in full", "shop: the table is read in full"}) {
			t.Fatalf("resets = %q", got)
		}
		day := at.Add(-14 * time.Hour).Format(time.DateOnly)
		month := at.Add(-shopifyRecent).Format(time.RFC3339)
		stamp := at.Format(time.RFC3339)
		if got, want := slices.Sorted(slices.Values(s.filters)), []string{
			"adjustments updated_at:>='" + stamp + "'", "balance_transactions processed_at:>='" + month + "'",
			"customers updated_at:>='" + day + "'", "events action:'destroy' AND created_at:>='" + stamp + "'",
			"order_journeys updated_at:>='" + at.Add(-48*time.Hour).Format(time.RFC3339) + "'", "orders updated_at:>='" + stamp + "'", "payouts issued_at:>='" + month + "'", "products updated_at:>='" + stamp + "'",
		}; !slices.Equal(got, want) {
			t.Fatalf("filters = %q, want %q", got, want)
		}
		var c shopifyCursor
		if err := json.Unmarshal(next, &c); err != nil || c.Shop != "gid://shopify/Shop/1" || len(c.Tables) != len(all) ||
			!c.Tables["orders"].After(at) {
			t.Fatalf("next cursor = %s", next)
		}
	})
	t.Run("a table with no cursor yet is reset", func(t *testing.T) {
		s := shopifyChangedStore(t)
		w := &shopifyChanges{}
		_, err := shopifyTestKind(t, s).Changes(ctx, shopifySource(s), shopifyTablesOf("orders", "order_lines"),
			cursorOf("gid://shopify/Shop/1", at, "order_lines"), w)
		if err != nil {
			t.Fatal(err)
		}
		if w.resets["orders"] != "the table has no change cursor yet" || len(w.resets) != 1 ||
			!slices.Equal(w.log, []string{"upsert order_lines gid://shopify/LineItem/21"}) {
			t.Fatalf("resets = %v, log = %q", w.resets, w.log)
		}
	})
	t.Run("only tables read in full", func(t *testing.T) {
		s := shopifyChangedStore(t)
		w := &shopifyChanges{}
		if _, err := shopifyTestKind(t, s).Changes(ctx, shopifySource(s), shopifyTablesOf("shop", "locations"),
			cursorOf("gid://shopify/Shop/1", at, "shop", "locations"), w); err != nil {
			t.Fatal(err)
		}
		if len(w.resets) != 2 || len(w.log) != 0 || len(s.filters) != 0 {
			t.Fatalf("resets = %v, log = %q, filters = %q", w.resets, w.log, s.filters)
		}
	})
	t.Run("expired cursors", func(t *testing.T) {
		for name, cursor := range map[string]json.RawMessage{
			"another store": cursorOf("gid://shopify/Shop/2", at, "orders"),
			"unreadable":    json.RawMessage(`[]`),
			"a year old":    cursorOf("gid://shopify/Shop/1", time.Now().Add(-shopifyEventsKept-time.Hour), "orders"),
		} {
			s := shopifyChangedStore(t)
			_, err := shopifyTestKind(t, s).Changes(ctx, shopifySource(s), shopifyTablesOf("orders"), cursor, &shopifyChanges{})
			if !errors.Is(err, ErrCursorExpired) {
				t.Errorf("%s: error = %v, want ErrCursorExpired", name, err)
			}
		}
	})
	t.Run("too many changes reset their tables", func(t *testing.T) {
		saved := shopifyChangedCap
		shopifyChangedCap = 1
		t.Cleanup(func() { shopifyChangedCap = saved })
		s := shopifyChangedStore(t)
		w := &shopifyChanges{}
		if _, err := shopifyTestKind(t, s).Changes(ctx, shopifySource(s), shopifyTablesOf("orders", "order_lines", "customers"),
			cursorOf("gid://shopify/Shop/1", at, "orders", "order_lines", "customers"), w); err != nil {
			t.Fatal(err)
		}
		if w.resets["orders"] != "more than 1 of the store's orders changed since the last sync" || w.resets["order_lines"] == "" ||
			len(w.resets) != 2 {
			t.Fatalf("resets = %v", w.resets)
		}
		if slices.ContainsFunc(w.log, func(l string) bool { return strings.HasPrefix(l, "upsert order") }) ||
			!slices.Contains(w.log, "upsert customers gid://shopify/Customer/7") {
			t.Fatalf("log = %q", w.log)
		}
	})
	t.Run("too many deletes of a table reset it and the tables its read fills, alone", func(t *testing.T) {
		saved := shopifyDeletesCap
		shopifyDeletesCap = 1
		t.Cleanup(func() { shopifyDeletesCap = saved })
		s := shopifyChangedStore(t)
		s.events = append(s.events, "PRODUCT gid://shopify/Product/98")
		w := &shopifyChanges{}
		if _, err := shopifyTestKind(t, s).Changes(ctx, shopifySource(s), shopifyTablesOf("products", "product_variants", "orders", "payouts"),
			cursorOf("gid://shopify/Shop/1", at, "products", "product_variants", "orders", "payouts"), w); err != nil {
			t.Fatal(err)
		}
		if len(w.resets) != 2 || w.resets["products"] != "more than 1 of the store's products were deleted since the last sync" ||
			w.resets["product_variants"] == "" {
			t.Fatalf("resets = %v", w.resets)
		}
		if !slices.Contains(w.log, "delete orders gid://shopify/Order/3") || slices.ContainsFunc(w.log, func(l string) bool { return strings.Contains(l, "Product/") }) ||
			!slices.Contains(w.log, "upsert payouts gid://shopify/ShopifyPaymentsPayout/401") {
			t.Fatalf("log = %q (the order's one delete stays; the products are read in full)", w.log)
		}
	})
	t.Run("an app that may not read events", func(t *testing.T) {
		s := shopifyChangedStore(t)
		s.eventsDenied = true
		w := &shopifyChanges{}
		if _, err := shopifyTestKind(t, s).Changes(ctx, shopifySource(s), shopifyTablesOf("products"),
			cursorOf("gid://shopify/Shop/1", at, "products"), w); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(w.log, []string{"upsert products gid://shopify/Product/100"}) {
			t.Fatalf("log = %q", w.log)
		}
	})
	t.Run("a failed read fails the change read", func(t *testing.T) {
		s := shopifyChangedStore(t)
		s.ends["orders"] = []string{"FAILED:ACCESS_DENIED"}
		_, err := shopifyTestKind(t, s).Changes(ctx, shopifySource(s), shopifyTablesOf("orders"),
			cursorOf("gid://shopify/Shop/1", at, "orders"), &shopifyChanges{})
		if msg := refusedMessage(t, err); !strings.Contains(msg, "refused the app the bulk read of the store's orders") {
			t.Fatalf("message = %q", msg)
		}
	})
}

// TestShopifyAuthorizationCode reads each order transaction's gateway
// authorization reference beside its payment id, in a full read and in a
// change read, and null where the gateway gave none.
func TestShopifyAuthorizationCode(t *testing.T) {
	ctx := context.Background()
	order := `{"__typename":"Order","id":"gid://shopify/Order/1","name":"#1001","updatedAt":"2026-12-01T00:00:00Z","transactions":[` +
		`{"id":"gid://shopify/OrderTransaction/11","kind":"CAPTURE","status":"SUCCESS","gateway":"shopify_payments","test":false,` +
		`"paymentId":"pay-a","authorizationCode":"AUTH-A"},` +
		`{"id":"gid://shopify/OrderTransaction/12","kind":"CAPTURE","status":"SUCCESS","gateway":"paypal","test":false,` +
		`"paymentId":"pay-b","authorizationCode":"AUTH-B"},` +
		`{"id":"gid://shopify/OrderTransaction/13","kind":"CAPTURE","status":"SUCCESS","gateway":"bogus","test":true,` +
		`"paymentId":"pay-c","authorizationCode":"53433"},` +
		`{"id":"gid://shopify/OrderTransaction/14","kind":"SALE","status":"SUCCESS","gateway":"manual","test":false,` +
		`"paymentId":null,"authorizationCode":null}],"refunds":[],"fulfillments":[]}`
	want := map[string][5]any{
		"gid://shopify/OrderTransaction/11": {"pay-a", "AUTH-A", "CAPTURE", "shopify_payments", false},
		"gid://shopify/OrderTransaction/12": {"pay-b", "AUTH-B", "CAPTURE", "paypal", false},
		"gid://shopify/OrderTransaction/13": {"pay-c", "53433", "CAPTURE", "bogus", true},
		"gid://shopify/OrderTransaction/14": {nil, nil, "SALE", "manual", false},
	}
	check := func(t *testing.T, rows []map[string]any) {
		t.Helper()
		if len(rows) != len(want) {
			t.Fatalf("transactions = %v", rows)
		}
		for _, row := range rows {
			w, ok := want[fmt.Sprint(row["id"])]
			got := [5]any{row["payment_id"], row["authorization_code"], row["kind"], row["gateway"], row["test"]}
			if !ok || got != w || row["order_id"] != "gid://shopify/Order/1" || row["status"] != "SUCCESS" {
				t.Errorf("transaction %v: got %v, want %v", row["id"], row, w)
			}
		}
	}
	selects := func(t *testing.T, s *shopifyStore) {
		t.Helper()
		if len(s.started) == 0 || !strings.Contains(s.started[0].query, "authorizationCode") {
			t.Fatalf("bulk reads = %v: none selects authorizationCode", s.started)
		}
	}
	t.Run("a full read", func(t *testing.T) {
		s := newShopifyStore(t)
		s.bulk["orders"] = shopifyLines(order)
		got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), "order_transactions")
		if err != nil {
			t.Fatal(err)
		}
		check(t, got["order_transactions"])
		selects(t, s)
	})
	t.Run("a change read", func(t *testing.T) {
		s := newShopifyStore(t)
		s.changed["orders"] = shopifyLines(order)
		w := &shopifyChanges{}
		c, _ := json.Marshal(shopifyCursor{Shop: "gid://shopify/Shop/1", AllOrders: true,
			Tables: map[string]time.Time{"order_transactions": time.Now().Add(-time.Hour).UTC().Truncate(time.Second)}})
		if _, err := shopifyTestKind(t, s).Changes(ctx, shopifySource(s), shopifyTablesOf("order_transactions"), c, w); err != nil {
			t.Fatal(err)
		}
		check(t, w.rows["order_transactions"])
		selects(t, s)
	})
}

// shopifyOldOrder adds an order created more than 60 days ago to s's
// orders and adjustments, with a line, a shipping line, a transaction, a
// refund to the line and a return: Shopify shows it only to an app with
// read_all_orders.
func shopifyOldOrder(s *shopifyStore) {
	s.old["gid://shopify/Order/9"] = true
	s.bulk["orders"] += shopifyLines(
		`{"__typename":"Order","id":"gid://shopify/Order/9","name":"#0901","createdAt":"2025-01-01T00:00:00Z",`+
			`"transactions":[{"id":"gid://shopify/OrderTransaction/91","kind":"SALE"}],"refunds":[],"fulfillments":[]}`,
		`{"__typename":"LineItem","id":"gid://shopify/LineItem/92","__parentId":"gid://shopify/Order/9"}`,
		`{"__typename":"ShippingLine","id":"gid://shopify/ShippingLine/93","taxLines":[],"__parentId":"gid://shopify/Order/9"}`)
	s.bulk["adjustments"] += shopifyLines(
		`{"__typename":"Order","id":"gid://shopify/Order/9"}`,
		`{"__typename":"RefundAgreement","id":"gid://shopify/SalesAgreement/94","reason":"REFUND","refund":{"id":"gid://shopify/Refund/95"},`+
			`"__parentId":"gid://shopify/Order/9"}`,
		`{"__typename":"ProductSale","id":"gid://shopify/Sale/96","lineItem":{"id":"gid://shopify/LineItem/92"},"__parentId":"gid://shopify/SalesAgreement/94"}`,
		`{"__typename":"Return","id":"gid://shopify/Return/97","__parentId":"gid://shopify/Order/9"}`,
		`{"__typename":"ReturnLineItem","id":"gid://shopify/ReturnLineItem/98","__parentId":"gid://shopify/Return/97"}`)
}

// TestShopifyRecentOrders covers an app without read_all_orders, which
// Shopify gives only the orders of the last 60 days: the order tables are
// read, a test warns, a full read keeps the stored rows it leaves out, and
// the change cursor says so until the scope is granted, when the next
// change read reads the order tables in full.
func TestShopifyRecentOrders(t *testing.T) {
	ctx := context.Background()
	recent := func(s *shopifyStore) *shopifyStore {
		s.scopes = slices.DeleteFunc(slices.Clone(shopifyAllScopes), func(scope string) bool { return scope == "read_all_orders" })
		return s
	}
	t.Run("a test reads the order tables and warns", func(t *testing.T) {
		s := recent(shopifyFullStore(t))
		d, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(unavailableNames(d), shopifyReportTables()) || !slices.Contains(tableNames(d), "refund_lines") || !slices.Equal(d.Warnings, []string{shopifyRecentOrders}) {
			t.Fatalf("tables = %v, unavailable = %v, warnings = %q", tableNames(d), d.Unavailable, d.Warnings)
		}
	})
	t.Run("both warnings", func(t *testing.T) {
		s := recent(shopifyFullStore(t)).clientCredentials()
		s.customer = `{"id":"gid://shopify/Customer/7","numberOfOrders":"3"}`
		d, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s))
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Warnings) != 2 || d.Warnings[0] != shopifyRecentOrders || !strings.Contains(d.Warnings[1], "until it is approved") {
			t.Fatalf("warnings = %q", d.Warnings)
		}
	})
	t.Run("no warning when the orders can't be read anyway", func(t *testing.T) {
		for name, set := range map[string]func(*shopifyStore){
			"no read_orders": func(s *shopifyStore) {
				s.scopes = slices.DeleteFunc(s.scopes, func(scope string) bool { return scope == "read_orders" })
			},
			"not approved": func(s *shopifyStore) { s.notApproved["orders"] = true },
		} {
			s := recent(shopifyFullStore(t))
			set(s)
			d, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s))
			if err != nil {
				t.Fatal(err)
			}
			if d.Warnings != nil {
				t.Errorf("%s: warnings = %q", name, d.Warnings)
			}
		}
	})
	t.Run("a full read keeps what it leaves out, of the order tables and the balance history only", func(t *testing.T) {
		s := recent(shopifyFullStore(t))
		shopifyOldOrder(s)
		k := shopifyTestKind(t, s)
		sinks := map[string]*rowSink{}
		rows := map[string]RowWriter{}
		for _, name := range shopifyAllTables() {
			sinks[name] = &rowSink{}
			rows[name] = sinks[name]
		}
		if _, err := k.SyncPass(ctx, shopifySource(s), shopifyTablesOf(shopifyAllTables()...), rows, noDocuments{}); err != nil {
			t.Fatal(err)
		}
		for name, sink := range sinks {
			if want := slices.Contains(shopifyOrderTables, name) || name == "payments_balance_history"; sink.unwritten != want {
				t.Errorf("%s keeps its unwritten rows: %v, want %v", name, sink.unwritten, want)
			}
			// Kept are the orders past Shopify's window, and their rows only.
			want := map[string]string{"orders": "before " + time.Now().UTC().Add(-shopifyOrdersWindow).Format(time.DateOnly) + " created_at,processed_at",
				"return_lines": "of return_id", "payments_balance_history": "before day of shop_id"}[name]
			if want == "" && slices.Contains(shopifyOrderTables, name) {
				want = "of order_id"
			}
			if sink.window != want {
				t.Errorf("%s keeps %q, want %q", name, sink.window, want)
			}
			for _, row := range sink.rows {
				if id := fmt.Sprint(row["id"]); slices.Contains([]string{"gid://shopify/Order/9", "gid://shopify/LineItem/92",
					"gid://shopify/ShippingLine/93", "gid://shopify/OrderTransaction/91", "gid://shopify/Sale/96", "gid://shopify/Return/97",
					"gid://shopify/ReturnLineItem/98"}, id) {
					t.Errorf("%s holds %s, which Shopify shows only with read_all_orders", name, id)
				}
			}
		}
		if len(sinks["orders"].rows) != 2 || len(sinks["order_lines"].rows) != 1 || len(sinks["return_lines"].rows) != 1 {
			t.Fatalf("orders = %v, lines = %v, return lines = %v", sinks["orders"].rows, sinks["order_lines"].rows, sinks["return_lines"].rows)
		}
	})
	t.Run("with read_all_orders a full read holds every order and keeps nothing", func(t *testing.T) {
		s := shopifyFullStore(t)
		shopifyOldOrder(s)
		sink, lines, refunds := &rowSink{}, &rowSink{}, &rowSink{}
		_, err := shopifyTestKind(t, s).SyncPass(ctx, shopifySource(s), shopifyTablesOf("orders", "order_lines", "refund_lines"),
			map[string]RowWriter{"orders": sink, "order_lines": lines, "refund_lines": refunds}, noDocuments{})
		if err != nil {
			t.Fatal(err)
		}
		if sink.unwritten || len(sink.rows) != 3 || len(lines.rows) != 2 || len(refunds.rows) != 2 {
			t.Fatalf("kept = %v, orders = %d, lines = %d, refund lines = %d", sink.unwritten, len(sink.rows), len(lines.rows), len(refunds.rows))
		}
	})
	t.Run("the cursor says whether the full read had the scope", func(t *testing.T) {
		for _, all := range []bool{true, false} {
			s := shopifyFullStore(t)
			if !all {
				recent(s)
			}
			start, err := shopifyTestKind(t, s).Start(ctx, shopifySource(s), shopifyTablesOf("orders"))
			if err != nil {
				t.Fatal(err)
			}
			var c shopifyCursor
			if err := json.Unmarshal(start.Cursor, &c); err != nil || c.AllOrders != all {
				t.Fatalf("read_all_orders %v: cursor = %s", all, start.Cursor)
			}
		}
	})
	t.Run("a change read once the scope is granted reads the order tables in full", func(t *testing.T) {
		at := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
		tables := []string{"orders", "order_lines", "refund_lines", "return_lines", "customers"}
		cursor := func(all bool) json.RawMessage {
			c := shopifyCursor{Shop: "gid://shopify/Shop/1", Tables: map[string]time.Time{}, AllOrders: all}
			for _, name := range tables {
				c.Tables[name] = at
			}
			raw, _ := json.Marshal(c)
			return raw
		}
		for _, c := range []struct {
			name             string
			was, now, resets bool
		}{
			{name: "granted since", was: false, now: true, resets: true},
			{name: "still missing", was: false, now: false},
			{name: "held all along", was: true, now: true},
			{name: "taken away", was: true, now: false},
		} {
			t.Run(c.name, func(t *testing.T) {
				s := shopifyChangedStore(t)
				if !c.now {
					recent(s)
				}
				w := &shopifyChanges{}
				next, err := shopifyTestKind(t, s).Changes(ctx, shopifySource(s), shopifyTablesOf(tables...), cursor(c.was), w)
				if err != nil {
					t.Fatal(err)
				}
				var resets []string
				for table, reason := range w.resets {
					if reason != "the app now has read_all_orders: every order is read" {
						t.Errorf("%s reset: %s", table, reason)
					}
					resets = append(resets, table)
				}
				slices.Sort(resets)
				want := []string(nil)
				if c.resets {
					want = []string{"order_lines", "orders", "refund_lines", "return_lines"}
				}
				if !slices.Equal(resets, want) {
					t.Fatalf("resets = %v, want %v", resets, want)
				}
				if upserted := slices.Contains(w.log, "upsert orders gid://shopify/Order/1"); upserted == c.resets {
					t.Errorf("orders upserted: %v, log %q", upserted, w.log)
				}
				if !slices.Contains(w.log, "upsert customers gid://shopify/Customer/7") {
					t.Errorf("customers weren't followed: %q", w.log)
				}
				var out shopifyCursor
				if err := json.Unmarshal(next, &out); err != nil || out.AllOrders != c.now {
					t.Fatalf("next cursor = %s", next)
				}
			})
		}
	})
}

// TestShopifyBulkOff covers an app Shopify refuses bulk reads, as a Dev
// Dashboard app until it enables bulk queries: a test and a sync fail
// saying so, a sync's discovery doesn't probe, and an app whose tables are
// all paged reads is never refused.
func TestShopifyBulkOff(t *testing.T) {
	ctx := context.Background()
	t.Run("a test probes once", func(t *testing.T) {
		s := shopifyFullStore(t)
		if _, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s)); err != nil || s.probes != 1 {
			t.Fatalf("err = %v, probes = %d", err, s.probes)
		}
	})
	t.Run("a test fails", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.bulkOff = true
		_, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s))
		if msg := refusedMessage(t, err); msg != shopifyBulkOff {
			t.Fatalf("message = %q", msg)
		}
	})
	t.Run("a sync's discovery doesn't probe, and its read fails", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.bulkOff = true
		src := shopifySource(s)
		src.ForSync = true
		k := shopifyTestKind(t, s)
		if _, err := k.Discover(ctx, src); err != nil || s.probes != 0 {
			t.Fatalf("err = %v, probes = %d", err, s.probes)
		}
		_, err := shopifySync(t, k, shopifySource(s), "orders", "locations")
		if msg := refusedMessage(t, err); msg != shopifyBulkOff {
			t.Fatalf("message = %q", msg)
		}
	})
	t.Run("paged tables alone need no bulk reads", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.bulkOff = true
		s.scopes = []string{"read_locations", "read_discounts"}
		d, err := shopifyTestKind(t, s).Discover(ctx, shopifySource(s))
		if err != nil || s.probes != 0 || !slices.Equal(tableNames(d), []string{"shop", "locations", "discounts"}) {
			t.Fatalf("err = %v, probes = %d, tables = %v", err, s.probes, tableNames(d))
		}
	})
}

// fulfillmentLinesStore is an order whose two fulfillments ship lines 21 and
// 22 apart: one of 21 first, then one of 21 and, on a second page, one of 22.
func fulfillmentLinesStore(t *testing.T) *shopifyStore {
	s := shopifyFullStore(t)
	s.bulk["orders"] = shopifyLines(`{"__typename":"Order","id":"gid://shopify/Order/1","updatedAt":"2026-12-02T00:00:00Z",` +
		`"transactions":[],"refunds":[],"fulfillments":[{"id":"gid://shopify/Fulfillment/41"},{"id":"gid://shopify/Fulfillment/42"}]}`)
	line := func(id, item int) string {
		return fmt.Sprintf(`{"id":"gid://shopify/FulfillmentLineItem/%d","quantity":1,"lineItem":{"id":"gid://shopify/LineItem/%d"}}`, id, item)
	}
	page := func(node, next string) string {
		return `{"nodes":[` + node + `],"pageInfo":{"hasNextPage":` + strconv.FormatBool(next != "") + `,"endCursor":"` + next + `"}}`
	}
	s.fulfillmentLines = map[string][]string{
		"gid://shopify/Fulfillment/41": {page(line(1, 21), "")},
		"gid://shopify/Fulfillment/42": {page(line(2, 21), "1"), page(line(3, 22), "")},
	}
	return s
}

func TestShopifyFulfillmentLines(t *testing.T) {
	s := fulfillmentLinesStore(t)
	got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), "fulfillment_lines")
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, r := range got["fulfillment_lines"] {
		rows = append(rows, fmt.Sprintf("%v %v %v %v %v", r["id"], r["fulfillment_id"], r["order_id"], r["line_item_id"], r["quantity"]))
	}
	row := func(id, fulfillment, item int) string {
		return fmt.Sprintf("gid://shopify/FulfillmentLineItem/%d gid://shopify/Fulfillment/%d gid://shopify/Order/1 gid://shopify/LineItem/%d 1", id, fulfillment, item)
	}
	if want := []string{row(1, 41, 21), row(2, 42, 21), row(3, 42, 22)}; !slices.Equal(rows, want) {
		t.Fatalf("rows = %q, want %q", rows, want)
	}
	s = fulfillmentLinesStore(t)
	if _, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), "orders", "fulfillments"); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lineReads != 0 {
		t.Fatalf("without fulfillment_lines: %d line reads", s.lineReads)
	}
}

// The lines' requests run a few at once, and one Shopify's rate limit turns
// away waits for it to lift rather than failing the table, but only within
// the time the lines have.
func TestShopifyFulfillmentLinesAtOnce(t *testing.T) {
	var mu sync.Mutex
	var running, most, asked int
	limited, wait := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Variables struct {
				IDs []string `json:"ids"`
			} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		if limited > 0 {
			limited--
			_, _ = fmt.Fprintf(w, `{"errors":[{"message":"Throttled","extensions":{"code":"THROTTLED","retryAfterSeconds":%d}}]}`, wait)
			mu.Unlock()
			return
		}
		running++
		asked++
		most = max(most, running)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		running--
		mu.Unlock()
		nodes := make([]string, len(body.Variables.IDs))
		for i, id := range body.Variables.IDs {
			nodes[i] = fmt.Sprintf(`{"fulfillmentLineItems":{"nodes":[{"id":%q,"quantity":1}],"pageInfo":{"hasNextPage":false}}}`, "line of "+id)
		}
		_, _ = w.Write([]byte(`{"data":{"nodes":[` + strings.Join(nodes, ",") + `]}}`))
	}))
	defer server.Close()
	floor := shopifyThrottleFloor
	shopifyThrottleFloor = time.Millisecond
	defer func() { shopifyThrottleFloor = floor }()
	c, err := newShopifyKind(server.URL, Guard{AllowPrivate: true}).client(Source{Settings: []byte(`{"shop":"acme.myshopify.com"}`), Secret: "shpat_1"})
	if err != nil {
		t.Fatal(err)
	}
	fulfillments := make([]shopifyFulfillment, 20*shopifyFulfillmentBatch)
	for i := range fulfillments {
		fulfillments[i] = shopifyFulfillment{id: strconv.Itoa(i), order: "1"}
	}
	read := func(within time.Duration) (map[any]bool, error) {
		ctx, cancel := context.WithTimeout(t.Context(), within)
		defer cancel()
		rows := map[any]bool{}
		return rows, c.lines(ctx, fulfillments, func(_ string, row map[string]any) error {
			rows[row["id"]] = true
			return nil
		})
	}
	limited = (shopifyLinesAtOnce + 1) * (maxRetries + 1) // more than every request's retries
	rows, err := read(time.Minute)
	if err != nil || len(rows) != len(fulfillments) || asked != 20 {
		t.Fatalf("%d rows of %d requests, %v", len(rows), asked, err)
	}
	if most < 2 || most > shopifyLinesAtOnce {
		t.Fatalf("%d requests at once, want 2 to %d", most, shopifyLinesAtOnce)
	}
	limited, wait = 1000, 3600
	started := time.Now()
	var alone *TableLimitError
	if _, err := read(time.Minute); !errors.As(err, &alone) || !alone.Passing || time.Since(started) > 10*time.Second {
		t.Fatalf("a limit past the read's end: %v after %s", err, time.Since(started))
	}
}

func TestShopifyFulfillmentLinesGoneAndFailing(t *testing.T) {
	s := fulfillmentLinesStore(t)
	delete(s.fulfillmentLines, "gid://shopify/Fulfillment/41") // the node answers null
	got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), "fulfillment_lines")
	if err != nil || len(got["fulfillment_lines"]) != 2 {
		t.Fatalf("rows = %v, %v", got["fulfillment_lines"], err)
	}
	s = fulfillmentLinesStore(t)
	s.fulfillmentLines["gid://shopify/Fulfillment/42"][1] = `{"nodes":1}`
	if _, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), "fulfillment_lines"); err == nil {
		t.Fatal("a failing second page was accepted")
	}
	s = fulfillmentLinesStore(t)
	s.fulfillmentLines["gid://shopify/Fulfillment/42"][1] = "" // gone between the pages
	if _, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), "fulfillment_lines"); err == nil {
		t.Fatal("half a fulfillment was accepted")
	}
}

func TestShopifyAbandonedCheckoutsEmptyAndFailing(t *testing.T) {
	s := shopifyFullStore(t)
	s.bulk["abandoned_checkouts"] = ""
	got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), "abandoned_checkouts", "abandoned_checkout_lines")
	if err != nil || len(got["abandoned_checkouts"])+len(got["abandoned_checkout_lines"]) != 0 {
		t.Fatalf("rows = %v, %v", got, err)
	}
	s = shopifyFullStore(t)
	s.fileStatus = http.StatusForbidden
	if _, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), "abandoned_checkouts"); err == nil {
		t.Fatal("a failed download was accepted")
	}
}

func TestShopifyAbandonedCheckoutsNeedPermission(t *testing.T) {
	s := shopifyFullStore(t)
	s.deniedCheckouts = true
	d, err := shopifyTestKind(t, s).Discover(t.Context(), shopifySource(s))
	if err != nil {
		t.Fatal(err)
	}
	var unavailable []string
	for _, u := range d.Unavailable {
		if u.Reason == shopifyNoCheckouts {
			unavailable = append(unavailable, u.Name)
		}
	}
	if want := []string{"abandoned_checkouts", "abandoned_checkout_lines"}; !slices.Equal(unavailable, want) {
		t.Fatalf("unavailable = %v, want %v", unavailable, want)
	}
}

func TestShopifyGiftCardsNeedPermission(t *testing.T) {
	s := shopifyFullStore(t)
	s.deniedGiftCards = true
	d, err := shopifyTestKind(t, s).Discover(t.Context(), shopifySource(s))
	if err != nil {
		t.Fatal(err)
	}
	var unavailable []string
	for _, u := range d.Unavailable {
		if u.Reason == shopifyNoGiftCards {
			unavailable = append(unavailable, u.Name)
		}
	}
	if want := []string{"gift_cards", shopifyGiftCardTransactions}; !slices.Equal(unavailable, want) {
		t.Fatalf("unavailable = %v, want %v", unavailable, want)
	}
}

// TestShopifyGiftCardTransactions reads each card's transactions, and shows
// that what stops them leaves the cards readable.
func TestShopifyGiftCardTransactions(t *testing.T) {
	const table = shopifyGiftCardTransactions
	s := shopifyFullStore(t)
	k, src := shopifyTestKind(t, s), shopifySource(s)
	got, err := shopifySync(t, k, src, table)
	want := []map[string]any{
		{"id": "gid://shopify/GiftCardCreditTransaction/911", "gift_card_id": "gid://shopify/GiftCard/901", "type": "GiftCardCreditTransaction",
			"amount": "50.00", "currency_code": "USD", "processed_at": "2026-11-01T00:00:00Z", "created_at": "2026-11-01T00:00:01Z"},
		{"id": "gid://shopify/GiftCardDebitTransaction/912", "gift_card_id": "gid://shopify/GiftCard/901", "type": "GiftCardDebitTransaction",
			"amount": "-30.00", "currency_code": "USD", "processed_at": "2026-12-01T00:00:00Z", "created_at": "2026-12-01T00:00:01Z"},
	}
	if err != nil || fmt.Sprint(got[table]) != fmt.Sprint(want) {
		t.Fatalf("rows = %v, %v, want %v", got[table], err, want)
	}
	if q := s.started[0].query; len(s.started) != 1 || strings.Contains(q, "note") || strings.Contains(q, "customer") {
		t.Fatalf("bulk reads = %v", s.started)
	}

	unavailable := func(want string, set func(*shopifyStore)) {
		t.Helper()
		s := shopifyFullStore(t)
		set(s)
		d, err := shopifyTestKind(t, s).Discover(t.Context(), shopifySource(s))
		if err != nil || !slices.Contains(tableNames(d), "gift_cards") {
			t.Fatalf("tables = %v, %v", tableNames(d), err)
		}
		if i := slices.IndexFunc(d.Unavailable, func(u Unavailable) bool { return u.Name == table }); i < 0 || !strings.Contains(d.Unavailable[i].Reason, want) {
			t.Fatalf("unavailable = %v, want %s: %s", d.Unavailable, table, want)
		}
	}
	unavailable(shopifyLacks("read_gift_card_transactions"), func(s *shopifyStore) {
		s.scopes = slices.DeleteFunc(slices.Clone(s.scopes), func(scope string) bool { return scope == "read_gift_card_transactions" })
	})
	unavailable("Access denied for transactions", func(s *shopifyStore) { s.giftCardTransactions = "ACCESS_DENIED" })

	fails := func(name, want string, set func(*shopifyStore)) {
		t.Helper()
		s := shopifyFullStore(t)
		set(s)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		c, err := shopifyTestKind(t, s).client(shopifySource(s))
		if err != nil {
			t.Fatal(err)
		}
		err = c.giftCardTransactions(ctx, func(string, map[string]any) error { return nil })
		if alone := (*TableLimitError)(nil); !errors.As(err, &alone) || !strings.Contains(alone.Message, want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	fails("slow", "took longer", func(s *shopifyStore) { s.ends[table] = []string{"RUNNING"} })
	fails("refused", "table "+table, func(s *shopifyStore) { s.ends[table] = []string{"FAILED:ACCESS_DENIED"} })
	fails("cards missing", "holds 1 of its 2", func(s *shopifyStore) { s.roots[table] = 2 })
	fails("transactions missing", "holds 3 of its 4", func(s *shopifyStore) { s.objects[table] = 4 })
	fails("an unknown type", "which Helix doesn't read", func(s *shopifyStore) {
		s.bulk[table] = shopifyLines(`{"__typename":"GiftCard","id":"gid://shopify/GiftCard/901"}`,
			`{"__typename":"GiftCardOtherTransaction","id":"gid://shopify/GiftCardOtherTransaction/913","__parentId":"gid://shopify/GiftCard/901"}`)
	})
}

// A bulk read that isn't grouped lists every card before the transactions, which
// are of three types: each is written under its own card, beside transfers with
// their lines, and one under anything but a card the read gave is refused.
func TestShopifyGiftCardTransactionsUngrouped(t *testing.T) {
	const table = shopifyGiftCardTransactions
	line := func(typename string, id int, parent string) string {
		return fmt.Sprintf(`{"__typename":%q,"id":"gid://shopify/%s/%d","__parentId":"gid://shopify/%s"}`, typename, typename, id, parent)
	}
	file := func(last string) string {
		return shopifyLines(`{"__typename":"GiftCard","id":"gid://shopify/GiftCard/901"}`, `{"__typename":"GiftCard","id":"gid://shopify/GiftCard/902"}`,
			line("GiftCardCreditTransaction", 911, "GiftCard/901"), line("GiftCardDebitTransaction", 912, "GiftCard/902"),
			line("GiftCardCashOutTransaction", 913, last))
	}
	s := shopifyFullStore(t)
	s.bulk[table] = file("GiftCard/901")
	got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), append([]string{table}, shopifyTransferTables...)...)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, row := range got[table] {
		rows = append(rows, fmt.Sprint(row["type"], " ", row["gift_card_id"]))
	}
	if want := []string{"GiftCardCreditTransaction gid://shopify/GiftCard/901", "GiftCardDebitTransaction gid://shopify/GiftCard/902",
		"GiftCardCashOutTransaction gid://shopify/GiftCard/901"}; !slices.Equal(rows, want) {
		t.Errorf("%s = %q, want %q", table, rows, want)
	}
	for _, name := range shopifyTransferTables {
		if len(got[name]) != 1 {
			t.Errorf("%s = %v, want one row", name, got[name])
		}
	}
	for _, parent := range []string{"GiftCard/903", "GiftCardCreditTransaction/911", "InventoryTransfer/901"} {
		s.bulk[table] = file(parent)
		if _, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), table); err == nil || !strings.Contains(err.Error(), "under the wrong parent") {
			t.Errorf("a transaction under %s: %v, want it refused", parent, err)
		}
	}
}

func TestShopifyPaymentsBalances(t *testing.T) {
	const name = "payments_balances"
	t.Run("account scope alone, then a currency goes away", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.scopes = []string{"read_shopify_payments_accounts"}
		k, src := shopifyTestKind(t, s), shopifySource(s)
		d, err := k.Discover(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(tableNames(d), []string{"shop", name, "payments_balance_history"}) || len(findTable(t, d, name).Preview) != 2 {
			t.Fatalf("tables = %v, want the store and a two-currency preview", tableNames(d))
		}
		read := func() []map[string]any {
			t.Helper()
			rows, err := shopifySync(t, k, src, name)
			if err != nil {
				t.Fatal(err)
			}
			return rows[name]
		}
		rows := read()
		if len(rows) != 2 || rows[0]["id"] != "USD" || rows[0]["amount"] != "0.00" ||
			rows[1]["currency_code"] != "EUR" || rows[1]["amount"] != "9007199254740993.01" {
			t.Fatalf("balances = %v", rows)
		}
		s.balances = `[{"amount":"-12.345","currencyCode":"USD"}]`
		if got := read(); len(got) != 1 || got[0]["id"] != rows[0]["id"] || got[0]["amount"] != "-12.345" || k.Capture(src, name) != CaptureFull {
			t.Fatalf("replacement snapshot = %v", got)
		}
		s.balances = "[]"
		if got := read(); len(got) != 0 {
			t.Errorf("empty account balance = %v", got)
		}
		for _, q := range s.queries {
			if strings.Contains(q, "bankAccount") || strings.Contains(q, "payouts(") {
				t.Errorf("read more than the balance: %s", q)
			}
		}
	})
	t.Run("an unselected balance is never read on sync", func(t *testing.T) {
		s := shopifyFullStore(t)
		src := shopifySource(s)
		src.ForSync = true
		k := shopifyTestKind(t, s)
		if _, err := k.Discover(context.Background(), src); err != nil {
			t.Fatal(err)
		}
		if _, err := shopifySync(t, k, src, "shop"); err != nil {
			t.Fatal(err)
		}
		for _, q := range s.queries {
			if strings.Contains(q, "balance {") {
				t.Errorf("read a balance the sync didn't ask for: %s", q)
			}
		}
	})
	for _, tc := range []struct {
		name    string
		prepare func(*shopifyStore)
		want    string
	}{
		{"scope revoked", func(s *shopifyStore) { s.scopes = []string{"read_products"} }, "read_shopify_payments_accounts"},
		{"denied", func(s *shopifyStore) { s.deniedPayments = true }, "read_shopify_payments_accounts"},
		{"no account", func(s *shopifyStore) { s.noPayments = true }, "doesn't use Shopify Payments"},
		{"missing list", func(s *shopifyStore) { s.balances = "null" }, "balance"},
		{"duplicate currency", func(s *shopifyStore) {
			s.balances = `[{"amount":"1","currencyCode":"USD"},{"amount":"2","currencyCode":"USD"}]`
		}, "balance"},
		{"invalid amount", func(s *shopifyStore) {
			s.balances = `[{"amount":"0","currencyCode":"USD"},{"amount":"NaN","currencyCode":"EUR"}]`
		}, "balance"},
		{"missing currency", func(s *shopifyStore) { s.balances = `[{"amount":"2"}]` }, "balance"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := shopifyFullStore(t)
			tc.prepare(s)
			for _, tables := range [][]string{{name}, {"payments_balance_history"}, {name, "payments_balance_history"}} {
				got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), tables...)
				if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "table "+tables[0]+" ") ||
					len(got[name])+len(got["payments_balance_history"]) != 0 {
					t.Fatalf("%v = %v, error = %v, want a failed read containing %q", tables, got, err, tc.want)
				}
			}
		})
	}
}

// TestShopifyBalanceHistory: one request fills both balance tables, and the
// history's rows are dated by the UTC day Shopify answered on.
func TestShopifyBalanceHistory(t *testing.T) {
	const name = "payments_balance_history"
	s := shopifyFullStore(t)
	k := shopifyTestKind(t, s)
	k.http = &http.Client{Transport: shopifyInProcess{s}}
	synctest.Test(t, func(t *testing.T) {
		read := func(tables ...string) map[string][]map[string]any {
			t.Helper()
			s.queries = nil
			got, err := shopifySync(t, k, shopifySource(s), tables...)
			if err != nil {
				t.Fatal(err)
			}
			if asked := len(slices.DeleteFunc(slices.Clone(s.queries), func(q string) bool { return !strings.Contains(q, "balance {") })); asked != 1 {
				t.Fatalf("%d reads of the balances for %v", asked, tables)
			}
			return got
		}
		time.Sleep(time.Until(time.Date(2026, 11, 30, 23, 59, 50, 0, time.UTC)))
		for _, day := range []string{"2026-11-30", "2026-12-01"} {
			got := read("payments_balances", name)
			want := []map[string]any{
				{"id": day + ":USD", "day": day, "shop_id": "gid://shopify/Shop/1", "currency_code": "USD", "amount": "0.00"},
				{"id": day + ":EUR", "day": day, "shop_id": "gid://shopify/Shop/1", "currency_code": "EUR", "amount": "9007199254740993.01"},
			}
			if fmt.Sprint(got[name]) != fmt.Sprint(want) || fmt.Sprint(got["payments_balances"]) != fmt.Sprint([]map[string]any{
				{"id": "USD", "currency_code": "USD", "amount": "0.00"}, {"id": "EUR", "currency_code": "EUR", "amount": "9007199254740993.01"}}) {
				t.Fatalf("on %s: %v", day, got)
			}
			if alone := read(name); fmt.Sprint(alone[name]) != fmt.Sprint(want) {
				t.Fatalf("alone on %s: %v", day, alone)
			}
			time.Sleep(10 * time.Second)
		}
	})
}

func TestShopifyPurchaseOrdersUnavailable(t *testing.T) {
	for name, c := range map[string]struct {
		denied, forbidden bool
		scopes            []string
		reason            string
	}{
		"an API without them": {true, false, shopifyAllScopes, shopifyNoPurchaseOrders},
		"a user without them": {false, true, shopifyAllScopes, shopifyNoPurchaseOrders},
		"no scope": {false, false, slices.DeleteFunc(slices.Clone(shopifyAllScopes), func(s string) bool {
			return s == "read_inventory_purchase_orders"
		}), shopifyLacks("read_inventory_purchase_orders")},
	} {
		t.Run(name, func(t *testing.T) {
			s := shopifyFullStore(t)
			s.deniedPurchases, s.forbiddenPurchases, s.scopes = c.denied, c.forbidden, c.scopes
			d, err := shopifyTestKind(t, s).Discover(t.Context(), shopifySource(s))
			if err != nil {
				t.Fatal(err)
			}
			var unavailable []string
			for _, u := range d.Unavailable {
				if u.Reason == c.reason {
					unavailable = append(unavailable, u.Name)
				}
			}
			if want := []string{"purchase_orders", "purchase_order_lines"}; !slices.Equal(unavailable, want) {
				t.Fatalf("unavailable = %v, want %v", unavailable, want)
			}
		})
	}
}

func TestShopifyPurchaseOrderLaterPageFails(t *testing.T) {
	for name, page := range map[string]string{"the order is gone": `{"node":null}`, "no answer": `{`} {
		t.Run(name, func(t *testing.T) {
			s := shopifyFullStore(t)
			s.purchaseLines = page
			if _, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), shopifyAllTables()...); err == nil {
				t.Fatal("the sync kept a purchase order without all its lines")
			}
		})
	}
}

func TestShopifyPurchaseOrderCost(t *testing.T) {
	first := shopifyPurchasePage * (6 + 4*shopifyPurchaseLines)
	if next := 3 + 4*shopifyPurchaseMore; first > 1000 || next > 1000 {
		t.Fatalf("requested costs %d and %d, over Shopify's 1,000", first, next)
	}
}

func TestShopifyLastCompleteDayIsTheStores(t *testing.T) {
	now := time.Date(2026, 3, 1, 2, 0, 0, 0, time.UTC) // still 28 February in New York
	if got := shopifyLastCompleteDay(now, shopifyFakeZone).Format(time.DateOnly); got != "2026-02-27" {
		t.Fatalf("last complete day = %s", got)
	}
	var alone *TableLimitError
	if _, err := shopifyZone(shopifyNode{}); !errors.As(err, &alone) {
		t.Fatalf("a store without a time zone = %v", err)
	}
}
