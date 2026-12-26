package connector

import (
	"context"
	"strings"
	"testing"
)

type shortSink struct {
	rowSink
	why string
}

func (s *shortSink) Short(why string) { s.why = why }

// A full read of orders is held against Shopify's count, month by month.
func TestShopifyOrdersCount(t *testing.T) {
	for name, tc := range map[string]struct {
		october int
		want    string
	}{
		"complete": {2, ""},
		"short":    {3, "table orders is incomplete by month of processed_at: 2026-10 (Shopify counts 3, 2 read)"},
	} {
		t.Run(name, func(t *testing.T) {
			s := shopifyFullStore(t)
			s.bulk["orders"] = strings.ReplaceAll(s.bulk["orders"], `"__typename":"Order",`,
				`"__typename":"Order","processedAt":"2026-10-05T10:00:00Z",`)
			s.ordersCount = func(query string) int {
				if strings.HasPrefix(query, "processed_at:>='2026-10-01") {
					return tc.october
				}
				return 0
			}
			sink := &shortSink{}
			if _, err := shopifyTestKind(t, s).SyncPass(context.Background(), shopifySource(s), []Table{shopifyTableNamed("orders").table()},
				map[string]RowWriter{"orders": sink}, noDocuments{}); err != nil {
				t.Fatal(err)
			}
			if len(sink.rows) != 2 || sink.why != tc.want {
				t.Errorf("%d rows, why = %q, want %q", len(sink.rows), sink.why, tc.want)
			}
		})
	}
}
