package connector

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	tripleWhaleOrderFields   = []string{"discount_amount", "discount_amount_for_shipping", "discount_amount_for_product", "fees", "handling_fees", tripleWhaleRefund}
	tripleWhaleProductFields = []string{"discount_amount_for_product", "net_discount_amount_for_product"}
)

// tripleWhaleRefund is an order field order_costs can do without: a shop
// Triple Whale doesn't answer it for keeps the others.
const tripleWhaleRefund = "refund_money"

// tripleWhaleGoods is what an order's items cost, worked out from them.
// Triple Whale's own column of this name isn't read: it can return several
// for the same order, one a channel. order_costs can do without it too.
const tripleWhaleGoods = "cost_of_goods"

// tripleWhaleItemFields are the products_info columns tripleWhaleGoods is
// worked out from: how many of each product, and what one costs.
var tripleWhaleItemFields = []string{"product_name_quantity_sold", "single_product_cost"}

// tripleWhaleLeftOut is how much of what order_costs can do without a query
// leaves out. A refusal doesn't say which column it was for, so they go one
// after another, the newer first.
type tripleWhaleLeftOut int

const (
	leftOutNothing tripleWhaleLeftOut = iota
	leftOutGoods
	leftOutGoodsAndRefunds
)

// tripleWhaleSmaller ends why an optional table is too much for a sync.
const tripleWhaleSmaller = "; start the connection's history later, or leave the table out in its settings if you don't need it"

// tripleWhaleColumnsError is a refusal the columns asked for can cause.
type tripleWhaleColumnsError struct{ error }

func (e tripleWhaleColumnsError) Unwrap() error { return e.error }

const tripleWhaleBids = " FROM pixel_joined_tvf WHERE " + tripleWhaleDateFilter +
	" AND model = 'First Click' AND attribution_window = '1_day' AND COALESCE(ad_id, '') <> ''" +
	" AND (ad_bid_amount IS NOT NULL OR adset_bid_amount IS NOT NULL)"
const tripleWhaleBidKeys = "event_date AS day, COALESCE(channel, '') AS spend_channel, COALESCE(account_id, '') AS spend_account, " +
	"COALESCE(adset_id, '') AS bid_adset, ad_id AS bid_ad"
const tripleWhaleBidGroups = " GROUP BY event_date, COALESCE(channel, ''), COALESCE(account_id, ''), COALESCE(adset_id, ''), ad_id"

func tripleWhaleFinanceTables(s TripleWhaleSettings) []Table {
	var tables []Table
	if s.OrderCosts {
		t := Table{Name: "order_costs", PrimaryKey: []string{"shop_id", "order_id"},
			Columns: []Column{{Name: "day", Type: "string"}, {Name: "currency", Type: "string"}, {Name: "timezone", Type: "string"}}}
		for _, field := range tripleWhaleOrderFields {
			t.Columns = append(t.Columns, Column{Name: field, Type: "number", Nullable: true})
		}
		t.Columns = append(t.Columns, Column{Name: tripleWhaleGoods, Type: "number", Nullable: true})
		for _, field := range tripleWhaleProductFields {
			t.Columns = append(t.Columns, Column{Name: "products_" + field, Type: "array"})
		}
		tables = append(tables, t)
	}
	if s.AdBids {
		tables = append(tables, Table{Name: "ad_bids", PrimaryKey: []string{"shop_id", "account_id", "channel", "day", "adset_id", "ad_id"},
			Columns: []Column{{Name: "timezone", Type: "string"},
				{Name: "ad_bid_amount", Type: "string", Nullable: true}, {Name: "adset_bid_amount", Type: "string", Nullable: true}}})
	}
	if s.Reports {
		for _, e := range tripleWhaleExtras {
			tables = append(tables, e.table())
		}
	}
	return tables
}

// orderCostsFields are the columns of a query of order_costs, in order.
func orderCostsFields(without tripleWhaleLeftOut) []string {
	fields := []string{"event_date AS day", "order_id"}
	for _, field := range tripleWhaleOrderFields {
		if without < leftOutGoodsAndRefunds || field != tripleWhaleRefund {
			fields = append(fields, field)
		}
	}
	products := tripleWhaleProductFields
	if without < leftOutGoods {
		products = slices.Concat(products, tripleWhaleItemFields)
	}
	for _, field := range products {
		fields = append(fields, "products_info."+field+" AS products_"+field)
	}
	return fields
}

func tripleWhaleOrderCosts(without tripleWhaleLeftOut) tripleWhaleReport {
	query := "SELECT DISTINCT " + strings.Join(orderCostsFields(without), ", ") + " FROM pixel_orders_table WHERE " + tripleWhaleDateFilter +
		" AND attribution_window = 'lifetime' AND model = 'Triple Attribution'"
	return tripleWhaleReport{"order_costs", "", query, "SELECT day, COUNT(*) AS row_count FROM (" + query + ") AS costs GROUP BY day", without}
}

