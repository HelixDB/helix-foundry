package connector

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/time/rate"
)

// Built at runtime, so no scanner takes the fixtures for real credentials.
var (
	amazonTestClientID = "amzn1.application-oa2-client." + "fake0000"
	amazonTestSecret   = "amzn1.oa2-cs.v1." + "fake-secret-0000"
	amazonTestToken    = "Atzr|" + "fake-refresh-token-0000wxyz"
	amazonTestAccess   = "Atza|" + "fake-access-0000"
)

const (
	amazonDE = "A1PA6795UKMFR9"
	amazonUK = "A1F83G8C2ARO7P"
	amazonFR = "A13V1IB3VIYZZH"
)

// amazonNoPace lifts Amazon's rate limits, waits and document checks for a
// test against a local fake.
func amazonNoPace(t *testing.T) {
	t.Helper()
	ops, poll, wait := amazonOps, amazonPoll, amazonReportWait
	lifted := map[string]amazonOp{}
	for op := range ops {
		lifted[op] = amazonOp{rate.Inf, 1}
	}
	amazonOps, amazonPoll, amazonReportWait = lifted, time.Millisecond, time.Minute
	t.Cleanup(func() { amazonOps, amazonPoll, amazonReportWait = ops, poll, wait })
	noBackoff(t)
}

// amazonOrder is one order line the fake's order reports hold: Amazon's
// order reports name a line by its SKU, with no order item id.
type amazonOrder struct {
	id, sku, channel, city string
	bought, updated        time.Time
}

// amazonFakeReport is one report the fake was asked for.
type amazonFakeReport struct {
	typ          string
	start, end   time.Time
	options      map[string]string
	marketplaces []string
	polls        int
	lost         string
}

// amazonFake is a seller's Selling Partner API and Login with Amazon: its
// marketplaces, orders, transactions and the rest, what it denies, and the
// calls it took.
type amazonFake struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	lwaError string
	denied   map[string]bool   // an operation, or getReports/createReport:<type>, answers 403
	limited  map[string]int    // an operation's next answers are 429
	failing  map[string]int    // an operation's next answers are 503
	status   map[string]string // a report type's final status (default DONE)
	charset  string            // the report documents' charset (default UTF-8)
	truncate bool              // gzip report documents cut short
	expired  string            // every SP-API answer is 403 with these details
	// lost are the statuses the next reports of a range starting on each day
	// end with: the last one stays, but for "DONE".
	lost         map[string][]string
	throttled    string // createReport for a range starting on this day answers 429
	orders       []amazonOrder
	settled      []amazonFakeSettlement
	settledSince time.Time
	txs          []map[string]any
	emptyPage    bool          // listTransactions answers an empty first page with a token
	txMargin     time.Duration // listTransactions also refuses a postedAfter less than this after two years back
	groups       []string
	inventory    []string
	kioskPages   int
	kioskEmpty   bool
	kioskEnd     string            // every query ends so: CANCELLED, or FATAL with an error document
	kioskLost    map[string]string // how each marketplace's queries end, as kioskEnd, or REFUSED when asked
	kioskNoASIN  bool              // a by-ASIN result also holds a group without an ASIN
	invalid      map[string]int    // an operation's next answers are 400
	foreignDocs  bool              // report documents are on another host
	extraTab     bool              // the FBA returns report has a row with an extra value
	streams      map[string]string // a report stream's document, by report type, whatever its range
	// ledger is the region's inventory ledger, a line a row, which Amazon
	// answers with whichever of its marketplaces a report asks for.
	ledger []amazonLedgerRow
	// ledgerCloses makes a ledger report hold the days that close in its
	// range, hours after UTC's midnight, not every day the range touches.
	ledgerCloses bool

	// listings are the header lines the next listings reports come with, in
	// place of the English one; the last stays. lately is the header of one
	// another of the seller's apps asked for a moment ago.
	listings []string
	lately   string
	// sells are the region's other marketplaces the seller sells in.
	sells []string

	reports  map[string]*amazonFakeReport
	listed   [][]string        // the marketplaces of each getReports
	rdts     map[string]string // each Restricted Data Token's document
	lapsed   bool              // a Restricted Data Token answers 401
	queries  []string
	calls    []string
	accessed int
}

// amazonFakeSettlement is a settlement report getReports lists.
type amazonFakeSettlement struct {
	report, settlement string
	created            time.Time
	lines              int
}

