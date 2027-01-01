package connector

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

// Bulk operations: how Shopify reads a large set of objects. A query is
// started, runs on Shopify's side (up to 10 days; five at once per app and
// store), and leaves one JSONL file: a line per object, a nested
// connection's nodes on lines of their own naming their parent
// (__parentId), and lists inline on their parent's line.
var (
	// shopifyBulkAtOnce is how many bulk reads run at once: Shopify's limit
	// per app and store.
	shopifyBulkAtOnce = 5
	// shopifyPollFast is how often a bulk read is asked about in its first
	// minute, shopifyPollSlow after it, and shopifyBusyWait how long a read
	// waits for a slot when the app already runs five. Tests shorten them.
	shopifyPollFast = 5 * time.Second
	shopifyPollSlow = 30 * time.Second
	shopifyBusyWait = 30 * time.Second
	// shopifyChangedCap bounds the objects a change read takes of one
	// group: past it (an import, a bulk edit), the group's tables are reset
	// and read in full in the same sync.
	shopifyChangedCap int64 = 200_000
)

const (
	// shopifyBulkTries is how many times a bulk read Shopify failed on its
	// side (INTERNAL_SERVER_ERROR, TIMEOUT, CANCELED) is started.
	shopifyBulkTries = 3
	// shopifyBusyTries is how many times a read waits for a slot.
	shopifyBusyTries = 20
	// shopifyDownloadTries is how many times a download cut off is resumed.
	shopifyDownloadTries = 3
)

// shopifyLevel is one connection a read follows: its field and fixed
// arguments, the table its nodes fill and the tables their inline lists
// fill, what its nodes select besides, its nodes' __typename (several, spaced,
// for an interface's), and the connections under them.
type shopifyLevel struct {
	field, args, table, typename, sel string
	lists                             []string
	children                          []*shopifyLevel
	// after are tables a later read fills from this level's rows.
	after []string
}

// shopifyOp is one read of a group of tables: a bulk read, or a paged one
// of page nodes at a time for the small ones. path are the fields above
// its root connection (shopifyPaymentsAccount). since is its change
// filter, or nil for a group read in full on every sync. adjustments
// marks the read of an order's agreements and returns, routed by parent
// (shopifyRouter.adjust), and group its bulk read's groupObjects. whole
// refuses a bulk file without as many nodes, nested ones included, as
// Shopify's objectCount: the root count alone misses a child left out.
type shopifyOp struct {
	name        string
	path        []string
	root        *shopifyLevel
	bulk, group bool
	whole       bool
	adjustments bool
	// apart is read after the others, and one that fails, fails its tables
	// alone (readApart).
	apart bool
	page  int
	since func(at time.Time) string
	// custom reads an op the query can't be rendered for, in full.
	custom func(c *shopifyClient, ctx context.Context, preview bool, each func(shopifyNode) error) error
}

// shopifyAfter is a filter on field from at.
func shopifyAfter(field string, back time.Duration) func(time.Time) string {
	return func(at time.Time) string {
		return field + ":>='" + at.Add(-back).UTC().Format(time.RFC3339) + "'"
	}
}

// shopifyDayAfter is a filter on field from at's day: Shopify matches the
// customers' updated_at by whole days, in the store's time zone. A day
// 14 hours before at, in UTC, starts before at in every time zone.
func shopifyDayAfter(field string) func(time.Time) string {
	return func(at time.Time) string {
		return field + ":>='" + at.Add(-14*time.Hour).UTC().Format(time.DateOnly) + "'"
	}
}

// shopifyRecent is how far back payouts and balance transactions are read
// again: a pending one is paid within days, and nothing marks the change.
// One that changes later is read again by the daily reconcile.
const shopifyRecent = 30 * 24 * time.Hour

// shopifyAgreementFields are what an agreement selects: its reason and
// time, and the refund or return it is.
const shopifyAgreementFields = "happenedAt reason ... on RefundAgreement { refund { id } } ... on ReturnAgreement { return { id } }"

