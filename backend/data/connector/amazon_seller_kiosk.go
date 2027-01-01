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
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

// amazonKioskDataset is the Data Kiosk dataset sales and traffic come from.
const amazonKioskDataset = "analytics_sellerAnalytics_2025_03_31"

// amazonKioskMetrics is what a sales and traffic query asks of each group:
// every metric the dataset guide's samples select, with the sub-fields they
// select (B2B metrics are declared but refused).
const amazonKioskMetrics = `sales{averageSellingPrice{amount{amount currencyCode}} orderedProductSales{amount{amount currencyCode}} ` +
	`ordersShippedWithRevenue{unitsWithValue{units value{amount currencyCode}}} unitsOrdered{value} unitsShipped{value} ` +
	`orderGMS{amount{amount currencyCode}}} ` +
	`traffic{glanceViews{value} pageViews{value} sessions{value} browserPageViews{value} mobileAppPageViews{value} ` +
	`conversationRatePct{value} featureOfferPct{value}} ` +
	`returns{returnedUnits{value} totalRefundAmount{amount{amount currencyCode}}}`

// amazonKioskQuery is the GraphQL of one marketplace's daily sales and
// traffic from from to to, in its own currency: by marketplace alone, or by
// ASIN too (its parent and brand with it).
func amazonKioskQuery(marketplace, currency string, from, to time.Time, byASIN bool) string {
	group := "marketplaceId"
	if byASIN {
		group = "marketplaceId asin parentAsin brand"
	}
	return fmt.Sprintf(`query{%s{sellerAnalyticsView(startDate:"%s" endDate:"%s" aggregateBy:DAY currencyCode:"%s" marketplaceId:["%s"])`+
		`{startDate endDate metrics{groupByKey{%s} metrics{%s}}}}}`,
		amazonKioskDataset, from.Format(time.DateOnly), to.Format(time.DateOnly), currency, marketplace, group, amazonKioskMetrics)
}

