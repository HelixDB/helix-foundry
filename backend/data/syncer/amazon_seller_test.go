package syncer

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Built at runtime, so no scanner takes the fixtures for real credentials.
var (
	amazonClientID = "amzn1.application-oa2-client." + "fake0000"
	amazonSecret   = "amzn1.oa2-cs.v1." + "fake-secret-0000"
	amazonToken    = "Atzr|" + "fake-refresh-token-0000"
)

const (
	amazonDE     = "A1PA6795UKMFR9"
	amazonLedger = "GET_LEDGER_SUMMARY_VIEW_DATA"
	amazonVAT    = "GET_VAT_TRANSACTION_DATA"
)

// amazonSeller is a seller in Amazon.de a test edits between syncs: its
// orders by id (each last updated at its time), and the reports and
// queries it was asked for.
type amazonSeller struct {
	mu      sync.Mutex
	orders  map[string]time.Time
	reports []string
	queries int
	asked   map[string]string // each query, by its id
	// ledger is the inventory ledger: its days' stock, whatever range a
	// report asks for.
	ledger map[string]int
	// cancelled is a report type Amazon cancels, refused one it won't take.
	cancelled, refused string
	// asins are how many ASINs a by-ASIN query finds (1 unless set), lost says
	// Amazon ends every query without an answer, and listings is the listings
	// report's header in another language.
	asins    int
	lost     bool
	listings string
	// invoice is the VAT invoice number of each movement the VAT report
	// gives, by its day, whose document takes a restricted token, which
	// Amazon gives unless it is unrestricted.
	invoice      map[string]string
	unrestricted bool
}

