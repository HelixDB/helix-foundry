package connector

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// eBay's own windows: getOrders serves orders up to two years old, the
// payment dispute summaries and the post-order searches (returns,
// cancellations and inquiries) 18 months, and Finances five years. Each
// floor is a day inside eBay's, so a read never asks for a day eBay refuses.
const (
	ebayOrdersYears      = 2
	ebayCasesMonths      = 18
	ebayFinancesYears    = 5
	ebayFulfillmentsDays = 90
)

// ebayShipmentsMost is about how many orders' shipping fulfillments a sync
// attempt of 2 hours (foundry.sync.timeout) reads at ebayRate.
var ebayShipmentsMost = 25_000

// ebayTestTime bounds a test, inside the 60s the site waits for one.
const ebayTestTime = 40 * time.Second

// ebayEarliestHistory is the earliest history start a connector takes:
// Finances, the deepest of eBay's reads, reaches five years back.
var ebayEarliestHistory = time.Date(2015, 1, 1, 0, 0, 0, 0, time.UTC)

// ebayScopePrefix begins each of eBay's OAuth scopes, named here by their
// last segment.
const ebayScopePrefix = "https://api.ebay.com/oauth/api_scope/"

// The scopes the refresh token needs, one per group of tables. Finances and
// payment disputes have no read-only scope.
const (
	ebayScopeIdentity     = "commerce.identity.readonly"
	ebayScopeFulfillment  = "sell.fulfillment.readonly"
	ebayScopeDisputes     = "sell.payment.dispute"
	ebayScopeFinances     = "sell.finances"
	ebayScopeFeedback     = "commerce.feedback.readonly"
	ebayScopeReturns      = "sell.return.read"
	ebayScopeCancellation = "sell.cancellation.read"
	ebayScopeInquiry      = "sell.inquiry.read"
)

// EbaySettings are an eBay connector's settings: the keyset's App ID and
// the first day of history, stored as a date.
type EbaySettings struct {
	ClientID     string `json:"client_id"`
	HistoryStart string `json:"history_start"`
	// SellerID is eBay's ID of the seller the refresh token reads, as the
	// last test found it.
	SellerID string `json:"seller_id,omitempty"`
}

// EbaySellerChanged says next, as a test found it, reads another seller
// than current: a connector keeps rows eBay no longer serves, which would
// mix two sellers' money.
func EbaySellerChanged(current, next json.RawMessage) bool {
	was, errWas := ebaySettingsOf(current)
	now, errNow := ebaySettingsOf(next)
	return errWas != nil || errNow != nil || was.SellerID != now.SellerID
}

// ebaySecret is the sealed credential, as JSON: the keyset's Cert ID, the
// seller's refresh token and, for sellers Finances asks to sign, a Key
// Management signing key and its JWE. All write-only.
type ebaySecret struct {
	ClientSecret string `json:"client_secret"`
	RefreshToken string `json:"refresh_token"`
	SigningKey   string `json:"signing_key,omitempty"`
	SigningJWE   string `json:"signing_jwe,omitempty"`
}

// EbaySecret is the sealed credential for the keyset's Cert ID, a refresh
// token and an optional signing key and JWE: empty when all are blank (an
// edit that keeps the stored one), else their JSON, which Prepare checks,
// refusing a part without the one it goes with.
func EbaySecret(clientSecret, refreshToken, signingKey, signingJWE string) string {
	c := ebaySecret{ClientSecret: strings.TrimSpace(clientSecret), RefreshToken: strings.TrimSpace(refreshToken),
		SigningKey: strings.TrimSpace(signingKey), SigningJWE: strings.TrimSpace(signingJWE)}
	if c == (ebaySecret{}) {
		return ""
	}
	return string(encodeJSON(c))
}

// ebayGroup is a set of tables one read of eBay fills, with the scope that
// read needs.
type ebayGroup string

const (
	ebayOrders        ebayGroup = "orders"
	ebayDisputes      ebayGroup = "disputes"
	ebayTransactions  ebayGroup = "transactions"
	ebayPayouts       ebayGroup = "payouts"
	ebayFunds         ebayGroup = "funds"
	ebayReturns       ebayGroup = "returns"
	ebayCancellations ebayGroup = "cancellations"
	ebayInquiries     ebayGroup = "inquiries"
	ebayFeedback      ebayGroup = "feedback"
	ebayRatings       ebayGroup = "ratings"
)

