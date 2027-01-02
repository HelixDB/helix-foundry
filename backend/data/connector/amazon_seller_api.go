package connector

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/time/rate"
)

// amazonOp is one Selling Partner API operation's default rate (requests a
// second) and burst. Amazon counts them per seller and application, so a
// customer's own pipeline on the same app shares them; an answer's
// x-amzn-RateLimit-Limit replaces the rate.
type amazonOp struct {
	rate  rate.Limit
	burst int
}

// amazonOps are the operations this kind calls, at Amazon's documented
// usage plans. Tests lift them.
var amazonOps = map[string]amazonOp{
	"getMarketplaceParticipations": {0.016, 15},
	"createReport":                 {0.0167, 15},
	"getReport":                    {2, 15},
	"getReports":                   {0.0222, 10},
	"getReportDocument":            {0.0167, 15},
	"createRestrictedDataToken":    {1, 10},
	"listTransactions":             {0.5, 10},
	"listFinancialEventGroups":     {0.5, 30},
	"getInventorySummaries":        {2, 2},
	"searchCatalogItems":           {2, 2},
	"createQuery":                  {0.0167, 15},
	"getQuery":                     {2, 15},
	"getQueries":                   {0.0222, 10},
	"getDocument":                  {0.0167, 15},
}

var (
	// amazonPoll is how often a report or query in progress is asked about;
	// amazonReportWait is the most one may take. Tests shorten them.
	amazonPoll       = 20 * time.Second
	amazonReportWait = 45 * time.Minute
	// amazonReportsAhead is how many reports a full read keeps Amazon
	// building ahead of the one it downloads.
	amazonReportsAhead = 4
	// amazonCache is how long a credential's marketplaces, and the
	// probes of what its roles read, are kept for later reads.
	amazonCache = time.Hour
)

// amazonUserAgent names the caller, as Amazon requires.
const amazonUserAgent = "HelixFoundry/1.0 (Language=Go)"

// amazonAccount is what the process holds for one seller and app: its
// access token, a limiter per operation (Amazon's buckets are per seller
// and app, so every read of the pair shares them), and what reads learned
// recently. The kind drops it a day after its last use.
type amazonAccount struct {
	// mu guards the fields below it and is never held across a call.
	mu         sync.Mutex
	token      string
	tokenUntil time.Time
	limits     map[string]*rate.Limiter
	markets    []amazonMarketplace
	marketsAt  time.Time
	probes     map[string]*amazonProbes
	// exchange is held across one token exchange, so the account's reads
	// wait for one exchange rather than each making its own.
	exchange sync.Mutex
	// used is when a read last took the account, in Unix nanoseconds: the
	// kind's sweep reads it without waiting on the account.
	used atomic.Int64
}

// amazonClient is one read's calls for a seller and app in a region.
type amazonClient struct {
	k        *amazonSellerKind
	base     string
	clientID string
	secret   amazonSellerSecret
	chosen   []string
	region   amazonRegion
	acct     *amazonAccount
	// restricted, when set, is the Restricted Data Token its calls carry in
	// place of the account's access token (reportDocument).
	restricted string
}

func (k *amazonSellerKind) client(s AmazonSellerSettings, secret amazonSellerSecret) *amazonClient {
	sum := sha256.Sum256([]byte(s.Region + "\x00" + s.ClientID + "\x00" + secret.ClientSecret + "\x00" + secret.RefreshToken))
	key := hex.EncodeToString(sum[:])
	now := time.Now()
	k.mu.Lock()
	maps.DeleteFunc(k.accounts, func(_ string, a *amazonAccount) bool { return now.Sub(time.Unix(0, a.used.Load())) > 24*time.Hour })
	acct, ok := k.accounts[key]
	if !ok {
		acct = &amazonAccount{limits: map[string]*rate.Limiter{}, probes: map[string]*amazonProbes{}}
		k.accounts[key] = acct
	}
	acct.used.Store(now.UnixNano())
	k.mu.Unlock()
	return &amazonClient{k: k, base: strings.ReplaceAll(k.api, "{region}", s.Region), clientID: s.ClientID, secret: secret,
		chosen: s.MarketplaceIDs, region: amazonRegion(s.Region), acct: acct}
}

// limiter is the account's limiter for op.
func (c *amazonClient) limiter(op string) *rate.Limiter {
	c.acct.mu.Lock()
	defer c.acct.mu.Unlock()
	l, ok := c.acct.limits[op]
	if !ok {
		o := amazonOps[op]
		l = rate.NewLimiter(o.rate, o.burst)
		c.acct.limits[op] = l
	}
	return l
}

// accessToken is the account's access token, exchanged for the refresh
// token when the last one is within five minutes of expiring.
func (c *amazonClient) accessToken(ctx context.Context) (string, error) {
	if c.restricted != "" {
		return c.restricted, nil
	}
	current := func() string {
		c.acct.mu.Lock()
		defer c.acct.mu.Unlock()
		if time.Now().Before(c.acct.tokenUntil) {
			return c.acct.token
		}
		return ""
	}
	if token := current(); token != "" {
		return token, nil
	}
	c.acct.exchange.Lock()
	defer c.acct.exchange.Unlock()
	if token := current(); token != "" {
		return token, nil // another read exchanged it meanwhile
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.secret.RefreshToken},
		"client_id": {c.clientID}, "client_secret": {c.secret.ClientSecret}}.Encode()
	status, body, err := fetch(ctx, c.k.http, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, c.k.lwa, strings.NewReader(form))
		if err == nil {
			req.Header = http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "User-Agent": {amazonUserAgent}}
			readOnly(req) // a token exchange changes nothing
		}
		return req, err
	})
	if err != nil {
		return "", refused(amazonStripURL(err), "could not reach Login with Amazon; try again")
	}
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &answer)
	switch {
	case status == http.StatusOK && answer.AccessToken != "":
		c.acct.mu.Lock()
		c.acct.token = answer.AccessToken
		c.acct.tokenUntil = time.Now().Add(time.Duration(max(answer.ExpiresIn, 600))*time.Second - 5*time.Minute)
		c.acct.mu.Unlock()
		return answer.AccessToken, nil
	case answer.Error == "invalid_grant":
		return "", amazonRejectedToken()
	case answer.Error == "invalid_client" || answer.Error == "unauthorized_client":
		return "", amazonRejectedSecret()
	case status == http.StatusTooManyRequests:
		return "", refused(&RateLimitError{Until: time.Now().Add(time.Minute)}, "Login with Amazon is limiting this app's sign-ins; Helix will retry")
	case status >= 500:
		return "", refused(nil, "Login with Amazon failed (HTTP %d); Helix will retry", status)
	}
	return "", refused(nil, "Login with Amazon refused the app's credentials (%s)", cmp.Or(answer.Error, "HTTP "+strconv.Itoa(status)))
}

func amazonRejectedToken() error {
	return rejectedCredential("Amazon", nil, "Amazon rejected the refresh token; authorize the app again in Seller Central › Apps and Services › Develop Apps and enter the new token with the client secret")
}

func amazonRejectedSecret() error {
	return rejectedCredential("Amazon", nil, "Amazon rejected the app's client id or secret. Amazon requires a new client secret every 180 days: "+
		"rotate it under View LWA credentials and enter it here with the refresh token")
}

// amazonError is the error body every Selling Partner API answer carries.
type amazonError struct {
	Errors []struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details string `json:"details"`
	} `json:"errors"`
}

// amazonMessage is an error body's words: its first error's message and
// details. They never hold the credential.
func amazonMessage(body []byte) string {
	var e amazonError
	if json.Unmarshal(body, &e) != nil || len(e.Errors) == 0 {
		return ""
	}
	return strings.TrimSpace(strings.TrimSpace(e.Errors[0].Message) + " " + strings.TrimSpace(e.Errors[0].Details))
}

