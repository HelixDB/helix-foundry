package connector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

// shopifyThrottleFloor is the least a throttled query waits before it is
// asked again, as Shopify advises; tests lift it.
var shopifyThrottleFloor = time.Second

// shopifyTokenMargin is how long before it runs out a held token is
// asked for again, so a read never starts on one about to expire.
const shopifyTokenMargin = 5 * time.Minute

// shopifyToken is a client credentials token and when it runs out.
type shopifyToken struct {
	value   string
	expires time.Time
}

// shopifyClient is one read's requests to a store.
type shopifyClient struct {
	k      *shopifyKind
	s      ShopifySettings
	base   string
	secret string
	// scopes are the app's granted access scopes, from identity.
	scopes []string
	// warned says the store answered with another API version once.
	warned *atomic.Bool
}

func (k *shopifyKind) client(src Source) (*shopifyClient, error) {
	s, err := k.settings(src)
	if err != nil {
		return nil, err
	}
	return &shopifyClient{k: k, s: s, base: strings.ReplaceAll(k.stores, shopifyTemplate, s.name()),
		secret: strings.TrimSpace(src.Secret), warned: &atomic.Bool{}}, nil
}

// tokenKey keys a store and app's tokens by the secret's hash, never the secret.
func (c *shopifyClient) tokenKey() string {
	sum := sha256.Sum256([]byte(c.secret))
	return c.s.Shop + "\x00" + c.s.ClientID + "\x00" + hex.EncodeToString(sum[:])
}

// token is the access token to send: the custom app's own, or a client
// credentials token the process holds for this store, app and secret,
// else a new one. stale, a token Shopify just refused, is never handed
// out again.
func (c *shopifyClient) token(ctx context.Context, stale string) (string, error) {
	if c.s.ClientID == "" {
		return c.secret, nil
	}
	key := c.tokenKey()
	t := c.k.tokens
	t.mu.Lock()
	held, ok := t.held[key]
	t.mu.Unlock()
	if ok && held.value != stale && time.Until(held.expires) > shopifyTokenMargin {
		return held.value, nil
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {c.s.ClientID}, "client_secret": {c.secret}}
	status, body, err := fetch(ctx, c.k.http, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, c.base+"/admin/oauth/access_token", strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Accept", "application/json")
			readOnly(req) // a token exchange changes nothing
		}
		return req, err
	})
	if err != nil {
		return "", refused(shopifyCause(err), "could not reach Shopify at %s; check the store and try again", c.s.Shop)
	}
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.AccessToken == "" {
		return "", c.tokenRefused(status, body)
	}
	expires := time.Now().Add(time.Duration(answer.ExpiresIn) * time.Second)
	if answer.ExpiresIn <= 0 {
		expires = time.Now().Add(time.Hour)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, v := range t.held { // a process's tokens stay few: drop the ones run out
		if time.Now().After(v.expires) {
			delete(t.held, k)
		}
	}
	t.held[key] = shopifyToken{value: answer.AccessToken, expires: expires}
	return answer.AccessToken, nil
}

// tokenRefused words the token endpoint's refusal by the OAuth error it
// names (for a wrong secret, an HTML page saying "Oauth error
// invalid_request: Missing or invalid client secret"): a Client ID or
// secret Shopify doesn't know is a rejected credential; an app of another
// organization, or not installed on the store, is a setup to fix, not a
// credential to enter again.
func (c *shopifyClient) tokenRefused(status int, body []byte) error {
	text := strings.ToLower(string(body))
	switch {
	case strings.Contains(text, "shop_not_permitted"):
		return refused(nil, "the app must belong to the same Shopify organization as %s: create it in the Dev Dashboard "+
			"(dev.shopify.com) of the organization that owns the store", c.s.Shop)
	case strings.Contains(text, "app_not_installed"):
		return refused(nil, "install the app on %s from the Dev Dashboard, then test again", c.s.Shop)
	case strings.Contains(text, "invalid_client") || strings.Contains(text, "application_cannot_be_found") ||
		strings.Contains(text, "invalid client secret") || status == http.StatusUnauthorized:
		return rejectedCredential("Shopify", nil, "Shopify refused the Client ID or secret: copy both from the app's "+
			"Settings in the Dev Dashboard")
	case status == http.StatusNotFound:
		return refused(nil, "there is no Shopify store at %s: check its myshopify.com domain", c.s.Shop)
	case status == http.StatusTooManyRequests || status >= 500:
		return refused(nil, "Shopify could not give the app a token (HTTP %d); Helix will retry", status)
	}
	return refused(nil, "Shopify refused the app a token (HTTP %d): check the Client ID and secret, and that the app is "+
		"installed on %s", status, c.s.Shop)
}

