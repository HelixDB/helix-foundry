package syncer

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// convexDeployment is a Convex deployment a test edits between syncs: its
// tables' documents by id, and the log of every write since it began,
// which a data sync cursor ("c<n>") indexes.
type convexDeployment struct {
	mu     sync.Mutex
	docs   map[string]map[string]string // table, id: the document's JSON
	log    []convexWrite
	synced int // data sync requests
}

// convexWrite is one write: a document's revision, its delete (doc ""), or
// with truncate, the table replaced whole.
type convexWrite struct {
	table, id, doc string
	truncate       bool
}

func (d *convexDeployment) put(table, id, fields string) {
	doc := fmt.Sprintf(`{"_id":%q,"_creationTime":1700000000000,%s}`, id, fields)
	d.docs[table][id] = doc
	d.log = append(d.log, convexWrite{table: table, id: id, doc: doc})
}

func (d *convexDeployment) remove(table, id string) {
	delete(d.docs[table], id)
	d.log = append(d.log, convexWrite{table: table, id: id})
}

// replace truncates table and writes docs, as an import that replaces it does.
func (d *convexDeployment) replace(table string, docs map[string]string) {
	d.docs[table] = map[string]string{}
	d.log = append(d.log, convexWrite{table: table, truncate: true})
	for _, id := range slices.Sorted(maps.Keys(docs)) {
		d.put(table, id, docs[id])
	}
}

