package connector

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/time/rate"
)

// ebayRate paces one seller's calls across every read of the process:
// eBay's limits are calls a day per app (about 100,000 to Fulfillment and
// 15,000 to Finances), so a read is kept to a few a second.
var ebayRate = rate.Limit(4)

const ebayBurst = 4

// ebayAccount is what the process holds for one keyset and refresh token:
// its access token and its pacing. The kind drops it a day after its last use.
type ebayAccount struct {
	mu         sync.Mutex
	token      string
	tokenUntil time.Time
	// exchange is held across one token exchange, so the account's reads
	// wait for one exchange rather than each making its own.
	exchange sync.Mutex
	limit    *rate.Limiter
	used     atomic.Int64
}

// ebayClient is one read's calls for a seller.
type ebayClient struct {
	k        *ebayKind
	clientID string
	secret   ebaySecret
	signer   any
	acct     *ebayAccount
	// marketplace is the seller's, which Finances and GraphQL are asked for.
	marketplace string
}

func (k *ebayKind) client(s EbaySettings, secret ebaySecret) (*ebayClient, error) {
	var signer any
	if secret.SigningKey != "" {
		var err error
		if signer, err = ebaySigner(secret.SigningKey); err != nil {
			return nil, err
		}
	}
	sum := sha256.Sum256([]byte(s.ClientID + "\x00" + secret.ClientSecret + "\x00" + secret.RefreshToken))
	key := hex.EncodeToString(sum[:])
	now := time.Now()
	k.mu.Lock()
	maps.DeleteFunc(k.accounts, func(_ string, a *ebayAccount) bool { return now.Sub(time.Unix(0, a.used.Load())) > 24*time.Hour })
	acct, ok := k.accounts[key]
	if !ok {
		acct = &ebayAccount{limit: rate.NewLimiter(ebayRate, ebayBurst)}
		k.accounts[key] = acct
	}
	acct.used.Store(now.UnixNano())
	k.mu.Unlock()
	return &ebayClient{k: k, clientID: s.ClientID, secret: secret, signer: signer, acct: acct, marketplace: "EBAY_US"}, nil
}

// accessToken is the account's access token, exchanged for the refresh token
// when the last one is within five minutes of expiring.
func (c *ebayClient) accessToken(ctx context.Context) (string, error) {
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
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.secret.RefreshToken}}.Encode()
	basic := base64.StdEncoding.EncodeToString([]byte(c.clientID + ":" + c.secret.ClientSecret))
	status, header, body, err := fetchWithHeader(ctx, c.k.http, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, c.k.api+"/identity/v1/oauth2/token", strings.NewReader(form))
		if err == nil {
			req.Header = http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Authorization": {"Basic " + basic}}
			readOnly(req) // a token exchange changes nothing
		}
		return req, err
	})
	if err != nil {
		return "", refused(ebayStripURL(err), "could not reach eBay's sign-in; try again")
	}
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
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
		return "", rejectedCredential("eBay", nil, "eBay rejected the refresh token: it lasts 18 months and ends when the seller changes their eBay username or password, "+
			"and the token eBay's User Tokens page shows is only an access token. "+
			"Get a new one with eBay's authorization code grant and enter it with the Cert ID")
	case answer.Error == "invalid_client" || answer.Error == "unauthorized_client" || status == http.StatusUnauthorized:
		return "", rejectedCredential("eBay", nil, "eBay rejected the App ID or Cert ID; copy both from the Production keyset under Application Keys")
	case answer.Error == "invalid_scope":
		return "", rejectedCredential("eBay", nil, "eBay refused the refresh token's scopes; get a new refresh token with the scopes the guide lists")
	case status == http.StatusTooManyRequests:
		return "", ebayLimited(header, time.Minute, "sign-ins")
	case status >= 500:
		return "", refused(nil, "eBay's sign-in failed (HTTP %d); Helix will retry", status)
	}
	return "", refused(nil, "eBay's sign-in refused the keyset (%s)", cmp.Or(answer.Error, "HTTP "+strconv.Itoa(status)))
}

// ebayLimited is eBay's HTTP 429 on this keyset's calls or sign-ins: it
// lifts when the answer says, else Helix tries again after wait (a day's
// spent calls come back at midnight Pacific time, which eBay doesn't say).
func ebayLimited(header http.Header, wait time.Duration, what string) error {
	lifts := rateLimitOf(header)
	if lifts == nil {
		lifts = &RateLimitError{Until: time.Now().Add(wait)}
	}
	return refused(lifts, "eBay is limiting this keyset's %s; Helix will retry", what)
}

// forget drops the account's access token after eBay rejected it.
func (c *ebayClient) forget(token string) {
	c.acct.mu.Lock()
	defer c.acct.mu.Unlock()
	if c.acct.token == token {
		c.acct.token, c.acct.tokenUntil = "", time.Time{}
	}
}

// ebayStripURL drops the URL from a transport error.
func ebayStripURL(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}

// ebayScopeError is eBay refusing a call for want of a scope: the group it
// reads is unavailable.
type ebayScopeError struct{ message string }

func (e *ebayScopeError) Error() string { return "eBay refused the call: " + e.message }

// ebayRefusal is the ID of the error a REST answer refused a call with.
type ebayRefusal int

func (e ebayRefusal) Error() string { return "eBay error " + strconv.Itoa(int(e)) }

// ebaySignatureError is Finances refusing an unsigned, or badly signed, request.
type ebaySignatureError struct{ id int }

