package connector

import (
	"context"
	"errors"
	"time"
)

// shopifyGiftCardTransactions is read apart from gift_cards, so that it
// fails alone: it needs a scope of its own.
const shopifyGiftCardTransactions = "gift_card_transactions"

// giftCardTransactions writes the gift cards' transactions, in at most half
// the time left. What goes wrong is this table's alone.
func (c *shopifyClient) giftCardTransactions(ctx context.Context, write func(table string, row map[string]any) error) error {
	spare, cancel := ctx, func() {}
	if end, ok := ctx.Deadline(); ok {
		spare, cancel = context.WithTimeout(ctx, time.Until(end)/2)
	}
	defer cancel()
	op, _ := shopifyOpOf(shopifyGiftCardTransactions)
	_, err := c.read(spare, []shopifyRead{{op: op}}, false, write, nil)
	if err != nil && ctx.Err() == nil && (spare.Err() != nil || errors.Is(err, errOutOfTime)) {
		return &TableLimitError{Passing: true, Message: "table " + shopifyGiftCardTransactions +
			" can't be synced: Shopify's bulk read took longer than a sync may spend on it"}
	}
	return tableAlone(ctx, shopifyGiftCardTransactions, err)
}
