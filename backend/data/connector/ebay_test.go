package connector

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

// The test credential has the shapes eBay's do and is built at runtime, so
// no fixture reads as one.
var (
	ebayTestAppID   = "Helix-Test-PRD-" + strings.Repeat("0a", 8)
	ebayTestCertID  = "PRD-" + strings.Repeat("1b", 10)
	ebayTestRefresh = "v^1.1#i^1#r^1#" + strings.Repeat("Zz09", 12)
	ebayTestJWE     = strings.Join([]string{"aGVhZGVy", "a2V5", "aXY", "Y2lwaGVy", "dGFn"}, ".")
)

// ebayTestKey is an Ed25519 signing key as the Key Management API returns
// its private key: base64 of PKCS #8 DER.
func ebayTestKey(t *testing.T) (string, ed25519.PublicKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(der), public
}

// ebayFake is a seller's account on a fake eBay: what each API holds, and
// how it misbehaves.
type ebayFake struct {
	t  *testing.T
	mu sync.Mutex

	orders, disputes, transactions, payouts, feedback []map[string]any
	fulfillments                                      map[string][]map[string]any
	graph                                             map[string][]map[string]any
	// forbidden answers a path, or a GraphQL field, as a scope the token lacks.
	forbidden map[string]bool
	// signWith makes Finances want requests signed by its key.
	signWith ed25519.PublicKey
	// expired answers the next requests' access tokens 401.
	expired int
	// status answers a path, or a GraphQL field, with that HTTP status; graphErr
	// answers every GraphQL query with an error of those extensions.
	status   map[string]int
	graphErr string
	// refuses answers a path with an HTTP status and one of eBay's error IDs.
	refuses map[string][2]int
	// retryAfter is the Retry-After such an answer carries, "" for none.
	retryAfter string
	calls      []string
	tokens     int
	// paged runs after each page of a list, before the next is asked for.
	paged func()
	// most caps a page's rows below the limit asked for, 0 for none.
	most int
	// withheld is the ID of a row eBay counts but leaves out of its page.
	withheld string
	// shipping runs before an order's shipping fulfillments are answered.
	shipping func(order string)
}

// ebayLimits are the least and most limit each list takes, by eBay's OpenAPI
// documents.
var ebayLimits = map[string][2]int{"orders": {1, 200}, "paymentDisputeSummaries": {1, 200}, "transactions": {1, 1000},
	"payouts": {1, 200}, "feedbackEntries": {25, 200}}

func newEbayFake(t *testing.T) *ebayFake {
	return &ebayFake{t: t, fulfillments: map[string][]map[string]any{}, graph: map[string][]map[string]any{}, forbidden: map[string]bool{},
		status: map[string]int{}}
}

// edit changes the fake between reads: a test eBay refused may have calls
// still under way.
func (f *ebayFake) edit(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *ebayFake) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

var ebayFilterRange = regexp.MustCompile(`^(\w+):\[(.+)\.\.(.+)\]$`)

// within says row's field is in the filter's range, as eBay reads its bounds.
func ebayWithin(row map[string]any, field string, from, to string) bool {
	at, _ := time.Parse(time.RFC3339, ebayString(row, field))
	a, _ := time.Parse(time.RFC3339, from)
	b, _ := time.Parse(time.RFC3339, to)
	return !at.Before(a) && !at.After(b)
}

