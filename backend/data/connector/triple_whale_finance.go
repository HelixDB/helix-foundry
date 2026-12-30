package connector

import (
	"context"
	"errors"
	"strings"
	"time"
)

var (
	// Triple Whale can return several order-level costs for the same order.
	tripleWhaleOrderFields = []string{"discount_amount", "discount_amount_for_shipping", "discount_amount_for_product", "fees", "handling_fees",
		"payment_gateway_costs", "additional_revenue", "currency_rate", "custom_expenses",
		"custom_gross_profit", "custom_gross_sales", "custom_net_revenue", "custom_orders_quantity", "custom_total_items_quantity", "refund_money"}
	tripleWhaleProductFields = []string{"discount_amount_for_product", "net_discount_amount_for_product", "single_product_cost"}
)

// The fields above that order_costs had first. A shop whose newer ones Triple
// Whale doesn't answer keeps the table with these.
const tripleWhaleEarlierOrderFields, tripleWhaleEarlierProductFields = 5, 2

const tripleWhaleCostsFrom = " FROM pixel_orders_table WHERE " + tripleWhaleDateFilter +
	" AND attribution_window = 'lifetime' AND model = 'Triple Attribution'"
const tripleWhaleRefundProbe = "SELECT refund_money" + tripleWhaleCostsFrom + " LIMIT 1"

var errTripleWhaleRefundUnavailable = errors.New("Triple Whale does not expose refund_money")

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

func tripleWhaleOrderCosts(refunds bool) tripleWhaleReport {
	fields := []string{"event_date AS day", "order_id"}
	for _, field := range tripleWhaleOrderFields {
		if field == "refund_money" && !refunds {
			field = "NULL AS refund_money"
		}
		fields = append(fields, field)
	}
	return tripleWhaleCosts(fields, tripleWhaleProductFields, false)
}

func tripleWhaleEarlierOrderCosts() tripleWhaleReport {
	fields := append([]string{"event_date AS day", "order_id"}, tripleWhaleOrderFields[:tripleWhaleEarlierOrderFields]...)
	return tripleWhaleCosts(fields, tripleWhaleProductFields[:tripleWhaleEarlierProductFields], true)
}

func tripleWhaleCosts(fields, products []string, earlier bool) tripleWhaleReport {
	for _, field := range products {
		fields = append(fields, "products_info."+field+" AS products_"+field)
	}
	query := "SELECT DISTINCT " + strings.Join(fields, ", ") + tripleWhaleCostsFrom
	return tripleWhaleReport{"order_costs", "", query, "SELECT day, COUNT(*) AS row_count FROM (" + query + ") AS costs GROUP BY day", earlier}
}

// dropNewerCosts says whether to ask a window of order_costs again without
// its newer columns: Triple Whale refused the query or answered an order
// twice. An outage or a slow answer isn't proof against the columns, and
// dropping them would empty values the table holds.
func (c *tripleWhaleClient) dropNewerCosts(ctx context.Context, r tripleWhaleReport, err error) bool {
	var columns tripleWhaleColumnsError
	if ctx.Err() != nil || r.table != "order_costs" || r.earlier || !errors.As(err, &columns) {
		return false
	}
	c.earlierCosts = true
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
	"SELECT day, COUNT(*) AS row_count FROM (SELECT " + tripleWhaleBidKeys + tripleWhaleBids + tripleWhaleBidGroups + ") AS ads GROUP BY day", false}

func (c *tripleWhaleClient) readFinance(ctx context.Context, first, until time.Time,
	write func(string, map[string]any) error, wanted func(string) bool) error {
	var reports []tripleWhaleReport
	if c.s.OrderCosts {
		reports = append(reports, tripleWhaleOrderCosts(true))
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
		var probeErr error
		if r.table == "order_costs" && first.Before(until) {
			// Check support before writing any window so the whole read uses the
			// same projection. A missing field is unknown, not a zero refund.
			day := until.AddDate(0, 0, -1).Format(time.DateOnly)
			_, probeErr = c.query(reading, "order_costs refund column", day, day, tripleWhaleRefundProbe)
			if errors.Is(probeErr, errTripleWhaleRefundUnavailable) {
				r = tripleWhaleOrderCosts(false)
				probeErr = nil
			} else if c.dropNewerCosts(reading, r, probeErr) {
				probeErr = nil
			}
		}
		seen := map[string]bool{}
		for start := first; start.Before(until); {
			next := time.Date(start.Year(), start.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			if next.After(until) {
				next = until
			}
			var writeErr error
			err := probeErr
			if err == nil {
				err = c.readWindow(reading, r, start, next, func(table string, row map[string]any) error {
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
			}
			if writeErr != nil {
				cancel()
				return writeErr
			}
			if err == nil && !wanted(r.table) {
				err = refused(nil, "it holds more rows or bytes than one table may")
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
