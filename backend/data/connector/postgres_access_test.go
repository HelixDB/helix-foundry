package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// postgresLimitedReader is a schema holding customersAndOrders (and statements'
// tables) and a role named as the schema, with attributes, that may use the
// schema and no more: statements grant it what it reads.
func postgresLimitedReader(t *testing.T, attributes, statements string) (schema string, settings map[string]any) {
	t.Helper()
	schema = postgresFixture(t)
	admin := postgresTestConn(t)
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), fmt.Sprintf("DROP OWNED BY %[1]s CASCADE; DROP ROLE %[1]s", schema))
	})
	seedPostgres(t, schema, fmt.Sprintf("CREATE ROLE %[1]s LOGIN %[2]s PASSWORD 'reader'; GRANT USAGE ON SCHEMA %[1]s TO %[1]s;", schema, attributes)+
		strings.ReplaceAll(statements, "READER", schema))
	settings = postgresTestSettings(schema)
	settings["user"] = schema
	return schema, settings
}

// A table the user may not read, or not whole, is listed as unavailable with
// what to do about it, never left out as if the source had dropped it.
func TestPostgresUnreadableTables(t *testing.T) {
	const guarded = "GRANT SELECT ON ALL TABLES IN SCHEMA READER TO READER; ALTER TABLE orders ENABLE ROW LEVEL SECURITY;"
	const everyRow = "CREATE POLICY every_row ON orders FOR SELECT TO READER USING (true);"
	hides := func(role string) string {
		return fmt.Sprintf("row-level security may hide some of its rows from %[1]s, and Helix can't tell which; run ALTER ROLE %[1]s WITH BYPASSRLS, "+
			"give it a SELECT policy USING (true), or choose the tables to sync without it", role)
	}
	const denied = "the user may not SELECT from it, or not from all its columns"
	cases := []struct {
		name, attributes, statements string
		tables                       []string
		// unavailable are the tables left out, those of hidden for row-level security.
		unavailable, hidden []string
	}{
		{name: "no grant, and a grant on some columns", statements: "GRANT SELECT ON customers TO READER; GRANT SELECT (id) ON orders TO READER; GRANT INSERT ON notes TO READER;",
			tables: []string{"customers"}, unavailable: []string{"notes", "orders"}},
		{name: "a grant on every column", statements: "GRANT SELECT (id, email) ON customers TO READER;",
			tables: []string{"customers"}, unavailable: []string{"notes", "orders"}},
		// Supabase turns row-level security on with no policy, which shows a role no row.
		{name: "row-level security without a policy", statements: "GRANT SELECT ON ALL TABLES IN SCHEMA READER TO READER; ALTER TABLE orders ENABLE ROW LEVEL SECURITY;",
			tables: []string{"customers", "notes"}, hidden: []string{"orders"}},
		{name: "row-level security with a policy that shows every row",
			statements: guarded + everyRow, tables: []string{"customers", "notes", "orders"}},
		{name: "row-level security with such a policy for everyone, of every command, beside one that shows some",
			statements: guarded + "CREATE POLICY all_of_it ON orders USING (true); CREATE POLICY few ON orders FOR SELECT USING (id > 1);",
			tables:     []string{"customers", "notes", "orders"}},
		{name: "row-level security with a policy that shows some rows",
			statements: guarded + "CREATE POLICY few ON orders FOR SELECT TO READER USING (id > 1);",
			tables:     []string{"customers", "notes"}, hidden: []string{"orders"}},
		{name: "row-level security with a restrictive policy beside the one that shows every row",
			statements: guarded + everyRow + "CREATE POLICY but ON orders AS RESTRICTIVE FOR SELECT TO READER USING (id > 1);",
			tables:     []string{"customers", "notes"}, hidden: []string{"orders"}},
		{name: "row-level security with such a policy for another role, and for another command",
			statements: guarded + "CREATE POLICY other ON orders FOR SELECT TO pg_monitor USING (true); CREATE POLICY gone ON orders FOR DELETE TO READER USING (true);",
			tables:     []string{"customers", "notes"}, hidden: []string{"orders"}},
		{name: "row-level security past a role that bypasses it", attributes: "BYPASSRLS",
			statements: "GRANT SELECT ON ALL TABLES IN SCHEMA READER TO READER; ALTER TABLE orders ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;",
			tables:     []string{"customers", "notes", "orders"}},
		// A table's owner is past its policies unless they are forced on it.
		{name: "row-level security on the user's own tables",
			statements: "GRANT SELECT ON notes TO READER; ALTER TABLE customers OWNER TO READER; ALTER TABLE orders OWNER TO READER;" +
				"ALTER TABLE customers ENABLE ROW LEVEL SECURITY; ALTER TABLE orders ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;",
			tables: []string{"customers", "notes"}, hidden: []string{"orders"}},
		// A partitioned table is read through its own policies, whatever its partitions'.
		{name: "row-level security on a partition alone", statements: `CREATE TABLE parts (id INT) PARTITION BY RANGE (id);
CREATE TABLE parts_1 PARTITION OF parts FOR VALUES FROM (0) TO (10); ALTER TABLE parts_1 ENABLE ROW LEVEL SECURITY;
CREATE TABLE guarded (id INT) PARTITION BY RANGE (id); CREATE TABLE guarded_1 PARTITION OF guarded FOR VALUES FROM (0) TO (10);
ALTER TABLE guarded ENABLE ROW LEVEL SECURITY; GRANT SELECT ON ALL TABLES IN SCHEMA READER TO READER;`,
			tables: []string{"customers", "notes", "orders", "parts"}, hidden: []string{"guarded"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			schema, settings := postgresLimitedReader(t, tc.attributes, tc.statements)
			var want []Unavailable
			for _, name := range tc.unavailable {
				want = append(want, Unavailable{Name: name, Reason: denied})
			}
			for _, name := range tc.hidden {
				want = append(want, Unavailable{Name: name, Reason: hides(schema)})
			}
			d, err := discoverDatabase(t, postgresTestKind(), settings, "reader")
			if err != nil || !slices.Equal(tableNames(d), tc.tables) || !slices.Equal(d.Unavailable, want) {
				t.Fatalf("Discover = tables %v, unavailable %+v, %v; want %v and %+v", tableNames(d), d.Unavailable, err, tc.tables, want)
			}
			// What is listed can be read, as Discover promised.
			src, _ := postgresTestSource(t, settings, "reader", "")
			for _, table := range tc.tables {
				postgresFullRead(t, src, table)
			}
		})
	}

	for name, set := range map[string]map[string]any{
		"chosen":          {"tables": []string{"customers", "orders"}},
		"a cursor column": {"cursor_columns": map[string]string{"orders": "id", "customers": "id"}},
	} {
		t.Run("refuses at a test, and leaves out of a sync, a table the settings name: "+name, func(t *testing.T) {
			schema, settings := postgresLimitedReader(t, "", guarded)
			for k, v := range set {
				settings[k] = v
			}
			var invalidErr *InvalidError
			if _, err := discoverDatabase(t, postgresTestKind(), settings, "reader"); !errors.As(err, &invalidErr) ||
				err.Error() != "table orders can't be synced: "+hides(schema) {
				t.Fatalf("test error = %v, want orders refused", err)
			}
			raw, _ := json.Marshal(settings)
			d, err := postgresTestKind().Discover(context.Background(), Source{Settings: raw, Secret: "reader", ForSync: true, Captures: everyCapture})
			if err != nil || slices.Contains(tableNames(d), "orders") || !slices.Contains(tableNames(d), "customers") ||
				!slices.Equal(d.Unavailable, []Unavailable{{Name: "orders", Reason: hides(schema)}}) {
				t.Fatalf("sync = tables %v, unavailable %+v, %v", tableNames(d), d.Unavailable, err)
			}
		})
	}

	for name, tc := range map[string]struct{ statements, want string }{
		"no grant left": {"", "READER may not SELECT from any table in schema READER; GRANT USAGE ON SCHEMA READER TO READER and " +
			"GRANT SELECT ON ALL TABLES IN SCHEMA READER TO READER, then test again"},
		"no use of the schema": {"GRANT SELECT ON ALL TABLES IN SCHEMA READER TO READER; REVOKE USAGE ON SCHEMA READER FROM READER;",
			"READER may not SELECT from any table in schema READER; GRANT USAGE ON SCHEMA READER TO READER and " +
				"GRANT SELECT ON ALL TABLES IN SCHEMA READER TO READER, then test again"},
		"row-level security on every table": {guarded + "ALTER TABLE customers ENABLE ROW LEVEL SECURITY; ALTER TABLE notes ENABLE ROW LEVEL SECURITY;",
			"row-level security may hide rows of every table READER may SELECT from in schema READER, and Helix can't tell which; " +
				"run ALTER ROLE READER WITH BYPASSRLS, or give it a SELECT policy USING (true) on each, then test again"},
		"no grant on a partitioned table": {"DROP TABLE customers, orders, notes; CREATE TABLE parts (id INT) PARTITION BY RANGE (id); " +
			"CREATE TABLE parts_1 PARTITION OF parts FOR VALUES FROM (0) TO (10);", "READER may not SELECT from any table in schema READER; " +
			"GRANT USAGE ON SCHEMA READER TO READER and GRANT SELECT ON ALL TABLES IN SCHEMA READER TO READER, then test again"},
		"no table": {"DROP TABLE customers, orders, notes;", "schema READER has no tables; check the schema's name, then test again"},
	} {
		t.Run("refuses a schema with nothing to read: "+name, func(t *testing.T) {
			schema, settings := postgresLimitedReader(t, "", tc.statements)
			var refusedErr *RefusedError
			if d, err := discoverDatabase(t, postgresTestKind(), settings, "reader"); !errors.As(err, &refusedErr) ||
				refusedErr.Message != strings.ReplaceAll(tc.want, "READER", schema) {
				t.Fatalf("Discover = (%v, %v)", tableNames(d), err)
			}
		})
	}
}

