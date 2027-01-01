package syncer

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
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

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The test credential is built at runtime, so no fixture reads as one.
var (
	ebayAppID   = "Helix-Test-PRD-" + strings.Repeat("0a", 8)
	ebayCertID  = "PRD-" + strings.Repeat("1b", 10)
	ebayRefresh = "v^1.1#i^1#r^1#" + strings.Repeat("Zz09", 12)
	ebayJWE     = strings.Join([]string{"aGVhZGVy", "a2V5", "aXY", "Y2lwaGVy", "dGFn"}, ".")
)

// ebayShop is a seller's account on a fake eBay that a test edits between
// syncs. It answers Finances only to requests signed by signedBy, and
// denied paths and GraphQL fields as scopes the refresh token lacks.
type ebayShop struct {
	mu sync.Mutex
	// user is the seller the refresh token reads.
	user                                              string
	orders, disputes, transactions, payouts, feedback map[string]map[string]any
	// fulfillments are each order's, and graph each post-order search's items.
	fulfillments map[string][]any
	graph        map[string][]any
	denied       map[string]bool
	signedBy     ed25519.PublicKey
	// down are the HTTP statuses paths and GraphQL fields answer instead, and
	// downInFull those paths answer pages of more than 25 rows, which only a
	// read, not Discover's probe, asks for.
	down, downInFull map[string]int
	// spent are the GraphQL fields whose calls are used up.
	spent map[string]bool
	// asked, when set, is told each path as it is asked for.
	asked func(path string)
	// since is the earliest time each path was asked from.
	since map[string]time.Time
}

// set edits the shop between syncs.
func (s *ebayShop) set(edit func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	edit()
}

// fails answers r for a name that is down.
func (s *ebayShop) fails(w http.ResponseWriter, name string, inFull bool) bool {
	status := s.down[name]
	if status == 0 && inFull {
		status = s.downInFull[name]
	}
	if status == 0 {
		return false
	}
	w.Header().Set("Retry-After", "7200")
	w.WriteHeader(status)
	fmt.Fprint(w, `{"errors":[{"errorId":2001,"message":"The list is broken"}]}`)
	return true
}

// ebayOrdersAlone is a shop whose refresh token reads orders alone.
func ebayOrdersAlone() *ebayShop {
	return &ebayShop{user: "u-77", orders: map[string]map[string]any{}, denied: map[string]bool{
		"/sell/fulfillment/v1/payment_dispute_summary": true, "/sell/finances/v1/transaction": true, "/sell/finances/v1/payout": true,
		"/sell/finances/v1/seller_funds_summary": true, "/commerce/feedback/v1/feedback": true, "/commerce/feedback/v1/feedback_rating_summary": true,
		"sellerOrderReturns": true, "sellerContractCancellations": true, "sellerOrderInquiries": true}}
}

func ebayStamp(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }

func ebayMoney(value string) map[string]any { return map[string]any{"value": value, "currency": "EUR"} }

func ebayShopOrder(id string, created, modified time.Time, lines ...string) map[string]any {
	items := []any{}
	for _, line := range lines {
		items = append(items, map[string]any{"lineItemId": line, "title": "Mug", "quantity": 1, "total": ebayMoney("9.99")})
	}
	return map[string]any{"orderId": id, "creationDate": ebayStamp(created), "lastModifiedDate": ebayStamp(modified),
		"orderFulfillmentStatus": "NOT_STARTED", "pricingSummary": map[string]any{"total": ebayMoney("9.99")}, "lineItems": items}
}

// ebayShopTransaction is a transaction with one fee a line item.
func ebayShopTransaction(id, kind string, at time.Time, fees ...string) map[string]any {
	charged := []any{}
	for _, fee := range fees {
		charged = append(charged, map[string]any{"feeType": fee, "amount": ebayMoney("0.35")})
	}
	return map[string]any{"transactionId": id, "transactionType": kind, "transactionStatus": "PAYOUT", "transactionDate": ebayStamp(at),
		"bookingEntry": "CREDIT", "amount": ebayMoney("9.99"), "orderId": "O1", "payoutId": "P1",
		"orderLineItems": []any{map[string]any{"lineItemId": "O1-1", "marketplaceFees": charged}}}
}

