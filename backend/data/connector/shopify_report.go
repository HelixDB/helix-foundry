package connector

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const shopifySessions = "daily_sessions"

// shopifyReport is a ShopifyQL report read into a table of its own: metrics
// grouped by a time dimension and dims, which together are the table's key.
type shopifyReport struct {
	name, from string
	// period is the first key: "day", or "month", which holds complete months.
	period string
	dims   []string
	// counts are whole numbers, money and rates decimals kept as text.
	counts, money []string
}

// shopifyReports are the reports read besides the sessions, which fill
// their empty days and filter bots.
var shopifyReports = []shopifyReport{
	// Sales by the day they happened, a refund or edit on its own day, as
	// Shopify's sales reports count them.
	{name: "daily_sales", from: "sales", period: "day", dims: []string{"sales_channel", "shipping_country_code"},
		counts: []string{"orders"},
		money: []string{"gross_sales", "discounts", "sales_reversals", "net_sales", "shipping_charges", "duties",
			"additional_fees", "taxes", "total_sales"}},
	// The taxes of those sales by rate, which the sales schema can't group by.
	{name: "daily_sales_taxes", from: "sales_taxes", period: "day", dims: []string{"sales_channel", "tax_country", "tax_name", "tax_rate"},
		money: []string{"sales_taxes"}},
	// Stock at each month's end, over all locations: inventory_levels hold
	// only today's.
	{name: "monthly_inventory", from: "inventory", period: "month", dims: []string{"inventory_item_id"},
		counts: []string{"starting_inventory_units", "ending_inventory_units", "inventory_units_sold", "days_in_stock", "days_out_of_stock"},
		money:  []string{"ending_inventory_value"}},
}

// shopifyReportTables are the tables of ShopifyQL reports.
func shopifyReportTables() []string {
	names := []string{shopifySessions}
	for _, r := range shopifyReports {
		names = append(names, r.name)
	}
	return names
}

// shopifyReportDefs are those tables as Discover lists them.
func shopifyReportDefs() []Table {
	tables := []Table{shopifySessionsTable()}
	for _, r := range shopifyReports {
		tables = append(tables, r.table())
	}
	return tables
}

// shopifyReportRows caps a report's answer: one that reaches it may be cut.
const shopifyReportRows = 100_000

func (r shopifyReport) table() Table {
	t := Table{Name: r.name, PrimaryKey: append([]string{r.period}, r.dims...), Dense: true,
		Columns: []Column{{Name: r.period, Type: "date"}}}
	for _, name := range r.dims {
		t.Columns = append(t.Columns, Column{Name: name, Type: "string"})
		if name == "inventory_item_id" {
			t.ForeignKeys = []ForeignKey{foreignKey(name, "inventory_items", "id")}
		}
	}
	for _, name := range r.counts {
		t.Columns = append(t.Columns, Column{Name: name, Type: "integer", Nullable: true})
	}
	for _, name := range r.money {
		t.Columns = append(t.Columns, Column{Name: name, Type: "string", Nullable: true})
	}
	if len(r.money) > 0 {
		t.Columns = append(t.Columns, Column{Name: "currency_code", Type: "string"})
	}
	return t
}

// span is the days from first to last a report asks for: a monthly one
// whole months, from first's to the last complete one.
func (r shopifyReport) span(first, last time.Time) (time.Time, time.Time) {
	if r.period != "month" {
		return first, last
	}
	// The day after last starts the month after the last complete one.
	next := last.AddDate(0, 0, 1)
	return first.AddDate(0, 0, 1-first.Day()), next.AddDate(0, 0, -next.Day())
}

