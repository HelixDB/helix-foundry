package connector

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

// amazonVATHeader are the VAT report's columns as Amazon documents them, its
// spelling of the departure city's included.
var amazonVATHeader = strings.Fields(`
	unique_account_identifier activity_period sales_channel Marketplace program_type transaction_type transaction_event_id
	activity_transaction_id tax_calculation_date transaction_depart_date transaction_arrival_date transaction_complete_date
	seller_sku asin item_description item_manufacture_country qty item_weight total_activity_weight cost_price_of_items
	price_of_items_amt_vat_excl promo_price_of_items_amt_vat_excl total_price_of_items_amt_vat_excl ship_charge_amt_vat_excl
	promo_ship_charge_amt_vat_excl total_ship_charge_amt_vat_excl gift_wrap_amt_vat_excl promo_gift_wrap_amt_vat_excl
	total_gift_wrap_amt_vat_excl total_activity_value_amt_vat_excl price_of_items_vat_rate_percent price_of_items_vat_amt
	promo_price_of_items_vat_amt total_price_of_items_vat_amt ship_charge_vat_rate_percent ship_charge_vat_amt
	promo_ship_charge_vat_amt total_ship_charge_vat_amt gift_wrap_vat_rate_percent gift_wrap_vat_amt promo_gift_wrap_vat_amt
	total_gift_wrap_vat_amt total_activity_value_vat_amt price_of_items_amt_vat_incl promo_price_of_items_amt_vat_incl
	total_price_of_items_amt_vat_incl ship_charge_amt_vat_incl promo_ship_charge_amt_vat_incl total_ship_charge_amt_vat_incl
	gift_wrap_amt_vat_incl promo_gift_wrap_amt_vat_incl total_gift_wrap_amt_vat_incl total_activity_value_amt_vat_incl
	transaction_currency_code commodity_code statistical_code_depart statistical_code_arrival commodity_code_supplementary_unit
	item_qty_supplementary_unit total_activity_supplementary_unit product_tax_code depature_city departure_country
	departure_post_code arrival_city arrival_country arrival_post_code sale_depart_country sale_arrival_country
	transportation_mode delivery_conditions seller_depart_vat_number_country seller_depart_country_vat_number
	seller_arrival_vat_number_country seller_arrival_country_vat_number transaction_seller_vat_number_country
	transaction_seller_vat_number buyer_vat_number_country buyer_vat_number vat_calculation_imputation_country
	taxable_jurisdiction taxable_jurisdiction_level vat_inv_number vat_inv_converted_amt vat_inv_currency_code
	vat_inv_exchange_rate vat_inv_exchange_rate_date export_outside_eu invoice_url buyer_name arrival_address supplier_name
	supplier_vat_number tax_reporting_scheme tax_collection_responsibility transaction_update_date gov_invoice_id`)

// amazonVATFile is a VAT report whose rows hold the values given, every
// other column filled with its own name, so none is left out unseen.
func amazonVATFile(rows ...map[string]string) string {
	lines := []string{strings.Join(amazonVATHeader, "\t")}
	for _, row := range rows {
		var values []string
		for _, column := range amazonVATHeader {
			value, ok := row[strings.ToLower(column)]
			if !ok {
				value = "the " + column
			}
			values = append(values, value)
		}
		lines = append(lines, strings.Join(values, "\t"))
	}
	return strings.Join(lines, "\n") + "\n"
}

const amazonVATChosen = `,"extra_tables":["vat_transactions"],"report_months":1`

