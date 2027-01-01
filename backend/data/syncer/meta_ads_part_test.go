package syncer

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// endingContext is an attempt's context that ends when a test says, with
// err: context.DeadlineExceeded as when it runs out of time.
type endingContext struct {
	context.Context
	err error
}

func (c endingContext) Err() error {
	if c.Context.Err() != nil {
		return c.err
	}
	return nil
}

func ending(err error) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	return endingContext{Context: ctx, err: err}, cancel
}

// attempt runs sync once, ending it with err once the report hang names is
// read, and returns its failure.
func (b *metaAdsBusiness) attempt(t *testing.T, f fixture, sync, hang string, err error) *Failure {
	t.Helper()
	ctx, stop := ending(err)
	b.mu.Lock()
	b.hang, b.stop = hang, stop
	b.mu.Unlock()
	_, rerr := f.syncer.Run(ctx, newSync(sync))
	if rerr == nil {
		t.Fatalf("the read did not stop at %s", hang)
	}
	return failure(t, rerr)
}

// reportsOf are the spans of took of the reports with breakdowns.
func reportsOf(took []string, breakdowns string) []string {
	var out []string
	for _, r := range took {
		if b, span, _ := strings.Cut(r, "|"); b == breakdowns {
			out = append(out, span)
		}
	}
	return out
}

