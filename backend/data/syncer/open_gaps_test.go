package syncer

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// gapKind follows orders and items; a full read of orders leaves unread out,
// or, with none, gets no part at all.
type gapKind struct {
	*changeKind
	unread []connector.ReadGap
	from   time.Time // where the full read of orders starts
	none   bool
	limit  error    // fails the full read of orders, after its gaps
	bounds []string // the tables WithPriorBounds was asked for
}

func (k *gapKind) FullReadEvery(string) time.Duration { return 0 }

func (k *gapKind) Changes(ctx context.Context, src connector.Source, tables []connector.Table, raw json.RawMessage, w connector.ChangeWriter) (json.RawMessage, error) {
	_, err := k.changeKind.Changes(ctx, src, tables, raw, w)
	return json.RawMessage(`{"at":"next"}`), err
}

func (k *gapKind) WithoutFullReadCoverage(raw json.RawMessage, _ []string) (json.RawMessage, error) {
	return raw, nil
}

func (k *gapKind) WithPriorBounds(raw, prior json.RawMessage, tables []string) (json.RawMessage, error) {
	if len(prior) == 0 {
		return raw, nil
	}
	k.bounds = append(k.bounds, tables...)
	return prior, nil
}

func (k *gapKind) Sync(ctx context.Context, src connector.Source, table connector.Table, w connector.RowWriter) (connector.Table, error) {
	if table.Name == "orders" {
		keeper := w.(connector.UnreadKeeper)
		if err := keeper.KeepUnread(k.from, func(map[string]json.RawMessage) bool { return len(k.unread) > 0 }); err != nil {
			return table, err
		}
		for _, gap := range k.unread {
			keeper.Unread(gap)
		}
		if k.limit != nil {
			return table, k.limit
		}
		if k.none {
			k.synced = append(k.synced, table.Name)
			return table, &connector.FullReadGap{Message: "NOTHING READ"}
		}
	}
	return k.fakeKind.Sync(ctx, src, table, w)
}

func newGapFixture(t *testing.T) (*gapKind, fixture) {
	kind := &gapKind{changeKind: twoTablesKind()}
	kind.start = json.RawMessage(`{"at":"start"}`)
	return kind, newChangeFixture(t, kind, "pro")
}

func monthGap(month time.Month) connector.ReadGap {
	start := time.Date(2025, month, 1, 0, 0, 0, 0, time.UTC)
	return connector.ReadGap{Reason: month.String() + " CANCELLED", Start: start, End: start.AddDate(0, 1, 0)}
}

// A reconcile that leaves a part unread replaces the changes read in the same
// sync, so the next change read starts where this one did.
func TestSyncerPartialReconcileKeepsChangeBounds(t *testing.T) {
	for _, partial := range []bool{true, false} {
		kind, f := newGapFixture(t)
		if _, err := f.syncer.Run(t.Context(), f.sync); err != nil {
			t.Fatal(err)
		}
		long := time.Now().Add(-72 * time.Hour)
		f.store.tables["orders"].ReconciledAt = &long
		f.sync.ID += "-reconcile"
		want := "next"
		if partial {
			kind.unread, want = []connector.ReadGap{monthGap(time.May)}, "start"
		}
		kind.changes = []func(connector.ChangeWriter) error{func(w connector.ChangeWriter) error {
			return w.Upsert("orders", map[string]any{"id": 9})
		}}
		got, err := f.syncer.Run(t.Context(), f.sync)
		if err != nil || got.Mode != model.ConnectorSyncChanges || (len(got.Gaps) == 1) != partial {
			t.Fatalf("partial=%t: result = %+v, err = %v", partial, got, err)
		}
		var cursor struct{ At string }
		if err := json.Unmarshal(f.store.connectors["conn-1"].ChangeCursor, &cursor); err != nil || cursor.At != want {
			t.Fatalf("partial=%t: cursor = %s, want %s", partial, f.store.connectors["conn-1"].ChangeCursor, want)
		}
		if slices.Contains(kind.bounds, "orders") != partial {
			t.Fatalf("partial=%t: bounds kept of %v", partial, kind.bounds)
		}
	}
}

