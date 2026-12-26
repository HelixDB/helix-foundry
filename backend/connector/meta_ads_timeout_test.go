package connector

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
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

// metaLimited fronts the Meta at base, naming a rate limit that lifts in
// minutes in every answer's headers.
func metaLimited(t *testing.T, base string, minutes int) string {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	proxy.ModifyResponse = func(res *http.Response) error {
		res.Header.Set("X-Business-Use-Case-Usage",
			fmt.Sprintf(`{"1":[{"estimated_time_to_regain_access":%d}]}`, minutes))
		return nil
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	return server.URL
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
	t.Run("Meta's requests outlast the shared client's 30 seconds", func(t *testing.T) {
		k := kindOf(t, NewCatalog(Endpoints{}, Guard{}, S3Options{}, EventsOptions{}), "meta_ads").(*metaAdsKind)
		if k.http.Timeout != 2*time.Minute {
			t.Fatalf("timeout %v", k.http.Timeout)
		}
	})
	t.Run("a lost body keeps the headers' rate limit", func(t *testing.T) {
		for _, minutes := range []int{1, 60} {
			c, calls := metaHanging(t, 1, "body", 50*time.Millisecond)
			c.k.base = metaLimited(t, c.k.base, minutes)
			var waited string
			retryBackoff = func(_ int, retryAfter string) time.Duration { waited = retryAfter; return 0 }
			_, _, err := c.page(context.Background(), "/1/insights", nil, "")
			var limit *RateLimitError
			if minutes == 1 && (err != nil || waited != "60" || calls.Load() != 2) ||
				minutes == 60 && (!errors.As(err, &limit) || calls.Load() != 1) {
				t.Fatalf("%d min: waited %q, calls %d, err %v", minutes, waited, calls.Load(), err)
			}
		}
	})
	t.Run("a cancel during the backoff is returned", func(t *testing.T) {
		c, _ := metaHanging(t, 100, "headers", 50*time.Millisecond)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		retryBackoff = func(int, string) time.Duration { cancel(); return time.Hour }
		if _, _, err := c.page(ctx, "/1/insights", nil, ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})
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

// TestMetaAdsDroppedConnections: a GET lost with its connection goes down
// the one retry path every other passing failure takes.
func TestMetaAdsDroppedConnections(t *testing.T) {
	drop := func(http.ResponseWriter) { panic(http.ErrAbortHandler) }
	half := func(w http.ResponseWriter) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"data":`)
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}
	// client's requests fail in the ways of fail, in turn.
	client := func(t *testing.T, fail ...func(http.ResponseWriter)) (*metaAdsClient, *limitServer) {
		metaClock(t)
		s := newLimitServer(t, func(call int, w http.ResponseWriter) { fail[(call-1)%len(fail)](w) })
		// A connection per request: net/http itself resends one lost on a reused connection.
		k := &metaAdsKind{base: s.url, http: &http.Client{Timeout: 200 * time.Millisecond, Transport: &http.Transport{DisableKeepAlives: true}}}
		return k.client(Source{}), s
	}
	t.Run("every kind of failure spends the same retries", func(t *testing.T) {
		waits := recordWaits(t)
		done := make(chan struct{})
		c, s := client(t, drop, func(http.ResponseWriter) { <-done }, half, func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) })
		t.Cleanup(func() { close(done) })
		if _, _, err := c.page(context.Background(), "/1/insights", nil, ""); err == nil || s.count() != maxRetries+1 || len(*waits) != maxRetries {
			t.Fatalf("err %v after %d calls and %d waits; want an error after %d", err, s.count(), len(*waits), maxRetries+1)
		}
	})
	t.Run("a dropped body keeps the headers' rate limit", func(t *testing.T) {
		waits := recordWaits(t)
		c, s := client(t, func(w http.ResponseWriter) {
			w.Header().Set("X-Business-Use-Case-Usage", `{"1":[{"estimated_time_to_regain_access":1}]}`)
			half(w)
		}, func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{}`) })
		if _, _, err := c.page(context.Background(), "/1/insights", nil, ""); err != nil || s.count() != 2 || len(*waits) != 1 || (*waits)[0] != "60" {
			t.Fatalf("err %v after %d calls, waits %q", err, s.count(), *waits)
		}
	})
	t.Run("a probe sends its request once", func(t *testing.T) {
		for _, fail := range []func(http.ResponseWriter){drop, half} {
			recordWaits(t)
			c, s := client(t, fail)
			c.once = true
			if _, _, err := c.page(context.Background(), "/1/insights", nil, ""); err == nil || s.count() != 1 {
				t.Fatalf("err %v after %d calls; want the drop after one", err, s.count())
			}
		}
	})
	t.Run("a waiting person's is sent again, as after an outage", func(t *testing.T) {
		recordWaits(t)
		c, s := client(t, drop, func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{}`) })
		if _, _, err := c.page(Interactive(context.Background()), "/1/insights", nil, ""); err != nil || s.count() != 2 {
			t.Fatalf("err %v after %d calls; want an answer on the second", err, s.count())
		}
	})
}
