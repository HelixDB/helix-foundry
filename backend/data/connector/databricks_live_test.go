package connector

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/snapshot"
)

// TestDatabricksLive runs the databricks kind against a real workspace, as
// the syncer does: Prepare, Discover on a stopped warehouse, Start, a full
// read of every table of the test's into a snapshot (one large enough to
// come in several chunks of external links), changes made through the
// Statement Execution API, a change read that sees them, a metric view's
// definition (a broken one's too) and a view over one at one grain, a table dropped under a sync,
// and the refusals of a wrong secret and token, a warehouse, a catalog that
// doesn't exist and one the principal holds no grant on. It
// runs only when FOUNDRY_LIVE_DATABRICKS holds the workspace's credentials
// as JSON:
//
//	{"workspace_url": "https://dbc-….cloud.databricks.com", "warehouse_id": "…",
//	 "client_id": "<service principal's application ID>", "client_secret": "dose…",
//	 "token": "dapi… (a personal access token, the other way in; optional)",
//	 "writer_token": "dapi… (makes and drops the test's tables and stops the warehouse; optional, else the reader's credential)",
//	 "catalog": "foundry_test", "schema": "sync",
//	 "private_catalog": "foundry_test_private (a catalog with a table the principal holds no grant on; optional)"}
//
// The workspace is set up as the connection guide says: the service
// principal with an OAuth secret for the sql scope at its default access
// (Read + Restricted query, a read-only session), Can use on the warehouse,
// and USE CATALOG, USE SCHEMA and SELECT on the catalog; the token is the
// same scope's. The writer (or, with none, the principal) also holds CREATE
// TABLE and MODIFY on the schema, and its token the sql scope's write
// access. A schema can't be named live: Databricks reserves the name.
//
//	GRANT USE CATALOG ON CATALOG foundry_test TO `<application ID>`;
//	GRANT USE SCHEMA, SELECT, CREATE TABLE, MODIFY ON SCHEMA foundry_test.sync TO `<writer>`;
func TestDatabricksLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_DATABRICKS")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_DATABRICKS is not set")
	}
	var creds struct {
		WorkspaceURL string `json:"workspace_url"`
		WarehouseID  string `json:"warehouse_id"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		Token        string `json:"token"`
		WriterToken  string `json:"writer_token"`
		Catalog      string `json:"catalog"`
		Schema       string `json:"schema"`
		// PrivateCatalog holds a table the principal holds no grant on.
		PrivateCatalog string `json:"private_catalog"`
	}
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		t.Fatalf("FOUNDRY_LIVE_DATABRICKS: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()
	// The whole flow as each principal: the service principal, then the
	// personal access token, a kind of its own each, so neither reuses the
	// other's token.
	for _, auth := range []struct{ name, clientID, secret string }{
		{"service principal", creds.ClientID, creds.ClientSecret}, {"personal access token", "", creds.Token},
	} {
		t.Run(auth.name, func(t *testing.T) {
			if auth.secret == "" {
				t.Skip("no credential for it")
			}
			kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "databricks")
			reader := kind.(ChangeReader)
			// Each download of a result's link, to tell a result read in chunks.
			downloads := &dbxCountingTransport{next: kind.(*databricksKind).files.Transport}
			kind.(*databricksKind).files.Transport = downloads

			// The settings as a person pastes them: the workspace's URL as the
			// browser shows it, the warehouse's HTTP path, names in upper case.
			settings := func(clientID string, extra map[string]any) json.RawMessage {
				s := map[string]any{"host": creds.WorkspaceURL + "/?o=0", "warehouse_id": "/sql/1.0/warehouses/" + creds.WarehouseID,
					"client_id": clientID, "catalogs": []string{strings.ToUpper(creds.Catalog)}, "schemas": []string{strings.ToUpper(creds.Schema)}}
				for k, v := range extra {
					s[k] = v
				}
				b, err := json.Marshal(s)
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			prepare := func(settings json.RawMessage, secret string) Source {
				t.Helper()
				prepared, err := kind.Prepare(Source{Settings: settings, Secret: secret})
				if err != nil {
					t.Fatalf("Prepare: %v", err)
				}
				return Source{Settings: prepared, Secret: secret, Captures: everyCapture}
			}

			// The writer runs the test's own statements through the same API.
			writerSecret, writerClient := creds.ClientSecret, creds.ClientID
			if creds.WriterToken != "" {
				writerSecret, writerClient = creds.WriterToken, ""
			}
			writer, err := kind.(*databricksKind).client(prepare(settings(writerClient, nil), writerSecret))
			if err != nil {
				t.Fatal(err)
			}
			// A statement without a result (DDL may answer no manifest) is done.
			run := func(ctx context.Context, statement string) error {
				err := writer.query(ctx, statement, nil, databricksInline, func([]databricksColumn, []*string) error { return nil })
				var refusedErr *RefusedError
				if errors.As(err, &refusedErr) && strings.Contains(refusedErr.Message, "without a result") {
					return nil
				}
				return err
			}
			exec := func(statement string) {
				t.Helper()
				if err := run(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			// A cold start: the warehouse stopped, a connection test waits for
			// it. Databricks may ignore a stop it gets just after a statement,
			// so the stop is sent again every 30 seconds, for 3 minutes.
			state := ""
			for tries := 0; tries < 6 && state != "STOPPED"; tries++ {
				if status, _, err := writer.call(ctx, http.MethodPost, "/api/2.0/sql/warehouses/"+creds.WarehouseID+"/stop", []byte("{}")); err != nil || status != http.StatusOK {
					t.Fatalf("stop the warehouse: %d %v", status, err)
				}
				for wait := 0; wait < 10 && state != "STOPPED"; wait++ {
					time.Sleep(3 * time.Second)
					_, out, err := writer.call(ctx, http.MethodGet, "/api/2.0/sql/warehouses/"+creds.WarehouseID, nil)
					if err != nil {
						t.Fatal(err)
					}
					var w struct{ State string }
					_ = json.Unmarshal(out, &w)
					state = w.State
				}
			}
			began := time.Now()
			if _, err := kind.Discover(ctx, prepare(settings(auth.clientID, nil), auth.secret)); err != nil {
				t.Fatalf("Discover on a warehouse %s: %v", state, err)
			}
			t.Logf("a connection test on a warehouse %s took %s", state, time.Since(began).Round(time.Millisecond))

			suffix := make([]byte, 4)
			_, _ = rand.Read(suffix)
			prefix := "foundry_live_" + hex.EncodeToString(suffix)
			people, typed, seq, big := prefix+"_people", prefix+"_typed", prefix+"_seq", prefix+"_big"
			name := func(table string) string { return creds.Catalog + "." + creds.Schema + "." + table }
			qualified := func(table string) string { return databricksTableName(name(table)) }
			t.Cleanup(func() {
				stop, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
				defer cancel()
				for _, view := range []string{prefix + "_daily", prefix + "_kpis", prefix + "_rich", prefix + "_broken"} {
					if err := run(stop, "DROP VIEW IF EXISTS "+qualified(view)); err != nil {
						t.Errorf("drop %s: %v", view, err)
					}
				}
				for _, table := range []string{typed, people, seq, big} {
					if err := run(stop, "DROP TABLE IF EXISTS "+qualified(table)); err != nil {
						t.Errorf("drop %s: %v", table, err)
					}
				}
			})
			// people follows a TIMESTAMP cursor, typed a TIMESTAMP_NTZ one (and holds
			// every other type the kind maps, and a foreign key to people), seq an
			// integer one; big is read in full in several chunks.
			exec("CREATE TABLE " + qualified(people) + " (id BIGINT NOT NULL, name STRING, amount DECIMAL(12,2), updated_at TIMESTAMP, " +
				"CONSTRAINT " + prefix + "_people_pk PRIMARY KEY (id))")
			exec("CREATE TABLE " + qualified(typed) + " (id BIGINT NOT NULL, parent_id BIGINT, note STRING, changed_at TIMESTAMP_NTZ, born DATE, " +
				"photo BINARY, tags ARRAY<STRING>, profile STRUCT<a: ARRAY<INT>, b: STRING>, scores MAP<STRING, INT>, flag BOOLEAN, ratio DOUBLE, " +
				"odd DOUBLE, huge DECIMAL(38,0), tiny TINYINT, small FLOAT, doc VARIANT, " +
				"CONSTRAINT " + prefix + "_typed_pk PRIMARY KEY (id), CONSTRAINT " + prefix + "_typed_fk FOREIGN KEY (parent_id) REFERENCES " + qualified(people) + ")")
			exec("CREATE TABLE " + qualified(seq) + " (id INT NOT NULL, seq BIGINT, name STRING, CONSTRAINT " + prefix + "_seq_pk PRIMARY KEY (id))")
			const bigRows = 1_000_000
			exec("CREATE TABLE " + qualified(big) + " AS SELECT id, sha2(CAST(id AS STRING), 256) AS body FROM range(1000000)")
			exec("INSERT INTO " + qualified(people) + " VALUES (1, 'Ada', 12.50, current_timestamp()), (2, 'Grace', 7.00, current_timestamp()), " +
				"(3, 'Alan', 0.99, current_timestamp())")
			exec("INSERT INTO " + qualified(typed) + " SELECT id, 1, note, CAST(current_timestamp() AS TIMESTAMP_NTZ), DATE'2020-01-01', X'0102FF', " +
				"array('x', 'y'), named_struct('a', array(1, 2), 'b', 'x'), map('k', 1), true, 0.25, double('NaN'), " +
				"12345678901234567890123456789012345678, -7, 0.5, parse_json('{\"n\": 12345678901234567890, \"a\": [1, \"x\"]}') FROM VALUES (1, 'one'), (2, 'two'), (3, 'three') AS v(id, note)")
			exec("INSERT INTO " + qualified(seq) + " VALUES (1, 1, 'a'), (2, 2, 'b'), (3, 3, 'c')")

			followed := map[string]string{name(people): "UPDATED_AT", name(typed): "changed_at", name(seq): "seq"}
			cursorColumns := map[string]string{}
			for table, column := range followed {
				cursorColumns[strings.ToUpper(table)] = column
			}
			src := prepare(settings(auth.clientID, map[string]any{"cursor_columns": cursorColumns}), auth.secret)

			// A connection test: the test's tables with their columns and keys, and
			// the warning for the tables read in full.
			d, err := kind.Discover(ctx, src)
			if err != nil {
				t.Fatalf("Discover: %v", err)
			}
			byName := map[string]Table{}
			for _, table := range d.Tables {
				byName[table.Name] = table
			}
			for _, table := range []string{people, typed, seq, big} {
				if _, ok := byName[name(table)]; !ok {
					t.Fatalf("Discover lists no %s: %v", table, tableNames(d))
				}
			}
			if pk := byName[name(people)].PrimaryKey; !slices.Equal(pk, []string{"id"}) {
				t.Errorf("%s key %v", people, pk)
			}
			if fks := byName[name(typed)].ForeignKeys; !slices.Equal(fks, []ForeignKey{{Column: "parent_id", ReferencedTable: name(people), ReferencedColumn: "id"}}) {
				t.Errorf("%s foreign keys %+v", typed, fks)
			}
			types := map[string]string{}
			for _, c := range byName[name(typed)].Columns {
				types[c.Name] = c.Type
			}
			t.Logf("%s column types %v", typed, types)
			if len(d.Warnings) == 0 || !strings.Contains(d.Warnings[0], "reads them in full") {
				t.Errorf("Discover warnings %q", d.Warnings)
			}

			// A sync: the cursor taken before the full read, and every table of the
			// test's read into a snapshot.
			synced := src
			synced.ForSync = true
			var follow []Table
			for _, table := range []string{people, typed, seq} {
				follow = append(follow, byName[name(table)])
			}
			start, err := reader.Start(ctx, src, follow)
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			t.Logf("start cursor %s", start.Cursor)
			read := map[string]*snowflakeRows{}
			for _, table := range []string{people, typed, seq, big} {
				w, err := snapshot.NewWriter(t.TempDir(), 2_000_000, 1<<30)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = w.Close() })
				rows := &snowflakeRows{Writer: w}
				began := time.Now()
				downloads.n.Store(0)
				if _, err := kind.Sync(ctx, synced, byName[name(table)], rows); err != nil {
					t.Fatalf("Sync %s: %v", table, err)
				}
				if _, err := w.Hash(byName[name(table)].PrimaryKey); err != nil {
					t.Fatalf("hash %s: %v", table, err)
				}
				t.Logf("read %s: %d rows in %s, %d chunks downloaded", table, w.Rows(), time.Since(began).Round(time.Millisecond), downloads.n.Load())
				if table == big && downloads.n.Load() < 2 {
					t.Errorf("%s came in %d downloads, want several chunks of external links", big, downloads.n.Load())
				}
				read[table] = rows
			}
			for table, want := range map[string]int{people: 3, typed: 3, seq: 3, big: bigRows} {
				if got := len(read[table].rows); got != want {
					t.Errorf("%s read %d rows, want %d", table, got, want)
				}
			}

			// Each type as the kind maps it.
			row := dbxByID(read[typed], "2")
			for column, want := range map[string]string{
				"note": `"two"`, "parent_id": `1`, "born": `"2020-01-01"`, "photo": `"AQL/"`, "tags": `["x","y"]`, "profile": `{"a":[1,2],"b":"x"}`,
				"scores": `{"k":1}`, "flag": `true`, "ratio": `0.25`, "odd": `"NaN"`, "huge": `12345678901234567890123456789012345678`,
				"tiny": `-7`, "small": `0.5`, "doc": `{"a":[1,"x"],"n":12345678901234567890}`,
			} {
				if got := string(mustJSON(t, row[column])); got != want {
					t.Errorf("%s.%s = %s, want %s", typed, column, got, want)
				}
			}
			if changed, _ := row["changed_at"].(string); len(changed) < 19 || strings.HasSuffix(changed, "Z") || changed[10] != 'T' {
				t.Errorf("%s.changed_at = %q, want a wall clock without an offset", typed, changed)
			}
			person := dbxByID(read[people], "1")
			if updated, _ := person["updated_at"].(string); !strings.HasSuffix(updated, "Z") {
				t.Errorf("%s.updated_at = %q, want an instant in UTC", people, updated)
			}
			if person["amount"] != "12.50" {
				t.Errorf("%s.amount = %#v, want \"12.50\"", people, person["amount"])
			}

			// Changes: in each followed table, a row inserted and one updated past
			// the cursor.
			exec("INSERT INTO " + qualified(people) + " VALUES (4, 'Katherine', 3.10, current_timestamp())")
			exec("UPDATE " + qualified(people) + " SET name = 'Grace Hopper', updated_at = current_timestamp() WHERE id = 2")
			exec("INSERT INTO " + qualified(typed) + " (id, parent_id, note, changed_at) VALUES (4, 4, 'four', CAST(current_timestamp() AS TIMESTAMP_NTZ))")
			exec("UPDATE " + qualified(typed) + " SET note = 'two, edited', changed_at = CAST(current_timestamp() AS TIMESTAMP_NTZ) WHERE id = 2")
			exec("INSERT INTO " + qualified(seq) + " VALUES (4, 101, 'd')")
			exec("UPDATE " + qualified(seq) + " SET name = 'b, edited', seq = 100 WHERE id = 2")
			log := &mysqlChangeLog{}
			next, err := reader.Changes(ctx, src, follow, start.Cursor, log)
			if err != nil {
				t.Fatalf("Changes: %v", err)
			}
			t.Logf("next cursor %s", next)
			if len(log.resets) != 0 {
				t.Errorf("resets %v, want none", log.resets)
			}
			for table, edited := range map[string][2]string{
				people: {`"Katherine"`, `"Grace Hopper"`}, typed: {`"four"`, `"two, edited"`}, seq: {`"d"`, `"b, edited"`},
			} {
				upserts := log.upserts(t, name(table), "id")
				column := map[string]string{people: "name", typed: "note", seq: "name"}[table]
				for id, want := range map[string]string{"[4]": edited[0], "[2]": edited[1]} {
					var row map[string]json.RawMessage
					if err := json.Unmarshal([]byte(upserts[id]), &row); err != nil || string(row[column]) != want {
						t.Errorf("%s: the change read of row %s has %s = %s, want %s (all: %v)", table, id, column, row[column], want, upserts)
					}
				}
			}

			// A metric view of the big table: its definition through the read-only
			// credential, never a value; and a view of it at one grain, whose
			// distinct counts are that grain's and don't add up to the whole.
			kpis, daily := prefix+"_kpis", prefix+"_daily"
			exec("CREATE VIEW " + qualified(kpis) + " WITH METRICS LANGUAGE YAML AS $$\nversion: 1.1\nsource: " + name(big) + "\nfilter: id < 10\n" +
				"dimensions:\n  - name: half\n    expr: id % 2\nmeasures:\n  - name: thirds\n    expr: COUNT(DISTINCT id % 3)\n    comment: Distinct remainders\n$$")
			exec("CREATE VIEW " + qualified(daily) + " AS SELECT half, MEASURE(thirds) AS thirds FROM " + qualified(kpis) + " GROUP BY half")
			d, err = kind.Discover(ctx, synced)
			if err != nil {
				t.Fatalf("Discover with a metric view: %v", err)
			}
			defined := map[string]map[string]any{}
			for _, table := range databricksMetricTables {
				rows := &dbxMapRows{}
				if _, err := kind.Sync(ctx, synced, findTable(t, d, table.Name), rows); err != nil {
					t.Fatalf("Sync %s: %v", table.Name, err)
				}
				for _, row := range rows.rows {
					if row["name"] == name(kpis) || row["metric_view"] == name(kpis) {
						defined[table.Name] = row
					}
				}
			}
			t.Logf("the metric view's definition: %v", defined)
			if v := defined[databricksMetricViewsTable]; v["problem"] != nil || v["source"] != name(big) || v["filter"] != "id < 10" {
				t.Errorf("%s = %v", kpis, v)
			}
			if m := defined[databricksMeasuresTable]; m["expression"] != "COUNT(DISTINCT id % 3)" || m["description"] != "Distinct remainders" || m["data_type"] != "BIGINT" {
				t.Errorf("%s's measure = %v", kpis, m)
			}
			if m := defined[databricksDimensionsTable]; m["name"] != "half" || m["expression"] != "id % 2" {
				t.Errorf("%s's dimension = %v", kpis, m)
			}
			// One with a join, synonyms, a format and a window, and one whose
			// source is gone, which Databricks still describes.
			rich, broken := prefix+"_rich", prefix+"_broken"
			exec("CREATE VIEW " + qualified(rich) + " WITH METRICS LANGUAGE YAML AS $$\nversion: 1.1\ncomment: Spend by person\nsource: " + name(typed) +
				"\njoins:\n  - name: person\n    source: " + name(people) + "\n    on: source.parent_id = person.id\n" +
				"dimensions:\n  - name: day\n    expr: born\n  - name: person name\n    expr: person.name\n    display_name: Person\n    synonyms: ['who', 'buyer']\n" +
				"measures:\n  - name: spend\n    expr: SUM(person.amount)\n    display_name: Spend\n    format:\n      type: currency\n      currency_code: USD\n" +
				"  - name: running\n    expr: COUNT(1)\n    window:\n      - order: day\n        range: cumulative\n        semiadditive: last\n$$")
			exec("CREATE VIEW " + qualified(broken) + " WITH METRICS LANGUAGE YAML AS $$\nversion: 1.1\nsource: " + name(seq) +
				"\ndimensions:\n  - name: id\n    expr: id\nmeasures:\n  - name: n\n    expr: COUNT(1)\n$$")
			exec("DROP TABLE " + qualified(seq))
			// No cursor columns: one names the table just dropped.
			plain := prepare(settings(auth.clientID, nil), auth.secret)
			plain.ForSync = true
			if d, err = kind.Discover(ctx, plain); err != nil {
				t.Fatalf("Discover with a broken metric view: %v", err)
			}
			parts := map[string]map[string]any{}
			for _, table := range databricksMetricTables {
				rows := &dbxMapRows{}
				if _, err := kind.Sync(ctx, plain, findTable(t, d, table.Name), rows); err != nil {
					t.Fatalf("Sync %s with a broken metric view: %v", table.Name, err)
				}
				for _, row := range rows.rows {
					if view, ok := row["metric_view"]; ok {
						parts[fmt.Sprint(view, " ", row["name"])] = row
					} else {
						parts[fmt.Sprint(row["name"])] = row
					}
				}
			}
			for _, want := range []struct{ part, column, value string }{
				{name(rich), "comment", "Spend by person"},
				{name(rich), "joins", `[{"name":"person","on":"source.parent_id = person.id","source":"` + name(people) + `"}]`},
				{name(rich) + " person name", "synonyms", "who, buyer"},
				{name(rich) + " person name", "display_name", "Person"},
				{name(rich) + " spend", "expression", "SUM(person.amount)"},
				{name(rich) + " spend", "format", `{"currency_code":"USD","type":"currency"}`},
				{name(rich) + " running", "window", `[{"order":"day","range":"cumulative","semiadditive":"last"}]`},
				{name(broken), "source", name(seq)},
				{name(broken) + " n", "expression", "COUNT(1)"},
			} {
				if got := parts[want.part][want.column]; got != want.value {
					t.Errorf("%s's %s = %v, want %s", want.part, want.column, got, want.value)
				}
			}
			values := &mysqlRawRows{}
			if _, err := kind.Sync(ctx, synced, findTable(t, d, name(daily)), values); err != nil || len(values.rows) != 2 {
				t.Errorf("Sync %s = %v, %v", daily, dbxRows(values), err)
			}

			// A table dropped under a sync: a change read that still follows it
			// fails saying what is missing, and a connection test refuses its
			// cursor column or the choice of it.
			if _, err := reader.Changes(ctx, src, follow, next, &mysqlChangeLog{}); err == nil || !strings.Contains(err.Error(), "TABLE_OR_VIEW_NOT_FOUND") {
				t.Errorf("Changes after %s was dropped = %v", seq, err)
			} else {
				t.Logf("a dropped table's change read: %v", err)
			}
			if _, err := kind.Discover(ctx, src); err == nil || !strings.Contains(err.Error(), name(seq)) {
				t.Errorf("Discover with a dropped table's cursor column = %v", err)
			} else {
				t.Logf("a dropped table's cursor column: %v", err)
			}
			chosen := prepare(settings(auth.clientID, map[string]any{"tables": []string{name(people), name(seq)}}), auth.secret)
			if _, err := kind.Discover(ctx, chosen); err == nil || !strings.Contains(err.Error(), name(seq)) {
				t.Errorf("Discover with a dropped table chosen = %v", err)
			}

			// A catalog the service principal holds no grant on says which
			// grant it lacks (a token reads as its owner, who may hold them).
			if creds.PrivateCatalog != "" && auth.clientID != "" {
				private := prepare(settings(auth.clientID, map[string]any{"catalogs": []string{creds.PrivateCatalog}, "schemas": nil}), auth.secret)
				d, err := kind.Discover(ctx, private)
				switch {
				case err != nil && strings.Contains(err.Error(), "USE CATALOG"):
					t.Logf("a catalog without grants: %v", err)
				case err == nil && len(d.Tables) == 0 && len(d.Unavailable) == 1 && strings.Contains(d.Unavailable[0].Reason, "USE CATALOG"):
					t.Logf("a catalog without grants: %s: %s", d.Unavailable[0].Name, d.Unavailable[0].Reason)
				default:
					t.Errorf("Discover of a catalog without grants = (%+v, %v)", d, err)
				}
				hidden := Table{Name: creds.PrivateCatalog + ".hidden.secret_rows", Columns: []Column{{Name: "id", Type: "INT"}}}
				w, err := snapshot.NewWriter(t.TempDir(), 1000, 1<<20)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = w.Close() })
				if _, err := kind.Sync(ctx, synced, hidden, &snowflakeRows{Writer: w}); err == nil || !strings.Contains(err.Error(), "USE CATALOG") {
					t.Errorf("Sync of a table without grants = %v", err)
				} else {
					t.Logf("a table without grants: %v", err)
				}
			}

			// What a person gets wrong says what to fix, and a wrong secret is a
			// rejected credential.
			var rejected *AuthError
			if _, err := kind.Discover(ctx, prepare(settings(creds.ClientID, nil), "dose-fake-test-secret-0000")); !errors.As(err, &rejected) {
				t.Errorf("Discover with a wrong secret = %v, want a rejected credential", err)
			}
			if _, err := kind.Discover(ctx, prepare(settings("", nil), "dapi-fake-test-token-0000")); !errors.As(err, &rejected) {
				t.Errorf("Discover with a wrong token = %v, want a rejected credential", err)
			}
			wrongWarehouse := settings(auth.clientID, nil)
			wrongWarehouse = json.RawMessage(strings.Replace(string(wrongWarehouse), creds.WarehouseID, "0000000000000000", 1))
			if _, err := kind.Discover(ctx, prepare(wrongWarehouse, auth.secret)); err == nil || !strings.Contains(err.Error(), "warehouse") {
				t.Errorf("Discover on a wrong warehouse = %v", err)
			} else {
				t.Logf("a wrong warehouse: %v", err)
			}
			missing := settings(auth.clientID, map[string]any{"catalogs": []string{prefix + "_no_such_catalog"}, "schemas": nil})
			if _, err := kind.Discover(ctx, prepare(missing, auth.secret)); err == nil || !strings.Contains(err.Error(), "catalog") {
				t.Errorf("Discover of a missing catalog = %v", err)
			} else {
				t.Logf("a missing catalog: %v", err)
			}
		})
	}
}

// dbxCountingTransport counts the requests it sends on.
type dbxCountingTransport struct {
	next http.RoundTripper
	n    atomic.Int64
}

func (c *dbxCountingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.next.RoundTrip(req)
}

// dbxByID is the row of a read whose id is id.
func dbxByID(r *snowflakeRows, id string) map[string]any {
	for _, row := range r.rows {
		if row != nil && row["id"] == json.Number(id) {
			return row
		}
	}
	return nil
}
