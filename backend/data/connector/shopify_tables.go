package connector

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
)

// shopifyNode is one object of Shopify's answer, decoded with numbers as
// json.Number: a bulk file's line, or a paged answer's node.
type shopifyNode = map[string]any

// shopifyAt is the value at a dot path of n: nil when a step is missing or null.
func shopifyAt(n shopifyNode, path string) any {
	var v any = n
	for step := range strings.SplitSeq(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[step]
	}
	return v
}

// shopifyString is a value as a string, "" for none.
func shopifyString(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	}
	return ""
}

// shopifyNumber is a count Shopify gives as a number or an UnsignedInt64
// string, 0 for none.
func shopifyNumber(v any) int64 {
	n, err := json.Number(shopifyString(v)).Int64()
	if err != nil {
		return 0
	}
	return n
}

// shopifyLegacy is a global id's number, the id the admin's URLs and the
// REST API name: gid://shopify/Order/123 is 123.
func shopifyLegacy(gid any) any {
	s, _, _ := strings.Cut(shopifyString(gid), "?")
	i := strings.LastIndexByte(s, '/')
	if i < 0 || i == len(s)-1 {
		return nil
	}
	return s[i+1:]
}

// shopifyColumn is one column of a table: its name and type ("string",
// "number", "boolean", or "" for JSON), and where a node holds it. path is
// a dot path into the node, which the query selects as it is, unless sel
// says what to select instead ("-" for nothing, as for a value the node's
// parent or id gives); get, when set, makes the value from the node.
type shopifyColumn struct {
	name, typ, path, sel string
	get                  func(n shopifyNode) any
	// scope is an access scope the column needs besides its table's: the
	// query leaves it out, and it is null, when the app lacks it. Of several,
	// separated by spaces, any one will do.
	scope string
}

// The column helpers: str, num, boolean and raw (JSON) read their path;
// money reads a MoneyBag's amount in the shop's currency.
func shopifyStr(name, path string) shopifyColumn {
	return shopifyColumn{name: name, typ: "string", path: path}
}
func shopifyNum(name, path string) shopifyColumn {
	return shopifyColumn{name: name, typ: "number", path: path}
}
func shopifyBool(name, path string) shopifyColumn {
	return shopifyColumn{name: name, typ: "boolean", path: path}
}
func shopifyRaw(name, path string) shopifyColumn { return shopifyColumn{name: name, path: path} }
func shopifyMoney(name, set string) shopifyColumn {
	return shopifyColumn{name: name, typ: "string", path: set + ".shopMoney.amount"}
}

// shopifyID is a node's global id; shopifyLegacyID its number;
// shopifyParent its parent's id in a bulk file (__parentId), which the
// paged reads set the same way.
var (
	shopifyID       = shopifyColumn{name: "id", typ: "string", path: "id", sel: "-"}
	shopifyLegacyID = shopifyColumn{name: "legacy_id", typ: "string", sel: "-",
		get: func(n shopifyNode) any { return shopifyLegacy(n["id"]) }}
)

func shopifyParent(name string) shopifyColumn {
	return shopifyColumn{name: name, typ: "string", path: "__parentId", sel: "-"}
}

// shopifyAgreement is a column of a sale's agreement, which the read of
// adjustments puts beside the sale as "agreement" (shopifyRouter.adjust).
func shopifyAgreement(name, path string) shopifyColumn {
	return shopifyColumn{name: name, typ: "string", path: "agreement." + path, sel: "-"}
}

// shopifyTaxTotal sums a node's tax lines in the shop's currency, keeping
// the most decimals any of them has; null with none.
func shopifyTaxTotal(name string) shopifyColumn {
	return shopifyColumn{name: name, typ: "string", sel: "taxLines { title rate priceSet { shopMoney { amount } } }",
		get: func(n shopifyNode) any {
			lines, _ := n["taxLines"].([]any)
			sum, places, found := new(big.Rat), 0, false
			for _, l := range lines {
				amount := shopifyString(shopifyAt(l.(map[string]any), "priceSet.shopMoney.amount"))
				r, ok := new(big.Rat).SetString(amount)
				if !ok {
					continue
				}
				if i := strings.IndexByte(amount, '.'); i >= 0 {
					places = max(places, len(amount)-i-1)
				}
				sum.Add(sum, r)
				found = true
			}
			if !found {
				return nil
			}
			return sum.FloatString(places)
		}}
}

// shopifyTaxLines are a node's tax lines as JSON: title, rate and amount.
var shopifyTaxLines = shopifyColumn{name: "tax_lines", sel: "-", get: func(n shopifyNode) any {
	lines, _ := n["taxLines"].([]any)
	out := []any{}
	for _, l := range lines {
		m, _ := l.(map[string]any)
		out = append(out, map[string]any{"title": m["title"], "rate": m["rate"], "amount": shopifyAt(m, "priceSet.shopMoney.amount")})
	}
	return out
}}

