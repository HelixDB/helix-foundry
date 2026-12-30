package connector

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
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
	for name, c := range map[string]struct {
		why    string
		answer func(first, last string, limit int) []map[string]string
	}{
		"capped": {"capped daily sales report", func(first, _ string, limit int) []map[string]string {
			rows := make([]map[string]string, limit)
			for i := range rows {
				rows[i] = with(first, "sales_channel", fmt.Sprint("Channel ", i))
			}
			return rows
		}},
		"repeated row": {"invalid or repeated row in the daily sales report", func(first, _ string, _ int) []map[string]string {
			return []map[string]string{with(first, "orders", "1"), with(first, "orders", "2")}
		}},
		"money that isn't a number": {"invalid or repeated row in the daily sales report", func(first, _ string, _ int) []map[string]string {
			return []map[string]string{with(first, "taxes", "1,50")}
		}},
		"a day outside the window": {"invalid or repeated row in the daily sales report", func(string, string, int) []map[string]string {
			return []map[string]string{with("2019-01-01", "orders", "1")}
		}},
		"null rows": {"no daily sales report", func(string, string, int) []map[string]string { return nil }},
	} {
		t.Run("fails its table alone: "+name, func(t *testing.T) {
			_, err := shopifyReportSync(t, shopifyReportStore(t, "sales", c.answer), start, "daily_sales")
			var alone *TableLimitError
			if !errors.As(err, &alone) || !strings.Contains(alone.Message, c.why) {
				t.Fatalf("error = %v, want %q for the report alone", err, c.why)
			}
		})
	}

	t.Run("only an explicit empty answer is an empty report", func(t *testing.T) {
		s := shopifyReportStore(t, "sales", func(string, string, int) []map[string]string { return []map[string]string{} })
		if rows, err := shopifyReportSync(t, s, start, "daily_sales"); err != nil || len(rows) != 0 {
			t.Fatalf("rows = %v, %v", rows, err)
		}
		s.reportOmitsRows = true
		_, err := shopifyReportSync(t, s, start, "daily_sales")
		var alone *TableLimitError
		if !errors.As(err, &alone) || !strings.Contains(alone.Message, "no daily sales report") {
			t.Fatalf("error = %v, want the report's alone", err)
		}
	})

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
		link := []ForeignKey{foreignKey("inventory_item_id", "inventory_items", "id")}
		if got := findTable(t, d, "monthly_inventory").ForeignKeys; !reflect.DeepEqual(got, link) {
			t.Fatalf("monthly_inventory links = %+v", got)
		}
		// A link to an unreadable table is left out.
		s.scopes = []string{"read_reports"}
		if d, err = shopifyTestKind(t, s).Discover(context.Background(), shopifySource(s)); err != nil {
			t.Fatal(err)
		}
		if got := findTable(t, d, "monthly_inventory").ForeignKeys; len(got) != 0 {
			t.Fatalf("monthly_inventory links without inventory_items = %+v", got)
		}
	})
}

// shopifyInProcess answers a client's requests without a network, so they
// can run on synctest's clock.
type shopifyInProcess struct{ s *shopifyStore }

func (p shopifyInProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	p.s.serve(w, r)
	return w.Result(), nil
}

// The reports of one sync end on the same day, and the months with them, also
// when the store's midnight passes while it reads them.
func TestShopifyReportsShareOneCutoff(t *testing.T) {
	s := shopifyReportStore(t, "", nil)
	last := map[string]string{}
	for _, from := range []string{"sales", "sales_taxes", "inventory"} {
		s.reports[from] = func(_, until string, _ int) []map[string]string {
			last[from] = until
			if from == "sales" {
				time.Sleep(20 * time.Second)
			}
			return []map[string]string{}
		}
	}
	k := shopifyTestKind(t, s)
	k.http = &http.Client{Transport: shopifyInProcess{s}}
	synctest.Test(t, func(t *testing.T) {
		// Ten seconds before November ends in the store.
		time.Sleep(time.Until(time.Date(2026, 11, 30, 23, 59, 50, 0, shopifyFakeZone)))
		src := shopifySource(s)
		src.Settings = []byte("{\"shop\":\"acme.myshopify.com\",\"history_start\":\"2026-10-01\"}")
		tables, rows := shopifyReportDefs()[1:], map[string]RowWriter{}
		for _, table := range tables {
			rows[table.Name] = &rowSink{}
		}
		if _, err := k.SyncPass(t.Context(), src, tables, rows, noDocuments{}); err != nil {
			t.Fatal(err)
		}
	})
	if last["sales"] != "2026-11-29" || last["sales_taxes"] != "2026-11-29" || last["inventory"] != "2026-10-31" {
		t.Fatalf("the reports end on %v", last)
	}
}