func TestAmazonSellerVATRows(t *testing.T) {
	amazonNoPace(t)
	f := newAmazonFake(t)
	f.streams = map[string]string{amazonVATTransactions: amazonVATFile(
		map[string]string{"activity_transaction_id": "ACT-1", "transaction_type": "SALE", "transaction_event_id": "303-1", "seller_sku": "SKU-1",
			"marketplace": "amazon.de", "item_description": `2" bolt, "zinc"`, "qty": "2", "taxable_jurisdiction": "GERMANY", "taxable_jurisdiction_level": "Country",
			"price_of_items_vat_rate_percent": "0.19", "total_activity_value_amt_vat_excl": "100,50", "total_activity_value_vat_amt": "1,234.56",
			"vat_inv_number": "INV-DE-1", "transaction_seller_vat_number": "DE123", "transaction_seller_vat_number_country": "DE",
			"tax_calculation_date": "29-02-2020", "transaction_depart_date": "10.01.2020", "transaction_arrival_date": "2020-01-11",
			"transaction_complete_date": "31-02-2020", "transaction_update_date": "01-03-2020", "vat_inv_exchange_rate_date": ""},
		map[string]string{"activity_transaction_id": "ACT-2", "transaction_type": "FC_TRANSFER", "transaction_event_id": "", "seller_sku": "SKU-1",
			"departure_country": "DE", "arrival_country": "PL"})}
	rows, err := amazonSync(t, f, amazonVATChosen, "vat_transactions")
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows = %v, %v; want each movement once", rows, err)
	}
	for column, want := range map[string]any{
		"marketplace": "amazon.de", "item_description": `2" bolt, "zinc"`, "qty": 2.0, "taxable_jurisdiction": "GERMANY", "taxable_jurisdiction_level": "Country",
		"price_of_items_vat_rate_percent": 0.19, "total_activity_value_amt_vat_excl": 100.5, "total_activity_value_vat_amt": "1,234.56",
		"vat_inv_number": "INV-DE-1", "transaction_seller_vat_number": "DE123", "transaction_seller_vat_number_country": "DE",
		"tax_calculation_date": "2020-02-29", "transaction_depart_date": "2020-01-10", "transaction_arrival_date": "2020-01-11",
		"transaction_complete_date": "31-02-2020", "transaction_update_date": "2020-03-01", "vat_inv_exchange_rate_date": nil,
	} {
		if got := rows[0][column]; got != want {
			t.Errorf("%s = %v, want %v", column, got, want)
		}
	}
	if move := rows[1]; move["departure_country"] != "DE" || move["arrival_country"] != "PL" || move["transaction_event_id"] != nil {
		t.Errorf("transfer = %v", move)
	}
	// What is kept, beside the month a row was asked for, is a documented
	// column and none of a buyer's or supplier's.
	for column, value := range rows[1] {
		documented := slices.ContainsFunc(amazonVATHeader, func(name string) bool { return strings.EqualFold(name, column) })
		if column != "month" && (!documented || value == nil && column != "transaction_event_id") {
			t.Errorf("%s isn't a column of Amazon's report", column)
		}
		for _, private := range []string{"buyer", "supplier", "address", "city", "post_code", "url"} {
			if strings.Contains(column, private) {
				t.Errorf("%s is stored", column)
			}
		}
	}
}

