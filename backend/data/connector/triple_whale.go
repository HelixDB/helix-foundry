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
	"maps"
	"net"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"golang.org/x/time/rate"
)

// The triple_whale kind reads one shop's reports through Triple Whale's
// read-only SQL API (POST /api/v2/orcabase/api/sql), with an API key sent as
// x-api-key. Triple Whale documents a 401 for a key that is missing,
// expired (90 days unless made otherwise) or revoked, a 403 for a missing or
// malformed shop ID, and a 500 for one that matches no store the key reaches.
//
//   - daily_spend: what each ad account of a channel spent on a shop day.
//   - order_attribution: one row per touch an order is attributed to, under
//     each of four attribution models. The models are views of the same
//     orders, so their rows are never added together.
//
// What a row's order_revenue means depends on its model, so it is stored
// under two names. First Click and Last Click give an order one row with all
// of its revenue, and Linear All scales each row to the touch's share, so
// for these attributed_revenue and attributed_orders add up within one
// model. Every Triple Attribution row carries the whole order, so its amount
// is full_order_revenue, which repeats on each row of the order and is never
// added up over them. Nothing is multiplied by a weight.
//
// Reports are read for whole shop days, up to yesterday, a calendar month at
// a time. Triple Whale documents no limit on a reply, so each window's rows
// are counted per day by a query of their own, and rows that don't match the
// counts are read again (tripleWhaleReads) before the read fails. A read
// that fails stores nothing. triple-whale.md says more.
var (
	_ PassKind       = (*tripleWhaleKind)(nil)
	_ ChangeReader   = (*tripleWhaleKind)(nil)
	_ IntervalFloor  = (*tripleWhaleKind)(nil)
	_ FullReadSpacer = (*tripleWhaleKind)(nil)
)

// errTripleWhaleMoved is a window whose rows and counts disagree: a row came
// or went between the queries, or the reply was cut short.
var errTripleWhaleMoved = errors.New("triple whale: a report's rows don't match its counts")

// tripleWhalePage is the most rows one query asks for, and about the most
// one window of several days holds: a larger one is split down to its days,
// and a day is read in pages. Tests lower it.
var tripleWhalePage = 10_000

// tripleWhalePace is Triple Whale's limit of queries a second, for a user's
// every key. Past its other one, 100 a minute, a 429 says when to go on
// (Retry-After). Tests raise it.
var tripleWhalePace = rate.Limit(5)

// tripleWhaleInteractiveTimeout bounds a query a person waits on: the site
// gives up on the answer after 60 seconds. Tests shorten it.
var tripleWhaleInteractiveTimeout = 30 * time.Second

const (
	// tripleWhaleDays are the days before a table was sized that a change read reads again.
	tripleWhaleDays = 90
	// tripleWhaleReads are the times a window is read before rows that don't
	// match their counts fail the read.
	tripleWhaleReads = 4
	// tripleWhaleCounting is the longest a test counts the history's rows.
	tripleWhaleCounting = 15 * time.Second
	tripleWhalePath     = "/api/v2/orcabase/api/sql"
	// tripleWhaleNone is the account or channel of rows Triple Whale gives none.
	tripleWhaleNone       = "(none)"
	tripleWhaleDateFilter = "event_date BETWEEN @startDate AND @endDate"
	tripleWhaleSpend      = " FROM pixel_joined_tvf WHERE " + tripleWhaleDateFilter +
		" AND model = 'First Click' AND attribution_window = '1_day'"
	// tripleWhaleAccounts groups spend, with a null account or channel and an
	// empty one in one group. No alias is a source column's name, which
	// ClickHouse would read in its place.
	tripleWhaleAccounts = "event_date AS day, COALESCE(channel, '') AS spend_channel, COALESCE(account_id, '') AS spend_account"
	tripleWhaleGroups   = " GROUP BY event_date, COALESCE(channel, ''), COALESCE(account_id, '')"
)

