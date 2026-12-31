package connector

import (
	"bufio"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

const (
	amazonVATTransactions  = "GET_VAT_TRANSACTION_DATA"
	amazonRoleTaxInvoicing = "Tax Invoicing"
	// amazonVATLag is how far in the past dataEndTime must lie for
	// GET_VAT_TRANSACTION_DATA: Amazon requires at least three days.
	amazonVATLag = 3 * 24 * time.Hour
)

type amazonVATColumn struct {
	name   string
	number bool
}

// amazonVATColumns is the fixed non-PII projection of GET_VAT_TRANSACTION_DATA.
// Buyer names, buyer VAT numbers, and buyer/recipient street addresses, cities
// and post codes are intentionally omitted.
var amazonVATColumns = []amazonVATColumn{
	{name: "unique_account_identifier"},
	{name: "activity_period"},
	{name: "sales_channel"},
	{name: "marketplace"},
	{name: "program_type"},
	{name: "transaction_type"},
	{name: "transaction_event_id"},
	{name: "activity_transaction_id"},
	{name: "tax_calculation_date"},
	{name: "transaction_depart_date"},
	{name: "transaction_arrival_date"},
	{name: "transaction_complete_date"},
	{name: "seller_sku"},
	{name: "asin"},
	{name: "item_description"},
	{name: "qty", number: true},
	{name: "transaction_currency_code"},
	{name: "price_of_items_amt_vat_excl", number: true},
	{name: "promo_price_of_items_amt_vat_excl", number: true},
	{name: "total_price_of_items_amt_vat_excl", number: true},
	{name: "ship_charge_amt_vat_excl", number: true},
	{name: "promo_ship_charge_amt_vat_excl", number: true},
	{name: "total_ship_charge_amt_vat_excl", number: true},
	{name: "gift_wrap_amt_vat_excl", number: true},
	{name: "promo_gift_wrap_amt_vat_excl", number: true},
	{name: "total_gift_wrap_amt_vat_excl", number: true},
	{name: "total_activity_value_amt_vat_excl", number: true},
	{name: "price_of_items_vat_rate_percent", number: true},
	{name: "price_of_items_vat_amt", number: true},
	{name: "promo_price_of_items_vat_amt", number: true},
	{name: "total_price_of_items_vat_amt", number: true},
	{name: "ship_charge_vat_rate_percent", number: true},
	{name: "ship_charge_vat_amt", number: true},
	{name: "promo_ship_charge_vat_amt", number: true},
	{name: "total_ship_charge_vat_amt", number: true},
	{name: "gift_wrap_vat_rate_percent", number: true},
	{name: "gift_wrap_vat_amt", number: true},
	{name: "promo_gift_wrap_vat_amt", number: true},
	{name: "total_gift_wrap_vat_amt", number: true},
	{name: "total_activity_value_vat_amt", number: true},
	{name: "price_of_items_amt_vat_incl", number: true},
	{name: "total_price_of_items_amt_vat_incl", number: true},
	{name: "total_activity_value_amt_vat_incl", number: true},
	{name: "tax_reporting_scheme"},
	{name: "tax_collection_responsibility"},
	{name: "tax_jurisdiction_level"},
	{name: "taxable_jurisdiction"},
	{name: "sale_depart_country"},
	{name: "sale_arrival_country"},
	{name: "vat_calculation_imputation_country"},
	{name: "seller_depart_country_vat_number"},
	{name: "seller_arrival_country_vat_number"},
	{name: "vat_inv_number"},
	{name: "vat_inv_converted_amt", number: true},
	{name: "vat_inv_currency_code"},
	{name: "vat_inv_exchange_rate", number: true},
	{name: "vat_inv_exchange_rate_date"},
	{name: "export_outside_eu"},
	{name: "invoice_url"},
}

// amazonVATRows parses a GET_VAT_TRANSACTION_DATA document (CSV or TSV) into
// typed rows containing only the fixed non-PII column list. An empty document
// or header-only document emits zero rows without error.
func amazonVATRows(r io.Reader, each func(map[string]any) error) error {
	br := bufio.NewReaderSize(r, 1<<20)
	var headerLine string
	for {
		line, err := br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		text := strings.TrimRight(strings.TrimPrefix(line, "\ufeff"), "\r\n")
		if text != "" {
			headerLine = text
			break
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}

	tsv := strings.Contains(headerLine, "\t")
	var rawHeader []string
	if tsv {
		rawHeader = strings.Split(headerLine, "\t")
	} else {
		cr := csv.NewReader(strings.NewReader(headerLine))
		cr.FieldsPerRecord = -1
		cr.LazyQuotes = true
		var err error
		rawHeader, err = cr.Read()
		if err != nil {
			return fmt.Errorf("amazon %s header: %w", amazonVATTransactions, err)
		}
	}
	index := make(map[string]int, len(rawHeader))
	for i, name := range rawHeader {
		col := amazonColumn(name)
		if col != "" {
			if _, exists := index[col]; !exists {
				index[col] = i
			}
		}
	}

	emit := func(lineNo int, record []string) error {
		if len(record) == 0 || (len(record) == 1 && strings.TrimSpace(record[0]) == "") {
			return nil
		}
		if len(record) > len(rawHeader) {
			return fmt.Errorf("amazon %s line %d has %d values for %d columns", amazonVATTransactions, lineNo, len(record), len(rawHeader))
		}
		row := make(map[string]any, len(amazonVATColumns))
		for _, col := range amazonVATColumns {
			row[col.name] = nil
			i, ok := index[col.name]
			if !ok || i >= len(record) {
				continue
			}
			val := strings.TrimSpace(record[i])
			if val == "" {
				continue
			}
			if col.number {
				n, err := strconv.ParseFloat(strings.Replace(val, ",", ".", 1), 64)
				if err != nil {
					return fmt.Errorf("amazon %s line %d column %s: invalid number %q", amazonVATTransactions, lineNo, col.name, val)
				}
				row[col.name] = n
			} else {
				row[col.name] = val
			}
		}
		return each(row)
	}

	if tsv {
		for n := 2; ; n++ {
			line, err := br.ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			text := strings.TrimRight(line, "\r\n")
			if text != "" {
				if err := emit(n, strings.Split(text, "\t")); err != nil {
					return err
				}
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
		}
	}

	cr := csv.NewReader(br)
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	for n := 2; ; n++ {
		record, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("amazon %s line %d: %w", amazonVATTransactions, n, err)
		}
		if err := emit(n, record); err != nil {
			return err
		}
	}
}
