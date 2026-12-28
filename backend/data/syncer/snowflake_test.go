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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// snowflakeAccount is a Snowflake account's SQL API with one table,
// SALES.ORDERS keyed by ID, which a test grows between syncs. It answers
// each statement in one partition; the connector's tests check the rest.
type snowflakeAccount struct {
	mu     sync.Mutex
	orders int
	// full counts the reads of the whole table.
	full int
}

func (a *snowflakeAccount) serve(t *testing.T) string {
	t.Helper()
	text := func(names ...string) []map[string]any {
		out := make([]map[string]any, len(names))
		for i, n := range names {
			out[i] = map[string]any{"name": n, "type": "text"}
		}
		return out
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		var body struct {
			Statement string                       `json:"statement"`
			Bindings  map[string]map[string]string `json:"bindings"`
		}
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		rowType, rows := text(), [][]any{}
		orders := func(from int) {
			rowType = []map[string]any{{"name": "ID", "type": "fixed", "scale": 0}, {"name": "TOTAL", "type": "fixed", "scale": 2}}
			for id := from + 1; id <= a.orders; id++ {
				rows = append(rows, []any{fmt.Sprint(id), fmt.Sprintf("%d.50", id)})
			}
		}
		switch s := body.Statement; {
		case strings.Contains(s, "INFORMATION_SCHEMA.TABLES"):
			rowType, rows = text("TABLE_SCHEMA", "TABLE_NAME", "ROW_COUNT"), [][]any{{"SALES", "ORDERS", fmt.Sprint(a.orders)}}
		case strings.Contains(s, "INFORMATION_SCHEMA.COLUMNS"):
			rowType = text("TABLE_SCHEMA", "TABLE_NAME", "COLUMN_NAME", "DATA_TYPE", "IS_NULLABLE", "NUMERIC_PRECISION", "NUMERIC_SCALE")
			rows = [][]any{{"SALES", "ORDERS", "ID", "NUMBER", "NO", "38", "0"}, {"SALES", "ORDERS", "TOTAL", "NUMBER", "YES", "12", "2"}}
		case strings.HasPrefix(s, "SHOW PRIMARY KEYS"):
			rowType, rows = text("schema_name", "table_name", "column_name"), [][]any{{"SALES", "ORDERS", "ID"}}
		case strings.HasPrefix(s, "SHOW IMPORTED KEYS"), strings.HasPrefix(s, "SHOW UNIQUE KEYS"):
		case strings.Contains(s, "CURRENT_TIMESTAMP()"):
			rowType, rows = text("A", "B"), [][]any{{"2026-12-04T10:00:00.000000000+00:00", "2026-12-04T02:00:00.000000000"}}
		case strings.HasPrefix(s, "SELECT TO_VARCHAR(MAX("):
			rowType, rows = text("MAX"), [][]any{{fmt.Sprint(a.orders)}}
		case strings.Contains(s, `WHERE "ID" > ?`):
			var after int
			_, _ = fmt.Sscan(body.Bindings["1"]["value"], &after)
			orders(after)
		case strings.HasPrefix(s, `SELECT * FROM "DB"."SALES"."ORDERS"`):
			a.full++
			orders(0)
		default:
			t.Errorf("unexpected statement %s", s)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"statementHandle": "h", "data": rows,
			"resultSetMetaData": map[string]any{"rowType": rowType, "partitionInfo": []map[string]any{{"rowCount": len(rows)}}}})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func snowflakeFixture(t *testing.T, code, settings string, account *snowflakeAccount) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "snowflake", settings, plan{code: code})
	f.syncer.Catalog = connector.NewCatalog(connector.Endpoints{Snowflake: account.serve(t)}, connector.Guard{AllowPrivate: true},
		connector.S3Options{}, connector.EventsOptions{})
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	c := f.store.connectors["conn-1"]
	if c.SecretCiphertext, c.SecretKeyID, err = f.syncer.Keys.Seal(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}),
		connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestSnowflakeSyncs runs Snowflake through the syncer on Pro: the first
// sync reads the table in full, the next only the rows past its integer
// cursor, merging them by key. A connector whose every table has a cursor
// column takes the plan's interval; any other syncs at most every six hours.
func TestSnowflakeSyncs(t *testing.T) {
	const settings = `{"account":"myorg-myaccount","user":"FOUNDRY","warehouse":"W","database":"DB","tables":["SALES.ORDERS"]`
	account := &snowflakeAccount{orders: 2}
	f := snowflakeFixture(t, "pro", settings+`,"cursor_columns":{"SALES.ORDERS":"ID"}}`, account)
	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || res.MinEvery != 0 {
		t.Fatalf("mode = %s, floor = %s", res.Mode, res.MinEvery)
	}
	if rows := f.snapshotRows(t, "SALES.ORDERS"); !slices.Equal(rows, []string{`{"ID":1,"TOTAL":"1.50"}`, `{"ID":2,"TOTAL":"2.50"}`}) {
		t.Fatalf("orders = %v", rows)
	}
	account.mu.Lock()
	account.orders = 3
	account.mu.Unlock()
	if res = f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || account.full != 1 {
		t.Fatalf("mode = %s, full reads = %d", res.Mode, account.full)
	}
	if rows := f.snapshotRows(t, "SALES.ORDERS"); len(rows) != 3 || rows[2] != `{"ID":3,"TOTAL":"3.50"}` {
		t.Fatalf("orders = %v", rows)
	}

	full := snowflakeFixture(t, "pro", settings+`}`, &snowflakeAccount{orders: 1})
	if res := full.run(t, "sync-1"); res.MinEvery != 6*time.Hour {
		t.Fatalf("floor of a connector read in full = %s", res.MinEvery)
	}
}