// shopifyDiscountAllocations are a line's discounts as JSON: each amount,
// and the discount's type and its code or title.
var shopifyDiscountAllocations = shopifyColumn{name: "discount_allocations",
	sel: "discountAllocations { allocatedAmountSet { shopMoney { amount } } discountApplication { __typename " +
		"... on DiscountCodeApplication { code } ... on ManualDiscountApplication { title } " +
		"... on ScriptDiscountApplication { title } ... on AutomaticDiscountApplication { title } } }",
	get: func(n shopifyNode) any {
		allocations, _ := n["discountAllocations"].([]any)
		out := []any{}
		for _, a := range allocations {
			m, _ := a.(map[string]any)
			out = append(out, map[string]any{"amount": shopifyAt(m, "allocatedAmountSet.shopMoney.amount"),
				"type": shopifyAt(m, "discountApplication.__typename"), "code": shopifyAt(m, "discountApplication.code"),
				"title": shopifyAt(m, "discountApplication.title")})
		}
		return out
	}}

// shopifyQuantity is an inventory level's quantity of one name.
func shopifyQuantity(name string) shopifyColumn {
	return shopifyColumn{name: name, typ: "number", sel: "-", get: func(n shopifyNode) any {
		quantities, _ := n["quantities"].([]any)
		for _, q := range quantities {
			if m, _ := q.(map[string]any); m["name"] == name {
				return m["quantity"]
			}
		}
		return nil
	}}
}

// shopifyQuantities selects the inventory levels' quantities.
const shopifyQuantities = `quantities(names: ["available", "on_hand", "committed", "incoming", "reserved"]) { name quantity }`

// shopifyDiscountFields select a discount's fields on each of its types:
// every type has a title, status and dates; code discounts count their
// uses and codes; the app's types have no summary.
var shopifyDiscountFields = func() string {
	var b strings.Builder
	b.WriteString("discount { __typename")
	for _, t := range []struct {
		name      string
		code, app bool
	}{{"DiscountCodeBasic", true, false}, {"DiscountCodeBxgy", true, false}, {"DiscountCodeFreeShipping", true, false},
		{"DiscountCodeApp", true, true}, {"DiscountAutomaticBasic", false, false}, {"DiscountAutomaticBxgy", false, false},
		{"DiscountAutomaticFreeShipping", false, false}, {"DiscountAutomaticApp", false, true}} {
		fmt.Fprintf(&b, " ... on %s { title status startsAt endsAt", t.name)
		if t.code {
			b.WriteString(" asyncUsageCount appliesOncePerCustomer codesCount { count }")
		}
		if !t.app {
			b.WriteString(" summary")
		}
		b.WriteString(" }")
	}
	b.WriteString(" }")
	return b.String()
}()

// shopifyTable is one table: its columns, keyed by id unless key names
// others, its foreign keys, its Version column, and the scopes the app needs
// to read it.
type shopifyTable struct {
	name    string
	columns []shopifyColumn
	fks     []ForeignKey
	version string
	// list is the field of its parent's node that holds its rows inline
	// (an order's transactions), "" for a table of nodes of its own;
	// parent is then the column its parent's id goes in.
	list, parent string
	// key are the columns a row is told by when it isn't id: a row that lacks
	// one, or repeats another's, is refused (shopifyRouter.emit).
	key []string
}

// table is the Table Discover lists: every column, every row holding it.
func (t shopifyTable) table() Table {
	table := Table{Name: t.name, PrimaryKey: []string{"id"}, ForeignKeys: slices.Clone(t.fks), Version: t.version, Dense: true}
	if t.key != nil {
		table.PrimaryKey = slices.Clone(t.key)
	}
	for _, c := range t.columns {
		table.Columns = append(table.Columns, Column{Name: c.name, Type: c.typ, Nullable: !slices.Contains(table.PrimaryKey, c.name)})
	}
	return table
}

// row is the table's row of n.
func (t shopifyTable) row(n shopifyNode) map[string]any {
	row := make(map[string]any, len(t.columns))
	for _, c := range t.columns {
		var v any
		if c.get != nil {
			v = c.get(n)
		} else {
			v = shopifyAt(n, c.path)
		}
		if s, ok := v.(string); ok && c.typ == "number" {
			if _, err := json.Number(s).Float64(); err == nil {
				v = json.Number(s)
			}
		}
		row[c.name] = v
	}
	return row
}

// selection is what a query selects of the table's nodes, with granted
// saying which of its columns' extra scopes the app has.
func (t shopifyTable) selection(granted func(scope string) bool) string {
	tree := shopifyTree{}
	var extra []string
	for _, c := range t.columns {
		switch {
		case c.scope != "" && !slices.ContainsFunc(strings.Fields(c.scope), granted):
		case c.sel == "-":
		case c.sel != "":
			extra = append(extra, c.sel)
		case c.path != "":
			tree.add(c.path)
		}
	}
	return strings.Join(append([]string{tree.String()}, extra...), " ")
}

// shopifyTree is a selection of fields, each with the fields it selects
// of its value; it renders in a fixed order, so a query's text is the
// same every time it is asked for (a retried bulk read is found by it).
type shopifyTree map[string]shopifyTree

func (t shopifyTree) add(path string) {
	step, rest, nested := strings.Cut(path, ".")
	sub, ok := t[step]
	if !ok {
		sub = shopifyTree{}
		t[step] = sub
	}
	if nested {
		sub.add(rest)
	}
}

