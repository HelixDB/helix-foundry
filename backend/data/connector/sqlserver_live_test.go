package connector

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/snapshot"
)

// TestSQLServerLive runs the sqlserver kind against a real Azure SQL
// Database, as the syncer does, through the hosted guard and with TLS
// verified against the system roots: Prepare, Discover, Start, a full read of
// every table into a snapshot, changes made as the admin, a change read by
// each kind of cursor column, a full read again whose comparison sees the
// deletion, and the refusals a customer meets (a wrong password, a database
// the login can't open, a server whose firewall doesn't let Helix in, a
// certificate that doesn't name the host). It runs only when
// FOUNDRY_LIVE_SQLSERVER holds the database's credentials as JSON:
//
//	{"host": "<server>.database.windows.net", "database": "foundry_live",
//	 "admin_user": "foundryadmin", "admin_password": "…",
//	 "reader_user": "foundry_reader", "reader_password": "…",
//	 "closed_host": "<another server>.database.windows.net"}
//
// The server uses SQL authentication and its firewall allows the test
// machine's address; closed_host is a second server whose firewall allows
// nothing. The test makes what it reads itself, as the admin: the fixture
// schemas sales, hr and dbo (made once, kept), the reader (a contained user
// with SELECT on them, as the connection guide says), and a schema of its
// own for the changes, dropped after.
func TestSQLServerLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_SQLSERVER")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_SQLSERVER is not set")
	}
	var creds struct {
		Host           string `json:"host"`
		Database       string `json:"database"`
		AdminUser      string `json:"admin_user"`
		AdminPassword  string `json:"admin_password"`
		ReaderUser     string `json:"reader_user"`
		ReaderPassword string `json:"reader_password"`
		ClosedHost     string `json:"closed_host"`
	}
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		t.Fatalf("FOUNDRY_LIVE_SQLSERVER: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "sqlserver")
	reader := kind.(ChangeReader)

	// The admin writes through the driver's own TLS, verified.
	dsn := url.URL{Scheme: "sqlserver", User: url.UserPassword(creds.AdminUser, creds.AdminPassword), Host: creds.Host,
		RawQuery: url.Values{"database": {creds.Database}, "encrypt": {"true"}, "app name": {"helix-foundry-live-test"}}.Encode()}
	admin, err := sql.Open("sqlserver", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() }) // after the schema's cleanup, which uses it
	exec := func(batch string, args ...any) {
		t.Helper()
		if _, err := admin.ExecContext(ctx, batch, args...); err != nil {
			t.Fatalf("%s: %v", batch, err)
		}
	}
	sqlserverLiveFixture(t, exec, creds.ReaderUser, creds.ReaderPassword)

	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	schema := "live_" + hex.EncodeToString(suffix)
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		for _, table := range []string{"kinds", "by_time", "by_offset", "by_int", "by_rowversion", "parent"} {
			if _, err := admin.ExecContext(stop, "DROP TABLE IF EXISTS "+sqlserverName(schema, table)); err != nil {
				t.Errorf("drop %s: %v", table, err)
			}
		}
		if _, err := admin.ExecContext(stop, "DROP SCHEMA IF EXISTS "+sqlserverIdentifier(schema)); err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
	})
	exec("CREATE SCHEMA " + sqlserverIdentifier(schema))
	q := func(table string) string { return sqlserverName(schema, table) }
	// by_time follows a datetime2 the application writes in UTC, by_offset
	// a datetimeoffset, by_int an integer version, by_rowversion the
	// server's own (with a geography and a hierarchyid, which full and
	// change reads both read as text); kinds holds every type the kind maps.
	exec(`CREATE TABLE ` + q("parent") + ` (id INT PRIMARY KEY, name NVARCHAR(50));
CREATE TABLE ` + q("kinds") + ` (id INT PRIMARY KEY, parent_id INT REFERENCES ` + q("parent") + ` (id), guid UNIQUEIDENTIFIER, dt DATETIME,
  dt2 DATETIME2(7), dto DATETIMEOFFSET(7), d DATE, tm TIME(7), sdt SMALLDATETIME, m MONEY, sm SMALLMONEY, dec DECIMAL(38,10),
  num NUMERIC(5,2), b BIT, bf BIT, vb VARBINARY(MAX), vb0 VARBINARY(10), x XML, txt NVARCHAR(MAX), big_txt NVARCHAR(MAX), vc VARCHAR(20),
  f FLOAT, r REAL, big BIGINT, tiny TINYINT, ch CHAR(3), nul NVARCHAR(10), geo GEOGRAPHY, h HIERARCHYID, geo_nul GEOGRAPHY, rv ROWVERSION);
CREATE TABLE ` + q("by_time") + ` (id INT PRIMARY KEY, name NVARCHAR(50), updated_at DATETIME2 NOT NULL INDEX by_time_updated_at);
CREATE TABLE ` + q("by_offset") + ` (id INT PRIMARY KEY, name NVARCHAR(50), changed_at DATETIMEOFFSET NOT NULL);
CREATE TABLE ` + q("by_int") + ` (id INT PRIMARY KEY, name NVARCHAR(50), version BIGINT NOT NULL);
CREATE TABLE ` + q("by_rowversion") + ` (id INT PRIMARY KEY, name NVARCHAR(50), place GEOGRAPHY, node HIERARCHYID, rv ROWVERSION);`)
	exec("INSERT INTO " + q("parent") + " VALUES (1, N'one')")
	exec(`INSERT INTO ` + q("kinds") + ` (id, parent_id, guid, dt, dt2, dto, d, tm, sdt, m, sm, dec, num, b, bf, vb, vb0, x, txt, big_txt, vc, f, r, big, tiny, ch, nul, geo, h, geo_nul)
VALUES (1, 1, '6F9619FF-8B86-D011-B42D-00C04FC964FF', '2024-01-02T03:04:05.123', '2024-01-02T03:04:05.1234567',
  '2024-01-02T03:04:05.1234567+05:30', '2024-01-02', '03:04:05.1234567', '2024-01-02T03:04:00', 922337203685477.5807, -214748.3648,
  -1234567890123456789012345678.0123456789, 123.45, 1, 0, 0x0102FF, 0x, '<a b="1">x</a>', N'héllo ☃ 𝄞', REPLICATE(CAST(N'ab' AS NVARCHAR(MAX)), 50000),
  'plain', 1.5, 2.5, 9223372036854775807, 255, 'abc', NULL, geography::Point(47.65, -122.34, 4326), hierarchyid::Parse('/1/2/'), NULL)`)
	// The rows are a day old, so a time cursor's overlap doesn't reach them.
	exec("INSERT INTO " + q("by_time") + " VALUES (1, N'a', DATEADD(day, -1, SYSUTCDATETIME())), (2, N'b', DATEADD(day, -1, SYSUTCDATETIME())), (3, N'c', DATEADD(day, -1, SYSUTCDATETIME()))")
	exec("INSERT INTO " + q("by_offset") + " VALUES (1, N'a', DATEADD(day, -1, SYSDATETIMEOFFSET())), (2, N'b', DATEADD(day, -1, SWITCHOFFSET(SYSDATETIMEOFFSET(), '+09:00'))), (3, N'c', DATEADD(day, -1, SYSDATETIMEOFFSET()))")
	exec("INSERT INTO " + q("by_int") + " VALUES (1, N'a', 1), (2, N'b', 2), (3, N'c', 3)")
	exec("INSERT INTO " + q("by_rowversion") + " (id, name, place, node) VALUES (1, N'a', NULL, NULL), (2, N'b', geography::Point(51.5, -0.12, 4326), hierarchyid::Parse('/1/')), (3, N'c', NULL, NULL)")
	exec("GRANT SELECT ON SCHEMA::" + sqlserverIdentifier(schema) + " TO " + sqlserverIdentifier(creds.ReaderUser))

	prepare := func(t *testing.T, settings map[string]any, password string) Source {
		t.Helper()
		prepared, err := kind.Prepare(Source{Settings: mustJSON(t, settings), Secret: password})
		if err != nil {
			t.Fatalf("Prepare(%v): %v", settings, err)
		}
		return Source{Settings: prepared, Secret: password, Captures: everyCapture}
	}
	as := func(change map[string]any) map[string]any {
		s := map[string]any{"host": creds.Host, "database": creds.Database, "user": creds.ReaderUser}
		for k, v := range change {
			s[k] = v
		}
		return s
	}

	// A connection test of the fixture's sales schema: its tables with
	// their keys, columns and estimates, and the warning for a cursor
	// column no index starts with.
	sales := prepare(t, as(map[string]any{"schema": "sales", "cursor_columns": map[string]string{"customers": "updated_at", "orders": "row_version"}}), creds.ReaderPassword)
	d, err := kind.Discover(ctx, sales)
	if err != nil {
		t.Fatalf("Discover sales: %v", err)
	}
	t.Logf("sales: tables %v, warnings %q, unavailable %+v", tableNames(d), d.Warnings, d.Unavailable)
	if !slices.Equal(tableNames(d), []string{"customers", "orders"}) {
		t.Fatalf("sales tables %v", tableNames(d))
	}
	byName := map[string]Table{}
	for _, table := range d.Tables {
		byName[table.Name] = table
	}
	for name, rows := range map[string]int64{"customers": sqlserverLiveCustomers, "orders": sqlserverLiveOrders} {
		if est := byName[name].EstimatedRows; est == nil || *est != rows {
			t.Errorf("%s estimates %v rows, want %d", name, est, rows)
		}
	}
	if pk := byName["orders"].PrimaryKey; !slices.Equal(pk, []string{"id"}) {
		t.Errorf("orders key %v", pk)
	}
	if fks := byName["orders"].ForeignKeys; !slices.Equal(fks, []ForeignKey{{Column: "customer_id", ReferencedTable: "customers", ReferencedColumn: "id"}}) {
		t.Errorf("orders foreign keys %+v", fks)
	}
	columnTypes := func(table Table) map[string]string {
		out := map[string]string{}
		for _, c := range table.Columns {
			out[c.Name] = c.Type
		}
		return out
	}
	if got := columnTypes(byName["orders"]); got["total"] != "decimal" || got["ordered_at"] != "datetimeoffset" || got["row_version"] != "timestamp" || got["currency"] != "char" {
		t.Errorf("orders columns %v", got)
	}
	if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "CREATE INDEX helix_cursor_row_version ON [sales].[orders] ([row_version])") {
		t.Errorf("sales warnings %q", d.Warnings)
	}

	// hr holds the types an HR system keeps; dbo a keyless table and one
	// the reader may see but not read.
	hr := prepare(t, as(map[string]any{"schema": "hr"}), creds.ReaderPassword)
	if d, err := kind.Discover(ctx, hr); err != nil || !slices.Equal(tableNames(d), []string{"employees"}) {
		t.Fatalf("Discover hr = (%v, %v)", tableNames(d), err)
	} else if got := columnTypes(d.Tables[0]); got["id"] != "uniqueidentifier" || got["bio"] != "nvarchar" || got["photo"] != "varbinary" || got["active"] != "bit" || got["salary"] != "money" {
		t.Errorf("employees columns %v", got)
	}
	dbo := prepare(t, as(nil), creds.ReaderPassword)
	dd, err := kind.Discover(ctx, dbo)
	if err != nil {
		t.Fatalf("Discover dbo: %v", err)
	}
	if !slices.Contains(tableNames(dd), "events") || slices.Contains(tableNames(dd), "restricted") ||
		!slices.Contains(dd.Unavailable, Unavailable{Name: "restricted", Reason: "the user may not SELECT from it"}) {
		t.Errorf("dbo tables %v, unavailable %+v", tableNames(dd), dd.Unavailable)
	}
	if events := findTable(t, dd, "events"); len(events.PrimaryKey) != 0 {
		t.Errorf("events key %v, want none", events.PrimaryKey)
	}

	// A full read of each fixture table into a snapshot, as a sync does.
	full := func(src Source, table Table) (*snapshot.Writer, *snowflakeRows) {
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
		return w, rows
	}
	for _, c := range []struct {
		src   Source
		table Table
		want  int
	}{
		{sales, byName["customers"], sqlserverLiveCustomers},
		{sales, byName["orders"], sqlserverLiveOrders},
		{dbo, findTable(t, dd, "events"), sqlserverLiveEvents},
	} {
		w, rows := full(c.src, c.table)
		if int(w.Rows()) != c.want {
			t.Errorf("%s read %d rows, want %d", c.table.Name, w.Rows(), c.want)
		}
		if c.table.Name != "orders" {
			continue
		}
		order := rows.rows[0]
		total, _ := order["total"].(string)
		ordered, _ := order["ordered_at"].(string)
		if !regexp.MustCompile(`^\d+\.\d\d$`).MatchString(total) || !regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)$`).MatchString(ordered) {
			t.Errorf("orders row %v", order)
		}
	}
	hd, _ := kind.Discover(ctx, hr)
	if _, rows := full(hr, hd.Tables[0]); len(rows.rows) != sqlserverLiveEmployees {
		t.Errorf("employees read %d rows", len(rows.rows))
	} else if e := rows.rows[0]; !regexp.MustCompile(`^[0-9A-F]{8}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{12}$`).MatchString(fmt.Sprint(e["id"])) ||
		fmt.Sprintf("%T", e["active"]) != "bool" || !regexp.MustCompile(`^\d+\.\d{4}$`).MatchString(fmt.Sprint(e["salary"])) {
		t.Errorf("employees row %v", e)
	}

	// The test's own schema: each type as the kind maps it, then changes
	// by each kind of cursor column.
	follow := map[string]string{"by_time": "updated_at", "by_offset": "changed_at", "by_int": "version", "by_rowversion": "rv"}
	own := prepare(t, as(map[string]any{"schema": schema, "cursor_columns": follow}), creds.ReaderPassword)
	synced := own
	synced.ForSync = true
	od, err := kind.Discover(ctx, synced)
	if err != nil {
		t.Fatalf("Discover %s: %v", schema, err)
	}
	tables := map[string]Table{}
	for _, table := range od.Tables {
		tables[table.Name] = table
	}
	if fks := tables["kinds"].ForeignKeys; !slices.Equal(fks, []ForeignKey{{Column: "parent_id", ReferencedTable: "parent", ReferencedColumn: "id"}}) {
		t.Errorf("kinds foreign keys %+v", fks)
	}
	kindsRows := &mysqlRawRows{}
	if _, err := kind.Sync(ctx, own, tables["kinds"], kindsRows); err != nil || len(kindsRows.rows) != 1 {
		t.Fatalf("Sync kinds = (%d rows, %v)", len(kindsRows.rows), err)
	}
	var kinds map[string]json.RawMessage
	if err := json.Unmarshal(kindsRows.rows[0], &kinds); err != nil {
		t.Fatal(err)
	}
	for column, want := range map[string]string{
		"id": `1`, "parent_id": `1`, "guid": `"6F9619FF-8B86-D011-B42D-00C04FC964FF"`, "dt": `"2024-01-02T03:04:05.123"`,
		"dt2": `"2024-01-02T03:04:05.1234567"`, "dto": `"2024-01-02T03:04:05.1234567+05:30"`, "d": `"2024-01-02"`, "tm": `"03:04:05.1234567"`,
		"sdt": `"2024-01-02T03:04:00"`, "m": `"922337203685477.5807"`, "sm": `"-214748.3648"`, "dec": `"-1234567890123456789012345678.0123456789"`,
		"num": `"123.45"`, "b": `true`, "bf": `false`, "vb": `"AQL/"`, "vb0": `""`, "x": `"<a b=\"1\">x</a>"`, "txt": `"héllo ☃ 𝄞"`,
		"vc": `"plain"`, "f": `1.5`, "r": `2.5`, "big": `9223372036854775807`, "tiny": `255`, "ch": `"abc"`, "nul": `null`,
		"geo": `"POINT (-122.34 47.65)"`, "h": `"/1/2/"`, "geo_nul": `null`,
	} {
		// The row's encoder may escape < and > for HTML; either is the value.
		if got := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(string(kinds[column])); got != want {
			t.Errorf("kinds.%s = %s, want %s", column, got, want)
		}
	}
	var bigText string
	if err := json.Unmarshal(kinds["big_txt"], &bigText); err != nil || bigText != strings.Repeat("ab", 50000) {
		t.Errorf("kinds.big_txt: %d characters, %v", len(bigText), err)
	}
	if rv := string(kinds["rv"]); len(rv) != 14 {
		t.Errorf("kinds.rv = %s, want 8 bytes in base64", rv)
	}

	var cursorTables []Table
	for _, table := range od.Tables {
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
	for name := range follow {
		w, _ := full(synced, tables[name])
		if err := w.Upload(ctx, store, name); err != nil {
			t.Fatal(err)
		}
	}
	// In each: row 4 inserted, row 2 updated past the cursor, row 3 deleted.
	exec("INSERT INTO " + q("by_time") + " VALUES (4, N'd', SYSUTCDATETIME()); UPDATE " + q("by_time") + " SET name = N'b, edited', updated_at = SYSUTCDATETIME() WHERE id = 2; DELETE FROM " + q("by_time") + " WHERE id = 3")
	exec("INSERT INTO " + q("by_offset") + " VALUES (4, N'd', SWITCHOFFSET(SYSDATETIMEOFFSET(), '-07:00')); UPDATE " + q("by_offset") + " SET name = N'b, edited', changed_at = SWITCHOFFSET(SYSDATETIMEOFFSET(), '+09:00') WHERE id = 2; DELETE FROM " + q("by_offset") + " WHERE id = 3")
	exec("INSERT INTO " + q("by_int") + " VALUES (4, N'd', 101); UPDATE " + q("by_int") + " SET name = N'b, edited', version = 100 WHERE id = 2; DELETE FROM " + q("by_int") + " WHERE id = 3")
	exec("INSERT INTO " + q("by_rowversion") + " (id, name, place, node) VALUES (4, N'd', geography::STGeomFromText('LINESTRING (-0.12 51.5, 2.35 48.86)', 4326), hierarchyid::Parse('/1/2/')); UPDATE " + q("by_rowversion") + " SET name = N'b, edited' WHERE id = 2; DELETE FROM " + q("by_rowversion") + " WHERE id = 3")
	log := &mysqlChangeLog{}
	next, err := reader.Changes(ctx, own, cursorTables, start.Cursor, log)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	t.Logf("next cursor %s", next)
	if len(log.resets) != 0 {
		t.Errorf("resets %v, want none", log.resets)
	}
	for name := range follow {
		upserts := log.upserts(t, name, "id")
		if !slices.Equal(slices.Sorted(maps.Keys(upserts)), []string{"[2]", "[4]"}) {
			t.Errorf("%s: the change read upserted %v, want rows 2 and 4", name, upserts)
			continue
		}
		var row map[string]json.RawMessage
		if err := json.Unmarshal([]byte(upserts["[2]"]), &row); err != nil || string(row["name"]) != `"b, edited"` {
			t.Errorf("%s: row 2 read as %s", name, upserts["[2]"])
		}
	}
	// The change read encodes geography and hierarchyid as the full read
	// does, as text, so a row's bytes match.
	byRowversion := &mysqlRawRows{}
	if _, err := kind.Sync(ctx, own, tables["by_rowversion"], byRowversion); err != nil {
		t.Fatalf("Sync by_rowversion: %v", err)
	}
	fullRows := map[string]string{}
	for _, row := range byRowversion.rows {
		fullRows[mysqlKeyOf(t, row, []string{"id"})] = string(row)
	}
	changed := log.upserts(t, "by_rowversion", "id")
	for key, want := range map[string]string{"[2]": `"place":"POINT (-0.12 51.5)","node":"/1/"`, "[4]": `"place":"LINESTRING (-0.12 51.5, 2.35 48.86)","node":"/1/2/"`} {
		if changed[key] != fullRows[key] || !strings.Contains(changed[key], want) {
			t.Errorf("by_rowversion %s: the change read has %s, the full read %s; want both with %s", key, changed[key], fullRows[key], want)
		}
	}
	if !strings.Contains(fullRows["[1]"], `"place":null,"node":null`) {
		t.Errorf("by_rowversion [1] = %s, want its null place and node as null", fullRows["[1]"])
	}
	// From the new cursor, the exact cursors read nothing more.
	again := &mysqlChangeLog{}
	if _, err := reader.Changes(ctx, own, cursorTables, next, again); err != nil {
		t.Fatalf("Changes again: %v", err)
	}
	for _, name := range []string{"by_int", "by_rowversion"} {
		if upserts := again.upserts(t, name, "id"); len(upserts) != 0 {
			t.Errorf("%s: a second change read read %v", name, upserts)
		}
	}
	// The deletion: the syncer's reconcile reads the table in full and
	// compares it with the stored snapshot.
	for name := range follow {
		w, _ := full(synced, tables[name])
		prev, err := snapshot.Download(ctx, store, name, t.TempDir())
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
			t.Errorf("%s: the reconcile found %+v, %v; want an insert, an update and a delete", name, counts, err)
		}
	}

	// The server says whether a session of the kind's is encrypted.
	encrypted := func(t *testing.T, src Source) bool {
		t.Helper()
		var s DatabaseSettings
		if err := json.Unmarshal(src.Settings, &s); err != nil {
			t.Fatal(err)
		}
		db, conn, err := kind.(*sqlserverKind).conn(ctx, s, src.Secret)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		defer conn.Close()
		var session int
		if err := conn.QueryRowContext(ctx, "SELECT @@SPID").Scan(&session); err != nil {
			t.Fatal(err)
		}
		var option string
		if err := admin.QueryRowContext(ctx, "SELECT encrypt_option FROM sys.dm_exec_connections WHERE session_id = @p1", session).Scan(&option); err != nil {
			t.Fatal(err)
		}
		return option == "TRUE"
	}
	t.Run("encrypts the session", func(t *testing.T) {
		if !encrypted(t, dbo) {
			t.Error("the server says the session isn't encrypted")
		}
	})

	// The certificate must name the host the settings name: the server's
	// own address is refused as a TLS failure, never trusted.
	t.Run("verifies the server's certificate", func(t *testing.T) {
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, creds.Host)
		if err != nil || len(addrs) == 0 {
			t.Fatalf("resolve %s: %v", creds.Host, err)
		}
		src := prepare(t, as(map[string]any{"host": addrs[0].IP.String()}), creds.ReaderPassword)
		_, err = kind.Discover(ctx, src)
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "TLS verification failed") {
			t.Errorf("Discover by address = %v, want a TLS failure", err)
		}
		t.Logf("by address: %v", err)
	})

	t.Run("words a wrong password as a rejected credential", func(t *testing.T) {
		src := prepare(t, as(nil), creds.ReaderPassword+"x")
		_, err := kind.Discover(ctx, src)
		var authErr *AuthError
		var refusedErr *RefusedError
		if !errors.As(err, &authErr) || !errors.As(err, &refusedErr) || strings.Contains(refusedErr.Message, creds.ReaderPassword) {
			t.Errorf("Discover = %v, want a rejected credential", err)
		}
		t.Logf("wrong password: %v", err)
	})

	t.Run("words a database the login can't open", func(t *testing.T) {
		src := prepare(t, map[string]any{"host": creds.Host, "database": "no_such_database", "user": creds.AdminUser}, creds.AdminPassword)
		_, err := kind.Discover(ctx, src)
		var authErr *AuthError
		var refusedErr *RefusedError
		if errors.As(err, &authErr) || !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "can't open database no_such_database") {
			t.Errorf("Discover = %v, want a database the login can't open", err)
		}
		t.Logf("missing database: %v", err)
	})

	t.Run("words a server whose firewall refuses Helix", func(t *testing.T) {
		if creds.ClosedHost == "" {
			t.Skip("no closed_host")
		}
		src := prepare(t, map[string]any{"host": creds.ClosedHost, "database": "master", "user": creds.AdminUser}, creds.AdminPassword)
		_, err := kind.Discover(ctx, src)
		var authErr *AuthError
		var refusedErr *RefusedError
		if errors.As(err, &authErr) || !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "firewall doesn't allow connections from ") {
			t.Errorf("Discover = %v, want the firewall named", err)
		}
		t.Logf("closed firewall: %v", err)
	})

	// No TLS on a server that requires it: Azure SQL encrypts the whole
	// session anyway (unverified, as the option says), so it still works.
	t.Run("connects with TLS off where the server requires it", func(t *testing.T) {
		src := prepare(t, as(map[string]any{"disable_tls": true}), creds.ReaderPassword)
		if _, err := kind.Discover(ctx, src); err != nil {
			t.Errorf("Discover with TLS off: %v", err)
		}
		if !encrypted(t, src) {
			t.Error("the server says the session isn't encrypted")
		}
	})
}

// The fixture's row counts.
const (
	sqlserverLiveCustomers = 2000
	sqlserverLiveOrders    = 5000
	sqlserverLiveEmployees = 500
	sqlserverLiveEvents    = 3000
)

// sqlserverLiveFixture makes the fixture schemas and the reader once, as the
// admin: sales (customers, orders with a foreign key and a rowversion), hr
// (employees keyed by uniqueidentifier, with nvarchar(max), varbinary, bit
// and money), dbo (events without a key, and restricted, which the reader
// may see but not read). A table already there is kept as it is.
func sqlserverLiveFixture(t *testing.T, exec func(string, ...any), readerUser, readerPassword string) {
	t.Helper()
	exec(`DECLARE @sql NVARCHAR(MAX) = CASE WHEN DATABASE_PRINCIPAL_ID(@p1) IS NULL THEN N'CREATE' ELSE N'ALTER' END +
  N' USER ' + QUOTENAME(@p1) + N' WITH PASSWORD = ' + QUOTENAME(@p2, '''');
EXEC (@sql)`, readerUser, readerPassword)
	for _, s := range []string{"sales", "hr"} {
		exec("IF SCHEMA_ID('" + s + "') IS NULL EXEC ('CREATE SCHEMA " + s + "')")
	}
	numbers := `WITH n AS (SELECT TOP (%d) ROW_NUMBER() OVER (ORDER BY (SELECT NULL)) AS i FROM sys.all_objects a CROSS JOIN sys.all_objects b)`
	exec(`IF OBJECT_ID('sales.customers') IS NULL BEGIN
CREATE TABLE sales.customers (id INT PRIMARY KEY, name NVARCHAR(200) NOT NULL, email NVARCHAR(320), created_at DATETIME2(3) NOT NULL,
  updated_at DATETIME2(3) NOT NULL INDEX customers_updated_at);
` + fmt.Sprintf(numbers, sqlserverLiveCustomers) + `
INSERT INTO sales.customers SELECT i, CONCAT(N'Customer ', i), CONCAT(N'customer', i, N'@example.com'),
  DATEADD(minute, -i * 7, '2026-01-01'), DATEADD(minute, -i, '2026-06-01') FROM n;
END`)
	exec(`IF OBJECT_ID('sales.orders') IS NULL BEGIN
CREATE TABLE sales.orders (id BIGINT PRIMARY KEY, customer_id INT NOT NULL REFERENCES sales.customers (id), total DECIMAL(12,2) NOT NULL,
  currency CHAR(3) NOT NULL, ordered_at DATETIMEOFFSET(3) NOT NULL, row_version ROWVERSION);
` + fmt.Sprintf(numbers, sqlserverLiveOrders) + `
INSERT INTO sales.orders (id, customer_id, total, currency, ordered_at) SELECT i, 1 + i % 2000, CAST((i * 37) % 100000 AS DECIMAL(12,2)) / 100,
  CASE i % 3 WHEN 0 THEN 'GBP' WHEN 1 THEN 'USD' ELSE 'EUR' END,
  TODATETIMEOFFSET(DATEADD(minute, -i * 13, '2026-06-01'), CASE i % 2 WHEN 0 THEN '+00:00' ELSE '-05:00' END) FROM n;
END`)
	exec(`IF OBJECT_ID('hr.employees') IS NULL BEGIN
CREATE TABLE hr.employees (id UNIQUEIDENTIFIER PRIMARY KEY DEFAULT NEWID(), name NVARCHAR(100) NOT NULL, bio NVARCHAR(MAX),
  photo VARBINARY(MAX), active BIT NOT NULL, salary MONEY NOT NULL, hired DATE NOT NULL);
` + fmt.Sprintf(numbers, sqlserverLiveEmployees) + `
INSERT INTO hr.employees (name, bio, photo, active, salary, hired) SELECT CONCAT(N'Employee ', i), REPLICATE(CAST(N'Écrit ' AS NVARCHAR(MAX)), i),
  CAST(CONCAT('photo', i) AS VARBINARY(MAX)), CASE WHEN i % 5 = 0 THEN 0 ELSE 1 END, 30000 + i * 10.25, DATEADD(day, -i, '2026-01-01') FROM n;
END`)
	exec(`IF OBJECT_ID('dbo.events') IS NULL BEGIN
CREATE TABLE dbo.events (seq INT IDENTITY, kind VARCHAR(20) NOT NULL, payload NVARCHAR(MAX));
` + fmt.Sprintf(numbers, sqlserverLiveEvents) + `
INSERT INTO dbo.events (kind, payload) SELECT CASE i % 2 WHEN 0 THEN 'click' ELSE 'view' END, CONCAT(N'{"n":', i, N'}') FROM n;
END`)
	exec(`IF OBJECT_ID('dbo.restricted') IS NULL BEGIN
CREATE TABLE dbo.restricted (id INT PRIMARY KEY, secret NVARCHAR(50));
INSERT INTO dbo.restricted VALUES (1, N'hidden');
END`)
	reader := "[" + strings.ReplaceAll(readerUser, "]", "]]") + "]"
	exec("GRANT SELECT ON SCHEMA::sales TO " + reader + "; GRANT SELECT ON SCHEMA::hr TO " + reader + "; GRANT SELECT ON SCHEMA::dbo TO " + reader +
		"; DENY SELECT ON dbo.restricted TO " + reader + "; GRANT VIEW DEFINITION ON dbo.restricted TO " + reader)
}
