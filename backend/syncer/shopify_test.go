package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"time"

	"github.com/helixdb/helix-foundry/backend/connector"
	"github.com/helixdb/helix-foundry/backend/snapshot"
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
	reports                     bool
	reportMode                  string
	reportCalls                 int
	reportWindows               [][2]string
	failReportAt                int
	failReportFrom              string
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
}

// shopifySince is the time a read's filter starts at, zero for none.
func shopifySince(t *testing.T, query string) time.Time {
	_, rest, ok := strings.Cut(query, "query: ")
	if !ok {
		return time.Time{}
	}
	var filter string
	if err := json.NewDecoder(strings.NewReader(rest)).Decode(&filter); err != nil {
		t.Errorf("filter of %s: %v", query, err)
	}
	_, at, _ := strings.Cut(filter, ":>='")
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
		each(orders, func(n int, _ shopifyObject) { line(`{"__typename":"Order","id":"gid://shopify/Order/%d"}`, n) })
	case strings.HasPrefix(query, "{ orders"):
		each(orders, func(n int, o shopifyObject) {
			line(`{"__typename":"Order","id":"gid://shopify/Order/%d","name":%q,"createdAt":%q,"updatedAt":%q,"transactions":[],"refunds":[],"fulfillments":[]}`,
				n, o.name, at(o), at(o))
			if !s.lineless[n] {
				line(`{"__typename":"LineItem","id":"gid://shopify/LineItem/%d","quantity":1,"__parentId":"gid://shopify/Order/%d"}`, n, n)
			}
		})
	case strings.HasPrefix(query, "{ customers"):
		each(s.customers, func(n int, o shopifyObject) {
			line(`{"__typename":"Customer","id":"gid://shopify/Customer/%d","firstName":%q,"updatedAt":%q}`, n, o.name, at(o))
		})
	case strings.HasPrefix(query, "{ products"):
		each(s.products, func(n int, o shopifyObject) {
			line(`{"__typename":"Product","id":"gid://shopify/Product/%d","title":%q,"updatedAt":%q}`, n, o.name, at(o))
			line(`{"__typename":"ProductVariant","id":"gid://shopify/ProductVariant/%d","__parentId":"gid://shopify/Product/%d"}`, n, n)
		})
	default:
		t.Errorf("unexpected bulk read %s", query)
	}
	return b.String()
}

