package syncer

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Rows once held a BIT column as base64 text. A connector whose cursor is
// from then reads each table with a BIT column in full at its next sync, and
// only then: a change merged into the old rows would leave the rest as they
// were and, where the key has a BIT column, store its row a second time.
func TestSyncerMySQLBitRows(t *testing.T) {
	dsn := os.Getenv("HELIX_TEST_ROOT_DSN")
	if dsn == "" {
		t.Skip("no test MySQL: set HELIX_TEST_ROOT_DSN")
	}
	server, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(server.Addr)
	if err != nil {
		t.Fatal(err)
	}
	server.MultiStatements = true
	// The columns each table is told by, its key first.
	tables := map[string][]string{"seats": {"taken", "n", "note"}, "users": {"id", "active", "wide"}, "plain": {"id", "note"}}
	for name, follow := range map[string]string{
		"cursor column": `"cursor_columns":{"seats":"updated_at","users":"updated_at","plain":"updated_at"}`,
		"binlog":        fmt.Sprintf(`"cdc":{"enabled":true,"server_id":%d}`, uint32(time.Now().UnixNano())|1),
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			root, err := sql.Open("mysql", server.FormatDSN())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			database := fmt.Sprintf("syncer_test_%d", time.Now().UnixNano())
			if _, err := root.Exec("CREATE DATABASE " + database); err != nil {
				t.Fatalf("create test database (are the test databases up? compose.test.yaml): %v", err)
			}
			defer func() { _, _ = root.Exec("DROP DATABASE " + database) }()
			run := func(statements string) {
				t.Helper()
				if _, err := root.Exec("USE " + database + ";" + statements); err != nil {
					t.Fatal(err)
				}
			}
			run(`CREATE TABLE seats (taken BIT(1), n INT, note VARCHAR(20), updated_at DATETIME(6) NOT NULL, PRIMARY KEY (taken, n));
CREATE TABLE users (id INT PRIMARY KEY, active BIT(1), wide BIT(64), updated_at DATETIME(6) NOT NULL);
CREATE TABLE plain (id INT PRIMARY KEY, note VARCHAR(20), updated_at DATETIME(6) NOT NULL);
INSERT INTO seats VALUES (b'0', 1, 'a', '2026-01-01'), (b'1', 1, 'b', '2026-01-01');
INSERT INTO users VALUES (1, b'1', ~0, '2026-01-01'), (2, b'0', 5, '2026-01-01'), (3, NULL, NULL, '2026-01-01');
INSERT INTO plain VALUES (1, 'a', '2026-01-01'), (2, 'b', '2026-01-01');`)
			f := newFixture(t, "http://unused", "mysql", fmt.Sprintf(`{"host":%q,"port":%s,"database":%q,"user":%q,"disable_tls":true,%s}`,
				host, port, database, server.User, follow), plan{code: "max"})
			conn := f.store.connectors["conn-1"]
			if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal([]byte(server.Passwd), connector.SecretContext("conn-1")); err != nil {
				t.Fatal(err)
			}
			sync := func(id string) {
				t.Helper()
				if res, err := f.syncer.Run(ctx, newSync(id)); err != nil || id != "sync-1" && res.Mode != model.ConnectorSyncChanges {
					t.Fatalf("Run = (%+v, %v)", res, err)
				}
			}
			// rows are table's stored rows, each its told columns as JSON.
			rows := func(table string) []string {
				t.Helper()
				var out []string
				for _, line := range f.snapshotRows(t, table) {
					var fields map[string]json.RawMessage
					if err := json.Unmarshal([]byte(line), &fields); err != nil {
						t.Fatal(err)
					}
					var values []string
					for _, c := range tables[table] {
						values = append(values, string(fields[c]))
					}
					out = append(out, strings.Join(values, " "))
				}
				slices.Sort(out)
				return out
			}
			want := func(table string, want ...string) {
				t.Helper()
				if got := rows(table); !slices.Equal(got, want) {
					t.Errorf("%s holds %q, want %q", table, got, want)
				}
			}
			sync("sync-1")

			// Put back what that release stored: its rows, and a cursor that says nothing of them.
			for table := range tables {
				var gz bytes.Buffer
				w := gzip.NewWriter(&gz)
				columns := "'id', id, 'note', note"
				switch table {
				case "seats":
					columns = "'taken', taken, 'n', n, 'note', note"
				case "users":
					columns = "'id', id, 'active', active, 'wide', wide"
				}
				stored, err := root.Query("SELECT JSON_OBJECT(" + columns + ", 'updated_at', updated_at) FROM " + database + "." + table)
				if err != nil {
					t.Fatal(err)
				}
				for stored.Next() {
					var row []byte
					if err := stored.Scan(&row); err != nil {
						t.Fatal(err)
					}
					_, _ = w.Write(append(row, '\n')) // a bytes.Buffer never fails
				}
				if err := stored.Err(); err != nil {
					t.Fatal(err)
				}
				_ = w.Close()
				f.snapshots.objects[f.store.tables[table].S3Key] = gz.Bytes()
				f.store.tables[table].ContentDigest = []byte("the old rows'")
			}
			want("seats", `"base64:type16:AA==" 1 "a"`, `"base64:type16:AQ==" 1 "b"`)
			var cursor map[string]json.RawMessage
			if err := json.Unmarshal(conn.ChangeCursor, &cursor); err != nil {
				t.Fatal(err)
			}
			delete(cursor, "version")
			if conn.ChangeCursor, err = json.Marshal(cursor); err != nil {
				t.Fatal(err)
			}
			read := map[string]time.Time{}
			for table := range tables {
				read[table] = *f.store.tables[table].ReconciledAt
			}
			// full reports a table read in full since the last call.
			full := func(table string) bool {
				at := *f.store.tables[table].ReconciledAt
				defer func() { read[table] = at }()
				return !at.Equal(read[table])
			}

			run(`UPDATE seats SET note = 'c', updated_at = NOW(6) WHERE taken = 1;
UPDATE plain SET note = 'c', updated_at = NOW(6) WHERE id = 2;
DELETE FROM users WHERE id = 2;`)
			sync("sync-2")
			want("seats", `false 1 "a"`, `true 1 "c"`)
			want("users", `1 true 18446744073709551615`, `3 null null`)
			want("plain", `1 "a"`, `2 "c"`)
			if !full("seats") || !full("users") || full("plain") {
				t.Error("want seats and users read in full, and plain by its changes")
			}

			run(`UPDATE seats SET note = 'd', updated_at = NOW(6) WHERE taken = 1;
UPDATE users SET active = b'0', wide = 1 << 63, updated_at = NOW(6) WHERE id = 1;
INSERT INTO users VALUES (4, b'1', 7, NOW(6));`)
			sync("sync-3")
			want("seats", `false 1 "a"`, `true 1 "d"`)
			want("users", `1 false 9223372036854775808`, `3 null null`, `4 true 7`)
			// A log read can't turn a BIT key into its row's, so it always reads such a table in full.
			if full("users") || full("plain") || full("seats") != (name == "binlog") {
				t.Error("a table was read in full a second time")
			}
			if name == "binlog" {
				run(`DELETE FROM seats WHERE taken = 1; DELETE FROM users WHERE id = 4;`)
				sync("sync-4")
				want("seats", `false 1 "a"`)
				want("users", `1 false 9223372036854775808`, `3 null null`)
			}
		})
	}
}