// ebayScopeOf is the scope each group's read needs.
var ebayScopeOf = map[ebayGroup]string{
	ebayOrders: ebayScopeFulfillment, ebayDisputes: ebayScopeDisputes, ebayTransactions: ebayScopeFinances,
	ebayPayouts: ebayScopeFinances, ebayFunds: ebayScopeFinances, ebayReturns: ebayScopeReturns,
	ebayCancellations: ebayScopeCancellation, ebayInquiries: ebayScopeInquiry, ebayFeedback: ebayScopeFeedback,
	ebayRatings: ebayScopeFeedback,
}

// ebayTable is one table: its key and the group that fills it.
type ebayTable struct {
	name  string
	key   []string
	group ebayGroup
}

var ebayTables = []ebayTable{
	{"orders", []string{"order_id"}, ebayOrders},
	{"order_line_items", []string{"line_item_id"}, ebayOrders},
	{"shipping_fulfillments", []string{"order_id", "fulfillment_id"}, ebayOrders},
	{"shipping_fulfillment_line_items", []string{"order_id", "fulfillment_id", "line_item_id"}, ebayOrders},
	{"payment_disputes", []string{"payment_dispute_id"}, ebayDisputes},
	{"transactions", []string{"transaction_key"}, ebayTransactions},
	{"transaction_fees", []string{"transaction_key", "line_item_id", "fee_index"}, ebayTransactions},
	{"payouts", []string{"payout_id"}, ebayPayouts},
	{"seller_funds", []string{"user_id"}, ebayFunds},
	{"returns", []string{"return_id"}, ebayReturns},
	{"return_line_items", []string{"return_line_item_id"}, ebayReturns},
	{"cancellations", []string{"cancellation_id"}, ebayCancellations},
	{"cancellation_line_items", []string{"cancellation_line_item_id"}, ebayCancellations},
	{"inquiries", []string{"inquiry_id"}, ebayInquiries},
	{"inquiry_line_items", []string{"inquiry_line_item_id"}, ebayInquiries},
	{"feedback", []string{"feedback_id"}, ebayFeedback},
	{"feedback_rating_summary", []string{"rating_type", "user_role", "period_days"}, ebayRatings},
}

var ebayForeignKeys = map[string][]ForeignKey{
	"order_line_items":                {foreignKey("order_id", "orders", "order_id")},
	"shipping_fulfillments":           {foreignKey("order_id", "orders", "order_id")},
	"shipping_fulfillment_line_items": {foreignKey("order_id", "orders", "order_id"), foreignKey("line_item_id", "order_line_items", "line_item_id")},
	"payment_disputes":                {foreignKey("order_id", "orders", "order_id")},
	"transactions":                    {foreignKey("order_id", "orders", "order_id"), foreignKey("payout_id", "payouts", "payout_id")},
	"transaction_fees":                {foreignKey("transaction_key", "transactions", "transaction_key"), foreignKey("line_item_id", "order_line_items", "line_item_id")},
	"returns":                         {foreignKey("order_id", "orders", "order_id")},
	"return_line_items":               {foreignKey("return_id", "returns", "return_id"), foreignKey("line_item_id", "order_line_items", "line_item_id")},
	"cancellations":                   {foreignKey("order_id", "orders", "order_id")},
	"cancellation_line_items":         {foreignKey("cancellation_id", "cancellations", "cancellation_id"), foreignKey("line_item_id", "order_line_items", "line_item_id")},
	"inquiries":                       {foreignKey("order_id", "orders", "order_id")},
	"inquiry_line_items":              {foreignKey("inquiry_id", "inquiries", "inquiry_id"), foreignKey("line_item_id", "order_line_items", "line_item_id")},
	"feedback":                        {foreignKey("line_item_id", "order_line_items", "line_item_id")},
}

func ebayTableOf(name string) (ebayTable, bool) {
	i := slices.IndexFunc(ebayTables, func(t ebayTable) bool { return t.name == name })
	if i < 0 {
		return ebayTable{}, false
	}
	return ebayTables[i], true
}

