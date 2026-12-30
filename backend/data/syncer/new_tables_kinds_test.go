package syncer

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// gains runs the sync after the connector's left-out table is chosen: a
// change read that reads none of its other followed tables in full.
func (f fixture) gains(t *testing.T, id, table string) {
	t.Helper()
	conn := f.store.connectors["conn-1"]
	kind, err := f.syncer.Catalog.Kind(conn.Kind)
	if err != nil {
		t.Fatal(err)
	}
	src := connector.Source{Settings: conn.Config, Captures: []connector.Capture{connector.CaptureCursor, connector.CaptureLog, connector.CaptureFull}}
	read := map[string]time.Time{}
	for name, held := range f.store.tables {
		if kind.(connector.ChangeReader).Capture(src, name) != connector.CaptureFull {
			read[name] = *held.ReconciledAt
		}
	}
	conn.ExcludedTables = nil
	if res := f.run(t, id); res.Mode != model.ConnectorSyncChanges || f.store.tables[table] == nil {
		t.Fatalf("mode %s, tables %v", res.Mode, slices.Sorted(maps.Keys(f.store.tables)))
	}
	for name, at := range read {
		if !f.store.tables[name].ReconciledAt.Equal(at) {
			t.Errorf("%s was read in full for %s", name, table)
		}
	}
}