// do sends one call of op: a GET of path with query, or with body a POST of
// it as JSON, under op's limiter and the account's access token. A rate
// limit waits a token of the bucket, at least retryBackoff's doubling, and the
// server error or dropped connection (resend) of a GET, or of a Restricted
// Data Token's POST, is retried, each up to maxRetries; a wait past longWait
// is refused with when the limit lifts. An
// access token Amazon calls expired is exchanged once more; a client secret
// it calls expired is refused as a rejected credential. Every other answer
// comes back as it is.
func (c *amazonClient) do(ctx context.Context, op, method, path string, query url.Values, body any) (int, []byte, error) {
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return 0, nil, err
		}
	}
	limiter, renewed := c.limiter(op), false
	for attempt := 0; ; attempt++ {
		if err := limiter.Wait(ctx); err != nil {
			return 0, nil, err
		}
		token, err := c.accessToken(ctx)
		if err != nil {
			return 0, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(payload))
		if err != nil {
			return 0, nil, err
		}
		req.Header = http.Header{"X-Amz-Access-Token": {token}, "User-Agent": {amazonUserAgent}, "Accept": {"application/json"},
			"X-Amz-Date": {time.Now().UTC().Format("20060102T150405Z")}}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if op == "createRestrictedDataToken" {
			readOnly(req) // another token is as good, and starts no work
		}
		res, err := c.k.http.Do(req)
		if err != nil {
			if err = resend(ctx, req, attempt, err); err == nil {
				continue
			}
			return 0, nil, refused(amazonStripURL(err), "could not reach Amazon's Selling Partner API; try again")
		}
		out, err := io.ReadAll(io.LimitReader(res.Body, maxPageBytes))
		res.Body.Close()
		if err != nil {
			if err = resend(ctx, req, attempt, err); err == nil {
				continue
			}
			return 0, nil, refused(err, "could not read Amazon's answer; try again")
		}
		if limit, err := strconv.ParseFloat(res.Header.Get("X-Amzn-Ratelimit-Limit"), 64); err == nil && limit > 0 {
			limiter.SetLimit(rate.Limit(limit))
		}
		message := strings.ToLower(amazonMessage(out))
		switch {
		case res.StatusCode == http.StatusForbidden && strings.Contains(message, "secret token you provided has expired"):
			return 0, nil, amazonRejectedSecret()
		case res.StatusCode == http.StatusForbidden && strings.Contains(message, "access token") && strings.Contains(message, "expired") && !renewed:
			c.acct.mu.Lock()
			c.acct.token = ""
			c.acct.mu.Unlock()
			renewed = true
			continue
		case res.StatusCode == http.StatusUnauthorized && c.restricted == "":
			return 0, nil, amazonRejectedToken()
		case res.StatusCode == http.StatusTooManyRequests:
			wait := max(time.Duration(float64(time.Second)/float64(max(limiter.Limit(), 1e-6))), retryBackoff(attempt, ""))
			seconds := strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10)
			if attempt >= maxRetries || longWait(ctx, seconds) {
				return 0, nil, refused(&RateLimitError{Until: time.Now().Add(wait)},
					"Amazon's rate limit for %s is used up (other uses of the same app share it); Helix will retry", op)
			}
			if err := amazonSleep(ctx, wait); err != nil {
				return 0, nil, err
			}
			continue
		case res.StatusCode >= 500 && res.StatusCode != http.StatusNotImplemented:
			// A POST that starts work (a report, a query) may have started it
			// despite a server error: it isn't sent again, so the next attempt
			// spends no second slot of the create quota on it.
			if attempt >= maxRetries || !replayable(req) {
				return 0, nil, refused(nil, "Amazon's %s failed (HTTP %d); Helix will retry", op, res.StatusCode)
			}
			if err := amazonSleep(ctx, retryBackoff(attempt, res.Header.Get("Retry-After"))); err != nil {
				return 0, nil, err
			}
			continue
		}
		return res.StatusCode, out, nil
	}
}

func amazonSleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// amazonStripURL is err without the URL a *url.Error carries: a presigned
// document URL is a credential.
func amazonStripURL(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return fmt.Errorf("%s: %w", u.Op, u.Err)
	}
	return err
}

// call is do that decodes a 200 answer into out, refuses a 403 as lacking
// roles (the table's when it names any), and refuses anything else with
// Amazon's words.
func (c *amazonClient) call(ctx context.Context, op, method, path string, query url.Values, body any, roles []string, out any) error {
	status, raw, err := c.do(ctx, op, method, path, query, body)
	if err != nil {
		return err
	}
	if err := amazonRefusal(op, status, raw, roles); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(out); err != nil {
		return fmt.Errorf("decode amazon %s: %w", op, err)
	}
	return nil
}

// errAmazonInvalid is a request Amazon refused for what it asks (HTTP 400).
var errAmazonInvalid = errors.New("amazon: an invalid request")

// amazonRefusal words a call's answer that isn't a success: nil for 200
// and 202.
func amazonRefusal(op string, status int, body []byte, roles []string) error {
	why := amazonMessage(body)
	var cause error
	if status == http.StatusBadRequest {
		cause = errAmazonInvalid
	}
	switch {
	case status == http.StatusOK || status == http.StatusAccepted:
		return nil
	case status == http.StatusForbidden && len(roles) > 0:
		return refused(nil, "Amazon refused the app's %s: %s", op, amazonLacks(roles))
	case status == http.StatusForbidden:
		return refused(nil, "Amazon refused the app's %s (%s)", op, cmp.Or(why, "access denied"))
	case why != "":
		return refused(cause, "Amazon's %s answered HTTP %d: %s", op, status, why)
	}
	return refused(cause, "Amazon's %s answered HTTP %d; Helix will retry", op, status)
}

// amazonMarketplace is one marketplace the seller takes part in.
type amazonMarketplace struct {
	ID, Name, Country, Currency, Language, Domain, Store string
	Participating, Suspended                             bool
}

func (m amazonMarketplace) row() map[string]any {
	return map[string]any{"marketplace_id": m.ID, "name": m.Name, "country_code": m.Country, "default_currency": m.Currency,
		"default_language": m.Language, "domain_name": m.Domain, "store_name": m.Store, "is_participating": m.Participating,
		"has_suspended_listings": m.Suspended}
}

// marketplaces are the marketplaces of the region the seller takes part in
// (getMarketplaceParticipations, kept amazonCache), only the chosen ones
// when the settings name any. It refuses a seller who sells in none of the
// region's, and a chosen marketplace the seller doesn't sell in: reading
// the others alone would drop its rows as if it had none.
func (c *amazonClient) marketplaces(ctx context.Context) ([]amazonMarketplace, error) {
	c.acct.mu.Lock()
	all, at := c.acct.markets, c.acct.marketsAt
	c.acct.mu.Unlock()
	if all == nil || time.Since(at) > amazonCache {
		var answer struct {
			Payload []struct {
				Marketplace struct {
					ID                  string `json:"id"`
					Name                string `json:"name"`
					CountryCode         string `json:"countryCode"`
					DefaultCurrencyCode string `json:"defaultCurrencyCode"`
					DefaultLanguageCode string `json:"defaultLanguageCode"`
					DomainName          string `json:"domainName"`
				} `json:"marketplace"`
				Participation struct {
					IsParticipating      bool `json:"isParticipating"`
					HasSuspendedListings bool `json:"hasSuspendedListings"`
				} `json:"participation"`
				StoreName string `json:"storeName"`
			} `json:"payload"`
		}
		status, raw, err := c.do(ctx, "getMarketplaceParticipations", http.MethodGet, "/sellers/v1/marketplaceParticipations", nil, nil)
		if err != nil {
			return nil, err
		}
		if status == http.StatusForbidden {
			return nil, refused(nil, "Amazon refused to say which marketplaces the seller sells in (%s). Check the region is the one you sell in, "+
				"the app has the Product Listing or Selling Partner Insights role, and the refresh token is from authorizing the app on your own account; "+
				"Amazon also turns an app off after 90 days without a call", cmp.Or(amazonMessage(raw), "access denied"))
		}
		if err := amazonRefusal("getMarketplaceParticipations", status, raw, nil); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &answer); err != nil || answer.Payload == nil {
			return nil, fmt.Errorf("decode amazon marketplace participations: the answer has no payload")
		}
		region := amazonMarketplaces[c.region]
		all = []amazonMarketplace{}
		for _, p := range answer.Payload {
			if _, ours := region[p.Marketplace.ID]; !ours || !p.Participation.IsParticipating {
				continue
			}
			all = append(all, amazonMarketplace{ID: p.Marketplace.ID, Name: p.Marketplace.Name, Country: p.Marketplace.CountryCode,
				Currency: p.Marketplace.DefaultCurrencyCode, Language: p.Marketplace.DefaultLanguageCode, Domain: p.Marketplace.DomainName,
				Store: p.StoreName, Participating: true, Suspended: p.Participation.HasSuspendedListings})
		}
		slices.SortFunc(all, func(a, b amazonMarketplace) int { return strings.Compare(a.ID, b.ID) })
		c.acct.mu.Lock()
		c.acct.markets, c.acct.marketsAt = all, time.Now()
		c.acct.mu.Unlock()
	}
	if len(all) == 0 {
		return nil, refused(nil, "this seller sells in no marketplace of the %s region; choose the region you sell in", c.region)
	}
	if len(c.chosen) == 0 {
		return all, nil
	}
	out := make([]amazonMarketplace, 0, len(c.chosen))
	for _, id := range c.chosen {
		i := slices.IndexFunc(all, func(m amazonMarketplace) bool { return m.ID == id })
		if i < 0 {
			return nil, refused(nil, "the seller doesn't sell in marketplace %s (%s); choose another", id, amazonMarketplaces[c.region][id])
		}
		out = append(out, all[i])
	}
	return out, nil
}

