package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRESTReadsChildrenAtOnce(t *testing.T) {
	var running, most, limited atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/orders" {
			rows := make([]string, 12)
			for i := range rows {
				rows[i] = fmt.Sprintf(`{"id":%d}`, i+1)
			}
			_, _ = fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(rows, ","))
			return
		}
		now := running.Add(1)
		for {
			max := most.Load()
			if now <= max || most.CompareAndSwap(max, now) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		if r.URL.Path == "/orders/1/lines" && limited.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":1},{"id":2}]}`))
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
	require.NoError(t, err)
	require.Equal(t, 12, root.n)
	require.Equal(t, 24, child.n)
	require.Equal(t, int32(2), limited.Load())
	require.Equal(t, int32(4), most.Load())
}
