package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// shopifyObject is one of a fake store's orders, customers or products:
// its name, and when it last changed.
type shopifyObject struct {
	name string
	at   time.Time
}

// shopifyFakeStore is a Shopify store a test edits between syncs: its
// orders (each with one line), customers and products (each with one
// variant) by number, the destroy events of those it deleted, and the
// filters its reads were sent. Its app reads orders, customers and
// products; every other table is unavailable. Its bulk reads finish at
// once.
type shopifyFakeStore struct {
	mu                          sync.Mutex
	orders, customers, products map[int]shopifyObject
	events                      []string // "PRODUCT 3"
	filters                     []string
	files                       []string // each bulk read's file, by its id's number
	// recent takes read_all_orders from the app: Shopify then shows no
	// order of old, those created more than 60 days ago.
	recent bool
	old    map[int]bool
	// lineless are orders an edit took their line out of.
	lineless map[int]bool
	// reports grants read_reports; broken fails the sessions report.
	// down answers its history's read with HTTP 400, no answer of the report's.
	reports, broken, down bool
	reportQueries         int
	// salesBroken breaks the daily_sales report past its discovery probe.
	salesBroken bool
	// salesCountry is the shipping country of the single order in the sales report.
	salesCountry string
	// shipped gives each order a fulfillment of its line; lines answers
	// their query, nil with each one's line. lineReads counts the
	// fulfillments whose lines were asked for.
	shipped   bool
	lines     func(w http.ResponseWriter, r *http.Request)
	lineReads int
	// sales are each order's, all of its order agreement.
	sales int
	// omitted are orders its bulk reads leave out, though ordersCount counts
	// them; test are test orders, and processed the processed_at of orders
	// taken before they were created here (imported). counts answers
	// ordersCount, nil with the count, which atLeast makes no exact one.
	omitted, test map[int]bool
	processed     map[int]time.Time
	counts        func(w http.ResponseWriter, r *http.Request)
	atLeast       bool
	// gone is an order deleted once its bulk read ran; fullOrders counts the
	// bulk reads of every order.
	gone, fullOrders int
	// balances is the Shopify Payments balance list, which grants
	// read_shopify_payments_accounts; "" is an app without it.
	balances string
	// paid are the Shopify Payments balance transactions by number, each
	// named by its payout's number, "" before it has one, which grant
	// read_shopify_payments_payouts; nil is an app without it.
	paid map[int]shopifyObject
	// lastPaid is the last bulk read of them.
	lastPaid string
	// shop is the store's number, 1 when zero.
	shop int
	// balanceReads counts the reads of the balance list.
	balanceReads int
	// shipmentLines are those of one inventory transfer's shipment, JSONL,
	// which grants the transfer scopes; "" is an app without them, " " a
	// shipment without any.
	shipmentLines string
	// lostShipmentLines are counted by the shipments' bulk reads, though
	// their files lack them.
	lostShipmentLines int
	// giftCards are the transactions of one gift card, JSONL, which grants
	// the gift card scopes; "" is an app without them, " " a card without any.
	giftCards string
	// lostTransactions are counted by the gift cards' bulk reads, though
	// their files lack them.
	lostTransactions int
	// components are the bundles': "variant component" to its quantity, 0 one
	// that names no variant. A third word sets a component of the same variant
	// apart. Each variant has its product's number.
	components map[string]int
	// deniedComponents refuses the app the read of them.
	deniedComponents bool
	// bundled gives the variants' requiresComponents, else left out.
	bundled bool
}

// shopifySince is the time a read's change filter starts at, zero for none.
func shopifySince(t *testing.T, query string) time.Time {
	_, rest, ok := strings.Cut(query, "query: ")
	if !ok {
		return time.Time{}
	}
	var filter string
	if err := json.NewDecoder(strings.NewReader(rest)).Decode(&filter); err != nil {
		t.Errorf("filter of %s: %v", query, err)
	}
	_, at, changed := strings.Cut(filter, ":>='")
	if !changed {
		return time.Time{}
	}
	at = strings.TrimSuffix(at, "'")
	if day, err := time.Parse(time.DateOnly, at); err == nil {
		return day
	}
	stamp, err := time.Parse(time.RFC3339, at)
	if err != nil {
		t.Errorf("filter %q: %v", filter, err)
	}
	return stamp
}

// processedAt is when order n was taken.
func (s *shopifyFakeStore) processedAt(n int) time.Time {
	if at, ok := s.processed[n]; ok {
		return at
	}
	return s.orders[n].at
}

// count is ordersCount's answer to a search query.
func (s *shopifyFakeStore) count(t *testing.T, query string) int {
	orders := maps.Clone(s.orders)
	for term := range strings.FieldsSeq(query) {
		name, value, _ := strings.Cut(term, ":")
		if term == "test:false" {
			maps.DeleteFunc(orders, func(n int, _ shopifyObject) bool { return s.test[n] })
			continue
		}
		bound, err := time.Parse(time.RFC3339, strings.Trim(value, "<>='"))
		if err != nil || name != "processed_at" && name != "created_at" {
			t.Errorf("ordersCount of %q: %v", query, err)
		}
		maps.DeleteFunc(orders, func(n int, o shopifyObject) bool {
			at := o.at
			if name == "processed_at" {
				at = s.processedAt(n)
			}
			return at.Before(bound) == strings.HasPrefix(value, ">=")
		})
	}
	return len(orders)
}

// file is the JSONL of a bulk read of query: the objects changed since its
// filter, in number order.
func (s *shopifyFakeStore) file(t *testing.T, query string) string {
	since := shopifySince(t, query)
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	each := func(objects map[int]shopifyObject, write func(n int, o shopifyObject)) {
		for _, n := range slices.Sorted(func(yield func(int) bool) {
			for n := range objects {
				if !yield(n) {
					return
				}
			}
		}) {
			if o := objects[n]; !o.at.Before(since) {
				write(n, o)
			}
		}
	}
	at := func(o shopifyObject) string { return o.at.UTC().Format(time.RFC3339) }
	orders := s.orders
	if s.recent {
		orders = maps.Clone(s.orders)
		maps.DeleteFunc(orders, func(n int, _ shopifyObject) bool { return s.old[n] })
	}
	switch {
	case strings.HasPrefix(query, "{ orders") && strings.Contains(query, "agreements"):
		each(orders, func(n int, o shopifyObject) {
			line(`{"__typename":"Order","id":"gid://shopify/Order/%d"}`, n)
			if s.sales > 0 {
				line(`{"__typename":"OrderAgreement","id":"gid://shopify/SalesAgreement/%d","reason":"ORDER","happenedAt":%q,"__parentId":"gid://shopify/Order/%d"}`, n, at(o), n)
			}
			for i := range s.sales {
				line(`{"__typename":"ProductSale","id":"gid://shopify/Sale/%d","quantity":1,"__parentId":"gid://shopify/SalesAgreement/%d"}`, n*1000+i, n)
			}
		})
	case strings.HasPrefix(query, "{ orders") && strings.Contains(query, "customerJourneySummary"):
		each(orders, func(n int, _ shopifyObject) {
			line(`{"__typename":"Order","id":"gid://shopify/Order/%d","customerJourneySummary":{"ready":false}}`, n)
		})
	case strings.HasPrefix(query, "{ orders"):
		each(orders, func(n int, o shopifyObject) {
			if s.omitted[n] {
				return
			}
			fulfillments := ""
			if s.shipped {
				fulfillments = fmt.Sprintf(`{"id":"gid://shopify/Fulfillment/%d"}`, n)
			}
			line(`{"__typename":"Order","id":"gid://shopify/Order/%d","name":%q,"createdAt":%q,"processedAt":%q,"updatedAt":%q,"test":%t,"transactions":[],"refunds":[],"fulfillments":[%s]}`,
				n, o.name, at(o), s.processedAt(n).UTC().Format(time.RFC3339), at(o), s.test[n], fulfillments)
			if !s.lineless[n] {
				line(`{"__typename":"LineItem","id":"gid://shopify/LineItem/%d","quantity":1,"__parentId":"gid://shopify/Order/%d"}`, n, n)
			}
		})
	case strings.HasPrefix(query, "{ abandonedCheckouts"):
	case strings.HasPrefix(query, "{ customers"):
		each(s.customers, func(n int, o shopifyObject) {
			line(`{"__typename":"Customer","id":"gid://shopify/Customer/%d","firstName":%q,"updatedAt":%q}`, n, o.name, at(o))
		})
	case strings.HasPrefix(query, `{ products(query: "has_variant_with_components:true")`):
		written := map[string]bool{}
		for _, pair := range slices.Sorted(maps.Keys(s.components)) {
			bundle, component, _ := strings.Cut(pair, " ")
			component, position, _ := strings.Cut(component, " ")
			if !written[bundle] {
				written[bundle] = true
				line(`{"__typename":"Product","id":"gid://shopify/Product/%s"}`, bundle)
				line(`{"__typename":"ProductVariant","id":"gid://shopify/ProductVariant/%s","__parentId":"gid://shopify/Product/%s"}`, bundle, bundle)
			}
			variant := `{"id":"gid://shopify/ProductVariant/` + component + `"}`
			if s.components[pair] == 0 {
				variant = "null"
			}
			line(`{"__typename":"ProductVariantComponent","id":"gid://shopify/ProductVariantComponent/%s%s%s","quantity":%d,"productVariant":%s,"__parentId":"gid://shopify/ProductVariant/%s"}`,
				bundle, component, position, s.components[pair], variant, bundle)
		}
	case strings.HasPrefix(query, "{ products"):
		each(s.products, func(n int, o shopifyObject) {
			line(`{"__typename":"Product","id":"gid://shopify/Product/%d","title":%q,"updatedAt":%q}`, n, o.name, at(o))
			requires := ""
			if s.bundled {
				requires = fmt.Sprintf(`"requiresComponents":%t,`, slices.ContainsFunc(slices.Collect(maps.Keys(s.components)),
					func(pair string) bool { return strings.HasPrefix(pair, fmt.Sprint(n, " ")) }))
			}
			line(`{"__typename":"ProductVariant","id":"gid://shopify/ProductVariant/%d",%s"__parentId":"gid://shopify/Product/%d"}`, n, requires, n)
		})
	case strings.HasPrefix(query, "{ inventoryTransfers") && strings.Contains(query, "shipments"):
		line(`{"__typename":"InventoryTransfer","id":"gid://shopify/InventoryTransfer/1"}`)
		line(`{"__typename":"InventoryShipment","id":"gid://shopify/InventoryShipment/1","status":"IN_TRANSIT","__parentId":"gid://shopify/InventoryTransfer/1"}`)
		if s.shipmentLines != " " {
			line("%s", s.shipmentLines)
		}
	case strings.HasPrefix(query, "{ inventoryTransfers"):
		line(`{"__typename":"InventoryTransfer","id":"gid://shopify/InventoryTransfer/1","totalQuantity":10}`)
		line(`{"__typename":"InventoryTransferLineItem","id":"gid://shopify/InventoryTransferLineItem/1","totalQuantity":10,"__parentId":"gid://shopify/InventoryTransfer/1"}`)
	case strings.HasPrefix(query, "{ giftCards"):
		line(`{"__typename":"GiftCard","id":"gid://shopify/GiftCard/1","balance":{"amount":"20.00","currencyCode":"EUR"}}`)
		if strings.Contains(query, "transactions") && s.giftCards != " " {
			line("%s", s.giftCards)
		}
	case strings.HasPrefix(query, "{ shopifyPaymentsAccount { balanceTransactions"):
		s.lastPaid = query
		each(s.paid, func(n int, o shopifyObject) {
			payout := "null"
			if o.name != "" {
				payout = `{"id":"gid://shopify/ShopifyPaymentsPayout/` + o.name + `","status":"PAID"}`
			}
			line(`{"__typename":"ShopifyPaymentsBalanceTransaction","id":"gid://shopify/ShopifyPaymentsBalanceTransaction/%d","transactionDate":%q,"associatedPayout":%s}`,
				n, at(o), payout)
		})
	default:
		t.Errorf("unexpected bulk read %s", query)
	}
	return b.String()
}

