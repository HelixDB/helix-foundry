package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

// The amazon_seller kind's optional tables (settings.extra_tables): a flat
// table of every transaction's fee breakdowns, and report streams Amazon
// builds for fees, storage, inventory, reimbursements, removals,
// replacements, the seller's service metrics and VAT. None is read until the
// owner chooses it, so a connector that chooses none asks Amazon for no
// more than before.
//
// A dated stream is read one report a calendar month (each row carries the
// month it was asked for), and a full read asks for only its last
// report_months months (3 unless chosen, at most 18), keeping every stored
// month before them as it is: Amazon writes a closed month's fees,
// reimbursements and removals once, so a full read never asks for it
// again, and a month a first read didn't reach is never read (choose more
// months before the first sync for more history). A snapshot stream is
// what Amazon reports now: one report a read, and a change read asks for
// it again once a day. Change reads ask for a dated stream's current and
// previous month once a day, but for the inventory ledger's and the VAT
// transactions': those are read in full again once a day, so they can fail
// alone (streamAlone).
//
// Each chosen stream adds its reports to every full read, at Amazon's pace
// of about one a minute: report_months a dated stream and one a snapshot
// stream (amazonFirstReadWarning counts them). The breakdowns read no
// report: they read Finances' listTransactions a second time, whose quota
// is its own.
//
// The inventory ledger names no marketplace: a row is a day's stock of a
// SKU in the country it is in (location), which for a European seller may
// be one of another marketplace. Amazon doesn't say whether a report asked
// for one of a region's marketplaces holds the others' stock too, so it is
// asked once for all of them, and a row is known by what it holds: asked
// for one at a time, the same stock could count once a marketplace.

// amazonSpan is how a report stream covers time.
type amazonSpan int

const (
	// amazonMonthly: one report a calendar month, each row stamped with
	// its month (month, YYYY-MM-01).
	amazonMonthly amazonSpan = iota + 1
	// amazonSnapshot: one report of what Amazon holds now.
	amazonSnapshot
)

const (
	amazonFeePreview        = "GET_FBA_ESTIMATED_FBA_FEES_TXT_DATA"
	amazonLedger            = "GET_LEDGER_SUMMARY_VIEW_DATA"
	amazonStorageFees       = "GET_FBA_STORAGE_FEE_CHARGES_DATA"
	amazonLongTermStorage   = "GET_FBA_FULFILLMENT_LONGTERM_STORAGE_FEE_CHARGES_DATA"
	amazonStorageOverage    = "GET_FBA_OVERAGE_FEE_CHARGES_DATA"
	amazonReimbursements    = "GET_FBA_REIMBURSEMENTS_DATA"
	amazonRemovalOrders     = "GET_FBA_FULFILLMENT_REMOVAL_ORDER_DETAIL_DATA"
	amazonRemovalShipments  = "GET_FBA_FULFILLMENT_REMOVAL_SHIPMENT_DETAIL_DATA"
	amazonStranded          = "GET_STRANDED_INVENTORY_UI_DATA"
	amazonReplacements      = "GET_FBA_FULFILLMENT_CUSTOMER_SHIPMENT_REPLACEMENT_DATA"
	amazonFeedback          = "GET_SELLER_FEEDBACK_DATA"
	amazonSellerPerformance = "GET_V2_SELLER_PERFORMANCE_REPORT"
)

const (
	// amazonReportMonths is how many months a dated stream's full read asks
	// for unless the owner chose otherwise; amazonMaxReportMonths the most
	// (Amazon keeps FBA reports' history for 18 months).
	amazonReportMonths    = 3
	amazonMaxReportMonths = 18
	// amazonFeePreviewLead is how far before now the fee preview's range
	// starts: Amazon asks for at least 72 hours.
	amazonFeePreviewLead = 72 * time.Hour
)

// amazonStreamProbes are the report type a probe asks about for each role
// a stream needs: every stream of a role reads as that one does.
var amazonStreamProbes = map[string]string{
	amazonRoleFulfillment:  amazonReimbursements,
	amazonRoleInsights:     amazonSellerPerformance,
	amazonRoleTaxInvoicing: amazonVATTransactions,
}

// amazonOptional are the names of the tables the owner may add, in display
// order.
func amazonOptional() []string {
	var out []string
	for _, t := range amazonTables {
		if t.optional {
			out = append(out, t.name)
		}
	}
	return out
}

