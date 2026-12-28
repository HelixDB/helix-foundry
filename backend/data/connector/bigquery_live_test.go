package connector

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2/jwt"
)

// bigqueryLive is where TestBigQueryLive and TestBigQueryEmulator run the
// kind: its catalog, the settings' project and dataset, the key it reads
// with, and exec, which runs the test's own DDL and DML as a writer.
type bigqueryLive struct {
	kind             Kind
	project, dataset string
	secret           string
	exec             func(t *testing.T, statement string)
	// emulator is the goccy BigQuery emulator, whose job results come in
	// one page and whose dry runs say no bytes.
	emulator bool
}

// TestBigQueryLive runs the bigquery kind against a real project, as the
// syncer does: Prepare, Discover with its dry runs, Start, a full read of
// every table, changes made through the API, and a change read that sees
// them. It runs only when FOUNDRY_LIVE_BIGQUERY holds, as JSON:
//
//	{"project": "my-project", "dataset": "foundry_live",
//	 "reader_key": {…the reader service account's JSON key…},
//	 "writer_key": {…a JSON key that may create, change and drop tables in the dataset…}}
//
// The reader is set up as the connection guide says: BigQuery Data Viewer on
// the dataset and BigQuery Job User on the project. The writer needs BigQuery
// Data Editor on the dataset and Job User; the test makes tables of its own
// and drops them after. The secret foundry-connector-tests/bigquery in AWS
// Secrets Manager (us-west-1) is where Helix keeps them.
func TestBigQueryLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_BIGQUERY")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_BIGQUERY is not set")
	}
	var creds struct {
		Project   string          `json:"project"`
		Dataset   string          `json:"dataset"`
		ReaderKey json.RawMessage `json:"reader_key"`
		WriterKey json.RawMessage `json:"writer_key"`
	}
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		t.Fatalf("FOUNDRY_LIVE_BIGQUERY: %v", err)
	}
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "bigquery")
	key, _, ok := bigqueryKey(string(creds.WriterKey))
	if !ok {
		t.Fatal("FOUNDRY_LIVE_BIGQUERY: writer_key is no service account key")
	}
	// The writer runs the test's statements through the same client, under
	// BigQuery's read-write scope.
	writer := &bigqueryClient{kind: kind.(*bigqueryKind), settings: BigQuerySettings{Project: creds.Project},
		config: &jwt.Config{Email: key.ClientEmail, PrivateKey: []byte(key.PrivateKey), PrivateKeyID: key.PrivateKeyID,
			Scopes: []string{"https://www.googleapis.com/auth/bigquery"}, TokenURL: DefaultEndpoints().GoogleToken}}
	runBigQueryLive(t, bigqueryLive{kind: kind, project: creds.Project, dataset: creds.Dataset, secret: string(creds.ReaderKey),
		exec: func(t *testing.T, statement string) {
			t.Helper()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if err := writer.query(ctx, statement, nil, func([]bigqueryField, []json.RawMessage) error { return nil }); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}})
}

