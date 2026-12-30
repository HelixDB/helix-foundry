package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClickHouse is a ClickHouse server's HTTP interface as the kind uses
// it: system.tables and system.columns, the clock, maxOrNull and SELECTs of
// a table's columns, each answered in JSONEachRow.
type fakeClickHouse struct {
	t  *testing.T
	mu sync.Mutex
	// tables and columns are system.tables' and system.columns' rows.
	tables  []clickhouseTable
	columns []clickhouseColumn
	// rows are each table's rows, by DATABASE.TABLE.
	rows map[string][]string
	// denied tables answer a SELECT with ACCESS_DENIED.
	denied map[string]bool
	// highest is maxOrNull's answer per table; nil is NULL.
	highest map[string]*string
	now     string
	// fail answers a statement it matches with an error instead.
	fail func(statement string) (status int, code, body string)
	// reads are the SELECTs of tables' rows, as sent, with their parameters.
	reads []fakeRead
}

type fakeRead struct {
	statement string
	params    url.Values
}

var fakeFromRE = regexp.MustCompile("FROM `([^`]*)`\\.`([^`]*)`")

// fakeArray reads an Array(String) parameter of plain names.
func fakeArray(v string) []string {
	var out []string
	for _, s := range strings.Split(strings.Trim(v, "[]"), ",") {
		if s = strings.Trim(s, "'"); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (f *fakeClickHouse) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	statement, q := string(body), r.URL.Query()
	if r.Method != http.MethodPost || q.Get("date_time_output_format") != "iso" || q.Get("output_format_json_quote_decimals") != "1" ||
		q.Get("result_overflow_mode") != "throw" || !strings.HasSuffix(statement, "FORMAT JSONEachRow") {
		f.t.Errorf("unexpected request %s %s: %s", r.Method, r.URL, statement)
	}
	if r.Header.Get("X-ClickHouse-User") != "reader" || r.Header.Get("X-ClickHouse-Key") != "pw" {
		w.Header().Set("X-ClickHouse-Exception-Code", "516")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "Code: 516. DB::Exception: reader: Authentication failed: password is incorrect, or there is no user with such name. (AUTHENTICATION_FAILED) (version 25.8.1.1)\n")
		return
	}
	if f.fail != nil {
		if status, code, text := f.fail(statement); status != 0 {
			if code != "" {
				w.Header().Set("X-ClickHouse-Exception-Code", code)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, text)
			return
		}
	}
	line := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = w.Write(append(b, '\n'))
	}
	switch {
	case strings.Contains(statement, "FROM system.tables") && strings.Contains(statement, "concat(database"):
		names := fakeArray(q.Get("param_names"))
		dbs := map[string]bool{}
		for _, t := range f.tables {
			dbs[t.Database] = dbs[t.Database] || slices.Contains(names, t.fullName())
		}
		for _, t := range f.tables {
			if slices.Contains(names, t.fullName()) || strings.HasPrefix(t.Name, ".inner") && dbs[t.Database] {
				line(map[string]any{"database": t.Database, "name": t.Name, "engine": t.Engine, "uuid": t.UUID})
			}
		}
	case strings.Contains(statement, "FROM system.tables"):
		dbs := fakeArray(q.Get("param_databases"))
		for _, t := range f.tables {
			if len(dbs) == 0 || slices.Contains(dbs, t.Database) {
				line(t)
			}
		}
	case strings.Contains(statement, "FROM system.columns"):
		dbs := fakeArray(q.Get("param_databases"))
		for _, c := range f.columns {
			if len(dbs) == 0 || slices.Contains(dbs, c.Database) {
				line(c)
			}
		}
	case strings.Contains(statement, "now64(6)"):
		line(map[string]any{"bound": f.now})
	case strings.Contains(statement, "maxOrNull("):
		m := fakeFromRE.FindStringSubmatch(statement)
		line(map[string]any{"highest": f.highest[m[1]+"."+m[2]]})
	default:
		m := fakeFromRE.FindStringSubmatch(statement)
		if m == nil {
			f.t.Errorf("unexpected statement %s", statement)
			return
		}
		table := m[1] + "." + m[2]
		if f.denied[table] {
			w.Header().Set("X-ClickHouse-Exception-Code", "497")
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, "Code: 497. DB::Exception: reader: Not enough privileges. To execute this query, it's necessary to have the grant SELECT(id) ON %s. (ACCESS_DENIED)\n", table)
			return
		}
		if !strings.Contains(statement, "LIMIT 0") {
			f.reads = append(f.reads, fakeRead{statement: statement, params: q})
			for _, row := range f.rows[table] {
				if raw, ok := strings.CutPrefix(row, "RAW:"); ok {
					_, _ = io.WriteString(w, raw)
					continue
				}
				_, _ = io.WriteString(w, row+"\n")
			}
		}
	}
}

// serve starts the server and returns a kind that reaches it, and settings
// that name it.
func (f *fakeClickHouse) serve(t *testing.T) (Kind, map[string]any) {
	t.Helper()
	f.t = t
	server := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(server.Close)
	u, _ := url.Parse(server.URL)
	return &clickhouseKind{guard: Guard{AllowPrivate: true}},
		map[string]any{"host": u.Hostname(), "port": u.Port(), "user": "reader", "disable_tls": true}
}

// shopClickHouse is a server with one database, shop: orders, a
// ReplacingMergeTree by (toDate(updated_at), id) partitioned by region;
// events, a MergeTree; and a view, a materialized view and a Kafka table.
func shopClickHouse() *fakeClickHouse {
	rows := func(n string) *string { return &n }
	col := func(table, name, typ string, sorting, partition int) clickhouseColumn {
		return clickhouseColumn{Database: "shop", Table: table, Name: name, Type: typ, Sorting: sorting, Partition: partition}
	}
	return &fakeClickHouse{
		tables: []clickhouseTable{
			{Database: "shop", Name: "events", Engine: "MergeTree", TotalRows: rows("1200")},
			{Database: "shop", Name: "feed", Engine: "Kafka"},
			{Database: "shop", Name: "orders", Engine: "ReplicatedReplacingMergeTree", TotalRows: rows("3")},
			{Database: "shop", Name: "orders_mv", Engine: "MaterializedView"},
			{Database: "shop", Name: "recent", Engine: "View"},
		},
		columns: []clickhouseColumn{
			col("events", "id", "UInt64", 1, 0),
			col("events", "at", "DateTime64(3, 'UTC')", 0, 0),
			col("events", "kind", "LowCardinality(Nullable(String))", 0, 0),
			col("events", "seq", "Nullable(Int64)", 0, 0),
			{Database: "shop", Table: "events", Name: "doubled", Type: "UInt64", DefaultKind: "ALIAS"},
			col("events", "totals", "AggregateFunction(sum, UInt64)", 0, 0),
			col("orders", "id", "UInt64", 1, 0),
			col("orders", "region", "LowCardinality(String)", 0, 1),
			col("orders", "total", "Decimal(18, 2)", 0, 0),
			col("orders", "updated_at", "DateTime('Asia/Tokyo')", 1, 0),
			col("orders", "day", "Date", 0, 0),
			{Database: "shop", Table: "orders", Name: "note", Type: "String", DefaultKind: "EPHEMERAL"},
		},
		rows: map[string][]string{
			"shop.orders": {`{"id":"1","region":"eu","total":"10.50","updated_at":"2026-12-01T00:00:00Z","day":"2026-12-01"}`},
			"shop.events": {`{"id":"7","at":"2026-12-01T00:00:00.123Z","kind":null,"seq":"1"}`},
		},
		denied:  map[string]bool{},
		highest: map[string]*string{},
		now:     "1796652349525384",
	}
}

