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
// the country it is in, and a day two reports give is written once.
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
	t.Run("a month's last day given by the next month's report", func(t *testing.T) {
		f := newAmazonFake(t)
		f.ledger, f.ledgerCloses = region, true
		rows, err := read(t, f)
		want := []string{"2025-10-01 2025-10-30 DE SKU-1 5", "2025-10-01 2025-10-30 PL SKU-1 3", "2025-10-01 2025-10-31 DE SKU-1 4",
			"2025-11-01 2025-11-01 DE SKU-1 4"}
		if err != nil || strings.Join(rows, "\n") != strings.Join(want, "\n") {
			t.Fatalf("rows = %q, %v", rows, err)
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

// TestAmazonSellerLedgerDays: days Amazon leaves out at either end, or a
// report without any, are no failure and drop nothing stored from before;
// one it skips between two others fails this table alone.
type ledgerFloorSink struct {
	*rowSink
	floor time.Time
}

func (w ledgerFloorSink) HoldFullReadFloor(time.Time) (time.Time, error) { return w.floor, nil }

func TestAmazonSellerLedgerReplaysOldMonth(t *testing.T) {
	amazonNoPace(t)
	f := newAmazonFake(t)
	k := f.kind()
	f.status[amazonLedger] = "CANCELLED"
	now := time.Now().UTC()
	oldest := amazonMonthOf(now).AddDate(0, -amazonReportMonths, 0)
	src := amazonTestSource(k, t, `,"history_start":"`+oldest.AddDate(0, -1, 0).Format(time.DateOnly)+`","extra_tables":["fba_inventory_ledger"]`)
	_, err := k.Sync(context.Background(), src, Table{Name: "fba_inventory_ledger"}, ledgerFloorSink{&rowSink{}, oldest})
	var gap *FullReadGap
	if !errors.As(err, &gap) {
		t.Fatalf("gap = %+v, err = %v; want floor %s", gap, err, oldest)
	}
	var replayed bool
	for _, spec := range f.reports {
		replayed = replayed || spec.start.Equal(oldest)
	}
	if !replayed {
		t.Fatalf("no report replayed the month %s below the rolling floor", oldest)
	}
}

func TestAmazonSellerLedgerDays(t *testing.T) {
	amazonNoPace(t)
	const name = "fba_inventory_ledger"
	today := time.Now().UTC().Truncate(24 * time.Hour)
	day := func(n int) string { return today.AddDate(0, 0, n).Format(time.DateOnly) }
	extra := `,"history_start":"` + day(-40) + `","extra_tables":["` + name + `"]`
	k := newAmazonFake(t).kind()
	if k.Capture(Source{}, name) != CaptureFull || k.FullReadEvery(name) != 24*time.Hour || k.FullReadEvery("marketplaces") != 0 || k.FullReadEvery("storage_fees") != 0 {
		t.Fatal("the ledger alone is read in full once a day")
	}
	for _, tc := range []struct {
		name, status string
		days         []int
		window, want string
	}{
		{name: "every day but the last three", days: []int{-6, -5, -4}, window: "before " + day(-6) + " date"},
		{name: "stock that started mid-window", days: []int{-3, -2, -1}, window: "before " + day(-3) + " date"},
		{name: "no rows"},
		{name: "cancelled", status: "CANCELLED", want: amazonLedger + " CANCELLED"},
		{name: "a skipped day", days: []int{-6, -5, -3, -2}, want: "table fba_inventory_ledger can't be synced: Amazon's inventory ledger skips " + day(-4)},
		{name: "a report Amazon could not build", status: "FATAL", want: "table fba_inventory_ledger can't be synced: " + amazonLedger + " FATAL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAmazonFake(t)
			f.status[amazonLedger] = tc.status
			for _, n := range tc.days {
				f.ledger = append(f.ledger, amazonLedgerRow{today.AddDate(0, 0, n).Format("01/02/2006"), "DE", "SKU-1", 1})
			}
			k, sink := f.kind(), &rowSink{}
			_, err := k.Sync(context.Background(), amazonTestSource(k, t, extra), Table{Name: name}, sink)
			if tc.status == "CANCELLED" {
				var gap *FullReadGap
				if !errors.As(err, &gap) || !strings.HasPrefix(gap.Message, tc.want) {
					t.Fatalf("err = %v; want gap %q", err, tc.want)
				}
				return
			}
			if tc.want != "" {
				var limit *TableLimitError
				if !errors.As(err, &limit) || !limit.Passing || !strings.HasPrefix(limit.Message, tc.want) {
					t.Fatalf("err = %v; want %q", err, tc.want)
				}
				return
			}
			if err != nil || len(sink.rows) != len(tc.days) || !sink.unwritten || sink.window != tc.window {
				t.Fatalf("%d rows, kept %t %q, %v; want %q", len(sink.rows), sink.unwritten, sink.window, err, tc.window)
			}
		})
	}
}

// A month without a report excuses its own missing days, not one a read
// month next to it leaves out.
func TestAmazonSellerLedgerUnreadMonth(t *testing.T) {
	amazonNoPace(t)
	const name = "fba_inventory_ledger"
	month := amazonMonthOf(time.Now())
	lost, after := month.AddDate(0, -2, 0), month.AddDate(0, -1, 0)
	for _, skips := range []bool{false, true} {
		f := newAmazonFake(t)
		f.lost = map[string]string{lost.Format(time.DateOnly): "CANCELLED"}
		days := []time.Time{lost.AddDate(0, 0, -1), after, after.AddDate(0, 0, 1)}
		if skips {
			days = slices.Delete(days, 1, 2)
		}
		for _, day := range days {
			f.ledger = append(f.ledger, amazonLedgerRow{day.Format("01/02/2006"), "DE", "SKU-1", 1})
		}
		k, sink := f.kind(), &unreadSink{rowSink: &rowSink{}}
		src := amazonTestSource(k, t, `,"report_months":4,"extra_tables":["`+name+`"]`)
		_, err := k.Sync(context.Background(), src, Table{Name: name}, sink)
		if skips {
			if err == nil || !strings.Contains(err.Error(), "skips "+after.Format(time.DateOnly)) {
				t.Fatalf("err = %v", err)
			}
			continue
		}
		if err != nil || len(sink.gaps) != 1 || len(sink.rows) != len(days) {
			t.Fatalf("%d rows, gaps = %v, err = %v", len(sink.rows), sink.gaps, err)
		}
	}
}
