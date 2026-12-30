package connector

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestShopifyTransfers(t *testing.T) {
	s := shopifyFullStore(t)
	k, src := shopifyTestKind(t, s), shopifySource(s)
	got, err := shopifySync(t, k, src, shopifyTransferTables...)
	if err != nil {
		t.Fatal(err)
	}
	for table, wants := range map[string]map[string]any{
		"inventory_transfers": {"id": "gid://shopify/InventoryTransfer/901", "status": "IN_PROGRESS", "quantity": 10,
			"origin_location_id": nil, "origin_name": "Depot", "destination_location_id": "gid://shopify/Location/5"},
		"inventory_transfer_lines": {"transfer_id": "gid://shopify/InventoryTransfer/901",
			"inventory_item_id": "gid://shopify/InventoryItem/201", "quantity": 10, "shipped_quantity": 10},
		shopifyShipmentLines: {"transfer_id": "gid://shopify/InventoryTransfer/901", "shipment_id": "gid://shopify/InventoryShipment/921",
			"shipment_status": "PARTIALLY_RECEIVED", "shipped_at": "2026-12-02T00:00:00Z", "arrives_at": "2026-12-03T00:00:00Z",
			"received_at": "2026-12-04T00:00:00Z", "inventory_item_id": "gid://shopify/InventoryItem/201", "quantity": 10,
			"accepted_quantity": 4, "rejected_quantity": 1, "canceled_quantity": 0, "unreceived_quantity": 5},
	} {
		if len(got[table]) != 1 {
			t.Fatalf("%s = %v, want one row", table, got[table])
		}
		for column, want := range wants {
			if row := got[table][0]; fmt.Sprint(row[column]) != fmt.Sprint(want) {
				t.Errorf("%s.%s = %v, want %v", table, column, row[column], want)
			}
		}
	}
	// The received total would pass for accepted stock, and a note may name a person.
	for _, column := range []string{"received_quantity", "note"} {
		if _, there := got["inventory_transfers"][0][column]; there {
			t.Errorf("inventory_transfers has a column %s", column)
		}
	}
	// The whole selection: a field left out of it would be null in every row,
	// which the fake's rows don't show.
	const head, tail = "{ inventoryTransfers { edges { node { __typename id ", " } } } }"
	asked := map[string]string{
		"inventory_transfers": head + "createdAt dateCreated destination { location { id } name } name " +
			"origin { location { id } name } referenceName status tags totalQuantity " +
			"lineItems { edges { node { __typename id createdAt inventoryItem { id } pickedForShipmentQuantity " +
			"processableQuantity shippableQuantity shippedQuantity title totalQuantity } } }" + tail,
		shopifyShipmentLines: head + "shipments { edges { node { __typename id " +
			"name status dateShipped dateReceived tracking { arrivesAt } " +
			"lineItems { edges { node { __typename id acceptedQuantity canceledQuantity createdAt inventoryItem { id } " +
			"quantity rejectedQuantity unreceivedQuantity } } } } } }" + tail,
	}
	for _, op := range s.started {
		if op.query != asked[op.name] {
			t.Errorf("%s asks\n%s\nwant\n%s", op.name, op.query, asked[op.name])
		}
	}
	for _, op := range s.started {
		if strings.Contains(op.query, "note") {
			t.Errorf("%s asks for a note: %s", op.name, op.query)
		}
	}
	again, err := shopifySync(t, k, src, shopifyTransferTables...)
	if err != nil || fmt.Sprint(again) != fmt.Sprint(got) {
		t.Errorf("a second sync = %v, %v, want %v", again, err, got)
	}
	s.bulk["inventory_transfers"], s.bulk[shopifyShipmentLines] = "", ""
	none, err := shopifySync(t, k, src, shopifyTransferTables...)
	if err != nil || len(none["inventory_transfers"])+len(none["inventory_transfer_lines"])+len(none[shopifyShipmentLines]) != 0 {
		t.Errorf("a store without transfers = %v, %v", none, err)
	}
}

