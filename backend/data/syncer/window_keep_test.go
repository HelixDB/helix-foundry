package syncer

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
)

// The rows a window keeps are those older than its first day: a date in the
// window's timezone, a timestamp as its instant, with or without a colon.
func TestKeptBeforeWindow(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	w := &passWriter{before: time.Date(2026, 1, 1, 0, 0, 0, 0, zone), beforeColumns: []string{"at"}}
	for value, kept := range map[string]bool{
		"2025-12-31":                true,
		"2026-01-01":                false,
		"2026-01-01T04:59:59+0000":  true,
		"2026-01-01T05:00:00+0000":  false,
		"2025-12-31T23:59:59-05:00": true,
	} {
		got, err := w.unseen(map[string]json.RawMessage{"at": json.RawMessage(`"` + value + `"`)})
		if err != nil || got != kept {
			t.Errorf("%s: kept = %v, %v, want %v", value, got, err, kept)
		}
	}
}

// unreadPartKind reads its table in parts, of which the source gives nothing
// about the one refused names.
type unreadPartKind struct {
	*fakeKind
	refused string
}

func (k *unreadPartKind) Sync(ctx context.Context, src connector.Source, table connector.Table, w connector.RowWriter) (connector.Table, error) {
	keeper := w.(connector.UnreadKeeper)
	if err := keeper.KeepUnread(func(row map[string]json.RawMessage) bool { return string(row["part"]) == k.refused }); err != nil {
		return table, err
	}
	if k.refused != "" {
		keeper.Unread(connector.ReadGap{Reason: "no report"})
	}
	return k.fakeKind.Sync(ctx, src, table, w)
}

// A full read keeps the stored rows of the part it got nothing about alone,
// and the sync says so; the parts it read lose what the source dropped.
func TestSyncerKeepsUnreadPart(t *testing.T) {
	kind := &unreadPartKind{fakeKind: &ordersKind(`{"id":1,"part":1}`, `{"id":2,"part":2}`, `{"id":3,"part":2}`).fakeKind}
	f := newFakeFixture(t, kind.fakeKind, `{}`)
	f.syncer.Catalog = connector.NewCatalogOf(kind)
	for i, step := range []struct {
		refused    string
		rows, want []string
		gaps       []string
	}{
		{"", kind.rows["orders"], []string{`{"id":1,"part":1}`, `{"id":2,"part":2}`, `{"id":3,"part":2}`}, nil},
		{"1", []string{`{"id":2,"part":2}`}, []string{`{"id":1,"part":1}`, `{"id":2,"part":2}`}, []string{"orders: no report"}},
		{"", []string{`{"id":2,"part":2}`}, []string{`{"id":2,"part":2}`}, nil},
	} {
		kind.refused, kind.rows["orders"] = step.refused, step.rows
		got, err := f.syncer.Run(t.Context(), newSync("sync-"+string(rune('1'+i))))
		if err != nil || !slices.Equal(got.Gaps, step.gaps) {
			t.Fatalf("step %d: gaps = %v, err = %v", i, got.Gaps, err)
		}
		if rows := lines(t, f.snapshots.objects[f.store.tables["orders"].S3Key]); !slices.Equal(slices.Sorted(slices.Values(rows)), step.want) {
			t.Fatalf("step %d: rows = %v", i, rows)
		}
	}
}

// learningKind declares no columns: they are those of the rows it writes.
type learningKind struct {
	*fakeKind
	learned []map[string]any
	keeps   bool // the stored rows it leaves out
}

func (k *learningKind) Sync(_ context.Context, _ connector.Source, table connector.Table, w connector.RowWriter) (connector.Table, error) {
	if k.keeps {
		if err := w.(connector.UnwrittenKeeper).KeepUnwritten(); err != nil {
			return table, err
		}
	}
	for _, row := range k.learned {
		if err := w.Write(row); err != nil {
			return table, err
		}
	}
	return table, nil
}

// A table read without a row still says what it holds: its key's columns
// before it ever had one, then those its last rows had, kept or gone.
func TestSyncerEmptyTableKeepsColumns(t *testing.T) {
	kind := &learningKind{fakeKind: &ordersKind().fakeKind}
	f := newFakeFixture(t, kind.fakeKind, `{}`)
	f.syncer.Catalog = connector.NewCatalogOf(kind)
	for i, step := range []struct {
		rows  []map[string]any
		keeps bool
		count int64
		want  []string
	}{
		{nil, false, 0, []string{"id"}},
		{[]map[string]any{{"id": 1, "total": 5}}, false, 1, []string{"id", "total"}},
		{nil, true, 1, []string{"id", "total"}},
		{nil, false, 0, []string{"id", "total"}},
	} {
		kind.learned, kind.keeps = step.rows, step.keeps
		if _, err := f.syncer.Run(t.Context(), newSync("sync-"+string(rune('1'+i)))); err != nil {
			t.Fatal(err)
		}
		table := f.store.tables["orders"]
		var columns []connector.Column
		if err := json.Unmarshal(table.Columns, &columns); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, c := range columns {
			names = append(names, c.Name)
		}
		if table.RowCount != step.count || !slices.Equal(names, step.want) {
			t.Fatalf("step %d: %d rows, columns %v; want %v", i, table.RowCount, names, step.want)
		}
	}
}
