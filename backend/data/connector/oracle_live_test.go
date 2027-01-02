package connector

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	goora "github.com/sijms/go-ora/v2"
)

// TestOracleLive runs the oracle kind against a real Oracle Database as the
// syncer does: Prepare, Discover, Start, a full read of every table into a
// snapshot (every type the kind maps, a table larger than one round trip, a
// CLOB of megabytes), changes made as the admin, a change read by each kind
// of cursor column, a reconcile that sees the deletion, TCPS verified by the
// certificate's DN, and the refusals a customer meets (a wrong password, a
// locked account, a user without CREATE SESSION, a service the listener
// doesn't know, TLS on a plain port, a certificate for another name). It
// runs only when FOUNDRY_LIVE_ORACLE holds the database's credentials as JSON:
//
//	{"host": "127.0.0.1", "port": 1521, "service_name": "FREEPDB1",
//	 "admin_user": "system", "admin_password": "…", "private": true,
//	 "tls_port": 2484, "tls_ca": "-----BEGIN CERTIFICATE-----…",
//	 "tls_dn": "CN=oracle-free-live,O=Helix Test"}
//
// private lets the guard reach a database on the test machine (Oracle
// Database Free in Docker: gvenzl/oracle-free); the tls_ fields name a TCPS
// listener and its certificate, whose DN names no host, as orapki makes
// them (without them TCPS isn't tested). The test makes what it reads
// itself, as the admin: a schema of its own, its reader (CREATE SESSION and
// SELECT, as the connection guide says), all dropped after.
func TestOracleLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_ORACLE")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_ORACLE is not set")
	}
	var creds struct {
		Host          string `json:"host"`
		Port          int    `json:"port"`
		ServiceName   string `json:"service_name"`
		AdminUser     string `json:"admin_user"`
		AdminPassword string `json:"admin_password"`
		Private       bool   `json:"private"`
		TLSPort       int    `json:"tls_port"`
		TLSCA         string `json:"tls_ca"`
		TLSDN         string `json:"tls_dn"`
	}
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		t.Fatalf("FOUNDRY_LIVE_ORACLE: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	kind := &oracleKind{guard: Guard{AllowPrivate: creds.Private}}

	admin, err := sql.Open("oracle", goora.BuildUrl(creds.Host, creds.Port, creds.ServiceName, creds.AdminUser, creds.AdminPassword, nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() }) // after the users' cleanup, which uses it
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := admin.ExecContext(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var tablespace string
	if err := admin.QueryRowContext(ctx, "SELECT property_value FROM database_properties WHERE property_name = 'DEFAULT_PERMANENT_TABLESPACE'").Scan(&tablespace); err != nil {
		t.Fatal(err)
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	tag := strings.ToUpper(hex.EncodeToString(suffix))
	owner, reader, nosession := "LIVE_"+tag, "LIVE_READER_"+tag, "LIVE_NOSESSION_"+tag
	password := "Live-" + tag + "-pw1"
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		for _, user := range []string{reader, nosession, owner} {
			if _, err := admin.ExecContext(stop, "DROP USER "+user+" CASCADE"); err != nil {
				t.Errorf("drop %s: %v", user, err)
			}
		}
	})
	for _, user := range []string{owner, reader, nosession} {
		exec(`CREATE USER ` + user + ` IDENTIFIED BY "` + password + `"`)
	}
	exec("ALTER USER " + owner + " QUOTA UNLIMITED ON " + tablespace)
	exec("GRANT CREATE SESSION TO " + reader)
	q := func(table string) string { return owner + "." + table }
	exec("CREATE TYPE " + q("ADDRESS_T") + " AS OBJECT (street VARCHAR2(40))")
	exec("CREATE TABLE " + q("PARENT") + " (id NUMBER(10) PRIMARY KEY, name VARCHAR2(50))")
	exec(`CREATE TABLE ` + q("KINDS") + ` (id NUMBER(10) PRIMARY KEY, parent_id NUMBER(10) REFERENCES ` + q("PARENT") + ` (id),
  n NUMBER, n2 NUMBER(12,2), nneg NUMBER(5,-2), i INTEGER, f FLOAT, bf BINARY_FLOAT, bd BINARY_DOUBLE,
  vc VARCHAR2(20), nvc NVARCHAR2(20), ch CHAR(3), cl CLOB, ncl NCLOB, bl BLOB, r RAW(16), d DATE, ts TIMESTAMP, ts3 TIMESTAMP(3),
  tstz TIMESTAMP WITH TIME ZONE, tsltz TIMESTAMP WITH LOCAL TIME ZONE, iym INTERVAL YEAR TO MONTH, ids INTERVAL DAY TO SECOND,
  x XMLTYPE, rid UROWID, nul VARCHAR2(10), addr ` + q("ADDRESS_T") + `)`)
	exec("INSERT INTO " + q("PARENT") + " VALUES (1, 'one')")
	exec(`INSERT INTO ` + q("KINDS") + ` VALUES (1, 1, 12345678901234567890123456789012345678, 1234567890.12, 12300, -42, 0.1, 1.5, 2.25,
  'héllo', N'☃ snow', 'ab', 'a clob', N'nclob ☃', HEXTORAW('0102FF'), HEXTORAW('DEADBEEF'),
  TIMESTAMP '2024-01-02 03:04:05', TIMESTAMP '2024-01-02 03:04:05.123456', TIMESTAMP '2024-01-02 03:04:05.123',
  TIMESTAMP '2024-01-02 03:04:05.123456 +05:30', TIMESTAMP '2024-01-02 03:04:05.5 +05:00',
  INTERVAL '2-3' YEAR TO MONTH, INTERVAL '1 02:03:04.5' DAY TO SECOND, XMLTYPE('<a b="1">x</a>'), 'AAAAAAAAAAAAAAAAAA', NULL,
  ` + q("ADDRESS_T") + `('1 Main St'))`)
	// 21c and later: JSON; 23ai: BOOLEAN and VECTOR.
	var version int
	if err := admin.QueryRowContext(ctx, "SELECT TO_NUMBER(REGEXP_SUBSTR(version, '^[0-9]+')) FROM product_component_version WHERE ROWNUM = 1").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version >= 23 {
		exec("CREATE TABLE " + q("MODERN") + " (id NUMBER PRIMARY KEY, j JSON, b BOOLEAN, v VECTOR(3, FLOAT32))")
		exec(`INSERT INTO ` + q("MODERN") + ` VALUES (1, JSON('{"a":[1,2]}'), TRUE, '[1,2,3]')`)
	}
	// The rows are a day old, so a time cursor's overlap doesn't reach them.
	follow := map[string]string{"BY_DATE": "UPDATED", "BY_TS": "UPDATED", "BY_TSTZ": "CHANGED", "BY_TSLTZ": "CHANGED", "BY_NUM": "VERSION"}
	for table, typ := range map[string]string{"BY_DATE": "DATE", "BY_TS": "TIMESTAMP", "BY_TSTZ": "TIMESTAMP WITH TIME ZONE", "BY_TSLTZ": "TIMESTAMP WITH LOCAL TIME ZONE", "BY_NUM": "NUMBER"} {
		column := follow[table]
		exec("CREATE TABLE " + q(table) + " (id NUMBER(10) PRIMARY KEY, name VARCHAR2(50), " + column + " " + typ + " NOT NULL)")
		old := "SYSTIMESTAMP - INTERVAL '1' DAY"
		switch typ {
		case "DATE":
			old = "SYSDATE - 1"
		case "TIMESTAMP":
			old = "SYS_EXTRACT_UTC(SYSTIMESTAMP) - INTERVAL '1' DAY"
		case "NUMBER":
			old = "1"
		}
		for id := 1; id <= 3; id++ {
			exec("INSERT INTO " + q(table) + " VALUES (" + strconv.Itoa(id) + ", 'row " + strconv.Itoa(id) + "', " + old + ")")
		}
	}
	exec("CREATE INDEX " + q("BY_DATE_UPDATED") + " ON " + q("BY_DATE") + " (updated)")
	exec("CREATE TABLE " + q("KEYLESS") + " (name VARCHAR2(50), updated DATE)")
	exec("CREATE TABLE " + q("INSERT_ONLY") + " (id NUMBER PRIMARY KEY)")
	// More rows than one round trip fetches, and a CLOB of megabytes.
	const bigRows = 25_000
	exec("CREATE TABLE " + q("BIG") + " (id NUMBER PRIMARY KEY, payload VARCHAR2(100))")
	exec("INSERT INTO " + q("BIG") + " SELECT LEVEL, RPAD('x', 100, 'y') FROM dual CONNECT BY LEVEL <= " + strconv.Itoa(bigRows))
	exec("CREATE TABLE " + q("BIGLOB") + " (id NUMBER PRIMARY KEY, doc CLOB)")
	exec(`DECLARE c CLOB; BEGIN DBMS_LOB.CREATETEMPORARY(c, TRUE); FOR i IN 1..3000 LOOP DBMS_LOB.WRITEAPPEND(c, 1000, RPAD('z', 1000, 'z')); END LOOP;
  INSERT INTO ` + q("BIGLOB") + ` VALUES (1, c); END;`)
	for _, table := range []string{"PARENT", "KINDS", "BY_DATE", "BY_TS", "BY_TSTZ", "BY_TSLTZ", "BY_NUM", "KEYLESS", "BIG", "BIGLOB"} {
		exec("GRANT SELECT ON " + q(table) + " TO " + reader)
	}
	if version >= 23 {
		exec("GRANT SELECT ON " + q("MODERN") + " TO " + reader)
	}
	exec("GRANT INSERT ON " + q("INSERT_ONLY") + " TO " + reader)

	prepare := func(t *testing.T, settings map[string]any, password string) Source {
		t.Helper()
		base := map[string]any{"host": creds.Host, "port": creds.Port, "service_name": creds.ServiceName, "user": strings.ToLower(reader),
			"disable_tls": true, "schemas": []string{strings.ToLower(owner)}}
		maps.Copy(base, settings)
		raw, _ := json.Marshal(base)
		prepared, err := kind.Prepare(Source{Settings: raw, Secret: password})
		if err != nil {
			t.Fatalf("Prepare(%s): %v", raw, err)
		}
		return Source{Settings: prepared, Secret: password, Captures: []Capture{CaptureFull, CaptureCursor}}
	}
	cursors := map[string]string{}
	for table, column := range follow {
		cursors[strings.ToLower(owner+"."+table)] = strings.ToLower(column)
	}
	own := prepare(t, map[string]any{"cursor_columns": cursors}, password)
	d, err := kind.Discover(ctx, own)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	byName := map[string]Table{}
	for _, table := range d.Tables {
		byName[table.Name] = table
	}
	wantTables := []string{q("BIG"), q("BIGLOB"), q("BY_DATE"), q("BY_NUM"), q("BY_TS"), q("BY_TSLTZ"), q("BY_TSTZ"), q("KEYLESS"), q("KINDS"), q("PARENT")}
	if version >= 23 {
		wantTables = append(wantTables, q("MODERN"))
		slices.Sort(wantTables)
	}
	if !slices.Equal(tableNames(d), wantTables) {
		t.Fatalf("tables %v, want %v", tableNames(d), wantTables)
	}
	if !slices.Contains(d.Unavailable, Unavailable{Name: q("INSERT_ONLY"), Reason: "the user may not SELECT from it"}) ||
		!slices.Contains(d.Unavailable, Unavailable{Name: q("KINDS.ADDR"), Reason: "a " + owner + ".ADDRESS_T column, which Helix doesn't read"}) {
		t.Errorf("unavailable %+v", d.Unavailable)
	}
	// A stored table the reader no longer sees may be dropped or revoked; one
	// whose schema is gone is gone.
	stored := own
	stored.ForSync, stored.Stored = true, []string{q("BIG"), q("GONE"), "HELIX_NO_SUCH_SCHEMA.T"}
	if sd, err := kind.Discover(ctx, stored); err != nil ||
		!slices.ContainsFunc(sd.Unavailable, func(u Unavailable) bool { return u.Name == q("GONE") }) ||
		slices.ContainsFunc(sd.Unavailable, func(u Unavailable) bool {
			return u.Name == q("BIG") || strings.HasPrefix(u.Name, "HELIX_NO_SUCH_SCHEMA")
		}) {
		t.Errorf("stored tables: unavailable %+v, %v", sd.Unavailable, err)
	}
	kinds := byName[q("KINDS")]
	types := map[string]string{}
	for _, c := range kinds.Columns {
		types[c.Name] = c.Type
	}
	for column, want := range map[string]string{"ID": "NUMBER(10,0)", "N": "NUMBER", "N2": "NUMBER(12,2)", "NNEG": "NUMBER(5,-2)", "I": "NUMBER(*,0)",
		"F": "FLOAT(126)", "TS": "TIMESTAMP(6)", "TSTZ": "TIMESTAMP(6) WITH TIME ZONE", "TSLTZ": "TIMESTAMP(6) WITH LOCAL TIME ZONE",
		"IYM": "INTERVAL YEAR(2) TO MONTH", "IDS": "INTERVAL DAY(2) TO SECOND(6)", "X": "XMLTYPE", "RID": "UROWID"} {
		if types[column] != want {
			t.Errorf("KINDS.%s is %q, want %q", column, types[column], want)
		}
	}
	if !slices.Equal(kinds.PrimaryKey, []string{"ID"}) || !slices.Equal(kinds.ForeignKeys, []ForeignKey{{Column: "PARENT_ID", ReferencedTable: q("PARENT"), ReferencedColumn: "ID"}}) {
		t.Errorf("KINDS key %v, foreign keys %+v", kinds.PrimaryKey, kinds.ForeignKeys)
	}
	for _, table := range []string{"BY_TS", "BY_TSTZ", "BY_TSLTZ", "BY_NUM"} {
		if !slices.ContainsFunc(d.Warnings, func(w string) bool { return strings.Contains(w, owner+"."+table+"."+follow[table]) }) {
			t.Errorf("no warning that %s's cursor column has no index: %v", table, d.Warnings)
		}
	}
	if slices.ContainsFunc(d.Warnings, func(w string) bool { return strings.Contains(w, "BY_DATE.") }) {
		t.Errorf("warned of BY_DATE's indexed cursor column: %v", d.Warnings)
	}

	// A full read of each table into a snapshot, as a sync does.
	synced := own
	synced.ForSync = true
	full := func(table Table) (*snapshot.Writer, *mysqlRawRows) {
		t.Helper()
		w, err := snapshot.NewWriter(t.TempDir(), 1_000_000, 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.Close() })
		rows := &mysqlRawRows{}
		began := time.Now()
		if _, err := kind.Sync(ctx, synced, table, rowsTee{w, rows}); err != nil {
			t.Fatalf("Sync %s: %v", table.Name, err)
		}
		if _, err := w.Hash(table.PrimaryKey); err != nil {
			t.Fatalf("hash %s: %v", table.Name, err)
		}
		t.Logf("read %s: %d rows in %s", table.Name, w.Rows(), time.Since(began).Round(time.Millisecond))
		return w, rows
	}
	_, kindsRows := full(kinds)
	if len(kindsRows.rows) != 1 {
		t.Fatalf("KINDS read %d rows", len(kindsRows.rows))
	}
	var row map[string]json.RawMessage
	if err := json.Unmarshal(kindsRows.rows[0], &row); err != nil {
		t.Fatal(err)
	}
	for column, want := range map[string]string{
		"ID": `1`, "PARENT_ID": `1`, "N": `12345678901234567890123456789012345678`, "N2": `"1234567890.12"`, "NNEG": `12300`, "I": `-42`,
		"F": `0.1`, "BF": `1.5`, "BD": `2.25`, "VC": `"héllo"`, "NVC": `"☃ snow"`, "CH": `"ab "`, "CL": `"a clob"`, "NCL": `"nclob ☃"`,
		"BL": `"AQL/"`, "R": `"3q2+7w=="`, "D": `"2024-01-02T03:04:05"`, "TS": `"2024-01-02T03:04:05.123456"`, "TS3": `"2024-01-02T03:04:05.123"`,
		"TSTZ": `"2024-01-02T03:04:05.123456+05:30"`, "TSLTZ": `"2024-01-01T22:04:05.5Z"`, "IYM": `"P2Y3M"`, "IDS": `"P1DT2H3M4.5S"`,
		"NUL": `null`,
	} {
		if got := string(row[column]); got != want {
			t.Errorf("KINDS.%s = %s, want %s", column, row[column], want)
		}
	}
	// The XML as its document, and the UROWID as the database writes it.
	var xml, rid, wantRID string
	if err := admin.QueryRowContext(ctx, "SELECT CAST(rid AS VARCHAR2(4000)) FROM "+q("KINDS")).Scan(&wantRID); err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(row["X"], &xml) != nil || strings.TrimSpace(xml) != "<a b=\"1\">x</a>" || json.Unmarshal(row["RID"], &rid) != nil || rid != wantRID {
		t.Errorf("KINDS.X = %s, KINDS.RID = %s (want %s)", row["X"], row["RID"], wantRID)
	}
	if _, ok := row["ADDR"]; ok {
		t.Error("KINDS read its object-type column")
	}
	if version >= 23 {
		_, modern := full(byName[q("MODERN")])
		if len(modern.rows) != 1 || string(modern.rows[0]) != `{"ID":1,"J":{"a":[1,2]},"B":true,"V":[1.0E+000,2.0E+000,3.0E+000]}` {
			t.Errorf("MODERN = %q", modern.rows)
		}
	}
	if w, _ := full(byName[q("BIG")]); w.Rows() != bigRows {
		t.Errorf("BIG read %d rows, want %d", w.Rows(), bigRows)
	}
	if _, lob := full(byName[q("BIGLOB")]); len(lob.rows) != 1 || len(lob.rows[0]) != 3_000_000+len(`{"ID":1,"DOC":""}`) {
		t.Errorf("BIGLOB read %d rows", len(lob.rows))
	}

	// Changes by each kind of cursor column.
	var cursorTables []Table
	for _, table := range d.Tables {
		if kind.Capture(own, table.Name) == CaptureCursor {
			cursorTables = append(cursorTables, table)
		}
	}
	if len(cursorTables) != len(follow) {
		t.Fatalf("follows %d tables, want %d", len(cursorTables), len(follow))
	}
	start, err := kind.Start(ctx, own, cursorTables)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Logf("start cursor %s", start.Cursor)
	store := &eventObjects{objects: map[string][]byte{}, opens: map[string]int{}}
	for table := range follow {
		w, _ := full(byName[q(table)])
		if err := w.Upload(ctx, store, table); err != nil {
			t.Fatal(err)
		}
	}
	// In each: row 4 inserted, row 2 updated past the cursor, row 3 deleted.
	for table, column := range follow {
		now := map[string]string{"BY_DATE": "SYSDATE", "BY_TS": "SYS_EXTRACT_UTC(SYSTIMESTAMP)", "BY_TSTZ": "SYSTIMESTAMP AT TIME ZONE '-07:00'",
			"BY_TSLTZ": "SYSTIMESTAMP", "BY_NUM": "100"}[table]
		next := now
		if table == "BY_NUM" {
			next = "101"
		}
		exec("INSERT INTO " + q(table) + " VALUES (4, 'row 4', " + next + ")")
		exec("UPDATE " + q(table) + " SET name = 'row 2, edited', " + column + " = " + now + " WHERE id = 2")
		exec("DELETE FROM " + q(table) + " WHERE id = 3")
	}
	log := &mysqlChangeLog{}
	next, err := kind.Changes(ctx, own, cursorTables, start.Cursor, log)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	t.Logf("next cursor %s", next)
	if len(log.resets) != 0 {
		t.Errorf("resets %v, want none", log.resets)
	}
	for table := range follow {
		upserts := log.upserts(t, q(table), "ID")
		if !slices.Equal(slices.Sorted(maps.Keys(upserts)), []string{"[2]", "[4]"}) {
			t.Errorf("%s: the change read upserted %v, want rows 2 and 4", table, upserts)
			continue
		}
		var row map[string]json.RawMessage
		if err := json.Unmarshal([]byte(upserts["[2]"]), &row); err != nil || string(row["NAME"]) != `"row 2, edited"` {
			t.Errorf("%s: row 2 read as %s", table, upserts["[2]"])
		}
	}
	// A table the sync then reads in full is asked nothing, and its next read
	// starts where this one's does.
	var whole, after oracleCursors
	if err := errors.Join(json.Unmarshal([]byte(nextReadInFull(t, kind, own, cursorTables, start.Cursor)), &whole), json.Unmarshal(next, &after)); err != nil ||
		len(whole.Tables) != len(cursorTables) || whole.Tables[q("BY_NUM")] != after.Tables[q("BY_NUM")] {
		t.Errorf("read in full: next = %+v, want %+v; %v", whole, after, err)
	}
	// From the new cursor, the number cursor reads nothing more.
	again := &mysqlChangeLog{}
	if _, err := kind.Changes(ctx, own, cursorTables, next, again); err != nil {
		t.Fatalf("Changes again: %v", err)
	}
	if upserts := again.upserts(t, q("BY_NUM"), "ID"); len(upserts) != 0 {
		t.Errorf("BY_NUM: a second change read read %v", upserts)
	}
	// The deletion: the syncer's reconcile reads the table in full and
	// compares it with the stored snapshot.
	for table := range follow {
		w, _ := full(byName[q(table)])
		prev, err := snapshot.Download(ctx, store, table, t.TempDir())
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
			t.Errorf("%s: the reconcile found %+v, %v; want an insert, an update and a delete", table, counts, err)
		}
	}

	t.Run("reads a schema granted whole (23ai)", func(t *testing.T) {
		if version < 23 {
			t.Skip("schema privileges are 23ai's")
		}
		exec("GRANT CREATE SESSION TO " + nosession)
		exec("GRANT SELECT ANY TABLE ON SCHEMA " + owner + " TO " + nosession)
		defer exec("REVOKE CREATE SESSION FROM " + nosession)
		defer exec("REVOKE SELECT ANY TABLE ON SCHEMA " + owner + " FROM " + nosession)
		sd, err := kind.Discover(ctx, prepare(t, map[string]any{"user": nosession}, password))
		if err != nil {
			t.Fatal(err)
		}
		if names := tableNames(sd); !slices.Contains(names, q("INSERT_ONLY")) || !slices.Contains(names, q("KINDS")) {
			t.Errorf("tables %v, want every table of the schema", names)
		}
	})

	t.Run("refuses a cursor on a table without a key, and reads it in full in a sync", func(t *testing.T) {
		src := prepare(t, map[string]any{"cursor_columns": map[string]string{q("KEYLESS"): "UPDATED"}}, password)
		_, err := kind.Discover(ctx, src)
		var inv *InvalidError
		if !errors.As(err, &inv) || !strings.Contains(inv.Message, "has no primary key") {
			t.Errorf("Discover = %v", err)
		}
		src.ForSync = true
		if _, err := kind.Discover(ctx, src); err != nil {
			t.Fatalf("a sync's Discover = %v", err)
		}
		log := &mysqlChangeLog{}
		cursor, _ := json.Marshal(oracleCursors{Tables: map[string]oracleColumnCursor{q("KEYLESS"): {Column: "UPDATED", After: "2024-01-01T00:00:00.000000000"}}})
		if _, err := kind.Changes(ctx, src, []Table{byName[q("KEYLESS")]}, cursor, log); err != nil || log.resets[q("KEYLESS")] != "no primary key" {
			t.Errorf("Changes = %v, resets %v", err, log.resets)
		}
	})

	refusal := func(t *testing.T, src Source, auth bool, want string) {
		t.Helper()
		_, err := kind.Discover(ctx, src)
		var refusedErr *RefusedError
		var authErr *AuthError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, want) || errors.As(err, &authErr) != auth ||
			strings.Contains(refusedErr.Message, password) {
			t.Errorf("Discover = %v, want %q (credential refused: %v)", err, want, auth)
		}
		t.Logf("%v", err)
	}
	t.Run("words a wrong password as a rejected credential", func(t *testing.T) {
		refusal(t, prepare(t, nil, password+"x"), true, "refused the user name or password")
	})
	t.Run("words a service the listener doesn't know", func(t *testing.T) {
		refusal(t, prepare(t, map[string]any{"service_name": "NO_SUCH_SERVICE"}, password), false, "doesn't know service NO_SUCH_SERVICE")
	})
	t.Run("words a user without CREATE SESSION", func(t *testing.T) {
		refusal(t, prepare(t, map[string]any{"user": nosession}, password), false, "GRANT CREATE SESSION TO "+nosession)
	})
	t.Run("words TLS on a plain port", func(t *testing.T) {
		refusal(t, prepare(t, map[string]any{"disable_tls": false}, password), false, "closed the connection as TLS began")
	})
	t.Run("words no TLS on a TCPS port", func(t *testing.T) {
		if creds.TLSPort == 0 {
			t.Skip("no tls_port")
		}
		refusal(t, prepare(t, map[string]any{"port": creds.TLSPort}, password), false, "is the listener's TCPS port, choose TLS")
	})
	t.Run("words a locked account as a rejected credential", func(t *testing.T) {
		exec("ALTER USER " + reader + " ACCOUNT LOCK")
		defer exec("ALTER USER " + reader + " ACCOUNT UNLOCK")
		refusal(t, prepare(t, nil, password), true, "is locked")
	})
	t.Run("refuses a private host through the hosted guard", func(t *testing.T) {
		if net.ParseIP(creds.Host) == nil || !creds.Private {
			t.Skip("the database is on a public host")
		}
		_, err := (&oracleKind{guard: Guard{}}).Discover(ctx, own)
		var inv *InvalidError
		if !errors.As(err, &inv) || !strings.Contains(inv.Message, "not on the public internet") {
			t.Errorf("Discover = %v", err)
		}
	})
	t.Run("reads over TCPS, verified by the certificate's DN", func(t *testing.T) {
		if creds.TLSPort == 0 {
			t.Skip("no tls_port")
		}
		tls := map[string]any{"disable_tls": false, "port": creds.TLSPort, "ca": creds.TLSCA, "server_cert_dn": creds.TLSDN}
		src := prepare(t, tls, password)
		td, err := kind.Discover(ctx, src)
		if err != nil {
			t.Fatalf("Discover over TCPS: %v", err)
		}
		src.ForSync = true
		w := &mysqlRawRows{}
		if _, err := kind.Sync(ctx, src, findTable(t, td, q("PARENT")), w); err != nil || len(w.rows) != 1 || string(w.rows[0]) != `{"ID":1,"NAME":"one"}` {
			t.Errorf("Sync over TCPS = (%q, %v)", w.rows, err)
		}
		// The session is TCPS, as the database sees it.
		s, _ := oracleSettings(src)
		db, conn, err := kind.conn(ctx, s, password, oraclePrefetch)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		defer conn.Close()
		var protocol string
		if err := conn.QueryRowContext(ctx, "SELECT SYS_CONTEXT('USERENV', 'NETWORK_PROTOCOL') FROM dual").Scan(&protocol); err != nil || !strings.EqualFold(protocol, "tcps") {
			t.Errorf("the session's protocol is %q (%v)", protocol, err)
		}
		for name, c := range map[string]struct {
			settings map[string]any
			want     string
		}{
			"another DN":     {map[string]any{"server_cert_dn": "CN=someone-else,O=Helix Test"}, "is for CN=oracle-free-live,O=Helix Test, not the DN given"},
			"part of the DN": {map[string]any{"server_cert_dn": "CN=oracle-free-live"}, "is for CN=oracle-free-live,O=Helix Test, not the DN given"},
			"the host name":  {map[string]any{"server_cert_dn": ""}, "isn't for host " + creds.Host},
			"without the CA": {map[string]any{"ca": ""}, "isn't signed by a CA Helix trusts"},
		} {
			settings := maps.Clone(c.settings)
			for k, v := range tls {
				if _, ok := settings[k]; !ok {
					settings[k] = v
				}
			}
			t.Run(name, func(t *testing.T) { refusal(t, prepare(t, settings, password), false, c.want) })
		}
	})
}

// rowsTee writes a full read's rows to a snapshot and keeps them.
type rowsTee struct {
	*snapshot.Writer
	rows *mysqlRawRows
}

func (r rowsTee) WriteJSON(row []byte) error {
	if err := r.rows.WriteJSON(row); err != nil {
		return err
	}
	return r.Writer.WriteJSON(row)
}