// TestMetaAdsReadGoesOnInsideATable: an attempt that ends inside an insights
// table says where, keeps what it read of the table, and the retry goes on
// there. What it publishes is what a read in one go does.
func TestMetaAdsReadGoesOnInsideATable(t *testing.T) {
	const country = "ad_insights_country_daily"
	// The reports of an account start on these days; the last two hold days
	// Meta may still change.
	first, second, third, last := metaAdsDay(-300), metaAdsDay(-208), metaAdsDay(-116), metaAdsDay(-24)
	settings := fmt.Sprintf(`{"history_start":%q}`, first)
	setup := func(t *testing.T, code string) (*metaAdsBusiness, fixture) {
		b := &metaAdsBusiness{spend: map[string]string{}}
		for _, day := range []int{-300, -209, -208, -150, -117, -100, -31, -30, -1} {
			b.spend[metaAdsDay(day)] = fmt.Sprintf("%d.25", -day)
		}
		f := metaAdsFixture(t, code, settings, b)
		f.syncer.MaxRows = 100_000
		return b, f
	}
	_, inOne := setup(t, "free")
	inOne.run(t, "sync-1")
	whole := inOne.snapshotRows(t, country)
	if len(whole) != 9 {
		t.Fatalf("rows = %v", whole)
	}
	same := func(t *testing.T, f fixture) {
		t.Helper()
		if rows := f.snapshotRows(t, country); !slices.Equal(rows, whole) || f.store.tables[country].RowCount != int64(len(whole)) {
			t.Fatalf("rows = %v, want %v", rows, whole)
		}
	}
	for _, code := range []string{"pro", "free"} {
		t.Run(code+" out of time", func(t *testing.T) {
			t.Parallel()
			b, f := setup(t, code)
			fl := b.attempt(t, f, "sync-1", "country|"+third, context.DeadlineExceeded)
			if want := "the sync ran out of time reading " + country + " of ad account act_1, " + third + " to " + metaAdsDay(-25) + "; Helix will retry; " +
				"not read yet: " + country + ", ad_insights_placement_daily, ad_actions_daily"; fl.Message != want || fl.Permanent || fl.TablesFailed {
				t.Fatalf("failure = %+v, want %q", fl, want)
			}
			if f.store.tables[country] != nil {
				t.Fatal("part of a table was published")
			}
			b.took()
			f.run(t, "sync-1")
			took := b.took()
			if got := reportsOf(took, "country"); !slices.Equal(got, []string{third + ".." + metaAdsDay(-25), last + ".." + metaAdsDay(0)}) {
				t.Fatalf("reports = %v", got)
			}
			// The table it finished stays kept beside the one it didn't.
			if got := reportsOf(took, "age,gender"); len(got) != 0 {
				t.Fatalf("read again: %v", got)
			}
			same(t, f)
			// What the attempt left goes: the cursor drops it and the sweep has it.
			cursor := string(f.store.connectors["conn-1"].ChangeCursor)
			if strings.Contains(cursor, "full_read") || code == "free" && cursor != "" {
				t.Fatalf("cursor = %s", cursor)
			}
			if len(f.store.replaced) != 1 || f.snapshots.objects[f.store.replaced[0]] == nil {
				t.Fatalf("replaced = %v", f.store.replaced)
			}
			mode := map[string]model.ConnectorSyncMode{"pro": model.ConnectorSyncChanges, "free": model.ConnectorSyncFull}[code]
			if res := f.run(t, "sync-2"); res.Mode != mode || len(res.Changed) != 0 {
				t.Fatalf("mode = %s, changed %v", res.Mode, res.Changed)
			}
		})
	}
	t.Run("twice, and when its worker stops", func(t *testing.T) {
		t.Parallel()
		b, f := setup(t, "pro")
		_ = b.attempt(t, f, "sync-1", "country|"+second, context.DeadlineExceeded)
		_ = b.attempt(t, f, "sync-1", "country|"+third, context.Canceled)
		b.took()
		f.run(t, "sync-1")
		if got := reportsOf(b.took(), "country"); len(got) != 2 || !strings.HasPrefix(got[0], third) {
			t.Fatalf("reports = %v", got)
		}
		same(t, f)
	})
	t.Run("after Meta refuses the next report", func(t *testing.T) {
		t.Parallel()
		b, f := setup(t, "pro")
		_ = b.attempt(t, f, "sync-1", "country|"+second, context.DeadlineExceeded)
		b.fail = "country"
		_, err := f.syncer.Run(context.Background(), newSync("sync-1"))
		_ = failure(t, err)
		b.fail = ""
		b.took()
		f.run(t, "sync-1")
		if got := reportsOf(b.took(), "country"); len(got) != 3 || !strings.HasPrefix(got[0], second) {
			t.Fatalf("reports = %v", got)
		}
		same(t, f)
	})
	// A daily reconcile reads a table in full within a sync of changes.
	t.Run("in a reconcile", func(t *testing.T) {
		t.Parallel()
		b, f := setup(t, "pro")
		f.run(t, "sync-1")
		long := time.Now().Add(-48 * time.Hour)
		f.store.tables[country].ReconciledAt = &long
		b.spend[metaAdsDay(-250)] = "7.5"
		before := string(f.store.connectors["conn-1"].ChangeCursor)
		fl := b.attempt(t, f, "sync-2", "country|"+third, context.DeadlineExceeded)
		if !strings.HasSuffix(fl.Message, "Helix will retry; keep older data: "+country) {
			t.Fatalf("failure = %+v", fl)
		}
		// Out of time again before it reads a table: those the sync read count.
		fl = b.attempt(t, f, "sync-2", "|", context.DeadlineExceeded)
		if _, older, _ := strings.Cut(fl.Message, "; keep older data: "); !strings.Contains(older, country) || strings.Contains(older, "campaigns") {
			t.Fatalf("failure = %+v", fl)
		}
		b.took()
		if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges || !slices.Contains(res.Changed, country) {
			t.Fatalf("mode = %s, changed %v", res.Mode, res.Changed)
		}
		// The rest of the table alone: the change read leaves out one read in full.
		if got := reportsOf(b.took(), "country"); !slices.Equal(got, []string{third + ".." + metaAdsDay(-25), last + ".." + metaAdsDay(0)}) {
			t.Fatalf("reports = %v", got)
		}
		if rows := f.snapshotRows(t, country); len(rows) != 10 {
			t.Fatalf("rows = %v", rows)
		}
		if after := string(f.store.connectors["conn-1"].ChangeCursor); after != before {
			t.Fatalf("cursor = %s, want %s", after, before)
		}
	})
	// Whatever happens to what an attempt left, the retry reads the table whole.
	for name, spoil := range map[string]func(*testing.T, *metaAdsBusiness, *fixture){
		"it was swept": func(_ *testing.T, _ *metaAdsBusiness, f *fixture) {
			delete(f.snapshots.objects, f.store.replaced[len(f.store.replaced)-1])
		},
		"it was cut short": func(_ *testing.T, _ *metaAdsBusiness, f *fixture) {
			key := f.store.replaced[len(f.store.replaced)-1]
			f.snapshots.objects[key] = f.snapshots.objects[key][:len(f.snapshots.objects[key])-12]
		},
		"another sync reads": func(_ *testing.T, _ *metaAdsBusiness, f *fixture) { f.sync = newSync("sync-9") },
	} {
		t.Run("from the start when "+name, func(t *testing.T) {
			t.Parallel()
			b, f := setup(t, "pro")
			_ = b.attempt(t, f, "sync-1", "country|"+third, context.DeadlineExceeded)
			if len(f.store.replaced) != 1 {
				t.Fatalf("replaced = %v", f.store.replaced)
			}
			spoil(t, b, &f)
			b.took()
			f.run(t, f.sync.ID)
			if got := reportsOf(b.took(), "country"); len(got) != 4 {
				t.Fatalf("reports = %v", got)
			}
			same(t, f)
		})
	}
	t.Run("leaves nothing once another worker holds the sync", func(t *testing.T) {
		t.Parallel()
		b, f := setup(t, "pro")
		ctx, stop := ending(context.DeadlineExceeded)
		b.hang = "country|" + third
		b.stop = func() { f.store.leaseOwner = "worker-2"; stop() }
		_, err := f.syncer.Run(ctx, f.sync)
		if fl := failure(t, err); !strings.HasPrefix(fl.Message, "the sync ran out of time reading "+country) {
			t.Fatalf("failure = %+v", fl)
		}
		for key := range f.snapshots.objects {
			if strings.Contains(key, country) {
				t.Fatalf("objects = %v", slices.Sorted(maps.Keys(f.snapshots.objects)))
			}
		}
		if c := f.store.connectors["conn-1"]; strings.Contains(string(c.ChangeCursor), "full_read_part") {
			t.Fatalf("cursor = %s", c.ChangeCursor)
		}
	})
	t.Run("fails as it did when what it read can't be kept", func(t *testing.T) {
		t.Parallel()
		b, f := setup(t, "pro")
		var given time.Duration
		f.syncer.Snapshots = refusingPut{memorySnapshots: f.snapshots, part: country, given: &given}
		fl := b.attempt(t, f, "sync-1", "country|"+third, context.DeadlineExceeded)
		if !strings.HasPrefix(fl.Message, "the sync ran out of time reading "+country) || len(f.store.replaced) != 0 {
			t.Fatalf("failure = %+v", fl)
		}
		// A stopping worker has 30 s, and records the attempt's end within 17 s of them.
		if given <= 0 || given > 13*time.Second {
			t.Fatalf("the upload may take %s", given)
		}
		f.syncer.Snapshots = f.snapshots
		f.run(t, "sync-1")
		same(t, f)
	})
	t.Run("nothing finished, nothing left", func(t *testing.T) {
		t.Parallel()
		b, f := setup(t, "pro")
		_ = b.attempt(t, f, "sync-1", "country|"+first, context.DeadlineExceeded)
		if len(f.store.replaced) != 0 {
			t.Fatalf("replaced = %v", f.store.replaced)
		}
		f.run(t, "sync-1")
		same(t, f)
	})
}