func (s *shopifyFakeStore) serve(t *testing.T) string {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			if s.reports {
				all += `{"handle":"read_reports"},`
			}
			data = `{"shop":{"id":"gid://shopify/Shop/1","name":"Acme","myshopifyDomain":"acme.myshopify.com"},"currentAppInstallation":` +
				`{"accessScopes":[{"handle":"read_orders"},` + all + `{"handle":"read_customers"},{"handle":"read_products"}]}}`
		case strings.Contains(q, "shopifyqlQuery"):
			s.reportCalls++
			query, _ := body.Variables["query"].(string)
			var day, until string
			var limit int
			_, scanErr := fmt.Sscanf(query, "FROM sessions SHOW sessions TIMESERIES day WITH TIMEZONE 'UTC' SINCE %s UNTIL %s LIMIT %d", &day, &until, &limit)
			first, firstErr := time.Parse(time.DateOnly, day)
			last, lastErr := time.Parse(time.DateOnly, until)
			if !s.reports || scanErr != nil || firstErr != nil || lastErr != nil || limit < 2 || limit > 32 ||
				last.Sub(first) != time.Duration(limit-2)*24*time.Hour {
				t.Errorf("unexpected ShopifyQL request: %v", body.Variables)
				http.Error(w, "bad report", http.StatusBadRequest)
				return
			}
			s.reportWindows = append(s.reportWindows, [2]string{day, until})
			var buckets []map[string]string
			for at := first; !at.After(last); at = at.AddDate(0, 0, 1) {
				count := "4"
				if at.Equal(last) {
					count = "6"
				}
				buckets = append(buckets, map[string]string{"day": at.Format(time.DateOnly), "sessions": count})
			}
			encoded, _ := json.Marshal(buckets)
			rows := string(encoded)
			if s.reportCalls == s.failReportAt || day == s.failReportFrom {
				switch s.reportMode {
				case "throttled":
					fmt.Fprint(w, `{"errors":[{"message":"Throttled","extensions":{"code":"THROTTLED","retryAfterSeconds":180}}]}`)
					return
				case "unavailable":
					w.Header().Set("Retry-After", "180")
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				data = `{"shopifyqlQuery":{"parseErrors":["later window failed"],"tableData":null}}`
			}
			switch s.reportMode {
			case "changed":
				rows = strings.Replace(rows, `"4"`, `"8"`, 1)
			case "denied":
				fmt.Fprint(w, `{"errors":[{"message":"Access denied for shopifyqlQuery field","extensions":{"code":"ACCESS_DENIED"}}]}`)
				return
			case "parse":
				data = `{"shopifyqlQuery":{"parseErrors":["unsupported query"],"tableData":null}}`
			case "empty":
				rows = `[]`
			case "cap":
				rows = strings.TrimSuffix(rows, "]") + fmt.Sprintf(`,{"day":%q,"sessions":"1"}]`, day)
			}
			if data == "" {
				data = `{"shopifyqlQuery":{"parseErrors":[],"tableData":{"columns":[{"name":"day","dataType":"DAY_TIMESTAMP"},{"name":"sessions","dataType":"INTEGER"}],"rows":` + rows + `}}}`
			}
		case strings.HasPrefix(q, "query Probe { orders"):
			data = `{"orders":{"edges":[]}}`
		case strings.HasPrefix(q, "query Probe { customers"):
			data = `{"customers":{"edges":[]}}`
		case strings.HasPrefix(q, "query Running"):
			data = `{"bulkOperations":{"nodes":[]}}`
		case strings.HasPrefix(q, "mutation Run"):
			query, _ := body.Variables["query"].(string)
			if _, filter, ok := strings.Cut(query, "query: "); ok {
				s.filters = append(s.filters, filter[:strings.Index(filter, ")")])
			}
			s.files = append(s.files, s.file(t, query))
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
			address := "null"
			if file != "" {
				address = strconv.Quote(server.URL + "/bulk/" + url.PathEscape(strconv.Itoa(i)))
			}
			data = fmt.Sprintf(`{"bulkOperation":{"id":%q,"status":"COMPLETED","objectCount":"%d","rootObjectCount":"%d","fileSize":"%d","url":%s}}`,
				id, strings.Count(file, "\n"), roots, len(file), address)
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
		if want := []string{"customers", "fulfillments", "order_lines", "order_transactions", "orders", "product_variants", "products",
			"refund_lines", "refunds", "shipping_lines", "shop"}; !slices.Equal(tables, want) {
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

func TestShopifySessionsReport(t *testing.T) {
	s := &shopifyFakeStore{reports: true}
	f := shopifyFixture(t, "pro", s)
	f.syncer.MaxRows = 1_000
	const historyDays = 751
	start := time.Now().UTC().AddDate(0, 0, -historyDays)
	f.store.connectors["conn-1"].Config = fmt.Appendf(nil, `{"shop":"acme.myshopify.com","history_start":%q,"tables":["daily_sessions"]}`, start.Format(time.DateOnly))
	f.run(t, "initial")
	if f.store.tables["daily_sessions"] == nil {
		t.Fatal("sync did not publish the daily sessions report")
	}
	const table = "daily_sessions"
	initial := f.snapshotRows(t, table)
	day := func(offset int) string { return start.AddDate(0, 0, offset).Format(time.DateOnly) }
	last := historyDays - 1
	initialCalls := len(s.reportWindows)
	probe := [2]string{day(last - 1), day(last)}
	if len(initial) != historyDays || initialCalls != 26 || s.reportWindows[0] != probe ||
		s.reportWindows[1] != [2]string{day(0), day(30)} || s.reportWindows[25] != [2]string{day(744), day(last)} {
		t.Fatalf("initial report has %d rows, windows = %v; want %d rows across 25 windows plus the probe", len(initial), s.reportWindows, historyDays)
	}

	// Simulate a cursor from the day before yesterday without advancing wall time.
	conn := f.store.connectors["conn-1"]
	var cursor map[string]json.RawMessage
	if err := json.Unmarshal(conn.ChangeCursor, &cursor); err != nil {
		t.Fatal(err)
	}
	cursor["tables"] = fmt.Appendf(nil, `{"daily_sessions":%q}`, day(last-1)+"T00:00:00Z")
	conn.ChangeCursor, _ = json.Marshal(cursor)
	beforeRetry := string(conn.ChangeCursor)
	reconciled := *f.store.tables[table].ReconciledAt
	for _, tc := range []struct {
		mode string
		call int
	}{
		{"throttled", 1}, // discovery probe
		{"throttled", 2}, // incremental window
		{"unavailable", 2},
	} {
		s.reportMode = tc.mode
		s.failReportAt = s.reportCalls + tc.call
		_, err := f.syncer.Run(context.Background(), newSync(fmt.Sprintf("%s-%d", tc.mode, tc.call)))
		fl := failure(t, err)
		if fl.TablesFailed || fl.Permanent || s.reportCalls != s.failReportAt {
			t.Fatalf("%s, call %d: want retry of the read, got %+v after %d calls", tc.mode, tc.call, fl, s.reportCalls)
		}
		if tc.mode == "throttled" {
			var limit *connector.RateLimitError
			if !errors.As(err, &limit) || time.Until(limit.Until) < 179*time.Second {
				t.Fatalf("want Shopify's retry deadline, got %v", err)
			}
		}
		if got := f.store.tables[table].ReconciledAt; got == nil || !got.Equal(reconciled) ||
			string(conn.ChangeCursor) != beforeRetry || !slices.Equal(f.snapshotRows(t, table), initial) {
			t.Fatalf("%s, call %d: transient failure changed the last good rows, reconcile time or cursor", tc.mode, tc.call)
		}
	}

	initialCalls = len(s.reportWindows)
	s.reportMode = "changed"
	if res := f.run(t, "routine"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("routine mode = %s", res.Mode)
	}
	good := f.snapshotRows(t, table)
	if want := [][2]string{probe, {day(last - 2), day(last)}}; len(good) != historyDays ||
		!slices.Contains(good, fmt.Sprintf(`{"day":%q,"sessions":8}`, day(last-2))) ||
		!slices.Equal(s.reportWindows[initialCalls:], want) || !slices.Contains(good, fmt.Sprintf(`{"day":%q,"sessions":4}`, day(0))) {
		t.Fatalf("routine report has %d rows, windows = %v; want old rows, a corrected overlap bucket and %v", len(good), s.reportWindows[initialCalls:], want)
	}

	s.failReportAt = s.reportCalls + 3
	full := newSync("failed-full")
	full.Mode = model.ConnectorSyncFull
	stored := string(conn.ChangeCursor)
	if _, err := f.syncer.Run(context.Background(), full); err == nil || !strings.Contains(err.Error(), "could not parse") {
		t.Fatalf("later window error = %v", err)
	}
	if got := f.snapshotRows(t, table); !slices.Equal(got, good) || string(conn.ChangeCursor) != stored || s.reportCalls != s.failReportAt {
		t.Fatalf("failed full read changed the last good rows or cursor, or did not reach the later window")
	}
}

func TestShopifySessionsReportDeniedWithOtherTables(t *testing.T) {
	s := &shopifyFakeStore{
		reports: true, reportMode: "denied",
		products: map[int]shopifyObject{1: {"Mug", time.Now()}},
	}
	f := shopifyFixture(t, "pro", s)
	f.run(t, "missing-report-approval")
	if f.store.tables["products"] == nil || f.store.tables["daily_sessions"] != nil || s.reportCalls != 1 {
		t.Fatalf("want products to sync, sessions to be unavailable and one access probe; report calls = %d", s.reportCalls)
	}
}

func TestShopifySessionsReportParseErrorWithOtherTables(t *testing.T) {
	s := &shopifyFakeStore{reports: true, products: map[int]shopifyObject{1: {"Mug", time.Now()}}}
	f := shopifyFixture(t, "pro", s)
	conn := f.store.connectors["conn-1"]
	start := time.Now().UTC().AddDate(0, 0, -32).Format(time.DateOnly)
	config := func(tables string) json.RawMessage {
		return fmt.Appendf(nil, `{"shop":"acme.myshopify.com","history_start":%q,"tables":%s}`, start, tables)
	}
	conn.Config = config(`["products"]`)
	s.reportMode = "parse"
	f.run(t, "unselected-report")
	conn.Config = config(`[]`)
	s.products[1] = shopifyObject{"Travel mug", time.Now()}
	_, err := f.syncer.Run(context.Background(), newSync("invalid-report-with-default-selection"))
	if fl := failure(t, err); !fl.TablesFailed || !strings.Contains(fl.Message, "could not parse") || f.store.tables["daily_sessions"] != nil {
		t.Fatalf("default selection report failure = %+v, report = %+v", fl, f.store.tables["daily_sessions"])
	}
	if got := f.snapshotRows(t, "products"); len(got) != 1 || !strings.Contains(got[0], `"title":"Travel mug"`) {
		t.Fatalf("products while the default report failed = %v", got)
	}

	conn.Config = config(`["products","daily_sessions"]`)
	s.reportMode = ""
	s.products[1] = shopifyObject{"Blue mug", time.Now()}
	s.failReportFrom = start
	_, err = f.syncer.Run(context.Background(), newSync("first-report-window-failure"))
	if fl := failure(t, err); !fl.TablesFailed || !strings.Contains(fl.Message, "could not parse") || f.store.tables["daily_sessions"] != nil {
		t.Fatalf("first report failure = %+v, report = %+v", fl, f.store.tables["daily_sessions"])
	}
	if got := f.snapshotRows(t, "products"); len(got) != 1 || !strings.Contains(got[0], `"title":"Blue mug"`) {
		t.Fatalf("products while the first report failed = %v", got)
	}
	s.failReportFrom = ""
	f.run(t, "initial-report")
	good := f.snapshotRows(t, "daily_sessions")

	for _, step := range []struct {
		title  string
		mode   model.ConnectorSyncMode
		failIn int
	}{
		{"change read", model.ConnectorSyncChanges, 2},
		{"probe", model.ConnectorSyncChanges, 1},
		{"later full window", model.ConnectorSyncFull, 3},
	} {
		s.products[1] = shopifyObject{step.title, time.Now()}
		s.reportMode = "changed"
		s.failReportAt = s.reportCalls + step.failIn
		sync := newSync(step.title)
		if step.mode == model.ConnectorSyncFull {
			sync.Mode = step.mode
		}
		res, err := f.syncer.Run(context.Background(), sync)
		if fl := failure(t, err); !fl.TablesFailed || !strings.Contains(fl.Message, "could not parse") || res.Mode != step.mode {
			t.Fatalf("%s: mode = %s, error = %+v", step.title, res.Mode, fl)
		}
		if got := f.snapshotRows(t, "products"); len(got) != 1 || !strings.Contains(got[0], fmt.Sprintf(`"title":%q`, step.title)) {
			t.Errorf("%s: products = %v", step.title, got)
		}
		if got := f.snapshotRows(t, "daily_sessions"); !slices.Equal(got, good) || f.store.tables["daily_sessions"].ReconciledAt != nil {
			t.Errorf("%s replaced the last good report or did not mark it for a full retry", step.title)
		}
	}
}

func TestShopifySessionsReportRetriesInitialHistory(t *testing.T) {
	now := time.Now().UTC()
	const days = 65
	start := now.AddDate(0, 0, -days).Format(time.DateOnly)
	s := &shopifyFakeStore{reports: true, failReportFrom: start, products: map[int]shopifyObject{1: {"Mug", now}}}
	f := shopifyFixture(t, "pro", s)
	f.store.connectors["conn-1"].Config = fmt.Appendf(nil, `{"shop":"acme.myshopify.com","history_start":%q,"tables":["products","daily_sessions"]}`, start)

	for i := range 3 {
		id := fmt.Sprintf("report-fails-%d", i)
		s.products[1] = shopifyObject{id, time.Now()}
		before, filters, bulk := len(s.reportWindows), len(s.filters), len(s.files)
		res, err := f.syncer.Run(context.Background(), newSync(id))
		if fl := failure(t, err); !fl.TablesFailed || !strings.Contains(fl.Message, "could not parse") || f.store.tables["daily_sessions"] != nil {
			t.Fatalf("%s: failure = %+v, report = %+v", id, fl, f.store.tables["daily_sessions"])
		}
		if windows := s.reportWindows[before:]; len(windows) == 0 || windows[len(windows)-1][0] != start {
			t.Fatalf("%s: did not retry the first history window: %v", id, windows)
		}
		if i > 0 {
			got := s.filters[filters:]
			if res.Mode != model.ConnectorSyncChanges || len(s.files)-bulk != 1 ||
				!slices.ContainsFunc(got, func(f string) bool { return strings.HasPrefix(f, `"updated_at:>='`) }) {
				t.Errorf("%s: products used %s mode, %d bulk reads and filters %q; want one filtered bulk read", id, res.Mode, len(s.files)-bulk, got)
			}
		}
		if got := f.snapshotRows(t, "products"); len(got) != 1 || !strings.Contains(got[0], fmt.Sprintf(`"title":%q`, id)) {
			t.Fatalf("%s: products = %v", id, got)
		}
	}

	s.failReportFrom = ""
	if res := f.run(t, "report-recovers"); res.Mode != model.ConnectorSyncChanges {
		t.Errorf("recovery read products in %s mode, want changes", res.Mode)
	}
	rows := f.snapshotRows(t, "daily_sessions")
	if len(rows) != days {
		t.Fatalf("recovered report has %d rows, want %d", len(rows), days)
	}
	for i := range days {
		day := now.AddDate(0, 0, i-days).Format(time.DateOnly)
		if !slices.ContainsFunc(rows, func(row string) bool { return strings.HasPrefix(row, fmt.Sprintf(`{"day":%q,`, day)) }) {
			t.Errorf("recovered report is missing %s", day)
		}
	}
}

func TestShopifySessionsReportRestored(t *testing.T) {
	s := &shopifyFakeStore{reports: true, products: map[int]shopifyObject{1: {"Mug", time.Now()}}}
	f := shopifyFixture(t, "pro", s)
	conn := f.store.connectors["conn-1"]
	conn.Config = fmt.Appendf(nil, `{"shop":"acme.myshopify.com","history_start":%q,"tables":["products","daily_sessions"]}`, time.Now().UTC().AddDate(0, 0, -32).Format(time.DateOnly))
	f.run(t, "initial-report")
	good := f.snapshotRows(t, "daily_sessions")

	s.reportMode = "denied"
	s.products[1] = shopifyObject{"Travel mug", time.Now()}
	_, err := f.syncer.Run(context.Background(), newSync("lost-report-access"))
	if fl := failure(t, err); !fl.TablesFailed || !strings.Contains(fl.Message, "Level 2 protected customer data") {
		t.Fatalf("denied report error = %+v", fl)
	}
	if got := f.snapshotRows(t, "daily_sessions"); !slices.Equal(got, good) {
		t.Fatal("denial replaced the last good report")
	}
	if got := f.snapshotRows(t, "products"); len(got) != 1 || !strings.Contains(got[0], `"title":"Travel mug"`) {
		t.Fatalf("products while sessions were denied = %v", got)
	}

	s.reportMode = "changed"
	f.run(t, "restored-report-access")
	got := f.snapshotRows(t, "daily_sessions")
	if len(got) != 32 || !strings.Contains(got[0], `"sessions":8`) {
		t.Fatalf("expected a full read with a corrected oldest day, got %v", got)
	}
}

func TestShopifySessionsReportFailures(t *testing.T) {
	s := &shopifyFakeStore{reports: true}
	f := shopifyFixture(t, "free", s)
	const table = "daily_sessions"
	f.store.connectors["conn-1"].Config = fmt.Appendf(nil, `{"shop":"acme.myshopify.com","history_start":%q,"tables":["daily_sessions"]}`, time.Now().UTC().AddDate(0, 0, -2).Format(time.DateOnly))
	f.run(t, "initial")
	if f.store.tables[table] == nil {
		t.Fatal("sync did not publish the daily sessions report")
	}
	first := f.snapshotRows(t, table)
	if len(first) != 2 || s.reportCalls != 2 || !strings.Contains(strings.Join(first, ""), `"sessions":4`) {
		t.Fatalf("initial report = %v, calls = %d", first, s.reportCalls)
	}
	s.reportMode = "changed"
	f.run(t, "changed")
	good := f.snapshotRows(t, table)
	if len(good) != 2 || slices.Equal(first, good) || !strings.Contains(strings.Join(good, ""), `"sessions":8`) {
		t.Fatalf("replayed report = %v", good)
	}
	for _, tc := range []struct{ mode, message string }{
		{"parse", "could not parse"},
		{"empty", "incomplete or capped"},
		{"cap", "incomplete or capped"},
		{"denied", "Level 2 protected customer data"},
		{"missing_scope", "lacks the read_reports scope"},
	} {
		mode := tc.mode
		s.reportMode = mode
		s.reports = mode != "missing_scope"
		before := s.reportCalls
		if _, err := f.syncer.Run(context.Background(), newSync(mode)); err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("%s: sync error = %v, want %q", mode, err, tc.message)
		}
		if got := f.snapshotRows(t, table); !slices.Equal(got, good) {
			t.Errorf("%s published %v instead of keeping %v", mode, got, good)
		}
		if s.reports {
			before++ // failed discovery does not retry the same unreadable report
		}
		if s.reportCalls != before {
			t.Errorf("%s: got %d calls after %d", mode, s.reportCalls, before)
		}
	}
}