// ebayLacks is why a group can't be read: the scope its read needs.
func ebayLacks(g ebayGroup) string {
	return "the refresh token lacks the " + ebayScopePrefix + ebayScopeOf[g] + " scope; grant it to the keyset and enter a new refresh token"
}

// ebayUnsigned is why Finances can't be read for a seller it asks to sign.
const ebayUnsigned = "eBay requires signed Finances requests for sellers in the EU and the UK; " +
	"create a signing key with eBay's Key Management API and enter its private key and JWE"

type ebayKind struct {
	// api is api.ebay.com's root (Fulfillment, Feedback, OAuth), apiz
	// apiz.ebay.com's (Identity, Finances, Fulfillment's payment disputes)
	// and graphql the GraphQL endpoint.
	api, apiz, graphql string
	http               *http.Client

	mu       sync.Mutex
	accounts map[string]*ebayAccount
}

func newEbayKind(api, apiz, graphql string, saas *http.Client) *ebayKind {
	return &ebayKind{api: api, apiz: apiz, graphql: graphql, http: saas, accounts: map[string]*ebayAccount{}}
}

func (k *ebayKind) Name() string        { return "ebay" }
func (k *ebayKind) DisplayName() string { return "eBay" }

// MinInterval keeps a connector to one scheduled sync an hour: eBay limits
// each keyset's calls a day, and a full read of a busy seller asks many.
func (k *ebayKind) MinInterval(Source) time.Duration { return time.Hour }

// Streams are none: eBay's tables hold no documents. It is a PassKind so
// one read of orders fills its four tables.
func (k *ebayKind) Streams(Source) []Stream { return nil }

// Prepare checks the settings and the credential without the network, and
// stores the history start as a date: empty is two years before today.
func (k *ebayKind) Prepare(src Source) (json.RawMessage, error) {
	var s EbaySettings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("this connector takes only its App ID and history start besides its secrets")
	}
	s.ClientID = strings.TrimSpace(s.ClientID)
	switch {
	case s.ClientID == "":
		return nil, invalid("enter the keyset's App ID (Client ID), under Application Keys")
	case strings.Contains(s.ClientID, "-SBX-"):
		return nil, invalid("that is a Sandbox App ID; enter your Production keyset's App ID")
	case len(s.ClientID) > 200 || strings.ContainsFunc(s.ClientID, isSpaceOrControl):
		return nil, invalid("enter the keyset's App ID as eBay shows it, under Application Keys")
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	switch s.HistoryStart = strings.TrimSpace(s.HistoryStart); {
	case s.HistoryStart == "":
		s.HistoryStart = today.AddDate(-ebayOrdersYears, 0, 0).Format(time.DateOnly)
	default:
		start, err := time.Parse(time.DateOnly, s.HistoryStart)
		switch {
		case err != nil:
			return nil, invalid("enter the history start as a date, YYYY-MM-DD")
		case start.After(today):
			return nil, invalid("the history start can't be in the future")
		case start.Before(ebayEarliestHistory):
			return nil, invalid("the history start can't be before %s", ebayEarliestHistory.Format(time.DateOnly))
		}
	}
	if _, err := ebaySecretOf(src.Secret); err != nil {
		return nil, err
	}
	return json.Marshal(s)
}

func isSpaceOrControl(r rune) bool { return r <= ' ' || r == 0x7f }

