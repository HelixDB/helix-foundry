package syncer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// databricksWorkspace is a Databricks workspace's Statement Execution API
// with one table, main.sales.orders keyed by id, which a test grows between
// syncs, and the cloud storage its results are downloaded from. It answers
// each statement in one chunk; the connector's tests check the rest.
type databricksWorkspace struct {
	mu     sync.Mutex
	orders int
	// full counts the reads of the whole table.
	full    int
	results map[string][][]any
}

func (a *databricksWorkspace) serve(t *testing.T) string {
	t.Helper()
	a.results = map[string][][]any{}
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if r.Header.Get("Authorization") != "" {
			t.Errorf("a result download sent the workspace's token")
		}
		_ = json.NewEncoder(w).Encode(a.results[strings.TrimPrefix(r.URL.Path, "/")])
	}))
	t.Cleanup(storage.Close)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		var body struct {
			Statement   string `json:"statement"`
			Disposition string `json:"disposition"`
			Parameters  []struct {
				Name, Value string
			} `json:"parameters"`
		}
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer dapi-fake-test-token-0000" ||
			json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var rows [][]any
		orders := func(from int) {
			for id := from + 1; id <= a.orders; id++ {
				rows = append(rows, []any{fmt.Sprint(id), fmt.Sprintf("%d.50", id)})
			}
		}
		switch s := body.Statement; {
		case strings.Contains(s, "information_schema.columns"):
			rows = [][]any{{"sales", "orders", "id", "bigint", "NO"}, {"sales", "orders", "total", "decimal(12,2)", "YES"}}
		case strings.Contains(s, "information_schema.table_constraints"):
			rows = [][]any{{"P", "sales", "orders", "id", "1", nil, nil, nil, nil}}
		case s == "SELECT unix_micros(current_timestamp())":
			rows = [][]any{{fmt.Sprint(time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC).UnixMicro())}}
		case strings.HasPrefix(s, "SELECT CAST(MAX(`id`)"):
			rows = [][]any{{fmt.Sprint(a.orders)}}
		case strings.Contains(s, "WHERE `id` > CAST(:after AS DECIMAL(38,0))"):
			var after int
			_, _ = fmt.Sscan(body.Parameters[0].Value, &after)
			orders(after)
		case s == "SELECT `id` AS `id`, `total` AS `total` FROM `main`.`sales`.`orders`":
			a.full++
			orders(0)
		default:
			t.Errorf("unexpected statement %s", s)
		}
		// The manifest names a column per value; a result without rows
		// names none, which reads the same.
		columns := []map[string]string{}
		if len(rows) > 0 {
			for range rows[0] {
				columns = append(columns, map[string]string{"type_name": "STRING"})
			}
		}
		id := fmt.Sprintf("st-%d", len(a.results))
		result := map[string]any{"chunk_index": 0, "row_count": len(rows)}
		if body.Disposition == "INLINE" {
			result["data_array"] = rows
		} else {
			a.results[id] = rows
			result["external_links"] = []map[string]any{{"chunk_index": 0, "row_count": len(rows), "external_link": storage.URL + "/" + id,
				"expiration": time.Now().Add(15 * time.Minute).Format(time.RFC3339)}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"statement_id": id, "status": map[string]any{"state": "SUCCEEDED"},
			"manifest": map[string]any{"total_chunk_count": 1, "total_row_count": len(rows), "schema": map[string]any{"columns": columns}},
			"result":   result})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func databricksFixture(t *testing.T, code, settings string, workspace *databricksWorkspace) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "databricks", settings, plan{code: code})
	f.syncer.Catalog = connector.NewCatalog(connector.Endpoints{Databricks: workspace.serve(t)}, connector.Guard{AllowPrivate: true},
		connector.S3Options{}, connector.EventsOptions{})
	c := f.store.connectors["conn-1"]
	var err error
	if c.SecretCiphertext, c.SecretKeyID, err = f.syncer.Keys.Seal([]byte("dapi-fake-test-token-0000"), connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestDatabricksSyncs runs Databricks through the syncer on Pro: the first
// sync reads the table in full, downloading its result, the next only the
// rows past its integer cursor, merging them by key. A connector whose
// every table has a cursor column takes the plan's interval; any other
// syncs at most every six hours.
func TestDatabricksSyncs(t *testing.T) {
	const settings = `{"host":"dbc-1.cloud.databricks.com","warehouse_id":"abcdef0123456789","catalogs":["main"],"tables":["main.sales.orders"]`
	workspace := &databricksWorkspace{orders: 2}
	f := databricksFixture(t, "pro", settings+`,"cursor_columns":{"main.sales.orders":"id"}}`, workspace)
	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || res.MinEvery != 0 {
		t.Fatalf("mode = %s, floor = %s", res.Mode, res.MinEvery)
	}
	if rows := f.snapshotRows(t, "main.sales.orders"); !slices.Equal(rows, []string{`{"id":1,"total":"1.50"}`, `{"id":2,"total":"2.50"}`}) {
		t.Fatalf("orders = %v", rows)
	}
	workspace.mu.Lock()
	workspace.orders = 3
	workspace.mu.Unlock()
	if res = f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || workspace.full != 1 {
		t.Fatalf("mode = %s, full reads = %d", res.Mode, workspace.full)
	}
	if rows := f.snapshotRows(t, "main.sales.orders"); len(rows) != 3 || rows[2] != `{"id":3,"total":"3.50"}` {
		t.Fatalf("orders = %v", rows)
	}

	full := databricksFixture(t, "pro", settings+`}`, &databricksWorkspace{orders: 1})
	if res := full.run(t, "sync-1"); res.MinEvery != 6*time.Hour {
		t.Fatalf("floor of a connector read in full = %s", res.MinEvery)
	}
}
