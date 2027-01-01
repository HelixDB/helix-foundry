package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

// shopifyOverlap is how far a cursor reaches back before the read that set
// it: Shopify's search finds an object a moment after it changes, and
// documents no bound on that.
const shopifyOverlap = 5 * time.Minute

// shopifyEventsKept is the oldest cursor a change read follows: Shopify
// keeps a destroy event, where change reads find a delete, for a year.
const shopifyEventsKept = 365 * 24 * time.Hour

// shopifyDeletesCap bounds the deletes a change read takes: past it, the
// tables the deletes are of are reset and read in full.
var shopifyDeletesCap = 1_000

// shopifyCursor is where each table's next change read begins, the store
// (its global id) it was taken in, and whether the app had read_all_orders
// when the order tables were last read in full: without it they hold what
// Shopify showed of the last 60 days, and the orders kept from before.
type shopifyCursor struct {
	Shop      string               `json:"shop"`
	Tables    map[string]time.Time `json:"tables"`
	AllOrders bool                 `json:"all_orders"`
}

// shopifyCursorAt is the cursor time of a read starting at start.
func shopifyCursorAt(start time.Time) time.Time {
	return start.Add(-shopifyOverlap).UTC().Truncate(time.Second)
}

// cursorFrom is the cursor time of a sync's attempt that starts reading at
// now: no newer than the app's oldest bulk read still underway, which the
// attempt may take up (bulk) and which holds nothing changed since it began.
func (c *shopifyClient) cursorFrom(ctx context.Context, now time.Time) (time.Time, error) {
	reads, err := c.underway(ctx)
	if err != nil {
		return time.Time{}, err
	}
	for _, r := range reads {
		if r.CreatedAt.Before(now) {
			now = r.CreatedAt
		}
	}
	return shopifyCursorAt(now), nil
}

// Capture follows the tables of the reads with a change filter (orders
// and their adjustments, customers, products, payouts and balance
// transactions); the store, inventory, locations, discounts and disputes,
// which are small or move without a date that says so, are read in full.
func (k *shopifyKind) Capture(_ Source, table string) Capture {
	if op, ok := shopifyOpOf(table); ok && op.since != nil {
		return CaptureCursor
	}
	return CaptureFull
}

// FullReadEvery spaces the full reads of the fulfillments' lines, whose
// requests grow with the store, and of the sales: a store too large to read
// them in one sync, or with more sales than one table may hold, tries again
// a day later, not at every sync.
func (k *shopifyKind) FullReadEvery(table string) time.Duration {
	if table == shopifyFulfillmentLines || table == shopifyRefundRestockItems || table == shopifySales {
		return 24 * time.Hour
	}
	return 0
}

// Start takes the cursor before the full read lists anything. It holds the
// tables whose full reads are spaced whether or not they are followed yet,
// as every cursor does (spaced): once a sync has read them in full
// (FullReadSpacer), the cursor it stores was taken before that read, and the
// next follows them.
func (k *shopifyKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	c, err := k.client(src)
	if err != nil {
		return Start{}, err
	}
	shop, err := c.identity(ctx)
	if err != nil {
		return Start{}, err
	}
	cursor := shopifyCursor{Shop: shopifyString(shop["id"]), AllOrders: c.granted("read_all_orders")}
	since, err := c.cursorFrom(ctx, time.Now())
	if err != nil {
		return Start{}, err
	}
	cursor.Tables = c.s.spaced(since)
	for _, t := range tables {
		cursor.Tables[t.Name] = since
	}
	raw, err := json.Marshal(cursor)
	return Start{Cursor: raw}, err
}

// spaced are the tables FullReadEvery spaces that these settings read, each
// at a time in a cursor.
func (s ShopifySettings) spaced(at time.Time) map[string]time.Time {
	tables := map[string]time.Time{shopifyFulfillmentLines: at, shopifyRefundRestockItems: at}
	if s.Sales {
		tables[shopifySales] = at
	}
	return tables
}