// Row-level security turned on after the tables were discovered, or by a
// function that says otherwise, fails every read it bears on: a read that
// went on would lose the rows a policy hides, and a change read would take
// them for deleted.
func TestPostgresRowSecurityFailsReads(t *testing.T) {
	ctx := context.Background()
	k := postgresTestKind()
	const grants = "GRANT SELECT ON ALL TABLES IN SCHEMA READER TO READER; INSERT INTO customers VALUES (1, 'a@b.c');"
	refusedRead := func(t *testing.T, what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Errorf("%s error = %v, want PostgreSQL's refusal", what, err)
		}
	}
	guard := func(t *testing.T, schema string) {
		t.Helper()
		seedPostgres(t, schema, "ALTER TABLE customers ENABLE ROW LEVEL SECURITY; UPDATE customers SET email = 'd@e.f'")
	}
	t.Run("a full read, alone and at a snapshot, and a cursor column's", func(t *testing.T) {
		schema, settings := postgresLimitedReader(t, "", grants)
		settings["cursor_columns"] = map[string]string{"customers": "id"}
		src, discovered := postgresTestSource(t, settings, "reader", "")
		tables := postgresFollowed(src, discovered, CaptureCursor)
		start, err := k.Start(ctx, src, tables)
		if err != nil {
			t.Fatal(err)
		}
		guard(t, schema)
		sink, log := &postgresRawRows{}, newPostgresChangeLog()
		_, err = k.Sync(ctx, src, Table{Name: "customers"}, sink)
		refusedRead(t, "full read", err)
		held, err := k.SourceSnapshot(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		_, err = k.Sync(ctx, held.Source, Table{Name: "customers"}, sink)
		refusedRead(t, "read at a snapshot", err)
		_, err = k.Changes(ctx, src, tables, start.Cursor, log)
		refusedRead(t, "change read", err)
		if len(sink.rows) != 0 || len(log.upserts) != 0 || len(log.deletes) != 0 {
			t.Errorf("read %v, changes %+v", sink.rows, log)
		}
		// Policies turned on with one that shows every row refuse nothing.
		seedPostgres(t, schema, "CREATE POLICY every_row ON customers USING (true)")
		if got := postgresFullRead(t, src, "customers"); len(got) != 1 {
			t.Errorf("full read past an open policy = %v, want the row", got)
		}
		if _, err := k.Changes(ctx, src, tables, start.Cursor, log); err != nil || len(log.upserts) != 1 {
			t.Errorf("change read past an open policy = %+v, %v; want the row", log, err)
		}
	})
	t.Run("the log's", func(t *testing.T) {
		schema, settings := postgresLimitedReader(t, "REPLICATION", grants)
		suffix := strings.TrimPrefix(schema, "connector_test_")
		seedPostgres(t, schema, fmt.Sprintf("CREATE PUBLICATION pub_%s FOR TABLE customers", suffix))
		admin := postgresTestConn(t)
		t.Cleanup(func() {
			_, _ = admin.Exec(ctx, "DROP PUBLICATION pub_"+suffix)
			_, _ = admin.Exec(ctx, "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = $1", postgresSlot("conn_"+suffix))
		})
		settings["cdc"] = map[string]any{"enabled": true, "publication": "pub_" + suffix}
		src, discovered := postgresTestSource(t, settings, "reader", "conn_"+suffix)
		tables := postgresFollowed(src, discovered, CaptureLog)
		start, err := k.Start(ctx, src, tables)
		if err != nil {
			t.Fatal(err)
		}
		start.Close()
		guard(t, schema)
		log := newPostgresChangeLog()
		_, err = k.Changes(ctx, src, tables, start.Cursor, log)
		refusedRead(t, "change read", err)
		if len(log.upserts) != 0 || len(log.deletes) != 0 {
			t.Errorf("changes = %+v, want none: the row is there, hidden", log)
		}
		seedPostgres(t, schema, "CREATE POLICY every_row ON customers USING (true)")
		if _, err := k.Changes(ctx, src, tables, start.Cursor, log); err != nil || len(log.upserts) != 1 || len(log.deletes) != 0 {
			t.Errorf("change read past an open policy = %+v, %v; want the changed row", log, err)
		}
	})
}