// page answers one page. It refuses an offset that is no multiple of the
// limit, as eBay's Browse API does: eBay doesn't say that Finances and
// Feedback take one.
func (f *ebayFake) page(w http.ResponseWriter, list string, rows []map[string]any, q url.Values) {
	offset, _ := strconv.Atoi(q.Get("offset"))
	limit, _ := strconv.Atoi(cmpOr(q.Get("limit"), "50"))
	if limit < ebayLimits[list][0] || limit > ebayLimits[list][1] || offset%limit != 0 {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"errors":[{"errorId":31000,"message":"Invalid offset %d or limit %d"}]}`, offset, limit)
		return
	}
	if f.most > 0 {
		limit = min(limit, f.most)
	}
	end := min(offset+limit, len(rows))
	page := []map[string]any{}
	if offset < len(rows) {
		page = slices.DeleteFunc(slices.Clone(rows[offset:end]), func(row map[string]any) bool {
			return f.withheld != "" && (row["orderId"] == f.withheld || row["feedbackId"] == f.withheld)
		})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"total": len(rows), list: page,
		"pagination": map[string]any{"total": len(rows)}})
	if f.paged != nil {
		f.paged()
	}
}

func cmpAny(a, b any) any {
	if a != nil {
		return a
	}
	return b
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ebayApizPath is what apiz.ebay.com serves, by the servers eBay's OpenAPI
// documents name.
var ebayApizPath = regexp.MustCompile(`^/(sell/finances|commerce/identity|sell/fulfillment/v1/payment_dispute)`)

func (f *ebayFake) serve() string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if order, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/sell/fulfillment/v1/order/"), "/shipping_fulfillment"); ok && f.shipping != nil {
			f.shipping(order)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.URL.Path+"?"+r.URL.RawQuery)
		if apiz := ebayApizPath.MatchString(r.URL.Path); apiz != strings.HasPrefix(r.Host, "localhost") {
			w.WriteHeader(http.StatusNotFound) // each host serves its own APIs only
			return
		}
		if r.URL.Path == "/identity/v1/oauth2/token" {
			_ = r.ParseForm()
			id, secret, _ := r.BasicAuth()
			switch {
			case f.status[r.URL.Path] != 0:
				w.Header().Set("Retry-After", f.retryAfter)
				w.WriteHeader(f.status[r.URL.Path])
			case id != ebayTestAppID || secret != ebayTestCertID:
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `{"error":"invalid_client","error_description":"client authentication failed"}`)
			case r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != ebayTestRefresh:
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"invalid_grant","error_description":"the provided authorization refresh token is invalid"}`)
			default:
				f.tokens++
				fmt.Fprintf(w, `{"access_token":"v^1.1#access%d","expires_in":7200,"token_type":"User Access Token"}`, f.tokens)
			}
			return
		}
		if f.expired > 0 {
			f.expired--
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"errors":[{"errorId":1001,"message":"Invalid access token"}]}`)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer v^1.1#access") {
			f.t.Errorf("%s sent no access token", r.URL.Path)
		}
		if code := f.status[r.URL.Path]; code != 0 {
			w.Header().Set("Retry-After", f.retryAfter)
			w.WriteHeader(code)
			fmt.Fprint(w, `{"errors":[{"errorId":2001,"message":"Too many requests"}]}`)
			return
		}
		if refusal, ok := f.refuses[r.URL.Path]; ok {
			w.WriteHeader(refusal[0])
			fmt.Fprintf(w, `{"errors":[{"errorId":%d,"message":"not found"}]}`, refusal[1])
			return
		}
		if r.URL.Path == "/graphql" {
			f.graphql(w, r)
			return
		}
		if f.forbidden[r.URL.Path] {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"errors":[{"errorId":1100,"category":"REQUEST","message":"Access denied"}]}`)
			return
		}
		q := r.URL.Query()
		if strings.HasPrefix(r.URL.Path, "/sell/finances/") && f.signWith != nil {
			if why := ebayCheckSignature(r, f.signWith); why != "" {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprintf(w, `{"errors":[{"errorId":215001,"message":%q}]}`, why)
				return
			}
		}
		ranged := func(rows []map[string]any, field string) []map[string]any {
			m := ebayFilterRange.FindStringSubmatch(q.Get("filter"))
			if m == nil {
				return rows
			}
			name := map[string]string{"creationdate": "creationDate", "lastmodifieddate": "lastModifiedDate"}[m[1]]
			return slices.DeleteFunc(slices.Clone(rows), func(row map[string]any) bool { return !ebayWithin(row, cmpOr(name, field), m[2], m[3]) })
		}
		switch path := r.URL.Path; {
		case path == "/commerce/identity/v1/user/":
			fmt.Fprint(w, `{"userId":"u-77","username":"acme-shop","accountType":"BUSINESS","registrationMarketplaceId":"EBAY_DE","status":"CONFIRMED"}`)
		case path == "/sell/fulfillment/v1/order":
			f.page(w, "orders", ranged(f.orders, ""), q)
		case strings.HasSuffix(path, "/shipping_fulfillment"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/sell/fulfillment/v1/order/"), "/shipping_fulfillment")
			_ = json.NewEncoder(w).Encode(map[string]any{"fulfillments": f.fulfillments[id], "total": len(f.fulfillments[id])})
		case path == "/sell/fulfillment/v1/payment_dispute_summary":
			rows := slices.DeleteFunc(slices.Clone(f.disputes), func(row map[string]any) bool {
				return !ebayWithin(row, "openDate", q.Get("open_date_from"), q.Get("open_date_to"))
			})
			f.page(w, "paymentDisputeSummaries", rows, q)
		case path == "/sell/finances/v1/transaction":
			rows := ranged(f.transactions, "transactionDate")
			if len(rows) == 0 {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			f.page(w, "transactions", rows, q)
		case path == "/sell/finances/v1/payout":
			f.page(w, "payouts", ranged(f.payouts, "payoutDate"), q)
		case path == "/sell/finances/v1/seller_funds_summary":
			fmt.Fprint(w, `{"availableFunds":{"value":"10.50","currency":"EUR"},"fundsOnHold":{"value":"2.00","currency":"EUR"},`+
				`"processingFunds":{"value":"0.00","currency":"EUR"},"totalFunds":{"value":"12.50","currency":"EUR"}}`)
		case path == "/commerce/feedback/v1/feedback":
			if q.Get("user_id") != "acme-shop" || q.Get("feedback_type") != "FEEDBACK_RECEIVED" {
				f.t.Errorf("feedback asked for %v", q)
			}
			f.page(w, "feedbackEntries", f.feedback, q)
		case path == "/commerce/feedback/v1/feedback_rating_summary":
			kind := strings.TrimPrefix(q.Get("filter"), "ratingType:")
			fmt.Fprintf(w, `{"feedbackRatingSummary":[{"ratingType":%q,"ratingSummaryByRatingType":[{"userRoleType":"SELLER",`+
				`"period":{"unit":"DAY","value":90},"feedbackMetrics":[{"metricName":"AVG","metricValue":4.9}],`+
				`"feedbackRatingValueDistribution":[{"value":"5","count":12},{"value":"4","count":1}]}]}]}`, kind)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"errors":[{"errorId":2002,"message":"Resource not found"}]}`)
		}
	}))
	f.t.Cleanup(srv.Close)
	return srv.URL
}

// ebayCheckSignature checks a request's RFC 9421 signature as eBay does.
func ebayCheckSignature(r *http.Request, public ed25519.PublicKey) string {
	if r.Header.Get("X-Ebay-Signature-Key") != ebayTestJWE {
		return "missing x-ebay-signature-key header"
	}
	input := strings.TrimPrefix(r.Header.Get("Signature-Input"), "sig1=")
	signature := strings.TrimSuffix(strings.TrimPrefix(r.Header.Get("Signature"), "sig1=:"), ":")
	raw, err := base64.StdEncoding.DecodeString(signature)
	if err != nil || input == "" {
		return "missing signature header"
	}
	base := strings.Join([]string{`"x-ebay-signature-key": ` + ebayTestJWE, `"@method": ` + r.Method, `"@path": ` + r.URL.EscapedPath(),
		`"@authority": ` + r.Host, `"@signature-params": ` + input}, "\n")
	if !strings.HasPrefix(input, `("x-ebay-signature-key" "@method" "@path" "@authority");created=`) || !ed25519.Verify(public, []byte(base), raw) {
		return "signature validation failed"
	}
	return ""
}

// graphql answers the three post-order searches from f.graph, a page of one
// item at a time, by the item's date.
func (f *ebayFake) graphql(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	raw, _ := io.ReadAll(r.Body)
	if json.Unmarshal(raw, &body) != nil || r.Header.Get("X-Ebay-C-Marketplace-Id") != "EBAY_DE" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if f.graphErr != "" {
		fmt.Fprintf(w, `{"errors":[{"message":"the search failed","extensions":%s}],"data":null}`, f.graphErr)
		return
	}
	for _, s := range []struct{ field, list, typename, date, rangeField string }{
		{"sellerOrderReturns", "orderReturns", "SellerOrderReturns", "requestedAt", "dateRange"},
		{"sellerContractCancellations", "contractCancellations", "SellerContractCancellationsSuccess", "requestedAt", "createdBetween"},
		{"sellerOrderInquiries", "orderInquiries", "SellerOrderInquiries", "createdAt", "createdBetween"},
	} {
		if !strings.Contains(body.Query, s.field+"(input: $input)") {
			continue
		}
		if f.forbidden[s.field] {
			fmt.Fprint(w, `{"errors":[{"message":"Insufficient permissions to fulfill the request.","extensions":{"errorCode":"FORBIDDEN"}}],"data":null}`)
			return
		}
		input, _ := body.Variables["input"].(map[string]any)
		var items []map[string]any
		start := 0
		refuse := func(code, message string) {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{s.field: map[string]any{"errorCode": code, "errorMessage": message}}})
		}
		if initial, ok := input["initialPage"].(map[string]any); ok {
			window, _ := ebayAt(initial, "filter", s.rangeField).(map[string]any)
			if from, _ := time.Parse(time.RFC3339, ebayString(window, "startDateTime")); from.Before(time.Now().AddDate(0, -18, 0)) {
				refuse("INVALID_DATE_RANGE", "The date range is not valid.")
				return
			}
			for _, item := range f.graph[s.field] {
				if ebayWithin(item, s.date, ebayString(window, "startDateTime"), ebayString(window, "endDateTime")) {
					items = append(items, item)
				}
			}
		} else {
			page := cmpAny(input["pagination"], input["pageInfo"])
			if size, _ := ebayAt(page, "maxPageSize").(float64); size < 1 || size > 25 {
				refuse("INVALID_PAGE_SIZE", "The specified page size exceeds the allowed limit.")
				return
			}
			cursor := ebayString(page, "pageCursor")
			var window [2]string
			_ = json.Unmarshal([]byte(cursor), &window)
			for _, item := range f.graph[s.field] {
				if ebayWithin(item, s.date, window[0], window[1]) {
					items = append(items, item)
				}
			}
			start = 1
		}
		page := items[min(start, len(items)):min(start+1, len(items))]
		if start == 1 {
			page = items[min(1, len(items)):]
		}
		next := ""
		if start == 0 && len(items) > 1 {
			window, _ := ebayAt(input, "initialPage", "filter", s.rangeField).(map[string]any)
			b, _ := json.Marshal([2]string{ebayString(window, "startDateTime"), ebayString(window, "endDateTime")})
			next = string(b)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{s.field: map[string]any{
			"__typename": s.typename, s.list: page, "pagination": map[string]any{"nextCursor": next}}}})
		return
	}
	fmt.Fprint(w, `{"errors":[{"message":"unknown query","extensions":{"code":"GRAPHQL_VALIDATION_FAILED"}}]}`)
}

// ebayTestKind is the eBay kind reading url for all three hosts (apiz by
// the name localhost, so the fake tells them apart), unpaced and without
// retry waits.
func ebayTestKind(t *testing.T, url string) *ebayKind {
	t.Helper()
	noBackoff(t)
	saved := ebayRate
	ebayRate = rate.Inf
	t.Cleanup(func() { ebayRate = saved })
	apiz := strings.Replace(url, "127.0.0.1", "localhost", 1)
	k := kindOf(t, NewCatalog(Endpoints{Ebay: url, EbayZ: apiz, EbayGraphQL: url + "/graphql"}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "ebay")
	return k.(*ebayKind)
}

// ebaySource is a prepared source for the test credential.
func ebaySource(t *testing.T, k *ebayKind, history, key string) Source {
	t.Helper()
	jwe := ""
	if key != "" {
		jwe = ebayTestJWE
	}
	src := Source{Settings: json.RawMessage(fmt.Sprintf(`{"client_id":%q,"history_start":%q}`, ebayTestAppID, history)),
		Secret: EbaySecret(ebayTestCertID, ebayTestRefresh, key, jwe)}
	settings, err := k.Prepare(src)
	if err != nil {
		t.Fatal(err)
	}
	src.Settings = settings
	return src
}

// ebayDays is a time days before now, as eBay writes it.
func ebayDays(days int) string {
	return time.Now().UTC().AddDate(0, 0, -days).Truncate(time.Second).Format("2006-01-02T15:04:05.000Z")
}

func ebayOrder(id string, createdDays, modifiedDays int, fulfilled bool) map[string]any {
	o := map[string]any{
		"orderId": id, "creationDate": ebayDays(createdDays), "lastModifiedDate": ebayDays(modifiedDays),
		"orderFulfillmentStatus": "FULFILLED", "orderPaymentStatus": "PAID", "sellerId": "acme-shop",
		"buyer":              map[string]any{"username": "buyer-jane", "buyerRegistrationAddress": map[string]any{"fullName": "Jane Doe", "email": "jane@example.com"}},
		"buyerCheckoutNotes": "leave at the door",
		"pricingSummary": map[string]any{"total": map[string]any{"value": "24.99", "currency": "EUR"},
			"priceSubtotal": map[string]any{"value": "19.99", "currency": "EUR"}},
		"paymentSummary": map[string]any{"totalDueSeller": map[string]any{"value": "22.10", "currency": "EUR"},
			"payments": []any{map[string]any{"paymentMethod": "EBAY", "paymentStatus": "PAID", "paymentDate": ebayDays(createdDays)}}},
		"fulfillmentStartInstructions": []any{map[string]any{"fulfillmentInstructionsType": "SHIP_TO",
			"shippingStep": map[string]any{"shippingCarrierCode": "DHL", "shipTo": map[string]any{"fullName": "Jane Doe",
				"contactAddress": map[string]any{"addressLine1": "1 Main St", "city": "Berlin", "countryCode": "DE"}}}}},
		"lineItems": []any{
			map[string]any{"lineItemId": id + "-1", "legacyItemId": "1100", "sku": "MUG-RED", "title": "Red mug", "quantity": 2,
				"total": map[string]any{"value": "19.99", "currency": "EUR"}},
		},
	}
	if fulfilled {
		o["fulfillmentHrefs"] = []any{"https://api.ebay.com/sell/fulfillment/v1/order/" + id + "/shipping_fulfillment/F" + id}
	}
	return o
}

func ebayTransaction(id, kind string, days int) map[string]any {
	return map[string]any{"transactionId": id, "transactionType": kind, "transactionStatus": "PAYOUT", "transactionDate": ebayDays(days),
		"bookingEntry": "CREDIT", "amount": map[string]any{"value": "22.10", "currency": "EUR"}, "orderId": "O1", "payoutId": "P1",
		"buyer": map[string]any{"username": "buyer-jane"},
		"orderLineItems": []any{map[string]any{"lineItemId": "O1-1", "feeBasisAmount": map[string]any{"value": "24.99", "currency": "EUR"},
			"marketplaceFees": []any{
				map[string]any{"feeType": "FINAL_VALUE_FEE", "amount": map[string]any{"value": "2.49", "currency": "EUR"}},
				map[string]any{"feeType": "FINAL_VALUE_FEE_FIXED_PER_ORDER", "amount": map[string]any{"value": "0.35", "currency": "EUR"}},
			}}}}
}

// ebayEverything gives the fake one or two rows of every table.
func ebayEverything(f *ebayFake) {
	f.orders = []map[string]any{ebayOrder("O1", 3, 1, true), ebayOrder("O2", 200, 150, true), ebayOrder("O3", 400, 400, false)}
	ebayAt(f.orders[1], "pricingSummary", "total").(map[string]any)["currency"] = "GBP"
	f.fulfillments["O1"] = []map[string]any{{"fulfillmentId": "FO1", "shippedDate": ebayDays(2), "shippingCarrierCode": "DHL",
		"shipmentTrackingNumber": "TRACK1", "lineItems": []any{map[string]any{"lineItemId": "O1-1", "quantity": 2}}}}
	f.fulfillments["O2"] = []map[string]any{{"fulfillmentId": "FO2", "lineItems": []any{map[string]any{"lineItemId": "O2-1", "quantity": 1}}}}
	f.disputes = []map[string]any{{"paymentDisputeId": "D1", "orderId": "O1", "paymentDisputeStatus": "OPEN", "reason": "ITEM_NOT_RECEIVED",
		"openDate": ebayDays(2), "buyerUsername": "buyer-jane", "amount": map[string]any{"value": "24.99", "currency": "EUR"}}}
	f.transactions = []map[string]any{ebayTransaction("T1", "SALE", 3), ebayTransaction("T1", "REFUND", 2), ebayTransaction("T2", "SALE", 500)}
	f.transactions[2]["totalFeeAmount"] = map[string]any{"value": "3.10", "currency": "GBP"}
	f.payouts = []map[string]any{{"payoutId": "P1", "payoutStatus": "SUCCEEDED", "payoutDate": ebayDays(1), "amount": map[string]any{"value": "22.10", "currency": "EUR"},
		"payoutInstrument": map[string]any{"instrumentType": "BANK", "accountLastFourDigits": "1234"}, "transactionCount": 2}}
	f.feedback = []map[string]any{{"feedbackId": "FB1", "feedbackEnteredDate": ebayDays(1), "commentType": "POSITIVE",
		"feedbackComment": map[string]any{"commentText": "Great mug"}, "providerUserDetail": map[string]any{"userId": "buyer-jane", "role": "BUYER"},
		"orderLineItemSummary": map[string]any{"orderLineItemId": "O1-1", "listingId": "1100"},
		"feedbackRatings":      []any{map[string]any{"ratingType": "OVERALL_EXPERIENCE", "value": "5"}}}}
	line := map[string]any{"orderLineItemId": "O1-1", "orderReference": map[string]any{"orderId": "O1"}}
	f.graph["sellerOrderReturns"] = []map[string]any{
		{"returnId": "R1", "requestedAt": ebayDays(2), "requester": "BUYER", "status": map[string]any{"code": "OPEN", "displayText": "Open"},
			"returnLineItems": []any{map[string]any{"returnLineItemId": "RL1", "requestedQuantity": 1, "orderLineItem": line,
				"returnReason": map[string]any{"code": "DID_NOT_LIKE_ITEM", "displayText": "Didn't like it"}}}},
		{"returnId": "R2", "requestedAt": ebayDays(2), "requester": "BUYER", "status": map[string]any{"code": "CLOSED", "displayText": "Closed"},
			"returnLineItems": []any{}},
	}
	f.graph["sellerContractCancellations"] = []map[string]any{{"__typename": "OrderCancellation", "cancellationId": "C1", "requestedAt": ebayDays(4),
		"requester": "BUYER", "reason": map[string]any{"code": "ORDERED_BY_MISTAKE", "displayText": "Mistake"},
		"status":    map[string]any{"code": "COMPLETED", "displayText": "Completed"},
		"lineItems": []any{map[string]any{"cancellationLineItemId": "CL1", "requestedQuantity": 1, "cancelledQuantity": 1, "orderLineItem": line}}}}
	f.graph["sellerOrderInquiries"] = []map[string]any{{"__typename": "ItemNotReceivedInquiry", "inquiryId": "I1", "createdAt": ebayDays(5),
		"initiator": "BUYER", "responder": "SELLER", "status": map[string]any{"code": "OPEN", "displayText": "Open"},
		"lineItems": []any{map[string]any{"inquiryLineItemId": "IL1", "quantity": 1, "orderLineItem": line}}}}
}

func TestEbayPrepare(t *testing.T) {
	key, _ := ebayTestKey(t)
	k := ebayTestKind(t, "http://ebay.invalid")
	settings := func(id, history string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"client_id":%q,"history_start":%q}`, id, history))
	}
	secret := EbaySecret(ebayTestCertID, ebayTestRefresh, "", "")
	future := time.Now().UTC().AddDate(0, 0, 3).Format(time.DateOnly)
	for _, c := range []struct {
		name     string
		settings json.RawMessage
		secret   string
		want     string
	}{
		{"no app id", settings("", ""), secret, "App ID"},
		{"sandbox app id", settings("Helix-Test-SBX-0a0a", ""), secret, "Sandbox App ID"},
		{"spaces in the app id", settings("Helix Test", ""), secret, "as eBay shows it"},
		{"unknown setting", json.RawMessage(`{"client_id":"x","region":"us"}`), secret, "takes only"},
		{"history not a date", settings(ebayTestAppID, "last year"), secret, "YYYY-MM-DD"},
		{"history in the future", settings(ebayTestAppID, future), secret, "future"},
		{"history too early", settings(ebayTestAppID, "2014-12-31"), secret, "can't be before 2015-01-01"},
		{"no secret", settings(ebayTestAppID, ""), "", "Cert ID and the refresh token"},
		{"refresh token alone", settings(ebayTestAppID, ""), EbaySecret("", ebayTestRefresh, "", ""), "together"},
		{"sandbox cert id", settings(ebayTestAppID, ""), EbaySecret("SBX-1b1b1b", ebayTestRefresh, "", ""), "Sandbox Cert ID"},
		{"auth'n'auth token", settings(ebayTestAppID, ""), EbaySecret(ebayTestCertID, "AgAAAA"+strings.Repeat("x", 30), "", ""), "Auth'n'Auth"},
		{"short refresh token", settings(ebayTestAppID, ""), EbaySecret(ebayTestCertID, "v^1.1#short", "", ""), "OAuth refresh token"},
		{"signing key without its jwe", settings(ebayTestAppID, ""), EbaySecret(ebayTestCertID, ebayTestRefresh, key, ""), "together"},
		{"signing key not a key", settings(ebayTestAppID, ""), EbaySecret(ebayTestCertID, ebayTestRefresh, "bm90IGEga2V5", ebayTestJWE), "isn't a private key"},
		{"jwe not a jwe", settings(ebayTestAppID, ""), EbaySecret(ebayTestCertID, ebayTestRefresh, key, "a.b"), "five parts"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := k.Prepare(Source{Settings: c.settings, Secret: c.secret})
			if got := invalidMessage(t, err); !strings.Contains(got, c.want) {
				t.Fatalf("Prepare = %q, want %q", got, c.want)
			}
		})
	}
	got, err := k.Prepare(Source{Settings: settings(" "+ebayTestAppID+" ", ""), Secret: EbaySecret(ebayTestCertID, ebayTestRefresh, key, ebayTestJWE)})
	if err != nil {
		t.Fatal(err)
	}
	var s EbaySettings
	_ = json.Unmarshal(got, &s)
	if want := time.Now().UTC().AddDate(-2, 0, 0).Format(time.DateOnly); s.ClientID != ebayTestAppID || s.HistoryStart != want {
		t.Fatalf("settings = %+v, want the trimmed App ID and %s", s, want)
	}
	if strings.Contains(string(got), ebayTestCertID) || strings.Contains(string(got), ebayTestRefresh) {
		t.Fatal("the settings hold a secret")
	}
	// A PEM key reads too, with its lines, on one line and as JSON has it.
	for _, between := range []string{"\n", " ", "", `\n`} {
		pemKey := "-----BEGIN PRIVATE KEY-----" + between + key[:32] + between + key[32:] + between + "-----END PRIVATE KEY-----"
		if _, err := ebaySigner(pemKey); err != nil {
			t.Fatalf("a PEM key joined by %q: %v", between, err)
		}
	}
}

