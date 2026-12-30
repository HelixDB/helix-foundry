package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// googleAdsChanges records a change read: deletes and upserts in order,
// each upsert as table, customer and date, and the tables reset.
type googleAdsChanges struct {
	noDocuments
	ops     []string
	resets  []string
	columns []string
}

func (c *googleAdsChanges) Upsert(table string, row map[string]any) error {
	c.ops = append(c.ops, fmt.Sprintf("upsert %s %v %v", table, row["customer_id"], row["date"]))
	return nil
}

func (c *googleAdsChanges) UpsertJSON(table string, _ []byte) error {
	return fmt.Errorf("unexpected encoded upsert to %s", table)
}

func (c *googleAdsChanges) Delete(table string, _ map[string]any) error {
	return fmt.Errorf("unexpected delete by key in %s", table)
}

func (c *googleAdsChanges) DeleteWhere(table, column string, value any) error {
	c.ops = append(c.ops, fmt.Sprintf("delete %s where %s = %v", table, column, value))
	return nil
}

func (c *googleAdsChanges) Reset(table, _ string) { c.resets = append(c.resets, table) }

func (c *googleAdsChanges) Columns(table string, _ []Column) { c.columns = append(c.columns, table) }

func TestGoogleAdsCapture(t *testing.T) {
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "google_ads").(ChangeReader)
	pro, free := Source{Captures: everyCapture}, Source{Captures: []Capture{CaptureFull}}
	for table, want := range map[string]Capture{"campaign_daily": CaptureCursor, "pmax_search_terms_daily": CaptureCursor, "ad_daily": CaptureCursor,
		"keyword_daily": CaptureCursor, "shopping_product_daily": CaptureCursor, "asset_groups": CaptureFull, "labels": CaptureFull,
		"campaigns": CaptureFull,
		"customers": CaptureFull, "foxpro": CaptureFull} {
		if got := kind.Capture(pro, table); got != want {
			t.Errorf("Capture(pro, %s) = %s; want %s", table, got, want)
		}
		if got := kind.Capture(free, table); got != CaptureFull {
			t.Errorf("Capture(free, %s) = %s", table, got)
		}
	}
}

