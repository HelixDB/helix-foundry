package connector

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"

	"golang.org/x/time/rate"
)

var _ PassKind = (*tripleWhaleKind)(nil)
var _ ChangeReader = (*tripleWhaleKind)(nil)

var errTripleWhaleCap = errors.New("Triple Whale report exceeds its row or byte limit")

const (
	tripleWhaleDays       = 90
	tripleWhaleMaxRows    = 10_000
	tripleWhaleMaxReply   = 1 << 20
	tripleWhaleMaxStage   = 4 << 30
	tripleWhalePath       = "/api/v2/orcabase/api/sql"
	tripleWhaleDateFilter = "event_date BETWEEN @startDate AND @endDate"
	tripleWhaleSpend      = " FROM pixel_joined_tvf WHERE " + tripleWhaleDateFilter +
		" AND model = 'First Click' AND attribution_window = '1_day'"
)

var tripleWhaleShop = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}$`)
var tripleWhaleCurrency = regexp.MustCompile(`^[A-Z]{3}$`)

type TripleWhaleSettings struct {
	ShopID       string `json:"shop_id"`
	Currency     string `json:"currency"`
	Timezone     string `json:"timezone"`
	HistoryStart string `json:"history_start"`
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
		return nil, invalid("Triple Whale takes a shop ID, currency, shop time zone and history start")
	}
	if !tripleWhaleShop.MatchString(s.ShopID) || !tripleWhaleCurrency.MatchString(s.Currency) {
		return nil, invalid("enter a Triple Whale shop ID and a three-letter uppercase currency")
	}
	zone, zoneErr := time.LoadLocation(s.Timezone)
	if zoneErr != nil || s.Timezone == "" || s.Timezone == "Local" {
		return nil, invalid("enter the shop's IANA time zone (for example America/New_York)")
	}
	if s.HistoryStart == "" {
		s.HistoryStart = time.Now().In(zone).AddDate(-2, 0, 0).Format(time.DateOnly)
	}
	if start, err := time.Parse(time.DateOnly, s.HistoryStart); err != nil || start.Year() < 2000 || s.HistoryStart > time.Now().In(zone).Format(time.DateOnly) {
		return nil, invalid("enter a Triple Whale history start between 2000-01-01 and today (YYYY-MM-DD)")
	}
	return json.Marshal(s)
}

func (k *tripleWhaleKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	tables := []Table{
		{Name: "daily_spend", PrimaryKey: []string{"shop_id", "account_id", "channel", "day"}},
		{Name: "order_attribution", PrimaryKey: []string{"shop_id", "day", "order_id", "model", "touch_key"}},
	}
	for i := range tables {
		t := &tables[i]
		names := append(slices.Clone(t.PrimaryKey), "currency", "timezone")
		if t.Name == "order_attribution" {
			names = append(names, "channel", "weight", "attributed_revenue", "order_revenue", "order_currency", "is_new_customer")
			names = append(names, tripleWhaleTouchFields...)
		} else {
			names = append(names, "amount")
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
	return t, k.read(ctx, src, time.Now(), 0, map[string]RowWriter{t.Name: w})
}
func (k *tripleWhaleKind) SyncPass(ctx context.Context, src Source, tables []Table, rows map[string]RowWriter, _ DocumentWriter) ([]Table, error) {
	return tables, k.read(ctx, src, time.Now(), 0, rows)
}

type tripleWhaleReport struct{ table, model, key, query, control string }

var tripleWhaleTouchFields = []string{"campaign_id", "adset_id", "ad_id", "campaign_name", "adset_name", "ad_name", "click_ts"}

var tripleWhaleReports = []tripleWhaleReport{
	{"daily_spend", "", "account_id",
		"SELECT event_date AS day, channel, account_id, SUM(spend) AS amount" + tripleWhaleSpend + " GROUP BY event_date, channel, account_id",
		"SELECT day, COUNT(*) AS row_count FROM (SELECT event_date AS day, channel, account_id" + tripleWhaleSpend + " GROUP BY event_date, channel, account_id) AS accounts GROUP BY day"},
	tripleWhaleAttribution("First Click"),
	tripleWhaleAttribution("Last Click"),
	tripleWhaleAttribution("Triple Attribution"),
	tripleWhaleAttribution("Linear All"),
}

func tripleWhaleAttribution(model string) tripleWhaleReport {
	from := " FROM pixel_orders_table WHERE " + tripleWhaleDateFilter + " AND attribution_window = 'lifetime' AND model = '" + model + "'"
	return tripleWhaleReport{"order_attribution", model, "order_id",
		"SELECT event_date AS day, order_id, channel, " + strings.Join(tripleWhaleTouchFields, ", ") +
			", is_new_customer, currency AS order_currency, linear_weight AS weight, order_revenue, order_revenue * linear_weight AS attributed_revenue" + from,
		"SELECT event_date AS day, COUNT(*) AS row_count" + from + " GROUP BY event_date"}
}

func tripleWhaleDates(src Source, now time.Time) (TripleWhaleSettings, time.Time, time.Time, error) {
	var s TripleWhaleSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return s, time.Time{}, time.Time{}, err
	}
	zone, err := time.LoadLocation(s.Timezone)
	if err != nil {
		return s, time.Time{}, time.Time{}, err
	}
	today, _ := time.Parse(time.DateOnly, now.In(zone).Format(time.DateOnly))
	if s.HistoryStart == "" {
		s.HistoryStart = today.AddDate(-2, 0, 0).Format(time.DateOnly)
	}
	first, err := time.Parse(time.DateOnly, s.HistoryStart)
	return s, first, today, err
}

func (k *tripleWhaleKind) read(ctx context.Context, src Source, now time.Time, days int, writers map[string]RowWriter) error {
	s, first, today, err := tripleWhaleDates(src, now)
	if err != nil {
		return err
	}
	if days > 0 {
		first = today.AddDate(0, 0, -days)
	}
	// Stage on disk so a later report error never reaches either snapshot
	// writer, even if an earlier report would have hit a writer cap.
	staged := make(map[string]*tripleWhaleStage, len(writers))
	for name := range writers {
		file, err := os.CreateTemp("", "foundry-triple-whale-*")
		if err != nil {
			return err
		}
		defer os.Remove(file.Name())
		defer file.Close()
		staged[name] = &tripleWhaleStage{file: file, buffer: bufio.NewWriter(file)}
	}
	if err := k.readRange(ctx, src, s, first, today, func(table string, row map[string]any) error {
		enc := json.NewEncoder(staged[table])
		enc.SetEscapeHTML(false)
		return enc.Encode(row)
	}, func(table string) bool { return staged[table] != nil }); err != nil {
		return err
	}
	for name, stage := range staged {
		if err := stage.buffer.Flush(); err != nil {
			return err
		}
		if _, err := stage.file.Seek(0, io.SeekStart); err != nil {
			return err
		}
		d := json.NewDecoder(stage.file)
		d.UseNumber()
		for {
			var row map[string]any
			if err := d.Decode(&row); err == io.EOF {
				break
			} else if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := writers[name].Write(row); err != nil {
				return err
			}
		}
		if stage.size > tripleWhaleMaxStage {
			return fmt.Errorf("Triple Whale staged table exceeds 4 GiB")
		}
	}
	return nil
}

type tripleWhaleStage struct {
	file   *os.File
	buffer *bufio.Writer
	size   int64
}

func (s *tripleWhaleStage) Write(p []byte) (int, error) {
	// Keep the first row over the native cap so its writer reports the table
	// limit, but continue validating every report before replaying the spool.
	if s.size > tripleWhaleMaxStage {
		return len(p), nil
	}
	n, err := s.buffer.Write(p)
	s.size += int64(n)
	return n, err
}

func (k *tripleWhaleKind) readRange(ctx context.Context, src Source, s TripleWhaleSettings, first, until time.Time,
	write func(string, map[string]any) error, selected func(string) bool) error {
	pacer := rate.NewLimiter(8, 1)
	for start := first; start.Before(until); {
		next := time.Date(start.Year(), start.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		if next.After(until) {
			next = until
		}
		for _, report := range tripleWhaleReports {
			if selected(report.table) {
				if err := k.readWindow(ctx, src, s, pacer, report, start, next, write); err != nil {
					label := report.table
					if report.model != "" {
						label += " " + report.model
					}
					return fmt.Errorf("Triple Whale %s %s: %w", label, start.Format(time.DateOnly), err)
				}
			}
		}
		start = next
	}
	return ctx.Err()
}

func (k *tripleWhaleKind) readWindow(ctx context.Context, src Source, s TripleWhaleSettings, pacer *rate.Limiter,
	r tripleWhaleReport, start, until time.Time, write func(string, map[string]any) error) error {
	rows, err := k.checkedWindow(ctx, src, s, pacer, r, start.Format(time.DateOnly), until.AddDate(0, 0, -1).Format(time.DateOnly))
	if days := int(until.Sub(start) / (24 * time.Hour)); errors.Is(err, errTripleWhaleCap) && days > 1 {
		mid := start.AddDate(0, 0, days/2)
		if err := k.readWindow(ctx, src, s, pacer, r, start, mid, write); err != nil {
			return err
		}
		return k.readWindow(ctx, src, s, pacer, r, mid, until, write)
	}
	if err != nil {
		return err
	}
	// The source has no touch ID. Preserve multiplicity for equal grain;
	// sorting by the projected row makes suffix assignment replayable.
	if r.model != "" {
		slices.SortFunc(rows, func(a, b map[string]any) int {
			return strings.Compare(a["sort_key"].(string), b["sort_key"].(string))
		})
	}
	seen := map[string]int{}
	for _, row := range rows {
		key := row["row_key"].(string)
		delete(row, "row_key")
		delete(row, "sort_key")
		if r.model == "" {
			if seen[key] != 0 {
				return fmt.Errorf("duplicate report key")
			}
		} else {
			row["touch_key"] = fmt.Sprintf("%s:%d", key, seen[key])
		}
		seen[key]++
		if err := write(r.table, row); err != nil {
			return err
		}
	}
	return nil
}

func (k *tripleWhaleKind) checkedWindow(ctx context.Context, src Source, s TripleWhaleSettings, pacer *rate.Limiter, r tripleWhaleReport, first, last string) ([]map[string]any, error) {
	query := func(sql string) ([]map[string]any, error) {
		return k.query(ctx, pacer, src.Secret, s, first, last, sql)
	}
	control, err := query(r.control)
	if err != nil {
		return nil, err
	}
	counts := map[string]int64{}
	var total int64
	for _, row := range control {
		day, valid := tripleWhaleDay(row["day"], first, last)
		count, ok := row["row_count"].(json.Number)
		n, err := count.Int64()
		_, dup := counts[day]
		if !valid || !ok || err != nil || n < 0 || dup {
			return nil, fmt.Errorf("invalid daily row-count control")
		}
		if n > tripleWhaleMaxRows || total+n > tripleWhaleMaxRows {
			return nil, errTripleWhaleCap
		}
		counts[day] = n
		total += n
	}
	rows, err := query(fmt.Sprintf("%s LIMIT %d", r.query, tripleWhaleMaxRows+1))
	if err != nil {
		return nil, err
	}
	if int64(len(rows)) != total {
		return nil, fmt.Errorf("row-count control mismatch")
	}
	for i, input := range rows {
		row := map[string]any{}
		for _, key := range []string{"day", r.key, "channel", "amount", "weight", "order_revenue", "attributed_revenue", "order_currency", "is_new_customer"} {
			if value, ok := input[key]; ok {
				row[key] = value
			}
		}
		for _, key := range tripleWhaleTouchFields {
			if value, ok := input[key]; ok && r.model != "" {
				row[key] = value
			}
		}
		for _, value := range row {
			switch value.(type) {
			case nil, string, bool, json.Number:
			default:
				return nil, fmt.Errorf("invalid non-scalar report field")
			}
		}
		rows[i] = row
		day, valid := tripleWhaleDay(row["day"], first, last)
		id := tripleWhaleID(row[r.key])
		channel, _ := row["channel"].(string)
		if !valid || id == "" || channel == "" || counts[day] <= 0 {
			return nil, fmt.Errorf("invalid report row or daily row-count control mismatch")
		}
		counts[day]--
		row[r.key], row["shop_id"], row["currency"], row["timezone"] = id, s.ShopID, s.Currency, s.Timezone
		grain := []any{day, id, channel}
		if r.model == "" {
			if _, ok := row["amount"].(json.Number); !ok {
				return nil, fmt.Errorf("invalid spend amount")
			}
		} else {
			for _, name := range []string{"weight", "order_revenue", "attributed_revenue"} {
				if _, ok := row[name].(json.Number); !ok {
					return nil, fmt.Errorf("invalid attribution %s", name)
				}
			}
			row["model"] = r.model
			for i, field := range []string{"campaign_id", "adset_id", "ad_id"} {
				value := tripleWhaleID(row[field])
				if value == "" {
					grain = append(grain, nil, row[tripleWhaleTouchFields[3+i]])
					row[field] = nil
				} else {
					grain = append(grain, value)
					row[field] = value
				}
			}
			grain = append(grain, row["click_ts"], row["is_new_customer"], row["order_currency"])
			raw, _ := json.Marshal(row)
			row["sort_key"] = string(raw)
		}
		key, _ := json.Marshal(grain)
		row["row_key"] = string(key)
	}
	return rows, nil
}

func tripleWhaleDay(v any, first, last string) (string, bool) {
	day, ok := v.(string)
	_, err := time.Parse(time.DateOnly, day)
	return day, ok && err == nil && day >= first && day <= last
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

func (k *tripleWhaleKind) query(ctx context.Context, pacer *rate.Limiter, key string, s TripleWhaleSettings, first, last, sql string) ([]map[string]any, error) {
	body, err := json.Marshal(map[string]any{"shopId": s.ShopID, "currency": s.Currency, "query": sql,
		"period": map[string]string{"startDate": first, "endDate": last}})
	if err != nil {
		return nil, err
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
		return nil, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, refused(nil, "Triple Whale refused to read this shop's reports; check the key and its access")
	case http.StatusTooManyRequests:
		return nil, rateLimitOf(header)
	default:
		if status >= 400 && status < 500 {
			var reply struct {
				Message string `json:"message"`
			}
			// Surface only a known code, never the vendor's message or data.
			if json.Unmarshal(raw, &reply) == nil && strings.Contains(reply.Message, "Code: 47.") {
				return nil, fmt.Errorf("report read returned HTTP %d (vendor code 47)", status)
			}
		}
		return nil, fmt.Errorf("report read returned HTTP %d", status)
	}
	part := bytes.TrimSpace(raw)
	if len(raw) >= tripleWhaleMaxReply {
		return nil, errTripleWhaleCap
	}
	if len(part) > 0 && part[0] == '{' {
		var reply struct {
			Success bool            `json:"success"`
			Data    json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(part, &reply); err != nil || !reply.Success {
			return nil, fmt.Errorf("invalid or unsuccessful report reply")
		}
		part = bytes.TrimSpace(reply.Data)
	}
	if len(part) == 0 || part[0] != '[' || !json.Valid(part) {
		return nil, fmt.Errorf("invalid report reply; expected a JSON array")
	}
	var rows []map[string]any
	d := json.NewDecoder(bytes.NewReader(part))
	d.UseNumber()
	if err := d.Decode(&rows); err != nil || slices.ContainsFunc(rows, func(row map[string]any) bool { return row == nil }) {
		return nil, fmt.Errorf("invalid or over-limit report rows")
	}
	if len(rows) > tripleWhaleMaxRows {
		return nil, errTripleWhaleCap
	}
	return rows, nil
}