func (e *ebaySignatureError) Error() string {
	return fmt.Sprintf("eBay refused the request's signature (error %d)", e.id)
}

// ebaySignInError is a call that got no access token to go with: every
// list's failure, whichever list the call was for.
type ebaySignInError struct{ error }

func (e *ebaySignInError) Unwrap() error { return e.error }

// ebayErrors are a REST answer's errors, as eBay writes them.
type ebayErrors struct {
	Errors []struct {
		ErrorID  int    `json:"errorId"`
		Category string `json:"category"`
		Message  string `json:"message"`
	} `json:"errors"`
}

// ebayMessage is the first error's message of a REST answer, cut short; it
// never holds the credential, which no request carries in its URL.
func ebayMessage(body []byte) (int, string) {
	var e ebayErrors
	if json.Unmarshal(body, &e) != nil || len(e.Errors) == 0 {
		return 0, ""
	}
	m := e.Errors[0].Message
	if len(m) > 300 {
		m = m[:300] + "…"
	}
	return e.Errors[0].ErrorID, m
}

// base is an API's root: Finances, Identity and Fulfillment's payment
// disputes answer on apiz.
func (c *ebayClient) base(apiz bool) string {
	if apiz {
		return c.k.apiz
	}
	return c.k.api
}

// get sends one GET to path of api (or apiz), signed for Finances when the
// connector has a signing key, and decodes a 200 into out. A 204 leaves out
// as it is. It retries rate limits and outages, and an access token eBay
// rejects once, with a new one.
func (c *ebayClient) get(ctx context.Context, apiz bool, path string, query url.Values, sign bool, out any) error {
	target := c.base(apiz) + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	for retried := false; ; retried = true {
		token, err := c.accessToken(ctx)
		if err != nil {
			return &ebaySignInError{err}
		}
		if err := awaitTurn(ctx, c.acct.limit); err != nil {
			return err
		}
		status, header, body, err := fetchWithHeader(ctx, c.k.http, func() (*http.Request, error) {
			req, err := http.NewRequest(http.MethodGet, target, nil)
			if err != nil {
				return nil, err
			}
			req.Header = http.Header{"Authorization": {"Bearer " + token}, "Accept": {"application/json"},
				"X-Ebay-C-Marketplace-Id": {c.marketplace}}
			if sign && c.signer != nil {
				if err := c.sign(req); err != nil {
					return nil, err
				}
			}
			return req, nil
		})
		if err != nil {
			return refused(ebayStripURL(err), "could not reach eBay; try again")
		}
		id, message := ebayMessage(body)
		switch {
		case status == http.StatusOK:
			if err := json.Unmarshal(body, out); err != nil {
				return refused(nil, "eBay sent an answer Helix can't read for %s", path)
			}
			return nil
		case status == http.StatusNoContent:
			return nil
		// eBay's own failures to read a key, and a signature it dates past or
		// ahead of its clock: signed again, the request may pass.
		case id == 215002 || id == 215003 || id == 215123 || id == 215113 || id == 215114:
			return refused(ebayRefusal(id), "eBay could not check the request's signature (error %d); Helix will retry", id)
		case id >= 215000 && id <= 215999:
			return &ebaySignatureError{id: id}
		case status == http.StatusUnauthorized && !retried:
			c.forget(token)
			continue
		case status == http.StatusUnauthorized:
			return rejectedCredential("eBay", nil, "eBay rejected the access token the refresh token gave; get a new refresh token with eBay's authorization code grant")
		case status == http.StatusForbidden:
			return &ebayScopeError{message: cmp.Or(message, "access denied")}
		case status == http.StatusTooManyRequests:
			return ebayLimited(header, time.Hour, "calls")
		case status >= 500:
			return refused(nil, "eBay failed (HTTP %d) on %s; Helix will retry", status, path)
		}
		return refused(ebayRefusal(id), "eBay refused %s (HTTP %d): %s", path, status, cmp.Or(message, "no reason given"))
	}
}

// sign adds the RFC 9421 signature Finances asks EU and UK sellers' requests
// to carry: the signing key's JWE, the method, path and authority, signed
// with its Ed25519 or RSA (PKCS #1 v1.5, SHA-256) private key.
func (c *ebayClient) sign(req *http.Request) error {
	created := strconv.FormatInt(time.Now().Unix(), 10)
	params := `("x-ebay-signature-key" "@method" "@path" "@authority");created=` + created
	base := strings.Join([]string{
		`"x-ebay-signature-key": ` + c.secret.SigningJWE,
		`"@method": ` + req.Method,
		`"@path": ` + req.URL.EscapedPath(),
		`"@authority": ` + strings.ToLower(req.URL.Host),
		`"@signature-params": ` + params,
	}, "\n")
	signature, err := ebaySignBase(c.signer, []byte(base))
	if err != nil {
		return err
	}
	req.Header.Set("X-Ebay-Signature-Key", c.secret.SigningJWE)
	req.Header.Set("Signature-Input", "sig1="+params)
	req.Header.Set("Signature", "sig1=:"+base64.StdEncoding.EncodeToString(signature)+":")
	return nil
}

func ebaySignBase(signer any, base []byte) ([]byte, error) {
	switch key := signer.(type) {
	case ed25519.PrivateKey:
		return ed25519.Sign(key, base), nil
	case *rsa.PrivateKey:
		sum := sha256.Sum256(base)
		return rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	}
	return nil, errors.New("ebay: no signing key")
}

