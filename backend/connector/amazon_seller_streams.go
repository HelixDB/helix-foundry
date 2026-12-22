package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// The amazon_seller kind's optional tables (settings.extra_tables): a flat
// table of every transaction's fee breakdowns, and report streams Amazon
// builds for fees, storage, inventory, reimbursements, removals,
// replacements and the seller's service metrics. None is read until the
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
// previous month once a day.
//
// Each chosen stream adds its reports to every full read, at Amazon's pace
// of about one a minute: report_months a dated stream and one a snapshot
// stream (the inventory ledger needs its own set per marketplace;
// amazonFirstReadWarning counts them). The breakdowns read no
// report: they read Finances' listTransactions a second time, whose quota
// is its own.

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
	amazonRoleFulfillment: amazonReimbursements,
	amazonRoleInsights:    amazonSellerPerformance,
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
// now: report_months back, this month counted, and no earlier than the
// history start's month.
func (r *amazonRead) streamFloor(now time.Time) time.Time {
	months := r.settings.ReportMonths
	if months == 0 {
		months = amazonReportMonths
	}
	return maxTime(amazonMonthOf(now).AddDate(0, 1-months, 0), amazonMonthOf(r.historyStart))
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
	var specs []amazonReportSpec
	if t.report == amazonLedger {
		// A day closes at midnight UTC. createReport sends the inclusive
		// last second. Ask separately so each row has a known marketplace,
		// even when two marketplaces hold stock in the same country.
		end := now.UTC().Truncate(24 * time.Hour)
		first := maxTime(amazonMonthOf(from), r.historyStart.UTC().Truncate(24*time.Hour))
		for _, m := range amazonMonths(first, end) {
			for _, id := range r.ids() {
				specs = append(specs, amazonReportSpec{Type: t.report, Marketplaces: []string{id}, Start: maxTime(first, m[0]), End: m[1]})
			}
		}
		return specs
	}
	for _, m := range amazonMonths(from, now) {
		specs = append(specs, amazonReportSpec{Type: t.report, Marketplaces: r.ids(), Start: m[0], End: m[1]})
	}
	return specs
}

// stream writes a stream's rows from from to now: a dated row with its
// month, each key once.
func (r *amazonRead) stream(ctx context.Context, t amazonTable, from, now time.Time, write func(map[string]any) error) error {
	dedupe, ids := amazonDedupe(t.key, write), r.ids()
	specs := r.streamSpecs(t, from, now)
	type ledgerDay struct {
		market, date string
	}
	seen := map[ledgerDay]bool{}
	err := r.client.reports(ctx, specs, func(spec amazonReportSpec, row map[string]any) error {
		if spec.Type == amazonLedger {
			date, ok := amazonLedgerDate(amazonString(row["date"]), spec)
			if !ok {
				return refused(nil, "Amazon's inventory ledger for %s has a missing or invalid day in %s; Helix will retry", spec.Marketplaces[0], spec)
			}
			market := spec.Marketplaces[0]
			if id := amazonString(row["marketplace_id"]); id != "" && id != market {
				return refused(nil, "Amazon's inventory ledger for %s includes another marketplace; Helix will retry", market)
			}
			row["marketplace_id"], row["date"] = market, date
			seen[ledgerDay{market, date}] = true
		}
		if t.span == amazonMonthly {
			row["month"] = amazonMonthOf(spec.Start).Format(time.DateOnly)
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
	if err != nil || t.report != amazonLedger {
		return err
	}
	// A cancelled report, an empty document and an omitted day all leave
	// a gap. Don't commit an incomplete replacement or advance the cursor.
	for _, spec := range specs {
		for day := spec.Start; day.Before(spec.End); day = day.AddDate(0, 0, 1) {
			key := ledgerDay{spec.Marketplaces[0], day.Format(time.DateOnly)}
			if !seen[key] {
				return refused(nil, "Amazon's inventory ledger for %s is incomplete: no rows for %s; check the history start and report months", key.market, key.date)
			}
		}
	}
	return nil
}

// amazonLedgerDate gives the same day one key across report formats.
// A report spans at most one calendar month, so its bounds distinguish
// month-first and day-first dates without guessing from the marketplace.
func amazonLedgerDate(raw string, spec amazonReportSpec) (string, bool) {
	for _, layout := range []string{time.DateOnly, "1/2/2006", "2/1/2006", "1/2/06", "2/1/06", "1-2-2006", "2-1-2006", "2.1.2006"} {
		if day, err := time.Parse(layout, raw); err == nil && !day.Before(spec.Start) && day.Before(spec.End) {
			return day.Format(time.DateOnly), true
		}
	}
	return "", false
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
