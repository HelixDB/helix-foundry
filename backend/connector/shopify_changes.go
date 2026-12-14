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

// Start takes the cursor before the full read lists anything.
func (k *shopifyKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	c, err := k.client(src)
	if err != nil {
		return Start{}, err
	}
	shop, err := c.identity(ctx)
	if err != nil {
		return Start{}, err
	}
	cursor := shopifyCursor{Shop: shopifyString(shop["id"]), Tables: map[string]time.Time{}, AllOrders: c.granted("read_all_orders")}
	since := shopifyCursorAt(time.Now())
	for _, t := range tables {
		cursor.Tables[t.Name] = since
	}
	raw, err := json.Marshal(cursor)
	return Start{Cursor: raw}, err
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
// expired. Once the app has read_all_orders while the cursor says the
// order tables were last read in full without it, they are reset: a
// change read would never reach the orders older than 60 days.
//
// A deleted product's variants leave with it; a deleted order's lines,
// transactions, refunds and the rest, which a delete by column would have
// to compare with every stored line, leave at the daily reconcile, as do
// merged customers and whatever changes without moving its order's or
// product's updated_at.
func (k *shopifyKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	now := time.Now()
	next := shopifyCursorAt(now)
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
	all := c.granted("read_all_orders")
	out := shopifyCursor{Shop: id, Tables: map[string]time.Time{}, AllOrders: all}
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
	write := func(table string, row map[string]any) error {
		if !followed[table] || reset[table] {
			return nil
		}
		return w.Upsert(table, row)
	}
	err = c.read(ctx, reads, write, func(r shopifyRead) {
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
	return json.Marshal(out)
}

// shopifyDeleted are the tables a destroy event's subject is a row of, by
// its subject type: a product's variants go with it.
var shopifyDeleted = map[string]string{"PRODUCT": "products", "ORDER": "orders", "CUSTOMER": "customers"}

// deletes writes the deletes of followed tables' rows that Shopify's
// destroy events since name, before any upsert, so an object deleted and
// made again stays. Past shopifyDeletesCap, the tables they are of are
// reset instead, and returned. An app Shopify doesn't let read events
// leaves deletes to the full reads.
func (c *shopifyClient) deletes(ctx context.Context, since time.Time, followed map[string]bool, w ChangeWriter) (map[string]bool, error) {
	reset := map[string]bool{}
	query := `query Events($after: String, $query: String!) { events(first: 100, after: $after, query: $query) { ` +
		`edges { node { __typename id ... on BasicEvent { subjectId subjectType } } } pageInfo { hasNextPage endCursor } } }`
	filter := "action:'destroy' AND created_at:>='" + since.UTC().Format(time.RFC3339) + "'"
	type deleted struct{ table, id string }
	var gone []deleted
	var after any
	for {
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
			if ok && followed[table] && e.Node.SubjectID != "" {
				gone = append(gone, deleted{table, e.Node.SubjectID})
			}
		}
		if len(gone) > shopifyDeletesCap {
			for _, t := range []string{"products", "product_variants", "orders", "customers"} {
				if followed[t] {
					reset[t] = true
					w.Reset(t, fmt.Sprintf("more than %d of the store's objects were deleted since the last sync", shopifyDeletesCap))
				}
			}
			return reset, nil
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
		if d.table == "products" && followed["product_variants"] {
			if err := w.DeleteWhere("product_variants", "product_id", d.id); err != nil {
				return nil, err
			}
		}
	}
	return reset, nil
}
