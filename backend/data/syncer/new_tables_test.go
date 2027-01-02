package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// logKind is a source of tables whose every row has the number of the write
// that last touched it, which its cursor holds by table. asked are the
// tables it was asked the changes of. beforeSync, when set, runs just before
// a table is read in full: what the source is written between a sync's
// change read and its full read.
type logKind struct {
	tables     []string
	rows       map[string]map[int]int // each table's rows, id to the write that touched it
	writes     int
	asked      []string
	synced     []string
	beforeSync func(table string)
	failOnce   map[string]error
}

func newLogKind(tables ...string) *logKind {
	k := &logKind{tables: tables, rows: map[string]map[int]int{}, failOnce: map[string]error{}}
	for _, t := range tables {
		k.write(t, 1)
		k.write(t, 2)
	}
	return k
}

// write inserts or updates row id of table.
func (k *logKind) write(table string, id int) {
	if k.rows[table] == nil {
		k.rows[table] = map[int]int{}
	}
	k.writes++
	k.rows[table][id] = k.writes
}

// lines are table's rows as a snapshot holds them.
func (k *logKind) lines(table string) []string {
	var out []string
	for id, write := range k.rows[table] {
		out = append(out, fmt.Sprintf(`{"id":%d,"write":%d}`, id, write))
	}
	slices.Sort(out)
	return out
}

// took are the tables asked for changes and read in full since the last call.
func (k *logKind) took() (asked, synced []string) {
	asked, synced = k.asked, k.synced
	k.asked, k.synced = nil, nil
	slices.Sort(asked)
	slices.Sort(synced)
	return asked, synced
}

func (k *logKind) Name() string                                          { return "fake" }
func (k *logKind) DisplayName() string                                   { return "Fake" }
func (k *logKind) Prepare(src connector.Source) (json.RawMessage, error) { return src.Settings, nil }
func (k *logKind) Hint(string) string                                    { return "" }

func (k *logKind) Discover(context.Context, connector.Source) (connector.Discovery, error) {
	var d connector.Discovery
	for _, t := range k.tables {
		d.Tables = append(d.Tables, connector.Table{Name: t, PrimaryKey: []string{"id"}})
	}
	return d, nil
}

func (k *logKind) Sync(_ context.Context, _ connector.Source, table connector.Table, w connector.RowWriter) (connector.Table, error) {
	if k.beforeSync != nil {
		k.beforeSync(table.Name)
	}
	k.synced = append(k.synced, table.Name)
	if err := k.failOnce[table.Name]; err != nil {
		delete(k.failOnce, table.Name)
		return table, err
	}
	for _, row := range k.lines(table.Name) {
		if err := w.WriteJSON([]byte(row)); err != nil {
			return table, err
		}
	}
	return table, nil
}

func (k *logKind) Capture(connector.Source, string) connector.Capture { return connector.CaptureCursor }

func (k *logKind) Start(_ context.Context, _ connector.Source, tables []connector.Table) (connector.Start, error) {
	cursor := map[string]int{}
	for _, t := range tables {
		cursor[t.Name] = k.writes
	}
	raw, err := json.Marshal(cursor)
	return connector.Start{Cursor: raw}, err
}

func (k *logKind) Changes(_ context.Context, _ connector.Source, tables []connector.Table, cursor json.RawMessage, w connector.ChangeWriter) (json.RawMessage, error) {
	var prev map[string]int
	if err := json.Unmarshal(connector.KeepFullReadTries(cursor, nil), &prev); err != nil {
		return nil, err
	}
	next := map[string]int{}
	for _, t := range tables {
		next[t.Name] = k.writes
		since, known := prev[t.Name]
		if !known {
			w.Reset(t.Name, "new")
			continue
		}
		if err := k.changes(t.Name, since, w); err != nil {
			return nil, err
		}
	}
	return json.Marshal(next)
}

func (k *logKind) changes(table string, since int, w connector.ChangeWriter) error {
	k.asked = append(k.asked, table)
	for id, write := range k.rows[table] {
		if write > since {
			if err := w.Upsert(table, map[string]any{"id": id, "write": write}); err != nil {
				return err
			}
		}
	}
	return nil
}

// newTablesKind is a logKind whose change reads take in a table new to the
// cursor (connector.NewTableFollower).
type newTablesKind struct{ *logKind }

func (newTablesKind) FollowsNewTables() {}

// skippingKind is a logKind that asks for no changes of a table its sync
// reads in full (connector.FullReadTeller).
type skippingKind struct{ *logKind }

