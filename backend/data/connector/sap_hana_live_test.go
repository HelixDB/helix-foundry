package connector

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/snapshot"
)

// SAPHanaLiveCredentials are FOUNDRY_LIVE_SAP_HANA's: an SAP HANA tenant
// database and a user that may create schemas and users there (SYSTEM on
// SAP HANA express edition, DBADMIN on SAP HANA Cloud). Private allows a
// private address, for a server on the test machine's own network.
type SAPHanaLiveCredentials struct {
	Host          string `json:"host"`
	Port          int    `json:"port"`
	AdminUser     string `json:"admin_user"`
	AdminPassword string `json:"admin_password"`
	DisableTLS    bool   `json:"disable_tls"`
	CA            string `json:"ca"`
	Private       bool   `json:"private"`
}

// SAPHanaLive reads FOUNDRY_LIVE_SAP_HANA, skipping t without it, and
// returns the credentials and an admin connection.
func SAPHanaLive(t *testing.T) (SAPHanaLiveCredentials, *sql.DB) {
	t.Helper()
	raw := os.Getenv("FOUNDRY_LIVE_SAP_HANA")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_SAP_HANA is not set")
	}
	var creds SAPHanaLiveCredentials
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		t.Fatalf("FOUNDRY_LIVE_SAP_HANA: %v", err)
	}
	k := &sapHanaKind{guard: Guard{AllowPrivate: creds.Private}}
	admin, err := k.open(SAPHanaSettings{Host: creds.Host, Port: creds.Port, User: creds.AdminUser, DisableTLS: creds.DisableTLS, CA: creds.CA},
		creds.AdminPassword)
	if err != nil {
		t.Fatal(err)
	}
	admin.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = admin.Close() })
	return creds, admin
}

