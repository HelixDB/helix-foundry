package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// sevdeskChanges records a change read's writes in order.
type sevdeskChanges struct {
	noDocuments
	ops    []string
	resets []string
}

func (c *sevdeskChanges) Upsert(table string, row map[string]any) error {
	c.ops = append(c.ops, fmt.Sprintf("upsert %s %v", table, row["id"]))
	return nil
}

func (c *sevdeskChanges) UpsertJSON(table string, _ []byte) error {
	return fmt.Errorf("unexpected encoded upsert to %s", table)
}

func (c *sevdeskChanges) Delete(table string, key map[string]any) error {
	return fmt.Errorf("unexpected delete from %s of %v", table, key)
}

func (c *sevdeskChanges) DeleteWhere(table, column string, value any) error {
	c.ops = append(c.ops, fmt.Sprintf("delete %s where %s = %v", table, column, value))
	return nil
}

func (c *sevdeskChanges) Reset(table, _ string) { c.resets = append(c.resets, table) }

func sevdeskTablesNamed(names ...string) []Table {
	tables := make([]Table, 0, len(names))
	for _, name := range names {
		tables = append(tables, Table{Name: name})
	}
	return tables
}

func sevdeskCursorJSON(t *testing.T, client string, at time.Time, names ...string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(sevdeskCursorFor(client, sevdeskTablesNamed(names...), at))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSevdeskCapture(t *testing.T) {
	k := &sevdeskKind{}
	for _, t2 := range sevdeskTables {
		want := CaptureFull
		switch t2.name {
		case "contacts", "invoices", "invoice_positions", "credit_notes", "credit_note_positions", "orders", "order_positions",
			"vouchers", "voucher_positions":
			want = CaptureCursor
		}
		if got := k.Capture(Source{}, t2.name); got != want {
			t.Errorf("Capture(%s) = %s, want %s", t2.name, got, want)
		}
	}
	// Positions chosen without their documents are read in full: following
	// them would ask the documents' list.
	alone := Source{Settings: json.RawMessage(`{"tables":["voucher_positions","invoices","invoice_positions"]}`)}
	for table, want := range map[string]Capture{"voucher_positions": CaptureFull, "invoices": CaptureCursor, "invoice_positions": CaptureCursor} {
		if got := k.Capture(alone, table); got != want {
			t.Errorf("Capture(%s) of a choice = %s, want %s", table, got, want)
		}
	}
}

func TestSevdeskChanges(t *testing.T) {
	ctx := context.Background()
	src := Source{Secret: sevdeskTestToken}
	long, since := int64(1_700_000_000), time.Now().Add(-time.Hour)
	// account holds two invoices, one changed since, with two positions each,
	// a contact and a credit note (with its position) changed since and an
	// order that wasn't.
	account := func(t *testing.T) *sevdeskAccount {
		a := newSevdeskAccount(t)
		a.put("/Contact", sevdeskDoc("Contact", 5, long, time.Now().Unix(), nil))
		a.put("/Invoice", sevdeskDoc("Invoice", 101, long, long, nil),
			sevdeskDoc("Invoice", 102, long, time.Now().Unix(), map[string]any{"status": "1000"}))
		for i, parent := range []string{"101", "101", "102", "102"} {
			a.put("/InvoicePos", sevdeskDoc("InvoicePos", 201+i, long, long, map[string]any{"invoice": sevdeskRef(parent, "Invoice")}))
		}
		a.put("/CreditNote", sevdeskDoc("CreditNote", 501, long, time.Now().Unix(), nil))
		a.put("/CreditNotePos", sevdeskDoc("CreditNotePos", 601, long, long, map[string]any{"creditNote": sevdeskRef("501", "CreditNote")}))
		a.put("/Order", sevdeskDoc("Order", 301, long, long, nil))
		a.put("/OrderPos", sevdeskDoc("OrderPos", 401, long, long, map[string]any{"order": sevdeskRef("301", "Order")}))
		return a
	}
	followed := []string{"contacts", "invoices", "invoice_positions", "credit_notes", "credit_note_positions", "orders", "order_positions"}

	t.Run("Start takes the cursor in the account's client before the read", func(t *testing.T) {
		a := account(t)
		start, err := sevdeskTestKind(t, a.serve()).Start(ctx, src, sevdeskTablesNamed(followed...))
		if err != nil {
			t.Fatal(err)
		}
		var c sevdeskCursor
		if err := json.Unmarshal(start.Cursor, &c); err != nil || c.Client != "77" || len(c.Tables) != len(followed) {
			t.Fatalf("cursor = %s, %v", start.Cursor, err)
		}
		if at := c.Tables["invoices"]; time.Since(at) < sevdeskOverlap || time.Since(at) > sevdeskOverlap+time.Minute {
			t.Fatalf("cursor at %s", at)
		}
	})
	t.Run("writes changed documents and their positions in place of the old", func(t *testing.T) {
		a := account(t)
		k := sevdeskTestKind(t, a.serve())
		w := &sevdeskChanges{}
		next, err := k.Changes(ctx, src, sevdeskTablesNamed(followed...), sevdeskCursorJSON(t, "77", since, followed...), w)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"upsert contacts 5",
			"upsert invoices 102",
			"delete invoice_positions where invoice_id = 102",
			"upsert invoice_positions 204", "upsert invoice_positions 203",
			"upsert credit_notes 501",
			"delete credit_note_positions where credit_note_id = 501",
			"upsert credit_note_positions 601",
		}
		if !slices.Equal(w.ops, want) || len(w.resets) != 0 {
			t.Fatalf("ops = %q, resets = %v", w.ops, w.resets)
		}
		for _, call := range a.calls {
			q, _ := url.ParseQuery(strings.SplitN(call, "?", 2)[1])
			if strings.HasPrefix(call, "/Invoice?") && q.Get("updateAfter") != fmt.Sprint(since.Unix()) {
				t.Fatalf("asked %s", call)
			}
			if strings.HasPrefix(call, "/InvoicePos?") && (q.Get("invoice[id]") != "102" || q.Get("invoice[objectName]") != "Invoice") {
				t.Fatalf("asked %s", call)
			}
			if strings.HasPrefix(call, "/CreditNotePos?") && (q.Get("creditNote[id]") != "501" || q.Get("creditNote[objectName]") != "CreditNote") {
				t.Fatalf("asked %s", call)
			}
		}
		var c sevdeskCursor
		if err := json.Unmarshal(next, &c); err != nil || c.Client != "77" || !c.Tables["orders"].After(since) {
			t.Fatalf("next = %s", next)
		}
	})
	t.Run("positions followed alone read their documents' changes without writing them", func(t *testing.T) {
		a := account(t)
		w := &sevdeskChanges{}
		cursor := sevdeskCursorJSON(t, "77", since, "invoice_positions")
		if _, err := sevdeskTestKind(t, a.serve()).Changes(ctx, src, sevdeskTablesNamed("invoices", "invoice_positions"), cursor, w); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(w.resets, []string{"invoices"}) || !slices.Equal(w.ops, []string{
			"delete invoice_positions where invoice_id = 102", "upsert invoice_positions 204", "upsert invoice_positions 203",
		}) {
			t.Fatalf("ops = %q, resets = %v", w.ops, w.resets)
		}
	})
	t.Run("too many changes reset what they touch", func(t *testing.T) {
		for name, test := range map[string]struct {
			changed, positions int
			ops, resets        []string
		}{
			"documents": {changed: 0, positions: 2_000, resets: []string{"invoices", "invoice_positions"}},
			"positions": {changed: 100_000, positions: 0, ops: []string{"upsert invoices 102"}, resets: []string{"invoice_positions"}},
		} {
			changed, positions := sevdeskChangedCap, sevdeskPositionsCap
			sevdeskChangedCap, sevdeskPositionsCap = test.changed, test.positions
			a := account(t)
			w := &sevdeskChanges{}
			cursor := sevdeskCursorJSON(t, "77", since, "invoices", "invoice_positions")
			_, err := sevdeskTestKind(t, a.serve()).Changes(ctx, src, sevdeskTablesNamed("invoices", "invoice_positions"), cursor, w)
			sevdeskChangedCap, sevdeskPositionsCap = changed, positions
			if err != nil || !slices.Equal(w.ops, test.ops) || !slices.Equal(w.resets, test.resets) {
				t.Fatalf("%s: ops = %q, resets = %v, %v", name, w.ops, w.resets, err)
			}
			if name == "documents" && a.requests("/InvoicePos") != 0 {
				t.Fatalf("%s: read positions", name)
			}
		}
	})
	t.Run("a table new to the cursor is reset", func(t *testing.T) {
		a := account(t)
		w := &sevdeskChanges{}
		cursor := sevdeskCursorJSON(t, "77", since, "invoices", "invoice_positions")
		if _, err := sevdeskTestKind(t, a.serve()).Changes(ctx, src, sevdeskTablesNamed("invoices", "invoice_positions", "orders"), cursor, w); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(w.resets, []string{"orders"}) || a.requests("/OrderPos") != 0 {
			t.Fatalf("resets = %v", w.resets)
		}
	})
	t.Run("a cursor of another account, an empty one or an unreadable one expires", func(t *testing.T) {
		a := account(t)
		k := sevdeskTestKind(t, a.serve())
		for _, cursor := range []json.RawMessage{
			sevdeskCursorJSON(t, "78", since, followed...),
			sevdeskCursorJSON(t, "", since, followed...),
			json.RawMessage(`not json`),
		} {
			if _, err := k.Changes(ctx, src, sevdeskTablesNamed(followed...), cursor, &sevdeskChanges{}); !errors.Is(err, ErrCursorExpired) {
				t.Fatalf("%s: %v", cursor, err)
			}
		}
	})
	t.Run("an account holding no row takes an empty client, which the next read expires", func(t *testing.T) {
		a := newSevdeskAccount(t)
		for _, path := range []string{"/Contact", "/Invoice", "/Voucher", "/CheckAccount", "/Part", "/Tag"} {
			a.put(path)
		}
		k := sevdeskTestKind(t, a.serve())
		start, err := k.Start(ctx, src, sevdeskTablesNamed("contacts"))
		if err != nil || !strings.Contains(string(start.Cursor), `"client":""`) {
			t.Fatalf("cursor = %s, %v", start.Cursor, err)
		}
		if _, err := k.Changes(ctx, src, sevdeskTablesNamed("contacts"), start.Cursor, &sevdeskChanges{}); !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a choice takes the client from its own lists", func(t *testing.T) {
		vouchers := func(t *testing.T) *sevdeskAccount {
			a := newSevdeskAccount(t)
			a.put("/Voucher", sevdeskDoc("Voucher", 1, long, long, nil))
			a.put("/VoucherPos", sevdeskDoc("VoucherPos", 11, long, long, map[string]any{"voucher": sevdeskRef("1", "Voucher")}))
			return a
		}
		for _, test := range []struct {
			settings string
			asked    string
		}{
			{`{"tables":["vouchers","voucher_positions"]}`, "/Voucher"},
			// Positions alone read their own list.
			{`{"tables":["voucher_positions"]}`, "/VoucherPos"},
			// A list the last test found unreadable is passed over.
			{`{"tables":["vouchers","voucher_positions"],"unreadable":{"vouchers":"no"}}`, "/VoucherPos"},
		} {
			a := vouchers(t)
			k := sevdeskTestKind(t, a.serve())
			src := Source{Secret: sevdeskTestToken, Settings: json.RawMessage(test.settings)}
			start, err := k.Start(ctx, src, sevdeskTablesNamed("vouchers", "voucher_positions"))
			if err != nil || !strings.Contains(string(start.Cursor), `"client":"77"`) {
				t.Fatalf("%s: cursor = %s, %v", test.settings, start.Cursor, err)
			}
			// The client comes from one row of the first list that holds one.
			if len(a.calls) != 1 || !strings.HasPrefix(a.calls[0], test.asked+"?") {
				t.Fatalf("%s: Start asked %v", test.settings, a.calls)
			}
			if _, err := k.Changes(ctx, src, sevdeskTablesNamed("vouchers", "voucher_positions"), start.Cursor, &sevdeskChanges{}); err != nil {
				t.Fatalf("%s: %v", test.settings, err)
			}
			for _, call := range a.calls {
				path := strings.SplitN(call, "?", 2)[0]
				if !slices.Contains([]string{"/Voucher", "/VoucherPos"}, path) {
					t.Fatalf("%s: asked %s", test.settings, call)
				}
			}
		}
		// Booking accounts alone hold no client: nothing is asked.
		a := vouchers(t)
		start, err := sevdeskTestKind(t, a.serve()).Start(ctx, Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"tables":["accounts"]}`)}, nil)
		if err != nil || !strings.Contains(string(start.Cursor), `"client":""`) || len(a.calls) != 0 {
			t.Fatalf("cursor = %s, %v, calls = %v", start.Cursor, err, a.calls)
		}
		// Settings that can't be read fail.
		if _, err := sevdeskTestKind(t, a.serve()).Start(ctx, Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"other":1}`)}, nil); err == nil {
			t.Fatal("Start took settings it can't read")
		}
		if _, err := sevdeskTestKind(t, a.serve()).Changes(ctx, Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"other":1}`)}, nil,
			sevdeskCursorJSON(t, "77", since), &sevdeskChanges{}); err == nil {
			t.Fatal("Changes took settings it can't read")
		}
	})
	t.Run("every table passes over a list the last test found unreadable", func(t *testing.T) {
		a := newSevdeskAccount(t)
		a.put("/Invoice", sevdeskDoc("Invoice", 101, long, long, nil))
		src := Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"unreadable":{"contacts":"no"}}`)}
		start, err := sevdeskTestKind(t, a.serve()).Start(ctx, src, nil)
		if err != nil || !strings.Contains(string(start.Cursor), `"client":"77"`) || a.requests("/Contact") != 0 {
			t.Fatalf("cursor = %s, %v, calls = %v", start.Cursor, err, a.calls)
		}
	})
	t.Run("a row naming no client fails", func(t *testing.T) {
		a := newSevdeskAccount(t)
		a.put("/Contact", map[string]any{"id": "1", "create": sevdeskAt(long), "update": sevdeskAt(long)})
		if _, err := sevdeskTestKind(t, a.serve()).Start(ctx, src, nil); err == nil || !strings.Contains(err.Error(), "names no client") {
			t.Fatalf("err = %v", err)
		}
	})
}