// refusingPut is a store that takes no object of a table, and keeps how long
// it was given to.
type refusingPut struct {
	*memorySnapshots
	part  string
	given *time.Duration
}

func (s refusingPut) Put(ctx context.Context, key string, body io.ReadSeeker) error {
	if strings.Contains(key, s.part) {
		if at, ok := ctx.Deadline(); ok && ctx.Err() == nil {
			*s.given = time.Until(at)
		}
		return errors.New("no")
	}
	return s.memorySnapshots.Put(ctx, key, body)
}

// TestMetaAdsSaysWhatWasLeft: a sync that failed before anything was updated
// says so in a few words, and one of another kind says nothing of it.
func TestMetaAdsSaysWhatWasLeft(t *testing.T) {
	b := &metaAdsBusiness{spend: map[string]string{metaAdsDay(-1): "1.50"}}
	f := metaAdsFixture(t, "pro", fmt.Sprintf(`{"history_start":%q}`, metaAdsDay(-60)), b)
	f.run(t, "sync-1")
	fl := b.attempt(t, f, "sync-2", "|", context.DeadlineExceeded)
	if want := "the sync ran out of time reading ad_insights_daily of ad account act_1, " + metaAdsDay(-30) + " to " + metaAdsDay(0) +
		"; Helix will retry; every table keeps its older data"; fl.Message != want {
		t.Fatalf("message = %q", fl.Message)
	}
	b.denyField, b.denyPath, b.denial = "name", "/act_1/campaigns", `{"error":{"code":190,"message":"Expired token"}}`
	_, err := f.syncer.Run(context.Background(), newSync("sync-3"))
	if fl := failure(t, err); !fl.Permanent || strings.Contains(fl.Message, "older data") {
		t.Fatalf("a failure for good, whose message is the pause's reason = %+v", fl)
	}
}

