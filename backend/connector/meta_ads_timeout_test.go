package connector

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// TestMetaAdsSlowPage: a page that times out once, before its headers or
// within its body, is asked for again instead of ending the read.
func TestMetaAdsSlowPage(t *testing.T) {
	for _, within := range []string{"headers", "body"} {
		t.Run(within, func(t *testing.T) {
			metaClock(t)
			var calls atomic.Int32
			done := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					if within == "body" {
						_, _ = io.WriteString(w, `{"data":`)
						w.(http.Flusher).Flush()
					}
					<-done
					return
				}
				_, _ = io.WriteString(w, `{"data":[{"id":"1"}]}`)
			}))
			defer server.Close()
			defer close(done)
			k := &metaAdsKind{base: server.URL, http: &http.Client{Timeout: 200 * time.Millisecond}}
			rows, _, err := k.client(Source{}).page(context.Background(), "/1/insights", nil, "")
			if err != nil || len(rows) != 1 || calls.Load() != 2 {
				t.Fatalf("rows %d, calls %d, err %v", len(rows), calls.Load(), err)
			}
		})
	}
}