func (k skippingKind) Changes(_ context.Context, _ connector.Source, tables []connector.Table, cursor json.RawMessage, w connector.ChangeWriter) (json.RawMessage, error) {
	var prev map[string]int
	if err := json.Unmarshal(connector.KeepFullReadTries(cursor, nil), &prev); err != nil {
		return nil, err
	}
	next := map[string]int{}
	for _, t := range tables {
		next[t.Name] = k.writes
		if w.(connector.FullReadTeller).ReadsInFull(t.Name) {
			continue
		}
		if err := k.changes(t.Name, prev[t.Name], w); err != nil {
			return nil, err
		}
	}
	return json.Marshal(next)
}

// holds fails the test unless f holds every row of k's tables as they are.
func (f fixture) holds(t *testing.T, k *logKind, tables ...string) {
	t.Helper()
	for _, table := range tables {
		if got, want := f.snapshotRows(t, table), k.lines(table); !slices.Equal(got, want) {
			t.Fatalf("%s holds %v, want %v", table, got, want)
		}
	}
}

// A connection that gains a table reads that table in full and the others'
// changes, where the kind's cursor takes the table in.
func TestSyncerNewTable(t *testing.T) {
	run := func(t *testing.T, f fixture, id string) Result {
		t.Helper()
		res, err := f.syncer.Run(context.Background(), newSync(id))
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	// left is a connector of orders and items synced with items left out.
	left := func(t *testing.T, kind connector.Kind, log *logKind) fixture {
		t.Helper()
		f := newChangeFixture(t, kind, "pro")
		f.store.connectors["conn-1"].ExcludedTables = []string{"items"}
		run(t, f, "sync-1")
		log.took()
		f.store.connectors["conn-1"].ExcludedTables = nil
		return f
	}

	t.Run("is read in full alone, and followed from then on", func(t *testing.T) {
		log := newLogKind("orders", "items")
		f := left(t, newTablesKind{log}, log)
		log.write("orders", 3)
		// Both tables are written between the change read and the full read.
		log.beforeSync = func(table string) {
			log.beforeSync = nil
			log.write("orders", 1)
			log.write("items", 3)
		}
		res := run(t, f, "sync-2")
		asked, synced := log.took()
		if res.Mode != model.ConnectorSyncChanges || !slices.Equal(synced, []string{"items"}) || !slices.Equal(asked, []string{"orders"}) {
			t.Fatalf("mode %s, asked %v, read in full %v", res.Mode, asked, synced)
		}
		f.holds(t, log, "items")
		log.write("items", 2)
		res = run(t, f, "sync-3")
		if asked, synced = log.took(); res.Mode != model.ConnectorSyncChanges || len(synced) != 0 || !slices.Equal(asked, []string{"items", "orders"}) {
			t.Fatalf("mode %s, asked %v, read in full %v", res.Mode, asked, synced)
		}
		f.holds(t, log, "orders", "items")
	})

	t.Run("makes the sync read every table in full where the kind doesn't say it takes one in", func(t *testing.T) {
		log := newLogKind("orders", "items")
		f := left(t, log, log)
		res := run(t, f, "sync-2")
		if asked, synced := log.took(); res.Mode != model.ConnectorSyncFull || len(asked) != 0 || !slices.Equal(synced, []string{"items", "orders"}) {
			t.Fatalf("mode %s, asked %v, read in full %v", res.Mode, asked, synced)
		}
		f.holds(t, log, "orders", "items")
	})

	// The first attempt stores the new table, then fails before its cursor is:
	// the retry starts from the cursor that doesn't know the table.
	t.Run("loses nothing when the attempt that read it fails", func(t *testing.T) {
		log := newLogKind("orders", "items", "notes")
		f := newChangeFixture(t, newTablesKind{log}, "pro")
		f.store.connectors["conn-1"].ExcludedTables = []string{"items", "notes"}
		run(t, f, "sync-1")
		f.store.connectors["conn-1"].ExcludedTables = nil
		before := string(f.store.connectors["conn-1"].ChangeCursor)
		log.failOnce["notes"] = errors.New("the source went away")
		if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); err == nil {
			t.Fatal("the first attempt succeeded")
		}
		if f.store.tables["items"] == nil || string(f.store.connectors["conn-1"].ChangeCursor) != before {
			t.Fatalf("tables %v, cursor %s", slices.Collect(maps.Keys(f.store.tables)), f.store.connectors["conn-1"].ChangeCursor)
		}
		log.write("items", 1)
		log.write("orders", 4)
		log.took()
		retry := newSync("sync-2")
		retry.Attempts = 2
		if _, err := f.syncer.Run(context.Background(), retry); err != nil {
			t.Fatal(err)
		}
		if _, synced := log.took(); slices.Contains(synced, "orders") {
			t.Fatalf("read in full %v", synced)
		}
		f.holds(t, log, "orders", "items", "notes")
	})

	t.Run("reads every table in full when the settings were changed otherwise", func(t *testing.T) {
		log := newLogKind("orders", "items")
		f := left(t, newTablesKind{log}, log)
		f.store.connectors["conn-1"].ChangeCursor = nil // as the store does for them
		res := run(t, f, "sync-2")
		if _, synced := log.took(); res.Mode != model.ConnectorSyncFull || !slices.Equal(synced, []string{"items", "orders"}) {
			t.Fatalf("mode %s, read in full %v", res.Mode, synced)
		}
	})

	t.Run("reads every table in full on a plan without change reads", func(t *testing.T) {
		log := newLogKind("orders", "items")
		f := newChangeFixture(t, newTablesKind{log}, "free")
		f.store.connectors["conn-1"].ExcludedTables = []string{"items"}
		run(t, f, "sync-1")
		log.took()
		f.store.connectors["conn-1"].ExcludedTables = nil
		res := run(t, f, "sync-2")
		if _, synced := log.took(); res.Mode != model.ConnectorSyncFull || !slices.Equal(synced, []string{"items", "orders"}) {
			t.Fatalf("mode %s, read in full %v", res.Mode, synced)
		}
	})
}

