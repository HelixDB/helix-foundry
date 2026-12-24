package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
)

const tripleWhaleCampaignFrom = " FROM ads_table WHERE " + tripleWhaleDateFilter

// Omit breakdown dimensions: selecting them expands the vendor's base ad grain.
// Qualify source columns so ClickHouse does not substitute the aggregate aliases into COUNT.
const tripleWhaleCampaignMetrics = "COALESCE(SUM(ads_table.spend), 0) AS spend, COALESCE(SUM(ads_table.impressions), 0) AS impressions, COALESCE(SUM(ads_table.clicks), 0) AS clicks, COUNT(*) AS source_rows, COUNT(ads_table.spend) AS spend_rows, COUNT(ads_table.impressions) AS impression_rows, COUNT(ads_table.clicks) AS click_rows"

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

var tripleWhaleCampaignChannels = strings.Fields("adroll rokt amazon applovin openai-ads criteo google-ads linkedin facebook-ads bing mountain outbrain pinterest-ads reddit snapchat-ads stackadapt taboola tiktok-ads twitter-ads vibe walmart-ads")
var tripleWhaleCampaignID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,160}$`)
var tripleWhaleMetaAccount = regexp.MustCompile(`^[0-9]{1,160}$`)
var tripleWhaleCampaignMoney = regexp.MustCompile(`^-?[0-9]{1,38}(\.[0-9]{1,38})?([eE][+-]?[0-9]{1,2})?$`)

type tripleWhaleCampaignTotals struct {
	spend  *big.Rat
	counts [3]int64 // source rows, impressions, clicks
}

func campaignTotals(row map[string]any) (tripleWhaleCampaignTotals, error) {
	var totals tripleWhaleCampaignTotals
	for i, name := range []string{"source_rows", "impressions", "clicks"} {
		value, _ := row[name].(json.Number)
		n, err := value.Int64()
		if err != nil || n < 0 {
			return totals, fmt.Errorf("invalid campaign %s", name)
		}
		totals.counts[i] = n
	}
	for _, name := range []string{"spend_rows", "impression_rows", "click_rows"} {
		value, _ := row[name].(json.Number)
		if n, err := value.Int64(); err != nil || n != totals.counts[0] {
			return totals, fmt.Errorf("invalid campaign metric coverage")
		}
	}
	spend, ok := row["spend"].(json.Number)
	if !ok || !tripleWhaleCampaignMoney.MatchString(spend.String()) {
		return totals, fmt.Errorf("invalid campaign spend")
	}
	totals.spend, ok = new(big.Rat).SetString(spend.String())
	if !ok || new(big.Rat).Abs(totals.spend).Cmp(new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(29), nil))) >= 0 {
		return totals, fmt.Errorf("invalid campaign spend")
	}
	if totals.counts[0] == 0 && (totals.counts[1] != 0 || totals.counts[2] != 0 || totals.spend.Sign() != 0) {
		return totals, fmt.Errorf("nonzero campaign metrics for zero source rows")
	}
	return totals, nil
}

func (c *tripleWhaleClient) readCampaignDay(ctx context.Context,
	day string, write func(string, map[string]any) error, selected func(string) bool) error {
	query := func(what, sql string) ([]map[string]any, error) {
		return c.query(ctx, what, day, day, sql)
	}
	control, err := query("campaign independent totals", "SELECT "+tripleWhaleCampaignMetrics+tripleWhaleCampaignFrom)
	if err != nil {
		return fmt.Errorf("independent totals: %w", err)
	}
	if len(control) != 1 {
		return fmt.Errorf("expected one independent campaign control")
	}
	want, err := campaignTotals(control[0])
	if err != nil {
		return err
	}
	// shortcut: a capped day fails closed; add ordered pagination when a measured day needs it.
	rows, err := query("campaign grouped report", fmt.Sprintf("SELECT event_date AS day, channel, account_id, campaign_id, %s%s GROUP BY event_date, channel, account_id, campaign_id LIMIT %d",
		tripleWhaleCampaignMetrics, tripleWhaleCampaignFrom, tripleWhalePage+1))
	if err != nil {
		return fmt.Errorf("grouped report: %w", err)
	}
	if len(rows) >= tripleWhalePage {
		return fmt.Errorf("campaign report reached the row cap")
	}
	got := tripleWhaleCampaignTotals{spend: new(big.Rat)}
	seen := make(map[[3]string]bool, len(rows))
	for i, input := range rows {
		channel, _ := input["channel"].(string)
		account, campaign := tripleWhaleID(input["account_id"]), tripleWhaleID(input["campaign_id"])
		if channel == "facebook-ads" {
			account = strings.TrimPrefix(account, "act_")
			if !tripleWhaleMetaAccount.MatchString(account) {
				return fmt.Errorf("invalid Meta campaign account")
			}
		}
		key := [3]string{channel, account, campaign}
		if input["day"] != day || !slices.Contains(tripleWhaleCampaignChannels, channel) ||
			!tripleWhaleCampaignID.MatchString(account) || !tripleWhaleCampaignID.MatchString(campaign) || seen[key] {
			return fmt.Errorf("invalid or duplicate campaign grain")
		}
		seen[key] = true
		totals, err := campaignTotals(input)
		if err != nil {
			return err
		}
		if totals.counts[0] == 0 {
			return fmt.Errorf("campaign group has no source rows")
		}
		for j, n := range totals.counts {
			if n > want.counts[j]-got.counts[j] {
				return fmt.Errorf("campaign counts disagree with independent control")
			}
			got.counts[j] += n
		}
		got.spend.Add(got.spend, totals.spend)
		rows[i] = totals.row(c.s, day)
		rows[i]["channel"], rows[i]["account_id"], rows[i]["campaign_id"] = channel, account, campaign
	}
	// The vendor sums floats, so the two totals differ by the order of
	// addition: compare them relative to their size.
	part, floor := big.NewRat(1, 1_000_000_000), big.NewRat(1, 1_000_000_000)
	if c.s.Currency == "EUR" {
		part, floor = big.NewRat(1, 100_000), big.NewRat(1, 1)
	}
	tolerance := part.Mul(part, new(big.Rat).Abs(want.spend))
	if tolerance.Cmp(floor) < 0 {
		tolerance = floor
	}
	if got.counts != want.counts || new(big.Rat).Abs(got.spend.Sub(got.spend, want.spend)).Cmp(tolerance) > 0 {
		return fmt.Errorf("campaign sums disagree with independent control")
	}
	if selected("campaign_daily") {
		for _, row := range rows {
			if err := write("campaign_daily", row); err != nil {
				return err
			}
		}
	}
	if selected("campaign_days") {
		row := want.row(c.s, day)
		row["status"] = "loaded"
		return write("campaign_days", row)
	}
	return nil
}

func (t tripleWhaleCampaignTotals) row(s TripleWhaleSettings, day string) map[string]any {
	return map[string]any{"shop_id": s.ShopID, "day": day, "currency": s.Currency, "timezone": s.Timezone,
		"spend": json.Number(t.spend.FloatString(tripleWhaleCampaignScale)), "source_rows": t.counts[0], "impressions": t.counts[1], "clicks": t.counts[2]}
}
