package connector

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestClickHouseServerViews reads views from compose.test.yaml's ClickHouse
// (HELIX_TEST_CLICKHOUSE): a view and a materialized view without a TO
// table are listed and read, the latter as its inner table with FINAL, in
// an Atomic database (.inner_id.<uuid>) and an Ordinary one (.inner.<view>);
// a materialized view with a TO table is left to that table, and one
// without is keyed by its inner table's sorting key.
func TestClickHouseServerViews(t *testing.T) {
	addr := os.Getenv("HELIX_TEST_CLICKHOUSE")
	if addr == "" {
		t.Skip("HELIX_TEST_CLICKHOUSE is not set (compose.test.yaml's clickhouse: 127.0.0.1:8124)")
	}
	exec := func(statement string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/?allow_deprecated_database_ordinary=1", strings.NewReader(statement))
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
	name := fmt.Sprintf("connector_test_%d", time.Now().UnixNano())
	old := name + "_ordinary"
	exec("CREATE DATABASE " + name)
	exec("CREATE DATABASE " + old + " ENGINE = Ordinary")
	exec("CREATE USER " + name + " IDENTIFIED BY 'sk_test_abc' SETTINGS readonly = 2")
	exec("GRANT SELECT ON " + name + ".* TO " + name)
	exec("GRANT SELECT ON " + old + ".* TO " + name)
	t.Cleanup(func() {
		exec("DROP DATABASE IF EXISTS " + name)
		exec("DROP DATABASE IF EXISTS " + old)
		exec("DROP USER IF EXISTS " + name)
	})
	exec("CREATE TABLE " + name + ".events (id UInt32, kind String) ENGINE = MergeTree ORDER BY id")
	exec("CREATE VIEW " + name + ".recent AS SELECT * FROM " + name + ".events")
	exec("CREATE MATERIALIZED VIEW " + name + ".daily ENGINE = SummingMergeTree ORDER BY kind AS SELECT kind, count() AS n FROM " + name + ".events GROUP BY kind")
	exec("CREATE TABLE " + name + ".totals (kind String, n UInt64) ENGINE = SummingMergeTree ORDER BY kind")
	exec("CREATE MATERIALIZED VIEW " + name + ".to_totals TO " + name + ".totals AS SELECT kind, count() AS n FROM " + name + ".events GROUP BY kind")
	exec("CREATE MATERIALIZED VIEW " + old + ".counts ENGINE = SummingMergeTree ORDER BY kind AS SELECT kind, count() AS n FROM " + name + ".events GROUP BY kind")
	exec("INSERT INTO " + name + ".events VALUES (1, 'a'), (2, 'b')")
	exec("INSERT INTO " + name + ".events VALUES (3, 'a')")

	k := &clickhouseKind{guard: Guard{AllowPrivate: true}}
	u, _ := url.Parse("http://" + addr)
	settings := fmt.Sprintf(`{"host":%q,"port":%s,"user":%q,"databases":[%q,%q],"disable_tls":true}`, u.Hostname(), u.Port(), name, name, old)
	prepared, err := k.Prepare(Source{Settings: json.RawMessage(settings), Secret: "sk_test_abc"})
	if err != nil {
		t.Fatal(err)
	}
	src := Source{Settings: prepared, Secret: "sk_test_abc", Captures: everyCapture}
	d, err := k.Discover(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{name + ".daily", name + ".events", name + ".recent", name + ".totals", old + ".counts"}
	if !slices.Equal(tableNames(d), want) {
		t.Fatalf("tables %v, want %v", tableNames(d), want)
	}
	if u := (Unavailable{Name: name + ".to_totals", Reason: "a materialized view whose rows are in its TO table, which Helix reads, or in an inner table this user can't see"}); !slices.Contains(d.Unavailable, u) {
		t.Fatalf("unavailable %+v lacks %+v", d.Unavailable, u)
	}
	// A materialized view is keyed by its inner table's sorting key, in an
	// Atomic database and an Ordinary one.
	for _, table := range []string{name + ".daily", old + ".counts"} {
		if key := tableOf(t, d, table).PrimaryKey; !slices.Equal(key, []string{"kind"}) {
			t.Errorf("%s's key = %v, want [kind]", table, key)
		}
	}
	read := func(table string) []map[string]any {
		t.Helper()
		var w mysqlRawRows
		if _, err := k.Sync(t.Context(), src, tableOf(t, d, table), &w); err != nil {
			t.Fatalf("Sync %s: %v", table, err)
		}
		rows := make([]map[string]any, len(w.rows))
		for i, raw := range w.rows {
			if err := json.Unmarshal(raw, &rows[i]); err != nil {
				t.Fatal(err)
			}
		}
		return rows
	}
	// FINAL merges the inner table's two parts: a was counted in both.
	for _, table := range []string{name + ".daily", old + ".counts"} {
		got := map[string]string{}
		for _, row := range read(table) {
			got[fmt.Sprint(row["kind"])] = fmt.Sprint(row["n"])
		}
		if len(got) != 2 || got["a"] != "2" || got["b"] != "1" {
			t.Errorf("%s = %v", table, got)
		}
	}
	if got := read(name + ".recent"); len(got) != 3 {
		t.Errorf("recent = %v", got)
	}
}