// A table due for a reconcile is read in full after the change read, which a
// kind that asks makes no request of that table for.
func TestSyncerSkipsChangesOfATableReadInFull(t *testing.T) {
	for name, kindOf := range map[string]func(*logKind) connector.Kind{
		"a kind that asks":    func(k *logKind) connector.Kind { return skippingKind{k} },
		"a kind that doesn't": func(k *logKind) connector.Kind { return k },
	} {
		t.Run(name, func(t *testing.T) {
			log := newLogKind("orders", "items")
			f := newChangeFixture(t, kindOf(log), "pro")
			now := time.Now().UTC()
			f.syncer.Now = func() time.Time { return now }
			run := func(id string) Result {
				t.Helper()
				res, err := f.syncer.Run(context.Background(), newSync(id))
				if err != nil {
					t.Fatal(err)
				}
				return res
			}
			run("sync-1")
			log.took()
			// Only orders is due: items was read in full just now.
			long := now.Add(-48 * time.Hour)
			f.store.tables["orders"].ReconciledAt = &long
			log.write("orders", 3)
			log.write("items", 3)
			delete(log.rows["orders"], 2) // which only a full read sees
			// Rows change after the change read, before orders is read in full.
			log.beforeSync = func(string) {
				log.beforeSync = nil
				log.write("orders", 4)
				log.write("items", 4)
			}
			res := run("sync-2")
			want := []string{"items"}
			if _, asks := kindOf(log).(skippingKind); !asks {
				want = []string{"items", "orders"}
			}
			if asked, synced := log.took(); res.Mode != model.ConnectorSyncChanges || !slices.Equal(asked, want) || !slices.Equal(synced, []string{"orders"}) {
				t.Fatalf("mode %s, asked %v, want %v, read in full %v", res.Mode, asked, want, synced)
			}
			f.holds(t, log, "orders")
			// And after it, before the next change read.
			log.write("orders", 1)
			log.write("orders", 5)
			run("sync-3")
			if asked, synced := log.took(); !slices.Equal(asked, []string{"items", "orders"}) || len(synced) != 0 {
				t.Fatalf("asked %v, read in full %v", asked, synced)
			}
			f.holds(t, log, "orders", "items")
		})
	}

	// A full read that fails leaves the cursor where it was, so the retry
	// starts where the first attempt did.
	t.Run("a full read that fails", func(t *testing.T) {
		log := newLogKind("orders", "items")
		f := newChangeFixture(t, skippingKind{log}, "pro")
		if _, err := f.syncer.Run(context.Background(), newSync("sync-1")); err != nil {
			t.Fatal(err)
		}
		before := string(f.store.connectors["conn-1"].ChangeCursor)
		long := time.Now().Add(-48 * time.Hour)
		f.store.tables["orders"].ReconciledAt = &long
		log.write("orders", 3)
		log.write("items", 3)
		log.failOnce["orders"] = errors.New("the source went away")
		if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); err == nil {
			t.Fatal("the first attempt succeeded")
		}
		if got := string(f.store.connectors["conn-1"].ChangeCursor); got != before {
			t.Fatalf("cursor %s, want %s", got, before)
		}
		log.write("orders", 1)
		retry := newSync("sync-2")
		retry.Attempts = 2
		if _, err := f.syncer.Run(context.Background(), retry); err != nil {
			t.Fatal(err)
		}
		f.holds(t, log, "orders", "items")
	})
}