// ebaySecretOf decodes and checks the sealed credential.
func ebaySecretOf(secret string) (ebaySecret, error) {
	var c ebaySecret
	decoder := json.NewDecoder(strings.NewReader(secret))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&c) != nil {
		return c, invalid("enter the keyset's Cert ID and the refresh token")
	}
	c.ClientSecret, c.RefreshToken = strings.TrimSpace(c.ClientSecret), strings.TrimSpace(c.RefreshToken)
	c.SigningKey, c.SigningJWE = strings.TrimSpace(c.SigningKey), strings.TrimSpace(c.SigningJWE)
	switch {
	case c.ClientSecret == "" || c.RefreshToken == "":
		return c, invalid("enter the Cert ID and the refresh token together: a change to any secret needs both")
	case strings.HasPrefix(c.ClientSecret, "SBX-"):
		return c, invalid("that is a Sandbox Cert ID; enter your Production keyset's Cert ID")
	case len(c.ClientSecret) > 200 || strings.ContainsFunc(c.ClientSecret, isSpaceOrControl):
		return c, invalid("enter the keyset's Cert ID (Client Secret) as eBay shows it")
	case strings.HasPrefix(c.RefreshToken, "AgAAAA"):
		return c, invalid("that is an Auth'n'Auth token; enter the OAuth refresh token (v^1.1#…) eBay's authorization code grant gives")
	case len(c.RefreshToken) < 20 || len(c.RefreshToken) > 8000 || strings.ContainsFunc(c.RefreshToken, isSpaceOrControl):
		return c, invalid("enter the OAuth refresh token (v^1.1#…) eBay's authorization code grant gives")
	case (c.SigningKey == "") != (c.SigningJWE == ""):
		return c, invalid("enter the signing key's private key and its JWE together")
	}
	if c.SigningKey != "" {
		if _, err := ebaySigner(c.SigningKey); err != nil {
			return c, err
		}
		if strings.Count(c.SigningJWE, ".") != 4 || strings.ContainsFunc(c.SigningJWE, isSpaceOrControl) {
			return c, invalid("enter the signing key's JWE as the Key Management API returned it (five parts joined by dots)")
		}
	}
	return c, nil
}

// ebayArmor is what a private key's base64 may come wrapped in: PEM's lines,
// and line breaks, as themselves or as JSON escapes them.
var ebayArmor = regexp.MustCompile(`-----(BEGIN|END) PRIVATE KEY-----|\\n|\s`)

// ebaySigner reads a Key Management private key: the base64 of its PKCS #8
// DER as the API returns it, or PEM, on one line too. It is Ed25519 or RSA.
func ebaySigner(key string) (any, error) {
	der, err := base64.StdEncoding.DecodeString(ebayArmor.ReplaceAllString(key, ""))
	if err != nil {
		der = nil // refused below, as any other text that is no key
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, invalid("the signing key isn't a private key eBay's Key Management API made; paste its privateKey as returned")
	}
	switch parsed.(type) {
	case ed25519.PrivateKey, *rsa.PrivateKey:
		return parsed, nil
	}
	return nil, invalid("the signing key must be ED25519 or RSA, as eBay's Key Management API makes them")
}

// Hint is the refresh token's prefix and last four characters.
func (k *ebayKind) Hint(secret string) string {
	c, err := ebaySecretOf(secret)
	if err != nil || len(c.RefreshToken) < 12 {
		return "…"
	}
	prefix := ""
	if strings.HasPrefix(c.RefreshToken, "v^1.1#") {
		prefix = "v^1.1#"
	}
	return prefix + "…" + c.RefreshToken[len(c.RefreshToken)-4:]
}

// Target is the keyset: a kept secret never goes with another App ID.
func (k *ebayKind) Target(settings json.RawMessage) (string, error) {
	s, err := ebaySettingsOf(settings)
	if err != nil {
		return "", err
	}
	return s.ClientID, nil
}

func ebaySettingsOf(raw json.RawMessage) (EbaySettings, error) {
	var s EbaySettings
	if err := json.Unmarshal(orEmpty(raw), &s); err != nil || s.ClientID == "" {
		return s, invalid("the eBay settings are not valid")
	}
	if _, err := time.Parse(time.DateOnly, s.HistoryStart); err != nil {
		return s, invalid("the eBay settings have no history start")
	}
	return s, nil
}

// ebayRead is one read: its client, the seller, and where each group's
// history starts.
type ebayRead struct {
	client   *ebayClient
	settings EbaySettings
	user     ebayUser
	start    time.Time
	now      time.Time
}

func (k *ebayKind) read(ctx context.Context, src Source) (*ebayRead, error) {
	s, err := ebaySettingsOf(src.Settings)
	if err != nil {
		return nil, err
	}
	secret, err := ebaySecretOf(src.Secret)
	if err != nil {
		return nil, err
	}
	c, err := k.client(s, secret)
	if err != nil {
		return nil, err
	}
	user, err := c.identity(ctx)
	if err != nil {
		return nil, err
	}
	start, _ := time.Parse(time.DateOnly, s.HistoryStart)
	return &ebayRead{client: c, settings: s, user: user, start: start, now: time.Now().UTC()}, nil
}