func (t shopifyTree) String() string {
	var parts []string
	for _, field := range slices.Sorted(maps.Keys(t)) {
		if len(t[field]) == 0 {
			parts = append(parts, field)
			continue
		}
		parts = append(parts, field+" { "+t[field].String()+" }")
	}
	return strings.Join(parts, " ")
}

// shopifySaleKeys and shopifySaleColumns are a sale's, in refund_lines
// and sales.
var shopifySaleKeys = []ForeignKey{foreignKey("order_id", "orders", "id"), foreignKey("refund_id", "refunds", "id"),
	foreignKey("return_id", "returns", "id"), foreignKey("line_item_id", "order_lines", "id"),
	foreignKey("shipping_line_id", "shipping_lines", "id")}

var shopifySaleColumns = []shopifyColumn{shopifyID, shopifyAgreement("order_id", "order"), shopifyAgreement("refund_id", "refund.id"),
	shopifyAgreement("return_id", "return.id"), shopifyParent("agreement_id"), shopifyAgreement("agreement_reason", "reason"),
	shopifyAgreement("happened_at", "happenedAt"),
	shopifyStr("action_type", "actionType"), shopifyStr("line_type", "lineType"),
	{name: "line_item_id", typ: "string", path: "lineItem.id", sel: "... on ProductSale { lineItem { id } }"},
	{name: "shipping_line_id", typ: "string", path: "shippingLine.id", sel: "... on ShippingLineSale { shippingLine { id } }"},
	shopifyNum("quantity", "quantity"), shopifyMoney("total_amount", "totalAmount"), shopifyMoney("total_tax", "totalTaxAmount"),
	shopifyMoney("total_discount_before_taxes", "totalDiscountAmountBeforeTaxes"),
	shopifyMoney("total_discount_after_taxes", "totalDiscountAmountAfterTaxes")}

// shopifyVisit are the columns of an order's first or last visit.
func shopifyVisit(which string) []shopifyColumn {
	visit := "customerJourneySummary." + which + "Visit."
	columns := []shopifyColumn{shopifyStr(which+"_visit_at", visit+"occurredAt")}
	for _, p := range []string{"source", "medium", "campaign", "content", "term"} {
		columns = append(columns, shopifyStr(which+"_visit_utm_"+p, visit+"utmParameters."+p))
	}
	return columns
}

// shopifyNoGiftCards is why the gift card tables are unavailable when Shopify denies
// them to an app with read_gift_cards.
const shopifyNoGiftCards = "Shopify doesn't give this app the gift cards: they need read_gift_cards and an app user who may view gift cards"

var shopifyCheckoutTables = []string{"abandoned_checkouts", "abandoned_checkout_lines"}

// shopifyNoCheckouts is why the checkout tables are unavailable when
// Shopify denies them to an app with read_orders.
const shopifyNoCheckouts = "Shopify denies this app the abandoned checkouts: the app's user needs the " +
	"manage_abandoned_checkouts permission"

// shopifyOrderTables are the tables read from the store's orders, which
// read_orders gives for the last 60 days and read_all_orders for all.
var shopifyOrderTables = []string{"orders", "order_journeys", "order_lines", "shipping_lines", "order_transactions", "refunds", "fulfillments",
	shopifyFulfillmentLines, shopifyRefundRestockItems, "refund_lines", shopifySales, "returns", "return_lines"}

// shopifyFulfillmentLines is the table read a few fulfillments a request
// (fulfillmentLines), where every other large one comes from a bulk read.
const shopifyFulfillmentLines = "fulfillment_lines"
const shopifyRefundRestockItems = "refund_restock_items"

// shopifySales is every agreement's sales, read only when the settings ask
// for it (ShopifySettings.Sales): at least a row per order line, it reaches
// what one table may hold before any other.
const shopifySales = "sales"

// shopifyBalanceHistory keeps payments_balances by the day it was read.
const shopifyBalanceHistory = "payments_balance_history"

// shopifyBalanceTables are the tables of the account's balances, which one
// request reads (balances).
var shopifyBalanceTables = []string{"payments_balances", shopifyBalanceHistory}

// shopifyPaymentsTables are the tables of the store's Shopify Payments account.
var shopifyPaymentsTables = append(slices.Clone(shopifyBalanceTables), "payouts", "balance_transactions", "disputes")