func TestShopifyTransfersUnavailable(t *testing.T) {
	without := func(scope string) func(*shopifyStore) {
		return func(s *shopifyStore) {
			s.scopes = slices.DeleteFunc(slices.Clone(shopifyAllScopes), func(have string) bool { return have == scope })
		}
	}
	denied := func(read string) func(*shopifyStore) { return func(s *shopifyStore) { s.deniedTransfers = read } }
	for name, c := range map[string]struct {
		set    func(*shopifyStore)
		want   []string
		reason string
	}{
		"no transfers scope":               {without("read_inventory_transfers"), shopifyTransferTables, shopifyLacks("read_inventory_transfers")},
		"no shipments scope":               {without("read_inventory_shipments"), shopifyTransferTables[2:], shopifyLacks("read_inventory_shipments")},
		"Shopify denies transfers":         {denied("inventory_transfers"), shopifyTransferTables[:2], ""},
		"Shopify denies shipments":         {denied(shopifyShipmentLines), shopifyTransferTables[2:], ""},
		"no readable answer for shipments": {func(s *shopifyStore) { s.brokenTransfers = shopifyShipmentLines }, shopifyTransferTables[2:], ""},
		"every scope, nothing denied":      {func(*shopifyStore) {}, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := shopifyFullStore(t)
			c.set(s)
			d, err := shopifyTestKind(t, s).Discover(t.Context(), shopifySource(s))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, u := range d.Unavailable {
				if slices.Contains(shopifyTransferTables, u.Name) {
					got = append(got, u.Name)
					if u.Reason == "" || c.reason != "" && u.Reason != c.reason {
						t.Errorf("%s is unavailable for %q, want %q", u.Name, u.Reason, c.reason)
					}
				}
			}
			if !slices.Equal(got, c.want) || !slices.Contains(tableNames(d), "orders") {
				t.Fatalf("unavailable = %v, want %v; tables = %v", got, c.want, tableNames(d))
			}
		})
	}
	t.Run("without read_locations the snapshots stay", func(t *testing.T) {
		q := shopifyTableNamed("inventory_transfers").selection(func(scope string) bool { return scope != "read_locations" })
		if strings.Contains(q, "location {") || !strings.Contains(q, "origin { name }") {
			t.Fatalf("selection = %s", q)
		}
	})
}

// Shopify shows a line's item to an app that may read inventory or products:
// one that may do neither still gets every row, without its item.
func TestShopifyTransferItemsScope(t *testing.T) {
	for _, c := range []struct {
		lacks []string
		item  bool
	}{{[]string{"read_inventory"}, true}, {[]string{"write_products"}, true}, {[]string{"read_inventory", "write_products"}, false}} {
		s := shopifyFullStore(t)
		s.scopes = slices.DeleteFunc(slices.Clone(shopifyAllScopes), func(have string) bool { return slices.Contains(c.lacks, have) })
		got, err := shopifySync(t, shopifyTestKind(t, s), shopifySource(s), shopifyTransferTables...)
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range shopifyTransferTables {
			if len(got[table]) != 1 {
				t.Errorf("without %v: %s = %v, want one row", c.lacks, table, got[table])
			}
		}
		if len(s.started) != 2 {
			t.Fatalf("bulk reads = %v", s.started)
		}
		for _, op := range s.started {
			if strings.Contains(op.query, "inventoryItem {") != c.item {
				t.Errorf("without %v, want the item asked for %v: %s", c.lacks, c.item, op.query)
			}
		}
	}
}

// A read of transfers that fails, or takes too long, fails its own tables:
// the orders and the other read's tables are written.
func TestShopifyTransfersProbeRefusedForAll(t *testing.T) {
	for _, status := range []int{402, 403, 404, 423, 429} {
		s := shopifyFullStore(t)
		s.transferStatus = map[string]int{shopifyShipmentLines: status}
		src := shopifySource(s)
		src.ForSync = true
		d, err := shopifyTestKind(t, s).Discover(t.Context(), src)
		var refusal *RefusedError
		var limit *RateLimitError
		if !errors.As(err, &refusal) || errors.As(err, &limit) != (status == 429) {
			t.Errorf("HTTP %d on the last probe: %v, %v, want the refusal", status, d.Unavailable, err)
		}
	}
}