// shopifyOps are the reads, in the order SyncPass starts them: the
// largest bulk reads first.
var shopifyOps = []shopifyOp{
	{name: "orders", bulk: true, since: shopifyAfter("updated_at", 0),
		root: &shopifyLevel{field: "orders", typename: "Order", table: "orders",
			lists: []string{"order_transactions", "refunds", "fulfillments"}, after: []string{shopifyFulfillmentLines, shopifyRefundRestockItems},
			children: []*shopifyLevel{{field: "lineItems", typename: "LineItem", table: "order_lines"},
				{field: "shippingLines", args: "includeRemovals: true", typename: "ShippingLine", table: "shipping_lines"}}}},
	// Shopify works an order's visits out after taking it, not always
	// moving updated_at: orders of the two days before the cursor are read again.
	{name: "order_journeys", bulk: true, since: shopifyAfter("updated_at", 48*time.Hour),
		root: &shopifyLevel{field: "orders", typename: "Order", table: "order_journeys"}},
	// An order's adjustments: the sales of its agreements (sales; those of
	// refunds and returns are refund_lines too), and its returns with their
	// lines. Grouped, so an order's adjustments follow it.
	{name: "adjustments", bulk: true, group: true, adjustments: true, since: shopifyAfter("updated_at", 0),
		root: &shopifyLevel{field: "orders", typename: "Order", children: []*shopifyLevel{
			{field: "agreements", sel: shopifyAgreementFields, children: []*shopifyLevel{{field: "sales", table: shopifySales}}},
			{field: "returns", typename: "Return", table: "returns",
				children: []*shopifyLevel{{field: "returnLineItems", table: "return_lines"}}}}}},
	{name: "customers", bulk: true, since: shopifyDayAfter("updated_at"),
		root: &shopifyLevel{field: "customers", typename: "Customer", table: "customers"}},
	// A checkout Shopify drops leaves no trace: read in full.
	{name: "abandoned_checkouts", bulk: true, root: &shopifyLevel{field: "abandonedCheckouts", typename: "AbandonedCheckout",
		table: "abandoned_checkouts", children: []*shopifyLevel{{field: "lineItems", typename: "AbandonedCheckoutLineItem",
			table: "abandoned_checkout_lines"}}}},
	{name: "products", bulk: true, since: shopifyAfter("updated_at", 0),
		root: &shopifyLevel{field: "products", typename: "Product", table: "products",
			children: []*shopifyLevel{{field: "variants", typename: "ProductVariant", table: "product_variants"}}}},
	// Inventory moves without its item's updated_at: read in full.
	{name: "inventory", bulk: true, root: &shopifyLevel{field: "inventoryItems", typename: "InventoryItem", table: "inventory_items",
		children: []*shopifyLevel{{field: "inventoryLevels", typename: "InventoryLevel", table: "inventory_levels"}}}},
	{name: "balance_transactions", bulk: true, path: []string{"shopifyPaymentsAccount"}, since: shopifyAfter("processed_at", shopifyRecent),
		root: &shopifyLevel{field: "balanceTransactions", typename: "ShopifyPaymentsBalanceTransaction", table: "balance_transactions"}},
	{name: "purchase_orders", custom: (*shopifyClient).purchaseOrders, root: &shopifyLevel{field: "inventoryPurchaseOrders",
		typename: "InventoryPurchaseOrder", table: "purchase_orders", children: []*shopifyLevel{{field: "lineItems",
			typename: "InventoryPurchaseOrderLineItem", table: "purchase_order_lines"}}}},
	// The components of bundles, of the products that hold any: a component
	// has no updated_at, nor do the docs say its product's moves, so they are
	// read in full.
	{name: shopifyVariantComponents, bulk: true, whole: true, apart: true, root: &shopifyLevel{field: "products",
		args: `query: "has_variant_with_components:true"`, typename: "Product", children: []*shopifyLevel{{field: "variants",
			typename: "ProductVariant", children: []*shopifyLevel{{field: "productVariantComponents",
				typename: "ProductVariantComponent", table: shopifyVariantComponents}}}}}},
	// Transfers have no updated_at to follow: read in full. The shipments'
	// lines have a read of their own, as they need a scope more. Grouped, so
	// a shipment's lines follow it.
	{name: "inventory_transfers", bulk: true, whole: true, apart: true, root: &shopifyLevel{field: "inventoryTransfers",
		typename: "InventoryTransfer", table: "inventory_transfers", children: []*shopifyLevel{{field: "lineItems",
			typename: "InventoryTransferLineItem", table: "inventory_transfer_lines"}}}},
	{name: shopifyShipmentLines, bulk: true, group: true, whole: true, apart: true, root: &shopifyLevel{field: "inventoryTransfers",
		typename: "InventoryTransfer", children: []*shopifyLevel{{field: "shipments", typename: "InventoryShipment",
			sel: "name status dateShipped dateReceived tracking { arrivesAt }", children: []*shopifyLevel{{field: "lineItems",
				typename: "InventoryShipmentLineItem", table: shopifyShipmentLines}}}}}},
	{name: "locations", page: 100, root: &shopifyLevel{field: "locations", args: "includeInactive: true, includeLegacy: true", typename: "Location", table: "locations"}},
	{name: "discounts", page: 100, root: &shopifyLevel{field: "discountNodes", typename: "DiscountNode", table: "discounts"}},
	// A card's balance moves as it is spent: read in full, and in bulk, as a
	// paged list ends at 25,000 cards.
	{name: "gift_cards", bulk: true, root: &shopifyLevel{field: "giftCards", typename: "GiftCard", table: "gift_cards"}},
	{name: shopifyGiftCardTransactions, bulk: true, whole: true, root: &shopifyLevel{field: "giftCards", typename: "GiftCard",
		children: []*shopifyLevel{{field: "transactions", table: shopifyGiftCardTransactions,
			typename: "GiftCardCreditTransaction GiftCardDebitTransaction GiftCardCashOutTransaction"}}}},
	// A payout's summary holds ten amounts: 50 a page keeps a query under
	// Shopify's cost of 1,000.
	{name: "payouts", page: 50, path: []string{"shopifyPaymentsAccount"}, since: shopifyAfter("issued_at", shopifyRecent),
		root: &shopifyLevel{field: "payouts", typename: "ShopifyPaymentsPayout", table: "payouts"}},
	{name: "disputes", page: 100, path: []string{"shopifyPaymentsAccount"},
		root: &shopifyLevel{field: "disputes", typename: "ShopifyPaymentsDispute", table: "disputes"}},
}