// Each followed table of these kinds, left out of the first sync and then
// chosen, comes to hold what a sync of every table gives it, while the
// kind's other followed tables are read for changes only.
func TestKindsReadANewTableAlone(t *testing.T) {
	long := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	for name, make := range map[string]func(*testing.T) fixture{
		"apollo": func(t *testing.T) fixture {
			a := &apolloTeam{records: map[string][]map[string]any{}, total: map[string]int{}}
			a.put("/api/v1/contacts/search", apolloTestContact("c-1", "2026-01-01T00:00:00.000Z", "list-1", "list-2"))
			a.put("/api/v1/opportunities/search", map[string]any{"id": "d-1", "name": "Renewal", "amount": 100,
				"currency": map[string]any{"iso_code": "USD"}, "created_at": "2026-01-01T00:00:00.000Z", "updated": "2026-01-01"})
			return apolloFixture(t, "pro", a)
		},
		"databuddy": func(t *testing.T) fixture {
			return databuddyFixture(t, "pro", &databuddyOrg{sessions: map[string]int{"s1": 1, "s2": 1}})
		},
		"ebay": func(t *testing.T) fixture {
			s := ebayOrdersAlone()
			s.put(ebayShopOrder("O1", long, long, "O1-1", "O1-2"))
			return ebayFixture(t, "pro", s, time.Now().AddDate(-1, 0, 0), "")
		},
		"google_ads": func(t *testing.T) fixture {
			return googleAdsFixture(t, "pro", &googleAdsAccount{name: "Brand", clicks: map[string]int{googleAdsDay(60): 9, googleAdsDay(3): 4}})
		},
		"hubspot": func(t *testing.T) fixture {
			return hubspotFixture(t, "pro", &hubspotPortal{contacts: map[string]hubspotFake{"101": {"Ada", long}},
				notes: map[string]hubspotFake{"401": {"<p>Renewal</p>", long}}, archived: map[string]string{}})
		},
		"meta_ads": func(t *testing.T) fixture {
			return metaAdsFixture(t, "pro", fmt.Sprintf(`{"history_start":%q}`, metaAdsDay(-60)), &metaAdsBusiness{spend: map[string]string{metaAdsDay(-25): "3.00"}})
		},
		"sevdesk": func(t *testing.T) fixture {
			b := &sevdeskBooks{lists: map[string][]map[string]any{}}
			b.put("/Contact", sevdeskRecord("Contact", 5, long, long, map[string]any{"name": "Acme GmbH"}))
			b.put("/Invoice", sevdeskRecord("Invoice", 101, long, long, map[string]any{"status": "200", "sumGross": "119.00",
				"invoiceDate": "2024-03-01T00:00:00+01:00", "contact": map[string]any{"id": "5", "objectName": "Contact"}}))
			b.put("/InvoicePos", sevdeskRecord("InvoicePos", 201, long, long, map[string]any{"name": "Beratung",
				"invoice": map[string]any{"id": "101", "objectName": "Invoice"}}))
			return sevdeskFixture(t, "pro", b)
		},
		"shopify": func(t *testing.T) fixture {
			return shopifyFixture(t, "pro", &shopifyFakeStore{orders: map[int]shopifyObject{1: {"#1001", long}},
				customers: map[int]shopifyObject{7: {"Ada", long}}, products: map[int]shopifyObject{100: {"Mug", long}}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel() // some kinds pace their reads
			every := make(t)
			every.run(t, "sync-1")
			kind, err := every.syncer.Catalog.Kind(name)
			if err != nil {
				t.Fatal(err)
			}
			src := connector.Source{Settings: every.store.connectors["conn-1"].Config, Captures: []connector.Capture{connector.CaptureCursor, connector.CaptureFull}}
			followed := slices.DeleteFunc(slices.Sorted(maps.Keys(every.store.tables)), func(table string) bool {
				return kind.(connector.ChangeReader).Capture(src, table) == connector.CaptureFull
			})
			if len(followed) < 2 {
				t.Fatalf("followed %v, want two or more", followed)
			}
			for _, table := range followed {
				t.Run(table, func(t *testing.T) {
					t.Parallel()
					f := make(t)
					f.store.connectors["conn-1"].ExcludedTables = []string{table}
					f.run(t, "sync-1")
					f.gains(t, "sync-2", table)
					for _, of := range followed {
						if got, want := f.snapshotRows(t, of), every.snapshotRows(t, of); !slices.Equal(got, want) {
							t.Errorf("%s holds %v, want %v", of, got, want)
						}
					}
					if name == "hubspot" { // whose notes are documents too
						if got, want := f.held(t, "notes"), every.held(t, "notes"); len(want) == 0 || !maps.Equal(got, want) {
							t.Errorf("notes' documents are %q, want %q", got, want)
						}
					}
				})
			}
		})
	}
}

// A database's tables share one position of its log, or hold one each by a
// column. Either way a table chosen later holds every row written before,
// while and after it was left out, as do the others.
func TestDatabasesReadANewTableAlone(t *testing.T) {
	writes := func(t *testing.T, f fixture, run func(string)) {
		t.Helper()
		f.store.connectors["conn-1"].ExcludedTables = []string{"items"}
		f.run(t, "sync-1")
		run(`INSERT INTO items VALUES (2, 'left out', NOW(6)); INSERT INTO orders VALUES (2, 'before', NOW(6));`)
		f.gains(t, "sync-2", "items")
		run(`UPDATE items SET note = 'after', updated_at = NOW(6) WHERE id = 1; INSERT INTO orders VALUES (3, 'after', NOW(6));`)
		if res := f.run(t, "sync-3"); res.Mode != model.ConnectorSyncChanges {
			t.Fatalf("mode %s", res.Mode)
		}
		for table, want := range map[string][]string{"items": {`"id":1,"note":"after"`, `"id":2,"note":"left out"`},
			"orders": {`"id":1,"note":"first"`, `"id":2,"note":"before"`, `"id":3,"note":"after"`}} {
			rows := f.snapshotRows(t, table)
			if len(rows) != len(want) {
				t.Fatalf("%s holds %v", table, rows)
			}
			for i, row := range rows {
				// MySQL's rows space their fields.
				if !strings.Contains(strings.NewReplacer(`": `, `":`, `, "`, `,"`).Replace(row), want[i]) {
					t.Errorf("%s holds %v, want %v", table, rows, want)
				}
			}
		}
	}

	for name, follow := range map[string]string{
		"MySQL's columns": `"cursor_columns":{"items":"updated_at","orders":"updated_at"}`,
		"MySQL's log":     fmt.Sprintf(`"cdc":{"enabled":true,"server_id":%d}`, uint32(time.Now().UnixNano())|1),
	} {
		t.Run(name, func(t *testing.T) {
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
			root, err := sql.Open("mysql", server.FormatDSN())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			database := fmt.Sprintf("syncer_test_%d", time.Now().UnixNano())
			if _, err := root.Exec("CREATE DATABASE " + database); err != nil {
				t.Fatal(err)
			}
			defer func() { _, _ = root.Exec("DROP DATABASE " + database) }()
			run := func(statements string) {
				t.Helper()
				if _, err := root.Exec("USE " + database + ";" + statements); err != nil {
					t.Fatal(err)
				}
			}
			run(`CREATE TABLE items (id INT PRIMARY KEY, note VARCHAR(20), updated_at DATETIME(6) NOT NULL);
CREATE TABLE orders (id INT PRIMARY KEY, note VARCHAR(20), updated_at DATETIME(6) NOT NULL);
INSERT INTO items VALUES (1, 'first', '2026-01-01'); INSERT INTO orders VALUES (1, 'first', '2026-01-01');`)
			f := newFixture(t, "http://unused", "mysql", fmt.Sprintf(`{"host":%q,"port":%s,"database":%q,"user":%q,"disable_tls":true,%s}`,
				host, port, database, server.User, follow), plan{code: "max"})
			conn := f.store.connectors["conn-1"]
			if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal([]byte(server.Passwd), connector.SecretContext("conn-1")); err != nil {
				t.Fatal(err)
			}
			writes(t, f, run)
		})
	}

	for name, log := range map[string]bool{"PostgreSQL's columns": false, "PostgreSQL's log": true} {
		t.Run(name, func(t *testing.T) {
			publication := fmt.Sprintf("pub_%d", time.Now().UnixNano())
			settings, grants := map[string]any{"cursor_columns": map[string]string{"items": "updated_at", "orders": "updated_at"}}, ""
			if log {
				settings, grants = map[string]any{"cdc": map[string]any{"enabled": true, "publication": publication}}, "REPLICATION"
			}
			f, _, schema, _ := postgresFixture(t, "max", grants, settings)
			f.store.connectors["conn-1"].Kind = "postgres"
			f.syncer.Catalog = connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
			run := func(statements string) {
				t.Helper()
				postgresExec(t, "SET search_path = "+schema+"; "+strings.ReplaceAll(statements, "NOW(6)", "clock_timestamp()"))
			}
			run(fmt.Sprintf(`DROP TABLE a, b;
CREATE TABLE items (id INT PRIMARY KEY, note TEXT, updated_at TIMESTAMPTZ NOT NULL);
CREATE TABLE orders (id INT PRIMARY KEY, note TEXT, updated_at TIMESTAMPTZ NOT NULL);
GRANT SELECT ON ALL TABLES IN SCHEMA %s TO %s;
INSERT INTO items VALUES (1, 'first', '2026-01-01'); INSERT INTO orders VALUES (1, 'first', '2026-01-01');`, schema, schema))
			if log {
				run("CREATE PUBLICATION " + publication + " FOR TABLE items, orders")
				t.Cleanup(func() {
					admin := postgresAdmin(t)
					_, _ = admin.Exec(context.Background(), "DROP PUBLICATION IF EXISTS "+publication)
					for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
						if _, err := admin.Exec(context.Background(), `SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots
WHERE slot_name = 'helix_foundry_conn_1'`); err == nil {
							return
						}
					}
				})
			}
			writes(t, f, run)
		})
	}

	t.Run("MongoDB's change streams", func(t *testing.T) {
		f, db := mongodbFixture(t, "max", "")
		items, orders := db.Name()+".items", db.Name()+".orders"
		doc := func(id int, note string) bson.D {
			return bson.D{{Key: "_id", Value: int32(id)}, {Key: "note", Value: note}}
		}
		insertMongo(t, db.Collection("items"), doc(1, "first"))
		insertMongo(t, db.Collection("orders"), doc(1, "first"))
		conn := f.store.connectors["conn-1"]
		conn.Config = discovered(t, f)
		conn.ExcludedTables = []string{items}
		f.run(t, "sync-1")
		insertMongo(t, db.Collection("items"), doc(2, "left out"))
		insertMongo(t, db.Collection("orders"), doc(2, "before"))
		f.gains(t, "sync-2", items)
		if _, err := db.Collection("items").UpdateOne(t.Context(), bson.D{{Key: "_id", Value: int32(1)}},
			bson.D{{Key: "$set", Value: bson.D{{Key: "note", Value: "after"}}}}); err != nil {
			t.Fatal(err)
		}
		insertMongo(t, db.Collection("orders"), doc(3, "after"))
		f.run(t, "sync-3")
		if rows := f.snapshotRows(t, items); !slices.Equal(rows, []string{`{"_id":1,"note":"after"}`, `{"_id":2,"note":"left out"}`}) {
			t.Errorf("items holds %v", rows)
		}
		if rows := f.snapshotRows(t, orders); !slices.Equal(rows, []string{`{"_id":1,"note":"first"}`, `{"_id":2,"note":"before"}`, `{"_id":3,"note":"after"}`}) {
			t.Errorf("orders holds %v", rows)
		}
	})
}
