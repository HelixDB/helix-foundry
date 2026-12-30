package connector

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

// Counts reports the tables read with the orders, which shortOrders counts.
func (k *shopifyKind) Counts(table string) bool {
	op, _ := shopifyOpOf("orders")
	return slices.Contains(op.tables(), table)
}

// shortOrders holds the orders a full read that began at began gave, counted
// by the month of processed_at (YYYY-MM, UTC), against Shopify's own count,
// and says which months are short, or "", and whether every month was
// counted: a bulk read's result can leave orders out that its rootObjectCount
// leaves out too. It is asked a month at a time, as Shopify times out counting a large store's orders at once.
//
// A good read must never look short, so it leaves out what the two may
// differ in: the month the read began in and later ones, where orders still
// arrive; orders created since, however old their processed_at (an import);
// test orders, which Shopify doesn't say it counts as it lists them; and a
// count Shopify doesn't call exact. A check that can't finish says so in the
// log alone, with the months found short before it stopped still reported.
// It takes at most half the time the attempt has left, which leaves the rest
// to publish what was read.
func (c *shopifyClient) shortOrders(ctx context.Context, began time.Time, read map[string]int) (why string, counted bool) {
	if end, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(end)/2)
		defer cancel()
	}
	began = began.UTC()
	current := time.Date(began.Year(), began.Month(), 1, 0, 0, 0, 0, time.UTC)
	first := current
	for _, month := range slices.Sorted(maps.Keys(read)) {
		if at, err := time.Parse("2006-01", month); err == nil && at.Before(first) {
			first = at
			break
		}
	}
	var short []string
	exact := true
	bound := func(at time.Time) string { return "'" + at.Format(time.RFC3339) + "'" }
	compare := func(label, months string, have int) error {
		var data struct {
			Count struct {
				Count     int    `json:"count"`
				Precision string `json:"precision"`
			} `json:"ordersCount"`
		}
		if err := c.graphql(ctx, "query OrdersCount($query: String) { ordersCount(query: $query, limit: null) { count precision } }",
			map[string]any{"query": months + " created_at:<" + bound(shopifyCursorAt(began)) + " test:false"}, &data); err != nil {
			return err
		}
		if data.Count.Precision != "EXACT" {
			exact = false
		} else if data.Count.Count > have {
			short = append(short, fmt.Sprintf("%s (Shopify counts %d, %d read)", label, data.Count.Count, have))
		}
		return nil
	}
	// Months with no order read are asked too: a whole month can be missing.
	err := compare("before "+first.Format("2006-01"), "processed_at:<"+bound(first), 0)
	for month := first; err == nil && month.Before(current); month = month.AddDate(0, 1, 0) {
		label := month.Format("2006-01")
		err = compare(label, "processed_at:>="+bound(month)+" processed_at:<"+bound(month.AddDate(0, 1, 0)), read[label])
	}
	if err != nil {
		log.From(ctx).Warn("shopify: the check of the orders read against Shopify's count did not finish", "err", err)
	}
	if len(short) == 0 {
		return "", err == nil && exact
	}
	return "the orders read may be incomplete by month of processed_at: " + strings.Join(short, ", "), err == nil && exact
}