func (d *convexDeployment) serve(t *testing.T) string {
	t.Helper()
	value := func(table, id, doc string) string {
		if doc == "" {
			return fmt.Sprintf(`{"component":"","table":%q,"ts":1,"deleted":true,"value":{"_id":%q}}`, table, id)
		}
		return fmt.Sprintf(`{"component":"","table":%q,"ts":1,"deleted":false,"value":%s}`, table, doc)
	}
	page := func(status string, next int, truncates, values []string) string {
		return fmt.Sprintf(`{"truncates":[%s],"values":[%s],"status":{"type":%q},"pagination":{"hasMore":true,"nextCursor":"c%d"}}`,
			strings.Join(truncates, ","), strings.Join(values, ","), status, next)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if r.Header.Get("Authorization") != "Convex sk_test_abc" {
			t.Errorf("%s: Authorization = %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/api/v1/deployment_info":
			_, _ = w.Write([]byte(`{"kind":"cloud","teamId":1,"projectId":2,"id":3}`))
		case "/api/json_schemas":
			_, _ = w.Write([]byte(`{"":{
				"users":{"type":"object","properties":{"_id":{"$description":"Id(users)","type":"string"},"_creationTime":{"type":"number"},"name":{"type":"string"}},"required":["_id","_creationTime","name"]},
				"messages":{"type":"object","properties":{"_id":{"$description":"Id(messages)","type":"string"},"_creationTime":{"type":"number"},"author":{"$description":"Id(users)","type":"string"},"body":{"type":"string"}},"required":["_id","_creationTime","author","body"]}}}`))
		case "/api/v1/data/sync":
			d.synced++
			var body struct {
				Cursor    *string        `json:"cursor"`
				Selection map[string]any `json:"selection"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("data sync: %v", err)
			}
			root, _ := body.Selection[""].(map[string]any)
			selected := func(table string) bool { _, ok := root[table]; return ok }
			if body.Cursor == nil {
				// From no cursor: every document of the tables selected, then up to date.
				var values []string
				for _, table := range slices.Sorted(maps.Keys(d.docs)) {
					for _, id := range slices.Sorted(maps.Keys(d.docs[table])) {
						if selected(table) {
							values = append(values, value(table, id, d.docs[table][id]))
						}
					}
				}
				_, _ = w.Write([]byte(page("upToDate", len(d.log), nil, values)))
				return
			}
			from, err := strconv.Atoi(strings.TrimPrefix(*body.Cursor, "c"))
			if err != nil || from > len(d.log) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"InvalidDataSyncCursor","message":"bad cursor"}`))
				return
			}
			var truncates, values []string
			for _, write := range d.log[from:] {
				switch {
				case !selected(write.table):
				case write.truncate:
					truncates = append(truncates, fmt.Sprintf(`{"component":"","table":%q}`, write.table))
				default:
					values = append(values, value(write.table, write.id, write.doc))
				}
			}
			_, _ = w.Write([]byte(page("upToDate", len(d.log), truncates, values)))
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func convexFixture(t *testing.T, code string, d *convexDeployment) fixture {
	t.Helper()
	f := newFixture(t, "http://unused", "convex", `{"url":"https://happy-otter-123.convex.cloud"}`, plan{code: code})
	endpoints := connector.DefaultEndpoints()
	endpoints.Convex = d.serve(t)
	f.syncer.Catalog = connector.NewCatalog(endpoints, connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	return f
}

func newConvexDeployment() *convexDeployment {
	d := &convexDeployment{docs: map[string]map[string]string{"users": {}, "messages": {}}}
	d.put("users", "u1", `"name":"Ada"`)
	d.put("users", "u2", `"name":"Grace"`)
	d.put("messages", "m1", `"author":"u1","body":"hello"`)
	return d
}

// TestConvexSyncs runs Convex through the syncer on Pro: the first sync
// reads both tables in one data sync and keeps its cursor; the next follows
// a change, a new document and a delete from it; a table Convex replaced
// whole is read again in full in the same sync.
func TestConvexSyncs(t *testing.T) {
	d := newConvexDeployment()
	f := convexFixture(t, "pro", d)
	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || f.store.connectors["conn-1"].ChangeCursor == nil {
		t.Fatalf("mode = %s, cursor = %v", res.Mode, f.store.connectors["conn-1"].ChangeCursor)
	}
	if d.synced != 1 {
		t.Fatalf("the full read ran %d data syncs, want one for both tables", d.synced)
	}
	users := []string{`{"_id":"u1","_creationTime":1700000000000,"name":"Ada"}`, `{"_id":"u2","_creationTime":1700000000000,"name":"Grace"}`}
	if rows := f.snapshotRows(t, "users"); !slices.Equal(rows, users) {
		t.Fatalf("users = %v", rows)
	}
	if rows := f.snapshotRows(t, "messages"); len(rows) != 1 || !strings.Contains(rows[0], `"body":"hello"`) {
		t.Fatalf("messages = %v", rows)
	}

	d.mu.Lock()
	d.put("users", "u1", `"name":"Ada L."`)
	d.put("users", "u3", `"name":"Alan"`)
	d.remove("users", "u2")
	d.mu.Unlock()
	res = f.run(t, "sync-2")
	if res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, "users") {
		t.Fatalf("mode = %s, changed = %v", res.Mode, res.Changed)
	}
	users = []string{`{"_id":"u1","_creationTime":1700000000000,"name":"Ada L."}`, `{"_id":"u3","_creationTime":1700000000000,"name":"Alan"}`}
	if rows := f.snapshotRows(t, "users"); !slices.Equal(rows, users) {
		t.Fatalf("users after changes = %v", rows)
	}

	d.mu.Lock()
	d.replace("messages", map[string]string{"m9": `"author":"u3","body":"imported"`})
	d.mu.Unlock()
	res = f.run(t, "sync-3")
	if res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	if rows := f.snapshotRows(t, "messages"); len(rows) != 1 || !strings.Contains(rows[0], `"_id":"m9"`) {
		t.Fatalf("messages after the import = %v", rows)
	}
	if rows := f.snapshotRows(t, "users"); !slices.Equal(rows, users) {
		t.Fatalf("users after the import = %v", rows)
	}
}

// A Free workspace syncs a database as any other source, reading it in full
// each time: its plan has every source, and no way to follow changes.
func TestConvexOnFree(t *testing.T) {
	d := newConvexDeployment()
	f := convexFixture(t, "free", d)
	for _, id := range []string{"sync-1", "sync-2"} {
		if res := f.run(t, id); res.Mode != model.ConnectorSyncFull || res.Plan.Code != "free" {
			t.Fatalf("%s: mode = %s on %s", id, res.Mode, res.Plan.Code)
		}
	}
	if rows := f.snapshotRows(t, "users"); len(rows) != 2 {
		t.Fatalf("users = %v", rows)
	}
}

// A table past the syncer's limit in a Convex read fails alone: Start's
// read, which holds no more than the limit, lets it go once messages and it
// together pass it, and its read alone stops at the limit, while messages
// is written from Start's read. So does one with no snapshot yet, on the
// first sync.
func TestConvexTableOverLimit(t *testing.T) {
	d := newConvexDeployment()
	f := convexFixture(t, "pro", d)
	if _, err := f.syncer.Run(t.Context(), f.sync); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.put("users", "u3", `"name":"Alan"`)
	d.put("messages", "m2", `"author":"u3","body":"again"`)
	d.mu.Unlock()
	f.syncer.MaxRows = 2
	// A cursor Convex won't resume: the sync reads in full through Start.
	f.store.connectors["conn-1"].ChangeCursor = json.RawMessage(`{"deployment":"cloud:1:2:3","tables":["messages","users"],"cursor":"c999"}`)
	synced := d.synced
	res, err := f.syncer.Run(t.Context(), newSync("sync-2"))
	if fl := failure(t, err); !fl.TablesFailed || !strings.Contains(fl.Message, "table users has more than 2 rows") || res.Mode != model.ConnectorSyncFull {
		t.Fatalf("mode = %s, failure = %+v", res.Mode, fl)
	}
	if d.synced-synced != 3 {
		t.Fatalf("the sync ran %d data sync requests, want the refused cursor, Start's read and users alone", d.synced-synced)
	}
	if rows := f.snapshotRows(t, "messages"); len(rows) != 2 {
		t.Fatalf("messages = %v", rows)
	}
	if rows := f.snapshotRows(t, "users"); len(rows) != 2 {
		t.Fatalf("users kept its snapshot = %v", rows)
	}

	first := convexFixture(t, "pro", newConvexDeployment())
	first.syncer.MaxRows = 1
	if fl := failure(t, func() error { _, err := first.syncer.Run(t.Context(), first.sync); return err }()); !fl.TablesFailed {
		t.Fatalf("first sync failure = %+v", fl)
	}
	if first.store.tables["users"] != nil || len(first.snapshotRows(t, "messages")) != 1 {
		t.Fatalf("first sync tables = %v", first.store.tables)
	}
}