func (s *amazonSeller) serve(t *testing.T) string {
	t.Helper()
	var server *httptest.Server
	answer := func(w http.ResponseWriter, body any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		q, p := r.URL.Query(), r.URL.Path
		// The token endpoint and presigned documents take no access token.
		token := "Atza|access"
		if n, err := strconv.Atoi(strings.TrimPrefix(p, "/reports/2021-06-30/documents/")); err == nil && strings.HasPrefix(s.reports[n-1], amazonVAT+"|") {
			token = "Atz.sprdt|" + p
		}
		if p != "/auth/o2/token" && !strings.HasPrefix(p, "/files/") && r.Header.Get("X-Amz-Access-Token") != token {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		day := time.Now().UTC().AddDate(0, 0, -2)
		switch {
		case p == "/auth/o2/token":
			if r.FormValue("refresh_token") != amazonToken || r.FormValue("client_secret") != amazonSecret {
				w.WriteHeader(http.StatusBadRequest)
				answer(w, map[string]any{"error": "invalid_grant"})
				return
			}
			answer(w, map[string]any{"access_token": "Atza|access", "expires_in": 3600})
		case p == "/tokens/2021-03-01/restrictedDataToken":
			var body struct {
				Resources []struct {
					Path string `json:"path"`
				} `json:"restrictedResources"`
			}
			if _ = json.NewDecoder(r.Body).Decode(&body); s.unrestricted || len(body.Resources) != 1 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			answer(w, map[string]any{"restrictedDataToken": "Atz.sprdt|" + body.Resources[0].Path, "expiresIn": 3600})
		case p == "/sellers/v1/marketplaceParticipations":
			answer(w, map[string]any{"payload": []any{map[string]any{
				"marketplace":   map[string]any{"id": amazonDE, "name": "Amazon.de", "countryCode": "DE", "defaultCurrencyCode": "EUR", "domainName": "www.amazon.de"},
				"participation": map[string]any{"isParticipating": true}}}})
		case p == "/reports/2021-06-30/reports" && r.Method == http.MethodGet:
			answer(w, map[string]any{"reports": []any{}})
		case p == "/reports/2021-06-30/reports":
			var body struct {
				ReportType string `json:"reportType"`
				Start      string `json:"dataStartTime"`
				End        string `json:"dataEndTime"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.ReportType == s.refused {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			s.reports = append(s.reports, body.ReportType+"|"+body.Start+"|"+body.End)
			w.WriteHeader(http.StatusAccepted)
			answer(w, map[string]any{"reportId": strconv.Itoa(len(s.reports))})
		case strings.HasPrefix(p, "/reports/2021-06-30/reports/"):
			if n, _ := strconv.Atoi(strings.TrimPrefix(p, "/reports/2021-06-30/reports/")); s.cancelled != "" && strings.HasPrefix(s.reports[n-1], s.cancelled+"|") {
				answer(w, map[string]any{"processingStatus": "CANCELLED"})
				return
			}
			answer(w, map[string]any{"processingStatus": "DONE", "reportDocumentId": strings.TrimPrefix(p, "/reports/2021-06-30/reports/")})
		case strings.HasPrefix(p, "/reports/2021-06-30/documents/"):
			answer(w, map[string]any{"url": server.URL + "/files/" + strings.TrimPrefix(p, "/reports/2021-06-30/documents/")})
		case strings.HasPrefix(p, "/files/q"):
			n := 1
			if strings.Contains(s.asked[strings.TrimPrefix(p, "/files/")], "asin parentAsin") {
				n = max(s.asins, 1)
			}
			for i := range n {
				_, _ = fmt.Fprintf(w, `{"startDate":%q,"metrics":[{"groupByKey":{"marketplaceId":%q,"asin":"B%04d"},"metrics":{"traffic":{"sessions":{"value":4}}}}]}`+"\n",
					day.Format(time.DateOnly), amazonDE, i+1)
			}
		case strings.HasPrefix(p, "/files/"):
			n, _ := strconv.Atoi(strings.TrimPrefix(p, "/files/"))
			_, _ = w.Write([]byte(s.report(s.reports[n-1])))
		case p == "/finances/2024-06-19/transactions":
			var list []any
			if after, _ := time.Parse(time.RFC3339, q.Get("postedAfter")); after.Before(day) {
				list = append(list, map[string]any{"transactionId": "tx-1", "postedDate": day.Format(time.RFC3339),
					"totalAmount": map[string]any{"currencyAmount": 10, "currencyCode": "EUR"}, "marketplaceDetails": map[string]any{"marketplaceId": amazonDE}})
			}
			answer(w, map[string]any{"payload": map[string]any{"transactions": list}})
		case p == "/finances/v0/financialEventGroups":
			answer(w, map[string]any{"payload": map[string]any{"FinancialEventGroupList": []any{}}})
		case p == "/fba/inventory/v1/summaries":
			answer(w, map[string]any{"payload": map[string]any{"inventorySummaries": []any{map[string]any{"sellerSku": "SKU-1", "asin": "B0001", "totalQuantity": 3}}}})
		case p == "/catalog/2022-04-01/items":
			var items []any
			if q.Get("identifiers") != "" {
				items = append(items, map[string]any{"asin": "B0001", "summaries": []any{map[string]any{"marketplaceId": amazonDE, "itemName": "Widget"}}})
			}
			answer(w, map[string]any{"items": items})
		case p == "/dataKiosk/2023-11-15/queries" && r.Method == http.MethodGet:
			answer(w, map[string]any{"queries": []any{}})
		case p == "/dataKiosk/2023-11-15/queries":
			s.queries++
			raw, _ := io.ReadAll(r.Body)
			if s.asked == nil {
				s.asked = map[string]string{}
			}
			s.asked["q"+strconv.Itoa(s.queries)] = string(raw)
			w.WriteHeader(http.StatusAccepted)
			answer(w, map[string]any{"queryId": "q" + strconv.Itoa(s.queries)})
		case strings.HasPrefix(p, "/dataKiosk/2023-11-15/queries/") && s.lost:
			answer(w, map[string]any{"processingStatus": "FATAL"})
		case strings.HasPrefix(p, "/dataKiosk/2023-11-15/queries/"):
			answer(w, map[string]any{"processingStatus": "DONE", "dataDocumentId": strings.TrimPrefix(p, "/dataKiosk/2023-11-15/queries/")})
		case strings.HasPrefix(p, "/dataKiosk/2023-11-15/documents/"):
			answer(w, map[string]any{"documentUrl": server.URL + "/files/" + strings.TrimPrefix(p, "/dataKiosk/2023-11-15/documents/")})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// report is a requested report's flat file.
func (s *amazonSeller) report(asked string) string {
	parts := strings.Split(asked, "|")
	start, _ := time.Parse(time.RFC3339, parts[1])
	end, _ := time.Parse(time.RFC3339, parts[2])
	switch parts[0] {
	case "GET_FLAT_FILE_ALL_ORDERS_DATA_BY_ORDER_DATE_GENERAL", "GET_FLAT_FILE_ALL_ORDERS_DATA_BY_LAST_UPDATE_GENERAL":
		out := "amazon-order-id\tsku\tpurchase-date\tlast-updated-date\tsales-channel\tship-city\tship-state\n"
		for _, id := range slices.Sorted(maps.Keys(s.orders)) {
			if at := s.orders[id]; !at.Before(start) && !at.After(end) {
				out += fmt.Sprintf("%s\tSKU-1\t%s\t%s\tAmazon.de\tBerlin\tBE\n", id, at.Format(time.RFC3339), at.Format(time.RFC3339))
			}
		}
		return out
	case amazonLedger:
		out := "Date\tFNSKU\tMSKU\tDisposition\tEnding Warehouse Balance\tLocation\tStore\n"
		for _, date := range slices.Sorted(maps.Keys(s.ledger)) {
			if day, _ := time.Parse(time.DateOnly, date); !day.Before(start) && !day.After(end) {
				out += fmt.Sprintf("%s\tX1\tSKU-1\tSELLABLE\t%d\tDE\t\n", day.Format("01/02/2006"), s.ledger[date])
			}
		}
		return out
	case amazonVAT:
		out := "ACTIVITY_TRANSACTION_ID\tTRANSACTION_TYPE\tTRANSACTION_EVENT_ID\tSELLER_SKU\tVAT_INV_NUMBER\n"
		for _, date := range slices.Sorted(maps.Keys(s.invoice)) {
			if day, _ := time.Parse(time.DateOnly, date); !day.Before(start) && day.Before(end) {
				out += fmt.Sprintf("ACT-%s\tSALE\t303-1\tSKU-1\t%s\n", date, s.invoice[date])
			}
		}
		return out
	case "GET_MERCHANT_LISTINGS_ALL_DATA":
		return cmp.Or(s.listings, "seller-sku\tasin1") + "\nSKU-1\tB0001\n"
	}
	return "order-id\n"
}

// took are the report types asked for since the last call, sorted.
func (s *amazonSeller) took() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var types []string
	for _, r := range s.reports {
		types = append(types, strings.Split(r, "|")[0])
	}
	s.reports = s.reports[:0:0]
	slices.Sort(types)
	return types
}

func amazonSellerFixture(t *testing.T, code, api, lwa, settings, clientSecret, refreshToken string) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "amazon_seller", settings, plan{code: code})
	endpoints := connector.DefaultEndpoints()
	endpoints.AmazonSeller, endpoints.AmazonLWA = cmp.Or(api, endpoints.AmazonSeller), cmp.Or(lwa, endpoints.AmazonLWA)
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: api != ""}, connector.S3Options{}, connector.EventsOptions{})
	conn := f.store.connectors["conn-1"]
	var err error
	secret := []byte(connector.AmazonSellerSecret(clientSecret, refreshToken))
	if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal(secret, connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	return f
}

var amazonSellerTables = []string{"catalog_items", "fba_inventory", "fba_returns", "financial_event_groups", "listings", "marketplaces",
	"merchant_returns", "order_items", "sales_traffic_asin_daily", "sales_traffic_daily", "settlement_lines", "transactions"}

// TestAmazonSellerSyncs runs Amazon Seller Central through the syncer on
// each plan. Free reads every table in full on every sync. Pro reads them
// in full first, then follows the orders Amazon updated since by a change
// read: an order bought since joins and the others stay, without a report
// of the whole history.
func TestAmazonSellerSyncs(t *testing.T) {
	now := time.Now().UTC()
	settings := `{"region":"eu","client_id":"` + amazonClientID + `","history_start":"` + now.AddDate(0, 0, -10).Format(time.DateOnly) + `"}`
	t.Run("free reads every table in full on every sync", func(t *testing.T) {
		seller := &amazonSeller{orders: map[string]time.Time{"303-1": now.AddDate(0, 0, -3)}}
		api := seller.serve(t)
		f := amazonSellerFixture(t, "free", api, api+"/auth/o2/token", settings, amazonSecret, amazonToken)
		for _, id := range []string{"sync-1", "sync-2"} {
			res := f.run(t, id)
			if res.Mode != model.ConnectorSyncFull || !slices.Equal(slices.Sorted(maps.Keys(f.store.tables)), amazonSellerTables) {
				t.Fatalf("%s: mode = %s, tables = %v", id, res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
			}
			if got := seller.took(); len(got) != 5 {
				t.Fatalf("%s: reports = %v", id, got)
			}
		}
		rows := f.snapshotRows(t, "order_items")
		if len(rows) != 1 || !strings.Contains(rows[0], `"marketplace_id":"`+amazonDE+`"`) || strings.Contains(rows[0], "Berlin") {
			t.Fatalf("orders = %v", rows)
		}
		if rows := f.snapshotRows(t, "sales_traffic_asin_daily"); len(rows) != 1 || !strings.Contains(rows[0], `"sessions":4`) {
			t.Fatalf("sales and traffic = %v", rows)
		}
		if rows := f.snapshotRows(t, "catalog_items"); len(rows) != 1 || !strings.Contains(rows[0], `"item_name":"Widget"`) {
			t.Fatalf("catalog = %v", rows)
		}
	})

	t.Run("pro follows the orders Amazon updated between full reads", func(t *testing.T) {
		seller := &amazonSeller{orders: map[string]time.Time{"303-1": now.AddDate(0, 0, -3)}}
		api := seller.serve(t)
		f := amazonSellerFixture(t, "pro", api, api+"/auth/o2/token", settings, amazonSecret, amazonToken)
		if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull || len(f.store.tables) != len(amazonSellerTables) ||
			f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatalf("mode = %s, tables = %v", res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
		}
		seller.took()

		seller.mu.Lock()
		seller.orders["303-2"] = time.Now().UTC().Add(-connector.ChangeOverlap - time.Minute)
		seller.mu.Unlock()
		res := f.run(t, "sync-2")
		if res.Mode != model.ConnectorSyncChanges {
			t.Fatalf("mode = %s", res.Mode)
		}
		if got := seller.took(); !slices.Equal(got, []string{"GET_FLAT_FILE_ALL_ORDERS_DATA_BY_LAST_UPDATE_GENERAL"}) {
			t.Fatalf("reports = %v; want only the orders updated since", got)
		}
		rows := f.snapshotRows(t, "order_items")
		if len(rows) != 2 || !strings.Contains(rows[0], `"amazon_order_id":"303-1"`) || !strings.Contains(rows[1], `"amazon_order_id":"303-2"`) {
			t.Fatalf("orders = %v", rows)
		}
		if !slices.Contains(res.Changed, "order_items") {
			t.Fatalf("changed = %v", res.Changed)
		}
	})

	// A first read that fails goes on where it stopped: the tables it read
	// are kept, followed from when it started, and the sync still says what
	// Amazon gave no report for.
	t.Run("pro goes on with a full read that failed", func(t *testing.T) {
		seller := &amazonSeller{orders: map[string]time.Time{"303-1": now.AddDate(0, 0, -3)},
			cancelled: "GET_FBA_FULFILLMENT_CUSTOMER_RETURNS_DATA", refused: "GET_FLAT_FILE_RETURNS_DATA_BY_RETURN_DATE"}
		api := seller.serve(t)
		f := amazonSellerFixture(t, "pro", api, api+"/auth/o2/token", settings, amazonSecret, amazonToken)
		if _, err := f.syncer.Run(t.Context(), newSync("sync-1")); err == nil {
			t.Fatal("the read did not fail")
		}
		if got := seller.took(); !slices.Contains(got, "GET_FLAT_FILE_ALL_ORDERS_DATA_BY_ORDER_DATE_GENERAL") || !slices.Contains(got, seller.cancelled) {
			t.Fatalf("reports = %v", got)
		}
		resume := connector.FullReadResumeOf(f.store.connectors["conn-1"].ChangeCursor)
		if resume == nil {
			t.Fatal("no full read to go on with")
		}
		seller.mu.Lock()
		seller.refused = ""
		seller.mu.Unlock()
		res := f.run(t, "sync-1")
		if got := seller.took(); !slices.Equal(got, []string{"GET_FLAT_FILE_RETURNS_DATA_BY_RETURN_DATE"}) {
			t.Fatalf("the retry's reports = %v", got)
		}
		if len(res.Gaps) != 1 || !strings.HasPrefix(res.Gaps[0], "fba_returns: Amazon cancelled the report") || len(f.store.tables) != len(amazonSellerTables) {
			t.Fatalf("gaps = %v, tables = %v", res.Gaps, slices.Sorted(maps.Keys(f.store.tables)))
		}
		if got := f.store.connectors["conn-1"].ChangeCursor; !bytes.Equal(got, resume.Cursor) {
			t.Fatalf("cursor = %s, want the first attempt's %s", got, resume.Cursor)
		}
	})

	// A table Amazon won't give, or that holds too much, fails alone even on
	// Pro's first read: the others publish and the orders are followed.
	alone := func(t *testing.T, seller *amazonSeller, maxRows int64, tables []string, messages ...string) (fixture, *time.Time) {
		t.Helper()
		seller.orders = map[string]time.Time{"303-1": now.AddDate(0, 0, -3)}
		api, at := seller.serve(t), time.Now()
		f := amazonSellerFixture(t, "pro", api, api+"/auth/o2/token", settings, amazonSecret, amazonToken)
		f.syncer.Now = func() time.Time { return at }
		if maxRows > 0 {
			f.syncer.MaxRows = maxRows
		}
		_, err := f.syncer.Run(t.Context(), newSync("sync-1"))
		fl := failure(t, err)
		if fl.Permanent || !fl.TablesFailed {
			t.Fatalf("failure = %+v", fl)
		}
		for _, want := range messages {
			if !strings.Contains(fl.Message, want) {
				t.Fatalf("message = %q, want %q", fl.Message, want)
			}
		}
		for _, name := range amazonSellerTables {
			if stored := f.store.tables[name] != nil; stored == slices.Contains(tables, name) {
				t.Fatalf("%s stored: %v", name, stored)
			}
		}
		if f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatal("no change cursor")
		}
		seller.mu.Lock()
		seller.queries, seller.lost, seller.listings = 0, false, ""
		seller.orders["303-2"] = time.Now().UTC().Add(-connector.ChangeOverlap - time.Minute)
		seller.mu.Unlock()
		seller.took()
		return f, &at
	}
	t.Run("pro follows the others while sales by ASIN hold too much", func(t *testing.T) {
		const name = "sales_traffic_asin_daily"
		seller := &amazonSeller{asins: 5}
		f, at := alone(t, seller, 3, []string{name}, "table "+name+" holds more since "+now.AddDate(0, 0, -10).Format(time.DateOnly)+
			" than one table may: choose a later history start, or leave the table out; the other tables synced")
		// It isn't read again at every sync, nor said at each.
		*at = at.Add(2 * time.Hour)
		if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || len(f.snapshotRows(t, "order_items")) != 2 || seller.queries != 0 {
			t.Fatalf("mode = %s, orders = %v, %d queries", res.Mode, f.snapshotRows(t, "order_items"), seller.queries)
		}
		*at = at.Add(22 * time.Hour)
		if _, err := f.syncer.Run(t.Context(), newSync("sync-3")); !failure(t, err).TablesFailed {
			t.Fatalf("a day later: %v", err)
		}
	})
	t.Run("pro follows the others while Amazon gives no sales", func(t *testing.T) {
		seller := &amazonSeller{lost: true}
		f, at := alone(t, seller, 0, []string{"sales_traffic_daily", "sales_traffic_asin_daily"},
			"table sales_traffic_daily can't be synced: Amazon could not answer a sales and traffic query", "table sales_traffic_asin_daily can't be synced")
		*at = at.Add(time.Hour)
		if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || len(f.store.tables) != len(amazonSellerTables) || len(f.snapshotRows(t, "order_items")) != 2 {
			t.Fatalf("mode = %s, tables = %v", res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
		}
		// Stored, they are followed: a later failure is said and drops nothing.
		seller.mu.Lock()
		seller.lost, seller.queries = true, 0
		seller.mu.Unlock()
		f.store.connectors["conn-1"].ChangeCursor = amazonReadBefore(t, f.store.connectors["conn-1"].ChangeCursor, 5*time.Hour)
		res := f.run(t, "sync-3")
		if seller.queries != 2 || len(res.Gaps) != 2 || !strings.HasPrefix(res.Gaps[0], "sales_traffic_asin_daily: Amazon.de: Amazon could not answer") || len(f.snapshotRows(t, "sales_traffic_daily")) != 1 {
			t.Fatalf("%d queries, gaps = %q", seller.queries, res.Gaps)
		}
	})
	t.Run("pro follows the others while the listings are in another language", func(t *testing.T) {
		seller := &amazonSeller{listings: "Händler-SKU\tASIN 1"}
		f, at := alone(t, seller, 0, []string{"listings", "catalog_items"},
			"table listings can't be synced: Amazon's listings report has no seller-sku column", "table catalog_items can't be synced: Amazon's listings report has no asin1 column")
		*at = at.Add(time.Hour)
		if f.run(t, "sync-2"); len(f.store.tables) != len(amazonSellerTables) || len(f.snapshotRows(t, "listings")) != 1 || len(f.snapshotRows(t, "catalog_items")) != 1 {
			t.Fatalf("tables = %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
	})

	t.Run("a revoked refresh token fails for good, without the token", func(t *testing.T) {
		seller := &amazonSeller{orders: map[string]time.Time{}}
		api := seller.serve(t)
		f := amazonSellerFixture(t, "free", api, api+"/auth/o2/token", settings, amazonSecret, "Atzr|"+"revoked-0000")
		_, err := f.syncer.Run(context.Background(), f.sync)
		var auth *connector.AuthError
		if fl := failure(t, err); !fl.Permanent || !strings.HasPrefix(fl.Message, "Amazon rejected the refresh token") ||
			!errors.As(err, &auth) || strings.Contains(err.Error(), "revoked-0000") {
			t.Fatalf("failure = %+v", fl)
		}
	})
}

// TestAmazonSellerLedgerSyncs runs the inventory ledger beside the tables
// every connector reads. Days Amazon has yet to publish, or a ledger with
// nothing in it, fail nothing. One that skips a day fails alone, on its
// first read, on a change read and on Free: the orders sync, and the
// ledger keeps the days it held until Amazon gives them all.
func TestAmazonSellerLedgerSyncs(t *testing.T) {
	const name = "fba_inventory_ledger"
	now := time.Now().UTC()
	day := func(n int) string { return now.AddDate(0, 0, n).Format(time.DateOnly) }
	settings := `{"region":"eu","client_id":"` + amazonClientID + `","history_start":"` + day(-10) + `","extra_tables":["` + name + `"]}`
	whole := func() map[string]int { return map[string]int{day(-6): 5, day(-5): 4, day(-4): 3} }
	gap := func() map[string]int { return map[string]int{day(-6): 5, day(-4): 3} }
	setup := func(t *testing.T, code string, ledger map[string]int) (*amazonSeller, fixture, *time.Time) {
		seller := &amazonSeller{orders: map[string]time.Time{"303-1": now.AddDate(0, 0, -3)}, ledger: ledger}
		api := seller.serve(t)
		f, at := amazonSellerFixture(t, code, api, api+"/auth/o2/token", settings, amazonSecret, amazonToken), time.Now()
		f.syncer.Now = func() time.Time { return at }
		return seller, f, &at
	}
	alone := func(t *testing.T, f fixture, id string) Result {
		t.Helper()
		res, err := f.syncer.Run(context.Background(), newSync(id))
		if fl := failure(t, err); fl.Permanent || !fl.TablesFailed || !strings.Contains(fl.Message, "skips "+day(-5)) {
			t.Fatalf("%s: %+v", id, fl)
		}
		return res
	}
	// due puts the ledger's last full read a day back, and no other table's.
	due := func(f fixture) {
		at := f.store.tables[name].ReconciledAt.Add(-24 * time.Hour)
		f.store.tables[name].ReconciledAt = &at
	}
	order := func(s *amazonSeller, id string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.orders[id] = time.Now().UTC().Add(-connector.ChangeOverlap - time.Minute)
	}
	give := func(s *amazonSeller, ledger map[string]int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.ledger = ledger
	}

	t.Run("late days and an empty ledger fail nothing", func(t *testing.T) {
		for _, ledger := range []map[string]int{whole(), nil} {
			_, f, _ := setup(t, "pro", ledger)
			f.run(t, "sync-1")
			if f.store.tables[name].RowCount != int64(len(ledger)) || len(f.snapshotRows(t, "order_items")) != 1 {
				t.Fatalf("%d ledger rows; want %d", f.store.tables[name].RowCount, len(ledger))
			}
		}
	})
	t.Run("a first read with a gap fails alone, and is read again within the hour", func(t *testing.T) {
		seller, f, at := setup(t, "pro", gap())
		alone(t, f, "sync-1")
		if len(f.store.tables) != len(amazonSellerTables) || f.store.tables[name] != nil || len(f.snapshotRows(t, "order_items")) != 1 {
			t.Fatalf("tables = %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
		order(seller, "303-2")
		give(seller, whole())
		*at = at.Add(time.Hour)
		if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || len(f.snapshotRows(t, "order_items")) != 2 || len(f.snapshotRows(t, name)) != 3 {
			t.Fatalf("mode = %s, ledger = %v", res.Mode, f.snapshotRows(t, name))
		}
		seller.took()
		*at = at.Add(time.Hour)
		if f.run(t, "sync-3"); slices.Contains(seller.took(), amazonLedger) {
			t.Fatal("read again within the day")
		}
	})
	t.Run("a change read keeps its days while Amazon skips one", func(t *testing.T) {
		seller, f, at := setup(t, "pro", whole())
		f.run(t, "sync-1")
		held := f.snapshotRows(t, name)
		order(seller, "303-2")
		give(seller, gap())
		due(f)
		if res := alone(t, f, "sync-2"); res.Mode != model.ConnectorSyncChanges || slices.Contains(res.Changed, name) {
			t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
		}
		if got := f.snapshotRows(t, name); !slices.Equal(got, held) || len(f.snapshotRows(t, "order_items")) != 2 {
			t.Fatalf("ledger = %v, orders = %v", got, f.snapshotRows(t, "order_items"))
		}
		// Amazon restates a day, publishes a late one, and no longer gives the first.
		give(seller, map[string]int{day(-5): 9, day(-4): 3, day(-3): 2})
		*at = at.Add(time.Hour)
		if f.run(t, "sync-3"); len(f.snapshotRows(t, name)) != 4 || !strings.Contains(strings.Join(f.snapshotRows(t, name), "\n"), `"ending_warehouse_balance":"9"`) {
			t.Fatalf("ledger = %v", f.snapshotRows(t, name))
		}
	})
	t.Run("an empty answer keeps the days it held", func(t *testing.T) {
		seller, f, _ := setup(t, "pro", whole())
		f.run(t, "sync-1")
		give(seller, nil)
		due(f)
		if f.run(t, "sync-2"); len(f.snapshotRows(t, name)) != 3 {
			t.Fatalf("an empty answer dropped days: %v", f.snapshotRows(t, name))
		}
	})
	t.Run("free fails it alone too", func(t *testing.T) {
		_, f, _ := setup(t, "free", gap())
		alone(t, f, "sync-1")
		if len(f.snapshotRows(t, "order_items")) != 1 {
			t.Fatal("the orders didn't sync")
		}
	})
}

// TestAmazonSellerLiveSyncs runs the real seller of
// FOUNDRY_LIVE_AMAZON_SELLER (connector's TestAmazonSellerLive says its
// JSON) through the syncer on Pro: a full read stores every table the
// app's roles read, with at least the seeded rows, then a change read
// follows it. It only reads.
func TestAmazonSellerLiveSyncs(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_AMAZON_SELLER")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_AMAZON_SELLER is not set")
	}
	var account struct {
		ClientID       string         `json:"client_id"`
		ClientSecret   string         `json:"client_secret"`
		RefreshToken   string         `json:"refresh_token"`
		Region         string         `json:"region"`
		MarketplaceIDs []string       `json:"marketplace_ids"`
		Seeded         map[string]int `json:"seeded"`
	}
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.RefreshToken == "" {
		t.Fatalf("FOUNDRY_LIVE_AMAZON_SELLER: %v", err)
	}
	settings, _ := json.Marshal(connector.AmazonSellerSettings{Region: account.Region, MarketplaceIDs: account.MarketplaceIDs,
		ClientID: account.ClientID, HistoryStart: time.Now().UTC().AddDate(0, 0, -60).Format(time.DateOnly)})
	f := amazonSellerFixture(t, "pro", "", "", string(settings), account.ClientSecret, account.RefreshToken)
	f.syncer.MaxRows, f.syncer.MaxBytes = 1_000_000, 1<<30
	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || f.store.connectors["conn-1"].ChangeCursor == nil {
		t.Fatalf("mode = %s", res.Mode)
	}
	for table, least := range account.Seeded {
		if rows := f.snapshotRows(t, table); len(rows) < least {
			t.Errorf("%s: %d rows stored, want at least %d", table, len(rows), least)
		}
	}
	for _, table := range slices.Sorted(maps.Keys(f.store.tables)) {
		rows := f.snapshotRows(t, table)
		t.Logf("%s: %d rows", table, len(rows))
		for _, row := range rows {
			if bytes.Contains([]byte(row), []byte(`"ship_city"`)) || bytes.Contains([]byte(row), []byte(`"ship_postal_code"`)) {
				t.Fatalf("%s holds a buyer's city or postal code", table)
			}
		}
	}
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("second sync mode = %s", res.Mode)
	}
}

// amazonReadBefore is cursor with each table last read d earlier.
func amazonReadBefore(t *testing.T, cursor json.RawMessage, d time.Duration) json.RawMessage {
	t.Helper()
	var c map[string]any
	if err := json.Unmarshal(cursor, &c); err != nil {
		t.Fatal(err)
	}
	for _, table := range c["tables"].(map[string]any) {
		at, err := time.Parse(time.RFC3339, table.(map[string]any)["read"].(string))
		if err != nil {
			t.Fatal(err)
		}
		table.(map[string]any)["read"] = at.Add(-d)
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestAmazonSellerVATSyncs: a restricted token Amazon refuses fails the VAT
// transactions alone, and they are read within the hour it gives one; a
// movement Amazon restates is replaced.
func TestAmazonSellerVATSyncs(t *testing.T) {
	const name = "vat_transactions"
	now := time.Now().UTC()
	day := func(n int) string { return now.AddDate(0, 0, n).Format(time.DateOnly) }
	settings := `{"region":"eu","client_id":"` + amazonClientID + `","history_start":"` + day(-10) + `","extra_tables":["` + name + `"]}`
	seller := &amazonSeller{orders: map[string]time.Time{"303-1": now.AddDate(0, 0, -3)}, unrestricted: true,
		invoice: map[string]string{day(-5): "INV-1", day(-4): "INV-2"}}
	api := seller.serve(t)
	f, at := amazonSellerFixture(t, "pro", api, api+"/auth/o2/token", settings, amazonSecret, amazonToken), time.Now()
	f.syncer.Now = func() time.Time { return at }

	_, err := f.syncer.Run(t.Context(), newSync("sync-1"))
	if fl := failure(t, err); fl.Permanent || !fl.TablesFailed || !strings.HasPrefix(fl.Message, "table "+name) || !strings.Contains(fl.Message, "lacks the Tax Invoicing role") {
		t.Fatalf("a refused token: %+v", fl)
	}
	if len(f.store.tables) != len(amazonSellerTables) || f.store.tables[name] != nil || len(f.snapshotRows(t, "order_items")) != 1 {
		t.Fatalf("tables = %v", slices.Sorted(maps.Keys(f.store.tables)))
	}
	set := func(invoice map[string]string) {
		seller.mu.Lock()
		defer seller.mu.Unlock()
		seller.unrestricted, seller.invoice = false, invoice
	}
	set(seller.invoice)
	at = at.Add(time.Hour)
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || len(f.snapshotRows(t, name)) != 2 {
		t.Fatalf("mode = %s, rows = %v", res.Mode, f.snapshotRows(t, name))
	}
	set(map[string]string{day(-5): "INV-1", day(-4): "INV-2-REV"})
	due := f.store.tables[name].ReconciledAt.Add(-24 * time.Hour)
	f.store.tables[name].ReconciledAt = &due
	f.run(t, "sync-3")
	if rows := strings.Join(f.snapshotRows(t, name), "\n"); len(f.snapshotRows(t, name)) != 2 || !strings.Contains(rows, `"INV-1"`) || !strings.Contains(rows, `"INV-2-REV"`) {
		t.Fatalf("rows = %s", rows)
	}
}