// read writes the report's rows from first to last, whole: an answer at the
// cap fails the table. sample above 0 writes that many rows of the last
// window instead, for a test.
func (r shopifyReport) read(ctx context.Context, c *shopifyClient, zone *time.Location, currency string, first, last time.Time, sample int,
	write func(string, map[string]any) error) error {
	if currency == "" {
		return shopifyReportFailure(nil, "Shopify named no currency for the store, which the %s needs", shopifyReportLabel(r.name))
	}
	first, last = r.span(first, last)
	if sample > 0 {
		first = last
		if r.period == "month" {
			first = last.AddDate(0, 0, 1-last.Day())
		}
	}
	seen := map[string]bool{}
	for from := first; !from.After(last); {
		until := from.AddDate(0, 0, shopifySessionsWindow-1)
		if r.period == "month" {
			until = from.AddDate(0, 1, -1)
		}
		if until.After(last) {
			until = last
		}
		limit := shopifyReportRows
		if sample > 0 {
			limit = sample
		}
		key := strings.Join(append([]string{r.period}, r.dims...), ", ")
		query := fmt.Sprintf("FROM %s SHOW %s GROUP BY %s WITH TIMEZONE '%s' SINCE %s UNTIL %s LIMIT %d", r.from,
			strings.Join(slices.Concat(r.counts, r.money), ", "), key, zone, from.Format(time.DateOnly), until.Format(time.DateOnly), limit)
		data, err := c.shopifyQL(ctx, r.name, query)
		if err != nil {
			return err
		}
		if sample == 0 && len(data.Rows) >= limit {
			return shopifyReportFailure(nil, "Shopify returned a capped %s for %s through %s: %d rows or more", shopifyReportLabel(r.name),
				from.Format(time.DateOnly), until.Format(time.DateOnly), limit)
		}
		for _, name := range slices.Concat([]string{r.period}, r.dims, r.counts, r.money) {
			if !slices.ContainsFunc(data.Columns, func(col shopifyReportColumn) bool { return col.Name == name }) {
				return shopifyReportFailure(nil, "Shopify returned the %s without its column %s", shopifyReportLabel(r.name), name)
			}
		}
		for _, answer := range data.Rows {
			row, id, ok := r.row(answer, from, until)
			if !ok || seen[id] {
				return shopifyReportFailure(nil, "Shopify returned an invalid or repeated row in the %s for %s through %s",
					shopifyReportLabel(r.name), from.Format(time.DateOnly), until.Format(time.DateOnly))
			}
			seen[id] = true
			if len(r.money) > 0 {
				row["currency_code"] = currency
			}
			if err := write(r.name, row); err != nil {
				return err
			}
		}
		from = until.AddDate(0, 0, 1)
	}
	return nil
}

// row is one answered row and its key, or false when a value isn't of its
// column's type. A dimension Shopify has no value for (a sale without a
// shipping address) is "", since it is part of the key; such a metric is
// null, never 0.
func (r shopifyReport) row(answer map[string]string, from, until time.Time) (map[string]any, string, bool) {
	period := answer[r.period]
	at, err := time.Parse(time.DateOnly, period)
	if err != nil || at.Before(from) || at.After(until) || r.period == "month" && at.Day() != 1 {
		return nil, "", false
	}
	row, id := map[string]any{r.period: period}, []string{period}
	for _, name := range r.dims {
		value := answer[name]
		if name == "inventory_item_id" {
			// The report gives the number of the id inventory_items holds.
			if _, err := strconv.ParseUint(value, 10, 64); err != nil {
				return nil, "", false
			}
			value = "gid://shopify/InventoryItem/" + value
		}
		row[name], id = value, append(id, value)
	}
	for _, name := range r.counts {
		row[name] = nil
		if value := answer[name]; value != "" {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return nil, "", false
			}
			row[name] = n
		}
	}
	for _, name := range r.money {
		row[name] = nil
		if value := answer[name]; value != "" {
			if !shopifyDecimalRE.MatchString(value) {
				return nil, "", false
			}
			row[name] = value
		}
	}
	return row, strings.Join(id, "\x00"), true
}