// amazonProbes are what the app's roles read, and a test's sample rows.
type amazonProbes struct {
	readable map[string]bool
	preview  map[string][]map[string]any
}

// probe asks one cheap call per table whether the app's roles read it. A
// 403 makes a table unavailable; any other failure refuses, so a sync is
// retried rather than paused. A sync's probes are kept amazonCache.
func (c *amazonClient) probe(ctx context.Context, r *amazonRead, preview bool) (*amazonProbes, error) {
	key := strings.Join(r.ids(), ",") + "|" + strings.Join(r.settings.ExtraTables, ",")
	c.acct.mu.Lock()
	kept := c.acct.probes[key]
	c.acct.mu.Unlock()
	if kept != nil && !preview {
		return kept, nil
	}
	p := &amazonProbes{readable: map[string]bool{"marketplaces": true}, preview: map[string][]map[string]any{}}
	for _, m := range r.marketplaces {
		p.preview["marketplaces"] = append(p.preview["marketplaces"], m.row())
	}
	now := time.Now().UTC()
	ask := func(table, op, path string, query url.Values, sample func(raw []byte) error) error {
		status, raw, err := c.do(ctx, op, http.MethodGet, path, query, nil)
		if err != nil {
			return err
		}
		if status == http.StatusForbidden {
			return nil
		}
		if err := amazonRefusal(op, status, raw, nil); err != nil {
			return err
		}
		p.readable[table] = true
		if sample != nil && preview {
			return sample(raw)
		}
		return nil
	}
	for _, t := range amazonTables {
		if t.report == "" || t.source == amazonFromStream {
			continue
		}
		if err := ask(t.name, "getReports", "/reports/2021-06-30/reports", url.Values{"reportTypes": {t.report}, "pageSize": {"1"}}, nil); err != nil {
			return nil, err
		}
	}
	// The report streams chosen: one probe a role (getReports allows a
	// burst of 10), of the report type amazonStreamProbes names for it.
	for _, t := range amazonTables {
		if t.source != amazonFromStream || !r.settings.offers(t) {
			continue
		}
		role := t.roles[0]
		if _, asked := p.readable["role:"+role]; !asked {
			p.readable["role:"+role] = false
			err := ask("role:"+role, "getReports", "/reports/2021-06-30/reports", url.Values{"reportTypes": {amazonStreamProbes[role]}, "pageSize": {"1"}}, nil)
			if err != nil {
				return nil, err
			}
		}
		p.readable[t.name] = p.readable["role:"+role]
	}
	err := ask("transactions", "listTransactions", "/finances/2024-06-19/transactions",
		url.Values{"postedAfter": {amazonTime(now.AddDate(0, 0, -7))}, "postedBefore": {amazonTime(now.Add(-3 * time.Minute))}},
		func(raw []byte) error {
			page, err := amazonTransactionPage(raw)
			for _, tx := range page.Transactions {
				if rows := amazonTransactionRows(tx); rows != nil && r.reads(rows[0]) {
					for _, row := range rows {
						p.sample("transactions", row)
					}
				}
			}
			return err
		})
	if err != nil {
		return nil, err
	}
	err = ask("financial_event_groups", "listFinancialEventGroups", "/finances/v0/financialEventGroups",
		url.Values{"MaxResultsPerPage": {"5"}, "FinancialEventGroupStartedAfter": {amazonTime(now.AddDate(0, 0, -90))}},
		func(raw []byte) error {
			page, err := amazonEventGroupPage(raw)
			for _, g := range page.Payload.FinancialEventGroupList {
				p.sample("financial_event_groups", amazonEventGroupRow(g))
			}
			return err
		})
	if err != nil {
		return nil, err
	}
	first := r.marketplaces[0].ID
	err = ask("fba_inventory", "getInventorySummaries", "/fba/inventory/v1/summaries",
		url.Values{"details": {"true"}, "granularityType": {"Marketplace"}, "granularityId": {first}, "marketplaceIds": {first}},
		func(raw []byte) error {
			page, err := amazonInventoryPage(raw)
			for _, s := range page.Payload.InventorySummaries {
				p.sample("fba_inventory", amazonInventoryRow(first, s))
			}
			return err
		})
	if err != nil {
		return nil, err
	}
	err = ask("catalog_items", "searchCatalogItems", "/catalog/2022-04-01/items",
		url.Values{"keywords": {"book"}, "marketplaceIds": {first}, "pageSize": {"1"}}, nil)
	if err != nil {
		return nil, err
	}
	if err := ask("sales_traffic_daily", "getQueries", "/dataKiosk/2023-11-15/queries", url.Values{"pageSize": {"1"}}, nil); err != nil {
		return nil, err
	}
	p.readable["sales_traffic_asin_daily"] = p.readable["sales_traffic_daily"]
	p.readable["transaction_breakdowns"] = p.readable["transactions"]
	c.acct.mu.Lock()
	c.acct.probes[key] = p
	c.acct.mu.Unlock()
	return p, nil
}

// sample keeps row for a test's preview of table, up to five.
func (p *amazonProbes) sample(table string, row map[string]any) {
	if len(p.preview[table]) < 5 {
		p.preview[table] = append(p.preview[table], row)
	}
}

// amazonTime is a time as Amazon's ISO 8601 parameters take it.
func amazonTime(t time.Time) string { return t.UTC().Truncate(time.Second).Format(time.RFC3339) }

// amazonReportRoles are the roles any one of which reads each report type.
var amazonReportRoles = map[string][]string{
	amazonOrdersByDate:      {amazonRoleOrders, amazonRoleFulfillment, amazonRolePricing},
	amazonOrdersArchived:    {amazonRoleOrders, amazonRoleFulfillment, amazonRolePricing},
	amazonOrdersByUpdate:    {amazonRoleOrders, amazonRoleFulfillment, amazonRoleListing},
	amazonSettlements:       {amazonRoleFinance},
	amazonFBAReturns:        {amazonRoleFulfillment, amazonRolePricing},
	amazonMerchantReturns:   {amazonRoleOrders},
	amazonListings:          {amazonRoleListing, amazonRoleOrders, amazonRolePricing},
	amazonFeePreview:        {amazonRoleFulfillment},
	amazonLedger:            {amazonRoleFulfillment},
	amazonStorageFees:       {amazonRoleFulfillment},
	amazonLongTermStorage:   {amazonRoleFulfillment},
	amazonStorageOverage:    {amazonRoleFulfillment},
	amazonReimbursements:    {amazonRoleFulfillment},
	amazonRemovalOrders:     {amazonRoleFulfillment},
	amazonRemovalShipments:  {amazonRoleFulfillment},
	amazonStranded:          {amazonRoleFulfillment},
	amazonReplacements:      {amazonRoleFulfillment},
	amazonFeedback:          {amazonRoleInsights},
	amazonSellerPerformance: {amazonRoleInsights},
	amazonVATTransactions:   {amazonRoleTaxInvoicing},
}