func TestEbaySecretHintTarget(t *testing.T) {
	k := ebayTestKind(t, "http://ebay.invalid")
	if EbaySecret(" ", "", "", "") != "" {
		t.Fatal("blank parts make a secret")
	}
	secret := EbaySecret(ebayTestCertID, ebayTestRefresh, "", "")
	if got, want := k.Hint(secret), "v^1.1#…"+ebayTestRefresh[len(ebayTestRefresh)-4:]; got != want {
		t.Fatalf("Hint = %q, want %q", got, want)
	}
	if k.Hint("not json") != "…" {
		t.Fatal("an unreadable secret has a hint")
	}
	src := ebaySource(t, k, "", "")
	if target, err := k.Target(src.Settings); err != nil || target != ebayTestAppID {
		t.Fatalf("Target = %q, %v", target, err)
	}
	if _, err := k.Target(json.RawMessage(`{}`)); err == nil {
		t.Fatal("settings without an App ID have a target")
	}
	if k.MinInterval(Source{}) != time.Hour || k.Name() != "ebay" || k.DisplayName() != "eBay" || k.Streams(Source{}) != nil {
		t.Fatal("the kind's name, interval or streams changed")
	}
}

func TestEbayDiscover(t *testing.T) {
	f := newEbayFake(t)
	ebayEverything(f)
	k := ebayTestKind(t, f.serve())
	src := ebaySource(t, k, "2016-01-01", "")
	d, err := k.Discover(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Unavailable) != 0 || len(d.Tables) != len(ebayTables) {
		t.Fatalf("Discover = %d tables, unavailable %v", len(d.Tables), d.Unavailable)
	}
	previews := map[string]int{}
	for _, table := range d.Tables {
		previews[table.Name] = len(table.Preview)
		for _, row := range table.Preview {
			for _, private := range []string{"buyer-jane", "Jane Doe", "jane@example.com", "1 Main St", "leave at the door"} {
				if strings.Contains(string(row), private) {
					t.Fatalf("%s's preview holds the buyer's %q", table.Name, private)
				}
			}
		}
	}
	if previews["orders"] != 1 || previews["order_line_items"] != 1 || previews["returns"] != 1 || previews["feedback"] != 1 || previews["seller_funds"] != 1 {
		t.Fatalf("previews = %v", previews)
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	if want := fmt.Sprintf("the history start is before what eBay serves: orders are read from %s, returns, cancellations, inquiries and payment disputes from %s, "+
		"and Finances from %s", today.AddDate(-2, 0, 0).Format(time.DateOnly), today.AddDate(0, -18, 0).Format(time.DateOnly),
		today.AddDate(-5, 0, 0).Format(time.DateOnly)); !slices.Equal(d.Warnings, []string{want}) {
		t.Fatalf("warnings = %q, want %q", d.Warnings, want)
	}
	// The default history start, two years before today, is what eBay
	// serves: no warning.
	if d, err := k.Discover(context.Background(), ebaySource(t, k, "", "")); err != nil || len(d.Warnings) != 0 {
		t.Fatalf("Discover with the default history start = %v, %v", d.Warnings, err)
	}

	t.Run("scopes the token lacks", func(t *testing.T) {
		f.edit(func() { f.forbidden["/sell/finances/v1/transaction"], f.forbidden["sellerOrderReturns"] = true, true })
		t.Cleanup(func() { f.edit(func() { f.forbidden = map[string]bool{} }) })
		src := ebaySource(t, k, "", "")
		src.ForSync = true
		d, err := k.Discover(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		reasons := map[string]string{}
		for _, u := range d.Unavailable {
			reasons[u.Name] = u.Reason
		}
		if !strings.Contains(reasons["transactions"], "sell.finances") || !strings.Contains(reasons["return_line_items"], "sell.return.read") || len(reasons) != 4 {
			t.Fatalf("unavailable = %v", reasons)
		}
		for _, table := range d.Tables {
			if len(table.Preview) > 0 {
				t.Fatal("a sync's discovery reads previews")
			}
			for _, fk := range table.ForeignKeys {
				if fk.ReferencedTable == "returns" {
					t.Fatal("a foreign key names an unavailable table")
				}
			}
		}
		if len(d.Warnings) != 0 {
			t.Fatal("a sync's discovery warns")
		}
	})

	t.Run("a seller Finances asks to sign", func(t *testing.T) {
		key, public := ebayTestKey(t)
		f.edit(func() { f.signWith = public })
		t.Cleanup(func() { f.edit(func() { f.signWith = nil }) })
		d, err := k.Discover(context.Background(), ebaySource(t, k, "", ""))
		if err != nil {
			t.Fatal(err)
		}
		var unsigned []string
		for _, u := range d.Unavailable {
			if u.Reason == ebayUnsigned {
				unsigned = append(unsigned, u.Name)
			}
		}
		if !slices.Equal(unsigned, []string{"transactions", "transaction_fees", "payouts", "seller_funds"}) {
			t.Fatalf("unsigned = %v", unsigned)
		}
		d, err = k.Discover(context.Background(), ebaySource(t, k, "", key))
		if err != nil || len(d.Unavailable) != 0 {
			t.Fatalf("signed: %v, unavailable %v", err, d.Unavailable)
		}
		other, _ := ebayTestKey(t)
		_, err = k.Discover(context.Background(), ebaySource(t, k, "", other))
		var rejected *AuthError
		if got := refusedMessage(t, err); !strings.Contains(got, "check the signing key's private key") || !errors.As(err, &rejected) {
			t.Fatalf("a wrong key: %q", got)
		}
		// eBay failing to check a signature says nothing of the key.
		f.edit(func() { f.refuses = map[string][2]int{"/sell/finances/v1/transaction": {http.StatusForbidden, 215002}} })
		t.Cleanup(func() { f.edit(func() { f.refuses = nil }) })
		for _, key := range []string{key, ""} {
			_, err = k.Discover(context.Background(), ebaySource(t, k, "", key))
			if got := refusedMessage(t, err); !strings.Contains(got, "Helix will retry") || errors.As(err, &rejected) {
				t.Fatalf("a check eBay couldn't make: %q", got)
			}
		}
	})

	t.Run("an eBay that hangs", func(t *testing.T) {
		hung := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/identity/v1/oauth2/token" {
				fmt.Fprint(w, `{"access_token":"a","expires_in":7200}`)
				return
			}
			<-hung
		}))
		t.Cleanup(server.Close)
		t.Cleanup(func() { close(hung) })
		k := ebayTestKind(t, server.URL)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if _, err := k.Discover(ctx, ebaySource(t, k, "", "")); !strings.Contains(refusedMessage(t, err), "took too long") {
			t.Fatalf("Discover = %v", err)
		}
		if ebayTestTime >= time.Minute {
			t.Fatalf("a test may take %s, past the site's 60s", ebayTestTime)
		}
	})

	t.Run("a test asks each read once", func(t *testing.T) {
		before := f.count("/")
		if _, err := k.Discover(context.Background(), ebaySource(t, k, "", "")); err != nil {
			t.Fatal(err)
		}
		// The seller, and one page of each group.
		if got := f.count("/") - before; got > 1+len(ebayScopeOf) {
			t.Fatalf("a test made %d calls", got)
		}
	})

	t.Run("a seller without feedback", func(t *testing.T) {
		f.edit(func() {
			f.refuses = map[string][2]int{"/commerce/feedback/v1/feedback": {http.StatusBadRequest, 501039},
				"/commerce/feedback/v1/feedback_rating_summary": {http.StatusNotFound, 501023}}
		})
		t.Cleanup(func() { f.edit(func() { f.refuses = nil }) })
		d, err := k.Discover(context.Background(), ebaySource(t, k, "", ""))
		if err != nil || len(d.Unavailable) != 0 || len(d.Tables) != len(ebayTables) {
			t.Fatalf("Discover = %v, unavailable %v", err, d.Unavailable)
		}
	})

	t.Run("credentials eBay rejects", func(t *testing.T) {
		for _, c := range []struct{ secret, want string }{
			{EbaySecret(ebayTestCertID, ebayTestRefresh+"x", "", ""), "Get a new one with eBay's authorization code grant"},
			{EbaySecret(ebayTestCertID+"x", ebayTestRefresh, "", ""), "rejected the App ID or Cert ID"},
		} {
			src := ebaySource(t, k, "", "")
			src.Secret = c.secret
			_, err := k.Discover(context.Background(), src)
			var auth *AuthError
			if got := refusedMessage(t, err); !strings.Contains(got, c.want) || !errors.As(err, &auth) {
				t.Fatalf("Discover = %q, want %q and an AuthError", got, c.want)
			}
			if strings.Contains(err.Error(), ebayTestRefresh) || strings.Contains(err.Error(), ebayTestCertID) {
				t.Fatal("the refusal holds the credential")
			}
		}
	})

	t.Run("an access token eBay rejects is exchanged again", func(t *testing.T) {
		before := f.count("/identity/v1/oauth2/token")
		f.edit(func() { f.expired = 1 })
		src := ebaySource(t, k, "", "")
		src.ForSync = true
		if _, err := k.Discover(context.Background(), src); err != nil {
			t.Fatal(err)
		}
		if got := f.count("/identity/v1/oauth2/token") - before; got != 1 {
			t.Fatalf("token exchanges = %d, want 1", got)
		}
	})

	t.Run("without the identity scope nothing is read", func(t *testing.T) {
		f.edit(func() { f.forbidden["/commerce/identity/v1/user/"] = true })
		t.Cleanup(func() { f.edit(func() { f.forbidden = map[string]bool{} }) })
		_, err := k.Discover(context.Background(), ebaySource(t, k, "", ""))
		if got := refusedMessage(t, err); !strings.Contains(got, "commerce.identity.readonly") {
			t.Fatalf("Discover = %q", got)
		}
	})
}

