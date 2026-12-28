package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"
)

const tripleWhaleCampaignFrom = " FROM ads_table WHERE " + tripleWhaleDateFilter

// Omit breakdown dimensions: selecting them expands the vendor's base ad grain.
// The sums carry their own names, so ClickHouse can't read one in place of a
// column in COUNT. Columns stay unqualified: the vendor refuses ads_table.spend.
const tripleWhaleCampaignMetrics = "COALESCE(SUM(spend), 0) AS spend_total, COALESCE(SUM(impressions), 0) AS impression_total, COALESCE(SUM(clicks), 0) AS click_total, COUNT(*) AS source_rows, COUNT(spend) AS spend_rows, COUNT(impressions) AS impression_rows, COUNT(clicks) AS click_rows"

const tripleWhaleCampaignScale = 9

const tripleWhaleCampaignPrefix = "campaign_"

// tripleWhaleCampaignTables are campaign_daily and campaign_days, the
// independent total of each day, zero days included, and whether the last
// sync could load it.
func tripleWhaleCampaignTables() []Table {
	tables := []Table{
		{Name: "campaign_daily", PrimaryKey: []string{"shop_id", "day", "channel", "account_id", "campaign_id"}},
		{Name: "campaign_days", PrimaryKey: []string{"shop_id", "day"}},
	}
	for i := range tables {
		tables[i].Columns = []Column{{Name: "currency", Type: "string"}, {Name: "timezone", Type: "string"},
			{Name: "spend", Type: "number"}, {Name: "impressions", Type: "number"},
			{Name: "clicks", Type: "number"}, {Name: "source_rows", Type: "number"}}
	}
	// A rejected day has no totals.
	for i := range tables[1].Columns {
		tables[1].Columns[i].Nullable = true
	}
	tables[1].Columns = append(tables[1].Columns, Column{Name: "status", Type: "string"})
	return tables
}

