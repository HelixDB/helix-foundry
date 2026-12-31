package syncer

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// coverKind is a changeKind whose reads of orders say the days they ask for:
// full, if set, is told the writer of each full read, window each window's.
type coverKind struct {
	*changeKind
	full   func(w connector.RowWriter)
	window func(w connector.ChangeWriter) error
}

func (k *coverKind) Sync(ctx context.Context, src connector.Source, table connector.Table, w connector.RowWriter) (connector.Table, error) {
	if k.full != nil {
		k.full(w)
	}
	return k.changeKind.Sync(ctx, src, table, w)
}

func (k *coverKind) Windows(string) bool                    { return true }
func (k *coverKind) Scope(connector.Source) (string, error) { return "", nil }
func (k *coverKind) Window(_ context.Context, _ connector.Source, _ []connector.Table, _, _ time.Time, w connector.ChangeWriter) error {
	return k.window(w)
}

func covered(from, through string) func(connector.RowWriter) {
	return func(w connector.RowWriter) {
		w.(connector.CoverageWriter).Covers(date(from), date(through), date(from))
	}
}

// keeping is covered for a read that keeps the stored rows of the days from
// kept, "" for all, to from.
func keeping(from, through, kept string) func(connector.RowWriter) {
	return func(w connector.RowWriter) {
		if err := w.(connector.RowKeeper).KeepWhere("month", "2026-01"); err != nil {
			panic(err)
		}
		var at time.Time
		if kept != "" {
			at = date(kept)
		}
		w.(connector.CoverageWriter).Covers(date(from), date(through), at)
	}
}

func date(day string) time.Time {
	at, err := time.Parse(time.DateOnly, day)
	if err != nil {
		panic(err)
	}
	return at
}

