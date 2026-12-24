package connector

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
		if _, err := k.report(t.Context(), "synthetic", name, "2026-01-01", "2026-01-31"); err != nil {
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