// amazonReportSpec is one report a read requests: its type, marketplaces
// and, for a windowed type, the range it covers (End exclusive).
type amazonReportSpec struct {
	Type         string
	Marketplaces []string
	Start, End   time.Time
}

func (s amazonReportSpec) String() string {
	if s.Start.IsZero() {
		return s.Type
	}
	return s.Type + " from " + s.Start.Format(time.DateOnly) + " to " + s.End.Format(time.DateOnly)
}

// touches says a day of some marketplace's time may lie in the spec's UTC range.
func (s amazonReportSpec) touches(day time.Time) bool {
	return !day.Before(s.Start.AddDate(0, 0, -1).Truncate(24*time.Hour)) && !day.After(s.End)
}

// key names spec among the reports a read asked for.
func (s amazonReportSpec) key() string { return string(encodeJSON(s)) }

const (
	amazonCancelled = "Amazon cancelled the report, as it does when it has no data"
	amazonNoReport  = "Amazon could not make the report"
)

// reports requests specs and writes each one's rows in order, with Amazon
// building up to amazonReportsAhead of them at once. A report an earlier
// attempt of the sync asked for (accepted) isn't asked for again. One Amazon
// failed is, once.
//
// A spec without a report joins unread and the rest are read on. Amazon
// cancels a report with nothing to give, but also one stopped before it
// started, so a cancelled one never says the period is empty. When no spec
// has a report and one of them failed, the read fails.
func (r *amazonRead) reports(ctx context.Context, specs []amazonReportSpec, each func(amazonReportSpec, map[string]any) error) error {
	ids, made := make([]string, len(specs)), 0
	var failure error
	read := false
	for i, spec := range specs {
		for ; made < len(specs) && made <= i+amazonReportsAhead; made++ {
			if ids[made] = r.reuse(specs[made]); ids[made] != "" {
				continue
			}
			var err error
			if ids[made], err = r.request(ctx, specs[made]); err != nil {
				return err
			}
		}
		doc, status, err := r.client.awaitReport(ctx, spec, ids[i])
		if status == "FATAL" {
			log.From(ctx).Warn("amazon: a report failed; asking for it once more", "report", spec.String(), "id", ids[i], "err", err)
			if ids[i], err = r.request(ctx, spec); err != nil {
				return err
			}
			doc, status, err = r.client.awaitReport(ctx, spec, ids[i])
		}
		switch {
		case doc != "":
			read = true
			err = r.client.reportRows(ctx, spec.Type, doc, func(row map[string]any) error { return each(spec, row) })
			if err != nil && !errors.Is(err, errAmazonSkip) {
				r.forget(spec) // a retry asks for another, as this one may be what is wrong
				return err
			}
		case status == "":
			return err
		default:
			log.From(ctx).Warn("amazon: no report, so its period stays unread", "report", spec.String(), "id", ids[i],
				"marketplaces", spec.Marketplaces, "status", status, "err", err)
			gap := ReadGap{Reason: amazonCancelled, Start: spec.Start, End: spec.End}
			if err != nil {
				gap.Reason, failure = amazonNoReport, err
			}
			r.unread = append(r.unread, spec)
			if r.gap != nil {
				r.gap(gap)
			}
		}
	}
	if !read {
		return failure
	}
	return nil
}

// amazonAccepted is a report Amazon accepted, and when.
type amazonAccepted struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

// reuse is the id of the report an earlier attempt asked for, or "". A retry
// may follow orders from its own start, amazonOrderLag before it at the
// earliest, so an older report of orders would miss what changed since.
func (r *amazonRead) reuse(spec amazonReportSpec) string {
	a := r.accepted[spec.key()]
	if (spec.Type == amazonOrdersByDate || spec.Type == amazonOrdersArchived) && time.Since(a.At) > amazonOrderLag/2 {
		return ""
	}
	return a.ID
}

// request asks Amazon for spec's report and notes its id for a retry of the
// sync (PartKeeper): Amazon takes about one request a minute.
func (r *amazonRead) request(ctx context.Context, spec amazonReportSpec) (string, error) {
	at := time.Now().UTC()
	id, err := r.client.createReport(ctx, spec)
	if err == nil && r.part != nil {
		r.accepted[spec.key()] = amazonAccepted{ID: id, At: at}
		r.part.NotePart(encodeJSON(r.accepted))
	}
	return id, err
}

func (r *amazonRead) forget(spec amazonReportSpec) {
	if r.part != nil {
		delete(r.accepted, spec.key())
		r.part.NotePart(encodeJSON(r.accepted))
	}
}

// createReport asks Amazon to build spec's report and returns its id.
func (c *amazonClient) createReport(ctx context.Context, spec amazonReportSpec) (string, error) {
	body := map[string]any{"reportType": spec.Type, "marketplaceIds": spec.Marketplaces}
	switch spec.Type {
	case amazonLedger:
		// Without both options the Summary View defaults to monthly totals.
		body["reportOptions"] = map[string]string{"aggregateByLocation": "COUNTRY", "aggregatedByTimePeriod": "DAILY"}
	case amazonListings:
		// Its column names follow the store's language otherwise.
		body["reportOptions"] = map[string]string{"preferredReportDocumentLocale": "en_US"}
	}
	if !spec.Start.IsZero() {
		body["dataStartTime"], body["dataEndTime"] = amazonTime(spec.Start), amazonTime(spec.End.Add(-time.Second))
	}
	var answer struct {
		ReportID string `json:"reportId"`
	}
	if err := c.call(ctx, "createReport", http.MethodPost, "/reports/2021-06-30/reports", nil, body, amazonReportRoles[spec.Type], &answer); err != nil {
		return "", err
	}
	if answer.ReportID == "" {
		return "", fmt.Errorf("amazon createReport: the answer has no report id")
	}
	return answer.ReportID, nil
}

// awaitReport polls a report until Amazon has built it and returns its
// document's id and how it ended: DONE, CANCELLED without a document, or
// refused, FATAL when Amazon failed it and TIMEOUT when it took longer than
// amazonReportWait. Any other error has no status.
func (c *amazonClient) awaitReport(ctx context.Context, spec amazonReportSpec, id string) (doc, status string, err error) {
	deadline := time.Now().Add(amazonReportWait)
	defer reportWait(ctx)()
	for {
		var r struct {
			ProcessingStatus string `json:"processingStatus"`
			ReportDocumentID string `json:"reportDocumentId"`
		}
		if err := c.call(ctx, "getReport", http.MethodGet, "/reports/2021-06-30/reports/"+url.PathEscape(id), nil, nil, nil, &r); err != nil {
			return "", "", err
		}
		switch r.ProcessingStatus {
		case "DONE":
			if r.ReportDocumentID == "" {
				return "", "", fmt.Errorf("amazon report %s is done without a document", id)
			}
			return r.ReportDocumentID, r.ProcessingStatus, nil
		case "CANCELLED":
			return "", r.ProcessingStatus, nil
		case "FATAL":
			why := ""
			if r.ReportDocumentID != "" {
				if reader, path, err := c.reportDocument(ctx, spec.Type, r.ReportDocumentID); err == nil {
					why = reader.errorDocument(ctx, "getReportDocument", path)
				}
			}
			return "", r.ProcessingStatus, refused(nil, "Amazon could not build the report %s%s; Helix will retry", spec, amazonBecause(why))
		case "IN_QUEUE", "IN_PROGRESS":
		default:
			return "", "", fmt.Errorf("amazon report %s has status %q", id, r.ProcessingStatus)
		}
		if time.Now().After(deadline) {
			return "", "TIMEOUT", refused(nil, "Amazon took over %s to build the report %s; Helix will retry", amazonReportWait, spec)
		}
		if err := amazonSleep(ctx, amazonPoll); err != nil {
			return "", "", err
		}
	}
}

