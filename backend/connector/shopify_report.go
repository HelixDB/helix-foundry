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

func shopifySessionsTable() Table {
	return Table{
		Name: shopifySessions, PrimaryKey: []string{"day"}, Dense: true,
		Columns: []Column{{Name: "day", Type: "date"}, {Name: "sessions", Type: "integer"}},
	}
}

// sessions replaces a two-day UTC snapshot, not an accumulating history. The
// third row is an overflow sentinel: two distinct complete day buckets must fit.
func (c *shopifyClient) sessions(ctx context.Context, write func(string, map[string]any) error) error {
	if !c.granted("read_reports") {
		return refused(nil, "%s", shopifyLacks("read_reports"))
	}
	now := time.Now().UTC()
	first := now.AddDate(0, 0, -2).Format(time.DateOnly)
	last := now.AddDate(0, 0, -1).Format(time.DateOnly)
	query := fmt.Sprintf("FROM sessions SHOW sessions TIMESERIES day WITH TIMEZONE 'UTC' SINCE %s UNTIL %s LIMIT 3", first, last)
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
			return refused(err, "%s", shopifyReportAccess)
		}
		return err
	}
	result := response.ShopifyQL
	if result != nil && len(result.ParseErrors) != 0 {
		return refused(nil, "Shopify could not parse the daily sessions report")
	}
	if result == nil || result.ParseErrors == nil || result.TableData == nil {
		return refused(nil, "Shopify returned no daily sessions report")
	}
	data := result.TableData
	if len(data.Rows) != 2 {
		return refused(nil, "Shopify returned an incomplete or capped daily sessions report: expected 2 daily buckets, got %d", len(data.Rows))
	}
	fields := map[string]string{}
	for _, col := range data.Columns {
		fields[col.Name] = col.DataType
	}
	if len(data.Columns) != 2 || fields["day"] == "" || fields["sessions"] != "INTEGER" {
		return refused(nil, "Shopify returned unexpected columns for the daily sessions report")
	}
	counts := map[string]int64{}
	for _, row := range data.Rows {
		day := row["day"]
		count, err := strconv.ParseInt(row["sessions"], 10, 64)
		_, duplicate := counts[day]
		if (day != first && day != last) || duplicate || err != nil || count < 0 {
			return refused(nil, "Shopify returned an invalid daily sessions bucket")
		}
		counts[day] = count
	}
	for _, day := range []string{first, last} {
		if err := write(shopifySessions, map[string]any{"day": day, "sessions": counts[day]}); err != nil {
			return err
		}
	}
	return nil
}
