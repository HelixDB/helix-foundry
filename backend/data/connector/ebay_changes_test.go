package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"
)

// ebayChanges records a change read's writes in order.
type ebayChanges struct {
	noDocuments
	ops    []string
	resets []string
}

func (c *ebayChanges) Upsert(table string, row map[string]any) error {
	c.ops = append(c.ops, fmt.Sprintf("upsert %s %v", table, row[ebayKeyOf(table)]))
	return nil
}

func (c *ebayChanges) UpsertJSON(table string, _ []byte) error {
	return fmt.Errorf("unexpected encoded upsert to %s", table)
}

func (c *ebayChanges) Delete(table string, key map[string]any) error {
	return fmt.Errorf("unexpected delete from %s of %v", table, key)
}

func (c *ebayChanges) DeleteWhere(table, column string, value any) error {
	c.ops = append(c.ops, fmt.Sprintf("delete %s where %s = %v", table, column, value))
	return nil
}

func (c *ebayChanges) Reset(table, _ string) { c.resets = append(c.resets, table) }

func ebayTablesNamed(names ...string) []Table {
	tables := make([]Table, 0, len(names))
	for _, name := range names {
		tables = append(tables, Table{Name: name})
	}
	return tables
}

func ebayCursorJSON(t *testing.T, user string, at time.Time, names ...string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(ebayCursorFor(user, ebayTablesNamed(names...), at))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestEbayCapture(t *testing.T) {
	k := ebayTestKind(t, "http://ebay.invalid")
	for _, table := range []string{"orders", "order_line_items", "shipping_fulfillments", "shipping_fulfillment_line_items", "transactions", "transaction_fees", "payouts"} {
		if k.Capture(Source{}, table) != CaptureCursor {
			t.Errorf("%s isn't followed", table)
		}
	}
	for _, table := range []string{"payment_disputes", "returns", "feedback", "seller_funds", "feedback_rating_summary"} {
		if k.Capture(Source{}, table) != CaptureFull {
			t.Errorf("%s is followed", table)
		}
	}
}

// The lists that take many calls wait between two syncs that read changes;
// what a change read follows, and what takes a few calls, never does.
func TestEbayFullReadEvery(t *testing.T) {
	k := ebayTestKind(t, "http://ebay.invalid")
	spaced := []string{"returns", "return_line_items", "cancellations", "cancellation_line_items", "inquiries", "inquiry_line_items", "feedback"}
	for _, et := range ebayTables {
		want := time.Duration(0)
		switch {
		case slices.Contains(spaced, et.name):
			want = 6 * time.Hour
		case slices.Contains(ebayFollowedLate, et.name):
			want = time.Nanosecond
		}
		if got := k.FullReadEvery(et.name); got != want {
			t.Errorf("%s is read in full every %s, want %s", et.name, got, want)
		}
	}
}

func TestEbayChanges(t *testing.T) {
	f := newEbayFake(t)
	ebayEverything(f)
	k := ebayTestKind(t, f.serve())
	src := ebaySource(t, k, "2015-01-01", "")
	ctx := context.Background()

	start, err := k.Start(ctx, src, ebayTablesNamed("orders", "payouts"))
	if err != nil {
		t.Fatal(err)
	}
	var c ebayCursor
	if err := json.Unmarshal(start.Cursor, &c); err != nil || c.User != "u-77" || time.Since(c.Tables["orders"]) < ebayOverlap ||
		!slices.Equal(slices.Sorted(maps.Keys(c.Tables)), []string{"orders", "payouts", "shipping_fulfillment_line_items", "shipping_fulfillments", "transaction_fees", "transactions"}) {
		t.Fatalf("Start = %s, %v", start.Cursor, err)
	}

	t.Run("orders changed since the cursor, with their children replaced", func(t *testing.T) {
		names := []string{"orders", "order_line_items", "shipping_fulfillments", "shipping_fulfillment_line_items"}
		w := &ebayChanges{}
		next, err := k.Changes(ctx, src, ebayTablesNamed(names...), ebayCursorJSON(t, "u-77", time.Now().AddDate(0, 0, -2), names...), w)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"delete order_line_items where order_id = O1",
			"delete shipping_fulfillments where order_id = O1",
			"delete shipping_fulfillment_line_items where order_id = O1",
			"upsert orders O1",
			"upsert order_line_items O1-1",
			"upsert shipping_fulfillments O1",
			"upsert shipping_fulfillment_line_items O1",
		}
		if !slices.Equal(w.ops, want) || len(w.resets) != 0 {
			t.Fatalf("ops = %q, resets %v", w.ops, w.resets)
		}
		var nc ebayCursor
		if json.Unmarshal(next, &nc) != nil || nc.User != "u-77" || time.Since(nc.Tables["orders"]) > time.Hour {
			t.Fatalf("next = %s", next)
		}
	})

	t.Run("line items alone still drop the ones an order lost", func(t *testing.T) {
		w := &ebayChanges{}
		if _, err := k.Changes(ctx, src, ebayTablesNamed("order_line_items"), ebayCursorJSON(t, "u-77", time.Now().AddDate(0, 0, -2), "order_line_items"), w); err != nil {
			t.Fatal(err)
		}
		if want := []string{"delete order_line_items where order_id = O1", "upsert order_line_items O1-1"}; !slices.Equal(w.ops, want) {
			t.Fatalf("ops = %q", w.ops)
		}
	})

	t.Run("Finances' recent weeks are read again", func(t *testing.T) {
		w := &ebayChanges{}
		names := []string{"transactions", "transaction_fees", "payouts"}
		if _, err := k.Changes(ctx, src, ebayTablesNamed(names...), ebayCursorJSON(t, "u-77", time.Now().Add(-time.Hour), names...), w); err != nil {
			t.Fatal(err)
		}
		var upserts []string
		for _, op := range w.ops {
			if op[:6] == "upsert" {
				upserts = append(upserts, op)
			}
		}
		slices.Sort(upserts)
		want := []string{"upsert payouts P1", "upsert transaction_fees T1:REFUND", "upsert transaction_fees T1:REFUND",
			"upsert transaction_fees T1:SALE", "upsert transaction_fees T1:SALE", "upsert transactions T1:REFUND", "upsert transactions T1:SALE"}
		if !slices.Equal(upserts, want) || !slices.Contains(w.ops, "delete transaction_fees where transaction_key = T1:SALE") {
			t.Fatalf("ops = %q", w.ops)
		}
	})

	t.Run("an order from before the history start stays out", func(t *testing.T) {
		w := &ebayChanges{}
		src := ebaySource(t, k, time.Now().UTC().AddDate(0, 0, -2).Format(time.DateOnly), "") // O1 was made 3 days ago, and changed since
		if _, err := k.Changes(ctx, src, ebayTablesNamed("orders"), ebayCursorJSON(t, "u-77", time.Now().AddDate(0, 0, -2), "orders"), w); err != nil {
			t.Fatal(err)
		}
		if len(w.ops) != 0 {
			t.Fatalf("ops = %q", w.ops)
		}
	})

	t.Run("a table without a cursor is reset", func(t *testing.T) {
		w := &ebayChanges{}
		if _, err := k.Changes(ctx, src, ebayTablesNamed("orders", "payouts"), ebayCursorJSON(t, "u-77", time.Now(), "payouts"), w); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(w.resets, []string{"orders"}) {
			t.Fatalf("resets = %v", w.resets)
		}
	})

	t.Run("another seller's cursor expires", func(t *testing.T) {
		for _, cursor := range []json.RawMessage{ebayCursorJSON(t, "u-other", time.Now(), "orders"), json.RawMessage(`{}`), json.RawMessage(`nope`)} {
			_, err := k.Changes(ctx, src, ebayTablesNamed("orders"), cursor, &ebayChanges{})
			if !errors.Is(err, ErrCursorExpired) {
				t.Fatalf("Changes(%s) = %v", cursor, err)
			}
		}
	})
}
