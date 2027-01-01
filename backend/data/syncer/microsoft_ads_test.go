package syncer

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
)

// microsoftAdsFixture syncs account 202, whose one campaign spent spend by
// day. signIn answers the token exchange when it is set.
func microsoftAdsFixture(t *testing.T, spend map[string]string, signIn http.HandlerFunc) fixture {
	t.Helper()
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			if signIn != nil {
				signIn(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"access_token":"fixture-token","token_type":"Bearer","expires_in":3600}`)
		case strings.HasSuffix(r.URL.Path, "/Submit"):
			var body struct {
				ReportRequest struct {
					Time struct {
						CustomDateRangeStart, CustomDateRangeEnd struct{ Year, Month, Day int }
					}
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			from, to := body.ReportRequest.Time.CustomDateRangeStart, body.ReportRequest.Time.CustomDateRangeEnd
			fmt.Fprintf(w, `{"ReportRequestId":"%04d-%02d-%02d_%04d-%02d-%02d"}`, from.Year, from.Month, from.Day, to.Year, to.Month, to.Day)
		case strings.HasSuffix(r.URL.Path, "/Poll"):
			var body struct{ ReportRequestId string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			fmt.Fprintf(w, `{"ReportRequestStatus":{"Status":"Success","ReportDownloadUrl":%q}}`, server.URL+"/report?days="+body.ReportRequestId)
		default:
			from, to, _ := strings.Cut(r.URL.Query().Get("days"), "_")
			z := zip.NewWriter(w)
			csv, err := z.Create("campaign.csv")
			if err != nil {
				t.Error(err)
				return
			}
			fmt.Fprintln(csv, "AccountId,CampaignId,CampaignName,TimePeriod,CurrencyCode,Spend,Impressions,Clicks,ConversionsQualified,AllConversionsQualified")
			for day, spent := range spend {
				if from <= day && day <= to {
					fmt.Fprintf(csv, "202,400,Brand,%s,EUR,%s,42,7,1,2\n", day, spent)
				}
			}
			if err := z.Close(); err != nil {
				t.Error(err)
			}
		}
	}))
	t.Cleanup(server.Close)
	// The report's download is https only, through the guard's own transport.
	original := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = original })
	f := newFixture(t, "http://unused", "microsoft_ads", microsoftAdsConfig(""), plan{code: "pro"})
	conn := f.store.connectors["conn-1"]
	var err error
	if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal(
		[]byte(`{"client_secret":"fixture-secret","refresh_token":"fixture-refresh","developer_token":"fixture-developer"}`),
		connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	endpoints := connector.DefaultEndpoints()
	endpoints.MicrosoftAds, endpoints.MicrosoftLogin = server.URL, server.URL
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	return f
}

func microsoftAdsConfig(historyStart string) string {
	return fmt.Sprintf(`{"client_id":"01234567-89ab-cdef-0123-456789abcdef","customer_id":"101","account_id":"202","history_start":%q}`, historyStart)
}

// The default window moves on a day at a time: a day it left stays as it
// was last read, one inside it that Microsoft no longer reports goes, and a
// first day of history keeps nothing before it.
func TestMicrosoftAdsKeepsDaysPastItsWindow(t *testing.T) {
	day := func(ago int) string { return time.Now().UTC().AddDate(0, 0, -ago).Format(time.DateOnly) }
	aged, gone, restated := day(100), day(20), day(10)
	spend := map[string]string{aged: "1.00", gone: "2.00", restated: "3.00"}
	f := microsoftAdsFixture(t, spend, nil)
	conn := f.store.connectors["conn-1"]
	stored := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, raw := range f.snapshotRows(t, "campaign_daily") {
			var row struct{ Date, Spend string }
			if err := json.Unmarshal([]byte(raw), &row); err != nil {
				t.Fatal(err)
			}
			out[row.Date] = row.Spend
		}
		return out
	}
	conn.Config = json.RawMessage(microsoftAdsConfig(day(120)))
	f.run(t, "msads-first")
	if got := stored(); fmt.Sprint(got) != fmt.Sprint(spend) {
		t.Fatalf("first sync = %v, want %v", got, spend)
	}

	delete(spend, gone)
	spend[aged], spend[restated] = "9.00", "3.50"
	conn.Config = json.RawMessage(microsoftAdsConfig(""))
	f.run(t, "msads-default")
	if got, want := stored(), (map[string]string{aged: "1.00", restated: "3.50"}); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("default window = %v, want %v", got, want)
	}

	conn.Config = json.RawMessage(microsoftAdsConfig(day(60)))
	f.run(t, "msads-shorter")
	if got, want := stored(), (map[string]string{restated: "3.50"}); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("first day of history = %v, want %v", got, want)
	}
}

// A refresh token past its life pauses the connector, saying to enter a new
// one, and leaves the table as it was.
func TestMicrosoftAdsRefreshTokenRunsOut(t *testing.T) {
	expired := false
	f := microsoftAdsFixture(t, map[string]string{time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly): "1.00"},
		func(w http.ResponseWriter, _ *http.Request) {
			if expired {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"invalid_grant","error_description":"AADSTS700082: The refresh token has expired due to inactivity."}`)
				return
			}
			fmt.Fprint(w, `{"access_token":"fixture-token","expires_in":3600}`)
		})
	f.run(t, "msads-valid")
	before := f.snapshotRows(t, "campaign_daily")
	expired = true
	f.refuses(t, "msads-expired", "no sync has used it for about 90 days", true)
	if got := f.snapshotRows(t, "campaign_daily"); len(before) != 1 || !slices.Equal(got, before) {
		t.Fatalf("rows = %v, want %v", got, before)
	}
}