func TestShopifyTransfersFailAlone(t *testing.T) {
	sync := func(t *testing.T, ctx context.Context, s *shopifyStore) (map[string]*failingSink, error) {
		names := append([]string{"orders"}, shopifyTransferTables...)
		var tables []Table
		sinks, rows := map[string]*failingSink{}, map[string]RowWriter{}
		for _, name := range names {
			tables = append(tables, shopifyTableNamed(name).table())
			sinks[name] = &failingSink{}
			rows[name] = sinks[name]
		}
		_, err := shopifyTestKind(t, s).SyncPass(ctx, shopifySource(s), tables, rows, noDocuments{})
		return sinks, err
	}
	check := func(t *testing.T, sinks map[string]*failingSink, err error, failed ...string) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for name, sink := range sinks {
			if (sink.why != nil) != slices.Contains(failed, name) {
				t.Errorf("%s failed with %v, want failed %v", name, sink.why, failed)
			}
			if sink.why == nil && len(sink.rows) == 0 {
				t.Errorf("%s has no rows", name)
			}
		}
	}
	t.Run("transfers", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.ends["inventory_transfers"] = []string{"FAILED:ACCESS_DENIED"}
		sinks, err := sync(t, t.Context(), s)
		check(t, sinks, err, shopifyTransferTables[:2]...)
	})
	t.Run("lines missing from the file", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.objects["inventory_transfers"], s.objects[shopifyShipmentLines] = 3, 4
		sinks, err := sync(t, t.Context(), s)
		check(t, sinks, err, shopifyTransferTables...)
		if why := sinks[shopifyShipmentLines].why; why == nil || !strings.Contains(why.Message, "holds 3 of its 4") {
			t.Fatalf("why = %v", why)
		}
	})
	t.Run("an outage", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.ends[shopifyShipmentLines] = slices.Repeat([]string{"502"}, 50)
		sinks, err := sync(t, t.Context(), s)
		check(t, sinks, err, shopifyShipmentLines)
		if why := sinks[shopifyShipmentLines].why; why == nil || !why.Passing {
			t.Fatalf("why = %v, want one that passes", why)
		}
	})
	// A line under anything but its own kind of parent would be a row without
	// its transfer, or with another object as one.
	for name, c := range map[string]struct{ read, from, to string }{
		"a shipment line without its shipment": {shopifyShipmentLines, "InventoryShipment/921", "InventoryShipment/922"},
		"a shipment line under a transfer":     {shopifyShipmentLines, "InventoryShipment/921", "InventoryTransfer/901"},
		"a shipment line without a parent":     {shopifyShipmentLines, "InventoryShipment/921", ""},
		"a transfer line without its transfer": {"inventory_transfers", "InventoryTransfer/901", "InventoryTransfer/999"},
		"a transfer line under a line":         {"inventory_transfers", "InventoryTransfer/901", "InventoryTransferLineItem/911"},
		"a transfer line without a parent":     {"inventory_transfers", "InventoryTransfer/901", ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := shopifyFullStore(t)
			from, to := `"__parentId":"gid://shopify/`+c.from+`"`, `"__parentId":""`
			if c.to != "" {
				to = `"__parentId":"gid://shopify/` + c.to + `"`
			}
			// The last one: a shipment names its transfer the same way.
			at := strings.LastIndex(s.bulk[c.read], from)
			s.bulk[c.read] = s.bulk[c.read][:at] + to + s.bulk[c.read][at+len(from):]
			sinks, err := sync(t, t.Context(), s)
			failed := shopifyTransferTables[:2]
			if c.read == shopifyShipmentLines {
				failed = shopifyTransferTables[2:]
			}
			check(t, sinks, err, failed...)
		})
	}
	t.Run("too slow", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.ends[shopifyShipmentLines] = []string{"RUNNING"}
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		sinks, err := sync(t, ctx, s)
		check(t, sinks, err, shopifyShipmentLines)
		if why := sinks[shopifyShipmentLines].why; why == nil || !why.Passing || !strings.Contains(why.Message, "took longer") {
			t.Fatalf("why = %v", why)
		}
	})
	t.Run("the last read may use more than half the time left", func(t *testing.T) {
		s := shopifyFullStore(t)
		k := shopifyTestKind(t, s)
		shopifyPollFast = 1300 * time.Millisecond // two waits: over half of 4s, under nine tenths
		sink := &failingSink{}
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		_, err := k.SyncPass(ctx, shopifySource(s), []Table{shopifyTableNamed(shopifyShipmentLines).table()},
			map[string]RowWriter{shopifyShipmentLines: sink}, noDocuments{})
		check(t, map[string]*failingSink{shopifyShipmentLines: sink}, err)
	})
	t.Run("the sales report is read before the reads made apart", func(t *testing.T) {
		s := shopifyFullStore(t)
		s.scopes = append(slices.Clone(shopifyAllScopes), "read_reports")
		sinks := map[string]RowWriter{shopifySessions: &failingSink{}, shopifyShipmentLines: &failingSink{}}
		_, err := shopifyTestKind(t, s).SyncPass(t.Context(), shopifySource(s), []Table{shopifySessionsTable(),
			shopifyTableNamed(shopifyShipmentLines).table()}, sinks, noDocuments{})
		if err != nil {
			t.Fatal(err)
		}
		at := func(part string) int {
			return slices.IndexFunc(s.queries, func(q string) bool { return strings.Contains(q, part) })
		}
		if report, apart := at("shopifyqlQuery"), at("bulkOperationRunQuery"); report < 0 || apart < report {
			t.Errorf("report asked at %d, the read made apart at %d: the report would get what that read leaves", report, apart)
		}
	})
	t.Run("a row Foundry can't store is no failure of Shopify's", func(t *testing.T) {
		s, full := shopifyFullStore(t), errors.New("the store is full")
		c, err := shopifyTestKind(t, s).client(shopifySource(s))
		if err != nil {
			t.Fatal(err)
		}
		c.scopes = shopifyAllScopes
		err = c.readApart(t.Context(), map[string]bool{"inventory_transfers": true},
			map[string]RowWriter{"inventory_transfers": &failingSink{}}, func(string, map[string]any) error { return full })
		if err != full {
			t.Fatalf("err = %v, want %v", err, full)
		}
	})
}