// ebayWholeShop is a shop with a row or more in every table.
func ebayWholeShop() *ebayShop {
	week := time.Now().AddDate(0, 0, -7)
	order := ebayShopOrder("O1", week, week, "O1-1")
	order["fulfillmentHrefs"] = []any{"https://api.ebay.com/sell/fulfillment/v1/order/O1/shipping_fulfillment/F1"}
	line := map[string]any{"orderLineItemId": "O1-1", "orderReference": map[string]any{"orderId": "O1"}}
	open := map[string]any{"code": "OPEN", "displayText": "Open"}
	return &ebayShop{user: "u-77", denied: map[string]bool{},
		orders: map[string]map[string]any{"O1": order},
		fulfillments: map[string][]any{"O1": {map[string]any{"fulfillmentId": "F1", "shippedDate": ebayStamp(week),
			"lineItems": []any{map[string]any{"lineItemId": "O1-1", "quantity": 1}}}}},
		disputes: map[string]map[string]any{"D1": {"paymentDisputeId": "D1", "orderId": "O1", "openDate": ebayStamp(week), "amount": ebayMoney("9.99")}},
		transactions: map[string]map[string]any{"T1 SALE": ebayShopTransaction("T1", "SALE", week, "FINAL_VALUE_FEE"),
			"T1 REFUND": ebayShopTransaction("T1", "REFUND", week.AddDate(0, 0, 1), "FINAL_VALUE_FEE")},
		payouts:  map[string]map[string]any{"P1": {"payoutId": "P1", "payoutStatus": "SUCCEEDED", "payoutDate": ebayStamp(week), "amount": ebayMoney("9.99")}},
		feedback: map[string]map[string]any{"FB1": {"feedbackId": "FB1", "feedbackEnteredDate": ebayStamp(week), "commentType": "POSITIVE"}},
		graph: map[string][]any{
			"sellerOrderReturns": {map[string]any{"returnId": "R1", "requestedAt": ebayStamp(week), "status": open,
				"returnLineItems": []any{map[string]any{"returnLineItemId": "RL1", "orderLineItem": line}}}},
			"sellerContractCancellations": {map[string]any{"cancellationId": "C1", "requestedAt": ebayStamp(week), "status": open,
				"lineItems": []any{map[string]any{"cancellationLineItemId": "CL1", "orderLineItem": line}}}},
			"sellerOrderInquiries": {map[string]any{"inquiryId": "I1", "createdAt": ebayStamp(week), "status": open,
				"lineItems": []any{map[string]any{"inquiryLineItemId": "IL1", "orderLineItem": line}}}},
		}}
}

// denyPostOrder takes the post-order scopes away, whose searches a long
// history makes many of.
func (s *ebayShop) denyPostOrder() {
	s.denied["sellerOrderReturns"], s.denied["sellerContractCancellations"], s.denied["sellerOrderInquiries"] = true, true, true
}

func (s *ebayShop) put(order map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orders[order["orderId"].(string)] = order
}

// signed says r carries signedBy's RFC 9421 signature over eBay's components.
func (s *ebayShop) signed(r *http.Request) bool {
	params := strings.TrimPrefix(r.Header.Get("Signature-Input"), "sig1=")
	signature, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(r.Header.Get("Signature"), "sig1=:"), ":"))
	base := "\"x-ebay-signature-key\": " + ebayJWE + "\n\"@method\": GET\n\"@path\": " + r.URL.EscapedPath() +
		"\n\"@authority\": " + r.Host + "\n\"@signature-params\": " + params
	return err == nil && r.Header.Get("X-Ebay-Signature-Key") == ebayJWE &&
		strings.HasPrefix(params, `("x-ebay-signature-key" "@method" "@path" "@authority");created=`) && ed25519.Verify(s.signedBy, []byte(base), signature)
}

// between keeps the rows whose field is in [from, to], in their names' order.
// A row with "servedAt" is served by that time instead: a row eBay still
// served at one sync, whatever its own date.
func ebayBetween(rows map[string]map[string]any, field, from, to string) []any {
	a, _ := time.Parse(time.RFC3339, from)
	b, _ := time.Parse(time.RFC3339, to)
	out := []any{}
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		text, _ := rows[name]["servedAt"].(string)
		if text == "" {
			text, _ = rows[name][field].(string)
		}
		if at, _ := time.Parse(time.RFC3339, text); !at.Before(a) && !at.After(b) {
			out = append(out, rows[name])
		}
	}
	return out
}