// ebayUser is the seller, from the Identity API.
type ebayUser struct {
	UserID      string `json:"userId"`
	Username    string `json:"username"`
	Marketplace string `json:"registrationMarketplaceId"`
	AccountType string `json:"accountType"`
}

// identity reads the seller, which proves the credential: without the
// identity scope nothing else is read.
func (c *ebayClient) identity(ctx context.Context) (ebayUser, error) {
	var u ebayUser
	err := c.get(ctx, true, "/commerce/identity/v1/user/", nil, false, &u)
	var scope *ebayScopeError
	switch {
	case errors.As(err, &scope):
		return u, refused(nil, "the refresh token lacks the %s scope, which Helix needs to know whose account it reads; get a new refresh token with the scopes the guide lists", ebayScopeIdentity)
	case err != nil:
		return u, err
	case u.UserID == "" || u.Username == "":
		return u, refused(nil, "eBay didn't say whose account the refresh token reads")
	}
	if u.Marketplace != "" {
		c.marketplace = u.Marketplace
	}
	return u, nil
}

// ebayOneLists says whether err, met reading one of eBay's lists, is that
// list's and no other's (oneTables), and why in the customer's words. A
// spent limit, which the sync waits out, a sign-in that fails and a
// signature eBay refuses are every list's.
func ebayOneLists(ctx context.Context, err error) (why string, alone bool) {
	var (
		limited *RateLimitError
		sig     *ebaySignatureError
		signIn  *ebaySignInError
		scope   *ebayScopeError
	)
	why, alone = oneTables(ctx, err)
	switch {
	case !alone || errors.As(err, &limited) || errors.As(err, &sig) || errors.As(err, &signIn):
		return "", false
	case errors.As(err, &scope):
		return scope.Error(), true
	}
	return strings.TrimSuffix(why, "; try again"), true
}

// ebayProbes are what Discover learned: why each group can't be read (empty
// for one that can), which of those eBay may well give next time, and a
// test's sample rows.
type ebayProbes struct {
	why     map[ebayGroup]string
	passing map[ebayGroup]bool
	preview map[string][]map[string]any
	// orders is how many the seller had in the last 30 days.
	orders int
}

// probe asks each group's read for one page, a few at a time. Previews are
// only a test's, which any failure but a group's own refusal fails; a sync
// goes on without a list eBay fails alone (ebayOneLists).
func (r *ebayRead) probe(ctx context.Context, preview bool) (*ebayProbes, error) {
	p := &ebayProbes{why: map[ebayGroup]string{}, passing: map[ebayGroup]bool{}, preview: map[string][]map[string]any{}}
	limit := 1
	if preview {
		limit = 5
	}
	var mu sync.Mutex // guards p
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(ebayBurst)
	sample := func(table string, row map[string]any) error {
		mu.Lock()
		defer mu.Unlock()
		if preview && len(p.preview[table]) < 5 {
			p.preview[table] = append(p.preview[table], row)
		}
		return nil
	}
	since := r.now.AddDate(0, 0, -30)
	probes := []struct {
		group ebayGroup
		read  func() error
	}{
		{ebayOrders, func() error {
			rows, total, err := r.orderList(ctx, "creationdate", since, r.now, limit, 0)
			p.orders = total // read by no other probe
			for _, row := range rows {
				if err == nil {
					err = ebayWriteOrder(row, sample)
				}
			}
			return err
		}},
		{ebayDisputes, func() error {
			rows, _, err := r.disputeList(ctx, since, r.now, limit, 0)
			for _, row := range rows {
				if err == nil {
					err = ebayWriteDispute(row, sample)
				}
			}
			return err
		}},
		{ebayTransactions, func() error {
			rows, _, err := r.transactionList(ctx, since, r.now, limit, 0)
			for _, row := range rows {
				if err == nil {
					err = ebayWriteTransaction(row, sample)
				}
			}
			return err
		}},
		{ebayPayouts, func() error {
			rows, _, err := r.payoutList(ctx, r.now.AddDate(0, -6, 0), r.now, limit, 0)
			for _, row := range rows {
				if err == nil {
					err = ebayWritePayout(row, sample)
				}
			}
			return err
		}},
		{ebayFunds, func() error { return r.funds(ctx, sample) }},
		{ebayReturns, func() error { return r.graphPage(ctx, ebayGraphOf[ebayReturns], since, r.now, limit, sample) }},
		{ebayCancellations, func() error { return r.graphPage(ctx, ebayGraphOf[ebayCancellations], since, r.now, limit, sample) }},
		{ebayInquiries, func() error { return r.graphPage(ctx, ebayGraphOf[ebayInquiries], since, r.now, limit, sample) }},
		{ebayFeedback, func() error { return r.feedback(ctx, max(limit, ebayFeedbackLeast), sample) }},
		{ebayRatings, func() error { return r.ratings(ctx, ebayRatingTypes[:1], sample) }},
	}
	for _, probe := range probes {
		g.Go(func() error {
			err := probe.read()
			var (
				scope *ebayScopeError
				sig   *ebaySignatureError
			)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.As(err, &scope):
				p.why[probe.group] = ebayLacks(probe.group)
			case errors.As(err, &sig) && r.client.signer == nil:
				p.why[probe.group] = ebayUnsigned
			case errors.As(err, &sig):
				return rejectedCredential("eBay", nil, "eBay refused the request's signature (error %d); check the signing key's private key and JWE, made together by the Key Management API", sig.id)
			case err != nil:
				why, alone := ebayOneLists(ctx, err)
				if preview || !alone {
					return err
				}
				p.why[probe.group], p.passing[probe.group] = why, true
			}
			return nil
		})
	}
	return p, g.Wait()
}

