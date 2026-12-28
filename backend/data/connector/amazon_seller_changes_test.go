package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// amazonChanges records a change read's upserts by table and its resets.
type amazonChanges struct {
	*hsDocs
	rows   map[string][]map[string]any
	resets []string
	// deletes are DeleteWhere's calls, "table.column=value", in order.
	deletes []string
}

func newAmazonChanges() *amazonChanges {
	return &amazonChanges{hsDocs: &hsDocs{}, rows: map[string][]map[string]any{}}
}

func (c *amazonChanges) Upsert(table string, row map[string]any) error {
	c.rows[table] = append(c.rows[table], row)
	return nil
}

func (c *amazonChanges) UpsertJSON(table string, _ []byte) error {
	return fmt.Errorf("unexpected encoded upsert to %s", table)
}

func (c *amazonChanges) Delete(table string, _ map[string]any) error {
	return fmt.Errorf("unexpected delete from %s", table)
}

func (c *amazonChanges) DeleteWhere(table, column string, value any) error {
	c.deletes = append(c.deletes, fmt.Sprint(table, ".", column, "=", value))
	return nil
}

func (c *amazonChanges) Reset(table, _ string) { c.resets = append(c.resets, table) }

type amazonGapChanges struct {
	*amazonChanges
	gaps map[string]string
}

func (c *amazonGapChanges) ChangeGap(table string, gap ReadGap) { c.gaps[table] = gap.Reason }
func (c *amazonGapChanges) ChangeRead(string, time.Time)        {}

// amazonTablesNamed are the tables of names, as the syncer hands them.
func amazonTablesNamed(names ...string) []Table {
	tables := make([]Table, len(names))
	for i, name := range names {
		tables[i] = Table{Name: name}
	}
	return tables
}

// amazonCursorOf is a cursor of src's settings with tables' cursors.
func amazonCursorOf(t *testing.T, src Source, tables map[string]amazonTableCursor) amazonCursor {
	t.Helper()
	s, err := amazonSettingsOf(src.Settings)
	if err != nil {
		t.Fatal(err)
	}
	return amazonCursor{V: amazonCursorVersion, Target: s.Region + "|" + s.ClientID, Marketplaces: []string{amazonUK, amazonDE},
		HistoryStart: s.HistoryStart, Tables: tables}
}

func TestAmazonSellerCapture(t *testing.T) {
	k := newAmazonSellerKind("", "", nil)
	for table, want := range map[string]Capture{"marketplaces": CaptureFull, "fba_inventory": CaptureFull, "financial_event_groups": CaptureFull,
		"order_items": CaptureCursor, "transactions": CaptureCursor, "listings": CaptureCursor, "sales_traffic_daily": CaptureCursor, "orders": CaptureFull} {
		if got := k.Capture(Source{}, table); got != want {
			t.Errorf("Capture(%s) = %v, want %v", table, got, want)
		}
	}
}