// served is the earliest time eBay serves a group from, zero for one it
// serves whole.
func (r *ebayRead) served(g ebayGroup) time.Time {
	switch g {
	case ebayOrders:
		return r.now.AddDate(-ebayOrdersYears, 0, 1)
	case ebayDisputes, ebayReturns, ebayCancellations, ebayInquiries:
		return r.now.AddDate(0, -ebayCasesMonths, 1)
	case ebayTransactions, ebayPayouts:
		return r.now.AddDate(-ebayFinancesYears, 0, 1)
	}
	return time.Time{}
}

// floor is the earliest time a group's read asks for: the history start,
// or eBay's own window, whichever is later.
func (r *ebayRead) floor(g ebayGroup) time.Time { return ebayLater(r.served(g), r.start) }

// ebayLater is the later of two times.
func ebayLater(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// Discover proves the credential by reading the seller's identity, then
// asks each group's read for one page: a group whose scope the refresh token
// lacks, or Finances for a seller it asks to sign without a signing key, is
// unavailable. So, to a sync, is a list eBay fails alone (Passing): its
// tables keep their rows, no change read passes over them meanwhile, and
// the next sync that can read them reads them in full. A test shows the
// rows those pages hold and stores the seller in the settings
// (EbaySellerChanged).
func (k *ebayKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	if !src.ForSync {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, ebayTestTime)
		defer cancel()
	}
	d, err := k.discover(ctx, src)
	if errors.Is(err, context.DeadlineExceeded) {
		return Discovery{}, refused(err, "eBay took too long to answer; try again")
	}
	return d, err
}

func (k *ebayKind) discover(ctx context.Context, src Source) (Discovery, error) {
	r, err := k.read(ctx, src)
	if err != nil {
		return Discovery{}, err
	}
	probes, err := r.probe(ctx, !src.ForSync)
	if err != nil {
		return Discovery{}, err
	}
	d := Discovery{PassingFails: true}
	readable := func(name string) bool {
		t, _ := ebayTableOf(name)
		return probes.why[t.group] == "" || probes.passing[t.group]
	}
	for _, t := range ebayTables {
		if why := probes.why[t.group]; why != "" {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: t.name, Reason: why})
			if probes.passing[t.group] {
				d.Passing = append(d.Passing, t.name)
			}
			continue
		}
		table := Table{Name: t.name, PrimaryKey: slices.Clone(t.key)}
		for _, fk := range ebayForeignKeys[t.name] {
			if readable(fk.ReferencedTable) {
				table.ForeignKeys = append(table.ForeignKeys, fk)
			}
		}
		if !src.ForSync {
			for _, row := range probes.preview[t.name] {
				table.Preview = append(table.Preview, encodeJSON(row))
			}
		}
		d.Tables = append(d.Tables, table)
	}
	if !src.ForSync {
		d.Warnings = ebayWarnings(r)
		if orders := 3 * probes.orders; orders > ebayShipmentsMost {
			d.Warnings = append(d.Warnings, fmt.Sprintf("the seller had about %d orders in the last 90 days, and eBay gives shipping fulfillments one order a call: "+
				"a full read has time for those of the newest %d or so and says which days it left. Leave %s and %s out if you don't need them",
				orders, ebayShipmentsMost, ebayShippingTables[0], ebayShippingTables[1]))
		}
		r.settings.SellerID = r.user.UserID
		if d.Settings, err = json.Marshal(r.settings); err != nil {
			return Discovery{}, err
		}
	}
	return d, nil
}

// ebayWarnings are a test's: a history start before what eBay serves.
func ebayWarnings(r *ebayRead) []string {
	// By the day, as Prepare stores the history start: the default, two
	// years before the day it was made, is no earlier than eBay serves.
	today := r.now.Truncate(24 * time.Hour)
	orders := today.AddDate(-ebayOrdersYears, 0, 0)
	if !r.start.Before(orders) {
		return nil
	}
	return []string{fmt.Sprintf("the history start is before what eBay serves: orders are read from %s, returns, cancellations, inquiries and payment disputes from %s, "+
		"and Finances from %s", orders.Format(time.DateOnly), today.AddDate(0, -ebayCasesMonths, 0).Format(time.DateOnly),
		ebayLater(today.AddDate(-ebayFinancesYears, 0, 0), r.start).Format(time.DateOnly))}
}