// TestSAPHanaLive runs the sap_hana kind against a real SAP HANA database,
// as the syncer does: Prepare, Discover, a full read of every table into a
// snapshot, Start, changes made as the admin, a change read by each kind of
// cursor column, a full read again whose comparison sees the deletion, and
// the refusals a customer meets (a wrong password, a user whose initial
// password must change, a table the user may not read, a closed port). It
// runs only when FOUNDRY_LIVE_SAP_HANA holds the credentials as JSON:
//
//	{"host": "<instance>.hana.<region>.hanacloud.ondemand.com", "port": 443,
//	 "admin_user": "DBADMIN", "admin_password": "…"}
//
// or, for SAP HANA express edition in Docker on the test machine's network,
//
//	{"host": "10.0.0.5", "port": 39041, "admin_user": "SYSTEM",
//	 "admin_password": "…", "disable_tls": true, "private": true}
//
// The test makes what it reads itself, as the admin: a schema, a reader
// with SELECT on it (as the connection guide says), a schema the reader may
// not read and a user whose password must change, all dropped after.
func TestSAPHanaLive(t *testing.T) {
	creds, admin := SAPHanaLive(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: creds.Private}, S3Options{}, EventsOptions{}), "sap_hana")
	reader := kind.(ChangeReader)
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := admin.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	tag := strings.ToUpper(hex.EncodeToString(suffix))
	schema, hidden, user, fresh := "LIVE_"+tag, "LIVE_HIDDEN_"+tag, "FOUNDRY_"+tag, "FRESH_"+tag
	password := "Rd-" + hex.EncodeToString(suffix) + "-Pw9"
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		for _, stmt := range []string{"DROP SCHEMA " + sapHanaIdentifier(schema) + " CASCADE", "DROP SCHEMA " + sapHanaIdentifier(hidden) + " CASCADE",
			"DROP USER " + user + " CASCADE", "DROP USER " + fresh + " CASCADE"} {
			if _, err := admin.ExecContext(stop, stmt); err != nil {
				t.Errorf("%s: %v", stmt, err)
			}
		}
	})
	exec("CREATE USER " + user + ` PASSWORD "` + password + `" NO FORCE_FIRST_PASSWORD_CHANGE`)
	exec("CREATE USER " + fresh + ` PASSWORD "` + password + `"`)
	exec("CREATE SCHEMA " + sapHanaIdentifier(schema))
	exec("CREATE SCHEMA " + sapHanaIdentifier(hidden))
	q := func(table string) string { return sapHanaTableName(schema + "." + table) }
	// KINDS holds every type the kind maps; BY_TIME follows a TIMESTAMP the
	// application writes, BY_SECOND a SECONDDATE, BY_INT an integer
	// version; EVENTS has no key and more rows than a fetch brings.
	for _, stmt := range []string{
		"CREATE COLUMN TABLE " + q("PARENT") + " (ID INTEGER PRIMARY KEY, NAME NVARCHAR(50))",
		"CREATE COLUMN TABLE " + q("KINDS") + ` (ID INTEGER PRIMARY KEY, PARENT_ID INTEGER REFERENCES ` + q("PARENT") + ` (ID), TI TINYINT, SI SMALLINT,
  BI BIGINT, DEC DECIMAL(38,10), DEC0 DECIMAL(12,4), DECF DECIMAL, SDEC SMALLDECIMAL, R REAL, DBL DOUBLE, B BOOLEAN, BF BOOLEAN, D DATE, T TIME,
  SD SECONDDATE, TS TIMESTAMP, VC VARCHAR(20), NVC NVARCHAR(50), AN ALPHANUM(10), VB VARBINARY(10), BL BLOB, CL CLOB, NCL NCLOB, BIG NCLOB,
  GEO ST_GEOMETRY, PT ST_POINT, NUL NVARCHAR(10), "lower case" NVARCHAR(10))`,
		"CREATE ROW TABLE " + q("BY_TIME") + " (ID INTEGER PRIMARY KEY, NAME NVARCHAR(50), UPDATED_AT TIMESTAMP NOT NULL)",
		"CREATE COLUMN TABLE " + q("BY_SECOND") + " (ID INTEGER PRIMARY KEY, NAME NVARCHAR(50), CHANGED_AT SECONDDATE NOT NULL)",
		"CREATE COLUMN TABLE " + q("BY_INT") + " (ID INTEGER PRIMARY KEY, NAME NVARCHAR(50), VERSION BIGINT NOT NULL)",
		"CREATE COLUMN TABLE " + q("EVENTS") + " (SEQ INTEGER, KIND VARCHAR(20))",
		"CREATE COLUMN TABLE " + sapHanaTableName(hidden+".SECRET") + " (ID INTEGER PRIMARY KEY)",
	} {
		exec(stmt)
	}
	exec("INSERT INTO " + q("PARENT") + " VALUES (1, 'one')")
	// A LOB is written in a transaction: SAP HANA streams none in auto-commit.
	tx, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO `+q("KINDS")+` VALUES (1, 1, 255, -32768, 9223372036854775807, -1234567890123456789012345678.0123456789, 11.25,
  0.00000015, 123.45, 2.5, 1.5, TRUE, FALSE, '2024-01-02', '03:04:05', '2024-01-02 03:04:05', '2024-01-02 03:04:05.1234567', 'plain', N'héllo ☃ 𝄞',
  'AB12', x'0102FF', x'DEADBEEF', 'clob text', N'nclob ☃', ?, NEW ST_POINT('POINT (1 2)'), NEW ST_POINT(3, 4), NULL, 'x')`, strings.Repeat("ab", 50000)); err != nil {
		t.Fatalf("insert KINDS: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	day := "ADD_DAYS(CURRENT_UTCTIMESTAMP, -1)"
	exec("INSERT INTO " + q("BY_TIME") + " VALUES (1, 'a', " + day + ")")
	exec("INSERT INTO " + q("BY_TIME") + " VALUES (2, 'b', " + day + ")")
	exec("INSERT INTO " + q("BY_TIME") + " VALUES (3, 'c', " + day + ")")
	exec("INSERT INTO " + q("BY_SECOND") + " SELECT ID, NAME, " + day + " FROM " + q("BY_TIME"))
	exec("INSERT INTO " + q("BY_INT") + " SELECT ID, NAME, ID FROM " + q("BY_TIME"))
	exec("INSERT INTO " + q("EVENTS") + " SELECT GENERATED_PERIOD_START, CASE MOD(GENERATED_PERIOD_START, 2) WHEN 0 THEN 'click' ELSE 'view' END FROM SERIES_GENERATE_INTEGER(1, 1, 2501)")
	exec("GRANT SELECT ON SCHEMA " + sapHanaIdentifier(schema) + " TO " + user)

	prepare := func(t *testing.T, settings map[string]any, password string) Source {
		t.Helper()
		prepared, err := kind.Prepare(Source{Settings: mustJSON(t, settings), Secret: password})
		if err != nil {
			t.Fatalf("Prepare(%v): %v", settings, err)
		}
		return Source{Settings: prepared, Secret: password, Captures: everyCapture}
	}
	as := func(change map[string]any) map[string]any {
		s := map[string]any{"host": creds.Host, "port": creds.Port, "user": strings.ToLower(user), "disable_tls": creds.DisableTLS, "ca": creds.CA}
		maps.Copy(s, change)
		return s
	}

	// Every schema the reader can read: the test's, never SAP's own or the
	// one it may not read.
	every := prepare(t, as(nil), password)
	d, err := kind.Discover(ctx, every)
	if err != nil {
		t.Fatalf("Discover every schema: %v", err)
	}
	t.Logf("every schema: %v", tableNames(d))
	for _, name := range tableNames(d) {
		if !strings.HasPrefix(name, schema+".") {
			t.Errorf("Discover listed %s", name)
		}
	}

	follow := map[string]string{schema + ".BY_TIME": "updated_at", schema + ".BY_SECOND": "CHANGED_AT", schema + ".BY_INT": "version"}
	own := prepare(t, as(map[string]any{"schemas": []string{strings.ToLower(schema), "no_such_schema"}, "cursor_columns": follow}), password)
	d, err = kind.Discover(ctx, own)
	if err != nil {
		t.Fatalf("Discover %s: %v", schema, err)
	}
	want := []string{"BY_INT", "BY_SECOND", "BY_TIME", "EVENTS", "KINDS", "PARENT"}
	for i := range want {
		want[i] = schema + "." + want[i]
	}
	if !slices.Equal(tableNames(d), want) {
		t.Fatalf("tables %v, want %v", tableNames(d), want)
	}
	if !slices.Equal(d.Unavailable, []Unavailable{{Name: "NO_SUCH_SCHEMA",
		Reason: `no table the user can read; GRANT SELECT ON SCHEMA "NO_SUCH_SCHEMA" TO the user, or check the name's case`}}) {
		t.Errorf("unavailable %+v", d.Unavailable)
	}
	tables := map[string]Table{}
	for _, table := range d.Tables {
		tables[strings.TrimPrefix(table.Name, schema+".")] = table
	}
	if est := tables["EVENTS"].EstimatedRows; est == nil || *est != 2500 {
		t.Errorf("EVENTS estimates %v rows, want 2500", est)
	}
	if pk := tables["KINDS"].PrimaryKey; !slices.Equal(pk, []string{"ID"}) || len(tables["EVENTS"].PrimaryKey) != 0 {
		t.Errorf("KINDS key %v, EVENTS key %v", pk, tables["EVENTS"].PrimaryKey)
	}
	if fks := tables["KINDS"].ForeignKeys; !slices.Equal(fks, []ForeignKey{{Column: "PARENT_ID", ReferencedTable: schema + ".PARENT", ReferencedColumn: "ID"}}) {
		t.Errorf("KINDS foreign keys %+v", fks)
	}
	types := map[string]string{}
	for _, c := range tables["KINDS"].Columns {
		types[c.Name] = c.Type
	}
	t.Logf("KINDS types %v", types)
	for column, typ := range map[string]string{"DEC": "DECIMAL(38,10)", "DEC0": "DECIMAL(12,4)", "DECF": "DECIMAL", "GEO": "ST_GEOMETRY",
		"PT": "ST_POINT", "TS": "TIMESTAMP", "SD": "SECONDDATE", "B": "BOOLEAN", "NCL": "NCLOB", "lower case": "NVARCHAR(10)"} {
		if types[column] != typ {
			t.Errorf("KINDS.%s is %s, want %s", column, types[column], typ)
		}
	}

	// Each type as the kind maps it.
	kindsRows := &mysqlRawRows{}
	if _, err := kind.Sync(ctx, own, tables["KINDS"], kindsRows); err != nil || len(kindsRows.rows) != 1 {
		t.Fatalf("Sync KINDS = (%d rows, %v)", len(kindsRows.rows), err)
	}
	var kinds map[string]json.RawMessage
	if err := json.Unmarshal(kindsRows.rows[0], &kinds); err != nil {
		t.Fatal(err)
	}
	t.Logf("KINDS row %s", strings.ReplaceAll(string(kindsRows.rows[0]), strings.Repeat("ab", 50000), "abab…"))
	for column, want := range map[string]string{
		"ID": `1`, "PARENT_ID": `1`, "TI": `255`, "SI": `-32768`, "BI": `9223372036854775807`, "DEC": `"-1234567890123456789012345678.0123456789"`,
		"DEC0": `"11.2500"`, "DECF": `"0.00000015"`, "SDEC": `"123.45"`, "R": `2.5`, "DBL": `1.5`, "B": `true`, "BF": `false`,
		"D": `"2024-01-02"`, "T": `"03:04:05"`, "SD": `"2024-01-02T03:04:05"`, "TS": `"2024-01-02T03:04:05.1234567"`, "VC": `"plain"`,
		"NVC": `"héllo ☃ 𝄞"`, "AN": `"AB12"`, "VB": `"AQL/"`, "BL": `"3q2+7w=="`, "CL": `"clob text"`, "NCL": `"nclob ☃"`,
		"GEO": `"POINT (1 2)"`, "PT": `"POINT (3 4)"`, "NUL": `null`, "lower case": `"x"`,
	} {
		if got := string(kinds[column]); got != want {
			t.Errorf("KINDS.%s = %s, want %s", column, got, want)
		}
	}
	var big string
	if err := json.Unmarshal(kinds["BIG"], &big); err != nil || big != strings.Repeat("ab", 50000) {
		t.Errorf("KINDS.BIG: %d characters, %v", len(big), err)
	}

	// A full read of each table into a snapshot, as a sync does.
	synced := own
	synced.ForSync = true
	full := func(table Table) *snapshot.Writer {
		t.Helper()
		w, err := snapshot.NewWriter(t.TempDir(), 1_000_000, 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.Close() })
		if _, err := kind.Sync(ctx, synced, table, &snowflakeRows{Writer: w}); err != nil {
			t.Fatalf("Sync %s: %v", table.Name, err)
		}
		if _, err := w.Hash(table.PrimaryKey); err != nil {
			t.Fatalf("hash %s: %v", table.Name, err)
		}
		return w
	}
	if w := full(tables["EVENTS"]); w.Rows() != 2500 {
		t.Errorf("EVENTS read %d rows, want 2500", w.Rows())
	}

	var cursorTables []Table
	for _, table := range d.Tables {
		if reader.Capture(own, table.Name) == CaptureCursor {
			cursorTables = append(cursorTables, table)
		}
	}
	if len(cursorTables) != len(follow) {
		t.Fatalf("follows %d tables, want %d", len(cursorTables), len(follow))
	}
	start, err := reader.Start(ctx, own, cursorTables)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Logf("start cursor %s", start.Cursor)
	store := &eventObjects{objects: map[string][]byte{}, opens: map[string]int{}}
	for _, table := range cursorTables {
		if err := full(table).Upload(ctx, store, table.Name); err != nil {
			t.Fatal(err)
		}
	}
	// In each: row 4 inserted, row 2 updated past the cursor, row 3 deleted.
	for _, c := range []struct{ table, column, inserted, updated string }{
		{"BY_TIME", "UPDATED_AT", "CURRENT_UTCTIMESTAMP", "CURRENT_UTCTIMESTAMP"},
		{"BY_SECOND", "CHANGED_AT", "CURRENT_UTCTIMESTAMP", "CURRENT_UTCTIMESTAMP"},
		{"BY_INT", "VERSION", "101", "100"},
	} {
		exec("INSERT INTO " + q(c.table) + " VALUES (4, 'd', " + c.inserted + ")")
		exec("UPDATE " + q(c.table) + " SET NAME = 'b, edited', " + sapHanaIdentifier(c.column) + " = " + c.updated + " WHERE ID = 2")
		exec("DELETE FROM " + q(c.table) + " WHERE ID = 3")
	}
	log := &mysqlChangeLog{}
	next, err := reader.Changes(ctx, own, cursorTables, start.Cursor, log)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	t.Logf("next cursor %s", next)
	if len(log.resets) != 0 {
		t.Errorf("resets %v, want none", log.resets)
	}
	for _, table := range cursorTables {
		upserts := log.upserts(t, table.Name, "ID")
		if !slices.Equal(slices.Sorted(maps.Keys(upserts)), []string{"[2]", "[4]"}) {
			t.Errorf("%s: the change read upserted %v, want rows 2 and 4", table.Name, upserts)
			continue
		}
		var row map[string]json.RawMessage
		if err := json.Unmarshal([]byte(upserts["[2]"]), &row); err != nil || string(row["NAME"]) != `"b, edited"` {
			t.Errorf("%s: row 2 read as %s", table.Name, upserts["[2]"])
		}
	}
	// A table the sync then reads in full is asked nothing, and its next read
	// starts where this one's does.
	var whole, after sapHanaCursors
	if err := errors.Join(json.Unmarshal([]byte(nextReadInFull(t, reader, own, cursorTables, start.Cursor)), &whole), json.Unmarshal(next, &after)); err != nil ||
		len(whole.Tables) != len(cursorTables) || whole.Tables[schema+".BY_INT"] != after.Tables[schema+".BY_INT"] {
		t.Errorf("read in full: next = %+v, want %+v; %v", whole, after, err)
	}
	// From the new cursor, the integer cursor reads nothing more.
	again := &mysqlChangeLog{}
	if _, err := reader.Changes(ctx, own, cursorTables, next, again); err != nil {
		t.Fatalf("Changes again: %v", err)
	}
	if upserts := again.upserts(t, schema+".BY_INT", "ID"); len(upserts) != 0 {
		t.Errorf("BY_INT: a second change read read %v", upserts)
	}
	// The deletion: the syncer's reconcile reads the table in full and
	// compares it with the stored snapshot.
	for _, table := range cursorTables {
		w := full(table)
		prev, err := snapshot.Download(ctx, store, table.Name, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		batch, err := snapshot.NewBatchWriter(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		counts, err := snapshot.Compare(prev, w, false, batch)
		_ = batch.Close()
		if err != nil || counts != (snapshot.Counts{Inserts: 1, Updates: 1, Deletes: 1}) {
			t.Errorf("%s: the reconcile found %+v, %v; want an insert, an update and a delete", table.Name, counts, err)
		}
	}

	t.Run("reads a table in full whose cursor changed or can't be read", func(t *testing.T) {
		stale := mustJSON(t, sapHanaCursors{Tables: map[string]sapHanaColumnCursor{
			schema + ".BY_TIME": {Column: "OTHER", After: "2026-01-02 03:04:05.0000000"}, schema + ".BY_SECOND": {Column: "CHANGED_AT", After: "42"},
			schema + ".BY_INT": {Column: "VERSION", After: "x"},
		}})
		log := &mysqlChangeLog{}
		if _, err := reader.Changes(ctx, own, cursorTables, stale, log); err != nil {
			t.Fatalf("Changes: %v", err)
		}
		if len(log.resets) != 3 {
			t.Errorf("resets %v, want every table", log.resets)
		}
	})

	t.Run("refuses a cursor column on a table without a key", func(t *testing.T) {
		src := prepare(t, as(map[string]any{"schemas": []string{schema}, "cursor_columns": map[string]string{schema + ".EVENTS": "SEQ"}}), password)
		if _, err := kind.Discover(ctx, src); err == nil || !strings.Contains(err.Error(), "has no primary key") {
			t.Errorf("Discover = %v, want the missing key named", err)
		}
	})

	t.Run("words a wrong password as a rejected credential", func(t *testing.T) {
		_, err := kind.Discover(ctx, prepare(t, as(nil), password+"x"))
		var authErr *AuthError
		var refusedErr *RefusedError
		if !errors.As(err, &authErr) || !errors.As(err, &refusedErr) || strings.Contains(refusedErr.Message, password) {
			t.Errorf("Discover = %v, want a rejected credential", err)
		}
		t.Logf("wrong password: %v", err)
	})

	t.Run("words a user whose initial password must change as a rejected credential", func(t *testing.T) {
		_, err := kind.Discover(ctx, prepare(t, as(map[string]any{"user": fresh}), password))
		var authErr *AuthError
		var refusedErr *RefusedError
		if !errors.As(err, &authErr) || !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "password changed first") {
			t.Errorf("Discover = %v, want the password change named", err)
		}
		t.Logf("initial password: %v", err)
	})

	t.Run("words a table the user may not read", func(t *testing.T) {
		src := prepare(t, as(map[string]any{"schemas": []string{hidden}}), password)
		_, err := kind.Discover(ctx, src)
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.HasPrefix(refusedErr.Message, "the user can read no table in the schemas chosen") {
			t.Errorf("Discover %s = %v, want no table named", hidden, err)
		}
		_, err = kind.Sync(ctx, src, Table{Name: hidden + ".SECRET", Columns: []Column{{Name: "ID", Type: "INTEGER"}}}, &mysqlRawRows{})
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "lacks a privilege") {
			t.Errorf("Sync = %v, want the privilege named", err)
		}
		t.Logf("no privilege: %v", err)
	})

	// SAP HANA express edition's own certificate (SAP HANA ClientPKI) is
	// signed by no CA the system trusts and names no host: TLS on is a
	// verification failure, never trusted.
	t.Run("verifies the server's certificate", func(t *testing.T) {
		if !creds.DisableTLS {
			t.Skip("the server's certificate verifies")
		}
		_, err := kind.Discover(ctx, prepare(t, as(map[string]any{"disable_tls": false}), password))
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "TLS verification failed") {
			t.Errorf("Discover with TLS = %v, want a TLS failure", err)
		}
		t.Logf("TLS: %v", err)
	})

	t.Run("words a port nothing answers on", func(t *testing.T) {
		_, err := kind.Discover(ctx, prepare(t, as(map[string]any{"port": 39999}), password))
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "could not connect") {
			t.Errorf("Discover = %v, want could not connect", err)
		}
		t.Logf("closed port: %v", err)
	})

	t.Run("refuses a private address through the hosted guard", func(t *testing.T) {
		if !creds.Private {
			t.Skip("the server is public")
		}
		hosted := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "sap_hana")
		_, err := hosted.Discover(ctx, prepare(t, as(nil), password))
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, "not on the public internet") {
			t.Errorf("Discover = %v, want the private address refused", err)
		}
	})
}
