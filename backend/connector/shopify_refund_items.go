package connector

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

const shopifyRefundLineFields = "{ nodes { id lineItem { id } quantity restockType restocked location { id } subtotalSet { shopMoney { amount currencyCode } } totalTaxSet { shopMoney { amount currencyCode } } } pageInfo { hasNextPage endCursor } }"

type shopifyRefundRef struct{ id, order string }

func shopifyRefundRefOf(row map[string]any) shopifyRefundRef {
	return shopifyRefundRef{shopifyString(row["id"]), shopifyString(row["order_id"])}
}

type shopifyRefundLinePage struct {
	ID    string `json:"id"`
	Lines *struct {
		Nodes    []shopifyNode `json:"nodes"`
		PageInfo *struct {
			HasNext *bool  `json:"hasNextPage"`
			End     string `json:"endCursor"`
		} `json:"pageInfo"`
	} `json:"refundLineItems"`
}

// refundItems writes the refunds' line items, ten refunds a request and
// shopifyLinesAtOnce requests at once, in at most half the time left. What
// goes wrong is this table's alone.
func (c *shopifyClient) refundItems(ctx context.Context, refs []shopifyRefundRef, write func(string, map[string]any) error) error {
	spare, cancel := ctx, func() {}
	if end, ok := ctx.Deadline(); ok {
		spare, cancel = context.WithTimeout(ctx, time.Until(end)/2)
	}
	defer cancel()
	var mu sync.Mutex // a table's writer takes one row at a time
	g, reading := errgroup.WithContext(spare)
	g.SetLimit(shopifyLinesAtOnce)
	for batch := range slices.Chunk(refs, 10) {
		g.Go(func() error {
			return c.refundItemBatch(reading, batch, func(table string, row map[string]any) error {
				mu.Lock()
				defer mu.Unlock()
				return write(table, row)
			})
		})
	}
	err := g.Wait()
	switch {
	case err == nil:
		return nil
	case ctx.Err() == nil && (spare.Err() != nil || errors.Is(err, errOutOfTime)):
		return &TableLimitError{Passing: true, Message: "table " + shopifyRefundRestockItems + " can't be synced: Shopify's refund lines took longer than a sync may spend on them"}
	}
	return tableAlone(ctx, shopifyRefundRestockItems, err)
}

func (c *shopifyClient) refundItemBatch(ctx context.Context, batch []shopifyRefundRef, write func(string, map[string]any) error) error {
	const batchQuery = "query RefundLines($ids: [ID!]!) { nodes(ids: $ids) { ... on Refund { id refundLineItems(first: 10) " + shopifyRefundLineFields + " } } }"
	const nextQuery = "query RefundLinePage($id: ID!, $after: String!) { node(id: $id) { ... on Refund { id refundLineItems(first: 50, after: $after) " + shopifyRefundLineFields + " } } }"
	ids := make([]string, len(batch))
	for i, ref := range batch {
		if ref.id == "" || ref.order == "" {
			return refused(nil, "Shopify returned a refund without its id or order; Helix will retry")
		}
		ids[i] = ref.id
	}
	var data struct {
		Nodes []*shopifyRefundLinePage
	}
	if err := c.linesQuery(ctx, batchQuery, map[string]any{"ids": ids}, &data); err != nil {
		return err
	}
	if len(data.Nodes) != len(batch) {
		return refused(nil, "Shopify answered %d of %d refunds; Helix will retry", len(data.Nodes), len(batch))
	}
	table := shopifyTableNamed(shopifyRefundRestockItems)
	for i, page := range data.Nodes {
		if page == nil {
			continue // deleted since its order was read
		}
		ref := batch[i]
		cursors := map[string]bool{}
		for {
			if page == nil || page.ID != ref.id || page.Lines == nil || page.Lines.Nodes == nil ||
				page.Lines.PageInfo == nil || page.Lines.PageInfo.HasNext == nil {
				return refused(nil, "Shopify returned an incomplete refund line page; Helix will retry")
			}
			for _, n := range page.Lines.Nodes {
				if shopifyString(n["id"]) == "" {
					return refused(nil, "Shopify returned a refund line without an id; Helix will retry")
				}
				n["__parentId"], n["__orderId"] = ref.id, ref.order
				if err := write(table.name, table.row(n)); err != nil {
					return err
				}
			}
			if !*page.Lines.PageInfo.HasNext {
				break
			}
			cursor := page.Lines.PageInfo.End
			if cursor == "" || cursors[cursor] {
				return refused(nil, "Shopify returned a missing or repeated refund line cursor; Helix will retry")
			}
			cursors[cursor] = true
			var next struct{ Node *shopifyRefundLinePage }
			if err := c.linesQuery(ctx, nextQuery, map[string]any{"id": ref.id, "after": cursor}, &next); err != nil {
				return err
			}
			page = next.Node
		}
	}
	return nil
}
