package connector

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"
)

// amazonFeeTransaction is a shipment of two SKU-1 in EUR whose item has a
// sale and two Amazon fees under Expenses, summing to its total.
func amazonFeeTransaction(id string, posted time.Time) map[string]any {
	money := func(v string) map[string]any {
		return map[string]any{"currencyAmount": json.Number(v), "currencyCode": "EUR"}
	}
	tx := amazonFakeTransaction(id, posted, amazonDE)
	tx["totalAmount"] = money("15.37")
	item := tx["items"].([]any)[0].(map[string]any)
	item["totalAmount"] = money("15.37")
	item["breakdowns"] = []any{
		map[string]any{"breakdownType": "ProductCharges", "breakdownAmount": money("19.99")},
		map[string]any{"breakdownType": "Expenses", "breakdownAmount": money("-4.62"), "breakdowns": []any{
			map[string]any{"breakdownType": "AmazonFees", "breakdownAmount": money("-4.62"), "breakdowns": []any{
				map[string]any{"breakdownType": "Commission", "breakdownAmount": money("-3.00")},
				map[string]any{"breakdownType": "FBAPerUnitFulfillmentFee", "breakdownAmount": money("-1.62")},
			}},
		}},
	}
	tx["breakdowns"] = []any{
		map[string]any{"breakdownType": "Sales", "breakdownAmount": money("19.99")},
		map[string]any{"breakdownType": "Expenses", "breakdownAmount": money("-4.62")},
	}
	return tx
}

func TestAmazonSellerOptionalPrepare(t *testing.T) {
	k := newAmazonSellerKind("", "", nil)
	prepare := func(extra string) (AmazonSellerSettings, error) {
		raw, err := k.Prepare(Source{Settings: amazonTestSettings(t, extra), Secret: AmazonSellerSecret(amazonTestSecret, amazonTestToken)})
		if err != nil {
			return AmazonSellerSettings{}, err
		}
		var s AmazonSellerSettings
		return s, json.Unmarshal(raw, &s)
	}
	s, err := prepare(`,"extra_tables":["seller_performance"," storage_fees","transaction_breakdowns","storage_fees"],"report_months":6`)
	if err != nil || !slices.Equal(s.ExtraTables, []string{"transaction_breakdowns", "storage_fees", "seller_performance"}) || s.ReportMonths != 6 {
		t.Fatalf("settings = %+v, %v", s, err)
	}
	// Months go only with a dated stream, and 3 is the default.
	for extra, want := range map[string]int{
		`,"extra_tables":["seller_performance"],"report_months":6`: 0,
		`,"extra_tables":["reimbursements"],"report_months":3`:     0,
		`,"report_months":6`: 0,
	} {
		if s, err := prepare(extra); err != nil || s.ReportMonths != want {
			t.Errorf("%s: settings = %+v, %v", extra, s, err)
		}
	}
	for extra, want := range map[string]string{
		`,"extra_tables":["orders"]`: `"orders" is no table this connector can add: choose transaction_breakdowns, fba_fee_estimates, fba_inventory_ledger, storage_fees, ` +
			"long_term_storage_fees, storage_overage_fees, reimbursements, removal_orders, removal_shipments, stranded_inventory, replacements, " +
			"seller_feedback or seller_performance",
		`,"extra_tables":["storage_fees"],"report_months":19`: "the report streams read 1 to 18 months back",
		`,"extra_tables":["storage_fees"],"report_months":-1`: "the report streams read 1 to 18 months back",
	} {
		if _, err := prepare(extra); err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %s", extra, err, want)
		}
	}
}