// shopifyCause is err without the URL a *url.Error names, so no
// signed address reaches a refusal.
func shopifyCause(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}

// shopifyQueryError is the errors of a GraphQL answer: each one's message
// and code (THROTTLED, ACCESS_DENIED, …).
type shopifyQueryError struct{ Errors []shopifyGraphQLError }

// shopifyGraphQLError is one error of a GraphQL answer.
type shopifyGraphQLError struct {
	Message    string `json:"message"`
	Extensions struct {
		Code              string `json:"code"`
		RetryAfterSeconds int64  `json:"retryAfterSeconds"`
	} `json:"extensions"`
}

func (e *shopifyQueryError) Error() string {
	var messages []string
	for _, item := range e.Errors {
		messages = append(messages, item.Message)
	}
	return strings.Join(messages, "; ")
}

// has says an error has code, or a message containing text.
func (e *shopifyQueryError) has(code, text string) bool {
	return slices.ContainsFunc(e.Errors, func(item shopifyGraphQLError) bool {
		return code != "" && item.Extensions.Code == code || text != "" && strings.Contains(item.Message, text)
	})
}

// notApproved says Shopify refused protected customer data.
func (e *shopifyQueryError) notApproved() bool { return e.has("", "not approved to access") }

// shopifyProtected is the reason tables Shopify withholds protected
// customer data from are unavailable.
const shopifyProtected = "the app isn't approved for protected customer data: in the Dev Dashboard, open the app's " +
	"Settings › Access requests › Protected customer data, click Manage, and request access"

// shopifyBulkOff is why Shopify refuses the app a bulk read: a Dev
// Dashboard app enables bulk queries, and Shopify turns them off again once
// the app goes weeks without one.
const shopifyBulkOff = "Shopify refused the app bulk queries, which Helix reads the store with: in the Dev Dashboard, " +
	"open the app's Settings › Access requests and click Enable bulk queries (Shopify turns them off when the app " +
	"goes weeks without one), then try again"

// bulkOff says Shopify refused the app bulk operations: the mutation that
// starts one is denied, as any field the app may not use.
func (e *shopifyQueryError) bulkOff() bool {
	return slices.ContainsFunc(e.Errors, func(item shopifyGraphQLError) bool {
		return item.Extensions.Code == "ACCESS_DENIED" && strings.Contains(item.Message, "bulkOperationRunQuery")
	})
}

// shopifyBulkProbe is the smallest bulk read: the store's locations' ids.
// A test starts it to learn whether the app may run bulk reads at all.
const shopifyBulkProbe = "{ locations { edges { node { id } } } }"

// bulkAllowed starts shopifyBulkProbe, and refuses with shopifyBulkOff
// when Shopify denies the app bulk reads. A probe refused for anything
// else (an app already running five) passes: it isn't access. The read it
// starts ends on its own in moments.
func (c *shopifyClient) bulkAllowed(ctx context.Context) error {
	err := c.graphql(ctx, "mutation Probe($query: String!) { bulkOperationRunQuery(query: $query) { bulkOperation { id } "+
		"userErrors { message } } }", map[string]any{"query": shopifyBulkProbe}, nil)
	if qe := (*shopifyQueryError)(nil); errors.As(err, &qe) && qe.bulkOff() {
		return refused(nil, "%s", shopifyBulkOff)
	}
	return err
}

// shopifyUnsure is a mutation Shopify answered with a server error: it may
// have taken effect (a bulk read started), so it isn't sent again unasked.
type shopifyUnsure struct{ status int }

func (e *shopifyUnsure) Error() string {
	return fmt.Sprintf("shopify: HTTP %d to a mutation", e.status)
}

// graphql sends one query with its variables and decodes its data into out.
// A throttled query (Shopify answers HTTP 200 THROTTLED, not 429) waits
// until the cost it asked for is restored; a 429 or an outage is retried,
// except an outage's answer to a mutation, which comes back as a
// *shopifyUnsure in a refusal; a connection that dropped is retried too
// (resend), unless it carried a mutation; a refused token is asked for again
// once (a client credentials token may be revoked within its day); every
// other HTTP refusal is worded with its fix. Errors in the answer come back
// as a *shopifyQueryError in a refusal.
func (c *shopifyClient) graphql(ctx context.Context, query string, variables map[string]any, out any) error {
	return c.graphqlAt(ctx, shopifyVersion, query, variables, out)
}