// tables are the tables the read fills, in its levels' order.
func (op shopifyOp) tables() []string {
	var out []string
	var walk func(l *shopifyLevel)
	walk = func(l *shopifyLevel) {
		if l.table != "" {
			out = append(out, l.table)
		}
		out = append(out, l.lists...)
		out = append(out, l.after...)
		for _, c := range l.children {
			walk(c)
		}
	}
	walk(op.root)
	if op.adjustments { // the sales level's rows are refund_lines too
		out = append(out, "refund_lines")
	}
	return out
}

// shopifyOpOf is the read that fills table.
func shopifyOpOf(table string) (shopifyOp, bool) {
	i := slices.IndexFunc(shopifyOps, func(op shopifyOp) bool { return slices.Contains(op.tables(), table) })
	if i < 0 {
		return shopifyOp{}, false
	}
	return shopifyOps[i], true
}

// shopifyNested is the most nodes a paged read asks for under each of its
// nodes, and of each inline list: a test's preview needs a few.
const shopifyNested = 2

// query is the read's text: a bulk read's when page is 0, else a paged
// one's of page nodes after $after, filtered by filter when it isn't "".
// granted says which of the columns' extra scopes the app has.
func (op shopifyOp) query(filter string, page int, granted func(string) bool) string {
	args := func(level *shopifyLevel, root bool) string {
		var parts []string
		switch {
		case page > 0 && root:
			parts = append(parts, "first: "+strconv.Itoa(page), "after: $after")
		case page > 0:
			parts = append(parts, "first: "+strconv.Itoa(min(page, shopifyNested)))
		}
		if level.args != "" {
			parts = append(parts, level.args)
		}
		if root && filter != "" {
			var quoted strings.Builder // a GraphQL string is written as JSON writes one, its > and < as they are
			encoder := json.NewEncoder(&quoted)
			encoder.SetEscapeHTML(false)
			_ = encoder.Encode(filter)
			parts = append(parts, "query: "+strings.TrimSuffix(quoted.String(), "\n"))
		}
		if len(parts) == 0 {
			return ""
		}
		return "(" + strings.Join(parts, ", ") + ")"
	}
	var render func(level *shopifyLevel, root bool) string
	render = func(level *shopifyLevel, root bool) string {
		parts := []string{"__typename id"}
		if level.table != "" {
			parts = append(parts, shopifyTableNamed(level.table).selection(granted))
		}
		for _, name := range level.lists {
			t := shopifyTableNamed(name)
			list := t.list
			if page > 0 {
				list += "(first: " + strconv.Itoa(shopifyNested) + ")"
			}
			parts = append(parts, list+" { id "+t.selection(granted)+" }")
		}
		if level.sel != "" {
			parts = append(parts, level.sel)
		}
		for _, c := range level.children {
			parts = append(parts, render(c, false))
		}
		body := "edges { node { " + strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), " ") + " } }"
		if root && page > 0 {
			body += " pageInfo { hasNextPage endCursor }"
		}
		return level.field + args(level, root) + " { " + body + " }"
	}
	q := render(op.root, true)
	for _, field := range slices.Backward(op.path) {
		q = field + " { " + q + " }"
	}
	if page > 0 {
		return "query Page($after: String) { " + q + " }"
	}
	return "{ " + q + " }"
}

// shopifyRead is one read a sync makes: op, from since (zero: in full).
type shopifyRead struct {
	op    shopifyOp
	since time.Time
}

// filter is the read's change filter, "" for a read in full.
func (r shopifyRead) filter() string {
	if r.since.IsZero() || r.op.since == nil {
		return ""
	}
	return r.op.since(r.since)
}