// The days a snapshot covers are those its reads asked for: a full read's
// replace them, but for earlier ones whose rows it kept, and a change read's
// or a window's make them longer only where they touch.
func TestSyncerCoverage(t *testing.T) {
	start := func(t *testing.T) (*coverKind, fixture) {
		t.Helper()
		kind := &coverKind{changeKind: ordersKind(`{"id":1,"month":"2026-01"}`), full: covered("2026-02-01", "2026-02-10")}
		f := newChangeFixture(t, kind, "pro")
		f.syncer.Now = func() time.Time { return time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC) }
		if _, err := f.syncer.Run(context.Background(), f.sync); err != nil {
			t.Fatal(err)
		}
		return kind, f
	}
	days := func(f fixture) string {
		c := f.store.tables["orders"].Coverage.Days
		if c == nil {
			return "unknown"
		}
		return c.From + ".." + c.Through
	}
	check := func(t *testing.T, f fixture, want string) {
		t.Helper()
		if got := days(f); got != want {
			t.Fatalf("covers %s, want %s", got, want)
		}
	}
	// again reads in full, as a sync whose cursor is gone does.
	again := func(t *testing.T, f fixture, id string) {
		t.Helper()
		f.store.connectors["conn-1"].ChangeCursor = nil
		if _, err := f.syncer.Run(context.Background(), newSync(id)); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("a full read covers what it asked for", func(t *testing.T) {
		_, f := start(t)
		check(t, f, "2026-02-01..2026-02-10")
	})
	t.Run("a table read without a date covers nothing known", func(t *testing.T) {
		kind, f := start(t)
		kind.full = nil
		again(t, f, "sync-2")
		check(t, f, "unknown")
	})
	t.Run("the same rows over other days keep the snapshot and take the days", func(t *testing.T) {
		kind, f := start(t)
		key, seq := f.store.tables["orders"].S3Key, f.store.tables["orders"].ChangeSeq
		kind.full = covered("2026-02-05", "2026-02-20")
		again(t, f, "sync-2")
		check(t, f, "2026-02-05..2026-02-20")
		if got := f.store.tables["orders"]; got.S3Key != key || got.ChangeSeq != seq || got.ReconciledAt == nil || got.SyncID != "sync-2" {
			t.Fatalf("stored %+v, want the snapshot %s kept and reconciled", got, key)
		}
	})
	t.Run("only whole days, none still to come", func(t *testing.T) {
		kind, f := start(t)
		east := time.FixedZone("east", 14*3600)
		for name, tc := range map[string]struct {
			from, through time.Time
			want          string
		}{
			"starts within a day": {time.Date(2026, 2, 1, 0, 0, 1, 0, time.UTC), date("2026-02-10"), "2026-02-02..2026-02-10"},
			"asks for tomorrow":   {date("2026-02-01"), date("2026-03-02"), "2026-02-01..2026-03-01"},
			"a source a day ahead": {time.Date(2026, 2, 1, 0, 0, 0, 0, east), time.Date(2026, 3, 9, 0, 0, 0, 0, east),
				"2026-02-01..2026-03-02"},
			"less than a day": {time.Date(2026, 3, 1, 1, 0, 0, 0, time.UTC), time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC), "unknown"},
		} {
			t.Run(name, func(t *testing.T) {
				kind.full = func(w connector.RowWriter) { w.(connector.CoverageWriter).Covers(tc.from, tc.through, tc.from) }
				again(t, f, "sync-"+name)
				check(t, f, tc.want)
			})
		}
	})

	for name, tc := range map[string]struct {
		full func(connector.RowWriter)
		edit func(f fixture)
		want string
	}{
		"longer by the earlier days it kept":      {full: keeping("2026-02-05", "2026-02-20", ""), want: "2026-02-01..2026-02-20"},
		"from the first day it kept":              {full: keeping("2026-02-05", "2026-02-20", "2026-02-03"), want: "2026-02-03..2026-02-20"},
		"no longer where a day lies between":      {full: keeping("2026-02-12", "2026-02-20", ""), want: "2026-02-12..2026-02-20"},
		"longer where the days only touch":        {full: keeping("2026-02-11", "2026-02-20", ""), want: "2026-02-01..2026-02-20"},
		"no shorter than what it asked for":       {full: keeping("2026-01-01", "2026-02-20", ""), want: "2026-01-01..2026-02-20"},
		"no longer where it kept no rows at all":  {full: covered("2026-02-05", "2026-02-20"), want: "2026-02-05..2026-02-20"},
		"no longer than an earlier unknown":       {full: keeping("2026-02-05", "2026-02-20", ""), edit: func(f fixture) { f.store.tables["orders"].Coverage = model.TableCoverage{} }, want: "2026-02-05..2026-02-20"},
		"no longer than days under other choices": {full: keeping("2026-02-05", "2026-02-20", ""), edit: func(f fixture) { f.store.connectors["conn-1"].Config = json.RawMessage(`{"accounts":["b"]}`) }, want: "2026-02-05..2026-02-20"},
	} {
		t.Run("a full read that keeps rows is "+name, func(t *testing.T) {
			kind, f := start(t)
			if tc.edit != nil {
				tc.edit(f)
			}
			kind.full = tc.full
			kind.rows["orders"] = []string{`{"id":2,"month":"2026-02"}`}
			again(t, f, "sync-2")
			check(t, f, tc.want)
		})
	}

	for name, tc := range map[string]struct {
		from, through string
		want          string
	}{
		"longer":                      {"2026-02-08", "2026-02-20", "2026-02-01..2026-02-20"},
		"longer from the next day":    {"2026-02-11", "2026-02-20", "2026-02-01..2026-02-20"},
		"as they were past a gap":     {"2026-02-12", "2026-02-20", "2026-02-01..2026-02-10"},
		"as they were within them":    {"2026-02-03", "2026-02-04", "2026-02-01..2026-02-10"},
		"longer at the start":         {"2026-01-20", "2026-02-02", "2026-01-20..2026-02-10"},
		"as they were before a gap":   {"2026-01-20", "2026-01-30", "2026-02-01..2026-02-10"},
		"as they were with none said": {"", "", "2026-02-01..2026-02-10"},
	} {
		for rows, change := range map[string]func(connector.ChangeWriter) error{
			"no rows": func(connector.ChangeWriter) error { return nil },
			"the same row": func(w connector.ChangeWriter) error {
				return w.UpsertJSON("orders", []byte(`{"id":1,"month":"2026-01"}`))
			},
			"a new row": func(w connector.ChangeWriter) error { return w.UpsertJSON("orders", []byte(`{"id":2}`)) },
		} {
			read := func(w connector.ChangeWriter) error {
				if tc.from != "" {
					w.(connector.CoverageChangeWriter).Covers("orders", date(tc.from), date(tc.through))
				}
				return change(w)
			}
			t.Run("a change read leaves the days "+name+", with "+rows, func(t *testing.T) {
				kind, f := start(t)
				settings := f.store.tables["orders"].Coverage.Days.Settings
				kind.changes = append(kind.changes, read)
				if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); err != nil {
					t.Fatal(err)
				}
				check(t, f, tc.want)
				if got := f.store.tables["orders"].Coverage.Days.Settings; got == "" || got != settings {
					t.Fatalf("settings %q, want %q", got, settings)
				}
				if writes := len(f.store.covered); writes > 0 && (rows == "a new row" || tc.want == "2026-02-01..2026-02-10") {
					t.Fatalf("stored the days %d times apart from a snapshot", writes)
				}
			})
			t.Run("a window leaves the days "+name+", with "+rows, func(t *testing.T) {
				kind, f := start(t)
				kind.window = read
				sync := newSync("sync-2")
				sync.WindowStart, sync.WindowEnd = "2026-02-01", "2026-02-02"
				if _, err := f.syncer.Run(context.Background(), sync); err != nil {
					t.Fatal(err)
				}
				check(t, f, tc.want)
			})
		}
	}

	t.Run("a change read says nothing of a table of unknown days", func(t *testing.T) {
		kind, f := start(t)
		f.store.tables["orders"].Coverage = model.TableCoverage{}
		kind.changes = append(kind.changes, func(w connector.ChangeWriter) error {
			w.(connector.CoverageChangeWriter).Covers("orders", date("2026-02-01"), date("2026-02-20"))
			return nil
		})
		if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); err != nil {
			t.Fatal(err)
		}
		check(t, f, "unknown")
	})
	t.Run("a read that fails leaves the days as they were", func(t *testing.T) {
		kind, f := start(t)
		kind.changes = append(kind.changes, func(w connector.ChangeWriter) error {
			w.(connector.CoverageChangeWriter).Covers("orders", date("2026-02-01"), date("2026-02-20"))
			return context.DeadlineExceeded
		})
		if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); err == nil {
			t.Fatal("the read succeeded")
		}
		check(t, f, "2026-02-01..2026-02-10")
	})
	t.Run("a table over a limit keeps its snapshot's days", func(t *testing.T) {
		kind, f := start(t)
		f.syncer.MaxRows = 1
		kind.full = covered("2026-02-01", "2026-02-20")
		kind.rows["orders"] = []string{`{"id":1}`, `{"id":2}`}
		f.store.connectors["conn-1"].ChangeCursor = nil
		if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); err == nil {
			t.Fatal("the read succeeded")
		}
		check(t, f, "2026-02-01..2026-02-10")
	})
	t.Run("a sync whose lease is lost can't store the days", func(t *testing.T) {
		kind, f := start(t)
		kind.changes = append(kind.changes, func(w connector.ChangeWriter) error {
			f.store.leaseOwner = "worker-2"
			w.(connector.CoverageChangeWriter).Covers("orders", date("2026-02-01"), date("2026-02-20"))
			return nil
		})
		if _, err := f.syncer.Run(context.Background(), newSync("sync-2")); err == nil {
			t.Fatal("the sync succeeded")
		}
		if got := f.store.tables["orders"].Coverage.Days.Through; got != "2026-02-10" {
			t.Fatalf("covers through %s", got)
		}
	})
}

