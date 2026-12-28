package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func TestTripleWhaleCampaignDaily(t *testing.T) {
	noBackoff(t)
	const day = "2026-01-02"
	restated := 0 // controls read before the day's total settles
	scenario := "ok"
	grouped := "GROUP BY event_date, channel, account_id, campaign_id"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query  string
			Period struct{ StartDate, EndDate string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil ||
			req.Period.StartDate != day || req.Period.EndDate != day ||
			!strings.Contains(req.Query, "FROM ads_table WHERE event_date BETWEEN @startDate AND @endDate") ||
			strings.Contains(req.Query, "breakdown") {
			t.Errorf("unexpected campaign query: %+v, %v", req, err)
			w.WriteHeader(400)
			return
		}
		for _, sql := range []string{"SUM(spend)", "SUM(impressions)", "SUM(clicks)", "COUNT(*) AS source_rows", "COUNT(spend)", "COUNT(impressions)", "COUNT(clicks)"} {
			if !strings.Contains(req.Query, sql) {
				t.Errorf("campaign query lacks %s", sql)
			}
		}
		isGrouped := strings.Contains(req.Query, grouped)
		switch {
		case !isGrouped && scenario == "control HTTP 400":
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"success":false,"message":"Missing fields: query, startDate, endDate"}`)
			return
		case isGrouped && scenario == "grouped HTTP 400":
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"success":false,"message":"Code: 62. vendor echo fake-key test.example"}`)
			return
		}
		if !isGrouped {
			if strings.Contains(req.Query, "GROUP BY") || strings.Contains(req.Query, "LIMIT") {
				t.Errorf("control is not ungrouped: %s", req.Query)
			}
			count, spend, impressions, clicks := 3, "42.125", 20, 0
			switch scenario {
			case "empty":
				count, spend, impressions = 0, "0", 0
			case "missing control":
				fmt.Fprint(w, `{"success":true,"data":[]}`)
				return
			case "source rows":
				count = 4
			case "spend":
				spend = "43.125000001"
			case "rounding":
				spend = "42.12500000000001"
			case "mismatch":
				spend = "43.125"
			case "restated":
				if restated++; restated < tripleWhaleReads {
					spend = "43.125"
				}
			case "large total":
				spend = "200000000"
			case "impressions":
				impressions = 21
			case "clicks":
				clicks = 1
			}
			fmt.Fprintf(w, `{"success":true,"data":[{"source_rows":%d,"spend_total":%s,"impression_total":%d,"click_total":%d,"spend_rows":%d,"impression_rows":%d,"click_rows":%d}]}`, count, spend, impressions, clicks, count, count, count)
			return
		}
		switch scenario {
		case "empty":
			fmt.Fprint(w, "[]")
		default:
			secondID, clicks, clickRows, channel, spend := "2", "0", "1", "facebook-ads", "42.125"
			switch scenario {
			case "large total":
				spend = "200000000.000002"
			case "duplicate":
				secondID = "1"
			case "new channel":
				channel = "not-yet-listed-channel"
			case "malformed channel":
				channel = "a b"
			case "missing ID":
				secondID = "null"
			case "null metric":
				clicks = "null"
			case "partial null metric":
				clickRows = "0"
			case "fractional count":
				clicks = "0.5"
			}
			fmt.Fprintf(w, `[{"day":"2026-01-02","channel":"facebook-ads","account_id":"act_42","campaign_id":1,"spend_total":%s,"impression_total":20,"click_total":0,"source_rows":2,"spend_rows":2,"impression_rows":2,"click_rows":2},
				{"day":"2026-01-02","channel":%q,"account_id":"act_42","campaign_id":%s,"spend_total":0,"impression_total":0,"click_total":%s,"source_rows":1,"spend_rows":1,"impression_rows":1,"click_rows":%s}]`, spend, channel, secondID, clicks, clickRows)
		}
	}))
	defer server.Close()
	k := tripleWhaleKind{base: server.URL, http: server.Client()}
	plain, err := k.Discover(context.Background(), Source{ForSync: true, Settings: json.RawMessage(`{}`)})
	if err != nil || len(plain.Tables) != 2 {
		t.Fatalf("campaign tables without the setting: %v, %v", plain.Tables, err)
	}
	discovery, err := k.Discover(context.Background(), Source{ForSync: true, Settings: json.RawMessage(`{"campaigns":true}`)})
	idx := slices.IndexFunc(discovery.Tables, func(t Table) bool { return t.Name == "campaign_daily" })
	if err != nil || idx < 0 {
		t.Fatalf("campaign_daily not discoverable: %v", err)
	}
	table := discovery.Tables[idx]
	if !slices.Equal(table.PrimaryKey, []string{"shop_id", "day", "channel", "account_id", "campaign_id"}) {
		t.Fatalf("wrong campaign key: %v", table.PrimaryKey)
	}
	// campaign_daily over its table limit keeps its last read, so no day is loaded.
	t.Run("over the table limit", func(t *testing.T) {
		scenario = "ok"
		src := Source{Settings: json.RawMessage(`{"shop_id":"test.example","currency":"EUR","timezone":"UTC","history_start":"2026-01-02"}`), Secret: "fake-key"}
		src.Limits.MaxRows = 1
		rows, coverage := &failedWhaleRows{}, whaleRows{}
		if err := k.read(context.Background(), src, time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), 0,
			map[string]RowWriter{table.Name: rows, "campaign_days": &coverage}); err != nil {
			t.Fatal(err)
		}
		if rows.why == nil || rows.why.Passing || len(rows.whaleRows) != 0 {
			t.Fatalf("campaign_daily: why %v, %d rows", rows.why, len(rows.whaleRows))
		}
		wantRejected(t, coverage, day)
	})
	for _, name := range []string{"ok", "rounding", "large total", "mismatch", "restated", "empty", "missing control", "source rows", "spend", "impressions", "clicks", "truncated", "duplicate", "new channel", "malformed channel", "missing ID", "null metric", "partial null metric", "fractional count", "control HTTP 400", "grouped HTTP 400"} {
		t.Run(name, func(t *testing.T) {
			scenario = name
			if name == "truncated" {
				saved := tripleWhalePage
				tripleWhalePage = 2
				defer func() { tripleWhalePage = saved }()
			}
			currency, spend := "EUR", "42.125000000"
			if name == "large total" {
				spend = "200000000.000002000"
			}
			src := Source{Settings: json.RawMessage(fmt.Sprintf(`{"shop_id":"test.example","currency":%q,"timezone":"UTC","history_start":"2026-01-02"}`, currency)), Secret: "fake-key"}
			var rows, coverage whaleRows
			err := k.read(context.Background(), src, time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), 0, map[string]RowWriter{table.Name: &rows, "campaign_days": &coverage})
			switch name {
			case "ok", "rounding", "large total", "restated", "new channel":
				if err != nil || len(rows) != 2 || rows[0]["day"] != day || rows[0]["campaign_id"] != "1" ||
					rows[1]["campaign_id"] != "2" || rows[0]["account_id"] != "42" ||
					rows[0]["currency"] != currency || rows[0]["timezone"] != "UTC" ||
					rows[0]["spend"] != json.Number(spend) || rows[0]["impressions"] != json.Number("20") ||
					rows[0]["clicks"] != json.Number("0") || rows[0]["source_rows"] != json.Number("2") ||
					rows[0]["click_rows"] != nil || len(coverage) != 1 || coverage[0]["source_rows"] != json.Number("3") || coverage[0]["status"] != "loaded" {
					t.Fatalf("campaign rows = %v, error = %v", rows, err)
				}
			case "empty":
				if err != nil || len(rows) != 0 || len(coverage) != 1 || coverage[0]["source_rows"] != json.Number("0") {
					t.Fatalf("empty rows = %v, error = %v", rows, err)
				}
			case "control HTTP 400", "grouped HTTP 400":
				want := "campaign independent totals (HTTP 400, Missing fields: query, startDate, endDate)"
				if name == "grouped HTTP 400" {
					want = "campaign grouped report (HTTP 400, code 62)"
				}
				if err == nil || !strings.HasSuffix(err.Error(), want) || len(rows)+len(coverage) != 0 {
					t.Fatalf("want safe diagnostic %q and no writes, got %v, %d facts, %d coverage rows", want, err, len(rows), len(coverage))
				}
			default:
				// A test says why, rather than failing as Foundry's own error.
				if refusal := (*RefusedError)(nil); !errors.As(err, &refusal) || len(rows)+len(coverage) != 0 {
					t.Fatalf("invalid response published rows = %v, error = %v", rows, err)
				}
			}
		})
	}
}

