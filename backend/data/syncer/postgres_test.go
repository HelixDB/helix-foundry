package syncer

import (
	"context"
	"fmt"
	"slices"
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
