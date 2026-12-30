package connector

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func syncRESTChildren(t *testing.T, parents int, childHandler http.HandlerFunc, edit ...func(map[string]any, *Source)) (int, int, error) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/orders" {
			rows := make([]string, parents)
			for i := range rows {
				rows[i] = fmt.Sprintf(`{"id":%d}`, i+1)
			}
			_, _ = fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(rows, ","))
			return
		}
		childHandler(w, r)
	}))
	defer server.Close()

	definition := map[string]any{"url": server.URL, "auth": "bearer",
		"root":  map[string]any{"name": "orders", "path": "/orders", "rows": "data", "key": []string{"id"}},
		"child": map[string]any{"name": "lines", "path": "/orders/{id}/lines", "rows": "data", "key": []string{"id"}}}
	source := Source{Secret: "token"}
	for _, e := range edit {
		e(definition, &source)
	}
	settings, err := json.Marshal(definition)
	require.NoError(t, err)
	source.Settings = settings
	kind := &restKind{http: server.Client()}
	root, child := &discardRows{}, &discardRows{}
	_, err = kind.SyncPass(context.Background(), source,
		[]Table{{Name: "orders"}, {Name: "lines"}}, map[string]RowWriter{"orders": root, "lines": child}, nil)
	return root.n, child.n, err
}

func TestRESTReadsChildrenAtOnce(t *testing.T) {
	var running, most atomic.Int32
	root, child, err := syncRESTChildren(t, 12, func(w http.ResponseWriter, r *http.Request) {
		now := running.Add(1)
		for {
			max := most.Load()
			if now <= max || most.CompareAndSwap(max, now) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		_, _ = w.Write([]byte(`{"data":[{"id":1},{"id":2}]}`))
	})
	require.NoError(t, err)
	require.Equal(t, 12, root)
	require.Equal(t, 24, child)
	require.Equal(t, int32(4), most.Load())
}

func TestRESTChildrenBackOffTogether(t *testing.T) {
	var running, limited atomic.Int32
	root, child, err := syncRESTChildren(t, 24, func(w http.ResponseWriter, r *http.Request) {
		n := running.Add(1)
		if n > 1 {
			running.Add(-1)
			limited.Add(1)
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		time.Sleep(120 * time.Millisecond)
		running.Add(-1)
		_, _ = w.Write([]byte(`{"data":[{"id":1},{"id":2}]}`))
	})
	require.NoError(t, err)
	require.Equal(t, 24, root)
	require.Equal(t, 48, child)
	// Only attempts already admitted before the first 429 may be throttled.
	require.Positive(t, limited.Load())
	require.LessOrEqual(t, limited.Load(), int32(3))
}

func TestRESTChildKeepsItsTurnOnQuotaRetry(t *testing.T) {
	const window = 20 * time.Millisecond
	backoff := retryBackoff
	retryBackoff = func(_ int, _ string) time.Duration { return window }
	t.Cleanup(func() { retryBackoff = backoff })

	var mu sync.Mutex
	var next time.Time
	throttled := map[string]int{}
	root, child, err := syncRESTChildren(t, 60, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		now := time.Now()
		if now.Before(next) {
			throttled[r.URL.Path]++
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		next = now.Add(window)
		_, _ = w.Write([]byte(`{"data":[{"id":1},{"id":2}]}`))
	})
	require.NoError(t, err)
	require.Equal(t, 60, root)
	require.Equal(t, 120, child)
	require.NotEmpty(t, throttled)
	for path, count := range throttled {
		// One refusal is possible before serial admission, one after.
		require.LessOrEqual(t, count, 2, "%s lost its retry window", path)
	}
}

// A 429 whose body breaks off still pauses every child and makes the rest serial.
func TestRESTTruncatedRateLimitPausesSiblings(t *testing.T) {
	for name, reset := range map[string]bool{"short body": false, "connection reset": true} {
		t.Run(name, func(t *testing.T) { testRESTBrokenRateLimit(t, reset) })
	}
}

func testRESTBrokenRateLimit(t *testing.T, reset bool) {
	var (
		mu               sync.Mutex
		arrived, running int
		limitedAt        time.Time
		early, together  int
	)
	all, limited := make(chan struct{}), make(chan struct{})
	root, child, err := syncRESTChildren(t, 8, func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		arrived++
		n := arrived
		after := !limitedAt.IsZero()
		if after {
			running++
			if time.Since(limitedAt) < time.Second {
				early++
			}
			if running > 1 {
				together++
			}
		}
		if n == restChildren {
			close(all)
		}
		mu.Unlock()
		if n <= restChildren {
			<-all
		}
		if n == 1 {
			mu.Lock()
			limitedAt = time.Now()
			mu.Unlock()
			close(limited)
			if reset {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				_, _ = io.WriteString(conn, "HTTP/1.1 429 Too Many Requests\r\nRetry-After: 1\r\nContent-Length: 100\r\n\r\n{")
				// Let the client read the status before the reset discards it.
				time.Sleep(100 * time.Millisecond)
				raw := conn.(*tls.Conn).NetConn()
				_ = raw.(*net.TCPConn).SetLinger(0)
				_ = raw.Close()
				return
			}
			w.Header().Set("Retry-After", "1")
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("{"))
			return
		}
		if n <= restChildren {
			// The siblings finish once the client has had time to see the 429.
			<-limited
			time.Sleep(200 * time.Millisecond)
		} else {
			time.Sleep(20 * time.Millisecond)
		}
		if after {
			mu.Lock()
			running--
			mu.Unlock()
		}
		_, _ = w.Write([]byte(`{"data":[{"id":1}]}`))
	})
	require.NoError(t, err)
	require.Equal(t, 8, root)
	require.Equal(t, 8, child)
	require.Zero(t, early, "attempts inside Retry-After")
	require.Zero(t, together, "attempts at once after a rate limit")
}

// Four children refused on one token renew it once and each ask again.
func TestRESTChildrenRenewARevokedTokenOnce(t *testing.T) {
	var tokens, stale, renewed atomic.Int32
	all := make(chan struct{})
	root, child, err := syncRESTChildren(t, restChildren, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = fmt.Fprintf(w, `{"access_token":"t%d","expires_in":1800}`, tokens.Add(1))
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer t1":
			if stale.Add(1) == restChildren {
				close(all)
			}
			select {
			case <-all:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusUnauthorized)
		case "Bearer t2":
			renewed.Add(1)
			_, _ = w.Write([]byte(`{"data":[{"id":1}]}`))
		default:
			t.Error("unexpected token")
		}
	}, func(definition map[string]any, source *Source) {
		definition["auth"] = "oauth2"
		definition["token"] = map[string]any{"path": "/token", "grant": "client_credentials"}
		source.Secret = "app:synthetic"
	})
	require.NoError(t, err)
	require.Equal(t, restChildren, root)
	require.Equal(t, restChildren, child)
	require.Equal(t, int32(2), tokens.Load(), "one sign-in and one renewal")
	require.Equal(t, int32(restChildren), stale.Load())
	require.Equal(t, int32(restChildren), renewed.Load())
}
