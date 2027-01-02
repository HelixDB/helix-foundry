package connector

import (
	"archive/zip"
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

func TestMicrosoftAdsCampaignDaily(t *testing.T) {
	end := time.Now().UTC().AddDate(0, 0, -2)
	day := end.Format(time.DateOnly)
	firstOfMonth := time.Date(end.Year(), end.Month(), 1, 0, 0, 0, 0, time.UTC)
	lastOfPriorMonth := firstOfMonth.AddDate(0, 0, -1)
	for _, scenario := range []string{"renew_poll", "empty", "wrong_account", "duplicate", "refused", "private_download", "largest_day", "month_boundary", "late_error", "late_failure"} {
		t.Run(scenario, func(t *testing.T) {
			start := end
			wantSubmits := 1
			months := 1
			if scenario == "month_boundary" || scenario == "late_error" || scenario == "late_failure" {
				start, months, wantSubmits = lastOfPriorMonth, 2, 2
			}
			switch scenario {
			case "late_error": // the second month's report fails twice
				wantSubmits = 4
			case "late_failure": // and each time it is asked for
				wantSubmits = 1 + microsoftAdsSubmits
			}
			formatDate := func(d time.Time) string {
				return fmt.Sprint(map[string]int{"Year": d.Year(), "Month": int(d.Month()), "Day": d.Day()})
			}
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
					if r.FormValue("grant_type") != "refresh_token" || r.FormValue("refresh_token") != wantRefresh || r.FormValue("client_secret") != "synthetic-secret" ||
						r.FormValue("scope") != "https://ads.microsoft.com/msads.manage" {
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
								Columns                []string
								Time                   struct {
									CustomDateRangeStart, CustomDateRangeEnd map[string]int
									ReportTimeZone                           string
								}
							}
						}
						if json.NewDecoder(r.Body).Decode(&body) != nil {
							t.Error("invalid submit JSON")
						}
						report := body.ReportRequest
						wantFrom, wantTo := start, end
						if months == 2 {
							if submits == 1 {
								wantTo = lastOfPriorMonth
							} else {
								wantFrom = firstOfMonth
							}
						}
						if report.Type != "CampaignPerformanceReportRequest" || report.Aggregation != "Daily" ||
							!report.ReturnOnlyCompleteData || fmt.Sprint(report.Scope.AccountIds) != "[202]" ||
							fmt.Sprint(report.Time.CustomDateRangeStart) != formatDate(wantFrom) || fmt.Sprint(report.Time.CustomDateRangeEnd) != formatDate(wantTo) ||
							report.Time.ReportTimeZone != "PacificTimeUSCanadaTijuana" ||
							!slices.Contains(report.Columns, "ConversionsQualified") || !slices.Contains(report.Columns, "AllConversionsQualified") {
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
					case scenario == "late_failure" && submits > 1, scenario == "late_error" && (submits == 2 || submits == 3):
						fmt.Fprint(w, `{"ReportRequestStatus":{"Status":"Error"}}`)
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
					fmt.Fprintln(csv, "CampaignName,CampaignId,TimePeriod,AccountId,CurrencyCode,Spend,Impressions,Clicks,ConversionsQualified,AllConversionsQualified")
					reportDay := day
					if months == 2 && submits == 1 {
						reportDay = lastOfPriorMonth.Format(time.DateOnly)
					}
					line := fmt.Sprintf(`"Brand, exact",400,%s,%s,EUR,001.234500,42,7,--,3.125`, reportDay, account)
					fmt.Fprintln(csv, line)
					if scenario == "duplicate" {
						fmt.Fprintln(csv, line)
					}
					if scenario == "largest_day" {
						for id := 401; id < 10400; id++ {
							fmt.Fprintf(csv, "%s,%d,%s,%s,EUR,99999.123456,1234567,123456,123.123456,--\n",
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
			src := Source{Settings: json.RawMessage(fmt.Sprintf(`{"client_id":"01234567-89ab-cdef-0123-456789abcdef","customer_id":"101","account_id":"202","history_start":%q}`, start.Format(time.DateOnly))),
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
			if submits != wantSubmits {
				t.Fatalf("submits = %d, want %d", submits, wantSubmits)
			}
			switch scenario {
			case "renew_poll":
				if err != nil || tokens != 2 || polls != 3 || files != 1 || table.Name != "campaign_daily" || sink.unwritten || len(sink.rows) != 1 {
					t.Fatalf("sync: %v, %d/%d/%d calls, %+v", err, tokens, polls, files, sink)
				}
				row := sink.rows[0]
				if row["spend"] != "001.234500" || row["account_id"] != "202" || row["campaign_id"] != "400" ||
					row["date"] != day || row["clicks"] != float64(7) || row["conversions"] != nil || row["all_conversions_qualified"] != "3.125" || row["campaign_name"] != "Brand, exact" {
					t.Fatalf("unexpected row: %v", row)
				}
			case "month_boundary", "late_error":
				if err != nil || len(sink.rows) != 2 || sink.rows[0]["date"] != start.Format(time.DateOnly) ||
					sink.rows[1]["date"] != day || sink.unwritten {
					t.Fatalf("month boundary: %v %+v", err, sink)
				}
			case "late_failure":
				if len(sink.rows) != 1 || sink.unwritten || refusedMessage(t, err) != fmt.Sprintf("Microsoft Ads could not build the campaign report of %s to %s, "+
					"asked for 3 times; Helix will retry", firstOfMonth.Format(time.DateOnly), day) {
					t.Fatalf("later failure did not abort: %v %+v", err, sink)
				}
			case "largest_day":
				if err != nil || len(sink.rows) != 10000 {
					t.Fatalf("the largest configured campaign day: %d rows, %v", len(sink.rows), err)
				}
			case "empty":
				if err != nil || len(sink.rows) != 0 || files != 0 || sink.unwritten {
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

// microsoftAdsAnswers is a kind against a server that signs in and answers
// each report call as the handlers given do, and a source with the default window.
func microsoftAdsAnswers(t *testing.T, token, submit, poll http.HandlerFunc) (*microsoftAdsKind, Source) {
	t.Helper()
	if token == nil {
		token = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"access_token":"synthetic","expires_in":3600}`)
		}
	}
	if submit == nil {
		submit = func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"ReportRequestId":"job-1"}`) }
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/common/oauth2/v2.0/token", token)
	mux.HandleFunc(microsoftAdsPath+"Submit", submit)
	mux.HandleFunc(microsoftAdsPath+"Poll", poll)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &microsoftAdsKind{base: srv.URL, login: srv.URL, http: srv.Client(), files: srv.Client()}, Source{
		Settings: json.RawMessage(`{"client_id":"01234567-89ab-cdef-0123-456789abcdef","customer_id":"101","account_id":"202"}`),
		Secret:   `{"client_secret":"synthetic-secret","refresh_token":"synthetic-refresh","developer_token":"synthetic-dev-token"}`}
}

// A test proves access by the report request Microsoft accepts: it never
// waits for the report, which can take minutes, and gives up before the
// site does.
func TestMicrosoftAdsDiscover(t *testing.T) {
	poll := func(http.ResponseWriter, *http.Request) { t.Error("a test waited for its report") }
	kind, src := microsoftAdsAnswers(t, nil, nil, poll)
	d, err := kind.Discover(t.Context(), src)
	if err != nil || len(d.Tables) != 1 || d.Tables[0].Name != "campaign_daily" || d.Tables[0].Preview != nil {
		t.Fatalf("discover = %+v, %v", d, err)
	}
	if microsoftAdsTestTime >= time.Minute {
		t.Fatalf("a test may take %s, past the site's 60s", microsoftAdsTestTime)
	}

	kind, src = microsoftAdsAnswers(t, nil, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }, poll)
	var rejected *AuthError
	if _, err := kind.Discover(t.Context(), src); !errors.As(err, &rejected) {
		t.Fatalf("an account the user can't read: %v", err)
	}

	hung := make(chan struct{})
	kind, src = microsoftAdsAnswers(t, nil, func(http.ResponseWriter, *http.Request) { <-hung }, poll)
	t.Cleanup(func() { close(hung) })
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := kind.Discover(ctx, src); !strings.Contains(refusedMessage(t, err), "took too long") {
		t.Fatalf("a hung service: %v", err)
	}
}

func TestMicrosoftAdsRateLimits(t *testing.T) {
	for _, limited := range []string{"token", "submit", "poll"} {
		for retryAfter, want := range map[string]time.Duration{"3600": time.Hour, "": time.Minute} {
			t.Run(limited+" "+retryAfter, func(t *testing.T) {
				calls := 0
				answers := map[string]http.HandlerFunc{limited: func(w http.ResponseWriter, _ *http.Request) {
					calls++
					if retryAfter != "" {
						w.Header().Set("Retry-After", retryAfter)
					}
					w.WriteHeader(http.StatusTooManyRequests)
				}}
				if limited != "poll" {
					answers["poll"] = http.NotFound
				}
				kind, src := microsoftAdsAnswers(t, answers["token"], answers["submit"], answers["poll"])
				var sink rowSink
				_, err := kind.Sync(Interactive(t.Context()), src, microsoftAdsTable(), &sink)
				liftsIn(t, err, want)
				if calls != 1 {
					t.Fatalf("%d calls, want the limit handed back at once", calls)
				}
			})
		}
	}
}

func TestMicrosoftAdsSignInRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		status   int
		body     string
		want     string
		rejected bool
	}{
		"a refresh token past its life": {http.StatusBadRequest, `{"error":"invalid_grant","error_description":"AADSTS700082"}`,
			"get a new refresh token", true},
		"an expired client secret": {http.StatusUnauthorized, `{"error":"invalid_client","error_description":"AADSTS7000222"}`,
			"application ID and client secret", true},
		"an app that is gone": {http.StatusBadRequest, `{"error":"unauthorized_client","error_description":"AADSTS700016"}`,
			"application ID and client secret", true},
		"anything else": {http.StatusBadRequest, `{"error":"interaction_required"}`, "(interaction_required)", false},
		"no JSON":       {http.StatusNotImplemented, `<html>`, "(HTTP 501)", false},
	} {
		t.Run(name, func(t *testing.T) {
			kind, src := microsoftAdsAnswers(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
			}, nil, http.NotFound)
			_, err := kind.Discover(t.Context(), src)
			var rejected *AuthError
			if got := refusedMessage(t, err); !strings.Contains(got, c.want) || errors.As(err, &rejected) != c.rejected {
				t.Fatalf("err = %q, rejected %t; want %q, %t", got, !c.rejected, c.want, c.rejected)
			}
		})
	}
}

func TestMicrosoftAdsMinInterval(t *testing.T) {
	if got := (&microsoftAdsKind{}).MinInterval(Source{}); got != 24*time.Hour {
		t.Fatalf("MinInterval = %s", got)
	}
}

// Stored days stand only before what a sync could read: the default window's
// first day, or the first Microsoft's 36 months still hold.
func TestMicrosoftAdsKeepsEarlierDays(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	for name, c := range map[string]struct {
		start string
		kept  time.Time
	}{
		"the default window":            {"", today.AddDate(0, 0, -91)},
		"a first day Microsoft serves":  {today.AddDate(0, 0, -30).Format(time.DateOnly), time.Time{}},
		"a first day before its months": {"2015-01-01", today.AddDate(-3, 0, 1)},
	} {
		t.Run(name, func(t *testing.T) {
			var first string
			kind, src := microsoftAdsAnswers(t, nil, func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					ReportRequest struct {
						Time struct {
							CustomDateRangeStart struct{ Year, Month, Day int }
						}
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if at := body.ReportRequest.Time.CustomDateRangeStart; first == "" {
					first = fmt.Sprintf("%04d-%02d-%02d", at.Year, at.Month, at.Day)
				}
				fmt.Fprint(w, `{"ReportRequestId":"job-1"}`)
			}, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `{"ReportRequestStatus":{"Status":"Success"}}`)
			})
			src.Settings = json.RawMessage(fmt.Sprintf(`{"client_id":"01234567-89ab-cdef-0123-456789abcdef","customer_id":"101","account_id":"202","history_start":%q}`, c.start))
			var sink rowSink
			if _, err := kind.Sync(t.Context(), src, microsoftAdsTable(), &sink); err != nil {
				t.Fatal(err)
			}
			want, read := "", c.start
			if !c.kept.IsZero() {
				read = c.kept.Format(time.DateOnly)
				want = "before " + read + " date"
			}
			if sink.window != want || sink.unwritten != (want != "") || first != read {
				t.Fatalf("kept %q (%t) and read from %s, want %q and %s", sink.window, sink.unwritten, first, want, read)
			}
		})
	}
}

// Microsoft's own error codes say what to do, whatever the status: only a
// refusal of the sign-in or the developer token is the credential's.
func TestMicrosoftAdsFaults(t *testing.T) {
	operation := func(code int, name, message, details string) string {
		b, _ := json.Marshal(map[string]any{"TrackingId": "t", "Type": "ApiFaultDetail", "BatchErrors": []any{},
			"OperationErrors": []any{map[string]any{"Code": code, "ErrorCode": name, "Message": message, "Details": details}}})
		return string(b)
	}
	sign := func(code int, name, message string) string {
		return fmt.Sprintf(`{"TrackingId":"t","Type":"AdApiFaultDetail","Errors":[{"Code":%d,"Detail":null,"ErrorCode":%q,"Message":%q}]}`, code, name, message)
	}
	for name, c := range map[string]struct {
		status   int
		body     string
		want     string
		rejected bool
	}{
		"a wrong developer token": {http.StatusUnauthorized, sign(105, "InvalidCredentials", "Authentication failed."),
			"Microsoft Ads doesn't accept this sign-in or developer token (error 105); check that the developer token is approved for production", true},
		"a user of another kind of account": {http.StatusBadRequest, sign(123, "WorkIdentityNotAvailable", "You must use a personal Microsoft account"),
			"Microsoft Ads doesn't accept this user's sign-in: You must use a personal Microsoft account (error 123 WorkIdentityNotAvailable)", true},
		"an account the user can't read": {http.StatusForbidden, operation(106, "UserIsNotAuthorized", "The user is not authorized", ""),
			"the user who signed in can't read Microsoft Ads account 202 of customer 101 (error 106); check that the two IDs aren't swapped", false},
		"days not counted yet": {http.StatusInternalServerError, operation(2004, "ReportingServiceNoCompleteDataAvaliable", "no data", ""),
			"Microsoft Ads hasn't finished counting the days asked for yet (error 2004); Helix will retry", false},
		"an item of the request": {http.StatusBadRequest, `{"OperationErrors":[],"BatchErrors":[{"Code":2018,"Index":0,"ErrorCode":"ReportingServiceInvalidAccountIdInCampaignReportScope",` +
			`"Message":"The account is not valid.","Details":"Account\n 202"}]}`,
			"Microsoft Ads refused report Submit: The account is not valid. Account 202 (error 2018 ReportingServiceInvalidAccountIdInCampaignReportScope)", false},
		"a long reason":    {http.StatusBadRequest, operation(2011, "X", strings.Repeat("é", 400), ""), strings.Repeat("é", 300) + "… (error 2011 X)", false},
		"no reason":        {http.StatusBadRequest, `<html>`, "Microsoft Ads report Submit failed (HTTP 400)", false},
		"a bare HTTP 401":  {http.StatusUnauthorized, ``, "Microsoft Ads refused report Submit (HTTP 401)", true},
		"an empty fault":   {http.StatusBadRequest, `{"OperationErrors":null,"BatchErrors":null}`, "Microsoft Ads report Submit failed (HTTP 400)", false},
		"a gateway's page": {http.StatusBadGateway, `{"Errors":"down"}`, "Microsoft Ads report Submit failed (HTTP 502)", false},
	} {
		t.Run(name, func(t *testing.T) {
			kind, src := microsoftAdsAnswers(t, nil, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
			}, http.NotFound)
			_, err := kind.Discover(t.Context(), src)
			var rejected *AuthError
			if got := refusedMessage(t, err); !strings.Contains(got, c.want) || errors.As(err, &rejected) != c.rejected {
				t.Fatalf("err = %q, rejected %t; want %q, %t", got, !c.rejected, c.want, c.rejected)
			}
		})
	}
	for _, limit := range []string{operation(117, "CallRateExceeded", "slow down", ""), operation(207, "ConcurrentRequestOverLimit", "wait", "")} {
		kind, src := microsoftAdsAnswers(t, nil, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, limit)
		}, http.NotFound)
		_, err := kind.Discover(t.Context(), src)
		liftsIn(t, err, time.Minute)
	}
	t.Run("a token that ran out is renewed once", func(t *testing.T) {
		for refusals, want := range map[int]bool{1: false, 2: true} {
			submits, tokens := 0, 0
			kind, src := microsoftAdsAnswers(t, func(w http.ResponseWriter, _ *http.Request) {
				tokens++
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"access_token":"synthetic","expires_in":3600}`)
			}, func(w http.ResponseWriter, _ *http.Request) {
				if submits++; submits <= refusals {
					w.WriteHeader(http.StatusUnauthorized)
					fmt.Fprint(w, sign(109, "AuthenticationTokenExpired", "Authentication token expired."))
					return
				}
				fmt.Fprint(w, `{"ReportRequestId":"job-1"}`)
			}, http.NotFound)
			_, err := kind.Discover(t.Context(), src)
			var rejected *AuthError
			if (err != nil) != want || errors.As(err, &rejected) != want || submits != 2 || tokens != 2 {
				t.Fatalf("%d refusals: %v after %d submits, %d tokens", refusals, err, submits, tokens)
			}
		}
	})
	t.Run("a status it doesn't know isn't asked for again", func(t *testing.T) {
		submits := 0
		kind, src := microsoftAdsAnswers(t, nil, func(w http.ResponseWriter, _ *http.Request) {
			submits++
			fmt.Fprint(w, `{"ReportRequestId":"job-1"}`)
		}, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"ReportRequestStatus":{"Status":"Cancelled"}}`)
		})
		_, err := kind.Sync(t.Context(), src, microsoftAdsTable(), &rowSink{})
		if refusedMessage(t, err) != `Microsoft Ads answered a report status Helix doesn't know ("Cancelled")` || submits != 1 {
			t.Fatalf("err %v after %d submits", err, submits)
		}
	})
}
