package connector

import (
	"context"
	"strings"
	"testing"
)

type shortSink struct {
	rowSink
	why       string
	uncounted bool
}

func (s *shortSink) Short(why string) { s.why = why }
func (s *shortSink) Uncounted()       { s.uncounted = true }

// A full read of orders is held against Shopify's count, month by month.
func TestShopifyOrdersCount(t *testing.T) {
	const prefix = "the orders read may be incomplete by month of processed_at: "
	for name, tc := range map[string]struct {
		counts map[string]int // by the start of the query
		want   string
	}{
		"complete": {map[string]int{"processed_at:>='2026-10": 2}, ""},
		"short":    {map[string]int{"processed_at:>='2026-10": 3}, prefix + "2026-10 (Shopify counts 3, 2 read)"},
		"orders before the first read, and a month with none read": {
			map[string]int{"processed_at:<": 4, "processed_at:>='2026-11": 1},
			prefix + "before 2026-10 (Shopify counts 4, 0 read), 2026-11 (Shopify counts 1, 0 read)"},
		"a count that fails":                     {map[string]int{"processed_at:<": -1}, ""},
		"a count that fails after a short month": {map[string]int{"processed_at:>='2026-10": 3, "processed_at:>='2026-11": -1}, prefix + "2026-10 (Shopify counts 3, 2 read)"},
	} {
		t.Run(name, func(t *testing.T) {
			s := shopifyFullStore(t)
			s.bulk["orders"] = strings.ReplaceAll(s.bulk["orders"], `"__typename":"Order",`,
				`"__typename":"Order","processedAt":"2026-10-05T10:00:00Z",`)
			s.ordersCount = func(query string) int {
				for start, n := range tc.counts {
					if strings.HasPrefix(query, start) {
						return n
					}
				}
				return 0
			}
			sink := &shortSink{}
			if _, err := shopifyTestKind(t, s).SyncPass(context.Background(), shopifySource(s), []Table{shopifyTableNamed("orders").table()},
				map[string]RowWriter{"orders": sink}, noDocuments{}); err != nil {
				t.Fatal(err)
			}
			if uncounted := name == "a count that fails"; len(sink.rows) != 2 || sink.why != tc.want || sink.uncounted != uncounted {
				t.Errorf("%d rows, why = %q, want %q, uncounted %t", len(sink.rows), sink.why, tc.want, sink.uncounted)
			}
		})
	}
}