// Changes writes the deletes since the cursor (products', orders' and
// customers' destroy events), then each followed group's objects changed
// since its tables' cursor, read with the group's filter: every order
// changed with all its lines, transactions, refunds, fulfillments and
// adjustments, the customers changed on the cursor's day or after, every
// product changed with its variants, and the last 30 days of payouts and
// balance transactions. A table the cursor has no time for, or whose
// group changed past shopifyChangedCap objects, is reset and read in full;
// a cursor of another store, or older than Shopify keeps its events, is
// expired. Fulfillments' lines that can't be read now are reset too, so
// their full read fails alone rather than the sync. Once the app has
// read_all_orders while the cursor says the order tables were last read in
// full without it, they are reset: a change read would never reach the
// orders older than 60 days.
//
// A deleted product's variants leave with it, and a deleted order's lines,
// transactions, refunds and the rest with it; a changed order's or
// product's stored rows of its read are replaced by those it has now, so
// a line an edit took out or a deleted variant goes. Merged customers, a
// return's lines taken out, and whatever changes without moving its
// order's or product's updated_at leave or change at the daily reconcile.
func (k *shopifyKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	now := time.Now()
	c, err := k.client(src)
	if err != nil {
		return nil, err
	}
	shop, err := c.identity(ctx)
	if err != nil {
		return nil, err
	}
	id := shopifyString(shop["id"])
	var prev shopifyCursor
	if err := json.Unmarshal(cursor, &prev); err != nil || prev.Shop != id {
		return nil, fmt.Errorf("shopify change cursor of another store or unreadable: %w", ErrCursorExpired)
	}
	for _, at := range prev.Tables {
		if now.Sub(at) > shopifyEventsKept {
			return nil, fmt.Errorf("shopify change cursor at %s is older than Shopify keeps events: %w", at, ErrCursorExpired)
		}
	}
	next, err := c.cursorFrom(ctx, now)
	if err != nil {
		return nil, err
	}
	all := c.granted("read_all_orders")
	out := shopifyCursor{Shop: id, Tables: c.s.spaced(next), AllOrders: all}
	followed := map[string]bool{}
	since := map[string]time.Time{} // each op's, by name: its tables' oldest
	var oldest time.Time
	for _, t := range tables {
		out.Tables[t.Name] = next
		op, ok := shopifyOpOf(t.Name)
		at, held := prev.Tables[t.Name]
		switch {
		case !ok || op.since == nil:
			w.Reset(t.Name, "the table is read in full")
			continue
		case !held:
			w.Reset(t.Name, "the table has no change cursor yet")
			continue
		case all && !prev.AllOrders && slices.Contains(shopifyOrderTables, t.Name):
			w.Reset(t.Name, "the app now has read_all_orders: every order is read")
			continue
		}
		followed[t.Name] = true
		if s, seen := since[op.name]; !seen || at.Before(s) {
			since[op.name] = at
		}
		if oldest.IsZero() || at.Before(oldest) {
			oldest = at
		}
	}
	if len(followed) == 0 {
		return json.Marshal(out)
	}
	reset, err := c.deletes(ctx, oldest, followed, w)
	if err != nil {
		return nil, err
	}
	var reads []shopifyRead
	for _, op := range shopifyOps {
		if at, ok := since[op.name]; ok {
			reads = append(reads, shopifyRead{op: op, since: at})
		}
	}
	var refunds []shopifyRefundRef
	write := func(table string, row map[string]any) error {
		if table == "refunds" && followed[shopifyRefundRestockItems] && !reset[shopifyRefundRestockItems] {
			refunds = append(refunds, shopifyRefundRefOf(row))
		}
		if !followed[table] || reset[table] {
			return nil
		}
		// A changed order or product comes with all its rows of the same
		// read: its stored ones go first, so one taken out (a line an edit
		// removed, a deleted variant) goes too.
		if op, ok := shopifyOpOf(table); ok && op.root.table == table {
			for _, child := range op.tables() {
				if column := shopifyTableNamed(child).parentColumn(); child != table && followed[child] && !reset[child] && column != "" {
					if err := w.DeleteWhere(child, column, row["id"]); err != nil {
						return err
					}
				}
			}
		}
		return w.Upsert(table, row)
	}
	fulfillments, err := c.read(ctx, reads, followed[shopifyFulfillmentLines] && !reset[shopifyFulfillmentLines], write, func(r shopifyRead) {
		for _, t := range r.op.tables() {
			if followed[t] {
				reset[t] = true
				w.Reset(t, fmt.Sprintf("more than %d of the store's %s changed since the last sync", shopifyChangedCap, r.op.name))
			}
		}
	})
	if err != nil {
		return nil, err
	}
	err = c.lines(ctx, fulfillments, write)
	if alone := (*TableLimitError)(nil); errors.As(err, &alone) {
		w.Reset(shopifyFulfillmentLines, alone.Message)
		// The next change read takes in what this one couldn't, unless that
		// is so old that their own full read is due: the orders are read
		// from here too, and a span that only grew would end in their reset.
		if at := prev.Tables[shopifyFulfillmentLines]; now.Sub(at) < k.FullReadEvery(shopifyFulfillmentLines) {
			out.Tables[shopifyFulfillmentLines] = at
		}
	} else if err != nil {
		return nil, err
	}
	if !reset[shopifyRefundRestockItems] && followed[shopifyRefundRestockItems] {
		err := c.refundItems(ctx, refunds, write)
		var alone *TableLimitError
		if errors.As(err, &alone) {
			w.Reset(shopifyRefundRestockItems, alone.Message)
			if at := prev.Tables[shopifyRefundRestockItems]; now.Sub(at) < k.FullReadEvery(shopifyRefundRestockItems) {
				out.Tables[shopifyRefundRestockItems] = at
			}
		} else if err != nil {
			return nil, err
		}
	}
	return json.Marshal(out)
}

