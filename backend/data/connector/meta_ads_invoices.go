package connector

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"
)

const metaAdsInvoiceTableName = "ad_invoices"

// metaAdsInvoiceNewer are the invoices' newer fields, as a metaAdsObject's.
const metaAdsInvoiceNewer = ",billed_amount_details,advertiser_name,entity,liability_type,payment_term"

var metaAdsInvoiceTextFields = []string{
	"invoice_date", "billing_period", "amount", "currency", "due_date", "payment_status",
	"advertiser_name", "entity", "liability_type", "payment_term",
}

var errMetaAdsNoInvoiceBusiness = errors.New("monthly invoices need a configured Meta ad account linked to a business")

func metaAdsInvoiceTable() Table {
	t := Table{
		Name:        metaAdsInvoiceTableName,
		Dense:       true,
		PrimaryKey:  []string{"invoice_node_id"},
		ForeignKeys: []ForeignKey{foreignKey("account_id", "ad_accounts", "account_id")},
		Columns: []Column{
			{Name: "invoice_node_id", Type: "string"},
			{Name: "business_id", Type: "string"},
			{Name: "ad_account_ids", Type: "array"},
			{Name: "type", Type: "string"},
			{Name: "billed_amount_details", Nullable: true},
		},
	}
	for _, name := range slices.Concat([]string{"account_id", "invoice_number", "amount_due", "amount_due_currency"}, metaAdsInvoiceTextFields) {
		t.Columns = append(t.Columns, Column{Name: name, Type: "string", Nullable: true})
	}
	return t
}

// Meta invoices at business scope. Keep one row per invoice, not one copy
// of its total per account, and exclude documents that also bill unselected
// accounts: the API does not allocate those totals to individual accounts.
func (c *metaAdsClient) invoices(ctx context.Context, accounts []metaAdsAccount, start time.Time, preview bool, write func(map[string]any) error) error {
	businesses := map[string]bool{}
	selected := map[string]bool{}
	for _, a := range accounts {
		selected[a.id] = true
		if id := metaAdsText(metaAdsField(a.fields, "business.id")); metaAdsAccountRE.MatchString(id) {
			businesses[id] = true
		}
	}
	if len(businesses) == 0 {
		return errMetaAdsNoInvoiceBusiness
	}
	seen := map[string]bool{}
	for _, business := range slices.Sorted(maps.Keys(businesses)) {
		path := "/" + business + "/business_invoices"
		for _, kind := range []string{"INV", "CM"} {
			query := url.Values{
				"fields":           {"id,invoice_id,ad_account_ids,invoice_date,billing_period,amount,currency,due_date,amount_due,payment_status" + metaAdsInvoiceNewer},
				"type":             {kind},
				"issue_start_date": {start.Format(time.DateOnly)},
				"issue_end_date":   {metaAdsDay(metaAdsNow()).AddDate(0, 0, 1).Format(time.DateOnly)},
				"limit":            {fmt.Sprint(metaAdsPage)},
			}
			each := func(raw map[string]any) error {
				ids, _ := raw["ad_account_ids"].([]any)
				if len(ids) == 0 {
					return nil
				}
				accountIDs := make([]string, 0, len(ids))
				for _, value := range ids {
					id := strings.TrimPrefix(metaAdsText(value), "act_")
					if !selected[id] {
						return nil
					}
					accountIDs = append(accountIDs, id)
				}
				slices.Sort(accountIDs)
				accountIDs = slices.Compact(accountIDs)
				id := metaAdsText(raw["id"])
				if !metaAdsAccountRE.MatchString(id) {
					return fmt.Errorf("Meta returned a monthly invoice without a valid node ID")
				}
				if seen[id] {
					return nil
				}
				seen[id] = true
				row := map[string]any{
					"invoice_node_id": id, "business_id": business, "ad_account_ids": accountIDs, "type": kind, "account_id": nil,
					"invoice_number":        metaAdsTextOrNil(raw["invoice_id"]),
					"billed_amount_details": raw["billed_amount_details"],
					"amount_due":            metaAdsTextOrNil(metaAdsField(raw, "amount_due.amount")),
					"amount_due_currency":   metaAdsTextOrNil(metaAdsField(raw, "amount_due.currency")),
				}
				if len(accountIDs) == 1 {
					row["account_id"] = accountIDs[0]
				}
				// Keep the decimal text and date strings exactly as Meta sent them.
				for _, field := range metaAdsInvoiceTextFields {
					row[field] = metaAdsTextOrNil(raw[field])
				}
				return write(row)
			}
			if preview {
				rows, _, err := c.page(ctx, path, query, "")
				if err != nil {
					return err
				}
				for _, row := range rows {
					if err := each(row); err != nil {
						return err
					}
				}
			} else if err := c.list(ctx, path, query, each); err != nil {
				return err
			}
		}
	}
	return nil
}