func TestAmazonSellerChanges(t *testing.T) {
	amazonNoPace(t)
	ctx := context.Background()
	now := time.Now().UTC()
	changes := func(t *testing.T, f *amazonFake, src Source, c amazonCursor, tables ...string) (*amazonChanges, amazonCursor, error) {
		t.Helper()
		w := newAmazonChanges()
		raw, err := f.kind().Changes(ctx, src, amazonTablesNamed(tables...), encodeJSON(c), w)
		var next amazonCursor
		if err == nil {
			if err := json.Unmarshal(raw, &next); err != nil {
				t.Fatal(err)
			}
		}
		return w, next, err
	}

	t.Run("start takes a cursor for every table it is given", func(t *testing.T) {
		f := newAmazonFake(t)
		k := f.kind()
		src := amazonTestSource(k, t, "")
		start, err := k.Start(ctx, src, amazonTablesNamed("order_items", "transactions"))
		if err != nil {
			t.Fatal(err)
		}
		var c amazonCursor
		if err := json.Unmarshal(start.Cursor, &c); err != nil || len(c.Tables) != 2 || c.Target != "eu|"+amazonTestClientID ||
			!slices.Equal(c.Marketplaces, []string{amazonUK, amazonDE}) || c.Tables["order_items"].At.After(now) {
			t.Fatalf("cursor = %+v, %v", c, err)
		}
		if _, err := k.Start(ctx, Source{Settings: src.Settings, Secret: "{}"}, nil); err == nil {
			t.Fatal("started without a credential")
		}
	})
	t.Run("a full read gap drops only its own coverage", func(t *testing.T) {
		f := newAmazonFake(t)
		k := f.kind()
		src := amazonTestSource(k, t, "")
		old := amazonTableCursor{At: now, Read: now}
		cursor := amazonCursorOf(t, src, map[string]amazonTableCursor{"order_items": old, "transactions": old})
		raw, err := k.WithoutFullReadCoverage(encodeJSON(cursor), []string{"order_items"})
		if err != nil {
			t.Fatal(err)
		}
		var next amazonCursor
		if err := json.Unmarshal(raw, &next); err != nil || len(next.Tables) != 1 ||
			!next.Tables["transactions"].At.Equal(now) {
			t.Fatalf("next = %+v, %v", next, err)
		}
	})
	t.Run("a partly read table keeps its earlier bounds under the same settings", func(t *testing.T) {
		f := newAmazonFake(t)
		k := f.kind()
		src := amazonTestSource(k, t, "")
		was := now.Add(-time.Hour)
		at := func(when time.Time) map[string]amazonTableCursor {
			return map[string]amazonTableCursor{"order_items": {At: when, Read: when}, "transactions": {At: when, Read: when}}
		}
		for _, same := range []bool{true, false} {
			prior, want := amazonCursorOf(t, src, at(was)), was
			if !same {
				prior.HistoryStart, want = "2001-01-01", now
			}
			raw, err := k.WithPriorBounds(encodeJSON(amazonCursorOf(t, src, at(now))), encodeJSON(prior), []string{"order_items"})
			var next amazonCursor
			if err != nil || json.Unmarshal(raw, &next) != nil ||
				!next.Tables["order_items"].At.Equal(want) || !next.Tables["transactions"].At.Equal(now) {
				t.Fatalf("same=%t: next = %+v, %v", same, next, err)
			}
		}
	})
	t.Run("a cursor of other settings, or none at all, has expired", func(t *testing.T) {
		f := newAmazonFake(t)
		src := amazonTestSource(f.kind(), t, "")
		for name, mutate := range map[string]func(*amazonCursor){
			"another app":          func(c *amazonCursor) { c.Target = "eu|other" },
			"other marketplaces":   func(c *amazonCursor) { c.Marketplaces = []string{amazonDE} },
			"another history":      func(c *amazonCursor) { c.HistoryStart = "2020-01-01" },
			"an older cursor form": func(c *amazonCursor) { c.V = 0 },
		} {
			c := amazonCursorOf(t, src, nil)
			mutate(&c)
			if _, _, err := changes(t, f, src, c); !errors.Is(err, ErrCursorExpired) {
				t.Errorf("%s: err = %v", name, err)
			}
		}
		if _, err := f.kind().Changes(ctx, src, nil, json.RawMessage(`[`), newAmazonChanges()); !errors.Is(err, ErrCursorExpired) {
			t.Errorf("malformed: err = %v", err)
		}
	})
	t.Run("tables read in full, or without a cursor yet, are reset", func(t *testing.T) {
		f := newAmazonFake(t)
		src := amazonTestSource(f.kind(), t, "")
		w, next, err := changes(t, f, src, amazonCursorOf(t, src, map[string]amazonTableCursor{}), "marketplaces", "order_items")
		if err != nil || !slices.Equal(w.resets, []string{"marketplaces", "order_items"}) || len(next.Tables) != 1 || next.Tables["order_items"].Read.IsZero() {
			t.Fatalf("resets = %v, next = %+v, %v", w.resets, next, err)
		}
	})
	t.Run("an unread order window does not advance its cursor", func(t *testing.T) {
		for _, fatal := range []bool{false, true} {
			f := newAmazonFake(t)
			f.status[amazonOrdersByUpdate] = "CANCELLED"
			if fatal {
				f.fatalFirst = amazonOrdersByUpdate
			}
			src := amazonTestSource(f.kind(), t, "")
			was := now.AddDate(0, 0, -2)
			w, next, err := changes(t, f, src, amazonCursorOf(t, src, map[string]amazonTableCursor{
				"order_items": {At: was, Read: was},
			}), "order_items")
			if err == nil || len(next.Tables) != 0 || len(w.deletes) != 0 || len(w.rows) != 0 {
				t.Fatalf("fatal=%v: cursor %+v, writes %+v, err %v", fatal, next, w, err)
			}
		}
	})
	t.Run("a repeated empty order window does not block transactions", func(t *testing.T) {
		for _, second := range []string{"cancelled", "cancelled after fatal", "limited"} {
			f := newAmazonFake(t)
			f.status[amazonOrdersByUpdate] = "CANCELLED"
			switch second {
			case "cancelled after fatal":
				f.fatalFirst = amazonOrdersByUpdate
			case "limited":
				f.limitSecond = amazonOrdersByUpdate
			}
			src := amazonTestSource(f.kind(), t, "")
			was := now.Add(-time.Hour)
			old := amazonTableCursor{At: was, Read: was}
			cursor := amazonCursorOf(t, src, map[string]amazonTableCursor{"order_items": old, "transactions": old})
			w := &amazonGapChanges{newAmazonChanges(), map[string]string{}}
			raw, err := f.kind().Changes(ctx, src, amazonTablesNamed("order_items", "transactions"), encodeJSON(cursor), w)
			var next amazonCursor
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &next); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(w.gaps["order_items"], amazonOrdersByUpdate+" CANCELLED") ||
				!next.Tables["order_items"].At.Equal(was) || !next.Tables["transactions"].At.After(was) ||
				len(w.rows["transactions"]) == 0 {
				t.Fatalf("%s: gaps = %v; cursor = %+v; rows = %v", second, w.gaps, next.Tables, w.rows)
			}
		}
	})
	t.Run("a rolling report keeps its first due floor through cancelled syncs", func(t *testing.T) {
		f := newAmazonFake(t)
		k := f.kind()
		src := amazonTestSource(k, t, "")
		table := "merchant_returns"
		cfg, _ := amazonTableOf(table)
		was := now.Truncate(time.Second).Add(-cfg.every)
		old := amazonTableCursor{At: was, Read: was}
		raw := encodeJSON(amazonCursorOf(t, src, map[string]amazonTableCursor{table: old}))
		want := now.Truncate(time.Second).AddDate(0, 0, -cfg.recentDays)
		for day := range 3 {
			f.status[amazonMerchantReturns] = "CANCELLED"
			if day == 2 {
				f.status[amazonMerchantReturns] = "DONE"
			}
			f.reports = map[string]*amazonFakeReport{}
			w := &amazonGapChanges{newAmazonChanges(), map[string]string{}}
			at := now.AddDate(0, 0, day)
			var err error
			raw, err = k.changesAt(ctx, src, amazonTablesNamed(table), raw, w, at)
			if err != nil {
				t.Fatal(err)
			}
			if len(f.reports) == 0 {
				t.Fatal("no report requested")
			}
			for _, rep := range f.reports {
				if !rep.start.Equal(want) {
					t.Fatalf("day %d start = %v, want %v", day, rep.start, want)
				}
			}
			var next amazonCursor
			if err := json.Unmarshal(raw, &next); err != nil {
				t.Fatal(err)
			}
			// The table's own interval spaces its tries: a period that is
			// always cancelled isn't asked for at every sync.
			if !next.Tables[table].Read.Equal(at) || next.Tables[table].Unread.IsZero() != (day == 2) || (w.gaps[table] != "") != (day < 2) {
				t.Fatalf("day %d cursor = %+v, gaps = %v", day, next.Tables, w.gaps)
			}
		}
	})
	t.Run("order items: the orders updated since the cursor, bought after the history start", func(t *testing.T) {
		f := newAmazonFake(t)
		src := amazonTestSource(f.kind(), t, `,"history_start":"`+now.AddDate(-1, 0, 0).Format(time.DateOnly)+`"`)
		f.orders = append(f.orders, amazonOrder{"303-8", "SKU-8", "Amazon.de", "Bonn", now.AddDate(0, 0, -500), now.AddDate(0, 0, -1)})
		was := now.AddDate(0, 0, -2)
		w, next, err := changes(t, f, src, amazonCursorOf(t, src, map[string]amazonTableCursor{"order_items": {At: was, Read: was}}), "order_items")
		if err != nil || len(w.resets) != 0 {
			t.Fatalf("resets = %v, %v", w.resets, err)
		}
		if got := amazonColumnOf(w.rows["order_items"], "amazon_order_id"); !slices.Equal(got, []string{"303-1"}) {
			t.Fatalf("orders = %v", got)
		}
		if !slices.Equal(w.deletes, []string{"order_items.amazon_order_id=303-1"}) {
			t.Fatalf("deletes = %v; an updated order's stored lines go first", w.deletes)
		}
		if _, ok := w.rows["order_items"][0]["ship_city"]; ok {
			t.Fatal("a change read keeps the city")
		}
		var rep *amazonFakeReport
		for _, r := range f.reports {
			rep = r
		}
		if len(f.reports) != 1 || rep.typ != amazonOrdersByUpdate || !rep.start.Equal(was.Add(-amazonOrderLag).Truncate(time.Second)) {
			t.Fatalf("reports = %+v", f.reports)
		}
		if at := next.Tables["order_items"].At; at.Before(now.Add(-ChangeOverlap-time.Minute)) || !next.Tables["order_items"].Read.Equal(was) {
			t.Fatalf("next = %+v", next.Tables["order_items"])
		}
		w, _, err = changes(t, f, src, amazonCursorOf(t, src, map[string]amazonTableCursor{"order_items": {At: now.AddDate(0, 0, -31)}}), "order_items")
		if err != nil || !slices.Equal(w.resets, []string{"order_items"}) || len(f.reports) != 1 {
			t.Fatalf("a month behind: resets = %v, %v", w.resets, err)
		}
	})
	t.Run("transactions: the last two days between, the last 30 every four hours", func(t *testing.T) {
		f := newAmazonFake(t)
		src := amazonTestSource(f.kind(), t, "")
		at := now.Add(-time.Hour)
		w, next, err := changes(t, f, src, amazonCursorOf(t, src, map[string]amazonTableCursor{"transactions": {At: at, Read: now.Add(-time.Hour)}}), "transactions")
		if err != nil || len(amazonColumnOf(w.rows["transactions"], "transaction_id")) != 2 || !next.Tables["transactions"].Read.Equal(now.Add(-time.Hour)) {
			t.Fatalf("rows = %v, next = %+v, %v", amazonColumnOf(w.rows["transactions"], "transaction_id"), next.Tables, err)
		}
		w, next, err = changes(t, f, src, amazonCursorOf(t, src, map[string]amazonTableCursor{"transactions": {At: at, Read: now.Add(-5 * time.Hour)}}), "transactions")
		if got := amazonColumnOf(w.rows["transactions"], "transaction_id"); err != nil || !slices.Equal(got, []string{"tx-1", "tx-1", "tx-2", "tx-2"}) ||
			next.Tables["transactions"].Read.Before(now) {
			t.Fatalf("rows = %v, next = %+v, %v", got, next.Tables, err)
		}
	})
	t.Run("returns and sales: nothing between their four-hourly reads", func(t *testing.T) {
		f := newAmazonFake(t)
		src := amazonTestSource(f.kind(), t, "")
		recent := amazonTableCursor{At: now.Add(-time.Hour), Read: now.Add(-time.Hour)}
		w, _, err := changes(t, f, src, amazonCursorOf(t, src, map[string]amazonTableCursor{"fba_returns": recent, "sales_traffic_daily": recent}),
			"fba_returns", "sales_traffic_daily")
		if err != nil || len(w.rows) != 0 || len(f.reports)+len(f.queries) != 0 {
			t.Fatalf("rows = %v, %v", w.rows, err)
		}
		due := amazonTableCursor{At: now.Add(-time.Hour), Read: now.Add(-5 * time.Hour)}
		w, next, err := changes(t, f, src, amazonCursorOf(t, src, map[string]amazonTableCursor{"fba_returns": due, "merchant_returns": due, "sales_traffic_daily": due}),
			"fba_returns", "merchant_returns", "sales_traffic_daily")
		if err != nil || len(w.rows["fba_returns"]) != 1 || len(w.rows["merchant_returns"]) != 1 || len(w.rows["sales_traffic_daily"]) != 2 ||
			next.Tables["fba_returns"].Read.Before(now) {
			t.Fatalf("rows = %v, %v", w.rows, err)
		}
		sixty := now.AddDate(0, 0, -60).Format(time.DateOnly)
		if !strings.Contains(f.queries[0], `startDate:"`+sixty+`"`) {
			t.Fatalf("query = %s, want 60 days from %s", f.queries[0], sixty)
		}
	})
	t.Run("settlements: the reports Amazon made since, each once", func(t *testing.T) {
		f := newAmazonFake(t)
		src := amazonTestSource(f.kind(), t, "")
		c := amazonCursorOf(t, src, map[string]amazonTableCursor{"settlement_lines": {At: now.AddDate(0, 0, -4)}})
		c.Settlements = map[string]time.Time{"rs-forgotten": now.AddDate(0, 0, -101)}
		w, next, err := changes(t, f, src, c, "settlement_lines")
		if err != nil || len(w.rows["settlement_lines"]) != 3 || len(next.Settlements) != 2 {
			t.Fatalf("rows = %v, settlements = %v, %v", w.rows, next.Settlements, err)
		}
		next.Tables["settlement_lines"] = amazonTableCursor{At: now.AddDate(0, 0, -4)}
		if w, _, err := changes(t, f, src, next, "settlement_lines"); err != nil || len(w.rows) != 0 {
			t.Fatalf("read again: %v, %v", w.rows, err)
		}
	})
	t.Run("listings and the catalog are read in full when due", func(t *testing.T) {
		f := newAmazonFake(t)
		src := amazonTestSource(f.kind(), t, "")
		w, next, err := changes(t, f, src, amazonCursorOf(t, src, map[string]amazonTableCursor{
			"listings": {Read: now.Add(-5 * time.Hour)}, "catalog_items": {Read: now.Add(-5 * time.Hour)}}), "listings", "catalog_items")
		if err != nil || !slices.Equal(w.resets, []string{"listings"}) || next.Tables["listings"].Read.Before(now) ||
			!next.Tables["catalog_items"].Read.Equal(now.Add(-5*time.Hour)) {
			t.Fatalf("resets = %v, next = %+v, %v", w.resets, next.Tables, err)
		}
	})
	t.Run("a refused read fails the change read", func(t *testing.T) {
		f := newAmazonFake(t)
		src := amazonTestSource(f.kind(), t, "")
		f.failing["listTransactions"] = maxRetries + 1
		if _, _, err := changes(t, f, src, amazonCursorOf(t, src, map[string]amazonTableCursor{"transactions": {At: now}}), "transactions"); err == nil {
			t.Fatal("no error")
		}
	})
}