var shopifyDecimalRE = regexp.MustCompile(`^-?\d+(\.\d+)?$`)

// shopifyReportLabel names a report's table in a message.
func shopifyReportLabel(table string) string { return strings.ReplaceAll(table, "_", " ") + " report" }

// readReport writes the rows of one report's table from first to last, or a
// sample of its latest ones.
func (c *shopifyClient) readReport(ctx context.Context, table string, shop shopifyNode, zone *time.Location, first, last time.Time, sample int,
	write func(string, map[string]any) error) error {
	for _, r := range shopifyReports {
		if r.name == table {
			return r.read(ctx, c, zone, shopifyString(shop["currencyCode"]), first, last, sample, write)
		}
	}
	if sample > 0 {
		first = last.AddDate(0, 0, -1)
	}
	return c.sessions(ctx, zone, first, last, write)
}

func shopifyReportDenied(err error) bool {
	var qe *shopifyQueryError
	return errors.As(err, &qe) && (qe.has("ACCESS_DENIED", "") || qe.notApproved())
}

// shopifyReportFailure is a failure of one report alone, which may
// well be gone at the next read unless Shopify denied the report.
func shopifyReportFailure(cause error, format string, args ...any) error {
	return &TableLimitError{Message: fmt.Sprintf(format, args...), Err: cause, Passing: !shopifyReportDenied(cause)}
}

func shopifySessionsTable() Table {
	return Table{
		Name: shopifySessions, PrimaryKey: []string{"day"}, Dense: true,
		Columns: []Column{{Name: "day", Type: "date"}, {Name: "sessions", Type: "integer"}},
	}
}

// Keep the ShopifyQL complexity and response size bounded independently of
// the history length. Every sync reads the whole history again.
const shopifySessionsWindow = 31

// shopifyZone is the time zone Shopify's own reports cut their days in.
func shopifyZone(shop shopifyNode) (*time.Location, error) {
	name := shopifyString(shop["ianaTimezone"])
	zone, err := time.LoadLocation(name)
	if name == "" || name == "Local" || err != nil {
		return nil, shopifyReportFailure(nil, "Shopify named no time zone for the store, which its reports need")
	}
	return zone, nil
}

// shopifyLastCompleteDay is the store's yesterday, as a date at midnight UTC.
func shopifyLastCompleteDay(now time.Time, zone *time.Location) time.Time {
	year, month, day := now.In(zone).Date()
	return time.Date(year, month, day-1, 0, 0, 0, 0, time.UTC)
}

func (s ShopifySettings) sessionsStart(now time.Time) (time.Time, error) {
	today := now.UTC().Truncate(24 * time.Hour)
	if s.HistoryStart == "" {
		return today.AddDate(-2, 0, 0), nil
	}
	start, err := time.Parse(time.DateOnly, s.HistoryStart)
	// Shopify Analytics has no session metrics before 2022-10-01.
	if err != nil || s.HistoryStart < "2022-10-01" || start.After(today) {
		return time.Time{}, invalid("the Shopify reports history start must be a date from 2022-10-01 to today (UTC), in YYYY-MM-DD format")
	}
	return start, nil
}

// sessions writes a row for each day from first to last. Whatever keeps the
// report from being read is the table's alone (tableAlone); an error of write
// is not.
func (c *shopifyClient) sessions(ctx context.Context, zone *time.Location, first, last time.Time, write func(string, map[string]any) error) error {
	if !c.granted("read_reports") {
		return refused(nil, "%s", shopifyLacks("read_reports"))
	}
	for day := first; !day.After(last); {
		end := day.AddDate(0, 0, shopifySessionsWindow-1)
		if end.After(last) {
			end = last
		}
		counts, err := c.sessionsWindow(ctx, zone, day, end)
		if err != nil {
			return err
		}
		for at := day; !at.After(end); at = at.AddDate(0, 0, 1) {
			date := at.Format(time.DateOnly)
			if err := write(shopifySessions, map[string]any{"day": date, "sessions": counts[date]}); err != nil {
				return err
			}
		}
		day = end.AddDate(0, 0, 1)
	}
	return nil
}

