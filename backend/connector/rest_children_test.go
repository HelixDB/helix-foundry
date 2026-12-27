package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func syncRESTChildren(t *testing.T, parents int, childHandler http.HandlerFunc) (int, int, error) {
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

	settings, err := json.Marshal(map[string]any{"url": server.URL, "auth": "bearer",
		"root":  map[string]any{"name": "orders", "path": "/orders", "rows": "data", "key": []string{"id"}},
		"child": map[string]any{"name": "lines", "path": "/orders/{id}/lines", "rows": "data", "key": []string{"id"}}})
	require.NoError(t, err)
	kind := &restKind{http: server.Client()}
	root, child := &discardRows{}, &discardRows{}
	_, err = kind.SyncPass(context.Background(), Source{Settings: settings, Secret: "token"},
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
