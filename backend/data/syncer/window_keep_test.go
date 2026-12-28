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

// unreadPartKind reads its table in parts, of which the source refuses those
// refused names.
type unreadPartKind struct {
	*fakeKind
	refused string
}

func (k *unreadPartKind) Sync(ctx context.Context, src connector.Source, table connector.Table, w connector.RowWriter) (connector.Table, error) {
	keeper := w.(connector.UnreadKeeper)
	if err := keeper.KeepUnread(time.Time{}, func(row map[string]json.RawMessage) bool { return string(row["part"]) == k.refused }); err != nil {
		return table, err
	}
	if k.refused != "" {
		keeper.Unread(connector.ReadGap{Reason: "PART CANCELLED"})
	}
	return k.fakeKind.Sync(ctx, src, table, w)
}

// A full read keeps the stored rows of the part it could not read alone, and
// says so on the sync; the parts it read lose what the source dropped.
func TestSyncerKeepsUnreadPart(t *testing.T) {
	kind := &unreadPartKind{fakeKind: &ordersKind(`{"id":1,"part":1}`, `{"id":2,"part":2}`, `{"id":3,"part":2}`).fakeKind}
	f := newFakeFixture(t, kind.fakeKind, `{}`)
	f.syncer.Catalog = connector.NewCatalogOf(kind)
	for i, step := range []struct {
		refused    string
		rows, want []string
		gaps       int
	}{
		{"", kind.rows["orders"], []string{`{"id":1,"part":1}`, `{"id":2,"part":2}`, `{"id":3,"part":2}`}, 0},
		{"1", []string{`{"id":2,"part":2}`}, []string{`{"id":1,"part":1}`, `{"id":2,"part":2}`}, 1},
		{"", []string{`{"id":2,"part":2}`}, []string{`{"id":2,"part":2}`}, 0},
	} {
		kind.refused, kind.rows["orders"] = step.refused, step.rows
		got, err := f.syncer.Run(t.Context(), newSync("sync-"+string(rune('1'+i))))
		if err != nil || len(got.Gaps) != step.gaps {
			t.Fatalf("step %d: gaps = %v, err = %v", i, got.Gaps, err)
		}
		if rows := lines(t, f.snapshots.objects[f.store.tables["orders"].S3Key]); !slices.Equal(slices.Sorted(slices.Values(rows)), step.want) {
			t.Fatalf("step %d: rows = %v", i, rows)
		}
	}
}