// ebayWindows splits [from, to) into windows of at most days days.
func ebayWindows(from, to time.Time, days int) [][2]time.Time {
	var out [][2]time.Time
	for at := from; at.Before(to); at = at.AddDate(0, 0, days) {
		end := at.AddDate(0, 0, days)
		if end.After(to) {
			end = to
		}
		out = append(out, [2]time.Time{at, end})
	}
	return out
}

// ebayTime is a time as eBay's filters take it: UTC with milliseconds.
func ebayTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// ebayRange is a filter's range of [from, to): eBay's ranges hold both
// their bounds, so a range ends a millisecond, its precision, before to,
// and windows that meet never both hold a row.
func ebayRange(field string, from, to time.Time) string {
	return field + ":[" + ebayTime(from) + ".." + ebayTime(ebayBefore(to)) + "]"
}

// ebayBefore is the last millisecond before t.
func ebayBefore(t time.Time) time.Time { return t.Add(-time.Millisecond) }

// ebayWrite takes one table's row.
type ebayWrite func(table string, row map[string]any) error

// ebayListCap and ebayFinancesCap are the most rows of an order or dispute
// window, and of a Finances one (whose pages are larger), read by paging:
// eBay slows past an offset of 5,000, and a long read is likelier to change.
var ebayListCap, ebayFinancesCap = 1000, 5000

// ebayPaged is a list eBay pages by offset over a range of dates.
type ebayPaged struct {
	// limit is the most rows a page holds. A window of more than split rows
	// is split in two while it is longer than an hour, else paged through.
	limit, split int
	// page reads one page: its rows, and how many the range holds.
	page func(ctx context.Context, from, to time.Time, limit, offset int) ([]map[string]any, int, error)
	id   func(row map[string]any) string
}

// ebayRereads is how many times a window whose rows move is read.
const ebayRereads = 4

// window reads the rows of [from, to), each once. eBay pages by offset, so
// a row that leaves the range between two pages (an order changed again)
// hides another from the next one: a window whose total changes, or whose
// pages hold fewer different rows than eBay counts, is read again whole
// before any row is written, and fails if it stays so.
//
// eBay may cap a page below the limit asked for (Finances documents both
// 1,000 and 200), so a first page with more to come sets the limit of the
// rest: every offset is then a multiple of its limit. Fulfillment documents
// offsets that aren't, Finances and Feedback say neither, and eBay's Browse
// API refuses them (error 12515).
func (r *ebayRead) window(ctx context.Context, l ebayPaged, from, to time.Time, each func(map[string]any) error) error {
	limit := l.limit
	for read := 1; ; read++ {
		rows, total, err := l.page(ctx, from, to, limit, 0)
		if err != nil {
			return err
		}
		if total > l.split && to.Sub(from) > time.Hour {
			mid := from.Add(to.Sub(from) / 2)
			if err := r.window(ctx, l, from, mid, each); err != nil {
				return err
			}
			return r.window(ctx, l, mid, to, each)
		}
		seen := map[string]bool{}
		for _, row := range rows {
			seen[l.id(row)] = true
		}
		if len(rows) > 0 && len(rows) < total {
			limit = min(limit, len(rows))
		}
		changed := false
		for offset := limit; offset < total && !changed; offset += limit {
			page, now, err := l.page(ctx, from, to, limit, offset)
			if err != nil {
				return err
			}
			changed = now != total
			for _, row := range page {
				if id := l.id(row); !seen[id] {
					seen[id] = true
					rows = append(rows, row)
				}
			}
		}
		switch {
		case (changed || len(seen) < total) && read < ebayRereads:
			continue
		case changed:
			return refused(nil, "the account kept changing while Helix read a list from eBay; Helix will retry")
		case len(seen) < total:
			return ebayShort(len(seen), total)
		}
		for _, row := range rows {
			if err := each(row); err != nil {
				return err
			}
		}
		return nil
	}
}

// ebayShort is a list whose pages hold fewer different rows than eBay
// counts in it.
func ebayShort(got, total int) error {
	return refused(nil, "eBay gave %d of the %d rows it counts in a list; Helix will retry", got, total)
}

// ebayID is a row's identity in its list, the field named.
func ebayID(field string) func(map[string]any) string {
	return func(row map[string]any) string { return ebayString(row, field) }
}

// orders reads the orders filtered by field (creationdate or
// lastmodifieddate) in [from, to), in windows of 90 days, and gives each that
// writeOrder wrote to shipped, if any, when it has shipping fulfillments.
func (r *ebayRead) orders(ctx context.Context, field string, from, to time.Time, write ebayWrite, shipped func(ebayShipped) error) error {
	list := ebayPaged{limit: 200, split: ebayListCap, id: ebayID("orderId"),
		page: func(ctx context.Context, from, to time.Time, limit, offset int) ([]map[string]any, int, error) {
			return r.orderList(ctx, field, from, to, limit, offset)
		}}
	for _, w := range ebayWindows(from, to, 90) {
		if err := r.window(ctx, list, w[0], w[1], func(o map[string]any) error {
			created, _ := time.Parse(time.RFC3339, ebayString(o, "creationDate"))
			// An order from before the history start, which only its last
			// change lists, isn't written.
			if created.Before(r.start) {
				return nil
			}
			if err := ebayWriteOrder(o, write); err != nil || shipped == nil || len(ebayList(o, "fulfillmentHrefs")) == 0 {
				return err
			}
			return shipped(ebayShipped{id: ebayString(o, "orderId"), created: ebayString(o, "creationDate"), at: created})
		}); err != nil {
			return err
		}
	}
	return nil
}

