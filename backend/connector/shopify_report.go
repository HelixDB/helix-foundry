package connector

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"
)

const shopifySessions = "daily_sessions"
const shopifyReportAccess = "Shopify denied the sessions report: it requires read_reports and Level 2 protected customer data access"

func shopifyReportDenied(err error) bool {
	var qe *shopifyQueryError
	return errors.As(err, &qe) && (qe.has("ACCESS_DENIED", "") || qe.notApproved())
}

// shopifyReportFailure is a failure of the sessions report alone, which may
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
		return nil, shopifyReportFailure(nil, "Shopify named no time zone for the store, which the daily sessions report needs")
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
		return time.Time{}, invalid("the Shopify sessions history start must be a date from 2022-10-01 to today (UTC), in YYYY-MM-DD format")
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
	var response struct {
		ShopifyQL *struct {
			ParseErrors []string
			TableData   *struct {
				Columns []struct{ Name, DataType string }
				Rows    []map[string]string
			}
		} `json:"shopifyqlQuery"`
	}
	if err := c.graphql(ctx, `query DailySessions($query: String!) {
		shopifyqlQuery(query: $query) { parseErrors tableData { columns { name dataType } rows } }
	}`, map[string]any{"query": query}, &response); err != nil {
		if shopifyReportDenied(err) {
			return nil, shopifyReportFailure(err, "%s", shopifyReportAccess)
		}
		var limit *RateLimitError
		if errors.As(err, &limit) {
			return nil, shopifyReportFailure(err, "Shopify's API rate limit kept the daily sessions report from being read; Helix will retry")
		}
		return nil, tableAlone(ctx, shopifySessions, err)
	}
	result := response.ShopifyQL
	if result != nil && len(result.ParseErrors) != 0 {
		return nil, shopifyReportFailure(nil, "Shopify could not parse the daily sessions report")
	}
	if result == nil || result.ParseErrors == nil || result.TableData == nil {
		return nil, shopifyReportFailure(nil, "Shopify returned no daily sessions report")
	}
	data := result.TableData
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