var tripleWhaleCampaignID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,160}$`)
var tripleWhaleMetaAccount = regexp.MustCompile(`^[0-9]{1,160}$`)
var tripleWhaleCampaignMoney = regexp.MustCompile(`^-?[0-9]{1,38}(\.[0-9]{1,38})?([eE][+-]?[0-9]{1,2})?$`)

type tripleWhaleCampaignTotals struct {
	spend  *big.Rat
	counts [3]int64 // source rows, impressions, clicks
}

func campaignTotals(what string, row map[string]any) (tripleWhaleCampaignTotals, error) {
	var totals tripleWhaleCampaignTotals
	for i, name := range []string{"source_rows", "impression_total", "click_total"} {
		value, _ := row[name].(json.Number)
		n, err := value.Int64()
		if err != nil || n < 0 {
			return totals, tripleWhaleUnread(what, "a count")
		}
		totals.counts[i] = n
	}
	for _, name := range []string{"spend_rows", "impression_rows", "click_rows"} {
		value, _ := row[name].(json.Number)
		if n, err := value.Int64(); err != nil || n != totals.counts[0] {
			return totals, tripleWhaleUnread(what, "a row without its spend, impressions or clicks")
		}
	}
	spend, ok := row["spend_total"].(json.Number)
	if !ok || !tripleWhaleCampaignMoney.MatchString(spend.String()) {
		return totals, tripleWhaleUnread(what, "an amount")
	}
	totals.spend, ok = new(big.Rat).SetString(spend.String())
	if !ok || new(big.Rat).Abs(totals.spend).Cmp(new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(29), nil))) >= 0 {
		return totals, tripleWhaleUnread(what, "an amount")
	}
	if totals.counts[0] == 0 && (totals.counts[1] != 0 || totals.counts[2] != 0 || totals.spend.Sign() != 0) {
		return totals, tripleWhaleUnread(what, "totals of no rows")
	}
	return totals, nil
}

// readCampaignDay writes one day's campaigns and its total once the two
// agree. A day restated between its two queries is read again.
func (c *tripleWhaleClient) readCampaignDay(ctx context.Context,
	day string, write func(string, map[string]any) error, selected func(string) bool) error {
	for read := range tripleWhaleReads {
		if read > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(retryBackoff(read, "")):
			}
		}
		rows, total, err := c.campaignDay(ctx, day)
		if errors.Is(err, errTripleWhaleMoved) {
			continue
		}
		if err != nil {
			return err
		}
		if selected("campaign_daily") {
			for _, row := range rows {
				if err := write("campaign_daily", row); err != nil {
					return err
				}
			}
		}
		if selected("campaign_days") {
			total["status"] = "loaded"
			return write("campaign_days", total)
		}
		return nil
	}
	return refused(errTripleWhaleMoved, "Triple Whale's campaigns for %s differed from that day's total each of the %d times Helix read them; Helix will retry",
		day, tripleWhaleReads)
}

// campaignDay reads a day's campaigns and its independent total, as stored,
// or errTripleWhaleMoved where they disagree.
func (c *tripleWhaleClient) campaignDay(ctx context.Context, day string) ([]map[string]any, map[string]any, error) {
	what := "campaign report for " + day
	control, err := c.query(ctx, "campaign independent totals", day, day, "SELECT "+tripleWhaleCampaignMetrics+tripleWhaleCampaignFrom)
	if err != nil {
		return nil, nil, fmt.Errorf("independent totals: %w", err)
	}
	if len(control) != 1 {
		return nil, nil, tripleWhaleUnread(what, "a day's total")
	}
	want, err := campaignTotals(what, control[0])
	if err != nil {
		return nil, nil, err
	}
	// A capped day fails closed; add ordered pagination when a measured day needs it.
	rows, err := c.query(ctx, "campaign grouped report", day, day, fmt.Sprintf("SELECT event_date AS day, channel, account_id, campaign_id, %s%s GROUP BY event_date, channel, account_id, campaign_id LIMIT %d",
		tripleWhaleCampaignMetrics, tripleWhaleCampaignFrom, tripleWhalePage+1))
	if err != nil {
		return nil, nil, fmt.Errorf("grouped report: %w", err)
	}
	if len(rows) >= tripleWhalePage {
		return nil, nil, refused(nil, "Triple Whale has more campaigns for %s than the %d Helix reads of a day", day, tripleWhalePage)
	}
	got := tripleWhaleCampaignTotals{spend: new(big.Rat)}
	seen := make(map[[3]string]bool, len(rows))
	for i, input := range rows {
		channel, _ := input["channel"].(string)
		account, campaign := tripleWhaleID(input["account_id"]), tripleWhaleID(input["campaign_id"])
		if channel == "facebook-ads" {
			account = strings.TrimPrefix(account, "act_")
			if !tripleWhaleMetaAccount.MatchString(account) {
				return nil, nil, tripleWhaleUnread(what, "a Meta ad account")
			}
		}
		key := [3]string{channel, account, campaign}
		if input["day"] != day || !tripleWhaleCampaignID.MatchString(channel) ||
			!tripleWhaleCampaignID.MatchString(account) || !tripleWhaleCampaignID.MatchString(campaign) || seen[key] {
			return nil, nil, tripleWhaleUnread(what, "a campaign without its day, channel, account or ID, or one sent twice,")
		}
		seen[key] = true
		totals, err := campaignTotals(what, input)
		if err != nil {
			return nil, nil, err
		}
		if totals.counts[0] == 0 {
			return nil, nil, tripleWhaleUnread(what, "a campaign of no rows")
		}
		for j, n := range totals.counts {
			if n > want.counts[j]-got.counts[j] {
				return nil, nil, errTripleWhaleMoved
			}
			got.counts[j] += n
		}
		got.spend.Add(got.spend, totals.spend)
		rows[i] = totals.row(c.s, day)
		rows[i]["channel"], rows[i]["account_id"], rows[i]["campaign_id"] = channel, account, campaign
	}
	// The vendor sums floats, so the two totals differ by the order of
	// addition: compare them relative to their size.
	billionth := big.NewRat(1, 1_000_000_000)
	tolerance := new(big.Rat).Mul(billionth, new(big.Rat).Abs(want.spend))
	if tolerance.Cmp(billionth) < 0 {
		tolerance = billionth
	}
	if got.counts != want.counts || new(big.Rat).Abs(got.spend.Sub(got.spend, want.spend)).Cmp(tolerance) > 0 {
		return nil, nil, errTripleWhaleMoved
	}
	return rows, want.row(c.s, day), nil
}

func (t tripleWhaleCampaignTotals) row(s TripleWhaleSettings, day string) map[string]any {
	return map[string]any{"shop_id": s.ShopID, "day": day, "currency": s.Currency, "timezone": s.Timezone,
		"spend": json.Number(t.spend.FloatString(tripleWhaleCampaignScale)), "source_rows": t.counts[0], "impressions": t.counts[1], "clicks": t.counts[2]}
}
