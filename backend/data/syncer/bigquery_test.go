package syncer

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// bigqueryProject is a BigQuery project's REST API and Google's token
// endpoint, with one table, sales.orders keyed by id, which a test grows
// between syncs. It answers each query in one page; the connector's tests
// check the rest.
type bigqueryProject struct {
	mu     sync.Mutex
	orders int
	// full counts the reads of the whole table.
	full int
}

func (p *bigqueryProject) serve(t *testing.T) string {
	t.Helper()
	text := func(names ...string) []map[string]string {
		out := make([]map[string]string, len(names))
		for i, n := range names {
			out[i] = map[string]string{"name": n, "type": "STRING"}
		}
		return out
	}
	row := func(values ...any) map[string]any {
		cells := make([]any, len(values))
		for i, v := range values {
			cells[i] = map[string]any{"v": v}
		}
		return map[string]any{"f": cells}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"access_token":"tok","token_type":"Bearer","expires_in":3599}`))
			return
		}
		var body struct {
			Query  string `json:"query"`
			Params []struct {
				Value map[string]string `json:"parameterValue"`
			} `json:"queryParameters"`
		}
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer tok" || json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fields, rows := text(), []any{}
		orders := func(from int) {
			fields = []map[string]string{{"name": "id", "type": "INTEGER"}, {"name": "total", "type": "NUMERIC"}}
			for id := from + 1; id <= p.orders; id++ {
				rows = append(rows, row(strconv.Itoa(id), fmt.Sprintf("%d.5", id)))
			}
		}
		switch q := body.Query; {
		case strings.Contains(q, "INFORMATION_SCHEMA.COLUMNS"):
			fields = text("table_name", "column_name", "data_type", "is_nullable", "is_partitioning_column")
			rows = []any{row("orders", "id", "INT64", "NO", "NO"), row("orders", "total", "NUMERIC", "YES", "NO")}
		case strings.Contains(q, "KEY_COLUMN_USAGE"):
			fields = text("table_name", "constraint_name", "constraint_type", "column_name", "table_schema", "table_name", "column_name")
			rows = []any{row("orders", "orders.pk$", "PRIMARY KEY", "id", nil, nil, nil)}
		case strings.Contains(q, "__TABLES__"):
			fields, rows = text("table_id", "row_count", "size_bytes"), []any{row("orders", strconv.Itoa(p.orders), "100")}
		case strings.Contains(q, "CURRENT_TIMESTAMP()"):
			fields = []map[string]string{{"name": "instant", "type": "TIMESTAMP"}, {"name": "wallclock", "type": "DATETIME"}}
			rows = []any{row("1796119200000000", "2026-12-01T00:00:00")}
		case strings.HasPrefix(q, "SELECT CAST(MAX("):
			fields, rows = text("max"), []any{row(strconv.Itoa(p.orders))}
		case strings.HasSuffix(q, "WHERE `id` > CAST(@after AS INT64)"):
			after, _ := strconv.Atoi(body.Params[0].Value["value"])
			orders(after)
		case q == "SELECT `id`, `total` FROM `acme-foundry`.`sales`.`orders`":
			p.full++
			orders(0)
		default:
			t.Errorf("unexpected query %s", q)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jobReference": map[string]string{"jobId": "j", "location": "US"}, "jobComplete": true,
			"schema": map[string]any{"fields": fields}, "rows": rows, "totalRows": strconv.Itoa(len(rows))})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func bigqueryFixture(t *testing.T, code, settings string, project *bigqueryProject) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "bigquery", settings, plan{code: code})
	base := project.serve(t)
	f.syncer.Catalog = connector.NewCatalog(connector.Endpoints{BigQuery: base, GoogleToken: base + "/token"}, connector.Guard{AllowPrivate: true},
		connector.S3Options{}, connector.EventsOptions{})
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	secret, _ := json.Marshal(map[string]string{"type": "service_account", "project_id": "acme-foundry", "private_key_id": "k1",
		"client_email": "foundry@acme-foundry.iam.gserviceaccount.com", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	c := f.store.connectors["conn-1"]
	if c.SecretCiphertext, c.SecretKeyID, err = f.syncer.Keys.Seal(secret, connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestBigQuerySyncs runs BigQuery through the syncer on Pro: the first sync
// reads the table in full, the next only the rows past its INT64 cursor,
// merging them by key. A connector whose every table has a cursor column
// takes the plan's interval; any other syncs at most every six hours.
func TestBigQuerySyncs(t *testing.T) {
	const settings = `{"project":"acme-foundry","datasets":["sales"],"tables":["sales.orders"]`
	project := &bigqueryProject{orders: 2}
	f := bigqueryFixture(t, "pro", settings+`,"cursor_columns":{"sales.orders":"id"}}`, project)
	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || res.MinEvery != 0 {
		t.Fatalf("mode = %s, floor = %s", res.Mode, res.MinEvery)
	}
	if rows := f.snapshotRows(t, "sales.orders"); !slices.Equal(rows, []string{`{"id":1,"total":"1.5"}`, `{"id":2,"total":"2.5"}`}) {
		t.Fatalf("orders = %v", rows)
	}
	project.mu.Lock()
	project.orders = 3
	project.mu.Unlock()
	if res = f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || project.full != 1 {
		t.Fatalf("mode = %s, full reads = %d", res.Mode, project.full)
	}
	if rows := f.snapshotRows(t, "sales.orders"); len(rows) != 3 || rows[2] != `{"id":3,"total":"3.5"}` {
		t.Fatalf("orders = %v", rows)
	}

	full := bigqueryFixture(t, "pro", settings+`}`, &bigqueryProject{orders: 1})
	if res := full.run(t, "sync-1"); res.MinEvery != 6*time.Hour {
		t.Fatalf("floor of a connector read in full = %s", res.MinEvery)
	}
}