// viewsClickHouse is shopClickHouse with a view, recent, and daily, a
// materialized view without a TO table, whose rows its inner table, a
// SummingMergeTree, holds; orders_mv writes to a TO table.
func viewsClickHouse() *fakeClickHouse {
	f := shopClickHouse()
	f.tables = append(f.tables, clickhouseTable{Database: "shop", Name: "daily", Engine: "MaterializedView", UUID: "u-1"},
		clickhouseTable{Database: "shop", Name: ".inner_id.u-1", Engine: "SummingMergeTree", UUID: "u-2"})
	f.columns = append(f.columns, clickhouseColumn{Database: "shop", Table: "recent", Name: "id", Type: "UInt64"},
		clickhouseColumn{Database: "shop", Table: "daily", Name: "day", Type: "Date"},
		clickhouseColumn{Database: "shop", Table: ".inner_id.u-1", Name: "day", Type: "Date", Sorting: 1})
	return f
}

func chSource(t *testing.T, k Kind, settings map[string]any, change map[string]any) Source {
	t.Helper()
	s := map[string]any{}
	for key, v := range settings {
		s[key] = v
	}
	for key, v := range change {
		s[key] = v
	}
	if p, ok := s["port"].(string); ok {
		var n int
		_, _ = fmt.Sscan(p, &n)
		s["port"] = n
	}
	prepared, err := k.Prepare(Source{Settings: mustJSON(t, s), Secret: "pw"})
	if err != nil {
		t.Fatalf("Prepare(%v): %v", s, err)
	}
	return Source{Settings: prepared, Secret: "pw", Captures: everyCapture}
}

func TestClickHousePrepare(t *testing.T) {
	k := &clickhouseKind{}
	prepare := func(settings, secret string) (ClickHouseSettings, error) {
		raw, err := k.Prepare(Source{Settings: json.RawMessage(settings), Secret: secret})
		var s ClickHouseSettings
		if err == nil {
			err = json.Unmarshal(raw, &s)
		}
		return s, err
	}
	for _, tc := range []struct{ name, settings, host string }{
		{"a Cloud URL's host, port and TLS", `{"host":" https://abc.eu-west-1.aws.clickhouse.cloud:8443/play ","user":"u"}`, "abc.eu-west-1.aws.clickhouse.cloud:8443:false"},
		{"an http URL's no TLS and its port", `{"host":"http://ch.example.com","user":"u"}`, "ch.example.com:8123:true"},
		{"host:port", `{"host":"ch.example.com:9443","user":"u"}`, "ch.example.com:9443:false"},
		{"a set port over the URL's", `{"host":"https://ch.example.com:1234","port":8443,"user":"u"}`, "ch.example.com:8443:false"},
		{"a bare IPv6 address", `{"host":"2001:db8::1","user":"u"}`, "2001:db8::1:8443:false"},
		{"an IPv6 address in brackets with a port", `{"host":"[2001:db8::1]:8444","user":"u"}`, "2001:db8::1:8444:false"},
		{"8123 without TLS", `{"host":"ch.example.com","user":"u","disable_tls":true}`, "ch.example.com:8123:true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := prepare(tc.settings, "pw")
			if got := fmt.Sprintf("%s:%d:%v", s.Host, s.Port, s.DisableTLS); err != nil || got != tc.host {
				t.Fatalf("Prepare = %s, %v; want %s", got, err, tc.host)
			}
		})
	}
	// Names are trimmed and deduplicated; a blank cursor or key entry is dropped.
	s, err := prepare(`{"host":"ch.example.com","user":" u ","databases":[" shop ","shop","","my.db"],"tables":["shop.orders","my.db.t","shop.orders"],
		"cursor_columns":{" shop.orders ":" updated_at ","my.db.t":" "},"key_columns":{"my.db.t":[" id ",""," id"],"shop.orders":[]}}`, "pw")
	if err != nil || s.User != "u" || !slices.Equal(s.Databases, []string{"shop", "my.db"}) || !slices.Equal(s.Tables, []string{"shop.orders", "my.db.t"}) ||
		len(s.CursorColumns) != 1 || s.CursorColumns["shop.orders"] != "updated_at" || len(s.KeyColumns) != 1 || !slices.Equal(s.KeyColumns["my.db.t"], []string{"id"}) {
		t.Fatalf("Prepare = %+v, %v", s, err)
	}
	if s, err := prepare(`{"host":"ch.example.com","user":"u","cursor_columns":{"a.b":""},"key_columns":{"a.b":[" "]}}`, "pw"); err != nil || s.CursorColumns != nil || s.KeyColumns != nil {
		t.Fatalf("blank entries = %+v, %v", s, err)
	}
	for _, tc := range []struct{ name, settings, secret, want string }{
		{"malformed", `[]`, "pw", "malformed"},
		{"no host", `{"user":"u"}`, "pw", "host name"},
		{"a path in the host", `{"host":"ch.example.com/x","user":"u"}`, "pw", "host name"},
		{"another scheme", `{"host":"tcp://ch.example.com","user":"u"}`, "pw", "https:// URL"},
		{"a colon that is no port", `{"host":"ch:example","user":"u"}`, "pw", "host name"},
		{"no user", `{"host":"ch.example.com"}`, "pw", "enter the ClickHouse user"},
		{"no password", `{"host":"ch.example.com","user":"u"}`, "", "password"},
		{"a port out of range", `{"host":"ch.example.com","user":"u","port":70000}`, "pw", "between 1 and 65535"},
		{"a CA that is no PEM", `{"host":"ch.example.com","user":"u","ca":"nope"}`, "pw", "not a PEM"},
		{"ClickHouse's own database", `{"host":"ch.example.com","user":"u","databases":["system"]}`, "pw", "ClickHouse's own"},
		{"a table without its database", `{"host":"ch.example.com","user":"u","tables":["orders"]}`, "pw", "DATABASE.TABLE"},
		{"a table with an empty name", `{"host":"ch.example.com","user":"u","tables":["shop."]}`, "pw", "DATABASE.TABLE"},
		{"a table outside the databases", `{"host":"ch.example.com","user":"u","databases":["shop"],"tables":["hr.people"]}`, "pw", "not chosen"},
		{"a table named only by a dotted database", `{"host":"ch.example.com","user":"u","databases":["my.db"],"tables":["my.db."]}`, "pw", "DATABASE.TABLE"},
		{"a cursor of an unchosen table", `{"host":"ch.example.com","user":"u","tables":["shop.orders"],"cursor_columns":{"shop.events":"at"}}`, "pw", "cursor column at names table shop.events, which is not chosen"},
		{"a cursor of a table without its database", `{"host":"ch.example.com","user":"u","cursor_columns":{"events":"at"}}`, "pw", "DATABASE.TABLE"},
		{"keys of an unchosen table", `{"host":"ch.example.com","user":"u","tables":["shop.orders"],"key_columns":{"shop.events":["id"]}}`, "pw", "key columns id names table shop.events"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := prepare(tc.settings, tc.secret)
			var inv *InvalidError
			if !errors.As(err, &inv) || !strings.Contains(inv.Message, tc.want) {
				t.Fatalf("Prepare = %v, want an InvalidError saying %q", err, tc.want)
			}
		})
	}
}

