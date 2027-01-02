package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// ebayOverlap is how far a cursor reaches back before the read that set it:
// eBay's last-modified times are its own clock's.
const ebayOverlap = 10 * time.Minute

// ebayRestated is how far back a change read reads Finances again: a
// transaction's status and payout, and a payout's status, change without
// its date moving, as eBay settles them over the following weeks.
const ebayRestated = 60 * 24 * time.Hour

// ebayFollowed are the tables a change read follows: orders by their last
// change, with their line items and fulfillments, and Finances by reading
// its recent weeks again. Every other table is read in full.
var ebayFollowed = map[string]ebayGroup{
	"orders": ebayOrders, "order_line_items": ebayOrders, "shipping_fulfillments": ebayOrders,
	"shipping_fulfillment_line_items": ebayOrders, "transactions": ebayTransactions,
	"transaction_fees": ebayTransactions, "payouts": ebayPayouts,
}

// ebayChildren are each followed parent's tables that a changed parent's
// rows replace, by the column naming it.
var ebayChildren = map[string][]string{
	"orders":       {"order_line_items", "shipping_fulfillments", "shipping_fulfillment_line_items"},
	"transactions": {"transaction_fees"},
}

// ebayCursor is where each followed table's next change read begins and the
// seller it was taken for.
type ebayCursor struct {
	User   string               `json:"user"`
	Tables map[string]time.Time `json:"tables"`
}

func (k *ebayKind) Capture(_ Source, table string) Capture {
	if _, ok := ebayFollowed[table]; ok {
		return CaptureCursor
	}
	return CaptureFull
}

// ebaySpaced is how often a sync that reads changes reads again the lists that
// take many calls and that no change read follows: a returns read alone is
// about a hundred searches, and eBay limits each search's calls a day.
const ebaySpaced = 6 * time.Hour

// FullReadEvery spaces the post-order searches and the feedback, and has
// Finances' tables and the shipping fulfillments followed only once a full
// read has stored them (FullReadSpacer), so a first read eBay fails leaves
// the others to publish: every sync reads one of those not yet followed.
func (k *ebayKind) FullReadEvery(table string) time.Duration {
	t, _ := ebayTableOf(table)
	switch {
	case slices.Contains([]ebayGroup{ebayReturns, ebayCancellations, ebayInquiries, ebayFeedback}, t.group):
		return ebaySpaced
	case slices.Contains(ebayFollowedLate, table):
		return time.Nanosecond
	}
	return 0
}

// ebayFollowedLate are the tables followed only once stored.
var ebayFollowedLate = []string{"transactions", "transaction_fees", "payouts", "shipping_fulfillments", "shipping_fulfillment_line_items"}

// Start takes the cursor before the full read lists anything.
func (k *ebayKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	r, err := k.read(ctx, src)
	if err != nil {
		return Start{}, err
	}
	raw, err := json.Marshal(ebayCursorFor(r.user.UserID, tables, r.now.Add(-ebayOverlap)))
	return Start{Cursor: raw}, err
}

// ebayCursorFor is the cursor of a read of tables that began at at. It holds
// the tables of ebayFollowedLate whether or not they are followed yet, so the
// sync after the one that first stores them follows them.
func ebayCursorFor(user string, tables []Table, at time.Time) ebayCursor {
	c := ebayCursor{User: user, Tables: map[string]time.Time{}}
	for _, name := range ebayFollowedLate {
		c.Tables[name] = at
	}
	for _, t := range tables {
		c.Tables[t.Name] = at
	}
	return c
}

// Changes writes the orders eBay says changed since the cursor, each with
// its line items and shipping fulfillments in place of the ones stored, and
// Finances' transactions (with their fees) and payouts of the last 60 days
// before the cursor. eBay lists no deletes: an order never goes, and a
// transaction eBay drops waits for the next full read (Pro and Max
// reconcile daily). A table the cursor has no time for is reset; a cursor
// of another seller is expired.
func (k *ebayKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	r, err := k.read(ctx, src)
	if err != nil {
		return nil, err
	}
	next := r.now.Add(-ebayOverlap)
	var prev ebayCursor
	if err := json.Unmarshal(cursor, &prev); err != nil || prev.User == "" || prev.User != r.user.UserID {
		return nil, fmt.Errorf("eBay change cursor of another seller or unreadable: %w", ErrCursorExpired)
	}
	wanted := map[string]bool{}
	since := map[ebayGroup]time.Time{}
	for _, t := range tables {
		g, ok := ebayFollowed[t.Name]
		if !ok {
			continue
		}
		at, ok := prev.Tables[t.Name]
		if !ok {
			w.Reset(t.Name, "the table has no change cursor yet")
			continue
		}
		wanted[t.Name] = true
		if s, ok := since[g]; !ok || at.Before(s) {
			since[g] = at
		}
	}
	upsert := func(table string, row map[string]any) error {
		for _, child := range ebayChildren[table] {
			if wanted[child] {
				if err := w.DeleteWhere(child, ebayKeyOf(table), row[ebayKeyOf(table)]); err != nil {
					return err
				}
			}
		}
		if !wanted[table] {
			return nil
		}
		return w.Upsert(table, row)
	}
	for g, at := range since {
		var err error
		switch g {
		case ebayOrders:
			var shipped func(ebayShipped) error
			if wanted["shipping_fulfillments"] || wanted["shipping_fulfillment_line_items"] {
				shipped = func(o ebayShipped) error {
					rows, err := r.fulfillments(ctx, o)
					for _, f := range rows {
						if err == nil {
							err = ebayWriteFulfillment(o.id, o.created, f, upsert)
						}
					}
					return err
				}
			}
			err = r.orders(ctx, "lastmodifieddate", at, r.now, upsert, shipped)
		case ebayTransactions:
			err = r.transactions(ctx, ebayLater(at.Add(-ebayRestated), r.floor(g)), r.now, upsert)
		case ebayPayouts:
			err = r.payouts(ctx, ebayLater(at.Add(-ebayRestated), r.floor(g)), r.now, upsert)
		}
		if err != nil {
			return nil, err
		}
	}
	return json.Marshal(ebayCursorFor(r.user.UserID, tables, next))
}
