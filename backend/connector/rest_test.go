package connector

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRESTRejectsPrivateOrigin(t *testing.T) {
	// Even a local catalog with private database access enabled must not
	// grant that exception to the generic HTTP connector.
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "rest")
	src := Source{
		Settings: json.RawMessage(`{"url":"https://127.0.0.1","auth":"bearer","root":{"name":"tickets","path":"/tickets","rows":"","key":["id"]}}`),
		Secret:   "synthetic-read-key",
	}
	if _, err := kind.Discover(t.Context(), src); err == nil || !strings.Contains(err.Error(), "not public") {
		t.Fatalf("private REST destination: %v", err)
	}
}

func TestRESTBasicAndRateLimit(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/tickets" {
					t.Error("REST client followed a redirect")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if name, password, ok := r.BasicAuth(); !ok || name != "reader" || password != "synthetic:pass" {
					t.Error("expected HTTP basic authentication")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch status {
				case http.StatusTemporaryRedirect:
					w.Header().Set("Location", "/elsewhere")
				case http.StatusTooManyRequests:
					w.Header().Set("Retry-After", "180")
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "[]")
			}))
			defer server.Close()
			client := server.Client()
			client.CheckRedirect = noRedirects
			kind := &restKind{http: client}
			src := Source{
				Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"basic","root":{"name":"tickets","path":"/tickets","rows":"","key":["id"]}}`),
				Secret:   "reader:synthetic:pass",
			}
			var err error
			src.Settings, err = kind.Prepare(src)
			if err != nil {
				t.Fatal(err)
			}
			d, err := kind.Discover(context.Background(), src)
			switch status {
			case http.StatusOK:
				if err != nil || len(d.Tables) != 1 {
					t.Fatalf("empty rows must still discover the table: %v, %v", d.Tables, err)
				}
			case http.StatusUnauthorized:
				var auth *AuthError
				if !errors.As(err, &auth) {
					t.Fatalf("auth failure: %v", err)
				}
			case http.StatusTooManyRequests:
				var limit *RateLimitError
				if !errors.As(err, &limit) {
					t.Fatalf("rate limit: %v", err)
				}
			case http.StatusTemporaryRedirect:
				if err == nil || !strings.Contains(err.Error(), "HTTP 307") {
					t.Fatalf("redirect: %v", err)
				}
			}
		})
	}
}
