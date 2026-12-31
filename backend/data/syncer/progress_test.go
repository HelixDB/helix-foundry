package syncer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// steppedKind is a fakeKind that calls step before it writes each row.
type steppedKind struct {
	*fakeKind
	step func()
}

func (k steppedKind) Sync(_ context.Context, _ connector.Source, table connector.Table, w connector.RowWriter) (connector.Table, error) {
	for _, row := range k.rows[table.Name] {
		k.step()
		if err := w.WriteJSON([]byte(row)); err != nil {
			return connector.Table{}, err
		}
	}
	return table, nil
}

func ordersRows(n int) *fakeKind {
	rows := make([]string, n)
	for i := range rows {
		rows[i] = fmt.Sprintf(`{"id":%d}`, i)
	}
	return &fakeKind{
		discovery: connector.Discovery{Tables: []connector.Table{{Name: "orders", PrimaryKey: []string{"id"}}}},
		rows:      map[string][]string{"orders": rows},
	}
}

func TestSyncProgress(t *testing.T) {
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	// The first row writes at once; then a row writes only once
	// progressEvery has passed since the last write, so rows 20s apart
	// write at the first, third and fifth.
	t.Run("writes at the first row, then at most once an interval", func(t *testing.T) {
		at := start
		kind := steppedKind{fakeKind: ordersRows(5), step: func() { at = at.Add(20 * time.Second) }}
		f := newFixture(t, "http://unused", "fake", `{}`, nil)
		f.syncer.Catalog = connector.NewCatalogOf(kind)
		f.syncer.Now = func() time.Time { return at }
		f.run(t, "sync-1")
		if want := []string{"sync-1@worker-1", "sync-1@worker-1", "sync-1@worker-1"}; !slices.Equal(f.store.progress, want) {
			t.Fatalf("progress = %v, want %v", f.store.progress, want)
		}
	})

	t.Run("says which table it reads and how many are finished", func(t *testing.T) {
		f := newFixture(t, "http://unused", "fake", `{}`, nil)
		f.syncer.Catalog = connector.NewCatalogOf(ordersRows(9))
		f.syncer.Now = func() time.Time { return start }
		f.run(t, "sync-1")
		first := model.ConnectorSyncState{TablesTotal: 1, CurrentTable: "orders"}
		last := model.ConnectorSyncState{TablesTotal: 1, TablesDone: 1, RowsRead: 9}
		if len(f.store.states) == 0 || f.store.states[0] != first || f.store.states[len(f.store.states)-1] != last {
			t.Fatalf("states = %+v", f.store.states)
		}
	})

	t.Run("counts each table of a pass once", func(t *testing.T) {
		kind := &passKind{noteKind: &noteKind{changeKind: *twoTablesKind()}}
		f := newFixture(t, "http://unused", "fake", `{}`, nil)
		f.syncer.Catalog = connector.NewCatalogOf(kind)
		f.run(t, "sync-1")
		var done []int
		for _, st := range f.store.states {
			if st.TablesTotal != 2 || st.CurrentTable != "" {
				t.Fatalf("states = %+v", f.store.states)
			}
			done = append(done, st.TablesDone)
		}
		if got := slices.Compact(done); !slices.Equal(got, []int{0, 1, 2}) {
			t.Fatalf("tables done = %v", got)
		}
	})

	// A fast read of many rows writes once.
	t.Run("writes once for a read within one interval", func(t *testing.T) {
		f := newFixture(t, "http://unused", "fake", `{}`, nil)
		f.syncer.Catalog = connector.NewCatalogOf(ordersRows(9))
		f.syncer.Now = func() time.Time { return start }
		f.run(t, "sync-1")
		if !slices.Equal(f.store.progress, []string{"sync-1@worker-1"}) {
			t.Fatalf("progress = %v", f.store.progress)
		}
	})

	// Discovery alone, or a table with no rows, read nothing from the source.
	t.Run("writes nothing until a row is read", func(t *testing.T) {
		f := newFixture(t, "http://unused", "fake", `{}`, nil)
		f.syncer.Catalog = connector.NewCatalogOf(ordersRows(0))
		f.run(t, "sync-1")
		if len(f.store.progress) != 0 {
			t.Fatalf("progress = %v", f.store.progress)
		}
	})

	// A change read's changes are rows from the source too.
	t.Run("writes as a change read reads changes", func(t *testing.T) {
		kind := ordersKind(`{"id":1}`)
		f := newChangeFixture(t, kind, "pro")
		f.run(t, "sync-1")
		kind.changes = append(kind.changes, func(w connector.ChangeWriter) error {
			return w.Upsert("orders", map[string]any{"id": 2})
		})
		f.store.progress = nil
		f.run(t, "sync-2")
		if len(kind.cursors) != 1 || !slices.Equal(f.store.progress, []string{"sync-2@worker-1"}) {
			t.Fatalf("cursors = %v, progress = %v", kind.cursors, f.store.progress)
		}
	})

	// A pass reads every table through its writers.
	t.Run("writes as a pass reads", func(t *testing.T) {
		f := newNoteFixture(t, newPassKind(connector.CaptureFull))
		f.run(t, "sync-1")
		if !slices.Equal(f.store.progress, []string{"sync-1@worker-1"}) {
			t.Fatalf("progress = %v", f.store.progress)
		}
	})

	// Progress says the sync is alive: losing a write of it fails nothing.
	t.Run("a failed write fails nothing", func(t *testing.T) {
		f := newFixture(t, "http://unused", "fake", `{}`, nil)
		f.syncer.Catalog = connector.NewCatalogOf(ordersRows(3))
		f.store.failProgress = errors.New("database unavailable")
		if res := f.run(t, "sync-1"); res.Rows != 3 || len(f.store.progress) != 0 {
			t.Fatalf("Run = %+v, progress = %v", res, f.store.progress)
		}
	})

	// Rows a pass discards (an earlier attempt published their table) were
	// read from the source all the same; a lost lease writes nothing and
	// is left to the table writes that guard it; no progress notes nothing.
	t.Run("notes discarded rows, ignores a lost lease", func(t *testing.T) {
		f := newFixture(t, "http://unused", "fake", `{}`, nil)
		at := start
		f.syncer.Now = func() time.Time { return at }
		p := &progress{ctx: context.Background(), s: f.syncer, sync: newSync("sync-1")}
		if err := (&discard{progress: p}).WriteJSON([]byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		at = at.Add(progressEvery)
		f.store.leaseOwner = "worker-2"
		if err := (&discard{progress: p}).Write(map[string]any{}); err != nil {
			t.Fatal(err)
		}
		(*progress)(nil).read()
		if err := (&discard{}).Write(map[string]any{}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(f.store.progress, []string{"sync-1@worker-1"}) {
			t.Fatalf("progress = %v", f.store.progress)
		}
	})

	// Rows a kind stages count as it stages them, at most one write an
	// interval, and not again as they are written, by any writer; a replay
	// that fails leaves the rows after it counted.
	t.Run("counts staged rows once", func(t *testing.T) {
		f := newFixture(t, "http://unused", "fake", `{}`, nil)
		at := start
		f.syncer.Now = func() time.Time { return at }
		p := &progress{ctx: context.Background(), s: f.syncer, sync: newSync("sync-1")}
		for range 1000 {
			p.Staged()
		}
		if p.rows.Load() != 1000 || len(f.store.progress) != 1 {
			t.Fatalf("staged %d rows in %d writes", p.rows.Load(), len(f.store.progress))
		}
		at = at.Add(progressEvery)
		failed := errors.New("the disk is full")
		sets := &changeSets{progress: p, dir: t.TempDir(), sets: map[string]*snapshot.ChangeSet{}}
		defer sets.close()
		out, err := snapshot.NewWriter(t.TempDir(), 10, 1<<10)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = out.Close() }()
		pw := &passWriter{Writer: out, progress: p}
		if err := p.Replay(func() error {
			for _, write := range []func(map[string]any) error{pw.Write, (&discard{progress: p}).Write,
				func(row map[string]any) error { return sets.Upsert("orders", row) }} {
				if err := write(map[string]any{"id": 1}); err != nil {
					return err
				}
			}
			return failed
		}); !errors.Is(err, failed) {
			t.Fatalf("Replay = %v", err)
		}
		if p.rows.Load() != 1000 || len(f.store.progress) != 1 {
			t.Fatalf("a replay noted rows: %d in %d writes", p.rows.Load(), len(f.store.progress))
		}
		if err := pw.Write(map[string]any{"id": 2}); err != nil {
			t.Fatal(err)
		}
		if p.rows.Load() != 1001 || f.rowsRead() != 1001 || len(f.store.progress) != 2 {
			t.Fatalf("after the replay: %d rows, states %+v", p.rows.Load(), f.store.states)
		}
	})
}