// Every sync reports a gap until a read covers its period, though none
// between asks for it.
func TestSyncerReportsOpenGapsUntilRead(t *testing.T) {
	kind, f := newGapFixture(t)
	may, june := monthGap(time.May), monthGap(time.June)
	kind.unread = []connector.ReadGap{may, june}
	mayOpen, juneOpen := "table orders: May CANCELLED", "table orders: June CANCELLED"
	read := func(from time.Time, gaps ...connector.ReadGap) func(connector.ChangeWriter) error {
		return func(w connector.ChangeWriter) error {
			w.(connector.ChangeGapWriter).ChangeRead("orders", from)
			for _, gap := range gaps {
				w.(connector.ChangeGapWriter).ChangeGap("orders", gap)
			}
			return nil
		}
	}
	idle := func(connector.ChangeWriter) error { return nil }
	for i, step := range []struct {
		changes func(connector.ChangeWriter) error
		want    []string
	}{
		{nil, []string{mayOpen, juneOpen}}, // the first full read
		{idle, []string{mayOpen, juneOpen}},
		{read(june.Start, june), []string{mayOpen, juneOpen}},
		{read(june.Start), []string{mayOpen}},
		{idle, []string{mayOpen}},
		{read(may.Start), nil},
		{idle, nil},
	} {
		if step.changes != nil {
			kind.changes = []func(connector.ChangeWriter) error{step.changes}
			kind.synced = nil
		}
		got, err := f.syncer.Run(t.Context(), newSync("sync-"+string(rune('1'+i))))
		if err != nil || !slices.Equal(got.Gaps, step.want) {
			t.Fatalf("step %d: gaps = %v, err = %v, want %v", i, got.Gaps, err, step.want)
		}
		if step.changes != nil && len(kind.synced) > 0 {
			t.Fatalf("step %d: read %v in full", i, kind.synced)
		}
	}
}

// Changes a due reconcile replaces are never merged, so when it then fails
// alone, no gap they covered is filled, and none is listed twice.
func TestSyncerFailedReconcileKeepsOpenGaps(t *testing.T) {
	may, june := monthGap(time.May), monthGap(time.June)
	mayOpen, juneOpen := "table orders: May CANCELLED", "table orders: June CANCELLED"
	for _, test := range []struct {
		name          string
		changes, full []connector.ReadGap
		want          []string
	}{
		{"the changes covered it", nil, nil, []string{mayOpen}},
		{"the changes left it open", []connector.ReadGap{may}, nil, []string{mayOpen}},
		{"the changes left another", []connector.ReadGap{june}, nil, []string{mayOpen, juneOpen}},
		{"the full read left it open", nil, []connector.ReadGap{may}, []string{mayOpen}},
	} {
		t.Run(test.name, func(t *testing.T) {
			kind, f := newGapFixture(t)
			kind.unread = []connector.ReadGap{may}
			if _, err := f.syncer.Run(t.Context(), f.sync); err != nil {
				t.Fatal(err)
			}
			long := time.Now().Add(-72 * time.Hour)
			f.store.tables["orders"].ReconciledAt = &long
			kind.unread, kind.limit = test.full, &connector.TableLimitError{Message: "TOO MANY ROWS"}
			kind.changes = []func(connector.ChangeWriter) error{func(w connector.ChangeWriter) error {
				w.(connector.ChangeGapWriter).ChangeRead("orders", may.Start)
				for _, gap := range test.changes {
					w.(connector.ChangeGapWriter).ChangeGap("orders", gap)
				}
				return w.Upsert("orders", map[string]any{"id": 9})
			}}
			got, err := f.syncer.Run(t.Context(), newSync("sync-reconcile"))
			if fl := failure(t, err); !fl.TablesFailed || !slices.Equal(got.Gaps, test.want) {
				t.Fatalf("reconcile: gaps = %v, failure = %+v, want %v", got.Gaps, fl, test.want)
			}
			if got, err = f.syncer.Run(t.Context(), newSync("sync-idle")); err != nil || !slices.Equal(got.Gaps, test.want) {
				t.Fatalf("after: gaps = %v, err = %v, want %v", got.Gaps, err, test.want)
			}
		})
	}
}