// A password kept for one server, port, TLS setting or CA is never sent to another.
func TestClickHouseTarget(t *testing.T) {
	k := &clickhouseKind{}
	target := func(s string) string {
		got, err := k.Target(json.RawMessage(s))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := target(`{"host":"a.example.com","port":8443,"user":"u","databases":["x"]}`)
	if target(`{"host":"a.example.com","port":8443,"user":"v","tables":["x.y"]}`) != base {
		t.Fatal("the user and scope changed the target")
	}
	for _, other := range []string{`{"host":"b.example.com","port":8443}`, `{"host":"a.example.com","port":9443}`,
		`{"host":"a.example.com","port":8443,"disable_tls":true}`, `{"host":"a.example.com","port":8443,"ca":"x"}`} {
		if target(other) == base {
			t.Fatalf("%s has the same target", other)
		}
	}
	if _, err := k.Target(json.RawMessage(`[`)); err == nil {
		t.Fatal("Target read malformed settings")
	}
	if k.Hint("pw") != "password set" || k.Name() != "clickhouse" || k.DisplayName() != "ClickHouse" {
		t.Fatal("name, display name or hint")
	}
}

func TestClickHouseDiscover(t *testing.T) {
	ctx := context.Background()
	t.Run("lists tables, views, keys, columns and what it can't read", func(t *testing.T) {
		f := viewsClickHouse()
		f.tables = append(f.tables, clickhouseTable{Database: "shop", Name: "secret", Engine: "MergeTree"})
		f.columns = append(f.columns, clickhouseColumn{Database: "shop", Table: "secret", Name: "id", Type: "UInt64"},
			clickhouseColumn{Database: "shop", Table: "unlisted", Name: "id", Type: "UInt64"})
		f.denied["shop.secret"] = true
		k, settings := f.serve(t)
		d, err := k.Discover(ctx, chSource(t, k, settings, map[string]any{"databases": []string{"shop", "missing"}}))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tbl := range d.Tables {
			names = append(names, tbl.Name)
		}
		if !slices.Equal(names, []string{"shop.daily", "shop.events", "shop.orders", "shop.recent"}) {
			t.Fatalf("tables = %v", names)
		}
		daily, events, orders, recent := d.Tables[0], d.Tables[1], d.Tables[2], d.Tables[3]
		// A view's rows have no key; a materialized view's are its inner
		// table's, read under FINAL, keyed by that table's sorting key.
		if !slices.Equal(daily.PrimaryKey, []string{"day"}) || len(recent.PrimaryKey) != 0 || !reflect.DeepEqual(daily.Columns, []Column{{Name: "day", Type: "Date"}}) {
			t.Fatalf("views = %+v, %+v", daily, recent)
		}
		// A MergeTree's ORDER BY is no key; a ReplacingMergeTree's sorting
		// and partition key columns are, under FINAL.
		if len(events.PrimaryKey) != 0 || !slices.Equal(orders.PrimaryKey, []string{"id", "region", "updated_at"}) {
			t.Fatalf("keys = %v, %v", events.PrimaryKey, orders.PrimaryKey)
		}
		if *events.EstimatedRows != 1200 || *orders.EstimatedRows != 3 {
			t.Fatalf("estimates = %d, %d", *events.EstimatedRows, *orders.EstimatedRows)
		}
		want := []Column{{Name: "id", Type: "UInt64"}, {Name: "at", Type: "DateTime64(3, 'UTC')"},
			{Name: "kind", Type: "LowCardinality(Nullable(String))", Nullable: true}, {Name: "seq", Type: "Nullable(Int64)", Nullable: true}}
		if !reflect.DeepEqual(events.Columns, want) {
			t.Fatalf("events columns = %+v", events.Columns)
		}
		wantUnavailable := []Unavailable{
			{Name: "missing", Reason: "no table the user can see; check its name and grant the user SELECT on it (GRANT SELECT ON `missing`.* TO …)"},
			{Name: "shop.events.totals", Reason: "an aggregate function's state, which holds no value until merged"},
			{Name: "shop.feed", Reason: "a Kafka table, which Helix doesn't read"},
			{Name: "shop.orders_mv", Reason: "a materialized view whose rows are in its TO table, which Helix reads, or in an inner table this user can't see"},
			{Name: "shop.secret", Reason: "the user may not SELECT from it"},
		}
		if !slices.Equal(d.Unavailable, wantUnavailable) {
			t.Fatalf("unavailable = %+v", d.Unavailable)
		}
	})
	// A materialized view's cursor column is checked against its inner
	// table's key, which keeps its rows unique under FINAL.
	t.Run("a materialized view's cursor column on its inner table's key", func(t *testing.T) {
		f := viewsClickHouse()
		k, settings := f.serve(t)
		d, err := k.Discover(ctx, chSource(t, k, settings, map[string]any{"cursor_columns": map[string]string{"shop.daily": "day"}}))
		if err != nil || len(d.Warnings) != 0 {
			t.Fatalf("Discover = %+v, %v", d, err)
		}
	})
	// A view over a table since dropped, or a parameterized view, fails
	// its SELECT: it is unavailable with ClickHouse's words, at a test and
	// at a sync's discovery, and every other table still reads.
	for _, tc := range []struct{ name, code, body, reason string }{
		{"a view over a dropped table", "60", "Code: 60. DB::Exception: Table shop.gone does not exist. (UNKNOWN_TABLE) (version 25.8.1.1)",
			"a view ClickHouse can't read: Table shop.gone does not exist"},
		{"a parameterized view", "456", "Code: 456. DB::Exception: Substitution `since` is not set. (UNKNOWN_QUERY_PARAMETER)",
			"a view ClickHouse can't read: Substitution `since` is not set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := viewsClickHouse()
			f.denied["shop.events"] = true
			f.fail = func(statement string) (int, string, string) {
				if strings.Contains(statement, "FROM `shop`.`recent` LIMIT 0") {
					return http.StatusNotFound, tc.code, tc.body
				}
				return 0, "", ""
			}
			k, settings := f.serve(t)
			d, err := k.Discover(ctx, chSource(t, k, settings, nil))
			if err != nil {
				t.Fatal(err)
			}
			if names := tableNames(d); !slices.Equal(names, []string{"shop.daily", "shop.orders"}) {
				t.Fatalf("tables = %v", names)
			}
			if !slices.Contains(d.Unavailable, Unavailable{Name: "shop.recent", Reason: tc.reason}) {
				t.Fatalf("unavailable = %+v", d.Unavailable)
			}
			// A sync's discovery reads no row of a table, only of its views.
			src := chSource(t, k, settings, nil)
			src.ForSync = true
			if d, err = k.Discover(ctx, src); err != nil {
				t.Fatal(err)
			}
			if names := tableNames(d); !slices.Equal(names, []string{"shop.daily", "shop.events", "shop.orders"}) ||
				!slices.Contains(d.Unavailable, Unavailable{Name: "shop.recent", Reason: tc.reason}) {
				t.Fatalf("a sync's discovery = %v, %+v", names, d.Unavailable)
			}
		})
	}
	// A refusal that may pass, a busy server or a limit, says nothing of
	// the view: the discovery fails as the read would, and is retried.
	for _, tc := range []struct{ name, code, body string }{
		{"a busy server", "202", "Code: 202. DB::Exception: Too many simultaneous queries. Maximum: 100. (TOO_MANY_SIMULTANEOUS_QUERIES)"},
		{"a limit", "159", "Code: 159. DB::Exception: Timeout exceeded: elapsed 30.1 seconds, maximum: 30. (TIMEOUT_EXCEEDED)"},
	} {
		t.Run("a view's probe meets "+tc.name, func(t *testing.T) {
			f := viewsClickHouse()
			f.fail = func(statement string) (int, string, string) {
				if strings.Contains(statement, "FROM `shop`.`recent` LIMIT 0") {
					return http.StatusInternalServerError, tc.code, tc.body
				}
				return 0, "", ""
			}
			k, settings := f.serve(t)
			src := chSource(t, k, settings, nil)
			src.ForSync = true
			d, err := k.Discover(ctx, src)
			var refusal *RefusedError
			if !errors.As(err, &refusal) {
				t.Fatalf("Discover = %+v, %v; want a refusal", d, err)
			}
		})
	}
	// A sync's view probes share a budget: a view slow to plan is left to
	// its read, and the discovery still lists it.
	t.Run("a sync's view probes run out of time", func(t *testing.T) {
		defer func(was time.Duration) { clickhouseSyncProbeTime = was }(clickhouseSyncProbeTime)
		clickhouseSyncProbeTime = 50 * time.Millisecond
		f := viewsClickHouse()
		f.fail = func(statement string) (int, string, string) {
			if strings.Contains(statement, "FROM `shop`.`recent` LIMIT 0") {
				time.Sleep(300 * time.Millisecond)
			}
			return 0, "", ""
		}
		k, settings := f.serve(t)
		src := chSource(t, k, settings, nil)
		src.ForSync = true
		d, err := k.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		if names := tableNames(d); !slices.Equal(names, []string{"shop.daily", "shop.events", "shop.orders", "shop.recent"}) {
			t.Fatalf("tables = %v, unavailable = %+v", names, d.Unavailable)
		}
	})
	t.Run("a sync's discovery reads no table", func(t *testing.T) {
		f := shopClickHouse()
		f.denied["shop.events"] = true
		k, settings := f.serve(t)
		src := chSource(t, k, settings, nil)
		src.ForSync = true
		d, err := k.Discover(ctx, src)
		if err != nil || len(d.Tables) != 2 || len(d.Warnings) != 0 {
			t.Fatalf("Discover = %+v, %v", d, err)
		}
	})
	t.Run("named key columns, and a cursor column off the sorting key", func(t *testing.T) {
		f := shopClickHouse()
		k, settings := f.serve(t)
		d, err := k.Discover(ctx, chSource(t, k, settings, map[string]any{
			"key_columns":    map[string][]string{"shop.events": {"id", "at"}},
			"cursor_columns": map[string]string{"shop.events": "at", "shop.orders": "updated_at"},
		}))
		if err != nil || !slices.Equal(d.Tables[0].PrimaryKey, []string{"id", "at"}) {
			t.Fatalf("Discover = %+v, %v", d, err)
		}
		if !slices.Equal(d.Warnings, []string{"cursor column at of table shop.events is in neither its sorting key nor its partition key, so each change read scans the whole table"}) {
			t.Fatalf("warnings = %v", d.Warnings)
		}
	})
	for _, tc := range []struct {
		name   string
		change map[string]any
		want   string
	}{
		{"a chosen table it can't read", map[string]any{"tables": []string{"shop.orders_mv"}}, `table "shop.orders_mv" is not in this database, or the user cannot read it`},
		{"keys of a missing table", map[string]any{"key_columns": map[string][]string{"shop.nope": {"id"}}}, "key columns name table shop.nope"},
		{"a missing key column", map[string]any{"key_columns": map[string][]string{"shop.events": {"nope"}}}, "table shop.events has no column nope to use in its key"},
		{"a cursor of a missing table", map[string]any{"cursor_columns": map[string]string{"shop.nope": "at"}}, "cursor column at names table shop.nope"},
		{"a missing cursor column", map[string]any{"cursor_columns": map[string]string{"shop.orders": "nope"}}, "table shop.orders has no column nope"},
		{"a cursor column it can't compare", map[string]any{"cursor_columns": map[string]string{"shop.orders": "total"}}, "is Decimal(18, 2); choose a DateTime"},
		{"a cursor of a keyless table", map[string]any{"cursor_columns": map[string]string{"shop.events": "at"}}, "table shop.events has no key ClickHouse keeps unique"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := shopClickHouse()
			k, settings := f.serve(t)
			_, err := k.Discover(ctx, chSource(t, k, settings, tc.change))
			var inv *InvalidError
			if !errors.As(err, &inv) || !strings.Contains(inv.Message, tc.want) {
				t.Fatalf("Discover = %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("a user that can't read system.tables", func(t *testing.T) {
		f := shopClickHouse()
		f.fail = func(statement string) (int, string, string) {
			if strings.Contains(statement, "system.tables") {
				return http.StatusForbidden, "497", "Code: 497. DB::Exception: reader: Not enough privileges. To execute this query, it's necessary to have the grant SELECT(database, name) ON system.tables. (ACCESS_DENIED)"
			}
			return 0, "", ""
		}
		k, settings := f.serve(t)
		_, err := k.Discover(ctx, chSource(t, k, settings, nil))
		var ref *RefusedError
		if !errors.As(err, &ref) || !strings.Contains(ref.Message, "grant the user SELECT on them") || !strings.Contains(ref.Message, "ON system.tables") {
			t.Fatalf("Discover = %v", err)
		}
	})
	t.Run("a probe that fails otherwise fails the test", func(t *testing.T) {
		f := shopClickHouse()
		f.fail = func(statement string) (int, string, string) {
			if strings.Contains(statement, "LIMIT 0") {
				return http.StatusInternalServerError, "241", "Code: 241. DB::Exception: Memory limit exceeded. (MEMORY_LIMIT_EXCEEDED)"
			}
			return 0, "", ""
		}
		k, settings := f.serve(t)
		if _, err := k.Discover(ctx, chSource(t, k, settings, nil)); err == nil || !strings.Contains(err.Error(), "limit of the user's settings profile") {
			t.Fatalf("Discover = %v", err)
		}
	})
}

func TestClickHouseRefusals(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, code, body, want string
		status                 int
		auth                   bool
	}{
		{"a wrong password", "516", "Code: 516. DB::Exception: u: Authentication failed. (AUTHENTICATION_FAILED)", "ClickHouse rejected the user and password", 403, true},
		{"an unknown user", "192", "Code: 192. DB::Exception: Unknown user u. (UNKNOWN_USER)", "rejected the user and password", 403, true},
		{"401 without a code", "", "Unauthorized", "rejected the user and password", 401, true},
		{"an address the user may not connect from", "195", "Code: 195. DB::Exception: Connections from 1.2.3.4 are not allowed. (IP_ADDRESS_NOT_ALLOWED)", "HOST setting", 403, false},
		{"an unknown database", "81", "Code: 81. DB::Exception: Database nope does not exist. (UNKNOWN_DATABASE) (version 25.8.1.1)", "ClickHouse: Database nope does not exist; check the database's name", 404, false},
		{"an unknown table", "60", "Code: 60. DB::Exception: Table shop.x does not exist. (UNKNOWN_TABLE)", "ClickHouse: Table shop.x does not exist; check the table's name", 404, false},
		{"readonly = 1", "164", "Code: 164. DB::Exception: Cannot modify 'limit' setting in readonly mode. (READONLY)", "readonly = 2", 500, false},
		{"a settings constraint", "452", "Code: 452. DB::Exception: Setting limit should not be changed. (SETTING_CONSTRAINT_VIOLATION)", "refuses a setting Helix sends: Setting limit should not be changed", 500, false},
		{"an old server", "115", "Code: 115. DB::Exception: Unknown setting output_format_json_validate_utf8. (UNKNOWN_SETTING)", "too old for Helix", 500, false},
		{"a limit", "159", "Code: 159. DB::Exception: Timeout exceeded. (TIMEOUT_EXCEEDED)", "stopped the read at a limit", 500, false},
		{"another error", "62", "Code: 62. DB::Exception: Syntax error. (SYNTAX_ERROR)", "ClickHouse refused a query: Syntax error", 400, false},
		{"a service waking", "", "<html>503</html>", "ClickHouse is unavailable (HTTP 503)", 503, false},
		{"something that isn't ClickHouse", "", "nope", "ClickHouse refused the request (HTTP 404); check the host and port", 404, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := shopClickHouse()
			f.fail = func(string) (int, string, string) { return tc.status, tc.code, tc.body }
			k, settings := f.serve(t)
			_, err := k.Discover(ctx, chSource(t, k, settings, nil))
			var ref *RefusedError
			var auth *AuthError
			if !errors.As(err, &ref) || !strings.Contains(ref.Message, tc.want) || errors.As(err, &auth) != tc.auth {
				t.Fatalf("Discover = %v, want %q (credential rejected: %v)", err, tc.want, tc.auth)
			}
			if strings.Contains(ref.Message, "pw") {
				t.Fatalf("the message carries the password: %s", ref.Message)
			}
		})
	}
	t.Run("a wrong password is the credential's", func(t *testing.T) {
		f := shopClickHouse()
		k, settings := f.serve(t)
		src := chSource(t, k, settings, nil)
		src.Secret = "wrong"
		_, err := k.Sync(ctx, src, Table{Name: "shop.orders"}, &mysqlRawRows{})
		var auth *AuthError
		if !errors.As(err, &auth) || auth.Provider != "ClickHouse" {
			t.Fatalf("Sync = %v", err)
		}
	})
	t.Run("a private host", func(t *testing.T) {
		k := &clickhouseKind{}
		_, err := k.Discover(ctx, chSource(t, k, map[string]any{"host": "127.0.0.1", "user": "reader"}, nil))
		var inv *InvalidError
		if !errors.As(err, &inv) || !strings.Contains(inv.Message, "not on the public internet") {
			t.Fatalf("Discover = %v", err)
		}
	})
	t.Run("a host that refuses the connection", func(t *testing.T) {
		server := httptest.NewServer(http.NotFoundHandler())
		u, _ := url.Parse(server.URL)
		server.Close()
		k := &clickhouseKind{guard: Guard{AllowPrivate: true}}
		_, err := k.Discover(ctx, chSource(t, k, map[string]any{"host": u.Hostname(), "port": u.Port(), "user": "reader", "disable_tls": true}, nil))
		var ref *RefusedError
		if !errors.As(err, &ref) || !strings.Contains(ref.Message, "could not connect") {
			t.Fatalf("Discover = %v", err)
		}
	})
	t.Run("a cancelled read is the context's", func(t *testing.T) {
		f := shopClickHouse()
		k, settings := f.serve(t)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := k.Discover(cancelled, chSource(t, k, settings, nil)); !errors.Is(err, context.Canceled) {
			t.Fatalf("Discover = %v", err)
		}
	})
}