// Each sync stores the refresh token Microsoft renews and the next signs in
// with it, so a connector that syncs outlives the token a person entered.
// One entered during a sync stays, and a store that fails fails no sync.
func TestMicrosoftAdsStoresTheRenewedRefreshToken(t *testing.T) {
	day := time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly)
	var used []string
	var during func()
	f := microsoftAdsFixture(t, map[string]string{day: "1.00"}, func(w http.ResponseWriter, r *http.Request) {
		used = append(used, r.FormValue("refresh_token"))
		if during != nil {
			during()
		}
		// An access token this short is renewed before each call, so one
		// sync stores several refresh tokens in turn.
		fmt.Fprintf(w, `{"access_token":"fixture-token","refresh_token":"renewed-%d","expires_in":1}`, len(used))
	})
	conn := f.store.connectors["conn-1"]
	stored := func() map[string]string {
		t.Helper()
		plain, err := f.syncer.Keys.Open(conn.SecretCiphertext, conn.SecretKeyID, connector.SecretContext("conn-1"))
		if err != nil {
			t.Fatal(err)
		}
		var secret map[string]string
		if err := json.Unmarshal(plain, &secret); err != nil {
			t.Fatal(err)
		}
		return secret
	}
	want := func(token string) map[string]string {
		return map[string]string{"client_secret": "fixture-secret", "refresh_token": token, "developer_token": "fixture-developer"}
	}

	f.run(t, "msads-renews")
	last := fmt.Sprintf("renewed-%d", len(used))
	if got := stored(); len(used) < 2 || used[0] != "fixture-refresh" || !maps.Equal(got, want(last)) {
		t.Fatalf("signed in with %v, stored %v, want %v", used, got, want(last))
	}
	first := len(used)
	f.run(t, "msads-next")
	if used[first] != last {
		t.Fatalf("the next sync signed in with %q, want %q", used[first], last)
	}

	// A person enters new credentials while a sync runs.
	entered, keyID, err := f.syncer.Keys.Seal([]byte(`{"client_secret":"fixture-secret","refresh_token":"entered","developer_token":"fixture-developer"}`),
		connector.SecretContext("conn-1"))
	if err != nil {
		t.Fatal(err)
	}
	during = func() { conn.SecretCiphertext, conn.SecretKeyID = entered, keyID }
	f.run(t, "msads-edited")
	if got := stored(); !maps.Equal(got, want("entered")) {
		t.Fatalf("stored %v over the credentials a person entered", got)
	}

	during, f.store.renewErr = nil, errors.New("the database is away")
	f.run(t, "msads-store-fails")
	if got := stored(); !maps.Equal(got, want("entered")) {
		t.Fatalf("stored %v", got)
	}
}
