package connector

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// amazonLedgerRow is one line of the fake's inventory ledger: a day's
// closing stock of a SKU in a country.
type amazonLedgerRow struct {
	date, location, sku string
	stock               int
}

func amazonLedgerFile(rows []amazonLedgerRow) string {
	var b strings.Builder
	b.WriteString("Date\tFNSKU\tASIN\tMSKU\tTitle\tDisposition\tStarting Warehouse Balance\tEnding Warehouse Balance\tLocation\tStore\n")
	for _, r := range rows {
		fmt.Fprintf(&b, "%s\tX-%s\tB0001\t%s\tWidget\tSELLABLE\t0\t%d\t%s\t\n", r.date, r.sku, r.sku, r.stock, r.location)
	}
	return b.String()
}

// TestAmazonSellerLedger: the ledger is asked for once a month whatever the
// marketplaces, so stock Amazon gives for the whole region counts once, in
// the country it is in, and each day comes from its own month's report.
func TestAmazonSellerLedger(t *testing.T) {
	amazonNoPace(t)
	const extra = `,"history_start":"2025-10-30","extra_tables":["fba_inventory_ledger"]`
	table, _ := amazonTableOf("fba_inventory_ledger")
	now := time.Date(2025, 11, 3, 18, 0, 0, 0, time.UTC)
	read := func(t *testing.T, f *amazonFake) ([]string, error) {
		t.Helper()
		k := f.kind()
		r, err := k.read(context.Background(), amazonTestSource(k, t, extra))
		if err != nil {
			t.Fatal(err)
		}
		var rows []string
		err = r.stream(context.Background(), table, r.streamFloor(now), now, func(row map[string]any) error {
			rows = append(rows, fmt.Sprint(row["month"], " ", row["date"], " ", row["location"], " ", row["msku"], " ", row["ending_warehouse_balance"]))
			return nil
		})
		return rows, err
	}
	region := []amazonLedgerRow{
		{"10/29/2025", "DE", "SKU-1", 9}, // the day before the range, in the marketplace's timezone
		{"10/30/2025", "DE", "SKU-1", 5}, {"10/30/2025", "PL", "SKU-1", 3}, {"10/31/2025", "DE", "SKU-1", 4},
		{"11/01/2025", "DE", "SKU-1", 4}, {"2025-11-02", "DE", "SKU-1", 2}, {"11/03/2025", "DE", "SKU-1", 1}, // today
	}
	t.Run("a region's stock counts once, today's left out", func(t *testing.T) {
		f := newAmazonFake(t)
		f.ledger = region
		rows, err := read(t, f)
		want := []string{"2025-10-01 2025-10-30 DE SKU-1 5", "2025-10-01 2025-10-30 PL SKU-1 3", "2025-10-01 2025-10-31 DE SKU-1 4",
			"2025-11-01 2025-11-01 DE SKU-1 4", "2025-11-01 2025-11-02 DE SKU-1 2"}
		if err != nil || strings.Join(rows, "\n") != strings.Join(want, "\n") {
			t.Fatalf("rows = %q, %v", rows, err)
		}
		if len(f.reports) != 2 {
			t.Fatalf("%d reports; want one a month", len(f.reports))
		}
		for _, rep := range f.reports {
			if len(rep.marketplaces) < 2 || rep.options["aggregateByLocation"] != "COUNTRY" || rep.options["aggregatedByTimePeriod"] != "DAILY" ||
				rep.start.Before(time.Date(2025, 10, 30, 0, 0, 0, 0, time.UTC)) || !rep.end.Before(time.Date(2025, 11, 3, 0, 0, 0, 0, time.UTC)) {
				t.Fatalf("report = %+v", rep)
			}
		}
	})
	t.Run("a history that starts today asks for nothing", func(t *testing.T) {
		f := newAmazonFake(t)
		k := f.kind()
		r, err := k.read(context.Background(), amazonTestSource(k, t, `,"history_start":"2025-11-03"`))
		if err != nil {
			t.Fatal(err)
		}
		if specs := r.streamSpecs(table, r.streamFloor(now), now); len(specs) != 0 {
			t.Fatalf("reports = %v", specs)
		}
	})
	for _, tc := range []struct{ name, date, status, want string }{
		{"a day of another month", "12/29/2025", "", "without a day of its range"},
		{"a day-first date", "30/10/2025", "", "without a day of its range"},
		{"no date", "", "", "without a day of its range"},
		{"a report Amazon could not build", "10/30/2025", "FATAL", "could not build"},
	} {
		t.Run(tc.name+" fails the read", func(t *testing.T) {
			f := newAmazonFake(t)
			f.status[amazonLedger] = tc.status
			f.streams = map[string]string{amazonLedger: amazonLedgerFile([]amazonLedgerRow{{tc.date, "DE", "SKU-1", 1}})}
			if rows, err := read(t, f); err == nil || !strings.Contains(err.Error(), tc.want) || len(rows) != 0 {
				t.Fatalf("rows = %q, %v; want %q", rows, err, tc.want)
			}
		})
	}
}