func (s *shopifyFakeStore) serve(t *testing.T) string {
	var server *httptest.Server
	server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if n, ok := strings.CutPrefix(r.URL.Path, "/bulk/"); ok {
			i, _ := strconv.Atoi(n)
			_, _ = w.Write([]byte(s.files[i]))
			return
		}
		if r.URL.Path != "/admin/api/2026-10/graphql.json" || r.Header.Get("X-Shopify-Access-Token") != "sk_test_abc" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		q := body.Query
		var data string
		switch {
		case strings.HasPrefix(q, "query Identity"):
			all := `{"handle":"read_all_orders"},`
			if s.recent {
				all = ""
			}
			data = `{"shop":{"id":"gid://shopify/Shop/` + strconv.Itoa(max(s.shop, 1)) + `","name":"Acme","myshopifyDomain":"acme.myshopify.com","currencyCode":"USD","ianaTimezone":"UTC"},"currentAppInstallation":` +
				`{"accessScopes":[{"handle":"read_orders"},` + all + `{"handle":"read_customers"},{"handle":"read_products"}`
			if s.reports {
				data += `,{"handle":"read_reports"}`
			}
			if s.balances != "" {
				data += `,{"handle":"read_shopify_payments_accounts"}`
			}
			if s.paid != nil {
				data += `,{"handle":"read_shopify_payments_payouts"}`
			}
			if s.shipmentLines != "" {
				data += `,{"handle":"read_inventory_transfers"},{"handle":"read_inventory_shipments"}`
			}
			if s.giftCards != "" {
				data += `,{"handle":"read_gift_cards"},{"handle":"read_gift_card_transactions"}`
			}
			data += `]}}`
		case strings.Contains(q, "shopifyqlQuery"):
			s.reportQueries++
			query, _ := body.Variables["query"].(string)
			if from, _, _ := strings.Cut(strings.TrimPrefix(query, "FROM "), " "); from != "sessions" {
				// Other reports are empty unless a sales fixture supplies a row.
				shown, _, _ := strings.Cut(strings.TrimPrefix(query, "FROM "+from+" SHOW "), " WITH TIMEZONE")
				if s.salesBroken && from == "sales" && !strings.Contains(query, " LIMIT 5") {
					shown = "orders" // the report lacks its other columns
				}
				var columns []string
				for _, name := range strings.Split(strings.Replace(shown, " GROUP BY ", ", ", 1), ", ") {
					columns = append(columns, fmt.Sprintf(`{"name":%q,"dataType":"STRING"}`, name))
				}
				var rows string
				if order, ok := s.orders[1]; from == "sales" && s.salesCountry != "" && ok {
					_, span, _ := strings.Cut(query, "SINCE ")
					bounds := strings.Fields(span)
					day := order.at.UTC().Format(time.DateOnly)
					if day >= bounds[0] && day <= bounds[2] {
						rows = fmt.Sprintf(`{"day":%q,"sales_channel":"Online Store","shipping_country_code":%q,"orders":"1","total_sales":"19.95"}`, day, s.salesCountry)
					}
				}
				data = `{"shopifyqlQuery":{"parseErrors":[],"tableData":{"columns":[` + strings.Join(columns, ",") + `],"rows":[` + rows + `]}}}`
				break
			}
			var rows []string
			_, span, _ := strings.Cut(query, "SINCE ")
			fields := strings.Fields(span)
			first, _ := time.Parse(time.DateOnly, fields[0])
			last, _ := time.Parse(time.DateOnly, fields[2])
			if s.down && last.Sub(first) > 48*time.Hour {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			// The report breaks past its discovery probe, in the history's read.
			for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
				if s.broken && last.Sub(first) > 48*time.Hour {
					break
				}
				rows = append(rows, fmt.Sprintf(`{"day":%q,"sessions":"1"}`, day.Format(time.DateOnly)))
			}
			data = `{"shopifyqlQuery":{"parseErrors":[],"tableData":{"columns":[{"name":"day","dataType":"DAY_TIMESTAMP"},` +
				`{"name":"sessions","dataType":"INTEGER"}],"rows":[` + strings.Join(rows, ",") + `]}}}`
		case strings.HasPrefix(q, "query Probe { orders"):
			data = `{"orders":{"edges":[]}}`
		case strings.HasPrefix(q, "query Probe { abandonedCheckouts"):
			data = `{"abandonedCheckouts":{"edges":[]}}`
		case strings.HasPrefix(q, "query Probe { giftCards"):
			data = `{"giftCards":{"edges":[]}}`
		case strings.HasPrefix(q, "query Probe { products"):
			data = `{"products":{"edges":[]}}`
		case strings.HasPrefix(q, "query Probe { customers"):
			data = `{"customers":{"edges":[]}}`
		case strings.HasPrefix(q, `query Page($after: String) { products(first: 1, after: $after, query: "has_variant_with_components:true")`):
			if s.deniedComponents {
				_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"Access denied for productVariantComponents field.","extensions":{"code":"ACCESS_DENIED"}}]}`))
				return
			}
			data = `{"products":{"edges":[]}}`
		case strings.HasPrefix(q, "query Page($after: String) { inventoryTransfers(first: 1, "):
			data = `{"inventoryTransfers":{"edges":[]}}`
		case strings.HasPrefix(q, "query OrdersCount"):
			if answer := s.counts; answer != nil {
				s.mu.Unlock()
				answer(w, r)
				s.mu.Lock()
				return
			}
			precision := "EXACT"
			if s.atLeast {
				precision = "AT_LEAST"
			}
			query, _ := body.Variables["query"].(string)
			data = fmt.Sprintf(`{"ordersCount":{"count":%d,"precision":%q}}`, s.count(t, query), precision)
		case strings.HasPrefix(q, "query PaymentsBalances "):
			s.balanceReads++
			data = `{"shopifyPaymentsAccount":{"balance":` + s.balances + `}}`
		case strings.HasPrefix(q, "query Payments "):
			data = `{"shopifyPaymentsAccount":{"id":"gid://shopify/ShopifyPaymentsAccount/1"}}`
		case strings.HasPrefix(q, "query Page($after: String) { shopifyPaymentsAccount { payouts("):
			data = `{"shopifyPaymentsAccount":{"payouts":{"edges":[]}}}`
		case strings.HasPrefix(q, "query Running"):
			data = `{"bulkOperations":{"nodes":[]}}`
		case strings.HasPrefix(q, "mutation Run"):
			query, _ := body.Variables["query"].(string)
			if _, filter, ok := strings.Cut(query, "query: "); ok && strings.Contains(filter, ":>=") {
				s.filters = append(s.filters, filter[:strings.Index(filter, ")")])
			}
			s.files = append(s.files, s.file(t, query))
			if strings.HasPrefix(query, "{ orders") && strings.Contains(query, "lineItems") {
				if shopifySince(t, query).IsZero() {
					s.fullOrders++
				}
				delete(s.orders, s.gone)
			}
			data = fmt.Sprintf(`{"bulkOperationRunQuery":{"bulkOperation":{"id":"gid://shopify/BulkOperation/%d","status":"CREATED"},"userErrors":[]}}`, len(s.files)-1)
		case strings.HasPrefix(q, "query Op("):
			id, _ := body.Variables["id"].(string)
			i, _ := strconv.Atoi(strings.TrimPrefix(id, "gid://shopify/BulkOperation/"))
			file := s.files[i]
			roots := 0
			for l := range strings.Lines(file) {
				if !strings.Contains(l, "__parentId") {
					roots++
				}
			}
			objects := strings.Count(file, "\n")
			if strings.Contains(file, `"InventoryShipment"`) {
				objects += s.lostShipmentLines
			}
			if strings.Contains(file, `"GiftCard`) {
				objects += s.lostTransactions
			}
			address := "null"
			if file != "" {
				address = strconv.Quote(server.URL + "/bulk/" + url.PathEscape(strconv.Itoa(i)))
			}
			data = fmt.Sprintf(`{"bulkOperation":{"id":%q,"status":"COMPLETED","objectCount":"%d","rootObjectCount":"%d","fileSize":"%d","url":%s}}`,
				id, objects, roots, len(file), address)
		case strings.HasPrefix(q, "query FulfillmentLines("):
			ids, _ := body.Variables["ids"].([]any)
			s.lineReads += len(ids)
			if answer := s.lines; answer != nil {
				s.mu.Unlock()
				answer(w, r)
				s.mu.Lock()
				return
			}
			var nodes []string
			for _, id := range ids {
				n := strings.TrimPrefix(id.(string), "gid://shopify/Fulfillment/")
				nodes = append(nodes, fmt.Sprintf(`{"fulfillmentLineItems":{"nodes":[{"id":"gid://shopify/FulfillmentLineItem/%s","quantity":1,`+
					`"lineItem":{"id":"gid://shopify/LineItem/%s"}}],"pageInfo":{"hasNextPage":false,"endCursor":null}}}`, n, n))
			}
			data = `{"nodes":[` + strings.Join(nodes, ",") + `]}`
		case strings.HasPrefix(q, "query Events"):
			filter, _ := body.Variables["query"].(string)
			s.filters = append(s.filters, "events "+filter)
			var edges []string
			for _, e := range s.events {
				kind, n, _ := strings.Cut(e, " ")
				edges = append(edges, fmt.Sprintf(`{"node":{"__typename":"BasicEvent","id":"gid://shopify/BasicEvent/1",`+
					`"subjectId":"gid://shopify/%s/%s","subjectType":%q}}`, strings.ToUpper(kind[:1])+strings.ToLower(kind[1:]), n, kind))
			}
			data = `{"events":{"edges":[` + strings.Join(edges, ",") + `],"pageInfo":{"hasNextPage":false,"endCursor":null}}}`
		default:
			t.Errorf("unexpected query %s", q)
			data = "null"
		}
		_, _ = w.Write([]byte(`{"data":` + data + `}`))
	}))
	// No connection outlives its answer, so a synctest clock moves between syncs.
	server.Config.SetKeepAlivesEnabled(false)
	server.Start()
	t.Cleanup(server.Close)
	return server.URL
}

func shopifyFixture(t *testing.T, code string, s *shopifyFakeStore) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "shopify", `{"shop":"acme.myshopify.com"}`, plan{code: code})
	endpoints := connector.DefaultEndpoints()
	endpoints.Shopify = s.serve(t)
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	return f
}