// read makes reads and writes each node's rows: the paged ones in turn,
// the bulk ones at once, up to shopifyBulkAtOnce, each file written as its
// read finishes. A full read whose bulk file holds nothing while the store
// has something is refused (checkEmpty); a change read past
// shopifyChangedCap objects writes nothing and is handed to tooMany. With
// lines, it returns the fulfillments of the orders read, for lines to read.
func (c *shopifyClient) read(ctx context.Context, reads []shopifyRead, lines bool,
	write func(table string, row map[string]any) error, tooMany func(shopifyRead)) (fulfillments []shopifyFulfillment, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type finished struct {
		read shopifyRead
		bulk shopifyBulk
		err  error
	}
	var bulk []shopifyRead
	for _, r := range reads {
		if r.op.bulk {
			bulk = append(bulk, r)
		}
	}
	results := make(chan finished, len(bulk))
	slots := make(chan struct{}, shopifyBulkAtOnce)
	for _, r := range bulk {
		go func() {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				results <- finished{read: r, err: ctx.Err()}
				return
			}
			b, err := c.bulk(ctx, r.op, r.op.query(r.filter(), 0, c.granted))
			<-slots
			results <- finished{read: r, bulk: b, err: err}
		}()
	}
	for _, r := range reads {
		if r.op.bulk {
			continue
		}
		router := newShopifyRouter(r.op, write)
		if err := c.paged(ctx, r.op, r.filter(), false, router.route); err != nil {
			return nil, err
		}
	}
	for range bulk {
		// Nothing arrives until Shopify has prepared one of the reads left.
		waited := reportWait(ctx)
		f := <-results
		waited()
		if f.err != nil {
			return nil, f.err
		}
		if !f.read.since.IsZero() && f.bulk.objects > shopifyChangedCap && tooMany != nil {
			tooMany(f.read)
			continue
		}
		router := newShopifyRouter(f.read.op, write)
		router.lines = lines
		if err := c.download(ctx, f.read.op.name, f.bulk, router.route); err != nil {
			return nil, err
		}
		if len(f.read.op.path) == 0 && router.roots != f.bulk.roots {
			return nil, refused(nil, "Shopify's bulk read of the store's %s holds %d of its %d objects; Helix will retry",
				f.read.op.name, router.roots, f.bulk.roots)
		}
		if f.read.op.whole && router.nodes != f.bulk.objects {
			return nil, refused(nil, "Shopify's bulk read of the store's %s holds %d of its %d objects, nested ones included; Helix will retry",
				f.read.op.name, router.nodes, f.bulk.objects)
		}
		if f.read.since.IsZero() && router.roots == 0 {
			if err := c.checkEmpty(ctx, f.read.op); err != nil {
				return nil, err
			}
		}
		fulfillments = append(fulfillments, router.fulfillments...)
	}
	return fulfillments, nil
}

// paged reads op a page at a time, each node (its nested connections' too,
// after it, naming it as their parent as a bulk file does) to each: every
// page, or one of shopifyPreviewRows for a preview.
func (c *shopifyClient) paged(ctx context.Context, op shopifyOp, filter string, preview bool, each func(shopifyNode) error) error {
	if op.custom != nil {
		return op.custom(c, ctx, preview, each)
	}
	page := op.page
	if preview || page == 0 {
		page = shopifyPreviewRows
	}
	query := op.query(filter, page, c.granted)
	var after any
	for {
		var data shopifyNode
		if err := c.graphql(ctx, query, map[string]any{"after": after}, &data); err != nil {
			return err
		}
		var v any = data
		for _, field := range append(slices.Clone(op.path), op.root.field) {
			v = shopifyAt(asNode(v), field)
		}
		conn := asNode(v)
		if conn == nil {
			return nil // a store without the account the path names
		}
		if err := shopifyFlatten(conn, "", each); err != nil {
			return err
		}
		next, _ := shopifyAt(conn, "pageInfo.hasNextPage").(bool)
		cursor := shopifyString(shopifyAt(conn, "pageInfo.endCursor"))
		if preview || !next || cursor == "" {
			return nil
		}
		after = cursor
	}
}

// asNode is v as an object, nil when it isn't one.
func asNode(v any) shopifyNode {
	m, _ := v.(map[string]any)
	return m
}

// shopifyFlatten hands each node of a connection to each, then the nodes
// of the connections it holds, each naming it as __parentId (when parent,
// the connection's own parent, isn't ""), as a bulk file lays them out.
func shopifyFlatten(conn shopifyNode, parent string, each func(shopifyNode) error) error {
	edges, _ := conn["edges"].([]any)
	for _, e := range edges {
		node := asNode(shopifyAt(asNode(e), "node"))
		if node == nil {
			continue
		}
		nested := map[string]shopifyNode{}
		for field, v := range node {
			if m := asNode(v); m != nil && m["edges"] != nil {
				nested[field] = m
				delete(node, field)
			}
		}
		if parent != "" {
			node["__parentId"] = parent
		}
		if err := each(node); err != nil {
			return err
		}
		for _, field := range slices.Sorted(maps.Keys(nested)) {
			if err := shopifyFlatten(nested[field], shopifyString(node["id"]), each); err != nil {
				return err
			}
		}
	}
	return nil
}

// shopifyRouter writes a read's nodes as rows of their tables, counting
// them all and the root's.
type shopifyRouter struct {
	op     shopifyOp
	write  func(table string, row map[string]any) error
	byType map[string]*shopifyLevel
	// under is how the id of a node's parent starts, by the node's typename.
	under map[string]string
	// seen are the ids read so far that others may be under, of a read that
	// checks its whole file, and the keys of a table's rows that isn't keyed
	// by id.
	seen  map[string]bool
	nodes int64
	roots int64
	// order is the order whose adjustments follow, with its agreements
	// (by id) and returns.
	order      string
	agreements map[string]shopifyNode
	returns    map[string]bool
	// above are the nodes without a table of the root being read, by id, of a
	// grouped read: the rows under them name them as "parent".
	above map[string]shopifyNode
	// lines set: fulfillments are kept, to read their lines.
	lines        bool
	fulfillments []shopifyFulfillment
}

