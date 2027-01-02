package connector

import (
	"cmp"
	"encoding/json"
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
)

// Fake credentials, built at run time so no fixture looks like a real
// Shopify token (their pattern is a prefix and 32 hex digits).
var (
	shopifyTestToken    = "shp" + "at_fake-test-token-0000"
	shopifyTestClientID = "fake-client-id-0000"
	shopifyTestSecret   = "shp" + "ss_fake-test-secret-0000"
)

// shopifyAllScopes are every scope the kind reads with.
var shopifyAllScopes = []string{"read_orders", "read_all_orders", "read_returns", "read_customers", "write_products",
	"read_inventory", "read_locations", "read_discounts", "read_gift_cards", "read_gift_card_transactions", "read_shopify_payments_accounts", "read_shopify_payments_payouts",
	"read_shopify_payments_disputes", "read_shopify_payments_bank_accounts",
	"read_inventory_purchase_orders", "read_inventory_transfers", "read_inventory_shipments"}

// shopifyFakeOp is a bulk read the fake store started: its read's name
// (shopifyOp.name), text, grouping and the answers it gives in turn.
type shopifyFakeOp struct {
	id, name, query string
	group, filtered bool
	states          []string
	created         time.Time // now when zero
}

// shopifyStore is a fake Shopify store's Admin API: its GraphQL endpoint,
// its token endpoint, and its bulk reads' files.
type shopifyStore struct {
	t   *testing.T
	mu  sync.Mutex
	url string
	// fulfillmentLines are each fulfillment's pages of line items.
	fulfillmentLines  map[string][]string
	refundLines       map[string][]string
	deniedRefundLines bool
	goneRefunds       map[string]bool // deleted since their orders were read
	lineReads         int

	// clientID set: it takes client credentials and gives token; else it
	// takes token as a custom app's.
	clientID, token string
	tokenStatus     int    // the token endpoint's answer when not 200
	tokenBody       string // its body then
	tokenRequests   int
	// unauthorized answers the next n GraphQL calls 401.
	unauthorized int
	// statuses answer the next GraphQL calls with these HTTP statuses.
	statuses []int
	// throttled answers the next n GraphQL calls THROTTLED.
	throttled int
	// ordersCount answers ordersCount for a search query, below 0 with an error.
	ordersCount func(query string) int
	// reportThrottled answers every ShopifyQL call THROTTLED.
	reportThrottled bool
	// reportFails answers every ShopifyQL call with these GraphQL errors, or
	// HTTP 502 when it is "502".
	reportFails string
	// reports answer the reports besides the sessions, by the schema they are
	// FROM: a query's first and last day and its cap to the table's rows, nil
	// for null. reportOmitsRows leaves the rows out of every answer.
	reportOmitsRows   bool
	reports           map[string]func(first, last string, limit int) []map[string]string
	retryAfterSeconds int
	// restore is the throttle status's restore rate (points a second).
	restore float64

	scopes           []string
	notApproved      map[string]bool // "orders" or "customers": Shopify withholds them
	reportParseError bool
	// old are orders created more than 60 days ago, by id: without
	// read_all_orders, Shopify leaves them and their children out of every
	// bulk read of orders.
	old map[string]bool
	// bulkOff refuses the app bulk reads, as Shopify does until a Dev
	// Dashboard app enables bulk queries; probes counts a test's probes.
	bulkOff         bool
	probes          int
	balances        string // JSON of the account balance list
	noPayments      bool
	deniedPayments  bool
	deniedCheckouts bool
	deniedGiftCards bool
	// deniedTransfers refuses the paged read of this name (a test's probe).
	deniedTransfers string
	// brokenTransfers answers that read with what is no JSON.
	brokenTransfers string
	// transferStatus answers these paged reads with an HTTP status.
	transferStatus map[string]int
	// giftCardTransactions answers their probe with this GraphQL error code.
	giftCardTransactions string
	// purchaseOrders are the pages of purchase orders, purchaseLines the
	// second page of an order's lines.
	purchaseOrders     []string
	purchaseLines      string
	deniedPurchases    bool
	forbiddenPurchases bool
	customer           string // the probe's customer node, JSON; "" for none

	// bulk are each read's file, full and changed (a read with a filter);
	// ends how each of its next reads ends (COMPLETED once they run out),
	// as a status or "FAILED:<errorCode>".
	bulk, changed map[string]string
	ends          map[string][]string
	refuseRun     string // a userError every start is refused with
	// size, roots and objects replace what a file's answer says of it.
	size, roots, objects map[string]int64
	noURL                map[string]bool
	cut                  map[string]bool // its download is cut off once mid-line
	fileStatus           int             // every download's answer when not 0
	fileScheme           string          // the files' scheme when not http
	lost                 bool            // every bulk read polled is unknown
	busy                 int             // the next n starts are refused: the app runs five
	unsure               int             // the next n starts start, answered with a 502
	running              []shopifyFakeOp // reads running before the test
	started              []shopifyFakeOp
	downloads            []string // each download's Range header

	// paged are each paged read's pages, each the answer's data as JSON.
	paged map[string][]string
	// firstNode answers a probe of a root connection's first node.
	firstNode    map[string]bool
	events       []string // destroy events, "SUBJECT_TYPE gid"
	eventsDenied bool
	queries      []string // each GraphQL call's text
	filters      []string // each filtered read's filter
	nextID       int
	// unexpected lets a query the fake doesn't know through, answered
	// with an error, rather than fail the test.
	unexpected bool
}

func newShopifyStore(t *testing.T) *shopifyStore {
	s := &shopifyStore{t: t, token: shopifyTestToken, scopes: shopifyAllScopes, notApproved: map[string]bool{}, old: map[string]bool{}, restore: 1000,
		bulk: map[string]string{}, changed: map[string]string{}, ends: map[string][]string{}, size: map[string]int64{},
		roots: map[string]int64{}, objects: map[string]int64{}, noURL: map[string]bool{}, cut: map[string]bool{},
		paged: map[string][]string{}, firstNode: map[string]bool{}}
	server := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(server.Close)
	s.url = server.URL
	return s
}