// TestMetaAdsEmptyDaysGo: the first full read after the empty days were
// stored removes them once, a stored day of conversions alone outlasts a
// report that leaves it out, and a change read removes a day Meta emptied.
func TestMetaAdsEmptyDaysGo(t *testing.T) {
	const daily = "ad_insights_daily"
	empty, bought, spent, recent := metaAdsDay(-50), metaAdsDay(-45), metaAdsDay(-40), metaAdsDay(-3)
	b := &metaAdsBusiness{spend: map[string]string{empty: "0", bought: "0", spent: "4.00", recent: "0"}, actions: map[string]string{empty: "", recent: `{"action_type":"omni_purchase","value":"1"}`},
		none: map[string]bool{empty: true, bought: true, recent: true}}
	f := metaAdsFixture(t, "pro", fmt.Sprintf(`{"history_start":%q}`, metaAdsDay(-60)), b)
	dates := func() []string {
		var out []string
		for _, line := range f.snapshotRows(t, daily) {
			var row struct{ Date string }
			_ = json.Unmarshal([]byte(line), &row)
			out = append(out, row.Date)
		}
		slices.Sort(out)
		return out
	}
	f.run(t, "sync-1")
	if got := dates(); !slices.Equal(got, []string{bought, spent, recent}) {
		t.Fatalf("days = %v", got)
	}
	// As an earlier version stored it.
	f.storeRow(t, daily, `{"account_id":"1","account_month":"1:`+empty[:7]+`","ad_id":"a1","date":"`+empty+`","spend":0,"impressions":0}`)
	delete(b.spend, bought)
	long := time.Now().Add(-48 * time.Hour)
	reconcile := func(sync string) Result {
		f.store.tables[daily].ReconciledAt = &long
		return f.run(t, sync)
	}
	if res := reconcile("sync-2"); !slices.Contains(res.Changed, daily) || !slices.Equal(dates(), []string{bought, spent, recent}) {
		t.Fatalf("changed %v, days %v", res.Changed, dates())
	}
	if last := f.store.batches[daily][len(f.store.batches[daily])-1]; last.Deletes != 1 || last.Inserts != 0 || last.Updates != 0 {
		t.Fatalf("batch = %+v", last)
	}
	if res := reconcile("sync-3"); slices.Contains(res.Changed, daily) {
		t.Fatalf("changed %v", res.Changed)
	}
	b.actions[recent] = ""
	if res := f.run(t, "sync-4"); res.Mode != model.ConnectorSyncChanges || !slices.Equal(dates(), []string{bought, spent}) {
		t.Fatalf("mode %s, days %v", res.Mode, dates())
	}
}

func TestReadModeOfAnUnfinishedRead(t *testing.T) {
	part := connector.KeepFullReadPart(nil, &connector.FullReadPart{SyncID: "sync-1", Table: "t", Key: "k", Note: json.RawMessage(`{}`)})
	cursor := connector.KeepFullReadPart(json.RawMessage(`{"since":"x"}`), connector.FullReadPartOf(part))
	if got := connector.FullReadPartOf(cursor); got == nil || got.SyncID != "sync-1" || got.Table != "t" || got.Key != "k" {
		t.Fatalf("part = %+v", got)
	}
	if got := connector.KeepFullReadPart(cursor, nil); string(got) != `{"since":"x"}` || connector.KeepFullReadPart(part, nil) != nil {
		t.Fatalf("cursor = %s", got)
	}
	f := newFixture(t, "http://unused", "stripe", `{"mode":"test"}`, plan{code: "pro"})
	tables, previous, followed := []connector.Table{{Name: "t"}}, map[string]*model.ConnectorTable{"t": {ContentDigest: []byte("x")}}, map[string]bool{"t": true}
	pro, err := f.syncer.plan(context.Background(), "ws-1", mustKind(t, f, "stripe"))
	if err != nil {
		t.Fatal(err)
	}
	for cursor, want := range map[string]model.ConnectorSyncMode{string(part): model.ConnectorSyncFull, string(cursor): model.ConnectorSyncChanges} {
		if got := f.syncer.readMode(newSync("sync-2"), &model.Connector{ChangeCursor: json.RawMessage(cursor)}, pro, tables, previous, followed, false, false); got != want {
			t.Errorf("%s: mode = %s, want %s", cursor, got, want)
		}
	}
}

func mustKind(t *testing.T, f fixture, name string) connector.Kind {
	t.Helper()
	k, err := f.syncer.Catalog.KindFor(name, json.RawMessage(`{"mode":"test"}`))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// storeRow adds a row to the snapshot of a stored table, as an earlier
// version of its kind wrote it.
func (f fixture) storeRow(t *testing.T, table, row string) {
	t.Helper()
	f.storeRows(table, append(f.snapshotRows(t, table), row))
}

// storeRows replaces the snapshot of a stored table, as an earlier version of
// its kind wrote it.
func (f fixture) storeRows(table string, rows []string) {
	var stored bytes.Buffer
	zw := gzip.NewWriter(&stored)
	_, _ = zw.Write([]byte(strings.Join(rows, "\n") + "\n"))
	_ = zw.Close()
	f.snapshots.objects[f.store.tables[table].S3Key] = stored.Bytes()
	f.store.tables[table].ContentDigest = []byte("another")
}