// TLS is verified against the system roots plus the settings' CA; TLS on a
// port that answers without it says which port to use.
func TestClickHouseTLS(t *testing.T) {
	ctx := context.Background()
	f := shopClickHouse()
	f.t = t
	server := httptest.NewTLSServer(http.HandlerFunc(f.handler))
	t.Cleanup(server.Close)
	u, _ := url.Parse(server.URL)
	k := &clickhouseKind{guard: Guard{AllowPrivate: true}}
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	settings := map[string]any{"host": u.Hostname(), "port": u.Port(), "user": "reader"}
	if d, err := k.Discover(ctx, chSource(t, k, settings, map[string]any{"ca": ca})); err != nil || len(d.Tables) != 2 {
		t.Fatalf("Discover with the CA = %+v, %v", d, err)
	}
	var ref *RefusedError
	if _, err := k.Discover(ctx, chSource(t, k, settings, nil)); !errors.As(err, &ref) || !strings.HasPrefix(ref.Message, "TLS verification failed") {
		t.Fatalf("Discover without the CA = %v", err)
	}
	plain, plainSettings := shopClickHouse().serve(t)
	plainSettings["disable_tls"] = false
	if _, err := plain.Discover(ctx, chSource(t, plain, plainSettings, nil)); !errors.As(err, &ref) || !strings.Contains(ref.Message, "answers without TLS") {
		t.Fatalf("Discover of a port without TLS = %v", err)
	}
}

