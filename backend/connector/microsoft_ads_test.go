package connector

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMicrosoftAdsCampaignDaily(t *testing.T) {
	day := time.Now().UTC().AddDate(0, 0, -2).Format(time.DateOnly)
	for _, scenario := range []string{"renew_poll", "empty", "wrong_account", "duplicate", "refused", "private_download", "largest_day"} {
		t.Run(scenario, func(t *testing.T) {
			var tokens, submits, polls, files int
			var srv *httptest.Server
			srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/common/oauth2/v2.0/token":
					tokens++
					wantRefresh := "synthetic-refresh"
					if tokens > 1 {
						wantRefresh = "rotated-refresh"
					}
					if r.FormValue("grant_type") != "refresh_token" || r.FormValue("refresh_token") != wantRefresh || r.FormValue("client_secret") != "synthetic-secret" {
						t.Error("not a delegated refresh exchange")
					}
					fmt.Fprintf(w, `{"access_token":"synthetic-%d","refresh_token":"rotated-refresh","token_type":"Bearer","expires_in":3600}`, tokens)
				case "/Reporting/v13/GenerateReport/Submit", "/Reporting/v13/GenerateReport/Poll":
					if r.Method != http.MethodPost || r.Header.Get("CustomerId") != "101" ||
						r.Header.Get("CustomerAccountId") != "202" || r.Header.Get("DeveloperToken") != "synthetic-dev-token" ||
						r.Header.Get("Authorization") != fmt.Sprintf("Bearer synthetic-%d", tokens) {
						t.Error("missing report authorization or account scope")
					}
					if strings.HasSuffix(r.URL.Path, "/Submit") {
						submits++
						var body struct {
							ReportRequest struct {
								Type, Aggregation      string
								ReturnOnlyCompleteData bool
								Scope                  struct{ AccountIds []string }
								Time                   struct{ CustomDateRangeStart, CustomDateRangeEnd map[string]int }
							}
						}
						if json.NewDecoder(r.Body).Decode(&body) != nil {
							t.Error("invalid submit JSON")
						}
						report := body.ReportRequest
						y, m, d := time.Now().UTC().AddDate(0, 0, -2).Date()
						dates := fmt.Sprint(map[string]int{"Year": y, "Month": int(m), "Day": d})
						if report.Type != "CampaignPerformanceReportRequest" || report.Aggregation != "Daily" ||
							!report.ReturnOnlyCompleteData || fmt.Sprint(report.Scope.AccountIds) != "[202]" ||
							fmt.Sprint(report.Time.CustomDateRangeStart) != dates || fmt.Sprint(report.Time.CustomDateRangeEnd) != dates {
							t.Errorf("unexpected report request: %#v", report)
						}
						if scenario == "refused" {
							http.Error(w, "permission denied", http.StatusForbidden)
							return
						}
						fmt.Fprint(w, `{"ReportRequestId":"job-1"}`)
						return
					}
					polls++
					var body struct{ ReportRequestId string }
					if json.NewDecoder(r.Body).Decode(&body) != nil || body.ReportRequestId != "job-1" {
						t.Error("poll did not reference the submitted report")
					}
					switch {
					case scenario == "renew_poll" && polls == 1:
						w.WriteHeader(http.StatusUnauthorized)
					case scenario == "renew_poll" && polls == 2:
						fmt.Fprint(w, `{"ReportRequestStatus":{"Status":"Pending"}}`)
					case scenario == "empty":
						fmt.Fprint(w, `{"ReportRequestStatus":{"Status":"Success","ReportDownloadUrl":null}}`)
					default:
						fmt.Fprintf(w, `{"ReportRequestStatus":{"Status":"Success","ReportDownloadUrl":%q}}`, srv.URL+"/report?sig=example")
					}
				case "/report":
					files++
					if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.Header.Get("DeveloperToken") != "" || r.Header.Get("CustomerAccountId") != "" {
						t.Error("report download used service authorization")
					}
					account := "202"
					if scenario == "wrong_account" {
						account = "303"
					}
					z := zip.NewWriter(w)
					csv, err := z.Create("campaign.csv")
					if err != nil {
						t.Error(err)
						return
					}
					fmt.Fprintln(csv, "CampaignName,CampaignId,TimePeriod,AccountId,CurrencyCode,Spend,Impressions,Clicks,ConversionsQualified")
					line := fmt.Sprintf(`"Brand, exact",400,%s,%s,EUR,001.234500,42,7,--`, day, account)
					fmt.Fprintln(csv, line)
					if scenario == "duplicate" {
						fmt.Fprintln(csv, line)
					}
					if scenario == "largest_day" {
						for id := 401; id < 10400; id++ {
							fmt.Fprintf(csv, "%s,%d,%s,%s,EUR,99999.123456,1234567,123456,123.123456\n",
								strings.Repeat("W", 128), id, day, account)
						}
					}
					if err := z.Close(); err != nil {
						t.Error(err)
					}
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			kind := &microsoftAdsKind{base: srv.URL, login: srv.URL, http: srv.Client(), files: srv.Client()}
			if scenario == "private_download" {
				kind.files = (Guard{}).HTTPClient()
			}
			src := Source{Settings: json.RawMessage(fmt.Sprintf(`{"client_id":"01234567-89ab-cdef-0123-456789abcdef","customer_id":"101","account_id":"202","history_start":%q}`, day)),
				Secret: `{"client_secret":"synthetic-secret","refresh_token":"synthetic-refresh","developer_token":"synthetic-dev-token"}`, ForSync: true}
			var err error
			src.Settings, err = kind.Prepare(src)
			if err != nil {
				t.Fatal(err)
			}
			d, err := kind.Discover(t.Context(), src)
			if err != nil || len(d.Tables) != 1 {
				t.Fatalf("discover: %+v, %v", d, err)
			}
			var sink rowSink
			table, err := kind.Sync(t.Context(), src, d.Tables[0], &sink)
			if submits != 1 {
				t.Fatalf("submits = %d, want 1", submits)
			}
			switch scenario {
			case "renew_poll":
				if err != nil || tokens != 2 || polls != 3 || files != 1 || table.Name != "campaign_daily" || sink.window != "before "+day+" date" || len(sink.rows) != 1 {
					t.Fatalf("sync: %v, %d/%d/%d calls, %+v", err, tokens, polls, files, sink)
				}
				row := sink.rows[0]
				if row["spend"] != "001.234500" || row["account_id"] != "202" || row["campaign_id"] != "400" ||
					row["date"] != day || row["clicks"] != float64(7) || row["conversions"] != nil || row["campaign_name"] != "Brand, exact" {
					t.Fatalf("unexpected row: %v", row)
				}
			case "largest_day":
				if err != nil || len(sink.rows) != 10000 {
					t.Fatalf("the largest configured campaign day: %d rows, %v", len(sink.rows), err)
				}
			case "empty":
				if err != nil || len(sink.rows) != 0 || files != 0 || !sink.unwritten {
					t.Fatalf("empty report: %v %+v", err, sink)
				}
			case "private_download":
				if err == nil || files != 0 || strings.Contains(err.Error(), "sig=") || sink.unwritten {
					t.Fatal("a private report URL was fetched, exposed, or accepted")
				}
			default:
				if err == nil || sink.unwritten {
					t.Fatalf("unsafe result accepted: %v (rows=%d, kept=%t)", err, len(sink.rows), sink.unwritten)
				}
			}
		})
	}
}