// clientCredentials makes the store take a Dev Dashboard app's Client ID
// and secret, which give a token of its own.
func (s *shopifyStore) clientCredentials() *shopifyStore {
	s.clientID, s.token = shopifyTestClientID, "fake-client-credentials-token-1"
	return s
}

func (s *shopifyStore) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.URL.Path == "/admin/oauth/access_token":
		s.tokenRequests++
		_ = r.ParseForm()
		switch {
		case s.tokenStatus != 0:
			w.WriteHeader(s.tokenStatus)
			_, _ = w.Write([]byte(s.tokenBody))
		case r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("client_id") != s.clientID ||
			r.PostForm.Get("client_secret") != shopifyTestSecret:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"Client authentication failed"}`))
		default:
			_, _ = fmt.Fprintf(w, `{"access_token":%q,"scope":"read_orders","expires_in":86399}`, s.token)
		}
	case strings.HasPrefix(r.URL.Path, "/bulk/"):
		s.download(w, r)
	case r.URL.Path == "/admin/api/"+shopifyVersion+"/graphql.json", r.URL.Path == "/admin/api/"+shopifyPurchaseVersion+"/graphql.json":
		s.graphql(w, r)
	default:
		s.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *shopifyStore) graphql(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	raw, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(raw, &body); err != nil {
		s.t.Errorf("graphql body: %v", err)
	}
	q := body.Query
	s.queries = append(s.queries, q)
	if strings.Contains(q, "PurchaseOrder") != strings.Contains(r.URL.Path, shopifyPurchaseVersion) {
		s.t.Errorf("%s asked of %s", q, r.URL.Path)
	}
	w.Header().Set("X-Shopify-API-Version", strings.Split(r.URL.Path, "/")[3])
	if r.Header.Get("X-Shopify-Access-Token") != s.token || s.unauthorized > 0 {
		s.unauthorized = max(s.unauthorized-1, 0)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errors":"[API] Invalid API key or access token (unrecognized login or wrong password)"}`))
		return
	}
	if len(s.statuses) > 0 {
		status := s.statuses[0]
		s.statuses = s.statuses[1:]
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(status)
		return
	}
	if s.throttled > 0 {
		s.throttled--
		_, _ = fmt.Fprintf(w, `{"errors":[{"message":"Throttled","extensions":{"code":"THROTTLED","retryAfterSeconds":%d}}],`+
			`"extensions":{"cost":{"requestedQueryCost":50,"actualQueryCost":null,"throttleStatus":`+
			`{"maximumAvailable":2000,"currentlyAvailable":0,"restoreRate":%g}}}}`, s.retryAfterSeconds, s.restore)
		return
	}
	data, errs := s.answer(q, body.Variables)
	if status, err := strconv.Atoi(errs); err == nil {
		if status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "180")
		}
		w.WriteHeader(status)
		return
	}
	answer := map[string]any{"data": json.RawMessage(data)}
	if errs != "" {
		answer["errors"] = json.RawMessage(errs)
	}
	out, _ := json.Marshal(answer)
	_, _ = w.Write(out)
}

var shopifyFakeZone = func() *time.Location {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		panic(err)
	}
	return zone
}()

