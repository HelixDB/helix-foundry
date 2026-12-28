package connector

import (
	"context"
	"fmt"
	"strconv"
)

// Purchase orders came with 2027-01 of the Admin API: only their reads ask it.
const shopifyPurchaseVersion = "2027-01"

var shopifyPurchaseTables = []string{"purchase_orders", "purchase_order_lines"}

// shopifyNoPurchaseOrders is why the purchase tables are unavailable when
// Shopify denies them to an app with their scope.
const shopifyNoPurchaseOrders = "Shopify doesn't give this app the purchase orders: they need the Admin API " +
	shopifyPurchaseVersion + " and an app user who may view purchase orders"

// Shopify charges a point per object a query asks for, and takes at most
// 1,000: an order with its destination and origin is 6 with its lines'
// connection, a line with its item and costs 4.
const (
	shopifyPurchasePage  = 10
	shopifyPurchaseLines = 20
	shopifyPurchaseMore  = 100
)

type shopifyPurchasePageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

// purchaseOrders reads every purchase order, each followed by its lines.
func (c *shopifyClient) purchaseOrders(ctx context.Context, preview bool, each func(shopifyNode) error) error {
	orders := "id " + shopifyTableNamed("purchase_orders").selection(c.granted)
	lines := "{ nodes { id " + shopifyTableNamed("purchase_order_lines").selection(c.granted) +
		" } pageInfo { hasNextPage endCursor } }"
	page, first := shopifyPurchasePage, shopifyPurchaseLines
	if preview {
		page, first = shopifyPreviewRows, shopifyNested
	}
	query := "query PurchaseOrders($after: String) { inventoryPurchaseOrders(first: " + strconv.Itoa(page) +
		", after: $after) { nodes { " + orders + " lineItems(first: " + strconv.Itoa(first) + ") " + lines +
		" } pageInfo { hasNextPage endCursor } } }"
	next := "query PurchaseOrderLines($id: ID!, $after: String) { node(id: $id) { ... on InventoryPurchaseOrder { " +
		"lineItems(first: " + strconv.Itoa(shopifyPurchaseMore) + ", after: $after) " + lines + " } } }"
	var after any
	for {
		var data struct {
			Orders struct {
				Nodes    []shopifyNode           `json:"nodes"`
				PageInfo shopifyPurchasePageInfo `json:"pageInfo"`
			} `json:"inventoryPurchaseOrders"`
		}
		if err := c.graphqlAt(ctx, shopifyPurchaseVersion, query, map[string]any{"after": after}, &data); err != nil {
			return err
		}
		for _, n := range data.Orders.Nodes {
			n["__typename"] = "InventoryPurchaseOrder"
			if err := each(n); err != nil {
				return err
			}
			id := shopifyString(n["id"])
			conn := asNode(n["lineItems"])
			for conn != nil {
				items, _ := conn["nodes"].([]any)
				for _, item := range items {
					line := asNode(item)
					line["__typename"], line["__parentId"] = "InventoryPurchaseOrderLineItem", id
					if err := each(line); err != nil {
						return err
					}
				}
				more, _ := shopifyAt(conn, "pageInfo.hasNextPage").(bool)
				cursor := shopifyString(shopifyAt(conn, "pageInfo.endCursor"))
				if preview || !more || cursor == "" {
					break
				}
				var rest struct {
					Node shopifyNode `json:"node"`
				}
				if err := c.graphqlAt(ctx, shopifyPurchaseVersion, next, map[string]any{"id": id, "after": cursor}, &rest); err != nil {
					return err
				}
				if conn = asNode(rest.Node["lineItems"]); conn == nil {
					return fmt.Errorf("shopify stopped returning the lines of purchase order %s; sync again", id)
				}
			}
		}
		if preview || !data.Orders.PageInfo.HasNextPage || data.Orders.PageInfo.EndCursor == "" {
			return nil
		}
		after = data.Orders.PageInfo.EndCursor
	}
}
