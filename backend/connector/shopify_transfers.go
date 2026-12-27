package connector

import (
	"context"
	"errors"
	"slices"
	"time"
)

const shopifyShipmentLines = "inventory_shipment_lines"

var shopifyTransferTables = []string{"inventory_transfers", "inventory_transfer_lines", shopifyShipmentLines}

// shopifyTransferItem is the inventory item of a transfer's or shipment's line.
var shopifyTransferItem = shopifyColumn{name: "inventory_item_id", typ: "string", path: "inventoryItem.id",
	scope: "read_inventory read_products"}

// apartAccess adds to why what Shopify says of each read made apart
// (shopifyOp.apart) whose tables the app has the scopes for: it asks for one
// node with everything the read selects. An outage passes, and comes back.
func (c *shopifyClient) apartAccess(ctx context.Context, why map[string]string) error {
	for _, op := range shopifyOps {
		if !op.apart || why[op.tables()[0]] != "" {
			continue
		}
		err := c.graphql(ctx, op.query("", 1, c.granted), nil, nil)
		if err == nil {
			continue
		}
		if qe := (*shopifyQueryError)(nil); !errors.As(err, &qe) {
			return err
		}
		reason, alone := oneTables(ctx, err)
		if !alone {
			return err
		}
		for _, t := range op.tables() {
			why[t] = reason
		}
	}
	return nil
}

// readApart makes the reads made apart whose tables are asked for, each in
// at most half the time left. One that fails, fails its own tables alone.
func (c *shopifyClient) readApart(ctx context.Context, asked map[string]bool, rows map[string]RowWriter,
	write func(table string, row map[string]any) error) error {
	for _, op := range shopifyOps {
		tables := slices.DeleteFunc(op.tables(), func(t string) bool { return !asked[t] })
		if !op.apart || len(tables) == 0 {
			continue
		}
		var unwritten error // Foundry's own, not Shopify's
		late, err := c.readInHalf(ctx, op, func(table string, row map[string]any) error {
			unwritten = write(table, row)
			return unwritten
		})
		if unwritten != nil {
			return unwritten
		}
		for _, t := range tables {
			err := tableAlone(ctx, t, err)
			if late {
				err = &TableLimitError{Passing: true, Message: "table " + t + " can't be synced: Shopify's bulk read of it took longer than a sync may spend on it"}
			}
			var alone *TableLimitError
			if w, ok := rows[t].(TableFailer); ok && errors.As(err, &alone) {
				err = w.FailTable(alone)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// readInHalf reads op in full in at most half the time left; late says it
// ran out of that half while the sync's own time still runs.
func (c *shopifyClient) readInHalf(ctx context.Context, op shopifyOp, write func(string, map[string]any) error) (late bool, err error) {
	spare, cancel := ctx, func() {}
	if end, ok := ctx.Deadline(); ok {
		spare, cancel = context.WithTimeout(ctx, time.Until(end)/2)
	}
	defer cancel()
	_, err = c.read(spare, []shopifyRead{{op: op}}, false, write, nil)
	return err != nil && ctx.Err() == nil && (spare.Err() != nil || errors.Is(err, errOutOfTime)), err
}
