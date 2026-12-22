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
)

type whaleRows []map[string]any

func (w *whaleRows) Write(row map[string]any) error {
	*w = append(*w, row)
	return nil
}
func (w *whaleRows) WriteJSON([]byte) error { panic("expected typed rows") }

func TestTripleWhaleCheckedReports(t *testing.T) {
	for _, scenario := range []string{"ok", "zero", "missing-control", "mismatched-control", "http", "http-vendor-code", "http-unrecognized-code", "envelope", "invalid-reply", "truncation", "over-row-cap", "over-byte-cap"} {
		t.Run(scenario, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					ShopID, Currency, Query string
					Period                  struct{ StartDate, EndDate string }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.Method != "POST" ||
					r.URL.Path != "/api/v2/orcabase/api/sql" || r.Header.Get("x-api-key") != "fake-key" ||
					req.ShopID != "test.example" || req.Currency != "JPY" || req.Period.StartDate != "2026-01-02" || req.Period.EndDate != "2026-01-02" {
					t.Errorf("unexpected request: %s %s %+v, %v", r.Method, r.URL.Path, req, err)
				}
				control := strings.Contains(req.Query, "row_count")
				spend := strings.Contains(req.Query, "pixel_joined_tvf")
				switch {
				case spend && (strings.Contains(req.Query, "use_click_date") || scenario == "http-vendor-code"):
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprint(w, `{"success":false,"message":"Code: 47. Unknown identifier; shop=test.example key=fake-key"}`)
				case spend && scenario == "http-unrecognized-code":
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprint(w, `{"success":false,"message":"Code: 123456. shop=test.example key=fake-key"}`)
				case spend && control:
					fmt.Fprint(w, `{"success":true,"data":[{"day":"2026-01-02","row_count":1}]}`)
				case spend:
					fmt.Fprint(w, `[{"day":"2026-01-02","channel":"search","account_id":"a","amount":42.125}]`)
				case !strings.Contains(req.Query, "'First Click'") && !strings.Contains(req.Query, "'Last Click'") && !strings.Contains(req.Query, "'Triple Attribution'") && !strings.Contains(req.Query, "'Linear All'"):
					t.Error("attribution model was not selected")
					w.WriteHeader(400)
				case control && scenario == "missing-control":
					fmt.Fprint(w, `[]`)
				case control && scenario == "mismatched-control":
					fmt.Fprint(w, `[{"day":"2026-01-02","row_count":2}]`)
				case control && scenario == "over-row-cap":
					fmt.Fprintf(w, `[{"day":"2026-01-02","row_count":%d}]`, tripleWhaleMaxRows+1)
				case control && scenario == "zero":
					fmt.Fprint(w, `[{"day":"2026-01-02","row_count":0}]`)
				case control && scenario == "ok" && strings.Contains(req.Query, "Linear All"):
					fmt.Fprint(w, `[{"day":"2026-01-02","row_count":2}]`)
				case control:
					fmt.Fprint(w, `[{"day":"2026-01-02","row_count":1}]`)
				case scenario == "http":
					w.WriteHeader(http.StatusNotImplemented)
				case scenario == "envelope":
					fmt.Fprint(w, `{"success":true,"data":[]}`)
				case scenario == "invalid-reply":
					fmt.Fprint(w, `null`)
				case scenario == "truncation":
					fmt.Fprint(w, `[{"order_id":"order"`)
				case scenario == "over-byte-cap":
					fmt.Fprint(w, "[]"+strings.Repeat(" ", tripleWhaleMaxReply))
				case scenario == "zero":
					fmt.Fprint(w, `[]`)
				case scenario == "ok" && strings.Contains(req.Query, "Linear All"):
					fmt.Fprint(w, `[{"day":"2026-01-02","order_id":"order","channel":"search","weight":0.5,"order_revenue":10,"attributed_revenue":5,"campaign_name":"first","order_currency":"JPY"},{"day":"2026-01-02","order_id":"order","channel":"search","weight":0.5,"order_revenue":10,"attributed_revenue":5,"campaign_name":"second","order_currency":"JPY"}]`)
				default:
					fmt.Fprint(w, `[{"day":"2026-01-02","order_id":"order","channel":"search","weight":1,"order_revenue":9007199254740993.01,"attributed_revenue":9007199254740993.01,"order_currency":"JPY"}]`)
				}
			}))
			defer server.Close()
			kind := &tripleWhaleKind{base: server.URL, http: server.Client()}
			src := Source{Settings: json.RawMessage(`{"shop_id":"test.example","currency":"JPY","timezone":"Asia/Tokyo"}`), Secret: "fake-key"}
			if scenario == "ok" {
				discovery, err := kind.Discover(context.Background(), Source{ForSync: true})
				if err != nil || len(discovery.Tables) != 2 || !slices.Equal(discovery.Tables[1].PrimaryKey, []string{"shop_id", "day", "order_id", "model", "touch_key"}) {
					t.Fatalf("order and model do not form the attribution key: %v, %v", discovery, err)
				}
			}
			var spend, attribution whaleRows
			err := kind.read(context.Background(), src, time.Date(2026, 1, 2, 16, 0, 0, 0, time.UTC), 1,
				map[string]RowWriter{"daily_spend": &spend, "order_attribution": &attribution})
			switch scenario {
			case "ok":
				if err != nil || len(spend) != 1 || len(attribution) != 5 || attribution[0]["model"] == attribution[1]["model"] ||
					attribution[0]["order_revenue"] != json.Number("9007199254740993.01") || spend[0]["currency"] != "JPY" || spend[0]["timezone"] != "Asia/Tokyo" {
					t.Fatalf("spend=%v attribution=%v err=%v", spend, attribution, err)
				}
				if attribution[3]["touch_key"] == attribution[4]["touch_key"] ||
					attribution[3]["weight"] != json.Number("0.5") || attribution[4]["weight"] != json.Number("0.5") {
					t.Fatalf("missing source IDs coalesced distinct touches: %v", attribution[3:])
				}
			case "zero":
				if err != nil || len(spend) != 1 || len(attribution) != 0 {
					t.Fatalf("explicit zero should succeed: %v %v %v", spend, attribution, err)
				}
			default:
				if err == nil || len(spend)+len(attribution) != 0 {
					t.Fatalf("invalid source published partial rows: %v %v %v", spend, attribution, err)
				}
				if scenario == "http-vendor-code" || scenario == "http-unrecognized-code" {
					want := "Triple Whale daily_spend 2026-01-02: report read returned HTTP 400"
					if scenario == "http-vendor-code" {
						want += " (vendor code 47)"
					}
					if err.Error() != want {
						t.Fatalf("unexpected report error: %v, want %q", err, want)
					}
				}
			}
		})
	}
}