// amazonMonths are the calendar months from from's to to's, oldest first,
// each [its first day, the next month's first day) cut to to.
func amazonMonths(from, to time.Time) [][2]time.Time {
	var out [][2]time.Time
	for start := amazonMonthOf(from); start.Before(to); start = start.AddDate(0, 1, 0) {
		out = append(out, [2]time.Time{start, minTime(start.AddDate(0, 1, 0), to)})
	}
	return out
}

func amazonMonthOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// streamFloor is the first month a dated stream's full read asks for at
// now: report_months back, the month of the last day it asks for counted,
// and no earlier than the history start's month. The VAT report's last
// month is always read with the one before it: a month's last days can
// first be asked for in the next one, and Amazon restates what it gave.
func (r *amazonRead) streamFloor(t amazonTable, now time.Time) time.Time {
	months := cmp.Or(r.settings.ReportMonths, amazonReportMonths)
	if t.report == amazonVATTransactions {
		months = max(months, 2)
	}
	return maxTime(amazonMonthOf(amazonStreamEnd(t, now).Add(-time.Second)).AddDate(0, 1-months, 0), amazonMonthOf(r.historyStart))
}

// amazonStreamEnd is the end, excluded, of the range a dated stream is
// asked for at now: whole days for the ledger (to yesterday, UTC) and the
// VAT report (amazonVATLag).
func amazonStreamEnd(t amazonTable, now time.Time) time.Time {
	switch t.report {
	case amazonLedger:
		return now.UTC().Truncate(24 * time.Hour)
	case amazonVATTransactions:
		return now.UTC().Truncate(24 * time.Hour).Add(-amazonVATLag)
	}
	return now
}

// streamSpecs are a stream's reports from from to now: one a month, or the
// one snapshot (the fee preview's range as Amazon asks for it).
func (r *amazonRead) streamSpecs(t amazonTable, from, now time.Time) []amazonReportSpec {
	if t.span == amazonSnapshot {
		spec := amazonReportSpec{Type: t.report, Marketplaces: r.ids()}
		if t.report == amazonFeePreview {
			spec.Start, spec.End = now.Add(-amazonFeePreviewLead).Truncate(time.Second), now.Truncate(time.Second)
		}
		return []amazonReportSpec{spec}
	}
	first := amazonMonthOf(from)
	if t.report == amazonLedger {
		first = maxTime(first, r.historyStart)
	}
	var specs []amazonReportSpec
	for _, m := range amazonMonths(first, amazonStreamEnd(t, now)) {
		if start := maxTime(first, m[0]); start.Before(m[1]) {
			specs = append(specs, amazonReportSpec{Type: t.report, Marketplaces: r.ids(), Start: start, End: m[1]})
		}
	}
	return specs
}

// stream writes a stream's rows from from to now: a dated row with its
// month, each key once. Amazon documents no key of its VAT report, so rows
// of it left out for their key that hold other figures are logged.
func (r *amazonRead) stream(ctx context.Context, t amazonTable, from, now time.Time, write func(map[string]any) error) error {
	differing, differs := 0, (func())(nil)
	if t.report == amazonVATTransactions {
		differs = func() { differing++ }
	}
	dedupe, ids, specs := amazonDedupe(t.key, write, differs), r.ids(), r.streamSpecs(t, from, now)
	err := r.reports(ctx, specs, func(spec amazonReportSpec, row map[string]any) error {
		dated := spec.Start
		if spec.Type == amazonLedger {
			day, ok := amazonLedgerDay(amazonString(row["date"]))
			switch {
			case !ok || day.Before(spec.Start.AddDate(0, 0, -1)) || day.After(spec.End):
				return refused(nil, "Amazon's report %s has a row without a day of its range; Helix will retry", spec)
			case day.Before(specs[0].Start) || !day.Before(specs[len(specs)-1].End):
				return nil // before the history start, or today, not over yet
			}
			// Amazon closes a day at a marketplace's midnight, so a range in
			// UTC may give the day before or after it. The first report to
			// give a day writes it: the month's own may leave its last one out.
			dated, row["date"] = day, day.Format(time.DateOnly)
		}
		if t.span == amazonMonthly {
			row["month"] = amazonMonthOf(dated).Format(time.DateOnly)
		}
		if m, ok := row["marketplace_id"].(string); ok && !slices.Contains(ids, m) {
			return nil // a marketplace the connector doesn't read
		}
		for _, column := range t.key {
			if row[column] == nil && !slices.Contains(t.nullable, column) {
				return refused(nil, "Amazon's report %s has a row without %s, which keys %s; Helix will retry", spec, column, t.name)
			}
		}
		return dedupe(spec, row)
	})
	if differing > 0 {
		log.From(ctx).Warn("amazon: rows left out, as others with their key but other values were read first", "table", t.name, "rows", differing)
	}
	return err
}