// TestShopifySyncs runs Shopify through the syncer on each plan. Free reads
// every table in full on every sync. Pro reads in full first, then follows
// orders, customers and products by when they changed and Shopify's
// destroy events: a changed order and customer are replaced, a new order
// joins, and a deleted product leaves with its variant.
func TestShopifySyncs(t *testing.T) {
	long := time.Now().Add(-48 * time.Hour)
	store := func() *shopifyFakeStore {
		return &shopifyFakeStore{
			orders:    map[int]shopifyObject{1: {"#1001", long}, 2: {"#1002", long}},
			customers: map[int]shopifyObject{7: {"Ada", long}, 8: {"Grace", long}},
			products:  map[int]shopifyObject{100: {"Mug", long}, 101: {"Cap", long}},
		}
	}
	names := func(t *testing.T, f fixture, table, column string) []string {
		var out []string
		for _, row := range f.snapshotRows(t, table) {
			var r map[string]any
			if err := json.Unmarshal([]byte(row), &r); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprint(r["legacy_id"], " ", r[column]))
		}
		slices.Sort(out)
		return out
	}
	t.Run("free reads every table in full on every sync", func(t *testing.T) {
		s := store()
		f := shopifyFixture(t, "free", s)
		for _, id := range []string{"sync-1", "sync-2"} {
			if res := f.run(t, id); res.Mode != model.ConnectorSyncFull {
				t.Fatalf("%s: mode = %s", id, res.Mode)
			}
		}
		if s.filters != nil {
			t.Fatalf("a free sync filtered its reads: %q", s.filters)
		}
		tables := slices.Sorted(func(yield func(string) bool) {
			for name := range f.store.tables {
				if !yield(name) {
					return
				}
			}
		})
		if want := []string{"abandoned_checkout_lines", "abandoned_checkouts", "customers", "fulfillment_lines", "fulfillments", "order_journeys", "order_lines", "order_transactions", "orders", "product_variant_components", "product_variants", "products",
			"refund_lines", "refund_restock_items", "refunds", "shipping_lines", "shop"}; !slices.Equal(tables, want) {
			t.Fatalf("tables = %v, want %v", tables, want)
		}
		if got := names(t, f, "orders", "name"); !slices.Equal(got, []string{"1 #1001", "2 #1002"}) {
			t.Fatalf("orders = %v", got)
		}
		if rows := f.snapshotRows(t, "order_lines"); len(rows) != 2 || !strings.Contains(rows[0], `"order_id":"gid://shopify/Order/1"`) {
			t.Fatalf("order_lines = %v", rows)
		}
	})
	t.Run("pro follows changes and deletes between full reads", func(t *testing.T) {
		s := store()
		f := shopifyFixture(t, "pro", s)
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull {
			t.Fatalf("mode = %s", res.Mode)
		}
		if f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatal("the full read stored no change cursor")
		}
		s.mu.Lock()
		s.orders[1] = shopifyObject{"#1001 (edited)", time.Now()}
		s.orders[3] = shopifyObject{"#1003", time.Now()}
		s.customers[8] = shopifyObject{"Grace H.", time.Now()}
		delete(s.products, 100)
		s.events = []string{"PRODUCT 100"}
		s.mu.Unlock()
		res := f.run(t, "sync-2")
		if res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "orders") {
			t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
		}
		if got := names(t, f, "orders", "name"); !slices.Equal(got, []string{"1 #1001 (edited)", "2 #1002", "3 #1003"}) {
			t.Fatalf("orders = %v", got)
		}
		if got := names(t, f, "customers", "first_name"); !slices.Equal(got, []string{"7 Ada", "8 Grace H."}) {
			t.Fatalf("customers = %v", got)
		}
		if got := names(t, f, "products", "title"); !slices.Equal(got, []string{"101 Cap"}) {
			t.Fatalf("products = %v", got)
		}
		if rows := f.snapshotRows(t, "product_variants"); len(rows) != 1 || !strings.Contains(rows[0], `"product_id":"gid://shopify/Product/101"`) {
			t.Fatalf("product_variants = %v", rows)
		}
		if rows := f.snapshotRows(t, "order_lines"); len(rows) != 3 {
			t.Fatalf("order_lines = %v", rows)
		}
		if !slices.ContainsFunc(s.filters, func(f string) bool { return strings.HasPrefix(f, `"updated_at:>='`) }) ||
			!slices.ContainsFunc(s.filters, func(f string) bool { return strings.HasPrefix(f, "events action:'destroy'") }) {
			t.Fatalf("filters = %q", s.filters)
		}
	})
}

// TestShopifyRecentOrdersSyncs runs an app that loses and regains
// read_all_orders through the syncer. While it lacks the scope, Shopify
// shows only the last 60 days of orders: a full read keeps the stored rows
// of orders older than that (an order read before stays once it passes 60
// days, with its lines), drops what it would have seen and didn't (a
// recent order deleted meanwhile, a line an edit took out), and updates
// the rest. The change read after the scope is granted reads the order
// tables in full, every order with them.
func TestShopifyRecentOrdersSyncs(t *testing.T) {
	long, old := time.Now().Add(-48*time.Hour), time.Now().Add(-90*24*time.Hour)
	store := func() *shopifyFakeStore {
		return &shopifyFakeStore{
			orders:    map[int]shopifyObject{1: {"#1001", long}, 2: {"#1002", long}, 9: {"#0901", old}},
			old:       map[int]bool{9: true},
			customers: map[int]shopifyObject{7: {"Ada", long}},
			products:  map[int]shopifyObject{100: {"Mug", long}},
		}
	}
	rows := func(t *testing.T, f fixture, table, column string) []string {
		var out []string
		for _, row := range f.snapshotRows(t, table) {
			var r map[string]any
			if err := json.Unmarshal([]byte(row), &r); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprint(r[column]))
		}
		slices.Sort(out)
		return out
	}
	cursor := func(t *testing.T, f fixture) (c struct {
		AllOrders bool `json:"all_orders"`
	}) {
		if err := json.Unmarshal(f.store.connectors["conn-1"].ChangeCursor, &c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	t.Run("full reads without the scope keep the orders they don't see", func(t *testing.T) {
		s := store()
		f := shopifyFixture(t, "free", s)
		f.run(t, "sync-1")
		if got := rows(t, f, "orders", "name"); !slices.Equal(got, []string{"#0901", "#1001", "#1002"}) {
			t.Fatalf("orders = %v", got)
		}
		s.mu.Lock()
		s.recent = true
		s.orders[1] = shopifyObject{"#1001 (edited)", time.Now()}
		s.orders[3] = shopifyObject{"#1003", time.Now()}
		s.orders[4] = shopifyObject{"#1004", time.Now()}
		delete(s.orders, 2)
		s.mu.Unlock()
		f.run(t, "sync-2")
		if got := rows(t, f, "orders", "name"); !slices.Equal(got, []string{"#0901", "#1001 (edited)", "#1003", "#1004"}) {
			t.Fatalf("orders = %v (the old order stays; the recent one deleted goes)", got)
		}
		if got := rows(t, f, "order_lines", "order_id"); !slices.Equal(got, []string{"gid://shopify/Order/1", "gid://shopify/Order/3",
			"gid://shopify/Order/4", "gid://shopify/Order/9"}) {
			t.Fatalf("order_lines = %v", got)
		}
		// An edit takes #1004's line out: the read shows the order without it.
		s.mu.Lock()
		s.lineless = map[int]bool{4: true}
		s.mu.Unlock()
		f.run(t, "sync-2b")
		if got := rows(t, f, "order_lines", "order_id"); slices.Contains(got, "gid://shopify/Order/4") || !slices.Contains(got, "gid://shopify/Order/9") {
			t.Fatalf("order_lines = %v (the line taken out goes; the old order's stays)", got)
		}
		// Customers are read whole: none is kept.
		s.mu.Lock()
		delete(s.customers, 7)
		s.mu.Unlock()
		f.run(t, "sync-3")
		if got := f.store.tables["customers"].RowCount; got != 0 {
			t.Fatalf("customers = %d rows", got)
		}
		// With the scope again a full read is the store as it is.
		s.mu.Lock()
		s.recent = false
		s.mu.Unlock()
		f.run(t, "sync-4")
		if got := rows(t, f, "orders", "name"); !slices.Equal(got, []string{"#0901", "#1001 (edited)", "#1003", "#1004"}) {
			t.Fatalf("orders = %v", got)
		}
	})
	// A snapshot stored under another key can't be matched row for row: a
	// full read without the scope keeps none of it, and the orders Shopify
	// no longer shows leave until a read with the scope.
	t.Run("a snapshot under another key keeps nothing", func(t *testing.T) {
		s := store()
		f := shopifyFixture(t, "free", s)
		f.run(t, "sync-1")
		f.store.tables["orders"].PrimaryKey = json.RawMessage(`["legacy_id"]`)
		s.mu.Lock()
		s.recent = true
		s.mu.Unlock()
		f.run(t, "sync-2")
		if got := rows(t, f, "orders", "name"); !slices.Equal(got, []string{"#1001", "#1002"}) {
			t.Fatalf("orders = %v", got)
		}
		// The lines keep by the orders, which kept none.
		if got := rows(t, f, "order_lines", "order_id"); slices.Contains(got, "gid://shopify/Order/9") {
			t.Fatalf("order_lines = %v", got)
		}
	})
	t.Run("the change read after the scope is granted reads every order", func(t *testing.T) {
		s := store()
		s.recent = true
		f := shopifyFixture(t, "pro", s)
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || cursor(t, f).AllOrders {
			t.Fatalf("mode = %s, cursor = %s", res.Mode, f.store.connectors["conn-1"].ChangeCursor)
		}
		if got := rows(t, f, "orders", "name"); !slices.Equal(got, []string{"#1001", "#1002"}) {
			t.Fatalf("orders = %v", got)
		}
		// Without the scope a change read follows the orders as any other.
		res := f.run(t, "sync-2")
		if res.Mode != model.ConnectorSyncChanges || slices.Contains(res.Changed, "orders") || cursor(t, f).AllOrders {
			t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
		}
		s.mu.Lock()
		s.recent = false
		s.mu.Unlock()
		res = f.run(t, "sync-3")
		if res.Mode != model.ConnectorSyncChanges || !cursor(t, f).AllOrders {
			t.Fatalf("mode = %s, cursor = %s", res.Mode, f.store.connectors["conn-1"].ChangeCursor)
		}
		if got := rows(t, f, "orders", "name"); !slices.Equal(got, []string{"#0901", "#1001", "#1002"}) {
			t.Fatalf("orders = %v", got)
		}
		if got := rows(t, f, "order_lines", "order_id"); len(got) != 3 {
			t.Fatalf("order_lines = %v", got)
		}
		// The next change read reads only what changed.
		before := len(s.filters)
		f.run(t, "sync-4")
		if got := s.filters[before:]; !slices.ContainsFunc(got, func(f string) bool { return strings.HasPrefix(f, `"updated_at:>='`) }) {
			t.Fatalf("filters = %q", got)
		}
	})
}

// TestShopifyShortOrders runs full reads that Shopify's bulk reads leave
// orders out of through the syncer. An order ordersCount counts and the read
// lacks fails the sync, and the next one reads the orders' tables in full
// again, once a reconcile interval at most; whatever else the two may differ
// in, and a count that fails, leaves the sync a success.
func TestShopifyShortOrders(t *testing.T) {
	// The middle of last month and of the one before: closed whatever the day.
	now := time.Now().UTC()
	last := time.Date(now.Year(), now.Month()-1, 15, 12, 0, 0, 0, time.UTC)
	before := last.AddDate(0, -1, 0)
	open := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	store := func() *shopifyFakeStore {
		return &shopifyFakeStore{
			orders:    map[int]shopifyObject{1: {"#1001", before}, 2: {"#1002", last}, 3: {"#1003", last}},
			customers: map[int]shopifyObject{7: {"Ada", last}},
			products:  map[int]shopifyObject{100: {"Mug", last}},
			shipped:   true, omitted: map[int]bool{3: true}, test: map[int]bool{}, processed: map[int]time.Time{},
		}
	}
	message := "the orders read may be incomplete by month of processed_at: " + last.Format("2006-01") + " (Shopify counts 2, 1 read)"
	// short runs a sync that ends short of an order.
	short := func(t *testing.T, f fixture, id string) Result {
		t.Helper()
		res, err := f.syncer.Run(context.Background(), newSync(id))
		if fl := failure(t, err); !fl.TablesFailed || fl.Permanent || fl.Message != message {
			t.Fatalf("%s: %+v", id, fl)
		}
		f.store.finish(res)
		return res
	}
	// rows are the rows each table of the orders' read holds.
	tables := []string{"orders", "order_lines", "fulfillments", "fulfillment_lines"}
	rows := func(t *testing.T, f fixture) (out []int) {
		for _, table := range tables {
			out = append(out, len(f.snapshotRows(t, table)))
		}
		return out
	}
	// reads counts the bulk reads of every order since it was last asked.
	reads := func(s *shopifyFakeStore) (n int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		n, s.fullOrders = s.fullOrders, 0
		return n
	}

	t.Run("the next sync reads them in full again", func(t *testing.T) {
		s := store()
		f := shopifyFixture(t, "pro", s)
		short(t, f, "sync-1")
		if got := rows(t, f); !slices.Equal(got, []int{2, 2, 2, 2}) {
			t.Fatalf("%v hold %v rows", tables, got)
		}
		s.mu.Lock()
		s.omitted = nil
		s.mu.Unlock()
		// The order has not changed since: no change read brings it.
		if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "orders") {
			t.Fatalf("mode %s, changed %v", res.Mode, res.Changed)
		}
		if got := rows(t, f); !slices.Equal(got, []int{3, 3, 3, 3}) {
			t.Fatalf("%v hold %v rows", tables, got)
		}
		reads(s)
		if f.run(t, "sync-3"); reads(s) != 0 {
			t.Fatal("the orders were read in full again though none was missing")
		}
	})

	t.Run("a count that never agrees repeats once an interval", func(t *testing.T) {
		s := store()
		f := shopifyFixture(t, "pro", s)
		for i, want := range []int{1, 1, 0, 0, 1, 1, 0} {
			if i == 4 { // a day later
				for _, table := range f.store.tables {
					at := table.ReconciledAt.Add(-25 * time.Hour)
					table.ReconciledAt = &at
				}
			}
			id := fmt.Sprint("sync-", i)
			if want == 0 {
				f.run(t, id)
			} else {
				short(t, f, id)
			}
			if got := reads(s); got != want {
				t.Fatalf("%s: %d full reads of the orders, want %d", id, got, want)
			}
			// What changes meanwhile is followed all the same.
			s.mu.Lock()
			s.orders[10+i] = shopifyObject{fmt.Sprint("#", 10+i), time.Now()}
			s.mu.Unlock()
		}
		if got := rows(t, f); !slices.Equal(got, []int{8, 8, 8, 8}) {
			t.Fatalf("%v hold %v rows", tables, got)
		}
	})

	// Each table's full read comes due on its own, but reads the orders whole.
	t.Run("the orders' lines read without them are held against the count too", func(t *testing.T) {
		s := store()
		s.omitted = nil
		f := shopifyFixture(t, "pro", s)
		f.run(t, "sync-1")
		at := f.store.tables["order_lines"].ReconciledAt.Add(-25 * time.Hour)
		f.store.tables["order_lines"].ReconciledAt = &at
		s.mu.Lock()
		s.omitted = map[int]bool{3: true}
		s.mu.Unlock()
		short(t, f, "sync-2")
		if got := rows(t, f); !slices.Equal(got, []int{3, 2, 3, 3}) {
			t.Fatalf("%v hold %v rows", tables, got)
		}
		s.mu.Lock()
		s.omitted = nil
		s.mu.Unlock()
		f.run(t, "sync-3")
		if got := rows(t, f); !slices.Equal(got, []int{3, 3, 3, 3}) {
			t.Fatalf("%v hold %v rows", tables, got)
		}
	})

	// A plan that follows changes reads them in full only when that is due.
	t.Run("a retry reads them in full again after an attempt lost as it published them", func(t *testing.T) {
		s := store()
		s.omitted = nil
		f := shopifyFixture(t, "pro", s)
		f.run(t, "sync-1")
		at := f.store.tables["order_lines"].ReconciledAt.Add(-25 * time.Hour)
		f.store.tables["order_lines"].ReconciledAt = &at
		s.mu.Lock()
		s.omitted = map[int]bool{3: true}
		s.mu.Unlock()
		f.store.fail = func(step string) error {
			if step == "stored order_lines" {
				f.store.leaseOwner = "worker-2"
			}
			return nil
		}
		sync := newSync("sync-2")
		if _, err := f.syncer.Run(context.Background(), sync); failure(t, err).TablesFailed {
			t.Fatalf("Run = %v", err)
		}
		f.store.fail, f.store.leaseOwner, sync.Attempts = nil, "worker-1", 2
		s.mu.Lock()
		s.omitted = nil
		s.mu.Unlock()
		if _, err := f.syncer.Run(context.Background(), sync); err != nil {
			t.Fatal(err)
		}
		if got := rows(t, f); !slices.Equal(got, []int{3, 3, 3, 3}) {
			t.Fatalf("%v hold %v rows", tables, got)
		}
	})

	t.Run("a reclaimed first read without read_all_orders succeeds", func(t *testing.T) {
		s := store()
		s.recent, s.omitted = true, map[int]bool{1: true}
		f := shopifyFixture(t, "pro", s)
		f.store.fail = func(step string) error {
			if step == "table" {
				return fmt.Errorf("attempt stopped before publication")
			}
			return nil
		}
		sync := newSync("sync-1")
		if _, err := f.syncer.Run(context.Background(), sync); err == nil || len(f.store.tables) != 0 {
			t.Fatalf("first attempt: err = %v, published %d tables", err, len(f.store.tables))
		}
		f.store.fail, sync.Attempts, sync.Reclaimed = nil, 2, true
		if _, err := f.syncer.Run(context.Background(), sync); err != nil {
			t.Fatal(err)
		}
		if got := rows(t, f); !slices.Equal(got, []int{2, 2, 2, 2}) {
			t.Fatalf("%v hold %v rows", tables, got)
		}
	})

	t.Run("a reclaimed published read without read_all_orders owes no count", func(t *testing.T) {
		s := store()
		s.recent, s.omitted = true, map[int]bool{1: true}
		f := shopifyFixture(t, "pro", s)
		f.store.fail = func(step string) error {
			if step == "stored orders" {
				f.store.leaseOwner = "worker-2"
			}
			return nil
		}
		sync := newSync("sync-1")
		if _, err := f.syncer.Run(context.Background(), sync); err == nil || f.store.tables["orders"] == nil {
			t.Fatalf("first attempt: err = %v, orders = %v", err, f.store.tables["orders"])
		}
		if f.store.tables["orders"].ReconciledAt == nil {
			t.Error("publishing a read without count access left count debt")
		}
		f.store.fail = func(step string) error {
			if strings.HasPrefix(step, "owed ") {
				t.Errorf("retry without count access marked debt: %s", step)
				return fmt.Errorf("attempt stopped after marking debt")
			}
			return nil
		}
		f.store.leaseOwner, sync.Attempts, sync.Reclaimed = "worker-1", 2, true
		if _, err := f.syncer.Run(context.Background(), sync); err != nil {
			t.Fatal(err)
		}
		if got := rows(t, f); !slices.Equal(got, []int{2, 2, 2, 2}) {
			t.Fatalf("%v hold %v rows", tables, got)
		}
	})

	// The retry reads the same rows, which only Shopify's count can clear.
	for name, edit := range map[string]func(s *shopifyFakeStore){
		"fails": func(s *shopifyFakeStore) {
			s.counts = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) }
		},
		"isn't exact":                 func(s *shopifyFakeStore) { s.atLeast = true },
		"needs a scope it lost since": func(s *shopifyFakeStore) { s.recent = true },
	} {
		t.Run("a retry whose count "+name+" leaves them short", func(t *testing.T) {
			s := store()
			f := shopifyFixture(t, "pro", s)
			sync := newSync("sync-1")
			if _, err := f.syncer.Run(context.Background(), sync); failure(t, err).Message != message {
				t.Fatalf("Run = %v", err)
			}
			s.mu.Lock()
			edit(s)
			s.mu.Unlock()
			sync.Attempts = 2
			if _, err := f.syncer.Run(context.Background(), sync); !failure(t, err).TablesFailed {
				t.Fatalf("Run = %v", err)
			}
		})
	}

	for name, edit := range map[string]func(s *shopifyFakeStore){
		"a count that fails": func(s *shopifyFakeStore) {
			s.counts = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) }
		},
		"a count that isn't exact":            func(s *shopifyFakeStore) { s.atLeast = true },
		"a test order":                        func(s *shopifyFakeStore) { s.test[3] = true },
		"an app without read_all_orders":      func(s *shopifyFakeStore) { s.recent = true },
		"an order of the month still open":    func(s *shopifyFakeStore) { s.orders[3] = shopifyObject{"#1003", open} },
		"an order deleted while the read ran": func(s *shopifyFakeStore) { s.omitted = nil; s.gone = 3 },
		"an old order imported while the read ran": func(s *shopifyFakeStore) {
			s.orders[3] = shopifyObject{"#1003", now}
			s.processed[3] = last
		},
	} {
		t.Run(name+" is no shortfall", func(t *testing.T) {
			s := store()
			edit(s)
			f := shopifyFixture(t, "pro", s)
			f.run(t, "sync-1")
			reads(s)
			if f.run(t, "sync-2"); reads(s) != 0 {
				t.Fatal("the orders were read in full again")
			}
		})
	}

	t.Run("a count past the time a sync has is no shortfall", func(t *testing.T) {
		s := store()
		s.counts = func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
		f := shopifyFixture(t, "pro", s)
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if _, err := f.syncer.Run(ctx, newSync("sync-1")); err != nil || ctx.Err() != nil {
			t.Fatalf("err = %v, the attempt's %v: the count left no time to publish in", err, ctx.Err())
		}
		if got := rows(t, f); !slices.Equal(got, []int{2, 2, 2, 2}) {
			t.Fatalf("%v hold %v rows", tables, got)
		}
	})

	// A test order the read gave hides no order it left out.
	t.Run("a test order read makes up for none", func(t *testing.T) {
		s := store()
		s.orders[4], s.test[4] = shopifyObject{"#1004", last}, true
		short(t, shopifyFixture(t, "pro", s), "sync-1")
	})
}