// answer is a query's data, and its errors when it has any.
func (s *shopifyStore) answer(q string, vars map[string]any) (string, string) {
	switch {
	case strings.HasPrefix(q, "query Identity"):
		scopes := make([]string, 0, len(s.scopes))
		for _, scope := range s.scopes {
			scopes = append(scopes, fmt.Sprintf(`{"handle":%q}`, scope))
		}
		return `{"shop":{"id":"gid://shopify/Shop/1","name":"Acme","myshopifyDomain":"acme.myshopify.com",` +
			`"primaryDomain":{"host":"acme.example"},"currencyCode":"USD","ianaTimezone":"America/New_York",` +
			`"createdAt":"2020-01-01T00:00:00Z"},"currentAppInstallation":{"accessScopes":[` + strings.Join(scopes, ",") + `]}}`, ""
	case strings.HasPrefix(q, "query OrdersCount"):
		n := s.ordersCount(fmt.Sprint(vars["query"]))
		if n < 0 {
			return "null", `[{"message":"Failed to complete in time.","extensions":{"code":"TIMEOUT"}}]`
		}
		return fmt.Sprintf(`{"ordersCount":{"count":%d,"precision":"EXACT"}}`, n), ""
	case strings.Contains(q, "shopifyqlQuery"):
		if !slices.Contains(s.scopes, "read_reports") {
			s.t.Error("ShopifyQL was called without read_reports")
		}
		if s.reportThrottled {
			return `{"shopifyqlQuery":null}`, `[{"message":"Throttled","extensions":{"code":"THROTTLED"}}]`
		}
		if s.reportFails != "" {
			return `{"shopifyqlQuery":null}`, s.reportFails
		}
		if s.reportParseError {
			return `{"shopifyqlQuery":{"parseErrors":["unsupported query"],"tableData":null}}`, ""
		}
		if s.notApproved["daily_sessions"] {
			return `{"shopifyqlQuery":null}`, `[{"message":"Access denied for shopifyqlQuery field","extensions":{"code":"ACCESS_DENIED"}}]`
		}
		report, _ := vars["query"].(string)
		if words := strings.Fields(report); words[1] != "sessions" {
			at := slices.Index(words, "SINCE")
			limit, _ := strconv.Atoi(words[at+5])
			rows := []map[string]string{}
			if answer := s.reports[words[1]]; answer != nil {
				rows = answer(words[at+1], words[at+3], limit)
			}
			// The columns are those the query names.
			var columns []map[string]string
			for _, name := range words[3:slices.Index(words, "WITH")] {
				if name = strings.TrimSuffix(name, ","); name != "GROUP" && name != "BY" {
					columns = append(columns, map[string]string{"name": name, "dataType": "STRING"})
				}
			}
			table := map[string]any{"columns": columns, "rows": rows}
			if s.reportOmitsRows {
				delete(table, "rows")
			}
			data, _ := json.Marshal(map[string]any{"shopifyqlQuery": map[string]any{"parseErrors": []string{}, "tableData": table}})
			return string(data), ""
		}
		// The store's days, and only the sessions Shopify's own reports count.
		for _, part := range []string{"WHERE human_or_bot_session = 'human' AND session_browser_activity = 'detected' TIMESERIES day",
			"WITH TIMEZONE 'America/New_York' "} {
			if !strings.Contains(report, part) {
				s.t.Errorf("sessions report lacks %q: %s", part, report)
			}
		}
		_, span, _ := strings.Cut(report, "SINCE ")
		days := strings.Fields(span)
		first, last := days[0], days[2]
		return fmt.Sprintf(`{"shopifyqlQuery":{"parseErrors":[],"tableData":{"columns":[{"name":"day","dataType":"DAY_TIMESTAMP"},{"name":"sessions","dataType":"INTEGER"}],"rows":[{"day":%q,"sessions":"0"},{"day":%q,"sessions":"6"}]}}}`, first, last), ""
	case strings.HasPrefix(q, "query Probe") && strings.Contains(q, "customer { id }"):
		if s.notApproved["orders"] {
			return `{"orders":null}`, `[{"message":"This app is not approved to access the Customer object.","extensions":{"code":"ACCESS_DENIED"}}]`
		}
		return `{"orders":{"edges":[]}}`, ""
	case strings.HasPrefix(q, "query Probe") && strings.Contains(q, "orders_count"):
		if s.notApproved["customers"] {
			return `{"customers":null}`, `[{"message":"This app is not approved to access the Customer object.","extensions":{"code":"ACCESS_DENIED"}}]`
		}
		if s.customer == "" {
			return `{"customers":{"edges":[]}}`, ""
		}
		return `{"customers":{"edges":[{"node":` + s.customer + `}]}}`, ""
	case s.deniedCheckouts && strings.HasPrefix(q, "query Probe { abandonedCheckouts("):
		return `null`, `[{"message":"Access denied for abandonedCheckouts field.","extensions":{"code":"ACCESS_DENIED"}}]`
	case s.giftCardTransactions != "" && strings.HasPrefix(q, "query Probe { giftCards(first: 1) { edges { node { id transactions("):
		return `null`, fmt.Sprintf(`[{"message":"Access denied for transactions field.","extensions":{"code":%q}}]`, s.giftCardTransactions)
	case s.deniedGiftCards && strings.HasPrefix(q, "query Probe { giftCards("):
		return `null`, `[{"message":"Access denied for giftCards field.","extensions":{"code":"ACCESS_DENIED"}}]`
	case s.forbiddenPurchases && strings.HasPrefix(q, "query Probe { inventoryPurchaseOrders("):
		return `null`, `[{"message":"Access denied","extensions":{"code":"ACCESS_DENIED"}}]`
	case s.deniedPurchases && strings.HasPrefix(q, "query Probe { inventoryPurchaseOrders("):
		return `null`, `[{"message":"Field 'inventoryPurchaseOrders' doesn't exist on type 'QueryRoot'","extensions":{"code":"undefinedField"}}]`
	case strings.HasPrefix(q, "query Probe { inventoryPurchaseOrders("):
		return `{"inventoryPurchaseOrders":{"nodes":[]}}`, ""
	case strings.HasPrefix(q, "query PurchaseOrders("):
		if strings.Count(q, "nodes { id ") != 2 {
			s.t.Errorf("purchase orders and lines asked without their ids: %s", q)
		}
		page := 0
		if after, ok := vars["after"].(string); ok {
			page, _ = strconv.Atoi(after)
		}
		if page >= len(s.purchaseOrders) {
			return `{"inventoryPurchaseOrders":{"nodes":[],"pageInfo":{"hasNextPage":false}}}`, ""
		}
		return s.purchaseOrders[page], ""
	case strings.HasPrefix(q, "query PurchaseOrderLines("):
		if !strings.Contains(q, "nodes { id ") {
			s.t.Errorf("order lines asked without their ids: %s", q)
		}
		if vars["id"] != "gid://shopify/InventoryPurchaseOrder/801" || vars["after"] != "l" {
			s.t.Errorf("order lines asked with %v", vars)
		}
		return s.purchaseLines, ""
	case s.deniedRefundLines && strings.HasPrefix(q, "query Probe") && strings.Contains(q, "refundLineItems"):
		return `null`, `[{"message":"Access denied for refundLineItems","extensions":{"code":"ACCESS_DENIED"}}]`
	case strings.HasPrefix(q, "query Probe"):
		field := strings.Fields(strings.TrimPrefix(q, "query Probe { "))[0]
		field = field[:strings.IndexByte(field, '(')]
		if strings.Contains(q, "has_variant_with_components:true") {
			// Of the store's bundles, not of all its products.
			if s.firstNode["product_variant_components"] {
				return `{"products":{"edges":[{"node":{"id":"gid://shopify/Product/1"}}]}}`, ""
			}
			return `{"products":{"edges":[]}}`, ""
		}
		if s.firstNode[field] {
			return fmt.Sprintf(`{%q:{"edges":[{"node":{"id":"gid://shopify/Thing/1"}}]}}`, field), ""
		}
		return fmt.Sprintf(`{%q:{"edges":[]}}`, field), ""
	case strings.HasPrefix(q, "query Payments"):
		switch {
		case s.deniedPayments:
			return `{"shopifyPaymentsAccount":null}`, `[{"message":"Access denied for shopifyPaymentsAccount field.","extensions":{"code":"ACCESS_DENIED"}}]`
		case s.noPayments:
			return `{"shopifyPaymentsAccount":null}`, ""
		}
		if strings.Contains(q, "balance { amount currencyCode }") {
			balances := s.balances
			if balances == "" {
				balances = `[{"amount":"0.00","currencyCode":"USD"},{"amount":"9007199254740993.01","currencyCode":"EUR"}]`
			}
			return `{"shopifyPaymentsAccount":{"id":"gid://shopify/ShopifyPaymentsAccount/1","balance":` + balances + `}}`, ""
		}
		return `{"shopifyPaymentsAccount":{"id":"gid://shopify/ShopifyPaymentsAccount/1"}}`, ""
	case strings.HasPrefix(q, "query Running"):
		var nodes []string
		for _, op := range s.running {
			nodes = append(nodes, fmt.Sprintf(`{"id":%q,"query":%q,"createdAt":%q}`, op.id, op.query, cmp.Or(op.created, time.Now()).UTC().Format(time.RFC3339)))
		}
		return `{"bulkOperations":{"nodes":[` + strings.Join(nodes, ",") + `]}}`, ""
	case strings.HasPrefix(q, "mutation") && s.bulkOff:
		return `{"bulkOperationRunQuery":null}`, `[{"message":"Access denied for bulkOperationRunQuery field. Required access: see ` +
			`https://shopify.dev/docs/apps/build/apis/graphql-admin/bulk-operations/queries#enabling-access-to-bulk-operations.",` +
			`"extensions":{"code":"ACCESS_DENIED"},"path":["bulkOperationRunQuery"]}]`
	case strings.HasPrefix(q, "mutation Probe"):
		if query, _ := vars["query"].(string); query != shopifyBulkProbe {
			s.t.Errorf("probe of %s", query)
		}
		s.probes++
		return `{"bulkOperationRunQuery":{"bulkOperation":{"id":"gid://shopify/BulkOperation/999"},"userErrors":[]}}`, ""
	case strings.HasPrefix(q, "mutation Run"):
		query, _ := vars["query"].(string)
		name := shopifyFakeName(query)
		switch {
		case s.refuseRun != "":
			return fmt.Sprintf(`{"bulkOperationRunQuery":{"bulkOperation":null,"userErrors":[{"field":["query"],"message":%q,"code":"INVALID"}]}}`, s.refuseRun), ""
		case s.busy > 0:
			s.busy--
			return `{"bulkOperationRunQuery":{"bulkOperation":null,"userErrors":[{"field":null,"message":"A bulk query operation for this app and shop is already in progress","code":"OPERATION_IN_PROGRESS"}]}}`, ""
		}
		group, _ := vars["group"].(bool)
		end := "COMPLETED"
		if ends := s.ends[name]; len(ends) > 0 {
			end, s.ends[name] = ends[0], ends[1:]
		}
		if end == "502" {
			return "", end
		}
		filter, filtered := shopifyFakeFilter(query)
		if filtered {
			s.filters = append(s.filters, name+" "+filter)
		}
		s.nextID++
		op := shopifyFakeOp{id: "gid://shopify/BulkOperation/" + strconv.Itoa(s.nextID), name: name, query: query, group: group,
			filtered: filtered, states: []string{"CREATED", "RUNNING", end}}
		s.started = append(s.started, op)
		if s.unsure > 0 {
			s.unsure--
			s.running = append(s.running, op)
			return "", "502"
		}
		return fmt.Sprintf(`{"bulkOperationRunQuery":{"bulkOperation":{"id":%q,"status":"CREATED"},"userErrors":[]}}`, op.id), ""
	case strings.HasPrefix(q, "query Op("):
		id, _ := vars["id"].(string)
		return `{"bulkOperation":` + s.state(id) + `}`, ""
	case strings.HasPrefix(q, "query Events"):
		if s.eventsDenied {
			return `{"events":null}`, `[{"message":"Access denied for events field.","extensions":{"code":"ACCESS_DENIED"}}]`
		}
		filter, _ := vars["query"].(string)
		s.filters = append(s.filters, "events "+filter)
		var edges []string
		for _, e := range s.events {
			kind, id, _ := strings.Cut(e, " ")
			edges = append(edges, fmt.Sprintf(`{"node":{"__typename":"BasicEvent","id":"gid://shopify/BasicEvent/9","subjectId":%q,"subjectType":%q}}`, id, kind))
		}
		return `{"events":{"edges":[` + strings.Join(edges, ",") + `],"pageInfo":{"hasNextPage":false,"endCursor":null}}}`, ""
	case strings.HasPrefix(q, "query Page("):
		name := shopifyFakeName(q)
		if filter, ok := shopifyFakeFilter(q); ok {
			s.filters = append(s.filters, name+" "+filter)
		}
		if status := s.transferStatus[name]; status != 0 {
			return "", strconv.Itoa(status)
		}
		if s.brokenTransfers == name {
			return "{", ""
		}
		if s.deniedTransfers == name {
			return `null`, `[{"message":"Access denied for inventoryTransfers field.","extensions":{"code":"ACCESS_DENIED"}}]`
		}
		pages := s.paged[name]
		page := 0
		if after, ok := vars["after"].(string); ok {
			page, _ = strconv.Atoi(after)
		}
		if page >= len(pages) {
			return shopifyFakeEmpty(name), ""
		}
		return pages[page], ""
	case strings.HasPrefix(q, "query RefundLines("):
		if s.deniedRefundLines {
			return `null`, `[{"message":"Access denied for refundLineItems","extensions":{"code":"ACCESS_DENIED"}}]`
		}
		var nodes []string
		for _, id := range vars["ids"].([]any) {
			if s.goneRefunds[id.(string)] {
				nodes = append(nodes, "null")
				continue
			}
			page := `{"nodes":[],"pageInfo":{"hasNextPage":false}}`
			if pages := s.refundLines[id.(string)]; len(pages) > 0 {
				page = pages[0]
			}
			nodes = append(nodes, fmt.Sprintf(`{"id":%q,"refundLineItems":%s}`, id, page))
		}
		return `{"nodes":[` + strings.Join(nodes, ",") + `]}`, ""
	case strings.HasPrefix(q, "query RefundLinePage("):
		id := vars["id"].(string)
		page, _ := strconv.Atoi(vars["after"].(string))
		if pages := s.refundLines[id]; page < len(pages) && pages[page] != "" {
			return fmt.Sprintf(`{"node":{"id":%q,"refundLineItems":%s}}`, id, pages[page]), ""
		}
		return `{"node":null}`, ""
	case strings.HasPrefix(q, "query FulfillmentLines("):
		s.lineReads++
		var nodes []string
		for _, id := range vars["ids"].([]any) {
			page := "null"
			if pages := s.fulfillmentLines[id.(string)]; len(pages) > 0 {
				page = fmt.Sprintf(`{"id":%q,"fulfillmentLineItems":%s}`, id, pages[0])
			}
			nodes = append(nodes, page)
		}
		return `{"nodes":[` + strings.Join(nodes, ",") + `]}`, ""
	case strings.HasPrefix(q, "query FulfillmentLinePage("):
		page, _ := strconv.Atoi(vars["after"].(string))
		if p := s.fulfillmentLines[vars["id"].(string)][page]; p != "" {
			return `{"fulfillment":{"fulfillmentLineItems":` + p + `}}`, ""
		}
		return `{"fulfillment":null}`, ""
	}
	if !s.unexpected {
		s.t.Errorf("unexpected query %s", q)
	}
	return `null`, `[{"message":"unexpected query"}]`
}