func newShopifyRouter(op shopifyOp, write func(table string, row map[string]any) error) *shopifyRouter {
	r := &shopifyRouter{op: op, write: write, byType: map[string]*shopifyLevel{}, under: map[string]string{}, seen: map[string]bool{}}
	var walk func(l *shopifyLevel)
	walk = func(l *shopifyLevel) {
		for _, name := range strings.Fields(l.typename) {
			r.byType[name] = l
		}
		for _, c := range l.children {
			for _, name := range strings.Fields(c.typename) {
				r.under[name] = "gid://shopify/" + l.typename + "/"
			}
			walk(c)
		}
	}
	walk(op.root)
	return r
}

// route writes one node's rows.
func (r *shopifyRouter) route(n shopifyNode) error {
	parent := shopifyString(n["__parentId"])
	r.nodes++
	if parent == "" {
		r.roots++
	}
	if r.op.adjustments {
		return r.adjust(n, parent)
	}
	typename := shopifyString(n["__typename"])
	level, ok := r.byType[typename]
	switch {
	case !ok && typename == "ShopifyPaymentsAccount": // the account the path names, if a bulk file lists it
		r.roots--
		return nil
	case !ok:
		return refused(nil, "Shopify's read of the store's %s held a %q, which Helix doesn't read", r.op.name, typename)
	}
	// Only of the reads that check their whole file: their parents are one
	// type each, and come first.
	if r.op.whole {
		if strings.TrimRight(parent, "0123456789") != r.under[typename] || parent != "" && !r.seen[parent] {
			return refused(nil, "Shopify's read of the store's %s held a %s under the wrong parent; Helix will retry", r.op.name, typename)
		}
		if len(level.children) > 0 {
			r.seen[shopifyString(n["id"])] = true
		}
	}
	// Only of a grouped file: elsewhere the next root may come before this
	// one's children.
	if r.op.group && r.op.root.table == "" {
		if parent == "" {
			r.above = map[string]shopifyNode{}
		} else if r.above[parent] == nil {
			return refused(nil, "Shopify's read of the store's %s held a %s before its parent; Helix will retry", r.op.name, typename)
		}
		if level.table == "" {
			r.above[shopifyString(n["id"])] = n
		}
		n["parent"] = r.above[parent]
	}
	return r.emit(level.table, level.lists, n)
}

// emit writes table's row of n, and the rows of its inline lists.
func (r *shopifyRouter) emit(table string, lists []string, n shopifyNode) error {
	if table != "" {
		t := shopifyTableNamed(table)
		row := t.row(n)
		if t.key != nil {
			var ids []string
			for _, column := range t.key {
				id := shopifyString(row[column])
				if id == "" {
					return refused(nil, "Shopify's read of the store's %s held a row without its %s; Helix will retry", table, column)
				}
				ids = append(ids, id)
			}
			key := strings.Join(ids, " with ")
			if r.seen[key] {
				return refused(nil, "Shopify's read of the store's %s listed %s twice; Helix will retry", table, key)
			}
			r.seen[key] = true
		}
		if err := r.write(table, row); err != nil {
			return err
		}
	}
	for _, name := range lists {
		t := shopifyTableNamed(name)
		items, _ := n[t.list].([]any)
		for _, item := range items {
			m := asNode(item)
			if m == nil {
				continue
			}
			m["__parentId"] = n["id"]
			if r.lines && t.name == "fulfillments" {
				r.fulfillments = append(r.fulfillments, shopifyFulfillment{id: shopifyString(m["id"]), order: shopifyString(n["id"])})
			}
			if err := r.write(t.name, t.row(m)); err != nil {
				return err
			}
		}
	}
	return nil
}

// adjust routes an order's adjustments by parent: an order, then its
// agreements and returns, each followed by its sales or lines (the bulk
// read groups them so). A sale is written with its agreement's details,
// and one of a refund's or return's agreement is a refund line too. A node
// whose parent the read hasn't given is refused: the file is out of order.
func (r *shopifyRouter) adjust(n shopifyNode, parent string) error {
	id := shopifyString(n["id"])
	switch {
	case parent == "":
		r.order, r.agreements, r.returns = id, map[string]shopifyNode{}, map[string]bool{}
		return nil
	case parent == r.order && shopifyString(n["__typename"]) == "Return":
		r.returns[id] = true
		return r.emit("returns", nil, n)
	case parent == r.order:
		r.agreements[id] = n
		return nil
	case r.agreements[parent] != nil:
		a := r.agreements[parent]
		n["agreement"] = map[string]any{"order": r.order, "refund": a["refund"], "return": a["return"], "reason": a["reason"],
			"happenedAt": a["happenedAt"]}
		if err := r.emit(shopifySales, nil, n); err != nil {
			return err
		}
		switch shopifyString(a["__typename"]) {
		case "RefundAgreement", "ReturnAgreement":
			return r.emit("refund_lines", nil, n)
		}
		return nil
	case r.returns[parent]:
		return r.emit("return_lines", nil, n)
	}
	return refused(nil, "Shopify's bulk read of the store's order adjustments came out of order; Helix will retry")
}

// shopifyBulk is a finished bulk read: its file (url "" when it holds
// nothing), the file's size, and the objects and root objects Shopify
// says it read.
type shopifyBulk struct {
	url            string
	size           int64
	objects, roots int64
}