func TestTripleWhaleFullHistoryBudget(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query  string
			Period struct{ StartDate, EndDate string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		requests++
		day := req.Period.StartDate
		if !strings.HasSuffix(day, "-01") || day[:7] != req.Period.EndDate[:7] {
			t.Errorf("not a calendar-month window: %+v", req.Period)
		}
		switch {
		case strings.Contains(req.Query, "row_count"):
			fmt.Fprintf(w, `[{"day":%q,"row_count":1}]`, day)
		case strings.Contains(req.Query, "pixel_joined_tvf"):
			fmt.Fprintf(w, `[{"day":%q,"channel":"synthetic-platform","account_id":"synthetic-account-00001234","amount":42.125}]`, day)
		default:
			fmt.Fprintf(w, `[{"day":%q,"channel":"synthetic-platform","order_id":"synthetic-order-00001234","campaign_id":"synthetic-campaign-00001234","adset_id":"synthetic-adset-00001234","ad_id":"synthetic-ad-00001234","campaign_name":"Example campaign name","adset_name":"Example ad set name","ad_name":"Example ad name","click_ts":"2025-01-01T00:00:00Z","is_new_customer":true,"order_currency":"JPY","weight":0.5,"order_revenue":10,"attributed_revenue":5}]`, day)
		}
	}))
	defer server.Close()
	k := tripleWhaleKind{base: server.URL, http: server.Client()}
	src := Source{Settings: json.RawMessage(`{"shop_id":"test.example","currency":"JPY","timezone":"UTC","history_start":"2024-01-01"}`), Secret: "fake-key"}
	var spend, attribution whaleRows
	start := time.Now()
	err := k.read(context.Background(), src, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 0,
		map[string]RowWriter{"daily_spend": &spend, "order_attribution": &attribution})
	if err != nil || len(spend) != 24 || len(attribution) != 96 || requests != 240 {
		t.Fatalf("unexpected full history: %d requests, %d spend and %d attribution rows: %v", requests, len(spend), len(attribution), err)
	}
	for name, rows := range map[string]whaleRows{"spend": spend, "attribution": attribution} {
		maxBytes := 0
		for _, row := range rows {
			b, _ := json.Marshal(row)
			maxBytes = max(maxBytes, len(b)+1) // NDJSON newline.
		}
		t.Logf("%s: %d requests total; %s elapsed; %d synthetic rows, max %d bytes/row", name, requests, time.Since(start), len(rows), maxBytes)
	}
}

func TestTripleWhaleSplitAndRetry(t *testing.T) {
	for _, capKind := range []string{"row", "byte"} {
		t.Run(capKind, func(t *testing.T) {
			failDay := true
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Query  string
					Period struct{ StartDate, EndDate string }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				control := strings.Contains(req.Query, "row_count")
				first, last := req.Period.StartDate, req.Period.EndDate
				switch {
				case first != last && control && capKind == "row":
					fmt.Fprintf(w, `[{"day":%q,"row_count":%d}]`, first, tripleWhaleMaxRows+1)
				case first != last && control:
					fmt.Fprintf(w, `[{"day":%q,"row_count":1},{"day":%q,"row_count":1}]`, first, last)
				case first != last:
					fmt.Fprint(w, strings.Repeat(" ", tripleWhaleMaxReply))
				case first == "2026-01-02" && failDay && capKind == "row" && control:
					fmt.Fprintf(w, `[{"day":%q,"row_count":%d}]`, first, tripleWhaleMaxRows+1)
				case first == "2026-01-02" && failDay && capKind == "byte" && !control:
					fmt.Fprint(w, strings.Repeat(" ", tripleWhaleMaxReply))
				case control:
					fmt.Fprintf(w, `[{"day":%q,"row_count":1}]`, first)
				default:
					fmt.Fprintf(w, `[{"day":%q,"channel":"search","account_id":"a","amount":1}]`, first)
				}
			}))
			defer server.Close()
			k := tripleWhaleKind{base: server.URL, http: server.Client()}
			src := Source{Settings: json.RawMessage(`{"shop_id":"test.example","currency":"JPY","timezone":"UTC","history_start":"2026-01-01"}`), Secret: "fake-key"}
			var rows whaleRows
			read := func() error {
				return k.read(context.Background(), src, time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), 0, map[string]RowWriter{"daily_spend": &rows})
			}
			if err := read(); !errors.Is(err, errTripleWhaleCap) || len(rows) != 0 {
				t.Fatalf("single-day cap published partial results: %v %v", rows, err)
			}
			failDay = false
			if err := read(); err != nil || len(rows) != 2 || rows[0]["day"] == rows[1]["day"] {
				t.Fatalf("retry missing a day: %v %v", rows, err)
			}
		})
	}
}