// A first read that gets no part of a table publishes nothing of it, and the
// table is tried again alone and spaced: the others are followed meanwhile.
func TestSyncerRetriesUnpublishedTableAlone(t *testing.T) {
	kind, f := newGapFixture(t)
	at := time.Now()
	f.syncer.Now = func() time.Time { return at }
	kind.unread, kind.none = []connector.ReadGap{monthGap(time.May)}, true
	for i, step := range []struct {
		after     time.Duration
		none      bool
		read      []string
		published bool
	}{
		{0, true, []string{"orders", "items"}, false},
		{30 * time.Minute, true, nil, false},
		{31 * time.Minute, true, []string{"orders"}, false},
		{2 * time.Hour, true, nil, false}, // the second try in a row waits a day
		{23 * time.Hour, false, []string{"orders"}, true},
		{time.Minute, false, nil, true},
	} {
		at, kind.synced, kind.none = at.Add(step.after), nil, step.none
		if !step.none {
			kind.unread = nil
		}
		for _, table := range f.store.tables {
			fresh := at // the daily reconcile isn't what this tests
			table.ReconciledAt = &fresh
		}
		got, err := f.syncer.Run(t.Context(), newSync("sync-"+string(rune('1'+i))))
		if err != nil || (len(got.Gaps) == 0) != step.published {
			t.Fatalf("step %d: result = %+v, err = %v", i, got, err)
		}
		if i > 0 && got.Mode != model.ConnectorSyncChanges {
			t.Fatalf("step %d: mode = %s", i, got.Mode)
		}
		if !slices.Equal(kind.synced, step.read) || (f.store.tables["orders"] != nil) != step.published {
			t.Fatalf("step %d: read %v in full, orders = %+v", i, kind.synced, f.store.tables["orders"])
		}
	}
}

// The only table read alone after a first read that got nothing is followed
// from there: the next sync reads its changes and still knows its open gaps.
func TestSyncerFollowsOnlyTableOnceItsRetryPublished(t *testing.T) {
	may := monthGap(time.May)
	for _, test := range []struct {
		name   string
		unread []connector.ReadGap
		want   []string
	}{
		{"in full", nil, nil},
		{"in part", []connector.ReadGap{may}, []string{"table orders: May CANCELLED"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			kind, f := newGapFixture(t)
			f.store.connectors["conn-1"].ExcludedTables = []string{"items"}
			at := time.Now()
			f.syncer.Now = func() time.Time { return at }
			kind.unread, kind.none = []connector.ReadGap{may}, true
			for i, none := range []bool{true, true, false} { // a second try gets nothing either
				if kind.none = none; !none {
					kind.unread = test.unread
				}
				got, err := f.syncer.Run(t.Context(), newSync("sync-"+string(rune('1'+i))))
				if err != nil || (f.store.tables["orders"] == nil) != none {
					t.Fatalf("read %d: result = %+v, err = %v, orders = %+v", i, got, err, f.store.tables["orders"])
				}
				at = at.Add(25 * time.Hour)
			}
			at, kind.synced = time.Now(), nil
			got, err := f.syncer.Run(t.Context(), newSync("sync-next"))
			if err != nil || got.Mode != model.ConnectorSyncChanges || len(kind.synced) > 0 || !slices.Equal(got.Gaps, test.want) {
				t.Fatalf("next: mode = %s, read %v in full, gaps = %v, err = %v, want %v", got.Mode, kind.synced, got.Gaps, err, test.want)
			}
		})
	}
}

