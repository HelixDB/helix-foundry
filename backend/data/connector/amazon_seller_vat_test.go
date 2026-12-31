package connector

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAmazonSellerVATTransactions(t *testing.T) {
	amazonNoPace(t)
	ctx := context.Background()

	t.Run("yields typed non-PII rows once via RDT and keeps dataEndTime at least three days in the past", func(t *testing.T) {
		f := newAmazonFake(t)
		f.streams = map[string]string{amazonVATTransactions: strings.Join([]string{
			"UNIQUE_ACCOUNT_IDENTIFIER,ACTIVITY_PERIOD,SALES_CHANNEL,MARKETPLACE,PROGRAM_TYPE,TRANSACTION_TYPE,TRANSACTION_EVENT_ID,ACTIVITY_TRANSACTION_ID,TAX_CALCULATION_DATE,SELLER_SKU,ASIN,ITEM_DESCRIPTION,QTY,TRANSACTION_CURRENCY_CODE,PRICE_OF_ITEMS_AMT_VAT_EXCL,TOTAL_ACTIVITY_VALUE_AMT_VAT_EXCL,PRICE_OF_ITEMS_VAT_RATE_PERCENT,TOTAL_ACTIVITY_VALUE_VAT_AMT,TOTAL_ACTIVITY_VALUE_AMT_VAT_INCL,TAX_REPORTING_SCHEME,TAX_COLLECTION_RESPONSIBILITY,TAXABLE_JURISDICTION,SALE_DEPART_COUNTRY,SALE_ARRIVAL_COUNTRY,VAT_INV_NUMBER,BUYER_NAME,BUYER_VAT_NUMBER,ARRIVAL_ADDRESS,ARRIVAL_CITY,ARRIVAL_POST_CODE,DEPARTURE_ADDRESS",
			`ACCT-1,2026-11,Amazon.de,DE,REGULAR,SALE,ORD-1,ACT-1,2026-11-10,SKU-1,B0001,"Widget, 2-pack",2,EUR,100.00,100.00,19,19.00,119.00,REGULAR,SELLER,DE,DE,DE,DE-INV-001,Ada Lovelace,DE999999999,1 Main St,Berlin,10115,Warehouse 1`,
		}, "\n")}
		rows, err := amazonSync(t, f, `,"extra_tables":["vat_transactions"],"report_months":2`, "vat_transactions")
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 {
			t.Fatalf("rows = %d (%v), want 1 deduped movement", len(rows), rows)
		}
		row := rows[0]
		if row["activity_transaction_id"] != "ACT-1" || row["transaction_type"] != "SALE" ||
			row["taxable_jurisdiction"] != "DE" || row["vat_inv_number"] != "DE-INV-001" ||
			row["item_description"] != "Widget, 2-pack" {
			t.Fatalf("string fields = %v", row)
		}
		if row["qty"] != 2.0 || row["price_of_items_vat_rate_percent"] != 19.0 ||
			row["total_activity_value_amt_vat_excl"] != 100.0 ||
			row["total_activity_value_vat_amt"] != 19.0 ||
			row["total_activity_value_amt_vat_incl"] != 119.0 {
			t.Fatalf("numeric fields = %v", row)
		}
		for _, pii := range []string{"buyer_name", "buyer_vat_number", "arrival_address", "arrival_city", "arrival_post_code", "departure_address"} {
			if _, present := row[pii]; present {
				t.Fatalf("buyer PII column %q leaked into vat_transactions row", pii)
			}
		}
		if !slices.Contains(f.took(), "createRestrictedDataToken") {
			t.Fatalf("calls = %v, want createRestrictedDataToken", f.took())
		}
		cutoff := time.Now().UTC().Truncate(24 * time.Hour).Add(-amazonVATLag)
		checked := 0
		for _, rep := range f.reports {
			if rep.typ != amazonVATTransactions {
				continue
			}
			checked++
			if rep.end.After(cutoff) {
				t.Fatalf("report %v has dataEndTime %s after 3-day cutoff %s", rep.typ, rep.end, cutoff)
			}
		}
		if checked == 0 {
			t.Fatal("no GET_VAT_TRANSACTION_DATA report was requested")
		}
	})

	t.Run("re-read upserts an updated record for the same movement key", func(t *testing.T) {
		f := newAmazonFake(t)
		f.streams = map[string]string{amazonVATTransactions: strings.Join([]string{
			"ACTIVITY_TRANSACTION_ID,TRANSACTION_TYPE,TRANSACTION_EVENT_ID,SELLER_SKU,TAXABLE_JURISDICTION,PRICE_OF_ITEMS_VAT_RATE_PERCENT,TOTAL_ACTIVITY_VALUE_VAT_AMT,VAT_INV_NUMBER",
			"ACT-1,SALE,ORD-1,SKU-1,DE,19,19.00,DE-INV-001",
		}, "\n")}
		k := f.kind()
		src := amazonTestSource(k, t, `,"extra_tables":["vat_transactions"]`)
		vatTable := Table{Name: "vat_transactions"}
		start, err := k.Start(ctx, src, []Table{vatTable})
		if err != nil {
			t.Fatal(err)
		}
		var cur amazonCursor
		if err := json.Unmarshal(start.Cursor, &cur); err != nil {
			t.Fatal(err)
		}
		// Age Read past 24h so Changes re-reads the recent VAT range.
		cur.Tables["vat_transactions"] = amazonTableCursor{At: cur.Tables["vat_transactions"].At, Read: time.Now().UTC().Add(-25 * time.Hour)}
		f.streams[amazonVATTransactions] = strings.Join([]string{
			"ACTIVITY_TRANSACTION_ID,TRANSACTION_TYPE,TRANSACTION_EVENT_ID,SELLER_SKU,TAXABLE_JURISDICTION,PRICE_OF_ITEMS_VAT_RATE_PERCENT,TOTAL_ACTIVITY_VALUE_VAT_AMT,VAT_INV_NUMBER",
			"ACT-1,SALE,ORD-1,SKU-1,DE,19,20.50,DE-INV-001-REV2",
		}, "\n")
		changes := newAmazonChanges()
		if _, err := k.Changes(ctx, src, []Table{vatTable}, encodeJSON(cur), changes); err != nil {
			t.Fatal(err)
		}
		upserts := changes.rows["vat_transactions"]
		if len(upserts) != 1 {
			t.Fatalf("upserts = %d (%v), want 1", len(upserts), upserts)
		}
		if upserts[0]["vat_inv_number"] != "DE-INV-001-REV2" || upserts[0]["total_activity_value_vat_amt"] != 20.5 {
			t.Fatalf("updated row = %v", upserts[0])
		}
	})

	t.Run("without Tax Invoicing role vat_transactions is unavailable and other tables still sync", func(t *testing.T) {
		f := newAmazonFake(t)
		f.denied["getReports:"+amazonVATTransactions] = true
		k := f.kind()
		src := amazonTestSource(k, t, `,"extra_tables":["vat_transactions"]`)
		d, err := k.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range d.Tables {
			if table.Name == "vat_transactions" {
				t.Fatal("vat_transactions listed without Tax Invoicing role")
			}
		}
		var reason string
		for _, u := range d.Unavailable {
			if u.Name == "vat_transactions" {
				reason = u.Reason
			}
		}
		if !strings.Contains(reason, amazonRoleTaxInvoicing) {
			t.Fatalf("unavailable reason = %q, want %q", reason, amazonRoleTaxInvoicing)
		}
		rows, err := amazonSync(t, f, `,"extra_tables":["vat_transactions"]`, "marketplaces")
		if err != nil || len(rows) == 0 {
			t.Fatalf("other table sync failed: rows=%d err=%v", len(rows), err)
		}
	})

	t.Run("distinguishes an empty VAT period from a refused document download or failed report", func(t *testing.T) {
		// Genuinely empty period: header-only document yields 0 rows and no error.
		f := newAmazonFake(t)
		f.streams = map[string]string{amazonVATTransactions: "ACTIVITY_TRANSACTION_ID,TRANSACTION_TYPE,TRANSACTION_EVENT_ID,SELLER_SKU,VAT_INV_NUMBER\n"}
		rows, err := amazonSync(t, f, `,"extra_tables":["vat_transactions"],"report_months":1`, "vat_transactions")
		if err != nil || len(rows) != 0 {
			t.Fatalf("empty VAT period = (%d rows, %v), want (0, nil)", len(rows), err)
		}

		// Refused RDT / document download fails with Tax Invoicing refusal.
		f = newAmazonFake(t)
		f.denied["createRestrictedDataToken"] = true
		_, err = amazonSync(t, f, `,"extra_tables":["vat_transactions"],"report_months":1`, "vat_transactions")
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, amazonRoleTaxInvoicing) {
			t.Fatalf("refused RDT err = %v, want RefusedError naming %q", err, amazonRoleTaxInvoicing)
		}

		// Failed report (FATAL) fails instead of looking empty.
		f = newAmazonFake(t)
		f.status[amazonVATTransactions] = "FATAL"
		_, err = amazonSync(t, f, `,"extra_tables":["vat_transactions"],"report_months":1`, "vat_transactions")
		if err == nil {
			t.Fatal("FATAL VAT report returned nil error, want failure")
		}
	})
}