// shopifyDeleted are the tables a destroy event's subject is a row of, by
// its subject type.
var shopifyDeleted = map[string]string{"PRODUCT": "products", "ORDER": "orders", "CUSTOMER": "customers"}

// shopifyWith are the tables whose rows go with a deleted row of table, by
// the column that holds its id: a product's variants, an order's lines,
// transactions, refunds, fulfillments, refund lines and returns.
func shopifyWith(table string) [][2]string {
	switch table {
	case "products":
		return [][2]string{{"product_variants", "product_id"}}
	case "orders":
		var with [][2]string
		for _, t := range shopifyOrderTables {
			if t != "orders" && slices.ContainsFunc(shopifyTableNamed(t).columns, func(c shopifyColumn) bool { return c.name == "order_id" }) {
				with = append(with, [2]string{t, "order_id"})
			}
		}
		return with
	}
	return nil
}

// deletes writes the deletes of followed tables' rows that Shopify's
// destroy events since name, with the rows that go with them, before any
// upsert, so an object deleted and made again stays. A table with more
// than shopifyDeletesCap deletes is reset instead, with the tables its
// read fills (an order's lines and the rest), and returned; the others
// take theirs. An app Shopify doesn't let read events leaves deletes to
// the full reads.
func (c *shopifyClient) deletes(ctx context.Context, since time.Time, followed map[string]bool, w ChangeWriter) (map[string]bool, error) {
	reset := map[string]bool{}
	query := `query Events($after: String, $query: String!) { events(first: 100, after: $after, query: $query) { ` +
		`edges { node { __typename id ... on BasicEvent { subjectId subjectType } } } pageInfo { hasNextPage endCursor } } }`
	filter := "action:'destroy' AND created_at:>='" + since.UTC().Format(time.RFC3339) + "'"
	type deleted struct{ table, id string }
	var gone []deleted
	counts := map[string]int{}
	// open says a followed table of deletes isn't reset yet: once none is,
	// the events have nothing more to say.
	open := func() bool {
		for _, table := range shopifyDeleted {
			if followed[table] && !reset[table] {
				return true
			}
		}
		return false
	}
	var after any
	for open() {
		var data struct {
			Events struct {
				Edges []struct {
					Node struct {
						SubjectID   string `json:"subjectId"`
						SubjectType string `json:"subjectType"`
					} `json:"node"`
				} `json:"edges"`
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
			} `json:"events"`
		}
		err := c.graphql(ctx, query, map[string]any{"after": after, "query": filter}, &data)
		if qe := (*shopifyQueryError)(nil); errors.As(err, &qe) && qe.has("ACCESS_DENIED", "") {
			log.From(ctx).Warn("shopify: the app may not read the store's events; deletes wait for the full reads", "err", err)
			return reset, nil
		}
		if err != nil {
			return nil, err
		}
		for _, e := range data.Events.Edges {
			table, ok := shopifyDeleted[e.Node.SubjectType]
			if !ok || !followed[table] || reset[table] || e.Node.SubjectID == "" {
				continue
			}
			if counts[table]++; counts[table] <= shopifyDeletesCap {
				gone = append(gone, deleted{table, e.Node.SubjectID})
				continue
			}
			op, _ := shopifyOpOf(table)
			for _, t := range op.tables() {
				if followed[t] && !reset[t] {
					reset[t] = true
					w.Reset(t, fmt.Sprintf("more than %d of the store's %s were deleted since the last sync", shopifyDeletesCap, table))
				}
			}
			gone = slices.DeleteFunc(gone, func(d deleted) bool { return d.table == table })
		}
		if !data.Events.PageInfo.HasNextPage || data.Events.PageInfo.EndCursor == "" {
			break
		}
		after = data.Events.PageInfo.EndCursor
	}
	for _, d := range gone {
		if err := w.Delete(d.table, map[string]any{"id": d.id}); err != nil {
			return nil, err
		}
		for _, with := range shopifyWith(d.table) {
			if !followed[with[0]] || reset[with[0]] {
				continue
			}
			if err := w.DeleteWhere(with[0], with[1], d.id); err != nil {
				return nil, err
			}
		}
	}
	return reset, nil
}
