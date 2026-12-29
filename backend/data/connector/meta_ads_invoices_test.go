package connector

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestMetaAdsMonthlyInvoices(t *testing.T) {
	metaClock(t)
	ctx := context.Background()
	f := newMetaFake(t)
	src := metaSource(`{"history_start":"2025-01-01","ad_account_ids":["1","2"],"monthly_invoices":true}`)
	f.accounts[1]["business"] = f.accounts[0]["business"]
	const edge = "GET /77/business_invoices"
	first := metaReply{status: http.StatusOK, body: `{"data":[{"id":"301","invoice_id":"INV-001","ad_account_ids":["1"],"invoice_date":"2026-11-30","billing_period":"NOV-2026","amount":"119.90","billed_amount_details":{"net":"100.00"},"payment_term":"30 days","currency":"EUR","due_date":"2026-12-31","amount_due":{"amount":"0.00","currency":"EUR"}}],"paging":{"next":"ignored","cursors":{"after":"next-invoice"}}}`}
	second := metaReply{status: http.StatusOK, body: `{"data":[{"id":"399","ad_account_ids":["1","3"],"amount":"99.99"},{"id":"400","amount":"12.34"}]}`}
	credit := metaReply{status: http.StatusOK, body: `{"data":[{"id":"302","invoice_id":"CM-001","ad_account_ids":["1","2"],"amount":"-10.00","currency":"EUR"}]}`}
	k := f.serve()
	f.replies[edge] = []metaReply{first, credit}
	discovery, err := k.Discover(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	table := findTable(t, discovery, "ad_invoices")
	if !slices.Equal(table.PrimaryKey, []string{"invoice_node_id"}) || len(table.Preview) != 2 {
		t.Fatalf("invoice schema or preview: %#v", table)
	}
	for _, name := range []string{"advertiser_name", "billed_amount_details", "entity", "liability_type", "payment_term"} {
		if !slices.ContainsFunc(table.Columns, func(col Column) bool { return col.Name == name && col.Nullable }) {
			t.Errorf("invoice column %s must be nullable", name)
		}
	}
	var sink rowSink
	for range 2 {
		sink.rows = nil
		f.replies[edge] = []metaReply{first, second, credit}
		if _, err := k.Sync(ctx, src, table, &sink); err != nil {
			t.Fatal(err)
		}
		if len(sink.rows) != 2 {
			t.Fatalf("expected invoice and credit memo, without out-of-scope totals: %+v", sink.rows)
		}
		inv, cm := sink.rows[0], sink.rows[1]
		cmAccounts, _ := cm["ad_account_ids"].([]any)
		if inv["invoice_node_id"] != "301" || inv["invoice_number"] != "INV-001" || inv["account_id"] != "1" ||
			inv["business_id"] != "77" || inv["invoice_date"] != "2026-11-30" || inv["billing_period"] != "NOV-2026" ||
			inv["currency"] != "EUR" || inv["amount"] != "119.90" || inv["due_date"] != "2026-12-31" ||
			inv["amount_due"] != "0.00" || inv["amount_due_currency"] != "EUR" || inv["type"] != "INV" ||
			cm["type"] != "CM" || cm["amount"] != "-10.00" || cm["amount_due"] != nil || cm["due_date"] != nil ||
			cm["account_id"] != nil || !slices.Equal(cmAccounts, []any{"1", "2"}) ||
			inv["payment_term"] != "30 days" || metaAdsField(inv, "billed_amount_details.net") != "100.00" ||
			cm["payment_term"] != nil || cm["billed_amount_details"] != nil {
			t.Fatalf("invoice = %+v, credit = %+v", inv, cm)
		}
	}
	f.mu.Lock()
	paged := slices.ContainsFunc(f.calls, func(call string) bool {
		_, raw, ok := strings.Cut(call, "?")
		if !ok || !strings.HasPrefix(call, edge+"?") {
			return false
		}
		query, _ := url.ParseQuery(raw)
		fields := strings.Split(query.Get("fields"), ",")
		return slices.Contains(fields, "payment_term") && slices.Contains(fields, "billed_amount_details") &&
			strings.Contains(call, "after=next-invoice") &&
			strings.Contains(call, "issue_start_date=2025-01-01") && strings.Contains(call, "type=INV")
	})
	f.mu.Unlock()
	if !paged {
		t.Fatal("invoice paging did not carry the cursor, invoice type and history bound")
	}

	f.replies[edge] = []metaReply{first, {status: http.StatusBadRequest, body: metaError(200, 0, "billing permission required")}}
	if _, err := k.Sync(ctx, src, table, &rowSink{}); err == nil || !strings.Contains(err.Error(), "billing permission required") {
		t.Fatalf("later page's refusal must fail the full read: %v", err)
	}

	for _, forSync := range []bool{false, true} {
		src.ForSync = forSync
		f.replies[edge] = []metaReply{{status: http.StatusBadRequest, body: metaError(200, 0, "billing permission required")}}
		d, err := k.Discover(ctx, src)
		if err != nil || !slices.ContainsFunc(d.Unavailable, func(u Unavailable) bool {
			return u.Name == table.Name && strings.Contains(u.Reason, "billing permission required")
		}) || slices.Contains(tableNames(d), table.Name) {
			t.Fatalf("invoice permission should affect only the invoice table (ForSync=%t): %v, %v", forSync, d.Unavailable, err)
		}
	}

	// An outage of the invoice API fails the invoices alone, for now.
	outage := metaReply{status: http.StatusServiceUnavailable, body: metaError(2, 0, "service temporarily unavailable")}
	down := slices.Repeat([]metaReply{outage}, 20)
	for _, forSync := range []bool{false, true} {
		src.ForSync = forSync
		f.replies[edge] = down
		d, err := k.Discover(ctx, src)
		// A sync still reads the table, to report its failure.
		if err != nil || !slices.Contains(tableNames(d), "campaigns") || slices.Contains(tableNames(d), table.Name) != forSync {
			t.Fatalf("invoice outage should affect only the invoice table (ForSync=%t): %v, %v", forSync, tableNames(d), err)
		}
	}
	// Discovery spends none of the sync's time retrying the invoices.
	src.ForSync = true
	f.replies[edge] = down
	before := f.called(edge)
	if _, err := k.Discover(ctx, src); err != nil || f.called(edge)-before != 1 {
		t.Fatalf("invoice probe: %d calls, %v", f.called(edge)-before, err)
	}
	f.replies[edge] = down
	var limit *TableLimitError
	if _, err := k.Sync(ctx, src, table, &rowSink{}); !errors.As(err, &limit) || !limit.Passing {
		t.Fatalf("invoice outage in a sync: %v", err)
	}

	empty := metaReply{status: http.StatusOK, body: `{"data":[]}`}
	f.replies[edge] = []metaReply{empty, empty}
	var noRows rowSink
	if _, err := k.Sync(ctx, src, table, &noRows); err != nil || len(noRows.rows) != 0 {
		t.Fatalf("empty billing pages: %v, %v", noRows.rows, err)
	}
	if _, err := k.Sync(ctx, metaSource(`{"history_start":"2025-01-01"}`), table, &noRows); err == nil ||
		!strings.Contains(err.Error(), "enable monthly invoices") {
		t.Fatalf("invoice sync without opt-in must be rejected: %v", err)
	}

	f.accounts[0]["business"], f.accounts[1]["business"] = nil, nil
	for _, forSync := range []bool{false, true} {
		src.ForSync = forSync
		d, err := k.Discover(ctx, src)
		if err != nil || !slices.Contains(tableNames(d), "campaigns") || slices.Contains(tableNames(d), table.Name) ||
			!slices.ContainsFunc(d.Unavailable, func(u Unavailable) bool {
				return u.Name == table.Name && strings.Contains(u.Reason, "linked to a business")
			}) {
			t.Fatalf("non-business accounts should still discover ad tables (ForSync=%t): %v, %v", forSync, d.Unavailable, err)
		}
	}
}

// called counts the calls of an edge.
func (f *metaFake) called(edge string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if strings.HasPrefix(call, edge+"?") {
			n++
		}
	}
	return n
}