func (c *shopifyClient) sessionsWindow(ctx context.Context, zone *time.Location, from, until time.Time) (map[string]int64, error) {
	first, last := from.Format(time.DateOnly), until.Format(time.DateOnly)
	days := int(until.Sub(from)/(24*time.Hour)) + 1
	// An extra row makes truncation or duplicate buckets fail closed.
	// The filters of Shopify's own sessions reports: no bots, and no sessions
	// seen only by the server.
	query := fmt.Sprintf("FROM sessions SHOW sessions WHERE human_or_bot_session = 'human' AND session_browser_activity = 'detected' "+
		"TIMESERIES day WITH TIMEZONE '%s' SINCE %s UNTIL %s LIMIT %d", zone, first, last, days+1)
	data, err := c.shopifyQL(ctx, shopifySessions, query)
	if err != nil {
		return nil, err
	}
	if len(data.Rows) != days {
		return nil, shopifyReportFailure(nil, "Shopify returned an incomplete or capped daily sessions report for %s through %s: expected %d daily buckets, got %d", first, last, days, len(data.Rows))
	}
	fields := map[string]string{}
	for _, col := range data.Columns {
		fields[col.Name] = col.DataType
	}
	if len(data.Columns) != 2 || fields["day"] == "" || fields["sessions"] != "INTEGER" {
		return nil, shopifyReportFailure(nil, "Shopify returned unexpected columns for the daily sessions report")
	}
	counts := map[string]int64{}
	for _, row := range data.Rows {
		day := row["day"]
		count, err := strconv.ParseInt(row["sessions"], 10, 64)
		_, duplicate := counts[day]
		when, dateErr := time.Parse(time.DateOnly, day)
		if dateErr != nil || when.Format(time.DateOnly) != day || when.Before(from) || when.After(until) || duplicate || err != nil || count < 0 {
			return nil, shopifyReportFailure(nil, "Shopify returned an invalid daily sessions bucket")
		}
		counts[day] = count
	}
	return counts, nil
}

type shopifyReportColumn struct{ Name, DataType string }

type shopifyReportData struct {
	Columns []shopifyReportColumn
	Rows    []map[string]string
}

// shopifyQL answers one report query of table. Whatever keeps it from being
// read is the table's alone (tableAlone).
func (c *shopifyClient) shopifyQL(ctx context.Context, table, query string) (*shopifyReportData, error) {
	label := shopifyReportLabel(table)
	var response struct {
		ShopifyQL *struct {
			ParseErrors []string
			TableData   *shopifyReportData
		} `json:"shopifyqlQuery"`
	}
	if err := c.graphql(ctx, `query Report($query: String!) {
		shopifyqlQuery(query: $query) { parseErrors tableData { columns { name dataType } rows } }
	}`, map[string]any{"query": query}, &response); err != nil {
		if shopifyReportDenied(err) {
			return nil, shopifyReportFailure(err, "Shopify denied the %s: it requires read_reports and Level 2 protected customer data access", label)
		}
		var limit *RateLimitError
		if errors.As(err, &limit) {
			return nil, shopifyReportFailure(err, "Shopify's API rate limit kept the %s from being read; Helix will retry", label)
		}
		return nil, tableAlone(ctx, table, err)
	}
	result := response.ShopifyQL
	if result != nil && len(result.ParseErrors) != 0 {
		return nil, shopifyReportFailure(nil, "Shopify could not parse the %s", label)
	}
	// Rows left out or null are no answer; an empty report says [].
	if result == nil || result.ParseErrors == nil || result.TableData == nil || result.TableData.Rows == nil {
		return nil, shopifyReportFailure(nil, "Shopify returned no %s", label)
	}
	return result.TableData, nil
}