// ebayPass syncs every table in one pass and returns each table's sink.
func ebayPass(t *testing.T, k *ebayKind, src Source) map[string]*rowSink {
	t.Helper()
	sinks := map[string]*rowSink{}
	rows := map[string]RowWriter{}
	var tables []Table
	for _, et := range ebayTables {
		sinks[et.name] = &rowSink{}
		rows[et.name] = sinks[et.name]
		tables = append(tables, Table{Name: et.name})
	}
	if _, err := k.SyncPass(context.Background(), src, tables, rows, noDocuments{}); err != nil {
		t.Fatal(err)
	}
	return sinks
}

func ebayColumn(rows []map[string]any, column string) []string {
	var out []string
	for _, row := range rows {
		out = append(out, fmt.Sprint(row[column]))
	}
	slices.Sort(out)
	return out
}

func TestEbaySync(t *testing.T) {
	f := newEbayFake(t)
	ebayEverything(f)
	k := ebayTestKind(t, f.serve())
	src := ebaySource(t, k, "2015-01-01", "")
	sinks := ebayPass(t, k, src)

	for table, want := range map[string][]string{
		"orders":                  {"O1", "O2", "O3"},
		"order_line_items":        {"O1-1", "O2-1", "O3-1"},
		"payment_disputes":        {"D1"},
		"transactions":            {"T1:REFUND", "T1:SALE", "T2:SALE"},
		"payouts":                 {"P1"},
		"seller_funds":            {"u-77"},
		"returns":                 {"R1", "R2"},
		"return_line_items":       {"RL1"},
		"cancellations":           {"C1"},
		"cancellation_line_items": {"CL1"},
		"inquiries":               {"I1"},
		"inquiry_line_items":      {"IL1"},
		"feedback":                {"FB1"},
	} {
		if got := ebayColumn(sinks[table].rows, ebayKeyOf(table)); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", table, got, want)
		}
	}
	// Fulfillments are read for the last 90 days' orders only.
	if got := ebayColumn(sinks["shipping_fulfillments"].rows, "fulfillment_id"); !slices.Equal(got, []string{"FO1"}) {
		t.Errorf("fulfillments = %v", got)
	}
	if got := len(sinks["shipping_fulfillment_line_items"].rows); got != 1 {
		t.Errorf("fulfillment line items = %d", got)
	}
	if got := len(sinks["transaction_fees"].rows); got != 6 {
		t.Errorf("transaction fees = %d, want 6", got)
	}
	if got := len(sinks["feedback_rating_summary"].rows); got != len(ebayRatingTypes) {
		t.Errorf("rating summaries = %d", got)
	}
	o1 := sinks["orders"].rows[slices.IndexFunc(sinks["orders"].rows, func(r map[string]any) bool { return r["order_id"] == "O1" })]
	if o1["total"] != "24.99" || o1["currency"] != "EUR" || o1["ship_to_country"] != "DE" || o1["payment_method"] != "EBAY" {
		t.Errorf("order row = %v", o1)
	}
	// A buyer abroad pays in their currency, the seller is paid in theirs.
	o2 := sinks["orders"].rows[slices.IndexFunc(sinks["orders"].rows, func(r map[string]any) bool { return r["order_id"] == "O2" })]
	if o2["currency"] != "GBP" || o2["total_due_seller"] != "22.10" || o2["total_due_seller_currency"] != "EUR" {
		t.Errorf("a foreign order's row = %v", o2)
	}
	t2 := sinks["transactions"].rows[slices.IndexFunc(sinks["transactions"].rows, func(r map[string]any) bool { return r["transaction_key"] == "T2:SALE" })]
	if t2["currency"] != "EUR" || t2["total_fee_amount"] != "3.10" || t2["total_fee_currency"] != "GBP" {
		t.Errorf("a foreign sale's row = %v", t2)
	}
	fee := sinks["transaction_fees"].rows[0]
	if fee["fee_basis_amount"] != "24.99" || fee["fee_basis_currency"] != "EUR" {
		t.Errorf("a fee's row = %v", fee)
	}
	summary := sinks["feedback_rating_summary"].rows[0]
	if summary["period_days"] != float64(90) || ebayAt(summary, "metrics", "AVG") != 4.9 || ebayAt(summary, "distribution", "5") != float64(12) {
		t.Errorf("rating summary = %v", summary)
	}
	for table, sink := range sinks {
		raw, _ := json.Marshal(sink.rows)
		for _, private := range []string{"buyer-jane", "Jane Doe", "jane@example.com", "1 Main St", "leave at the door"} {
			if strings.Contains(string(raw), private) {
				t.Errorf("%s holds the buyer's %q", table, private)
			}
		}
	}
	// A seller without funds has none, in no currency.
	f.refuses = map[string][2]int{"/sell/finances/v1/seller_funds_summary": {http.StatusNoContent, 0}}
	if row := ebayPass(t, k, src)["seller_funds"].rows[0]; row["currency"] != nil || row["total_funds"] != nil {
		t.Errorf("no funds = %v", row)
	}
	f.refuses = nil
	// Stored rows from before eBay's windows are kept.
	orders := time.Now().UTC().AddDate(-2, 0, 1).Format(time.DateOnly)
	cases := time.Now().UTC().AddDate(0, -18, 1).Format(time.DateOnly)
	fulfillments := time.Now().UTC().AddDate(0, 0, -90).Format(time.DateOnly)
	for table, want := range map[string]string{
		"orders":                "before " + orders + " created_at",
		"order_line_items":      "of order_id",
		"shipping_fulfillments": "before " + fulfillments + " order_created_at",
		"payment_disputes":      "before " + cases + " open_date",
		"transactions":          "before " + time.Now().UTC().AddDate(-5, 0, 1).Format(time.DateOnly) + " transaction_date",
		"returns":               "before " + cases + " requested_at",
		"return_line_items":     "of return_id",
		"cancellations":         "before " + cases + " requested_at",
		"inquiries":             "before " + cases + " created_at",
	} {
		if got := sinks[table].window; got != want {
			t.Errorf("%s keeps %q, want %q", table, got, want)
		}
	}
	if sinks["feedback"].unwritten || sinks["seller_funds"].unwritten {
		t.Error("feedback or funds keep rows the read left out")
	}

	t.Run("a later history start reads from it", func(t *testing.T) {
		src := ebaySource(t, k, time.Now().UTC().AddDate(0, 0, -10).Format(time.DateOnly), "")
		sinks := ebayPass(t, k, src)
		if got := ebayColumn(sinks["orders"].rows, "order_id"); !slices.Equal(got, []string{"O1"}) {
			t.Fatalf("orders = %v", got)
		}
		// It is all the person asked for: nothing from before it is kept.
		for table, sink := range sinks {
			if sink.unwritten {
				t.Errorf("%s keeps rows from before a later history start", table)
			}
		}
	})

	t.Run("windows holding too many are split", func(t *testing.T) {
		saved, savedFinances := ebayListCap, ebayFinancesCap
		ebayListCap, ebayFinancesCap = 1, 2
		t.Cleanup(func() { ebayListCap, ebayFinancesCap = saved, savedFinances })
		f.orders = append(f.orders, ebayOrder("O4", 3, 3, false), ebayOrder("O5", 3, 3, false))
		f.transactions = append(f.transactions, ebayTransaction("T3", "SALE", 3))
		sinks := ebayPass(t, k, src)
		if got := ebayColumn(sinks["orders"].rows, "order_id"); !slices.Equal(got, []string{"O1", "O2", "O3", "O4", "O5"}) {
			t.Fatalf("orders = %v", got)
		}
		if got := ebayColumn(sinks["transactions"].rows, "transaction_id"); !slices.Equal(got, []string{"T1", "T1", "T2", "T3"}) {
			t.Fatalf("transactions = %v", got)
		}
	})

	t.Run("a table alone reads only its group", func(t *testing.T) {
		before := len(f.calls)
		sink := &rowSink{}
		if _, err := k.Sync(context.Background(), src, Table{Name: "payouts"}, sink); err != nil || len(sink.rows) != 1 {
			t.Fatalf("payouts = %v, %v", sink.rows, err)
		}
		for _, c := range f.calls[before:] {
			if strings.Contains(c, "/order") || strings.Contains(c, "/graphql") {
				t.Fatalf("a payouts sync asked %s", c)
			}
		}
		if _, err := k.Sync(context.Background(), src, Table{Name: "listings"}, &rowSink{}); err == nil {
			t.Fatal("an unknown table synced")
		}
	})
}

