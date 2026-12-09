package syncer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// clickhouseFixture is a syncer over a ClickHouse connector reading a fresh
// database of compose.test.yaml's server (HELIX_TEST_CLICKHOUSE) as a user
// with SELECT on it, whose password is the fixture's sealed secret; exec
// runs SQL as the server's admin.
func clickhouseFixture(t *testing.T, code string, cursors map[string]string) (fixture, func(string)) {
	t.Helper()
	addr := os.Getenv("HELIX_TEST_CLICKHOUSE")
	if addr == "" {
		t.Skip("HELIX_TEST_CLICKHOUSE is not set (compose.test.yaml's clickhouse: 127.0.0.1:8124)")
	}
	exec := func(statement string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/", strings.NewReader(statement))
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("helix", "helix")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s (is compose.test.yaml's clickhouse up?): %v", statement, err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", statement, res.StatusCode)
		}
	}
	name := fmt.Sprintf("syncer_test_%d", time.Now().UnixNano())
	exec("CREATE DATABASE " + name)
	exec("CREATE USER " + name + " IDENTIFIED BY 'sk_test_abc' SETTINGS readonly = 2")
	exec("GRANT SELECT ON " + name + ".* TO " + name)
	t.Cleanup(func() {
		exec("DROP DATABASE IF EXISTS " + name)
		exec("DROP USER IF EXISTS " + name)
	})
	host, port, _ := strings.Cut(addr, ":")
	named := map[string]string{}
	for table, column := range cursors {
		named[name+"."+table] = column
	}
	columns, _ := json.Marshal(named)
	settings := fmt.Sprintf(`{"host":%q,"port":%s,"user":%q,"databases":[%q],"disable_tls":true,"cursor_columns":%s}`, host, port, name, name, columns)
	return newFixture(t, "http://unused", "clickhouse", settings, plan{code: code}), func(statement string) {
		t.Helper()
		exec(strings.ReplaceAll(statement, "$db", name))
	}
}

// TestClickHouseSyncs runs ClickHouse through the syncer on Pro: a full
// read keys the ReplacingMergeTree by its sorting key and reads it with
// FINAL, so a row inserted again reads as its newest version; the next sync
// follows it by its DateTime64 cursor, merging the new and replaced rows by
// key, while the MergeTree without a key is read in full again.
func TestClickHouseSyncs(t *testing.T) {
	f, exec := clickhouseFixture(t, "pro", map[string]string{"orders": "updated_at"})
	exec(`CREATE TABLE $db.orders (id UInt32, total Decimal(10, 2), updated_at DateTime64(3, 'Asia/Tokyo'), version UInt32)
ENGINE = ReplacingMergeTree(version) ORDER BY id`)
	exec(`CREATE TABLE $db.events (id UInt32, kind LowCardinality(String)) ENGINE = MergeTree ORDER BY id`)
	exec(`INSERT INTO $db.orders VALUES (1, 10.5, '2026-01-01 09:00:00.250', 1), (2, 20, '2026-01-01 09:00:00', 1)`)
	exec(`INSERT INTO $db.orders VALUES (1, 11.25, '2026-01-01 10:00:00', 2)`)
	exec(`INSERT INTO $db.events VALUES (1, 'a'), (1, 'a')`)
	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || len(f.store.tables) != 2 {
		t.Fatalf("mode = %s, tables = %d", res.Mode, len(f.store.tables))
	}
	if f.store.connectors["conn-1"].ChangeCursor == nil {
		t.Fatal("the full read stored no change cursor")
	}
	var orders, events string
	for name := range f.store.tables {
		if strings.HasSuffix(name, ".orders") {
			orders = name
		} else {
			events = name
		}
	}
	// A DateTime64 reads as its instant in UTC, whatever the column's zone.
	want := []string{`{"id":1,"total":"11.25","updated_at":"2026-01-01T01:00:00.000Z","version":2}`,
		`{"id":2,"total":"20.00","updated_at":"2026-01-01T00:00:00.000Z","version":1}`}
	if rows := f.snapshotRows(t, orders); !slices.Equal(rows, want) {
		t.Fatalf("orders = %v", rows)
	}
	// A MergeTree keeps rows that repeat; without a key, each is a row.
	if rows := f.snapshotRows(t, events); len(rows) != 2 {
		t.Fatalf("events = %v", rows)
	}
	exec(`INSERT INTO $db.orders VALUES (2, 21, now64(3), 2), (3, 30, now64(3), 1)`)
	exec(`INSERT INTO $db.events VALUES (2, 'b')`)
	if res = f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	rows := f.snapshotRows(t, orders)
	if len(rows) != 3 || rows[0] != want[0] || !strings.HasPrefix(rows[1], `{"id":2,"total":"21.00",`) || !strings.HasPrefix(rows[2], `{"id":3,"total":"30.00",`) {
		t.Fatalf("orders = %v", rows)
	}
	if rows := f.snapshotRows(t, events); len(rows) != 3 {
		t.Fatalf("events = %v", rows)
	}
}

// ClickHouse is a Pro kind: a Free workspace's sync is refused.
func TestClickHouseNeedsPro(t *testing.T) {
	f, _ := clickhouseFixture(t, "free", nil)
	if _, err := f.syncer.Run(t.Context(), f.sync); err == nil {
		t.Fatal("a Free workspace synced ClickHouse")
	}
}