// TestShopifyLiveSyncs runs the real store of FOUNDRY_LIVE_SHOPIFY
// (connector's TestShopifyLive says its JSON) through the syncer on Pro: a
// full read stores every table it can read, then a note the test writes on
// seeded_details.customer_id (and restores) with the writer app is
// followed by a change read.
// connector's TestShopifyLive, which go test may run at once, tags a
// product instead.
func TestShopifyLiveSyncs(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_SHOPIFY")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_SHOPIFY is not set")
	}
	var account struct {
		Shop           string         `json:"shop"`
		ClientID       string         `json:"client_id"`
		Secret         string         `json:"secret"`
		WriterClientID string         `json:"writer_client_id"`
		WriterSecret   string         `json:"writer_secret"`
		Seeded         map[string]int `json:"seeded"`
		Details        struct {
			CustomerID string `json:"customer_id"`
		} `json:"seeded_details"`
	}
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.Shop == "" || account.Secret == "" {
		t.Fatalf("FOUNDRY_LIVE_SHOPIFY: %v", err)
	}
	settings, _ := json.Marshal(map[string]string{"shop": account.Shop, "client_id": account.ClientID})
	if account.ClientID == "" {
		settings, _ = json.Marshal(map[string]string{"shop": account.Shop})
	}
	f := newFixture(t, "http://unused", "shopify", string(settings), plan{code: "pro"})
	f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{}, connector.S3Options{}, connector.EventsOptions{})
	f.syncer.MaxRows, f.syncer.MaxBytes = 1_000_000, 512<<20
	conn := f.store.connectors["conn-1"]
	var err error
	if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal([]byte(account.Secret), connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	base := "https://" + account.Shop
	// api sends one GraphQL query to the store as the test, retrying a
	// throttle, with the writer app's (else the read app's) own token or
	// one exchanged for its secret.
	clientID, secret := account.ClientID, account.Secret
	if account.WriterSecret != "" {
		clientID, secret = account.WriterClientID, account.WriterSecret
	}
	token := secret
	api := func(query string, variables map[string]any) []byte {
		t.Helper()
		if clientID != "" && token == secret {
			form := url.Values{"grant_type": {"client_credentials"}, "client_id": {clientID}, "client_secret": {secret}}
			res, err := http.PostForm(base+"/admin/oauth/access_token", form)
			if err != nil {
				t.Fatal(err)
			}
			var answer struct {
				AccessToken string `json:"access_token"`
			}
			_ = json.NewDecoder(res.Body).Decode(&answer)
			res.Body.Close()
			if answer.AccessToken == "" {
				t.Fatalf("token exchange: HTTP %d", res.StatusCode)
			}
			token = answer.AccessToken
		}
		payload, _ := json.Marshal(map[string]any{"query": query, "variables": variables})
		for attempt := 0; ; attempt++ {
			req, _ := http.NewRequest(http.MethodPost, base+"/admin/api/2026-10/graphql.json", bytes.NewReader(payload))
			req.Header.Set("X-Shopify-Access-Token", token)
			req.Header.Set("Content-Type", "application/json")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if (res.StatusCode == http.StatusTooManyRequests || bytes.Contains(body, []byte("THROTTLED"))) && attempt < 10 {
				time.Sleep(2 * time.Second)
				continue
			}
			if res.StatusCode >= 300 || bytes.Contains(body, []byte(`"errors"`)) || bytes.Contains(body, []byte(`"userErrors":[{`)) {
				t.Fatalf("HTTP %d: %s", res.StatusCode, body)
			}
			return body
		}
	}

	if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull {
		t.Fatalf("mode = %s", res.Mode)
	}
	for name, least := range account.Seeded {
		if f.store.tables[name] == nil {
			t.Errorf("%s was not stored", name)
			continue
		}
		if got := len(f.snapshotRows(t, name)); got < least {
			t.Errorf("%s holds %d rows, want at least %d", name, got, least)
		}
	}
	if account.Details.CustomerID == "" {
		t.Skip("seeded_details.customer_id is not set")
	}
	var before struct {
		Data struct {
			Customer struct {
				Note string `json:"note"`
			} `json:"customer"`
		} `json:"data"`
	}
	_ = json.Unmarshal(api(`query Note($id: ID!) { customer(id: $id) { note } }`, map[string]any{"id": account.Details.CustomerID}), &before)
	note := fmt.Sprintf("foundry-live-%d", time.Now().UnixNano())
	setNote := func(note string) {
		api(`mutation Note($input: CustomerInput!) { customerUpdate(input: $input) { userErrors { message } } }`,
			map[string]any{"input": map[string]any{"id": account.Details.CustomerID, "note": note}})
	}
	setNote(note)
	t.Cleanup(func() { setNote(before.Data.Customer.Note) })
	deadline := time.Now().Add(3 * time.Minute)
	for i := 2; ; i++ {
		res := f.run(t, fmt.Sprintf("sync-%d", i))
		if res.Mode != model.ConnectorSyncChanges {
			t.Fatalf("mode = %s", res.Mode)
		}
		if slices.ContainsFunc(f.snapshotRows(t, "customers"), func(row string) bool {
			return strings.Contains(row, strconv.Quote(account.Details.CustomerID)) && strings.Contains(row, note)
		}) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the customer's new note never came back")
		}
		time.Sleep(10 * time.Second)
	}
}