// TestEbayPages reads lists longer than a page, whole and each row once,
// while the account changes under the read.
func TestEbayPages(t *testing.T) {
	f := newEbayFake(t)
	k := ebayTestKind(t, f.serve())
	src := ebaySource(t, k, time.Now().UTC().AddDate(0, 0, -20).Format(time.DateOnly), "")
	read := func(table string) (*rowSink, error) {
		sink := &rowSink{}
		_, err := k.Sync(context.Background(), src, Table{Name: table}, sink)
		return sink, err
	}
	orders := func() {
		f.orders = nil
		for i := range 401 {
			f.orders = append(f.orders, ebayOrder(fmt.Sprintf("O%03d", i), 3, 3, false))
		}
	}

	feedback := func() {
		f.feedback = nil
		for i := range 250 {
			f.feedback = append(f.feedback, map[string]any{"feedbackId": fmt.Sprintf("FB%03d", i), "feedbackEnteredDate": ebayDays(1)})
		}
	}

	t.Run("an order that leaves the list hides none", func(t *testing.T) {
		orders()
		left := false
		f.paged = func() {
			if !left { // the first page's first order goes, and every later one moves up
				left, f.orders = true, f.orders[1:]
			}
		}
		t.Cleanup(func() { f.paged = nil })
		sink, err := read("orders")
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Compact(ebayColumn(sink.rows, "order_id")); len(got) != 400 || len(sink.rows) != 400 || got[0] != "O001" {
			t.Fatalf("read %d orders in %d rows from %s", len(got), len(sink.rows), got[0])
		}
	})

	t.Run("a list that never stands still writes nothing", func(t *testing.T) {
		orders()
		f.paged = func() { f.orders = f.orders[1:] }
		t.Cleanup(func() { f.paged = nil })
		sink, err := read("orders")
		if got := refusedMessage(t, err); !strings.Contains(got, "Helix will retry") || len(sink.rows) != 0 {
			t.Fatalf("Sync = %q with %d rows", got, len(sink.rows))
		}
	})

	t.Run("pages eBay caps below their limit hide none", func(t *testing.T) {
		orders()
		feedback()
		for i := range 401 {
			f.transactions = append(f.transactions, ebayTransaction(fmt.Sprintf("T%04d", i), "SALE", 3))
		}
		f.most = 90
		t.Cleanup(func() { f.most, f.transactions = 0, nil })
		for table, want := range map[string]int{"orders": 401, "transactions": 401, "feedback": 250} {
			if sink, err := read(table); err != nil || len(sink.rows) != want {
				t.Errorf("read %d of %s, want %d: %v", len(sink.rows), table, want, err)
			}
		}
	})

	t.Run("a row eBay counts but never gives fails the read", func(t *testing.T) {
		orders()
		feedback()
		t.Cleanup(func() { f.withheld = "" })
		for table, id := range map[string]string{"orders": "O150", "feedback": "FB100"} {
			f.withheld = id
			_, err := read(table)
			if got := refusedMessage(t, err); !strings.Contains(got, "rows it counts in a list") {
				t.Errorf("%s: Sync = %q", table, got)
			}
		}
	})

	t.Run("feedback left during the read repeats none", func(t *testing.T) {
		feedback()
		left := false
		f.paged = func() {
			if !left {
				left, f.feedback = true, append([]map[string]any{{"feedbackId": "FBnew", "feedbackEnteredDate": ebayDays(0)}}, f.feedback...)
			}
		}
		t.Cleanup(func() { f.paged = nil })
		sink, err := read("feedback")
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Compact(ebayColumn(sink.rows, "feedback_id")); len(got) != 250 || len(sink.rows) != 250 {
			t.Fatalf("read %d feedback in %d rows", len(got), len(sink.rows))
		}
	})

	t.Run("feedback removed during the read hides none", func(t *testing.T) {
		feedback()
		removed := false
		f.paged = func() {
			if !removed { // every later one moves up
				removed, f.feedback = true, f.feedback[1:]
			}
		}
		t.Cleanup(func() { f.paged = nil })
		_, err := read("feedback")
		if got := refusedMessage(t, err); !strings.Contains(got, "249 of the 250 rows it counts in a list") {
			t.Fatalf("Sync = %q", got)
		}
	})

	t.Run("a page of feedback eBay finds none on ends no read short", func(t *testing.T) {
		feedback()
		f.paged = func() {
			f.refuses = map[string][2]int{"/commerce/feedback/v1/feedback": {http.StatusBadRequest, 501039}}
		}
		t.Cleanup(func() { f.paged, f.refuses = nil, nil })
		_, err := read("feedback")
		if got := refusedMessage(t, err); !strings.Contains(got, "200 of the 250 rows it counts in a list") {
			t.Fatalf("Sync = %q", got)
		}
	})

	t.Run("an hour of more rows than a window's most is read whole", func(t *testing.T) {
		saved := ebayFinancesCap
		ebayFinancesCap = 1000
		t.Cleanup(func() { ebayFinancesCap = saved })
		for i := range 2100 {
			f.transactions = append(f.transactions, ebayTransaction(fmt.Sprintf("T%04d", i), "SALE", 3))
		}
		sink, err := read("transactions")
		if err != nil || len(sink.rows) != 2100 {
			t.Fatalf("read %d transactions: %v", len(sink.rows), err)
		}
	})
}