// The periods a full read is short of stay with its snapshot until a read
// that was counted finds none.
func TestSyncerCoverageShort(t *testing.T) {
	missing := []model.TableShortfall{{Of: "people", Period: "2026-02", Counted: 5, Read: 3}}
	run := func(f fixture, id string) { _, _ = f.syncer.Run(context.Background(), newSync(id)) }
	check := func(t *testing.T, f fixture, want []model.TableShortfall) {
		t.Helper()
		for table, want := range map[string][]model.TableShortfall{"people": want, "calls": nil} {
			if got := f.store.tables[table].Coverage.Short; !slices.Equal(got, want) {
				t.Fatalf("%s is short %+v, want %+v", table, got, want)
			}
		}
	}
	start := func(t *testing.T) (*passKind, fixture) {
		t.Helper()
		kind := newPassKind(connector.CaptureFull)
		kind.short, kind.missing = "table people is incomplete", missing
		f := newNoteFixture(t, kind)
		run(f, "sync-1")
		check(t, f, missing)
		return kind, f
	}
	t.Run("gone once counted whole", func(t *testing.T) {
		kind, f := start(t)
		kind.short, kind.missing = "", nil
		run(f, "sync-2")
		check(t, f, nil)
	})
	t.Run("kept while the same rows couldn't be counted", func(t *testing.T) {
		kind, f := start(t)
		kind.short, kind.missing, kind.uncounted = "", nil, true
		run(f, "sync-2")
		check(t, f, missing)
	})
	t.Run("gone with the rows when others couldn't be counted", func(t *testing.T) {
		kind, f := start(t)
		kind.short, kind.missing, kind.uncounted = "", nil, true
		kind.rows["people"] = append(kind.rows["people"], `{"id":"p9"}`)
		run(f, "sync-2")
		check(t, f, nil)
	})
	t.Run("stored for a table an earlier attempt published", func(t *testing.T) {
		kind := newPassKind(connector.CaptureFull)
		f := newNoteFixture(t, kind)
		f.run(t, "sync-1")
		f.store.tables["calls"].SyncID = "sync-0"
		people := *f.store.tables["people"]
		kind.short, kind.missing = "table people is incomplete", missing
		retry := newSync("sync-1")
		retry.Attempts = 2
		_, _ = f.syncer.Run(context.Background(), retry)
		check(t, f, missing)
		if got := f.store.tables["people"]; got.S3Key != people.S3Key || !reflect.DeepEqual(f.store.covered, []string{"people"}) {
			t.Fatalf("stored %+v, covered %v", got, f.store.covered)
		}
	})
}