func amazonBecause(why string) string {
	if why == "" {
		return ""
	}
	return " (" + why + ")"
}

// errorDocument is the start of an error document's text, best-effort: a
// failure's words, never needed to fail it.
func (c *amazonClient) errorDocument(ctx context.Context, op, path string) string {
	var buf bytes.Buffer
	err := c.document(ctx, op, path, func(r io.Reader) error {
		_, err := io.Copy(&buf, io.LimitReader(r, 4096))
		return err
	})
	if err != nil {
		return ""
	}
	text := strings.Join(strings.Fields(buf.String()), " ")
	var e struct {
		amazonError
		Details string `json:"errorDetails"`
	}
	switch {
	case json.Unmarshal(buf.Bytes(), &e) != nil:
	case e.Details != "":
		text = e.Details
	case len(e.Errors) > 0:
		text = strings.TrimSpace(e.Errors[0].Message + " " + e.Errors[0].Details)
	}
	if r := []rune(text); len(r) > 300 {
		text = string(r[:300]) + "…"
	}
	return text
}

// documentURL is whether a document's presigned URL may be fetched: https
// on Amazon's S3, or on the Selling Partner API's own host (a stand-in's,
// as configured).
func (c *amazonClient) documentURL(u *url.URL) bool {
	if u.Scheme == "https" && strings.HasSuffix(strings.ToLower(u.Hostname()), ".amazonaws.com") {
		return true
	}
	base, err := url.Parse(c.base)
	return err == nil && u.Scheme == base.Scheme && u.Host == base.Host
}

// reportDocument is where a report's document, or its error document, is,
// and the client that may read it: a VAT report's takes a Restricted Data
// Token for that one document, as the report names buyers.
func (c *amazonClient) reportDocument(ctx context.Context, reportType, doc string) (*amazonClient, string, error) {
	path := "/reports/2021-06-30/documents/" + url.PathEscape(doc)
	if reportType != amazonVATTransactions {
		return c, path, nil
	}
	body := map[string]any{"restrictedResources": []any{map[string]any{"method": http.MethodGet, "path": path}}}
	var answer struct {
		Token string `json:"restrictedDataToken"`
	}
	if err := c.call(ctx, "createRestrictedDataToken", http.MethodPost, "/tokens/2021-03-01/restrictedDataToken", nil, body, amazonReportRoles[reportType], &answer); err != nil {
		return nil, "", err
	}
	if answer.Token == "" {
		return nil, "", fmt.Errorf("amazon createRestrictedDataToken: the answer has no token")
	}
	reader := *c
	reader.restricted = answer.Token
	return &reader, path, nil
}

// document fetches a report's or query's document (op at path gives its
// presigned URL) and hands its bytes, uncompressed and as UTF-8, to read. A
// connection dropped before the answer is asked again (resend); one dropped
// later isn't, as read has taken rows by then.
func (c *amazonClient) document(ctx context.Context, op, path string, read func(io.Reader) error) error {
	var d struct {
		URL                  string `json:"url"`
		DocumentURL          string `json:"documentUrl"`
		CompressionAlgorithm string `json:"compressionAlgorithm"`
	}
	if err := c.call(ctx, op, http.MethodGet, path, nil, nil, nil, &d); err != nil {
		return err
	}
	u, err := url.Parse(cmp.Or(d.URL, d.DocumentURL))
	if err != nil || !c.documentURL(u) {
		return refused(nil, "Amazon gave a document address that isn't Amazon's; Helix will retry")
	}
	var res *http.Response
	for attempt := 0; res == nil; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return amazonStripURL(err)
		}
		if res, err = c.k.files.Do(req); err != nil {
			if err = resend(ctx, req, attempt, err); err != nil {
				return refused(amazonStripURL(err), "could not download an Amazon document; Helix will retry")
			}
		}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return refused(nil, "could not download an Amazon document (HTTP %d); Helix will retry", res.StatusCode)
	}
	body := bufio.NewReaderSize(res.Body, 64<<10)
	var r io.Reader = body
	if magic, _ := body.Peek(2); strings.EqualFold(d.CompressionAlgorithm, "GZIP") || bytes.Equal(magic, []byte{0x1f, 0x8b}) {
		z, err := gzip.NewReader(body)
		if err != nil {
			return refused(err, "could not read an Amazon document; Helix will retry")
		}
		defer z.Close()
		r = z
	}
	if _, params, err := mime.ParseMediaType(res.Header.Get("Content-Type")); err == nil && params["charset"] != "" &&
		!strings.EqualFold(params["charset"], "utf-8") {
		enc, err := htmlindex.Get(params["charset"])
		if err != nil {
			return refused(nil, "Amazon wrote a document in %s, which Foundry can't read", params["charset"])
		}
		r = enc.NewDecoder().Reader(r)
	}
	if err := read(r); err != nil {
		if errors.Is(err, errAmazonSkip) {
			return err
		}
		var refusal *RefusedError
		if errors.As(err, &refusal) {
			return err
		}
		return refused(amazonStripURL(err), "could not read an Amazon document to its end; Helix will retry")
	}
	return nil
}

// errAmazonSkip stops reading a document whose rows another one holds.
var errAmazonSkip = errors.New("amazon: skip the rest of the document")

// errAmazonHeader is a listings report without a column its table is read by.
var errAmazonHeader = errors.New("amazon: the report lacks a column")

// amazonListingsColumn refuses a listings report's row without the column its
// table is read by. Amazon keeps a report it made in another language for up
// to six hours, whatever language the next request names.
func amazonListingsColumn(row map[string]any, column string) error {
	if _, ok := row[column]; ok {
		return nil
	}
	return refused(errAmazonHeader, "Amazon's listings report has no %s column, perhaps as it is in the store's language; Helix will read it again",
		strings.ReplaceAll(column, "_", "-"))
}

// reportRows writes every row of a report's document.
func (c *amazonClient) reportRows(ctx context.Context, reportType, doc string, each func(map[string]any) error) error {
	c, path, err := c.reportDocument(ctx, reportType, doc)
	if err != nil {
		return err
	}
	return c.document(ctx, "getReportDocument", path, func(r io.Reader) error {
		switch reportType {
		case amazonSellerPerformance:
			return amazonPerformanceRows(r, each) // the one JSON report
		case amazonVATTransactions:
			return amazonVATRows(r, each)
		}
		return amazonTSV(r, reportType, each)
	})
}

// amazonAmount is a settlement or VAT report's amount as a number: Amazon
// writes some currencies with a decimal comma. Text it can't read stays as
// it is.
func amazonAmount(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	n, err := strconv.ParseFloat(strings.Replace(s, ",", ".", 1), 64)
	if err != nil {
		return v
	}
	return n
}

// amazonTSV reads one of Amazon's flat files: a header line and a row a
// line, tab-separated with no quoting, perhaps with a byte order mark and
// CRLF line ends. Columns are the header's names in snake case
// (amazon-order-id is amazon_order_id, "Order ID" order_id); an empty value
// is null; buyer details are left out (amazonPersonal). A row with more
// values than the header fails the read; one with fewer has nulls after.
func amazonTSV(r io.Reader, reportType string, each func(map[string]any) error) error {
	lines := bufio.NewReaderSize(r, 1<<20)
	var header []string
	for n := 1; ; n++ {
		line, err := lines.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		text := strings.TrimRight(line, "\r\n")
		if n == 1 {
			text = strings.TrimPrefix(text, "\ufeff")
		}
		switch {
		case text == "" && header == nil && errors.Is(err, io.EOF):
			return nil // an empty document holds no rows
		case text == "":
		case header == nil:
			for _, name := range strings.Split(text, "\t") {
				header = append(header, amazonColumn(name))
			}
		default:
			values := strings.Split(text, "\t")
			if len(values) > len(header) {
				return fmt.Errorf("amazon %s line %d has %d values for %d columns", reportType, n, len(values), len(header))
			}
			row := make(map[string]any, len(header))
			for i, column := range header {
				if column == "" || amazonPersonal(column) {
					continue
				}
				var value any
				if i < len(values) && strings.TrimSpace(values[i]) != "" {
					value = strings.TrimSpace(values[i])
				}
				row[column] = value
			}
			if err := each(row); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

// amazonColumn is a report header's name in snake case.
func amazonColumn(name string) string {
	var b strings.Builder
	gap := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if gap && b.Len() > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r)
			gap = false
			continue
		}
		gap = true
	}
	return b.String()
}

