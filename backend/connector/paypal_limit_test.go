package connector

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A long Retry-After reaches the worker, from the token and from a read.
func TestPayPalKeepsRetryAfter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	_, tokenErr := k.token(t.Context(), PayPalSettings{ClientID: "synthetic"}, "synthetic")
	_, pageErr := k.page(t.Context(), PayPalSettings{}, "synthetic", 1, 1)
	for _, err := range []error{tokenErr, pageErr} {
		var limit *RateLimitError
		if !errors.As(err, &limit) || time.Until(limit.Until) < 59*time.Minute {
			t.Fatalf("err = %v", err)
		}
	}
}

// A window over the row limit is halved until each part fits.
func TestPayPalHalvesAFullWindow(t *testing.T) {
	var reads int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		from, _ := time.Parse(time.RFC3339, r.URL.Query().Get("start_date"))
		to, _ := time.Parse(time.RFC3339, r.URL.Query().Get("end_date"))
		if to.Sub(from) > 10*24*time.Hour {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"name":"RESULTSET_TOO_LARGE"}`)
			return
		}
		reads++
		_, _ = io.WriteString(w, `{"total_items":0,"total_pages":0,"page":1}`)
	}))
	defer server.Close()
	k := &paypalKind{base: server.URL, http: server.Client()}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := k.transactions(t.Context(), start, start.AddDate(0, 0, 31), "synthetic", nil); err != nil || reads != 4 {
		t.Fatalf("reads = %d, err = %v", reads, err)
	}
}