func TestEbaySignatureBase(t *testing.T) {
	key, public := ebayTestKey(t)
	signer, err := ebaySigner(key)
	if err != nil {
		t.Fatal(err)
	}
	c := &ebayClient{signer: signer, secret: ebaySecret{SigningJWE: ebayTestJWE}}
	req, _ := http.NewRequest(http.MethodGet, "https://apiz.ebay.com/sell/finances/v1/transaction?limit=1", nil)
	if err := c.sign(req); err != nil {
		t.Fatal(err)
	}
	req.Host = req.URL.Host
	if why := ebayCheckSignature(req, public); why != "" {
		t.Fatal(why)
	}
}

func TestEbayRefusals(t *testing.T) {
	f := newEbayFake(t)
	ebayEverything(f)
	url := f.serve()
	k := ebayTestKind(t, url)
	src := ebaySource(t, k, "", "")
	src.ForSync = true
	for _, c := range []struct {
		name   string
		path   string
		status int
		graph  string
		want   string
	}{
		{"limited calls", "/sell/fulfillment/v1/order", http.StatusTooManyRequests, "", "limiting this keyset's calls"},
		{"an outage", "/sell/finances/v1/payout", http.StatusBadGateway, "", "HTTP 502"},
		{"a refusal", "/commerce/feedback/v1/feedback", http.StatusBadRequest, "", "Too many requests"},
		{"GraphQL limited", "/graphql", http.StatusTooManyRequests, "", "limiting this keyset's calls"},
		{"GraphQL down", "/graphql", http.StatusServiceUnavailable, "", "HTTP 503"},
		{"GraphQL refused", "/graphql", http.StatusBadRequest, "", "HTTP 400"},
		{"a GraphQL error", "", 0, `{"errorCode":"INTERNAL_SERVER_ERROR"}`, "the search failed"},
		{"a GraphQL error's limit", "", 0, `{"errorCode":"RATE_LIMITED"}`, "calls is used up"},
		{"a GraphQL error's numbered limit", "", 0, `{"code":2001,"category":"REQUEST"}`, "calls is used up"},
		{"personal data's limit", "", 0, `{"errorCode":"PERSONAL_DATA_TRANSFER_THRESHOLD_REACHED"}`, "limiting this keyset's calls"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f.mu.Lock()
			f.status, f.graphErr = map[string]int{}, c.graph
			if c.path != "" {
				f.status[c.path] = c.status
			}
			f.mu.Unlock()
			t.Cleanup(func() { f.mu.Lock(); f.status, f.graphErr = map[string]int{}, ""; f.mu.Unlock() })
			tested := src
			tested.ForSync = false
			_, err := k.Discover(context.Background(), tested)
			if got := refusedMessage(t, err); !strings.Contains(got, c.want) {
				t.Fatalf("a test's Discover = %q, want %q", got, c.want)
			}
			d, err := k.Discover(context.Background(), src)
			if strings.Contains(c.want, "limiting") {
				if got := refusedMessage(t, err); !strings.Contains(got, c.want) {
					t.Fatalf("a sync's Discover = %q, want %q", got, c.want)
				}
				return
			}
			// One list's failure leaves a sync the others.
			if err != nil || len(d.Unavailable) == 0 || len(d.Passing) != len(d.Unavailable) || len(d.Tables)+len(d.Unavailable) != len(ebayTables) {
				t.Fatalf("a sync's Discover = %v, unavailable %v, passing %v", err, d.Unavailable, d.Passing)
			}
			for _, u := range d.Unavailable {
				if !strings.Contains(u.Reason, c.want) {
					t.Errorf("%s is unavailable: %q, want %q", u.Name, u.Reason, c.want)
				}
			}
		})
	}
	t.Run("a rate limit says when it lifts, or a wait", func(t *testing.T) {
		for _, c := range []struct {
			path, retryAfter string
			want             time.Duration
		}{
			{"/sell/finances/v1/transaction", "7200", 2 * time.Hour}, {"/sell/finances/v1/transaction", "", time.Hour},
			{"/graphql", "", time.Hour}, {"/identity/v1/oauth2/token", "", time.Minute}, {"/identity/v1/oauth2/token", "600", 10 * time.Minute},
		} {
			f.mu.Lock()
			f.status, f.retryAfter = map[string]int{c.path: http.StatusTooManyRequests}, c.retryAfter
			f.mu.Unlock()
			k := ebayTestKind(t, url) // no access token yet
			_, err := k.Discover(context.Background(), src)
			f.mu.Lock()
			f.status, f.retryAfter = map[string]int{}, ""
			f.mu.Unlock()
			var limited *RateLimitError
			if refusedMessage(t, err); !errors.As(err, &limited) {
				t.Fatalf("%s: %v is no rate limit", c.path, err)
			}
			if wait := time.Until(limited.Until); wait > c.want || wait < c.want-time.Minute/2 {
				t.Errorf("%s with Retry-After %q waits %s, want %s", c.path, c.retryAfter, wait, c.want)
			}
		}
	})
	t.Run("a GraphQL authorization error is a scope", func(t *testing.T) {
		t.Cleanup(func() { f.edit(func() { f.graphErr = "" }) })
		for _, extensions := range []string{`{"errorCode":"FORBIDDEN"}`, `{"code":1100,"category":"REQUEST"}`} {
			f.edit(func() { f.graphErr = extensions })
			d, err := k.Discover(context.Background(), src)
			if err != nil || len(d.Unavailable) != 6 {
				t.Fatalf("%s: Discover = %v, unavailable %v", extensions, err, d.Unavailable)
			}
		}
	})
	t.Run("an unreachable eBay", func(t *testing.T) {
		k := ebayTestKind(t, "http://127.0.0.1:1")
		_, err := k.Discover(context.Background(), ebaySource(t, k, "", ""))
		if got := refusedMessage(t, err); !strings.Contains(got, "could not reach") {
			t.Fatalf("Discover = %q (%v)", got, err)
		}
	})
}