// streamAlone writes a stream's last report_months. What keeps it from being
// read is the table's alone (tableAlone); an error of write is not.
func (r *amazonRead) streamAlone(ctx context.Context, t amazonTable, now time.Time, write func(map[string]any) error) error {
	var stopped error
	err := r.stream(ctx, t, r.streamFloor(t, now), now, func(row map[string]any) error {
		stopped = write(row)
		return stopped
	})
	if stopped != nil {
		return stopped // the writer's failure, not Amazon's
	}
	return tableAlone(ctx, t.name, err)
}

// ledger writes the inventory ledger's last report_months. A day Amazon
// leaves out is never a day without stock, and what it means depends on
// where it is:
//   - before Amazon's first day, or with no day at all, the seller had no
//     stock with Amazon yet (or a report was cancelled): the stored rows
//     from before it stay;
//   - after its last day, Amazon has yet to publish it, often for two or
//     three days: a later read gets it;
//   - between two of its days, the answer is incomplete. The table fails
//     alone and keeps what it held, and is read again, unless the day is of
//     a month Amazon gave no report for, which keeps its stored days.
func (r *amazonRead) ledger(ctx context.Context, t amazonTable, now time.Time, w RowWriter) error {
	if err := keepUnwritten(w); err != nil {
		return err
	}
	given := map[string]bool{}
	err := r.streamAlone(ctx, t, now, func(row map[string]any) error {
		given[amazonString(row["date"])] = true
		return w.Write(row)
	})
	if err != nil || len(given) == 0 {
		return err
	}
	days := slices.Sorted(maps.Keys(given))
	first, _ := time.Parse(time.DateOnly, days[0]) // written by stream
	for day := first; day.Format(time.DateOnly) < days[len(days)-1]; day = day.AddDate(0, 0, 1) {
		unread := slices.ContainsFunc(r.unread, func(s amazonReportSpec) bool { return s.touches(day) && day.Before(s.End) })
		if want := day.Format(time.DateOnly); !given[want] && !unread {
			return tableAlone(ctx, t.name, refused(nil, "Amazon's inventory ledger skips %s, though it gives days before and after; Helix will read it again", want))
		}
	}
	return keepUnwrittenBefore(w, first, "date")
}

// amazonLedgerDay is a ledger row's day, which Amazon writes month first in
// every marketplace (11/30/2025). A day-first date is refused, not guessed
// at: 01/02 would read as either.
func amazonLedgerDay(raw string) (time.Time, bool) {
	for _, layout := range []string{"1/2/2006", time.DateOnly} {
		if day, err := time.Parse(layout, raw); err == nil {
			return day, true
		}
	}
	return time.Time{}, false
}

// replacementsServed is whether Amazon serves the replacements report to
// the read: in North America and India only.
func (r *amazonRead) replacementsServed() bool {
	return r.settings.Region == string(amazonNA) || slices.Contains(r.ids(), "A21TJRUUN4KGV")
}

// amazonBreakdownRows are a transaction's breakdowns, one row each: line
// 0's (the transaction's) and each item's (line 1 on), every level of the
// tree, so a fee is one row. breakdown is its place ("2.1" is the first
// breakdown of the second), parent its parent's (null at the top), path
// the types from the top ("Expenses/AmazonFees/Commission"). A level's
// amounts sum to its parent's, and the top level's to the line's total.
func amazonBreakdownRows(tx map[string]any) []map[string]any {
	lines := amazonTransactionRows(tx)
	if lines == nil {
		return nil
	}
	var rows []map[string]any
	var walk func(line map[string]any, list any, parent, path string, depth int)
	walk = func(line map[string]any, list any, parent, path string, depth int) {
		items, _ := list.([]any)
		for i, raw := range items {
			b, _ := raw.(map[string]any)
			typ := amazonString(b["breakdownType"])
			place, here := fmt.Sprint(i+1), typ
			if parent != "" {
				place, here = parent+"."+place, path+"/"+typ
			}
			amount, currency := amazonMoney(b["breakdownAmount"])
			children, _ := b["breakdowns"].([]any)
			rows = append(rows, map[string]any{"transaction_id": line["transaction_id"], "line": line["line"], "breakdown": place,
				"parent": amazonNullable(parent), "depth": depth, "breakdown_type": amazonNullable(typ), "path": here,
				"amount": amount, "currency": currency, "is_leaf": len(children) == 0, "posted_date": line["posted_date"],
				"marketplace_id": line["marketplace_id"], "sku": line["sku"]})
			walk(line, children, place, here, depth+1)
		}
	}
	for _, line := range lines {
		walk(line, line["breakdowns"], "", "", 1)
	}
	return rows
}

