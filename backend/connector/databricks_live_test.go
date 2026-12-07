package connector

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/snapshot"
)

// TestDatabricksLive runs the databricks kind against a real workspace, as
// the syncer does: Prepare, Discover, Start, a full read of every table of
// the test's into a snapshot (one large enough to come in several chunks of
// external links), changes made through the Statement Execution API, a
// change read that sees them, and the refusals of a wrong secret, warehouse
// and catalog. It runs only when FOUNDRY_LIVE_DATABRICKS holds the
// workspace's credentials as JSON:
//
//	{"workspace_url": "https://dbc-….cloud.databricks.com", "warehouse_id": "…",
//	 "client_id": "<service principal's application ID>", "client_secret": "dose…",
//	 "token": "dapi… (a personal access token, the other way in; optional)",
//	 "writer_token": "dapi… (makes and drops the test's tables; optional, else the reader's credential)",
//	 "catalog": "foundry_test", "schema": "live"}
//
// The workspace is set up as the connection guide says: the service
// principal with an OAuth secret for the sql scope, Can use on the warehouse,
// and USE CATALOG, USE SCHEMA and SELECT on the catalog. The writer (or, with
// none, the principal) also holds CREATE TABLE and MODIFY on the schema:
//
//	GRANT USE CATALOG ON CATALOG foundry_test TO `<application ID>`;
//	GRANT USE SCHEMA, SELECT, CREATE TABLE, MODIFY ON SCHEMA foundry_test.live TO `<writer>`;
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
	}
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		t.Fatalf("FOUNDRY_LIVE_DATABRICKS: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "databricks")
	reader := kind.(ChangeReader)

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
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	prefix := "foundry_live_" + hex.EncodeToString(suffix)
	people, typed, seq, big := prefix+"_people", prefix+"_typed", prefix+"_seq", prefix+"_big"
	name := func(table string) string { return creds.Catalog + "." + creds.Schema + "." + table }
	qualified := func(table string) string { return databricksTableName(name(table)) }
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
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
		"odd DOUBLE, huge DECIMAL(38,0), tiny TINYINT, small FLOAT, " +
		"CONSTRAINT " + prefix + "_typed_pk PRIMARY KEY (id), CONSTRAINT " + prefix + "_typed_fk FOREIGN KEY (parent_id) REFERENCES " + qualified(people) + ")")
	exec("CREATE TABLE " + qualified(seq) + " (id INT NOT NULL, seq BIGINT, name STRING, CONSTRAINT " + prefix + "_seq_pk PRIMARY KEY (id))")
	const bigRows = 1_000_000
	exec("CREATE TABLE " + qualified(big) + " AS SELECT id, sha2(CAST(id AS STRING), 256) AS body FROM range(1000000)")
	exec("INSERT INTO " + qualified(people) + " VALUES (1, 'Ada', 12.50, current_timestamp()), (2, 'Grace', 7.00, current_timestamp()), " +
		"(3, 'Alan', 0.99, current_timestamp())")
	exec("INSERT INTO " + qualified(typed) + " SELECT id, 1, note, CAST(current_timestamp() AS TIMESTAMP_NTZ), DATE'2020-01-01', X'0102FF', " +
		"array('x', 'y'), named_struct('a', array(1, 2), 'b', 'x'), map('k', 1), true, 0.25, double('NaN'), " +
		"12345678901234567890123456789012345678, -7, 0.5 FROM VALUES (1, 'one'), (2, 'two'), (3, 'three') AS v(id, note)")
	exec("INSERT INTO " + qualified(seq) + " VALUES (1, 1, 'a'), (2, 2, 'b'), (3, 3, 'c')")

	followed := map[string]string{name(people): "UPDATED_AT", name(typed): "changed_at", name(seq): "seq"}
	cursorColumns := map[string]string{}
	for table, column := range followed {
		cursorColumns[strings.ToUpper(table)] = column
	}
	src := prepare(settings(creds.ClientID, map[string]any{"cursor_columns": cursorColumns}), creds.ClientSecret)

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
		if _, err := kind.Sync(ctx, synced, byName[name(table)], rows); err != nil {
			t.Fatalf("Sync %s: %v", table, err)
		}
		if _, err := w.Hash(byName[name(table)].PrimaryKey); err != nil {
			t.Fatalf("hash %s: %v", table, err)
		}
		t.Logf("read %s: %d rows in %s", table, w.Rows(), time.Since(began).Round(time.Millisecond))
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
		"tiny": `-7`, "small": `0.5`,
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

	// A personal access token reads the same.
	if creds.Token != "" {
		if _, err := kind.Discover(ctx, prepare(settings("", nil), creds.Token)); err != nil {
			t.Errorf("Discover with the personal access token: %v", err)
		}
	}

	// What a person gets wrong says what to fix, and a wrong secret is a
	// rejected credential.
	var rejected *AuthError
	if _, err := kind.Discover(ctx, prepare(settings(creds.ClientID, nil), "dose"+strings.Repeat("0", 32))); !errors.As(err, &rejected) {
		t.Errorf("Discover with a wrong secret = %v, want a rejected credential", err)
	}
	if _, err := kind.Discover(ctx, prepare(settings("", nil), "dapi"+strings.Repeat("0", 32))); !errors.As(err, &rejected) {
		t.Errorf("Discover with a wrong token = %v, want a rejected credential", err)
	}
	wrongWarehouse := settings(creds.ClientID, nil)
	wrongWarehouse = json.RawMessage(strings.Replace(string(wrongWarehouse), creds.WarehouseID, "0000000000000000", 1))
	if _, err := kind.Discover(ctx, prepare(wrongWarehouse, creds.ClientSecret)); err == nil || !strings.Contains(err.Error(), "warehouse") {
		t.Errorf("Discover on a wrong warehouse = %v", err)
	} else {
		t.Logf("a wrong warehouse: %v", err)
	}
	missing := settings(creds.ClientID, map[string]any{"catalogs": []string{prefix + "_no_such_catalog"}, "schemas": nil})
	if _, err := kind.Discover(ctx, prepare(missing, creds.ClientSecret)); err == nil || !strings.Contains(err.Error(), "catalog") {
		t.Errorf("Discover of a missing catalog = %v", err)
	} else {
		t.Logf("a missing catalog: %v", err)
	}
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