// A campaign report refused, broken or slow on a later day leaves spend and
// attribution to load and marks every day rejected, and so does a rate limit
// or an outage. A rejected key fails the whole sync.
func TestTripleWhaleCampaignRefusalFailsItsTablesAlone(t *testing.T) {
	// 0: the report stalls until the sync's time runs short.
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusNotImplemented, 0} {
		// 501 stands for an outage: it is the one server error not sent again.
		whole := status == http.StatusUnauthorized
		f := &fakeWhale{rows: map[string][]string{
			"":            {whaleSpend("2026-01-31", "facebook-ads", "1", "5")},
			"First Click": {whaleTouch("2026-01-31", "o1", "a", "10.00", "1")}},
			before: func(w http.ResponseWriter, r whaleRequest) bool {
				if !strings.Contains(r.Query, " FROM ads_table ") {
					return false
				}
				switch {
				case r.Period.StartDate == "2026-01-31" && status == 0:
					time.Sleep(2 * time.Second)
				case r.Period.StartDate == "2026-01-31":
					w.WriteHeader(status)
				case strings.Contains(r.Query, "GROUP BY"):
					fmt.Fprint(w, `[{"day":"2026-01-30","channel":"google-ads","account_id":"a","campaign_id":1,`+oneRow+`}]`)
				default:
					fmt.Fprint(w, `[{`+oneRow+`}]`)
				}
				return true
			}}
		var spend, attribution whaleRows
		campaigns, days := &failedWhaleRows{}, &failedWhaleRows{}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err := f.kind(t).read(ctx, whaleSource("2026-01-30"), time.Date(2026, 1, 31, 16, 0, 0, 0, time.UTC), 0,
			map[string]RowWriter{"daily_spend": &spend, "order_attribution": &attribution, "campaign_daily": campaigns, "campaign_days": days})
		if whole {
			var auth *AuthError
			if !errors.As(err, &auth) || len(spend)+len(campaigns.whaleRows)+len(days.whaleRows) != 0 {
				t.Errorf("HTTP %d: error %v, %d spend rows", status, err, len(spend))
			}
			continue
		}
		if err != nil || len(spend) != 1 || len(attribution) != 1 {
			t.Fatalf("HTTP %d: base tables: %d and %d rows, %v", status, len(spend), len(attribution), err)
		}
		if campaigns.why == nil || len(campaigns.whaleRows) != 0 {
			t.Errorf("HTTP %d: campaign_daily: why %v, %d rows", status, campaigns.why, len(campaigns.whaleRows))
		}
		wantRejected(t, days.whaleRows, "2026-01-30", "2026-01-31")
		only := &failedWhaleRows{}
		short, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		if err := f.kind(t).read(short, whaleSource("2026-01-30"), time.Date(2026, 1, 31, 16, 0, 0, 0, time.UTC), 0,
			map[string]RowWriter{"campaign_days": only}); err != nil || only.why == nil {
			t.Errorf("HTTP %d: campaign_days alone: why %v, %v", status, only.why, err)
		}
		ads := func(r whaleRequest) bool { return strings.Contains(r.Query, " FROM ads_table ") }
		if first := slices.IndexFunc(f.requests, ads); first < 0 || slices.ContainsFunc(f.requests[first:], func(r whaleRequest) bool { return !ads(r) }) {
			t.Errorf("HTTP %d: campaigns were not read last", status)
		}
	}
}

func TestTripleWhalePacerPastDeadline(t *testing.T) {
	c := &tripleWhaleClient{pacer: rate.NewLimiter(rate.Every(time.Hour), 1), http: http.DefaultClient}
	c.pacer.Allow()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err := c.query(ctx, "report", "2026-01-30", "2026-01-30", "SELECT 1")
	if msg := refusedMessage(t, err); msg != "Helix ran out of time to read Triple Whale's report; Helix will retry" {
		t.Fatalf("message = %q", msg)
	}
}

const oneRow = `"source_rows":1,"spend_total":1,"impression_total":1,"click_total":0,"spend_rows":1,"impression_rows":1,"click_rows":1`

func wantRejected(t *testing.T, rows whaleRows, days ...string) {
	t.Helper()
	var got []string
	for _, row := range rows {
		if row["status"] == "rejected" {
			got = append(got, row["day"].(string))
		}
	}
	if len(rows) != len(days) || !slices.Equal(got, days) {
		t.Errorf("campaign_days = %v, want %v rejected", rows, days)
	}
}

type failedWhaleRows struct {
	whaleRows
	why *TableLimitError
}

func (w *failedWhaleRows) FailTable(why *TableLimitError) error {
	w.why = why
	return nil
}