func TestGoogleAdsChanges(t *testing.T) {
	googleAdsPin(t)
	noBackoff(t)
	const settings = `{"login_customer_id":"1111111111","customer_ids":["2222222222","3333333333"],"history_start":"2025-01-01"}`
	tables := func(names ...string) []Table {
		var out []Table
		for _, n := range names {
			t, _ := googleAdsTableOf(n)
			out = append(out, t.schema())
		}
		return out
	}
	start := func(t *testing.T, kind *googleAdsKind, src Source) json.RawMessage {
		t.Helper()
		s, err := kind.Start(context.Background(), src, tables("campaigns", "campaign_daily", "conversions_daily"))
		if err != nil {
			t.Fatal(err)
		}
		return s.Cursor
	}

	t.Run("start reads every daily table through today", func(t *testing.T) {
		kind := googleAdsAgency(t).serve()
		cursor := start(t, kind, googleAdsSourceOf(t, kind, googleAdsUserSecret(), settings))
		want := `{"customers":["2222222222","3333333333"],"login":"1111111111","history_start":"2025-01-01","read":{"campaign_daily":"2026-12-14","conversions_daily":"2026-12-14"}}`
		if string(cursor) != want {
			t.Fatalf("cursor = %s", cursor)
		}
	})

	t.Run("reads the last 30 days again, deleting them first", func(t *testing.T) {
		f := googleAdsAgency(t)
		kind := f.serve()
		src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), settings)
		cursor := json.RawMessage(`{"customers":["2222222222","3333333333"],"login":"1111111111","history_start":"2025-01-01","read":{"campaign_daily":"2026-12-10"}}`)
		w := &googleAdsChanges{}
		next, err := kind.Changes(context.Background(), src, tables("campaign_daily"), cursor, w)
		if err != nil {
			t.Fatal(err)
		}
		if string(next) != `{"customers":["2222222222","3333333333"],"login":"1111111111","history_start":"2025-01-01","read":{"campaign_daily":"2026-12-14"}}` {
			t.Fatalf("next = %s", next)
		}
		// From 2026-11-10 (30 days before 2026-12-10) to tomorrow: 36 days.
		deletes := slices.DeleteFunc(slices.Clone(w.ops), func(op string) bool { return !strings.HasPrefix(op, "delete") })
		if len(deletes) != 36 || deletes[0] != "delete campaign_daily where date = 2026-11-10" || deletes[35] != "delete campaign_daily where date = 2026-12-15" {
			t.Fatalf("deletes = %v", deletes)
		}
		if got := w.ops[36:]; !slices.Equal(got, []string{"upsert campaign_daily 2222222222 2026-11-20", "upsert campaign_daily 2222222222 2026-12-14"}) {
			t.Fatalf("upserts = %v", got)
		}
		if len(w.resets) != 0 || !slices.Equal(w.columns, []string{"campaign_daily"}) {
			t.Fatalf("resets = %v, columns = %v", w.resets, w.columns)
		}
		var spans []string
		for _, a := range f.took() {
			spans = append(spans, googleAdsBetweenRE.FindString(a))
		}
		want := "segments.date BETWEEN '2026-11-10' AND '2026-12-15'"
		if len(spans) != 2 || spans[0] != want || spans[1] != want {
			t.Fatalf("spans = %v", spans)
		}
		// A table the sync then reads in full is asked nothing, and its next read
		// starts where this one's does.
		if got := nextReadInFull(t, kind, src, tables("campaign_daily"), cursor); got != string(next) || len(f.took()) != 0 {
			t.Fatalf("read in full: next = %s", got)
		}
	})

	t.Run("reads no day before the history start", func(t *testing.T) {
		kind := googleAdsAgency(t).serve()
		src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), `{"login_customer_id":"1111111111","customer_ids":["2222222222"],"history_start":"2026-12-01"}`)
		cursor := json.RawMessage(`{"customers":["2222222222"],"login":"1111111111","history_start":"2026-12-01","read":{"campaign_daily":"2026-12-14"}}`)
		w := &googleAdsChanges{}
		if _, err := kind.Changes(context.Background(), src, tables("campaign_daily"), cursor, w); err != nil {
			t.Fatal(err)
		}
		if w.ops[0] != "delete campaign_daily where date = 2026-12-01" || len(w.ops) != 15+1 {
			t.Fatalf("ops = %v", w.ops)
		}
	})

	t.Run("reads no day of a recent table before its window", func(t *testing.T) {
		kind := googleAdsAgency(t).serve()
		src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), settings)
		cursor := json.RawMessage(`{"customers":["2222222222","3333333333"],"login":"1111111111","history_start":"2025-01-01",` +
			`"read":{"campaign_daily":"2026-09-20","keyword_daily":"2026-09-20"}}`)
		w := &googleAdsChanges{}
		if _, err := kind.Changes(context.Background(), src, tables("campaign_daily", "keyword_daily"), cursor, w); err != nil {
			t.Fatal(err)
		}
		// campaign_daily from 30 days before the cursor's day; keyword_daily
		// from 90 days before today, the later.
		if !slices.Contains(w.ops, "delete campaign_daily where date = 2026-08-21") || slices.Contains(w.ops, "delete keyword_daily where date = 2026-09-14") ||
			!slices.Contains(w.ops, "delete keyword_daily where date = 2026-09-15") {
			t.Fatalf("ops = %v", w.ops)
		}
	})

	t.Run("budgets replace today's day alone; clicks read their last 3 days a day a query, through today", func(t *testing.T) {
		f := googleAdsAgency(t)
		kind := f.serve()
		src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), settings)
		cursor := json.RawMessage(`{"customers":["2222222222","3333333333"],"login":"1111111111","history_start":"2025-01-01",` +
			`"read":{"campaign_budgets":"2026-12-13","clicks":"2026-12-13"}}`)
		w := &googleAdsChanges{}
		next, err := kind.Changes(context.Background(), src, tables("campaign_budgets", "clicks"), cursor, w)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"delete campaign_budgets where date = 2026-12-14", "upsert campaign_budgets 2222222222 2026-12-14",
			"delete clicks where date = 2026-12-10", "delete clicks where date = 2026-12-11", "delete clicks where date = 2026-12-12",
			"delete clicks where date = 2026-12-13", "delete clicks where date = 2026-12-14", "delete clicks where date = 2026-12-15"}
		if !slices.Equal(w.ops, want) || !strings.Contains(string(next), `"campaign_budgets":"2026-12-14","clicks":"2026-12-14"`) {
			t.Fatalf("ops = %v, next = %s", w.ops, next)
		}
		var days []string
		for _, a := range f.took() {
			if m := googleAdsOneDayRE.FindStringSubmatch(a); m != nil && strings.HasPrefix(a, "2222222222") {
				days = append(days, m[1])
			}
		}
		if !slices.Equal(days, []string{"2026-12-10", "2026-12-11", "2026-12-12", "2026-12-13", "2026-12-14"}) {
			t.Fatalf("click days = %v", days)
		}
	})

	t.Run("resets a table without a day or off too long", func(t *testing.T) {
		kind := googleAdsAgency(t).serve()
		src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), settings)
		cursor := json.RawMessage(`{"customers":["2222222222","3333333333"],"login":"1111111111","history_start":"2025-01-01","read":{"ad_group_daily":"2026-09-01"}}`)
		w := &googleAdsChanges{}
		next, err := kind.Changes(context.Background(), src, tables("campaign_daily", "ad_group_daily", "campaigns"), cursor, w)
		if err != nil || len(w.ops) != 0 || !slices.Equal(w.resets, []string{"campaign_daily", "ad_group_daily", "campaigns"}) {
			t.Fatalf("ops = %v, resets = %v, err = %v", w.ops, w.resets, err)
		}
		if !strings.Contains(string(next), `"read":{"ad_group_daily":"2026-12-14","campaign_daily":"2026-12-14"}`) {
			t.Fatalf("next = %s", next)
		}
	})

	t.Run("a cursor of other accounts or settings expires", func(t *testing.T) {
		kind := googleAdsAgency(t).serve()
		src := googleAdsSourceOf(t, kind, googleAdsUserSecret(), settings)
		for _, cursor := range []string{
			`{"customers":["2222222222"],"login":"1111111111","history_start":"2025-01-01","read":{}}`,
			`{"customers":["2222222222","3333333333"],"login":"","history_start":"2025-01-01","read":{}}`,
			`{"customers":["2222222222","3333333333"],"login":"1111111111","history_start":"2024-01-01","read":{}}`,
			`{"customers":["2222222222","3333333333"],"login":"1111111111","history_start":"2025-01-01","recent_days":400,"read":{}}`,
			`not json`,
		} {
			if _, err := kind.Changes(context.Background(), src, tables("campaign_daily"), json.RawMessage(cursor), &googleAdsChanges{}); !errors.Is(err, ErrCursorExpired) {
				t.Fatalf("%s: err = %v", cursor, err)
			}
		}
	})
}
