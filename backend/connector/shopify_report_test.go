package connector

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// shopifyReportSync reads one report's table from start.
func shopifyReportSync(t *testing.T, s *shopifyStore, start, table string) ([]map[string]any, error) {
	t.Helper()
	src := shopifySource(s)
	src.Settings = []byte(fmt.Sprintf(`{"shop":"acme.myshopify.com","history_start":%q}`, start))
	i := slices.IndexFunc(shopifyReportDefs(), func(d Table) bool { return d.Name == table })
	if i < 0 {
		t.Fatalf("no report table %s", table)
	}
	sink := &rowSink{}
	_, err := shopifyTestKind(t, s).SyncPass(context.Background(), src, shopifyReportDefs()[i:i+1], map[string]RowWriter{table: sink}, noDocuments{})
	return sink.rows, err
}

func shopifyReportStore(t *testing.T, from string, answer func(first, last string, limit int) []map[string]string) *shopifyStore {
	s := shopifyFullStore(t)
	s.scopes = append(slices.Clone(s.scopes), "read_reports")
	s.reports = map[string]func(string, string, int) []map[string]string{from: answer}
	return s
}

func TestShopifyReports(t *testing.T) {
	last := shopifyLastCompleteDay(time.Now(), shopifyFakeZone)
	start := last.AddDate(0, 0, -39).Format(time.DateOnly)

	t.Run("sales by day, channel and country, whole over its windows", func(t *testing.T) {
		var spans []string
		s := shopifyReportStore(t, "sales", func(first, last string, _ int) []map[string]string {
			spans = append(spans, first+" "+last)
			return []map[string]string{
				{"day": first, "sales_channel": "Online Store", "shipping_country_code": "DE", "orders": "2", "gross_sales": "30.00", "taxes": "4.79", "total_sales": "30.00"},
				// A refund on its own day, of an order without a shipping address.
				{"day": last, "sales_channel": "Online Store", "orders": "0", "sales_reversals": "-10.50", "total_sales": "-10.50"},
			}
		})
		rows, err := shopifyReportSync(t, s, start, "daily_sales")
		if err != nil {
			t.Fatal(err)
		}
		mid := last.AddDate(0, 0, -39+shopifySessionsWindow-1)
		want := []string{start + " " + mid.Format(time.DateOnly), mid.AddDate(0, 0, 1).Format(time.DateOnly) + " " + last.Format(time.DateOnly)}
		if !slices.Equal(spans, want) {
			t.Fatalf("windows = %q, want %q", spans, want)
		}
		if len(rows) != 4 || fmt.Sprint(rows[0]["orders"]) != "2" || rows[0]["total_sales"] != "30.00" || rows[0]["currency_code"] != "USD" {
			t.Fatalf("rows = %v", rows)
		}
		if refund := rows[1]; refund["shipping_country_code"] != "" || refund["sales_reversals"] != "-10.50" || refund["duties"] != nil {
			t.Fatalf("refund = %v", refund)
		}
		for _, table := range shopifyReportDefs() {
			if table.Name == "daily_sales" && len(rows[0]) != len(table.Columns) {
				t.Fatalf("a row has %d columns, the table %d", len(rows[0]), len(table.Columns))
			}
		}
	})

	t.Run("taxes by rate", func(t *testing.T) {
		s := shopifyReportStore(t, "sales_taxes", func(first, _ string, _ int) []map[string]string {
			return []map[string]string{
				{"day": first, "sales_channel": "Online Store", "tax_country": "Germany", "tax_name": "VAT", "tax_rate": "0.19", "sales_taxes": "4.79"},
				{"day": first, "sales_channel": "Online Store", "tax_country": "Germany", "tax_name": "VAT", "tax_rate": "0.07", "sales_taxes": "0.70"},
			}
		})
		rows, err := shopifyReportSync(t, s, last.Format(time.DateOnly), "daily_sales_taxes")
		if err != nil || len(rows) != 2 || rows[0]["tax_rate"] != "0.19" || rows[1]["sales_taxes"] != "0.70" {
			t.Fatalf("rows = %v, %v", rows, err)
		}
	})

	t.Run("inventory of complete months, linked to its items", func(t *testing.T) {
		s := shopifyReportStore(t, "inventory", func(first, last string, _ int) []map[string]string {
			from, _ := time.Parse(time.DateOnly, first)
			if from.Day() != 1 || from.AddDate(0, 1, -1).Format(time.DateOnly) != last {
				t.Errorf("not a whole month: %s to %s", first, last)
			}
			return []map[string]string{{"month": first, "inventory_item_id": "41", "ending_inventory_units": "-3", "days_out_of_stock": "30"}}
		})
		rows, err := shopifyReportSync(t, s, last.AddDate(0, -3, 0).Format(time.DateOnly), "monthly_inventory")
		if err != nil || len(rows) < 2 {
			t.Fatalf("rows = %v, %v", rows, err)
		}
		if rows[0]["inventory_item_id"] != "gid://shopify/InventoryItem/41" || fmt.Sprint(rows[0]["ending_inventory_units"]) != "-3" || rows[0]["ending_inventory_value"] != nil {
			t.Fatalf("row = %v", rows[0])
		}
		if month := fmt.Sprint(rows[len(rows)-1]["month"]); month >= last.AddDate(0, 0, 1).Format("2006-01")+"-01" {
			t.Fatalf("%s isn't complete", month)
		}
	})

	good := map[string]string{"sales_channel": "Online Store", "total_sales": "1.00"}
	with := func(day, key, value string) map[string]string {
		row := map[string]string{"day": day}
		for k, v := range good {
			row[k] = v
		}
		row[key] = value
		return row
	}
	for name, answer := range map[string]func(first, last string, limit int) []map[string]string{
		"capped": func(first, _ string, limit int) []map[string]string {
			return slices.Repeat([]map[string]string{with(first, "orders", "1")}, limit)
		},
		"repeated row": func(first, _ string, _ int) []map[string]string {
			return []map[string]string{with(first, "orders", "1"), with(first, "orders", "2")}
		},
		"money that isn't a number": func(first, _ string, _ int) []map[string]string {
			return []map[string]string{with(first, "taxes", "1,50")}
		},
		"a day outside the window": func(string, string, int) []map[string]string {
			return []map[string]string{with("2019-01-01", "orders", "1")}
		},
	} {
		t.Run("fails its table alone: "+name, func(t *testing.T) {
			_, err := shopifyReportSync(t, shopifyReportStore(t, "sales", answer), start, "daily_sales")
			var alone *TableLimitError
			if !errors.As(err, &alone) || !strings.Contains(alone.Message, "daily sales report") {
				t.Fatalf("error = %v, want the report's alone", err)
			}
		})
	}

	t.Run("a test previews every report with a small query", func(t *testing.T) {
		s := shopifyReportStore(t, "sales", func(first, _ string, limit int) []map[string]string {
			if limit != shopifyPreviewRows {
				t.Errorf("a test asked for %d rows", limit)
			}
			return []map[string]string{with(first, "orders", "1")}
		})
		d, err := shopifyTestKind(t, s).Discover(context.Background(), shopifySource(s))
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range shopifyReportTables() {
			findTable(t, d, table)
		}
		if got := findTable(t, d, "daily_sales"); len(got.Preview) != 1 || !slices.Equal(got.PrimaryKey, []string{"day", "sales_channel", "shipping_country_code"}) {
			t.Fatalf("daily_sales = %+v", got)
		}
	})
}