// A stored table's open gaps outlast a sync that can't read it again, on a
// plan that follows no changes, and while the source can't read the table.
func TestSyncerKeepsOpenGapsOfStoredTable(t *testing.T) {
	for _, test := range []struct {
		name, plan string
		fail       func(*gapKind)
	}{
		{"no cursor", "free", func(k *gapKind) { k.limit = &connector.TableLimitError{Message: "TOO MANY ROWS"} }},
		{"unavailable", "pro", func(k *gapKind) {
			k.discovery.Tables = slices.DeleteFunc(slices.Clone(k.discovery.Tables), func(t connector.Table) bool { return t.Name == "orders" })
			k.discovery.Unavailable = []connector.Unavailable{{Name: "orders", Reason: "NO ACCESS"}}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			kind, _ := newGapFixture(t)
			f := newChangeFixture(t, kind, test.plan)
			kind.unread = []connector.ReadGap{monthGap(time.May)}
			if _, err := f.syncer.Run(t.Context(), f.sync); err != nil {
				t.Fatal(err)
			}
			kind.unread = nil
			test.fail(kind)
			for _, id := range []string{"sync-2", "sync-3"} {
				got, err := f.syncer.Run(t.Context(), newSync(id))
				if fl := failure(t, err); !fl.TablesFailed || !slices.Equal(got.Gaps, []string{"table orders: May CANCELLED"}) {
					t.Fatalf("%s: gaps = %v, failure = %+v", id, got.Gaps, fl)
				}
			}
		})
	}
}

