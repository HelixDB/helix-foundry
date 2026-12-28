package connector

// The rows eBay's answers make. Amounts stay the decimal strings eBay sends,
// in the row's currency column, or in their own (<amount>_currency) where
// eBay may give another: an order's total is in its buyer's currency, what
// it owes the seller in the seller's. No buyer's name, username, address,
// email, phone or note is stored: a buyer shows only as the country an order
// ships to.

// ebayAt is the value at path in v, nil when any step is missing.
func ebayAt(v any, path ...string) any {
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

// ebayString is the string at path, "" for none.
func ebayString(v any, path ...string) string {
	s, _ := ebayAt(v, path...).(string)
	return s
}

// ebayValue is the string at path, nil for none: a column eBay left out
// stays null.
func ebayValue(v any, path ...string) any {
	if s, ok := ebayAt(v, path...).(string); ok && s != "" {
		return s
	}
	return nil
}

// ebayScalar is the value at path when it is a string, number or bool.
func ebayScalar(v any, path ...string) any {
	switch x := ebayAt(v, path...).(type) {
	case string, float64, bool:
		return x
	}
	return nil
}

func ebayList(v any, path ...string) []any {
	l, _ := ebayAt(v, path...).([]any)
	return l
}

// ebayFirst is the first element of the list at path.
func ebayFirst(v any, path ...string) any {
	if l := ebayList(v, path...); len(l) > 0 {
		return l[0]
	}
	return nil
}

// ebayWriteOrder writes an order and its line items.
func ebayWriteOrder(o map[string]any, write ebayWrite) error {
	start := ebayFirst(o, "fulfillmentStartInstructions")
	payment := ebayFirst(o, "paymentSummary", "payments")
	row := map[string]any{
		"order_id":                       ebayValue(o, "orderId"),
		"created_at":                     ebayValue(o, "creationDate"),
		"last_modified_at":               ebayValue(o, "lastModifiedDate"),
		"order_fulfillment_status":       ebayValue(o, "orderFulfillmentStatus"),
		"order_payment_status":           ebayValue(o, "orderPaymentStatus"),
		"cancel_state":                   ebayValue(o, "cancelStatus", "cancelState"),
		"cancelled_at":                   ebayValue(o, "cancelStatus", "cancelledDate"),
		"sales_record_reference":         ebayValue(o, "salesRecordReference"),
		"seller_id":                      ebayValue(o, "sellerId"),
		"currency":                       ebayValue(o, "pricingSummary", "total", "currency"),
		"total":                          ebayValue(o, "pricingSummary", "total", "value"),
		"price_subtotal":                 ebayValue(o, "pricingSummary", "priceSubtotal", "value"),
		"price_discount":                 ebayValue(o, "pricingSummary", "priceDiscount", "value"),
		"delivery_cost":                  ebayValue(o, "pricingSummary", "deliveryCost", "value"),
		"delivery_discount":              ebayValue(o, "pricingSummary", "deliveryDiscount", "value"),
		"tax":                            ebayValue(o, "pricingSummary", "tax", "value"),
		"fee":                            ebayValue(o, "pricingSummary", "fee", "value"),
		"adjustment":                     ebayValue(o, "pricingSummary", "adjustment", "value"),
		"total_due_seller":               ebayValue(o, "paymentSummary", "totalDueSeller", "value"),
		"total_due_seller_currency":      ebayValue(o, "paymentSummary", "totalDueSeller", "currency"),
		"total_marketplace_fee":          ebayValue(o, "totalMarketplaceFee", "value"),
		"total_marketplace_fee_currency": ebayValue(o, "totalMarketplaceFee", "currency"),
		"total_fee_basis_amount":         ebayValue(o, "totalFeeBasisAmount", "value"),
		"total_fee_basis_currency":       ebayValue(o, "totalFeeBasisAmount", "currency"),
		"ebay_collect_and_remit":         ebayScalar(o, "ebayCollectAndRemitTax"),
		"payment_method":                 ebayValue(payment, "paymentMethod"),
		"payment_status":                 ebayValue(payment, "paymentStatus"),
		"payment_date":                   ebayValue(payment, "paymentDate"),
		"fulfillment_type":               ebayValue(start, "fulfillmentInstructionsType"),
		"shipping_carrier_code":          ebayValue(start, "shippingStep", "shippingCarrierCode"),
		"shipping_service_code":          ebayValue(start, "shippingStep", "shippingServiceCode"),
		"ship_to_country":                ebayValue(start, "shippingStep", "shipTo", "contactAddress", "countryCode"),
		"min_estimated_delivery":         ebayValue(start, "minEstimatedDeliveryDate"),
		"max_estimated_delivery":         ebayValue(start, "maxEstimatedDeliveryDate"),
	}
	if err := write("orders", row); err != nil {
		return err
	}
	for _, item := range ebayList(o, "lineItems") {
		line := map[string]any{
			"line_item_id":                 ebayValue(item, "lineItemId"),
			"order_id":                     row["order_id"],
			"order_created_at":             row["created_at"],
			"legacy_item_id":               ebayValue(item, "legacyItemId"),
			"legacy_variation_id":          ebayValue(item, "legacyVariationId"),
			"sku":                          ebayValue(item, "sku"),
			"title":                        ebayValue(item, "title"),
			"quantity":                     ebayScalar(item, "quantity"),
			"sold_format":                  ebayValue(item, "soldFormat"),
			"line_item_fulfillment_status": ebayValue(item, "lineItemFulfillmentStatus"),
			"listing_marketplace_id":       ebayValue(item, "listingMarketplaceId"),
			"purchase_marketplace_id":      ebayValue(item, "purchaseMarketplaceId"),
			"currency":                     ebayValue(item, "total", "currency"),
			"line_item_cost":               ebayValue(item, "lineItemCost", "value"),
			"discounted_line_item_cost":    ebayValue(item, "discountedLineItemCost", "value"),
			"shipping_cost":                ebayValue(item, "deliveryCost", "shippingCost", "value"),
			"total":                        ebayValue(item, "total", "value"),
			"ship_by_date":                 ebayValue(item, "lineItemFulfillmentInstructions", "shipByDate"),
			"item_location_country":        ebayValue(item, "itemLocation", "countryCode"),
		}
		if err := write("order_line_items", line); err != nil {
			return err
		}
	}
	return nil
}

// ebayWriteFulfillment writes one of an order's shipping fulfillments, with
// the line items it ships; created is the order's creation, which keeps
// fulfillments of orders too old to read again.
func ebayWriteFulfillment(orderID, created string, f map[string]any, write ebayWrite) error {
	row := map[string]any{
		"order_id":                 orderID,
		"fulfillment_id":           ebayValue(f, "fulfillmentId"),
		"order_created_at":         created,
		"shipped_at":               ebayValue(f, "shippedDate"),
		"shipping_carrier_code":    ebayValue(f, "shippingCarrierCode"),
		"shipment_tracking_number": ebayValue(f, "shipmentTrackingNumber"),
	}
	if err := write("shipping_fulfillments", row); err != nil {
		return err
	}
	for _, item := range ebayList(f, "lineItems") {
		if err := write("shipping_fulfillment_line_items", map[string]any{
			"order_id": orderID, "fulfillment_id": row["fulfillment_id"], "line_item_id": ebayValue(item, "lineItemId"),
			"order_created_at": created, "quantity": ebayScalar(item, "quantity"),
		}); err != nil {
			return err
		}
	}
	return nil
}

func ebayDisputeRow(d map[string]any) map[string]any {
	return map[string]any{
		"payment_dispute_id": ebayValue(d, "paymentDisputeId"),
		"order_id":           ebayValue(d, "orderId"),
		"status":             ebayValue(d, "paymentDisputeStatus"),
		"reason":             ebayValue(d, "reason"),
		"open_date":          ebayValue(d, "openDate"),
		"closed_date":        ebayValue(d, "closedDate"),
		"respond_by_date":    ebayValue(d, "respondByDate"),
		"amount":             ebayValue(d, "amount", "value"),
		"currency":           ebayValue(d, "amount", "currency"),
	}
}

// ebayTransactionKey is a transaction's key: eBay's ID is unique only within
// its type (a sale and its refund may share one), so it joins both.
func ebayTransactionKey(t map[string]any) string {
	return ebayString(t, "transactionId") + ":" + ebayString(t, "transactionType")
}

// ebayWriteTransaction writes a Finances transaction and its fees and
// donations, per line item.
func ebayWriteTransaction(t map[string]any, write ebayWrite) error {
	reference := ebayFirst(t, "references")
	row := map[string]any{
		"transaction_key":             ebayTransactionKey(t),
		"transaction_id":              ebayValue(t, "transactionId"),
		"transaction_type":            ebayValue(t, "transactionType"),
		"transaction_status":          ebayValue(t, "transactionStatus"),
		"transaction_date":            ebayValue(t, "transactionDate"),
		"booking_entry":               ebayValue(t, "bookingEntry"),
		"amount":                      ebayValue(t, "amount", "value"),
		"currency":                    ebayValue(t, "amount", "currency"),
		"order_id":                    ebayValue(t, "orderId"),
		"payout_id":                   ebayValue(t, "payoutId"),
		"sales_record_reference":      ebayValue(t, "salesRecordReference"),
		"fee_type":                    ebayValue(t, "feeType"),
		"total_fee_amount":            ebayValue(t, "totalFeeAmount", "value"),
		"total_fee_currency":          ebayValue(t, "totalFeeAmount", "currency"),
		"total_fee_basis_amount":      ebayValue(t, "totalFeeBasisAmount", "value"),
		"total_fee_basis_currency":    ebayValue(t, "totalFeeBasisAmount", "currency"),
		"ebay_collected_tax_amount":   ebayValue(t, "eBayCollectedTaxAmount", "value"),
		"ebay_collected_tax_currency": ebayValue(t, "eBayCollectedTaxAmount", "currency"),
		"payments_entity":             ebayValue(t, "paymentsEntity"),
		"transaction_memo":            ebayValue(t, "transactionMemo"),
		"reference_id":                ebayValue(reference, "referenceId"),
		"reference_type":              ebayValue(reference, "referenceType"),
	}
	if err := write("transactions", row); err != nil {
		return err
	}
	for _, item := range ebayList(t, "orderLineItems") {
		index := 0
		for _, kind := range [...]struct{ field, kind string }{{"marketplaceFees", "marketplace_fee"}, {"donations", "donation"}} {
			for _, fee := range ebayList(item, kind.field) {
				if err := write("transaction_fees", map[string]any{
					"transaction_key":    row["transaction_key"],
					"transaction_id":     row["transaction_id"],
					"transaction_type":   row["transaction_type"],
					"transaction_date":   row["transaction_date"],
					"line_item_id":       ebayValue(item, "lineItemId"),
					"fee_index":          index,
					"kind":               kind.kind,
					"fee_type":           ebayValue(fee, "feeType"),
					"amount":             ebayValue(fee, "amount", "value"),
					"currency":           ebayValue(fee, "amount", "currency"),
					"fee_memo":           ebayValue(fee, "feeMemo"),
					"fee_basis_amount":   ebayValue(item, "feeBasisAmount", "value"),
					"fee_basis_currency": ebayValue(item, "feeBasisAmount", "currency"),
				}); err != nil {
					return err
				}
				index++
			}
		}
	}
	return nil
}

func ebayPayoutRow(p map[string]any) map[string]any {
	instrument := ebayAt(p, "payoutInstrument")
	return map[string]any{
		"payout_id":                  ebayValue(p, "payoutId"),
		"payout_status":              ebayValue(p, "payoutStatus"),
		"payout_status_description":  ebayValue(p, "payoutStatusDescription"),
		"payout_date":                ebayValue(p, "payoutDate"),
		"last_attempted_payout_date": ebayValue(p, "lastAttemptedPayoutDate"),
		"amount":                     ebayValue(p, "amount", "value"),
		"currency":                   ebayValue(p, "amount", "currency"),
		"total_amount":               ebayValue(p, "totalAmount", "value"),
		"total_fee":                  ebayValue(p, "totalFee", "value"),
		"transaction_count":          ebayScalar(p, "transactionCount"),
		"instrument_type":            ebayValue(instrument, "instrumentType"),
		"account_last_four_digits":   ebayValue(instrument, "accountLastFourDigits"),
		"payout_reference":           ebayValue(p, "payoutReference"),
		"payout_memo":                ebayValue(p, "payoutMemo"),
	}
}

// ebayFeedbackRow is one feedback entry the seller received: its comment
// and ratings, never who left it.
func ebayFeedbackRow(f map[string]any) map[string]any {
	ratings := map[string]any{}
	for _, r := range ebayList(f, "feedbackRatings") {
		if kind := ebayString(r, "ratingType"); kind != "" {
			ratings[kind] = ebayScalar(r, "value")
		}
	}
	row := map[string]any{
		"feedback_id":    ebayValue(f, "feedbackId"),
		"entered_at":     ebayValue(f, "feedbackEnteredDate"),
		"comment_type":   ebayValue(f, "commentType"),
		"comment_text":   ebayValue(f, "feedbackComment", "commentText"),
		"feedback_state": ebayValue(f, "feedbackState"),
		"feedback_score": ebayScalar(f, "feedbackScore"),
		"automated":      ebayScalar(f, "automatedFeedback"),
		"has_images":     ebayScalar(f, "hasImages"),
		"line_item_id":   ebayValue(f, "orderLineItemSummary", "orderLineItemId"),
		"listing_id":     ebayValue(f, "orderLineItemSummary", "listingId"),
		"listing_title":  ebayValue(f, "orderLineItemSummary", "listingTitle"),
		"provider_role":  ebayValue(f, "providerUserDetail", "role"),
		"reply_text":     ebayValue(f, "replyComment", "commentText"),
	}
	if len(ratings) > 0 {
		row["ratings"] = ratings
	}
	return row
}

// ebayRatingRow is one rating summary: its metrics and the count of each
// rating value, over its period.
func ebayRatingRow(kind string, by any) map[string]any {
	metrics, distribution := map[string]any{}, map[string]any{}
	for _, m := range ebayList(by, "feedbackMetrics") {
		if name := ebayString(m, "metricName"); name != "" {
			metrics[name] = ebayScalar(m, "metricValue")
		}
	}
	for _, d := range ebayList(by, "feedbackRatingValueDistribution") {
		if value := ebayString(d, "value"); value != "" {
			distribution[value] = ebayScalar(d, "count")
		}
	}
	days := ebayScalar(by, "period", "value")
	if days == nil {
		days = float64(0)
	}
	return map[string]any{
		"rating_type":  kind,
		"user_role":    ebayString(by, "userRoleType"),
		"period_days":  days,
		"metrics":      metrics,
		"distribution": distribution,
	}
}

// ebayLineRef is a post-order line item's order line item and its order.
func ebayLineRef(item any) (lineItem, order any) {
	return ebayValue(item, "orderLineItem", "orderLineItemId"), ebayValue(item, "orderLineItem", "orderReference", "orderId")
}

// ebayWriteReturn writes a return and its line items.
func ebayWriteReturn(r map[string]any, write ebayWrite) error {
	items := ebayList(r, "returnLineItems")
	_, order := ebayLineRef(ebayFirst(r, "returnLineItems"))
	row := map[string]any{
		"return_id":          ebayValue(r, "returnId"),
		"order_id":           order,
		"requested_at":       ebayValue(r, "requestedAt"),
		"closed_at":          ebayValue(r, "closedAt"),
		"requester":          ebayValue(r, "requester"),
		"status":             ebayValue(r, "status", "code"),
		"status_text":        ebayValue(r, "status", "displayText"),
		"fulfillment_status": ebayValue(r, "returnFulfillment", "fulfillmentStatus", "code"),
		"rma_number":         ebayValue(ebayFirst(r, "returnFulfillment", "rmaDetails"), "rmaNumber"),
	}
	if err := write("returns", row); err != nil {
		return err
	}
	for _, item := range items {
		line, order := ebayLineRef(item)
		if err := write("return_line_items", map[string]any{
			"return_line_item_id": ebayValue(item, "returnLineItemId"),
			"return_id":           row["return_id"],
			"line_item_id":        line,
			"order_id":            order,
			"requested_quantity":  ebayScalar(item, "requestedQuantity"),
			"reason":              ebayValue(item, "returnReason", "code"),
			"reason_text":         ebayValue(item, "returnReason", "displayText"),
		}); err != nil {
			return err
		}
	}
	return nil
}

// ebayWriteCancellation writes a cancellation (an order's, an item
// commitment's or a purchase quote's) and its line items.
func ebayWriteCancellation(c map[string]any, write ebayWrite) error {
	items := ebayList(c, "lineItems")
	_, order := ebayLineRef(ebayFirst(c, "lineItems"))
	row := map[string]any{
		"cancellation_id": ebayValue(c, "cancellationId"),
		"kind":            ebayValue(c, "__typename"),
		"order_id":        order,
		"requested_at":    ebayValue(c, "requestedAt"),
		"closed_at":       ebayValue(c, "closedAt"),
		"requester":       ebayValue(c, "requester"),
		"reason":          ebayValue(c, "reason", "code"),
		"reason_text":     ebayValue(c, "reason", "displayText"),
		"status":          ebayValue(c, "status", "code"),
		"status_text":     ebayValue(c, "status", "displayText"),
	}
	if err := write("cancellations", row); err != nil {
		return err
	}
	for _, item := range items {
		line, order := ebayLineRef(item)
		if err := write("cancellation_line_items", map[string]any{
			"cancellation_line_item_id": ebayValue(item, "cancellationLineItemId"),
			"cancellation_id":           row["cancellation_id"],
			"line_item_id":              line,
			"order_id":                  order,
			"requested_quantity":        ebayScalar(item, "requestedQuantity"),
			"cancelled_quantity":        ebayScalar(item, "cancelledQuantity"),
		}); err != nil {
			return err
		}
	}
	return nil
}

// ebayWriteInquiry writes an item-not-received inquiry and its line items.
func ebayWriteInquiry(q map[string]any, write ebayWrite) error {
	items := ebayList(q, "lineItems")
	_, order := ebayLineRef(ebayFirst(q, "lineItems"))
	row := map[string]any{
		"inquiry_id":  ebayValue(q, "inquiryId"),
		"kind":        ebayValue(q, "__typename"),
		"order_id":    order,
		"created_at":  ebayValue(q, "createdAt"),
		"closed_at":   ebayValue(q, "closedAt"),
		"initiator":   ebayValue(q, "initiator"),
		"responder":   ebayValue(q, "responder"),
		"status":      ebayValue(q, "status", "code"),
		"status_text": ebayValue(q, "status", "displayText"),
	}
	if err := write("inquiries", row); err != nil {
		return err
	}
	for _, item := range items {
		line, order := ebayLineRef(item)
		if err := write("inquiry_line_items", map[string]any{
			"inquiry_line_item_id": ebayValue(item, "inquiryLineItemId"),
			"inquiry_id":           row["inquiry_id"],
			"line_item_id":         line,
			"order_id":             order,
			"quantity":             ebayScalar(item, "quantity"),
		}); err != nil {
			return err
		}
	}
	return nil
}