func newAmazonFake(t *testing.T) *amazonFake {
	t.Helper()
	// Whole seconds, as Amazon's times and a report's range are: an order
	// between two windows' seconds would be in neither.
	now := time.Now().UTC().Truncate(time.Second)
	f := &amazonFake{t: t, denied: map[string]bool{}, limited: map[string]int{}, failing: map[string]int{}, invalid: map[string]int{}, status: map[string]string{},
		reports: map[string]*amazonFakeReport{}, kioskPages: 1,
		orders: []amazonOrder{
			{"303-1", "SKU-1", "Amazon.de", "Berlin", now.AddDate(0, 0, -3), now.AddDate(0, 0, -1)},
			{"303-2", "SKU-2", "Amazon.co.uk", "London", now.AddDate(0, 0, -40), now.AddDate(0, 0, -40)},
			{"303-3", "SKU-3", "Amazon.fr", "Paris", now.AddDate(0, 0, -5), now.AddDate(0, 0, -5)},
			{"303-4", "SKU-4", "Non-Amazon", "Hamburg", now.AddDate(0, 0, -6), now.AddDate(0, 0, -6)},
			{"203-9", "SKU-9", "Amazon.de", "Munich", now.AddDate(-3, 0, 0), now.AddDate(-3, 0, 0)},
		},
		settled: []amazonFakeSettlement{
			{"rs-new", "S2", now.AddDate(0, 0, -2), 2},
			{"rs-dup", "S2", now.AddDate(0, 0, -3), 2},
			{"rs-old", "S1", now.AddDate(0, 0, -16), 1},
		},
		txs: []map[string]any{
			amazonFakeTransaction("tx-1", now.AddDate(0, 0, -1), amazonDE),
			amazonFakeTransaction("tx-2", now.AddDate(0, 0, -10), amazonUK),
			amazonFakeTransaction("tx-3", now.AddDate(0, 0, -200), ""),
			amazonFakeTransaction("tx-4", now.AddDate(0, 0, -2), amazonFR),
		},
		groups:    []string{"g-1", "g-2"},
		inventory: []string{"SKU-1", "SKU-2", "SKU-3"},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func amazonFakeTransaction(id string, posted time.Time, marketplace string) map[string]any {
	tx := map[string]any{"transactionId": id, "transactionType": "Shipment", "transactionStatus": "RELEASED", "description": "Order Payment",
		"postedDate": posted.Format(time.RFC3339), "totalAmount": map[string]any{"currencyAmount": 19.99, "currencyCode": "EUR"},
		"relatedIdentifiers": []any{
			map[string]any{"relatedIdentifierName": "ORDER_ID", "relatedIdentifierValue": "303-" + id},
			map[string]any{"relatedIdentifierName": "FINANCIAL_EVENT_GROUP_ID", "relatedIdentifierValue": "g-1"}},
		"items": []any{map[string]any{"description": "Widget", "totalAmount": map[string]any{"currencyAmount": 19.99, "currencyCode": "EUR"},
			"contexts": []any{map[string]any{"contextType": "ProductContext", "asin": "B0001", "sku": "SKU-1", "quantityShipped": 2,
				"fulfillmentNetwork": "AFN"}}}},
		"sellingPartnerMetadata": map[string]any{"sellingPartnerId": "A3SELLER", "accountType": "Standard"}}
	if marketplace != "" {
		tx["marketplaceDetails"] = map[string]any{"marketplaceId": marketplace, "marketplaceName": "Amazon"}
	}
	return tx
}

func (f *amazonFake) catalog() *Catalog {
	endpoints := DefaultEndpoints()
	endpoints.AmazonSeller, endpoints.AmazonLWA = f.srv.URL, f.srv.URL+"/auth/o2/token"
	return NewCatalog(endpoints, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{})
}

func (f *amazonFake) kind() *amazonSellerKind {
	f.t.Helper()
	return kindOf(f.t, f.catalog(), "amazon_seller").(*amazonSellerKind)
}

// took are the operations the fake answered since the last call.
func (f *amazonFake) took() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := f.calls
	f.calls = nil
	return calls
}

func (f *amazonFake) json(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func amazonFakeError(code, message, details string) map[string]any {
	return map[string]any{"errors": []any{map[string]any{"code": code, "message": message, "details": details}}}
}

func (f *amazonFake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	if path == "/auth/o2/token" {
		_ = r.ParseForm()
		f.accessed++
		switch {
		case f.lwaError != "":
			f.json(w, http.StatusBadRequest, map[string]any{"error": f.lwaError, "error_description": "The request has an invalid parameter"})
		case r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("client_id") != amazonTestClientID ||
			r.PostForm.Get("client_secret") != amazonTestSecret || r.PostForm.Get("refresh_token") != amazonTestToken:
			f.json(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client", "error_description": "Client authentication failed"})
		default:
			f.json(w, http.StatusOK, map[string]any{"access_token": amazonTestAccess, "token_type": "bearer", "expires_in": 3600})
		}
		return
	}
	if strings.HasPrefix(path, "/files/") {
		f.file(w, strings.TrimPrefix(path, "/files/"))
		return
	}
	op := amazonFakeOp(r)
	f.calls = append(f.calls, op)
	tokenOK := r.Header.Get("X-Amz-Access-Token") == amazonTestAccess
	if op == "getReportDocument" {
		id := strings.TrimPrefix(path, "/reports/2021-06-30/documents/")
		if rep := f.reports[strings.TrimPrefix(id, "doc-")]; rep != nil && rep.typ == amazonVATTransactions {
			tokenOK = f.rdts[r.Header.Get("X-Amz-Access-Token")] == path
		}
	}
	switch {
	case f.lapsed && f.rdts[r.Header.Get("X-Amz-Access-Token")] != "":
		f.json(w, http.StatusUnauthorized, amazonFakeError("Unauthorized", "The access token you provided has expired.", ""))
		return
	case !tokenOK || !strings.Contains(r.Header.Get("User-Agent"), "Language=Go"):
		f.json(w, http.StatusForbidden, amazonFakeError("Unauthorized", "Access to requested resource is denied.", ""))
		return
	case f.expired != "":
		f.json(w, http.StatusForbidden, amazonFakeError("Unauthorized", "Access to requested resource is denied.", f.expired))
		return
	case f.limited[op] > 0:
		f.limited[op]--
		f.json(w, http.StatusTooManyRequests, amazonFakeError("QuotaExceeded", "You exceeded your quota for the requested resource.", ""))
		return
	case f.invalid[op] > 0:
		f.invalid[op]--
		f.json(w, http.StatusBadRequest, amazonFakeError("InvalidInput", "Date range is invalid.", ""))
		return
	case f.failing[op] > 0:
		f.failing[op]--
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	reportType := r.URL.Query().Get("reportTypes")
	var create struct {
		Options             map[string]string `json:"reportOptions"`
		ReportType          string            `json:"reportType"`
		MarketplaceIDs      []string          `json:"marketplaceIds"`
		Start               string            `json:"dataStartTime"`
		End                 string            `json:"dataEndTime"`
		Query               string            `json:"query"`
		Token               string            `json:"paginationToken"`
		RestrictedResources []struct {
			Method string `json:"method"`
			Path   string `json:"path"`
		} `json:"restrictedResources"`
	}
	if r.Method == http.MethodPost {
		_ = json.NewDecoder(r.Body).Decode(&create)
		reportType = create.ReportType
	}
	if f.denied[op] || f.denied[op+":"+reportType] {
		f.json(w, http.StatusForbidden, amazonFakeError("Unauthorized", "Access to requested resource is denied.", ""))
		return
	}
	switch {
	case op == "getMarketplaceParticipations":
		markets := []any{
			amazonFakeParticipation(amazonDE, "Amazon.de", "DE", "EUR", "www.amazon.de", true),
			amazonFakeParticipation(amazonUK, "Amazon.co.uk", "GB", "GBP", "www.amazon.co.uk", true),
			amazonFakeParticipation(amazonFR, "Amazon.fr", "FR", "EUR", "www.amazon.fr", false),
			amazonFakeParticipation("ATVPDKIKX0DER", "Amazon.com", "US", "USD", "www.amazon.com", true),
		}
		for _, id := range f.sells {
			markets = append(markets, amazonFakeParticipation(id, "Amazon "+id, amazonMarketplaces[amazonEU][id], "EUR", "www.amazon."+id, true))
		}
		f.json(w, http.StatusOK, map[string]any{"payload": markets})
	case op == "getReports":
		f.listReports(w, r.URL.Query())
	case op == "createReport":
		start, _ := time.Parse(time.RFC3339, create.Start)
		end, _ := time.Parse(time.RFC3339, create.End)
		id, day, lost := "r"+strconv.Itoa(len(f.reports)+1), start.Format(time.DateOnly), ""
		if day == f.throttled {
			f.json(w, http.StatusTooManyRequests, amazonFakeError("QuotaExceeded", "You exceeded your quota for the requested resource.", ""))
			return
		}
		if next := f.lost[day]; len(next) > 0 {
			lost = next[0]
			if len(next) > 1 {
				f.lost[day] = next[1:]
			}
		}
		f.reports[id] = &amazonFakeReport{typ: create.ReportType, options: create.Options, start: start, end: end, marketplaces: create.MarketplaceIDs, lost: lost}
		f.json(w, http.StatusAccepted, map[string]any{"reportId": id})
	case op == "getReport":
		id := strings.TrimPrefix(path, "/reports/2021-06-30/reports/")
		rep := f.reports[id]
		rep.polls++
		status := "IN_PROGRESS"
		if rep.polls > 1 {
			status = cmp.Or(rep.lost, f.status[rep.typ], "DONE")
		}
		body := map[string]any{"reportId": id, "processingStatus": status}
		if status == "DONE" || status == "FATAL" {
			body["reportDocumentId"] = "doc-" + id
		}
		f.json(w, http.StatusOK, body)
	case op == "createRestrictedDataToken":
		if len(create.RestrictedResources) != 1 || create.RestrictedResources[0].Method != http.MethodGet || create.RestrictedResources[0].Path == "" {
			f.json(w, http.StatusBadRequest, amazonFakeError("InvalidInput", "restrictedResources is invalid.", ""))
			return
		}
		if f.rdts == nil {
			f.rdts = map[string]string{}
		}
		tok := "Atza|rdt-" + strconv.Itoa(len(f.rdts)+1)
		f.rdts[tok] = create.RestrictedResources[0].Path
		f.json(w, http.StatusOK, map[string]any{"restrictedDataToken": tok, "expiresIn": 3600})
	case op == "getReportDocument":
		id := strings.TrimPrefix(path, "/reports/2021-06-30/documents/")
		files := f.srv.URL
		if f.foreignDocs {
			files = strings.Replace(files, "127.0.0.1", "localhost", 1)
		}
		f.json(w, http.StatusOK, map[string]any{"reportDocumentId": id, "url": files + "/files/" + id, "compressionAlgorithm": "GZIP"})
	case op == "listTransactions":
		f.transactions(w, r.URL.Query())
	case op == "listFinancialEventGroups":
		var list []any
		started := time.Now().AddDate(0, 0, -14).UTC().Truncate(time.Second)
		after, _ := time.Parse(time.RFC3339, r.URL.Query().Get("FinancialEventGroupStartedAfter"))
		before, _ := time.Parse(time.RFC3339, r.URL.Query().Get("FinancialEventGroupStartedBefore"))
		if after.Before(time.Now().AddDate(-2, 0, 0)) {
			f.t.Errorf("payouts asked for from %s, over two years back: Amazon answers nothing", after)
		}
		for _, id := range f.groups {
			if started.Before(after) || (!before.IsZero() && !started.Before(before)) {
				continue
			}
			list = append(list, map[string]any{"FinancialEventGroupId": id, "ProcessingStatus": "Closed", "FundTransferStatus": "Succeeded",
				"OriginalTotal": map[string]any{"CurrencyCode": "EUR", "CurrencyAmount": 100.5}, "TraceId": "TRACE-" + id,
				"FinancialEventGroupStart": started.Format(time.RFC3339)})
		}
		f.json(w, http.StatusOK, map[string]any{"payload": map[string]any{"FinancialEventGroupList": list}})
	case op == "getInventorySummaries":
		f.inventorySummaries(w, r.URL.Query())
	case op == "searchCatalogItems":
		var items []any
		for _, asin := range strings.Split(r.URL.Query().Get("identifiers"), ",") {
			if asin == "" || asin == "B000MISSING" {
				continue
			}
			mp := r.URL.Query().Get("marketplaceIds")
			items = append(items, map[string]any{"asin": asin,
				"summaries":     []any{map[string]any{"marketplaceId": mp, "itemName": "Item " + asin, "brand": "Acme"}},
				"relationships": []any{map[string]any{"marketplaceId": mp, "relationships": []any{map[string]any{"parentAsins": []any{"P1"}}}}}})
		}
		f.json(w, http.StatusOK, map[string]any{"items": items})
	case op == "getQueries":
		f.json(w, http.StatusOK, map[string]any{"queries": []any{}})
	case op == "createQuery":
		for marketplace, end := range f.kioskLost {
			if end == "REFUSED" && strings.Contains(create.Query, marketplace) {
				f.json(w, http.StatusBadRequest, amazonFakeError("InvalidInput", "Requested marketplace(s) are not supported", ""))
				return
			}
		}
		f.queries = append(f.queries, create.Query+" token="+create.Token)
		f.json(w, http.StatusAccepted, map[string]any{"queryId": "q" + strconv.Itoa(len(f.queries))})
	case op == "getQuery":
		n, _ := strconv.Atoi(strings.TrimPrefix(path, "/dataKiosk/2023-11-15/queries/q"))
		end := f.kioskEnd
		for marketplace, lost := range f.kioskLost {
			if strings.Contains(f.queries[n-1], marketplace) {
				end = lost
			}
		}
		body := map[string]any{"processingStatus": cmpString(end, "DONE")}
		switch {
		case end == "FATAL":
			body["errorDocumentId"] = "ke" + strconv.Itoa(n)
		case end != "":
		case !f.kioskEmpty:
			body["dataDocumentId"] = "kd" + strconv.Itoa(n)
		}
		_, token, _ := strings.Cut(f.queries[n-1], " token=k")
		if page, _ := strconv.Atoi(token); page+1 < f.kioskPages {
			body["pagination"] = map[string]any{"nextToken": "k" + strconv.Itoa(page+1)}
		}
		f.json(w, http.StatusOK, body)
	case op == "getDocument":
		id := strings.TrimPrefix(path, "/dataKiosk/2023-11-15/documents/")
		f.json(w, http.StatusOK, map[string]any{"documentId": id, "documentUrl": f.srv.URL + "/files/" + id})
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	}
}

func cmpString(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func amazonFakeOp(r *http.Request) string {
	p := r.URL.Path
	switch {
	case p == "/sellers/v1/marketplaceParticipations":
		return "getMarketplaceParticipations"
	case p == "/reports/2021-06-30/reports" && r.Method == http.MethodGet:
		return "getReports"
	case p == "/reports/2021-06-30/reports":
		return "createReport"
	case strings.HasPrefix(p, "/reports/2021-06-30/reports/"):
		return "getReport"
	case strings.HasPrefix(p, "/reports/2021-06-30/documents/"):
		return "getReportDocument"
	case p == "/tokens/2021-03-01/restrictedDataToken":
		return "createRestrictedDataToken"
	case p == "/finances/2024-06-19/transactions":
		return "listTransactions"
	case p == "/finances/v0/financialEventGroups":
		return "listFinancialEventGroups"
	case p == "/fba/inventory/v1/summaries":
		return "getInventorySummaries"
	case p == "/catalog/2022-04-01/items":
		return "searchCatalogItems"
	case p == "/dataKiosk/2023-11-15/queries" && r.Method == http.MethodGet:
		return "getQueries"
	case p == "/dataKiosk/2023-11-15/queries":
		return "createQuery"
	case strings.HasPrefix(p, "/dataKiosk/2023-11-15/queries/"):
		return "getQuery"
	case strings.HasPrefix(p, "/dataKiosk/2023-11-15/documents/"):
		return "getDocument"
	}
	return p
}

func amazonFakeParticipation(id, name, country, currency, domain string, participating bool) map[string]any {
	return map[string]any{"marketplace": map[string]any{"id": id, "name": name, "countryCode": country, "defaultCurrencyCode": currency,
		"defaultLanguageCode": "en_GB", "domainName": domain}, "participation": map[string]any{"isParticipating": participating,
		"hasSuspendedListings": false}, "storeName": "Acme Store"}
}

func (f *amazonFake) listReports(w http.ResponseWriter, q url.Values) {
	if ids := strings.Split(q.Get("marketplaceIds"), ","); len(ids) > 10 {
		f.json(w, http.StatusBadRequest, amazonFakeError("InvalidInput", "marketplaceIds holds more than 10 items.", ""))
		return
	} else if q.Get("nextToken") == "" {
		f.listed = append(f.listed, ids)
	}
	if q.Get("nextToken") == "" && q.Get("reportTypes") == amazonSettlements {
		since, _ := time.Parse(time.RFC3339, q.Get("createdSince"))
		f.settledSince = since
		var list []any
		for i, s := range f.settled {
			if !s.created.Before(since) && i < 2 {
				list = append(list, map[string]any{"reportId": s.report, "reportDocumentId": "doc-" + s.report, "processingStatus": "DONE",
					"createdTime": s.created.Format(time.RFC3339)})
			}
		}
		body := map[string]any{"reports": list}
		if len(f.settled) > 2 {
			body["nextToken"] = "more-settlements"
		}
		f.json(w, http.StatusOK, body)
		return
	}
	if q.Get("nextToken") == "more-settlements" {
		if len(q) != 1 {
			f.t.Errorf("getReports sent its next token with other parameters: %v", q)
		}
		var list []any
		for _, s := range f.settled[2:] {
			if s.created.Before(f.settledSince) {
				continue
			}
			list = append(list, map[string]any{"reportId": s.report, "reportDocumentId": "doc-" + s.report, "processingStatus": "DONE",
				"createdTime": s.created.Format(time.RFC3339)})
		}
		f.json(w, http.StatusOK, map[string]any{"reports": list})
		return
	}
	list := []any{}
	if f.lately != "" && q.Get("reportTypes") == amazonListings {
		list = append(list, map[string]any{"reportId": "lately", "reportDocumentId": "doc-lately", "processingStatus": "DONE",
			"createdTime": time.Now().UTC().Format(time.RFC3339)})
	}
	f.json(w, http.StatusOK, map[string]any{"reports": list})
}

func (f *amazonFake) transactions(w http.ResponseWriter, q url.Values) {
	after, _ := time.Parse(time.RFC3339, q.Get("postedAfter"))
	before, _ := time.Parse(time.RFC3339, q.Get("postedBefore"))
	if after.Before(time.Now().AddDate(-2, 0, 0).Add(f.txMargin)) {
		f.json(w, http.StatusBadRequest, amazonFakeError("InvalidInput", "Start date cannot be before 2 years from now", ""))
		return
	}
	if before.Sub(after) > 180*24*time.Hour {
		f.json(w, http.StatusOK, map[string]any{"payload": map[string]any{"transactions": []any{}}}) // as Amazon: empty, no error
		return
	}
	if q.Get("marketplaceId") != "" {
		f.t.Errorf("listTransactions was sent a marketplace")
	}
	var in []any
	for _, tx := range f.txs {
		posted, _ := time.Parse(time.RFC3339, tx["postedDate"].(string))
		if !posted.Before(after) && posted.Before(before) {
			in = append(in, tx)
		}
	}
	page, _ := strconv.Atoi(q.Get("nextToken"))
	switch {
	case f.emptyPage && q.Get("nextToken") == "":
		f.json(w, http.StatusOK, map[string]any{"payload": map[string]any{"transactions": []any{}, "nextToken": "0"}})
		return
	case f.emptyPage:
		page = 0
	}
	from := page * 2
	body := map[string]any{"transactions": in[min(from, len(in)):min(from+2, len(in))]}
	if from+2 < len(in) {
		body["nextToken"] = strconv.Itoa(page + 1)
	}
	f.json(w, http.StatusOK, map[string]any{"payload": body})
}

func (f *amazonFake) inventorySummaries(w http.ResponseWriter, q url.Values) {
	if q.Get("granularityId") != q.Get("marketplaceIds") || q.Get("details") != "true" {
		f.t.Errorf("inventory asked %v", q)
	}
	page, _ := strconv.Atoi(q.Get("nextToken"))
	var list []any
	for i, sku := range f.inventory {
		if i/2 == page {
			list = append(list, map[string]any{"sellerSku": sku, "asin": "B000" + sku, "fnSku": "X00" + sku, "totalQuantity": 7,
				"inventoryDetails": map[string]any{"fulfillableQuantity": 5, "reservedQuantity": map[string]any{"totalReservedQuantity": 2}}})
		}
	}
	body := map[string]any{"payload": map[string]any{"inventorySummaries": list}}
	if (page+1)*2 < len(f.inventory) {
		body["pagination"] = map[string]any{"nextToken": strconv.Itoa(page + 1)}
	}
	f.json(w, http.StatusOK, body)
}

// file serves a document: a report's flat file, gzipped, or a Data Kiosk
// query's JSON Lines.
func (f *amazonFake) file(w http.ResponseWriter, id string) {
	if strings.HasPrefix(id, "ke") {
		_, _ = io.WriteString(w, `{"errorDetails":"The query exceeded its memory"}`)
		return
	}
	if strings.HasPrefix(id, "kd") {
		day := time.Now().UTC().AddDate(0, 0, -3).Format(time.DateOnly)
		query := f.queries[0]
		if n, err := strconv.Atoi(strings.TrimPrefix(id, "kd")); err == nil {
			query = f.queries[n-1]
		}
		marketplace := amazonDE
		if strings.Contains(query, amazonUK) {
			marketplace = amazonUK
		}
		group := `"groupByKey":{"marketplaceId":"` + marketplace + `"}`
		if strings.Contains(query, "asin parentAsin") {
			group = `"groupByKey":{"marketplaceId":"` + marketplace + `","asin":"B0001-` + id + `","parentAsin":"P1","brand":"Acme"}`
			if f.kioskNoASIN {
				group = `"groupByKey":{"marketplaceId":"` + marketplace + `","asin":null,"brand":"Acme"},"metrics":{"sales":{"unitsOrdered":{"value":1}}}},{` + group
			}
		}
		_, _ = fmt.Fprintf(w, `{"startDate":%q,"endDate":%q,"metrics":[{%s,"metrics":{"sales":{"orderedProductSales":{"amount":{"amount":120.5,"currencyCode":"EUR"}},`+
			`"unitsOrdered":{"value":3},"ordersShippedWithRevenue":{"unitsWithValue":{"units":2,"value":{"amount":80,"currencyCode":"EUR"}}}},`+
			`"traffic":{"sessions":{"value":40},"conversationRatePct":{"value":7.5}},"returns":{"returnedUnits":null}}}]}`+"\n", day, day, group)
		return
	}
	rep := f.reports[strings.TrimPrefix(id, "doc-")]
	var text string
	switch {
	case rep != nil && cmp.Or(rep.lost, f.status[rep.typ]) == "FATAL":
		text = `{"errorDetails":"Report processing failed"}`
	case rep != nil:
		text = f.reportText(rep)
	case id == "doc-lately":
		text = f.lately + "\nWidget\tSKU-1\t19.99\tB0001\n"
	case strings.HasPrefix(id, "doc-rs-"):
		for _, s := range f.settled {
			if "doc-"+s.report == id {
				text = "settlement-id\tsettlement-start-date\ttotal-amount\tcurrency\ttransaction-type\torder-id\tamount\tposted-date\tposted-date-time\n" +
					s.settlement + "\t2026-11-01 00:00:00 UTC\t95,00\tEUR\t\t\t\t\t\n"
				for i := range s.lines {
					text += fmt.Sprintf("%s\t\t\t\tOrder\t303-%d\t%d,50\t2026-11-02\t2026-11-02 10:00:00 UTC\n", s.settlement, i, i)
				}
			}
		}
	default:
		f.t.Errorf("unexpected document %s", id)
	}
	encoded := []byte(text)
	if f.charset != "" {
		encoded, _ = charmap.Windows1252.NewEncoder().Bytes(encoded)
		w.Header().Set("Content-Type", "text/plain; charset="+f.charset)
	}
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	_, _ = z.Write(encoded)
	_ = z.Close()
	out := buf.Bytes()
	if f.truncate {
		out = out[:len(out)-8]
	}
	_, _ = w.Write(out)
}

// reportText is a requested report's flat file: a header and the rows of
// its range.
func (f *amazonFake) reportText(rep *amazonFakeReport) string {
	in := func(t time.Time) bool { return !t.Before(rep.start) && !t.After(rep.end) }
	var b strings.Builder
	switch rep.typ {
	case amazonOrdersByDate, amazonOrdersByUpdate:
		b.WriteString("\ufeffamazon-order-id\tmerchant-order-id\tpurchase-date\tlast-updated-date\torder-status\tsales-channel\t" +
			"product-name\tsku\tquantity\titem-price\tship-city\tship-state\tship-postal-code\tship-country\r\n")
		for _, o := range f.orders {
			at := o.bought
			if rep.typ == amazonOrdersByUpdate {
				at = o.updated
			}
			if in(at) && o.bought.After(time.Now().Add(-amazonArchiveAge)) {
				fmt.Fprintf(&b, "%s\t\t%s\t%s\tShipped\t%s\tCafé Widget\t%s\t1\t19.99\t%s\tBE\t10115\tDE\r\n",
					o.id, o.bought.Format(time.RFC3339), o.updated.Format(time.RFC3339), o.channel, o.sku, o.city)
			}
		}
	case amazonOrdersArchived:
		b.WriteString("amazon-order-id\tpurchase-date\tsales-channel\turl\tship-country\tsku\n")
		for _, o := range f.orders {
			if in(o.bought) && !o.bought.After(time.Now().Add(-amazonArchiveAge)) {
				fmt.Fprintf(&b, "%s\t%s\t%s\t\tDE\t%s\n", o.id, o.bought.Format(time.RFC3339), o.channel, o.sku)
			}
		}
	case amazonFBAReturns:
		b.WriteString("return-date\torder-id\tsku\tasin\tquantity\tlicense-plate-number\tcustomer-comments\n")
		day := time.Now().UTC().AddDate(0, 0, -4)
		if in(day) {
			fmt.Fprintf(&b, "%s\t303-1\tSKU-1\tB0001\t1\tLPN1\tToo small\n", day.Format(time.RFC3339))
			if f.extraTab {
				b.WriteString("x\ty\tz\tw\t1\t2\t3\t4\n")
			}
		}
	case amazonMerchantReturns:
		b.WriteString("Order ID\tAmazon RMA ID\tOrder Item ID\tA-to-Z Claim\tReturn quantity\n")
		if in(time.Now().UTC().AddDate(0, 0, -4)) {
			b.WriteString("303-2\tRMA1\ti2\tN\t1\n")
		}
	default:
		if text, ok := f.streams[rep.typ]; ok {
			b.WriteString(text)
		} else if rep.typ == amazonLedger {
			// A range in UTC also holds the day before and after it, which
			// the marketplace's own midnight puts there.
			b.WriteString(amazonLedgerFile(slices.DeleteFunc(slices.Clone(f.ledger), func(row amazonLedgerRow) bool {
				day, _ := amazonLedgerDay(row.date)
				if f.ledgerCloses {
					return !in(day.AddDate(0, 0, 1))
				}
				return !in(day) && !in(day.AddDate(0, 0, 1)) && !in(day.AddDate(0, 0, -1))
			})))
		}
	case amazonListings:
		header := "item-name\tseller-sku\tprice\tasin1"
		if len(f.listings) > 0 {
			header = f.listings[0]
			if len(f.listings) > 1 {
				f.listings = f.listings[1:]
			}
		}
		b.WriteString(header + "\n")
		b.WriteString("Café Widget\tSKU-1\t19.99\tB0001\nGadget\tSKU-2\t5.00\tB0002\nMissing\tSKU-3\t1.00\tB000MISSING\n")
	}
	return b.String()
}

func amazonTestSettings(t *testing.T, extra string) json.RawMessage {
	t.Helper()
	return json.RawMessage(`{"region":"eu","client_id":"` + amazonTestClientID + `"` + extra + `}`)
}

func amazonTestSource(k *amazonSellerKind, t *testing.T, extra string) Source {
	t.Helper()
	src := Source{Settings: amazonTestSettings(t, extra), Secret: AmazonSellerSecret(amazonTestSecret, amazonTestToken)}
	settings, err := k.Prepare(src)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	src.Settings = settings
	return src
}

func TestAmazonSellerPrepare(t *testing.T) {
	k := newAmazonSellerKind("http://unused", "http://unused", http.DefaultClient)
	secret := AmazonSellerSecret(amazonTestSecret, amazonTestToken)
	prepare := func(settings, secret string) (AmazonSellerSettings, error) {
		raw, err := k.Prepare(Source{Settings: json.RawMessage(settings), Secret: secret})
		var s AmazonSellerSettings
		if err == nil {
			_ = json.Unmarshal(raw, &s)
		}
		return s, err
	}
	t.Run("defaults the history start to two years back and sorts the marketplaces", func(t *testing.T) {
		s, err := prepare(`{"region":" EU ","client_id":" `+amazonTestClientID+` ","marketplace_ids":["a1f83g8c2aro7p"," A1PA6795UKMFR9","A1F83G8C2ARO7P"]}`, secret)
		want := time.Now().UTC().AddDate(-2, 0, 0).Format(time.DateOnly)
		if err != nil || s.Region != "eu" || s.ClientID != amazonTestClientID || s.HistoryStart != want ||
			!slices.Equal(s.MarketplaceIDs, []string{amazonUK, amazonDE}) {
			t.Fatalf("settings = %+v, %v", s, err)
		}
	})
	t.Run("keeps a chosen history start", func(t *testing.T) {
		if s, err := prepare(`{"region":"na","client_id":"`+amazonTestClientID+`","history_start":"2022-06-01"}`, secret); err != nil || s.HistoryStart != "2022-06-01" {
			t.Fatalf("settings = %+v, %v", s, err)
		}
	})
	future := time.Now().UTC().AddDate(0, 0, 2).Format(time.DateOnly)
	for _, c := range []struct{ name, settings, secret, want string }{
		{"unknown region", `{"region":"us","client_id":"` + amazonTestClientID + `"}`, secret, "choose the region"},
		{"no region", `{"client_id":"` + amazonTestClientID + `"}`, secret, "choose the region"},
		{"the app's id", `{"region":"eu","client_id":"amzn1.sp.solution.abc"}`, secret, "that is the app's ID"},
		{"the seller app's id", `{"region":"eu","client_id":"amzn1.sellerapps.app.abc"}`, secret, "that is the app's ID"},
		{"no client id", `{"region":"eu","client_id":""}`, secret, "LWA client identifier"},
		{"bare prefix", `{"region":"eu","client_id":"amzn1.application-oa2-client."}`, secret, "LWA client identifier"},
		{"another region's marketplace", `{"region":"eu","client_id":"` + amazonTestClientID + `","marketplace_ids":["ATVPDKIKX0DER"]}`, secret, "not a marketplace of the eu region"},
		{"history not a date", `{"region":"eu","client_id":"` + amazonTestClientID + `","history_start":"01/06/2022"}`, secret, "YYYY-MM-DD"},
		{"history in the future", `{"region":"eu","client_id":"` + amazonTestClientID + `","history_start":"` + future + `"}`, secret, "future"},
		{"history too old", `{"region":"eu","client_id":"` + amazonTestClientID + `","history_start":"2014-12-31"}`, secret, "before 2015-01-01"},
		{"unknown setting", `{"region":"eu","client_id":"` + amazonTestClientID + `","seller_id":"x"}`, secret, "takes only"},
		{"no secret", `{"region":"eu","client_id":"` + amazonTestClientID + `"}`, "", "client secret and the refresh token"},
		{"secret alone", `{"region":"eu","client_id":"` + amazonTestClientID + `"}`, AmazonSellerSecret(amazonTestSecret, ""), "together"},
		{"token alone", `{"region":"eu","client_id":"` + amazonTestClientID + `"}`, AmazonSellerSecret("", amazonTestToken), "together"},
		{"not a client secret", `{"region":"eu","client_id":"` + amazonTestClientID + `"}`, AmazonSellerSecret("sk_live_x", amazonTestToken), "amzn1.oa2-cs.v1."},
		{"not a refresh token", `{"region":"eu","client_id":"` + amazonTestClientID + `"}`, AmazonSellerSecret(amazonTestSecret, amazonTestAccess), "Atzr|"},
		{"secret with other fields", `{"region":"eu","client_id":"` + amazonTestClientID + `"}`, `{"client_secret":"a","refresh_token":"b","x":1}`, "client secret and the refresh token"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := prepare(c.settings, c.secret)
			var bad *InvalidError
			if !errors.As(err, &bad) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want an InvalidError with %q", err, c.want)
			}
			for _, credential := range []string{amazonTestSecret, amazonTestToken} {
				if strings.Contains(err.Error(), credential) {
					t.Fatal("the error holds the credential")
				}
			}
		})
	}
}

func TestAmazonSellerHintAndTarget(t *testing.T) {
	k := newAmazonSellerKind("", "", http.DefaultClient)
	if got := k.Hint(AmazonSellerSecret(amazonTestSecret, amazonTestToken)); got != "Atzr|…wxyz" {
		t.Fatalf("hint = %q", got)
	}
	if got := k.Hint("not json"); got != "…" {
		t.Fatalf("hint of nothing = %q", got)
	}
	if AmazonSellerSecret(" ", "") != "" {
		t.Fatal("both blank should keep the stored credential")
	}
	target, err := k.Target(json.RawMessage(`{"region":"eu","client_id":"c1","history_start":"2024-01-01"}`))
	other, _ := k.Target(json.RawMessage(`{"region":"na","client_id":"c1","history_start":"2024-01-01"}`))
	if err != nil || target != "eu|c1" || other == target {
		t.Fatalf("target = %q, %q, %v", target, other, err)
	}
	if _, err := k.Target(json.RawMessage(`{"region":"xx"}`)); err == nil {
		t.Fatal("a target without a region")
	}
}

func TestAmazonSellerDiscover(t *testing.T) {
	amazonNoPace(t)
	ctx := Interactive(context.Background())
	t.Run("lists every table with keys, windows and previews", func(t *testing.T) {
		f := newAmazonFake(t)
		k := f.kind()
		d, err := k.Discover(ctx, amazonTestSource(k, t, ""))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"marketplaces", "order_items", "transactions", "financial_event_groups", "settlement_lines", "fba_inventory", "listings",
			"catalog_items", "fba_returns", "merchant_returns", "sales_traffic_daily", "sales_traffic_asin_daily"}
		if !slices.Equal(tableNames(d), want) || len(d.Unavailable) != 0 {
			t.Fatalf("tables = %v, unavailable = %v", tableNames(d), d.Unavailable)
		}
		orders := findTable(t, d, "order_items")
		if !slices.Equal(orders.PrimaryKey, []string{"amazon_order_id", "sku", "line"}) || !orders.Windowed ||
			len(orders.ForeignKeys) != 1 || orders.ForeignKeys[0].ReferencedTable != "marketplaces" {
			t.Fatalf("order_items = %+v", orders)
		}
		if findTable(t, d, "listings").Windowed || !findTable(t, d, "settlement_lines").Windowed {
			t.Fatal("windowed tables are wrong")
		}
		markets := findTable(t, d, "marketplaces").Preview
		if len(markets) != 2 || !strings.Contains(string(markets[0]), amazonUK) || !strings.Contains(string(markets[1]), amazonDE) {
			t.Fatalf("marketplaces = %s (only those of the region the seller sells in)", markets)
		}
		if p := findTable(t, d, "transactions").Preview; len(p) != 2 || !strings.Contains(string(p[0]), `"order_id":"303-tx-1"`) {
			t.Fatalf("transactions preview = %s", p)
		}
		if len(findTable(t, d, "fba_inventory").Preview) != 2 || len(findTable(t, d, "financial_event_groups").Preview) != 2 ||
			len(findTable(t, d, "order_items").Preview) != 0 {
			t.Fatal("previews are wrong")
		}
		if len(d.Warnings) != 0 {
			t.Fatalf("warnings for two years of history: %v", d.Warnings)
		}
	})
	t.Run("a role the app lacks makes its tables unavailable, saying which", func(t *testing.T) {
		f := newAmazonFake(t)
		f.denied["listTransactions"], f.denied["listFinancialEventGroups"], f.denied["getQueries"] = true, true, true
		f.denied["getReports:"+amazonSettlements], f.denied["getReports:"+amazonOrdersByDate] = true, true
		k := f.kind()
		d, err := k.Discover(ctx, amazonTestSource(k, t, ""))
		if err != nil {
			t.Fatal(err)
		}
		reasons := map[string]string{}
		for _, u := range d.Unavailable {
			reasons[u.Name] = u.Reason
		}
		finance := "the app lacks the Finance and Accounting role: add it to the app in Seller Central, authorize the app again and enter the new refresh token"
		if len(reasons) != 6 || reasons["transactions"] != finance || reasons["settlement_lines"] != finance ||
			reasons["order_items"] != "the app has none of the roles Inventory and Order Tracking, Amazon Fulfillment or Pricing: "+
				"add one to the app in Seller Central, authorize the app again and enter the new refresh token" ||
			!strings.Contains(reasons["sales_traffic_asin_daily"], "Brand Analytics") {
			t.Fatalf("unavailable = %v", reasons)
		}
		if fks := findTable(t, d, "fba_inventory").ForeignKeys; len(fks) != 1 {
			t.Fatalf("fba_inventory keys = %v", fks)
		}
	})
	t.Run("warns of history Amazon doesn't serve and a first read longer than an attempt", func(t *testing.T) {
		f := newAmazonFake(t)
		k := f.kind()
		d, err := k.Discover(ctx, amazonTestSource(k, t, `,"history_start":"2020-01-01"`))
		if err != nil || len(d.Warnings) != 2 || !strings.Contains(d.Warnings[0], "last 2 years") ||
			!strings.Contains(d.Warnings[1], "foundry.sync.timeout") {
			t.Fatalf("warnings = %v, %v", d.Warnings, err)
		}
	})
	t.Run("a sync's discovery keeps its probes an hour and shows no samples", func(t *testing.T) {
		f := newAmazonFake(t)
		k := f.kind()
		src := amazonTestSource(k, t, "")
		src.ForSync = true
		for range 2 {
			d, err := k.Discover(context.Background(), src)
			if err != nil || len(d.Tables) != 12 || len(findTable(t, d, "marketplaces").Preview) != 0 || d.Warnings != nil {
				t.Fatalf("discovery = %+v, %v", d, err)
			}
		}
		if calls := f.took(); len(calls) != 11 || f.accessed != 1 {
			t.Fatalf("calls = %v, token exchanges = %d", calls, f.accessed)
		}
	})
	t.Run("refuses a marketplace the seller doesn't sell in", func(t *testing.T) {
		f := newAmazonFake(t)
		k := f.kind()
		_, err := k.Discover(ctx, amazonTestSource(k, t, `,"marketplace_ids":["`+amazonFR+`"]`))
		var refusal *RefusedError
		if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "doesn't sell in marketplace "+amazonFR+" (FR)") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("refuses a seller who sells in none of the region's marketplaces", func(t *testing.T) {
		f := newAmazonFake(t)
		k := f.kind()
		src := amazonTestSource(k, t, "")
		src.Settings = json.RawMessage(strings.Replace(string(src.Settings), `"eu"`, `"fe"`, 1))
		_, err := k.Discover(ctx, src)
		if err == nil || !strings.Contains(err.Error(), "sells in no marketplace of the fe region") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a refused participations call names the causes, not a bad credential", func(t *testing.T) {
		f := newAmazonFake(t)
		f.denied["getMarketplaceParticipations"] = true
		k := f.kind()
		_, err := k.Discover(ctx, amazonTestSource(k, t, ""))
		var auth *AuthError
		if err == nil || errors.As(err, &auth) || !strings.Contains(err.Error(), "Product Listing or Selling Partner Insights") {
			t.Fatalf("err = %v", err)
		}
	})
	for _, c := range []struct{ name, lwa, expired, want string }{
		{"a revoked refresh token", "invalid_grant", "", "rejected the refresh token"},
		{"a wrong client secret", "invalid_client", "", "every 180 days"},
		{"an expired client secret", "", "The LWA secret token you provided has expired.", "every 180 days"},
	} {
		t.Run(c.name+" is a rejected credential", func(t *testing.T) {
			f := newAmazonFake(t)
			f.lwaError, f.expired = c.lwa, c.expired
			k := f.kind()
			_, err := k.Discover(ctx, amazonTestSource(k, t, ""))
			var auth *AuthError
			if !errors.As(err, &auth) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v", err)
			}
			for _, credential := range []string{amazonTestSecret, amazonTestToken, amazonTestAccess} {
				if strings.Contains(err.Error(), credential) {
					t.Fatal("the error holds a credential")
				}
			}
		})
	}
	t.Run("another failure of a probe refuses, so the sync is retried, not paused", func(t *testing.T) {
		f := newAmazonFake(t)
		f.failing["getQueries"] = maxRetries + 1
		k := f.kind()
		_, err := k.Discover(ctx, amazonTestSource(k, t, ""))
		if err == nil || !strings.Contains(err.Error(), "getQueries failed (HTTP 503)") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAmazonSellerFirstReadWarning(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	all := map[string]bool{}
	for _, t := range amazonTables {
		all[t.name] = true
	}
	read := func(start time.Time, marketplaces int, s AmazonSellerSettings) *amazonRead {
		return &amazonRead{settings: s, marketplaces: make([]amazonMarketplace, marketplaces), historyStart: start}
	}
	if w := amazonFirstReadWarning(read(now.AddDate(-1, 0, 0), 2, AmazonSellerSettings{}), now, all); w != "" {
		t.Fatalf("a year warned: %s", w)
	}
	old := time.Date(2022, 6, 1, 0, 0, 0, 0, time.UTC)
	w := amazonFirstReadWarning(read(old, 6, AmazonSellerSettings{}), now, all)
	if !strings.Contains(w, "about 194 reports") || !strings.Contains(w, "3.1 hours") {
		t.Fatalf("warning = %q", w)
	}
	// Every optional table chosen: 10 dated streams of 3 months and 3
	// snapshots more; the breakdowns ask for no report.
	w = amazonFirstReadWarning(read(old, 6, AmazonSellerSettings{ExtraTables: amazonOptional()}), now, all)
	if !strings.Contains(w, "about 227 reports") {
		t.Fatalf("warning with every stream = %q", w)
	}
	w = amazonFirstReadWarning(read(old, 6, AmazonSellerSettings{ExtraTables: []string{"storage_fees"}, ReportMonths: 18}), now, all)
	if !strings.Contains(w, "about 212 reports") {
		t.Fatalf("warning with 18 months of storage fees = %q", w)
	}
	if w := amazonFirstReadWarning(read(old, 6, AmazonSellerSettings{}), now, map[string]bool{"transactions": true}); w != "" {
		t.Fatalf("an app that reads no report warned: %s", w)
	}
}

// amazonSync reads one table in full with the fake.
func amazonSync(t *testing.T, f *amazonFake, extra, table string) ([]map[string]any, error) {
	t.Helper()
	k := f.kind()
	sink := &rowSink{}
	_, err := k.Sync(context.Background(), amazonTestSource(k, t, extra), Table{Name: table}, sink)
	return sink.rows, err
}

func amazonColumnOf(rows []map[string]any, column string) []string {
	var out []string
	for _, row := range rows {
		out = append(out, fmt.Sprint(row[column]))
	}
	return out
}

func TestAmazonSellerSync(t *testing.T) {
	amazonNoPace(t)
	t.Run("marketplaces", func(t *testing.T) {
		rows, err := amazonSync(t, newAmazonFake(t), "", "marketplaces")
		if err != nil || len(rows) != 2 || rows[0]["marketplace_id"] != amazonUK || rows[0]["default_currency"] != "GBP" || rows[0]["store_name"] != "Acme Store" {
			t.Fatalf("rows = %v, %v", rows, err)
		}
	})
	t.Run("order items: 30-day windows, the archive for older ones, no buyer's city or postal code", func(t *testing.T) {
		f := newAmazonFake(t)
		start := time.Now().UTC().AddDate(-3, 0, -10).Format(time.DateOnly)
		rows, err := amazonSync(t, f, `,"history_start":"`+start+`"`, "order_items")
		if err != nil {
			t.Fatal(err)
		}
		if got := amazonColumnOf(rows, "amazon_order_id"); !slices.Equal(got, []string{"203-9", "303-2", "303-1", "303-4"}) {
			t.Fatalf("orders = %v (FR isn't read; non-Amazon channels stay)", got)
		}
		recent := rows[2]
		if recent["marketplace_id"] != amazonDE || recent["ship_state"] != "BE" || recent["product_name"] != "Café Widget" || recent["merchant_order_id"] != nil {
			t.Fatalf("row = %v", recent)
		}
		for _, row := range rows {
			if _, ok := row["ship_city"]; ok {
				t.Fatalf("a row keeps the city: %v", row)
			}
			if _, ok := row["ship_postal_code"]; ok {
				t.Fatalf("a row keeps the postal code: %v", row)
			}
		}
		if rows[3]["marketplace_id"] != nil || rows[1]["marketplace_id"] != amazonUK || rows[0]["marketplace_id"] != amazonDE {
			t.Fatalf("marketplaces = %v", amazonColumnOf(rows, "marketplace_id"))
		}
		var archived, general int
		for _, rep := range f.reports {
			switch rep.typ {
			case amazonOrdersArchived:
				archived++
			case amazonOrdersByDate:
				general++
			}
			if rep.end.Sub(rep.start) > 30*24*time.Hour || !slices.Equal(rep.marketplaces, []string{amazonUK, amazonDE}) {
				t.Fatalf("report %+v", rep)
			}
		}
		if archived < 13 || general < 24 || archived+general != len(f.reports) {
			t.Fatalf("archived %d, general %d", archived, general)
		}
	})
	t.Run("order items: an order's lines are keyed by SKU and their place among its lines of that SKU", func(t *testing.T) {
		f := newAmazonFake(t)
		at := time.Now().UTC().AddDate(0, 0, -2)
		f.orders = []amazonOrder{
			{"303-7", "SKU-A", "Amazon.de", "Bonn", at, at},
			{"303-7", "SKU-B", "Amazon.de", "Bonn", at, at},
			{"303-7", "SKU-A", "Amazon.de", "Bonn", at, at},
			{"303-8", "SKU-A", "Amazon.de", "Bonn", at, at},
		}
		rows, err := amazonSync(t, f, "", "order_items")
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, row := range rows {
			keys = append(keys, fmt.Sprint(row["amazon_order_id"], "/", row["sku"], "/", row["line"]))
		}
		if !slices.Equal(keys, []string{"303-7/SKU-A/1", "303-7/SKU-B/1", "303-7/SKU-A/2", "303-8/SKU-A/1"}) {
			t.Fatalf("keys = %v; every line keeps a key of its own", keys)
		}
	})
	t.Run("a report Amazon cancels is logged; one that failed twice refuses", func(t *testing.T) {
		f := newAmazonFake(t)
		f.status[amazonOrdersByDate] = "CANCELLED"
		var logs bytes.Buffer
		k, sink := f.kind(), &rowSink{}
		ctx := log.Into(context.Background(), slog.New(slog.NewTextHandler(&logs, nil)))
		if _, err := k.Sync(ctx, amazonTestSource(k, t, ""), Table{Name: "order_items"}, sink); err != nil || len(sink.rows) != 0 {
			t.Fatalf("rows = %v, %v", sink.rows, err)
		}
		if want := "no report, so its period stays unread\" report=\"" + amazonOrdersByDate + " from "; !strings.Contains(logs.String(), want) {
			t.Fatalf("logs = %s", logs.String())
		}
		f.status[amazonOrdersByDate] = "FATAL"
		// A recent start asks for no archived orders, which would be read.
		_, err := amazonSync(t, f, `,"history_start":"`+coveredAgo(40)+`"`, "order_items")
		var refusal *RefusedError
		if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "could not build the report "+amazonOrdersByDate+" from") ||
			!strings.Contains(refusal.Message, "(Report processing failed)") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a role lost since the probe fails the table", func(t *testing.T) {
		f := newAmazonFake(t)
		f.denied["createReport:"+amazonFBAReturns] = true
		_, err := amazonSync(t, f, "", "fba_returns")
		if err == nil || !strings.Contains(err.Error(), "none of the roles Amazon Fulfillment or Pricing") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a truncated or malformed document fails the read", func(t *testing.T) {
		f := newAmazonFake(t)
		f.truncate = true
		if _, err := amazonSync(t, f, "", "listings"); err == nil || !strings.Contains(err.Error(), "to its end") {
			t.Fatalf("err = %v", err)
		}
		f = newAmazonFake(t)
		f.extraTab = true
		if _, err := amazonSync(t, f, "", "fba_returns"); err == nil || !strings.Contains(err.Error(), "has 8 values for 7 columns") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a document address off Amazon's S3 is refused", func(t *testing.T) {
		f := newAmazonFake(t)
		f.foreignDocs = true
		if _, err := amazonSync(t, f, "", "listings"); err == nil || !strings.Contains(err.Error(), "isn't Amazon's") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("listings, read in a document's own charset", func(t *testing.T) {
		f := newAmazonFake(t)
		f.charset = "windows-1252"
		rows, err := amazonSync(t, f, "", "listings")
		if err != nil || len(rows) != 6 || rows[0]["item_name"] != "Café Widget" || rows[0]["marketplace_id"] != amazonUK || rows[3]["marketplace_id"] != amazonDE {
			t.Fatalf("rows = %v, %v", rows, err)
		}
	})
	t.Run("settlements: newest report of each settlement, line 0 its summary", func(t *testing.T) {
		f := newAmazonFake(t)
		rows, err := amazonSync(t, f, "", "settlement_lines")
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, row := range rows {
			got = append(got, fmt.Sprint(row["settlement_id"], "/", row["line"], "/", row["report_id"], "/", row["amount"]))
		}
		want := []string{"S2/0/rs-new/<nil>", "S2/1/rs-new/0.5", "S2/2/rs-new/1.5", "S1/0/rs-old/<nil>", "S1/1/rs-old/0.5"}
		if !slices.Equal(got, want) || rows[0]["total_amount"] != 95.0 || rows[1]["posted_date_time"] != "2026-11-02 10:00:00 UTC" {
			t.Fatalf("lines = %v", got)
		}
	})
	t.Run("settlement amounts: a comma or a point is a number, other text stays", func(t *testing.T) {
		for in, want := range map[any]any{"-12,34": -12.34, "-12.34": -12.34, "1.234,50": "1.234,50", "n/a": "n/a", nil: nil} {
			if got := amazonAmount(in); got != want {
				t.Errorf("amazonAmount(%v) = %v, want %v", in, got, want)
			}
		}
	})
	t.Run("transactions: every page, a line per item, related ids lifted, chosen marketplaces only", func(t *testing.T) {
		f := newAmazonFake(t)
		f.emptyPage = true
		rows, err := amazonSync(t, f, `,"marketplace_ids":["`+amazonDE+`","`+amazonUK+`"],"history_start":"`+
			time.Now().UTC().AddDate(-1, 0, 0).Format(time.DateOnly)+`"`, "transactions")
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, row := range rows {
			keys = append(keys, fmt.Sprint(row["transaction_id"], "/", row["line"]))
		}
		slices.Sort(keys)
		if !slices.Equal(keys, []string{"tx-1/0", "tx-1/1", "tx-2/0", "tx-2/1", "tx-3/0", "tx-3/1"}) {
			t.Fatalf("rows = %v (tx-4 is FR; tx-3 has no marketplace)", keys)
		}
		for _, row := range rows {
			if row["transaction_id"] == "tx-1" && row["line"] == float64(0) &&
				(row["order_id"] != "303-tx-1" || row["financial_event_group_id"] != "g-1" || row["total_amount"] != 19.99 || row["settlement_id"] != nil) {
				t.Fatalf("head = %v", row)
			}
			if row["transaction_id"] == "tx-1" && row["line"] == float64(1) && (row["sku"] != "SKU-1" || row["quantity"] != float64(2)) {
				t.Fatalf("item = %v", row)
			}
		}
	})
	t.Run("finances and sales and traffic: a history start past two years reads what Amazon lists and keeps the stored rows older", func(t *testing.T) {
		now := time.Now().UTC()
		floor := amazonFinanceFloor(now).Format(time.DateOnly)
		kiosk := now.Truncate(24*time.Hour).AddDate(-2, 0, 1).Format(time.DateOnly)
		for _, c := range []struct {
			table, kept string
			rows        int
		}{
			{"transactions", "before " + floor + " posted_date", 6},
			{"financial_event_groups", "before " + floor + " group_start", 2},
			{"sales_traffic_daily", "before " + kiosk + " date", 2},
			{"sales_traffic_asin_daily", "before " + kiosk + " date", 2},
		} {
			for _, extra := range []string{"", `,"history_start":"2020-01-01"`} {
				f := newAmazonFake(t)
				// Amazon may refuse a start under a day after two years back:
				// a window's later pages send it while the read goes on.
				f.txMargin = 23 * time.Hour
				k := f.kind()
				sink := &rowSink{}
				if _, err := k.Sync(context.Background(), amazonTestSource(k, t, extra), Table{Name: c.table}, sink); err != nil {
					t.Fatalf("%s %q: %v", c.table, extra, err)
				}
				if len(sink.rows) != c.rows || sink.window != c.kept {
					t.Fatalf("%s %q: %d rows, kept %q, want %q", c.table, extra, len(sink.rows), sink.window, c.kept)
				}
			}
			// A year of history asks for what Amazon serves, so a full read
			// keeps nothing it doesn't write again.
			f := newAmazonFake(t)
			k := f.kind()
			sink := &rowSink{}
			extra := `,"history_start":"` + now.AddDate(-1, 0, 0).Format(time.DateOnly) + `"`
			if _, err := k.Sync(context.Background(), amazonTestSource(k, t, extra), Table{Name: c.table}, sink); err != nil || sink.unwritten {
				t.Fatalf("%s: a year of history kept stored rows (%v) or failed: %v", c.table, sink.unwritten, err)
			}
		}
		f := newAmazonFake(t)
		k := f.kind()
		r, err := k.read(context.Background(), amazonTestSource(k, t, ""))
		if err != nil {
			t.Fatal(err)
		}
		var got []map[string]any
		collect := func(row map[string]any) error {
			got = append(got, row)
			return nil
		}
		if err := r.transactions(context.Background(), time.Date(2015, 1, 1, 0, 0, 0, 0, time.UTC), time.Now(), collect); err != nil || len(got) != 6 {
			t.Fatalf("transactions from 2015: %d rows, %v", len(got), err)
		}
		got = nil
		if err := r.eventGroups(context.Background(), time.Date(2015, 1, 1, 0, 0, 0, 0, time.UTC), time.Now(), collect); err != nil || len(got) != 2 {
			t.Fatalf("payouts from 2015: %d rows, %v", len(got), err)
		}
	})
	t.Run("settlements: a full read keeps the stored lines it doesn't read again", func(t *testing.T) {
		f := newAmazonFake(t)
		k := f.kind()
		for _, extra := range []string{"", `,"history_start":"` + time.Now().UTC().AddDate(0, 0, -30).Format(time.DateOnly) + `"`} {
			sink := &rowSink{}
			if _, err := k.Sync(context.Background(), amazonTestSource(k, t, extra), Table{Name: "settlement_lines"}, sink); err != nil || !sink.unwritten || sink.window != "" {
				t.Fatalf("%q: kept %v %q, %v", extra, sink.unwritten, sink.window, err)
			}
		}
	})
	t.Run("finance floor: a day after Amazon's two years, either way they're counted", func(t *testing.T) {
		for _, now := range []time.Time{time.Date(2026, 12, 18, 23, 59, 59, 0, time.UTC), time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC),
			time.Date(2028, 2, 29, 12, 0, 0, 0, time.UTC), time.Date(2026, 3, 1, 0, 30, 0, 0, time.FixedZone("x", 5*3600))} {
			floor := amazonFinanceFloor(now)
			if floor.Before(now.AddDate(-2, 0, 1)) || floor.Before(now.AddDate(0, 0, -729)) || floor.After(now.AddDate(0, 0, -728)) || floor.Location() != time.UTC {
				t.Errorf("floor of %s = %s", now, floor)
			}
		}
	})
	t.Run("a transaction without an id fails the read", func(t *testing.T) {
		f := newAmazonFake(t)
		delete(f.txs[0], "transactionId")
		if _, err := amazonSync(t, f, "", "transactions"); err == nil || !strings.Contains(err.Error(), "without a transactionId") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("settlements of more marketplaces than one call takes, each once", func(t *testing.T) {
		f := newAmazonFake(t)
		for id := range amazonMarketplaces[amazonEU] {
			if id != amazonDE && id != amazonUK && id != amazonFR && len(f.sells) < 9 {
				f.sells = append(f.sells, id)
			}
		}
		rows, err := amazonSync(t, f, "", "settlement_lines")
		if err != nil || len(f.listed) != 2 || len(f.listed[0]) != 10 || len(f.listed[1]) != 1 {
			t.Fatalf("listed %v, %v", f.listed, err)
		}
		// Both calls give every report: none is read twice.
		if got := slices.DeleteFunc(f.took(), func(op string) bool { return op != "getReportDocument" }); len(got) != len(f.settled) {
			t.Fatalf("read %d documents of %d reports", len(got), len(f.settled))
		}
		one := newAmazonFake(t)
		want, err := amazonSync(t, one, "", "settlement_lines")
		if err != nil || len(rows) != len(want) || !slices.Equal(amazonColumnOf(rows, "report_id"), amazonColumnOf(want, "report_id")) {
			t.Fatalf("read %v, want %v, %v", amazonColumnOf(rows, "report_id"), amazonColumnOf(want, "report_id"), err)
		}
	})
	t.Run("listings in the store's language are refused, never stored", func(t *testing.T) {
		const german = "Artikelbezeichnung\tHändler-SKU\tPreis\tASIN 1"
		// Each fails alone, to be read again.
		refuses := func(t *testing.T, f *amazonFake, table, column string) {
			t.Helper()
			rows, err := amazonSync(t, f, "", table)
			var limit *TableLimitError
			if !errors.As(err, &limit) || !limit.Passing || !strings.HasPrefix(limit.Message, "table "+table+" can't be synced: Amazon's listings report has no "+column+" column") {
				t.Fatalf("%s: err = %v", table, err)
			}
			if len(rows) != 0 {
				t.Fatalf("%s: wrote %v", table, rows)
			}
		}
		f := newAmazonFake(t)
		if rows, err := amazonSync(t, f, "", "listings"); err != nil || len(rows) != 6 {
			t.Fatalf("listings = %v, %v", rows, err)
		}
		for _, rep := range f.reports {
			if rep.options["preferredReportDocumentLocale"] != "en_US" {
				t.Fatalf("asked for listings with %v", rep.options)
			}
		}
		for table, column := range map[string]string{"listings": "seller-sku", "catalog_items": "asin1"} {
			f := newAmazonFake(t)
			f.listings = []string{german}
			refuses(t, f, table, column)
		}
		// A report without ASINs still lists its SKUs.
		f = newAmazonFake(t)
		f.listings = []string{"item-name\tseller-sku\tprice\tproduct-id"}
		if rows, err := amazonSync(t, f, "", "listings"); err != nil || len(rows) != 6 {
			t.Fatalf("listings without ASINs = %v, %v", rows, err)
		}
		refuses(t, f, "catalog_items", "asin1")
		// The catalog asks for a report of its own when the last one is another
		// app's, in its language.
		f = newAmazonFake(t)
		f.lately = german
		if rows, err := amazonSync(t, f, "", "catalog_items"); err != nil || len(rows) != 4 || len(f.reports) != 2 {
			t.Fatalf("catalog = %v by %d reports, %v", rows, len(f.reports), err)
		}
		f = newAmazonFake(t)
		f.lately = "item-name\tseller-sku\tprice\tasin1"
		if rows, err := amazonSync(t, f, "", "catalog_items"); err != nil || len(rows) != 2 || len(f.reports) != 0 {
			t.Fatalf("catalog = %v by %d reports, %v", rows, len(f.reports), err)
		}
	})
	t.Run("payouts, inventory and catalog items", func(t *testing.T) {
		f := newAmazonFake(t)
		groups, err := amazonSync(t, f, "", "financial_event_groups")
		if err != nil || len(groups) != 2 || groups[0]["trace_id"] != "TRACE-g-1" || groups[0]["original_total"] != 100.5 {
			t.Fatalf("groups = %v, %v", groups, err)
		}
		inventory, err := amazonSync(t, f, "", "fba_inventory")
		if err != nil || len(inventory) != 6 || inventory[2]["seller_sku"] != "SKU-3" || inventory[0]["reserved_quantity"] != float64(2) {
			t.Fatalf("inventory = %v, %v", inventory, err)
		}
		items, err := amazonSync(t, f, `,"marketplace_ids":["`+amazonDE+`"]`, "catalog_items")
		if err != nil || len(items) != 2 || items[0]["asin"] != "B0001" || items[0]["brand"] != "Acme" || fmt.Sprint(items[0]["parent_asins"]) != "[P1]" {
			t.Fatalf("catalog = %v, %v", items, err)
		}
	})
	t.Run("returns, each kept once where windows meet", func(t *testing.T) {
		f := newAmazonFake(t)
		rows, err := amazonSync(t, f, "", "fba_returns")
		if err != nil || len(rows) != 1 || rows[0]["license_plate_number"] != "LPN1" || rows[0]["customer_comments"] != "Too small" {
			t.Fatalf("fba = %v, %v", rows, err)
		}
		rows, err = amazonSync(t, f, "", "merchant_returns")
		if err != nil || len(rows) != 1 || rows[0]["amazon_rma_id"] != "RMA1" || rows[0]["a_to_z_claim"] != "N" || rows[0]["order_item_id"] != "i2" {
			t.Fatalf("merchant = %v, %v", rows, err)
		}
	})
	t.Run("sales and traffic: a query a marketplace, page by page, in its currency", func(t *testing.T) {
		f := newAmazonFake(t)
		f.kioskPages = 2
		rows, err := amazonSync(t, f, `,"history_start":"2020-01-01"`, "sales_traffic_asin_daily")
		if err != nil || len(rows) != 4 || rows[0]["asin"] != "B0001-kd1" || rows[0]["marketplace_id"] != amazonUK || rows[0]["ordered_product_sales"] != 120.5 || rows[0]["currency"] != "EUR" ||
			rows[0]["conversion_rate_pct"] != 7.5 || rows[0]["orders_shipped_units"] != float64(2) || rows[0]["returned_units"] != nil {
			t.Fatalf("rows = %v, %v", rows, err)
		}
		first := time.Now().UTC().AddDate(-2, 0, 1).Format(time.DateOnly)
		if len(f.queries) != 4 || !strings.Contains(f.queries[0], `startDate:"`+first+`"`) || !strings.Contains(f.queries[0], `currencyCode:"GBP"`) ||
			!strings.HasSuffix(f.queries[1], "token=k1") || !strings.Contains(f.queries[2], `currencyCode:"EUR"`) {
			t.Fatalf("queries = %v", f.queries)
		}
		f = newAmazonFake(t)
		f.kioskNoASIN = true
		rows, err = amazonSync(t, f, `,"marketplace_ids":["`+amazonDE+`"]`, "sales_traffic_asin_daily")
		if err != nil || len(rows) != 1 || rows[0]["asin"] != "B0001-kd1" || rows[0]["ordered_product_sales"] != 120.5 {
			t.Fatalf("a group without an ASIN: rows = %v, %v", rows, err)
		}
		f = newAmazonFake(t)
		f.kioskEmpty = true
		if rows, err := amazonSync(t, f, "", "sales_traffic_daily"); err != nil || len(rows) != 0 {
			t.Fatalf("a query without data = %v, %v", rows, err)
		}
		for end, want := range map[string]string{"CANCELLED": "Amazon cancelled a sales and traffic query",
			"FATAL": "Amazon could not answer a sales and traffic query (The query exceeded its memory)"} {
			f = newAmazonFake(t)
			f.kioskEnd = end
			_, err := amazonSync(t, f, "", "sales_traffic_daily")
			var refusal *RefusedError
			if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, want) {
				t.Errorf("%s: err = %v", end, err)
			}
		}
		f = newAmazonFake(t)
		f.denied["createQuery"] = true
		if _, err := amazonSync(t, f, "", "sales_traffic_daily"); err == nil || !strings.Contains(err.Error(), "lacks the Brand Analytics role") {
			t.Fatalf("a refused query: %v", err)
		}
	})
	t.Run("a call Amazon refuses says why", func(t *testing.T) {
		f := newAmazonFake(t)
		f.invalid["listFinancialEventGroups"] = 1
		_, err := amazonSync(t, f, "", "financial_event_groups")
		var refusal *RefusedError
		if !errors.As(err, &refusal) || refusal.Message != "Amazon's listFinancialEventGroups answered HTTP 400: Date range is invalid." {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("an unknown table", func(t *testing.T) {
		if _, err := amazonSync(t, newAmazonFake(t), "", "orders"); err == nil {
			t.Fatal("synced a table Amazon has none of")
		}
	})
}

// Amazon names Japan's marketplace, and its orders' sales channel,
// Amazon.co.jp, but gives its domain as www.amazon.jp.
func TestAmazonSellerOrderMarketplace(t *testing.T) {
	const japan, australia = "A1VC38T7YXB528", "A39IBJ37TRP1C6"
	jp := amazonMarketplace{ID: japan, Name: "Amazon.co.jp", Domain: "www.amazon.jp"}
	au := amazonMarketplace{ID: australia, Name: "Amazon.com.au", Domain: "www.amazon.com.au"}
	for name, c := range map[string]struct {
		read    []amazonMarketplace
		channel string
		want    []string
	}{
		"Japan by its name":            {[]amazonMarketplace{jp, au}, "Amazon.co.jp", []string{japan}},
		"Japan by its domain":          {[]amazonMarketplace{jp, au}, "Amazon.jp", []string{japan}},
		"Australia":                    {[]amazonMarketplace{jp, au}, "Amazon.com.au", []string{australia}},
		"Japan when it isn't read":     {[]amazonMarketplace{au}, "Amazon.co.jp", nil},
		"a channel of no marketplace":  {[]amazonMarketplace{jp, au}, "Non-Amazon", []string{"<nil>"}},
		"an order without any channel": {[]amazonMarketplace{jp, au}, "", []string{"<nil>"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := &amazonRead{settings: AmazonSellerSettings{Region: string(amazonFE)}, marketplaces: c.read}
			sink := &rowSink{}
			err := r.orderRow(sink.Write)(amazonReportSpec{}, map[string]any{"amazon_order_id": "503-1", "sku": "SKU-1", "sales_channel": c.channel})
			if got := amazonColumnOf(sink.rows, "marketplace_id"); err != nil || !slices.Equal(got, c.want) {
				t.Fatalf("marketplaces = %v, %v; want %v", got, err, c.want)
			}
		})
	}
}

func TestAmazonSellerRateLimits(t *testing.T) {
	amazonNoPace(t)
	t.Run("a rate limit or an outage is retried", func(t *testing.T) {
		f := newAmazonFake(t)
		f.limited["getInventorySummaries"], f.failing["getInventorySummaries"] = 2, 2
		if rows, err := amazonSync(t, f, `,"marketplace_ids":["`+amazonDE+`"]`, "fba_inventory"); err != nil || len(rows) != 3 {
			t.Fatalf("rows = %v, %v", rows, err)
		}
	})
	t.Run("a server error on a report's creation isn't sent again: it may have made the report", func(t *testing.T) {
		f := newAmazonFake(t)
		f.failing["createReport"] = 1
		_, err := amazonSync(t, f, "", "listings")
		if err == nil || !strings.Contains(err.Error(), "createReport failed (HTTP 503)") || f.failing["createReport"] != 0 || len(f.reports) != 0 {
			t.Fatalf("err = %v, reports = %d", err, len(f.reports))
		}
	})
	t.Run("a server error on a restricted token is retried: another token starts no work", func(t *testing.T) {
		f := newAmazonFake(t)
		f.streams = map[string]string{amazonVATTransactions: amazonVATFile(map[string]string{})}
		f.failing["createRestrictedDataToken"] = 1
		rows, err := amazonSync(t, f, amazonVATChosen, "vat_transactions")
		if err != nil || len(rows) != 1 || f.failing["createRestrictedDataToken"] != 0 || len(f.reports) != 2 {
			t.Fatalf("rows = %v, %v; %d reports", rows, err, len(f.reports))
		}
	})
	t.Run("a limit that outlasts the retries is refused with when it lifts", func(t *testing.T) {
		f := newAmazonFake(t)
		f.limited["getInventorySummaries"] = maxRetries + 1
		_, err := amazonSync(t, f, "", "fba_inventory")
		var limit *RateLimitError
		if !errors.As(err, &limit) || !strings.Contains(err.Error(), "rate limit for getInventorySummaries is used up") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a test does not wait out a slow bucket", func(t *testing.T) {
		amazonOps["getQueries"] = amazonOp{0.0222, 1}
		defer func() { amazonOps["getQueries"] = amazonOp{rate.Inf, 1} }()
		f := newAmazonFake(t)
		f.limited["getQueries"] = 1
		k := f.kind()
		started := time.Now()
		_, err := k.Discover(Interactive(context.Background()), amazonTestSource(k, t, ""))
		var limit *RateLimitError
		if !errors.As(err, &limit) || time.Since(started) > 10*time.Second {
			t.Fatalf("err = %v after %s", err, time.Since(started))
		}
	})
	t.Run("Amazon's own rate replaces the default", func(t *testing.T) {
		f := newAmazonFake(t)
		k := f.kind()
		r, err := k.read(context.Background(), amazonTestSource(k, t, ""))
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Amzn-Ratelimit-Limit", "0.5")
			_, _ = io.WriteString(w, `{}`)
		}))
		defer server.Close()
		r.client.base = server.URL
		if _, _, err := r.client.do(context.Background(), "listTransactions", http.MethodGet, "/x", nil, nil); err != nil {
			t.Fatal(err)
		}
		if got := r.client.limiter("listTransactions").Limit(); got != 0.5 {
			t.Fatalf("limit = %v", got)
		}
	})
}

func TestAmazonSellerHelpers(t *testing.T) {
	for in, want := range map[string]string{"amazon-order-id": "amazon_order_id", "Order ID": "order_id", "A-to-Z Claim": "a_to_z_claim",
		" SafeT claim id ": "safet_claim_id", "asin1": "asin1"} {
		if got := amazonColumn(in); got != want {
			t.Errorf("amazonColumn(%q) = %q, want %q", in, got, want)
		}
	}
	for _, c := range []string{"ship_city", "ship_postal_code", "buyer_email", "recipient_name", "ship_address_1", "bill_city"} {
		if !amazonPersonal(c) {
			t.Errorf("%s is kept", c)
		}
	}
	if amazonPersonal("ship_state") || amazonPersonal("ship_country") {
		t.Error("the state or country is dropped")
	}
	region := amazonMarketplaces[amazonEU]
	for channel, want := range map[string]bool{"Amazon.co.uk": true, "Amazon.de": true, "amazon.com.be": true, "Non-Amazon": false, "Amazon.com": false} {
		if amazonKnownDomain(region, channel) != want {
			t.Errorf("amazonKnownDomain(%q) != %v", channel, want)
		}
	}
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if w := amazonWindows(from, from.AddDate(0, 0, 65), 30); len(w) != 3 || !w[2][1].Equal(from.AddDate(0, 0, 65)) || !w[1][0].Equal(w[0][1]) {
		t.Fatalf("windows = %v", w)
	}
	if amazonWindows(from, from, 30) != nil {
		t.Fatal("an empty range has windows")
	}
	if _, _, ok := amazonKioskRange(time.Now(), time.Now()); ok {
		t.Fatal("today alone has sales and traffic")
	}
	if err := amazonTSV(strings.NewReader(""), "x", func(map[string]any) error { return errors.New("no rows") }); err != nil {
		t.Fatalf("an empty document: %v", err)
	}
	var rows []map[string]any
	_ = amazonTSV(strings.NewReader("a\tb\n1"), "x", func(row map[string]any) error { rows = append(rows, row); return nil })
	if len(rows) != 1 || rows[0]["a"] != "1" || rows[0]["b"] != nil {
		t.Fatalf("a short last row = %v", rows)
	}
	if _, err := amazonKioskRows(amazonDE, map[string]any{"startDate": "x"}, false); err == nil {
		t.Fatal("a result without a day")
	}
	if _, err := amazonKioskRows(amazonDE, map[string]any{"startDate": "2026-01-01", "metrics": []any{map[string]any{
		"groupByKey": map[string]any{"marketplaceId": amazonUK}}}}, false); err == nil {
		t.Fatal("a result of another marketplace")
	}
	if rows, err := amazonKioskRows(amazonDE, map[string]any{"startDate": "2026-01-01", "metrics": []any{
		map[string]any{"groupByKey": map[string]any{}}, map[string]any{"groupByKey": map[string]any{"asin": ""}},
		map[string]any{"groupByKey": map[string]any{"asin": "B0002"}}}}, true); err != nil || len(rows) != 1 || rows[0]["asin"] != "B0002" {
		t.Fatalf("a result by ASIN with groups of none: %v, %v", rows, err)
	}
	c := &amazonClient{base: "https://sellingpartnerapi-eu.amazon.com"}
	for raw, want := range map[string]bool{"https://tortuga-prod-eu.s3-eu-west-1.amazonaws.com/doc?sig=x": true,
		"https://sellingpartnerapi-eu.amazon.com/doc": true, "http://bucket.s3.amazonaws.com/doc": false, "https://amazonaws.com.example/doc": false,
		"https://example.com/doc": false, "https://sellingpartnerapi-na.amazon.com/doc": false} {
		u, _ := url.Parse(raw)
		if c.documentURL(u) != want {
			t.Errorf("documentURL(%s) != %v", raw, want)
		}
	}
	err := amazonStripURL(&url.Error{Op: "Get", URL: "https://bucket.s3.amazonaws.com/doc?X-Amz-Signature=secret", Err: io.ErrUnexpectedEOF})
	if strings.Contains(err.Error(), "Signature") {
		t.Fatalf("err = %v", err)
	}
}

// TestAmazonSellerSlowTokenExchange: a token exchange Login with Amazon
// holds up keeps no lock another read needs. The seller's other reads wait
// for that one exchange, and other sellers' clients come at once.
func TestAmazonSellerSlowTokenExchange(t *testing.T) {
	asked, release := make(chan struct{}, 4), make(chan struct{})
	var exchanges atomic.Int32
	lwa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		exchanges.Add(1)
		asked <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"Atza|slow","expires_in":3600}`))
	}))
	t.Cleanup(lwa.Close)
	defer close(release)
	k := newAmazonSellerKind("http://unused", lwa.URL, lwa.Client())
	settings := AmazonSellerSettings{Region: "eu", ClientID: amazonTestClientID}
	secret := amazonSellerSecret{ClientSecret: amazonTestSecret, RefreshToken: amazonTestToken}
	c := k.client(settings, secret)
	tokens := make(chan string, 2)
	for range 2 {
		go func() {
			token, _ := c.accessToken(context.Background())
			tokens <- token
		}()
	}
	<-asked
	done := make(chan struct{})
	go func() {
		c.limiter("createReport")
		k.client(AmazonSellerSettings{Region: "eu", ClientID: "other"}, secret)
		k.client(settings, secret)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a slow token exchange holds up the seller's limiter or other clients")
	}
	release <- struct{}{}
	if a, b := <-tokens, <-tokens; a != "Atza|slow" || b != a || exchanges.Load() != 1 {
		t.Fatalf("tokens %q, %q from %d exchanges; want one exchange both reads share", a, b, exchanges.Load())
	}
}
