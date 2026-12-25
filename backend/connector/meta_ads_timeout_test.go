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

// metaHanging is a client of a Meta whose first hangs requests are never
// answered, within the body when within is "body", and its count of requests.
func metaHanging(t *testing.T, hangs int32, within string, timeout time.Duration) (*metaAdsClient, *atomic.Int32) {
	t.Helper()
	metaClock(t)
	backoff := retryBackoff
	retryBackoff = func(int, string) time.Duration { return 0 }
	t.Cleanup(func() { retryBackoff = backoff })
	calls := new(atomic.Int32)
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) <= hangs {
			if within == "body" {
				_, _ = io.WriteString(w, `{"data":`)
				w.(http.Flusher).Flush()
			}
			<-done
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"1"}]}`)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(done) })
	k := &metaAdsKind{base: server.URL, http: &http.Client{Timeout: timeout}}
	return k.client(Source{}), calls
}

// TestMetaAdsSlowPage: a page that times out once, before its headers or
// within its body, is asked for again instead of ending the read.
func TestMetaAdsSlowPage(t *testing.T) {
	for _, within := range []string{"headers", "body"} {
		t.Run(within, func(t *testing.T) {
			c, calls := metaHanging(t, 1, within, 200*time.Millisecond)
			rows, _, err := c.page(context.Background(), "/1/insights", nil, "")
			if err != nil || len(rows) != 1 || calls.Load() != 2 {
				t.Fatalf("rows %d, calls %d, err %v", len(rows), calls.Load(), err)
			}
		})
	}
}

func TestMetaAdsTimeoutLimits(t *testing.T) {
	t.Run("a page that never answers stops at the retry limit", func(t *testing.T) {
		c, calls := metaHanging(t, 100, "headers", 50*time.Millisecond)
		_, _, err := c.page(context.Background(), "/1/insights", nil, "")
		if metaRefusal(err) != "could not reach Meta; try again" || calls.Load() != maxRetries+1 {
			t.Fatalf("calls %d, err %v", calls.Load(), err)
		}
	})
	t.Run("a report start is not sent again", func(t *testing.T) {
		c, calls := metaHanging(t, 100, "headers", 50*time.Millisecond)
		err := c.call(context.Background(), http.MethodPost, "/act_1/insights", nil, &struct{}{})
		if metaRefusal(err) != "could not reach Meta; try again" || calls.Load() != 1 {
			t.Fatalf("calls %d, err %v", calls.Load(), err)
		}
	})
	t.Run("a waiting person gets the short timeout and no retry", func(t *testing.T) {
		saved := metaAdsInteractiveTimeout
		metaAdsInteractiveTimeout = 50 * time.Millisecond
		t.Cleanup(func() { metaAdsInteractiveTimeout = saved })
		c, calls := metaHanging(t, 100, "headers", time.Hour)
		_, _, err := c.page(Interactive(context.Background()), "/1/insights", nil, "")
		if metaRefusal(err) != "could not reach Meta; try again" || calls.Load() != 1 {
			t.Fatalf("calls %d, err %v", calls.Load(), err)
		}
	})
}