// state answers a poll of bulk read id: its next state, and once
// COMPLETED its file.
func (s *shopifyStore) state(id string) string {
	i := slices.IndexFunc(s.started, func(op shopifyFakeOp) bool { return op.id == id })
	if s.lost {
		return "null"
	}
	if i < 0 {
		i = slices.IndexFunc(s.running, func(op shopifyFakeOp) bool { return op.id == id })
		if i < 0 {
			return "null"
		}
		s.started = append(s.started, s.running[i])
		s.started[len(s.started)-1].states = []string{"RUNNING", "COMPLETED"}
		i = len(s.started) - 1
	}
	op := &s.started[i]
	state := op.states[0]
	if len(op.states) > 1 {
		op.states = op.states[1:]
	}
	if status, code, failed := strings.Cut(state, ":"); failed {
		return fmt.Sprintf(`{"id":%q,"status":%q,"errorCode":%q,"objectCount":"0","rootObjectCount":"0","fileSize":null,"url":null}`, id, status, code)
	}
	if state != "COMPLETED" {
		return fmt.Sprintf(`{"id":%q,"status":%q,"objectCount":"0","rootObjectCount":"0","fileSize":null,"url":null}`, id, state)
	}
	body := s.file(op)
	lines := strings.Count(body, "\n")
	roots := int64(0)
	for line := range strings.Lines(body) {
		if !strings.Contains(line, "__parentId") {
			roots++
		}
	}
	size, objects := int64(len(body)), int64(lines)
	if v, ok := s.size[op.name]; ok {
		size = v
	}
	if v, ok := s.roots[op.name]; ok {
		roots = v
	}
	if v, ok := s.objects[op.name]; ok {
		objects = v
	}
	address := s.url + "/bulk/" + url.PathEscape(op.id) + "?X-Goog-Signature=fake-signature"
	if s.fileScheme != "" {
		address = s.fileScheme + strings.TrimPrefix(address, "http")
	}
	address = strconv.Quote(address)
	if body == "" || s.noURL[op.name] {
		address = "null"
	}
	return fmt.Sprintf(`{"id":%q,"status":"COMPLETED","errorCode":null,"objectCount":"%d","rootObjectCount":"%d","fileSize":"%d","url":%s}`,
		id, objects, roots, size, address)
}