var tripleWhaleShop = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}$`)
var tripleWhaleVendorCode = regexp.MustCompile(`^Code: ([0-9]{1,4})\.`)
var tripleWhaleMissingFields = regexp.MustCompile(`^Missing fields: (shopId|query|period|startDate|endDate|currency)(, (shopId|query|period|startDate|endDate|currency)){0,5}$`)
var tripleWhaleCurrency = regexp.MustCompile(`^[A-Z]{3}$`)

type TripleWhaleSettings struct {
	ShopID       string `json:"shop_id"`
	Currency     string `json:"currency"`
	Timezone     string `json:"timezone"`
	HistoryStart string `json:"history_start"`
	// Campaigns adds the campaign tables, read in full at every sync.
	Campaigns  bool `json:"campaigns,omitempty"`
	OrderCosts bool `json:"order_costs,omitempty"`
	AdBids     bool `json:"ad_bids,omitempty"`
	// Reports adds the tables of tripleWhaleExtras.
	Reports bool `json:"reports,omitempty"`
}

type tripleWhaleKind struct {
	base string
	http *http.Client
}

func (*tripleWhaleKind) Name() string              { return "triple_whale" }
func (*tripleWhaleKind) DisplayName() string       { return "Triple Whale" }
func (*tripleWhaleKind) Hint(secret string) string { return keyHint(strings.TrimSpace(secret), 0) }
func (*tripleWhaleKind) Streams(Source) []Stream   { return nil }

// MinInterval keeps a connector to one scheduled sync an hour: the reports
// end yesterday, and every change read reads 90 days of them again.
func (*tripleWhaleKind) MinInterval(Source) time.Duration { return time.Hour }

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
	s.ShopID = strings.TrimSpace(s.ShopID)
	if !tripleWhaleShop.MatchString(s.ShopID) {
		return nil, invalid("enter the shop ID as Triple Whale's address shows it after shop-id=, such as example.myshopify.com")
	}
	if !tripleWhaleCurrency.MatchString(s.Currency) {
		return nil, invalid("enter the reporting currency as a three-letter uppercase code, such as USD")
	}
	zone, zoneErr := time.LoadLocation(s.Timezone)
	if zoneErr != nil || s.Timezone == "" || s.Timezone == "Local" {
		return nil, invalid("enter the shop's IANA time zone (for example America/New_York)")
	}
	if s.HistoryStart == "" {
		s.HistoryStart = time.Now().In(zone).AddDate(-1, 0, 0).Format(time.DateOnly)
	}
	if start, err := time.Parse(time.DateOnly, s.HistoryStart); err != nil || start.Year() < 2000 || s.HistoryStart > time.Now().In(zone).Format(time.DateOnly) {
		return nil, invalid("enter a Triple Whale history start between 2000-01-01 and today (YYYY-MM-DD)")
	}
	return json.Marshal(s)
}

// Discover lists the two tables, and the optional ones chosen. A test also
// reads yesterday's rows of every report but tripleWhaleExtras, which proves
// the key, the shop and each query, and counts the two tables' rows since the
// history start (EstimatedRows), where Triple Whale answers that in time.
func (k *tripleWhaleKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	tables := []Table{
		{Name: "daily_spend", PrimaryKey: []string{"shop_id", "account_id", "channel", "day"},
			Columns: []Column{{Name: "currency", Type: "string"}, {Name: "timezone", Type: "string"}, {Name: "amount", Type: "number"}}},
		{Name: "order_attribution", PrimaryKey: []string{"shop_id", "day", "order_id", "model", "touch_key"},
			Columns: []Column{{Name: "currency", Type: "string"}, {Name: "timezone", Type: "string"}, {Name: "channel", Type: "string"},
				{Name: "attributed_revenue", Type: "number", Nullable: true}, {Name: "attributed_orders", Type: "number", Nullable: true},
				{Name: "full_order_revenue", Type: "number", Nullable: true}, {Name: "order_currency", Type: "string", Nullable: true},
				{Name: "is_new_customer", Type: "boolean", Nullable: true}}},
	}
	for _, name := range tripleWhaleTouchFields {
		tables[1].Columns = append(tables[1].Columns, Column{Name: name, Type: "string", Nullable: true})
	}
	var settings TripleWhaleSettings
	if err := json.Unmarshal(orEmpty(src.Settings), &settings); err != nil {
		return Discovery{}, err
	}
	if settings.Campaigns {
		tables = append(tables, tripleWhaleCampaignTables()...)
	}
	tables = append(tables, tripleWhaleFinanceTables(settings)...)
	for i, t := range tables {
		var key []Column
		for _, name := range t.PrimaryKey {
			key = append(key, Column{Name: name, Type: "string"})
		}
		tables[i].Columns = append(key, t.Columns...)
	}
	if !src.ForSync {
		writers := make(map[string]RowWriter, len(tables))
		for i := range tables {
			// A person waits on this. Each report takes two more queries, and
			// one the account can't read fails only its own table at the sync.
			if _, extra := tripleWhaleExtraOf(tables[i].Name); !extra {
				writers[tables[i].Name] = tripleWhalePreview{&tables[i]}
			}
		}
		now := time.Now()
		if err := k.read(ctx, src, now, 1, writers); err != nil {
			return Discovery{}, err
		}
		s, first, today, err := tripleWhaleDates(src, now)
		if err != nil {
			return Discovery{}, err
		}
		c := k.client(src, s)
		counting, cancel := context.WithTimeout(ctx, tripleWhaleCounting)
		defer cancel()
		for i := range tables {
			// A hint only: the reads above proved the connection.
			if tables[i].Name != "daily_spend" && tables[i].Name != "order_attribution" {
				continue
			}
			if rows, err := c.tableRows(counting, tables[i].Name, first, today); err == nil {
				tables[i].EstimatedRows = &rows
			}
		}
		if err := ctx.Err(); err != nil {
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

// tripleWhaleReport is one query's rows: a table's, of one attribution model
// for order_attribution. control counts them per day.
type tripleWhaleReport struct {
	table, model, query, control string
	// without is what an order_costs query leaves out.
	without tripleWhaleLeftOut
}

var tripleWhaleTouchFields = []string{"campaign_id", "adset_id", "ad_id", "campaign_name", "adset_name", "ad_name", "click_ts"}

var tripleWhaleReports = []tripleWhaleReport{
	{"daily_spend", "",
		"SELECT " + tripleWhaleAccounts + ", SUM(spend) AS amount" + tripleWhaleSpend + tripleWhaleGroups,
		"SELECT day, COUNT(*) AS row_count FROM (SELECT " + tripleWhaleAccounts + tripleWhaleSpend + tripleWhaleGroups + ") AS accounts GROUP BY day", leftOutNothing},
	tripleWhaleAttribution("First Click"),
	tripleWhaleAttribution("Last Click"),
	tripleWhaleAttribution("Triple Attribution"),
	tripleWhaleAttribution("Linear All"),
}

func tripleWhaleAttribution(model string) tripleWhaleReport {
	from := " FROM pixel_orders_table WHERE " + tripleWhaleDateFilter + " AND attribution_window = 'lifetime' AND model = '" + model + "'"
	return tripleWhaleReport{"order_attribution", model,
		"SELECT event_date AS day, order_id, channel, " + strings.Join(tripleWhaleTouchFields, ", ") +
			", is_new_customer, currency AS order_currency, order_revenue, orders_quantity" + from,
		"SELECT event_date AS day, COUNT(*) AS row_count" + from + " GROUP BY event_date", leftOutNothing}
}

// page reads the report's rows from offset, ordered by every column it
// selects: rows that tie are the same row, so pages of one report line up.
func (r tripleWhaleReport) page(offset int) string {
	columns := 4
	switch r.table {
	case "ad_bids":
		columns = 7
	case "order_costs":
		columns = len(orderCostsFields(r.without))
	case "order_attribution":
		columns = 7 + len(tripleWhaleTouchFields)
	}
	if e, ok := tripleWhaleExtraOf(r.table); ok {
		columns = 1 + len(strings.Fields(e.keys+" "+e.text+" "+e.numbers))
	}
	order := make([]string, columns)
	for i := range order {
		order[i] = strconv.Itoa(i + 1)
	}
	return fmt.Sprintf("%s ORDER BY %s LIMIT %d OFFSET %d", r.query, strings.Join(order, ", "), tripleWhalePage, offset)
}

// sameRow says whether a page starts on the row the last one ended on. A sum
// of a grouped report may round otherwise each time it is asked; its keys and
// names may not.
func (r tripleWhaleReport) sameRow(a, b map[string]any) bool {
	if e, ok := tripleWhaleExtraOf(r.table); ok {
		a, b = maps.Clone(a), maps.Clone(b)
		for _, field := range strings.Fields(e.numbers) {
			delete(a, "sum_"+field)
			delete(b, "sum_"+field)
		}
	}
	return reflect.DeepEqual(a, b)
}

// window names the report and days (inclusive) in a refusal.
func (r tripleWhaleReport) window(first, last string) string {
	name := r.table + " report"
	if r.model != "" {
		name += " (" + r.model + ")"
	}
	if first == last {
		return name + " for " + first
	}
	return name + " for " + first + " to " + last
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
		s.HistoryStart = today.AddDate(-1, 0, 0).Format(time.DateOnly)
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
	// Stage on disk so a later report's error never reaches a snapshot
	// writer. A table over a limit is read no further: its stage holds the
	// row that went over, for its writer to report.
	staged := make(map[string]*tripleWhaleStage, len(writers))
	for name := range writers {
		file, err := os.CreateTemp(src.Limits.TempDir, "foundry-triple-whale-*")
		if err != nil {
			return err
		}
		defer os.Remove(file.Name())
		defer file.Close()
		staged[name] = &tripleWhaleStage{limits: src.Limits, file: file, buffer: bufio.NewWriter(file)}
	}
	c, staging := k.client(src, s), stagingOf(ctx)
	if err := c.readRange(ctx, first, today,
		func(table string, row map[string]any) error {
			staging.Staged()
			return staged[table].write(row)
		},
		func(table string) bool { return staged[table] != nil && !staged[table].over() }); err != nil {
		return err
	}
	facts := staged["campaign_daily"]
	over := facts != nil && facts.over()
	if c.campaignErr == nil && over {
		c.campaignErr = refused(nil, "it holds more rows or bytes than one table may")
	}
	if c.campaignErr != nil {
		// campaign_daily keeps its last snapshot; campaign_days says no day of
		// this sync was loaded, so none reads as zero.
		if stage := staged["campaign_days"]; stage != nil {
			stage.buffer.Reset(stage.file)
			if err := stage.file.Truncate(0); err != nil {
				return err
			}
			if _, err := stage.file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			stage.rows, stage.size = 0, 0
			for day := first; day.Before(today); day = day.AddDate(0, 0, 1) {
				if err := stage.write(map[string]any{"shop_id": s.ShopID, "day": day.Format(time.DateOnly), "status": "rejected"}); err != nil {
					return err
				}
			}
		}
		// With campaign_daily left out, campaign_days carries the reason.
		table := "campaign_daily"
		if writers[table] == nil {
			table = "campaign_days"
		}
		if w := writers[table]; w != nil {
			failer, ok := w.(TableFailer)
			if !ok {
				return c.campaignErr
			}
			delete(staged, table)
			why := c.campaignErr.Error()
			var refusal *RefusedError
			if errors.As(c.campaignErr, &refusal) {
				why = refusal.Message
			}
			if err := failer.FailTable(&TableLimitError{Message: "Triple Whale's campaign report can't be read, so Helix kept what table " + table + " had: " + why,
				Err: c.campaignErr, Passing: !over}); err != nil {
				return err
			}
		}
	}
	for table, failure := range c.financeErrors {
		failer, ok := writers[table].(TableFailer)
		if !ok {
			return failure
		}
		over := staged[table].over()
		delete(staged, table)
		why, _ := oneTables(ctx, failure)
		if err := failer.FailTable(&TableLimitError{Message: fmt.Sprintf("table %s can't be synced: %s", table, why), Err: failure, Passing: !over}); err != nil {
			return err
		}
	}
	for name, stage := range staged {
		kept := first
		if _, extra := tripleWhaleExtraOf(name); extra || name == "order_costs" || name == "ad_bids" {
			if err := keepUnwrittenBefore(writers[name], first, "day"); err != nil {
				return err
			}
			kept = time.Time{}
		}
		coversKeeping(writers[name], first, today.AddDate(0, 0, -1), kept)
		if err := stage.buffer.Flush(); err != nil {
			return err
		}
		if _, err := stage.file.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if err := staging.Replay(func() error {
			d := json.NewDecoder(stage.file)
			d.UseNumber()
			for {
				var row map[string]any
				if err := d.Decode(&row); err == io.EOF {
					return nil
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
		}); err != nil {
			return err
		}
	}
	return nil
}

// tripleWhaleStage counts a table's rows and their bytes as its snapshot
// will, and spools them.
type tripleWhaleStage struct {
	limits     Limits
	file       *os.File
	buffer     *bufio.Writer
	rows, size int64
}

func (s *tripleWhaleStage) over() bool {
	return s.limits.MaxRows > 0 && s.rows > s.limits.MaxRows || s.limits.MaxBytes > 0 && s.size > s.limits.MaxBytes
}

func (s *tripleWhaleStage) write(row map[string]any) error {
	if s.over() {
		return nil
	}
	var line bytes.Buffer
	enc := json.NewEncoder(&line)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(row); err != nil {
		return err
	}
	s.rows, s.size = s.rows+1, s.size+int64(line.Len())
	_, err := s.buffer.Write(line.Bytes())
	return err
}

// tripleWhaleClient reads one connector's reports.
type tripleWhaleClient struct {
	base, key string
	http      *http.Client
	pacer     *rate.Limiter
	s         TripleWhaleSettings
	// campaignErr ends the campaign report alone: the other tables go on.
	campaignErr   error
	financeErrors map[string]error
	// without is what Triple Whale didn't answer order_costs with: the sync
	// reads the rest without it.
	without tripleWhaleLeftOut
}

func (k *tripleWhaleKind) client(src Source, s TripleWhaleSettings) *tripleWhaleClient {
	return &tripleWhaleClient{base: k.base, key: strings.TrimSpace(src.Secret), http: k.http, pacer: rate.NewLimiter(tripleWhalePace, 1), s: s}
}

// readRange writes the rows of the days from first up to until of the tables
// wanted, asking before each window whether one still is.
func (c *tripleWhaleClient) readRange(ctx context.Context, first, until time.Time,
	write func(string, map[string]any) error, wanted func(string) bool) error {
	for start := first; start.Before(until); {
		next := time.Date(start.Year(), start.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		if next.After(until) {
			next = until
		}
		for _, report := range tripleWhaleReports {
			if err := c.readWindow(ctx, report, start, next, write, wanted); err != nil {
				return err
			}
		}
		start = next
	}
	if err := c.readFinance(ctx, first, until, write, wanted); err != nil {
		return err
	}
	// In three quarters of the time left, so a slow report leaves time to publish.
	reading := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		reading, cancel = context.WithDeadline(ctx, deadline.Add(-time.Until(deadline)/4))
		defer cancel()
	}
	facts := wanted("campaign_daily")
	for day := first; day.Before(until) && (wanted("campaign_daily") || wanted("campaign_days")); day = day.AddDate(0, 0, 1) {
		// Over its limit, campaign_daily is not published: read no further.
		if facts && !wanted("campaign_daily") {
			break
		}
		err := c.readCampaignDay(reading, day.Format(time.DateOnly), write, wanted)
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Only a rejected key is the whole sync's: spend and attribution are
		// read by now, and the next sync reads the campaigns again.
		if _, alone := oneTables(ctx, err); !alone {
			return err
		}
		if reading.Err() != nil {
			err = refused(err, "it took longer to read than a sync may spend on it")
		}
		c.campaignErr = err
		break
	}
	return ctx.Err()
}

func (c *tripleWhaleClient) readWindow(ctx context.Context, r tripleWhaleReport, start, until time.Time,
	write func(string, map[string]any) error, wanted func(string) bool) error {
	if !wanted(r.table) {
		return nil
	}
	if r.table == "order_costs" {
		r = tripleWhaleOrderCosts(c.without)
	}
	first, last := start.Format(time.DateOnly), until.AddDate(0, 0, -1).Format(time.DateOnly)
	for read := range tripleWhaleReads {
		if read > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(retryBackoff(read, "")):
			}
		}
		counts, total, err := c.count(ctx, r, first, last)
		if err != nil {
			if c.leaveOut(ctx, r, err) {
				return c.readWindow(ctx, r, start, until, write, wanted)
			}
			return err
		}
		if days := int(until.Sub(start) / (24 * time.Hour)); total > int64(tripleWhalePage) && days > 1 {
			mid := start.AddDate(0, 0, days/2)
			if err := c.readWindow(ctx, r, start, mid, write, wanted); err != nil {
				return err
			}
			return c.readWindow(ctx, r, mid, until, write, wanted)
		}
		rows, err := c.rows(ctx, r, first, last, counts, total)
		if errors.Is(err, errTripleWhaleMoved) {
			continue
		}
		if err != nil {
			if c.leaveOut(ctx, r, err) {
				return c.readWindow(ctx, r, start, until, write, wanted)
			}
			return err
		}
		for _, row := range rows {
			if err := write(r.table, row); err != nil {
				return err
			}
		}
		return nil
	}
	return refused(errTripleWhaleMoved, "Triple Whale's %s kept changing while Helix read it, %d times, so Helix kept what it had; Helix will retry",
		r.window(first, last), tripleWhaleReads)
}

// tableRows counts a table's rows of the days from first up to until, three
// months a query.
func (c *tripleWhaleClient) tableRows(ctx context.Context, table string, first, until time.Time) (int64, error) {
	var rows int64
	for start := first; start.Before(until); start = start.AddDate(0, 3, 0) {
		last := start.AddDate(0, 3, 0)
		if last.After(until) {
			last = until
		}
		for _, r := range tripleWhaleReports {
			if r.table != table {
				continue
			}
			_, n, err := c.count(ctx, r, start.Format(time.DateOnly), last.AddDate(0, 0, -1).Format(time.DateOnly))
			if err != nil {
				return 0, err
			}
			rows += n
		}
	}
	return rows, nil
}

// count is the report's rows per day, and in all.
func (c *tripleWhaleClient) count(ctx context.Context, r tripleWhaleReport, first, last string) (map[string]int64, int64, error) {
	what := r.window(first, last)
	control, err := c.query(ctx, what, first, last, r.control)
	if err != nil {
		return nil, 0, err
	}
	counts := map[string]int64{}
	var total int64
	for _, row := range control {
		day, valid := tripleWhaleDay(row["day"], first, last)
		number, ok := tripleWhaleNumber(row["row_count"])
		n, err := number.Int64()
		if _, dup := counts[day]; !valid || !ok || err != nil || n < 0 || dup {
			return nil, 0, tripleWhaleUnread(what, "a day's row count")
		}
		counts[day] = n
		total += n
	}
	return counts, total, nil
}

// tripleWhaleUnread refuses an answer Helix can't read, naming the part and
// nothing the answer held.
func tripleWhaleUnread(what, part string) error {
	return refused(nil, "Triple Whale sent its %s with %s Helix can't read; Helix will retry", what, part)
}

// rows reads a window whole, a page at a time, and returns its rows as
// stored once they match its counts, else errTripleWhaleMoved. A page starts
// on the last row of the one before, which must come again as it was, and
// a reply shorter than a page goes on from what came.
func (c *tripleWhaleClient) rows(ctx context.Context, r tripleWhaleReport, first, last string, counts map[string]int64, total int64) ([]map[string]any, error) {
	what := r.window(first, last)
	var inputs []map[string]any
	for {
		page, err := c.query(ctx, what, first, last, r.page(max(len(inputs)-1, 0)))
		if err != nil {
			return nil, err
		}
		if n := len(inputs); n > 0 {
			if len(page) == 0 || !r.sameRow(page[0], inputs[n-1]) {
				return nil, errTripleWhaleMoved
			}
			page = page[1:]
		}
		inputs = append(inputs, page...)
		if len(page) == 0 || int64(len(inputs)) >= total {
			break
		}
	}
	if int64(len(inputs)) != total {
		return nil, errTripleWhaleMoved
	}
	type stored struct {
		key, sort string
		row       map[string]any
	}
	rows := make([]stored, 0, len(inputs))
	for _, input := range inputs {
		day, valid := tripleWhaleDay(input["day"], first, last)
		if !valid {
			return nil, tripleWhaleUnread(what, "a day")
		}
		if counts[day]--; counts[day] < 0 {
			return nil, errTripleWhaleMoved
		}
		row := map[string]any{"shop_id": c.s.ShopID, "day": day, "currency": c.s.Currency, "timezone": c.s.Timezone}
		if r.table == "ad_bids" {
			delete(row, "currency")
			account, channel := tripleWhaleID(input["spend_account"]), tripleWhaleID(input["spend_channel"])
			adset, ad := tripleWhaleID(input["bid_adset"]), tripleWhaleID(input["bid_ad"])
			if ad == "" {
				return nil, tripleWhaleUnread(what, "an ad without its ID")
			}
			// The query answers "" for none: anything else unread would be a wrong key.
			for from, id := range map[string]string{"spend_account": account, "spend_channel": channel, "bid_adset": adset} {
				if id == "" && input[from] != "" {
					return nil, tripleWhaleUnread(what, "missing or invalid "+from)
				}
			}
			row["account_id"], row["channel"] = cmp.Or(account, tripleWhaleNone), cmp.Or(channel, tripleWhaleNone)
			row["adset_id"], row["ad_id"] = cmp.Or(adset, tripleWhaleNone), ad
			row["ad_bid_amount"], row["adset_bid_amount"] = nil, nil
			for from, to := range map[string]string{"ad_bid": "ad_bid_amount", "adset_bid": "adset_bid_amount"} {
				value, exists := input[from]
				if !exists {
					return nil, tripleWhaleUnread(what, "missing "+to)
				}
				if value != nil {
					bid := tripleWhaleID(value)
					if !tripleWhaleCampaignMoney.MatchString(bid) {
						return nil, tripleWhaleUnread(what, "invalid "+to)
					}
					row[to] = bid
				}
			}
			// The report asks only for ads with a bid.
			if row["ad_bid_amount"] == nil && row["adset_bid_amount"] == nil {
				return nil, tripleWhaleUnread(what, "an ad without a bid")
			}
			key, _ := json.Marshal([]any{day, row["account_id"], row["channel"], row["adset_id"], ad}) // strings always encode
			rows = append(rows, stored{key: string(key), row: row})
			continue
		}
		if e, ok := tripleWhaleExtraOf(r.table); ok {
			key, err := e.row(what, input, row)
			if err != nil {
				return nil, err
			}
			rows = append(rows, stored{key: key, row: row})
			continue
		}
		if r.table == "order_costs" {
			order := tripleWhaleID(input["order_id"])
			if order == "" {
				return nil, tripleWhaleUnread(what, "an order without its ID")
			}
			row["order_id"] = order
			for _, field := range tripleWhaleOrderFields {
				value, exists := input[field]
				row[field] = nil
				if r.without == leftOutGoodsAndRefunds && field == tripleWhaleRefund {
					continue // unknown, not zero
				}
				if !exists {
					return nil, tripleWhaleUnread(what, "missing "+field)
				}
				if value != nil {
					amount, ok := tripleWhaleNumber(value)
					if !ok {
						return nil, tripleWhaleUnread(what, "invalid "+field)
					}
					row[field] = amount
				}
			}
			for _, field := range tripleWhaleProductFields {
				name := "products_" + field
				list, ok := input[name].([]any)
				if !ok {
					return nil, tripleWhaleUnread(what, "a product discount that is not an array")
				}
				for i, value := range list {
					if value == nil {
						continue
					}
					amount, ok := tripleWhaleNumber(value)
					if !ok {
						return nil, tripleWhaleUnread(what, "a product discount that is not a number")
					}
					list[i] = amount
				}
				row[name] = list
			}
			row[tripleWhaleGoods] = nil
			if r.without < leftOutGoods {
				cost, err := goodsCost(what, input)
				if err != nil {
					return nil, tripleWhaleColumnsError{err}
				}
				row[tripleWhaleGoods] = cost
			}
			rows = append(rows, stored{key: order, row: row})
			continue
		}
		if r.model == "" {
			account, channel := tripleWhaleID(input["spend_account"]), tripleWhaleID(input["spend_channel"])
			amount, ok := tripleWhaleNumber(input["amount"])
			if input["amount"] == nil {
				amount, ok = "0", true
			}
			spent, err := amount.Float64()
			if !ok || err != nil {
				return nil, tripleWhaleUnread(what, "an amount")
			}
			// Channels without ads, such as Direct, have rows of no account and no spend.
			if account == "" && spent == 0 {
				continue
			}
			row["account_id"], row["channel"], row["amount"] = cmp.Or(account, tripleWhaleNone), cmp.Or(channel, tripleWhaleNone), amount
			key, _ := json.Marshal([]any{day, account, channel}) // strings always encode
			rows = append(rows, stored{key: string(key), row: row})
			continue
		}
		order := tripleWhaleID(input["order_id"])
		if order == "" {
			return nil, tripleWhaleUnread(what, "an order without its ID")
		}
		row["order_id"], row["model"], row["channel"] = order, r.model, cmp.Or(tripleWhaleID(input["channel"]), tripleWhaleNone)
		grain := []any{day, order, row["channel"]}
		for i, field := range []string{"campaign_id", "adset_id", "ad_id"} {
			name := tripleWhaleTouchFields[3+i]
			row[field], row[name] = nil, nil
			if text := tripleWhaleID(input[name]); text != "" {
				row[name] = text
			}
			if id := tripleWhaleID(input[field]); id != "" {
				row[field] = id
				grain = append(grain, id)
			} else {
				grain = append(grain, nil, row[name])
			}
		}
		row["click_ts"], row["order_currency"], row["is_new_customer"] = nil, nil, nil
		for _, field := range []string{"click_ts", "order_currency"} {
			if text := tripleWhaleID(input[field]); text != "" {
				row[field] = text
			}
		}
		switch fmt.Sprint(input["is_new_customer"]) {
		case "true", "1":
			row["is_new_customer"] = true
		case "false", "0":
			row["is_new_customer"] = false
		}
		grain = append(grain, row["click_ts"], row["is_new_customer"], row["order_currency"])
		// Every Triple Attribution row carries the whole order; the other
		// models' rows carry their own share.
		row["attributed_revenue"], row["attributed_orders"], row["full_order_revenue"] = nil, nil, nil
		amounts := map[string]string{"order_revenue": "attributed_revenue", "orders_quantity": "attributed_orders"}
		if r.model == "Triple Attribution" {
			amounts = map[string]string{"order_revenue": "full_order_revenue"}
		}
		for from, to := range amounts {
			value, sent := input[from]
			number, ok := tripleWhaleNumber(value)
			if !sent || value != nil && !ok {
				return nil, tripleWhaleUnread(what, "an amount")
			}
			if ok {
				row[to] = number
			}
		}
		key, _ := json.Marshal(grain) // strings, booleans and nulls always encode
		whole, err := json.Marshal(row)
		if err != nil {
			return nil, tripleWhaleUnread(what, "a row")
		}
		rows = append(rows, stored{key: string(key), sort: string(whole), row: row})
	}
	// Triple Whale names no touch, so touches alike in all it says of them
	// are numbered. Such a window holds each day whole, and sorting by the
	// row makes a replay number them the same.
	slices.SortStableFunc(rows, func(a, b stored) int { return strings.Compare(a.sort, b.sort) })
	seen, out := map[string]int{}, make([]map[string]any, len(rows))
	for i, s := range rows {
		if r.model != "" {
			s.row["touch_key"] = fmt.Sprintf("%s:%d", s.key, seen[s.key])
		} else if seen[s.key] > 0 {
			return nil, tripleWhaleColumnsError{tripleWhaleUnread(what, "the same report key twice")}
		}
		seen[s.key]++
		out[i] = s.row
	}
	return out, nil
}

func tripleWhaleDay(v any, first, last string) (string, bool) {
	day, ok := v.(string)
	_, err := time.Parse(time.DateOnly, day)
	return day, ok && err == nil && day >= first && day <= last
}

// tripleWhaleID is an ID or a name as text, "" for none.
func tripleWhaleID(v any) string {
	switch id := v.(type) {
	case string:
		return id
	case json.Number:
		return id.String()
	}
	return ""
}

// tripleWhaleNumber reads a number, or its text: ClickHouse writes 64-bit
// integers and decimals as either.
func tripleWhaleNumber(v any) (json.Number, bool) {
	text := strings.TrimSpace(tripleWhaleID(v))
	if text == "" || text[0] != '-' && (text[0] < '0' || text[0] > '9') || !json.Valid([]byte(text)) {
		return "0", false
	}
	return json.Number(text), true
}

// query runs sql over the days first to last (inclusive) for the report
// what names. One that times out is sent once more, so that a slow query
// doesn't cost a sync the windows it has read; not where a person waits
// (Interactive). Its refusals never carry what Triple Whale answered.
func (c *tripleWhaleClient) query(ctx context.Context, what, first, last, sql string) ([]map[string]any, error) {
	body, err := json.Marshal(map[string]any{"shopId": c.s.ShopID, "currency": c.s.Currency, "query": sql,
		"period": map[string]string{"startDate": first, "endDate": last}})
	if err != nil {
		return nil, err
	}
	client := c.http
	_, waiting := ctx.Value(interactiveKey{}).(time.Time)
	if waiting {
		short := *client
		short.Timeout = tripleWhaleInteractiveTimeout
		client = &short
	}
	// The pacer gives up before the deadline does: Triple Whale was never asked.
	var unpaced error
	build := func() (*http.Request, error) {
		if unpaced = c.pacer.Wait(ctx); unpaced != nil {
			return nil, unpaced
		}
		req, err := http.NewRequest(http.MethodPost, c.base+tripleWhalePath, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", c.key)
		readOnly(req)
		return req, nil
	}
	status, header, raw, err := fetchWithHeader(ctx, client, build)
	var timeout net.Error
	if !waiting && ctx.Err() == nil && unpaced == nil && errors.As(err, &timeout) && timeout.Timeout() {
		select {
		case <-ctx.Done():
		case <-time.After(retryBackoff(0, "")):
			status, header, raw, err = fetchWithHeader(ctx, client, build)
		}
	}
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case unpaced != nil:
		return nil, refused(unpaced, "Helix ran out of time to read Triple Whale's %s; Helix will retry", what)
	case err != nil:
		return nil, refused(err, "Helix could not read Triple Whale's %s; Helix will retry", what)
	case status == http.StatusUnauthorized:
		return nil, rejectedCredential("Triple Whale", nil, "Triple Whale rejected the API key; check that it hasn't expired "+
			"(keys last 90 days unless made otherwise) or been revoked under Data › APIs, and enter a current one")
	case status == http.StatusForbidden:
		return nil, refused(nil, "Triple Whale refused the shop ID %q; copy it from Triple Whale's address, after shop-id=, such as example.myshopify.com", c.s.ShopID)
	case status == http.StatusTooManyRequests:
		limit := cmp.Or(rateLimitOf(header), error(&RateLimitError{Until: time.Now().Add(time.Minute)}))
		return nil, refused(limit, "Triple Whale is limiting this account's requests; Helix will retry when the limit lifts")
	case status >= http.StatusInternalServerError:
		return nil, refused(nil, "Triple Whale failed its %s (HTTP %d); check that the shop ID %q is a store this API key's account has connected, else Helix will retry",
			what, status, c.s.ShopID)
	case status != http.StatusOK:
		why := fmt.Sprintf("HTTP %d", status)
		var reply struct {
			Message string `json:"message"`
		}
		// Vendor text can echo SQL, shop identifiers or credentials.
		if json.Unmarshal(raw, &reply) == nil {
			if code := tripleWhaleVendorCode.FindStringSubmatch(reply.Message); code != nil {
				why += ", code " + code[1]
			} else if strings.Contains(reply.Message, "Code: 47.") {
				why += ", code 47"
			} else if status == http.StatusBadRequest && tripleWhaleMissingFields.MatchString(reply.Message) {
				why += ", " + reply.Message
			}
		}
		err := refused(nil, "Triple Whale refused Helix's query for its %s (%s)", what, why)
		if status == http.StatusBadRequest {
			err = tripleWhaleColumnsError{err}
		}
		return nil, err
	}
	part := bytes.TrimSpace(raw)
	if len(part) > 0 && part[0] == '{' {
		var reply struct {
			Success bool            `json:"success"`
			Data    json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(part, &reply); err != nil {
			return nil, tripleWhaleUnread(what, "an answer")
		}
		if !reply.Success {
			return nil, refused(nil, "Triple Whale did not run its %s; Helix will retry", what)
		}
		part = bytes.TrimSpace(reply.Data)
	}
	var rows []map[string]any
	d := json.NewDecoder(bytes.NewReader(part))
	d.UseNumber()
	if len(part) == 0 || part[0] != '[' || !json.Valid(part) || d.Decode(&rows) != nil ||
		slices.ContainsFunc(rows, func(row map[string]any) bool { return row == nil }) {
		return nil, tripleWhaleUnread(what, "an answer")
	}
	return rows, nil
}