func (k *ebayKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return k.SyncDocuments(ctx, src, table, w, noDocuments{})
}

func (k *ebayKind) SyncDocuments(ctx context.Context, src Source, table Table, rows RowWriter, docs DocumentWriter) (Table, error) {
	written, err := k.SyncPass(ctx, src, []Table{table}, map[string]RowWriter{table.Name: rows}, docs)
	return written[0], err
}

// ebayShippingTables are what one call an order fills.
var ebayShippingTables = []string{"shipping_fulfillments", "shipping_fulfillment_line_items"}

// SyncPass reads each group its tables need once. A group's read starts at
// its floor: stored rows from before it that eBay no longer serves are kept,
// with their children; every other row the read leaves out was deleted, and
// goes. A first day of history eBay still serves is all the person asked
// for, so nothing before it is kept. Shipping fulfillments, one call per
// order, are read last, for the orders of the last 90 days, newest first;
// older orders keep the ones stored, and so do those the attempt has no time
// for or eBay stops answering for, whose days the sync names
// (UnreadKeeper). When none of them could be read their tables fail alone.
//
// A list eBay fails alone (ebayOneLists) fails its own tables, and the
// others go on; the syncer is told once all are read, since it reads a pass
// that also fails again, without the tables it was told of. The orders'
// fails the read where change reads follow it: the cursor taken before this
// read is past what the stored rows hold, and nothing would read what
// changed between until the next full read.
// Finances' change reads begin 60 days back, so its tables miss nothing.
func (k *ebayKind) SyncPass(ctx context.Context, src Source, tables []Table, rows map[string]RowWriter, _ DocumentWriter) ([]Table, error) {
	r, err := k.read(ctx, src)
	if err != nil {
		return tables, err
	}
	asked := map[string]bool{}
	groups := map[ebayGroup]bool{}
	for _, t := range tables {
		if rows[t.Name] == nil {
			continue
		}
		et, ok := ebayTableOf(t.Name)
		if !ok {
			return tables, fmt.Errorf("ebay: no table %s", t.Name)
		}
		asked[t.Name], groups[et.group] = true, true
	}
	w := func(table string) RowWriter {
		if asked[table] {
			return rows[table]
		}
		return nil
	}
	var stopped error // a writer's own failure, such as a table's limit
	write := func(table string, row map[string]any) error {
		if out := w(table); out != nil {
			stopped = out.Write(row)
		}
		return stopped
	}
	// Each table says which stored rows it keeps before it writes one; a
	// parent's before its children's.
	fulfillments := r.now.AddDate(0, 0, -ebayFulfillmentsDays)
	for _, keep := range []struct {
		table  string
		before time.Time
		// column is the row's date, or the column naming its parent.
		column, parent string
	}{
		{"orders", r.served(ebayOrders), "created_at", ""},
		{"order_line_items", r.served(ebayOrders), "order_id", "orders"},
		{"shipping_fulfillments", fulfillments, "order_created_at", ""},
		{"shipping_fulfillment_line_items", fulfillments, "order_created_at", ""},
		{"payment_disputes", r.served(ebayDisputes), "open_date", ""},
		{"transactions", r.served(ebayTransactions), "transaction_date", ""},
		{"transaction_fees", r.served(ebayTransactions), "transaction_date", ""},
		{"payouts", r.served(ebayPayouts), "payout_date", ""},
		{"returns", r.served(ebayReturns), "requested_at", ""},
		{"return_line_items", r.served(ebayReturns), "return_id", "returns"},
		{"cancellations", r.served(ebayCancellations), "requested_at", ""},
		{"cancellation_line_items", r.served(ebayCancellations), "cancellation_id", "cancellations"},
		{"inquiries", r.served(ebayInquiries), "created_at", ""},
		{"inquiry_line_items", r.served(ebayInquiries), "inquiry_id", "inquiries"},
	} {
		out := w(keep.table)
		if out == nil || r.start.After(keep.before) {
			continue
		}
		var err error
		if keep.parent != "" {
			err = keepUnwrittenOf(out, w(keep.parent), keep.column)
		} else {
			err = keepUnwrittenBefore(out, keep.before, keep.column)
		}
		if err != nil {
			return tables, err
		}
	}
	unread := map[string]bool{} // the orders whose fulfillments weren't read
	for _, table := range ebayShippingTables {
		if keeper, ok := w(table).(UnreadKeeper); ok {
			if err := keeper.KeepUnread(func(row map[string]json.RawMessage) bool {
				var id string
				return json.Unmarshal(row["order_id"], &id) == nil && unread[id]
			}); err != nil {
				return tables, err
			}
		}
	}
	var shipped []ebayShipped
	var ship func(ebayShipped) error
	if asked[ebayShippingTables[0]] || asked[ebayShippingTables[1]] {
		ship = func(o ebayShipped) error {
			if !o.at.Before(fulfillments) {
				shipped = append(shipped, o)
			}
			return nil
		}
	}
	failed := map[string]*TableLimitError{}
	for _, g := range []ebayGroup{ebayOrders, ebayDisputes, ebayTransactions, ebayPayouts, ebayFunds, ebayReturns,
		ebayCancellations, ebayInquiries, ebayFeedback, ebayRatings} {
		if !groups[g] {
			continue
		}
		var err error
		switch g {
		case ebayOrders:
			from := r.floor(g)
			if !asked["orders"] && !asked["order_line_items"] {
				from = ebayLater(from, fulfillments)
			}
			if err = r.orders(ctx, "creationdate", from, r.now, write, ship); err != nil {
				shipped = nil
			}
		case ebayDisputes:
			err = r.disputes(ctx, r.floor(g), r.now, write)
		case ebayTransactions:
			err = r.transactions(ctx, r.floor(g), r.now, write)
		case ebayPayouts:
			err = r.payouts(ctx, r.floor(g), r.now, write)
		case ebayFunds:
			err = r.funds(ctx, write)
		case ebayReturns, ebayCancellations, ebayInquiries:
			err = r.postOrder(ctx, ebayGraphOf[g], r.floor(g), r.now, write)
		case ebayFeedback:
			err = r.feedback(ctx, 0, write)
		case ebayRatings:
			err = r.ratings(ctx, ebayRatingTypes, write)
		}
		if err == nil {
			continue
		}
		why, alone := ebayOneLists(ctx, err)
		if !alone || stopped != nil || g == ebayOrders && slices.Contains(src.Captures, CaptureCursor) {
			return tables, err
		}
		for _, t := range ebayTables {
			if t.group != g || !asked[t.name] {
				continue
			}
			if _, ok := rows[t.name].(TableFailer); !ok {
				return tables, err
			}
			failed[t.name] = &TableLimitError{Message: fmt.Sprintf("table %s can't be synced: %s", t.name, why), Err: err, Passing: true}
		}
	}
	orders := len(shipped)
	left, why, err := r.shipments(ctx, shipped, write)
	if err != nil {
		return tables, err
	}
	for _, o := range left {
		unread[o.id] = true
	}
	for _, table := range ebayShippingTables {
		if !asked[table] || len(left) == 0 {
			continue
		}
		keeper, ok := rows[table].(UnreadKeeper)
		if _, fails := rows[table].(TableFailer); !fails {
			return tables, refused(nil, "eBay's shipping fulfillments of %d of %d orders weren't read: %s", len(left), orders, why)
		}
		if !ok || len(left) == orders {
			failed[table] = &TableLimitError{Message: fmt.Sprintf("table %s can't be synced: %s", table, why), Passing: true}
			continue
		}
		// Newest first, so the days run from the last order left to the first.
		keeper.Unread(ReadGap{Reason: fmt.Sprintf("the shipping fulfillments of %d of %d orders weren't read: %s", len(left), orders, why),
			Start: left[len(left)-1].at, End: left[0].at.Add(time.Millisecond)})
	}
	for table, why := range failed {
		if err := rows[table].(TableFailer).FailTable(why); err != nil {
			return tables, err
		}
	}
	return tables, nil
}