// TestPassWriterKeepUnwritten: a full read's writer notes the keys it
// writes once the kind keeps the stored rows it leaves out, and refuses
// that for a keyless table or once rows were written without it.
func TestPassWriterKeepUnwritten(t *testing.T) {
	open := func(t *testing.T, key []string) *passWriter {
		w, err := snapshot.NewWriter(t.TempDir(), 10, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.Close() })
		return &passWriter{Writer: w, key: key}
	}
	pw := open(t, []string{"id"})
	if err := pw.KeepUnwritten(); err != nil {
		t.Fatal(err)
	}
	if err := pw.Write(map[string]any{"id": "a"}); err != nil {
		t.Fatal(err)
	}
	if err := pw.WriteJSON([]byte(`{"id":"b"}`)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		k, _ := snapshot.KeyHash([]string{"id"}, map[string]any{"id": id})
		if _, ok := pw.written[k]; !ok {
			t.Errorf("%s wasn't noted", id)
		}
	}
	// Asking again changes nothing.
	if err := pw.KeepUnwritten(); err != nil || len(pw.written) != 2 {
		t.Fatalf("err = %v, written = %d", err, len(pw.written))
	}
	if err := pw.WriteJSON([]byte(`not json`)); err == nil || pw.err == nil {
		t.Fatal("a malformed row was written")
	}
	if err := open(t, nil).KeepUnwritten(); err == nil {
		t.Fatal("a keyless table keeps its unwritten rows")
	}
	late := open(t, []string{"id"})
	_ = late.Write(map[string]any{"id": "a"})
	if err := late.KeepUnwritten(); err == nil {
		t.Fatal("a read kept its unwritten rows after writing one")
	}
	// A window needs its time and a column; a child its parent keeping rows
	// by a one-column key, and keeps every unwritten row without a parent.
	if err := open(t, []string{"id"}).KeepUnwrittenBefore(time.Time{}, "created_at"); err == nil {
		t.Fatal("a window without a time")
	}
	if err := open(t, []string{"id"}).KeepUnwrittenBefore(time.Now()); err == nil {
		t.Fatal("a window without a column")
	}
	parent := open(t, []string{"id"})
	child := open(t, []string{"id"})
	if err := child.KeepUnwrittenOf(parent, "order_id"); err == nil {
		t.Fatal("a child kept by a parent that keeps nothing")
	}
	_ = parent.KeepUnwritten()
	if err := open(t, []string{"id"}).KeepUnwrittenOf(open(t, []string{"a", "b"}), "order_id"); err == nil {
		t.Fatal("a child kept by a parent of a two-column key")
	}
	if err := child.KeepUnwrittenOf(parent, "order_id"); err != nil || child.parent != parent || child.written == nil {
		t.Fatalf("err = %v", err)
	}
	orphan := open(t, []string{"id"})
	if err := orphan.KeepUnwrittenOf(nil, "order_id"); err != nil || orphan.parent != nil || orphan.written == nil {
		t.Fatalf("err = %v", err)
	}
	// unseen: a window keeps rows before it, by a time or a date, a child
	// those its parent kept.
	window := open(t, []string{"id"})
	_ = window.KeepUnwrittenBefore(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), "created_at", "processed_at")
	for row, want := range map[string]bool{`{"created_at":"2025-12-31T00:00:00Z"}`: true,
		`{"created_at":"2026-02-01T00:00:00Z","processed_at":"2025-06-01T00:00:00Z"}`: true,
		`{"created_at":"2026-02-01T00:00:00Z"}`:                                       false, `{"created_at":null}`: false, `{}`: false,
		// A date is its midnight UTC (Amazon's sales and traffic days).
		`{"created_at":"2025-12-31"}`: true, `{"created_at":"2026-01-01"}`: false, `{"created_at":"31.12.2025"}`: false} {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal([]byte(row), &fields)
		if got, err := window.unseen(fields); err != nil || got != want {
			t.Errorf("unseen(%s) = %v, %v", row, got, err)
		}
	}
	k, _ := snapshot.KeyHash([]string{"id"}, map[string]any{"id": "gid://shopify/Order/9"})
	parent.keptKeys = map[[16]byte]struct{}{k: {}}
	for row, want := range map[string]bool{`{"order_id":"gid://shopify/Order/9"}`: true, `{"order_id":"gid://shopify/Order/1"}`: false, `{}`: false} {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal([]byte(row), &fields)
		if got, err := child.unseen(fields); err != nil || got != want {
			t.Errorf("unseen(%s) = %v, %v", row, got, err)
		}
	}
}

// A sessions report that fails keeps its last snapshot alone: the other
// tables sync.
func TestShopifySessionsFailAlone(t *testing.T) {
	long := time.Now().Add(-48 * time.Hour)
	s := &shopifyFakeStore{orders: map[int]shopifyObject{1: {"#1001", long}}, reports: true}
	f := shopifyFixture(t, "free", s)
	// A short history keeps under the plan's row limit.
	f.store.connectors["conn-1"].Config = json.RawMessage(`{"shop":"acme.myshopify.com","history_start":"` +
		time.Now().UTC().AddDate(0, 0, -40).Format(time.DateOnly) + `"}`)
	f.run(t, "sync-1")
	days := f.store.tables["daily_sessions"].RowCount
	if days != 40 {
		t.Fatalf("daily_sessions = %d rows, want 40", days)
	}
	s.mu.Lock()
	s.broken = true
	s.orders[2] = shopifyObject{"#1002", long}
	s.mu.Unlock()
	if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); err == nil || !strings.Contains(err.Error(), "daily sessions report") {
		t.Fatalf("sync-2 = %v, want the report's failure", err)
	}
	if got := f.store.tables["daily_sessions"].RowCount; got != days {
		t.Fatalf("daily_sessions = %d rows, want the %d kept", got, days)
	}
	if got := f.store.tables["orders"].RowCount; got != 2 {
		t.Fatalf("orders = %d rows", got)
	}
	// So does a report Shopify gives no answer for.
	s.mu.Lock()
	s.broken, s.down = false, true
	s.orders[3] = shopifyObject{"#1003", long}
	s.mu.Unlock()
	if _, err := f.syncer.Run(context.Background(), newSync("sync-3")); err == nil || !strings.Contains(err.Error(), "daily_sessions") {
		t.Fatalf("sync-3 = %v, want the report's failure", err)
	}
	if days, orders := f.store.tables["daily_sessions"].RowCount, f.store.tables["orders"].RowCount; days != 40 || orders != 3 {
		t.Fatalf("daily_sessions = %d rows, orders = %d", days, orders)
	}
}

func TestShopifyDailySalesReplacesCountryKey(t *testing.T) {
	const table = "daily_sales"
	now := time.Now().UTC()
	ordered := now.AddDate(0, 0, -2)
	day := ordered.Format(time.DateOnly)
	s := &shopifyFakeStore{
		orders:  map[int]shopifyObject{1: {"#1001", ordered}},
		reports: true, salesCountry: "DE",
	}
	f := shopifyFixture(t, "pro", s)
	f.syncer.Now = func() time.Time { return now }
	f.store.connectors["conn-1"].Config = json.RawMessage(`{"shop":"acme.myshopify.com","history_start":"` + day + `"}`)

	assertCountry := func(country string) {
		t.Helper()
		rows := f.snapshotRows(t, table)
		if len(rows) != 1 || !strings.Contains(rows[0], `"day":"`+day+`"`) ||
			!strings.Contains(rows[0], `"sales_channel":"Online Store"`) ||
			!strings.Contains(rows[0], `"shipping_country_code":"`+country+`"`) ||
			!strings.Contains(rows[0], `"orders":1`) || !strings.Contains(rows[0], `"total_sales":"19.95"`) {
			t.Fatalf("published %s = %v, want only the %s key for %s with one order and total sales 19.95", table, rows, country, day)
		}
	}
	f.run(t, "sync-1")
	assertCountry("DE")

	s.mu.Lock()
	s.salesCountry = "AT"
	s.mu.Unlock()
	now = now.Add(5 * time.Minute)
	res := f.run(t, "sync-2")
	if res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, table) {
		t.Fatalf("second sync mode = %s, changed = %v, want a changes sync publishing %s", res.Mode, res.Changed, table)
	}
	assertCountry("AT")
}

// A broken report fails its own table; the other reports and the store's
// tables publish, on a first sync too.
func TestShopifySalesReportFailsAlone(t *testing.T) {
	s := &shopifyFakeStore{orders: map[int]shopifyObject{1: {"#1001", time.Now().Add(-48 * time.Hour)}}, reports: true, salesBroken: true}
	f := shopifyFixture(t, "free", s)
	f.store.connectors["conn-1"].Config = json.RawMessage(`{"shop":"acme.myshopify.com","history_start":"` +
		time.Now().UTC().AddDate(0, 0, -40).Format(time.DateOnly) + `"}`)
	if _, err := f.syncer.Run(context.Background(), newSync("sync-1")); err == nil || !strings.Contains(err.Error(), "daily sales report") {
		t.Fatalf("error = %v, want daily_sales alone", err)
	}
	if days, orders := f.store.tables["daily_sessions"].RowCount, f.store.tables["orders"].RowCount; days != 40 || orders != 1 {
		t.Fatalf("daily_sessions = %d rows, orders = %d", days, orders)
	}
}