func TestEbayRSASignature(t *testing.T) {
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(private)
	signer, err := ebaySigner(base64.StdEncoding.EncodeToString(der))
	if err != nil {
		t.Fatal(err)
	}
	signature, err := ebaySignBase(signer, []byte("base"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("base"))
	if rsa.VerifyPKCS1v15(&private.PublicKey, crypto.SHA256, sum[:], signature) != nil {
		t.Fatal("the RSA signature doesn't verify")
	}
	if _, err := ebaySignBase(nil, nil); err == nil {
		t.Fatal("signed without a key")
	}
	ecKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ = x509.MarshalPKCS8PrivateKey(ecKey)
	if _, err := ebaySigner(base64.StdEncoding.EncodeToString(der)); invalidMessage(t, err) == "" {
		t.Fatal("an ECDSA key was taken")
	}
}

// ebayShippingSink is a table's writer that keeps what a read leaves out of
// periods it says it didn't read, and that the kind may fail alone.
type ebayShippingSink struct {
	*unreadSink
	failed *TableLimitError
}

func (s *ebayShippingSink) FailTable(why *TableLimitError) error {
	s.failed = why
	return nil
}

// TestEbayShipments: an order's shipping fulfillments, one call an order, are
// read after every other list, newest order first. Those the attempt has no
// time for, or eBay stops answering for, keep the rows stored, and the read
// says how many and of which days; only when it read none do their tables
// fail, alone.
func TestEbayShipments(t *testing.T) {
	shipping := func(order string) string { return "/sell/fulfillment/v1/order/" + order + "/shipping_fulfillment" }
	const orders = 40
	order := func(i int) string { return fmt.Sprintf("S%02d", i) } // S00 the newest
	read := func(t *testing.T, ctx context.Context, edit func(f *ebayFake)) (*ebayFake, map[string]*ebayShippingSink, error) {
		t.Helper()
		f := newEbayFake(t)
		ebayEverything(f)
		f.orders = nil
		for i := range orders {
			f.orders = append(f.orders, ebayOrder(order(i), i+1, i+1, true))
			f.fulfillments[order(i)] = []map[string]any{{"fulfillmentId": "F", "lineItems": []any{map[string]any{"lineItemId": order(i) + "-1", "quantity": 1}}}}
		}
		if edit != nil {
			edit(f)
		}
		k := ebayTestKind(t, f.serve())
		sinks, rows := map[string]*ebayShippingSink{}, map[string]RowWriter{}
		var tables []Table
		for _, et := range ebayTables {
			sinks[et.name] = &ebayShippingSink{unreadSink: newUnreadSink()}
			rows[et.name] = sinks[et.name]
			tables = append(tables, Table{Name: et.name})
		}
		_, err := k.SyncPass(ctx, ebaySource(t, k, "", ""), tables, rows, noDocuments{})
		return f, sinks, err
	}
	// left checks that the newest orders were read, and returns how many.
	left := func(t *testing.T, sinks map[string]*ebayShippingSink, why string) int {
		t.Helper()
		if got := len(sinks["orders"].rows); got != orders {
			t.Fatalf("orders = %d", got)
		}
		n := 0
		for _, table := range ebayShippingTables {
			sink := sinks[table]
			n = len(sink.rows)
			if sink.failed != nil || n == 0 || n == orders || len(sink.gaps) != 1 {
				t.Fatalf("%s: %d rows, gaps %v, failed %v", table, n, sink.gaps, sink.failed)
			}
			gap := sink.gaps[0]
			if want := fmt.Sprintf("the shipping fulfillments of %d of %d orders weren't read: ", orders-n, orders); !strings.HasPrefix(gap.Reason, want) || !strings.Contains(gap.Reason, why) {
				t.Errorf("%s: reason = %q", table, gap.Reason)
			}
			var unread []int
			for i := range orders {
				id := order(i)
				was := slices.ContainsFunc(sink.rows, func(row map[string]any) bool { return row["order_id"] == id })
				if kept := len(sink.keeps("order_id", id)) == 1; kept == was {
					t.Errorf("%s: %s read %v, its stored rows kept %v", table, id, was, kept)
				}
				if !was {
					unread = append(unread, i)
				}
			}
			// A few are read at once, newest first.
			if unread[0] < n-ebayBurst {
				t.Errorf("%s: of %d read, order %d wasn't", table, n, unread[0])
			}
			for at, i := range map[time.Time]int{gap.Start: unread[len(unread)-1], gap.End: unread[0]} {
				if off := time.Since(at) - time.Duration(i+1)*24*time.Hour; off.Abs() > time.Hour {
					t.Errorf("%s: gap = %s to %s, unread = %v", table, gap.Start, gap.End, unread)
				}
			}
		}
		return n
	}

	t.Run("in time", func(t *testing.T) {
		f, sinks, err := read(t, t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range ebayShippingTables {
			if sink := sinks[table]; len(sink.rows) != orders || len(sink.gaps) != 0 || sink.failed != nil {
				t.Errorf("%s: %d rows, gaps %v, failed %v", table, len(sink.rows), sink.gaps, sink.failed)
			}
		}
		if last := f.calls[len(f.calls)-orders:]; slices.ContainsFunc(last, func(c string) bool { return !strings.Contains(c, "/shipping_fulfillment") }) {
			t.Errorf("the shipping fulfillments weren't read last: %v", last)
		}
	})
	t.Run("longer than the attempt has", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), ebayPublishTime+2*time.Second)
		defer cancel()
		_, sinks, err := read(t, ctx, func(f *ebayFake) {
			// By order, not by arrival: a few are asked for at once, and a busy
			// machine may hold the newest one back past twenty others.
			f.shipping = func(id string) {
				if id >= order(20) {
					time.Sleep(3 * time.Second)
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if n := left(t, sinks, "longer than a sync has"); n != 20 {
			t.Errorf("read %d orders' fulfillments", n)
		}
	})
	t.Run("eBay stops answering", func(t *testing.T) {
		for status, why := range map[int]string{http.StatusNotImplemented: "HTTP 501", http.StatusTooManyRequests: "limiting this keyset's calls"} {
			_, sinks, err := read(t, t.Context(), func(f *ebayFake) {
				for i := 25; i < orders; i++ {
					f.status[shipping(order(i))] = status
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			left(t, sinks, why)
		}
	})
	t.Run("none could be read", func(t *testing.T) {
		_, sinks, err := read(t, t.Context(), func(f *ebayFake) {
			for i := range orders {
				f.status[shipping(order(i))] = http.StatusNotImplemented
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		for table, sink := range sinks {
			if fails := slices.Contains(ebayShippingTables, table); fails != (sink.failed != nil) || fails && (!sink.failed.Passing || !strings.Contains(sink.failed.Message, "table "+table+" can't be synced: eBay failed (HTTP 501)")) {
				t.Errorf("%s failed with %+v", table, sink.failed)
			}
			if len(sink.gaps) != 0 {
				t.Errorf("%s: gaps %v", table, sink.gaps)
			}
		}
	})
	t.Run("what is every list's stops the sync", func(t *testing.T) {
		_, _, err := read(t, t.Context(), func(f *ebayFake) { f.status[shipping(order(25))] = http.StatusUnauthorized })
		var rejected *AuthError
		if !errors.As(err, &rejected) {
			t.Fatalf("SyncPass = %v", err)
		}
	})
	t.Run("a test warns of more orders than an attempt reads", func(t *testing.T) {
		saved := ebayShipmentsMost
		t.Cleanup(func() { ebayShipmentsMost = saved })
		f := newEbayFake(t)
		ebayEverything(f)
		for i := range 10 {
			f.orders = append(f.orders, ebayOrder(fmt.Sprintf("W%d", i), 3, 3, false))
		}
		k := ebayTestKind(t, f.serve())
		for _, most := range []int{1_000, 20} {
			ebayShipmentsMost = most
			d, err := k.Discover(t.Context(), ebaySource(t, k, "", ""))
			if err != nil {
				t.Fatal(err)
			}
			if warned := slices.ContainsFunc(d.Warnings, func(w string) bool { return strings.Contains(w, "shipping fulfillments one order a call") }); warned != (most == 20) {
				t.Errorf("most %d: warnings = %q", most, d.Warnings)
			}
		}
	})
}
