package syncer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// postgresFollowing has f's connector follow changes, as the postgres kind does.
func postgresFollowing(f fixture, kind *postgresKind) {
	pg := kind.SnapshotKind.(interface {
		connector.ChangeReader
		connector.Releaser
	})
	f.syncer.Catalog = connector.NewCatalogOf(&postgresCDCKind{postgresKind: kind, ChangeReader: pg, Releaser: pg})
}

// PostgreSQL's json keeps a document as it was typed, line breaks and all, and
// a snapshot is a file of a row a line: each row is stored as one, by a full
// read and by a change read, with a key and without.
func TestSyncerPostgresJSONLineBreaks(t *testing.T) {
	f, kind, schema, _ := postgresFixture(t, "pro", "", map[string]any{"cursor_columns": map[string]string{"docs": "id"}, "tables": []string{"docs", "keyless"}})
	postgresFollowing(f, kind)
	postgresExec(t, fmt.Sprintf(`CREATE TABLE %[1]s.docs (id INT PRIMARY KEY, doc JSON); CREATE TABLE %[1]s.keyless (id INT, doc JSON);
INSERT INTO %[1]s.docs VALUES (1, E'{\n  "x": "a\\nb"\n}'); INSERT INTO %[1]s.keyless VALUES (1, E'[\r\n1]');
GRANT SELECT ON ALL TABLES IN SCHEMA %[1]s TO %[1]s`, schema))
	sync := func(id string, mode model.ConnectorSyncMode, docs ...string) {
		t.Helper()
		if res, err := f.syncer.Run(context.Background(), newSync(id)); err != nil || res.Mode != mode {
			t.Fatalf("Run = (%+v, %v), want a %s sync", res, err, mode)
		}
		for table, want := range map[string][]string{"docs": docs, "keyless": {"{\"id\":1,\"doc\":[\r 1]}"}} {
			if got := f.snapshotRows(t, table); !slices.Equal(got, want) || f.store.tables[table].RowCount != int64(len(want)) {
				t.Fatalf("%s holds %q as %d rows, want %q", table, got, f.store.tables[table].RowCount, want)
			}
		}
	}
	first := `{"id":1,"doc":{   "x": "a\nb" }}`
	sync("sync-1", model.ConnectorSyncFull, first)
	postgresExec(t, fmt.Sprintf(`INSERT INTO %s.docs VALUES (2, E'{\n}')`, schema))
	sync("sync-2", model.ConnectorSyncChanges, first, `{"id":2,"doc":{ }}`)
}

// A table that can no longer be read, or not whole, keeps the rows a sync
// stored, and the sync names it; the tables beside it sync, and it does again
// once the user may read it. A table the source dropped goes.
func TestSyncerPostgresUnreadableTable(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct{ lose, regain, want string }{
		"row-level security": {"ALTER TABLE %[1]s.a ENABLE ROW LEVEL SECURITY", "ALTER ROLE %[1]s WITH BYPASSRLS", "WITH BYPASSRLS"},
		"row-level security, then a policy that shows every row": {"ALTER TABLE %[1]s.a ENABLE ROW LEVEL SECURITY",
			"CREATE POLICY every_row ON %[1]s.a FOR SELECT TO %[1]s USING (true)", "SELECT policy USING (true)"},
		"a lost grant": {"REVOKE SELECT ON %[1]s.a FROM %[1]s", "GRANT SELECT ON %[1]s.a TO %[1]s", "the user may not SELECT from it"},
	} {
		for follow, settings := range map[string]map[string]any{
			"read in full":              nil,
			"followed by cursor column": {"cursor_columns": map[string]string{"a": "generation", "b": "generation"}},
		} {
			t.Run(name+", "+follow, func(t *testing.T) {
				f, kind, schema, next := postgresFixture(t, "pro", "", settings)
				if settings != nil {
					postgresFollowing(f, kind)
				}
				holds := func(a, b int) {
					t.Helper()
					for table, generation := range map[string]int{"a": a, "b": b} {
						if got := f.snapshotRows(t, table); !slices.Equal(got, []string{fmt.Sprintf(`{"id":1,"generation":%d}`, generation)}) {
							t.Fatalf("%s = %v, want generation %d", table, got, generation)
						}
					}
				}
				if _, err := f.syncer.Run(ctx, newSync("sync-1")); err != nil {
					t.Fatal(err)
				}
				postgresExec(t, fmt.Sprintf(tc.lose, schema))
				next()
				var failure *Failure
				if _, err := f.syncer.Run(ctx, newSync("sync-2")); !errors.As(err, &failure) || !failure.TablesFailed ||
					!strings.HasPrefix(failure.Message, "table a can't be synced: ") || !strings.Contains(failure.Message, tc.want) {
					t.Fatalf("Run error = %v, want table a failed alone", err)
				}
				holds(1, 2)
				postgresExec(t, fmt.Sprintf(tc.regain, schema))
				if _, err := f.syncer.Run(ctx, newSync("sync-3")); err != nil {
					t.Fatal(err)
				}
				holds(2, 2)
				postgresExec(t, fmt.Sprintf("DROP TABLE %s.a", schema))
				if settings != nil { // its cursor column goes with it
					f.store.connectors["conn-1"].Config = []byte(strings.Replace(string(f.store.connectors["conn-1"].Config), `"a":"generation",`, "", 1))
				}
				if _, err := f.syncer.Run(ctx, newSync("sync-4")); err != nil {
					t.Fatal(err)
				}
				if got := slices.Sorted(maps.Keys(f.store.tables)); !slices.Equal(got, []string{"b"}) {
					t.Fatalf("stored tables = %v, want the dropped table gone", got)
				}
			})
		}
	}
	t.Run("losing every table is a refusal", func(t *testing.T) {
		f, _, schema, _ := postgresFixture(t, "free", "", nil)
		if _, err := f.syncer.Run(ctx, newSync("sync-1")); err != nil {
			t.Fatal(err)
		}
		postgresExec(t, fmt.Sprintf("REVOKE SELECT ON ALL TABLES IN SCHEMA %[1]s FROM %[1]s", schema))
		var failure *Failure
		if _, err := f.syncer.Run(ctx, newSync("sync-2")); !errors.As(err, &failure) || failure.TablesFailed || failure.Permanent ||
			!strings.Contains(failure.Message, "may not SELECT from any table") {
			t.Fatalf("Run error = %v, want the sync refused", err)
		}
		if got := slices.Sorted(maps.Keys(f.store.tables)); !slices.Equal(got, []string{"a", "b"}) {
			t.Fatalf("stored tables = %v, want both kept", got)
		}
	})
}