// shopifyBusyRE is Shopify refusing a bulk read because the app runs as
// many as it may.
var shopifyBusyRE = regexp.MustCompile(`(?i)already in progress|limit|maximum|too many`)

// bulk runs query as a bulk read and waits for it: a running read of the
// same text (a sync's earlier attempt's) is taken up rather than started
// again (the sync's cursor is no newer than it: cursorFrom), a read Shopify
// failed on its side is started again, and its result names its file.
func (c *shopifyClient) bulk(ctx context.Context, op shopifyOp, query string) (shopifyBulk, error) {
	id, err := c.running(ctx, query)
	if err != nil {
		return shopifyBulk{}, err
	}
	for try := 1; ; try++ {
		if id == "" {
			if id, err = c.startBulk(ctx, op, query); err != nil {
				return shopifyBulk{}, err
			}
		}
		state, b, err := c.waitBulk(ctx, op, id)
		if err != nil {
			return shopifyBulk{}, err
		}
		switch {
		case state == "COMPLETED":
			return b, nil
		case state == "ACCESS_DENIED":
			return shopifyBulk{}, refused(nil, "Shopify refused the app the bulk read of the store's %s: check the app's "+
				"access scopes and its protected customer data access", op.name)
		case try < shopifyBulkTries:
			id = ""
			continue
		}
		return shopifyBulk{}, refused(nil, "Shopify's bulk read of the store's %s failed (%s); Helix will retry", op.name, state)
	}
}

// running is the id of the app's bulk read of query still running or
// created, "" for none.
func (c *shopifyClient) running(ctx context.Context, query string) (string, error) {
	reads, err := c.underway(ctx)
	if err != nil {
		return "", err
	}
	for _, r := range reads {
		if r.Query == query {
			return r.ID, nil
		}
	}
	return "", nil
}

// shopifyUnderway is a bulk read of the app that hasn't ended.
type shopifyUnderway struct {
	ID        string    `json:"id"`
	Query     string    `json:"query"`
	CreatedAt time.Time `json:"createdAt"`
}

// underway are the app's bulk reads still running or created.
func (c *shopifyClient) underway(ctx context.Context) ([]shopifyUnderway, error) {
	var data struct {
		Ops struct {
			Nodes []shopifyUnderway `json:"nodes"`
		} `json:"bulkOperations"`
	}
	err := c.graphql(ctx, `query Running { bulkOperations(first: 10, query: "operation_type:query AND (status:running OR status:created)") `+
		`{ nodes { id query createdAt } } }`, nil, &data)
	return data.Ops.Nodes, err
}

// startBulk starts query, waiting for a slot while the app runs as many
// bulk reads as Shopify allows. A start Shopify answered with a server
// error may have started it: the read running is taken up, and only with
// none is it started again.
func (c *shopifyClient) startBulk(ctx context.Context, op shopifyOp, query string) (string, error) {
	unsure := 0
	for try := 1; ; try++ {
		var data struct {
			Run struct {
				Op *struct {
					ID string `json:"id"`
				} `json:"bulkOperation"`
				UserErrors []struct {
					Message string `json:"message"`
				} `json:"userErrors"`
			} `json:"bulkOperationRunQuery"`
		}
		err := c.graphql(ctx, "mutation Run($query: String!, $group: Boolean!) { bulkOperationRunQuery(query: $query, "+
			"groupObjects: $group) { bulkOperation { id status } userErrors { field message code } } }",
			map[string]any{"query": query, "group": op.group}, &data)
		if qe := (*shopifyQueryError)(nil); errors.As(err, &qe) && qe.bulkOff() {
			return "", refused(nil, "%s", shopifyBulkOff)
		}
		if u := (*shopifyUnsure)(nil); errors.As(err, &u) && unsure < maxRetries {
			unsure++
			id, err := c.running(ctx, query)
			if err != nil || id != "" {
				return id, err
			}
			if err := shopifySleep(ctx, retryBackoff(unsure, "")); err != nil {
				return "", err
			}
			continue
		}
		if err != nil {
			return "", err
		}
		if data.Run.Op != nil && data.Run.Op.ID != "" {
			return data.Run.Op.ID, nil
		}
		var messages []string
		for _, e := range data.Run.UserErrors {
			messages = append(messages, e.Message)
		}
		why := strings.Join(messages, "; ")
		if !shopifyBusyRE.MatchString(why) {
			return "", refused(nil, "Shopify refused the bulk read of the store's %s: %s", op.name, cmp.Or(why, "no reason given"))
		}
		if try >= shopifyBusyTries {
			return "", refused(nil, "the app runs as many bulk reads of the store as Shopify allows; Helix will retry")
		}
		if err := shopifySleep(ctx, shopifyBusyWait); err != nil {
			return "", err
		}
	}
}

