package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"

	"golang.org/x/time/rate"
)

var _ PassKind = (*tripleWhaleKind)(nil)

const (
	tripleWhaleDays       = 14
	tripleWhaleMaxRows    = 10_000
	tripleWhaleMaxReply   = 1 << 20
	tripleWhaleMaxPass    = 16 << 20
	tripleWhalePath       = "/api/v2/orcabase/api/sql"
	tripleWhaleDateFilter = "event_date BETWEEN @startDate AND @endDate"
	tripleWhaleSpend      = " FROM pixel_joined_tvf WHERE " + tripleWhaleDateFilter +
		" AND model = 'First Click' AND attribution_window = '1_day' AND use_click_date = false"
)

var tripleWhaleShop = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}$`)
var tripleWhaleCurrency = regexp.MustCompile(`^[A-Z]{3}$`)

type TripleWhaleSettings struct {
	ShopID   string `json:"shop_id"`
	Currency string `json:"currency"`
	Timezone string `json:"timezone"`
}

type tripleWhaleKind struct {
	base string
	http *http.Client
}

func (*tripleWhaleKind) Name() string              { return "triple_whale" }
func (*tripleWhaleKind) DisplayName() string       { return "Triple Whale" }
func (*tripleWhaleKind) Hint(secret string) string { return keyHint(strings.TrimSpace(secret), 0) }
func (*tripleWhaleKind) Streams(Source) []Stream   { return nil }

func (*tripleWhaleKind) Prepare(src Source) (json.RawMessage, error) {
	if key := strings.TrimSpace(src.Secret); key == "" || strings.ContainsAny(key, " \r\n\t") {
		return nil, invalid("enter a Triple Whale API key")
	}
	var s TripleWhaleSettings
	d := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil || !json.Valid(orEmpty(src.Settings)) {
		return nil, invalid("Triple Whale takes a shop ID, currency and shop time zone")
	}
	if !tripleWhaleShop.MatchString(s.ShopID) || !tripleWhaleCurrency.MatchString(s.Currency) {
		return nil, invalid("enter a Triple Whale shop ID and a three-letter uppercase currency")
	}
	if _, err := time.LoadLocation(s.Timezone); err != nil || s.Timezone == "" || s.Timezone == "Local" {
		return nil, invalid("enter the shop's IANA time zone (for example America/New_York)")
	}
	return json.Marshal(s)
}

func (k *tripleWhaleKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	// A snapshot is the entire bounded dataset, not a trailing change feed.
	// Notify downstream readers about rows that leave that dataset.
	tables := []Table{
		{Name: "daily_spend", PrimaryKey: []string{"shop_id", "account_id", "channel", "day"}},
		{Name: "order_attribution", PrimaryKey: []string{"shop_id", "order_id", "model"}},
	}
	for i := range tables {
		t := &tables[i]
		names := append(slices.Clone(t.PrimaryKey), "amount", "currency", "timezone")
		if t.Name == "order_attribution" {
			names = append(names, "day", "channel")
		}
		for _, name := range names {
			t.Columns = append(t.Columns, Column{Name: name})
		}
	}
	if !src.ForSync {
		writers := make(map[string]RowWriter, len(tables))
		for i := range tables {
			writers[tables[i].Name] = tripleWhalePreview{&tables[i]}
		}
		if err := k.read(ctx, src, time.Now(), 1, writers); err != nil {
			return Discovery{}, err
		}
	}
	return Discovery{Tables: tables}, nil
}

type tripleWhalePreview struct{ table *Table }

func (w tripleWhalePreview) WriteJSON(row []byte) error {
	if len(w.table.Preview) < 5 {
		w.table.Preview = append(w.table.Preview, row)
	}
	return nil
}
func (w tripleWhalePreview) Write(row map[string]any) error {
	raw, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return w.WriteJSON(raw)
}

func (k *tripleWhaleKind) Sync(ctx context.Context, src Source, t Table, w RowWriter) (Table, error) {
	return k.SyncDocuments(ctx, src, t, w, noDocuments{})
}
func (k *tripleWhaleKind) SyncDocuments(ctx context.Context, src Source, t Table, w RowWriter, _ DocumentWriter) (Table, error) {
	return t, k.read(ctx, src, time.Now(), tripleWhaleDays, map[string]RowWriter{t.Name: w})
}
func (k *tripleWhaleKind) SyncPass(ctx context.Context, src Source, tables []Table, rows map[string]RowWriter, _ DocumentWriter) ([]Table, error) {
	return tables, k.read(ctx, src, time.Now(), tripleWhaleDays, rows)
}

type tripleWhaleReport struct{ table, model, key, query, control string }

var tripleWhaleReports = []tripleWhaleReport{
	{"daily_spend", "", "account_id",
		"SELECT event_date AS day, channel, account_id, SUM(spend) AS amount" + tripleWhaleSpend + " GROUP BY event_date, channel, account_id",
		"SELECT COUNT(*) AS row_count FROM (SELECT channel, account_id" + tripleWhaleSpend + " GROUP BY channel, account_id) AS accounts"},
	tripleWhaleAttribution("First Click"),
	tripleWhaleAttribution("Last Click"),
}

func tripleWhaleAttribution(model string) tripleWhaleReport {
	from := " FROM pixel_orders_table WHERE " + tripleWhaleDateFilter + " AND attribution_window = 'lifetime' AND model = '" + model + "'"
	return tripleWhaleReport{"order_attribution", model, "order_id",
		"SELECT event_date AS day, order_id, channel, order_revenue AS amount" + from,
		"SELECT COUNT(DISTINCT order_id) AS row_count" + from}
}

func (k *tripleWhaleKind) read(ctx context.Context, src Source, now time.Time, days int, writers map[string]RowWriter) error {
	var s TripleWhaleSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return err
	}
	zone, err := time.LoadLocation(s.Timezone)
	if err != nil {
		return err
	}
	today := now.In(zone)
	tally := 0
	// Read and validate every selected report before hitting any snapshot
	// writer: otherwise a writer limit could mask a source failure.
	pending := make(map[string][]map[string]any, len(writers))
	seen := map[[4]string]bool{}
	pacer := rate.NewLimiter(8, 1)
	for offset := days; offset > 0; offset-- {
		day := today.AddDate(0, 0, -offset).Format(time.DateOnly)
		for _, report := range tripleWhaleReports {
			if writers[report.table] == nil {
				continue
			}
			query := func(sql string) ([]map[string]any, error) {
				rows, size, err := k.query(ctx, pacer, src.Secret, s, day, sql)
				tally += size
				if tally > tripleWhaleMaxPass {
					return nil, fmt.Errorf("Triple Whale report window exceeds its byte limit")
				}
				if err != nil {
					return nil, fmt.Errorf("Triple Whale %s %s %s: %w", report.table, report.model, day, err)
				}
				return rows, nil
			}
			control, err := query(report.control)
			if err != nil {
				return err
			}
			if len(control) != 1 {
				return fmt.Errorf("Triple Whale %s %s %s: missing row-count control", report.table, report.model, day)
			}
			count, ok := control[0]["row_count"].(json.Number)
			n, err := count.Int64()
			if !ok || err != nil || n < 0 || n > tripleWhaleMaxRows {
				return fmt.Errorf("Triple Whale %s %s %s: invalid or over-limit row-count control", report.table, report.model, day)
			}
			rows, err := query(fmt.Sprintf("%s LIMIT %d", report.query, tripleWhaleMaxRows+1))
			if err != nil {
				return err
			}
			if int64(len(rows)) != n {
				return fmt.Errorf("Triple Whale %s %s %s: row-count control mismatch", report.table, report.model, day)
			}
			for _, row := range rows {
				id := tripleWhaleID(row[report.key])
				channel, _ := row["channel"].(string)
				amount, numeric := row["amount"].(json.Number)
				if row["day"] != day || id == "" || channel == "" || !numeric {
					return fmt.Errorf("Triple Whale %s %s %s: invalid report row", report.table, report.model, day)
				}
				key := [4]string{report.table, id, report.model, ""}
				if report.model == "" {
					key[2], key[3] = channel, day
				}
				if seen[key] {
					return fmt.Errorf("Triple Whale %s %s %s: duplicate report key", report.table, report.model, day)
				}
				seen[key] = true
				out := map[string]any{"shop_id": s.ShopID, "day": day, "channel": channel, report.key: id, "amount": amount, "currency": s.Currency, "timezone": s.Timezone}
				if report.model != "" {
					out["model"] = report.model
				}
				pending[report.table] = append(pending[report.table], out)
			}
		}
	}
	for _, name := range []string{"daily_spend", "order_attribution"} {
		for _, row := range pending[name] {
			if err := writers[name].Write(row); err != nil {
				return err
			}
		}
	}
	return nil
}

func tripleWhaleID(v any) string {
	switch id := v.(type) {
	case string:
		return strings.TrimSpace(id)
	case json.Number:
		if !strings.ContainsAny(id.String(), ".-+eE") {
			return id.String()
		}
	}
	return ""
}

func (k *tripleWhaleKind) query(ctx context.Context, pacer *rate.Limiter, key string, s TripleWhaleSettings, day, sql string) ([]map[string]any, int, error) {
	body, err := json.Marshal(map[string]any{"shopId": s.ShopID, "currency": s.Currency, "query": sql,
		"period": map[string]string{"startDate": day, "endDate": day}})
	if err != nil {
		return nil, 0, err
	}
	status, header, raw, err := fetchWithHeader(ctx, k.http, func() (*http.Request, error) {
		if err := pacer.Wait(ctx); err != nil {
			return nil, err
		}
		req, err := http.NewRequest(http.MethodPost, k.base+tripleWhalePath, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", strings.TrimSpace(key))
		readOnly(req)
		return req, nil
	})
	if err != nil {
		return nil, 0, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, 0, refused(nil, "Triple Whale refused to read this shop's reports; check the key and its access")
	case http.StatusTooManyRequests:
		return nil, 0, rateLimitOf(header)
	default:
		return nil, 0, fmt.Errorf("report read returned HTTP %d", status)
	}
	part := bytes.TrimSpace(raw)
	if len(raw) >= tripleWhaleMaxReply || len(part) == 0 || part[0] != '[' || !json.Valid(part) {
		return nil, 0, fmt.Errorf("invalid or over-limit report reply; expected a JSON array")
	}
	var rows []map[string]any
	d := json.NewDecoder(bytes.NewReader(part))
	d.UseNumber()
	if err := d.Decode(&rows); err != nil || len(rows) > tripleWhaleMaxRows || slices.ContainsFunc(rows, func(row map[string]any) bool { return row == nil }) {
		return nil, 0, fmt.Errorf("invalid or over-limit report rows")
	}
	return rows, len(raw), nil
}