// goodsCost is what an order's items cost together: each product's quantity
// times its unit cost. It is unknown (nil), never a part of the sum, for an
// order without items or with one of no quantity or no cost.
func goodsCost(what string, input map[string]any) (any, error) {
	quantities, counted := input["products_"+tripleWhaleItemFields[0]].([]any)
	costs, priced := input["products_"+tripleWhaleItemFields[1]].([]any)
	if !counted || !priced || len(quantities) != len(costs) {
		return nil, tripleWhaleUnread(what, "an order whose items and their costs don't match")
	}
	sum, known := 0.0, len(costs) > 0
	for i := range costs {
		if quantities[i] == nil || costs[i] == nil {
			known = false
			continue
		}
		quantity, isQuantity := tripleWhaleNumber(quantities[i])
		cost, isCost := tripleWhaleNumber(costs[i])
		n, badQuantity := quantity.Float64()
		each, badCost := cost.Float64()
		if !isQuantity || !isCost || badQuantity != nil || badCost != nil {
			return nil, tripleWhaleUnread(what, "an item's quantity or cost that is not a number")
		}
		sum += n * each
	}
	if !known {
		return nil, nil
	}
	if math.IsInf(sum, 0) || math.IsNaN(sum) {
		return nil, tripleWhaleUnread(what, "items that cost more than a number holds")
	}
	// To a millionth: the rest is only how floats add up.
	return json.Number(strconv.FormatFloat(math.Round(sum*1e6)/1e6, 'f', -1, 64)), nil
}

// leaveOut says whether to ask a window of order_costs again without its
// goods cost, or then its refunds: Triple Whale refused the query, answered an
// order twice or sent items that can't be read. An outage or a slow answer isn't proof against a column,
// and dropping one would empty values the table holds.
func (c *tripleWhaleClient) leaveOut(ctx context.Context, r tripleWhaleReport, err error) bool {
	var columns tripleWhaleColumnsError
	if ctx.Err() != nil || r.table != "order_costs" || r.without == leftOutGoodsAndRefunds || !errors.As(err, &columns) {
		return false
	}
	c.without = r.without + 1
	return true
}

// tripleWhaleHighest is a bid column's highest number in SQL. Triple Whale
// documents bids as text: what the row check refuses ranks first, by the same
// pattern, so a bad bid is never hidden behind a good one.
func tripleWhaleHighest(column string) string {
	text := "toString(" + column + ")"
	return "argMax(" + column + ", if(match(" + text + ", '" + tripleWhaleCampaignMoney.String() + "'), toFloat64OrZero(" + text + "), inf))"
}

var tripleWhaleAdBids = tripleWhaleReport{"ad_bids", "",
	"SELECT " + tripleWhaleBidKeys + ", " + tripleWhaleHighest("ad_bid_amount") + " AS ad_bid, " + tripleWhaleHighest("adset_bid_amount") + " AS adset_bid" + tripleWhaleBids + tripleWhaleBidGroups,
	"SELECT day, COUNT(*) AS row_count FROM (SELECT " + tripleWhaleBidKeys + tripleWhaleBids + tripleWhaleBidGroups + ") AS ads GROUP BY day", leftOutNothing}

func (c *tripleWhaleClient) readFinance(ctx context.Context, first, until time.Time,
	write func(string, map[string]any) error, wanted func(string) bool) error {
	var reports []tripleWhaleReport
	if c.s.OrderCosts {
		reports = append(reports, tripleWhaleOrderCosts(c.without))
	}
	if c.s.AdBids {
		reports = append(reports, tripleWhaleAdBids)
	}
	if c.s.Reports {
		for _, e := range tripleWhaleExtras {
			reports = append(reports, e.reports()...)
		}
	}
	bound, extras := ctx, false
	for _, r := range reports {
		if _, extra := tripleWhaleExtraOf(r.table); extra && !extras {
			// However many there are, together they leave half the time that is
			// left for the campaigns and for storing what was read.
			extras = true
			if deadline, ok := ctx.Deadline(); ok {
				var done context.CancelFunc
				bound, done = context.WithDeadline(ctx, deadline.Add(-time.Until(deadline)/2))
				defer done()
			}
		}
		if !wanted(r.table) || c.financeErrors[r.table] != nil {
			continue
		}
		reading := bound
		cancel := func() {}
		if deadline, ok := bound.Deadline(); ok {
			reading, cancel = context.WithDeadline(bound, deadline.Add(-time.Until(deadline)/2))
		}
		seen := map[string]bool{}
		for start := first; start.Before(until); {
			next := time.Date(start.Year(), start.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			if next.After(until) {
				next = until
			}
			var writeErr error
			err := c.readWindow(reading, r, start, next, func(table string, row map[string]any) error {
				if table == "order_costs" {
					order := row["order_id"].(string)
					if seen[order] {
						return refused(nil, "Triple Whale returned conflicting costs for an order")
					}
					seen[order] = true
				}
				writeErr = write(table, row)
				return writeErr
			}, wanted)
			if writeErr != nil {
				cancel()
				return writeErr
			}
			if err == nil && !wanted(r.table) {
				err = refused(nil, "it holds more rows or bytes than one table may"+tripleWhaleSmaller)
			}
			if err != nil {
				if ctx.Err() != nil {
					cancel()
					return ctx.Err()
				}
				_, alone := oneTables(ctx, err)
				if !alone && !errors.Is(err, errOutOfTime) {
					cancel()
					return err
				}
				if !alone || reading.Err() != nil {
					err = refused(err, "it took longer to read than a sync may spend on it"+tripleWhaleSmaller)
				}
				if c.financeErrors == nil {
					c.financeErrors = make(map[string]error)
				}
				c.financeErrors[r.table] = err
				break
			}
			start = next
		}
		cancel()
	}
	return nil
}