// waitBulk asks about bulk read id until it ends, and returns how:
// COMPLETED with its file, ACCESS_DENIED, or the state or error code
// Shopify failed it with.
func (c *shopifyClient) waitBulk(ctx context.Context, op shopifyOp, id string) (string, shopifyBulk, error) {
	began := time.Now()
	for {
		var data struct {
			Op shopifyNode `json:"bulkOperation"`
		}
		err := c.graphql(ctx, "query Op($id: ID!) { bulkOperation(id: $id) { id status errorCode objectCount "+
			"rootObjectCount fileSize url partialDataUrl } }", map[string]any{"id": id}, &data)
		if err != nil {
			return "", shopifyBulk{}, err
		}
		if data.Op == nil {
			return "", shopifyBulk{}, refused(nil, "Shopify lost the bulk read of the store's %s; Helix will retry", op.name)
		}
		switch status := shopifyString(data.Op["status"]); status {
		case "COMPLETED":
			return status, shopifyBulk{url: shopifyString(data.Op["url"]), size: shopifyNumber(data.Op["fileSize"]),
				objects: shopifyNumber(data.Op["objectCount"]), roots: shopifyNumber(data.Op["rootObjectCount"])}, nil
		case "FAILED":
			return cmp.Or(shopifyString(data.Op["errorCode"]), status), shopifyBulk{}, nil
		case "CANCELED", "EXPIRED":
			return status, shopifyBulk{}, nil
		}
		wait := shopifyPollSlow
		if time.Since(began) < time.Minute {
			wait = shopifyPollFast
		}
		if err := shopifySleep(ctx, wait); err != nil {
			return "", shopifyBulk{}, err
		}
	}
}

// download reads b's file a line at a time, each line's object to each,
// through the Guard. A connection cut off is resumed from the byte after
// the last whole line; a file whose last line has no newline, or whose
// size isn't the one Shopify gave, is refused as cut short before its
// rows publish. The file's signed address never appears in an error.
func (c *shopifyClient) download(ctx context.Context, name string, b shopifyBulk, each func(shopifyNode) error) error {
	if b.url == "" {
		if b.objects != 0 || b.roots != 0 {
			return refused(nil, "Shopify's bulk read of the store's %s gave no file for its %d objects; Helix will retry", name, b.objects)
		}
		return nil
	}
	// A file is read at https only, but for a test's store, served at http
	// with its files.
	u, err := url.Parse(b.url)
	if err != nil || u.Scheme != "https" && !(u.Scheme == "http" && strings.HasPrefix(c.base, "http://")) {
		return refused(nil, "Shopify's bulk read of the store's %s gave a file at an address Helix doesn't read; Helix will retry", name)
	}
	cut := func(why string) error {
		return refused(nil, "the file of Shopify's bulk read of the store's %s was %s; Helix will retry", name, why)
	}
	var offset int64
	for try := 1; ; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return cut("unreadable")
		}
		if offset > 0 {
			req.Header.Set("Range", "bytes="+strconv.FormatInt(offset, 10)+"-")
		}
		res, err := c.k.files.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if try < shopifyDownloadTries {
				continue
			}
			return refused(shopifyCause(err), "could not download the file of Shopify's bulk read of the store's %s; Helix will retry", name)
		}
		switch {
		case offset == 0 && res.StatusCode == http.StatusOK, offset > 0 && res.StatusCode == http.StatusPartialContent:
		default:
			res.Body.Close()
			return cut(fmt.Sprintf("refused (HTTP %d)", res.StatusCode))
		}
		reader := bufio.NewReaderSize(res.Body, 1<<20)
		var readErr error
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 && line[len(line)-1] == '\n' {
				offset += int64(len(line))
				decoder := json.NewDecoder(bytes.NewReader(line))
				decoder.UseNumber()
				var node shopifyNode
				if derr := decoder.Decode(&node); derr != nil || node == nil {
					res.Body.Close()
					return cut("malformed")
				}
				if werr := each(node); werr != nil {
					res.Body.Close()
					return werr
				}
				continue
			}
			if errors.Is(err, io.EOF) && len(line) > 0 {
				res.Body.Close()
				return cut("cut short: its last line has no end")
			}
			readErr = err
			break
		}
		res.Body.Close()
		if errors.Is(readErr, io.EOF) {
			if offset != b.size {
				return cut(fmt.Sprintf("cut short: %d of its %d bytes", offset, b.size))
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if try >= shopifyDownloadTries {
			return refused(shopifyCause(readErr), "could not download the file of Shopify's bulk read of the store's %s; Helix will retry", name)
		}
	}
}

// shopifyFulfillment is a fulfillment whose lines are to be read.
type shopifyFulfillment struct{ id, order string }

// A request reads the first lines of shopifyFulfillmentBatch fulfillments,
// shopifyFulfillmentFirst each, which keeps its cost under Shopify's 1,000.
// shopifyLinesAtOnce run at once: one at a time leaves most of what the
// larger plans restore each second unspent.
const (
	shopifyFulfillmentBatch = 10
	shopifyFulfillmentFirst = 25
	shopifyFulfillmentNext  = 100
	shopifyLinesAtOnce      = 4
)

const shopifyFulfillmentLineFields = "{ nodes { id quantity lineItem { id } } pageInfo { hasNextPage endCursor } }"

