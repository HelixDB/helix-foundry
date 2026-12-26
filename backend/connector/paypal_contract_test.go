package connector

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// PayPal's summary endpoints require a locale.
func TestPayPalSummariesSendLocale(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("locale") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"currencies":[],"summaries":[],"balance_summary":{},"net_activity":{}}`)
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	for _, name := range []string{paypalBalanceSummary, paypalDailySummary} {
		if _, err := k.report(t.Context(), &paypalAuth{}, name, "2026-01-01", "2026-01-31"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A start PayPal still serves is read as entered, to the hour.
func TestPayPalKeepsAServedStart(t *testing.T) {
	start := time.Now().UTC().AddDate(-3, 0, 0).Add(6 * time.Hour).Truncate(time.Second)
	got, _, err := PayPalSettings{StartDate: start.Format(time.RFC3339)}.window()
	if err != nil || !got.Equal(start) {
		t.Fatalf("start = %v, want %v, err = %v", got, start, err)
	}
}

func TestPayPalNamesAnAgedEndDate(t *testing.T) {
	old := time.Now().UTC().AddDate(-4, 0, 0).Truncate(time.Second)
	_, _, err := PayPalSettings{StartDate: old.Format(time.RFC3339), EndDate: old.AddDate(0, 1, 0).Format(time.RFC3339)}.window()
	if err == nil || !strings.Contains(err.Error(), "older than the three years") {
		t.Fatalf("err = %v", err)
	}
}

// A summary that fails for no named reason is left out alone.
func TestPayPalSummaryFailsAlone(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/oauth2/token":
			_, _ = io.WriteString(w, `{"access_token":"synthetic"}`)
		case "/v1/reporting/get-daily-summary":
			w.WriteHeader(http.StatusNotFound)
		case "/v1/reporting/get-balance-net-summary":
			_, _ = io.WriteString(w, `{"balance_summary":{},"net_activity":{}}`)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	settings, _ := json.Marshal(PayPalSettings{ClientID: "id", StartDate: time.Now().UTC().AddDate(0, -2, 0).Format(time.RFC3339)})
	d, err := k.Discover(t.Context(), Source{Settings: settings, Secret: "s"})
	if err != nil || len(d.Tables) != 1 || d.Tables[0].Name != paypalBalanceSummary || !slices.Equal(d.Passing, []string{paypalDailySummary}) {
		t.Fatalf("tables = %v, passing = %v, err = %v", d.Tables, d.Passing, err)
	}
}

// The seller dispute read is bounded to what PayPal serves, whatever the history
// start, and a stored dispute created before that cut is kept.
func TestPayPalClampsTheDisputeStart(t *testing.T) {
	cut := time.Now().UTC().AddDate(0, 0, -180)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/oauth2/token":
			_, _ = io.WriteString(w, `{"access_token":"synthetic"}`)
		case paypalDisputePath:
			calls++
			after, err := time.Parse(time.RFC3339, r.URL.Query().Get("create_time_after"))
			before, err2 := time.Parse(time.RFC3339, r.URL.Query().Get("create_time_before"))
			if err != nil || err2 != nil || after.Before(cut) || !before.After(after) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"items":[],"links":[]}`)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	start := time.Now().UTC().AddDate(-2, 0, 0)
	for _, end := range []string{"", start.AddDate(0, 1, 0).Format(time.RFC3339)} {
		settings, _ := json.Marshal(PayPalSettings{ClientID: "id", StartDate: start.Format(time.RFC3339), EndDate: end})
		d, err := k.Discover(t.Context(), Source{Settings: settings, Secret: "s"})
		if err != nil || !slices.ContainsFunc(d.Tables, func(t Table) bool { return t.Name == paypalDisputes }) {
			t.Fatalf("end %q: tables = %v, unavailable = %v, err = %v", end, d.Tables, d.Unavailable, err)
		}
	}
	sink := &rowSink{}
	if err := k.disputes(t.Context(), &paypalAuth{}, start, time.Now().UTC(), sink); err != nil {
		t.Fatal(err)
	}
	kept := fmt.Sprint("before ", time.Now().UTC().AddDate(0, 0, -179).Format(time.DateOnly), " create_time")
	if sink.window != kept {
		t.Fatalf("kept %q, want %q", sink.window, kept)
	}
	// An end date older than the cut leaves nothing PayPal serves to ask for.
	calls, sink = 0, &rowSink{}
	if err := k.disputes(t.Context(), &paypalAuth{}, start, start.AddDate(0, 1, 0), sink); err != nil || calls != 0 || sink.window != kept {
		t.Fatalf("calls = %d, kept %q, err = %v", calls, sink.window, err)
	}
}

// PayPal's money pattern allows forms that are no JSON numbers.
func TestPayPalMoneyForms(t *testing.T) {
	for in, want := range map[string]string{".25": "0.25", "-.5": "-0.5", "007.10": "7.10", "0": "0", "-12": "-12"} {
		var m paypalMoney
		if err := json.Unmarshal([]byte(`{"value":"`+in+`","currency_code":"USD"}`), &m); err != nil || !m.valid() || m.Value != want {
			t.Errorf("%q = %q, %v", in, m.Value, err)
		}
	}
	for _, in := range []string{"", ".", "1.", "1e3", "a"} {
		var m paypalMoney
		if err := json.Unmarshal([]byte(`{"value":"`+in+`","currency_code":"USD"}`), &m); err != nil || m.valid() {
			t.Errorf("%q was taken", in)
		}
	}
}

// A token that runs out mid-read is replaced once and its request sent again;
// only the app's own credentials, or a fresh token, refused is permanent.
func TestPayPalRenewsAnExpiredToken(t *testing.T) {
	for _, c := range []struct {
		name       string
		good       string // the token reads take after the first
		issued     int    // tokens PayPal issues before it refuses the app
		ok         bool
		wantTokens int
	}{
		{name: "expired", good: "token-2", issued: 2, ok: true, wantTokens: 2},
		{name: "fresh token refused", good: "none", issued: 9, wantTokens: 2},
		{name: "app revoked", good: "token-2", issued: 1, wantTokens: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			var tokens int
			var reads []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/oauth2/token" {
					if tokens++; tokens > c.issued {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					_, _ = fmt.Fprintf(w, `{"access_token":"token-%d"}`, tokens)
					return
				}
				reads = append(reads, r.URL.Query().Get("as_of_time"))
				if bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); bearer != c.good && (bearer != "token-1" || len(reads) > 1) {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = fmt.Fprintf(w, `{"as_of_time":%q,"balances":[{"currency":"USD","total_balance":{"currency_code":"USD","value":"1"}}]}`, r.URL.Query().Get("as_of_time"))
			}))
			defer server.Close()
			k := &paypalKind{base: server.URL, http: server.Client()}
			end := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
			settings, _ := json.Marshal(PayPalSettings{ClientID: "id", StartDate: end.AddDate(0, 0, -3).Format(time.RFC3339), EndDate: end.Format(time.RFC3339)})
			w := &rowSink{}
			_, err := k.Sync(t.Context(), Source{Settings: settings, Secret: "s"}, Table{Name: paypalBalances}, w)
			var auth *AuthError
			if tokens != c.wantTokens || c.ok != (err == nil) || !c.ok && !errors.As(err, &auth) {
				t.Fatalf("tokens = %d, reads = %v, err = %v", tokens, reads, err)
			}
			if c.ok && (len(w.rows) != 4 || len(reads) != 5 || reads[1] != reads[2]) {
				t.Fatalf("rows = %d, reads = %v", len(w.rows), reads)
			}
		})
	}
}
