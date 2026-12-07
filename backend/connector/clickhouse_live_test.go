package connector

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/snapshot"
)

// TestClickHouseLive runs the clickhouse kind against a real ClickHouse
// server, as the syncer does, through the hosted guard (so the server must
// be on a public address) with TLS verified: Prepare of a pasted URL,
// Discover, a full read of every table into a snapshot (one of 300,000
// rows, streamed), changes made as the admin, a change read by each kind of
// cursor column, and the refusals a customer meets (a wrong password, a
// user with readonly = 1, a table the user may see but not read, a
// database it can't see, TLS against a certificate it doesn't trust or a
// port without TLS). It runs only when FOUNDRY_LIVE_CLICKHOUSE holds the
// server's credentials as JSON:
//
//	{"url": "https://<host>:8443", "ca": "<PEM, or empty for a public CA>",
//	 "admin_user": "…", "admin_password": "…",
//	 "plain_port": 8123}
//
// plain_port, optional, is the server's HTTP port without TLS, reached on
// the same host. The test makes what it reads itself, as the admin: a
// database and users of its own, dropped after.
func TestClickHouseLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_CLICKHOUSE")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_CLICKHOUSE is not set")
	}
	var creds struct {
		URL           string `json:"url"`
		CA            string `json:"ca"`
		AdminUser     string `json:"admin_user"`
		AdminPassword string `json:"admin_password"`
		PlainPort     int    `json:"plain_port"`
	}
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		t.Fatalf("FOUNDRY_LIVE_CLICKHOUSE: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "clickhouse")
	reader := kind.(ChangeReader)

	// The admin writes over the same TLS, verified.
	roots, _ := x509.SystemCertPool()
	if roots == nil {
		roots = x509.NewCertPool()
	}
	roots.AppendCertsFromPEM([]byte(creds.CA))
	admin := &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	// Each statement has its own minute, so the cleanup runs after ctx ends.
	exec := func(statement string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(creds.URL, "/")+"/", strings.NewReader(statement))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-ClickHouse-User", creds.AdminUser)
		req.Header.Set("X-ClickHouse-Key", creds.AdminPassword)
		res, err := admin.Do(req)
		if err != nil {
			t.Fatalf("%.80s: %v", statement, err)
		}
		defer res.Body.Close()
		if body, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusOK {
			t.Fatalf("%.200s: %d %s", statement, res.StatusCode, body)
		}
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	id := hex.EncodeToString(suffix)
	db, readerUser, lockedUser, password := "live_"+id, "live_reader_"+id, "live_locked_"+id, "Live-"+id+"-pw1"
	t.Cleanup(func() {
		for _, s := range []string{"DROP DATABASE IF EXISTS " + db, "DROP USER IF EXISTS " + readerUser, "DROP USER IF EXISTS " + lockedUser} {
			exec(s)
		}
	})
	q := func(table string) string { return db + "." + table }
	exec("CREATE DATABASE " + db)
	// kinds holds every type the kind maps, with an ALIAS, a MATERIALIZED
	// and an aggregate state beside them; orders is a ReplacingMergeTree
	// followed by a DateTime64, by_int one by an integer version, by_date a
	// MergeTree keyed by the settings and followed by a Date, collapsing a
	// CollapsingMergeTree, events 300,000 rows of a keyless MergeTree; and
	// a view, a materialized view and a table the reader may only write.
	exec(`CREATE TABLE ` + q("kinds") + ` (id UInt64, d Decimal(18, 4), d2 Nullable(Decimal(38, 2)), dt DateTime('Asia/Tokyo'),
  dt64 DateTime64(3, 'America/New_York'), dte Date, d32 Date32, u UUID, e Enum8('a' = 1, 'b' = 2), lc LowCardinality(Nullable(String)),
  arr Array(Int32), m Map(String, UInt64), t Tuple(a String, b Int8), tu Tuple(String, Int8), f Float64, nan Float64, ip IPv4, ip6 IPv6,
  fs FixedString(4), s String, b Bool, i128 Int128, js String, agg AggregateFunction(sum, UInt64), al UInt64 ALIAS id * 2,
  mat UInt64 MATERIALIZED id + 1) ENGINE = MergeTree ORDER BY id`)
	exec(`INSERT INTO ` + q("kinds") + ` (id, d, d2, dt, dt64, dte, d32, u, e, lc, arr, m, t, tu, f, nan, ip, ip6, fs, s, b, i128, js)
VALUES (18446744073709551615, -12.5, NULL, '2024-01-02 03:04:05', '2024-01-02 03:04:05.123', '2024-01-02', '1900-01-01',
  '6f9619ff-8b86-d011-b42d-00c04fc964ff', 'b', NULL, [1, 2], {'k': 5}, ('x', 1), ('y', 2), 1.5, nan, '1.2.3.4', '::1', 'ab',
  concat('héllo ☃ 𝄞 ', unhex('FF')), true, -170141183460469231731687303715884105728, '{"a":1}')`)
	exec(`CREATE TABLE ` + q("orders") + ` (id UInt32, region LowCardinality(String), total Decimal(10, 2), updated_at DateTime64(3, 'Asia/Tokyo'),
  version UInt32) ENGINE = ReplacingMergeTree(version) PARTITION BY region ORDER BY id`)
	exec(`INSERT INTO ` + q("orders") + ` VALUES (1, 'eu', 10.5, now64(3) - INTERVAL 1 DAY, 1), (2, 'us', 20, now64(3) - INTERVAL 1 DAY, 1)`)
	exec(`INSERT INTO ` + q("orders") + ` VALUES (1, 'eu', 11.25, now64(3) - INTERVAL 1 DAY, 2)`)
	exec(`CREATE TABLE ` + q("by_int") + ` (id UInt32, name String, seq UInt64) ENGINE = ReplacingMergeTree(seq) ORDER BY id`)
	exec(`INSERT INTO ` + q("by_int") + ` VALUES (1, 'a', 1), (2, 'b', 2), (3, 'c', 3)`)
	exec(`CREATE TABLE ` + q("by_date") + ` (id UInt32, name String, booked Date) ENGINE = MergeTree ORDER BY booked`)
	exec(`INSERT INTO ` + q("by_date") + ` VALUES (1, 'a', today() - 30), (2, 'b', today() - 30)`)
	exec(`CREATE TABLE ` + q("collapsing") + ` (id UInt32, n Int32, sign Int8) ENGINE = CollapsingMergeTree(sign) ORDER BY id`)
	exec(`INSERT INTO ` + q("collapsing") + ` VALUES (1, 5, 1), (2, 7, 1)`)
	exec(`INSERT INTO ` + q("collapsing") + ` VALUES (1, 5, -1), (1, 6, 1)`)
	exec(`CREATE TABLE ` + q("events") + ` (id UInt64, kind LowCardinality(String), at DateTime) ENGINE = MergeTree ORDER BY at`)
	exec(`INSERT INTO ` + q("events") + ` SELECT number, ['view', 'click', 'buy'][number % 3 + 1], toDateTime('2026-01-01 00:00:00') + number FROM numbers(300000)`)
	exec(`CREATE TABLE ` + q("writeonly") + ` (id UInt32) ENGINE = MergeTree ORDER BY id`)
	exec(`CREATE VIEW ` + q("recent") + ` AS SELECT * FROM ` + q("orders"))
	exec(`CREATE MATERIALIZED VIEW ` + q("counts") + ` ENGINE = SummingMergeTree ORDER BY kind AS SELECT kind, count() AS n FROM ` + q("events") + ` GROUP BY kind`)
	// The reader is the guide's: readonly = 2, SELECT on the database; it
	// may only INSERT into writeonly.
	exec("CREATE USER " + readerUser + " IDENTIFIED BY '" + password + "' SETTINGS readonly = 2")
	exec("GRANT SELECT ON " + db + ".* TO " + readerUser)
	exec("REVOKE SELECT ON " + q("writeonly") + " FROM " + readerUser)
	exec("GRANT INSERT ON " + q("writeonly") + " TO " + readerUser)
	exec("CREATE USER " + lockedUser + " IDENTIFIED BY '" + password + "' SETTINGS readonly = 1")
	exec("GRANT SELECT ON " + db + ".* TO " + lockedUser)

	prepare := func(t *testing.T, change map[string]any, user, secret string) Source {
		t.Helper()
		settings := map[string]any{"host": creds.URL, "user": user, "ca": creds.CA, "databases": []string{db}}
		for k, v := range change {
			settings[k] = v
		}
		prepared, err := kind.Prepare(Source{Settings: mustJSON(t, settings), Secret: secret})
		if err != nil {
			t.Fatalf("Prepare(%v): %v", settings, err)
		}
		return Source{Settings: prepared, Secret: secret, Captures: everyCapture}
	}
	follow := map[string]string{q("orders"): "updated_at", q("by_int"): "seq", q("by_date"): "booked"}
	src := prepare(t, map[string]any{"cursor_columns": follow, "key_columns": map[string][]string{q("by_date"): {"id"}}}, readerUser, password)
	d, err := kind.Discover(ctx, src)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	t.Logf("tables %v, warnings %q, unavailable %+v", tableNames(d), d.Warnings, d.Unavailable)
	want := []string{q("by_date"), q("by_int"), q("collapsing"), q("events"), q("kinds"), q("orders")}
	if !slices.Equal(tableNames(d), want) {
		t.Fatalf("tables %v, want %v", tableNames(d), want)
	}
	for _, u := range []Unavailable{
		{Name: q("counts"), Reason: "a materialized view; Helix reads the table it writes to (its TO table)"},
		{Name: q("recent"), Reason: "a view; Helix reads tables"},
		{Name: q("writeonly"), Reason: "the user may not SELECT from it"},
		{Name: q("kinds") + ".agg", Reason: "an aggregate function's state, which holds no value until merged"},
	} {
		if !slices.Contains(d.Unavailable, u) {
			t.Errorf("unavailable %+v lacks %+v", d.Unavailable, u)
		}
	}
	keys := map[string][]string{}
	for _, tbl := range d.Tables {
		keys[tbl.Name] = tbl.PrimaryKey
	}
	for table, key := range map[string][]string{q("orders"): {"id", "region"}, q("by_int"): {"id"}, q("by_date"): {"id"}, q("collapsing"): {"id"}, q("events"): nil, q("kinds"): nil} {
		if !slices.Equal(keys[table], key) {
			t.Errorf("%s key %v, want %v", table, keys[table], key)
		}
	}
	if est := findTable(t, d, q("events")).EstimatedRows; est == nil || *est != 300000 {
		t.Errorf("events estimate %v", est)
	}
	if len(d.Warnings) != 2 || !strings.Contains(strings.Join(d.Warnings, "\n"), "cursor column seq of table "+q("by_int")) {
		t.Errorf("warnings %q", d.Warnings)
	}

	// A full read of each table into a snapshot, as a sync does.
	start, err := reader.Start(ctx, src, d.Tables)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	read := func(table Table) *snowflakeRows {
		t.Helper()
		w, err := snapshot.NewWriter(t.TempDir(), 1_000_000, 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.Close() })
		rows := &snowflakeRows{Writer: w}
		began := time.Now()
		if _, err := kind.Sync(ctx, src, table, rows); err != nil {
			t.Fatalf("Sync %s: %v", table.Name, err)
		}
		if _, err := w.Hash(table.PrimaryKey); err != nil {
			t.Fatalf("hash %s: %v", table.Name, err)
		}
		t.Logf("read %s: %d rows in %s", table.Name, w.Rows(), time.Since(began).Round(time.Millisecond))
		return rows
	}
	counts := map[string]int{}
	byID := func(rows *snowflakeRows, id string) map[string]any {
		for _, row := range rows.rows {
			if fmt.Sprint(row["id"]) == id {
				return row
			}
		}
		return nil
	}
	for _, tbl := range d.Tables {
		rows := read(tbl)
		counts[tbl.Name] = len(rows.rows)
		switch tbl.Name {
		case q("kinds"):
			got, _ := json.Marshal(rows.rows[0])
			wantRow := `{"arr":[1,2],"b":true,"d":"-12.5000","d2":null,"d32":"1900-01-01","dt":"2024-01-01T18:04:05Z","dt64":"2024-01-02T08:04:05.123Z",` +
				`"dte":"2024-01-02","e":"b","f":1.5,"fs":"ab\u0000\u0000","i128":"-170141183460469231731687303715884105728","id":"18446744073709551615",` +
				`"ip":"1.2.3.4","ip6":"::1","js":"{\"a\":1}","lc":null,"m":{"k":"5"},"mat":"0","nan":null,"s":"héllo ☃ 𝄞 �","t":{"a":"x","b":1},` +
				`"tu":["y",2],"u":"6f9619ff-8b86-d011-b42d-00c04fc964ff"}`
			if string(got) != wantRow {
				t.Errorf("kinds row\n%s\nwant\n%s", got, wantRow)
			}
		case q("orders"):
			// FINAL: id 1 reads as its newest version only.
			if one := byID(rows, "1"); len(rows.rows) != 2 || one["total"] != "11.25" || one["version"] != json.Number("2") {
				t.Errorf("orders %v", rows.rows)
			}
		case q("collapsing"):
			if one := byID(rows, "1"); len(rows.rows) != 2 || one["n"] != json.Number("6") {
				t.Errorf("collapsing %v", rows.rows)
			}
		}
	}
	if counts[q("events")] != 300000 || counts[q("by_int")] != 3 || counts[q("by_date")] != 2 {
		t.Errorf("rows read %v", counts)
	}

	// Changes as the admin, then a change read by each kind of cursor.
	exec(`INSERT INTO ` + q("orders") + ` VALUES (2, 'us', 21, now64(3), 2), (3, 'eu', 30, now64(3), 1)`)
	exec(`INSERT INTO ` + q("by_int") + ` VALUES (2, 'B', 4), (4, 'd', 5)`)
	exec(`INSERT INTO ` + q("by_date") + ` VALUES (3, 'c', today())`)
	changes := &cursorChanges{}
	next, err := reader.Changes(ctx, src, d.Tables, start.Cursor, changes)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	ids := func(table string) []string {
		var out []string
		for _, row := range changes.upserts[table] {
			out = append(out, fmt.Sprint(row["id"]))
		}
		slices.Sort(out)
		return out
	}
	t.Logf("changes %v, resets %v, next %s", changes.upserts, changes.resets, next)
	if got := ids(q("orders")); !slices.Equal(got, []string{"2", "3"}) {
		t.Errorf("orders changes %v", got)
	}
	if got := ids(q("by_int")); !slices.Equal(got, []string{"2", "4"}) {
		t.Errorf("by_int changes %v", got)
	}
	if got := ids(q("by_date")); !slices.Equal(got, []string{"3"}) {
		t.Errorf("by_date changes %v", got)
	}
	for _, row := range changes.upserts[q("orders")] {
		if fmt.Sprint(row["id"]) == "2" && row["total"] != "21.00" {
			t.Errorf("orders 2 changed to %v", row)
		}
	}
	if len(changes.resets) != 0 {
		t.Errorf("resets %v", changes.resets)
	}
	var cur clickhouseCursors
	if err := json.Unmarshal(next, &cur); err != nil || cur.Tables[q("by_int")].After != "5" {
		t.Errorf("next cursor %s", next)
	}
	if micros, err := strconv.ParseInt(cur.Tables[q("orders")].After, 10, 64); err != nil || time.Since(time.UnixMicro(micros)) > ChangeOverlap+time.Minute {
		t.Errorf("orders cursor %s", cur.Tables[q("orders")].After)
	}
	// Nothing changed since: the integer cursor reads nothing, the time
	// cursor only its overlap.
	again := &cursorChanges{}
	if _, err := reader.Changes(ctx, src, d.Tables, next, again); err != nil || len(again.upserts[q("by_int")]) != 0 {
		t.Errorf("Changes again = %v, %v", again.upserts, err)
	}

	// The refusals a customer meets.
	var refusal *RefusedError
	var auth *AuthError
	if _, err := kind.Discover(ctx, prepare(t, nil, readerUser, "wrong-password")); !errors.As(err, &auth) || !errors.As(err, &refusal) ||
		refusal.Message != "ClickHouse rejected the user and password; check them, then test again" {
		t.Errorf("a wrong password: %v", err)
	}
	if _, err := kind.Discover(ctx, prepare(t, nil, lockedUser, password)); !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "readonly = 2") {
		t.Errorf("readonly = 1: %v", err)
	}
	if d, err := kind.Discover(ctx, prepare(t, map[string]any{"databases": []string{"nope_" + id}}, readerUser, password)); err != nil ||
		len(d.Tables) != 0 || len(d.Unavailable) != 1 || d.Unavailable[0].Name != "nope_"+id {
		t.Errorf("an unknown database: %+v, %v", d, err)
	}
	if creds.CA != "" {
		if _, err := kind.Discover(ctx, prepare(t, map[string]any{"ca": ""}, readerUser, password)); !errors.As(err, &refusal) || !strings.HasPrefix(refusal.Message, "TLS verification failed") {
			t.Errorf("an untrusted certificate: %v", err)
		}
	}
	if creds.PlainPort != 0 {
		u, _ := url.Parse(creds.URL)
		if _, err := kind.Discover(ctx, prepare(t, map[string]any{"host": u.Hostname(), "port": creds.PlainPort}, readerUser, password)); !errors.As(err, &refusal) ||
			!strings.Contains(refusal.Message, "answers without TLS") {
			t.Errorf("TLS to the HTTP port: %v", err)
		}
	}
}