type shopifyFulfillmentLinePage struct {
	Lines struct {
		Nodes    []shopifyNode `json:"nodes"`
		PageInfo struct {
			HasNextPage bool   `json:"hasNextPage"`
			EndCursor   string `json:"endCursor"`
		} `json:"pageInfo"`
	} `json:"fulfillmentLineItems"`
}

// lines reads fulfillment_lines once every other table is in: its requests
// grow with the store's fulfillments, past what an attempt has for the
// largest. It takes at most half the time the attempt has left, which leaves
// the rest to publish what was read, and what keeps the lines from being
// read in it is that table's alone (a *TableLimitError).
func (c *shopifyClient) lines(ctx context.Context, fulfillments []shopifyFulfillment,
	write func(table string, row map[string]any) error) error {
	spare, cancel := ctx, func() {}
	if end, ok := ctx.Deadline(); ok {
		spare, cancel = context.WithTimeout(ctx, time.Until(end)/2)
	}
	defer cancel()
	err := c.fulfillmentLines(spare, fulfillments, write)
	if err != nil && ctx.Err() == nil && spare.Err() != nil {
		return &TableLimitError{Passing: true, Message: fmt.Sprintf("table %s can't be synced: reading the lines of %d fulfillments takes longer "+
			"than a sync has left after the other tables; leave it out in the connection's settings if you don't need it", shopifyFulfillmentLines, len(fulfillments))}
	}
	return tableAlone(ctx, shopifyFulfillmentLines, err)
}

// fulfillmentLines writes the fulfillment_lines rows of the fulfillments,
// shopifyLinesAtOnce requests at once. One deleted since its order was read
// has none.
func (c *shopifyClient) fulfillmentLines(ctx context.Context, fulfillments []shopifyFulfillment,
	write func(table string, row map[string]any) error) error {
	var mu sync.Mutex // a table's writer takes one row at a time
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(shopifyLinesAtOnce)
	for batch := range slices.Chunk(fulfillments, shopifyFulfillmentBatch) {
		g.Go(func() error {
			return c.fulfillmentBatch(ctx, batch, func(table string, row map[string]any) error {
				mu.Lock()
				defer mu.Unlock()
				return write(table, row)
			})
		})
	}
	return g.Wait()
}

// linesQuery is graphql for the lines' queries, which throttle each other:
// one Shopify's rate limit turned away as often as graphql asks waits for the
// limit to lift, while ctx leaves the time.
func (c *shopifyClient) linesQuery(ctx context.Context, query string, variables map[string]any, out any) error {
	for {
		err := c.graphql(ctx, query, variables, out)
		var limit *RateLimitError
		if end, ok := ctx.Deadline(); !errors.As(err, &limit) || !ok || limit.Until.After(end) {
			return err
		}
		if err := shopifySleep(ctx, time.Until(limit.Until)); err != nil {
			return err
		}
	}
}

// fulfillmentBatch writes the lines of one request's fulfillments, and of
// the further pages of those with more.
func (c *shopifyClient) fulfillmentBatch(ctx context.Context, batch []shopifyFulfillment,
	write func(table string, row map[string]any) error) error {
	table := shopifyTableNamed(shopifyFulfillmentLines)
	batchQuery := "query FulfillmentLines($ids: [ID!]!) { nodes(ids: $ids) { ... on Fulfillment { fulfillmentLineItems(first: " +
		strconv.Itoa(shopifyFulfillmentFirst) + ") " + shopifyFulfillmentLineFields + " } } }"
	nextQuery := "query FulfillmentLinePage($id: ID!, $after: String) { fulfillment(id: $id) { fulfillmentLineItems(first: " +
		strconv.Itoa(shopifyFulfillmentNext) + ", after: $after) " + shopifyFulfillmentLineFields + " } }"
	ids := make([]string, len(batch))
	for i, f := range batch {
		ids[i] = f.id
	}
	var data struct {
		Nodes []*shopifyFulfillmentLinePage `json:"nodes"`
	}
	if err := c.linesQuery(ctx, batchQuery, map[string]any{"ids": ids}, &data); err != nil {
		return err
	}
	if len(data.Nodes) != len(batch) {
		return refused(nil, "Shopify answered %d of %d fulfillments; Helix will retry", len(data.Nodes), len(batch))
	}
	for i, page := range data.Nodes {
		for page != nil {
			for _, n := range page.Lines.Nodes {
				n["__parentId"], n["__orderId"] = batch[i].id, batch[i].order
				if err := write(table.name, table.row(n)); err != nil {
					return err
				}
			}
			if !page.Lines.PageInfo.HasNextPage || page.Lines.PageInfo.EndCursor == "" {
				break
			}
			var next struct {
				Fulfillment *shopifyFulfillmentLinePage `json:"fulfillment"`
			}
			if err := c.linesQuery(ctx, nextQuery, map[string]any{"id": batch[i].id, "after": page.Lines.PageInfo.EndCursor}, &next); err != nil {
				return err
			}
			if next.Fulfillment == nil {
				return refused(nil, "Shopify dropped a fulfillment between its pages; Helix will retry")
			}
			page = next.Fulfillment
		}
	}
	return nil
}