func TestClickHouseSync(t *testing.T) {
	ctx := context.Background()
	t.Run("reads a merging engine's table with FINAL, its columns quoted", func(t *testing.T) {
		f := shopClickHouse()
		k, settings := f.serve(t)
		src := chSource(t, k, settings, nil)
		d, err := k.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		f.reads = nil
		var w mysqlRawRows
		if _, err := k.Sync(ctx, src, d.Tables[1], &w); err != nil {
			t.Fatal(err)
		}
		if len(f.reads) != 1 || f.reads[0].statement != "SELECT `id`, `region`, `total`, `updated_at`, `day` FROM `shop`.`orders` FINAL FORMAT JSONEachRow" {
			t.Fatalf("reads = %+v", f.reads)
		}
		if len(w.rows) != 1 || string(w.rows[0]) != f.rows["shop.orders"][0] {
			t.Fatalf("rows = %s", w.rows)
		}
		f.reads = nil
		if _, err := k.Sync(ctx, src, d.Tables[0], &w); err != nil || !strings.HasSuffix(f.reads[0].statement, "FROM `shop`.`events` FORMAT JSONEachRow") {
			t.Fatalf("Sync = %v, reads = %+v", err, f.reads)
		}
	})
	t.Run("asks again when the connection drops before the answer", func(t *testing.T) {
		noBackoff(t)
		f := shopClickHouse()
		f.t = t
		var mu sync.Mutex
		dropped := map[string]bool{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			statement, _ := io.ReadAll(r.Body)
			mu.Lock()
			first := !dropped[string(statement)]
			dropped[string(statement)] = true
			mu.Unlock()
			if first {
				panic(http.ErrAbortHandler)
			}
			r.Body = io.NopCloser(bytes.NewReader(statement))
			f.handler(w, r)
		}))
		t.Cleanup(server.Close)
		u, _ := url.Parse(server.URL)
		k := &clickhouseKind{guard: Guard{AllowPrivate: true}}
		src := chSource(t, k, map[string]any{"host": u.Hostname(), "port": u.Port(), "user": "reader", "disable_tls": true}, nil)
		d, err := k.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		var w mysqlRawRows
		if _, err := k.Sync(ctx, src, d.Tables[1], &w); err != nil || len(w.rows) != 1 || string(w.rows[0]) != f.rows["shop.orders"][0] {
			t.Fatalf("rows = %s, %v", w.rows, err)
		}
	})
	t.Run("reads a view as it is, and a materialized view as its inner table", func(t *testing.T) {
		f := viewsClickHouse()
		k, settings := f.serve(t)
		src := chSource(t, k, settings, nil)
		d, err := k.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		f.reads = nil
		for _, table := range []Table{d.Tables[0], d.Tables[3]} {
			if _, err := k.Sync(ctx, src, table, &mysqlRawRows{}); err != nil {
				t.Fatal(err)
			}
		}
		if len(f.reads) != 2 || f.reads[0].statement != "SELECT `day` FROM `shop`.`daily` FINAL FORMAT JSONEachRow" ||
			f.reads[1].statement != "SELECT `id` FROM `shop`.`recent` FORMAT JSONEachRow" {
			t.Fatalf("reads = %+v", f.reads)
		}
	})
	t.Run("a table gone since its discovery", func(t *testing.T) {
		f := shopClickHouse()
		k, settings := f.serve(t)
		_, err := k.Sync(ctx, chSource(t, k, settings, nil), Table{Name: "shop.gone", Columns: []Column{{Name: "id"}}}, &mysqlRawRows{})
		var ref *RefusedError
		if !errors.As(err, &ref) || ref.Message != "table shop.gone is no longer in ClickHouse, or the user can't see it" {
			t.Fatalf("Sync = %v", err)
		}
	})
	t.Run("a name that needs escaping", func(t *testing.T) {
		if got := clickhouseIdentifier("a`b\\c"); got != "`a\\`b\\\\c`" {
			t.Fatalf("identifier = %s", got)
		}
		if got := clickhouseArray([]string{"it's", "a\\b", "t\tn\nr\r0\x00"}); got != `['it\'s','a\\b','t\tn\nr\r0\0']` {
			t.Fatalf("array = %s", got)
		}
	})
	// A stream that fails after its first rows, stops short or carries a
	// row past the limit is an error, never a table read in part.
	for _, tc := range []struct{ name, body, want string }{
		{"an error after the first rows", "{\"id\":\"1\"}\n\n__exception__\ntag\nCode: 241. DB::Exception: Memory limit exceeded. (MEMORY_LIMIT_EXCEEDED)\n12 tag\n__exception__\n", "stopped the read at a limit"},
		{"an error in older servers' words", "{\"id\":\"1\"}\nCode: 159. DB::Exception: Timeout exceeded: elapsed 30 seconds. (TIMEOUT_EXCEEDED)\n", "stopped the read at a limit"},
		{"a row cut short", "{\"id\":\"1\"}\n{\"id\":", "stopped short"},
		{"an answer without its last newline", "{\"id\":\"1\"}", "stopped short"},
		{"a line that is no row", "{\"id\":\"1\"}\nnot json\n", "stopped short"},
		{"a row over the limit", "{\"id\":\"" + strings.Repeat("x", 200) + "\"}\n", "over 128 bytes of JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func(max int) { clickhouseMaxRow = max }(clickhouseMaxRow)
			clickhouseMaxRow = 128
			f := shopClickHouse()
			f.rows["shop.orders"] = []string{"RAW:" + tc.body}
			k, settings := f.serve(t)
			var w mysqlRawRows
			_, err := k.Sync(ctx, chSource(t, k, settings, nil), Table{Name: "shop.orders", Columns: []Column{{Name: "id"}}}, &w)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Sync = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestClickHouseHelpers(t *testing.T) {
	for typ, want := range map[string]string{
		"DateTime": clickhouseCursorTime, "DateTime('UTC')": clickhouseCursorTime, "Nullable(DateTime64(6, 'Asia/Tokyo'))": clickhouseCursorTime,
		"Date": clickhouseCursorDate, "LowCardinality(Nullable(Date32))": clickhouseCursorDate,
		"UInt64": clickhouseCursorInt, "Int256": clickhouseCursorInt, "Nullable(Int8)": clickhouseCursorInt,
		"Int": "", "Float64": "", "String": "", "Decimal(18, 2)": "", "Array(DateTime)": "", "DateTimeX": "",
	} {
		if got := clickhouseCursorKind(typ); got != want {
			t.Errorf("clickhouseCursorKind(%s) = %q, want %q", typ, got, want)
		}
	}
	for engine, want := range map[string]string{
		"MergeTree": "plain", "ReplicatedMergeTree": "plain", "SharedMergeTree": "plain", "Distributed": "plain", "Log": "plain", "Memory": "plain",
		"ReplacingMergeTree": "final", "SharedReplacingMergeTree": "final", "VersionedCollapsingMergeTree": "final",
		"SummingMergeTree": "final", "ReplicatedAggregatingMergeTree": "final", "CoalescingMergeTree": "final",
		"View": "plain", "MaterializedView": "", "Kafka": "", "Dictionary": "", "Replacing": "",
	} {
		if got, _ := clickhouseReads(engine); got != want {
			t.Errorf("clickhouseReads(%s) = %q, want %q", engine, got, want)
		}
	}
	for body, want := range map[string]string{
		"Code: 81. DB::Exception: Database x does not exist. (UNKNOWN_DATABASE) (version 25.8.1.1 (official build))\n": "Database x does not exist",
		"garbage":                "garbage",
		strings.Repeat("y", 400): strings.Repeat("y", 300) + "…",
	} {
		if got := clickhouseSays(body); got != want {
			t.Errorf("clickhouseSays(%.30q) = %q, want %q", body, got, want)
		}
	}
}

func TestClickHouseChanges(t *testing.T) {
	ctx := context.Background()
	// orders follows a DateTime, events a named key and its integer seq,
	// and a table with no cursor column is read in full.
	setup := func(t *testing.T) (*fakeClickHouse, ChangeReader, Source, []Table) {
		t.Helper()
		f := shopClickHouse()
		f.columns = append(f.columns, clickhouseColumn{Database: "shop", Table: "orders", Name: "booked", Type: "Date"})
		k, settings := f.serve(t)
		src := chSource(t, k, settings, map[string]any{
			"key_columns":    map[string][]string{"shop.events": {"id"}},
			"cursor_columns": map[string]string{"shop.orders": "updated_at", "shop.events": "seq"},
		})
		src.ForSync = true
		d, err := k.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		return f, k.(ChangeReader), src, d.Tables
	}
	cursorOf := func(t *testing.T, raw json.RawMessage) clickhouseCursors {
		t.Helper()
		var c clickhouseCursors
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	t.Run("follows tables with a cursor column on plans that allow it", func(t *testing.T) {
		_, r, src, _ := setup(t)
		if r.Capture(src, "shop.orders") != CaptureCursor || r.Capture(src, "shop.other") != CaptureFull {
			t.Fatal("Capture")
		}
		src.Captures = []Capture{CaptureFull}
		if r.Capture(src, "shop.orders") != CaptureFull {
			t.Fatal("Capture without cursor capture")
		}
	})
	t.Run("starts at the server's clock and the column's highest value", func(t *testing.T) {
		f, r, src, tables := setup(t)
		f.highest["shop.events"] = nil
		start, err := r.Start(ctx, src, tables)
		if err != nil {
			t.Fatal(err)
		}
		got := cursorOf(t, start.Cursor)
		want := map[string]clickhouseColumnCursor{
			"shop.orders": {Column: "updated_at", Kind: clickhouseCursorTime, After: f.now},
			"shop.events": {Column: "seq", Kind: clickhouseCursorInt},
		}
		if len(got.Tables) != 2 || got.Tables["shop.orders"] != want["shop.orders"] || got.Tables["shop.events"] != want["shop.events"] || len(f.reads) != 0 {
			t.Fatalf("cursor = %+v, reads = %+v", got, f.reads)
		}
	})
	t.Run("reads rows past the cursor with FINAL where the engine merges", func(t *testing.T) {
		f, r, src, tables := setup(t)
		seven := "7"
		f.highest["shop.events"] = &seven
		prev := mustJSON(t, clickhouseCursors{Tables: map[string]clickhouseColumnCursor{
			"shop.orders": {Column: "updated_at", Kind: clickhouseCursorTime, After: "1700000000000000"},
			"shop.events": {Column: "seq", Kind: clickhouseCursorInt, After: "3"},
		}})
		var w cursorChanges
		next, err := r.Changes(ctx, src, tables, prev, &w)
		if err != nil {
			t.Fatal(err)
		}
		if len(f.reads) != 2 {
			t.Fatalf("reads = %+v", f.reads)
		}
		byTable := map[string]fakeRead{}
		for _, read := range f.reads {
			byTable[fakeFromRE.FindStringSubmatch(read.statement)[2]] = read
		}
		orders, events := byTable["orders"], byTable["events"]
		if !strings.Contains(orders.statement, "FROM `shop`.`orders` FINAL WHERE `updated_at` >= fromUnixTimestamp64Micro({after:Int64}) FORMAT") ||
			orders.params.Get("param_after") != "1700000000000000" {
			t.Fatalf("orders read = %+v", orders)
		}
		if !strings.Contains(events.statement, "FROM `shop`.`events` WHERE `seq` > {after:Int64} FORMAT") || events.params.Get("param_after") != "3" {
			t.Fatalf("events read = %+v", events)
		}
		if len(w.upserts["shop.orders"]) != 1 || len(w.upserts["shop.events"]) != 1 || len(w.resets) != 0 {
			t.Fatalf("changes = %+v, resets = %v", w.upserts, w.resets)
		}
		got := cursorOf(t, next)
		if got.Tables["shop.orders"].After != f.now || got.Tables["shop.events"].After != "7" {
			t.Fatalf("next = %+v", got)
		}
		// A table the sync then reads in full is asked nothing, and its next read
		// starts where this one's does.
		if got := nextReadInFull(t, r, src, tables, prev); got != string(next) || len(f.reads) != 2 {
			t.Fatalf("read in full: next = %s, reads = %+v", got, f.reads)
		}
	})
	t.Run("a date cursor reads from the day before, and an empty integer cursor every row", func(t *testing.T) {
		f, r, src, tables := setup(t)
		var s ClickHouseSettings
		_ = json.Unmarshal(src.Settings, &s)
		s.CursorColumns["shop.orders"] = "booked"
		src.Settings = mustJSON(t, s)
		prev := mustJSON(t, clickhouseCursors{Tables: map[string]clickhouseColumnCursor{
			"shop.orders": {Column: "booked", Kind: clickhouseCursorDate, After: "1700000000000000"},
			"shop.events": {Column: "seq", Kind: clickhouseCursorInt},
		}})
		var w cursorChanges
		if _, err := r.Changes(ctx, src, tables, prev, &w); err != nil {
			t.Fatal(err)
		}
		var statements []string
		for _, read := range f.reads {
			statements = append(statements, read.statement)
		}
		joined := strings.Join(statements, "\n")
		if !strings.Contains(joined, "WHERE `booked` >= subtractDays(toDate(fromUnixTimestamp64Micro({after:Int64}, 'UTC'), 'UTC'), 1)") ||
			!strings.Contains(joined, "WHERE `seq` IS NOT NULL") {
			t.Fatalf("reads = %s", joined)
		}
	})
	t.Run("reads a table in full when its cursor can't be followed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			prev clickhouseColumnCursor
		}{
			{"new to the cursor", clickhouseColumnCursor{}},
			{"another column", clickhouseColumnCursor{Column: "at", Kind: clickhouseCursorTime, After: "1"}},
			{"another kind", clickhouseColumnCursor{Column: "updated_at", Kind: clickhouseCursorInt, After: "1"}},
			{"an unreadable bound", clickhouseColumnCursor{Column: "updated_at", Kind: clickhouseCursorTime, After: "yesterday"}},
			{"no bound", clickhouseColumnCursor{Column: "updated_at", Kind: clickhouseCursorTime}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f, r, src, tables := setup(t)
				cursors := map[string]clickhouseColumnCursor{"shop.events": {Column: "seq", Kind: clickhouseCursorInt, After: "1"}}
				if tc.prev.Column != "" || tc.prev.Kind != "" {
					cursors["shop.orders"] = tc.prev
				}
				var w cursorChanges
				if _, err := r.Changes(ctx, src, tables, mustJSON(t, clickhouseCursors{Tables: cursors}), &w); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(w.resets, []string{"shop.orders"}) || len(f.reads) != 1 {
					t.Fatalf("resets = %v, reads = %+v", w.resets, f.reads)
				}
			})
		}
	})
	t.Run("a keyless table is read in full", func(t *testing.T) {
		_, r, src, tables := setup(t)
		tables[0].PrimaryKey = nil // events
		var w cursorChanges
		prev := mustJSON(t, clickhouseCursors{Tables: map[string]clickhouseColumnCursor{
			"shop.orders": {Column: "updated_at", Kind: clickhouseCursorTime, After: "1"},
			"shop.events": {Column: "seq", Kind: clickhouseCursorInt, After: "1"},
		}})
		if _, err := r.Changes(ctx, src, tables, prev, &w); err != nil || !slices.Equal(w.resets, []string{"shop.events"}) {
			t.Fatalf("Changes = %v, resets = %v", err, w.resets)
		}
	})
	t.Run("an unreadable cursor asks for a full read", func(t *testing.T) {
		_, r, src, tables := setup(t)
		if _, err := r.Changes(ctx, src, tables, json.RawMessage(`[`), &cursorChanges{}); !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("Changes = %v", err)
		}
	})
	t.Run("a table gone, or a cursor column that changed type", func(t *testing.T) {
		_, r, src, tables := setup(t)
		gone := slices.Clone(tables)
		gone[1].Name = "shop.gone"
		var s ClickHouseSettings
		_ = json.Unmarshal(src.Settings, &s)
		s.CursorColumns["shop.gone"] = "updated_at"
		goneSrc := src
		goneSrc.Settings = mustJSON(t, s)
		var ref *RefusedError
		if _, err := r.Start(ctx, goneSrc, gone); !errors.As(err, &ref) || !strings.Contains(ref.Message, "no longer in ClickHouse") {
			t.Fatalf("Start = %v", err)
		}
		retyped := slices.Clone(tables)
		retyped[1].Columns = []Column{{Name: "updated_at", Type: "String"}}
		var inv *InvalidError
		if _, err := r.Start(ctx, src, retyped); !errors.As(err, &inv) {
			t.Fatalf("Start = %v", err)
		}
	})
	t.Run("no cursor column reads nothing", func(t *testing.T) {
		f, r, src, tables := setup(t)
		var s ClickHouseSettings
		_ = json.Unmarshal(src.Settings, &s)
		s.CursorColumns = nil
		src.Settings = mustJSON(t, s)
		start, err := r.Start(ctx, src, tables)
		if err != nil || string(start.Cursor) != `{"tables":{}}` || len(f.reads) != 0 {
			t.Fatalf("Start = %s, %v", start.Cursor, err)
		}
	})
	t.Run("a clock it can't read", func(t *testing.T) {
		f, r, src, tables := setup(t)
		f.now = "soon"
		if _, err := r.Start(ctx, src, tables); err == nil || !strings.Contains(err.Error(), "clock") {
			t.Fatalf("Start = %v", err)
		}
	})
}