// TestBigQueryEmulator runs the same test against the BigQuery emulator
// (ghcr.io/goccy/bigquery-emulator), started with a project and a dataset:
//
//	docker run -d -p 9050:9050 ghcr.io/goccy/bigquery-emulator:0.8.1 --project=foundry-live --dataset=shop
//	FOUNDRY_BIGQUERY_EMULATOR=http://localhost:9050 go test ./connector -run TestBigQueryEmulator
//
// The emulator takes any token, so a stand-in token endpoint signs nothing
// in. It has no KEY_COLUMN_USAGE, TABLE_CONSTRAINTS or __TABLES__, so a proxy
// in front of it answers those queries as BigQuery would for the tables the
// test makes; every other request reaches the emulator as sent.
func TestBigQueryEmulator(t *testing.T) {
	base := os.Getenv("FOUNDRY_BIGQUERY_EMULATOR")
	if base == "" {
		t.Skip("FOUNDRY_BIGQUERY_EMULATOR is not set")
	}
	const project, dataset = "foundry-live", "shop"
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"access_token":"emulator","token_type":"Bearer","expires_in":3599}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var q struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(body, &q)
		switch {
		case strings.Contains(q.Query, "KEY_COLUMN_USAGE"):
			// Each table the test makes is keyed by id but the one named BIG.
			var rows []any
			for _, table := range bigqueryLiveNames {
				if !strings.HasSuffix(table, "_BIG") {
					rows = append(rows, map[string]any{"f": []any{map[string]any{"v": table}, map[string]any{"v": table + ".pk$"},
						map[string]any{"v": "PRIMARY KEY"}, map[string]any{"v": "id"}, map[string]any{"v": nil}, map[string]any{"v": nil}, map[string]any{"v": nil}}})
				}
			}
			bigqueryCanned(w, []string{"table_name", "constraint_name", "constraint_type", "column_name", "table_schema", "table_name", "column_name"}, rows)
		case strings.Contains(q.Query, "__TABLES__"):
			bigqueryCanned(w, []string{"table_id", "row_count", "size_bytes"}, nil)
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	kind := kindOf(t, NewCatalog(Endpoints{BigQuery: server.URL, GoogleToken: server.URL + "/token"}, Guard{AllowPrivate: true},
		S3Options{}, EventsOptions{}), "bigquery")
	key, _ := googleTestKey()
	runBigQueryLive(t, bigqueryLive{kind: kind, project: project, dataset: dataset, secret: key, emulator: true,
		exec: func(t *testing.T, statement string) {
			t.Helper()
			body, _ := json.Marshal(map[string]any{"query": statement, "useLegacySql": false})
			res, err := http.Post(base+"/bigquery/v2/projects/"+project+"/queries", "application/json", bytes.NewReader(body))
			if err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
			defer res.Body.Close()
			out, _ := io.ReadAll(res.Body)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("%s: %d %s", statement, res.StatusCode, out)
			}
		}})
}

// bigqueryLiveNames are the tables the running live test made, for the
// emulator's proxy to key.
var bigqueryLiveNames []string

func bigqueryCanned(w http.ResponseWriter, names []string, rows []any) {
	fields := make([]map[string]string, len(names))
	for i, n := range names {
		fields[i] = map[string]string{"name": n, "type": "STRING", "mode": "NULLABLE"}
	}
	if rows == nil {
		rows = []any{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"jobReference": map[string]string{"jobId": "canned"}, "jobComplete": true,
		"schema": map[string]any{"fields": fields}, "rows": rows, "totalRows": fmt.Sprint(len(rows))})
}