// amazonKioskRange is the days a sales and traffic read covers: from from's
// day, no earlier than Amazon serves (two years back), to yesterday, UTC.
// ok is false when no day is left.
func amazonKioskRange(from, now time.Time) (time.Time, time.Time, bool) {
	today := now.UTC().Truncate(24 * time.Hour)
	first := maxTime(from.UTC().Truncate(24*time.Hour), today.AddDate(-2, 0, 1))
	last := today.AddDate(0, 0, -1)
	return first, last, !first.After(last)
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// errAmazonQuery is a Data Kiosk query Amazon took but never answered, as
// errAmazonInvalid is one it didn't take: its marketplace's alone, such as a store the dataset doesn't
// serve.
var errAmazonQuery = errors.New("amazon: a data kiosk query without an answer")

// kiosk writes table t's daily sales and traffic from from to now, a query
// a marketplace, in that marketplace's currency. A marketplace whose query
// Amazon doesn't answer joins unread and the others are read on, as reports
// does with a report; when it answers none, the table fails alone.
func (r *amazonRead) kiosk(ctx context.Context, t amazonTable, from, now time.Time, write func(map[string]any) error) error {
	first, last, ok := amazonKioskRange(from, now)
	if !ok {
		return nil
	}
	byASIN := t.name == "sales_traffic_asin_daily"
	var failure error
	read := false
	for _, m := range r.marketplaces {
		query := amazonKioskQuery(m.ID, cmp.Or(m.Currency, "USD"), first, last, byASIN)
		err := r.client.kioskLines(ctx, query, func(line map[string]any) error {
			rows, err := amazonKioskRows(m.ID, line, byASIN)
			if err != nil {
				return err
			}
			for _, row := range rows {
				if err := write(row); err != nil {
					return err
				}
			}
			return nil
		})
		if err == nil {
			read = true
			continue
		}
		var refusal *RefusedError
		if !errors.Is(err, errAmazonQuery) && !errors.Is(err, errAmazonInvalid) || !errors.As(err, &refusal) {
			return err
		}
		log.From(ctx).Warn("amazon: no sales and traffic of a marketplace, so its period stays unread", "table", t.name, "marketplace", m.ID, "err", err)
		failure = err
		spec := amazonReportSpec{Type: amazonKioskDataset, Marketplaces: []string{m.ID}, Start: first, End: last.AddDate(0, 0, 1)}
		r.unread = append(r.unread, spec)
		if r.gap != nil {
			r.gap(ReadGap{Reason: cmp.Or(m.Name, m.ID) + ": " + strings.TrimSuffix(refusal.Message, "; Helix will retry"), Start: spec.Start, End: spec.End})
		}
	}
	if !read {
		return tableAlone(ctx, t.name, failure)
	}
	return nil
}

// kioskLines runs a Data Kiosk query and hands each line of its result to
// each, page by page: each page is a new query with the last one's token,
// run after it ends, since Amazon runs one such query at a time. A query
// done without a document found no data.
func (c *amazonClient) kioskLines(ctx context.Context, query string, each func(map[string]any) error) error {
	roles := []string{amazonRoleBrand}
	token := ""
	for {
		body := map[string]any{"query": query}
		if token != "" {
			body["paginationToken"] = token
		}
		var created struct {
			QueryID string `json:"queryId"`
		}
		if err := c.call(ctx, "createQuery", http.MethodPost, "/dataKiosk/2023-11-15/queries", nil, body, roles, &created); err != nil {
			return err
		}
		if created.QueryID == "" {
			return fmt.Errorf("amazon createQuery: the answer has no query id")
		}
		deadline := time.Now().Add(amazonReportWait)
		waited := reportWait(ctx)
		defer waited() // for the returns in the poll
		var q struct {
			ProcessingStatus string `json:"processingStatus"`
			DataDocumentID   string `json:"dataDocumentId"`
			ErrorDocumentID  string `json:"errorDocumentId"`
			Pagination       struct {
				NextToken string `json:"nextToken"`
			} `json:"pagination"`
		}
		for {
			if err := c.call(ctx, "getQuery", http.MethodGet, "/dataKiosk/2023-11-15/queries/"+url.PathEscape(created.QueryID), nil, nil, roles, &q); err != nil {
				return err
			}
			if q.ProcessingStatus != "IN_QUEUE" && q.ProcessingStatus != "IN_PROGRESS" {
				break
			}
			if time.Now().After(deadline) {
				return refused(errAmazonQuery, "Amazon took over %s to answer a sales and traffic query; Helix will retry", amazonReportWait)
			}
			if err := amazonSleep(ctx, amazonPoll); err != nil {
				return err
			}
		}
		waited()
		switch {
		case q.ProcessingStatus == "CANCELLED":
			return refused(errAmazonQuery, "Amazon cancelled a sales and traffic query; Helix will retry")
		case q.ErrorDocumentID != "" || q.ProcessingStatus == "FATAL":
			why := ""
			if q.ErrorDocumentID != "" {
				why = c.errorDocument(ctx, "getDocument", "/dataKiosk/2023-11-15/documents/"+url.PathEscape(q.ErrorDocumentID))
			}
			return refused(errAmazonQuery, "Amazon could not answer a sales and traffic query%s; Helix will retry", amazonBecause(why))
		case q.ProcessingStatus != "DONE":
			return fmt.Errorf("amazon query %s has status %q", created.QueryID, q.ProcessingStatus)
		case q.DataDocumentID != "":
			err := c.document(ctx, "getDocument", "/dataKiosk/2023-11-15/documents/"+url.PathEscape(q.DataDocumentID), func(r io.Reader) error {
				return amazonJSONLines(r, each)
			})
			if err != nil {
				return err
			}
		}
		if token = q.Pagination.NextToken; token == "" {
			return nil
		}
	}
}

// amazonJSONLines reads a JSON Lines document, each line one object.
func amazonJSONLines(r io.Reader, each func(map[string]any) error) error {
	lines := bufio.NewReaderSize(r, 1<<20)
	for n := 1; ; n++ {
		line, err := lines.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if text := bytes.TrimSpace(line); len(text) > 0 {
			var record map[string]any
			decoder := json.NewDecoder(bytes.NewReader(text))
			decoder.UseNumber()
			if err := decoder.Decode(&record); err != nil {
				return fmt.Errorf("amazon data kiosk line %d is not a JSON object: %w", n, err)
			}
			if err := each(record); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

// amazonKioskRows are the rows of one line of a sales and traffic result,
// one day's view: a row per group, keyed by the marketplace, the day (the
// view's startDate) and, by ASIN, the ASIN: a group Amazon gives none is
// left out, as the table keys on it, and the rest of the result is kept.
// Amazon spells two traffic metrics conversationRatePct and
// featureOfferPct; the columns say conversion_rate_pct and
// featured_offer_pct. A metric Amazon hasn't computed yet (a recent day's
// returns) is null.
func amazonKioskRows(marketplace string, line map[string]any, byASIN bool) ([]map[string]any, error) {
	day, _ := line["startDate"].(string)
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return nil, fmt.Errorf("amazon sales and traffic: a result has no start date (%v)", line["startDate"])
	}
	groups, _ := line["metrics"].([]any)
	var rows []map[string]any
	for _, raw := range groups {
		g, _ := raw.(map[string]any)
		key, _ := g["groupByKey"].(map[string]any)
		metrics, _ := g["metrics"].(map[string]any)
		sales, _ := metrics["sales"].(map[string]any)
		traffic, _ := metrics["traffic"].(map[string]any)
		returns, _ := metrics["returns"].(map[string]any)
		row := map[string]any{"marketplace_id": marketplace, "date": day, "currency": nil}
		if id := amazonString(key["marketplaceId"]); id != "" && id != marketplace {
			return nil, fmt.Errorf("amazon sales and traffic: a result of %s holds marketplace %s", marketplace, id)
		}
		if byASIN {
			asin := amazonString(key["asin"])
			if asin == "" {
				continue
			}
			row["asin"], row["parent_asin"], row["brand"] = asin, key["parentAsin"], key["brand"]
		}
		money := func(column string, v any) {
			m, _ := v.(map[string]any)
			amount, _ := m["amount"].(map[string]any)
			row[column] = amount["amount"]
			if c := amazonString(amount["currencyCode"]); c != "" {
				row["currency"] = c
			}
		}
		value := func(column string, v any) {
			m, _ := v.(map[string]any)
			row[column] = m["value"]
		}
		money("average_selling_price", sales["averageSellingPrice"])
		money("ordered_product_sales", sales["orderedProductSales"])
		money("order_gms", sales["orderGMS"])
		shipped, _ := sales["ordersShippedWithRevenue"].(map[string]any)
		units, _ := shipped["unitsWithValue"].(map[string]any)
		row["orders_shipped_units"] = units["units"]
		money("orders_shipped_value", map[string]any{"amount": units["value"]})
		value("units_ordered", sales["unitsOrdered"])
		value("units_shipped", sales["unitsShipped"])
		value("glance_views", traffic["glanceViews"])
		value("page_views", traffic["pageViews"])
		value("sessions", traffic["sessions"])
		value("browser_page_views", traffic["browserPageViews"])
		value("mobile_app_page_views", traffic["mobileAppPageViews"])
		value("conversion_rate_pct", traffic["conversationRatePct"])
		value("featured_offer_pct", traffic["featureOfferPct"])
		value("returned_units", returns["returnedUnits"])
		money("total_refund_amount", returns["totalRefundAmount"])
		rows = append(rows, row)
	}
	return rows, nil
}