// file is a bulk read's JSONL: its changed one for a filtered read. An
// app without read_all_orders doesn't see the old orders, nor anything
// under them.
func (s *shopifyStore) file(op *shopifyFakeOp) string {
	body := s.bulk[op.name]
	if op.filtered {
		body = s.changed[op.name]
	}
	// Shopify gives no field the read didn't ask for.
	for _, field := range []string{"acceptedQuantity", "rejectedQuantity"} {
		if !strings.Contains(op.query, field) {
			body = regexp.MustCompile(`"`+field+`":\d+,`).ReplaceAllString(body, "")
		}
	}
	if slices.Contains(s.scopes, "read_all_orders") || op.name != "orders" && op.name != "adjustments" {
		return body
	}
	var kept strings.Builder
	gone := map[string]bool{}
	for line := range strings.Lines(body) {
		var node struct {
			ID     string `json:"id"`
			Parent string `json:"__parentId"`
		}
		_ = json.Unmarshal([]byte(line), &node)
		if s.old[node.ID] || gone[node.Parent] {
			gone[node.ID] = true
			continue
		}
		kept.WriteString(line)
	}
	return kept.String()
}

// download serves a bulk file, cut off mid-line once when the test asks,
// then from where a Range header resumes it.
func (s *shopifyStore) download(w http.ResponseWriter, r *http.Request) {
	id, _ := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/bulk/"))
	i := slices.IndexFunc(s.started, func(op shopifyFakeOp) bool { return op.id == id })
	if i < 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	op := &s.started[i]
	body := s.file(op)
	s.downloads = append(s.downloads, r.Header.Get("Range"))
	if s.fileStatus != 0 {
		w.WriteHeader(s.fileStatus)
		return
	}
	if from, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ok {
		n, _ := strconv.Atoi(strings.TrimSuffix(from, "-"))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", n, len(body)-1, len(body)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte(body[n:]))
		return
	}
	if s.cut[op.name] {
		s.cut[op.name] = false
		cutAt := strings.IndexByte(body, '\n') + 10 // past the first line, inside the second
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body[:cutAt]))
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
		return
	}
	_, _ = w.Write([]byte(body))
}

// shopifyFakeFilter is a read's change filter, its root's query argument; the
// bundles' read has one of its own on every sync, which is none.
func shopifyFakeFilter(q string) (string, bool) {
	_, rest, ok := strings.Cut(q, "query: ")
	if !ok {
		return "", false
	}
	var filter string
	err := json.NewDecoder(strings.NewReader(rest)).Decode(&filter)
	return filter, err == nil && filter != "has_variant_with_components:true"
}

// shopifyFakeName is the name of the read (shopifyOp.name) a query is.
func shopifyFakeName(q string) string {
	q = strings.TrimPrefix(strings.TrimPrefix(q, "query Page($after: String) "), "{ ")
	q = strings.TrimPrefix(q, "shopifyPaymentsAccount { ")
	field := q[:strings.IndexAny(q, "( ")]
	switch field {
	case "orders":
		if strings.Contains(q, "agreements") {
			return "adjustments"
		}
		if strings.Contains(q, "customerJourneySummary") {
			return "order_journeys"
		}
		return "orders"
	case "products":
		if strings.Contains(q, "productVariantComponents") {
			return "product_variant_components"
		}
		return "products"
	case "inventoryItems":
		return "inventory"
	case "inventoryTransfers":
		if strings.Contains(q, "shipments") {
			return shopifyShipmentLines
		}
		return "inventory_transfers"
	case "abandonedCheckouts":
		return "abandoned_checkouts"
	case "balanceTransactions":
		return "balance_transactions"
	case "giftCards":
		if strings.Contains(q, "transactions") {
			return shopifyGiftCardTransactions
		}
		return "gift_cards"
	case "discountNodes":
		return "discounts"
	}
	return field
}