// An open gap goes only when a read covers its period or the owner leaves
// its table out, whatever else a sync finds, with or without a stored table.
func TestSyncerDropsOpenGapsOnlyWhenReadOrLeftOut(t *testing.T) {
	may, june := monthGap(time.May), monthGap(time.June)
	both := connector.ReadGap{Reason: "both CANCELLED", Start: may.Start, End: june.End}
	mayOpen, juneOpen, nothing := "table orders: May CANCELLED", "table orders: June CANCELLED", "table orders: NOTHING READ"
	without := func(k *gapKind) {
		k.discovery.Tables = slices.DeleteFunc(slices.Clone(k.discovery.Tables), func(t connector.Table) bool { return t.Name == "orders" })
	}
	unavailable := func(k *gapKind, _ *model.Connector) {
		without(k)
		k.discovery.Unavailable = []connector.Unavailable{{Name: "orders", Reason: "NO ACCESS"}}
	}
	readsFrom := func(from time.Time, unread ...connector.ReadGap) func(*gapKind, *model.Connector) {
		return func(k *gapKind, _ *model.Connector) { k.none, k.unread, k.from = false, unread, from }
	}
	reads := func(none bool, unread ...connector.ReadGap) func(*gapKind, *model.Connector) {
		return func(k *gapKind, _ *model.Connector) { k.none, k.unread = none, unread }
	}
	for _, test := range []struct {
		name   string
		change func(*gapKind, *model.Connector)
		want   []string
		fails  bool
	}{
		{"unavailable", unavailable, []string{mayOpen}, false},
		{"unavailable though chosen", func(k *gapKind, c *model.Connector) {
			unavailable(k, c)
			c.Config = json.RawMessage(`{"tables":["orders","items"]}`)
		}, []string{mayOpen}, true},
		{"not listed", func(k *gapKind, _ *model.Connector) { without(k) }, []string{mayOpen}, false},
		{"nothing read, no period named", reads(true), []string{mayOpen, nothing}, false},
		{"nothing read, another period named", reads(true, june), []string{mayOpen, juneOpen}, false},
		{"nothing read, in other parts", reads(true, both), []string{"table orders: both CANCELLED"}, false},
		{"read in part", reads(false, june), []string{juneOpen}, false},
		{"read", reads(false), nil, false},
		{"read from its start", readsFrom(may.Start), nil, false},
		{"read from a later start", readsFrom(june.Start), []string{mayOpen}, false},
		{"read in part from a later start", readsFrom(june.Start, june), []string{mayOpen, juneOpen}, false},
		{"read from within it", readsFrom(may.Start.AddDate(0, 0, 9)), []string{mayOpen}, false},
		{"left out by the kind's settings", func(k *gapKind, _ *model.Connector) {
			without(k)
			k.discovery.LeftOut = []string{"orders"}
		}, nil, false},
		{"excluded", func(_ *gapKind, c *model.Connector) { c.ExcludedTables = []string{"orders"} }, nil, false},
		{"unavailable and excluded", func(k *gapKind, c *model.Connector) {
			unavailable(k, c)
			c.ExcludedTables = []string{"orders"}
		}, nil, false},
		{"not chosen", func(_ *gapKind, c *model.Connector) { c.Config = json.RawMessage(`{"tables":["items"]}`) }, nil, false},
	} {
		for _, stored := range []bool{false, true} {
			if stored && test.name == "unavailable" {
				continue // fails alone: TestSyncerKeepsOpenGapsOfStoredTable
			}
			name := test.name + ", never stored"
			if stored {
				name = test.name + ", stored"
			}
			t.Run(name, func(t *testing.T) {
				kind, f := newGapFixture(t)
				kind.unread, kind.none = []connector.ReadGap{may}, !stored
				if _, err := f.syncer.Run(t.Context(), f.sync); err != nil || (f.store.tables["orders"] != nil) != stored {
					t.Fatalf("first: err = %v, orders = %+v", err, f.store.tables["orders"])
				}
				conn := f.store.connectors["conn-1"]
				test.change(kind, conn)
				next := newSync("sync-2")
				next.Mode = model.ConnectorSyncFull // no table waits
				got, err := f.syncer.Run(t.Context(), next)
				if test.fails {
					if fl := failure(t, err); !fl.TablesFailed {
						t.Fatalf("failure = %+v", fl)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				var kept []string
				for _, gap := range connector.OpenGaps(conn.ChangeCursor)["orders"] {
					kept = append(kept, "table orders: "+gap.Reason)
				}
				if !slices.Equal(got.Gaps, test.want) || !slices.Equal(kept, test.want) {
					t.Fatalf("gaps = %v, kept = %v, want %v", got.Gaps, kept, test.want)
				}
			})
		}
	}
}

// A table never stored that the source can't read for a while is still tried
// alone once it can: the others stay on change reads.
func TestSyncerRetriesUnpublishedTableAloneOnceBack(t *testing.T) {
	kind, f := newGapFixture(t)
	at := time.Now()
	f.syncer.Now = func() time.Time { return at }
	kind.unread, kind.none = []connector.ReadGap{monthGap(time.May)}, true
	if _, err := f.syncer.Run(t.Context(), f.sync); err != nil {
		t.Fatal(err)
	}
	listed := kind.discovery.Tables
	kind.discovery.Tables = slices.DeleteFunc(slices.Clone(listed), func(t connector.Table) bool { return t.Name == "orders" })
	kind.discovery.Unavailable = []connector.Unavailable{{Name: "orders", Reason: "NO ACCESS"}}
	if _, err := f.syncer.Run(t.Context(), newSync("sync-away")); err != nil {
		t.Fatal(err)
	}
	kind.discovery.Tables, kind.discovery.Unavailable = listed, nil
	at, kind.synced, kind.unread, kind.none = at.Add(2*time.Hour), nil, nil, false
	got, err := f.syncer.Run(t.Context(), newSync("sync-back"))
	if err != nil || got.Mode != model.ConnectorSyncChanges || !slices.Equal(kind.synced, []string{"orders"}) || len(got.Gaps) > 0 {
		t.Fatalf("back: mode = %s, read %v in full, gaps = %v, err = %v", got.Mode, kind.synced, got.Gaps, err)
	}
}