// On a first sync a followed table over the row limit is left out, and the
// rest sync and follow their changes: each sync names it, none reads it
// until a reconcile interval has passed, unless a person asks for a sync in
// full, and it joins the others once it fits.
func TestSyncerFirstSyncLeavesOutATableOverTheLimit(t *testing.T) {
	for name, of := range map[string]func(*logKind) connector.Kind{
		"a kind that reads every table in full for a new one": func(k *logKind) connector.Kind { return k },
		"a kind that takes a new table into its cursor":       func(k *logKind) connector.Kind { return newTablesKind{k} },
	} {
		t.Run(name, func(t *testing.T) {
			kind := newLogKind("items", "orders")
			kind.write("items", 3)
			f := newChangeFixture(t, of(kind), "pro")
			f.syncer.MaxRows = 2
			now := time.Now().UTC()
			f.syncer.Now = func() time.Time { return now }
			run := func(sync *model.ConnectorSync, mode model.ConnectorSyncMode, synced []string, want string) {
				t.Helper()
				kind.took()
				res, err := f.syncer.Run(context.Background(), sync)
				if want == "" && err != nil {
					t.Fatalf("%s: %v", sync.ID, err)
				}
				if want != "" {
					if fl := failure(t, err); fl.Permanent || !fl.TablesFailed || fl.Message != want+"; the other tables synced" {
						t.Fatalf("%s: failure = %+v, want %q", sync.ID, fl, want)
					}
				}
				if _, got := kind.took(); res.Mode != mode || !slices.Equal(got, synced) {
					t.Fatalf("%s: mode = %s, read in full %v, want %s and %v", sync.ID, res.Mode, got, mode, synced)
				}
				if got := f.snapshotRows(t, "orders"); !slices.Equal(got, kind.lines("orders")) {
					t.Fatalf("%s: orders = %v, want %v", sync.ID, got, kind.lines("orders"))
				}
			}
			over := "table items has more than 2 rows, the most one table may hold"
			left := over + " (left out until it is read again, from " + now.Add(24*time.Hour).Format(time.DateOnly) + ")"
			both := []string{"items", "orders"}

			run(newSync("sync-1"), model.ConnectorSyncFull, both, over)
			kind.write("orders", 1)
			run(newSync("sync-2"), model.ConnectorSyncChanges, nil, left)
			kind.write("orders", 2)
			run(newSync("sync-3"), model.ConnectorSyncChanges, nil, left)
			full := newSync("sync-4")
			full.Mode = model.ConnectorSyncFull
			run(full, model.ConnectorSyncFull, both, over)

			// An interval later it is read again, and still doesn't fit.
			mode := model.ConnectorSyncFull
			if _, ok := of(kind).(connector.NewTableFollower); ok {
				mode = model.ConnectorSyncChanges
			}
			now = now.Add(25 * time.Hour)
			kind.write("orders", 1)
			run(newSync("sync-5"), mode, both, over)
			if f.store.tables["items"] != nil {
				t.Fatalf("items = %+v", f.store.tables["items"])
			}

			// Once it fits, it syncs and is followed as the others are.
			delete(kind.rows["items"], 3)
			now = now.Add(25 * time.Hour)
			kind.write("orders", 2)
			run(newSync("sync-6"), mode, both, "")
			kind.write("items", 1)
			run(newSync("sync-7"), model.ConnectorSyncChanges, nil, "")
			if got := f.snapshotRows(t, "items"); !slices.Equal(got, kind.lines("items")) {
				t.Fatalf("items = %v, want %v", got, kind.lines("items"))
			}
			if cursor := f.store.connectors["conn-1"].ChangeCursor; len(connector.FullReadTries(cursor)) != 0 {
				t.Fatalf("cursor = %s", cursor)
			}
		})
	}
}