// shopifyTables are the tables, in the order Discover lists them. Ids are
// Shopify's global ids (gid://shopify/Order/123), as bulk files link
// objects by; legacy_id is the number the admin's URLs use. Money is the
// shop's currency's amount, a decimal string.
var shopifyTables = []shopifyTable{
	{name: "shop", columns: []shopifyColumn{shopifyID, shopifyStr("name", "name"), shopifyStr("myshopify_domain", "myshopifyDomain"),
		shopifyStr("primary_domain", "primaryDomain.host"), shopifyStr("currency_code", "currencyCode"),
		shopifyStr("iana_timezone", "ianaTimezone"), shopifyStr("created_at", "createdAt")}},
	{name: "orders", version: "updated_at", fks: []ForeignKey{foreignKey("customer_id", "customers", "id")},
		columns: []shopifyColumn{shopifyID, shopifyLegacyID, shopifyStr("name", "name"), shopifyStr("created_at", "createdAt"),
			shopifyStr("processed_at", "processedAt"), shopifyStr("updated_at", "updatedAt"), shopifyStr("cancelled_at", "cancelledAt"),
			shopifyStr("cancel_reason", "cancelReason"), shopifyStr("closed_at", "closedAt"), shopifyBool("test", "test"),
			shopifyBool("taxes_included", "taxesIncluded"),
			shopifyStr("source_name", "sourceName"), shopifyStr("app_name", "app.name"), shopifyStr("customer_id", "customer.id"),
			shopifyStr("email", "email"), shopifyStr("currency_code", "currencyCode"),
			shopifyStr("presentment_currency_code", "presentmentCurrencyCode"), shopifyMoney("subtotal", "subtotalPriceSet"),
			shopifyMoney("total_discounts", "totalDiscountsSet"), shopifyMoney("total_shipping", "totalShippingPriceSet"),
			shopifyMoney("total_tax", "totalTaxSet"), shopifyMoney("total_price", "totalPriceSet"),
			shopifyStr("presentment_total_price", "totalPriceSet.presentmentMoney.amount"),
			shopifyMoney("current_total_price", "currentTotalPriceSet"), shopifyMoney("total_refunded", "totalRefundedSet"),
			shopifyMoney("total_received", "totalReceivedSet"), shopifyMoney("net_payment", "netPaymentSet"),
			shopifyMoney("total_outstanding", "totalOutstandingSet"), shopifyStr("display_financial_status", "displayFinancialStatus"),
			shopifyStr("display_fulfillment_status", "displayFulfillmentStatus"), shopifyRaw("discount_codes", "discountCodes"),
			shopifyRaw("tags", "tags"), shopifyRaw("payment_gateway_names", "paymentGatewayNames"),
			shopifyStr("billing_country_code", "billingAddress.countryCodeV2"),
			shopifyStr("shipping_country_code", "shippingAddress.countryCodeV2"), shopifyStr("note", "note"),
			shopifyStr("po_number", "poNumber"), shopifyStr("confirmation_number", "confirmationNumber")}},
	// A table of its own, so a store that leaves it out reads no journeys. It
	// takes no visitor ids, landing pages or referrer URLs.
	{name: "order_journeys", fks: []ForeignKey{foreignKey("order_id", "orders", "id")},
		columns: slices.Concat([]shopifyColumn{shopifyID, shopifyStr("order_id", "id"),
			shopifyBool("ready", "customerJourneySummary.ready")}, shopifyVisit("first"), shopifyVisit("last"))},
	{name: "order_lines", fks: []ForeignKey{foreignKey("order_id", "orders", "id"), foreignKey("product_id", "products", "id"),
		foreignKey("variant_id", "product_variants", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("order_id"), shopifyStr("product_id", "product.id"),
			shopifyStr("variant_id", "variant.id"), shopifyStr("sku", "sku"), shopifyStr("title", "title"),
			shopifyStr("variant_title", "variantTitle"), shopifyStr("vendor", "vendor"), shopifyNum("quantity", "quantity"),
			shopifyNum("current_quantity", "currentQuantity"), shopifyNum("unfulfilled_quantity", "unfulfilledQuantity"),
			shopifyMoney("original_unit_price", "originalUnitPriceSet"),
			shopifyMoney("discounted_unit_price", "discountedUnitPriceAfterAllDiscountsSet"),
			shopifyMoney("original_total", "originalTotalSet"), shopifyMoney("discounted_total", "discountedTotalSet"),
			shopifyMoney("total_discount", "totalDiscountSet"), shopifyTaxTotal("tax_total"), shopifyTaxLines,
			shopifyDiscountAllocations, shopifyBool("requires_shipping", "requiresShipping"), shopifyBool("is_gift_card", "isGiftCard")}},
	{name: "shipping_lines", fks: []ForeignKey{foreignKey("order_id", "orders", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("order_id"), shopifyStr("title", "title"), shopifyStr("code", "code"),
			shopifyStr("source", "source"), shopifyStr("carrier_identifier", "carrierIdentifier"),
			shopifyMoney("original_price", "originalPriceSet"), shopifyMoney("discounted_price", "discountedPriceSet"),
			shopifyTaxTotal("tax_total"), shopifyTaxLines,
			shopifyBool("is_removed", "isRemoved")}},
	{name: "order_transactions", list: "transactions", parent: "order_id", fks: []ForeignKey{foreignKey("order_id", "orders", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("order_id"), shopifyLegacyID, shopifyStr("parent_id", "parentTransaction.id"),
			shopifyStr("kind", "kind"), shopifyStr("status", "status"), shopifyStr("gateway", "gateway"),
			shopifyMoney("amount", "amountSet"), shopifyStr("currency_code", "amountSet.shopMoney.currencyCode"),
			shopifyStr("processed_at", "processedAt"), shopifyStr("created_at", "createdAt"), shopifyStr("payment_id", "paymentId"),
			// authorizationCode is the gateway's authorization reference, which
			// some gateways' captures are reconciled by (paymentId is
			// Shopify's own). Shopify marks it deprecated with no replacement
			// and still serves it; null when the gateway gave none.
			shopifyStr("authorization_code", "authorizationCode"),
			shopifyStr("error_code", "errorCode"), shopifyBool("test", "test"),
			{name: "fees", path: "fees", sel: "fees { amount { amount currencyCode } flatFee { amount } rate type taxAmount { amount } }"}}},
	{name: "refunds", list: "refunds", parent: "order_id", fks: []ForeignKey{foreignKey("order_id", "orders", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("order_id"), shopifyLegacyID, shopifyStr("created_at", "createdAt"),
			shopifyStr("updated_at", "updatedAt"), shopifyStr("note", "note"), shopifyMoney("total_refunded", "totalRefundedSet"),
			shopifyStr("return_id", "return.id"),
			{name: "duties", path: "duties", sel: "duties { amountSet { shopMoney { amount } } originalDuty { id } }"}}},
	{name: "fulfillments", list: "fulfillments", parent: "order_id", fks: []ForeignKey{foreignKey("order_id", "orders", "id"),
		foreignKey("location_id", "locations", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("order_id"), shopifyStr("status", "status"),
			shopifyStr("display_status", "displayStatus"), shopifyStr("created_at", "createdAt"), shopifyStr("updated_at", "updatedAt"),
			shopifyStr("delivered_at", "deliveredAt"), shopifyStr("estimated_delivery_at", "estimatedDeliveryAt"),
			shopifyStr("location_id", "location.id"), shopifyStr("service", "service.serviceName"),
			{name: "tracking", path: "trackingInfo", sel: "trackingInfo { company number url }"}}},
	// Read apart from the orders, by fulfillment id: a bulk read can't nest
	// a connection inside the fulfillments list (fulfillmentLines).
	{name: shopifyFulfillmentLines, parent: "order_id", fks: []ForeignKey{foreignKey("order_id", "orders", "id"),
		foreignKey("fulfillment_id", "fulfillments", "id"), foreignKey("line_item_id", "order_lines", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("fulfillment_id"), shopifyStr("order_id", "__orderId"),
			shopifyStr("line_item_id", "lineItem.id"), shopifyNum("quantity", "quantity")}},
	// RefundLineItems are independent of agreement sales and read after bulk.
	{name: shopifyRefundRestockItems, parent: "order_id", fks: []ForeignKey{foreignKey("order_id", "orders", "id"),
		foreignKey("refund_id", "refunds", "id"), foreignKey("line_item_id", "order_lines", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("refund_id"), shopifyStr("order_id", "__orderId"),
			shopifyStr("line_item_id", "lineItem.id"), shopifyNum("quantity", "quantity"),
			shopifyStr("restock_type", "restockType"), shopifyBool("restocked", "restocked"),
			shopifyStr("location_id", "location.id"), shopifyMoney("subtotal", "subtotalSet"),
			shopifyStr("subtotal_currency", "subtotalSet.shopMoney.currencyCode"), shopifyMoney("total_tax", "totalTaxSet"),
			shopifyStr("total_tax_currency", "totalTaxSet.shopMoney.currencyCode")}},
	// A refund line is a sale of a refund's or a return's agreement; sales
	// holds every agreement's. Both are written with their agreement's
	// columns (shopifyRouter.adjust).
	{name: "refund_lines", fks: shopifySaleKeys, columns: shopifySaleColumns},
	{name: shopifySales, fks: shopifySaleKeys, columns: shopifySaleColumns},
	{name: "returns", fks: []ForeignKey{foreignKey("order_id", "orders", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("order_id"), shopifyStr("name", "name"), shopifyStr("status", "status"),
			shopifyStr("created_at", "createdAt"), shopifyStr("closed_at", "closedAt"), shopifyNum("total_quantity", "totalQuantity")}},
	{name: "return_lines", fks: []ForeignKey{foreignKey("return_id", "returns", "id"), foreignKey("line_item_id", "order_lines", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("return_id"),
			{name: "line_item_id", typ: "string", path: "fulfillmentLineItem.lineItem.id",
				sel: "... on ReturnLineItem { fulfillmentLineItem { lineItem { id } } }"},
			shopifyNum("quantity", "quantity"), shopifyStr("return_reason", "returnReasonDefinition.handle"),
			shopifyStr("return_reason_name", "returnReasonDefinition.name"),
			shopifyStr("return_reason_note", "returnReasonNote"), shopifyStr("customer_note", "customerNote")}},
	{name: "abandoned_checkouts", columns: []shopifyColumn{shopifyID, shopifyStr("name", "name"),
		shopifyStr("created_at", "createdAt"), shopifyStr("updated_at", "updatedAt"), shopifyStr("completed_at", "completedAt"),
		shopifyMoney("total_price", "totalPriceSet"), shopifyStr("currency_code", "totalPriceSet.shopMoney.currencyCode")}},
	{name: "abandoned_checkout_lines", fks: []ForeignKey{foreignKey("checkout_id", "abandoned_checkouts", "id"),
		foreignKey("product_id", "products", "id"), foreignKey("variant_id", "product_variants", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("checkout_id"), shopifyStr("product_id", "product.id"),
			shopifyStr("variant_id", "variant.id"), shopifyStr("sku", "sku"), shopifyStr("title", "title"),
			shopifyStr("variant_title", "variantTitle"), shopifyNum("quantity", "quantity"),
			shopifyMoney("original_unit_price", "originalUnitPriceSet")}},
	{name: "customers", version: "updated_at",
		columns: []shopifyColumn{shopifyID, shopifyLegacyID, shopifyStr("created_at", "createdAt"), shopifyStr("updated_at", "updatedAt"),
			shopifyStr("first_name", "firstName"), shopifyStr("last_name", "lastName"),
			shopifyStr("email", "defaultEmailAddress.emailAddress"), shopifyStr("email_marketing_state", "defaultEmailAddress.marketingState"),
			shopifyStr("phone", "defaultPhoneNumber.phoneNumber"), shopifyStr("state", "state"),
			shopifyBool("verified_email", "verifiedEmail"), shopifyBool("tax_exempt", "taxExempt"), shopifyStr("locale", "locale"),
			shopifyRaw("tags", "tags"), shopifyStr("note", "note"), shopifyNum("number_of_orders", "numberOfOrders"),
			shopifyStr("amount_spent", "amountSpent.amount"), shopifyStr("default_city", "defaultAddress.city"),
			shopifyStr("default_province_code", "defaultAddress.provinceCode"),
			shopifyStr("default_country_code", "defaultAddress.countryCodeV2"), shopifyStr("default_zip", "defaultAddress.zip")}},
	{name: "products", version: "updated_at",
		columns: []shopifyColumn{shopifyID, shopifyLegacyID, shopifyStr("title", "title"), shopifyStr("handle", "handle"),
			shopifyStr("vendor", "vendor"), shopifyStr("product_type", "productType"), shopifyStr("status", "status"),
			shopifyRaw("tags", "tags"), shopifyStr("created_at", "createdAt"), shopifyStr("updated_at", "updatedAt"),
			shopifyStr("published_at", "publishedAt")}},
	{name: "product_variants", fks: []ForeignKey{foreignKey("product_id", "products", "id"),
		foreignKey("inventory_item_id", "inventory_items", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("product_id"), shopifyStr("sku", "sku"), shopifyStr("title", "title"),
			// barcode is deprecated for barcodes, a connection: a bulk read can't
			// nest one under variants, which sit under products.
			shopifyStr("barcode", "barcode"), shopifyStr("price", "price"), shopifyStr("compare_at_price", "compareAtPrice"),
			shopifyStr("inventory_item_id", "inventoryItem.id"), shopifyStr("unit_cost", "inventoryItem.unitCost.amount"),
			// Whether it can only be bought with components: a bundle's variant,
			// also one an app puts together at checkout, which lists none.
			shopifyBool("requires_components", "requiresComponents"),
			shopifyStr("created_at", "createdAt"), shopifyStr("updated_at", "updatedAt")}},
	// A bundle can hold one variant as several components, each with an id and
	// a quantity of its own.
	{name: shopifyVariantComponents, key: []string{"product_variant_id", "component_variant_id", "id"},
		fks: []ForeignKey{foreignKey("product_variant_id", "product_variants", "id"),
			foreignKey("component_variant_id", "product_variants", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("product_variant_id"), shopifyStr("component_variant_id", "productVariant.id"),
			shopifyNum("quantity", "quantity")}},
	{name: "inventory_items",
		columns: []shopifyColumn{shopifyID, shopifyStr("sku", "sku"), shopifyBool("tracked", "tracked"),
			shopifyStr("unit_cost", "unitCost.amount"), shopifyStr("country_code_of_origin", "countryCodeOfOrigin"),
			shopifyStr("harmonized_system_code", "harmonizedSystemCode"), shopifyStr("created_at", "createdAt"),
			shopifyStr("updated_at", "updatedAt")}},
	{name: "inventory_levels", fks: []ForeignKey{foreignKey("inventory_item_id", "inventory_items", "id"),
		foreignKey("location_id", "locations", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("inventory_item_id"), shopifyStr("location_id", "location.id"),
			{name: "available", typ: "number", sel: shopifyQuantities, get: shopifyQuantity("available").get},
			shopifyQuantity("on_hand"), shopifyQuantity("committed"), shopifyQuantity("incoming"), shopifyQuantity("reserved"),
			shopifyStr("updated_at", "updatedAt")}},
	{name: "purchase_orders", fks: []ForeignKey{foreignKey("location_id", "locations", "id")},
		columns: []shopifyColumn{shopifyID, shopifyStr("name", "name"), shopifyStr("status", "status"),
			shopifyStr("currency_code", "currency"), shopifyStr("created_at", "createdAt"), shopifyStr("updated_at", "updatedAt"),
			shopifyStr("ordered_at", "orderedAt"), shopifyStr("estimated_arrival", "estimatedArrival"),
			shopifyStr("archived_at", "archivedAt"), shopifyStr("location_id", "destination.location.id"),
			shopifyStr("supplier_name", "origin.supplierName")}},
	{name: "purchase_order_lines", fks: []ForeignKey{foreignKey("purchase_order_id", "purchase_orders", "id"),
		foreignKey("inventory_item_id", "inventory_items", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("purchase_order_id"), shopifyStr("inventory_item_id", "inventoryItem.id"),
			shopifyStr("supplier_sku", "supplierSku"), shopifyStr("title", "title"), shopifyStr("variant_title", "variantTitle"),
			shopifyNum("quantity", "totalQuantity"), shopifyStr("unit_cost", "unitCost.amount"),
			shopifyStr("total_cost", "totalCost.amount")}},
	// Shopify's receivedQuantity is left out: it counts rejected and canceled
	// units too. The shipments' lines tell them apart.
	{name: "inventory_transfers", fks: []ForeignKey{foreignKey("origin_location_id", "locations", "id"),
		foreignKey("destination_location_id", "locations", "id")},
		columns: []shopifyColumn{shopifyID, shopifyStr("name", "name"), shopifyStr("status", "status"),
			shopifyStr("reference_name", "referenceName"), shopifyRaw("tags", "tags"),
			shopifyStr("created_at", "createdAt"), shopifyStr("date_created", "dateCreated"),
			{name: "origin_location_id", typ: "string", path: "origin.location.id", scope: "read_locations"},
			shopifyStr("origin_name", "origin.name"),
			{name: "destination_location_id", typ: "string", path: "destination.location.id", scope: "read_locations"},
			shopifyStr("destination_name", "destination.name"), shopifyNum("quantity", "totalQuantity")}},
	{name: "inventory_transfer_lines", fks: []ForeignKey{foreignKey("transfer_id", "inventory_transfers", "id"),
		foreignKey("inventory_item_id", "inventory_items", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("transfer_id"), shopifyTransferItem,
			shopifyStr("title", "title"), shopifyStr("created_at", "createdAt"), shopifyNum("quantity", "totalQuantity"),
			shopifyNum("shipped_quantity", "shippedQuantity"), shopifyNum("shippable_quantity", "shippableQuantity"),
			shopifyNum("processable_quantity", "processableQuantity"),
			shopifyNum("picked_for_shipment_quantity", "pickedForShipmentQuantity")}},
	{name: shopifyShipmentLines, fks: []ForeignKey{foreignKey("transfer_id", "inventory_transfers", "id"),
		foreignKey("inventory_item_id", "inventory_items", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("shipment_id"),
			{name: "transfer_id", typ: "string", path: "parent.__parentId", sel: "-"},
			{name: "shipment_name", typ: "string", path: "parent.name", sel: "-"},
			{name: "shipment_status", typ: "string", path: "parent.status", sel: "-"},
			{name: "shipped_at", typ: "string", path: "parent.dateShipped", sel: "-"},
			{name: "arrives_at", typ: "string", path: "parent.tracking.arrivesAt", sel: "-"},
			{name: "received_at", typ: "string", path: "parent.dateReceived", sel: "-"},
			shopifyTransferItem, shopifyStr("created_at", "createdAt"),
			shopifyNum("quantity", "quantity"), shopifyNum("accepted_quantity", "acceptedQuantity"),
			shopifyNum("rejected_quantity", "rejectedQuantity"), shopifyNum("canceled_quantity", "canceledQuantity"),
			shopifyNum("unreceived_quantity", "unreceivedQuantity")}},
	{name: "locations",
		columns: []shopifyColumn{shopifyID, shopifyStr("name", "name"), shopifyBool("is_active", "isActive"),
			shopifyBool("fulfills_online_orders", "fulfillsOnlineOrders"), shopifyStr("country_code", "address.countryCode"),
			shopifyStr("city", "address.city"), shopifyBool("is_fulfillment_service", "isFulfillmentService")}},
	{name: "discounts",
		columns: []shopifyColumn{shopifyID, {name: "type", typ: "string", path: "discount.__typename", sel: shopifyDiscountFields},
			{name: "title", typ: "string", path: "discount.title", sel: "-"}, {name: "status", typ: "string", path: "discount.status", sel: "-"},
			{name: "summary", typ: "string", path: "discount.summary", sel: "-"},
			{name: "starts_at", typ: "string", path: "discount.startsAt", sel: "-"},
			{name: "ends_at", typ: "string", path: "discount.endsAt", sel: "-"},
			{name: "async_usage_count", typ: "number", path: "discount.asyncUsageCount", sel: "-"},
			{name: "codes_count", typ: "number", path: "discount.codesCount.count", sel: "-"},
			{name: "applies_once_per_customer", typ: "boolean", path: "discount.appliesOncePerCustomer", sel: "-"}}},
	// No code, note, customer or recipient: what's owed on the cards.
	{name: "gift_cards", fks: []ForeignKey{foreignKey("order_id", "orders", "id")},
		columns: []shopifyColumn{shopifyID, shopifyStr("initial_value", "initialValue.amount"), shopifyStr("balance", "balance.amount"),
			shopifyStr("currency_code", "balance.currencyCode"), shopifyBool("enabled", "enabled"), shopifyStr("created_at", "createdAt"),
			shopifyStr("updated_at", "updatedAt"), shopifyStr("expires_on", "expiresOn"), shopifyStr("deactivated_at", "deactivatedAt"),
			{name: "order_id", typ: "string", path: "order.id", sel: "order { id }", scope: "read_orders"}}},
	// What moved each card's balance and when, without the note.
	{name: shopifyGiftCardTransactions, fks: []ForeignKey{foreignKey("gift_card_id", "gift_cards", "id")},
		columns: []shopifyColumn{shopifyID, shopifyParent("gift_card_id"), shopifyStr("type", "__typename"), shopifyStr("amount", "amount.amount"),
			shopifyStr("currency_code", "amount.currencyCode"), shopifyStr("processed_at", "processedAt"), shopifyStr("created_at", "createdAt")}},
	// One account per store. MoneyV2 has no id, so each currency keys one
	// row of the current snapshot, even when its amount is zero. No column
	// says when it was read: every sync would then look like a change.
	{name: "payments_balances", columns: []shopifyColumn{
		shopifyStr("id", "currencyCode"), shopifyStr("currency_code", "currencyCode"),
		shopifyStr("amount", "amount")}},
	// The same answer kept by the UTC day it was read on: a day's row holds
	// that day's last amount, and the store's earlier days stay (SyncPass). A
	// day no sync read has no row, and neither has a currency its answers left
	// out, which says nothing of its amount: a zero balance is a row of 0.
	{name: shopifyBalanceHistory, columns: []shopifyColumn{
		{name: "id", typ: "string", get: func(n shopifyNode) any { return shopifyString(n["day"]) + ":" + shopifyString(n["currencyCode"]) }},
		{name: "day", typ: "date", path: "day"}, shopifyStr("shop_id", "shopId"),
		shopifyStr("currency_code", "currencyCode"), shopifyStr("amount", "amount")}},
	{name: "payouts",
		columns: []shopifyColumn{shopifyID, shopifyLegacyID, shopifyStr("issued_at", "issuedAt"), shopifyStr("status", "status"),
			shopifyStr("transaction_type", "transactionType"), shopifyStr("net", "net.amount"), shopifyStr("currency_code", "net.currencyCode"),
			shopifyStr("external_trace_id", "externalTraceId"),
			{name: "bank_last_digits", typ: "string", path: "bankAccount.accountNumberLastDigits",
				sel: "bankAccount { accountNumberLastDigits }", scope: "read_shopify_payments_bank_accounts"},
			shopifyStr("charges_gross", "summary.chargesGross.amount"), shopifyStr("charges_fee", "summary.chargesFee.amount"),
			shopifyStr("refunds_fee_gross", "summary.refundsFeeGross.amount"), shopifyStr("refunds_fee", "summary.refundsFee.amount"),
			shopifyStr("adjustments_gross", "summary.adjustmentsGross.amount"), shopifyStr("adjustments_fee", "summary.adjustmentsFee.amount"),
			shopifyStr("reserved_funds_gross", "summary.reservedFundsGross.amount"),
			shopifyStr("reserved_funds_fee", "summary.reservedFundsFee.amount"),
			shopifyStr("retried_payouts_gross", "summary.retriedPayoutsGross.amount"),
			shopifyStr("retried_payouts_fee", "summary.retriedPayoutsFee.amount")}},
	{name: "balance_transactions", fks: []ForeignKey{foreignKey("order_id", "orders", "id"), foreignKey("payout_id", "payouts", "id"),
		foreignKey("order_transaction_id", "order_transactions", "id")},
		columns: []shopifyColumn{shopifyID, shopifyStr("type", "type"), shopifyBool("test", "test"),
			shopifyStr("transaction_date", "transactionDate"), shopifyStr("amount", "amount.amount"), shopifyStr("fee", "fee.amount"),
			shopifyStr("net", "net.amount"), shopifyStr("currency_code", "amount.currencyCode"), shopifyStr("source_type", "sourceType"),
			shopifyStr("source_id", "sourceId"),
			// The order transaction's number, as its global id, so it joins order_transactions.
			{name: "order_transaction_id", typ: "string", path: "sourceOrderTransactionId", get: func(n shopifyNode) any {
				if id := shopifyString(n["sourceOrderTransactionId"]); id != "" {
					return "gid://shopify/OrderTransaction/" + id
				}
				return nil
			}},
			shopifyStr("order_id", "associatedOrder.id"), shopifyStr("payout_id", "associatedPayout.id"),
			shopifyStr("payout_status", "associatedPayout.status"), shopifyStr("adjustment_reason", "adjustmentReason")}},
	{name: "disputes", fks: []ForeignKey{foreignKey("order_id", "orders", "id")},
		columns: []shopifyColumn{shopifyID, shopifyStr("order_id", "order.id"), shopifyStr("type", "type"), shopifyStr("status", "status"),
			shopifyStr("reason", "reasonDetails.reason"), shopifyStr("amount", "amount.amount"),
			shopifyStr("currency_code", "amount.currencyCode"), shopifyStr("initiated_at", "initiatedAt"),
			shopifyStr("evidence_due_by", "evidenceDueBy"), shopifyStr("finalized_on", "finalizedOn")}},
}

// shopifyTableNamed is the table of that name; a name of no table is a kind bug.
// parentColumn is the column a table of a parent's rows (an order's lines,
// its transactions) holds its parent's id in; "" for a table of its own.
func (t shopifyTable) parentColumn() string {
	if t.parent != "" {
		return t.parent
	}
	i := slices.IndexFunc(t.columns, func(c shopifyColumn) bool { return c.path == "__parentId" })
	if i < 0 {
		return ""
	}
	return t.columns[i].name
}

func shopifyTableNamed(name string) shopifyTable {
	i := slices.IndexFunc(shopifyTables, func(t shopifyTable) bool { return t.name == name })
	if i < 0 {
		panic("connector: no shopify table " + name)
	}
	return shopifyTables[i]
}