// TestShopifyFulfillmentLinesAlone runs stores whose fulfillments' lines
// can't be read, or not in the time a sync has, through the syncer: every
// other table publishes, the lines are tried again at their interval rather
// than at every sync, and they are followed once a full read stored them.
func TestShopifyFulfillmentLinesAlone(t *testing.T) {
	const orders = 25
	long := time.Now().Add(-48 * time.Hour)
	store := func() *shopifyFakeStore {
		s := &shopifyFakeStore{orders: map[int]shopifyObject{}, customers: map[int]shopifyObject{7: {"Ada", long}},
			products: map[int]shopifyObject{100: {"Mug", long}}, shipped: true}
		for n := 1; n <= orders; n++ {
			s.orders[n] = shopifyObject{fmt.Sprint("#", n), long}
		}
		return s
	}
	refuse := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) }
	hang := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	const refusal = "table fulfillment_lines can't be synced: Shopify answered HTTP 400; Helix will retry; the other tables synced"
	// count is the rows a table holds, -1 for a table not stored.
	count := func(t *testing.T, f fixture, table string) int {
		if f.store.tables[table] == nil {
			return -1
		}
		return len(f.snapshotRows(t, table))
	}
	// alone runs a sync the lines fail alone: every order is published by it.
	alone := func(t *testing.T, f fixture, id, message string, want int) Result {
		t.Helper()
		res, err := f.syncer.Run(context.Background(), newSync(id))
		if fl := failure(t, err); !fl.TablesFailed || fl.Permanent || fl.Message != message {
			t.Fatalf("%s: %+v", id, fl)
		}
		if got := count(t, f, "orders"); got != want {
			t.Fatalf("%s: %d orders, want %d", id, got, want)
		}
		return res
	}
	// answer changes what the store answers the lines with, and says how many were asked for since.
	answer := func(s *shopifyFakeStore, lines func(http.ResponseWriter, *http.Request)) int {
		s.mu.Lock()
		defer s.mu.Unlock()
		reads := s.lineReads
		s.lines, s.lineReads = lines, 0
		return reads
	}
	edit := func(s *shopifyFakeStore, n int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.orders[n] = shopifyObject{fmt.Sprint("#", n), time.Now()}
	}

	t.Run("a first sync, then their interval, then what changed", func(t *testing.T) {
		s := store()
		s.lines = refuse
		f := shopifyFixture(t, "pro", s)
		at := time.Now()
		f.syncer.Now = func() time.Time { return at }
		if res := alone(t, f, "sync-1", refusal, orders); res.Mode != model.ConnectorSyncFull {
			t.Fatalf("mode = %s", res.Mode)
		}
		want := orders
		for i, step := range []struct {
			after  time.Duration
			failed bool
		}{{5 * time.Minute, false}, {time.Hour, true}, {5 * time.Minute, false}, {22 * time.Hour, false}, {2 * time.Hour, true}} {
			at = at.Add(step.after)
			want++
			edit(s, want)
			answer(s, refuse)
			id := fmt.Sprint("sync-1", i)
			if step.failed {
				alone(t, f, id, refusal, want)
			} else if res := f.run(t, id); res.Mode != model.ConnectorSyncChanges || count(t, f, "orders") != want {
				t.Fatalf("%s: mode %s, %d orders, want %d", id, res.Mode, count(t, f, "orders"), want)
			}
			if reads := answer(s, refuse); (reads > 0) != step.failed || count(t, f, "fulfillment_lines") != -1 {
				t.Fatalf("%s: %d line reads, %d stored", id, reads, count(t, f, "fulfillment_lines"))
			}
		}
		at = at.Add(25 * time.Hour)
		answer(s, nil)
		f.run(t, "sync-20")
		if got := count(t, f, "fulfillment_lines"); got != want {
			t.Fatalf("%d lines, want %d", got, want)
		}
		// Stored, they are followed: what changed alone is read.
		at = at.Add(5 * time.Minute)
		want++
		edit(s, want)
		answer(s, nil)
		if res := f.run(t, "sync-21"); res.Mode != model.ConnectorSyncChanges || count(t, f, "fulfillment_lines") != want {
			t.Fatalf("mode %s, %d lines, want %d", res.Mode, count(t, f, "fulfillment_lines"), want)
		}
		// The orders this test edited changed within the cursor's overlap.
		if reads := answer(s, nil); reads == 0 || reads >= orders {
			t.Fatalf("%d fulfillments' lines were read again", reads)
		}
	})

	t.Run("the first sync of a connection from before them", func(t *testing.T) {
		s := store()
		f := shopifyFixture(t, "pro", s)
		f.run(t, "sync-1")
		added := []string{"fulfillment_lines", "order_journeys", "abandoned_checkouts", "abandoned_checkout_lines"}
		var cursor map[string]any
		if err := json.Unmarshal(f.store.connectors["conn-1"].ChangeCursor, &cursor); err != nil {
			t.Fatal(err)
		}
		for _, table := range added {
			delete(f.store.tables, table)
			delete(cursor["tables"].(map[string]any), table)
		}
		f.store.connectors["conn-1"].ChangeCursor, _ = json.Marshal(cursor)
		edit(s, orders+1)
		answer(s, refuse)
		alone(t, f, "sync-2", refusal, orders+1)
		for _, table := range added[1:] {
			if count(t, f, table) == -1 {
				t.Errorf("%s was not stored", table)
			}
		}
		answer(s, refuse)
		edit(s, orders+2)
		if res := f.run(t, "sync-3"); res.Mode != model.ConnectorSyncChanges || count(t, f, "orders") != orders+2 || answer(s, nil) != 0 {
			t.Fatalf("the next sync: mode %s, %d orders", res.Mode, count(t, f, "orders"))
		}
	})

	t.Run("a first read past the time a sync has", func(t *testing.T) {
		s := store()
		s.lines = hang
		f := shopifyFixture(t, "pro", s)
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		_, err := f.syncer.Run(ctx, newSync("sync-1"))
		if fl := failure(t, err); !fl.TablesFailed || fl.Permanent || !strings.Contains(fl.Message, "reading the lines of 25 fulfillments takes longer than a sync has left") {
			t.Fatalf("%+v", fl)
		}
		if count(t, f, "orders") != orders || count(t, f, "fulfillments") != orders || count(t, f, "products") != 1 || count(t, f, "fulfillment_lines") != -1 {
			t.Fatalf("tables %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
	})

	t.Run("on Free, every sync", func(t *testing.T) {
		s := store()
		s.lines = refuse
		f := shopifyFixture(t, "free", s)
		for _, id := range []string{"sync-1", "sync-2"} {
			alone(t, f, id, refusal, orders)
		}
	})

	t.Run("stored ones keep what they hold while a change read fails", func(t *testing.T) {
		s := store()
		f := shopifyFixture(t, "pro", s)
		f.run(t, "sync-1")
		edit(s, orders+1)
		answer(s, refuse)
		if res := alone(t, f, "sync-2", refusal, orders+1); res.Mode != model.ConnectorSyncChanges {
			t.Fatalf("mode = %s", res.Mode)
		}
		if got := count(t, f, "fulfillment_lines"); got != orders {
			t.Fatalf("%d lines, want the %d stored", got, orders)
		}
		// They aren't read in full again for each change read that fails.
		edit(s, orders+2)
		answer(s, refuse)
		f.run(t, "sync-3")
		if reads, got := answer(s, nil), count(t, f, "fulfillment_lines"); reads == 0 || reads >= orders || got != orders || count(t, f, "orders") != orders+2 {
			t.Fatalf("%d line reads, %d stored, %d orders", reads, got, count(t, f, "orders"))
		}
		// The first that works takes in what the others missed.
		f.run(t, "sync-4")
		if reads, got := answer(s, nil), count(t, f, "fulfillment_lines"); reads >= orders || got != orders+2 {
			t.Fatalf("%d line reads, %d stored, want %d", reads, got, orders+2)
		}
	})
}

// TestShopifySalesWhenAsked: the sales table is there only while the settings
// ask for it, and a store with more sales than a table may hold fails it
// alone, without reading the store twice.
func TestShopifySalesWhenAsked(t *testing.T) {
	const orders = 25
	long := time.Now().Add(-48 * time.Hour)
	store := func(sales int) *shopifyFakeStore {
		s := &shopifyFakeStore{orders: map[int]shopifyObject{}, sales: sales}
		for n := 1; n <= orders; n++ {
			s.orders[n] = shopifyObject{fmt.Sprint("#", n), long}
		}
		return s
	}
	count := func(f fixture, table string) int {
		if f.store.tables[table] == nil {
			return -1
		}
		return int(f.store.tables[table].RowCount)
	}
	// choose is an edit of the connection's settings: what it runs is a full sync.
	choose := func(f fixture, id string, sales bool) *model.ConnectorSync {
		f.store.connectors["conn-1"].Config, _ = json.Marshal(connector.ShopifySettings{Shop: "acme.myshopify.com", Sales: sales})
		sync := newSync(id)
		sync.Mode = model.ConnectorSyncFull
		return sync
	}
	edit := func(s *shopifyFakeStore, n int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.orders[n] = shopifyObject{fmt.Sprint("#", n), time.Now()}
	}
	// reads are the bulk reads since it was last asked.
	reads := func(s *shopifyFakeStore) int {
		s.mu.Lock()
		defer s.mu.Unlock()
		n := len(s.files)
		s.files = nil
		return n
	}

	t.Run("on, then followed, then off", func(t *testing.T) {
		s := store(2)
		f := shopifyFixture(t, "pro", s)
		f.run(t, "sync-1")
		if count(f, "orders") != orders || count(f, "sales") != -1 {
			t.Fatalf("off: %d orders, %d sales", count(f, "orders"), count(f, "sales"))
		}
		if _, err := f.syncer.Run(context.Background(), choose(f, "sync-2", true)); err != nil {
			t.Fatal(err)
		}
		if count(f, "sales") != 2*orders || count(f, "refund_lines") != 0 {
			t.Fatalf("on: %d sales, %d refund lines", count(f, "sales"), count(f, "refund_lines"))
		}
		edit(s, orders+1)
		if res := f.run(t, "sync-3"); res.Mode != model.ConnectorSyncChanges || count(f, "sales") != 2*orders+2 {
			t.Fatalf("a change read: mode %s, %d sales", res.Mode, count(f, "sales"))
		}
		if len(s.filters) == 0 {
			t.Fatal("a change read filtered nothing")
		}
		if _, err := f.syncer.Run(context.Background(), choose(f, "sync-4", false)); err != nil {
			t.Fatal(err)
		}
		if count(f, "sales") != -1 || count(f, "orders") != orders+1 {
			t.Fatalf("off again: %d sales, %d orders", count(f, "sales"), count(f, "orders"))
		}
		if cursor := string(f.store.connectors["conn-1"].ChangeCursor); strings.Contains(cursor, "sales") {
			t.Fatalf("off again: cursor %s", cursor)
		}
	})

	t.Run("more than a table may hold", func(t *testing.T) {
		s := store(5)
		f := shopifyFixture(t, "pro", s)
		at := time.Now()
		f.syncer.Now = func() time.Time { return at }
		f.run(t, "sync-1")
		without := reads(s)
		alone := func(id string, want int) {
			t.Helper()
			sync := newSync(id)
			if id == "sync-2" {
				sync = choose(f, id, true)
			}
			_, err := f.syncer.Run(context.Background(), sync)
			if fl := failure(t, err); !fl.TablesFailed || fl.Permanent ||
				fl.Message != "table sales has more than 100 rows, the most one table may hold; the other tables synced" {
				t.Fatalf("%s: %+v", id, fl)
			}
			if count(f, "orders") != want || count(f, "sales") != -1 {
				t.Fatalf("%s: %d orders, want %d, %d sales", id, count(f, "orders"), want, count(f, "sales"))
			}
		}
		edit(s, orders+1)
		alone("sync-2", orders+1)
		if got := reads(s); got != without {
			t.Fatalf("%d bulk reads, want the %d of a sync without sales", got, without)
		}
		// The other tables are followed meanwhile, and sales wait a day.
		at = at.Add(5 * time.Minute)
		edit(s, orders+2)
		if res := f.run(t, "sync-3"); res.Mode != model.ConnectorSyncChanges || count(f, "orders") != orders+2 || count(f, "sales") != -1 {
			t.Fatalf("mode %s, %d orders, %d sales", res.Mode, count(f, "orders"), count(f, "sales"))
		}
		at = at.Add(25 * time.Hour)
		alone("sync-4", orders+2)
		// A store that shrank under the limit has them a day later.
		s.mu.Lock()
		s.sales = 1
		s.mu.Unlock()
		at = at.Add(25 * time.Hour)
		if f.run(t, "sync-5"); count(f, "sales") != orders+2 {
			t.Fatalf("%d sales, want %d", count(f, "sales"), orders+2)
		}
	})

	t.Run("on Free, every sync", func(t *testing.T) {
		s := store(5)
		f := shopifyFixture(t, "free", s)
		for _, id := range []string{"sync-1", "sync-2"} {
			if _, err := f.syncer.Run(context.Background(), choose(f, id, true)); !failure(t, err).TablesFailed || count(f, "orders") != orders {
				t.Fatalf("%s: %v, %d orders", id, err, count(f, "orders"))
			}
		}
	})
}

// TestShopifyBalancesChangeOnlyWithTheirAmounts: payments_balances is read
// whole on every sync, and one that finds the balances it holds is no
// change, which would refresh every ontology that reads it.
func TestShopifyBalancesChangeOnlyWithTheirAmounts(t *testing.T) {
	const table = "payments_balances"
	for _, code := range []string{"free", "pro"} {
		t.Run(code, func(t *testing.T) {
			s := &shopifyFakeStore{balances: `[{"amount":"0.00","currencyCode":"USD"},{"amount":"12.50","currencyCode":"EUR"}]`}
			f := shopifyFixture(t, code, s)
			if res := f.run(t, "sync-1"); !slices.Contains(res.Changed, table) || len(f.snapshotRows(t, table)) != 2 {
				t.Fatalf("the first read changed %v and stored %v", res.Changed, f.snapshotRows(t, table))
			}
			if res := f.run(t, "sync-2"); slices.Contains(res.Changed, table) {
				t.Fatalf("the same balances changed %v", res.Changed)
			}
			s.mu.Lock()
			s.balances = `[{"amount":"7.25","currencyCode":"USD"}]`
			s.mu.Unlock()
			res := f.run(t, "sync-3")
			if rows := f.snapshotRows(t, table); !slices.Contains(res.Changed, table) || len(rows) != 1 || !strings.Contains(rows[0], `"amount":"7.25"`) {
				t.Fatalf("a new balance changed %v and stored %v", res.Changed, rows)
			}
		})
	}
}

// Balances Shopify gives no whole list of keep their last snapshot alone:
// the orders sync, and the next list read replaces them.
func TestShopifyBalancesFailAlone(t *testing.T) {
	const table = "payments_balances"
	long := time.Now().Add(-48 * time.Hour)
	for _, code := range []string{"free", "pro"} {
		t.Run(code, func(t *testing.T) {
			s := &shopifyFakeStore{orders: map[int]shopifyObject{1: {"#1001", long}}, balances: "null"}
			f := shopifyFixture(t, code, s)
			alone := func(id string, orders int64) {
				t.Helper()
				_, err := f.syncer.Run(context.Background(), newSync(id))
				if fl := failure(t, err); fl.Permanent || !fl.TablesFailed || !strings.Contains(fl.Message, "table "+table) {
					t.Fatalf("%s: %+v", id, fl)
				}
				if got := f.store.tables["orders"].RowCount; got != orders {
					t.Fatalf("%s: orders = %d rows, want %d", id, got, orders)
				}
			}
			set := func(balances string, order int) {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.balances, s.orders[order] = balances, shopifyObject{fmt.Sprint("#100", order), time.Now()}
			}
			alone("sync-1", 1)
			set(`[{"amount":"12.50","currencyCode":"EUR"}]`, 2)
			f.run(t, "sync-2")
			held := f.snapshotRows(t, table)
			set("null", 3)
			alone("sync-3", 3)
			if got := f.snapshotRows(t, table); len(held) != 1 || !slices.Equal(got, held) {
				t.Fatalf("balances = %v, want %v kept", got, held)
			}
		})
	}
}

// TestShopifyBalanceHistory syncs over several days on one moved clock: the
// day's last amount of each currency replaces the ones before it, earlier
// days stay through change reads and full reads alike, a day without a sync
// has no row, nor has a currency the answer leaves out, and a read that
// fails leaves the history as it was. payments_balances stays what the last
// read said.
func TestShopifyBalanceHistory(t *testing.T) {
	const table, current = "payments_balance_history", "payments_balances"
	for _, code := range []string{"free", "pro"} {
		t.Run(code, func(t *testing.T) {
			s := &shopifyFakeStore{balances: `[{"amount":"10.00","currencyCode":"USD"},{"amount":"9007199254740993.01","currencyCode":"EUR"}]`}
			f := shopifyFixture(t, code, s)
			synctest.Test(t, func(t *testing.T) {
				start := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
				at := func(day, hour int) {
					time.Sleep(time.Until(start.AddDate(0, 0, day-1).Add(time.Duration(hour-9) * time.Hour)))
				}
				set := func(balances string) {
					s.mu.Lock()
					defer s.mu.Unlock()
					s.balances = balances
				}
				rows := func(name string) []string {
					t.Helper()
					var out []string
					if stored := f.store.tables[name]; stored == nil || stored.RowCount == 0 {
						return nil
					}
					for _, raw := range f.snapshotRows(t, name) {
						var r map[string]any
						if err := json.Unmarshal([]byte(raw), &r); err != nil {
							t.Fatal(err)
						}
						if day, ok := r["day"]; ok && r["id"] != fmt.Sprint(day, ":", r["currency_code"]) {
							t.Fatalf("a row of %s is keyed %v", name, r)
						}
						out = append(out, fmt.Sprint(r["id"], " ", r["amount"]))
					}
					slices.Sort(out)
					return out
				}
				want := func(changed bool, res Result, history []string, now ...string) {
					t.Helper()
					if got := rows(table); !slices.Equal(got, history) {
						t.Fatalf("history = %q, want %q", got, history)
					}
					if got := rows(current); !slices.Equal(got, now) {
						t.Fatalf("balances = %q, want %q", got, now)
					}
					if slices.Contains(res.Changed, table) != changed {
						t.Fatalf("changed = %v, the history among them: want %v", res.Changed, changed)
					}
				}
				const big = "EUR 9007199254740993.01"
				first := []string{"2026-11-01:" + big, "2026-11-01:USD 10.00"}

				at(1, 9)
				want(true, f.run(t, "sync-1"), first, big, "USD 10.00")
				if s.balanceReads != 1 {
					t.Fatalf("the balances were read %d times, want once for both tables", s.balanceReads)
				}
				// The same amounts later that day change nothing.
				at(1, 15)
				want(false, f.run(t, "sync-2"), first, big, "USD 10.00")
				// A new amount that day takes the day's row's place.
				set(`[{"amount":"0.00","currencyCode":"USD"},{"amount":"9007199254740993.01","currencyCode":"EUR"}]`)
				at(1, 23)
				first[1] = "2026-11-01:USD 0.00"
				want(true, f.run(t, "sync-3"), first, big, "USD 0.00")
				if b := f.store.batches[table]; len(b) != 2 || b[1].Updates != 1 || b[1].Inserts != 0 || b[1].Deletes != 0 {
					t.Fatalf("the new amount's batch: %+v", b[len(b)-1])
				}
				// The next UTC day has rows of its own, though no amount moved.
				at(2, 0)
				second := append(slices.Clone(first), "2026-11-02:"+big, "2026-11-02:USD 0.00")
				res := f.run(t, "sync-4")
				want(true, res, second, big, "USD 0.00")
				if slices.Contains(res.Changed, current) {
					t.Fatalf("the same balances changed %v", res.Changed)
				}
				// A currency the answer leaves out has no row on day 4, and
				// keeps the days it was read; day 3 had no sync.
				set(`[{"amount":"-7.255","currencyCode":"USD"}]`)
				at(4, 9)
				fourth := append(slices.Clone(second), "2026-11-04:USD -7.255")
				want(true, f.run(t, "sync-5"), fourth, "USD -7.255")
				// One left out later that day keeps the day's row, and none
				// has a row the day after.
				set("[]")
				at(4, 15)
				want(false, f.run(t, "sync-6"), fourth)
				at(5, 9)
				want(false, f.run(t, "sync-7"), fourth)
				// Reads Shopify answers badly, and one it takes the scope from.
				for i, bad := range []string{"null", `[{"amount":"1.00","currencyCode":"USD"},{"amount":"NaN","currencyCode":"EUR"}]`, ""} {
					set(bad)
					at(6+i, 9)
					res, err := f.syncer.Run(context.Background(), newSync(fmt.Sprint("sync-bad-", i)))
					fl := failure(t, err)
					if fl.Permanent || !fl.TablesFailed || !strings.Contains(fl.Message, "table "+table+" ") || !strings.Contains(fl.Message, "table "+current+" ") {
						t.Fatalf("balances %q: %+v", bad, fl)
					}
					want(false, res, fourth)
				}
				// A full read after all that keeps every day, too.
				set(`[{"amount":"3.10","currencyCode":"USD"}]`)
				at(9, 9)
				full := newSync("sync-full")
				full.Mode = model.ConnectorSyncFull
				res, err := f.syncer.Run(context.Background(), full)
				if err != nil || res.Mode != model.ConnectorSyncFull {
					t.Fatalf("mode = %s, %v", res.Mode, err)
				}
				want(true, res, append(slices.Clone(fourth), "2026-11-09:USD 3.10"), "USD 3.10")
			})
		})
	}
}

// A connection moved to another store keeps none of the first store's days,
// and the new store's days stay from then on.
func TestShopifyBalanceHistoryOtherStore(t *testing.T) {
	const table = "payments_balance_history"
	s := &shopifyFakeStore{balances: `[{"amount":"10.00","currencyCode":"USD"},{"amount":"20.00","currencyCode":"EUR"}]`}
	f := shopifyFixture(t, "pro", s)
	synctest.Test(t, func(t *testing.T) {
		f.run(t, "sync-1")
		if got := len(f.snapshotRows(t, table)); got != 2 {
			t.Fatalf("%d rows, want 2", got)
		}
		s.mu.Lock()
		s.shop, s.balances = 2, `[{"amount":"3.00","currencyCode":"USD"}]`
		s.mu.Unlock()
		for i, id := range []string{"sync-2", "sync-3"} {
			moved := newSync(id)
			moved.Mode = model.ConnectorSyncFull
			if _, err := f.syncer.Run(context.Background(), moved); err != nil {
				t.Fatal(err)
			}
			got := f.snapshotRows(t, table)
			for _, row := range got {
				if !strings.Contains(row, `"shop_id":"gid://shopify/Shop/2"`) {
					t.Fatalf("%s: another store's row: %s", id, row)
				}
			}
			if len(got) != i+1 {
				t.Fatalf("%s: rows = %q, want %d", id, got, i+1)
			}
			time.Sleep(24 * time.Hour)
		}
	})
}

// A connection that synced before the history was read takes it up at its
// next sync, a change read, with no other table's rows moved.
func TestShopifyBalanceHistoryJoins(t *testing.T) {
	const table = "payments_balance_history"
	s := &shopifyFakeStore{orders: map[int]shopifyObject{1: {"#1001", time.Now().Add(-48 * time.Hour)}}, balances: `[{"amount":"12.50","currencyCode":"EUR"}]`}
	f := shopifyFixture(t, "pro", s)
	f.run(t, "sync-1")
	delete(f.store.tables, table)
	res := f.run(t, "sync-2")
	if res.Mode != model.ConnectorSyncChanges || !slices.Equal(res.Changed, []string{table}) || len(f.snapshotRows(t, table)) != 1 {
		t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
	}
}

// TestShopifyLatePayout: a balance transaction given its payout 45 days
// after its date is past the 30 days a change read reads again, and the full
// read the table is owed each day brings the payout.
func TestShopifyLatePayout(t *testing.T) {
	const table = "balance_transactions"
	s := &shopifyFakeStore{balances: "[]"}
	f := shopifyFixture(t, "pro", s)
	synctest.Test(t, func(t *testing.T) {
		s.paid = map[int]shopifyObject{1: {"", time.Now()}}
		// whole says the sync's last read of the transactions had no filter.
		sync := func(id, payout string, mode model.ConnectorSyncMode, whole bool) {
			t.Helper()
			res := f.run(t, id)
			var row map[string]any
			if rows := f.snapshotRows(t, table); len(rows) != 1 || json.Unmarshal([]byte(rows[0]), &row) != nil {
				t.Fatalf("%s: rows = %q", id, rows)
			}
			if got := fmt.Sprint(row["payout_id"], " ", row["payout_status"]); res.Mode != mode || got != payout {
				t.Fatalf("%s: a %s sync, payout %s, want a %s one, %s", id, res.Mode, got, mode, payout)
			}
			if last := s.lastPaid; whole != !strings.Contains(last, "processed_at") {
				t.Fatalf("%s: the last read of the transactions was %s", id, last)
			}
		}
		const none, paid = "<nil> <nil>", "gid://shopify/ShopifyPaymentsPayout/9 PAID"
		sync("sync-1", none, model.ConnectorSyncFull, true)
		time.Sleep(45 * 24 * time.Hour)
		sync("sync-2", none, model.ConnectorSyncChanges, true)
		s.mu.Lock()
		s.paid[1] = shopifyObject{"9", s.paid[1].at}
		s.mu.Unlock()
		time.Sleep(time.Hour)
		sync("sync-3", none, model.ConnectorSyncChanges, false)
		time.Sleep(24 * time.Hour)
		sync("sync-4", paid, model.ConnectorSyncChanges, true)
	})
}

// TestShopifyShipmentLinesFailAlone runs inventory transfers through the
// syncer: shipment lines that can't be read keep their last rows while the
// orders and transfers publish, and ones that didn't change leave no change.
func TestShopifyShipmentLinesFailAlone(t *testing.T) {
	const table = "inventory_shipment_lines"
	const received = `{"__typename":"InventoryShipmentLineItem","id":"gid://shopify/InventoryShipmentLineItem/1",` +
		`"quantity":10,"acceptedQuantity":4,"__parentId":"gid://shopify/InventoryShipment/1"}`
	unread := strings.Replace(received, "InventoryShipment/1", "InventoryShipment/2", 1)
	// A line the failing reads write first, told apart from the held one.
	changed := strings.NewReplacer("LineItem/1", "LineItem/2", `"acceptedQuantity":4`, `"acceptedQuantity":7`).Replace(received)
	for _, code := range []string{"free", "pro"} {
		t.Run(code, func(t *testing.T) {
			s := &shopifyFakeStore{orders: map[int]shopifyObject{1: {"#1001", time.Now().Add(-48 * time.Hour)}}, shipmentLines: unread}
			f := shopifyFixture(t, code, s)
			set := func(lines string, order int) {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.shipmentLines, s.orders[order] = lines, shopifyObject{fmt.Sprint("#100", order), time.Now()}
			}
			alone := func(id string, orders int64) {
				t.Helper()
				_, err := f.syncer.Run(context.Background(), newSync(id))
				if fl := failure(t, err); fl.Permanent || !fl.TablesFailed || !strings.Contains(fl.Message, "table "+table) {
					t.Fatalf("%s: %+v", id, fl)
				}
				if got := f.store.tables["orders"].RowCount; got != orders {
					t.Fatalf("%s: orders = %d rows, want %d", id, got, orders)
				}
				for _, name := range []string{"inventory_transfers", "inventory_transfer_lines"} {
					if got := f.snapshotRows(t, name); len(got) != 1 {
						t.Fatalf("%s: %s = %v, want one row", id, name, got)
					}
				}
			}
			alone("sync-1", 1)
			set(received, 2)
			f.run(t, "sync-2")
			held := f.snapshotRows(t, table)
			if len(held) != 1 || !strings.Contains(held[0], "gid://shopify/InventoryTransfer/1") {
				t.Fatalf("%s = %v", table, held)
			}
			if res := f.run(t, "sync-3"); slices.Contains(res.Changed, table) {
				t.Fatalf("the same lines changed %v", res.Changed)
			}
			set(changed+"\n"+unread, 3)
			alone("sync-4", 3)
			if got := f.snapshotRows(t, table); !slices.Equal(got, held) {
				t.Fatalf("%s = %v, want %v kept", table, got, held)
			}
			// One line is in the file, and one more Shopify counts is not.
			set(changed, 4)
			s.mu.Lock()
			s.lostShipmentLines = 1
			s.mu.Unlock()
			alone("sync-5", 4)
			if got := f.snapshotRows(t, table); !slices.Equal(got, held) {
				t.Fatalf("%s = %v, want %v kept from a file short of one", table, got, held)
			}
		})
	}
}

// TestShopifyGiftCardTransactionsFailAlone runs a gift card's transactions
// through the syncer: ones that can't be read keep their last rows while the
// cards and orders publish, and ones that didn't change leave no change.
func TestShopifyGiftCardTransactionsFailAlone(t *testing.T) {
	const table = "gift_card_transactions"
	const spent = `{"__typename":"GiftCardDebitTransaction","id":"gid://shopify/GiftCardDebitTransaction/2",` +
		`"amount":{"amount":"-30.00","currencyCode":"EUR"},"__parentId":"gid://shopify/GiftCard/1"}`
	const unread = `{"__typename":"GiftCardOtherTransaction","id":"gid://shopify/GiftCardOtherTransaction/3","__parentId":"gid://shopify/GiftCard/1"}`
	for _, code := range []string{"free", "pro"} {
		t.Run(code, func(t *testing.T) {
			s := &shopifyFakeStore{orders: map[int]shopifyObject{1: {"#1001", time.Now().Add(-48 * time.Hour)}}, giftCards: unread}
			f := shopifyFixture(t, code, s)
			set := func(giftCards string, order int) {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.giftCards, s.orders[order] = giftCards, shopifyObject{fmt.Sprint("#100", order), time.Now()}
			}
			alone := func(id string, orders int64) {
				t.Helper()
				_, err := f.syncer.Run(context.Background(), newSync(id))
				if fl := failure(t, err); fl.Permanent || !fl.TablesFailed || !strings.Contains(fl.Message, "table "+table) {
					t.Fatalf("%s: %+v", id, fl)
				}
				if got := f.store.tables["orders"].RowCount; got != orders || len(f.snapshotRows(t, "gift_cards")) != 1 {
					t.Fatalf("%s: orders = %d rows, want %d, and the gift card", id, got, orders)
				}
			}
			alone("sync-1", 1)
			set(spent, 2)
			f.run(t, "sync-2")
			held := f.snapshotRows(t, table)
			if len(held) != 1 || !strings.Contains(held[0], "gid://shopify/GiftCard/1") {
				t.Fatalf("%s = %v", table, held)
			}
			if res := f.run(t, "sync-3"); slices.Contains(res.Changed, table) {
				t.Fatalf("the same transactions changed %v", res.Changed)
			}
			set(unread, 3)
			alone("sync-4", 3)
			if got := f.snapshotRows(t, table); !slices.Equal(got, held) {
				t.Fatalf("%s = %v, want %v kept", table, got, held)
			}
			// Every card is in the file, but none of the transactions is.
			set(" ", 4)
			s.mu.Lock()
			s.lostTransactions = 1
			s.mu.Unlock()
			alone("sync-5", 4)
			if got := f.snapshotRows(t, table); !slices.Equal(got, held) {
				t.Fatalf("%s = %v, want %v kept from a file without them", table, got, held)
			}
		})
	}
}

// TestShopifyBundles takes a store's bundles through the syncer. A connection
// that synced before they were read takes them up at its next sync, with no
// other table's rows moved, and a component added, changed or taken out shows
// at the next one, though its product's updated_at never moves. Components
// that can't be read keep their last rows, and the variants publish.
func TestShopifyBundles(t *testing.T) {
	const table = "product_variant_components"
	for _, code := range []string{"free", "pro"} {
		t.Run(code, func(t *testing.T) {
			long := time.Now().Add(-48 * time.Hour)
			s := &shopifyFakeStore{products: map[int]shopifyObject{1: {"Gift set", long}, 2: {"Mug", long}, 3: {"Cap", long}},
				components: map[string]int{"1 2": 2, "1 3": 1}}
			f := shopifyFixture(t, code, s)
			set := func(components map[string]int) {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.components = components
			}
			held := func(rows ...string) {
				t.Helper()
				var got []string
				if f.store.tables[table].RowCount > 0 {
					for _, raw := range f.snapshotRows(t, table) {
						got = append(got, strings.NewReplacer("gid://shopify/ProductVariantComponent/", "", "gid://shopify/ProductVariant/", "", `"`, "").Replace(raw))
					}
				}
				if slices.Sort(got); !slices.Equal(got, rows) {
					t.Fatalf("components = %q, want %q", got, rows)
				}
			}
			want := func(rows ...string) {
				t.Helper()
				held(rows...)
				if got := f.snapshotRows(t, "product_variants"); len(got) != 3 {
					t.Fatalf("product_variants = %v, want 3", got)
				}
			}
			row := func(bundle, component, quantity int) string {
				return fmt.Sprintf("{component_variant_id:%d,id:%d%d,product_variant_id:%d,quantity:%d}", component, bundle, component, bundle, quantity)
			}
			sync := func(id string, changed bool) {
				t.Helper()
				res := f.run(t, id)
				if follows := id != "sync-1" && code == "pro"; follows != (res.Mode == model.ConnectorSyncChanges) {
					t.Fatalf("%s: mode = %s", id, res.Mode)
				}
				if id != "sync-1" && !slices.Equal(res.Changed, map[bool][]string{true: {table}}[changed]) {
					t.Fatalf("%s: changed = %v, the components among them: want %v", id, res.Changed, changed)
				}
			}
			sync("sync-1", true)
			delete(f.store.tables, table)
			sync("sync-joins", true)
			want(row(1, 2, 2), row(1, 3, 1))
			sync("sync-same", false)
			set(map[string]int{"1 2": 5, "3 2": 1})
			sync("sync-edited", true)
			want(row(1, 2, 5), row(3, 2, 1))

			// A table stored before it had the components' ids, in its rows, its
			// columns or its key, by a bundle that now holds one variant three times.
			old := f.snapshotRows(t, table)
			for i, raw := range old {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(raw), &fields); err != nil || fields["id"] == nil {
					t.Fatalf("row = %s, %v", raw, err)
				}
				delete(fields, "id")
				b, _ := json.Marshal(fields)
				old[i] = string(b)
			}
			f.storeRows(table, old)
			var columns []connector.Column
			if err := json.Unmarshal(f.store.tables[table].Columns, &columns); err != nil {
				t.Fatal(err)
			}
			columns = slices.DeleteFunc(columns, func(c connector.Column) bool { return c.Name == "id" })
			f.store.tables[table].Columns, _ = json.Marshal(columns)
			f.store.tables[table].PrimaryKey = json.RawMessage(`["product_variant_id","component_variant_id"]`)
			set(map[string]int{"1 2": 1, "1 2 1": 1, "1 2 2": 1, "3 2": 1})
			sync("sync-positions", true)
			position := func(id string) string {
				return strings.Replace(row(1, 2, 1), "id:12,", "id:"+id+",", 1)
			}
			want(position("12"), position("121"), position("122"), row(3, 2, 1))
			if key := string(f.store.tables[table].PrimaryKey); key != `["product_variant_id","component_variant_id","id"]` {
				t.Fatalf("key = %s", key)
			}
			sync("sync-positions-same", false)
			set(map[string]int{"1 2": 5, "3 2": 1})
			sync("sync-position-out", true)
			want(row(1, 2, 5), row(3, 2, 1))

			for name, broken := range map[string]func(){
				"denied":     func() { s.deniedComponents = true },
				"no variant": func() { s.components = map[string]int{"1 2": 7, "1 3": 0} },
			} {
				s.mu.Lock()
				broken()
				s.products[4] = shopifyObject{"Bowl", time.Now()}
				s.mu.Unlock()
				_, err := f.syncer.Run(context.Background(), newSync("sync-"+name))
				if fl := failure(t, err); fl.Permanent || !fl.TablesFailed || !strings.Contains(fl.Message, table) || strings.Contains(fl.Message, "product_variants") {
					t.Fatalf("%s: %+v", name, fl)
				}
				if got := f.snapshotRows(t, "product_variants"); len(got) != 4 {
					t.Fatalf("%s: product_variants = %v, want 4", name, got)
				}
				held(row(1, 2, 5), row(3, 2, 1))
				s.mu.Lock()
				s.deniedComponents, s.components = false, map[string]int{"1 2": 5, "3 2": 1}
				delete(s.products, 4)
				s.events = []string{"PRODUCT 4"}
				s.mu.Unlock()
				f.run(t, "sync-after-"+name)
				want(row(1, 2, 5), row(3, 2, 1))
			}

			set(nil)
			sync("sync-none", true)
			want()
			sync("sync-still-none", false)
		})
	}
}

// TestShopifyRequiresComponents: a variant stored before the column was read
// holds null through change reads, which leave its unchanged product out, and
// the full read a day later fills it in.
func TestShopifyRequiresComponents(t *testing.T) {
	s := &shopifyFakeStore{components: map[string]int{"1 2": 2}}
	f := shopifyFixture(t, "pro", s)
	synctest.Test(t, func(t *testing.T) {
		s.products = map[int]shopifyObject{1: {"Gift set", time.Now()}, 2: {"Mug", time.Now()}}
		sync := func(id, bundle, mug string) {
			t.Helper()
			f.run(t, id)
			rows := f.snapshotRows(t, "product_variants")
			if len(rows) != 2 || !strings.Contains(rows[0], `"requires_components":`+bundle) || !strings.Contains(rows[1], `"requires_components":`+mug) {
				t.Fatalf("%s: rows = %q, want %s and %s", id, rows, bundle, mug)
			}
		}
		time.Sleep(48 * time.Hour)
		sync("sync-1", "null", "null")
		s.mu.Lock()
		s.bundled = true
		s.mu.Unlock()
		time.Sleep(time.Hour)
		sync("sync-2", "null", "null")
		time.Sleep(25 * time.Hour)
		sync("sync-3", "true", "false")
	})
}