// graphqlAt is graphql at another version of the API.
func (c *shopifyClient) graphqlAt(ctx context.Context, version, query string, variables map[string]any, out any) error {
	payload, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	mutation := strings.HasPrefix(query, "mutation ")
	stale := ""
	for attempt := 0; ; attempt++ {
		token, err := c.token(ctx, stale)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/admin/api/"+version+"/graphql.json",
			bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header = http.Header{"X-Shopify-Access-Token": {token}, "Content-Type": {"application/json"},
			"Accept": {"application/json"}}
		if !mutation {
			readOnly(req)
		}
		res, err := c.k.http.Do(req)
		if err != nil {
			if err = resend(ctx, req, attempt, err); err == nil {
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return refused(shopifyCause(err), "could not reach Shopify at %s; check the store and try again", c.s.Shop)
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, maxPageBytes))
		res.Body.Close()
		if err != nil {
			if err = resend(ctx, req, attempt, err); err == nil {
				continue
			}
			return refused(shopifyCause(err), "could not read Shopify's answer; Helix will retry")
		}
		if v := res.Header.Get("X-Shopify-API-Version"); v != "" && v != version && c.warned.CompareAndSwap(false, true) {
			log.From(ctx).Warn("shopify: the store answered with another API version than asked", "asked", version, "served", v)
		}
		retryAfter := res.Header.Get("Retry-After")
		switch status := res.StatusCode; {
		case status == http.StatusUnauthorized && c.s.ClientID != "" && stale == "":
			stale = token
			continue
		case status == http.StatusUnauthorized && c.s.ClientID != "":
			return rejectedCredential("Shopify", nil, "Shopify refused the app's token: the app was uninstalled from %s, "+
				"or its secret was rotated; enter the Client secret again", c.s.Shop)
		case status == http.StatusUnauthorized:
			return rejectedCredential("Shopify", nil, "Shopify rejected the Admin API access token: it was revoked or the "+
				"app was uninstalled")
		case status == http.StatusPaymentRequired:
			return refused(nil, "the store %s is frozen until its Shopify bill is paid", c.s.Shop)
		case status == http.StatusForbidden:
			return refused(nil, "Shopify refuses API access to %s (marked fraudulent); contact Shopify support", c.s.Shop)
		case status == http.StatusNotFound:
			return refused(nil, "there is no Shopify store at %s: check its myshopify.com domain", c.s.Shop)
		case status == http.StatusLocked:
			return refused(nil, "Shopify locked %s for going over its API limits; contact Shopify support", c.s.Shop)
		case status >= 500 && mutation:
			return refused(&shopifyUnsure{status: status}, "Shopify answered HTTP %d; Helix will retry", status)
		case (status == http.StatusTooManyRequests || status >= 500) && attempt < maxRetries && !longWait(ctx, retryAfter):
			if err := shopifySleep(ctx, retryBackoff(attempt, retryAfter)); err != nil {
				return err
			}
			continue
		case status == http.StatusTooManyRequests:
			return refused(rateLimitOf(res.Header), "Shopify's API rate limit for this app is spent; Helix will retry")
		case status >= 300:
			return refused(nil, "Shopify answered HTTP %d; Helix will retry", status)
		}
		var answer struct {
			Data       json.RawMessage `json:"data"`
			Errors     json.RawMessage `json:"errors"`
			Extensions struct {
				Cost struct {
					Requested float64 `json:"requestedQueryCost"`
					Throttle  struct {
						Available float64 `json:"currentlyAvailable"`
						Restore   float64 `json:"restoreRate"`
					} `json:"throttleStatus"`
				} `json:"cost"`
			} `json:"extensions"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return refused(err, "Shopify's answer could not be read; Helix will retry")
		}
		if len(answer.Errors) > 0 && string(answer.Errors) != "null" {
			qe := &shopifyQueryError{}
			if json.Unmarshal(answer.Errors, &qe.Errors) != nil {
				return refused(nil, "Shopify refused the query; Helix will retry")
			}
			if qe.has("THROTTLED", "") {
				cost := answer.Extensions.Cost
				wait := shopifyThrottleFloor
				if cost.Throttle.Restore > 0 {
					need := max(cost.Requested-cost.Throttle.Available, 0) / cost.Throttle.Restore
					wait = max(wait, time.Duration(math.Ceil(need*1000))*time.Millisecond)
				}
				for _, item := range qe.Errors {
					if item.Extensions.Code == "THROTTLED" && item.Extensions.RetryAfterSeconds > 0 {
						seconds := min(item.Extensions.RetryAfterSeconds, int64(math.MaxInt32))
						wait = max(wait, time.Duration(seconds)*time.Second)
					}
				}
				seconds := strconv.FormatInt(int64(math.Ceil(wait.Seconds())), 10)
				if attempt >= maxRetries || longWait(ctx, seconds) {
					return refused(&RateLimitError{Until: time.Now().Add(wait)}, "Shopify's API rate limit for this app is spent; Helix will retry")
				}
				if err := shopifySleep(ctx, wait); err != nil {
					return err
				}
				continue
			}
			return refused(qe, "Shopify refused the query: %s", qe.Error())
		}
		if out == nil {
			return nil
		}
		decoder := json.NewDecoder(bytes.NewReader(answer.Data))
		decoder.UseNumber()
		if err := decoder.Decode(out); err != nil {
			return refused(err, "Shopify's answer could not be read; Helix will retry")
		}
		return nil
	}
}

// shopifySleep waits d, or until ctx ends.
func shopifySleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// granted says the app was granted scope; a write scope grants its read.
func (c *shopifyClient) granted(scope string) bool {
	return slices.Contains(c.scopes, scope) ||
		strings.HasPrefix(scope, "read_") && slices.Contains(c.scopes, "write_"+strings.TrimPrefix(scope, "read_"))
}

// identity reads the store's details and the app's granted scopes: a
// credential Shopify refuses never reads as an empty store (it answers
// 401), so this proves it.
func (c *shopifyClient) identity(ctx context.Context) (shopifyNode, error) {
	query := "query Identity { shop { id " + shopifyTableNamed("shop").selection(c.granted) +
		" } currentAppInstallation { accessScopes { handle } } }"
	var data struct {
		Shop         shopifyNode `json:"shop"`
		Installation struct {
			Scopes []struct {
				Handle string `json:"handle"`
			} `json:"accessScopes"`
		} `json:"currentAppInstallation"`
	}
	if err := c.graphql(ctx, query, nil, &data); err != nil {
		return nil, err
	}
	if shopifyString(data.Shop["id"]) == "" {
		return nil, refused(nil, "Shopify's answer names no store; Helix will retry")
	}
	c.scopes = c.scopes[:0]
	for _, s := range data.Installation.Scopes {
		c.scopes = append(c.scopes, s.Handle)
	}
	return data.Shop, nil
}

// shopifyLacks is the reason a table is unavailable without scope.
func shopifyLacks(scope string) string {
	return "the app lacks the " + scope + " scope: add it to the app's version in the Dev Dashboard, release it, and " +
		"approve it on the store"
}

// access is why each table can't be read with the app's granted scopes,
// "" for each it may read.
func (c *shopifyClient) access(shop shopifyNode) map[string]string {
	why := map[string]string{}
	need := func(scope string, tables ...string) {
		if c.granted(scope) {
			return
		}
		for _, t := range tables {
			why[t] = shopifyFirst(why[t], shopifyLacks(scope))
		}
	}
	need("read_reports", shopifyReportTables()...)
	need("read_orders", shopifyOrderTables...)
	need("read_returns", "returns", "return_lines")
	need("read_customers", "customers")
	need("read_orders", shopifyCheckoutTables...)
	need("read_products", "products", "product_variants", shopifyVariantComponents)
	need("read_inventory", "inventory_items", "inventory_levels")
	need("read_locations", "locations")
	need("read_inventory_purchase_orders", shopifyPurchaseTables...)
	need("read_inventory_transfers", shopifyTransferTables...)
	need("read_inventory_shipments", shopifyShipmentLines)
	need("read_discounts", "discounts")
	need("read_gift_cards", "gift_cards", shopifyGiftCardTransactions)
	need("read_gift_card_transactions", shopifyGiftCardTransactions)
	if !c.granted("read_shopify_payments") {
		need("read_shopify_payments_accounts", shopifyPaymentsTables...)
	}
	need("read_shopify_payments_payouts", "payouts", "balance_transactions")
	need("read_shopify_payments_disputes", "disputes")
	return why
}

// optional is protected for a query one table alone needs: Shopify's own
// refusal is that table's, while an outage passes, and the test or sync is
// tried again.
func (c *shopifyClient) optional(ctx context.Context, query string) (string, error) {
	reason, err := c.protected(ctx, query)
	if qe := (*shopifyQueryError)(nil); errors.As(err, &qe) {
		if why, alone := oneTables(ctx, err); alone {
			return why, nil
		}
	}
	return reason, err
}

// protected reads one node of query: why Shopify withholds the tables it
// feeds (protected customer data it hasn't approved the app for), or "".
func (c *shopifyClient) protected(ctx context.Context, query string) (string, error) {
	err := c.graphql(ctx, "query Probe { "+query+" }", nil, nil)
	if qe := (*shopifyQueryError)(nil); errors.As(err, &qe) && qe.notApproved() {
		return shopifyProtected, nil
	}
	return "", err
}

// checkouts is why the abandoned checkouts can't be read, or "": Shopify
// asks a permission of the app's user for them besides read_orders.
func (c *shopifyClient) checkouts(ctx context.Context) (string, error) {
	reason, err := c.protected(ctx, "abandonedCheckouts(first: 1) { edges { node { id } } }")
	if qe := (*shopifyQueryError)(nil); errors.As(err, &qe) && qe.has("ACCESS_DENIED", "") {
		return shopifyNoCheckouts, nil
	}
	return reason, err
}

// purchaseOrderAccess is why the purchase orders can't be read, or "".
func (c *shopifyClient) purchaseOrderAccess(ctx context.Context) (string, error) {
	err := c.graphqlAt(ctx, shopifyPurchaseVersion, "query Probe { inventoryPurchaseOrders(first: 1) { nodes { id } } }", nil, nil)
	if qe := (*shopifyQueryError)(nil); errors.As(err, &qe) &&
		(qe.has("ACCESS_DENIED", "") || qe.has("undefinedField", "doesn't exist on type")) {
		return shopifyNoPurchaseOrders, nil
	}
	return "", err
}

// giftCardAccess is why the gift cards can't be read, or "": they are
// protected customer data, and Shopify asks a permission of the app's user.
func (c *shopifyClient) giftCardAccess(ctx context.Context) (string, error) {
	reason, err := c.protected(ctx, "giftCards(first: 1) { edges { node { id } } }")
	if qe := (*shopifyQueryError)(nil); errors.As(err, &qe) && qe.has("ACCESS_DENIED", "") {
		return shopifyNoGiftCards, nil
	}
	return reason, err
}

// firstCustomer reads one customer, a test's look at what Shopify gives of
// customers: why it withholds them, or the customer (nil for none).
func (c *shopifyClient) firstCustomer(ctx context.Context) (string, shopifyNode, error) {
	var data struct {
		Customers struct {
			Edges []struct {
				Node shopifyNode `json:"node"`
			} `json:"edges"`
		} `json:"customers"`
	}
	err := c.graphql(ctx, "query Probe { customers(first: 1, query: \"orders_count:>0\") { edges { node { id firstName "+
		"lastName numberOfOrders defaultEmailAddress { emailAddress } defaultPhoneNumber { phoneNumber } } } } }", nil, &data)
	if qe := (*shopifyQueryError)(nil); errors.As(err, &qe) && qe.notApproved() {
		return shopifyProtected, nil, nil
	}
	if err != nil || len(data.Customers.Edges) == 0 {
		return "", nil, err
	}
	return "", data.Customers.Edges[0].Node, nil
}

// payments is why the payments tables can't be read: a store without
// Shopify Payments has no account.
func (c *shopifyClient) payments(ctx context.Context) (string, error) {
	var data struct {
		Account *struct {
			ID string `json:"id"`
		} `json:"shopifyPaymentsAccount"`
	}
	err := c.graphql(ctx, "query Payments { shopifyPaymentsAccount { id } }", nil, &data)
	if qe := (*shopifyQueryError)(nil); errors.As(err, &qe) && qe.has("ACCESS_DENIED", "") {
		return shopifyLacks("read_shopify_payments_accounts"), nil
	}
	if err != nil {
		return "", err
	}
	if data.Account == nil || data.Account.ID == "" {
		return "the store doesn't use Shopify Payments", nil
	}
	return "", nil
}

var shopifyDecimal = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

// balances reads the account's whole list in one query: a node per
// currency, with the UTC day Shopify answered on and the store, for the rows
// of shopifyBalanceTables. A missing list must never clear the last snapshot,
// so every currency is checked before any is returned.
func (c *shopifyClient) balances(ctx context.Context, shop shopifyNode) ([]shopifyNode, error) {
	if !c.granted("read_shopify_payments") && !c.granted("read_shopify_payments_accounts") {
		return nil, refused(nil, "%s", shopifyLacks("read_shopify_payments_accounts"))
	}
	var data struct {
		Account *struct {
			Balance []struct {
				Amount   string `json:"amount"`
				Currency string `json:"currencyCode"`
			} `json:"balance"`
		} `json:"shopifyPaymentsAccount"`
	}
	err := c.graphql(ctx, "query PaymentsBalances { shopifyPaymentsAccount { balance { amount currencyCode } } }", nil, &data)
	if qe := (*shopifyQueryError)(nil); errors.As(err, &qe) && qe.has("ACCESS_DENIED", "") {
		return nil, refused(err, "%s", shopifyLacks("read_shopify_payments_accounts"))
	}
	if err != nil {
		return nil, err
	}
	if data.Account == nil {
		return nil, refused(nil, "the store doesn't use Shopify Payments")
	}
	if data.Account.Balance == nil {
		return nil, refused(nil, "Shopify returned no balance list; Helix will retry")
	}
	day := time.Now().UTC().Format(time.DateOnly)
	seen := map[string]bool{}
	var out []shopifyNode
	for _, item := range data.Account.Balance {
		if item.Currency == "" || seen[item.Currency] || !shopifyDecimal.MatchString(item.Amount) {
			return nil, refused(nil, "Shopify returned an invalid balance or repeated a currency; Helix will retry")
		}
		seen[item.Currency] = true
		out = append(out, shopifyNode{"day": day, "shopId": shop["id"], "amount": item.Amount, "currencyCode": item.Currency})
	}
	return out, nil
}

// previews gives each table up to shopifyPreviewRows rows, from a paged
// read of a few of each group's nodes: a test never starts a bulk read.
func (c *shopifyClient) previews(ctx context.Context, tables []Table, shop shopifyNode) error {
	index := map[string]int{}
	for i, t := range tables {
		index[t.Name] = i
	}
	add := func(table string, row map[string]any) error {
		i, ok := index[table]
		if !ok || len(tables[i].Preview) >= shopifyPreviewRows {
			return nil
		}
		raw, err := json.Marshal(row)
		if err == nil {
			tables[i].Preview = append(tables[i].Preview, raw)
		}
		return err
	}
	if err := add("shop", shopifyTableNamed("shop").row(shop)); err != nil {
		return err
	}
	if _, ok := index["payments_balances"]; ok {
		balances, err := c.balances(ctx, shop)
		if err != nil {
			return err
		}
		for _, t := range shopifyBalanceTables {
			for _, balance := range balances {
				if err := add(t, shopifyTableNamed(t).row(balance)); err != nil {
					return err
				}
			}
		}
	}
	for _, op := range shopifyOps {
		if !slices.ContainsFunc(op.tables(), func(t string) bool { _, ok := index[t]; return ok }) {
			continue
		}
		r := newShopifyRouter(op, add)
		_, r.lines = index[shopifyFulfillmentLines]
		// A table read apart goes without a preview rather than fail the test.
		if err := c.paged(ctx, op, "", true, r.route); err != nil && (!op.apart || ctx.Err() != nil) {
			return err
		}
		if err := c.fulfillmentLines(ctx, r.fulfillments, add); err != nil {
			return err
		}
	}
	return nil
}

// checkEmpty refuses a bulk read of op that found nothing while a paged
// read of its first node finds one: a read Shopify cut short, or withheld,
// must not publish as an empty store.
func (c *shopifyClient) checkEmpty(ctx context.Context, op shopifyOp) error {
	if len(op.path) > 0 {
		return nil
	}
	var data map[string]struct {
		Edges []json.RawMessage `json:"edges"`
	}
	args := "first: 1"
	if op.root.args != "" {
		args += ", " + op.root.args
	}
	err := c.graphql(ctx, "query Probe { "+op.root.field+"("+args+") { edges { node { id } } } }", nil, &data)
	if err != nil {
		return err
	}
	if len(data[op.root.field].Edges) > 0 {
		return refused(nil, "Shopify's bulk read of the store's %s found none while the store has some; Helix will retry", op.name)
	}
	return nil
}
