package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The shopify kind reads one Shopify store through the GraphQL Admin API
// (shopifyVersion) with an app the merchant made: a Dev Dashboard app's
// Client ID and secret, exchanged for a 24-hour token by the client
// credentials grant (the only kind of app a merchant can make since
// 2026-01-01), or a custom app's Admin API access token made in the
// Shopify admin before then. It reads the store's orders with their lines,
// shipping lines, transactions, refunds, refunds to the line (the refund
// and return agreements' sales), every agreement's sales when asked to
// (ShopifySettings.Sales), returns, fulfillments and their lines, and first
// and last visits; its abandoned checkouts; customers; products, variants,
// the components of bundles, and inventory; purchase orders; inventory
// transfers and their shipments' lines; discounts; gift cards with their
// transactions; locations; and Shopify Payments balances, payouts, balance
// transactions and disputes, as far as the app's access scopes and protected
// customer data access allow. It keeps no documents.
//
// The large tables come from bulk operations (shopify_bulk.go): one JSONL
// file per group, which Shopify writes without the paging cap (25,000) or
// the cost limits single queries have, downloaded through the Guard and
// checked whole (its size, its last line, its root objects) before any of
// it is published. The small ones are paged, the account's current balances
// come as a list, replaced in full on each sync and kept by the day it was
// read (payments_balance_history), and the fulfillments' lines, which a bulk
// read can't hold, are read last, a few fulfillments a request.
//
// Orders, their adjustments, customers and products are followed by their
// updated_at, and payouts and balance transactions by re-reading their
// last 30 days (shopify_changes.go); deleted products, orders and
// customers leave by Shopify's destroy events. Merged customers, the rows
// of a deleted order's lines, and whatever changes without moving its
// order's updated_at leave or change at the daily reconcile.
//
// Without read_all_orders, Shopify gives an app only the orders created in
// the last 60 days, and a test says so. The order tables are read all the
// same: a full read then keeps the stored rows of orders past those 60
// days (WindowKeeper), so an order an earlier read saw stays once it
// passes 60 days, with its lines, and its later edits (a refund) wait for
// the scope; a row the read would have seen and didn't write (a deleted
// order, a line an edit took out) goes. The change
// cursor notes whether its full read had the scope (shopifyCursor.AllOrders):
// once Shopify grants it, the next change read resets the order tables, so
// they are read in full, every order with them. The scoped ShopifyQL
// reports (shopify_report.go) read the store's complete days, or months, from
// the configured history start.
var (
	_ PassKind     = (*shopifyKind)(nil)
	_ Counter      = (*shopifyKind)(nil)
	_ ChangeReader = (*shopifyKind)(nil)
	_ Targeted     = (*shopifyKind)(nil)

	_ FullReadSpacer = (*shopifyKind)(nil)
)

// shopifyVersion is the dated version of the Admin API every request
// names; Shopify serves it until 2027-10-16.
const shopifyVersion = "2026-10"

// shopifyTemplate is where a store's name goes in Endpoints.Shopify; a
// test's endpoint lacks it, and every store's requests reach it.
const shopifyTemplate = "{shop}"