// amazonPersonal says a report column names or locates a buyer: the owner
// keeps no buyer details, so the city and postal code go, while the state
// and country stay.
func amazonPersonal(column string) bool {
	switch column {
	case "ship_city", "ship_postal_code", "ship_phone_number", "customer_name", "rater_email":
		return true
	}
	for _, prefix := range []string{"buyer_", "recipient_", "bill_", "ship_address"} {
		if strings.HasPrefix(column, prefix) {
			return true
		}
	}
	return false
}

// amazonReport is one report getReports lists.
type amazonReport struct {
	ReportID         string    `json:"reportId"`
	ReportDocumentID string    `json:"reportDocumentId"`
	ProcessingStatus string    `json:"processingStatus"`
	CreatedTime      time.Time `json:"createdTime"`
}

// amazonListMarketplaces is the most marketplaces getReports takes in a call;
// createReport takes 25, more than any region has.
const amazonListMarketplaces = 10

// listReports lists the reports of type done since since, for the
// marketplaces, newest first, each once: a report of marketplaces two calls
// name is in both answers. Every page after the first sends its token alone,
// as Amazon requires.
func (c *amazonClient) listReports(ctx context.Context, reportType string, marketplaces []string, since time.Time) ([]amazonReport, error) {
	var out []amazonReport
	seen := map[string]bool{}
	for some := range slices.Chunk(marketplaces, amazonListMarketplaces) {
		query := url.Values{"reportTypes": {reportType}, "processingStatuses": {"DONE"}, "pageSize": {"100"},
			"createdSince": {amazonTime(since)}, "marketplaceIds": {strings.Join(some, ",")}}
		for {
			var page struct {
				Reports   []amazonReport `json:"reports"`
				NextToken string         `json:"nextToken"`
			}
			if err := c.call(ctx, "getReports", http.MethodGet, "/reports/2021-06-30/reports", query, nil, amazonReportRoles[reportType], &page); err != nil {
				return nil, err
			}
			for _, report := range page.Reports {
				if !seen[report.ReportID] {
					seen[report.ReportID] = true
					out = append(out, report)
				}
			}
			if page.NextToken == "" {
				break
			}
			query = url.Values{"nextToken": {page.NextToken}}
		}
	}
	slices.SortStableFunc(out, func(a, b amazonReport) int { return b.CreatedTime.Compare(a.CreatedTime) })
	return out, nil
}

// settlements writes the lines of every settlement report done since since,
// newest first, skipping reports in read (and adding the ones it reads,
// when read isn't nil) and a report of a settlement a newer report already
// gave. A settlement's line 0 is its summary row (its period, deposit date
// and total); its other lines follow in the file's order, which never
// changes: Amazon writes a settlement's report once.
func (r *amazonRead) settlements(ctx context.Context, since time.Time, read map[string]time.Time, write func(map[string]any) error) error {
	reports, err := r.client.listReports(ctx, amazonSettlements, r.ids(), since)
	if err != nil {
		return err
	}
	settled := map[string]bool{}
	for _, report := range reports {
		if _, done := read[report.ReportID]; done || report.ReportDocumentID == "" {
			continue
		}
		var id string
		line := 0
		err := r.client.reportRows(ctx, amazonSettlements, report.ReportDocumentID, func(row map[string]any) error {
			if line == 0 {
				id, _ = row["settlement_id"].(string)
				if id == "" {
					return fmt.Errorf("amazon settlement report %s has no settlement id", report.ReportID)
				}
				if settled[id] {
					return errAmazonSkip
				}
				settled[id] = true
			}
			row["settlement_id"], row["line"], row["report_id"] = id, line, report.ReportID
			for _, column := range []string{"amount", "total_amount"} {
				if v, ok := row[column]; ok {
					row[column] = amazonAmount(v)
				}
			}
			line++
			return write(row)
		})
		if err != nil && !errors.Is(err, errAmazonSkip) {
			return err
		}
		if read != nil {
			read[report.ReportID] = report.CreatedTime
		}
	}
	return nil
}

// amazonTransactionPage is one page of listTransactions.
type amazonTransactionsAnswer struct {
	Transactions []map[string]any `json:"transactions"`
	NextToken    string           `json:"nextToken"`
}