// TestAmazonSellerVATKey: of two rows with one key the first is kept, and
// the log counts those left out that say something else, never a repeat.
func TestAmazonSellerVATKey(t *testing.T) {
	amazonNoPace(t)
	movement := func(value string) map[string]string {
		return map[string]string{"activity_transaction_id": "ACT-1", "total_activity_value_vat_amt": value}
	}
	for _, tc := range []struct{ name, second, want string }{
		{"a repeat", "19", ""},
		{"other figures", "21", "table=vat_transactions rows=2"}, // one in each month's report
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sink := newAmazonFake(t), &rowSink{}
			f.streams = map[string]string{amazonVATTransactions: amazonVATFile(movement("19"), movement(tc.second))}
			var logs bytes.Buffer
			k := f.kind()
			_, err := k.Sync(log.Into(t.Context(), slog.New(slog.NewTextHandler(&logs, nil))), amazonTestSource(k, t, amazonVATChosen), Table{Name: "vat_transactions"}, sink)
			if err != nil || len(sink.rows) != 1 || len(f.reports) != 2 {
				t.Fatalf("rows = %v, %v; %d reports", sink.rows, err, len(f.reports))
			}
			if got := logs.String(); tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
				t.Fatalf("logs = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAmazonSellerVATDays: a read asks for no day less than three days old,
// says so, and always reaches back far enough that a month's last days are
// read even when a daily read was missed, whatever day it runs.
func TestAmazonSellerVATDays(t *testing.T) {
	amazonNoPace(t)
	k := newAmazonFake(t).kind()
	table, _ := amazonTableOf("vat_transactions")
	r, err := k.read(t.Context(), amazonTestSource(k, t, amazonVATChosen+`,"history_start":"2023-01-15"`))
	if err != nil {
		t.Fatal(err)
	}
	for now := time.Date(2027, 1, 1, 0, 30, 0, 0, time.UTC); now.Year() < 2029; now = now.Add(25 * time.Hour) {
		end := now.Truncate(24*time.Hour).AddDate(0, 0, -3)
		specs := r.streamSpecs(table, r.streamFloor(table, now), now)
		if len(specs) != 2 || !specs[1].End.Equal(end) || !specs[0].End.Equal(specs[1].Start) || specs[0].Start.After(end.AddDate(0, 0, -28)) {
			t.Fatalf("at %s it asks for %v; want every day of two months to %s", now, specs, end)
		}
		first, last, ok := r.asked(table, r.streamFloor(table, now), now)
		want := coveredDays(specs[0].Start, end.AddDate(0, 0, -1), specs[0].Start)
		if got := coveredDays(first, last, first); !ok || got != want {
			t.Fatalf("at %s it covers %s; want %s", now, got, want)
		}
	}
	// A history that starts after the last day Amazon gives asks for nothing
	// of that month, and covers none of it.
	r.historyStart = time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2027, 3, 4, 12, 0, 0, 0, time.UTC)
	if _, _, ok := r.asked(table, r.streamFloor(table, now), now); ok || len(r.streamSpecs(table, r.streamFloor(table, now), now)) != 0 {
		t.Fatal("it asks for a month Amazon doesn't give yet")
	}
}

// TestAmazonSellerVATSync: the table reads its documents, and its error
// documents, with a Restricted Data Token, in full once a day; Amazon
// refusing any of it fails this table alone, and no movements fail nothing.
func TestAmazonSellerVATSync(t *testing.T) {
	amazonNoPace(t)
	const name = "vat_transactions"
	k := newAmazonFake(t).kind()
	if k.Capture(Source{}, name) != CaptureFull || k.FullReadEvery(name) != 24*time.Hour {
		t.Fatal("it isn't read in full once a day")
	}
	for _, tc := range []struct {
		name string
		set  func(*amazonFake)
		want string
	}{
		{"no movements", func(f *amazonFake) { f.streams = map[string]string{amazonVATTransactions: amazonVATFile()} }, ""},
		{"a refused token", func(f *amazonFake) { f.denied["createRestrictedDataToken"] = true }, "the app lacks the Tax Invoicing role"},
		{"a refused document", func(f *amazonFake) { f.denied["getReportDocument"] = true }, "Amazon refused the app's getReportDocument"},
		{"a lapsed token", func(f *amazonFake) { f.lapsed = true }, "getReportDocument"},
		{"a report Amazon could not build", func(f *amazonFake) { f.status[amazonVATTransactions] = "FATAL" }, "Report processing failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAmazonFake(t)
			f.streams = map[string]string{amazonVATTransactions: amazonVATFile(map[string]string{})}
			tc.set(f)
			k, sink := f.kind(), &rowSink{}
			before := time.Now().UTC().Truncate(24 * time.Hour)
			_, err := k.Sync(context.Background(), amazonTestSource(k, t, amazonVATChosen), Table{Name: name}, sink)
			var limit *TableLimitError
			if tc.want != "" && (!errors.As(err, &limit) || !limit.Passing || !strings.HasPrefix(limit.Message, "table "+name) || !strings.Contains(limit.Message, tc.want)) || tc.want == "" && err != nil || len(sink.rows) != 0 {
				t.Fatalf("%d rows, %v; want %q", len(sink.rows), err, tc.want)
			}
			if len(f.reports) < 2 {
				t.Fatalf("%d reports; want one a month", len(f.reports))
			}
			after := time.Now().UTC().Truncate(24 * time.Hour)
			for _, rep := range f.reports {
				if rep.typ != amazonVATTransactions || rep.end.After(after.Add(-amazonVATLag)) {
					t.Fatalf("report = %+v; want none to end after %s", rep, after.Add(-amazonVATLag))
				}
			}
			if last := before.AddDate(0, 0, -4).Format(time.DateOnly); tc.want == "" && before.Equal(after) && !strings.Contains(sink.covered, ".."+last) {
				t.Fatalf("it covers %q; want to %s", sink.covered, last)
			}
		})
	}
}

func TestAmazonSellerVATDiscover(t *testing.T) {
	amazonNoPace(t)
	discover := func(t *testing.T, f *amazonFake, extra string) (listed bool, why string) {
		t.Helper()
		k := f.kind()
		d, err := k.Discover(t.Context(), amazonTestSource(k, t, amazonVATChosen+extra))
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range d.Unavailable {
			if u.Name == "vat_transactions" {
				why = u.Reason
			}
		}
		return slices.ContainsFunc(d.Tables, func(table Table) bool { return table.Name == "vat_transactions" }), why
	}
	if listed, why := discover(t, newAmazonFake(t), ""); !listed || why != "" {
		t.Fatalf("listed %t, %q", listed, why)
	}
	f := newAmazonFake(t)
	f.denied["getReports:"+amazonVATTransactions] = true
	if listed, why := discover(t, f, ""); listed || !strings.HasPrefix(why, "the app lacks the Tax Invoicing role") {
		t.Fatalf("without the role: listed %t, %q", listed, why)
	}
	if listed, why := discover(t, newAmazonFake(t), `,"region":"na"`); listed || !strings.HasPrefix(why, "Amazon reports VAT transactions only for Belgium") {
		t.Fatalf("in North America: listed %t, %q", listed, why)
	}
	for _, tc := range []struct {
		region string
		stores []string
		served bool
	}{
		{"na", nil, false}, {"fe", nil, false}, {"eu", nil, true},
		{"eu", []string{"A21TJRUUN4KGV", "A33AVAJ2PDY3EV"}, false}, // India and Turkey
		{"eu", []string{"A21TJRUUN4KGV", "A17E79C6D8DWNP"}, true},  // India and Saudi Arabia
	} {
		r := &amazonRead{settings: AmazonSellerSettings{Region: tc.region, MarketplaceIDs: tc.stores}}
		for id := range amazonMarketplaces[amazonRegion(tc.region)] {
			if tc.stores == nil || slices.Contains(tc.stores, id) {
				r.marketplaces = append(r.marketplaces, amazonMarketplace{ID: id})
			}
		}
		if got := r.vatServed(); got != tc.served {
			t.Errorf("%s %v: served %t", tc.region, tc.stores, got)
		}
	}
}