// shopifyShopRE is a store's permanent domain, as Prepare stores it.
var shopifyShopRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,61}\.myshopify\.com$`)

// ShopifySettings are a Shopify connector's stored settings: its store
// and, for a Dev Dashboard app, its Client ID. The secret is that app's
// Client secret when ClientID is set, else a custom app's Admin API access
// token. Sales adds the sales table, which grows faster than any other.
type ShopifySettings struct {
	Shop         string `json:"shop"`
	ClientID     string `json:"client_id,omitempty"`
	HistoryStart string `json:"history_start,omitempty"`
	Sales        bool   `json:"sales,omitempty"`
}

// name is the store's name, the domain's first label.
func (s ShopifySettings) name() string { return strings.TrimSuffix(s.Shop, ".myshopify.com") }

type shopifyKind struct {
	// stores is Endpoints.Shopify: an https URL whose "{shop}" is a store's name.
	stores string
	// http sends the Admin API's requests and files downloads bulk results;
	// both go through the Guard.
	http, files *http.Client
	// tokens are the client credentials grant's tokens, by store, Client ID
	// and the secret's hash, shared by every read of the process.
	tokens *shopifyTokens
}

func newShopifyKind(stores string, guard Guard) *shopifyKind {
	return &shopifyKind{stores: stores, http: guard.HTTPClient(),
		files:  &http.Client{Transport: guard.Transport(), CheckRedirect: noRedirects},
		tokens: &shopifyTokens{held: map[string]shopifyToken{}}}
}

func (k *shopifyKind) Name() string        { return "shopify" }
func (k *shopifyKind) DisplayName() string { return "Shopify" }

// Prepare takes the store (its permanent domain, its bare name, or a URL
// of its admin or its myshopify.com domain), an optional Client ID, and
// the secret: a Client secret with a Client ID, else an Admin API access
// token. Shopify documents no fixed format for either, so only a swapped
// field (an access token entered as a Client secret, a client secret with
// no Client ID) is caught.
func (k *shopifyKind) Prepare(src Source) (json.RawMessage, error) {
	var s ShopifySettings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("this connector takes a store and, for a Dev Dashboard app, its Client ID, plus an optional reports history start and whether to read sales")
	}
	shop, err := shopifyShop(s.Shop)
	if err != nil {
		return nil, err
	}
	s.Shop, s.ClientID = shop, strings.TrimSpace(s.ClientID)
	s.HistoryStart = strings.TrimSpace(s.HistoryStart)
	start, err := s.sessionsStart(time.Now().UTC())
	if err != nil {
		return nil, err
	}
	s.HistoryStart = start.Format(time.DateOnly)
	secret := strings.TrimSpace(src.Secret)
	switch {
	case strings.ContainsFunc(s.ClientID, shopifySpace):
		return nil, invalid("the Client ID has a space in it: copy it again from the app's Settings in the Dev Dashboard")
	case secret == "" && s.ClientID != "":
		return nil, invalid("enter the app's Client secret")
	case secret == "":
		return nil, invalid("enter the app's Client ID and secret, or a custom app's Admin API access token")
	case strings.ContainsFunc(secret, shopifySpace):
		return nil, invalid("the key has a space in it: copy it again")
	case s.ClientID != "" && shopifyAccessToken(secret):
		return nil, invalid("this is an Admin API access token: leave Client ID empty, or enter the app's Client secret")
	case s.ClientID == "" && strings.HasPrefix(secret, "shpss_"):
		return nil, invalid("this is an app's Client secret: also enter the app's Client ID")
	}
	return json.Marshal(s)
}

// shopifySpace is a character no Client ID, secret or token holds.
func shopifySpace(r rune) bool { return r <= ' ' || r == 0x7f }

// shopifyAccessToken says a secret is an Admin API access token by its
// prefix: a custom app's (shpat_, shpca_) or a delegate's (shppa_).
func shopifyAccessToken(secret string) bool {
	return strings.HasPrefix(secret, "shpat_") || strings.HasPrefix(secret, "shpca_") || strings.HasPrefix(secret, "shppa_")
}

// shopifyShop is a store's permanent domain from what a person typed: its
// name, its myshopify.com domain, or a URL of it or of its admin
// (admin.shopify.com/store/<name>).
func shopifyShop(typed string) (string, error) {
	typed = strings.ToLower(strings.TrimSpace(typed))
	refuse := invalid("enter the store's myshopify.com domain, such as acme.myshopify.com (Settings › Domains), not a custom domain")
	if typed == "" {
		return "", refuse
	}
	if !strings.Contains(typed, "://") {
		if !strings.ContainsAny(typed, "./") {
			typed += ".myshopify.com"
		}
		typed = "https://" + typed
	}
	u, err := url.Parse(typed)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return "", refuse
	}
	host := u.Hostname()
	if host == "admin.shopify.com" {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 2 || parts[0] != "store" {
			return "", refuse
		}
		host = parts[1] + ".myshopify.com"
	}
	if !shopifyShopRE.MatchString(host) {
		return "", refuse
	}
	return host, nil
}

// settings are a source's prepared settings.
func (k *shopifyKind) settings(src Source) (ShopifySettings, error) {
	var s ShopifySettings
	if err := json.Unmarshal(orEmpty(src.Settings), &s); err != nil || !shopifyShopRE.MatchString(s.Shop) {
		return s, invalid("this Shopify connector's settings are not readable; edit them and save again")
	}
	return s, nil
}

// Target is the store and the app's Client ID: a secret is entered for
// one app on one store.
func (k *shopifyKind) Target(settings json.RawMessage) (string, error) {
	s, err := k.settings(Source{Settings: settings})
	return s.Shop + " " + s.ClientID, err
}

// Hint keeps an access token's type (shpat…abcd); a Client secret, whose
// format Shopify doesn't document, shows its last four characters.
func (k *shopifyKind) Hint(secret string) string { return keyHint(strings.TrimSpace(secret), 1) }

// Streams: the kind keeps no documents.
func (k *shopifyKind) Streams(Source) []Stream { return nil }

// shopifyPreviewRows are the rows a test shows of each table.
const shopifyPreviewRows = 5

// Discover proves the credential with the store's details and the app's
// granted scopes, and lists each table, or why it can't be read: a scope
// the app lacks, protected customer data Shopify hasn't approved the app
// for, or a store without Shopify Payments. It asks for one order and one
// customer on every call, a sync's too: Shopify answers an app that isn't
// approved for them with an error or with nulls, and a sync must not
// publish that as an empty store. A test also starts the smallest bulk
// read, and fails when Shopify refuses the app bulk queries; shows a
// preview of each table, from paged reads; and warns of names and emails
// Shopify withholds, and of orders past its 60 days without
// read_all_orders.
func (k *shopifyKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c, err := k.client(src)
	if err != nil {
		return Discovery{}, err
	}
	shop, err := c.identity(ctx)
	if err != nil {
		return Discovery{}, err
	}
	why := c.access(shop)
	if why["orders"] == "" {
		reason, err := c.protected(ctx, "orders(first: 1) { edges { node { id customer { id } } } }")
		if err != nil {
			return Discovery{}, err
		}
		for _, t := range shopifyOrderTables {
			why[t] = shopifyFirst(why[t], reason)
		}
	}
	if why[shopifyRefundRestockItems] == "" {
		reason, err := c.optional(ctx, "orders(first: 1) { nodes { refunds(first: 1) { refundLineItems(first: 1) "+shopifyRefundLineFields+" } } }")
		if err != nil {
			return Discovery{}, err
		}
		why[shopifyRefundRestockItems] = reason
	}
	if why["abandoned_checkouts"] == "" {
		reason, err := c.checkouts(ctx)
		if err != nil {
			return Discovery{}, err
		}
		for _, t := range shopifyCheckoutTables {
			why[t] = reason
		}
	}
	if why["purchase_orders"] == "" {
		reason, err := c.purchaseOrderAccess(ctx)
		if err != nil {
			return Discovery{}, err
		}
		for _, t := range shopifyPurchaseTables {
			why[t] = reason
		}
	}
	if err := c.apartAccess(ctx, why); err != nil {
		return Discovery{}, err
	}
	if why["gift_cards"] == "" {
		reason, err := c.giftCardAccess(ctx)
		if err != nil {
			return Discovery{}, err
		}
		why["gift_cards"] = reason
		why[shopifyGiftCardTransactions] = shopifyFirst(why[shopifyGiftCardTransactions], reason)
	}
	if why[shopifyGiftCardTransactions] == "" {
		reason, err := c.optional(ctx, "giftCards(first: 1) { edges { node { id transactions(first: 1) { edges { node { id } } } } } }")
		if err != nil {
			return Discovery{}, err
		}
		why[shopifyGiftCardTransactions] = reason
	}
	var customer shopifyNode
	if why["customers"] == "" {
		reason, node, err := c.firstCustomer(ctx)
		if err != nil {
			return Discovery{}, err
		}
		why["customers"], customer = reason, node
	}
	if why["payments_balances"] == "" {
		reason, err := c.payments(ctx)
		if err != nil {
			return Discovery{}, err
		}
		for _, t := range shopifyPaymentsTables {
			why[t] = shopifyFirst(why[t], reason)
		}
	}
	var d Discovery
	for _, t := range shopifyTables {
		if t.name == shopifySales && !c.s.Sales {
			continue
		}
		if why[t.name] != "" {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: t.name, Reason: why[t.name]})
			continue
		}
		table := t.table()
		table.ForeignKeys = slices.DeleteFunc(table.ForeignKeys, func(fk ForeignKey) bool { return why[fk.ReferencedTable] != "" })
		d.Tables = append(d.Tables, table)
	}
	refusal, now := "", time.Now()
	for _, report := range shopifyReportDefs() {
		reason, passing := why[report.Name], false
		report.ForeignKeys = slices.DeleteFunc(report.ForeignKeys, func(fk ForeignKey) bool { return why[fk.ReferencedTable] != "" })
		if reason == "" {
			zone, err := shopifyZone(shop)
			if err == nil {
				last := shopifyLastCompleteDay(now, zone)
				err = c.readReport(ctx, report.Name, shop, zone, last, last, shopifyPreviewRows, func(_ string, row map[string]any) error {
					if src.ForSync {
						return nil
					}
					raw, err := json.Marshal(row)
					if err == nil {
						report.Preview = append(report.Preview, raw)
					}
					return err
				})
			}
			var alone *TableLimitError
			if errors.As(err, &alone) {
				reason, passing = strings.TrimPrefix(alone.Message, "table "+report.Name+" can't be synced: "), alone.Passing
				refusal = shopifyFirst(refusal, reason)
			} else if err != nil {
				return Discovery{}, err
			}
		}
		// A sync keeps a report that only failed for now: its read fails it
		// alone, so even a first sync reports it.
		if reason == "" || passing && src.ForSync {
			d.Tables = append(d.Tables, report)
		} else {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: report.Name, Reason: reason})
		}
	}
	if len(d.Tables) == 1 {
		if refusal != "" {
			return Discovery{}, refused(nil, "%s", refusal)
		}
		return Discovery{}, refused(nil, "this Shopify app has none of the access scopes Helix reads with; add read_orders, "+
			"read_customers, read_products or read_reports to the app's version, release it, then test again")
	}
	if src.ForSync {
		return d, nil
	}
	if slices.ContainsFunc(d.Tables, func(t Table) bool { op, ok := shopifyOpOf(t.Name); return ok && op.bulk }) {
		if err := c.bulkAllowed(ctx); err != nil {
			return Discovery{}, err
		}
	}
	d.Warnings = shopifyWarnings(c.s, why, customer, c.granted("read_all_orders"))
	if err := c.previews(ctx, d.Tables, shop); err != nil {
		return Discovery{}, err
	}
	return d, nil
}

// shopifyFirst is a table's first reason to be unavailable.
func shopifyFirst(reason, other string) string {
	if reason != "" {
		return reason
	}
	return other
}

// shopifyRecentOrders is the test's warning when the app lacks
// read_all_orders.
const shopifyRecentOrders = "Shopify gives this app only the orders of the last 60 days, as it lacks read_all_orders: " +
	"in the Dev Dashboard, open the app's Settings › Access requests and request Read all orders. Orders a sync has " +
	"read stay when they pass 60 days, and the first sync after Shopify grants it reads every order"

// shopifyWarnings are what a test says of data Shopify withholds: orders
// older than 60 days without read_all_orders (allOrders), and names,
// emails, phones and addresses (protected customer data's level 2) on a
// customer who has ordered but shows none of them.
func shopifyWarnings(s ShopifySettings, why map[string]string, customer shopifyNode, allOrders bool) []string {
	var out []string
	if why["orders"] == "" && !allOrders {
		out = append(out, shopifyRecentOrders)
	}
	if why["customers"] != "" || customer == nil || shopifyNumber(customer["numberOfOrders"]) == 0 {
		return out
	}
	for _, path := range []string{"firstName", "lastName", "defaultEmailAddress.emailAddress", "defaultPhoneNumber.phoneNumber"} {
		if shopifyAt(customer, path) != nil {
			return out
		}
	}
	if s.ClientID == "" {
		return append(out, "Shopify withholds customers' names, emails, phones and addresses from this app: a custom app "+
			"made in the Shopify admin reads them only on stores whose plan includes them. Use a Dev Dashboard app, and "+
			"request protected customer data access with names, emails, phones and addresses, to read them")
	}
	return append(out, "Shopify withholds customers' names, emails, phones and addresses from this app until it is "+
		"approved for them: in the Dev Dashboard, open the app's Settings › Access requests › Protected customer data, "+
		"click Manage, and request name, email, phone and address, then test again")
}

// Sync and SyncDocuments read one table through SyncPass. The syncer reads
// a PassKind's tables in one pass and calls neither.
func (k *shopifyKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return k.SyncDocuments(ctx, src, table, w, noDocuments{})
}

func (k *shopifyKind) SyncDocuments(ctx context.Context, src Source, table Table, rows RowWriter, docs DocumentWriter) (Table, error) {
	written, err := k.SyncPass(ctx, src, []Table{table}, map[string]RowWriter{table.Name: rows}, docs)
	return written[0], err
}

// SyncPass reads each table in full: the store's row from its details,
// each group of tables from one read (a bulk operation, or a paged list
// for the small ones), each read once however many of its tables are
// asked for. Bulk operations run at once, up to Shopify's limit, and their
// files are written one at a time as they finish. Without read_all_orders,
// the order tables keep the stored rows of orders past Shopify's 60 days,
// which the read can't see and which still stand; the balance history keeps
// the store's every earlier day; every other row the read leaves out was
// deleted, and goes. The fulfillments' lines and the sessions report come
// last, and one that fails, fails alone (TableFailer), as sales past what one
// table may hold do. With read_all_orders, the orders read are then held
// against Shopify's count of them (shortOrders).
func (k *shopifyKind) SyncPass(ctx context.Context, src Source, tables []Table, rows map[string]RowWriter, _ DocumentWriter) ([]Table, error) {
	c, err := k.client(src)
	if err != nil {
		return tables, err
	}
	shop, err := c.identity(ctx)
	if err != nil {
		return tables, err
	}
	asked := map[string]bool{}
	for _, t := range tables {
		if rows[t.Name] != nil {
			asked[t.Name] = true
		}
	}
	write := func(table string, row map[string]any) error {
		w := rows[table]
		if w == nil || !asked[table] {
			return nil
		}
		err := w.Write(row)
		if f, ok := w.(TableFailer); ok && err != nil && table == shopifySales {
			// Failed here, the sales go no further and the pass goes on, so
			// the store isn't read again for the other tables.
			asked[table] = false
			return f.FailTable(&TableLimitError{Message: "table " + table + " can't be synced: " + err.Error(), Err: err})
		}
		return err
	}
	if !c.granted("read_all_orders") {
		// Kept: orders older than Shopify's window that the read can't see,
		// and the rows of those orders. An order the window holds that the
		// read left out was deleted, and a row of an order it read that it
		// didn't write again (a line an edit took out) goes.
		window := time.Now().Add(-shopifyOrdersWindow)
		for _, t := range shopifyOrderTables {
			if !asked[t] {
				continue
			}
			var err error
			switch t {
			case "orders":
				err = keepUnwrittenBefore(rows[t], window, "created_at", "processed_at")
			case "return_lines":
				err = keepUnwrittenOf(rows[t], shopifyKeeper(rows, asked, "returns"), "return_id")
			default:
				err = keepUnwrittenOf(rows[t], shopifyKeeper(rows, asked, "orders"), "order_id")
			}
			if err != nil {
				return tables, err
			}
		}
	}
	if asked["shop"] {
		if err := write("shop", shopifyTableNamed("shop").row(shop)); err != nil {
			return tables, err
		}
	}
	if asked[shopifyBalanceHistory] {
		// Kept: this store's days before, and what a read earlier this day
		// found of a currency this one leaves out. A store the connection
		// read before takes its days with it, as it does its other rows.
		if keeper, ok := rows[shopifyBalanceHistory].(interface {
			KeepUnwrittenBeforeFor(string, string, map[string]time.Time) error
		}); ok {
			tomorrow := map[string]time.Time{shopifyString(shop["id"]): time.Now().UTC().AddDate(0, 0, 1)}
			if err := keeper.KeepUnwrittenBeforeFor("day", "shop_id", tomorrow); err != nil {
				return tables, err
			}
		}
	}
	if slices.ContainsFunc(shopifyBalanceTables, func(t string) bool { return asked[t] }) {
		balances, unread := c.balances(ctx, shop)
		for _, t := range shopifyBalanceTables {
			if !asked[t] {
				continue
			}
			err := unread
			for _, balance := range balances {
				if err = write(t, shopifyTableNamed(t).row(balance)); err != nil {
					break
				}
			}
			// Alone, so balances Shopify won't give never stop the orders.
			err = tableAlone(ctx, t, err)
			var alone *TableLimitError
			if w, ok := rows[t].(TableFailer); ok && errors.As(err, &alone) {
				err = w.FailTable(alone)
			}
			if err != nil {
				return tables, err
			}
		}
	}
	// The orders read, by month of processed_at (shortOrders), for the
	// tables of that read: an order it leaves out takes its lines and the
	// rest with it, and each table's full read may come due without orders.
	// Without read_all_orders the kept rows are not read again, so there is
	// nothing to count against.
	months := map[string]int{}
	var checked []Shortfaller
	for _, t := range tables {
		if w, ok := rows[t.Name].(Shortfaller); ok && k.Counts(t.Name) {
			checked = append(checked, w)
		}
	}
	canCount := c.granted("read_all_orders")
	counted := len(checked) > 0 && canCount
	if counted {
		if src.BeforeCount != nil {
			if err := src.BeforeCount(); err != nil {
				return tables, err
			}
		}
		plain := write
		write = func(table string, row map[string]any) error {
			if at, ok := row["processed_at"].(string); ok && table == "orders" && len(at) >= 7 && row["test"] != true {
				months[at[:7]]++
			}
			return plain(table, row)
		}
	}
	began := time.Now()
	var reads []shopifyRead
	for _, op := range shopifyOps {
		if !op.apart && op.name != shopifyGiftCardTransactions && slices.ContainsFunc(op.tables(), func(t string) bool { return asked[t] }) {
			reads = append(reads, shopifyRead{op: op})
		}
	}
	var refunds []shopifyRefundRef
	collect := func(table string, row map[string]any) error {
		if asked[shopifyRefundRestockItems] && table == "refunds" {
			refunds = append(refunds, shopifyRefundRefOf(row))
		}
		return write(table, row)
	}
	fulfillments, err := c.read(ctx, reads, asked[shopifyFulfillmentLines], collect, nil)
	if err != nil {
		return tables, err
	}
	if asked[shopifyFulfillmentLines] {
		err := c.lines(ctx, fulfillments, write)
		var alone *TableLimitError
		if w, ok := rows[shopifyFulfillmentLines].(TableFailer); ok && errors.As(err, &alone) {
			err = w.FailTable(alone)
		}
		if err != nil {
			return tables, err
		}
	}
	if asked[shopifyRefundRestockItems] {
		err := c.refundItems(ctx, refunds, write)
		var alone *TableLimitError
		if w, ok := rows[shopifyRefundRestockItems].(TableFailer); ok && errors.As(err, &alone) {
			err = w.FailTable(alone)
		}
		if err != nil {
			return tables, err
		}
	}
	if asked[shopifyGiftCardTransactions] {
		err := c.giftCardTransactions(ctx, write)
		var alone *TableLimitError
		if w, ok := rows[shopifyGiftCardTransactions].(TableFailer); ok && errors.As(err, &alone) {
			err = w.FailTable(alone)
		}
		if err != nil {
			return tables, err
		}
	}
	for _, report := range shopifyReportTables() {
		if !asked[report] {
			continue
		}
		// Every report ends on the day before the pass began, also when
		// midnight passes while it reads.
		first, err := c.s.sessionsStart(began.UTC())
		if err != nil {
			return tables, err
		}
		zone, err := shopifyZone(shop)
		if err == nil {
			last := shopifyLastCompleteDay(began, zone)
			from, to := first, last
			for _, r := range shopifyReports {
				if r.name == report {
					from, to = r.span(first, last)
				}
			}
			covers(rows[report], from, to)
			err = c.readReport(ctx, report, shop, zone, first, last, 0, write)
		}
		var alone *TableLimitError
		if w, ok := rows[report].(TableFailer); ok && errors.As(err, &alone) {
			err = w.FailTable(alone)
		}
		if err != nil {
			return tables, err
		}
	}
	// After every other table, as the last of them takes most of the time left.
	if err := c.readApart(ctx, asked, rows, write); err != nil {
		return tables, err
	}
	// Last, so a slow count takes no table's time.
	var short []model.TableShortfall
	if counted {
		short, counted = c.shortOrders(ctx, began, months)
	}
	for _, w := range checked {
		switch {
		case len(short) > 0:
			w.Short(shopifyShort(short), short)
		case !counted:
			w.Uncounted(!canCount)
		}
	}
	return tables, nil
}

// shopifyOrdersWindow is how far back an app without read_all_orders sees
// orders, less a day for the edge of Shopify's 60 days: an order older
// than that which a read leaves out is one it can't see, not a delete.
const shopifyOrdersWindow = 59 * 24 * time.Hour

// shopifyKeeper is the writer of table when the read asks for it, else nil:
// a parent the read doesn't write keeps nothing to go by.
func shopifyKeeper(rows map[string]RowWriter, asked map[string]bool, table string) RowWriter {
	if !asked[table] {
		return nil
	}
	return rows[table]
}

// shopifyTokens are client credentials tokens a process holds.
type shopifyTokens struct {
	mu   sync.Mutex
	held map[string]shopifyToken
}
