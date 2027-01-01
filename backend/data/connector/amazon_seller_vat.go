package connector

import (
	"io"
	"slices"
	"time"
)

const (
	amazonVATTransactions  = "GET_VAT_TRANSACTION_DATA"
	amazonRoleTaxInvoicing = "Tax Invoicing"
	// amazonVATLag is how long before the day it is asked for the VAT
	// report's range must end: Amazon refuses a later end.
	amazonVATLag = 3 * 24 * time.Hour
)

// amazonVATCountries are the stores Amazon makes the VAT report for.
var amazonVATCountries = []string{"AE", "BE", "DE", "ES", "FR", "IE", "IT", "NL", "PL", "SA", "SE", "UK"}

// The VAT report's columns kept, by what they hold, as Amazon names them
// (docs/report-type-values-tax). The report also has the buyer's name, VAT
// number and address, cities and post codes, and a link to the buyer's
// invoice: a column not listed here is never stored.
var (
	amazonVATText = []string{
		"unique_account_identifier", "activity_period", "sales_channel", "marketplace", "program_type", "transaction_type",
		"transaction_event_id", "activity_transaction_id", "seller_sku", "asin", "item_description", "transaction_currency_code",
		"tax_reporting_scheme", "tax_collection_responsibility", "taxable_jurisdiction", "taxable_jurisdiction_level",
		"departure_country", "arrival_country", "sale_depart_country", "sale_arrival_country", "vat_calculation_imputation_country",
		"seller_depart_country_vat_number", "seller_arrival_country_vat_number",
		"transaction_seller_vat_number", "transaction_seller_vat_number_country",
		"vat_inv_number", "vat_inv_currency_code", "export_outside_eu",
	}
	amazonVATDates = []string{
		"tax_calculation_date", "transaction_depart_date", "transaction_arrival_date", "transaction_complete_date",
		"transaction_update_date", "vat_inv_exchange_rate_date",
	}
	amazonVATNumbers = []string{
		"qty", "price_of_items_amt_vat_excl", "promo_price_of_items_amt_vat_excl", "total_price_of_items_amt_vat_excl",
		"ship_charge_amt_vat_excl", "promo_ship_charge_amt_vat_excl", "total_ship_charge_amt_vat_excl",
		"gift_wrap_amt_vat_excl", "promo_gift_wrap_amt_vat_excl", "total_gift_wrap_amt_vat_excl", "total_activity_value_amt_vat_excl",
		"price_of_items_vat_rate_percent", "price_of_items_vat_amt", "promo_price_of_items_vat_amt", "total_price_of_items_vat_amt",
		"ship_charge_vat_rate_percent", "ship_charge_vat_amt", "promo_ship_charge_vat_amt", "total_ship_charge_vat_amt",
		"gift_wrap_vat_rate_percent", "gift_wrap_vat_amt", "promo_gift_wrap_vat_amt", "total_gift_wrap_vat_amt", "total_activity_value_vat_amt",
		"price_of_items_amt_vat_incl", "total_price_of_items_amt_vat_incl", "total_activity_value_amt_vat_incl",
		"vat_inv_converted_amt", "vat_inv_exchange_rate",
	}
)

// amazonVATRows are the VAT report's rows, with the columns kept only.
func amazonVATRows(r io.Reader, each func(map[string]any) error) error {
	return amazonTSV(r, amazonVATTransactions, func(line map[string]any) error {
		row := make(map[string]any, len(amazonVATText)+len(amazonVATDates)+len(amazonVATNumbers))
		for _, column := range amazonVATText {
			row[column] = line[column]
		}
		for _, column := range amazonVATDates {
			row[column] = amazonVATDate(line[column])
		}
		for _, column := range amazonVATNumbers {
			row[column] = amazonAmount(line[column])
		}
		return each(row)
	})
}

// amazonVATDate is a VAT report's date as YYYY-MM-DD: Amazon writes the day
// first (29-02-2020, in some files 29.02.2020). Text it can't read stays as
// it is.
func amazonVATDate(v any) any {
	for _, layout := range []string{"02-01-2006", "02.01.2006"} {
		if day, err := time.Parse(layout, amazonString(v)); err == nil {
			return day.Format(time.DateOnly)
		}
	}
	return v
}

// vatServed is whether the read includes a store Amazon makes the VAT
// report for. Amazon takes no marketplace for that report: it holds every
// such store's rows, whichever of them the connector reads.
func (r *amazonRead) vatServed() bool {
	countries := amazonMarketplaces[amazonRegion(r.settings.Region)]
	return slices.ContainsFunc(r.ids(), func(id string) bool { return slices.Contains(amazonVATCountries, countries[id]) })
}