func (s *ebayShop) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		q := r.URL.Query()
		field, bounds, _ := strings.Cut(q.Get("filter"), ":[")
		from, to, _ := strings.Cut(strings.TrimSuffix(bounds, "]"), "..")
		page := func(list string, rows []any) {
			offset, _ := strconv.Atoi(q.Get("offset"))
			limit, _ := strconv.Atoi(q.Get("limit"))
			_ = json.NewEncoder(w).Encode(map[string]any{"total": len(rows), "pagination": map[string]any{"total": len(rows)},
				list: rows[min(offset, len(rows)):min(offset+limit, len(rows))]})
		}
		if at, err := time.Parse(time.RFC3339, from); err == nil && (s.since[r.URL.Path].IsZero() || at.Before(s.since[r.URL.Path])) && s.since != nil {
			s.since[r.URL.Path] = at
		}
		if s.asked != nil {
			s.asked(r.URL.Path)
		}
		if limit, _ := strconv.Atoi(q.Get("limit")); s.fails(w, r.URL.Path, limit > 25) {
			return
		}
		if s.denied[r.URL.Path] {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"errors":[{"errorId":1100,"message":"Access denied"}]}`)
			return
		}
		if s.signedBy != nil && strings.HasPrefix(r.URL.Path, "/sell/finances/") && !s.signed(r) {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"errors":[{"errorId":215120,"message":"Signature validation failed"}]}`)
			return
		}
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
			fmt.Fprintf(w, `{"userId":%q,"username":"acme-shop","registrationMarketplaceId":"EBAY_DE"}`, s.user)
		case "/graphql":
			var body struct {
				Query     string
				Variables struct {
					Input struct {
						InitialPage struct{ Filter map[string]any }
					}
				}
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			_, search, _ := strings.Cut(body.Query, "{ ")
			search, _, _ = strings.Cut(search, "(")
			if s.fails(w, search, false) {
				return
			}
			if s.spent[search] {
				fmt.Fprint(w, `{"errors":[{"message":"Rate limited","extensions":{"errorCode":"RATE_LIMITED"}}],"data":null}`)
				return
			}
			if s.denied[search] {
				fmt.Fprint(w, `{"errors":[{"message":"Insufficient permissions","extensions":{"errorCode":"FORBIDDEN"}}],"data":null}`)
				return
			}
			filter := body.Variables.Input.InitialPage.Filter
			list := map[string]string{"sellerOrderReturns": "orderReturns", "sellerContractCancellations": "contractCancellations",
				"sellerOrderInquiries": "orderInquiries"}[search]
			window, _ := filter["dateRange"].(map[string]any)
			if window == nil {
				window, _ = filter["createdBetween"].(map[string]any)
			}
			rows := map[string]map[string]any{}
			for i, item := range s.graph[search] {
				rows[strconv.Itoa(i)] = item.(map[string]any)
			}
			items := []any{}
			if preset, _ := filter["presets"].(string); preset == "" || preset == "CLOSED" {
				at := map[bool]string{true: "createdAt", false: "requestedAt"}[search == "sellerOrderInquiries"]
				items = ebayBetween(rows, at, window["startDateTime"].(string), window["endDateTime"].(string))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{search: map[string]any{list: items, "pagination": map[string]any{}}}})
		case "/sell/fulfillment/v1/order":
			page("orders", ebayBetween(s.orders, map[string]string{"creationdate": "creationDate", "lastmodifieddate": "lastModifiedDate"}[field], from, to))
		case "/sell/fulfillment/v1/payment_dispute_summary":
			page("paymentDisputeSummaries", ebayBetween(s.disputes, "openDate", q.Get("open_date_from"), q.Get("open_date_to")))
		case "/sell/finances/v1/transaction":
			page("transactions", ebayBetween(s.transactions, field, from, to))
		case "/sell/finances/v1/payout":
			page("payouts", ebayBetween(s.payouts, field, from, to))
		case "/sell/finances/v1/seller_funds_summary":
			_ = json.NewEncoder(w).Encode(map[string]any{"totalFunds": ebayMoney("12.50"), "availableFunds": ebayMoney("12.50")})
		case "/commerce/feedback/v1/feedback":
			page("feedbackEntries", ebayBetween(s.feedback, "feedbackEnteredDate", "2000-01-01T00:00:00Z", ebayStamp(time.Now())))
		case "/commerce/feedback/v1/feedback_rating_summary":
			fmt.Fprint(w, `{"feedbackRatingSummary":[{"ratingSummaryByRatingType":[{"userRoleType":"SELLER","period":{"value":365},`+
				`"feedbackMetrics":[{"metricName":"AVG","metricValue":4.9},{"metricName":"COUNT","metricValue":12}]}]}]}`)
		default:
			if id, ok := strings.CutPrefix(strings.TrimSuffix(r.URL.Path, "/shipping_fulfillment"), "/sell/fulfillment/v1/order/"); ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"fulfillments": s.fulfillments[id]})
				return
			}
			t.Errorf("eBay was asked for %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// ebayFixture syncs shop on a plan, reading from start, with signingKey (""
// for none).
func ebayFixture(t *testing.T, code string, shop *ebayShop, start time.Time, signingKey string) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "ebay", ebaySettings(start), plan{code: code})
	url := shop.serve(t)
	endpoints := connector.DefaultEndpoints()
	endpoints.Ebay, endpoints.EbayZ, endpoints.EbayGraphQL = url, url, url+"/graphql"
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	jwe := ""
	if signingKey != "" {
		jwe = ebayJWE
	}
	conn := f.store.connectors["conn-1"]
	var err error
	secret := connector.EbaySecret(ebayCertID, ebayRefresh, signingKey, jwe)
	if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal([]byte(secret), connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	return f
}

func ebaySettings(start time.Time) string {
	return fmt.Sprintf(`{"client_id":%q,"history_start":%q}`, ebayAppID, start.UTC().Format(time.DateOnly))
}

// ebayRows are a table's stored rows as the columns named, sorted.
func ebayRows(t *testing.T, f fixture, table string, columns ...string) []string {
	t.Helper()
	out := []string{}
	for _, line := range f.snapshotRows(t, table) {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		values := make([]string, len(columns))
		for i, column := range columns {
			values[i] = fmt.Sprint(row[column])
		}
		out = append(out, strings.Join(values, " "))
	}
	slices.Sort(out)
	return out
}

