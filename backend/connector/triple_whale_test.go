package connector

import (
	"context"
	"encoding/json"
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
	for _, scenario := range []string{"ok", "zero", "missing-control", "mismatched-control", "http", "envelope", "invalid-reply", "truncation", "over-row-cap", "over-byte-cap"} {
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
				case spend && control:
					fmt.Fprint(w, `[{"row_count":1}]`)
				case spend:
					fmt.Fprint(w, `[{"day":"2026-01-02","channel":"search","account_id":"a","amount":42.125}]`)
				case !strings.Contains(req.Query, "'First Click'") && !strings.Contains(req.Query, "'Last Click'"):
					t.Error("attribution model was not selected")
					w.WriteHeader(400)
				case control && scenario == "missing-control":
					fmt.Fprint(w, `[]`)
				case control && scenario == "mismatched-control":
					fmt.Fprint(w, `[{"row_count":2}]`)
				case control && scenario == "over-row-cap":
					fmt.Fprintf(w, `[{"row_count":%d}]`, tripleWhaleMaxRows+1)
				case control && scenario == "zero":
					fmt.Fprint(w, `[{"row_count":0}]`)
				case control:
					fmt.Fprint(w, `[{"row_count":1}]`)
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
				default:
					fmt.Fprint(w, `[{"day":"2026-01-02","order_id":"order","channel":"search","amount":9007199254740993.01}]`)
				}
			}))
			defer server.Close()
			kind := &tripleWhaleKind{base: server.URL, http: server.Client()}
			src := Source{Settings: json.RawMessage(`{"shop_id":"test.example","currency":"JPY","timezone":"Asia/Tokyo"}`), Secret: "fake-key"}
			if scenario == "ok" {
				discovery, err := kind.Discover(context.Background(), Source{ForSync: true})
				if err != nil || len(discovery.Tables) != 2 || !slices.Equal(discovery.Tables[1].PrimaryKey, []string{"shop_id", "order_id", "model"}) {
					t.Fatalf("order and model do not form the attribution key: %v, %v", discovery, err)
				}
			}
			var spend, attribution whaleRows
			err := kind.read(context.Background(), src, time.Date(2026, 1, 2, 16, 0, 0, 0, time.UTC), 1,
				map[string]RowWriter{"daily_spend": &spend, "order_attribution": &attribution})
			switch scenario {
			case "ok":
				if err != nil || len(spend) != 1 || len(attribution) != 2 || attribution[0]["model"] == attribution[1]["model"] ||
					attribution[0]["amount"] != json.Number("9007199254740993.01") || spend[0]["currency"] != "JPY" || spend[0]["timezone"] != "Asia/Tokyo" {
					t.Fatalf("spend=%v attribution=%v err=%v", spend, attribution, err)
				}
			case "zero":
				if err != nil || len(spend) != 1 || len(attribution) != 0 {
					t.Fatalf("explicit zero should succeed: %v %v %v", spend, attribution, err)
				}
			default:
				if err == nil || len(spend)+len(attribution) != 0 {
					t.Fatalf("invalid source published partial rows: %v %v %v", spend, attribution, err)
				}
			}
		})
	}
}
