package connector

import (
	"errors"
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