// TestEbaySyncs runs eBay through the syncer. Free reads every table in
// full on every sync. Pro reads in full first, then follows orders by
// their last change: an edited order replaces its line items.
func TestEbaySyncs(t *testing.T) {
	long, start := time.Now().AddDate(0, -3, 0), time.Now().AddDate(-2, 0, 0)
	shop := func() *ebayShop {
		s := ebayOrdersAlone()
		s.put(ebayShopOrder("O1", long, long, "O1-1", "O1-2"))
		s.put(ebayShopOrder("O2", long, long, "O2-1"))
		return s
	}
	lines := func(t *testing.T, f fixture) []string {
		return ebayRows(t, f, "order_line_items", "line_item_id", "order_id")
	}
	t.Run("free reads every table in full on every sync", func(t *testing.T) {
		f := ebayFixture(t, "free", shop(), start, "")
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
		f := ebayFixture(t, "pro", s, start, "")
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

// ebaySigningKey is a Key Management key: its private key as eBay returns
// it, base64 of PKCS #8 DER, and the public key eBay checks with.
func ebaySigningKey(t *testing.T) (string, ed25519.PublicKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(der), public
}

// TestEbaySyncsASignedSeller syncs every table of a seller whose Finances
// eBay answers only when signed: payouts and transactions land with one row
// a key, and a sync of an unchanged seller changes no table.
func TestEbaySyncsASignedSeller(t *testing.T) {
	t.Parallel()
	key, public := ebaySigningKey(t)
	shop := ebayWholeShop()
	shop.signedBy = public
	start := time.Now().AddDate(0, 0, -20) // one window a search, as eBay's calls are paced

	f := ebayFixture(t, "free", shop, start, key)
	want := map[string][]string{
		"orders": {"O1"}, "order_line_items": {"O1-1"}, "shipping_fulfillments": {"F1"}, "shipping_fulfillment_line_items": {"O1-1"},
		"payment_disputes": {"D1"}, "transactions": {"T1:REFUND", "T1:SALE"}, "transaction_fees": {"T1:REFUND", "T1:SALE"}, "payouts": {"P1"},
		"seller_funds": {"u-77"}, "returns": {"R1"}, "return_line_items": {"RL1"}, "cancellations": {"C1"}, "cancellation_line_items": {"CL1"},
		"inquiries": {"I1"}, "inquiry_line_items": {"IL1"}, "feedback": {"FB1"},
		"feedback_rating_summary": {"DSR_COMMUNICATION", "DSR_ITEM_AS_DESCRIBED", "DSR_SHIPPING_CHARGES", "DSR_SHIPPING_TIME", "ITEM_RATING",
			"ON_TIME_DELIVERY", "OVERALL_EXPERIENCE"},
	}
	column := map[string]string{"orders": "order_id", "shipping_fulfillments": "fulfillment_id", "payment_disputes": "payment_dispute_id",
		"transactions": "transaction_key", "transaction_fees": "transaction_key", "payouts": "payout_id", "seller_funds": "user_id",
		"returns": "return_id", "return_line_items": "return_line_item_id", "cancellations": "cancellation_id",
		"cancellation_line_items": "cancellation_line_item_id", "inquiries": "inquiry_id", "inquiry_line_items": "inquiry_line_item_id",
		"feedback": "feedback_id", "feedback_rating_summary": "rating_type"}
	for _, id := range []string{"sync-1", "sync-2"} {
		res := f.run(t, id)
		if id != "sync-1" && len(res.Changed) != 0 {
			t.Fatalf("%s of an unchanged seller changed %v", id, res.Changed)
		}
		if tables := slices.Sorted(maps.Keys(f.store.tables)); !slices.Equal(tables, slices.Sorted(maps.Keys(want))) {
			t.Fatalf("%s: tables = %v", id, tables)
		}
		for table, keys := range want {
			by := cmp.Or(column[table], "line_item_id")
			if got := ebayRows(t, f, table, by); !slices.Equal(got, keys) {
				t.Errorf("%s: %s = %v, want %v", id, table, got, keys)
			}
		}
	}

	t.Run("an unsigned connection reads every other table", func(t *testing.T) {
		f := ebayFixture(t, "free", shop, start, "")
		f.run(t, "sync-1")
		for _, table := range []string{"transactions", "transaction_fees", "payouts", "seller_funds"} {
			if f.store.tables[table] != nil {
				t.Errorf("%s synced unsigned", table)
			}
		}
		if len(f.store.tables) != len(want)-4 {
			t.Errorf("tables = %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
	})
}

// TestEbayFollowsARefundWithItsSalesID: a sale and its refund may share an
// ID, so reading the refund again leaves the older sale's fees.
func TestEbayFollowsARefundWithItsSalesID(t *testing.T) {
	t.Parallel()
	shop := ebayWholeShop()
	shop.denyPostOrder()
	shop.transactions["T1 SALE"] = ebayShopTransaction("T1", "SALE", time.Now().AddDate(0, -4, 0), "FINAL_VALUE_FEE", "INTERNATIONAL_FEE")
	f := ebayFixture(t, "pro", shop, time.Now().AddDate(-2, 0, 0), "")
	f.run(t, "sync-1")
	shop.mu.Lock()
	shop.transactions["T1 REFUND"] = ebayShopTransaction("T1", "REFUND", time.Now().AddDate(0, 0, -6), "REGULATORY_OPERATING_FEE")
	shop.mu.Unlock()
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	want := []string{"REFUND REGULATORY_OPERATING_FEE", "SALE FINAL_VALUE_FEE", "SALE INTERNATIONAL_FEE"}
	if got := ebayRows(t, f, "transaction_fees", "transaction_type", "fee_type"); !slices.Equal(got, want) {
		t.Fatalf("fees = %v, want %v", got, want)
	}
}

// TestEbayKeepsWhatEbayNoLongerServes: a row past eBay's window stays as it
// was stored, one eBay deleted inside it goes, and a later history start
// drops what is before it.
func TestEbayKeepsWhatEbayNoLongerServes(t *testing.T) {
	t.Parallel()
	now := time.Now()
	shop := ebayWholeShop()
	shop.denyPostOrder()
	served := func(row map[string]any) map[string]any {
		row["servedAt"] = ebayStamp(now.AddDate(0, 0, -9))
		return row
	}
	dispute := func(id string, at time.Time) map[string]any {
		return map[string]any{"paymentDisputeId": id, "openDate": ebayStamp(at)}
	}
	payout := func(id string, at time.Time) map[string]any {
		return map[string]any{"payoutId": id, "payoutDate": ebayStamp(at)}
	}
	old, recent := now.AddDate(-6, 0, 0), now.AddDate(0, 0, -9)
	shop.orders["OLD"], shop.orders["GONE"] = served(ebayShopOrder("OLD", old, old, "OLD-1")), ebayShopOrder("GONE", recent, recent, "GONE-1")
	shop.disputes["OLD"], shop.disputes["GONE"] = served(dispute("OLD", old)), dispute("GONE", recent)
	shop.transactions["OLD"], shop.transactions["GONE"] = served(ebayShopTransaction("OLD", "SALE", old, "FEE")), ebayShopTransaction("GONE", "SALE", recent, "FEE")
	shop.payouts["OLD"], shop.payouts["GONE"] = served(payout("OLD", old)), payout("GONE", recent)
	f := ebayFixture(t, "free", shop, now.AddDate(-7, 0, 0), "")
	columns := map[string]string{"orders": "order_id", "order_line_items": "order_id", "payment_disputes": "payment_dispute_id",
		"transactions": "transaction_id", "transaction_fees": "transaction_id", "payouts": "payout_id"}
	holds := func(sync string, want string, are bool) {
		t.Helper()
		for table, column := range columns {
			if slices.Contains(ebayRows(t, f, table, column), want) != are {
				t.Errorf("%s: %s in %s = %v", sync, want, table, !are)
			}
		}
	}
	f.run(t, "sync-1")
	holds("sync-1", "OLD", true)
	holds("sync-1", "GONE", true)
	shop.mu.Lock()
	for _, rows := range []map[string]map[string]any{shop.orders, shop.disputes, shop.transactions, shop.payouts} {
		delete(rows, "OLD")
		delete(rows, "GONE")
	}
	shop.mu.Unlock()
	f.run(t, "sync-2")
	holds("sync-2", "OLD", true)
	holds("sync-2", "GONE", false)
	f.store.connectors["conn-1"].Config = json.RawMessage(ebaySettings(now.AddDate(-1, 0, 0)))
	f.run(t, "sync-3")
	holds("sync-3", "OLD", false)
}

// TestEbayFailsOneListAlone: a list eBay fails fails its own tables, which
// keep their rows, while the others publish and the sync says which failed.
func TestEbayFailsOneListAlone(t *testing.T) {
	t.Parallel()
	const (
		orders, payouts, transactions = "/sell/fulfillment/v1/order", "/sell/finances/v1/payout", "/sell/finances/v1/transaction"
		feedback                      = "/commerce/feedback/v1/feedback"
	)
	orderTables := []string{"order_line_items", "orders", "shipping_fulfillment_line_items", "shipping_fulfillments"}
	month, year := time.Now().AddDate(0, 0, -20), time.Now().AddDate(-1, 0, 0)
	noPostOrder := func() *ebayShop {
		shop := ebayWholeShop()
		shop.denyPostOrder()
		return shop
	}
	// fails runs a sync that must fail tables alone, whose others synced.
	fails := func(t *testing.T, f fixture, id string, tables ...string) {
		t.Helper()
		_, err := f.syncer.Run(t.Context(), newSync(id))
		got := failure(t, err)
		if !got.TablesFailed || got.Permanent || strings.Count(got.Message, "can't be synced") != len(tables) {
			t.Fatalf("%s failed as %+v, want %v alone", id, got, tables)
		}
		for _, table := range tables {
			if !strings.Contains(got.Message, "table "+table+" can't be synced: ") {
				t.Errorf("%s: %q doesn't name %s", id, got.Message, table)
			}
		}
	}

	t.Run("free reads the rest, and keeps what a failed list held", func(t *testing.T) {
		t.Parallel()
		shop := ebayWholeShop()
		f := ebayFixture(t, "free", shop, month, "")
		failed := []string{"payouts", "returns", "return_line_items", "feedback"}
		broken := func() {
			shop.down = map[string]int{feedback: http.StatusBadRequest, "sellerOrderReturns": http.StatusNotImplemented}
			shop.downInFull = map[string]int{payouts: http.StatusBadRequest}
		}
		shop.set(broken)
		fails(t, f, "sync-1", failed...)
		for _, table := range failed {
			if f.store.tables[table] != nil {
				t.Errorf("%s has a snapshot of a list eBay failed", table)
			}
		}
		if len(f.store.tables) != 13 {
			t.Fatalf("tables = %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
		shop.set(func() { shop.down, shop.downInFull = nil, nil })
		f.run(t, "sync-2")
		shop.set(func() {
			broken()
			shop.feedback, shop.payouts = nil, nil
			shop.orders["O2"] = ebayShopOrder("O2", month.AddDate(0, 0, 1), month.AddDate(0, 0, 1), "O2-1")
		})
		fails(t, f, "sync-3", failed...)
		for table, want := range map[string][]string{"feedback": {"FB1"}, "payouts": {"P1"}, "returns": {"R1"}, "orders": {"O1", "O2"}} {
			column := map[string]string{"feedback": "feedback_id", "payouts": "payout_id", "returns": "return_id", "orders": "order_id"}[table]
			if got := ebayRows(t, f, table, column); !slices.Equal(got, want) {
				t.Errorf("%s = %v, want %v", table, got, want)
			}
		}
	})

	t.Run("pro publishes the orders while Finances' first read fails", func(t *testing.T) {
		t.Parallel()
		shop := noPostOrder()
		shop.downInFull = map[string]int{payouts: http.StatusBadRequest, transactions: http.StatusBadRequest}
		f := ebayFixture(t, "pro", shop, year, "")
		fails(t, f, "sync-1", "transactions", "transaction_fees", "payouts")
		if f.store.tables["orders"] == nil || f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatalf("tables = %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
		shop.set(func() { shop.downInFull = nil })
		f.run(t, "sync-2")
		if got := ebayRows(t, f, "transactions", "transaction_key"); !slices.Equal(got, []string{"T1:REFUND", "T1:SALE"}) {
			t.Fatalf("transactions = %v", got)
		}
		// Stored, they are followed: the next sync reads their last 60 days.
		shop.set(func() { shop.since = map[string]time.Time{} })
		if res := f.run(t, "sync-3"); res.Mode != model.ConnectorSyncChanges {
			t.Fatalf("mode = %s", res.Mode)
		}
		if from := shop.since[transactions]; time.Since(from) > 62*24*time.Hour {
			t.Fatalf("the change read asked for transactions since %s", from)
		}
	})

	t.Run("pro publishes the orders while their fulfillments can't be read", func(t *testing.T) {
		t.Parallel()
		shop := noPostOrder()
		shop.down = map[string]int{orders + "/O1/shipping_fulfillment": http.StatusNotImplemented}
		f := ebayFixture(t, "pro", shop, year, "")
		shipping := []string{"shipping_fulfillments", "shipping_fulfillment_line_items"}
		fails(t, f, "sync-1", shipping...)
		if f.store.tables["orders"] == nil || f.store.tables["shipping_fulfillments"] != nil || f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatalf("tables = %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
		shop.set(func() { shop.down = nil })
		f.run(t, "sync-2")
		if got := ebayRows(t, f, "shipping_fulfillments", "order_id", "fulfillment_id"); !slices.Equal(got, []string{"O1 F1"}) {
			t.Fatalf("fulfillments = %v", got)
		}
		// Stored, they are followed through the orders that change.
		shop.set(func() {
			shop.orders["O1"]["lastModifiedDate"] = ebayStamp(time.Now())
			shop.fulfillments["O1"] = append(shop.fulfillments["O1"], map[string]any{"fulfillmentId": "F2"})
		})
		if res := f.run(t, "sync-3"); res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "shipping_fulfillments") {
			t.Fatalf("sync-3 = %+v", res)
		}
		if got := ebayRows(t, f, "shipping_fulfillments", "order_id", "fulfillment_id"); !slices.Equal(got, []string{"O1 F1", "O1 F2"}) {
			t.Fatalf("fulfillments = %v", got)
		}
	})

	t.Run("fulfillments left unread keep their rows, and the sync says so", func(t *testing.T) {
		t.Parallel()
		shop := noPostOrder()
		older := time.Now().AddDate(0, 0, -15)
		shop.orders["O0"] = ebayShopOrder("O0", older, older, "O0-1")
		shop.orders["O0"]["fulfillmentHrefs"] = []any{"F0"}
		shop.fulfillments["O0"] = []any{map[string]any{"fulfillmentId": "F0"}}
		f := ebayFixture(t, "free", shop, month, "")
		f.run(t, "sync-1")
		shop.set(func() { shop.down = map[string]int{orders + "/O0/shipping_fulfillment": http.StatusNotImplemented} })
		res := f.run(t, "sync-2")
		if len(res.Gaps) != 2 || !strings.Contains(strings.Join(res.Gaps, " "), "shipping_fulfillments: the shipping fulfillments of 1 of 2 orders weren't read: eBay failed (HTTP 501)") ||
			!strings.Contains(res.Gaps[0], older.UTC().Format(time.DateOnly)) {
			t.Fatalf("gaps = %q", res.Gaps)
		}
		if got := ebayRows(t, f, "shipping_fulfillments", "order_id", "fulfillment_id"); !slices.Equal(got, []string{"O0 F0", "O1 F1"}) {
			t.Fatalf("fulfillments = %v", got)
		}
	})

	t.Run("pro asks the searches and the feedback every six hours", func(t *testing.T) {
		t.Parallel()
		shop := ebayWholeShop()
		asked := 0
		shop.asked = func(path string) {
			if path == "/graphql" || path == feedback {
				asked++
			}
		}
		f := ebayFixture(t, "pro", shop, month, "")
		now := time.Now()
		f.syncer.Now = func() time.Time { return now }
		f.run(t, "sync-1")
		const probes = 4 // a page of each of the three searches and of the feedback
		whole := asked
		shop.set(func() {
			shop.feedback["FB2"] = map[string]any{"feedbackId": "FB2", "feedbackEnteredDate": ebayStamp(time.Now())}
			asked = 0
		})
		now = now.Add(time.Hour)
		f.run(t, "sync-2")
		if got := ebayRows(t, f, "feedback", "feedback_id"); asked != probes || !slices.Equal(got, []string{"FB1"}) || len(ebayRows(t, f, "returns", "return_id")) != 1 {
			t.Fatalf("an hour later: %d calls, feedback = %v", asked, got)
		}
		asked = 0
		now = now.Add(6 * time.Hour)
		f.run(t, "sync-3")
		if got := ebayRows(t, f, "feedback", "feedback_id"); asked != whole || !slices.Equal(got, []string{"FB1", "FB2"}) {
			t.Fatalf("seven hours later: %d calls, want %d, feedback = %v", asked, whole, got)
		}
	})

	t.Run("a search whose calls are used up fails alone", func(t *testing.T) {
		t.Parallel()
		shop := ebayWholeShop()
		shop.spent = map[string]bool{"sellerOrderReturns": true}
		f := ebayFixture(t, "pro", shop, month, "")
		fails(t, f, "sync-1", "returns", "return_line_items")
		if f.store.tables["orders"] == nil || f.store.tables["cancellations"] == nil || f.store.connectors["conn-1"].ChangeCursor == nil {
			t.Fatalf("tables = %v", slices.Sorted(maps.Keys(f.store.tables)))
		}
	})

	t.Run("pro misses no order changed while the orders were down", func(t *testing.T) {
		t.Parallel()
		shop := noPostOrder()
		f := ebayFixture(t, "pro", shop, year, "")
		f.run(t, "sync-1")
		shop.set(func() {
			shop.down = map[string]int{orders: http.StatusBadRequest}
			shop.disputes["D2"] = map[string]any{"paymentDisputeId": "D2", "openDate": ebayStamp(time.Now().Add(-time.Hour))}
			// Changed further back than a change read of a later cursor reaches.
			shop.orders["O2"] = ebayShopOrder("O2", month, time.Now().Add(-2*time.Hour), "O2-1")
		})
		fails(t, f, "sync-2", orderTables...)
		if got := ebayRows(t, f, "payment_disputes", "payment_dispute_id"); !slices.Equal(got, []string{"D1", "D2"}) {
			t.Fatalf("disputes = %v", got)
		}
		if got := ebayRows(t, f, "orders", "order_id"); !slices.Equal(got, []string{"O1"}) {
			t.Fatalf("orders = %v", got)
		}
		shop.set(func() { shop.down = nil })
		f.run(t, "sync-3")
		if got := ebayRows(t, f, "orders", "order_id"); !slices.Equal(got, []string{"O1", "O2"}) {
			t.Fatalf("orders = %v", got)
		}
	})

	t.Run("orders a full read of a followed connection fails on fail the sync", func(t *testing.T) {
		t.Parallel()
		shop := noPostOrder()
		f := ebayFixture(t, "pro", shop, year, "")
		f.run(t, "sync-1")
		cursor := string(f.store.connectors["conn-1"].ChangeCursor)
		shop.set(func() { shop.downInFull = map[string]int{orders: http.StatusBadRequest} })
		full := newSync("sync-2")
		full.Mode = model.ConnectorSyncFull
		_, err := f.syncer.Run(t.Context(), full)
		if got := failure(t, err); got.TablesFailed || !strings.Contains(got.Message, "The list is broken") {
			t.Fatalf("failure = %+v", got)
		}
		if got := string(f.store.connectors["conn-1"].ChangeCursor); got != cursor {
			t.Fatalf("the cursor moved from %s to %s", cursor, got)
		}
	})

	t.Run("a sync that fails reads no list again for one that failed alone", func(t *testing.T) {
		t.Parallel()
		shop := noPostOrder()
		shop.downInFull = map[string]int{payouts: http.StatusBadRequest, feedback: http.StatusTooManyRequests}
		reads := 0
		shop.asked = func(path string) {
			if path == orders {
				reads++
			}
		}
		f := ebayFixture(t, "free", shop, month, "")
		_, err := f.syncer.Run(t.Context(), newSync("sync-1"))
		if got := failure(t, err); got.TablesFailed || !ebayWaits(err) {
			t.Fatalf("failure = %+v", got)
		}
		if reads != 2 { // the probe's page and the read's
			t.Fatalf("asked for the orders %d times", reads)
		}
	})

	t.Run("a list that stays down is read in full once it is back", func(t *testing.T) {
		t.Parallel()
		shop := noPostOrder()
		f := ebayFixture(t, "pro", shop, year, "")
		f.run(t, "sync-1")
		f.run(t, "sync-2")
		shop.set(func() {
			shop.down = map[string]int{transactions: http.StatusBadGateway, orders: http.StatusBadRequest}
			// Older than the 60 days a change read restates.
			shop.transactions["T0"] = ebayShopTransaction("T0", "SALE", time.Now().AddDate(0, 0, -100), "FEE")
			shop.orders["O2"] = ebayShopOrder("O2", month, time.Now().Add(-2*time.Hour), "O2-1")
		})
		down := append([]string{"transactions", "transaction_fees"}, orderTables...)
		fails(t, f, "sync-3", down...)
		fails(t, f, "sync-4", down...)
		shop.set(func() { shop.down = nil })
		f.run(t, "sync-5")
		if got := ebayRows(t, f, "transactions", "transaction_key"); !slices.Equal(got, []string{"T0:SALE", "T1:REFUND", "T1:SALE"}) {
			t.Fatalf("transactions = %v", got)
		}
		if got := ebayRows(t, f, "orders", "order_id"); !slices.Equal(got, []string{"O1", "O2"}) {
			t.Fatalf("orders = %v", got)
		}
		if res := f.run(t, "sync-6"); res.Mode != model.ConnectorSyncChanges || len(res.Changed) != 0 {
			t.Fatalf("sync-6 = %+v", res)
		}
	})

	t.Run("a first sync no list answers fails", func(t *testing.T) {
		t.Parallel()
		shop := ebayOrdersAlone()
		shop.down = map[string]int{orders: http.StatusBadRequest}
		f := ebayFixture(t, "free", shop, month, "")
		_, err := f.syncer.Run(t.Context(), newSync("sync-1"))
		if got := failure(t, err); got.TablesFailed || got.Permanent || !strings.Contains(got.Message, "table orders can't be synced: ") {
			t.Fatalf("failure = %+v", got)
		}
	})

	t.Run("what is every list's fails the sync", func(t *testing.T) {
		t.Parallel()
		key, _ := ebaySigningKey(t)
		_, other := ebaySigningKey(t)
		for _, c := range []struct {
			name, signingKey string
			shop             func(s *ebayShop, cancel func())
			permanent        bool
			is               func(error) bool
		}{
			{"a spent limit", "", func(s *ebayShop, _ func()) { s.down = map[string]int{feedback: http.StatusTooManyRequests} }, false, ebayWaits},
			{"a limit spent mid-read", "", func(s *ebayShop, _ func()) { s.downInFull = map[string]int{feedback: http.StatusTooManyRequests} }, false, ebayWaits},
			{"a rejected token", "", func(s *ebayShop, _ func()) { s.down = map[string]int{feedback: http.StatusUnauthorized} }, true, nil},
			{"a token rejected mid-read", "", func(s *ebayShop, _ func()) { s.downInFull = map[string]int{feedback: http.StatusUnauthorized} }, true, nil},
			{"a wrong signing key", key, func(s *ebayShop, _ func()) { s.signedBy = other }, true, nil},
			{"a sign-in eBay fails mid-read", "", func(s *ebayShop, _ func()) {
				s.downInFull = map[string]int{feedback: http.StatusUnauthorized}
				s.asked = func(path string) {
					if path == orders {
						s.down = map[string]int{"/identity/v1/oauth2/token": http.StatusServiceUnavailable}
					}
				}
			}, false, nil},
			{"a cancelled sync", "", func(s *ebayShop, cancel func()) {
				s.downInFull = map[string]int{feedback: http.StatusBadRequest}
				reads := 0
				s.asked = func(path string) {
					if path == feedback {
						if reads++; reads == 2 { // the probe asks first
							cancel()
						}
					}
				}
			}, false, nil},
		} {
			ctx, cancel := context.WithCancel(t.Context())
			shop := noPostOrder()
			c.shop(shop, cancel)
			f := ebayFixture(t, "free", shop, month, c.signingKey)
			_, err := f.syncer.Run(ctx, newSync("sync-1"))
			cancel()
			got := failure(t, err)
			if got.TablesFailed || got.Permanent != c.permanent || c.is != nil && !c.is(err) {
				t.Errorf("%s: failure = %+v", c.name, got)
			}
			if len(f.store.tables) != 0 {
				t.Errorf("%s: published %v", c.name, slices.Sorted(maps.Keys(f.store.tables)))
			}
		}
	})
}

// ebayWaits says err is a limit the sync waits out.
func ebayWaits(err error) bool {
	var limited *connector.RateLimitError
	return errors.As(err, &limited)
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