func amazonTransactionPage(raw []byte) (amazonTransactionsAnswer, error) {
	var answer struct {
		Payload amazonTransactionsAnswer `json:"payload"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	err := decoder.Decode(&answer)
	return answer.Payload, err
}

// amazonFinanceFloor is the earliest time a Finances list is asked for at
// now: listTransactions refuses a postedAfter over two years back ("Start
// date cannot be before 2 years from now") and listFinancialEventGroups
// keeps groups for the past two years only. It is two years back as
// either calendar years or 730 days, whichever is later (a 29 February
// between them makes them differ), and a day more: a window's later pages
// send the same start while the read goes on, and Amazon may count days
// in the marketplace's own time zone.
func amazonFinanceFloor(now time.Time) time.Time {
	return maxTime(now.AddDate(-2, 0, 1), now.AddDate(0, 0, -729)).UTC().Truncate(time.Second)
}

// transactions writes every transaction posted from from to to, 179 days a
// call (a wider range answers nothing), each page until Amazon gives no
// token: a page may be empty with more after it. from is no earlier than
// Amazon lists (amazonFinanceFloor of to). The marketplace isn't sent,
// since that leaves out the US store's seller-fulfilled orders; a
// transaction of a marketplace the connector doesn't read is left out here.
func (r *amazonRead) transactions(ctx context.Context, from, to time.Time, write func(map[string]any) error) error {
	return r.listTransactions(ctx, from, to, amazonTransactionRows, write)
}

// breakdowns writes every breakdown of the transactions posted from from to
// to (amazonBreakdownRows), as transactions reads them.
func (r *amazonRead) breakdowns(ctx context.Context, from, to time.Time, write func(map[string]any) error) error {
	return r.listTransactions(ctx, from, to, amazonBreakdownRows, write)
}

// listTransactions writes rowsOf each transaction posted from from to to
// that the read keeps.
func (r *amazonRead) listTransactions(ctx context.Context, from, to time.Time, rowsOf func(map[string]any) []map[string]any,
	write func(map[string]any) error) error {
	from = maxTime(from, amazonFinanceFloor(to))
	to = minTime(to, time.Now().Add(-3*time.Minute))
	for _, w := range amazonWindows(from, to, 179) {
		query := url.Values{"postedAfter": {amazonTime(w[0])}, "postedBefore": {amazonTime(w[1])}}
		for {
			status, raw, err := r.client.do(ctx, "listTransactions", http.MethodGet, "/finances/2024-06-19/transactions", query, nil)
			if err != nil {
				return err
			}
			if err := amazonRefusal("listTransactions", status, raw, []string{amazonRoleFinance}); err != nil {
				return err
			}
			page, err := amazonTransactionPage(raw)
			if err != nil {
				return fmt.Errorf("decode amazon transactions: %w", err)
			}
			for _, tx := range page.Transactions {
				head := amazonTransactionRows(tx)
				if head == nil {
					return fmt.Errorf("amazon listed a transaction without a transactionId")
				}
				if !r.reads(head[0]) {
					continue
				}
				for _, row := range rowsOf(tx) {
					if err := write(row); err != nil {
						return err
					}
				}
			}
			if page.NextToken == "" {
				break
			}
			query.Set("nextToken", page.NextToken)
		}
	}
	return nil
}

// reads is whether the read keeps a transaction: one of no marketplace, or
// of a marketplace it reads (so marketplace_id always names a row of
// marketplaces).
func (r *amazonRead) reads(tx map[string]any) bool {
	m, _ := tx["marketplace_id"].(string)
	return m == "" || slices.ContainsFunc(r.marketplaces, func(o amazonMarketplace) bool { return o.ID == m })
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// amazonTransactionRows are a transaction's rows: line 0 the transaction
// (its type, status, posting, total, marketplace and the ids it relates
// to, lifted to columns: order_id, settlement_id, financial_event_group_id
// and the rest) and a line per item after it (its total, product and
// quantity). Breakdowns, contexts and related ids stay as JSON. Nil for a
// transaction without an id.
func amazonTransactionRows(tx map[string]any) []map[string]any {
	id, _ := tx["transactionId"].(string)
	if id == "" {
		return nil
	}
	amount, currency := amazonMoney(tx["totalAmount"])
	market, _ := tx["marketplaceDetails"].(map[string]any)
	meta, _ := tx["sellingPartnerMetadata"].(map[string]any)
	marketplace := cmp.Or(amazonString(market["marketplaceId"]), amazonString(meta["marketplaceId"]))
	head := map[string]any{"transaction_id": id, "line": 0, "transaction_type": tx["transactionType"], "transaction_status": tx["transactionStatus"],
		"description": tx["description"], "posted_date": tx["postedDate"], "total_amount": amount, "currency": currency,
		"marketplace_id": amazonNullable(marketplace), "marketplace_name": market["marketplaceName"], "account_type": meta["accountType"],
		"related_identifiers": tx["relatedIdentifiers"], "breakdowns": tx["breakdowns"], "contexts": tx["contexts"]}
	for _, name := range []string{"order_id", "shipment_id", "financial_event_group_id", "refund_id", "invoice_id", "disbursement_id",
		"transfer_id", "deferred_transaction_id", "release_transaction_id", "settlement_id"} {
		head[name] = nil
	}
	ids, _ := tx["relatedIdentifiers"].([]any)
	for _, raw := range ids {
		r, _ := raw.(map[string]any)
		if name := strings.ToLower(amazonString(r["relatedIdentifierName"])); name != "" {
			head[name] = r["relatedIdentifierValue"]
		}
	}
	rows := []map[string]any{head}
	items, _ := tx["items"].([]any)
	for i, raw := range items {
		item, _ := raw.(map[string]any)
		amount, currency := amazonMoney(item["totalAmount"])
		row := map[string]any{"transaction_id": id, "line": i + 1, "posted_date": tx["postedDate"], "marketplace_id": amazonNullable(marketplace),
			"description": item["description"], "total_amount": amount, "currency": currency, "related_identifiers": item["relatedIdentifiers"],
			"breakdowns": item["breakdowns"], "contexts": item["contexts"], "sku": nil, "asin": nil, "quantity": nil, "fulfillment_network": nil}
		contexts, _ := item["contexts"].([]any)
		for _, raw := range contexts {
			ctx, _ := raw.(map[string]any)
			if ctx["contextType"] != "ProductContext" {
				continue
			}
			row["sku"], row["asin"], row["quantity"], row["fulfillment_network"] = ctx["sku"], ctx["asin"], ctx["quantityShipped"], ctx["fulfillmentNetwork"]
		}
		rows = append(rows, row)
	}
	return rows
}

// amazonMoney is a Currency object's amount and code.
func amazonMoney(v any) (any, any) {
	m, _ := v.(map[string]any)
	return m["currencyAmount"], m["currencyCode"]
}

func amazonString(v any) string {
	s, _ := v.(string)
	return s
}

func amazonNullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// amazonEventGroup is one financial event group: a payout.
type amazonEventGroup struct {
	FinancialEventGroupID    string         `json:"FinancialEventGroupId"`
	ProcessingStatus         string         `json:"ProcessingStatus"`
	FundTransferStatus       string         `json:"FundTransferStatus"`
	OriginalTotal            map[string]any `json:"OriginalTotal"`
	ConvertedTotal           map[string]any `json:"ConvertedTotal"`
	FundTransferDate         string         `json:"FundTransferDate"`
	TraceID                  string         `json:"TraceId"`
	AccountTail              string         `json:"AccountTail"`
	BeginningBalance         map[string]any `json:"BeginningBalance"`
	FinancialEventGroupStart string         `json:"FinancialEventGroupStart"`
	FinancialEventGroupEnd   string         `json:"FinancialEventGroupEnd"`
}

type amazonEventGroupsAnswer struct {
	Payload struct {
		FinancialEventGroupList []amazonEventGroup `json:"FinancialEventGroupList"`
		NextToken               string             `json:"NextToken"`
	} `json:"payload"`
}

func amazonEventGroupPage(raw []byte) (amazonEventGroupsAnswer, error) {
	var answer amazonEventGroupsAnswer
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	err := decoder.Decode(&answer)
	return answer, err
}

func amazonEventGroupRow(g amazonEventGroup) map[string]any {
	original, originalCurrency := amazonV0Money(g.OriginalTotal)
	converted, convertedCurrency := amazonV0Money(g.ConvertedTotal)
	balance, balanceCurrency := amazonV0Money(g.BeginningBalance)
	return map[string]any{"financial_event_group_id": g.FinancialEventGroupID, "processing_status": amazonNullable(g.ProcessingStatus),
		"fund_transfer_status": amazonNullable(g.FundTransferStatus), "original_total": original, "original_currency": originalCurrency,
		"converted_total": converted, "converted_currency": convertedCurrency, "fund_transfer_date": amazonNullable(g.FundTransferDate),
		"trace_id": amazonNullable(g.TraceID), "account_tail": amazonNullable(g.AccountTail), "beginning_balance": balance,
		"beginning_balance_currency": balanceCurrency, "group_start": amazonNullable(g.FinancialEventGroupStart),
		"group_end": amazonNullable(g.FinancialEventGroupEnd)}
}

// amazonV0Money is a Finances v0 Currency's amount and code.
func amazonV0Money(m map[string]any) (any, any) { return m["CurrencyAmount"], m["CurrencyCode"] }

// eventGroups writes every payout started from from to to, 179 days a
// call, from no earlier than Amazon keeps them (amazonFinanceFloor of to):
// Amazon documents that a request for groups over two years back answers
// nothing.
func (r *amazonRead) eventGroups(ctx context.Context, from, to time.Time, write func(map[string]any) error) error {
	from = maxTime(from, amazonFinanceFloor(to))
	to = minTime(to, time.Now().Add(-3*time.Minute))
	for _, w := range amazonWindows(from, to, 179) {
		query := url.Values{"MaxResultsPerPage": {"100"}, "FinancialEventGroupStartedAfter": {amazonTime(w[0])},
			"FinancialEventGroupStartedBefore": {amazonTime(w[1])}}
		for {
			status, raw, err := r.client.do(ctx, "listFinancialEventGroups", http.MethodGet, "/finances/v0/financialEventGroups", query, nil)
			if err != nil {
				return err
			}
			if err := amazonRefusal("listFinancialEventGroups", status, raw, []string{amazonRoleFinance}); err != nil {
				return err
			}
			page, err := amazonEventGroupPage(raw)
			if err != nil {
				return fmt.Errorf("decode amazon financial event groups: %w", err)
			}
			for _, g := range page.Payload.FinancialEventGroupList {
				if g.FinancialEventGroupID == "" {
					return fmt.Errorf("amazon listed a financial event group without an id")
				}
				if err := write(amazonEventGroupRow(g)); err != nil {
					return err
				}
			}
			if page.Payload.NextToken == "" {
				break
			}
			query.Set("NextToken", page.Payload.NextToken)
		}
	}
	return nil
}

// amazonInventorySummary is one SKU's FBA inventory in a marketplace.
type amazonInventorySummary struct {
	ASIN             string `json:"asin"`
	FnSku            string `json:"fnSku"`
	SellerSku        string `json:"sellerSku"`
	Condition        string `json:"condition"`
	ProductName      string `json:"productName"`
	LastUpdatedTime  string `json:"lastUpdatedTime"`
	TotalQuantity    any    `json:"totalQuantity"`
	InventoryDetails struct {
		FulfillableQuantity      any            `json:"fulfillableQuantity"`
		InboundWorkingQuantity   any            `json:"inboundWorkingQuantity"`
		InboundShippedQuantity   any            `json:"inboundShippedQuantity"`
		InboundReceivingQuantity any            `json:"inboundReceivingQuantity"`
		ReservedQuantity         map[string]any `json:"reservedQuantity"`
		ResearchingQuantity      map[string]any `json:"researchingQuantity"`
		UnfulfillableQuantity    map[string]any `json:"unfulfillableQuantity"`
	} `json:"inventoryDetails"`
}

type amazonInventoryAnswer struct {
	Payload struct {
		InventorySummaries []amazonInventorySummary `json:"inventorySummaries"`
	} `json:"payload"`
	Pagination struct {
		NextToken string `json:"nextToken"`
	} `json:"pagination"`
}

func amazonInventoryPage(raw []byte) (amazonInventoryAnswer, error) {
	var answer amazonInventoryAnswer
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	err := decoder.Decode(&answer)
	return answer, err
}

func amazonInventoryRow(marketplace string, s amazonInventorySummary) map[string]any {
	d := s.InventoryDetails
	return map[string]any{"marketplace_id": marketplace, "seller_sku": s.SellerSku, "asin": amazonNullable(s.ASIN), "fn_sku": amazonNullable(s.FnSku),
		"product_name": amazonNullable(s.ProductName), "condition": amazonNullable(s.Condition), "total_quantity": s.TotalQuantity,
		"last_updated_time": amazonNullable(s.LastUpdatedTime), "fulfillable_quantity": d.FulfillableQuantity,
		"inbound_working_quantity": d.InboundWorkingQuantity, "inbound_shipped_quantity": d.InboundShippedQuantity,
		"inbound_receiving_quantity": d.InboundReceivingQuantity, "reserved_quantity": d.ReservedQuantity["totalReservedQuantity"],
		"pending_customer_order_quantity": d.ReservedQuantity["pendingCustomerOrderQuantity"],
		"pending_transshipment_quantity":  d.ReservedQuantity["pendingTransshipmentQuantity"],
		"fc_processing_quantity":          d.ReservedQuantity["fcProcessingQuantity"],
		"researching_quantity":            d.ResearchingQuantity["totalResearchingQuantity"],
		"unfulfillable_quantity":          d.UnfulfillableQuantity["totalUnfulfillableQuantity"]}
}

// inventory writes every marketplace's FBA inventory, a SKU a row.
func (r *amazonRead) inventory(ctx context.Context, write func(map[string]any) error) error {
	for _, m := range r.marketplaces {
		query := url.Values{"details": {"true"}, "granularityType": {"Marketplace"}, "granularityId": {m.ID}, "marketplaceIds": {m.ID}}
		for {
			status, raw, err := r.client.do(ctx, "getInventorySummaries", http.MethodGet, "/fba/inventory/v1/summaries", query, nil)
			if err != nil {
				return err
			}
			if err := amazonRefusal("getInventorySummaries", status, raw, []string{amazonRoleFulfillment}); err != nil {
				return err
			}
			page, err := amazonInventoryPage(raw)
			if err != nil {
				return fmt.Errorf("decode amazon inventory: %w", err)
			}
			for _, s := range page.Payload.InventorySummaries {
				if s.SellerSku == "" {
					return fmt.Errorf("amazon listed inventory without a seller SKU")
				}
				if err := write(amazonInventoryRow(m.ID, s)); err != nil {
					return err
				}
			}
			if page.Pagination.NextToken == "" {
				break
			}
			query.Set("nextToken", page.Pagination.NextToken)
		}
	}
	return nil
}

// catalog writes the catalog item of every ASIN each marketplace's
// listings report names, 20 a call: the listings report the listings
// table read in the last 6 hours, else a new one, as when that one has no
// ASINs' column. An ASIN the catalog
// doesn't hold has no row.
func (r *amazonRead) catalog(ctx context.Context, now time.Time, write func(map[string]any) error) error {
	for _, m := range r.marketplaces {
		reports, err := r.client.listReports(ctx, amazonListings, []string{m.ID}, now.Add(-6*time.Hour))
		if err != nil {
			return err
		}
		var asins []string
		seen := map[string]struct{}{}
		collect := func(_ amazonReportSpec, row map[string]any) error {
			if err := amazonListingsColumn(row, "asin1"); err != nil {
				return err
			}
			if asin, _ := row["asin1"].(string); asin != "" {
				if _, dup := seen[asin]; !dup {
					seen[asin] = struct{}{}
					asins = append(asins, asin)
				}
			}
			return nil
		}
		listed := len(reports) > 0 && reports[0].ReportDocumentID != ""
		if listed {
			err = r.client.reportRows(ctx, amazonListings, reports[0].ReportDocumentID, func(row map[string]any) error { return collect(amazonReportSpec{}, row) })
		}
		// Another of the seller's apps may have asked for that one, in its own language.
		if !listed || errors.Is(err, errAmazonHeader) {
			err = r.reports(ctx, []amazonReportSpec{{Type: amazonListings, Marketplaces: []string{m.ID}}}, collect)
		}
		if err != nil {
			return err
		}
		for chunk := range slices.Chunk(asins, 20) {
			query := url.Values{"identifiers": {strings.Join(chunk, ",")}, "identifiersType": {"ASIN"}, "marketplaceIds": {m.ID},
				"includedData": {"summaries,relationships"}, "pageSize": {"20"}}
			var page struct {
				Items []struct {
					ASIN      string `json:"asin"`
					Summaries []struct {
						MarketplaceID         string         `json:"marketplaceId"`
						ItemName              any            `json:"itemName"`
						Brand                 any            `json:"brand"`
						Manufacturer          any            `json:"manufacturer"`
						ModelNumber           any            `json:"modelNumber"`
						Color                 any            `json:"color"`
						Size                  any            `json:"size"`
						Style                 any            `json:"style"`
						ItemClassification    any            `json:"itemClassification"`
						BrowseClassification  map[string]any `json:"browseClassification"`
						WebsiteDisplayGroupNm any            `json:"websiteDisplayGroupName"`
					} `json:"summaries"`
					Relationships []struct {
						MarketplaceID string `json:"marketplaceId"`
						Relationships []struct {
							ParentAsins []string `json:"parentAsins"`
						} `json:"relationships"`
					} `json:"relationships"`
				} `json:"items"`
			}
			if err := r.client.call(ctx, "searchCatalogItems", http.MethodGet, "/catalog/2022-04-01/items", query, nil, []string{amazonRoleListing}, &page); err != nil {
				return err
			}
			for _, item := range page.Items {
				if item.ASIN == "" {
					continue
				}
				row := map[string]any{"marketplace_id": m.ID, "asin": item.ASIN, "item_name": nil, "brand": nil, "manufacturer": nil,
					"model_number": nil, "color": nil, "size": nil, "style": nil, "item_classification": nil, "browse_classification": nil,
					"website_display_group": nil, "parent_asins": nil}
				for _, s := range item.Summaries {
					if s.MarketplaceID != m.ID {
						continue
					}
					row["item_name"], row["brand"], row["manufacturer"], row["model_number"] = s.ItemName, s.Brand, s.Manufacturer, s.ModelNumber
					row["color"], row["size"], row["style"], row["item_classification"] = s.Color, s.Size, s.Style, s.ItemClassification
					row["browse_classification"], row["website_display_group"] = s.BrowseClassification["displayName"], s.WebsiteDisplayGroupNm
				}
				var parents []string
				for _, rel := range item.Relationships {
					if rel.MarketplaceID != m.ID {
						continue
					}
					for _, x := range rel.Relationships {
						parents = append(parents, x.ParentAsins...)
					}
				}
				if len(parents) > 0 {
					slices.Sort(parents)
					row["parent_asins"] = slices.Compact(parents)
				}
				if err := write(row); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