// orderList is one page of orders and how many the filter holds.
func (r *ebayRead) orderList(ctx context.Context, field string, from, to time.Time, limit, offset int) ([]map[string]any, int, error) {
	var page struct {
		Total  int              `json:"total"`
		Orders []map[string]any `json:"orders"`
	}
	query := url.Values{"filter": {ebayRange(field, from, to)}, "limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
	err := r.client.get(ctx, false, "/sell/fulfillment/v1/order", query, false, &page)
	return page.Orders, page.Total, err
}

// ebayShipped is an order with shipping fulfillments to read.
type ebayShipped struct {
	id, created string // as eBay writes them
	at          time.Time
}

// fulfillments reads one order's shipping fulfillments.
func (r *ebayRead) fulfillments(ctx context.Context, order ebayShipped) ([]map[string]any, error) {
	var page struct {
		Fulfillments []map[string]any `json:"fulfillments"`
	}
	err := r.client.get(ctx, false, "/sell/fulfillment/v1/order/"+url.PathEscape(order.id)+"/shipping_fulfillment", nil, false, &page)
	return page.Fulfillments, err
}

// ebayPublishTime is what a full read leaves of its attempt when it reads
// shipping fulfillments, to publish every table in.
const ebayPublishTime = 10 * time.Minute

// shipments reads the orders' shipping fulfillments, one call an order, newest
// first and a few at once, in the time the attempt has to spare. It returns
// the orders it didn't read with why, in the customer's words; err is what
// stops the sync, or a writer.
func (r *ebayRead) shipments(ctx context.Context, orders []ebayShipped, write ebayWrite) (left []ebayShipped, why string, err error) {
	slices.SortFunc(orders, func(a, b ebayShipped) int { return b.at.Compare(a.at) })
	spare, cancel := ctx, func() {}
	if end, ok := ctx.Deadline(); ok {
		spare, cancel = context.WithDeadline(ctx, end.Add(-ebayPublishTime))
	}
	defer cancel()
	var (
		mu      sync.Mutex // guards read and stopped, and a table's writer takes one row at a time
		read    = map[string]bool{}
		stopped error
	)
	g, more := errgroup.WithContext(spare)
	g.SetLimit(ebayBurst)
	for _, o := range orders {
		if more.Err() != nil {
			break
		}
		g.Go(func() error {
			// One that fails starts no more, and those under way finish.
			rows, err := r.fulfillments(spare, o)
			if err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			for _, f := range rows {
				if stopped = ebayWriteFulfillment(o.id, o.created, f, write); stopped != nil {
					return stopped
				}
			}
			read[o.id] = true
			return nil
		})
	}
	err = g.Wait()
	left = slices.DeleteFunc(orders, func(o ebayShipped) bool { return read[o.id] })
	if stopped != nil || len(left) == 0 {
		return nil, "", stopped
	}
	why, alone := ebayOneLists(ctx, err)
	var (
		limited *RateLimitError
		refusal *RefusedError
		signIn  *ebaySignInError
	)
	switch {
	case ctx.Err() != nil:
		return nil, "", ctx.Err()
	case spare.Err() != nil || errors.Is(err, errOutOfTime):
		why = "one call an order takes longer than a sync has"
	case errors.As(err, &limited) && errors.As(err, &refusal) && !errors.As(err, &signIn):
		// Every other list is in by now, so a spent limit stops none of them.
		why = refusal.Message
	case !alone:
		return nil, "", err
	}
	return left, why, nil
}

// disputes reads the payment disputes opened in [from, to), in eBay's
// windows of at most 90 days.
func (r *ebayRead) disputes(ctx context.Context, from, to time.Time, write ebayWrite) error {
	list := ebayPaged{limit: 200, split: ebayListCap, id: ebayID("paymentDisputeId"), page: r.disputeList}
	for _, w := range ebayWindows(from, to, 89) {
		if err := r.window(ctx, list, w[0], w[1], func(d map[string]any) error { return ebayWriteDispute(d, write) }); err != nil {
			return err
		}
	}
	return nil
}

func ebayWriteDispute(d map[string]any, write ebayWrite) error {
	return write("payment_disputes", ebayDisputeRow(d))
}

func (r *ebayRead) disputeList(ctx context.Context, from, to time.Time, limit, offset int) ([]map[string]any, int, error) {
	var page struct {
		Total    int              `json:"total"`
		Disputes []map[string]any `json:"paymentDisputeSummaries"`
	}
	query := url.Values{"open_date_from": {ebayTime(from)}, "open_date_to": {ebayTime(ebayBefore(to))},
		"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
	err := r.client.get(ctx, true, "/sell/fulfillment/v1/payment_dispute_summary", query, false, &page)
	return page.Disputes, page.Total, err
}

// transactions reads Finances' transactions dated in [from, to), in windows
// of a year (eBay takes 36 months).
func (r *ebayRead) transactions(ctx context.Context, from, to time.Time, write ebayWrite) error {
	list := ebayPaged{limit: 1000, split: ebayFinancesCap, id: ebayTransactionKey, page: r.transactionList}
	for _, w := range ebayWindows(from, to, 365) {
		if err := r.window(ctx, list, w[0], w[1], func(t map[string]any) error { return ebayWriteTransaction(t, write) }); err != nil {
			return err
		}
	}
	return nil
}

func (r *ebayRead) payouts(ctx context.Context, from, to time.Time, write ebayWrite) error {
	list := ebayPaged{limit: 200, split: ebayFinancesCap, id: ebayID("payoutId"), page: r.payoutList}
	for _, w := range ebayWindows(from, to, 365) {
		if err := r.window(ctx, list, w[0], w[1], func(p map[string]any) error { return ebayWritePayout(p, write) }); err != nil {
			return err
		}
	}
	return nil
}

func (r *ebayRead) transactionList(ctx context.Context, from, to time.Time, limit, offset int) ([]map[string]any, int, error) {
	var page struct {
		Total        int              `json:"total"`
		Transactions []map[string]any `json:"transactions"`
	}
	query := url.Values{"filter": {ebayRange("transactionDate", from, to)}, "sort": {"transactionDate"},
		"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
	err := r.client.get(ctx, true, "/sell/finances/v1/transaction", query, true, &page)
	return page.Transactions, page.Total, err
}

func (r *ebayRead) payoutList(ctx context.Context, from, to time.Time, limit, offset int) ([]map[string]any, int, error) {
	var page struct {
		Total   int              `json:"total"`
		Payouts []map[string]any `json:"payouts"`
	}
	query := url.Values{"filter": {ebayRange("payoutDate", from, to)}, "sort": {"payoutDate"},
		"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
	err := r.client.get(ctx, true, "/sell/finances/v1/payout", query, true, &page)
	return page.Payouts, page.Total, err
}

func ebayWritePayout(p map[string]any, write ebayWrite) error {
	return write("payouts", ebayPayoutRow(p))
}

// funds reads the seller's funds not yet paid out, one row.
func (r *ebayRead) funds(ctx context.Context, write ebayWrite) error {
	var f map[string]any
	if err := r.client.get(ctx, true, "/sell/finances/v1/seller_funds_summary", nil, true, &f); err != nil {
		return err
	}
	row := map[string]any{"user_id": r.user.UserID, "currency": ebayValue(f, "totalFunds", "currency")}
	for col, field := range map[string]string{"available_funds": "availableFunds", "funds_on_hold": "fundsOnHold",
		"processing_funds": "processingFunds", "total_funds": "totalFunds"} {
		row[col] = ebayValue(f, field, "value")
	}
	return write("seller_funds", row)
}

// ebayFeedbackLeast is the least limit a page of feedback takes.
const ebayFeedbackLeast = 25

// feedback reads the feedback the seller received, newest first; limit 0
// reads it all, else one page of limit. New feedback moves the rest down,
// onto the next page, so each is written once; feedback removed moves it up,
// hiding one, so a read that gives fewer than eBay first counted fails. A
// first page eBay caps sets the limit of the rest, as window's does.
func (r *ebayRead) feedback(ctx context.Context, limit int, write ebayWrite) error {
	size, counted, seen := cmp.Or(limit, 200), 0, map[string]bool{}
	for offset := 0; ; offset += size {
		var page struct {
			Entries    []map[string]any `json:"feedbackEntries"`
			Pagination struct {
				Total int `json:"total"`
			} `json:"pagination"`
		}
		query := url.Values{"user_id": {r.user.Username}, "feedback_type": {"FEEDBACK_RECEIVED"}, "sort": {"TIME"},
			"limit": {strconv.Itoa(size)}, "offset": {strconv.Itoa(offset)}}
		if err := ebayNoFeedback(r.client.get(ctx, false, "/commerce/feedback/v1/feedback", query, false, &page)); err != nil {
			return err
		}
		for _, f := range page.Entries {
			id := ebayString(f, "feedbackId")
			if seen[id] {
				continue
			}
			seen[id] = true
			if err := write("feedback", ebayFeedbackRow(f)); err != nil {
				return err
			}
		}
		total := page.Pagination.Total
		if offset == 0 {
			counted = total
			if n := len(page.Entries); n < total {
				size = max(min(size, n), ebayFeedbackLeast)
			}
		}
		switch {
		case limit > 0:
			return nil
		case offset+size < total && len(page.Entries) > 0:
			continue
		case len(seen) < counted:
			return ebayShort(len(seen), counted)
		}
		return nil
	}
}

// ebayNoFeedback is err but for eBay's "not found" of a seller no one has
// left feedback for, which is none.
func ebayNoFeedback(err error) error {
	var id ebayRefusal
	if errors.As(err, &id) && (id == 501039 || id == 501023) {
		return nil
	}
	return err
}

// ebayRatingTypes are the rating summaries eBay keeps.
var ebayRatingTypes = []string{"OVERALL_EXPERIENCE", "ON_TIME_DELIVERY", "DSR_ITEM_AS_DESCRIBED", "DSR_COMMUNICATION",
	"DSR_SHIPPING_CHARGES", "DSR_SHIPPING_TIME", "ITEM_RATING"}

// ratings reads the seller's rating summary of each of the rating types.
func (r *ebayRead) ratings(ctx context.Context, types []string, write ebayWrite) error {
	for _, kind := range types {
		var page struct {
			Summaries []map[string]any `json:"feedbackRatingSummary"`
		}
		query := url.Values{"user_id": {r.user.Username}, "filter": {"ratingType:" + kind}}
		if err := ebayNoFeedback(r.client.get(ctx, false, "/commerce/feedback/v1/feedback_rating_summary", query, false, &page)); err != nil {
			return err
		}
		for _, s := range page.Summaries {
			for _, by := range ebayList(s, "ratingSummaryByRatingType") {
				if err := write("feedback_rating_summary", ebayRatingRow(cmp.Or(ebayString(s, "ratingType"), kind), by)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// ebayGraph is one of the GraphQL post-order searches.
type ebayGraph struct {
	group ebayGroup
	// field is the query's field, list the list in its success, pager the
	// input field that pages it (pagination for returns, pageInfo else).
	field, list, pager string
	// filters are the filter inputs to search, one search each: eBay
	// filters by status presets, which a search names one of.
	filters []map[string]any
	// sort is the search's sort input; selection what each item reads.
	sort      map[string]any
	selection string
	// dateField is the filter's date range field.
	dateField string
	write     func(item map[string]any, write ebayWrite) error
}

var ebayGraphOf = map[ebayGroup]ebayGraph{
	ebayReturns: {
		group: ebayReturns, field: "sellerOrderReturns", list: "orderReturns", pager: "pagination", dateField: "dateRange",
		filters: []map[string]any{{"presets": "AWAITING_ACTION_FROM_BUYER"}, {"presets": "AWAITING_ACTION_FROM_EBAY"},
			{"presets": "AWAITING_ACTION_FROM_SELLER"}, {"presets": "IN_PROGRESS"}, {"presets": "CLOSED"}},
		sort: map[string]any{"sortField": "REQUESTED_AT", "sortOrder": "ASC"},
		selection: `orderReturns { returnId requestedAt closedAt requester status { code displayText }
      returnFulfillment { fulfillmentStatus { code displayText } rmaDetails { rmaNumber } }
      returnLineItems { returnLineItemId requestedQuantity returnReason { code displayText }
        orderLineItem { orderLineItemId orderReference { orderId } } } }`,
		write: ebayWriteReturn,
	},
	ebayCancellations: {
		group: ebayCancellations, field: "sellerContractCancellations", list: "contractCancellations", pager: "pageInfo", dateField: "createdBetween",
		filters: []map[string]any{{"statuses": []string{"AWAITING_ACTION_FROM_SELLER", "PENDING", "COMPLETED", "DECLINED"}}},
		sort:    map[string]any{"sortField": "REQUESTED_AT", "sortOrder": "ASC"},
		selection: `contractCancellations { __typename cancellationId requestedAt closedAt requester
      reason { code displayText } status { code displayText }
      lineItems { cancellationLineItemId requestedQuantity cancelledQuantity
        ... on OrderCancellationLineItem { orderLineItem { orderLineItemId orderReference { orderId } } } } }`,
		write: ebayWriteCancellation,
	},
	ebayInquiries: {
		group: ebayInquiries, field: "sellerOrderInquiries", list: "orderInquiries", pager: "pageInfo", dateField: "createdBetween",
		filters: []map[string]any{{"presets": "AWAITING_ACTION_FROM_SELLER"}, {"presets": "AWAITING_ACTION_FROM_EBAY"}, {"presets": "CLOSED"}},
		sort:    map[string]any{"sortField": "CREATED_AT", "sortOrder": "ASC"},
		selection: `orderInquiries { __typename inquiryId createdAt closedAt initiator responder status { code displayText }
      lineItems { inquiryLineItemId quantity orderLineItem { orderLineItemId orderReference { orderId } } } }`,
		write: ebayWriteInquiry,
	},
}

// ebayGraphPage is how many items a GraphQL page asks for: eBay refuses more
// than a most it doesn't document, and asks for 25 in its own examples.
const ebayGraphPage = 25

// postOrder reads one search's items created in [from, to), in windows of
// 30 days (each search's default), each window once per status filter,
// writing each item once.
func (r *ebayRead) postOrder(ctx context.Context, g ebayGraph, from, to time.Time, write ebayWrite) error {
	seen := map[string]bool{}
	dedupe := func(table string, row map[string]any) error {
		key := table + "\x00" + fmt.Sprint(row[ebayKeyOf(table)])
		if seen[key] {
			return nil
		}
		seen[key] = true
		return write(table, row)
	}
	for _, w := range ebayWindows(from, to, 30) {
		if err := r.graphSearch(ctx, g, w[0], w[1], 0, dedupe); err != nil {
			return err
		}
	}
	return nil
}

func ebayKeyOf(table string) string {
	t, _ := ebayTableOf(table)
	return t.key[0]
}

// graphPage reads one page of a search's first filter, for a probe.
func (r *ebayRead) graphPage(ctx context.Context, g ebayGraph, from, to time.Time, limit int, write ebayWrite) error {
	g.filters = g.filters[:1]
	return r.graphSearch(ctx, g, from, to, limit, write)
}

// graphSearch runs g's search over [from, to) under each filter, following
// its cursor; limit 0 reads every page, else the first page's first limit.
func (r *ebayRead) graphSearch(ctx context.Context, g ebayGraph, from, to time.Time, limit int, write ebayWrite) error {
	query := fmt.Sprintf(`query Search($input: %sInput!) { %s(input: $input) { __typename
  ... on BusinessError { errorCode errorMessage }
  ... on %s { %s pagination { nextCursor } } } }`, ebayInputType(g.field), g.field, ebaySuccessType(g.field), g.selection)
	for _, filter := range g.filters {
		f := maps.Clone(filter)
		f[g.dateField] = map[string]any{"startDateTime": ebayTime(from), "endDateTime": ebayTime(ebayBefore(to))}
		input := map[string]any{"initialPage": map[string]any{"filter": f, "sort": g.sort}}
		for n := 0; ; n++ {
			var answer map[string]any
			if err := r.client.graphql(ctx, query, map[string]any{"input": input}, g.field, &answer); err != nil {
				return err
			}
			if code := ebayString(answer, "errorCode"); code != "" {
				return refused(nil, "eBay refused the %s search: %s", g.field, cmp.Or(ebayString(answer, "errorMessage"), code))
			}
			items := ebayList(answer, g.list)
			for i, item := range items {
				if limit > 0 && i >= limit {
					return nil
				}
				m, _ := item.(map[string]any)
				if err := g.write(m, write); err != nil {
					return err
				}
			}
			cursor := ebayString(answer, "pagination", "nextCursor")
			if limit > 0 || cursor == "" || len(items) == 0 || n > 10_000 {
				break
			}
			input = map[string]any{g.pager: map[string]any{"maxPageSize": ebayGraphPage, "pageCursor": cursor}}
		}
	}
	return nil
}

// ebayInputType and ebaySuccessType name each search's input and success types.
func ebayInputType(field string) string {
	return strings.ToUpper(field[:1]) + field[1:]
}

func ebaySuccessType(field string) string {
	switch field {
	case "sellerContractCancellations":
		return "SellerContractCancellationsSuccess"
	}
	return ebayInputType(field)
}

// graphql sends one query and decodes its field's answer into out. eBay
// answers GraphQL errors with HTTP 200, an operation's spent limit among them: an
// authorization error is a scope the token lacks.
func (c *ebayClient) graphql(ctx context.Context, query string, variables map[string]any, field string, out *map[string]any) error {
	payload, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	for retried := false; ; retried = true {
		token, err := c.accessToken(ctx)
		if err != nil {
			return &ebaySignInError{err}
		}
		if err := awaitTurn(ctx, c.acct.limit); err != nil {
			return err
		}
		status, header, body, err := fetchWithHeader(ctx, c.k.http, func() (*http.Request, error) {
			req, err := http.NewRequest(http.MethodPost, c.k.graphql, bytes.NewReader(payload))
			if err == nil {
				req.Header = http.Header{"Authorization": {"Bearer " + token}, "Content-Type": {"application/json"},
					"X-Ebay-C-Marketplace-Id": {c.marketplace}}
				readOnly(req) // a query changes nothing
			}
			return req, err
		})
		if err != nil {
			return refused(ebayStripURL(err), "could not reach eBay's GraphQL API; try again")
		}
		var answer struct {
			Data   map[string]map[string]any `json:"data"`
			Errors []struct {
				Message    string `json:"message"`
				Extensions struct {
					// ErrorCode is a word (FORBIDDEN), Code a number (1100): eBay
					// documents both.
					ErrorCode string `json:"errorCode"`
					Code      any    `json:"code"`
				} `json:"extensions"`
			} `json:"errors"`
		}
		_ = json.Unmarshal(body, &answer)
		switch {
		case status == http.StatusUnauthorized && !retried:
			c.forget(token)
			continue
		case status == http.StatusUnauthorized:
			return rejectedCredential("eBay", nil, "eBay rejected the access token the refresh token gave; get a new refresh token with eBay's authorization code grant")
		case status == http.StatusForbidden:
			return &ebayScopeError{message: "access denied"}
		case status == http.StatusTooManyRequests:
			return ebayLimited(header, time.Hour, "calls")
		case status >= 500:
			return refused(nil, "eBay's GraphQL API failed (HTTP %d); Helix will retry", status)
		case status != http.StatusOK:
			return refused(nil, "eBay's GraphQL API refused the %s search (HTTP %d)", field, status)
		}
		if len(answer.Errors) > 0 {
			e := answer.Errors[0]
			code := strings.ToUpper(cmp.Or(e.Extensions.ErrorCode, fmt.Sprint(e.Extensions.Code)))
			switch {
			case code == "RATE_LIMITED" || code == "2001":
				// eBay limits each GraphQL operation's calls apart, so it is
				// this search's alone.
				return refused(nil, "eBay's limit of %s calls is used up; Helix will read it again later", field)
			case code == "PERSONAL_DATA_TRANSFER_THRESHOLD_REACHED":
				return ebayLimited(header, time.Hour, "calls")
			case code == "1100" || strings.Contains(code, "AUTH") || strings.Contains(code, "FORBIDDEN") ||
				strings.Contains(code, "SCOPE") || strings.Contains(code, "PERMISSION"):
				return &ebayScopeError{message: e.Message}
			}
			message := e.Message
			if len(message) > 300 {
				message = message[:300] + "…"
			}
			return refused(nil, "eBay's GraphQL API refused the %s search: %s", field, cmp.Or(message, code))
		}
		got, ok := answer.Data[field]
		if !ok {
			return refused(nil, "eBay's GraphQL API sent no %s answer", field)
		}
		*out = got
		return nil
	}
}