// shopifyFakeEmpty is a paged read's data with no nodes.
func shopifyFakeEmpty(name string) string {
	op := shopifyOps[slices.IndexFunc(shopifyOps, func(op shopifyOp) bool { return op.name == name })]
	data := fmt.Sprintf(`{%q:{"edges":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}`, op.root.field)
	for _, field := range slices.Backward(op.path) {
		data = fmt.Sprintf(`{%q:%s}`, field, data)
	}
	return data
}

// shopifyLines joins JSONL lines, each with its newline.
func shopifyLines(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

// shopifyFullStore is a store holding something of every table.
func shopifyFullStore(t *testing.T) *shopifyStore {
	s := newShopifyStore(t)
	s.bulk["orders"] = shopifyLines(
		`{"__typename":"Order","id":"gid://shopify/Order/1","name":"#1001","updatedAt":"2026-12-01T00:00:00Z","test":false,"taxesIncluded":true,`+
			`"customer":{"id":"gid://shopify/Customer/7"},"totalPriceSet":{"shopMoney":{"amount":"30.00"},"presentmentMoney":{"amount":"27.50"}},`+
			`"tags":["vip"],"transactions":[{"id":"gid://shopify/OrderTransaction/11","kind":"SALE","status":"SUCCESS",`+
			`"paymentId":"pay-11","authorizationCode":"AUTH-11","amountSet":{"shopMoney":{"amount":"30.00","currencyCode":"USD"}},"fees":[]}],`+
			`"refunds":[{"id":"gid://shopify/Refund/31","totalRefundedSet":{"shopMoney":{"amount":"10.00"}},"return":null,"duties":[]}],`+
			`"fulfillments":[{"id":"gid://shopify/Fulfillment/41","status":"SUCCESS","location":{"id":"gid://shopify/Location/5"},`+
			`"trackingInfo":[{"company":"UPS","number":"1Z","url":"https://ups.example/1Z"}]}]}`,
		`{"__typename":"LineItem","id":"gid://shopify/LineItem/21","quantity":2,"currentQuantity":1,"sku":"MUG",`+
			`"taxLines":[{"title":"VAT","rate":0.2,"priceSet":{"shopMoney":{"amount":"1.5"}}},{"title":"City","rate":0.01,"priceSet":{"shopMoney":{"amount":"0.25"}}}],`+
			`"discountAllocations":[{"allocatedAmountSet":{"shopMoney":{"amount":"2.00"}},"discountApplication":{"__typename":"DiscountCodeApplication","code":"WELCOME"}}],`+
			`"__parentId":"gid://shopify/Order/1"}`,
		`{"__typename":"ShippingLine","id":"gid://shopify/ShippingLine/51","title":"Standard","isRemoved":false,"taxLines":[{"title":"VAT","rate":0.2,"priceSet":{"shopMoney":{"amount":"1.50"}}},{"title":"City","rate":0.05,"priceSet":{"shopMoney":{"amount":"0.25"}}}],"__parentId":"gid://shopify/Order/1"}`,
		`{"__typename":"Order","id":"gid://shopify/Order/2","name":"#1002","updatedAt":"2026-12-02T00:00:00Z","transactions":[],"refunds":[],"fulfillments":[]}`,
	)
	s.bulk["adjustments"] = shopifyLines(
		`{"__typename":"Order","id":"gid://shopify/Order/1"}`,
		`{"__typename":"OrderAgreement","id":"gid://shopify/SalesAgreement/61","reason":"ORDER","happenedAt":"2026-11-01T00:00:00Z","__parentId":"gid://shopify/Order/1"}`,
		`{"__typename":"ProductSale","id":"gid://shopify/Sale/71","actionType":"ORDER","lineType":"PRODUCT","quantity":2,"totalAmount":{"shopMoney":{"amount":"30.00"}},"lineItem":{"id":"gid://shopify/LineItem/21"},"__parentId":"gid://shopify/SalesAgreement/61"}`,
		`{"__typename":"RefundAgreement","id":"gid://shopify/SalesAgreement/62","reason":"REFUND","happenedAt":"2026-11-03T00:00:00Z",`+
			`"refund":{"id":"gid://shopify/Refund/31"},"__parentId":"gid://shopify/Order/1"}`,
		`{"__typename":"ProductSale","id":"gid://shopify/Sale/72","actionType":"RETURN","lineType":"PRODUCT","quantity":-1,`+
			`"totalAmount":{"shopMoney":{"amount":"-10.00"}},"lineItem":{"id":"gid://shopify/LineItem/21"},"__parentId":"gid://shopify/SalesAgreement/62"}`,
		`{"__typename":"Return","id":"gid://shopify/Return/81","name":"#1001-R1","status":"OPEN","totalQuantity":1,"__parentId":"gid://shopify/Order/1"}`,
		`{"__typename":"ReturnLineItem","id":"gid://shopify/ReturnLineItem/91","quantity":1,"returnReasonDefinition":{"handle":"size-too-small","name":"Size too small"},`+
			`"fulfillmentLineItem":{"lineItem":{"id":"gid://shopify/LineItem/21"}},"__parentId":"gid://shopify/Return/81"}`,
		`{"__typename":"Order","id":"gid://shopify/Order/2"}`,
	)
	s.bulk["customers"] = shopifyLines(
		`{"__typename":"Customer","id":"gid://shopify/Customer/7","firstName":"Ada","numberOfOrders":"3","updatedAt":"2026-12-01T00:00:00Z",`+
			`"defaultEmailAddress":{"emailAddress":"ada@example.com","marketingState":"SUBSCRIBED"},"amountSpent":{"amount":"90.00"}}`,
		`{"__typename":"Customer","id":"gid://shopify/Customer/8","firstName":"Grace","numberOfOrders":"0"}`,
	)
	s.bulk["products"] = shopifyLines(
		`{"__typename":"Product","id":"gid://shopify/Product/100","title":"Mug","status":"ACTIVE","updatedAt":"2026-12-01T00:00:00Z"}`,
		`{"__typename":"ProductVariant","id":"gid://shopify/ProductVariant/101","sku":"MUG","price":"15.00","requiresComponents":true,`+
			`"inventoryItem":{"id":"gid://shopify/InventoryItem/200","unitCost":{"amount":"4.00"}},"__parentId":"gid://shopify/Product/100"}`,
	)
	s.bulk["product_variant_components"] = shopifyLines(
		`{"__typename":"Product","id":"gid://shopify/Product/100"}`,
		`{"__typename":"ProductVariant","id":"gid://shopify/ProductVariant/101","__parentId":"gid://shopify/Product/100"}`,
		`{"__typename":"ProductVariantComponent","id":"gid://shopify/ProductVariantComponent/103","quantity":2,`+
			`"productVariant":{"id":"gid://shopify/ProductVariant/102"},"__parentId":"gid://shopify/ProductVariant/101"}`,
	)
	s.bulk["inventory"] = shopifyLines(
		`{"__typename":"InventoryItem","id":"gid://shopify/InventoryItem/200","sku":"MUG","tracked":true}`,
		`{"__typename":"InventoryLevel","id":"gid://shopify/InventoryLevel/201","location":{"id":"gid://shopify/Location/5"},`+
			`"quantities":[{"name":"available","quantity":7},{"name":"on_hand","quantity":9}],"__parentId":"gid://shopify/InventoryItem/200"}`,
	)
	s.bulk["balance_transactions"] = shopifyLines(
		`{"__typename":"ShopifyPaymentsBalanceTransaction","id":"gid://shopify/ShopifyPaymentsBalanceTransaction/301","type":"CHARGE",` +
			`"amount":{"amount":"30.00","currencyCode":"USD"},"fee":{"amount":"1.17"},"net":{"amount":"28.83"},"sourceOrderTransactionId":"11",` +
			`"associatedOrder":{"id":"gid://shopify/Order/1"},"associatedPayout":{"id":"gid://shopify/ShopifyPaymentsPayout/401","status":"PAID"},` +
			`"__parentId":"gid://shopify/ShopifyPaymentsAccount/1"}`,
	)
	s.fulfillmentLines = map[string][]string{"gid://shopify/Fulfillment/41": {
		`{"nodes":[{"id":"gid://shopify/FulfillmentLineItem/45","quantity":2,"lineItem":{"id":"gid://shopify/LineItem/21"}}],"pageInfo":{"hasNextPage":false}}`}}
	s.bulk["abandoned_checkouts"] = shopifyLines(
		`{"__typename":"AbandonedCheckout","id":"gid://shopify/AbandonedCheckout/71","name":"#C1","createdAt":"2026-11-01T00:00:00Z",`+
			`"updatedAt":"2026-11-02T00:00:00Z","completedAt":null,"totalPriceSet":{"shopMoney":{"amount":"24.00","currencyCode":"USD"}}}`,
		`{"__typename":"AbandonedCheckoutLineItem","id":"gid://shopify/AbandonedCheckoutLineItem/72","quantity":2,`+
			`"variant":{"id":"gid://shopify/ProductVariant/101"},"__parentId":"gid://shopify/AbandonedCheckout/71"}`,
		`{"__typename":"AbandonedCheckoutLineItem","id":"gid://shopify/AbandonedCheckoutLineItem/73","quantity":1,`+
			`"variant":null,"__parentId":"gid://shopify/AbandonedCheckout/71"}`,
	)
	visit := func(utm string) string {
		return `{"occurredAt":"2026-10-30T00:00:00Z","utmParameters":` + utm + `}`
	}
	s.bulk["order_journeys"] = shopifyLines(
		`{"__typename":"Order","id":"gid://shopify/Order/1","customerJourneySummary":{"ready":true,"firstVisit":`+
			visit(`{"source":"newsletter","medium":"email","campaign":"autumn","content":null,"term":null}`)+`,"lastVisit":`+strings.Replace(visit(`{"source":"google"}`), "10-30", "10-31", 1)+`}}`,
		`{"__typename":"Order","id":"gid://shopify/Order/2","customerJourneySummary":{"ready":false,"firstVisit":null,"lastVisit":null}}`,
	)
	transfer := `{"__typename":"InventoryTransfer","id":"gid://shopify/InventoryTransfer/901"`
	s.bulk["inventory_transfers"] = shopifyLines(
		transfer+`,"name":"#T0001","status":"IN_PROGRESS","note":"call Ann","tags":["autumn"],"totalQuantity":10,"receivedQuantity":5,`+
			`"origin":{"name":"Depot","location":null},"destination":{"name":"Shop","location":{"id":"gid://shopify/Location/5"}}}`,
		`{"__typename":"InventoryTransferLineItem","id":"gid://shopify/InventoryTransferLineItem/911","totalQuantity":10,"shippedQuantity":10,`+
			`"inventoryItem":{"id":"gid://shopify/InventoryItem/201"},"__parentId":"gid://shopify/InventoryTransfer/901"}`)
	s.bulk[shopifyShipmentLines] = shopifyLines(transfer+"}",
		`{"__typename":"InventoryShipment","id":"gid://shopify/InventoryShipment/921","name":"#T0001-1","status":"PARTIALLY_RECEIVED",`+
			`"dateShipped":"2026-12-02T00:00:00Z","dateReceived":"2026-12-04T00:00:00Z","tracking":{"arrivesAt":"2026-12-03T00:00:00Z"},`+
			`"__parentId":"gid://shopify/InventoryTransfer/901"}`,
		`{"__typename":"InventoryShipmentLineItem","id":"gid://shopify/InventoryShipmentLineItem/931","quantity":10,"acceptedQuantity":4,`+
			`"rejectedQuantity":1,"canceledQuantity":0,"unreceivedQuantity":5,"inventoryItem":{"id":"gid://shopify/InventoryItem/201"},`+
			`"__parentId":"gid://shopify/InventoryShipment/921"}`)
	line := func(id, quantity int) string {
		return fmt.Sprintf(`{"id":"gid://shopify/InventoryPurchaseOrderLineItem/%d","totalQuantity":%d,`+
			`"inventoryItem":{"id":"gid://shopify/InventoryItem/201"}}`, id, quantity)
	}
	order := func(id int, lines string, moreLines bool, next string) string {
		return fmt.Sprintf(`{"inventoryPurchaseOrders":{"nodes":[{"id":"gid://shopify/InventoryPurchaseOrder/%d","status":"ORDERED",`+
			`"estimatedArrival":"2026-12-01","destination":{"location":{"id":"gid://shopify/Location/5"}},"origin":null,`+
			`"lineItems":{"nodes":[%s],"pageInfo":{"hasNextPage":%t,"endCursor":"l"}}}],"pageInfo":{"hasNextPage":%t,"endCursor":%q}}}`,
			id, lines, moreLines, next != "", next)
	}
	s.purchaseOrders = []string{order(801, line(1, 4), true, "1"), order(802, line(3, 6), false, "")}
	s.purchaseLines = `{"node":{"lineItems":{"nodes":[` + line(2, 5) + `],"pageInfo":{"hasNextPage":false}}}}`
	s.paged["orders"] = []string{`{"orders":{"edges":[{"node":{"__typename":"Order","id":"gid://shopify/Order/1","name":"#1001",` +
		`"transactions":[{"id":"gid://shopify/OrderTransaction/11","kind":"SALE"}],"refunds":[],"fulfillments":[],` +
		`"lineItems":{"edges":[{"node":{"__typename":"LineItem","id":"gid://shopify/LineItem/21","sku":"MUG"}}]},` +
		`"shippingLines":{"edges":[]}}}],"pageInfo":{"hasNextPage":true,"endCursor":"1"}}}`}
	s.paged["locations"] = []string{
		`{"locations":{"edges":[{"node":{"__typename":"Location","id":"gid://shopify/Location/5","name":"Warehouse","isActive":true}}],` +
			`"pageInfo":{"hasNextPage":true,"endCursor":"1"}}}`,
		`{"locations":{"edges":[{"node":{"__typename":"Location","id":"gid://shopify/Location/6","name":"Shop","isActive":false,"isFulfillmentService":true}}],` +
			`"pageInfo":{"hasNextPage":false,"endCursor":null}}}`,
	}
	s.paged["discounts"] = []string{`{"discountNodes":{"edges":[{"node":{"__typename":"DiscountNode","id":"gid://shopify/DiscountCodeNode/501",` +
		`"discount":{"__typename":"DiscountCodeBasic","title":"Welcome","status":"ACTIVE","codesCount":{"count":1},"asyncUsageCount":4}}}],` +
		`"pageInfo":{"hasNextPage":false,"endCursor":null}}}`}
	s.bulk["gift_cards"] = shopifyLines(`{"__typename":"GiftCard","id":"gid://shopify/GiftCard/901",` +
		`"initialValue":{"amount":"50.00"},"balance":{"amount":"20.00","currencyCode":"USD"},"enabled":true,"order":{"id":"gid://shopify/Order/2"}}`)
	s.bulk[shopifyGiftCardTransactions] = shopifyLines(`{"__typename":"GiftCard","id":"gid://shopify/GiftCard/901"}`,
		`{"__typename":"GiftCardCreditTransaction","id":"gid://shopify/GiftCardCreditTransaction/911","amount":{"amount":"50.00","currencyCode":"USD"},`+
			`"processedAt":"2026-11-01T00:00:00Z","createdAt":"2026-11-01T00:00:01Z","__parentId":"gid://shopify/GiftCard/901"}`,
		`{"__typename":"GiftCardDebitTransaction","id":"gid://shopify/GiftCardDebitTransaction/912","amount":{"amount":"-30.00","currencyCode":"USD"},`+
			`"processedAt":"2026-12-01T00:00:00Z","createdAt":"2026-12-01T00:00:01Z","__parentId":"gid://shopify/GiftCard/901"}`)
	s.paged["payouts"] = []string{`{"shopifyPaymentsAccount":{"payouts":{"edges":[{"node":{"__typename":"ShopifyPaymentsPayout",` +
		`"id":"gid://shopify/ShopifyPaymentsPayout/401","status":"PAID","net":{"amount":"28.83","currencyCode":"USD"},` +
		`"bankAccount":{"accountNumberLastDigits":"6789"},"summary":{"chargesGross":{"amount":"30.00"}}}}],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}`}
	s.paged["disputes"] = []string{`{"shopifyPaymentsAccount":{"disputes":{"edges":[{"node":{"__typename":"ShopifyPaymentsDispute",` +
		`"id":"gid://shopify/ShopifyPaymentsDispute/601","order":{"id":"gid://shopify/Order/2"},"status":"NEEDS_RESPONSE",` +
		`"reasonDetails":{"reason":"FRAUDULENT"},"amount":{"amount":"12.00","currencyCode":"USD"}}}],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}`}
	return s
}

// shopifyTestKind is the kind with its stores at s, its waits shortened.
func shopifyTestKind(t *testing.T, s *shopifyStore) *shopifyKind {
	t.Helper()
	noBackoff(t)
	for _, v := range []*time.Duration{&shopifyPollFast, &shopifyPollSlow, &shopifyBusyWait, &shopifyThrottleFloor} {
		saved := *v
		*v = time.Millisecond
		t.Cleanup(func() { *v = saved })
	}
	return kindOf(t, NewCatalog(Endpoints{Shopify: s.url}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "shopify").(*shopifyKind)
}

// shopifySource is a source of the fake store, read with its custom app's
// token, or its app's Client ID and secret when the store takes them.
func shopifySource(s *shopifyStore) Source {
	if s.clientID != "" {
		return Source{Settings: json.RawMessage(`{"shop":"acme.myshopify.com","client_id":"` + s.clientID + `"}`), Secret: shopifyTestSecret}
	}
	return Source{Settings: json.RawMessage(`{"shop":"acme.myshopify.com"}`), Secret: shopifyTestToken}
}

// shopifySalesSource is shopifySource with the sales table asked for.
func shopifySalesSource(s *shopifyStore) Source {
	src := shopifySource(s)
	src.Settings = append(src.Settings[:len(src.Settings)-1:len(src.Settings)-1], `,"sales":true}`...)
	return src
}