func TestAmazonSellerOptionalDiscover(t *testing.T) {
	amazonNoPace(t)
	ctx := context.Background()
	names := func(d Discovery) []string {
		var out []string
		for _, table := range d.Tables {
			out = append(out, table.Name)
		}
		return out
	}
	t.Run("none chosen lists none and probes none", func(t *testing.T) {
		f := newAmazonFake(t)
		k := f.kind()
		d, err := k.Discover(ctx, amazonTestSource(k, t, ""))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range amazonOptional() {
			if slices.Contains(names(d), name) {
				t.Fatalf("%s listed unchosen", name)
			}
		}
		var probes int
		for _, op := range f.took() {
			if op == "getReports" {
				probes++
			}
		}
		if probes != 5 {
			t.Fatalf("getReports probes = %d, want the 5 report tables'", probes)
		}
	})
	t.Run("the chosen ones, one probe a role; replacements only in North America and India", func(t *testing.T) {
		f := newAmazonFake(t)
		f.denied["getReports:"+amazonSellerPerformance] = true
		k := f.kind()
		d, err := k.Discover(ctx, amazonTestSource(k, t, `,"extra_tables":["transaction_breakdowns","storage_fees","reimbursements","replacements","seller_feedback","seller_performance"]`))
		if err != nil {
			t.Fatal(err)
		}
		listed := names(d)
		for _, name := range []string{"transaction_breakdowns", "storage_fees", "reimbursements"} {
			if !slices.Contains(listed, name) {
				t.Errorf("%s isn't listed: %v", name, listed)
			}
		}
		unavailable := map[string]string{}
		for _, u := range d.Unavailable {
			unavailable[u.Name] = u.Reason
		}
		lacks := "the app lacks the Selling Partner Insights role: add it to the app in Seller Central, authorize the app again and enter the new refresh token"
		if unavailable["replacements"] != "Amazon reports replacements only in North America and India" ||
			unavailable["seller_feedback"] != lacks || unavailable["seller_performance"] != lacks {
			t.Fatalf("unavailable = %v", unavailable)
		}
		var probes int
		for _, op := range f.took() {
			if op == "getReports" {
				probes++
			}
		}
		if probes != 7 {
			t.Fatalf("getReports probes = %d, want 5 and one a role", probes)
		}
		i := slices.IndexFunc(d.Tables, func(t Table) bool { return t.Name == "transaction_breakdowns" })
		if !d.Tables[i].Windowed || len(d.Tables[i].ForeignKeys) != 1 {
			t.Fatalf("breakdowns = %+v", d.Tables[i])
		}
	})
	t.Run("a sync of a table not chosen is refused", func(t *testing.T) {
		_, err := amazonSync(t, newAmazonFake(t), "", "storage_fees")
		if err == nil || !strings.Contains(err.Error(), "the Amazon storage_fees table is off") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAmazonSellerBreakdowns(t *testing.T) {
	amazonNoPace(t)
	f := newAmazonFake(t)
	f.txs = []map[string]any{amazonFeeTransaction("tx-9", time.Now().UTC().AddDate(0, 0, -3))}
	rows, err := amazonSync(t, f, `,"extra_tables":["transaction_breakdowns"]`, "transaction_breakdowns")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range rows {
		got = append(got, amazonColumnOf([]map[string]any{row}, "line")[0]+" "+row["breakdown"].(string)+" "+row["path"].(string))
	}
	want := []string{"0 1 Sales", "0 2 Expenses", "1 1 ProductCharges", "1 2 Expenses", "1 2.1 Expenses/AmazonFees",
		"1 2.1.1 Expenses/AmazonFees/Commission", "1 2.1.2 Expenses/AmazonFees/FBAPerUnitFulfillmentFee"}
	if !slices.Equal(got, want) {
		t.Fatalf("breakdowns = %q", got)
	}
	fee := rows[5]
	if fee["parent"] != "2.1" || fee["depth"] != float64(3) || fee["is_leaf"] != true || fee["currency"] != "EUR" || fee["sku"] != "SKU-1" ||
		fee["marketplace_id"] != amazonDE || fee["breakdown_type"] != "Commission" || rows[0]["parent"] != nil || rows[3]["is_leaf"] != false {
		t.Fatalf("fee row = %v", fee)
	}
	// Each level sums to its parent, the top one to the line's total, to
	// the cent.
	sum := func(pick func(map[string]any) bool) string {
		total := new(big.Rat)
		for _, row := range rows {
			if pick(row) {
				r, _ := new(big.Rat).SetString(amazonColumnOf([]map[string]any{row}, "amount")[0])
				total.Add(total, r)
			}
		}
		return total.FloatString(2)
	}
	item := func(depth float64, parent any) func(map[string]any) bool {
		return func(row map[string]any) bool {
			return row["line"] == float64(1) && row["depth"] == depth && row["parent"] == parent
		}
	}
	if top := sum(item(1, nil)); top != "15.37" {
		t.Fatalf("the item's breakdowns sum to %s", top)
	}
	if fees := sum(item(3, "2.1")); fees != "-4.62" {
		t.Fatalf("the Amazon fees sum to %s", fees)
	}
	if line0 := sum(func(row map[string]any) bool { return row["line"] == float64(0) }); line0 != "15.37" {
		t.Fatalf("the transaction's breakdowns sum to %s", line0)
	}
}

func TestAmazonSellerStreams(t *testing.T) {
	amazonNoPace(t)
	now := time.Now().UTC()
	month := amazonMonthOf(now)
	f := newAmazonFake(t)
	f.streams = map[string]string{
		amazonStorageFees: "asin\tfnsku\tproduct_name\tfulfillment_center\tcountry_code\tmonth_of_charge\tcurrency\testimated_monthly_storage_fee\n" +
			"B0001\tX00SKU-1\tWidget\tLEJ1\tDE\t2026-11\tEUR\t1.25\nB0002\tX00SKU-2\tGadget\tLEJ1\tDE\t2026-11\tEUR\t0.40\n",
		amazonReimbursements: "approval-date\treimbursement-id\tcase-id\tamazon-order-id\treason\tsku\tfnsku\tasin\tcurrency-unit\tamount-total\tquantity-reimbursed-total\n" +
			"2026-11-20T10:00:00+00:00\t9001\t\t303-1\tLost_Warehouse\tSKU-1\tX00SKU-1\tB0001\tEUR\t19.99\t1\n",
		amazonFeedback: "Date\tRating\tComments\tYour Response\tOrder ID\tRater Email\n" +
			"11/20/26\t5\tGreat\t\t303-1\tno-reply@amazon.com\n11/21/26\t2\tLate\t\t303-2\tno-reply@amazon.com\n",
		amazonFeePreview: "sku\tfnsku\tasin\tamazon-store\tcurrency\testimated-fee-total\testimated-referral-fee-per-unit\n" +
			"SKU-1\tX00SKU-1\tB0001\tDE\tEUR\t4.62\t3.00\n",
	}
	extra := `,"extra_tables":["storage_fees","reimbursements","fba_fee_estimates","seller_feedback"]`

	t.Run("a dated stream reads its last report months, a report a month, and keeps the months before", func(t *testing.T) {
		k := f.kind()
		sink := &rowSink{}
		if _, err := k.Sync(context.Background(), amazonTestSource(k, t, extra), Table{Name: "storage_fees"}, sink); err != nil {
			t.Fatal(err)
		}
		floor := month.AddDate(0, -2, 0)
		if sink.window != "before "+floor.Format(time.DateOnly)+" month" {
			t.Fatalf("kept %q", sink.window)
		}
		var starts []string
		for _, rep := range f.reports {
			if rep.typ == amazonStorageFees {
				starts = append(starts, rep.start.Format(time.DateOnly))
				if !rep.start.Equal(amazonMonthOf(rep.start)) || rep.end.After(amazonMonthOf(rep.start).AddDate(0, 1, 0)) {
					t.Errorf("report %+v isn't one month", rep)
				}
			}
		}
		slices.Sort(starts)
		if !slices.Equal(starts, []string{floor.Format(time.DateOnly), month.AddDate(0, -1, 0).Format(time.DateOnly), month.Format(time.DateOnly)}) {
			t.Fatalf("months asked = %v", starts)
		}
		if len(sink.rows) != 6 || sink.rows[0]["month"] != floor.Format(time.DateOnly) || sink.rows[0]["estimated_monthly_storage_fee"] != "1.25" {
			t.Fatalf("rows = %v", sink.rows)
		}
		// The same full read again asks for the same three months: no
		// closed month before them.
		f.reports = map[string]*amazonFakeReport{}
		if _, err := k.Sync(context.Background(), amazonTestSource(k, t, extra), Table{Name: "storage_fees"}, &rowSink{}); err != nil {
			t.Fatal(err)
		}
		if len(f.reports) != 3 {
			t.Fatalf("a second full read asked %d reports", len(f.reports))
		}
	})
	t.Run("the history start's month is the floor: nothing before it is kept", func(t *testing.T) {
		f.reports = map[string]*amazonFakeReport{}
		start := now.AddDate(0, 0, -20).Format(time.DateOnly)
		k := f.kind()
		sink := &rowSink{}
		if _, err := k.Sync(context.Background(), amazonTestSource(k, t, extra+`,"history_start":"`+start+`"`), Table{Name: "reimbursements"}, sink); err != nil {
			t.Fatal(err)
		}
		if sink.window != "" || len(f.reports) != len(amazonMonths(now.AddDate(0, 0, -20), now)) {
			t.Fatalf("kept %q, %d reports", sink.window, len(f.reports))
		}
		if len(sink.rows) != 1 || sink.rows[0]["reimbursement_id"] != "9001" || sink.rows[0]["amount_total"] != "19.99" {
			t.Fatalf("a reimbursement shows once a key: %v", sink.rows)
		}
	})
	t.Run("feedback keeps no rater's email", func(t *testing.T) {
		rows, err := amazonSync(t, f, extra, "seller_feedback")
		if err != nil || len(rows) != 2 {
			t.Fatalf("rows = %v, %v (each order's feedback once, whatever month shows it)", rows, err)
		}
		if _, ok := rows[0]["rater_email"]; ok || rows[0]["rating"] != "5" || rows[0]["order_id"] != "303-1" {
			t.Fatalf("row = %v", rows[0])
		}
	})
	t.Run("the fee preview is one report from 72 hours back", func(t *testing.T) {
		f.reports = map[string]*amazonFakeReport{}
		rows, err := amazonSync(t, f, extra, "fba_fee_estimates")
		if err != nil || len(rows) != 1 || rows[0]["estimated_fee_total"] != "4.62" || rows[0]["amazon_store"] != "DE" {
			t.Fatalf("rows = %v, %v", rows, err)
		}
		for _, rep := range f.reports {
			if lead := rep.end.Sub(rep.start); lead < 71*time.Hour || lead > 73*time.Hour {
				t.Fatalf("the preview's range is %s", lead)
			}
		}
	})
	t.Run("a month without a report stays unread and the others publish", func(t *testing.T) {
		months := []string{month.AddDate(0, -2, 0).Format(time.DateOnly), month.AddDate(0, -1, 0).Format(time.DateOnly), month.Format(time.DateOnly)}
		for _, second := range []string{"CANCELLED", "FATAL", "DENIED"} {
			f.reports, f.lost = map[string]*amazonFakeReport{}, map[string]string{months[1]: second}
			k := f.kind()
			src := amazonTestSource(k, t, extra)
			sink := &unreadSink{rowSink: &rowSink{}}
			if _, err := k.Sync(context.Background(), src, Table{Name: "storage_fees"}, sink); err != nil {
				t.Fatalf("%s: %v", second, err)
			}
			read := slices.Compact(amazonColumnOf(sink.rows, "month"))
			if !slices.Equal(read, []string{months[0], months[2]}) || len(sink.gaps) != 1 || !strings.Contains(sink.gaps[0], amazonStorageFees) || !strings.Contains(sink.gaps[0], months[1]) {
				t.Fatalf("%s: months = %v, gaps = %v", second, read, sink.gaps)
			}
			for i, m := range months {
				if kept := sink.unread(map[string]json.RawMessage{"month": json.RawMessage(`"` + m + `"`)}); kept != (i == 1) {
					t.Errorf("%s: a stored row of %s kept = %t", second, m, kept)
				}
			}

			// A change read publishes the others too, moves on, and asks
			// for the unread month again.
			f.reports = map[string]*amazonFakeReport{}
			was := now.AddDate(0, 0, -2)
			w := &amazonGapChanges{newAmazonChanges(), map[string]string{}}
			raw, err := k.Changes(context.Background(), src, amazonTablesNamed("storage_fees"), KeepFullReadFloors(encodeJSON(amazonCursorOf(t, src, map[string]amazonTableCursor{
				"storage_fees": {At: was, Read: was},
			})), map[string]time.Time{"storage_fees": month.AddDate(0, -2, 0)}), w)
			var next amazonCursor
			if err != nil || json.Unmarshal(raw, &next) != nil {
				t.Fatalf("%s: %v", second, err)
			}
			at := next.Tables["storage_fees"]
			if slices.Contains(amazonColumnOf(w.rows["storage_fees"], "month"), months[1]) || len(w.rows["storage_fees"]) == 0 ||
				len(w.deletes)+len(w.resets) != 0 || w.gaps["storage_fees"] == "" || !at.Read.After(was) || at.Unread.Format(time.DateOnly) != months[1] {
				t.Fatalf("%s: changes = %+v, gaps = %v, cursor = %+v", second, w, w.gaps, at)
			}
		}
		f.lost = nil
	})
	t.Run("a cancelled month is requested once a read, and the next table is read", func(t *testing.T) {
		defer delete(f.status, amazonStorageFees)
		k := f.kind()
		src := amazonTestSource(k, t, extra)
		f.reports, f.cancelFirst = map[string]*amazonFakeReport{}, amazonStorageFees // one month; the others are read
		sink := &unreadSink{rowSink: &rowSink{}}
		if _, err := k.Sync(context.Background(), src, Table{Name: "storage_fees"}, sink); err != nil || len(sink.gaps) != 1 || len(sink.rows) == 0 {
			t.Fatalf("gaps = %v, rows = %v, err = %v", sink.gaps, sink.rows, err)
		}
		if want := len(amazonMonths(month.AddDate(0, -2, 0), now)); len(f.reports) != want {
			t.Fatalf("%d reports requested; want one for each of %d months", len(f.reports), want)
		}
		// Every month: a change read keeps the gap and goes on to the next table.
		f.reports, f.status[amazonStorageFees] = map[string]*amazonFakeReport{}, "CANCELLED"
		was := now.AddDate(0, 0, -2)
		old := amazonTableCursor{At: was, Read: was}
		w := &amazonGapChanges{newAmazonChanges(), map[string]string{}}
		raw, err := k.Changes(context.Background(), src, amazonTablesNamed("storage_fees", "transactions"), KeepFullReadFloors(encodeJSON(amazonCursorOf(t, src,
			map[string]amazonTableCursor{"storage_fees": old, "transactions": old})), map[string]time.Time{"storage_fees": month}), w)
		var next amazonCursor
		if err != nil || json.Unmarshal(raw, &next) != nil {
			t.Fatal(err)
		}
		if w.gaps["storage_fees"] == "" || next.Tables["storage_fees"].Unread.IsZero() || len(w.rows["storage_fees"])+len(w.deletes)+len(w.resets) != 0 ||
			!next.Tables["transactions"].At.After(was) {
			t.Fatalf("gaps = %v, changes = %+v, cursor = %+v", w.gaps, w, next.Tables)
		}
	})
	t.Run("a table is unread only without any report, not with empty ones", func(t *testing.T) {
		held := f.streams[amazonStorageFees]
		defer func() { f.streams[amazonStorageFees] = held; delete(f.status, amazonStorageFees) }()
		f.streams[amazonStorageFees] = strings.SplitAfter(held, "\n")[0]
		for _, status := range []string{"CANCELLED", "DONE"} {
			f.reports, f.status[amazonStorageFees] = map[string]*amazonFakeReport{}, status
			k := f.kind()
			sink := &unreadSink{rowSink: &rowSink{}}
			_, err := k.Sync(context.Background(), amazonTestSource(k, t, extra), Table{Name: "storage_fees"}, sink)
			var gap *FullReadGap
			if errors.As(err, &gap) != (status == "CANCELLED") || gap == nil && err != nil || (len(sink.gaps) > 0) != (gap != nil) || len(sink.rows) != 0 {
				t.Fatalf("%s: err = %v, gaps = %v, rows = %v", status, err, sink.gaps, sink.rows)
			}
			if sink.from.IsZero() || sink.from.Day() != 1 {
				t.Fatalf("%s: read from %v; want the first month it asks for", status, sink.from)
			}
		}
	})
	t.Run("a row without its key fails the read", func(t *testing.T) {
		f.streams[amazonStorageFees] = "asin\tfnsku\tfulfillment_center\nB0001\t\tLEJ1\n"
		_, err := amazonSync(t, f, extra, "storage_fees")
		if err == nil || !strings.Contains(err.Error(), "has a row without fnsku") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAmazonSellerPerformance(t *testing.T) {
	amazonNoPace(t)
	f := newAmazonFake(t)
	f.streams = map[string]string{amazonSellerPerformance: `{"accountStatuses":[{"marketplaceId":"` + amazonDE + `","status":"NORMAL"}],` +
		`"performanceMetrics":[{"marketplaceId":"` + amazonDE + `",` +
		`"orderDefectRate":{"afn":{"reportingDateRange":{"reportingDateFrom":"2026-09-01T00:00:00Z","reportingDateTo":"2026-11-30T00:00:00Z"},` +
		`"orderCount":120,"rate":0.0083,"status":"GOOD","targetValue":0.01,"targetCondition":"LESS_THAN","orderWithDefects":{"count":1},` +
		`"claims":{"count":1},"chargebacks":{"count":0},"negativeFeedback":{"count":0}},"mfn":{"orderCount":0,"rate":0,"status":"GOOD"}},` +
		`"lateShipmentRate":{"orderCount":40,"lateShipmentCount":2,"rate":0.05,"status":"BAD","targetValue":0.04},` +
		`"accountHealthRating":{"accountHealthRatingStatus":"GREAT"},"warningStates":[]},` +
		`{"marketplaceId":"` + amazonFR + `","lateShipmentRate":{"rate":0}}]}`}
	rows, err := amazonSync(t, f, `,"extra_tables":["seller_performance"]`, "seller_performance")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range rows {
		got = append(got, row["metric"].(string)+" "+row["fulfillment_channel"].(string))
	}
	if !slices.Equal(got, []string{"account_health_rating all", "late_shipment_rate all", "order_defect_rate afn", "order_defect_rate mfn"}) {
		t.Fatalf("metrics = %v (France isn't read)", got)
	}
	afn := rows[2]
	if afn["claims"] != float64(1) || afn["chargebacks"] != float64(0) || afn["count"] != float64(1) || afn["rate"] != 0.0083 ||
		afn["account_status"] != "NORMAL" || afn["reporting_date_to"] != "2026-11-30T00:00:00Z" || afn["marketplace_id"] != amazonDE {
		t.Fatalf("order defects = %v", afn)
	}
	if rows[1]["count"] != float64(2) || rows[1]["status"] != "BAD" || rows[0]["status"] != "GREAT" {
		t.Fatalf("rows = %v", rows)
	}
}

func TestAmazonSellerOptionalChanges(t *testing.T) {
	amazonNoPace(t)
	ctx := context.Background()
	now := time.Now().UTC()
	f := newAmazonFake(t)
	f.txs = []map[string]any{amazonFeeTransaction("tx-9", now.Add(-time.Hour))}
	f.streams = map[string]string{amazonReimbursements: "approval-date\treimbursement-id\tsku\tfnsku\n2026-11-20\t9001\tSKU-1\tX00SKU-1\n"}
	k := f.kind()
	src := amazonTestSource(k, t, `,"extra_tables":["transaction_breakdowns","reimbursements","stranded_inventory"]`)
	read := amazonTableCursor{At: now.Add(-time.Hour), Read: now.Add(-time.Hour)}
	c := amazonCursorOf(t, src, map[string]amazonTableCursor{"transaction_breakdowns": read, "reimbursements": read,
		"stranded_inventory": read})
	w := newAmazonChanges()
	if _, err := k.Changes(ctx, src, amazonTablesNamed("transaction_breakdowns", "reimbursements", "stranded_inventory"), KeepFullReadFloors(encodeJSON(c), map[string]time.Time{"reimbursements": amazonMonthOf(now)}), w); err != nil {
		t.Fatal(err)
	}
	// Breakdowns follow the last 48 hours on every change read, a
	// transaction's stored ones going first; a stream waits its day.
	if len(w.rows["transaction_breakdowns"]) != 7 || !slices.Equal(w.deletes, []string{"transaction_breakdowns.transaction_id=tx-9"}) {
		t.Fatalf("breakdowns = %d rows, deletes %v", len(w.rows["transaction_breakdowns"]), w.deletes)
	}
	if len(f.reports) != 0 || len(w.resets) != 0 {
		t.Fatalf("a stream read before its day: %d reports, resets %v", len(f.reports), w.resets)
	}
	day := amazonTableCursor{At: now.Add(-25 * time.Hour), Read: now.Add(-25 * time.Hour)}
	c.Tables["reimbursements"], c.Tables["stranded_inventory"] = day, day
	w = newAmazonChanges()
	if _, err := k.Changes(ctx, src, amazonTablesNamed("reimbursements", "stranded_inventory"), KeepFullReadFloors(encodeJSON(c), map[string]time.Time{"reimbursements": amazonMonthOf(now)}), w); err != nil {
		t.Fatal(err)
	}
	var months []string
	for _, rep := range f.reports {
		months = append(months, rep.start.Format("2006-01"))
	}
	slices.Sort(months)
	if !slices.Equal(months, []string{now.AddDate(0, 0, -31).Format("2006-01"), now.Format("2006-01")}) ||
		len(w.rows["reimbursements"]) != 1 || !slices.Equal(w.resets, []string{"stranded_inventory"}) {
		t.Fatalf("months %v, rows %v, resets %v", months, w.rows["reimbursements"], w.resets)
	}
}

func TestAmazonMonthlyOneMonthReconcileCoversRecent(t *testing.T) {
	amazonNoPace(t)
	f := newAmazonFake(t)
	k := f.kind()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	src := amazonTestSource(k, t, `,"history_start":"2026-01-01","report_months":1,"extra_tables":["reimbursements"]`)
	if _, err := k.syncAt(context.Background(), src, Table{Name: "reimbursements"}, &rowSink{}, now); err != nil {
		t.Fatal(err)
	}
	want := amazonMonthOf(now.AddDate(0, 0, -31))
	for _, rep := range f.reports {
		if rep.start.Equal(want) {
			return
		}
	}
	t.Fatalf("one-month full read missed recent coverage at %s", want)
}