// amazonPerformanceRows are the seller performance report's metrics, a row
// each per marketplace (the order defect rate one for Amazon's fulfilment,
// afn, and one for the seller's, mfn; every other metric's channel all),
// with the marketplace's account status. Each metric's own count (late
// shipments, cancellations, defects…) is count; the order defect rate's
// parts are claims, chargebacks and negative_feedback.
func amazonPerformanceRows(r io.Reader, each func(map[string]any) error) error {
	var doc struct {
		AccountStatuses []struct {
			MarketplaceID string `json:"marketplaceId"`
			Status        string `json:"status"`
		} `json:"accountStatuses"`
		PerformanceMetrics []map[string]any `json:"performanceMetrics"`
	}
	decoder := json.NewDecoder(r)
	decoder.UseNumber()
	if err := decoder.Decode(&doc); err != nil {
		return fmt.Errorf("decode amazon seller performance report: %w", err)
	}
	status := map[string]string{}
	for _, s := range doc.AccountStatuses {
		status[s.MarketplaceID] = s.Status
	}
	count := func(m map[string]any, name string) any {
		v, _ := m[name].(map[string]any)
		return v["count"]
	}
	for _, metrics := range doc.PerformanceMetrics {
		market := amazonString(metrics["marketplaceId"])
		if market == "" {
			return fmt.Errorf("amazon seller performance report has metrics of no marketplace")
		}
		names := make([]string, 0, len(metrics))
		for name, v := range metrics {
			if _, ok := v.(map[string]any); ok {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		for _, name := range names {
			metric := metrics[name].(map[string]any)
			channels := map[string]map[string]any{"all": metric}
			if name == "orderDefectRate" {
				channels = map[string]map[string]any{}
				for _, c := range []string{"afn", "mfn"} {
					if m, ok := metric[c].(map[string]any); ok {
						channels[c] = m
					}
				}
			}
			for _, channel := range []string{"afn", "all", "mfn"} {
				m, ok := channels[channel]
				if !ok {
					continue
				}
				dates, _ := m["reportingDateRange"].(map[string]any)
				row := map[string]any{"marketplace_id": market, "metric": amazonColumn(strings.Join(amazonWords(name), " ")),
					"fulfillment_channel": channel, "account_status": amazonNullable(status[market]),
					"reporting_date_from": dates["reportingDateFrom"], "reporting_date_to": dates["reportingDateTo"],
					"status": m["status"], "rate": m["rate"], "target_value": m["targetValue"], "target_condition": m["targetCondition"],
					"order_count": m["orderCount"], "count": nil, "claims": count(m, "claims"), "chargebacks": count(m, "chargebacks"),
					"negative_feedback": count(m, "negativeFeedback"), "health_rating_status": m["accountHealthRatingStatus"]}
				for _, c := range []string{"lateShipmentCount", "cancellationCount", "onTimeDeliveryCount", "unitOnTimeDeliveryCount",
					"validTrackingCount", "defectsCount"} {
					if v, ok := m[c]; ok {
						row["count"] = v
					}
				}
				for _, c := range []string{"orderWithDefects", "invoiceDefect"} {
					if v := count(m, c); v != nil {
						row["count"] = v
					}
				}
				if row["status"] == nil && row["health_rating_status"] != nil {
					row["status"] = row["health_rating_status"]
				}
				if err := each(row); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// amazonWords splits a camelCase name into its words: orderDefectRate is
// order, Defect, Rate.
func amazonWords(name string) []string {
	var words []string
	start := 0
	for i, r := range name {
		if i > 0 && r >= 'A' && r <= 'Z' {
			words = append(words, name[start:i])
			start = i
		}
	}
	return append(words, name[start:])
}
