package connector

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAmazonSellerLedger(t *testing.T) {
	amazonNoPace(t)
	ctx := context.Background()
	const header = "Date\tFNSKU\tASIN\tMSKU\tTitle\tDisposition\tStarting Warehouse Balance\tReceipts\tCustomer Shipments\tEnding Warehouse Balance\tLocation\tStore\n"
	const first = "11/29/2025\tF1\tB1\tS1\tWidget\tSELLABLE\t14\t3\t-2\t15\tDE\tDE\n"
	const second = "2025-11-30\tF1\tB1\tS1\tWidget\tSELLABLE\t15\t0\t-3\t12\tDE\tDE\n"
	const damaged = "30/11/2025\tF1\tB1\tS1\tWidget\tDAMAGED\t1\t0\t0\t1\tDE\tDE\n"
	const extra = `,"history_start":"2025-11-29","extra_tables":["fba_inventory_ledger"]`
	table, ok := amazonTableOf("fba_inventory_ledger")
	if !ok {
		t.Fatal("ledger not offered")
	}
	start := time.Date(2025, 11, 29, 0, 0, 0, 0, time.UTC)
	now := time.Date(2025, 12, 1, 18, 0, 0, 0, time.UTC)
	read := func(t *testing.T, f *amazonFake) *amazonRead {
		t.Helper()
		k := f.kind()
		r, err := k.read(ctx, amazonTestSource(k, t, extra))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	t.Run("a report per marketplace and month, skipping today", func(t *testing.T) {
		f := newAmazonFake(t)
		r := read(t, f)
		specs := r.streamSpecs(table, start, now.AddDate(0, 0, 1))
		if len(specs) != 4 || !specs[0].Start.Equal(start) || !specs[2].Start.Equal(amazonMonthOf(now)) || specs[3].End.Day() != 2 {
			t.Fatalf("reports = %+v", specs)
		}
		f.streams = map[string]string{amazonLedger: header + first + second + damaged + first}
		keys := map[string]bool{}
		for range 2 {
			count := 0
			err := r.recent(ctx, table, start, now, func(row map[string]any) error {
				count++
				var parts []any
				for _, column := range table.key {
					parts = append(parts, row[column])
				}
				keys[string(encodeJSON(parts))] = true
				if row["month"] != "2025-11-01" || row["date"] != "2025-11-29" && row["date"] != "2025-11-30" || row["title"] != "Widget" || row["asin"] != "B1" {
					t.Fatalf("row = %v", row)
				}
				quantity := func(col string) int {
					n, err := strconv.Atoi(amazonString(row[col]))
					if err != nil {
						t.Fatalf("%s: %v", col, err)
					}
					return n
				}
				if quantity("starting_warehouse_balance")+quantity("receipts")+quantity("customer_shipments") != quantity("ending_warehouse_balance") {
					t.Fatalf("unbalanced: %v", row)
				}
				return nil
			})
			if err != nil || count != 6 || len(keys) != 6 {
				t.Fatalf("wrote %d rows, keys %v, error %v", count, keys, err)
			}
		}
		if len(f.reports) != 4 {
			t.Fatalf("%d reports", len(f.reports))
		}
		for _, rep := range f.reports {
			if len(rep.marketplaces) != 1 || !rep.start.Equal(start) || !rep.end.Equal(amazonMonthOf(now).Add(-time.Second)) ||
				rep.options["aggregateByLocation"] != "COUNTRY" || rep.options["aggregatedByTimePeriod"] != "DAILY" {
				t.Fatalf("report = %+v", rep)
			}
		}
	})
	for _, tc := range []struct{ name, body, status, want string }{
		{"cancelled", "", "CANCELLED", "incomplete"},
		{"failed", "", "FATAL", "could not build"},
		{"empty", header, "", "incomplete"},
		{"missing a day", header + first, "", "no rows for 2025-11-30"},
		{"wrong month", header + strings.Replace(first, "11/29/2025", "12/29/2025", 1), "", "invalid day"},
		{"missing disposition", header + strings.Replace(first, "SELLABLE", "", 1), "", "without disposition"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAmazonFake(t)
			f.streams = map[string]string{amazonLedger: tc.body}
			f.status[amazonLedger] = tc.status
			err := read(t, f).stream(ctx, table, start, now, func(map[string]any) error { return nil })
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}
