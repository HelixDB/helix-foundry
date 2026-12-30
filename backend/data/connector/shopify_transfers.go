package connector

import (
	"context"
	"errors"
	"slices"
	"time"
)

const (
	shopifyShipmentLines     = "inventory_shipment_lines"
	shopifyVariantComponents = "product_variant_components"
)

var shopifyTransferTables = []string{"inventory_transfers", "inventory_transfer_lines", shopifyShipmentLines}

// shopifyTransferItem is the inventory item of a transfer's or shipment's line.
var shopifyTransferItem = shopifyColumn{name: "inventory_item_id", typ: "string", path: "inventoryItem.id",
	scope: "read_inventory read_products"}

// apartAccess adds to why what Shopify says of each read made apart
// (shopifyOp.apart) whose tables the app has the scopes for: it asks for one
// node with everything the read selects. A probe that fails for these tables' sake alone (oneTables) makes them unavailable.
func (c *shopifyClient) apartAccess(ctx context.Context, why map[string]string) error {
	for _, op := range shopifyOps {
		if !op.apart || why[op.tables()[0]] != "" {
			continue
		}
		err := c.graphql(ctx, op.query("", 1, c.granted), nil, nil)
		if err == nil {
			continue
		}
		reason, alone := oneTables(ctx, err)
		if !alone || shopifyRefusesAll(err) {
			return err
		}
		for _, t := range op.tables() {
			why[t] = reason
		}
	}
	return nil
}

// shopifyRefusesAll says err is the endpoint refusing every read, not one
// table's: an HTTP status (a refusal without a cause) or the rate limit.
func shopifyRefusesAll(err error) bool {
	var (
		refusal *RefusedError
		limit   *RateLimitError
	)
	return errors.As(err, &limit) || errors.As(err, &refusal) && refusal.Err == nil
}

// readApart makes the reads made apart whose tables are asked for, each in
// at most half the time left and the last in nine tenths of it, the rest to
// publish. One that fails, fails its own tables alone.
func (c *shopifyClient) readApart(ctx context.Context, asked map[string]bool, rows map[string]RowWriter,
	write func(table string, row map[string]any) error) error {
	var ops []shopifyOp
	for _, op := range shopifyOps {
		if op.apart && slices.ContainsFunc(op.tables(), func(t string) bool { return asked[t] }) {
			ops = append(ops, op)
		}
	}
	for i, op := range ops {
		tables := slices.DeleteFunc(op.tables(), func(t string) bool { return !asked[t] })
		share := 0.5
		if i == len(ops)-1 {
			share = 0.9
		}
		var unwritten error // Foundry's own, not Shopify's
		late, err := c.readWithin(ctx, share, op, func(table string, row map[string]any) error {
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

// readWithin reads op in full in at most share of the time left; late says
// it ran out of that share while the sync's own time still runs.
func (c *shopifyClient) readWithin(ctx context.Context, share float64, op shopifyOp, write func(string, map[string]any) error) (late bool, err error) {
	spare, cancel := ctx, func() {}
	if end, ok := ctx.Deadline(); ok {
		spare, cancel = context.WithTimeout(ctx, time.Duration(share*float64(time.Until(end))))
	}
	defer cancel()
	_, err = c.read(spare, []shopifyRead{{op: op}}, false, write, nil)
	return err != nil && ctx.Err() == nil && (spare.Err() != nil || errors.Is(err, errOutOfTime)), err
}