func runBigQueryLive(t *testing.T, env bigqueryLive) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	prefix := "foundry_live_" + hex.EncodeToString(suffix)
	// TS follows a TIMESTAMP cursor and is partitioned by it; TYP holds every
	// type the kind maps and follows a DATETIME cursor; SEQ an INT64 one;
	// BIG, without a key, is read in full in several pages.
	ts, typ, seq, big := prefix+"_TS", prefix+"_TYP", prefix+"_SEQ", prefix+"_BIG"
	bigqueryLiveNames = []string{ts, typ, seq, big}
	qualified := func(table string) string { return bigqueryTableName(env.project, env.dataset+"."+table) }
	t.Cleanup(func() {
		for _, table := range []string{ts, typ, seq, big} {
			env.exec(t, "DROP TABLE IF EXISTS "+qualified(table))
		}
	})
	env.exec(t, "CREATE TABLE "+qualified(ts)+" (id INT64 NOT NULL, name STRING, amount NUMERIC, updated_at TIMESTAMP, "+
		"PRIMARY KEY (id) NOT ENFORCED) PARTITION BY DATE(updated_at)")
	env.exec(t, "CREATE TABLE "+qualified(typ)+" (id INT64 NOT NULL, big BIGNUMERIC, changed DATETIME, d DATE, t TIME, g GEOGRAPHY, "+
		"j JSON, s STRUCT<a INT64, b ARRAY<STRING>>, arr ARRAY<INT64>, bin BYTES, f FLOAT64, iv INTERVAL, ok BOOL, PRIMARY KEY (id) NOT ENFORCED)")
	env.exec(t, "CREATE TABLE "+qualified(seq)+" (id INT64 NOT NULL, seq INT64, name STRING, PRIMARY KEY (id) NOT ENFORCED)")
	env.exec(t, "CREATE TABLE "+qualified(big)+" (id INT64, body STRING)")
	env.exec(t, "INSERT INTO "+qualified(ts)+" (id, name, amount, updated_at) VALUES "+
		"(1, 'Ada', NUMERIC '12.50', TIMESTAMP '2026-01-01 10:00:00.123456+00'), (2, 'Grace', NUMERIC '7', TIMESTAMP '2026-01-02 10:00:00+00')")
	env.exec(t, "INSERT INTO "+qualified(typ)+" (id, big, changed, d, t, g, j, s, arr, bin, f, iv, ok) VALUES "+
		"(1, BIGNUMERIC '123456789012345678901234567890.123', DATETIME '2026-01-01 10:00:00.5', DATE '2026-01-01', TIME '01:02:03.5', "+
		"ST_GEOGPOINT(1, 2), JSON '{\"a\":[1,2]}', STRUCT(1 AS a, ['x', 'y'] AS b), [1, 2], b'\\x01\\x02', 0.25, INTERVAL 3 DAY, TRUE), "+
		"(2, NULL, DATETIME '2026-01-02 10:00:00', NULL, NULL, NULL, NULL, NULL, [], NULL, NULL, NULL, NULL)")
	env.exec(t, "INSERT INTO "+qualified(seq)+" (id, seq, name) VALUES (1, 1, 'a'), (2, 2, 'b')")
	const bigRows = 25000
	env.exec(t, "INSERT INTO "+qualified(big)+fmt.Sprintf(" (id, body) SELECT n, CONCAT('row ', CAST(n AS STRING)) FROM UNNEST(GENERATE_ARRAY(1, %d)) AS n", bigRows))

	tableName := func(table string) string { return env.dataset + "." + table }
	prepared, err := env.kind.Prepare(Source{Secret: env.secret, Settings: json.RawMessage(fmt.Sprintf(
		`{"project":%q,"datasets":[%q],"tables":[%q,%q,%q,%q],"cursor_columns":{%q:"updated_at",%q:"changed",%q:"seq"}}`,
		env.project, env.dataset, tableName(ts), tableName(typ), tableName(seq), tableName(big), tableName(ts), tableName(typ), tableName(seq)))})
	if err != nil {
		t.Fatal(err)
	}
	src := Source{Settings: prepared, Secret: env.secret, Captures: everyCapture}
	d, err := env.kind.Discover(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string]Table{}
	for _, table := range d.Tables {
		if strings.HasPrefix(table.Name, tableName(prefix)) {
			tables[table.Name] = table
		}
	}
	if len(tables) != 4 || !slices.Equal(tables[tableName(ts)].PrimaryKey, []string{"id"}) || len(tables[tableName(big)].PrimaryKey) != 0 {
		t.Fatalf("tables = %+v", tables)
	}
	if got := bigqueryColumnType(tables[tableName(typ)], "s"); got != "STRUCT<a INT64, b ARRAY<STRING>>" {
		t.Fatalf("s is %q", got)
	}
	// BIG is read in full; TYP and SEQ aren't partitioned by their cursors,
	// nor, to the emulator, which keeps no partitioning, is TS.
	want := 3
	if env.emulator {
		want = 4
	}
	if len(d.Warnings) != want || !strings.HasPrefix(d.Warnings[0], "1 table has no cursor column") {
		t.Fatalf("warnings = %q", d.Warnings)
	}
	t.Logf("warnings: %q", d.Warnings)

	reader := env.kind.(ChangeReader)
	var list []Table
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range tables {
			if !yield(name) {
				return
			}
		}
	}) {
		list = append(list, tables[name])
	}
	start, err := reader.Start(ctx, src, list)
	if err != nil {
		t.Fatal(err)
	}
	read := func(table string) []string {
		t.Helper()
		var rows []string
		if _, err := env.kind.Sync(ctx, src, tables[tableName(table)], rowsInto(&rows)); err != nil {
			t.Fatalf("sync %s: %v", table, err)
		}
		slices.Sort(rows)
		return rows
	}
	if got := read(ts); !slices.Equal(got, []string{
		`{"id":1,"name":"Ada","amount":"12.5","updated_at":"2026-01-01T10:00:00.123456Z"}`,
		`{"id":2,"name":"Grace","amount":"7","updated_at":"2026-01-02T10:00:00Z"}`,
	}) {
		t.Fatalf("%s = %s", ts, got)
	}
	got := read(typ)
	if len(got) != 2 || got[1] != `{"id":2,"big":null,"changed":"2026-01-02T10:00:00","d":null,"t":null,"g":null,"j":null,"s":null,"arr":[],"bin":null,"f":null,"iv":null,"ok":null}` {
		t.Fatalf("%s = %s", typ, got)
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(got[0]), &first); err != nil {
		t.Fatal(err)
	}
	// Each engine writes GEOGRAPHY's WKT and INTERVAL its own way; the rest is exact.
	g, iv := first["g"], first["iv"]
	delete(first, "g")
	delete(first, "iv")
	if want := `{"arr":[1,2],"big":"123456789012345678901234567890.123","bin":"AQI=","changed":"2026-01-01T10:00:00.5","d":"2026-01-01",` +
		`"f":0.25,"id":1,"j":{"a":[1,2]},"ok":true,"s":{"a":1,"b":["x","y"]},"t":"01:02:03.5"}`; mustJSONString(t, first) != want ||
		!strings.HasPrefix(fmt.Sprint(g), "POINT") || !strings.Contains(fmt.Sprint(iv), "3") {
		t.Fatalf("%s row 1 = %s", typ, got[0])
	}
	if got := read(big); len(got) != bigRows {
		t.Fatalf("%s has %d rows, want %d", big, len(got), bigRows)
	}

	env.exec(t, "INSERT INTO "+qualified(ts)+" (id, name, amount, updated_at) VALUES (3, 'Alan', NUMERIC '1', CURRENT_TIMESTAMP())")
	env.exec(t, "UPDATE "+qualified(typ)+" SET changed = CURRENT_DATETIME('UTC') WHERE id = 1")
	env.exec(t, "INSERT INTO "+qualified(seq)+" (id, seq, name) VALUES (3, 3, 'c')")
	log := &mysqlChangeLog{}
	next, err := reader.Changes(ctx, src, list, start.Cursor, log)
	if err != nil {
		t.Fatal(err)
	}
	if got := log.upserts(t, tableName(ts), "id"); len(got) != 1 || !strings.HasPrefix(got["[3]"], `{"id":3,"name":"Alan","amount":"1","updated_at":"`) {
		t.Fatalf("%s changes = %v", ts, got)
	}
	if got := log.upserts(t, tableName(typ), "id"); got["[1]"] == "" {
		t.Fatalf("%s changes = %v", typ, got)
	}
	if got := log.upserts(t, tableName(seq), "id"); len(got) != 1 || got["[3]"] != `{"id":3,"seq":3,"name":"c"}` {
		t.Fatalf("%s changes = %v", seq, got)
	}
	if len(log.resets) != 0 {
		t.Fatalf("resets = %v", log.resets)
	}
	again := &mysqlChangeLog{}
	if _, err := reader.Changes(ctx, src, list, next, again); err != nil || len(again.upserts(t, tableName(seq), "id")) != 0 {
		t.Fatalf("a second read = (%v, %v)", again.changes, err)
	}
	t.Logf("cursor after the change read: %s", next)
}

func mustJSONString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
